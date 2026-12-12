package traffic

import (
	"context"
	"errors"
	"testing"
	"time"

	"ais-scope/internal/core"
)

func flaggedSnapshot() []core.Fix {
	return []core.Fix{
		testFix(60, testStart),                                    // RAM history
		testFix(60, testStart.Add(10*time.Minute)),                // RAM history
		testFix(61, testStart.Add(10*time.Minute+10*time.Second)), // first flag: promote + save
		testFix(62, testStart.Add(10*time.Minute+20*time.Second)), // new flag: save
	}
}

// One snapshot's flagged traffic is one write, made without Buffer.mu held,
// and readers see the rows while the write is in progress.
func TestIngestPersistsOneBatchOutsideLock(t *testing.T) {
	ctx := context.Background()
	det := &stubDetector{flagFor: map[float64]string{61: "FLAG_A", 62: "FLAG_B"}}
	b, st := newTestBuffer(t, Config{NormalInterval: 5 * time.Minute, FlagInterval: 5 * time.Minute}, det)
	calls := 0
	b.persist.write = func(ctx context.Context, fixes []core.Fix, anomalies []core.Anomaly) error {
		calls++
		if !b.mu.TryLock() {
			t.Error("Buffer.mu is held during the disk write")
		} else {
			b.mu.Unlock()
		}
		// Mid-write, nothing is on disk yet but readers must still see it.
		got, err := b.Fixes(ctx, 230000001, time.Time{}, time.Time{}, 100)
		if err != nil || len(got) != 4 {
			t.Errorf("fixes during write = %d (%v), want 4", len(got), err)
		}
		flags, err := b.Anomalies(ctx, time.Time{}, time.Time{}, 100)
		if err != nil || len(flags) != 2 {
			t.Errorf("anomalies during write = %d (%v), want 2", len(flags), err)
		}
		return st.PersistBatch(ctx, fixes, anomalies)
	}
	result, err := b.Ingest(ctx, flaggedSnapshot(), nil, testStart.Add(11*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("writes per snapshot = %d, want 1", calls)
	}
	if result.PersistedFixes != 4 || result.PersistedAnomalies != 2 {
		t.Fatalf("result = %+v", result)
	}
	if got := diskFixCount(t, st, 230000001); got != 4 {
		t.Fatalf("disk fixes = %d, want 4", got)
	}
	stored, err := st.Anomalies(ctx, time.Time{}, time.Time{}, 100)
	if err != nil || len(stored) != 2 {
		t.Fatalf("disk anomalies = %d (%v), want 2", len(stored), err)
	}
	if !b.persist.queued.empty() || !b.persist.inflight.empty() {
		t.Fatal("persist queue not empty after a successful write")
	}
}

// A failed write keeps the rows visible and queued; the next snapshot writes
// them first, and Flush drains whatever is left.
func TestPersistFailureIsRetried(t *testing.T) {
	ctx := context.Background()
	det := &stubDetector{flagFor: map[float64]string{61: "FLAG_A", 62: "FLAG_B"}}
	b, st := newTestBuffer(t, Config{NormalInterval: 5 * time.Minute, FlagInterval: 5 * time.Minute}, det)
	fail := true
	var written [][]core.Fix
	b.persist.write = func(ctx context.Context, fixes []core.Fix, anomalies []core.Anomaly) error {
		if fail {
			return errors.New("disk I/O error")
		}
		written = append(written, fixes)
		return st.PersistBatch(ctx, fixes, anomalies)
	}
	if _, err := b.Ingest(ctx, flaggedSnapshot(), nil, testStart.Add(11*time.Minute)); err == nil {
		t.Fatal("ingest succeeded despite a failed write")
	}
	if got := diskFixCount(t, st, 230000001); got != 0 {
		t.Fatalf("disk fixes after failure = %d, want 0", got)
	}
	got, err := b.Fixes(ctx, 230000001, time.Time{}, time.Time{}, 100)
	if err != nil || len(got) != 4 {
		t.Fatalf("fixes after failure = %d (%v), want 4", len(got), err)
	}

	fail = false
	next := []core.Fix{testFix(61, testStart.Add(16*time.Minute))} // flag change after 5 min: save
	if _, err := b.Ingest(ctx, next, nil, testStart.Add(17*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if len(written) != 1 || len(written[0]) != 5 {
		t.Fatalf("retry batches = %v, want one batch of 5", len(written))
	}
	if !written[0][0].EventTS.Equal(testStart) || !written[0][4].EventTS.Equal(testStart.Add(16*time.Minute)) {
		t.Fatal("retried fixes were not written before the newer snapshot")
	}
	if got := diskFixCount(t, st, 230000001); got != 5 {
		t.Fatalf("disk fixes after retry = %d, want 5", got)
	}

	// Flush drains a queue left by a failure even with no further snapshot.
	fail = true
	b.mu.Lock()
	b.queueFixesLocked(testFix(62, testStart.Add(30*time.Minute)))
	b.mu.Unlock()
	if err := b.persistQueued(ctx); err == nil {
		t.Fatal("persist succeeded despite a failed write")
	}
	fail = false
	if _, err := b.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if got := diskFixCount(t, st, 230000001); got != 6 {
		t.Fatalf("disk fixes after flush = %d, want 6", got)
	}
}

// A retried batch commits before a newer write of the same key, so the newer
// version is the one on disk.
func TestPersistRetryKeepsWriteOrder(t *testing.T) {
	ctx := context.Background()
	b, st := newTestBuffer(t, Config{}, &stubDetector{})
	fail := true
	b.persist.write = func(ctx context.Context, fixes []core.Fix, anomalies []core.Anomaly) error {
		if fail {
			return errors.New("disk I/O error")
		}
		return st.PersistBatch(ctx, fixes, anomalies)
	}
	old := testFix(60, testStart)
	old.FlagCode = "OLD"
	b.mu.Lock()
	b.queueFixesLocked(old)
	b.mu.Unlock()
	if err := b.persistQueued(ctx); err == nil {
		t.Fatal("want failure")
	}
	newer := old
	newer.FlagCode = "NEW"
	b.mu.Lock()
	b.queueFixesLocked(newer)
	b.mu.Unlock()
	fail = false
	if err := b.persistQueued(ctx); err != nil {
		t.Fatal(err)
	}
	fixes, err := st.Fixes(ctx, old.MMSI, time.Time{}, time.Time{}, 10)
	if err != nil || len(fixes) != 1 || fixes[0].FlagCode != "NEW" {
		t.Fatalf("stored = %+v (%v), want the newer version", fixes, err)
	}
}

func TestPersistQueueIsBounded(t *testing.T) {
	ctx := context.Background()
	b, _ := newTestBuffer(t, Config{}, &stubDetector{})
	b.persist.write = func(context.Context, []core.Fix, []core.Anomaly) error { return errors.New("full") }
	b.mu.Lock()
	for i := 0; i < maxUnsavedFixes+10; i++ {
		b.queueFixesLocked(testFix(60, testStart.Add(time.Duration(i)*time.Second)))
	}
	b.mu.Unlock()
	_ = b.persistQueued(ctx)
	if n := len(b.persist.queued.fixes); n != maxUnsavedFixes {
		t.Fatalf("queued = %d, want %d", n, maxUnsavedFixes)
	}
	if first := b.persist.queued.fixes[0].EventTS; !first.Equal(testStart.Add(10 * time.Second)) {
		t.Fatalf("oldest kept = %s, want the oldest rows dropped", first)
	}
}

func TestRetractAndRelabelQueuesAreBounded(t *testing.T) {
	ctx := context.Background()
	b, _ := newTestBuffer(t, Config{}, &stubDetector{})
	b.persist.write = func(context.Context, []core.Fix, []core.Anomaly) error { return errors.New("full") }
	b.mu.Lock()
	b.queueFixesLocked(testFix(60, testStart))
	for i := 0; i < maxUnsavedAnomalies+10; i++ {
		b.persist.queued.retract = append(b.persist.queued.retract, core.Anomaly{MMSI: int64(i + 1), Code: "SPEED_DROP"})
		b.persist.queued.relabel = append(b.persist.queued.relabel, flagRelabel{mmsi: int64(i + 1)})
	}
	b.mu.Unlock()
	_ = b.persistQueued(ctx)
	if n := len(b.persist.queued.retract); n != maxUnsavedAnomalies {
		t.Fatalf("retract queue = %d, want %d", n, maxUnsavedAnomalies)
	}
	if n := len(b.persist.queued.relabel); n != maxUnsavedAnomalies {
		t.Fatalf("relabel queue = %d, want %d", n, maxUnsavedAnomalies)
	}
	if got := b.persist.queued.retract[0].MMSI; got != 11 {
		t.Fatalf("oldest retract kept = %d, want the oldest dropped", got)
	}
}
