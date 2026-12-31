package publish

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/dick86114/applish/server/internal/config"
	"github.com/dick86114/applish/server/internal/manifest"
)

const (
	analyticsDedupeTTL = 10 * time.Minute
	// Static download/update-check counter-side rate limits. Exceeding them
	// never rejects a download or manifest request; only the count is skipped.
	staticCountRatePerMinute       = 120
	staticCountGlobalRatePerMinute = 6000
	// maxCheckUserAgentBytes bounds User-Agent parsing for update-check
	// counting. Longer UAs are treated as "unknown" without regex/whitelist
	// work.
	maxCheckUserAgentBytes = 512
)

var checkUserAgentRegex = regexp.MustCompile(`(?:^|[^A-Za-z0-9])([A-Za-z0-9][A-Za-z0-9_-]{0,31})/([^\s;()]+)`)

// testParseCheckUserAgentHook is a test-only seam (nil in production) invoked
// on every parseCheckUserAgentVersion call so tests can prove rate-limited and
// deduplicated update-check requests perform no User-Agent parsing work.
var testParseCheckUserAgentHook func()

// parseCheckUserAgentVersion extracts a known client User-Agent version from
// an update-check request. Supported product tokens are the legacy MyToken
// token and the product's own ID (case-insensitive), each followed by a valid
// semver version of bounded length. Anything else (including a UA longer than
// maxCheckUserAgentBytes) returns "unknown".
func parseCheckUserAgentVersion(ua, product string) string {
	if testParseCheckUserAgentHook != nil {
		testParseCheckUserAgentHook()
	}
	if len(ua) == 0 || len(ua) > maxCheckUserAgentBytes {
		return "unknown"
	}
	rest := ua
	for len(rest) > 0 {
		loc := checkUserAgentRegex.FindStringSubmatchIndex(rest)
		if len(loc) < 6 {
			break
		}
		token := rest[loc[2]:loc[3]]
		version := rest[loc[4]:loc[5]]
		if (strings.EqualFold(token, "MyToken") || (product != "" && strings.EqualFold(token, product))) &&
			manifest.ValidVersion(version) {
			return version
		}
		if loc[1] <= 0 {
			break
		}
		rest = rest[loc[1]:]
	}
	return "unknown"
}

// parseAnalyticsDownloadPath validates both installer path layouts:
//
//	/files/<product>/<platform>/<channel>/<version>/<filename> (current)
//	/files/<product>/<platform>/<version>/<filename>         (legacy shared)
//
// It returns the product, platform, version and filename used for the download
// analytics key (channel is intentionally not part of the key so historical
// download counts and the new layout aggregate per platform/version/filename).
func parseAnalyticsDownloadPath(rel string) (product, platform, version, filename string, ok bool) {
	elems := strings.Split(rel, "/")
	var channel string
	switch len(elems) {
	case 5:
		product, platform, channel, version, filename = elems[0], elems[1], elems[2], elems[3], elems[4]
		if !manifest.ValidChannel(channel) {
			return "", "", "", "", false
		}
	case 4:
		product, platform, version, filename = elems[0], elems[1], elems[2], elems[3]
	default:
		return "", "", "", "", false
	}
	if !manifest.ValidProduct(product) || !manifest.ValidPlatform(platform) || !manifest.ValidVersion(version) || !manifest.ValidFilename(platform, filename) {
		return "", "", "", "", false
	}
	return product, platform, version, filename, true
}

// parseAnalyticsCheckPath validates /manifests/<product>/<platform>/<channel>/latest.json.
func parseAnalyticsCheckPath(rel string) (product, platform string, ok bool) {
	elems := strings.Split(rel, "/")
	if len(elems) != 4 || elems[3] != "latest.json" {
		return "", "", false
	}
	product, platform, channel := elems[0], elems[1], elems[2]
	if !manifest.ValidProduct(product) || !manifest.ValidPlatform(platform) || !manifest.ValidChannel(channel) {
		return "", "", false
	}
	return product, platform, true
}

func sameOrigin(a, b *url.URL) bool {
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Host, b.Host)
}

