package traffic

// Compact fix storage.
//
// CompactFix is a position report reduced to what map rendering, replay and
// short detector windows need: 23 bytes of payload instead of the ~200 bytes
// (and five pointers) of a core.Fix. Series stores many of them for one
// vessel in column slices, ordered by time, so a time lookup is a binary
// search over one []int64 and the garbage collector has no pointers to scan.
//
// This file depends only on core and the standard library so other parts of
// the traffic package (the replay index, a per-vessel high-resolution ring
// buffer) can share it. Series is not safe for concurrent use; the owner
// guards it with its own lock.
//
// API summary:
//
//	CompactFromFix(core.Fix) CompactFix   encode
//	CompactFix.Fix(mmsi, source) core.Fix decode (unknown values become nil)
//	CompactFix.Time() time.Time
//	(*Series).Append(CompactFix)          insert in time order; equal TS replaces
//	(*Series).Len, At(i), First, Last
//	(*Series).Search(ts) int              index of the first fix with TS > ts
//	(*Series).AsOf(ts) (CompactFix, bool) newest fix with TS <= ts
//	(*Series).Range(from, to, fn)         iterate from <= TS <= to, oldest first
//	(*Series).DropFirst(n), DropBefore(ts), KeepLast(n)  trim the oldest fixes
//	(*Series).Bytes() int64               approximate heap footprint

import (
	"math"
	"sort"
	"time"

	"ais-scope/internal/core"
)

// CompactUnknown marks a speed, course, or heading that was not reported.
const CompactUnknown int16 = math.MinInt16

// CompactPosAccuracy is the CompactFix.Flags bit for AIS position accuracy.
const CompactPosAccuracy uint8 = 1 << 0

// CompactFixBytes is the column payload of one fix in a Series.
const CompactFixBytes = 8 + 4 + 4 + 2 + 2 + 2 + 1

// compactCoordScale stores degrees as fixed-point int32 (1e-7 degree, about
// 1 cm). It uses the same four bytes as float32 but has uniform precision and
// round-trips the API's 7-decimal output exactly.
const compactCoordScale = 1e7

// CompactFix is one encoded position report.
type CompactFix struct {
	TS      int64 // Unix milliseconds
	Lat     int32 // degrees × 1e7
	Lon     int32 // degrees × 1e7
	SOG     int16 // knots × 10, or CompactUnknown
	COG     int16 // degrees × 10, or CompactUnknown
	Heading int16 // degrees × 10, or CompactUnknown
	Flags   uint8 // CompactPosAccuracy
}

// CompactFromFix encodes a fix. MMSI, received time, ROT, nav status, message
// type, RAIM, source and flag code are not kept.
func CompactFromFix(f core.Fix) CompactFix {
	c := CompactFix{
		TS:      f.EventTS.UnixMilli(),
		Lat:     int32(math.Round(f.Lat * compactCoordScale)),
		Lon:     int32(math.Round(f.Lon * compactCoordScale)),
		SOG:     encodeTenths(f.SOG),
		COG:     encodeTenths(f.COG),
		Heading: encodeTenths(f.Heading),
	}
	if f.PosAccuracy {
		c.Flags |= CompactPosAccuracy
	}
	return c
}

// Time returns the event time in UTC.
func (c CompactFix) Time() time.Time { return time.UnixMilli(c.TS).UTC() }

// LatDeg and LonDeg return the coordinates in degrees.
func (c CompactFix) LatDeg() float64 { return float64(c.Lat) / compactCoordScale }
func (c CompactFix) LonDeg() float64 { return float64(c.Lon) / compactCoordScale }

// Fix decodes the fix. Fields CompactFix does not store keep their zero
// value; ReceivedAt is set to the event time.
func (c CompactFix) Fix(mmsi int64, source string) core.Fix {
	at := c.Time()
	return core.Fix{
		MMSI: mmsi, EventTS: at, ReceivedAt: at,
		Lat: c.LatDeg(), Lon: c.LonDeg(),
		SOG: decodeTenths(c.SOG), COG: decodeTenths(c.COG), Heading: decodeTenths(c.Heading),
		PosAccuracy: c.Flags&CompactPosAccuracy != 0,
		Source:      source,
	}
}

func encodeTenths(v *float64) int16 {
	if v == nil || math.IsNaN(*v) {
		return CompactUnknown
	}
	x := math.Round(*v * 10)
	if x > math.MaxInt16 {
		x = math.MaxInt16
	}
	if x <= math.MinInt16 {
		x = math.MinInt16 + 1
	}
	return int16(x)
}

func decodeTenths(v int16) *float64 {
	if v == CompactUnknown {
		return nil
	}
	x := float64(v) / 10
	return &x
}

// Series is a time-ordered sequence of compact fixes in column slices. The
// zero value is an empty series ready to use.
type Series struct {
	ts      []int64
	lat     []int32
	lon     []int32
	sog     []int16
	cog     []int16
	heading []int16
	flags   []uint8
}

// NewSeries returns an empty series with room for n fixes.
func NewSeries(n int) *Series {
	return &Series{
		ts: make([]int64, 0, n), lat: make([]int32, 0, n), lon: make([]int32, 0, n),
		sog: make([]int16, 0, n), cog: make([]int16, 0, n), heading: make([]int16, 0, n),
		flags: make([]uint8, 0, n),
	}
}

// Len is the number of fixes.
func (s *Series) Len() int { return len(s.ts) }

