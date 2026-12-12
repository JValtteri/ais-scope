package core

import "math"

const earthRadiusM = 6371008.8

// DistanceM is the great-circle distance between two WGS84-ish coordinates.
func DistanceM(lat1, lon1, lat2, lon2 float64) float64 {
	toRad := math.Pi / 180
	dLat := (lat2 - lat1) * toRad
	dLon := (lon2 - lon1) * toRad
	a := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(lat1*toRad)*math.Cos(lat2*toRad)*math.Sin(dLon/2)*math.Sin(dLon/2)
	return 2 * earthRadiusM * math.Asin(math.Sqrt(a))
}

// BearingDeg is the initial true bearing from point 1 to point 2, in [0, 360).
func BearingDeg(lat1, lon1, lat2, lon2 float64) float64 {
	toRad := math.Pi / 180
	y := math.Sin((lon2-lon1)*toRad) * math.Cos(lat2*toRad)
	x := math.Cos(lat1*toRad)*math.Sin(lat2*toRad) -
		math.Sin(lat1*toRad)*math.Cos(lat2*toRad)*math.Cos((lon2-lon1)*toRad)
	deg := math.Atan2(y, x) / toRad
	if deg < 0 {
		deg += 360
	}
	return deg
}

// Knots converts metres per second to knots.
func Knots(mPerSec float64) float64 { return mPerSec * knotsPerMetrePerSec }

// knotsPerMetrePerSec is the one definition of the knot.
const knotsPerMetrePerSec = 1.9438444924406

// MetresPerSec converts knots to metres per second; it inverts Knots.
func MetresPerSec(kn float64) float64 { return kn / knotsPerMetrePerSec }

// Wrap180 normalises an angle difference to (-180, 180].
func Wrap180(deg float64) float64 {
	for deg <= -180 {
		deg += 360
	}
	for deg > 180 {
		deg -= 360
	}
	return deg
}
