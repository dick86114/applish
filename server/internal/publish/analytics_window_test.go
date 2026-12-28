package publish

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/dick86114/applish/server/internal/config"
)

// analyticsWindowLoadedDates returns the dates currently present in the
// parsed-daily cache map, sorted ascending.
func analyticsWindowLoadedDates(svc *Service) []string {
	svc.analyticsCacheMu.Lock()
	defer svc.analyticsCacheMu.Unlock()
	dates := make([]string, 0, len(svc.analyticsCache))
	for path := range svc.analyticsCache {
		dates = append(dates, strings.TrimSuffix(filepath.Base(path), ".json"))
	}
	sort.Strings(dates)
	return dates
}

func analyticsWindowClearCache(svc *Service) {
	svc.analyticsCacheMu.Lock()
	svc.analyticsCache = map[string]analyticsDailyCacheEntry{}
	svc.analyticsCacheMu.Unlock()
}

func expectedAnalyticsDateRange(today string, start, end string) []string {
	var out []string
	for d := start; d <= end; d = addAnalyticsDays(d, 1) {
		out = append(out, d)
		if len(out) > 1000 {
			break
		}
	}
	return out
}

// writeAnalyticsWindowFixture writes 411 daily files (today-405..today+5),
// install records, and two stable manifests published 100 and 30 days ago.
// It is used for window-loading and full-vs-windowed response equivalence.
func writeAnalyticsWindowFixture(t *testing.T, env *testEnv, now time.Time) {
	t.Helper()
	env.publishMacAt(t, now.AddDate(0, 0, -100), "6.6.0", "arm64", "MyToken-6.6.0-arm64.dmg", []byte("6.6.0"))
	env.publishMacAt(t, now.AddDate(0, 0, -30), "6.6.1", "arm64", "MyToken-6.6.1-arm64.dmg", []byte("6.6.1"))
	env.svc.setNow(func() time.Time { return now })

	today := analyticsDayKey(now)
	installsPath := analyticsInstallsFilePath(env, "mytoken")
	if err := os.MkdirAll(filepath.Dir(installsPath), 0o700); err != nil {
		t.Fatal(err)
	}
	installs := analyticsInstallsFile{
		SchemaVersion: analyticsSchemaVersion,
		Installs: map[string]analyticsInstall{
			"devA": {
				Platform: "mac", Arch: "arm64", OSVersion: "26.1", Locale: "zh-CN",
				FirstVersion: "6.6.1", FirstSeen: now.Add(-1 * time.Hour).Format(time.RFC3339),
				LastVersion: "6.6.1", LastSeen: now.Format(time.RFC3339),
			},
			"devB": {
				Platform: "mac", Arch: "arm64", OSVersion: "26.0", Locale: "en-US",
				FirstVersion: "6.6.1", FirstSeen: now.AddDate(0, 0, -20).Format(time.RFC3339),
				LastVersion: "6.6.0", LastSeen: now.Format(time.RFC3339),
			},
			"devC": {
				Platform: "mac", Arch: "x86_64", OSVersion: "25.6", Locale: "ja-JP",
				FirstVersion: "6.6.1", FirstSeen: now.AddDate(0, 0, -60).Format(time.RFC3339),
				LastVersion: "6.5.0", LastSeen: now.AddDate(0, 0, -3).Format(time.RFC3339),
			},
			"devD": {
				Platform: "android", Arch: "arm64-v8a", OSVersion: "15", Locale: "zh-CN",
				FirstVersion: "6.6.1", FirstSeen: now.AddDate(0, 0, -10).Format(time.RFC3339),
				LastVersion: "6.6.1", LastSeen: now.Format(time.RFC3339),
			},
		},
	}
	raw, err := json.Marshal(installs)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(installsPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	for offset := -405; offset <= 5; offset++ {
		date := addAnalyticsDays(today, offset)
		path := filepath.Join(env.cfg.DataDir, "analytics", "daily", "mytoken", date+".json")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		active := map[string]string{}
		if offset%2 == 0 {
			active["devA"] = "6.6.1"
		}
		if offset%3 == 0 {
			active["devB"] = "6.6.0"
		}
		if offset%5 == 0 {
			active["devC"] = "6.5.0"
		}
		if offset%4 == 0 {
			active["devD"] = "6.6.1"
		}
		if offset == -100 {
			// Ensure the 6.6.0 adoption publish day has a non-zero mac install
			// count/share so adoption-first-day assertions are meaningful.
			active["devB"] = "6.6.0"
		}
		doc := analyticsDailyFile{
			SchemaVersion: analyticsSchemaVersion,
			Date:          date,
			Active:        active,
			Updates:       []analyticsUpdateEvent{},
			Downloads: map[string]int64{
				"mac/6.6.1/MyToken-6.6.1-arm64.dmg/app": int64(1 + (offset+1000)%3),
				"mac/6.6.1/MyToken-6.6.1-arm64.dmg/web": int64((offset + 1000) % 2),
			},
			Checks: map[string]int64{
				"mac/6.6.1": int64(2 + (offset+1000)%5),
				"mac/6.6.0": int64((offset + 1000) % 3),
			},
			DownloadLastAt: map[string]string{
				"mac/6.6.1/MyToken-6.6.1-arm64.dmg/app": now.UTC().Format(time.RFC3339),
			},
		}
		if offset%7 == 0 {
			doc.Updates = []analyticsUpdateEvent{{
				From: "6.6.0", To: "6.6.1", Platform: "mac", Arch: "arm64",
				At:         now.Add(time.Duration(offset) * 24 * time.Hour).Format(time.RFC3339),
				InstallKey: "devA",
			}}
		}
		data, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// TestAnalyticsWindowedLoadRange verifies L-06: ComputeAnalytics loads only
// the union of the query window, the fixed last-30-days active range, and
// each stable release's adoption range (clamped to the 400-day retention).
// Future and expired files are never read/cached.
func TestAnalyticsWindowedLoadRange(t *testing.T) {
	env := newTestEnv(t, func(c *config.Config) {
		c.AnalyticsFlushInterval = 5 * time.Minute
	})
	now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return now })
	writeAnalyticsWindowFixture(t, env, now)
	today := analyticsDayKey(now)

	cases := []struct {
		days        int
		start       string
		wantActive  int
		wantUpdates int
		wantDl      int
		wantChecks  int
		wantNew     int
		wantMac     int
		wantAndroid int
	}{
		{1, addAnalyticsDays(today, -100), 4, 1, 2, 3, 1, 3, 1},   // first day today (offset 0)
		{7, addAnalyticsDays(today, -100), 2, 0, 2, 7, 0, 2, 0},   // first day today-6 (offset -6)
		{30, addAnalyticsDays(today, -100), 0, 0, 4, 5, 0, 0, 0},  // first day today-29 (offset -29)
		{365, addAnalyticsDays(today, -364), 2, 1, 1, 3, 0, 1, 1}, // first day today-364 (offset -364)
	}
	for _, tc := range cases {
		analyticsWindowClearCache(env.svc)
		resp := env.svc.ComputeAnalytics("mytoken", tc.days)
		if resp.Days != tc.days {
			t.Errorf("days=%d response Days=%d", tc.days, resp.Days)
		}
		got := analyticsWindowLoadedDates(env.svc)
		want := expectedAnalyticsDateRange(today, tc.start, today)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("days=%d loaded %d daily dates [%s..%s], want %d [%s..%s]",
				tc.days, len(got), firstDate(got), lastDate(got), len(want), firstDate(want), lastDate(want))
			if len(got) <= 12 && len(want) <= 12 {
				t.Errorf("days=%d loaded=%v want=%v", tc.days, got, want)
			}
		}
		if len(got) > 0 && (got[0] < tc.start || got[len(got)-1] > today) {
			t.Errorf("days=%d loaded dates outside [%s,%s]: %v..%v", tc.days, tc.start, today, got[0], got[len(got)-1])
		}
		if len(resp.Daily) != maxInt(tc.days, 1) {
			t.Errorf("days=%d response daily entries=%d, want %d", tc.days, len(resp.Daily), maxInt(tc.days, 1))
		}
		first := resp.Daily[0]
		wantFirstDate := addAnalyticsDays(today, -(maxInt(tc.days, 1) - 1))
		if first.Date != wantFirstDate || first.Active != tc.wantActive || first.Updates != tc.wantUpdates ||
			first.Downloads != tc.wantDl || first.Checks != tc.wantChecks || first.NewInstalls != tc.wantNew ||
			first.ByPlatform["mac"] != tc.wantMac || first.ByPlatform["android"] != tc.wantAndroid {
			t.Errorf("days=%d first daily entry = %+v, want date=%s active=%d updates=%d dl=%d checks=%d new=%d mac=%d android=%d",
				tc.days, first, wantFirstDate, tc.wantActive, tc.wantUpdates, tc.wantDl, tc.wantChecks, tc.wantNew, tc.wantMac, tc.wantAndroid)
		}
		adopt, ok := findAdoption(resp.Adoption, "mac", "6.6.0")
		if !ok || len(adopt.DailyInstalls) == 0 {
			t.Fatalf("days=%d missing adoption for mac/6.6.0: %+v", tc.days, resp.Adoption)
		}
		adoptFirst := adopt.DailyInstalls[0]
		wantAdoptDate := addAnalyticsDays(today, -100)
		if adoptFirst.Date != wantAdoptDate || adoptFirst.Installs != 1 || adoptFirst.Share != analyticsRatio(1, 3) {
			t.Errorf("days=%d adoption first day = %+v, want date=%s installs=1 share=%v", tc.days, adoptFirst, wantAdoptDate, analyticsRatio(1, 3))
		}
	}
}