// At returns fix i, oldest first. It panics if i is out of range.
func (s *Series) At(i int) CompactFix {
	return CompactFix{
		TS: s.ts[i], Lat: s.lat[i], Lon: s.lon[i],
		SOG: s.sog[i], COG: s.cog[i], Heading: s.heading[i], Flags: s.flags[i],
	}
}

// First returns the oldest fix.
func (s *Series) First() (CompactFix, bool) {
	if len(s.ts) == 0 {
		return CompactFix{}, false
	}
	return s.At(0), true
}

// Last returns the newest fix.
func (s *Series) Last() (CompactFix, bool) {
	if len(s.ts) == 0 {
		return CompactFix{}, false
	}
	return s.At(len(s.ts) - 1), true
}

// Append adds a fix in time order. The common case, a fix newer than the
// last one, is an amortised O(1) append. A fix with the same timestamp as an
// existing one replaces it (the newest report for an AIS second wins, as in
// the store). An older fix is inserted in place, which costs O(n).
func (s *Series) Append(f CompactFix) {
	n := len(s.ts)
	if n == 0 || f.TS > s.ts[n-1] {
		s.ts = append(s.ts, f.TS)
		s.lat = append(s.lat, f.Lat)
		s.lon = append(s.lon, f.Lon)
		s.sog = append(s.sog, f.SOG)
		s.cog = append(s.cog, f.COG)
		s.heading = append(s.heading, f.Heading)
		s.flags = append(s.flags, f.Flags)
		return
	}
	i := s.Search(f.TS)
	if i > 0 && s.ts[i-1] == f.TS {
		s.set(i-1, f)
		return
	}
	s.ts = insertAt(s.ts, i, f.TS)
	s.lat = insertAt(s.lat, i, f.Lat)
	s.lon = insertAt(s.lon, i, f.Lon)
	s.sog = insertAt(s.sog, i, f.SOG)
	s.cog = insertAt(s.cog, i, f.COG)
	s.heading = insertAt(s.heading, i, f.Heading)
	s.flags = insertAt(s.flags, i, f.Flags)
}

func (s *Series) set(i int, f CompactFix) {
	s.ts[i], s.lat[i], s.lon[i] = f.TS, f.Lat, f.Lon
	s.sog[i], s.cog[i], s.heading[i], s.flags[i] = f.SOG, f.COG, f.Heading, f.Flags
}

func insertAt[T any](xs []T, i int, v T) []T {
	var zero T
	xs = append(xs, zero)
	copy(xs[i+1:], xs[i:])
	xs[i] = v
	return xs
}

// Search returns the index of the first fix with TS > ts, or Len() if there
// is none. Fixes [0, Search(ts)) are at or before ts.
func (s *Series) Search(ts int64) int {
	return sort.Search(len(s.ts), func(i int) bool { return s.ts[i] > ts })
}

// AsOf returns the newest fix at or before ts.
func (s *Series) AsOf(ts int64) (CompactFix, bool) {
	i := s.Search(ts)
	if i == 0 {
		return CompactFix{}, false
	}
	return s.At(i - 1), true
}

// Range calls fn for every fix with from <= TS <= to, oldest first, until fn
// returns false.
func (s *Series) Range(from, to int64, fn func(CompactFix) bool) {
	i := s.Search(from - 1)
	if from == math.MinInt64 {
		i = 0
	}
	for ; i < len(s.ts) && s.ts[i] <= to; i++ {
		if !fn(s.At(i)) {
			return
		}
	}
}

// DropFirst removes the n oldest fixes. When most of the backing arrays
// would be unused, the remaining fixes are copied into right-sized arrays so
// the memory is returned to the garbage collector.
func (s *Series) DropFirst(n int) {
	if n <= 0 {
		return
	}
	if n >= len(s.ts) {
		*s = Series{}
		return
	}
	rest := len(s.ts) - n
	if cap(s.ts) > 64 && rest < cap(s.ts)/4 {
		c := NewSeries(rest)
		c.ts = append(c.ts, s.ts[n:]...)
		c.lat = append(c.lat, s.lat[n:]...)
		c.lon = append(c.lon, s.lon[n:]...)
		c.sog = append(c.sog, s.sog[n:]...)
		c.cog = append(c.cog, s.cog[n:]...)
		c.heading = append(c.heading, s.heading[n:]...)
		c.flags = append(c.flags, s.flags[n:]...)
		*s = *c
		return
	}
	s.ts, s.lat, s.lon = s.ts[n:], s.lat[n:], s.lon[n:]
	s.sog, s.cog, s.heading, s.flags = s.sog[n:], s.cog[n:], s.heading[n:], s.flags[n:]
}

// DropBefore removes every fix with TS < ts and returns how many it removed.
func (s *Series) DropBefore(ts int64) int {
	n := sort.Search(len(s.ts), func(i int) bool { return s.ts[i] >= ts })
	s.DropFirst(n)
	return n
}

// KeepLast trims the series to its newest n fixes, which makes it a bounded
// ring when called after Append.
func (s *Series) KeepLast(n int) {
	if n < 0 {
		n = 0
	}
	s.DropFirst(len(s.ts) - n)
}

// Bytes approximates the heap held by the series, including unused capacity.
func (s *Series) Bytes() int64 {
	return int64(cap(s.ts))*8 + int64(cap(s.lat)+cap(s.lon))*4 +
		int64(cap(s.sog)+cap(s.cog)+cap(s.heading))*2 + int64(cap(s.flags))
}
