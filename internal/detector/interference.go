package detector

import (
	"fmt"
	"math"
	"sort"
	"time"

	"ais-scope/internal/core"
)

// Interference: once per transit (plan step 6, findings B1, B2, B3, B6 in
// docs/plans/detect-rule-tuning.md).
//
// GNSS spoofing and jamming make a vessel's reported position jump, often
// to a shared "sink" far inland, and back, many times in one passage. The
// teleport rule saw each jump as a new event, and the spoofed positions and
// SOG fed every other detector. Interference is a stateful, causal tracker
// that sees every fix once, in time order, before the other detectors:
//
//   - Each vessel keeps its last plausible fix. A jump from it (the teleport
//     rule: ≥ 1 km at ≥ 200 kn) opens an interference episode and the jump's
//     far end is marked spoofed. While the episode is open a fix is
//     plausible only if the vessel could have reached it from its last
//     plausible fix at 1.5 × its speed there (at most 40 kn) + 5 kn, and it
//     is not inside a known zone or far inland. Every other fix is spoofed.
//   - Spoofed fixes are excluded from the gap, speed, anchor-drop, sideslip,
//     motion, land, collision and encounter rules, and so is their SOG; a gap
//     filled by spoofed reports is not a gap (Set.Interference,
//     Batch.Interference).
//   - The episode closes once the vessel has reported plausible positions
//     for ≥ 1 h since its last spoofed fix and is ≥ 20 km from every place
//     it was interfered with (it left the area), after 6 h without fixes, or
//     after 24 h. A vessel moored or anchored inside the area stays in one
//     episode.
//   - One finding per episode, decided 1 h after it opened (or when it
//     closes, if sooner), on the vessel's fix at that time. It carries the
//     jump count, the spoofed-fix count, the duration so far and the zone.
//     Later jumps of the same episode add nothing.
//   - Zones: the far ends of jumps are kept for 24 h. Ends of ≥ 3 distinct
//     MMSIs within 2 km make a zone, as do ends of ≥ 2 MMSIs ≥ 20 km inland
//     on the coarse land mask. A zone is reported once (INTERFERENCE_ZONE,
//     MMSI 0, a regional finding) and lives while ends keep arriving.
//
// Live (traffic.Buffer) and reevaluate (replay) feed the same tracker in
// the same order, so they agree.
const (
	InterferenceDetector = "interference"
	InterferenceVersion  = "interference-v0.2"
)

type InterferenceConfig struct {
	// The jump that opens an episode: the teleport rule.
	JumpMinM   float64
	JumpMinKn  float64
	JumpMaxGap time.Duration
	// Plausibility inside an episode: SlackM + (SpeedFactor × min(SOG,
	// MaxSOGKn) + MarginKn) × dt from the last plausible fix; NoSOGKn when
	// that fix has no SOG.
	SpeedFactor float64
	MaxSOGKn    float64
	MarginKn    float64
	NoSOGKn     float64
	SlackM      float64
	// Episode life.
	DecideAfter  time.Duration
	QuietClose   time.Duration
	LeaveM       float64
	SilenceClose time.Duration
	MaxEpisode   time.Duration
	// Adoption: this many mutually plausible spoofed fixes spanning AdoptSpan,
	// outside any zone and not far inland, become the plausible track. It
	// keeps a vessel first seen while spoofed from being locked out forever.
	AdoptFixes int
	AdoptSpan  time.Duration
	// Zones.
	ZoneWindow        time.Duration
	ZoneRadiusM       float64
	ZoneMinVessels    int
	ZoneInlandVessels int
	InlandM           float64
	// Retention bounds the per-vessel spoofed marks live.
	Retention time.Duration
}

func DefaultInterferenceConfig() InterferenceConfig {
	return InterferenceConfig{
		JumpMinM:          1000,
		JumpMinKn:         200,
		JumpMaxGap:        12 * time.Hour,
		SpeedFactor:       1.5,
		MaxSOGKn:          40,
		MarginKn:          5,
		NoSOGKn:           30,
		SlackM:            500,
		DecideAfter:       time.Hour,
		QuietClose:        time.Hour,
		LeaveM:            20000,
		SilenceClose:      6 * time.Hour,
		MaxEpisode:        24 * time.Hour,
		AdoptFixes:        5,
		AdoptSpan:         30 * time.Minute,
		ZoneWindow:        24 * time.Hour,
		ZoneRadiusM:       2000,
		ZoneMinVessels:    3,
		ZoneInlandVessels: 2,
		InlandM:           CoarseLandConfig().MinInlandFixM,
		Retention:         24 * time.Hour,
	}
}

