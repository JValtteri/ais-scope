package detector

import (
	"os"
	"strings"
	"testing"
	"time"
)

const testCoveragePath = "../../web/data/coverage.geojson"

// Two cells side by side at 60.00-60.05 N, 25.0-25.2 E, and one detached
// cell at 60.10-60.15 N, 25.1-25.2 E.
const coverageFixture = `{"type":"FeatureCollection","features":[
 {"type":"Feature","properties":{"kind":"coverage","cell_lat_deg":0.05,"cell_lon_deg":0.1},
  "geometry":{"type":"Polygon","coordinates":[[[25.0,60.0],[25.2,60.0],[25.2,60.05],[25.0,60.05],[25.0,60.0]]]}},
 {"type":"Feature","properties":{"kind":"coverage","cell_lat_deg":0.05,"cell_lon_deg":0.1},
  "geometry":{"type":"Polygon","coordinates":[[[25.1,60.1],[25.2,60.1],[25.2,60.15],[25.1,60.15],[25.1,60.1]]]}}
]}`

func TestCoverageMaskLookup(t *testing.T) {
	mask, err := LoadCoverageMask(strings.NewReader(coverageFixture))
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name     string
		lat, lon float64
		want     bool
	}{
		{"first cell", 60.01, 25.01, true},
		{"second cell", 60.04, 25.19, true},
		{"detached cell", 60.12, 25.15, true},
		{"between rows", 60.07, 25.15, false},
		{"left of detached cell", 60.12, 25.05, false},
		{"east of the mask", 60.02, 25.3, false},
		{"south of the mask", 59.9, 25.1, false},
	}
	fn := mask.Func()
	for _, c := range cases {
		if got := mask.Covered(c.lat, c.lon); got != c.want {
			t.Errorf("%s: Covered(%v, %v) = %v, want %v", c.name, c.lat, c.lon, got, c.want)
		}
		if got := fn(c.lat, c.lon, time.Time{}); got != c.want {
			t.Errorf("%s: Func()(%v, %v) = %v, want %v", c.name, c.lat, c.lon, got, c.want)
		}
	}
}

func TestNilCoverageMaskMeansNoMask(t *testing.T) {
	var mask *CoverageMask
	if mask.Func() != nil {
		t.Fatal("nil mask must give a nil CoverageFunc (DarkGap then treats every path as covered)")
	}
	if mask.Covered(60, 25) {
		t.Fatal("nil mask covers nothing")
	}
}

func TestCoverageMaskNeedsCellSize(t *testing.T) {
	doc := strings.ReplaceAll(coverageFixture, `"cell_lat_deg":0.05,`, "")
	if _, err := LoadCoverageMask(strings.NewReader(doc)); err == nil {
		t.Fatal("want an error when a feature lacks the cell size")
	}
}

func TestBundledCoverageMask(t *testing.T) {
	if _, err := os.Stat(testCoveragePath); err != nil {
		t.Fatal("web/data/coverage.geojson missing: run scripts/analysis/coverage-mask.py")
	}
	mask, err := LoadCoverageMaskFile(testCoveragePath)
	if err != nil {
		t.Fatal(err)
	}
	if mask.Bytes() > 64<<10 {
		t.Fatalf("coverage raster is %d bytes", mask.Bytes())
	}
	named := []struct {
		name     string
		lat, lon float64
		covered  bool
	}{
		{"Helsinki approach", 60.12, 24.97, true},
		{"Gulf of Finland lane off Porvoo", 59.97, 25.95, true},
		{"spoofing sink (inland Russia)", 57.68, 32.53, false},
		{"southern Baltic, off Gdansk", 54.8, 18.9, false},
		{"Bay of Biscay", 45.5, -4.0, false},
	}
	for _, c := range named {
		if got := mask.Covered(c.lat, c.lon); got != c.covered {
			t.Errorf("%s (%v, %v): covered = %v, want %v", c.name, c.lat, c.lon, got, c.covered)
		}
	}
}
