package admin

import (
	"sync"
	"time"
)

// Login protection thresholds. Per-IP remains 10 failures / 5 minutes
// (MaxLoginFailures / LoginWindow). On top of that:
//
//   - Account backoff: consecutive failed password checks across all clients
//     temporarily lock the single admin account with an exponential delay
//     starting at AccountBackoffBase after AccountFailureThreshold failures,
//     capped at AccountBackoffMax, reset by a successful login. Locked
//     requests do not count as failures, so the lock always expires.
//   - Global rate: at most GlobalLoginMaxFailures failed attempts in any
//     rolling GlobalLoginFailureWindow; once exceeded, all login attempts are
//     rejected until enough failures age out of the window.
const (
	GlobalLoginFailureWindow = 5 * time.Minute
	GlobalLoginMaxFailures   = 30
	AccountFailureThreshold  = 10
	AccountBackoffBase       = 30 * time.Second
	AccountBackoffMax        = 5 * time.Minute
)

// LoginGuard combines the per-IP login limiter with account-level exponential
// backoff and a global failure-rate window. It is safe for concurrent use.
type LoginGuard struct {
	mu    sync.Mutex
	now   func() time.Time
	perIP *LoginLimiter

	globalWindow   time.Duration
	globalMax      int
	globalFailures []time.Time

	accountThreshold    int
	accountBase         time.Duration
	accountMax          time.Duration
	consecutiveFailures int
	accountLockedUntil  time.Time
}

// NewLoginGuard returns a LoginGuard with the default clock and thresholds.
func NewLoginGuard() *LoginGuard {
	return NewLoginGuardWithClock(time.Now)
}

// NewLoginGuardWithClock returns a LoginGuard using clock for all timers.
func NewLoginGuardWithClock(clock func() time.Time) *LoginGuard {
	if clock == nil {
		clock = time.Now
	}
	return &LoginGuard{
		now:              clock,
		perIP:            NewLoginLimiterWithClock(clock),
		globalWindow:     GlobalLoginFailureWindow,
		globalMax:        GlobalLoginMaxFailures,
		accountThreshold: AccountFailureThreshold,
		accountBase:      AccountBackoffBase,
		accountMax:       AccountBackoffMax,
	}
}

// Check reports whether a login attempt from ip is currently blocked and how
// long until the latest applicable restriction expires.
func (g *LoginGuard) Check(ip string) (bool, time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	var retry time.Duration

	if g.accountLockedUntil.After(now) {
		retry = g.accountLockedUntil.Sub(now)
	}
	g.pruneGlobalLocked(now)
	if g.globalMax > 0 && len(g.globalFailures) >= g.globalMax {
		oldest := g.globalFailures[len(g.globalFailures)-g.globalMax]
		if wait := oldest.Add(g.globalWindow).Sub(now); wait > retry {
			retry = wait
		}
	}
	if blocked, wait := g.perIP.Blocked(ip); blocked && wait > retry {
		retry = wait
	}
	if retry < 0 {
		retry = 0
	}
	return retry > 0, retry
}

// RecordFailure records a failed login password check for ip and advances the
// per-IP, global and account counters.
func (g *LoginGuard) RecordFailure(ip string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	g.perIP.RecordFailure(ip)
	g.pruneGlobalLocked(now)
	g.globalFailures = append(g.globalFailures, now)
	if g.globalMax > 0 && len(g.globalFailures) > g.globalMax {
		g.globalFailures = append([]time.Time(nil), g.globalFailures[len(g.globalFailures)-g.globalMax:]...)
	}
	g.consecutiveFailures++
	if g.accountThreshold > 0 && g.consecutiveFailures >= g.accountThreshold {
		g.accountLockedUntil = now.Add(g.accountDelayLocked(g.consecutiveFailures - g.accountThreshold))
	}
}

// Reset clears the per-IP counter and the account-wide consecutive-failure
// backoff after a successful login. The rolling global failure rate is left
// intact so a valid login does not erase ongoing brute-force pressure.
func (g *LoginGuard) Reset(ip string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.perIP.Reset(ip)
	g.consecutiveFailures = 0
	g.accountLockedUntil = time.Time{}
}

// ConsecutiveFailures returns the current account-wide failure streak for
// structured logging (never includes the client address).
func (g *LoginGuard) ConsecutiveFailures() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.consecutiveFailures
}

func (g *LoginGuard) accountDelayLocked(steps int) time.Duration {
	delay := g.accountBase
	if delay <= 0 {
		delay = AccountBackoffBase
	}
	maxDelay := g.accountMax
	if maxDelay <= 0 {
		maxDelay = AccountBackoffMax
	}
	if steps < 0 {
		steps = 0
	}
	for i := 0; i < steps && delay < maxDelay; i++ {
		if delay > maxDelay/2 {
			return maxDelay
		}
		delay *= 2
	}
	if delay > maxDelay {
		return maxDelay
	}
	return delay
}

func (g *LoginGuard) pruneGlobalLocked(now time.Time) {
	cutoff := now.Add(-g.globalWindow)
	keep := g.globalFailures[:0]
	for _, t := range g.globalFailures {
		if t.After(cutoff) {
			keep = append(keep, t)
		}
	}
	g.globalFailures = keep
}
