package publish

import (
	"crypto/subtle"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// isUnsafeAdminMethod reports whether method can change state and therefore
// needs CSRF/Origin checks for cookie-authenticated requests.
func isUnsafeAdminMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	default:
		return true
	}
}

// validateAdminOrigin checks Origin (or Referer when Origin is absent) against
// the configured DIST_BASE_URL, or the request scheme+Host when BaseURL is
// unset. Lax checks are intentionally avoided: a missing Origin without a
// same-origin Referer is rejected for cookie-authenticated writes.
func (h *Handler) validateAdminOrigin(w http.ResponseWriter, r *http.Request) bool {
	if h.adminRequestOriginAllowed(r) {
		return true
	}
	h.writeAPIError(w, r, apiErr(http.StatusForbidden, "csrf_origin_mismatch",
		"cross-origin or missing Origin/Referer header for cookie-authenticated admin request"))
	return false
}

func (h *Handler) adminRequestOriginAllowed(r *http.Request) bool {
	expected, ok := h.expectedAdminOrigin(r)
	if !ok {
		return false
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		got, ok := canonicalHeaderOrigin(origin, false)
		return ok && got == expected
	}
	if referer := strings.TrimSpace(r.Header.Get("Referer")); referer != "" {
		got, ok := canonicalHeaderOrigin(referer, true)
		return ok && got == expected
	}
	return false
}

func (h *Handler) expectedAdminOrigin(r *http.Request) (string, bool) {
	if base := strings.TrimSpace(h.svc.cfg.BaseURL); base != "" {
		if u, err := url.Parse(base); err == nil && u.User == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https") {
			return canonicalOrigin(u.Scheme, u.Host), true
		}
	}
	host := strings.TrimSpace(r.Host)
	if host == "" {
		return "", false
	}
	scheme := "http"
	if requestIsHTTPS(r, h.trustedProxies) {
		scheme = "https"
	}
	return canonicalOrigin(scheme, host), true
}

func canonicalHeaderOrigin(raw string, allowPath bool) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u == nil || u.User != nil || u.Host == "" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	if !allowPath {
		if u.Path != "" && u.Path != "/" {
			return "", false
		}
		if u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
			return "", false
		}
	}
	return canonicalOrigin(scheme, u.Host), true
}

func canonicalOrigin(scheme, hostport string) string {
	scheme = strings.ToLower(strings.TrimSpace(scheme))
	hostport = strings.TrimSpace(hostport)
	host := hostport
	if h, p, err := net.SplitHostPort(hostport); err == nil {
		h = strings.TrimSuffix(strings.ToLower(h), ".")
		if (scheme == "https" && p == "443") || (scheme == "http" && p == "80") {
			if strings.Contains(h, ":") {
				host = "[" + h + "]"
			} else {
				host = h
			}
		} else {
			host = net.JoinHostPort(h, p)
		}
	} else {
		host = strings.ToLower(strings.TrimSuffix(hostport, "."))
	}
	return scheme + "://" + host
}

// validateAdminCSRF compares X-CSRF-Token with the token bound to the
// authenticated session in constant time.
func (h *Handler) validateAdminCSRF(w http.ResponseWriter, r *http.Request, expected string) bool {
	got := r.Header.Get("X-CSRF-Token")
	if expected != "" && len(got) == len(expected) && subtle.ConstantTimeCompare([]byte(got), []byte(expected)) == 1 {
		return true
	}
	h.writeAPIError(w, r, apiErr(http.StatusForbidden, "csrf_token_invalid",
		"missing or invalid X-CSRF-Token header for cookie-authenticated admin write"))
	return false
}

// validateAdminCookieWrite enforces both Origin/Referer and CSRF token checks
// for unsafe requests authenticated by a session cookie. Bearer-authenticated
// callers (no session cookie) bypass this.
func (h *Handler) validateAdminCookieWrite(w http.ResponseWriter, r *http.Request, csrfToken string) bool {
	if !h.validateAdminOrigin(w, r) {
		return false
	}
	return h.validateAdminCSRF(w, r, csrfToken)
}
