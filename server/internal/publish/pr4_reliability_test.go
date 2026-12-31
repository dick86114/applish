package publish

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/dick86114/applish/server/internal/config"
)

func TestInternalErrorResponseIsFixedAndLogged(t *testing.T) {
	env := adminEnv(t, nil)
	now := time.Date(2026, 12, 24, 2, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return now })

	data := []byte("payload 1")
	m := macManifest("6.6.0", assetFor("arm64", "MyToken-6.6.0-arm64.dmg", data))
	if status, _, body := publishFiles(t, env, testTokenMyToken, m, data); status != http.StatusCreated {
		t.Fatalf("publish setup status=%d body=%s", status, body)
	}
	versionPath := filepath.Join(env.cfg.DataDir, "manifests", "mytoken", "mac", "stable", "versions", "6.6.0.json")
	if err := os.WriteFile(versionPath, []byte("{corrupt manifest"), 0o644); err != nil {
		t.Fatal(err)
	}

	res := env.apiReq(t, http.MethodGet, "/api/v1/admin/products/mytoken/releases/mac/stable/6.6.0", nil, "", nil, map[string]string{
		"Authorization": "Bearer " + testAdminToken,
	})
	expectError(t, res.status, res.body, http.StatusInternalServerError, "internal_error")
	msg := decodeError(t, res.body).Message
	if msg != "internal server error" {
		t.Errorf("500 message = %q, want fixed generic message", msg)
	}
	for _, leak := range []string{env.cfg.DataDir, "corrupt", "6.6.0.json", "parse", "invalid character"} {
		if strings.Contains(string(res.body), leak) {
			t.Errorf("500 response leaked internal detail %q: %s", leak, res.body)
		}
	}
	logs := env.logs.String()
	for _, want := range []string{"internal error", "corrupt", "path=/api/v1/admin/products/mytoken/releases/mac/stable/6.6.0"} {
		if !strings.Contains(logs, want) {
			t.Errorf("internal error log missing %q: %s", want, logs)
		}
	}

	// Malformed multipart errors use fixed text and never echo raw read errors.
	req, err := http.NewRequest(http.MethodPost, env.server.URL+"/api/v1/publish", strings.NewReader("--xyz\r\nBad Header Line\r\n\r\nvalue"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "multipart/form-data; boundary=xyz")
	req.Header.Set("Authorization", "Bearer "+testTokenMyToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	expectError(t, resp.StatusCode, body, http.StatusBadRequest, "malformed_multipart")
	if got := decodeError(t, body).Message; got != "malformed multipart body" {
		t.Errorf("malformed multipart message = %q, want fixed text", got)
	}
	if strings.Contains(string(body), "EOF") || strings.Contains(string(body), "127.0.0.1") {
		t.Errorf("malformed multipart response leaked raw error: %s", body)
	}
}

func TestBaseURLTrustedProxyGating(t *testing.T) {
	env := newTestEnv(t, func(c *config.Config) {
		c.BaseURL = ""
		c.TrustedProxies = []string{"10.0.0.0/8"}
	})

	// Untrusted direct client: forged Host and X-Forwarded-Proto are ignored.
	req := httptest.NewRequest(http.MethodPost, "http://evil.example/api/v1/publish", nil)
	req.Host = "evil.example"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.RemoteAddr = "198.51.100.10:4000"
	if got := env.svc.BaseURLForRequest(req); got != "http://localhost" {
		t.Errorf("untrusted direct base URL = %q, want http://localhost", got)
	}
	// Direct TLS is still trustworthy for the scheme.
	req.TLS = nil
	req2 := httptest.NewRequest(http.MethodPost, "http://evil.example/", nil)
	req2.TLS = &tls.ConnectionState{}
	req2.Host = "evil.example"
	req2.Header.Set("X-Forwarded-Proto", "http")
	req2.RemoteAddr = "198.51.100.10:4000"
	if got := env.svc.BaseURLForRequest(req2); got != "https://localhost" {
		t.Errorf("untrusted direct TLS base URL = %q, want https://localhost", got)
	}
	// Trusted proxy: forwarding headers and Host are honoured.
	trusted := httptest.NewRequest(http.MethodPost, "http://download.example.com/", nil)
	trusted.Host = "download.example.com"
	trusted.Header.Set("X-Forwarded-Proto", "https")
	trusted.RemoteAddr = "10.1.2.3:4000"
	if got := env.svc.BaseURLForRequest(trusted); got != "https://download.example.com" {
		t.Errorf("trusted proxy base URL = %q, want https://download.example.com", got)
	}
	// Trusted proxy with X-Forwarded-Proto: http stays http when not TLS.
	trustedPlain := httptest.NewRequest(http.MethodPost, "http://download.example.com/", nil)
	trustedPlain.Host = "download.example.com"
	trustedPlain.Header.Set("X-Forwarded-Proto", "http")
	trustedPlain.RemoteAddr = "10.1.2.3:4000"
	if got := env.svc.BaseURLForRequest(trustedPlain); got != "http://download.example.com" {
		t.Errorf("trusted proxy plain HTTP base URL = %q, want http://download.example.com", got)
	}
	// Direct TLS always wins over a trusted proxy's X-Forwarded-Proto: http.
	trustedTLS := httptest.NewRequest(http.MethodPost, "https://download.example.com/", nil)
	trustedTLS.TLS = &tls.ConnectionState{}
	trustedTLS.Host = "download.example.com"
	trustedTLS.Header.Set("X-Forwarded-Proto", "http")
	trustedTLS.RemoteAddr = "10.1.2.3:4000"
	if got := env.svc.BaseURLForRequest(trustedTLS); got != "https://download.example.com" {
		t.Errorf("trusted proxy direct-TLS base URL = %q, want https://download.example.com (TLS must win over XFP http)", got)
	}

	// The manifest generated from an untrusted request must not contain the
	// attacker-controlled Host/X-Forwarded-Proto.
	data := []byte("payload")
	m := macManifest("6.6.0", assetFor("arm64", "MyToken-6.6.0-arm64.dmg", data))
	status, _, body := publishFilesWithRequest(t, env, testTokenMyToken, m, data, func(r *http.Request) {
		r.RemoteAddr = "198.51.100.10:4000"
		r.Host = "evil.example"
		r.Header.Set("X-Forwarded-Proto", "https")
	})
	if status != http.StatusCreated {
		t.Fatalf("publish status=%d body=%s", status, body)
	}
	resp := decodePublishResponse(t, body)
	if resp.ManifestURL != "http://localhost/manifests/mytoken/mac/stable/latest.json" {
		t.Errorf("manifest URL polluted: %q", resp.ManifestURL)
	}
	if strings.Contains(resp.ManifestURL, "evil.example") || strings.HasPrefix(resp.ManifestURL, "https://") {
		t.Errorf("manifest URL honours untrusted Host/XFP: %q", resp.ManifestURL)
	}
	if len(resp.Assets) != 1 || !strings.HasPrefix(resp.Assets[0].URL, "http://localhost/") {
		t.Errorf("asset URL polluted: %+v", resp.Assets)
	}
}

func TestRequestIsHTTPSIgnoresUntrustedForwardedProto(t *testing.T) {
	trusted := newTrustedProxySet(nil)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	req.RemoteAddr = "198.51.100.10:4000"
	req.Header.Set("X-Forwarded-Proto", "https")
	if requestIsHTTPS(req, trusted) {
		t.Error("untrusted peer's X-Forwarded-Proto must be ignored")
	}
	rec := httptest.NewRecorder()
	applySecurityHeaders(rec, req, trusted)
	if hst := rec.Header().Get("Strict-Transport-Security"); hst != "" {
		t.Errorf("untrusted XFP https must not trigger HSTS, got %q", hst)
	}
	req.RemoteAddr = "127.0.0.1:4000"
	if !requestIsHTTPS(req, trusted) {
		t.Error("trusted proxy's X-Forwarded-Proto: https must be honoured")
	}
	// Direct TLS wins over a trusted proxy's X-Forwarded-Proto: http.
	tlsReq := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	tlsReq.RemoteAddr = "127.0.0.1:4000"
	tlsReq.TLS = &tls.ConnectionState{}
	tlsReq.Header.Set("X-Forwarded-Proto", "http")
	if !requestIsHTTPS(tlsReq, trusted) {
		t.Error("direct TLS must win over trusted-proxy X-Forwarded-Proto: http")
	}

	// The admin session cookie stays Secure regardless of untrusted headers.
	env := adminEnv(t, nil)
	res, cookie := env.loginAdmin(t, testAdminToken, map[string]string{"X-Forwarded-Proto": "https"})
	if res.status != http.StatusOK || cookie == nil {
		t.Fatalf("login status=%d body=%s", res.status, res.body)
	}
	if !cookie.Secure || !strings.Contains(res.header.Get("Set-Cookie"), "Secure") {
		t.Error("admin session cookie must stay Secure even with untrusted XFP")
	}
}

func TestDownloadSourceTrustedProxyGating(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "http://evil.example/files/x", nil)
	req.Host = "evil.example"
	req.RemoteAddr = "198.51.100.10:4000"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("Referer", "https://evil.example/p/mytoken/")
	trusted := newTrustedProxySet(nil)
	if got := downloadSource(req, config.Config{BaseURL: ""}, trusted); got != "app" {
		t.Errorf("untrusted peer same-origin spoof source = %q, want app", got)
	}
	req.RemoteAddr = "127.0.0.1:4000"
	if got := downloadSource(req, config.Config{BaseURL: ""}, trusted); got != "web" {
		t.Errorf("trusted proxy same-origin source = %q, want web", got)
	}
	// Direct TLS on a trusted proxy wins over X-Forwarded-Proto: http: an
	// https same-origin Referer is classified web, not app.
	tlsReq := httptest.NewRequest(http.MethodGet, "https://download.example.com/files/x", nil)
	tlsReq.TLS = &tls.ConnectionState{}
	tlsReq.Host = "download.example.com"
	tlsReq.RemoteAddr = "127.0.0.1:4000"
	tlsReq.Header.Set("X-Forwarded-Proto", "http")
	tlsReq.Header.Set("Referer", "https://download.example.com/p/mytoken/")
	if got := downloadSource(tlsReq, config.Config{BaseURL: ""}, trusted); got != "web" {
		t.Errorf("trusted proxy direct-TLS same-origin source = %q, want web (TLS must win over XFP http)", got)
	}
}

