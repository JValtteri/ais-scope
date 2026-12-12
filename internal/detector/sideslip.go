package detector

import (
	"fmt"
	"math"
	"time"

	"ais-scope/internal/core"
)

const (
	SideslipDetector = "sideslip"
	SideslipVersion  = "sideslip-v0.1"
)

type SideslipConfig struct {
	Window               time.Duration
	MinFixes             int
	MinCrabDeg           float64
	MinSpeedKn           float64
	MinUnderwaySOGKn     float64
	MinLateralM          float64
	MaxROTDegMin         float64
	MaxCOGChangeDeg      float64
	MinDuration          time.Duration
	ConstantBiasStdDeg   float64
	ConstantBiasDuration time.Duration
}

func DefaultSideslipConfig() SideslipConfig {
	return SideslipConfig{
		Window:               10 * time.Minute,
		MinFixes:             5,
		MinCrabDeg:           30,
		MinSpeedKn:           4,
		MinUnderwaySOGKn:     1,
		MinLateralM:          500,
		MaxROTDegMin:         20,
		MaxCOGChangeDeg:      30,
		MinDuration:          10 * time.Minute,
		ConstantBiasStdDeg:   5,
		ConstantBiasDuration: 6 * time.Hour,
	}
}

type Sideslip struct {
	cfg  SideslipConfig
	port PortFunc
}

func NewSideslip(cfg SideslipConfig) *Sideslip {
	if cfg.Window <= 0 {
		cfg = DefaultSideslipConfig()
	}
	if cfg.MinFixes < 3 {
		cfg.MinFixes = DefaultSideslipConfig().MinFixes
	}
	return &Sideslip{cfg: cfg}
}

func (d *Sideslip) WithPort(fn PortFunc) *Sideslip { d.port = fn; return d }

// notUnderway suppresses heading-offset findings for anchored, moored, or
// aground vessels. A stationary vessel can drift sideways at under a knot,
// which looks like crab but carries no suspicious meaning. A single stale
// status in an otherwise underway window is not enough to suppress a finding.
func (d *Sideslip) notUnderway(fixes []core.Fix) bool {
	sog, ok := medianSOG(fixes)
	if !ok || sog < d.cfg.MinUnderwaySOGKn {
		return true
	}
	reported, stationary := 0, 0
	for _, f := range fixes {
		if f.NavStatus == nil {
			continue
		}
		reported++
		switch *f.NavStatus {
		case 1, 5, 6: // at anchor, moored, aground
			stationary++
		}
	}
	return reported > 0 && stationary*2 > reported
}

// Evaluate finds sustained crab angles. A long, stable offset is reported as
// a possible compass installation error instead of a strong suspicion.
func (d *Sideslip) Evaluate(fixes []core.Fix) []core.Anomaly {
	return d.evaluate(fixes, 0, false)
}

// EvaluateWithBaseline is Evaluate for a live window that is shorter than
// ConstantBiasDuration. base is the vessel's long heading-offset statistic;
// when it shows a constant offset, crab angles are measured from that offset
// instead of from zero, so a misaligned compass does not read as sideslip
// (finding A4).
func (d *Sideslip) EvaluateWithBaseline(fixes []core.Fix, base HeadingBaseline) []core.Anomaly {
	offset, ok := base.constantOffset(d.cfg)
	return d.evaluate(fixes, offset, ok)
}

func (d *Sideslip) evaluate(fixes []core.Fix, offset float64, hasOffset bool) []core.Anomaly {
	tr := sortedFixes(fixes)
	if len(tr) < d.cfg.MinFixes {
		return []core.Anomaly{}
	}
	if bias, std, signed := d.constantBias(tr); bias {
		return []core.Anomaly{d.biasFinding(tr, std, signed)}
	}

	out := []core.Anomaly{}
	var lastEnd time.Time
	for i := d.cfg.MinFixes - 1; i < len(tr); i++ {
		last := tr[i]
		if !lastEnd.IsZero() && last.EventTS.Before(lastEnd.Add(d.cfg.Window/2)) {
			continue
		}
		if portAt(d.port, last) {
			continue
		}
		window := windowEndingAt(tr, i, d.cfg.Window, d.cfg.MinFixes)
		// Underway is judged per window: over a long track a vessel that was
		// moored for hours would otherwise never be checked once it sails.
		if len(window) < d.cfg.MinFixes || d.notUnderway(window) {
			continue
		}
		crabs, signedCrabs := crabAngles(window)
		if hasOffset {
			crabs, signedCrabs = relativeCrabs(signedCrabs, offset)
		}
		if len(crabs) < d.cfg.MinFixes {
			continue
		}
		sog, ok := medianSOG(window)
		if !ok || sog < d.cfg.MinSpeedKn {
			continue
		}
		if turnOrPort(window, d.cfg.MaxROTDegMin, d.cfg.MaxCOGChangeDeg) {
			continue
		}
		medianAbs := median(crabs)
		if medianAbs < d.cfg.MinCrabDeg {
			continue
		}
		first := window[0]
		duration := last.EventTS.Sub(first.EventTS)
		if duration < d.cfg.MinDuration {
			continue
		}
		distanceM := core.DistanceM(first.Lat, first.Lon, last.Lat, last.Lon)
		lateralM := distanceM * math.Sin(medianAbs*math.Pi/180)
		if lateralM < d.cfg.MinLateralM {
			continue
		}
		finding := d.finding(window, medianAbs, signedCrabs, sog, lateralM, duration, false)
		if hasOffset {
			finding = withEvidence(finding, "baseline_offset_deg", round(offset, 2))
		}
		out = append(out, finding)
		lastEnd = last.EventTS
	}
	return out
}

