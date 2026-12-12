package replay

import (
	"encoding/json"
	"sort"

	"ais-scope/internal/core"
)

// KeptCodes are the finding codes whose detectors cannot reproduce a live
// finding from stored positions (finding A3 in
// docs/plans/detect-rule-tuning.md). Stored history is mostly one fix per
// 10 min, and every one of these rules needs denser fixes:
//
//   - SUSPECTED_COLLISION: interpolates only across fix gaps of at most 60 s.
//   - ENCOUNTER: resamples only across fix gaps of at most 5 min.
//   - SPEED_DROP, SPEED_SPIKE, SPEED_INCONSISTENT_WITH_TRACK: at least 3
//     fixes within 5 min.
//   - ANCHOR_DROP: a stop within 15 min, then 3 fixes and corroboration
//     within 30 min.
//   - SIDESLIP, HEADING_OFFSET_PERSISTENT: at least 5 fixes within 10 min.
//   - MOTION_SPEED_MISMATCH, MOTION_DIRECTION_MISMATCH: at least 5 fixes
//     within 10 min, no gap over 2 min.
//   - MMSI_SIMULTANEOUS_POSITIONS: two clusters of at least 2 fixes each
//     within 10 min.
//
// Re-evaluation never deletes a stored finding with one of these codes that
// it did not write itself. It still runs their detectors and adds what they
// find, marked with the evidence key ReevaluatedKey, so the next
// re-evaluation can replace its own earlier output when rules change. Every
// other code is rebuilt from the stored positions alone.
var KeptCodes = []string{
	"SUSPECTED_COLLISION",
	"ENCOUNTER",
	"SPEED_DROP",
	"SPEED_SPIKE",
	"SPEED_INCONSISTENT_WITH_TRACK",
	"ANCHOR_DROP",
	"SIDESLIP",
	"HEADING_OFFSET_PERSISTENT",
	"MOTION_SPEED_MISMATCH",
	"MOTION_DIRECTION_MISMATCH",
	"MMSI_SIMULTANEOUS_POSITIONS",
}

// ReevaluatedKey marks, in the evidence, a kept-code finding that
// re-evaluation produced. Such a row is replaced by the next re-evaluation;
// a row without it came from live detection and is kept.
const ReevaluatedKey = "reevaluated"

// IsKeptCode reports whether code is one of KeptCodes.
func IsKeptCode(code string) bool {
	for _, c := range KeptCodes {
		if c == code {
			return true
		}
	}
	return false
}

// isReevaluated reports whether a stored finding carries ReevaluatedKey.
func isReevaluated(a core.Anomaly) bool {
	var evidence map[string]json.RawMessage
	if err := json.Unmarshal(a.Evidence, &evidence); err != nil {
		return false
	}
	_, ok := evidence[ReevaluatedKey]
	return ok
}

// markReevaluated adds ReevaluatedKey to the evidence of every kept-code
// finding. Other codes are rebuilt on every run and need no mark.
func markReevaluated(findings []core.Anomaly) []core.Anomaly {
	for i, a := range findings {
		if !IsKeptCode(a.Code) {
			continue
		}
		evidence := map[string]any{}
		if len(a.Evidence) > 0 {
			if err := json.Unmarshal(a.Evidence, &evidence); err != nil {
				evidence = map[string]any{"original_evidence": string(a.Evidence)}
			}
		}
		evidence[ReevaluatedKey] = true
		raw, err := json.Marshal(evidence)
		if err != nil {
			continue
		}
		findings[i].Evidence = raw
	}
	return findings
}

// keptFindings selects the stored findings that re-evaluation must keep:
// kept codes that live detection wrote. Their row id and incident id are
// cleared, because the merged set is renumbered; nothing else changes.
func keptFindings(stored []core.Anomaly) []core.Anomaly {
	out := []core.Anomaly{}
	for _, a := range stored {
		if !IsKeptCode(a.Code) || isReevaluated(a) {
			continue
		}
		a.ID = 0
		a.IncidentID = 0
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].MMSI != out[j].MMSI {
			return out[i].MMSI < out[j].MMSI
		}
		if !out[i].EndedAt.Equal(out[j].EndedAt) {
			return out[i].EndedAt.Before(out[j].EndedAt)
		}
		return out[i].Code < out[j].Code
	})
	return out
}

type keptKey struct {
	mmsi, related int64
	code          string
	started       int64
}

// mergeKept adds the kept stored findings to the re-evaluated ones. A
// re-evaluated finding that reproduces a kept one (same vessel, pair, code
// and start) is dropped, so the live original wins.
func mergeKept(findings, kept []core.Anomaly) []core.Anomaly {
	have := map[keptKey]bool{}
	for _, a := range kept {
		have[keptKey{a.MMSI, a.RelatedMMSI, a.Code, a.StartedAt.UnixMilli()}] = true
	}
	out := make([]core.Anomaly, 0, len(findings)+len(kept))
	for _, a := range findings {
		if have[keptKey{a.MMSI, a.RelatedMMSI, a.Code, a.StartedAt.UnixMilli()}] {
			continue
		}
		out = append(out, a)
	}
	return append(out, kept...)
}
