package replay

import (
	"encoding/json"
	"math"
	"sort"

	"ais-scope/internal/core"
)

// PriorityCodes are the finding codes that stand for the user's priority
// events (docs/plans/detect-rule-tuning.md): collisions and rendezvous,
// sudden speed changes, sideslip, and AIS blackout used as cover. A noise
// pattern must never produce one of them. Later plan steps that add codes for
// these events add them here too.
var PriorityCodes = []string{
	"SUSPECTED_COLLISION",
	"ENCOUNTER",
	"SPEED_DROP",
	"SPEED_SPIKE",
	"ANCHOR_DROP",
	"SIDESLIP",
	"GAP_DEVIATION",
	// Written by dark_gap-v0.2 and earlier, which split GAP_DEVIATION into
	// three codes. Kept so stored rows still count as priority events.
	"GAP_PROJECTION_DEVIATION",
	"GAP_COURSE_CHANGE",
	"GAP_IMPOSSIBLE_SPEED",
}

// IsPriorityCode reports whether code is one of PriorityCodes.
func IsPriorityCode(code string) bool {
	for _, c := range PriorityCodes {
		if c == code {
			return true
		}
	}
	return false
}

// Report is the machine-readable summary printed by
// `reevaluate -report=json`. Stored describes the anomaly table as it is now
// (the baseline); Reevaluated describes what the current rules produce from
// the stored positions; Written describes the table re-evaluation writes:
// Reevaluated plus the Kept stored live findings with a KeptCodes code. With
// -dry-run the table is left untouched, so two runs of different rule
// versions on the same copy can be compared.
type Report struct {
	DryRun      bool     `json:"dry_run"`
	Vessels     int      `json:"vessels"`
	Fixes       int      `json:"fixes"`
	KeptCodes   []string `json:"kept_codes"`
	Kept        int      `json:"kept"`
	Stored      Counts   `json:"stored"`
	Reevaluated Counts   `json:"reevaluated"`
	Written     Counts   `json:"written"`
}

// Counts summarises one set of findings.
type Counts struct {
	Findings int                     `json:"findings"`
	Codes    map[string]CodeCount    `json:"codes"`
	Patterns map[string]PatternCount `json:"patterns"`
	Sinks    []Sink                  `json:"sinks"`
}

type CodeCount struct {
	Findings  int `json:"findings"`
	Vessels   int `json:"vessels"`
	Incidents int `json:"incidents"`
}

type PatternCount struct {
	Findings int `json:"findings"`
	Vessels  int `json:"vessels"`
}

// Sink is a cluster of long-jump endpoints shared by several vessels: the
// signature of a GNSS spoofing target.
type Sink struct {
	Lat       float64 `json:"lat"`
	Lon       float64 `json:"lon"`
	JumpEnds  int     `json:"jump_ends"`
	Vessels   int     `json:"vessels"`
	vesselSet map[int64]bool
}

// Pattern names. They mirror scripts/analysis/anomaly-audit.py so the Go
// report and the audit script agree on the baseline.
const (
	PatternPriority          = "priority_event"
	PatternJumpOver100km     = "jump_over_100km"
	PatternJumpTouchesSink   = "jump_touches_sink"
	PatternJumpVyborgBay     = "jump_vyborg_bay"
	PatternJumpRepeat        = "jump_repeat_same_vessel"
	PatternGapOver2h         = "gap_over_2h"
	PatternGapBadSOG         = "gap_pre_sog_over_30kn"
	PatternGapMovedUnder5km  = "gap_moved_under_5km"
	PatternGapTouchesSink    = "gap_touches_sink"
	PatternGapFailsSanity    = "gap_fails_sanity"
	PatternGapNoCoverageMask = "gap_no_coverage_mask"
	PatternGapPassengerOrTug = "gap_passenger_or_tug"
)

const (
	sinkRadiusKm     = 2.0
	sinkMinVessels   = 3
	longJumpM        = 100_000
	gapLongS         = 7200
	gapBadSOGKn      = 30
	gapMinMovedKm    = 5
	vyborgMinLat     = 60.43
	vyborgMaxLat     = 60.52
	vyborgMinLon     = 27.85
	vyborgMaxLon     = 28.20
	reportPlaceRound = 1e2
)

