package publish

import (
	"bytes"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dick86114/applish/server/internal/config"
)

// rawEarlyRequestBody sends reqHead plus bodyPrefix on a fresh raw TCP
// connection and reads one HTTP response. It returns the response, body,
// elapsed time, and the request log slice produced while serving it.
func rawEarlyRequestBody(t *testing.T, env *testEnv, method, path, auth string, headers []string, bodyPrefix string) (*http.Response, []byte, time.Duration, string) {
	t.Helper()
	host := strings.TrimPrefix(env.server.URL, "http://")
	conn := dialRawConn(t, env)
	var b strings.Builder
	b.WriteString(method + " " + path + " HTTP/1.1\r\n")
	b.WriteString("Host: " + host + "\r\n")
	b.WriteString("Connection: keep-alive\r\n")
	if auth != "" {
		b.WriteString("Authorization: " + auth + "\r\n")
	}
	for _, h := range headers {
		b.WriteString(h + "\r\n")
	}
	b.WriteString("\r\n")
	b.WriteString(bodyPrefix)
	before := env.logs.String()
	if _, err := io.WriteString(conn, b.String()); err != nil {
		t.Fatalf("write raw request: %v", err)
	}
	resp, body, elapsed, _ := readRawResponse(t, conn, method)
	after := env.logs.String()
	newLogs := after
	if strings.HasPrefix(after, before) {
		newLogs = after[len(before):]
	}
	assertRawConnClosed(t, conn, resp)
	return resp, body, elapsed, newLogs
}

func assertFastHandlerLog(t *testing.T, logs, method, path string, status int) {
	t.Helper()
	pattern := regexp.MustCompile(`msg=request method=` + regexp.QuoteMeta(method) +
		` path=` + regexp.QuoteMeta(path) +
		` status=` + strconv.Itoa(status) +
		` duration_ms=([0-9]+)`)
	m := pattern.FindStringSubmatch(logs)
	if len(m) != 2 {
		t.Errorf("expected completed request log for %s %s status=%d, got:\n%s", method, path, status, logs)
		return
	}
	d, err := strconv.Atoi(m[1])
	// The handler itself returns within the 200ms read deadline; duration_ms is
	// advisory under race/high-load scheduler stalls (observed 1051-1806ms when
	// running concurrently with npm ci), so keep a generous ceiling while the
	// caller separately asserts the wall-clock elapsed bound.
	if err != nil || d > 3000 {
		t.Errorf("handler duration_ms=%q for %s %s is not fast", m[1], method, path)
	}
}

// TestEarlyReturnBodyReadDeadlineBound covers M-B1: every body-bearing request
// gets a default short read deadline at ServeHTTP entry, so handlers that
// return before reading the body still produce a bounded response and close
// the connection instead of hanging net/http's keep-alive drain.
func TestEarlyReturnBodyReadDeadlineBound(t *testing.T) {
	env := adminEnv(t, nil)
	env.handler.smallBodyReadTimeout = 200 * time.Millisecond
	fixedNow := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return fixedNow })

	const adminAuth = "Bearer " + testAdminToken
	const publishAuth = "Bearer " + testTokenMyToken

	cases := []struct {
		name       string
		method     string
		path       string
		auth       string
		headers    []string
		bodyPrefix string
		prepare    func(t *testing.T, env *testEnv)
		wantStatus int
		wantSubstr string
	}{
		{
			name:       "telemetry wrong content-type 415",
			method:     http.MethodPost,
			path:       "/api/v1/telemetry",
			headers:    []string{"Content-Type: text/plain", "Content-Length: 100"},
			wantStatus: http.StatusUnsupportedMediaType,
			wantSubstr: `"error":"unsupported_media_type"`,
		},
		{
			name:   "telemetry rate-limited 429",
			method: http.MethodPost,
			path:   "/api/v1/telemetry",
			headers: []string{
				"Content-Type: application/json", "Content-Length: 100",
			},
			prepare: func(t *testing.T, env *testEnv) {
				key := analyticsSHA256Hex([]byte("telemetry-ip:" + "127.0.0.1"))[:32]
				for i := 0; i < telemetryRatePerMinute+5; i++ {
					if ok, _ := env.handler.telemetryLimiter.Allow(key, fixedNow); !ok {
						return
					}
				}
				t.Fatal("telemetry limiter did not saturate")
			},
			wantStatus: http.StatusTooManyRequests,
			wantSubstr: `"error":"rate_limited"`,
		},
		{
			name:       "public rollback unauthorized 401",
			method:     http.MethodPost,
			path:       "/api/v1/rollback",
			headers:    []string{"Content-Type: application/json", "Content-Length: 100"},
			wantStatus: http.StatusUnauthorized,
			wantSubstr: `"error":"unauthorized"`,
		},
		{
			name:       "public publish unauthorized 401",
			method:     http.MethodPost,
			path:       "/api/v1/publish",
			headers:    []string{"Content-Type: multipart/form-data; boundary=x", "Content-Length: 100"},
			wantStatus: http.StatusUnauthorized,
			wantSubstr: `"error":"unauthorized"`,
		},
		{
			name:       "admin login wrong content-type 415",
			method:     http.MethodPost,
			path:       "/api/v1/admin/login",
			headers:    []string{"Content-Type: text/plain", "Content-Length: 100"},
			wantStatus: http.StatusUnsupportedMediaType,
			wantSubstr: `"error":"unsupported_media_type"`,
		},
		{
			name:       "public publish wrong content-type 415",
			method:     http.MethodPost,
			path:       "/api/v1/publish",
			auth:       publishAuth,
			headers:    []string{"Content-Type: text/plain", "Content-Length: 100"},
			wantStatus: http.StatusUnsupportedMediaType,
			wantSubstr: `"error":"unsupported_media_type"`,
		},
		{
			name:       "admin icon wrong content-type 415",
			method:     http.MethodPost,
			path:       "/api/v1/admin/products/mytoken/icon",
			auth:       adminAuth,
			headers:    []string{"Content-Type: text/plain", "Content-Length: 100"},
			wantStatus: http.StatusUnsupportedMediaType,
			wantSubstr: `"error":"unsupported_media_type"`,
		},
		{
			name:       "admin publish oversized content-length 413",
			method:     http.MethodPost,
			path:       "/api/v1/admin/products/mytoken/publish",
			auth:       adminAuth,
			headers:    []string{"Content-Type: multipart/form-data; boundary=x", "Content-Length: 1073741825"},
			wantStatus: http.StatusRequestEntityTooLarge,
			wantSubstr: `"error":"payload_too_large"`,
		},
		{
			name:       "health GET with unread content-length",
			method:     http.MethodGet,
			path:       "/api/v1/health",
			headers:    []string{"Content-Length: 10"},
			wantStatus: http.StatusOK,
			wantSubstr: `"status":"ok"`,
		},
		{
			name:       "unknown api endpoint 404",
			method:     http.MethodPost,
			path:       "/api/x",
			headers:    []string{"Content-Length: 100"},
			wantStatus: http.StatusNotFound,
			wantSubstr: `"error":"not_found"`,
		},
		{
			// PR-6 auth-before-method: an unauthenticated wrong method is a
			// uniform 401, not a 405 method fingerprint.
			name:       "admin unauthenticated wrong method 401",
			method:     http.MethodDelete,
			path:       "/api/v1/admin/products",
			headers:    []string{"Content-Length: 100"},
			wantStatus: http.StatusUnauthorized,
			wantSubstr: `"error":"unauthorized"`,
		},
		{
			name:       "static GET with unread content-length",
			method:     http.MethodGet,
			path:       "/files/mytoken/mac/6.6.0/missing.dmg",
			headers:    []string{"Content-Length: 10"},
			wantStatus: http.StatusNotFound,
			wantSubstr: `"error":"not_found"`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.prepare != nil {
				tc.prepare(t, env)
			}
			resp, body, elapsed, logs := rawEarlyRequestBody(t, env, tc.method, tc.path, tc.auth, tc.headers, tc.bodyPrefix)
			if elapsed > 2*time.Second {
				t.Errorf("%s response took %v, want bounded by the 200ms entry deadline", tc.name, elapsed)
			}
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("%s status=%d body=%s, want %d", tc.name, resp.StatusCode, body, tc.wantStatus)
			}
			if !strings.Contains(string(body), tc.wantSubstr) {
				t.Errorf("%s body=%s missing %q", tc.name, body, tc.wantSubstr)
			}
			assertFastHandlerLog(t, logs, tc.method, tc.path, tc.wantStatus)
		})
	}
}

