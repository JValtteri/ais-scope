package detector

import (
	"testing"
	"time"

	"ais-scope/internal/core"
)

// Blackout-as-cover (plan step 5): a gap is judged against a reachability
// corridor around the vessel's route, not a dead-reckoned point.

// eastThen is five fixes eastbound at 12 kn from 59 N 20 E, then a gap of
// gapH hours, then five fixes from (lat, lon) at sog on cog.
func eastThen(gapH, lat, lon, sog, cog float64) []core.Fix {
	tr := trackMovingEast(5, 30, 0, 59, 20, 12, 90)
	return append(tr, trackMovingEast(5, 30, gapH*3600, lat, lon, sog, cog)...)
}

func TestDarkGapReappearingOffTheCorridorIsFlagged(t *testing.T) {
	// Four hours dark, back on the same heading but 44 km south of the route
	// line: no single turn of the route reaches it.
	dets := NewDarkGap(DefaultDarkGapConfig()).Evaluate(eastThen(4, 58.6, 20.6, 12, 90))
	a := wantCode(t, dets, "GAP_DEVIATION")
	ev := evidence(t, a)
	if ev["deviation"] != "off_corridor" {
		t.Fatalf("deviation = %v, want off_corridor", ev["deviation"])
	}
	if ev["off_corridor_km"].(float64) < 20 {
		t.Fatalf("off_corridor_km = %v, want > 20", ev["off_corridor_km"])
	}
	if a.Summary == "" {
		t.Fatal("summary must be human readable")
	}
}

func TestDarkGapTurnOntoANewRouteIsNotFlagged(t *testing.T) {
	// Dead reckoning puts it 89 km east; it turned north and reappears on a
	// northbound leg a single turn explains, in about the time it needs.
	if dets := NewDarkGap(DefaultDarkGapConfig()).Evaluate(eastThen(4, 59.5, 20.2, 10, 0)); len(dets) != 0 {
		t.Fatalf("a plausible turn produced %v", codes(dets))
	}
}

func TestDarkGapOnScheduleAheadIsNotFlagged(t *testing.T) {
	// Two hours dark, reappears 44 km ahead on its course at its speed.
	if dets := NewDarkGap(DefaultDarkGapConfig()).Evaluate(eastThen(2, 59, 20.77, 12, 90)); len(dets) != 0 {
		t.Fatalf("an on-schedule reappearance produced %v", codes(dets))
	}
}

func TestDarkGapReappearingMuchLaterIsFlagged(t *testing.T) {
	// Six hours dark but only 20 km further along its route: under an hour of
	// transit at 12 kn, so the vessel was somewhere else for five hours.
	dets := NewDarkGap(DefaultDarkGapConfig()).Evaluate(eastThen(6, 59, 20.35, 12, 90))
	a := wantCode(t, dets, "GAP_DEVIATION")
	if ev := evidence(t, a); ev["deviation"] != "late" {
		t.Fatalf("deviation = %v, want late", ev["deviation"])
	}
}

func TestDarkGapStartingOutsideCoverageIsIgnored(t *testing.T) {
	tr := eastThen(4, 58.6, 20.6, 12, 90)
	start := tr[4]
	notAtStart := func(lat, lon float64, at time.Time) bool {
		return core.DistanceM(lat, lon, start.Lat, start.Lon) > 3000
	}
	if dets := NewDarkGap(DefaultDarkGapConfig()).WithCoverage(notAtStart).Evaluate(tr); len(dets) != 0 {
		t.Fatalf("a gap starting outside coverage produced %v", codes(dets))
	}
}

func TestDarkGapWithUncoveredRouteIsIgnored(t *testing.T) {
	tr := eastThen(4, 58.6, 20.6, 12, 90)
	start := tr[4]
	onlyAtStart := func(lat, lon float64, at time.Time) bool {
		return core.DistanceM(lat, lon, start.Lat, start.Lon) < 3000
	}
	if dets := NewDarkGap(DefaultDarkGapConfig()).WithCoverage(onlyAtStart).Evaluate(tr); len(dets) != 0 {
		t.Fatalf("a gap whose expected route was not covered produced %v", codes(dets))
	}
}

