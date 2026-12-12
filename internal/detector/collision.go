package detector

import (
	"fmt"
	"math"
	"time"

	"ais-scope/internal/core"
)

const (
	CollisionDetector = "suspected_collision"
	CollisionVersion  = "suspected_collision-v0.3"
)

type CollisionConfig struct {
	PairWindow         time.Duration
	MinFixes           int
	MaxInterpolationS  time.Duration
	MaxCPA             float64
	HardCPA            float64
	MinSOGBeforeKn     float64
	SpeedDropRatio     float64
	AbsoluteDropFromKn float64
	AbsoluteDropToKn   float64
	CourseChangeDeg    float64
	SideslipChangeDeg  float64
	MinSpeedChangeKn   float64
	DecelerationFactor float64
	TrackEndDistanceM  float64
	TrackEndSilence    time.Duration
	PortDistanceM      float64
	PortBufferM        float64
	MaxTrackAge        time.Duration
	StaleAfter         time.Duration
	StationarySOGKn    float64
	// ApproachLookback and MinApproachClosingKn describe the final approach:
	// the range closing rate over the ApproachLookback before CPA. Below
	// MinApproachClosingKn the vessels were brought alongside under control
	// (pilot boarding, a patrol stopping a ship, a planned rendezvous), so a
	// stop at CPA is not collision evidence.
	ApproachLookback     time.Duration
	MinApproachClosingKn float64
}

func DefaultCollisionConfig() CollisionConfig {
	return CollisionConfig{
		PairWindow:         10 * time.Minute,
		MinFixes:           3,
		MaxInterpolationS:  60 * time.Second,
		MaxCPA:             300, // severity scale; HardCPA is the rejection gate
		HardCPA:            100,
		MinSOGBeforeKn:     3,
		SpeedDropRatio:     0.7,
		AbsoluteDropFromKn: 6,
		AbsoluteDropToKn:   2,
		CourseChangeDeg:    30,
		SideslipChangeDeg:  30,
		MinSpeedChangeKn:   2,
		DecelerationFactor: 2,
		TrackEndDistanceM:  500,
		TrackEndSilence:    30 * time.Minute,
		PortDistanceM:      500,
		PortBufferM:        1000,
		MaxTrackAge:        120 * time.Minute,
		StaleAfter:         20 * time.Minute,
		StationarySOGKn:    0.5,
		// A ship that hits another closes at its own speed until contact; one
		// that comes alongside has shed almost all of it in the last minute.
		ApproachLookback:     60 * time.Second,
		MinApproachClosingKn: 3,
	}
}

type SuspectedCollision struct {
	cfg      CollisionConfig
	shipType *int
	port     PortFunc
	harbour  HarbourFunc
	evalTime time.Time
}

