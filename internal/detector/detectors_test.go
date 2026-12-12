package detector

import (
	"math"
	"testing"
	"time"

	"ais-scope/internal/core"
)

func withMMSI(mmsi int64) func(*core.Fix) {
	return func(f *core.Fix) { f.MMSI = mmsi }
}

func withCOG(v float64) func(*core.Fix) {
	return func(f *core.Fix) { f.COG = core.Ptr(v) }
}

func withHDG(v float64) func(*core.Fix) {
	return func(f *core.Fix) { f.Heading = core.Ptr(v) }
}

func withROT(v float64) func(*core.Fix) {
	return func(f *core.Fix) { f.ROT = core.Ptr(v) }
}

func withNavStatus(v int) func(*core.Fix) {
	return func(f *core.Fix) { f.NavStatus = core.Ptr(v) }
}

func codes(found []core.Anomaly) []string {
	out := []string{}
	for _, a := range found {
		out = append(out, a.Code)
	}
	return out
}

func wantCode(t *testing.T, found []core.Anomaly, code string) core.Anomaly {
	t.Helper()
	for _, a := range found {
		if a.Code == code {
			return a
		}
	}
	t.Fatalf("got %v, want %s", codes(found), code)
	return core.Anomaly{}
}

func trackMovingEast(count int, stepS float64, startS float64, lat, lon, sog, cog float64, opts ...func(*core.Fix)) []core.Fix {
	out := []core.Fix{}
	stepLon := sog * 0.514444 * stepS / 111320 / math.Cos(lat*math.Pi/180)
	for i := 0; i < count; i++ {
		seconds := startS + float64(i)*stepS
		longitude := lon + float64(i)*stepLon
		out = append(out, fix(seconds, lat, longitude, append([]func(*core.Fix){withSOG(sog), withCOG(cog), withHDG(cog)}, opts...)...))
	}
	return out
}

func TestDarkGapProjectionDeviationIsFlagged(t *testing.T) {
	tr := trackMovingEast(5, 30, 0, 59, 20, 12, 90)
	tr = append(tr, trackMovingEast(5, 30, 4*3600, 59.5, 20.2, 10, 0)...)
	dets := NewDarkGap(DefaultDarkGapConfig()).Evaluate(tr)
	a := wantCode(t, dets, "GAP_PROJECTION_DEVIATION")
	ev := evidence(t, a)
	if ev["projection_error_km"].(float64) < 20 {
		t.Fatalf("projection error too small: %v", ev)
	}
	if ev["coverage_ok"] != true || a.Confidence < 0.5 {
		t.Fatalf("covered gap should keep confidence: %+v / %v", a, ev)
	}
	if a.Summary == "" {
		t.Fatal("summary must be human readable")
	}
}

func TestDarkGapInUncoveredAreaIsDowngraded(t *testing.T) {
	tr := trackMovingEast(5, 30, 0, 59, 20, 12, 90)
	tr = append(tr, trackMovingEast(5, 30, 4*3600, 59.5, 20.2, 10, 0)...)
	dets := NewDarkGap(DefaultDarkGapConfig()).EvaluateWith(tr, Uncovered, NoPort)
	a := wantCode(t, dets, "GAP_UNCOVERED")
	if a.Severity > 0.3 {
		t.Fatalf("uncovered gap severity = %.2f, want <= 0.3", a.Severity)
	}
}

func TestDarkGapAtBerthIsSuppressed(t *testing.T) {
	tr := trackMovingEast(5, 30, 0, 59, 20, 12, 90)
	tr = append(tr, trackMovingEast(5, 30, 4*3600, 59, 20.2, 1, 90)...)
	port := func(lat, lon float64, at time.Time) bool { return at.After(t0.Add(time.Hour)) }
	dets := NewDarkGap(DefaultDarkGapConfig()).EvaluateWith(tr, Covered, port)
	a := wantCode(t, dets, "GAP_AT_BERTH")
	if a.Severity > 0.3 {
		t.Fatalf("berth gap severity = %.2f, want low", a.Severity)
	}
}

func TestDarkGapWithNormalIntervalIsNotFlagged(t *testing.T) {
	tr := trackMovingEast(10, 30, 0, 59, 20, 12, 90)
	if dets := NewDarkGap(DefaultDarkGapConfig()).Evaluate(tr); len(dets) != 0 {
		t.Fatalf("ordinary reporting produced %v", codes(dets))
	}
}

func TestDarkGapProjectionDeviationNeedsSpeedDelta(t *testing.T) {
	// The reappearance is far from the eastbound projection, but the implied
	// average speed is within 1.5 kn of the pre-gap median SOG.
	tr := trackMovingEast(5, 30, 0, 59, 20, 12, 90)
	tr = append(tr, trackMovingEast(5, 30, 4*3600, 58.2, 20.2, 12, 90)...)
	dets := NewDarkGap(DefaultDarkGapConfig()).Evaluate(tr)
	if len(dets) != 0 {
		t.Fatalf("small speed delta should not be flagged: %+v", dets)
	}
}

