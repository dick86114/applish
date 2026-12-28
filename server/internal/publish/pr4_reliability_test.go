package publish

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/json"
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
	versionDir := filepath.Join(filesDir, "6.6.0")
	if err := os.Symlink(secretPath, filepath.Join(versionDir, "evil.dmg")); err != nil {
		t.Fatal(err)
	}
	// Symlinked intermediate directory.
	if err := os.Symlink(outsideDir, filepath.Join(filesDir, "6.6.1")); err != nil {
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
		"/files/mytoken/mac/6.6.0/evil.dmg",
		"/files/mytoken/mac/6.6.1/secret.dmg",
		"/files/mytoken/mac/6.6.0/pipe.dmg",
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
	if res := doReq(t, http.MethodGet, env.server.URL+"/files/mytoken/mac/6.6.0/"+filename, nil, nil, nil, true); res.status != 200 || !bytes.Equal(res.body, data) {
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
	assetPath := "/files/mytoken/mac/6.6.0/" + filename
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
		"path=/files/mytoken/mac/6.6.0/" + filename,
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
			if elapsed > 2*time.Second {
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
	assetPath := "/files/mytoken/mac/6.6.0/" + filename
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
