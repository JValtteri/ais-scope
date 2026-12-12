package detector

import (
	"encoding/json"
	"math"

	"ais-scope/internal/core"
)

// baseRate is the prior rate of each finding code, in findings per
// vessel-hour. ANCHOR_DROP, INTERFERENCE_EPISODE, MOTION_SPEED_MISMATCH and
// LAND_CROSSING are fitted from the reference-DB dry-run (see
// ANOMALY_DETECTION.md 6.5). The rest, gaps included, have too few events
// and stay priors; Significance maps them through -log10.
var baseRate = map[string]float64{
	"INTERFERENCE_ZONE":             1e-2,
	"INTERFERENCE_EPISODE":          8e-3,
	"POSITION_OUTLIER":              3e-3,
	"TELEPORT":                      1e-3,
	"SPEED_SPIKE":                   1e-3,
	"SPEED_DROP":                    1e-3,
	"SPEED_INCONSISTENT_WITH_TRACK": 2e-3,
	"MOTION_SPEED_MISMATCH":         4e-3,
	"MOTION_DIRECTION_MISMATCH":     2e-3,
	"GAP_AT_BERTH":                  5e-3,
	"HEADING_OFFSET_PERSISTENT":     2e-3,
	"SIDESLIP":                      3e-4,
	"ANCHOR_DROP":                   1e-2,
	"LAND_CROSSING":                 3e-3,
	"IMO_INVALID":                   1e-3,
	"MID_MISMATCH":                  1e-3,
	"DIMENSIONS_CHANGED":            1e-3,
	"TYPE_CHANGED":                  1e-3,
	"IDENTITY_CHANGED":              5e-4,
	"IMO_CONFLICT":                  1e-4,
	"MMSI_SIMULTANEOUS_POSITIONS":   1e-4,
	"ENCOUNTER":                     5e-5,
	"SUSPECTED_COLLISION":           1e-6,
}

// gapRate is the prior for GAP_DEVIATION by evidence sub-kind.
var gapRate = map[string]float64{
	"late":         5e-4,
	"off_corridor": 1e-4,
	"unreachable":  2e-5,
}

const (
	defaultRate      = 1e-3
	rarityDecades    = 6.0 // 1e-6 per vessel-hour is fully rare
	maxFalsePositive = 0.95
)

// Significance returns rarity x (1 - P(false positive)) in [0, 1].
// Rarity is -log10(base rate) scaled over six decades. P(false positive)
// starts at 1 - confidence and rises when the evidence says the finding
// rests on weak ground (uncovered start, rejected reported SOG).
func Significance(a core.Anomaly) float64 {
	var ev struct {
		Deviation       string `json:"deviation"`
		StartCovered    *bool  `json:"start_covered"`
		SOGBeforeSource string `json:"sog_before_source"`
	}
	if len(a.Evidence) > 0 {
		_ = json.Unmarshal(a.Evidence, &ev)
	}
	rate, ok := baseRate[a.Code]
	if a.Code == "GAP_DEVIATION" {
		if rate, ok = gapRate[ev.Deviation]; !ok {
			rate, ok = 2e-4, true
		}
	}
	if !ok {
		rate = defaultRate
	}
	rarity := math.Min(1, math.Max(0, -math.Log10(rate)/rarityDecades))

	fp := 1 - math.Min(1, math.Max(0, a.Confidence))
	if ev.StartCovered != nil && !*ev.StartCovered {
		fp += 0.2
	}
	if ev.SOGBeforeSource == "track" {
		fp += 0.1
	}
	fp = math.Min(maxFalsePositive, fp)
	return rarity * (1 - fp)
}
