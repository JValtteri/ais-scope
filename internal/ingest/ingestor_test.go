package ingest

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"ais-scope/internal/ais"
	"ais-scope/internal/core"
	"ais-scope/internal/store"
)

func TestIngestStoresFixesVesselsAnomaliesAndState(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "ingest.db"), 10<<20, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	ingestor := New(nil, st, WithClock(func() time.Time { return now }))

	// A 28 km jump in 10 s, then the real position again 70 min later: one
	// interference episode, decided on the last fix.
	fixes := []core.Fix{
		{MMSI: 230000001, EventTS: now.Add(-70 * time.Minute), ReceivedAt: now, Lat: 60, Lon: 24,
			PosAccuracy: true, MsgType: 1, Source: ais.SourceName},
		{MMSI: 230000001, EventTS: now.Add(-70*time.Minute + 10*time.Second), ReceivedAt: now, Lat: 60, Lon: 24.5,
			PosAccuracy: true, MsgType: 1, Source: ais.SourceName},
		{MMSI: 230000001, EventTS: now, ReceivedAt: now, Lat: 60, Lon: 24.01,
			PosAccuracy: true, MsgType: 1, Source: ais.SourceName},
	}
	vessels := []core.Vessel{{MMSI: 230000001, Name: "TEST", Flag: "FI", UpdatedAt: now, Source: ais.SourceName}}

	result, err := ingestor.Ingest(context.Background(), fixes, vessels, now)
	if err != nil {
		t.Fatal(err)
	}
	if result.Fixes != 3 || result.Vessels != 1 || result.Anomalies < 1 || result.AffectedMMSI != 1 {
		t.Fatalf("result = %+v", result)
	}

	stats, err := st.Stats(context.Background())
	if err != nil || stats.Positions != 2 || stats.Anomalies != 1 {
		t.Fatalf("stats = %+v, err = %v", stats, err)
	}
	state, err := st.IngestState(context.Background(), ais.SourceName)
	if err != nil || state.Snapshots != 1 || state.RowsTotal != 3 || !state.LastSuccessAt.Equal(now) {
		t.Fatalf("state = %+v, err = %v", state, err)
	}

	// Re-ingesting the same snapshot is idempotent.
	if _, err := ingestor.Ingest(context.Background(), fixes, vessels, now); err != nil {
		t.Fatal(err)
	}
	stats, err = st.Stats(context.Background())
	if err != nil || stats.Positions != 2 || stats.Anomalies != 1 {
		t.Fatalf("re-ingest changed counts: %+v, err = %v", stats, err)
	}
}

func TestIngestRejectsZeroRetentionAtOpen(t *testing.T) {
	if _, err := store.Open(filepath.Join(t.TempDir(), "bad.db"), 0, time.Hour); err == nil {
		t.Fatal("zero byte cap must be rejected")
	}
}
