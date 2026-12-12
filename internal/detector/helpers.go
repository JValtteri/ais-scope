package detector

import (
	"encoding/json"
	"math"
	"sort"
	"time"

	"ais-scope/internal/core"
)

// CoverageFunc reports whether AIS reception covered a position at a time.
// Detectors use it to suppress results that can be explained by a coverage
// gap; it is injected so the detector itself stays pure.
type CoverageFunc func(lat, lon float64, at time.Time) bool

// PortFunc reports whether a position is inside a port, anchorage, lock, or
// canal where unusual motion is expected.
type PortFunc func(lat, lon float64, at time.Time) bool

// Covered and Uncovered are the usual coverage functions for tests and for
// deployments without a coverage map.
func Covered(lat, lon float64, at time.Time) bool { return true }

// Uncovered reports no AIS coverage anywhere.
func Uncovered(lat, lon float64, at time.Time) bool { return false }

// NoPort reports no port, anchorage, or lock nearby.
func NoPort(lat, lon float64, at time.Time) bool { return false }

// InPort reports every position as a port area.
func InPort(lat, lon float64, at time.Time) bool { return true }

func coveredBy(fn CoverageFunc, f core.Fix) bool {
	if fn == nil {
		return true
	}
	return fn(f.Lat, f.Lon, f.EventTS)
}

func portAt(fn PortFunc, f core.Fix) bool {
	if fn == nil {
		return false
	}
	return fn(f.Lat, f.Lon, f.EventTS)
}

// sortedFixes returns a copy ordered by observation time. Detectors never
// mutate the track handed to them.
func sortedFixes(fixes []core.Fix) []core.Fix {
	out := append([]core.Fix(nil), fixes...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].EventTS.Before(out[j].EventTS) })
	return out
}

func sogValue(f core.Fix) (float64, bool) {
	if f.SOG == nil || *f.SOG < 0 || *f.SOG > 100 {
		return 0, false
	}
	return *f.SOG, true
}

func cogValue(f core.Fix) (float64, bool) {
	if f.COG == nil || *f.COG < 0 || *f.COG >= 360 {
		return 0, false
	}
	return *f.COG, true
}

func headingValue(f core.Fix) (float64, bool) {
	if f.Heading == nil {
		return 0, false
	}
	h := *f.Heading
	// 511 is the AIS "not available" sentinel used by some receivers.
	if h < 0 || h >= 360 || h == 511 {
		return 0, false
	}
	return h, true
}

func rotValue(f core.Fix) (float64, bool) {
	if f.ROT == nil || math.Abs(*f.ROT) > 709 {
		return 0, false
	}
	return *f.ROT, true
}

func median(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	mid := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[mid]
	}
	return (sorted[mid-1] + sorted[mid]) / 2
}

func mean(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sum := 0.0
	for _, v := range values {
		sum += v
	}
	return sum / float64(len(values))
}

func stdDev(values []float64) float64 {
	if len(values) < 2 {
		return 0
	}
	m := mean(values)
	sum := 0.0
	for _, v := range values {
		sum += (v - m) * (v - m)
	}
	return math.Sqrt(sum / float64(len(values)-1))
}

func medianSOG(fixes []core.Fix) (float64, bool) {
	values := []float64{}
	for _, f := range fixes {
		if v, ok := sogValue(f); ok {
			values = append(values, v)
		}
	}
	return median(values), len(values) > 0
}

func medianCOG(fixes []core.Fix) (float64, bool) {
	values := []float64{}
	for _, f := range fixes {
		if v, ok := cogValue(f); ok {
			values = append(values, v)
		}
	}
	if len(values) == 0 {
		return 0, false
	}
	return circularMedian(values), true
}

// circularMedian folds angles around the circular mean so that 359 and 1
// average to 0 rather than 180.
func circularMedian(values []float64) float64 {
	sin, cos := 0.0, 0.0
	for _, v := range values {
		r := v * math.Pi / 180
		sin += math.Sin(r)
		cos += math.Cos(r)
	}
	if sin == 0 && cos == 0 {
		return median(values)
	}
	angle := math.Atan2(sin, cos) * 180 / math.Pi
	if angle < 0 {
		angle += 360
	}
	return angle
}

// destination returns the point reached from a position by travelling a
// great-circle distance on an initial true bearing.
func destination(lat, lon, bearingDeg, distanceM float64) (float64, float64) {
	r := math.Pi / 180
	lat1, lon1 := lat*r, lon*r
	brg := bearingDeg * r
	angular := distanceM / 6371008.8
	lat2 := math.Asin(math.Sin(lat1)*math.Cos(angular) +
		math.Cos(lat1)*math.Sin(angular)*math.Cos(brg))
	lon2 := lon1 + math.Atan2(math.Sin(brg)*math.Sin(angular)*math.Cos(lat1),
		math.Cos(angular)-math.Sin(lat1)*math.Sin(lat2))
	return lat2 / r, wrapLon(lon2 / r)
}

