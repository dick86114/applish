package publish

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dick86114/applish/server/internal/config"
)

func assertStaticResponseHeaders(t *testing.T, label string, res httpResult, csp, xfo, cc string) {
	t.Helper()
	if res.status == 0 {
		t.Fatalf("%s: missing response", label)
	}
	if got := res.header.Get("Cache-Control"); got != cc {
		t.Errorf("%s: Cache-Control = %q, want %q (status %d)", label, got, cc, res.status)
	}
	if got := res.header.Get("Content-Security-Policy"); got != csp {
		t.Errorf("%s: CSP = %q, want %q (status %d)", label, got, csp, res.status)
	}
	if got := res.header.Get("X-Frame-Options"); got != xfo {
		t.Errorf("%s: X-Frame-Options = %q, want %q (status %d)", label, got, xfo, res.status)
	}
	if got := res.header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("%s: X-Content-Type-Options = %q, want nosniff (status %d)", label, got, res.status)
	}
}

func TestGoStaticCacheControlStatusGated(t *testing.T) {
	env := newTestEnv(t, nil)
	now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.publishMacAt(t, now, "6.6.0", "arm64", "MyToken-6.6.0-arm64.dmg", []byte("0123456789abcdef"))
	assetPath := "/files/mytoken/mac/stable/6.6.0/MyToken-6.6.0-arm64.dmg"
	latestPath := "/manifests/mytoken/mac/stable/latest.json"

	const immutable = "public, max-age=31536000, immutable"
	baseURL := env.server.URL

	// 200 GET + HEAD keep the configured immutable cache policy.
	res := doReq(t, http.MethodGet, baseURL+assetPath, nil, nil, nil, true)
	if res.status != http.StatusOK {
		t.Fatalf("asset GET status=%d body=%s", res.status, res.body)
	}
	assertStaticResponseHeaders(t, "asset GET 200", res, apiCSP, "DENY", immutable)
	lastModified := res.header.Get("Last-Modified")
	if lastModified == "" {
		t.Fatal("asset GET missing Last-Modified")
	}

	res = doReq(t, http.MethodHead, baseURL+assetPath, nil, nil, nil, true)
	if res.status != http.StatusOK || len(res.body) != 0 {
		t.Fatalf("asset HEAD status=%d len=%d", res.status, len(res.body))
	}
	assertStaticResponseHeaders(t, "asset HEAD 200", res, apiCSP, "DENY", immutable)

	// Range 206 keeps immutable; unsatisfiable Range 416 becomes no-store.
	res = doReq(t, http.MethodGet, baseURL+assetPath, nil, map[string]string{"Range": "bytes=0-3"}, nil, true)
	if res.status != http.StatusPartialContent || len(res.body) != 4 {
		t.Fatalf("asset Range 206 status=%d len=%d", res.status, len(res.body))
	}
	assertStaticResponseHeaders(t, "asset Range 206", res, apiCSP, "DENY", immutable)

	res = doReq(t, http.MethodGet, baseURL+assetPath, nil, map[string]string{"Range": "bytes=999999999-"}, nil, true)
	if res.status != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("asset Range 416 status=%d body=%s", res.status, res.body)
	}
	assertStaticResponseHeaders(t, "asset Range 416", res, apiCSP, "DENY", "no-store")

	// Conditional GET 304 keeps immutable.
	res = doReq(t, http.MethodGet, baseURL+assetPath, nil, map[string]string{"If-Modified-Since": lastModified}, nil, true)
	if res.status != http.StatusNotModified {
		t.Fatalf("asset conditional GET status=%d body=%s", res.status, res.body)
	}
	assertStaticResponseHeaders(t, "asset 304", res, apiCSP, "DENY", immutable)

	// Missing path / wrong method remain no-store JSON errors.
	res = doReq(t, http.MethodGet, baseURL+"/files/mytoken/mac/stable/6.6.0/missing.dmg", nil, nil, nil, true)
	if res.status != http.StatusNotFound {
		t.Fatalf("missing asset status=%d body=%s", res.status, res.body)
	}
	assertStaticResponseHeaders(t, "asset 404", res, apiCSP, "DENY", "no-store")

	res = doReq(t, http.MethodPost, baseURL+assetPath, nil, nil, nil, true)
	if res.status != http.StatusMethodNotAllowed {
		t.Fatalf("POST asset status=%d body=%s", res.status, res.body)
	}
	assertStaticResponseHeaders(t, "asset 405", res, apiCSP, "DENY", "no-store")

	// Uploaded icon: immutable only on 200/206/304; landing-class headers.
	iconRel := "mytoken/assets/icon-0123456789ab.png"
	iconURL := "/p/" + iconRel
	iconFile := filepath.Join(env.cfg.DataDir, "public", "p", filepath.FromSlash(iconRel))
	if err := os.MkdirAll(filepath.Dir(iconFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(iconFile, []byte("fake-png-bytes-0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	res = doReq(t, http.MethodGet, baseURL+iconURL, nil, nil, nil, true)
	if res.status != http.StatusOK {
		t.Fatalf("icon GET status=%d body=%s", res.status, res.body)
	}
	assertStaticResponseHeaders(t, "icon GET 200", res, landingCSP, "SAMEORIGIN", immutable)
	res = doReq(t, http.MethodGet, baseURL+iconURL, nil, map[string]string{"Range": "bytes=999999999-"}, nil, true)
	if res.status != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("icon Range 416 status=%d body=%s", res.status, res.body)
	}
	assertStaticResponseHeaders(t, "icon Range 416", res, landingCSP, "SAMEORIGIN", "no-store")
	res = doReq(t, http.MethodGet, baseURL+"/p/mytoken/assets/icon-ffffffffffff.png", nil, nil, nil, true)
	if res.status != http.StatusNotFound {
		t.Fatalf("missing icon status=%d body=%s", res.status, res.body)
	}
	assertStaticResponseHeaders(t, "icon 404", res, landingCSP, "SAMEORIGIN", "no-store")

	// Manifests and landing pages use no-cache on 200/304 and no-store on errors.
	res = doReq(t, http.MethodGet, baseURL+latestPath, nil, nil, nil, true)
	if res.status != http.StatusOK {
		t.Fatalf("latest GET status=%d body=%s", res.status, res.body)
	}
	assertStaticResponseHeaders(t, "manifest GET 200", res, apiCSP, "DENY", "no-cache")
	res = doReq(t, http.MethodGet, baseURL+latestPath, nil, map[string]string{"Range": "bytes=999999999-"}, nil, true)
	if res.status != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("manifest Range 416 status=%d body=%s", res.status, res.body)
	}
	assertStaticResponseHeaders(t, "manifest Range 416", res, apiCSP, "DENY", "no-store")
	res = doReq(t, http.MethodGet, baseURL+"/manifests/mytoken/mac/stable/missing.json", nil, nil, nil, true)
	if res.status != http.StatusNotFound {
		t.Fatalf("missing manifest status=%d body=%s", res.status, res.body)
	}
	assertStaticResponseHeaders(t, "manifest 404", res, apiCSP, "DENY", "no-store")

	res = doReq(t, http.MethodGet, baseURL+"/p/mytoken/", nil, nil, nil, true)
	if res.status != http.StatusOK {
		t.Fatalf("landing GET status=%d body=%s", res.status, res.body)
	}
	assertStaticResponseHeaders(t, "landing GET 200", res, landingCSP, "SAMEORIGIN", "no-cache")
	res = doReq(t, http.MethodGet, baseURL+"/p/mytoken/", nil, map[string]string{"Range": "bytes=999999999-"}, nil, true)
	if res.status != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("landing Range 416 status=%d body=%s", res.status, res.body)
	}
	assertStaticResponseHeaders(t, "landing Range 416", res, landingCSP, "SAMEORIGIN", "no-store")

	// Redirect to canonical trailing slash is also no-store.
	res = doReq(t, http.MethodGet, baseURL+"/p/mytoken", nil, nil, nil, false)
	if res.status != http.StatusMovedPermanently {
		t.Fatalf("landing redirect status=%d body=%s", res.status, res.body)
	}
	if got := res.header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("landing redirect Cache-Control = %q, want no-store", got)
	}
}

