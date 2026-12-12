package traffic

// High-resolution live window (plan step 2 in docs/plans/detect-rule-tuning.md).
//
// The 10-minute history is too sparse for the priority detectors, and the
// old 32-fix raw window covered only ~30 min. hiresStore keeps every raw fix
// of the last detector.LiveWindowFixes per vessel (~3 h at one fix a minute)
// in compact form (Series from compact.go plus a few bytes of extra fields)
// and a long, downsampled heading-offset statistic. It feeds:
//
//   - the per-vessel detectors (Set.EvaluateLive: speed change and sideslip
//     over the whole ring, the others over its newest LiveShortFixes);
//   - the batch stage: every vessel's short tail, and the last
//     detector.LivePairSpan for vessels that came within ~1 km of another;
//   - the evidence windows persisted around priority findings (evidence.go).
//
// It is guarded by Buffer.mu. Its memory counts towards Config.MaxRAMBytes.

import (
	"math"
	"time"

	"ais-scope/internal/core"
	"ais-scope/internal/detector"
)

const (
	// hiresSlack lets a ring grow this far past LiveWindowFixes before it is
	// copied back into right-sized arrays, so trimming costs one copy per
	// hiresSlack fixes and the capacity stays fixed at
	// LiveWindowFixes+hiresSlack.
	hiresSlack = 20
	// hiresExtraBytes is the size of one hiresExtra.
	hiresExtraBytes = 6
	// hiresTrackOverhead approximates the per-vessel bookkeeping: the track
	// struct, the Series header and the map entry.
	hiresTrackOverhead = 320
	// hiresLateKeyBytes approximates one remembered late finding.
	hiresLateKeyBytes = 48
)

// hiresExtra holds the fix fields CompactFix does not, which the detectors
// (ROT, nav status) and the evidence writer (message type, RAIM) need.
type hiresExtra struct {
	rot  int16 // tenths of a degree/min, or CompactUnknown
	nav  int8  // AIS navigational status, or -1
	msg  uint8 // AIS message type
	bits uint8 // hiresRAIM, hiresPersisted
}

const (
	hiresRAIM uint8 = 1 << iota
	// hiresPersisted marks a fix already written to the store, so an
	// evidence window never overwrites it (and its flag code) with the
	// lossy ring copy.
	hiresPersisted
)

type lateKey struct {
	code       string
	start, end int64
}

// stopKey is the store key of an emitted SPEED_DROP, less its MMSI and code.
type stopKey struct {
	version    string
	start, end int64
}

type hiresTrack struct {
	fixes   *Series
	extra   []hiresExtra
	heading *detector.HeadingStats
	// late remembers findings decided after the fix they end on (A6), so
	// each is emitted once.
	late []lateKey
	// stops remembers the SPEED_DROPs emitted from this ring, which a later
	// ANCHOR_DROP for the same stop supersedes (detector.Supersedes).
	stops []stopKey
	// evidenceUntil is the Unix-ms end of the evidence window this vessel
	// is in: raw fixes up to it are written to the store as they arrive.
	evidenceUntil int64
	bytes         int64
}

type hiresStore struct {
	tracks map[int64]*hiresTrack
	// classes is each tracked vessel's type and length from the metadata
	// polls, which speed change and anchor drop scale their limits with.
	classes map[int64]detector.VesselClass
	bytes   int64
	fixes   int
}

// hiresClassBytes approximates one classes entry (map slot, key, value and
// the ship type it points to).
const hiresClassBytes = 64

func newHires() *hiresStore {
	return &hiresStore{tracks: map[int64]*hiresTrack{}, classes: map[int64]detector.VesselClass{}}
}

// setClass records a vessel's class from its metadata.
func (h *hiresStore) setClass(v core.Vessel) {
	if _, ok := h.classes[v.MMSI]; !ok {
		h.bytes += hiresClassBytes
	}
	h.classes[v.MMSI] = detector.ClassOf(v)
}

// class returns a vessel's class, or the zero (unknown) class.
func (h *hiresStore) class(mmsi int64) detector.VesselClass { return h.classes[mmsi] }