// downloadSource classifies a download as "web" when the Referer is same-origin
// with the distribution site and "app" otherwise (missing/cross-origin
// Referer, as for in-app updates). Callers pass the pre-parsed trusted proxy
// set (Handler/Service) so this hot path never rebuilds CIDR networks per
// request.
func downloadSource(r *http.Request, cfg config.Config, trusted trustedProxySet) string {
	referer := strings.TrimSpace(r.Header.Get("Referer"))
	if referer == "" {
		return "app"
	}
	ref, err := url.Parse(referer)
	if err != nil || ref.Scheme == "" || ref.Host == "" {
		return "app"
	}
	if base := strings.TrimSpace(cfg.BaseURL); base != "" {
		if bu, berr := url.Parse(base); berr == nil && bu.Scheme != "" && bu.Host != "" && sameOrigin(ref, bu) {
			return "web"
		}
	}
	// Without DIST_BASE_URL, only trust X-Forwarded-Proto/Host when the direct
	// peer is a trusted proxy; an untrusted client cannot spoof same-origin.
	// Direct TLS takes precedence over X-Forwarded-Proto (shared requestScheme
	// rule), so a trusted proxy's "http" header cannot downgrade a TLS request.
	if !requestFromTrustedProxy(r, trusted) {
		return "app"
	}
	scheme := requestScheme(r, trusted)
	host := strings.TrimSpace(r.Host)
	if host != "" && strings.EqualFold(ref.Scheme, scheme) && strings.EqualFold(ref.Host, host) {
		return "web"
	}
	return "app"
}

// staticCountAllowed applies the per-IP sliding window and global fixed-window
// ceilings to a counter-side path. It returns false when counting should be
// skipped; callers still serve the requested file/manifest unchanged.
func (h *Handler) staticCountAllowed(limiter *slidingWindowLimiter, global *fixedWindowLimiter, ip, endpoint, product string, now time.Time) bool {
	ipKey := analyticsSHA256Hex([]byte(endpoint + "-ip:" + ip))[:32]
	if allowed, _ := limiter.Allow(ipKey, now); !allowed {
		if h.allowThrottledLog("static-count:" + endpoint + ":" + product) {
			h.log.Warn("public analytics counting rate limited; skipping count",
				"product", product, "endpoint", endpoint, "limit_per_minute", staticCountRatePerMinute)
		}
		return false
	}
	if allowed, _ := global.Allow(now); !allowed {
		if h.allowThrottledLog("static-count-global:" + endpoint + ":" + product) {
			h.log.Warn("global public analytics counting rate limited; skipping count",
				"product", product, "endpoint", endpoint, "limit_per_minute", staticCountGlobalRatePerMinute)
		}
		return false
	}
	return true
}

func (h *Handler) countDownload(product, platform, version, filename, source string, r *http.Request) {
	ip := h.clientIP(r)
	now := h.svc.now()
	// Fingerprints deliberately exclude User-Agent: rotating UA cannot bypass
	// the 10-minute dedupe and amplify writes/counts.
	key := newFingerprintKey("download", ip, r.URL.Path, source)
	if !h.staticCountAllowed(h.downloadLimiter, h.downloadGlobalLimiter, ip, "download", product, now) {
		return
	}
	if !h.downloadDeduper.allow(key, now) {
		return
	}
	h.svc.recordDownload(product, platform, version, filename, source, now)
}

func (h *Handler) countCheck(product, platform string, r *http.Request) {
	ip := h.clientIP(r)
	now := h.svc.now()
	// Fingerprints deliberately exclude User-Agent: rotating UA cannot bypass
	// the 10-minute dedupe or enlarge the version-key space. Apply the counter
	// rate limits and dedupe BEFORE parsing User-Agent so rejected/throttled
	// requests do no UA regex/whitelist work.
	key := newFingerprintKey("check", ip, r.URL.Path)
	if !h.staticCountAllowed(h.checkLimiter, h.checkGlobalLimiter, ip, "check", product, now) {
		return
	}
	if !h.checkDeduper.allow(key, now) {
		return
	}
	version := parseCheckUserAgentVersion(r.UserAgent(), product)
	h.svc.recordCheck(product, platform, version, now)
}
