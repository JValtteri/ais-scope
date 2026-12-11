package api

import (
	"context"
	"math"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	// A browser UI polls several endpoints every five seconds; this allows
	// normal use with burst capacity while slowing abusive clients. Only
	// requests that do real work are charged: see withRateLimit.
	requestsPerSecond = 2.0
	requestBurst      = 60
	maxTrackedClients = 4096
	clientIdleTTL     = 5 * time.Minute
	sweepInterval     = time.Minute

	// The store uses a single SQLite connection, so unbounded concurrent map
	// queries would pile up behind it. Admitting a few keeps latency bounded.
	maxConcurrentHeavy = 4
)

type clientBudget struct {
	tokens float64
	last   time.Time
}

// rateLimiter is a small per-IP token bucket. RemoteAddr is used deliberately:
// X-Forwarded-For is client-controlled unless a trusted proxy is configured.
type rateLimiter struct {
	mu        sync.Mutex
	clients   map[string]*clientBudget
	lastSweep time.Time
}

func newRateLimiter() *rateLimiter {
	return &rateLimiter{
		clients:   make(map[string]*clientBudget),
		lastSweep: time.Now(),
	}
}

func (l *rateLimiter) allow(ip string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	if now.Sub(l.lastSweep) >= sweepInterval {
		l.sweep(now)
	}
	budget, ok := l.clients[ip]
	if !ok {
		if len(l.clients) >= maxTrackedClients {
			return false
		}
		budget = &clientBudget{tokens: requestBurst, last: now}
		l.clients[ip] = budget
	}
	if elapsed := now.Sub(budget.last); elapsed > 0 {
		budget.tokens = math.Min(requestBurst, budget.tokens+elapsed.Seconds()*requestsPerSecond)
	}
	budget.last = now
	if budget.tokens < 1 {
		return false
	}
	budget.tokens--
	return true
}

// sweep keeps the client map bounded when an IP stops making requests.
func (l *rateLimiter) sweep(now time.Time) {
	for ip, budget := range l.clients {
		if now.Sub(budget.last) > clientIdleTTL {
			delete(l.clients, ip)
		}
	}
	l.lastSweep = now
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return host
	}
	return r.RemoteAddr
}

// refund returns a token reserved by allow, for a request that turned out to
// cost nothing worth limiting.
func (l *rateLimiter) refund(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if budget, ok := l.clients[ip]; ok {
		budget.tokens = math.Min(requestBurst, budget.tokens+1)
	}
}

// requestCharge records whether a request was served without real work.
type requestCharge struct{ free bool }

type chargeKey struct{}

// markFree tells the rate limiter not to charge this request: a 304, a
// response-cache hit, or a cached /health. Serving those costs a map lookup
// and a write, so charging them would only throttle well-behaved polling and
// playback while protecting nothing.
func markFree(r *http.Request) {
	if c, ok := r.Context().Value(chargeKey{}).(*requestCharge); ok {
		c.free = true
	}
}

// withRateLimit applies the per-IP bucket to API requests. Static files are
// served without it because the API owns the expensive queries. A request
// needs a token to be admitted; the token is given back when the handler
// marks the request free, so only cache misses use up the budget.
func (s *Server) withRateLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			next.ServeHTTP(w, r)
			return
		}
		ip := clientIP(r)
		if !s.rate.allow(ip, time.Now()) {
			w.Header().Set("Retry-After", "1")
			writeError(w, http.StatusTooManyRequests, errTooManyRequests)
			return
		}
		charge := &requestCharge{}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), chargeKey{}, charge)))
		if charge.free {
			s.rate.refund(ip)
		}
	})
}

// heavyOnly rejects requests when the expensive endpoints are already busy.
func (s *Server) heavyOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		select {
		case s.heavy <- struct{}{}:
			defer func() { <-s.heavy }()
		default:
			w.Header().Set("Retry-After", "1")
			writeError(w, http.StatusServiceUnavailable, errServerBusy)
			return
		}
		next(w, r)
	}
}
