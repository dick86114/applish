// Package config loads the distribution publisher configuration from
// environment variables (typically a systemd EnvironmentFile).
package config

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/dick86114/applish/server/internal/admin"
	"github.com/dick86114/applish/server/internal/manifest"
)

// Defaults for the publisher.
const (
	DefaultListenAddr           = "127.0.0.1:8081"
	DefaultDataDir              = "/srv/app-dist"
	DefaultAdminStaticDir       = "/usr/local/share/dist-admin"
	DefaultMaxBodyBytes         = int64(1) << 30 // 1 GiB
	DefaultMaxFileBytes         = int64(512) << 20
	DefaultMaxManifestBytes     = int64(1) << 20
	DefaultMaxAssets            = 8
	DefaultMaxNotesBytes        = 100_000
	DefaultUploadTimeout        = 10 * time.Minute
	DefaultSmallBodyReadTimeout = 15 * time.Second
	DefaultReadHeaderTimeout    = 10 * time.Second
	DefaultIdleTimeout          = 120 * time.Second
	DefaultWriteTimeout         = 15 * time.Minute
	DefaultTrustedProxies       = "127.0.0.0/8,::1"

	// Accepted bounds for DIST_SMALL_BODY_READ_TIMEOUT (validated in Load).
	MinSmallBodyReadTimeout = time.Second
	MaxSmallBodyReadTimeout = 5 * time.Minute

	// Analytics write-surface hardening defaults.
	DefaultAnalyticsSyncWrites      = false
	DefaultAnalyticsCountsEnabled   = true
	DefaultAnalyticsFlushInterval   = 10 * time.Second
	DefaultAnalyticsFlushBatch      = 256
	DefaultAnalyticsDebounce        = 30 * time.Second
	DefaultAnalyticsMaxInstalls     = 20000
	DefaultAnalyticsMaxActive       = 20000
	DefaultAnalyticsMaxUpdates      = 2000
	DefaultAnalyticsMaxCheckKeys    = 256
	DefaultAnalyticsMaxDownloadKeys = 512
	DefaultAnalyticsMaxFileBytes    = int64(16 << 20)

	// Accepted bounds for DIST_ANALYTICS_* overrides (validated in Load).
	MinAnalyticsFlushInterval   = time.Second
	MaxAnalyticsFlushInterval   = 5 * time.Minute
	MinAnalyticsDebounce        = 5 * time.Second
	MaxAnalyticsDebounce        = 10 * time.Minute
	MinAnalyticsFlushBatch      = 1
	MaxAnalyticsFlushBatch      = 100_000
	MinAnalyticsMaxInstalls     = 1
	MaxAnalyticsMaxInstalls     = 1_000_000
	MinAnalyticsMaxActive       = 1
	MaxAnalyticsMaxActive       = 1_000_000
	MinAnalyticsMaxUpdates      = 1
	MaxAnalyticsMaxUpdates      = 1_000_000
	MinAnalyticsMaxCheckKeys    = 1
	MaxAnalyticsMaxCheckKeys    = 100_000
	MinAnalyticsMaxDownloadKeys = 1
	MaxAnalyticsMaxDownloadKeys = 100_000
	MinAnalyticsMaxFileBytes    = int64(1024)
	MaxAnalyticsMaxFileBytes    = int64(1) << 30
)

