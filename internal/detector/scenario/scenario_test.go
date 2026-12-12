package scenario

import (
	"testing"
	"time"

	"ais-scope/internal/core"
)

const fixtureDir = "../testdata/scenarios"

// TestScenarios is the golden test for every fixture in
// internal/detector/testdata/scenarios. Each requirement runs as a subtest
// per mode. A requirement marked pending for a mode is still evaluated: it is
// skipped while it fails, and the test fails as soon as it passes, so a step
// that fixes a fixture has to remove the marker (strict expected failure).
func TestScenarios(t *testing.T) {
	fixtures, err := Load(fixtureDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(fixtures) == 0 {
		t.Fatal("no scenario fixtures found")
	}
	for _, f := range fixtures {
		t.Run(f.Name, func(t *testing.T) {
			for _, mode := range Modes {
				findings := Run(f, mode)
				t.Run(mode, func(t *testing.T) {
					t.Logf("findings: %s", Summary(findings))
					for _, r := range f.Expect {
						t.Run(r.ID, func(t *testing.T) {
							ok, detail := r.Check(f, findings)
							reason, pending := r.PendingFor(mode)
							switch {
							case pending && ok:
								t.Fatalf("now passes (%s); remove the pending marker %q from %s",
									detail, reason, f.path)
							case pending:
								t.Skipf("pending %s (currently %s)", reason, detail)
							case !ok:
								t.Fatalf("%s: %s; findings: %s", r.Why, detail, Summary(findings))
							}
						})
					}
				})
			}
		})
	}
}

func TestExpandHonoursStepsDarkLegsAndSpoofing(t *testing.T) {
	cog := 90.0
	sink := 75.0
	v := Vessel{
		MMSI: 1, Lat: 60, Lon: 25, StepS: 60,
		Legs: []Leg{
			{Min: 10, SOG: 10, COG: &cog},
			{Min: 30, SOG: 10, COG: &cog, Dark: true},
			{Min: 10, SOG: 10, COG: &cog, Spoof: &Spoof{Lat: 57.68, Lon: 32.53, SOG: &sink}},
		},
	}
	start := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	fixes := v.expand(start)
	if len(fixes) != 20 {
		t.Fatalf("fixes = %d, want 10 before and 10 after the dark leg", len(fixes))
	}
	if gap := fixes[10].EventTS.Sub(fixes[9].EventTS); gap != 31*time.Minute {
		t.Fatalf("dark gap = %s, want 31m", gap)
	}
	if fixes[10].Lat != 57.68 || *fixes[10].SOG != 75 {
		t.Fatalf("spoofed fix = %+v", fixes[10])
	}
	// 10 kn east for 9 minutes between the first and last real fix: 2.78 km.
	moved := (fixes[9].Lon - fixes[0].Lon) * 111320 * 0.5
	if moved < 2700 || moved > 2850 {
		t.Fatalf("moved %.0f m, want about 2780", moved)
	}
}

func TestRequirementCheckCountsPerVesselAndPriorityMacro(t *testing.T) {
	f := Fixture{Vessels: []Vessel{{MMSI: 1}, {MMSI: 2}}}
	findings := []core.Anomaly{
		{MMSI: 1, Code: "TELEPORT"},
		{MMSI: 1, Code: "TELEPORT"},
		{MMSI: 2, Code: "GAP_PROJECTION_DEVIATION", Evidence: []byte(`{"kind":"x"}`)},
	}
	one := 1
	zero := 0
	perVessel := Requirement{Codes: []string{"TELEPORT"}, PerVessel: true, Max: &one}
	if ok, detail := perVessel.Check(f, findings); ok {
		t.Fatalf("per-vessel max 1 passed: %s", detail)
	}
	noPriority := Requirement{Codes: []string{PriorityMacro}, Max: &zero}
	if ok, _ := noPriority.Check(f, findings); ok {
		t.Fatal("@priority did not match GAP_PROJECTION_DEVIATION")
	}
	kind := Requirement{Codes: []string{"GAP_PROJECTION_DEVIATION"}, Evidence: map[string]any{"kind": "y"}}
	if ok, _ := kind.Check(f, findings); ok {
		t.Fatal("evidence filter ignored")
	}
	pending := Requirement{Pending: map[string]string{"*": "step 9: x", ModeLive: "step 2: y"}}
	if r, _ := pending.PendingFor(ModeLive); r != "step 2: y" {
		t.Fatalf("live pending = %q", r)
	}
	if r, _ := pending.PendingFor(ModeFull); r != "step 9: x" {
		t.Fatalf("full pending = %q", r)
	}
}
