package detector

import (
	"fmt"
	"math"
	"time"

	"ais-scope/internal/core"
)

const (
	DarkGapDetector = "dark_gap"
	DarkGapVersion  = "dark_gap-v0.3"
)

// DarkGapConfig holds the thresholds for the blackout-as-cover detector
// (plan step 5). A gap is suspicious only when the vessel was making way
// on both sides of it, reception was available where it started and along
// the route it was on, and it reappeared where its route cannot take it, or
// much later than the route needs.
type DarkGapConfig struct {
	MinGap               time.Duration
	MedianIntervalFactor float64
	RecentFixes          int
	MinEnrouteSOGKn      float64
	// MinDisplacementM: a vessel that reappears closer than this to where it
	// vanished has not been anywhere the gap could hide.
	MinDisplacementM float64
	// The corridor around the pre-gap course line: CorridorMinM either side,
	// widening at CorridorHalfAngleDeg with the distance along the course.
	CorridorMinM         float64
	CorridorHalfAngleDeg float64
	// LateFactor and LateMinExtra: reappearing after more than LateFactor ×
	// the transit time the route needs, and at least LateMinExtra later.
	LateFactor      float64
	LateMinExtra    time.Duration
	TeleportSpeedKn float64
	// MinCoverageFraction of the expected route must be covered.
	MinCoverageFraction float64
	BerthSOGKn          float64
	// ReportBerthStays emits a suppressed GAP_AT_BERTH for a gap a berth
	// stay explains; otherwise such a gap is dropped silently. Off by
	// default: with the harbour list every port call would add a stored row
	// and a flagged track.
	ReportBerthStays bool
	// HarbourBerthM: with the built-in harbour list, a fix this close to a
	// harbour point counts as in port.
	HarbourBerthM float64
	SampleStepM   float64
	VMaxKn        float64
	// UnreachableMarginKn: an implied average this far above the vessel's
	// maximum speed is "unreachable" rather than off-corridor.
	UnreachableMarginKn float64
	// CourseChangeNoteDeg: a course change this large is named in the summary.
	CourseChangeNoteDeg float64
	// LateScale and OffCorridorScaleM scale severity: a late finding reaches
	// its top severity at LateScale extra time, an off-corridor one at
	// OffCorridorScaleM outside the corridor.
	LateScale         time.Duration
	OffCorridorScaleM float64
}

func DefaultDarkGapConfig() DarkGapConfig {
	return DarkGapConfig{
		MinGap:               15 * time.Minute,
		MedianIntervalFactor: 5,
		RecentFixes:          5,
		MinEnrouteSOGKn:      3,
		MinDisplacementM:     2000,
		CorridorMinM:         10000,
		CorridorHalfAngleDeg: 20,
		LateFactor:           3,
		LateMinExtra:         2 * time.Hour,
		TeleportSpeedKn:      50,
		MinCoverageFraction:  0.6,
		BerthSOGKn:           2,
		HarbourBerthM:        3000,
		SampleStepM:          5000,
		UnreachableMarginKn:  5,
		CourseChangeNoteDeg:  45,
		LateScale:            12 * time.Hour,
		OffCorridorScaleM:    50000,
	}
}

type DarkGap struct {
	cfg      DarkGapConfig
	shipType *int
	coverage CoverageFunc
	port     PortFunc
	outages  OutageFunc
}