func buildIconMultipartBody(t *testing.T, data []byte) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", "icon.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), mw.FormDataContentType()
}

func buildAdminPublishMultipartBody(t *testing.T, data []byte) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range map[string]string{
		"platform": "mac",
		"channel":  "stable",
		"version":  "1.0.0",
		"arch":     "arm64",
	} {
		fw, err := mw.CreateFormField(k)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write([]byte(v)); err != nil {
			t.Fatal(err)
		}
	}
	fw, err := mw.CreateFormFile("file", "MyToken-1.0.0-arm64.dmg")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), mw.FormDataContentType()
}

type rawUploadCase struct {
	name       string
	path       string
	auth       string
	build      func(t *testing.T) ([]byte, string)
	wantStatus int
}

func rawUploadCases() []rawUploadCase {
	return []rawUploadCase{
		{
			name: "public publish",
			path: "/api/v1/publish",
			auth: "Bearer " + testTokenMyToken,
			build: func(t *testing.T) ([]byte, string) {
				data := []byte("raw public publish payload")
				m := macManifest("1.0.0", assetFor("arm64", "MyToken-1.0.0-arm64.dmg", data))
				return buildPublishMultipart(t, m, data)
			},
			wantStatus: http.StatusCreated,
		},
		{
			name: "admin icon",
			path: "/api/v1/admin/products/mytoken/icon",
			auth: "Bearer " + testAdminToken,
			build: func(t *testing.T) ([]byte, string) {
				return buildIconMultipartBody(t, testPNG(t, 2, 2))
			},
			wantStatus: http.StatusOK,
		},
		{
			name: "admin publish",
			path: "/api/v1/admin/products/mytoken/publish",
			auth: "Bearer " + testAdminToken,
			build: func(t *testing.T) ([]byte, string) {
				return buildAdminPublishMultipartBody(t, []byte("raw admin publish payload"))
			},
			wantStatus: http.StatusCreated,
		},
	}
}

// TestMultipartEpilogueDrainBoundedAndKeepAlive covers L-B1: after the closing
// multipart boundary the server keeps a short drain deadline rather than
// clearing it, so an extra declared byte or an unterminated chunked body is
// bounded and closes the connection; a complete upload still succeeds and the
// keep-alive connection remains reusable after idling longer than the short
// drain timeout.
func TestMultipartEpilogueDrainBoundedAndKeepAlive(t *testing.T) {
	for _, tc := range rawUploadCases() {
		t.Run(tc.name+"/extra-content-length-byte", func(t *testing.T) {
			env := adminEnv(t, nil)
			env.handler.smallBodyReadTimeout = 200 * time.Millisecond
			host := strings.TrimPrefix(env.server.URL, "http://")
			body, ct := tc.build(t)
			conn := dialRawConn(t, env)
			head := fmt.Sprintf("POST %s HTTP/1.1\r\nHost: %s\r\nAuthorization: %s\r\nContent-Type: %s\r\nContent-Length: %d\r\nConnection: keep-alive\r\n\r\n",
				tc.path, host, tc.auth, ct, len(body)+1)
			if _, err := io.WriteString(conn, head); err != nil {
				t.Fatal(err)
			}
			if _, err := conn.Write(body); err != nil {
				t.Fatal(err)
			}
			resp, respBody, elapsed, _ := readRawResponse(t, conn, http.MethodPost)
			if elapsed > 2*time.Second {
				t.Errorf("%s extra-CL response took %v, want bounded by short drain deadline", tc.name, elapsed)
			}
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("%s extra-CL status=%d body=%s, want %d", tc.name, resp.StatusCode, respBody, tc.wantStatus)
			}
			assertRawConnClosed(t, conn, resp)
		})

		t.Run(tc.name+"/unterminated-chunked", func(t *testing.T) {
			env := adminEnv(t, nil)
			env.handler.smallBodyReadTimeout = 200 * time.Millisecond
			host := strings.TrimPrefix(env.server.URL, "http://")
			body, ct := tc.build(t)
			conn := dialRawConn(t, env)
			head := fmt.Sprintf("POST %s HTTP/1.1\r\nHost: %s\r\nAuthorization: %s\r\nContent-Type: %s\r\nTransfer-Encoding: chunked\r\nConnection: keep-alive\r\n\r\n%x\r\n",
				tc.path, host, tc.auth, ct, len(body))
			if _, err := io.WriteString(conn, head); err != nil {
				t.Fatal(err)
			}
			if _, err := conn.Write(body); err != nil {
				t.Fatal(err)
			}
			// Deliberately omit the terminating zero chunk.
			if _, err := io.WriteString(conn, "\r\n"); err != nil {
				t.Fatal(err)
			}
			resp, respBody, elapsed, _ := readRawResponse(t, conn, http.MethodPost)
			if elapsed > 2*time.Second {
				t.Errorf("%s unterminated-chunked response took %v, want bounded by short drain deadline", tc.name, elapsed)
			}
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("%s unterminated-chunked status=%d body=%s, want %d", tc.name, resp.StatusCode, respBody, tc.wantStatus)
			}
			assertRawConnClosed(t, conn, resp)
		})

		t.Run(tc.name+"/complete-keepalive-reuse", func(t *testing.T) {
			env := adminEnv(t, nil)
			env.handler.smallBodyReadTimeout = 200 * time.Millisecond
			host := strings.TrimPrefix(env.server.URL, "http://")
			body, ct := tc.build(t)
			conn := dialRawConn(t, env)
			head := fmt.Sprintf("POST %s HTTP/1.1\r\nHost: %s\r\nAuthorization: %s\r\nContent-Type: %s\r\nContent-Length: %d\r\nConnection: keep-alive\r\n\r\n",
				tc.path, host, tc.auth, ct, len(body))
			if _, err := io.WriteString(conn, head); err != nil {
				t.Fatal(err)
			}
			if _, err := conn.Write(body); err != nil {
				t.Fatal(err)
			}
			resp, respBody, elapsed, _ := readRawResponse(t, conn, http.MethodPost)
			if elapsed > 2*time.Second {
				t.Errorf("%s complete upload took %v", tc.name, elapsed)
			}
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("%s complete upload status=%d body=%s, want %d", tc.name, resp.StatusCode, respBody, tc.wantStatus)
			}
			if resp.Close || strings.EqualFold(resp.Header.Get("Connection"), "close") {
				t.Fatalf("%s complete upload unexpectedly closed the keep-alive connection: header=%q close=%v", tc.name, resp.Header.Get("Connection"), resp.Close)
			}
			// Idle longer than the short drain timeout; the server-side IdleTimeout
			// must still allow reuse.
			time.Sleep(300 * time.Millisecond)
			if _, err := io.WriteString(conn, "GET /api/v1/health HTTP/1.1\r\nHost: "+host+"\r\nConnection: keep-alive\r\n\r\n"); err != nil {
				t.Fatalf("write follow-up keep-alive request: %v", err)
			}
			resp2, body2, _, _ := readRawResponse(t, conn, http.MethodGet)
			if resp2.StatusCode != http.StatusOK || !strings.Contains(string(body2), `"status":"ok"`) {
				t.Errorf("%s keep-alive follow-up status=%d body=%s, want 200 health", tc.name, resp2.StatusCode, body2)
			}
		})
	}
}

