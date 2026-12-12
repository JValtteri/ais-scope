package detector

import (
	"fmt"
	"testing"
	"time"

	"ais-scope/internal/core"
)

// encounterTracks starts the ships ~850 m apart, brings them within a few
// metres for closeMin, then moves the second one well beyond the 500 m
// separation range for sepMin.
func encounterTracks(closeMin, sepMin float64, sog float64) ([]core.Fix, []core.Fix) {
	const step = 30 * time.Second
	lead := 10 * time.Minute
	closeFor := time.Duration(closeMin * float64(time.Minute))
	sepFor := time.Duration(sepMin * float64(time.Minute))
	end := lead + closeFor + sepFor + 10*time.Minute
	const farOffset = 0.01   // ~850 m at this latitude
	const closeOffset = 2e-5 // ~2 m

	a := []core.Fix{}
	b := []core.Fix{}
	for at := time.Duration(0); at <= end; at += step {
		lonA := 20.0 + at.Seconds()*1e-6
		a = append(a, fix(at.Seconds(), 59.0, lonA,
			withMMSI(230000001), withSOG(sog), withCOG(90), withHDG(90)))
		var offset float64
		switch {
		case at < lead:
			frac := float64(at) / float64(lead)
			offset = farOffset + (closeOffset-farOffset)*frac
		case at <= lead+closeFor:
			offset = closeOffset
		default:
			offset = closeOffset + (at-lead-closeFor).Minutes()*0.01
		}
		b = append(b, fix(at.Seconds(), 59.00002, lonA+offset,
			withMMSI(230000002), withSOG(sog), withCOG(90), withHDG(90)))
	}
	return a, b
}

func TestEncounterRunsThroughBatch(t *testing.T) {
	a, b := encounterTracks(20, 60, 2)
	tracks := map[int64][]core.Fix{230000001: a, 230000002: b}
	found := NewDefaultBatch().Evaluate(tracks, nil)
	seen := false
	for _, anomaly := range found {
		if anomaly.Code == EncounterCode {
			seen = true
		}
	}
	if !seen {
		t.Fatalf("batch findings = %v, want ENCOUNTER", codes(found))
	}
}

func TestEncounterRequiresFullLowSpeedMeeting(t *testing.T) {
	a, b := encounterTracks(20, 60, 2)
	dets := NewEncounter(DefaultEncounterConfig()).EvaluatePair(a, b, NoPort, NoHarbours)
	got := wantCode(t, dets, EncounterCode)
	if got.RelatedMMSI != 230000002 {
		t.Fatalf("related MMSI = %d, want 230000002", got.RelatedMMSI)
	}
	ev := evidence(t, got)
	if ev["close_duration_min"].(float64) < 15 || ev["separation_duration_min"].(float64) < 45 {
		t.Fatalf("encounter evidence = %v", ev)
	}
	if ev["harbour_distance_m"] == nil || ev["max_sog_kn"] == nil {
		t.Fatalf("encounter evidence missing harbour/speed: %v", ev)
	}
}

func TestEncounterIsSuppressedNearHarbour(t *testing.T) {
	a, b := encounterTracks(20, 60, 2)
	nearHarbour := func(lat, lon float64, at time.Time) float64 { return 1000 }
	if dets := NewEncounter(DefaultEncounterConfig()).EvaluatePair(a, b, NoPort, nearHarbour); len(dets) != 0 {
		t.Fatalf("harbour-side meeting produced %v", codes(dets))
	}
}

func TestEncounterRequiresBothShipsBelowFiveKnots(t *testing.T) {
	a, b := encounterTracks(20, 60, 6)
	if dets := NewEncounter(DefaultEncounterConfig()).EvaluatePair(a, b, NoPort, NoHarbours); len(dets) != 0 {
		t.Fatalf("fast meeting produced %v", codes(dets))
	}
}

func TestEncounterRequiresFifteenMinutesClose(t *testing.T) {
	a, b := encounterTracks(10, 60, 2)
	if dets := NewEncounter(DefaultEncounterConfig()).EvaluatePair(a, b, NoPort, NoHarbours); len(dets) != 0 {
		t.Fatalf("short meeting produced %v", codes(dets))
	}
}

func TestEncounterRequiresFortyFiveMinutesSeparated(t *testing.T) {
	a, b := encounterTracks(20, 30, 2)
	if dets := NewEncounter(DefaultEncounterConfig()).EvaluatePair(a, b, NoPort, NoHarbours); len(dets) != 0 {
		t.Fatalf("short separation produced %v", codes(dets))
	}
}

func TestEncounterSuppressedByCollision(t *testing.T) {
	a, b := encounterTracks(20, 60, 2)
	e := NewEncounter(DefaultEncounterConfig())
	cpa := t0.Add(15 * time.Minute).UTC().Format(time.RFC3339)
	e.RecordCollision(core.Anomaly{
		MMSI:        230000001,
		RelatedMMSI: 230000002,
		Evidence:    []byte(fmt.Sprintf(`{"cpa_time":%q}`, cpa)),
	})
	if dets := e.EvaluatePair(a, b, NoPort, NoHarbours); len(dets) != 0 {
		t.Fatalf("collision approach produced encounter %v", codes(dets))
	}
}

