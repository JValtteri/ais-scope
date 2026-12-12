package traffic

import (
	"cmp"
	"math"
	"slices"
	"sort"
	"sync"

	"ais-scope/internal/core"
)

const (
	// DefaultReplayIndexBytes bounds the in-memory replay index. At ~23 bytes
	// per fix this holds about 1.3 million fixes, more than a full 100 MiB
	// database, while staying small next to the Pi's 1 GB of RAM.
	DefaultReplayIndexBytes = 32 << 20
	// replayTrackOverhead approximates the per-vessel cost of the index: the
	// map entry, seven slice headers, and the source string.
	replayTrackOverhead = 256
	// replayAnchorKeep is how long before the horizon a vessel's last fix is
	// still kept as an anchor when the index is trimmed. A vessel that went
	// silent earlier than this is dropped from the index entirely.
	replayAnchorKeep int64 = 24 * 60 * 60 * 1000
)

// replayTrack is one vessel's recorded positions.
type replayTrack struct {
	mmsi   int64
	series Series
	source string
}

// replayIndex answers "where was every vessel at time t" from RAM. It holds
// every recorded fix: RAM-only history, fixes written to disk, and the disk
// history seeded by Load. It is guarded by Buffer.mu.
//
// For t >= horizon the index is authoritative: it returns the newest fix at or
// before t for every vessel, except vessels whose last fix is more than
// replayAnchorKeep older than the horizon. Older times fall back to SQLite.
type replayIndex struct {
	tracks   map[int64]*replayTrack
	horizon  int64 // Unix ms; math.MinInt64 when the index holds all history
	newest   int64 // newest TS in the index, Unix ms
	oldest   int64 // oldest TS in the index, Unix ms; MaxInt64 when empty
	fixes    int
	bytes    int64
	maxBytes int64

	// sorted lists the tracks by MMSI for frame batches. Writers (who hold
	// Buffer.mu exclusively) set sortedDirty when a track is added or
	// removed; readers rebuild it under sortedMu while holding Buffer.mu
	// for reading.
	sortedMu    sync.Mutex
	sorted      []*replayTrack
	sortedDirty bool
}

func newReplayIndex(maxBytes int64) *replayIndex {
	if maxBytes <= 0 {
		maxBytes = DefaultReplayIndexBytes
	}
	return &replayIndex{tracks: map[int64]*replayTrack{}, horizon: math.MinInt64, newest: math.MinInt64, oldest: math.MaxInt64, maxBytes: maxBytes}
}

// covers reports whether a lookup at ts can be answered from the index.
func (x *replayIndex) covers(ts int64) bool {
	return ts >= x.horizon && len(x.tracks) > 0
}

// add records one fix. Fixes older than the horizon are ignored: SQLite
// answers those times.
func (x *replayIndex) add(f core.Fix) {
	c := CompactFromFix(f)
	if c.TS < x.horizon {
		return
	}
	tr := x.tracks[f.MMSI]
	if tr == nil {
		tr = &replayTrack{mmsi: f.MMSI, source: f.Source}
		x.tracks[f.MMSI] = tr
		x.sortedDirty = true
		x.bytes += replayTrackOverhead + int64(len(f.Source))
	}
	if f.Source != "" && f.Source != tr.source {
		x.bytes += int64(len(f.Source) - len(tr.source))
		tr.source = f.Source
	}
	before, n := tr.series.Bytes(), tr.series.Len()
	tr.series.Append(c)
	x.bytes += tr.series.Bytes() - before
	x.fixes += tr.series.Len() - n
	if c.TS > x.newest {
		x.newest = c.TS
	}
	if c.TS < x.oldest {
		x.oldest = c.TS
	}
	if x.bytes > x.maxBytes {
		x.trim()
	}
}

// seed replaces a vessel's series with an already sorted, de-duplicated
// slice of fixes. Load uses it so the initial build allocates each series
// once instead of growing it.
func (x *replayIndex) seed(mmsi int64, fixes []core.Fix) {
	if len(fixes) == 0 {
		return
	}
	if old := x.tracks[mmsi]; old != nil {
		x.bytes -= replayTrackOverhead + int64(len(old.source)) + old.series.Bytes()
		x.fixes -= old.series.Len()
	}
	tr := &replayTrack{mmsi: mmsi, series: *NewSeries(len(fixes)), source: fixes[len(fixes)-1].Source}
	for _, f := range fixes {
		tr.series.Append(CompactFromFix(f))
	}
	x.tracks[mmsi] = tr
	x.sortedDirty = true
	x.bytes += replayTrackOverhead + int64(len(tr.source)) + tr.series.Bytes()
	x.fixes += tr.series.Len()
	if last, ok := tr.series.Last(); ok && last.TS > x.newest {
		x.newest = last.TS
	}
	if first, ok := tr.series.First(); ok && first.TS < x.oldest {
		x.oldest = first.TS
	}
}

