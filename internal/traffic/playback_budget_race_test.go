//go:build race

package traffic

import "time"

// The race detector dominates per-call cost, so the budget is only a coarse
// smoke check in race builds. The no-write assertion still runs.
const playbackBucketBudget = 50 * time.Millisecond
const raceEnabled = true