func NewDarkGap(cfg DarkGapConfig) *DarkGap {
	def := DefaultDarkGapConfig()
	if cfg.MinGap <= 0 {
		cfg = def
	}
	if cfg.MedianIntervalFactor <= 0 {
		cfg.MedianIntervalFactor = def.MedianIntervalFactor
	}
	if cfg.RecentFixes < 2 {
		cfg.RecentFixes = def.RecentFixes
	}
	if cfg.SampleStepM <= 0 {
		cfg.SampleStepM = def.SampleStepM
	}
	if cfg.TeleportSpeedKn <= 0 {
		cfg.TeleportSpeedKn = def.TeleportSpeedKn
	}
	if cfg.CorridorMinM <= 0 {
		cfg.CorridorMinM = def.CorridorMinM
	}
	if cfg.LateFactor <= 1 {
		cfg.LateFactor = def.LateFactor
	}
	if cfg.UnreachableMarginKn <= 0 {
		cfg.UnreachableMarginKn = def.UnreachableMarginKn
	}
	if cfg.CourseChangeNoteDeg <= 0 {
		cfg.CourseChangeNoteDeg = def.CourseChangeNoteDeg
	}
	if cfg.LateScale <= 0 {
		cfg.LateScale = def.LateScale
	}
	if cfg.OffCorridorScaleM <= 0 {
		cfg.OffCorridorScaleM = def.OffCorridorScaleM
	}
	return &DarkGap{cfg: cfg}
}

func (d *DarkGap) WithShipType(code *int) *DarkGap { d.shipType = code; return d }

// WithCoverage sets the receiver coverage mask (CoverageMask.Func). Nil
// treats everywhere as covered.
func (d *DarkGap) WithCoverage(fn CoverageFunc) *DarkGap { d.coverage = fn; return d }

func (d *DarkGap) WithPort(fn PortFunc) *DarkGap { d.port = fn; return d }

// WithOutages sets the ingest outages; a gap overlapping one is ignored.
func (d *DarkGap) WithOutages(fn OutageFunc) *DarkGap { d.outages = fn; return d }

// HarbourPort turns a HarbourFunc into a PortFunc: within radiusM of a
// harbour point is in port.
func HarbourPort(harbour HarbourFunc, radiusM float64) PortFunc {
	return func(lat, lon float64, at time.Time) bool { return harbour(lat, lon, at) <= radiusM }
}

// Evaluate checks every gap in one vessel's ordered track. It never
// interpolates a fix: positions after the gap are judged, not invented.
func (d *DarkGap) Evaluate(fixes []core.Fix) []core.Anomaly {
	return d.EvaluateWith(fixes, d.coverage, d.port)
}

// EvaluateWith is Evaluate with explicitly injected coverage and port masks.
func (d *DarkGap) EvaluateWith(fixes []core.Fix, coverage CoverageFunc, port PortFunc) []core.Anomaly {
	return d.evaluate(fixes, coverage, port, nil, d.shipType)
}

// EvaluateReporting is Evaluate for a track whose spoofed fixes were removed
// (Interference): reported(a, b) says the vessel transmitted between a and
// b, so that interval is not a blackout.
func (d *DarkGap) EvaluateReporting(fixes []core.Fix, reported func(a, b core.Fix) bool) []core.Anomaly {
	return d.evaluate(fixes, d.coverage, d.port, reported, d.shipType)
}

// EvaluateClass is EvaluateReporting with the vessel's own type, whose v_max
// bounds the corridor; reported may be nil.
func (d *DarkGap) EvaluateClass(fixes []core.Fix, class VesselClass, reported func(a, b core.Fix) bool) []core.Anomaly {
	shipType := d.shipType
	if class.ShipType != nil {
		shipType = class.ShipType
	}
	return d.evaluate(fixes, d.coverage, d.port, reported, shipType)
}

