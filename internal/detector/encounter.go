package detector

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"time"

	"ais-scope/internal/core"
)

const (
	EncounterDetector = "encounter"
	EncounterVersion  = "encounter-v0.3"
	EncounterCode     = "ENCOUNTER"
)

// Encounter kinds, reported in the evidence key "kind".
const (
	// EncounterRendezvous: both vessels slow and alongside.
	EncounterRendezvous = "rendezvous"
	// EncounterInterdiction: one vessel approached fast and the other, which
	// had been under way, stopped alongside it.
	EncounterInterdiction = "interdiction"
)

// EncounterConfig describes a low-speed meeting at sea: two ships stay within
// CloseDistanceM below MaxSOGKn for MinCloseDuration, then separate beyond
// EndDistanceM for MinEndDuration, at any speed. The meeting has to happen
// away from harbour. The ApproachWindow before it decides the kind.
type EncounterConfig struct {
	PairWindow       time.Duration
	SampleStep       time.Duration
	MaxFixGap        time.Duration
	MinHarbourDistM  float64
	CloseDistanceM   float64
	MinCloseDuration time.Duration
	EndDistanceM     float64
	MinEndDuration   time.Duration
	MaxSOGKn         float64
	// ApproachWindow is how far before the close phase the approach speeds
	// are read. An interdiction needs one vessel at FastApproachKn or more
	// (and at least FastApproachRatio times the other's top speed), and the
	// other under way (UnderwayKn) and then stopped (StopSOGKn, median of
	// the close phase).
	ApproachWindow    time.Duration
	FastApproachKn    float64
	FastApproachRatio float64
	UnderwayKn        float64
	StopSOGKn         float64
}

func DefaultEncounterConfig() EncounterConfig {
	return EncounterConfig{
		PairWindow:        2 * time.Hour,
		SampleStep:        30 * time.Second,
		MaxFixGap:         5 * time.Minute,
		MinHarbourDistM:   5000,
		CloseDistanceM:    100,
		MinCloseDuration:  15 * time.Minute,
		EndDistanceM:      500,
		MinEndDuration:    45 * time.Minute,
		MaxSOGKn:          5,
		ApproachWindow:    20 * time.Minute,
		FastApproachKn:    15,
		FastApproachRatio: 1.5,
		UnderwayKn:        3,
		StopSOGKn:         1,
	}
}

// Encounter is the cross-vessel detector for low-speed meetings that are not
// collisions. It keeps just enough state to emit one finding per encounter and
// to remember CPA times of collisions that must suppress an encounter.
type Encounter struct {
	cfg EncounterConfig
	// emitted holds, per pair, when each emitted encounter ended (the end
	// of the separation that closed it).
	emitted       map[[2]int64][]time.Time
	collisionCPAs map[[2]int64][]time.Time
}

func NewEncounter(cfg EncounterConfig) *Encounter {
	def := DefaultEncounterConfig()
	if cfg.PairWindow <= 0 {
		cfg.PairWindow = def.PairWindow
	}
	if cfg.SampleStep <= 0 {
		cfg.SampleStep = def.SampleStep
	}
	if cfg.MaxFixGap <= 0 {
		cfg.MaxFixGap = def.MaxFixGap
	}
	if cfg.MinHarbourDistM <= 0 {
		cfg.MinHarbourDistM = def.MinHarbourDistM
	}
	if cfg.CloseDistanceM <= 0 {
		cfg.CloseDistanceM = def.CloseDistanceM
	}
	if cfg.MinCloseDuration <= 0 {
		cfg.MinCloseDuration = def.MinCloseDuration
	}
	if cfg.EndDistanceM <= 0 {
		cfg.EndDistanceM = def.EndDistanceM
	}
	if cfg.MinEndDuration <= 0 {
		cfg.MinEndDuration = def.MinEndDuration
	}
	if cfg.MaxSOGKn <= 0 {
		cfg.MaxSOGKn = def.MaxSOGKn
	}
	if cfg.ApproachWindow <= 0 {
		cfg.ApproachWindow = def.ApproachWindow
	}
	if cfg.FastApproachKn <= 0 {
		cfg.FastApproachKn = def.FastApproachKn
	}
	if cfg.FastApproachRatio <= 0 {
		cfg.FastApproachRatio = def.FastApproachRatio
	}
	if cfg.UnderwayKn <= 0 {
		cfg.UnderwayKn = def.UnderwayKn
	}
	if cfg.StopSOGKn <= 0 {
		cfg.StopSOGKn = def.StopSOGKn
	}
	return &Encounter{
		cfg:           cfg,
		emitted:       map[[2]int64][]time.Time{},
		collisionCPAs: map[[2]int64][]time.Time{},
	}
}

