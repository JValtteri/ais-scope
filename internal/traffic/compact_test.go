package traffic

import (
	"math"
	"testing"
	"time"

	"ais-scope/internal/core"
)

func TestCompactFixRoundTrip(t *testing.T) {
	at := time.Date(2026, 3, 1, 12, 0, 0, 123_000_000, time.UTC)
	f := core.Fix{
		MMSI: 230000001, EventTS: at, Lat: 60.1234567, Lon: -24.7654321,
		SOG: core.Ptr(12.34), COG: core.Ptr(359.96), Heading: core.Ptr(511.0),
		PosAccuracy: true, Source: "test",
	}
	got := CompactFromFix(f).Fix(f.MMSI, "test")
	if !got.EventTS.Equal(at) || got.MMSI != f.MMSI || got.Source != "test" || !got.PosAccuracy {
		t.Fatalf("decoded %+v", got)
	}
	if math.Abs(got.Lat-f.Lat) > 1e-9 || math.Abs(got.Lon-f.Lon) > 1e-9 {
		t.Fatalf("coordinates %v,%v, want %v,%v", got.Lat, got.Lon, f.Lat, f.Lon)
	}
	if *got.SOG != 12.3 || *got.COG != 360.0 || *got.Heading != 511.0 {
		t.Fatalf("tenths = %v %v %v", *got.SOG, *got.COG, *got.Heading)
	}
	unknown := CompactFromFix(core.Fix{EventTS: at}).Fix(1, "")
	if unknown.SOG != nil || unknown.COG != nil || unknown.Heading != nil || unknown.PosAccuracy {
		t.Fatalf("unknown values decoded as %+v", unknown)
	}
	huge := CompactFromFix(core.Fix{EventTS: at, SOG: core.Ptr(1e9), COG: core.Ptr(-1e9)})
	if huge.SOG != math.MaxInt16 || huge.COG == CompactUnknown {
		t.Fatalf("out-of-range values = %d %d", huge.SOG, huge.COG)
	}
}

func seriesTimes(s *Series) []int64 {
	out := make([]int64, s.Len())
	for i := range out {
		out[i] = s.At(i).TS
	}
	return out
}

func sameInts(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestSeriesAppendKeepsTimeOrder(t *testing.T) {
	var s Series
	for _, ts := range []int64{10, 20, 40, 30, 5} {
		s.Append(CompactFix{TS: ts, Lat: int32(ts)})
	}
	s.Append(CompactFix{TS: 20, Lat: 99}) // same second: replaces
	if got := seriesTimes(&s); !sameInts(got, []int64{5, 10, 20, 30, 40}) {
		t.Fatalf("times = %v", got)
	}
	if f, _ := s.AsOf(20); f.Lat != 99 {
		t.Fatalf("duplicate timestamp did not replace: %+v", f)
	}
	if first, _ := s.First(); first.TS != 5 {
		t.Fatalf("first = %+v", first)
	}
	if last, _ := s.Last(); last.TS != 40 {
		t.Fatalf("last = %+v", last)
	}
}

func TestSeriesSearchAndAsOf(t *testing.T) {
	var s Series
	if _, ok := s.AsOf(100); ok {
		t.Fatal("empty series returned a fix")
	}
	for _, ts := range []int64{10, 20, 30} {
		s.Append(CompactFix{TS: ts})
	}
	cases := []struct {
		at     int64
		search int
		asOf   int64
		ok     bool
	}{
		{9, 0, 0, false}, {10, 1, 10, true}, {15, 1, 10, true},
		{20, 2, 20, true}, {30, 3, 30, true}, {99, 3, 30, true},
	}
	for _, c := range cases {
		if got := s.Search(c.at); got != c.search {
			t.Errorf("Search(%d) = %d, want %d", c.at, got, c.search)
		}
		f, ok := s.AsOf(c.at)
		if ok != c.ok || (ok && f.TS != c.asOf) {
			t.Errorf("AsOf(%d) = %+v %v, want %d %v", c.at, f, ok, c.asOf, c.ok)
		}
	}
}

func TestSeriesRange(t *testing.T) {
	var s Series
	for ts := int64(0); ts < 10; ts++ {
		s.Append(CompactFix{TS: ts * 10})
	}
	var got []int64
	s.Range(15, 50, func(f CompactFix) bool { got = append(got, f.TS); return true })
	if !sameInts(got, []int64{20, 30, 40, 50}) {
		t.Fatalf("range = %v", got)
	}
	got = nil
	s.Range(math.MinInt64, math.MaxInt64, func(f CompactFix) bool { got = append(got, f.TS); return len(got) < 3 })
	if !sameInts(got, []int64{0, 10, 20}) {
		t.Fatalf("stopped range = %v", got)
	}
}

func TestSeriesTrimming(t *testing.T) {
	s := NewSeries(0)
	for ts := int64(0); ts < 1000; ts++ {
		s.Append(CompactFix{TS: ts, Lon: int32(ts)})
	}
	big := s.Bytes()
	if n := s.DropBefore(990); n != 990 {
		t.Fatalf("DropBefore removed %d", n)
	}
	if s.Len() != 10 || s.At(0).TS != 990 || s.At(0).Lon != 990 {
		t.Fatalf("after DropBefore: len %d, first %+v", s.Len(), s.At(0))
	}
	if s.Bytes() >= big/4 {
		t.Fatalf("dropping 99%% kept %d of %d bytes", s.Bytes(), big)
	}
	// As a bounded ring: append then keep the newest three.
	for ts := int64(1000); ts < 1005; ts++ {
		s.Append(CompactFix{TS: ts})
		s.KeepLast(3)
	}
	if got := seriesTimes(s); !sameInts(got, []int64{1002, 1003, 1004}) {
		t.Fatalf("ring = %v", got)
	}
	s.DropFirst(10)
	if s.Len() != 0 {
		t.Fatalf("DropFirst beyond length left %d", s.Len())
	}
	s.Append(CompactFix{TS: 1})
	if s.Len() != 1 {
		t.Fatal("series unusable after being emptied")
	}
}