// Interference is not safe for concurrent use; the owner serialises Observe
// with the detectors that read it.
type Interference struct {
	cfg     InterferenceConfig
	mask    LandMask
	keepAll bool

	vessels map[int64]*ifVessel
	ends    []zoneEnd
	zones   []*ifZone
	zoneSeq int
	// newZones holds zone findings not yet returned by Observe.
	newZones []core.Anomaly
	clock    time.Time
	pruned   time.Time
}

type ifPoint struct {
	lat, lon float64
	ts       time.Time
	sog      float64
	hasSOG   bool
}

type ifVessel struct {
	last      time.Time
	plausible ifPoint
	has       bool
	ep        *ifEpisode
	chain     []ifPoint
	prevSpoof bool
	// spoofed holds the EventTS (Unix ms) of every spoofed fix, ascending;
	// sunk the subset inside a zone or far inland.
	spoofed []int64
	sunk    []int64
}

type ifEpisode struct {
	start, opened, lastSpoofed time.Time
	from, to                   ifPoint
	firstJumpM, maxKn          float64
	origins                    [][2]float64
	jumps, spoofedFixes        int
	singleReturn, returned     bool
	inlandM                    float64
	maxReportedSOG             float64
	zone                       *ifZone
	quietSince                 time.Time
	decided                    bool
}

type zoneEnd struct {
	mmsi     int64
	lat, lon float64
	ts       time.Time
	inland   bool
}

type ifZone struct {
	id                int
	lat, lon, radiusM float64
	first, lastSeen   time.Time
	mmsis             map[int64]bool
	inland            bool
}

const maxEpisodeOrigins = 32

// NewInterference returns a tracker. mask may be nil (no inland rule).
func NewInterference(cfg InterferenceConfig, mask LandMask) *Interference {
	if cfg.JumpMinKn <= 0 {
		cfg = DefaultInterferenceConfig()
	}
	return &Interference{cfg: cfg, mask: mask, vessels: map[int64]*ifVessel{}}
}

// KeepAll disables pruning of the spoofed marks, for reevaluate, which
// evaluates every track's whole history after one Scan.
func (t *Interference) KeepAll() *Interference { t.keepAll = true; return t }

// WithLandMask sets the mask used for the inland rule.
func (t *Interference) WithLandMask(mask LandMask) *Interference { t.mask = mask; return t }

// Scan observes every fix of every track in time order (ties by MMSI), the
// order the live buffer sees them, and returns the findings. Tracks must be
// sorted by EventTS.
func (t *Interference) Scan(tracks map[int64][]core.Fix) []core.Anomaly {
	type ref struct {
		ts   int64
		mmsi int64
		i    int
	}
	refs := []ref{}
	for mmsi, fixes := range tracks {
		for i, f := range fixes {
			refs = append(refs, ref{f.EventTS.UnixNano(), mmsi, i})
		}
	}
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].ts != refs[j].ts {
			return refs[i].ts < refs[j].ts
		}
		if refs[i].mmsi != refs[j].mmsi {
			return refs[i].mmsi < refs[j].mmsi
		}
		return refs[i].i < refs[j].i
	})
	out := []core.Anomaly{}
	for _, r := range refs {
		f := tracks[r.mmsi][r.i]
		f.MMSI = r.mmsi
		_, found := t.Observe(f)
		out = append(out, found...)
	}
	// End of history: decide every still-undecided episode on the vessel's
	// last fix, as live would on its next one.
	mmsis := make([]int64, 0, len(t.vessels))
	for mmsi := range t.vessels {
		mmsis = append(mmsis, mmsi)
	}
	sort.Slice(mmsis, func(i, j int) bool { return mmsis[i] < mmsis[j] })
	for _, mmsi := range mmsis {
		v := t.vessels[mmsi]
		fixes := tracks[mmsi]
		if v.ep == nil || v.ep.decided || v.ep.spoofedFixes == 0 || len(fixes) == 0 {
			continue
		}
		last := fixes[len(fixes)-1]
		last.MMSI = mmsi
		out = append(out, t.decide(v, v.ep, last))
	}
	return out
}