func (d *DarkGap) evaluate(fixes []core.Fix, coverage CoverageFunc, port PortFunc,
	reported func(a, b core.Fix) bool, shipType *int) []core.Anomaly {
	tr := sortedFixes(fixes)
	out := []core.Anomaly{}
	n := d.cfg.RecentFixes
	vmax := d.cfg.VMaxKn
	if vmax <= 0 {
		vmax = maxSpeedKn(shipType)
	}
	for i := 0; i+1 < len(tr); i++ {
		a, b := tr[i], tr[i+1]
		gap := b.EventTS.Sub(a.EventTS)
		if gap <= d.gapThreshold(tr, i) {
			continue
		}
		if reported != nil && reported(a, b) {
			continue
		}
		if d.outages != nil && d.outages(a.EventTS, b.EventTS) {
			continue // our ingest was down, not the vessel's transmitter
		}
		if d.atBerth(a, b, port) {
			if d.cfg.ReportBerthStays {
				out = append(out, d.berthFinding(a, b, gap))
			}
			continue
		}
		if i+1 < n || len(tr)-i-1 < n {
			continue
		}
		before, after := tr[i-n+1:i+1], tr[i+1:i+n+1]
		beforeKn, beforeSrc := enrouteSpeed(before, vmax)
		afterKn, _ := enrouteSpeed(after, vmax)
		if beforeKn < d.cfg.MinEnrouteSOGKn || afterKn < d.cfg.MinEnrouteSOGKn ||
			endSpeed(a, beforeKn, vmax) < d.cfg.MinEnrouteSOGKn ||
			endSpeed(b, afterKn, vmax) < d.cfg.MinEnrouteSOGKn {
			continue // not making way where it vanished or reappeared
		}
		distanceM := core.DistanceM(a.Lat, a.Lon, b.Lat, b.Lon)
		if distanceM < d.cfg.MinDisplacementM {
			continue
		}
		impliedKn := core.Knots(distanceM / gap.Seconds())

		cogBefore, ok := lastCOG(before)
		if !ok {
			cogBefore = bearingOfWindow(before)
		}
		// The course it reappeared on: the window after may already hold a
		// port call and the departure from it.
		cogAfter, ok := cogValue(b)
		if !ok {
			if cogAfter, ok = medianCOG(after); !ok {
				cogAfter = bearingOfWindow(after)
			}
		}
		g := corridorGeometry{
			cfg: d.cfg, a: a, b: b, cogBefore: cogBefore, cogAfter: cogAfter,
			distanceM: distanceM, reachM: core.MetresPerSec(vmax) * gap.Seconds(),
		}
		g.solve()
		teleport := impliedKn > d.cfg.TeleportSpeedKn

		startCovered := coveredBy(coverage, a)
		routeLat, routeLon := destination(a.Lat, a.Lon, cogBefore, distanceM)
		coverageFraction := pathCoverage(a, core.Fix{Lat: routeLat, Lon: routeLon, EventTS: b.EventTS},
			coverage, d.cfg.SampleStepM)
		coverageOK := startCovered && coverageFraction >= d.cfg.MinCoverageFraction
		if !startCovered || (!teleport && !coverageOK) {
			continue // a reception hole explains it
		}

		transitS := g.routeM / core.MetresPerSec(beforeKn)
		deviation := ""
		switch {
		case teleport:
		case impliedKn > vmax+d.cfg.UnreachableMarginKn:
			deviation = "unreachable"
		case !g.explained:
			deviation = "off_corridor"
		case gap.Seconds() > d.cfg.LateFactor*transitS &&
			gap.Seconds()-transitS >= d.cfg.LateMinExtra.Seconds() &&
			!loiters(shipType):
			// Late is only suspicious if staying on its course for the whole
			// gap would have kept it in coverage; otherwise a trip out of
			// reception and back explains the time.
			runM := math.Min(core.MetresPerSec(beforeKn)*gap.Seconds(), maxLateRunM)
			runLat, runLon := destination(a.Lat, a.Lon, cogBefore, runM)
			run := pathCoverage(a, core.Fix{Lat: runLat, Lon: runLon, EventTS: b.EventTS}, coverage, d.cfg.SampleStepM)
			if run >= d.cfg.MinCoverageFraction {
				deviation = "late"
				coverageFraction = math.Min(coverageFraction, run)
			}
		}
		if deviation == "" && !teleport {
			continue
		}

		courseChange := math.Abs(core.Wrap180(cogAfter - cogBefore))
		speedDeltaKn := impliedKn - beforeKn
		requiredCourseDelta := core.Wrap180(core.BearingDeg(a.Lat, a.Lon, b.Lat, b.Lon) - cogBefore)
		code := "GAP_DEVIATION"
		var severity float64
		var summary string
		lead := fmt.Sprintf("Not observed for %s while underway", formatDuration(gap.Seconds()))
		switch deviation {
		case "unreachable":
			severity = 0.9
			summary = fmt.Sprintf("%s; reappeared %.1f km away, %.0f kn on average, beyond its %.0f kn limit",
				lead, distanceM/1000, impliedKn, vmax)
		case "off_corridor":
			severity = 0.55 + 0.35*clamp(g.offM/d.cfg.OffCorridorScaleM, 0, 1)
			summary = fmt.Sprintf("%s; reappeared %.1f km outside the corridor of its route", lead, g.offM/1000)
		case "late":
			severity = 0.45 + 0.3*clamp((gap.Seconds()-transitS)/d.cfg.LateScale.Seconds(), 0, 1)
			summary = fmt.Sprintf("%s; reappeared on its route, but the %.0f km take about %s",
				lead, g.routeM/1000, formatDuration(transitS))
		}
		if courseChange >= d.cfg.CourseChangeNoteDeg {
			summary += fmt.Sprintf(", course changed %.0f°", courseChange)
		}
		confidence := 0.7
		if coverage != nil {
			confidence += 0.1
		}
		if a.PosAccuracy && b.PosAccuracy {
			confidence += 0.1
		}
		if beforeSrc != "reported" {
			confidence -= 0.1
		}

		evidence := map[string]any{
			"gap_s":                     round(gap.Seconds(), 1),
			"from_lat":                  a.Lat,
			"from_lon":                  a.Lon,
			"to_lat":                    b.Lat,
			"to_lon":                    b.Lon,
			"deviation":                 deviation,
			"along_km":                  round(g.alongM/1000, 2),
			"cross_km":                  round(g.crossM/1000, 2),
			"corridor_half_width_km":    round(g.halfWidthM/1000, 2),
			"off_corridor_km":           round(g.offM/1000, 2),
			"route_km":                  round(g.routeM/1000, 2),
			"route_turn":                g.turn,
			"transit_s":                 round(transitS, 0),
			"implied_avg_kn":            round(impliedKn, 2),
			"required_speed_delta_kn":   round(speedDeltaKn, 2),
			"required_course_delta_deg": round(requiredCourseDelta, 1),
			"sog_before_kn":             round(beforeKn, 2),
			"sog_before_source":         beforeSrc,
			"sog_after_kn":              round(afterKn, 2),
			"cog_before_deg":            round(cogBefore, 1),
			"cog_after_deg":             round(cogAfter, 1),
			"course_change_deg":         round(courseChange, 1),
			"start_covered":             startCovered,
			"coverage_fraction":         round(coverageFraction, 3),
			"coverage_ok":               coverageOK,
			"coverage_mask":             coverage != nil,
			"v_max_kn":                  vmax,
		}
		if teleport {
			// Keep the teleport evidence keys so the reclassified finding uses
			// the same metadata line and map styling as ordinary jumps.
			code = "TELEPORT"
			severity = 0.95
			evidence["distance_m"] = round(distanceM, 1)
			evidence["dt_s"] = round(gap.Seconds(), 1)
			evidence["implied_speed_kn"] = round(impliedKn, 1)
			evidence["teleport_from_gap"] = true
			delete(evidence, "deviation")
			summary = fmt.Sprintf("%s; implied %.0f kn over the gap (Δ %.1f kn), treated as a teleport",
				lead, impliedKn, speedDeltaKn)
		}
		out = append(out, makeAnomaly(b.MMSI, code, DarkGapVersion, a.EventTS, b.EventTS,
			math.Min(severity, 0.95), clamp(confidence, 0, 1), summary, evidence))
	}
	return out
}

