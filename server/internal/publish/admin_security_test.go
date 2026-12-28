package publish

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dick86114/applish/server/internal/admin"
	"github.com/dick86114/applish/server/internal/config"
)

func adminLoginWithCSRF(t *testing.T, env *testEnv, token string, headers map[string]string) (*http.Cookie, string) {
	t.Helper()
	res, cookie := env.loginAdmin(t, token, headers)
	if res.status != http.StatusOK || cookie == nil {
		t.Fatalf("login status=%d body=%s cookie=%v", res.status, res.body, cookie)
	}
	var lr loginResponse
	if err := json.Unmarshal(res.body, &lr); err != nil {
		t.Fatalf("decode login response: %v", err)
	}
	if !lr.OK || len(lr.CSRFToken) != 64 {
		t.Fatalf("login response = %+v", lr)
	}
	return cookie, lr.CSRFToken
}

func TestAdminCookieWritesRequireOriginAndCSRF(t *testing.T) {
	env := adminEnv(t, nil)
	cookie, csrf := adminLoginWithCSRF(t, env, testAdminToken, nil)
	origin := env.expectedOrigin() // https://download.example.com
	otherCookie, otherCSRF := adminLoginWithCSRF(t, env, testAdminToken, nil)
	_ = otherCookie
	if otherCSRF == csrf {
		t.Fatal("separate sessions must get distinct CSRF tokens")
	}

	cleanupBody := `{"dryRun":true}`
	const cleanupPath = "/api/v1/admin/products/mytoken/cleanup"

	do := func(method, path, body string, headers map[string]string, cookies []*http.Cookie) httpResult {
		t.Helper()
		var r *strings.Reader
		if body != "" {
			r = strings.NewReader(body)
		}
		if r != nil {
			return doReq(t, method, env.server.URL+path, r, headers, cookies, false)
		}
		return doReq(t, method, env.server.URL+path, nil, headers, cookies, false)
	}

	cases := []struct {
		name       string
		method     string
		path       string
		body       string
		headers    map[string]string
		cookies    []*http.Cookie
		wantStatus int
		wantCode   string
	}{
		{
			name: "valid origin and csrf", method: http.MethodPost, path: cleanupPath, body: cleanupBody,
			headers: map[string]string{"Content-Type": "application/json", "Origin": origin, "X-CSRF-Token": csrf},
			cookies: []*http.Cookie{cookie}, wantStatus: http.StatusOK,
		},
		{
			name: "valid origin with default https port", method: http.MethodPost, path: cleanupPath, body: cleanupBody,
			headers: map[string]string{"Content-Type": "application/json", "Origin": origin + ":443", "X-CSRF-Token": csrf},
			cookies: []*http.Cookie{cookie}, wantStatus: http.StatusOK,
		},
		{
			name: "missing origin and referer", method: http.MethodPost, path: cleanupPath, body: cleanupBody,
			headers: map[string]string{"Content-Type": "application/json", "X-CSRF-Token": csrf},
			cookies: []*http.Cookie{cookie}, wantStatus: http.StatusForbidden, wantCode: "csrf_origin_mismatch",
		},
		{
			name: "cross-origin origin", method: http.MethodPost, path: cleanupPath, body: cleanupBody,
			headers: map[string]string{"Content-Type": "application/json", "Origin": "https://evil.example", "X-CSRF-Token": csrf},
			cookies: []*http.Cookie{cookie}, wantStatus: http.StatusForbidden, wantCode: "csrf_origin_mismatch",
		},
		{
			name: "suffix lookalike origin", method: http.MethodPost, path: cleanupPath, body: cleanupBody,
			headers: map[string]string{"Content-Type": "application/json", "Origin": "https://download.example.com.evil.example", "X-CSRF-Token": csrf},
			cookies: []*http.Cookie{cookie}, wantStatus: http.StatusForbidden, wantCode: "csrf_origin_mismatch",
		},
		{
			name: "scheme mismatch origin", method: http.MethodPost, path: cleanupPath, body: cleanupBody,
			headers: map[string]string{"Content-Type": "application/json", "Origin": "http://download.example.com", "X-CSRF-Token": csrf},
			cookies: []*http.Cookie{cookie}, wantStatus: http.StatusForbidden, wantCode: "csrf_origin_mismatch",
		},
		{
			name: "null origin", method: http.MethodPost, path: cleanupPath, body: cleanupBody,
			headers: map[string]string{"Content-Type": "application/json", "Origin": "null", "X-CSRF-Token": csrf},
			cookies: []*http.Cookie{cookie}, wantStatus: http.StatusForbidden, wantCode: "csrf_origin_mismatch",
		},
		{
			name: "origin with path", method: http.MethodPost, path: cleanupPath, body: cleanupBody,
			headers: map[string]string{"Content-Type": "application/json", "Origin": origin + "/admin/", "X-CSRF-Token": csrf},
			cookies: []*http.Cookie{cookie}, wantStatus: http.StatusForbidden, wantCode: "csrf_origin_mismatch",
		},
		{
			name: "same-origin referer fallback", method: http.MethodPost, path: cleanupPath, body: cleanupBody,
			headers: map[string]string{"Content-Type": "application/json", "Referer": origin + "/admin/products/mytoken", "X-CSRF-Token": csrf},
			cookies: []*http.Cookie{cookie}, wantStatus: http.StatusOK,
		},
		{
			name: "cross-origin referer fallback", method: http.MethodPost, path: cleanupPath, body: cleanupBody,
			headers: map[string]string{"Content-Type": "application/json", "Referer": "https://evil.example/admin/", "X-CSRF-Token": csrf},
			cookies: []*http.Cookie{cookie}, wantStatus: http.StatusForbidden, wantCode: "csrf_origin_mismatch",
		},
		{
			name: "missing csrf", method: http.MethodPost, path: cleanupPath, body: cleanupBody,
			headers: map[string]string{"Content-Type": "application/json", "Origin": origin},
			cookies: []*http.Cookie{cookie}, wantStatus: http.StatusForbidden, wantCode: "csrf_token_invalid",
		},
		{
			name: "wrong csrf", method: http.MethodPost, path: cleanupPath, body: cleanupBody,
			headers: map[string]string{"Content-Type": "application/json", "Origin": origin, "X-CSRF-Token": strings.Repeat("0", 64)},
			cookies: []*http.Cookie{cookie}, wantStatus: http.StatusForbidden, wantCode: "csrf_token_invalid",
		},
		{
			name: "csrf token from another session", method: http.MethodPost, path: cleanupPath, body: cleanupBody,
			headers: map[string]string{"Content-Type": "application/json", "Origin": origin, "X-CSRF-Token": otherCSRF},
			cookies: []*http.Cookie{cookie}, wantStatus: http.StatusForbidden, wantCode: "csrf_token_invalid",
		},
		{
			name: "cookie wins over bearer and requires csrf", method: http.MethodPost, path: cleanupPath, body: cleanupBody,
			headers: map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + testAdminToken, "X-CSRF-Token": csrf},
			cookies: []*http.Cookie{cookie}, wantStatus: http.StatusForbidden, wantCode: "csrf_origin_mismatch",
		},
		{
			name: "invalid cookie without csrf is unauthenticated", method: http.MethodPost, path: cleanupPath, body: cleanupBody,
			headers: map[string]string{"Content-Type": "application/json"},
			cookies: []*http.Cookie{{Name: admin.SessionCookieName, Value: "bogus"}}, wantStatus: http.StatusUnauthorized, wantCode: "unauthorized",
		},
		{
			name: "safe GET does not require csrf", method: http.MethodGet, path: "/api/v1/admin/products",
			headers: map[string]string{"Origin": "https://evil.example"},
			cookies: []*http.Cookie{cookie}, wantStatus: http.StatusOK,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := do(tc.method, tc.path, tc.body, tc.headers, tc.cookies)
			if res.status != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body=%s", res.status, tc.wantStatus, res.body)
			}
			if tc.wantCode != "" {
				expectError(t, res.status, res.body, tc.wantStatus, tc.wantCode)
			}
		})
	}
}

