package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ais-scope/internal/core"
	"ais-scope/internal/detector"
	"ais-scope/internal/store"
)

func testServer(t *testing.T) (*Server, time.Time) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "api.db"), 10<<20, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	fixes := []core.Fix{
		{MMSI: 230000001, EventTS: now.Add(-time.Minute), ReceivedAt: now, Lat: 60.1, Lon: 24.9,
			SOG: core.Ptr(12.0), COG: core.Ptr(90.0), PosAccuracy: true, MsgType: 1, Source: "test"},
		{MMSI: 230000002, EventTS: now.Add(-time.Minute), ReceivedAt: now, Lat: 59.0, Lon: 20.0,
			SOG: core.Ptr(8.0), PosAccuracy: true, MsgType: 1, Source: "test"},
		{MMSI: 230000003, EventTS: now.Add(time.Hour), ReceivedAt: now, Lat: 60.2, Lon: 25.0,
			PosAccuracy: true, MsgType: 1, Source: "test"},
	}
	if _, err := st.UpsertFixes(ctx(), fixes); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertVessels(ctx(), []core.Vessel{{
		MMSI: 230000001, Name: "TEST", Flag: "FI", ShipType: core.Ptr(70),
		UpdatedAt: now, Source: "test",
	}}); err != nil {
		t.Fatal(err)
	}
	anomalies := detector.NewTeleport(detector.DefaultTeleportConfig()).Evaluate([]core.Fix{
		{MMSI: 230000001, EventTS: now.Add(-2 * time.Minute), Lat: 60, Lon: 24, PosAccuracy: true},
		{MMSI: 230000001, EventTS: now.Add(-time.Minute), Lat: 60, Lon: 24.5, PosAccuracy: true},
	})
	if _, err := st.UpsertAnomalies(ctx(), anomalies); err != nil {
		t.Fatal(err)
	}
	s := New(st, "")
	s.now = func() time.Time { return now }
	return s, now
}

func ctx() context.Context { return context.Background() }

func get(t *testing.T, s *Server, path string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON for %s: %v (%s)", path, err, rec.Body.String())
	}
	return rec.Code, body
}

func request(t *testing.T, s *Server, method, path, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("invalid JSON for %s %s: %v (%s)", method, path, err, rec.Body.String())
	}
	return rec.Code, out
}

func TestHealth(t *testing.T) {
	s, _ := testServer(t)
	code, body := get(t, s, "/api/v1/health")
	if code != http.StatusOK || body["status"] != "ok" || body["source"] != "digitraffic" {
		t.Fatalf("health = %d %+v", code, body)
	}
	storeData := body["store"].(map[string]any)
	if storeData["positions"] != float64(3) {
		t.Fatalf("positions = %v", storeData["positions"])
	}
	if storeData["max_db_bytes"] != float64(10<<20) {
		t.Fatalf("max_db_bytes = %v", storeData["max_db_bytes"])
	}
	if storeData["flagged_retention_hours"] != float64(8760) {
		t.Fatalf("flagged_retention_hours = %v", storeData["flagged_retention_hours"])
	}
}

func TestDetectorCatalog(t *testing.T) {
	s, _ := testServer(t)
	code, body := get(t, s, "/api/v1/detectors")
	if code != http.StatusOK {
		t.Fatalf("detectors = %d %+v", code, body)
	}
	if body["count"] != float64(9) {
		t.Fatalf("category count = %v", body["count"])
	}
	active, ok := body["active"].([]any)
	if !ok || len(active) != 1 || active[0] != detector.TeleportDetector {
		t.Fatalf("active detectors = %v", body["active"])
	}
	items, ok := body["items"].([]any)
	if !ok || len(items) != 9 {
		t.Fatalf("items = %v", body["items"])
	}
	teleport := items[0].(map[string]any)
	thresholds := teleport["thresholds"].([]any)
	if len(thresholds) == 0 || thresholds[0].(map[string]any)["value"] != "≥ 1000 m" {
		t.Fatalf("teleport thresholds = %v", thresholds)
	}
	if bands, ok := body["severity_bands"].([]any); !ok || len(bands) != 5 {
		t.Fatalf("severity bands = %v", body["severity_bands"])
	}
}

