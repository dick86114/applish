package admin

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testArgon2Params() Argon2Params {
	// Minimal accepted production parameters (bounds: m 16384-262144 KiB,
	// t 2-10, p 1-8, salt 8-64 bytes, key 16-64 bytes).
	return Argon2Params{MemoryKiB: 16384, Iterations: 2, Parallelism: 1, SaltLength: 8, KeyLength: 16}
}

func TestPasswordHashFormatAndVerify(t *testing.T) {
	p := testArgon2Params()
	h1, err := HashPasswordWithParams("correct horse battery staple", p)
	if err != nil {
		t.Fatalf("HashPasswordWithParams: %v", err)
	}
	h2, err := HashPasswordWithParams("correct horse battery staple", p)
	if err != nil {
		t.Fatalf("HashPasswordWithParams second: %v", err)
	}
	if h1 == h2 {
		t.Error("two hashes of the same password share a salt")
	}
	if !strings.HasPrefix(h1, "$argon2id$v=19$m=16384,t=2,p=1$") {
		t.Errorf("hash = %q, want PHC argon2id format", h1)
	}
	if err := ValidatePasswordHash(h1); err != nil {
		t.Errorf("ValidatePasswordHash: %v", err)
	}
	ok, err := VerifyPassword("correct horse battery staple", h1)
	if err != nil || !ok {
		t.Errorf("VerifyPassword valid = %v, %v", ok, err)
	}
	ok, err = VerifyPassword("wrong password", h1)
	if err != nil || ok {
		t.Errorf("VerifyPassword wrong = %v, %v", ok, err)
	}
	if ok, err := VerifyPassword("", h1); err != nil || ok {
		t.Errorf("VerifyPassword empty = %v, %v", ok, err)
	}

	// Default parameters produce a valid, verifiable PHC string.
	def, err := HashPassword("another strong admin password")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if err := ValidatePasswordHash(def); err != nil {
		t.Errorf("default hash invalid: %v", err)
	}
	if !strings.HasPrefix(def, "$argon2id$v=19$m=65536,t=3,p=4$") {
		t.Errorf("default hash prefix = %q", def)
	}
	if ok, err := VerifyPassword("another strong admin password", def); err != nil || !ok {
		t.Errorf("default hash verify = %v, %v", ok, err)
	}
	if _, err := HashPassword(""); err == nil {
		t.Error("empty password should fail hashing")
	}

	// Malformed hashes / parameters are rejected without echoing the value.
	const validParams = "m=16384,t=2,p=1$AAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA"
	bad := []string{
		"",
		"plain",
		"$argon2i$v=19$" + validParams,
		"$argon2id$v=18$" + validParams,
		"$argon2id$v=19$m=16384,t=2$AAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=16384,t=2,p=1$bad*base64$AAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=16384,t=2,p=1$AAAAAAAAAAA$short",
		"$argon2id$v=19$" + validParams + "$extra",
		"$argon2id$v=19$m=16384,t=2,p=1,z=1$AAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=16384,m=16384,t=2,p=1$AAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA",
		// Weak / out-of-range Argon2 parameters (M-1 bounds).
		"$argon2id$v=19$m=8,t=1,p=1$AAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=16383,t=2,p=1$AAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=16384,t=1,p=1$AAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=16384,t=2,p=0$AAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=16384,t=2,p=9$AAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=262145,t=2,p=1$AAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=16384,t=11,p=1$AAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=0,t=2,p=1$AAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=16384,t=99,p=1$AAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA",
	}
	for _, encoded := range bad {
		if err := ValidatePasswordHash(encoded); err == nil {
			t.Errorf("ValidatePasswordHash(%q) unexpectedly succeeded", encoded)
		}
		if _, err := VerifyPassword("x", encoded); err == nil {
			t.Errorf("VerifyPassword(%q) unexpectedly succeeded", encoded)
		}
	}
	// Exact boundary parameters parse (validation only; no hashing cost).
	for _, encoded := range []string{
		"$argon2id$v=19$m=16384,t=2,p=1$AAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=262144,t=10,p=8$AAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA",
	} {
		if err := ValidatePasswordHash(encoded); err != nil {
			t.Errorf("ValidatePasswordHash(boundary %q): %v", encoded, err)
		}
	}
	// HashPasswordWithParams rejects weak/out-of-range parameters too.
	for _, weak := range []Argon2Params{
		{MemoryKiB: 8, Iterations: 1, Parallelism: 1, SaltLength: 8, KeyLength: 16},
		{MemoryKiB: 16384, Iterations: 1, Parallelism: 1, SaltLength: 8, KeyLength: 16},
		{MemoryKiB: 262145, Iterations: 2, Parallelism: 1, SaltLength: 8, KeyLength: 16},
		{MemoryKiB: 16384, Iterations: 11, Parallelism: 1, SaltLength: 8, KeyLength: 16},
		{MemoryKiB: 16384, Iterations: 2, Parallelism: 9, SaltLength: 8, KeyLength: 16},
	} {
		if _, err := HashPasswordWithParams("x", weak); err == nil {
			t.Errorf("HashPasswordWithParams(%+v) unexpectedly succeeded", weak)
		}
	}
}

