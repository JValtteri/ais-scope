//go:build race

package traffic

import "time"

// The race detector dominates per-call cost, so the budget is only a coarse
// smoke check in race builds.
const playbackBucketBudget = 2 * time.Second