// corridorGeometry is the reachability corridor of one gap, in a local plane
// at the last fix before it. The vessel is explained if it reappears inside
// the corridor around its pre-gap course line, or on a leg that a single
// turn off that line reaches within its v_max (route continuity). The turn
// may lie up to CorridorMinM behind the last fix.
type corridorGeometry struct {
	cfg                 DarkGapConfig
	a, b                core.Fix
	cogBefore, cogAfter float64
	distanceM, reachM   float64

	alongM, crossM, halfWidthM, offM, routeM float64
	explained, turn                          bool
}

func (g *corridorGeometry) solve() {
	g.alongM, g.crossM = alongCrossM(g.a.Lat, g.a.Lon, g.cogBefore, g.b.Lat, g.b.Lon)
	g.halfWidthM = math.Max(g.cfg.CorridorMinM, math.Max(0, g.alongM)*math.Tan(g.cfg.CorridorHalfAngleDeg*math.Pi/180))
	g.offM = math.Max(0, math.Abs(g.crossM)-g.halfWidthM)
	if g.alongM < -g.cfg.CorridorMinM {
		// Behind the start: only a way back longer than the corridor's
		// own half-width is off it.
		g.offM = math.Max(g.offM, -g.alongM-g.cfg.CorridorMinM)
	}
	g.routeM = g.distanceM
	if g.offM == 0 {
		g.explained = true
		return
	}
	// One turn: a + t1·uA = P, P + t2·uB = b, both legs forward.
	ra, rb := g.cogBefore*math.Pi/180, g.cogAfter*math.Pi/180
	uax, uay := math.Sin(ra), math.Cos(ra)
	ubx, uby := math.Sin(rb), math.Cos(rb)
	// b in the east/north plane at a.
	r := g.cogBefore * math.Pi / 180
	bx := g.alongM*math.Sin(r) + g.crossM*math.Cos(r)
	by := g.alongM*math.Cos(r) - g.crossM*math.Sin(r)
	det := uax*uby - uay*ubx
	if math.Abs(det) < math.Sin(10*math.Pi/180) {
		return // (anti)parallel legs: a sideways offset no turn explains
	}
	t1 := (bx*uby - by*ubx) / det
	t2 := (uax*by - uay*bx) / det
	// The turn may lie anywhere within the corridor's half-width of the
	// last fix, behind it included: the vessel may have turned just before
	// it vanished.
	if t1 < -g.cfg.CorridorMinM || t2 < 0 || math.Abs(t1)+t2 > g.reachM {
		return
	}
	g.explained, g.turn, g.routeM = true, true, math.Abs(t1)+t2
}

