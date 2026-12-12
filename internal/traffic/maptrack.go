package traffic

import (
	"context"
	"math"
	"time"

	"ais-scope/internal/core"
)

// MapTrack returns the newest limit fixes of one vessel between from and to
// (zero means open), oldest first, like Fixes, but read from the replay index
// instead of SQLite. /map/flags draws up to 100 tracks per rebuild, and on the
// Pi the SQLite reads were most of its time (ticket 09).
//
// The index holds every recorded fix (disk history seeded by Load, fixes
// written since, RAM-only history); the temporary newest fix is overlaid from
// latest. Only position, time, speed, course, heading and accuracy are set.
// When from lies below the index horizon the index is incomplete and Fixes
// answers instead. Under RAM-budget eviction the index can hold RAM-only
// history that Fixes no longer has; that is what replay shows too.
func (b *Buffer) MapTrack(ctx context.Context, mmsi int64, from, to time.Time, limit int) ([]core.Fix, error) {
	n := limit
	if n <= 0 {
		n = 5000
	}
	fromMS, toMS := int64(math.MinInt64), int64(math.MaxInt64)
	if !from.IsZero() {
		fromMS = from.UnixMilli()
	}
	if !to.IsZero() {
		toMS = to.UnixMilli()
	}
	b.mu.RLock()
	if fromMS < b.replay.horizon {
		b.mu.RUnlock()
		return b.Fixes(ctx, mmsi, from, to, limit)
	}
	var out []core.Fix
	source := ""
	if tr := b.replay.tracks[mmsi]; tr != nil {
		source = tr.source
		s := &tr.series
		lo := 0
		if fromMS != math.MinInt64 {
			lo = s.Search(fromMS - 1)
		}
		hi := s.Search(toMS)
		if toMS == math.MaxInt64 {
			hi = s.Len()
		}
		if hi-lo > n {
			lo = hi - n
		}
		out = make([]core.Fix, 0, hi-lo+1)
		for i := lo; i < hi; i++ {
			out = append(out, s.At(i).Fix(mmsi, source))
		}
	}
	if live, ok := b.latest[mmsi]; ok {
		ts := live.EventTS.UnixMilli()
		if ts >= fromMS && ts <= toMS {
			out = overlayFix(out, live)
		}
	}
	b.mu.RUnlock()
	if len(out) > n {
		out = out[len(out)-n:]
	}
	return out, nil
}

// overlayFix inserts f into a time-ordered track, replacing a fix with the
// same time (the RAM copy wins, as in mergeFixes).
func overlayFix(track []core.Fix, f core.Fix) []core.Fix {
	i := len(track)
	for i > 0 && track[i-1].EventTS.After(f.EventTS) {
		i--
	}
	if i > 0 && track[i-1].EventTS.Equal(f.EventTS) {
		track[i-1] = f
		return track
	}
	track = append(track, core.Fix{})
	copy(track[i+1:], track[i:])
	track[i] = f
	return track
}
