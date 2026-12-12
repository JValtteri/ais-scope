package traffic

// Evidence windows (plan step 3 in docs/plans/detect-rule-tuning.md).
//
// Stored history is mostly one fix per 10 minutes, too sparse for anyone to
// check a collision, encounter, speed change or sideslip afterwards, and too
// sparse for reevaluate to reproduce it. When such a finding fires live, the
// raw fixes from EvidenceMargin before it to EvidenceMargin after it are
// written to the store at full resolution, for both vessels of a pair
// finding: the earlier ones from the high-resolution ring at once, the later
// ones as they arrive.

import (
	"context"
	"time"

	"ais-scope/internal/core"
	"ais-scope/internal/replay"
)

// EvidenceMargin is how far either side of a finding the raw fixes are kept.
const EvidenceMargin = 30 * time.Minute

// evidenceCode reports whether a finding gets an evidence window: the
// user's priority events, and the codes whose detectors need denser fixes
// than the store otherwise keeps (replay.KeptCodes).
func evidenceCode(code string) bool {
	return replay.IsPriorityCode(code) || replay.IsKeptCode(code)
}

// persistEvidenceLocked writes the evidence windows opened by found, and f
// itself if its vessel is inside an open window. It returns how many fixes
// it wrote.
func (b *Buffer) persistEvidenceLocked(ctx context.Context, f core.Fix, found []core.Anomaly) (int, error) {
	now := f.EventTS.UnixMilli()
	fixes := []core.Fix{}
	for _, a := range found {
		if !evidenceCode(a.Code) {
			continue
		}
		from := a.StartedAt.Add(-EvidenceMargin).UnixMilli()
		until := a.EndedAt.Add(EvidenceMargin).UnixMilli()
		for _, mmsi := range []int64{f.MMSI, a.MMSI, a.RelatedMMSI} {
			t := b.hires.tracks[mmsi]
			if mmsi == 0 || t == nil {
				continue
			}
			if until > t.evidenceUntil {
				t.evidenceUntil = until
			}
			// f is written below with its flag code; skip its lossy copy.
			skip := int64(-1 << 62)
			if mmsi == f.MMSI {
				skip = now
			}
			fixes = append(fixes, b.hires.unpersisted(mmsi, from, now, skip, f.Source)...)
		}
	}
	if t := b.hires.tracks[f.MMSI]; t != nil && now <= t.evidenceUntil {
		ts := now
		if i := t.fixes.Search(ts); i > 0 && t.fixes.At(i-1).TS == ts && t.extra[i-1].bits&hiresPersisted == 0 {
			fixes = append(fixes, f)
		}
	}
	if len(fixes) == 0 {
		return 0, nil
	}
	if err := b.writeFixesLocked(ctx, fixes); err != nil {
		return 0, err
	}
	return len(fixes), nil
}
