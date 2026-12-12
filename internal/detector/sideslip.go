package detector

import (
	"fmt"
	"math"
	"time"

	"ais-scope/internal/core"
)

const (
	SideslipDetector = "sideslip"
	SideslipVersion  = "sideslip-v0.2"
)

// SideslipConfig tunes the drag-episode rule (plan step 4) and the
// persistent-offset notice.
type SideslipConfig struct {
	// Window is unused by the episode rule; a zero Window selects the
	// defaults in NewSideslip.
	Window   time.Duration
	MinFixes int
	// MinCrabDeg is the divergence, above the vessel's baseline offset,
	// that makes a fix part of a drag episode. CleanCrabDeg is the
	// divergence below which a fix counts as a normal heading.
	MinCrabDeg   float64
	CleanCrabDeg float64
	// MinSpeedKn is the speed at which the heading-offset statistic
	// samples a vessel; MinDragSOGKn the speed an episode needs.
	MinSpeedKn       float64
	MinDragSOGKn     float64
	MinUnderwaySOGKn float64
	MinLateralM      float64
	MaxROTDegMin     float64
	MaxCOGChangeDeg  float64
	// TrailWindow is the trailing span each fix's divergence, speed and
	// steadiness are judged over.
	TrailWindow time.Duration
	// MinDuration is the shortest episode reported; MaxEpisode the point
	// at which a still-running episode is reported anyway.
	MinDuration time.Duration
	MaxEpisode  time.Duration
	// OnsetClean is the run of normal-heading fixes that must precede an
	// episode, at most OnsetGap before its first diverging fix. EndQuiet
	// is how long the divergence must be gone for the episode to end.
	OnsetClean           time.Duration
	OnsetGap             time.Duration
	EndQuiet             time.Duration
	ConstantBiasStdDeg   float64
	ConstantBiasDuration time.Duration
}

func DefaultSideslipConfig() SideslipConfig {
	return SideslipConfig{
		Window:               10 * time.Minute,
		MinFixes:             5,
		MinCrabDeg:           20,
		CleanCrabDeg:         10,
		MinSpeedKn:           4,
		MinDragSOGKn:         2,
		MinUnderwaySOGKn:     1,
		MinLateralM:          500,
		MaxROTDegMin:         10,
		MaxCOGChangeDeg:      30,
		TrailWindow:          5 * time.Minute,
		MinDuration:          15 * time.Minute,
		MaxEpisode:           90 * time.Minute,
		OnsetClean:           10 * time.Minute,
		OnsetGap:             10 * time.Minute,
		EndQuiet:             10 * time.Minute,
		ConstantBiasStdDeg:   5,
		ConstantBiasDuration: 6 * time.Hour,
	}
}

type Sideslip struct {
	cfg  SideslipConfig
	port PortFunc
}

func NewSideslip(cfg SideslipConfig) *Sideslip {
	if cfg.Window <= 0 {
		cfg = DefaultSideslipConfig()
	}
	if cfg.MinFixes < 3 {
		cfg.MinFixes = DefaultSideslipConfig().MinFixes
	}
	return &Sideslip{cfg: cfg}
}

func (d *Sideslip) WithPort(fn PortFunc) *Sideslip { d.port = fn; return d }

// notUnderway suppresses heading-offset findings for anchored, moored, or
// aground vessels. A stationary vessel can drift sideways at under a knot,
// which looks like crab but carries no suspicious meaning. A single stale
// status in an otherwise underway window is not enough to suppress a finding.
func (d *Sideslip) notUnderway(fixes []core.Fix) bool {
	sog, ok := medianSOG(fixes)
	if !ok || sog < d.cfg.MinUnderwaySOGKn {
		return true
	}
	return stationaryStatus(fixes)
}

// stationaryStatus reports whether most fixes that carry a nav status say
// at anchor, moored or aground.
func stationaryStatus(fixes []core.Fix) bool {
	reported, stationary := 0, 0
	for _, f := range fixes {
		if f.NavStatus == nil {
			continue
		}
		reported++
		switch *f.NavStatus {
		case 1, 5, 6: // at anchor, moored, aground
			stationary++
		}
	}
	return reported > 0 && stationary*2 > reported
}