func NewSuspectedCollision(cfg CollisionConfig) *SuspectedCollision {
	def := DefaultCollisionConfig()
	if cfg.PairWindow <= 0 {
		cfg.PairWindow = def.PairWindow
	}
	if cfg.MinFixes < 2 {
		cfg.MinFixes = def.MinFixes
	}
	if cfg.MaxInterpolationS <= 0 {
		cfg.MaxInterpolationS = def.MaxInterpolationS
	}
	if cfg.MaxCPA <= 0 {
		cfg.MaxCPA = def.MaxCPA
	}
	if cfg.HardCPA <= 0 {
		cfg.HardCPA = def.HardCPA
	}
	if cfg.MinSOGBeforeKn <= 0 {
		cfg.MinSOGBeforeKn = def.MinSOGBeforeKn
	}
	if cfg.SpeedDropRatio <= 0 {
		cfg.SpeedDropRatio = def.SpeedDropRatio
	}
	if cfg.AbsoluteDropFromKn <= 0 {
		cfg.AbsoluteDropFromKn = def.AbsoluteDropFromKn
	}
	if cfg.AbsoluteDropToKn <= 0 {
		cfg.AbsoluteDropToKn = def.AbsoluteDropToKn
	}
	if cfg.CourseChangeDeg <= 0 {
		cfg.CourseChangeDeg = def.CourseChangeDeg
	}
	if cfg.SideslipChangeDeg <= 0 {
		cfg.SideslipChangeDeg = def.SideslipChangeDeg
	}
	if cfg.MinSpeedChangeKn <= 0 {
		cfg.MinSpeedChangeKn = def.MinSpeedChangeKn
	}
	if cfg.DecelerationFactor <= 0 {
		cfg.DecelerationFactor = def.DecelerationFactor
	}
	if cfg.TrackEndDistanceM <= 0 {
		cfg.TrackEndDistanceM = def.TrackEndDistanceM
	}
	if cfg.TrackEndSilence <= 0 {
		cfg.TrackEndSilence = def.TrackEndSilence
	}
	if cfg.PortDistanceM <= 0 {
		cfg.PortDistanceM = def.PortDistanceM
	}
	if cfg.PortBufferM <= 0 {
		cfg.PortBufferM = def.PortBufferM
	}
	if cfg.MaxTrackAge <= 0 {
		cfg.MaxTrackAge = def.MaxTrackAge
	}
	if cfg.StaleAfter <= 0 {
		cfg.StaleAfter = def.StaleAfter
	}
	if cfg.StationarySOGKn <= 0 {
		cfg.StationarySOGKn = def.StationarySOGKn
	}
	if cfg.ApproachLookback <= 0 {
		cfg.ApproachLookback = def.ApproachLookback
	}
	if cfg.MinApproachClosingKn <= 0 {
		cfg.MinApproachClosingKn = def.MinApproachClosingKn
	}
	return &SuspectedCollision{cfg: cfg, port: NoPort, harbour: HarbourDistanceM}
}

// WithShipType sets the type used for the deceleration limit of the vessel
// with the lower MMSI. It is a hint; the trigger uses the larger of both
// vessels' limits.
func (d *SuspectedCollision) WithShipType(code *int) *SuspectedCollision {
	d.shipType = code
	return d
}

// WithPort injects an authoritative port/anchorage polygon function for the
// fleet-wide candidate scan. The small built-in harbour list is only a fallback.
func (d *SuspectedCollision) WithPort(fn PortFunc) *SuspectedCollision {
	d.port = fn
	return d
}

// WithHarbour injects the distance-to-harbour function. Tests can isolate the
// other gates with NoHarbours; production uses HarbourDistanceM by default.
func (d *SuspectedCollision) WithHarbour(fn HarbourFunc) *SuspectedCollision {
	d.harbour = fn
	return d
}

// WithEvalTime fixes the clock used for the track-age gate. Replay uses the
// newest fix in the snapshot so historical data stays re-evaluable.
func (d *SuspectedCollision) WithEvalTime(at time.Time) *SuspectedCollision {
	d.evalTime = at
	return d
}

// EvaluatePair compares two vessels. It is a cross-vessel stage: callers pair
// tracks with a spatial index rather than comparing every vessel to every
// other vessel. EvaluateCandidates supplies the snapshot clock; a direct call
// falls back to the newest fix in the pair.
func (d *SuspectedCollision) EvaluatePair(a, b []core.Fix, coverage CoverageFunc, port PortFunc) []core.Anomaly {
	return d.evaluatePair(a, b, coverage, port, d.harbour, d.evalTime, false)
}