// TestUploadEarlyErrorAbortsDrain covers L-B4: when an upload fails before the
// body is fully read, the handler expires the deadline immediately and sets
// Connection: close so a client that stops sending cannot pin the connection
// for the remaining (default 10m) UploadTimeout.
func TestUploadEarlyErrorAbortsDrain(t *testing.T) {
	for _, tc := range rawUploadCases() {
		t.Run(tc.name, func(t *testing.T) {
			env := adminEnv(t, func(c *config.Config) {
				c.UploadTimeout = 5 * time.Second
			})
			env.handler.smallBodyReadTimeout = 200 * time.Millisecond
			host := strings.TrimPrefix(env.server.URL, "http://")
			conn := dialRawConn(t, env)
			head := fmt.Sprintf("POST %s HTTP/1.1\r\nHost: %s\r\nAuthorization: %s\r\nContent-Type: multipart/form-data; boundary=bad\r\nContent-Length: 100000\r\nConnection: keep-alive\r\n\r\n",
				tc.path, host, tc.auth)
			// Invalid part header: the multipart parser fails immediately while
			// the client stops sending the remaining body.
			bodyPrefix := "--bad\r\nBad Header Line\r\n\r\nvalue"
			if _, err := io.WriteString(conn, head+bodyPrefix); err != nil {
				t.Fatal(err)
			}
			resp, body, elapsed, _ := readRawResponse(t, conn, http.MethodPost)
			if elapsed > 2*time.Second {
				t.Errorf("%s early upload error response took %v, want immediate drain abort (UploadTimeout is 5s)", tc.name, elapsed)
			}
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("%s early upload error status=%d body=%s, want 400", tc.name, resp.StatusCode, body)
			}
			if !strings.Contains(string(body), `"error":"malformed_multipart"`) || !strings.Contains(string(body), "malformed multipart") {
				t.Errorf("%s early upload error body=%s, want fixed malformed_multipart error", tc.name, body)
			}
			if !resp.Close && !strings.EqualFold(resp.Header.Get("Connection"), "close") {
				t.Errorf("%s early upload error response must advertise Connection: close (header=%q close=%v)", tc.name, resp.Header.Get("Connection"), resp.Close)
			}
			assertRawConnClosed(t, conn, resp)
		})
	}
}

func buildNonManifestMultipartBody(t *testing.T) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormField("historical")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write([]byte("true")); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), mw.FormDataContentType()
}