func TestVesselsFiltersAndShape(t *testing.T) {
	s, now := testServer(t)
	path := "/api/v1/vessels?bbox=24,59.5,26,61&t=" + urlQuery(now)
	code, body := get(t, s, path)
	if code != http.StatusOK || body["count"] != float64(1) {
		t.Fatalf("vessels = %d %+v", code, body)
	}
	item := body["items"].([]any)[0].(map[string]any)
	if item["mmsi"] != float64(230000001) || item["name"] != "TEST" || item["flag"] != "FI" {
		t.Fatalf("unexpected vessel item: %+v", item)
	}
	if item["sog_kn"] != float64(12) {
		t.Fatalf("sog = %v", item["sog_kn"])
	}
	if item["flag_emoji"] != "🇫🇮" || item["country_name"] != "Finland" {
		t.Fatalf("flag fields = %v / %v", item["flag_emoji"], item["country_name"])
	}
	if item["ship_type_label"] != "Cargo ship" || item["ship_type_group"] != "cargo" {
		t.Fatalf("ship type fields = %v / %v", item["ship_type_label"], item["ship_type_group"])
	}

	// Future fix must not appear before its timestamp.
	code, body = get(t, s, "/api/v1/vessels?bbox=24,59.5,26,61&t="+urlQuery(now.Add(-30*time.Minute)))
	if code != http.StatusOK || body["count"] != float64(0) {
		t.Fatalf("time filter failed: %d %+v", code, body)
	}
}

func TestVesselDetailAndTrack(t *testing.T) {
	s, _ := testServer(t)
	code, body := get(t, s, "/api/v1/vessels/230000001")
	if code != http.StatusOK {
		t.Fatalf("detail = %d %+v", code, body)
	}
	vessel := body["vessel"].(map[string]any)
	if vessel["name"] != "TEST" || vessel["ship_type_label"] != "Cargo ship" {
		t.Fatalf("detail = %+v", vessel)
	}
	if vessel["flag_emoji"] != "🇫🇮" || vessel["country_name"] != "Finland" {
		t.Fatalf("detail flag = %+v", vessel)
	}
	code, _ = get(t, s, "/api/v1/vessels/999999999")
	if code != http.StatusNotFound {
		t.Fatalf("missing vessel = %d", code)
	}

	code, body = get(t, s, "/api/v1/vessels/230000001/track")
	if code != http.StatusOK || body["count"] != float64(1) {
		t.Fatalf("track = %d %+v", code, body)
	}
	points := body["points"].([]any)[0].([]any)
	if points[0] != float64(24.9) || points[1] != float64(60.1) {
		t.Fatalf("track point = %+v", points)
	}
}

func TestAnomaliesHaveEvidence(t *testing.T) {
	s, _ := testServer(t)
	code, body := get(t, s, "/api/v1/anomalies")
	if code != http.StatusOK || body["count"] != float64(1) {
		t.Fatalf("anomalies = %d %+v", code, body)
	}
	item := body["items"].([]any)[0].(map[string]any)
	if item["detector_version"] != detector.TeleportVersion {
		t.Fatalf("detector version missing: %+v", item)
	}
	evidence := item["evidence"].(map[string]any)
	if evidence["implied_speed_kn"] == nil || evidence["distance_m"] == nil {
		t.Fatalf("evidence = %+v", evidence)
	}
	if item["caveat"] == "" {
		t.Fatal("anomaly must carry a caveat")
	}
}

func TestMapFlagsEndpoint(t *testing.T) {
	s, _ := testServer(t)
	code, body := get(t, s, "/api/v1/map/flags")
	if code != http.StatusOK || body["count"] != float64(1) {
		t.Fatalf("flags = %d %+v", code, body)
	}
	item := body["items"].([]any)[0].(map[string]any)
	if item["mmsi"] != float64(230000001) || item["max_severity"] == nil {
		t.Fatalf("flag item = %+v", item)
	}
	if item["points"] == nil || len(item["points"].([]any)) != 1 {
		t.Fatalf("flag track = %+v", item["points"])
	}
	flag := item["anomalies"].([]any)[0].(map[string]any)
	if flag["code"] == "" || flag["evidence"] == nil {
		t.Fatalf("flag evidence = %+v", flag)
	}
	if body["caveat"] == "" {
		t.Fatal("flags response must carry the review caveat")
	}
}

