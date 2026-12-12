package traffic

import (
	"context"
	"strings"
	"testing"
	"time"

	"ais-scope/internal/core"
	"ais-scope/internal/detector/scenario"
)

// TestInterferenceLive runs the noise-spoof-sink fixture through the real
// buffer, poll by poll: each vessel's visit to the sink is one episode
// finding, the sink is one regional zone finding (MMSI 0), and the spoofed
// fixes feed no gap, speed, collision or other priority rule.
func TestInterferenceLive(t *testing.T) {
	fixtures, err := scenario.Load("../detector/testdata/scenarios")
	if err != nil {
		t.Fatal(err)
	}
	var fixture *scenario.Fixture
	for i := range fixtures {
		if fixtures[i].Name == "noise-spoof-sink" {
			fixture = &fixtures[i]
		}
	}
	if fixture == nil {
		t.Fatal("fixture noise-spoof-sink not found")
	}
	tracks, _ := fixture.Tracks()
	fixes := []core.Fix{}
	for _, track := range tracks {
		fixes = append(fixes, track...)
	}

	st := openTestStore(t)
	b := New(st, DefaultConfig(), WithLandMask(scenario.LandMask()))
	ingestByPoll(t, b, fixes)
	if _, err := b.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	found, err := b.Anomalies(context.Background(), time.Time{}, time.Time{}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range fixture.Expect {
		if ok, msg := r.Check(*fixture, found); !ok {
			t.Errorf("%s: %s", r.ID, msg)
		}
	}
	episodes, zones := map[int64]int{}, 0
	for _, a := range found {
		switch {
		case a.Code == "INTERFERENCE_EPISODE":
			episodes[a.MMSI]++
		case a.Code == "INTERFERENCE_ZONE":
			if a.MMSI != 0 {
				t.Errorf("zone finding on MMSI %d, want 0", a.MMSI)
			}
			zones++
		case strings.HasPrefix(a.Code, "GAP_"), strings.Contains(a.Code, "SPEED"),
			strings.Contains(a.Code, "COLLISION"), a.Code == "ANCHOR_DROP", a.Code == "TELEPORT":
			t.Errorf("finding %s on %d from spoofed fixes: %s", a.Code, a.MMSI, a.Summary)
		}
	}
	for _, v := range fixture.Vessels {
		if episodes[v.MMSI] != 1 {
			t.Errorf("vessel %d: %d episode findings, want 1", v.MMSI, episodes[v.MMSI])
		}
	}
	if zones != 1 {
		t.Errorf("%d zone findings, want 1", zones)
	}
	if b.interferenceBytes <= 0 {
		t.Error("tracker memory not counted")
	}

	// The stored zone finding names no vessel: a restart must not invent
	// flag state for MMSI 0, and the seeded tracker knows the zone already.
	reloaded, err := Open(context.Background(), st, DefaultConfig(), WithLandMask(scenario.LandMask()))
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.flagged[0] || reloaded.pendingCode[0] != "" {
		t.Error("reload flagged MMSI 0")
	}
}
