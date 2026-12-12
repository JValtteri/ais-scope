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
	// Gulf of Finland, west to east. Without these the coast between Turku
	// and Helsinki and the whole eastern gulf were 50–90 km from a "harbour".
	{"Hanko", 59.820, 22.970},
	{"Inkoo", 60.040, 24.000},
	{"Helsinki Vuosaari", 60.210, 25.190},
	{"Sköldvik", 60.300, 25.550},
	{"Loviisa Valko", 60.420, 26.270},
	{"Kotka Mussalo", 60.440, 26.900},
	{"Hamina", 60.560, 27.120},
	{"Paldiski", 59.350, 24.060},
	{"Muuga", 59.490, 24.960},
	{"Kunda", 59.520, 26.540},
	{"Sillamäe", 59.410, 27.740},
	{"Ust-Luga", 59.680, 28.400},
	{"Vysotsk", 60.630, 28.570},
	{"Primorsk", 60.350, 28.620},
	{"Vyborg", 60.710, 28.730},
	{"St Petersburg", 59.880, 30.210},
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
