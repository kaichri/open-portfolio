package auth

import (
	"sync"
	"time"
)

// LoginLimiter bounds failed login attempts per client and globally using sliding windows.
// State is intentionally in-memory: a restart clears it, which is acceptable for a single-owner MVP.
type LoginLimiter struct {
	mu            sync.Mutex
	now           func() time.Time
	maxPerClient  int
	maxGlobal     int
	window        time.Duration
	clients       map[string][]time.Time
	global        []time.Time
	maxTrackedKey int
}

func NewLoginLimiter(now func() time.Time) *LoginLimiter {
	if now == nil {
		now = time.Now
	}
	return &LoginLimiter{
		now:           now,
		maxPerClient:  5,
		maxGlobal:     20,
		window:        15 * time.Minute,
		clients:       make(map[string][]time.Time),
		maxTrackedKey: 4096,
	}
}

// Configure overrides limiter bounds when positive values are provided (used by tests/config).
func (l *LoginLimiter) Configure(maxPerClient, maxGlobal int, window time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if maxPerClient > 0 {
		l.maxPerClient = maxPerClient
	}
	if maxGlobal > 0 {
		l.maxGlobal = maxGlobal
	}
	if window > 0 {
		l.window = window
	}
}

// Check reports whether a login attempt is currently allowed and, if not, how long until it is.
func (l *LoginLimiter) Check(clientKey string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now().UTC()
	l.pruneLocked(now)
	var retry time.Duration
	if len(l.clients[clientKey]) >= l.maxPerClient {
		retry = maxDuration(retry, remainingWindow(now, l.clients[clientKey][0], l.window))
	}
	if len(l.global) >= l.maxGlobal {
		retry = maxDuration(retry, remainingWindow(now, l.global[0], l.window))
	}
	return retry == 0, retry
}

// RecordFailure records a failed login attempt for the client and globally.
func (l *LoginLimiter) RecordFailure(clientKey string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now().UTC()
	l.pruneLocked(now)
	l.clients[clientKey] = append(l.clients[clientKey], now)
	l.global = append(l.global, now)
	if len(l.clients) > l.maxTrackedKey {
		l.pruneLocked(now)
		if len(l.clients) > l.maxTrackedKey {
			l.clients = make(map[string][]time.Time)
		}
	}
}

// RecordSuccess clears the per-client failure history after a successful login.
func (l *LoginLimiter) RecordSuccess(clientKey string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now().UTC()
	l.pruneLocked(now)
	delete(l.clients, clientKey)
}

func (l *LoginLimiter) pruneLocked(now time.Time) {
	cutoff := now.Add(-l.window)
	prune := func(list []time.Time) []time.Time {
		idx := 0
		for idx < len(list) && !list[idx].After(cutoff) {
			idx++
		}
		if idx == 0 {
			return list
		}
		if idx >= len(list) {
			return nil
		}
		return append([]time.Time(nil), list[idx:]...)
	}
	l.global = prune(l.global)
	for key, list := range l.clients {
		pruned := prune(list)
		if len(pruned) == 0 {
			delete(l.clients, key)
			continue
		}
		l.clients[key] = pruned
	}
}

func remainingWindow(now, oldest time.Time, window time.Duration) time.Duration {
	rem := oldest.Add(window).Sub(now)
	if rem <= 0 {
		return 0
	}
	return rem
}

func maxDuration(a, b time.Duration) time.Duration {
	if b > a {
		return b
	}
	return a
}