// evaluatePair is EvaluatePair with the snapshot clock and a service-craft
// flag: service marks a pair with a pilot, SAR, tug, port tender,
// anti-pollution or law-enforcement vessel (AIS types 50-55).
func (d *SuspectedCollision) evaluatePair(a, b []core.Fix, coverage CoverageFunc, port PortFunc, harbour HarbourFunc, evalTime time.Time, service bool) []core.Anomaly {
	aTrack, bTrack := sortedFixes(a), sortedFixes(b)
	if len(aTrack) < d.cfg.MinFixes || len(bTrack) < d.cfg.MinFixes {
		return nil
	}
	if evalTime.IsZero() {
		evalTime = aTrack[len(aTrack)-1].EventTS
		if bTrack[len(bTrack)-1].EventTS.After(evalTime) {
			evalTime = bTrack[len(bTrack)-1].EventTS
		}
	}
	// Historical replay sets evalTime to the newest fix in the snapshot, so this
	// rejects tracks that stopped updating over two hours before the event
	// without suppressing re-evaluation of old databases.
	cutoff := evalTime.Add(-d.cfg.MaxTrackAge)
	if aTrack[len(aTrack)-1].EventTS.Before(cutoff) ||
		bTrack[len(bTrack)-1].EventTS.Before(cutoff) {
		return nil
	}
	// A track that stopped reporting while still making way is not evidence of
	// contact. Only a stationary stale track (AIS silence at berth) is allowed.
	if d.staleTrack(aTrack, bTrack) || d.staleTrack(bTrack, aTrack) {
		return nil
	}
	end := aTrack[len(aTrack)-1].EventTS
	if bTrack[len(bTrack)-1].EventTS.After(end) {
		end = bTrack[len(bTrack)-1].EventTS
	}
	start := end.Add(-d.cfg.PairWindow)
	// The final approach can begin before the pair window, so it is measured
	// on the whole supplied tracks.
	aFull, bFull := aTrack, bTrack
	aTrack = fixesBetween(aTrack, start, end)
	bTrack = fixesBetween(bTrack, start, end)
	if len(aTrack) < d.cfg.MinFixes || len(bTrack) < d.cfg.MinFixes {
		return nil
	}
	// Berthing, locks, and anchorages are benign. Reject before looking at CPA
	// so a slow manoeuvre in a harbour never reaches the kinematic stage.
	for _, f := range append(append([]core.Fix{}, aTrack...), bTrack...) {
		if d.nearPortAt(f, port, harbour) {
			return nil
		}
	}

	// CPA is the distance between positions at one common time. The projected
	// positions are kept so the hard gate and evidence describe the same event.
	cpa := closestApproach(aTrack, bTrack, d.cfg.MaxInterpolationS)
	if cpa.distanceM > d.cfg.HardCPA || cpa.distanceM > d.cfg.MaxCPA {
		return nil
	}
	if d.nearPortAt(core.Fix{Lat: cpa.lat, Lon: cpa.lon, EventTS: cpa.at}, port, harbour) {
		return nil
	}
	var portDistanceM any
	if harbour != nil {
		if distance := harbour(cpa.lat, cpa.lon, cpa.at); !math.IsInf(distance, 1) {
			portDistanceM = round(distance, 1)
			// Service craft alongside another vessel in a harbour approach
			// (pilot boarding, towing, berthing assistance) is routine.
			if service && distance < ServiceCraftHarbourM {
				return nil
			}
		}
	}
	// At least one vessel has to be genuinely under way before the event. Use a
	// short median so one 3 kn sway spike cannot qualify an anchored vessel.
	preA := fixesUpTo(aTrack, cpa.at)
	preB := fixesUpTo(bTrack, cpa.at)
	movingA := movingBefore(preA, d.cfg.MinSOGBeforeKn)
	movingB := movingBefore(preB, d.cfg.MinSOGBeforeKn)
	if !movingA && !movingB {
		return nil
	}
	// A majority of anchored/moored/aground reports is a stronger benign
	// explanation than a low reported SOG alone (COG becomes noisy at anchor).
	if stationaryByStatus(preA) || stationaryByStatus(preB) {
		return nil
	}
	// A controlled approach: the range was closing slowly just before CPA.
	// When the closing rate cannot be measured (a fix gap, or CPA at the start
	// of the window) the finding is kept.
	approachKn, hasApproach := approachClosingKn(aFull, bFull, cpa, d.cfg.ApproachLookback, 3*d.cfg.MaxInterpolationS)
	if hasApproach && approachKn < d.cfg.MinApproachClosingKn {
		return nil
	}
	ta, tb := transition(aTrack, cpa.at), transition(bTrack, cpa.at)
	triggerA := d.kinematic(ta, aTrack, bTrack, coverage, cpa)
	triggerB := d.kinematic(tb, bTrack, aTrack, coverage, cpa)
	// A close approach alone, including a silent track end, is not enough: one
	// ship must show a significant speed, direction, or sideslip change.
	if !triggerA.d && !triggerB.d {
		return nil
	}

	dropRatio := 0.0
	if ta.preSOG > 0 {
		dropRatio = (ta.preSOG - ta.postSOG) / math.Max(ta.preSOG, 0.1)
	}
	if tb.preSOG > 0 {
		dropRatio = mathMax(dropRatio, (tb.preSOG-tb.postSOG)/math.Max(tb.preSOG, 0.1))
	}
	absoluteStop := (ta.preSOG >= d.cfg.AbsoluteDropFromKn && ta.postSOG <= d.cfg.AbsoluteDropToKn) ||
		(tb.preSOG >= d.cfg.AbsoluteDropFromKn && tb.postSOG <= d.cfg.AbsoluteDropToKn)
	closeness := clamp((d.cfg.MaxCPA-cpa.distanceM)/d.cfg.MaxCPA, 0, 1)
	speedScore := clamp((dropRatio-d.cfg.SpeedDropRatio)/(1-d.cfg.SpeedDropRatio), 0, 1)
	if absoluteStop && speedScore < 0.5 {
		speedScore = 0.5
	}
	courseScore := clamp((math.Abs(ta.courseChange)-d.cfg.CourseChangeDeg)/60, 0, 1)
	if math.Abs(tb.courseChange) > math.Abs(ta.courseChange) {
		courseScore = clamp((math.Abs(tb.courseChange)-d.cfg.CourseChangeDeg)/60, 0, 1)
	}
	termination := 0.0
	if triggerA.terminated || triggerB.terminated {
		termination = 1
	}
	kinematic := mathMax(speedScore, mathMax(courseScore, termination))
	severity := math.Min(0.95, 0.60+0.25*closeness+0.15*kinematic)

	confidence := 0.40
	if len(aTrack) >= 5 && len(bTrack) >= 5 {
		confidence += 0.15
	}
	if triggerA.d && triggerB.d {
		confidence += 0.10
	}
	if triggerA.terminated || triggerB.terminated {
		if coveredBy(coverage, aTrack[len(aTrack)-1]) ||
			coveredBy(coverage, bTrack[len(bTrack)-1]) {
			confidence += 0.10
		}
	}
	// Inside PortDistanceM was already rejected. This softer band is for tracks
	// near, but not inside, the exclusion radius.
	for _, f := range append(append([]core.Fix{}, aTrack...), bTrack...) {
		if nearPort(port, f, d.cfg.PortBufferM) ||
			(harbour != nil && harbour(f.Lat, f.Lon, f.EventTS) < d.cfg.PortBufferM) {
			confidence -= 0.20
			break
		}
	}
	if coverage == nil {
		confidence -= 0.15
	}

	lowMMSI, highMMSI := aTrack[0].MMSI, bTrack[0].MMSI
	lowTrack, highTrack := aTrack, bTrack
	if highMMSI < lowMMSI {
		lowMMSI, highMMSI = highMMSI, lowMMSI
		lowTrack, highTrack = bTrack, aTrack
	}
	evidence := map[string]any{
		"mmsi":                lowMMSI,
		"related_mmsi":        highMMSI,
		"cpa_m":               round(cpa.distanceM, 1),
		"cpa_time":            cpa.at.UTC().Format(time.RFC3339),
		"cpa_lat":             round(cpa.lat, 6),
		"cpa_lon":             round(cpa.lon, 6),
		"cpa_a_lat":           round(cpa.latA, 6),
		"cpa_a_lon":           round(cpa.lonA, 6),
		"cpa_b_lat":           round(cpa.latB, 6),
		"cpa_b_lon":           round(cpa.lonB, 6),
		"cpa_interpolated":    cpa.interpolated,
		"closing_speed_kn":    round(cpa.closingKn, 2),
		"approach_closing_kn": approachEvidence(approachKn, hasApproach),
		"port_distance_m":     portDistanceM,
		"port_exclusion_m":    d.cfg.PortDistanceM,
		"pre_sog_kn":          round(mathMax(ta.preSOG, tb.preSOG), 2),
		"post_sog_kn":         round(mathMin(ta.postSOG, tb.postSOG), 2),
		"speed_change_kn":     round(mathMax(math.Abs(ta.preSOG-ta.postSOG), math.Abs(tb.preSOG-tb.postSOG)), 2),
		"deceleration_kn_min": round(mathMax(ta.decel, tb.decel), 2),
		"excess_deceleration": ta.excessDecel || tb.excessDecel,
		"course_change_deg":   round(mathMax(math.Abs(ta.courseChange), math.Abs(tb.courseChange)), 1),
		"sideslip_change_deg": round(mathMax(math.Abs(ta.sideslipChange), math.Abs(tb.sideslipChange)), 1),
		"significant_change":  triggerA.significant || triggerB.significant,
		"moving_before":       movingA || movingB,
		"track_end":           triggerA.terminated || triggerB.terminated,
		"both_tracks":         []int64{lowMMSI, highMMSI},
		"track_points": map[string]any{
			"a": pointList(lowTrack), "b": pointList(highTrack),
		},
		"label":  "Suspected collision (unconfirmed)",
		"caveat": "AIS cannot confirm contact; close approach and a significant kinematic change only make contact plausible",
	}
	anchorEvidence(evidence, cpa.lat, cpa.lon, cpa.lat, cpa.lon)
	summary := fmt.Sprintf("Two vessels came within %.0f m at %s UTC; AIS cannot confirm contact",
		cpa.distanceM, cpa.at.UTC().Format("15:04"))
	// Contact is never confirmed from AIS alone, so keep this review item below
	// the confidence ceiling used for directly observed anomalies.
	confidence = math.Min(0.90, confidence)
	anomaly := makeAnomaly(lowMMSI, "SUSPECTED_COLLISION", CollisionVersion,
		cpa.at, cpa.at, severity, confidence, summary, evidence)
	anomaly.RelatedMMSI = highMMSI
	return []core.Anomaly{anomaly}
}

