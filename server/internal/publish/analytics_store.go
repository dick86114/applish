package publish

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/dick86114/applish/server/internal/atomicfile"
	"github.com/dick86114/applish/server/internal/manifest"
)

// Analytics storage constants. Daily summaries are bucketed by UTC+8 calendar
// day; install records are kept for 365 days and daily files for 400 days.
const (
	analyticsSchemaVersion        = 1
	analyticsInstallRetentionDays = 365
	analyticsDailyRetentionDays   = 400
)

// analyticsZone is the fixed UTC+8 day boundary used by the analytics store
// (no DST).
var analyticsZone = time.FixedZone("UTC+8", 8*60*60)

var analyticsDateRegex = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)

// Test-only seams (nil in production) for deterministically exercising the
// stat -> quarantine race windows in analytics file loading.
var (
	testAfterReadDailyOversizedStat func(path string)
	testBeforeQuarantineRename      func(path string)
	testBeforeQuarantineRestore     func(quarantinePath string)
	testAfterRestoreLstat           func(path, quarantinePath string)
	testQuarantineRestoreLink       func(oldname, newname string) error
)

// analyticsInstallsFile is <DataDir>/analytics/installs/<product>.json.
// Install keys are hex(sha256(installId))[:32]; the plaintext installId is
// never stored.
type analyticsInstallsFile struct {
	SchemaVersion int                         `json:"schemaVersion"`
	Installs      map[string]analyticsInstall `json:"installs"`
}

type analyticsInstall struct {
	Platform     string `json:"platform"`
	Arch         string `json:"arch"`
	OSVersion    string `json:"osVersion"`
	Locale       string `json:"locale"`
	FirstVersion string `json:"firstVersion"`
	FirstSeen    string `json:"firstSeen"`
	LastVersion  string `json:"lastVersion"`
	LastSeen     string `json:"lastSeen"`
}

// analyticsDailyFile is <DataDir>/analytics/daily/<product>/<YYYY-MM-DD>.json.
type analyticsDailyFile struct {
	SchemaVersion int                    `json:"schemaVersion"`
	Date          string                 `json:"date"`
	Active        map[string]string      `json:"active"`
	Updates       []analyticsUpdateEvent `json:"updates"`
	Downloads     map[string]int64       `json:"downloads"`
	Checks        map[string]int64       `json:"checks"`
	// DownloadLastAt stores the RFC3339 UTC timestamp of the most recent
	// counted download per downloads key so the admin API can report
	// lastDownloadedAt. It is internal storage detail (not an API field).
	DownloadLastAt map[string]string `json:"downloadLastAt,omitempty"`
}

type analyticsUpdateEvent struct {
	From        string `json:"from"`
	To          string `json:"to"`
	Platform    string `json:"platform"`
	Arch        string `json:"arch"`
	At          string `json:"at"`
	VersionCode int64  `json:"versionCode,omitempty"`
	// InstallKey is the hashed install key of the migrating device. It is
	// stored (like the daily active map keys) only to deduplicate
	// updateFunnel.updatedDevices; it is never exposed by the API.
	InstallKey string `json:"installKey,omitempty"`
}

func newAnalyticsDailyFile(date string) analyticsDailyFile {
	return analyticsDailyFile{
		SchemaVersion:  analyticsSchemaVersion,
		Date:           date,
		Active:         map[string]string{},
		Updates:        []analyticsUpdateEvent{},
		Downloads:      map[string]int64{},
		Checks:         map[string]int64{},
		DownloadLastAt: map[string]string{},
	}
}

func newAnalyticsInstallsFile() analyticsInstallsFile {
	return analyticsInstallsFile{
		SchemaVersion: analyticsSchemaVersion,
		Installs:      map[string]analyticsInstall{},
	}
}

func analyticsDayKey(t time.Time) string {
	return t.In(analyticsZone).Format("2006-01-02")
}

func analyticsDayTime(date string) (time.Time, bool) {
	t, err := time.ParseInLocation("2006-01-02", date, analyticsZone)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

func validAnalyticsDate(date string) bool {
	if !analyticsDateRegex.MatchString(date) {
		return false
	}
	_, ok := analyticsDayTime(date)
	return ok
}

func addAnalyticsDays(date string, n int) string {
	t, ok := analyticsDayTime(date)
	if !ok {
		return date
	}
	return t.AddDate(0, 0, n).Format("2006-01-02")
}

func analyticsDaysBetween(fromDate, toDate string) int {
	from, ok1 := analyticsDayTime(fromDate)
	to, ok2 := analyticsDayTime(toDate)
	if !ok1 || !ok2 {
		return 0
	}
	days := int(to.Sub(from).Hours() / 24)
	if days < 0 {
		return 0
	}
	return days
}

func decodeAnalyticsJSON(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(v); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("analytics file contains trailing data")
	}
	return nil
}

func encodeAnalyticsJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (s *Service) analyticsInstallsPath(product string) (string, error) {
	if !manifest.ValidProduct(product) {
		return "", fmt.Errorf("invalid product %q", product)
	}
	return safeJoin(s.cfg.DataDir, "analytics", "installs", product+".json")
}

func (s *Service) analyticsDailyDir(product string) (string, error) {
	if !manifest.ValidProduct(product) {
		return "", fmt.Errorf("invalid product %q", product)
	}
	return safeJoin(s.cfg.DataDir, "analytics", "daily", product)
}

func (s *Service) analyticsDailyPath(product, date string) (string, error) {
	if !validAnalyticsDate(date) {
		return "", fmt.Errorf("invalid analytics date %q", date)
	}
	return safeJoin(s.cfg.DataDir, "analytics", "daily", product, date+".json")
}

// quarantineOversizedAnalyticsFile moves an analytics file whose on-disk size
// exceeds DIST_ANALYTICS_MAX_FILE_BYTES aside to a unique timestamped name
// "<path>.oversized.<UTC timestamp>" (with a numeric suffix if that already
// exists) before it is parsed. The name is reserved atomically with
// O_CREATE|O_EXCL so same-second quarantines cannot overwrite earlier backups.
// This bounds memory/CPU spikes from legacy or manually-preseeded oversized
// files; the caller starts from an empty state for that path. Quarantined
// files are not covered by the 400-day daily cleanup and stay for operator
// inspection/removal.
//
// It returns true when the oversized file must be treated as absent (moved
// aside, or left in place unparsed because the rename failed); false when the
// path is now a normal-sized file (for example a concurrent atomic write
// replaced it while we were checking), in which case the caller should
// continue reading the current path. If the rename raced with a replacement
// and moved a now-valid small file, it is restored to path with a no-replace
// hard link (os.Link then os.Remove) so a newer concurrent write at path is
// never overwritten.
func (s *Service) quarantineOversizedAnalyticsFile(path, product, date, kind string) bool {
	limit := s.cfg.AnalyticsMaxFileBytes
	info, err := os.Stat(path)
	if err != nil || limit <= 0 || info.Size() <= limit {
		return false
	}
	quarantinePath, rerr := s.reserveOversizedQuarantinePath(path)
	if rerr != nil {
		// If a concurrent atomic replacement already put a small file in place
		// (or the file shrank), do not treat it as oversized; let the caller
		// read it. Otherwise the oversized file stays unparsed in place and
		// the next bounded flush overwrites it atomically.
		if cur, serr := os.Stat(path); serr == nil && cur.Size() <= limit {
			return false
		}
		s.warnAnalyticsThrottled("oversized_file:"+kind+":"+product+":"+date,
			"analytics file exceeds max file bytes and could not be moved aside; left in place unparsed and starting from empty state (a later flush overwrites it with bounded state)",
			"product", product, "kind", kind, "date", date, "size", info.Size(), "max_bytes", limit, "error", rerr)
		return true
	}
	if testBeforeQuarantineRename != nil {
		testBeforeQuarantineRename(path)
	}
	if rerr := os.Rename(path, quarantinePath); rerr != nil {
		_ = os.Remove(quarantinePath)
		if cur, serr := os.Stat(path); serr == nil && cur.Size() <= limit {
			return false
		}
		if _, serr := os.Stat(path); serr != nil && os.IsNotExist(serr) {
			// The path vanished concurrently (removed or renamed away): there
			// is no oversized file left to quarantine; do not report a spurious
			// rename failure. The caller re-stats and treats the path as absent.
			return false
		}
		s.warnAnalyticsThrottled("oversized_file:"+kind+":"+product+":"+date,
			"analytics file exceeds max file bytes and could not be moved aside; left in place unparsed and starting from empty state (a later flush overwrites it with bounded state)",
			"product", product, "kind", kind, "date", date, "size", info.Size(), "max_bytes", limit, "error", rerr)
		return true
	}
	// Guard the stat -> rename race: if the moved file turns out to be a small
	// replacement written concurrently (atomic rename by the flush worker),
	// restore it so a valid file is never lost/skipped.
	if moved, merr := os.Stat(quarantinePath); merr == nil && moved.Size() <= limit {
		if testBeforeQuarantineRestore != nil {
			testBeforeQuarantineRestore(quarantinePath)
		}
		if _, perr := os.Lstat(path); os.IsNotExist(perr) {
			if testAfterRestoreLstat != nil {
				testAfterRestoreLstat(path, quarantinePath)
			}
			// Use a hard link (no-replace semantics): if a concurrent writer
			// already placed a new file at path, os.Link fails with EEXIST and
			// never overwrites it. Only remove the quarantine name after the
			// link succeeds. A same-directory hard link is required; filesystems
			// without hard-link support (FAT/exFAT/SMB/FUSE etc. returning
			// EPERM/ENOTSUP) keep the valid small file at the quarantine name,
			// so the current path starts absent/empty until the next flush and
			// operators can restore the quarantine file manually.
			linkFn := os.Link
			if testQuarantineRestoreLink != nil {
				linkFn = testQuarantineRestoreLink
			}
			lerr := linkFn(quarantinePath, path)
			if lerr == nil {
				if remErr := os.Remove(quarantinePath); remErr != nil {
					s.warnAnalyticsThrottled("oversized_file_race:"+kind+":"+product+":"+date,
						"analytics file quarantine raced with a concurrent replacement; valid file restored at current path but the quarantine link could not be removed",
						"product", product, "kind", kind, "date", date)
				}
				return false
			}
			if !errors.Is(lerr, os.ErrExist) {
				s.warnAnalyticsThrottled("oversized_file_race:"+kind+":"+product+":"+date,
					"analytics file quarantine restore hard link failed (filesystem may not support hard links); current path is absent, valid small file kept at .oversized quarantine for manual recovery and today starts empty until next flush",
					"product", product, "kind", kind, "date", date, "error", lerr,
					"quarantine_file", filepath.Base(quarantinePath))
				return false
			}
		}
		s.warnAnalyticsThrottled("oversized_file_race:"+kind+":"+product+":"+date,
			"analytics file quarantine raced with a concurrent replacement; current path left in place",
			"product", product, "kind", kind, "date", date)
		return false
	}
	s.warnAnalyticsThrottled("oversized_file:"+kind+":"+product+":"+date,
		"analytics file exceeds max file bytes; moved aside as .oversized quarantine file and starting from empty state",
		"product", product, "kind", kind, "date", date, "size", info.Size(), "max_bytes", limit,
		"quarantine_file", filepath.Base(quarantinePath))
	return true
}

