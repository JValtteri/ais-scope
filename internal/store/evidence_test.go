package store

import (
	"context"
	"testing"
	"time"

	"ais-scope/internal/core"
)

// The other vessel of a pair finding keeps its history (its evidence window)
// for the flagged retention, like the finding's own vessel.
func TestPruneKeepsRelatedVesselOfPairFinding(t *testing.T) {
	st := newTestStore(t, 10<<20, time.Hour)
	ctx := context.Background()
	now := time.Date(2026, 3, 1, 13, 0, 0, 0, time.UTC)
	old := now.Add(-48 * time.Hour)
	fixes := []core.Fix{
		sampleFix(230000001, -48*time.Hour, 60, 24),
		sampleFix(230000002, -48*time.Hour, 60, 24.001),
		sampleFix(230000003, -48*time.Hour, 60, 25),
	}
	if _, err := st.UpsertFixes(ctx, fixes); err != nil {
		t.Fatal(err)
	}
	pair := testAnomaly(230000001, old, "SUSPECTED_COLLISION")
	pair.RelatedMMSI = 230000002
	if _, err := st.UpsertAnomalies(ctx, []core.Anomaly{pair}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Prune(ctx, now); err != nil {
		t.Fatal(err)
	}
	for mmsi, want := range map[int64]int{230000001: 1, 230000002: 1, 230000003: 0} {
		tracks, err := st.Fixes(ctx, mmsi, time.Time{}, time.Time{}, 10)
		if err != nil || len(tracks) != want {
			t.Fatalf("vessel %d: %d fixes, want %d (err %v)", mmsi, len(tracks), want, err)
		}
	}
}