func TestStaticSymlinkFIFODotfileDefenseGo(t *testing.T) {
	env := adminEnv(t, nil)
	now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return now })
	data := []byte("legit installer bytes")
	filename := "MyToken-6.6.0-arm64.dmg"
	env.publishMacAt(t, time.Date(2026, 6, 10, 1, 0, 0, 0, time.UTC), "6.6.0", "arm64", filename, data)

	outsideDir := t.TempDir()
	secretPath := filepath.Join(outsideDir, "secret.dmg")
	if err := os.WriteFile(secretPath, []byte("TOP-SECRET-LOCAL-FILE"), 0o644); err != nil {
		t.Fatal(err)
	}
	filesDir := filepath.Join(env.cfg.DataDir, "files", "mytoken", "mac")
	versionDir := filepath.Join(filesDir, "stable", "6.6.0")
	if err := os.Symlink(secretPath, filepath.Join(versionDir, "evil.dmg")); err != nil {
		t.Fatal(err)
	}
	// Symlinked intermediate directory.
	if err := os.Symlink(outsideDir, filepath.Join(filesDir, "preview")); err != nil {
		t.Fatal(err)
	}
	// FIFO inside a version directory (previously could hang os.Open).
	if err := syscall.Mkfifo(filepath.Join(versionDir, "pipe.dmg"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Dotfile in the public landing directory.
	pubDir := filepath.Join(env.cfg.DataDir, "public", "p", "mytoken")
	if err := os.WriteFile(filepath.Join(pubDir, ".env"), []byte("SECRET_ENV=1"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Symlinked manifest file.
	manifestsDir := filepath.Join(env.cfg.DataDir, "manifests", "mytoken", "mac", "stable")
	if err := os.Symlink(secretPath, filepath.Join(manifestsDir, "evil.json")); err != nil {
		t.Fatal(err)
	}

	client := &http.Client{Timeout: 2 * time.Second}
	for _, p := range []string{
		"/files/mytoken/mac/stable/6.6.0/evil.dmg",
		"/files/mytoken/mac/preview/secret.dmg",
		"/files/mytoken/mac/stable/6.6.0/pipe.dmg",
		"/p/mytoken/.env",
		"/manifests/mytoken/mac/stable/evil.json",
	} {
		resp, err := client.Get(env.server.URL + p)
		if err != nil {
			t.Fatalf("GET %s: %v", p, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s status=%d body=%s, want 404", p, resp.StatusCode, body)
		}
		for _, leak := range []string{"TOP-SECRET-LOCAL-FILE", "SECRET_ENV", "legit installer bytes"} {
			if strings.Contains(string(body), leak) {
				t.Errorf("GET %s leaked %q", p, leak)
			}
		}
	}

	// Normal download/manifest/landing reads still work (Range/HEAD/304).
	if res := doReq(t, http.MethodGet, env.server.URL+"/files/mytoken/mac/stable/6.6.0/"+filename, nil, nil, nil, true); res.status != 200 || !bytes.Equal(res.body, data) {
		t.Errorf("legit download status=%d body=%q", res.status, res.body)
	}
	if res := doReq(t, http.MethodGet, env.server.URL+"/manifests/mytoken/mac/stable/latest.json", nil, nil, nil, true); res.status != 200 {
		t.Errorf("legit manifest status=%d body=%s", res.status, res.body)
	}
	if res := doReq(t, http.MethodGet, env.server.URL+"/p/mytoken/", nil, nil, nil, true); res.status != 200 {
		t.Errorf("legit landing status=%d", res.status)
	}
}

func TestAdminStaticDotfileSymlinkFIFOExtensionDefense(t *testing.T) {
	dir, _, _ := writeAdminDist(t)
	env := adminEnv(t, func(c *config.Config) {
		c.ServeStatic = false
		c.AdminStaticDir = dir
	})
	outsideDir := t.TempDir()
	secretFile := filepath.Join(outsideDir, "secret.html")
	if err := os.WriteFile(secretFile, []byte("ADMIN-TOP-SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Dotfiles / hidden directories.
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("ADMIN_ENV_SECRET=1"), 0o644); err != nil {
		t.Fatal(err)
	}
	viteDir := filepath.Join(dir, ".vite")
	if err := os.MkdirAll(viteDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(viteDir, "manifest.json"), []byte(`{"secret":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// Symlink file and symlink directory.
	if err := os.Symlink(secretFile, filepath.Join(dir, "assets", "leak.js")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(dir, "linked")); err != nil {
		t.Fatal(err)
	}
	// FIFO and non-allowlisted extension.
	if err := syscall.Mkfifo(filepath.Join(dir, "assets", "pipe.js"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "source.go"), []byte("package secret"), 0o644); err != nil {
		t.Fatal(err)
	}

	client := &http.Client{Timeout: 2 * time.Second}
	for _, p := range []string{
		"/admin/.env",
		"/admin/.vite/manifest.json",
		"/admin/assets/leak.js",
		"/admin/linked/secret.html",
		"/admin/linked",
		"/admin/assets/pipe.js",
		"/admin/source.go",
	} {
		resp, err := client.Get(env.server.URL + p)
		if err != nil {
			t.Fatalf("GET %s: %v", p, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s status=%d body=%s, want 404", p, resp.StatusCode, body)
		}
		for _, leak := range []string{"ADMIN-TOP-SECRET", "ADMIN_ENV_SECRET", "package secret", `"secret":true`} {
			if strings.Contains(string(body), leak) {
				t.Errorf("GET %s leaked %q", p, leak)
			}
		}
	}

	// Both the asset and a non-asset SPA route still work.
	if res := env.apiReq(t, http.MethodGet, "/admin/assets/index-abc123.js", nil, "", nil, nil); res.status != 200 {
		t.Errorf("legit admin asset status=%d body=%s", res.status, res.body)
	}
	if res := env.apiReq(t, http.MethodGet, "/admin/settings", nil, "", nil, nil); res.status != 200 || !strings.Contains(string(res.body), `<div id="root">`) {
		t.Errorf("SPA fallback status=%d body=%s", res.status, res.body)
	}

	// A symlinked index.html yields the friendly install hint, never content.
	dir2 := filepath.Join(t.TempDir(), "admin-symlink-index")
	if err := os.MkdirAll(dir2, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secretFile, filepath.Join(dir2, "index.html")); err != nil {
		t.Fatal(err)
	}
	env2 := adminEnv(t, func(c *config.Config) { c.AdminStaticDir = dir2 })
	res := env2.apiReq(t, http.MethodGet, "/admin/", nil, "", nil, nil)
	if res.status != http.StatusServiceUnavailable || strings.Contains(string(res.body), "ADMIN-TOP-SECRET") {
		t.Errorf("symlinked admin index status=%d body=%s", res.status, res.body)
	}
}

func TestAccessLogRedactionPolicy(t *testing.T) {
	env := adminEnv(t, nil)
	now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return now })
	data := []byte("log redaction payload")
	filename := "MyToken-6.6.0-arm64.dmg"
	env.publishMacAt(t, time.Date(2026, 6, 10, 1, 0, 0, 0, time.UTC), "6.6.0", "arm64", filename, data)

	const clientIP = "203.0.113.77"
	headers := map[string]string{"X-Real-IP": clientIP}
	if res := env.apiReq(t, http.MethodGet, "/p/mytoken/", nil, "", nil, headers); res.status != 200 {
		t.Fatalf("landing status=%d body=%s", res.status, res.body)
	}
	assetPath := "/files/mytoken/mac/stable/6.6.0/" + filename
	if res := env.apiReq(t, http.MethodGet, assetPath, nil, "", nil, headers); res.status != 200 {
		t.Fatalf("asset status=%d", res.status)
	}
	if res := env.apiReq(t, http.MethodGet, "/manifests/mytoken/mac/stable/latest.json", nil, "", nil, headers); res.status != 200 {
		t.Fatalf("manifest status=%d", res.status)
	}
	installID := "22222222-2222-4222-8222-222222222222"
	telemBody, _ := json.Marshal(map[string]any{
		"schemaVersion": 1, "product": "mytoken", "platform": "mac",
		"installId": installID, "appVersion": "6.6.0", "versionCode": 0,
		"arch": "arm64", "osVersion": "26.1", "locale": "zh-CN",
	})
	if res := env.apiReq(t, http.MethodPost, "/api/v1/telemetry", bytes.NewReader(telemBody), "application/json", nil, map[string]string{
		"X-Real-IP": clientIP, "User-Agent": "SecretUA/1.2.3",
	}); res.status != http.StatusNoContent {
		t.Fatalf("telemetry status=%d body=%s", res.status, res.body)
	}
	if res := env.apiReq(t, http.MethodGet, "/api/v1/health", nil, "", nil, headers); res.status != 200 {
		t.Fatalf("health status=%d", res.status)
	}

	logs := env.logs.String()
	staticPaths := []string{
		"path=/p/mytoken/",
		"path=/files/mytoken/mac/stable/6.6.0/" + filename,
		"path=/manifests/mytoken/mac/stable/latest.json",
		"path=/api/v1/telemetry",
	}
	found := map[string]string{}
	var healthLine string
	for _, line := range strings.Split(logs, "\n") {
		if !strings.Contains(line, "msg=request") {
			continue
		}
		for _, sp := range staticPaths {
			if strings.Contains(line, sp) {
				found[sp] = line
			}
		}
		if strings.Contains(line, "path=/api/v1/health") {
			healthLine = line
		}
	}
	for _, sp := range staticPaths {
		line, ok := found[sp]
		if !ok {
			t.Errorf("missing access log line for %s", sp)
			continue
		}
		for _, bad := range []string{"client=", "remote=", clientIP, "SecretUA", installID} {
			if strings.Contains(line, bad) {
				t.Errorf("static/telemetry log for %s contains %q: %s", sp, bad, line)
			}
		}
	}
	if healthLine == "" {
		t.Fatal("missing health access log line")
	}
	wantClient := "client=" + clientLogID(clientIP)
	if !strings.Contains(healthLine, wantClient) {
		t.Errorf("health log missing hashed client %q: %s", wantClient, healthLine)
	}
	for _, bad := range []string{"remote=", clientIP, "SecretUA", installID} {
		if strings.Contains(healthLine, bad) {
			t.Errorf("health log contains %q: %s", bad, healthLine)
		}
	}
	// Logs never include plaintext IP/UA/installId anywhere (the only plaintext
	// "127.0.0.1" allowed is the startup addr line, if present).
	for _, leak := range []string{clientIP, "SecretUA", installID} {
		if strings.Contains(logs, leak) {
			t.Errorf("logs leak %q:\n%s", leak, logs)
		}
	}
}

func TestPanicRecoveryReturnsFixedJSON500AndLogsStack(t *testing.T) {
	logs := &syncBuffer{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	// Minimal Handler: telemetryLimiter is nil, so handleTelemetry panics on
	// the nil limiter dereference after the route is dispatched.
	h := &Handler{
		svc:            &Service{},
		log:            logger,
		trustedProxies: newTrustedProxySet(nil),
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/telemetry", strings.NewReader(`{"schemaVersion":1}`))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "127.0.0.1:4000"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("panic response status=%d body=%s, want 500", rec.Code, rec.Body.String())
	}
	var er errorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &er); err != nil {
		t.Fatalf("panic response is not JSON: %v body=%s", err, rec.Body.String())
	}
	if er.Error != "internal_error" || er.Message != "internal server error" {
		t.Errorf("panic response body = %+v, want fixed internal_error", er)
	}
	for _, leak := range []string{"goroutine", "runtime error", ".go:", "panic", "nil pointer"} {
		if strings.Contains(rec.Body.String(), leak) {
			t.Errorf("panic response leaked stack/detail %q: %s", leak, rec.Body.String())
		}
	}
	if csp := rec.Header().Get("Content-Security-Policy"); csp != apiCSP {
		t.Errorf("panic response CSP = %q, want API CSP", csp)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("panic response Cache-Control = %q, want no-store", cc)
	}
	logText := logs.String()
	for _, want := range []string{"panic recovered", "stack=", "path=/api/v1/telemetry", "runtime error"} {
		if !strings.Contains(logText, want) {
			t.Errorf("panic log missing %q:\n%s", want, logText)
		}
	}
}

// partialWritePanicWriter commits 200 + a short body prefix, flushes it, then
// panics, simulating a handler panic after headers/body were already written.
type partialWritePanicWriter struct {
	http.ResponseWriter
}

func (w *partialWritePanicWriter) Write(p []byte) (int, error) {
	n := len(p)
	if n > 8 {
		n = 8
	}
	written, err := w.ResponseWriter.Write(p[:n])
	if err != nil {
		return written, err
	}
	if fl, ok := w.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
	panic("panic after partial body write")
}

// TestPanicAfterPartialWriteAbortsConnection covers L-A1: once a response has
// committed headers/body, the recovery middleware must not return normally (a
// truncated body would look like a successful 200 to the client). It aborts the
// connection via http.ErrAbortHandler, the client sees an incomplete transfer,
// and the access log records status=500 with panic=true while the stack stays
// server-side only.
func TestPanicAfterPartialWriteAbortsConnection(t *testing.T) {
	env := newTestEnv(t, nil)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		env.handler.ServeHTTP(&partialWritePanicWriter{ResponseWriter: w}, r)
	}))
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/v1/health")
	if err != nil {
		// A connection reset/EOF before response headers is also an aborted
		// transfer; the important property is that the client is not given a
		// clean, successful response.
		if strings.Contains(err.Error(), "unexpected EOF") {
			t.Fatalf("client saw only transport error %v without committed headers", err)
		}
	} else {
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("committed response status = %d, want 200 headers already sent before panic", resp.StatusCode)
		}
		body, readErr := io.ReadAll(resp.Body)
		if readErr == nil {
			t.Fatalf("truncated response body was read without error: %q (status=%d)", body, resp.StatusCode)
		}
		if strings.Contains(string(body), `"status":"ok"`) {
			t.Errorf("client received complete success body despite panic: %q", body)
		}
	}

	deadline := time.Now().Add(2 * time.Second)
	logs := ""
	for time.Now().Before(deadline) {
		logs = env.logs.String()
		if strings.Contains(logs, "panic recovered") && strings.Contains(logs, "msg=request") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(logs, "panic recovered") {
		t.Fatalf("panic recovery log missing:\n%s", logs)
	}
	if !strings.Contains(logs, "stack=") || !strings.Contains(logs, "panic after partial body write") {
		t.Errorf("panic log missing server-side stack/panic value:\n%s", logs)
	}
	var requestLine string
	for _, line := range strings.Split(logs, "\n") {
		if strings.Contains(line, "msg=request") && strings.Contains(line, "path=/api/v1/health") {
			requestLine = line
		}
	}
	if requestLine == "" {
		t.Fatalf("missing access log line for panicked request:\n%s", logs)
	}
	if !strings.Contains(requestLine, "status=500") {
		t.Errorf("panicked request access log status != 500: %s", requestLine)
	}
	if !strings.Contains(requestLine, "panic=true") {
		t.Errorf("panicked request access log missing panic=true: %s", requestLine)
	}
	if strings.Contains(requestLine, "status=200") {
		t.Errorf("panicked request access log still records 200: %s", requestLine)
	}
}

// publishFilesWithRequest drives the public publish handler in-process with a
// synthetic request so tests can set RemoteAddr/Host (httptest.Server always
// connects from loopback, which is trusted by default).
func publishFilesWithRequest(t *testing.T, env *testEnv, token string, m testManifest, data []byte, mutate func(*http.Request)) (int, http.Header, []byte) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	manifestJSON, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	fw, err := mw.CreateFormField("manifest")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(manifestJSON); err != nil {
		t.Fatal(err)
	}
	af, err := mw.CreateFormFile("asset-0", m.Assets[0].Filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := af.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/publish", bytes.NewReader(buf.Bytes()))
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+token)
	req.RemoteAddr = "127.0.0.1:4000"
	if mutate != nil {
		mutate(req)
	}
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	return rec.Code, rec.Header(), rec.Body.Bytes()
}

func dialRawConn(t *testing.T, env *testEnv) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", env.server.Listener.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatalf("dial raw connection: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func readRawResponse(t *testing.T, conn net.Conn, method string) (*http.Response, []byte, time.Duration, time.Time) {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatalf("set client read deadline: %v", err)
	}
	start := time.Now()
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: method})
	if err != nil {
		t.Fatalf("read raw response: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read raw response body: %v", err)
	}
	return resp, body, time.Since(start), start
}

func assertRawConnClosed(t *testing.T, conn net.Conn, resp *http.Response) {
	t.Helper()
	// Always verify the real socket reaches EOF after the response; do not
	// short-circuit on resp.Close/Connection: close metadata alone.
	_ = resp
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var buf [1]byte
	n, err := conn.Read(buf[:])
	if n > 0 {
		t.Errorf("connection remained open after response (read %d extra bytes)", n)
		return
	}
	if err == nil {
		t.Errorf("connection remained open after response (read returned nil error)")
		return
	}
	if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Errorf("connection still hung after response: %v", err)
	}
}

func rawTelemetryBody(t *testing.T, product, installID string) []byte {
	t.Helper()
	data, err := json.Marshal(map[string]any{
		"schemaVersion": 1, "product": product, "platform": "mac",
		"installId": installID, "appVersion": "6.6.0", "versionCode": 0,
		"arch": "arm64", "osVersion": "26.1", "locale": "zh-CN",
	})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestSmallJSONBodyKeepAliveTimeoutAndSuccess(t *testing.T) {
	env := newTestEnv(t, nil)
	env.handler.smallBodyReadTimeout = 200 * time.Millisecond
	host := strings.TrimPrefix(env.server.URL, "http://")

	// Stalled telemetry body on a keep-alive connection: bounded by the small
	// JSON deadline and the connection closes rather than hanging the drain.
	conn := dialRawConn(t, env)
	_, err := io.WriteString(conn, "POST /api/v1/telemetry HTTP/1.1\r\n"+
		"Host: "+host+"\r\n"+
		"Content-Type: application/json\r\n"+
		"Content-Length: 100\r\n"+
		"Connection: keep-alive\r\n\r\n")
	if err != nil {
		t.Fatal(err)
	}
	resp, body, elapsed, _ := readRawResponse(t, conn, http.MethodPost)
	if elapsed > 2*time.Second {
		t.Errorf("telemetry slow-body timeout took %v, want bounded by 200ms", elapsed)
	}
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("telemetry slow-body status=%d body=%s, want 400", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "invalid_request") || !strings.Contains(string(body), "request body read timed out") {
		t.Errorf("telemetry slow-body body = %s, want fixed timeout error", body)
	}
	for _, leak := range []string{"127.0.0.1", "read tcp", "->", "i/o timeout"} {
		if strings.Contains(string(body), leak) {
			t.Errorf("telemetry slow-body body leaks %q: %s", leak, body)
		}
	}
	assertRawConnClosed(t, conn, resp)
	logs := env.logs.String()
	for _, want := range []string{"request body read failed", "reason=timeout", "path=/api/v1/telemetry"} {
		if !strings.Contains(logs, want) {
			t.Errorf("telemetry timeout logs missing %q:\n%s", want, logs)
		}
	}
	for _, leak := range []string{"127.0.0.1", "read tcp", "->"} {
		if strings.Contains(logs, leak) {
			t.Errorf("telemetry timeout logs leak %q:\n%s", leak, logs)
		}
	}

	// Successful requests clear the deadline: same keep-alive connection can
	// be reused after idling longer than the configured read timeout.
	conn2 := dialRawConn(t, env)
	body1 := rawTelemetryBody(t, "mytoken", "33333333-3333-4333-8333-333333333333")
	sendTelemetry := func(write bool) (*http.Response, []byte, time.Duration, time.Time) {
		t.Helper()
		if write {
			req := fmt.Sprintf("POST /api/v1/telemetry HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: keep-alive\r\n\r\n%s",
				host, len(body1), body1)
			if _, err := io.WriteString(conn2, req); err != nil {
				t.Fatal(err)
			}
		}
		return readRawResponse(t, conn2, http.MethodPost)
	}
	resp, body, _, _ = sendTelemetry(true)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("fast telemetry status=%d body=%s", resp.StatusCode, body)
	}
	time.Sleep(300 * time.Millisecond)
	resp, body, elapsed, _ = sendTelemetry(true)
	if elapsed > 2*time.Second {
		t.Errorf("reused connection request blocked: %v", elapsed)
	}
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("second telemetry on reused keep-alive status=%d body=%s", resp.StatusCode, body)
	}
}

func TestPublicRollbackBodyReadErrorsAreFixed(t *testing.T) {
	env := newTestEnv(t, nil)
	env.handler.smallBodyReadTimeout = 200 * time.Millisecond
	host := strings.TrimPrefix(env.server.URL, "http://")

	// Timeout path.
	conn := dialRawConn(t, env)
	_, err := io.WriteString(conn, "POST /api/v1/rollback HTTP/1.1\r\n"+
		"Host: "+host+"\r\n"+
		"Authorization: Bearer "+testTokenMyToken+"\r\n"+
		"Content-Type: application/json\r\n"+
		"Content-Length: 100\r\n"+
		"Connection: keep-alive\r\n\r\n")
	if err != nil {
		t.Fatal(err)
	}
	resp, body, elapsed, _ := readRawResponse(t, conn, http.MethodPost)
	if elapsed > 2*time.Second {
		t.Errorf("rollback slow-body timeout took %v", elapsed)
	}
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("rollback timeout status=%d body=%s, want 400", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), `"error":"invalid_request"`) || !strings.Contains(string(body), "request body read timed out") {
		t.Errorf("rollback timeout body = %s", body)
	}
	for _, leak := range []string{"127.0.0.1", "read tcp", "->", "i/o timeout", "tcp"} {
		if strings.Contains(string(body), leak) {
			t.Errorf("rollback timeout body leaks %q: %s", leak, body)
		}
	}
	assertRawConnClosed(t, conn, resp)

	// Non-timeout read error (client FIN after partial body): fixed message.
	conn2 := dialRawConn(t, env)
	_, err = io.WriteString(conn2, "POST /api/v1/rollback HTTP/1.1\r\n"+
		"Host: "+host+"\r\n"+
		"Authorization: Bearer "+testTokenMyToken+"\r\n"+
		"Content-Type: application/json\r\n"+
		"Content-Length: 100\r\n"+
		"Connection: keep-alive\r\n\r\n"+`{"product":"my`)
	if err != nil {
		t.Fatal(err)
	}
	if tcp, ok := conn2.(*net.TCPConn); ok {
		_ = tcp.CloseWrite()
	}
	resp, body, _, _ = readRawResponse(t, conn2, http.MethodPost)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("rollback read-error status=%d body=%s, want 400", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), `"error":"invalid_request"`) || !strings.Contains(string(body), "failed to read request body") {
		t.Errorf("rollback read-error body = %s, want fixed message", body)
	}
	for _, leak := range []string{"127.0.0.1", "read tcp", "->", "unexpected EOF", "connection reset"} {
		if strings.Contains(string(body), leak) {
			t.Errorf("rollback read-error body leaks %q: %s", leak, body)
		}
	}
	logs := env.logs.String()
	if !strings.Contains(logs, "request body read failed") || !strings.Contains(logs, "path=/api/v1/rollback") {
		t.Errorf("rollback read-error log missing fields:\n%s", logs)
	}
	for _, leak := range []string{"127.0.0.1", "read tcp", "->"} {
		if strings.Contains(logs, leak) {
			t.Errorf("rollback read-error logs leak %q:\n%s", leak, logs)
		}
	}
}

func TestUploadSlowBodyKeepAliveTimeoutBounded(t *testing.T) {
	env := adminEnv(t, func(c *config.Config) {
		c.UploadTimeout = 200 * time.Millisecond
	})
	host := strings.TrimPrefix(env.server.URL, "http://")
	cases := []struct {
		name string
		path string
		auth string
	}{
		{"public publish", "/api/v1/publish", "Bearer " + testTokenMyToken},
		{"admin icon", "/api/v1/admin/products/mytoken/icon", "Bearer " + testAdminToken},
		{"admin publish", "/api/v1/admin/products/mytoken/publish", "Bearer " + testAdminToken},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			conn := dialRawConn(t, env)
			_, err := io.WriteString(conn, "POST "+tc.path+" HTTP/1.1\r\n"+
				"Host: "+host+"\r\n"+
				"Authorization: "+tc.auth+"\r\n"+
				"Content-Type: multipart/form-data; boundary=slowboundary\r\n"+
				"Content-Length: 1000\r\n"+
				"Connection: keep-alive\r\n\r\n")
			if err != nil {
				t.Fatal(err)
			}
			resp, body, elapsed, _ := readRawResponse(t, conn, http.MethodPost)
			// The server deadline is 200ms; allow generous scheduler slack under
			// race/high-load runs (previously flaked at ~2.0029s) while still
			// catching an unbounded/stalled handler well below the 3s client
			// read deadline.
			if elapsed > 2500*time.Millisecond {
				t.Errorf("%s slow upload took %v, want bounded by 200ms UploadTimeout", tc.name, elapsed)
			}
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("%s slow upload status=%d body=%s, want 400", tc.name, resp.StatusCode, body)
			}
			if !strings.Contains(string(body), "invalid_request") || !strings.Contains(string(body), "request body read timed out") {
				t.Errorf("%s slow upload body = %s, want fixed timeout error", tc.name, body)
			}
			for _, leak := range []string{"127.0.0.1", "read tcp", "->", "i/o timeout"} {
				if strings.Contains(string(body), leak) {
					t.Errorf("%s body leaks %q: %s", tc.name, leak, body)
				}
			}
			assertRawConnClosed(t, conn, resp)
		})
	}
}

func TestConditional304IsNotCounted(t *testing.T) {
	env := newTestEnv(t, nil)
	now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return now })
	data := []byte("conditional 304 payload")
	filename := "MyToken-6.6.0-arm64.dmg"
	env.publishMacAt(t, time.Date(2026, 6, 10, 1, 0, 0, 0, time.UTC), "6.6.0", "arm64", filename, data)
	assetPath := "/files/mytoken/mac/stable/6.6.0/" + filename
	latestPath := "/manifests/mytoken/mac/stable/latest.json"
	const ip = "203.0.113.60"

	// HEAD fetches the validators without counting.
	headAsset := doReq(t, http.MethodHead, env.server.URL+assetPath, nil, map[string]string{"X-Real-IP": ip}, nil, true)
	if headAsset.status != http.StatusOK {
		t.Fatalf("asset HEAD status=%d", headAsset.status)
	}
	headManifest := doReq(t, http.MethodHead, env.server.URL+latestPath, nil, map[string]string{"X-Real-IP": ip}, nil, true)
	if headManifest.status != http.StatusOK {
		t.Fatalf("manifest HEAD status=%d", headManifest.status)
	}

	// Conditional GET -> 304 must not be counted for downloads or checks.
	res := doReq(t, http.MethodGet, env.server.URL+assetPath, nil, map[string]string{
		"X-Real-IP": ip, "If-Modified-Since": headAsset.header.Get("Last-Modified"),
	}, nil, true)
	if res.status != http.StatusNotModified {
		t.Fatalf("asset conditional GET status=%d body=%s, want 304", res.status, res.body)
	}
	res = doReq(t, http.MethodGet, env.server.URL+latestPath, nil, map[string]string{
		"X-Real-IP": ip, "User-Agent": "MyToken/6.6.0", "If-Modified-Since": headManifest.header.Get("Last-Modified"),
	}, nil, true)
	if res.status != http.StatusNotModified {
		t.Fatalf("manifest conditional GET status=%d body=%s, want 304", res.status, res.body)
	}
	resp := env.svc.ComputeAnalytics("mytoken", 30)
	if resp.Totals.Downloads != 0 || resp.Totals.Checks != 0 {
		t.Errorf("304-only requests counted: downloads=%d checks=%d, want 0/0", resp.Totals.Downloads, resp.Totals.Checks)
	}

	// Range/206 responses are served but not counted either (Range requests
	// never attach the counter hook; the defensive 206 status branch remains).
	res = doReq(t, http.MethodGet, env.server.URL+assetPath, nil, map[string]string{
		"X-Real-IP": ip, "Range": "bytes=0-4",
	}, nil, true)
	if res.status != http.StatusPartialContent {
		t.Fatalf("asset Range GET status=%d body=%s, want 206", res.status, res.body)
	}
	res = doReq(t, http.MethodGet, env.server.URL+latestPath, nil, map[string]string{
		"X-Real-IP": ip, "User-Agent": "MyToken/6.6.0", "Range": "bytes=0-4",
	}, nil, true)
	if res.status != http.StatusPartialContent {
		t.Fatalf("manifest Range GET status=%d body=%s, want 206", res.status, res.body)
	}
	resp = env.svc.ComputeAnalytics("mytoken", 30)
	if resp.Totals.Downloads != 0 || resp.Totals.Checks != 0 {
		t.Errorf("304+Range/206 requests counted: downloads=%d checks=%d, want 0/0", resp.Totals.Downloads, resp.Totals.Checks)
	}

	// A real 200 afterwards is still counted.
	res = doReq(t, http.MethodGet, env.server.URL+assetPath, nil, map[string]string{"X-Real-IP": ip}, nil, true)
	if res.status != http.StatusOK {
		t.Fatalf("asset GET status=%d body=%s", res.status, res.body)
	}
	res = doReq(t, http.MethodGet, env.server.URL+latestPath, nil, map[string]string{
		"X-Real-IP": ip, "User-Agent": "MyToken/6.6.0",
	}, nil, true)
	if res.status != http.StatusOK {
		t.Fatalf("manifest GET status=%d body=%s", res.status, res.body)
	}
	resp = env.svc.ComputeAnalytics("mytoken", 30)
	if resp.Totals.Downloads != 1 || resp.Totals.Checks != 1 {
		t.Errorf("200 after 304 not counted: downloads=%d checks=%d, want 1/1", resp.Totals.Downloads, resp.Totals.Checks)
	}
}

func TestAnalyticsFirstLoadOutsideGlobalLock(t *testing.T) {
	env := newTestEnv(t, nil)
	dir := filepath.Join(env.cfg.DataDir, "analytics", "installs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "mytoken.json")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(fifo) })

	bodyA := rawTelemetryBody(t, "mytoken", "44444444-4444-4444-8444-444444444444")
	doneA := make(chan int, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/telemetry", bytes.NewReader(bodyA))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		env.handler.ServeHTTP(rec, req)
		doneA <- rec.Code
	}()
	time.Sleep(200 * time.Millisecond)

	// Another product's telemetry must complete while product "mytoken" is
	// blocked loading its installs file (the file read is outside m.mu).
	bodyB := rawTelemetryBody(t, "other", "55555555-5555-4555-8555-555555555555")
	doneB := make(chan int, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/telemetry", bytes.NewReader(bodyB))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		env.handler.ServeHTTP(rec, req)
		doneB <- rec.Code
	}()
	blockedB := false
	select {
	case code := <-doneB:
		if code != http.StatusNoContent {
			t.Errorf("other product telemetry status=%d, want 204", code)
		}
	case <-time.After(1500 * time.Millisecond):
		blockedB = true
		t.Error("other product telemetry blocked by first-load file read under the global analytics lock")
	}

	// Unblock the FIFO reader with a valid empty installs document.
	f, err := os.OpenFile(fifo, os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("open fifo writer: %v", err)
	}
	_, _ = f.WriteString(`{"schemaVersion":1,"installs":{}}`)
	_ = f.Close()

	select {
	case code := <-doneA:
		if code != http.StatusNoContent {
			t.Errorf("first-product telemetry status=%d, want 204", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first-product telemetry did not complete after unblocking the installs file")
	}
	if blockedB {
		select {
		case <-doneB:
		case <-time.After(2 * time.Second):
		}
	}
}

func TestKnownVersionsScanOutsideGlobalLock(t *testing.T) {
	env := newTestEnv(t, nil)
	now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return now })

	data1 := []byte("payload mytoken")
	m1 := macManifest("6.6.0", assetFor("arm64", "MyToken-6.6.0-arm64.dmg", data1))
	if status, _, body := publishFiles(t, env, testTokenMyToken, m1, data1); status != http.StatusCreated {
		t.Fatalf("publish mytoken status=%d body=%s", status, body)
	}
	data2 := []byte("payload other")
	m2 := macManifest("2.0.0", assetFor("arm64", "Other-2.0.0-arm64.dmg", data2))
	m2.Product = "other"
	if status, _, body := publishFiles(t, env, testTokenOther, m2, data2); status != http.StatusCreated {
		t.Fatalf("publish other status=%d body=%s", status, body)
	}

	versionFile := filepath.Join(env.cfg.DataDir, "manifests", "mytoken", "mac", "stable", "versions", "6.6.0.json")
	saved, err := os.ReadFile(versionFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(versionFile); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(versionFile, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(versionFile) })

	// First update-check for mytoken triggers a manifest scan that blocks
	// reading the FIFO version manifest.
	doneA := make(chan int, 1)
	go func() {
		req := httptest.NewRequest(http.MethodGet, "/manifests/mytoken/mac/stable/latest.json", nil)
		req.Header.Set("User-Agent", "MyToken/6.6.0")
		rec := httptest.NewRecorder()
		env.handler.ServeHTTP(rec, req)
		doneA <- rec.Code
	}()
	time.Sleep(200 * time.Millisecond)

	// An update-check for another product must not be blocked by this scan.
	doneB := make(chan int, 1)
	go func() {
		req := httptest.NewRequest(http.MethodGet, "/manifests/other/mac/stable/latest.json", nil)
		req.Header.Set("User-Agent", "other/2.0.0")
		rec := httptest.NewRecorder()
		env.handler.ServeHTTP(rec, req)
		doneB <- rec.Code
	}()
	blockedB := false
	select {
	case code := <-doneB:
		if code != http.StatusOK {
			t.Errorf("other product check status=%d, want 200", code)
		}
	case <-time.After(1500 * time.Millisecond):
		blockedB = true
		t.Error("other product update-check blocked by a manifest scan under knownVersionsMu")
	}

	// Unblock the FIFO and let the scans finish.
	f, err := os.OpenFile(versionFile, os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("open fifo writer: %v", err)
	}
	_, _ = f.Write(saved)
	_ = f.Close()
	select {
	case code := <-doneA:
		if code != http.StatusOK {
			t.Errorf("mytoken check status=%d, want 200", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("mytoken check did not complete after unblocking manifest scan")
	}
	if blockedB {
		select {
		case <-doneB:
		case <-time.After(2 * time.Second):
		}
	}
}

func TestComputeAnalyticsFlushesBeforeBusinessLock(t *testing.T) {
	env := newTestEnv(t, nil)
	now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return now })
	res := env.postTelemetry(t, telemetryMapWith(nil), nil)
	if res.status != http.StatusNoContent {
		t.Fatalf("telemetry status=%d body=%s", res.status, res.body)
	}

	unlock := env.svc.locks.Lock("mytoken")
	unlocked := false
	defer func() {
		if !unlocked {
			unlock()
		}
	}()
	done := make(chan AnalyticsResponse, 1)
	go func() {
		done <- env.svc.ComputeAnalytics("mytoken", 30)
	}()

	flushedWhileLocked := false
	deadline := time.Now().Add(1500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if env.analyticsWrites() > 0 {
			flushedWhileLocked = true
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !flushedWhileLocked {
		t.Error("analytics flush did not run before acquiring the business product lock")
	}
	unlock()
	unlocked = true
	select {
	case resp := <-done:
		if resp.Telemetry.InstallsKnown != 1 {
			t.Errorf("analytics after flush = %+v, want 1 known install", resp.Telemetry)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ComputeAnalytics did not return after releasing the business lock")
	}
}

func buildPublishMultipart(t *testing.T, m testManifest, data []byte) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	manifestJSON, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	fw, err := mw.CreateFormField("manifest")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(manifestJSON); err != nil {
		t.Fatal(err)
	}
	af, err := mw.CreateFormFile("asset-0", m.Assets[0].Filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := af.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), mw.FormDataContentType()
}

func TestConcurrentPublishQueryTelemetry(t *testing.T) {
	env := newTestEnv(t, nil)
	type job struct {
		body []byte
		ct   string
	}
	var jobs []job
	for i := 0; i < 6; i++ {
		data := []byte(fmt.Sprintf("concurrent publish payload %d", i))
		version := fmt.Sprintf("1.0.%d", i)
		m := macManifest(version, assetFor("arm64", fmt.Sprintf("MyToken-%s-arm64.dmg", version), data))
		body, ct := buildPublishMultipart(t, m, data)
		jobs = append(jobs, job{body: body, ct: ct})
	}

	var wg sync.WaitGroup
	errCh := make(chan string, 128)
	start := make(chan struct{})

	for _, j := range jobs {
		j := j
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			req := httptest.NewRequest(http.MethodPost, "/api/v1/publish", bytes.NewReader(j.body))
			req.Header.Set("Content-Type", j.ct)
			req.Header.Set("Authorization", "Bearer "+testTokenMyToken)
			rec := httptest.NewRecorder()
			env.handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
				errCh <- fmt.Sprintf("publish status=%d body=%s", rec.Code, rec.Body.String())
			}
		}()
	}
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_ = env.svc.ComputeAnalytics("mytoken", 30)
		}()
	}
	for i := 0; i < 24; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			body := rawTelemetryBody(t, "mytoken", fmt.Sprintf("66666666-6666-4666-8666-%012d", i))
			req := httptest.NewRequest(http.MethodPost, "/api/v1/telemetry", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			env.handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusNoContent {
				errCh <- fmt.Sprintf("telemetry status=%d body=%s", rec.Code, rec.Body.String())
			}
		}()
	}
	close(start)
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("concurrent publish/query/telemetry deadlocked or timed out")
	}
	close(errCh)
	for msg := range errCh {
		t.Error(msg)
	}
	env.flushAnalytics()
	resp := env.svc.ComputeAnalytics("mytoken", 30)
	if resp.Telemetry.InstallsKnown != 24 {
		t.Errorf("known installs after concurrent telemetry = %d, want 24", resp.Telemetry.InstallsKnown)
	}
}