func TestDarkGapImpliedTeleportSpeedBecomesTeleport(t *testing.T) {
	tr := trackMovingEast(5, 30, 0, 59, 20, 12, 90)
	tr = append(tr, trackMovingEast(5, 30, 4*3600, 59, 27, 12, 90)...)
	dets := NewDarkGap(DefaultDarkGapConfig()).Evaluate(tr)
	a := wantCode(t, dets, "TELEPORT")
	ev := evidence(t, a)
	if ev["implied_speed_kn"].(float64) <= 50 {
		t.Fatalf("teleport should require > 50 kn: %v", ev)
	}
	if ev["teleport_from_gap"] != true || a.DetectorVersion != DarkGapVersion {
		t.Fatalf("teleport provenance missing: %+v / %v", a, ev)
	}
	if math.Abs(ev["required_speed_delta_kn"].(float64)) <= 1.5 {
		t.Fatalf("speed delta missing from evidence: %v", ev)
	}
	if a.Severity < 0.95 {
		t.Fatalf("teleport severity = %.2f, want 0.95", a.Severity)
	}
}

func TestSpeedDropIsFlagged(t *testing.T) {
	tr := append(trackMovingEast(5, 30, 0, 59, 20, 16, 90),
		trackMovingEast(5, 30, 150, 59, 20.022, 2, 90)...)
	dets := NewSpeedChange(DefaultSpeedChangeConfig()).Evaluate(tr)
	a := wantCode(t, dets, "SPEED_DROP")
	if a.Severity < 0.3 || a.Confidence < 0.6 {
		t.Fatalf("speed drop = %+v", a)
	}
	if evidence(t, a)["corroborated"] != true {
		t.Fatalf("track should corroborate the drop: %v", evidence(t, a))
	}
}

func TestSpeedSpikeIsFlagged(t *testing.T) {
	tr := append(trackMovingEast(5, 30, 0, 59, 20, 3, 90),
		trackMovingEast(5, 30, 150, 59, 20.001, 16, 90)...)
	wantCode(t, NewSpeedChange(DefaultSpeedChangeConfig()).Evaluate(tr), "SPEED_SPIKE")
}

func TestUncorroboratedSpeedChangeIsDowngraded(t *testing.T) {
	tr := append(trackMovingEast(5, 30, 0, 59, 20, 16, 90),
		trackMovingEast(5, 30, 150, 59, 20.045, 16, 90, withSOG(2))...)
	a := wantCode(t, NewSpeedChange(DefaultSpeedChangeConfig()).Evaluate(tr), "SPEED_INCONSISTENT_WITH_TRACK")
	if a.Severity > 0.35 {
		t.Fatalf("uncorroborated severity = %.2f, want <= 0.35", a.Severity)
	}
}

func TestSpeedChangeDuringTurnIsNotFlagged(t *testing.T) {
	tr := append(trackMovingEast(5, 30, 0, 59, 20, 16, 90),
		trackMovingEast(5, 30, 150, 59, 20.022, 2, 90, withROT(25))...)
	if dets := NewSpeedChange(DefaultSpeedChangeConfig()).Evaluate(tr); len(dets) != 0 {
		t.Fatalf("turn produced %v", codes(dets))
	}
}

func TestSteadySpeedIsNotFlagged(t *testing.T) {
	tr := trackMovingEast(12, 30, 0, 59, 20, 12, 90)
	if dets := NewSpeedChange(DefaultSpeedChangeConfig()).Evaluate(tr); len(dets) != 0 {
		t.Fatalf("steady speed produced %v", codes(dets))
	}
}

func TestSustainedSideslipIsFlagged(t *testing.T) {
	tr := dragTrack(20, 30, 20, 38)
	dets := NewSideslip(DefaultSideslipConfig()).Evaluate(tr)
	if len(dets) != 1 {
		t.Fatalf("one drag gave %v, want one SIDESLIP", codes(dets))
	}
	a := wantCode(t, dets, "SIDESLIP")
	ev := evidence(t, a)
	if math.Abs(ev["median_crab_deg"].(float64)-38) > 1 {
		t.Fatalf("crab = %v, want ~38", ev["median_crab_deg"])
	}
	if !DecidedLate(a) {
		t.Fatal("a drag episode is decided after its last diverging fix")
	}
}

// dragTrack is an eastbound track at 10 kn, one fix a minute: before
// minutes on a normal heading, drag minutes with the heading crabDeg off
// the course, then after minutes on a normal heading again.
func dragTrack(before, drag, after int, crabDeg float64) []core.Fix {
	tr := trackMovingEast(before, 60, 0, 59, 20, 10, 90)
	last := tr[len(tr)-1]
	tr = append(tr, trackMovingEast(drag, 60, float64(before)*60, 59, last.Lon+0.0093, 10, 90, withHDG(90-crabDeg))...)
	last = tr[len(tr)-1]
	return append(tr, trackMovingEast(after, 60, float64(before+drag)*60, 59, last.Lon+0.0093, 10, 90)...)
}

