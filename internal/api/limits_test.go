package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRateLimiterRejectsBurst(t *testing.T) {
	s, _ := testServer(t)
	handler := s.Handler()
	for i := 0; i < requestBurst+2; i++ {
		// Distinct URLs miss the response cache, so every request is charged.
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/detectors?n=%d", i), nil))
		if i < requestBurst && rec.Code != http.StatusOK {
			t.Fatalf("request %d = %d before burst was exhausted", i, rec.Code)
		}
		if i >= requestBurst && rec.Code != http.StatusTooManyRequests {
			t.Fatalf("request %d = %d, want 429", i, rec.Code)
		}
	}
}

func TestHeavyConcurrencyLimit(t *testing.T) {
	s, _ := testServer(t)
	for i := 0; i < cap(s.heavy); i++ {
		s.heavy <- struct{}{}
	}
	defer func() {
		for len(s.heavy) > 0 {
			<-s.heavy
		}
	}()

	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/vessels", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("busy heavy endpoint = %d, want 503", rec.Code)
	}

	// Health is intentionally outside the heavy gate so it stays responsive.
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("health under load = %d, want 200", rec.Code)
	}
}

// Cache hits, 304s and cached health cost a map lookup, so polling and replaying cached
// frames must never use up the budget that protects the expensive queries.
func TestRateLimiterDoesNotChargeCacheHitsOr304(t *testing.T) {
	s, _ := testServer(t)
	handler := s.Handler()
	serve := func(path, etag string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if etag != "" {
			req.Header.Set("If-None-Match", etag)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	first := serve("/api/v1/vessels", "")
	if first.Code != http.StatusOK {
		t.Fatalf("first = %d", first.Code)
	}
	etag := first.Header().Get("ETag")
	for i := 0; i < 3*requestBurst; i++ {
		if rec := serve("/api/v1/vessels", ""); rec.Code != http.StatusOK {
			t.Fatalf("cache hit %d = %d, want 200", i, rec.Code)
		}
		if rec := serve("/api/v1/vessels", etag); rec.Code != http.StatusNotModified {
			t.Fatalf("conditional %d = %d, want 304", i, rec.Code)
		}
		if rec := serve("/api/v1/health", ""); rec.Code != http.StatusOK {
			t.Fatalf("health %d = %d, want 200", i, rec.Code)
		}
	}
	// Only the first miss and the first health build were charged, so
	// nearly the whole burst is still available for misses.
	misses := 0
	for i := 0; i < requestBurst; i++ {
		if rec := serve(fmt.Sprintf("/api/v1/detectors?n=%d", i), ""); rec.Code == http.StatusOK {
			misses++
		}
	}
	if misses < requestBurst-2 {
		t.Fatalf("only %d of %d cache misses admitted after free requests", misses, requestBurst)
	}
}

func TestRateLimiterRefundIsCapped(t *testing.T) {
	l := newRateLimiter()
	if !l.allow("ip", time.Now()) {
		t.Fatal("first request rejected")
	}
	l.refund("ip")
	l.refund("ip")
	if got := l.clients["ip"].tokens; got != requestBurst {
		t.Fatalf("tokens = %v, want capped at %d", got, requestBurst)
	}
	l.refund("unknown") // must not create a client entry
	if _, ok := l.clients["unknown"]; ok {
		t.Fatal("refund created a client")
	}
}
