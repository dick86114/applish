package publish

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dick86114/applish/server/internal/config"
)

type analyticsMemorySnapshot struct {
	dailyStates  int
	dirtyOps     int
	installsLen  int
	activeLen    int
	updatesLen   int
	checksLen    int
	downloadsLen int
}

func analyticsMemory(env *testEnv, product, date string) analyticsMemorySnapshot {
	m := env.svc.analytics
	if m == nil {
		return analyticsMemorySnapshot{}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := analyticsMemorySnapshot{}
	ps := m.products[product]
	if ps == nil {
		return out
	}
	out.dailyStates = len(ps.daily)
	out.dirtyOps = m.dirtyOpsLocked(ps)
	out.installsLen = len(ps.installs.Installs)
	if ds := ps.daily[date]; ds != nil {
		out.activeLen = len(ds.doc.Active)
		out.updatesLen = len(ds.doc.Updates)
		out.checksLen = len(ds.doc.Checks)
		out.downloadsLen = len(ds.doc.Downloads)
	}
	return out
}

func writeLegacyAnalyticsDocs(t *testing.T, env *testEnv, now time.Time) (installsPath, dailyPath string) {
	t.Helper()
	installs := newAnalyticsInstallsFile()
	for i := 0; i < 10; i++ {
		key := fmt.Sprintf("legacy-install-%02d", i)
		seen := now.Add(-time.Duration(10-i) * time.Minute).UTC().Format(time.RFC3339)
		installs.Installs[key] = analyticsInstall{
			Platform:     "mac",
			Arch:         "arm64",
			OSVersion:    "26.1",
			Locale:       "zh-CN",
			FirstVersion: "6.0.0",
			FirstSeen:    seen,
			LastVersion:  "6.6.0",
			LastSeen:     seen,
		}
	}
	daily := newAnalyticsDailyFile(analyticsDayKey(now))
	for i := 0; i < 10; i++ {
		daily.Active[fmt.Sprintf("legacy-active-%02d", i)] = "6.6.0"
	}
	for i := 0; i < 5; i++ {
		daily.Updates = append(daily.Updates, analyticsUpdateEvent{
			From:        fmt.Sprintf("from-%d", i),
			To:          "to",
			Platform:    "mac",
			Arch:        "arm64",
			At:          now.Add(-time.Duration(5-i) * time.Minute).UTC().Format(time.RFC3339),
			VersionCode: int64(i),
			InstallKey:  fmt.Sprintf("legacy-install-%02d", i),
		})
		daily.Checks[fmt.Sprintf("mac/1.0.%d", i)] = 1
		dlKey := fmt.Sprintf("mac/6.6.0/MyToken-6.6.0-arm64.dmg/app-%d", i)
		daily.Downloads[dlKey] = 1
		daily.DownloadLastAt[dlKey] = now.UTC().Format(time.RFC3339)
	}

	installsPath = analyticsInstallsFilePath(env, "mytoken")
	dailyPath = analyticsDailyFilePath(env, "mytoken", now)
	if err := os.MkdirAll(filepath.Dir(installsPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dailyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	installsData, err := encodeAnalyticsJSON(installs)
	if err != nil {
		t.Fatal(err)
	}
	dailyData, err := encodeAnalyticsJSON(daily)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(installsPath, installsData, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dailyPath, dailyData, 0o600); err != nil {
		t.Fatal(err)
	}
	return installsPath, dailyPath
}

func TestAnalyticsMultiDayReleasesNonTodayState(t *testing.T) {
	env := newTestEnv(t, func(c *config.Config) {
		c.AnalyticsFlushInterval = 5 * time.Minute
		c.AnalyticsFlushBatch = 100000
	})
	base := time.Date(2026, 6, 1, 4, 0, 0, 0, time.UTC) // 12:00 UTC+8 June 1
	now := base
	env.svc.setNow(func() time.Time { return now })

	for day := 0; day < 5; day++ {
		now = base.AddDate(0, 0, day)
		date := analyticsDayKey(now)
		body := telemetryMapWith(map[string]any{
			"installId": fmt.Sprintf("install-multi-day-%016d", day),
		})
		if res := env.postTelemetry(t, body, nil); res.status != http.StatusNoContent {
			t.Fatalf("day %d telemetry status=%d body=%s", day, res.status, res.body)
		}
		before := analyticsMemory(env, "mytoken", date)
		if before.dailyStates != 1 && before.dailyStates != 2 {
			t.Fatalf("day %d: unexpected daily state count before flush: %d", day, before.dailyStates)
		}
		if before.dirtyOps > 2 {
			t.Fatalf("day %d: dirtyOps=%d before flush, want bounded by current-day ops (<=2)", day, before.dirtyOps)
		}
		env.flushAnalytics()
		after := analyticsMemory(env, "mytoken", date)
		if after.dailyStates != 1 {
			t.Errorf("day %d: in-memory daily states after flush = %d, want 1", day, after.dailyStates)
		}
		if after.dirtyOps != 0 {
			t.Errorf("day %d: dirtyOps after flush = %d, want 0", day, after.dirtyOps)
		}
		if _, err := os.Stat(analyticsDailyFilePath(env, "mytoken", now)); err != nil {
			t.Errorf("day %d: daily file missing: %v", day, err)
		}
	}
}

func TestAnalyticsLegacyOversizedConvergesOnLoadAndFlush(t *testing.T) {
	env := newTestEnv(t, func(c *config.Config) {
		c.AnalyticsFlushInterval = 5 * time.Minute
		c.AnalyticsFlushBatch = 100000
		c.AnalyticsMaxInstalls = 3
		c.AnalyticsMaxActive = 3
		c.AnalyticsMaxUpdates = 2
		c.AnalyticsMaxCheckKeys = 2
		c.AnalyticsMaxDownloadKeys = 2
		c.AnalyticsMaxFileBytes = 16384
	})
	now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return now })
	installsPath, dailyPath := writeLegacyAnalyticsDocs(t, env, now)

	// One new telemetry install, one new check and one new download, exactly
	// like the review reproduction that previously stayed over the caps.
	body := telemetryMapWith(map[string]any{"installId": "new-install-after-legacy"})
	if res := env.postTelemetry(t, body, nil); res.status != http.StatusNoContent {
		t.Fatalf("telemetry status=%d body=%s", res.status, res.body)
	}
	env.svc.recordCheck("mytoken", "mac", "6.6.1", now)
	env.svc.recordDownload("mytoken", "mac", "6.6.0", "MyToken-6.6.0-arm64.dmg", "app", now)
	env.flushAnalytics()

	installs := readInstallsDoc(t, installsPath)
	if len(installs.Installs) != 3 {
		t.Errorf("installs len after convergence = %d, want cap 3", len(installs.Installs))
	}
	newKey := expectInstallKey("new-install-after-legacy")
	if _, ok := installs.Installs[newKey]; !ok {
		t.Errorf("new install key missing after convergence")
	}
	for _, keep := range []string{"legacy-install-08", "legacy-install-09"} {
		if _, ok := installs.Installs[keep]; !ok {
			t.Errorf("expected newer legacy install %s to survive", keep)
		}
	}
	for _, gone := range []string{"legacy-install-00", "legacy-install-01", "legacy-install-07"} {
		if _, ok := installs.Installs[gone]; ok {
			t.Errorf("old install %s should have been trimmed/evicted", gone)
		}
	}

	daily := readDailyDoc(t, dailyPath)
	if len(daily.Active) != 3 {
		t.Errorf("daily active len = %d, want cap 3 (keys=%v)", len(daily.Active), sortedMapKeys(daily.Active))
	}
	if _, ok := daily.Active[newKey]; !ok {
		t.Errorf("new install missing from daily active")
	}
	for _, keep := range []string{"legacy-active-08", "legacy-active-09"} {
		if _, ok := daily.Active[keep]; !ok {
			t.Errorf("expected lexicographically newest legacy active %s to survive", keep)
		}
	}
	if len(daily.Updates) != 2 {
		t.Fatalf("daily updates len = %d, want cap 2", len(daily.Updates))
	}
	if daily.Updates[0].From != "from-3" || daily.Updates[1].From != "from-4" {
		t.Errorf("updates not trimmed from head (oldest): %+v", daily.Updates)
	}
	if len(daily.Checks) != 2 {
		t.Errorf("daily checks len = %d, want cap 2 (%+v)", len(daily.Checks), daily.Checks)
	}
	if daily.Checks["mac/unknown"] == 0 || daily.Checks["mac/1.0.4"] == 0 {
		t.Errorf("daily checks not converged as expected: %+v", daily.Checks)
	}
	if len(daily.Downloads) != 2 {
		t.Errorf("daily downloads len = %d, want cap 2 (%+v)", len(daily.Downloads), daily.Downloads)
	}
	for _, wantSuffix := range []string{"app-3", "app-4"} {
		found := false
		for k := range daily.Downloads {
			if strings.HasSuffix(k, wantSuffix) {
				found = true
			}
		}
		if !found {
			t.Errorf("expected lexicographically newest download key suffix %s to survive (%v)", wantSuffix, daily.Downloads)
		}
	}

	mem := analyticsMemory(env, "mytoken", analyticsDayKey(now))
	if mem.installsLen != 3 || mem.activeLen != 3 || mem.updatesLen != 2 || mem.checksLen != 2 || mem.downloadsLen != 2 {
		t.Errorf("in-memory state not converged: %+v", mem)
	}
	logs := env.logs.String()
	if !strings.Contains(logs, "exceeded configured limits on load") {
		t.Errorf("expected throttled load-trim warning in logs:\n%s", logs)
	}
}

func TestStartupAnalyticsCleanupTrimsLegacyCaps(t *testing.T) {
	env := newTestEnv(t, func(c *config.Config) {
		c.AnalyticsMaxInstalls = 3
		c.AnalyticsMaxActive = 3
		c.AnalyticsMaxUpdates = 2
		c.AnalyticsMaxCheckKeys = 2
		c.AnalyticsMaxDownloadKeys = 2
		c.AnalyticsMaxFileBytes = 16384
	})
	now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return now })
	installsPath, dailyPath := writeLegacyAnalyticsDocs(t, env, now)

	env.svc.runStartupAnalyticsCleanup()

	installs := readInstallsDoc(t, installsPath)
	if len(installs.Installs) != 3 {
		t.Errorf("cleanup installs len = %d, want cap 3 (%v)", len(installs.Installs), sortedMapKeys(installs.Installs))
	}
	for _, keep := range []string{"legacy-install-07", "legacy-install-08", "legacy-install-09"} {
		if _, ok := installs.Installs[keep]; !ok {
			t.Errorf("cleanup dropped newer install %s", keep)
		}
	}
	daily := readDailyDoc(t, dailyPath)
	if len(daily.Active) != 3 || len(daily.Updates) != 2 || len(daily.Checks) != 2 || len(daily.Downloads) != 2 {
		t.Errorf("cleanup daily caps not converged: active=%d updates=%d checks=%d downloads=%d",
			len(daily.Active), len(daily.Updates), len(daily.Checks), len(daily.Downloads))
	}
	if len(daily.Updates) == 2 && (daily.Updates[0].From != "from-3" || daily.Updates[1].From != "from-4") {
		t.Errorf("cleanup updates not newest suffix: %+v", daily.Updates)
	}
	logs := env.logs.String()
	if !strings.Contains(logs, "analytics installs cleaned up") || !strings.Contains(logs, "analytics daily files trimmed to caps") {
		t.Errorf("cleanup logs missing trim markers:\n%s", logs)
	}
}