// Observe classifies one fix and returns the findings it decides: a vessel's
// episode finding (carried by this fix) and any zone finding (MMSI 0). A fix
// not newer than the vessel's previous one changes nothing.
func (t *Interference) Observe(f core.Fix) (spoofed bool, out []core.Anomaly) {
	if f.MMSI == 0 {
		return false, nil
	}
	v := t.vessels[f.MMSI]
	if v == nil {
		v = &ifVessel{}
		t.vessels[f.MMSI] = v
	}
	if !v.last.IsZero() && !f.EventTS.After(v.last) {
		return t.Spoofed(f.MMSI, f.EventTS), nil
	}
	if f.EventTS.After(t.clock) {
		t.clock = f.EventTS
	}
	silent := !v.last.IsZero() && f.EventTS.Sub(v.last) >= t.cfg.SilenceClose
	v.last = f.EventTS
	t.prune()

	if ep := v.ep; ep != nil && (silent || f.EventTS.Sub(ep.start) >= t.cfg.MaxEpisode) {
		out = append(out, t.close(v, f)...)
	}

	p := ifPoint{lat: f.Lat, lon: f.Lon, ts: f.EventTS}
	if sog, ok := sogValue(f); ok {
		p.sog, p.hasSOG = sog, true
	}
	inland := t.inlandM(f.Lat, f.Lon)
	zone := t.zoneAt(f.Lat, f.Lon)
	far := inland >= t.cfg.InlandM

	switch {
	case !v.has:
		// No plausible reference yet: only a known zone says spoofed.
		spoofed = zone != nil
		if spoofed && v.ep == nil {
			v.ep = &ifEpisode{start: f.EventTS, opened: f.EventTS, from: p, to: p}
		}
	case v.ep == nil:
		d := core.DistanceM(v.plausible.lat, v.plausible.lon, f.Lat, f.Lon)
		dt := f.EventTS.Sub(v.plausible.ts)
		jump := dt <= t.cfg.JumpMaxGap && d >= t.cfg.JumpMinM &&
			(dt <= 0 || core.Knots(d/dt.Seconds()) >= t.cfg.JumpMinKn)
		if jump || (zone != nil && d >= t.cfg.JumpMinM) {
			spoofed = true
			kn := 0.0
			if dt > 0 {
				kn = core.Knots(d / dt.Seconds())
			}
			// A reference older than the jump gap (a zone fix long after
			// the vessel's last plausible one, e.g. after a 24 h episode
			// ended in the zone) does not date the episode: starting it
			// there would end it on its next fix, once per fix.
			start := v.plausible.ts
			if dt > t.cfg.JumpMaxGap {
				start = f.EventTS
			}
			v.ep = &ifEpisode{
				start: start, opened: f.EventTS, from: v.plausible, to: p,
				firstJumpM: d, maxKn: kn,
			}
		}
	default:
		spoofed = !t.reachable(v.plausible, p) || zone != nil || far
	}

	adopted := false
	if spoofed && v.has && !far && zone == nil && t.adopt(v, p) {
		spoofed, adopted = false, true
	}
	if spoofed {
		t.markSpoofed(v, f, p, inland, zone)
	} else {
		v.plausible, v.has = p, true
		v.chain = v.chain[:0]
		if ep := v.ep; ep != nil {
			if ep.quietSince.IsZero() {
				ep.quietSince = f.EventTS
				if !adopted {
					ep.returned = true
					ep.singleReturn = ep.spoofedFixes == 1 && ep.jumps == 1
				}
			}
			if f.EventTS.Sub(ep.lastSpoofed) >= t.cfg.QuietClose && t.leftArea(ep, p) {
				out = append(out, t.close(v, f)...)
			}
		}
	}
	v.prevSpoof = spoofed
	if ep := v.ep; ep != nil && !ep.decided && f.EventTS.Sub(ep.opened) >= t.cfg.DecideAfter {
		out = append(out, t.decide(v, ep, f))
	}
	out = append(out, t.newZones...)
	t.newZones = nil
	return spoofed, out
}

