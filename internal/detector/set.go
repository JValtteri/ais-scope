package detector

import (
	"ais-scope/internal/core"
)

// Set runs all per-vessel detectors over one track. Every member implements
// traffic.Detector's Evaluate([]core.Fix) interface, so a Set can be used
// anywhere a single detector is expected.
type Set struct {
	Teleport    Teleport
	DarkGap     *DarkGap
	SpeedChange *SpeedChange
	Sideslip    *Sideslip
	Motion      *MotionInconsistent
	Identity    *Identity
	Land        *Land
}

func NewDefaultSet() *Set {
	return &Set{
		Teleport:    NewTeleport(DefaultTeleportConfig()),
		DarkGap:     NewDarkGap(DefaultDarkGapConfig()),
		SpeedChange: NewSpeedChange(DefaultSpeedChangeConfig()),
		Sideslip:    NewSideslip(DefaultSideslipConfig()),
		Motion:      NewMotionInconsistent(DefaultMotionConfig()),
		Identity:    NewIdentity(DefaultIdentityConfig()),
		Land:        NewLand(DefaultLandConfig()),
	}
}

// WithLandMask enables the land detector. Without a validated coastline the
// detector intentionally stays quiet rather than judging from rendered data.
func (s *Set) WithLandMask(mask LandMask) *Set {
	s.Land = s.Land.WithMask(mask)
	return s
}

func (s *Set) Evaluate(fixes []core.Fix) []core.Anomaly {
	out := []core.Anomaly{}
	out = append(out, s.Teleport.Evaluate(fixes)...)
	out = append(out, s.DarkGap.Evaluate(fixes)...)
	out = append(out, s.SpeedChange.Evaluate(fixes)...)
	out = append(out, s.Sideslip.Evaluate(fixes)...)
	out = append(out, s.Motion.Evaluate(fixes)...)
	out = append(out, s.Identity.Evaluate(fixes)...)
	out = append(out, s.Land.Evaluate(fixes)...)
	return out
}
