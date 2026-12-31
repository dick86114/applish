package publish

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dick86114/applish/server/internal/config"
)

func TestParseCheckUserAgentVersion(t *testing.T) {
	cases := []struct {
		ua      string
		product string
		want    string
	}{
		{"MyToken/6.6.0", "mytoken", "6.6.0"},
		{"mytoken/6.6.0", "mytoken", "6.6.0"},
		{"MyToken/6.6.0 (Mac OS X 26.1)", "mytoken", "6.6.0"},
		{"MyToken/6.6.0-preview.1", "mytoken", "6.6.0-preview.1"},
		{"Foo/1.0 MyToken/6.5.8 bar", "mytoken", "6.5.8"},
		{"newapp/1.2.3", "newapp", "1.2.3"},
		{"NewApp/1.2.3", "newapp", "1.2.3"},
		{"other/1.2.3", "newapp", "unknown"},
		{"MyToken/6.6", "mytoken", "unknown"},
		{"MyToken/6.6.0.1", "mytoken", "unknown"},
		{"MyToken/not-a-version", "mytoken", "unknown"},
		{"OtherApp/6.6.0", "mytoken", "unknown"},
		{"", "mytoken", "unknown"},
		{"NotMyToken/6.6.0", "mytoken", "unknown"},
		{"MyToken/6.6.0; MyToken/6.5.8", "mytoken", "6.6.0"},
		{"MyToken/" + strings.Repeat("1", 70), "mytoken", "unknown"},
	}
	for _, tc := range cases {
		if got := parseCheckUserAgentVersion(tc.ua, tc.product); got != tc.want {
			t.Errorf("parseCheckUserAgentVersion(%q, %q) = %q, want %q", tc.ua, tc.product, got, tc.want)
		}
	}
}

func TestDownloadSourceDetection(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "http://download.example.com/files/x", nil)
	req.Host = "download.example.com"
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Proto", "https")
	cfg := config.Config{BaseURL: ""}
	trusted := newTrustedProxySet(cfg.TrustedProxies)

	if got := downloadSource(req, cfg, trusted); got != "app" {
		t.Errorf("missing referer source = %q, want app", got)
	}
	req.Header.Set("Referer", "https://download.example.com/p/mytoken/")
	if got := downloadSource(req, cfg, trusted); got != "web" {
		t.Errorf("same-origin referer source = %q, want web", got)
	}
	req.Header.Set("Referer", "http://download.example.com/p/mytoken/") // scheme differs
	if got := downloadSource(req, cfg, trusted); got != "app" {
		t.Errorf("different-scheme referer source = %q, want app", got)
	}
	req.Header.Set("Referer", "https://other.example.com/p/mytoken/")
	if got := downloadSource(req, cfg, trusted); got != "app" {
		t.Errorf("cross-origin referer source = %q, want app", got)
	}
	req.Header.Set("Referer", "not a url")
	if got := downloadSource(req, cfg, trusted); got != "app" {
		t.Errorf("invalid referer source = %q, want app", got)
	}
	req.Header.Set("Referer", "https://download.example.com/p/mytoken/")
	if got := downloadSource(req, config.Config{BaseURL: "https://download.example.com"}, trusted); got != "web" {
		t.Errorf("base-url referer source = %q, want web", got)
	}
}

