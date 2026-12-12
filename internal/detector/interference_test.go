package detector

import (
	"testing"
	"time"

	"ais-scope/internal/core"
)

// A vessel that keeps reporting from inside a zone for longer than the
// episode limit gets a new episode after the limit, not one per fix: the
// reopened episode must not inherit the stale start of the old reference.
func TestInterferenceLongStayInZoneIsNotReportedPerFix(t *testing.T) {
	t0 := time.Date(2026, 11, 22, 4, 0, 0, 0, time.UTC)
	sog := 10.0
	fix := func(mmsi int64, at time.Duration, lat, lon float64) core.Fix {
		return core.Fix{MMSI: mmsi, EventTS: t0.Add(at), Lat: lat, Lon: lon, SOG: &sog}
	}
	const zoneLat, zoneLon = 60.5, 28.0
	tracks := map[int64][]core.Fix{}
	for i, mmsi := range []int64{2, 3} {
		lat := 60.0 + float64(i)*0.01
		tracks[mmsi] = []core.Fix{fix(mmsi, 0, lat, 25.0), fix(mmsi, 10*time.Minute, zoneLat, zoneLon)}
	}
	a := []core.Fix{fix(1, 0, 60.0, 25.1)}
	for at := 10 * time.Minute; at <= 30*time.Hour; at += 10 * time.Minute {
		a = append(a, fix(1, at, zoneLat+0.001, zoneLon))
	}
	tracks[1] = a

	found := NewInterference(DefaultInterferenceConfig(), nil).KeepAll().Scan(tracks)
	episodes := 0
	for _, f := range found {
		if f.MMSI == 1 && f.Code == "INTERFERENCE_EPISODE" {
			episodes++
		}
	}
	if episodes < 1 || episodes > 2 {
		t.Fatalf("vessel 1 episodes = %d, want 1 or 2 (one per 24 h)", episodes)
	}
}
