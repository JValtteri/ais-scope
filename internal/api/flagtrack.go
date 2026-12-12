package api

import (
	"math"
	"sort"
	"time"

	"ais-scope/internal/core"
)

const (
	// flagIncidentWindow pads each finding on both sides. It must be at least
	// INCIDENT_WINDOW_MS in web/track-sections.js: the map draws the flagged
	// track only inside those windows, so every fix there is sent unchanged.
	flagIncidentWindow = time.Hour
	// flagTrackToleranceDeg is the Douglas–Peucker tolerance for the parts of
	// a flagged track outside incident windows. The full map spans 28° of
	// longitude, so 0.01° is about half a pixel on a 1,400-pixel-wide map.
	// The selected vessel's full track comes from /track, not from here.
	flagTrackToleranceDeg = 0.01
)

type msWindow struct{ from, to int64 }

// incidentWindows returns the merged, padded time windows of every finding,
// not just the first one per incident, so the windows always cover the ones
// the client derives from "incidents".
func incidentWindows(anomalies []core.Anomaly, pad time.Duration) []msWindow {
	windows := make([]msWindow, 0, len(anomalies))
	for _, a := range anomalies {
		if a.StartedAt.IsZero() {
			continue
		}
		end := a.EndedAt
		if end.Before(a.StartedAt) {
			end = a.StartedAt
		}
		windows = append(windows, msWindow{
			from: a.StartedAt.Add(-pad).UnixMilli(),
			to:   end.Add(pad).UnixMilli(),
		})
	}
	sort.Slice(windows, func(i, j int) bool { return windows[i].from < windows[j].from })
	merged := windows[:0]
	for _, w := range windows {
		if n := len(merged); n > 0 && w.from <= merged[n-1].to {
			if w.to > merged[n-1].to {
				merged[n-1].to = w.to
			}
			continue
		}
		merged = append(merged, w)
	}
	return merged
}

// simplifyFlagTrack keeps every fix inside an incident window (and its
// neighbours on both sides, so the segments entering and leaving a window are
// exact), the first and last fix, and a Douglas–Peucker subset of the rest.
// fixes must be chronological; windows must be sorted and merged.
func simplifyFlagTrack(fixes []core.Fix, windows []msWindow, tolerance float64) []core.Fix {
	n := len(fixes)
	if n <= 2 {
		return fixes
	}
	keep := make([]bool, n)
	keep[0], keep[n-1] = true, true
	w := 0
	for i, f := range fixes {
		ts := f.EventTS.UnixMilli()
		for w < len(windows) && windows[w].to < ts {
			w++
		}
		if w < len(windows) && ts >= windows[w].from {
			keep[i] = true
			if i > 0 {
				keep[i-1] = true
			}
			if i+1 < n {
				keep[i+1] = true
			}
		}
	}
	// Simplify each stretch between two fixed anchors independently.
	start := 0
	for i := 1; i < n; i++ {
		if !keep[i] {
			continue
		}
		if i-start > 1 {
			douglasPeucker(fixes, start, i, tolerance, keep)
		}
		start = i
	}
	out := make([]core.Fix, 0, n)
	for i, k := range keep {
		if k {
			out = append(out, fixes[i])
		}
	}
	return out
}

// douglasPeucker marks the fixes strictly between first and last that are
// needed to stay within tolerance (degrees, planar lon/lat as the map draws
// them). It is iterative so a long track cannot exhaust the stack.
func douglasPeucker(fixes []core.Fix, first, last int, tolerance float64, keep []bool) {
	type span struct{ a, b int }
	stack := []span{{first, last}}
	for len(stack) > 0 {
		s := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if s.b-s.a < 2 {
			continue
		}
		worst, worstDist := -1, tolerance
		for i := s.a + 1; i < s.b; i++ {
			d := segmentDistance(fixes[i], fixes[s.a], fixes[s.b])
			if d > worstDist {
				worst, worstDist = i, d
			}
		}
		if worst < 0 {
			continue
		}
		keep[worst] = true
		stack = append(stack, span{s.a, worst}, span{worst, s.b})
	}
}

func segmentDistance(p, a, b core.Fix) float64 {
	dx, dy := b.Lon-a.Lon, b.Lat-a.Lat
	px, py := p.Lon-a.Lon, p.Lat-a.Lat
	if l2 := dx*dx + dy*dy; l2 > 0 {
		t := (px*dx + py*dy) / l2
		t = math.Max(0, math.Min(1, t))
		px, py = px-t*dx, py-t*dy
	}
	return math.Hypot(px, py)
}
