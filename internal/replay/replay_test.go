package replay

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"ais-scope/internal/core"
	"ais-scope/internal/store"
)

func testFix(lat float64, at time.Time) core.Fix {
	return core.Fix{
		MMSI: 230000001, EventTS: at, ReceivedAt: at.Add(time.Second),
		Lat: lat, Lon: 24, PosAccuracy: true, MsgType: 1, Source: "test",
	}
}

func TestRunRebuildsIncidentsAndFlagCodes(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"), 100<<20, 365*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	start := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	fixes := []core.Fix{
		testFix(60.0, start),
		testFix(61.0, start.Add(time.Minute)), // teleport
		testFix(60.0, start.Add(2*time.Minute)),
	}
	if _, err := st.UpsertFixes(ctx, fixes); err != nil {
		t.Fatal(err)
	}
	old := core.Anomaly{
		MMSI: 230000001, Code: "OLD_RULE", DetectorVersion: "old-v0",
		StartedAt: start, EndedAt: start.Add(2 * time.Minute),
		Severity: 0.1, Confidence: 0.2, Summary: "obsolete",
		Evidence: []byte(`{"detector":"old"}`),
	}
	if _, err := st.UpsertAnomalies(ctx, []core.Anomaly{old}); err != nil {
		t.Fatal(err)
	}

	res, err := Run(ctx, st, Options{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Replaced != 1 || res.Findings == 0 {
		t.Fatalf("result = %+v, want old anomaly replaced by findings", res)
	}

	anomalies, err := st.Anomalies(ctx, time.Time{}, time.Time{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	seenTeleport := false
	for _, a := range anomalies {
		if a.Code == "OLD_RULE" {
			t.Fatal("obsolete anomaly survived re-evaluation")
		}
		if a.Code == "TELEPORT" || a.Code == "POSITION_OUTLIER" {
			seenTeleport = true
			if a.IncidentID == 0 {
				t.Fatalf("%s incident id missing", a.Code)
			}
		}
	}
	if !seenTeleport {
		t.Fatalf("anomalies = %+v, want teleport-class finding", anomalies)
	}

	stored, err := st.Fixes(ctx, 230000001, time.Time{}, time.Time{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	// The interference episode (step 6) is carried by the fix it is
	// decided on: here the last one, at the end of the history.
	if stored[2].FlagCode == "" {
		t.Fatalf("flag code not restored: %+v", stored)
	}
}

func TestRunClearsStaleFlagCodesWithoutFindings(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"), 100<<20, 365*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	start := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	teleport := []core.Fix{
		testFix(60.0, start),
		testFix(61.0, start.Add(time.Minute)),
	}
	stale := testFix(62.0, start)
	stale.MMSI = 230000002
	stale.FlagCode = "OLD_RULE"
	if _, err := st.UpsertFixes(ctx, append(teleport, stale)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertAnomalies(ctx, []core.Anomaly{{
		MMSI: 230000002, Code: "OLD_RULE", DetectorVersion: "old-v0",
		StartedAt: start, EndedAt: start, Severity: 0.1, Confidence: 0.2,
		Summary: "obsolete", Evidence: []byte(`{"detector":"old"}`),
	}}); err != nil {
		t.Fatal(err)
	}

	if _, err := Run(ctx, st, Options{}, nil); err != nil {
		t.Fatal(err)
	}
	anomalies, err := st.Anomalies(ctx, time.Time{}, time.Time{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range anomalies {
		if a.Code == "OLD_RULE" {
			t.Fatal("obsolete anomaly survived re-evaluation")
		}
	}
	stored, err := st.Fixes(ctx, 230000002, time.Time{}, time.Time{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) != 1 || stored[0].FlagCode != "" {
		t.Fatalf("stale flag code survived re-evaluation: %+v", stored)
	}
}

func TestRunDryRunDoesNotWrite(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"), 100<<20, 365*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	start := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	if _, err := st.UpsertFixes(ctx, []core.Fix{testFix(60, start), testFix(61, start.Add(time.Minute))}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertAnomalies(ctx, []core.Anomaly{{
		MMSI: 230000001, Code: "OLD_RULE", DetectorVersion: "old-v0",
		StartedAt: start, EndedAt: start.Add(time.Minute),
		Severity: 0.1, Confidence: 0.2, Summary: "obsolete",
		Evidence: []byte(`{}`),
	}}); err != nil {
		t.Fatal(err)
	}

	res, err := Run(ctx, st, Options{DryRun: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.DryRun || res.Findings == 0 {
		t.Fatalf("result = %+v", res)
	}
	anomalies, err := st.Anomalies(ctx, time.Time{}, time.Time{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(anomalies) != 1 || anomalies[0].Code != "OLD_RULE" {
		t.Fatalf("dry run modified anomalies: %+v", anomalies)
	}
}

func TestRunDryRunReportCountsWithoutWriting(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"), 100<<20, 365*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	start := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	if _, err := st.UpsertFixes(ctx, []core.Fix{
		testFix(60, start), testFix(61, start.Add(time.Minute)), testFix(61, start.Add(2*time.Minute)),
	}); err != nil {
		t.Fatal(err)
	}
	old := core.Anomaly{
		MMSI: 230000001, Code: "GAP_PROJECTION_DEVIATION", DetectorVersion: "old-v0",
		StartedAt: start, EndedAt: start.Add(time.Minute), IncidentID: 7,
		Evidence: []byte(`{"from_lat":60,"from_lon":24,"to_lat":60.01,"to_lon":24,"gap_s":9000,"sog_before_kn":62}`),
	}
	if _, err := st.UpsertAnomalies(ctx, []core.Anomaly{old}); err != nil {
		t.Fatal(err)
	}

	res, err := Run(ctx, st, Options{DryRun: true, Report: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	rep := res.Report
	if rep == nil || !rep.DryRun {
		t.Fatalf("report = %+v", rep)
	}
	if got := rep.Stored.Codes["GAP_PROJECTION_DEVIATION"]; got != (CodeCount{Findings: 1, Vessels: 1, Incidents: 1}) {
		t.Fatalf("stored code count = %+v", got)
	}
	for _, name := range []string{PatternPriority, PatternGapOver2h, PatternGapBadSOG,
		PatternGapMovedUnder5km, PatternGapFailsSanity} {
		if rep.Stored.Patterns[name].Findings != 1 {
			t.Errorf("stored pattern %s = %+v, want 1", name, rep.Stored.Patterns[name])
		}
	}
	if rep.Reevaluated.Findings != res.Findings || len(rep.Reevaluated.Codes) == 0 {
		t.Fatalf("reevaluated counts = %+v, result findings %d", rep.Reevaluated, res.Findings)
	}

	anomalies, err := st.Anomalies(ctx, time.Time{}, time.Time{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(anomalies) != 1 || anomalies[0].DetectorVersion != "old-v0" {
		t.Fatalf("dry run with report modified anomalies: %+v", anomalies)
	}
}

func TestCountFindsSharedJumpSink(t *testing.T) {
	jump := func(mmsi int64, fromLat, fromLon float64) core.Anomaly {
		return core.Anomaly{MMSI: mmsi, Code: "TELEPORT", Evidence: []byte(fmt.Sprintf(
			`{"from_lat":%f,"from_lon":%f,"to_lat":57.68,"to_lon":32.53,"distance_m":350000}`, fromLat, fromLon))}
	}
	findings := []core.Anomaly{
		jump(1, 60.0, 27.0), jump(2, 60.1, 27.2), jump(3, 59.9, 26.8), jump(3, 59.9, 26.9),
	}
	c := Count(findings, nil)
	if len(c.Sinks) != 1 || c.Sinks[0].Vessels != 3 || c.Sinks[0].JumpEnds != 4 {
		t.Fatalf("sinks = %+v", c.Sinks)
	}
	if c.Patterns[PatternJumpTouchesSink].Findings != 4 || c.Patterns[PatternJumpRepeat].Findings != 1 {
		t.Fatalf("patterns = %+v", c.Patterns)
	}
}

// An interference episode carries its first jump's endpoints, so it counts
// as a jump: the sink stays visible after episodes replace per-jump findings,
// and jump_repeat_same_vessel counts vessels with more than one episode.
func TestCountTreatsInterferenceEpisodeAsJump(t *testing.T) {
	episode := func(mmsi int64, fromLat, fromLon float64) core.Anomaly {
		return core.Anomaly{MMSI: mmsi, Code: "INTERFERENCE_EPISODE", Evidence: []byte(fmt.Sprintf(
			`{"from_lat":%f,"from_lon":%f,"to_lat":57.68,"to_lon":32.53,"distance_m":350000,"jumps":12}`, fromLat, fromLon))}
	}
	findings := []core.Anomaly{episode(1, 60.0, 27.0), episode(2, 60.1, 27.2), episode(3, 59.9, 26.8)}
	c := Count(findings, nil)
	if len(c.Sinks) != 1 || c.Sinks[0].Vessels != 3 || c.Sinks[0].JumpEnds != 3 {
		t.Fatalf("sinks = %+v", c.Sinks)
	}
	if c.Patterns[PatternJumpTouchesSink].Findings != 3 || c.Patterns[PatternJumpOver100km].Findings != 3 {
		t.Fatalf("patterns = %+v", c.Patterns)
	}
	if c.Patterns[PatternJumpRepeat].Findings != 0 {
		t.Fatalf("one episode per vessel counted as repeat: %+v", c.Patterns)
	}
}
