package publish

import (
	"encoding/json"
	"net/http"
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
		{"too long", strings.Repeat("a", maxVersionLength+1), ""},
		{"max length", strings.Repeat("a", maxVersionLength), strings.Repeat("a", maxVersionLength)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sanitizeVersion(tc.in); got != tc.want {
				t.Errorf("sanitizeVersion(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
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

	// The version stays behind admin authentication: unauthenticated and
	// wrong-method responses never echo it.
	res = env.apiJSON(t, http.MethodGet, "/api/v1/admin/session", nil, nil)
	expectError(t, res.status, res.body, http.StatusUnauthorized, "unauthorized")
	if strings.Contains(string(res.body), "0.2.4") {
		t.Errorf("unauthenticated session response leaked version: %s", res.body)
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