func (t *hiresTrack) footprint() int64 {
	n := int64(hiresTrackOverhead) + t.fixes.Bytes() + int64(cap(t.extra))*hiresExtraBytes +
		int64(cap(t.late)+cap(t.stops))*hiresLateKeyBytes
	if t.heading != nil {
		n += detector.HeadingStatsBytes
	}
	return n
}

// update re-measures one track after a change.
func (h *hiresStore) update(t *hiresTrack, fixesBefore int) {
	b := t.footprint()
	h.bytes += b - t.bytes
	t.bytes = b
	h.fixes += t.fixes.Len() - fixesBefore
}

func (h *hiresStore) track(mmsi int64) *hiresTrack {
	t := h.tracks[mmsi]
	if t == nil {
		t = &hiresTrack{fixes: NewSeries(8), extra: make([]hiresExtra, 0, 8)}
		h.tracks[mmsi] = t
		h.update(t, 0)
	}
	return t
}

// add records one raw fix in time order. A fix with the timestamp of one
// already in the ring replaces it. A fix the interference tracker marked
// spoofed (heading false) stays out of the heading statistic, as its SOG and
// COG do from the other rules.
func (h *hiresStore) add(f core.Fix, heading bool) {
	t := h.track(f.MMSI)
	before := t.fixes.Len()
	if before == seriesCap(t.fixes) {
		// Grow or trim by hand so the capacity never passes
		// LiveWindowFixes+hiresSlack; Series would double it.
		if maxCap := detector.LiveWindowFixes + hiresSlack; before >= maxCap {
			t.resize(detector.LiveWindowFixes, maxCap)
		} else {
			t.resize(before, min(2*before, maxCap))
		}
	}
	c := CompactFromFix(f)
	x := extraFromFix(f)
	i := t.fixes.Search(c.TS)
	switch {
	case i > 0 && t.fixes.At(i-1).TS == c.TS:
		t.extra[i-1] = x
	case i == len(t.extra):
		t.extra = append(t.extra, x)
	default:
		t.extra = append(t.extra, hiresExtra{})
		copy(t.extra[i+1:], t.extra[i:])
		t.extra[i] = x
	}
	t.fixes.Append(c)
	if t.heading == nil {
		t.heading = &detector.HeadingStats{}
	}
	if heading {
		t.heading.Add(f)
	}
	h.update(t, before)
}

// seriesCap is the number of fixes s can hold without reallocating.
func seriesCap(s *Series) int { return int(s.Bytes() / CompactFixBytes) }

// resize copies the newest keep fixes into arrays with room for capacity.
func (t *hiresTrack) resize(keep, capacity int) {
	n := t.fixes.Len()
	from := n - keep
	s := NewSeries(capacity)
	for i := from; i < n; i++ {
		s.Append(t.fixes.At(i))
	}
	extra := make([]hiresExtra, keep, capacity)
	copy(extra, t.extra[from:])
	t.fixes, t.extra = s, extra
}

// seed fills a vessel's ring from stored history after a restart. It leaves
// the heading-offset statistic empty: which fixes were spoofed is only known
// once the interference tracker has replayed every ring, so
// Buffer.seedLocked fills it afterwards.
func (h *hiresStore) seed(mmsi int64, fixes []core.Fix) {
	start := len(fixes) - detector.LiveWindowFixes
	if start < 0 {
		start = 0
	}
	for _, f := range fixes[start:] {
		h.add(f, false)
	}
	if t := h.tracks[mmsi]; t != nil {
		// Everything seeded came from the store.
		for i := range t.extra {
			t.extra[i].bits |= hiresPersisted
		}
	}
}

func (h *hiresStore) drop(mmsi int64) {
	t := h.tracks[mmsi]
	if t == nil {
		return
	}
	h.bytes -= t.bytes
	h.fixes -= t.fixes.Len()
	delete(h.tracks, mmsi)
	if _, ok := h.classes[mmsi]; ok {
		h.bytes -= hiresClassBytes
		delete(h.classes, mmsi)
	}
}

// window returns the vessel's ring decoded, oldest first, followed by f. f
// itself is not decoded, so the newest fix keeps every field.
func (h *hiresStore) window(f core.Fix, source string) []core.Fix {
	t := h.tracks[f.MMSI]
	if t == nil {
		return []core.Fix{f}
	}
	n := t.fixes.Len()
	from := n - detector.LiveWindowFixes
	if from < 0 {
		from = 0
	}
	out := t.decode(f.MMSI, from, n, source, 1)
	return append(out, f)
}

