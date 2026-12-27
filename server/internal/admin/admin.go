// Package admin implements management authentication for dist-publisher:
// constant-time admin token verification (SHA-256 hashes only), in-memory
// session cookies with expiry/cap/cleanup, and per-IP login failure rate
// limiting.
package admin

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// Management authentication constants.
const (
	// SessionCookieName is a __Host- prefixed cookie: browsers require Secure,
	// Path=/ and no Domain attribute (all enforced in setSessionCookie).
	SessionCookieName       = "__Host-dist_admin_session"
	LegacySessionCookieName = "dist_admin_session"
	SessionTTL              = 12 * time.Hour
	MaxSessions             = 100
	SessionTokenBytes       = 32
	CSRFTokenBytes          = 32

	LoginWindow      = 5 * time.Minute
	MaxLoginFailures = 10

	LoginLimiterMaxKeys = 4096
)

// HashToken returns the lowercase hex SHA-256 of a management token. It is
// used to generate DIST_ADMIN_TOKEN_SHA256 values without storing plaintext
// tokens on the server.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Authenticator verifies a management password. It supports a PHC argon2id
// hash (DIST_ADMIN_PASSWORD_HASH) and the legacy SHA-256 hash
// (DIST_ADMIN_TOKEN_SHA256) with constant-time comparison. In legacy mode a
// successful login transparently stores an argon2id hash in the data
// directory; if the upgrade file is unusable or the env hash changed it
// falls back to the legacy hash. An empty configuration means the admin API
// is not configured.
type Authenticator struct {
	legacyHash        [sha256.Size]byte
	legacyConfigured  bool
	legacyFingerprint string
	envPHC            string
	params            Argon2Params
	store             *PasswordStore
	logger            *slog.Logger
	now               func() time.Time
}

// NewAuthenticator builds an Authenticator from a 64-character hex SHA-256
// hash. An empty hash returns an unconfigured Authenticator (configured=false)
// and no error. Invalid hashes return an error that never echoes the value.
func NewAuthenticator(hexHash string) (*Authenticator, error) {
	return NewAuthenticatorWithOptions(AuthenticatorOptions{LegacySHA256: hexHash})
}

// NewAuthenticatorWithOptions builds an Authenticator with argon2id and/or
// legacy SHA-256 support.
func NewAuthenticatorWithOptions(opts AuthenticatorOptions) (*Authenticator, error) {
	a := &Authenticator{
		params: opts.Params,
		store:  opts.Store,
		logger: opts.Logger,
		now:    opts.Now,
	}
	if a.params == (Argon2Params{}) {
		a.params = DefaultArgon2Params
	} else {
		if a.params.SaltLength == 0 {
			a.params.SaltLength = DefaultArgon2Params.SaltLength
		}
		if a.params.KeyLength == 0 {
			a.params.KeyLength = DefaultArgon2Params.KeyLength
		}
		if err := validateArgon2Params(a.params); err != nil {
			return nil, fmt.Errorf("argon2 parameters: %w", err)
		}
	}
	if a.logger == nil {
		a.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if a.now == nil {
		a.now = time.Now
	}

	if phc := strings.TrimSpace(opts.PasswordHash); phc != "" {
		if err := ValidatePasswordHash(phc); err != nil {
			return nil, fmt.Errorf("DIST_ADMIN_PASSWORD_HASH: %w", err)
		}
		a.envPHC = phc
	}
	if legacy := strings.TrimSpace(opts.LegacySHA256); legacy != "" {
		raw, err := hex.DecodeString(legacy)
		if err != nil || len(raw) != sha256.Size {
			return nil, errors.New("admin token hash must be 64 hex characters")
		}
		a.legacyConfigured = true
		copy(a.legacyHash[:], raw)
		a.legacyFingerprint = legacyHashFingerprint(hex.EncodeToString(raw))
	}
	return a, nil
}

// Configured reports whether an admin password hash (argon2id or legacy
// SHA-256) was configured.
func (a *Authenticator) Configured() bool {
	return a != nil && (a.envPHC != "" || a.legacyConfigured)
}

// Verify checks token against the configured password hash in constant time.
// It always returns false when the authenticator is not configured or token
// is empty. In legacy mode a matching token may transparently upgrade the
// stored hash to argon2id.
func (a *Authenticator) Verify(token string) bool {
	if !a.Configured() || token == "" {
		return false
	}
	if a.envPHC != "" {
		ok, err := VerifyPassword(token, a.envPHC)
		if err != nil {
			a.logger.Warn("configured admin password hash is invalid; login rejected", "error", err)
			return false
		}
		return ok
	}
	return a.verifyLegacyWithUpgrade(token)
}

// Session is an admin session: an opaque cookie token, a CSRF token bound to
// that session, and its expiry.
type Session struct {
	Token     string
	CSRFToken string
	ExpiresAt time.Time
}

type sessionRecord struct {
	csrfToken string
	expiresAt time.Time
}

// SessionStore keeps admin sessions in memory (token -> session). It is safe
// for concurrent use, enforces a hard cap and lazily prunes expired entries.
type SessionStore struct {
	mu       sync.Mutex
	sessions map[string]sessionRecord
	now      func() time.Time
	ttl      time.Duration
	max      int
}

// NewSessionStore returns a SessionStore with the default clock, TTL and cap.
func NewSessionStore() *SessionStore {
	return NewSessionStoreWithClock(time.Now)
}

// NewSessionStoreWithClock returns a SessionStore using clock for expiry.
func NewSessionStoreWithClock(clock func() time.Time) *SessionStore {
	if clock == nil {
		clock = time.Now
	}
	return &SessionStore{
		sessions: make(map[string]sessionRecord),
		now:      clock,
		ttl:      SessionTTL,
		max:      MaxSessions,
	}
}

// Now returns the store's current time.
func (s *SessionStore) Now() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.now()
}

