package traffic

import (
	"math"
	"time"
	"unsafe"

	"ais-scope/internal/core"
)

// RAM history storage.
//
// history holds the normal fixes that earned a slot in the 10-minute series
// but are not on disk yet. They are written to disk on a graceful shutdown or
// when the track is first flagged, so the representation must give back the
// exact core.Fix that came in: unlike CompactFix (replay), storedFix keeps
// every field at full precision. It has no pointers, so the garbage collector
// does not scan the history, and it is 72 bytes instead of a core.Fix's 160
// plus up to five separate heap objects.
//
// Not kept: MMSI (the map key) and FlagCode, which is always empty in
// history (a fix with a flag signature takes the flagged path). Source is
// interned per buffer. NavStatus and MsgType are stored as int16; AIS values
// (0–15 and 1–27) fit, and out-of-range values are clamped.

const (
	storedHasSOG uint8 = 1 << iota
	storedHasCOG
	storedHasHeading
	storedHasROT
	storedHasNav
	storedPosAccuracy
	storedRAIM
)

type storedFix struct {
	ts, received                 int64 // Unix nanoseconds, or storedZeroTime
	lat, lon, sog, cog, hdg, rot float64
	nav, msgType                 int16
	source                       uint16 // index into sourceTable
	flags                        uint8
}

// storedFixBytes is the size of one history slot.
const storedFixBytes = int64(unsafe.Sizeof(storedFix{}))

// sourceTable interns fix sources. In practice there is one ("digitraffic").
type sourceTable struct {
	names []string
	index map[string]uint16
}

func (t *sourceTable) id(name string) uint16 {
	if id, ok := t.index[name]; ok {
		return id
	}
	if len(t.names) >= math.MaxUint16 {
		return 0 // never happens with real sources; falls back to the first
	}
	if t.index == nil {
		t.index = map[string]uint16{}
	}
	id := uint16(len(t.names))
	t.names = append(t.names, name)
	t.index[name] = id
	return id
}

func (t *sourceTable) name(id uint16) string {
	if int(id) < len(t.names) {
		return t.names[id]
	}
	return ""
}

func clampInt16(v int) int16 {
	return int16(max(math.MinInt16, min(math.MaxInt16, v)))
}

func encodeStored(f core.Fix, sources *sourceTable) storedFix {
	s := storedFix{
		ts: encodeTime(f.EventTS), received: encodeTime(f.ReceivedAt),
		lat: f.Lat, lon: f.Lon, msgType: clampInt16(f.MsgType),
		source: sources.id(f.Source),
	}
	if f.SOG != nil {
		s.sog, s.flags = *f.SOG, s.flags|storedHasSOG
	}
	if f.COG != nil {
		s.cog, s.flags = *f.COG, s.flags|storedHasCOG
	}
	if f.Heading != nil {
		s.hdg, s.flags = *f.Heading, s.flags|storedHasHeading
	}
	if f.ROT != nil {
		s.rot, s.flags = *f.ROT, s.flags|storedHasROT
	}
	if f.NavStatus != nil {
		s.nav, s.flags = clampInt16(*f.NavStatus), s.flags|storedHasNav
	}
	if f.PosAccuracy {
		s.flags |= storedPosAccuracy
	}
	if f.RAIM {
		s.flags |= storedRAIM
	}
	return s
}

// storedZeroTime encodes time.Time{}, which UnixNano cannot represent.
const storedZeroTime = math.MinInt64

func encodeTime(t time.Time) int64 {
	if t.IsZero() {
		return storedZeroTime
	}
	return t.UnixNano()
}

func decodeTime(ns int64) time.Time {
	if ns == storedZeroTime {
		return time.Time{}
	}
	return time.Unix(0, ns).UTC()
}

func (s storedFix) eventTS() time.Time { return decodeTime(s.ts) }

func (s storedFix) fix(mmsi int64, sources *sourceTable) core.Fix {
	f := core.Fix{
		MMSI: mmsi, EventTS: decodeTime(s.ts), ReceivedAt: decodeTime(s.received),
		Lat: s.lat, Lon: s.lon, MsgType: int(s.msgType), Source: sources.name(s.source),
		PosAccuracy: s.flags&storedPosAccuracy != 0, RAIM: s.flags&storedRAIM != 0,
	}
	if s.flags&storedHasSOG != 0 {
		v := s.sog
		f.SOG = &v
	}
	if s.flags&storedHasCOG != 0 {
		v := s.cog
		f.COG = &v
	}
	if s.flags&storedHasHeading != 0 {
		v := s.hdg
		f.Heading = &v
	}
	if s.flags&storedHasROT != 0 {
		v := s.rot
		f.ROT = &v
	}
	if s.flags&storedHasNav != 0 {
		v := int(s.nav)
		f.NavStatus = &v
	}
	return f
}

// histTrack is one vessel's RAM history, oldest first: buf[start:]. It
// manages its own backing array so the bytes it reports are the bytes it
// holds: dropping the oldest fix never pins a large array, and the array is
// shrunk when most of it is unused.
type histTrack struct {
	buf   []storedFix
	start int
}

// histTrackOverhead approximates the map entry and track header.
const histTrackOverhead = 96

func (h *histTrack) len() int { return len(h.buf) - h.start }

func (h *histTrack) at(i int) storedFix { return h.buf[h.start+i] }

func (h *histTrack) first() storedFix { return h.buf[h.start] }

// bytes is the heap the track holds, including unused capacity.
func (h *histTrack) bytes() int64 { return histTrackOverhead + int64(cap(h.buf))*storedFixBytes }

func (h *histTrack) append(s storedFix) {
	if len(h.buf) == cap(h.buf) {
		live := h.len()
		if h.start > 0 && live <= cap(h.buf)/2 {
			// Reuse the array: slide the live fixes to the front.
			copy(h.buf, h.buf[h.start:])
			h.buf = h.buf[:live]
		} else {
			grown := make([]storedFix, live, max(8, 2*live))
			copy(grown, h.buf[h.start:])
			h.buf = grown
		}
		h.start = 0
	}
	h.buf = append(h.buf, s)
}

// dropFirst removes the oldest fix.
func (h *histTrack) dropFirst() {
	h.start++
	live := h.len()
	switch {
	case live == 0:
		h.buf, h.start = nil, 0
	case cap(h.buf) > 32 && live < cap(h.buf)/4:
		shrunk := make([]storedFix, live, 2*live)
		copy(shrunk, h.buf[h.start:])
		h.buf, h.start = shrunk, 0
	}
}

// fixes decodes the newest n fixes (all when n <= 0), oldest first.
func (h *histTrack) fixes(mmsi int64, sources *sourceTable, n int) []core.Fix {
	from := 0
	if n > 0 && h.len() > n {
		from = h.len() - n
	}
	out := make([]core.Fix, 0, h.len()-from)
	for i := from; i < h.len(); i++ {
		out = append(out, h.at(i).fix(mmsi, sources))
	}
	return out
}