func TestAdminBearerWritesBypassOriginCSRFButEnforceContentType(t *testing.T) {
	env := adminEnv(t, nil)
	bearer := map[string]string{"Authorization": "Bearer " + testAdminToken}

	// Bearer JSON write without Origin/CSRF succeeds with JSON Content-Type.
	res := env.apiReq(t, http.MethodPost, "/api/v1/admin/products/mytoken/cleanup",
		strings.NewReader(`{"dryRun":true}`), "application/json", nil, bearer)
	if res.status != http.StatusOK {
		t.Fatalf("bearer cleanup status=%d body=%s", res.status, res.body)
	}

	// Bearer write with a body but missing/wrong Content-Type is 415.
	res = env.apiReq(t, http.MethodPut, "/api/v1/admin/products/mytoken/profile",
		strings.NewReader(`{"name":"MyToken"}`), "", nil, bearer)
	expectError(t, res.status, res.body, http.StatusUnsupportedMediaType, "unsupported_media_type")
	res = env.apiReq(t, http.MethodPut, "/api/v1/admin/products/mytoken/profile",
		strings.NewReader(`{"name":"MyToken"}`), "text/plain", nil, bearer)
	expectError(t, res.status, res.body, http.StatusUnsupportedMediaType, "unsupported_media_type")
	res = env.apiReq(t, http.MethodPut, "/api/v1/admin/products/mytoken/profile",
		strings.NewReader(`{"name":"MyToken"}`), "application/json", nil, bearer)
	if res.status != http.StatusOK {
		t.Fatalf("bearer profile status=%d body=%s", res.status, res.body)
	}

	// Bearer logout is exempt from Origin/CSRF and stays idempotent.
	res = env.apiReq(t, http.MethodPost, "/api/v1/admin/logout", nil, "", nil, bearer)
	if res.status != http.StatusNoContent {
		t.Fatalf("bearer logout status=%d body=%s", res.status, res.body)
	}

	// Bearer multipart upload is accepted without Origin/CSRF.
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", "bearer.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(testPNG(t, 16, 16)); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	res = env.apiReq(t, http.MethodPost, "/api/v1/admin/products/mytoken/icon", &buf, mw.FormDataContentType(), nil, bearer)
	if res.status != http.StatusOK {
		t.Fatalf("bearer icon upload status=%d body=%s", res.status, res.body)
	}
}

func TestAdminMultipartCookieRequiresOriginAndCSRF(t *testing.T) {
	env := adminEnv(t, nil)
	cookie, csrf := adminLoginWithCSRF(t, env, testAdminToken, nil)
	origin := env.expectedOrigin()
	png := testPNG(t, 16, 16)

	makeBody := func() (*bytes.Buffer, string) {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		fw, err := mw.CreateFormFile("file", "icon.png")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(png); err != nil {
			t.Fatal(err)
		}
		if err := mw.Close(); err != nil {
			t.Fatal(err)
		}
		return &buf, mw.FormDataContentType()
	}

	body, ct := makeBody()
	res := doReq(t, http.MethodPost, env.server.URL+"/api/v1/admin/products/mytoken/icon", body,
		map[string]string{"Content-Type": ct}, []*http.Cookie{cookie}, false)
	expectError(t, res.status, res.body, http.StatusForbidden, "csrf_origin_mismatch")

	body, ct = makeBody()
	res = doReq(t, http.MethodPost, env.server.URL+"/api/v1/admin/products/mytoken/icon", body,
		map[string]string{"Content-Type": ct, "Origin": origin}, []*http.Cookie{cookie}, false)
	expectError(t, res.status, res.body, http.StatusForbidden, "csrf_token_invalid")

	body, ct = makeBody()
	res = doReq(t, http.MethodPost, env.server.URL+"/api/v1/admin/products/mytoken/icon", body,
		map[string]string{"Content-Type": ct, "Origin": origin, "X-CSRF-Token": csrf}, []*http.Cookie{cookie}, false)
	if res.status != http.StatusOK {
		t.Fatalf("multipart with origin+csrf status=%d body=%s", res.status, res.body)
	}
}

func TestAdminLogoutCookieProtection(t *testing.T) {
	env := adminEnv(t, nil)
	cookie, csrf := adminLoginWithCSRF(t, env, testAdminToken, nil)
	origin := env.expectedOrigin()

	// Cookie logout without Origin/CSRF is rejected and keeps the session.
	res := doReq(t, http.MethodPost, env.server.URL+"/api/v1/admin/logout", nil, nil, []*http.Cookie{cookie}, false)
	expectError(t, res.status, res.body, http.StatusForbidden, "csrf_origin_mismatch")
	res = env.apiJSON(t, http.MethodGet, "/api/v1/admin/session", nil, []*http.Cookie{cookie})
	if res.status != http.StatusOK {
		t.Fatalf("session should remain valid after rejected logout: status=%d", res.status)
	}

	// Same-origin Origin but missing CSRF is also rejected.
	res = doReq(t, http.MethodPost, env.server.URL+"/api/v1/admin/logout", nil,
		map[string]string{"Origin": origin}, []*http.Cookie{cookie}, false)
	expectError(t, res.status, res.body, http.StatusForbidden, "csrf_token_invalid")

	// With both Origin and CSRF the session is deleted and the __Host- cookie cleared.
	res = doReq(t, http.MethodPost, env.server.URL+"/api/v1/admin/logout", nil,
		map[string]string{"Origin": origin, "X-CSRF-Token": csrf}, []*http.Cookie{cookie}, false)
	if res.status != http.StatusNoContent || len(res.body) != 0 {
		t.Fatalf("logout status=%d len=%d body=%s", res.status, len(res.body), res.body)
	}
	cleared := res.header.Get("Set-Cookie")
	if !strings.Contains(cleared, "__Host-dist_admin_session=;") || !strings.Contains(cleared, "Max-Age=0") || !strings.Contains(cleared, "Secure") {
		t.Errorf("logout Set-Cookie = %q", cleared)
	}
	res = env.apiJSON(t, http.MethodGet, "/api/v1/admin/session", nil, []*http.Cookie{cookie})
	expectError(t, res.status, res.body, http.StatusUnauthorized, "unauthorized")

	// Logout with no session remains idempotent and must not emit a
	// cookie-clearing Set-Cookie header (no cross-site forced logout).
	res = env.apiJSON(t, http.MethodPost, "/api/v1/admin/logout", nil, nil)
	if res.status != http.StatusNoContent {
		t.Errorf("idempotent logout status=%d", res.status)
	}
	if res.header.Get("Set-Cookie") != "" {
		t.Errorf("no-session logout Set-Cookie = %q, want none", res.header.Get("Set-Cookie"))
	}

	// Invalid/stale cookie without a valid session also does not clear cookies.
	res = doReq(t, http.MethodPost, env.server.URL+"/api/v1/admin/logout", nil, nil,
		[]*http.Cookie{{Name: admin.SessionCookieName, Value: "stale"}}, false)
	if res.status != http.StatusNoContent {
		t.Errorf("stale-cookie logout status=%d", res.status)
	}
	if res.header.Get("Set-Cookie") != "" {
		t.Errorf("stale-cookie logout Set-Cookie = %q, want none", res.header.Get("Set-Cookie"))
	}

	// Bearer/no-cookie logout stays idempotent 204 without Set-Cookie.
	res = doReq(t, http.MethodPost, env.server.URL+"/api/v1/admin/logout", nil,
		map[string]string{"Authorization": "Bearer " + testAdminToken}, nil, false)
	if res.status != http.StatusNoContent {
		t.Errorf("bearer logout status=%d", res.status)
	}
	if res.header.Get("Set-Cookie") != "" {
		t.Errorf("bearer logout Set-Cookie = %q, want none", res.header.Get("Set-Cookie"))
	}
}