func TestSideslipOneFindingPerEpisode(t *testing.T) {
	d := NewSideslip(DefaultSideslipConfig())
	short := wantCode(t, d.Evaluate(dragTrack(20, 30, 20, 30)), "SIDESLIP")
	long := wantCode(t, d.Evaluate(dragTrack(20, 75, 20, 30)), "SIDESLIP")
	if long.Severity <= short.Severity {
		t.Fatalf("75 min drag severity %.2f not above 30 min drag %.2f", long.Severity, short.Severity)
	}

	// A drag longer than MaxEpisode is reported once while it still runs,
	// and the live path (a sliding ring) decides the same single finding.
	tr := dragTrack(20, 150, 20, 30)
	full := d.Evaluate(tr)
	if len(full) != 1 || evidence(t, full[0])["ongoing"] != true {
		t.Fatalf("150 min drag gave %v, want one ongoing SIDESLIP", codes(full))
	}
	seen := map[[2]int64]bool{}
	live := []core.Anomaly{}
	for i := range tr {
		from := max(0, i+1-LiveWindowFixes)
		for _, a := range d.EvaluateWithBaseline(tr[from:i+1], HeadingBaseline{}) {
			key := [2]int64{a.StartedAt.Unix(), a.EndedAt.Unix()}
			if !seen[key] {
				seen[key] = true
				live = append(live, a)
			}
		}
	}
	if len(live) != 1 || !live[0].StartedAt.Equal(full[0].StartedAt) || !live[0].EndedAt.Equal(full[0].EndedAt) {
		t.Fatalf("live gave %v, full %v", live, full)
	}
}

func TestSideslipNeedsOnset(t *testing.T) {
	// Offset from the first fix: a compass error the baseline has not
	// learnt yet, not a drag.
	tr := trackMovingEast(120, 60, 0, 59, 20, 10, 90, withHDG(55))
	if dets := NewSideslip(DefaultSideslipConfig()).Evaluate(tr); hasCode(dets, "SIDESLIP") {
		t.Fatalf("offset from first sight produced %v", codes(dets))
	}
}

func TestConstantHeadingBiasIsSensorNotice(t *testing.T) {
	tr := trackMovingEast(480, 60, 0, 59, 20, 10, 122, withHDG(90))
	dets := NewSideslip(DefaultSideslipConfig()).Evaluate(tr)
	a := wantCode(t, dets, "HEADING_OFFSET_PERSISTENT")
	if a.Severity >= 0.5 {
		t.Fatalf("persistent bias severity = %.2f, want low", a.Severity)
	}
}

func TestHeadingOffsetNeedsUnderwayVessel(t *testing.T) {
	// Anchored vessels drift sideways at well under a knot; that is not a
	// compass error or a manipulated heading.
	drifting := trackMovingEast(480, 60, 0, 59, 20, 0.5, 122, withHDG(90))
	if dets := NewSideslip(DefaultSideslipConfig()).Evaluate(drifting); len(dets) != 0 {
		t.Fatalf("anchored drift produced %v", codes(dets))
	}
	anchored := trackMovingEast(480, 60, 0, 59, 20, 10, 122, withHDG(90), withNavStatus(1))
	if dets := NewSideslip(DefaultSideslipConfig()).Evaluate(anchored); len(dets) != 0 {
		t.Fatalf("anchored vessel produced %v", codes(dets))
	}
	// A stale single status must not hide a genuine underway finding.
	stale := anchored
	stale[0].NavStatus = nil
	for i := 1; i < len(stale); i++ {
		stale[i].NavStatus = core.Ptr(0)
	}
	stale[10].NavStatus = core.Ptr(1)
	wantCode(t, NewSideslip(DefaultSideslipConfig()).Evaluate(stale), "HEADING_OFFSET_PERSISTENT")
}

func TestTurnIsNotSideslip(t *testing.T) {
	tr := []core.Fix{}
	for i := 0; i < 20; i++ {
		cog := 90 + float64(i)
		tr = append(tr, fix(float64(i)*30, 59, 20+float64(i)*0.002,
			withSOG(10), withCOG(cog), withHDG(90), withROT(2)))
	}
	if dets := NewSideslip(DefaultSideslipConfig()).Evaluate(tr); len(dets) != 0 {
		t.Fatalf("turn produced %v", codes(dets))
	}
}

func TestMotionSpeedMismatchIsFlagged(t *testing.T) {
	tr := trackMovingEast(10, 30, 0, 59, 20, 10, 90, withSOG(2))
	a := wantCode(t, NewMotionInconsistent(DefaultMotionConfig()).Evaluate(tr), "MOTION_SPEED_MISMATCH")
	if evidence(t, a)["speed_error_kn"].(float64) < 3 {
		t.Fatalf("speed error too small: %v", evidence(t, a))
	}
}

func TestMotionDirectionMismatchIsFlagged(t *testing.T) {
	tr := []core.Fix{}
	for i := 0; i < 10; i++ {
		tr = append(tr, fix(float64(i)*30, 59+float64(i)*0.001, 20,
			withSOG(8), withCOG(90)))
	}
	wantCode(t, NewMotionInconsistent(DefaultMotionConfig()).Evaluate(tr), "MOTION_DIRECTION_MISMATCH")
}

func TestMotionOnNormalTrackIsNotFlagged(t *testing.T) {
	tr := trackMovingEast(10, 30, 0, 59, 20, 10, 90)
	if dets := NewMotionInconsistent(DefaultMotionConfig()).Evaluate(tr); len(dets) != 0 {
		t.Fatalf("normal track produced %v", codes(dets))
	}
}