// maxLateRunM caps the course run a late reappearance is checked along.
const maxLateRunM = 500000

// loiters reports the AIS types whose work is loitering at sea, so a late
// reappearance is ordinary for them: fishing (30), towing (31, 32),
// dredging or underwater operations (33), diving (34), military (35), and
// pilot, SAR, tug, port tender, anti-pollution and law enforcement (50–55).
func loiters(shipType *int) bool {
	if shipType == nil {
		return false
	}
	t := *shipType
	return (t >= 30 && t <= 35) || (t >= 50 && t <= 55)
}

// enrouteSpeed is the median reported SOG of a window, unless that exceeds
// the vessel's v_max (finding B5: a reported 62 kn must not drive the rule);
// then it is the speed the positions show.
func enrouteSpeed(window []core.Fix, vmax float64) (float64, string) {
	if sog, ok := medianSOG(window); ok && sog <= vmax {
		return sog, "reported"
	}
	return trackSpeedKn(window), "track"
}

func trackSpeedKn(window []core.Fix) float64 {
	if len(window) < 2 {
		return 0
	}
	first, last := window[0], window[len(window)-1]
	dt := last.EventTS.Sub(first.EventTS).Seconds()
	if dt <= 0 {
		return 0
	}
	total := 0.0
	for i := 1; i < len(window); i++ {
		total += core.DistanceM(window[i-1].Lat, window[i-1].Lon, window[i].Lat, window[i].Lon)
	}
	return core.Knots(total / dt)
}

