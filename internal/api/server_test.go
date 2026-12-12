package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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
	if body["count"] != float64(11) {
		t.Fatalf("category count = %v", body["count"])
	}
	active, ok := body["active"].([]any)
	if !ok || len(active) != 11 || active[0] != detector.TeleportDetector {
		t.Fatalf("active detectors = %v", body["active"])
	}
	items, ok := body["items"].([]any)
	if !ok || len(items) != 11 {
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

func TestPairAnomalyIncludesOtherVesselName(t *testing.T) {
	s, now := testServer(t)
	if _, err := s.store.UpsertVessels(ctx(), []core.Vessel{{
		MMSI: 230000002, Name: "OTHER SHIP", Flag: "SE", UpdatedAt: now, Source: "test",
	}}); err != nil {
		t.Fatal(err)
	}
	pair := core.Anomaly{
		MMSI: 230000001, RelatedMMSI: 230000002, Code: "SUSPECTED_COLLISION",
		DetectorVersion: detector.CollisionVersion,
		StartedAt:       now.Add(-30 * time.Second), EndedAt: now.Add(-30 * time.Second),
		Severity: 0.8, Confidence: 0.6, Summary: "Close approach",
		Evidence: json.RawMessage(`{"cpa_m":80}`),
	}
	if _, err := s.store.UpsertAnomalies(ctx(), []core.Anomaly{pair}); err != nil {
		t.Fatal(err)
	}

	code, body := get(t, s, "/api/v1/anomalies")
	if code != http.StatusOK {
		t.Fatalf("anomalies = %d %+v", code, body)
	}
	var collision map[string]any
	for _, raw := range body["items"].([]any) {
		item := raw.(map[string]any)
		if item["code"] == "SUSPECTED_COLLISION" {
			collision = item
		}
	}
	if collision == nil {
		t.Fatalf("collision missing from %+v", body["items"])
	}
	if collision["related_mmsi"] != float64(230000002) || collision["related_name"] != "OTHER SHIP" {
		t.Fatalf("related vessel = %v / %v", collision["related_mmsi"], collision["related_name"])
	}

	code, body = get(t, s, "/api/v1/map/flags")
	if code != http.StatusOK {
		t.Fatalf("flags = %d %+v", code, body)
	}
	item := body["items"].([]any)[0].(map[string]any)
	for _, list := range []string{"anomalies", "incidents"} {
		for _, raw := range item[list].([]any) {
			a := raw.(map[string]any)
			if a["code"] == "SUSPECTED_COLLISION" && a["related_name"] != "OTHER SHIP" {
				t.Fatalf("%s related name = %v", list, a["related_name"])
			}
		}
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
	if item["points_total"] != float64(1) {
		t.Fatalf("points_total = %v", item["points_total"])
	}
	flag := item["anomalies"].([]any)[0].(map[string]any)
	if flag["code"] == "" || flag["evidence"] == nil {
		t.Fatalf("flag evidence = %+v", flag)
	}
	if body["caveat"] == "" {
		t.Fatal("flags response must carry the review caveat")
	}
}

func TestWriteEndpointsRemoved(t *testing.T) {
	s, _ := testServer(t)
	for _, tc := range []struct {
		method, path string
	}{
		{http.MethodGet, "/api/v1/admin/settings"},
		{http.MethodPut, "/api/v1/admin/settings"},
		{http.MethodPost, "/api/v1/admin/db/prune"},
		{http.MethodPost, "/api/v1/admin/db/clear"},
		{http.MethodPost, "/api/v1/flags/230000001/review"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s %s: code=%d body=%s; write endpoints must stay unavailable",
				tc.method, tc.path, rec.Code, rec.Body.String())
		}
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
}

func urlQuery(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

// /health shows how much of the stored history flagged tracks take and how
// far back unflagged traffic reaches, so cap pressure is visible.
func TestHealthReportsFlaggedShare(t *testing.T) {
	s, now := testServer(t)
	if _, err := s.store.Prune(ctx(), now); err != nil {
		t.Fatal(err)
	}
	_, body := get(t, s, "/api/v1/health")
	storeData := body["store"].(map[string]any)
	// One of the three positions belongs to the flagged vessel.
	if storeData["flagged_positions"] != float64(1) {
		t.Fatalf("flagged_positions = %v", storeData["flagged_positions"])
	}
	share, _ := storeData["flagged_position_share"].(float64)
	if share < 0.33 || share > 0.34 {
		t.Fatalf("flagged_position_share = %v", storeData["flagged_position_share"])
	}
	dbBytes, _ := storeData["db_bytes"].(float64)
	est, _ := storeData["flagged_db_bytes_est"].(float64)
	if est <= 0 || est > dbBytes/2 {
		t.Fatalf("flagged_db_bytes_est = %v of %v", est, dbBytes)
	}
	// The oldest unflagged fix is one minute old.
	horizon, _ := storeData["unflagged_horizon_hours"].(float64)
	if horizon < 0.016 || horizon > 0.017 {
		t.Fatalf("unflagged_horizon_hours = %v", storeData["unflagged_horizon_hours"])
	}
}

// A regional interference zone has no vessel: /map/flags reports it in the
// top-level "regional" array with its centre, radius, vessel count and span,
// and the per-vessel "items" stay as they were.
func TestMapFlagsRegionalZones(t *testing.T) {
	s, now := testServer(t)
	started := now.Add(-3 * time.Hour)
	ended := now.Add(-30 * time.Minute)
	zone := core.Anomaly{
		MMSI: 0, Code: "INTERFERENCE_ZONE", DetectorVersion: "interference-v0.1",
		StartedAt: started, EndedAt: ended, Severity: 0.6, Confidence: 0.85,
		Summary: "Interference zone: 36 vessels jumped to within 2.0 km of 57.68 N 32.53 E in 24 h",
		Evidence: json.RawMessage(`{"detector":"interference","zone_id":1,"lat":57.68,"lon":32.53,` +
			`"radius_m":1500,"vessel_count":36,"jump_ends":54,"inland":true,"regional":true,` +
			`"sample_mmsis":[230000001,230000002]}`),
	}
	if _, err := s.store.UpsertAnomalies(ctx(), []core.Anomaly{zone}); err != nil {
		t.Fatal(err)
	}
	code, body := get(t, s, "/api/v1/map/flags")
	if code != http.StatusOK {
		t.Fatalf("flags = %d %+v", code, body)
	}
	items := body["items"].([]any)
	if len(items) != 1 || body["count"] != float64(1) {
		t.Fatalf("items = %+v, want only the vessel flag", items)
	}
	if items[0].(map[string]any)["mmsi"] != float64(230000001) {
		t.Fatalf("item = %+v", items[0])
	}
	regional, ok := body["regional"].([]any)
	if !ok || len(regional) != 1 {
		t.Fatalf("regional = %+v", body["regional"])
	}
	z := regional[0].(map[string]any)
	want := map[string]any{
		"code": "INTERFERENCE_ZONE", "lat": 57.68, "lon": 32.53, "radius_m": float64(1500),
		"vessel_count": float64(36), "inland": true,
		"started_at": started.Format(time.RFC3339Nano), "ended_at": ended.Format(time.RFC3339Nano),
		"summary": zone.Summary,
	}
	for k, v := range want {
		if z[k] != v {
			t.Errorf("regional[0].%s = %v, want %v", k, z[k], v)
		}
	}
}

// No zones still yields an empty array, so the UI never checks for null.
func TestMapFlagsRegionalEmpty(t *testing.T) {
	s, _ := testServer(t)
	_, body := get(t, s, "/api/v1/map/flags")
	regional, ok := body["regional"].([]any)
	if !ok || len(regional) != 0 {
		t.Fatalf("regional = %#v, want []", body["regional"])
	}
}

func TestAnomalyJSONCarriesSignificance(t *testing.T) {
	m := anomalyJSON(core.Anomaly{Code: "SUSPECTED_COLLISION", Confidence: 0.9}, true, "")
	s, ok := m["significance"].(float64)
	if !ok || s <= 0 || s > 1 {
		t.Fatalf("significance = %v", m["significance"])
	}
}