func TestDarkGapOverlappingAnIngestOutageIsIgnored(t *testing.T) {
	tr := eastThen(4, 58.6, 20.6, 12, 90)
	outage := NewIngestOutages()
	outage.Add(t0.Add(time.Hour), t0.Add(90*time.Minute))
	if dets := NewDarkGap(DefaultDarkGapConfig()).WithOutages(outage.Func()).Evaluate(tr); len(dets) != 0 {
		t.Fatalf("a gap over an ingest outage produced %v", codes(dets))
	}
	// An outage after the gap does not explain it.
	later := NewIngestOutages()
	later.Add(t0.Add(5*time.Hour), t0.Add(6*time.Hour))
	wantCode(t, NewDarkGap(DefaultDarkGapConfig()).WithOutages(later.Func()).Evaluate(tr), "GAP_DEVIATION")
}

func TestDarkGapRejectsPreGapSOGAboveVMax(t *testing.T) {
	// A 15 m boat reports 62 kn but the track shows it drifting; 17 h later
	// it is 3 km away. The reported SOG must not make it "en route".
	tr := []core.Fix{}
	for i := 0; i < 6; i++ {
		tr = append(tr, fix(float64(i)*60, 63.78, 20.3066+float64(i)*1e-5, withSOG(62), withCOG(330)))
	}
	for i := 0; i < 6; i++ {
		tr = append(tr, fix(17*3600+float64(i)*60, 63.80, 20.2618, withSOG(53), withCOG(330)))
	}
	ship := 51
	if dets := NewDarkGap(DefaultDarkGapConfig()).WithShipType(&ship).Evaluate(tr); len(dets) != 0 {
		t.Fatalf("an implausible reported SOG produced %v", codes(dets))
	}
}

func TestDarkGapAtBerthIsSuppressed(t *testing.T) {
	tr := trackMovingEast(5, 30, 0, 59, 20, 12, 90)
	tr = append(tr, trackMovingEast(5, 30, 4*3600, 59, 20.2, 1, 90)...)
	port := func(lat, lon float64, at time.Time) bool { return at.After(t0.Add(time.Hour)) }
	if dets := NewDarkGap(DefaultDarkGapConfig()).EvaluateWith(tr, Covered, port); len(dets) != 0 {
		t.Fatalf("a berth stay produced %v", codes(dets))
	}
	cfg := DefaultDarkGapConfig()
	cfg.ReportBerthStays = true
	a := wantCode(t, NewDarkGap(cfg).EvaluateWith(tr, Covered, port), "GAP_AT_BERTH")
	if a.Severity > 0.3 {
		t.Fatalf("berth gap severity = %.2f, want low", a.Severity)
	}
}

func TestDefaultSetKnowsTheBuiltInHarbours(t *testing.T) {
	// Leaves Helsinki South Harbour at 1 kn, goes silent, and reappears
	// 30 km off its route at sea: the berth end explains the gap.
	tr := trackMovingEast(5, 30, 0, 60.16, 24.93, 1, 90)
	tr = append(tr, trackMovingEast(5, 30, 4*3600, 59.85, 25.2, 12, 90)...)
	set := NewDefaultSet()
	if dets := set.Evaluate(tr); len(dets) != 0 {
		t.Fatalf("a gap starting alongside in Helsinki produced %v", codes(dets))
	}
	set.DarkGap.WithPort(NoPort)
	set.DarkGap.cfg.MinEnrouteSOGKn = 0.5
	wantCode(t, set.Evaluate(tr), "GAP_DEVIATION")
}

func TestDarkGapWithNormalIntervalIsNotFlagged(t *testing.T) {
	tr := trackMovingEast(10, 30, 0, 59, 20, 12, 90)
	if dets := NewDarkGap(DefaultDarkGapConfig()).Evaluate(tr); len(dets) != 0 {
		t.Fatalf("ordinary reporting produced %v", codes(dets))
	}
}

