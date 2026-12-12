package traffic

import (
	"context"
	"reflect"
	"testing"
	"time"

	"ais-scope/internal/core"
)

func TestStoredFixRoundTripsEveryField(t *testing.T) {
	var sources sourceTable
	sog, cog, hdg, rot := 12.34567, 359.99, 511.0, -127.5
	nav := 15
	full := core.Fix{
		MMSI: 230000001, EventTS: testStart.Add(123456789 * time.Nanosecond), ReceivedAt: testStart.Add(3 * time.Second),
		Lat: 60.123456789, Lon: -24.987654321, SOG: &sog, COG: &cog, Heading: &hdg, ROT: &rot,
		NavStatus: &nav, PosAccuracy: true, RAIM: true, MsgType: 27, Source: "digitraffic",
	}
	sparse := core.Fix{MMSI: 230000002, EventTS: testStart, Lat: 1, Lon: 2, Source: "other"}
	for _, f := range []core.Fix{full, sparse} {
		got := encodeStored(f, &sources).fix(f.MMSI, &sources)
		if !reflect.DeepEqual(got, f) {
			t.Fatalf("round trip:\n got %+v\nwant %+v", got, f)
		}
	}
	if storedFixBytes != 72 {
		t.Fatalf("storedFix is %d bytes, want 72", storedFixBytes)
	}
}

func TestHistTrackKeepsOrderAndReleasesMemory(t *testing.T) {
	var sources sourceTable
	var h histTrack
	for i := 0; i < 1000; i++ {
		h.append(encodeStored(testFix(60, testStart.Add(time.Duration(i)*time.Minute)), &sources))
	}
	for i := 0; i < 990; i++ {
		h.dropFirst()
	}
	if h.len() != 10 || !h.first().eventTS().Equal(testStart.Add(990*time.Minute)) {
		t.Fatalf("len %d, first %s", h.len(), h.first().eventTS())
	}
	if cap(h.buf) > 64 {
		t.Fatalf("10 fixes still hold an array of %d", cap(h.buf))
	}
	fixes := h.fixes(230000001, &sources, 3)
	if len(fixes) != 3 || !fixes[2].EventTS.Equal(testStart.Add(999*time.Minute)) {
		t.Fatalf("newest three = %v", fixes)
	}
	// Appending after drops reuses the array instead of growing it.
	for i := 1000; i < 1100; i++ {
		h.append(encodeStored(testFix(60, testStart.Add(time.Duration(i)*time.Minute)), &sources))
		h.dropFirst()
	}
	if h.len() != 10 || cap(h.buf) > 64 {
		t.Fatalf("steady state: len %d, cap %d", h.len(), cap(h.buf))
	}
}

// Load must not copy the disk history into RAM: the replay index and SQLite
// serve it. The track, replay and a later flush must behave as before.
func TestLoadKeepsHistoryOnDisk(t *testing.T) {
	ctx := context.Background()
	cfg := Config{NormalInterval: time.Minute, FlagInterval: time.Minute}
	b, st := newTestBuffer(t, cfg, &stubDetector{})
	var fixes []core.Fix
	for i := 0; i < 50; i++ {
		fixes = append(fixes, testFix(60+float64(i)/1000, testStart.Add(time.Duration(i)*time.Minute)))
	}
	if _, err := b.Ingest(ctx, fixes, nil, testStart.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Open(ctx, st, cfg, WithDetector(&stubDetector{}))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(reloaded.history); n != 0 {
		t.Fatalf("history holds %d tracks after Load", n)
	}
	stats, _ := reloaded.Stats(ctx)
	if stats.RAMPositions != 1 || stats.ReplayFixes != 50 {
		t.Fatalf("RAM positions %d, replay fixes %d; want 1 and 50", stats.RAMPositions, stats.ReplayFixes)
	}
	if got := reloaded.hires.tracks[230000001].fixes.Len(); got != 50 {
		t.Fatalf("high-resolution ring = %d fixes, want 50", got)
	}
	track, err := reloaded.Fixes(ctx, 230000001, time.Time{}, time.Time{}, 1000)
	if err != nil || len(track) != 50 {
		t.Fatalf("track = %d fixes, err %v", len(track), err)
	}
	at, err := reloaded.Latest(ctx, worldBBox, testStart.Add(10*time.Minute+30*time.Second), 0)
	if err != nil || len(at) != 1 || !at[0].Fix.EventTS.Equal(testStart.Add(10*time.Minute)) {
		t.Fatalf("replay at 10m30s = %+v, err %v", at, err)
	}
	if n, err := reloaded.Flush(ctx); err != nil || n != 1 {
		t.Fatalf("flush after load wrote %d positions (err %v), want only the newest fix", n, err)
	}
}

// The replay index drops what the store's retention deletes, RAM-only
// history included, and keeps flagged tracks for the flagged retention.
func TestReplayIndexPrunedWithStore(t *testing.T) {
	ctx := context.Background()
	det := &stubDetector{flagFor: map[float64]string{61: "FLAG_A"}}
	b, _ := newTestBuffer(t, Config{NormalInterval: 10 * time.Minute, FlagInterval: 10 * time.Minute}, det)
	const clean, flagged = int64(230000001), int64(230000002)
	end := testStart.Add(30 * time.Hour)
	for at := testStart; !at.After(end); at = at.Add(time.Hour) {
		a := trackFix(clean, at)
		f := trackFix(flagged, at.Add(time.Second))
		if at.After(testStart) {
			f.Lat = 61 // the stub needs a previous fix to flag
		}
		if _, err := b.Ingest(ctx, []core.Fix{a, f}, nil, at.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	// Retention is 24 h, so the clean track's fixes before end-24h are gone.
	cut := end.Add(time.Minute - 24*time.Hour)
	b.mu.RLock()
	first, _ := b.replay.tracks[clean].series.First()
	flaggedFirst, _ := b.replay.tracks[flagged].series.First()
	b.mu.RUnlock()
	if first.TS < cut.UnixMilli() {
		t.Fatalf("clean track starts at %s, before the retention cutoff %s", first.Time(), cut)
	}
	if !flaggedFirst.Time().Equal(testStart.Add(time.Second)) {
		t.Fatalf("flagged track starts at %s, want its first fix", flaggedFirst.Time())
	}
	early, err := b.Latest(ctx, worldBBox, testStart.Add(2*time.Hour+30*time.Minute), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(early) != 1 || early[0].Fix.MMSI != flagged {
		t.Fatalf("replay before the cutoff = %+v, want only the flagged track", early)
	}
	late, err := b.Latest(ctx, worldBBox, end.Add(-time.Hour), 0)
	if err != nil || len(late) != 2 {
		t.Fatalf("replay after the cutoff = %d vessels, err %v; want 2", len(late), err)
	}
}

var worldBBox = core.BBox{MinLon: -180, MinLat: -90, MaxLon: 180, MaxLat: 90}