// approachClosingKn is the mean rate at which the range shrank over the
// lookback before CPA, in knots. Positions at the start of the lookback are
// interpolated between fixes at most maxGap apart; ok is false when either
// track has no such bracket.
func approachClosingKn(a, b []core.Fix, cpa cpaResult, lookback, maxGap time.Duration) (float64, bool) {
	at := cpa.at.Add(-lookback)
	prevA, nextA, okA := bracketFix(a, at)
	prevB, nextB, okB := bracketFix(b, at)
	if !okA || !okB || nextA.EventTS.Sub(prevA.EventTS) > maxGap || nextB.EventTS.Sub(prevB.EventTS) > maxGap {
		return 0, false
	}
	pa, pb := interpolate(prevA, nextA, at), interpolate(prevB, nextB, at)
	closedM := core.DistanceM(pa.Lat, pa.Lon, pb.Lat, pb.Lon) - cpa.distanceM
	return math.Max(0, closedM) / lookback.Hours() / 1852, true
}

func approachEvidence(kn float64, ok bool) any {
	if !ok {
		return "unknown"
	}
	return round(kn, 2)
}

type kinematic struct {
	preSOG         float64
	postSOG        float64
	courseChange   float64
	sideslipChange float64
	decel          float64
	dtS            float64
	terminated     bool
	significant    bool
	excessDecel    bool
}