// Config is the runtime configuration of dist-publisher.
type Config struct {
	// ListenAddr is the loopback address the HTTP API binds to.
	ListenAddr string
	// DataDir is the root of files/, manifests/, public/ and tmp/.
	DataDir string
	// BaseURL is the optional public base URL (e.g. https://download.example.com).
	// When empty, URLs are derived from each request's Host/X-Forwarded-Proto.
	BaseURL string
	// Tokens maps product ID to the lowercase hex SHA-256 of its bearer token.
	Tokens map[string]string
	// ProductNames maps product ID to a display name for landing pages.
	ProductNames map[string]string
	// AdminTokenSHA256 is the legacy lowercase hex SHA-256 of the management
	// password. When both admin fields are empty the admin API returns 503
	// admin_not_configured and /admin shows an installation hint page.
	AdminTokenSHA256 string
	// AdminPasswordHash is an optional PHC argon2id hash of the management
	// password (DIST_ADMIN_PASSWORD_HASH). When set it takes precedence over
	// AdminTokenSHA256.
	AdminPasswordHash string
	// TrustedProxies lists IPs/CIDRs whose X-Real-IP / X-Forwarded-For headers
	// are trusted (DIST_TRUSTED_PROXIES). Defaults to loopback only.
	TrustedProxies []string
	// AdminStaticDir is the directory containing the built admin SPA
	// (index.html and assets/). Defaults to /usr/local/share/dist-admin.
	AdminStaticDir string

	MaxBodyBytes     int64
	MaxFileBytes     int64
	MaxManifestBytes int64
	MaxAssets        int
	MaxNotesBytes    int
	UploadTimeout    time.Duration
	// SmallBodyReadTimeout bounds request-body reads for small JSON endpoints
	// (telemetry, rollback, admin profile/patch/sweep/create/retention). The
	// admin login endpoint keeps its stricter 5 s deadline; uploads use
	// UploadTimeout instead.
	SmallBodyReadTimeout time.Duration

	ReadHeaderTimeout time.Duration
	IdleTimeout       time.Duration
	WriteTimeout      time.Duration

	// ServeStatic enables serving /manifests/, /files/ and /p/ from the data
	// directory in-process. Whole-host Go reverse-proxy deployments (the
	// online production form, where nginx forwards the whole host to Go) MUST
	// set DIST_SERVE_STATIC=true; otherwise Go does not serve these paths and
	// Go-side download/check counting and rate limiting do not apply. Option ①
	// (OpenResty static alias + reverse proxy only for /api/, /admin/ and
	// uploads) keeps it false: Go-side static counting does not run there and
	// the OpenResty template's static limit_req/limit_conn/security headers are
	// the edge protection. Local dev/testing also uses true.
	ServeStatic bool

	// Analytics write-surface hardening (DIST_ANALYTICS_*):
	// AnalyticsSyncWrites restores the immediate per-request write path for
	// rolling back or debugging the batched writer (default false = batched).
	AnalyticsSyncWrites bool
	// AnalyticsCountsDisabled turns off server-side download/update-check
	// counters at the Go static paths (DIST_ANALYTICS_COUNTS_ENABLED=false).
	// Public downloads and manifests keep being served normally.
	AnalyticsCountsDisabled bool
	// AnalyticsFlushInterval bounds the periodic batch flush window and the
	// maximum unflushed data window on a crash.
	AnalyticsFlushInterval time.Duration
	// AnalyticsFlushBatch triggers an early flush after this many dirty ops.
	AnalyticsFlushBatch int
	// AnalyticsDebounce is the per-install heartbeat debounce window.
	AnalyticsDebounce time.Duration
	// Hard caps on persisted analytics structures per product/day.
	AnalyticsMaxInstalls     int
	AnalyticsMaxActive       int
	AnalyticsMaxUpdates      int
	AnalyticsMaxCheckKeys    int
	AnalyticsMaxDownloadKeys int
	AnalyticsMaxFileBytes    int64
}