// baseline returns the vessel's heading-offset statistic at a time.
func (h *hiresStore) baseline(mmsi int64, at time.Time) detector.HeadingBaseline {
	if t := h.tracks[mmsi]; t != nil {
		return t.heading.Baseline(at)
	}
	return detector.HeadingBaseline{}
}

// markPersisted flags the ring copies of fixes just written to the store.
func (h *hiresStore) markPersisted(fixes []core.Fix) {
	for _, f := range fixes {
		t := h.tracks[f.MMSI]
		if t == nil {
			continue
		}
		ts := f.EventTS.UnixMilli()
		if i := t.fixes.Search(ts); i > 0 && t.fixes.At(i-1).TS == ts {
			t.extra[i-1].bits |= hiresPersisted
		}
	}
}

// rememberStop records an emitted SPEED_DROP and forgets the ones ending
// before oldest: an ANCHOR_DROP starts inside the window, so it can no longer
// overlap them.
func (h *hiresStore) rememberStop(a core.Anomaly, oldest time.Time) {
	t := h.track(a.MMSI)
	before := t.fixes.Len()
	defer h.update(t, before)
	t.stops = pruneStops(t.stops, oldest)
	key := stopKey{version: a.DetectorVersion, start: a.StartedAt.UnixMilli(), end: a.EndedAt.UnixMilli()}
	for _, k := range t.stops {
		if k == key {
			return
		}
	}
	t.stops = append(t.stops, key)
}

// supersededStops removes and returns the remembered SPEED_DROPs that a
// supersedes, as keys for retracting them.
func (h *hiresStore) supersededStops(a core.Anomaly, oldest time.Time) []core.Anomaly {
	t := h.tracks[a.MMSI]
	if t == nil || len(t.stops) == 0 {
		return nil
	}
	before := t.fixes.Len()
	defer h.update(t, before)
	t.stops = pruneStops(t.stops, oldest)
	var out []core.Anomaly
	kept := t.stops[:0]
	for _, k := range t.stops {
		b := core.Anomaly{MMSI: a.MMSI, Code: detector.SpeedDropCode, DetectorVersion: k.version,
			StartedAt: time.UnixMilli(k.start).UTC(), EndedAt: time.UnixMilli(k.end).UTC()}
		if detector.Supersedes(a, b) {
			out = append(out, b)
		} else {
			kept = append(kept, k)
		}
	}
	t.stops = kept
	return out
}

func pruneStops(stops []stopKey, oldest time.Time) []stopKey {
	cut := oldest.UnixMilli()
	kept := stops[:0]
	for _, k := range stops {
		if k.end >= cut {
			kept = append(kept, k)
		}
	}
	return kept
}

// acceptLate reports whether a late-decided finding is new for this vessel
// and remembers it. Keys whose end is older than oldest can no longer be
// produced by a window starting at oldest and are forgotten.
func (h *hiresStore) acceptLate(mmsi int64, a core.Anomaly, oldest time.Time) bool {
	t := h.track(mmsi)
	before := t.fixes.Len()
	defer h.update(t, before)
	cut := oldest.UnixMilli()
	kept := t.late[:0]
	for _, k := range t.late {
		if k.end >= cut {
			kept = append(kept, k)
		}
	}
	t.late = kept
	key := lateKey{code: a.Code, start: a.StartedAt.UnixMilli(), end: a.EndedAt.UnixMilli()}
	for _, k := range t.late {
		if k == key {
			return false
		}
	}
	t.late = append(t.late, key)
	return true
}

