package ais

import (
	"compress/gzip"
	"context"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestClientSendsRequiredHeadersAndDecodesGzip(t *testing.T) {
	var gotUser, gotEncoding, gotFrom, gotTo string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUser = r.Header.Get("Digitraffic-User")
		gotEncoding = r.Header.Get("Accept-Encoding")
		if r.URL.Path == "/api/ais/v1/locations" {
			gotFrom = r.URL.Query().Get("from")
			gotTo = r.URL.Query().Get("to")
		}
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		defer gz.Close()
		if r.URL.Path == "/api/ais/v1/locations" {
			_, _ = gz.Write([]byte(`{"type":"FeatureCollection","dataUpdatedTime":"2026-01-01T00:00:00Z","features":[{"mmsi":230123456,"type":"Feature","geometry":{"type":"Point","coordinates":[24.9,60.1]},"properties":{"mmsi":230123456,"sog":10,"cog":90,"navStat":0,"rot":0,"posAcc":true,"raim":false,"heading":90,"timestamp":7,"timestampExternal":1767225600000}}]}`))
			return
		}
		_, _ = gz.Write([]byte(`[{"mmsi":230123456,"name":"TEST","shipType":70,"timestamp":1767225600000}]`))
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "AISScope-test/1.0", 5*time.Second)
	from := time.UnixMilli(1767225600000).UTC()
	to := from.Add(time.Minute)
	fixes, stats, err := client.FetchLocations(context.Background(), from, to, to)
	if err != nil {
		t.Fatal(err)
	}
	if len(fixes) != 1 || stats.Accepted != 1 {
		t.Fatalf("fixes = %+v, stats = %+v", fixes, stats)
	}
	vessels, err := client.FetchVessels(context.Background(), to)
	if err != nil {
		t.Fatal(err)
	}
	if len(vessels) != 1 || vessels[0].Name != "TEST" {
		t.Fatalf("vessels = %+v", vessels)
	}
	if gotUser != "AISScope-test/1.0" || !strings.Contains(gotEncoding, "gzip") {
		t.Fatalf("missing source identification/encoding: user=%q encoding=%q", gotUser, gotEncoding)
	}
	if gotFrom != "1767225600000" || gotTo != "1767225660000" {
		t.Fatalf("wrong epoch-ms window: %q..%q", gotFrom, gotTo)
	}
}

func TestClientReportsHTTPErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad window", http.StatusBadRequest)
	}))
	defer srv.Close()
	client := NewClient(srv.URL, "test", time.Second)
	if _, _, err := client.FetchLocations(context.Background(), time.Time{}, time.Time{}, time.Now()); err == nil {
		t.Fatal("expected an error for HTTP 400")
	}
}

func TestClientLogsRateLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "7")
		http.Error(w, "slow down", http.StatusTooManyRequests)
	}))
	defer srv.Close()

	var logs strings.Builder
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)

	client := NewClient(srv.URL, "test", time.Second)
	_, _, err := client.FetchLocations(context.Background(), time.Time{}, time.Time{}, time.Now())
	if err == nil {
		t.Fatal("expected an error for HTTP 429")
	}
	line := logs.String()
	if !strings.Contains(line, "rate limited") || !strings.Contains(line, "HTTP 429") || !strings.Contains(line, "Retry-After: 7") {
		t.Fatalf("rate limit was not logged clearly: %q", line)
	}
}
