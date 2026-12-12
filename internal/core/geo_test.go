package core_test

import (
	"math"
	"testing"

	"ais-scope/internal/core"
)

func TestDistanceM(t *testing.T) {
	t.Parallel()
	// Helsinki -> Tallinn is roughly 80 km.
	got := core.DistanceM(60.1699, 24.9384, 59.4370, 24.7536)
	if got < 75000 || got > 85000 {
		t.Fatalf("Helsinki-Tallinn distance = %.0f m, want ~80 km", got)
	}
	if core.DistanceM(60, 24, 60, 24) != 0 {
		t.Fatal("identical points must have zero distance")
	}
}

func TestBearingDeg(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		from [2]float64 // lat, lon
		to   [2]float64
		want float64
	}{
		{"north", [2]float64{60, 24}, [2]float64{61, 24}, 0},
		{"east", [2]float64{0, 10}, [2]float64{0, 11}, 90},
		{"south", [2]float64{60, 24}, [2]float64{59, 24}, 180},
		{"west", [2]float64{0, 10}, [2]float64{0, 9}, 270},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := core.BearingDeg(tc.from[0], tc.from[1], tc.to[0], tc.to[1])
			if math.Abs(core.Wrap180(got-tc.want)) > 0.01 {
				t.Fatalf("bearing = %.2f, want %.2f", got, tc.want)
			}
		})
	}
}

func TestValidMMSI(t *testing.T) {
	t.Parallel()
	for _, mmsi := range []int64{0, 99999999, 1000000000, 111111111, 999999999} {
		if core.ValidMMSI(mmsi) {
			t.Errorf("MMSI %d must be rejected", mmsi)
		}
	}
	if !core.ValidMMSI(230123456) {
		t.Error("normal Finnish MMSI must be accepted")
	}
}

func TestBBoxValid(t *testing.T) {
	t.Parallel()
	if !(core.BBox{MinLon: 8.5, MinLat: 52.5, MaxLon: 31, MaxLat: 66.5}).Valid() {
		t.Fatal("Baltic bbox should be valid")
	}
	for _, bbox := range []core.BBox{
		{MinLon: 31, MinLat: 52, MaxLon: 8, MaxLat: 66},
		{MinLon: -200, MinLat: 0, MaxLon: 10, MaxLat: 10},
	} {
		if bbox.Valid() {
			t.Errorf("invalid bbox %+v was accepted", bbox)
		}
	}
}

func TestMetresPerSecInvertsKnots(t *testing.T) {
	if got := core.MetresPerSec(1); math.Abs(got-0.514444) > 1e-5 {
		t.Fatalf("core.MetresPerSec(1) = %v, want 0.514444", got)
	}
	for _, kn := range []float64{0, 3.5, 12, 50} {
		if got := core.Knots(core.MetresPerSec(kn)); math.Abs(got-kn) > 1e-9 {
			t.Fatalf("core.Knots(core.MetresPerSec(%v)) = %v", kn, got)
		}
	}
}