func TestStaticDownloadCountingAndDedupe(t *testing.T) {
	env := adminEnv(t, nil)
	now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return now })

	data := []byte("installer payload for analytics")
	filename := "MyToken-6.6.0-arm64.dmg"
	env.publishMacAt(t, time.Date(2026, 6, 10, 1, 0, 0, 0, time.UTC), "6.6.0", "arm64", filename, data)
	assetPath := "/files/mytoken/mac/stable/6.6.0/" + filename

	do := func(method string, headers map[string]string) httpResult {
		t.Helper()
		env.svc.setNow(func() time.Time { return now })
		return doReq(t, method, env.server.URL+assetPath, nil, headers, nil, true)
	}
	dailyDownloads := func() map[string]int64 {
		t.Helper()
		docs := env.svc.loadAnalyticsDailyFiles("mytoken")
		doc := docs["2026-06-10"]
		if doc == nil {
			return map[string]int64{}
		}
		out := map[string]int64{}
		for k, v := range doc.Downloads {
			out[k] = v
		}
		return out
	}
	appKey := "mac/6.6.0/" + filename + "/app"
	webKey := "mac/6.6.0/" + filename + "/web"

	// In-app download (no Referer) -> app.
	res := do(http.MethodGet, map[string]string{"X-Real-IP": "203.0.113.5", "User-Agent": "App/1.0"})
	if res.status != http.StatusOK || !bytes.Equal(res.body, data) {
		t.Fatalf("download 1 status=%d body=%q", res.status, res.body)
	}
	if got := dailyDownloads(); got[appKey] != 1 || len(got) != 1 {
		t.Fatalf("downloads after first = %+v", got)
	}

	// Same fingerprint within 10 minutes is deduplicated.
	res = do(http.MethodGet, map[string]string{"X-Real-IP": "203.0.113.5", "User-Agent": "App/1.0"})
	if res.status != http.StatusOK {
		t.Fatalf("download repeat status=%d", res.status)
	}
	if got := dailyDownloads(); got[appKey] != 1 {
		t.Fatalf("dedupe failed: %+v", got)
	}

	// Different IP counts separately, but a rotated User-Agent on the same IP
	// and path must not bypass the 10-minute dedupe (UA is not in the key).
	res = do(http.MethodGet, map[string]string{"X-Real-IP": "203.0.113.6", "User-Agent": "App/1.0"})
	if res.status != http.StatusOK {
		t.Fatalf("download other IP status=%d", res.status)
	}
	res = do(http.MethodGet, map[string]string{"X-Real-IP": "203.0.113.5", "User-Agent": "App/2.0"})
	if res.status != http.StatusOK {
		t.Fatalf("download rotated UA status=%d", res.status)
	}
	if got := dailyDownloads(); got[appKey] != 2 {
		t.Fatalf("downloads after fingerprint variants = %+v", got)
	}

	// Same-origin Referer (configured base URL) is classified web and is a
	// distinct source/fingerprint.
	res = do(http.MethodGet, map[string]string{
		"X-Real-IP":  "203.0.113.5",
		"User-Agent": "App/1.0",
		"Referer":    testBaseURL + "/p/mytoken/",
	})
	if res.status != http.StatusOK {
		t.Fatalf("web download status=%d", res.status)
	}
	if got := dailyDownloads(); got[webKey] != 1 || got[appKey] != 2 {
		t.Fatalf("downloads after web referer = %+v", got)
	}

	// Same-origin Referer derived from the request host (when it differs from
	// the configured base URL) is also web.
	res = do(http.MethodGet, map[string]string{
		"X-Real-IP":  "203.0.113.9",
		"User-Agent": "Safari/18",
		"Referer":    env.server.URL + "/p/mytoken/",
	})
	if res.status != http.StatusOK {
		t.Fatalf("request-origin web download status=%d", res.status)
	}
	if got := dailyDownloads(); got[webKey] != 2 {
		t.Fatalf("downloads after request-origin referer = %+v", got)
	}

	// Cross-origin Referer is app.
	res = do(http.MethodGet, map[string]string{
		"X-Real-IP":  "203.0.113.7",
		"User-Agent": "App/1.0",
		"Referer":    "https://other.example/p/mytoken/",
	})
	if res.status != http.StatusOK {
		t.Fatalf("cross-origin download status=%d", res.status)
	}
	if got := dailyDownloads(); got[appKey] != 3 {
		t.Fatalf("downloads after cross-origin referer = %+v", got)
	}

	// HEAD is not counted.
	res = do(http.MethodHead, map[string]string{"X-Real-IP": "203.0.113.5", "User-Agent": "App/1.0"})
	if res.status != http.StatusOK || len(res.body) != 0 {
		t.Fatalf("HEAD status=%d body=%q", res.status, res.body)
	}
	// Range request is not counted.
	res = do(http.MethodGet, map[string]string{
		"X-Real-IP":  "203.0.113.8",
		"User-Agent": "App/1.0",
		"Range":      "bytes=0-3",
	})
	if res.status != http.StatusPartialContent || len(res.body) != 4 {
		t.Fatalf("Range status=%d body=%q", res.status, res.body)
	}
	// Missing file is not counted; non-GET is rejected.
	env.svc.setNow(func() time.Time { return now })
	res = doReq(t, http.MethodGet, env.server.URL+"/files/mytoken/mac/stable/6.6.0/missing.dmg", nil,
		map[string]string{"X-Real-IP": "203.0.113.8", "User-Agent": "App/1.0"}, nil, true)
	if res.status != http.StatusNotFound {
		t.Fatalf("missing file status=%d", res.status)
	}
	env.svc.setNow(func() time.Time { return now })
	res = doReq(t, http.MethodPost, env.server.URL+assetPath, nil,
		map[string]string{"X-Real-IP": "203.0.113.8"}, nil, true)
	expectError(t, res.status, res.body, http.StatusMethodNotAllowed, "method_not_allowed")

	if got := dailyDownloads(); got[appKey] != 3 || got[webKey] != 2 || len(got) != 2 {
		t.Fatalf("downloads after HEAD/Range/404 = %+v", got)
	}

	// After the 10-minute dedupe TTL the original fingerprint counts again.
	now = now.Add(10*time.Minute + time.Second)
	res = do(http.MethodGet, map[string]string{"X-Real-IP": "203.0.113.5", "User-Agent": "App/1.0"})
	if res.status != http.StatusOK {
		t.Fatalf("post-TTL download status=%d", res.status)
	}
	if got := dailyDownloads(); got[appKey] != 4 || got[webKey] != 2 {
		t.Fatalf("downloads after TTL expiry = %+v", got)
	}

	// Analytics API aggregates the downloads with web/app split and the last
	// download timestamp.
	env.svc.setNow(func() time.Time { return now })
	res, resp := env.fetchAnalytics(t, "mytoken", "days=7")
	if res.status != http.StatusOK {
		t.Fatalf("analytics status=%d body=%s", res.status, res.body)
	}
	if len(resp.Downloads) != 1 {
		t.Fatalf("analytics downloads = %+v", resp.Downloads)
	}
	dl := resp.Downloads[0]
	if dl.Version != "6.6.0" || dl.Platform != "mac" || dl.Filename != filename ||
		dl.Count != 6 || dl.Web != 2 || dl.App != 4 ||
		dl.LastDownloadedAt != now.UTC().Format(time.RFC3339) {
		t.Errorf("analytics download = %+v", dl)
	}
	if resp.Totals.Downloads != 6 || resp.UpdateFunnel.Downloads != 6 {
		t.Errorf("download totals=%d funnel=%+v", resp.Totals.Downloads, resp.UpdateFunnel)
	}
}

