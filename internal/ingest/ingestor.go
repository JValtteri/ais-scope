// Package ingest connects the source adapter to the bounded store and the
// detector. It is the only component allowed to call both.
package ingest

import (
	"context"
	"fmt"
	"log"
	"time"

	"ais-scope/internal/ais"
	"ais-scope/internal/core"
	"ais-scope/internal/detector"
	"ais-scope/internal/store"
)

type Ingestor struct {
	client         *ais.Client
	store          *store.Store
	lookback       time.Duration
	detectorWindow time.Duration
	detector       detector.Teleport
	now            func() time.Time
	log            *log.Logger
}

type Result struct {
	FixStats     ais.Stats
	Fixes        int
	Vessels      int
	Anomalies    int
	Pruned       int
	AffectedMMSI int
}

type Option func(*Ingestor)

func WithLookback(d time.Duration) Option { return func(i *Ingestor) { i.lookback = d } }
func WithDetectorWindow(d time.Duration) Option {
	return func(i *Ingestor) { i.detectorWindow = d }
}
func WithClock(fn func() time.Time) Option { return func(i *Ingestor) { i.now = fn } }
func WithLogger(l *log.Logger) Option      { return func(i *Ingestor) { i.log = l } }

func New(client *ais.Client, st *store.Store, opts ...Option) *Ingestor {
	i := &Ingestor{
		client:         client,
		store:          st,
		lookback:       5 * time.Minute,
		detectorWindow: 24 * time.Hour,
		detector:       detector.NewTeleport(detector.DefaultTeleportConfig()),
		now:            time.Now,
		log:            log.Default(),
	}
	for _, opt := range opts {
		opt(i)
	}
	return i
}

// RunOnce polls Digitraffic and persists the result.
func (i *Ingestor) RunOnce(ctx context.Context) (Result, error) {
	now := i.now().UTC()
	from := now.Add(-i.lookback)
	fixes, stats, err := i.client.FetchLocations(ctx, from, now, now)
	if err != nil {
		i.setError(ctx, err)
		return Result{FixStats: stats}, err
	}
	vessels, err := i.client.FetchVessels(ctx, now)
	if err != nil {
		i.setError(ctx, err)
		return Result{FixStats: stats}, err
	}
	result, err := i.Ingest(ctx, fixes, vessels, now)
	result.FixStats = stats
	if err != nil {
		i.setError(ctx, err)
	}
	return result, err
}

// Ingest persists fixes and metadata, reruns the detector for affected vessels,
// prunes the store, and records a successful snapshot. Fixture ingestion uses
// this same path so tests exercise production code.
func (i *Ingestor) Ingest(ctx context.Context, fixes []core.Fix, vessels []core.Vessel, now time.Time) (Result, error) {
	var result Result
	result.Fixes, _ = i.store.UpsertFixes(ctx, fixes)
	result.Vessels, _ = i.store.UpsertVessels(ctx, vessels)

	affected := map[int64]bool{}
	for _, fix := range fixes {
		affected[fix.MMSI] = true
	}
	result.AffectedMMSI = len(affected)
	from := now.Add(-i.detectorWindow)
	for mmsi := range affected {
		track, err := i.store.Fixes(ctx, mmsi, from, now, 5000)
		if err != nil {
			return result, fmt.Errorf("load track %d: %w", mmsi, err)
		}
		anomalies := i.detector.Evaluate(track)
		// Upsert immediately so a later failure does not lose earlier results.
		n, err := i.store.UpsertAnomalies(ctx, anomalies)
		if err != nil {
			return result, fmt.Errorf("store anomalies %d: %w", mmsi, err)
		}
		result.Anomalies += n
	}

	pruned, err := i.store.Prune(ctx, now)
	if err != nil {
		return result, fmt.Errorf("prune: %w", err)
	}
	result.Pruned = pruned

	state, err := i.store.IngestState(ctx, ais.SourceName)
	if err != nil {
		return result, err
	}
	state.LastSuccessAt = now
	state.LastError = ""
	state.Snapshots++
	state.RowsTotal += result.Fixes
	if err := i.store.SetIngestState(ctx, state); err != nil {
		return result, err
	}
	return result, nil
}

// RunLoop polls until the context is cancelled, backing off on consecutive
// failures but never hot-looping.
func (i *Ingestor) RunLoop(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	consecutiveErrors := 0
	for {
		result, err := i.RunOnce(ctx)
		if err != nil {
			consecutiveErrors++
			delay := time.Duration(consecutiveErrors) * interval
			if delay > 5*interval {
				delay = 5 * interval
			}
			i.log.Printf("ingest failed: %v; retry in %s", err, delay)
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
				continue
			}
		}
		consecutiveErrors = 0
		i.log.Printf("ingest: %d fixes, %d vessels, %d pruned, %d rejected",
			result.Fixes, result.Vessels, result.Pruned, result.FixStats.Rejected)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (i *Ingestor) setError(ctx context.Context, err error) {
	state, stateErr := i.store.IngestState(ctx, ais.SourceName)
	if stateErr != nil {
		i.log.Printf("read ingest state: %v", stateErr)
		return
	}
	state.LastError = err.Error()
	if stateErr := i.store.SetIngestState(ctx, state); stateErr != nil {
		i.log.Printf("record ingest error: %v", stateErr)
	}
}
