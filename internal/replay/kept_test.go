package replay

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"ais-scope/internal/core"
	"ais-scope/internal/detector"
	"ais-scope/internal/store"
)

// The kept set is a decision about which detectors cannot run on stored
// positions (finding A3). Changing it must be deliberate, so it is spelled
// out here rather than derived.
func TestKeptCodesAreTheDenseFixDetectors(t *testing.T) {
	want := []string{
		"ANCHOR_DROP", "ENCOUNTER", "HEADING_OFFSET_PERSISTENT", "MMSI_SIMULTANEOUS_POSITIONS",
		"MOTION_DIRECTION_MISMATCH", "MOTION_SPEED_MISMATCH", "SIDESLIP",
		"SPEED_DROP", "SPEED_INCONSISTENT_WITH_TRACK", "SPEED_SPIKE",
		"SUSPECTED_COLLISION",
	}
	got := append([]string(nil), KeptCodes...)
	sort.Strings(got)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("KeptCodes = %v, want %v", got, want)
	}
	catalog := map[string]bool{}
	for _, c := range detector.Catalog() {
		for _, code := range c.Codes {
			catalog[code] = true
		}
	}
	for _, code := range KeptCodes {
		if !catalog[code] {
			t.Errorf("kept code %s is not in the detector catalog", code)
		}
	}
	// Codes rebuilt from stored positions alone. CORRELATED_POSITION_JUMPS
	// has no detector any more (INTERFERENCE_ZONE replaced it); it must not
	// be kept, so a re-evaluation drops the legacy rows.
	for _, code := range []string{"TELEPORT", "POSITION_OUTLIER", "GAP_PROJECTION_DEVIATION",
		"GAP_COURSE_CHANGE", "GAP_IMPOSSIBLE_SPEED", "GAP_AT_BERTH", "CORRELATED_POSITION_JUMPS"} {
		if IsKeptCode(code) {
			t.Errorf("%s is kept, but its detector runs on stored positions", code)
		}
	}
}

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"), 100<<20, 365*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func anomaliesByCode(t *testing.T, st *store.Store) map[string][]core.Anomaly {
	t.Helper()
	all, err := st.Anomalies(context.Background(), time.Time{}, time.Time{}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]core.Anomaly{}
	for _, a := range all {
		out[a.Code] = append(out[a.Code], a)
	}
	return out
}

