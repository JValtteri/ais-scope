package detector

import (
	"math"
	"time"

	"ais-scope/internal/core"
)

// HarbourFunc reports the distance in metres from a position to the nearest
// harbour known to the detector. It is injected so pair detectors stay pure
// and deployments can replace the small offline list with an authoritative
// port dataset.
type HarbourFunc func(lat, lon float64, at time.Time) float64

type harbour struct {
	name string
	lat  float64
	lon  float64
}

// builtInHarbours is a deliberately small offline list of Baltic port points.
// It is enough to keep benign berth-side meetings out of the encounter
// category; it is not a navigation-grade port catalogue.
var builtInHarbours = []harbour{
	{"Stockholm", 59.327, 18.072},
	{"Gothenburg", 57.705, 11.970},
	{"Helsinki", 60.165, 24.940},
	{"Turku", 60.450, 22.270},
	{"Tallinn", 59.440, 24.750},
	{"Riga", 56.950, 24.110},
	{"Gdańsk", 54.355, 18.650},
	{"Szczecin", 53.430, 14.550},
	{"Copenhagen", 55.680, 12.570},
	{"Klaipėda", 55.710, 21.140},
	{"Kaliningrad", 54.710, 20.510},
	{"Oulu", 65.010, 25.470},
	{"Luleå", 65.580, 22.150},
	{"Visby", 57.640, 18.300},
}

// NoHarbours is useful in tests that want to isolate every other encounter
// rule. Production detectors should use HarbourDistanceM instead.
func NoHarbours(lat, lon float64, at time.Time) float64 { return math.Inf(1) }

// HarbourDistanceM returns the distance to the nearest built-in harbour.
func HarbourDistanceM(lat, lon float64, at time.Time) float64 {
	best := math.Inf(1)
	for _, h := range builtInHarbours {
		if d := core.DistanceM(lat, lon, h.lat, h.lon); d < best {
			best = d
		}
	}
	return best
}
