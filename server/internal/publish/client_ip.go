package publish

import (
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/http"
	"strings"
)

// trustedProxySet holds CIDR networks whose X-Real-IP / X-Forwarded-For
// headers are trusted. Defaults to loopback only when unset.
type trustedProxySet struct {
	nets []*net.IPNet
}

func newTrustedProxySet(entries []string) trustedProxySet {
	if len(entries) == 0 {
		entries = []string{"127.0.0.0/8", "::1/128"}
	}
	var out trustedProxySet
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if !strings.Contains(entry, "/") {
			ip := net.ParseIP(entry)
			if ip == nil {
				continue
			}
			if v4 := ip.To4(); v4 != nil {
				ip = v4
				entry += "/32"
			} else {
				entry += "/128"
			}
		}
		_, network, err := net.ParseCIDR(entry)
		if err != nil {
			continue
		}
		out.nets = append(out.nets, network)
	}
	return out
}

func (t trustedProxySet) contains(ip net.IP) bool {
	if ip == nil {
		return false
	}
	for _, network := range t.nets {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

// trustsRemote reports whether remoteAddr (host:port or bare host) is one of
// the configured trusted proxies.
func (t trustedProxySet) trustsRemote(remoteAddr string) bool {
	peer := parseIPHost(remoteAddr)
	return peer != nil && t.contains(peer)
}

// requestFromTrustedProxy reports whether r's direct TCP peer is a trusted
// proxy, i.e. whether X-Forwarded-Proto / Host forwarding metadata may be used
// for base-URL and scheme decisions.
func requestFromTrustedProxy(r *http.Request, trusted trustedProxySet) bool {
	return trusted.trustsRemote(r.RemoteAddr)
}

func parseIPHost(raw string) net.IP {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if host, _, err := net.SplitHostPort(raw); err == nil {
		raw = host
	}
	raw = strings.TrimPrefix(strings.TrimSuffix(raw, "]"), "[")
	return net.ParseIP(raw)
}

func normalizeIP(ip net.IP) string {
	if v4 := ip.To4(); v4 != nil {
		return v4.String()
	}
	return ip.String()
}

// resolveClientIP derives the client address from a request. Forwarding
// headers are only consulted when the direct peer (remoteAddr) is in trusted;
// X-Real-IP wins when it holds a valid IP, otherwise X-Forwarded-For is walked
// from right to left so a client cannot spoof the leftmost entry, skipping
// trusted proxy hops. Otherwise the direct peer address is used.
func resolveClientIP(remoteAddr string, header http.Header, trusted trustedProxySet) string {
	peer := parseIPHost(remoteAddr)
	if peer == nil {
		return strings.TrimSpace(remoteAddr)
	}
	peerStr := normalizeIP(peer)
	if !trusted.contains(peer) {
		return peerStr
	}
	if real := parseIPHost(header.Get("X-Real-IP")); real != nil {
		return normalizeIP(real)
	}
	if xff := header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		for i := len(parts) - 1; i >= 0; i-- {
			entry := strings.TrimSpace(parts[i])
			if entry == "" {
				continue
			}
			ip := parseIPHost(entry)
			if ip == nil {
				// An unparseable entry on the trusted path makes any further
				// left-hand values untrustworthy.
				return peerStr
			}
			if trusted.contains(ip) {
				continue
			}
			return normalizeIP(ip)
		}
	}
	return peerStr
}

func (h *Handler) clientIP(r *http.Request) string {
	return resolveClientIP(r.RemoteAddr, r.Header, h.trustedProxies)
}

// clientLogID returns a short, stable hash for correlating login events
// without logging the plaintext client IP (logs are redacted: hash only).
func clientLogID(ip string) string {
	sum := sha256.Sum256([]byte("applish-admin-client:" + ip))
	return hex.EncodeToString(sum[:])[:16]
}

// shouldOmitAccessLogClient reports whether the access log for (path, status)
// must omit the client identifier. Only successful public static/landing reads
// (200/206/304 on /p, /p/*, /files/*, /manifests/*) and a successful exact
// /api/v1/telemetry response (204) are privacy-sensitive enough to omit the
// client; every non-2xx response (including 400/404/405/413/429/500 static and
// telemetry failures, and the trailing-slash /api/v1/telemetry/ unknown route)
// keeps the hashed client id for traceability. The telemetry route itself is
// exact-match: /api/v1/telemetry/ is routed as an unknown 404 just like any
// other non-existent /api/ path.
func shouldOmitAccessLogClient(p string, status int) bool {
	switch {
	case p == "/p" || strings.HasPrefix(p, "/p/"),
		strings.HasPrefix(p, "/files/"), strings.HasPrefix(p, "/manifests/"):
		return status == http.StatusOK || status == http.StatusPartialContent || status == http.StatusNotModified
	case p == "/api/v1/telemetry":
		return status == http.StatusNoContent
	}
	return false
}
