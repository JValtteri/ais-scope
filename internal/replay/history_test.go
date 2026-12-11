package replay

import (
	"testing"
	"time"

	"ais-scope/internal/core"
)

func pairFix(mmsi int64, at time.Time, lat, lon, sog, cog float64) core.Fix {
	return core.Fix{
		MMSI: mmsi, EventTS: at, ReceivedAt: at, Lat: lat, Lon: lon,
		SOG: core.Ptr(sog), COG: core.Ptr(cog), Heading: core.Ptr(cog),
		PosAccuracy: true, MsgType: 1, Source: "test",
	}
}

// collisionHistory is a close approach with a sudden stop in the first two
// minutes, followed by hours of stored-spacing (10 min) fixes with the
// vessels kilometres apart.
func collisionHistory(start time.Time, tail time.Duration) map[int64][]core.Fix {
	a := []core.Fix{
		pairFix(230000001, start, 59.0000, 20.0000, 12, 90),
		pairFix(230000001, start.Add(time.Minute), 59.0000, 20.0065, 12, 90),
		pairFix(230000001, start.Add(2*time.Minute), 59.0000, 20.0066, 1, 90),
	}
	b := []core.Fix{
		pairFix(230000002, start, 59.0008, 20.0128, 11, 250),
		pairFix(230000002, start.Add(time.Minute), 59.0008, 20.0068, 9, 250),
		pairFix(230000002, start.Add(2*time.Minute), 59.0008, 20.0025, 8, 300),
	}
	for at := 10 * time.Minute; at <= tail; at += 10 * time.Minute {
		a = append(a, pairFix(230000001, start.Add(2*time.Minute+at), 59.0, 20.0066+at.Minutes()*5e-5, 1, 90))
		b = append(b, pairFix(230000002, start.Add(2*time.Minute+at), 59.0008, 20.0025-at.Minutes()*5e-3, 8, 270))
	}
	return map[int64][]core.Fix{230000001: a, 230000002: b}
}

// A7: re-evaluation must find a pair event anywhere in the history, not only
// in the window before each pair's newest fix.
func TestEvaluateFindsPairEventsOverWholeHistory(t *testing.T) {
	start := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	found := Evaluate(collisionHistory(start, 6*time.Hour), nil)
	n := 0
	for _, a := range found {
		if a.Code == "SUSPECTED_COLLISION" {
			n++
			if a.StartedAt.After(start.Add(2 * time.Minute)) {
				t.Fatalf("collision at %v, want the approach at the start", a.StartedAt.Sub(start))
			}
		}
	}
	if n != 1 {
		t.Fatalf("found %d collisions over a 6 h history, want 1: %+v", n, found)
	}
}