func TestMotionAcrossGapIsNotFlagged(t *testing.T) {
	tr := trackMovingEast(5, 30, 0, 59, 20, 10, 90)
	tr = append(tr, trackMovingEast(5, 30, 600, 59, 20.1, 10, 90)...)
	if dets := NewMotionInconsistent(DefaultMotionConfig()).Evaluate(tr); len(dets) != 0 {
		t.Fatalf("gapped track produced %v", codes(dets))
	}
}

func squareIsland() Polygon {
	return Polygon{{20, 59}, {21, 59}, {21, 60}, {20, 60}}
}

func TestLandCrossingIsFlagged(t *testing.T) {
	tr := []core.Fix{
		fix(0, 59.5, 20.5),
		fix(30, 59.5002, 20.5),
		fix(60, 59.5004, 20.5),
	}
	dets := NewLand(DefaultLandConfig(), PolygonMask{squareIsland()}).Evaluate(tr)
	a := wantCode(t, dets, "LAND_CROSSING")
	if a.Severity < 0.5 {
		t.Fatalf("land severity = %.2f", a.Severity)
	}
}

func TestSingleLandFixIsDowngraded(t *testing.T) {
	tr := []core.Fix{fix(0, 59.5, 20.5)}
	a := wantCode(t, NewLand(DefaultLandConfig(), PolygonMask{squareIsland()}).Evaluate(tr), "POSITION_OUTLIER")
	if a.Severity > 0.3 {
		t.Fatalf("single fix severity = %.2f, want low", a.Severity)
	}
}

func TestLandWithoutMaskIsQuiet(t *testing.T) {
	tr := []core.Fix{fix(0, 59.5, 20.5), fix(30, 59.5, 20.5)}
	if dets := NewLand(DefaultLandConfig()).Evaluate(tr); len(dets) != 0 {
		t.Fatalf("maskless detector produced %v", codes(dets))
	}
}

func TestSimultaneousPositionsAreFlagged(t *testing.T) {
	tr := []core.Fix{
		fix(0, 59, 24), fix(30, 59.001, 24.001),
		fix(60, 40, -3), fix(90, 40.001, -3.001),
	}
	a := wantCode(t, NewIdentity(DefaultIdentityConfig()).Evaluate(tr), "MMSI_SIMULTANEOUS_POSITIONS")
	if a.Severity < 0.8 || len(evidence(t, a)["alternating_times"].([]any)) != 4 {
		t.Fatalf("simultaneous finding = %+v", a)
	}
}

func TestStaticIdentityChecks(t *testing.T) {
	previous := core.Vessel{MMSI: 230000001, IMO: core.Ptr(int64(9074729)), Flag: "FI",
		ShipType: core.Ptr(70), LengthM: core.Ptr(100.0), BeamM: core.Ptr(20.0),
		Name: "ONE", CallSign: "ABC", UpdatedAt: t0}
	current := previous
	current.IMO = core.Ptr(int64(9074720))
	current.Flag = "SE"
	current.LengthM = core.Ptr(150.0)
	current.ShipType = core.Ptr(80)
	current.Name = "TWO"
	current.UpdatedAt = t0.Add(30 * time.Minute)
	dets := NewIdentity(DefaultIdentityConfig()).EvaluateVessel(previous, current)
	want := []string{"IMO_INVALID", "MID_MISMATCH", "DIMENSIONS_CHANGED", "TYPE_CHANGED", "IDENTITY_CHANGED"}
	got := codes(dets)
	if len(got) != len(want) {
		t.Fatalf("static checks = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("static checks = %v, want %v", got, want)
		}
	}
}

func TestIMOConflictAcrossVessels(t *testing.T) {
	vessels := map[int64]core.Vessel{
		230000001: {MMSI: 230000001, IMO: core.Ptr(int64(9074729)), UpdatedAt: t0},
		230000002: {MMSI: 230000002, IMO: core.Ptr(int64(9074729)), UpdatedAt: t0},
	}
	tracks := map[int64][]core.Fix{
		230000001: {fix(0, 59, 24, withMMSI(230000001))},
		230000002: {fix(30, 40, -3, withMMSI(230000002))},
	}
	dets := NewIdentity(DefaultIdentityConfig()).EvaluateFleet(tracks, vessels)
	a := wantCode(t, dets, "IMO_CONFLICT")
	if a.RelatedMMSI != 230000002 || a.MMSI != 230000001 {
		t.Fatalf("pair ordering = %d/%d", a.MMSI, a.RelatedMMSI)
	}
}

func teleportEvent(mmsi int64, offsetS float64, fromLat, fromLon, toLat, toLon float64) TeleportEvent {
	return TeleportEvent{
		MMSI: mmsi, StartedAt: t0.Add(time.Duration(offsetS) * time.Second),
		EndedAt: t0.Add(time.Duration(offsetS+10) * time.Second),
		FromLat: fromLat, FromLon: fromLon, ToLat: toLat, ToLon: toLon, Severity: 0.8,
	}
}

