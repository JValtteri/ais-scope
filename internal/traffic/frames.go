package traffic

import (
	"cmp"
	"context"
	"math"
	"slices"
	"time"

	"ais-scope/internal/core"
)

// Frames answers a batch of replay lookups: for each time in ats it returns
// the fixes Latest would return for (bbox, at, limit), newest first, without
// vessel metadata. Times inside the replay index are answered under one read
// lock; the current time and times older than the index fall back to Latest
// one by one. Playback asks for a batch of frames per request instead of one
// bucket per request, and fetches metadata once per vessel (VesselMeta).
func (b *Buffer) Frames(ctx context.Context, bbox core.BBox, ats []time.Time, limit int) ([][]core.Fix, error) {
	out := make([][]core.Fix, len(ats))
	done := make([]bool, len(ats))
	b.mu.RLock()
	for i, at := range ats {
		atMS := at.UnixMilli()
		if !b.replay.covers(atMS) || atMS >= b.replay.newest {
			continue
		}
		fixes := b.replay.asOf(atMS, bbox, b.latest)
		if limit > 0 && len(fixes) > limit {
			fixes = fixes[:limit]
		}
		out[i], done[i] = fixes, true
	}
	b.mu.RUnlock()
	for i, at := range ats {
		if done[i] {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rows, err := b.Latest(ctx, bbox, at, limit)
		if err != nil {
			return nil, err
		}
		fixes := make([]core.Fix, len(rows))
		for j, row := range rows {
			fixes[j] = row.Fix
		}
		out[i] = fixes
	}
	return out, nil
}

// VesselMeta returns cached vessel metadata for ids. Vessels without stored
// metadata are absent from the result. Values are shared and read-only.
func (b *Buffer) VesselMeta(ctx context.Context, ids []int64) (map[int64]core.Vessel, error) {
	return b.vessels.get(ctx, b.store, ids)
}

// FrameEntry is one vessel in a replay frame, in the replay index's compact
// units: coordinates in 1e-7 degrees, motion in tenths (CompactUnknown when
// not reported) and the fix time in Unix ms.
type FrameEntry struct {
	MMSI    int64
	TS      int64
	Lat     int32
	Lon     int32
	SOG     int16
	COG     int16
	Heading int16
}

func frameEntry(mmsi int64, c CompactFix) FrameEntry {
	return FrameEntry{MMSI: mmsi, TS: c.TS, Lat: c.Lat, Lon: c.Lon, SOG: c.SOG, COG: c.COG, Heading: c.Heading}
}

// FrameEntries is Frames for /replay/frames: the same vessels and fixes per
// time, sorted by MMSI, without building a core.Fix per entry. Frames inside
// the index are answered in one pass setup under one read lock: the tracks
// are walked in MMSI order and the live overlay is looked up once per batch,
// not once per frame. Building a core.Fix per entry, the map walk and two
// sorts per frame were most of a batch's time on the Pi (ticket 09).
func (b *Buffer) FrameEntries(ctx context.Context, bbox core.BBox, ats []time.Time, limit int) ([][]FrameEntry, error) {
	out := make([][]FrameEntry, len(ats))
	done := make([]bool, len(ats))
	b.mu.RLock()
	var batch *frameBatch
	for i, at := range ats {
		atMS := at.UnixMilli()
		if !b.replay.covers(atMS) || atMS >= b.replay.newest {
			continue
		}
		if batch == nil {
			batch = b.replay.newFrameBatch(bbox, b.latest)
		}
		out[i], done[i] = batch.at(atMS, limit), true
	}
	b.mu.RUnlock()
	for i, at := range ats {
		if done[i] {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rows, err := b.Latest(ctx, bbox, at, limit)
		if err != nil {
			return nil, err
		}
		entries := make([]FrameEntry, len(rows))
		for j, row := range rows {
			entries[j] = frameEntry(row.Fix.MMSI, CompactFromFix(row.Fix))
		}
		slices.SortFunc(entries, func(a, b FrameEntry) int { return cmp.Compare(a.MMSI, b.MMSI) })
		out[i] = entries
	}
	return out, nil
}

// frameBatch answers asOf in compact form for several times. It is only
// valid while Buffer.mu is held.
type frameBatch struct {
	tracks []*replayTrack
	bbox   core.BBox
	// live[i] is the overlay fix of tracks[i]: liveTS is MinInt64 when the
	// vessel has none, and liveIn reports whether it is inside bbox.
	liveTS    []int64
	liveEntry []FrameEntry
	liveIn    []bool
	// extra holds overlay fixes of vessels the index does not hold, inside
	// bbox, sorted by MMSI.
	extra []FrameEntry
	// Integer bbox bounds for a cheap first test.
	minLat, maxLat, minLon, maxLon int32
	keys                           []frameKey
}

type frameKey struct {
	ts   int64
	mmsi int64
}

func (x *replayIndex) newFrameBatch(bbox core.BBox, overlay map[int64]core.Fix) *frameBatch {
	tracks := x.sortedTracks()
	fb := &frameBatch{
		tracks: tracks, bbox: bbox,
		liveTS: make([]int64, len(tracks)), liveEntry: make([]FrameEntry, len(tracks)), liveIn: make([]bool, len(tracks)),
		minLat: int32(math.Floor(bbox.MinLat * compactCoordScale)),
		maxLat: int32(math.Ceil(bbox.MaxLat * compactCoordScale)),
		minLon: int32(math.Floor(bbox.MinLon * compactCoordScale)),
		maxLon: int32(math.Ceil(bbox.MaxLon * compactCoordScale)),
	}
	for i, tr := range tracks {
		fb.liveTS[i] = math.MinInt64
		if live, ok := overlay[tr.mmsi]; ok {
			fb.liveTS[i] = live.EventTS.UnixMilli()
			fb.liveEntry[i] = frameEntry(tr.mmsi, CompactFromFix(live))
			fb.liveIn[i] = fixInBBox(live, bbox)
		}
	}
	for mmsi, live := range overlay {
		if _, indexed := x.tracks[mmsi]; indexed || !fixInBBox(live, bbox) {
			continue
		}
		e := frameEntry(mmsi, CompactFromFix(live))
		e.TS = live.EventTS.UnixMilli()
		fb.extra = append(fb.extra, e)
	}
	slices.SortFunc(fb.extra, func(a, b FrameEntry) int { return cmp.Compare(a.MMSI, b.MMSI) })
	return fb
}

func (fb *frameBatch) inBBox(c CompactFix) bool {
	if c.Lat < fb.minLat || c.Lat > fb.maxLat || c.Lon < fb.minLon || c.Lon > fb.maxLon {
		return false
	}
	lat, lon := c.LatDeg(), c.LonDeg()
	return lon >= fb.bbox.MinLon && lon <= fb.bbox.MaxLon && lat >= fb.bbox.MinLat && lat <= fb.bbox.MaxLat
}

// at returns the frame at ts sorted by MMSI: what asOf returns, cut to the
// newest limit fixes (ties by MMSI) like Latest.
func (fb *frameBatch) at(ts int64, limit int) []FrameEntry {
	out := make([]FrameEntry, 0, len(fb.tracks)/2+len(fb.extra))
	extra := fb.extra
	flushExtra := func(below int64) {
		for len(extra) > 0 && extra[0].MMSI < below {
			if extra[0].TS <= ts {
				out = append(out, extra[0])
			}
			extra = extra[1:]
		}
	}
	for i, tr := range fb.tracks {
		flushExtra(tr.mmsi)
		c, ok := tr.series.AsOf(ts)
		if lt := fb.liveTS[i]; lt != math.MinInt64 && lt <= ts && (!ok || lt >= c.TS) {
			if fb.liveIn[i] {
				out = append(out, fb.liveEntry[i])
			}
			continue
		}
		if ok && fb.inBBox(c) {
			out = append(out, frameEntry(tr.mmsi, c))
		}
	}
	flushExtra(math.MaxInt64)
	if limit > 0 && len(out) > limit {
		out = fb.newest(out, limit)
	}
	return out
}

// newest keeps the limit newest entries (ties by lower MMSI) in MMSI order.
// It selects the cut-off key in linear time instead of sorting the frame.
func (fb *frameBatch) newest(entries []FrameEntry, limit int) []FrameEntry {
	keys := fb.keys[:0]
	for _, e := range entries {
		keys = append(keys, frameKey{e.TS, e.MMSI})
	}
	fb.keys = keys
	cut := selectKey(keys, limit-1)
	kept := entries[:0]
	for _, e := range entries {
		if !newerKey(cut, frameKey{e.TS, e.MMSI}) {
			kept = append(kept, e)
		}
	}
	return kept
}

// newerKey orders frame keys as Latest does: newer fix first, then lower MMSI.
func newerKey(a, b frameKey) bool {
	if a.ts != b.ts {
		return a.ts > b.ts
	}
	return a.mmsi < b.mmsi
}

// selectKey returns the k-th key (0-based) in newerKey order, reordering
// keys (quickselect).
func selectKey(keys []frameKey, k int) frameKey {
	lo, hi := 0, len(keys)-1
	for lo < hi {
		pivot := keys[lo+(hi-lo)/2]
		i, j := lo, hi
		for i <= j {
			for newerKey(keys[i], pivot) {
				i++
			}
			for newerKey(pivot, keys[j]) {
				j--
			}
			if i <= j {
				keys[i], keys[j] = keys[j], keys[i]
				i++
				j--
			}
		}
		switch {
		case k <= j:
			hi = j
		case k >= i:
			lo = i
		default:
			return keys[k]
		}
	}
	return keys[k]
}
