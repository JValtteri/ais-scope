package api

import (
	"math"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	// A browser UI polls several endpoints every five seconds; this allows
	// normal use with burst capacity while slowing abusive clients.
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

// withRateLimit applies the per-IP bucket to API requests. Static files are
// served without it because the API owns the expensive queries.
func (s *Server) withRateLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") && !s.rate.allow(clientIP(r), time.Now()) {
			w.Header().Set("Retry-After", "1")
			writeError(w, http.StatusTooManyRequests, errTooManyRequests)
			return
		}
		next.ServeHTTP(w, r)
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