// fleet builds the batch stage's input. Every vessel gets its newest
// LiveShortFixes fixes (the collision window is 10 min); vessels that came within ~1 km of another vessel during the last
// LivePairSpan get that whole span, which the encounter detector needs.
// Decoding every ring in full would allocate ~150 MB per poll at 5,000
// vessels; the prefilter keeps it to the handful of close pairs.
func (h *hiresStore) fleet(now time.Time, source string) map[int64][]core.Fix {
	long := h.pairCandidates(now)
	cutoff := now.Add(-detector.LivePairSpan).UnixMilli()
	out := make(map[int64][]core.Fix, len(h.tracks))
	for mmsi, t := range h.tracks {
		n := t.fixes.Len()
		if n == 0 {
			continue
		}
		from := n - detector.LiveShortFixes
		if long[mmsi] {
			if i := t.fixes.Search(cutoff - 1); i < from {
				from = i
			}
		}
		if from < 0 {
			from = 0
		}
		out[mmsi] = t.decode(mmsi, from, n, source, 0)
	}
	return out
}

// pairCandidates marks the vessels that came close to another during the
// last detector.LivePairSpan (detector.PairCandidates), reading the rings.
func (h *hiresStore) pairCandidates(now time.Time) map[int64]bool {
	ids := make([]int64, 0, len(h.tracks))
	for mmsi := range h.tracks {
		ids = append(ids, mmsi)
	}
	return detector.PairCandidates(now, ids, func(mmsi int64, at time.Time) (float64, float64, time.Time, bool) {
		c, ok := h.tracks[mmsi].fixes.AsOf(at.UnixMilli())
		if !ok {
			return 0, 0, time.Time{}, false
		}
		return c.LatDeg(), c.LonDeg(), c.Time(), true
	})
}

// unpersisted returns, and marks as persisted, the ring fixes in [from, to]
// that are not yet in the store, except the one at skip.
func (h *hiresStore) unpersisted(mmsi int64, from, to, skip int64, source string) []core.Fix {
	t := h.tracks[mmsi]
	if t == nil {
		return nil
	}
	out := []core.Fix{}
	for i := t.fixes.Search(from - 1); i < t.fixes.Len(); i++ {
		c := t.fixes.At(i)
		if c.TS > to {
			break
		}
		if c.TS == skip || t.extra[i].bits&hiresPersisted != 0 {
			continue
		}
		out = append(out, t.decode(mmsi, i, i+1, source, 0)...)
		t.extra[i].bits |= hiresPersisted
	}
	return out
}

// decode expands fixes [from, to) into core.Fix values, plus room for spare
// more. All optional values share one backing array, so a window costs three
// allocations instead of five per fix.
func (t *hiresTrack) decode(mmsi int64, from, to int, source string, spare int) []core.Fix {
	n := to - from
	if n <= 0 {
		return make([]core.Fix, 0, spare)
	}
	out := make([]core.Fix, n, n+spare)
	floats := make([]float64, 0, 4*n)
	navs := make([]int, 0, n)
	value := func(v int16) *float64 {
		if v == CompactUnknown {
			return nil
		}
		floats = append(floats, float64(v)/10)
		return &floats[len(floats)-1]
	}
	for i := range out {
		c := t.fixes.At(from + i)
		x := t.extra[from+i]
		at := c.Time()
		f := core.Fix{
			MMSI: mmsi, EventTS: at, ReceivedAt: at,
			Lat: c.LatDeg(), Lon: c.LonDeg(),
			SOG: value(c.SOG), COG: value(c.COG), Heading: value(c.Heading), ROT: value(x.rot),
			PosAccuracy: c.Flags&CompactPosAccuracy != 0,
			RAIM:        x.bits&hiresRAIM != 0,
			MsgType:     int(x.msg),
			Source:      source,
		}
		if x.nav >= 0 {
			navs = append(navs, int(x.nav))
			f.NavStatus = &navs[len(navs)-1]
		}
		out[i] = f
	}
	return out
}

func extraFromFix(f core.Fix) hiresExtra {
	x := hiresExtra{rot: CompactUnknown, nav: -1}
	if f.ROT != nil && !math.IsNaN(*f.ROT) {
		x.rot = int16(math.Round(math.Max(-3276, math.Min(3276, *f.ROT)) * 10))
	}
	if f.NavStatus != nil && *f.NavStatus >= 0 && *f.NavStatus <= 127 {
		x.nav = int8(*f.NavStatus)
	}
	if f.MsgType > 0 && f.MsgType <= 255 {
		x.msg = uint8(f.MsgType)
	}
	if f.RAIM {
		x.bits |= hiresRAIM
	}
	return x
}