func writeOversizedAnalyticsFile(t *testing.T, path string, validPrefix string) []byte {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	data := []byte(validPrefix + "\n" + strings.Repeat(" ", 2048))
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return data
}

func TestAnalyticsOversizedFilesQuarantined(t *testing.T) {
	t.Run("installs-and-daily-on-write-path", func(t *testing.T) {
		env := newTestEnv(t, func(c *config.Config) {
			c.AnalyticsMaxFileBytes = 1024
			c.AnalyticsFlushInterval = 5 * time.Minute
			c.AnalyticsFlushBatch = 100000
		})
		now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
		env.svc.setNow(func() time.Time { return now })
		installsPath := analyticsInstallsFilePath(env, "mytoken")
		dailyPath := analyticsDailyFilePath(env, "mytoken", now)
		bigInstalls := writeOversizedAnalyticsFile(t, installsPath, `{"schemaVersion":1,"installs":{}}`)
		bigDaily := writeOversizedAnalyticsFile(t, dailyPath,
			fmt.Sprintf(`{"schemaVersion":1,"date":%q,"active":{},"updates":[],"downloads":{},"checks":{}}`, analyticsDayKey(now)))

		if res := env.postTelemetry(t, telemetryMapWith(nil), nil); res.status != http.StatusNoContent {
			t.Fatalf("telemetry status=%d body=%s", res.status, res.body)
		}
		env.flushAnalytics()

		for _, tc := range []struct {
			name string
			path string
			big  []byte
		}{
			{"installs", installsPath, bigInstalls},
			{"daily", dailyPath, bigDaily},
		} {
			matches, gerr := filepath.Glob(tc.path + ".oversized.*")
			if gerr != nil || len(matches) == 0 {
				t.Fatalf("%s quarantine file missing (glob %s.oversized.*): %v", tc.name, tc.path, gerr)
			}
			quarantine := matches[0]
			info, err := os.Stat(quarantine)
			if err != nil {
				t.Fatalf("%s quarantine file missing: %v", tc.name, err)
			}
			if info.Size() != int64(len(tc.big)) {
				t.Errorf("%s quarantine size=%d want %d", tc.name, info.Size(), len(tc.big))
			}
			info, err = os.Stat(tc.path)
			if err != nil {
				t.Fatalf("%s rewritten file missing after quarantine: %v", tc.name, err)
			}
			if info.Size() > 1024 {
				t.Errorf("%s rewritten file size=%d exceeds limit 1024", tc.name, info.Size())
			}
		}
		installs := readInstallsDoc(t, installsPath)
		if _, ok := installs.Installs[expectInstallKey("11111111-1111-4111-8111-111111111111")]; !ok {
			t.Errorf("fresh installs file missing new install")
		}
		daily := readDailyDoc(t, dailyPath)
		if len(daily.Active) != 1 || daily.Active[expectInstallKey("11111111-1111-4111-8111-111111111111")] != "6.6.0" {
			t.Errorf("fresh daily active = %+v, want only the new heartbeat", daily.Active)
		}
		logs := env.logs.String()
		if !strings.Contains(logs, "moved aside as .oversized") || !strings.Contains(logs, "product=mytoken") {
			t.Errorf("logs missing oversized quarantine warning with product:\n%s", logs)
		}
	})

	t.Run("query-path-quarantines-oversized-files", func(t *testing.T) {
		env := newTestEnv(t, func(c *config.Config) {
			c.AnalyticsMaxFileBytes = 1024
			c.AnalyticsFlushInterval = 5 * time.Minute
		})
		now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
		env.svc.setNow(func() time.Time { return now })
		installsPath := analyticsInstallsFilePath(env, "mytoken")
		dailyPath := analyticsDailyFilePath(env, "mytoken", now)
		writeOversizedAnalyticsFile(t, installsPath, `{"schemaVersion":1,"installs":{}}`)
		writeOversizedAnalyticsFile(t, dailyPath,
			fmt.Sprintf(`{"schemaVersion":1,"date":%q,"active":{},"updates":[],"downloads":{},"checks":{}}`, analyticsDayKey(now)))

		files := env.svc.loadAnalyticsDailyFiles("mytoken")
		if _, ok := files[analyticsDayKey(now)]; ok {
			t.Errorf("oversized daily file should not be returned by query")
		}
		if matches, _ := filepath.Glob(dailyPath + ".oversized.*"); len(matches) == 0 {
			t.Errorf("daily oversized file not quarantined on query path")
		}
		_ = env.svc.ComputeAnalytics("mytoken", 1)
		if matches, _ := filepath.Glob(installsPath + ".oversized.*"); len(matches) == 0 {
			t.Errorf("installs oversized file not quarantined on query path")
		}
	})
}

