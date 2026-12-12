package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"ais-scope/internal/core"
)

// capPressureStore holds a flagged vessel with 2000 h of hourly history and
// an unflagged vessel with 33 h of minute-by-minute history, together over
// the byte cap. The flagged vessel carries an old low-severity finding and a
// recent high-severity one.
func capPressureStore(t *testing.T) (st *Store, now time.Time) {
	t.Helper()
	const capBytes = 512 << 10
	st = newTestStore(t, capBytes, 1000*time.Hour)
	ctx := context.Background()
	now = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC).Add(2000 * time.Hour)
	var fixes []core.Fix
	for i := 0; i < 2000; i++ {
		f := sampleFix(flaggedVessel, time.Duration(i)*time.Hour, 60, 24)
		f.Source = fmt.Sprintf("test-source-with-a-long-name-%04d", i)
		fixes = append(fixes, f)
		g := sampleFix(unflaggedVessel, 2000*time.Hour-time.Duration(2000-i)*time.Minute, 60, 25)
		g.Source = fmt.Sprintf("test-source-with-a-long-name-%04d", i)
		fixes = append(fixes, g)
	}
	if _, err := st.UpsertFixes(ctx, fixes); err != nil {
		t.Fatal(err)
	}
	oldLow := testAnomaly(flaggedVessel, now.Add(-1900*time.Hour), "MOTION_SPEED")
	oldLow.Severity = 0.2
	recentHigh := testAnomaly(flaggedVessel, now.Add(-10*time.Hour), "SUSPECTED_COLLISION")
	recentHigh.Severity = 0.9
	if _, err := st.UpsertAnomalies(ctx, []core.Anomaly{oldLow, recentHigh}); err != nil {
		t.Fatal(err)
	}
	if size, _ := st.fileSize(); size <= capBytes {
		t.Fatalf("test did not exceed cap: %d <= %d", size, capBytes)
	}
	return st, now
}

const (
	flaggedVessel   = 230000001
	unflaggedVessel = 230000002
)

func oldestFix(t *testing.T, st *Store, mmsi int64) (time.Time, int) {
	t.Helper()
	fixes, err := st.Fixes(context.Background(), mmsi, time.Time{}, time.Time{}, 10000)
	if err != nil {
		t.Fatal(err)
	}
	if len(fixes) == 0 {
		return time.Time{}, 0
	}
	return fixes[0].EventTS, len(fixes)
}

// Under cap pressure the flagged history ages out too, so unflagged traffic
// keeps a usable horizon instead of collapsing to nothing.
func TestSizeCapAgesOutFlaggedHistory(t *testing.T) {
	st, now := capPressureStore(t)
	ctx := context.Background()
	if _, err := st.Prune(ctx, now); err != nil {
		t.Fatal(err)
	}
	uOldest, uRows := oldestFix(t, st, unflaggedVessel)
	if uRows < 1500 {
		t.Fatalf("unflagged history collapsed to %d of 2000 rows", uRows)
	}
	fOldest, fRows := oldestFix(t, st, flaggedVessel)
	if fRows == 0 {
		t.Fatal("flagged history removed entirely")
	}
	uAge, fAge := now.Sub(uOldest), now.Sub(fOldest)
	if fAge > flaggedCapRatio*uAge+time.Hour {
		t.Fatalf("flagged history %s old, unflagged only %s", fAge, uAge)
	}
	requireCountsMatchTables(t, st, "flagged cap")

	// The old low-severity finding goes; the recent high-severity one stays.
	found, err := st.Anomalies(ctx, time.Time{}, time.Time{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || found[0].Code != "SUSPECTED_COLLISION" {
		t.Fatalf("findings after cap = %+v", found)
	}

	// PruneCutoffs reports the flagged deletion so RAM mirrors follow it.
	_, flaggedCut := st.PruneCutoffs(now)
	if fOldest.Before(flaggedCut) || !flaggedCut.After(now.Add(-DefaultFlaggedRetention)) {
		t.Fatalf("flagged cutoff %s, oldest flagged fix %s", flaggedCut, fOldest)
	}
}

// Stats reports, as of the last prune, how many positions belong to flagged
// tracks and how far back unflagged history reaches.
func TestStatsReportsFlaggedShareAndUnflaggedHorizon(t *testing.T) {
	st := newTestStore(t, 10<<20, 100*time.Hour)
	ctx := context.Background()
	now := time.Date(2026, 3, 1, 13, 0, 0, 0, time.UTC)
	fixes := []core.Fix{
		sampleFix(flaggedVessel, -30*time.Minute, 60, 24),
		sampleFix(flaggedVessel, -20*time.Minute, 60, 24),
		sampleFix(flaggedVessel, -10*time.Minute, 60, 24),
		sampleFix(unflaggedVessel, -60*time.Minute, 60, 25), // 2 h before now
	}
	if _, err := st.UpsertFixes(ctx, fixes); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertAnomalies(ctx, []core.Anomaly{testAnomaly(flaggedVessel, now.Add(-time.Hour), "TELEPORT")}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Prune(ctx, now); err != nil {
		t.Fatal(err)
	}
	stats, err := st.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.FlaggedPositions != 3 {
		t.Fatalf("flagged positions = %d, want 3", stats.FlaggedPositions)
	}
	if stats.UnflaggedHorizonH != 2 {
		t.Fatalf("unflagged horizon = %v h, want 2", stats.UnflaggedHorizonH)
	}
}

// The size cap deletes the oldest findings first, whatever their severity,
// and clears the position flags that only those findings backed.
func TestCapStepDeletesOldestFindingFirstAndClearsItsFlags(t *testing.T) {
	st, now := capPressureStore(t)
	ctx := context.Background()
	oldHigh := testAnomaly(flaggedVessel, now.Add(-1950*time.Hour), "TELEPORT")
	oldHigh.Severity = 0.9
	if _, err := st.UpsertAnomalies(ctx, []core.Anomaly{oldHigh}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`UPDATE position SET flag_code='TELEPORT' WHERE mmsi=? AND event_ts < ?`,
	} {
		if _, err := st.db.ExecContext(ctx, q, flaggedVessel, now.Add(-1949*time.Hour).UnixMilli()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.db.ExecContext(ctx,
		`UPDATE position SET flag_code='MOTION_SPEED' WHERE mmsi=? AND event_ts >= ?`,
		flaggedVessel, now.Add(-1949*time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.capStep(ctx, now); err != nil {
		t.Fatal(err)
	}
	found, err := st.Anomalies(ctx, time.Time{}, time.Time{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	codes := map[string]bool{}
	for _, a := range found {
		codes[a.Code] = true
	}
	if codes["TELEPORT"] || !codes["MOTION_SPEED"] {
		t.Fatalf("findings after one step = %v, want the oldest (TELEPORT) gone, MOTION_SPEED kept", codes)
	}
	var stale int
	if err := st.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM position WHERE flag_code LIKE '%TELEPORT%'`).Scan(&stale); err != nil {
		t.Fatal(err)
	}
	if stale != 0 {
		t.Fatalf("%d positions still flagged TELEPORT after its finding was deleted", stale)
	}
	var kept int
	if err := st.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM position WHERE flag_code='MOTION_SPEED'`).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if kept == 0 {
		t.Fatal("flags of surviving findings were cleared too")
	}
}
