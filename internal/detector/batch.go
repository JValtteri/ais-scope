package detector

import (
	"fmt"
	"math"
	"sort"
	"time"

	"ais-scope/internal/core"
)

// Batch is the cross-vessel stage. It runs after the per-vessel detectors and
// needs a fleet-wide window: identity conflicts, correlated jumps, and
// suspected collisions cannot be decided from one vessel's track alone.
type Batch struct {
	Identity   *Identity
	Correlated *CorrelatedJumps
	Collision  *SuspectedCollision
	Teleport   Teleport

	seen map[string]bool
}

func NewDefaultBatch() *Batch {
	return &Batch{
		Identity:   NewIdentity(DefaultIdentityConfig()),
		Correlated: NewCorrelatedJumps(DefaultCorrelatedJumpsConfig()),
		Collision:  NewSuspectedCollision(DefaultCollisionConfig()),
		Teleport:   NewTeleport(DefaultTeleportConfig()),
		seen:       map[string]bool{},
	}
}

// Evaluate runs every cross-vessel detector over the supplied tracks. Results
// are de-duplicated so an unchanged fleet snapshot does not create new flags.
func (b *Batch) Evaluate(tracks map[int64][]core.Fix, vessels map[int64]core.Vessel) []core.Anomaly {
	out := []core.Anomaly{}
	for _, a := range b.Identity.EvaluateFleet(tracks, vessels) {
		out = append(out, a)
	}

	teleports := []core.Anomaly{}
	for mmsi, fixes := range tracks {
		for _, a := range b.Teleport.Evaluate(fixes) {
			if a.MMSI == 0 {
				a.MMSI = mmsi
			}
			teleports = append(teleports, a)
		}
	}
	out = append(out, b.Correlated.EvaluateAnomalies(teleports)...)
	out = append(out, b.Collision.EvaluateCandidates(tracks)...)

	unique := []core.Anomaly{}
	for _, a := range out {
		key := fmt.Sprintf("%s:%d:%d:%d:%d", a.Code, a.MMSI, a.RelatedMMSI,
			a.StartedAt.UnixMilli(), a.EndedAt.UnixMilli())
		if b.seen[key] {
			continue
		}
		b.seen[key] = true
		unique = append(unique, a)
	}
	return unique
}

// EvaluateCandidates compares nearby tracks using a spatial grid instead of
// an all-pairs scan. The cell size covers the movement allowed in a pair
// window, so a close approach cannot be missed by the bucket boundary.
func (d *SuspectedCollision) EvaluateCandidates(tracks map[int64][]core.Fix) []core.Anomaly {
	const cellM = 20000.0
	cells := map[[2]int][]int64{}
	latest := map[int64]core.Fix{}
	ids := []int64{}
	for mmsi, fixes := range tracks {
		if len(fixes) == 0 || mmsi == 0 {
			continue
		}
		sorted := sortedFixes(fixes)
		latest[mmsi] = sorted[len(sorted)-1]
		ids = append(ids, mmsi)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		f := latest[id]
		cell := [2]int{int(math.Floor(f.Lat / (cellM / 111320))), int(math.Floor(f.Lon / (cellM / 111320 / math.Cos(f.Lat*math.Pi/180))))}
		cells[cell] = append(cells[cell], id)
	}
	out := []core.Anomaly{}
	visited := map[[2]int64]bool{}
	for cell, idsInCell := range cells {
		for dx := -1; dx <= 1; dx++ {
			for dy := -1; dy <= 1; dy++ {
				other := cells[[2]int{cell[0] + dx, cell[1] + dy}]
				for _, a := range idsInCell {
					for _, b := range other {
						if a >= b || visited[[2]int64{a, b}] {
							continue
						}
						visited[[2]int64{a, b}] = true
						// Reject pairs that could not have met anywhere in the
						// pair window before running the more expensive scan.
						if core.DistanceM(latest[a].Lat, latest[a].Lon, latest[b].Lat, latest[b].Lon) > 4*cellM {
							continue
						}
						out = append(out, d.EvaluatePair(tracks[a], tracks[b], Covered, NoPort)...)
					}
				}
			}
		}
	}
	return out
}

// NormaliseForFix aligns a cross-vessel finding with the fix that carries it
// into the traffic layer. The original event time stays in the evidence.
func NormaliseForFix(a core.Anomaly, at time.Time) core.Anomaly {
	a.EndedAt = at
	if a.StartedAt.After(at) {
		a.StartedAt = at
	}
	return a
}
