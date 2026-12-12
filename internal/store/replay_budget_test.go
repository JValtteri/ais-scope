//go:build !race

package store

import "time"

// The read-only historical query is the fallback for times older than the
// traffic package's replay index. Its cost grows with the stored history, so
// this only guards against a pathological plan on the 5,000-row fixture.
const replayLookupBudget = 20 * time.Millisecond