func TestAuthenticatorArgon2Env(t *testing.T) {
	phc, err := HashPasswordWithParams("new-password", testArgon2Params())
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewAuthenticatorWithOptions(AuthenticatorOptions{
		PasswordHash: phc,
		LegacySHA256: hashOf("old-password"), // PHC takes precedence; old password must not pass
	})
	if err != nil {
		t.Fatalf("NewAuthenticatorWithOptions: %v", err)
	}
	if !a.Configured() {
		t.Error("PHC authenticator not configured")
	}
	if !a.Verify("new-password") {
		t.Error("valid PHC password rejected")
	}
	for _, bad := range []string{"", "old-password", "wrong", "new-password "} {
		if a.Verify(bad) {
			t.Errorf("invalid password %q accepted", bad)
		}
	}
	if _, err := NewAuthenticatorWithOptions(AuthenticatorOptions{PasswordHash: "$argon2id$bad"}); err == nil {
		t.Error("invalid PHC env hash should fail construction")
	}
	// Empty config remains unconfigured and rejects everything.
	empty, err := NewAuthenticatorWithOptions(AuthenticatorOptions{})
	if err != nil || empty.Configured() || empty.Verify("anything") {
		t.Errorf("empty authenticator = configured:%v verify:%v err=%v", empty.Configured(), empty.Verify("x"), err)
	}
}