// reserveOversizedQuarantinePath atomically claims a not-yet-existing
// timestamped quarantine path next to path using O_CREATE|O_EXCL, so two
// same-second quarantines (or concurrent writers) can never collide or
// overwrite an earlier backup. Existing names advance to a numeric suffix;
// any other error (for example a read-only directory) is returned instead of
// being mistaken for an existing name.
func (s *Service) reserveOversizedQuarantinePath(path string) (string, error) {
	stamp := s.now().UTC().Format("20060102T150405Z")
	base := path + ".oversized." + stamp
	var lastErr error
	for i := 0; i < 10000; i++ {
		candidate := base
		if i > 0 {
			candidate = fmt.Sprintf("%s.%d", base, i)
		}
		f, err := os.OpenFile(candidate, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			if cerr := f.Close(); cerr != nil {
				_ = os.Remove(candidate)
				return "", cerr
			}
			return candidate, nil
		}
		lastErr = err
		if errors.Is(err, os.ErrExist) {
			continue
		}
		return "", err
	}
	return "", fmt.Errorf("could not reserve unique quarantine path (%d candidates tried): %w", 10000, lastErr)
}

// readInstallsFile loads <analytics>/installs/<product>.json. Missing,
// unreadable, corrupt or oversized files yield a fresh empty structure.
func (s *Service) readInstallsFile(product string) analyticsInstallsFile {
	fresh := newAnalyticsInstallsFile()
	path, err := s.analyticsInstallsPath(product)
	if err != nil {
		return fresh
	}
	if s.quarantineOversizedAnalyticsFile(path, product, "", "installs") {
		return fresh
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return fresh
	}
	if err != nil {
		s.log.Warn("ignoring unreadable analytics installs file", "product", product, "error", err)
		return fresh
	}
	var parsed analyticsInstallsFile
	if err := decodeAnalyticsJSON(data, &parsed); err != nil {
		s.log.Warn("ignoring corrupt analytics installs file", "product", product, "error", err)
		return fresh
	}
	if parsed.SchemaVersion != analyticsSchemaVersion {
		s.log.Warn("ignoring analytics installs file with unsupported schemaVersion", "product", product, "schemaVersion", parsed.SchemaVersion)
		return fresh
	}
	if parsed.Installs == nil {
		parsed.Installs = map[string]analyticsInstall{}
	}
	return parsed
}

// trimInstallsCaps enforces the configured installs map cap by dropping the
// oldest records (by lastSeen, ties broken lexicographically by hashed key).
func trimInstallsCaps(doc *analyticsInstallsFile, maxInstalls int) bool {
	if maxInstalls <= 0 || len(doc.Installs) <= maxInstalls {
		return false
	}
	keys := sortedInstallKeysByAge(doc.Installs)
	drop := len(keys) - maxInstalls
	for _, k := range keys[:drop] {
		delete(doc.Installs, k)
	}
	return true
}

func sortedInstallKeysByAge(installs map[string]analyticsInstall) []string {
	keys := make([]string, 0, len(installs))
	for k := range installs {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		ti, erri := time.Parse(time.RFC3339, installs[keys[i]].LastSeen)
		tj, errj := time.Parse(time.RFC3339, installs[keys[j]].LastSeen)
		if erri != nil {
			ti = time.Time{}
		}
		if errj != nil {
			tj = time.Time{}
		}
		if !ti.Equal(tj) {
			return ti.Before(tj)
		}
		return keys[i] < keys[j]
	})
	return keys
}

