package scenario

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"ais-scope/internal/core"
	"ais-scope/internal/replay"
)

// codeSet returns the requirement's codes with PriorityMacro expanded.
func (r Requirement) codeSet() map[string]bool {
	out := map[string]bool{}
	for _, c := range r.Codes {
		if c == PriorityMacro {
			for _, p := range replay.PriorityCodes {
				out[p] = true
			}
			continue
		}
		out[c] = true
	}
	return out
}

// PendingFor returns the pending reason for mode, if any.
func (r Requirement) PendingFor(mode string) (string, bool) {
	if reason, ok := r.Pending[mode]; ok {
		return reason, true
	}
	reason, ok := r.Pending["*"]
	return reason, ok
}

func (r Requirement) bounds() (int, int) {
	lo, hi := 1, int(^uint(0)>>1)
	if r.Min != nil || r.Max != nil {
		lo = 0
	}
	if r.Min != nil {
		lo = *r.Min
	}
	if r.Max != nil {
		hi = *r.Max
	}
	return lo, hi
}

// Check reports whether findings satisfy the requirement, with a short
// explanation of the counts either way.
func (r Requirement) Check(f Fixture, findings []core.Anomaly) (bool, string) {
	codes := r.codeSet()
	lo, hi := r.bounds()
	counts := map[int64]int{}
	total := 0
	for _, a := range findings {
		if !codes[a.Code] || !r.matchesEvidence(a) {
			continue
		}
		if r.MMSI != 0 && a.MMSI != r.MMSI && a.RelatedMMSI != r.MMSI {
			continue
		}
		counts[a.MMSI]++
		total++
	}
	if !r.PerVessel {
		ok := total >= lo && total <= hi
		return ok, fmt.Sprintf("%d matching findings, want [%d, %s]", total, lo, maxString(hi))
	}
	ok := true
	parts := []string{}
	for _, v := range f.Vessels {
		n := counts[v.MMSI]
		if n < lo || n > hi {
			ok = false
		}
		parts = append(parts, fmt.Sprintf("%d:%d", v.MMSI, n))
	}
	return ok, fmt.Sprintf("per vessel %s, want each in [%d, %s]", strings.Join(parts, " "), lo, maxString(hi))
}

func (r Requirement) matchesEvidence(a core.Anomaly) bool {
	if len(r.Evidence) == 0 {
		return true
	}
	var ev map[string]any
	if err := json.Unmarshal(a.Evidence, &ev); err != nil {
		return false
	}
	for k, want := range r.Evidence {
		if fmt.Sprint(ev[k]) != fmt.Sprint(want) {
			return false
		}
	}
	return true
}

func maxString(hi int) string {
	if hi == int(^uint(0)>>1) {
		return "inf"
	}
	return fmt.Sprint(hi)
}

// Summary lists findings as "CODE@mmsi xN", sorted, for test logs.
func Summary(findings []core.Anomaly) string {
	counts := map[string]int{}
	for _, a := range findings {
		counts[fmt.Sprintf("%s@%d", a.Code, a.MMSI)]++
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s x%d", k, counts[k]))
	}
	if len(parts) == 0 {
		return "no findings"
	}
	return strings.Join(parts, ", ")
}
