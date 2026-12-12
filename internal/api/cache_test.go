package api

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"ais-scope/internal/core"
)

func TestResponseCacheReuseInvalidationAnd304(t *testing.T) {
	s, _ := testServer(t)
	var calls int
	var version uint64
	s.version = func() uint64 { return version }
	handler := s.cached(func(w http.ResponseWriter, r *http.Request) {
		calls++
		writeJSON(w, http.StatusOK, map[string]any{"calls": calls})
	})
	serve := func(ifNoneMatch string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/cached", nil)
		if ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		rec := httptest.NewRecorder()
		handler(rec, req)
		return rec
	}

	first := serve("")
	if first.Code != http.StatusOK || calls != 1 {
		t.Fatalf("first = %d, calls = %d", first.Code, calls)
	}
	etag := first.Header().Get("ETag")
	if etag == "" || first.Header().Get("Cache-Control") == "no-store" {
		t.Fatalf("missing cache headers: %v", first.Header())
	}

	second := serve(etag)
	if second.Code != http.StatusNotModified || calls != 1 || second.Body.Len() != 0 {
		t.Fatalf("conditional = %d, calls = %d, body = %q", second.Code, calls, second.Body.String())
	}

	third := serve("")
	if third.Code != http.StatusOK || calls != 1 || third.Body.String() != first.Body.String() {
		t.Fatalf("cached = %d, calls = %d, body = %q", third.Code, calls, third.Body.String())
	}

	version = 2
	fourth := serve("")
	if fourth.Code != http.StatusOK || calls != 2 {
		t.Fatalf("after version bump = %d, calls = %d", fourth.Code, calls)
	}
}

func TestCachedEndpointGzip(t *testing.T) {
	s, _ := testServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/vessels", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("Content-Encoding = %q", rec.Header().Get("Content-Encoding"))
	}
	if rec.Header().Get("Vary") != "Accept-Encoding" || rec.Header().Get("ETag") == "" {
		t.Fatalf("missing vary/etag: %v", rec.Header())
	}
	gz, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	plain, err := io.ReadAll(gz)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(plain, &body); err != nil {
		t.Fatalf("invalid gzipped JSON: %v", err)
	}
	if _, ok := body["items"]; !ok {
		t.Fatalf("missing items: %+v", body)
	}
}

func TestHealthIncludesDataVersion(t *testing.T) {
	s, _ := testServer(t)
	s.version = func() uint64 { return 42 }
	code, body := get(t, s, "/api/v1/health")
	if code != http.StatusOK || body["data_version"] != float64(42) {
		t.Fatalf("health = %d %+v", code, body)
	}
}

func TestHealthIsCachedUntilVersionChanges(t *testing.T) {
	s, now := testServer(t)
	var version uint64 = 1
	s.version = func() uint64 { return version }
	_, first := get(t, s, "/api/v1/health")
	// A write the version does not announce is served from the cache...
	if _, err := s.store.UpsertFixes(ctx(), []core.Fix{{MMSI: 230000009, EventTS: now, ReceivedAt: now,
		Lat: 60, Lon: 25, PosAccuracy: true, MsgType: 1, Source: "test"}}); err != nil {
		t.Fatal(err)
	}
	_, second := get(t, s, "/api/v1/health")
	if second["store"].(map[string]any)["positions"] != first["store"].(map[string]any)["positions"] {
		t.Fatalf("health rebuilt within TTL: %v -> %v", first["store"], second["store"])
	}
	// ...and a new snapshot rebuilds it on the next poll.
	version = 2
	_, third := get(t, s, "/api/v1/health")
	if third["store"].(map[string]any)["positions"] != float64(4) || third["data_version"] != float64(2) {
		t.Fatalf("health after version bump = %+v", third)
	}
}

func TestResponseCacheByteCap(t *testing.T) {
	c := newResponseCache()
	now := time.Now()
	body := make([]byte, 700<<10) // a large replay-frames batch
	for i := 0; i < 100; i++ {
		c.put(strconv.Itoa(i), cacheEntry{status: 200, body: body, expires: now.Add(time.Duration(i) * time.Second)}, now)
		total := 0
		for _, e := range c.entries {
			total += len(e.body)
		}
		if total != c.bytes || c.bytes > maxCacheBytes {
			t.Fatalf("after %d puts: bytes = %d, sum = %d, cap %d", i+1, c.bytes, total, maxCacheBytes)
		}
	}
	// The newest entry is kept; the ones closest to expiry went first.
	if _, ok := c.get("99", now); !ok {
		t.Fatal("newest entry was evicted")
	}
	if _, ok := c.get("1", now); ok {
		t.Fatal("entry closest to expiry survived")
	}
	// A body too big to share is not cached at all.
	c.put("huge", cacheEntry{status: 200, body: make([]byte, maxCacheBytes), expires: now.Add(time.Hour)}, now)
	if _, ok := c.get("huge", now); ok {
		t.Fatal("oversized body was cached")
	}
}
