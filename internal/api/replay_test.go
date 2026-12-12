package api

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ais-scope/internal/core"
	"ais-scope/internal/store"
	"ais-scope/internal/traffic"
)

type replayFrameJSON struct {
	T       int64      `json:"t"`
	MMSI    []int64    `json:"mmsi"`
	Lon     []float64  `json:"lon"`
	Lat     []float64  `json:"lat"`
	COG     []*float64 `json:"cog"`
	SOG     []*float64 `json:"sog"`
	Heading []*float64 `json:"heading"`
	Age     []int64    `json:"age"`
	Drop    []int64    `json:"drop"`
}

type replayFramesJSON struct {
	Count     int               `json:"count"`
	Entries   int               `json:"entries"`
	Truncated bool              `json:"truncated"`
	Next      *string           `json:"next"`
	StepMS    int64             `json:"step_ms"`
	Delta     bool              `json:"delta"`
	Frames    []replayFrameJSON `json:"frames"`
}

// newReplayServer persists 40 vessels with a fix every 7 minutes for 4 hours
// (some silent for the second half, some starting late), loads a buffer from
// the store as a restarted server would, then ingests RAM-only fixes after
// the stored range.
func newReplayServer(t *testing.T) (*Server, time.Time, time.Time) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "replay.db"), 100<<20, 48*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	start := time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC)
	var fixes []core.Fix
	for v := 0; v < 40; v++ {
		for s := 0; s < 35; s++ {
			if v%5 == 0 && s > 17 { // goes silent
				continue
			}
			if v%7 == 0 && s < 10 { // appears later
				continue
			}
			at := start.Add(time.Duration(s)*7*time.Minute + time.Duration(v)*5*time.Second)
			f := core.Fix{
				MMSI: 230000000 + int64(v), EventTS: at, ReceivedAt: at.Add(time.Second),
				Lat: 59 + float64(v)/50 + float64(s)/700, Lon: 20 + float64(s)/300 + float64(v)/97,
				SOG: core.Ptr(10 + float64(v%3)), PosAccuracy: true, MsgType: 1, Source: "test",
			}
			if v%4 != 0 {
				f.COG = core.Ptr(float64((s*37 + v*11) % 360))
				f.Heading = core.Ptr(float64((s*29 + v*13) % 360))
			}
			fixes = append(fixes, f)
		}
	}
	if _, err := st.UpsertFixes(ctx(), fixes); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertVessels(ctx(), []core.Vessel{{
		MMSI: 230000001, Name: "FRAMED", ShipType: core.Ptr(70), UpdatedAt: start, Source: "test",
	}}); err != nil {
		t.Fatal(err)
	}
	buf := traffic.New(st, traffic.DefaultConfig(), traffic.WithLogger(log.New(io.Discard, "", 0)))
	if err := buf.Load(ctx()); err != nil {
		t.Fatal(err)
	}
	last := start.Add(34*7*time.Minute + 39*5*time.Second)
	now := last.Add(10 * time.Minute)
	// RAM-only fixes newer than everything on disk.
	live := []core.Fix{
		{MMSI: 230000003, EventTS: last.Add(2 * time.Minute), ReceivedAt: last.Add(2 * time.Minute),
			Lat: 59.5, Lon: 21.5, SOG: core.Ptr(4.0), PosAccuracy: true, MsgType: 1, Source: "test"},
		{MMSI: 230009999, EventTS: last.Add(3 * time.Minute), ReceivedAt: last.Add(3 * time.Minute),
			Lat: 59.6, Lon: 21.6, PosAccuracy: true, MsgType: 1, Source: "test"},
	}
	if _, err := buf.Ingest(ctx(), live, nil, now); err != nil {
		t.Fatal(err)
	}
	s := New(st, "", WithTraffic(buf))
	s.now = func() time.Time { return now }
	return s, start, last.Add(3 * time.Minute)
}

func getRaw(t *testing.T, s *Server, path string, header map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func getFrames(t *testing.T, s *Server, path string) replayFramesJSON {
	t.Helper()
	rec := getRaw(t, s, path, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s = %d %s", path, rec.Code, rec.Body.String())
	}
	var out replayFramesJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("invalid frames JSON: %v (%s)", err, rec.Body.String())
	}
	return out
}

func framesURL(from, to time.Time, step time.Duration, extra string) string {
	return fmt.Sprintf("/api/v1/replay/frames?bbox=8.5,52.5,31,66.5&from=%s&to=%s&step=%d%s",
		from.UTC().Format(time.RFC3339Nano), to.UTC().Format(time.RFC3339Nano), step.Milliseconds(), extra)
}