// NewReport builds a report from the stored anomaly table, the re-evaluated
// findings and the set that re-evaluation writes.
func NewReport(res Result, stored, reevaluated, written []core.Anomaly, vessels map[int64]core.Vessel) Report {
	return Report{
		DryRun:      res.DryRun,
		Vessels:     res.Vessels,
		Fixes:       res.Fixes,
		KeptCodes:   append([]string(nil), KeptCodes...),
		Kept:        res.Kept,
		Stored:      Count(stored, vessels),
		Reevaluated: Count(reevaluated, vessels),
		Written:     Count(written, vessels),
	}
}

type findingEvidence struct {
	FromLat     *float64 `json:"from_lat"`
	FromLon     *float64 `json:"from_lon"`
	ToLat       *float64 `json:"to_lat"`
	ToLon       *float64 `json:"to_lon"`
	DistanceM   float64  `json:"distance_m"`
	GapS        float64  `json:"gap_s"`
	SOGBeforeKn float64  `json:"sog_before_kn"`
	CoverageOK  *bool    `json:"coverage_ok"`
	CoverageFr  *float64 `json:"coverage_fraction"`
	// CoverageMask is set by dark_gap-v0.3 and later: whether a mask judged
	// the gap. Older findings only have coverage_ok and the fraction.
	CoverageMask *bool `json:"coverage_mask"`
}

func (e findingEvidence) endpoints() ([2][2]float64, bool) {
	if e.FromLat == nil || e.FromLon == nil || e.ToLat == nil || e.ToLon == nil {
		return [2][2]float64{}, false
	}
	return [2][2]float64{{*e.FromLat, *e.FromLon}, {*e.ToLat, *e.ToLon}}, true
}

// isJump: findings that carry one position jump's endpoints. An
// INTERFERENCE_EPISODE carries its first jump, so after step 6 the jump
// patterns count episodes (one per vessel transit) instead of single jumps,
// and the sinks stay visible.
func isJump(code string) bool {
	return code == "TELEPORT" || code == "POSITION_OUTLIER" || code == "INTERFERENCE_EPISODE"
}

func isGap(code string) bool { return len(code) > 4 && code[:4] == "GAP_" && code != "GAP_AT_BERTH" }

