package traffic

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"ais-scope/internal/core"
	"ais-scope/internal/store"
)

// syntheticFix is a realistic live fix: every optional field set, each in its
// own heap object as the JSON decoder produces them.
func syntheticFix(mmsi int64, at time.Time, i int) core.Fix {
	sog, cog, hdg, rot := 8.5+float64(i%7)/10, float64(i%3600)/10, float64(i%360), 0.0
	nav := 0
	return core.Fix{
		MMSI: mmsi, EventTS: at, ReceivedAt: at.Add(2 * time.Second),
		Lat: 59.5 + float64(mmsi%500)/1000 + float64(i)/1e5, Lon: 21 + float64(mmsi%700)/1000,
		SOG: &sog, COG: &cog, Heading: &hdg, ROT: &rot, NavStatus: &nav,
		PosAccuracy: true, MsgType: 1, Source: "digitraffic",
	}
}

type memLoad struct {
	vessels int
	span    time.Duration
	every   time.Duration
}

// ingestSynthetic feeds load.vessels tracks through Ingest, one snapshot per
// load.every, and returns the buffer.
func ingestSynthetic(t *testing.T, cfg Config, load memLoad) *Buffer {
	t.Helper()
	ctx := context.Background()
	// The test checks RAM, not retention: keep everything on disk.
	st, err := store.Open(filepath.Join(t.TempDir(), "mem.db"), 1000<<20, 30*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	b := New(st, cfg, WithDetector(&stubDetector{}))
	steps := int(load.span / load.every)
	snapshot := make([]core.Fix, load.vessels)
	for step := 0; step < steps; step++ {
		at := testStart.Add(time.Duration(step) * load.every)
		for v := range snapshot {
			snapshot[v] = syntheticFix(230000000+int64(v), at.Add(time.Duration(v)*time.Millisecond), step)
		}
		if _, err := b.Ingest(ctx, snapshot, nil, at.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	return b
}

func heapInUse() uint64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

// vmRSS reads the resident set size from /proc; 0 when unavailable.
func vmRSS() int64 {
	f, err := os.Open("/proc/self/status")
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if rest, ok := strings.CutPrefix(sc.Text(), "VmRSS:"); ok {
			kb, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimSpace(rest), " kB"), 10, 64)
			return kb << 10
		}
	}
	return 0
}

// TestRAMAccountingMatchesHeap checks the RAM budget against what the live
// view really holds, with a realistic load: 1,000 vessels over 70 hours,
// recorded at the 10-minute resolution (the rate history keeps; a 1 fix/min
// feed records the same fixes). Set AIS_SCOPE_MEM_FULL=1 to feed the full
// 1 fix/min stream (4.2 M fixes, about a minute).
func TestRAMAccountingMatchesHeap(t *testing.T) {
	if testing.Short() {
		t.Skip("memory test is slow")
	}
	if raceEnabled {
		t.Skip("the race detector changes allocation sizes")
	}
	load := memLoad{vessels: 1000, span: 70 * time.Hour, every: 10 * time.Minute}
	if os.Getenv("AIS_SCOPE_MEM_FULL") != "" {
		load.every = time.Minute
	}
	cases := []struct {
		name   string
		budget int64
	}{
		// Everything fits: the accounting must match the heap.
		{"fits", DefaultMaxRAMBytes},
		// Too little room: history is evicted and the heap stays bounded.
		{"evicts", 24 << 20},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.MaxRAMBytes = tc.budget
			cfg.MaxTracks = 2 * load.vessels
			base := heapInUse()
			b := ingestSynthetic(t, cfg, load)
			// Fill the vessel metadata cache the way playback does.
			if _, err := b.Latest(context.Background(), core.BBox{MinLon: -180, MinLat: -90, MaxLon: 180, MaxLat: 90},
				testStart.Add(load.span/2), 0); err != nil {
				t.Fatal(err)
			}
			heap := int64(heapInUse() - base)
			stats, err := b.Stats(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			rss := vmRSS()
			t.Logf("accounted %.1f MiB (history %.1f, live %.1f, replay %.1f, vessels %.2f), heap %.1f MiB, RSS %.1f MiB; %d history fixes, %d replay fixes",
				mib(stats.RAMBytes), mib(stats.HistoryBytes), mib(stats.LiveBytes), mib(stats.ReplayBytes),
				mib(stats.VesselCacheBytes), mib(heap), mib(rss), stats.RAMPositions-stats.Tracks, stats.ReplayFixes)
			// Ingest enforces the budget; the vessel cache can grow between
			// snapshots by one entry per vessel a reader asks for.
			if stats.RAMBytes > tc.budget+stats.VesselCacheBytes {
				t.Fatalf("accounted %d bytes exceeds budget %d", stats.RAMBytes, tc.budget)
			}
			// The accounting must track the real heap within 20 %.
			if ratio := float64(heap) / float64(stats.RAMBytes); ratio < 0.8 || ratio > 1.2 {
				t.Fatalf("heap %d bytes vs accounted %d bytes: ratio %.2f, want 0.8–1.2", heap, stats.RAMBytes, ratio)
			}
			// RSS: the budget plus Go's GC headroom (GOGC=100 lets the heap
			// reach twice the live data) plus a fixed overhead for the
			// runtime, test binary and SQLite.
			if limit := 2*tc.budget + 64<<20; rss > limit {
				t.Fatalf("RSS %d bytes exceeds 2×budget + 64 MiB = %d", rss, limit)
			}
			runtime.KeepAlive(b)
		})
	}
}

func mib(n int64) float64 { return float64(n) / (1 << 20) }