// WithDefaults fills zero-valued limits and timeouts with production defaults.
// Negative values are deliberately preserved so Validate can reject them
// instead of silently replacing an invalid programmatic configuration with a
// default.
func (c Config) WithDefaults() Config {
	if c.ListenAddr == "" {
		c.ListenAddr = DefaultListenAddr
	}
	if c.MaxBodyBytes == 0 {
		c.MaxBodyBytes = DefaultMaxBodyBytes
	}
	if c.MaxFileBytes == 0 {
		c.MaxFileBytes = DefaultMaxFileBytes
	}
	if c.MaxManifestBytes == 0 {
		c.MaxManifestBytes = DefaultMaxManifestBytes
	}
	if c.MaxAssets == 0 {
		c.MaxAssets = DefaultMaxAssets
	}
	if c.MaxNotesBytes == 0 {
		c.MaxNotesBytes = DefaultMaxNotesBytes
	}
	if c.UploadTimeout == 0 {
		c.UploadTimeout = DefaultUploadTimeout
	}
	if c.SmallBodyReadTimeout == 0 {
		c.SmallBodyReadTimeout = DefaultSmallBodyReadTimeout
	}
	if c.ReadHeaderTimeout == 0 {
		c.ReadHeaderTimeout = DefaultReadHeaderTimeout
	}
	if c.IdleTimeout == 0 {
		c.IdleTimeout = DefaultIdleTimeout
	}
	if c.WriteTimeout == 0 {
		c.WriteTimeout = DefaultWriteTimeout
	}
	if c.ProductNames == nil {
		c.ProductNames = map[string]string{}
	}
	if c.AdminStaticDir == "" {
		c.AdminStaticDir = DefaultAdminStaticDir
	}
	if len(c.TrustedProxies) == 0 {
		c.TrustedProxies = []string{"127.0.0.0/8", "::1/128"}
	}
	if c.AnalyticsFlushInterval == 0 {
		c.AnalyticsFlushInterval = DefaultAnalyticsFlushInterval
	}
	if c.AnalyticsFlushBatch == 0 {
		c.AnalyticsFlushBatch = DefaultAnalyticsFlushBatch
	}
	if c.AnalyticsDebounce == 0 {
		c.AnalyticsDebounce = DefaultAnalyticsDebounce
	}
	if c.AnalyticsMaxInstalls == 0 {
		c.AnalyticsMaxInstalls = DefaultAnalyticsMaxInstalls
	}
	if c.AnalyticsMaxActive == 0 {
		c.AnalyticsMaxActive = DefaultAnalyticsMaxActive
	}
	if c.AnalyticsMaxUpdates == 0 {
		c.AnalyticsMaxUpdates = DefaultAnalyticsMaxUpdates
	}
	if c.AnalyticsMaxCheckKeys == 0 {
		c.AnalyticsMaxCheckKeys = DefaultAnalyticsMaxCheckKeys
	}
	if c.AnalyticsMaxDownloadKeys == 0 {
		c.AnalyticsMaxDownloadKeys = DefaultAnalyticsMaxDownloadKeys
	}
	if c.AnalyticsMaxFileBytes == 0 {
		c.AnalyticsMaxFileBytes = DefaultAnalyticsMaxFileBytes
	}
	return c
}