func firstDate(dates []string) string {
	if len(dates) == 0 {
		return ""
	}
	return dates[0]
}

func lastDate(dates []string) string {
	if len(dates) == 0 {
		return ""
	}
	return dates[len(dates)-1]
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// TestAnalyticsWindowedMatchesFullLoad ensures the windowed loader produces
// exactly the same response document as the legacy full-file loader for
// every query window size, including multi-day windows, future files, and
// files older than the retention cutoff.
func TestAnalyticsWindowedMatchesFullLoad(t *testing.T) {
	defer func() { testAnalyticsForceFullDailyLoad = false }()
	env := newTestEnv(t, func(c *config.Config) {
		c.AnalyticsFlushInterval = 5 * time.Minute
	})
	now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return now })
	writeAnalyticsWindowFixture(t, env, now)

	for _, days := range []int{1, 7, 30, 365} {
		analyticsWindowClearCache(env.svc)
		testAnalyticsForceFullDailyLoad = true
		startFull := time.Now()
		full := env.svc.ComputeAnalytics("mytoken", days)
		fullDur := time.Since(startFull)
		testAnalyticsForceFullDailyLoad = false

		analyticsWindowClearCache(env.svc)
		startWin := time.Now()
		windowed := env.svc.ComputeAnalytics("mytoken", days)
		winDur := time.Since(startWin)

		if !reflect.DeepEqual(full, windowed) {
			fb, _ := json.Marshal(full)
			wb, _ := json.Marshal(windowed)
			t.Fatalf("days=%d windowed response differs from full-load response\nfull:     %s\nwindowed: %s", days, fb, wb)
		}
		adopt, ok := findAdoption(windowed.Adoption, "mac", "6.6.0")
		if !ok || len(adopt.DailyInstalls) == 0 || adopt.DailyInstalls[0].Date != addAnalyticsDays(analyticsDayKey(now), -100) || adopt.DailyInstalls[0].Installs != 1 {
			t.Errorf("days=%d windowed adoption first day = %+v, want date=today-100 installs=1 (statsStart guard)", days, adopt.DailyInstalls)
		}
		t.Logf("days=%d full-load=%v windowed=%v", days, fullDur, winDur)
	}
}