func TestAnalyticsOversizedQuarantineUniqueAndRenameFailure(t *testing.T) {
	t.Run("unique-suffix-preserves-earlier-backup", func(t *testing.T) {
		env := newTestEnv(t, func(c *config.Config) {
			c.AnalyticsMaxFileBytes = 1024
			c.AnalyticsFlushInterval = 5 * time.Minute
		})
		now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
		env.svc.setNow(func() time.Time { return now })
		dailyPath := analyticsDailyFilePath(env, "mytoken", now)
		prefix := func(tag string) string {
			return fmt.Sprintf(`{"schemaVersion":1,"date":%q,"active":{},"updates":[],"downloads":{},"checks":{"mac/%s":1}}`,
				analyticsDayKey(now), tag)
		}
		first := writeOversizedAnalyticsFile(t, dailyPath, prefix("first"))
		if _, err := env.svc.readDailyCached(dailyPath, "mytoken", analyticsDayKey(now)); err == nil {
			t.Fatal("oversized daily unexpectedly parsed")
		}
		files1, _ := filepath.Glob(dailyPath + ".oversized.*")
		if len(files1) != 1 {
			t.Fatalf("quarantine files after first = %v, want 1", files1)
		}
		second := writeOversizedAnalyticsFile(t, dailyPath, prefix("second"))
		if _, err := env.svc.readDailyCached(dailyPath, "mytoken", analyticsDayKey(now)); err == nil {
			t.Fatal("second oversized daily unexpectedly parsed")
		}
		files2, _ := filepath.Glob(dailyPath + ".oversized.*")
		if len(files2) != 2 {
			t.Fatalf("quarantine files after second = %v, want 2 (no overwrite)", files2)
		}
		got1, _ := os.ReadFile(files1[0])
		if !bytes.Equal(got1, first) {
			t.Errorf("first backup was overwritten/changed: len=%d want %d", len(got1), len(first))
		}
		foundSecond := false
		for _, f := range files2 {
			data, _ := os.ReadFile(f)
			if bytes.Equal(data, second) {
				foundSecond = true
			}
		}
		if !foundSecond {
			t.Error("second oversized backup not preserved with unique name")
		}
		logs := env.logs.String()
		if !strings.Contains(logs, "moved aside as .oversized") {
			t.Errorf("logs missing oversized quarantine warning:\n%s", logs)
		}
	})

	t.Run("rename-failure-leaves-original-unparsed", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root bypasses directory permissions")
		}
		env := newTestEnv(t, func(c *config.Config) {
			c.AnalyticsMaxFileBytes = 1024
			c.AnalyticsFlushInterval = 5 * time.Minute
		})
		now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
		env.svc.setNow(func() time.Time { return now })
		installsDir := filepath.Join(env.cfg.DataDir, "analytics", "installs")
		if err := os.MkdirAll(installsDir, 0o700); err != nil {
			t.Fatal(err)
		}
		path := analyticsInstallsFilePath(env, "mytoken")
		big := writeOversizedAnalyticsFile(t, path, `{"schemaVersion":1,"installs":{}}`)
		if err := os.Chmod(installsDir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(installsDir, 0o700) })
		doc := env.svc.readInstallsFile("mytoken")
		if len(doc.Installs) != 0 {
			t.Errorf("oversized unquarantinable file should start empty, got %d installs", len(doc.Installs))
		}
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, big) {
			t.Errorf("original oversized file must stay in place unparsed: err=%v len=%d", err, len(got))
		}
		if matches, _ := filepath.Glob(path + ".oversized.*"); len(matches) != 0 {
			t.Errorf("unexpected quarantine files: %v", matches)
		}
		logs := env.logs.String()
		if !strings.Contains(logs, "could not be moved aside") || !strings.Contains(logs, "left in place unparsed") {
			t.Errorf("rename failure WARN missing explicit behavior:\n%s", logs)
		}
	})
}

