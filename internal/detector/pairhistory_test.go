package detector

import (
	"testing"
	"time"

	"ais-scope/internal/core"
)

// sparseTail appends fixes every 10 min (the stored spacing) for dur after
// the track's last fix, moving at the given longitude step per fix.
func sparseTail(tr []core.Fix, dur time.Duration, lonStep float64) []core.Fix {
	last := tr[len(tr)-1]
	out := append([]core.Fix(nil), tr...)
	for at := 10 * time.Minute; at <= dur; at += 10 * time.Minute {
		f := last
		f.EventTS = last.EventTS.Add(at)
		f.Lon = last.Lon + lonStep*at.Minutes()/10
		out = append(out, f)
	}
	return out
}

// A7: a collision early in a long history is invisible to a window anchored
// at the newest fix, but whole-history evaluation finds it once.
func TestCollisionHistoryFindsEarlyEvent(t *testing.T) {
	a, b := closePair()
	a = sparseTail(a, 3*time.Hour, 0.0005)
	b = sparseTail(b, 3*time.Hour, -0.05)
	tracks := map[int64][]core.Fix{a[0].MMSI: a, b[0].MMSI: b}

	if n := countCode(NewDefaultBatch().Evaluate(tracks, nil), "SUSPECTED_COLLISION"); n != 0 {
		t.Fatalf("live batch over the newest window found %d collisions, want 0", n)
	}
	batch := NewDefaultBatch()
	batch.History = true
	found := batch.Evaluate(tracks, nil)
	if n := countCode(found, "SUSPECTED_COLLISION"); n != 1 {
		t.Fatalf("history batch found %d collisions, want 1: %v", n, codes(found))
	}
	got := wantCode(t, found, "SUSPECTED_COLLISION")
	if got.StartedAt.After(t0.Add(2*time.Minute)) || got.MMSI != 230000001 || got.RelatedMMSI != 230000002 {
		t.Fatalf("collision = %+v, want the CPA in the first two minutes", got)
	}
}

func TestCollisionHistoryFindsEveryCloseApproach(t *testing.T) {
	a, b := closePair()
	a2, b2 := shiftFixes(a, 5*time.Hour), shiftFixes(b, 5*time.Hour)
	a = append(sparseTail(a, 4*time.Hour, 0.0005), a2...)
	b = append(sparseTail(b, 4*time.Hour, -0.05), b2...)
	found := NewSuspectedCollision(DefaultCollisionConfig()).EvaluateHistory(
		map[int64][]core.Fix{a[0].MMSI: a, b[0].MMSI: b}, nil)
	if len(found) != 2 {
		t.Fatalf("found %d collisions, want one per close approach: %+v", len(found), found)
	}
	if gap := found[1].StartedAt.Sub(found[0].StartedAt); gap < 4*time.Hour {
		t.Fatalf("collisions %v apart, want the two separate approaches", gap)
	}
}

// encounterHistory is one encounter followed by hours of stored-spacing fixes
// with the ships far apart.
func encounterHistory(tail time.Duration) ([]core.Fix, []core.Fix) {
	a, b := encounterTracks(20, 60, 2)
	return sparseTail(a, tail, 0.0005), sparseTail(b, tail, 0.05)
}

func TestEncounterHistoryFindsEarlyEncounter(t *testing.T) {
	a, b := encounterHistory(3 * time.Hour)
	tracks := map[int64][]core.Fix{230000001: a, 230000002: b}
	if n := countCode(NewDefaultBatch().Evaluate(tracks, nil), EncounterCode); n != 0 {
		t.Fatalf("live batch over the newest 2 h found %d encounters, want 0", n)
	}
	batch := NewDefaultBatch()
	batch.History = true
	found := batch.Evaluate(tracks, nil)
	if n := countCode(found, EncounterCode); n != 1 {
		t.Fatalf("history batch found %d encounters, want 1: %v", n, codes(found))
	}
	got := wantCode(t, found, EncounterCode)
	// The finding ends when separation is complete, not at the end of the
	// history three hours later.
	if got.EndedAt.After(t0.Add(2 * time.Hour)) {
		t.Fatalf("encounter ended at %v, want it to end with the separation", got.EndedAt.Sub(t0))
	}
}

func TestEncounterHistoryFindsEveryEncounter(t *testing.T) {
	a, b := encounterHistory(3 * time.Hour)
	a2, b2 := encounterTracks(20, 60, 2)
	a = append(a, shiftFixes(a2, 6*time.Hour)...)
	b = append(b, shiftFixes(b2, 6*time.Hour)...)
	found := NewEncounter(DefaultEncounterConfig()).EvaluateHistory(
		map[int64][]core.Fix{230000001: a, 230000002: b}, nil, NoPort, NoHarbours, nil)
	if len(found) != 2 {
		t.Fatalf("found %d encounters, want 2: %+v", len(found), found)
	}
}

// Skipping gaps must keep exactly the usable samples of the full resampling,
// in order, with a break wherever the full resampling had unusable ones.
func TestEncounterSamplesSkipGapsCollapsesUnusableRuns(t *testing.T) {
	a, b := encounterHistory(3 * time.Hour)
	cfg := DefaultEncounterConfig()
	collapse := func(in []encounterSample) []encounterSample {
		out := []encounterSample{}
		for i, s := range in {
			if !s.ok && i > 0 && !in[i-1].ok {
				continue
			}
			out = append(out, s)
		}
		return out
	}
	full := encounterSamples(a, b, cfg, false)
	skipped := encounterSamples(a, b, cfg, true)
	want := collapse(full)
	if len(skipped) >= len(full) {
		t.Fatalf("no samples skipped over a sparse history")
	}
	skipped = collapse(skipped)
	if len(skipped) != len(want) {
		t.Fatalf("skipped %d samples, want %d (full %d)", len(skipped), len(want), len(full))
	}
	for i := range want {
		if !skipped[i].at.Equal(want[i].at) || skipped[i].ok != want[i].ok {
			t.Fatalf("sample %d = %+v, want %+v", i, skipped[i], want[i])
		}
	}
}

func TestCloseSpansBoundsCommonTimeDistance(t *testing.T) {
	a, b := closePair()
	if spans := closeSpans(a, b, time.Minute, 100); len(spans) == 0 {
		t.Fatal("close pair has no close span")
	}
	far := shiftFixes(b, 0)
	for i := range far {
		far[i].Lat += 0.1 // about 11 km north
	}
	if spans := closeSpans(a, far, time.Minute, 100); len(spans) != 0 {
		t.Fatalf("pair 11 km apart has close spans %v", spans)
	}
	// Segments longer than the interpolation limit are never close.
	if spans := closeSpans(a, b, 30*time.Second, 100); len(spans) != 0 {
		t.Fatalf("spans over gaps beyond the limit: %v", spans)
	}
}
