package publish

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestSanitizeVersion(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"release", "0.2.4", "0.2.4"},
		{"trimmed", "  0.2.4\n", "0.2.4"},
		{"prerelease", "0.2.4-rc.1", "0.2.4-rc.1"},
		{"dev default", "dev", "dev"},
		{"ci build", "ci-abc1234", "ci-abc1234"},
		{"leading v", "v0.2.4-1-gabc+dirty", "v0.2.4-1-gabc+dirty"},
		{"empty", "", ""},
		{"spaces only", "   ", ""},
		{"space inside", "0.2.4 test", ""},
		{"html", `0.2.4"><script>`, ""},
		{"newline", "0.2.4\nversion", ""},
		{"too long", strings.Repeat("a", 65), ""},
		{"max length", strings.Repeat("a", 64), strings.Repeat("a", 64)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sanitizeVersion(tc.in); got != tc.want {
				t.Errorf("sanitizeVersion(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestVersionLengthLimitIsFixedAt64(t *testing.T) {
	if maxVersionLength != 64 {
		t.Fatalf("maxVersionLength = %d, want 64", maxVersionLength)
	}
	if got := sanitizeVersion(strings.Repeat("a", 64)); got != strings.Repeat("a", 64) {
		t.Errorf("sanitizeVersion(64 chars) = %q, want the same 64 chars", got)
	}
	if got := sanitizeVersion(strings.Repeat("a", 65)); got != "" {
		t.Errorf("sanitizeVersion(65 chars) = %q, want empty", got)
	}
}

// TestVersionAllowlistMatchesAdminWebFormatter locks the server-side length
// cap and the admin-web formatter's literal regexes so the two sides cannot
// drift (the Dockerfile only checks the character set, not length).
func TestVersionAllowlistMatchesAdminWebFormatter(t *testing.T) {
	data, err := os.ReadFile("../../../admin-web/src/lib/format.ts")
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{
		"const RUNTIME_VERSION_RE = /^[A-Za-z0-9._+-]{1,64}$/;",
		`const SEMVER_ISH_RE = /^\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$/;`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("admin-web/src/lib/format.ts missing %q", want)
		}
	}
	if maxVersionLength != 64 {
		t.Errorf("maxVersionLength = %d, want frontend {1,64} bound 64", maxVersionLength)
	}
}

func decodeSessionBody(t *testing.T, body []byte) (sessionResponse, map[string]any) {
	t.Helper()
	var sr sessionResponse
	if err := json.Unmarshal(body, &sr); err != nil {
		t.Fatalf("decode session body %s: %v", body, err)
	}
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatalf("decode session raw body %s: %v", body, err)
	}
	return sr, raw
}