// EvaluateCandidates runs the encounter detector over the same spatial pairs
// as the collision detector. Collisions from the current snapshot are recorded
// before evaluation so a close approach already explained as a collision is
// never also reported as an encounter. Vessel metadata, where known, supplies
// the ship types for the service-craft exclusion.
func (e *Encounter) EvaluateCandidates(tracks map[int64][]core.Fix, vessels map[int64]core.Vessel, port PortFunc, harbour HarbourFunc, collisions []core.Anomaly) []core.Anomaly {
	if harbour == nil {
		harbour = HarbourDistanceM
	}
	for _, a := range collisions {
		e.RecordCollision(a)
	}
	e.prune(latestFixTime(tracks).Add(-24 * time.Hour))
	out := []core.Anomaly{}
	for _, pair := range nearbyPairs(tracks, pairCellM) {
		out = append(out, e.evaluatePair(tracks[pair[0]], tracks[pair[1]], port, harbour, false,
			serviceCraftPair(vessels, pair))...)
	}
	return out
}

// prune bounds the detector's memory. A day is far longer than the two-hour
// encounter window, so dropping older ids cannot re-emit a live encounter.
func (e *Encounter) prune(before time.Time) {
	for pair, ends := range e.emitted {
		kept := ends[:0]
		for _, end := range ends {
			if !end.Before(before) {
				kept = append(kept, end)
			}
		}
		if len(kept) == 0 {
			delete(e.emitted, pair)
		} else {
			e.emitted[pair] = kept
		}
	}
	for pair, times := range e.collisionCPAs {
		kept := times[:0]
		for _, at := range times {
			if !at.Before(before) {
				kept = append(kept, at)
			}
		}
		if len(kept) == 0 {
			delete(e.collisionCPAs, pair)
		} else {
			e.collisionCPAs[pair] = kept
		}
	}
}

func latestFixTime(tracks map[int64][]core.Fix) time.Time {
	var latest time.Time
	for _, fixes := range tracks {
		for _, f := range fixes {
			if f.EventTS.After(latest) {
				latest = f.EventTS
			}
		}
	}
	return latest
}

// RecordCollision remembers the CPA of a collision finding. A collision that
// was already reported in an earlier snapshot still has to suppress a later
// encounter finding for the same close approach.
func (e *Encounter) RecordCollision(a core.Anomaly) {
	pair := anomalyPair(a)
	if pair[0] == 0 || pair[1] == 0 {
		return
	}
	var evidence struct {
		CPATime string `json:"cpa_time"`
	}
	if err := json.Unmarshal(a.Evidence, &evidence); err != nil || evidence.CPATime == "" {
		return
	}
	at, err := time.Parse(time.RFC3339, evidence.CPATime)
	if err != nil {
		return
	}
	for _, seen := range e.collisionCPAs[pair] {
		if seen.Equal(at) {
			return
		}
	}
	e.collisionCPAs[pair] = append(e.collisionCPAs[pair], at)
}

func anomalyPair(a core.Anomaly) [2]int64 {
	low, high := a.MMSI, a.RelatedMMSI
	if low == 0 || high == 0 {
		return [2]int64{0, 0}
	}
	if high < low {
		low, high = high, low
	}
	return [2]int64{low, high}
}

