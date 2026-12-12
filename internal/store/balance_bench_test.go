package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// BenchmarkHistoryBalanceReferenceDB times the flagged-share recount Prune
// runs for /health (ticket 09) on a copy of AIS_SCOPE_BENCH_DB. The Pi holds
// ~20x the reference DB's findings, so AIS_SCOPE_BENCH_ANOMALY_COPIES (default
// 20) duplicates the anomaly table first. Scale by about 12x for the Pi.
func BenchmarkHistoryBalanceReferenceDB(b *testing.B) {
	src := os.Getenv("AIS_SCOPE_BENCH_DB")
	if src == "" {
		b.Skip("AIS_SCOPE_BENCH_DB not set")
	}
	data, err := os.ReadFile(src)
	if err != nil {
		b.Fatal(err)
	}
	dst := filepath.Join(b.TempDir(), "ref.db")
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		b.Fatal(err)
	}
	st, err := Open(dst, 1000<<20, 96*time.Hour)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	var base int64
	if err := st.db.QueryRowContext(ctx, "SELECT MAX(id) FROM anomaly").Scan(&base); err != nil {
		b.Fatal(err)
	}
	for i := 1; i < 20; i++ {
		// Shift started_at so every copy is a distinct row.
		if _, err := st.db.ExecContext(ctx, `
INSERT OR IGNORE INTO anomaly (mmsi, code, detector_version, started_at, ended_at, severity, confidence, summary, evidence, incident_id, related_mmsi)
SELECT mmsi, code, detector_version, started_at + ?, ended_at + ?, severity, confidence, summary, evidence, incident_id, related_mmsi
FROM anomaly WHERE id <= ?`, i*7919, i*7919, base); err != nil {
			b.Fatal(err)
		}
	}
	var n int
	_ = st.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM anomaly").Scan(&n)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := st.historyBalance(ctx); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(n), "anomalies")
}
