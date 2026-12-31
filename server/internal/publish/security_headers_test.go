package publish

import (
	"crypto/tls"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/dick86114/applish/server/internal/config"
)

type expectedSecurityPolicy struct {
	csp      string
	xfo      string
	referrer string
}

func expectedPolicyFor(class securityHeaderClass) expectedSecurityPolicy {
	switch class {
	case securityHeadersAdmin:
		return expectedSecurityPolicy{csp: adminCSP, xfo: "DENY", referrer: "no-referrer"}
	case securityHeadersLanding:
		return expectedSecurityPolicy{csp: landingCSP, xfo: "SAMEORIGIN", referrer: "strict-origin-when-cross-origin"}
	default:
		return expectedSecurityPolicy{csp: apiCSP, xfo: "DENY", referrer: "no-referrer"}
	}
}

func assertSecurityHeaders(t *testing.T, header http.Header, class securityHeaderClass, wantHSTS bool) {
	t.Helper()
	policy := expectedPolicyFor(class)
	for _, want := range []struct {
		name  string
		value string
	}{
		{"Content-Security-Policy", policy.csp},
		{"X-Frame-Options", policy.xfo},
		{"Referrer-Policy", policy.referrer},
		{"X-Content-Type-Options", "nosniff"},
		{"Permissions-Policy", permissionsPolicy},
	} {
		values := header.Values(want.name)
		if len(values) != 1 {
			t.Errorf("%s has %d values %q, want exactly 1 %q", want.name, len(values), values, want.value)
			continue
		}
		if values[0] != want.value {
			t.Errorf("%s = %q, want %q", want.name, values[0], want.value)
		}
	}

	hsts := header.Values("Strict-Transport-Security")
	if wantHSTS {
		if len(hsts) != 1 || hsts[0] != hstsHeaderValue {
			t.Errorf("Strict-Transport-Security = %q, want exactly [%q]", hsts, hstsHeaderValue)
		}
	} else if len(hsts) != 0 {
		t.Errorf("Strict-Transport-Security unexpectedly present on HTTP response: %q", hsts)
	}

	for name := range header {
		if strings.HasPrefix(strings.ToLower(name), "access-control-") {
			t.Errorf("unexpected CORS header %q = %q", name, header.Values(name))
		}
	}
}

func parseCSP(csp string) map[string]string {
	out := map[string]string{}
	for _, directive := range strings.Split(csp, ";") {
		fields := strings.Fields(strings.TrimSpace(directive))
		if len(fields) == 0 {
			continue
		}
		out[fields[0]] = strings.Join(fields[1:], " ")
	}
	return out
}

func TestSecurityHeaderPoliciesAreLockedDown(t *testing.T) {
	adminWant := map[string]string{
		"default-src":     "'none'",
		"script-src":      "'self'",
		"style-src":       "'self' 'unsafe-inline'",
		"img-src":         "'self' data: blob:",
		"connect-src":     "'self'",
		"font-src":        "'self'",
		"manifest-src":    "'self'",
		"base-uri":        "'self'",
		"form-action":     "'self'",
		"frame-ancestors": "'none'",
		"object-src":      "'none'",
	}
	landingWant := map[string]string{
		"default-src":     "'none'",
		"style-src":       "'unsafe-inline'",
		"img-src":         "'self' data:",
		"script-src":      "'none'",
		"base-uri":        "'none'",
		"form-action":     "'none'",
		"frame-ancestors": "'self'",
		"object-src":      "'none'",
	}
	apiWant := map[string]string{
		"default-src":     "'none'",
		"frame-ancestors": "'none'",
	}

	for _, tc := range []struct {
		name string
		csp  string
		want map[string]string
	}{
		{"admin", adminCSP, adminWant},
		{"landing", landingCSP, landingWant},
		{"api/files/manifests", apiCSP, apiWant},
	} {
		got := parseCSP(tc.csp)
		if !maps.Equal(got, tc.want) {
			t.Errorf("%s CSP directives = %#v, want %#v", tc.name, got, tc.want)
		}
	}

	// No dangerous script relaxations anywhere.
	for name, csp := range map[string]string{"admin": adminCSP, "landing": landingCSP, "api": apiCSP} {
		for _, forbidden := range []string{
			"unsafe-eval",
			"script-src 'unsafe-inline'",
			"script-src *",
			"script-src data:",
			"script-src 'unsafe-eval'",
			"default-src *",
		} {
			if strings.Contains(csp, forbidden) {
				t.Errorf("%s CSP contains forbidden relaxation %q: %s", name, forbidden, csp)
			}
		}
	}
	// The admin console must keep script-src 'self' and inline styles for
	// React style props; the landing page must keep inline styles and data:
	// images for its self-contained QR/favicon.
	if !strings.Contains(adminCSP, "script-src 'self'") {
		t.Errorf("admin CSP lost script-src 'self': %s", adminCSP)
	}
	if !strings.Contains(landingCSP, "style-src 'unsafe-inline'") || !strings.Contains(landingCSP, "img-src 'self' data:") {
		t.Errorf("landing CSP lost inline styles or data: images: %s", landingCSP)
	}

	for _, feature := range []string{
		"camera=()",
		"microphone=()",
		"geolocation=()",
		"payment=()",
		"usb=()",
		"interest-cohort=()",
	} {
		if !strings.Contains(permissionsPolicy, feature) {
			t.Errorf("Permissions-Policy missing %q: %s", feature, permissionsPolicy)
		}
	}
	// Copy-token buttons in the admin console rely on the async clipboard API.
	if strings.Contains(permissionsPolicy, "clipboard") {
		t.Errorf("Permissions-Policy must not disable clipboard access: %s", permissionsPolicy)
	}

	if hstsHeaderValue != "max-age=31536000" {
		t.Errorf("hstsHeaderValue = %q, want max-age=31536000", hstsHeaderValue)
	}
	for _, forbidden := range []string{"includeSubDomains", "preload"} {
		if strings.Contains(hstsHeaderValue, forbidden) {
			t.Errorf("HSTS value must not contain %q: %s", forbidden, hstsHeaderValue)
		}
	}
}

type securityHeaderCase struct {
	name       string
	method     string
	path       string
	body       string
	headers    map[string]string
	wantStatus int
	class      securityHeaderClass
}

const testThemeInitJS = "(function () {\n  try {\n    var mode = window.localStorage.getItem('dist-admin-theme');\n    if (mode === 'light' || mode === 'dark') {\n      document.documentElement.setAttribute('data-theme', mode);\n    }\n  } catch (e) {\n    /* localStorage may be unavailable (private mode); default to system */\n  }\n})();\n"

