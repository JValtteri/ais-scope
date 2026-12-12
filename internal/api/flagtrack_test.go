package api

import (
	"testing"
	"time"

	"ais-scope/internal/core"
)

var flagTrackT0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// straightTrack returns n fixes one minute apart moving east along a line,
// with a small sideways wobble below the simplification tolerance.
func straightTrack(n int) []core.Fix {
	fixes := make([]core.Fix, n)
	for i := range fixes {
		wobble := 0.002
		if i%2 == 1 {
			wobble = -0.002
		}
		fixes[i] = core.Fix{
			MMSI: 1, Lon: 20 + float64(i)*0.01, Lat: 60 + wobble,
			EventTS: flagTrackT0.Add(time.Duration(i) * time.Minute),
		}
	}
	return fixes
}

func TestSimplifyFlagTrackCollapsesStraightLine(t *testing.T) {
	fixes := straightTrack(600)
	got := simplifyFlagTrack(fixes, nil, flagTrackToleranceDeg)
	if len(got) != 2 {
		t.Fatalf("straight track kept %d of %d fixes, want only the endpoints", len(got), len(fixes))
	}
	if !got[0].EventTS.Equal(fixes[0].EventTS) || !got[1].EventTS.Equal(fixes[599].EventTS) {
		t.Fatalf("endpoints not kept: %v .. %v", got[0].EventTS, got[1].EventTS)
	}
}

func TestSimplifyFlagTrackKeepsVisibleCorners(t *testing.T) {
	fixes := straightTrack(300)
	// Turn north at fix 150: the rest of the track bends away by far more than
	// the tolerance, so the corner must survive.
	for i := 150; i < len(fixes); i++ {
		fixes[i].Lon = fixes[150].Lon
		fixes[i].Lat = 60 + float64(i-150)*0.01
	}
	got := simplifyFlagTrack(fixes, nil, flagTrackToleranceDeg)
	if len(got) > 10 {
		t.Fatalf("kept %d fixes for an L-shaped track", len(got))
	}
	for _, f := range fixes[1 : len(fixes)-1] {
		// Every dropped fix must lie within tolerance of the simplified line.
		if d := distanceToPolyline(f, got); d > flagTrackToleranceDeg+1e-9 {
			t.Fatalf("fix at %v is %.4f° from the simplified track", f.EventTS, d)
		}
	}
}

func TestSimplifyFlagTrackKeepsIncidentWindows(t *testing.T) {
	fixes := straightTrack(600) // 10 hours
	// A teleport-like anomalous fix in the middle, inside the incident.
	fixes[300].Lon, fixes[300].Lat = 25, 62
	anomaly := core.Anomaly{
		MMSI: 1, Code: "TELEPORT",
		StartedAt: fixes[300].EventTS, EndedAt: fixes[305].EventTS,
	}
	windows := incidentWindows([]core.Anomaly{anomaly}, flagIncidentWindow)
	got := simplifyFlagTrack(fixes, windows, flagTrackToleranceDeg)
	if len(got) >= len(fixes)/2 {
		t.Fatalf("kept %d of %d fixes; outside the window should be simplified", len(got), len(fixes))
	}

	kept := map[int64]bool{}
	for _, f := range got {
		kept[f.EventTS.UnixMilli()] = true
	}
	from := anomaly.StartedAt.Add(-flagIncidentWindow)
	to := anomaly.EndedAt.Add(flagIncidentWindow)
	for i, f := range fixes {
		inside := !f.EventTS.Before(from) && !f.EventTS.After(to)
		// The fix just before and after the window are kept too, so the
		// client's connecting segment is exact.
		edge := i+1 < len(fixes) && fixes[i+1].EventTS.Equal(from) ||
			i > 0 && fixes[i-1].EventTS.Equal(to)
		if (inside || edge) && !kept[f.EventTS.UnixMilli()] {
			t.Fatalf("fix %d at %v inside the incident window was dropped", i, f.EventTS)
		}
	}
	if !kept[fixes[300].EventTS.UnixMilli()] {
		t.Fatal("the anomalous fix itself was dropped")
	}
}

func TestIncidentWindowsMergeOverlaps(t *testing.T) {
	a := func(start, end int) core.Anomaly {
		return core.Anomaly{
			StartedAt: flagTrackT0.Add(time.Duration(start) * time.Minute),
			EndedAt:   flagTrackT0.Add(time.Duration(end) * time.Minute),
		}
	}
	got := incidentWindows([]core.Anomaly{a(500, 510), a(0, 10), a(30, 40), {}}, 30*time.Minute)
	if len(got) != 2 {
		t.Fatalf("windows = %+v, want two after merging the first pair", got)
	}
	if got[0].from != flagTrackT0.Add(-30*time.Minute).UnixMilli() ||
		got[0].to != flagTrackT0.Add(70*time.Minute).UnixMilli() {
		t.Fatalf("merged window = %+v", got[0])
	}
}

func distanceToPolyline(p core.Fix, line []core.Fix) float64 {
	best := -1.0
	for i := 1; i < len(line); i++ {
		if d := segmentDistance(p, line[i-1], line[i]); best < 0 || d < best {
			best = d
		}
	}
	return best
}
