package publish

import (
	"bytes"
	"encoding/json"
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

func waitForAnalyticsWrites(t *testing.T, env *testEnv, wantAtLeast int64) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if env.analyticsWrites() >= wantAtLeast {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d analytics writes (got %d)", wantAtLeast, env.analyticsWrites())
}

func analyticsDailyFilePath(env *testEnv, product string, at time.Time) string {
	return filepath.Join(env.cfg.DataDir, "analytics", "daily", product, analyticsDayKey(at)+".json")
}

func analyticsInstallsFilePath(env *testEnv, product string) string {
	return filepath.Join(env.cfg.DataDir, "analytics", "installs", product+".json")
}

func TestAnalyticsBatchFlushIntervalThresholdAndShutdown(t *testing.T) {
	t.Run("interval", func(t *testing.T) {
		env := newTestEnv(t, func(c *config.Config) {
			c.AnalyticsFlushInterval = time.Second
			c.AnalyticsFlushBatch = 100000
		})
		now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		env.svc.setNow(func() time.Time { return now })

		res := env.postTelemetry(t, telemetryMapWith(nil), nil)
		if res.status != http.StatusNoContent {
			t.Fatalf("telemetry status=%d body=%s", res.status, res.body)
		}
		waitForAnalyticsWrites(t, env, 2)
		if _, err := os.Stat(analyticsInstallsFilePath(env, "mytoken")); err != nil {
			t.Fatalf("installs file not flushed by interval ticker: %v", err)
		}
		if _, err := os.Stat(analyticsDailyFilePath(env, "mytoken", now)); err != nil {
			t.Fatalf("daily file not flushed by interval ticker: %v", err)
		}
		doc := readDailyDoc(t, analyticsDailyFilePath(env, "mytoken", now))
		if doc.Active[expectInstallKey("11111111-1111-4111-8111-111111111111")] != "6.6.0" {
			t.Errorf("flushed daily active = %+v", doc.Active)
		}
	})

	t.Run("dirty-batch-threshold", func(t *testing.T) {
		env := newTestEnv(t, func(c *config.Config) {
			c.AnalyticsFlushInterval = 5 * time.Minute
			c.AnalyticsFlushBatch = 4
		})
		now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		env.svc.setNow(func() time.Time { return now })

		first := telemetryMapWith(map[string]any{"installId": "install-0000000000000001"})
		if res := env.postTelemetry(t, first, nil); res.status != http.StatusNoContent {
			t.Fatalf("first telemetry status=%d", res.status)
		}
		if writes := env.analyticsWrites(); writes != 0 {
			t.Fatalf("writes after 1 dirty heartbeat = %d, want 0 before batch threshold", writes)
		}
		second := telemetryMapWith(map[string]any{
			"installId": "install-0000000000000002",
			"osVersion": strings.Repeat("x", 32),
			"locale":    strings.Repeat("y", 32),
		})
		if res := env.postTelemetry(t, second, nil); res.status != http.StatusNoContent {
			t.Fatalf("second telemetry status=%d", res.status)
		}
		if writes := env.analyticsWrites(); writes < 2 {
			t.Fatalf("writes after threshold = %d, want >=2 (inline threshold flush)", writes)
		}
		if _, err := os.Stat(analyticsInstallsFilePath(env, "mytoken")); err != nil {
			t.Fatalf("installs file missing after threshold flush: %v", err)
		}
	})

	t.Run("graceful-close-flush", func(t *testing.T) {
		env := newTestEnv(t, func(c *config.Config) {
			c.AnalyticsFlushInterval = 5 * time.Minute
			c.AnalyticsFlushBatch = 100000
		})
		now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		env.svc.setNow(func() time.Time { return now })
		if res := env.postTelemetry(t, telemetryMapWith(nil), nil); res.status != http.StatusNoContent {
			t.Fatalf("telemetry status=%d", res.status)
		}
		if writes := env.analyticsWrites(); writes != 0 {
			t.Fatalf("writes before Close = %d, want 0", writes)
		}
		env.svc.Close()
		if writes := env.analyticsWrites(); writes < 2 {
			t.Fatalf("writes after Close = %d, want >=2", writes)
		}
		if _, err := os.Stat(analyticsInstallsFilePath(env, "mytoken")); err != nil {
			t.Fatalf("installs file not flushed on Close: %v", err)
		}
		if _, err := os.Stat(analyticsDailyFilePath(env, "mytoken", now)); err != nil {
			t.Fatalf("daily file not flushed on Close: %v", err)
		}
	})
}

func TestAnalyticsSyncFallbackWritesImmediately(t *testing.T) {
	env := newTestEnv(t, func(c *config.Config) {
		c.AnalyticsSyncWrites = true
		c.AnalyticsFlushInterval = 5 * time.Minute
		c.AnalyticsFlushBatch = 100000
	})
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return now })

	body := telemetryMapWith(nil)
	if res := env.postTelemetry(t, body, nil); res.status != http.StatusNoContent {
		t.Fatalf("telemetry status=%d body=%s", res.status, res.body)
	}
	installsPath := analyticsInstallsFilePath(env, "mytoken")
	dailyPath := analyticsDailyFilePath(env, "mytoken", now)
	installsDoc := readInstallsDoc(t, installsPath)
	key := expectInstallKey("11111111-1111-4111-8111-111111111111")
	if installsDoc.Installs[key].LastSeen != now.Format(time.RFC3339) {
		t.Fatalf("sync writes did not persist installs: %+v", installsDoc.Installs)
	}
	if _, err := os.Stat(dailyPath); err != nil {
		t.Fatalf("sync writes did not persist daily: %v", err)
	}
	if writes := env.analyticsWrites(); writes != 2 {
		t.Fatalf("writes after first heartbeat = %d, want 2", writes)
	}

	// A repeated heartbeat inside the debounce window does not rewrite files.
	now = now.Add(10 * time.Second)
	if res := env.postTelemetry(t, body, nil); res.status != http.StatusNoContent {
		t.Fatalf("repeat telemetry status=%d", res.status)
	}
	if writes := env.analyticsWrites(); writes != 2 {
		t.Fatalf("writes after debounced heartbeat = %d, want 2", writes)
	}
	if got := readInstallsDoc(t, installsPath).Installs[key].LastSeen; got != now.Add(-10*time.Second).Format(time.RFC3339) {
		t.Errorf("debounced LastSeen = %q, want previous coarse value", got)
	}

	// After the debounce window the heartbeat updates LastSeen (installs file
	// only, because the daily active entry is unchanged).
	now = now.Add(21 * time.Second)
	if res := env.postTelemetry(t, body, nil); res.status != http.StatusNoContent {
		t.Fatalf("post-debounce telemetry status=%d", res.status)
	}
	if writes := env.analyticsWrites(); writes != 3 {
		t.Fatalf("writes after post-debounce heartbeat = %d, want 3", writes)
	}
	if got := readInstallsDoc(t, installsPath).Installs[key].LastSeen; got != now.Format(time.RFC3339) {
		t.Errorf("LastSeen after post-debounce = %q, want %q", got, now.Format(time.RFC3339))
	}

	// Static download counters also persist immediately in sync mode.
	data := []byte("sync download payload")
	filename := "MyToken-6.6.0-arm64.dmg"
	env.publishMacAt(t, now, "6.6.0", "arm64", filename, data)
	beforeWrites := env.analyticsWrites()
	res := doReq(t, http.MethodGet, env.server.URL+"/files/mytoken/mac/stable/6.6.0/"+filename, nil,
		map[string]string{"X-Real-IP": "203.0.113.5", "User-Agent": "App/1.0"}, nil, true)
	if res.status != http.StatusOK {
		t.Fatalf("download status=%d", res.status)
	}
	daily := readDailyDoc(t, dailyPath)
	if daily.Downloads["mac/6.6.0/"+filename+"/app"] != 1 {
		t.Errorf("sync download not persisted immediately: %+v", daily.Downloads)
	}
	if env.analyticsWrites() <= beforeWrites {
		t.Errorf("sync download did not write daily file (writes=%d)", env.analyticsWrites())
	}
}