// writeInstallsFile writes the bounded installs document. The returned bool
// reports whether the document had to be trimmed for map caps or file size (and
// therefore differs from the caller's input copy) so the in-memory state can be
// converged to what was persisted.
func (s *Service) writeInstallsFile(product string, doc analyticsInstallsFile) (bool, error) {
	path, err := s.analyticsInstallsPath(product)
	if err != nil {
		return false, err
	}
	doc.SchemaVersion = analyticsSchemaVersion
	if doc.Installs == nil {
		doc.Installs = map[string]analyticsInstall{}
	}
	trimmed := trimInstallsCaps(&doc, s.cfg.AnalyticsMaxInstalls)
	if trimmed {
		s.warnAnalyticsThrottled("installs_cap_write:"+product,
			"analytics installs exceeded configured cap; trimming oldest records to cap",
			"product", product, "limit", s.cfg.AnalyticsMaxInstalls)
	}
	data, sizeTrimmed, err := s.encodeInstallsBounded(product, &doc)
	if err != nil {
		return trimmed || sizeTrimmed, fmt.Errorf("encode analytics installs: %w", err)
	}
	if err := atomicfile.WriteFile(path, data, 0o600); err != nil {
		return trimmed || sizeTrimmed, fmt.Errorf("write analytics installs: %w", err)
	}
	return trimmed || sizeTrimmed, nil
}

// encodeInstallsBounded encodes doc and, if the configured file-size cap is
// exceeded, evicts the oldest install records (by lastSeen) from the copy until
// it fits. The per-product map cap normally keeps files well below the limit;
// this is the hard safety net. The returned bool reports whether any records
// were evicted.
func (s *Service) encodeInstallsBounded(product string, doc *analyticsInstallsFile) ([]byte, bool, error) {
	limit := s.cfg.AnalyticsMaxFileBytes
	trimmed := false
	for {
		data, err := encodeAnalyticsJSON(*doc)
		if err != nil {
			return nil, trimmed, err
		}
		if limit <= 0 || int64(len(data)) <= limit {
			return data, trimmed, nil
		}
		if len(doc.Installs) == 0 {
			return nil, trimmed, fmt.Errorf("analytics installs document exceeds max file bytes (%d)", limit)
		}
		keys := sortedInstallKeysByAge(doc.Installs)
		drop := len(keys)/4 + 1
		if drop > len(keys) {
			drop = len(keys)
		}
		for _, k := range keys[:drop] {
			delete(doc.Installs, k)
		}
		trimmed = true
		s.warnAnalyticsThrottled("installs_file_size:"+product,
			"analytics installs file exceeds size limit; evicting oldest records",
			"product", product, "max_bytes", limit, "remaining", len(doc.Installs))
	}
}

func (s *Service) readDailyForUpdate(product, date string) analyticsDailyFile {
	fresh := newAnalyticsDailyFile(date)
	path, err := s.analyticsDailyPath(product, date)
	if err != nil {
		return fresh
	}
	if s.quarantineOversizedAnalyticsFile(path, product, date, "daily") {
		return fresh
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return fresh
	}
	if err != nil {
		s.log.Warn("ignoring unreadable analytics daily file", "product", product, "date", date, "error", err)
		return fresh
	}
	var parsed analyticsDailyFile
	if err := decodeAnalyticsJSON(data, &parsed); err != nil {
		s.log.Warn("ignoring corrupt analytics daily file", "product", product, "date", date, "error", err)
		return fresh
	}
	if parsed.SchemaVersion != analyticsSchemaVersion || parsed.Date != date {
		s.log.Warn("ignoring mismatched analytics daily file", "product", product, "date", date)
		return fresh
	}
	if parsed.Active == nil {
		parsed.Active = map[string]string{}
	}
	if parsed.Downloads == nil {
		parsed.Downloads = map[string]int64{}
	}
	if parsed.Checks == nil {
		parsed.Checks = map[string]int64{}
	}
	if parsed.Updates == nil {
		parsed.Updates = []analyticsUpdateEvent{}
	}
	if parsed.DownloadLastAt == nil {
		parsed.DownloadLastAt = map[string]string{}
	}
	return parsed
}

