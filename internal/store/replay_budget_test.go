//go:build !race

package store

import "time"

// Normal builds use the production-relevant budget; the old full-window query
// measured ~27ms on the benchmark fixture.
const replayLookupBudget = 20 * time.Millisecond
