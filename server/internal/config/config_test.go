package config

import (
	"strings"
	"testing"
	"time"

	"github.com/dick86114/applish/server/internal/admin"
)

func envMap(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoadDefaults(t *testing.T) {
	hash := strings.Repeat("a", 64)
	cfg, err := Load(envMap(map[string]string{
		"DIST_TOKENS": "mytoken=" + hash,
	}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.ListenAddr != DefaultListenAddr {
		t.Errorf("ListenAddr = %q", cfg.ListenAddr)
	}
	if cfg.DataDir != DefaultDataDir {
		t.Errorf("DataDir = %q", cfg.DataDir)
	}
	if cfg.BaseURL != "" {
		t.Errorf("BaseURL = %q", cfg.BaseURL)
	}
	if cfg.MaxBodyBytes != DefaultMaxBodyBytes || cfg.MaxFileBytes != DefaultMaxFileBytes {
		t.Errorf("limits = %d/%d", cfg.MaxBodyBytes, cfg.MaxFileBytes)
	}
	if cfg.MaxAssets != 8 || cfg.MaxNotesBytes != DefaultMaxNotesBytes {
		t.Errorf("manifest limits = %d/%d", cfg.MaxAssets, cfg.MaxNotesBytes)
	}
	if cfg.UploadTimeout != DefaultUploadTimeout || cfg.WriteTimeout != DefaultWriteTimeout {
		t.Errorf("timeouts = %v/%v", cfg.UploadTimeout, cfg.WriteTimeout)
	}
	if cfg.SmallBodyReadTimeout != DefaultSmallBodyReadTimeout {
		t.Errorf("SmallBodyReadTimeout = %v, want %v", cfg.SmallBodyReadTimeout, DefaultSmallBodyReadTimeout)
	}
	if cfg.Tokens["mytoken"] != hash {
		t.Errorf("token not parsed")
	}
	if cfg.ServeStatic {
		t.Error("ServeStatic should default to false")
	}
	if cfg.AdminTokenSHA256 != "" {
		t.Errorf("AdminTokenSHA256 should default to empty, got %q", cfg.AdminTokenSHA256)
	}
	if cfg.AdminPasswordHash != "" {
		t.Errorf("AdminPasswordHash should default to empty, got %q", cfg.AdminPasswordHash)
	}
	if got := strings.Join(cfg.TrustedProxies, ","); got != "127.0.0.0/8,::1/128" {
		t.Errorf("TrustedProxies default = %q, want loopback only", got)
	}
	if cfg.AdminStaticDir != DefaultAdminStaticDir {
		t.Errorf("AdminStaticDir = %q, want %q", cfg.AdminStaticDir, DefaultAdminStaticDir)
	}
	if cfg.AnalyticsSyncWrites != DefaultAnalyticsSyncWrites || cfg.AnalyticsCountsDisabled {
		t.Errorf("analytics switches = sync:%v countsDisabled:%v", cfg.AnalyticsSyncWrites, cfg.AnalyticsCountsDisabled)
	}
	if cfg.AnalyticsFlushInterval != DefaultAnalyticsFlushInterval ||
		cfg.AnalyticsFlushBatch != DefaultAnalyticsFlushBatch ||
		cfg.AnalyticsDebounce != DefaultAnalyticsDebounce {
		t.Errorf("analytics timing = %v/%d/%v", cfg.AnalyticsFlushInterval, cfg.AnalyticsFlushBatch, cfg.AnalyticsDebounce)
	}
	if cfg.AnalyticsMaxInstalls != DefaultAnalyticsMaxInstalls ||
		cfg.AnalyticsMaxActive != DefaultAnalyticsMaxActive ||
		cfg.AnalyticsMaxUpdates != DefaultAnalyticsMaxUpdates ||
		cfg.AnalyticsMaxCheckKeys != DefaultAnalyticsMaxCheckKeys ||
		cfg.AnalyticsMaxDownloadKeys != DefaultAnalyticsMaxDownloadKeys ||
		cfg.AnalyticsMaxFileBytes != DefaultAnalyticsMaxFileBytes {
		t.Errorf("analytics caps = %+v", cfg)
	}
}

func TestLoadFull(t *testing.T) {
	hashA := strings.Repeat("a", 64)
	hashB := strings.ToUpper(strings.Repeat("b", 64))
	adminHash := strings.ToUpper(strings.Repeat("c", 64))
	phc, err := admin.HashPasswordWithParams("test-admin-password", admin.Argon2Params{
		MemoryKiB: 16384, Iterations: 2, Parallelism: 1, SaltLength: 8, KeyLength: 16,
	})
	if err != nil {
		t.Fatalf("HashPasswordWithParams: %v", err)
	}
	cfg, err := Load(envMap(map[string]string{
		"DIST_LISTEN_ADDR":                 "127.0.0.1:18081",
		"DIST_DATA_DIR":                    "/tmp/dist",
		"DIST_BASE_URL":                    "https://download.example.com/",
		"DIST_TOKENS":                      " mytoken=" + hashA + " , otherapp=" + hashB + " ",
		"DIST_PRODUCT_NAMES":               "mytoken=MyToken, otherapp=Other App",
		"DIST_ADMIN_TOKEN_SHA256":          " " + adminHash + " ",
		"DIST_ADMIN_PASSWORD_HASH":         " " + phc + " ",
		"DIST_TRUSTED_PROXIES":             "10.0.0.0/8, 192.168.1.10, ::1, 10.0.0.0/8",
		"DIST_ADMIN_STATIC_DIR":            "/opt/dist-admin",
		"DIST_MAX_BODY_BYTES":              "2048",
		"DIST_MAX_FILE_BYTES":              "1024",
		"DIST_UPLOAD_TIMEOUT":              "30s",
		"DIST_SMALL_BODY_READ_TIMEOUT":     "20s",
		"DIST_SERVE_STATIC":                "true",
		"DIST_ANALYTICS_SYNC_WRITES":       "true",
		"DIST_ANALYTICS_COUNTS_ENABLED":    "false",
		"DIST_ANALYTICS_FLUSH_INTERVAL":    "5s",
		"DIST_ANALYTICS_DEBOUNCE":          "45s",
		"DIST_ANALYTICS_FLUSH_BATCH":       "64",
		"DIST_ANALYTICS_MAX_INSTALLS":      "100",
		"DIST_ANALYTICS_MAX_ACTIVE":        "90",
		"DIST_ANALYTICS_MAX_UPDATES":       "80",
		"DIST_ANALYTICS_MAX_CHECK_KEYS":    "70",
		"DIST_ANALYTICS_MAX_DOWNLOAD_KEYS": "60",
		"DIST_ANALYTICS_MAX_FILE_BYTES":    "1048576",
	}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.ListenAddr != "127.0.0.1:18081" || cfg.DataDir != "/tmp/dist" {
		t.Errorf("addr/dir = %q/%q", cfg.ListenAddr, cfg.DataDir)
	}
	if cfg.BaseURL != "https://download.example.com" {
		t.Errorf("BaseURL = %q", cfg.BaseURL)
	}
	if cfg.Tokens["otherapp"] != strings.ToLower(hashB) {
		t.Errorf("hash not lowercased: %q", cfg.Tokens["otherapp"])
	}
	if cfg.ProductNames["mytoken"] != "MyToken" || cfg.ProductNames["otherapp"] != "Other App" {
		t.Errorf("names = %v", cfg.ProductNames)
	}
	if cfg.AdminTokenSHA256 != strings.ToLower(adminHash) {
		t.Errorf("AdminTokenSHA256 = %q, want lowercased hash", cfg.AdminTokenSHA256)
	}
	if cfg.AdminPasswordHash != phc {
		t.Errorf("AdminPasswordHash = %q, want %q", cfg.AdminPasswordHash, phc)
	}
	if got := strings.Join(cfg.TrustedProxies, ","); got != "10.0.0.0/8,192.168.1.10/32,::1/128" {
		t.Errorf("TrustedProxies = %q", got)
	}
	if cfg.AdminStaticDir != "/opt/dist-admin" {
		t.Errorf("AdminStaticDir = %q", cfg.AdminStaticDir)
	}
	if cfg.MaxBodyBytes != 2048 || cfg.MaxFileBytes != 1024 || cfg.UploadTimeout != 30*time.Second || !cfg.ServeStatic {
		t.Errorf("overrides not applied: %+v", cfg)
	}
	if cfg.SmallBodyReadTimeout != 20*time.Second {
		t.Errorf("SmallBodyReadTimeout override = %v, want 20s", cfg.SmallBodyReadTimeout)
	}
	if !cfg.AnalyticsSyncWrites || !cfg.AnalyticsCountsDisabled {
		t.Errorf("analytics switches not applied: sync=%v disabled=%v", cfg.AnalyticsSyncWrites, cfg.AnalyticsCountsDisabled)
	}
	if cfg.AnalyticsFlushInterval != 5*time.Second || cfg.AnalyticsDebounce != 45*time.Second || cfg.AnalyticsFlushBatch != 64 ||
		cfg.AnalyticsMaxInstalls != 100 || cfg.AnalyticsMaxActive != 90 || cfg.AnalyticsMaxUpdates != 80 ||
		cfg.AnalyticsMaxCheckKeys != 70 || cfg.AnalyticsMaxDownloadKeys != 60 || cfg.AnalyticsMaxFileBytes != 1048576 {
		t.Errorf("analytics overrides not applied: %+v", cfg)
	}
}

func TestLoadErrors(t *testing.T) {
	hash := strings.Repeat("a", 64)
	cases := map[string]map[string]string{
		"no tokens":              {},
		"bad hash":               {"DIST_TOKENS": "mytoken=abc"},
		"non hex hash":           {"DIST_TOKENS": "mytoken=" + strings.Repeat("z", 64)},
		"bad product":            {"DIST_TOKENS": "MyToken=" + hash},
		"duplicate product":      {"DIST_TOKENS": "mytoken=" + hash + ",mytoken=" + strings.Repeat("b", 64)},
		"duplicate hash":         {"DIST_TOKENS": "a=" + hash + ",b=" + hash},
		"missing equals":         {"DIST_TOKENS": "mytoken"},
		"bad base url":           {"DIST_TOKENS": "mytoken=" + hash, "DIST_BASE_URL": "ftp://x"},
		"unknown name product":   {"DIST_TOKENS": "mytoken=" + hash, "DIST_PRODUCT_NAMES": "other=Other"},
		"empty name":             {"DIST_TOKENS": "mytoken=" + hash, "DIST_PRODUCT_NAMES": "mytoken="},
		"bad body bytes":         {"DIST_TOKENS": "mytoken=" + hash, "DIST_MAX_BODY_BYTES": "0"},
		"bad timeout":            {"DIST_TOKENS": "mytoken=" + hash, "DIST_UPLOAD_TIMEOUT": "soon"},
		"bad small body timeout": {"DIST_TOKENS": "mytoken=" + hash, "DIST_SMALL_BODY_READ_TIMEOUT": "soon"},
		"small body too short":   {"DIST_TOKENS": "mytoken=" + hash, "DIST_SMALL_BODY_READ_TIMEOUT": "500ms"},
		"small body too long":    {"DIST_TOKENS": "mytoken=" + hash, "DIST_SMALL_BODY_READ_TIMEOUT": "6m"},
		"file > body":            {"DIST_TOKENS": "mytoken=" + hash, "DIST_MAX_BODY_BYTES": "100", "DIST_MAX_FILE_BYTES": "200"},
		"bad serve static":       {"DIST_TOKENS": "mytoken=" + hash, "DIST_SERVE_STATIC": "maybe"},
		"bad admin token hash":   {"DIST_TOKENS": "mytoken=" + hash, "DIST_ADMIN_TOKEN_SHA256": "abc"},
		"bad admin hex":          {"DIST_TOKENS": "mytoken=" + hash, "DIST_ADMIN_TOKEN_SHA256": strings.Repeat("z", 64)},
		"bad admin password hash": {
			"DIST_TOKENS": "mytoken=" + hash, "DIST_ADMIN_PASSWORD_HASH": "not-a-phc-hash",
		},
		"wrong admin algorithm": {
			"DIST_TOKENS":              "mytoken=" + hash,
			"DIST_ADMIN_PASSWORD_HASH": "$bcrypt$v=19$m=16384,t=2,p=1$AAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA",
		},
		"weak admin password hash": {
			"DIST_TOKENS":              "mytoken=" + hash,
			"DIST_ADMIN_PASSWORD_HASH": "$argon2id$v=19$m=8,t=1,p=1$AAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA",
		},
		"oversized admin password hash": {
			"DIST_TOKENS":              "mytoken=" + hash,
			"DIST_ADMIN_PASSWORD_HASH": "$argon2id$v=19$m=1048576,t=16,p=32$AAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA",
		},
		"bad trusted proxy ip": {
			"DIST_TOKENS": "mytoken=" + hash, "DIST_TRUSTED_PROXIES": "not-an-ip",
		},
		"bad trusted proxy cidr": {
			"DIST_TOKENS": "mytoken=" + hash, "DIST_TRUSTED_PROXIES": "127.0.0.1/33",
		},
		"bad analytics sync switch":   {"DIST_TOKENS": "mytoken=" + hash, "DIST_ANALYTICS_SYNC_WRITES": "maybe"},
		"bad analytics counts switch": {"DIST_TOKENS": "mytoken=" + hash, "DIST_ANALYTICS_COUNTS_ENABLED": "maybe"},
		"bad flush interval":          {"DIST_TOKENS": "mytoken=" + hash, "DIST_ANALYTICS_FLUSH_INTERVAL": "0s"},
		"bad flush interval value":    {"DIST_TOKENS": "mytoken=" + hash, "DIST_ANALYTICS_FLUSH_INTERVAL": "soon"},
		"flush interval too short":    {"DIST_TOKENS": "mytoken=" + hash, "DIST_ANALYTICS_FLUSH_INTERVAL": "500ms"},
		"flush interval too long":     {"DIST_TOKENS": "mytoken=" + hash, "DIST_ANALYTICS_FLUSH_INTERVAL": "6m"},
		"bad debounce":                {"DIST_TOKENS": "mytoken=" + hash, "DIST_ANALYTICS_DEBOUNCE": "-1s"},
		"debounce too short":          {"DIST_TOKENS": "mytoken=" + hash, "DIST_ANALYTICS_DEBOUNCE": "1s"},
		"debounce too long":           {"DIST_TOKENS": "mytoken=" + hash, "DIST_ANALYTICS_DEBOUNCE": "11m"},
		"bad flush batch":             {"DIST_TOKENS": "mytoken=" + hash, "DIST_ANALYTICS_FLUSH_BATCH": "0"},
		"flush batch too large":       {"DIST_TOKENS": "mytoken=" + hash, "DIST_ANALYTICS_FLUSH_BATCH": "100001"},
		"bad max installs":            {"DIST_TOKENS": "mytoken=" + hash, "DIST_ANALYTICS_MAX_INSTALLS": "x"},
		"max installs too large":      {"DIST_TOKENS": "mytoken=" + hash, "DIST_ANALYTICS_MAX_INSTALLS": "1000001"},
		"bad max active":              {"DIST_TOKENS": "mytoken=" + hash, "DIST_ANALYTICS_MAX_ACTIVE": "-1"},
		"max active too large":        {"DIST_TOKENS": "mytoken=" + hash, "DIST_ANALYTICS_MAX_ACTIVE": "1000001"},
		"bad max updates":             {"DIST_TOKENS": "mytoken=" + hash, "DIST_ANALYTICS_MAX_UPDATES": "0"},
		"max updates too large":       {"DIST_TOKENS": "mytoken=" + hash, "DIST_ANALYTICS_MAX_UPDATES": "1000001"},
		"bad max check keys":          {"DIST_TOKENS": "mytoken=" + hash, "DIST_ANALYTICS_MAX_CHECK_KEYS": "0"},
		"max check keys too large":    {"DIST_TOKENS": "mytoken=" + hash, "DIST_ANALYTICS_MAX_CHECK_KEYS": "100001"},
		"bad max download keys":       {"DIST_TOKENS": "mytoken=" + hash, "DIST_ANALYTICS_MAX_DOWNLOAD_KEYS": "nope"},
		"max download keys too large": {"DIST_TOKENS": "mytoken=" + hash, "DIST_ANALYTICS_MAX_DOWNLOAD_KEYS": "100001"},
		"bad max file bytes":          {"DIST_TOKENS": "mytoken=" + hash, "DIST_ANALYTICS_MAX_FILE_BYTES": "0"},
		"max file bytes too small":    {"DIST_TOKENS": "mytoken=" + hash, "DIST_ANALYTICS_MAX_FILE_BYTES": "512"},
		"max file bytes too large":    {"DIST_TOKENS": "mytoken=" + hash, "DIST_ANALYTICS_MAX_FILE_BYTES": "1073741825"},
	}
	for name, env := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(envMap(env)); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestLoadAnalyticsBoundsAccepted(t *testing.T) {
	hash := strings.Repeat("a", 64)
	for name, env := range map[string]map[string]string{
		"min bounds": {
			"DIST_TOKENS":                      "mytoken=" + hash,
			"DIST_ANALYTICS_FLUSH_INTERVAL":    "1s",
			"DIST_ANALYTICS_DEBOUNCE":          "5s",
			"DIST_ANALYTICS_FLUSH_BATCH":       "1",
			"DIST_ANALYTICS_MAX_INSTALLS":      "1",
			"DIST_ANALYTICS_MAX_ACTIVE":        "1",
			"DIST_ANALYTICS_MAX_UPDATES":       "1",
			"DIST_ANALYTICS_MAX_CHECK_KEYS":    "1",
			"DIST_ANALYTICS_MAX_DOWNLOAD_KEYS": "1",
			"DIST_ANALYTICS_MAX_FILE_BYTES":    "1024",
		},
		"max bounds": {
			"DIST_TOKENS":                      "mytoken=" + hash,
			"DIST_ANALYTICS_FLUSH_INTERVAL":    "5m",
			"DIST_ANALYTICS_DEBOUNCE":          "10m",
			"DIST_ANALYTICS_FLUSH_BATCH":       "100000",
			"DIST_ANALYTICS_MAX_INSTALLS":      "1000000",
			"DIST_ANALYTICS_MAX_ACTIVE":        "1000000",
			"DIST_ANALYTICS_MAX_UPDATES":       "1000000",
			"DIST_ANALYTICS_MAX_CHECK_KEYS":    "100000",
			"DIST_ANALYTICS_MAX_DOWNLOAD_KEYS": "100000",
			"DIST_ANALYTICS_MAX_FILE_BYTES":    "1073741824",
		},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := Load(envMap(env))
			if err != nil {
				t.Fatalf("Load(%s): %v", name, err)
			}
			if cfg.AnalyticsFlushInterval <= 0 || cfg.AnalyticsDebounce <= 0 {
				t.Errorf("bounds not applied: %+v", cfg)
			}
		})
	}
}

func TestErrorDoesNotEchoTokenLikeValue(t *testing.T) {
	secret := "super-secret-token-value"
	_, err := Load(envMap(map[string]string{
		"DIST_TOKENS": "mytoken=" + secret,
	}))
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("error leaked token-like value: %v", err)
	}

	adminSecret := "admin-secret-value-that-must-not-leak"
	_, err = Load(envMap(map[string]string{
		"DIST_TOKENS":             "mytoken=" + strings.Repeat("a", 64),
		"DIST_ADMIN_TOKEN_SHA256": adminSecret,
	}))
	if err == nil {
		t.Fatal("expected error for invalid admin hash")
	}
	if strings.Contains(err.Error(), adminSecret) {
		t.Fatalf("error leaked admin token-like value: %v", err)
	}

	badPHC := "$argon2id$v=19$m=65536,t=3,p=4$secret-salt-value$secret-hash-value"
	_, err = Load(envMap(map[string]string{
		"DIST_TOKENS":              "mytoken=" + strings.Repeat("a", 64),
		"DIST_ADMIN_PASSWORD_HASH": badPHC,
	}))
	if err == nil {
		t.Fatal("expected error for invalid admin PHC hash")
	}
	for _, secret := range []string{"secret-salt-value", "secret-hash-value"} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error leaked admin password hash field: %v", err)
		}
	}
}

func TestConfigValidateProgrammaticMatchesLoad(t *testing.T) {
	// Default config passes.
	if err := (Config{}).Validate(); err != nil {
		t.Fatalf("default Config.Validate: %v", err)
	}
	// Accepted bounds.
	for name, mutate := range map[string]func(*Config){
		"min small body":       func(c *Config) { c.SmallBodyReadTimeout = MinSmallBodyReadTimeout },
		"max small body":       func(c *Config) { c.SmallBodyReadTimeout = MaxSmallBodyReadTimeout },
		"min analytics flush":  func(c *Config) { c.AnalyticsFlushInterval = MinAnalyticsFlushInterval },
		"max analytics flush":  func(c *Config) { c.AnalyticsFlushInterval = MaxAnalyticsFlushInterval },
		"min analytics file":   func(c *Config) { c.AnalyticsMaxFileBytes = MinAnalyticsMaxFileBytes },
		"valid trusted proxy":  func(c *Config) { c.TrustedProxies = []string{"10.0.0.0/8", "192.0.2.1"} },
		"valid base url":       func(c *Config) { c.BaseURL = "https://download.example.com" },
		"custom positive text": func(c *Config) { c.MaxNotesBytes = 32 },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := Config{}
			mutate(&cfg)
			if err := cfg.Validate(); err != nil {
				t.Errorf("Validate rejected valid config: %v", err)
			}
		})
	}
	for name, mutate := range map[string]func(*Config){
		"small body too short":   func(c *Config) { c.SmallBodyReadTimeout = 500 * time.Millisecond },
		"small body too long":    func(c *Config) { c.SmallBodyReadTimeout = 6 * time.Minute },
		"flush interval too low": func(c *Config) { c.AnalyticsFlushInterval = 500 * time.Millisecond },
		"debounce too low":       func(c *Config) { c.AnalyticsDebounce = 1 * time.Second },
		"flush batch too large":  func(c *Config) { c.AnalyticsFlushBatch = MaxAnalyticsFlushBatch + 1 },
		"max installs zero":      func(c *Config) { c.AnalyticsMaxInstalls = -1 },
		"max file too small":     func(c *Config) { c.AnalyticsMaxFileBytes = 1023 },
		"bad trusted proxy":      func(c *Config) { c.TrustedProxies = []string{"not-an-ip"} },
		"bad base url":           func(c *Config) { c.BaseURL = "ftp://example.com" },
		"file over body":         func(c *Config) { c.MaxBodyBytes = 100; c.MaxFileBytes = 200 },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := Config{}
			mutate(&cfg)
			if err := cfg.Validate(); err == nil {
				t.Error("Validate accepted invalid config")
			}
		})
	}
}
