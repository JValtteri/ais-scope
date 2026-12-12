package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"ais-scope/internal/core"
	_ "modernc.org/sqlite"
)

func newTestStore(t *testing.T, maxBytes int64, retention time.Duration) *Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	st, err := Open(path, maxBytes, retention)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func sampleFix(mmsi int64, offset time.Duration, lat, lon float64) core.Fix {
	ts := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC).Add(offset)
	return core.Fix{
		MMSI: mmsi, EventTS: ts, ReceivedAt: ts.Add(time.Second),
		Lat: lat, Lon: lon, SOG: core.Ptr(12.0), COG: core.Ptr(90.0),
		PosAccuracy: true, MsgType: 1, Source: "test",
	}
}

func TestUpsertAndQueries(t *testing.T) {
	st := newTestStore(t, 10<<20, 24*time.Hour)
	ctx := context.Background()
	fixes := []core.Fix{
		sampleFix(230000001, 0, 60.0, 24.0),
		sampleFix(230000001, time.Minute, 60.01, 24.01),
		sampleFix(230000002, 0, 59.5, 24.5),
	}
	n, err := st.UpsertFixes(ctx, fixes)
	if err != nil || n != 3 {
		t.Fatalf("upsert = %d, %v", n, err)
	}
	// Re-ingesting the same key must not create duplicate rows.
	if _, err := st.UpsertFixes(ctx, fixes); err != nil {
		t.Fatal(err)
	}
	stats, err := st.Stats(ctx)
	if err != nil || stats.Positions != 3 {
		t.Fatalf("stats = %+v, err = %v", stats, err)
	}

	vessels := []core.Vessel{{
		MMSI: 230000001, Name: "TEST", Flag: "FI", ShipType: core.Ptr(70),
		LengthM: core.Ptr(180.0), UpdatedAt: fixes[0].EventTS, Source: "test",
	}}
	if _, err := st.UpsertVessels(ctx, vessels); err != nil {
		t.Fatal(err)
	}

	bbox := core.BBox{MinLon: 24, MinLat: 60, MaxLon: 25, MaxLat: 61}
	latest, err := st.Latest(ctx, bbox, fixes[1].EventTS, 10)
	if err != nil || len(latest) != 1 {
		t.Fatalf("latest = %+v, err = %v", latest, err)
	}
	if latest[0].Vessel.Name != "TEST" || latest[0].Fix.Lon != 24.01 {
		t.Fatalf("join/latest failed: %+v", latest[0])
	}

	track, err := st.Fixes(ctx, 230000001, time.Time{}, time.Time{}, 10)
	if err != nil || len(track) != 2 || !track[0].EventTS.Before(track[1].EventTS) {
		t.Fatalf("track = %+v, err = %v", track, err)
	}

	v, fix, err := st.Vessel(ctx, 230000001)
	if err != nil || v == nil || fix == nil || v.Name != "TEST" {
		t.Fatalf("vessel = %+v, fix = %+v, err = %v", v, fix, err)
	}
	if _, _, err := st.Vessel(ctx, 999999999); err != nil {
		t.Fatalf("missing vessel should not error: %v", err)
	}

	all, err := st.AllFixes(ctx, time.Time{}, time.Time{}, 100)
	if err != nil || len(all) != 2 || len(all[230000001]) != 2 {
		t.Fatalf("all fixes = %+v, err = %v", all, err)
	}
}

func TestLatestPositionIgnoresOlderReingestedFix(t *testing.T) {
	st := newTestStore(t, 10<<20, 24*time.Hour)
	ctx := context.Background()
	older := sampleFix(230000001, 0, 60, 24)
	newer := sampleFix(230000001, time.Minute, 60.1, 24.1)
	if _, err := st.UpsertFixes(ctx, []core.Fix{older, newer}); err != nil {
		t.Fatal(err)
	}
	// A delayed duplicate of an older fix must not move the live position.
	if _, err := st.UpsertFixes(ctx, []core.Fix{older}); err != nil {
		t.Fatal(err)
	}
	bbox := core.BBox{MinLon: 24, MinLat: 60, MaxLon: 25, MaxLat: 61}
	latest, err := st.Latest(ctx, bbox, newer.EventTS.Add(time.Hour), 10)
	if err != nil || len(latest) != 1 {
		t.Fatalf("latest = %+v, err = %v", latest, err)
	}
	if !latest[0].Fix.EventTS.Equal(newer.EventTS) || latest[0].Fix.Lon != 24.1 {
		t.Fatalf("latest regressed to older fix: %+v", latest[0].Fix)
	}
}

