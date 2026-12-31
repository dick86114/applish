package publish

import (
	"bytes"
	"encoding/json"
	"errors"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"math"
	"mime"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/dick86114/applish/server/internal/admin"
	"github.com/dick86114/applish/server/internal/auth"
	"github.com/dick86114/applish/server/internal/manifest"
	"github.com/dick86114/applish/server/internal/profile"
)

const (
	maxIconBytes        = 512 << 10
	maxIconBodyOverhead = 256 << 10
	maxProfileBodyBytes = 64 << 10
	maxPatchBodyBytes   = 1 << 20
	maxLoginBodyBytes   = 8 << 10
	maxIconDimension    = 4096
	// defaultLoginBodyReadTimeout bounds how long a client may stall while
	// sending the small admin login JSON body (SetReadDeadline via
	// http.ResponseController). The global HTTP server deliberately has no
	// ReadTimeout because upload endpoints set their own per-request
	// UploadTimeout deadlines and public/static reads may be long-lived.
	defaultLoginBodyReadTimeout = 5 * time.Second
	// adminBlockedLogInterval throttles repeated blocked/busy admin warnings
	// per event/result so a saturated or locked endpoint cannot spam logs.
	adminBlockedLogInterval = 10 * time.Second
	// oversizeDrainTimeout bounds the best-effort drain after MaxBytesReader
	// rejects an oversized JSON body. If the remaining declared/transport
	// bytes are already sent, draining finishes immediately, clears the read
	// deadline and keeps the connection reusable; if the client stops sending,
	// the connection is aborted with Connection: close after this short budget
	// instead of waiting for the login (5s) or small-body (15s) deadline.
	oversizeDrainTimeout = 100 * time.Millisecond
	// oversizeDrainMaxBytes bounds chunked/unknown-length oversized drain work.
	oversizeDrainMaxBytes = 256 << 10
)

type productsResponse struct {
	Products []ProductSummary `json:"products"`
}

type releasesResponse struct {
	Product  string          `json:"product"`
	Profile  profile.Profile `json:"profile"`
	Releases []Release       `json:"releases"`
}

type releaseResponse struct {
	Release Release `json:"release"`
}

type releasePatchResponse struct {
	Release    Release `json:"release"`
	LandingURL string  `json:"landingURL"`
}

type profileResponse struct {
	Profile    profile.Profile `json:"profile"`
	LandingURL string          `json:"landingURL"`
}

type sessionResponse struct {
	Authenticated bool   `json:"authenticated"`
	ExpiresAt     string `json:"expiresAt"`
	CSRFToken     string `json:"csrfToken,omitempty"`
	// Version is the running server build version (main.version stamped via
	// -ldflags from the image build VERSION). Omitted when not configured.
	Version string `json:"version,omitempty"`
}

type loginResponse struct {
	OK        bool   `json:"ok"`
	CSRFToken string `json:"csrfToken"`
}

type adminRollbackResponse struct {
	manifest.Manifest
	LandingURL string `json:"landingURL"`
}

func (h *Handler) adminConfigured() bool {
	return h.adminAuth != nil && h.adminAuth.Configured()
}

func (h *Handler) methodNotAllowed(w http.ResponseWriter, r *http.Request, allow string) {
	w.Header().Set("Allow", allow)
	h.writeAPIError(w, r, apiErr(http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed"))
}

func (h *Handler) requireAdminConfigured(w http.ResponseWriter, r *http.Request) bool {
	if h.adminConfigured() {
		return true
	}
	h.writeAPIError(w, r, apiErr(http.StatusServiceUnavailable, "admin_not_configured", "admin API is not configured on this server"))
	return false
}

type adminIdentity struct {
	expiresAt  time.Time
	viaSession bool
	csrfToken  string
}

type adminAuthFailure struct {
	status  int
	code    string
	message string
	retry   time.Duration
}

func retryAfterSeconds(retry time.Duration) int {
	secs := int(math.Ceil(retry.Seconds()))
	if secs < 1 {
		secs = 1
	}
	return secs
}

func (h *Handler) writeAdminAuthFailure(w http.ResponseWriter, r *http.Request, failure *adminAuthFailure) {
	if failure.retry > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(retryAfterSeconds(failure.retry)))
	}
	h.writeAPIError(w, r, apiErr(failure.status, failure.code, "%s", failure.message))
}

