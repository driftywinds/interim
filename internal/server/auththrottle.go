package server

import (
	"container/list"
	"hash/maphash"
	"sync"
	"time"
)

const (
	authFailureThreshold     = 5
	authFailureBaseDelay     = 30 * time.Second
	authFailureMaxDelay      = 15 * time.Minute
	authFailureResetAfter    = 24 * time.Hour
	maxAuthFailureEntries    = 16384
	authFailureShardCount    = 16
	authFailureShardCapacity = maxAuthFailureEntries / authFailureShardCount

	loginFailureAlertWindow    = 15 * time.Minute
	loginFailureAlertThreshold = 30
)

type authFailureEntry struct {
	failures     int
	blockedUntil time.Time
	lastFailure  time.Time
	element      *list.Element
}

type authFailureShard struct {
	mu      sync.Mutex
	entries map[string]*authFailureEntry
	lru     *list.List
}

// authFailureTracker applies an in-memory exponential cooldown after repeated
// wrong-password checks. It is separate from the request limiter: malformed
// forms and CSRF failures never advance a failure streak.
type authFailureTracker struct {
	shards [authFailureShardCount]authFailureShard
	seed   maphash.Seed
}

func newAuthFailureTracker() *authFailureTracker {
	tracker := &authFailureTracker{seed: maphash.MakeSeed()}
	for i := range tracker.shards {
		tracker.shards[i].entries = make(map[string]*authFailureEntry)
		tracker.shards[i].lru = list.New()
	}
	return tracker
}

func (t *authFailureTracker) shardFor(key string) *authFailureShard {
	return &t.shards[int(maphash.String(t.seed, key)%authFailureShardCount)]
}

func (t *authFailureTracker) retry(key string, now time.Time) time.Duration {
	shard := t.shardFor(key)
	shard.mu.Lock()
	defer shard.mu.Unlock()
	entry, ok := shard.entries[key]
	if !ok {
		return 0
	}
	if now.Sub(entry.lastFailure) > authFailureResetAfter {
		delete(shard.entries, key)
		shard.lru.Remove(entry.element)
		return 0
	}
	shard.lru.MoveToFront(entry.element)
	if entry.blockedUntil.After(now) {
		return entry.blockedUntil.Sub(now)
	}
	return 0
}

func (t *authFailureTracker) fail(key string, now time.Time) time.Duration {
	shard := t.shardFor(key)
	shard.mu.Lock()
	defer shard.mu.Unlock()
	entry, ok := shard.entries[key]
	if !ok {
		if len(shard.entries) >= authFailureShardCapacity {
			shard.evictOldestLocked()
		}
		element := shard.lru.PushFront(key)
		entry = &authFailureEntry{element: element}
		shard.entries[key] = entry
	} else {
		if now.Sub(entry.lastFailure) > authFailureResetAfter {
			entry.failures = 0
			entry.blockedUntil = time.Time{}
		}
		shard.lru.MoveToFront(entry.element)
	}

	entry.failures++
	entry.lastFailure = now
	delay := time.Duration(0)
	if entry.failures >= authFailureThreshold {
		extra := entry.failures - authFailureThreshold
		if extra >= 5 {
			delay = authFailureMaxDelay
		} else {
			delay = authFailureBaseDelay << extra
		}
		entry.blockedUntil = now.Add(delay)
	} else {
		entry.blockedUntil = time.Time{}
	}
	return delay
}

func (t *authFailureTracker) succeed(key string) {
	shard := t.shardFor(key)
	shard.mu.Lock()
	if entry, ok := shard.entries[key]; ok {
		delete(shard.entries, key)
		shard.lru.Remove(entry.element)
	}
	shard.mu.Unlock()
}

func (s *authFailureShard) evictOldestLocked() {
	oldest := s.lru.Back()
	if oldest == nil {
		return
	}
	key, _ := oldest.Value.(string)
	delete(s.entries, key)
	s.lru.Remove(oldest)
}

// loginFailureObserver logs distributed-failure activity without ever denying a
// login. Its window is observation state only, not an auth gate.
type loginFailureObserver struct {
	mu          sync.Mutex
	windowStart time.Time
	failures    int
	warned      bool
}

func (o *loginFailureObserver) observe(now time.Time) (bool, int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.windowStart.IsZero() || now.Before(o.windowStart) || now.Sub(o.windowStart) >= loginFailureAlertWindow {
		o.windowStart = now
		o.failures = 0
		o.warned = false
	}
	o.failures++
	if o.failures >= loginFailureAlertThreshold && !o.warned {
		o.warned = true
		return true, o.failures
	}
	return false, o.failures
}