// TestPublicPublishMissingManifestShortDrainAndReuse covers Low-1: after the
// closing multipart boundary readUpload switches to the short drain deadline
// before validating required fields, so missing_manifest with extra unread
// transport bytes is bounded by the short drain (not UploadTimeout) and
// closes; a complete body returns immediately and keep-alive stays reusable.
func TestPublicPublishMissingManifestShortDrainAndReuse(t *testing.T) {
	env := adminEnv(t, func(c *config.Config) {
		c.UploadTimeout = 5 * time.Second
	})
	env.handler.smallBodyReadTimeout = 200 * time.Millisecond
	host := strings.TrimPrefix(env.server.URL, "http://")
	auth := "Bearer " + testTokenMyToken

	t.Run("missing_manifest/extra-content-length-byte", func(t *testing.T) {
		body, ct := buildNonManifestMultipartBody(t)
		conn := dialRawConn(t, env)
		head := fmt.Sprintf("POST /api/v1/publish HTTP/1.1\r\nHost: %s\r\nAuthorization: %s\r\nContent-Type: %s\r\nContent-Length: %d\r\nConnection: keep-alive\r\n\r\n",
			host, auth, ct, len(body)+1)
		if _, err := io.WriteString(conn, head); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Write(body); err != nil {
			t.Fatal(err)
		}
		resp, respBody, elapsed, _ := readRawResponse(t, conn, http.MethodPost)
		if elapsed > time.Second {
			t.Errorf("missing_manifest extra-CL response took %v, want short drain (~200ms), not UploadTimeout=5s", elapsed)
		}
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("missing_manifest extra-CL status=%d body=%s, want 400", resp.StatusCode, respBody)
		}
		if !strings.Contains(string(respBody), `"error":"missing_manifest"`) {
			t.Errorf("missing_manifest extra-CL body=%s, want missing_manifest", respBody)
		}
		assertRawConnClosed(t, conn, resp)
	})

	t.Run("missing_manifest/unterminated-chunked", func(t *testing.T) {
		body, ct := buildNonManifestMultipartBody(t)
		conn := dialRawConn(t, env)
		head := fmt.Sprintf("POST /api/v1/publish HTTP/1.1\r\nHost: %s\r\nAuthorization: %s\r\nContent-Type: %s\r\nTransfer-Encoding: chunked\r\nConnection: keep-alive\r\n\r\n%x\r\n",
			host, auth, ct, len(body))
		if _, err := io.WriteString(conn, head); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Write(body); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(conn, "\r\n"); err != nil { // omit terminating zero chunk
			t.Fatal(err)
		}
		resp, respBody, elapsed, _ := readRawResponse(t, conn, http.MethodPost)
		if elapsed > time.Second {
			t.Errorf("missing_manifest unterminated-chunked response took %v, want short drain (~200ms), not UploadTimeout=5s", elapsed)
		}
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("missing_manifest unterminated-chunked status=%d body=%s, want 400", resp.StatusCode, respBody)
		}
		if !strings.Contains(string(respBody), `"error":"missing_manifest"`) {
			t.Errorf("missing_manifest unterminated-chunked body=%s, want missing_manifest", respBody)
		}
		assertRawConnClosed(t, conn, resp)
	})

	t.Run("missing_manifest/complete-body-keepalive-reuse", func(t *testing.T) {
		body, ct := buildNonManifestMultipartBody(t)
		conn := dialRawConn(t, env)
		head := fmt.Sprintf("POST /api/v1/publish HTTP/1.1\r\nHost: %s\r\nAuthorization: %s\r\nContent-Type: %s\r\nContent-Length: %d\r\nConnection: keep-alive\r\n\r\n",
			host, auth, ct, len(body))
		if _, err := io.WriteString(conn, head); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Write(body); err != nil {
			t.Fatal(err)
		}
		resp, respBody, elapsed, _ := readRawResponse(t, conn, http.MethodPost)
		if elapsed > time.Second {
			t.Errorf("missing_manifest complete response took %v, want immediate", elapsed)
		}
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(respBody), `"error":"missing_manifest"`) {
			t.Fatalf("missing_manifest complete status=%d body=%s, want 400 missing_manifest", resp.StatusCode, respBody)
		}
		if resp.Close || strings.EqualFold(resp.Header.Get("Connection"), "close") {
			t.Fatalf("missing_manifest complete body unexpectedly closed keep-alive: header=%q close=%v", resp.Header.Get("Connection"), resp.Close)
		}
		time.Sleep(300 * time.Millisecond)
		if _, err := io.WriteString(conn, "GET /api/v1/health HTTP/1.1\r\nHost: "+host+"\r\nConnection: keep-alive\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		resp2, body2, _, _ := readRawResponse(t, conn, http.MethodGet)
		if resp2.StatusCode != http.StatusOK || !strings.Contains(string(body2), `"status":"ok"`) {
			t.Errorf("keep-alive after missing_manifest status=%d body=%s, want 200 health", resp2.StatusCode, body2)
		}
	})

	t.Run("valid_publish/complete-body-keepalive-reuse", func(t *testing.T) {
		data := []byte("low1 valid publish payload")
		m := macManifest("1.0.0", assetFor("arm64", "MyToken-1.0.0-arm64.dmg", data))
		body, ct := buildPublishMultipart(t, m, data)
		conn := dialRawConn(t, env)
		head := fmt.Sprintf("POST /api/v1/publish HTTP/1.1\r\nHost: %s\r\nAuthorization: %s\r\nContent-Type: %s\r\nContent-Length: %d\r\nConnection: keep-alive\r\n\r\n",
			host, auth, ct, len(body))
		if _, err := io.WriteString(conn, head); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Write(body); err != nil {
			t.Fatal(err)
		}
		resp, respBody, elapsed, _ := readRawResponse(t, conn, http.MethodPost)
		if elapsed > time.Second {
			t.Errorf("valid publish complete took %v, want immediate", elapsed)
		}
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("valid publish complete status=%d body=%s, want 201", resp.StatusCode, respBody)
		}
		if resp.Close || strings.EqualFold(resp.Header.Get("Connection"), "close") {
			t.Fatalf("valid publish unexpectedly closed keep-alive: header=%q close=%v", resp.Header.Get("Connection"), resp.Close)
		}
		time.Sleep(300 * time.Millisecond)
		if _, err := io.WriteString(conn, "GET /api/v1/health HTTP/1.1\r\nHost: "+host+"\r\nConnection: keep-alive\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		resp2, body2, _, _ := readRawResponse(t, conn, http.MethodGet)
		if resp2.StatusCode != http.StatusOK || !strings.Contains(string(body2), `"status":"ok"`) {
			t.Errorf("keep-alive after valid publish status=%d body=%s, want 200 health", resp2.StatusCode, body2)
		}
	})
}

