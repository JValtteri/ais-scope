package traffic

import (
	"container/heap"
	"sort"
	"time"

	"ais-scope/internal/core"
	"ais-scope/internal/detector"
)

// LiveDetector is implemented by per-vessel detectors that understand the
// high-resolution live window (detector.Set). Other detectors receive the
// newest detector.LiveShortFixes fixes through Evaluate, as before.
type LiveDetector interface {
	EvaluateLive(window []core.Fix, base detector.HeadingBaseline, class detector.VesselClass) []core.Anomaly
}

// evaluateLocked runs the per-vessel detector over a window ending with its
// newest fix.
func (b *Buffer) evaluateLocked(window []core.Fix) []core.Anomaly {
	if len(window) == 0 {
		return nil
	}
	last := window[len(window)-1]
	if live, ok := b.detector.(LiveDetector); ok {
		return live.EvaluateLive(window, b.hires.baseline(last.MMSI, last.EventTS), b.hires.class(last.MMSI))
	}
	if len(window) > detector.LiveShortFixes {
		window = window[len(window)-detector.LiveShortFixes:]
	}
	return b.detector.Evaluate(window)
}

// liveFindingsLocked records f in the vessel's high-resolution ring and
// returns the findings it produces. A finding is kept when it ends on f, or,
// for a late-decided detector (detector.DecidedLate), when it has not been
// emitted before: a dark gap is only known once enough fixes after the gap
// have arrived, by which time it no longer ends on the newest fix (A6).
func (b *Buffer) liveFindingsLocked(f core.Fix, batchFindings []core.Anomaly) []core.Anomaly {
	window := b.hires.window(f, f.Source)
	b.hires.add(f, !b.interference.Spoofed(f.MMSI, f.EventTS))
	oldest := window[0].EventTS
	found := []core.Anomaly{}
	for _, a := range append(b.evaluateLocked(window), batchFindings...) {
		switch {
		case detector.DecidedLate(a):
			if b.hires.acceptLate(f.MMSI, a, oldest) {
				found = append(found, a)
			}
		case a.EndedAt.Equal(f.EventTS):
			found = append(found, a)
		}
	}
	// One finding per stop: an ANCHOR_DROP decided after the vessel's
	// SPEED_DROP for the same stop was emitted supersedes it. The Set already
	// drops a SPEED_DROP decided after the ANCHOR_DROP.
	for _, a := range found {
		switch a.Code {
		case detector.SpeedDropCode:
			b.hires.rememberStop(a, oldest)
		case detector.AnchorDropCode:
			for _, old := range b.hires.supersededStops(a, oldest) {
				b.retractAnomalyLocked(old)
				b.persist.queued.relabel = append(b.persist.queued.relabel, flagRelabel{
					mmsi: old.MMSI, oldCode: old.Code, newCode: a.Code,
					from: old.StartedAt, until: f.EventTS})
			}
		}
	}
	return found
}

// seedLocked primes the detectors' memory with the high-resolution rings
// Load seeded from stored history, so a restart does not emit again what the
// previous run already found from the same fixes. metadata supplies the
// vessel classes.
func (b *Buffer) seedLocked(metadata map[int64]core.Vessel) {
	for mmsi, v := range metadata {
		if _, ok := b.hires.tracks[mmsi]; ok {
			b.hires.setClass(v)
		}
	}
	b.seedInterferenceLocked()
	var newest time.Time
	for mmsi, t := range b.hires.tracks {
		if t.fixes.Len() == 0 {
			continue
		}
		source := b.cfg.Source
		if tr := b.replay.tracks[mmsi]; tr != nil && tr.source != "" {
			source = tr.source
		}
		window := t.decode(mmsi, 0, t.fixes.Len(), source, 0)
		// The heading statistic skips spoofed fixes, as liveFindingsLocked
		// does; hires.seed could not tell them apart yet.
		for _, f := range window {
			if !b.interference.Spoofed(mmsi, f.EventTS) {
				t.heading.Add(f)
			}
		}
		for _, a := range b.evaluateLocked(window) {
			if detector.DecidedLate(a) {
				b.hires.acceptLate(mmsi, a, window[0].EventTS)
			}
			if a.Code == detector.SpeedDropCode {
				b.hires.rememberStop(a, window[0].EventTS)
			}
		}
		if last := window[len(window)-1].EventTS; last.After(newest) {
			newest = last
		}
	}
	if b.batchDetector != nil && len(b.hires.tracks) > 0 {
		_ = b.batchDetector.Evaluate(b.hires.fleet(newest, b.cfg.Source), metadata)
	}
}