func TestStaticCheckCountingAndDedupe(t *testing.T) {
	env := adminEnv(t, nil)
	now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return now })

	env.publishMacAt(t, time.Date(2026, 6, 10, 1, 0, 0, 0, time.UTC), "6.6.0", "arm64", "MyToken-6.6.0-arm64.dmg", []byte("mac"))
	env.publishAndroidAt(t, time.Date(2026, 6, 10, 1, 30, 0, 0, time.UTC), "7.0.0", 7000, "MyToken-7.0.0.apk", []byte("apk"))

	latestMac := "/manifests/mytoken/mac/stable/latest.json"
	latestAndroid := "/manifests/mytoken/android/stable/latest.json"
	do := func(method, path string, headers map[string]string) httpResult {
		t.Helper()
		env.svc.setNow(func() time.Time { return now })
		return doReq(t, method, env.server.URL+path, nil, headers, nil, true)
	}
	dailyChecks := func() map[string]int64 {
		t.Helper()
		doc := env.svc.loadAnalyticsDailyFiles("mytoken")["2026-06-10"]
		if doc == nil {
			return map[string]int64{}
		}
		out := map[string]int64{}
		for k, v := range doc.Checks {
			out[k] = v
		}
		return out
	}

	res := do(http.MethodGet, latestMac, map[string]string{"X-Real-IP": "203.0.113.5", "User-Agent": "MyToken/6.6.0 (Mac OS X 26.1)"})
	if res.status != http.StatusOK {
		t.Fatalf("latest check status=%d", res.status)
	}
	if got := dailyChecks(); got["mac/6.6.0"] != 1 || len(got) != 1 {
		t.Fatalf("checks after first = %+v", got)
	}
	// Duplicate fingerprint within 10 minutes is deduplicated.
	res = do(http.MethodGet, latestMac, map[string]string{"X-Real-IP": "203.0.113.5", "User-Agent": "MyToken/6.6.0 (Mac OS X 26.1)"})
	if res.status != http.StatusOK {
		t.Fatalf("repeat check status=%d", res.status)
	}
	if got := dailyChecks(); got["mac/6.6.0"] != 1 {
		t.Fatalf("check dedupe failed: %+v", got)
	}
	// Rotating UA on the same IP+path within the dedupe TTL must not bypass
	// dedupe or enlarge the checks key space; non-matching UA maps to unknown.
	res = do(http.MethodGet, latestMac, map[string]string{"X-Real-IP": "203.0.113.5", "User-Agent": "MyToken/6.5.8"})
	if res.status != http.StatusOK {
		t.Fatalf("rotated UA check status=%d", res.status)
	}
	res = do(http.MethodGet, latestMac, map[string]string{"X-Real-IP": "203.0.113.5", "User-Agent": "curl/8.0.0"})
	if res.status != http.StatusOK {
		t.Fatalf("rotated unknown UA check status=%d", res.status)
	}
	if got := dailyChecks(); len(got) != 1 || got["mac/6.6.0"] != 1 {
		t.Fatalf("rotated UA bypassed check dedupe: %+v", got)
	}
	// Distinct IPs count separately; non-matching UA -> unknown.
	res = do(http.MethodGet, latestMac, map[string]string{"X-Real-IP": "203.0.113.11", "User-Agent": "MyToken/6.5.8"})
	if res.status != http.StatusOK {
		t.Fatalf("old version check status=%d", res.status)
	}
	res = do(http.MethodGet, latestMac, map[string]string{"X-Real-IP": "203.0.113.12", "User-Agent": "curl/8.0.0"})
	if res.status != http.StatusOK {
		t.Fatalf("unknown UA check status=%d", res.status)
	}
	res = do(http.MethodGet, latestMac, map[string]string{"X-Real-IP": "203.0.113.6", "User-Agent": "MyToken/7.0.0-preview.1"})
	if res.status != http.StatusOK {
		t.Fatalf("preview check status=%d", res.status)
	}
	res = do(http.MethodGet, latestAndroid, map[string]string{"X-Real-IP": "203.0.113.6", "User-Agent": "MyToken/7.0.0"})
	if res.status != http.StatusOK {
		t.Fatalf("android check status=%d", res.status)
	}
	got := dailyChecks()
	for key, want := range map[string]int64{
		"mac/6.6.0":           1,
		"mac/6.5.8":           1,
		"mac/unknown":         1,
		"mac/7.0.0-preview.1": 1,
		"android/7.0.0":       1,
	} {
		if got[key] != want {
			t.Errorf("checks[%q] = %d, want %d (all=%+v)", key, got[key], want, got)
		}
	}

	// HEAD, Range, version manifests, history and missing files are not counted.
	res = do(http.MethodHead, latestMac, map[string]string{"X-Real-IP": "203.0.113.7", "User-Agent": "MyToken/8.0.0"})
	if res.status != http.StatusOK {
		t.Fatalf("HEAD check status=%d", res.status)
	}
	res = do(http.MethodGet, latestMac, map[string]string{"X-Real-IP": "203.0.113.7", "User-Agent": "MyToken/8.0.1", "Range": "bytes=0-3"})
	if res.status != http.StatusPartialContent {
		t.Fatalf("Range check status=%d", res.status)
	}
	for _, path := range []string{
		"/manifests/mytoken/mac/stable/versions/6.6.0.json",
		"/manifests/mytoken/mac/stable/history.json",
	} {
		res = do(http.MethodGet, path, map[string]string{"X-Real-IP": "203.0.113.7", "User-Agent": "MyToken/9.0.0"})
		if res.status != http.StatusOK {
			t.Fatalf("non-latest manifest %s status=%d", path, res.status)
		}
	}
	res = do(http.MethodGet, "/manifests/mytoken/mac/stable/nope.json", map[string]string{"X-Real-IP": "203.0.113.7", "User-Agent": "MyToken/9.0.1"})
	if res.status != http.StatusNotFound {
		t.Fatalf("missing manifest status=%d", res.status)
	}
	got = dailyChecks()
	for _, key := range []string{"mac/8.0.0", "mac/8.0.1", "mac/9.0.0", "mac/9.0.1"} {
		if got[key] != 0 {
			t.Errorf("unexpected check recorded for %s: %+v", key, got)
		}
	}

	// After the dedupe TTL the original fingerprint counts again.
	now = now.Add(10*time.Minute + time.Second)
	res = do(http.MethodGet, latestMac, map[string]string{"X-Real-IP": "203.0.113.5", "User-Agent": "MyToken/6.6.0 (Mac OS X 26.1)"})
	if res.status != http.StatusOK {
		t.Fatalf("post-TTL check status=%d", res.status)
	}
	got = dailyChecks()
	if got["mac/6.6.0"] != 2 {
		t.Fatalf("checks after TTL = %+v", got)
	}

	env.svc.setNow(func() time.Time { return now })
	res, resp := env.fetchAnalytics(t, "mytoken", "days=7")
	if res.status != http.StatusOK {
		t.Fatalf("analytics status=%d body=%s", res.status, res.body)
	}
	if resp.Totals.Checks != 6 || resp.UpdateFunnel.Checks != 6 {
		t.Errorf("checks total = %d funnel=%d, want 6", resp.Totals.Checks, resp.UpdateFunnel.Checks)
	}
	if len(resp.Checks) != 5 {
		t.Fatalf("checks ranking = %+v", resp.Checks)
	}
	if resp.Checks[0] != (AnalyticsCheck{Version: "6.6.0", Platform: "mac", Count: 2}) {
		t.Errorf("checks[0] = %+v", resp.Checks[0])
	}
	countByKey := map[string]int{}
	for _, c := range resp.Checks {
		countByKey[c.Platform+"/"+c.Version] = c.Count
	}
	for key, want := range map[string]int{
		"mac/6.6.0":           2,
		"mac/6.5.8":           1,
		"mac/unknown":         1,
		"mac/7.0.0-preview.1": 1,
		"android/7.0.0":       1,
	} {
		if countByKey[key] != want {
			t.Errorf("analytics checks[%s] = %d, want %d", key, countByKey[key], want)
		}
	}
}