func TestAnalyticsDebounceVersionAndDayBoundaries(t *testing.T) {
	env := newTestEnv(t, nil)
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return now })

	installID := "22222222-2222-4222-8222-222222222222"
	key := expectInstallKey(installID)
	body := telemetryMapWith(map[string]any{"installId": installID})
	dailyPath := analyticsDailyFilePath(env, "mytoken", now)
	installsPath := analyticsInstallsFilePath(env, "mytoken")

	if res := env.postTelemetry(t, body, nil); res.status != http.StatusNoContent {
		t.Fatalf("heartbeat t0 status=%d", res.status)
	}
	env.flushAnalytics()
	if writes := env.analyticsWrites(); writes != 2 {
		t.Fatalf("writes t0 = %d, want 2", writes)
	}
	if got := readInstallsDoc(t, installsPath).Installs[key].LastSeen; got != now.Format(time.RFC3339) {
		t.Errorf("LastSeen t0 = %q", got)
	}

	// Send at +10s and +29s from t0: both debounced.
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	for _, delta := range []time.Duration{10 * time.Second, 29 * time.Second} {
		now = base.Add(delta)
		if res := env.postTelemetry(t, body, nil); res.status != http.StatusNoContent {
			t.Fatalf("heartbeat +%v status=%d", delta, res.status)
		}
		env.flushAnalytics()
		if writes := env.analyticsWrites(); writes != 2 {
			t.Fatalf("debounced heartbeat +%v caused writes=%d, want 2", delta, writes)
		}
		if got := readInstallsDoc(t, installsPath).Installs[key].LastSeen; got != base.Format(time.RFC3339) {
			t.Errorf("LastSeen after debounced +%v = %q, want %q", delta, got, base.Format(time.RFC3339))
		}
	}
	// Exactly at the debounce boundary the heartbeat updates LastSeen again.
	now = base.Add(30 * time.Second)
	if res := env.postTelemetry(t, body, nil); res.status != http.StatusNoContent {
		t.Fatalf("boundary heartbeat status=%d", res.status)
	}
	env.flushAnalytics()
	if writes := env.analyticsWrites(); writes != 3 {
		t.Fatalf("writes at debounce boundary = %d, want 3 (installs only)", writes)
	}
	if got := readInstallsDoc(t, installsPath).Installs[key].LastSeen; got != now.Format(time.RFC3339) {
		t.Errorf("LastSeen at boundary = %q, want %q", got, now.Format(time.RFC3339))
	}

	// A version change inside the debounce window must not be debounced: it
	// updates LastVersion, the active map and appends an update event.
	now = base.Add(31 * time.Second)
	upgrade := telemetryMapWith(map[string]any{"installId": installID, "appVersion": "6.7.0", "versionCode": "6700"})
	if res := env.postTelemetry(t, upgrade, nil); res.status != http.StatusNoContent {
		t.Fatalf("upgrade status=%d", res.status)
	}
	env.flushAnalytics()
	installs := readInstallsDoc(t, installsPath)
	if installs.Installs[key].LastVersion != "6.7.0" {
		t.Errorf("LastVersion after upgrade = %q", installs.Installs[key].LastVersion)
	}
	daily := readDailyDoc(t, dailyPath)
	if daily.Active[key] != "6.7.0" || len(daily.Updates) != 1 || daily.Updates[0].From != "6.6.0" || daily.Updates[0].To != "6.7.0" {
		t.Errorf("daily after upgrade = active=%+v updates=%+v", daily.Active, daily.Updates)
	}

	// Cross-day boundary inside the debounce window still records the new
	// day's active entry and updates LastSeen.
	day1 := time.Date(2026, 6, 1, 15, 59, 50, 0, time.UTC) // 23:59:50 UTC+8 Jun 1
	now = day1
	install2 := "33333333-3333-4333-8333-333333333333"
	key2 := expectInstallKey(install2)
	body2 := telemetryMapWith(map[string]any{"installId": install2})
	if res := env.postTelemetry(t, body2, nil); res.status != http.StatusNoContent {
		t.Fatalf("day1 heartbeat status=%d", res.status)
	}
	env.flushAnalytics()
	day1Doc := readDailyDoc(t, analyticsDailyFilePath(env, "mytoken", day1))
	if day1Doc.Active[key2] != "6.6.0" {
		t.Fatalf("day1 active missing install: %+v", day1Doc.Active)
	}

	day2 := day1.Add(10 * time.Second) // 00:00:00 UTC+8 Jun 2, within 30s debounce
	now = day2
	if res := env.postTelemetry(t, body2, nil); res.status != http.StatusNoContent {
		t.Fatalf("day2 heartbeat status=%d", res.status)
	}
	env.flushAnalytics()
	day2Doc := readDailyDoc(t, analyticsDailyFilePath(env, "mytoken", day2))
	if day2Doc.Active[key2] != "6.6.0" {
		t.Fatalf("cross-day same-version heartbeat lost new day active entry: %+v", day2Doc.Active)
	}
	if len(day2Doc.Updates) != 0 {
		t.Errorf("cross-day same-version heartbeat produced update event: %+v", day2Doc.Updates)
	}
	if got := readInstallsDoc(t, installsPath).Installs[key2].LastSeen; got != day2.Format(time.RFC3339) {
		t.Errorf("cross-day LastSeen = %q, want %q", got, day2.Format(time.RFC3339))
	}
}

