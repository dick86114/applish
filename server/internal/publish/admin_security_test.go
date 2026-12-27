package publish

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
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

	// Logout with no session remains idempotent.
	res = env.apiJSON(t, http.MethodPost, "/api/v1/admin/logout", nil, nil)
	if res.status != http.StatusNoContent {
		t.Errorf("idempotent logout status=%d", res.status)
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
		MemoryKiB: 8, Iterations: 1, Parallelism: 1, SaltLength: 8, KeyLength: 16,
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