func TestEncounterEmitsOnce(t *testing.T) {
	a, b := encounterTracks(20, 60, 2)
	e := NewEncounter(DefaultEncounterConfig())
	wantCode(t, e.EvaluatePair(a, b, NoPort, NoHarbours), EncounterCode)
	if dets := e.EvaluatePair(a, b, NoPort, NoHarbours); len(dets) != 0 {
		t.Fatalf("repeat evaluation produced %v", codes(dets))
	}
}

func TestBuiltInHarbourDistance(t *testing.T) {
	if got := HarbourDistanceM(59.327, 18.072, t0); got > 1000 {
		t.Fatalf("Stockholm harbour distance = %v, want < 1 km", got)
	}
	if got := HarbourDistanceM(59.0, 20.0, t0); got < 5000 {
		t.Fatalf("open-water harbour distance = %v, want ≥ 5 km", got)
	}
}

// The pilot-boat pair seen at 59.81 N 22.91 E lies in the Hanko approach.
func TestBuiltInHarbourCoversHankoApproach(t *testing.T) {
	if got := HarbourDistanceM(59.8088, 22.9106, t0); got >= ServiceCraftHarbourM {
		t.Fatalf("Hanko approach harbour distance = %v, want < %v", got, ServiceCraftHarbourM)
	}
}

func shipTypes(types map[int64]int) map[int64]core.Vessel {
	out := map[int64]core.Vessel{}
	for mmsi, code := range types {
		out[mmsi] = core.Vessel{MMSI: mmsi, ShipType: core.Ptr(code)}
	}
	return out
}

func TestEncounterExcludesServiceCraftInHarbourApproach(t *testing.T) {
	a, b := encounterTracks(20, 60, 2)
	tracks := map[int64][]core.Fix{230000001: a, 230000002: b}
	approach := func(lat, lon float64, at time.Time) float64 { return 10000 }
	pilot := shipTypes(map[int64]int{230000001: 70, 230000002: 50})
	if dets := NewEncounter(DefaultEncounterConfig()).EvaluateCandidates(tracks, pilot, NoPort, approach, nil); len(dets) != 0 {
		t.Fatalf("pilot boarding produced %v", codes(dets))
	}
	cargo := shipTypes(map[int64]int{230000001: 70, 230000002: 70})
	wantCode(t, NewEncounter(DefaultEncounterConfig()).EvaluateCandidates(tracks, cargo, NoPort, approach, nil), EncounterCode)
	offshore := func(lat, lon float64, at time.Time) float64 { return 30000 }
	wantCode(t, NewEncounter(DefaultEncounterConfig()).EvaluateCandidates(tracks, pilot, NoPort, offshore, nil), EncounterCode)
}

// interdictionTracks: b runs at fastKn towards a, which slows from 10 kn to a
// stop; they lie alongside for 20 min, then b leaves at 10 kn.
func interdictionTracks(fastKn float64) ([]core.Fix, []core.Fix) {
	const step = 30 * time.Second
	const mPerDegLon = 111320 * 0.5150 // cos(59°)
	a, b := []core.Fix{}, []core.Fix{}
	stopAt, leaveAt, end := 20*time.Minute, 40*time.Minute, 100*time.Minute
	for at := time.Duration(0); at <= end; at += step {
		// a: 10 kn east, decelerating over the 5 min before stopAt.
		sogA := 10.0
		switch {
		case at >= stopAt:
			sogA = 0
		case at > stopAt-5*time.Minute:
			sogA = 10 * (stopAt - at).Minutes() / 5
		}
		a = append(a, fix(at.Seconds(), 59.0, 20.0, withMMSI(230000001), withSOG(sogA), withCOG(90), withHDG(90)))
		// b: approaches from the west at fastKn, alongside 20 m off, then
		// departs east at 10 kn.
		var offsetM, sogB float64
		switch {
		case at < stopAt:
			offsetM, sogB = -(stopAt-at).Hours()*fastKn*1852-20, fastKn
			if at > stopAt-2*time.Minute {
				offsetM, sogB = -20, 2
			}
		case at < leaveAt:
			offsetM, sogB = -20, 0
		default:
			offsetM, sogB = -20+(at-leaveAt).Hours()*10*1852, 10
		}
		b = append(b, fix(at.Seconds(), 59.0, 20.0+offsetM/mPerDegLon, withMMSI(230000002), withSOG(sogB), withCOG(90), withHDG(90)))
	}
	return a, b
}

func TestEncounterKindInterdictionNeedsFastApproach(t *testing.T) {
	a, b := interdictionTracks(20)
	got := wantCode(t, NewEncounter(DefaultEncounterConfig()).EvaluatePair(a, b, NoPort, NoHarbours), EncounterCode)
	ev := evidence(t, got)
	if ev["kind"] != EncounterInterdiction || ev["approaching_mmsi"] != float64(230000002) || ev["stopped_mmsi"] != float64(230000001) {
		t.Fatalf("kind = %v approaching = %v stopped = %v, want interdiction by 230000002", ev["kind"], ev["approaching_mmsi"], ev["stopped_mmsi"])
	}
	a, b = interdictionTracks(12)
	got = wantCode(t, NewEncounter(DefaultEncounterConfig()).EvaluatePair(a, b, NoPort, NoHarbours), EncounterCode)
	if kind := evidence(t, got)["kind"]; kind != EncounterRendezvous {
		t.Fatalf("12 kn approach kind = %v, want rendezvous", kind)
	}
}