func TestAnalyticsUpdateEventsCoalesceAndCap(t *testing.T) {
	installID := "44444444-4444-4444-8444-444444444444"

	t.Run("coalesce-oscillation", func(t *testing.T) {
		env := newTestEnv(t, nil)
		base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		now := base
		env.svc.setNow(func() time.Time { return now })

		if res := env.postTelemetry(t, telemetryMapWith(map[string]any{"installId": installID, "appVersion": "1.0.0"}), nil); res.status != http.StatusNoContent {
			t.Fatalf("initial status=%d", res.status)
		}
		versions := []string{"1.0.1", "1.0.0", "1.0.1", "1.0.0", "1.0.1", "1.0.0", "1.0.1", "1.0.0"}
		for i, v := range versions {
			now = base.Add(time.Duration(i+1) * time.Second)
			if res := env.postTelemetry(t, telemetryMapWith(map[string]any{"installId": installID, "appVersion": v}), nil); res.status != http.StatusNoContent {
				t.Fatalf("oscillation %d status=%d", i, res.status)
			}
		}
		env.flushAnalytics()
		daily := readDailyDoc(t, analyticsDailyFilePath(env, "mytoken", base))
		if len(daily.Updates) != 2 {
			t.Fatalf("coalesced oscillation updates = %d, want 2 (%+v)", len(daily.Updates), daily.Updates)
		}
		for _, ev := range daily.Updates {
			if ev.InstallKey != expectInstallKey(installID) {
				t.Errorf("update event missing hashed install key: %+v", ev)
			}
		}
		installs := readInstallsDoc(t, analyticsInstallsFilePath(env, "mytoken"))
		if installs.Installs[expectInstallKey(installID)].LastVersion != "1.0.0" {
			t.Errorf("LastVersion after oscillation = %q", installs.Installs[expectInstallKey(installID)].LastVersion)
		}
	})

	t.Run("per-install-cap", func(t *testing.T) {
		env := newTestEnv(t, nil)
		base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		now := base
		env.svc.setNow(func() time.Time { return now })
		if res := env.postTelemetry(t, telemetryMapWith(map[string]any{"installId": installID, "appVersion": "1.0.0"}), nil); res.status != http.StatusNoContent {
			t.Fatalf("initial status=%d", res.status)
		}
		for i := 1; i <= 8; i++ {
			now = base.Add(time.Duration(i) * time.Second)
			v := fmt.Sprintf("1.0.%d", i)
			if res := env.postTelemetry(t, telemetryMapWith(map[string]any{"installId": installID, "appVersion": v}), nil); res.status != http.StatusNoContent {
				t.Fatalf("transition %d status=%d", i, res.status)
			}
		}
		env.flushAnalytics()
		daily := readDailyDoc(t, analyticsDailyFilePath(env, "mytoken", base))
		if len(daily.Updates) != analyticsMaxUpdatesPerInstallPerDay {
			t.Fatalf("per-install capped updates = %d, want %d", len(daily.Updates), analyticsMaxUpdatesPerInstallPerDay)
		}
		if daily.Active[expectInstallKey(installID)] != "1.0.8" {
			t.Errorf("active version after capped updates = %q, want 1.0.8", daily.Active[expectInstallKey(installID)])
		}
		if !strings.Contains(env.logs.String(), "analytics updates per-install limit reached") {
			t.Errorf("missing per-install updates limit warning:\n%s", env.logs.String())
		}
	})

	t.Run("daily-cap", func(t *testing.T) {
		env := newTestEnv(t, func(c *config.Config) { c.AnalyticsMaxUpdates = 3 })
		base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		now := base
		env.svc.setNow(func() time.Time { return now })
		for i := 0; i < 6; i++ {
			id := fmt.Sprintf("install-%016d", i)
			now = base.Add(time.Duration(i*2) * time.Second)
			if res := env.postTelemetry(t, telemetryMapWith(map[string]any{"installId": id, "appVersion": "1.0.0"}), nil); res.status != http.StatusNoContent {
				t.Fatalf("seed %d status=%d", i, res.status)
			}
			now = base.Add(time.Duration(i*2+1) * time.Second)
			if res := env.postTelemetry(t, telemetryMapWith(map[string]any{"installId": id, "appVersion": "1.0.1"}), nil); res.status != http.StatusNoContent {
				t.Fatalf("upgrade %d status=%d", i, res.status)
			}
		}
		env.flushAnalytics()
		daily := readDailyDoc(t, analyticsDailyFilePath(env, "mytoken", base))
		if len(daily.Updates) != 3 {
			t.Fatalf("daily capped updates = %d, want 3", len(daily.Updates))
		}
		if !strings.Contains(env.logs.String(), "analytics daily updates limit reached") {
			t.Errorf("missing daily updates limit warning:\n%s", env.logs.String())
		}
	})
}

func TestAnalyticsMapCapsEvictionAndFileSizeCap(t *testing.T) {
	t.Run("install-and-active-caps", func(t *testing.T) {
		env := newTestEnv(t, func(c *config.Config) {
			c.AnalyticsMaxInstalls = 5
			c.AnalyticsMaxActive = 3
			c.AnalyticsFlushInterval = 5 * time.Minute
			c.AnalyticsFlushBatch = 100000
		})
		now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		env.svc.setNow(func() time.Time { return now })
		var installIDs []string
		for i := 0; i < 8; i++ {
			id := fmt.Sprintf("install-%016d", i)
			installIDs = append(installIDs, id)
			if res := env.postTelemetry(t, telemetryMapWith(map[string]any{"installId": id}), nil); res.status != http.StatusNoContent {
				t.Fatalf("install %d status=%d", i, res.status)
			}
		}
		env.flushAnalytics()
		installs := readInstallsDoc(t, analyticsInstallsFilePath(env, "mytoken"))
		if len(installs.Installs) != 5 {
			t.Fatalf("installs map len = %d, want cap 5", len(installs.Installs))
		}
		for i := 3; i < 8; i++ {
			if _, ok := installs.Installs[expectInstallKey(installIDs[i])]; !ok {
				t.Errorf("installs map missing newest key %d after LRU eviction", i)
			}
		}
		daily := readDailyDoc(t, analyticsDailyFilePath(env, "mytoken", now))
		if len(daily.Active) != 3 {
			t.Fatalf("daily active len = %d, want cap 3", len(daily.Active))
		}
		for i := 5; i < 8; i++ {
			if _, ok := daily.Active[expectInstallKey(installIDs[i])]; !ok {
				t.Errorf("daily active missing newest key %d after eviction", i)
			}
		}
		logs := env.logs.String()
		for _, want := range []string{
			"analytics installs limit reached; evicting oldest install record",
			"analytics daily active limit reached; evicting oldest active entry",
		} {
			if !strings.Contains(logs, want) {
				t.Errorf("logs missing %q:\n%s", want, logs)
			}
		}
		// No plaintext installId or IP appears in warnings/files.
		raw, _ := os.ReadFile(analyticsInstallsFilePath(env, "mytoken"))
		for _, id := range installIDs {
			if bytes.Contains(raw, []byte(id)) || strings.Contains(logs, id) {
				t.Errorf("plaintext installId %q leaked", id)
			}
		}
	})

	t.Run("file-size-cap", func(t *testing.T) {
		env := newTestEnv(t, func(c *config.Config) {
			c.AnalyticsMaxFileBytes = 2048
			c.AnalyticsMaxInstalls = 100
			c.AnalyticsMaxActive = 100
			c.AnalyticsFlushInterval = 5 * time.Minute
			c.AnalyticsFlushBatch = 100000
		})
		now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		env.svc.setNow(func() time.Time { return now })
		const totalInstalls = 60
		for i := 0; i < totalInstalls; i++ {
			id := fmt.Sprintf("install-%016d", i)
			body := telemetryMapWith(map[string]any{
				"installId": id,
				"osVersion": fmt.Sprintf("os-%029d", i),
				"locale":    fmt.Sprintf("loc-%028d", i),
			})
			if res := env.postTelemetry(t, body, nil); res.status != http.StatusNoContent {
				t.Fatalf("install %d status=%d", i, res.status)
			}
		}
		env.flushAnalytics()
		installsPath := analyticsInstallsFilePath(env, "mytoken")
		dailyPath := analyticsDailyFilePath(env, "mytoken", now)
		installsInfo, err := os.Stat(installsPath)
		if err != nil {
			t.Fatal(err)
		}
		dailyInfo, err := os.Stat(dailyPath)
		if err != nil {
			t.Fatal(err)
		}
		if installsInfo.Size() > 2048 {
			t.Errorf("installs file size = %d, exceeds cap 2048", installsInfo.Size())
		}
		if dailyInfo.Size() > 2048 {
			t.Errorf("daily file size = %d, exceeds cap 2048", dailyInfo.Size())
		}
		installs := readInstallsDoc(t, installsPath)
		if len(installs.Installs) == 0 || len(installs.Installs) >= totalInstalls {
			t.Errorf("trimmed installs len = %d, want 1..%d", len(installs.Installs), totalInstalls-1)
		}
		daily := readDailyDoc(t, dailyPath)
		if len(daily.Active) == 0 || len(daily.Active) >= totalInstalls {
			t.Errorf("trimmed active len = %d, want 1..%d", len(daily.Active), totalInstalls-1)
		}
		logs := env.logs.String()
		for _, want := range []string{
			"analytics installs file exceeds size limit",
			"analytics daily file exceeds size limit",
		} {
			if !strings.Contains(logs, want) {
				t.Errorf("logs missing %q:\n%s", want, logs)
			}
		}
	})
}

