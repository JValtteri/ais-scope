package detector

import (
	"math"
	"time"

	"ais-scope/internal/core"
)

// Live evaluation support (plan step 2 in docs/plans/detect-rule-tuning.md).
//
// The live ingester keeps a high-resolution ring of every raw fix per vessel
// and evaluates each new fix against it. These are the pieces of that path
// that are pure detector logic, shared by traffic.Buffer and the scenario
// harness so the two cannot drift apart.

const (
	// LiveWindowFixes is the per-vessel ring size: every raw fix for about
	// 3 h at Digitraffic's ~1 fix/min. Speed change, sideslip and the
	// pair detectors see this window.
	LiveWindowFixes = 180
	// LiveShortFixes is the tail of the ring given to the detectors that
	// only need a few minutes either side of the newest fix (teleport, dark
	// gap, motion, identity, land). It is the old 32-fix live window; a
	// longer one would only cost CPU on the Pi.
	LiveShortFixes = 32
	// LivePairSpan is how far back the pair detectors look for vessels that
	// came close to another: the encounter pair window plus margin.
	LivePairSpan = 2*time.Hour + 15*time.Minute
)

// EvaluateLive runs the per-vessel detectors over a live window that ends
// with the newest fix. window is the vessel's ring (oldest first, at most
// LiveWindowFixes plus the new fix). Speed change, anchor drop and sideslip
// use all of it; the other detectors use the newest LiveShortFixes. base is
// the vessel's long heading-offset statistic, which sideslip uses to
// suppress a constant compass or installation offset (finding A4). class is the
// vessel's type and length, which speed change and anchor drop scale with.
//
// With an Interference tracker, spoofed fixes are removed from the window
// first (plan step 6); identity loses only those in a zone or far inland.
func (s *Set) EvaluateLive(window []core.Fix, base HeadingBaseline, class VesselClass) []core.Anomaly {
	tail := func(w []core.Fix) []core.Fix {
		if len(w) > LiveShortFixes {
			return w[len(w)-LiveShortFixes:]
		}
		return w
	}
	rawShort := tail(s.Interference.FilterSunk(window))
	window = s.Interference.Filter(window)
	short := tail(window)
	out := []core.Anomaly{}
	out = append(out, s.Teleport.Evaluate(short)...)
	out = append(out, s.darkGap(short)...)
	out = append(out, s.SpeedChange.EvaluateClass(window, class)...)
	out = append(out, s.AnchorDrop.EvaluateClass(window, class)...)
	out = append(out, s.Sideslip.EvaluateWithBaseline(window, base)...)
	out = append(out, s.Motion.Evaluate(short)...)
	out = append(out, s.Identity.Evaluate(rawShort)...)
	out = append(out, s.Land.Evaluate(short)...)
	return oneFindingPerStop(out)
}

// DecidedLate reports whether a per-vessel finding can be decided only after
// fixes newer than its own end arrive. Live, such a finding is accepted on
// the fix that completes it, not only on the fix it ends on, and the caller
// must remember it so it is emitted once (finding A6). A dark gap ends on
// the first fix after the gap but needs RecentFixes fixes after it. A
// sideslip episode ends on its last diverging fix but is decided EndQuiet
// later, once the divergence is known to be over.
func DecidedLate(a core.Anomaly) bool {
	return a.DetectorVersion == DarkGapVersion ||
		(a.DetectorVersion == SideslipVersion && a.Code == "SIDESLIP")
}

// Pair-candidate prefilter.
//
// The encounter detector needs a pair's last two hours, but decoding every
// vessel's whole ring for the batch stage would cost ~150 MB per poll at
// 5,000 vessels on the Pi. Only vessels that came close to another get the
// long window; everyone else gets the newest LiveShortFixes, which covers
// the 10-minute collision window and the 30-minute correlated-jump window.
const (
	pairCandidateCellM = 1000.0
	pairSampleStep     = 5 * time.Minute
)

type pairCell struct {
	step int16
	x, y int32
}

// PairCandidates returns the vessels that shared or neighboured a 1 km cell
// with another vessel at any 5-minute sample time in the LivePairSpan before
// now. asOf returns a vessel's newest position at or before a time. The
// encounter rule needs 15 min within 100 m, so a qualifying pair always
// shares a neighbourhood at three consecutive samples.
func PairCandidates(now time.Time, ids []int64, asOf func(mmsi int64, at time.Time) (lat, lon float64, ts time.Time, ok bool)) map[int64]bool {
	steps := int(LivePairSpan / pairSampleStep)
	latDeg := pairCandidateCellM / 111320
	cells := map[pairCell][]int64{}
	for _, mmsi := range ids {
		for k := 0; k <= steps; k++ {
			at := now.Add(-time.Duration(k) * pairSampleStep)
			lat, lon, ts, ok := asOf(mmsi, at)
			if !ok {
				break
			}
			if ts.Before(at.Add(-2 * pairSampleStep)) {
				continue // stale: the vessel was not reporting then
			}
			lonDeg := latDeg / math.Max(0.05, math.Cos(lat*math.Pi/180))
			key := pairCell{step: int16(k), x: int32(math.Floor(lat / latDeg)), y: int32(math.Floor(lon / lonDeg))}
			cells[key] = append(cells[key], mmsi)
		}
	}
	out := map[int64]bool{}
	for key, here := range cells {
		for dx := int32(-1); dx <= 1; dx++ {
			for dy := int32(-1); dy <= 1; dy++ {
				for _, a := range here {
					for _, b := range cells[pairCell{step: key.step, x: key.x + dx, y: key.y + dy}] {
						if a != b {
							out[a], out[b] = true, true
						}
					}
				}
			}
		}
	}
	return out
}