func replaceFileAtomically(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	tmp := path + ".tmp-replace"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

func TestReadDailyCachedQuarantineTOCTOU(t *testing.T) {
	env := newTestEnv(t, func(c *config.Config) {
		c.AnalyticsMaxFileBytes = 1024
		c.AnalyticsFlushInterval = 5 * time.Minute
	})
	now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return now })
	dailyPath := analyticsDailyFilePath(env, "mytoken", now)
	date := analyticsDayKey(now)
	valid := []byte(fmt.Sprintf(`{"schemaVersion":1,"date":%q,"active":{},"updates":[],"downloads":{},"checks":{"mac/6.6.0":7}}`, date))
	if len(valid) > 1024 {
		t.Fatalf("valid fixture too large: %d", len(valid))
	}

	t.Run("replaced-before-quarantine-stat", func(t *testing.T) {
		writeOversizedAnalyticsFile(t, dailyPath, fmt.Sprintf(`{"schemaVersion":1,"date":%q,"active":{},"updates":[],"downloads":{},"checks":{}}`, date))
		replaced := false
		testAfterReadDailyOversizedStat = func(p string) {
			if !replaced {
				replaced = true
				replaceFileAtomically(t, p, valid, 0o600)
			}
		}
		defer func() { testAfterReadDailyOversizedStat = nil }()
		doc, err := env.svc.readDailyCached(dailyPath, "mytoken", date)
		if err != nil || doc == nil {
			t.Fatalf("readDailyCached skipped concurrently replaced valid file: doc=%v err=%v", doc, err)
		}
		if doc.Checks["mac/6.6.0"] != 7 {
			t.Errorf("checks = %+v, want replacement content", doc.Checks)
		}
		if got, _ := os.ReadFile(dailyPath); !bytes.Equal(got, valid) {
			t.Errorf("valid replacement file was moved/lost: %q", got)
		}
		if matches, _ := filepath.Glob(dailyPath + ".oversized.*"); len(matches) != 0 {
			t.Errorf("valid replacement file should not be quarantined: %v", matches)
		}
	})

	t.Run("replaced-before-quarantine-rename", func(t *testing.T) {
		_ = os.Remove(dailyPath)
		if matches, _ := filepath.Glob(dailyPath + ".oversized.*"); len(matches) > 0 {
			for _, m := range matches {
				_ = os.Remove(m)
			}
		}
		writeOversizedAnalyticsFile(t, dailyPath, fmt.Sprintf(`{"schemaVersion":1,"date":%q,"active":{},"updates":[],"downloads":{},"checks":{}}`, date))
		replaced := false
		testBeforeQuarantineRename = func(p string) {
			if !replaced {
				replaced = true
				replaceFileAtomically(t, p, valid, 0o600)
			}
		}
		defer func() { testBeforeQuarantineRename = nil }()
		doc, err := env.svc.readDailyCached(dailyPath, "mytoken", date)
		if err != nil || doc == nil {
			t.Fatalf("readDailyCached lost raced valid file: doc=%v err=%v", doc, err)
		}
		if doc.Checks["mac/6.6.0"] != 7 {
			t.Errorf("checks = %+v, want replacement content", doc.Checks)
		}
		if got, _ := os.ReadFile(dailyPath); !bytes.Equal(got, valid) {
			t.Errorf("valid replacement file was not restored: %q", got)
		}
	})
}