func TestAnalyticsWriteAmplificationBoundedUnderAbuse(t *testing.T) {
	env := newTestEnv(t, func(c *config.Config) {
		c.AnalyticsFlushInterval = 5 * time.Minute
		c.AnalyticsFlushBatch = 100000
		c.AnalyticsMaxInstalls = 10
		c.AnalyticsMaxActive = 10
		c.AnalyticsMaxCheckKeys = 8
		c.AnalyticsMaxDownloadKeys = 4
		c.AnalyticsDebounce = 30 * time.Second
	})
	now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return now })

	// Phase 1: 100 random/distinct install heartbeats from 100 distinct IPs
	// (distributed amplification) within one minute.
	for i := 0; i < 100; i++ {
		id := fmt.Sprintf("install-%016d", i)
		headers := map[string]string{"X-Real-IP": fmt.Sprintf("192.0.2.%d", i+1)}
		if res := env.postTelemetry(t, telemetryMapWith(map[string]any{"installId": id}), headers); res.status != http.StatusNoContent {
			t.Fatalf("heartbeat %d status=%d body=%s", i, res.status, res.body)
		}
	}
	if writes := env.analyticsWrites(); writes != 0 {
		t.Fatalf("writes before explicit flush = %d, want 0 (batched)", writes)
	}
	env.flushAnalytics()
	if writes := env.analyticsWrites(); writes != 2 {
		t.Fatalf("writes after flush = %d, want 2 (installs + one daily file)", writes)
	}

	// Phase 2: massive rot, download fingerprint and UA rotation traffic.
	data := []byte("bounded payload")
	filename := "MyToken-6.6.0-arm64.dmg"
	env.publishMacAt(t, now, "6.6.0", "arm64", filename, data)
	assetPath := "/files/mytoken/mac/stable/6.6.0/" + filename
	for i := 0; i < 50; i++ {
		ip := fmt.Sprintf("198.51.100.%d", i+1)
		res := doReq(t, http.MethodGet, env.server.URL+assetPath, nil, map[string]string{
			"X-Real-IP":  ip,
			"User-Agent": fmt.Sprintf("App/%d.0", i),
		}, nil, true)
		if res.status != http.StatusOK {
			t.Fatalf("download %d status=%d", i, res.status)
		}
	}
	latestPath := "/manifests/mytoken/mac/stable/latest.json"
	for i := 0; i < 30; i++ {
		ip := fmt.Sprintf("198.51.100.%d", i+101)
		ua := fmt.Sprintf("MyToken/9.9.%d", i-1)
		if i == 0 {
			// Create the unknown bucket first so excess versions fold into it.
			ua = "curl/8.0.0"
		}
		res := doReq(t, http.MethodGet, env.server.URL+latestPath, nil, map[string]string{
			"X-Real-IP":  ip,
			"User-Agent": ua,
		}, nil, true)
		if res.status != http.StatusOK {
			t.Fatalf("check %d status=%d", i, res.status)
		}
	}
	if writes := env.analyticsWrites(); writes != 2 {
		t.Fatalf("writes during abuse phase = %d, want still 2", writes)
	}
	env.flushAnalytics()
	if writes := env.analyticsWrites(); writes != 3 {
		t.Fatalf("writes after abuse flush = %d, want 3 (daily only)", writes)
	}

	installs := readInstallsDoc(t, analyticsInstallsFilePath(env, "mytoken"))
	if len(installs.Installs) > 10 {
		t.Errorf("installs map len = %d, exceeds cap 10", len(installs.Installs))
	}
	daily := readDailyDoc(t, analyticsDailyFilePath(env, "mytoken", now))
	if len(daily.Active) > 10 {
		t.Errorf("active map len = %d, exceeds cap 10", len(daily.Active))
	}
	if len(daily.Checks) > 8 {
		t.Errorf("checks keys = %d, exceeds cap 8 (%+v)", len(daily.Checks), daily.Checks)
	}
	if len(daily.Downloads) > 4 {
		t.Errorf("downloads keys = %d, exceeds cap 4 (%+v)", len(daily.Downloads), daily.Downloads)
	}
	var downloadsTotal int64
	for _, n := range daily.Downloads {
		downloadsTotal += n
	}
	if downloadsTotal != 50 {
		t.Errorf("download total = %d, want 50", downloadsTotal)
	}
	var checksTotal int64
	for _, n := range daily.Checks {
		checksTotal += n
	}
	if checksTotal != 30 {
		t.Errorf("check total = %d, want 30 (all requests counted into bounded keys)", checksTotal)
	}
	// File sizes are bounded by the caps (well under the default 16 MiB).
	for _, path := range []string{analyticsInstallsFilePath(env, "mytoken"), analyticsDailyFilePath(env, "mytoken", now)} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() > env.cfg.AnalyticsMaxFileBytes {
			t.Errorf("%s size = %d exceeds cap %d", path, info.Size(), env.cfg.AnalyticsMaxFileBytes)
		}
	}

	// Phase 3: repeated heartbeats for the surviving installs inside the
	// debounce window must not dirty or rewrite files.
	before := env.analyticsWrites()
	for i := 0; i < 10; i++ {
		id := fmt.Sprintf("install-%016d", 90+i) // the last 10 survive LRU eviction
		for j := 0; j < 10; j++ {
			ip := fmt.Sprintf("203.0.113.%d", (i*10+j)%200+1)
			if res := env.postTelemetry(t, telemetryMapWith(map[string]any{"installId": id}),
				map[string]string{"X-Real-IP": ip}); res.status != http.StatusNoContent {
				t.Fatalf("repeat heartbeat %d/%d status=%d body=%s", i, j, res.status, res.body)
			}
		}
	}
	env.flushAnalytics()
	if writes := env.analyticsWrites(); writes != before {
		t.Errorf("debounced repeat heartbeats caused %d writes, want 0", writes-before)
	}
}