// TestOversizedJSONBodyDrainBehavior covers Low-4: oversized JSON bodies keep
// the fixed 413 payload_too_large body/code, but a client that crosses the
// limit and stops sending gets a prompt connection close instead of waiting
// for the login/small-body deadline; a fully sent body gets an immediate 413
// and keeps keep-alive reusable.
func TestOversizedJSONBodyDrainBehavior(t *testing.T) {
	env := adminEnv(t, nil)
	env.handler.loginBodyReadTimeout = 400 * time.Millisecond
	env.handler.smallBodyReadTimeout = 200 * time.Millisecond
	host := strings.TrimPrefix(env.server.URL, "http://")

	t.Run("login/over-limit-then-stop", func(t *testing.T) {
		conn := dialRawConn(t, env)
		head := fmt.Sprintf("POST /api/v1/admin/login HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: 9000\r\nConnection: keep-alive\r\n\r\n", host)
		start := time.Now()
		if _, err := io.WriteString(conn, head); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(conn, strings.Repeat("a", 8200)); err != nil {
			t.Fatal(err)
		}
		resp, respBody, _, _ := readRawResponse(t, conn, http.MethodPost)
		total := time.Since(start)
		if total > 350*time.Millisecond {
			t.Errorf("oversized login stop-send response took %v, want prompt close (login deadline injected 400ms, oversize drain 100ms)", total)
		}
		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("oversized login status=%d body=%s, want 413", resp.StatusCode, respBody)
		}
		if !strings.Contains(string(respBody), `"error":"payload_too_large"`) || !strings.Contains(string(respBody), "request body exceeds 8192 bytes") {
			t.Errorf("oversized login body=%s, want fixed payload_too_large 8192 body", respBody)
		}
		assertRawConnClosed(t, conn, resp)
	})

	t.Run("login/full-body-413-keepalive-reuse", func(t *testing.T) {
		conn := dialRawConn(t, env)
		body := []byte(strings.Repeat("a", 9000))
		head := fmt.Sprintf("POST /api/v1/admin/login HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: keep-alive\r\n\r\n", host, len(body))
		if _, err := io.WriteString(conn, head); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Write(body); err != nil {
			t.Fatal(err)
		}
		resp, respBody, elapsed, _ := readRawResponse(t, conn, http.MethodPost)
		if elapsed > time.Second {
			t.Errorf("full-body oversized login took %v, want immediate 413", elapsed)
		}
		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("full-body oversized login status=%d body=%s, want 413", resp.StatusCode, respBody)
		}
		if !strings.Contains(string(respBody), `"error":"payload_too_large"`) || !strings.Contains(string(respBody), "request body exceeds 8192 bytes") {
			t.Errorf("full-body oversized login body=%s, want fixed payload_too_large 8192 body", respBody)
		}
		if resp.Close || strings.EqualFold(resp.Header.Get("Connection"), "close") {
			t.Fatalf("full-body oversized login unexpectedly closed keep-alive: header=%q close=%v", resp.Header.Get("Connection"), resp.Close)
		}
		time.Sleep(300 * time.Millisecond)
		if _, err := io.WriteString(conn, "GET /api/v1/health HTTP/1.1\r\nHost: "+host+"\r\nConnection: keep-alive\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		resp2, body2, _, _ := readRawResponse(t, conn, http.MethodGet)
		if resp2.StatusCode != http.StatusOK || !strings.Contains(string(body2), `"status":"ok"`) {
			t.Errorf("keep-alive after oversized login status=%d body=%s, want 200 health", resp2.StatusCode, body2)
		}
	})

	t.Run("telemetry/over-limit-then-stop-prompt-close", func(t *testing.T) {
		// Use a larger injected small-body deadline so the assertion clearly
		// distinguishes the ~100ms oversize drain from the full deadline even
		// under CI scheduling jitter.
		env.handler.smallBodyReadTimeout = 400 * time.Millisecond
		conn := dialRawConn(t, env)
		head := fmt.Sprintf("POST /api/v1/telemetry HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: 5000\r\nConnection: keep-alive\r\n\r\n", host)
		start := time.Now()
		if _, err := io.WriteString(conn, head); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(conn, strings.Repeat("a", 4200)); err != nil {
			t.Fatal(err)
		}
		resp, respBody, _, _ := readRawResponse(t, conn, http.MethodPost)
		total := time.Since(start)
		if total > 300*time.Millisecond {
			t.Errorf("oversized telemetry stop-send response took %v, want prompt close (~100ms oversize drain, small timeout injected 400ms)", total)
		}
		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("oversized telemetry status=%d body=%s, want 413", resp.StatusCode, respBody)
		}
		if !strings.Contains(string(respBody), `"error":"payload_too_large"`) || !strings.Contains(string(respBody), "request body exceeds 4096 bytes") {
			t.Errorf("oversized telemetry body=%s, want fixed payload_too_large 4096 body", respBody)
		}
		assertRawConnClosed(t, conn, resp)
	})
}

// TestAdminIconFieldReadTimeoutFixedMessage covers N-B3: the icon upload field
// read timeout uses the same fixed timeout wording/code as the other upload
// paths instead of the generic field failure text.
func TestAdminIconFieldReadTimeoutFixedMessage(t *testing.T) {
	env := adminEnv(t, func(c *config.Config) {
		c.UploadTimeout = 300 * time.Millisecond
	})
	env.handler.smallBodyReadTimeout = 200 * time.Millisecond
	host := strings.TrimPrefix(env.server.URL, "http://")
	conn := dialRawConn(t, env)
	head := fmt.Sprintf("POST /api/v1/admin/products/mytoken/icon HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nContent-Type: multipart/form-data; boundary=slowfield\r\nContent-Length: 1000\r\nConnection: keep-alive\r\n\r\n",
		host, testAdminToken)
	// Complete part header, then stop sending file bytes: readLimited hits the
	// per-request UploadTimeout deadline.
	partHeader := "--slowfield\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.png\"\r\n\r\n"
	if _, err := io.WriteString(conn, head+partHeader); err != nil {
		t.Fatal(err)
	}
	resp, body, elapsed, _ := readRawResponse(t, conn, http.MethodPost)
	if elapsed > 2*time.Second {
		t.Errorf("icon field timeout took %v, want bounded by UploadTimeout", elapsed)
	}
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("icon field timeout status=%d body=%s, want 400", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), `"error":"invalid_request"`) || !strings.Contains(string(body), "request body read timed out") {
		t.Errorf("icon field timeout body=%s, want fixed invalid_request timeout text", body)
	}
	if strings.Contains(string(body), "failed to read multipart field") {
		t.Errorf("icon field timeout body still uses generic field read text: %s", body)
	}
	assertRawConnClosed(t, conn, resp)
}

// TestAdminStaticWhitelistCoversDistribution covers N-B5: every asset
// extension in the built admin dist (or its checked-in public tree when dist is
// absent, as in Go-only CI) must be allowed by adminStaticExtensions.
func TestAdminStaticWhitelistCoversDistribution(t *testing.T) {
	roots := []string{"../../../admin-web/public", "../../../admin-web/dist"}
	scanned := 0
	for _, root := range roots {
		info, err := os.Stat(root)
		if err != nil {
			if os.IsNotExist(err) && strings.HasSuffix(root, "dist") {
				continue
			}
			t.Fatalf("stat %s: %v", root, err)
		}
		if !info.IsDir() {
			t.Fatalf("%s is not a directory", root)
		}
		if err := filepath.WalkDir(root, func(p string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				return nil
			}
			ext := strings.ToLower(filepath.Ext(p))
			if ext == "" || !staticFileExtensionAllowed(ext, adminStaticExtensions) {
				t.Errorf("admin distribution file %s has extension %q outside adminStaticExtensions", p, ext)
			}
			scanned++
			return nil
		}); err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}
	if scanned == 0 {
		t.Fatal("no admin distribution files scanned")
	}
	if _, err := os.Stat("../../../admin-web/dist"); os.IsNotExist(err) {
		t.Logf("admin-web/dist not built; checked %d checked-in public files", scanned)
	}
}

// TestAdminStaticWhitelistMatchesCheckDist keeps the Go admin static
// extension allowlist and the check-dist.mjs dist allowlist identical so a new
// dist asset extension cannot be served without being allowlisted (or slip
// into the bundle without a whitelist update).
func TestAdminStaticWhitelistMatchesCheckDist(t *testing.T) {
	data, err := os.ReadFile("../../../admin-web/scripts/check-dist.mjs")
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	const startMarker = "const allowedStaticExt = new Set(["
	idx := strings.Index(text, startMarker)
	if idx < 0 {
		t.Fatal("check-dist.mjs missing allowedStaticExt allowlist")
	}
	rest := text[idx+len(startMarker):]
	end := strings.Index(rest, "]);")
	if end < 0 {
		t.Fatal("check-dist.mjs allowedStaticExt allowlist unterminated")
	}
	re := regexp.MustCompile(`'(\.[a-z0-9]+)'`)
	got := map[string]bool{}
	for _, m := range re.FindAllStringSubmatch(rest[:end], -1) {
		got[m[1]] = true
	}
	if !reflect.DeepEqual(got, adminStaticExtensions) {
		t.Errorf("check-dist.mjs allowedStaticExt = %v, want Go adminStaticExtensions = %v", got, adminStaticExtensions)
	}
}

