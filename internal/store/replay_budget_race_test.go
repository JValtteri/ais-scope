//go:build race

package store

import "time"

// The race detector dominates per-call cost, so timing is only a coarse smoke
// check in race builds. The snapshot rebuild assertion still runs in both
// configurations.
const replayLookupBudget = 200 * time.Millisecond
