package detector

import (
	"fmt"
	"math"
	"time"

	"ais-scope/internal/core"
)

const (
	SpeedChangeDetector = "speed_change"
	SpeedChangeVersion  = "speed_change-v0.2"
)

// SpeedChangeConfig controls the sharp speed-change detector. The type limit
// is applied through WithShipType; unknown types use the "other" limit.
type SpeedChangeConfig struct {
	Window          time.Duration
	MinSamples      int
	MaxDeltaKn      float64
	MinSOGBeforeKn  float64
	MaxROTDegMin    float64
	CorroborationKn float64
	ShipType        *int
}

func DefaultSpeedChangeConfig() SpeedChangeConfig {
	return SpeedChangeConfig{
		Window:          5 * time.Minute,
		MinSamples:      3,
		MaxDeltaKn:      12,
		MinSOGBeforeKn:  2,
		MaxROTDegMin:    20,
		CorroborationKn: 2,
	}
}

type SpeedChange struct {
	cfg      SpeedChangeConfig
	shipType *int
	port     PortFunc
}

func NewSpeedChange(cfg SpeedChangeConfig) *SpeedChange {
	if cfg.Window <= 0 {
		cfg = DefaultSpeedChangeConfig()
	}
	if cfg.MinSamples < 2 {
		cfg.MinSamples = DefaultSpeedChangeConfig().MinSamples
	}
	return &SpeedChange{cfg: cfg, shipType: cfg.ShipType}
}

func (d *SpeedChange) WithShipType(code *int) *SpeedChange { d.shipType = code; return d }

func (d *SpeedChange) WithPort(fn PortFunc) *SpeedChange { d.port = fn; return d }

// Evaluate is EvaluateClass for a vessel of unknown class (or the type set
// with WithShipType).
func (d *SpeedChange) Evaluate(fixes []core.Fix) []core.Anomaly {
	return d.EvaluateClass(fixes, VesselClass{})
}

// EvaluateClass compares median-filtered SOG before and after each candidate
// fix. The trigger is a change larger than the vessel can make in Window
// under its own power (speedChangeLimitKnMin: by length where known, else by
// type), capped at MaxDeltaKn. A drop into a stop that the vessel reports as
// at anchor (nav status 1) is left to AnchorDrop.
func (d *SpeedChange) EvaluateClass(fixes []core.Fix, class VesselClass) []core.Anomaly {
	if class.ShipType == nil {
		class.ShipType = d.shipType
	}
	tr := sortedFixes(fixes)
	if len(tr) < 2*d.cfg.MinSamples {
		return []core.Anomaly{}
	}
	filtered := medianFilterSOG(tr)
	out := []core.Anomaly{}
	var lastEnd time.Time
	for i := 0; i < len(tr); i++ {
		if !lastEnd.IsZero() && tr[i].EventTS.Before(lastEnd.Add(d.cfg.Window/2)) {
			continue
		}
		if portAt(d.port, tr[i]) {
			continue
		}
		before := windowBefore(tr, filtered, i, d.cfg.Window, d.cfg.MinSamples)
		after := windowAfter(tr, filtered, i, d.cfg.Window, d.cfg.MinSamples)
		if len(before.values) < d.cfg.MinSamples || len(after.values) < d.cfg.MinSamples {
			continue
		}
		sogBefore, sogAfter := median(before.values), median(after.values)
		delta := math.Abs(sogAfter - sogBefore)
		limit := speedChangeLimitKnMin(class)
		threshold := math.Min(d.cfg.MaxDeltaKn, limit*5)
		if threshold <= 0 || delta < threshold || sogBefore <= d.cfg.MinSOGBeforeKn {
			continue
		}
		// Require the filtered samples immediately around the candidate to
		// straddle the change. Without this guard a median-filtered window can
		// report a change one fix early, before the positions corroborate it.
		if i == 0 || i+1 >= len(filtered) ||
			math.Abs(filtered[i+1]-filtered[i-1]) < threshold {
			continue
		}
		if rotTooHigh(before.last, d.cfg.MaxROTDegMin) ||
			rotTooHigh(after.first, d.cfg.MaxROTDegMin) ||
			rotTooHigh(tr[i], d.cfg.MaxROTDegMin) {
			continue
		}

		beforeDist := core.DistanceM(before.first.Lat, before.first.Lon, before.last.Lat, before.last.Lon)
		afterDist := core.DistanceM(after.first.Lat, after.first.Lon, after.last.Lat, after.last.Lon)
		beforeActual := speedKn(beforeDist, before.last.EventTS.Sub(before.first.EventTS))
		afterActual := speedKn(afterDist, after.last.EventTS.Sub(after.first.EventTS))
		corroborated := math.Abs(afterActual-beforeActual) >= math.Max(d.cfg.CorroborationKn, threshold/2)

		code := SpeedDropCode
		if sogAfter > sogBefore {
			code = "SPEED_SPIKE"
		} else if after.anchored {
			continue // an anchor drop, judged by AnchorDrop
		}
		ratio := delta / threshold
		base := 0.35 + 0.30*math.Min(1, (ratio-1)/2)
		severity := base
		if !corroborated {
			code = "SPEED_INCONSISTENT_WITH_TRACK"
			severity = math.Min(0.35, base*0.6)
		}
		confidence := 0.6 + 0.15*boolNumber(corroborated)
		if len(before.values) >= 5 && len(after.values) >= 5 {
			confidence += 0.1
		}

		rot, hasROT := rotValue(tr[i])
		evidence := map[string]any{
			"sog_before_kn":       round(sogBefore, 2),
			"sog_after_kn":        round(sogAfter, 2),
			"delta_kn":            round(delta, 2),
			"threshold_kn":        round(threshold, 2),
			"acceleration_kn_min": round(delta/(d.cfg.Window.Minutes()), 2),
			"type_limit_kn_min":   limit,
			"rot_deg_min":         nil,
			"corroborated":        corroborated,
			"distance_before_m":   round(beforeDist, 1),
			"distance_after_m":    round(afterDist, 1),
			"actual_before_kn":    round(beforeActual, 2),
			"actual_after_kn":     round(afterActual, 2),
			"transition_lat":      tr[i].Lat,
			"transition_lon":      tr[i].Lon,
		}
		if hasROT {
			evidence["rot_deg_min"] = round(rot, 2)
		}
		anchorEvidence(evidence, before.last.Lat, before.last.Lon, tr[i].Lat, tr[i].Lon)
		summary := fmt.Sprintf("Speed %.1f → %.1f kn in about %.0f min (%.1f kn/min; limit %.1f)",
			sogBefore, sogAfter, d.cfg.Window.Minutes(), delta/d.cfg.Window.Minutes(), limit)
		out = append(out, makeAnomaly(tr[i].MMSI, code, SpeedChangeVersion,
			before.first.EventTS, after.last.EventTS, severity, confidence, summary, evidence))
		lastEnd = after.last.EventTS
	}
	return out
}

