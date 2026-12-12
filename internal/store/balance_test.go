package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"ais-scope/internal/core"
)

// The flagged-share recount behind /health runs at every capped prune, and
// the Pi's anomaly table holds ~13k findings with their evidence. The query
// must read only indexes, never the anomaly or position rows (ticket 09).
func TestHistoryBalanceReadsOnlyIndexes(t *testing.T) {
	st := newTestStore(t, 10<<20, 24*time.Hour)
	rows, err := st.db.QueryContext(context.Background(), "EXPLAIN QUERY PLAN "+historyBalanceQuery)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	for _, step := range plan {
		if (strings.HasPrefix(step, "SCAN anomaly") || strings.HasPrefix(step, "SCAN position")) &&
			!strings.Contains(step, "COVERING INDEX") {
			t.Fatalf("balance query scans a table: %q\nplan:\n%s", step, strings.Join(plan, "\n"))
		}
	}
}

// The recount must keep its meaning: a pair finding's related vessel counts
// as flagged, and the oldest flagged and unflagged fixes are reported.
func TestHistoryBalanceCountsRelatedVessels(t *testing.T) {
	st := newTestStore(t, 10<<20, 1000*time.Hour)
	ctx := context.Background()
	var fixes []core.Fix
	for i := 0; i < 5; i++ {
		fixes = append(fixes,
			sampleFix(230000001, time.Duration(i)*time.Hour, 60, 24),   // subject
			sampleFix(230000002, time.Duration(i+1)*time.Hour, 60, 25), // related
			sampleFix(230000003, time.Duration(i+2)*time.Hour, 60, 26)) // unflagged
	}
	if _, err := st.UpsertFixes(ctx, fixes); err != nil {
		t.Fatal(err)
	}
	pair := testAnomaly(230000001, fixes[0].EventTS, "SUSPECTED_COLLISION")
	pair.RelatedMMSI = 230000002
	if _, err := st.UpsertAnomalies(ctx, []core.Anomaly{pair}); err != nil {
		t.Fatal(err)
	}
	bal, err := st.historyBalance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if bal.flaggedPositions != 10 || !bal.flaggedOldest.Equal(fixes[0].EventTS) ||
		!bal.unflaggedOldest.Equal(fixes[2].EventTS) {
		t.Fatalf("balance = %+v", bal)
	}
}
