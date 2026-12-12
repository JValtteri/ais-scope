package detector

import (
	"testing"
	"time"

	"ais-scope/internal/core"
)

// B9: the batch's de-duplication memory is bounded by time, so a long live
// run cannot grow it without limit, while a finding that is still in the
// live window is never re-emitted.
func TestBatchSeenIsBoundedByTime(t *testing.T) {
	a, b := closePair()
	tracks := map[int64][]core.Fix{a[0].MMSI: a, b[0].MMSI: b}
	batch := NewDefaultBatch()
	if n := countCode(batch.Evaluate(tracks, nil), "SUSPECTED_COLLISION"); n != 1 {
		t.Fatalf("first snapshot found %d collisions, want 1", n)
	}
	if len(batch.seen) == 0 {
		t.Fatal("seen is empty after a finding")
	}
	if n := countCode(batch.Evaluate(tracks, nil), "SUSPECTED_COLLISION"); n != 0 {
		t.Fatalf("repeated snapshot re-emitted %d collisions", n)
	}

	// A day later the fleet holds other vessels only; the old entries go.
	later := []core.Fix{
		fix(0, 61, 22, withMMSI(230000003), withSOG(10), withCOG(90), withHDG(90)),
		fix(60, 61, 22.0065, withMMSI(230000003), withSOG(10), withCOG(90), withHDG(90)),
	}
	later = shiftFixes(later, seenRetention+time.Hour)
	batch.Evaluate(map[int64][]core.Fix{230000003: later}, nil)
	for key, at := range batch.seen {
		if at.Before(later[len(later)-1].EventTS.Add(-seenRetention)) {
			t.Fatalf("entry %+v from %v survived the retention", key, at)
		}
	}
	if len(batch.seen) != 0 {
		t.Fatalf("seen = %d entries a day later, want 0", len(batch.seen))
	}
}

func countCode(found []core.Anomaly, code string) int {
	n := 0
	for _, a := range found {
		if a.Code == code {
			n++
		}
	}
	return n
}

func shiftFixes(tr []core.Fix, d time.Duration) []core.Fix {
	out := append([]core.Fix(nil), tr...)
	for i := range out {
		out[i].EventTS = out[i].EventTS.Add(d)
	}
	return out
}
