package detector

import (
	"fmt"
	"math"
	"time"

	"ais-scope/internal/core"
)

const (
	DarkGapDetector = "dark_gap"
	DarkGapVersion  = "dark_gap-v0.2"
)

// DarkGapConfig holds the thresholds for the "not observed while en route"
// detector. A gap is suspicious only when the vessel was making way before and
// after it and AIS coverage was available along the missing path.
type DarkGapConfig struct {
	MinGap                time.Duration
	MedianIntervalFactor  float64
	RecentFixes           int
	MinEnrouteSOGKn       float64
	MinProjectionErrorM   float64
	ProjectionErrorFactor float64
	MinSpeedDeltaKn       float64
	TeleportSpeedKn       float64
	CourseChangeDeg       float64
	CourseErrorM          float64
	MinCoverageFraction   float64
	BerthSOGKn            float64
	SampleStepM           float64
	VMaxKn                float64
}

func DefaultDarkGapConfig() DarkGapConfig {
	return DarkGapConfig{
		MinGap:                15 * time.Minute,
		MedianIntervalFactor:  5,
		RecentFixes:           5,
		MinEnrouteSOGKn:       3,
		MinProjectionErrorM:   20000,
		ProjectionErrorFactor: 0.25,
		MinSpeedDeltaKn:       1.5,
		TeleportSpeedKn:       50,
		CourseChangeDeg:       45,
		CourseErrorM:          10000,
		MinCoverageFraction:   0.6,
		BerthSOGKn:            2,
		SampleStepM:           5000,
	}
}

type DarkGap struct {
	cfg      DarkGapConfig
	shipType *int
	coverage CoverageFunc
	port     PortFunc
}

func NewDarkGap(cfg DarkGapConfig) *DarkGap {
	if cfg.MinGap <= 0 {
		cfg = DefaultDarkGapConfig()
	}
	if cfg.MedianIntervalFactor <= 0 {
		cfg.MedianIntervalFactor = DefaultDarkGapConfig().MedianIntervalFactor
	}
	if cfg.RecentFixes < 2 {
		cfg.RecentFixes = DefaultDarkGapConfig().RecentFixes
	}
	if cfg.SampleStepM <= 0 {
		cfg.SampleStepM = DefaultDarkGapConfig().SampleStepM
	}
	if cfg.MinSpeedDeltaKn <= 0 {
		cfg.MinSpeedDeltaKn = DefaultDarkGapConfig().MinSpeedDeltaKn
	}
	if cfg.TeleportSpeedKn <= 0 {
		cfg.TeleportSpeedKn = DefaultDarkGapConfig().TeleportSpeedKn
	}
	return &DarkGap{cfg: cfg}
}

func (d *DarkGap) WithShipType(code *int) *DarkGap { d.shipType = code; return d }

func (d *DarkGap) WithCoverage(fn CoverageFunc) *DarkGap { d.coverage = fn; return d }

func (d *DarkGap) WithPort(fn PortFunc) *DarkGap { d.port = fn; return d }

// Evaluate checks every gap in one vessel's ordered track. It never
// interpolates a fix: the projected point is evidence only.
func (d *DarkGap) Evaluate(fixes []core.Fix) []core.Anomaly {
	return d.EvaluateWith(fixes, d.coverage, d.port)
}

// EvaluateWith is Evaluate with explicitly injected coverage and port masks.
func (d *DarkGap) EvaluateWith(fixes []core.Fix, coverage CoverageFunc, port PortFunc) []core.Anomaly {
	return d.evaluate(fixes, coverage, port, nil)
}

// EvaluateReporting is Evaluate for a track whose spoofed fixes were removed
// (Interference): reported(a, b) says the vessel transmitted between a and
// b, so that interval is not a blackout.
func (d *DarkGap) EvaluateReporting(fixes []core.Fix, reported func(a, b core.Fix) bool) []core.Anomaly {
	return d.evaluate(fixes, d.coverage, d.port, reported)
}

