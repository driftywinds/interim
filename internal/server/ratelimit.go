package server

import (
	"container/list"
	"hash/maphash"
	"math"
	"sync"
	"time"
)

const (
	maxRateLimitBuckets    = 20000
	rateLimitShardCount    = 32
	rateLimitShardCapacity = maxRateLimitBuckets / rateLimitShardCount
)

type rateWindow struct {
	count int
	reset time.Time
}

type tokenBucket struct {
	tokens   float64
	capacity float64
	window   time.Duration
	last     time.Time
	element  *list.Element
}

type rateLimitShard struct {
	mu      sync.Mutex
	buckets map[string]*tokenBucket
	lru     *list.List
}

type rateLimiter struct {
	shards [rateLimitShardCount]rateLimitShard
	seed   maphash.Seed
	now    func() time.Time
}

// fixedRateLimiter protects a single global counter that must not be evicted by
// a flood of unrelated keys. It is used for the single admin account.
type fixedRateLimiter struct {
	mu     sync.Mutex
	window rateWindow
}

func (l *fixedRateLimiter) allow(limit int, window time.Duration) (bool, time.Duration) {
	if limit <= 0 {
		return true, 0
	}
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.window.reset.IsZero() || now.After(l.window.reset) {
		l.window = rateWindow{count: 1, reset: now.Add(window)}
		return true, 0
	}
	if l.window.count >= limit {
		return false, time.Until(l.window.reset)
	}
	l.window.count++
	return true, 0
}

func (l *fixedRateLimiter) reset() {
	l.mu.Lock()
	l.window = rateWindow{}
	l.mu.Unlock()
}

func newRateLimiter() *rateLimiter {
	l := &rateLimiter{
		seed: maphash.MakeSeed(),
		now:  time.Now,
	}
	for i := range l.shards {
		l.shards[i].buckets = make(map[string]*tokenBucket)
		l.shards[i].lru = list.New()
	}
	return l
}

func (l *rateLimiter) shardFor(key string) *rateLimitShard {
	return &l.shards[int(maphash.String(l.seed, key)%rateLimitShardCount)]
}

// allow implements a token bucket. The bucket starts full at the configured
// limit and refills continuously at limit/window, so two fixed windows cannot
// stack their bursts at a boundary. It returns false with the wait until the
// next token is available.
func (l *rateLimiter) allow(key string, limit int, window time.Duration) (bool, time.Duration) {
	if limit <= 0 || window <= 0 {
		return true, 0
	}
	now := l.now()
	shard := l.shardFor(key)
	capacity := float64(limit)
	ratePerSecond := float64(limit) / window.Seconds()

	shard.mu.Lock()
	defer shard.mu.Unlock()

	bucket, ok := shard.buckets[key]
	if !ok {
		if len(shard.buckets) >= rateLimitShardCapacity {
			shard.evictOldestLocked()
		}
		element := shard.lru.PushFront(key)
		bucket = &tokenBucket{
			tokens:   capacity,
			capacity: capacity,
			window:   window,
			last:     now,
			element:  element,
		}
		shard.buckets[key] = bucket
	} else {
		if bucket.capacity != capacity || bucket.window != window {
			bucket.tokens = capacity
			bucket.capacity = capacity
			bucket.window = window
			bucket.last = now
		} else if now.After(bucket.last) {
			bucket.tokens += now.Sub(bucket.last).Seconds() * ratePerSecond
			if bucket.tokens > capacity {
				bucket.tokens = capacity
			}
			bucket.last = now
		} else if now.Before(bucket.last) {
			bucket.last = now
		}
		shard.lru.MoveToFront(bucket.element)
	}

	if bucket.tokens < 1 {
		wait := time.Duration(math.Ceil((1 - bucket.tokens) / ratePerSecond * float64(time.Second)))
		if wait < 0 {
			wait = 0
		}
		return false, wait
	}
	bucket.tokens--
	return true, 0
}

// evictOldestLocked removes the least-recently-used bucket in this shard.
// Sharding bounds the storage and avoids a full-map scan under one global lock;
// a flood may evict old live buckets, but it cannot stall unrelated shards.
func (s *rateLimitShard) evictOldestLocked() {
	oldest := s.lru.Back()
	if oldest == nil {
		return
	}
	key, _ := oldest.Value.(string)
	delete(s.buckets, key)
	s.lru.Remove(oldest)
}

func (l *rateLimiter) reset(key string) {
	shard := l.shardFor(key)
	shard.mu.Lock()
	if bucket, ok := shard.buckets[key]; ok {
		delete(shard.buckets, key)
		shard.lru.Remove(bucket.element)
	}
	shard.mu.Unlock()
}

func retrySeconds(d time.Duration) int {
	if d <= 0 {
		return 1
	}
	return int(math.Ceil(d.Seconds()))
}
