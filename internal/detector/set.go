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
		DarkGap:     NewDarkGap(DefaultDarkGapConfig()),
		SpeedChange: NewSpeedChange(DefaultSpeedChangeConfig()),
		AnchorDrop:  NewAnchorDrop(DefaultAnchorDropConfig()),
		Sideslip:    NewSideslip(DefaultSideslipConfig()),
		Motion:      NewMotionInconsistent(DefaultMotionConfig()),
		Identity:    NewIdentity(DefaultIdentityConfig()),
		Land:        NewLand(DefaultLandConfig()),
	}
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
	out = append(out, s.darkGap(fixes)...)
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

func (s *Set) darkGap(fixes []core.Fix) []core.Anomaly {
	if s.Interference == nil {
		return s.DarkGap.Evaluate(fixes)
	}
	return s.DarkGap.EvaluateReporting(fixes, func(a, b core.Fix) bool {
		return s.Interference.SpoofedBetween(b.MMSI, a.EventTS, b.EventTS)
	})
}

// oneFindingPerStop keeps one finding per stop. SpeedChange leaves a stop
// reported at anchor to AnchorDrop, but only looks SpeedChangeConfig.Window
// past it: a ship that reports nav status 1 later gets a SPEED_DROP first
// and an ANCHOR_DROP when the status arrives. Of a SPEED_DROP and an
// ANCHOR_DROP that overlap in time, the one decided later (later EndedAt;
// on a tie the SPEED_DROP) is dropped. Both detectors are causal enough that
// live, the window deciding the second still holds the first, so the second
// is never emitted and the first is never withdrawn.
func oneFindingPerStop(out []core.Anomaly) []core.Anomaly {
	drop := map[int]bool{}
	for i, a := range out {
		if a.Code != AnchorDropCode {
			continue
		}
		for j, b := range out {
			if b.Code != "SPEED_DROP" || b.MMSI != a.MMSI ||
				b.StartedAt.After(a.EndedAt) || a.StartedAt.After(b.EndedAt) {
				continue
			}
			if a.EndedAt.After(b.EndedAt) {
				drop[i] = true
			} else {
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