// TestRootSymlinkDefense covers L-B3/N-B7 root symlink behavior: a symlinked
// admin static root yields the 503 install hint, symlinked DataDir
// subdirectories (files/manifests/public/p) yield 404, while DataDir itself
// being a symlink still works normally.
func TestRootSymlinkDefense(t *testing.T) {
	t.Run("admin-static-root-symlink", func(t *testing.T) {
		realDir, _, _ := writeAdminDist(t)
		link := filepath.Join(t.TempDir(), "admin-root-link")
		if err := os.Symlink(realDir, link); err != nil {
			t.Fatal(err)
		}
		env := adminEnv(t, func(c *config.Config) {
			c.ServeStatic = false
			c.AdminStaticDir = link
		})
		res := env.apiReq(t, http.MethodGet, "/admin/", nil, "", nil, nil)
		if res.status != http.StatusServiceUnavailable {
			t.Fatalf("admin root symlink status=%d body=%s, want 503 install hint", res.status, res.body)
		}
		if !strings.Contains(string(res.body), "管理后台尚未安装") || strings.Contains(string(res.body), "MyToken Admin") {
			t.Errorf("admin root symlink body=%s, want install hint without SPA content", res.body)
		}
	})

	t.Run("static-roots-symlink", func(t *testing.T) {
		env := newTestEnv(t, nil)
		outside := t.TempDir()
		secret := []byte("ROOT-SYMLINK-TOP-SECRET")
		roots := []struct {
			rel, urlPath, secretRel string
		}{
			{"files", "/files/mytoken/mac/6.6.0/MyToken-6.6.0-arm64.dmg", "mytoken/mac/6.6.0/MyToken-6.6.0-arm64.dmg"},
			{"manifests", "/manifests/mytoken/mac/stable/latest.json", "mytoken/mac/stable/latest.json"},
			{filepath.Join("public", "p"), "/p/mytoken/", "mytoken/index.html"},
		}
		for _, root := range roots {
			target := filepath.Join(outside, root.rel)
			secretPath := filepath.Join(target, filepath.FromSlash(root.secretRel))
			if err := os.MkdirAll(filepath.Dir(secretPath), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(secretPath, secret, 0o644); err != nil {
				t.Fatal(err)
			}
			dataRoot := filepath.Join(env.cfg.DataDir, root.rel)
			if err := os.RemoveAll(dataRoot); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(dataRoot), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, dataRoot); err != nil {
				t.Fatal(err)
			}
		}
		for _, root := range roots {
			res := doReq(t, http.MethodGet, env.server.URL+root.urlPath, nil, nil, nil, true)
			if res.status != http.StatusNotFound {
				t.Errorf("symlinked root %s GET %s status=%d body=%s, want 404", root.rel, root.urlPath, res.status, res.body)
			}
			if bytes.Contains(res.body, secret) {
				t.Errorf("symlinked root %s leaked secret content: %s", root.rel, res.body)
			}
		}
	})

	t.Run("data-dir-symlink-unaffected", func(t *testing.T) {
		realData := t.TempDir()
		linkData := filepath.Join(t.TempDir(), "data-link")
		if err := os.Symlink(realData, linkData); err != nil {
			t.Fatal(err)
		}
		cfg := config.Config{
			DataDir:     linkData,
			BaseURL:     testBaseURL,
			Tokens:      map[string]string{"mytoken": testTokenMyToken},
			ServeStatic: true,
		}
		// Tokens must be hashed; NewService expects config.Tokens to be hashes.
		cfg.Tokens["mytoken"] = sha256Hex([]byte(testTokenMyToken))
		svc, err := NewService(cfg, nil)
		if err != nil {
			t.Fatalf("NewService with symlinked DataDir: %v", err)
		}
		defer svc.Close()
		dir := filepath.Join(realData, "files", "mytoken", "mac", "6.6.0")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		payload := []byte("data-dir symlink works payload")
		filename := "MyToken-6.6.0-arm64.dmg"
		if err := os.WriteFile(filepath.Join(dir, filename), payload, 0o644); err != nil {
			t.Fatal(err)
		}
		h := NewHandler(svc, nil)
		req := httptest.NewRequest(http.MethodGet, "/files/mytoken/mac/6.6.0/"+filename, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), payload) {
			t.Fatalf("DataDir symlink static GET status=%d body=%q, want 200 payload", rec.Code, rec.Body.String())
		}
	})
}

