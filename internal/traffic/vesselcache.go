package traffic

import (
	"context"
	"sync"

	"ais-scope/internal/core"
	"ais-scope/internal/store"
)

// vesselCache keeps vessel metadata read from the store so replay playback
// does not run an IN (...) query over ~1,000 MMSIs for every bucket; that
// query cost more than the replay lookup itself. Only Buffer.Ingest writes
// vessel metadata, and it invalidates the entries it writes, so the cache is
// always as fresh as the store. A miss is cached too (ok == false), so
// vessels without metadata do not query again on every bucket. Values share
// pointer fields between callers and must be treated as read-only.
type vesselCache struct {
	mu      sync.Mutex
	entries map[int64]vesselEntry
	// gen changes on every invalidation. A reader stores what it fetched only
	// if no invalidation happened meanwhile, so an older read can never
	// overwrite a newer write.
	gen uint64
}

type vesselEntry struct {
	v  core.Vessel
	ok bool
}

func newVesselCache() *vesselCache {
	return &vesselCache{entries: map[int64]vesselEntry{}}
}

// get returns metadata for ids, reading only the misses from st.
func (c *vesselCache) get(ctx context.Context, st *store.Store, ids []int64) (map[int64]core.Vessel, error) {
	out := make(map[int64]core.Vessel, len(ids))
	var misses []any
	c.mu.Lock()
	gen := c.gen
	for _, id := range ids {
		e, cached := c.entries[id]
		switch {
		case !cached:
			misses = append(misses, id)
		case e.ok:
			out[id] = e.v
		}
	}
	c.mu.Unlock()
	if len(misses) == 0 {
		return out, nil
	}
	fetched, err := st.VesselsByMMSI(ctx, misses)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	store := c.gen == gen
	for _, id := range misses {
		mmsi := id.(int64)
		v, ok := fetched[mmsi]
		if ok {
			out[mmsi] = v
		}
		if store {
			c.entries[mmsi] = vesselEntry{v: v, ok: ok}
		}
	}
	c.mu.Unlock()
	return out, nil
}

// invalidate forgets the given vessels after their metadata was written.
func (c *vesselCache) invalidate(vessels []core.Vessel) {
	c.mu.Lock()
	c.gen++
	for _, v := range vessels {
		delete(c.entries, v.MMSI)
	}
	c.mu.Unlock()
}

// reset forgets everything, for example after Load.
func (c *vesselCache) reset() {
	c.mu.Lock()
	c.gen++
	c.entries = map[int64]vesselEntry{}
	c.mu.Unlock()
}
