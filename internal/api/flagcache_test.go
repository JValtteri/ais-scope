package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"ais-scope/internal/core"
	"ais-scope/internal/detector"
)

// /map/flags is rebuilt on every data version (every poll on the Pi), so
// unchanged findings may be reused between builds. A rebuild must still show
// every change: a finding updated in place, a renamed related vessel, and an
// earlier finding that takes over first_in_incident.
func TestMapFlagsRebuildSeesChangedFindings(t *testing.T) {
	base, now := testServer(t)
	version := uint64(1)
	s := New(base.store, "", WithVersion(func() uint64 { return version }))
	s.now = base.now
	if _, err := s.store.UpsertVessels(ctx(), []core.Vessel{{
		MMSI: 230000002, Name: "OTHER SHIP", UpdatedAt: now, Source: "test",
	}}); err != nil {
		t.Fatal(err)
	}
	pair := core.Anomaly{
		MMSI: 230000001, RelatedMMSI: 230000002, Code: "SUSPECTED_COLLISION",
		DetectorVersion: detector.CollisionVersion, IncidentID: 77,
		StartedAt: now.Add(-30 * time.Second), EndedAt: now.Add(-30 * time.Second),
		Severity: 0.5, Confidence: 0.6, Summary: "Close approach",
		Evidence: json.RawMessage(`{"cpa_m":80}`),
	}
	if _, err := s.store.UpsertAnomalies(ctx(), []core.Anomaly{pair}); err != nil {
		t.Fatal(err)
	}
	collision := func() map[string]any {
		t.Helper()
		code, body := get(t, s, "/api/v1/map/flags")
		if code != http.StatusOK {
			t.Fatalf("flags = %d %+v", code, body)
		}
		var found map[string]any
		for _, raw := range body["items"].([]any)[0].(map[string]any)["anomalies"].([]any) {
			a := raw.(map[string]any)
			if a["code"] == "SUSPECTED_COLLISION" && a["started_at"] == pair.StartedAt.Format(time.RFC3339Nano) {
				found = a
			}
		}
		if found == nil {
			t.Fatalf("collision missing from %+v", body)
		}
		return found
	}
	if a := collision(); a["severity"] != 0.5 || a["related_name"] != "OTHER SHIP" || a["first_in_incident"] != true {
		t.Fatalf("first build = %+v", a)
	}

	// Same finding updated in place.
	pair.Severity = 0.9
	pair.Evidence = json.RawMessage(`{"cpa_m":40}`)
	if _, err := s.store.UpsertAnomalies(ctx(), []core.Anomaly{pair}); err != nil {
		t.Fatal(err)
	}
	version++
	a := collision()
	if a["severity"] != 0.9 || a["evidence"].(map[string]any)["cpa_m"] != float64(40) {
		t.Fatalf("updated finding = %+v", a)
	}

	// Related vessel renamed.
	if _, err := s.store.UpsertVessels(ctx(), []core.Vessel{{
		MMSI: 230000002, Name: "RENAMED", UpdatedAt: now.Add(time.Second), Source: "test",
	}}); err != nil {
		t.Fatal(err)
	}
	version++
	if a := collision(); a["related_name"] != "RENAMED" {
		t.Fatalf("related name after rename = %v", a["related_name"])
	}

	// An earlier finding of the same incident becomes its first.
	earlier := pair
	earlier.StartedAt, earlier.EndedAt = pair.StartedAt.Add(-time.Minute), pair.StartedAt.Add(-time.Minute)
	if _, err := s.store.UpsertAnomalies(ctx(), []core.Anomaly{earlier}); err != nil {
		t.Fatal(err)
	}
	version++
	if a := collision(); a["first_in_incident"] != false {
		t.Fatalf("first_in_incident after an earlier finding = %v", a["first_in_incident"])
	}
}