func TestAdminJSONContentTypeStrictness(t *testing.T) {
	env := adminEnv(t, nil)
	cookie, csrf := adminLoginWithCSRF(t, env, testAdminToken, nil)
	origin := env.expectedOrigin()
	base := map[string]string{"Origin": origin, "X-CSRF-Token": csrf}

	// Login with a body but no/mismatched Content-Type is 415.
	res := env.apiReq(t, http.MethodPost, "/api/v1/admin/login", strings.NewReader(`{"token":"x"}`), "", nil, nil)
	expectError(t, res.status, res.body, http.StatusUnsupportedMediaType, "unsupported_media_type")
	res = env.apiReq(t, http.MethodPost, "/api/v1/admin/login", strings.NewReader(`{"token":"x"}`), "text/plain", nil, nil)
	expectError(t, res.status, res.body, http.StatusUnsupportedMediaType, "unsupported_media_type")
	// Bodyless login still reaches JSON parsing (400), not 415.
	res = env.apiReq(t, http.MethodPost, "/api/v1/admin/login", nil, "", nil, nil)
	expectError(t, res.status, res.body, http.StatusBadRequest, "invalid_request")

	// Cookie JSON write with body requires application/json.
	res = env.apiReq(t, http.MethodPut, "/api/v1/admin/products/mytoken/profile",
		strings.NewReader(`{"name":"MyToken"}`), "", []*http.Cookie{cookie}, base)
	expectError(t, res.status, res.body, http.StatusUnsupportedMediaType, "unsupported_media_type")
	res = env.apiReq(t, http.MethodPut, "/api/v1/admin/products/mytoken/profile",
		strings.NewReader(`{"name":"MyToken"}`), "text/plain", []*http.Cookie{cookie}, base)
	expectError(t, res.status, res.body, http.StatusUnsupportedMediaType, "unsupported_media_type")
	res = env.apiReq(t, http.MethodPut, "/api/v1/admin/products/mytoken/profile",
		strings.NewReader(`{"name":"MyToken"}`), "application/json; charset=utf-8", []*http.Cookie{cookie}, base)
	if res.status != http.StatusOK {
		t.Fatalf("valid JSON profile status=%d body=%s", res.status, res.body)
	}

	// Bodyless optional-JSON write (cleanup with no body) does not require CT.
	res = env.apiReq(t, http.MethodPost, "/api/v1/admin/products/mytoken/cleanup", nil, "", []*http.Cookie{cookie}, base)
	if res.status != http.StatusOK {
		t.Fatalf("bodyless cleanup status=%d body=%s", res.status, res.body)
	}

	// Public telemetry with a body also requires application/json now.
	res = env.apiReq(t, http.MethodPost, "/api/v1/telemetry", strings.NewReader(`{}`), "", nil, nil)
	expectError(t, res.status, res.body, http.StatusUnsupportedMediaType, "unsupported_media_type")
}

func TestAdminPasswordUpgradeIntegration(t *testing.T) {
	dataDir := t.TempDir()
	env := adminEnv(t, func(c *config.Config) {
		c.DataDir = dataDir
	})
	cookie, _ := adminLoginWithCSRF(t, env, testAdminToken, nil)
	if cookie == nil {
		t.Fatal("login failed")
	}
	upgradePath := filepath.Join(dataDir, "admin", "password.json")
	raw, err := os.ReadFile(upgradePath)
	if err != nil {
		t.Fatalf("transparent upgrade file not created: %v", err)
	}
	if strings.Contains(string(raw), testAdminToken) {
		t.Error("upgrade file contains plaintext admin password")
	}
	var rec adminPasswordUpgradeDoc
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatalf("upgrade JSON: %v", err)
	}
	if rec.Algorithm != "argon2id" || rec.SchemaVersion != 1 {
		t.Errorf("upgrade record = %+v", rec)
	}
	if ok, err := admin.VerifyPassword(testAdminToken, rec.Hash); err != nil || !ok {
		t.Errorf("stored upgrade hash verify = %v, %v", ok, err)
	}

	// Corrupt upgrade file: login falls back to legacy SHA-256, logs a
	// warning, and repairs the file with no plaintext IP leak.
	if err := os.WriteFile(upgradePath, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	env2 := adminEnv(t, func(c *config.Config) { c.DataDir = dataDir })
	res, cookie2 := env2.loginAdmin(t, testAdminToken, map[string]string{"X-Real-IP": "203.0.113.80"})
	if res.status != http.StatusOK || cookie2 == nil {
		t.Fatalf("fallback login status=%d body=%s", res.status, res.body)
	}
	if !strings.Contains(env2.logs.String(), "falling back to legacy SHA-256") {
		t.Error("fallback warning not logged")
	}
	if strings.Contains(env2.logs.String(), "203.0.113.80") {
		t.Error("login logs must not contain plaintext client IP")
	}

	// Changing the legacy env hash invalidates the existing upgrade hash.
	env3 := adminEnv(t, func(c *config.Config) {
		c.DataDir = dataDir
		c.AdminTokenSHA256 = admin.HashToken(testAdminToken2)
	})
	res, _ = env3.loginAdmin(t, testAdminToken, nil)
	expectError(t, res.status, res.body, http.StatusUnauthorized, "invalid_token")
	res, _ = env3.loginAdmin(t, testAdminToken2, nil)
	if res.status != http.StatusOK {
		t.Fatalf("login with rotated legacy hash status=%d body=%s", res.status, res.body)
	}
}

type adminPasswordUpgradeDoc struct {
	SchemaVersion           int    `json:"schemaVersion"`
	Algorithm               string `json:"algorithm"`
	Hash                    string `json:"hash"`
	LegacySHA256Fingerprint string `json:"legacySHA256Fingerprint"`
	UpdatedAt               string `json:"updatedAt"`
}

func TestAdminPHCEnvLogin(t *testing.T) {
	phc, err := admin.HashPasswordWithParams("direct-phc-password", admin.Argon2Params{
		MemoryKiB: 16384, Iterations: 2, Parallelism: 1, SaltLength: 8, KeyLength: 16,
	})
	if err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	env := adminEnv(t, func(c *config.Config) {
		c.DataDir = dataDir
		c.AdminTokenSHA256 = ""
		c.AdminPasswordHash = phc
	})
	// Old legacy env is unset and PHC is authoritative.
	res, cookie := env.loginAdmin(t, "direct-phc-password", nil)
	if res.status != http.StatusOK || cookie == nil {
		t.Fatalf("PHC login status=%d body=%s", res.status, res.body)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "admin", "password.json")); !os.IsNotExist(err) {
		t.Errorf("PHC env login should not create upgrade file (err=%v)", err)
	}
	res, _ = env.loginAdmin(t, "wrong", nil)
	expectError(t, res.status, res.body, http.StatusUnauthorized, "invalid_token")

	// Both env values set: PHC wins and the legacy SHA-256 password is rejected.
	legacy := admin.HashToken("legacy-password")
	env2 := adminEnv(t, func(c *config.Config) {
		c.DataDir = t.TempDir()
		c.AdminTokenSHA256 = legacy
		c.AdminPasswordHash = phc
	})
	res, _ = env2.loginAdmin(t, "legacy-password", nil)
	expectError(t, res.status, res.body, http.StatusUnauthorized, "invalid_token")
	res, _ = env2.loginAdmin(t, "direct-phc-password", nil)
	if res.status != http.StatusOK {
		t.Fatalf("PHC precedence login status=%d body=%s", res.status, res.body)
	}
}