// trimDailyCaps enforces the configured daily map/array caps on doc in place.
// Updates keep the newest events (oldest entries are dropped from the head).
// Active/Downloads/Checks have no per-key timestamp suitable for ordering, so
// excess keys are dropped deterministically in ascending lexicographic key
// order (the lexicographically largest keys are kept). Callers log when this
// returns true.
func trimDailyCaps(doc *analyticsDailyFile, maxActive, maxUpdates, maxCheckKeys, maxDownloadKeys int) bool {
	changed := false
	if maxUpdates > 0 && len(doc.Updates) > maxUpdates {
		drop := len(doc.Updates) - maxUpdates
		doc.Updates = append([]analyticsUpdateEvent(nil), doc.Updates[drop:]...)
		changed = true
	}
	if maxActive > 0 && len(doc.Active) > maxActive {
		drop := len(doc.Active) - maxActive
		keys := sortedMapKeys(doc.Active)
		for _, k := range keys[:drop] {
			delete(doc.Active, k)
		}
		changed = true
	}
	if maxDownloadKeys > 0 && len(doc.Downloads) > maxDownloadKeys {
		drop := len(doc.Downloads) - maxDownloadKeys
		keys := sortedMapKeys(doc.Downloads)
		for _, k := range keys[:drop] {
			delete(doc.Downloads, k)
			delete(doc.DownloadLastAt, k)
		}
		changed = true
	}
	if maxCheckKeys > 0 && len(doc.Checks) > maxCheckKeys {
		drop := len(doc.Checks) - maxCheckKeys
		keys := sortedMapKeys(doc.Checks)
		for _, k := range keys[:drop] {
			delete(doc.Checks, k)
		}
		changed = true
	}
	return changed
}

func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func (s *Service) writeDailyFile(product, date string, doc analyticsDailyFile) (bool, error) {
	dir, err := s.analyticsDailyDir(product)
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, fmt.Errorf("create analytics daily directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return false, fmt.Errorf("chmod analytics daily directory: %w", err)
	}
	path, err := s.analyticsDailyPath(product, date)
	if err != nil {
		return false, err
	}
	doc.SchemaVersion = analyticsSchemaVersion
	doc.Date = date
	if doc.Active == nil {
		doc.Active = map[string]string{}
	}
	if doc.Updates == nil {
		doc.Updates = []analyticsUpdateEvent{}
	}
	if doc.Downloads == nil {
		doc.Downloads = map[string]int64{}
	}
	if doc.Checks == nil {
		doc.Checks = map[string]int64{}
	}
	cfg := s.cfg
	trimmed := trimDailyCaps(&doc, cfg.AnalyticsMaxActive, cfg.AnalyticsMaxUpdates, cfg.AnalyticsMaxCheckKeys, cfg.AnalyticsMaxDownloadKeys)
	if trimmed {
		s.warnAnalyticsThrottled("daily_cap_write:"+product+":"+date,
			"analytics daily document exceeded configured caps; trimming entries",
			"product", product, "date", date)
	}
	data, sizeTrimmed, err := s.encodeDailyBounded(product, date, &doc)
	if err != nil {
		return trimmed || sizeTrimmed, fmt.Errorf("encode analytics daily: %w", err)
	}
	if err := atomicfile.WriteFile(path, data, 0o600); err != nil {
		return trimmed || sizeTrimmed, fmt.Errorf("write analytics daily: %w", err)
	}
	s.invalidateAnalyticsDailyCache(path)
	return trimmed || sizeTrimmed, nil
}

// encodeDailyBounded encodes doc and trims entries until the configured
// file-size cap is met, in priority order: updates from the head (oldest
// first, keeping the newest events), then active keys, downloads and checks in
// ascending lexicographic key order. The returned bool reports whether anything
// was trimmed. The map caps normally keep daily files well below the limit; this
// is the hard safety net against oversized documents.
func (s *Service) encodeDailyBounded(product, date string, doc *analyticsDailyFile) ([]byte, bool, error) {
	limit := s.cfg.AnalyticsMaxFileBytes
	trimmed := false
	for {
		data, err := encodeAnalyticsJSON(*doc)
		if err != nil {
			return nil, trimmed, err
		}
		if limit <= 0 || int64(len(data)) <= limit {
			return data, trimmed, nil
		}
		switch {
		case len(doc.Updates) > 0:
			drop := len(doc.Updates)/4 + 1
			if drop > len(doc.Updates) {
				drop = len(doc.Updates)
			}
			doc.Updates = append([]analyticsUpdateEvent(nil), doc.Updates[drop:]...)
			trimmed = true
			s.warnAnalyticsThrottled("daily_file_size_updates:"+product+":"+date,
				"analytics daily file exceeds size limit; trimming oldest update events",
				"product", product, "date", date, "max_bytes", limit, "remaining", len(doc.Updates))
		case len(doc.Active) > 0:
			s.dropStringMapKeys(doc.Active, len(doc.Active)/4+1)
			trimmed = true
			s.warnAnalyticsThrottled("daily_file_size_active:"+product+":"+date,
				"analytics daily file exceeds size limit; trimming active entries",
				"product", product, "date", date, "max_bytes", limit, "remaining", len(doc.Active))
		case len(doc.Downloads) > 0:
			dropped := s.dropInt64MapKeys(doc.Downloads, len(doc.Downloads)/4+1)
			for _, k := range dropped {
				delete(doc.DownloadLastAt, k)
			}
			trimmed = true
			s.warnAnalyticsThrottled("daily_file_size_downloads:"+product+":"+date,
				"analytics daily file exceeds size limit; trimming download counters",
				"product", product, "date", date, "max_bytes", limit, "remaining", len(doc.Downloads))
		case len(doc.Checks) > 0:
			s.dropInt64MapKeys(doc.Checks, len(doc.Checks)/4+1)
			trimmed = true
			s.warnAnalyticsThrottled("daily_file_size_checks:"+product+":"+date,
				"analytics daily file exceeds size limit; trimming check counters",
				"product", product, "date", date, "max_bytes", limit, "remaining", len(doc.Checks))
		default:
			return nil, trimmed, fmt.Errorf("analytics daily document exceeds max file bytes (%d)", limit)
		}
	}
}

