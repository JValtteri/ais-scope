package traffic

import (
	"context"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"ais-scope/internal/core"
	"ais-scope/internal/store"
)

// Replay playback asks for a new, distinct bucket every 200 ms and never
// returns to a warm one (see web/replay-clock.js: 200 buckets over the stored
// range). These tests and benchmarks measure exactly that pattern, through the
// same Buffer.Latest call the /api/v1/vessels handler makes.

const playbackBuckets = 200

var playbackBBox = core.BBox{MinLon: 8.5, MinLat: 52.5, MaxLon: 31, MaxLat: 66.5}

// newPlaybackFixture persists a moderately sized fleet: 300 vessels with one
// fix every 10 minutes for 10 hours (18,000 positions), then loads a buffer
// from it, as a restarted server would.
func newPlaybackFixture(tb testing.TB) (*Buffer, string, time.Time, time.Time) {
	tb.Helper()
	path := filepath.Join(tb.TempDir(), "playback.db")
	st, err := store.Open(path, 200<<20, 24*time.Hour)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = st.Close() })
	const vessels, steps = 300, 60
	fixes := make([]core.Fix, 0, vessels*steps)
	for v := 0; v < vessels; v++ {
		for s := 0; s < steps; s++ {
			at := testStart.Add(time.Duration(s)*10*time.Minute + time.Duration(v)*time.Second)
			fixes = append(fixes, core.Fix{
				MMSI: 230000000 + int64(v), EventTS: at, ReceivedAt: at.Add(time.Second),
				Lat: 59 + float64(v)/100 + float64(s)/1000, Lon: 20 + float64(s)/500,
				SOG: core.Ptr(12.3), COG: core.Ptr(87.5), PosAccuracy: true, MsgType: 1, Source: "test",
			})
		}
	}
	if _, err := st.UpsertFixes(context.Background(), fixes); err != nil {
		tb.Fatal(err)
	}
	b := New(st, Config{}, WithLogger(log.New(io.Discard, "", 0)))
	if err := b.Load(context.Background()); err != nil {
		tb.Fatal(err)
	}
	first := fixes[0].EventTS
	last := fixes[len(fixes)-1].EventTS
	return b, path, first, last
}

// playbackTimes mirrors the UI's bucket spacing: the stored range split into
// 200 equal, whole-second steps.
func playbackTimes(first, last time.Time) []time.Time {
	step := last.Sub(first) / playbackBuckets
	step = step.Truncate(time.Second)
	if step < time.Second {
		step = time.Second
	}
	out := make([]time.Time, 0, playbackBuckets)
	for i := 0; i < playbackBuckets; i++ {
		at := first.Add(time.Duration(i) * step)
		if at.After(last) {
			at = last
		}
		out = append(out, at)
	}
	return out
}

func playOnce(tb testing.TB, b *Buffer, times []time.Time) (worst time.Duration, rows int) {
	tb.Helper()
	ctx := context.Background()
	for _, at := range times {
		start := time.Now()
		got, err := b.Latest(ctx, playbackBBox, at, 1000)
		if err != nil {
			tb.Fatal(err)
		}
		if el := time.Since(start); el > worst {
			worst = el
		}
		rows += len(got)
	}
	return worst, rows
}

// TestPlaybackDistinctBucketsBudget plays 200 distinct buckets once, as the UI
// does, and checks the average cost per bucket.
// It also checks that playback never writes to the database.
func TestPlaybackDistinctBucketsBudget(t *testing.T) {
	b, path, first, last := newPlaybackFixture(t)
	times := playbackTimes(first, last)
	if _, err := b.store.DB().Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	walBefore := fileSize(t, path+"-wal")
	start := time.Now()
	worst, rows := playOnce(t, b, times)
	per := time.Since(start) / time.Duration(len(times))
	t.Logf("%d distinct buckets: avg %s, worst %s, %d rows", len(times), per, worst, rows)
	if rows == 0 {
		t.Fatal("playback returned no vessels")
	}
	if walAfter := fileSize(t, path+"-wal"); walAfter != walBefore {
		t.Fatalf("playback wrote to the database: WAL %d -> %d bytes", walBefore, walAfter)
	}
	if per > playbackBucketBudget {
		t.Fatalf("distinct playback bucket averaged %s, budget is %s", per, playbackBucketBudget)
	}
}