// Heading-offset statistic.
//
// HeadingStats is a long, downsampled record of one vessel's signed crab
// angle (COG minus heading) while it is making way in a straight line. It
// keeps one bucket per hour for headingStatHours hours and at most one
// sample per headingSampleEvery, so it costs a few hundred bytes per vessel
// however long the vessel is tracked.
const (
	headingStatHours   = 24
	headingSampleEvery = 5 * time.Minute
	// headingMinPerHour is the number of samples an hour needs to count
	// towards the baseline's coverage.
	headingMinPerHour = 3
)

type headingBucket struct {
	hour  int32 // Unix hours; 0 marks an unused bucket
	n     uint16
	sum   float32
	sumSq float32
}

// HeadingStats is not safe for concurrent use; the owner guards it.
type HeadingStats struct {
	buckets    [headingStatHours]headingBucket
	lastSample int64 // Unix seconds
}

// HeadingStatsBytes is the approximate heap footprint of one HeadingStats.
const HeadingStatsBytes = headingStatHours*16 + 8

// Add records f if it is an eligible sample: speed at least the sideslip
// MinSpeedKn, valid COG and heading, no turn, not anchored or moored, and
// at least headingSampleEvery after the previous sample.
func (h *HeadingStats) Add(f core.Fix) {
	cfg := DefaultSideslipConfig()
	sog, ok := sogValue(f)
	if !ok || sog < cfg.MinSpeedKn {
		return
	}
	cog, okCOG := cogValue(f)
	heading, okHeading := headingValue(f)
	if !okCOG || !okHeading {
		return
	}
	if rot, ok := rotValue(f); ok && math.Abs(rot) >= cfg.MaxROTDegMin {
		return
	}
	if f.NavStatus != nil {
		switch *f.NavStatus {
		case 1, 5, 6:
			return
		}
	}
	at := f.EventTS.Unix()
	if h.lastSample != 0 && at >= h.lastSample && at-h.lastSample < int64(headingSampleEvery/time.Second) {
		return
	}
	if at > h.lastSample {
		h.lastSample = at
	}
	hour := int32(at / 3600)
	b := &h.buckets[int(hour)%headingStatHours]
	if b.hour != hour {
		if b.hour > hour {
			return // an old, out-of-order fix for an hour already recycled
		}
		*b = headingBucket{hour: hour}
	}
	crab := core.Wrap180(cog - heading)
	if b.n < math.MaxUint16 {
		b.n++
		b.sum += float32(crab)
		b.sumSq += float32(crab * crab)
	}
}

// HeadingBaseline summarises HeadingStats over the 24 h before a time.
type HeadingBaseline struct {
	MeanDeg float64       // mean signed crab angle
	StdDeg  float64       // standard deviation of the samples
	Covered time.Duration // hours with at least headingMinPerHour samples
	Samples int
}

// Baseline returns the statistic over the headingStatHours hours up to at.
func (h *HeadingStats) Baseline(at time.Time) HeadingBaseline {
	if h == nil {
		return HeadingBaseline{}
	}
	now := int32(at.Unix() / 3600)
	var n, hours int
	var sum, sumSq float64
	for _, b := range h.buckets {
		if b.n == 0 || b.hour > now || now-b.hour >= headingStatHours {
			continue
		}
		n += int(b.n)
		sum += float64(b.sum)
		sumSq += float64(b.sumSq)
		if b.n >= headingMinPerHour {
			hours++
		}
	}
	if n == 0 {
		return HeadingBaseline{}
	}
	mean := sum / float64(n)
	variance := math.Max(0, sumSq/float64(n)-mean*mean)
	return HeadingBaseline{
		MeanDeg: mean, StdDeg: math.Sqrt(variance),
		Covered: time.Duration(hours) * time.Hour, Samples: n,
	}
}

// constantOffset reports the vessel's constant heading offset, if the
// baseline shows one: at least ConstantBiasDuration of coverage with a
// spread below ConstantBiasStdDeg. A drag or a real sideslip episode widens
// the spread, so it cannot teach the baseline to hide itself unless it
// lasts most of a day.
func (b HeadingBaseline) constantOffset(cfg SideslipConfig) (float64, bool) {
	if b.Samples == 0 || b.Covered < cfg.ConstantBiasDuration || b.StdDeg >= cfg.ConstantBiasStdDeg {
		return 0, false
	}
	return b.MeanDeg, true
}