// TestDefaultDeadlinesAndLargeAdminJSON regresses the configured defaults and
// an admin JSON write near the 1 MiB PATCH cap: uploads keep the 10m
// UploadTimeout, login keeps its 5s deadline, the entry/small timeout is 15s,
// and a large valid PATCH body still succeeds and preserves keep-alive reuse.
func TestDefaultDeadlinesAndLargeAdminJSON(t *testing.T) {
	env := adminEnv(t, nil)
	if got := env.svc.cfg.UploadTimeout; got != config.DefaultUploadTimeout {
		t.Errorf("default UploadTimeout = %v, want %v", got, config.DefaultUploadTimeout)
	}
	if got := env.svc.cfg.SmallBodyReadTimeout; got != config.DefaultSmallBodyReadTimeout {
		t.Errorf("default SmallBodyReadTimeout = %v, want %v", got, config.DefaultSmallBodyReadTimeout)
	}
	if got := env.handler.loginBodyReadTimeout; got != defaultLoginBodyReadTimeout {
		t.Errorf("default loginBodyReadTimeout = %v, want %v", got, defaultLoginBodyReadTimeout)
	}
	now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.publishMacAt(t, now, "6.6.0", "arm64", "MyToken-6.6.0-arm64.dmg", []byte("large admin patch fixture"))

	notes := strings.Repeat("n", 90_000)
	body := []byte(`{"notes":"` + notes + `"}`)
	host := strings.TrimPrefix(env.server.URL, "http://")
	conn := dialRawConn(t, env)
	head := fmt.Sprintf("PATCH /api/v1/admin/products/mytoken/releases/mac/stable/6.6.0 HTTP/1.1\r\n"+
		"Host: %s\r\n"+
		"Authorization: Bearer %s\r\n"+
		"Content-Type: application/json\r\n"+
		"Content-Length: %d\r\n"+
		"Connection: keep-alive\r\n\r\n", host, testAdminToken, len(body))
	if _, err := io.WriteString(conn, head); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(body); err != nil {
		t.Fatal(err)
	}
	resp, respBody, elapsed, _ := readRawResponse(t, conn, http.MethodPatch)
	if elapsed > 2*time.Second {
		t.Errorf("large admin PATCH took %v, want fast", elapsed)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("large admin PATCH status=%d body=%s, want 200", resp.StatusCode, respBody)
	}
	if !strings.Contains(string(respBody), `"6.6.0"`) {
		t.Errorf("large admin PATCH body missing release version: %s", respBody[:min(len(respBody), 200)])
	}
	if resp.Close || strings.EqualFold(resp.Header.Get("Connection"), "close") {
		t.Errorf("large admin PATCH unexpectedly closed keep-alive connection: header=%q close=%v", resp.Header.Get("Connection"), resp.Close)
	}
	// Keep-alive reuse after the large JSON body.
	if _, err := io.WriteString(conn, "GET /api/v1/health HTTP/1.1\r\nHost: "+host+"\r\nConnection: keep-alive\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp2, body2, _, _ := readRawResponse(t, conn, http.MethodGet)
	if resp2.StatusCode != http.StatusOK || !strings.Contains(string(body2), `"status":"ok"`) {
		t.Errorf("keep-alive after large admin PATCH status=%d body=%s", resp2.StatusCode, body2)
	}
}

// TestEffectiveSmallBodyReadTimeoutFallback covers N-B1: a manually built
// Handler with a non-positive small-body timeout falls back to the production
// 15s default rather than the 5s login timeout.
func TestEffectiveSmallBodyReadTimeoutFallback(t *testing.T) {
	h := &Handler{}
	if got := h.effectiveSmallBodyReadTimeout(); got != config.DefaultSmallBodyReadTimeout {
		t.Errorf("zero smallBodyReadTimeout fallback = %v, want %v", got, config.DefaultSmallBodyReadTimeout)
	}
	h.smallBodyReadTimeout = -time.Second
	if got := h.effectiveSmallBodyReadTimeout(); got != config.DefaultSmallBodyReadTimeout {
		t.Errorf("negative smallBodyReadTimeout fallback = %v, want %v", got, config.DefaultSmallBodyReadTimeout)
	}
	h.smallBodyReadTimeout = 2 * time.Second
	if got := h.effectiveSmallBodyReadTimeout(); got != 2*time.Second {
		t.Errorf("configured smallBodyReadTimeout = %v, want 2s", got)
	}
}

// TestReadJSONBodyWithTimeoutZeroFallsBackEndToEnd covers the PR-4 nit 4
// fallback path end-to-end: calling readJSONBodyWithTimeout with timeout<=0
// uses the Handler's effective small-body timeout (not the login timeout and
// not an unbounded read), so an accepted fast body succeeds and a stalled body
// is bounded by that effective timeout and returns the fixed timeout error.
func TestReadJSONBodyWithTimeoutZeroFallsBackEndToEnd(t *testing.T) {
	env := newTestEnv(t, nil)
	prev := env.handler.smallBodyReadTimeout
	env.handler.smallBodyReadTimeout = 120 * time.Millisecond
	defer func() { env.handler.smallBodyReadTimeout = prev }()

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, ok := env.handler.readJSONBodyWithTimeout(w, r, 1024, 0)
		if !ok {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	}))
	defer ts.Close()

	// Fast body within the effective short timeout succeeds.
	resp, err := http.Post(ts.URL, "application/json", strings.NewReader(`{"ok":true}`))
	if err != nil {
		t.Fatalf("fast POST: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != `{"ok":true}` {
		t.Fatalf("fast POST status=%d body=%q", resp.StatusCode, body)
	}

	// Stalled body after partial JSON is bounded by the effective 120ms
	// timeout (fallback used), not an unbounded read or the 15s default.
	pr, pw := io.Pipe()
	req, err := http.NewRequest(http.MethodPost, ts.URL, pr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	go func() {
		_, _ = pw.Write([]byte(`{"partial":`))
		time.Sleep(800 * time.Millisecond)
		_ = pw.Close()
	}()
	start := time.Now()
	resp, err = http.DefaultClient.Do(req)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("stalled POST transport: %v", err)
	}
	body, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	_ = pr.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("stalled POST status=%d body=%s, want 400", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "request body read timed out") {
		t.Errorf("stalled POST body=%s, want fixed timeout message", body)
	}
	if elapsed > 3*time.Second {
		t.Errorf("stalled POST took %v, timeout<=0 fallback was not bounded by effective small timeout (120ms)", elapsed)
	}
	if elapsed < 100*time.Millisecond {
		t.Errorf("stalled POST returned in %v before effective timeout 120ms", elapsed)
	}
}