func (s *Service) dropStringMapKeys(m map[string]string, drop int) {
	keys := sortedMapKeys(m)
	if drop > len(keys) {
		drop = len(keys)
	}
	for _, k := range keys[:drop] {
		delete(m, k)
	}
}

func (s *Service) dropInt64MapKeys(m map[string]int64, drop int) []string {
	keys := sortedMapKeys(m)
	if drop > len(keys) {
		drop = len(keys)
	}
	dropped := append([]string(nil), keys[:drop]...)
	for _, k := range dropped {
		delete(m, k)
	}
	return dropped
}

// analyticsDailyCacheEntry caches a parsed daily file keyed by its mtime/size.
type analyticsDailyCacheEntry struct {
	modTime time.Time
	size    int64
	doc     *analyticsDailyFile
}

func (s *Service) invalidateAnalyticsDailyCache(path string) {
	s.analyticsCacheMu.Lock()
	defer s.analyticsCacheMu.Unlock()
	if s.analyticsCache != nil {
		delete(s.analyticsCache, path)
	}
}

// readDailyCached returns the parsed daily file at path, reusing the cached
// value when the file's mtime and size are unchanged. The returned document is
// shared and must not be mutated. Oversized files are quarantined, but a
// concurrent atomic replacement with a valid small file is re-read instead of
// being skipped (the stat -> quarantine -> stat TOCTOU window).
func (s *Service) readDailyCached(path, product, date string) (*analyticsDailyFile, error) {
	limit := s.cfg.AnalyticsMaxFileBytes
	var info os.FileInfo
	for attempt := 0; ; attempt++ {
		var err error
		info, err = os.Stat(path)
		if err != nil {
			if !os.IsNotExist(err) {
				s.log.Warn("ignoring unreadable analytics daily file", "product", product, "date", date, "error", err)
			}
			return nil, err
		}
		if limit <= 0 || info.Size() <= limit {
			break
		}
		if testAfterReadDailyOversizedStat != nil {
			testAfterReadDailyOversizedStat(path)
		}
		quarantined := s.quarantineOversizedAnalyticsFile(path, product, date, "daily")
		s.invalidateAnalyticsDailyCache(path)
		if !quarantined {
			// A concurrent write replaced the file with a normal-sized one (or
			// the rename failed and the file shrank); re-stat and continue.
			if attempt >= 2 {
				return nil, os.ErrNotExist
			}
			continue
		}
		// Quarantine succeeded: a fresh valid file may have been written since;
		// re-stat and serve it if present, otherwise treat as absent/empty.
		info, err = os.Stat(path)
		if err != nil {
			if !os.IsNotExist(err) {
				s.log.Warn("ignoring unreadable analytics daily file", "product", product, "date", date, "error", err)
			}
			return nil, err
		}
		if info.Size() > limit {
			// Still oversized (e.g. rename failed): do not parse it.
			return nil, os.ErrNotExist
		}
		break
	}
	s.analyticsCacheMu.Lock()
	if entry, ok := s.analyticsCache[path]; ok && entry.modTime.Equal(info.ModTime()) && entry.size == info.Size() {
		s.analyticsCacheMu.Unlock()
		return entry.doc, nil
	}
	s.analyticsCacheMu.Unlock()

	data, err := os.ReadFile(path)
	if err != nil {
		s.log.Warn("ignoring unreadable analytics daily file", "product", product, "date", date, "error", err)
		return nil, err
	}
	var parsed analyticsDailyFile
	if err := decodeAnalyticsJSON(data, &parsed); err != nil {
		s.log.Warn("ignoring corrupt analytics daily file", "product", product, "date", date, "error", err)
		return nil, err
	}
	if parsed.SchemaVersion != analyticsSchemaVersion || parsed.Date != date {
		s.log.Warn("ignoring mismatched analytics daily file", "product", product, "date", date)
		return nil, errors.New("mismatched analytics daily file")
	}
	if parsed.Active == nil {
		parsed.Active = map[string]string{}
	}
	if parsed.Downloads == nil {
		parsed.Downloads = map[string]int64{}
	}
	if parsed.Checks == nil {
		parsed.Checks = map[string]int64{}
	}
	if parsed.Updates == nil {
		parsed.Updates = []analyticsUpdateEvent{}
	}
	if parsed.DownloadLastAt == nil {
		parsed.DownloadLastAt = map[string]string{}
	}
	doc := &parsed
	s.analyticsCacheMu.Lock()
	if s.analyticsCache == nil {
		s.analyticsCache = map[string]analyticsDailyCacheEntry{}
	}
	s.analyticsCache[path] = analyticsDailyCacheEntry{modTime: info.ModTime(), size: info.Size(), doc: doc}
	s.analyticsCacheMu.Unlock()
	return doc, nil
}

