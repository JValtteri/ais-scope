package replay

import (
	"context"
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
	if stored[1].FlagCode == "" {
		t.Fatalf("flag code not restored: %+v", stored[1].FlagCode)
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