type sogWindow struct {
	values   []float64
	first    core.Fix
	last     core.Fix
	anchored bool // a fix reports nav status 1 (at anchor)
}

func windowBefore(tr []core.Fix, filtered []float64, i int, window time.Duration, max int) sogWindow {
	out := sogWindow{}
	for j := i - 1; j >= 0 && len(out.values) < max; j-- {
		if tr[i].EventTS.Sub(tr[j].EventTS) > window {
			break
		}
		if math.IsNaN(filtered[j]) {
			continue
		}
		out.values = append(out.values, filtered[j])
		if out.first.EventTS.IsZero() || tr[j].EventTS.Before(out.first.EventTS) {
			out.first = tr[j]
		}
		if out.last.EventTS.IsZero() || tr[j].EventTS.After(out.last.EventTS) {
			out.last = tr[j]
		}
	}
	return out
}

func windowAfter(tr []core.Fix, filtered []float64, i int, window time.Duration, max int) sogWindow {
	out := sogWindow{}
	for j := i + 1; j < len(tr) && len(out.values) < max; j++ {
		if tr[j].EventTS.Sub(tr[i].EventTS) > window {
			break
		}
		if math.IsNaN(filtered[j]) {
			continue
		}
		out.values = append(out.values, filtered[j])
		if out.first.EventTS.IsZero() {
			out.first = tr[j]
		}
		out.last = tr[j]
		if tr[j].NavStatus != nil && *tr[j].NavStatus == 1 {
			out.anchored = true
		}
	}
	return out
}

// medianFilterSOG replaces each SOG with the median of its five-sample
// neighbourhood. Missing values are ignored; NaN marks an unusable sample.
func medianFilterSOG(tr []core.Fix) []float64 {
	out := make([]float64, len(tr))
	for i := range tr {
		values := []float64{}
		lo, hi := i-2, i+2
		if lo < 0 {
			lo = 0
		}
		if hi >= len(tr) {
			hi = len(tr) - 1
		}
		for j := lo; j <= hi; j++ {
			if v, ok := sogValue(tr[j]); ok {
				values = append(values, v)
			}
		}
		if len(values) == 0 {
			out[i] = math.NaN()
		} else {
			out[i] = median(values)
		}
	}
	return out
}

func rotTooHigh(f core.Fix, limit float64) bool {
	rot, ok := rotValue(f)
	return ok && math.Abs(rot) >= limit
}

func speedKn(distanceM float64, dt time.Duration) float64 {
	if dt <= 0 {
		return 0
	}
	return core.Knots(distanceM / dt.Seconds())
}

func boolNumber(v bool) float64 {
	if v {
		return 1
	}
	return 0
}
