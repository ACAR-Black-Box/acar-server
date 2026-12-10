package auth

import (
	"sync"
	"time"
)

const (
	freeFailures    = 4           // failures allowed before any delay
	maxThrottleWait = time.Minute // the delay never grows beyond this
	throttleForget  = time.Hour   // a key idle this long starts afresh
	throttleMaxKeys = 10_000      // bounds memory under a flood of usernames
)

// throttle slows down repeated failures on a key (a username, or the Setup
// code), in memory only. It never locks a key out: after freeFailures
// failures, each further attempt must wait a delay that doubles from one
// second up to a minute. A success clears the key.
type throttle struct {
	now func() time.Time

	mu      sync.Mutex
	entries map[string]throttleEntry
}

type throttleEntry struct {
	failures int
	last     time.Time // time of the latest failure
}

func newThrottle(now func() time.Time) *throttle {
	return &throttle{now: now, entries: make(map[string]throttleEntry)}
}

// wait returns how long key must wait before its next attempt, 0 if none.
func (t *throttle) wait(key string) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, ok := t.entries[key]
	if !ok {
		return 0
	}
	if w := e.last.Add(delayAfter(e.failures)).Sub(t.now()); w > 0 {
		return w
	}
	return 0
}

func (t *throttle) failure(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	e, ok := t.entries[key]
	if !ok && len(t.entries) >= throttleMaxKeys {
		t.prune(now)
	}
	if now.Sub(e.last) > throttleForget {
		e.failures = 0
	}
	t.entries[key] = throttleEntry{failures: e.failures + 1, last: now}
}

func (t *throttle) success(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.entries, key)
}

// prune makes room until a tenth of it is free, so it runs rarely. It drops
// forgotten keys first, then keys not slowed down yet, and only then keys
// that are: flooding the throttle with other names should not wipe the
// count of a username under attack.
func (t *throttle) prune(now time.Time) {
	for k, e := range t.entries {
		if now.Sub(e.last) > throttleForget {
			delete(t.entries, k)
		}
	}
	for _, slowed := range []bool{false, true} {
		for k, e := range t.entries { // map order is random
			if len(t.entries) < throttleMaxKeys*9/10 {
				return
			}
			if (e.failures > freeFailures) == slowed {
				delete(t.entries, k)
			}
		}
	}
}

func delayAfter(failures int) time.Duration {
	if failures <= freeFailures {
		return 0
	}
	if n := failures - freeFailures - 1; n < 6 {
		return min(time.Second<<n, maxThrottleWait)
	}
	return maxThrottleWait
}
