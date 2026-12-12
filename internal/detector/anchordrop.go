package detector

import (
	"fmt"
	"math"
	"time"

	"ais-scope/internal/core"
)

const (
	AnchorDropDetector = "anchor_drop"
	AnchorDropVersion  = "anchor_drop-v0.1"
	AnchorDropCode     = "ANCHOR_DROP"
	SpeedDropCode      = "SPEED_DROP"
)

// AnchorDropConfig describes a vessel that stops abruptly in open water and
// then behaves like a ship at anchor (plan step 4, finding A5).
type AnchorDropConfig struct {
	// CruiseWindow is how far before the stop the cruising speed is taken
	// from: the highest 5-minute median SOG in it.
	CruiseWindow    time.Duration
	MinCruiseSOGKn  float64
	MaxStopSOGKn    float64
	MaxDropDuration time.Duration
	// MinDecelRatio is the observed deceleration as a fraction of what the
	// vessel can do (speedChangeLimitKnMin). Routine slowing for an
	// anchorage is a few tenths of a knot per minute, well below it.
	MinDecelRatio float64
	// StopFixes is how many fixes after the stop must stay below
	// MaxStopSOGKn (median) before the stop is believed.
	StopFixes int
	// CorroborateWithin bounds the wait for nav status 1 (at anchor) or a
	// heading swing of at least MinSwingDeg while stopped.
	CorroborateWithin time.Duration
	MinSwingDeg       float64
	MinHarbourDistM   float64
}

func DefaultAnchorDropConfig() AnchorDropConfig {
	return AnchorDropConfig{
		CruiseWindow:      20 * time.Minute,
		MinCruiseSOGKn:    5,
		MaxStopSOGKn:      2,
		MaxDropDuration:   15 * time.Minute,
		MinDecelRatio:     0.4,
		StopFixes:         3,
		CorroborateWithin: 30 * time.Minute,
		MinSwingDeg:       30,
		MinHarbourDistM:   5000,
	}
}

// AnchorDrop flags a sudden stop away from harbour that is corroborated as
// anchoring. Without corroboration it stays silent: a quick stop alone is
// SPEED_DROP's business when it exceeds what the ship can do.
type AnchorDrop struct {
	cfg     AnchorDropConfig
	port    PortFunc
	harbour HarbourFunc
}

func NewAnchorDrop(cfg AnchorDropConfig) *AnchorDrop {
	def := DefaultAnchorDropConfig()
	if cfg.CruiseWindow <= 0 {
		cfg = def
	}
	if cfg.StopFixes < 1 {
		cfg.StopFixes = def.StopFixes
	}
	return &AnchorDrop{cfg: cfg, harbour: HarbourDistanceM}
}

func (d *AnchorDrop) WithPort(fn PortFunc) *AnchorDrop { d.port = fn; return d }

func (d *AnchorDrop) WithHarbour(fn HarbourFunc) *AnchorDrop { d.harbour = fn; return d }

// Evaluate is EvaluateClass for a vessel of unknown class.
func (d *AnchorDrop) Evaluate(fixes []core.Fix) []core.Anomaly {
	return d.EvaluateClass(fixes, VesselClass{})
}

// EvaluateClass finds anchor drops. Each finding ends on the fix that decides
// it (the later of the stop being confirmed and the first corroborating
// fix). Every value it uses at a fix depends only on that fix and earlier
// ones (the SOG filter is a trailing median), so a live window produces the
// finding on its deciding fix, exactly once, and later windows agree.
func (d *AnchorDrop) EvaluateClass(fixes []core.Fix, class VesselClass) []core.Anomaly {
	tr := sortedFixes(fixes)
	if len(tr) < d.cfg.StopFixes+6 {
		return []core.Anomaly{}
	}
	filtered := trailingMedianSOG(tr, 3)
	limit := speedChangeLimitKnMin(class)
	out := []core.Anomaly{}
	for s := 1; s < len(tr); s++ {
		if math.IsNaN(filtered[s]) || filtered[s] >= d.cfg.MaxStopSOGKn ||
			math.IsNaN(filtered[s-1]) || filtered[s-1] < d.cfg.MaxStopSOGKn {
			continue
		}
		if a, ok := d.atStop(tr, filtered, s, limit, class); ok {
			out = append(out, a)
		}
	}
	return out
}