func TestAnalyticsDailyTrimOrderAndWriteBack(t *testing.T) {
	t.Run("caps-order", func(t *testing.T) {
		doc := newAnalyticsDailyFile("2026-06-10")
		for i := 0; i < 5; i++ {
			doc.Updates = append(doc.Updates, analyticsUpdateEvent{From: fmt.Sprintf("u%d", i), To: "to", Platform: "mac"})
			doc.Checks[fmt.Sprintf("mac/1.0.%d", i)] = 1
		}
		for _, k := range []string{"a", "b", "c", "d"} {
			doc.Active[k] = "1.0.0"
			doc.Downloads["dl-"+k] = 1
			doc.DownloadLastAt["dl-"+k] = "2026-06-10T04:00:00Z"
		}
		if !trimDailyCaps(&doc, 2, 2, 3, 2) {
			t.Fatal("trimDailyCaps reported no change")
		}
		if len(doc.Updates) != 2 || doc.Updates[0].From != "u3" || doc.Updates[1].From != "u4" {
			t.Errorf("updates should keep newest suffix, got %+v", doc.Updates)
		}
		if got := sortedMapKeys(doc.Active); len(got) != 2 || got[0] != "c" || got[1] != "d" {
			t.Errorf("active cap should keep lexicographically largest keys, got %v", got)
		}
		if got := sortedMapKeys(doc.Downloads); len(got) != 2 || got[0] != "dl-c" || got[1] != "dl-d" {
			t.Errorf("downloads cap should keep lexicographically largest keys, got %v", got)
		}
		if len(doc.DownloadLastAt) != 2 || doc.DownloadLastAt["dl-c"] == "" || doc.DownloadLastAt["dl-d"] == "" {
			t.Errorf("downloads cap left mismatched lastAt: %+v", doc.DownloadLastAt)
		}
		if got := sortedMapKeys(doc.Checks); len(got) != 3 || got[0] != "mac/1.0.2" || got[2] != "mac/1.0.4" {
			t.Errorf("checks cap should keep lexicographically largest keys, got %v", got)
		}
	})

	t.Run("file-size-keeps-newest-updates", func(t *testing.T) {
		env := newTestEnv(t, func(c *config.Config) {
			c.AnalyticsMaxFileBytes = 1024
			c.AnalyticsFlushInterval = 5 * time.Minute
		})
		doc := newAnalyticsDailyFile("2026-06-10")
		for i := 0; i < 8; i++ {
			doc.Updates = append(doc.Updates, analyticsUpdateEvent{
				From:       fmt.Sprintf("from-%d-%s", i, strings.Repeat("x", 60)),
				To:         "to-version-" + strings.Repeat("y", 20),
				Platform:   "mac",
				Arch:       "arm64",
				At:         fmt.Sprintf("2026-06-10T04:00:%02dZ", i),
				InstallKey: fmt.Sprintf("install-%016d", i),
			})
		}
		original := append([]analyticsUpdateEvent(nil), doc.Updates...)
		data, trimmed, err := env.svc.encodeDailyBounded("mytoken", "2026-06-10", &doc)
		if err != nil {
			t.Fatalf("encodeDailyBounded: %v", err)
		}
		if !trimmed {
			t.Fatal("expected file-size trimming to happen")
		}
		if len(data) > 1024 {
			t.Errorf("encoded size=%d exceeds limit 1024", len(data))
		}
		if len(doc.Updates) == 0 || len(doc.Updates) >= len(original) {
			t.Fatalf("updates len=%d, want trimmed but non-empty (orig %d)", len(doc.Updates), len(original))
		}
		drop := len(original) - len(doc.Updates)
		for i, ev := range doc.Updates {
			if ev.From != original[drop+i].From {
				t.Errorf("retained updates[%d].From=%q, want suffix %q", i, ev.From, original[drop+i].From)
			}
		}
		if doc.Updates[len(doc.Updates)-1].From != original[len(original)-1].From {
			t.Errorf("newest update was not retained")
		}
	})

	t.Run("live-memory-converges-after-trimmed-write", func(t *testing.T) {
		env := newTestEnv(t, func(c *config.Config) {
			c.AnalyticsMaxFileBytes = 1024
			c.AnalyticsMaxInstalls = 100
			c.AnalyticsMaxActive = 100
			c.AnalyticsMaxUpdates = 100
			c.AnalyticsFlushInterval = 5 * time.Minute
			c.AnalyticsFlushBatch = 100000
		})
		now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
		env.svc.setNow(func() time.Time { return now })
		for i := 0; i < 20; i++ {
			body := telemetryMapWith(map[string]any{
				"installId": fmt.Sprintf("11111111-1111-4111-8111-%012d", i),
				"osVersion": fmt.Sprintf("os-%029d", i),
				"locale":    fmt.Sprintf("loc-%028d", i),
			})
			if res := env.postTelemetry(t, body, nil); res.status != http.StatusNoContent {
				t.Fatalf("install %d status=%d body=%s", i, res.status, res.body)
			}
		}
		before := analyticsMemory(env, "mytoken", analyticsDayKey(now))
		if before.installsLen != 20 || before.activeLen != 20 {
			t.Fatalf("pre-flush in-memory lens = installs %d active %d, want 20/20", before.installsLen, before.activeLen)
		}
		env.flushAnalytics()

		installsPath := analyticsInstallsFilePath(env, "mytoken")
		dailyPath := analyticsDailyFilePath(env, "mytoken", now)
		for _, path := range []string{installsPath, dailyPath} {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if info.Size() > 1024 {
				t.Errorf("%s size=%d exceeds 1024", path, info.Size())
			}
		}
		installs := readInstallsDoc(t, installsPath)
		daily := readDailyDoc(t, dailyPath)
		if len(installs.Installs) == 0 || len(installs.Installs) >= 20 {
			t.Errorf("disk installs len=%d, want trimmed non-empty", len(installs.Installs))
		}
		if len(daily.Active) == 0 || len(daily.Active) >= 20 {
			t.Errorf("disk daily active len=%d, want trimmed non-empty", len(daily.Active))
		}
		after := analyticsMemory(env, "mytoken", analyticsDayKey(now))
		if after.installsLen != len(installs.Installs) {
			t.Errorf("in-memory installs len=%d != disk len=%d", after.installsLen, len(installs.Installs))
		}
		if after.activeLen != len(daily.Active) {
			t.Errorf("in-memory active len=%d != disk len=%d", after.activeLen, len(daily.Active))
		}
		if after.updatesLen != len(daily.Updates) || after.checksLen != len(daily.Checks) || after.downloadsLen != len(daily.Downloads) {
			t.Errorf("in-memory daily maps differ from disk: %+v disk active=%d updates=%d checks=%d downloads=%d",
				after, len(daily.Active), len(daily.Updates), len(daily.Checks), len(daily.Downloads))
		}
	})
}

