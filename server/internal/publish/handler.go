package publish

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/dick86114/applish/server/internal/admin"
	"github.com/dick86114/applish/server/internal/auth"
	"github.com/dick86114/applish/server/internal/config"
	"github.com/dick86114/applish/server/internal/manifest"
)

// Handler is the HTTP API for the distribution publisher:
//
//	GET  /api/v1/health
//	POST /api/v1/publish
//	POST /api/v1/rollback
//
// When Config.ServeStatic is enabled it also serves /manifests/, /files/ and
// /p/ from the data directory (required for whole-host Go deployments and
// local dev/testing; option ① relies on OpenResty static aliases instead).
type Handler struct {
	svc                  *Service
	log                  *slog.Logger
	adminAuth            *admin.Authenticator
	version              string
	sessions             *admin.SessionStore
	loginGuard           *admin.LoginGuard
	loginBodyReadTimeout time.Duration
	smallBodyReadTimeout time.Duration
	trustedProxies       trustedProxySet

	telemetryLimiter       *slidingWindowLimiter
	telemetryGlobalLimiter *fixedWindowLimiter
	downloadDeduper        *fingerprintDeduper
	checkDeduper           *fingerprintDeduper
	downloadLimiter        *slidingWindowLimiter
	downloadGlobalLimiter  *fixedWindowLimiter
	checkLimiter           *slidingWindowLimiter
	checkGlobalLimiter     *fixedWindowLimiter

	// blockedLogMu/blockedLogLast throttle admin blocked/busy warnings so a
	// request flood during a lock or capacity saturation cannot spam logs.
	blockedLogMu   sync.Mutex
	blockedLogLast map[string]time.Time
}

// NewHandler returns a Handler for svc.
func NewHandler(svc *Service, logger *slog.Logger) *Handler {
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	authn, err := admin.NewAuthenticatorWithOptions(admin.AuthenticatorOptions{
		LegacySHA256: svc.cfg.AdminTokenSHA256,
		PasswordHash: svc.cfg.AdminPasswordHash,
		Store:        admin.NewPasswordStore(svc.cfg.DataDir),
		Logger:       logger,
	})
	if err != nil {
		logger.Error("invalid admin password configuration; admin API disabled", "error", err)
		authn, _ = admin.NewAuthenticator("")
	}
	return &Handler{
		svc:                    svc,
		log:                    logger,
		adminAuth:              authn,
		sessions:               admin.NewSessionStore(),
		loginGuard:             admin.NewLoginGuard(),
		loginBodyReadTimeout:   defaultLoginBodyReadTimeout,
		smallBodyReadTimeout:   svc.cfg.SmallBodyReadTimeout,
		trustedProxies:         newTrustedProxySet(svc.cfg.TrustedProxies),
		telemetryLimiter:       newSlidingWindowLimiter(telemetryRatePerMinute, telemetryRateWindow),
		telemetryGlobalLimiter: newFixedWindowLimiter(telemetryGlobalRatePerMinute, telemetryRateWindow),
		downloadDeduper:        newFingerprintDeduper(analyticsDedupeTTL),
		checkDeduper:           newFingerprintDeduper(analyticsDedupeTTL),
		downloadLimiter:        newSlidingWindowLimiter(staticCountRatePerMinute, time.Minute),
		downloadGlobalLimiter:  newFixedWindowLimiter(staticCountGlobalRatePerMinute, time.Minute),
		checkLimiter:           newSlidingWindowLimiter(staticCountRatePerMinute, time.Minute),
		checkGlobalLimiter:     newFixedWindowLimiter(staticCountGlobalRatePerMinute, time.Minute),
		blockedLogLast:         make(map[string]time.Time),
	}
}