func TestAdminSessionReportsRuntimeVersion(t *testing.T) {
	env := adminEnv(t, nil)
	env.handler.SetVersion("0.2.4")
	cookie := env.mustLogin(t)

	// Cookie session: version is included alongside the existing fields.
	res := env.apiJSON(t, http.MethodGet, "/api/v1/admin/session", nil, []*http.Cookie{cookie})
	if res.status != http.StatusOK {
		t.Fatalf("session status=%d body=%s", res.status, res.body)
	}
	sr, raw := decodeSessionBody(t, res.body)
	if !sr.Authenticated {
		t.Error("authenticated = false")
	}
	if sr.Version != "0.2.4" {
		t.Errorf("version = %q, want 0.2.4", sr.Version)
	}
	if raw["version"] != "0.2.4" {
		t.Errorf("raw version = %#v, want string 0.2.4", raw["version"])
	}
	// No sensitive values or unexpected fields are added to the session body.
	wantKeys := map[string]bool{
		"authenticated": true,
		"expiresAt":     true,
		"csrfToken":     true,
		"version":       true,
	}
	for key := range raw {
		if !wantKeys[key] {
			t.Errorf("unexpected session field %q", key)
		}
	}
	for _, secret := range []string{testAdminToken, testTokenMyToken, cookie.Value} {
		if strings.Contains(string(res.body), secret) {
			t.Errorf("session body leaked secret %q: %s", secret, res.body)
		}
	}
	if cc := res.header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("session Cache-Control = %q, want no-store", cc)
	}

	// Bearer-only auth returns the same version without minting a CSRF token.
	res = env.apiReq(t, http.MethodGet, "/api/v1/admin/session", nil, "", nil, map[string]string{"Authorization": "Bearer " + testAdminToken})
	if res.status != http.StatusOK {
		t.Fatalf("bearer session status=%d body=%s", res.status, res.body)
	}
	sr, _ = decodeSessionBody(t, res.body)
	if sr.Version != "0.2.4" {
		t.Errorf("bearer session version = %q, want 0.2.4", sr.Version)
	}
	if sr.CSRFToken != "" {
		t.Errorf("bearer session must not mint a cookie-bound CSRF token: %q", sr.CSRFToken)
	}

	// The version stays behind admin authentication: unauthenticated,
	// authenticated wrong-method (405) and cookie CSRF failure (403) responses
	// never echo it and keep Cache-Control: no-store.
	res = env.apiJSON(t, http.MethodGet, "/api/v1/admin/session", nil, nil)
	expectError(t, res.status, res.body, http.StatusUnauthorized, "unauthorized")
	if strings.Contains(string(res.body), "0.2.4") || strings.Contains(string(res.body), `"version"`) {
		t.Errorf("unauthenticated session response leaked version: %s", res.body)
	}

	// Authenticated cookie session with a non-GET method passes CSRF only
	// because apiReq supplies Origin + X-CSRF-Token, then hits 405.
	res = env.apiReq(t, http.MethodPost, "/api/v1/admin/session", nil, "", []*http.Cookie{cookie}, nil)
	expectError(t, res.status, res.body, http.StatusMethodNotAllowed, "method_not_allowed")
	if strings.Contains(string(res.body), "0.2.4") || strings.Contains(string(res.body), `"version"`) {
		t.Errorf("authenticated 405 session response leaked version: %s", res.body)
	}
	if cc := res.header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("authenticated 405 session Cache-Control = %q, want no-store", cc)
	}

	// Cookie session unsafe method without Origin/X-CSRF-Token is rejected
	// with 403 before the method check; the error body must not echo version.
	res = doReq(t, http.MethodPost, env.server.URL+"/api/v1/admin/session", nil, nil, []*http.Cookie{cookie}, true)
	expectError(t, res.status, res.body, http.StatusForbidden, "csrf_origin_mismatch")
	if strings.Contains(string(res.body), "0.2.4") || strings.Contains(string(res.body), `"version"`) {
		t.Errorf("authenticated 403 session response leaked version: %s", res.body)
	}
	if cc := res.header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("authenticated 403 session Cache-Control = %q, want no-store", cc)
	}
}

func TestAdminSessionVersionOmittedWhenUnsetOrInvalid(t *testing.T) {
	cases := []struct {
		name  string
		set   bool
		value string
	}{
		{"handler unset", false, ""},
		{"empty", true, ""},
		{"invalid characters", true, "0.2.4<script>"},
		{"too long", true, strings.Repeat("9", maxVersionLength+1)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := adminEnv(t, nil)
			if tc.set {
				env.handler.SetVersion(tc.value)
			}
			cookie := env.mustLogin(t)
			res := env.apiJSON(t, http.MethodGet, "/api/v1/admin/session", nil, []*http.Cookie{cookie})
			if res.status != http.StatusOK {
				t.Fatalf("session status=%d body=%s", res.status, res.body)
			}
			sr, raw := decodeSessionBody(t, res.body)
			if sr.Version != "" {
				t.Errorf("version = %q, want empty", sr.Version)
			}
			if _, ok := raw["version"]; ok {
				t.Errorf("session body should omit version when unset/invalid: %s", res.body)
			}
			if !sr.Authenticated || sr.CSRFToken == "" || sr.ExpiresAt == "" {
				t.Errorf("existing session fields must remain intact: %+v", sr)
			}
		})
	}
}

func TestVersionNotExposedOnPublicHealth(t *testing.T) {
	env := adminEnv(t, nil)
	env.handler.SetVersion("0.2.4")

	status, _, body := env.get("/api/v1/health")
	if status != http.StatusOK {
		t.Fatalf("health status=%d body=%s", status, body)
	}
	var got map[string]string
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("health body not JSON: %v", err)
	}
	if len(got) != 1 || got["status"] != "ok" {
		t.Errorf("health body = %v, want only status=ok", got)
	}
	if strings.Contains(string(body), "0.2.4") {
		t.Errorf("public health response leaked version: %s", body)
	}
}
