// Package replay rebuilds the incident table from the positions kept in the
// database. It is used by the "reevaluate" command to bring databases written
// by older detector versions up to date with the present rules.
package replay

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"ais-scope/internal/core"
	"ais-scope/internal/detector"
	"ais-scope/internal/store"
)

// DefaultMaxFixes bounds a single migration. The store applies the same limit
// during live batch evaluation; a larger value needs an explicit flag.
const DefaultMaxFixes = 1_000_000

// Progress describes one update from a re-evaluation run. Total counts vessel
// tracks (the objects being re-evaluated), not individual findings.
type Progress struct {
	Done    int
	Total   int
	Fixes   int
	Elapsed time.Duration
}

// Reporter receives progress updates. It is called from the same goroutine as
// Run, so it must not block.
type Reporter func(Progress)

type Options struct {
	MaxFixes int
	DryRun   bool
	// Report asks Run to build a per-code and per-pattern Report comparing
	// the stored anomaly table with the re-evaluated findings.
	Report bool
	// LandMask enables the land detector, as WithLandMask does live.
	LandMask detector.LandMask
	// Coverage is the receiver coverage mask for the dark-gap rule; nil
	// treats everywhere as covered.
	Coverage detector.CoverageFunc
}

// Env is the context the detectors run in besides the tracks.
type Env struct {
	Land     detector.LandMask
	Coverage detector.CoverageFunc
	// Outages, when set, are ingest outages a gap must not overlap. Run
	// infers them from the stored fleet (detector.IngestOutagesFromTimes);
	// scenario fixtures leave them nil, since one vessel's blackout would
	// read as an outage.
	Outages detector.OutageFunc
}

type Result struct {
	Vessels int
	Fixes   int
	// Findings counts the rows the anomaly table holds afterwards (or would
	// hold, with DryRun): the re-evaluated findings plus Kept.
	Findings int
	// Kept counts stored live findings with a KeptCodes code that were kept
	// unchanged because their detectors cannot reproduce them.
	Kept      int
	Replaced  int
	FlagCodes int
	DryRun    bool
	Report    *Report
}