func TestCheckVersionWhitelistUnknownAndKeysCap(t *testing.T) {
	doCheck := func(t *testing.T, env *testEnv, path, ip, ua string) {
		t.Helper()
		res := doReq(t, http.MethodGet, env.server.URL+path, nil, map[string]string{
			"X-Real-IP":  ip,
			"User-Agent": ua,
		}, nil, true)
		if res.status != http.StatusOK {
			t.Fatalf("check %s UA=%q status=%d", path, ua, res.status)
		}
	}

	t.Run("product-token-and-unknown-normalization", func(t *testing.T) {
		env := newTestEnv(t, nil)
		now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
		env.svc.setNow(func() time.Time { return now })
		env.publishMacAt(t, now, "2.0.0", "arm64", "MyToken-2.0.0-arm64.dmg", []byte("v2"))
		env.publishMacAt(t, now, "6.6.0", "arm64", "MyToken-6.6.0-arm64.dmg", []byte("v6"))
		latest := "/manifests/mytoken/mac/stable/latest.json"

		cases := []struct {
			ip string
			ua string
		}{
			{"203.0.113.10", "MyToken/6.6.0"},
			{"203.0.113.11", "mytoken/6.6.0"},  // product-id token supported
			{"203.0.113.12", "MyToken/6.5.9"},  // valid semver not published -> bounded observed whitelist
			{"203.0.113.13", "curl/8.0.0"},     // unknown
			{"203.0.113.14", "MyToken/6.6"},    // invalid semver -> unknown
			{"203.0.113.15", "OtherApp/6.6.0"}, // other product token -> unknown
		}
		for _, tc := range cases {
			doCheck(t, env, latest, tc.ip, tc.ua)
		}
		env.flushAnalytics()
		daily := readDailyDoc(t, analyticsDailyFilePath(env, "mytoken", now))
		want := map[string]int64{
			"mac/6.6.0":   2,
			"mac/6.5.9":   1,
			"mac/unknown": 3,
		}
		if len(daily.Checks) != len(want) {
			t.Fatalf("checks = %+v, want %+v", daily.Checks, want)
		}
		for k, n := range want {
			if daily.Checks[k] != n {
				t.Errorf("checks[%q] = %d, want %d (all=%+v)", k, daily.Checks[k], n, daily.Checks)
			}
		}
		raw, _ := os.ReadFile(analyticsDailyFilePath(env, "mytoken", now))
		for _, tc := range cases {
			if bytes.Contains(raw, []byte(tc.ua)) || bytes.Contains(raw, []byte(tc.ip)) {
				t.Errorf("daily file leaked plaintext UA/IP (%q/%q)", tc.ua, tc.ip)
			}
		}
	})

	t.Run("bounded-observed-whitelist-and-published-versions", func(t *testing.T) {
		env := newTestEnv(t, nil)
		now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
		env.svc.setNow(func() time.Time { return now })
		env.publishMacAt(t, now, "2.0.0", "arm64", "MyToken-2.0.0-arm64.dmg", []byte("v2"))
		env.publishMacAt(t, now, "6.6.0", "arm64", "MyToken-6.6.0-arm64.dmg", []byte("v6"))
		latest := "/manifests/mytoken/mac/stable/latest.json"

		doCheck(t, env, latest, "203.0.113.1", "curl/8.0.0") // create mac/unknown first
		for i := 0; i < analyticsMaxObservedCheckVersionsPerPlatform+6; i++ {
			ip := fmt.Sprintf("10.0.%d.%d", i/250, i%250+1)
			doCheck(t, env, latest, ip, fmt.Sprintf("MyToken/1.0.%d", i))
		}
		// Something above the observed whitelist still counts as known if it
		// has a published manifest version.
		doCheck(t, env, latest, "10.0.99.1", "MyToken/2.0.0")
		env.flushAnalytics()
		daily := readDailyDoc(t, analyticsDailyFilePath(env, "mytoken", now))
		var total int64
		for _, n := range daily.Checks {
			total += n
		}
		wantTotal := int64(1 + analyticsMaxObservedCheckVersionsPerPlatform + 6 + 1)
		if total != wantTotal {
			t.Errorf("checks total = %d, want %d", total, wantTotal)
		}
		wantKeys := analyticsMaxObservedCheckVersionsPerPlatform + 2 // + unknown + published 2.0.0
		if len(daily.Checks) != wantKeys {
			t.Errorf("checks key count = %d, want %d", len(daily.Checks), wantKeys)
		}
		if daily.Checks["mac/unknown"] != 1+6 {
			t.Errorf("mac/unknown = %d, want %d", daily.Checks["mac/unknown"], 1+6)
		}
		if daily.Checks["mac/2.0.0"] != 1 {
			t.Errorf("published version mac/2.0.0 = %d, want 1", daily.Checks["mac/2.0.0"])
		}
	})

	t.Run("unknown-folded-when-cap-full-without-unknown", func(t *testing.T) {
		env := newTestEnv(t, func(c *config.Config) { c.AnalyticsMaxCheckKeys = 2 })
		now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
		env.svc.setNow(func() time.Time { return now })
		env.publishMacAt(t, now, "6.6.0", "arm64", "MyToken-6.6.0-arm64.dmg", []byte("v6"))
		latest := "/manifests/mytoken/mac/stable/latest.json"
		doCheck(t, env, latest, "10.2.0.1", "MyToken/3.0.1")
		doCheck(t, env, latest, "10.2.0.2", "MyToken/3.0.2")
		doCheck(t, env, latest, "10.2.0.3", "curl/8.0.0")
		env.flushAnalytics()
		daily := readDailyDoc(t, analyticsDailyFilePath(env, "mytoken", now))
		if len(daily.Checks) != 2 {
			t.Fatalf("checks keys = %d, want cap 2 (%+v)", len(daily.Checks), daily.Checks)
		}
		if daily.Checks["mac/unknown"] != 1 {
			t.Errorf("unknown UA not recorded when cap full: %+v", daily.Checks)
		}
		if !strings.Contains(env.logs.String(), "folding excess checks into unknown") {
			t.Errorf("missing check key cap warning:\n%s", env.logs.String())
		}
	})

	t.Run("checks-key-cap", func(t *testing.T) {
		env := newTestEnv(t, func(c *config.Config) { c.AnalyticsMaxCheckKeys = 5 })
		now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
		env.svc.setNow(func() time.Time { return now })
		env.publishMacAt(t, now, "6.6.0", "arm64", "MyToken-6.6.0-arm64.dmg", []byte("v6"))
		latest := "/manifests/mytoken/mac/stable/latest.json"

		doCheck(t, env, latest, "203.0.113.1", "curl/8.0.0") // mac/unknown
		for i := 0; i < 10; i++ {
			ip := fmt.Sprintf("10.1.0.%d", i+1)
			doCheck(t, env, latest, ip, fmt.Sprintf("MyToken/3.0.%d", i))
		}
		env.flushAnalytics()
		daily := readDailyDoc(t, analyticsDailyFilePath(env, "mytoken", now))
		if len(daily.Checks) != 5 {
			t.Fatalf("checks keys = %d, want cap 5 (%+v)", len(daily.Checks), daily.Checks)
		}
		var total int64
		for _, n := range daily.Checks {
			total += n
		}
		// Excess new versions fold into the existing mac/unknown key.
		if total != 11 {
			t.Errorf("checks total = %d, want 11", total)
		}
		if daily.Checks["mac/unknown"] != 7 {
			t.Errorf("mac/unknown = %d, want 7", daily.Checks["mac/unknown"])
		}
	})
}

