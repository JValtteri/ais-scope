package traffic

import (
	"context"
	"fmt"
	"sync"
	"time"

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
	// retract holds the keys of findings to delete after the write: ones a
	// later finding superseded (detector.Supersedes).
	retract []core.Anomaly
	// relabel holds the stored flag codes to rewrite after a retraction.
	relabel []flagRelabel
}

// flagRelabel renames oldCode to newCode in the stored flag signatures of a
// vessel's positions between from and until.
type flagRelabel struct {
	mmsi             int64
	oldCode, newCode string
	from, until      time.Time
}

func (p persistBatch) empty() bool {
	return len(p.fixes) == 0 && len(p.anomalies) == 0 && len(p.retract) == 0 && len(p.relabel) == 0
}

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

// retractAnomalyLocked withdraws an emitted finding: it leaves RAM and the
// write queue now, and the store after the next write, which also deletes a
// copy already in flight. Callers hold b.mu.
func (b *Buffer) retractAnomalyLocked(a core.Anomaly) {
	key := anomalyKeyOf(a)
	kept := b.anomalies[:0]
	for _, x := range b.anomalies {
		if anomalyKeyOf(x) == key {
			b.ramBytes -= approxAnomalyBytes(x)
			continue
		}
		kept = append(kept, x)
	}
	b.anomalies = kept
	queued := b.persist.queued.anomalies[:0]
	for _, x := range b.persist.queued.anomalies {
		if anomalyKeyOf(x) != key {
			queued = append(queued, x)
		}
	}
	b.persist.queued.anomalies = queued
	b.persist.queued.retract = append(b.persist.queued.retract, a)
}

// retractingLocked reports the keys of findings waiting to be deleted.
// Callers hold b.mu (read or write).
func (b *Buffer) retractingLocked() map[anomalyKey]bool {
	n := len(b.persist.inflight.retract) + len(b.persist.queued.retract)
	if n == 0 {
		return nil
	}
	out := make(map[anomalyKey]bool, n)
	for _, batch := range []persistBatch{b.persist.inflight, b.persist.queued} {
		for _, a := range batch.retract {
			out[anomalyKeyOf(a)] = true
		}
	}
	return out
}

// anomalyKey is the store's unique key of a finding.
type anomalyKey struct {
	mmsi    int64
	code    string
	version string
	start   int64
	end     int64
}

func anomalyKeyOf(a core.Anomaly) anomalyKey {
	return anomalyKey{a.MMSI, a.Code, a.DetectorVersion, a.StartedAt.UnixMilli(), a.EndedAt.UnixMilli()}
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
	var err error
	if len(batch.fixes) > 0 || len(batch.anomalies) > 0 {
		err = write(ctx, batch.fixes, batch.anomalies)
	}
	if err == nil {
		for i, r := range batch.relabel {
			if rerr := b.store.RelabelFlagCode(ctx, r.mmsi, r.oldCode, r.newCode, r.from, r.until); rerr != nil {
				b.mu.Lock()
				b.persist.inflight = persistBatch{}
				b.persist.queued.retract = append(batch.retract, b.persist.queued.retract...)
				b.persist.queued.relabel = append(batch.relabel[i:], b.persist.queued.relabel...)
				b.capQueuedLocked()
				b.mu.Unlock()
				return fmt.Errorf("relabel superseded flags: %w", rerr)
			}
		}
		batch.relabel = nil
	}
	if err == nil && len(batch.retract) > 0 {
		if _, derr := b.store.DeleteAnomalies(ctx, batch.retract); derr != nil {
			// The rows are written; only the deletes are retried.
			b.mu.Lock()
			b.persist.inflight = persistBatch{}
			b.persist.queued.retract = append(batch.retract, b.persist.queued.retract...)
			b.capQueuedLocked()
			b.mu.Unlock()
			return fmt.Errorf("retract superseded flags: %w", derr)
		}
	}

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
		retract:   append(batch.retract, newer.retract...),
		relabel:   append(batch.relabel, newer.relabel...),
	}
	b.capQueuedLocked()
	return fmt.Errorf("persist flagged traffic: %w", err)
}

// capQueuedLocked drops the oldest queued writes beyond the caps, so a store
// that stays down cannot grow the queue without bound. Callers hold b.mu.
func (b *Buffer) capQueuedLocked() {
	if n := len(b.persist.queued.fixes) - maxUnsavedFixes; n > 0 {
		b.log.Printf("persist queue full: dropping %d unsaved flagged fixes", n)
		b.persist.queued.fixes = append([]core.Fix(nil), b.persist.queued.fixes[n:]...)
	}
	if n := len(b.persist.queued.anomalies) - maxUnsavedAnomalies; n > 0 {
		b.log.Printf("persist queue full: dropping %d unsaved flag events", n)
		b.persist.queued.anomalies = append([]core.Anomaly(nil), b.persist.queued.anomalies[n:]...)
	}
	if n := len(b.persist.queued.retract) - maxUnsavedAnomalies; n > 0 {
		b.log.Printf("persist queue full: dropping %d unsaved retractions", n)
		b.persist.queued.retract = append([]core.Anomaly(nil), b.persist.queued.retract[n:]...)
	}
	if n := len(b.persist.queued.relabel) - maxUnsavedAnomalies; n > 0 {
		b.log.Printf("persist queue full: dropping %d unsaved flag relabels", n)
		b.persist.queued.relabel = append([]flagRelabel(nil), b.persist.queued.relabel[n:]...)
	}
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