// Create issues a new session token and bound CSRF token (32 random bytes
// each, hex encoded). Expired sessions are pruned first; when the store is at
// capacity the session that expires soonest is evicted.
func (s *SessionStore) Create() (Session, error) {
	raw := make([]byte, SessionTokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return Session{}, fmt.Errorf("generate session token: %w", err)
	}
	token := hex.EncodeToString(raw)
	csrfRaw := make([]byte, CSRFTokenBytes)
	if _, err := rand.Read(csrfRaw); err != nil {
		return Session{}, fmt.Errorf("generate csrf token: %w", err)
	}
	csrfToken := hex.EncodeToString(csrfRaw)

	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	s.pruneLocked(now)
	if s.max > 0 && len(s.sessions) >= s.max {
		// Evict the session that expires earliest (oldest created).
		var oldestToken string
		var oldestExpiry time.Time
		for tok, rec := range s.sessions {
			if oldestToken == "" || rec.expiresAt.Before(oldestExpiry) {
				oldestToken = tok
				oldestExpiry = rec.expiresAt
			}
		}
		if oldestToken != "" {
			delete(s.sessions, oldestToken)
		}
	}
	expires := now.Add(s.ttl)
	s.sessions[token] = sessionRecord{csrfToken: csrfToken, expiresAt: expires}
	return Session{Token: token, CSRFToken: csrfToken, ExpiresAt: expires}, nil
}

// Get returns a valid, unexpired session (including its bound CSRF token).
// Expired sessions are removed lazily.
func (s *SessionStore) Get(token string) (Session, bool) {
	if token == "" {
		return Session{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	rec, ok := s.sessions[token]
	if !ok {
		return Session{}, false
	}
	if !rec.expiresAt.After(now) {
		delete(s.sessions, token)
		return Session{}, false
	}
	return Session{Token: token, CSRFToken: rec.csrfToken, ExpiresAt: rec.expiresAt}, true
}

// Delete removes a session token if present.
func (s *SessionStore) Delete(token string) {
	if token == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, token)
}

// Len returns the number of stored sessions (including expired ones not yet
// pruned).
func (s *SessionStore) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions)
}

// Prune removes all expired sessions and returns how many were removed.
func (s *SessionStore) Prune() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pruneLocked(s.now())
}