// Run re-evaluates every stored vessel track with the current detector set and
// replaces the anomaly table with the result. The detectors are pure functions
// of a complete track, so replaying the whole history does not need the RAM
// window the live ingester uses. Replacement is additive for KeptCodes: a
// live finding whose detector needs denser fixes than are stored is kept, so
// re-evaluation never deletes what it cannot reproduce.
func Run(ctx context.Context, st *store.Store, opts Options, report Reporter) (Result, error) {
	var result Result
	if opts.MaxFixes <= 0 {
		opts.MaxFixes = DefaultMaxFixes
	}
	result.DryRun = opts.DryRun

	stats, err := st.Stats(ctx)
	if err != nil {
		return result, fmt.Errorf("read store stats: %w", err)
	}
	result.Replaced = stats.Anomalies
	nextID, err := st.MaxIncidentID(ctx)
	if err != nil {
		return result, fmt.Errorf("read incident ids: %w", err)
	}

	// Ask for one extra row so a truncated load cannot silently migrate only
	// part of a large database.
	tracks, err := st.AllFixes(ctx, time.Time{}, time.Time{}, opts.MaxFixes+1)
	if err != nil {
		return result, fmt.Errorf("load positions: %w", err)
	}
	totalFixes := 0
	for _, fixes := range tracks {
		totalFixes += len(fixes)
	}
	if totalFixes > opts.MaxFixes {
		return result, fmt.Errorf("database has more than %d positions; increase -max-fixes", opts.MaxFixes)
	}

	ids := make([]int64, 0, len(tracks))
	for mmsi, fixes := range tracks {
		if mmsi == 0 || len(fixes) == 0 {
			continue
		}
		sort.Slice(fixes, func(i, j int) bool { return fixes[i].EventTS.Before(fixes[j].EventTS) })
		ids = append(ids, mmsi)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	result.Vessels = len(ids)
	result.Fixes = totalFixes

	anyIDs := make([]any, 0, len(ids))
	for _, id := range ids {
		anyIDs = append(anyIDs, id)
	}
	vessels, err := st.VesselsByMMSI(ctx, anyIDs)
	if err != nil {
		return result, fmt.Errorf("load vessel metadata: %w", err)
	}
	stored, err := st.Anomalies(ctx, time.Time{}, time.Time{}, math.MaxInt32)
	if err != nil {
		return result, fmt.Errorf("load stored anomalies: %w", err)
	}
	times := make([]time.Time, 0, totalFixes)
	for _, fixes := range tracks {
		for _, f := range fixes {
			times = append(times, f.EventTS)
		}
	}
	outages := detector.IngestOutagesFromTimes(times)
	times = nil
	env := Env{Land: opts.LandMask, Coverage: opts.Coverage, Outages: outages.Func()}
	findings := markReevaluated(evaluate(tracks, ids, vessels, env, report, totalFixes))
	kept := keptFindings(stored)
	written, flagCodes := assignIncidents(tracks, mergeKept(findings, kept), nextID)

	result.Findings = len(written)
	result.Kept = len(kept)
	result.FlagCodes = len(flagCodes)
	if opts.Report {
		// The rule output gets its own incident numbering, as if nothing had
		// been kept, so it can be compared with other rule versions.
		evaluated, _ := assignIncidents(tracks, append([]core.Anomaly(nil), findings...), nextID)
		rep := NewReport(result, stored, evaluated, written, vessels)
		result.Report = &rep
	}
	if opts.DryRun {
		return result, nil
	}
	n, err := st.ReplaceIncidents(ctx, written, flagCodes)
	if err != nil {
		return result, fmt.Errorf("replace incidents: %w", err)
	}
	result.Findings = n
	return result, nil
}

// Evaluate runs the same in-memory pipeline as Run over complete tracks:
// the per-vessel detector set, the fleet batch stage, alignment with the
// carrying fix, de-duplication and the live cooldown. Incident ids are not
// assigned. Tracks are sorted in place. It is the entry point for scenario
// tests, which have no store.
func Evaluate(tracks map[int64][]core.Fix, vessels map[int64]core.Vessel) []core.Anomaly {
	return EvaluateMask(tracks, vessels, nil)
}

// EvaluateMask is Evaluate with a land mask (nil disables the land rules).
func EvaluateMask(tracks map[int64][]core.Fix, vessels map[int64]core.Vessel, mask detector.LandMask) []core.Anomaly {
	return EvaluateEnv(tracks, vessels, Env{Land: mask})
}

// EvaluateEnv is Evaluate with masks and outages.
func EvaluateEnv(tracks map[int64][]core.Fix, vessels map[int64]core.Vessel, env Env) []core.Anomaly {
	ids := make([]int64, 0, len(tracks))
	for mmsi, fixes := range tracks {
		if mmsi == 0 || len(fixes) == 0 {
			continue
		}
		sort.Slice(fixes, func(i, j int) bool { return fixes[i].EventTS.Before(fixes[j].EventTS) })
		ids = append(ids, mmsi)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return evaluate(tracks, ids, vessels, env, nil, 0)
}

func evaluate(tracks map[int64][]core.Fix, ids []int64, vessels map[int64]core.Vessel,
	env Env, report Reporter, totalFixes int) []core.Anomaly {
	mask := env.Land
	start := time.Now()
	// Interference sees every fix first, in time order, as live does; the
	// other rules then skip the fixes it marked spoofed (plan step 6).
	interference := detector.NewInterference(detector.DefaultInterferenceConfig(), mask).KeepAll()
	findings := interference.Scan(tracks)
	set := detector.NewDefaultSet().WithInterference(interference).
		WithCoverage(env.Coverage).WithOutages(env.Outages)
	if mask != nil {
		set.WithLandMask(mask)
	}
	for i, mmsi := range ids {
		findings = append(findings, set.EvaluateClass(tracks[mmsi], detector.ClassOf(vessels[mmsi]))...)
		if report != nil {
			report(Progress{Done: i + 1, Total: len(ids), Fixes: totalFixes, Elapsed: time.Since(start)})
		}
	}
	// Cross-vessel findings need the whole fleet at once. They are deduplicated
	// against the per-vessel findings below, since the batch stage also runs
	// teleport detectors for its correlated-jump rule.
	// History mode: the whole stored history is one snapshot, so the pair
	// detectors must cover every pair's whole overlap (finding A7).
	batch := detector.NewDefaultBatch()
	batch.History = true
	batch.Interference = interference
	findings = append(findings, batch.Evaluate(tracks, vessels)...)
	return Finalise(tracks, findings)
}

// Finalise applies the post-detector rules shared by re-evaluation and the
// live buffer: every finding is placed on the fix that carried it, repeats are
// dropped, and the 60-minute teleport/simultaneous-position cooldown applies.
func Finalise(tracks map[int64][]core.Fix, findings []core.Anomaly) []core.Anomaly {
	findings = alignAndDeduplicate(tracks, findings)
	return applyCooldown(findings, 60*time.Minute)
}

type anomalyKey struct {
	mmsi    int64
	code    string
	version string
	started int64
	ended   int64
}

// alignAndDeduplicate places every finding on the stored fix that carried it,
// the same normalisation the live ingester applies, and drops findings the
// batch stage repeated from a per-vessel detector.
func alignAndDeduplicate(tracks map[int64][]core.Fix, findings []core.Anomaly) []core.Anomaly {
	aligned := make([]core.Anomaly, 0, len(findings))
	for _, a := range findings {
		if a.MMSI == 0 {
			// A regional finding (INTERFERENCE_ZONE) has no carrying fix.
			aligned = append(aligned, a)
			continue
		}
		fixes := tracks[a.MMSI]
		if len(fixes) == 0 {
			continue
		}
		i := sort.Search(len(fixes), func(i int) bool {
			return fixes[i].EventTS.After(a.EndedAt)
		}) - 1
		if i < 0 {
			i = 0
		}
		a.EndedAt = fixes[i].EventTS
		if a.StartedAt.After(a.EndedAt) {
			a.StartedAt = a.EndedAt
		}
		aligned = append(aligned, a)
	}
	sort.Slice(aligned, func(i, j int) bool {
		if aligned[i].MMSI != aligned[j].MMSI {
			return aligned[i].MMSI < aligned[j].MMSI
		}
		if !aligned[i].EndedAt.Equal(aligned[j].EndedAt) {
			return aligned[i].EndedAt.Before(aligned[j].EndedAt)
		}
		if aligned[i].Code != aligned[j].Code {
			return aligned[i].Code < aligned[j].Code
		}
		return aligned[i].StartedAt.Before(aligned[j].StartedAt)
	})
	seen := map[anomalyKey]bool{}
	out := aligned[:0]
	for _, a := range aligned {
		key := anomalyKey{a.MMSI, a.Code, a.DetectorVersion,
			a.StartedAt.UnixMilli(), a.EndedAt.UnixMilli()}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, a)
	}
	return out
}

// assignIncidents rebuilds incident ids and flag codes the way the live buffer
// does: a new id starts on the first finding of a new signature, and a stored
// clean position closes the previous incident.
func assignIncidents(tracks map[int64][]core.Fix, findings []core.Anomaly, nextID int64) ([]core.Anomaly, []store.FlagCodeUpdate) {
	byMMSI := map[int64][]int{}
	byFix := map[int64]map[int64][]int{}
	for i, a := range findings {
		byMMSI[a.MMSI] = append(byMMSI[a.MMSI], i)
		if byFix[a.MMSI] == nil {
			byFix[a.MMSI] = map[int64][]int{}
		}
		key := a.EndedAt.UnixMilli()
		byFix[a.MMSI][key] = append(byFix[a.MMSI][key], i)
	}

	// Iterate every stored track, not just tracks with findings. A vessel whose
	// old flags were removed by a rule change still needs its position flag
	// codes cleared, otherwise a restart would restore the obsolete flags.
	allMMSIs := make([]int64, 0, len(tracks))
	for mmsi := range tracks {
		allMMSIs = append(allMMSIs, mmsi)
	}
	sort.Slice(allMMSIs, func(i, j int) bool { return allMMSIs[i] < allMMSIs[j] })
	updates := []store.FlagCodeUpdate{}
	for _, mmsi := range allMMSIs {
		pending := ""
		clean := false
		flagged := false
		var current int64
		for _, fix := range tracks[mmsi] {
			atFix := byFix[mmsi][fix.EventTS.UnixMilli()]
			codes := map[string]bool{}
			for _, i := range atFix {
				codes[findings[i].Code] = true
			}
			signature := ""
			if len(codes) > 0 {
				list := make([]string, 0, len(codes))
				for code := range codes {
					list = append(list, code)
				}
				sort.Strings(list)
				signature = strings.Join(list, ",")
			}

			flagCode := ""
			switch {
			case signature != "":
				if clean || pending != signature {
					nextID++
					current = nextID
				}
				for _, i := range atFix {
					findings[i].IncidentID = current
				}
				clean = false
				pending = signature
				flagged = true
				flagCode = signature
			case flagged:
				clean = true
				pending = ""
			}
			if flagCode != fix.FlagCode {
				updates = append(updates, store.FlagCodeUpdate{
					MMSI: mmsi, EventTS: fix.EventTS, Code: flagCode,
				})
			}
		}
	}
	// A kept live finding can end on a fix that was never stored. It still
	// needs an incident of its own.
	for i := range findings {
		if findings[i].IncidentID == 0 {
			nextID++
			findings[i].IncidentID = nextID
		}
	}
	return findings, updates
}

// applyCooldown enforces the same 60-minute no-anomaly rule as the live
// traffic buffer. Teleport and simultaneous-position findings are suppressed
// until the vessel has been quiet for the full cooldown; any other emitted
// finding counts as anomalous activity and extends the quiet period.
func applyCooldown(findings []core.Anomaly, cooldown time.Duration) []core.Anomaly {
	if cooldown <= 0 {
		return findings
	}
	byMMSI := map[int64][]core.Anomaly{}
	for _, a := range findings {
		byMMSI[a.MMSI] = append(byMMSI[a.MMSI], a)
	}
	out := make([]core.Anomaly, 0, len(findings))
	for _, mmsi := range sortedMMSIs(byMMSI) {
		list := byMMSI[mmsi]
		sort.Slice(list, func(i, j int) bool {
			if !list[i].EndedAt.Equal(list[j].EndedAt) {
				return list[i].EndedAt.Before(list[j].EndedAt)
			}
			if !list[i].StartedAt.Equal(list[j].StartedAt) {
				return list[i].StartedAt.Before(list[j].StartedAt)
			}
			return list[i].Code < list[j].Code
		})
		var lastAnomaly time.Time
		cooling := false
		for _, a := range list {
			key := cooldownFamily(a)
			if lastAnomaly.IsZero() || !a.EndedAt.Before(lastAnomaly.Add(cooldown)) {
				cooling = false
			}
			if key != "" && cooling {
				// Suppressed cooldown-family findings still count as anomalous
				// activity, extending the quiet period required to reopen.
				lastAnomaly = a.EndedAt
				continue
			}
			out = append(out, a)
			lastAnomaly = a.EndedAt
			if key != "" {
				cooling = true
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].MMSI != out[j].MMSI {
			return out[i].MMSI < out[j].MMSI
		}
		if !out[i].EndedAt.Equal(out[j].EndedAt) {
			return out[i].EndedAt.Before(out[j].EndedAt)
		}
		if out[i].Code != out[j].Code {
			return out[i].Code < out[j].Code
		}
		return out[i].StartedAt.Before(out[j].StartedAt)
	})
	return out
}

func cooldownFamily(a core.Anomaly) string {
	switch {
	case a.Code == "MMSI_SIMULTANEOUS_POSITIONS":
		return "simultaneous"
	case a.Code == "TELEPORT":
		return "teleport"
	case a.Code == "POSITION_OUTLIER" && a.DetectorVersion == detector.TeleportVersion:
		return "teleport"
	default:
		return ""
	}
}

func sortedMMSIs[T any](m map[int64][]T) []int64 {
	out := make([]int64, 0, len(m))
	for key := range m {
		out = append(out, key)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}
