package traffic

import (
	"context"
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
