package detector

import (
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"ais-scope/internal/core"
)

const (
	CorrelatedJumpsDetector = "correlated_jumps"
	CorrelatedJumpsVersion  = "correlated_jumps-v0.1"
)

type CorrelatedJumpsConfig struct {
	Window        time.Duration
	SourceRadiusM float64
	TargetRadiusM float64
	MinSamples    int
	MinVessels    int
}

func DefaultCorrelatedJumpsConfig() CorrelatedJumpsConfig {
	return CorrelatedJumpsConfig{
		Window:        30 * time.Minute,
		SourceRadiusM: 10000,
		TargetRadiusM: 100,
		MinSamples:    3,
		MinVessels:    3,
	}
}

// TeleportEvent is one per-vessel teleport finding. It is the input to the
// cross-vessel clustering stage.
type TeleportEvent struct {
	MMSI      int64
	StartedAt time.Time
	EndedAt   time.Time
	FromLat   float64
	FromLon   float64
	ToLat     float64
	ToLon     float64
	Severity  float64
}

type CorrelatedJumps struct{ cfg CorrelatedJumpsConfig }

func NewCorrelatedJumps(cfg CorrelatedJumpsConfig) *CorrelatedJumps {
	if cfg.Window <= 0 {
		cfg = DefaultCorrelatedJumpsConfig()
	}
	if cfg.MinSamples < 2 {
		cfg.MinSamples = DefaultCorrelatedJumpsConfig().MinSamples
	}
	if cfg.MinVessels < 2 {
		cfg.MinVessels = DefaultCorrelatedJumpsConfig().MinVessels
	}
	return &CorrelatedJumps{cfg: cfg}
}

// EvaluateAnomalies converts teleport detector output into cross-vessel input.
func (d *CorrelatedJumps) EvaluateAnomalies(anomalies []core.Anomaly) []core.Anomaly {
	events := []TeleportEvent{}
	for _, a := range anomalies {
		if a.Code != "TELEPORT" {
			continue
		}
		var fields map[string]any
		if err := json.Unmarshal(a.Evidence, &fields); err != nil {
			continue
		}
		fromLat, ok1 := numberField(fields, "from_lat")
		fromLon, ok2 := numberField(fields, "from_lon")
		toLat, ok3 := numberField(fields, "to_lat")
		toLon, ok4 := numberField(fields, "to_lon")
		if !ok1 || !ok2 || !ok3 || !ok4 {
			continue
		}
		events = append(events, TeleportEvent{
			MMSI:      a.MMSI,
			StartedAt: a.StartedAt,
			EndedAt:   a.EndedAt,
			FromLat:   fromLat,
			FromLon:   fromLon,
			ToLat:     toLat,
			ToLon:     toLon,
			Severity:  a.Severity,
		})
	}
	return d.Evaluate(events)
}

func numberField(fields map[string]any, key string) (float64, bool) {
	v, ok := fields[key]
	if !ok {
		return 0, false
	}
	switch value := v.(type) {
	case float64:
		return value, true
	case int:
		return float64(value), true
	}
	return 0, false
}

// Evaluate clusters teleport source and target points inside a sliding time
// window. The output is one area-level review item, not one flag per vessel.
func (d *CorrelatedJumps) Evaluate(events []TeleportEvent) []core.Anomaly {
	sort.Slice(events, func(i, j int) bool { return events[i].EndedAt.Before(events[j].EndedAt) })
	out := []core.Anomaly{}
	seen := map[string]bool{}
	for i := range events {
		window := []TeleportEvent{}
		for j := i; j < len(events) && events[j].EndedAt.Sub(events[i].EndedAt) <= d.cfg.Window; j++ {
			window = append(window, events[j])
		}
		if len(window) < d.cfg.MinSamples {
			continue
		}
		sources := clusterTeleportPoints(window, d.cfg.SourceRadiusM, d.cfg.MinSamples, true)
		targets := clusterTeleportPoints(window, d.cfg.TargetRadiusM, d.cfg.MinSamples, false)
		pairs := map[[2]int][]int{}
		for index := range window {
			source, target := sources[index], targets[index]
			if source < 0 || target < 0 {
				continue
			}
			pairs[[2]int{source, target}] = append(pairs[[2]int{source, target}], index)
		}
		for _, indexes := range pairs {
			vessels := map[int64]bool{}
			maxSeverity := 0.0
			for _, index := range indexes {
				vessels[window[index].MMSI] = true
				maxSeverity = mathMax(maxSeverity, window[index].Severity)
			}
			if len(vessels) < d.cfg.MinVessels {
				continue
			}
			mmsis := make([]int64, 0, len(vessels))
			for mmsi := range vessels {
				mmsis = append(mmsis, mmsi)
			}
			sort.Slice(mmsis, func(i, j int) bool { return mmsis[i] < mmsis[j] })
			key := fmt.Sprint(mmsis)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, d.finding(window, indexes, mmsis, maxSeverity))
		}
	}
	return out
}