// TestAnalyticsConvergeInstallsGenerationFence covers C Low-4 for
// convergeInstallsAfterWrite: when new telemetry arrives while a trimmed
// snapshot is being encoded, the generation mismatch must prevent the stale
// convergence from overwriting live state; the next flush persists the new
// install and memory matches disk.
func TestAnalyticsConvergeInstallsGenerationFence(t *testing.T) {
	env := newTestEnv(t, func(c *config.Config) {
		c.AnalyticsMaxFileBytes = 1024
		c.AnalyticsFlushBatch = 100000
		c.AnalyticsSyncWrites = false
	})
	var nanos atomic.Int64
	base := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	nanos.Store(base.UnixNano())
	env.svc.setNow(func() time.Time { return time.Unix(0, nanos.Load()).UTC() })

	longText := strings.Repeat("x", 32)
	for i := 0; i < 12; i++ {
		nanos.Add(int64(time.Second))
		body := telemetryMapWith(map[string]any{
			"installId": fmt.Sprintf("install-%016d", i),
			"osVersion": longText,
			"locale":    longText,
		})
		if res := env.postTelemetry(t, body, nil); res.status != http.StatusNoContent {
			t.Fatalf("telemetry %d status=%d body=%s", i, res.status, res.body)
		}
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	testConvergeInstallsBeforeRecheck = func(product string) {
		if product != "mytoken" {
			return
		}
		once.Do(func() {
			close(entered)
			<-release
		})
	}
	t.Cleanup(func() { testConvergeInstallsBeforeRecheck = nil })

	flushDone := make(chan error, 1)
	go func() { flushDone <- env.svc.FlushAnalytics() }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("convergeInstallsAfterWrite was not reached (fixture did not exceed the 1024-byte cap)")
	}

	// Concurrent write while the trimmed snapshot is encoding.
	nanos.Add(int64(time.Second))
	newID := "concurrent-install-000001"
	newKey := expectInstallKey(newID)
	if res := env.postTelemetry(t, telemetryMapWith(map[string]any{
		"installId": newID,
		"osVersion": longText,
		"locale":    longText,
	}), nil); res.status != http.StatusNoContent {
		t.Fatalf("concurrent telemetry status=%d body=%s", res.status, res.body)
	}
	close(release)
	select {
	case err := <-flushDone:
		if err != nil {
			t.Fatalf("first FlushAnalytics: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("first FlushAnalytics did not finish")
	}
	testConvergeInstallsBeforeRecheck = nil

	env.flushAnalytics()
	disk := readInstallsDoc(t, analyticsInstallsFilePath(env, "mytoken"))
	if _, ok := disk.Installs[newKey]; !ok {
		t.Errorf("concurrent install %s was lost from disk after generation-fenced convergence", newKey)
	}

	env.svc.analytics.mu.Lock()
	ps := env.svc.analytics.products["mytoken"]
	var memInstalls map[string]analyticsInstall
	if ps != nil {
		memInstalls = cloneAnalyticsInstalls(ps.installs).Installs
	}
	env.svc.analytics.mu.Unlock()
	if !reflect.DeepEqual(memInstalls, disk.Installs) {
		t.Errorf("installs memory != disk after final flush: memory keys=%d disk keys=%d", len(memInstalls), len(disk.Installs))
	}
}

// TestAnalyticsConvergeDailyGenerationFence covers C Low-4 for
// convergeDailyAfterWrite with the same barrier/concurrent-write pattern.
func TestAnalyticsConvergeDailyGenerationFence(t *testing.T) {
	env := newTestEnv(t, func(c *config.Config) {
		c.AnalyticsMaxFileBytes = 1024
		c.AnalyticsMaxActive = 100
		c.AnalyticsFlushBatch = 100000
		c.AnalyticsSyncWrites = false
	})
	fixedNow := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return fixedNow })
	date := analyticsDayKey(fixedNow)

	ids := make([]string, 0, 30)
	var maxKey string
	for i := 0; i < 30; i++ {
		id := fmt.Sprintf("daily-install-%016d", i)
		ids = append(ids, id)
		if k := expectInstallKey(id); k > maxKey {
			maxKey = k
		}
		if res := env.postTelemetry(t, telemetryMapWith(map[string]any{"installId": id}), nil); res.status != http.StatusNoContent {
			t.Fatalf("telemetry %d status=%d body=%s", i, res.status, res.body)
		}
	}
	// Pick a concurrent install whose hashed key sorts above every existing
	// key so encodeDailyBounded keeps it when trimming Active to the byte cap.
	newID := ""
	for attempt := 0; attempt < 5000; attempt++ {
		candidate := fmt.Sprintf("daily-concurrent-%016d", attempt)
		if expectInstallKey(candidate) > maxKey {
			newID = candidate
			break
		}
	}
	if newID == "" {
		t.Fatal("could not find a concurrent install key above the existing max")
	}
	newKey := expectInstallKey(newID)

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	testConvergeDailyBeforeRecheck = func(product, gotDate string) {
		if product != "mytoken" || gotDate != date {
			return
		}
		once.Do(func() {
			close(entered)
			<-release
		})
	}
	t.Cleanup(func() { testConvergeDailyBeforeRecheck = nil })

	flushDone := make(chan error, 1)
	go func() { flushDone <- env.svc.FlushAnalytics() }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("convergeDailyAfterWrite was not reached (fixture did not exceed the 1024-byte cap)")
	}

	if res := env.postTelemetry(t, telemetryMapWith(map[string]any{"installId": newID}), nil); res.status != http.StatusNoContent {
		t.Fatalf("concurrent telemetry status=%d body=%s", res.status, res.body)
	}
	close(release)
	select {
	case err := <-flushDone:
		if err != nil {
			t.Fatalf("first FlushAnalytics: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("first FlushAnalytics did not finish")
	}
	testConvergeDailyBeforeRecheck = nil

	env.flushAnalytics()
	dailyPath := analyticsDailyFilePath(env, "mytoken", fixedNow)
	disk := readDailyDoc(t, dailyPath)
	if disk.Active[newKey] != "6.6.0" {
		t.Errorf("concurrent daily active key %s lost from disk (active keys=%d)", newKey, len(disk.Active))
	}

	env.svc.analytics.mu.Lock()
	ps := env.svc.analytics.products["mytoken"]
	var memActive map[string]string
	if ps != nil && ps.daily[date] != nil {
		memActive = cloneAnalyticsDaily(ps.daily[date].doc).Active
	}
	env.svc.analytics.mu.Unlock()
	if !reflect.DeepEqual(memActive, disk.Active) {
		t.Errorf("daily Active memory != disk after final flush: memory keys=%d disk keys=%d", len(memActive), len(disk.Active))
	}
}

// TestKnownVersionsInvalidateDuringScanRescans covers C Low-4 for
// knownVersionsGen: invalidating while a manifest scan is in flight prevents
// the stale result from being cached; the next check misses the cache and
// rescans.
func TestKnownVersionsInvalidateDuringScanRescans(t *testing.T) {
	env := newTestEnv(t, nil)
	var scans atomic.Int32
	testKnownVersionsScanBeforeCache = func(product string) {
		if product != "mytoken" {
			return
		}
		if scans.Add(1) == 1 {
			env.svc.analytics.invalidateKnownVersions(product)
		}
	}
	t.Cleanup(func() { testKnownVersionsScanBeforeCache = nil })

	if got := env.svc.analytics.isKnownPublishedVersion("mytoken", "mac", "6.6.0"); got {
		t.Fatalf("isKnownPublishedVersion on empty manifests = true, want false")
	}
	if got := scans.Load(); got != 1 {
		t.Fatalf("manifest scans after first lookup = %d, want 1", got)
	}
	if _, cached := env.svc.analytics.knownVersions["mytoken"]; cached {
		t.Fatal("scan racing with invalidateKnownVersions must not populate knownVersions cache")
	}

	if got := env.svc.analytics.isKnownPublishedVersion("mytoken", "mac", "6.6.0"); got {
		t.Fatalf("second isKnownPublishedVersion on empty manifests = true, want false")
	}
	if got := scans.Load(); got != 2 {
		t.Fatalf("manifest scans after invalidated scan = %d, want 2 (cache miss/rescan)", got)
	}
	// Third lookup should hit the cache populated by the second (un-invalidated)
	// scan.
	if got := env.svc.analytics.isKnownPublishedVersion("mytoken", "mac", "6.6.0"); got {
		t.Fatalf("third isKnownPublishedVersion on empty manifests = true, want false")
	}
	if got := scans.Load(); got != 2 {
		t.Fatalf("manifest scans after cached lookup = %d, want 2", got)
	}
}