// Validate applies the same range and format checks as Load to a
// programmatically constructed Config (for example tests or embedders), after
// filling defaults. NewService calls it so invalid configurations fail fast.
func (c Config) Validate() error {
	if c.MaxBodyBytes < 0 || c.MaxFileBytes < 0 || c.MaxManifestBytes < 0 || c.MaxAssets < 0 || c.MaxNotesBytes < 0 ||
		c.UploadTimeout < 0 || c.SmallBodyReadTimeout < 0 || c.ReadHeaderTimeout < 0 || c.IdleTimeout < 0 || c.WriteTimeout < 0 ||
		c.AnalyticsFlushInterval < 0 || c.AnalyticsFlushBatch < 0 || c.AnalyticsDebounce < 0 ||
		c.AnalyticsMaxInstalls < 0 || c.AnalyticsMaxActive < 0 || c.AnalyticsMaxUpdates < 0 ||
		c.AnalyticsMaxCheckKeys < 0 || c.AnalyticsMaxDownloadKeys < 0 || c.AnalyticsMaxFileBytes < 0 {
		return errors.New("configured limits and timeouts must not be negative")
	}
	c = c.WithDefaults()
	if c.BaseURL != "" {
		if _, err := manifest.ValidateBaseURL(c.BaseURL); err != nil {
			return fmt.Errorf("DIST_BASE_URL: %w", err)
		}
	}
	if _, err := parseTrustedProxies(strings.Join(c.TrustedProxies, ",")); err != nil {
		return fmt.Errorf("DIST_TRUSTED_PROXIES: %w", err)
	}
	if c.MaxBodyBytes <= 0 || c.MaxFileBytes <= 0 || c.MaxManifestBytes <= 0 || c.MaxAssets <= 0 || c.MaxNotesBytes <= 0 {
		return errors.New("size and asset limits must be positive")
	}
	if c.MaxFileBytes > c.MaxBodyBytes {
		return errors.New("max file bytes must not exceed max body bytes")
	}
	if c.UploadTimeout <= 0 || c.ReadHeaderTimeout <= 0 || c.IdleTimeout <= 0 || c.WriteTimeout <= 0 {
		return errors.New("timeouts must be positive durations")
	}
	if c.SmallBodyReadTimeout < MinSmallBodyReadTimeout || c.SmallBodyReadTimeout > MaxSmallBodyReadTimeout {
		return fmt.Errorf("DIST_SMALL_BODY_READ_TIMEOUT must be between %s and %s (default %s)",
			MinSmallBodyReadTimeout, MaxSmallBodyReadTimeout, DefaultSmallBodyReadTimeout)
	}
	if c.AnalyticsFlushInterval < MinAnalyticsFlushInterval || c.AnalyticsFlushInterval > MaxAnalyticsFlushInterval {
		return fmt.Errorf("DIST_ANALYTICS_FLUSH_INTERVAL must be between %s and %s (default %s)",
			MinAnalyticsFlushInterval, MaxAnalyticsFlushInterval, DefaultAnalyticsFlushInterval)
	}
	if c.AnalyticsDebounce < MinAnalyticsDebounce || c.AnalyticsDebounce > MaxAnalyticsDebounce {
		return fmt.Errorf("DIST_ANALYTICS_DEBOUNCE must be between %s and %s (default %s; 30–60s recommended)",
			MinAnalyticsDebounce, MaxAnalyticsDebounce, DefaultAnalyticsDebounce)
	}
	for _, spec := range []struct {
		name     string
		v        int
		min, max int
	}{
		{"DIST_ANALYTICS_FLUSH_BATCH", c.AnalyticsFlushBatch, MinAnalyticsFlushBatch, MaxAnalyticsFlushBatch},
		{"DIST_ANALYTICS_MAX_INSTALLS", c.AnalyticsMaxInstalls, MinAnalyticsMaxInstalls, MaxAnalyticsMaxInstalls},
		{"DIST_ANALYTICS_MAX_ACTIVE", c.AnalyticsMaxActive, MinAnalyticsMaxActive, MaxAnalyticsMaxActive},
		{"DIST_ANALYTICS_MAX_UPDATES", c.AnalyticsMaxUpdates, MinAnalyticsMaxUpdates, MaxAnalyticsMaxUpdates},
		{"DIST_ANALYTICS_MAX_CHECK_KEYS", c.AnalyticsMaxCheckKeys, MinAnalyticsMaxCheckKeys, MaxAnalyticsMaxCheckKeys},
		{"DIST_ANALYTICS_MAX_DOWNLOAD_KEYS", c.AnalyticsMaxDownloadKeys, MinAnalyticsMaxDownloadKeys, MaxAnalyticsMaxDownloadKeys},
	} {
		if spec.v < spec.min || spec.v > spec.max {
			return fmt.Errorf("%s must be an integer between %d and %d", spec.name, spec.min, spec.max)
		}
	}
	if c.AnalyticsMaxFileBytes < MinAnalyticsMaxFileBytes || c.AnalyticsMaxFileBytes > MaxAnalyticsMaxFileBytes {
		return fmt.Errorf("DIST_ANALYTICS_MAX_FILE_BYTES must be an integer between %d and %d",
			MinAnalyticsMaxFileBytes, MaxAnalyticsMaxFileBytes)
	}
	return nil
}

// Limits returns the manifest validation limits derived from the config.
func (c Config) Limits() manifest.Limits {
	return manifest.Limits{
		MaxAssets:     c.MaxAssets,
		MaxNotesBytes: c.MaxNotesBytes,
		MaxFileBytes:  c.MaxFileBytes,
	}
}

