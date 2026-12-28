package publish

import (
	"container/list"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dick86114/applish/server/internal/manifest"
)

// Analytics writer hardening constants.
const (
	// analyticsMaxUpdatesPerInstallPerDay caps how many version-migration
	// events one hashed install key can contribute to a daily file. A client
	// that rapidly alternates between versions can therefore only fill a tiny
	// bounded prefix of the updates array.
	analyticsMaxUpdatesPerInstallPerDay = 4
	// analyticsUpdateCoalesceWindow folds repeated identical
	// (installKey, from, to, platform) migration transitions into one event.
	analyticsUpdateCoalesceWindow = 10 * time.Minute
	// analyticsMaxObservedCheckVersionsPerPlatform bounds the in-memory
	// fallback whitelist for check versions that are not (or no longer) in
	// published manifests. Published versions are always accepted separately.
	analyticsMaxObservedCheckVersionsPerPlatform = 64
	// analyticsKnownVersionsCacheTTL refreshes the manifest-derived version
	// whitelist even if no publish/rollback invalidation happened.
	analyticsKnownVersionsCacheTTL = 60 * time.Second
	// analyticsWarnInterval throttles repeated limit/eviction warnings.
	analyticsWarnInterval = 10 * time.Second
)

// Test-only seams (nil in production) used to deterministically exercise the
// generation/barrier checks around post-flush convergence and the manifest
// version-whitelist scan cache.
var (
	testConvergeInstallsBeforeRecheck func(product string)
	testConvergeDailyBeforeRecheck    func(product, date string)
	testKnownVersionsScanBeforeCache  func(product string)
)

// analyticsManager owns the in-memory analytics aggregation state. It uses
// its own locks (mu for memory state and a per-product flush lock) and never
// acquires the business per-product lock used by publish/cleanup/admin
// operations, so analytics floods cannot block publishing or management
// work.
type analyticsManager struct {
	svc *Service

	syncWrites      bool
	flushInterval   time.Duration
	flushBatch      int
	debounce        time.Duration
	maxInstalls     int
	maxActive       int
	maxUpdates      int
	maxCheckKeys    int
	maxDownloadKeys int

	mu       sync.Mutex
	products map[string]*analyticsProductState

	flushLocks *keyedMutex
	// loadLocks serializes first-time document loading per product outside
	// the global mu so file IO/JSON parsing never blocks other products.
	loadLocks *keyedMutex

	knownVersionsMu  sync.Mutex
	knownVersions    map[string]analyticsKnownVersionsEntry
	knownVersionsGen map[string]uint64

	// writeCount counts successful analytics file writes (one per flushed
	// dirty file). Used by abuse/regression tests to bound write amplification.
	writeCount atomic.Int64

	stopCh    chan struct{}
	doneCh    chan struct{}
	closeOnce sync.Once
}

type analyticsKnownVersionsEntry struct {
	fetchedAt time.Time
	versions  map[string]map[string]bool // platform -> version -> true
}

type analyticsProductState struct {
	installsLoaded   bool
	installs         analyticsInstallsFile
	installsOrder    *list.List
	installsOrderEls map[string]*list.Element
	installsDirty    bool
	installsDirtyOps int
	installsGen      uint64

	daily map[string]*analyticsDailyState

	observedCheckVersions map[string]map[string]bool // platform -> version -> true
}

type analyticsDailyState struct {
	doc        analyticsDailyFile
	dirty      bool
	dirtyOps   int
	reasonTele bool
	reasonDown bool
	reasonChk  bool

	updateCounts map[string]int
	updateSeen   map[string]time.Time

	activeOrder *list.List
	activeEls   map[string]*list.Element
	stateGen    uint64
}

func newAnalyticsManager(svc *Service) *analyticsManager {
	cfg := svc.cfg
	m := &analyticsManager{
		svc:              svc,
		syncWrites:       cfg.AnalyticsSyncWrites,
		flushInterval:    cfg.AnalyticsFlushInterval,
		flushBatch:       cfg.AnalyticsFlushBatch,
		debounce:         cfg.AnalyticsDebounce,
		maxInstalls:      cfg.AnalyticsMaxInstalls,
		maxActive:        cfg.AnalyticsMaxActive,
		maxUpdates:       cfg.AnalyticsMaxUpdates,
		maxCheckKeys:     cfg.AnalyticsMaxCheckKeys,
		maxDownloadKeys:  cfg.AnalyticsMaxDownloadKeys,
		products:         map[string]*analyticsProductState{},
		flushLocks:       newKeyedMutex(),
		loadLocks:        newKeyedMutex(),
		knownVersions:    map[string]analyticsKnownVersionsEntry{},
		knownVersionsGen: map[string]uint64{},
	}
	if !m.syncWrites {
		m.stopCh = make(chan struct{})
		m.doneCh = make(chan struct{})
		go m.runFlushLoop()
	}
	return m
}

