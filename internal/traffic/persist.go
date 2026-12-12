package traffic

import (
	"context"
	"fmt"
	"sync"

	"ais-scope/internal/core"
)

const (
	// maxUnsavedFixes and maxUnsavedAnomalies bound the write queue while the
	// disk keeps failing. A snapshot normally queues a few dozen rows and the
	// queue is empty again once Ingest returns.
	maxUnsavedFixes     = 50_000
	maxUnsavedAnomalies = 10_000
)

// persistBatch is what one or more snapshots decided to write to disk.
type persistBatch struct {
	fixes     []core.Fix
	anomalies []core.Anomaly
}

func (p persistBatch) empty() bool { return len(p.fixes) == 0 && len(p.anomalies) == 0 }

// persistState holds flagged traffic decided under Buffer.mu but not yet
// committed. applyFix only queues; Ingest writes the queue in one transaction
// after releasing the lock, so API readers never wait on an SD-card fsync.
//
// queued and inflight are guarded by Buffer.mu. Readers merge both into
// their results (unsavedFixesLocked, unsavedAnomaliesLocked), and they read
// RAM before SQLite, so a row is always visible in one of the two while it
// moves from the queue to disk.
type persistState struct {
	// writeMu serializes writers, so batches commit in the order they were
	// queued and a newer version of a fix always overwrites an older one.
	writeMu  sync.Mutex
	queued   persistBatch
	inflight persistBatch
	// write is the store call; tests replace it to inject failures or to
	// observe the lock state during the write.
	write func(ctx context.Context, fixes []core.Fix, anomalies []core.Anomaly) error
}

// queueFixesLocked schedules fixes for the next persist. Callers hold b.mu.
// Their high-resolution ring copies count as persisted from here on: a
// failed write is retried from the queue, so an evidence window never needs
// to write them again.
func (b *Buffer) queueFixesLocked(fixes ...core.Fix) {
	b.persist.queued.fixes = append(b.persist.queued.fixes, fixes...)
	b.hires.markPersisted(fixes)
}

// queueAnomaliesLocked schedules anomalies for the next persist. Callers hold b.mu.
func (b *Buffer) queueAnomaliesLocked(anomalies []core.Anomaly) {
	b.persist.queued.anomalies = append(b.persist.queued.anomalies, anomalies...)
	for _, a := range anomalies {
		if a.RelatedMMSI != 0 {
			b.related[a.RelatedMMSI] = true
		}
	}
}

// resetPersistLocked drops unsaved writes. Load uses it: the state it
// rebuilds comes from disk, and after ResetIncidents a queued anomaly would
// carry an incident id from the replaced table.
func (b *Buffer) resetPersistLocked() {
	b.persist.queued = persistBatch{}
	b.persist.inflight = persistBatch{}
}

// persistQueued writes everything queued so far in one transaction, without
// holding b.mu during the write. On failure the batch goes back to the front
// of the queue, so the next call retries it before anything newer; all writes
// are idempotent upserts, so a retry cannot duplicate rows.
func (b *Buffer) persistQueued(ctx context.Context) error {
	b.persist.writeMu.Lock()
	defer b.persist.writeMu.Unlock()

	b.mu.Lock()
	batch := b.persist.queued
	b.persist.queued = persistBatch{}
	b.persist.inflight = batch
	b.mu.Unlock()
	if batch.empty() {
		return nil
	}

	write := b.persist.write
	if write == nil {
		write = b.store.PersistBatch
	}
	err := write(ctx, batch.fixes, batch.anomalies)

	b.mu.Lock()
	defer b.mu.Unlock()
	b.persist.inflight = persistBatch{}
	if err == nil {
		return nil
	}
	newer := b.persist.queued
	b.persist.queued = persistBatch{
		fixes:     append(batch.fixes, newer.fixes...),
		anomalies: append(batch.anomalies, newer.anomalies...),
	}
	if n := len(b.persist.queued.fixes) - maxUnsavedFixes; n > 0 {
		b.log.Printf("persist queue full: dropping %d unsaved flagged fixes", n)
		b.persist.queued.fixes = append([]core.Fix(nil), b.persist.queued.fixes[n:]...)
	}
	if n := len(b.persist.queued.anomalies) - maxUnsavedAnomalies; n > 0 {
		b.log.Printf("persist queue full: dropping %d unsaved flag events", n)
		b.persist.queued.anomalies = append([]core.Anomaly(nil), b.persist.queued.anomalies[n:]...)
	}
	return fmt.Errorf("persist flagged traffic: %w", err)
}

// unsavedFixesLocked returns one vessel's queued and in-flight fixes, oldest
// write first. Callers hold b.mu (read or write).
func (b *Buffer) unsavedFixesLocked(mmsi int64) []core.Fix {
	var out []core.Fix
	for _, batch := range []persistBatch{b.persist.inflight, b.persist.queued} {
		for _, f := range batch.fixes {
			if f.MMSI == mmsi {
				out = append(out, f)
			}
		}
	}
	return out
}

// unsavedAnomaliesLocked returns queued and in-flight anomalies. Callers hold
// b.mu (read or write).
func (b *Buffer) unsavedAnomaliesLocked() []core.Anomaly {
	n := len(b.persist.inflight.anomalies) + len(b.persist.queued.anomalies)
	if n == 0 {
		return nil
	}
	out := make([]core.Anomaly, 0, n)
	out = append(out, b.persist.inflight.anomalies...)
	return append(out, b.persist.queued.anomalies...)
}