// loadAnalyticsDailyFiles loads every valid daily file for product. Corrupt or
// mismatched files are logged and skipped so analytics queries stay available.
func (s *Service) loadAnalyticsDailyFiles(product string) map[string]*analyticsDailyFile {
	// Visible to REST/admin queries: flush pending in-memory updates for this
	// product before reading the persisted daily files.
	_ = s.flushAnalyticsProduct(product)
	return s.loadAnalyticsDailyFilesNoFlush(product)
}

// loadAnalyticsDailyFilesNoFlush is loadAnalyticsDailyFiles without the
// flush; ComputeAnalytics calls the range-bounded variant while holding the
// business product lock after flushing before taking that lock (avoids holding
// the business lock during disk flushes/fsync). This unbounded helper remains
// for callers/tests that need every daily document.
func (s *Service) loadAnalyticsDailyFilesNoFlush(product string) map[string]*analyticsDailyFile {
	return s.loadAnalyticsDailyFilesInRangeNoFlush(product, "", "")
}

// loadAnalyticsDailyFilesInRangeNoFlush loads only daily files whose date is in
// [startDate, endDate] (UTC+8 YYYY-MM-DD, inclusive; an empty bound is open).
// Files outside the requested range are skipped without stat/read/parse; an
// oversized file outside the range is therefore not quarantined by a query
// (startup cleanup still scans and quarantines every retained daily file).
// Corrupt/mismatched in-range files are logged and skipped as before.
func (s *Service) loadAnalyticsDailyFilesInRangeNoFlush(product, startDate, endDate string) map[string]*analyticsDailyFile {
	out := map[string]*analyticsDailyFile{}
	dir, err := s.analyticsDailyDir(product)
	if err != nil {
		return out
	}
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return out
	}
	if err != nil {
		s.log.Warn("failed to read analytics daily directory", "product", product, "error", err)
		return out
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		date := strings.TrimSuffix(entry.Name(), ".json")
		if !validAnalyticsDate(date) {
			continue
		}
		if startDate != "" && date < startDate {
			continue
		}
		if endDate != "" && date > endDate {
			continue
		}
		path, perr := s.analyticsDailyPath(product, date)
		if perr != nil {
			continue
		}
		doc, rerr := s.readDailyCached(path, product, date)
		if rerr != nil {
			continue
		}
		out[date] = doc
	}
	return out
}

// telemetryEvent is a validated heartbeat ready to be persisted.
type telemetryEvent struct {
	Product     string
	Platform    string
	InstallKey  string
	AppVersion  string
	VersionCode int64
	Arch        string
	OSVersion   string
	Locale      string
}

// recordTelemetry applies a validated heartbeat to the in-memory analytics
// state. Writes are coalesced into batched flushes by analyticsManager (or
// flushed inline when DIST_ANALYTICS_SYNC_WRITES=true). Any failure is logged
// and never affects the client.
func (s *Service) recordTelemetry(ev telemetryEvent) {
	if s.analytics == nil {
		return
	}
	s.analytics.applyTelemetry(ev)
}

// recordDownload increments the daily download counter for
// platform/version/filename/source.
func (s *Service) recordDownload(product, platform, version, filename, source string, at time.Time) {
	if s.analytics == nil || s.cfg.AnalyticsCountsDisabled {
		return
	}
	s.analytics.applyDownload(product, platform, version, filename, source, at)
}

// recordCheck increments the daily update-check counter for platform/version.
func (s *Service) recordCheck(product, platform, version string, at time.Time) {
	if s.analytics == nil || s.cfg.AnalyticsCountsDisabled {
		return
	}
	s.analytics.applyCheck(product, platform, version, at)
}

// runStartupAnalyticsCleanup prunes expired install records and daily files and
// rewrites documents that exceed configured caps for every effective product.
// Failures are logged and never block startup. It runs before the analytics
// manager is created, so it operates directly on persisted files.
func (s *Service) runStartupAnalyticsCleanup() {
	now := s.now()
	for _, product := range s.productIDs() {
		unlock := s.locks.Lock(product)
		s.cleanupAnalyticsLocked(product, now)
		unlock()
	}
}