type cpaResult struct {
	distanceM    float64
	at           time.Time
	interpolated bool
	closingKn    float64
	lat          float64
	lon          float64
	latA, lonA   float64
	latB, lonB   float64
}

// midpoint is the location used to place the trigger spot. It stays inside the
// antimeridian by interpolating the wrapped longitude difference.
func midpoint(a, b core.Fix) (float64, float64) {
	return (a.Lat + b.Lat) / 2, a.Lon + core.Wrap180(b.Lon-a.Lon)/2
}

type detectedKinematic struct {
	kinematic
	d bool
}

func (d *SuspectedCollision) kinematic(k kinematic, track, other []core.Fix, coverage CoverageFunc, cpa cpaResult) detectedKinematic {
	limit := 2 * accelLimitKnMin(d.shipType)
	inWindow := k.dtS > 0 && k.dtS <= 180
	speedDrop := inWindow && k.preSOG > 0 &&
		((k.preSOG-k.postSOG)/k.preSOG >= d.cfg.SpeedDropRatio ||
			(k.preSOG >= d.cfg.AbsoluteDropFromKn && k.postSOG <= d.cfg.AbsoluteDropToKn))
	speedChange := inWindow && math.Abs(k.preSOG-k.postSOG) >= d.cfg.MinSpeedChangeKn
	courseChange := math.Abs(k.courseChange) >= d.cfg.CourseChangeDeg
	sideslipChange := math.Abs(k.sideslipChange) >= d.cfg.SideslipChangeDeg
	k.significant = speedDrop || speedChange || courseChange || sideslipChange
	// Deceleration still strengthens the finding, but a track that simply goes
	// silent without a kinematic change can no longer trigger a collision.
	k.excessDecel = inWindow && k.decel > limit && courseChange
	k.terminated = d.trackEnded(track, other, coverage, cpa)
	return detectedKinematic{kinematic: k, d: k.significant}
}