func TestDownloadKeysCapAndRotatedUA(t *testing.T) {
	env := newTestEnv(t, func(c *config.Config) {
		c.AnalyticsMaxDownloadKeys = 2
		c.AnalyticsFlushInterval = 5 * time.Minute
		c.AnalyticsFlushBatch = 100000
	})
	now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return now })
	for _, v := range []string{"1.0.0", "1.0.1", "1.0.2"} {
		env.publishMacAt(t, now, v, "arm64", "MyToken-"+v+"-arm64.dmg", []byte("payload "+v))
	}
	get := func(v, ip, ua string, headers map[string]string) httpResult {
		t.Helper()
		h := map[string]string{"X-Real-IP": ip, "User-Agent": ua}
		for k, val := range headers {
			h[k] = val
		}
		return doReq(t, http.MethodGet, env.server.URL+"/files/mytoken/mac/stable/"+v+"/MyToken-"+v+"-arm64.dmg", nil, h, nil, true)
	}
	for i, v := range []string{"1.0.0", "1.0.1", "1.0.2"} {
		if res := get(v, fmt.Sprintf("203.0.113.%d", i+1), "App/1.0", nil); res.status != http.StatusOK {
			t.Fatalf("download %s status=%d", v, res.status)
		}
	}
	env.flushAnalytics()
	daily := readDailyDoc(t, analyticsDailyFilePath(env, "mytoken", now))
	if len(daily.Downloads) != 2 {
		t.Fatalf("downloads keys = %d, want cap 2 (%+v)", len(daily.Downloads), daily.Downloads)
	}
	var total int64
	for _, n := range daily.Downloads {
		total += n
	}
	if total != 2 {
		t.Errorf("download total after capped third key = %d, want 2", total)
	}
	if !strings.Contains(env.logs.String(), "analytics daily download key limit reached") {
		t.Errorf("missing download key limit warning:\n%s", env.logs.String())
	}

	// Rotating UA for the same IP/path does not amplify counts.
	beforeWrites := env.analyticsWrites()
	beforeCount := daily.Downloads["mac/1.0.0/MyToken-1.0.0-arm64.dmg/app"]
	for i := 0; i < 20; i++ {
		if res := get("1.0.0", "203.0.113.99", fmt.Sprintf("Rotating/%d.0", i), nil); res.status != http.StatusOK {
			t.Fatalf("rotated download %d status=%d", i, res.status)
		}
	}
	env.flushAnalytics()
	after := readDailyDoc(t, analyticsDailyFilePath(env, "mytoken", now))
	if after.Downloads["mac/1.0.0/MyToken-1.0.0-arm64.dmg/app"] != beforeCount+1 {
		t.Errorf("rotated UA downloads = %d, want %d (single deduped count)",
			after.Downloads["mac/1.0.0/MyToken-1.0.0-arm64.dmg/app"], beforeCount+1)
	}
	if writes := env.analyticsWrites() - beforeWrites; writes != 1 {
		t.Errorf("rotated UA flush writes = %d, want 1 daily file write", writes)
	}
}

func TestStaticCountRateLimitsPreserveResponses(t *testing.T) {
	env := adminEnv(t, nil)
	now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return now })
	data := []byte("installer bytes for limiter test")
	filename := "MyToken-6.6.0-arm64.dmg"
	env.publishMacAt(t, now, "6.6.0", "arm64", filename, data)
	assetPath := "/files/mytoken/mac/stable/6.6.0/" + filename
	latestPath := "/manifests/mytoken/mac/stable/latest.json"

	// Per-IP count limiters set to 1 request/minute for direct testing.
	env.handler.downloadLimiter = newSlidingWindowLimiter(1, time.Minute)
	env.handler.checkLimiter = newSlidingWindowLimiter(1, time.Minute)

	get := func(path, ip, ua string, extra map[string]string) httpResult {
		t.Helper()
		h := map[string]string{"X-Real-IP": ip, "User-Agent": ua}
		for k, v := range extra {
			h[k] = v
		}
		return doReq(t, http.MethodGet, env.server.URL+path, nil, h, nil, true)
	}

	// Same IP: first (app) counted; second (web referer, distinct source key)
	// is rate-limited at the counter level but still returns the full file.
	res := get(assetPath, "203.0.113.5", "App/1.0", nil)
	if res.status != http.StatusOK || !bytes.Equal(res.body, data) {
		t.Fatalf("first download status=%d body=%q", res.status, res.body)
	}
	lastMod := res.header.Get("Last-Modified")
	res = get(assetPath, "203.0.113.5", "App/1.0", map[string]string{"Referer": testBaseURL + "/p/mytoken/"})
	if res.status != http.StatusOK || !bytes.Equal(res.body, data) {
		t.Fatalf("rate-limited download was not served intact: status=%d len=%d", res.status, len(res.body))
	}
	// A different IP counts independently.
	res = get(assetPath, "203.0.113.6", "App/1.0", nil)
	if res.status != http.StatusOK || !bytes.Equal(res.body, data) {
		t.Fatalf("other IP download status=%d", res.status)
	}
	// Range, HEAD and conditional 304 remain intact under the counter limiter.
	res = doReq(t, http.MethodGet, env.server.URL+assetPath, nil, map[string]string{
		"X-Real-IP": "203.0.113.5", "Range": "bytes=0-3",
	}, nil, true)
	if res.status != http.StatusPartialContent || len(res.body) != 4 {
		t.Fatalf("Range status=%d len=%d", res.status, len(res.body))
	}
	res = doReq(t, http.MethodHead, env.server.URL+assetPath, nil, map[string]string{
		"X-Real-IP": "203.0.113.5",
	}, nil, true)
	if res.status != http.StatusOK || len(res.body) != 0 {
		t.Fatalf("HEAD status=%d len=%d", res.status, len(res.body))
	}
	if lastMod != "" {
		res = doReq(t, http.MethodGet, env.server.URL+assetPath, nil, map[string]string{
			"X-Real-IP": "203.0.113.5", "If-Modified-Since": lastMod,
		}, nil, true)
		if res.status != http.StatusNotModified || len(res.body) != 0 {
			t.Fatalf("conditional GET status=%d len=%d, want 304", res.status, len(res.body))
		}
	}

	// Same IP check: second request with another UA is not counted, manifest
	// still returns 200 with the full JSON.
	res = get(latestPath, "203.0.113.20", "MyToken/6.6.0", nil)
	if res.status != http.StatusOK || !strings.Contains(string(res.body), `"version": "6.6.0"`) {
		t.Fatalf("first check status=%d body=%s", res.status, res.body)
	}
	res = get(latestPath, "203.0.113.20", "MyToken/6.5.8", nil)
	if res.status != http.StatusOK || !strings.Contains(string(res.body), `"version": "6.6.0"`) {
		t.Fatalf("rate-limited check was not served: status=%d body=%s", res.status, res.body)
	}
	res = get(latestPath, "203.0.113.21", "MyToken/6.5.8", nil)
	if res.status != http.StatusOK {
		t.Fatalf("other IP check status=%d", res.status)
	}

	env.flushAnalytics()
	daily := readDailyDoc(t, analyticsDailyFilePath(env, "mytoken", now))
	appKey := "mac/6.6.0/" + filename + "/app"
	webKey := "mac/6.6.0/" + filename + "/web"
	if daily.Downloads[appKey] != 2 || daily.Downloads[webKey] != 0 {
		t.Errorf("downloads under per-IP limit = %+v, want app=2 web=0", daily.Downloads)
	}
	if daily.Checks["mac/6.6.0"] != 1 || daily.Checks["mac/6.5.8"] != 1 {
		t.Errorf("checks under per-IP limit = %+v", daily.Checks)
	}
	if !strings.Contains(env.logs.String(), "public analytics counting rate limited; skipping count") {
		t.Errorf("missing counter rate-limit warning:\n%s", env.logs.String())
	}
}