type statusRecorder struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (s *statusRecorder) WriteHeader(code int) {
	if !s.wrote {
		s.status = code
		s.wrote = true
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if !s.wrote {
		s.status = http.StatusOK
		s.wrote = true
	}
	return s.ResponseWriter.Write(b)
}

// ReadFrom preserves io.Copy/sendfile zero-copy forwarding for static content
// while still recording the implicit 200 status.
func (s *statusRecorder) ReadFrom(r io.Reader) (int64, error) {
	if !s.wrote {
		s.status = http.StatusOK
		s.wrote = true
	}
	if rf, ok := s.ResponseWriter.(io.ReaderFrom); ok {
		return rf.ReadFrom(r)
	}
	return io.Copy(writerOnly{s.ResponseWriter}, r)
}

// Unwrap allows http.ResponseController to reach the underlying writer (used
// for per-request read deadlines on uploads).
func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// writerOnly hides ReaderFrom/WriterTo implementations to avoid recursion when
// forwarding ReadFrom to a wrapped writer that does not itself implement it.
type writerOnly struct{ io.Writer }

// effectiveSmallBodyReadTimeout returns the configured short request-body read
// deadline, falling back to the production default when a Handler was built
// manually without NewHandler.
func (h *Handler) effectiveSmallBodyReadTimeout() time.Duration {
	if h.smallBodyReadTimeout > 0 {
		return h.smallBodyReadTimeout
	}
	return config.DefaultSmallBodyReadTimeout
}

// requestHasBody reports whether r carries a request body (known non-zero
// Content-Length or a transfer coding such as chunked). Bodyless GET/HEAD
// requests keep no artificial read deadline so idle keep-alive reuse is
// unaffected.
func requestHasBody(r *http.Request) bool {
	return r.ContentLength != 0 || len(r.TransferEncoding) > 0
}

// setUploadDrainDeadline sets a short read deadline after a complete
// multipart read instead of clearing it to infinity. mime/multipart stops at
// the closing boundary without consuming any epilogue or extra transport bytes
// (for example a declared Content-Length one byte above the multipart body or
// a chunked body missing its terminating zero chunk); keeping a short deadline
// makes net/http's finishRequest drain of those bytes fail quickly and close
// the connection instead of hanging forever. The server resets the connection
// deadline to IdleTimeout before waiting for the next keep-alive request.
//
// This deadline is set before post-upload business processing (validation,
// rename/fsync, manifest update). If that processing takes longer than the
// short drain deadline, the read deadline expires and net/http may close the
// connection for keep-alive reuse, but only further READS/draining are
// affected: writing the response itself still succeeds and the client receives
// the normal publish/error result. In that case the connection is simply not
// reused rather than the response being lost.
func (h *Handler) setUploadDrainDeadline(w http.ResponseWriter) {
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(h.effectiveSmallBodyReadTimeout()))
}

// abortBodyDrain is used before returning an early error while the request
// body may still be unread (multipart upload errors and oversized JSON
// bodies): the deadline is expired immediately and Connection: close is set so
// net/http does not spend the remaining upload/small-body deadline draining a
// body the client stopped sending.
func (h *Handler) abortBodyDrain(w http.ResponseWriter) {
	w.Header().Set("Connection", "close")
	_ = http.NewResponseController(w).SetReadDeadline(time.Now())
}