// cleanupAnalyticsLocked prunes install records whose lastSeen is older than
// 365 days, removes daily files outside the 400-day retention window, and
// converges legacy/oversized documents that exceed configured caps (or are
// quarantined when larger than DIST_ANALYTICS_MAX_FILE_BYTES).
func (s *Service) cleanupAnalyticsLocked(product string, now time.Time) {
	if path, err := s.analyticsInstallsPath(product); err == nil {
		if s.quarantineOversizedAnalyticsFile(path, product, "", "installs") {
			// Oversized legacy installs file was moved aside; startup starts
			// from an empty installs state for this product.
		} else if data, rerr := os.ReadFile(path); rerr == nil {
			var parsed analyticsInstallsFile
			if derr := decodeAnalyticsJSON(data, &parsed); derr != nil || parsed.SchemaVersion != analyticsSchemaVersion {
				if derr != nil {
					s.log.Warn("skipping corrupt analytics installs file during cleanup", "product", product, "error", derr)
				} else {
					s.log.Warn("skipping analytics installs file with unsupported schemaVersion during cleanup", "product", product)
				}
			} else if parsed.Installs != nil {
				cutoff := now.Add(-analyticsInstallRetentionDays * 24 * time.Hour)
				removed := 0
				for key, rec := range parsed.Installs {
					if t, perr := time.Parse(time.RFC3339, rec.LastSeen); perr == nil && t.Before(cutoff) {
						delete(parsed.Installs, key)
						removed++
					}
				}
				trimmed := trimInstallsCaps(&parsed, s.cfg.AnalyticsMaxInstalls)
				needsRewrite := removed > 0 || trimmed
				if !needsRewrite && s.cfg.AnalyticsMaxFileBytes > 0 {
					// Entry caps may be satisfied yet the re-encoded document can
					// still exceed the byte cap; detect it by real encoded size.
					if data, eerr := encodeAnalyticsJSON(parsed); eerr == nil && int64(len(data)) > s.cfg.AnalyticsMaxFileBytes {
						needsRewrite = true
					}
				}
				if needsRewrite {
					if _, werr := s.writeInstallsFile(product, parsed); werr != nil {
						s.log.Warn("failed to write pruned/trimmed analytics installs", "product", product, "error", werr)
					} else {
						s.log.Info("analytics installs cleaned up", "product", product,
							"removedExpired", removed, "trimmedToCap", trimmed,
							"remaining", len(parsed.Installs))
					}
				}
			}
		} else if !os.IsNotExist(rerr) {
			s.log.Warn("failed to read analytics installs file during cleanup", "product", product, "error", rerr)
		}
	}

	dir, err := s.analyticsDailyDir(product)
	if err != nil {
		return
	}
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		s.log.Warn("failed to read analytics daily directory during cleanup", "product", product, "error", err)
		return
	}
	today := analyticsDayKey(now)
	cutoffDate := addAnalyticsDays(today, -(analyticsDailyRetentionDays - 1))
	removed := 0
	trimmedCount := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		date := strings.TrimSuffix(entry.Name(), ".json")
		if !validAnalyticsDate(date) {
			continue
		}
		path, perr := s.analyticsDailyPath(product, date)
		if perr != nil {
			continue
		}
		if date < cutoffDate {
			if rerr := os.Remove(path); rerr != nil && !os.IsNotExist(rerr) {
				s.log.Warn("failed to remove expired analytics daily file", "product", product, "date", date, "error", rerr)
				continue
			}
			_ = atomicfile.SyncDir(dir)
			s.invalidateAnalyticsDailyCache(path)
			removed++
			continue
		}
		// Retained daily files: quarantine oversized files and trim documents
		// that exceed configured caps (or whose re-encoded size exceeds the
		// file byte cap) so legacy/manual oversized state converges.
		doc := s.readDailyForUpdate(product, date)
		trimmedCaps := trimDailyCaps(&doc, s.cfg.AnalyticsMaxActive, s.cfg.AnalyticsMaxUpdates, s.cfg.AnalyticsMaxCheckKeys, s.cfg.AnalyticsMaxDownloadKeys)
		needsRewrite := trimmedCaps
		if !needsRewrite && s.cfg.AnalyticsMaxFileBytes > 0 {
			if data, eerr := encodeAnalyticsJSON(doc); eerr == nil && int64(len(data)) > s.cfg.AnalyticsMaxFileBytes {
				needsRewrite = true
			}
		}
		if !needsRewrite {
			continue
		}
		if _, werr := s.writeDailyFile(product, date, doc); werr != nil {
			s.log.Warn("failed to write trimmed analytics daily file", "product", product, "date", date, "error", werr)
			continue
		}
		trimmedCount++
	}
	if removed > 0 {
		s.log.Info("analytics daily files pruned", "product", product, "removed", removed)
	}
	if trimmedCount > 0 {
		s.log.Info("analytics daily files trimmed to caps", "product", product, "files", trimmedCount)
	}
}