func TestCorrelatedJumpsNeedThreeVessels(t *testing.T) {
	d := NewCorrelatedJumps(DefaultCorrelatedJumpsConfig())
	events := []TeleportEvent{
		teleportEvent(1, 0, 59, 24, 59.1, 24.0),
		teleportEvent(2, 60, 59.0001, 24.0001, 59.1001, 24.0001),
		teleportEvent(3, 120, 59.0002, 24.0002, 59.1002, 24.0002),
	}
	dets := d.Evaluate(events)
	a := wantCode(t, dets, "CORRELATED_POSITION_JUMPS")
	if a.Severity < 0.85 || evidence(t, a)["vessel_count"] != float64(3) {
		t.Fatalf("cluster finding = %+v", a)
	}
	if len(d.Evaluate(events[:2])) != 0 {
		t.Fatal("two vessels must not form a cluster")
	}
}

func TestCorrelatedJumpsFromTeleportAnomalies(t *testing.T) {
	anomalies := []core.Anomaly{}
	for i, mmsi := range []int64{1, 2, 3} {
		tr := []core.Fix{
			fix(0, 59, 24, withMMSI(mmsi)),
			fix(10, 59.1, 24.001, withMMSI(mmsi)),
		}
		tr[0].EventTS = t0.Add(time.Duration(i) * time.Second)
		tr[1].EventTS = t0.Add(time.Duration(i+10) * time.Second)
		anomalies = append(anomalies, NewTeleport(DefaultTeleportConfig()).Evaluate(tr)...)
	}
	dets := NewCorrelatedJumps(DefaultCorrelatedJumpsConfig()).EvaluateAnomalies(anomalies)
	wantCode(t, dets, "CORRELATED_POSITION_JUMPS")
}

func closePair() ([]core.Fix, []core.Fix) {
	a := []core.Fix{
		fix(0, 59.0000, 20.0000, withMMSI(230000001), withSOG(12), withCOG(90), withHDG(90)),
		fix(60, 59.0000, 20.0065, withMMSI(230000001), withSOG(12), withCOG(90), withHDG(90)),
		fix(120, 59.0000, 20.0066, withMMSI(230000001), withSOG(1), withCOG(90), withHDG(90)),
	}
	b := []core.Fix{
		fix(0, 59.0008, 20.0128, withMMSI(230000002), withSOG(11), withCOG(250), withHDG(250)),
		fix(60, 59.0008, 20.0068, withMMSI(230000002), withSOG(9), withCOG(250), withHDG(250)),
		fix(120, 59.0008, 20.0025, withMMSI(230000002), withSOG(8), withCOG(300), withHDG(300)),
	}
	return a, b
}

func TestSuspectedCollisionPairIsSymmetric(t *testing.T) {
	a, b := closePair()
	d := NewSuspectedCollision(DefaultCollisionConfig())
	for _, pair := range [][2][]core.Fix{{a, b}, {b, a}} {
		dets := d.EvaluatePair(pair[0], pair[1], Covered, NoPort)
		x := wantCode(t, dets, "SUSPECTED_COLLISION")
		if x.MMSI != 230000001 || x.RelatedMMSI != 230000002 {
			t.Fatalf("pair ordering = %d/%d", x.MMSI, x.RelatedMMSI)
		}
		if x.Severity < 0.6 || x.Confidence > 0.9 {
			t.Fatalf("collision finding = %+v", x)
		}
		ev := evidence(t, x)
		if ev["cpa_m"] == nil || ev["both_tracks"] == nil {
			t.Fatalf("collision evidence = %v", ev)
		}
	}
}

// A vessel that sheds its speed and comes alongside a stopped one closes the
// last minute at about 1 kn: a controlled approach, not a collision, even
// though its speed drop near CPA is the usual trigger.
func TestCollisionSuppressesControlledAlongsideApproach(t *testing.T) {
	a := []core.Fix{
		fix(0, 59.0000, 20.0000, withMMSI(230000001), withSOG(8), withCOG(90), withHDG(90)),
		fix(60, 59.0000, 20.0040, withMMSI(230000001), withSOG(5), withCOG(90), withHDG(90)),
		fix(120, 59.0000, 20.0045, withMMSI(230000001), withSOG(1), withCOG(90), withHDG(90)),
		fix(180, 59.0000, 20.0045, withMMSI(230000001), withSOG(0), withCOG(90), withHDG(90)),
	}
	b := []core.Fix{
		fix(0, 59.0000, 20.0050, withMMSI(230000002), withSOG(0), withCOG(90), withHDG(90)),
		fix(60, 59.0000, 20.0050, withMMSI(230000002), withSOG(0), withCOG(90), withHDG(90)),
		fix(120, 59.0000, 20.0050, withMMSI(230000002), withSOG(0), withCOG(90), withHDG(90)),
		fix(180, 59.0000, 20.0050, withMMSI(230000002), withSOG(0), withCOG(90), withHDG(90)),
	}
	if dets := NewSuspectedCollision(DefaultCollisionConfig()).EvaluatePair(a, b, Covered, NoPort); len(dets) != 0 {
		t.Fatalf("controlled approach produced %v", codes(dets))
	}
	// Only the approach gate suppresses it.
	loose := DefaultCollisionConfig()
	loose.MinApproachClosingKn = 0.01
	wantCode(t, NewSuspectedCollision(loose).EvaluatePair(a, b, Covered, NoPort), "SUSPECTED_COLLISION")
	// The same stop after closing the last minute at 7 kn is kept.
	a[1].Lon, a[1].SOG, a[2].SOG = 20.0010, core.Ptr(7.0), core.Ptr(7.0)
	dets := NewSuspectedCollision(DefaultCollisionConfig()).EvaluatePair(a, b, Covered, NoPort)
	x := wantCode(t, dets, "SUSPECTED_COLLISION")
	if kn, _ := evidence(t, x)["approach_closing_kn"].(float64); kn < 3 {
		t.Fatalf("approach_closing_kn = %v, want >= 3", evidence(t, x)["approach_closing_kn"])
	}
}

