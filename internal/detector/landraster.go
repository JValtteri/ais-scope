package detector

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
)

// RasterMask is a land mask rasterised onto a fixed lat/lon grid (finding B6
// in docs/plans/detect-rule-tuning.md). PolygonMask.Contains walks every
// vertex of the coastline; the land and interference rules call it for many
// points per fix, which a Pi cannot afford. The raster answers in O(1) and
// costs one bit per cell: about 1 MB for the bundled Baltic coastline at
// RasterCellDeg (about 550 m).
type RasterMask struct {
	minLat, minLon float64
	dLat, dLon     float64
	rows, cols     int
	bits           []uint64
}

// RasterCellDeg is the raster's latitude step. The longitude step is twice
// it, which is about square at 60 N.
const RasterCellDeg = 0.005

// RasterLandMask rasterises land minus water. Both are PolygonMasks (water
// may be nil). A cell is land when its centre is inside a land polygon and
// not inside a water polygon.
func RasterLandMask(land, water PolygonMask) *RasterMask {
	return rasterPolygons(land, water, RasterCellDeg, 2*RasterCellDeg)
}

// rasterPolygons rasterises fill minus cut (cut may be nil) onto a grid of
// dLat x dLon cells whose origin is the south-west corner of land's bounding
// box.
func rasterPolygons(land, water PolygonMask, dLat, dLon float64) *RasterMask {
	minLat, minLon := math.Inf(1), math.Inf(1)
	maxLat, maxLon := math.Inf(-1), math.Inf(-1)
	for _, p := range land {
		for _, pt := range p {
			minLon, maxLon = math.Min(minLon, pt[0]), math.Max(maxLon, pt[0])
			minLat, maxLat = math.Min(minLat, pt[1]), math.Max(maxLat, pt[1])
		}
	}
	r := &RasterMask{dLat: dLat, dLon: dLon}
	if math.IsInf(minLat, 1) {
		return r
	}
	r.minLat, r.minLon = minLat, minLon
	r.rows = int(math.Ceil((maxLat-minLat)/r.dLat)) + 1
	r.cols = int(math.Ceil((maxLon-minLon)/r.dLon)) + 1
	r.bits = make([]uint64, (r.rows*r.cols+63)/64)
	waterBits := make([]uint64, len(r.bits))
	r.fill(land, r.bits)
	r.fill(water, waterBits)
	for i := range r.bits {
		r.bits[i] &^= waterBits[i]
	}
	return r
}

// fill sets the cells whose centres lie inside any polygon, by even-odd
// scanlines per polygon.
func (r *RasterMask) fill(polygons PolygonMask, bits []uint64) {
	xs := []float64{}
	for _, p := range polygons {
		if len(p) < 3 {
			continue
		}
		pMin, pMax := math.Inf(1), math.Inf(-1)
		for _, pt := range p {
			pMin, pMax = math.Min(pMin, pt[1]), math.Max(pMax, pt[1])
		}
		r0 := int(math.Floor((pMin - r.minLat) / r.dLat))
		r1 := int(math.Ceil((pMax - r.minLat) / r.dLat))
		for row := max(r0, 0); row <= r1 && row < r.rows; row++ {
			lat := r.minLat + (float64(row)+0.5)*r.dLat
			xs = xs[:0]
			for i, j := 0, len(p)-1; i < len(p); j, i = i, i+1 {
				yi, xi := p[i][1], p[i][0]
				yj, xj := p[j][1], p[j][0]
				if (yi > lat) != (yj > lat) {
					xs = append(xs, (xj-xi)*(lat-yi)/(yj-yi)+xi)
				}
			}
			sort.Float64s(xs)
			for k := 0; k+1 < len(xs); k += 2 {
				// Cells whose centre lies in [xs[k], xs[k+1]).
				c0 := int(math.Ceil((xs[k]-r.minLon)/r.dLon - 0.5))
				c1 := int(math.Ceil((xs[k+1]-r.minLon)/r.dLon-0.5)) - 1
				for col := max(c0, 0); col <= c1 && col < r.cols; col++ {
					idx := row*r.cols + col
					bits[idx/64] |= 1 << (idx % 64)
				}
			}
		}
	}
}

// Contains implements LandMask. Points outside the raster are water.
func (r *RasterMask) Contains(lat, lon float64) bool {
	if r == nil || r.rows == 0 {
		return false
	}
	row := int(math.Floor((lat - r.minLat) / r.dLat))
	col := int(math.Floor((lon - r.minLon) / r.dLon))
	if row < 0 || col < 0 || row >= r.rows || col >= r.cols {
		return false
	}
	idx := row*r.cols + col
	return r.bits[idx/64]&(1<<(idx%64)) != 0
}

// Bytes is the raster's heap footprint.
func (r *RasterMask) Bytes() int { return len(r.bits) * 8 }

// loadPolygons reads the Polygon and MultiPolygon outer rings of a GeoJSON
// FeatureCollection; line features (rivers) are skipped. It also accepts the
// bundled inland-water file's Polygons, which are a bare ring without the
// GeoJSON ring list around it.
func loadPolygons(rd io.Reader) (PolygonMask, error) {
	var doc struct {
		Features []struct {
			Geometry struct {
				Type        string          `json:"type"`
				Coordinates json.RawMessage `json:"coordinates"`
			} `json:"geometry"`
		} `json:"features"`
	}
	if err := json.NewDecoder(rd).Decode(&doc); err != nil {
		return nil, fmt.Errorf("decode GeoJSON: %w", err)
	}
	mask := PolygonMask{}
	polygon := func(raw json.RawMessage) error {
		var rings [][][]float64
		if err := json.Unmarshal(raw, &rings); err == nil {
			if len(rings) > 0 {
				mask = append(mask, ringToPolygon(rings[0]))
			}
			return nil
		}
		var ring [][]float64
		if err := json.Unmarshal(raw, &ring); err != nil {
			return fmt.Errorf("decode polygon: %w", err)
		}
		mask = append(mask, ringToPolygon(ring))
		return nil
	}
	for _, feature := range doc.Features {
		switch feature.Geometry.Type {
		case "Polygon":
			if err := polygon(feature.Geometry.Coordinates); err != nil {
				return nil, err
			}
		case "MultiPolygon":
			var polygons []json.RawMessage
			if err := json.Unmarshal(feature.Geometry.Coordinates, &polygons); err != nil {
				return nil, fmt.Errorf("decode multipolygon: %w", err)
			}
			for _, p := range polygons {
				if err := polygon(p); err != nil {
					return nil, err
				}
			}
		}
	}
	return mask, nil
}

// LoadLandMaskFiles builds the detector land mask from the bundled map data:
// landPath is the coastline (web/data/baltic_land.geojson), waterPath the
// lakes cut out of it (web/data/inland_water.geojson, optional: "" skips it).
// The coastline is coarse (about 4,400 vertices for the Baltic), so the land
// rules only trust points well inland.
func LoadLandMaskFiles(landPath, waterPath string) (*RasterMask, error) {
	land, err := readPolygons(landPath)
	if err != nil {
		return nil, err
	}
	var water PolygonMask
	if waterPath != "" {
		if water, err = readPolygons(waterPath); err != nil {
			return nil, err
		}
	}
	return RasterLandMask(land, water), nil
}

func readPolygons(path string) (PolygonMask, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	mask, err := loadPolygons(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return mask, nil
}
