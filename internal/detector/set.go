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
	return oneFindingPerStop(out)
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

// Supersedes reports whether finding a replaces finding b: an ANCHOR_DROP
// and a SPEED_DROP of the same vessel that overlap in time describe one stop,
// and the anchor drop is the more specific of the two. SpeedChange leaves a
// stop reported at anchor to AnchorDrop, but only looks
// SpeedChangeConfig.Window past it, so a ship that reports nav status 1
// later gets a SPEED_DROP first and an ANCHOR_DROP when the status arrives.
// Live, the caller retracts a SPEED_DROP it emitted before the ANCHOR_DROP
// that supersedes it.
func Supersedes(a, b core.Anomaly) bool {
	return a.Code == AnchorDropCode && b.Code == SpeedDropCode && a.MMSI == b.MMSI &&
		!b.StartedAt.After(a.EndedAt) && !a.StartedAt.After(b.EndedAt)
}

// oneFindingPerStop drops every SPEED_DROP an ANCHOR_DROP in out supersedes.
func oneFindingPerStop(out []core.Anomaly) []core.Anomaly {
	drop := map[int]bool{}
	for _, a := range out {
		if a.Code != AnchorDropCode {
			continue
		}
		for j, b := range out {
			if Supersedes(a, b) {
				drop[j] = true
			}
		}
	}
	if len(drop) == 0 {
		return out
	}
	kept := out[:0]
	for i, a := range out {
		if !drop[i] {
			kept = append(kept, a)
		}
	}
	return kept
}