// ServeHTTP implements http.Handler.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
	applySecurityHeaders(rec, r, h.trustedProxies)
	// Every body-bearing request gets a default short read deadline before
	// routing. Early-return paths that never read the body (auth/CT/rate-limit
	// rejections, health GET with Content-Length, unknown /api/, static GET
	// with body, etc.) are therefore still bounded: when net/http drains the
	// unread body for keep-alive reuse, the deadline expires and the connection
	// closes. Upload handlers later override this with UploadTimeout once they
	// accept a multipart body; login overrides it with its stricter 5 s
	// deadline; successful JSON reads clear it and successful multipart reads
	// switch to the short drain deadline via setUploadDrainDeadline (post-read
	// business processing that outlives that short drain deadline only loses
	// keep-alive reuse/connection draining; the response write still succeeds
	// and is delivered normally). Bodyless requests are untouched.
	if requestHasBody(r) {
		_ = http.NewResponseController(rec).SetReadDeadline(time.Now().Add(h.effectiveSmallBodyReadTimeout()))
	}
	panicRecovered := false
	defer func() {
		attrs := []any{
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"duration_ms", time.Since(start).Milliseconds(),
		}
		if panicRecovered {
			attrs = append(attrs, "panic", true)
		}
		// Unified privacy-preserving access log: only successful public
		// static/landing reads (200/206/304 on /files/, /manifests/, /p/) and
		// successful exact-path /api/v1/telemetry (204) omit the client
		// address. Every non-2xx response and every other path (APIs, admin,
		// health, fallbacks, telemetry errors, /api/v1/telemetry/ unknown 404)
		// logs only the redacted trusted-proxy client hash, never the
		// plaintext IP or socket peer. Query strings are not logged.
		if !shouldOmitAccessLogClient(r.URL.Path, rec.status) {
			attrs = append(attrs, "client", clientLogID(h.clientIP(r)))
		}
		h.log.Info("request", attrs...)
	}()
	// Outermost panic recovery for every route (API, admin, static, fallbacks).
	defer func() {
		if p := recover(); p != nil {
			panicRecovered = true
			h.log.Error("panic recovered",
				"method", r.Method,
				"path", r.URL.Path,
				"panic", fmt.Sprint(p),
				"stack", string(debug.Stack()),
			)
			if rec.wrote {
				// Headers or part of the body were already committed. Do not
				// write a second JSON response into the truncated stream;
				// abort the connection via net/http's ErrAbortHandler sentinel
				// so the client sees a failed/truncated transfer instead of a
				// seemingly successful response. The access log records
				// status=500 + panic=true.
				rec.status = http.StatusInternalServerError
				panic(http.ErrAbortHandler)
			}
			// Nothing has been written yet: return the fixed generic JSON 500
			// (same body as internal errors).
			writeJSON(rec, http.StatusInternalServerError, errorResponse{Error: "internal_error", Message: "internal server error"})
		}
	}()

	h.serveHTTP(rec, r)
}