// Evaluate finds drag episodes over a whole track (reevaluate mode). The
// heading-offset statistic is built along the track exactly as the live
// path builds it, so each fix is judged against the baseline known at its
// time. A long, stable offset over the whole track is also reported as a
// possible compass installation error.
func (d *Sideslip) Evaluate(fixes []core.Fix) []core.Anomaly {
	tr := sortedFixes(fixes)
	if len(tr) < d.cfg.MinFixes {
		return []core.Anomaly{}
	}
	stats := &HeadingStats{}
	offsets := make([]float64, len(tr))
	known := make([]bool, len(tr))
	for i, f := range tr {
		stats.Add(f)
		offsets[i], known[i] = stats.Baseline(f.EventTS).constantOffset(d.cfg)
	}
	out := d.episodes(tr, func(i int) (float64, bool) { return offsets[i], known[i] })
	if bias, std, signed := d.constantBias(tr); bias {
		out = append(out, d.biasFinding(tr, std, signed))
	}
	return out
}

// EvaluateWithBaseline is the live form: fixes is the vessel's ring ending
// with the newest fix and base its long heading-offset statistic. When the
// statistic shows a constant offset, divergence is measured from it, so a
// misaligned compass does not read as sideslip (finding A4). The
// persistent-offset notice needs more than a live window and is left to
// reevaluate.
func (d *Sideslip) EvaluateWithBaseline(fixes []core.Fix, base HeadingBaseline) []core.Anomaly {
	tr := sortedFixes(fixes)
	if len(tr) < d.cfg.MinFixes {
		return []core.Anomaly{}
	}
	offset, ok := base.constantOffset(d.cfg)
	return d.episodes(tr, func(int) (float64, bool) { return offset, ok })
}

// Per-fix state of the drag rule.
type slipState uint8

const (
	slipUnknown slipState = iota // not judged: no heading, slow, turning, in port, too little trail
	slipClean                    // straight, underway, heading matches course (after baseline)
	slipOther                    // underway, straight, divergence between clean and drag
	slipDrag                     // sustained divergence above MinCrabDeg
)

type slipFix struct {
	state  slipState
	relAbs float64 // trailing median |COG - heading - baseline|
	rel    float64 // this fix's signed divergence from the baseline
	hasRel bool
	sog    float64
	offset float64
	hasOff bool
}

// classify judges each fix from the trail of fixes ending at it. A fix whose
// trail reaches back past the start of the input is unknown, so a live ring
// and the whole track judge a fix alike once the ring holds its trail.
func (d *Sideslip) classify(tr []core.Fix, offsetAt func(int) (float64, bool)) []slipFix {
	out := make([]slipFix, len(tr))
	start := 0
	for i, f := range tr {
		for tr[i].EventTS.Sub(tr[start].EventTS) > d.cfg.TrailWindow {
			start++
		}
		s := &out[i]
		s.offset, s.hasOff = offsetAt(i)
		if cog, ok := cogValue(f); ok {
			if hdg, ok := headingValue(f); ok {
				s.rel = core.Wrap180(cog - hdg)
				if s.hasOff {
					s.rel = core.Wrap180(s.rel - s.offset)
				}
				s.hasRel = true
			}
		}
		if start == 0 && f.EventTS.Sub(tr[0].EventTS) < d.cfg.TrailWindow {
			continue // the trail is cut off by the start of the input
		}
		trail := tr[start : i+1]
		if portAt(d.port, f) || stationaryStatus(trail) {
			continue
		}
		sog, ok := medianSOG(trail)
		if !ok || sog <= d.cfg.MinDragSOGKn {
			continue
		}
		s.sog = sog
		if turnOrPort(trail, d.cfg.MaxROTDegMin, d.cfg.MaxCOGChangeDeg) {
			continue
		}
		rels := []float64{}
		for k := start; k <= i; k++ {
			if out[k].hasRel {
				rels = append(rels, math.Abs(out[k].rel))
			}
		}
		if len(rels) < 3 {
			continue
		}
		s.relAbs = median(rels)
		switch {
		case s.relAbs >= d.cfg.MinCrabDeg:
			s.state = slipDrag
		case s.relAbs < d.cfg.CleanCrabDeg:
			s.state = slipClean
		default:
			s.state = slipOther
		}
	}
	return out
}