// atStop judges the stop at index s, the first fix below MaxStopSOGKn.
func (d *AnchorDrop) atStop(tr []core.Fix, filtered []float64, s int, limit float64, class VesselClass) (core.Anomaly, bool) {
	stop := tr[s]
	cruise, ok := d.cruiseSOG(tr, filtered, s)
	if !ok || cruise < d.cfg.MinCruiseSOGKn {
		return core.Anomaly{}, false
	}
	// u is the last fix still at 80% of cruising speed; the drop runs from
	// there to the stop, and nothing in between may already be stopped.
	u := -1
	for j := s - 1; j >= 0 && stop.EventTS.Sub(tr[j].EventTS) <= d.cfg.MaxDropDuration; j-- {
		if !math.IsNaN(filtered[j]) && filtered[j] >= 0.8*cruise {
			u = j
			break
		}
	}
	if u < 0 {
		return core.Anomaly{}, false
	}
	dropFor := stop.EventTS.Sub(tr[u].EventTS)
	if dropFor <= 0 {
		return core.Anomaly{}, false
	}
	decel := (filtered[u] - filtered[s]) / dropFor.Minutes()
	ratio := decel / limit
	if ratio < d.cfg.MinDecelRatio {
		return core.Anomaly{}, false
	}
	// Underway before the drop: an anchored ship's SOG noise is not a drop.
	if stationaryByStatus(fixesBetween(tr, tr[u].EventTS.Add(-5*time.Minute), tr[u].EventTS)) {
		return core.Anomaly{}, false
	}
	if portAt(d.port, stop) {
		return core.Anomaly{}, false
	}
	harbourDistance := math.Inf(1)
	if d.harbour != nil {
		harbourDistance = d.harbour(stop.Lat, stop.Lon, stop.EventTS)
		if harbourDistance < d.cfg.MinHarbourDistM {
			return core.Anomaly{}, false
		}
	}

	// Stopped, then corroborated, all within CorroborateWithin.
	confirmed := -1
	navAt, swingAt := -1, -1
	headings := []float64{}
	stopped := []float64{}
	for j := s; j < len(tr) && tr[j].EventTS.Sub(stop.EventTS) <= d.cfg.CorroborateWithin; j++ {
		if !math.IsNaN(filtered[j]) {
			if filtered[j] >= d.cfg.MaxStopSOGKn+1 {
				return core.Anomaly{}, false // under way again: not a stop
			}
			stopped = append(stopped, filtered[j])
		}
		if confirmed < 0 && j-s+1 >= d.cfg.StopFixes && median(stopped) < d.cfg.MaxStopSOGKn {
			confirmed = j
		}
		if navAt < 0 && tr[j].NavStatus != nil && *tr[j].NavStatus == 1 {
			navAt = j
		}
		if h, ok := headingValue(tr[j]); ok {
			headings = append(headings, h)
			if swingAt < 0 && circularRangeDeg(headings) >= d.cfg.MinSwingDeg {
				swingAt = j
			}
		}
		corroborated := navAt >= 0 || swingAt >= 0
		if confirmed >= 0 && corroborated {
			return d.finding(tr, filtered, u, s, j, cruise, decel, limit, ratio,
				navAt >= 0, swingAt >= 0, circularRangeDeg(headings), harbourDistance, class), true
		}
	}
	return core.Anomaly{}, false
}

