package publish

import "strings"

// maxVersionLength bounds the build version echoed by the admin session API.
// It matches the Dockerfile VERSION allowlist (A-Z a-z 0-9 . _ + -) so a
// malformed or unexpectedly injected build value is omitted instead of being
// surfaced to the admin console.
const maxVersionLength = 64

// sanitizeVersion trims a build version and returns it only when it is
// non-empty, at most maxVersionLength bytes and made up solely of the
// characters allowed by the image build's VERSION guard. Anything else is
// treated as "not configured" (empty string).
func sanitizeVersion(version string) string {
	v := strings.TrimSpace(version)
	if v == "" || len(v) > maxVersionLength {
		return ""
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case c >= 'A' && c <= 'Z':
		case c >= 'a' && c <= 'z':
		case c >= '0' && c <= '9':
		case c == '.' || c == '_' || c == '+' || c == '-':
		default:
			return ""
		}
	}
	return v
}

// SetVersion sets the running server build version reported by the read-only
// admin session endpoint (GET /api/v1/admin/session). The value comes from
// main.version stamped at build time via -ldflags "-X main.version=<version>"
// — the same build-arg VERSION used for the binary, startup log and OCI image
// label. Invalid values are ignored (the session response omits "version").
func (h *Handler) SetVersion(version string) {
	h.version = sanitizeVersion(version)
}
