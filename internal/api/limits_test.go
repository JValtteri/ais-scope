package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRateLimiterRejectsBurst(t *testing.T) {
	s, _ := testServer(t)
	handler := s.Handler()
	for i := 0; i < requestBurst+2; i++ {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/detectors", nil))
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