func TestAdminLoginLogsAreRedactedAndBackoffApplies(t *testing.T) {
	env := adminEnv(t, nil)
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	env.handler.loginGuard = admin.NewLoginGuardWithClock(clock)
	env.handler.sessions = admin.NewSessionStoreWithClock(clock)

	ipA := map[string]string{"X-Real-IP": "203.0.113.66"}
	for i := 0; i < admin.AccountFailureThreshold; i++ {
		res, _ := env.loginAdmin(t, "wrong", ipA)
		expectError(t, res.status, res.body, http.StatusUnauthorized, "invalid_token")
	}
	// Account-level backoff rejects another IP and recovery is automatic.
	ipB := map[string]string{"X-Real-IP": "203.0.113.67"}
	res, _ := env.loginAdmin(t, testAdminToken, ipB)
	expectError(t, res.status, res.body, http.StatusTooManyRequests, "rate_limited")
	if ra := res.header.Get("Retry-After"); ra == "" || ra == "0" {
		t.Errorf("Retry-After = %q", ra)
	}
	now = now.Add(admin.AccountBackoffBase + time.Second)
	res, cookie := env.loginAdmin(t, testAdminToken, ipB)
	if res.status != http.StatusOK || cookie == nil {
		t.Fatalf("login after account backoff status=%d body=%s", res.status, res.body)
	}

	logs := env.logs.String()
	for _, plain := range []string{"203.0.113.66", "203.0.113.67"} {
		if strings.Contains(logs, plain) {
			t.Errorf("logs contain plaintext client IP %s", plain)
		}
	}
	for _, want := range []string{
		"admin login failed",
		"client=" + clientLogID("203.0.113.66"),
		"result=invalid_token",
		"result=rate_limited",
		"result=success",
		"consecutive_failures=10",
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("logs missing %q", want)
		}
	}
}

func TestAdminSessionBoundCSRFEndpoint(t *testing.T) {
	env := adminEnv(t, nil)
	_, csrf := adminLoginWithCSRF(t, env, testAdminToken, nil)
	cookie, csrf2 := adminLoginWithCSRF(t, env, testAdminToken, nil)
	if csrf == csrf2 {
		t.Error("login responses reused a CSRF token across sessions")
	}
	res := env.apiJSON(t, http.MethodGet, "/api/v1/admin/session", nil, []*http.Cookie{cookie})
	if res.status != http.StatusOK {
		t.Fatalf("session status=%d", res.status)
	}
	var sr sessionResponse
	if err := json.Unmarshal(res.body, &sr); err != nil {
		t.Fatal(err)
	}
	if sr.CSRFToken != csrf2 {
		t.Errorf("session csrfToken = %q, want %q", sr.CSRFToken, csrf2)
	}
	// Repeated GET returns the same bound token.
	res = env.apiJSON(t, http.MethodGet, "/api/v1/admin/session", nil, []*http.Cookie{cookie})
	_ = json.Unmarshal(res.body, &sr)
	if sr.CSRFToken != csrf2 {
		t.Errorf("repeated session csrfToken = %q, want %q", sr.CSRFToken, csrf2)
	}
}

func adminPHCEnv(t *testing.T, password string, clock func() time.Time) *testEnv {
	t.Helper()
	phc, err := admin.HashPasswordWithParams(password, admin.Argon2Params{
		MemoryKiB: 16384, Iterations: 2, Parallelism: 1, SaltLength: 8, KeyLength: 16,
	})
	if err != nil {
		t.Fatalf("HashPasswordWithParams: %v", err)
	}
	env := adminEnv(t, func(c *config.Config) {
		c.AdminTokenSHA256 = ""
		c.AdminPasswordHash = phc
	})
	if clock != nil {
		env.handler.loginGuard = admin.NewLoginGuardWithClock(clock)
		env.handler.sessions = admin.NewSessionStoreWithClock(clock)
	}
	return env
}

func concurrentLoginStatuses(t *testing.T, env *testEnv, tokens []string, realIP string) ([]int, []error) {
	t.Helper()
	ips := make([]string, len(tokens))
	for i := range ips {
		ips[i] = realIP
	}
	return concurrentLoginStatusesForIPs(t, env, tokens, ips)
}

func concurrentLoginStatusesForIPs(t *testing.T, env *testEnv, tokens, ips []string) ([]int, []error) {
	t.Helper()
	if len(ips) != len(tokens) {
		t.Fatalf("concurrent login ips=%d tokens=%d", len(ips), len(tokens))
	}
	start := make(chan struct{})
	type outcome struct {
		status int
		err    error
	}
	results := make(chan outcome, len(tokens))
	var wg sync.WaitGroup
	for i, token := range tokens {
		payload, err := json.Marshal(map[string]string{"token": token})
		if err != nil {
			t.Fatal(err)
		}
		realIP := ips[i]
		wg.Add(1)
		go func(payload []byte, realIP string) {
			defer wg.Done()
			<-start
			req, err := http.NewRequest(http.MethodPost, env.server.URL+"/api/v1/admin/login", bytes.NewReader(payload))
			if err != nil {
				results <- outcome{err: err}
				return
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Real-IP", realIP)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				results <- outcome{err: err}
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			results <- outcome{status: resp.StatusCode}
		}(payload, realIP)
	}
	close(start)
	wg.Wait()
	close(results)
	statuses := make([]int, 0, len(tokens))
	errs := make([]error, 0)
	for r := range results {
		if r.err != nil {
			errs = append(errs, r.err)
			continue
		}
		statuses = append(statuses, r.status)
	}
	return statuses, errs
}

func TestAdminBearerAuthUsesLoginGuardAndRedactedLogs(t *testing.T) {
	const password = "bearer-guard-password"
	env := adminPHCEnv(t, password, nil)
	ipA := map[string]string{"Authorization": "Bearer wrong-bearer-secret", "X-Real-IP": "203.0.113.81"}
	for i := 0; i < admin.AccountFailureThreshold-1; i++ {
		res := env.apiReq(t, http.MethodGet, "/api/v1/admin/products", nil, "", nil, ipA)
		expectError(t, res.status, res.body, http.StatusUnauthorized, "unauthorized")
	}
	if got := env.handler.loginGuard.ConsecutiveFailures(); got != admin.AccountFailureThreshold-1 {
		t.Errorf("consecutive failures after wrong bearer = %d, want %d", got, admin.AccountFailureThreshold-1)
	}

	// A successful Bearer verification resets the account streak.
	ipB := map[string]string{"Authorization": "Bearer " + password, "X-Real-IP": "203.0.113.82"}
	res := env.apiReq(t, http.MethodGet, "/api/v1/admin/products", nil, "", nil, ipB)
	if res.status != http.StatusOK {
		t.Fatalf("valid bearer status=%d body=%s", res.status, res.body)
	}
	if got := env.handler.loginGuard.ConsecutiveFailures(); got != 0 {
		t.Errorf("consecutive failures after valid bearer = %d, want 0", got)
	}

	// A wrong Bearer from another IP is still allowed below the threshold.
	ipC := map[string]string{"Authorization": "Bearer wrong-bearer-secret", "X-Real-IP": "203.0.113.83"}
	res = env.apiReq(t, http.MethodGet, "/api/v1/admin/products", nil, "", nil, ipC)
	expectError(t, res.status, res.body, http.StatusUnauthorized, "unauthorized")
	if got := env.handler.loginGuard.ConsecutiveFailures(); got != 1 {
		t.Errorf("consecutive failures after reset + one failure = %d, want 1", got)
	}

	logs := env.logs.String()
	for _, plain := range []string{"203.0.113.81", "203.0.113.82", "203.0.113.83", "wrong-bearer-secret", password} {
		if strings.Contains(logs, plain) {
			t.Errorf("logs contain secret/plaintext value %q", plain)
		}
	}
	for _, want := range []string{
		"admin bearer authentication failed",
		"result=invalid_token",
		"client=" + clientLogID("203.0.113.81"),
		"client=" + clientLogID("203.0.113.83"),
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("logs missing %q", want)
		}
	}
}

