package detector

import (
	"encoding/json"
	"testing"
	"time"

	"ais-scope/internal/core"
)

var t0 = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

func fix(offsetS float64, lat, lon float64, opts ...func(*core.Fix)) core.Fix {
	f := core.Fix{
		MMSI:        230000001,
		EventTS:     t0.Add(time.Duration(offsetS * float64(time.Second))),
		ReceivedAt:  t0.Add(time.Duration((offsetS + 1) * float64(time.Second))),
		Lat:         lat,
		Lon:         lon,
		SOG:         core.Ptr(12.0),
		COG:         core.Ptr(90.0),
		Heading:     core.Ptr(90.0),
		PosAccuracy: true,
		MsgType:     1,
		Source:      "test",
	}
	for _, opt := range opts {
		opt(&f)
	}
	return f
}

func withSOG(v float64) func(*core.Fix) {
	return func(f *core.Fix) { f.SOG = core.Ptr(v) }
}

func evidence(t *testing.T, a core.Anomaly) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(a.Evidence, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestImplausibleJumpIsFlagged(t *testing.T) {
	tr := []core.Fix{
		fix(0, 59.000, 24.000, withSOG(12)),
		fix(10, 59.010, 24.500, withSOG(12)), // ~28 km in 10 s
	}
	dets := NewTeleport(DefaultTeleportConfig()).Evaluate(tr)
	if len(dets) != 1 {
		t.Fatalf("got %d anomalies, want 1", len(dets))
	}
	d := dets[0]
	if d.Code != "TELEPORT" || d.DetectorVersion != TeleportVersion {
		t.Fatalf("unexpected code/version: %+v", d)
	}
	ev := evidence(t, d)
	if ev["implied_speed_kn"].(float64) < 5000 {
		t.Fatalf("implied speed too low: %v", ev["implied_speed_kn"])
	}
	if ev["next_fix_confirms_outlier"] != false || d.Severity < 0.8 {
		t.Fatalf("should be a high-severity sustained jump: %+v", d)
	}
	if d.Summary == "" {
		t.Fatal("summary must be human readable")
	}
}

func TestSingleBadFixThenReturnIsDowngraded(t *testing.T) {
	tr := []core.Fix{
		fix(0, 59.000, 24.000),
		fix(10, 59.010, 24.500),
		fix(20, 59.002, 24.001),
	}
	dets := NewTeleport(DefaultTeleportConfig()).Evaluate(tr)
	if len(dets) != 1 || dets[0].Code != "POSITION_OUTLIER" {
		t.Fatalf("got %+v, want one downgraded outlier", dets)
	}
	if dets[0].Severity > 0.35 || evidence(t, dets[0])["next_fix_confirms_outlier"] != true {
		t.Fatalf("outlier not marked as such: %+v", dets[0])
	}
}

func TestNormalTransitIsNotFlagged(t *testing.T) {
	tr := []core.Fix{
		fix(0, 59.000, 24.000),
		fix(60, 59.000, 24.0064), // ~12 kn
	}
	if dets := NewTeleport(DefaultTeleportConfig()).Evaluate(tr); len(dets) != 0 {
		t.Fatalf("normal transit flagged: %+v", dets)
	}
}

func TestAxisAlignedJumpIsDowngraded(t *testing.T) {
	tr := []core.Fix{
		fix(0, 59.000, 24.000),
		fix(10, 59.000, 27.000),
	}
	dets := NewTeleport(DefaultTeleportConfig()).Evaluate(tr)
	if len(dets) != 1 || dets[0].Code != "POSITION_OUTLIER" {
		t.Fatalf("got %+v, want axis-aligned outlier", dets)
	}
	if evidence(t, dets[0])["axis_aligned"] != true {
		t.Fatal("axis_aligned evidence missing")
	}
}

func TestLongGapIsNotInterpretedAsTeleport(t *testing.T) {
	tr := []core.Fix{
		fix(0, 59.000, 24.000),
		fix(13*3600, 60.000, 25.000),
	}
	if dets := NewTeleport(DefaultTeleportConfig()).Evaluate(tr); len(dets) != 0 {
		t.Fatalf("a 13-hour coverage gap must be skipped: %+v", dets)
	}
}

func TestEmptyAndSingleFixTracks(t *testing.T) {
	d := NewTeleport(DefaultTeleportConfig())
	if dets := d.Evaluate(nil); len(dets) != 0 {
		t.Fatalf("empty track produced %+v", dets)
	}
	if dets := d.Evaluate([]core.Fix{fix(0, 60, 24)}); len(dets) != 0 {
		t.Fatalf("single fix produced %+v", dets)
	}
}