func TestLatestUsesHistoricalPositionBeforeNewest(t *testing.T) {
	st := newTestStore(t, 10<<20, 24*time.Hour)
	ctx := context.Background()
	older := sampleFix(230000001, 0, 60, 24)
	newer := sampleFix(230000001, time.Minute, 60.1, 24.1)
	if _, err := st.UpsertFixes(ctx, []core.Fix{older, newer}); err != nil {
		t.Fatal(err)
	}
	bbox := core.BBox{MinLon: 24, MinLat: 60, MaxLon: 25, MaxLat: 61}
	latest, err := st.Latest(ctx, bbox, older.EventTS.Add(30*time.Second), 10)
	if err != nil || len(latest) != 1 {
		t.Fatalf("historical latest = %+v, err = %v", latest, err)
	}
	if !latest[0].Fix.EventTS.Equal(older.EventTS) || latest[0].Fix.Lon != 24 {
		t.Fatalf("historical lookup returned wrong fix: %+v", latest[0].Fix)
	}
}

func TestHistoricalLatestOutOfOrderAndBoundaries(t *testing.T) {
	st := newTestStore(t, 10<<20, 24*time.Hour)
	ctx := context.Background()
	first := sampleFix(230000001, 0, 60, 24)
	second := sampleFix(230000001, time.Minute, 60.1, 24.1)
	newest := sampleFix(230000001, 5*time.Minute, 60.2, 24.2)
	if _, err := st.UpsertFixes(ctx, []core.Fix{first, second, newest}); err != nil {
		t.Fatal(err)
	}
	bbox := core.BBox{MinLon: 24, MinLat: 60, MaxLon: 25, MaxLat: 61}

	// Build a later bucket first; an earlier bucket must not inherit its fixes.
	later := first.EventTS.Add(3 * time.Minute)
	rows, err := st.Latest(ctx, bbox, later, 10)
	if err != nil || len(rows) != 1 || rows[0].Fix.Lon != 24.1 {
		t.Fatalf("later bucket = %+v, err = %v", rows, err)
	}
	earlier := first.EventTS
	rows, err = st.Latest(ctx, bbox, earlier, 10)
	if err != nil || len(rows) != 1 || rows[0].Fix.Lon != 24 {
		t.Fatalf("earlier bucket = %+v, err = %v", rows, err)
	}
	// A fix exactly at the requested boundary is included.
	rows, err = st.Latest(ctx, bbox, second.EventTS, 10)
	if err != nil || len(rows) != 1 || rows[0].Fix.Lon != 24.1 {
		t.Fatalf("boundary bucket = %+v, err = %v", rows, err)
	}
}

