package api

import (
	"ais-scope/internal/core"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"ais-scope/internal/store"
	"ais-scope/internal/traffic"
)

// BenchmarkReferenceDB times the two heaviest Pi endpoints on a real database
// (ticket 09). Set AIS_SCOPE_BENCH_DB to a database file; it is copied (with
// its -wal and -shm files) into a temporary directory first. Each iteration
// is a cache miss. Scale by about 7x (flags) and 12x (frames) for the Pi.
//
//	AIS_SCOPE_BENCH_DB=/tmp/x/ais-scope.db go test ./internal/api -run '^$' -bench ReferenceDB -benchtime 10x
func BenchmarkReferenceDB(b *testing.B) {
	src := os.Getenv("AIS_SCOPE_BENCH_DB")
	if src == "" {
		b.Skip("AIS_SCOPE_BENCH_DB not set")
	}
	dst := filepath.Join(b.TempDir(), "ref.db")
	for _, suffix := range []string{"", "-wal", "-shm"} {
		data, err := os.ReadFile(src + suffix)
		if err != nil {
			if suffix != "" && os.IsNotExist(err) {
				continue
			}
			b.Fatal(err)
		}
		if err := os.WriteFile(dst+suffix, data, 0o600); err != nil {
			b.Fatal(err)
		}
	}
	st, err := store.Open(dst, 100<<20, 96*time.Hour)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = st.Close() })
	buf, err := traffic.Open(ctx(), st, traffic.DefaultConfig(), traffic.WithLogger(log.New(io.Discard, "", 0)))
	if err != nil {
		b.Fatal(err)
	}
	stats, err := st.Stats(ctx())
	if err != nil {
		b.Fatal(err)
	}
	s := New(st, "", WithTraffic(buf))
	h := s.Handler()
	nonce := 0
	run := func(b *testing.B, path func(i int) string) {
		var bytes int
		for n := 0; n < b.N; n++ {
			nonce++
			i := nonce
			// A fresh server state per request would reload the DB; instead
			// vary the query so every request misses the response cache, and
			// reset the rate limiter.
			s.rate = newRateLimiter()
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, path(i), nil)
			req.Header.Set("Accept-Encoding", "gzip")
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				b.Fatalf("%s = %d %s", path(i), rec.Code, rec.Body.String())
			}
			bytes = rec.Body.Len()
		}
		b.ReportMetric(float64(bytes), "gzip-bytes")
	}
	b.Run("map_flags", func(b *testing.B) {
		run(b, func(i int) string { return fmt.Sprintf("/api/v1/map/flags?_=%d", i) })
	})
	for _, mode := range []string{"", "&delta=1"} {
		name := "frames20"
		if mode != "" {
			name += "_delta"
		}
		b.Run(name, func(b *testing.B) {
			last := stats.LastFix.UTC().Truncate(time.Second)
			from := last.Add(-19 * time.Minute)
			run(b, func(i int) string {
				return fmt.Sprintf("/api/v1/replay/frames?from=%s&to=%s&step=60000%s&_=%d",
					from.Format(time.RFC3339), last.Format(time.RFC3339), mode, i)
			})
		})
	}
}

// BenchmarkPiShapedFlags rebuilds /map/flags from a saved /map/flags response
// of the Pi (AIS_SCOPE_BENCH_FLAGS_JSON): its findings, vessels and the
// simplified track points are stored, then the payload is rebuilt. The Pi
// holds ~20x the reference DB's findings, so this is the closer model of its
// /map/flags cost; scale by about 7x.
func BenchmarkPiShapedFlags(b *testing.B) {
	src := os.Getenv("AIS_SCOPE_BENCH_FLAGS_JSON")
	if src == "" {
		b.Skip("AIS_SCOPE_BENCH_FLAGS_JSON not set")
	}
	raw, err := os.ReadFile(src)
	if err != nil {
		b.Fatal(err)
	}
	var saved struct {
		Items []struct {
			MMSI     int64 `json:"mmsi"`
			Name     string
			ShipType struct {
				Code *int `json:"code"`
			} `json:"ship_type"`
			Points    [][3]float64 `json:"points"`
			Anomalies []struct {
				MMSI            int64           `json:"mmsi"`
				RelatedMMSI     int64           `json:"related_mmsi"`
				Code            string          `json:"code"`
				DetectorVersion string          `json:"detector_version"`
				StartedAt       time.Time       `json:"started_at"`
				EndedAt         time.Time       `json:"ended_at"`
				Severity        float64         `json:"severity"`
				Confidence      float64         `json:"confidence"`
				Summary         string          `json:"summary"`
				Evidence        json.RawMessage `json:"evidence"`
				IncidentID      int64           `json:"incident_id"`
			} `json:"anomalies"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &saved); err != nil {
		b.Fatal(err)
	}
	st, err := store.Open(filepath.Join(b.TempDir(), "pi.db"), 500<<20, 24*365*time.Hour)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = st.Close() })
	var fixes []core.Fix
	var vessels []core.Vessel
	var anomalies []core.Anomaly
	for _, it := range saved.Items {
		vessels = append(vessels, core.Vessel{MMSI: it.MMSI, Name: it.Name, ShipType: it.ShipType.Code,
			UpdatedAt: time.Now(), Source: "bench"})
		for _, p := range it.Points {
			at := time.UnixMilli(int64(p[2])).UTC()
			fixes = append(fixes, core.Fix{MMSI: it.MMSI, EventTS: at, ReceivedAt: at, Lon: p[0], Lat: p[1],
				PosAccuracy: true, MsgType: 1, Source: "bench"})
		}
		for _, a := range it.Anomalies {
			anomalies = append(anomalies, core.Anomaly{MMSI: a.MMSI, RelatedMMSI: a.RelatedMMSI, Code: a.Code,
				DetectorVersion: a.DetectorVersion, StartedAt: a.StartedAt, EndedAt: a.EndedAt,
				Severity: a.Severity, Confidence: a.Confidence, Summary: a.Summary,
				Evidence: a.Evidence, IncidentID: a.IncidentID})
		}
	}
	for _, step := range []func() error{
		func() error { _, err := st.UpsertFixes(ctx(), fixes); return err },
		func() error { _, err := st.UpsertVessels(ctx(), vessels); return err },
		func() error { _, err := st.UpsertAnomalies(ctx(), anomalies); return err },
	} {
		if err := step(); err != nil {
			b.Fatal(err)
		}
	}
	buf, err := traffic.Open(ctx(), st, traffic.DefaultConfig(), traffic.WithLogger(log.New(io.Discard, "", 0)))
	if err != nil {
		b.Fatal(err)
	}
	s := New(st, "", WithTraffic(buf))
	h := s.Handler()
	var size int
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		s.rate = newRateLimiter()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/map/flags?_=%d", i), nil)
		req.Header.Set("Accept-Encoding", "gzip")
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("flags = %d", rec.Code)
		}
		size = rec.Body.Len()
		if dump := os.Getenv("AIS_SCOPE_BENCH_DUMP"); dump != "" && i == 0 {
			_ = os.WriteFile(dump, rec.Body.Bytes(), 0o600)
		}
	}
	b.ReportMetric(float64(size), "gzip-bytes")
}
