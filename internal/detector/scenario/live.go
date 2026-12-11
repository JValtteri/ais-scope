package scenario

import (
	"sort"
	"time"

	"ais-scope/internal/core"
	"ais-scope/internal/detector"
	"ais-scope/internal/replay"
)

// RunLive emulates the live evaluation path of traffic.Buffer without its
// store and sampling: fixes arrive in polls of the given interval; each poll
// first runs the fleet Batch over every vessel's recent window plus the new
// fixes, then each new fix runs the per-vessel Set over its window (at most
// window fixes, ending with the fix). Only findings that end on the new fix
// are kept, as the buffer does, and replay.Finalise applies the cooldown.
//
// It deliberately mirrors traffic.Buffer.Ingest/runBatch/applyFix instead of
// calling it, so this harness does not depend on traffic internals that
// another branch is changing. Keep the two in step.
func RunLive(tracks map[int64][]core.Fix, vessels map[int64]core.Vessel, window int, poll time.Duration) []core.Anomaly {
	all := []core.Fix{}
	for _, fixes := range tracks {
		all = append(all, fixes...)
	}
	sort.SliceStable(all, func(i, j int) bool {
		if !all[i].EventTS.Equal(all[j].EventTS) {
			return all[i].EventTS.Before(all[j].EventTS)
		}
		return all[i].MMSI < all[j].MMSI
	})
	if len(all) == 0 {
		return nil
	}

	set := detector.NewDefaultSet()
	batch := detector.NewDefaultBatch()
	recent := map[int64][]core.Fix{}
	found := []core.Anomaly{}

	pollEnd := all[0].EventTS.Truncate(poll).Add(poll)
	for i := 0; i < len(all); {
		j := i
		for j < len(all) && all[j].EventTS.Before(pollEnd) {
			j++
		}
		snapshot := all[i:j]
		i = j
		pollEnd = pollEnd.Add(poll)
		if len(snapshot) == 0 {
			continue
		}

		// runBatch: recent windows plus the snapshot, findings aligned with
		// each vessel's newest snapshot fix.
		fleet := map[int64][]core.Fix{}
		for mmsi, r := range recent {
			fleet[mmsi] = append([]core.Fix{}, r...)
		}
		latest := map[int64]time.Time{}
		for _, f := range snapshot {
			fleet[f.MMSI] = append(fleet[f.MMSI], f)
			if f.EventTS.After(latest[f.MMSI]) {
				latest[f.MMSI] = f.EventTS
			}
		}
		byMMSI := map[int64][]core.Anomaly{}
		for _, a := range batch.Evaluate(fleet, vessels) {
			if at, ok := latest[a.MMSI]; ok {
				a = detector.NormaliseForFix(a, at)
				byMMSI[a.MMSI] = append(byMMSI[a.MMSI], a)
			}
		}

		// applyFix: per-vessel window ending with the new fix.
		for _, f := range snapshot {
			w := append(append([]core.Fix{}, recent[f.MMSI]...), f)
			if len(w) > window {
				w = w[len(w)-window:]
			}
			for _, a := range append(set.Evaluate(w), byMMSI[f.MMSI]...) {
				if a.EndedAt.Equal(f.EventTS) {
					if a.MMSI == 0 {
						a.MMSI = f.MMSI
					}
					found = append(found, a)
				}
			}
			recent[f.MMSI] = w
		}
	}
	return replay.Finalise(tracks, found)
}