func TestAdminStaticCacheControlStatusGated(t *testing.T) {
	dir, _, _ := writeAdminDist(t)
	env := adminEnv(t, func(c *config.Config) {
		c.ServeStatic = false
		c.AdminStaticDir = dir
	})
	const immutable = "public, max-age=31536000, immutable"
	jsPath := "/admin/assets/index-abc123.js"
	baseURL := env.server.URL

	res := doReq(t, http.MethodGet, baseURL+jsPath, nil, nil, nil, true)
	if res.status != http.StatusOK {
		t.Fatalf("admin asset GET status=%d body=%s", res.status, res.body)
	}
	assertStaticResponseHeaders(t, "admin asset GET 200", res, adminCSP, "DENY", immutable)
	lastModified := res.header.Get("Last-Modified")
	if lastModified == "" {
		t.Fatal("admin asset missing Last-Modified")
	}

	res = doReq(t, http.MethodHead, baseURL+jsPath, nil, nil, nil, true)
	if res.status != http.StatusOK || len(res.body) != 0 {
		t.Fatalf("admin asset HEAD status=%d len=%d", res.status, len(res.body))
	}
	assertStaticResponseHeaders(t, "admin asset HEAD 200", res, adminCSP, "DENY", immutable)

	res = doReq(t, http.MethodGet, baseURL+jsPath, nil, map[string]string{"Range": "bytes=0-3"}, nil, true)
	if res.status != http.StatusPartialContent || len(res.body) != 4 {
		t.Fatalf("admin asset Range 206 status=%d len=%d", res.status, len(res.body))
	}
	assertStaticResponseHeaders(t, "admin asset Range 206", res, adminCSP, "DENY", immutable)

	res = doReq(t, http.MethodGet, baseURL+jsPath, nil, map[string]string{"Range": "bytes=999999999-"}, nil, true)
	if res.status != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("admin asset Range 416 status=%d body=%s", res.status, res.body)
	}
	assertStaticResponseHeaders(t, "admin asset Range 416", res, adminCSP, "DENY", "no-store")

	res = doReq(t, http.MethodGet, baseURL+jsPath, nil, map[string]string{"If-Modified-Since": lastModified}, nil, true)
	if res.status != http.StatusNotModified {
		t.Fatalf("admin asset conditional GET status=%d body=%s", res.status, res.body)
	}
	assertStaticResponseHeaders(t, "admin asset 304", res, adminCSP, "DENY", immutable)

	// Index / SPA fallback keep no-cache on success but no-store on 416/errors.
	res = doReq(t, http.MethodGet, baseURL+"/admin/", nil, nil, nil, true)
	if res.status != http.StatusOK {
		t.Fatalf("admin index GET status=%d body=%s", res.status, res.body)
	}
	assertStaticResponseHeaders(t, "admin index GET 200", res, adminCSP, "DENY", "no-cache")
	res = doReq(t, http.MethodGet, baseURL+"/admin/", nil, map[string]string{"Range": "bytes=999999999-"}, nil, true)
	if res.status != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("admin index Range 416 status=%d body=%s", res.status, res.body)
	}
	assertStaticResponseHeaders(t, "admin index Range 416", res, adminCSP, "DENY", "no-store")

	res = doReq(t, http.MethodGet, baseURL+"/admin/assets/missing.js", nil, nil, nil, true)
	if res.status != http.StatusNotFound {
		t.Fatalf("admin missing asset status=%d body=%s", res.status, res.body)
	}
	assertStaticResponseHeaders(t, "admin missing asset 404", res, adminCSP, "DENY", "no-store")

	res = doReq(t, http.MethodGet, baseURL+"/admin", nil, nil, nil, false)
	if res.status != http.StatusFound {
		t.Fatalf("admin redirect status=%d body=%s", res.status, res.body)
	}
	if got := res.header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("admin redirect Cache-Control = %q, want no-store", got)
	}
}