func TestAdminBearerAuthLockBlocksLoginAndRecovers(t *testing.T) {
	const password = "bearer-lock-password"
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	env := adminPHCEnv(t, password, clock)

	ipA := map[string]string{"Authorization": "Bearer wrong-bearer-secret", "X-Real-IP": "203.0.113.90"}
	for i := 0; i < admin.AccountFailureThreshold; i++ {
		res := env.apiReq(t, http.MethodGet, "/api/v1/admin/products", nil, "", nil, ipA)
		expectError(t, res.status, res.body, http.StatusUnauthorized, "unauthorized")
	}

	// Account lock now applies to Bearer auth and to password login from a new IP.
	ipBWrong := map[string]string{"Authorization": "Bearer wrong-bearer-secret", "X-Real-IP": "203.0.113.91"}
	res := env.apiReq(t, http.MethodGet, "/api/v1/admin/products", nil, "", nil, ipBWrong)
	expectError(t, res.status, res.body, http.StatusTooManyRequests, "rate_limited")
	ra := res.header.Get("Retry-After")
	if n, err := strconv.Atoi(ra); err != nil || n <= 0 || n > int(admin.AccountBackoffBase/time.Second) {
		t.Errorf("locked bearer Retry-After = %q, want 1..%d", ra, int(admin.AccountBackoffBase/time.Second))
	}
	ipB := map[string]string{"Authorization": "Bearer " + password, "X-Real-IP": "203.0.113.91"}
	res = env.apiReq(t, http.MethodGet, "/api/v1/admin/products", nil, "", nil, ipB)
	expectError(t, res.status, res.body, http.StatusTooManyRequests, "rate_limited")
	res, _ = env.loginAdmin(t, password, map[string]string{"X-Real-IP": "203.0.113.91"})
	expectError(t, res.status, res.body, http.StatusTooManyRequests, "rate_limited")

	logs := env.logs.String()
	for _, plain := range []string{"203.0.113.90", "203.0.113.91", "wrong-bearer-secret", password} {
		if strings.Contains(logs, plain) {
			t.Errorf("logs contain secret/plaintext value %q", plain)
		}
	}
	for _, want := range []string{
		"admin bearer authentication blocked",
		"result=rate_limited",
		"retry_after_seconds=",
		"client=" + clientLogID("203.0.113.91"),
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("logs missing %q", want)
		}
	}

	// Backoff expires automatically; login + Bearer both work again.
	now = now.Add(admin.AccountBackoffBase + time.Second)
	res, cookie := env.loginAdmin(t, password, map[string]string{"X-Real-IP": "203.0.113.91"})
	if res.status != http.StatusOK || cookie == nil {
		t.Fatalf("login after bearer lock recovery status=%d body=%s", res.status, res.body)
	}
	if got := env.handler.loginGuard.ConsecutiveFailures(); got != 0 {
		t.Errorf("consecutive failures after recovery login = %d, want 0", got)
	}
	res = env.apiReq(t, http.MethodGet, "/api/v1/admin/products", nil, "", nil, ipB)
	if res.status != http.StatusOK {
		t.Fatalf("valid bearer after lock recovery status=%d body=%s", res.status, res.body)
	}
}

func TestAdminLoginConcurrentRateLimitReservations(t *testing.T) {
	const password = "concurrent-login-password"
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	env := adminPHCEnv(t, password, func() time.Time { return now })

	tokens := make([]string, 40)
	for i := range tokens {
		tokens[i] = "wrong-password"
	}
	statuses, errs := concurrentLoginStatuses(t, env, tokens, "203.0.113.120")
	if len(errs) != 0 {
		t.Fatalf("concurrent login request errors: %v", errs)
	}
	counts := map[int]int{}
	for _, status := range statuses {
		counts[status]++
	}
	if counts[http.StatusUnauthorized] > admin.MaxLoginFailures {
		t.Errorf("concurrent 401 count = %d, exceeds per-IP limit %d", counts[http.StatusUnauthorized], admin.MaxLoginFailures)
	}
	if counts[http.StatusUnauthorized] == 0 {
		t.Errorf("expected at least one 401 among %v", counts)
	}
	if counts[http.StatusUnauthorized]+counts[http.StatusTooManyRequests] != len(tokens) {
		t.Errorf("unexpected statuses: %v", counts)
	}
	if env.handler.loginGuard.InFlight() != 0 {
		t.Errorf("in-flight reservations leaked: %d", env.handler.loginGuard.InFlight())
	}
	if got := env.handler.loginGuard.ConsecutiveFailures(); got > admin.AccountFailureThreshold {
		t.Errorf("consecutive failures = %d, exceeds threshold %d", got, admin.AccountFailureThreshold)
	} else if got == admin.AccountFailureThreshold {
		blocked, retry := env.handler.loginGuard.Check("203.0.113.121")
		if !blocked || retry <= 0 || retry > admin.AccountBackoffBase {
			t.Errorf("account lock check after concurrent failures = %v, %v; want <= %v", blocked, retry, admin.AccountBackoffBase)
		}
	}
}

func TestAdminLoginConcurrentCorrectPasswordNotBlocked(t *testing.T) {
	const password = "concurrent-correct-password"
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	env := adminPHCEnv(t, password, func() time.Time { return now })

	tokens := []string{password}
	for i := 0; i < admin.AccountFailureThreshold-1; i++ {
		tokens = append(tokens, "wrong-password")
	}
	// Use one IP per request so the per-IP in-flight cap does not mask the
	// shared atomic account-budget behaviour being tested here.
	ips := make([]string, len(tokens))
	for i := range ips {
		ips[i] = "203.0.113." + strconv.Itoa(130+i)
	}
	statuses, errs := concurrentLoginStatusesForIPs(t, env, tokens, ips)
	if len(errs) != 0 {
		t.Fatalf("concurrent login request errors: %v", errs)
	}
	counts := map[int]int{}
	for _, status := range statuses {
		counts[status]++
	}
	if counts[http.StatusOK] != 1 {
		t.Errorf("concurrent correct login statuses = %v, want exactly one 200", counts)
	}
	if counts[http.StatusUnauthorized] != admin.AccountFailureThreshold-1 {
		t.Errorf("concurrent wrong login statuses = %v, want %d 401s", counts, admin.AccountFailureThreshold-1)
	}
	if counts[http.StatusTooManyRequests] != 0 {
		t.Errorf("concurrent requests unexpectedly rate limited: %v", counts)
	}
	if env.handler.loginGuard.InFlight() != 0 {
		t.Errorf("in-flight reservations leaked: %d", env.handler.loginGuard.InFlight())
	}
	if got := env.handler.loginGuard.ConsecutiveFailures(); got >= admin.AccountFailureThreshold {
		t.Errorf("consecutive failures = %d, reached lock threshold despite concurrent success", got)
	}
}