// allowThrottledLog reports whether key may emit a throttled handler warning
// now (at most once per adminBlockedLogInterval). Shared with the admin
// blocked/busy log throttle so a flood cannot spam logs.
func (h *Handler) allowThrottledLog(key string) bool {
	now := h.svc.now()
	h.blockedLogMu.Lock()
	defer h.blockedLogMu.Unlock()
	if h.blockedLogLast == nil {
		h.blockedLogLast = make(map[string]time.Time)
	}
	if last, ok := h.blockedLogLast[key]; ok && now.Sub(last) < adminBlockedLogInterval && !now.Before(last) {
		return false
	}
	h.blockedLogLast[key] = now
	return true
}

func (h *Handler) allowAuthBlockedLog(event string, result admin.LoginBlockReason) bool {
	key := event + ":" + string(result)
	now := h.svc.now()
	h.blockedLogMu.Lock()
	defer h.blockedLogMu.Unlock()
	if h.blockedLogLast == nil {
		h.blockedLogLast = make(map[string]time.Time)
	}
	if last, ok := h.blockedLogLast[key]; ok && now.Sub(last) < adminBlockedLogInterval {
		return false
	}
	h.blockedLogLast[key] = now
	return true
}

func (h *Handler) warnAdminAuthBlocked(event string, reason admin.LoginBlockReason, client string, retry time.Duration, consecutive int) {
	if !h.allowAuthBlockedLog(event, reason) {
		return
	}
	attrs := []any{
		"result", string(reason),
		"client", client,
		"retry_after_seconds", retryAfterSeconds(retry),
	}
	if reason == admin.LoginBlockBusy {
		attrs = append(attrs, "in_flight", h.loginGuard.InFlight())
	} else {
		attrs = append(attrs, "consecutive_failures", consecutive)
	}
	h.log.Warn(event, attrs...)
}

// authenticateAdmin accepts either a valid session cookie or an
// Authorization: Bearer <admin password> header (constant-time verified).
// A valid session cookie takes precedence so mixed requests get the stricter
// cookie protections; Bearer-only callers are exempt from Origin/CSRF checks.
//
// Bearer password verification shares LoginGuard's per-IP/account/global
// limits and redacted failure logs with POST /login, and reserves an atomic
// in-flight attempt before running the bounded Argon2id verifier.
func (h *Handler) authenticateAdmin(r *http.Request) (adminIdentity, *adminAuthFailure) {
	unauthorized := &adminAuthFailure{
		status:  http.StatusUnauthorized,
		code:    "unauthorized",
		message: "management authentication required",
	}
	if c, err := r.Cookie(admin.SessionCookieName); err == nil && c.Value != "" {
		if sess, ok := h.sessions.Get(c.Value); ok {
			return adminIdentity{expiresAt: sess.ExpiresAt, viaSession: true, csrfToken: sess.CSRFToken}, nil
		}
	}
	token, ok := auth.ParseAuthorization(r.Header.Get("Authorization"))
	if !ok {
		return adminIdentity{}, unauthorized
	}
	ip := h.clientIP(r)
	client := clientLogID(ip)
	attempt, allowed, retry, reason := h.loginGuard.BeginWithReason(ip)
	if !allowed {
		if reason == admin.LoginBlockBusy {
			h.warnAdminAuthBlocked("admin bearer authentication busy", reason, client, retry, 0)
			return adminIdentity{}, &adminAuthFailure{
				status:  http.StatusTooManyRequests,
				code:    "rate_limited",
				message: "too many concurrent authentication attempts; try again shortly",
				retry:   retry,
			}
		}
		h.warnAdminAuthBlocked("admin bearer authentication blocked", reason, client, retry, h.loginGuard.ConsecutiveFailures())
		return adminIdentity{}, &adminAuthFailure{
			status:  http.StatusTooManyRequests,
			code:    "rate_limited",
			message: "too many failed login attempts; try again later",
			retry:   retry,
		}
	}
	var valid bool
	func() {
		defer func() { h.loginGuard.Finish(attempt, valid) }()
		valid = h.adminAuth.Verify(token)
	}()
	if !valid {
		h.log.Warn("admin bearer authentication failed",
			"result", "invalid_token",
			"client", client,
			"consecutive_failures", h.loginGuard.ConsecutiveFailures(),
		)
		return adminIdentity{}, unauthorized
	}
	return adminIdentity{expiresAt: h.sessions.Now().Add(admin.SessionTTL)}, nil
}

