package detector

import "strconv"

// Threshold is one explainable rule shown in the UI's threshold reference.
type Threshold struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// Category is an anomaly detector family. Codes are the reason variants that
// can appear on an anomaly row.
type Category struct {
	ID         string      `json:"id"`
	Name       string      `json:"name"`
	Codes      []string    `json:"codes"`
	Status     string      `json:"status"`
	Summary    string      `json:"summary"`
	Thresholds []Threshold `json:"thresholds"`
}

// Band is a triage-score band used to label severity in the UI.
type Band struct {
	Label string `json:"label"`
	Range string `json:"range"`
}

// Catalog returns every documented anomaly category. Status reflects which
// detectors are wired into the default per-vessel detector set; thresholds
// mirror the defaults in the detector implementations so the UI cannot drift
// from the code. Pair and area detectors (identity conflicts, suspected
// collisions, encounters) are available through the detector
// package's cross-vessel APIs.
func Catalog() []Category {
	cfg := DefaultTeleportConfig()
	gapCfg := DefaultDarkGapConfig()
	adCfg := DefaultAnchorDropConfig()
	ssCfg := DefaultSideslipConfig()
	landCfg := CoarseLandConfig()
	ifCfg := DefaultInterferenceConfig()
	return []Category{
		{
			ID:      TeleportDetector,
			Name:    "Implausible position jump",
			Codes:   []string{"TELEPORT", "POSITION_OUTLIER"},
			Status:  "active",
			Summary: "Compares consecutive observed positions. A jump that looks like a coordinate error is downgraded to a position outlier.",
			Thresholds: []Threshold{
				{"Distance", "≥ " + num(cfg.MinDistanceM) + " m"},
				{"Implied speed", "≥ " + num(cfg.MinImpliedSpeedKn) + " kn"},
				{"Gap between fixes", "≤ " + num(cfg.MaxGapS/3600) + " h"},
				{"Outlier return window", "≤ 30 min"},
				{"Outlier return", "jump > " + num(cfg.MinDistanceM) + " m and next fix within " + num(2*cfg.MinDistanceM) + " m"},
				{"Full-product target", "≥ 2 km; > max(50 kn, type max + 20 kn); gap ≥ 2 s"},
			},
		},
		{
			ID:      InterferenceDetector,
			Name:    "Position interference (once per transit)",
			Codes:   []string{"INTERFERENCE_EPISODE", "INTERFERENCE_ZONE"},
			Status:  "active",
			Summary: "Tracks each vessel's last plausible position. A jump away from it opens an interference episode: the vessel gets one finding for the whole episode, and its spoofed positions and speeds are kept out of every other rule. Places where several vessels jump to are reported once as a regional interference zone.",
			Thresholds: []Threshold{
				{"Opening jump", "≥ " + num(ifCfg.JumpMinM) + " m at ≥ " + num(ifCfg.JumpMinKn) + " kn from the last plausible fix"},
				{"Plausible fix", "reachable at " + num(ifCfg.SpeedFactor) + " × SOG (≤ " + num(ifCfg.MaxSOGKn) + " kn) + " + num(ifCfg.MarginKn) + " kn, not in a zone or far inland"},
				{"Episode ends", "≥ " + num(ifCfg.QuietClose.Minutes()) + " min plausible and ≥ " + num(ifCfg.LeaveM/1000) + " km from every interfered place; or " + num(ifCfg.SilenceClose.Hours()) + " h silent; or " + num(ifCfg.MaxEpisode.Hours()) + " h"},
				{"Decided", num(ifCfg.DecideAfter.Minutes()) + " min after the episode opens, or when it ends"},
				{"Episode code", "INTERFERENCE_EPISODE for a jump and return, ≥ 2 jumps, a zone or far inland; else TELEPORT (track kept) or POSITION_OUTLIER (one bad fix)"},
				{"Zone", "jump ends of ≥ " + num(float64(ifCfg.ZoneMinVessels)) + " vessels within " + num(ifCfg.ZoneRadiusM/1000) + " km in " + num(ifCfg.ZoneWindow.Hours()) + " h, or of ≥ " + num(float64(ifCfg.ZoneInlandVessels)) + " vessels ≥ " + num(ifCfg.InlandM/1000) + " km inland"},
			},
		},
		{
			ID:      "dark_gap",
			Name:    "Not observed while en route",
			Codes:   []string{"GAP_DEVIATION", "GAP_AT_BERTH", "TELEPORT"},
			Status:  "active",
			Summary: "Blackout as cover: checks whether a vessel that went silent while making way reappeared outside the reachability corridor of its route, or much later than the route needs. Gaps that start outside receiver coverage, whose route was not covered, or that overlap an ingest outage are ignored; a gap that implies excessive speed is reported as a teleport.",
			Thresholds: []Threshold{
				{"Gap", "> max(15 min, 5 × local median interval)"},
				{"En route", "median SOG ≥ " + num(gapCfg.MinEnrouteSOGKn) + " kn before and after, and at both gap ends; a reported SOG above v_max is replaced by the track speed"},
				{"Displacement", "≥ " + num(gapCfg.MinDisplacementM) + " m"},
				{"Corridor", "± max(" + num(gapCfg.CorridorMinM/1000) + " km, " + num(gapCfg.CorridorHalfAngleDeg) + "° of the distance along the course), or one turn onto the post-gap course within v_max"},
				{"Late", "> " + num(gapCfg.LateFactor) + " × the route's transit time and ≥ 2 h extra"},
				{"Unreachable", "implied speed > v_max + 5 kn"},
				{"Teleport reclassification", "implied speed > " + num(gapCfg.TeleportSpeedKn) + " kn"},
				{"Coverage", "gap start covered and ≥ 0.6 of the expected route"},
				{"Berth suppression", "SOG < 2 kn at either end, within " + num(gapCfg.HarbourBerthM) + " m of a built-in harbour"},
			},
		},
		{
			ID:      "speed_change",
			Name:    "Sharp speed change",
			Codes:   []string{"SPEED_SPIKE", "SPEED_DROP", "SPEED_INCONSISTENT_WITH_TRACK"},
			Status:  "active",
			Summary: "Compares median SOG before and after a point against what the vessel can physically change speed by under its own power.",
			Thresholds: []Threshold{
				{"Window", "5 min before/after, median of 5 samples"},
				{"Trigger", "ΔSOG ≥ min(12 kn, speed-change limit × 5)"},
				{"Speed-change limit", "330 / length kn/min, clamped to 0.75–6; without a length by type"},
				{"Type limits", "tanker 1.5, cargo 2.0, passenger 5.0, high-speed 8.0, tug 6.0, fishing 4.0, other 4.0 kn/min"},
				{"Guards", "SOG > 2 kn before; ROT < 20°/min; outside ports; a drop into nav status 1 is left to anchor drop"},
			},
		},
		{
			ID:      AnchorDropDetector,
			Name:    "Anchor dropped while underway",
			Codes:   []string{AnchorDropCode},
			Status:  "active",
			Summary: "A sudden stop in open water that the vessel then confirms as anchoring: it reports being at anchor or its heading swings to the wind or current.",
			Thresholds: []Threshold{
				{"Cruising", "highest 5-min median SOG in the 20 min before ≥ " + num(adCfg.MinCruiseSOGKn) + " kn"},
				{"Stop", "from 80% of cruising speed to < " + num(adCfg.MaxStopSOGKn) + " kn within 15 min, then 3 fixes below it"},
				{"Deceleration", "≥ " + num(adCfg.MinDecelRatio*100) + "% of the vessel's speed-change limit (330 / length kn/min, or by type)"},
				{"Corroboration", "nav status 1, or heading swing ≥ " + num(adCfg.MinSwingDeg) + "°, within 30 min of the stop"},
				{"Harbour distance", "≥ " + num(adCfg.MinHarbourDistM) + " m, outside port/anchorage mask"},
			},
		},
		{
			ID:      "sideslip",
			Name:    "Sustained heading/course mismatch",
			Codes:   []string{"SIDESLIP", "HEADING_OFFSET_PERSISTENT"},
			Status:  "active",
			Summary: "Looks for an anchor-drag episode: a vessel moving sideways relative to its bow, above its own usual offset, for longer than currents or a turn can explain. One finding per episode.",
			Thresholds: []Threshold{
				{"Divergence", "trailing " + num(ssCfg.TrailWindow.Minutes()) + "-min median |COG − heading − baseline| ≥ " + num(ssCfg.MinCrabDeg) + "°"},
				{"Baseline", "the vessel's 24 h heading offset, once it covers ≥ " + num(ssCfg.ConstantBiasDuration.Hours()) + " h with std < " + num(ssCfg.ConstantBiasStdDeg) + "°"},
				{"Onset", "≥ " + num(ssCfg.OnsetClean.Minutes()) + " min of heading within " + num(ssCfg.CleanCrabDeg) + "° of course just before"},
				{"Episode", "≥ " + num(ssCfg.MinDuration.Minutes()) + " min, ≥ " + num(ssCfg.MinLateralM) + " m sideways; ends after " + num(ssCfg.EndQuiet.Minutes()) + " min without divergence, or reported at " + num(ssCfg.MaxEpisode.Minutes()) + " min if still going"},
				{"Speed", "SOG > " + num(ssCfg.MinDragSOGKn) + " kn"},
				{"Underway only", "not while anchored, moored, aground, or in port"},
				{"Turn exclusion", "ROT < " + num(ssCfg.MaxROTDegMin) + "°/min and |ΔCOG| < " + num(ssCfg.MaxCOGChangeDeg) + "° over the trail"},
				{"Persistent bias", "std < 5° for > 6 h (lower severity)"},
			},
		},
		{
			ID:      "motion_inconsistent",
			Name:    "Reported motion does not match track",
			Codes:   []string{"MOTION_SPEED_MISMATCH", "MOTION_DIRECTION_MISMATCH"},
			Status:  "active",
			Summary: "Compares reported SOG/COG with the displacement over the same window, even when heading is unavailable.",
			Thresholds: []Threshold{
				{"Window", "≥ 5 fixes in 10 min"},
				{"Speed error", "≥ 3 kn"},
				{"Direction error", "≥ 30° with actual speed ≥ 3 kn"},
				{"Exclusions", "turns, ports, and windows spanning a gap"},
			},
		},
		{
			ID:      "land",
			Name:    "Track crosses land",
			Codes:   []string{"LAND_CROSSING"},
			Status:  "active",
			Summary: "Checks the sampled path against a buffered land mask; a single bad fix is treated as an outlier instead.",
			Thresholds: []Threshold{
				{"Sampling", "every " + num(landCfg.SampleStepM) + " m with a " + num(landCfg.BufferM/1000) + " km inland buffer"},
				{"Fix rule", "≥ " + num(float64(landCfg.MinInlandFixes)) + " fixes ≥ " + num(landCfg.MinInlandFixM/1000) + " km inland"},
				{"Path rule", "≥ " + num(landCfg.MinInlandPathM/1000) + " km inland continuously"},
				{"Single fix", "downgraded to POSITION_OUTLIER"},
				{"Land mask", "bundled map coastline minus lakes; coarse, so only points far inland count"},
			},
		},
		{
			ID:      "identity",
			Name:    "Contradictory identity",
			Codes:   []string{"MMSI_SIMULTANEOUS_POSITIONS", "IMO_INVALID", "MID_MISMATCH", "DIMENSIONS_CHANGED", "TYPE_CHANGED", "IDENTITY_CHANGED", "IMO_CONFLICT"},
			Status:  "active",
			Summary: "Looks for one MMSI in two places at once or static data that changes without a plausible port call or gap.",
			Thresholds: []Threshold{
				{"Simultaneous positions", "> 50 km apart within 10 min, ≥ 2 fixes per cluster"},
				{"Dimensions", "> 20% change mid-voyage"},
				{"Static changes", "name/callsign/type change without a long gap or port call"},
				{"Identifiers", "invalid IMO checksum or MID/flag mismatch"},
			},
		},
		{
			ID:      "suspected_collision",
			Name:    "Suspected collision (unconfirmed)",
			Codes:   []string{"SUSPECTED_COLLISION"},
			Status:  "active",
			Summary: "Combines close approach with a significant kinematic change. AIS cannot confirm contact, so the result is always a review item.",
			Thresholds: []Threshold{
				{"CPA", "≤ 100 m at a common, projected position"},
				{"Under way", "median SOG ≥ 3 kn in the last 3 pre-CPA fixes of at least one vessel"},
				{"Port exclusion", "no trigger within 500 m of a port or anchorage"},
				{"Track age", "newest fix no more than 120 min older than the snapshot"},
				{"Window", "10 min, ≥ 3 fixes per vessel"},
				{"Anchored vessel", "majority at-anchor/moored/aground status suppresses"},
				{"Significant change", "speed ≥ 2 kn, course ≥ 30°, or sideslip ≥ 30°"},
				{"Speed drop", "≥ 70% within 3 min or 6 kn → 2 kn"},
				{"Controlled approach", "range closing < 3 kn over the minute before CPA suppresses (kept when unmeasurable)"},
				{"Service craft", "AIS types 50–55 within 15 km of a harbour excluded"},
				{"Stale track", "allowed only below 0.5 kn"},
				{"Track end", "within 500 m and no fix for ≥ 30 min (strengthens, not triggers)"},
				{"Port penalty", "confidence reduced within 1 km of port"},
			},
		},
		{
			ID:      EncounterDetector,
			Name:    "Encounter",
			Codes:   []string{EncounterCode},
			Status:  "active",
			Summary: "A low-speed meeting away from harbour: the vessels stay close, then separate long enough to end the encounter. The evidence kind says rendezvous (both slow alongside) or interdiction (one came in fast, the other stopped). Collisions are reported separately.",
			Thresholds: []Threshold{
				{"Harbour distance", "≥ 5000 m"},
				{"Speed", "both SOG < 5 kn while close; the departure may be at any speed"},
				{"Close phase", "within 100 m for ≥ 15 min"},
				{"End condition", "> 500 m apart for ≥ 45 min"},
				{"Interdiction", "in the 20 min before: one vessel ≥ 15 kn and ≥ 1.5× the other's top speed; the other ≥ 3 kn, then median ≤ 1 kn while close"},
				{"Service craft", "AIS types 50–55 within 15 km of a harbour excluded"},
				{"Collision", "no suspected collision for the same close approach"},
			},
		},
	}
}

// SeverityBands mirrors the triage bands used by the scoring rules.
func SeverityBands() []Band {
	return []Band{
		{"Info", "< 0.25"},
		{"Low", "0.25–0.44"},
		{"Medium", "0.45–0.64"},
		{"High", "0.65–0.84"},
		{"Critical", "≥ 0.85"},
	}
}

func num(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}