func TestAdminAuthCapacityBusyResponseAndThrottledLogs(t *testing.T) {
	const password = "busy-capacity-password"
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	env := adminPHCEnv(t, password, func() time.Time { return now })
	env.svc.setNow(func() time.Time { return now })

	const ip = "203.0.113.150"
	headers := map[string]string{"X-Real-IP": ip}
	held := make([]admin.LoginAttempt, 0, admin.MaxInFlightPerIP)
	for i := 0; i < admin.MaxInFlightPerIP; i++ {
		att, ok, retry, reason := env.handler.loginGuard.BeginWithReason(ip)
		if !ok || retry != 0 || reason != admin.LoginBlockNone {
			t.Fatalf("held Begin %d = ok:%v retry:%v reason:%q", i, ok, retry, reason)
		}
		held = append(held, att)
	}
	if got := env.handler.loginGuard.InFlightForIP(ip); got != admin.MaxInFlightPerIP {
		t.Fatalf("InFlightForIP = %d, want %d", got, admin.MaxInFlightPerIP)
	}

	checkBusy := func(t *testing.T, status int, body []byte, h http.Header, wantConcurrent bool) {
		t.Helper()
		expectError(t, status, body, http.StatusTooManyRequests, "rate_limited")
		var apiBody struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal(body, &apiBody); err != nil {
			t.Fatalf("decode busy error: %v", err)
		}
		if wantConcurrent && (!strings.Contains(apiBody.Message, "concurrent") || strings.Contains(apiBody.Message, "failed login")) {
			t.Errorf("busy message = %q, want concurrent/busy wording without failed-login wording", apiBody.Message)
		}
		if ra := h.Get("Retry-After"); ra != "1" {
			t.Errorf("busy Retry-After = %q, want 1", ra)
		}
	}

	// Repeated capacity rejections for login from the same IP are busy (not
	// failed-login) and log at most one warning per throttle interval.
	for i := 0; i < 5; i++ {
		res, _ := env.loginAdmin(t, password, headers)
		checkBusy(t, res.status, res.body, res.header, true)
	}
	// Bearer verification uses the same per-IP cap and busy semantics.
	bearerHeaders := map[string]string{"Authorization": "Bearer " + password, "X-Real-IP": ip}
	for i := 0; i < 5; i++ {
		res := env.apiReq(t, http.MethodGet, "/api/v1/admin/products", nil, "", nil, bearerHeaders)
		checkBusy(t, res.status, res.body, res.header, true)
	}
	if got := env.handler.loginGuard.ConsecutiveFailures(); got != 0 {
		t.Errorf("capacity busy rejections recorded %d failures", got)
	}
	if got := env.handler.loginGuard.InFlightForIP(ip); got != admin.MaxInFlightPerIP {
		t.Errorf("busy rejections changed InFlightForIP to %d", got)
	}

	logs := env.logs.String()
	if got := strings.Count(logs, "admin login busy"); got != 1 {
		t.Errorf("admin login busy warnings = %d, want 1 within throttle interval", got)
	}
	if got := strings.Count(logs, "admin bearer authentication busy"); got != 1 {
		t.Errorf("bearer busy warnings = %d, want 1 within throttle interval", got)
	}
	for _, want := range []string{
		"result=busy",
		"in_flight=2",
		"retry_after_seconds=1",
		"client=" + clientLogID(ip),
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("busy logs missing %q", want)
		}
	}
	if strings.Contains(logs, ip) {
		t.Errorf("busy logs contain plaintext IP %s", ip)
	}

	// After the throttle interval, a new saturated rejection logs once again.
	now = now.Add(adminBlockedLogInterval + time.Second)
	res, _ := env.loginAdmin(t, password, headers)
	checkBusy(t, res.status, res.body, res.header, true)
	if got := strings.Count(env.logs.String(), "admin login busy"); got != 2 {
		t.Errorf("admin login busy warnings after interval = %d, want 2", got)
	}

	for _, att := range held {
		env.handler.loginGuard.Cancel(att)
	}
	if got := env.handler.loginGuard.InFlight(); got != 0 {
		t.Fatalf("in-flight reservations after Cancel = %d", got)
	}
	res, cookie := env.loginAdmin(t, password, headers)
	if res.status != http.StatusOK || cookie == nil {
		t.Fatalf("login after capacity release status=%d body=%s", res.status, res.body)
	}
	res = env.apiReq(t, http.MethodGet, "/api/v1/admin/products", nil, "", nil, bearerHeaders)
	if res.status != http.StatusOK {
		t.Fatalf("bearer after capacity release status=%d body=%s", res.status, res.body)
	}
}

func rawSlowLoginConnWithConnection(t *testing.T, env *testEnv, ip, connection string) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", env.server.Listener.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatalf("dial raw login connection: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	host := strings.TrimPrefix(env.server.URL, "http://")
	headers := "POST /api/v1/admin/login HTTP/1.1\r\n" +
		"Host: " + host + "\r\n" +
		"Content-Type: application/json\r\n" +
		"Content-Length: 100\r\n"
	if connection != "" {
		headers += "Connection: " + connection + "\r\n"
	}
	headers += "X-Real-IP: " + ip + "\r\n\r\n"
	if _, err := io.WriteString(conn, headers); err != nil {
		t.Fatalf("write slow login headers: %v", err)
	}
	return conn
}

func rawSlowLoginConn(t *testing.T, env *testEnv, ip string) net.Conn {
	t.Helper()
	return rawSlowLoginConnWithConnection(t, env, ip, "close")
}

func TestAdminLoginSlowBodyDoesNotHoldReservations(t *testing.T) {
	const password = "slow-body-password"
	env := adminPHCEnv(t, password, nil)
	conns := make([]net.Conn, 0, admin.AccountFailureThreshold)
	for i := 0; i < admin.AccountFailureThreshold; i++ {
		conns = append(conns, rawSlowLoginConn(t, env, "203.0.113.200"))
	}
	// Let the server read the headers and block waiting for the stalled body.
	time.Sleep(100 * time.Millisecond)
	if got := env.handler.loginGuard.InFlight(); got != 0 {
		t.Fatalf("slow login bodies reserved %d in-flight slots, want 0", got)
	}

	// Correct login and Bearer verification succeed from other IPs and even
	// from the same IP while all slow bodies are still pending.
	res, cookie := env.loginAdmin(t, password, map[string]string{"X-Real-IP": "203.0.113.201"})
	if res.status != http.StatusOK || cookie == nil {
		t.Fatalf("concurrent login while slow bodies hang status=%d body=%s", res.status, res.body)
	}
	res = env.apiReq(t, http.MethodGet, "/api/v1/admin/products", nil, "", nil, map[string]string{
		"Authorization": "Bearer " + password, "X-Real-IP": "203.0.113.202",
	})
	if res.status != http.StatusOK {
		t.Fatalf("concurrent bearer while slow bodies hang status=%d body=%s", res.status, res.body)
	}
	res, cookie = env.loginAdmin(t, password, map[string]string{"X-Real-IP": "203.0.113.200"})
	if res.status != http.StatusOK || cookie == nil {
		t.Fatalf("same-IP login while slow bodies hang status=%d body=%s", res.status, res.body)
	}
	if got := env.handler.loginGuard.InFlightForIP("203.0.113.200"); got != 0 {
		t.Fatalf("same-IP in-flight = %d while slow bodies hang, want 0", got)
	}
	if got := env.handler.loginGuard.ConsecutiveFailures(); got != 0 {
		t.Fatalf("slow login bodies recorded %d failures, want 0", got)
	}

	for _, conn := range conns {
		_ = conn.Close()
	}
	deadline := time.Now().Add(2 * time.Second)
	for env.handler.loginGuard.InFlight() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("in-flight reservations did not return to zero after closing slow connections")
		}
		time.Sleep(10 * time.Millisecond)
	}
	res, cookie = env.loginAdmin(t, password, map[string]string{"X-Real-IP": "203.0.113.201"})
	if res.status != http.StatusOK || cookie == nil {
		t.Fatalf("login after closing slow connections status=%d body=%s", res.status, res.body)
	}
}