func TestAnalyticsWriteFailureDoesNotAffectMainFlow(t *testing.T) {
	env := adminEnv(t, nil)
	fixed := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return fixed })

	// Make analytics/daily/<product> impossible to create (regular file in the
	// way) so every analytics write fails.
	blocker := filepath.Join(env.cfg.DataDir, "analytics", "daily", "mytoken")
	if err := os.WriteFile(blocker, []byte("blocker"), 0o600); err != nil {
		t.Fatalf("write blocker: %v", err)
	}

	data := []byte("still downloadable")
	filename := "MyToken-6.6.0-arm64.dmg"
	env.publishMacAt(t, fixed, "6.6.0", "arm64", filename, data)

	assetPath := "/files/mytoken/mac/stable/6.6.0/" + filename
	res := doReq(t, http.MethodGet, env.server.URL+assetPath, nil, map[string]string{"X-Real-IP": "203.0.113.5", "User-Agent": "App/1.0"}, nil, true)
	if res.status != http.StatusOK || !bytes.Equal(res.body, data) {
		t.Fatalf("download with failing analytics status=%d body=%q", res.status, res.body)
	}
	res = doReq(t, http.MethodGet, env.server.URL+"/manifests/mytoken/mac/stable/latest.json", nil, map[string]string{"User-Agent": "MyToken/6.6.0"}, nil, true)
	if res.status != http.StatusOK || !strings.Contains(string(res.body), `"version": "6.6.0"`) {
		t.Fatalf("manifest with failing analytics status=%d body=%s", res.status, res.body)
	}
	res = env.postTelemetry(t, telemetryMapWith(nil), nil)
	if res.status != http.StatusNoContent {
		t.Fatalf("telemetry with failing analytics write status=%d body=%s", res.status, res.body)
	}

	// Publish / landing / admin cleanup still work.
	if status, _, _ := env.get("/p/mytoken/"); status != http.StatusOK {
		t.Fatalf("landing status=%d", status)
	}
	res = env.apiReq(t, http.MethodPost, "/api/v1/admin/products/mytoken/cleanup",
		strings.NewReader(`{"dryRun":true}`), "application/json", nil,
		map[string]string{"Authorization": "Bearer " + testAdminToken})
	if res.status != http.StatusOK {
		t.Fatalf("cleanup dryRun status=%d body=%s", res.status, res.body)
	}
	// Telemetry installs file was still written even though the daily write
	// failed; analytics query stays available and reports no serverside counts.
	env.svc.setNow(func() time.Time { return fixed })
	res, resp := env.fetchAnalytics(t, "mytoken", "days=7")
	if res.status != http.StatusOK {
		t.Fatalf("analytics with failed writes status=%d body=%s", res.status, res.body)
	}
	if resp.Telemetry.InstallsKnown != 1 || resp.Totals.Downloads != 0 || resp.Totals.Checks != 0 {
		t.Errorf("analytics after failed writes = known=%d downloads=%d checks=%d",
			resp.Telemetry.InstallsKnown, resp.Totals.Downloads, resp.Totals.Checks)
	}
	logs := env.logs.String()
	for _, want := range []string{"failed to record analytics download", "failed to record analytics check", "failed to write analytics daily file"} {
		if !strings.Contains(logs, want) {
			t.Errorf("logs missing %q", want)
		}
	}
}