func TestStaticCountGlobalLimiterAndTelemetryGlobalLimiter(t *testing.T) {
	t.Run("static-global-limit-skips-count-only", func(t *testing.T) {
		env := adminEnv(t, nil)
		now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
		env.svc.setNow(func() time.Time { return now })
		data := []byte("global limiter payload")
		filename := "MyToken-6.6.0-arm64.dmg"
		env.publishMacAt(t, now, "6.6.0", "arm64", filename, data)
		assetPath := "/files/mytoken/mac/stable/6.6.0/" + filename
		env.handler.downloadGlobalLimiter = newFixedWindowLimiter(1, time.Minute)
		for i, ip := range []string{"203.0.113.30", "203.0.113.31", "203.0.113.32"} {
			res := doReq(t, http.MethodGet, env.server.URL+assetPath, nil,
				map[string]string{"X-Real-IP": ip, "User-Agent": "App/1.0"}, nil, true)
			if res.status != http.StatusOK || !bytes.Equal(res.body, data) {
				t.Fatalf("global-limited download %d status=%d body=%q", i, res.status, res.body)
			}
		}
		env.flushAnalytics()
		daily := readDailyDoc(t, analyticsDailyFilePath(env, "mytoken", now))
		if got := daily.Downloads["mac/6.6.0/"+filename+"/app"]; got != 1 {
			t.Errorf("download count under global limit = %d, want 1", got)
		}
		if !strings.Contains(env.logs.String(), "global public analytics counting rate limited; skipping count") {
			t.Errorf("missing global count-limit warning:\n%s", env.logs.String())
		}
	})

	t.Run("telemetry-global-429-and-recovery", func(t *testing.T) {
		env := newTestEnv(t, nil)
		now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
		env.svc.setNow(func() time.Time { return now })
		env.handler.telemetryGlobalLimiter = newFixedWindowLimiter(2, time.Minute)
		body := telemetryMapWith(nil)
		for i, ip := range []string{"203.0.113.40", "203.0.113.41"} {
			res := env.postTelemetry(t, body, map[string]string{"X-Real-IP": ip})
			if res.status != http.StatusNoContent {
				t.Fatalf("telemetry %d status=%d body=%s", i, res.status, res.body)
			}
		}
		res := env.postTelemetry(t, body, map[string]string{"X-Real-IP": "203.0.113.42"})
		expectError(t, res.status, res.body, http.StatusTooManyRequests, "rate_limited")
		if res.header.Get("Retry-After") == "" {
			t.Error("global 429 missing Retry-After")
		}
		now = now.Add(time.Minute + time.Second)
		res = env.postTelemetry(t, body, map[string]string{"X-Real-IP": "203.0.113.42"})
		if res.status != http.StatusNoContent {
			t.Fatalf("telemetry after global window status=%d body=%s", res.status, res.body)
		}
	})
}

func TestAnalyticsCountsDisabledSwitch(t *testing.T) {
	env := adminEnv(t, func(c *config.Config) {
		c.AnalyticsCountsDisabled = true
		c.AnalyticsFlushInterval = 5 * time.Minute
		c.AnalyticsFlushBatch = 100000
	})
	now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return now })
	data := []byte("counts disabled payload")
	filename := "MyToken-6.6.0-arm64.dmg"
	env.publishMacAt(t, now, "6.6.0", "arm64", filename, data)

	res := doReq(t, http.MethodGet, env.server.URL+"/files/mytoken/mac/stable/6.6.0/"+filename, nil,
		map[string]string{"X-Real-IP": "203.0.113.50", "User-Agent": "App/1.0"}, nil, true)
	if res.status != http.StatusOK || !bytes.Equal(res.body, data) {
		t.Fatalf("download with counts disabled status=%d", res.status)
	}
	res = doReq(t, http.MethodGet, env.server.URL+"/manifests/mytoken/mac/stable/latest.json", nil,
		map[string]string{"X-Real-IP": "203.0.113.50", "User-Agent": "MyToken/6.6.0"}, nil, true)
	if res.status != http.StatusOK {
		t.Fatalf("manifest with counts disabled status=%d", res.status)
	}
	// Telemetry still works and is recorded.
	if res := env.postTelemetry(t, telemetryMapWith(nil), nil); res.status != http.StatusNoContent {
		t.Fatalf("telemetry with counts disabled status=%d body=%s", res.status, res.body)
	}
	res, resp := env.fetchAnalytics(t, "mytoken", "days=7")
	if res.status != http.StatusOK {
		t.Fatalf("analytics status=%d body=%s", res.status, res.body)
	}
	if resp.Totals.Downloads != 0 || resp.Totals.Checks != 0 || len(resp.Downloads) != 0 || len(resp.Checks) != 0 {
		t.Errorf("counts recorded while disabled: downloads=%d checks=%d %+v %+v",
			resp.Totals.Downloads, resp.Totals.Checks, resp.Downloads, resp.Checks)
	}
	if resp.Telemetry.InstallsKnown != 1 {
		t.Errorf("telemetry not recorded while counts disabled: %+v", resp.Telemetry)
	}
}

func TestAnalyticsQueryVisibilityInAsyncMode(t *testing.T) {
	env := adminEnv(t, func(c *config.Config) {
		c.AnalyticsFlushInterval = 5 * time.Minute
		c.AnalyticsFlushBatch = 100000
	})
	now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return now })
	data := []byte("visibility payload")
	filename := "MyToken-6.6.0-arm64.dmg"
	env.publishMacAt(t, now, "6.6.0", "arm64", filename, data)
	if res := env.postTelemetry(t, telemetryMapWith(nil), nil); res.status != http.StatusNoContent {
		t.Fatalf("telemetry status=%d", res.status)
	}
	if res := doReq(t, http.MethodGet, env.server.URL+"/files/mytoken/mac/stable/6.6.0/"+filename, nil,
		map[string]string{"X-Real-IP": "203.0.113.60", "User-Agent": "App/1.0"}, nil, true); res.status != http.StatusOK {
		t.Fatalf("download status=%d", res.status)
	}
	if res := doReq(t, http.MethodGet, env.server.URL+"/manifests/mytoken/mac/stable/latest.json", nil,
		map[string]string{"X-Real-IP": "203.0.113.61", "User-Agent": "MyToken/6.6.0"}, nil, true); res.status != http.StatusOK {
		t.Fatalf("check status=%d", res.status)
	}
	if writes := env.analyticsWrites(); writes != 0 {
		t.Fatalf("writes before query = %d, want 0", writes)
	}
	res, resp := env.fetchAnalytics(t, "mytoken", "days=7")
	if res.status != http.StatusOK {
		t.Fatalf("analytics status=%d body=%s", res.status, res.body)
	}
	if resp.Telemetry.InstallsKnown != 1 || resp.Totals.Downloads != 1 || resp.Totals.Checks != 1 {
		t.Errorf("query did not see pending async data: known=%d downloads=%d checks=%d",
			resp.Telemetry.InstallsKnown, resp.Totals.Downloads, resp.Totals.Checks)
	}
	if writes := env.analyticsWrites(); writes < 2 {
		t.Errorf("query flush wrote %d files, want >=2", writes)
	}
}