// Count tallies findings per code and per known false-positive pattern.
func Count(findings []core.Anomaly, vessels map[int64]core.Vessel) Counts {
	out := Counts{
		Findings: len(findings),
		Codes:    map[string]CodeCount{},
		Patterns: map[string]PatternCount{},
		Sinks:    []Sink{},
	}
	evidence := make([]findingEvidence, len(findings))
	for i, a := range findings {
		_ = json.Unmarshal(a.Evidence, &evidence[i])
	}

	codeVessels := map[string]map[int64]bool{}
	codeIncidents := map[string]map[int64]bool{}
	for _, a := range findings {
		if codeVessels[a.Code] == nil {
			codeVessels[a.Code] = map[int64]bool{}
			codeIncidents[a.Code] = map[int64]bool{}
		}
		codeVessels[a.Code][a.MMSI] = true
		if a.IncidentID != 0 {
			codeIncidents[a.Code][a.IncidentID] = true
		}
		c := out.Codes[a.Code]
		c.Findings++
		out.Codes[a.Code] = c
	}
	for code, c := range out.Codes {
		c.Vessels = len(codeVessels[code])
		c.Incidents = len(codeIncidents[code])
		out.Codes[code] = c
	}

	// Sinks: 2 km clusters of long-jump endpoints, first-come centres, the
	// same greedy rule as the audit script.
	type point struct {
		mmsi     int64
		lat, lon float64
	}
	points := []point{}
	for i, a := range findings {
		ends, ok := evidence[i].endpoints()
		if !isJump(a.Code) || !ok || evidence[i].DistanceM <= longJumpM {
			continue
		}
		for _, p := range ends {
			points = append(points, point{a.MMSI, p[0], p[1]})
		}
	}
	clusters := []*Sink{}
	for _, p := range points {
		var hit *Sink
		for _, c := range clusters {
			if core.DistanceM(p.lat, p.lon, c.Lat, c.Lon) < sinkRadiusKm*1000 {
				hit = c
				break
			}
		}
		if hit == nil {
			hit = &Sink{Lat: p.lat, Lon: p.lon, vesselSet: map[int64]bool{}}
			clusters = append(clusters, hit)
		}
		hit.JumpEnds++
		hit.vesselSet[p.mmsi] = true
	}
	sinks := []Sink{}
	for _, c := range clusters {
		if len(c.vesselSet) >= sinkMinVessels {
			c.Vessels = len(c.vesselSet)
			sinks = append(sinks, *c)
		}
	}
	sort.SliceStable(sinks, func(i, j int) bool { return sinks[i].JumpEnds > sinks[j].JumpEnds })
	for _, s := range sinks {
		out.Sinks = append(out.Sinks, Sink{
			Lat:      math.Round(s.Lat*reportPlaceRound) / reportPlaceRound,
			Lon:      math.Round(s.Lon*reportPlaceRound) / reportPlaceRound,
			JumpEnds: s.JumpEnds, Vessels: s.Vessels,
		})
	}
	touchesSink := func(ends [2][2]float64) bool {
		for _, s := range sinks {
			for _, p := range ends {
				if core.DistanceM(p[0], p[1], s.Lat, s.Lon) < sinkRadiusKm*1000 {
					return true
				}
			}
		}
		return false
	}
	inVyborg := func(lat, lon float64) bool {
		return lat >= vyborgMinLat && lat <= vyborgMaxLat && lon >= vyborgMinLon && lon <= vyborgMaxLon
	}

	patternVessels := map[string]map[int64]bool{}
	hit := func(name string, mmsi int64) {
		p := out.Patterns[name]
		p.Findings++
		out.Patterns[name] = p
		if patternVessels[name] == nil {
			patternVessels[name] = map[int64]bool{}
		}
		patternVessels[name][mmsi] = true
	}
	jumpsSeen := map[int64]int{}
	for i, a := range findings {
		e := evidence[i]
		ends, hasEnds := e.endpoints()
		if IsPriorityCode(a.Code) {
			hit(PatternPriority, a.MMSI)
		}
		if isJump(a.Code) {
			jumpsSeen[a.MMSI]++
			if jumpsSeen[a.MMSI] > 1 {
				hit(PatternJumpRepeat, a.MMSI)
			}
			if hasEnds && e.DistanceM > longJumpM {
				hit(PatternJumpOver100km, a.MMSI)
				if touchesSink(ends) {
					hit(PatternJumpTouchesSink, a.MMSI)
				}
			}
			if hasEnds && inVyborg(ends[0][0], ends[0][1]) && inVyborg(ends[1][0], ends[1][1]) {
				hit(PatternJumpVyborgBay, a.MMSI)
			}
		}
		if isGap(a.Code) && hasEnds {
			bad := false
			if e.GapS > gapLongS {
				hit(PatternGapOver2h, a.MMSI)
				bad = true
			}
			if e.SOGBeforeKn > gapBadSOGKn {
				hit(PatternGapBadSOG, a.MMSI)
				bad = true
			}
			if core.DistanceM(ends[0][0], ends[0][1], ends[1][0], ends[1][1]) < gapMinMovedKm*1000 {
				hit(PatternGapMovedUnder5km, a.MMSI)
				bad = true
			}
			if touchesSink(ends) {
				hit(PatternGapTouchesSink, a.MMSI)
				bad = true
			}
			if bad {
				hit(PatternGapFailsSanity, a.MMSI)
			}
			if e.CoverageMask != nil {
				if !*e.CoverageMask {
					hit(PatternGapNoCoverageMask, a.MMSI)
				}
			} else if e.CoverageOK != nil && *e.CoverageOK && e.CoverageFr != nil && *e.CoverageFr == 1 {
				hit(PatternGapNoCoverageMask, a.MMSI)
			}
			if v, ok := vessels[a.MMSI]; ok && v.ShipType != nil &&
				(*v.ShipType == 52 || (*v.ShipType >= 60 && *v.ShipType <= 69)) {
				hit(PatternGapPassengerOrTug, a.MMSI)
			}
		}
	}
	for name, p := range out.Patterns {
		p.Vessels = len(patternVessels[name])
		out.Patterns[name] = p
	}
	return out
}