func fileSize(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return info.Size()
}

// The replay index must give the same answer as the SQLite query it replaces
// for persisted history.
func TestReplayIndexMatchesStore(t *testing.T) {
	b, _, first, last := newPlaybackFixture(t)
	ctx := context.Background()
	for _, at := range playbackTimes(first, last)[:40] {
		got, err := b.Latest(ctx, playbackBBox, at, 1000)
		if err != nil {
			t.Fatal(err)
		}
		want, err := b.store.Latest(ctx, playbackBBox, at, 1000)
		if err != nil {
			t.Fatal(err)
		}
		assertSamePositions(t, at, got, want)
	}
}

func assertSamePositions(t *testing.T, at time.Time, got, want []core.VesselPosition) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("at %s: %d vessels, store has %d", at, len(got), len(want))
	}
	for i := range want {
		g, w := got[i].Fix, want[i].Fix
		if g.MMSI != w.MMSI || !g.EventTS.Equal(w.EventTS) ||
			math.Abs(g.Lat-w.Lat) > 1e-7 || math.Abs(g.Lon-w.Lon) > 1e-7 ||
			!sameTenths(g.SOG, w.SOG) || !sameTenths(g.COG, w.COG) || g.PosAccuracy != w.PosAccuracy ||
			g.Source != w.Source {
			t.Fatalf("at %s row %d: index %+v, store %+v", at, i, g, w)
		}
		if got[i].Vessel.MMSI != w.MMSI {
			t.Fatalf("at %s row %d: vessel metadata %+v", at, i, got[i].Vessel)
		}
	}
}

func sameTenths(a, b *float64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return math.Abs(*a-*b) < 0.051
}

