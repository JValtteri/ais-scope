package detector

import (
	"encoding/json"
	"fmt"
	"io"
	"math"

	"ais-scope/internal/core"
)

const (
	LandDetector = "land"
	LandVersion  = "land-v0.2"

	// landMaskVersion names the mask the evidence was judged against:
	// the bundled coarse map coastline minus its lakes (CoarseLandConfig).
	landMaskVersion = "baltic-coarse-v1"
)

// LandMask answers whether a geographic point is land. It is injected: the
// bundled coarse coastline is for rendering only and must not be treated as a
// validated detector mask.
type LandMask interface {
	Contains(lat, lon float64) bool
}

// Polygon is a closed ring in [lon, lat] order.
type Polygon [][2]float64

// Contains implements even-odd point-in-polygon testing.
func (p Polygon) Contains(lat, lon float64) bool {
	inside := false
	for i, j := 0, len(p)-1; i < len(p); j, i = i, i+1 {
		yi, xi := p[i][1], p[i][0]
		yj, xj := p[j][1], p[j][0]
		if (yi > lat) != (yj > lat) && lon < (xj-xi)*(lat-yi)/(yj-yi)+xi {
			inside = !inside
		}
	}
	return inside
}

// PolygonMask is a land mask made from one or more polygons.
type PolygonMask []Polygon

func (m PolygonMask) Contains(lat, lon float64) bool {
	for _, p := range m {
		if p.Contains(lat, lon) {
			return true
		}
	}
	return false
}

// LoadLandMask reads a GeoJSON FeatureCollection of Polygon or MultiPolygon
// geometries. Holes are ignored: the detector needs a coarse inland test, and
// treating a hole as land is safer than silently missing a crossing.
func LoadLandMask(r io.Reader) (LandMask, error) {
	var doc struct {
		Features []struct {
			Geometry struct {
				Type        string          `json:"type"`
				Coordinates json.RawMessage `json:"coordinates"`
			} `json:"geometry"`
		} `json:"features"`
	}
	if err := json.NewDecoder(r).Decode(&doc); err != nil {
		return nil, fmt.Errorf("decode land GeoJSON: %w", err)
	}
	mask := PolygonMask{}
	for _, feature := range doc.Features {
		switch feature.Geometry.Type {
		case "Polygon":
			var rings [][][]float64
			if err := json.Unmarshal(feature.Geometry.Coordinates, &rings); err != nil {
				return nil, fmt.Errorf("decode polygon: %w", err)
			}
			if len(rings) > 0 {
				mask = append(mask, ringToPolygon(rings[0]))
			}
		case "MultiPolygon":
			var polygons [][][][]float64
			if err := json.Unmarshal(feature.Geometry.Coordinates, &polygons); err != nil {
				return nil, fmt.Errorf("decode multipolygon: %w", err)
			}
			for _, rings := range polygons {
				if len(rings) > 0 {
					mask = append(mask, ringToPolygon(rings[0]))
				}
			}
		}
	}
	return mask, nil
}

func ringToPolygon(ring [][]float64) Polygon {
	out := make(Polygon, 0, len(ring))
	for _, point := range ring {
		if len(point) >= 2 {
			out = append(out, [2]float64{point[0], point[1]})
		}
	}
	return out
}

type LandConfig struct {
	SampleStepM    float64
	BufferM        float64
	MinInlandFixM  float64
	MinInlandFixes int
	MinInlandPathM float64
	MaxDepthM      float64
}

func DefaultLandConfig() LandConfig {
	return LandConfig{
		SampleStepM:    200,
		BufferM:        300,
		MinInlandFixM:  1000,
		MinInlandFixes: 3,
		MinInlandPathM: 2000,
		MaxDepthM:      10000,
	}
}

// CoarseLandConfig is the configuration for the bundled map coastline
// (web/data/baltic_land.geojson, about 4,400 vertices for the Baltic). That
// outline puts Helsinki South Harbour 600 m and Turku harbour 4.8 km inland
// and is off by more than 10 km along the Bothnian coast, so only a point at
// least 20 km from its sea counts as inland. The spoofing sink at 57.68 N
// 32.53 E is several hundred km inland (finding B6).
func CoarseLandConfig() LandConfig {
	return LandConfig{
		SampleStepM:    1000,
		BufferM:        20000,
		MinInlandFixM:  20000,
		MinInlandFixes: 3,
		MinInlandPathM: 20000,
		MaxDepthM:      30000,
	}
}

type Land struct {
	cfg  LandConfig
	mask LandMask
}

// NewLand accepts an optional mask. Without one the detector reports nothing;
// a validated coastline must be supplied before enabling it in production.
func NewLand(cfg LandConfig, mask ...LandMask) *Land {
	if cfg.SampleStepM <= 0 {
		cfg = DefaultLandConfig()
	}
	d := &Land{cfg: cfg}
	if len(mask) > 0 {
		d.mask = mask[0]
	}
	return d
}

func (d *Land) WithMask(mask LandMask) *Land { d.mask = mask; return d }