func TestClosePassWithoutKinematicsIsNotFlagged(t *testing.T) {
	a, b := closePair()
	for i := range a {
		a[i].SOG = core.Ptr(10.0)
		a[i].COG = core.Ptr(90.0)
		a[i].Heading = core.Ptr(90.0)
	}
	for i := range b {
		b[i].SOG = core.Ptr(10.0)
		b[i].COG = core.Ptr(270.0)
		b[i].Heading = core.Ptr(270.0)
	}
	if dets := NewSuspectedCollision(DefaultCollisionConfig()).EvaluatePair(a, b, Covered, NoPort); len(dets) != 0 {
		t.Fatalf("benign pass produced %v", codes(dets))
	}
}

func TestCollisionNeedsMovingVessel(t *testing.T) {
	a, b := closePair()
	for i := range a {
		a[i].SOG = core.Ptr(0.2)
	}
	for i := range b {
		b[i].SOG = core.Ptr(0.2)
	}
	if dets := NewSuspectedCollision(DefaultCollisionConfig()).EvaluatePair(a, b, Covered, NoPort); len(dets) != 0 {
		t.Fatalf("stationary pair produced %v", codes(dets))
	}
}

func TestCollisionAcceptsDirectionChangeAlone(t *testing.T) {
	a, b := closePair()
	for i := range a {
		a[i].SOG = core.Ptr(10.0)
		a[i].COG = core.Ptr(90.0)
		a[i].Heading = core.Ptr(90.0)
	}
	for i := range b {
		b[i].SOG = core.Ptr(10.0)
		b[i].Heading = core.Ptr(*b[i].COG)
	}
	dets := NewSuspectedCollision(DefaultCollisionConfig()).EvaluatePair(a, b, Covered, NoPort)
	wantCode(t, dets, "SUSPECTED_COLLISION")
	ev := evidence(t, dets[0])
	if ev["significant_change"] != true {
		t.Fatalf("evidence missing significant change: %v", ev)
	}
}

func TestCollisionAcceptsSideslipChangeAlone(t *testing.T) {
	a, b := closePair()
	for i := range a {
		a[i].SOG = core.Ptr(10.0)
		a[i].COG = core.Ptr(90.0)
	}
	a[0].Heading = core.Ptr(130.0)
	a[1].Heading = core.Ptr(130.0)
	a[2].Heading = core.Ptr(90.0)
	for i := range b {
		b[i].SOG = core.Ptr(10.0)
		b[i].COG = core.Ptr(270.0)
		b[i].Heading = core.Ptr(270.0)
	}
	dets := NewSuspectedCollision(DefaultCollisionConfig()).EvaluatePair(a, b, Covered, NoPort)
	wantCode(t, dets, "SUSPECTED_COLLISION")
	if got := evidence(t, dets[0])["sideslip_change_deg"]; got == nil {
		t.Fatal("evidence missing sideslip change")
	}
}

func TestCollisionRejectsStaleMovingTrack(t *testing.T) {
	a, b := closePair()
	for i := range b {
		b[i].EventTS = b[i].EventTS.Add(-40 * time.Minute)
	}
	if dets := NewSuspectedCollision(DefaultCollisionConfig()).EvaluatePair(a, b, Covered, NoPort); len(dets) != 0 {
		t.Fatalf("stale moving track produced %v", codes(dets))
	}
	// A stale stationary track still cannot produce a finding when none of its
	// fixes fall in the pair window.
	for i := range b {
		b[i].SOG = core.Ptr(0.2)
		b[i].COG = core.Ptr(270.0)
		b[i].Heading = core.Ptr(270.0)
	}
	if dets := NewSuspectedCollision(DefaultCollisionConfig()).EvaluatePair(a, b, Covered, NoPort); len(dets) != 0 {
		t.Fatalf("stale stationary track produced %v", codes(dets))
	}
}

func TestCollisionAtBerthIsSuppressed(t *testing.T) {
	a, b := closePair()
	if dets := NewSuspectedCollision(DefaultCollisionConfig()).EvaluatePair(a, b, Covered, InPort); len(dets) != 0 {
		t.Fatalf("berth produced %v", codes(dets))
	}
}

func TestBatchPortInjectionSuppressesCollision(t *testing.T) {
	a, b := closePair()
	tracks := map[int64][]core.Fix{
		a[0].MMSI: a,
		b[0].MMSI: b,
	}
	for _, got := range NewDefaultBatch().WithPort(InPort).Evaluate(tracks, nil) {
		if got.Code == "SUSPECTED_COLLISION" {
			t.Fatalf("batch ignored injected port mask: %v", got)
		}
	}
	wantCode(t, NewDefaultBatch().Evaluate(tracks, nil), "SUSPECTED_COLLISION")
}

