// Package ingest connects the source adapter to the traffic buffer. It is the
// only component allowed to call both.
package ingest

import (
	"context"
	"log"
	"time"

	"ais-scope/internal/ais"
	"ais-scope/internal/core"
	"ais-scope/internal/store"
	"ais-scope/internal/traffic"
)

type Ingestor struct {
	client   *ais.Client
	store    *store.Store
	traffic  *traffic.Buffer
	lookback time.Duration
	now      func() time.Time
	log      *log.Logger
}

type Result struct {
	FixStats ais.Stats
	traffic.Result
}

type Option func(*Ingestor)

func WithLookback(d time.Duration) Option { return func(i *Ingestor) { i.lookback = d } }
func WithTraffic(b *traffic.Buffer) Option {
	return func(i *Ingestor) { i.traffic = b }
}
func WithClock(fn func() time.Time) Option { return func(i *Ingestor) { i.now = fn } }
func WithLogger(l *log.Logger) Option      { return func(i *Ingestor) { i.log = l } }

func New(client *ais.Client, st *store.Store, opts ...Option) *Ingestor {
	i := &Ingestor{
		client:   client,
		store:    st,
		traffic:  traffic.New(st, traffic.DefaultConfig()),
		lookback: 5 * time.Minute,
		now:      time.Now,
		log:      log.Default(),
	}
	for _, opt := range opts {
		opt(i)
	}
	return i
}

// RunOnce polls Digitraffic and applies the snapshot to the traffic buffer.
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

// Ingest stores metadata, applies the sampling/flag rules, and records a
// successful snapshot. Fixture ingestion uses the same path as production.
func (i *Ingestor) Ingest(ctx context.Context, fixes []core.Fix, vessels []core.Vessel, now time.Time) (Result, error) {
	res, err := i.traffic.Ingest(ctx, fixes, vessels, now)
	if err != nil {
		i.setError(ctx, err)
	}
	return Result{Result: res}, err
}

// RunLoop polls until the context is cancelled, backing off on consecutive
// failures but never hot-looping.
func (i *Ingestor) RunLoop(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = time.Minute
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
		i.log.Printf("ingest: %d fixes (%d RAM, %d on disk), %d vessels, %d flags, %d pruned, %d rejected",
			result.Fixes, result.RAMFixes, result.PersistedFixes, result.Vessels,
			result.Anomalies, result.Pruned, result.FixStats.Rejected)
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
