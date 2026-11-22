package detector

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"ais-scope/internal/core"
)

const (
	IdentityDetector = "identity"
	IdentityVersion  = "identity-v0.1"
)

type IdentityConfig struct {
	SimultaneousDistanceM float64
	SimultaneousWindow    time.Duration
	MinFixesPerCluster    int
	ClusterRadiusM        float64
	DimensionChangePct    float64
	StaticChangeGap       time.Duration
}

func DefaultIdentityConfig() IdentityConfig {
	return IdentityConfig{
		SimultaneousDistanceM: 50000,
		SimultaneousWindow:    10 * time.Minute,
		MinFixesPerCluster:    2,
		ClusterRadiusM:        5000,
		DimensionChangePct:    20,
		StaticChangeGap:       6 * time.Hour,
	}
}

type Identity struct{ cfg IdentityConfig }

func NewIdentity(cfg IdentityConfig) *Identity {
	if cfg.SimultaneousWindow <= 0 {
		cfg = DefaultIdentityConfig()
	}
	if cfg.MinFixesPerCluster < 2 {
		cfg.MinFixesPerCluster = DefaultIdentityConfig().MinFixesPerCluster
	}
	return &Identity{cfg: cfg}
}

// Evaluate detects one MMSI reported from two separated positions at nearly
// the same time. It works on a single vessel's track.
func (d *Identity) Evaluate(fixes []core.Fix) []core.Anomaly {
	out := []core.Anomaly{}
	mmsi := int64(0)
	for _, f := range fixes {
		if f.MMSI != 0 {
			mmsi = f.MMSI
			break
		}
	}
	if mmsi == 0 {
		return out
	}
	tr := sortedFixes(fixes)
	seen := map[string]bool{}
	for i := range tr {
		window := []core.Fix{}
		for j := i; j < len(tr) && tr[j].EventTS.Sub(tr[i].EventTS) <= d.cfg.SimultaneousWindow; j++ {
			window = append(window, tr[j])
		}
		if len(window) < 2*d.cfg.MinFixesPerCluster {
			continue
		}
		clusters := clusterFixes(window, d.cfg.ClusterRadiusM)
		for x := 0; x < len(clusters); x++ {
			if len(clusters[x]) < d.cfg.MinFixesPerCluster {
				continue
			}
			for y := x + 1; y < len(clusters); y++ {
				if len(clusters[y]) < d.cfg.MinFixesPerCluster {
					continue
				}
				separation := clusterSeparationM(clusters[x], clusters[y])
				if separation <= d.cfg.SimultaneousDistanceM {
					continue
				}
				key := simultaneousKey(clusters[x], clusters[y])
				if seen[key] {
					continue
				}
				seen[key] = true
				out = append(out, d.simultaneousFinding(mmsi, clusters[x], clusters[y], separation))
			}
		}
	}
	return out
}

// EvaluateFleet adds cross-vessel identity checks to the per-track result.
func (d *Identity) EvaluateFleet(tracks map[int64][]core.Fix, vessels map[int64]core.Vessel) []core.Anomaly {
	out := []core.Anomaly{}
	for mmsi, fixes := range tracks {
		for _, a := range d.Evaluate(fixes) {
			a.MMSI = mmsi
			out = append(out, a)
		}
	}
	byIMO := map[int64][]core.VesselPosition{}
	for _, v := range vessels {
		if v.IMO == nil || *v.IMO <= 0 {
			continue
		}
		fixes := tracks[v.MMSI]
		if len(fixes) == 0 {
			continue
		}
		sorted := sortedFixes(fixes)
		byIMO[*v.IMO] = append(byIMO[*v.IMO], core.VesselPosition{Vessel: v, Fix: sorted[len(sorted)-1]})
	}
	for _, group := range byIMO {
		sort.Slice(group, func(i, j int) bool { return group[i].Vessel.MMSI < group[j].Vessel.MMSI })
		for i := 0; i < len(group); i++ {
			for j := i + 1; j < len(group); j++ {
				a, b := group[i], group[j]
				if math.Abs(a.Fix.EventTS.Sub(b.Fix.EventTS).Seconds()) > d.cfg.SimultaneousWindow.Seconds() {
					continue
				}
				distanceM := core.DistanceM(a.Fix.Lat, a.Fix.Lon, b.Fix.Lat, b.Fix.Lon)
				if distanceM <= d.cfg.SimultaneousDistanceM {
					continue
				}
				evidence := map[string]any{
					"imo":          *a.Vessel.IMO,
					"mmsi_a":       a.Vessel.MMSI,
					"mmsi_b":       b.Vessel.MMSI,
					"distance_km":  round(distanceM/1000, 2),
					"time_delta_s": round(math.Abs(a.Fix.EventTS.Sub(b.Fix.EventTS).Seconds()), 1),
				}
				anchorEvidence(evidence, a.Fix.Lat, a.Fix.Lon, b.Fix.Lat, b.Fix.Lon)
				summary := fmt.Sprintf("MMSIs %d and %d report IMO %d in different places at the same time",
					a.Vessel.MMSI, b.Vessel.MMSI, *a.Vessel.IMO)
				out = append(out, makeAnomaly(a.Vessel.MMSI, "IMO_CONFLICT", IdentityVersion,
					a.Fix.EventTS, b.Fix.EventTS, 0.75, 0.75, summary, evidence))
				out[len(out)-1].RelatedMMSI = b.Vessel.MMSI
			}
		}
	}
	return out
}