func TestCheckUserAgentParserBoundedAndOrder(t *testing.T) {
	uaAtLimit := "MyToken/6.6.0 " + strings.Repeat("A", maxCheckUserAgentBytes-len("MyToken/6.6.0 "))
	uaOverLimit := uaAtLimit + "A"
	cases := []struct {
		ua, product, want string
	}{
		{"MyToken/6.6.0", "mytoken", "6.6.0"},
		{"mytoken/2.0.0-rc.1", "mytoken", "2.0.0-rc.1"},
		{"foo MyToken/6.6.0", "mytoken", "6.6.0"},
		{"Foo/9.9.9;mytoken/6.6.0", "mytoken", "6.6.0"},
		{"Other/1.0.0 MyToken/7.0.0", "mytoken", "7.0.0"},
		{"Other/6.6.0", "mytoken", "unknown"},
		{"MyToken/not-semver", "mytoken", "unknown"},
		{"MyToken/6.6.0)", "mytoken", "6.6.0"},
		{"curl/8.0.0", "mytoken", "unknown"},
		{"", "mytoken", "unknown"},
		{uaAtLimit, "mytoken", "6.6.0"},
		{uaOverLimit, "mytoken", "unknown"},
		{"MyToken/6.6.0 " + strings.Repeat("A", maxCheckUserAgentBytes), "mytoken", "unknown"},
		{strings.Repeat("A", maxCheckUserAgentBytes+1) + " MyToken/6.6.0", "mytoken", "unknown"},
	}
	if len(uaAtLimit) != maxCheckUserAgentBytes || len(uaOverLimit) != maxCheckUserAgentBytes+1 {
		t.Fatalf("test fixture lengths = %d/%d, want %d/%d", len(uaAtLimit), len(uaOverLimit), maxCheckUserAgentBytes, maxCheckUserAgentBytes+1)
	}
	for _, tc := range cases {
		if got := parseCheckUserAgentVersion(tc.ua, tc.product); got != tc.want {
			t.Errorf("parseCheckUserAgentVersion(%q, %q) = %q, want %q", tc.ua, tc.product, got, tc.want)
		}
	}
}