// Interference (plan step 6). The tracker sees every snapshot fix once, in
// time order (ties by MMSI), before any detector, as replay.evaluate and
// scenario.RunLive feed it. The default Set and Batch share it and skip the
// fixes it marked spoofed.

// newInterferenceLocked gives the default detectors a fresh tracker. A custom
// per-vessel detector (WithDetector) gets none.
func (b *Buffer) newInterferenceLocked() {
	b.interference, b.interferenceBytes = nil, 0
	set, ok := b.detector.(*detector.Set)
	if !ok {
		return
	}
	t := detector.NewInterference(detector.DefaultInterferenceConfig(), b.landMask)
	set.WithInterference(t)
	if batch, ok := b.batchDetector.(*detector.Batch); ok {
		batch.Interference = t
	}
	b.interference = t
}

// observeInterference feeds one snapshot to the tracker. It queues the
// regional INTERFERENCE_ZONE findings (MMSI 0: no track, no flag state) for
// persisting and returns the vessels' episode findings, each carried by the
// fix that decided it, for applyFix.
func (b *Buffer) observeInterference(fixes []core.Fix) (map[int64][]core.Anomaly, int) {
	if b.interference == nil || len(fixes) == 0 {
		return nil, 0
	}
	sorted := append([]core.Fix(nil), fixes...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if !sorted[i].EventTS.Equal(sorted[j].EventTS) {
			return sorted[i].EventTS.Before(sorted[j].EventTS)
		}
		return sorted[i].MMSI < sorted[j].MMSI
	})
	b.mu.Lock()
	defer b.mu.Unlock()
	carried := map[int64][]core.Anomaly{}
	zones := []core.Anomaly{}
	for _, f := range sorted {
		_, out := b.interference.Observe(f)
		for _, a := range out {
			if a.MMSI == 0 {
				b.incidentSeq++
				a.IncidentID = b.incidentSeq
				zones = append(zones, a)
			} else {
				carried[a.MMSI] = append(carried[a.MMSI], a)
			}
		}
	}
	if len(zones) > 0 {
		b.queueAnomaliesLocked(zones)
	}
	b.interferenceBytes = b.interference.Bytes()
	return carried, len(zones)
}

// seedInterferenceLocked replays the reloaded rings through the tracker, in
// time order, so episodes and zones the previous run saw are known again and
// their spoofed fixes stay excluded. Its findings were stored then.
func (b *Buffer) seedInterferenceLocked() {
	if b.interference == nil {
		return
	}
	// Merge the rings through a heap of cursors: decoding them all at once
	// would cost ~150 MB at 5,000 vessels.
	q := make(seedCursors, 0, len(b.hires.tracks))
	for mmsi, t := range b.hires.tracks {
		if t.fixes.Len() > 0 {
			q = append(q, seedCursor{mmsi: mmsi, t: t, ts: t.fixes.At(0).TS})
		}
	}
	heap.Init(&q)
	for len(q) > 0 {
		c := &q[0]
		x := c.t.fixes.At(c.i)
		f := core.Fix{MMSI: c.mmsi, EventTS: x.Time(), Lat: x.LatDeg(), Lon: x.LonDeg()}
		if x.SOG != CompactUnknown {
			sog := float64(x.SOG) / 10
			f.SOG = &sog
		}
		b.interference.Observe(f)
		if c.i++; c.i < c.t.fixes.Len() {
			c.ts = c.t.fixes.At(c.i).TS
			heap.Fix(&q, 0)
		} else {
			heap.Pop(&q)
		}
	}
	b.interferenceBytes = b.interference.Bytes()
}

type seedCursor struct {
	mmsi int64
	t    *hiresTrack
	i    int
	ts   int64
}

type seedCursors []seedCursor

func (q seedCursors) Len() int { return len(q) }
func (q seedCursors) Less(i, j int) bool {
	if q[i].ts != q[j].ts {
		return q[i].ts < q[j].ts
	}
	return q[i].mmsi < q[j].mmsi
}
func (q seedCursors) Swap(i, j int) { q[i], q[j] = q[j], q[i] }
func (q *seedCursors) Push(x any)   { *q = append(*q, x.(seedCursor)) }
func (q *seedCursors) Pop() any {
	old := *q
	x := old[len(old)-1]
	*q = old[:len(old)-1]
	return x
}