// endSpeed is the speed at the fix next to the gap: its own SOG when that
// is plausible, else the window's.
func endSpeed(f core.Fix, window, vmax float64) float64 {
	if sog, ok := sogValue(f); ok && sog <= vmax {
		return sog
	}
	return window
}

func (d *DarkGap) gapThreshold(tr []core.Fix, i int) time.Duration {
	intervals := []float64{}
	lo := i - 12
	if lo < 0 {
		lo = 0
	}
	hi := i + 13
	if hi > len(tr) {
		hi = len(tr)
	}
	for j := lo + 1; j < hi; j++ {
		if dt := tr[j].EventTS.Sub(tr[j-1].EventTS).Seconds(); dt > 0 {
			intervals = append(intervals, dt)
		}
	}
	medianInterval := time.Duration(median(intervals) * float64(time.Second))
	threshold := time.Duration(d.cfg.MedianIntervalFactor * float64(medianInterval))
	if threshold < d.cfg.MinGap {
		threshold = d.cfg.MinGap
	}
	return threshold
}

func (d *DarkGap) atBerth(a, b core.Fix, port PortFunc) bool {
	if port == nil {
		return false
	}
	_, beforeSOG := sogValue(a)
	_, afterSOG := sogValue(b)
	if (portAt(port, a) && beforeSOG && *a.SOG < d.cfg.BerthSOGKn) ||
		(portAt(port, b) && afterSOG && *b.SOG < d.cfg.BerthSOGKn) {
		return true
	}
	return false
}

func (d *DarkGap) berthFinding(a, b core.Fix, gap time.Duration) core.Anomaly {
	evidence := map[string]any{
		"gap_s":       round(gap.Seconds(), 1),
		"at_berth":    true,
		"coverage_ok": true,
		"suppressed":  true,
		"from_lat":    a.Lat,
		"from_lon":    a.Lon,
		"to_lat":      b.Lat,
		"to_lon":      b.Lon,
	}
	return makeAnomaly(b.MMSI, "GAP_AT_BERTH", DarkGapVersion, a.EventTS, b.EventTS,
		0.2, 0.5, "Not observed while alongside; berth stay explains the gap", evidence)
}

func lastCOG(fixes []core.Fix) (float64, bool) {
	for i := len(fixes) - 1; i >= 0; i-- {
		if v, ok := cogValue(fixes[i]); ok {
			return v, true
		}
	}
	return 0, false
}

// bearingOfWindow falls back to the direction of travel when COG is absent.
func bearingOfWindow(fixes []core.Fix) float64 {
	if len(fixes) < 2 {
		return 0
	}
	first, last := fixes[0], fixes[len(fixes)-1]
	return core.BearingDeg(first.Lat, first.Lon, last.Lat, last.Lon)
}

func pathCoverage(a, b core.Fix, coverage CoverageFunc, stepM float64) float64 {
	if coverage == nil {
		return 1
	}
	distanceM := core.DistanceM(a.Lat, a.Lon, b.Lat, b.Lon)
	if distanceM <= 0 {
		if coverage(a.Lat, a.Lon, a.EventTS) {
			return 1
		}
		return 0
	}
	steps := int(math.Ceil(distanceM / stepM))
	if steps < 1 {
		steps = 1
	}
	covered := 0
	for i := 0; i <= steps; i++ {
		fraction := float64(i) / float64(steps)
		lat := a.Lat + (b.Lat-a.Lat)*fraction
		lon := a.Lon + core.Wrap180(b.Lon-a.Lon)*fraction
		at := a.EventTS.Add(time.Duration(fraction * float64(b.EventTS.Sub(a.EventTS))))
		if coverage(lat, lon, at) {
			covered++
		}
	}
	return float64(covered) / float64(steps+1)
}