// EvaluateVessel checks static identity fields for a mid-voyage update.
func (d *Identity) EvaluateVessel(previous, current core.Vessel) []core.Anomaly {
	return d.EvaluateVesselChange(previous, current, 0, false)
}

// EvaluateVesselChange is EvaluateVessel with the gap and port context needed
// to decide whether a static change is plausible.
func (d *Identity) EvaluateVesselChange(previous, current core.Vessel, gap time.Duration, inPort bool) []core.Anomaly {
	out := []core.Anomaly{}
	evidenceBase := map[string]any{
		"mmsi":       current.MMSI,
		"gap_s":      round(gap.Seconds(), 1),
		"in_port":    inPort,
		"updated_at": current.UpdatedAt,
	}
	start := current.UpdatedAt
	if previous.UpdatedAt.Before(start) {
		start = previous.UpdatedAt
	}
	add := func(code string, severity float64, detail map[string]any) {
		evidence := map[string]any{}
		for k, v := range evidenceBase {
			evidence[k] = v
		}
		for k, v := range detail {
			evidence[k] = v
		}
		out = append(out, makeAnomaly(current.MMSI, code, IdentityVersion,
			start, current.UpdatedAt, severity, 0.6, identitySummary(code, detail), evidence))
	}

	if current.IMO != nil && !validIMO(*current.IMO) {
		add("IMO_INVALID", 0.30, map[string]any{"imo": *current.IMO, "check": "imo_checksum"})
	}
	if country := core.CountryFromMMSI(current.MMSI); country.ISO2 != "" && flagMatches(current.Flag, country) == false {
		add("MID_MISMATCH", 0.35, map[string]any{
			"flag": current.Flag, "mid_country": country.Name, "mid_iso2": country.ISO2,
		})
	}
	if changed, detail := dimensionsChanged(previous, current, d.cfg.DimensionChangePct); changed {
		add("DIMENSIONS_CHANGED", 0.40, detail)
	}
	if previous.ShipType != nil && current.ShipType != nil && *previous.ShipType != *current.ShipType {
		add("TYPE_CHANGED", 0.45, map[string]any{
			"previous_type": *previous.ShipType, "current_type": *current.ShipType,
		})
	}
	if gap < d.cfg.StaticChangeGap && !inPort {
		if previous.Name != "" && current.Name != "" && !strings.EqualFold(previous.Name, current.Name) {
			add("IDENTITY_CHANGED", 0.40, map[string]any{
				"field": "name", "previous": previous.Name, "current": current.Name,
			})
		}
		if previous.CallSign != "" && current.CallSign != "" && !strings.EqualFold(previous.CallSign, current.CallSign) {
			add("IDENTITY_CHANGED", 0.40, map[string]any{
				"field": "call_sign", "previous": previous.CallSign, "current": current.CallSign,
			})
		}
	}
	return out
}

func identitySummary(code string, detail map[string]any) string {
	switch code {
	case "IMO_INVALID":
		return fmt.Sprintf("IMO %v has an invalid check digit", detail["imo"])
	case "MID_MISMATCH":
		return fmt.Sprintf("MMSI MID indicates %v but flag is %v", detail["mid_country"], detail["flag"])
	case "DIMENSIONS_CHANGED":
		return "Reported vessel dimensions changed mid-voyage"
	case "TYPE_CHANGED":
		return "Reported ship type changed mid-voyage"
	default:
		return fmt.Sprintf("Identity field %v changed without a port call", detail["field"])
	}
}