func (d *SuspectedCollision) trackEnded(track, other []core.Fix, coverage CoverageFunc, cpa cpaResult) bool {
	if len(track) == 0 || len(other) == 0 {
		return false
	}
	last := track[len(track)-1]
	latest := last.EventTS
	for _, f := range other {
		if f.EventTS.After(latest) {
			latest = f.EventTS
		}
	}
	if latest.Sub(last.EventTS) < d.cfg.TrackEndSilence {
		return false
	}
	minDistance := math.Inf(1)
	for _, f := range other {
		if f.EventTS.Before(last.EventTS) && last.EventTS.Sub(f.EventTS) > 5*time.Minute {
			continue
		}
		minDistance = math.Min(minDistance, core.DistanceM(last.Lat, last.Lon, f.Lat, f.Lon))
	}
	if minDistance > d.cfg.TrackEndDistanceM {
		return false
	}
	if coverage != nil && !coverage(last.Lat, last.Lon, last.EventTS) {
		return false
	}
	return true
}

func transition(track []core.Fix, at time.Time) kinematic {
	if len(track) == 0 {
		return kinematic{}
	}
	preIndex := -1
	for i := range track {
		if track[i].EventTS.Before(at) || track[i].EventTS.Equal(at) {
			preIndex = i
		} else {
			break
		}
	}
	if preIndex < 0 {
		preIndex = 0
	}
	postIndex := preIndex + 1
	if postIndex >= len(track) {
		postIndex = preIndex
	}
	pre, post := track[preIndex], track[postIndex]
	out := kinematic{dtS: post.EventTS.Sub(pre.EventTS).Seconds()}
	if sog, ok := sogValue(pre); ok {
		out.preSOG = sog
	}
	if sog, ok := sogValue(post); ok {
		out.postSOG = sog
	}
	cogA, hasCogA := cogValue(pre)
	cogB, hasCogB := cogValue(post)
	if hasCogA && hasCogB {
		out.courseChange = core.Wrap180(cogB - cogA)
		headingA, hasHeadingA := headingValue(pre)
		headingB, hasHeadingB := headingValue(post)
		if hasHeadingA && hasHeadingB {
			// Sideslip is COG minus heading. A change in that angle can be the
			// only kinematic evidence when both speed and course stay steady.
			out.sideslipChange = core.Wrap180(
				core.Wrap180(cogB-headingB) - core.Wrap180(cogA-headingA))
		}
	}
	if out.dtS > 0 {
		out.decel = math.Abs(out.postSOG-out.preSOG) / (out.dtS / 60)
	}
	return out
}

