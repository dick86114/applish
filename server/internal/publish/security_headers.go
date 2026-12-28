package publish

import (
	"net/http"
	"strings"
)

// Security response headers applied to every response by Handler.ServeHTTP.
//
// Path classes:
//
//   - /admin and /admin/*: the management SPA (HTML shell, assets, manifest,
//     hint pages, redirects and errors). The SPA uses only same-origin
//     scripts/styles plus inline style attributes (React style props), blob:
//     icon previews and data: favicon/manifest icons. The theme bootstrap is
//     an external /admin/theme-init.js file so script-src can stay 'self'.
//   - /p/*: generated static landing pages (inline CSS, data: QR/favicon,
//     self-hosted icons, no JavaScript) and uploaded product icons.
//   - /api/*, /files/*, /manifests/* and any other path: JSON APIs and
//     installer/manifest downloads. They never render as a document.
//
// CORS stays disabled: no Access-Control-* headers are added.
const (
	adminCSP   = "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; connect-src 'self'; font-src 'self'; manifest-src 'self'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'; object-src 'none'"
	landingCSP = "default-src 'none'; style-src 'unsafe-inline'; img-src 'self' data:; script-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'self'; object-src 'none'"
	apiCSP     = "default-src 'none'; frame-ancestors 'none'"

	// permissionsPolicy disables sensitive browser features that none of the
	// applish pages need. Clipboard access is intentionally left enabled for
	// the management console's copy-token buttons.
	permissionsPolicy = "accelerometer=(), camera=(), geolocation=(), gyroscope=(), magnetometer=(), microphone=(), midi=(), payment=(), usb=(), interest-cohort=()"

	// hstsHeaderValue intentionally omits includeSubDomains and preload: the
	// distribution host must not commit sibling subdomains to HSTS.
	hstsHeaderValue = "max-age=31536000"
)

type securityHeaderClass int

const (
	securityHeadersAPI securityHeaderClass = iota
	securityHeadersAdmin
	securityHeadersLanding
)

func securityHeaderClassForPath(p string) securityHeaderClass {
	switch {
	case p == "/admin" || strings.HasPrefix(p, "/admin/"):
		return securityHeadersAdmin
	case strings.HasPrefix(p, "/p/"):
		return securityHeadersLanding
	default:
		return securityHeadersAPI
	}
}

// applySecurityHeaders sets the path-appropriate response headers. It must run
// before the handler writes the response so error responses (4xx/5xx), redirects
// and HEAD responses carry the same policy as successful ones.
func applySecurityHeaders(w http.ResponseWriter, r *http.Request, trusted trustedProxySet) {
	h := w.Header()
	switch securityHeaderClassForPath(r.URL.Path) {
	case securityHeadersAdmin:
		h.Set("Content-Security-Policy", adminCSP)
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
	case securityHeadersLanding:
		h.Set("Content-Security-Policy", landingCSP)
		h.Set("X-Frame-Options", "SAMEORIGIN")
		// strict-origin-when-cross-origin keeps the full Referer for same-origin
		// landing -> /files downloads (download source detection) while only
		// sending the origin cross-origin.
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
	default:
		h.Set("Content-Security-Policy", apiCSP)
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
	}
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Permissions-Policy", permissionsPolicy)
	if requestIsHTTPS(r, trusted) {
		h.Set("Strict-Transport-Security", hstsHeaderValue)
	}
}

// requestScheme returns the request's effective URL scheme. Direct TLS always
// wins: X-Forwarded-Proto is consulted only when the connection is not TLS and
// the direct TCP peer is a trusted reverse proxy (DIST_TRUSTED_PROXIES,
// default loopback; the OpenResty template overwrites the header with
// $scheme). Forwarded headers from an untrusted peer are ignored, and a
// trusted proxy's X-Forwarded-Proto: http cannot downgrade a direct TLS
// connection. HSTS, BaseURL derivation, admin Origin matching and download
// source classification all use this single rule.
func requestScheme(r *http.Request, trusted trustedProxySet) string {
	if r.TLS != nil {
		return "https"
	}
	if !requestFromTrustedProxy(r, trusted) {
		return "http"
	}
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
		return "https"
	}
	return "http"
}

// requestIsHTTPS reports whether the response is being delivered over HTTPS
// according to requestScheme.
func requestIsHTTPS(r *http.Request, trusted trustedProxySet) bool {
	return requestScheme(r, trusted) == "https"
}