func (h *Handler) serveHTTP(rec *statusRecorder, r *http.Request) {
	w := http.ResponseWriter(rec)
	switch {
	case r.URL.Path == "/api/v1/health":
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			h.writeAPIError(rec, r, apiErr(http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed"))
			return
		}
		writeJSON(rec, http.StatusOK, map[string]string{"status": "ok"})

	case r.URL.Path == "/api/v1/publish":
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			h.writeAPIError(rec, r, apiErr(http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed"))
			return
		}
		h.handlePublish(rec, r)

	case r.URL.Path == "/api/v1/rollback":
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			h.writeAPIError(rec, r, apiErr(http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed"))
			return
		}
		h.handleRollback(rec, r)

	case r.URL.Path == "/api/v1/telemetry":
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			h.writeAPIError(rec, r, apiErr(http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed"))
			return
		}
		h.handleTelemetry(rec, r)

	case r.URL.Path == "/api/v1/admin/login":
		h.handleAdminLogin(rec, r)

	case r.URL.Path == "/api/v1/admin/logout":
		h.handleAdminLogout(rec, r)

	case r.URL.Path == "/api/v1/admin/session":
		h.handleAdminSession(rec, r)

	case r.URL.Path == "/api/v1/admin/products":
		h.handleAdminProducts(rec, r)

	case strings.HasPrefix(r.URL.Path, "/api/v1/admin/products/"):
		h.handleAdminProduct(rec, r)

	case r.URL.Path == "/api/v1/admin" || strings.HasPrefix(r.URL.Path, "/api/v1/admin/"):
		if h.requireAdminConfigured(rec, r) && h.requireAdmin(rec, r) {
			h.writeAPIError(rec, r, apiErr(http.StatusNotFound, "not_found", "unknown endpoint"))
		}

	case r.URL.Path == "/admin" || strings.HasPrefix(r.URL.Path, "/admin/"):
		h.serveAdmin(rec, r)

	default:
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h.writeAPIError(rec, r, apiErr(http.StatusNotFound, "not_found", "unknown endpoint"))
			return
		}
		if h.svc.cfg.ServeStatic {
			h.serveStatic(rec, r)
			return
		}
		h.writeAPIError(rec, r, apiErr(http.StatusNotFound, "not_found", "not found"))
	}
}

func (h *Handler) authenticate(w http.ResponseWriter, r *http.Request) (string, *APIError) {
	token, ok := auth.ParseAuthorization(r.Header.Get("Authorization"))
	if !ok {
		w.Header().Set("WWW-Authenticate", `Bearer realm="app-dist"`)
		return "", apiErr(http.StatusUnauthorized, "unauthorized", "missing or invalid Authorization header")
	}
	product, ok := h.svc.AuthenticateToken(token)
	if !ok {
		w.Header().Set("WWW-Authenticate", `Bearer realm="app-dist"`)
		return "", apiErr(http.StatusUnauthorized, "unauthorized", "invalid token")
	}
	return product, nil
}

type publishResponse struct {
	Product            string           `json:"product"`
	Platform           string           `json:"platform"`
	Channel            string           `json:"channel"`
	Version            string           `json:"version"`
	ManifestURL        string           `json:"manifestURL"`
	VersionManifestURL string           `json:"versionManifestURL"`
	LandingURL         string           `json:"landingURL"`
	Assets             []manifest.Asset `json:"assets"`
}

func (h *Handler) handlePublish(w http.ResponseWriter, r *http.Request) {
	authProduct, aerr := h.authenticate(w, r)
	if aerr != nil {
		h.writeAPIError(w, r, aerr)
		return
	}

	up, uerr := h.readUpload(w, r)
	if uerr != nil {
		h.writeAPIError(w, r, uerr)
		return
	}
	defer up.Cleanup()

	req, err := manifest.ParsePublishRequest(up.manifestData)
	if err != nil {
		h.writeAPIError(w, r, mapValidationError(err))
		return
	}
	if err := manifest.ValidateProductField(req.Product); err != nil {
		h.writeAPIError(w, r, mapValidationError(err))
		return
	}
	if req.Product != authProduct {
		h.writeAPIError(w, r, apiErr(http.StatusForbidden, "forbidden_product", "token is not authorized to publish product %q", req.Product))
		return
	}

	v, err := manifest.ValidatePublish(req, h.svc.cfg.Limits())
	if err != nil {
		h.writeAPIError(w, r, mapValidationError(err))
		return
	}
	if up.historical != nil && *up.historical {
		v.Historical = true
	}
	if up.allowReplace != nil && *up.allowReplace {
		v.AllowReplace = true
	}

	// Match uploaded parts to the declared assets by index.
	for i := range v.Assets {
		if _, ok := up.assets[i]; !ok {
			h.writeAPIError(w, r, apiErr(http.StatusBadRequest, "missing_asset", "multipart field asset-%d is required for %s", i, v.Assets[i].Filename))
			return
		}
	}
	for idx := range up.assets {
		if idx >= len(v.Assets) {
			h.writeAPIError(w, r, apiErr(http.StatusBadRequest, "unexpected_asset", "multipart field asset-%d is not declared in manifest.assets", idx))
			return
		}
	}

	aligned := make([]UploadedAsset, len(v.Assets))
	for i, a := range v.Assets {
		ua := up.assets[i]
		if ua.sha256 != a.SHA256 {
			h.writeAPIError(w, r, apiErr(http.StatusBadRequest, "checksum_mismatch",
				"asset-%d (%s): declared sha256 %s does not match uploaded content (%s)", i, a.Filename, a.SHA256, ua.sha256))
			return
		}
		if a.Size != nil && *a.Size != ua.size {
			h.writeAPIError(w, r, apiErr(http.StatusBadRequest, "size_mismatch",
				"asset-%d (%s): declared size %d does not match uploaded size %d", i, a.Filename, *a.Size, ua.size))
			return
		}
		aligned[i] = UploadedAsset{TempPath: ua.tempPath, SHA256: ua.sha256, Size: ua.size}
	}

	res, perr := h.svc.Publish(PublishInput{
		Validated: v,
		BaseURL:   h.svc.BaseURLForRequest(r),
		Assets:    aligned,
	})
	if perr != nil {
		h.writeAPIError(w, r, perr)
		return
	}

	writeJSON(w, res.Status, publishResponse{
		Product:            res.Manifest.Product,
		Platform:           res.Manifest.Platform,
		Channel:            res.Manifest.Channel,
		Version:            res.Manifest.Version,
		ManifestURL:        res.ManifestURL,
		VersionManifestURL: res.VersionManifestURL,
		LandingURL:         res.LandingURL,
		Assets:             res.Manifest.Assets,
	})
}

func (h *Handler) handleRollback(w http.ResponseWriter, r *http.Request) {
	authProduct, aerr := h.authenticate(w, r)
	if aerr != nil {
		h.writeAPIError(w, r, aerr)
		return
	}

	if ct := r.Header.Get("Content-Type"); ct != "" {
		mt, _, err := mime.ParseMediaType(ct)
		if err != nil || mt != "application/json" {
			h.writeAPIError(w, r, apiErr(http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json"))
			return
		}
	}
	data, ok := h.readJSONBody(w, r, 64<<10)
	if !ok {
		return
	}
	req, err := manifest.ParseRollbackRequest(data)
	if err != nil {
		h.writeAPIError(w, r, mapValidationError(err))
		return
	}
	if err := manifest.ValidateProductField(req.Product); err != nil {
		h.writeAPIError(w, r, mapValidationError(err))
		return
	}
	if req.Product != authProduct {
		h.writeAPIError(w, r, apiErr(http.StatusForbidden, "forbidden_product", "token is not authorized to roll back product %q", req.Product))
		return
	}
	v, err := manifest.ValidateRollbackFields(req)
	if err != nil {
		h.writeAPIError(w, r, mapValidationError(err))
		return
	}

	m, rerr := h.svc.Rollback(v, h.svc.BaseURLForRequest(r))
	if rerr != nil {
		h.writeAPIError(w, r, rerr)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

// serveStatic is the Go static file server enabled by Config.ServeStatic. It
// is required for whole-host Go reverse-proxy deployments (the online
// production form; also local development/testing) so Go serves
// /files/, /manifests/ and /p/ and records download/check counters. Option ①
// (OpenResty static alias) leaves it false and relies on the OpenResty
// template's static locations/edge limits and headers instead.
func (h *Handler) serveStatic(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		h.writeAPIError(w, r, apiErr(http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed"))
		return
	}
	switch {
	case strings.HasPrefix(r.URL.Path, "/manifests/"):
		w.Header().Set("Cache-Control", "no-cache")
		rel := strings.TrimPrefix(r.URL.Path, "/manifests/")
		var hook func()
		if !h.svc.cfg.AnalyticsCountsDisabled && r.Method == http.MethodGet && r.Header.Get("Range") == "" {
			if product, platform, ok := parseAnalyticsCheckPath(rel); ok && h.svc.HasProduct(product) {
				hook = func() { h.countCheck(product, platform, r) }
			}
		}
		h.serveFile(w, r, filepath.Join(h.svc.cfg.DataDir, "manifests"), rel, "no-cache", hook)
	case strings.HasPrefix(r.URL.Path, "/files/"):
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		rel := strings.TrimPrefix(r.URL.Path, "/files/")
		var hook func()
		if !h.svc.cfg.AnalyticsCountsDisabled && r.Method == http.MethodGet && r.Header.Get("Range") == "" {
			if product, platform, version, filename, ok := parseAnalyticsDownloadPath(rel); ok && h.svc.HasProduct(product) {
				hook = func() {
					source := downloadSource(r, h.svc.cfg, h.trustedProxies)
					h.countDownload(product, platform, version, filename, source, r)
				}
			}
		}
		h.serveFile(w, r, filepath.Join(h.svc.cfg.DataDir, "files"), rel, "public, max-age=31536000, immutable", hook)
	case strings.HasPrefix(r.URL.Path, "/p/"):
		rel := strings.TrimPrefix(r.URL.Path, "/p/")
		cacheControl := "no-cache"
		if ext, ok := iconAssetExt(rel); ok {
			// Uploaded product icons are content-addressed; cache them
			// immutably and serve with an explicit image content type.
			cacheControl = "public, max-age=31536000, immutable"
			w.Header().Set("Cache-Control", cacheControl)
			if ext == "png" {
				w.Header().Set("Content-Type", "image/png")
			} else {
				w.Header().Set("Content-Type", "image/jpeg")
			}
		} else {
			w.Header().Set("Cache-Control", cacheControl)
		}
		if rel != "" && !strings.HasSuffix(rel, "/") && !strings.Contains(path.Base(rel), ".") {
			w.Header().Set("Cache-Control", "no-store")
			http.Redirect(w, r, r.URL.Path+"/", http.StatusMovedPermanently)
			return
		}
		if rel == "" || strings.HasSuffix(rel, "/") {
			rel += "index.html"
		}
		h.serveFile(w, r, filepath.Join(h.svc.cfg.DataDir, "public", "p"), rel, cacheControl, nil)
	default:
		h.writeAPIError(w, r, apiErr(http.StatusNotFound, "not_found", "not found"))
	}
}

// serveFile serves one static file. The path components and final file are
// validated with Lstat (no dotfiles, no symbolic links, regular files only)
// before opening. hook, when non-nil, runs only after the final response status
// is known to be 200 (not 206/304/416/errors) and before the body is written;
// it is used for non-blocking analytics counting. Range requests do not attach
// hook at all, so 206 is unreachable in practice; the 206 check in the status
// wrapper is retained defensively for future callers.
func (h *Handler) serveFile(w http.ResponseWriter, r *http.Request, root, rel, cacheControl string, hook func()) {
	rel = strings.TrimPrefix(rel, "/")
	clean := path.Clean("/" + rel)
	if clean == "/" || strings.HasSuffix(clean, "/") {
		h.writeAPIError(w, r, apiErr(http.StatusNotFound, "not_found", "not found"))
		return
	}
	elems := strings.Split(strings.TrimPrefix(clean, "/"), "/")
	f, info, err := openRegularNoSymlink(root, elems...)
	if err != nil {
		h.writeAPIError(w, r, apiErr(http.StatusNotFound, "not_found", "not found"))
		return
	}
	defer f.Close()
	var onStatus func(int)
	if hook != nil {
		onStatus = func(status int) {
			if status == http.StatusOK || status == http.StatusPartialContent {
				hook()
			}
		}
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	serveStaticContent(w, r, info.Name(), info.ModTime(), f, cacheControl, onStatus)
}

// staticCacheControlWriter gates static Cache-Control by the final response
// status: only successful/unchanged 200/206/304 responses keep the configured
// cache policy (immutable for content-addressed assets, no-cache for
// manifests/landing pages); all other statuses (416 Range Not Satisfiable,
// 403/404/405/500, etc.) get no-store so a cache cannot pin an error response
// with a year-long immutable header. It also forwards ReadFrom so large static
// files keep zero-copy/sendfile behavior.
type staticCacheControlWriter struct {
	http.ResponseWriter
	cacheControl string
	wroteHeader  bool
	onStatus     func(int)
}

func (w *staticCacheControlWriter) WriteHeader(status int) {
	if status >= 100 && status < 200 {
		// Informational responses do not commit the final status/headers.
		w.ResponseWriter.WriteHeader(status)
		return
	}
	if !w.wroteHeader {
		w.wroteHeader = true
		switch status {
		case http.StatusOK, http.StatusPartialContent, http.StatusNotModified:
			w.Header().Set("Cache-Control", w.cacheControl)
		default:
			w.Header().Set("Cache-Control", "no-store")
		}
		if w.onStatus != nil {
			w.onStatus(status)
		}
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *staticCacheControlWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

func (w *staticCacheControlWriter) ReadFrom(r io.Reader) (int64, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if rf, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return rf.ReadFrom(r)
	}
	return io.Copy(writerOnly{w.ResponseWriter}, r)
}

func (w *staticCacheControlWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// serveStaticContent always wraps http.ServeContent in the status-gated cache
// writer (even when cacheControl is empty; an empty policy degrades to
// no-store) while preserving Range/206/304/HEAD and security headers.
func serveStaticContent(w http.ResponseWriter, r *http.Request, name string, modtime time.Time, content io.ReadSeeker, cacheControl string, onStatus func(int)) {
	if cacheControl == "" {
		cacheControl = "no-store"
	}
	w.Header().Set("Cache-Control", cacheControl)
	http.ServeContent(&staticCacheControlWriter{ResponseWriter: w, cacheControl: cacheControl, onStatus: onStatus},
		r, name, modtime, content)
}

type errorResponse struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (h *Handler) writeAPIError(w http.ResponseWriter, r *http.Request, err error) {
	var ae *APIError
	if errors.As(err, &ae) {
		if ae.Status == http.StatusInternalServerError {
			// Internal details (paths, OS/IO/parse errors) go to the server log
			// only; clients receive the fixed generic body.
			detail := ae.detail
			if detail == "" {
				detail = ae.Message
			}
			h.log.Error("internal error", "method", r.Method, "path", r.URL.Path, "error", detail)
			writeJSON(w, http.StatusInternalServerError, errorResponse{Error: "internal_error", Message: "internal server error"})
			return
		}
		writeJSON(w, ae.Status, errorResponse{Error: ae.Code, Message: ae.Message})
		return
	}
	// Never echo internal error details to clients; log them server-side
	// (requests never log Authorization headers or bodies).
	h.log.Error("internal error", "method", r.Method, "path", r.URL.Path, "error", err)
	writeJSON(w, http.StatusInternalServerError, errorResponse{Error: "internal_error", Message: "internal server error"})
}

// iconAssetExt reports whether rel (relative to /p/) is a content-addressed
// product icon path (<product>/assets/icon-<sha12>.(png|jpg)) and returns its
// extension ("png" or "jpg").
func iconAssetExt(rel string) (string, bool) {
	elems := strings.Split(rel, "/")
	if len(elems) != 3 || elems[1] != "assets" {
		return "", false
	}
	product := elems[0]
	if !manifest.ValidProduct(product) {
		return "", false
	}
	name := elems[2]
	if !strings.HasPrefix(name, "icon-") {
		return "", false
	}
	rest := strings.TrimPrefix(name, "icon-")
	var sha12, ext string
	switch {
	case strings.HasSuffix(rest, ".png"):
		sha12, ext = strings.TrimSuffix(rest, ".png"), "png"
	case strings.HasSuffix(rest, ".jpg"):
		sha12, ext = strings.TrimSuffix(rest, ".jpg"), "jpg"
	default:
		return "", false
	}
	if len(sha12) != 12 {
		return "", false
	}
	for i := 0; i < len(sha12); i++ {
		c := sha12[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return "", false
		}
	}
	return ext, true
}