func TestCheckCountHugeUserAgentStillServedAsUnknown(t *testing.T) {
	env := newTestEnv(t, nil)
	now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return now })
	env.publishMacAt(t, now, "6.6.0", "arm64", "MyToken-6.6.0-arm64.dmg", []byte("v6"))
	latest := "/manifests/mytoken/mac/stable/latest.json"
	res := doReq(t, http.MethodGet, env.server.URL+latest, nil, map[string]string{
		"X-Real-IP":  "203.0.113.200",
		"User-Agent": strings.Repeat("A", 4096) + " MyToken/6.6.0",
	}, nil, true)
	if res.status != http.StatusOK {
		t.Fatalf("check with huge UA status=%d body=%s", res.status, res.body)
	}
	env.flushAnalytics()
	daily := readDailyDoc(t, analyticsDailyFilePath(env, "mytoken", now))
	if daily.Checks["mac/unknown"] != 1 {
		t.Errorf("huge UA should count as mac/unknown once, got %+v", daily.Checks)
	}
	if len(daily.Checks) != 1 {
		t.Errorf("unexpected check keys for huge UA: %+v", daily.Checks)
	}
}

func TestAnalyticsSyncWritesConcurrentFlush(t *testing.T) {
	env := newTestEnv(t, func(c *config.Config) {
		c.AnalyticsSyncWrites = true
		c.AnalyticsFlushInterval = 5 * time.Minute
		c.AnalyticsMaxInstalls = 5
		c.AnalyticsMaxActive = 5
		c.AnalyticsMaxUpdates = 20
		c.AnalyticsMaxCheckKeys = 4
		c.AnalyticsMaxDownloadKeys = 4
		c.AnalyticsMaxFileBytes = 8192
	})
	now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return now })

	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				n := g*10 + i
				env.svc.recordTelemetry(telemetryEvent{
					Product:    "mytoken",
					Platform:   "mac",
					InstallKey: fmt.Sprintf("%032x", n+1),
					AppVersion: "6.6.0",
					Arch:       "arm64",
					OSVersion:  "26.1",
					Locale:     "zh-CN",
				})
				env.svc.recordDownload("mytoken", "mac", "6.6.0", fmt.Sprintf("file-%d.dmg", n%6), "app", now)
				env.svc.recordCheck("mytoken", "mac", fmt.Sprintf("6.6.%d", n%3), now)
			}
		}(g)
	}
	for r := 0; r < 2; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 8; i++ {
				_ = env.svc.ComputeAnalytics("mytoken", 7)
			}
		}()
	}
	wg.Wait()
	env.flushAnalytics()

	installs := readInstallsDoc(t, analyticsInstallsFilePath(env, "mytoken"))
	daily := readDailyDoc(t, analyticsDailyFilePath(env, "mytoken", now))
	if len(installs.Installs) > 5 {
		t.Errorf("installs len=%d exceeds cap 5", len(installs.Installs))
	}
	if len(daily.Active) > 5 || len(daily.Checks) > 4 || len(daily.Downloads) > 4 {
		t.Errorf("daily caps exceeded: active=%d checks=%d downloads=%d",
			len(daily.Active), len(daily.Checks), len(daily.Downloads))
	}
	if strings.Contains(env.logs.String(), "failed to write analytics") {
		t.Errorf("sync concurrent flush logged write failures:\n%s", env.logs.String())
	}
}

