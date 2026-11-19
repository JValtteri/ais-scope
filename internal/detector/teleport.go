// Package detector contains pure, versioned detectors. Detectors accept value
// objects and return evidence; they never read databases or make requests.
package detector

import (
	"encoding/json"
	"fmt"
	"math"

	"ais-scope/internal/core"
)

const (
	TeleportDetector = "teleport"
	TeleportVersion  = "teleport-v0.1"
)

// TeleportConfig is intentionally simple for the POC. Production thresholds
// live in detector_config and are calibrated in Phase 3.
type TeleportConfig struct {
	MinImpliedSpeedKn float64
	MinDistanceM      float64
	OutlierSpeedKn    float64
	MaxGapS           float64
}

func DefaultTeleportConfig() TeleportConfig {
	return TeleportConfig{
		MinImpliedSpeedKn: 200,
		MinDistanceM:      1000,
		OutlierSpeedKn:    1000,
		MaxGapS:           12 * 3600,
	}
}

type Teleport struct{ cfg TeleportConfig }

func NewTeleport(cfg TeleportConfig) Teleport {
	if cfg.MinImpliedSpeedKn <= 0 {
		cfg = DefaultTeleportConfig()
	}
	return Teleport{cfg: cfg}
}

// Evaluate inspects consecutive observed fixes. It never interpolates a
// missing position. Fixes must be sorted by EventTS.
func (d Teleport) Evaluate(fixes []core.Fix) []core.Anomaly {
	out := []core.Anomaly{}
	outlierPairs, returnLegs := d.outlierPairs(fixes)
	for i := 0; i+1 < len(fixes); i++ {
		if returnLegs[i] {
			continue // the return to the earlier track is part of the same event
		}
		a, b := fixes[i], fixes[i+1]
		dt := b.EventTS.Sub(a.EventTS).Seconds()
		if dt <= 0 || dt > d.cfg.MaxGapS {
			continue
		}
		distanceM := core.DistanceM(a.Lat, a.Lon, b.Lat, b.Lon)
		if distanceM < d.cfg.MinDistanceM {
			continue
		}
		impliedKn := core.Knots(distanceM / dt)
		if impliedKn < d.cfg.MinImpliedSpeedKn {
			continue
		}

		outlier := outlierPairs[i]
		axisAligned := d.axisAligned(a, b)
		code := "TELEPORT"
		severity := clamp(0.5+(impliedKn-d.cfg.MinImpliedSpeedKn)/2000, 0.5, 0.95)
		confidence := 0.9
		if !a.PosAccuracy || !b.PosAccuracy {
			confidence -= 0.2
		}
		if axisAligned {
			// A single-axis jump is more likely a coordinate bit error.
			code = "POSITION_OUTLIER"
			severity = 0.3
			confidence -= 0.15
		}
		if outlier {
			code = "POSITION_OUTLIER"
			severity = math.Min(severity, 0.35)
			confidence = math.Min(confidence, 0.6)
		}

		evidence := map[string]any{
			"from_lat":                  a.Lat,
			"from_lon":                  a.Lon,
			"to_lat":                    b.Lat,
			"to_lon":                    b.Lon,
			"distance_m":                round(distanceM, 1),
			"dt_s":                      round(dt, 1),
			"implied_speed_kn":          round(impliedKn, 1),
			"reported_sog_kn":           floatValue(b.SOG),
			"axis_aligned":              axisAligned,
			"next_fix_confirms_outlier": outlier,
			"position_accuracy":         a.PosAccuracy && b.PosAccuracy,
			"detector":                  TeleportDetector,
		}
		raw, _ := json.Marshal(evidence)
		out = append(out, core.Anomaly{
			MMSI:            b.MMSI,
			Code:            code,
			DetectorVersion: TeleportVersion,
			StartedAt:       a.EventTS,
			EndedAt:         b.EventTS,
			Severity:        round(severity, 3),
			Confidence:      round(clamp(confidence, 0.1, 0.95), 3),
			Summary: fmt.Sprintf("%s in %s implies %.0f kn between observed positions",
				formatDistance(distanceM), formatDuration(dt), impliedKn),
			Evidence: raw,
		})
	}
	return out
}

// outlierPairs detects a single bad fix followed by a return to the earlier
// track. Both legs are downgraded: the jump out and the jump back describe the
// same suspicious fix, not two independent events.
func (d Teleport) outlierPairs(fixes []core.Fix) ([]bool, []bool) {
	out := make([]bool, len(fixes))
	returnLeg := make([]bool, len(fixes))
	for i := 0; i+2 < len(fixes); i++ {
		a, b, c := fixes[i], fixes[i+1], fixes[i+2]
		dtBack := c.EventTS.Sub(b.EventTS).Seconds()
		if dtBack <= 0 || dtBack > 1800 {
			continue
		}
		backM := core.DistanceM(b.Lat, b.Lon, c.Lat, c.Lon)
		aroundM := core.DistanceM(a.Lat, a.Lon, c.Lat, c.Lon)
		if backM > d.cfg.MinDistanceM && aroundM < 2*d.cfg.MinDistanceM {
			out[i] = true
			returnLeg[i+1] = true
		}
	}
	return out, returnLeg
}

func (d Teleport) axisAligned(a, b core.Fix) bool {
	return math.Abs(a.Lat-b.Lat) < 1e-7 || math.Abs(a.Lon-b.Lon) < 1e-7
}

func formatDistance(m float64) string {
	if m >= 1000 {
		return fmt.Sprintf("%.1f km", m/1000)
	}
	return fmt.Sprintf("%.0f m", m)
}

func formatDuration(s float64) string {
	if s >= 60 {
		return fmt.Sprintf("%.0f min", s/60)
	}
	return fmt.Sprintf("%.0f s", s)
}

func clamp(v, min, max float64) float64 {
	if v < min {
		return min
	}
	if v > max {
		return max
	}
	return v
}

func round(v float64, digits int) float64 {
	factor := math.Pow10(digits)
	return math.Round(v*factor) / factor
}

func floatValue(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}