type approachSegment struct {
	a, b core.Fix
}

type cpaSample struct {
	distanceM    float64
	at           time.Time
	interpolated bool
}

func closestApproach(a, b []core.Fix, maxGap time.Duration) cpaResult {
	best := cpaResult{distanceM: math.Inf(1)}
	if len(a) == 0 || len(b) == 0 {
		return best
	}
	// Only compare positions at a common time. A raw fix from one vessel and a
	// raw fix from the other taken minutes apart are not a closest approach.
	for i := 0; i+1 < len(a); i++ {
		if a[i+1].EventTS.Sub(a[i].EventTS) > maxGap {
			continue
		}
		for j := 0; j+1 < len(b); j++ {
			if b[j+1].EventTS.Sub(b[j].EventTS) > maxGap {
				continue
			}
			start := a[i].EventTS
			if b[j].EventTS.After(start) {
				start = b[j].EventTS
			}
			end := a[i+1].EventTS
			if b[j+1].EventTS.Before(end) {
				end = b[j+1].EventTS
			}
			if end.Before(start) {
				continue
			}
			steps := int(math.Ceil(end.Sub(start).Seconds()))
			if steps < 1 {
				steps = 1
			}
			for step := 0; step <= steps; step++ {
				at := start.Add(time.Duration(step) * time.Second)
				pa := interpolateFix(a[i], a[i+1], at)
				pb := interpolateFix(b[j], b[j+1], at)
				distanceM := core.DistanceM(pa.Lat, pa.Lon, pb.Lat, pb.Lon)
				if distanceM < best.distanceM {
					lat, lon := midpoint(pa, pb)
					best = cpaResult{
						distanceM: distanceM, at: at,
						interpolated: !at.Equal(a[i].EventTS) || !at.Equal(b[j].EventTS),
						closingKn:    closingSpeed(pa, pb), lat: lat, lon: lon,
						latA: pa.Lat, lonA: pa.Lon, latB: pb.Lat, lonB: pb.Lon,
					}
				}
			}
		}
	}
	return best
}

// interpolateFix carries SOG and COG with the projected position so the CPA
// evidence can describe the relative velocity at that same instant.
func interpolateFix(a, b core.Fix, at time.Time) core.Fix {
	out := interpolate(a, b, at)
	dt := b.EventTS.Sub(a.EventTS).Seconds()
	if dt <= 0 {
		out.SOG, out.COG = a.SOG, a.COG
		return out
	}
	fraction := clamp(at.Sub(a.EventTS).Seconds()/dt, 0, 1)
	if sog, ok := interpolateSOG(a, b, at); ok {
		out.SOG = core.Ptr(sog)
	}
	if cogA, okA := cogValue(a); okA {
		if cogB, okB := cogValue(b); okB {
			out.COG = core.Ptr(cogA + core.Wrap180(cogB-cogA)*fraction)
		}
	}
	return out
}

func interpolate(a, b core.Fix, at time.Time) core.Fix {
	dt := b.EventTS.Sub(a.EventTS).Seconds()
	if dt <= 0 {
		return a
	}
	fraction := clamp(at.Sub(a.EventTS).Seconds()/dt, 0, 1)
	return core.Fix{
		Lat: a.Lat + (b.Lat-a.Lat)*fraction,
		Lon: a.Lon + core.Wrap180(b.Lon-a.Lon)*fraction,
	}
}