// reachable reports whether a vessel at from could plausibly be at to.
func (t *Interference) reachable(from, to ifPoint) bool {
	kn := t.cfg.NoSOGKn
	if from.hasSOG {
		kn = t.cfg.SpeedFactor*math.Min(from.sog, t.cfg.MaxSOGKn) + t.cfg.MarginKn
	}
	dt := to.ts.Sub(from.ts).Seconds()
	if dt < 0 {
		dt = 0
	}
	return core.DistanceM(from.lat, from.lon, to.lat, to.lon) <= t.cfg.SlackM+core.MetresPerSec(kn)*dt
}

// adopt extends the chain of mutually plausible spoofed fixes and reports
// whether it is long enough to become the vessel's plausible track.
func (t *Interference) adopt(v *ifVessel, p ifPoint) bool {
	if n := len(v.chain); n > 0 && !t.reachable(v.chain[n-1], p) {
		v.chain = v.chain[:0]
	}
	v.chain = append(v.chain, p)
	if len(v.chain) >= t.cfg.AdoptFixes && p.ts.Sub(v.chain[0].ts) >= t.cfg.AdoptSpan {
		v.chain = v.chain[:0]
		return true
	}
	if len(v.chain) > t.cfg.AdoptFixes*4 {
		v.chain = append(v.chain[:0], v.chain[len(v.chain)-t.cfg.AdoptFixes:]...)
	}
	return false
}

func (t *Interference) markSpoofed(v *ifVessel, f core.Fix, p ifPoint, inlandM float64, zone *ifZone) {
	ep := v.ep
	if ep == nil { // spoofed by zone with no plausible reference
		ep = &ifEpisode{start: f.EventTS, opened: f.EventTS, from: p, to: p}
		v.ep = ep
	}
	if !v.prevSpoof || ep.spoofedFixes == 0 {
		// The far end of a jump: an excursion starts here.
		ep.jumps++
		if v.has && len(ep.origins) < maxEpisodeOrigins {
			ep.origins = append(ep.origins, [2]float64{v.plausible.lat, v.plausible.lon})
		}
		if v.has {
			d := core.DistanceM(v.plausible.lat, v.plausible.lon, f.Lat, f.Lon)
			if dt := f.EventTS.Sub(v.plausible.ts).Seconds(); dt > 0 {
				ep.maxKn = math.Max(ep.maxKn, core.Knots(d/dt))
			}
		}
		if z := t.addEnd(f, inlandM >= t.cfg.InlandM); z != nil && zone == nil {
			zone = z
		}
		ep.singleReturn = false
	}
	ep.spoofedFixes++
	ep.lastSpoofed = f.EventTS
	ep.quietSince = time.Time{}
	ep.inlandM = math.Max(ep.inlandM, inlandM)
	if p.hasSOG {
		ep.maxReportedSOG = math.Max(ep.maxReportedSOG, p.sog)
	}
	if zone != nil && ep.zone == nil {
		ep.zone = zone
	}
	v.spoofed = append(v.spoofed, f.EventTS.UnixMilli())
	if zone != nil || inlandM >= t.cfg.InlandM {
		v.sunk = append(v.sunk, f.EventTS.UnixMilli())
	}
}

func (t *Interference) leftArea(ep *ifEpisode, p ifPoint) bool {
	for _, o := range ep.origins {
		if core.DistanceM(o[0], o[1], p.lat, p.lon) < t.cfg.LeaveM {
			return false
		}
	}
	return true
}

// close ends the vessel's episode, deciding it on f if it was not yet.
func (t *Interference) close(v *ifVessel, f core.Fix) []core.Anomaly {
	ep := v.ep
	v.ep = nil
	v.chain = v.chain[:0]
	if ep == nil || ep.decided || ep.spoofedFixes == 0 {
		return nil
	}
	return []core.Anomaly{t.decide(v, ep, f)}
}

