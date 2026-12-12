package scenario

import (
	"sort"
	"time"

	"ais-scope/internal/core"
	"ais-scope/internal/detector"
	"ais-scope/internal/replay"
)

// RunLive emulates the live evaluation path of traffic.Buffer without its
// store and sampling. Fixes arrive in polls of the given interval. Each
// vessel has a ring of its newest `window` raw fixes (traffic's
// high-resolution ring) and a heading-offset statistic. Each poll first
// runs the fleet Batch over every vessel's newest detector.LiveShortFixes
// fixes, or its last detector.LivePairSpan if detector.PairCandidates marks
// it, plus the new fixes; then each new fix runs Set.EvaluateLive over its
// ring ending with the fix. A finding is kept when it ends on the new fix,
// or, if detector.DecidedLate, the first time it appears; it retracts an
// earlier finding it detector.Supersedes. replay.Finalise
// applies the cooldown.
//
// It deliberately mirrors traffic.Buffer (Ingest, observeInterference,
// runBatch, applyFix and hires.go) instead of calling it, so this harness
// does not depend on traffic internals that another branch is changing. Keep the two in step.
// The ring here is a plain []core.Fix; traffic stores it compactly, which
// rounds speeds and angles to 0.1.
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

	interference := detector.NewInterference(detector.DefaultInterferenceConfig(), LandMask())
	set := detector.NewDefaultSet().WithInterference(interference).WithCoverage(Coverage())
	if mask := LandMask(); mask != nil {
		set.WithLandMask(mask)
	}
	batch := detector.NewDefaultBatch()
	batch.Interference = interference
	ring := map[int64][]core.Fix{}
	heading := map[int64]*detector.HeadingStats{}
	late := map[int64]map[[3]int64]map[string]bool{}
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

		// observeInterference: every snapshot fix, in time order, before
		// any detector; regional findings are kept as they come.
		spoofed := map[int64]map[int64]bool{}
		carried := map[int64][]core.Anomaly{}
		for _, f := range snapshot {
			s, out := interference.Observe(f)
			if s {
				if spoofed[f.MMSI] == nil {
					spoofed[f.MMSI] = map[int64]bool{}
				}
				spoofed[f.MMSI][f.EventTS.UnixMilli()] = true
			}
			for _, a := range out {
				if a.MMSI == 0 {
					found = append(found, a)
				} else {
					carried[a.MMSI] = append(carried[a.MMSI], a)
				}
			}
		}

		// runBatch: each ring's short tail, or its pair span for pair
		// candidates, plus the snapshot; findings aligned with each
		// vessel's newest snapshot fix.
		var now time.Time
		latest := map[int64]time.Time{}
		for _, f := range snapshot {
			if f.EventTS.After(now) {
				now = f.EventTS
			}
			if f.EventTS.After(latest[f.MMSI]) {
				latest[f.MMSI] = f.EventTS
			}
		}
		ids := make([]int64, 0, len(ring))
		for mmsi := range ring {
			ids = append(ids, mmsi)
		}
		long := detector.PairCandidates(now, ids, func(mmsi int64, at time.Time) (float64, float64, time.Time, bool) {
			r := ring[mmsi]
			k := sort.Search(len(r), func(x int) bool { return r[x].EventTS.After(at) })
			if k == 0 {
				return 0, 0, time.Time{}, false
			}
			return r[k-1].Lat, r[k-1].Lon, r[k-1].EventTS, true
		})
		fleet := map[int64][]core.Fix{}
		cutoff := now.Add(-detector.LivePairSpan)
		for mmsi, r := range ring {
			from := len(r) - detector.LiveShortFixes
			if long[mmsi] {
				if k := sort.Search(len(r), func(x int) bool { return !r[x].EventTS.Before(cutoff) }); k < from {
					from = k
				}
			}
			if from < 0 {
				from = 0
			}
			fleet[mmsi] = append([]core.Fix{}, r[from:]...)
		}
		for _, f := range snapshot {
			fleet[f.MMSI] = append(fleet[f.MMSI], f)
		}
		byMMSI := map[int64][]core.Anomaly{}
		for _, a := range batch.Evaluate(fleet, vessels) {
			if at, ok := latest[a.MMSI]; ok {
				a = detector.NormaliseForFix(a, at)
				byMMSI[a.MMSI] = append(byMMSI[a.MMSI], a)
			}
		}

		// applyFix: the ring plus the new fix, then the fix joins the ring.
		for _, f := range snapshot {
			w := append(append([]core.Fix{}, ring[f.MMSI]...), f)
			r := append(ring[f.MMSI], f)
			if len(r) > window {
				r = r[len(r)-window:]
			}
			ring[f.MMSI] = r
			if heading[f.MMSI] == nil {
				heading[f.MMSI] = &detector.HeadingStats{}
			}
			if !spoofed[f.MMSI][f.EventTS.UnixMilli()] {
				heading[f.MMSI].Add(f)
			}
			base := heading[f.MMSI].Baseline(f.EventTS)
			own := []core.Anomaly{}
			for _, a := range carried[f.MMSI] {
				if a.EndedAt.Equal(f.EventTS) {
					own = append(own, a)
				}
			}
			for _, a := range append(append(set.EvaluateLive(w, base, detector.ClassOf(vessels[f.MMSI])), byMMSI[f.MMSI]...), own...) {
				keep := a.EndedAt.Equal(f.EventTS)
				if detector.DecidedLate(a) {
					key := [3]int64{a.StartedAt.UnixMilli(), a.EndedAt.UnixMilli(), 0}
					if late[f.MMSI] == nil {
						late[f.MMSI] = map[[3]int64]map[string]bool{}
					}
					if late[f.MMSI][key] == nil {
						late[f.MMSI][key] = map[string]bool{}
					}
					keep = !late[f.MMSI][key][a.Code]
					late[f.MMSI][key][a.Code] = true
				}
				if keep {
					if a.MMSI == 0 {
						a.MMSI = f.MMSI
					}
					// traffic.Buffer retracts what a new finding supersedes.
					kept := found[:0]
					for _, b := range found {
						if !detector.Supersedes(a, b) {
							kept = append(kept, b)
						}
					}
					found = append(kept, a)
				}
			}
		}
	}
	return replay.Finalise(tracks, found)
}