func TestStartupAnalyticsCleanupRewritesWhenEncodedSizeExceedsCap(t *testing.T) {
	env := newTestEnv(t, func(c *config.Config) {
		c.AnalyticsMaxFileBytes = 1024
		c.AnalyticsMaxInstalls = 100
		c.AnalyticsMaxActive = 100
		c.AnalyticsFlushInterval = 5 * time.Minute
	})
	now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return now })
	installsPath := analyticsInstallsFilePath(env, "mytoken")
	dailyPath := analyticsDailyFilePath(env, "mytoken", now)

	doc := newAnalyticsInstallsFile()
	for i := 0; i < 2; i++ {
		doc.Installs[fmt.Sprintf("install-key-%032d", i)] = analyticsInstall{
			Platform: "mac", Arch: "arm64",
			OSVersion: strings.Repeat("x", 230),
			Locale:    "zh-CN", FirstVersion: "6.6.0", FirstSeen: now.Format(time.RFC3339),
			LastVersion: "6.6.0", LastSeen: now.Add(time.Duration(i) * time.Minute).Format(time.RFC3339),
		}
	}
	if err := os.MkdirAll(filepath.Dir(installsPath), 0o700); err != nil {
		t.Fatal(err)
	}
	pretty, err := encodeAnalyticsJSON(doc)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > 1024 || len(pretty) <= 1024 {
		t.Fatalf("fixture installs sizes compact=%d pretty=%d, want compact<=1024<pretty", len(raw), len(pretty))
	}
	if err := os.WriteFile(installsPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	daily := newAnalyticsDailyFile(analyticsDayKey(now))
	for i := 0; i < 16; i++ {
		daily.Active[fmt.Sprintf("active-key-%032d", i)] = "6.6.0"
	}
	if err := os.MkdirAll(filepath.Dir(dailyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	dailyPretty, err := encodeAnalyticsJSON(daily)
	if err != nil {
		t.Fatal(err)
	}
	dailyCompact, err := json.Marshal(daily)
	if err != nil {
		t.Fatal(err)
	}
	if len(dailyCompact) > 1024 || len(dailyPretty) <= 1024 {
		t.Fatalf("fixture daily sizes compact=%d pretty=%d, want compact<=1024<pretty", len(dailyCompact), len(dailyPretty))
	}
	if err := os.WriteFile(dailyPath, dailyCompact, 0o600); err != nil {
		t.Fatal(err)
	}

	env.svc.cleanupAnalyticsLocked("mytoken", now)

	info, err := os.Stat(installsPath)
	if err != nil {
		t.Fatalf("installs file missing after cleanup: %v", err)
	}
	if info.Size() > 1024 {
		t.Errorf("installs file size after cleanup = %d, want <= 1024", info.Size())
	}
	dailyInfo, err := os.Stat(dailyPath)
	if err != nil {
		t.Fatalf("daily file missing after cleanup: %v", err)
	}
	if dailyInfo.Size() > 1024 {
		t.Errorf("daily file size after cleanup = %d, want <= 1024", dailyInfo.Size())
	}
	if !strings.Contains(env.logs.String(), "analytics installs cleaned up") {
		t.Errorf("cleanup logs missing installs rewrite info:\n%s", env.logs.String())
	}
}

type recordingReadFromWriter struct {
	header        http.Header
	body          bytes.Buffer
	status        int
	readFromCalls int
}

func (w *recordingReadFromWriter) Header() http.Header {
	if w.header == nil {
		w.header = http.Header{}
	}
	return w.header
}
func (w *recordingReadFromWriter) WriteHeader(code int) { w.status = code }
func (w *recordingReadFromWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.body.Write(p)
}
func (w *recordingReadFromWriter) ReadFrom(r io.Reader) (int64, error) {
	w.readFromCalls++
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.body.ReadFrom(r)
}

func TestStaticWritersForwardReadFrom(t *testing.T) {
	rw := &recordingReadFromWriter{}
	sr := &statusRecorder{ResponseWriter: rw, status: http.StatusOK}
	n, err := sr.ReadFrom(strings.NewReader("hello"))
	if err != nil || n != 5 || rw.body.String() != "hello" {
		t.Fatalf("statusRecorder.ReadFrom n=%d err=%v body=%q", n, err, rw.body.String())
	}
	if rw.readFromCalls != 1 {
		t.Errorf("statusRecorder did not forward ReadFrom: calls=%d", rw.readFromCalls)
	}
	if sr.status != http.StatusOK || !sr.wrote {
		t.Errorf("statusRecorder after ReadFrom status=%d wrote=%v", sr.status, sr.wrote)
	}

	rw2 := &recordingReadFromWriter{}
	sw := &staticCacheControlWriter{ResponseWriter: rw2, cacheControl: "public, max-age=31536000, immutable"}
	n, err = sw.ReadFrom(strings.NewReader("world"))
	if err != nil || n != 5 || rw2.body.String() != "world" {
		t.Fatalf("staticCacheControlWriter.ReadFrom n=%d err=%v body=%q", n, err, rw2.body.String())
	}
	if rw2.readFromCalls != 1 {
		t.Errorf("staticCacheControlWriter did not forward ReadFrom: calls=%d", rw2.readFromCalls)
	}
	if cc := sw.Header().Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
		t.Errorf("Cache-Control on implicit 200 ReadFrom = %q", cc)
	}
	if rw2.status != http.StatusOK {
		t.Errorf("underlying status = %d, want 200", rw2.status)
	}

	// Error status still gates Cache-Control to no-store.
	rw3 := &recordingReadFromWriter{}
	sw3 := &staticCacheControlWriter{ResponseWriter: rw3, cacheControl: "public, max-age=31536000, immutable"}
	sw3.WriteHeader(http.StatusNotFound)
	if cc := sw3.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("404 Cache-Control = %q, want no-store", cc)
	}
}