func TestAnalyticsStaticPathsNotCountedWhenDisabled(t *testing.T) {
	env := newTestEnv(t, func(c *config.Config) { c.ServeStatic = false })
	fixed := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return fixed })
	data := []byte("payload")
	env.publishMacAt(t, fixed, "6.6.0", "arm64", "MyToken-6.6.0-arm64.dmg", data)
	res := doReq(t, http.MethodGet, env.server.URL+"/files/mytoken/mac/stable/6.6.0/MyToken-6.6.0-arm64.dmg", nil, map[string]string{"X-Real-IP": "203.0.113.5"}, nil, true)
	if res.status != http.StatusNotFound {
		t.Fatalf("file status=%d, want 404", res.status)
	}
	res = doReq(t, http.MethodGet, env.server.URL+"/manifests/mytoken/mac/stable/latest.json", nil, map[string]string{"User-Agent": "MyToken/6.6.0"}, nil, true)
	if res.status != http.StatusNotFound {
		t.Fatalf("manifest status=%d, want 404", res.status)
	}
	resp := env.svc.ComputeAnalytics("mytoken", 7)
	if resp.Totals.Downloads != 0 || resp.Totals.Checks != 0 {
		t.Errorf("counts recorded with ServeStatic=false: downloads=%d checks=%d", resp.Totals.Downloads, resp.Totals.Checks)
	}
}