// decide builds the episode's single finding, carried by f.
func (t *Interference) decide(v *ifVessel, ep *ifEpisode, f core.Fix) core.Anomaly {
	ep.decided = true
	if ep.zone == nil {
		ep.zone = t.zoneAt(ep.to.lat, ep.to.lon)
	}
	inland := ep.inlandM >= t.cfg.InlandM
	code := "TELEPORT"
	severity := clamp(0.5+(ep.maxKn-t.cfg.JumpMinKn)/2000, 0.5, 0.95)
	confidence := 0.8
	switch {
	case ep.zone != nil || inland || ep.jumps >= 2 || (ep.returned && ep.spoofedFixes >= 2):
		// Spoofed and back: interference. A single bad fix is an outlier;
		// a jump to a new track the vessel keeps (adopted) is a teleport.
		code = "INTERFERENCE_EPISODE"
		severity, confidence = 0.4, 0.85
	case ep.singleReturn:
		code = "POSITION_OUTLIER"
		severity, confidence = 0.3, 0.6
	}
	ongoing := v.ep == ep && v.prevSpoof
	evidence := map[string]any{
		"detector":         InterferenceDetector,
		"from_lat":         ep.from.lat,
		"from_lon":         ep.from.lon,
		"to_lat":           ep.to.lat,
		"to_lon":           ep.to.lon,
		"distance_m":       round(ep.firstJumpM, 1),
		"implied_speed_kn": round(ep.maxKn, 1),
		"jumps":            ep.jumps,
		"spoofed_fixes":    ep.spoofedFixes,
		"episode_start":    ep.start,
		"last_spoofed_at":  ep.lastSpoofed,
		"duration_s":       round(ep.lastSpoofed.Sub(ep.start).Seconds(), 0),
		"ongoing":          ongoing,
		"inland_km":        round(ep.inlandM/1000, 1),
		"zone":             nil,
		"caveat":           "possible GNSS interference or spoofing; later jumps in the same area are not reported again",
	}
	if ep.maxReportedSOG > 0 {
		evidence["max_reported_sog_kn"] = round(ep.maxReportedSOG, 1)
	}
	if z := ep.zone; z != nil {
		evidence["zone"] = map[string]any{
			"id": z.id, "lat": round(z.lat, 5), "lon": round(z.lon, 5),
			"radius_m": round(z.radiusM, 0), "vessels": len(z.mmsis), "inland": z.inland,
		}
	}
	anchorEvidence(evidence, ep.from.lat, ep.from.lon, ep.to.lat, ep.to.lon)
	where := "no known zone"
	if ep.zone != nil {
		where = fmt.Sprintf("zone %.2f N %.2f E", ep.zone.lat, ep.zone.lon)
	} else if inland {
		where = fmt.Sprintf("%.0f km inland", ep.inlandM/1000)
	}
	summary := fmt.Sprintf("Position interference: %d jump(s), %d spoofed fix(es) over %s (%s); reported once per transit",
		ep.jumps, ep.spoofedFixes, formatDuration(ep.lastSpoofed.Sub(ep.start).Seconds()), where)
	return makeAnomaly(f.MMSI, code, InterferenceVersion, ep.start, f.EventTS,
		severity, confidence, summary, evidence)
}

func (t *Interference) inlandM(lat, lon float64) float64 {
	if t.mask == nil || !t.mask.Contains(lat, lon) {
		return 0
	}
	return inlandDepthM(t.mask, lat, lon, t.cfg.InlandM)
}

// zoneAt returns the active zone containing a point.
func (t *Interference) zoneAt(lat, lon float64) *ifZone {
	for _, z := range t.zones {
		if core.DistanceM(z.lat, z.lon, lat, lon) <= t.cfg.ZoneRadiusM+z.radiusM {
			return z
		}
	}
	return nil
}