// cruiseSOG is the highest 5-minute median of filtered SOG in the
// CruiseWindow before fix s.
func (d *AnchorDrop) cruiseSOG(tr []core.Fix, filtered []float64, s int) (float64, bool) {
	best, found := 0.0, false
	for j := s - 1; j >= 0 && tr[s].EventTS.Sub(tr[j].EventTS) <= d.cfg.CruiseWindow; j-- {
		values := []float64{}
		for k := j; k >= 0 && tr[j].EventTS.Sub(tr[k].EventTS) <= 5*time.Minute; k-- {
			if !math.IsNaN(filtered[k]) {
				values = append(values, filtered[k])
			}
		}
		if len(values) >= 3 {
			found = true
			best = math.Max(best, median(values))
		}
	}
	return best, found
}

func (d *AnchorDrop) finding(tr []core.Fix, filtered []float64, u, s, decided int,
	cruise, decel, limit, ratio float64, nav, swing bool, swingDeg, harbourDistance float64, class VesselClass) core.Anomaly {
	start, stop, end := tr[u], tr[s], tr[decided]
	ratioScore := clamp((ratio-d.cfg.MinDecelRatio)/(1.5-d.cfg.MinDecelRatio), 0, 1)
	severity := 0.55 + 0.25*ratioScore
	confidence := 0.6
	corroboration := "heading_swing"
	switch {
	case nav && swing:
		corroboration = "nav_status_and_heading_swing"
		severity += 0.1
		confidence += 0.2
	case nav:
		corroboration = "nav_status"
		confidence += 0.1
	default:
		confidence += 0.05
	}
	evidence := map[string]any{
		"cruise_sog_kn":       round(cruise, 2),
		"sog_before_kn":       round(filtered[u], 2),
		"sog_after_kn":        round(filtered[s], 2),
		"drop_duration_min":   round(stop.EventTS.Sub(start.EventTS).Minutes(), 1),
		"deceleration_kn_min": round(decel, 2),
		"decel_limit_kn_min":  round(limit, 2),
		"decel_ratio":         round(ratio, 2),
		"nav_status_anchor":   nav,
		"heading_swing_deg":   round(swingDeg, 1),
		"corroboration":       corroboration,
		"stopped_at":          stop.EventTS.UTC().Format(time.RFC3339),
		"harbour_distance_m":  nil,
		"length_m":            nil,
		"ship_type":           nil,
	}
	if !math.IsInf(harbourDistance, 0) {
		evidence["harbour_distance_m"] = round(harbourDistance, 0)
	}
	if class.LengthM > 0 {
		evidence["length_m"] = class.LengthM
	}
	if class.ShipType != nil {
		evidence["ship_type"] = *class.ShipType
	}
	anchorEvidence(evidence, start.Lat, start.Lon, stop.Lat, stop.Lon)
	summary := fmt.Sprintf("Stopped from %.1f to %.1f kn in %.0f min away from harbour (%.0f%% of the vessel's stopping ability), then %s",
		filtered[u], filtered[s], stop.EventTS.Sub(start.EventTS).Minutes(), ratio*100, corroborationText(nav, swing, swingDeg))
	return makeAnomaly(stop.MMSI, AnchorDropCode, AnchorDropVersion,
		start.EventTS, end.EventTS, math.Min(0.9, severity), confidence, summary, evidence)
}

func corroborationText(nav, swing bool, swingDeg float64) string {
	switch {
	case nav && swing:
		return fmt.Sprintf("reported at anchor and swung %.0f°", swingDeg)
	case nav:
		return "reported at anchor"
	default:
		return fmt.Sprintf("swung %.0f° while stopped", swingDeg)
	}
}

// trailingMedianSOG replaces each SOG with the median of it and the n-1
// samples before it. Unlike medianFilterSOG it never looks ahead, so a value
// does not change when newer fixes arrive. NaN marks an unusable sample.
func trailingMedianSOG(tr []core.Fix, n int) []float64 {
	out := make([]float64, len(tr))
	for i := range tr {
		values := []float64{}
		for j := i; j >= 0 && j > i-n; j-- {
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