func TestServeStaticContentEmptyCacheControlWrapsGate(t *testing.T) {
	rw := &recordingReadFromWriter{}
	req := httptest.NewRequest(http.MethodGet, "/files/x/y", nil)
	serveStaticContent(rw, req, "x.txt", time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC), strings.NewReader("abc"), "", nil)
	if rw.status != http.StatusOK || rw.body.String() != "abc" {
		t.Fatalf("serveStaticContent status=%d body=%q", rw.status, rw.body.String())
	}
	if cc := rw.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("empty cacheControl Cache-Control = %q, want no-store", cc)
	}
}

func TestNewServiceValidatesProgrammaticConfig(t *testing.T) {
	// 64 lowercase hex characters: a valid SHA-256 token hash so failures are
	// exclusively from the invalid config field under test (not auth parsing).
	hash := strings.Repeat("a", 64)
	base := func() config.Config {
		return config.Config{
			DataDir: t.TempDir(),
			Tokens:  map[string]string{"mytoken": hash},
		}
	}

	// Positive control: the valid base config must create a Service and apply
	// zero-value defaults (catching a regression where defaults silently mask
	// invalid values or validation rejects a valid config).
	svc, err := NewService(base(), nil)
	if err != nil {
		t.Fatalf("NewService(valid programmatic config): %v", err)
	}
	if svc == nil || svc.cfg.SmallBodyReadTimeout != config.DefaultSmallBodyReadTimeout ||
		svc.cfg.UploadTimeout != config.DefaultUploadTimeout ||
		svc.cfg.AnalyticsMaxInstalls != config.DefaultAnalyticsMaxInstalls ||
		svc.cfg.AnalyticsMaxFileBytes != config.DefaultAnalyticsMaxFileBytes {
		t.Fatalf("NewService(valid config) defaults mismatch: %+v", svc.cfg)
	}
	svc.Close()

	const negativeMsg = "must not be negative"
	cases := []struct {
		name    string
		mutate  func(*config.Config)
		wantErr string
	}{
		{"small body timeout too low", func(c *config.Config) { c.SmallBodyReadTimeout = 100 * time.Millisecond }, "DIST_SMALL_BODY_READ_TIMEOUT must be between"},
		{"small body timeout too high", func(c *config.Config) { c.SmallBodyReadTimeout = 10 * time.Minute }, "DIST_SMALL_BODY_READ_TIMEOUT must be between"},
		{"small body timeout negative", func(c *config.Config) { c.SmallBodyReadTimeout = -5 }, negativeMsg},
		{"analytics flush interval too low", func(c *config.Config) { c.AnalyticsFlushInterval = 25 * time.Millisecond }, "DIST_ANALYTICS_FLUSH_INTERVAL must be between"},
		{"analytics flush interval negative", func(c *config.Config) { c.AnalyticsFlushInterval = -time.Second }, negativeMsg},
		{"analytics max installs negative", func(c *config.Config) { c.AnalyticsMaxInstalls = -1 }, negativeMsg},
		{"analytics max active too high", func(c *config.Config) { c.AnalyticsMaxActive = config.MaxAnalyticsMaxActive + 1 }, "DIST_ANALYTICS_MAX_ACTIVE must be an integer between"},
		{"analytics flushes batch too high", func(c *config.Config) { c.AnalyticsFlushBatch = config.MaxAnalyticsFlushBatch + 1 }, "DIST_ANALYTICS_FLUSH_BATCH must be an integer between"},
		{"analytics max file too low", func(c *config.Config) { c.AnalyticsMaxFileBytes = 800 }, "DIST_ANALYTICS_MAX_FILE_BYTES must be an integer between"},
		{"analytics max file negative", func(c *config.Config) { c.AnalyticsMaxFileBytes = -1 }, negativeMsg},
		{"upload timeout negative", func(c *config.Config) { c.UploadTimeout = -time.Second }, negativeMsg},
		{"invalid trusted proxy", func(c *config.Config) { c.TrustedProxies = []string{"not-an-ip"} }, "DIST_TRUSTED_PROXIES"},
		{"invalid base url", func(c *config.Config) { c.BaseURL = "ftp://example.com" }, "DIST_BASE_URL"},
		{"file larger than body", func(c *config.Config) { c.MaxBodyBytes = 100; c.MaxFileBytes = 200 }, "max file bytes must not exceed max body bytes"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := base()
			tc.mutate(&cfg)
			svc, err := NewService(cfg, nil)
			if err == nil {
				if svc != nil {
					svc.Close()
				}
				t.Fatal("NewService accepted invalid programmatic config")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("NewService error = %q, want substring %q", err.Error(), tc.wantErr)
			}
		})
	}
}

// TestWithDefaultsPreservesNegativeValues guards Low-3: WithDefaults only
// fills zero values, preserving negatives for Validate/NewService to reject.
func TestWithDefaultsPreservesNegativeValues(t *testing.T) {
	cfg := config.Config{
		MaxBodyBytes:             -1,
		MaxFileBytes:             -2,
		MaxManifestBytes:         -3,
		MaxAssets:                -4,
		MaxNotesBytes:            -5,
		UploadTimeout:            -time.Second,
		SmallBodyReadTimeout:     -5,
		ReadHeaderTimeout:        -time.Second,
		IdleTimeout:              -time.Second,
		WriteTimeout:             -time.Second,
		AnalyticsFlushInterval:   -time.Second,
		AnalyticsFlushBatch:      -1,
		AnalyticsDebounce:        -time.Second,
		AnalyticsMaxInstalls:     -1,
		AnalyticsMaxActive:       -1,
		AnalyticsMaxUpdates:      -1,
		AnalyticsMaxCheckKeys:    -1,
		AnalyticsMaxDownloadKeys: -1,
		AnalyticsMaxFileBytes:    -1,
	}.WithDefaults()
	if cfg.MaxBodyBytes != -1 || cfg.MaxFileBytes != -2 || cfg.MaxManifestBytes != -3 ||
		cfg.MaxAssets != -4 || cfg.MaxNotesBytes != -5 || cfg.UploadTimeout != -time.Second ||
		cfg.SmallBodyReadTimeout != -5 || cfg.ReadHeaderTimeout != -time.Second ||
		cfg.IdleTimeout != -time.Second || cfg.WriteTimeout != -time.Second ||
		cfg.AnalyticsFlushInterval != -time.Second || cfg.AnalyticsFlushBatch != -1 ||
		cfg.AnalyticsDebounce != -time.Second || cfg.AnalyticsMaxInstalls != -1 ||
		cfg.AnalyticsMaxActive != -1 || cfg.AnalyticsMaxUpdates != -1 ||
		cfg.AnalyticsMaxCheckKeys != -1 || cfg.AnalyticsMaxDownloadKeys != -1 ||
		cfg.AnalyticsMaxFileBytes != -1 {
		t.Fatalf("WithDefaults replaced negative values: %+v", cfg)
	}
	if cfg.ListenAddr != config.DefaultListenAddr || cfg.AdminStaticDir != config.DefaultAdminStaticDir ||
		len(cfg.TrustedProxies) == 0 {
		t.Fatalf("WithDefaults did not fill zero-value defaults: %+v", cfg)
	}
}