// addEnd records a jump's far end and returns the zone it belongs to, if
// any; a zone that qualifies for the first time is queued for reporting.
func (t *Interference) addEnd(f core.Fix, inland bool) *ifZone {
	e := zoneEnd{mmsi: f.MMSI, lat: f.Lat, lon: f.Lon, ts: f.EventTS, inland: inland}
	t.ends = append(t.ends, e)
	if z := t.zoneAt(e.lat, e.lon); z != nil {
		z.lastSeen = e.ts
		z.mmsis[e.mmsi] = true
		return z
	}
	near := []zoneEnd{}
	mmsis := map[int64]bool{}
	inlandMMSIs := map[int64]bool{}
	for _, o := range t.ends {
		if core.DistanceM(o.lat, o.lon, e.lat, e.lon) <= t.cfg.ZoneRadiusM {
			near = append(near, o)
			mmsis[o.mmsi] = true
			if o.inland {
				inlandMMSIs[o.mmsi] = true
			}
		}
	}
	if len(mmsis) < t.cfg.ZoneMinVessels && len(inlandMMSIs) < t.cfg.ZoneInlandVessels {
		return nil
	}
	t.zoneSeq++
	z := &ifZone{id: t.zoneSeq, first: e.ts, lastSeen: e.ts, mmsis: mmsis, inland: len(inlandMMSIs) > 0}
	for _, o := range near {
		z.lat += o.lat / float64(len(near))
		z.lon += o.lon / float64(len(near))
		if o.ts.Before(z.first) {
			z.first = o.ts
		}
	}
	for _, o := range near {
		z.radiusM = math.Max(z.radiusM, core.DistanceM(z.lat, z.lon, o.lat, o.lon))
	}
	z.radiusM = math.Min(z.radiusM, t.cfg.ZoneRadiusM)
	t.zones = append(t.zones, z)
	t.newZones = append(t.newZones, t.zoneFinding(z, near))
	return z
}

func (t *Interference) zoneFinding(z *ifZone, near []zoneEnd) core.Anomaly {
	mmsis := make([]int64, 0, len(z.mmsis))
	for m := range z.mmsis {
		mmsis = append(mmsis, m)
	}
	sort.Slice(mmsis, func(i, j int) bool { return mmsis[i] < mmsis[j] })
	evidence := map[string]any{
		"detector":     InterferenceDetector,
		"zone_id":      z.id,
		"lat":          round(z.lat, 5),
		"lon":          round(z.lon, 5),
		"radius_m":     round(z.radiusM, 0),
		"vessel_count": len(mmsis),
		"sample_mmsis": mmsis,
		"jump_ends":    len(near),
		"inland":       z.inland,
		"window_s":     t.cfg.ZoneWindow.Seconds(),
		"regional":     true,
		"caveat":       "possible GNSS interference or spoofing target; not a determination about any individual ship",
	}
	anchorEvidence(evidence, z.lat, z.lon, z.lat, z.lon)
	summary := fmt.Sprintf("Interference zone: %d vessels jumped to within %.1f km of %.2f N %.2f E in 24 h",
		len(mmsis), t.cfg.ZoneRadiusM/1000, z.lat, z.lon)
	return makeAnomaly(0, "INTERFERENCE_ZONE", InterferenceVersion, z.first, z.lastSeen,
		0.6, 0.85, summary, evidence)
}

func (t *Interference) prune() {
	if t.clock.Sub(t.pruned) < 10*time.Minute {
		return
	}
	t.pruned = t.clock
	cut := t.clock.Add(-t.cfg.ZoneWindow)
	k := 0
	for _, e := range t.ends {
		if !e.ts.Before(cut) {
			t.ends[k] = e
			k++
		}
	}
	t.ends = t.ends[:k]
	zones := t.zones[:0]
	for _, z := range t.zones {
		if !z.lastSeen.Before(cut) {
			zones = append(zones, z)
		}
	}
	t.zones = zones
	if t.keepAll {
		return
	}
	marks := t.clock.Add(-t.cfg.Retention).UnixMilli()
	for mmsi, v := range t.vessels {
		i := sort.Search(len(v.spoofed), func(i int) bool { return v.spoofed[i] >= marks })
		if i > 0 {
			v.spoofed = append(v.spoofed[:0], v.spoofed[i:]...)
		}
		if i := sort.Search(len(v.sunk), func(i int) bool { return v.sunk[i] >= marks }); i > 0 {
			v.sunk = append(v.sunk[:0], v.sunk[i:]...)
		}
		// Live memory is bounded by time: a vessel silent for the whole
		// window is forgotten, even with an episode still open. Only an
		// episode under DecideAfter old when the vessel fell silent is still
		// undecided then; reevaluate (KeepAll) would decide it on the
		// vessel's next fix a day later, live drops it.
		if v.last.Before(cut) {
			delete(t.vessels, mmsi)
		}
	}
}

