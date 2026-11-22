package detector

import (
	"fmt"
	"math"
	"time"

	"ais-scope/internal/core"
)

const (
	MotionDetector = "motion_inconsistent"
	MotionVersion  = "motion_inconsistent-v0.1"
)

type MotionConfig struct {
	Window           time.Duration
	MinFixes         int
	MinSpeedErrorKn  float64
	MinDirectionDeg  float64
	MinActualSpeedKn float64
	MaxFixGap        time.Duration
	MaxROTDegMin     float64
	MaxCOGChangeDeg  float64
}

func DefaultMotionConfig() MotionConfig {
	return MotionConfig{
		Window:           10 * time.Minute,
		MinFixes:         5,
		MinSpeedErrorKn:  3,
		MinDirectionDeg:  30,
		MinActualSpeedKn: 3,
		MaxFixGap:        2 * time.Minute,
		MaxROTDegMin:     20,
		MaxCOGChangeDeg:  30,
	}
}

type MotionInconsistent struct {
	cfg  MotionConfig
	port PortFunc
}

func NewMotionInconsistent(cfg MotionConfig) *MotionInconsistent {
	if cfg.Window <= 0 {
		cfg = DefaultMotionConfig()
	}
	if cfg.MinFixes < 3 {
		cfg.MinFixes = DefaultMotionConfig().MinFixes
	}
	return &MotionInconsistent{cfg: cfg}
}

func (d *MotionInconsistent) WithPort(fn PortFunc) *MotionInconsistent { d.port = fn; return d }

// Evaluate compares the reported SOG/COG vector with the displacement over
// the same window. Unlike sideslip it does not require heading data.
func (d *MotionInconsistent) Evaluate(fixes []core.Fix) []core.Anomaly {
	tr := sortedFixes(fixes)
	if len(tr) < d.cfg.MinFixes {
		return []core.Anomaly{}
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
		if len(window) < d.cfg.MinFixes || d.hasGap(window) {
			continue
		}
		if turnOrPort(window, d.cfg.MaxROTDegMin, d.cfg.MaxCOGChangeDeg) {
			continue
		}
		first := window[0]
		duration := last.EventTS.Sub(first.EventTS)
		if duration <= 0 {
			continue
		}
		distanceM := core.DistanceM(first.Lat, first.Lon, last.Lat, last.Lon)
		actualSpeed := speedKn(distanceM, duration)
		actualBearing := core.BearingDeg(first.Lat, first.Lon, last.Lat, last.Lon)
		reportedSOG, okSOG := medianSOG(window)
		reportedCOG, okCOG := medianCOG(window)
		speedError := math.Abs(actualSpeed - reportedSOG)
		dirError := math.Abs(core.Wrap180(actualBearing - reportedCOG))
		speedMismatch := okSOG && speedError >= d.cfg.MinSpeedErrorKn
		directionMismatch := okCOG && dirError >= d.cfg.MinDirectionDeg && actualSpeed >= d.cfg.MinActualSpeedKn
		if !speedMismatch && !directionMismatch {
			continue
		}

		severity := clamp(0.45+0.25*clamp(speedError/10, 0, 1)+0.10*clamp(dirError/90, 0, 1), 0.45, 0.8)
		confidence := clamp(0.6+0.1*boolNumber(speedMismatch)+0.1*boolNumber(directionMismatch)+
			0.05*boolNumber(len(window) >= 5), 0.6, 0.85)
		codes := []string{}
		if speedMismatch {
			codes = append(codes, "MOTION_SPEED_MISMATCH")
		}
		if directionMismatch {
			codes = append(codes, "MOTION_DIRECTION_MISMATCH")
		}
		evidence := map[string]any{
			"actual_speed_kn":     round(actualSpeed, 2),
			"reported_sog_kn":     round(reportedSOG, 2),
			"speed_error_kn":      round(speedError, 2),
			"actual_bearing_deg":  round(actualBearing, 1),
			"reported_cog_deg":    round(reportedCOG, 1),
			"direction_error_deg": round(dirError, 1),
			"distance_m":          round(distanceM, 1),
			"duration_s":          round(duration.Seconds(), 1),
			"from_lat":            first.Lat,
			"from_lon":            first.Lon,
			"to_lat":              last.Lat,
			"to_lon":              last.Lon,
		}
		for _, code := range codes {
			summary := fmt.Sprintf("Reported motion disagrees with %.1f km of displacement over %s",
				distanceM/1000, formatDuration(duration.Seconds()))
			out = append(out, makeAnomaly(last.MMSI, code, MotionVersion,
				first.EventTS, last.EventTS, severity, confidence, summary, evidence))
		}
		lastEnd = last.EventTS
	}
	return out
}

func (d *MotionInconsistent) hasGap(window []core.Fix) bool {
	for i := 1; i < len(window); i++ {
		if window[i].EventTS.Sub(window[i-1].EventTS) > d.cfg.MaxFixGap {
			return true
		}
	}
	return false
}
