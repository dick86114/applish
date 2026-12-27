package admin

import (
	"sync"
	"time"
)

// Login protection thresholds. Per-IP remains 10 failures / 5 minutes
// (MaxLoginFailures / LoginWindow). On top of that:
//
//   - Account backoff: consecutive failed password checks (login or Bearer
//     verification) across all clients temporarily lock the single admin
//     account with an exponential delay starting at AccountBackoffBase after
//     AccountFailureThreshold failures, capped at AccountBackoffMax, reset by
//     a successful verification. Locked requests do not count as failures, so
//     the lock always expires.
//   - Global rate: at most GlobalLoginMaxFailures failed attempts in any
//     rolling GlobalLoginFailureWindow; once exceeded, all verification
//     attempts are rejected until enough failures age out of the window.
const (
	GlobalLoginFailureWindow = 5 * time.Minute
	GlobalLoginMaxFailures   = 30
	AccountFailureThreshold  = 10
	AccountBackoffBase       = 30 * time.Second
	AccountBackoffMax        = 5 * time.Minute
)

// inFlightRetry is the Retry-After hint used when an attempt is rejected only
// because concurrent verification reservations are currently saturated. No
// failure state was counted; the caller may retry after the in-flight attempt
// completes.
const inFlightRetry = time.Second

// LoginAttempt is an opaque reservation returned by Begin and passed to Finish
// after password verification completes.
type LoginAttempt struct {
	id uint64
	ip string
}

// LoginGuard combines per-IP sliding-window failures, account-level
// exponential backoff and a global failure-rate window. It is safe for
// concurrent use.
//
// Begin atomically checks all limits and records an in-flight reservation
// before expensive password verification (Argon2id) starts; Finish releases
// the reservation and records success/failure. In-flight reservations count
// against the per-IP, account and global failure budgets, so a burst of
// concurrent requests cannot pass the limits before the first failure is
// recorded. Requests over a budget get an immediate rate-limit rejection.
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

	nextAttemptID uint64
	inFlight      map[uint64]string
	ipInFlight    map[string]int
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
		inFlight:         make(map[uint64]string),
		ipInFlight:       make(map[string]int),
	}
}

// Check reports whether a verification attempt from ip is currently blocked by
// recorded state and how long until the latest applicable restriction expires.
// It does not reserve an attempt; handlers must use Begin/Finish.
func (g *LoginGuard) Check(ip string) (bool, time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	retry := g.checkLocked(ip, g.now())
	return retry > 0, retry
}

func (g *LoginGuard) checkLocked(ip string, now time.Time) time.Duration {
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
	return retry
}

// Begin atomically checks the per-IP, account and global limits and reserves
// an in-flight verification slot for ip. When allowed is false, retry is the
// time until the applicable restriction expires (at least inFlightRetry for
// reservation saturation). Every successful Begin must be paired with Finish
// (including when the verification fails).
func (g *LoginGuard) Begin(ip string) (LoginAttempt, bool, time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	retry := g.checkLocked(ip, now)

	// In-flight reservations count against the same failure budgets so a
	// concurrent burst cannot exceed per-IP/global limits before Finish.
	perIPLimit := g.perIP.max
	if perIPLimit > 0 {
		failures := g.perIP.RecentCount(ip)
		if failures+g.ipInFlight[ip] >= perIPLimit {
			if inFlightRetry > retry {
				retry = inFlightRetry
			}
		}
	}
	if g.globalMax > 0 && len(g.globalFailures)+len(g.inFlight) >= g.globalMax {
		if inFlightRetry > retry {
			retry = inFlightRetry
		}
	}
	if g.accountThreshold > 0 {
		remaining := g.accountThreshold - g.consecutiveFailures
		if remaining < 1 {
			remaining = 1
		}
		if len(g.inFlight) >= remaining {
			if inFlightRetry > retry {
				retry = inFlightRetry
			}
		}
	}
	if retry > 0 {
		return LoginAttempt{}, false, retry
	}

	g.nextAttemptID++
	id := g.nextAttemptID
	g.inFlight[id] = ip
	g.ipInFlight[ip]++
	return LoginAttempt{id: id, ip: ip}, true, 0
}

// Finish releases the reservation acquired by Begin and records the outcome
// atomically: success resets the per-IP counter and account backoff (the
// rolling global failure window is left intact); failure advances the per-IP,
// global and account failure counters. Unknown/duplicate attempts are ignored.
func (g *LoginGuard) Finish(attempt LoginAttempt, success bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	ip, ok := g.releaseLocked(attempt)
	if !ok {
		return
	}
	now := g.now()
	if success {
		g.resetLocked(ip)
		return
	}
	g.recordFailureLocked(ip, now)
}

// Cancel releases a Begin reservation without recording success or failure
// (for malformed requests rejected before password verification).
func (g *LoginGuard) Cancel(attempt LoginAttempt) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.releaseLocked(attempt)
}

func (g *LoginGuard) releaseLocked(attempt LoginAttempt) (string, bool) {
	ip, ok := g.inFlight[attempt.id]
	if !ok {
		return "", false
	}
	delete(g.inFlight, attempt.id)
	if n := g.ipInFlight[ip]; n <= 1 {
		delete(g.ipInFlight, ip)
	} else {
		g.ipInFlight[ip] = n - 1
	}
	return ip, true
}

func (g *LoginGuard) recordFailureLocked(ip string, now time.Time) {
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

func (g *LoginGuard) resetLocked(ip string) {
	g.perIP.Reset(ip)
	g.consecutiveFailures = 0
	g.accountLockedUntil = time.Time{}
}

// RecordFailure records a failed password check for ip and advances the
// per-IP, global and account counters without an in-flight reservation. It is
// kept for sequential callers/tests; request handlers use Begin/Finish.
func (g *LoginGuard) RecordFailure(ip string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.recordFailureLocked(ip, g.now())
}

// Reset clears the per-IP counter and the account-wide consecutive-failure
// backoff after a successful verification. It is kept for sequential
// callers/tests; request handlers use Finish(attempt, true).
func (g *LoginGuard) Reset(ip string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.resetLocked(ip)
}

// ConsecutiveFailures returns the current account-wide failure streak for
// structured logging (never includes the client address).
func (g *LoginGuard) ConsecutiveFailures() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.consecutiveFailures
}

// InFlight returns the number of verification attempts currently reserved.
func (g *LoginGuard) InFlight() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.inFlight)
}

// InFlightForIP returns the number of reserved attempts for ip.
func (g *LoginGuard) InFlightForIP(ip string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.ipInFlight[ip]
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
