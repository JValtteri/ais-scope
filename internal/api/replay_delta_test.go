package api

import (
	"sort"
	"testing"
	"time"

	"ais-scope/internal/traffic"
)

// undelta applies the documented delta=1 format: the first frame is whole;
// every later frame lists only vessels that are new or whose fix changed
// since the previous frame, and "drop" names vessels that left. Vessels not
// listed keep their previous values, and their age grows with the frame time.
func undelta(t *testing.T, frames []replayFrameJSON) []replayFrameJSON {
	t.Helper()
	type entry struct {
		lon, lat          float64
		cog, sog, heading *float64
		fixMS             int64
	}
	out := make([]replayFrameJSON, 0, len(frames))
	state := map[int64]entry{}
	for i, f := range frames {
		if i == 0 && len(f.Drop) != 0 {
			t.Fatalf("first frame has drops")
		}
		for _, m := range f.Drop {
			if _, ok := state[m]; !ok {
				t.Fatalf("frame %d drops %d, which was not shown", i, m)
			}
			delete(state, m)
		}
		for j, m := range f.MMSI {
			state[m] = entry{f.Lon[j], f.Lat[j], f.COG[j], f.SOG[j], f.Heading[j], f.T - f.Age[j]*1000}
		}
		ids := make([]int64, 0, len(state))
		for m := range state {
			ids = append(ids, m)
		}
		sort.Slice(ids, func(a, b int) bool { return ids[a] < ids[b] })
		full := replayFrameJSON{T: f.T}
		for _, m := range ids {
			e := state[m]
			full.MMSI = append(full.MMSI, m)
			full.Lon, full.Lat = append(full.Lon, e.lon), append(full.Lat, e.lat)
			full.COG, full.SOG, full.Heading = append(full.COG, e.cog), append(full.SOG, e.sog), append(full.Heading, e.heading)
			full.Age = append(full.Age, (f.T-e.fixMS)/1000)
		}
		out = append(out, full)
	}
	return out
}

// delta=1 sends each vessel only when its fix changes, and decodes to the
// same frames as the full format (ages to the second). Each response starts
// with a whole frame, so batches decode independently.
func TestReplayFramesDeltaDecodesToFullFrames(t *testing.T) {
	s, first, last := newReplayServer(t)
	for _, step := range []time.Duration{3 * time.Minute, 11 * time.Minute} {
		from := first.Add(-5 * time.Minute)
		full := getFrames(t, s, framesURL(from, last, step, ""))
		delta := getFrames(t, s, framesURL(from, last, step, "&delta=1"))
		if full.Delta || !delta.Delta {
			t.Fatalf("delta flag: full=%v delta=%v", full.Delta, delta.Delta)
		}
		if delta.Count != full.Count || delta.Truncated != full.Truncated {
			t.Fatalf("delta count %d truncated %v, full %d %v", delta.Count, delta.Truncated, full.Count, full.Truncated)
		}
		if delta.Entries >= full.Entries {
			t.Fatalf("step %s: delta sent %d entries, full %d", step, delta.Entries, full.Entries)
		}
		decoded := undelta(t, delta.Frames)
		for i, want := range full.Frames {
			got := decoded[i]
			if got.T != want.T || len(got.MMSI) != len(want.MMSI) {
				t.Fatalf("step %s frame %d: %d vessels at %d, want %d at %d", step, i, len(got.MMSI), got.T, len(want.MMSI), want.T)
			}
			for j := range want.MMSI {
				if got.MMSI[j] != want.MMSI[j] || got.Lon[j] != want.Lon[j] || got.Lat[j] != want.Lat[j] ||
					!samePtr(got.COG[j], want.COG[j]) || !samePtr(got.SOG[j], want.SOG[j]) || !samePtr(got.Heading[j], want.Heading[j]) ||
					got.Age[j] < want.Age[j]-1 || got.Age[j] > want.Age[j]+1 {
					t.Fatalf("step %s frame %d vessel %d differs", step, i, want.MMSI[j])
				}
			}
		}
	}
}

func samePtr(a, b *float64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// Frame values are written from fixed-point integers; the text must read
// back as the 5-decimal and 1-decimal values the float path wrote.
func TestFrameNumberFormat(t *testing.T) {
	for v, want := range map[int32]string{
		601234567: "60.12346", 601000000: "60.1", 240000000: "24", 0: "0", -49: "0",
		-50: "-0.00001", -1234567890: "-123.45679", 5: "0", 100: "0.00001", 1009999: "0.101",
	} {
		if got := string(appendCoord5(nil, v)); got != want {
			t.Errorf("coord %d = %s, want %s", v, got, want)
		}
	}
	for v, want := range map[int16]string{123: "12.3", 120: "12", -5: "-0.5", 0: "0", 3599: "359.9", traffic.CompactUnknown: "null"} {
		if got := string(appendTenths(nil, v)); got != want {
			t.Errorf("tenths %d = %s, want %s", v, got, want)
		}
	}
}
