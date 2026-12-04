package access

import (
	"net/netip"
	"sync"
	"time"
)

// SubnetLimiter is a token bucket per client subnet (/24 for IPv4, /48 for IPv6).
type SubnetLimiter struct {
	mu      sync.Mutex
	rate    float64 // tokens per second
	burst   float64
	buckets map[netip.Prefix]*bucket
	lastGC  time.Time
	now     func() time.Time
}

type bucket struct {
	tokens float64
	last   time.Time
}

// NewSubnetLimiter allows perMinute requests per subnet with an equal burst.
func NewSubnetLimiter(perMinute int) *SubnetLimiter {
	return &SubnetLimiter{rate: float64(perMinute) / 60, burst: float64(perMinute), buckets: map[netip.Prefix]*bucket{}, now: time.Now}
}

// Subnet returns the aggregation prefix of ip.
func Subnet(ip netip.Addr) netip.Prefix {
	ip = ip.Unmap()
	bits := 48
	if ip.Is4() {
		bits = 24
	}
	p, _ := ip.Prefix(bits)
	return p
}

// Allow consumes one token for ip's subnet.
func (l *SubnetLimiter) Allow(ip netip.Addr) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if now.Sub(l.lastGC) > 10*time.Minute {
		for k, b := range l.buckets {
			if now.Sub(b.last) > 10*time.Minute {
				delete(l.buckets, k)
			}
		}
		l.lastGC = now
	}
	key := Subnet(ip)
	b, ok := l.buckets[key]
	if !ok {
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	}
	b.tokens += now.Sub(b.last).Seconds() * l.rate
	if b.tokens > l.burst {
		b.tokens = l.burst
	}
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// WindowCounter counts events per key in a sliding fixed window (used for the
// x402 free-abort limit, SPEC §5.3.3).
type WindowCounter struct {
	mu     sync.Mutex
	window time.Duration
	events map[string][]time.Time
	now    func() time.Time
}

// NewWindowCounter creates a counter over window.
func NewWindowCounter(window time.Duration) *WindowCounter {
	return &WindowCounter{window: window, events: map[string][]time.Time{}, now: time.Now}
}

// Add records an event for key.
func (w *WindowCounter) Add(key string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.events[key] = append(w.prune(key), w.now())
}

// Count returns the number of events for key inside the window.
func (w *WindowCounter) Count(key string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	ev := w.prune(key)
	if len(ev) == 0 {
		delete(w.events, key)
	} else {
		w.events[key] = ev
	}
	return len(ev)
}

func (w *WindowCounter) prune(key string) []time.Time {
	cut := w.now().Add(-w.window)
	ev := w.events[key]
	i := 0
	for i < len(ev) && ev[i].Before(cut) {
		i++
	}
	return ev[i:]
}