// TestAnalyticsWindowedEmptyStateAndWindowZero verifies the windowed loader
// with no analytics files and days=0 (single-day window) matches the full
// loader and creates no cache entries.
func TestAnalyticsWindowedEmptyStateAndWindowZero(t *testing.T) {
	defer func() { testAnalyticsForceFullDailyLoad = false }()
	env := newTestEnv(t, func(c *config.Config) {
		c.AnalyticsFlushInterval = 5 * time.Minute
	})
	now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return now })
	for _, days := range []int{0, 1, 365} {
		analyticsWindowClearCache(env.svc)
		testAnalyticsForceFullDailyLoad = true
		full := env.svc.ComputeAnalytics("mytoken", days)
		testAnalyticsForceFullDailyLoad = false
		windowed := env.svc.ComputeAnalytics("mytoken", days)
		if !reflect.DeepEqual(full, windowed) {
			t.Errorf("days=%d empty-state response differs full vs windowed", days)
		}
		if loaded := analyticsWindowLoadedDates(env.svc); len(loaded) != 0 {
			t.Errorf("days=%d empty state loaded dates: %v", days, loaded)
		}
		if len(windowed.Daily) != maxInt(days, 1) {
			t.Errorf("days=%d daily len=%d, want %d", days, len(windowed.Daily), maxInt(days, 1))
		}
	}
}