func TestAnalyticsComputeConcurrentWithWriteFlood(t *testing.T) {
	env := newTestEnv(t, func(c *config.Config) {
		c.AnalyticsFlushInterval = 5 * time.Minute
		c.AnalyticsFlushBatch = 100000
		c.AnalyticsMaxInstalls = 50
		c.AnalyticsMaxActive = 50
		c.AnalyticsMaxUpdates = 100
		c.AnalyticsMaxCheckKeys = 16
		c.AnalyticsMaxDownloadKeys = 16
	})
	now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return now })

	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				n := g*25 + i
				env.svc.recordTelemetry(telemetryEvent{
					Product:    "mytoken",
					Platform:   "mac",
					InstallKey: fmt.Sprintf("%032x", n+1),
					AppVersion: fmt.Sprintf("6.6.%d", i%3),
					Arch:       "arm64",
					OSVersion:  "26.1",
					Locale:     "zh-CN",
				})
				env.svc.recordDownload("mytoken", "mac", fmt.Sprintf("6.6.%d", i%3), fmt.Sprintf("file-%d.dmg", i%5), "app", now)
				env.svc.recordCheck("mytoken", "mac", fmt.Sprintf("6.6.%d", i%3), now)
			}
		}(g)
	}
	for r := 0; r < 3; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				_ = env.svc.ComputeAnalytics("mytoken", 7)
			}
		}()
	}
	wg.Wait()
	env.flushAnalytics()

	installs := readInstallsDoc(t, analyticsInstallsFilePath(env, "mytoken"))
	daily := readDailyDoc(t, analyticsDailyFilePath(env, "mytoken", now))
	if len(installs.Installs) > 50 || len(daily.Active) > 50 || len(daily.Checks) > 16 || len(daily.Downloads) > 16 {
		t.Errorf("caps exceeded after concurrent flood: installs=%d active=%d checks=%d downloads=%d",
			len(installs.Installs), len(daily.Active), len(daily.Checks), len(daily.Downloads))
	}
}

