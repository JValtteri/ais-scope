package store

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"ais-scope/internal/core"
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

func TestAnomaliesUpsertIsIdempotent(t *testing.T) {
	st := newTestStore(t, 10<<20, 24*time.Hour)
	ctx := context.Background()
	a := core.Anomaly{
		MMSI: 230000001, Code: "TELEPORT", DetectorVersion: "teleport-v0.1",
		StartedAt: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC),
		EndedAt:   time.Date(2026, 3, 1, 12, 0, 10, 0, time.UTC),
		Severity:  0.9, Confidence: 0.8, Summary: "test",
		Evidence: json.RawMessage(`{"distance_m":1000}`),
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