// TestCheckCountRateLimitAndDedupeSkipUserAgentParser verifies the PR-4
// residual UA work: rejected (per-IP/global rate-limited) and deduplicated
// update-check requests never invoke parseCheckUserAgentVersion, so they do
// no UA regex/whitelist work; only accepted checks parse the User-Agent.
func TestCheckCountRateLimitAndDedupeSkipUserAgentParser(t *testing.T) {
	env := adminEnv(t, nil)
	now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return now })
	env.publishMacAt(t, now, "6.6.0", "arm64", "MyToken-6.6.0-arm64.dmg", []byte("mac"))
	env.svc.setNow(func() time.Time { return now })
	latest := "/manifests/mytoken/mac/stable/latest.json"

	var parserCalls atomic.Int64
	testParseCheckUserAgentHook = func() { parserCalls.Add(1) }
	defer func() { testParseCheckUserAgentHook = nil }()

	get := func(ip, ua string) httpResult {
		t.Helper()
		env.svc.setNow(func() time.Time { return now })
		return doReq(t, http.MethodGet, env.server.URL+latest, nil,
			map[string]string{"X-Real-IP": ip, "User-Agent": ua}, nil, true)
	}

	// Per-IP limiter permits one request; the second (distinct UA) must be
	// rate-limited before parsing and still serve the manifest.
	env.handler.checkLimiter = newSlidingWindowLimiter(1, time.Minute)
	env.handler.checkGlobalLimiter = newFixedWindowLimiter(1000, time.Minute)
	if res := get("203.0.113.30", "MyToken/6.6.0"); res.status != http.StatusOK {
		t.Fatalf("first check status=%d body=%s", res.status, res.body)
	}
	if got := parserCalls.Load(); got != 1 {
		t.Fatalf("parser calls after accepted check = %d, want 1", got)
	}
	if res := get("203.0.113.30", "MyToken/6.5.8"); res.status != http.StatusOK || !strings.Contains(string(res.body), `"version": "6.6.0"`) {
		t.Fatalf("rate-limited check response status=%d body=%s", res.status, res.body)
	}
	if got := parserCalls.Load(); got != 1 {
		t.Fatalf("per-IP rate-limited check called UA parser: calls=%d, want 1", got)
	}

	// Same IP+path fingerprint within the 10-minute dedupe window is dropped
	// before parsing, even with a new limiter and a rotated UA.
	env.handler.checkLimiter = newSlidingWindowLimiter(10, time.Minute)
	env.handler.checkGlobalLimiter = newFixedWindowLimiter(1000, time.Minute)
	if res := get("203.0.113.30", "MyToken/9.9.9"); res.status != http.StatusOK {
		t.Fatalf("deduped check status=%d body=%s", res.status, res.body)
	}
	if got := parserCalls.Load(); got != 1 {
		t.Fatalf("deduped check called UA parser: calls=%d, want 1", got)
	}

	// Global counter ceiling reached: a fresh IP is dropped before parsing.
	env.handler.checkLimiter = newSlidingWindowLimiter(10, time.Minute)
	env.handler.checkGlobalLimiter = newFixedWindowLimiter(1, time.Minute)
	env.handler.checkGlobalLimiter.Allow(now)
	if res := get("203.0.113.31", "MyToken/6.5.8"); res.status != http.StatusOK {
		t.Fatalf("global-limited check status=%d body=%s", res.status, res.body)
	}
	if got := parserCalls.Load(); got != 1 {
		t.Fatalf("global rate-limited check called UA parser: calls=%d, want 1", got)
	}

	// Fresh global limit and fresh IP: the accepted check parses exactly once.
	env.handler.checkLimiter = newSlidingWindowLimiter(10, time.Minute)
	env.handler.checkGlobalLimiter = newFixedWindowLimiter(1000, time.Minute)
	if res := get("203.0.113.32", "MyToken/6.5.8"); res.status != http.StatusOK {
		t.Fatalf("accepted check status=%d body=%s", res.status, res.body)
	}
	if got := parserCalls.Load(); got != 2 {
		t.Fatalf("parser calls after accepted new IP = %d, want 2", got)
	}

	// HEAD/Range/non-latest manifest requests are not counted and do not parse.
	for _, req := range []struct {
		method  string
		path    string
		headers map[string]string
	}{
		{http.MethodHead, latest, map[string]string{"X-Real-IP": "203.0.113.33", "User-Agent": "MyToken/6.5.8"}},
		{http.MethodGet, latest, map[string]string{"X-Real-IP": "203.0.113.34", "User-Agent": "MyToken/6.5.8", "Range": "bytes=0-3"}},
		{http.MethodGet, "/manifests/mytoken/mac/stable/versions/6.6.0.json", map[string]string{"X-Real-IP": "203.0.113.35", "User-Agent": "MyToken/6.5.8"}},
	} {
		env.svc.setNow(func() time.Time { return now })
		res := doReq(t, req.method, env.server.URL+req.path, nil, req.headers, nil, true)
		if res.status != http.StatusOK && res.status != http.StatusPartialContent {
			t.Fatalf("%s %s status=%d", req.method, req.path, res.status)
		}
	}
	if got := parserCalls.Load(); got != 2 {
		t.Fatalf("non-counted static request called UA parser: calls=%d, want 2", got)
	}
}
