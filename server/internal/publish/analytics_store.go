package publish

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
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

// readInstallsFileLocked loads <analytics>/installs/<product>.json. Missing,
// unreadable or corrupt files yield a fresh empty structure (caller logs).
func (s *Service) readInstallsFile(product string) analyticsInstallsFile {
	fresh := newAnalyticsInstallsFile()
	path, err := s.analyticsInstallsPath(product)
	if err != nil {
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

func (s *Service) writeInstallsFile(product string, doc analyticsInstallsFile) error {
	path, err := s.analyticsInstallsPath(product)
	if err != nil {
		return err
	}
	doc.SchemaVersion = analyticsSchemaVersion
	if doc.Installs == nil {
		doc.Installs = map[string]analyticsInstall{}
	}
	data, err := s.encodeInstallsBounded(product, &doc)
	if err != nil {
		return fmt.Errorf("encode analytics installs: %w", err)
	}
	if err := atomicfile.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("write analytics installs: %w", err)
	}
	return nil
}

// encodeInstallsBounded encodes doc and, if the configured file-size cap is
// exceeded, evicts the oldest install records (by lastSeen) until it fits. The
// per-product map cap normally keeps files well below the limit; this is the
// hard safety net.
func (s *Service) encodeInstallsBounded(product string, doc *analyticsInstallsFile) ([]byte, error) {
	limit := s.cfg.AnalyticsMaxFileBytes
	for {
		data, err := encodeAnalyticsJSON(*doc)
		if err != nil {
			return nil, err
		}
		if limit <= 0 || int64(len(data)) <= limit {
			return data, nil
		}
		if len(doc.Installs) == 0 {
			return nil, fmt.Errorf("analytics installs document exceeds max file bytes (%d)", limit)
		}
		keys := make([]string, 0, len(doc.Installs))
		for k := range doc.Installs {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			ti, erri := time.Parse(time.RFC3339, doc.Installs[keys[i]].LastSeen)
			tj, errj := time.Parse(time.RFC3339, doc.Installs[keys[j]].LastSeen)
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
		drop := len(keys)/4 + 1
		if drop > len(keys) {
			drop = len(keys)
		}
		for _, k := range keys[:drop] {
			delete(doc.Installs, k)
		}
		s.warnAnalyticsThrottled("installs_file_size",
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

func (s *Service) writeDailyFile(product, date string, doc analyticsDailyFile) error {
	dir, err := s.analyticsDailyDir(product)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create analytics daily directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("chmod analytics daily directory: %w", err)
	}
	path, err := s.analyticsDailyPath(product, date)
	if err != nil {
		return err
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
	data, err := s.encodeDailyBounded(product, date, &doc)
	if err != nil {
		return fmt.Errorf("encode analytics daily: %w", err)
	}
	if err := atomicfile.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("write analytics daily: %w", err)
	}
	s.invalidateAnalyticsDailyCache(path)
	return nil
}

// encodeDailyBounded encodes doc and trims entries (updates tail, then active
// keys, downloads, checks) until the configured file-size cap is met. The map
// caps normally keep daily files well below the limit; this is the hard safety
// net against oversized documents.
func (s *Service) encodeDailyBounded(product, date string, doc *analyticsDailyFile) ([]byte, error) {
	limit := s.cfg.AnalyticsMaxFileBytes
	for {
		data, err := encodeAnalyticsJSON(*doc)
		if err != nil {
			return nil, err
		}
		if limit <= 0 || int64(len(data)) <= limit {
			return data, nil
		}
		switch {
		case len(doc.Updates) > 0:
			drop := len(doc.Updates)/4 + 1
			doc.Updates = doc.Updates[:len(doc.Updates)-drop]
			s.warnAnalyticsThrottled("daily_file_size_updates",
				"analytics daily file exceeds size limit; trimming update events",
				"product", product, "date", date, "max_bytes", limit)
		case len(doc.Active) > 0:
			s.dropStringMapKeys(doc.Active, len(doc.Active)/4+1)
			s.warnAnalyticsThrottled("daily_file_size_active",
				"analytics daily file exceeds size limit; trimming active entries",
				"product", product, "date", date, "max_bytes", limit)
		case len(doc.Downloads) > 0:
			dropped := s.dropInt64MapKeys(doc.Downloads, len(doc.Downloads)/4+1)
			for _, k := range dropped {
				delete(doc.DownloadLastAt, k)
			}
			s.warnAnalyticsThrottled("daily_file_size_downloads",
				"analytics daily file exceeds size limit; trimming download counters",
				"product", product, "date", date, "max_bytes", limit)
		case len(doc.Checks) > 0:
			s.dropInt64MapKeys(doc.Checks, len(doc.Checks)/4+1)
			s.warnAnalyticsThrottled("daily_file_size_checks",
				"analytics daily file exceeds size limit; trimming check counters",
				"product", product, "date", date, "max_bytes", limit)
		default:
			return nil, fmt.Errorf("analytics daily document exceeds max file bytes (%d)", limit)
		}
	}
}

func (s *Service) dropStringMapKeys(m map[string]string, drop int) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if drop > len(keys) {
		drop = len(keys)
	}
	for _, k := range keys[:drop] {
		delete(m, k)
	}
}

func (s *Service) dropInt64MapKeys(m map[string]int64, drop int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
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
// shared and must not be mutated.
func (s *Service) readDailyCached(path, product, date string) (*analyticsDailyFile, error) {
	info, err := os.Stat(path)
	if err != nil {
		if !os.IsNotExist(err) {
			s.log.Warn("ignoring unreadable analytics daily file", "product", product, "date", date, "error", err)
		}
		return nil, err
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

// runStartupAnalyticsCleanup prunes expired install records and daily files
// for every effective product. Failures are logged and never block startup.
func (s *Service) runStartupAnalyticsCleanup() {
	if s.analytics != nil {
		_ = s.analytics.flushAll()
		s.analytics.forgetAll()
	}
	now := s.now()
	for _, product := range s.productIDs() {
		unlock := s.locks.Lock(product)
		s.cleanupAnalyticsLocked(product, now)
		unlock()
	}
}

// cleanupAnalyticsLocked prunes install records whose lastSeen is older than
// 365 days and removes daily files outside the 400-day retention window.
func (s *Service) cleanupAnalyticsLocked(product string, now time.Time) {
	if path, err := s.analyticsInstallsPath(product); err == nil {
		data, rerr := os.ReadFile(path)
		if rerr == nil {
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
				if removed > 0 {
					if werr := s.writeInstallsFile(product, parsed); werr != nil {
						s.log.Warn("failed to write pruned analytics installs", "product", product, "error", werr)
					} else {
						s.log.Info("analytics installs pruned", "product", product, "removed", removed)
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
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		date := strings.TrimSuffix(entry.Name(), ".json")
		if !validAnalyticsDate(date) || date >= cutoffDate {
			continue
		}
		path, perr := s.analyticsDailyPath(product, date)
		if perr != nil {
			continue
		}
		if rerr := os.Remove(path); rerr != nil && !os.IsNotExist(rerr) {
			s.log.Warn("failed to remove expired analytics daily file", "product", product, "date", date, "error", rerr)
			continue
		}
		_ = atomicfile.SyncDir(dir)
		s.invalidateAnalyticsDailyCache(path)
		removed++
	}
	if removed > 0 {
		s.log.Info("analytics daily files pruned", "product", product, "removed", removed)
	}
}
