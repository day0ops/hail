package guests

import (
	"container/list"
	"log"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// IPLimiter keeps one wrong-code token bucket per client IP. It forgets a
// bucket once it has refilled, and keeps at most max, dropping the least
// recently spent, so a flood of addresses cannot grow it without bound.
type IPLimiter struct {
	limit rate.Limit
	burst int
	max   int
	// refill is how long an untouched bucket takes to fill up again.
	refill time.Duration

	mu sync.Mutex
	// lru orders buckets by last spend, most recent first.
	lru  *list.List
	byIP map[string]*list.Element
}

type ipBucket struct {
	ip     string
	lim    *rate.Limiter
	spent  time.Time
	logged bool
}

// NewIPLimiter returns a limiter that lets each IP spend limit tokens a
// second with bursts of burst, tracking at most max IPs at once.
func NewIPLimiter(limit rate.Limit, burst, max int) *IPLimiter {
	var refill time.Duration
	if limit != rate.Inf && limit > 0 {
		refill = time.Duration(float64(burst) / float64(limit) * float64(time.Second))
	}
	return &IPLimiter{
		limit:  limit,
		burst:  burst,
		max:    max,
		refill: refill,
		lru:    list.New(),
		byIP:   map[string]*list.Element{},
	}
}

// Take reserves one token from ip's bucket and returns a refund that gives
// it back, for a caller that turns out not to need it. It returns a
// *RateLimitedError when the bucket is empty.
func (l *IPLimiter) Take(ip string, now time.Time) (refund func(), err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.bucket(ip, now)
	r := b.lim.ReserveN(now, 1)
	if !r.OK() {
		return nil, &RateLimitedError{RetryAfter: time.Second}
	}
	if d := r.DelayFrom(now); d > 0 {
		r.CancelAt(now)
		if !b.logged {
			b.logged = true
			log.Printf("join: wrong codes from %s throttled", ip)
		}
		return nil, &RateLimitedError{RetryAfter: d}
	}
	return func() { r.CancelAt(now) }, nil
}

// bucket returns ip's bucket, creating one if ip has none yet, moving it to
// the front of the LRU and evicting refilled or excess buckets. Callers must
// hold mu.
func (l *IPLimiter) bucket(ip string, now time.Time) *ipBucket {
	var b *ipBucket
	if el, ok := l.byIP[ip]; ok {
		b = el.Value.(*ipBucket)
		l.lru.MoveToFront(el)
		if now.Sub(b.spent) >= l.refill {
			b.logged = false
		}
	} else {
		l.evict(now)
		b = &ipBucket{ip: ip, lim: rate.NewLimiter(l.limit, l.burst)}
		l.byIP[ip] = l.lru.PushFront(b)
	}
	b.spent = now
	return b
}

// evict drops buckets that have refilled, which are no different from new
// ones, then the least recently spent while there is no room for one more.
func (l *IPLimiter) evict(now time.Time) {
	for back := l.lru.Back(); back != nil; back = l.lru.Back() {
		b := back.Value.(*ipBucket)
		if len(l.byIP) < l.max && now.Sub(b.spent) < l.refill {
			return
		}
		l.lru.Remove(back)
		delete(l.byIP, b.ip)
	}
}