func TestBatchExcludesServiceCraftCollisionInHarbourApproach(t *testing.T) {
	a, b := closePair()
	tracks := map[int64][]core.Fix{a[0].MMSI: a, b[0].MMSI: b}
	approach := func(lat, lon float64, at time.Time) float64 { return 10000 }
	pilot := map[int64]core.Vessel{b[0].MMSI: {MMSI: b[0].MMSI, ShipType: core.Ptr(50)}}
	for _, got := range NewDefaultBatch().WithHarbour(approach).Evaluate(tracks, pilot) {
		if got.Code == "SUSPECTED_COLLISION" {
			t.Fatalf("pilot boat in harbour approach produced %v", got)
		}
	}
	cargo := map[int64]core.Vessel{b[0].MMSI: {MMSI: b[0].MMSI, ShipType: core.Ptr(70)}}
	wantCode(t, NewDefaultBatch().WithHarbour(approach).Evaluate(tracks, cargo), "SUSPECTED_COLLISION")
	offshore := func(lat, lon float64, at time.Time) float64 { return 30000 }
	wantCode(t, NewDefaultBatch().WithHarbour(offshore).Evaluate(tracks, pilot), "SUSPECTED_COLLISION")
}

func TestCollisionNeedsThreeKnotsBeforeEvent(t *testing.T) {
	a, b := closePair()
	for i := range a {
		a[i].SOG = core.Ptr(2.9)
	}
	for i := range b {
		b[i].SOG = core.Ptr(2.9)
	}
	if dets := NewSuspectedCollision(DefaultCollisionConfig()).EvaluatePair(a, b, Covered, NoPort); len(dets) != 0 {
		t.Fatalf("slow pair produced %v", codes(dets))
	}
	// One vessel with a 4 kn median before the drop is enough.
	a[0].SOG = core.Ptr(4.0)
	a[1].SOG = core.Ptr(4.0)
	dets := NewSuspectedCollision(DefaultCollisionConfig()).EvaluatePair(a, b, Covered, NoPort)
	wantCode(t, dets, "SUSPECTED_COLLISION")
	if got := evidence(t, dets[0])["moving_before"]; got != true {
		t.Fatalf("moving_before = %v, want true", got)
	}
}

func TestCollisionRejectsHarbourWithin500m(t *testing.T) {
	a, b := closePair()
	near := func(lat, lon float64, _ time.Time) float64 {
		return core.DistanceM(lat, lon, 59.0004, 20.0066)
	}
	d := NewSuspectedCollision(DefaultCollisionConfig()).WithHarbour(near)
	if dets := d.EvaluatePair(a, b, Covered, NoPort); len(dets) != 0 {
		t.Fatalf("harbour-side pair produced %v", codes(dets))
	}
	// Outside the hard exclusion the softer confidence penalty still allows a
	// genuine open-water finding.
	far := func(lat, lon float64, _ time.Time) float64 {
		return core.DistanceM(lat, lon, 59.006, 20.0066)
	}
	wantCode(t, NewSuspectedCollision(DefaultCollisionConfig()).WithHarbour(far).
		EvaluatePair(a, b, Covered, NoPort), "SUSPECTED_COLLISION")
}

func TestCollisionIgnoresTracksOlderThanTwoHours(t *testing.T) {
	shift := func(tr []core.Fix) []core.Fix {
		out := append([]core.Fix(nil), tr...)
		for i := range out {
			out[i].EventTS = out[i].EventTS.Add(-121 * time.Minute)
		}
		return out
	}
	a, b := closePair()
	oldA, oldB := shift(a), shift(b)
	evalAt := t0.Add(123 * time.Minute)
	if dets := NewSuspectedCollision(DefaultCollisionConfig()).WithEvalTime(evalAt).
		EvaluatePair(oldA, oldB, Covered, NoPort); len(dets) != 0 {
		t.Fatalf("old tracks produced %v", codes(dets))
	}
	// Re-evaluation of a historic database must still work: without an explicit
	// clock the newest fix in the pair is the snapshot time.
	wantCode(t, NewSuspectedCollision(DefaultCollisionConfig()).
		EvaluatePair(oldA, oldB, Covered, NoPort), "SUSPECTED_COLLISION")
}

func TestBatchUsesSnapshotClockForCollisionAge(t *testing.T) {
	a, b := closePair()
	shift := func(tr []core.Fix, d time.Duration) []core.Fix {
		out := append([]core.Fix(nil), tr...)
		for i := range out {
			out[i].EventTS = out[i].EventTS.Add(d)
		}
		return out
	}
	fresh := []core.Fix{
		fix(0, 61, 22, withMMSI(230000003), withSOG(10), withCOG(90), withHDG(90)),
		fix(60, 61, 22.0065, withMMSI(230000003), withSOG(10), withCOG(90), withHDG(90)),
		fix(120, 61, 22.013, withMMSI(230000003), withSOG(10), withCOG(90), withHDG(90)),
	}
	tracks := map[int64][]core.Fix{
		230000001: shift(a, -121*time.Minute),
		230000002: shift(b, -121*time.Minute),
		230000003: fresh,
	}
	for _, got := range NewDefaultBatch().Evaluate(tracks, nil) {
		if got.Code == "SUSPECTED_COLLISION" {
			t.Fatalf("batch flagged a pair 121 min older than the snapshot")
		}
	}
	tracks[230000001] = shift(a, -60*time.Minute)
	tracks[230000002] = shift(b, -60*time.Minute)
	wantCode(t, NewDefaultBatch().Evaluate(tracks, nil), "SUSPECTED_COLLISION")
}