func (m *analyticsManager) runFlushLoop() {
	defer close(m.doneCh)
	ticker := time.NewTicker(m.flushInterval)
	defer ticker.Stop()
	for {
		select {
		case <-m.stopCh:
			return
		case <-ticker.C:
			m.flushAll()
		}
	}
}

// Close stops the periodic flush loop and flushes any pending dirty data.
func (m *analyticsManager) Close() {
	if m == nil {
		return
	}
	m.closeOnce.Do(func() {
		if !m.syncWrites {
			close(m.stopCh)
			<-m.doneCh
		}
		m.flushAll()
	})
}

func (m *analyticsManager) flushAll() error {
	m.mu.Lock()
	ids := make([]string, 0, len(m.products))
	for product := range m.products {
		ids = append(ids, product)
	}
	m.mu.Unlock()
	var firstErr error
	for _, product := range ids {
		if err := m.flushProduct(product); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (m *analyticsManager) productStateLocked(product string) *analyticsProductState {
	ps := m.products[product]
	if ps == nil {
		ps = &analyticsProductState{
			daily:                 map[string]*analyticsDailyState{},
			observedCheckVersions: map[string]map[string]bool{},
			installsOrder:         list.New(),
			installsOrderEls:      map[string]*list.Element{},
		}
		m.products[product] = ps
	}
	return ps
}

type loadedInstallsDoc struct {
	doc     analyticsInstallsFile
	changed bool
}

// loadInstallsDoc reads/parses/bounds the installs document outside the global
// analytics mutex. The caller installs the result under mu via
// installInstallsLocked when the product has not been loaded yet.
func (m *analyticsManager) loadInstallsDoc(product string) loadedInstallsDoc {
	doc := m.svc.readInstallsFile(product)
	trimCaps := trimInstallsCaps(&doc, m.maxInstalls)
	_, sizeTrimmed, err := m.svc.encodeInstallsBounded(product, &doc)
	if err != nil {
		m.svc.warnAnalyticsThrottled("installs_load_trim:"+product,
			"analytics installs state could not be bounded on load; resetting in-memory state",
			"product", product, "error", err)
		return loadedInstallsDoc{doc: newAnalyticsInstallsFile(), changed: true}
	}
	changed := trimCaps || sizeTrimmed
	if changed {
		m.svc.warnAnalyticsThrottled("installs_load_trim:"+product,
			"analytics installs state exceeded configured limits on load; trimmed and scheduled rewrite",
			"product", product, "remaining", len(doc.Installs))
	}
	return loadedInstallsDoc{doc: doc, changed: changed}
}

func (m *analyticsManager) installInstallsLocked(ps *analyticsProductState, product string, loaded loadedInstallsDoc) {
	if ps.installsLoaded {
		return
	}
	ps.installs = loaded.doc
	ps.installsLoaded = true
	if loaded.changed {
		ps.installsDirty = true
		ps.installsDirtyOps++
		ps.installsGen++
	}
	ps.installsOrder = list.New()
	ps.installsOrderEls = make(map[string]*list.Element, len(ps.installs.Installs))
	for _, k := range sortedInstallKeysByAge(ps.installs.Installs) {
		ps.installsOrderEls[k] = ps.installsOrder.PushBack(k)
	}
}

// loadDailyDoc reads/parses/bounds one daily document outside the global
// analytics mutex; the caller installs it under mu via installDailyLocked.
func (m *analyticsManager) loadDailyDoc(product, date string) (analyticsDailyFile, bool) {
	doc := m.svc.readDailyForUpdate(product, date)
	trimCaps := trimDailyCaps(&doc, m.maxActive, m.maxUpdates, m.maxCheckKeys, m.maxDownloadKeys)
	_, sizeTrimmed, err := m.svc.encodeDailyBounded(product, date, &doc)
	if err != nil {
		m.svc.warnAnalyticsThrottled("daily_load_trim:"+product+":"+date,
			"analytics daily state could not be bounded on load; resetting in-memory state",
			"product", product, "date", date, "error", err)
		return newAnalyticsDailyFile(date), true
	}
	changed := trimCaps || sizeTrimmed
	if changed {
		m.svc.warnAnalyticsThrottled("daily_load_trim:"+product+":"+date,
			"analytics daily state exceeded configured limits on load; trimmed and scheduled rewrite",
			"product", product, "date", date)
	}
	return doc, changed
}

func (m *analyticsManager) installDailyLocked(ps *analyticsProductState, product, date string, doc analyticsDailyFile, changed bool) {
	if ps.daily[date] != nil {
		return
	}
	ds := &analyticsDailyState{
		doc:          doc,
		updateCounts: map[string]int{},
		updateSeen:   map[string]time.Time{},
		activeOrder:  list.New(),
		activeEls:    map[string]*list.Element{},
	}
	for _, ev := range doc.Updates {
		if ev.InstallKey != "" {
			ds.updateCounts[ev.InstallKey]++
		}
		key := analyticsUpdateTupleKey(ev)
		at, err := time.Parse(time.RFC3339, ev.At)
		if err == nil && (ds.updateSeen[key].IsZero() || at.After(ds.updateSeen[key])) {
			ds.updateSeen[key] = at
		}
	}
	for _, k := range sortedMapKeys(doc.Active) {
		ds.activeEls[k] = ds.activeOrder.PushBack(k)
	}
	// Seed the observed version whitelist with versions already recorded in
	// this day's checks, so a restart does not turn known client versions into
	// "unknown" until the next published-manifest scan.
	for key := range doc.Checks {
		platform, version, ok := parseCheckCounterKey(key)
		if ok && version != "unknown" && manifest.ValidVersion(version) {
			m.observeCheckVersionLocked(ps, platform, version)
		}
	}
	if changed {
		ds.dirty = true
		ds.dirtyOps++
		ds.reasonTele = true
		ds.stateGen++
	}
	ps.daily[date] = ds
}

// ensureLoaded loads any missing installs/daily document for product outside
// the global analytics mutex (per-product load lock + disk IO + JSON parsing/
// bounding), then installs it under mu. Concurrent callers for the same
// product wait on the per-product load lock; other products are not blocked.
func (m *analyticsManager) ensureLoaded(product string, needInstalls bool, date string) {
	if !needInstalls && date == "" {
		return
	}
	missing := func() (bool, bool) {
		m.mu.Lock()
		defer m.mu.Unlock()
		ps := m.products[product]
		needI := needInstalls && (ps == nil || !ps.installsLoaded)
		needD := date != "" && (ps == nil || ps.daily[date] == nil)
		return needI, needD
	}
	needI, needD := missing()
	if !needI && !needD {
		return
	}
	unlock := m.loadLocks.Lock(product)
	defer unlock()
	needI, needD = missing()
	if !needI && !needD {
		return
	}
	var inst loadedInstallsDoc
	if needI {
		inst = m.loadInstallsDoc(product)
	}
	var daily analyticsDailyFile
	var dailyChanged bool
	if needD {
		daily, dailyChanged = m.loadDailyDoc(product, date)
	}
	m.mu.Lock()
	ps := m.productStateLocked(product)
	if needI {
		m.installInstallsLocked(ps, product, inst)
	}
	if needD {
		m.installDailyLocked(ps, product, date, daily, dailyChanged)
	}
	m.mu.Unlock()
}

func analyticsUpdateTupleKey(ev analyticsUpdateEvent) string {
	return ev.InstallKey + "\x00" + ev.From + "\x00" + ev.To + "\x00" + ev.Platform
}

func parseCheckCounterKey(key string) (platform, version string, ok bool) {
	parts := strings.Split(key, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", false
	}
	return parts[0], parts[1], true
}

func (m *analyticsManager) observeCheckVersionLocked(ps *analyticsProductState, platform, version string) bool {
	if platform == "" || version == "" {
		return false
	}
	set := ps.observedCheckVersions[platform]
	if set == nil {
		set = map[string]bool{}
		ps.observedCheckVersions[platform] = set
	}
	if set[version] {
		return true
	}
	if len(set) >= analyticsMaxObservedCheckVersionsPerPlatform {
		return false
	}
	set[version] = true
	return true
}

func (m *analyticsManager) dirtyOpsLocked(ps *analyticsProductState) int {
	n := ps.installsDirtyOps
	for _, ds := range ps.daily {
		n += ds.dirtyOps
	}
	return n
}

func (m *analyticsManager) markInstallsDirtyLocked(ps *analyticsProductState) {
	ps.installsDirty = true
	ps.installsDirtyOps++
	ps.installsGen++
}

func (m *analyticsManager) markDailyDirtyLocked(ds *analyticsDailyState, reasonTransfer bool, reasonDownload bool, reasonCheck bool) {
	ds.dirty = true
	ds.dirtyOps++
	ds.stateGen++
	if reasonTransfer {
		ds.reasonTele = true
	}
	if reasonDownload {
		ds.reasonDown = true
	}
	if reasonCheck {
		ds.reasonChk = true
	}
}

func (m *analyticsManager) evictOldestInstallLocked(ps *analyticsProductState, product string) {
	front := ps.installsOrder.Front()
	if front == nil {
		return
	}
	key, _ := front.Value.(string)
	ps.installsOrder.Remove(front)
	delete(ps.installsOrderEls, key)
	delete(ps.installs.Installs, key)
	m.svc.warnAnalyticsThrottled("installs_limit:"+product,
		"analytics installs limit reached; evicting oldest install record",
		"product", product, "limit", m.maxInstalls)
}

func (m *analyticsManager) moveInstallToBackLocked(ps *analyticsProductState, key string) {
	if el := ps.installsOrderEls[key]; el != nil {
		ps.installsOrder.MoveToBack(el)
		return
	}
	ps.installsOrderEls[key] = ps.installsOrder.PushBack(key)
}

func (m *analyticsManager) pruneExpiredInstallsLocked(ps *analyticsProductState, now time.Time) {
	cutoff := now.Add(-analyticsInstallRetentionDays * 24 * time.Hour)
	for key, rec := range ps.installs.Installs {
		if t, err := time.Parse(time.RFC3339, rec.LastSeen); err == nil && t.Before(cutoff) {
			delete(ps.installs.Installs, key)
			if el := ps.installsOrderEls[key]; el != nil {
				ps.installsOrder.Remove(el)
				delete(ps.installsOrderEls, key)
			}
		}
	}
}

func (m *analyticsManager) deleteActiveLocked(ds *analyticsDailyState, key string) {
	delete(ds.doc.Active, key)
	if el := ds.activeEls[key]; el != nil {
		ds.activeOrder.Remove(el)
		delete(ds.activeEls, key)
	}
}

// setActiveLocked upserts active[installKey]=version and reports whether the
// daily document changed. New keys evict the oldest active entry when the map
// cap is reached.
func (m *analyticsManager) setActiveLocked(ds *analyticsDailyState, product, key, version string) bool {
	if ds.doc.Active == nil {
		ds.doc.Active = map[string]string{}
	}
	if old, exists := ds.doc.Active[key]; exists {
		if el := ds.activeEls[key]; el != nil {
			ds.activeOrder.MoveToBack(el)
		} else {
			ds.activeEls[key] = ds.activeOrder.PushBack(key)
		}
		if old == version {
			return false
		}
		ds.doc.Active[key] = version
		return true
	}
	if m.maxActive > 0 {
		for len(ds.doc.Active) >= m.maxActive {
			front := ds.activeOrder.Front()
			if front == nil {
				break
			}
			evicted, _ := front.Value.(string)
			m.deleteActiveLocked(ds, evicted)
			m.svc.warnAnalyticsThrottled("active_limit:"+product,
				"analytics daily active limit reached; evicting oldest active entry",
				"product", product, "limit", m.maxActive)
		}
	}
	ds.doc.Active[key] = version
	ds.activeEls[key] = ds.activeOrder.PushBack(key)
	return true
}

func (m *analyticsManager) maybeAppendUpdateLocked(ps *analyticsProductState, ds *analyticsDailyState, product, date string, ev analyticsUpdateEvent, now time.Time) bool {
	tuple := analyticsUpdateTupleKey(ev)
	if last, ok := ds.updateSeen[tuple]; ok {
		if !now.Before(last) && now.Sub(last) < analyticsUpdateCoalesceWindow {
			return false // coalesced with a recent identical transition
		}
	}
	if ds.updateCounts[ev.InstallKey] >= analyticsMaxUpdatesPerInstallPerDay {
		m.svc.warnAnalyticsThrottled("updates_install_limit:"+product+":"+date,
			"analytics updates per-install limit reached; dropping update event",
			"product", product, "date", date, "limit", analyticsMaxUpdatesPerInstallPerDay)
		return false
	}
	if len(ds.doc.Updates) >= m.maxUpdates {
		m.svc.warnAnalyticsThrottled("updates_day_limit:"+product+":"+date,
			"analytics daily updates limit reached; dropping update event",
			"product", product, "date", date, "limit", m.maxUpdates)
		return false
	}
	ds.doc.Updates = append(ds.doc.Updates, ev)
	ds.updateCounts[ev.InstallKey]++
	ds.updateSeen[tuple] = now
	return true
}

type telemetryApplyResult struct {
	changed   bool
	threshold bool
}

func (m *analyticsManager) applyTelemetry(ev telemetryEvent) telemetryApplyResult {
	now := m.svc.now().UTC()
	nowStr := now.Format(time.RFC3339)
	date := analyticsDayKey(now)

	var ps *analyticsProductState
	for {
		m.ensureLoaded(ev.Product, true, date)
		m.mu.Lock()
		ps = m.productStateLocked(ev.Product)
		if ps.installsLoaded && ps.daily[date] != nil {
			break
		}
		// A concurrent flush released the clean daily state; reload before
		// applying so the event is never lost.
		m.mu.Unlock()
	}
	ds := ps.daily[date]
	existing, exists := ps.installs.Installs[ev.InstallKey]

	if exists {
		// Debounce repeated identical heartbeats: same install/platform/arch/
		// os/locale/version, the day's active entry is already present, and the
		// last accepted heartbeat is within the debounce window. A debounced hit
		// is ignored completely: no write is scheduled and LastSeen is NOT
		// updated; only after the window elapses is LastSeen refreshed.
		if existing.Platform == ev.Platform && existing.Arch == ev.Arch &&
			existing.OSVersion == ev.OSVersion && existing.Locale == ev.Locale &&
			existing.LastVersion == ev.AppVersion && ds.doc.Active[ev.InstallKey] == ev.AppVersion {
			if last, err := time.Parse(time.RFC3339, existing.LastSeen); err == nil {
				if !now.Before(last) && now.Sub(last) < m.debounce {
					m.mu.Unlock()
					return telemetryApplyResult{}
				}
			}
		}
	}

	changed := false
	if exists {
		if existing.LastVersion != "" && existing.LastVersion != ev.AppVersion {
			update := analyticsUpdateEvent{
				From:        existing.LastVersion,
				To:          ev.AppVersion,
				Platform:    ev.Platform,
				Arch:        ev.Arch,
				At:          nowStr,
				VersionCode: ev.VersionCode,
				InstallKey:  ev.InstallKey,
			}
			if m.maybeAppendUpdateLocked(ps, ds, ev.Product, date, update, now) {
				m.markDailyDirtyLocked(ds, true, false, false)
				changed = true
			}
		}
		existing.Platform = ev.Platform
		existing.Arch = ev.Arch
		existing.OSVersion = ev.OSVersion
		existing.Locale = ev.Locale
		existing.LastVersion = ev.AppVersion
		existing.LastSeen = nowStr
		if existing.FirstSeen == "" {
			existing.FirstSeen = nowStr
		}
		if existing.FirstVersion == "" {
			existing.FirstVersion = ev.AppVersion
		}
		ps.installs.Installs[ev.InstallKey] = existing
		m.moveInstallToBackLocked(ps, ev.InstallKey)
	} else {
		if m.maxInstalls > 0 {
			for len(ps.installs.Installs) >= m.maxInstalls {
				if ps.installsOrder.Front() == nil {
					break
				}
				m.evictOldestInstallLocked(ps, ev.Product)
			}
		}
		ps.installs.Installs[ev.InstallKey] = analyticsInstall{
			Platform:     ev.Platform,
			Arch:         ev.Arch,
			OSVersion:    ev.OSVersion,
			Locale:       ev.Locale,
			FirstVersion: ev.AppVersion,
			FirstSeen:    nowStr,
			LastVersion:  ev.AppVersion,
			LastSeen:     nowStr,
		}
		ps.installsOrderEls[ev.InstallKey] = ps.installsOrder.PushBack(ev.InstallKey)
	}
	m.markInstallsDirtyLocked(ps)
	changed = true

	if m.setActiveLocked(ds, ev.Product, ev.InstallKey, ev.AppVersion) {
		m.markDailyDirtyLocked(ds, true, false, false)
		changed = true
	}
	threshold := m.dirtyOpsLocked(ps) >= m.flushBatch
	m.mu.Unlock()

	if changed && m.syncWrites {
		m.flushProduct(ev.Product)
	} else if !m.syncWrites && threshold {
		m.flushProduct(ev.Product)
	}
	return telemetryApplyResult{changed: changed, threshold: threshold}
}

func (m *analyticsManager) applyDownload(product, platform, version, filename, source string, at time.Time) telemetryApplyResult {
	date := analyticsDayKey(at)
	var ps *analyticsProductState
	for {
		m.ensureLoaded(product, false, date)
		m.mu.Lock()
		ps = m.productStateLocked(product)
		if ps.daily[date] != nil {
			break
		}
		m.mu.Unlock()
	}
	ds := ps.daily[date]
	key := strings.Join([]string{platform, version, filename, source}, "/")
	changed := false
	if _, exists := ds.doc.Downloads[key]; exists {
		ds.doc.Downloads[key]++
		if ds.doc.DownloadLastAt == nil {
			ds.doc.DownloadLastAt = map[string]string{}
		}
		ds.doc.DownloadLastAt[key] = at.UTC().Format(time.RFC3339)
		changed = true
	} else if m.maxDownloadKeys <= 0 || len(ds.doc.Downloads) < m.maxDownloadKeys {
		if ds.doc.Downloads == nil {
			ds.doc.Downloads = map[string]int64{}
		}
		if ds.doc.DownloadLastAt == nil {
			ds.doc.DownloadLastAt = map[string]string{}
		}
		ds.doc.Downloads[key] = 1
		ds.doc.DownloadLastAt[key] = at.UTC().Format(time.RFC3339)
		changed = true
	} else {
		m.svc.warnAnalyticsThrottled("download_keys_limit:"+product+":"+date,
			"analytics daily download key limit reached; dropping download count",
			"product", product, "date", date, "limit", m.maxDownloadKeys)
	}
	threshold := false
	if changed {
		m.markDailyDirtyLocked(ds, false, true, false)
		threshold = m.dirtyOpsLocked(ps) >= m.flushBatch
	}
	m.mu.Unlock()

	if changed && m.syncWrites {
		m.flushProduct(product)
	} else if !m.syncWrites && threshold {
		m.flushProduct(product)
	}
	return telemetryApplyResult{changed: changed, threshold: threshold}
}

func (m *analyticsManager) applyCheck(product, platform, rawVersion string, at time.Time) telemetryApplyResult {
	date := analyticsDayKey(at)
	// Resolve the published-manifest whitelist (cached 60s; first scan reads
	// manifests) before taking the global analytics lock so disk scans never
	// block other products' analytics writes.
	knownPublished := false
	if rawVersion != "" && rawVersion != "unknown" && manifest.ValidVersion(rawVersion) {
		knownPublished = m.isKnownPublishedVersion(product, platform, rawVersion)
	}
	var ps *analyticsProductState
	for {
		m.ensureLoaded(product, false, date)
		m.mu.Lock()
		ps = m.productStateLocked(product)
		if ps.daily[date] != nil {
			break
		}
		m.mu.Unlock()
	}
	ds := ps.daily[date]
	version := m.normalizeCheckVersionLocked(ps, ds, product, platform, rawVersion, knownPublished)
	key := platform + "/" + version
	changed := false
	if _, exists := ds.doc.Checks[key]; exists {
		ds.doc.Checks[key]++
		changed = true
	} else if m.maxCheckKeys <= 0 || len(ds.doc.Checks) < m.maxCheckKeys {
		if ds.doc.Checks == nil {
			ds.doc.Checks = map[string]int64{}
		}
		ds.doc.Checks[key] = 1
		changed = true
	} else {
		// The check-key cap is full. Fold additional versions into platform/unknown
		// when present, or replace one deterministic existing key for this
		// platform with platform/unknown. Either way the key count stays capped;
		// colliding versions merge into the unknown bucket rather than growing
		// the map or bypassing the cap.
		unknownKey := platform + "/unknown"
		if _, hasUnknown := ds.doc.Checks[unknownKey]; hasUnknown {
			ds.doc.Checks[unknownKey]++
			changed = true
		} else {
			victim := ""
			for k := range ds.doc.Checks {
				if strings.HasPrefix(k, platform+"/") && (victim == "" || k < victim) {
					victim = k
				}
			}
			if victim == "" {
				for k := range ds.doc.Checks {
					if victim == "" || k < victim {
						victim = k
					}
				}
			}
			if victim != "" {
				delete(ds.doc.Checks, victim)
			}
			if ds.doc.Checks == nil {
				ds.doc.Checks = map[string]int64{}
			}
			ds.doc.Checks[unknownKey] = 1
			changed = true
			m.svc.warnAnalyticsThrottled("check_keys_limit:"+product+":"+date,
				"analytics daily check key limit reached; folding excess checks into unknown",
				"product", product, "date", date, "limit", m.maxCheckKeys)
		}
	}
	threshold := false
	if changed {
		m.markDailyDirtyLocked(ds, false, false, true)
		threshold = m.dirtyOpsLocked(ps) >= m.flushBatch
	}
	m.mu.Unlock()

	if changed && m.syncWrites {
		m.flushProduct(product)
	} else if !m.syncWrites && threshold {
		m.flushProduct(product)
	}
	return telemetryApplyResult{changed: changed, threshold: threshold}
}

func (m *analyticsManager) normalizeCheckVersionLocked(ps *analyticsProductState, ds *analyticsDailyState, product, platform, rawVersion string, knownPublished bool) string {
	if rawVersion == "" || rawVersion == "unknown" || !manifest.ValidVersion(rawVersion) {
		return "unknown"
	}
	if _, exists := ds.doc.Checks[platform+"/"+rawVersion]; exists {
		m.observeCheckVersionLocked(ps, platform, rawVersion)
		return rawVersion
	}
	if knownPublished {
		m.observeCheckVersionLocked(ps, platform, rawVersion)
		return rawVersion
	}
	if m.observeCheckVersionLocked(ps, platform, rawVersion) {
		return rawVersion
	}
	m.svc.warnAnalyticsThrottled("check_version_whitelist:"+product+":"+platform,
		"analytics observed check version whitelist is full; recording version as unknown",
		"product", product, "platform", platform)
	return "unknown"
}

func (m *analyticsManager) invalidateKnownVersions(product string) {
	if m == nil {
		return
	}
	m.knownVersionsMu.Lock()
	m.knownVersionsGen[product]++
	delete(m.knownVersions, product)
	m.knownVersionsMu.Unlock()
}

// isKnownPublishedVersion resolves the manifest-derived version whitelist. The
// cache lookup and generation check happen under knownVersionsMu, but manifest
// disk scans run outside it so a first/expired scan never blocks other
// products' analytics writes or publish invalidations. A scan that races with
// an invalidation is not cached (generation mismatch).
func (m *analyticsManager) isKnownPublishedVersion(product, platform, version string) bool {
	m.knownVersionsMu.Lock()
	entry, ok := m.knownVersions[product]
	if ok && time.Since(entry.fetchedAt) <= analyticsKnownVersionsCacheTTL {
		set := entry.versions[platform]
		m.knownVersionsMu.Unlock()
		return set != nil && set[version]
	}
	gen := m.knownVersionsGen[product]
	m.knownVersionsMu.Unlock()

	scanned := analyticsKnownVersionsEntry{
		fetchedAt: time.Now(),
		versions:  map[string]map[string]bool{},
	}
	if platforms, err := m.svc.manifestPlatforms(product); err == nil {
		for _, p := range platforms {
			set := map[string]bool{}
			if channels, cerr := m.svc.manifestChannels(product, p); cerr == nil {
				for _, ch := range channels {
					if ms, merr := m.svc.scanVersionManifests(product, p, ch); merr == nil {
						for _, mm := range ms {
							set[mm.Version] = true
						}
					}
				}
			}
			if latest, lok, lerr := m.svc.pickLatestManifest(product, p); lerr == nil && lok {
				set[latest.Version] = true
			}
			scanned.versions[p] = set
		}
	}
	if testKnownVersionsScanBeforeCache != nil {
		testKnownVersionsScanBeforeCache(product)
	}
	m.knownVersionsMu.Lock()
	if m.knownVersionsGen[product] == gen {
		m.knownVersions[product] = scanned
	}
	m.knownVersionsMu.Unlock()
	if set := scanned.versions[platform]; set != nil && set[version] {
		return true
	}
	return false
}

func cloneAnalyticsInstalls(doc analyticsInstallsFile) analyticsInstallsFile {
	out := doc
	out.Installs = make(map[string]analyticsInstall, len(doc.Installs))
	for k, v := range doc.Installs {
		out.Installs[k] = v
	}
	return out
}

func cloneAnalyticsDaily(doc analyticsDailyFile) analyticsDailyFile {
	out := doc
	if doc.Active != nil {
		out.Active = make(map[string]string, len(doc.Active))
		for k, v := range doc.Active {
			out.Active[k] = v
		}
	}
	if doc.Updates != nil {
		out.Updates = append([]analyticsUpdateEvent(nil), doc.Updates...)
	}
	if doc.Downloads != nil {
		out.Downloads = make(map[string]int64, len(doc.Downloads))
		for k, v := range doc.Downloads {
			out.Downloads[k] = v
		}
	}
	if doc.Checks != nil {
		out.Checks = make(map[string]int64, len(doc.Checks))
		for k, v := range doc.Checks {
			out.Checks[k] = v
		}
	}
	if doc.DownloadLastAt != nil {
		out.DownloadLastAt = make(map[string]string, len(doc.DownloadLastAt))
		for k, v := range doc.DownloadLastAt {
			out.DownloadLastAt[k] = v
		}
	}
	return out
}

type analyticsDailySnapshot struct {
	date    string
	doc     analyticsDailyFile
	reasonT bool
	reasonD bool
	reasonC bool
}

// flushProduct snapshots the dirty documents for product under the in-memory
// analytics lock and writes them outside that lock (serialized per product),
// coalescing any number of updates into one atomic write per file.
func (m *analyticsManager) flushProduct(product string) error {
	if !manifest.ValidProduct(product) {
		return nil
	}
	unlock := m.flushLocks.Lock(product)
	defer unlock()

	var installsSnap *analyticsInstallsFile
	var dailySnaps []*analyticsDailySnapshot

	m.mu.Lock()
	ps := m.products[product]
	if ps != nil {
		if ps.installsDirty {
			m.pruneExpiredInstallsLocked(ps, m.svc.now().UTC())
			clone := cloneAnalyticsInstalls(ps.installs)
			installsSnap = &clone
			ps.installsDirty = false
			ps.installsDirtyOps = 0
		}
		for date, ds := range ps.daily {
			if !ds.dirty {
				continue
			}
			dailySnaps = append(dailySnaps, &analyticsDailySnapshot{
				date:    date,
				doc:     cloneAnalyticsDaily(ds.doc),
				reasonT: ds.reasonTele,
				reasonD: ds.reasonDown,
				reasonC: ds.reasonChk,
			})
			ds.dirty = false
			ds.dirtyOps = 0
			ds.reasonTele = false
			ds.reasonDown = false
			ds.reasonChk = false
		}
	}
	m.mu.Unlock()

	var firstErr error
	if installsSnap != nil {
		trimmed, err := m.svc.writeInstallsFile(product, *installsSnap)
		if err != nil {
			m.svc.warnAnalyticsThrottled("installs_write_failed:"+product,
				"failed to write analytics installs", "product", product, "error", err)
			m.markInstallsDirtyAfterFailure(product)
			if firstErr == nil {
				firstErr = err
			}
		} else {
			m.writeCount.Add(1)
			if trimmed {
				// The snapshot was trimmed for caps/file size before writing;
				// converge live memory to the persisted bounded document so
				// subsequent queries/flushes don't keep oversized state.
				m.convergeInstallsAfterWrite(product)
			}
		}
	}
	for _, snap := range dailySnaps {
		trimmed, err := m.svc.writeDailyFile(product, snap.date, snap.doc)
		if err != nil {
			if snap.reasonD {
				m.svc.warnAnalyticsThrottled("download_write_failed:"+product+":"+snap.date,
					"failed to record analytics download", "product", product, "date", snap.date, "error", err)
			}
			if snap.reasonC {
				m.svc.warnAnalyticsThrottled("check_write_failed:"+product+":"+snap.date,
					"failed to record analytics check", "product", product, "date", snap.date, "error", err)
			}
			if snap.reasonT {
				m.svc.warnAnalyticsThrottled("daily_write_failed:"+product+":"+snap.date,
					"failed to write analytics daily file", "product", product, "date", snap.date, "error", err)
			}
			m.markDailyDirtyAfterFailure(product, snap)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		m.writeCount.Add(1)
		if trimmed {
			m.convergeDailyAfterWrite(product, snap.date)
		}
	}
	// Release all clean daily states for dates other than today (not only the
	// dates flushed in this call). Today's state stays cached for the next batch
	// of heartbeats/counters; dirty historical state is retained for retry.
	today := analyticsDayKey(m.svc.now())
	m.mu.Lock()
	if cur := m.products[product]; cur != nil {
		for date, ds := range cur.daily {
			if date != today && !ds.dirty {
				delete(cur.daily, date)
			}
		}
	}
	m.mu.Unlock()
	return firstErr
}

// convergeInstallsAfterWrite trims the live installs state to the same limits
// used for the snapshot that was just persisted and rebuilds the eviction
// order. The JSON encode/trim runs outside the global analytics lock; if new
// updates arrive meanwhile (generation changed) the live state is left as-is
// (it is already dirty and the next flush re-converges it).
func (m *analyticsManager) convergeInstallsAfterWrite(product string) {
	m.mu.Lock()
	ps := m.products[product]
	if ps == nil || !ps.installsLoaded {
		m.mu.Unlock()
		return
	}
	gen := ps.installsGen
	doc := cloneAnalyticsInstalls(ps.installs)
	m.mu.Unlock()

	trimInstallsCaps(&doc, m.maxInstalls)
	_, _, err := m.svc.encodeInstallsBounded(product, &doc)
	if err != nil {
		doc = newAnalyticsInstallsFile()
	}
	if testConvergeInstallsBeforeRecheck != nil {
		testConvergeInstallsBeforeRecheck(product)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	ps = m.products[product]
	if ps == nil || !ps.installsLoaded || ps.installsGen != gen {
		return
	}
	ps.installs = doc
	ps.installsOrder = list.New()
	ps.installsOrderEls = make(map[string]*list.Element, len(ps.installs.Installs))
	for _, k := range sortedInstallKeysByAge(ps.installs.Installs) {
		ps.installsOrderEls[k] = ps.installsOrder.PushBack(k)
	}
}

// convergeDailyAfterWrite trims the live daily state to the same caps/file
// size used for the snapshot that was just persisted and rebuilds derived
// maps (update counts/coalescing and active LRU order). Encoding runs outside
// the global analytics lock; if the state changed meanwhile the next flush
// re-converges it.
func (m *analyticsManager) convergeDailyAfterWrite(product, date string) {
	m.mu.Lock()
	ps := m.products[product]
	if ps == nil {
		m.mu.Unlock()
		return
	}
	ds := ps.daily[date]
	if ds == nil {
		m.mu.Unlock()
		return
	}
	gen := ds.stateGen
	doc := cloneAnalyticsDaily(ds.doc)
	m.mu.Unlock()

	trimDailyCaps(&doc, m.maxActive, m.maxUpdates, m.maxCheckKeys, m.maxDownloadKeys)
	_, _, err := m.svc.encodeDailyBounded(product, date, &doc)
	if err != nil {
		m.svc.warnAnalyticsThrottled("daily_converge:"+product+":"+date,
			"failed to converge in-memory analytics daily state after trimmed write",
			"product", product, "date", date, "error", err)
		doc = newAnalyticsDailyFile(date)
	}
	if testConvergeDailyBeforeRecheck != nil {
		testConvergeDailyBeforeRecheck(product, date)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	ps = m.products[product]
	if ps == nil {
		return
	}
	ds = ps.daily[date]
	if ds == nil || ds.stateGen != gen {
		return
	}
	ds.doc = doc
	ds.updateCounts = map[string]int{}
	ds.updateSeen = map[string]time.Time{}
	for _, ev := range doc.Updates {
		if ev.InstallKey != "" {
			ds.updateCounts[ev.InstallKey]++
		}
		tuple := analyticsUpdateTupleKey(ev)
		at, perr := time.Parse(time.RFC3339, ev.At)
		if perr == nil && (ds.updateSeen[tuple].IsZero() || at.After(ds.updateSeen[tuple])) {
			ds.updateSeen[tuple] = at
		}
	}
	ds.activeOrder = list.New()
	ds.activeEls = make(map[string]*list.Element, len(doc.Active))
	for _, k := range sortedMapKeys(doc.Active) {
		ds.activeEls[k] = ds.activeOrder.PushBack(k)
	}
}

func (m *analyticsManager) markInstallsDirtyAfterFailure(product string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ps := m.products[product]
	if ps != nil && ps.installsLoaded {
		ps.installsDirty = true
		ps.installsDirtyOps++
	}
}

func (m *analyticsManager) markDailyDirtyAfterFailure(product string, snap *analyticsDailySnapshot) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ps := m.products[product]
	if ps == nil {
		return
	}
	ds := ps.daily[snap.date]
	if ds == nil {
		return
	}
	ds.dirty = true
	ds.dirtyOps++
	if snap.reasonT {
		ds.reasonTele = true
	}
	if snap.reasonD {
		ds.reasonDown = true
	}
	if snap.reasonC {
		ds.reasonChk = true
	}
}