// EvaluatePair compares two vessel tracks. It returns a finding only after the
// full encounter, including the sustained separation that ends it, is present
// in the supplied window.
func (e *Encounter) EvaluatePair(a, b []core.Fix, port PortFunc, harbour HarbourFunc) []core.Anomaly {
	return e.evaluatePair(a, b, port, harbour, false, false)
}

// evaluatePair is EvaluatePair with a history switch. Live (history false),
// the pair is cut to the PairWindow before its newest fix and only the first
// encounter is returned. Over a whole history every encounter is returned,
// and each finding ends when its separation is complete rather than at the
// end of the window. service marks a pair with a pilot, SAR, tug, port
// tender, anti-pollution or law-enforcement vessel.
func (e *Encounter) evaluatePair(a, b []core.Fix, port PortFunc, harbour HarbourFunc, history, service bool) []core.Anomaly {
	if harbour == nil {
		harbour = HarbourDistanceM
	}
	aTrack, bTrack := sortedFixes(a), sortedFixes(b)
	if len(aTrack) < 2 || len(bTrack) < 2 {
		return nil
	}
	lowMMSI, highMMSI := aTrack[0].MMSI, bTrack[0].MMSI
	pair := [2]int64{lowMMSI, highMMSI}
	if highMMSI < lowMMSI {
		pair[0], pair[1] = highMMSI, lowMMSI
		lowTrack, highTrack := bTrack, aTrack
		aTrack, bTrack = lowTrack, highTrack
	}
	latest := aTrack[len(aTrack)-1].EventTS
	if bTrack[len(bTrack)-1].EventTS.After(latest) {
		latest = bTrack[len(bTrack)-1].EventTS
	}
	// The approach before the window's first close sample decides the kind,
	// so live keeps ApproachWindow more than the pair window.
	if !history {
		start := latest.Add(-e.cfg.PairWindow - e.cfg.ApproachWindow)
		aTrack = fixesInWindow(aTrack, start, latest)
		bTrack = fixesInWindow(bTrack, start, latest)
	}
	samples := encounterSamples(aTrack, bTrack, e.cfg, history)
	if len(samples) < 2 {
		return nil
	}

	closeOK := func(s encounterSample) bool {
		return s.ok && s.distanceM <= e.cfg.CloseDistanceM &&
			s.sogA < e.cfg.MaxSOGKn && s.sogB < e.cfg.MaxSOGKn
	}
	farOK := func(s encounterSample) bool {
		return s.ok && s.distanceM > e.cfg.EndDistanceM
	}
	out := []core.Anomaly{}
	for i := 0; i < len(samples); {
		if !closeOK(samples[i]) {
			i++
			continue
		}
		closeEnd := i + 1
		for closeEnd < len(samples) && closeOK(samples[closeEnd]) {
			closeEnd++
		}
		closeFor := samples[closeEnd-1].at.Sub(samples[i].at)
		if closeFor >= e.cfg.MinCloseDuration {
			if finding := e.maybeFinding(pair, samples, i, closeEnd, farOK, port, harbour, history, service); finding != nil {
				out = append(out, *finding)
				if !history {
					return out
				}
			}
		}
		i = closeEnd
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (e *Encounter) maybeFinding(pair [2]int64, samples []encounterSample, closeStart, closeEnd int,
	farOK func(encounterSample) bool, port PortFunc, harbour HarbourFunc, history, service bool) *core.Anomaly {
	sepStart := -1
	sepEnd := -1
	for i := closeEnd; i < len(samples); {
		if !farOK(samples[i]) {
			i++
			continue
		}
		end := i + 1
		for end < len(samples) && farOK(samples[end]) {
			end++
		}
		if samples[end-1].at.Sub(samples[i].at) >= e.cfg.MinEndDuration {
			sepStart, sepEnd = i, end
			break
		}
		i = end
	}
	if sepStart < 0 {
		return nil
	}
	// Every sample from first contact to sustained separation must be usable
	// and away from harbour; a coverage gap leaves the meeting unsupported.
	// The close phase is below MaxSOGKn by construction; the departure that
	// follows it may be at any speed.
	minHarbour := math.Inf(1)
	hasHarbour := false
	maxSOG := 0.0
	for i := closeStart; i < sepStart; i++ {
		s := samples[i]
		if !s.ok {
			return nil
		}
		if port != nil && (port(s.latA, s.lonA, s.at) || port(s.latB, s.lonB, s.at)) {
			return nil
		}
		for _, d := range []float64{harbour(s.latA, s.lonA, s.at), harbour(s.latB, s.lonB, s.at)} {
			if !math.IsInf(d, 0) {
				hasHarbour = true
				minHarbour = math.Min(minHarbour, d)
			}
		}
		if i < closeEnd {
			maxSOG = mathMax(maxSOG, mathMax(s.sogA, s.sogB))
		}
	}
	if hasHarbour && minHarbour < e.cfg.MinHarbourDistM {
		return nil
	}
	// Pilot boarding, towing, SAR and patrol work near a harbour approach is
	// routine.
	if service && hasHarbour && minHarbour < ServiceCraftHarbourM {
		return nil
	}

	startedAt := samples[closeStart].at
	endedAt := samples[sepStart].at.Add(e.cfg.MinEndDuration)
	// A collision at the same time explains the close approach; report it as
	// a collision instead of an encounter.
	for _, cpa := range e.collisionCPAs[pair] {
		if !cpa.Before(startedAt.Add(-5*time.Minute)) && !cpa.After(endedAt.Add(5*time.Minute)) {
			return nil
		}
	}
	// Live, the pair window trails the newest fix, so a long close phase
	// loses its first samples poll by poll and startedAt moves forward. An
	// encounter already emitted for the pair that has not ended before this
	// one starts is the same meeting.
	for _, end := range e.emitted[pair] {
		if !end.Before(startedAt) {
			return nil
		}
	}
	e.emitted[pair] = append(e.emitted[pair], endedAt)

	// Live, the finding ends on the newest sample so the buffer keeps it on
	// the fix that carried it. Over a whole history the newest sample can be
	// days later, so the finding ends with the separation.
	last := endedAt
	if !history && len(samples) > 0 && samples[len(samples)-1].at.After(last) {
		last = samples[len(samples)-1].at
	}
	first := samples[closeStart]
	lat, lon := midpointPositions(first.latA, first.lonA, first.latB, first.lonB)
	approach := e.classify(pair, samples, closeStart, closeEnd)
	closeFor := samples[closeEnd-1].at.Sub(startedAt)
	sepFor := samples[sepEnd-1].at.Sub(samples[sepStart].at)
	harbourDistance := any("unknown")
	harbourSummary := "unknown distance to harbour"
	if hasHarbour {
		harbourDistance = round(minHarbour, 0)
		harbourSummary = fmt.Sprintf("%.1f km from harbour", minHarbour/1000)
	}
	evidence := map[string]any{
		"mmsi":                    pair[0],
		"related_mmsi":            pair[1],
		"close_distance_m":        e.cfg.CloseDistanceM,
		"close_duration_min":      round(closeFor.Minutes(), 1),
		"end_distance_m":          e.cfg.EndDistanceM,
		"separation_duration_min": round(sepFor.Minutes(), 1),
		"max_sog_kn":              round(maxSOG, 2),
		"harbour_distance_m":      harbourDistance,
		"encounter_ended_at":      endedAt.UTC().Format(time.RFC3339),
		"separation_started_at":   samples[sepStart].at.UTC().Format(time.RFC3339),
		"both_tracks":             []int64{pair[0], pair[1]},
		"kind":                    approach.kind,
		"approach_window_min":     e.cfg.ApproachWindow.Minutes(),
		"approach_max_sog_kn":     approach.maxSOGEvidence(),
		"close_median_sog_kn":     []float64{round(approach.closeMedian[0], 2), round(approach.closeMedian[1], 2)},
		"label":                   "Encounter",
		"caveat":                  "Two vessels stayed close at low speed away from harbour; AIS does not indicate contact",
	}
	anchorEvidence(evidence, lat, lon, lat, lon)
	severity := 0.35
	summary := fmt.Sprintf("Rendezvous: two vessels stayed within %.0f m for %.0f min at under %.0f kn, %s",
		e.cfg.CloseDistanceM, closeFor.Minutes(), e.cfg.MaxSOGKn, harbourSummary)
	if approach.kind == EncounterInterdiction {
		evidence["approaching_mmsi"] = approach.approacher
		evidence["stopped_mmsi"] = approach.stopped
		severity = 0.5
		summary = fmt.Sprintf("Interdiction: a vessel approached at %.0f kn and the other stopped within %.0f m for %.0f min, %s",
			approach.fastKn, e.cfg.CloseDistanceM, closeFor.Minutes(), harbourSummary)
	}
	a := makeAnomaly(pair[0], EncounterCode, EncounterVersion, startedAt, last,
		severity, 0.6, summary, evidence)
	a.RelatedMMSI = pair[1]
	return &a
}

// encounterApproach describes how the two vessels came together: the top
// speed of each over the ApproachWindow before the close phase (ok false
// without usable samples there) and the median speed of each while close.
type encounterApproach struct {
	kind        string
	maxSOG      [2]float64
	hasApproach [2]bool
	closeMedian [2]float64
	approacher  int64
	stopped     int64
	fastKn      float64
}

func (a encounterApproach) maxSOGEvidence() []any {
	out := []any{}
	for i := range a.maxSOG {
		if a.hasApproach[i] {
			out = append(out, round(a.maxSOG[i], 2))
		} else {
			out = append(out, "unknown")
		}
	}
	return out
}

// classify labels the encounter. Interdiction needs positive evidence: one
// vessel came in fast, the other had been under way and stopped alongside.
// Everything else, including a meeting whose approach is not in the window,
// is a rendezvous: both slow and alongside, which the close phase shows.
func (e *Encounter) classify(pair [2]int64, samples []encounterSample, closeStart, closeEnd int) encounterApproach {
	out := encounterApproach{kind: EncounterRendezvous}
	from := samples[closeStart].at.Add(-e.cfg.ApproachWindow)
	for i := closeStart - 1; i >= 0 && !samples[i].at.Before(from); i-- {
		s := samples[i]
		if !s.ok {
			continue
		}
		for v, sog := range [2]float64{s.sogA, s.sogB} {
			out.hasApproach[v] = true
			out.maxSOG[v] = mathMax(out.maxSOG[v], sog)
		}
	}
	close := [2][]float64{}
	for i := closeStart; i < closeEnd; i++ {
		close[0] = append(close[0], samples[i].sogA)
		close[1] = append(close[1], samples[i].sogB)
	}
	for v := range close {
		out.closeMedian[v] = median(close[v])
	}
	for fast, slow := 0, 1; fast < 2; fast, slow = fast+1, slow-1 {
		if !out.hasApproach[fast] || !out.hasApproach[slow] {
			continue
		}
		if out.maxSOG[fast] >= e.cfg.FastApproachKn &&
			out.maxSOG[fast] >= e.cfg.FastApproachRatio*out.maxSOG[slow] &&
			out.maxSOG[slow] >= e.cfg.UnderwayKn &&
			out.closeMedian[slow] <= e.cfg.StopSOGKn {
			out.kind = EncounterInterdiction
			out.approacher, out.stopped = pair[fast], pair[slow]
			out.fastKn = out.maxSOG[fast]
		}
	}
	return out
}

type encounterSample struct {
	at        time.Time
	distanceM float64
	sogA      float64
	sogB      float64
	latA      float64
	lonA      float64
	latB      float64
	lonB      float64
	ok        bool
}

// encounterSamples resamples both tracks on a common SampleStep grid. With
// skipGaps, a run of samples that a fix gap longer than MaxFixGap makes
// unusable is collapsed into one unusable sample. The encounter rule treats
// any unusable sample as a break, so the result is the same, but a long
// history with sparse stored fixes is not resampled every 30 s.
func encounterSamples(a, b []core.Fix, cfg EncounterConfig, skipGaps bool) []encounterSample {
	if len(a) == 0 || len(b) == 0 {
		return nil
	}
	first := a[0].EventTS
	if b[0].EventTS.After(first) {
		first = b[0].EventTS
	}
	last := a[len(a)-1].EventTS
	if b[len(b)-1].EventTS.Before(last) {
		last = b[len(b)-1].EventTS
	}
	if last.Before(first) {
		return nil
	}
	out := []encounterSample{}
	for at := first; !at.After(last); at = at.Add(cfg.SampleStep) {
		prevA, nextA, okA := bracketFix(a, at)
		prevB, nextB, okB := bracketFix(b, at)
		gapA := !okA || nextA.EventTS.Sub(prevA.EventTS) > cfg.MaxFixGap
		gapB := !okB || nextB.EventTS.Sub(prevB.EventTS) > cfg.MaxFixGap
		if gapA || gapB {
			out = append(out, encounterSample{at: at})
			if skipGaps && okA && okB {
				// Every grid time up to and including the fix that ends the
				// gap has the same bracketing fixes, so it is unusable too.
				skipTo := at
				if gapA && nextA.EventTS.After(skipTo) {
					skipTo = nextA.EventTS
				}
				if gapB && nextB.EventTS.After(skipTo) {
					skipTo = nextB.EventTS
				}
				steps := skipTo.Sub(first)/cfg.SampleStep + 1
				at = first.Add(steps * cfg.SampleStep).Add(-cfg.SampleStep)
			}
			continue
		}
		sogA, hasSogA := interpolateSOG(prevA, nextA, at)
		sogB, hasSogB := interpolateSOG(prevB, nextB, at)
		pa := interpolate(prevA, nextA, at)
		pb := interpolate(prevB, nextB, at)
		out = append(out, encounterSample{
			at: at, distanceM: core.DistanceM(pa.Lat, pa.Lon, pb.Lat, pb.Lon),
			sogA: sogA, sogB: sogB, latA: pa.Lat, lonA: pa.Lon, latB: pb.Lat, lonB: pb.Lon,
			ok: hasSogA && hasSogB,
		})
	}
	return out
}

func fixesInWindow(track []core.Fix, start, end time.Time) []core.Fix {
	out := []core.Fix{}
	for _, f := range track {
		if !f.EventTS.Before(start) && !f.EventTS.After(end) {
			out = append(out, f)
		}
	}
	return out
}

func bracketFix(track []core.Fix, at time.Time) (core.Fix, core.Fix, bool) {
	if len(track) == 0 || at.Before(track[0].EventTS) || at.After(track[len(track)-1].EventTS) {
		return core.Fix{}, core.Fix{}, false
	}
	i := sort.Search(len(track), func(i int) bool { return !track[i].EventTS.Before(at) })
	if i == 0 {
		return track[0], track[0], true
	}
	if i == len(track) {
		return track[len(track)-1], track[len(track)-1], true
	}
	return track[i-1], track[i], true
}

func interpolateSOG(a, b core.Fix, at time.Time) (float64, bool) {
	sogA, okA := sogValue(a)
	sogB, okB := sogValue(b)
	if !okA || !okB {
		return 0, false
	}
	dt := b.EventTS.Sub(a.EventTS).Seconds()
	if dt <= 0 {
		return sogA, true
	}
	fraction := clamp(at.Sub(a.EventTS).Seconds()/dt, 0, 1)
	return sogA + (sogB-sogA)*fraction, true
}

func midpointPositions(latA, lonA, latB, lonB float64) (float64, float64) {
	return (latA + latB) / 2, lonA + core.Wrap180(lonB-lonA)/2
}