// closingSpeed is the rate at which the range between the two projected
// positions is shrinking, projected onto the bearing between them. The old
// |SOG_a - SOG_b| shortcut was not a closing rate for crossing tracks.
func closingSpeed(a, b core.Fix) float64 {
	sogA, okA := sogValue(a)
	sogB, okB := sogValue(b)
	cogA, hasCogA := cogValue(a)
	cogB, hasCogB := cogValue(b)
	if !okA || !okB || !hasCogA || !hasCogB {
		return 0
	}
	bearing := core.BearingDeg(a.Lat, a.Lon, b.Lat, b.Lon) * math.Pi / 180
	ux, uy := math.Sin(bearing), math.Cos(bearing)
	rad := math.Pi / 180
	vAx, vAy := sogA*math.Sin(cogA*rad), sogA*math.Cos(cogA*rad)
	vBx, vBy := sogB*math.Sin(cogB*rad), sogB*math.Cos(cogB*rad)
	rangeRate := (vBx-vAx)*ux + (vBy-vAy)*uy
	return math.Max(0, -rangeRate)
}

func fixesBetween(tr []core.Fix, start, end time.Time) []core.Fix {
	out := []core.Fix{}
	for _, f := range tr {
		if !f.EventTS.Before(start) && !f.EventTS.After(end) {
			out = append(out, f)
		}
	}
	// Do not fall back to the whole track here. An empty window means there is
	// no evidence of a common-time encounter, however old the stored fixes are.
	return out
}

// staleTrack reports whether one vessel stopped reporting well before the
// other. A stale report is only acceptable as collision evidence when it is
// stationary: a moving ship that vanishes is not proof of contact.
func (d *SuspectedCollision) staleTrack(track, other []core.Fix) bool {
	if len(track) == 0 || len(other) == 0 {
		return false
	}
	last := track[len(track)-1]
	latest := last.EventTS
	for _, f := range other {
		if f.EventTS.After(latest) {
			latest = f.EventTS
		}
	}
	if latest.Sub(last.EventTS) <= d.cfg.StaleAfter {
		return false
	}
	sog, ok := sogValue(last)
	return !ok || sog >= d.cfg.StationarySOGKn
}

func fixesUpTo(tr []core.Fix, at time.Time) []core.Fix {
	out := []core.Fix{}
	for _, f := range tr {
		if f.EventTS.After(at) {
			break
		}
		out = append(out, f)
	}
	return out
}

// movingBefore reports whether a vessel was genuinely under way just before
// the CPA. A short median stops a single high-SOG report from qualifying a
// vessel that was otherwise anchored and swaying.
func movingBefore(tr []core.Fix, minKn float64) bool {
	if len(tr) == 0 {
		return false
	}
	window := tr
	if len(window) > 3 {
		window = window[len(window)-3:]
	}
	sog, ok := medianSOG(window)
	return ok && sog >= minKn
}

// stationaryByStatus mirrors the sideslip detector's guard: a majority of
// anchored, moored, or aground reports is a benign explanation for a slow close
// approach, even if the reported SOG briefly rises above the moving threshold.
func stationaryByStatus(tr []core.Fix) bool {
	reported, stationary := 0, 0
	for _, f := range tr {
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

func nearPort(port PortFunc, f core.Fix, radiusM float64) bool {
	if portAt(port, f) {
		return true
	}
	if port == nil {
		return false
	}
	for _, direction := range []float64{0, 90, 180, 270} {
		lat, lon := destination(f.Lat, f.Lon, direction, radiusM)
		if port(lat, lon, f.EventTS) {
			return true
		}
	}
	return false
}

// nearPortAt combines the injected port/anchorage mask with the offline
// harbour distance. The mask is authoritative where supplied; harbour points
// keep the production detector from treating a routine berth-side meeting as
// a collision.
func (d *SuspectedCollision) nearPortAt(f core.Fix, port PortFunc, harbour HarbourFunc) bool {
	return nearPort(port, f, d.cfg.PortDistanceM) ||
		(harbour != nil && harbour(f.Lat, f.Lon, f.EventTS) < d.cfg.PortDistanceM)
}

func pointList(tr []core.Fix) [][]any {
	out := [][]any{}
	for _, f := range tr {
		out = append(out, []any{f.EventTS.UTC().Format(time.RFC3339), round(f.Lat, 6), round(f.Lon, 6)})
	}
	return out
}

func mathMin(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}

func mathMax(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}