// Load reads configuration from getenv (normally os.Getenv).
func Load(getenv func(string) string) (Config, error) {
	cfg := Config{
		ListenAddr: strings.TrimSpace(getenv("DIST_LISTEN_ADDR")),
		DataDir:    strings.TrimSpace(getenv("DIST_DATA_DIR")),
		BaseURL:    strings.TrimSpace(getenv("DIST_BASE_URL")),
	}
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = DefaultListenAddr
	}
	if cfg.DataDir == "" {
		cfg.DataDir = DefaultDataDir
	}

	if raw := strings.TrimSpace(getenv("DIST_BASE_URL")); raw != "" {
		normalized, err := manifest.ValidateBaseURL(raw)
		if err != nil {
			return cfg, fmt.Errorf("DIST_BASE_URL: %w", err)
		}
		cfg.BaseURL = normalized
	}

	tokens, err := parseTokens(getenv("DIST_TOKENS"))
	if err != nil {
		return cfg, err
	}
	cfg.Tokens = tokens

	names, err := parseProductNames(getenv("DIST_PRODUCT_NAMES"), tokens)
	if err != nil {
		return cfg, err
	}
	cfg.ProductNames = names

	if v := strings.ToLower(strings.TrimSpace(getenv("DIST_ADMIN_TOKEN_SHA256"))); v != "" {
		if !isSHA256Hex(v) {
			return cfg, errors.New("DIST_ADMIN_TOKEN_SHA256 must be 64 hex characters (SHA-256 of the admin token)")
		}
		cfg.AdminTokenSHA256 = v
	}
	if v := strings.TrimSpace(getenv("DIST_ADMIN_PASSWORD_HASH")); v != "" {
		if err := admin.ValidatePasswordHash(v); err != nil {
			return cfg, fmt.Errorf("DIST_ADMIN_PASSWORD_HASH: %w", err)
		}
		cfg.AdminPasswordHash = v
	}
	trustedRaw := strings.TrimSpace(getenv("DIST_TRUSTED_PROXIES"))
	if trustedRaw == "" {
		trustedRaw = DefaultTrustedProxies
	}
	trusted, err := parseTrustedProxies(trustedRaw)
	if err != nil {
		return cfg, fmt.Errorf("DIST_TRUSTED_PROXIES: %w", err)
	}
	cfg.TrustedProxies = trusted
	if v := strings.TrimSpace(getenv("DIST_ADMIN_STATIC_DIR")); v != "" {
		cfg.AdminStaticDir = v
	}

	if v := strings.TrimSpace(getenv("DIST_MAX_BODY_BYTES")); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			return cfg, fmt.Errorf("DIST_MAX_BODY_BYTES must be a positive integer")
		}
		cfg.MaxBodyBytes = n
	}
	if v := strings.TrimSpace(getenv("DIST_MAX_FILE_BYTES")); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			return cfg, fmt.Errorf("DIST_MAX_FILE_BYTES must be a positive integer")
		}
		cfg.MaxFileBytes = n
	}
	if v := strings.TrimSpace(getenv("DIST_UPLOAD_TIMEOUT")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return cfg, fmt.Errorf("DIST_UPLOAD_TIMEOUT must be a positive duration such as 10m")
		}
		cfg.UploadTimeout = d
	}
	if v := strings.TrimSpace(getenv("DIST_SMALL_BODY_READ_TIMEOUT")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < MinSmallBodyReadTimeout || d > MaxSmallBodyReadTimeout {
			return cfg, fmt.Errorf("DIST_SMALL_BODY_READ_TIMEOUT must be between %s and %s (default %s)",
				MinSmallBodyReadTimeout, MaxSmallBodyReadTimeout, DefaultSmallBodyReadTimeout)
		}
		cfg.SmallBodyReadTimeout = d
	}
	if v := strings.TrimSpace(getenv("DIST_SERVE_STATIC")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return cfg, fmt.Errorf("DIST_SERVE_STATIC must be true or false")
		}
		cfg.ServeStatic = b
	}
	if v := strings.TrimSpace(getenv("DIST_ANALYTICS_SYNC_WRITES")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return cfg, fmt.Errorf("DIST_ANALYTICS_SYNC_WRITES must be true or false")
		}
		cfg.AnalyticsSyncWrites = b
	}
	if v := strings.TrimSpace(getenv("DIST_ANALYTICS_COUNTS_ENABLED")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return cfg, fmt.Errorf("DIST_ANALYTICS_COUNTS_ENABLED must be true or false")
		}
		cfg.AnalyticsCountsDisabled = !b
	}
	if v := strings.TrimSpace(getenv("DIST_ANALYTICS_FLUSH_INTERVAL")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < MinAnalyticsFlushInterval || d > MaxAnalyticsFlushInterval {
			return cfg, fmt.Errorf("DIST_ANALYTICS_FLUSH_INTERVAL must be between %s and %s (default %s)",
				MinAnalyticsFlushInterval, MaxAnalyticsFlushInterval, DefaultAnalyticsFlushInterval)
		}
		cfg.AnalyticsFlushInterval = d
	}
	if v := strings.TrimSpace(getenv("DIST_ANALYTICS_DEBOUNCE")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < MinAnalyticsDebounce || d > MaxAnalyticsDebounce {
			return cfg, fmt.Errorf("DIST_ANALYTICS_DEBOUNCE must be between %s and %s (default %s; 30–60s recommended)",
				MinAnalyticsDebounce, MaxAnalyticsDebounce, DefaultAnalyticsDebounce)
		}
		cfg.AnalyticsDebounce = d
	}
	for _, spec := range []struct {
		name     string
		dst      *int
		min, max int
	}{
		{"DIST_ANALYTICS_FLUSH_BATCH", &cfg.AnalyticsFlushBatch, MinAnalyticsFlushBatch, MaxAnalyticsFlushBatch},
		{"DIST_ANALYTICS_MAX_INSTALLS", &cfg.AnalyticsMaxInstalls, MinAnalyticsMaxInstalls, MaxAnalyticsMaxInstalls},
		{"DIST_ANALYTICS_MAX_ACTIVE", &cfg.AnalyticsMaxActive, MinAnalyticsMaxActive, MaxAnalyticsMaxActive},
		{"DIST_ANALYTICS_MAX_UPDATES", &cfg.AnalyticsMaxUpdates, MinAnalyticsMaxUpdates, MaxAnalyticsMaxUpdates},
		{"DIST_ANALYTICS_MAX_CHECK_KEYS", &cfg.AnalyticsMaxCheckKeys, MinAnalyticsMaxCheckKeys, MaxAnalyticsMaxCheckKeys},
		{"DIST_ANALYTICS_MAX_DOWNLOAD_KEYS", &cfg.AnalyticsMaxDownloadKeys, MinAnalyticsMaxDownloadKeys, MaxAnalyticsMaxDownloadKeys},
	} {
		if v := strings.TrimSpace(getenv(spec.name)); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < spec.min || n > spec.max {
				return cfg, fmt.Errorf("%s must be an integer between %d and %d", spec.name, spec.min, spec.max)
			}
			*spec.dst = n
		}
	}
	if v := strings.TrimSpace(getenv("DIST_ANALYTICS_MAX_FILE_BYTES")); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < MinAnalyticsMaxFileBytes || n > MaxAnalyticsMaxFileBytes {
			return cfg, fmt.Errorf("DIST_ANALYTICS_MAX_FILE_BYTES must be an integer between %d and %d",
				MinAnalyticsMaxFileBytes, MaxAnalyticsMaxFileBytes)
		}
		cfg.AnalyticsMaxFileBytes = n
	}

	cfg = cfg.WithDefaults()
	if cfg.MaxFileBytes > cfg.MaxBodyBytes {
		return cfg, errors.New("DIST_MAX_FILE_BYTES must not exceed DIST_MAX_BODY_BYTES")
	}
	if err := cfg.Validate(); err != nil {
		return cfg, err
	}
	return cfg, nil
}

