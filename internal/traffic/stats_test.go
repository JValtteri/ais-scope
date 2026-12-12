package traffic

import (
	"context"
	"testing"
	"time"

	"ais-scope/internal/core"
)

// walkStats is the old Stats: a full walk over the RAM maps.
func walkStats(b *Buffer) (positions int, first, last time.Time) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	var s Stats
	for _, h := range b.history {
		positions += h.len()
		for i := 0; i < h.len(); i++ {
			s = extendSpan(s, h.at(i).eventTS())
		}
	}
	for _, f := range b.latest {
		positions++
		s = extendSpan(s, f.EventTS)
	}
	return positions, s.FirstFix, s.LastFix
}

// Stats keeps its counters incrementally; they must match a full walk through
// recording, flag promotion, the RAM budget, track eviction and Flush.
func TestStatsCountersMatchFullWalk(t *testing.T) {
	ctx := context.Background()
	det := &stubDetector{flagFor: map[float64]string{61: "FLAG_A"}}
	b, _ := newTestBuffer(t, Config{
		NormalInterval: time.Minute, FlagInterval: time.Minute,
		MaxRAMBytes: 44 << 10, MaxTracks: 6, // tight enough to evict history
	}, det)
	check := func(step string) {
		t.Helper()
		stats, err := b.Stats(ctx)
		if err != nil {
			t.Fatal(err)
		}
		positions, first, last := walkStats(b)
		if stats.RAMPositions != positions {
			t.Fatalf("%s: RAMPositions = %d, walk = %d", step, stats.RAMPositions, positions)
		}
		// The replay index keeps fixes the RAM budget evicted, so its span
		// can start earlier than the RAM maps, never later.
		if first.Before(stats.FirstFix) || !last.Equal(stats.LastFix) {
			t.Fatalf("%s: span %s..%s, walk %s..%s", step, stats.FirstFix, stats.LastFix, first, last)
		}
	}
	for round := 0; round < 4; round++ {
		var fixes []core.Fix
		for mmsi := int64(1); mmsi <= 8; mmsi++ {
			for i := 0; i < 5; i++ {
				at := testStart.Add(time.Duration(round*10+i*2) * time.Minute).Add(time.Duration(mmsi) * time.Second)
				f := trackFix(230000000+mmsi, at)
				if mmsi == 3 && round == 2 && i == 4 {
					f.Lat = 61 // flag: promotes the track's history
				}
				fixes = append(fixes, f)
			}
		}
		if _, err := b.Ingest(ctx, fixes, nil, testStart.Add(time.Duration(round*10+10)*time.Minute)); err != nil {
			t.Fatal(err)
		}
		check("round")
	}
	if _, err := b.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	check("flush")
	reloaded, err := Open(ctx, b.store, b.cfg, WithDetector(det))
	if err != nil {
		t.Fatal(err)
	}
	b = reloaded
	check("reload")
}