func TestAnalyticsSustainedThresholdFlushAtDefaultBatch(t *testing.T) {
	env := newTestEnv(t, func(c *config.Config) {
		c.AnalyticsFlushInterval = 5 * time.Minute
		c.AnalyticsFlushBatch = config.DefaultAnalyticsFlushBatch // 256
		c.AnalyticsMaxInstalls = 1000
		c.AnalyticsMaxActive = 1000
	})
	now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return now })
	const events = 512
	for i := 0; i < events; i++ {
		env.svc.recordTelemetry(telemetryEvent{
			Product:    "mytoken",
			Platform:   "mac",
			InstallKey: fmt.Sprintf("%032x", i+1),
			AppVersion: "6.6.0",
			Arch:       "arm64",
			OSVersion:  "26.1",
			Locale:     "zh-CN",
		})
	}
	// Each heartbeat dirties installs (1) + daily active (1) = 2 ops. At 256
	// dirty ops the threshold flush writes 2 files and resets; 512 events give
	// exactly 4 threshold flushes => 8 writes, not O(events) writes.
	if got := env.analyticsWrites(); got != 8 {
		t.Errorf("threshold flush writes after %d heartbeats = %d, want 8", events, got)
	}
	installs := readInstallsDoc(t, analyticsInstallsFilePath(env, "mytoken"))
	if len(installs.Installs) != events {
		t.Errorf("installs len=%d, want %d", len(installs.Installs), events)
	}
}