func parseTokens(raw string) (map[string]string, error) {
	entries := splitList(raw)
	if len(entries) == 0 {
		return nil, errors.New("DIST_TOKENS must configure at least one product=sha256 entry")
	}
	out := make(map[string]string, len(entries))
	seenHash := make(map[string]string, len(entries))
	for _, entry := range entries {
		product, hash, ok := strings.Cut(entry, "=")
		if !ok {
			return nil, fmt.Errorf("DIST_TOKENS entry must be product=sha256, got %q", redactEntry(entry))
		}
		product = strings.TrimSpace(product)
		hash = strings.ToLower(strings.TrimSpace(hash))
		if !manifest.ValidProduct(product) {
			return nil, fmt.Errorf("DIST_TOKENS product %q must match ^[a-z0-9][a-z0-9_-]{0,31}$", product)
		}
		if !isSHA256Hex(hash) {
			return nil, fmt.Errorf("DIST_TOKENS hash for product %q must be 64 hex characters (SHA-256 of the token)", product)
		}
		if _, dup := out[product]; dup {
			return nil, fmt.Errorf("DIST_TOKENS lists product %q more than once", product)
		}
		if other, dup := seenHash[hash]; dup {
			return nil, fmt.Errorf("DIST_TOKENS products %q and %q share the same token hash", other, product)
		}
		out[product] = hash
		seenHash[hash] = product
	}
	return out, nil
}