func ptrEq(a any, b *float64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return math.Abs(a.(float64)-*b) < 0.051
}

// Every frame must hold exactly what /api/v1/vessels returns for that time:
// the same vessels, positions (to the frame's 5-decimal precision), motion and
// age. The range covers index lookups, the newest-fix edge, and the RAM-only
// fixes after the stored range (the store path).
func TestReplayFramesMatchPerBucketVessels(t *testing.T) {
	s, first, last := newReplayServer(t)
	step := 11 * time.Minute
	from := first.Add(-5 * time.Minute)
	got := getFrames(t, s, framesURL(from, last, step, ""))
	if got.Truncated || got.Count != len(got.Frames) || got.Count < 20 {
		t.Fatalf("count=%d truncated=%v frames=%d", got.Count, got.Truncated, len(got.Frames))
	}
	if final := got.Frames[len(got.Frames)-1].T; final != last.UnixMilli() {
		t.Fatalf("final frame at %d, want off-grid end %d", final, last.UnixMilli())
	}
	entries := 0
	for i, frame := range got.Frames {
		if i > 0 && frame.T <= got.Frames[i-1].T {
			t.Fatalf("frame times not increasing at %d", i)
		}
		at := time.UnixMilli(frame.T).UTC()
		code, body := get(t, s, "/api/v1/vessels?bbox=8.5,52.5,31,66.5&limit=1000&t="+at.Format(time.RFC3339Nano))
		if code != http.StatusOK {
			t.Fatalf("vessels at %s = %d", at, code)
		}
		items := body["items"].([]any)
		n := len(frame.MMSI)
		if len(frame.Lon) != n || len(frame.Lat) != n || len(frame.COG) != n ||
			len(frame.SOG) != n || len(frame.Heading) != n || len(frame.Age) != n {
			t.Fatalf("frame %d columns have different lengths", i)
		}
		if n != len(items) {
			t.Fatalf("frame %d at %s has %d vessels, /vessels has %d", i, at, n, len(items))
		}
		entries += n
		byMMSI := map[int64]map[string]any{}
		for _, raw := range items {
			item := raw.(map[string]any)
			byMMSI[int64(item["mmsi"].(float64))] = item
		}
		for j, mmsi := range frame.MMSI {
			if j > 0 && mmsi <= frame.MMSI[j-1] {
				t.Fatalf("frame %d is not sorted by MMSI", i)
			}
			item, ok := byMMSI[mmsi]
			if !ok {
				t.Fatalf("frame %d has %d, /vessels does not", i, mmsi)
			}
			if math.Abs(item["lon"].(float64)-frame.Lon[j]) > 6e-6 || math.Abs(item["lat"].(float64)-frame.Lat[j]) > 6e-6 {
				t.Fatalf("frame %d mmsi %d at %v,%v; /vessels %v,%v", i, mmsi, frame.Lon[j], frame.Lat[j], item["lon"], item["lat"])
			}
			if !ptrEq(item["cog_deg"], frame.COG[j]) || !ptrEq(item["sog_kn"], frame.SOG[j]) || !ptrEq(item["heading_deg"], frame.Heading[j]) {
				t.Fatalf("frame %d mmsi %d motion differs: %v/%v/%v vs %v/%v/%v", i, mmsi,
					frame.COG[j], frame.SOG[j], frame.Heading[j], item["cog_deg"], item["sog_kn"], item["heading_deg"])
			}
			if int64(item["stale_s"].(float64)) != frame.Age[j] {
				t.Fatalf("frame %d mmsi %d age %d, stale_s %v", i, mmsi, frame.Age[j], item["stale_s"])
			}
		}
	}
	if entries != got.Entries || entries == 0 {
		t.Fatalf("entries = %d, reported %d", entries, got.Entries)
	}
	// The first frame is before any fix; the last shows the RAM-only vessel.
	if len(got.Frames[0].MMSI) != 0 {
		t.Fatalf("frame before the first fix has %d vessels", len(got.Frames[0].MMSI))
	}
	lastFrame := got.Frames[len(got.Frames)-1]
	if lastFrame.MMSI[len(lastFrame.MMSI)-1] != 230009999 {
		t.Fatalf("RAM-only vessel missing from the final frame")
	}
}