func (d *CorrelatedJumps) finding(window []TeleportEvent, indexes []int, mmsis []int64, maxSeverity float64) core.Anomaly {
	start := window[indexes[0]].EndedAt
	end := start
	source := map[string]float64{"lat": 0, "lon": 0}
	target := map[string]float64{"lat": 0, "lon": 0}
	for _, index := range indexes {
		event := window[index]
		if event.EndedAt.Before(start) {
			start = event.EndedAt
		}
		if event.EndedAt.After(end) {
			end = event.EndedAt
		}
		source["lat"] += event.FromLat
		source["lon"] += event.FromLon
		target["lat"] += event.ToLat
		target["lon"] += event.ToLon
	}
	n := float64(len(indexes))
	source["lat"], source["lon"] = round(source["lat"]/n, 5), round(source["lon"]/n, 5)
	target["lat"], target["lon"] = round(target["lat"]/n, 5), round(target["lon"]/n, 5)
	sourceRadius, targetRadius := 0.0, 0.0
	for _, index := range indexes {
		event := window[index]
		sourceRadius = mathMax(sourceRadius, core.DistanceM(event.FromLat, event.FromLon, source["lat"], source["lon"]))
		targetRadius = mathMax(targetRadius, core.DistanceM(event.ToLat, event.ToLon, target["lat"], target["lon"]))
	}
	evidence := map[string]any{
		"vessel_count":    len(mmsis),
		"sample_mmsis":    mmsis,
		"source_centroid": source,
		"target_centroid": target,
		"source_radius_m": round(sourceRadius, 1),
		"target_radius_m": round(targetRadius, 1),
		"time_span_s":     round(end.Sub(start).Seconds(), 1),
		"caveat":          "possible GNSS interference or spoofing; not a determination about any individual ship",
	}
	anchorEvidence(evidence, source["lat"], source["lon"], target["lat"], target["lon"])
	severity := mathMax(0.85, maxSeverity)
	summary := fmt.Sprintf("%d vessels jumped between the same source and target areas within %s; possible GNSS interference",
		len(mmsis), formatDuration(end.Sub(start).Seconds()))
	anomaly := makeAnomaly(mmsis[0], "CORRELATED_POSITION_JUMPS", CorrelatedJumpsVersion,
		start, end, severity, 0.85, summary, evidence)
	return anomaly
}

// clusterTeleportPoints is a single-link clustering pass (DBSCAN with
// min_samples, where every sample is a core point). It is deterministic and
// sufficient for the small event windows used here.
func clusterTeleportPoints(events []TeleportEvent, radiusM float64, minSamples int, from bool) []int {
	parent := make([]int, len(events))
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(i int) int {
		if parent[i] != i {
			parent[i] = find(parent[i])
		}
		return parent[i]
	}
	for i := range events {
		for j := i + 1; j < len(events); j++ {
			var d float64
			if from {
				d = core.DistanceM(events[i].FromLat, events[i].FromLon, events[j].FromLat, events[j].FromLon)
			} else {
				d = core.DistanceM(events[i].ToLat, events[i].ToLon, events[j].ToLat, events[j].ToLon)
			}
			if d <= radiusM {
				a, b := find(i), find(j)
				if a != b {
					parent[a] = b
				}
			}
		}
	}
	counts := map[int]int{}
	for i := range events {
		counts[find(i)]++
	}
	out := make([]int, len(events))
	for i := range events {
		if counts[find(i)] >= minSamples {
			out[i] = find(i)
		} else {
			out[i] = -1
		}
	}
	return out
}

func mathMax(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}