func (d *Land) Evaluate(fixes []core.Fix) []core.Anomaly {
	if d.mask == nil {
		return []core.Anomaly{}
	}
	tr := sortedFixes(fixes)
	if len(tr) == 0 {
		return []core.Anomaly{}
	}
	depths := make([]float64, len(tr))
	for i, f := range tr {
		depths[i] = inlandDepthM(d.mask, f.Lat, f.Lon, d.cfg.MaxDepthM)
	}
	out := []core.Anomaly{}
	covered := make([]bool, len(tr))
	for start := 0; start < len(tr); {
		if depths[start] < d.cfg.MinInlandFixM {
			start++
			continue
		}
		end := start
		for end+1 < len(tr) && depths[end+1] >= d.cfg.MinInlandFixM {
			end++
		}
		count := end - start + 1
		if count >= d.cfg.MinInlandFixes {
			maxDepth := 0.0
			for i := start; i <= end; i++ {
				covered[i] = true
				if depths[i] > maxDepth {
					maxDepth = depths[i]
				}
			}
			out = append(out, d.finding(tr[start], tr[end], "LAND_CROSSING", maxDepth, count, 0))
		}
		start = end + 1
	}

	// Path sampling catches a crossing that skips over sparse fixes.
	for i := 0; i+1 < len(tr); i++ {
		run, maxDepth := pathInlandRun(d.mask, tr[i], tr[i+1], d.cfg.SampleStepM, d.cfg.BufferM)
		if run < d.cfg.MinInlandPathM {
			continue
		}
		if covered[i] && covered[i+1] {
			continue
		}
		out = append(out, d.finding(tr[i], tr[i+1], "LAND_CROSSING", maxDepth, 0, run))
	}
	if len(out) > 0 {
		return out
	}

	// A single bad fix near land is an outlier, not a track crossing.
	for i, f := range tr {
		if depths[i] >= d.cfg.BufferM {
			evidence := map[string]any{
				"inland_distance_m": round(depths[i], 1),
				"fix_count":         1,
				"land_mask_version": landMaskVersion,
				"downgraded":        true,
			}
			out = append(out, makeAnomaly(f.MMSI, "POSITION_OUTLIER", LandVersion,
				f.EventTS, f.EventTS, 0.25, 0.5,
				"Single position on land; treating as a position outlier", evidence))
		}
	}
	return out
}

func (d *Land) finding(first, last core.Fix, code string, maxDepth float64, fixCount int, sampledM float64) core.Anomaly {
	severity := 0.5 + 0.4*clamp(maxDepth/10000, 0, 1)
	confidence := 0.5
	accurate := first.PosAccuracy && last.PosAccuracy
	if accurate {
		confidence = 0.7
	}
	if first.Source != "" && first.Source == last.Source {
		confidence = 0.5
	}
	evidence := map[string]any{
		"inland_distance_km": round(maxDepth/1000, 2),
		"fix_count":          fixCount,
		"sampled_inland_m":   round(sampledM, 1),
		"start_lat":          first.Lat,
		"start_lon":          first.Lon,
		"end_lat":            last.Lat,
		"end_lon":            last.Lon,
		"land_mask_version":  landMaskVersion,
	}
	anchorEvidence(evidence, first.Lat, first.Lon, last.Lat, last.Lon)
	summary := fmt.Sprintf("Track passes %.1f km inland on a sampled path", maxDepth/1000)
	return makeAnomaly(last.MMSI, code, LandVersion, first.EventTS, last.EventTS,
		severity, confidence, summary, evidence)
}

// inlandDepthM approximates the distance from a point to open water by
// searching eight directions. It is deliberately conservative: a point is
// only counted as inland if it is surrounded by land.
func inlandDepthM(mask LandMask, lat, lon, maxM float64) float64 {
	if !mask.Contains(lat, lon) {
		return 0
	}
	best := maxM
	for direction := 0; direction < 8; direction++ {
		bearing := float64(direction) * 45
		for distance := 100.0; distance <= maxM; distance += 100 {
			testLat, testLon := destination(lat, lon, bearing, distance)
			if !mask.Contains(testLat, testLon) {
				if distance < best {
					best = distance
				}
				break
			}
		}
	}
	return best
}

func pathInlandRun(mask LandMask, a, b core.Fix, stepM, bufferM float64) (float64, float64) {
	distanceM := core.DistanceM(a.Lat, a.Lon, b.Lat, b.Lon)
	if distanceM <= 0 {
		return 0, 0
	}
	steps := int(math.Ceil(distanceM / stepM))
	if steps < 1 {
		steps = 1
	}
	stepDistance := distanceM / float64(steps)
	run, longest, maxDepth := 0.0, 0.0, 0.0
	for i := 0; i <= steps; i++ {
		fraction := float64(i) / float64(steps)
		lat := a.Lat + (b.Lat-a.Lat)*fraction
		lon := a.Lon + core.Wrap180(b.Lon-a.Lon)*fraction
		depth := inlandDepthM(mask, lat, lon, maxMForBuffer(bufferM))
		if depth >= bufferM {
			run += stepDistance
			longest = math.Max(longest, run)
			maxDepth = math.Max(maxDepth, depth)
		} else {
			run = 0
		}
	}
	return longest, maxDepth
}

func maxMForBuffer(bufferM float64) float64 {
	if bufferM <= 0 {
		return 2000
	}
	if bufferM >= 2000 {
		// The coarse mask's buffer is itself the depth that matters.
		return bufferM
	}
	return math.Max(2000, 10*bufferM)
}