// episodes finds drag episodes and reports each once. The decision is
// causal: an episode is reported on the fix that ends it (the first fix
// EndQuiet after its last diverging fix) or, if it is still running, on the
// fix at which it reaches MaxEpisode. An episode must follow an OnsetClean
// run of normal-heading fixes, so a vessel whose heading is offset from the
// moment it is first seen (a compass error before the baseline knows it)
// stays quiet, and an episode whose onset has left a live ring is not found
// again. The finding ends on the last diverging fix (or the MaxEpisode fix)
// and is decided late (DecidedLate).
func (d *Sideslip) episodes(tr []core.Fix, offsetAt func(int) (float64, bool)) []core.Anomaly {
	st := d.classify(tr, offsetAt)
	out := []core.Anomaly{}
	cleanFrom, cleanTo := -1, -1 // the newest run of clean fixes
	first, last := -1, -1        // the open episode's first and last drag fix
	reported := false
	closeEpisode := func() {
		first, last, reported = -1, -1, false
	}
	for i := range tr {
		if first >= 0 && tr[i].EventTS.Sub(tr[last].EventTS) >= d.cfg.EndQuiet {
			if !reported {
				if a, ok := d.episodeFinding(tr, st, first, last, false); ok {
					out = append(out, a)
				}
			}
			closeEpisode()
		}
		switch st[i].state {
		case slipClean:
			if first < 0 {
				if cleanTo != i-1 {
					cleanFrom = i
				}
				cleanTo = i
			}
		case slipDrag:
			if first >= 0 {
				last = i
				break
			}
			if d.hasOnset(tr, cleanFrom, cleanTo, i) {
				first, last = i, i
			}
		}
		if first >= 0 && !reported && tr[i].EventTS.Sub(tr[first].EventTS) >= d.cfg.MaxEpisode {
			if a, ok := d.episodeFinding(tr, st, first, i, true); ok {
				out = append(out, a)
				reported = true
			}
		}
	}
	return out
}

// hasOnset reports whether the clean run [from, to] covers OnsetClean with
// at least three fixes and ends within OnsetGap of the drag fix at i.
func (d *Sideslip) hasOnset(tr []core.Fix, from, to, i int) bool {
	if from < 0 || to < from || to-from+1 < 3 {
		return false
	}
	if tr[to].EventTS.Sub(tr[from].EventTS) < d.cfg.OnsetClean {
		return false
	}
	return tr[i].EventTS.Sub(tr[to].EventTS) <= d.cfg.OnsetGap
}

func (d *Sideslip) episodeFinding(tr []core.Fix, st []slipFix, first, last int, ongoing bool) (core.Anomaly, bool) {
	duration := tr[last].EventTS.Sub(tr[first].EventTS)
	if duration < d.cfg.MinDuration {
		return core.Anomaly{}, false
	}
	abs, signed, sogs := []float64{}, []float64{}, []float64{}
	dragFixes, withHeading, accurate := 0, 0, 0
	dragged := 0.0
	maxAbs := 0.0
	offset, hasOffset := 0.0, false
	for k := first; k <= last; k++ {
		if k > first {
			dragged += core.DistanceM(tr[k-1].Lat, tr[k-1].Lon, tr[k].Lat, tr[k].Lon)
		}
		if st[k].state == slipDrag {
			dragFixes++
			sogs = append(sogs, st[k].sog)
		}
		if st[k].hasRel {
			withHeading++
			abs = append(abs, math.Abs(st[k].rel))
			signed = append(signed, st[k].rel)
			maxAbs = math.Max(maxAbs, math.Abs(st[k].rel))
		}
		if tr[k].PosAccuracy {
			accurate++
		}
		if st[k].hasOff {
			offset, hasOffset = st[k].offset, true
		}
	}
	if dragFixes < d.cfg.MinFixes {
		return core.Anomaly{}, false
	}
	medianAbs := median(abs)
	lateralM := dragged * math.Sin(medianAbs*math.Pi/180)
	if lateralM < d.cfg.MinLateralM {
		return core.Anomaly{}, false
	}
	sog := median(sogs)
	n := last - first + 1

	durScore := clamp(duration.Hours()/2, 0, 1)
	distScore := clamp(dragged/20000, 0, 1)
	angScore := clamp((medianAbs-d.cfg.MinCrabDeg)/40, 0, 1)
	severity := math.Min(0.95, 0.45+0.25*durScore+0.20*distScore+0.05*angScore)
	confidence := 0.6
	if withHeading == n {
		confidence += 0.15
	} else {
		confidence -= 0.2
	}
	if accurate == n {
		confidence += 0.10
	}

	from, to := tr[first], tr[last]
	summary := fmt.Sprintf("Heading and course differ by %.0f° for %s at %.1f kn: dragged %.1f km, ≈ %.1f km sideways",
		medianAbs, formatDuration(duration.Seconds()), sog, dragged/1000, lateralM/1000)
	if ongoing {
		summary += " (still going)"
	}
	evidence := map[string]any{
		"median_crab_deg":    round(medianAbs, 2),
		"max_crab_deg":       round(maxAbs, 2),
		"signed_mean_deg":    round(mean(signed), 2),
		"duration_s":         round(duration.Seconds(), 1),
		"sog_kn":             round(sog, 2),
		"distance_dragged_m": round(dragged, 1),
		"lateral_offset_m":   round(lateralM, 1),
		"heading_available":  withHeading == n,
		"constant_bias":      false,
		"ongoing":            ongoing,
		"from_lat":           from.Lat,
		"from_lon":           from.Lon,
		"to_lat":             to.Lat,
		"to_lon":             to.Lon,
	}
	a := makeAnomaly(to.MMSI, "SIDESLIP", SideslipVersion, from.EventTS, to.EventTS,
		severity, confidence, summary, evidence)
	if hasOffset {
		a = withEvidence(a, "baseline_offset_deg", round(offset, 2))
	}
	return a, true
}

