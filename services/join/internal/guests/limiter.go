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
	ip  string
	lim *rate.Limiter
	// inFlight counts admitted codes not yet known to be right or wrong.
	inFlight int
	// spent is when the bucket was last asked for or spent a token.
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

// Take admits one code from ip for checking. It counts as in flight until the
// caller reports, exactly once, whether the code was wrong; only a wrong code
// spends a token. Take returns a *RateLimitedError when the codes in flight
// could spend every token left, so they can never spend more than the bucket
// holds.
func (l *IPLimiter) Take(ip string, now time.Time) (settle func(wrong bool, now time.Time), err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	el := l.bucket(ip, now)
	b := el.Value.(*ipBucket)
	tokens := b.lim.TokensAt(now)
	if d := l.wait(1 + float64(b.inFlight) - tokens); d > 0 {
		if tokens < 1 && !b.logged {
			b.logged = true
			log.Printf("join: wrong codes from %s throttled", ip)
		}
		return nil, &RateLimitedError{RetryAfter: d}
	}
	b.inFlight++
	return func(wrong bool, now time.Time) {
		l.mu.Lock()
		defer l.mu.Unlock()
		b.inFlight--
		if wrong {
			b.lim.ReserveN(now, 1)
			b.spent = now
			// Does nothing if the bucket was evicted meanwhile.
			l.lru.MoveToFront(el)
		}
	}, nil
}

// wait returns how long a bucket takes to gain tokens, 0 if it needs none.
func (l *IPLimiter) wait(tokens float64) time.Duration {
	if tokens <= 0 || l.limit == rate.Inf {
		return 0
	}
	if l.limit <= 0 {
		return rate.InfDuration
	}
	return time.Duration(tokens / float64(l.limit) * float64(time.Second))
}

// bucket returns ip's bucket, creating one if ip has none yet, moving it to
// the front of the LRU and evicting refilled or excess buckets. Callers must
// hold mu.
func (l *IPLimiter) bucket(ip string, now time.Time) *list.Element {
	el, ok := l.byIP[ip]
	if ok {
		b := el.Value.(*ipBucket)
		l.lru.MoveToFront(el)
		if now.Sub(b.spent) >= l.refill {
			b.logged = false
		}
	} else {
		l.evict(now)
		el = l.lru.PushFront(&ipBucket{ip: ip, lim: rate.NewLimiter(l.limit, l.burst)})
		l.byIP[ip] = el
	}
	el.Value.(*ipBucket).spent = now
	return el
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
