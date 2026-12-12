package detector

import (
	"math"
	"testing"
	"time"

	"ais-scope/internal/core"
)

// stopTrack is one fix a minute at 59 N, 21 E (open water): cruiseMin at
// cruise kn, a linear slow-down to stopKn over dropMin, then stoppedMin at
// stopKn. nav and heading are applied to the stopped part; swing turns the
// heading by that many degrees over the first 10 stopped minutes.
func stopTrack(cruise, stopKn float64, cruiseMin, dropMin, stoppedMin int, nav *int, swing float64) []core.Fix {
	out := []core.Fix{}
	lon := 21.0
	minute := 0
	add := func(sog, hdg float64, status *int) {
		f := fix(float64(minute)*60, 59, lon, withSOG(sog), withCOG(90), withHDG(hdg))
		f.NavStatus = core.Ptr(0)
		if status != nil {
			f.NavStatus = core.Ptr(*status)
		}
		out = append(out, f)
		lon += sog * 0.514444 * 60 / 111320 / math.Cos(59*math.Pi/180)
		minute++
	}
	for i := 0; i < cruiseMin; i++ {
		add(cruise, 90, nil)
	}
	for i := 1; i <= dropMin; i++ {
		add(cruise+(stopKn-cruise)*float64(i)/float64(dropMin), 90, nil)
	}
	for i := 0; i < stoppedMin; i++ {
		hdg := 90 + swing*math.Min(1, float64(i)/10)
		add(stopKn, math.Mod(hdg, 360), nav)
	}
	return out
}

func cargo120() VesselClass { return VesselClass{ShipType: core.Ptr(70), LengthM: 120} }

func TestAnchorDropWithNavStatus(t *testing.T) {
	tr := stopTrack(10, 0.5, 30, 4, 20, core.Ptr(1), 0)
	a := wantCode(t, NewAnchorDrop(DefaultAnchorDropConfig()).WithHarbour(NoHarbours).EvaluateClass(tr, cargo120()), AnchorDropCode)
	ev := evidence(t, a)
	if ev["nav_status_anchor"] != true || ev["corroboration"] != "nav_status" {
		t.Fatalf("evidence = %v", ev)
	}
	if r := ev["decel_ratio"].(float64); r < 0.6 || r > 1.2 {
		t.Fatalf("decel ratio = %v, want ~0.8 (9.5 kn in 4 min for a 120 m ship)", r)
	}
}

func TestAnchorDropWithHeadingSwingOnly(t *testing.T) {
	tr := stopTrack(10, 0.5, 30, 4, 25, nil, 90)
	a := wantCode(t, NewAnchorDrop(DefaultAnchorDropConfig()).WithHarbour(NoHarbours).EvaluateClass(tr, cargo120()), AnchorDropCode)
	if ev := evidence(t, a); ev["corroboration"] != "heading_swing" {
		t.Fatalf("evidence = %v", ev)
	}
}

func TestAnchorDropNeedsCorroboration(t *testing.T) {
	tr := stopTrack(10, 0.5, 30, 4, 40, nil, 0)
	if dets := NewAnchorDrop(DefaultAnchorDropConfig()).WithHarbour(NoHarbours).EvaluateClass(tr, cargo120()); len(dets) != 0 {
		t.Fatalf("uncorroborated stop produced %v", codes(dets))
	}
}

func TestGradualStopIsNotAnchorDrop(t *testing.T) {
	// 11 kn to a stop over 25 min: an ordinary anchorage arrival.
	tr := stopTrack(11, 0.5, 30, 25, 20, core.Ptr(1), 90)
	if dets := NewAnchorDrop(DefaultAnchorDropConfig()).WithHarbour(NoHarbours).EvaluateClass(tr, cargo120()); len(dets) != 0 {
		t.Fatalf("gradual stop produced %v", codes(dets))
	}
}

func TestAnchorDropScalesWithLength(t *testing.T) {
	// 8 kn to a stop in 8 min (1 kn/min) is 23% of a 70 m ship's ability
	// but 61% of a 200 m ship's.
	tr := stopTrack(8.5, 0.5, 30, 8, 20, core.Ptr(1), 0)
	d := NewAnchorDrop(DefaultAnchorDropConfig()).WithHarbour(NoHarbours)
	if dets := d.EvaluateClass(tr, VesselClass{LengthM: 70}); len(dets) != 0 {
		t.Fatalf("small ship produced %v", codes(dets))
	}
	wantCode(t, d.EvaluateClass(tr, VesselClass{LengthM: 200}), AnchorDropCode)
}

func TestAnchorDropNearHarbourIsSuppressed(t *testing.T) {
	tr := stopTrack(10, 0.5, 30, 4, 20, core.Ptr(1), 0)
	near := NewAnchorDrop(DefaultAnchorDropConfig()).WithHarbour(func(lat, lon float64, _ time.Time) float64 { return 2000 })
	if dets := near.EvaluateClass(tr, cargo120()); len(dets) != 0 {
		t.Fatalf("harbour stop produced %v", codes(dets))
	}
}

// Live, the detector runs on every prefix of the track. The finding must end
// on exactly one of those prefixes' newest fix, so it is emitted once.
func TestAnchorDropIsDecidedOnceLive(t *testing.T) {
	tr := stopTrack(10, 0.5, 30, 4, 30, core.Ptr(1), 90)
	d := NewAnchorDrop(DefaultAnchorDropConfig()).WithHarbour(NoHarbours)
	emitted := 0
	for n := 1; n <= len(tr); n++ {
		for _, a := range d.EvaluateClass(tr[:n], cargo120()) {
			if a.EndedAt.Equal(tr[n-1].EventTS) {
				emitted++
			}
		}
	}
	if emitted != 1 {
		t.Fatalf("emitted %d times live, want 1", emitted)
	}
	full := d.EvaluateClass(tr, cargo120())
	if len(full) != 1 {
		t.Fatalf("full track produced %v", codes(full))
	}
}
