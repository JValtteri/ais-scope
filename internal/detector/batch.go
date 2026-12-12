package detector

import (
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
	Encounter  *Encounter
	Teleport   Teleport

	// Interference, when set, has already observed every fix in the
	// tracks; its spoofed fixes are kept from every rule (identity loses
	// only those in a zone or far inland).
	Interference *Interference

	// Port and Harbour can be supplied by deployments with an authoritative
	// port/anchorage dataset. The built-in harbour points remain the fallback.
	Port    PortFunc
	Harbour HarbourFunc

	// History makes the pair detectors cover each pair's whole overlap
	// instead of the window before its newest fix. Re-evaluation sets it,
	// because it sees the whole stored history in one snapshot.
	History bool

	// seen holds the findings already returned, keyed by identity, with the
	// newest fix time of the snapshot that produced them. Entries older than
	// seenRetention are dropped so the map cannot grow without bound.
	seen map[seenKey]time.Time
}

type seenKey struct {
	code      string
	mmsi      int64
	related   int64
	startedAt int64
	endedAt   int64
}

// seenRetention bounds Batch.seen. It matches Encounter.prune: a day is far
// longer than any pair window (10 min collision, 2 h encounter), so a finding
// still inside a live window is never forgotten and re-emitted.
const seenRetention = 24 * time.Hour

func NewDefaultBatch() *Batch {
	return &Batch{
		Identity:   NewIdentity(DefaultIdentityConfig()),
		Correlated: NewCorrelatedJumps(DefaultCorrelatedJumpsConfig()),
		Collision:  NewSuspectedCollision(DefaultCollisionConfig()),
		Encounter:  NewEncounter(DefaultEncounterConfig()),
		Teleport:   NewTeleport(DefaultTeleportConfig()),
		Port:       NoPort,
		Harbour:    HarbourDistanceM,
		seen:       map[seenKey]time.Time{},
	}
}

// WithPort wires an authoritative port/anchorage mask into both cross-vessel
// detectors that need it.
func (b *Batch) WithPort(fn PortFunc) *Batch {
	b.Port = fn
	if b.Collision != nil {
		b.Collision.WithPort(fn)
	}
	return b
}

// WithHarbour wires a deployment-specific distance-to-harbour function.
func (b *Batch) WithHarbour(fn HarbourFunc) *Batch {
	b.Harbour = fn
	if b.Collision != nil {
		b.Collision.WithHarbour(fn)
	}
	return b
}

// Evaluate runs every cross-vessel detector over the supplied tracks. Results
// are de-duplicated so an unchanged fleet snapshot does not create new flags.
func (b *Batch) Evaluate(tracks map[int64][]core.Fix, vessels map[int64]core.Vessel) []core.Anomaly {
	port, harbour := b.Port, b.Harbour
	if port == nil {
		port = NoPort
	}
	if harbour == nil {
		harbour = HarbourDistanceM
	}
	out := []core.Anomaly{}
	raw := tracks
	for _, a := range b.Identity.EvaluateFleet(b.Interference.FilterTracks(tracks, true), vessels) {
		out = append(out, a)
	}
	tracks = b.Interference.FilterTracks(tracks, false)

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
	var collisions []core.Anomaly
	if b.History {
		collisions = b.Collision.EvaluateHistory(tracks, vessels)
	} else {
		collisions = b.Collision.EvaluateCandidates(tracks, vessels)
	}
	out = append(out, collisions...)
	if b.Encounter != nil {
		if b.History {
			out = append(out, b.Encounter.EvaluateHistory(tracks, vessels, port, harbour, collisions)...)
		} else {
			out = append(out, b.Encounter.EvaluateCandidates(tracks, vessels, port, harbour, collisions)...)
		}
	}

	now := latestFixTime(raw)
	if b.seen == nil {
		b.seen = map[seenKey]time.Time{}
	}
	b.pruneSeen(now.Add(-seenRetention))
	unique := []core.Anomaly{}
	for _, a := range out {
		key := seenKey{a.Code, a.MMSI, a.RelatedMMSI, a.StartedAt.UnixMilli(), a.EndedAt.UnixMilli()}
		if _, ok := b.seen[key]; ok {
			b.seen[key] = now
			continue
		}
		b.seen[key] = now
		unique = append(unique, a)
	}
	return unique
}

// pruneSeen forgets findings last produced by a snapshot older than before.
func (b *Batch) pruneSeen(before time.Time) {
	for key, at := range b.seen {
		if at.Before(before) {
			delete(b.seen, key)
		}
	}
}

// EvaluateCandidates compares nearby tracks using a spatial grid instead of
// an all-pairs scan. The cell size covers the movement allowed in a pair
// window, so a close approach cannot be missed by the bucket boundary. The
// snapshot's newest fix is the clock for the track-age gate, which keeps
// historical replay re-evaluable while dropping tracks that stopped long ago.
func (d *SuspectedCollision) EvaluateCandidates(tracks map[int64][]core.Fix, vessels map[int64]core.Vessel) []core.Anomaly {
	out := []core.Anomaly{}
	now := latestFixTime(tracks)
	port := d.port
	if port == nil {
		port = NoPort
	}
	for _, pair := range nearbyPairs(tracks, pairCellM) {
		out = append(out, d.evaluatePair(
			tracks[pair[0]], tracks[pair[1]], Covered, port, d.harbour, now, serviceCraftPair(vessels, pair))...)
	}
	return out
}

// pairCellM is the spatial bucket size shared by the pair detectors. A vessel
// cannot move far enough inside a pair window to meet another vessel outside
// the neighbouring buckets.
const pairCellM = 20000.0

// nearbyPairs returns each candidate pair once, ordered by MMSI. Both pair
// detectors use it so they see the same fleet window without an all-pairs scan.
// Every fix is bucketed, not just the latest one: an encounter can end long
// before the newest position, and both ships may have moved away by then.
func nearbyPairs(tracks map[int64][]core.Fix, cellM float64) [][2]int64 {
	cells := map[[2]int]map[int64]bool{}
	ids := []int64{}
	for mmsi, fixes := range tracks {
		if len(fixes) == 0 || mmsi == 0 {
			continue
		}
		ids = append(ids, mmsi)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		for _, f := range tracks[id] {
			cell := [2]int{
				int(math.Floor(f.Lat / (cellM / 111320))),
				int(math.Floor(f.Lon / (cellM / 111320 / math.Cos(f.Lat*math.Pi/180)))),
			}
			if cells[cell] == nil {
				cells[cell] = map[int64]bool{}
			}
			cells[cell][id] = true
		}
	}
	out := [][2]int64{}
	visited := map[[2]int64]bool{}
	for cell, idsInCell := range cells {
		for dx := -1; dx <= 1; dx++ {
			for dy := -1; dy <= 1; dy++ {
				for a := range idsInCell {
					for b := range cells[[2]int{cell[0] + dx, cell[1] + dy}] {
						if a >= b || visited[[2]int64{a, b}] {
							continue
						}
						visited[[2]int64{a, b}] = true
						out = append(out, [2]int64{a, b})
					}
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i][0] != out[j][0] {
			return out[i][0] < out[j][0]
		}
		return out[i][1] < out[j][1]
	})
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