func TestDarkGapImpliedTeleportSpeedBecomesTeleport(t *testing.T) {
	dets := NewDarkGap(DefaultDarkGapConfig()).Evaluate(eastThen(4, 59, 27, 12, 90))
	a := wantCode(t, dets, "TELEPORT")
	ev := evidence(t, a)
	if ev["implied_speed_kn"].(float64) <= 50 {
		t.Fatalf("teleport should require > 50 kn: %v", ev)
	}
	if ev["teleport_from_gap"] != true || a.DetectorVersion != DarkGapVersion {
		t.Fatalf("teleport provenance missing: %+v / %v", a, ev)
	}
	if a.Severity < 0.95 {
		t.Fatalf("teleport severity = %.2f, want 0.95", a.Severity)
	}
}

func TestTeleportGapStartingOutsideCoverageIsIgnored(t *testing.T) {
	tr := eastThen(4, 59, 27, 12, 90)
	start := tr[4]
	notAtStart := func(lat, lon float64, at time.Time) bool {
		return core.DistanceM(lat, lon, start.Lat, start.Lon) > 3000
	}
	if dets := NewDarkGap(DefaultDarkGapConfig()).WithCoverage(notAtStart).Evaluate(tr); len(dets) != 0 {
		t.Fatalf("a teleport-implied gap starting outside coverage produced %v", codes(dets))
	}
}

func TestDarkGapEvidenceReportsCoverageHonestly(t *testing.T) {
	a := wantCode(t, NewDarkGap(DefaultDarkGapConfig()).Evaluate(eastThen(4, 59, 27, 12, 90)), "TELEPORT")
	ev := evidence(t, a)
	if ev["start_covered"] != true || ev["coverage_ok"] != true {
		t.Fatalf("uncovered flags on a covered start: %v", ev)
	}
	// A route that is mostly uncovered, with the start covered: the teleport
	// stays, but coverage_ok says the route was not.
	tr := eastThen(4, 59, 27, 12, 90)
	start := tr[4]
	nearStart := func(lat, lon float64, at time.Time) bool {
		return core.DistanceM(lat, lon, start.Lat, start.Lon) < 3000
	}
	a = wantCode(t, NewDarkGap(DefaultDarkGapConfig()).WithCoverage(nearStart).Evaluate(tr), "TELEPORT")
	if ev := evidence(t, a); ev["coverage_ok"] != false {
		t.Fatalf("coverage_ok = %v on an uncovered route, want false", ev["coverage_ok"])
	}
}

func TestIngestOutagesFromFixTimes(t *testing.T) {
	// 40 fixes a minute for six hours, with an hour from 02:00 in which only
	// two stragglers arrive, and a night lull at half the usual rate.
	times := []time.Time{}
	for m := 0; m < 360; m++ {
		at := t0.Add(time.Duration(m) * time.Minute)
		n := 40
		switch {
		case m >= 120 && m < 180:
			n = 0
		case m >= 240:
			n = 20
		}
		for k := 0; k < n; k++ {
			times = append(times, at.Add(time.Duration(k)*time.Second))
		}
	}
	times = append(times, t0.Add(130*time.Minute), t0.Add(150*time.Minute))
	o := IngestOutagesFromTimes(times)
	if !o.Overlaps(t0.Add(100*time.Minute), t0.Add(140*time.Minute)) {
		t.Fatal("the hour without traffic is not an outage")
	}
	if o.Overlaps(t0.Add(200*time.Minute), t0.Add(350*time.Minute)) {
		t.Fatal("a lull at half the usual rate is not an outage")
	}
}

func TestIngestOutagesSpanningMostOfTheHistory(t *testing.T) {
	// Two days of data with eighteen empty days between them: most minutes
	// are empty, but the hole is still an outage.
	times := []time.Time{}
	for _, day := range []int{0, 19} {
		for m := 0; m < 24*60; m++ {
			times = append(times, t0.Add(time.Duration(day)*24*time.Hour+time.Duration(m)*time.Minute))
		}
	}
	if !IngestOutagesFromTimes(times).Overlaps(t0.Add(5*24*time.Hour), t0.Add(5*24*time.Hour+time.Hour)) {
		t.Fatal("an eighteen-day hole is not an outage")
	}
}