func newSecurityTestEnv(t *testing.T) *testEnv {
	t.Helper()
	dir, _, _ := writeAdminDist(t)
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(`{"start_url":"/admin/"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "theme-init.js"), []byte(testThemeInitJS), 0o644); err != nil {
		t.Fatal(err)
	}
	env := adminEnv(t, func(c *config.Config) {
		c.AdminStaticDir = dir
		c.ServeStatic = true
	})
	env.publishMacAt(t, time.Date(2026, 6, 10, 1, 0, 0, 0, time.UTC),
		"6.6.0", "arm64", "MyToken-6.6.0-arm64.dmg", []byte("installer payload for security header tests"))

	iconPath := filepath.Join(env.cfg.DataDir, "public", "p", "mytoken", "assets", "icon-0123456789ab.png")
	if err := os.MkdirAll(filepath.Dir(iconPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(iconPath, []byte("icon bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	return env
}

func TestSecurityHeadersByPathClass(t *testing.T) {
	env := newSecurityTestEnv(t)
	const filename = "MyToken-6.6.0-arm64.dmg"

	cases := []securityHeaderCase{
		// Admin static console and its redirects/errors.
		{name: "admin redirect", method: http.MethodGet, path: "/admin", wantStatus: http.StatusFound, class: securityHeadersAdmin},
		{name: "admin index", method: http.MethodGet, path: "/admin/", wantStatus: http.StatusOK, class: securityHeadersAdmin},
		{name: "admin js asset", method: http.MethodGet, path: "/admin/assets/index-abc123.js", wantStatus: http.StatusOK, class: securityHeadersAdmin},
		{name: "admin css asset", method: http.MethodGet, path: "/admin/assets/index-def456.css", wantStatus: http.StatusOK, class: securityHeadersAdmin},
		{name: "admin manifest", method: http.MethodGet, path: "/admin/manifest.json", wantStatus: http.StatusOK, class: securityHeadersAdmin},
		{name: "admin spa fallback", method: http.MethodGet, path: "/admin/settings", wantStatus: http.StatusOK, class: securityHeadersAdmin},
		{name: "admin theme script", method: http.MethodGet, path: "/admin/theme-init.js", wantStatus: http.StatusOK, class: securityHeadersAdmin},
		{name: "admin missing asset", method: http.MethodGet, path: "/admin/assets/missing.js", wantStatus: http.StatusNotFound, class: securityHeadersAdmin},
		{name: "admin method not allowed", method: http.MethodPost, path: "/admin/", body: "x", wantStatus: http.StatusMethodNotAllowed, class: securityHeadersAdmin},
		{name: "admin-like prefix is not admin class", method: http.MethodGet, path: "/adminfoo", wantStatus: http.StatusNotFound, class: securityHeadersAPI},

		// Landing pages and uploaded icons.
		{name: "landing redirect", method: http.MethodGet, path: "/p/mytoken", wantStatus: http.StatusMovedPermanently, class: securityHeadersLanding},
		{name: "landing html", method: http.MethodGet, path: "/p/mytoken/", wantStatus: http.StatusOK, class: securityHeadersLanding},
		{name: "landing icon", method: http.MethodGet, path: "/p/mytoken/assets/icon-0123456789ab.png", wantStatus: http.StatusOK, class: securityHeadersLanding},
		{name: "landing missing", method: http.MethodGet, path: "/p/missing/", wantStatus: http.StatusNotFound, class: securityHeadersLanding},

		// APIs, manifests and installer files.
		{name: "health get", method: http.MethodGet, path: "/api/v1/health", wantStatus: http.StatusOK, class: securityHeadersAPI},
		{name: "health head", method: http.MethodHead, path: "/api/v1/health", wantStatus: http.StatusOK, class: securityHeadersAPI},
		{name: "health method", method: http.MethodPost, path: "/api/v1/health", wantStatus: http.StatusMethodNotAllowed, class: securityHeadersAPI},
		{name: "telemetry method", method: http.MethodGet, path: "/api/v1/telemetry", wantStatus: http.StatusMethodNotAllowed, class: securityHeadersAPI},
		{name: "manifest latest", method: http.MethodGet, path: "/manifests/mytoken/mac/stable/latest.json", wantStatus: http.StatusOK, class: securityHeadersAPI},
		{name: "file get", method: http.MethodGet, path: "/files/mytoken/mac/stable/6.6.0/" + filename, wantStatus: http.StatusOK, class: securityHeadersAPI},
		{name: "file head", method: http.MethodHead, path: "/files/mytoken/mac/stable/6.6.0/" + filename, wantStatus: http.StatusOK, class: securityHeadersAPI},
		{name: "file range", method: http.MethodGet, path: "/files/mytoken/mac/stable/6.6.0/" + filename, headers: map[string]string{"Range": "bytes=0-3"}, wantStatus: http.StatusPartialContent, class: securityHeadersAPI},
		{name: "unknown api", method: http.MethodGet, path: "/api/unknown", wantStatus: http.StatusNotFound, class: securityHeadersAPI},
		{name: "unknown path", method: http.MethodGet, path: "/unknown", wantStatus: http.StatusNotFound, class: securityHeadersAPI},
		{name: "root", method: http.MethodGet, path: "/", wantStatus: http.StatusNotFound, class: securityHeadersAPI},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var body *strings.Reader
			if tc.body != "" {
				body = strings.NewReader(tc.body)
			}
			var res httpResult
			if body != nil {
				res = doReq(t, tc.method, env.server.URL+tc.path, body, tc.headers, nil, false)
			} else {
				res = doReq(t, tc.method, env.server.URL+tc.path, nil, tc.headers, nil, false)
			}
			if res.status != tc.wantStatus {
				t.Fatalf("%s %s status = %d, want %d; body=%s", tc.method, tc.path, res.status, tc.wantStatus, res.body)
			}
			assertSecurityHeaders(t, res.header, tc.class, false)
		})
	}
}

func TestAdminThemeInitScriptServedUnderCSP(t *testing.T) {
	env := newSecurityTestEnv(t)
	res := env.apiReq(t, http.MethodGet, "/admin/theme-init.js", nil, "", nil, nil)
	if res.status != http.StatusOK {
		t.Fatalf("GET /admin/theme-init.js status = %d, want 200; body=%s", res.status, res.body)
	}
	if string(res.body) != testThemeInitJS {
		t.Errorf("theme-init.js body differs from fixture:\n%s", res.body)
	}
	if ct := res.header.Get("Content-Type"); ct != "text/javascript; charset=utf-8" {
		t.Errorf("theme-init.js Content-Type = %q, want text/javascript; charset=utf-8", ct)
	}
	if cc := res.header.Get("Cache-Control"); cc != "no-cache" {
		t.Errorf("theme-init.js Cache-Control = %q, want no-cache", cc)
	}
	if csp := res.header.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") {
		t.Errorf("theme-init.js CSP lacks script-src 'self': %q", csp)
	}
	if !strings.Contains(string(res.body), "dist-admin-theme") {
		t.Errorf("theme-init.js no longer reads the stored theme key")
	}
	assertSecurityHeaders(t, res.header, securityHeadersAdmin, false)
}

func TestSecurityHeadersNeverAddCORSWithOrigin(t *testing.T) {
	env := newSecurityTestEnv(t)
	const filename = "MyToken-6.6.0-arm64.dmg"
	cases := []struct {
		method string
		path   string
		class  securityHeaderClass
	}{
		{http.MethodGet, "/admin/", securityHeadersAdmin},
		{http.MethodGet, "/p/mytoken/", securityHeadersLanding},
		{http.MethodGet, "/api/v1/health", securityHeadersAPI},
		{http.MethodOptions, "/api/v1/health", securityHeadersAPI},
		{http.MethodGet, "/files/mytoken/mac/stable/6.6.0/" + filename, securityHeadersAPI},
		{http.MethodGet, "/manifests/mytoken/mac/stable/latest.json", securityHeadersAPI},
	}
	for _, origin := range []string{"https://evil.example", "null"} {
		for _, tc := range cases {
			headers := map[string]string{
				"Origin":                        origin,
				"Access-Control-Request-Method": tc.method,
			}
			res := env.apiReq(t, tc.method, tc.path, nil, "", nil, headers)
			assertSecurityHeaders(t, res.header, tc.class, false)
			for name, values := range res.header {
				if strings.HasPrefix(strings.ToLower(name), "access-control-") {
					t.Errorf("%s %s with Origin %q returned %s = %q", tc.method, tc.path, origin, name, values)
				}
			}
		}
	}
}

func TestTelemetryNoContentCarriesSecurityHeaders(t *testing.T) {
	env := newSecurityTestEnv(t)
	res := env.postTelemetry(t, telemetryMapWith(nil), map[string]string{"X-Real-IP": "198.51.100.60"})
	if res.status != http.StatusNoContent {
		t.Fatalf("POST /api/v1/telemetry status = %d, want 204; body=%s", res.status, res.body)
	}
	if len(res.body) != 0 {
		t.Errorf("204 response has body %q", res.body)
	}
	if cc := res.header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("204 Cache-Control = %q, want no-store", cc)
	}
	assertSecurityHeaders(t, res.header, securityHeadersAPI, false)
}

func TestSecurityHeadersOnErrorResponses(t *testing.T) {
	env := newSecurityTestEnv(t)

	t.Run("400 malformed telemetry", func(t *testing.T) {
		res := env.apiReq(t, http.MethodPost, "/api/v1/telemetry", strings.NewReader("{"), "application/json", nil, nil)
		if res.status != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400; body=%s", res.status, res.body)
		}
		assertSecurityHeaders(t, res.header, securityHeadersAPI, false)
	})

	t.Run("401 publish unauthorized", func(t *testing.T) {
		res := env.apiReq(t, http.MethodPost, "/api/v1/publish", nil, "", nil, nil)
		if res.status != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401; body=%s", res.status, res.body)
		}
		assertSecurityHeaders(t, res.header, securityHeadersAPI, false)
	})

	t.Run("401 admin api unauthorized", func(t *testing.T) {
		res := env.apiReq(t, http.MethodGet, "/api/v1/admin/products", nil, "", nil, nil)
		if res.status != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401; body=%s", res.status, res.body)
		}
		assertSecurityHeaders(t, res.header, securityHeadersAPI, false)
	})

	t.Run("401 admin login invalid token", func(t *testing.T) {
		res, _ := env.loginAdmin(t, "definitely-wrong", map[string]string{"X-Real-IP": "198.51.100.40"})
		if res.status != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401; body=%s", res.status, res.body)
		}
		assertSecurityHeaders(t, res.header, securityHeadersAPI, false)
	})

	t.Run("404 api unknown json", func(t *testing.T) {
		res := env.apiReq(t, http.MethodGet, "/api/v1/does-not-exist", nil, "", nil, nil)
		if res.status != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", res.status)
		}
		assertSecurityHeaders(t, res.header, securityHeadersAPI, false)
	})

	t.Run("404 admin asset", func(t *testing.T) {
		res := env.apiReq(t, http.MethodGet, "/admin/assets/missing.js", nil, "", nil, nil)
		if res.status != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", res.status)
		}
		assertSecurityHeaders(t, res.header, securityHeadersAdmin, false)
	})

	t.Run("405 admin method", func(t *testing.T) {
		res := env.apiReq(t, http.MethodPost, "/admin/", strings.NewReader("x"), "text/plain", nil, nil)
		if res.status != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", res.status)
		}
		assertSecurityHeaders(t, res.header, securityHeadersAdmin, false)
	})

	t.Run("413 telemetry oversized", func(t *testing.T) {
		oversized := telemetryMapWith(map[string]any{"junk": strings.Repeat("x", 5000)})
		res := env.postTelemetry(t, oversized, map[string]string{"X-Real-IP": "198.51.100.41"})
		if res.status != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413; body=%s", res.status, res.body)
		}
		assertSecurityHeaders(t, res.header, securityHeadersAPI, false)
	})

	t.Run("429 admin login rate limited", func(t *testing.T) {
		limitEnv := newSecurityTestEnv(t)
		headers := map[string]string{"X-Real-IP": "203.0.113.55"}
		var res httpResult
		for i := 0; i < 20; i++ {
			res, _ = limitEnv.loginAdmin(t, "wrong", headers)
			if res.status == http.StatusTooManyRequests {
				break
			}
		}
		if res.status != http.StatusTooManyRequests {
			t.Fatalf("expected 429 after repeated failures, last status = %d body=%s", res.status, res.body)
		}
		assertSecurityHeaders(t, res.header, securityHeadersAPI, false)
	})

	t.Run("503 admin hint pages", func(t *testing.T) {
		missingDir := filepath.Join(t.TempDir(), "no-admin-dist")
		installEnv := adminEnv(t, func(c *config.Config) {
			c.AdminStaticDir = missingDir
			c.ServeStatic = false
		})
		for _, path := range []string{"/admin", "/admin/", "/admin/assets/index-abc123.js", "/admin/settings"} {
			res := installEnv.apiReq(t, http.MethodGet, path, nil, "", nil, nil)
			if res.status != http.StatusServiceUnavailable {
				t.Fatalf("GET %s status = %d, want 503", path, res.status)
			}
			assertSecurityHeaders(t, res.header, securityHeadersAdmin, false)
		}
		disabledEnv := newTestEnv(t, func(c *config.Config) { c.ServeStatic = false })
		res := disabledEnv.apiReq(t, http.MethodGet, "/admin/", nil, "", nil, nil)
		if res.status != http.StatusServiceUnavailable {
			t.Fatalf("unconfigured GET /admin/ status = %d, want 503", res.status)
		}
		assertSecurityHeaders(t, res.header, securityHeadersAdmin, false)
	})
}

func TestSecurityHeadersHSTSOnlyOnHTTPS(t *testing.T) {
	env := newSecurityTestEnv(t)
	paths := []struct {
		path  string
		class securityHeaderClass
	}{
		{"/admin/", securityHeadersAdmin},
		{"/p/mytoken/", securityHeadersLanding},
		{"/api/v1/health", securityHeadersAPI},
		{"/manifests/mytoken/mac/stable/latest.json", securityHeadersAPI},
	}

	for _, p := range paths {
		t.Run(p.path, func(t *testing.T) {
			// The test config has an https DIST_BASE_URL, yet a plain HTTP
			// request must still not receive HSTS.
			res := env.apiReq(t, http.MethodGet, p.path, nil, "", nil, nil)
			assertSecurityHeaders(t, res.header, p.class, false)

			res = env.apiReq(t, http.MethodGet, p.path, nil, "", nil, map[string]string{"X-Forwarded-Proto": "http"})
			assertSecurityHeaders(t, res.header, p.class, false)

			res = env.apiReq(t, http.MethodGet, p.path, nil, "", nil, map[string]string{"X-Forwarded-Proto": "https"})
			assertSecurityHeaders(t, res.header, p.class, true)

			res = env.apiReq(t, http.MethodGet, p.path, nil, "", nil, map[string]string{"X-Forwarded-Proto": " HTTPS "})
			assertSecurityHeaders(t, res.header, p.class, true)
		})
	}

	t.Run("direct TLS connection", func(t *testing.T) {
		for _, p := range paths {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, p.path, nil)
			req.TLS = &tls.ConnectionState{}
			env.handler.ServeHTTP(rec, req)
			res := rec.Result()
			assertSecurityHeaders(t, res.Header, p.class, true)
			// TLS wins even if a client sends X-Forwarded-Proto: http.
			rec = httptest.NewRecorder()
			req = httptest.NewRequest(http.MethodGet, p.path, nil)
			req.TLS = &tls.ConnectionState{}
			req.Header.Set("X-Forwarded-Proto", "http")
			env.handler.ServeHTTP(rec, req)
			res = rec.Result()
			assertSecurityHeaders(t, res.Header, p.class, true)
		}
	})
}

// TestSecurityHeadersApplyToAllStatuses verifies the middleware sets headers
// before the handler writes any status code (including 5xx responses that are
// hard to trigger through the public routes).
func TestSecurityHeadersApplyToAllStatuses(t *testing.T) {
	paths := []struct {
		path  string
		class securityHeaderClass
	}{
		{"/admin/", securityHeadersAdmin},
		{"/p/mytoken/", securityHeadersLanding},
		{"/api/v1/health", securityHeadersAPI},
		{"/files/mytoken/mac/stable/6.6.0/MyToken-6.6.0-arm64.dmg", securityHeadersAPI},
	}
	for _, status := range []int{
		http.StatusOK,
		http.StatusMovedPermanently,
		http.StatusFound,
		http.StatusBadRequest,
		http.StatusUnauthorized,
		http.StatusForbidden,
		http.StatusNotFound,
		http.StatusMethodNotAllowed,
		http.StatusRequestEntityTooLarge,
		http.StatusTooManyRequests,
		http.StatusInternalServerError,
		http.StatusServiceUnavailable,
	} {
		for _, p := range paths {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, p.path, nil)
			applySecurityHeaders(rec, req, newTrustedProxySet(nil))
			rec.WriteHeader(status)
			assertSecurityHeaders(t, rec.Result().Header, p.class, false)
		}
	}
}

// stripNginxComments removes whole-line and trailing comments (outside quoted
// strings) so template assertions only inspect active directives.
func stripNginxComments(conf string) string {
	var out strings.Builder
	for _, line := range strings.Split(conf, "\n") {
		var b strings.Builder
		inQuote := false
		for i := 0; i < len(line); i++ {
			c := line[i]
			if c == '"' && (i == 0 || line[i-1] != '\\') {
				inQuote = !inQuote
			}
			if c == '#' && !inQuote {
				break
			}
			b.WriteByte(c)
		}
		out.WriteString(b.String())
		out.WriteByte('\n')
	}
	return out.String()
}

type nginxLocationBlock struct {
	header string
	body   string
}

func parseNginxLocationBlocks(conf string) []nginxLocationBlock {
	var blocks []nginxLocationBlock
	depth := 0
	inLoc := false
	locDepth := 0
	var header, body strings.Builder
	for _, line := range strings.Split(conf, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if !inLoc && strings.HasPrefix(trimmed, "location ") && strings.HasSuffix(trimmed, "{") {
			inLoc = true
			locDepth = depth
			header.Reset()
			body.Reset()
			header.WriteString(trimmed)
		} else if inLoc {
			if trimmed == "}" && depth == locDepth+1 {
				blocks = append(blocks, nginxLocationBlock{header: header.String(), body: body.String()})
				inLoc = false
			} else {
				body.WriteString(line)
				body.WriteByte('\n')
			}
		}
		if strings.HasSuffix(trimmed, "{") {
			depth++
		} else if strings.HasPrefix(trimmed, "}") {
			depth--
		}
	}
	return blocks
}

func TestOpenRestyTemplateMatchesSecurityHeaders(t *testing.T) {
	const templatePath = "../../../deploy/openresty/app-dist.conf"
	data, err := os.ReadFile(templatePath)
	if err != nil {
		if os.IsNotExist(err) {
			t.Skip("OpenResty template not present in this checkout")
		}
		t.Fatal(err)
	}
	conf := stripNginxComments(string(data))
	rawTemplate := string(data)
	for _, want := range []string{
		"whole-host Go mode MUST",
		"remove or omit the static alias locations",
		"location / does NOT",
	} {
		if !strings.Contains(rawTemplate, want) {
			t.Errorf("OpenResty template comments missing whole-host Go alias-removal guidance %q", want)
		}
	}

	for _, forbidden := range []string{
		"includeSubDomains",
		"preload",
		"Access-Control-",
		"unsafe-eval",
		"script-src 'unsafe-inline'",
		"script-src *",
		"script-src data:",
	} {
		if strings.Contains(conf, forbidden) {
			t.Errorf("OpenResty template contains forbidden directive/text %q", forbidden)
		}
	}

	allowedCSP := map[string]bool{adminCSP: true, landingCSP: true, apiCSP: true}
	for _, line := range strings.Split(conf, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "add_header Content-Security-Policy ") {
			start := strings.IndexByte(trimmed, '"')
			end := strings.IndexByte(trimmed[start+1:], '"')
			if start < 0 || end < 0 {
				t.Errorf("malformed CSP add_header: %s", trimmed)
				continue
			}
			csp := trimmed[start+1 : start+1+end]
			if !allowedCSP[csp] {
				t.Errorf("OpenResty CSP differs from Go policy: %s", csp)
			}
		}
	}

	blocks := parseNginxLocationBlocks(conf)
	if len(blocks) != 13 {
		t.Fatalf("parsed %d location blocks from OpenResty template, want 13", len(blocks))
	}
	for _, want := range []string{
		"location = /admin {",
		"location /admin/ {",
		"location = /api/v1/admin/login {",
		"location = /api/v1/telemetry {",
		"limit_req_zone $binary_remote_addr zone=admin_login:10m rate=10r/m;",
		"limit_req_zone $binary_remote_addr zone=appdist_telemetry:10m rate=2r/s;",
		"limit_req_zone $binary_remote_addr zone=appdist_static_read:10m rate=20r/s;",
		"limit_conn_zone $binary_remote_addr zone=appdist_public_conn:10m;",
		"limit_conn appdist_public_conn 50;",
		"limit_req zone=admin_login burst=5 nodelay;",
		"limit_req zone=appdist_telemetry burst=20 nodelay;",
		"limit_req zone=appdist_static_read burst=60 nodelay;",
		"limit_req zone=appdist_static_read burst=120 nodelay;",
		"limit_req_status 429;",
		"client_body_timeout 10s;",
		"client_body_timeout 300s;",
		"proxy_read_timeout 180s;",
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("OpenResty template missing %q", want)
		}
	}
	byHeader := map[string]nginxLocationBlock{}
	for _, b := range blocks {
		byHeader[b.header] = b
	}
	for header, directives := range map[string][]string{
		"location = /api/v1/telemetry {": {
			"limit_req zone=appdist_telemetry burst=20 nodelay;",
			"limit_req_status 429;",
			"client_max_body_size 8k;",
			"client_body_timeout 10s;",
			"proxy_request_buffering on;",
			"proxy_read_timeout 30s;",
		},
		"location /manifests/ {": {
			"limit_req zone=appdist_static_read burst=60 nodelay;",
			"limit_req_status 429;",
		},
		"location /files/ {": {
			"limit_req zone=appdist_static_read burst=60 nodelay;",
			"limit_req_status 429;",
			"add_header Cache-Control $appdist_static_immutable_cache_control always;",
		},
		"location /p/ {": {
			"limit_req zone=appdist_static_read burst=60 nodelay;",
			"limit_req_status 429;",
		},
		"location = /api/v1/admin/login {": {
			"limit_req zone=admin_login burst=5 nodelay;",
			"proxy_request_buffering on;",
			"client_body_timeout 10s;",
			"proxy_read_timeout 30s;",
		},
	} {
		block, ok := byHeader[header]
		if !ok {
			t.Errorf("OpenResty template missing location block %q", header)
			continue
		}
		for _, want := range directives {
			if !strings.Contains(block.body, want) {
				t.Errorf("%s: missing %q", header, want)
			}
		}
	}
	// Static immutable Cache-Control must be status-gated: only 200/206/304
	// get the year-long immutable value; nginx-generated errors (e.g. 429/503)
	// get no-store via the map default, never an unconditional immutable header.
	const cacheMapHeader = "map $status $appdist_static_immutable_cache_control {"
	if !strings.Contains(conf, cacheMapHeader) {
		t.Errorf("OpenResty template missing status map %q", cacheMapHeader)
	}
	if strings.Index(conf, cacheMapHeader) < 0 || strings.Index(conf, "server {") < 0 ||
		strings.Index(conf, cacheMapHeader) > strings.Index(conf, "server {") {
		t.Errorf("status cache map must be declared in the http {} context before server {}")
	}
	for _, want := range []string{
		`200 "public, max-age=31536000, immutable";`,
		`206 "public, max-age=31536000, immutable";`,
		`304 "public, max-age=31536000, immutable";`,
		`default "no-store";`,
		`add_header Cache-Control $appdist_static_immutable_cache_control always;`,
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("OpenResty template static cache map missing %q", want)
		}
	}
	if strings.Contains(conf, `add_header Cache-Control "public, max-age=31536000, immutable" always;`) {
		t.Error("OpenResty template must not send immutable Cache-Control unconditionally on error responses")
	}
	for _, block := range blocks {
		if block.header == "location /files/ {" || strings.HasPrefix(block.header, "location ~ ^/p/") {
			if !strings.Contains(block.body, "add_header Cache-Control $appdist_static_immutable_cache_control always;") {
				t.Errorf("%s: must use status-gated Cache-Control map", block.header)
			}
			if strings.Contains(block.body, `add_header Cache-Control "public, max-age=31536000, immutable"`) {
				t.Errorf("%s: must not hardcode unconditional immutable Cache-Control", block.header)
			}
		}
		if strings.HasPrefix(block.header, "location ~ ^/p/") {
			if !strings.Contains(block.body, "limit_req zone=appdist_static_read burst=120 nodelay;") ||
				!strings.Contains(block.body, "limit_req_status 429;") {
				t.Errorf("%s: icon regex must keep its per-block burst 120 + limit_req_status 429", block.header)
			}
		}
		isStaticAlias := block.header == "location /manifests/ {" ||
			block.header == "location /files/ {" ||
			block.header == "location /p/ {" ||
			strings.HasPrefix(block.header, "location ~ ^/p/")
		if isStaticAlias {
			fromMatches := regexp.MustCompile(`disable_symlinks\s+on\s+from=([^;]+);`).FindAllStringSubmatch(block.body, -1)
			if len(fromMatches) != 1 {
				t.Errorf("%s: static alias must have exactly one disable_symlinks on from=...; directive, got %d", block.header, len(fromMatches))
			} else if root := strings.TrimSpace(fromMatches[0][1]); root != "/srv/app-dist" {
				t.Errorf("%s: disable_symlinks from=%q, want /srv/app-dist matching the alias root", block.header, root)
			}
			aliasMatches := regexp.MustCompile(`(?m)^\s*alias\s+([^;]+);`).FindAllStringSubmatch(block.body, -1)
			if len(aliasMatches) != 1 {
				t.Errorf("%s: static alias must have exactly one alias directive, got %d", block.header, len(aliasMatches))
			} else if alias := strings.TrimSpace(aliasMatches[0][1]); alias != "/srv/app-dist/manifests/" &&
				alias != "/srv/app-dist/files/" &&
				alias != "/srv/app-dist/public/p/" &&
				!strings.HasPrefix(alias, "/srv/app-dist/public/p/$p_prod/assets/") {
				t.Errorf("%s: alias %q is outside the /srv/app-dist disable_symlinks root", block.header, alias)
			}
		} else if strings.Contains(block.body, "disable_symlinks") {
			t.Errorf("%s: disable_symlinks belongs only in the static alias locations", block.header)
		}
	}
	if got := strings.Count(conf, "disable_symlinks on from=/srv/app-dist;"); got != 4 {
		t.Errorf("OpenResty template must contain exactly 4 static-alias disable_symlinks directives, got %d", got)
	}
	if strings.Contains(conf, "location /admin {") {
		t.Error("OpenResty template must not use bare prefix location /admin (would match /adminfoo)")
	}
	hideHeaders := []string{
		"Content-Security-Policy",
		"X-Frame-Options",
		"Referrer-Policy",
		"Permissions-Policy",
		"Strict-Transport-Security",
		"X-Content-Type-Options",
	}
	for _, block := range blocks {
		class := securityHeadersAPI
		switch {
		case block.header == "location = /admin {" || block.header == "location /admin/ {":
			class = securityHeadersAdmin
		case strings.HasPrefix(block.header, "location /p/ ") || strings.HasPrefix(block.header, "location ~ ^/p/"):
			class = securityHeadersLanding
		}
		policy := expectedPolicyFor(class)
		for _, want := range []struct{ header, value string }{
			{"Content-Security-Policy", policy.csp},
			{"X-Frame-Options", policy.xfo},
			{"Referrer-Policy", policy.referrer},
			{"Permissions-Policy", permissionsPolicy},
			{"X-Content-Type-Options", "nosniff"},
			{"Strict-Transport-Security", hstsHeaderValue},
		} {
			needle := `add_header ` + want.header + ` "` + want.value + `" always;`
			if !strings.Contains(block.body, needle) {
				t.Errorf("%s: missing %s", block.header, needle)
			}
		}
		isProxy := strings.Contains(block.body, "proxy_pass")
		for _, header := range hideHeaders {
			hide := "proxy_hide_header " + header + ";"
			if isProxy && !strings.Contains(block.body, hide) {
				t.Errorf("%s: proxy location must hide upstream %s to avoid duplicate headers", block.header, header)
			}
			if !isProxy && strings.Contains(block.body, hide) {
				t.Errorf("%s: static location should not use %s", block.header, hide)
			}
		}
	}
}

func TestDeployDocsAndEnvMatchAnalyticsHardening(t *testing.T) {
	envExample, err := os.ReadFile("../../../deploy/dist-publisher.env.example")
	if err != nil {
		t.Fatal(err)
	}
	deployReadme, err := os.ReadFile("../../../deploy/README.md")
	if err != nil {
		t.Fatal(err)
	}
	protocolDoc, err := os.ReadFile("../../../docs/protocol.md")
	if err != nil {
		t.Fatal(err)
	}
	runbookDoc, err := os.ReadFile("../../../docs/runbook.md")
	if err != nil {
		t.Fatal(err)
	}
	rootReadme, err := os.ReadFile("../../../README.md")
	if err != nil {
		t.Fatal(err)
	}

	envText := string(envExample)
	for _, want := range []string{
		"DIST_ANALYTICS_SYNC_WRITES=false",
		"DIST_ANALYTICS_COUNTS_ENABLED=true",
		"DIST_ANALYTICS_FLUSH_INTERVAL=10s",
		"DIST_ANALYTICS_FLUSH_BATCH=256",
		"DIST_ANALYTICS_DEBOUNCE=30s",
		"DIST_ANALYTICS_MAX_INSTALLS=20000",
		"DIST_ANALYTICS_MAX_ACTIVE=20000",
		"DIST_ANALYTICS_MAX_UPDATES=2000",
		"DIST_ANALYTICS_MAX_CHECK_KEYS=256",
		"DIST_ANALYTICS_MAX_DOWNLOAD_KEYS=512",
		"DIST_ANALYTICS_MAX_FILE_BYTES=16777216",
		"Accepted range 1s-5m",
		"Range 1-100000",
		"range 5s-10m",
		"range 1024-1073741824",
		"daily Active map is LRU while running",
		"fold into platform/unknown when present",
		"remove/omit the template's",
		"/files/+icon no-store",
		"cache/security headers follow the matched location",
		"DIST_SMALL_BODY_READ_TIMEOUT=15s",
		"disable_symlinks",
		"oversized.<YYYYMMDDTHHMMSSZ>",
	} {
		if !strings.Contains(envText, want) {
			t.Errorf("deploy/dist-publisher.env.example missing %q", want)
		}
	}

	envNames := []string{
		"DIST_ANALYTICS_SYNC_WRITES",
		"DIST_ANALYTICS_COUNTS_ENABLED",
		"DIST_ANALYTICS_FLUSH_INTERVAL",
		"DIST_ANALYTICS_FLUSH_BATCH",
		"DIST_ANALYTICS_DEBOUNCE",
		"DIST_ANALYTICS_MAX_INSTALLS",
		"DIST_ANALYTICS_MAX_ACTIVE",
		"DIST_ANALYTICS_MAX_UPDATES",
		"DIST_ANALYTICS_MAX_CHECK_KEYS",
		"DIST_ANALYTICS_MAX_DOWNLOAD_KEYS",
		"DIST_ANALYTICS_MAX_FILE_BYTES",
	}
	protocolText := string(protocolDoc)
	for _, name := range envNames {
		if !strings.Contains(protocolText, name) {
			t.Errorf("docs/protocol.md missing %s", name)
		}
	}
	for _, want := range []string{
		"120 requests/minute",
		"6000",
		"unknown",
		"bounded observed whitelist",
		"first-come-first-served",
		"one flush window",
		"schemaVersion: 1",
		"moved aside to",
		"DIST_SERVE_STATIC=true",
		"HTML 429",
		"ignored completely",
		"User-Agent strings longer than 512 bytes",
		"Go API errors return JSON",
		"nginx-generated edge errors",
		"requires the day's `Active[installKey]` entry",
		"Active map is LRU",
		"416/404/405/500 and JSON errors use",
		"DIST_SMALL_BODY_READ_TIMEOUT",
		"fixed generic JSON `500 internal_error`",
		"cleared **only",
		"unique `<file>.oversized.<YYYYMMDDTHHMMSSZ>`",
	} {
		if !strings.Contains(protocolText, want) {
			t.Errorf("docs/protocol.md missing hardening statement %q", want)
		}
	}

	runbookText := string(runbookDoc)
	for _, name := range []string{
		"DIST_ANALYTICS_SYNC_WRITES",
		"DIST_ANALYTICS_COUNTS_ENABLED",
		"DIST_ANALYTICS_FLUSH_INTERVAL",
		"DIST_ANALYTICS_DEBOUNCE",
		"appdist_telemetry",
		"appdist_static_read",
		"appdist_public_conn",
		"DIST_SERVE_STATIC=true",
		"ignored completely",
		"first-come-first-served",
		"429 HTML",
		"503 HTML",
		"Active entry for that install to still exist",
		"LRU while running",
		"bounded",
		"DIST_SMALL_BODY_READ_TIMEOUT",
		"disable_symlinks",
	} {
		if !strings.Contains(runbookText, name) {
			t.Errorf("docs/runbook.md missing %s", name)
		}
	}

	deployText := string(deployReadme)
	for _, want := range []string{
		"zone=appdist_telemetry",
		"zone=appdist_static_read",
		"zone=appdist_public_conn",
		"limit_conn appdist_public_conn 50;",
		"location = /api/v1/telemetry",
		"PR-2 public write-surface hardening",
		"Online OpenResty differences to sync for PR-2",
		"DIST_ANALYTICS_SYNC_WRITES",
		"DIST_ANALYTICS_COUNTS_ENABLED",
		"MUST set `DIST_SERVE_STATIC=true`",
		"$appdist_static_immutable_cache_control",
		"429/503 HTML",
		"real_ip_header",
		"HTTP/2",
		"item 10",
		"ignored without updating",
		"MUST remove or omit",
		"longest prefix or matching regex",
		"limit_req_zone[[:space:]][^;]*zone=admin_login:",
		"limit_conn_zone[[:space:]][^;]*zone=appdist_public_conn:",
		"API proxy edge errors",
		"Active is LRU while running",
		"requires the day's Active entry",
		"back up/inspect `<DataDir>/analytics/`",
		"Go static Cache-Control and error headers",
		"416 Range errors",
		"remove or omit the template's static alias/icon blocks",
		"DIST_SMALL_BODY_READ_TIMEOUT",
		"disable_symlinks on",
		"PR-4 reliability hardening",
	} {
		if !strings.Contains(deployText, want) {
			t.Errorf("deploy/README.md missing %q", want)
		}
	}

	quarantineNameRe := regexp.MustCompile(`oversized\.<YYYYMMDDTHHMMSSZ>`)
	if n := len(quarantineNameRe.FindAllString(runbookText, -1)); n < 1 {
		t.Errorf("docs/runbook.md must document the timestamped oversized quarantine name (got %d matches)", n)
	}
	if n := len(quarantineNameRe.FindAllString(deployText, -1)); n < 1 {
		t.Errorf("deploy/README.md must document the timestamped oversized quarantine name (got %d matches)", n)
	}

	rootText := string(rootReadme)
	for _, want := range []string{
		"DIST_ANALYTICS_SYNC_WRITES",
		"DIST_ANALYTICS_COUNTS_ENABLED",
		"6000/min",
		"DIST_SERVE_STATIC=true",
		"option ①",
		"first-come-first-served",
		"429/503 HTML",
		"static alias and icon blocks",
		"Active entry was evicted/trimmed",
	} {
		if !strings.Contains(rootText, want) {
			t.Errorf("README.md missing %q", want)
		}
	}
}

// TestWholeHostGoSnippetAndTemplateStructure guards the online-whole-host
// snippet (deploy/README.md) against reintroducing static alias/icon blocks
// that would bypass Go counting/cache headers, and checks the shared OpenResty
// http{} zones live outside server{} with the streaming /api/ setting intact.
func TestWholeHostGoSnippetAndTemplateStructure(t *testing.T) {
	deployReadme, err := os.ReadFile("../../../deploy/README.md")
	if err != nil {
		t.Fatal(err)
	}
	const snippetStart = "```nginx\n# http {} context: define each zone exactly once across the whole config."
	text := string(deployReadme)
	idx := strings.Index(text, snippetStart)
	if idx < 0 {
		t.Fatal("whole-host nginx snippet not found in deploy/README.md")
	}
	rest := text[idx+len("```nginx\n"):]
	end := strings.Index(rest, "```")
	if end < 0 {
		t.Fatal("whole-host nginx snippet unterminated")
	}
	snippet := rest[:end]
	for _, forbidden := range []string{
		"location /manifests/",
		"location /files/",
		"location /p/",
		"location ~ ^/p/",
		"disable_symlinks",
	} {
		if strings.Contains(snippet, forbidden) {
			t.Errorf("whole-host Go snippet must not contain static alias/icon block or directive %q", forbidden)
		}
	}
	serverIdx := strings.Index(snippet, "server {")
	if serverIdx < 0 {
		t.Fatal("whole-host snippet missing server block")
	}
	for _, zone := range []string{
		"limit_req_zone $binary_remote_addr zone=admin_login:10m rate=10r/m;",
		"limit_req_zone $binary_remote_addr zone=appdist_telemetry:10m rate=2r/s;",
		"limit_req_zone $binary_remote_addr zone=appdist_static_read:10m rate=20r/s;",
		"limit_conn_zone $binary_remote_addr zone=appdist_public_conn:10m;",
	} {
		cnt := strings.Count(snippet, zone)
		if cnt != 1 {
			t.Errorf("whole-host snippet zone %q appears %d times, want 1", zone, cnt)
		}
		if z := strings.Index(snippet, zone); z < 0 || z > serverIdx {
			t.Errorf("whole-host snippet zone %q must be defined outside server{}", zone)
		}
	}
	blocks := parseNginxLocationBlocks(snippet)
	byHeader := map[string]nginxLocationBlock{}
	for _, b := range blocks {
		byHeader[b.header] = b
	}
	apiBlock, ok := byHeader["location /api/ {"]
	if !ok {
		t.Fatal("whole-host snippet missing location /api/ block")
	}
	for _, want := range []string{
		"proxy_request_buffering off;",
		"client_body_timeout 300s;",
		"proxy_read_timeout 180s;",
		"proxy_send_timeout 600s;",
	} {
		if !strings.Contains(apiBlock.body, want) {
			t.Errorf("whole-host snippet location /api/ missing %q", want)
		}
	}
	for _, want := range []string{
		"client_max_body_size 16k;",
		"proxy_request_buffering on;",
	} {
		login, ok := byHeader["location = /api/v1/admin/login {"]
		if !ok {
			t.Fatal("whole-host snippet missing login exact location")
		}
		if !strings.Contains(login.body, want) {
			t.Errorf("whole-host snippet login location missing %q", want)
		}
	}
	telemetry, ok := byHeader["location = /api/v1/telemetry {"]
	if !ok {
		t.Fatal("whole-host snippet missing telemetry exact location")
	}
	for _, want := range []string{
		"client_max_body_size 8k;",
		"client_body_timeout 10s;",
		"proxy_request_buffering on;",
		"proxy_read_timeout 30s;",
		"proxy_send_timeout 30s;",
	} {
		if !strings.Contains(telemetry.body, want) {
			t.Errorf("whole-host snippet telemetry location missing %q", want)
		}
	}

	// Template: zones must appear exactly once before server {}; /api/ keeps
	// streaming buffering off for uploads.
	templateData, err := os.ReadFile("../../../deploy/openresty/app-dist.conf")
	if err != nil {
		t.Fatal(err)
	}
	conf := stripNginxComments(string(templateData))
	tServer := strings.Index(conf, "\nserver {")
	if tServer < 0 {
		t.Fatal("template missing server block")
	}
	for _, zone := range []string{
		"limit_req_zone $binary_remote_addr zone=admin_login:10m rate=10r/m;",
		"limit_req_zone $binary_remote_addr zone=appdist_telemetry:10m rate=2r/s;",
		"limit_req_zone $binary_remote_addr zone=appdist_static_read:10m rate=20r/s;",
		"limit_conn_zone $binary_remote_addr zone=appdist_public_conn:10m;",
	} {
		cnt := strings.Count(conf, zone)
		if cnt != 1 {
			t.Errorf("template zone %q appears %d times, want 1", zone, cnt)
		}
		if z := strings.Index(conf, zone); z < 0 || z > tServer {
			t.Errorf("template zone %q must be defined outside server{}", zone)
		}
	}
	for _, b := range parseNginxLocationBlocks(conf) {
		if b.header == "location /api/ {" {
			if !strings.Contains(b.body, "proxy_request_buffering off;") {
				t.Error("template location /api/ must keep proxy_request_buffering off for uploads")
			}
		}
	}
}

// TestDocsMatchPR6Contract keeps protocol/runbook/deploy/root/admin-web docs
// aligned with the PR-6 behavior contract: strict minSupportedVersion,
// dryRun default preview, admin auth before method checks, status-aware log
// client omission, TLS precedence, windowed analytics loading, panic abort,
// os.Root/symlink race hardening and quarantine no-replace semantics.
func TestDocsMatchPR6Contract(t *testing.T) {
	cases := []struct {
		path      string
		want      []string
		forbidden []string
	}{
		{"../../../docs/protocol.md", []string{
			"minSupportedVersion < version",
			"Default is preview",
			"Authentication before method/route checks",
			"documented public/auth-lifecycle exceptions",
			"public/idempotent design",
			"ValidateMinSupportedVersion",
			"webmanifest/svg/png/jpg/jpeg/webp/gif/avif/ico",
			"same-directory hard link",
			"no `+build` metadata",
			"request body must be a JSON object",
			"status-aware",
			"Direct TLS (`r.TLS != nil`) always takes precedence",
			"http.ErrAbortHandler",
			"Windowed loading (performance)",
			"Product enumeration policy (intentional)",
			"os.SameFile",
			"dedupe run before",
			"reserved\n  atomically with `O_CREATE|O_EXCL`",
			"no-replace `os.Link`+remove",
		}, nil},
		{"../../../docs/runbook.md", []string{
			"Admin auth/method order",
			"public/idempotent",
			"non-POST logout",
			"GitHub Rulesets/tag protection",
			"same-directory hard-link support",
			"pre-PR-6 behavior",
			"no tag-ancestry check",
			"minSupportedVersion` is now strictly less",
			"Direct TLS (`r.TLS != nil`) always takes precedence",
			"http.ErrAbortHandler",
			"Status-aware access-log policy",
			"default to dryRun=true",
			"load only the daily files",
			"ancestor of `origin/main`",
			"trailing newlines",
		}, []string{"public static writes/reads"}},
		{"../../../deploy/README.md", []string{
			"PR-6 contract/quality cleanup",
			"status-aware: only successful static reads",
			"Residual design limit",
			"GitHub Rulesets/tag",
			"Do not re-tag existing/old versions",
			"request body must be a JSON object",
			"public/idempotent",
			"same-directory hard",
			"pre-PR-6 behavior",
			"no tag-ancestry check",
			"direct TLS always win",
			"status-aware access-log policy",
			"os.Root",
			"O_CREATE|O_EXCL",
			"no-replace",
			"load only the daily files",
			"prepare` job checks out full history",
			"trailing newlines",
			"target build",
		}, []string{
			"Access-log policy is unified: public static\nand telemetry paths",
			"public static\nand telemetry paths (`/p/`, `/files/`, `/manifests/`, `/api/v1/telemetry`)\nomit any client identifier",
		}},
		{"../../../README.md", []string{
			"minSupportedVersion` is strictly",
			"Rulesets/tag protection",
			"public/idempotent logout",
			"same-directory hard links",
			"PR-6 tests cover",
			"no `+build` metadata",
			"default to preview",
			"os.Root",
			"not an ancestor of `origin/main`",
			"truncated response cannot look",
			"load\n  only the daily files",
			"trailing newlines",
			"rejects a `v*` tag whose commit is not an ancestor of `origin/main`",
		}, []string{"PR-5 tests cover"}},
		{"../../../admin-web/README.md", []string{
			"默认 `true` 仅预览",
			"`ProductIcon`",
			"要求传入合法 product",
			"icon-<12 位小写 hex>.(png|jpg)",
			"不接受 `+build` 元数据或 `v` 前缀",
			"compareSemver` 用数字字符串比较",
			"request body must be a JSON object",
			"严格低于当前版本",
			"adminStaticExtensions",
		}, nil},
	}
	for _, tc := range cases {
		data, err := os.ReadFile(tc.path)
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		for _, want := range tc.want {
			if want == "" {
				continue
			}
			if !strings.Contains(text, want) {
				t.Errorf("%s missing PR-6 doc statement %q", tc.path, want)
			}
		}
		for _, bad := range tc.forbidden {
			if strings.Contains(text, bad) {
				t.Errorf("%s still contains stale doc phrase %q", tc.path, bad)
			}
		}
	}
}