func TestReplayFramesCaps(t *testing.T) {
	s, first, last := newReplayServer(t)

	// Too many frames: cut at maxReplayFrames, next points at the first one left out.
	got := getFrames(t, s, framesURL(first, last, time.Minute, ""))
	if got.Count != maxReplayFrames || !got.Truncated || got.Next == nil {
		t.Fatalf("count=%d truncated=%v next=%v", got.Count, got.Truncated, got.Next)
	}
	wantNext := first.Add(maxReplayFrames * time.Minute).UTC().Format("2006-01-02T15:04:05.000Z07:00")
	if *got.Next != wantNext {
		t.Fatalf("next = %s, want %s", *got.Next, wantNext)
	}

	// Entry cap: whole frames only, always at least one.
	old := maxFrameEntries
	t.Cleanup(func() { maxFrameEntries = old })
	maxFrameEntries = 70
	got = getFrames(t, s, framesURL(first.Add(2*time.Hour), last, 10*time.Minute, ""))
	if !got.Truncated || got.Entries > 70 || got.Count < 1 || got.Next == nil {
		t.Fatalf("entry cap: count=%d entries=%d truncated=%v", got.Count, got.Entries, got.Truncated)
	}
	maxFrameEntries = 1
	got = getFrames(t, s, framesURL(first.Add(2*time.Hour), last, 10*time.Minute, ""))
	if got.Count != 1 || !got.Truncated {
		t.Fatalf("a single oversized frame must still be served: count=%d", got.Count)
	}
	maxFrameEntries = old

	// Per-frame limit, the same as /vessels?limit.
	got = getFrames(t, s, framesURL(first.Add(2*time.Hour), first.Add(3*time.Hour), 30*time.Minute, "&limit=5"))
	for _, f := range got.Frames {
		if len(f.MMSI) > 5 {
			t.Fatalf("limit ignored: %d vessels", len(f.MMSI))
		}
	}

	for _, bad := range []string{
		"/api/v1/replay/frames?from=2026-03-01T08:00:00Z&to=2026-03-01T09:00:00Z",
		framesURL(first, last, 500*time.Millisecond, ""),
		framesURL(last, first, time.Minute, ""),
		"/api/v1/replay/frames?from=yesterday&to=2026-03-01T09:00:00Z&step=60000",
		"/api/v1/replay/frames?bbox=1,2,3&from=2026-03-01T08:00:00Z&to=2026-03-01T09:00:00Z&step=60000",
	} {
		if rec := getRaw(t, s, bad, nil); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s = %d, want 400", bad, rec.Code)
		}
	}
}

func TestReplayFramesUseResponseCache(t *testing.T) {
	s, first, last := newReplayServer(t)
	path := framesURL(first, last, 20*time.Minute, "")
	h := s.Handler()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	etag := rec.Header().Get("ETag")
	if rec.Code != http.StatusOK || etag == "" || rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("first = %d etag=%q enc=%q", rec.Code, etag, rec.Header().Get("Content-Encoding"))
	}
	req = httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Accept-Encoding", "gzip")
	req.Header.Set("If-None-Match", etag)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("revalidation = %d, want 304", rec.Code)
	}
}

func TestReplayFramesStoreOnly(t *testing.T) {
	s, now := testServer(t)
	got := getFrames(t, s, framesURL(now.Add(-2*time.Minute), now, time.Minute, ""))
	if got.Count != 3 || len(got.Frames[0].MMSI) != 0 || len(got.Frames[2].MMSI) != 2 {
		t.Fatalf("store-only frames = %+v", got)
	}
}

func TestReplayVesselsMetadata(t *testing.T) {
	s, _, _ := newReplayServer(t)
	code, body := get(t, s, "/api/v1/replay/vessels?mmsi=230000001,230000002,230000001")
	if code != http.StatusOK || body["count"] != float64(2) {
		t.Fatalf("meta = %d %+v", code, body)
	}
	items := body["items"].([]any)
	named := items[0].(map[string]any)
	if named["name"] != "FRAMED" || named["ship_type_group"] == "unknown" || named["flag"] != "FI" || named["known"] != true {
		t.Fatalf("named vessel = %+v", named)
	}
	anon := items[1].(map[string]any)
	if anon["known"] != false || anon["flag"] != "FI" || anon["ship_type_label"] != "Not reported" {
		t.Fatalf("vessel without metadata = %+v", anon)
	}
	ids := make([]string, maxMetaMMSIs+1)
	for i := range ids {
		ids[i] = fmt.Sprint(230000000 + i)
	}
	for _, bad := range []string{
		"/api/v1/replay/vessels",
		"/api/v1/replay/vessels?mmsi=12,abc",
		"/api/v1/replay/vessels?mmsi=" + strings.Join(ids, ","),
	} {
		if rec := getRaw(t, s, bad, nil); rec.Code != http.StatusBadRequest {
			t.Fatalf("%.60s = %d, want 400", bad, rec.Code)
		}
	}
}