func TestCollisionRejectsCPAOver100m(t *testing.T) {
	a, b := closePair()
	for i := range b {
		b[i].Lat += 0.0015 // about 165 m farther north at CPA
	}
	if dets := NewSuspectedCollision(DefaultCollisionConfig()).EvaluatePair(a, b, Covered, NoPort); len(dets) != 0 {
		t.Fatalf("150 m pass produced %v", codes(dets))
	}
}

func TestCollisionSuppressesAnchoredSway(t *testing.T) {
	a, b := closePair()
	for i := range a {
		a[i].NavStatus = core.Ptr(1) // at anchor
	}
	for i := range b {
		b[i].NavStatus = core.Ptr(5) // moored
	}
	if dets := NewSuspectedCollision(DefaultCollisionConfig()).EvaluatePair(a, b, Covered, NoPort); len(dets) != 0 {
		t.Fatalf("anchored pair produced %v", codes(dets))
	}
}

func TestNearPortSamplesRadius(t *testing.T) {
	port := func(lat, lon float64, _ time.Time) bool {
		return core.DistanceM(lat, lon, 59, 20) <= 300
	}
	near := core.Fix{Lat: 59, Lon: 20.006, EventTS: t0}
	if !nearPort(port, near, 500) {
		t.Fatal("400 m probe missed the port")
	}
	far := core.Fix{Lat: 59, Lon: 20.016, EventTS: t0}
	if nearPort(port, far, 500) {
		t.Fatal("900 m probe falsely matched the port")
	}
}

func TestFindingsCarryTriggerPosition(t *testing.T) {
	speed := append(trackMovingEast(5, 30, 0, 59, 20, 16, 90),
		trackMovingEast(5, 30, 150, 59, 20.022, 2, 90)...)
	landTrack := []core.Fix{fix(0, 59.5, 20.5), fix(30, 59.5002, 20.5), fix(60, 59.5004, 20.5)}
	simultaneous := []core.Fix{
		fix(0, 59, 24), fix(30, 59.001, 24.001),
		fix(60, 40, -3), fix(90, 40.001, -3.001),
	}
	a, b := closePair()
	events := []TeleportEvent{
		teleportEvent(1, 0, 59, 24, 59.1, 24.0),
		teleportEvent(2, 60, 59.0001, 24.0001, 59.1001, 24.0001),
		teleportEvent(3, 120, 59.0002, 24.0002, 59.1002, 24.0002),
	}
	cases := []struct {
		name  string
		found []core.Anomaly
		code  string
		extra string
	}{
		{"speed", NewSpeedChange(DefaultSpeedChangeConfig()).Evaluate(speed), "SPEED_DROP", ""},
		{"sideslip", NewSideslip(DefaultSideslipConfig()).Evaluate(dragTrack(20, 30, 20, 38)), "SIDESLIP", ""},
		{"land", NewLand(DefaultLandConfig(), PolygonMask{squareIsland()}).Evaluate(landTrack), "LAND_CROSSING", ""},
		{"identity", NewIdentity(DefaultIdentityConfig()).Evaluate(simultaneous), "MMSI_SIMULTANEOUS_POSITIONS", ""},
		{"collision", NewSuspectedCollision(DefaultCollisionConfig()).EvaluatePair(a, b, Covered, NoPort), "SUSPECTED_COLLISION", "cpa_lat"},
		{"correlated", NewCorrelatedJumps(DefaultCorrelatedJumpsConfig()).Evaluate(events), "CORRELATED_POSITION_JUMPS", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			anomaly := wantCode(t, tc.found, tc.code)
			ev := evidence(t, anomaly)
			for _, key := range []string{"from_lat", "from_lon", "to_lat", "to_lon"} {
				v, ok := ev[key].(float64)
				if !ok || math.IsNaN(v) || math.IsInf(v, 0) {
					t.Errorf("%s = %v, want a finite position", key, ev[key])
				}
			}
			if tc.extra != "" && ev[tc.extra] == nil {
				t.Errorf("evidence missing %s: %v", tc.extra, ev)
			}
		})
	}
}

func TestDefaultSetAggregatesDetectors(t *testing.T) {
	tr := dragTrack(20, 30, 20, 38)
	dets := NewDefaultSet().Evaluate(tr)
	wantCode(t, dets, "SIDESLIP")
	if len(dets) == 0 {
		t.Fatal("set produced no findings")
	}
	if dets := NewDefaultSet().Evaluate(nil); len(dets) != 0 {
		t.Fatalf("empty track produced %v", codes(dets))
	}
}
