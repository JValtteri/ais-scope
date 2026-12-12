package detector

import (
	"math/rand"
	"os"
	"testing"
)

const (
	testLandPath  = "../../web/data/baltic_land.geojson"
	testWaterPath = "../../web/data/inland_water.geojson"
)

func TestRasterMaskMatchesPolygons(t *testing.T) {
	square := PolygonMask{{{20, 60}, {21, 60}, {21, 61}, {20, 61}, {20, 60}}}
	lake := PolygonMask{{{20.4, 60.4}, {20.6, 60.4}, {20.6, 60.6}, {20.4, 60.6}, {20.4, 60.4}}}
	r := RasterLandMask(square, lake)
	cases := []struct {
		lat, lon float64
		want     bool
	}{
		{60.2, 20.2, true}, {60.5, 20.5, false}, {60.5, 21.5, false}, {59.5, 20.5, false}, {60.95, 20.95, true},
	}
	for _, c := range cases {
		if got := r.Contains(c.lat, c.lon); got != c.want {
			t.Errorf("Contains(%v, %v) = %v, want %v", c.lat, c.lon, got, c.want)
		}
	}
}

func TestBundledLandMask(t *testing.T) {
	if _, err := os.Stat(testLandPath); err != nil {
		t.Skip("bundled coastline not found")
	}
	mask, err := LoadLandMaskFiles(testLandPath, testWaterPath)
	if err != nil {
		t.Fatal(err)
	}
	if mask.Bytes() > 2<<20 {
		t.Fatalf("raster is %d bytes", mask.Bytes())
	}
	named := []struct {
		name     string
		lat, lon float64
		land     bool
	}{
		{"spoofing sink", 57.68, 32.53, true},
		{"eastern Gulf of Finland", 59.95, 26.6, false},
		{"Bothnian Sea", 61.5, 19.5, false},
		{"Helsinki inland", 60.4, 25.0, true},
		{"Lake Saimaa", 61.2, 28.3, false},
	}
	for _, c := range named {
		if got := mask.Contains(c.lat, c.lon); got != c.land {
			t.Errorf("%s (%v, %v): land = %v, want %v", c.name, c.lat, c.lon, got, c.land)
		}
	}
	// Away from the coast the raster agrees with the polygons.
	f, _ := os.Open(testLandPath)
	defer f.Close()
	poly, err := loadPolygons(f)
	if err != nil {
		t.Fatal(err)
	}
	rnd := rand.New(rand.NewSource(1))
	disagree, n := 0, 4000
	for i := 0; i < n; i++ {
		lat, lon := 53+rnd.Float64()*13, 9+rnd.Float64()*27
		if mask.Contains(lat, lon) != poly.Contains(lat, lon) {
			disagree++
		}
	}
	// Lakes and coastal cells differ; keep it a small fraction.
	if disagree > n/20 {
		t.Fatalf("raster disagrees with polygons at %d of %d points", disagree, n)
	}
}
