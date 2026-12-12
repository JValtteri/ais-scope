//go:build !race

package traffic

import "time"

// playbackBucketBudget bounds the average cost of one distinct replay bucket
// (plan gate: <= 2 ms on x86). The replay index answers the fixture in about
// 0.4 ms; the old SQLite replay-snapshot path took ~11 ms.
const playbackBucketBudget = 2 * time.Millisecond
const raceEnabled = false
