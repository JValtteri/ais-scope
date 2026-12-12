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
	AnchorDrop  *AnchorDrop
	Sideslip    *Sideslip
	Motion      *MotionInconsistent
	Identity    *Identity
	Land        *Land

	// Interference, when set, has already observed every fix the set is
	// given. Its spoofed fixes are removed before every rule (identity
	// loses only those in a zone or far inland), and a gap it saw spoofed
	// reports in is no blackout (plan step 6).
	Interference *Interference
}

func NewDefaultSet() *Set {
	return &Set{
		Teleport:    NewTeleport(DefaultTeleportConfig()),
		DarkGap:     defaultDarkGap(),
		SpeedChange: NewSpeedChange(DefaultSpeedChangeConfig()),
		AnchorDrop:  NewAnchorDrop(DefaultAnchorDropConfig()),
		Sideslip:    NewSideslip(DefaultSideslipConfig()),
		Motion:      NewMotionInconsistent(DefaultMotionConfig()),
		Identity:    NewIdentity(DefaultIdentityConfig()),
		Land:        NewLand(DefaultLandConfig()),
	}
}

// defaultDarkGap knows the built-in harbour list, so a gap of a vessel
// alongside in one of those ports is a berth stay (finding B4).
func defaultDarkGap() *DarkGap {
	cfg := DefaultDarkGapConfig()
	return NewDarkGap(cfg).WithPort(HarbourPort(HarbourDistanceM, cfg.HarbourBerthM))
}

// WithCoverage gives the dark-gap rule the receiver coverage mask
// (CoverageMask.Func); nil treats everywhere as covered.
func (s *Set) WithCoverage(fn CoverageFunc) *Set {
	s.DarkGap.WithCoverage(fn)
	return s
}

// WithOutages gives the dark-gap rule the ingest outages (finding B8).
func (s *Set) WithOutages(fn OutageFunc) *Set {
	s.DarkGap.WithOutages(fn)
	return s
}

// WithLandMask enables the land detector with the bundled coarse coastline
// (CoarseLandConfig, finding B6). Without a mask it stays quiet.
func (s *Set) WithLandMask(mask LandMask) *Set {
	s.Land = NewLand(CoarseLandConfig(), mask)
	return s
}

func (s *Set) Evaluate(fixes []core.Fix) []core.Anomaly {
	return s.EvaluateClass(fixes, VesselClass{})
}

// EvaluateClass is Evaluate for a vessel whose type and length are known;
// speed change and anchor drop scale their limits with them.
func (s *Set) EvaluateClass(fixes []core.Fix, class VesselClass) []core.Anomaly {
	raw := s.Interference.FilterSunk(fixes)
	fixes = s.Interference.Filter(fixes)
	out := []core.Anomaly{}
	out = append(out, s.Teleport.Evaluate(fixes)...)
	out = append(out, s.darkGap(fixes, class)...)
	out = append(out, s.SpeedChange.EvaluateClass(fixes, class)...)
	out = append(out, s.AnchorDrop.EvaluateClass(fixes, class)...)
	out = append(out, s.Sideslip.Evaluate(fixes)...)
	out = append(out, s.Motion.Evaluate(fixes)...)
	out = append(out, s.Identity.Evaluate(raw)...)
	out = append(out, s.Land.Evaluate(fixes)...)
	return out
}

// WithInterference shares an interference tracker with the set.
func (s *Set) WithInterference(t *Interference) *Set {
	s.Interference = t
	return s
}

func (s *Set) darkGap(fixes []core.Fix, class VesselClass) []core.Anomaly {
	if s.Interference == nil {
		return s.DarkGap.EvaluateClass(fixes, class, nil)
	}
	return s.DarkGap.EvaluateClass(fixes, class, func(a, b core.Fix) bool {
		return s.Interference.SpoofedBetween(b.MMSI, a.EventTS, b.EventTS)
	})
}