func newTestUpgradeAuth(t *testing.T, dataDir, secret string, logger *slog.Logger) *Authenticator {
	t.Helper()
	a, err := NewAuthenticatorWithOptions(AuthenticatorOptions{
		LegacySHA256: hashOf(secret),
		Store:        NewPasswordStore(dataDir),
		Logger:       logger,
		Params:       testArgon2Params(),
		Now:          func() time.Time { return time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("NewAuthenticatorWithOptions: %v", err)
	}
	return a
}

func TestAuthenticatorLegacyTransparentUpgrade(t *testing.T) {
	dataDir := t.TempDir()
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	a := newTestUpgradeAuth(t, dataDir, "legacy-admin-password", logger)

	// Wrong password does not create the upgrade file.
	if a.Verify("wrong") {
		t.Fatal("wrong password accepted")
	}
	upgradePath := filepath.Join(dataDir, PasswordUpgradeRelPath)
	if _, err := os.Stat(upgradePath); !os.IsNotExist(err) {
		t.Fatalf("wrong password should not write upgrade file (err=%v)", err)
	}

	// Successful legacy login upgrades transparently.
	if !a.Verify("legacy-admin-password") {
		t.Fatal("legacy password rejected")
	}
	info, err := os.Stat(upgradePath)
	if err != nil {
		t.Fatalf("upgrade file missing: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("upgrade file mode = %o, want 600", info.Mode().Perm())
	}
	dirInfo, err := os.Stat(filepath.Dir(upgradePath))
	if err != nil || dirInfo.Mode().Perm() != 0o700 {
		t.Errorf("admin dir mode = %v err=%v, want 700", dirInfo.Mode().Perm(), err)
	}
	raw, err := os.ReadFile(upgradePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "legacy-admin-password") {
		t.Error("upgrade file contains plaintext password")
	}
	var rec passwordUpgradeRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatalf("upgrade file JSON: %v", err)
	}
	if rec.SchemaVersion != 1 || rec.Algorithm != "argon2id" || rec.LegacySHA256Fingerprint != legacyHashFingerprint(hashOf("legacy-admin-password")) {
		t.Errorf("upgrade record = %+v", rec)
	}
	if ok, err := VerifyPassword("legacy-admin-password", rec.Hash); err != nil || !ok {
		t.Errorf("stored upgrade hash does not verify: %v %v", ok, err)
	}
	if !strings.Contains(logs.String(), "upgraded to argon2id") {
		t.Error("upgrade success not logged")
	}
	if entries, _ := os.ReadDir(filepath.Dir(upgradePath)); len(entries) != 1 || entries[0].Name() != "password.json" {
		t.Errorf("unexpected files in admin dir: %v", entries)
	}

	// Subsequent logins use the stored hash (still correct) and wrong fails.
	if !a.Verify("legacy-admin-password") || a.Verify("bad") {
		t.Error("post-upgrade verification mismatch")
	}

	// Corrupt upgrade file: warn, fall back to legacy, rewrite valid file.
	if err := os.WriteFile(upgradePath, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !a.Verify("legacy-admin-password") {
		t.Error("legacy fallback failed on corrupt upgrade file")
	}
	if !strings.Contains(logs.String(), "falling back to legacy SHA-256") {
		t.Error("corrupt upgrade file warning not logged")
	}
	rec2, present, err := NewPasswordStore(dataDir).load()
	if err != nil || !present || rec2.Algorithm != "argon2id" {
		t.Errorf("corrupt upgrade file was not repaired: %+v err=%v", rec2, err)
	}

	// Changing the legacy env hash invalidates the old upgrade file and
	// re-upgrades with the new password.
	a2 := newTestUpgradeAuth(t, dataDir, "rotated-admin-password", logger)
	if a2.Verify("legacy-admin-password") {
		t.Error("old password accepted after legacy env hash change")
	}
	if !a2.Verify("rotated-admin-password") {
		t.Error("new legacy password rejected")
	}
	if !strings.Contains(logs.String(), "previous legacy hash") {
		t.Error("stale upgrade file ignore not logged")
	}
	rec3, present, err := NewPasswordStore(dataDir).load()
	if err != nil || !present || rec3.LegacySHA256Fingerprint != legacyHashFingerprint(hashOf("rotated-admin-password")) {
		t.Errorf("upgrade record after env change = %+v present=%v err=%v", rec3, present, err)
	}
	if ok, err := VerifyPassword("rotated-admin-password", rec3.Hash); err != nil || !ok {
		t.Errorf("new upgrade hash verify = %v %v", ok, err)
	}
	if ok, _ := VerifyPassword("legacy-admin-password", rec3.Hash); ok {
		t.Error("new upgrade hash still matches old password")
	}
}

func TestAuthenticatorLegacyUpgradeUnwritableFallsBack(t *testing.T) {
	dataDir := t.TempDir()
	// A regular file at <dataDir>/admin blocks creating the admin directory.
	if err := os.WriteFile(filepath.Join(dataDir, "admin"), []byte("blocker"), 0o600); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	a := newTestUpgradeAuth(t, dataDir, "legacy-password-123", logger)
	if !a.Verify("legacy-password-123") {
		t.Error("login must still work when upgrade file cannot be written")
	}
	if !strings.Contains(logs.String(), "could not be saved") {
		t.Error("upgrade write failure not logged")
	}
	if a.Verify("wrong") {
		t.Error("wrong password accepted")
	}
}

func TestLoginLimiterBoundedKeys(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	limiter := NewLoginLimiterWithClock(clock)
	limiter.maxKeys = 16

	for i := 0; i < 100; i++ {
		now = now.Add(time.Second)
		limiter.RecordFailure("198.51.100." + itoa(i))
		if got := limiter.Len(); got > limiter.maxKeys {
			t.Fatalf("key count %d exceeds maxKeys %d after %d keys", got, limiter.maxKeys, i+1)
		}
	}
	if got := limiter.Len(); got != 16 {
		t.Errorf("Len = %d, want 16", got)
	}
	// Fresh keys stay bounded even though nothing has expired; the oldest
	// keys were evicted and the newest retained.
	if limiter.hasKey("198.51.100.0") {
		t.Error("oldest key should have been evicted")
	}
	if !limiter.hasKey("198.51.100.99") {
		t.Error("newest key should be retained")
	}
	// A retained key still enforces its failure limit.
	limiter.Reset("198.51.100.99")
	for i := 0; i < MaxLoginFailures; i++ {
		now = now.Add(time.Second)
		limiter.RecordFailure("198.51.100.99")
	}
	if blocked, _ := limiter.Blocked("198.51.100.99"); !blocked {
		t.Error("retained key should still be blockable")
	}
	if got := limiter.Len(); got > limiter.maxKeys {
		t.Errorf("key count grew past cap: %d", got)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestLoginGuardPerIPAccountAndGlobal(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	g := NewLoginGuardWithClock(clock)

	// Below account threshold, per-IP and account states stay independent.
	for i := 0; i < AccountFailureThreshold-1; i++ {
		g.RecordFailure("203.0.113.10")
	}
	if blocked, _ := g.Check("203.0.113.10"); blocked {
		t.Error("per-IP blocked before 10 failures")
	}
	if blocked, _ := g.Check("203.0.113.99"); blocked {
		t.Error("other IP blocked before account threshold")
	}

	// 10th failure triggers per-IP block and account backoff.
	g.RecordFailure("203.0.113.10")
	if blocked, retry := g.Check("203.0.113.10"); !blocked || retry <= 0 {
		t.Errorf("IP A check = %v, %v", blocked, retry)
	}
	blocked, accountRetry := g.Check("203.0.113.99")
	if !blocked {
		t.Error("account backoff should block other IPs after threshold")
	}
	if accountRetry <= 0 || accountRetry > AccountBackoffBase {
		t.Errorf("account retry = %v, want (0, %v]", accountRetry, AccountBackoffBase)
	}

	// Backoff expires and recovers automatically; another IP can log in.
	now = now.Add(AccountBackoffBase - time.Second)
	if blocked, _ := g.Check("203.0.113.99"); !blocked {
		t.Error("account lock expired too early")
	}
	now = now.Add(time.Second)
	if blocked, _ := g.Check("203.0.113.99"); blocked {
		t.Error("account lock should expire")
	}
	if blocked, _ := g.Check("203.0.113.10"); !blocked {
		t.Error("IP A should still be per-IP blocked")
	}
	g.Reset("203.0.113.99")
	if g.ConsecutiveFailures() != 0 {
		t.Errorf("consecutive failures after reset = %d", g.ConsecutiveFailures())
	}
	// A successful login resets the account backoff.
	if blocked, _ := g.Check("203.0.113.99"); blocked {
		t.Error("account still blocked after success reset")
	}

	// Exponential account backoff: 30s, 60s, 120s, 240s, capped at 5m.
	g2 := NewLoginGuardWithClock(clock)
	timeNow := time.Date(2026, 12, 24, 13, 0, 0, 0, time.UTC)
	clock2 := func() time.Time { return timeNow }
	g2.now = clock2
	g2.perIP.now = clock2
	wantLocks := []time.Duration{
		AccountBackoffBase,
		2 * AccountBackoffBase,
		4 * AccountBackoffBase,
		8 * AccountBackoffBase,
		AccountBackoffMax,
		AccountBackoffMax,
	}
	for i := 0; i < AccountFailureThreshold; i++ {
		g2.RecordFailure("198.51.100." + itoa(i))
	}
	for i, want := range wantLocks {
		blocked, retry := g2.Check("198.51.100.250")
		if !blocked {
			t.Fatalf("step %d: expected account lock", i)
		}
		if retry <= 0 || retry > want+time.Second || retry < want-time.Second {
			t.Errorf("step %d: retry = %v, want ~%v", i, retry, want)
		}
		timeNow = timeNow.Add(want)
		if blocked, _ := g2.Check("198.51.100.250"); blocked {
			t.Fatalf("step %d: lock did not expire after %v", i, want)
		}
		if i+1 < len(wantLocks) {
			g2.RecordFailure("198.51.100.251")
		}
	}
	g2.Reset("198.51.100.250")
	if blocked, _ := g2.Check("198.51.100.250"); blocked {
		t.Error("lock should clear after reset")
	}

	// Global failure rate across many IPs: reset account streak periodically
	// to isolate the global window.
	g3 := NewLoginGuardWithClock(clock)
	tGlobal := time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC)
	clock3 := func() time.Time { return tGlobal }
	g3.now = clock3
	g3.perIP.now = clock3
	for i := 0; i < GlobalLoginMaxFailures; i++ {
		g3.RecordFailure("192.0.2." + itoa(i%250))
		if (i+1)%AccountFailureThreshold == 0 {
			g3.Reset("")
		}
	}
	blocked, retry := g3.Check("192.0.2.200")
	if !blocked || retry <= 0 {
		t.Errorf("global rate check = %v, %v; want blocked", blocked, retry)
	}
	tGlobal = tGlobal.Add(GlobalLoginFailureWindow - time.Second)
	if blocked, _ := g3.Check("192.0.2.200"); !blocked {
		t.Error("global window should still be active")
	}
	tGlobal = tGlobal.Add(time.Second)
	if blocked, _ := g3.Check("192.0.2.200"); blocked {
		t.Error("global window should slide out")
	}
}

func TestSessionCSRFTokens(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	store := NewSessionStoreWithClock(func() time.Time { return now })
	s1, err := store.Create()
	if err != nil {
		t.Fatal(err)
	}
	s2, err := store.Create()
	if err != nil {
		t.Fatal(err)
	}
	if len(s1.CSRFToken) != 64 || len(s2.CSRFToken) != 64 {
		t.Errorf("CSRF token lengths = %d/%d, want 64", len(s1.CSRFToken), len(s2.CSRFToken))
	}
	if s1.CSRFToken == s2.CSRFToken {
		t.Error("CSRF tokens must be unique per session")
	}
	got, ok := store.Get(s1.Token)
	if !ok || got.CSRFToken != s1.CSRFToken || !got.ExpiresAt.Equal(s1.ExpiresAt) {
		t.Errorf("Get = %+v ok=%v", got, ok)
	}
}

func TestPasswordUpgradeLoadLimitAndWarningThrottle(t *testing.T) {
	dataDir := t.TempDir()
	store := NewPasswordStore(dataDir)
	if err := os.MkdirAll(filepath.Dir(store.Path()), 0o700); err != nil {
		t.Fatal(err)
	}
	// Oversized upgrade files are rejected before JSON decoding.
	if err := os.WriteFile(store.Path(), bytes.Repeat([]byte("a"), PasswordUpgradeMaxBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, present, err := store.load(); err == nil || present {
		t.Fatalf("oversized upgrade load = present:%v err:%v, want error", present, err)
	}
	// Corrupt file: warning is throttled to once per interval, then retried.
	if err := os.WriteFile(store.Path(), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	a, err := NewAuthenticatorWithOptions(AuthenticatorOptions{
		LegacySHA256: hashOf("legacy-password-123"),
		Store:        NewPasswordStore(dataDir),
		Logger:       logger,
		Now:          func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if a.Verify("wrong") {
			t.Fatal("wrong password accepted")
		}
	}
	if got := strings.Count(logs.String(), "upgrade file unusable"); got != 1 {
		t.Errorf("corrupt-file warnings = %d, want 1 within throttle interval", got)
	}
	now = now.Add(UpgradeWarningInterval + time.Second)
	if a.Verify("wrong") {
		t.Fatal("wrong password accepted")
	}
	if got := strings.Count(logs.String(), "upgrade file unusable"); got != 2 {
		t.Errorf("corrupt-file warnings after interval = %d, want 2", got)
	}

	// Unwritable upgrade target: repeated successful legacy verifies do not
	// spam the save warning within the throttle interval.
	blockDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(blockDir, "admin"), []byte("blocker"), 0o600); err != nil {
		t.Fatal(err)
	}
	var saveLogs bytes.Buffer
	saveLogger := slog.New(slog.NewTextHandler(&saveLogs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	saveNow := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	b, err := NewAuthenticatorWithOptions(AuthenticatorOptions{
		LegacySHA256: hashOf("legacy-password-123"),
		Store:        NewPasswordStore(blockDir),
		Logger:       saveLogger,
		Now:          func() time.Time { return saveNow },
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if !b.Verify("legacy-password-123") {
			t.Fatal("legacy password rejected")
		}
	}
	if got := strings.Count(saveLogs.String(), "could not be saved"); got != 1 {
		t.Errorf("save-failure warnings = %d, want 1 within throttle interval", got)
	}
	saveNow = saveNow.Add(UpgradeWarningInterval + time.Second)
	if !b.Verify("legacy-password-123") {
		t.Fatal("legacy password rejected after throttle expiry")
	}
	if got := strings.Count(saveLogs.String(), "could not be saved"); got != 2 {
		t.Errorf("save-failure warnings after interval = %d, want 2", got)
	}
}

func TestLoginLimiterExpiredPrunedBeforeActiveAndLRU(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	limiter := NewLoginLimiterWithClock(clock)
	limiter.maxKeys = 3
	limiter.RecordFailure("stale-a")
	limiter.RecordFailure("stale-b")
	now = now.Add(4 * time.Minute)
	limiter.RecordFailure("active")
	now = now.Add(2 * time.Minute) // stale keys expired; active is still within window
	limiter.RecordFailure("fresh")
	if limiter.hasKey("stale-a") || limiter.hasKey("stale-b") {
		t.Error("expired keys should be pruned before evicting active keys")
	}
	if !limiter.hasKey("active") || !limiter.hasKey("fresh") {
		t.Errorf("active/fresh keys should remain; Len=%d", limiter.Len())
	}
	if got := limiter.Len(); got != 2 {
		t.Errorf("Len = %d, want 2 after pruning expired keys", got)
	}

	// Updating a key refreshes its last-seen position in the LRU list.
	clk := time.Date(2026, 12, 24, 13, 0, 0, 0, time.UTC)
	l2 := NewLoginLimiterWithClock(func() time.Time { return clk })
	l2.maxKeys = 2
	l2.RecordFailure("a")
	clk = clk.Add(time.Minute)
	l2.RecordFailure("b")
	clk = clk.Add(time.Minute)
	l2.RecordFailure("a")
	clk = clk.Add(time.Minute)
	l2.RecordFailure("c")
	if l2.hasKey("b") {
		t.Error("least-recently-seen key b should be evicted")
	}
	if !l2.hasKey("a") || !l2.hasKey("c") {
		t.Error("refreshed key a and newest key c should remain")
	}
}

func TestLoginLimiterConcurrentBounded(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	limiter := NewLoginLimiterWithClock(func() time.Time { return now })
	limiter.maxKeys = 32

	const workers = 24
	var wg sync.WaitGroup
	start := make(chan struct{})
	for g := 0; g < workers; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			<-start
			for i := 0; i < 40; i++ {
				ip := "198.51.100." + itoa((g*7+i)%100)
				limiter.RecordFailure(ip)
				limiter.Blocked(ip)
				if i%11 == 0 {
					limiter.Reset(ip)
				}
				limiter.Len()
			}
		}(g)
	}
	close(start)
	wg.Wait()
	if got := limiter.Len(); got > limiter.maxKeys {
		t.Errorf("Len = %d exceeds maxKeys %d", got, limiter.maxKeys)
	}
}

func TestLoginGuardBeginFinishAndCancel(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	g := NewLoginGuardWithClock(func() time.Time { return now })

	// Cancel releases a reservation without recording a failure.
	att, ok, retry := g.Begin("203.0.113.1")
	if !ok || retry != 0 || g.InFlight() != 1 || g.InFlightForIP("203.0.113.1") != 1 {
		t.Fatalf("Begin = ok:%v retry:%v inflight:%d/%d", ok, retry, g.InFlight(), g.InFlightForIP("203.0.113.1"))
	}
	g.Cancel(att)
	if g.InFlight() != 0 || g.ConsecutiveFailures() != 0 || g.perIP.RecentCount("203.0.113.1") != 0 {
		t.Error("Cancel must release without recording a failure")
	}
	g.Finish(att, false) // duplicate/unknown attempt is ignored
	if g.ConsecutiveFailures() != 0 {
		t.Error("duplicate Finish must be ignored")
	}

	// Failed reservations count toward failures; success resets per-IP/account.
	for i := 0; i < 5; i++ {
		att, ok, _ = g.Begin("203.0.113.2")
		if !ok {
			t.Fatalf("Begin %d unexpectedly blocked", i)
		}
		g.Finish(att, false)
	}
	if g.ConsecutiveFailures() != 5 || g.perIP.RecentCount("203.0.113.2") != 5 {
		t.Errorf("failures = %d/%d, want 5", g.ConsecutiveFailures(), g.perIP.RecentCount("203.0.113.2"))
	}
	att, ok, _ = g.Begin("203.0.113.2")
	if !ok {
		t.Fatal("Begin before threshold blocked")
	}
	g.Finish(att, true)
	if g.ConsecutiveFailures() != 0 || g.perIP.RecentCount("203.0.113.2") != 0 {
		t.Errorf("successful Finish did not reset counters: %d/%d", g.ConsecutiveFailures(), g.perIP.RecentCount("203.0.113.2"))
	}
}

func TestLoginGuardPerIPInFlightCapAndBusyReason(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	g := NewLoginGuardWithClock(func() time.Time { return now })
	const ip = "203.0.113.40"
	const attempts = 24
	start := make(chan struct{})
	release := make(chan struct{})
	var begun, done sync.WaitGroup
	var allowed, busy, rateLimited, badRetry, unexpected atomic.Int32
	for i := 0; i < attempts; i++ {
		begun.Add(1)
		done.Add(1)
		go func() {
			defer done.Done()
			<-start
			att, ok, retry, reason := g.BeginWithReason(ip)
			if !ok {
				if retry <= 0 {
					badRetry.Add(1)
				}
				switch reason {
				case LoginBlockBusy:
					busy.Add(1)
				case LoginBlockRateLimited:
					rateLimited.Add(1)
				default:
					unexpected.Add(1)
				}
				// Signal begun only after recording the classification so the
				// waiter never observes a missing busy/rate-limited count.
				begun.Done()
				return
			}
			if reason != LoginBlockNone {
				unexpected.Add(1)
			}
			allowed.Add(1)
			begun.Done()
			<-release
			g.Cancel(att)
		}()
	}
	close(start)
	begun.Wait()
	if got := allowed.Load(); got != MaxInFlightPerIP {
		t.Errorf("per-IP concurrent reservations allowed = %d, want %d", got, MaxInFlightPerIP)
	}
	if got := busy.Load(); got != attempts-MaxInFlightPerIP {
		t.Errorf("busy rejections = %d, want %d", got, attempts-MaxInFlightPerIP)
	}
	if got := rateLimited.Load(); got != 0 {
		t.Errorf("capacity saturation classified as rate_limited = %d, want 0", got)
	}
	if got := badRetry.Load(); got != 0 {
		t.Errorf("%d busy rejections missing a positive retry duration", got)
	}
	if got := unexpected.Load(); got != 0 {
		t.Errorf("%d unexpected reason classifications", got)
	}
	if g.InFlight() != MaxInFlightPerIP || g.InFlightForIP(ip) != MaxInFlightPerIP {
		t.Errorf("inflight = %d/%d, want %d", g.InFlight(), g.InFlightForIP(ip), MaxInFlightPerIP)
	}
	if g.ConsecutiveFailures() != 0 || g.perIP.RecentCount(ip) != 0 {
		t.Error("busy rejections must not record failures")
	}
	close(release)
	done.Wait()
	if g.InFlight() != 0 || g.InFlightForIP(ip) != 0 {
		t.Error("per-IP reservations leaked after Cancel")
	}

	// Policy limits still classify as rate_limited rather than busy.
	g2 := NewLoginGuardWithClock(func() time.Time { return now })
	g2.accountThreshold = 0
	g2.globalMax = 0
	const failedIP = "203.0.113.41"
	for i := 0; i < MaxLoginFailures; i++ {
		att, ok, _, reason := g2.BeginWithReason(failedIP)
		if !ok || reason != LoginBlockNone {
			t.Fatalf("failure %d Begin = ok:%v reason:%q", i, ok, reason)
		}
		g2.Finish(att, false)
	}
	att, ok, retry, reason := g2.BeginWithReason(failedIP)
	if ok || retry <= 0 || reason != LoginBlockRateLimited || att.id != 0 {
		t.Errorf("policy-limit Begin = ok:%v retry:%v reason:%q, want rate_limited", ok, retry, reason)
	}
}

func TestLoginGuardConcurrentAccountAndPerIPReservations(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	g := NewLoginGuardWithClock(func() time.Time { return now })
	ips := []string{"203.0.113.50", "203.0.113.51", "203.0.113.52", "203.0.113.53", "203.0.113.54"}
	const attempts = 40
	start := make(chan struct{})
	release := make(chan struct{})
	var begun, done sync.WaitGroup
	var allowed atomic.Int32
	var blockedWithoutRetry atomic.Int32
	for i := 0; i < attempts; i++ {
		ip := ips[i%len(ips)]
		begun.Add(1)
		done.Add(1)
		go func(ip string) {
			defer done.Done()
			<-start
			att, ok, retry := g.Begin(ip)
			if !ok {
				if retry <= 0 {
					blockedWithoutRetry.Add(1)
				}
				begun.Done()
				return
			}
			allowed.Add(1)
			begun.Done()
			<-release
			g.Finish(att, false)
		}(ip)
	}
	close(start)
	begun.Wait()
	if got := allowed.Load(); got != AccountFailureThreshold {
		t.Errorf("concurrent reservations allowed = %d, want %d", got, AccountFailureThreshold)
	}
	if got := blockedWithoutRetry.Load(); got != 0 {
		t.Errorf("%d blocked attempts missing a positive retry duration", got)
	}
	if g.InFlight() != AccountFailureThreshold {
		t.Errorf("inflight = %d, want %d", g.InFlight(), AccountFailureThreshold)
	}
	for _, ip := range ips {
		if got := g.InFlightForIP(ip); got != MaxInFlightPerIP {
			t.Errorf("inflight for %s = %d, want per-IP cap %d", ip, got, MaxInFlightPerIP)
		}
	}
	close(release)
	done.Wait()
	if g.InFlight() != 0 {
		t.Error("reservations leaked after Finish")
	}
	for _, ip := range ips {
		if got := g.InFlightForIP(ip); got != 0 {
			t.Errorf("inflight for %s after Finish = %d", ip, got)
		}
	}
	if got := g.ConsecutiveFailures(); got != AccountFailureThreshold {
		t.Errorf("consecutive failures = %d, want %d (no threshold overshoot)", got, AccountFailureThreshold)
	}
	for _, ip := range ips {
		if got := g.perIP.RecentCount(ip); got != MaxInFlightPerIP {
			t.Errorf("per-IP failures for %s = %d, want %d", ip, got, MaxInFlightPerIP)
		}
	}
	lock := g.accountLockedUntil.Sub(now)
	if lock <= 0 || lock > AccountBackoffBase {
		t.Errorf("account lock = %v, want (0, %v] (no 5m overshoot)", lock, AccountBackoffBase)
	}
	blocked, retry := g.Check("203.0.113.99")
	if !blocked || retry <= 0 || retry > AccountBackoffBase {
		t.Errorf("other-IP check = %v, %v; want account lock <= %v", blocked, retry, AccountBackoffBase)
	}
}

func TestLoginGuardConcurrentGlobalReservations(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	g := NewLoginGuardWithClock(func() time.Time { return now })
	g.accountThreshold = 0 // isolate the global failure/reservation cap
	const attempts = 40
	start := make(chan struct{})
	release := make(chan struct{})
	var begun, done sync.WaitGroup
	var allowed atomic.Int32
	var missingRetry atomic.Int32
	for i := 0; i < attempts; i++ {
		ip := "192.0.2." + itoa(i)
		begun.Add(1)
		done.Add(1)
		go func(ip string) {
			defer done.Done()
			<-start
			att, ok, retry := g.Begin(ip)
			if !ok {
				if retry <= 0 {
					missingRetry.Add(1)
				}
				begun.Done()
				return
			}
			allowed.Add(1)
			begun.Done()
			<-release
			g.Finish(att, false)
		}(ip)
	}
	close(start)
	begun.Wait()
	if got := allowed.Load(); got != GlobalLoginMaxFailures {
		t.Errorf("global reservations allowed = %d, want %d", got, GlobalLoginMaxFailures)
	}
	if got := missingRetry.Load(); got != 0 {
		t.Errorf("%d blocked attempts missing a positive retry duration", got)
	}
	close(release)
	done.Wait()
	if len(g.globalFailures) != GlobalLoginMaxFailures {
		t.Errorf("global failures = %d, want %d", len(g.globalFailures), GlobalLoginMaxFailures)
	}
	_, ok, retry := g.Begin("192.0.2.200")
	if ok || retry <= 0 {
		t.Errorf("post-global Begin = ok:%v retry:%v, want blocked", ok, retry)
	}
	if retry > GlobalLoginFailureWindow {
		t.Errorf("global retry = %v, exceeds window %v", retry, GlobalLoginFailureWindow)
	}
}

func TestLoginGuardConcurrentSuccessNotLocked(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	g := NewLoginGuardWithClock(func() time.Time { return now })
	const wrongAttempts = AccountFailureThreshold - 1
	const total = wrongAttempts + 1
	start := make(chan struct{})
	wrongRelease := make(chan struct{})
	successRelease := make(chan struct{})
	msgs := make(chan bool, total)
	var begun, allDone, wrongDone sync.WaitGroup
	for i := 0; i < total; i++ {
		success := i == total-1
		begun.Add(1)
		allDone.Add(1)
		if !success {
			wrongDone.Add(1)
		}
		ip := "203.0.113." + itoa(60+i)
		go func(success bool, ip string) {
			defer allDone.Done()
			<-start
			att, ok, _ := g.Begin(ip)
			begun.Done()
			msgs <- ok
			if !ok {
				if !success {
					wrongDone.Done()
				}
				return
			}
			if success {
				<-successRelease
				g.Finish(att, true)
				return
			}
			defer wrongDone.Done()
			<-wrongRelease
			g.Finish(att, false)
		}(success, ip)
	}
	close(start)
	begun.Wait()
	allowed := 0
	for i := 0; i < total; i++ {
		if <-msgs {
			allowed++
		}
	}
	if allowed != total {
		t.Fatalf("allowed = %d, want all %d concurrent reservations", allowed, total)
	}
	close(wrongRelease)
	wrongDone.Wait()
	if g.InFlight() != 1 {
		t.Errorf("inflight after wrong completions = %d, want 1 (success still reserved)", g.InFlight())
	}
	if got := g.ConsecutiveFailures(); got != wrongAttempts {
		t.Errorf("consecutive failures before success = %d, want %d", got, wrongAttempts)
	}
	close(successRelease)
	allDone.Wait()
	if g.InFlight() != 0 {
		t.Errorf("inflight after completion = %d", g.InFlight())
	}
	if got := g.ConsecutiveFailures(); got != 0 {
		t.Errorf("consecutive failures after final success = %d, want 0", got)
	}
	if !g.accountLockedUntil.IsZero() {
		t.Errorf("account lock remained after success: %v", g.accountLockedUntil)
	}
}

func TestAuthenticatorVerifyConcurrencyBounded(t *testing.T) {
	phc, err := HashPasswordWithParams("concurrency-password", testArgon2Params())
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewAuthenticatorWithOptions(AuthenticatorOptions{PasswordHash: phc})
	if err != nil {
		t.Fatal(err)
	}
	const capacity = 2
	a.verifySem = make(chan struct{}, capacity)

	const workers = 8
	var wg sync.WaitGroup
	done := make(chan struct{})
	errCh := make(chan string, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if a.Verify("wrong-password") {
				errCh <- "wrong password accepted"
			}
		}()
	}
	go func() { wg.Wait(); close(done) }()
	maxSeen := 0
	for {
		select {
		case <-done:
			close(errCh)
			for msg := range errCh {
				t.Error(msg)
			}
			if maxSeen > capacity {
				t.Errorf("max concurrent verifications = %d, exceeds semaphore %d", maxSeen, capacity)
			}
			if len(a.verifySem) != 0 {
				t.Errorf("semaphore not released: len=%d", len(a.verifySem))
			}
			if !a.Verify("concurrency-password") {
				t.Error("valid password rejected after concurrent verifications")
			}
			return
		default:
			if n := len(a.verifySem); n > maxSeen {
				maxSeen = n
			}
			runtime.Gosched()
		}
	}
}