// Normal traffic stays in RAM until shutdown. Replay must still show it
// (finding P2): before the index, historical lookups read only the disk.
func TestReplayShowsRAMOnlyTraffic(t *testing.T) {
	ctx := context.Background()
	b, st := newTestBuffer(t, Config{NormalInterval: 10 * time.Minute, FlagInterval: 5 * time.Minute}, &stubDetector{})
	steps := []time.Time{testStart, testStart.Add(10 * time.Minute), testStart.Add(20 * time.Minute)}
	for i, at := range steps {
		if _, err := b.Ingest(ctx, []core.Fix{testFix(60+float64(i)/10, at)}, nil, at); err != nil {
			t.Fatal(err)
		}
	}
	if n := diskFixCount(t, st, 230000001); n != 0 {
		t.Fatalf("normal traffic reached disk: %d fixes", n)
	}
	bbox := core.BBox{MinLon: 0, MinLat: 0, MaxLon: 90, MaxLat: 90}
	rows, err := b.Latest(ctx, bbox, testStart.Add(15*time.Minute), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || !rows[0].Fix.EventTS.Equal(steps[1]) || math.Abs(rows[0].Fix.Lat-60.1) > 1e-7 {
		t.Fatalf("replay of RAM-only traffic = %+v", rows)
	}
	if rows, err := b.Latest(ctx, bbox, testStart.Add(-time.Minute), 10); err != nil || len(rows) != 0 {
		t.Fatalf("replay before the first fix = %+v, err = %v", rows, err)
	}
}

// When the index is trimmed to its budget, times before the new horizon are
// answered by SQLite and times after it still match the store.
func TestReplayIndexTrimFallsBackToStore(t *testing.T) {
	b, _, first, last := newPlaybackFixture(t)
	ctx := context.Background()
	b.mu.Lock()
	b.replay.maxBytes = b.replay.bytes / 2
	b.replay.trim()
	horizon := b.replay.horizon
	bytes, limit := b.replay.bytes, b.replay.maxBytes
	b.mu.Unlock()
	if horizon <= first.UnixMilli() || bytes > limit {
		t.Fatalf("trim left horizon %d, %d of %d bytes", horizon, bytes, limit)
	}
	for _, at := range playbackTimes(first, last) {
		got, err := b.Latest(ctx, playbackBBox, at, 1000)
		if err != nil {
			t.Fatal(err)
		}
		want, err := b.store.Latest(ctx, playbackBBox, at, 1000)
		if err != nil {
			t.Fatal(err)
		}
		assertSamePositions(t, at, got, want)
	}
}

// Metadata is cached for replay, so a metadata update must invalidate it.
func TestReplaySeesVesselMetadataUpdates(t *testing.T) {
	b, _, first, last := newPlaybackFixture(t)
	ctx := context.Background()
	at := first.Add(last.Sub(first) / 2)
	rows, err := b.Latest(ctx, playbackBBox, at, 1000)
	if err != nil || len(rows) == 0 || rows[0].Vessel.Name != "" {
		t.Fatalf("before metadata: %+v, err = %v", rows, err)
	}
	mmsi := rows[0].Fix.MMSI
	vessel := core.Vessel{MMSI: mmsi, Name: "RENAMED", Flag: "FI", UpdatedAt: last, Source: "test"}
	if _, err := b.Ingest(ctx, nil, []core.Vessel{vessel}, last); err != nil {
		t.Fatal(err)
	}
	rows, err = b.Latest(ctx, playbackBBox, at, 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Fix.MMSI == mmsi && row.Vessel.Name != "RENAMED" {
			t.Fatalf("replay kept stale metadata: %+v", row.Vessel)
		}
	}
}

// BenchmarkPlaybackDistinctBuckets reports the cost of one full 200-bucket
// playback; divide ns/op by 200 for the per-bucket cost.
func BenchmarkPlaybackDistinctBuckets(b *testing.B) {
	buf, _, first, last := newPlaybackFixture(b)
	benchmarkPlayback(b, buf, first, last)
}

// BenchmarkPlaybackReferenceDB runs the same playback over a real database.
// Set AIS_SCOPE_BENCH_DB to a database file; it is copied (with its -wal and
// -shm files) into a temporary directory first, so the original is never
// opened for writing.
//
//	AIS_SCOPE_BENCH_DB=/path/to/copy/ais-scope.db go test ./internal/traffic -run '^$' -bench ReferenceDB -benchtime 3x
func BenchmarkPlaybackReferenceDB(b *testing.B) {
	src := os.Getenv("AIS_SCOPE_BENCH_DB")
	if src == "" {
		b.Skip("AIS_SCOPE_BENCH_DB not set")
	}
	dir := b.TempDir()
	dst := filepath.Join(dir, "ref.db")
	for _, suffix := range []string{"", "-wal", "-shm"} {
		data, err := os.ReadFile(src + suffix)
		if err != nil {
			if suffix != "" && os.IsNotExist(err) {
				continue
			}
			b.Fatal(err)
		}
		if err := os.WriteFile(dst+suffix, data, 0o600); err != nil {
			b.Fatal(err)
		}
	}
	st, err := store.Open(dst, 100<<20, 24*time.Hour)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = st.Close() })
	buf := New(st, Config{}, WithLogger(log.New(io.Discard, "", 0)))
	if err := buf.Load(context.Background()); err != nil {
		b.Fatal(err)
	}
	stats, err := st.Stats(context.Background())
	if err != nil {
		b.Fatal(err)
	}
	benchmarkPlayback(b, buf, stats.FirstFix, stats.LastFix)
}

func benchmarkPlayback(b *testing.B, buf *Buffer, first, last time.Time) {
	times := playbackTimes(first, last)
	b.ResetTimer()
	var worst time.Duration
	for i := 0; i < b.N; i++ {
		// Shift every pass by a millisecond so no bucket is ever warm.
		shifted := make([]time.Time, len(times))
		for j, at := range times {
			shifted[j] = at.Add(-time.Duration(i) * time.Millisecond)
		}
		w, _ := playOnce(b, buf, shifted)
		if w > worst {
			worst = w
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*len(times))/1e6, "ms/bucket")
	b.ReportMetric(float64(worst.Nanoseconds())/1e6, "worst-ms")
}