// TestAccessLogClientOmissionPolicy covers L-A2: only successful public static
// reads (200/206/304 on /p, /files, /manifests) and a successful exact
// /api/v1/telemetry response (204) omit the client id; every non-2xx static or
// telemetry response (400/404/405/413/429) and the exact-match trailing-slash
// unknown route /api/v1/telemetry/ keep the hashed client id for traceability.
func TestAccessLogClientOmissionPolicy(t *testing.T) {
	env := newTestEnv(t, nil)
	now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return now })
	data := []byte("log policy payload")
	filename := "MyToken-6.6.0-arm64.dmg"
	env.publishMacAt(t, time.Date(2026, 6, 10, 1, 0, 0, 0, time.UTC), "6.6.0", "arm64", filename, data)
	assetPath := "/files/mytoken/mac/stable/6.6.0/" + filename
	const clientIP = "203.0.113.210"
	headers := map[string]string{"X-Real-IP": clientIP}
	wantClient := "client=" + clientLogID(clientIP)

	logLine := func(method, path string, status int) string {
		t.Helper()
		deadline := time.Now().Add(time.Second)
		for {
			var found string
			for _, line := range strings.Split(env.logs.String(), "\n") {
				if strings.Contains(line, "msg=request") &&
					strings.Contains(line, "method="+method) &&
					strings.Contains(line, "path="+path+" ") &&
					strings.Contains(line, "status="+fmt.Sprint(status)) {
					found = line
				}
			}
			if found != "" || time.Now().After(deadline) {
				if found == "" {
					t.Fatalf("missing access log for %s %s status=%d", method, path, status)
				}
				return found
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	assertOmitted := func(desc, line string) {
		t.Helper()
		for _, bad := range []string{"client=", "remote=", clientIP} {
			if strings.Contains(line, bad) {
				t.Errorf("%s log unexpectedly contains %q: %s", desc, bad, line)
			}
		}
	}
	assertClient := func(desc, line string) {
		t.Helper()
		if !strings.Contains(line, wantClient) {
			t.Errorf("%s log missing hashed client %q: %s", desc, wantClient, line)
		}
		for _, bad := range []string{"remote=", clientIP} {
			if strings.Contains(line, bad) {
				t.Errorf("%s log leaks %q: %s", desc, bad, line)
			}
		}
	}

	// Successful static reads: 200, 304, 206 omit the client.
	res := env.apiReq(t, http.MethodHead, assetPath, nil, "", nil, headers)
	if res.status != http.StatusOK {
		t.Fatalf("asset HEAD status=%d", res.status)
	}
	lastMod := res.header.Get("Last-Modified")
	res = env.apiReq(t, http.MethodGet, assetPath, nil, "", nil, headers)
	if res.status != http.StatusOK {
		t.Fatalf("asset GET status=%d body=%s", res.status, res.body)
	}
	assertOmitted("static 200", logLine(http.MethodGet, assetPath, http.StatusOK))
	res = env.apiReq(t, http.MethodGet, assetPath, nil, "", nil, map[string]string{
		"X-Real-IP": clientIP, "If-Modified-Since": lastMod,
	})
	if res.status != http.StatusNotModified {
		t.Fatalf("asset 304 status=%d body=%s", res.status, res.body)
	}
	assertOmitted("static 304", logLine(http.MethodGet, assetPath, http.StatusNotModified))
	res = env.apiReq(t, http.MethodGet, assetPath, nil, "", nil, map[string]string{
		"X-Real-IP": clientIP, "Range": "bytes=0-3",
	})
	if res.status != http.StatusPartialContent {
		t.Fatalf("asset 206 status=%d body=%s", res.status, res.body)
	}
	assertOmitted("static 206", logLine(http.MethodGet, assetPath, http.StatusPartialContent))

	// Non-2xx static responses keep the hashed client hash.
	res = env.apiReq(t, http.MethodGet, "/files/mytoken/mac/stable/6.6.0/missing.dmg", nil, "", nil, headers)
	if res.status != http.StatusNotFound {
		t.Fatalf("missing static status=%d", res.status)
	}
	assertClient("static 404", logLine(http.MethodGet, "/files/mytoken/mac/stable/6.6.0/missing.dmg", http.StatusNotFound))
	res = env.apiReq(t, http.MethodPost, assetPath, strings.NewReader("x"), "text/plain", nil, headers)
	if res.status != http.StatusMethodNotAllowed {
		t.Fatalf("static POST status=%d body=%s", res.status, res.body)
	}
	assertClient("static 405", logLine(http.MethodPost, assetPath, http.StatusMethodNotAllowed))
	res = env.apiReq(t, http.MethodGet, "/p/mytoken/assets/icon-000000000000.png", nil, "", nil, headers)
	if res.status != http.StatusNotFound {
		t.Fatalf("missing product asset status=%d body=%s", res.status, res.body)
	}
	assertClient("product asset 404", logLine(http.MethodGet, "/p/mytoken/assets/icon-000000000000.png", http.StatusNotFound))

	// Successful exact telemetry (204) omits the client; errors/method/unknown
	// trailing-slash responses keep it.
	telemBody := rawTelemetryBody(t, "mytoken", "88888888-8888-4888-8888-888888888888")
	res = env.apiReq(t, http.MethodPost, "/api/v1/telemetry", bytes.NewReader(telemBody), "application/json", nil, headers)
	if res.status != http.StatusNoContent {
		t.Fatalf("telemetry success status=%d body=%s", res.status, res.body)
	}
	assertOmitted("telemetry 204", logLine(http.MethodPost, "/api/v1/telemetry", http.StatusNoContent))
	res = env.apiReq(t, http.MethodGet, "/api/v1/telemetry", nil, "", nil, headers)
	if res.status != http.StatusMethodNotAllowed {
		t.Fatalf("telemetry GET status=%d", res.status)
	}
	assertClient("telemetry 405", logLine(http.MethodGet, "/api/v1/telemetry", http.StatusMethodNotAllowed))
	res = env.apiReq(t, http.MethodPost, "/api/v1/telemetry", strings.NewReader("{"), "application/json", nil, headers)
	if res.status != http.StatusBadRequest {
		t.Fatalf("telemetry malformed status=%d body=%s", res.status, res.body)
	}
	assertClient("telemetry 400", logLine(http.MethodPost, "/api/v1/telemetry", http.StatusBadRequest))
	oversized := telemetryMapWith(map[string]any{"junk": strings.Repeat("x", 5000)})
	res = env.postTelemetry(t, oversized, headers)
	if res.status != http.StatusRequestEntityTooLarge {
		t.Fatalf("telemetry oversized status=%d body=%s", res.status, res.body)
	}
	assertClient("telemetry 413", logLine(http.MethodPost, "/api/v1/telemetry", http.StatusRequestEntityTooLarge))
	res = env.apiReq(t, http.MethodPost, "/api/v1/telemetry/", bytes.NewReader(telemBody), "application/json", nil, headers)
	if res.status != http.StatusNotFound {
		t.Fatalf("telemetry trailing slash status=%d body=%s", res.status, res.body)
	}
	assertClient("telemetry trailing-slash 404", logLine(http.MethodPost, "/api/v1/telemetry/", http.StatusNotFound))

	// Rate-limited telemetry (429) also keeps the client hash.
	env.svc.setNow(func() time.Time { return now })
	env.handler.telemetryLimiter = newSlidingWindowLimiter(1, time.Minute)
	if res = env.apiReq(t, http.MethodPost, "/api/v1/telemetry", bytes.NewReader(telemBody), "application/json", nil, headers); res.status != http.StatusNoContent {
		t.Fatalf("first limited telemetry status=%d body=%s", res.status, res.body)
	}
	res = env.apiReq(t, http.MethodPost, "/api/v1/telemetry", bytes.NewReader(telemBody), "application/json", nil, headers)
	if res.status != http.StatusTooManyRequests {
		t.Fatalf("telemetry limited status=%d body=%s", res.status, res.body)
	}
	assertClient("telemetry 429", logLine(http.MethodPost, "/api/v1/telemetry", http.StatusTooManyRequests))
}

// TestOpenRegularNoSymlinkRaceWindows covers L-B2: swapping the root, an
// intermediate directory, or the final file after the Lstat check but before
// the open must be rejected (no escape, no hang) by the os.Root + SameFile +
// O_NONBLOCK verification.
func TestOpenRegularNoSymlinkRaceWindows(t *testing.T) {
	t.Run("root-swapped-to-outside-symlink", func(t *testing.T) {
		base := t.TempDir()
		root := filepath.Join(base, "root")
		outside := filepath.Join(base, "outside")
		if err := os.MkdirAll(root, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(outside, 0o755); err != nil {
			t.Fatal(err)
		}
		secret := []byte("ROOT-RACE-TOP-SECRET")
		if err := os.WriteFile(filepath.Join(outside, "a.txt"), secret, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("ok"), 0o600); err != nil {
			t.Fatal(err)
		}
		swapped := false
		testAfterRootLstat = func(p string) {
			if swapped || p != root {
				return
			}
			swapped = true
			if err := os.Rename(root, root+".old"); err != nil {
				t.Errorf("rename root: %v", err)
				return
			}
			if err := os.Symlink(outside, root); err != nil {
				t.Errorf("symlink root: %v", err)
			}
		}
		defer func() { testAfterRootLstat = nil }()
		f, _, err := openRegularNoSymlink(root, "a.txt")
		if f != nil {
			data, _ := io.ReadAll(f)
			_ = f.Close()
			if bytes.Equal(data, secret) {
				t.Fatalf("race leaked outside secret content: %q", data)
			}
			t.Fatalf("root symlink race unexpectedly opened file %v", f.Name())
		}
		if !errors.Is(err, errUnsafeStaticPath) {
			t.Fatalf("root symlink race error=%v, want errUnsafeStaticPath", err)
		}
	})

	t.Run("intermediate-swapped-to-outside-symlink", func(t *testing.T) {
		base := t.TempDir()
		root := filepath.Join(base, "root")
		outside := filepath.Join(base, "outside")
		if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(outside, 0o755); err != nil {
			t.Fatal(err)
		}
		secret := []byte("INTERMEDIATE-RACE-TOP-SECRET")
		if err := os.WriteFile(filepath.Join(outside, "a.txt"), secret, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "sub", "a.txt"), []byte("ok"), 0o600); err != nil {
			t.Fatal(err)
		}
		swapped := false
		testAfterIntermediateLstat = func(p string) {
			if swapped || p != filepath.Join(root, "sub") {
				return
			}
			swapped = true
			if err := os.Rename(filepath.Join(root, "sub"), filepath.Join(root, "sub.old")); err != nil {
				t.Errorf("rename sub: %v", err)
				return
			}
			if err := os.Symlink(outside, filepath.Join(root, "sub")); err != nil {
				t.Errorf("symlink sub: %v", err)
			}
		}
		defer func() { testAfterIntermediateLstat = nil }()
		f, _, err := openRegularNoSymlink(root, "sub", "a.txt")
		if f != nil {
			data, _ := io.ReadAll(f)
			_ = f.Close()
			t.Fatalf("intermediate symlink race unexpectedly opened file (data=%q)", data)
		}
		if !errors.Is(err, errUnsafeStaticPath) {
			t.Fatalf("intermediate symlink race error=%v, want errUnsafeStaticPath", err)
		}
	})

	t.Run("intermediate-swapped-to-other-directory", func(t *testing.T) {
		base := t.TempDir()
		root := filepath.Join(base, "root")
		if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "sub", "a.txt"), []byte("original"), 0o600); err != nil {
			t.Fatal(err)
		}
		swapped := false
		testAfterIntermediateLstat = func(p string) {
			if swapped || p != filepath.Join(root, "sub") {
				return
			}
			swapped = true
			if err := os.Rename(filepath.Join(root, "sub"), filepath.Join(root, "sub.old")); err != nil {
				t.Errorf("rename sub: %v", err)
				return
			}
			if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
				t.Errorf("mkdir sub: %v", err)
			}
			if err := os.WriteFile(filepath.Join(root, "sub", "a.txt"), []byte("swapped"), 0o600); err != nil {
				t.Errorf("write swapped: %v", err)
			}
		}
		defer func() { testAfterIntermediateLstat = nil }()
		f, _, err := openRegularNoSymlink(root, "sub", "a.txt")
		if f != nil {
			data, _ := io.ReadAll(f)
			_ = f.Close()
			t.Fatalf("in-root intermediate swap unexpectedly opened file (data=%q)", data)
		}
		if !errors.Is(err, errUnsafeStaticPath) {
			t.Fatalf("intermediate swap error=%v, want errUnsafeStaticPath", err)
		}
	})

	t.Run("final-swapped-to-outside-symlink", func(t *testing.T) {
		base := t.TempDir()
		root := filepath.Join(base, "root")
		outside := filepath.Join(base, "outside")
		if err := os.MkdirAll(root, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(outside, 0o755); err != nil {
			t.Fatal(err)
		}
		secretPath := filepath.Join(outside, "secret.txt")
		secret := []byte("FINAL-RACE-TOP-SECRET")
		if err := os.WriteFile(secretPath, secret, 0o600); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(root, "a.txt")
		if err := os.WriteFile(target, []byte("ok"), 0o600); err != nil {
			t.Fatal(err)
		}
		swapped := false
		testAfterFinalLstat = func(p string) {
			if swapped || p != target {
				return
			}
			swapped = true
			if err := os.Remove(target); err != nil {
				t.Errorf("remove target: %v", err)
				return
			}
			if err := os.Symlink(secretPath, target); err != nil {
				t.Errorf("symlink target: %v", err)
			}
		}
		defer func() { testAfterFinalLstat = nil }()
		f, _, err := openRegularNoSymlink(root, "a.txt")
		if f != nil {
			data, _ := io.ReadAll(f)
			_ = f.Close()
			if bytes.Equal(data, secret) {
				t.Fatalf("final race leaked outside secret content: %q", data)
			}
			t.Fatalf("final symlink race unexpectedly opened file (data=%q)", data)
		}
		if !errors.Is(err, errUnsafeStaticPath) {
			t.Fatalf("final symlink race error=%v, want errUnsafeStaticPath", err)
		}
	})

	t.Run("final-swapped-to-in-root-symlink", func(t *testing.T) {
		root := t.TempDir()
		other := filepath.Join(root, "other.txt")
		if err := os.WriteFile(other, []byte("other"), 0o600); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(root, "a.txt")
		if err := os.WriteFile(target, []byte("original"), 0o600); err != nil {
			t.Fatal(err)
		}
		swapped := false
		testAfterFinalLstat = func(p string) {
			if swapped || p != target {
				return
			}
			swapped = true
			if err := os.Remove(target); err != nil {
				t.Errorf("remove target: %v", err)
				return
			}
			if err := os.Symlink("other.txt", target); err != nil {
				t.Errorf("symlink target: %v", err)
			}
		}
		defer func() { testAfterFinalLstat = nil }()
		f, _, err := openRegularNoSymlink(root, "a.txt")
		if f != nil {
			data, _ := io.ReadAll(f)
			_ = f.Close()
			t.Fatalf("final in-root symlink swap unexpectedly opened file (data=%q)", data)
		}
		if !errors.Is(err, errUnsafeStaticPath) {
			t.Fatalf("final in-root symlink error=%v, want errUnsafeStaticPath", err)
		}
	})

	t.Run("final-swapped-to-fifo-does-not-block", func(t *testing.T) {
		root := t.TempDir()
		target := filepath.Join(root, "a.txt")
		if err := os.WriteFile(target, []byte("original"), 0o600); err != nil {
			t.Fatal(err)
		}
		swapped := false
		testAfterFinalLstat = func(p string) {
			if swapped || p != target {
				return
			}
			swapped = true
			if err := os.Remove(target); err != nil {
				t.Errorf("remove target: %v", err)
				return
			}
			if err := syscall.Mkfifo(target, 0o600); err != nil {
				t.Errorf("mkfifo target: %v", err)
			}
		}
		defer func() { testAfterFinalLstat = nil }()
		start := time.Now()
		f, _, err := openRegularNoSymlink(root, "a.txt")
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Fatalf("FIFO race open took %v; O_NONBLOCK should reject immediately", elapsed)
		}
		if f != nil {
			_ = f.Close()
			t.Fatal("FIFO race unexpectedly opened file")
		}
		if !errors.Is(err, errUnsafeStaticPath) {
			t.Fatalf("FIFO race error=%v, want errUnsafeStaticPath", err)
		}
	})
}

