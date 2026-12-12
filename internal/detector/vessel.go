package detector

import (
	"math"

	"ais-scope/internal/core"
)

// VesselClass is the static vessel data the per-vessel detectors use to judge
// what a ship can physically do: its AIS ship type and its length. The zero
// value means unknown, and every rule then falls back to conservative
// defaults.
type VesselClass struct {
	ShipType *int
	LengthM  float64
}

// ClassOf extracts the detector-relevant fields from vessel metadata.
func ClassOf(v core.Vessel) VesselClass {
	c := VesselClass{}
	if v.ShipType != nil {
		code := *v.ShipType
		c.ShipType = &code
	}
	if v.LengthM != nil && *v.LengthM > 0 && *v.LengthM < 500 {
		c.LengthM = *v.LengthM
	}
	return c
}

// speedChangeLimitKnMin is the fastest speed change, in knots per minute,
// that the vessel can make under its own power: roughly a crash stop.
// Stopping distance scales with size, so with a known length the limit is
// 330/L kn/min (a 330 m VLCC sheds about 1 kn/min, a 100 m coaster about
// 3.3), clamped to [0.75, 6]. Without a length the ship-type limit applies.
func speedChangeLimitKnMin(c VesselClass) float64 {
	if c.LengthM > 0 {
		return clamp(330/c.LengthM, 0.75, 6)
	}
	return accelLimitKnMin(c.ShipType)
}

// isServiceCraft reports the AIS types that routinely come alongside other
// vessels: pilot (50), search and rescue (51), tug (52), port tender (53),
// anti-pollution (54) and law enforcement (55).
func isServiceCraft(shipType *int) bool {
	return shipType != nil && *shipType >= 50 && *shipType <= 55
}

// circularRangeDeg is the largest deviation, in degrees, of any angle from
// the first one. It is what "the heading swung by" means for a short run.
func circularRangeDeg(values []float64) float64 {
	if len(values) < 2 {
		return 0
	}
	lo, hi := 0.0, 0.0
	for _, v := range values[1:] {
		d := core.Wrap180(v - values[0])
		lo = math.Min(lo, d)
		hi = math.Max(hi, d)
	}
	return hi - lo
}