// A3: re-evaluation keeps live findings it cannot reproduce from sparse
// stored positions, replaces everything else, and replaces its own earlier
// output for kept codes.
func TestRunKeepsLiveFindingsItCannotReproduce(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	start := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	// Ten stored fixes 10 min apart, a steady track: the rules find nothing.
	fixes := []core.Fix{}
	for i := 0; i < 10; i++ {
		f := testFix(60+float64(i)*0.01, start.Add(time.Duration(i)*10*time.Minute))
		f.SOG, f.COG = core.Ptr(3.6), core.Ptr(0.0)
		fixes = append(fixes, f)
	}
	if _, err := st.UpsertFixes(ctx, fixes); err != nil {
		t.Fatal(err)
	}
	sideslip := core.Anomaly{
		MMSI: 230000001, Code: "SIDESLIP", DetectorVersion: "sideslip-live",
		StartedAt: start.Add(20 * time.Minute), EndedAt: start.Add(30 * time.Minute),
		Severity: 0.6, Confidence: 0.7, Summary: "live sideslip",
		Evidence: []byte(`{"crab_deg":35}`), IncidentID: 41,
	}
	// A pair finding whose carrying fix was never stored.
	collision := core.Anomaly{
		MMSI: 230000001, RelatedMMSI: 230000002, Code: "SUSPECTED_COLLISION",
		DetectorVersion: "collision-live", StartedAt: start.Add(42 * time.Minute),
		EndedAt: start.Add(43 * time.Minute), Severity: 0.8, Confidence: 0.6,
		Summary: "live collision", Evidence: []byte(`{"cpa_m":12}`), IncidentID: 42,
	}
	ownSpike := core.Anomaly{
		MMSI: 230000001, Code: "SPEED_SPIKE", DetectorVersion: "speed-old",
		StartedAt: start.Add(50 * time.Minute), EndedAt: start.Add(50 * time.Minute),
		Summary: "from an earlier re-evaluation", Evidence: []byte(`{"reevaluated":true}`),
	}
	oldGap := core.Anomaly{
		MMSI: 230000001, Code: "GAP_PROJECTION_DEVIATION", DetectorVersion: "gap-old",
		StartedAt: start, EndedAt: start.Add(10 * time.Minute), Evidence: []byte(`{}`),
	}
	if _, err := st.UpsertAnomalies(ctx, []core.Anomaly{sideslip, collision, ownSpike, oldGap}); err != nil {
		t.Fatal(err)
	}

	res, err := Run(ctx, st, Options{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Kept != 2 || res.Findings != 2 {
		t.Fatalf("result = %+v, want 2 kept findings and nothing else", res)
	}
	got := anomaliesByCode(t, st)
	if len(got["GAP_PROJECTION_DEVIATION"]) != 0 || len(got["SPEED_SPIKE"]) != 0 {
		t.Fatalf("reproducible or re-evaluated findings survived: %+v", got)
	}
	for _, want := range []core.Anomaly{sideslip, collision} {
		list := got[want.Code]
		if len(list) != 1 {
			t.Fatalf("%s rows = %d, want 1", want.Code, len(list))
		}
		a := list[0]
		if a.MMSI != want.MMSI || a.RelatedMMSI != want.RelatedMMSI ||
			a.DetectorVersion != want.DetectorVersion || !a.StartedAt.Equal(want.StartedAt) ||
			!a.EndedAt.Equal(want.EndedAt) || a.Severity != want.Severity ||
			a.Summary != want.Summary || string(a.Evidence) != string(want.Evidence) {
			t.Fatalf("%s changed: %+v, want %+v", want.Code, a, want)
		}
		if a.IncidentID == 0 {
			t.Fatalf("%s has no incident id", want.Code)
		}
	}
	if got["SIDESLIP"][0].IncidentID == got["SUSPECTED_COLLISION"][0].IncidentID {
		t.Fatal("separate kept findings share an incident")
	}
	stored, err := st.Fixes(ctx, 230000001, time.Time{}, time.Time{}, 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range stored {
		want := ""
		if f.EventTS.Equal(sideslip.EndedAt) {
			want = "SIDESLIP"
		}
		if f.FlagCode != want {
			t.Fatalf("flag code at %v = %q, want %q", f.EventTS.Sub(start), f.FlagCode, want)
		}
	}

	// A second run is a no-op for the kept rows.
	if res, err = Run(ctx, st, Options{}, nil); err != nil || res.Kept != 2 || res.Findings != 2 {
		t.Fatalf("second run = %+v, %v", res, err)
	}
}

// A kept-code finding that re-evaluation itself produces is marked, so a
// later run with changed rules can replace it, and a reproduction of a kept
// live finding does not duplicate it.
func TestRunMarksAndDeduplicatesKeptCodeFindings(t *testing.T) {
	start := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	tracks := collisionHistory(start, time.Hour)
	ctx := context.Background()
	st := openTestStore(t)
	for _, fixes := range tracks {
		if _, err := st.UpsertFixes(ctx, fixes); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Run(ctx, st, Options{}, nil); err != nil {
		t.Fatal(err)
	}
	list := anomaliesByCode(t, st)["SUSPECTED_COLLISION"]
	if len(list) != 1 {
		t.Fatalf("collisions = %d, want 1", len(list))
	}
	var evidence map[string]any
	if err := json.Unmarshal(list[0].Evidence, &evidence); err != nil || evidence[ReevaluatedKey] != true {
		t.Fatalf("re-evaluated collision evidence = %s, want %s mark", list[0].Evidence, ReevaluatedKey)
	}
	if res, err := Run(ctx, st, Options{}, nil); err != nil || res.Kept != 0 {
		t.Fatalf("re-evaluated rows counted as kept: %+v, %v", res, err)
	}
	if n := len(anomaliesByCode(t, st)["SUSPECTED_COLLISION"]); n != 1 {
		t.Fatalf("collisions after second run = %d, want 1", n)
	}

	// The same finding stored by live detection (no mark) is kept, and the
	// re-evaluated reproduction is dropped in its favour.
	live := list[0]
	live.Evidence = []byte(`{"cpa_m":3}`)
	live.DetectorVersion = "collision-live"
	if _, err := st.ReplaceIncidents(ctx, []core.Anomaly{live}, nil); err != nil {
		t.Fatal(err)
	}
	res, err := Run(ctx, st, Options{Report: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	list = anomaliesByCode(t, st)["SUSPECTED_COLLISION"]
	if len(list) != 1 || list[0].DetectorVersion != "collision-live" || res.Kept != 1 {
		t.Fatalf("collisions = %+v (kept %d), want only the live row", list, res.Kept)
	}
	rep := res.Report
	if rep.Kept != 1 || rep.Written.Codes["SUSPECTED_COLLISION"].Findings != 1 ||
		rep.Reevaluated.Codes["SUSPECTED_COLLISION"].Findings != 1 || len(rep.KeptCodes) != len(KeptCodes) {
		t.Fatalf("report = kept %d, written %+v, reevaluated %+v", rep.Kept,
			rep.Written.Codes, rep.Reevaluated.Codes)
	}
}
