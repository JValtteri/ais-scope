package detector

import (
	"testing"
	"time"

	"ais-scope/internal/core"
)

// crabTrack is an eastbound track at 10 kn whose heading is offset from the
// course by offsetDeg, one fix a minute for the given minutes.
func crabTrack(minutes int, startS float64, lon, offsetDeg float64) []core.Fix {
	return trackMovingEast(minutes, 60, startS, 59.5, lon, 10, 90, withHDG(90-offsetDeg))
}

func hasCode(found []core.Anomaly, code string) bool {
	for _, a := range found {
		if a.Code == code {
			return true
		}
	}
	return false
}

// TestSideslipBaselineSuppressesConstantOffset covers finding A4: a live
// window is shorter than ConstantBiasDuration, so the vessel's long heading
// statistic must recognise a misaligned compass.
func TestSideslipBaselineSuppressesConstantOffset(t *testing.T) {
	d := NewSideslip(DefaultSideslipConfig())
	history := crabTrack(8*60, 0, 20, 35)
	stats := &HeadingStats{}
	for _, f := range history {
		stats.Add(f)
	}
	at := history[len(history)-1].EventTS
	base := stats.Baseline(at)
	if base.Covered < 6*time.Hour || base.StdDeg > 1 || base.MeanDeg < 34 || base.MeanDeg > 36 {
		t.Fatalf("baseline = %+v", base)
	}
	window := history[len(history)-LiveWindowFixes:]
	if found := d.EvaluateWithBaseline(window, base); hasCode(found, "SIDESLIP") {
		t.Fatalf("constant 35° offset flagged: %v", codes(found))
	}

	// With the offset known, the same vessel is flagged when its heading
	// swings a further 35° off its course: 20 min normal (35°), 30 min at
	// 70°, 20 min normal. Without the baseline the vessel never shows a
	// normal heading, so the drag has no onset.
	end := history[len(history)-1]
	drag := crabTrack(30, end.EventTS.Sub(t0).Seconds()+60, end.Lon+0.0093, 70)
	tail := crabTrack(20, drag[len(drag)-1].EventTS.Sub(t0).Seconds()+60, drag[len(drag)-1].Lon+0.0093, 35)
	window = append(append(append([]core.Fix{}, history[len(history)-60:]...), drag...), tail...)
	if found := d.EvaluateWithBaseline(window, HeadingBaseline{}); hasCode(found, "SIDESLIP") {
		t.Fatalf("drag without a baseline or onset flagged: %v", codes(found))
	}
	found := d.EvaluateWithBaseline(window, base)
	a := wantCode(t, found, "SIDESLIP")
	if got := evidence(t, a)["baseline_offset_deg"]; got == nil {
		t.Fatalf("finding does not record the baseline: %v", evidence(t, a))
	}
	if len(found) != 1 {
		t.Fatalf("one drag gave %v", codes(found))
	}
}

func TestHeadingStatsDownsamplesAndForgets(t *testing.T) {
	stats := &HeadingStats{}
	for _, f := range crabTrack(60, 0, 20, 10) {
		stats.Add(f)
	}
	end := t0.Add(time.Hour)
	if b := stats.Baseline(end); b.Samples != 12 {
		t.Fatalf("one hour at one fix a minute gave %d samples, want 12 (one per 5 min)", b.Samples)
	}
	if b := stats.Baseline(end.Add(25 * time.Hour)); b.Samples != 0 {
		t.Fatalf("samples older than 24 h still counted: %+v", b)
	}
}

func TestPairCandidatesMarksOnlyCloseVessels(t *testing.T) {
	now := t0.Add(2 * time.Hour)
	pos := map[int64][2]float64{
		1: {59.5, 20.0},
		2: {59.5, 20.004}, // ~230 m east of 1
		3: {59.9, 21.0},   // tens of km away
	}
	asOf := func(mmsi int64, at time.Time) (float64, float64, time.Time, bool) {
		p := pos[mmsi]
		return p[0], p[1], at, true
	}
	got := PairCandidates(now, []int64{1, 2, 3}, asOf)
	if !got[1] || !got[2] || got[3] {
		t.Fatalf("candidates = %v, want 1 and 2", got)
	}
}
