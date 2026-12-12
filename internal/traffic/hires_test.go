package traffic

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ais-scope/internal/core"
	"ais-scope/internal/detector"
	"ais-scope/internal/detector/scenario"
	"ais-scope/internal/store"
)

func TestHiresRingIsBoundedAndKeepsDetectorFields(t *testing.T) {
	h := newHires()
	for i := 0; i < 1000; i++ {
		f := testFix(60+float64(i)*1e-4, testStart.Add(time.Duration(i)*time.Minute))
		f.SOG, f.COG, f.Heading = core.Ptr(10.0), core.Ptr(90.0), core.Ptr(85.0)
		f.ROT, f.NavStatus, f.RAIM = core.Ptr(-3.5), core.Ptr(1), true
		h.add(f, true)
	}
	tr := h.tracks[230000001]
	if n := tr.fixes.Len(); n < detector.LiveWindowFixes || n > detector.LiveWindowFixes+hiresSlack {
		t.Fatalf("ring holds %d fixes", n)
	}
	if len(tr.extra) != tr.fixes.Len() {
		t.Fatalf("extra columns %d, fixes %d", len(tr.extra), tr.fixes.Len())
	}
	next := testFix(61, testStart.Add(1000*time.Minute))
	w := h.window(next, "test")
	if len(w) != detector.LiveWindowFixes+1 || !w[len(w)-1].EventTS.Equal(next.EventTS) {
		t.Fatalf("window = %d fixes ending %s", len(w), w[len(w)-1].EventTS)
	}
	f := w[len(w)-2]
	if !f.EventTS.Equal(testStart.Add(999*time.Minute)) || *f.SOG != 10 || *f.Heading != 85 ||
		*f.ROT != -3.5 || *f.NavStatus != 1 || !f.RAIM || f.MsgType != 1 || !f.PosAccuracy || f.Source != "test" {
		t.Fatalf("decoded %+v", f)
	}
	if h.fixes != tr.fixes.Len() || h.bytes != tr.footprint() {
		t.Fatalf("accounting: %d fixes, %d bytes; track %d, %d", h.fixes, h.bytes, tr.fixes.Len(), tr.footprint())
	}

	// Out of order and duplicate timestamps keep the columns aligned.
	old := testFix(59, testStart.Add(990*time.Minute+30*time.Second))
	old.NavStatus = core.Ptr(5)
	h.add(old, true)
	dup := testFix(58, testStart.Add(999*time.Minute))
	dup.NavStatus = core.Ptr(7)
	h.add(dup, true)
	w = h.window(next, "test")
	seen := map[int]bool{}
	for _, f := range w[:len(w)-1] {
		if f.NavStatus != nil {
			seen[*f.NavStatus] = true
		}
		if f.Lat == 59 && *f.NavStatus != 5 || f.Lat == 58 && *f.NavStatus != 7 {
			t.Fatalf("misaligned extra columns at %+v", f)
		}
	}
	if !seen[5] || !seen[7] {
		t.Fatalf("inserted fixes missing: %v", seen)
	}

	h.drop(230000001)
	if h.bytes != 0 || h.fixes != 0 {
		t.Fatalf("after drop: %d bytes, %d fixes", h.bytes, h.fixes)
	}
}

// TestHiresMemoryAt5000Vessels measures the ring at the default track cap
// with every ring full. The figure is quoted in the plan doc.
func TestHiresMemoryAt5000Vessels(t *testing.T) {
	h := newHires()
	for v := int64(0); v < DefaultMaxTracks; v++ {
		for i := 0; i < detector.LiveWindowFixes+hiresSlack; i++ {
			f := testFix(60, testStart.Add(time.Duration(i)*time.Minute))
			f.MMSI = 230000000 + v
			f.SOG, f.COG, f.Heading = core.Ptr(10.0), core.Ptr(90.0), core.Ptr(91.0)
			h.add(f, true)
		}
	}
	mb := float64(h.bytes) / (1 << 20)
	t.Logf("high-resolution ring: %d vessels, %d fixes, %.1f MiB (%.0f B per vessel)",
		DefaultMaxTracks, h.fixes, mb, float64(h.bytes)/DefaultMaxTracks)
	if mb > 32 {
		t.Fatalf("ring uses %.1f MiB at %d vessels", mb, DefaultMaxTracks)
	}
}

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "traffic.db"), 100<<20, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// ingestByPoll feeds fixes to the buffer one minute-long poll at a time and
// returns how many findings it emitted.
// ingestByPoll polls once a minute, empty polls included, as the live
// poller does: skipping the empty ones would read as an ingest outage.
func ingestByPoll(t *testing.T, b *Buffer, fixes []core.Fix) int {
	t.Helper()
	emitted := 0
	ctx := context.Background()
	sortFixes(fixes)
	if len(fixes) == 0 {
		return 0
	}
	end := fixes[0].EventTS.Truncate(time.Minute)
	for i := 0; i < len(fixes); {
		end = end.Add(time.Minute)
		j := i
		for j < len(fixes) && fixes[j].EventTS.Before(end) {
			j++
		}
		res, err := b.Ingest(ctx, fixes[i:j], nil, end)
		if err != nil {
			t.Fatal(err)
		}
		emitted += res.Anomalies
		i = j
	}
	return emitted
}

