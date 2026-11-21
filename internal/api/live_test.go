package api

import (
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"ais-scope/internal/core"
	"ais-scope/internal/store"
	"ais-scope/internal/traffic"
)

type flagDetector struct{}

func (flagDetector) Evaluate(fixes []core.Fix) []core.Anomaly {
	if len(fixes) < 2 {
		return nil
	}
	last := fixes[len(fixes)-1]
	code := ""
	switch last.Lat {
	case 61:
		code = "FLAG_A"
	case 62:
		code = "FLAG_B"
	default:
		return nil
	}
	return []core.Anomaly{{
		MMSI: last.MMSI, Code: code, DetectorVersion: "stub-v1",
		StartedAt: fixes[len(fixes)-2].EventTS, EndedAt: last.EventTS,
		Severity: 0.7, Confidence: 0.9, Summary: code + " triggered",
		Evidence: []byte(`{"detector":"stub"}`),
	}}
}

func liveFix(lat float64, at time.Time) core.Fix {
	return core.Fix{
		MMSI: 230000001, EventTS: at, ReceivedAt: at.Add(time.Second),
		Lat: lat, Lon: 24 + lat/1000, PosAccuracy: true, MsgType: 1, Source: "test",
	}
}

func newLiveServer(t *testing.T, detector traffic.Detector) (*Server, *traffic.Buffer, time.Time) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "live.db"), 100<<20, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	buf := traffic.New(st, traffic.DefaultConfig(), traffic.WithDetector(detector))
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	s := New(st, "", WithTraffic(buf))
	s.now = func() time.Time { return now }
	return s, buf, now
}

func TestRAMOnlyPositionsAreVisible(t *testing.T) {
	s, buf, now := newLiveServer(t, flagDetector{})
	fixes := []core.Fix{
		liveFix(60, now.Add(-3*time.Minute)),
		liveFix(60, now.Add(-2*time.Minute)),
		liveFix(60, now.Add(-time.Minute)),
	}
	if _, err := buf.Ingest(ctx(), fixes, nil, now); err != nil {
		t.Fatal(err)
	}

	code, body := get(t, s, "/api/v1/vessels?bbox=24,59.5,26,61&t="+urlQuery(now))
	if code != http.StatusOK || body["count"] != float64(1) {
		t.Fatalf("vessels = %d %+v", code, body)
	}
	item := body["items"].([]any)[0].(map[string]any)
	if item["last_seen"] != now.Add(-time.Minute).UTC().Format(time.RFC3339) {
		t.Fatalf("last_seen = %v, want newest RAM fix", item["last_seen"])
	}

	code, body = get(t, s, "/api/v1/vessels/230000001")
	if code != http.StatusOK {
		t.Fatalf("detail = %d %+v", code, body)
	}
	if body["fix"].(map[string]any)["event_ts"] != now.Add(-time.Minute).UTC().Format(time.RFC3339) {
		t.Fatalf("detail fix = %+v", body["fix"])
	}

	code, body = get(t, s, "/api/v1/vessels/230000001/track")
	if code != http.StatusOK || body["count"] != float64(2) {
		t.Fatalf("track = %d %+v", code, body)
	}

	code, body = get(t, s, "/api/v1/health")
	if code != http.StatusOK {
		t.Fatalf("health = %d %+v", code, body)
	}
	if body["store"].(map[string]any)["positions"] != float64(0) {
		t.Fatalf("RAM-only fixes were persisted: %+v", body["store"])
	}
	if body["ram"].(map[string]any)["positions"] == float64(0) {
		t.Fatalf("health RAM stats missing: %+v", body["ram"])
	}
}

func TestFlagsAreGroupedIntoIncidents(t *testing.T) {
	s, buf, now := newLiveServer(t, flagDetector{})
	fixes := []core.Fix{
		liveFix(60, now.Add(-10*time.Minute)),
		liveFix(61, now.Add(-9*time.Minute)), // incident 1
		liveFix(61, now.Add(-8*time.Minute)), // incident 1, throttled to RAM
		liveFix(60, now.Add(-3*time.Minute)), // clean stored at 5-min resolution: ends incident 1
		liveFix(61, now.Add(-2*time.Minute)), // incident 2
		liveFix(62, now.Add(-time.Minute)),   // incident 3
	}
	if _, err := buf.Ingest(ctx(), fixes, nil, now); err != nil {
		t.Fatal(err)
	}

	code, body := get(t, s, "/api/v1/map/flags")
	if code != http.StatusOK || body["count"] != float64(1) {
		t.Fatalf("flags = %d %+v", code, body)
	}
	item := body["items"].([]any)[0].(map[string]any)
	if len(item["anomalies"].([]any)) != 4 {
		t.Fatalf("all flag points must remain on the map: %+v", item["anomalies"])
	}
	incidents := item["incidents"].([]any)
	if len(incidents) != 3 {
		t.Fatalf("incidents = %d, want 3", len(incidents))
	}
	firsts := 0
	for _, a := range item["anomalies"].([]any) {
		if a.(map[string]any)["first_in_incident"] == true {
			firsts++
		}
	}
	if firsts != 3 {
		t.Fatalf("first_in_incident count = %d, want 3", firsts)
	}

	code, body = get(t, s, "/api/v1/anomalies")
	if code != http.StatusOK || body["count"] != float64(4) {
		t.Fatalf("anomalies = %d %+v", code, body)
	}
	marked := 0
	for _, raw := range body["items"].([]any) {
		if raw.(map[string]any)["first_in_incident"] == true {
			marked++
		}
	}
	if marked != 3 {
		t.Fatalf("anomaly firsts = %d, want 3", marked)
	}
}
