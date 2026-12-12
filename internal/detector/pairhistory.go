package detector

import (
	"sort"
	"time"

	"ais-scope/internal/core"
)

// Whole-history evaluation of the pair detectors (finding A7 in
// docs/plans/detect-rule-tuning.md). Live, the batch stage runs on every poll,
// so the collision rule's 10 min window and the encounter rule's 2 h window
// slide along each track by themselves. Re-evaluation sees the whole history
// in one snapshot, so a window anchored at the newest fix would hide every
// earlier event. These entry points cover each pair's whole overlap instead.

// closeSlackM absorbs the difference between the straight-line lower bound in
// closeSpans and the haversine distance of interpolated positions.
const closeSlackM = 10

// closeSpans returns the time spans in which tracks a and b may be within
// radiusM of each other at a common time. Only segments whose fix gap is at
// most maxGap are considered, because neither pair detector interpolates
// across longer gaps. The bound is conservative: a span may turn out not to be
// close, but no common-time position closer than radiusM lies outside every
// span. Both tracks must be sorted by time.
func closeSpans(a, b []core.Fix, maxGap time.Duration, radiusM float64) [][2]time.Time {
	out := [][2]time.Time{}
	if len(a) < 2 || len(b) < 2 {
		return out
	}
	for i := 0; i+1 < len(a); i++ {
		a0, a1 := a[i], a[i+1]
		if a1.EventTS.Sub(a0.EventTS) > maxGap {
			continue
		}
		lenA := core.DistanceM(a0.Lat, a0.Lon, a1.Lat, a1.Lon)
		// First b segment that ends at or after this a segment starts.
		j := sort.Search(len(b)-1, func(j int) bool { return !b[j+1].EventTS.Before(a0.EventTS) })
		for ; j+1 < len(b) && !b[j].EventTS.After(a1.EventTS); j++ {
			b0, b1 := b[j], b[j+1]
			if b1.EventTS.Sub(b0.EventTS) > maxGap {
				continue
			}
			lenB := core.DistanceM(b0.Lat, b0.Lon, b1.Lat, b1.Lon)
			// Any point on segment a is within lenA of a0, and likewise for b,
			// so the distance at a common time is at least d(a0,b0)-lenA-lenB.
			if core.DistanceM(a0.Lat, a0.Lon, b0.Lat, b0.Lon)-lenA-lenB > radiusM+closeSlackM {
				continue
			}
			start, end := a0.EventTS, a1.EventTS
			if b0.EventTS.After(start) {
				start = b0.EventTS
			}
			if b1.EventTS.Before(end) {
				end = b1.EventTS
			}
			if end.Before(start) {
				continue
			}
			out = append(out, [2]time.Time{start, end})
		}
	}
	return out
}

// fixesIn returns the sub-slice of a sorted track with start <= t <= end,
// without copying.
func fixesIn(track []core.Fix, start, end time.Time) []core.Fix {
	lo := sort.Search(len(track), func(i int) bool { return !track[i].EventTS.Before(start) })
	hi := sort.Search(len(track), func(i int) bool { return track[i].EventTS.After(end) })
	if hi < lo {
		hi = lo
	}
	return track[lo:hi]
}

// EvaluateHistory runs the collision rule over every candidate pair's whole
// history. It evaluates the same pair window that a live batch run ending at
// each fix time would see, but only where the tracks can be close enough for
// a finding. One finding is kept per close approach: once a pair has a
// finding, later windows whose CPA is within PairWindow of it are the same
// event seen again as the window slides.
func (d *SuspectedCollision) EvaluateHistory(tracks map[int64][]core.Fix, vessels map[int64]core.Vessel) []core.Anomaly {
	port := d.port
	if port == nil {
		port = NoPort
	}
	out := []core.Anomaly{}
	for _, pair := range nearbyPairs(tracks, pairCellM) {
		a, b := sortedFixes(tracks[pair[0]]), sortedFixes(tracks[pair[1]])
		out = append(out, d.evaluatePairHistory(a, b, Covered, port, d.harbour, serviceCraftPair(vessels, pair))...)
	}
	return out
}

func (d *SuspectedCollision) evaluatePairHistory(a, b []core.Fix, coverage CoverageFunc, port PortFunc, harbour HarbourFunc, service bool) []core.Anomaly {
	spans := closeSpans(a, b, d.cfg.MaxInterpolationS, d.cfg.HardCPA)
	if len(spans) == 0 {
		return nil
	}
	// A window ending at t contains a CPA at c only if c <= t <= c+PairWindow.
	ends := []time.Time{}
	for _, track := range [][]core.Fix{a, b} {
		for _, span := range spans {
			for _, f := range fixesIn(track, span[0], span[1].Add(d.cfg.PairWindow)) {
				ends = append(ends, f.EventTS)
			}
		}
	}
	sort.Slice(ends, func(i, j int) bool { return ends[i].Before(ends[j]) })
	// The window, the track-age gate and the stale-track gate only look this
	// far back from the window end, so older fixes cannot change the result.
	lookback := d.cfg.PairWindow
	if d.cfg.MaxTrackAge > lookback {
		lookback = d.cfg.MaxTrackAge
	}
	out := []core.Anomaly{}
	var last time.Time
	for i, end := range ends {
		if i > 0 && end.Equal(ends[i-1]) {
			continue
		}
		start := end.Add(-lookback)
		wa, wb := fixesIn(a, start, end), fixesIn(b, start, end)
		if len(wa) == 0 || len(wb) == 0 {
			continue
		}
		for _, finding := range d.evaluatePair(wa, wb, coverage, port, harbour, end, service) {
			if !last.IsZero() && finding.StartedAt.Sub(last) < d.cfg.PairWindow {
				continue
			}
			last = finding.StartedAt
			out = append(out, finding)
		}
	}
	return out
}

// EvaluateHistory runs the encounter rule over every candidate pair's whole
// overlapping history and returns every encounter found, not just the newest.
// Collisions are recorded first so they still suppress encounters.
func (e *Encounter) EvaluateHistory(tracks map[int64][]core.Fix, vessels map[int64]core.Vessel, port PortFunc, harbour HarbourFunc, collisions []core.Anomaly) []core.Anomaly {
	if harbour == nil {
		harbour = HarbourDistanceM
	}
	for _, a := range collisions {
		e.RecordCollision(a)
	}
	out := []core.Anomaly{}
	for _, pair := range nearbyPairs(tracks, pairCellM) {
		a, b := sortedFixes(tracks[pair[0]]), sortedFixes(tracks[pair[1]])
		// Without a single common-time position inside the close range there
		// is nothing to sample.
		if len(closeSpans(a, b, e.cfg.MaxFixGap, e.cfg.CloseDistanceM)) == 0 {
			continue
		}
		out = append(out, e.evaluatePair(a, b, port, harbour, true, serviceCraftPair(vessels, pair))...)
	}
	return out
}
