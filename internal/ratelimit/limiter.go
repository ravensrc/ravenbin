package ratelimit

import (
	"hash/maphash"
	"math"
	"net/netip"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

const shardCount = 32

type visitor struct {
	lim  *rate.Limiter
	seen time.Time
}

type shard struct {
	mu sync.Mutex
	m  map[netip.Addr]*visitor
}

// Limiter holds one token bucket per IPv4 address or IPv6 /64.
type Limiter struct {
	perShard int
	overflow *rate.Limiter
	rps      rate.Limit
	burst    int
	idle     time.Duration
	seed     maphash.Seed
	shards   [shardCount]shard
	stop     chan struct{}
	once     sync.Once
}

// New returns a limiter. rps <= 0 disables limiting.
func New(rps float64, burst int) *Limiter { return NewBounded(rps, burst, 0) }

// NewBounded shares one overflow bucket once a shard is full.
func NewBounded(rps float64, burst, maxClients int) *Limiter {
	l := &Limiter{
		rps:   rate.Limit(rps),
		burst: burst,
		idle:  10 * time.Minute,
		seed:  maphash.MakeSeed(),
		stop:  make(chan struct{}),
	}
	if rps <= 0 {
		return l
	}
	if maxClients > 0 {
		l.perShard = (maxClients + shardCount - 1) / shardCount
		l.overflow = rate.NewLimiter(l.rps, burst)
	}
	for i := range l.shards {
		l.shards[i].m = make(map[netip.Addr]*visitor)
	}
	// Never forget a bucket before it has had time to refill completely.
	if refill := float64(burst) / rps * float64(time.Second); refill > float64(l.idle) {
		l.idle = time.Duration(min(refill, float64(math.MaxInt64/2)))
	}
	go l.cleanup()
	return l
}

// Allow consumes one token for addr.
func (l *Limiter) Allow(addr netip.Addr) bool {
	if l.rps <= 0 {
		return true
	}
	// A single IPv6 subscriber usually controls a whole /64.
	if addr.Is6() {
		if p, err := addr.Prefix(64); err == nil {
			addr = p.Addr()
		}
	}
	s := &l.shards[maphash.Comparable(l.seed, addr)%shardCount]
	s.mu.Lock()
	now := time.Now()
	v := s.m[addr]
	if v == nil {
		if l.perShard > 0 && len(s.m) >= l.perShard {
			s.mu.Unlock()
			return l.overflow.AllowN(now, 1)
		}
		v = &visitor{lim: rate.NewLimiter(l.rps, l.burst)}
		s.m[addr] = v
	}
	v.seen = now
	s.mu.Unlock()
	return v.lim.AllowN(now, 1)
}

// RetryAfter is the whole number of seconds needed to earn one token.
func (l *Limiter) RetryAfter() int {
	if l.rps <= 0 {
		return 0
	}
	return int(math.Ceil(min(1/float64(l.rps), 86400)))
}

// Close stops the cleanup goroutine.
func (l *Limiter) Close() { l.once.Do(func() { close(l.stop) }) }

func (l *Limiter) cleanup() {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case now := <-t.C:
			l.sweep(now)
		case <-l.stop:
			return
		}
	}
}

func (l *Limiter) sweep(now time.Time) {
	for i := range l.shards {
		s := &l.shards[i]
		s.mu.Lock()
		for a, v := range s.m {
			if now.Sub(v.seen) > l.idle {
				delete(s.m, a)
			}
		}
		s.mu.Unlock()
	}
}

func (l *Limiter) size() (n int) {
	for i := range l.shards {
		l.shards[i].mu.Lock()
		n += len(l.shards[i].m)
		l.shards[i].mu.Unlock()
	}
	return n
}
