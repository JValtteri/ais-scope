package api

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"ais-scope/internal/core"
	"ais-scope/internal/store"
)

// Plan gate (docs/TESTING.md): a full batched playback, as web/replay-frames.js
// plays it after the page has booted, must never be rate limited. The run is
// unpaced, the worst case: the bucket gets no time to refill.
func TestFramesPlaybackHasNo429(t *testing.T) {
	s, first, last := newReplayServer(t)
	handler := s.Handler()
	charged := 0
	fetch := func(path string) []byte {
		t.Helper()
		before := s.rate.clients["192.0.2.1"]
		tokens := float64(requestBurst)
		if before != nil {
			tokens = before.tokens
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code == http.StatusTooManyRequests {
			t.Fatalf("%s rate limited after %d charged requests", path, charged)
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = %d %s", path, rec.Code, rec.Body.String())
		}
		if s.rate.clients["192.0.2.1"].tokens < tokens {
			charged++
		}
		return rec.Body.Bytes()
	}

	// Boot: what the page loads before playback starts.
	bbox := "bbox=8.5,52.5,36.5,66.5"
	for _, path := range []string{
		"/api/v1/health", "/api/v1/detectors", "/api/v1/vessels?" + bbox + "&limit=1000",
		"/api/v1/map/flags?limit=100", "/api/v1/anomalies?limit=500",
	} {
		fetch(path)
	}
	// 200 frames over the range (replaySnapshotMs), in 20-frame batches, each
	// followed by a metadata lookup and the UI's health poll.
	step := time.Duration(math.Ceil(float64(last.Sub(first).Milliseconds())/200/1000)) * time.Second
	play := func() {
		for from := first; !from.After(last); from = from.Add(20 * step) {
			to := from.Add(19 * step)
			if to.After(last) {
				to = last
			}
			var batch replayFramesJSON
			if err := json.Unmarshal(fetch(framesURL(from, to, step, "&limit=1000")), &batch); err != nil {
				t.Fatal(err)
			}
			seen := map[int64]bool{}
			var ids []string
			for _, f := range batch.Frames {
				for _, m := range f.MMSI {
					if !seen[m] {
						seen[m] = true
						ids = append(ids, fmt.Sprint(m))
					}
				}
			}
			sort.Strings(ids)
			if len(ids) > 0 {
				fetch("/api/v1/replay/vessels?mmsi=" + strings.Join(ids, ","))
			}
			fetch("/api/v1/health")
		}
	}
	play()
	play() // replaying the same range is served from the response cache
	t.Logf("%d requests charged, burst %d", charged, requestBurst)
}

// flagsPayloadMaxBytesPerVessel bounds the raw /map/flags JSON per flagged
// vessel for a 500-fix track with one finding (docs/TESTING.md). Without
// simplification such a vessel costs about 18 KB.
const flagsPayloadMaxBytesPerVessel = 8 << 10

// Plan gate: /map/flags sends simplified tracks, so the payload stays bounded
// while every fix in an incident window is still sent.
func TestMapFlagsPayloadBudget(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "flags.db"), 100<<20, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	start := now.Add(-flagTrackRows * time.Minute)
	const vessels = 100
	var fixes []core.Fix
	var anomalies []core.Anomaly
	for v := 0; v < vessels; v++ {
		mmsi := int64(230000000 + v)
		for i := 0; i < flagTrackRows; i++ {
			at := start.Add(time.Duration(i) * time.Minute)
			// A gentle curve with a small zigzag, as real tracks have.
			x := float64(i) / flagTrackRows
			fixes = append(fixes, core.Fix{
				MMSI: mmsi, EventTS: at, ReceivedAt: at, PosAccuracy: true, MsgType: 1, Source: "test",
				Lon: 18 + float64(v)/10 + 2*x, Lat: 58 + float64(v)/20 + 0.5*x*x + 0.001*float64(i%3),
				SOG: core.Ptr(12.0),
			})
		}
		at := start.Add(time.Duration(100+3*v) * time.Minute)
		anomalies = append(anomalies, core.Anomaly{
			MMSI: mmsi, Code: "TELEPORT", DetectorVersion: "test", StartedAt: at, EndedAt: at.Add(time.Minute),
			Severity: 0.8, Confidence: 0.9, Summary: "test", Evidence: json.RawMessage(`{}`),
		})
	}
	if _, err := st.UpsertFixes(ctx(), fixes); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertAnomalies(ctx(), anomalies); err != nil {
		t.Fatal(err)
	}
	s := New(st, "")
	s.now = func() time.Time { return now }

	rec := getRaw(t, s, "/api/v1/map/flags?limit=100", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("flags = %d %s", rec.Code, rec.Body.String())
	}
	raw := rec.Body.Bytes()
	var body struct {
		Items []struct {
			MMSI        int64       `json:"mmsi"`
			Points      [][]float64 `json:"points"`
			PointsTotal int         `json:"points_total"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Items) != vessels {
		t.Fatalf("items = %d, want %d", len(body.Items), vessels)
	}
	points := 0
	for _, item := range body.Items {
		points += len(item.Points)
		if item.PointsTotal != flagTrackRows {
			t.Fatalf("%d: points_total = %d", item.MMSI, item.PointsTotal)
		}
		// The ±1 h window around the 1-minute finding holds 122 fixes.
		var a core.Anomaly
		for _, x := range anomalies {
			if x.MMSI == item.MMSI {
				a = x
			}
		}
		from := a.StartedAt.Add(-flagIncidentWindow).UnixMilli()
		to := a.EndedAt.Add(flagIncidentWindow).UnixMilli()
		inside := 0
		for _, p := range item.Points {
			if ts := int64(p[2]); ts >= from && ts <= to {
				inside++
			}
		}
		if inside != 122 {
			t.Fatalf("%d: %d fixes inside the incident window, want all 122", item.MMSI, inside)
		}
	}
	var gz bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&gz, gzip.BestSpeed)
	_, _ = zw.Write(raw)
	_ = zw.Close()
	t.Logf("%d vessels: %d of %d points, %d B raw, %d B gzip", vessels, points, vessels*flagTrackRows, len(raw), gz.Len())
	if max := vessels * flagsPayloadMaxBytesPerVessel; len(raw) > max {
		t.Fatalf("flags payload %d B, budget %d B", len(raw), max)
	}
}