func (h *Handler) requireAdmin(w http.ResponseWriter, r *http.Request) bool {
	id, failure := h.authenticateAdmin(r)
	if failure != nil {
		h.writeAdminAuthFailure(w, r, failure)
		return false
	}
	if id.viaSession && isUnsafeAdminMethod(r.Method) {
		if !h.validateAdminCookieWrite(w, r, id.csrfToken) {
			return false
		}
	}
	return true
}

// setSessionCookie issues or clears the __Host- session cookie. __Host- cookies
// require Secure, Path=/ and no Domain attribute per the browser spec, so
// Secure is always set (plain-HTTP localhost development is documented as a
// caveat rather than weakening the cookie).
func (h *Handler) setSessionCookie(w http.ResponseWriter, r *http.Request, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     admin.SessionCookieName,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   true,
	})
}

// requireJSONContentType enforces Content-Type: application/json for requests
// that carry a body. Bodyless requests (Content-Length 0 and no chunked
// transfer) are exempt; GET/HEAD read endpoints never reach this helper.
func (h *Handler) requireJSONContentType(w http.ResponseWriter, r *http.Request) bool {
	if r.ContentLength == 0 && len(r.TransferEncoding) == 0 {
		return true
	}
	ct := r.Header.Get("Content-Type")
	if ct == "" {
		h.writeAPIError(w, r, apiErr(http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json"))
		return false
	}
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil || mt != "application/json" {
		h.writeAPIError(w, r, apiErr(http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json"))
		return false
	}
	return true
}

// readJSONBody bounds a small JSON body with a per-request read deadline so a
// slow or stalled client cannot hold a connection/handler indefinitely. The
// deadline is cleared only after the body has been read completely (success);
// on error/timeout the short deadline is kept/expired so net/http's
// finishRequest drain of a keep-alive request cannot hang. login passes its
// stricter 5 s deadline via readJSONBodyWithTimeout; any body-bearing request
// that returns before reaching this helper is still bounded by the default
// deadline set at ServeHTTP entry.
func (h *Handler) readJSONBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, bool) {
	return h.readJSONBodyWithTimeout(w, r, limit, h.effectiveSmallBodyReadTimeout())
}

func (h *Handler) readJSONBodyWithTimeout(w http.ResponseWriter, r *http.Request, limit int64, timeout time.Duration) ([]byte, bool) {
	if timeout <= 0 {
		timeout = h.effectiveSmallBodyReadTimeout()
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(timeout))
	body := http.MaxBytesReader(w, r.Body, limit)
	data, err := io.ReadAll(body)
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			h.settleOversizeJSONBody(w, r, limit)
			h.writeAPIError(w, r, apiErr(http.StatusRequestEntityTooLarge, "payload_too_large", "request body exceeds %d bytes", limit))
			return nil, false
		}
		// Never echo raw network errors (which can contain loopback peer
		// addresses/ports) to clients; log only a sanitized reason server-side.
		message := "failed to read request body"
		reason := "read_error"
		if isReadTimeout(err) {
			message = "request body read timed out"
			reason = "timeout"
		}
		h.log.Warn("request body read failed", "reason", reason, "method", r.Method, "path", r.URL.Path)
		h.writeAPIError(w, r, apiErr(http.StatusBadRequest, "invalid_request", "%s", message))
		return nil, false
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
	return data, true
}

// settleOversizeJSONBody decides whether an oversized JSON request can keep
// its connection after the fixed 413 response. MaxBytesReader has already
// consumed exactly limit+1 bytes from r.Body when it returns MaxBytesError; if
// the remaining declared bytes (or chunked remainder within the bounded
// budget) arrive within oversizeDrainTimeout, the body is exhausted, the
// short deadline is cleared and net/http's finishRequest drain is immediate
// (413 returned immediately, keep-alive reusable). Otherwise abortBodyDrain
// expires the deadline and sets Connection: close so a client that stopped
// after crossing the limit gets the 413 promptly and the socket closes instead
// of waiting for the full login/small-body read deadline.
func (h *Handler) settleOversizeJSONBody(w http.ResponseWriter, r *http.Request, limit int64) {
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(oversizeDrainTimeout))
	drained := false
	if r.ContentLength >= 0 {
		remaining := r.ContentLength - (limit + 1)
		switch {
		case remaining <= 0:
			// Every declared byte was already consumed by MaxBytesReader.
			drained = true
		case remaining <= oversizeDrainMaxBytes:
			n, copyErr := io.CopyN(io.Discard, r.Body, remaining)
			drained = copyErr == nil && n == remaining
		}
	} else {
		lr := &io.LimitedReader{R: r.Body, N: oversizeDrainMaxBytes + 1}
		n, copyErr := io.Copy(io.Discard, lr)
		drained = copyErr == nil && lr.N > 0 && n <= oversizeDrainMaxBytes
	}
	if !drained {
		h.abortBodyDrain(w)
		return
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
}

func (h *Handler) handleAdminLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		h.methodNotAllowed(w, r, "POST")
		return
	}
	if !h.requireAdminConfigured(w, r) {
		return
	}
	if !h.requireJSONContentType(w, r) {
		return
	}
	ip := h.clientIP(r)
	client := clientLogID(ip)
	// Bound slow/stalled login bodies with a per-request read deadline (the
	// body is tiny and capped by MaxBytesReader) and parse it before reserving
	// any LoginGuard in-flight slot: malformed, oversized or slow bodies never
	// hold verification capacity or count as failures. readJSONBodyWithTimeout
	// clears the deadline only after a complete read and keeps it on errors so
	// net/http's finishRequest drain cannot hang on a keep-alive slow body.
	readTimeout := h.loginBodyReadTimeout
	if readTimeout <= 0 {
		readTimeout = defaultLoginBodyReadTimeout
	}
	data, ok := h.readJSONBodyWithTimeout(w, r, maxLoginBodyBytes, readTimeout)
	if !ok {
		return
	}
	var req struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(data, &req); err != nil {
		h.writeAPIError(w, r, apiErr(http.StatusBadRequest, "invalid_request", "request body is not valid JSON"))
		return
	}
	attempt, allowed, retry, reason := h.loginGuard.BeginWithReason(ip)
	if !allowed {
		secs := retryAfterSeconds(retry)
		if reason == admin.LoginBlockBusy {
			h.warnAdminAuthBlocked("admin login busy", reason, client, retry, 0)
			w.Header().Set("Retry-After", strconv.Itoa(secs))
			h.writeAPIError(w, r, apiErr(http.StatusTooManyRequests, "rate_limited", "too many concurrent login attempts; try again shortly"))
			return
		}
		h.warnAdminAuthBlocked("admin login blocked", reason, client, retry, h.loginGuard.ConsecutiveFailures())
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		h.writeAPIError(w, r, apiErr(http.StatusTooManyRequests, "rate_limited", "too many failed login attempts; try again later"))
		return
	}
	var valid bool
	func() {
		defer func() { h.loginGuard.Finish(attempt, valid) }()
		valid = req.Token != "" && h.adminAuth.Verify(req.Token)
	}()
	if !valid {
		h.log.Warn("admin login failed",
			"result", "invalid_token",
			"client", client,
			"consecutive_failures", h.loginGuard.ConsecutiveFailures(),
		)
		h.writeAPIError(w, r, apiErr(http.StatusUnauthorized, "invalid_token", "invalid admin token"))
		return
	}
	sess, err := h.sessions.Create()
	if err != nil {
		h.writeAPIError(w, r, errInternal("create admin session: %v", err))
		return
	}
	h.setSessionCookie(w, r, sess.Token, int(admin.SessionTTL/time.Second))
	h.log.Info("admin login succeeded", "result", "success", "client", client)
	writeJSON(w, http.StatusOK, loginResponse{OK: true, CSRFToken: sess.CSRFToken})
}