func TestAnalyticsWritesDoNotBlockPublishOrAdmin(t *testing.T) {
	env := adminEnv(t, nil)
	now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return now })
	keep := 100
	auto := false
	if _, err := env.svc.SaveRetention("mytoken", RetentionInput{KeepVersions: &keep, AutoCleanup: &auto}); err != nil {
		t.Fatalf("disable auto cleanup: %v", err)
	}
	// Simulate a slow in-progress analytics flush for mytoken by holding the
	// analytics-only per-product flush lock. Publishing and telemetry (async
	// batching) must not wait for it.
	unlockAnalytics := env.svc.analytics.flushLocks.Lock("mytoken")
	type publishOutcome struct {
		status int
		body   []byte
		err    error
	}
	published := make(chan publishOutcome, 1)
	pubData := []byte("publish while analytics flushing")
	pubManifestJSON := mustJSON(t, macManifest("1.0.0", assetFor("arm64", "MyToken-1.0.0-arm64.dmg", pubData)))
	go func() {
		status, body, err := postPublishConcurrent(env.server.URL, testTokenMyToken, pubManifestJSON, "asset-0", "MyToken-1.0.0-arm64.dmg", pubData)
		published <- publishOutcome{status: status, body: body, err: err}
	}()
	select {
	case outcome := <-published:
		if outcome.err != nil || outcome.status != http.StatusCreated {
			unlockAnalytics()
			t.Fatalf("publish while analytics flush held status=%d err=%v body=%s", outcome.status, outcome.err, outcome.body)
		}
	case <-time.After(5 * time.Second):
		unlockAnalytics()
		t.Fatal("publish blocked by analytics flush lock")
	}
	// Async telemetry responds promptly as well.
	if res := env.postTelemetry(t, telemetryMapWith(nil), nil); res.status != http.StatusNoContent {
		unlockAnalytics()
		t.Fatalf("telemetry while analytics flush held status=%d body=%s", res.status, res.body)
	}
	unlockAnalytics()
	env.flushAnalytics()

	// Concurrency smoke: analytics floods and publishes in parallel; -race
	// must pass and both must make progress.
	env2 := adminEnv(t, nil)
	env2.svc.setNow(func() time.Time { return now })
	if _, err := env2.svc.SaveRetention("mytoken", RetentionInput{KeepVersions: &keep, AutoCleanup: &auto}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var pubErrs sync.Map
	for i := 0; i < 4; i++ {
		i := i
		data := []byte(fmt.Sprintf("parallel publish %d", i))
		version := fmt.Sprintf("2.0.%d", i)
		filename := "MyToken-" + version + "-arm64.dmg"
		manifestJSON := mustJSON(t, macManifest(version, assetFor("arm64", filename, data)))
		wg.Add(1)
		go func() {
			defer wg.Done()
			status, body, _ := postPublishConcurrent(env2.server.URL, testTokenMyToken, manifestJSON, "asset-0", filename, data)
			if status != http.StatusCreated {
				pubErrs.Store(i, fmt.Sprintf("status=%d body=%s", status, body))
			}
		}()
	}
	for i := 0; i < 8; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			id := fmt.Sprintf("install-%016d", i)
			payload, _ := json.Marshal(telemetryMapWith(map[string]any{"installId": id}))
			req, err := http.NewRequest(http.MethodPost, env2.server.URL+"/api/v1/telemetry", bytes.NewReader(payload))
			if err != nil {
				return
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Real-IP", fmt.Sprintf("203.0.113.%d", 100+i))
			resp, err := http.DefaultClient.Do(req)
			if err == nil {
				resp.Body.Close()
			}
		}()
	}
	wg.Wait()
	pubErrs.Range(func(k, v any) bool {
		t.Errorf("parallel publish %v failed: %v", k, v)
		return true
	})
	env2.flushAnalytics()
	installs := readInstallsDoc(t, analyticsInstallsFilePath(env2, "mytoken"))
	if len(installs.Installs) < 8 {
		t.Errorf("telemetry installs during parallel publish = %d, want 8", len(installs.Installs))
	}
}

func TestAnalyticsFailuresDoNotAffectPublicPaths(t *testing.T) {
	// Re-run the failure-path assertion with sync mode and async mode to cover
	// both write paths: blocked daily directory logs warnings but downloads,
	// manifests and telemetry still succeed.
	for _, syncWrites := range []bool{false, true} {
		name := "async"
		if syncWrites {
			name = "sync"
		}
		t.Run(name, func(t *testing.T) {
			env := adminEnv(t, func(c *config.Config) { c.AnalyticsSyncWrites = syncWrites })
			now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
			env.svc.setNow(func() time.Time { return now })
			blocker := filepath.Join(env.cfg.DataDir, "analytics", "daily", "mytoken")
			if err := os.WriteFile(blocker, []byte("blocker"), 0o600); err != nil {
				t.Fatal(err)
			}
			filename := "MyToken-6.6.0-arm64.dmg"
			data := []byte("still downloadable")
			env.publishMacAt(t, now, "6.6.0", "arm64", filename, data)
			res := doReq(t, http.MethodGet, env.server.URL+"/files/mytoken/mac/stable/6.6.0/"+filename, nil,
				map[string]string{"X-Real-IP": "203.0.113.70", "User-Agent": "App/1.0"}, nil, true)
			if res.status != http.StatusOK || !bytes.Equal(res.body, data) {
				t.Fatalf("download status=%d", res.status)
			}
			res = doReq(t, http.MethodGet, env.server.URL+"/manifests/mytoken/mac/stable/latest.json", nil,
				map[string]string{"X-Real-IP": "203.0.113.71", "User-Agent": "MyToken/6.6.0"}, nil, true)
			if res.status != http.StatusOK {
				t.Fatalf("manifest status=%d", res.status)
			}
			if res := env.postTelemetry(t, telemetryMapWith(nil), nil); res.status != http.StatusNoContent {
				t.Fatalf("telemetry status=%d body=%s", res.status, res.body)
			}
			env.flushAnalytics()
			logs := env.logs.String()
			for _, want := range []string{
				"failed to record analytics download",
				"failed to record analytics check",
				"failed to write analytics daily file",
			} {
				if !strings.Contains(logs, want) {
					t.Errorf("logs missing %q:\n%s", want, logs)
				}
			}
			res, resp := env.fetchAnalytics(t, "mytoken", "days=7")
			if res.status != http.StatusOK {
				t.Fatalf("analytics status=%d body=%s", res.status, res.body)
			}
			if resp.Telemetry.InstallsKnown != 1 || resp.Totals.Downloads != 0 || resp.Totals.Checks != 0 {
				t.Errorf("analytics after failed writes: known=%d downloads=%d checks=%d",
					resp.Telemetry.InstallsKnown, resp.Totals.Downloads, resp.Totals.Checks)
			}
		})
	}
}
