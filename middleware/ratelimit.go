package middleware

import (
	"hash/maphash"
	"math"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ulims/opengo"
)

// RateLimitConfig configures RateLimit.
type RateLimitConfig struct {
	// Limit requests per Window (token bucket refill rate). Required.
	Limit  int
	Window time.Duration // default 1 minute
	// Burst is the bucket size (default Limit).
	Burst int
	// MaxKeys caps stored buckets across this limiter. When full, requests
	// for new keys receive 429 until idle buckets are reclaimed. Existing
	// keys keep their budgets. A nonpositive value leaves the cap disabled.
	MaxKeys int
	// Key buckets requests. Default: client IP (use after middleware.ClientIP);
	// key by principal for authenticated routes.
	Key func(c *opengo.Context) string
	// Skip exempts requests (health checks, internal callers).
	Skip func(c *opengo.Context) bool
	// Now is the clock (tests).
	Now func() time.Time
}

// RateLimit applies a per-instance token bucket and sets X-RateLimit-* and
// Retry-After headers. UseHTTP can integrate a limiter shared across instances.
func RateLimit(cfg RateLimitConfig) opengo.Middleware {
	if cfg.Limit <= 0 {
		panic("opengo/middleware: RateLimitConfig.Limit must be > 0")
	}
	if cfg.Window <= 0 {
		cfg.Window = time.Minute
	}
	if cfg.Burst <= 0 {
		cfg.Burst = cfg.Limit
	}
	if cfg.Key == nil {
		cfg.Key = func(c *opengo.Context) string { return c.RealIP() }
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	l := &limiter{
		rate:    float64(cfg.Limit) / cfg.Window.Seconds(),
		burst:   float64(cfg.Burst),
		idle:    cfg.Window + min(cfg.Window, time.Duration(math.MaxInt64)-cfg.Window),
		seed:    maphash.MakeSeed(),
		maxKeys: int64(cfg.MaxKeys),
	}
	for i := range l.shards {
		l.shards[i].buckets = map[string]*bucket{}
	}
	limitStr := strconv.Itoa(cfg.Burst)

	return func(next opengo.HandlerFunc) opengo.HandlerFunc {
		return func(c *opengo.Context) error {
			if cfg.Skip != nil && cfg.Skip(c) {
				return next(c)
			}
			ok, remaining, wait := l.take(cfg.Key(c), cfg.Now())
			h := c.Response().Header()
			h.Set("X-RateLimit-Limit", limitStr)
			h.Set("X-RateLimit-Remaining", strconv.Itoa(remaining))
			if !ok {
				secs := int(math.Ceil(wait.Seconds()))
				h.Set("Retry-After", strconv.Itoa(max(secs, 1)))
				h.Set("X-RateLimit-Reset", strconv.FormatInt(wait.Milliseconds(), 10))
				return opengo.TooManyRequests("Too many requests, please retry later")
			}
			return next(c)
		}
	}
}

type bucket struct {
	tokens float64
	last   time.Time
}

type shard struct {
	mu        sync.Mutex
	buckets   map[string]*bucket
	lastSweep time.Time
}

type limiter struct {
	rate, burst float64
	idle        time.Duration
	seed        maphash.Seed
	shards      [32]shard
	maxKeys     int64
	keys        atomic.Int64
	sweepMu     sync.Mutex
	lastSweep   time.Time
}

func (l *limiter) take(key string, now time.Time) (ok bool, remaining int, wait time.Duration) {
	s := &l.shards[maphash.String(l.seed, key)%uint64(len(l.shards))]
	if l.maxKeys > 0 && l.keys.Load() >= l.maxKeys {
		l.sweepInactive(now)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if now.Sub(s.lastSweep) > l.idle {
		l.evict(s, now)
	}

	b := s.buckets[key]
	if b == nil {
		if l.maxKeys > 0 && l.keys.Add(1) > l.maxKeys {
			l.keys.Add(-1)
			return false, 0, min(l.idle, time.Second)
		}
		b = &bucket{tokens: l.burst, last: now}
		s.buckets[key] = b
	} else {
		b.tokens = math.Min(l.burst, b.tokens+now.Sub(b.last).Seconds()*l.rate)
		b.last = now
	}
	if b.tokens >= 1 {
		b.tokens--
		return true, int(b.tokens), 0
	}
	need := (1 - b.tokens) / l.rate
	return false, 0, time.Duration(need * float64(time.Second))
}

func (l *limiter) evict(s *shard, now time.Time) {
	for k, b := range s.buckets {
		if now.Sub(b.last) > l.idle {
			delete(s.buckets, k)
			if l.maxKeys > 0 {
				l.keys.Add(-1)
			}
		}
	}
	s.lastSweep = now
}

// Reclaim idle keys in other shards under saturation. Throttle full scans
// and lock one shard at a time so rejected keys cannot trigger a scan each.
func (l *limiter) sweepInactive(now time.Time) {
	if !l.sweepMu.TryLock() {
		return
	}
	defer l.sweepMu.Unlock()
	if now.Sub(l.lastSweep) < min(l.idle, time.Second) {
		return
	}
	l.lastSweep = now
	for i := range l.shards {
		s := &l.shards[i]
		s.mu.Lock()
		l.evict(s, now)
		s.mu.Unlock()
	}
}