func TestReviewAndAdminEndpoints(t *testing.T) {
	s, _ := testServer(t)
	_, flags := get(t, s, "/api/v1/map/flags")
	if flags["pending_count"] != float64(1) {
		t.Fatalf("pending_count = %v", flags["pending_count"])
	}
	item := flags["items"].([]any)[0].(map[string]any)
	if item["reviewed"] != false || item["pending_count"] != float64(1) {
		t.Fatalf("new flag should be pending: %+v", item)
	}

	code, body := request(t, s, http.MethodPost, "/api/v1/flags/230000001/review", "")
	if code != http.StatusOK || body["reviewed"] != true || body["updated"] != float64(1) {
		t.Fatalf("review = %d %+v", code, body)
	}
	_, flags = get(t, s, "/api/v1/map/flags")
	item = flags["items"].([]any)[0].(map[string]any)
	if flags["pending_count"] != float64(0) || item["reviewed"] != true {
		t.Fatalf("reviewed flag state = %+v / %+v", flags, item)
	}

	code, settings := get(t, s, "/api/v1/admin/settings")
	if code != http.StatusOK || settings["max_db_mb"] != float64(10) {
		t.Fatalf("settings = %d %+v", code, settings)
	}
	if settings["flagged_retention_hours"] != float64(8760) {
		t.Fatalf("flagged retention = %v", settings["flagged_retention_hours"])
	}
	code, settings = request(t, s, http.MethodPut, "/api/v1/admin/settings",
		`{"max_db_mb":20,"unflagged_retention_hours":48,"flagged_retention_hours":8760}`)
	if code != http.StatusOK || settings["max_db_mb"] != float64(20) {
		t.Fatalf("update settings = %d %+v", code, settings)
	}
	_, health := get(t, s, "/api/v1/health")
	if health["store"].(map[string]any)["max_db_bytes"] != float64(20<<20) {
		t.Fatalf("health did not reflect new cap: %+v", health["store"])
	}

	code, pruned := request(t, s, http.MethodPost, "/api/v1/admin/db/prune", "")
	if code != http.StatusOK || pruned["removed_positions"] == nil {
		t.Fatalf("prune = %d %+v", code, pruned)
	}
	code, cleared := request(t, s, http.MethodPost, "/api/v1/admin/db/clear", "")
	if code != http.StatusOK || cleared["positions"] != float64(3) {
		t.Fatalf("clear = %d %+v", code, cleared)
	}
	_, health = get(t, s, "/api/v1/health")
	if health["store"].(map[string]any)["positions"] != float64(0) {
		t.Fatalf("clear did not remove positions: %+v", health["store"])
	}
}

func TestInvalidRequests(t *testing.T) {
	s, _ := testServer(t)
	for _, path := range []string{
		"/api/v1/vessels?bbox=bad",
		"/api/v1/vessels?t=not-a-time",
		"/api/v1/vessels?limit=0",
		"/api/v1/vessels/not-a-number",
		"/api/v1/anomalies?from=bad",
		"/api/v1/map/flags?to=bad",
		"/api/v1/map/flags?limit=0",
	} {
		code, body := get(t, s, path)
		if code != http.StatusBadRequest || body["error"] == nil {
			t.Errorf("%s: code=%d body=%+v", path, code, body)
		}
	}
	writes := []struct {
		method, path, body string
	}{
		{http.MethodPost, "/api/v1/flags/not-a-number/review", "{}"},
		{http.MethodPut, "/api/v1/admin/settings", `{"max_db_mb":0}`},
		{http.MethodPut, "/api/v1/admin/settings", `{"max_db_mb":10,"unflagged_retention_hours":1,"flagged_retention_hours":0}`},
		{http.MethodPut, "/api/v1/admin/settings", `not json`},
	}
	for _, tc := range writes {
		code, body := request(t, s, tc.method, tc.path, tc.body)
		if code != http.StatusBadRequest || body["error"] == nil {
			t.Errorf("%s %s: code=%d body=%+v", tc.method, tc.path, code, body)
		}
	}
}

func urlQuery(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}