func (d *Sideslip) constantBias(tr []core.Fix) (bool, float64, float64) {
	if d.notUnderway(tr) || tr[len(tr)-1].EventTS.Sub(tr[0].EventTS) < d.cfg.ConstantBiasDuration {
		return false, 0, 0
	}
	crabs, signed := crabAngles(tr)
	if len(crabs) < d.cfg.MinFixes || median(crabs) < d.cfg.MinCrabDeg {
		return false, 0, 0
	}
	std := stdDev(signed)
	if std >= d.cfg.ConstantBiasStdDeg {
		return false, 0, 0
	}
	if turnOrPort(tr, d.cfg.MaxROTDegMin, d.cfg.MaxCOGChangeDeg) {
		return false, 0, 0
	}
	return true, std, mean(signed)
}

func crabAngles(fixes []core.Fix) (abs, signed []float64) {
	for _, f := range fixes {
		cog, okCOG := cogValue(f)
		heading, okHeading := headingValue(f)
		if !okCOG || !okHeading {
			continue
		}
		crab := core.Wrap180(cog - heading)
		signed = append(signed, crab)
		abs = append(abs, math.Abs(crab))
	}
	return abs, signed
}

func windowEndingAt(tr []core.Fix, end int, window time.Duration, minFixes int) []core.Fix {
	start := end
	for start > 0 && tr[end].EventTS.Sub(tr[start-1].EventTS) <= window {
		start--
	}
	if end-start+1 < minFixes {
		return nil
	}
	return tr[start : end+1]
}

func turnOrPort(fixes []core.Fix, maxROT, maxCOGChange float64) bool {
	for _, f := range fixes {
		if rot, ok := rotValue(f); ok && math.Abs(rot) >= maxROT {
			return true
		}
	}
	firstCOG, okFirst := cogValue(fixes[0])
	lastCOG, okLast := cogValue(fixes[len(fixes)-1])
	if okFirst && okLast && math.Abs(core.Wrap180(lastCOG-firstCOG)) >= maxCOGChange {
		return true
	}
	return false
}

func (d *Sideslip) biasFinding(tr []core.Fix, std, signed float64) core.Anomaly {
	crabs, _ := crabAngles(tr)
	medianAbs := median(crabs)
	first, last := tr[0], tr[len(tr)-1]
	sog, _ := medianSOG(tr)
	distanceM := core.DistanceM(first.Lat, first.Lon, last.Lat, last.Lon)
	evidence := map[string]any{
		"median_crab_deg":  round(medianAbs, 2),
		"crab_std_deg":     round(std, 2),
		"signed_mean_deg":  round(signed, 2),
		"duration_s":       round(last.EventTS.Sub(first.EventTS).Seconds(), 1),
		"sog_kn":           round(sog, 2),
		"lateral_offset_m": round(distanceM*math.Sin(medianAbs*math.Pi/180), 1),
		"constant_bias":    true,
		"note":             "possible compass or installation error",
	}
	summary := fmt.Sprintf("Persistent %.0f° heading offset for %s; possible compass installation error",
		medianAbs, formatDuration(last.EventTS.Sub(first.EventTS).Seconds()))
	return makeAnomaly(last.MMSI, "HEADING_OFFSET_PERSISTENT", SideslipVersion,
		first.EventTS, last.EventTS, 0.35, 0.6, summary, evidence)
}