func TestDarkGapUsesTheCourseItReappearedOn(t *testing.T) {
	// It turns north during the gap and reappears northbound at 8 kn, makes
	// a short port call and leaves southwest (BALTIC QUEEN at Mariehamn).
	// The departure must not set the course it reappeared on.
	tr := trackMovingEast(5, 30, 0, 59, 20, 12, 90)
	tr = append(tr, fix(2*3600, 59.3, 20.3, withSOG(8), withCOG(0)))
	tr = append(tr, fix(2*3600+600, 59.302, 20.3, withSOG(0.2), withCOG(175)))
	for i := 0; i < 3; i++ {
		tr = append(tr, fix(2*3600+1200+float64(i)*60, 59.302-float64(i)*0.002, 20.3-float64(i)*0.004,
			withSOG(12), withCOG(225)))
	}
	if dets := NewDarkGap(DefaultDarkGapConfig()).Evaluate(tr); len(dets) != 0 {
		t.Fatalf("a turn onto the reappearance course produced %v", codes(dets))
	}
}

func TestDarkGapShortWayBackIsNotOffCorridor(t *testing.T) {
	// A shuttle ferry reappears 5 km behind where it vanished, an hour later.
	if dets := NewDarkGap(DefaultDarkGapConfig()).Evaluate(eastThen(1, 59, 19.913, 10, 270)); len(dets) != 0 {
		t.Fatalf("a short way back produced %v", codes(dets))
	}
}

func TestDarkGapLateNeedsCoverageAlongTheWholeRun(t *testing.T) {
	// The late reappearance of TestDarkGapReappearingMuchLaterIsFlagged, but
	// reception ends 60 km east: six hours on its course would have taken it
	// out of coverage and back.
	tr := eastThen(6, 59, 20.35, 12, 90)
	start := tr[4]
	nearby := func(lat, lon float64, at time.Time) bool {
		return core.DistanceM(lat, lon, start.Lat, start.Lon) < 60000
	}
	if dets := NewDarkGap(DefaultDarkGapConfig()).WithCoverage(nearby).Evaluate(tr); len(dets) != 0 {
		t.Fatalf("a late reappearance explained by a trip out of coverage produced %v", codes(dets))
	}
}

func TestDarkGapLateIsNotFlaggedForLoiteringTypes(t *testing.T) {
	// Fishing, dredging, military and service craft loiter for a living.
	for _, ship := range []int{30, 33, 35, 51} {
		ship := ship
		dets := NewDarkGap(DefaultDarkGapConfig()).WithShipType(&ship).Evaluate(eastThen(6, 59, 20.35, 12, 90))
		if len(dets) != 0 {
			t.Errorf("type %d: a late reappearance produced %v", ship, codes(dets))
		}
	}
}

func TestDarkGapTurnRightWhereItVanishedIsNotFlagged(t *testing.T) {
	// It turns 35° right about where it vanished (BALTIC PRINCESS leaving
	// Långnäs): the turn point solves to 1.5 km behind the last fix.
	tr := trackMovingEast(5, 30, 0, 59, 20, 13, 90)
	last := tr[4]
	turnLat, turnLon := destination(last.Lat, last.Lon, 270, 1500)
	lat, lon := destination(turnLat, turnLon, 125, 51500)
	for i := 0; i < 5; i++ {
		la, lo := destination(lat, lon, 125, float64(i)*250)
		tr = append(tr, fix(1.7*3600+float64(i)*30, la, lo, withSOG(16), withCOG(125)))
	}
	if dets := NewDarkGap(DefaultDarkGapConfig()).Evaluate(tr); len(dets) != 0 {
		t.Fatalf("a turn where it vanished produced %v", codes(dets))
	}
}