func TestConcurrentHistoricalReadsAndWrites(t *testing.T) {
	st := newTestStore(t, 10<<20, 24*time.Hour)
	ctx := context.Background()
	first := sampleFix(230000001, 0, 60, 24)
	newest := sampleFix(230000001, time.Hour, 60.1, 24.1)
	if _, err := st.UpsertFixes(ctx, []core.Fix{first, newest}); err != nil {
		t.Fatal(err)
	}
	at := first.EventTS.Add(30 * time.Second)
	bbox := core.BBox{MinLon: 24, MinLat: 60, MaxLon: 25, MaxLat: 61}
	if _, err := st.Latest(ctx, bbox, at, 10); err != nil {
		t.Fatal(err)
	}

	const workers = 20
	errs := make(chan error, workers*2)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			rows, err := st.Latest(ctx, bbox, at, 10)
			if err != nil {
				errs <- fmt.Errorf("historical read: %w", err)
				return
			}
			// The seeded fix must survive every unrelated write.
			for _, row := range rows {
				if row.Fix.MMSI != first.MMSI {
					continue
				}
				if row.Fix.Lon != first.Lon || row.Fix.Lat != first.Lat {
					errs <- fmt.Errorf("historical read returned %+v, want %+v", row.Fix, first)
				}
				return
			}
			errs <- fmt.Errorf("historical read lost the seeded fix: %d rows", len(rows))
		}()
		go func(i int) {
			defer wg.Done()
			fix := sampleFix(230000003+int64(i), 0, 60, 24)
			if _, err := st.UpsertFixes(ctx, []core.Fix{fix}); err != nil {
				errs <- fmt.Errorf("write: %w", err)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestBackfillLatestPositions(t *testing.T) {
	st := newTestStore(t, 10<<20, 24*time.Hour)
	ctx := context.Background()
	fix := sampleFix(230000001, 0, 60, 24)
	if _, err := st.UpsertFixes(ctx, []core.Fix{fix}); err != nil {
		t.Fatal(err)
	}
	// Simulate a stale row from a partially upgraded database.
	if _, err := st.db.Exec("DELETE FROM latest_position"); err != nil {
		t.Fatal(err)
	}
	stale := sampleFix(230000001, -time.Hour, 60.5, 24.5)
	if _, err := st.db.Exec(`
INSERT INTO latest_position
 (mmsi, event_ts, received_at, lat, lon, sog, cog, heading, rot, nav_status,
  pos_accuracy, raim, msg_type, source, flag_code)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, fixArgs(stale)...); err != nil {
		t.Fatal(err)
	}
	if err := st.backfillLatest(); err != nil {
		t.Fatal(err)
	}
	bbox := core.BBox{MinLon: 24, MinLat: 60, MaxLon: 25, MaxLat: 61}
	latest, err := st.Latest(ctx, bbox, fix.EventTS.Add(time.Hour), 10)
	if err != nil || len(latest) != 1 || !latest[0].Fix.EventTS.Equal(fix.EventTS) {
		t.Fatalf("backfilled latest = %+v, err = %v", latest, err)
	}
}

func TestStatsUsesIndependentReadConnection(t *testing.T) {
	st := newTestStore(t, 10<<20, 24*time.Hour)
	ctx := context.Background()
	if _, err := st.UpsertFixes(ctx, []core.Fix{sampleFix(230000001, 0, 60, 24)}); err != nil {
		t.Fatal(err)
	}
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM position").Scan(&n); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := st.Stats(ctx)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		_ = tx.Rollback()
		t.Fatal("Stats blocked behind the main connection")
	}
}

func TestPruneRemovesStaleLatestPosition(t *testing.T) {
	st := newTestStore(t, 10<<20, time.Hour)
	ctx := context.Background()
	fix := sampleFix(230000001, 0, 60, 24)
	if _, err := st.UpsertFixes(ctx, []core.Fix{fix}); err != nil {
		t.Fatal(err)
	}
	bbox := core.BBox{MinLon: 24, MinLat: 60, MaxLon: 25, MaxLat: 61}
	latest, err := st.Latest(ctx, bbox, fix.EventTS.Add(time.Hour), 10)
	if err != nil || len(latest) != 1 {
		t.Fatalf("before prune: latest = %+v, err = %v", latest, err)
	}
	if _, err := st.Prune(ctx, fix.EventTS.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	latest, err = st.Latest(ctx, bbox, fix.EventTS.Add(time.Hour), 10)
	if err != nil || len(latest) != 0 {
		t.Fatalf("after prune: latest = %+v, err = %v", latest, err)
	}
}

func TestVesselsByMMSIBatchesLargeIDSet(t *testing.T) {
	st := newTestStore(t, 10<<20, 24*time.Hour)
	ctx := context.Background()
	const count = maxVesselIDs*2 + 7
	vessels := make([]core.Vessel, 0, count)
	ids := make([]any, 0, count)
	for i := 0; i < count; i++ {
		mmsi := int64(230000000 + i)
		vessels = append(vessels, core.Vessel{
			MMSI: mmsi, Name: fmt.Sprintf("V%d", i), UpdatedAt: time.Now(), Source: "test",
		})
		ids = append(ids, mmsi)
	}
	if _, err := st.UpsertVessels(ctx, vessels); err != nil {
		t.Fatal(err)
	}
	got, err := st.VesselsByMMSI(ctx, ids)
	if err != nil {
		t.Fatalf("batched lookup failed: %v", err)
	}
	if len(got) != count {
		t.Fatalf("looked up %d vessels, want %d", len(got), count)
	}
	if got[ids[0].(int64)].Name != "V0" || got[ids[count-1].(int64)].Name != fmt.Sprintf("V%d", count-1) {
		t.Fatal("batched lookup lost first or last vessel")
	}
}

func TestAnomaliesUpsertIsIdempotent(t *testing.T) {
	st := newTestStore(t, 10<<20, 24*time.Hour)
	ctx := context.Background()
	a := core.Anomaly{
		MMSI: 230000001, Code: "TELEPORT", DetectorVersion: "teleport-v0.1",
		StartedAt: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC),
		EndedAt:   time.Date(2026, 3, 1, 12, 0, 10, 0, time.UTC),
		Severity:  0.9, Confidence: 0.8, Summary: "test",
		RelatedMMSI: 230000002,
		Evidence:    json.RawMessage(`{"distance_m":1000}`),
	}
	for i := 0; i < 2; i++ {
		if _, err := st.UpsertAnomalies(ctx, []core.Anomaly{a}); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := st.Anomalies(ctx, time.Time{}, time.Time{}, 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("anomalies = %+v, err = %v", rows, err)
	}
	var evidence map[string]any
	if err := json.Unmarshal(rows[0].Evidence, &evidence); err != nil || evidence["distance_m"] != float64(1000) {
		t.Fatalf("evidence = %s, err = %v", rows[0].Evidence, err)
	}
	if rows[0].RelatedMMSI != 230000002 {
		t.Fatalf("related_mmsi = %d, want 230000002", rows[0].RelatedMMSI)
	}
}

func TestPruneRetention(t *testing.T) {
	st := newTestStore(t, 10<<20, time.Hour)
	ctx := context.Background()
	now := time.Date(2026, 3, 1, 13, 0, 0, 0, time.UTC)
	fixes := []core.Fix{
		sampleFix(230000001, 0, 60, 24),              // 1h old
		sampleFix(230000001, 30*time.Minute, 60, 24), // 30min old
	}
	if _, err := st.UpsertFixes(ctx, fixes); err != nil {
		t.Fatal(err)
	}
	// Cutoff is strictly "<"; prune one second later to include the 1h-old fix.
	removed, err := st.Prune(ctx, now.Add(time.Second))
	if err != nil || removed != 1 {
		t.Fatalf("removed = %d, err = %v", removed, err)
	}
	stats, err := st.Stats(ctx)
	if err != nil || stats.Positions != 1 || !stats.FirstFix.Equal(now.Add(-30*time.Minute)) {
		t.Fatalf("stats after prune = %+v, err = %v", stats, err)
	}
}

func TestSizeCapPrunesOldestRowsAndShrinksFile(t *testing.T) {
	const capBytes = 128 << 10
	st := newTestStore(t, capBytes, 1000*time.Hour)
	ctx := context.Background()
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	fixes := make([]core.Fix, 0, 4000)
	for i := 0; i < 4000; i++ {
		f := sampleFix(230000001, time.Duration(i)*time.Second, 60+float64(i%1000)/100000, 24)
		f.Source = fmt.Sprintf("test-source-with-a-long-name-%04d", i)
		fixes = append(fixes, f)
	}
	if _, err := st.UpsertFixes(ctx, fixes); err != nil {
		t.Fatal(err)
	}
	before, err := st.fileSize()
	if err != nil {
		t.Fatal(err)
	}
	if before <= capBytes {
		t.Fatalf("test did not exceed cap: %d <= %d", before, capBytes)
	}
	removed, err := st.Prune(ctx, base.Add(4000*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	after, err := st.fileSize()
	if err != nil {
		t.Fatal(err)
	}
	if removed == 0 {
		t.Fatal("prune removed no rows")
	}
	if after > capBytes {
		t.Fatalf("file still %d bytes, cap %d", after, capBytes)
	}
	stats, err := st.Stats(ctx)
	if err != nil || stats.Positions >= len(fixes) {
		t.Fatalf("stats = %+v, err = %v", stats, err)
	}
	requireCountsMatchTables(t, st, "size cap")
	// PruneCutoffs reports the size-cap deletion: nothing older than the
	// cutoff is left, and the cutoff moved past the retention cutoff.
	unflagged, _ := st.PruneCutoffs(base.Add(4000 * time.Second))
	var oldest int64
	if err := st.db.QueryRow("SELECT MIN(event_ts) FROM position").Scan(&oldest); err != nil {
		t.Fatal(err)
	}
	if !unflagged.After(base) || oldest < unflagged.UnixMilli() {
		t.Fatalf("unflagged cutoff %s, oldest remaining %s", unflagged, time.UnixMilli(oldest).UTC())
	}
}

func TestEachTrackStreamsVesselsInOrder(t *testing.T) {
	st := newTestStore(t, 100<<20, 1000*time.Hour)
	ctx := context.Background()
	var fixes []core.Fix
	for _, mmsi := range []int64{230000003, 230000001, 230000002} {
		for i := 4; i >= 0; i-- {
			fixes = append(fixes, sampleFix(mmsi, time.Duration(i)*time.Minute, 60, 24))
		}
	}
	if _, err := st.UpsertFixes(ctx, fixes); err != nil {
		t.Fatal(err)
	}
	var order []int64
	n, err := st.EachTrack(ctx, 0, func(mmsi int64, track []core.Fix) error {
		order = append(order, mmsi)
		if len(track) != 5 {
			t.Fatalf("%d: %d fixes", mmsi, len(track))
		}
		for i, f := range track {
			if f.MMSI != mmsi || (i > 0 && !f.EventTS.After(track[i-1].EventTS)) {
				t.Fatalf("%d: fix %d out of order: %+v", mmsi, i, f)
			}
		}
		return nil
	})
	if err != nil || n != 15 || fmt.Sprint(order) != "[230000001 230000002 230000003]" {
		t.Fatalf("rows %d, order %v, err %v", n, order, err)
	}
	// The row limit cuts the stream.
	n, err = st.EachTrack(ctx, 7, func(int64, []core.Fix) error { return nil })
	if err != nil || n != 7 {
		t.Fatalf("limited rows = %d, err %v", n, err)
	}
}

func TestDataSurvivesReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "persist.db")
	fix := sampleFix(230000001, 0, 60, 24)

	st, err := Open(path, 10<<20, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertFixes(ctx, []core.Fix{fix}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertVessels(ctx, []core.Vessel{{
		MMSI: fix.MMSI, Name: "PERSISTED", Flag: "FI", UpdatedAt: fix.EventTS, Source: "test",
	}}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(path, 10<<20, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()

	stats, err := reopened.Stats(ctx)
	if err != nil || stats.Positions != 1 || stats.Vessels != 1 {
		t.Fatalf("stats after reopen = %+v, err = %v", stats, err)
	}
	v, gotFix, err := reopened.Vessel(ctx, fix.MMSI)
	if err != nil || v == nil || v.Name != "PERSISTED" || gotFix == nil {
		t.Fatalf("vessel after reopen = %+v, fix = %+v, err = %v", v, gotFix, err)
	}
	if !gotFix.EventTS.Equal(fix.EventTS) || gotFix.Lon != fix.Lon {
		t.Fatalf("fix after reopen = %+v", gotFix)
	}
}

func testAnomaly(mmsi int64, at time.Time, code string) core.Anomaly {
	return core.Anomaly{
		MMSI: mmsi, Code: code, DetectorVersion: "teleport-v0.1",
		StartedAt: at, EndedAt: at.Add(10 * time.Second),
		Severity: 0.8, Confidence: 0.7, Summary: "test",
		Evidence: json.RawMessage(`{}`),
	}
}

func TestPruneKeepsFlaggedHistory(t *testing.T) {
	st := newTestStore(t, 10<<20, time.Hour)
	ctx := context.Background()
	now := time.Date(2026, 3, 1, 13, 0, 0, 0, time.UTC)
	old := now.Add(-48 * time.Hour)
	flagged := sampleFix(230000001, -48*time.Hour, 60, 24)
	unflagged := sampleFix(230000002, -48*time.Hour, 60, 25)
	if _, err := st.UpsertFixes(ctx, []core.Fix{flagged, unflagged}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertAnomalies(ctx, []core.Anomaly{testAnomaly(230000001, old, "TELEPORT")}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Prune(ctx, now); err != nil {
		t.Fatal(err)
	}
	tracks, err := st.Fixes(ctx, 230000001, time.Time{}, time.Time{}, 10)
	if err != nil || len(tracks) != 1 {
		t.Fatalf("flagged track should be kept: %+v, err = %v", tracks, err)
	}
	tracks, err = st.Fixes(ctx, 230000002, time.Time{}, time.Time{}, 10)
	if err != nil || len(tracks) != 0 {
		t.Fatalf("unflagged track should be pruned: %+v, err = %v", tracks, err)
	}

	// History older than the one-year flagged retention is pruned even when it
	// carries a flag; the recent flagged fix is kept.
	ancient := now.Add(-400 * 24 * time.Hour)
	if _, err := st.UpsertFixes(ctx, []core.Fix{sampleFix(230000001, -400*24*time.Hour, 60, 24)}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertAnomalies(ctx, []core.Anomaly{testAnomaly(230000001, ancient, "TELEPORT")}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Prune(ctx, now); err != nil {
		t.Fatal(err)
	}
	tracks, err = st.Fixes(ctx, 230000001, time.Time{}, time.Time{}, 10)
	if err != nil || len(tracks) != 1 {
		t.Fatalf("only the recent flagged track should be kept: %+v, err = %v", tracks, err)
	}
}

func TestMigrateLegacyColumns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	// A pre-buffer database has neither flag_code nor incident_id.
	for _, stmt := range []string{
		`CREATE TABLE position (mmsi INTEGER NOT NULL, event_ts INTEGER NOT NULL,
		 received_at INTEGER NOT NULL, lat REAL NOT NULL, lon REAL NOT NULL,
		 sog REAL, cog REAL, heading REAL, rot REAL, nav_status INTEGER,
		 pos_accuracy INTEGER NOT NULL, raim INTEGER NOT NULL,
		 msg_type INTEGER NOT NULL, source TEXT NOT NULL,
		 PRIMARY KEY (mmsi, event_ts)) WITHOUT ROWID`,
		`CREATE TABLE anomaly (id INTEGER PRIMARY KEY AUTOINCREMENT, mmsi INTEGER NOT NULL,
		 code TEXT NOT NULL, detector_version TEXT NOT NULL, started_at INTEGER NOT NULL,
		 ended_at INTEGER NOT NULL, severity REAL NOT NULL, confidence REAL NOT NULL,
		 summary TEXT NOT NULL, evidence TEXT NOT NULL,
		 UNIQUE (mmsi, code, detector_version, started_at, ended_at))`,
		`CREATE TABLE vessel (mmsi INTEGER PRIMARY KEY, name TEXT NOT NULL DEFAULT '',
		 call_sign TEXT NOT NULL DEFAULT '', imo INTEGER, ship_type INTEGER,
		 flag TEXT NOT NULL DEFAULT '??', length_m REAL, beam_m REAL, draught_m REAL,
		 destination TEXT NOT NULL DEFAULT '', updated_at INTEGER NOT NULL, source TEXT NOT NULL)`,
		`CREATE TABLE ingest_state (source TEXT PRIMARY KEY, last_success_at INTEGER,
		 last_error TEXT NOT NULL DEFAULT '', snapshots INTEGER NOT NULL DEFAULT 0,
		 rows_total INTEGER NOT NULL DEFAULT 0)`,
		`CREATE TABLE setting (key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at INTEGER NOT NULL)`,
		`INSERT INTO position VALUES (230000001, 1000, 1000, 60, 24, NULL, NULL, NULL,
		 NULL, NULL, 1, 0, 1, 'legacy')`,
		`INSERT INTO anomaly (mmsi, code, detector_version, started_at, ended_at,
		 severity, confidence, summary, evidence)
		 VALUES (230000001, 'TELEPORT', 'teleport-v0.1', 0, 1000, 0.8, 0.9, 'old', '{}')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			db.Close()
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	st, err := Open(path, 10<<20, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	fixes, err := st.Fixes(context.Background(), 230000001, time.Time{}, time.Time{}, 10)
	if err != nil || len(fixes) != 1 || fixes[0].FlagCode != "" {
		t.Fatalf("legacy fix = %+v, err = %v", fixes, err)
	}
	anomalies, err := st.Anomalies(context.Background(), time.Time{}, time.Time{}, 10)
	if err != nil || len(anomalies) != 1 || anomalies[0].IncidentID != 0 {
		t.Fatalf("legacy anomaly = %+v, err = %v", anomalies, err)
	}
}

func TestIngestState(t *testing.T) {
	st := newTestStore(t, 10<<20, time.Hour)
	ctx := context.Background()
	state, err := st.IngestState(ctx, "digitraffic")
	if err != nil || state.Snapshots != 0 {
		t.Fatalf("empty state = %+v, err = %v", state, err)
	}
	now := time.Now().UTC()
	state.LastSuccessAt = now
	state.Snapshots = 3
	state.RowsTotal = 123
	if err := st.SetIngestState(ctx, state); err != nil {
		t.Fatal(err)
	}
	got, err := st.IngestState(ctx, "digitraffic")
	if err != nil || got.Snapshots != 3 || got.RowsTotal != 123 || got.LastSuccessAt.UnixMilli() != now.UnixMilli() {
		t.Fatalf("got %+v, err = %v", got, err)
	}
}

// newHistoricalBenchStore seeds 5,000 fixes across 200 vessels. The newest fix
// is later than the query time so Latest() must use the historical path.
func newHistoricalBenchStore(tb testing.TB) (*Store, context.Context, core.BBox, time.Time) {
	tb.Helper()
	st, err := Open(filepath.Join(tb.TempDir(), "bench.db"), 200<<20, 24*time.Hour)
	if err != nil {
		tb.Fatal(err)
	}
	ctx := context.Background()
	base := sampleFix(230000001, 0, 60, 24).EventTS
	fixes := make([]core.Fix, 0, 5001)
	for vessel := 0; vessel < 200; vessel++ {
		for step := 0; step < 25; step++ {
			fixes = append(fixes, sampleFix(
				230000001+int64(vessel),
				time.Duration(step)*time.Minute,
				59+float64(vessel)/1000, 24+float64(step)/1000,
			))
		}
	}
	fixes = append(fixes, sampleFix(230000001, 3*time.Hour, 60, 24))
	if _, err := st.UpsertFixes(ctx, fixes); err != nil {
		tb.Fatal(err)
	}
	bbox := core.BBox{MinLon: 24, MinLat: 59, MaxLon: 25, MaxLat: 60}
	return st, ctx, bbox, base.Add(75 * time.Minute)
}

func BenchmarkLatestHistorical(b *testing.B) {
	st, ctx, bbox, at := newHistoricalBenchStore(b)
	defer st.Close()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		// Distinct times, as replay playback never repeats a bucket.
		if _, err := st.Latest(ctx, bbox, at.Add(-time.Duration(i%600)*time.Second), 1000); err != nil {
			b.Fatal(err)
		}
	}
}

func walSize(t *testing.T, st *Store) int64 {
	t.Helper()
	info, err := os.Stat(st.path + "-wal")
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return info.Size()
}

// The historical SQLite path is now only the fallback for times older than
// the traffic package's replay index. It must stay read-only and bounded.
func TestHistoricalLookupBudgetAndReadOnly(t *testing.T) {
	st, ctx, bbox, at := newHistoricalBenchStore(t)
	defer st.Close()
	if _, err := st.db.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	before := walSize(t, st)
	const iterations = 200
	start := time.Now()
	for i := 0; i < iterations; i++ {
		rows, err := st.Latest(ctx, bbox, at.Add(-time.Duration(i)*time.Second), 1000)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 200 {
			t.Fatalf("lookup %d returned %d vessels, want 200", i, len(rows))
		}
	}
	perLookup := time.Since(start) / iterations
	if after := walSize(t, st); after != before {
		t.Fatalf("historical lookups wrote to the database: WAL %d -> %d bytes", before, after)
	}
	if perLookup > replayLookupBudget {
		t.Fatalf("historical lookup averaged %s, budget is %s", perLookup, replayLookupBudget)
	}
}

func TestOpenDropsReplaySnapshotTables(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-replay.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		"CREATE TABLE replay_snapshot (snapshot_ms INTEGER NOT NULL, mmsi INTEGER NOT NULL, PRIMARY KEY (snapshot_ms, mmsi)) WITHOUT ROWID",
		"CREATE INDEX replay_snapshot_ts_idx ON replay_snapshot(snapshot_ms)",
		"CREATE TABLE replay_snapshot_meta (snapshot_ms INTEGER PRIMARY KEY, last_used INTEGER NOT NULL)",
		"INSERT INTO replay_snapshot_meta VALUES (1, 1)",
	} {
		if _, err := db.Exec(stmt); err != nil {
			db.Close()
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := Open(path, 10<<20, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var n int
	if err := st.db.QueryRow(
		"SELECT COUNT(*) FROM sqlite_master WHERE name LIKE 'replay_snapshot%'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("%d replay snapshot objects survived Open", n)
	}
}

// requireCountsMatchTables checks the incremental /health counters against
// real COUNT(*) queries.
func requireCountsMatchTables(t *testing.T, st *Store, step string) {
	t.Helper()
	ctx := context.Background()
	stats, err := st.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var positions, vessels, anomalies int
	for q, dst := range map[string]*int{
		"SELECT COUNT(*) FROM position": &positions,
		"SELECT COUNT(*) FROM vessel":   &vessels,
		"SELECT COUNT(*) FROM anomaly":  &anomalies,
	} {
		if err := st.db.QueryRowContext(ctx, q).Scan(dst); err != nil {
			t.Fatal(err)
		}
	}
	if stats.Positions != positions || stats.Vessels != vessels || stats.Anomalies != anomalies {
		t.Fatalf("%s: counters positions=%d vessels=%d anomalies=%d, tables %d/%d/%d",
			step, stats.Positions, stats.Vessels, stats.Anomalies, positions, vessels, anomalies)
	}
}

func TestStatsCountersTrackWrites(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "counts.db")
	st, err := Open(path, 10<<20, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	at := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	fixes := []core.Fix{
		sampleFix(230000001, 0, 60, 24),
		sampleFix(230000001, 30*time.Minute, 60, 24),
		sampleFix(230000002, 30*time.Minute, 60, 24),
	}
	if _, err := st.UpsertFixes(ctx, fixes); err != nil {
		t.Fatal(err)
	}
	requireCountsMatchTables(t, st, "insert")

	// Re-upserting keys updates rows without counting them again, and the
	// update path still applies the new values.
	changed := fixes[0]
	changed.FlagCode = "X"
	if err := st.PersistBatch(ctx, append([]core.Fix{changed}, fixes[1:]...),
		[]core.Anomaly{testAnomaly(230000001, at, "A"), testAnomaly(230000001, at, "A"), testAnomaly(230000002, at, "B")}); err != nil {
		t.Fatal(err)
	}
	requireCountsMatchTables(t, st, "re-upsert")
	got, err := st.Fixes(ctx, 230000001, time.Time{}, time.Time{}, 10)
	if err != nil || len(got) != 2 || got[0].FlagCode != "X" {
		t.Fatalf("updated fixes = %+v (%v)", got, err)
	}

	for i := 0; i < 2; i++ {
		if _, err := st.UpsertVessels(ctx, []core.Vessel{
			{MMSI: 230000001, Name: "A", Flag: "FI", UpdatedAt: at, Source: "test"},
			{MMSI: 230000003, Name: "C", Flag: "FI", UpdatedAt: at, Source: "test"},
		}); err != nil {
			t.Fatal(err)
		}
	}
	requireCountsMatchTables(t, st, "vessels")

	if _, err := st.ReplaceIncidents(ctx, []core.Anomaly{testAnomaly(230000001, at, "C")}, nil); err != nil {
		t.Fatal(err)
	}
	requireCountsMatchTables(t, st, "replace incidents")

	// The unflagged vessel's old fix and nothing else falls out of retention.
	if _, err := st.UpsertFixes(ctx, []core.Fix{sampleFix(230000004, 0, 60, 24)}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Prune(ctx, at.Add(time.Hour+time.Second)); err != nil {
		t.Fatal(err)
	}
	requireCountsMatchTables(t, st, "prune")

	// Counters are seeded from the tables on open.
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st, err = Open(path, 10<<20, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	requireCountsMatchTables(t, st, "reopen")
}

func TestDeleteAnomaliesRemovesByKey(t *testing.T) {
	st := newTestStore(t, 10<<20, 24*time.Hour)
	ctx := context.Background()
	start := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	drop := core.Anomaly{MMSI: 230000001, Code: "SPEED_DROP", DetectorVersion: "speed_change-v0.1",
		StartedAt: start, EndedAt: start.Add(10 * time.Minute), Summary: "drop"}
	anchor := core.Anomaly{MMSI: 230000001, Code: "ANCHOR_DROP", DetectorVersion: "anchor_drop-v0.1",
		StartedAt: start, EndedAt: start.Add(15 * time.Minute), Summary: "anchor"}
	if _, err := st.UpsertAnomalies(ctx, []core.Anomaly{drop, anchor}); err != nil {
		t.Fatal(err)
	}
	other := drop
	other.MMSI = 230000002 // not stored: deleting it is a no-op
	if n, err := st.DeleteAnomalies(ctx, []core.Anomaly{drop, other}); err != nil || n != 1 {
		t.Fatalf("deleted %d, err %v; want 1", n, err)
	}
	rows, err := st.Anomalies(ctx, time.Time{}, time.Time{}, 10)
	if err != nil || len(rows) != 1 || rows[0].Code != "ANCHOR_DROP" {
		t.Fatalf("anomalies = %+v, err = %v; want only the ANCHOR_DROP", rows, err)
	}
	if stats, err := st.Stats(ctx); err != nil || stats.Anomalies != 1 {
		t.Fatalf("stats anomalies = %d, err %v; want 1", stats.Anomalies, err)
	}
}