func (h *Handler) handleAdminLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		h.methodNotAllowed(w, r, "POST")
		return
	}
	if !h.requireAdminConfigured(w, r) {
		return
	}
	cleared := false
	if c, err := r.Cookie(admin.SessionCookieName); err == nil && c.Value != "" {
		if sess, ok := h.sessions.Get(c.Value); ok {
			// Cookie-session logout is a state-changing request and must
			// satisfy Origin/Referer and CSRF token checks. Pure Bearer
			// callers and requests without a valid session remain idempotent
			// and do not emit a cookie-clearing Set-Cookie header.
			if !h.validateAdminCookieWrite(w, r, sess.CSRFToken) {
				return
			}
			h.sessions.Delete(c.Value)
			cleared = true
		}
	}
	if cleared {
		h.setSessionCookie(w, r, "", -1)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleAdminSession(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdminConfigured(w, r) {
		return
	}
	// Authenticate before the method check so unauthenticated callers always
	// get 401 and cannot probe allowed methods; authenticated wrong methods
	// still return 405 with Allow.
	id, failure := h.authenticateAdmin(r)
	if failure != nil {
		h.writeAdminAuthFailure(w, r, failure)
		return
	}
	if r.Method != http.MethodGet {
		if id.viaSession && isUnsafeAdminMethod(r.Method) && !h.validateAdminCookieWrite(w, r, id.csrfToken) {
			return
		}
		h.methodNotAllowed(w, r, "GET")
		return
	}
	resp := sessionResponse{
		Authenticated: true,
		ExpiresAt:     id.expiresAt.UTC().Format(time.RFC3339),
		Version:       h.version,
	}
	if id.viaSession {
		resp.CSRFToken = id.csrfToken
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *Handler) handleAdminProducts(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdminConfigured(w, r) {
		return
	}
	if !h.requireAdmin(w, r) {
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		h.methodNotAllowed(w, r, "GET, POST")
		return
	}
	if r.Method == http.MethodGet {
		products, err := h.svc.ListProducts()
		if err != nil {
			h.writeAPIError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, productsResponse{Products: products})
		return
	}
	h.handleAdminProductCreate(w, r)
}

func (h *Handler) handleAdminProductCreate(w http.ResponseWriter, r *http.Request) {
	if !h.requireJSONContentType(w, r) {
		return
	}
	data, ok := h.readJSONBody(w, r, maxProfileBodyBytes)
	if !ok {
		return
	}
	var in CreateProductRequest
	if err := json.Unmarshal(data, &in); err != nil {
		h.writeAPIError(w, r, apiErr(http.StatusBadRequest, "invalid_request", "request body is not valid JSON"))
		return
	}
	res, err := h.svc.CreateProduct(in, h.svc.BaseURLForRequest(r))
	if err != nil {
		h.writeAPIError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

func (h *Handler) resolveAdminProduct(w http.ResponseWriter, r *http.Request, product string) bool {
	if !manifest.ValidProduct(product) {
		h.writeAPIError(w, r, apiErr(http.StatusBadRequest, "invalid_product", "product must match ^[a-z0-9][a-z0-9_-]{0,31}$"))
		return false
	}
	if !h.svc.HasProduct(product) {
		h.writeAPIError(w, r, apiErr(http.StatusNotFound, "product_not_found", "product %q is not configured", product))
		return false
	}
	return true
}

// handleAdminProduct routes /api/v1/admin/products/<product>/...
func (h *Handler) handleAdminProduct(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdminConfigured(w, r) {
		return
	}
	// Authenticate (and for cookie sessions validate Origin/CSRF on unsafe
	// methods) before route/method dispatch so every unauthenticated method or
	// path gets the same 401 response instead of leaking 405/404 fingerprints.
	// Authenticated wrong methods still return 405 with Allow.
	if !h.requireAdmin(w, r) {
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/admin/products/")
	segs := strings.Split(rest, "/")
	product := segs[0]

	switch {
	case len(segs) == 2 && segs[1] == "profile":
		if r.Method != http.MethodPut {
			h.methodNotAllowed(w, r, "PUT")
			return
		}
		if !h.resolveAdminProduct(w, r, product) {
			return
		}
		h.handleAdminProfilePut(w, r, product)

	case len(segs) == 2 && segs[1] == "icon":
		if r.Method != http.MethodPost && r.Method != http.MethodDelete {
			h.methodNotAllowed(w, r, "POST, DELETE")
			return
		}
		if !h.resolveAdminProduct(w, r, product) {
			return
		}
		if r.Method == http.MethodPost {
			h.handleAdminIconUpload(w, r, product)
		} else {
			h.handleAdminIconDelete(w, r, product)
		}

	case len(segs) == 2 && segs[1] == "rollback":
		if r.Method != http.MethodPost {
			h.methodNotAllowed(w, r, "POST")
			return
		}
		if !h.resolveAdminProduct(w, r, product) {
			return
		}
		h.handleAdminRollback(w, r, product)

	case len(segs) == 2 && segs[1] == "publish":
		if r.Method != http.MethodPost {
			h.methodNotAllowed(w, r, "POST")
			return
		}
		if !h.resolveAdminProduct(w, r, product) {
			return
		}
		h.handleAdminPublish(w, r, product)

	case len(segs) == 2 && segs[1] == "releases":
		if r.Method != http.MethodGet {
			h.methodNotAllowed(w, r, "GET")
			return
		}
		if !h.resolveAdminProduct(w, r, product) {
			return
		}
		h.handleAdminReleases(w, r, product)

	case len(segs) == 5 && segs[1] == "releases":
		if r.Method != http.MethodGet && r.Method != http.MethodPatch && r.Method != http.MethodDelete {
			h.methodNotAllowed(w, r, "GET, PATCH, DELETE")
			return
		}
		if !h.resolveAdminProduct(w, r, product) {
			return
		}
		platform, channel, version := segs[2], segs[3], segs[4]
		switch r.Method {
		case http.MethodGet:
			h.handleAdminReleaseGet(w, r, product, platform, channel, version)
		case http.MethodPatch:
			h.handleAdminReleasePatch(w, r, product, platform, channel, version)
		default:
			h.handleAdminReleaseDeleteChannel(w, r, product, platform, channel, version)
		}

	case len(segs) == 4 && segs[1] == "releases":
		if r.Method != http.MethodDelete {
			h.methodNotAllowed(w, r, "DELETE")
			return
		}
		if !h.resolveAdminProduct(w, r, product) {
			return
		}
		h.handleAdminReleaseDelete(w, r, product, segs[2], segs[3])

	case len(segs) == 3 && segs[1] == "token" && segs[2] == "rotate":
		if r.Method != http.MethodPost {
			h.methodNotAllowed(w, r, "POST")
			return
		}
		if !h.resolveAdminProduct(w, r, product) {
			return
		}
		h.handleAdminTokenRotate(w, r, product)

	case len(segs) == 2 && segs[1] == "retention":
		if r.Method != http.MethodGet && r.Method != http.MethodPut {
			h.methodNotAllowed(w, r, "GET, PUT")
			return
		}
		if !h.resolveAdminProduct(w, r, product) {
			return
		}
		if r.Method == http.MethodGet {
			h.handleAdminRetentionGet(w, r, product)
		} else {
			h.handleAdminRetentionPut(w, r, product)
		}

	case len(segs) == 2 && segs[1] == "storage":
		if r.Method != http.MethodGet {
			h.methodNotAllowed(w, r, "GET")
			return
		}
		if !h.resolveAdminProduct(w, r, product) {
			return
		}
		h.handleAdminStorageGet(w, r, product)

	case len(segs) == 2 && segs[1] == "cleanup":
		if r.Method != http.MethodPost {
			h.methodNotAllowed(w, r, "POST")
			return
		}
		if !h.resolveAdminProduct(w, r, product) {
			return
		}
		h.handleAdminCleanup(w, r, product)

	case len(segs) == 2 && segs[1] == "sweep":
		if r.Method != http.MethodPost {
			h.methodNotAllowed(w, r, "POST")
			return
		}
		if !h.resolveAdminProduct(w, r, product) {
			return
		}
		h.handleAdminSweep(w, r, product)

	case len(segs) == 2 && segs[1] == "analytics":
		if r.Method != http.MethodGet {
			h.methodNotAllowed(w, r, "GET")
			return
		}
		if !h.resolveAdminProduct(w, r, product) {
			return
		}
		h.handleAdminAnalytics(w, r, product)

	default:
		h.writeAPIError(w, r, apiErr(http.StatusNotFound, "not_found", "unknown endpoint"))
	}
}

func (h *Handler) handleAdminProfilePut(w http.ResponseWriter, r *http.Request, product string) {
	if !h.requireJSONContentType(w, r) {
		return
	}
	data, ok := h.readJSONBody(w, r, maxProfileBodyBytes)
	if !ok {
		return
	}
	var in profile.Input
	if err := json.Unmarshal(data, &in); err != nil {
		h.writeAPIError(w, r, apiErr(http.StatusBadRequest, "invalid_request", "request body is not valid JSON"))
		return
	}
	prof, landingURL, err := h.svc.SaveProfile(product, in, h.svc.BaseURLForRequest(r))
	if err != nil {
		h.writeAPIError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, profileResponse{Profile: prof, LandingURL: landingURL})
}

func (h *Handler) handleAdminIconUpload(w http.ResponseWriter, r *http.Request, product string) {
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" {
		h.abortBodyDrain(w)
		h.writeAPIError(w, r, apiErr(http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be multipart/form-data with a boundary"))
		return
	}
	body := http.MaxBytesReader(w, r.Body, maxIconBytes+maxIconBodyOverhead)
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(h.svc.cfg.UploadTimeout))
	failRead := func(e *APIError) {
		h.abortBodyDrain(w)
		h.writeAPIError(w, r, e)
	}
	mr := multipart.NewReader(body, params["boundary"])
	var data []byte
	seen := false
	for {
		part, perr := mr.NextPart()
		if errors.Is(perr, io.EOF) {
			break
		}
		if perr != nil {
			failRead(mapReadError(perr, h.svc.cfg))
			return
		}
		name := part.FormName()
		if name != "file" {
			_ = part.Close()
			continue
		}
		if seen {
			_ = part.Close()
			failRead(apiErr(http.StatusBadRequest, "duplicate_file", "multipart field \"file\" was sent more than once"))
			return
		}
		seen = true
		buf, rerr := readLimited(part, maxIconBytes)
		_ = part.Close()
		if rerr != nil {
			var mbe *http.MaxBytesError
			if errors.As(rerr, &mbe) {
				failRead(apiErr(http.StatusRequestEntityTooLarge, "payload_too_large", "request body exceeds maximum size"))
				return
			}
			if _, ok := rerr.(tooLargeError); ok {
				failRead(apiErr(http.StatusRequestEntityTooLarge, "icon_too_large", "icon file exceeds maximum size of %d bytes", maxIconBytes))
				return
			}
			if isReadTimeout(rerr) {
				failRead(apiErr(http.StatusBadRequest, "invalid_request", "request body read timed out"))
				return
			}
			failRead(apiErr(http.StatusBadRequest, "malformed_multipart", "failed to read multipart field"))
			return
		}
		data = buf
	}
	// The multipart closing boundary was reached: keep a short drain deadline
	// (not an infinite clear) so epilogue/extra transport bytes cannot hang
	// finishRequest draining. Errors before this point abort the drain.
	h.setUploadDrainDeadline(w)
	if !seen {
		h.writeAPIError(w, r, apiErr(http.StatusBadRequest, "invalid_icon", "multipart field \"file\" is required"))
		return
	}
	if len(data) == 0 {
		h.writeAPIError(w, r, apiErr(http.StatusBadRequest, "empty_icon", "icon file is empty"))
		return
	}
	imgCfg, format, derr := image.DecodeConfig(bytes.NewReader(data))
	if derr != nil {
		h.writeAPIError(w, r, apiErr(http.StatusBadRequest, "invalid_image", "icon file is not a valid PNG or JPEG image"))
		return
	}
	if format != "png" && format != "jpeg" {
		h.writeAPIError(w, r, apiErr(http.StatusBadRequest, "unsupported_icon_type", "icon must be a PNG or JPEG image"))
		return
	}
	if imgCfg.Width <= 0 || imgCfg.Height <= 0 || imgCfg.Width > maxIconDimension || imgCfg.Height > maxIconDimension {
		h.writeAPIError(w, r, apiErr(http.StatusBadRequest, "invalid_icon", "icon dimensions must be between 1 and %d pixels", maxIconDimension))
		return
	}
	ext := "png"
	if format == "jpeg" {
		ext = "jpg"
	}
	prof, landingURL, serr := h.svc.SetIcon(product, data, ext, h.svc.BaseURLForRequest(r))
	if serr != nil {
		h.writeAPIError(w, r, serr)
		return
	}
	writeJSON(w, http.StatusOK, profileResponse{Profile: prof, LandingURL: landingURL})
}

func (h *Handler) handleAdminIconDelete(w http.ResponseWriter, r *http.Request, product string) {
	prof, landingURL, err := h.svc.ClearIcon(product, h.svc.BaseURLForRequest(r))
	if err != nil {
		h.writeAPIError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, profileResponse{Profile: prof, LandingURL: landingURL})
}

func (h *Handler) handleAdminReleases(w http.ResponseWriter, r *http.Request, product string) {
	prof, releases, err := h.svc.ListReleases(product)
	if err != nil {
		h.writeAPIError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, releasesResponse{Product: product, Profile: prof, Releases: releases})
}

func (h *Handler) handleAdminReleaseGet(w http.ResponseWriter, r *http.Request, product, platform, channel, version string) {
	rel, err := h.svc.GetRelease(product, platform, channel, version)
	if err != nil {
		h.writeAPIError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, releaseResponse{Release: rel})
}

type assetPatchJSON struct {
	Arch        string  `json:"arch"`
	Filename    *string `json:"filename"`
	DisplayName *string `json:"displayName"`
}

type releasePatchJSON struct {
	Notes               *string           `json:"notes"`
	Mandatory           *bool             `json:"mandatory"`
	MinSupportedVersion *string           `json:"minSupportedVersion"`
	ReleasePageURL      *string           `json:"releasePageURL"`
	Assets              *[]assetPatchJSON `json:"assets"`
}

func (h *Handler) handleAdminReleasePatch(w http.ResponseWriter, r *http.Request, product, platform, channel, version string) {
	if !h.requireJSONContentType(w, r) {
		return
	}
	data, ok := h.readJSONBody(w, r, maxPatchBodyBytes)
	if !ok {
		return
	}
	var body releasePatchJSON
	if err := json.Unmarshal(data, &body); err != nil {
		h.writeAPIError(w, r, apiErr(http.StatusBadRequest, "invalid_request", "request body is not valid JSON"))
		return
	}
	patch := ReleasePatch{
		Notes:               body.Notes,
		Mandatory:           body.Mandatory,
		MinSupportedVersion: body.MinSupportedVersion,
		ReleasePageURL:      body.ReleasePageURL,
	}
	if body.Assets != nil {
		patches := make([]AssetPatch, 0, len(*body.Assets))
		for _, a := range *body.Assets {
			patches = append(patches, AssetPatch{Arch: a.Arch, Filename: a.Filename, DisplayName: a.DisplayName})
		}
		patch.Assets = &patches
	}
	rel, landingURL, err := h.svc.UpdateRelease(product, platform, channel, version, patch, h.svc.BaseURLForRequest(r))
	if err != nil {
		h.writeAPIError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, releasePatchResponse{Release: rel, LandingURL: landingURL})
}

func (h *Handler) handleAdminRollback(w http.ResponseWriter, r *http.Request, product string) {
	if !h.requireJSONContentType(w, r) {
		return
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
	if req.Product != "" {
		if err := manifest.ValidateProductField(req.Product); err != nil {
			h.writeAPIError(w, r, mapValidationError(err))
			return
		}
		if req.Product != product {
			h.writeAPIError(w, r, apiErr(http.StatusForbidden, "forbidden_product", "request product does not match the URL product"))
			return
		}
	}
	req.Product = product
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
	writeJSON(w, http.StatusOK, adminRollbackResponse{
		Manifest:   m,
		LandingURL: manifest.LandingPath(product),
	})
}
