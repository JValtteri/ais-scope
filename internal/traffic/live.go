package traffic

import (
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
	b.hires.add(f)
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
	return found
}

// seedLocked fills the high-resolution rings from the history loaded at
// startup and primes the detectors' memory with it, so a restart does not
// emit again what the previous run already found from the same fixes.
func (b *Buffer) seedLocked(byMMSI map[int64][]core.Fix, metadata map[int64]core.Vessel) {
	b.hires = newHires()
	for mmsi, v := range metadata {
		if len(byMMSI[mmsi]) > 0 {
			b.hires.setClass(v)
		}
	}
	var newest time.Time
	for mmsi, fixes := range byMMSI {
		if len(fixes) == 0 {
			continue
		}
		b.hires.seed(mmsi, fixes)
		t := b.hires.tracks[mmsi]
		window := t.decode(mmsi, 0, t.fixes.Len(), fixes[0].Source, 0)
		for _, a := range b.evaluateLocked(window) {
			if detector.DecidedLate(a) {
				b.hires.acceptLate(mmsi, a, window[0].EventTS)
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
