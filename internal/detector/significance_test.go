package detector

import (
	"encoding/json"
	"testing"

	"ais-scope/internal/core"
)

func sigOf(code, evidence string, conf float64) float64 {
	return Significance(core.Anomaly{Code: code, Confidence: conf, Evidence: json.RawMessage(evidence)})
}

func TestSignificanceRangeAndRarityOrder(t *testing.T) {
	collision := sigOf("SUSPECTED_COLLISION", `{}`, 0.8)
	zone := sigOf("INTERFERENCE_ZONE", `{}`, 0.8)
	if collision <= zone {
		t.Fatalf("rare collision %.3f should outrank common interference zone %.3f", collision, zone)
	}
	for _, s := range []float64{collision, zone, sigOf("UNKNOWN_CODE", `{}`, 0.5), sigOf("SPEED_DROP", ``, 0)} {
		if s < 0 || s > 1 {
			t.Fatalf("significance %v outside [0,1]", s)
		}
	}
}

func TestSignificanceFalsePositiveLowersRank(t *testing.T) {
	good := sigOf("GAP_DEVIATION", `{"deviation":"off_corridor","start_covered":true,"coverage_mask":true}`, 0.9)
	bad := sigOf("GAP_DEVIATION", `{"deviation":"off_corridor","start_covered":false,"sog_before_source":"track"}`, 0.9)
	if bad >= good {
		t.Fatalf("uncovered/rejected-SOG gap %.3f should rank below covered %.3f", bad, good)
	}
}

func TestSignificanceGapSubkindRarity(t *testing.T) {
	late := sigOf("GAP_DEVIATION", `{"deviation":"late"}`, 0.8)
	unreachable := sigOf("GAP_DEVIATION", `{"deviation":"unreachable"}`, 0.8)
	if unreachable <= late {
		t.Fatalf("unreachable %.3f should be rarer than late %.3f", unreachable, late)
	}
}

// The reference DB has 91 ANCHOR_DROP over 9,347 vessel-hours (about 1e-2),
// far more often than SIDESLIP, whose prior stays at 3e-4.
func TestSignificanceFittedAnchorDropRateIsCommon(t *testing.T) {
	anchor := sigOf("ANCHOR_DROP", `{}`, 0.8)
	sideslip := sigOf("SIDESLIP", `{}`, 0.8)
	if anchor >= sideslip {
		t.Fatalf("common anchor drop %.3f should rank below sideslip %.3f", anchor, sideslip)
	}
}