// TestQuarantineOversizedRestoreNoReplaceAndReserve covers C Low-2: the
// quarantine path is reserved with O_CREATE|O_EXCL, a raced small replacement
// is restored with no-replace os.Link semantics (never overwriting a concurrent
// writer's newer file), a vanished path is not reported as a rename failure,
// and same-second reservations get distinct names.
func TestQuarantineOversizedRestoreNoReplaceAndReserve(t *testing.T) {
	date := "2026-06-10"
	quarantine := func(env *testEnv, now time.Time) string {
		return analyticsDailyFilePath(env, "mytoken", now)
	}

	t.Run("restore-uses-link-without-overwriting-concurrent-new-file", func(t *testing.T) {
		env := newTestEnv(t, func(c *config.Config) {
			c.AnalyticsMaxFileBytes = 1024
			c.AnalyticsFlushInterval = 5 * time.Minute
		})
		now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
		env.svc.setNow(func() time.Time { return now })
		path := quarantine(env, now)
		writeOversizedAnalyticsFile(t, path, fmt.Sprintf(`{"schemaVersion":1,"date":%q,"active":{},"updates":[],"downloads":{},"checks":{}}`, date))
		valid := []byte(fmt.Sprintf(`{"schemaVersion":1,"date":%q,"active":{},"updates":[],"downloads":{},"checks":{"mac/6.6.0":11}}`, date))
		newer := []byte(fmt.Sprintf(`{"schemaVersion":1,"date":%q,"active":{},"updates":[],"downloads":{},"checks":{"mac/6.6.0":22}}`, date))
		replaced := false
		testBeforeQuarantineRename = func(p string) {
			if !replaced {
				replaced = true
				replaceFileAtomically(t, p, valid, 0o600)
			}
		}
		raced := false
		testAfterRestoreLstat = func(p, q string) {
			if raced {
				return
			}
			raced = true
			// Simulate a concurrent flush atomic-writing a newer valid file after
			// the restore Lstat observed path absent but before os.Link.
			if err := os.WriteFile(p, newer, 0o600); err != nil {
				t.Errorf("simulate concurrent writer: %v", err)
			}
		}
		defer func() {
			testBeforeQuarantineRename = nil
			testAfterRestoreLstat = nil
		}()
		doc, err := env.svc.readDailyCached(path, "mytoken", date)
		if err != nil || doc == nil {
			t.Fatalf("readDailyCached after restore race: doc=%v err=%v", doc, err)
		}
		if doc.Checks["mac/6.6.0"] != 22 {
			t.Errorf("read checks=%v, want concurrent newer file checks 22", doc.Checks)
		}
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, newer) {
			t.Errorf("concurrent newer file was overwritten: err=%v data=%q", err, got)
		}
		// The quarantined valid replacement must remain preserved, not removed or
		// overwritten, for operator inspection/recovery.
		matches, _ := filepath.Glob(path + ".oversized.*")
		if len(matches) != 1 {
			t.Fatalf("quarantine files = %v, want 1 preserved", matches)
		}
		qdata, _ := os.ReadFile(matches[0])
		if !bytes.Equal(qdata, valid) {
			t.Errorf("quarantine file content changed: %q", qdata)
		}
		if logs := env.logs.String(); !strings.Contains(logs, "quarantine raced with a concurrent replacement") || !strings.Contains(logs, "left in place") {
			t.Errorf("restore race warning missing:\n%s", logs)
		}
	})

	t.Run("restore-succeeds-when-path-remains-absent", func(t *testing.T) {
		env := newTestEnv(t, func(c *config.Config) {
			c.AnalyticsMaxFileBytes = 1024
			c.AnalyticsFlushInterval = 5 * time.Minute
		})
		now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
		env.svc.setNow(func() time.Time { return now })
		path := quarantine(env, now)
		writeOversizedAnalyticsFile(t, path, fmt.Sprintf(`{"schemaVersion":1,"date":%q,"active":{},"updates":[],"downloads":{},"checks":{}}`, date))
		valid := []byte(fmt.Sprintf(`{"schemaVersion":1,"date":%q,"active":{},"updates":[],"downloads":{},"checks":{"mac/6.6.0":33}}`, date))
		replaced := false
		testBeforeQuarantineRename = func(p string) {
			if !replaced {
				replaced = true
				replaceFileAtomically(t, p, valid, 0o600)
			}
		}
		defer func() { testBeforeQuarantineRename = nil }()
		doc, err := env.svc.readDailyCached(path, "mytoken", date)
		if err != nil || doc == nil || doc.Checks["mac/6.6.0"] != 33 {
			t.Fatalf("readDailyCached after restore: doc=%v err=%v", doc, err)
		}
		got, _ := os.ReadFile(path)
		if !bytes.Equal(got, valid) {
			t.Errorf("valid replacement was not restored: %q", got)
		}
		if matches, _ := filepath.Glob(path + ".oversized.*"); len(matches) != 0 {
			t.Errorf("quarantine file not removed after restore: %v", matches)
		}
	})

	t.Run("path-vanished-before-rename-is-not-a-rename-failure", func(t *testing.T) {
		env := newTestEnv(t, func(c *config.Config) {
			c.AnalyticsMaxFileBytes = 1024
			c.AnalyticsFlushInterval = 5 * time.Minute
		})
		now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
		env.svc.setNow(func() time.Time { return now })
		path := quarantine(env, now)
		writeOversizedAnalyticsFile(t, path, fmt.Sprintf(`{"schemaVersion":1,"date":%q,"active":{},"updates":[],"downloads":{},"checks":{}}`, date))
		vanished := false
		testBeforeQuarantineRename = func(p string) {
			if !vanished {
				vanished = true
				if err := os.Remove(p); err != nil {
					t.Errorf("remove raced path: %v", err)
				}
			}
		}
		defer func() { testBeforeQuarantineRename = nil }()
		_, err := env.svc.readDailyCached(path, "mytoken", date)
		if !os.IsNotExist(err) {
			t.Fatalf("readDailyCached vanished path err=%v, want os.ErrNotExist", err)
		}
		logs := env.logs.String()
		if strings.Contains(logs, "could not be moved aside") || strings.Contains(logs, "rename failure") {
			t.Errorf("vanished path spuriously reported as rename failure:\n%s", logs)
		}
		if matches, _ := filepath.Glob(path + ".oversized.*"); len(matches) != 0 {
			t.Errorf("reservation placeholder left behind: %v", matches)
		}
	})

	t.Run("restore-hard-link-failure-keeps-quarantine", func(t *testing.T) {
		env := newTestEnv(t, func(c *config.Config) {
			c.AnalyticsMaxFileBytes = 1024
			c.AnalyticsFlushInterval = 5 * time.Minute
		})
		now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
		env.svc.setNow(func() time.Time { return now })
		path := quarantine(env, now)
		writeOversizedAnalyticsFile(t, path, fmt.Sprintf(`{"schemaVersion":1,"date":%q,"active":{},"updates":[],"downloads":{},"checks":{}}`, date))
		valid := []byte(fmt.Sprintf(`{"schemaVersion":1,"date":%q,"active":{},"updates":[],"downloads":{},"checks":{"mac/6.6.0":44}}`, date))
		replaced := false
		testBeforeQuarantineRename = func(p string) {
			if !replaced {
				replaced = true
				replaceFileAtomically(t, p, valid, 0o600)
			}
		}
		linkErr := &os.LinkError{Op: "link", Old: path + ".oversized.x", New: path, Err: syscall.EPERM}
		testQuarantineRestoreLink = func(oldname, newname string) error {
			return &os.LinkError{Op: "link", Old: oldname, New: newname, Err: linkErr.Err}
		}
		defer func() {
			testBeforeQuarantineRename = nil
			testQuarantineRestoreLink = nil
		}()
		_, err := env.svc.readDailyCached(path, "mytoken", date)
		if !os.IsNotExist(err) {
			t.Fatalf("readDailyCached under hard-link failure err=%v, want os.ErrNotExist", err)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("current path should be absent after failed hard-link restore: err=%v", err)
		}
		matches, _ := filepath.Glob(path + ".oversized.*")
		if len(matches) != 1 {
			t.Fatalf("quarantine files = %v, want 1 preserved for manual recovery", matches)
		}
		qdata, _ := os.ReadFile(matches[0])
		if !bytes.Equal(qdata, valid) {
			t.Errorf("quarantine file content changed: %q", qdata)
		}
		logs := env.logs.String()
		if !strings.Contains(logs, "restore hard link failed") || !strings.Contains(logs, "filesystem may not support hard links") {
			t.Errorf("hard-link failure warning missing explicit behavior:\n%s", logs)
		}
		if !strings.Contains(logs, "quarantine_file="+filepath.Base(matches[0])) || !strings.Contains(logs, "operation not permitted") {
			t.Errorf("hard-link failure warning missing error/quarantine file metadata:\n%s", logs)
		}
	})

	t.Run("reserve-unique-same-second-names", func(t *testing.T) {
		env := newTestEnv(t, nil)
		now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
		env.svc.setNow(func() time.Time { return now })
		dir := t.TempDir()
		path := filepath.Join(dir, date+".json")
		if err := os.WriteFile(path, []byte("existing"), 0o600); err != nil {
			t.Fatal(err)
		}
		const workers = 12
		names := make([]string, workers)
		errs := make([]error, workers)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				names[i], errs[i] = env.svc.reserveOversizedQuarantinePath(path)
			}(i)
		}
		close(start)
		wg.Wait()
		seen := map[string]bool{}
		for i := 0; i < workers; i++ {
			if errs[i] != nil {
				t.Fatalf("reserve %d error: %v", i, errs[i])
			}
			if seen[names[i]] {
				t.Fatalf("duplicate reserved quarantine path %q", names[i])
			}
			seen[names[i]] = true
			if !strings.Contains(names[i], ".oversized.20260610T040000Z") {
				t.Errorf("reserved name %q missing timestamp", names[i])
			}
			if _, err := os.Lstat(names[i]); err != nil {
				t.Errorf("reservation %q not present: %v", names[i], err)
			}
		}
		// A direct collision with an existing base name advances to .1 rather
		// than overwriting the existing backup.
		base := path + ".oversized.20260610T040000Z"
		if err := os.WriteFile(base, []byte("backup"), 0o600); err != nil {
			t.Fatal(err)
		}
		// Remove one reservation matching base if present, then reserve again.
		if seen[base] {
			if err := os.Remove(base); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(base, []byte("backup"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		got, err := env.svc.reserveOversizedQuarantinePath(path)
		if err != nil {
			t.Fatalf("reserve over existing base: %v", err)
		}
		if got == base {
			t.Errorf("reserve overwrote/claimed existing base %q", base)
		}
		backup, _ := os.ReadFile(base)
		if !bytes.Equal(backup, []byte("backup")) {
			t.Errorf("existing backup base was overwritten: %q", backup)
		}
	})
}