func TestAdminLoginSlowBodyReadDeadline(t *testing.T) {
	const password = "slow-read-deadline-password"
	env := adminPHCEnv(t, password, nil)
	env.handler.loginBodyReadTimeout = 150 * time.Millisecond
	conn := rawSlowLoginConn(t, env, "203.0.113.210")
	if err := conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatalf("set client read deadline: %v", err)
	}
	start := time.Now()
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodPost})
	if err != nil {
		t.Fatalf("read timeout response: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("slow-body timeout status=%d body=%s, want 400", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "invalid_request") || !strings.Contains(string(body), "request body read timed out") {
		t.Errorf("slow-body timeout body = %s, want invalid_request/request body read timed out", body)
	}
	for _, leak := range []string{"127.0.0.1", "read tcp", "->", "i/o timeout"} {
		if strings.Contains(string(body), leak) {
			t.Errorf("slow-body timeout body leaks network detail %q: %s", leak, body)
		}
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("slow-body timeout took %v, want bounded by configured 150ms deadline", elapsed)
	}
	if got := env.handler.loginGuard.InFlight(); got != 0 {
		t.Errorf("in-flight reservations after body read timeout = %d", got)
	}
	if got := env.handler.loginGuard.ConsecutiveFailures(); got != 0 {
		t.Errorf("slow-body timeout recorded %d failures", got)
	}
	logs := env.logs.String()
	for _, want := range []string{"request body read failed", "reason=timeout", "path=/api/v1/admin/login"} {
		if !strings.Contains(logs, want) {
			t.Errorf("slow-body timeout logs missing %q: %s", want, logs)
		}
	}
	for _, leak := range []string{"127.0.0.1", "read tcp", "->", "203.0.113.210", password} {
		if strings.Contains(logs, leak) {
			t.Errorf("slow-body timeout logs leak %q: %s", leak, logs)
		}
	}
	res, cookie := env.loginAdmin(t, password, map[string]string{"X-Real-IP": "203.0.113.211"})
	if res.status != http.StatusOK || cookie == nil {
		t.Fatalf("login after slow-body timeout status=%d body=%s", res.status, res.body)
	}
}

func TestAdminLoginSlowBodyKeepAliveTimeoutClosesConnection(t *testing.T) {
	const password = "keepalive-slow-body-password"
	env := adminPHCEnv(t, password, nil)
	env.handler.loginBodyReadTimeout = 200 * time.Millisecond
	conn := rawSlowLoginConnWithConnection(t, env, "203.0.113.220", "keep-alive")
	if err := conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatalf("set client read deadline: %v", err)
	}
	start := time.Now()
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodPost})
	if err != nil {
		t.Fatalf("keep-alive slow-body timeout response: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read keep-alive timeout response body: %v", err)
	}
	elapsed := time.Since(start)
	if elapsed > 2*time.Second {
		t.Errorf("keep-alive slow-body timeout took %v, want bounded by configured 200ms deadline", elapsed)
	}
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("keep-alive timeout status=%d body=%s, want 400", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "invalid_request") || !strings.Contains(string(body), "request body read timed out") {
		t.Errorf("keep-alive timeout body = %s, want invalid_request/request body read timed out", body)
	}
	for _, leak := range []string{"127.0.0.1", "read tcp", "->", "i/o timeout"} {
		if strings.Contains(string(body), leak) {
			t.Errorf("keep-alive timeout body leaks network detail %q: %s", leak, body)
		}
	}
	if !resp.Close && !strings.EqualFold(resp.Header.Get("Connection"), "close") {
		// If the server did not set Connection: close, it must at least actually
		// close the connection rather than remaining blocked draining the body.
		_ = conn.SetReadDeadline(time.Now().Add(time.Second))
		var buf [1]byte
		if n, rerr := conn.Read(buf[:]); n > 0 || rerr == nil {
			t.Errorf("keep-alive slow-body connection remained open (n=%d err=%v)", n, rerr)
		} else if ne, ok := rerr.(net.Error); ok && ne.Timeout() {
			t.Errorf("keep-alive slow-body connection still hung after response: %v", rerr)
		}
	}
	if got := env.handler.loginGuard.InFlight(); got != 0 {
		t.Errorf("in-flight reservations after keep-alive timeout = %d", got)
	}
	if got := env.handler.loginGuard.ConsecutiveFailures(); got != 0 {
		t.Errorf("keep-alive timeout recorded %d failures", got)
	}
	res, cookie := env.loginAdmin(t, password, map[string]string{"X-Real-IP": "203.0.113.221"})
	if res.status != http.StatusOK || cookie == nil {
		t.Fatalf("login after keep-alive timeout status=%d body=%s", res.status, res.body)
	}
	logs := env.logs.String()
	for _, want := range []string{"request body read failed", "reason=timeout", "path=/api/v1/admin/login"} {
		if !strings.Contains(logs, want) {
			t.Errorf("keep-alive timeout logs missing %q: %s", want, logs)
		}
	}
	for _, leak := range []string{"127.0.0.1", "read tcp", "->", "203.0.113.220", password} {
		if strings.Contains(logs, leak) {
			t.Errorf("keep-alive timeout logs leak %q: %s", leak, logs)
		}
	}
}

func TestAdminAccessLogsHashAdminClientIP(t *testing.T) {
	env := adminEnv(t, nil)
	const clientIP = "203.0.113.88"
	res, cookie := env.loginAdmin(t, testAdminToken, map[string]string{"X-Real-IP": clientIP})
	if res.status != http.StatusOK || cookie == nil {
		t.Fatalf("login status=%d body=%s", res.status, res.body)
	}
	res = env.apiJSON(t, http.MethodGet, "/api/v1/admin/session", nil, []*http.Cookie{cookie})
	if res.status != http.StatusOK {
		t.Fatalf("session status=%d body=%s", res.status, res.body)
	}
	res = env.apiJSON(t, http.MethodGet, "/api/v1/health", nil, nil)
	if res.status != http.StatusOK {
		t.Fatalf("health status=%d", res.status)
	}

	logs := env.logs.String()
	var adminLine, healthLine string
	for _, line := range strings.Split(logs, "\n") {
		if !strings.Contains(line, "msg=request") {
			continue
		}
		if strings.Contains(line, "path=/api/v1/admin/login") {
			adminLine = line
		}
		if strings.Contains(line, "path=/api/v1/health") {
			healthLine = line
		}
	}
	if adminLine == "" {
		t.Fatal("missing admin request access log line")
	}
	wantClient := "client=" + clientLogID(clientIP)
	if !strings.Contains(adminLine, wantClient) {
		t.Errorf("admin access log missing hashed client %q: %s", wantClient, adminLine)
	}
	if strings.Contains(adminLine, "remote=") || strings.Contains(adminLine, clientIP) {
		t.Errorf("admin access log exposes remote/plaintext IP: %s", adminLine)
	}
	if healthLine == "" {
		t.Fatal("missing health request access log line")
	}
	wantHealthClient := "client=" + clientLogID("127.0.0.1")
	if !strings.Contains(healthLine, wantHealthClient) {
		t.Errorf("non-static access log should use hashed client field %q: %s", wantHealthClient, healthLine)
	}
	if strings.Contains(healthLine, "remote=") || strings.Contains(healthLine, "127.0.0.1") {
		t.Errorf("non-static access log exposes plaintext remote address: %s", healthLine)
	}
}

