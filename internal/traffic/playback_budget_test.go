//go:build !race

package traffic

import "time"

// playbackBucketBudget bounds the average cost of one distinct replay bucket.
// The SQLite replay-snapshot path costs tens of milliseconds per bucket on
// x86 (see docs/plans/perf-pi-playback.md); this guard only catches further
// regressions until the in-memory replay index lands.
const playbackBucketBudget = 100 * time.Millisecond