// redactEntry avoids echoing a token value that a user may have pasted by
// mistake; only the key part is shown.
func redactEntry(entry string) string {
	if i := strings.IndexByte(entry, '='); i >= 0 {
		return entry[:i] + "=<redacted>"
	}
	return "<invalid>"
}

func parseProductNames(raw string, tokens map[string]string) (map[string]string, error) {
	out := map[string]string{}
	for _, entry := range splitList(raw) {
		product, name, ok := strings.Cut(entry, "=")
		if !ok {
			return nil, fmt.Errorf("DIST_PRODUCT_NAMES entry must be product=Display Name")
		}
		product = strings.TrimSpace(product)
		name = strings.TrimSpace(name)
		if !manifest.ValidProduct(product) {
			return nil, fmt.Errorf("DIST_PRODUCT_NAMES product %q is invalid", product)
		}
		if _, ok := tokens[product]; !ok {
			return nil, fmt.Errorf("DIST_PRODUCT_NAMES references unconfigured product %q", product)
		}
		if name == "" || len(name) > 64 {
			return nil, fmt.Errorf("DIST_PRODUCT_NAMES display name for %q must be 1-64 bytes", product)
		}
		if strings.ContainsAny(name, "\r\n\t") {
			return nil, fmt.Errorf("DIST_PRODUCT_NAMES display name for %q must be a single line", product)
		}
		if _, dup := out[product]; dup {
			return nil, fmt.Errorf("DIST_PRODUCT_NAMES lists product %q more than once", product)
		}
		out[product] = name
	}
	return out, nil
}

// splitList splits a comma-separated list, tolerating surrounding whitespace
// and newlines.
func splitList(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

// parseTrustedProxies validates a comma-separated list of IP addresses and
// CIDR prefixes and returns canonical entries (bare IPs become /32 or /128).
func parseTrustedProxies(raw string) ([]string, error) {
	entries := splitList(raw)
	if len(entries) == 0 {
		return nil, errors.New("at least one IP address or CIDR is required")
	}
	out := make([]string, 0, len(entries))
	seen := make(map[string]bool, len(entries))
	for _, entry := range entries {
		var canonical string
		if ip := net.ParseIP(entry); ip != nil {
			if v4 := ip.To4(); v4 != nil {
				canonical = v4.String() + "/32"
			} else {
				canonical = ip.String() + "/128"
			}
		} else if _, network, err := net.ParseCIDR(entry); err == nil {
			canonical = network.String()
		} else {
			return nil, fmt.Errorf("entry %q must be an IP address or CIDR prefix", entry)
		}
		if seen[canonical] {
			continue
		}
		seen[canonical] = true
		out = append(out, canonical)
	}
	return out, nil
}

func isSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}
