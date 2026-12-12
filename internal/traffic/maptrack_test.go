package traffic

import (
	"context"
	"testing"
	"time"

	"ais-scope/internal/core"
)

// assertSameTrack compares what /map/flags draws: position and time.
func assertSameTrack(t *testing.T, mmsi int64, got, want []core.Fix) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("mmsi %d: %d fixes, want %d", mmsi, len(got), len(want))
	}
	for i := range want {
		if got[i].MMSI != want[i].MMSI || !got[i].EventTS.Equal(want[i].EventTS) ||
			round7(got[i].Lat) != round7(want[i].Lat) || round7(got[i].Lon) != round7(want[i].Lon) {
			t.Fatalf("mmsi %d fix %d = %+v, want %+v", mmsi, i, got[i], want[i])
		}
	}
}

func round7(v float64) float64 { return float64(int64(v*1e7+0.5)) / 1e7 }

// MapTrack answers /map/flags tracks from the replay index instead of SQLite.
// It must return the same positions as Fixes: disk history loaded at start,
// RAM-only history, the temporary newest fix, and the newest-n bound.
func TestMapTrackMatchesFixes(t *testing.T) {
	b, _, first, last := newPlaybackFixture(t)
	ctx := context.Background()
	// Live traffic after the restart: RAM-only history for one vessel and a
	// temporary newest fix that is not recorded yet.
	for i := 1; i <= 4; i++ {
		at := last.Add(time.Duration(i) * 6 * time.Minute)
		f := core.Fix{MMSI: 230000007, EventTS: at, ReceivedAt: at, Lat: 59.5 + float64(i)/100, Lon: 21,
			PosAccuracy: true, MsgType: 1, Source: "test"}
		if _, err := b.Ingest(ctx, []core.Fix{f}, nil, at); err != nil {
			t.Fatal(err)
		}
	}
	for _, mmsi := range []int64{230000000, 230000007, 230000299} {
		for _, limit := range []int{500, 7} {
			for _, window := range [][2]time.Time{{}, {first.Add(time.Hour), last.Add(-time.Hour)}} {
				want, err := b.Fixes(ctx, mmsi, window[0], window[1], limit)
				if err != nil {
					t.Fatal(err)
				}
				got, err := b.MapTrack(ctx, mmsi, window[0], window[1], limit)
				if err != nil {
					t.Fatal(err)
				}
				assertSameTrack(t, mmsi, got, want)
			}
		}
	}
}

// Below a trimmed index's horizon the index is incomplete, so MapTrack must
// fall back to the store.
func TestMapTrackFallsBackBelowHorizon(t *testing.T) {
	b, _, _, _ := newPlaybackFixture(t)
	ctx := context.Background()
	b.mu.Lock()
	b.replay.maxBytes = b.replay.bytes / 2
	b.replay.trim()
	b.mu.Unlock()
	want, err := b.Fixes(ctx, 230000003, time.Time{}, time.Time{}, 500)
	if err != nil {
		t.Fatal(err)
	}
	got, err := b.MapTrack(ctx, 230000003, time.Time{}, time.Time{}, 500)
	if err != nil {
		t.Fatal(err)
	}
	assertSameTrack(t, 230000003, got, want)
}