// Approximate sizes for Bytes.
const (
	ifVesselBytes  = 280 // ifVessel, its map entry and pointer
	ifEpisodeBytes = 240
	ifPointBytes   = 48
	zoneEndBytes   = 48
	ifZoneBytes    = 160
)

// Bytes approximates the tracker's memory, for the live RAM budget. It
// walks every vessel, so callers should cache it per snapshot.
func (t *Interference) Bytes() int64 {
	if t == nil {
		return 0
	}
	n := int64(len(t.ends))*zoneEndBytes + int64(cap(t.ends)-len(t.ends))*zoneEndBytes/2
	for _, z := range t.zones {
		n += ifZoneBytes + int64(len(z.mmsis))*16
	}
	for _, v := range t.vessels {
		n += ifVesselBytes + int64(cap(v.chain))*ifPointBytes + int64(cap(v.spoofed)+cap(v.sunk))*8
		if v.ep != nil {
			n += ifEpisodeBytes + int64(cap(v.ep.origins))*16
		}
	}
	return n
}

// Spoofed reports whether the vessel's fix at ts was marked spoofed.
func (t *Interference) Spoofed(mmsi int64, ts time.Time) bool {
	if t == nil {
		return false
	}
	if v := t.vessels[mmsi]; v != nil {
		return hasMark(v.spoofed, ts)
	}
	return false
}

func hasMark(marks []int64, ts time.Time) bool {
	if len(marks) == 0 {
		return false
	}
	ms := ts.UnixMilli()
	i := sort.Search(len(marks), func(i int) bool { return marks[i] >= ms })
	return i < len(marks) && marks[i] == ms
}

// SpoofedBetween reports whether the vessel reported a spoofed fix strictly
// between two times: it was transmitting, so the interval is no blackout.
func (t *Interference) SpoofedBetween(mmsi int64, from, to time.Time) bool {
	if t == nil {
		return false
	}
	v := t.vessels[mmsi]
	if v == nil || len(v.spoofed) == 0 {
		return false
	}
	a, b := from.UnixMilli(), to.UnixMilli()
	i := sort.Search(len(v.spoofed), func(i int) bool { return v.spoofed[i] > a })
	return i < len(v.spoofed) && v.spoofed[i] < b
}

// Filter returns fixes without the spoofed ones. It returns fixes itself
// when none is spoofed.
func (t *Interference) Filter(fixes []core.Fix) []core.Fix {
	return t.filter(fixes, false)
}

// FilterSunk removes only the spoofed fixes inside a zone or far inland.
// The identity rule uses it: a vessel jumping between its track and a sink
// is not two transmitters, but a second ship sharing the MMSI elsewhere at
// sea still is.
func (t *Interference) FilterSunk(fixes []core.Fix) []core.Fix {
	return t.filter(fixes, true)
}

func (t *Interference) filter(fixes []core.Fix, sunk bool) []core.Fix {
	if t == nil || len(fixes) == 0 {
		return fixes
	}
	var out []core.Fix
	var v *ifVessel
	var mmsi int64 = -1
	for i, f := range fixes {
		if f.MMSI != mmsi {
			mmsi, v = f.MMSI, t.vessels[f.MMSI]
		}
		marks := []int64(nil)
		if v != nil {
			marks = v.spoofed
			if sunk {
				marks = v.sunk
			}
		}
		if hasMark(marks, f.EventTS) {
			if out == nil {
				out = append(make([]core.Fix, 0, len(fixes)), fixes[:i]...)
			}
			continue
		}
		if out != nil {
			out = append(out, f)
		}
	}
	if out == nil {
		return fixes
	}
	return out
}

// FilterTracks applies Filter (or FilterSunk) to every track.
func (t *Interference) FilterTracks(tracks map[int64][]core.Fix, sunk bool) map[int64][]core.Fix {
	if t == nil {
		return tracks
	}
	out := make(map[int64][]core.Fix, len(tracks))
	for mmsi, fixes := range tracks {
		out[mmsi] = t.filter(fixes, sunk)
	}
	return out
}