func (d *Sideslip) constantBias(tr []core.Fix) (bool, float64, float64) {
	if d.notUnderway(tr) || tr[len(tr)-1].EventTS.Sub(tr[0].EventTS) < d.cfg.ConstantBiasDuration {
		return false, 0, 0
	}
	crabs, signed := crabAngles(tr)
	if len(crabs) < d.cfg.MinFixes || median(crabs) < d.cfg.MinCrabDeg {
		return false, 0, 0
	}
	std := stdDev(signed)
	if std >= d.cfg.ConstantBiasStdDeg {
		return false, 0, 0
	}
	if turnOrPort(tr, d.cfg.MaxROTDegMin, d.cfg.MaxCOGChangeDeg) {
		return false, 0, 0
	}
	return true, std, mean(signed)
}

// relativeCrabs re-measures signed crab angles from a baseline offset.
func relativeCrabs(signed []float64, offset float64) (abs, rel []float64) {
	for _, v := range signed {
		r := core.Wrap180(v - offset)
		rel = append(rel, r)
		abs = append(abs, math.Abs(r))
	}
	return abs, rel
}

func crabAngles(fixes []core.Fix) (abs, signed []float64) {
	for _, f := range fixes {
		cog, okCOG := cogValue(f)
		heading, okHeading := headingValue(f)
		if !okCOG || !okHeading {
			continue
		}
		crab := core.Wrap180(cog - heading)
		signed = append(signed, crab)
		abs = append(abs, math.Abs(crab))
	}
	return abs, signed
}

func windowEndingAt(tr []core.Fix, end int, window time.Duration, minFixes int) []core.Fix {
	start := end
	for start > 0 && tr[end].EventTS.Sub(tr[start-1].EventTS) <= window {
		start--
	}
	if end-start+1 < minFixes {
		return nil
	}
	return tr[start : end+1]
}

func turnOrPort(fixes []core.Fix, maxROT, maxCOGChange float64) bool {
	for _, f := range fixes {
		if rot, ok := rotValue(f); ok && math.Abs(rot) >= maxROT {
			return true
		}
	}
	firstCOG, okFirst := cogValue(fixes[0])
	lastCOG, okLast := cogValue(fixes[len(fixes)-1])
	if okFirst && okLast && math.Abs(core.Wrap180(lastCOG-firstCOG)) >= maxCOGChange {
		return true
	}
	return false
}

func (d *Sideslip) finding(window []core.Fix, medianAbs float64, signed []float64, sog, lateralM float64, duration time.Duration, bias bool) core.Anomaly {
	first, last := window[0], window[len(window)-1]
	maxAbs := 0.0
	for _, v := range signed {
		if math.Abs(v) > maxAbs {
			maxAbs = math.Abs(v)
		}
	}
	angScore := clamp((medianAbs-d.cfg.MinCrabDeg)/45, 0, 1)
	offsetScore := clamp(lateralM/3000, 0, 1)
	severity := math.Min(0.95, 0.45+0.35*angScore+0.20*offsetScore)
	confidence := 0.6
	allHeading := true
	allAccurate := true
	for _, f := range window {
		if _, ok := headingValue(f); !ok {
			allHeading = false
		}
		if !f.PosAccuracy {
			allAccurate = false
		}
	}
	if allHeading {
		confidence += 0.15
	}
	if allAccurate {
		confidence += 0.10
	}
	if len(signed) < len(window) {
		confidence -= 0.2
	}
	code := "SIDESLIP"
	summary := fmt.Sprintf("Heading and course differ by %.0f° for %s at %.1f kn (≈ %.1f km lateral offset)",
		medianAbs, formatDuration(duration.Seconds()), sog, lateralM/1000)
	evidence := map[string]any{
		"median_crab_deg":   round(medianAbs, 2),
		"max_crab_deg":      round(maxAbs, 2),
		"signed_mean_deg":   round(mean(signed), 2),
		"duration_s":        round(duration.Seconds(), 1),
		"sog_kn":            round(sog, 2),
		"lateral_offset_m":  round(lateralM, 1),
		"heading_available": len(signed) == len(window),
		"constant_bias":     bias,
		"from_lat":          first.Lat,
		"from_lon":          first.Lon,
		"to_lat":            last.Lat,
		"to_lon":            last.Lon,
	}
	return makeAnomaly(last.MMSI, code, SideslipVersion, first.EventTS, last.EventTS,
		severity, confidence, summary, evidence)
}

func (d *Sideslip) biasFinding(tr []core.Fix, std, signed float64) core.Anomaly {
	crabs, _ := crabAngles(tr)
	medianAbs := median(crabs)
	first, last := tr[0], tr[len(tr)-1]
	sog, _ := medianSOG(tr)
	distanceM := core.DistanceM(first.Lat, first.Lon, last.Lat, last.Lon)
	evidence := map[string]any{
		"median_crab_deg":  round(medianAbs, 2),
		"crab_std_deg":     round(std, 2),
		"signed_mean_deg":  round(signed, 2),
		"duration_s":       round(last.EventTS.Sub(first.EventTS).Seconds(), 1),
		"sog_kn":           round(sog, 2),
		"lateral_offset_m": round(distanceM*math.Sin(medianAbs*math.Pi/180), 1),
		"constant_bias":    true,
		"note":             "possible compass or installation error",
	}
	summary := fmt.Sprintf("Persistent %.0f° heading offset for %s; possible compass installation error",
		medianAbs, formatDuration(last.EventTS.Sub(first.EventTS).Seconds()))
	return makeAnomaly(last.MMSI, "HEADING_OFFSET_PERSISTENT", SideslipVersion,
		first.EventTS, last.EventTS, 0.35, 0.6, summary, evidence)
}