func (s *SessionStore) pruneLocked(now time.Time) int {
	removed := 0
	for tok, rec := range s.sessions {
		if !rec.expiresAt.After(now) {
			delete(s.sessions, tok)
			removed++
		}
	}
	return removed
}

// LoginLimiter tracks failed login attempts per client IP within a sliding
// window. Exceeding MaxLoginFailures fails blocked requests with 429.
type LoginLimiter struct {
	mu       sync.Mutex
	attempts map[string][]time.Time
	now      func() time.Time
	window   time.Duration
	max      int
	maxKeys  int
}

// NewLoginLimiter returns a LoginLimiter with the default clock and limits.
func NewLoginLimiter() *LoginLimiter {
	return NewLoginLimiterWithClock(time.Now)
}

// NewLoginLimiterWithClock returns a LoginLimiter using clock.
func NewLoginLimiterWithClock(clock func() time.Time) *LoginLimiter {
	if clock == nil {
		clock = time.Now
	}
	return &LoginLimiter{
		attempts: make(map[string][]time.Time),
		now:      clock,
		window:   LoginWindow,
		max:      MaxLoginFailures,
		maxKeys:  LoginLimiterMaxKeys,
	}
}

// Blocked reports whether ip has reached the failure limit in the current
// window and, if so, how long until the oldest counted failure expires.
func (l *LoginLimiter) Blocked(ip string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	recent := l.recentLocked(ip, now)
	if len(recent) < l.max {
		return false, 0
	}
	retry := recent[0].Add(l.window).Sub(now)
	if retry < 0 {
		retry = 0
	}
	return true, retry
}

// RecordFailure records a failed login attempt for ip. The key count never
// exceeds maxKeys: expired keys are pruned first and, if still over the cap,
// the least-recently-seen keys are evicted.
func (l *LoginLimiter) RecordFailure(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	recent := l.recentLocked(ip, now)
	recent = append(recent, now)
	l.attempts[ip] = recent
	if l.maxKeys > 0 && len(l.attempts) > l.maxKeys {
		l.pruneKeysLocked(now)
		l.evictOldestLocked(len(l.attempts) - l.maxKeys)
	}
}

// Len returns the number of tracked keys after pruning expired windows.
func (l *LoginLimiter) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recentAllLocked(l.now())
	return len(l.attempts)
}

func (l *LoginLimiter) recentAllLocked(now time.Time) {
	cutoff := now.Add(-l.window)
	for ip, all := range l.attempts {
		fresh := false
		for _, t := range all {
			if t.After(cutoff) {
				fresh = true
				break
			}
		}
		if !fresh {
			delete(l.attempts, ip)
		}
	}
}

// Reset clears recorded failures for ip (called after a successful login).
func (l *LoginLimiter) Reset(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.attempts, ip)
}

func (l *LoginLimiter) recentLocked(ip string, now time.Time) []time.Time {
	all := l.attempts[ip]
	if len(all) == 0 {
		return nil
	}
	cutoff := now.Add(-l.window)
	keep := all[:0]
	for _, t := range all {
		if t.After(cutoff) {
			keep = append(keep, t)
		}
	}
	if len(keep) == 0 {
		delete(l.attempts, ip)
		return nil
	}
	l.attempts[ip] = keep
	return keep
}

func (l *LoginLimiter) pruneKeysLocked(now time.Time) {
	l.recentAllLocked(now)
}

// evictOldestLocked removes n keys with the oldest last-seen timestamp so the
// map stays bounded even when every key has fresh failures.
func (l *LoginLimiter) evictOldestLocked(n int) {
	for n > 0 && len(l.attempts) > 0 {
		var oldestKey string
		var oldestLast time.Time
		for key, all := range l.attempts {
			if len(all) == 0 {
				oldestKey = key
				oldestLast = time.Time{}
				break
			}
			last := all[len(all)-1]
			if oldestKey == "" || last.Before(oldestLast) {
				oldestKey = key
				oldestLast = last
			}
		}
		if oldestKey == "" {
			return
		}
		delete(l.attempts, oldestKey)
		n--
	}
}