func gapFindings(t *testing.T, b *Buffer) []core.Anomaly {
	t.Helper()
	all, err := b.Anomalies(context.Background(), time.Time{}, time.Time{}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	out := []core.Anomaly{}
	for _, a := range all {
		if strings.HasPrefix(a.Code, "GAP_") {
			out = append(out, a)
		}
	}
	return out
}

// TestBlackoutGapFiresLiveOnce runs the priority-blackout-cover fixture
// through the real buffer: the gap finding is decided five fixes after the
// gap, so it must survive although it does not end on the newest fix (A6),
// be emitted once, and not again after a restart.
func TestBlackoutGapFiresLiveOnce(t *testing.T) {
	fixtures, err := scenario.Load("../detector/testdata/scenarios")
	if err != nil {
		t.Fatal(err)
	}
	var tracks map[int64][]core.Fix
	for _, f := range fixtures {
		if f.Name == "priority-blackout-cover" {
			tracks, _ = f.Tracks()
		}
	}
	if tracks == nil {
		t.Fatal("fixture priority-blackout-cover not found")
	}
	fixes := []core.Fix{}
	for _, track := range tracks {
		fixes = append(fixes, track...)
	}
	sortFixes(fixes)
	// Restart just after the finding, while the gap is still inside the
	// short detector window the reloaded ring gives the dark-gap detector.
	gapEnd := 0
	for i := 1; i < len(fixes); i++ {
		if fixes[i].EventTS.Sub(fixes[i-1].EventTS) > time.Hour {
			gapEnd = i
		}
	}
	head, tail := fixes[:gapEnd+7], fixes[gapEnd+7:gapEnd+12]

	st := openTestStore(t)
	b := New(st, DefaultConfig())
	ingestByPoll(t, b, head)
	gaps := gapFindings(t, b)
	if len(gaps) != 1 || gaps[0].Code != "GAP_DEVIATION" {
		t.Fatalf("gap findings = %+v, want one GAP_DEVIATION", gaps)
	}
	if _, err := b.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}

	reloaded, err := Open(context.Background(), st, DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	if n := ingestByPoll(t, reloaded, tail); n != 0 {
		t.Fatalf("after restart the buffer emitted %d findings again", n)
	}
	if again := gapFindings(t, reloaded); len(again) != 1 {
		t.Fatalf("after restart: %d gap findings, want the original one: %+v", len(again), again)
	}
}

// TestGapAcrossRestartIsIngestOutage: the server is down while the
// blackout-cover vessel is dark, so its gap is our outage, not a blackout
// (finding B8). The reloaded buffer learns the outage from the last
// successful poll stored before the restart.
func TestGapAcrossRestartIsIngestOutage(t *testing.T) {
	fixtures, err := scenario.Load("../detector/testdata/scenarios")
	if err != nil {
		t.Fatal(err)
	}
	fixes := []core.Fix{}
	for _, f := range fixtures {
		if f.Name == "priority-blackout-cover" {
			tracks, _ := f.Tracks()
			for _, track := range tracks {
				fixes = append(fixes, track...)
			}
		}
	}
	sortFixes(fixes)
	gapEnd := 0
	for i := 1; i < len(fixes); i++ {
		if fixes[i].EventTS.Sub(fixes[i-1].EventTS) > time.Hour {
			gapEnd = i
		}
	}
	st := openTestStore(t)
	b := New(st, DefaultConfig())
	ingestByPoll(t, b, fixes[:gapEnd])
	if _, err := b.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Open(context.Background(), st, DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	ingestByPoll(t, reloaded, fixes[gapEnd:])
	if gaps := gapFindings(t, reloaded); len(gaps) != 0 {
		t.Fatalf("a gap across a restart gave %+v", gaps)
	}
}

// pairStub flags SUSPECTED_COLLISION with a related vessel on one fix.
type pairStub struct {
	at      time.Time
	related int64
}

func (d pairStub) Evaluate(fixes []core.Fix) []core.Anomaly {
	last := fixes[len(fixes)-1]
	if last.MMSI == d.related || !last.EventTS.Equal(d.at) {
		return nil
	}
	return []core.Anomaly{{
		MMSI: last.MMSI, RelatedMMSI: d.related, Code: "SUSPECTED_COLLISION",
		DetectorVersion: "stub-v1", StartedAt: last.EventTS.Add(-2 * time.Minute), EndedAt: last.EventTS,
		Severity: 0.9, Confidence: 0.9, Summary: "stub", Evidence: []byte(`{}`),
	}}
}

// TestEvidenceWindowStoresBothVesselsAtFullResolution checks plan step 3:
// a priority finding persists every raw fix from 30 min before it to 30 min
// after it, for both vessels of the pair.
func TestEvidenceWindowStoresBothVesselsAtFullResolution(t *testing.T) {
	const a, rel = int64(230000001), int64(230000002)
	event := testStart.Add(90 * time.Minute)
	st := openTestStore(t)
	b := New(st, Config{}, WithDetector(pairStub{at: event, related: rel}))
	fixes := []core.Fix{}
	for i := 0; i < 180; i++ {
		at := testStart.Add(time.Duration(i) * time.Minute)
		for _, mmsi := range []int64{a, rel} {
			f := testFix(60+float64(i)*1e-3, at)
			f.MMSI = mmsi
			fixes = append(fixes, f)
		}
	}
	ingestByPoll(t, b, fixes)

	// The finding spans event-2m..event, so the window is event-32m..event+30m.
	from, to := event.Add(-32*time.Minute), event.Add(30*time.Minute)
	for _, mmsi := range []int64{a, rel} {
		stored, err := st.Fixes(context.Background(), mmsi, from, to, 1000)
		if err != nil {
			t.Fatal(err)
		}
		if len(stored) != 63 {
			t.Fatalf("vessel %d: %d stored fixes in the evidence window, want 63 (one a minute)", mmsi, len(stored))
		}
		late, err := st.Fixes(context.Background(), mmsi, to.Add(time.Millisecond), testStart.Add(3*time.Hour), 1000)
		if err != nil {
			t.Fatal(err)
		}
		if len(late) > 30 {
			t.Fatalf("vessel %d: %d fixes stored after the window; it must close", mmsi, len(late))
		}
	}
	// The flagged fix keeps its flag code; evidence copies never overwrite it.
	stored, err := st.Fixes(context.Background(), a, event, event, 10)
	if err != nil || len(stored) != 1 || stored[0].FlagCode != "SUSPECTED_COLLISION" {
		t.Fatalf("flagged fix = %+v, err %v", stored, err)
	}
}

// TestAnchorDropUsesVesselClassLive runs the priority-anchor-drop fixture
// through the real buffer. Its metadata arrives once, with the first poll;
// the buffer must remember the vessel's class for the per-vessel detectors,
// emit one ANCHOR_DROP, and restore the class after a restart.
func TestAnchorDropUsesVesselClassLive(t *testing.T) {
	fixtures, err := scenario.Load("../detector/testdata/scenarios")
	if err != nil {
		t.Fatal(err)
	}
	var tracks map[int64][]core.Fix
	var vessels map[int64]core.Vessel
	for _, f := range fixtures {
		if f.Name == "priority-anchor-drop" {
			tracks, vessels = f.Tracks()
		}
	}
	if tracks == nil {
		t.Fatal("fixture priority-anchor-drop not found")
	}
	fixes := []core.Fix{}
	meta := []core.Vessel{}
	for mmsi, track := range tracks {
		fixes = append(fixes, track...)
		meta = append(meta, vessels[mmsi])
	}
	sortFixes(fixes)
	ctx := context.Background()
	st := openTestStore(t)
	b := New(st, DefaultConfig())
	if _, err := b.Ingest(ctx, fixes[:1], meta, fixes[0].EventTS); err != nil {
		t.Fatal(err)
	}
	ingestByPoll(t, b, fixes[1:])
	mmsi := fixes[0].MMSI
	if c := b.hires.class(mmsi); c.LengthM != 120 || c.ShipType == nil || *c.ShipType != 70 {
		t.Fatalf("class = %+v, want 120 m type 70", c)
	}
	all, err := b.Anomalies(ctx, time.Time{}, time.Time{}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	drops := 0
	for _, a := range all {
		if a.Code == detector.AnchorDropCode {
			drops++
		}
	}
	if drops != 1 {
		t.Fatalf("%d ANCHOR_DROP findings, want 1: %+v", drops, all)
	}
	if _, err := b.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Open(ctx, st, DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	if c := reloaded.hires.class(mmsi); c.LengthM != 120 {
		t.Fatalf("class after restart = %+v, want 120 m", c)
	}
}

// TestLateAnchorStatusGivesOneStopFindingLive runs the
// priority-anchor-drop-late-nav fixture through the real buffer. The
// SPEED_DROP decided 5 min after the stop is emitted and persisted first;
// the ANCHOR_DROP that nav status 1 decides 10 min later supersedes it, in
// RAM and on disk.
func TestLateAnchorStatusGivesOneStopFindingLive(t *testing.T) {
	fixtures, err := scenario.Load("../detector/testdata/scenarios")
	if err != nil {
		t.Fatal(err)
	}
	var tracks map[int64][]core.Fix
	var vessels map[int64]core.Vessel
	for _, f := range fixtures {
		if f.Name == "priority-anchor-drop-late-nav" {
			tracks, vessels = f.Tracks()
		}
	}
	if tracks == nil {
		t.Fatal("fixture priority-anchor-drop-late-nav not found")
	}
	fixes := []core.Fix{}
	meta := []core.Vessel{}
	for mmsi, track := range tracks {
		fixes = append(fixes, track...)
		meta = append(meta, vessels[mmsi])
	}
	sortFixes(fixes)
	ctx := context.Background()
	st := openTestStore(t)
	b := New(st, DefaultConfig())
	if _, err := b.Ingest(ctx, fixes[:1], meta, fixes[0].EventTS); err != nil {
		t.Fatal(err)
	}
	stopCodes := func(all []core.Anomaly) []string {
		codes := []string{}
		for _, a := range all {
			if a.Code == "SPEED_DROP" || a.Code == detector.AnchorDropCode {
				codes = append(codes, a.Code)
			}
		}
		return codes
	}
	// Up to the late nav status, the stop is a persisted SPEED_DROP.
	navAt := len(fixes)
	for i, f := range fixes {
		if f.NavStatus != nil && *f.NavStatus == 1 {
			navAt = i
			break
		}
	}
	ingestByPoll(t, b, fixes[1:navAt])
	early, err := st.Anomalies(ctx, time.Time{}, time.Time{}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if codes := stopCodes(early); len(codes) != 1 || codes[0] != "SPEED_DROP" {
		t.Fatalf("stored before nav status 1 = %v, want [SPEED_DROP]", codes)
	}
	ingestByPoll(t, b, fixes[navAt:])
	all, err := b.Anomalies(ctx, time.Time{}, time.Time{}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if codes := stopCodes(all); len(codes) != 1 || codes[0] != detector.AnchorDropCode {
		t.Fatalf("stop findings = %v, want [ANCHOR_DROP]", codes)
	}
	if _, err := b.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	stored, err := st.Anomalies(ctx, time.Time{}, time.Time{}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if codes := stopCodes(stored); len(codes) != 1 || codes[0] != detector.AnchorDropCode {
		t.Fatalf("stored stop findings = %v, want [ANCHOR_DROP]", codes)
	}
	// The position row that carried the retracted SPEED_DROP flag is
	// relabelled too, so no stored flag names a finding that is gone.
	flags := map[string]int{}
	if _, err := st.EachTrack(ctx, 1<<20, func(_ int64, fx []core.Fix) error {
		for _, f := range fx {
			if f.FlagCode != "" {
				flags[f.FlagCode]++
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if flags["SPEED_DROP"] != 0 || flags[detector.AnchorDropCode] == 0 {
		t.Fatalf("stored flag codes = %v, want ANCHOR_DROP and no SPEED_DROP", flags)
	}
}

// TestReseedSkipsSpoofedHeadings restarts the buffer on a track whose middle
// hour was captured by a spoofing sink with a 60° crab angle. Live, those
// fixes never reach the heading-offset statistic (liveFindingsLocked); after
// a restart the reseeded ring must leave them out too, or the sideslip
// baseline learns the spoofer's heading.
func TestReseedSkipsSpoofedHeadings(t *testing.T) {
	const perMin = 0.005535 // 10 kn eastbound at 59.9 N, in degrees of longitude
	fixes := []core.Fix{}
	for i := 0; i < 180; i++ {
		at := testStart.Add(time.Duration(i) * time.Minute)
		f := core.Fix{MMSI: 230000001, EventTS: at, ReceivedAt: at.Add(time.Second),
			Lat: 59.9, Lon: 25 + float64(i)*perMin, PosAccuracy: true, MsgType: 1, Source: "test",
			SOG: core.Ptr(10.0), COG: core.Ptr(90.0), Heading: core.Ptr(90.0), NavStatus: core.Ptr(0)}
		if i >= 60 && i < 120 {
			// Captured by the inland sink, ~450 km east, with a bogus heading.
			f.Lat, f.Lon, f.Heading = 57.68, 32.53, core.Ptr(30.0)
		}
		fixes = append(fixes, f)
	}
	st := openTestStore(t)
	if _, err := st.UpsertFixes(context.Background(), fixes); err != nil {
		t.Fatal(err)
	}
	b := New(st, DefaultConfig())
	if err := b.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	base := b.hires.baseline(230000001, fixes[len(fixes)-1].EventTS)
	if base.Samples == 0 {
		t.Fatal("reseeded ring has no heading samples")
	}
	if base.MeanDeg > 1 || base.MeanDeg < -1 || base.StdDeg > 1 {
		t.Fatalf("baseline mean %.1f°, std %.1f° over %d samples; spoofed headings were counted",
			base.MeanDeg, base.StdDeg, base.Samples)
	}
}

// TestSupersedeClearsRetractedFlagState steps the late-nav fixture one fix
// at a time. Once the ANCHOR_DROP has retracted the SPEED_DROP, no RAM flag
// state may still name SPEED_DROP, so later fixes cannot carry or reopen it.
func TestSupersedeClearsRetractedFlagState(t *testing.T) {
	fixtures, err := scenario.Load("../detector/testdata/scenarios")
	if err != nil {
		t.Fatal(err)
	}
	var tracks map[int64][]core.Fix
	var vessels map[int64]core.Vessel
	for _, f := range fixtures {
		if f.Name == "priority-anchor-drop-late-nav" {
			tracks, vessels = f.Tracks()
		}
	}
	if tracks == nil {
		t.Fatal("fixture priority-anchor-drop-late-nav not found")
	}
	fixes := []core.Fix{}
	meta := []core.Vessel{}
	for mmsi, track := range tracks {
		fixes = append(fixes, track...)
		meta = append(meta, vessels[mmsi])
	}
	sortFixes(fixes)
	ctx := context.Background()
	b := New(openTestStore(t), DefaultConfig())
	if _, err := b.Ingest(ctx, fixes[:1], meta, fixes[0].EventTS); err != nil {
		t.Fatal(err)
	}
	sawSpeed, superseded := false, false
	for _, f := range fixes[1:] {
		ingestByPoll(t, b, []core.Fix{f})
		b.mu.Lock()
		pending, saved, id := b.pendingCode[f.MMSI], b.savedCode[f.MMSI], b.currentIncident[f.MMSI]
		b.mu.Unlock()
		if pending == "SPEED_DROP" {
			sawSpeed = true
		}
		if pending == detector.AnchorDropCode {
			superseded = true
		}
		if superseded && (pending == "SPEED_DROP" || saved == "SPEED_DROP") {
			t.Fatalf("at %s: pending=%q saved=%q incident=%d still name the retracted SPEED_DROP",
				f.EventTS, pending, saved, id)
		}
	}
	if !sawSpeed || !superseded {
		t.Fatalf("fixture did not exercise the supersede (speed=%v anchor=%v)", sawSpeed, superseded)
	}
}