func (d *DarkGap) evaluate(fixes []core.Fix, coverage CoverageFunc, port PortFunc, reported func(a, b core.Fix) bool) []core.Anomaly {
	tr := sortedFixes(fixes)
	out := []core.Anomaly{}
	n := d.cfg.RecentFixes
	for i := 0; i+1 < len(tr); i++ {
		a, b := tr[i], tr[i+1]
		gap := b.EventTS.Sub(a.EventTS)
		if gap <= d.gapThreshold(tr, i) {
			continue
		}
		if reported != nil && reported(a, b) {
			continue
		}
		if d.atBerth(a, b, port) {
			out = append(out, d.berthFinding(a, b, gap))
			continue
		}
		if i+1 < n || len(tr)-i-1 < n {
			continue
		}
		before, after := tr[i-n+1:i+1], tr[i+1:i+n+1]
		beforeSOG, okBefore := medianSOG(before)
		afterSOG, okAfter := medianSOG(after)
		if !okBefore || !okAfter || beforeSOG < d.cfg.MinEnrouteSOGKn || afterSOG < d.cfg.MinEnrouteSOGKn {
			continue
		}

		cogBefore, ok := lastCOG(before)
		if !ok {
			cogBefore, ok = medianCOG(before)
		}
		if !ok {
			cogBefore = bearingOfWindow(before)
		}
		cogAfter, ok := medianCOG(after)
		if !ok {
			cogAfter, ok = cogAfterFix(after)
		}
		courseChange := math.Abs(core.Wrap180(cogAfter - cogBefore))
		distanceM := core.DistanceM(a.Lat, a.Lon, b.Lat, b.Lon)
		predictedM := beforeSOG / 1.9438444924406 * gap.Seconds()
		projectedLat, projectedLon := destination(a.Lat, a.Lon, cogBefore, predictedM)
		errorM := core.DistanceM(projectedLat, projectedLon, b.Lat, b.Lon)
		alongM, crossM := alongCrossM(a.Lat, a.Lon, cogBefore, b.Lat, b.Lon)
		impliedKn := core.Knots(distanceM / gap.Seconds())

		// These are the course and average speed that would connect the last fix
		// before the gap with the reappearance fix. They explain a projected-
		// position deviation, unlike courseChange above, which is only the
		// observed before/after COG contrast.
		speedDeltaKn := impliedKn - beforeSOG
		requiredCourseDelta := core.Wrap180(
			core.BearingDeg(a.Lat, a.Lon, b.Lat, b.Lon) - cogBefore)

		coverageFraction := pathCoverage(a, b, coverage, d.cfg.SampleStepM)
		coverageOK := coverageFraction >= d.cfg.MinCoverageFraction
		berthStay := port != nil && (portAt(port, a) || portAt(port, b))
		vmax := d.cfg.VMaxKn
		if vmax <= 0 {
			vmax = maxSpeedKn(d.shipType)
		}
		impossible := impliedKn > vmax+5
		teleport := impliedKn > d.cfg.TeleportSpeedKn
		projectionFlag := errorM > math.Max(d.cfg.MinProjectionErrorM, d.cfg.ProjectionErrorFactor*predictedM) &&
			math.Abs(speedDeltaKn) > d.cfg.MinSpeedDeltaKn
		courseFlag := courseChange >= d.cfg.CourseChangeDeg && errorM > d.cfg.CourseErrorM

		gapCode := ""
		switch {
		case !coverageOK:
			gapCode = "GAP_UNCOVERED"
		case impossible:
			gapCode = "GAP_IMPOSSIBLE_SPEED"
		case projectionFlag:
			gapCode = "GAP_PROJECTION_DEVIATION"
		case courseFlag:
			gapCode = "GAP_COURSE_CHANGE"
		}
		code := gapCode
		if teleport {
			code = "TELEPORT"
		}
		if code == "" {
			continue
		}

		gapScore := clamp(math.Log10(gap.Minutes()/30)/math.Log10(24*60/30), 0, 1)
		errorScore := clamp(errorM/100000, 0, 1)
		courseScore := clamp(courseChange/180, 0, 1)
		severity := math.Min(0.95, 0.5*errorScore+0.3*gapScore+0.2*courseScore)
		if impossible {
			severity = math.Max(severity, 0.9)
		}
		if teleport {
			severity = 0.95
		}
		if code == "GAP_UNCOVERED" {
			severity = math.Min(severity, 0.3)
		}
		confidence := 0.55
		if len(before) >= 3 && len(after) >= 3 {
			confidence += 0.15
		}
		if coverageOK {
			confidence += 0.10
		}
		if a.PosAccuracy && b.PosAccuracy {
			confidence += 0.10
		}
		if !coverageOK {
			confidence -= 0.25
		}
		if berthStay {
			confidence -= 0.15
			severity = math.Min(severity, 0.45)
		}

		evidence := map[string]any{
			"gap_s":                     round(gap.Seconds(), 1),
			"from_lat":                  a.Lat,
			"from_lon":                  a.Lon,
			"to_lat":                    b.Lat,
			"to_lon":                    b.Lon,
			"projected_lat":             round(projectedLat, 6),
			"projected_lon":             round(projectedLon, 6),
			"projection_error_km":       round(errorM/1000, 2),
			"along_m":                   round(alongM, 1),
			"cross_m":                   round(crossM, 1),
			"implied_avg_kn":            round(impliedKn, 2),
			"required_speed_delta_kn":   round(speedDeltaKn, 2),
			"required_course_delta_deg": round(requiredCourseDelta, 1),
			"predicted_distance_km":     round(predictedM/1000, 2),
			"sog_before_kn":             round(beforeSOG, 2),
			"sog_after_kn":              round(afterSOG, 2),
			"cog_before_deg":            round(cogBefore, 1),
			"cog_after_deg":             round(cogAfter, 1),
			"course_change_deg":         round(courseChange, 1),
			"coverage_fraction":         round(coverageFraction, 3),
			"coverage_ok":               coverageOK,
			"port_stay":                 berthStay,
			"v_max_kn":                  vmax,
		}
		if teleport {
			// Keep the teleport evidence keys so the reclassified finding uses
			// the same metadata line and map styling as ordinary jumps.
			evidence["distance_m"] = round(distanceM, 1)
			evidence["dt_s"] = round(gap.Seconds(), 1)
			evidence["implied_speed_kn"] = round(impliedKn, 1)
			evidence["teleport_from_gap"] = true
			if gapCode != "" {
				evidence["gap_code_before_teleport"] = gapCode
			}
		}
		summary := fmt.Sprintf("Not observed for %s while underway; reappeared %.1f km from the projected position",
			formatDuration(gap.Seconds()), errorM/1000)
		if courseChange >= d.cfg.CourseChangeDeg {
			summary += fmt.Sprintf(", course changed %.0f°", courseChange)
		}
		if teleport {
			summary += fmt.Sprintf("; implied %.0f kn over the gap (Δ %.1f kn), treated as a teleport",
				impliedKn, speedDeltaKn)
		}
		out = append(out, makeAnomaly(b.MMSI, code, DarkGapVersion, a.EventTS, b.EventTS,
			severity, confidence, summary, evidence))
	}
	return out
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

func cogAfterFix(fixes []core.Fix) (float64, bool) {
	for _, f := range fixes {
		if v, ok := cogValue(f); ok {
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