func flagMatches(flag string, country core.Country) bool {
	flag = strings.TrimSpace(strings.ToUpper(flag))
	if flag == "" || flag == "??" {
		return true
	}
	if len(flag) == 2 {
		return flag == country.ISO2
	}
	return strings.EqualFold(flag, country.Name)
}

func dimensionsChanged(previous, current core.Vessel, pct float64) (bool, map[string]any) {
	detail := map[string]any{}
	changed := false
	pairs := []struct {
		name string
		old  *float64
		new  *float64
	}{
		{"length_m", previous.LengthM, current.LengthM},
		{"beam_m", previous.BeamM, current.BeamM},
		{"draught_m", previous.DraughtM, current.DraughtM},
	}
	for _, pair := range pairs {
		if pair.old == nil || pair.new == nil {
			continue
		}
		base := math.Max(1, math.Abs(*pair.old))
		deltaPct := math.Abs(*pair.new-*pair.old) / base * 100
		if deltaPct > pct {
			changed = true
			detail[pair.name+"_previous"] = *pair.old
			detail[pair.name+"_current"] = *pair.new
			detail[pair.name+"_change_pct"] = round(deltaPct, 1)
		}
	}
	return changed, detail
}

func (d *Identity) simultaneousFinding(mmsi int64, a, b []core.Fix, separationM float64) core.Anomaly {
	start := a[0].EventTS
	end := a[0].EventTS
	times := []any{}
	for _, group := range [][]core.Fix{a, b} {
		for _, f := range group {
			if f.EventTS.Before(start) {
				start = f.EventTS
			}
			if f.EventTS.After(end) {
				end = f.EventTS
			}
			times = append(times, f.EventTS.UTC().Format(time.RFC3339))
		}
	}
	source := centroid(a)
	target := centroid(b)
	evidence := map[string]any{
		"distance_km":       round(separationM/1000, 2),
		"window_s":          round(end.Sub(start).Seconds(), 1),
		"cluster_a":         source,
		"cluster_b":         target,
		"fix_counts":        []int{len(a), len(b)},
		"alternating_times": times,
	}
	anchorEvidence(evidence, source["lat"], source["lon"], target["lat"], target["lon"])
	summary := fmt.Sprintf("MMSI reported from two positions %.1f km apart within %s",
		separationM/1000, formatDuration(end.Sub(start).Seconds()))
	return makeAnomaly(mmsi, "MMSI_SIMULTANEOUS_POSITIONS", IdentityVersion,
		start, end, 0.85, 0.8, summary, evidence)
}

func centroid(fixes []core.Fix) map[string]float64 {
	if len(fixes) == 0 {
		return map[string]float64{"lat": 0, "lon": 0}
	}
	lat, lon := 0.0, 0.0
	for _, f := range fixes {
		lat += f.Lat
		lon += f.Lon
	}
	return map[string]float64{"lat": round(lat/float64(len(fixes)), 5), "lon": round(lon/float64(len(fixes)), 5)}
}

func clusterFixes(fixes []core.Fix, radiusM float64) [][]core.Fix {
	parent := make([]int, len(fixes))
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
	for i := 0; i < len(fixes); i++ {
		for j := i + 1; j < len(fixes); j++ {
			if core.DistanceM(fixes[i].Lat, fixes[i].Lon, fixes[j].Lat, fixes[j].Lon) <= radiusM {
				pi, pj := find(i), find(j)
				if pi != pj {
					parent[pi] = pj
				}
			}
		}
	}
	groups := map[int][]core.Fix{}
	for i := range fixes {
		root := find(i)
		groups[root] = append(groups[root], fixes[i])
	}
	out := [][]core.Fix{}
	for _, group := range groups {
		out = append(out, sortedFixes(group))
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return out[i][0].EventTS.Before(out[j][0].EventTS)
	})
	return out
}

func clusterSeparationM(a, b []core.Fix) float64 {
	maxDistance := 0.0
	for _, x := range a {
		for _, y := range b {
			if d := core.DistanceM(x.Lat, x.Lon, y.Lat, y.Lon); d > maxDistance {
				maxDistance = d
			}
		}
	}
	return maxDistance
}

func simultaneousKey(a, b []core.Fix) string {
	first := a[0].EventTS.Unix() / 60
	second := b[0].EventTS.Unix() / 60
	if first > second {
		first, second = second, first
	}
	return fmt.Sprintf("%d:%d", first, second)
}
