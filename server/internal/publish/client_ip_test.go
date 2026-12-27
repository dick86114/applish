package publish

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dick86114/applish/server/internal/config"
)

func TestResolveClientIPTrustedProxies(t *testing.T) {
	def := newTrustedProxySet(nil) // loopback default
	custom := newTrustedProxySet([]string{"127.0.0.0/8", "::1/128", "10.0.0.0/8"})

	cases := []struct {
		name   string
		remote string
		realIP string
		xff    string
		set    trustedProxySet
		want   string
	}{
		{"untrusted peer ignores forwarded headers", "198.51.100.9:3456", "203.0.113.5", "203.0.113.6", def, "198.51.100.9"},
		{"untrusted ipv6 peer ignores headers", "[2001:db8::1]:443", "203.0.113.5", "203.0.113.6", def, "2001:db8::1"},
		{"loopback peer uses X-Real-IP", "127.0.0.1:1234", "203.0.113.5", "198.51.100.1, 203.0.113.9", def, "203.0.113.5"},
		{"ipv6 loopback peer is trusted", "[::1]:1234", "203.0.113.7", "", def, "203.0.113.7"},
		{"invalid X-Real-IP falls back to XFF", "127.0.0.1:1234", "not-an-ip", "1.2.3.4, 203.0.113.8", def, "203.0.113.8"},
		{"XFF walked right to left skipping trusted hops", "127.0.0.1:1234", "", "1.2.3.4, 203.0.113.5, 127.0.0.1", def, "203.0.113.5"},
		{"XFF skips custom trusted proxy hops", "10.0.0.5:1234", "", "1.2.3.4, 203.0.113.6, 10.1.2.3", custom, "203.0.113.6"},
		{"custom trusted proxies reject loopback peer", "127.0.0.1:1234", "203.0.113.5", "", newTrustedProxySet([]string{"10.0.0.0/8"}), "127.0.0.1"},
		{"malformed XFF rightmost falls back to peer", "127.0.0.1:1234", "", "203.0.113.5, garbage", def, "127.0.0.1"},
		{"all XFF entries trusted falls back to peer", "127.0.0.1:1234", "", "127.0.0.2, ::1", def, "127.0.0.1"},
		{"no headers returns peer", "127.0.0.1:1234", "", "", def, "127.0.0.1"},
		{"ipv4 mapped X-Real-IP normalized", "127.0.0.1:1234", "::ffff:203.0.113.9", "", def, "203.0.113.9"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			header := http.Header{}
			if tc.realIP != "" {
				header.Set("X-Real-IP", tc.realIP)
			}
			if tc.xff != "" {
				header.Set("X-Forwarded-For", tc.xff)
			}
			if got := resolveClientIP(tc.remote, header, tc.set); got != tc.want {
				t.Errorf("resolveClientIP = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestHandlerClientIPUsesConfiguredTrustedProxies(t *testing.T) {
	env := adminEnv(t, func(c *config.Config) {
		c.TrustedProxies = []string{"10.0.0.0/8"}
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/login", nil)
	req.RemoteAddr = "127.0.0.1:4000"
	req.Header.Set("X-Real-IP", "203.0.113.9")
	if got := env.handler.clientIP(req); got != "127.0.0.1" {
		t.Errorf("untrusted peer clientIP = %q, want 127.0.0.1", got)
	}
	req.RemoteAddr = "10.1.2.3:4000"
	if got := env.handler.clientIP(req); got != "203.0.113.9" {
		t.Errorf("trusted proxy clientIP = %q, want 203.0.113.9", got)
	}
}

func TestSlidingWindowLimiterBoundedKeys(t *testing.T) {
	start := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	l := newSlidingWindowLimiter(2, time.Hour)
	l.maxKeys = 8

	for i := 0; i < 100; i++ {
		now := start.Add(time.Duration(i) * time.Second)
		if allowed, _ := l.Allow("key-"+strconv.Itoa(i), now); !allowed {
			t.Fatalf("fresh key %d unexpectedly denied", i)
		}
		if got := l.Len(); got > l.maxKeys {
			t.Fatalf("key count %d exceeds maxKeys %d after %d keys", got, l.maxKeys, i+1)
		}
	}
	if got := l.Len(); got != 8 {
		t.Errorf("Len = %d, want 8", got)
	}
	// Oldest keys were evicted even though all entries are still within the
	// one-hour window.
	if _, ok := l.events["key-0"]; ok {
		t.Error("oldest key should have been evicted")
	}
	now := start.Add(99 * time.Second)
	if _, ok := l.events["key-99"]; !ok {
		t.Error("newest key should be retained")
	}
	if allowed, _ := l.Allow("key-99", now); !allowed {
		t.Error("second event for retained key should be allowed")
	}
	if allowed, _ := l.Allow("key-99", now); allowed {
		t.Error("third event for retained key should be rate limited")
	}
	if got := l.Len(); got > l.maxKeys {
		t.Errorf("key count grew past cap: %d", got)
	}
}

func TestSlidingWindowLimiterExpiredPrunedBeforeActive(t *testing.T) {
	start := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	l := newSlidingWindowLimiter(2, time.Hour)
	l.maxKeys = 3
	if allowed, _ := l.Allow("stale-a", start); !allowed {
		t.Fatal("stale-a first request denied")
	}
	if allowed, _ := l.Allow("stale-b", start); !allowed {
		t.Fatal("stale-b first request denied")
	}
	activeTime := start.Add(50 * time.Minute)
	if allowed, _ := l.Allow("active", activeTime); !allowed {
		t.Fatal("active first request denied")
	}
	// 70m after start: stale-a/stale-b are outside the 1h window, active is
	// still fresh; adding a new key over cap must prune expired keys first and
	// must not evict still-active keys.
	now := activeTime.Add(20 * time.Minute)
	if allowed, _ := l.Allow("fresh", now); !allowed {
		t.Fatal("fresh request denied")
	}
	if l.hasKey("stale-a") || l.hasKey("stale-b") {
		t.Error("expired keys should be pruned before evicting active keys")
	}
	if !l.hasKey("active") || !l.hasKey("fresh") {
		t.Error("active/fresh keys should remain")
	}
	if got := l.Len(); got != 2 {
		t.Errorf("Len = %d, want 2 after pruning expired keys", got)
	}
}

func TestSlidingWindowLimiterConcurrentBounded(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	l := newSlidingWindowLimiter(2, time.Hour)
	l.maxKeys = 32
	const workers = 24
	var wg sync.WaitGroup
	var sharedAllowed atomic.Int32
	start := make(chan struct{})
	for g := 0; g < workers; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			<-start
			for i := 0; i < 50; i++ {
				if allowed, _ := l.Allow("shared", now); allowed {
					sharedAllowed.Add(1)
				}
				key := "key-" + strconv.Itoa((g*5+i)%16)
				l.Allow(key, now)
				l.Len()
			}
		}(g)
	}
	close(start)
	wg.Wait()
	if got := sharedAllowed.Load(); got > 2 {
		t.Errorf("shared key allowed %d times, want <= 2 (limit)", got)
	}
	if got := l.Len(); got > l.maxKeys {
		t.Errorf("Len = %d exceeds maxKeys %d", got, l.maxKeys)
	}
}
