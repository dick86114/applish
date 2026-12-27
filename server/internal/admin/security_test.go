package admin

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func testArgon2Params() Argon2Params {
	return Argon2Params{MemoryKiB: 8, Iterations: 1, Parallelism: 1, SaltLength: 8, KeyLength: 16}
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
	if !strings.HasPrefix(h1, "$argon2id$v=19$m=8,t=1,p=1$") {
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
	bad := []string{
		"",
		"plain",
		"$argon2i$v=19$m=8,t=1,p=1$AAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=18$m=8,t=1,p=1$AAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=8,t=1$AAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=0,t=1,p=1$AAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=8,t=99,p=1$AAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=8,t=1,p=0$AAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=8,t=1,p=1$bad*base64$AAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=8,t=1,p=1$AAAAAAAAAAA$short",
		"$argon2id$v=19$m=8,t=1,p=1$AAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA$extra",
		"$argon2id$v=19$m=8,t=1,p=1,z=1$AAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=8,m=8,t=1,p=1$AAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA",
	}
	for _, encoded := range bad {
		if err := ValidatePasswordHash(encoded); err == nil {
			t.Errorf("ValidatePasswordHash(%q) unexpectedly succeeded", encoded)
		}
		if _, err := VerifyPassword("x", encoded); err == nil {
			t.Errorf("VerifyPassword(%q) unexpectedly succeeded", encoded)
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
		if got := len(limiter.attempts); got > limiter.maxKeys {
			t.Fatalf("key count %d exceeds maxKeys %d after %d keys", got, limiter.maxKeys, i+1)
		}
	}
	if got := limiter.Len(); got != 16 {
		t.Errorf("Len = %d, want 16", got)
	}
	// Fresh keys stay bounded even though nothing has expired; the oldest
	// keys were evicted and the newest retained.
	if _, ok := limiter.attempts["198.51.100.0"]; ok {
		t.Error("oldest key should have been evicted")
	}
	if _, ok := limiter.attempts["198.51.100.99"]; !ok {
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
	if len(limiter.attempts) > limiter.maxKeys {
		t.Errorf("key count grew past cap: %d", len(limiter.attempts))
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