// TestAdminAuthOrderBeforeMethodCheck locks the PR-6 admin routing order:
// authentication (and cookie Origin/CSRF checks for unsafe methods) runs before
// route/method dispatch, so unauthenticated callers get 401 for every method
// and path (no 405/404 fingerprint), while authenticated callers still get
// 405 + Allow for wrong methods and 404 for unknown endpoints. Admin-disabled
// servers keep returning 503 before authentication.
func TestAdminAuthOrderBeforeMethodCheck(t *testing.T) {
	env := adminEnv(t, nil)
	bearer := map[string]string{"Authorization": "Bearer " + testAdminToken}
	cookie, _ := adminLoginWithCSRF(t, env, testAdminToken, nil)

	unauth := []struct {
		method, path string
	}{
		{http.MethodGet, "/api/v1/admin/products"},
		{http.MethodPut, "/api/v1/admin/products"},
		{http.MethodDelete, "/api/v1/admin/products"},
		{http.MethodPost, "/api/v1/admin/products"},
		{http.MethodGet, "/api/v1/admin/products/mytoken/releases"},
		{http.MethodPost, "/api/v1/admin/products/mytoken/releases"},
		{http.MethodGet, "/api/v1/admin/products/mytoken/profile"},
		{http.MethodPut, "/api/v1/admin/products/mytoken/profile"},
		{http.MethodGet, "/api/v1/admin/products/mytoken/icon"},
		{http.MethodPost, "/api/v1/admin/products/mytoken/rollback"},
		{http.MethodGet, "/api/v1/admin/products/mytoken/rollback"},
		{http.MethodGet, "/api/v1/admin/products/mytoken/publish"},
		{http.MethodDelete, "/api/v1/admin/products/mytoken/releases/mac/stable/1.0.0"},
		{http.MethodGet, "/api/v1/admin/products/mytoken/token/rotate"},
		{http.MethodPost, "/api/v1/admin/products/mytoken/retention"},
		{http.MethodPost, "/api/v1/admin/products/mytoken/storage"},
		{http.MethodGet, "/api/v1/admin/products/mytoken/cleanup"},
		{http.MethodPut, "/api/v1/admin/products/mytoken/sweep"},
		{http.MethodPost, "/api/v1/admin/products/mytoken/analytics"},
		{http.MethodGet, "/api/v1/admin/products/mytoken/unknown"},
		{http.MethodGet, "/api/v1/admin/unknown"},
		{http.MethodDelete, "/api/v1/admin/unknown"},
		{http.MethodGet, "/api/v1/admin/session"},
		{http.MethodPost, "/api/v1/admin/session"},
		{http.MethodDelete, "/api/v1/admin/session"},
	}
	for _, tc := range unauth {
		res := env.apiReq(t, tc.method, tc.path, nil, "", nil, nil)
		expectError(t, res.status, res.body, http.StatusUnauthorized, "unauthorized")
		if allow := res.header.Get("Allow"); allow != "" {
			t.Errorf("unauthenticated %s %s unexpectedly returned Allow %q", tc.method, tc.path, allow)
		}
	}

	// Logout is the second documented exception (alongside login): POST is
	// public/idempotent and other methods hit the method check first (405 +
	// Allow: POST, no 401/503/CSRF and no Set-Cookie).
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodHead, http.MethodOptions} {
		res := env.apiReq(t, method, "/api/v1/admin/logout", nil, "", nil, nil)
		if method == http.MethodHead {
			if res.status != http.StatusMethodNotAllowed {
				t.Errorf("unauthenticated HEAD logout status=%d, want 405", res.status)
			}
		} else {
			expectError(t, res.status, res.body, http.StatusMethodNotAllowed, "method_not_allowed")
		}
		if allow := res.header.Get("Allow"); allow != "POST" {
			t.Errorf("unauthenticated %s logout Allow = %q, want POST", method, allow)
		}
		if sc := res.header.Values("Set-Cookie"); len(sc) != 0 {
			t.Errorf("unauthenticated %s logout set cookies: %v", method, sc)
		}
	}
	idempotentLogout := env.apiReq(t, http.MethodPost, "/api/v1/admin/logout", nil, "", nil, nil)
	if idempotentLogout.status != http.StatusNoContent {
		t.Errorf("no-session POST logout status=%d body=%s, want 204", idempotentLogout.status, idempotentLogout.body)
	}
	if sc := idempotentLogout.header.Values("Set-Cookie"); len(sc) != 0 {
		t.Errorf("no-session POST logout unexpectedly set cookies: %v", sc)
	}
	cookieWrongLogout := doReq(t, http.MethodPut, env.server.URL+"/api/v1/admin/logout", nil, nil, []*http.Cookie{cookie}, true)
	expectError(t, cookieWrongLogout.status, cookieWrongLogout.body, http.StatusMethodNotAllowed, "method_not_allowed")
	if allow := cookieWrongLogout.header.Get("Allow"); allow != "POST" {
		t.Errorf("cookie wrong-method logout Allow = %q, want POST", allow)
	}
	if len(cookieWrongLogout.header.Values("Set-Cookie")) != 0 {
		t.Error("cookie wrong-method logout must not clear the session cookie")
	}
	if still := env.apiReq(t, http.MethodGet, "/api/v1/admin/session", nil, "", []*http.Cookie{cookie}, nil); still.status != http.StatusOK {
		t.Errorf("cookie session lost after rejected logout: status=%d body=%s", still.status, still.body)
	}

	// Authenticated Bearer wrong methods still get 405 + Allow; right methods
	// and unknown paths keep their normal semantics.
	for _, tc := range []struct{ method, path, allow string }{
		{http.MethodPut, "/api/v1/admin/products", "GET, POST"},
		{http.MethodGet, "/api/v1/admin/products/mytoken/profile", "PUT"},
		{http.MethodPost, "/api/v1/admin/products/mytoken/releases", "GET"},
		{http.MethodPut, "/api/v1/admin/products/mytoken/cleanup", "POST"},
		{http.MethodGet, "/api/v1/admin/products/mytoken/publish", "POST"},
		{http.MethodPut, "/api/v1/admin/products/mytoken/analytics", "GET"},
		{http.MethodPost, "/api/v1/admin/session", "GET"},
	} {
		res := env.apiReq(t, tc.method, tc.path, nil, "", nil, bearer)
		expectError(t, res.status, res.body, http.StatusMethodNotAllowed, "method_not_allowed")
		if allow := res.header.Get("Allow"); allow != tc.allow {
			t.Errorf("authenticated %s %s Allow = %q, want %q", tc.method, tc.path, allow, tc.allow)
		}
	}
	for _, path := range []string{"/api/v1/admin/products/mytoken/unknown", "/api/v1/admin/unknown"} {
		res := env.apiReq(t, http.MethodGet, path, nil, "", nil, bearer)
		expectError(t, res.status, res.body, http.StatusNotFound, "not_found")
	}

	// Cookie-authenticated wrong unsafe method preserves PR-3 CSRF/Origin
	// protection before the method check: missing CSRF/Origin is 403, valid
	// Origin+CSRF reaches 405 + Allow (auto-added by apiReq).
	noCSRF := doReq(t, http.MethodPut, env.server.URL+"/api/v1/admin/products", nil, nil, []*http.Cookie{cookie}, true)
	expectError(t, noCSRF.status, noCSRF.body, http.StatusForbidden, "csrf_origin_mismatch")
	withCSRF := env.apiJSON(t, http.MethodPut, "/api/v1/admin/products", nil, []*http.Cookie{cookie})
	expectError(t, withCSRF.status, withCSRF.body, http.StatusMethodNotAllowed, "method_not_allowed")
	if allow := withCSRF.header.Get("Allow"); allow != "GET, POST" {
		t.Errorf("cookie wrong method Allow = %q, want GET, POST", allow)
	}

	// Admin not configured: requireAdminConfigured still runs first, so even
	// wrong methods return 503 admin_not_configured rather than 401/405.
	noAdmin := newTestEnv(t, nil)
	for _, tc := range []struct{ method, path string }{
		{http.MethodDelete, "/api/v1/admin/products"},
		{http.MethodPost, "/api/v1/admin/session"},
		{http.MethodGet, "/api/v1/admin/unknown"},
		{http.MethodPost, "/api/v1/admin/logout"},
	} {
		res := noAdmin.apiReq(t, tc.method, tc.path, nil, "", nil, nil)
		expectError(t, res.status, res.body, http.StatusServiceUnavailable, "admin_not_configured")
	}
	// Logout wrong methods keep the method-first 405 even when unconfigured.
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		res := noAdmin.apiReq(t, method, "/api/v1/admin/logout", nil, "", nil, nil)
		expectError(t, res.status, res.body, http.StatusMethodNotAllowed, "method_not_allowed")
		if allow := res.header.Get("Allow"); allow != "POST" {
			t.Errorf("unconfigured %s logout Allow = %q, want POST", method, allow)
		}
	}
}