// TestAnalyticsWindowedSkipsOutsideRangeOversizedFiles verifies old/corrupt
// files outside the computed date range are skipped before stat/read/parse,
// are not quarantined by a bounded query, and are only quarantined when a
// wider window actually includes them. Future files are never read.
func TestAnalyticsWindowedSkipsOutsideRangeOversizedFiles(t *testing.T) {
	env := newTestEnv(t, func(c *config.Config) {
		c.AnalyticsMaxFileBytes = 1024
		c.AnalyticsFlushInterval = 5 * time.Minute
	})
	now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return now })
	env.publishMacAt(t, now.AddDate(0, 0, -100), "6.6.0", "arm64", "MyToken-6.6.0-arm64.dmg", []byte("x"))
	env.svc.setNow(func() time.Time { return now })
	today := analyticsDayKey(now)

	oldDate := addAnalyticsDays(today, -380)
	oldPath := filepath.Join(env.cfg.DataDir, "analytics", "daily", "mytoken", oldDate+".json")
	writeOversizedAnalyticsFile(t, oldPath,
		fmt.Sprintf(`{"schemaVersion":1,"date":%q,"active":{},"updates":[],"downloads":{},"checks":{}}`, oldDate))
	futureDate := addAnalyticsDays(today, 1)
	futurePath := filepath.Join(env.cfg.DataDir, "analytics", "daily", "mytoken", futureDate+".json")
	if err := os.WriteFile(futurePath,
		[]byte(fmt.Sprintf(`{"schemaVersion":1,"date":%q,"active":{},"updates":[],"downloads":{},"checks":{}}`, futureDate)), 0o600); err != nil {
		t.Fatal(err)
	}

	// days=365 loads [today-364,today]; today-380 and tomorrow are skipped.
	analyticsWindowClearCache(env.svc)
	resp := env.svc.ComputeAnalytics("mytoken", 365)
	if loaded := analyticsWindowLoadedDates(env.svc); len(loaded) != 0 {
		t.Errorf("days=365 unexpectedly loaded dates: %v", loaded)
	}
	if _, err := os.Stat(oldPath); err != nil {
		t.Errorf("outside-range oversized file should stay untouched: %v", err)
	}
	if matches, _ := filepath.Glob(oldPath + ".oversized.*"); len(matches) != 0 {
		t.Errorf("outside-range oversized file was quarantined by query: %v", matches)
	}
	if strings.Contains(env.logs.String(), "moved aside as .oversized") {
		t.Errorf("outside-range query logged quarantine:\n%s", env.logs.String())
	}
	for _, d := range resp.Daily {
		if d.Date == oldDate || d.Date == futureDate {
			t.Errorf("response daily includes out-of-window date %s", d.Date)
		}
	}
	if len(resp.Daily) != 365 {
		t.Errorf("days=365 daily entries=%d, want 365", len(resp.Daily))
	}

	// days=400 loads [today-399,today], which now includes today-380; the
	// oversized file is quarantined and treated as absent/empty as before.
	analyticsWindowClearCache(env.svc)
	resp = env.svc.ComputeAnalytics("mytoken", 400)
	if matches, _ := filepath.Glob(oldPath + ".oversized.*"); len(matches) != 1 {
		t.Errorf("in-range oversized file quarantine files=%v, want 1", matches)
	}
	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Errorf("in-range oversized file should be moved aside: err=%v", err)
	}
	if loaded := analyticsWindowLoadedDates(env.svc); len(loaded) != 0 {
		t.Errorf("in-range oversized file should not enter cache: %v", loaded)
	}
	if loaded := analyticsWindowLoadedDates(env.svc); len(loaded) != 0 {
		t.Errorf("response should not load future date: %v", loaded)
	}
	if !strings.Contains(env.logs.String(), "moved aside as .oversized") {
		t.Errorf("in-range oversized file missing quarantine warning:\n%s", env.logs.String())
	}
	if len(resp.Daily) != 400 {
		t.Errorf("days=400 daily entries=%d, want 400", len(resp.Daily))
	}
}