// trim advances the horizon until the index fits its budget again, dropping
// at least an eighth of the indexed time span per step so trimming is rare.
// Each vessel keeps its newest fix before the horizon as an anchor, so
// lookups at or after the horizon still find vessels that were stationary or
// silent across it.
func (x *replayIndex) trim() {
	defer x.refreshOldest()
	target := x.maxBytes - x.maxBytes/8
	for x.bytes > target && len(x.tracks) > 0 {
		oldest := int64(math.MaxInt64)
		for _, tr := range x.tracks {
			if f, ok := tr.series.First(); ok && f.TS < oldest {
				oldest = f.TS
			}
		}
		if oldest == math.MaxInt64 || oldest >= x.newest {
			return
		}
		step := (x.newest - oldest) / 8
		if step < 1 {
			step = 1
		}
		horizon := oldest + step
		if horizon <= x.horizon {
			horizon = x.horizon + step
		}
		x.horizon = horizon
		for mmsi, tr := range x.tracks {
			before, n := tr.series.Bytes(), tr.series.Len()
			last, _ := tr.series.Last()
			if last.TS < horizon-replayAnchorKeep {
				x.bytes -= replayTrackOverhead + int64(len(tr.source)) + before
				x.fixes -= n
				delete(x.tracks, mmsi)
				x.sortedDirty = true
				continue
			}
			// Keep the newest fix before the horizon as the anchor.
			if i := tr.series.Search(horizon - 1); i > 1 {
				tr.series.DropFirst(i - 1)
			}
			x.bytes += tr.series.Bytes() - before
			x.fixes += tr.series.Len() - n
		}
	}
}

// refreshOldest recomputes the oldest indexed fix after a trim.
func (x *replayIndex) refreshOldest() {
	x.oldest = math.MaxInt64
	for _, tr := range x.tracks {
		if f, ok := tr.series.First(); ok && f.TS < x.oldest {
			x.oldest = f.TS
		}
	}
}

// sortedTracks returns the tracks ordered by MMSI. The caller holds
// Buffer.mu (for reading is enough) and must not modify the slice.
func (x *replayIndex) sortedTracks() []*replayTrack {
	x.sortedMu.Lock()
	defer x.sortedMu.Unlock()
	if x.sortedDirty || len(x.sorted) != len(x.tracks) {
		// A new slice: a reader from before the last write may still hold
		// the old one.
		sorted := make([]*replayTrack, 0, len(x.tracks))
		for _, tr := range x.tracks {
			sorted = append(sorted, tr)
		}
		x.sorted = sorted
		slices.SortFunc(x.sorted, func(a, b *replayTrack) int { return cmp.Compare(a.mmsi, b.mmsi) })
		x.sortedDirty = false
	}
	return x.sorted
}

// asOf returns, for every indexed vessel inside bbox, its newest fix at or
// before ts. overlay, when it holds a newer fix for a vessel that is still at
// or before ts, wins: it carries the full core.Fix of the live position.
func (x *replayIndex) asOf(ts int64, bbox core.BBox, overlay map[int64]core.Fix) []core.Fix {
	out := make([]core.Fix, 0, 1024)
	minLat := int32(math.Floor(bbox.MinLat * compactCoordScale))
	maxLat := int32(math.Ceil(bbox.MaxLat * compactCoordScale))
	minLon := int32(math.Floor(bbox.MinLon * compactCoordScale))
	maxLon := int32(math.Ceil(bbox.MaxLon * compactCoordScale))
	for mmsi, tr := range x.tracks {
		c, ok := tr.series.AsOf(ts)
		if live, has := overlay[mmsi]; has {
			if lt := live.EventTS.UnixMilli(); lt <= ts && (!ok || lt >= c.TS) {
				if fixInBBox(live, bbox) {
					out = append(out, live)
				}
				continue
			}
		}
		if !ok || c.Lat < minLat || c.Lat > maxLat || c.Lon < minLon || c.Lon > maxLon {
			continue
		}
		f := c.Fix(mmsi, tr.source)
		if fixInBBox(f, bbox) {
			out = append(out, f)
		}
	}
	for mmsi, live := range overlay {
		if _, indexed := x.tracks[mmsi]; indexed {
			continue
		}
		if live.EventTS.UnixMilli() <= ts && fixInBBox(live, bbox) {
			out = append(out, live)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].EventTS.Equal(out[j].EventTS) {
			return out[i].MMSI < out[j].MMSI
		}
		return out[i].EventTS.After(out[j].EventTS)
	})
	return out
}

// prune drops the fixes the store's retention has deleted: for each vessel,
// everything before flaggedCut when flagged reports it, otherwise before
// unflaggedCut. A vessel left with no fixes is removed. This keeps replay in
// step with disk, including RAM-only history that would be pruned once it is
// flushed. The horizon is unchanged: below a cutoff, SQLite holds the same
// (pruned) set of vessels as the index.
func (x *replayIndex) prune(unflaggedCut, flaggedCut int64, flagged func(int64) bool) {
	if x.fixes == 0 || x.oldest >= max(unflaggedCut, flaggedCut) {
		return
	}
	dropped := false
	for mmsi, tr := range x.tracks {
		cut := unflaggedCut
		if flagged(mmsi) {
			cut = flaggedCut
		}
		if f, ok := tr.series.First(); !ok || f.TS >= cut {
			continue
		}
		dropped = true
		before, n := tr.series.Bytes(), tr.series.Len()
		tr.series.DropBefore(cut)
		if tr.series.Len() == 0 {
			x.bytes -= replayTrackOverhead + int64(len(tr.source)) + before
			x.fixes -= n
			delete(x.tracks, mmsi)
			x.sortedDirty = true
			continue
		}
		x.bytes += tr.series.Bytes() - before
		x.fixes += tr.series.Len() - n
	}
	if dropped {
		x.refreshOldest()
	}
}