func wrapLon(lon float64) float64 {
	for lon < -180 {
		lon += 360
	}
	for lon > 180 {
		lon -= 360
	}
	return lon
}

// alongCrossM projects the displacement between two positions onto and across
// a reference bearing, in metres, using a local tangent plane.
func alongCrossM(lat1, lon1, bearing, lat2, lon2 float64) (along, cross float64) {
	northM := (lat2 - lat1) * 111132.0
	eastM := (lon2 - lon1) * 111320.0 * math.Cos(lat1*math.Pi/180)
	r := bearing * math.Pi / 180
	along = northM*math.Cos(r) + eastM*math.Sin(r)
	cross = eastM*math.Cos(r) - northM*math.Sin(r)
	return along, cross
}

// maxSpeedKn is the type-dependent physical ceiling used by the dark-gap and
// identity rules. Unknown and operator-entered types get a conservative value.
func maxSpeedKn(shipType *int) float64 {
	if shipType == nil {
		return 25
	}
	switch {
	case *shipType >= 40 && *shipType <= 49:
		return 50 // high-speed craft
	case *shipType >= 80 && *shipType <= 89:
		return 18 // tanker
	case *shipType >= 70 && *shipType <= 79:
		return 22 // cargo
	case *shipType >= 60 && *shipType <= 69:
		return 30 // passenger
	case *shipType == 31 || *shipType == 32 || *shipType == 50 || *shipType == 52:
		return 15 // tug / pilot / towing
	case *shipType == 30:
		return 15 // fishing
	default:
		return 25
	}
}

// accelLimitKnMin is the type acceleration limit from the detector spec.
func accelLimitKnMin(shipType *int) float64 {
	if shipType == nil {
		return 4
	}
	switch {
	case *shipType >= 80 && *shipType <= 89:
		return 1.5
	case *shipType >= 70 && *shipType <= 79:
		return 2
	case *shipType >= 60 && *shipType <= 69:
		return 5
	case *shipType >= 40 && *shipType <= 49:
		return 8
	case *shipType == 31 || *shipType == 32 || *shipType == 50 || *shipType == 52:
		return 6
	case *shipType == 30:
		return 4
	default:
		return 4
	}
}

// validIMO implements the IMO number check digit (IMO Resolution A.1117(30)).
func validIMO(imo int64) bool {
	if imo < 1000000 || imo > 9999999 {
		return false
	}
	digits := make([]int, 7)
	n := imo
	for i := 6; i >= 0; i-- {
		digits[i] = int(n % 10)
		n /= 10
	}
	sum := 0
	for i := 0; i < 6; i++ {
		sum += digits[i] * (7 - i)
	}
	return sum%10 == digits[6]
}

// anchorEvidence adds the standard from/to position fields the map uses to
// draw the orange trigger spot. Detectors with a meaningful location call it
// so a finding can always be placed even when its other evidence differs.
func anchorEvidence(evidence map[string]any, fromLat, fromLon, toLat, toLon float64) {
	if _, ok := evidence["from_lat"]; !ok {
		evidence["from_lat"] = round(fromLat, 6)
		evidence["from_lon"] = round(fromLon, 6)
	}
	if _, ok := evidence["to_lat"]; !ok {
		evidence["to_lat"] = round(toLat, 6)
		evidence["to_lon"] = round(toLon, 6)
	}
}

func makeAnomaly(mmsi int64, code, version string, started, ended time.Time, severity, confidence float64, summary string, evidence map[string]any) core.Anomaly {
	evidence["detector"] = detectorIDFromVersion(version)
	raw, _ := json.Marshal(evidence)
	return core.Anomaly{
		MMSI:            mmsi,
		Code:            code,
		DetectorVersion: version,
		StartedAt:       started,
		EndedAt:         ended,
		Severity:        round(severity, 3),
		Confidence:      round(clamp(confidence, 0.05, 0.95), 3),
		Summary:         summary,
		Evidence:        raw,
	}
}

func detectorIDFromVersion(version string) string {
	for i := 0; i < len(version); i++ {
		if version[i] == '-' {
			return version[:i]
		}
	}
	return version
}

// withEvidence adds one key to a finding's evidence.
func withEvidence(a core.Anomaly, key string, value any) core.Anomaly {
	evidence := map[string]any{}
	if len(a.Evidence) > 0 && json.Unmarshal(a.Evidence, &evidence) != nil {
		return a
	}
	evidence[key] = value
	raw, err := json.Marshal(evidence)
	if err == nil {
		a.Evidence = raw
	}
	return a
}
