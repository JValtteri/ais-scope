// Package traffic owns the bounded, in-memory view of live AIS traffic.
//
// Normal fixes stay in RAM at a 10-minute resolution and are written to disk
// only on a graceful shutdown. The first flag of an incident is written to disk
// with its snapshot (one transaction per snapshot, see persist.go); repeated flags, and clean fixes on an incident track, use a
// five-minute resolution. The newest fix for every track is always kept in RAM
// so the API can show current positions even when the stored history is
// deliberately sparse.
package traffic

import (
	"container/heap"
	"context"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"ais-scope/internal/core"
	"ais-scope/internal/detector"
	"ais-scope/internal/store"
)

const (
	// DefaultMaxRAMBytes is the default budget for the traffic held in RAM:
	// the RAM-only history, pending flags, the live positions and detector
	// windows, the replay index and the vessel metadata cache. Only the
	// history and pending flags are evicted to meet it; the replay index has
	// its own cap (ReplayIndexBytes) inside this total.
	DefaultMaxRAMBytes = 100 << 20
	// DefaultMaxTracks bounds the number of distinct vessels held in the live
	// view. The newest fixes are not counted by the RAM budget, so a separate
	// cap is needed to keep lookups and vessel metadata queries bounded.
	DefaultMaxTracks = 5000
	// DefaultNormalInterval is the minimum time between stored normal fixes.
	DefaultNormalInterval = 10 * time.Minute
	// DefaultFlagInterval is the minimum time between stored fixes for the
	// same repeated flag.
	DefaultFlagInterval = 5 * time.Minute
	// DefaultAnomalyCooldown is the quiet period required before a teleport or
	// simultaneous-position finding can trigger again for the same vessel.
	DefaultAnomalyCooldown = 60 * time.Minute

	// Per-item heap costs, measured with runtime.MemStats on amd64 (see
	// TestRAMAccountingMatchesHeap). A core.Fix is 160 bytes plus up to five
	// small heap objects for its optional fields. 32-bit ARM uses 4-byte
	// pointers and slice/string headers, so these overestimate there. The
	// high-resolution rings measure themselves (hires.go).
	approxLatestBytes     = 320 // one b.latest map entry
	approxAnomalyOverhead = 400 // plus the summary and evidence bytes
	loadLimit             = 1_000_000
)

// Config controls storage resolution and the RAM budget. Zero values use the
// defaults so callers can supply a partially filled config.
type Config struct {
	MaxRAMBytes     int64
	MaxTracks       int
	NormalInterval  time.Duration
	FlagInterval    time.Duration
	AnomalyCooldown time.Duration
	Source          string
	// ReplayIndexBytes bounds the in-memory replay index; see replay.go.
	ReplayIndexBytes int64
}

func DefaultConfig() Config {
	return Config{
		MaxRAMBytes:      DefaultMaxRAMBytes,
		MaxTracks:        DefaultMaxTracks,
		NormalInterval:   DefaultNormalInterval,
		FlagInterval:     DefaultFlagInterval,
		AnomalyCooldown:  DefaultAnomalyCooldown,
		Source:           "digitraffic",
		ReplayIndexBytes: DefaultReplayIndexBytes,
	}
}

func (c Config) withDefaults() Config {
	def := DefaultConfig()
	if c.MaxRAMBytes <= 0 {
		c.MaxRAMBytes = def.MaxRAMBytes
	}
	if c.MaxTracks <= 0 {
		c.MaxTracks = def.MaxTracks
	}
	if c.NormalInterval <= 0 {
		c.NormalInterval = def.NormalInterval
	}
	if c.FlagInterval <= 0 {
		c.FlagInterval = def.FlagInterval
	}
	if c.AnomalyCooldown <= 0 {
		c.AnomalyCooldown = def.AnomalyCooldown
	}
	if c.Source == "" {
		c.Source = def.Source
	}
	if c.ReplayIndexBytes <= 0 {
		c.ReplayIndexBytes = def.ReplayIndexBytes
	}
	return c
}

// Detector is the only dependency the traffic layer needs from the pure
// detector package. A small interface keeps incident and sampling tests easy.
type Detector interface {
	Evaluate([]core.Fix) []core.Anomaly
}

// BatchDetector covers findings that need a fleet-wide window, such as
// correlated jumps, identity conflicts, and suspected collisions.
type BatchDetector interface {
	Evaluate(map[int64][]core.Fix, map[int64]core.Vessel) []core.Anomaly
}

// Result reports what one ingest batch did. Only the counters the API and logs
// need are exported; the details stay in the store and the buffer.
type Result struct {
	Fixes              int
	Vessels            int
	Anomalies          int
	RAMFixes           int
	PersistedFixes     int
	PersistedAnomalies int
	PendingAnomalies   int
	Pruned             int
	AffectedMMSI       int
}

// Stats describes the RAM side of the live view. RAMBytes is the total the
// budget counts: HistoryBytes (RAM-only history and pending flags),
// LiveBytes (newest fixes, the high-resolution detector rings and the
// interference tracker), ReplayBytes and
// VesselCacheBytes.
type Stats struct {
	RAMBytes         int64
	HistoryBytes     int64
	LiveBytes        int64
	VesselCacheBytes int64
	MaxRAMBytes      int64
	RAMPositions     int
	Tracks           int
	MaxTracks        int
	PendingAnomalies int
	FirstFix         time.Time
	LastFix          time.Time
	// ReplayFixes and ReplayBytes describe the in-memory replay index.
	ReplayFixes int
	ReplayBytes int64
}

type Option func(*Buffer)

// WithDetector replaces the per-vessel detector. A custom detector implies
// full control, so the default cross-vessel batch is disabled as well.
func WithDetector(d Detector) Option {
	return func(b *Buffer) { b.detector = d; b.batchDetector = nil }
}

// WithBatchDetector installs a cross-vessel stage in addition to the
// per-vessel detector.
func WithBatchDetector(d BatchDetector) Option {
	return func(b *Buffer) { b.batchDetector = d }
}

// WithLandMask gives the default detector set its land mask (finding B6).
// It has no effect on a custom detector installed with WithDetector.
func WithLandMask(mask detector.LandMask) Option {
	return func(b *Buffer) { b.landMask = mask }
}

// WithCoverage gives the default detector set's dark-gap rule the receiver
// coverage mask (finding B4). It has no effect on a custom detector.
func WithCoverage(fn detector.CoverageFunc) Option {
	return func(b *Buffer) { b.coverage = fn }
}

func WithClock(fn func() time.Time) Option { return func(b *Buffer) { b.now = fn } }
func WithLogger(l *log.Logger) Option      { return func(b *Buffer) { b.log = l } }

// Buffer is safe for concurrent use: the ingestor writes while the API reads.
type Buffer struct {
	store         *store.Store
	cfg           Config
	detector      Detector
	batchDetector BatchDetector
	landMask      detector.LandMask
	coverage      detector.CoverageFunc
	log           *log.Logger
	now           func() time.Time

	mu sync.RWMutex

	// latest is the newest observed fix per MMSI. It replaces the previous
	// temporary fix on every poll and is never used as a stored datapoint.
	latest map[int64]core.Fix
	// history holds RAM-only normal fixes that earned a slot in the 10-minute
	// series, in the lossless pointer-free form of history.go. Fixes loaded
	// from disk are not kept here; the replay index and SQLite serve them.
	history map[int64]*histTrack
	sources sourceTable
	// hires is the high-resolution raw window the detectors run on (hires.go).
	hires *hiresStore
	// replay holds every recorded fix, persisted or RAM-only, in compact form
	// so historical Latest lookups never touch SQLite.
	replay *replayIndex
	// vessels caches metadata for replay lookups; it has its own lock.
	vessels *vesselCache
	// persist holds flagged traffic waiting to be written; see persist.go.
	persist persistState

	lastRecorded map[int64]time.Time
	// savedCode and savedAt describe the most recent fix actually written to
	// disk (including clean fixes on incident tracks). They drive the five
	// minute flag throttle.
	savedCode       map[int64]string
	savedAt         map[int64]time.Time
	pendingCode     map[int64]string
	currentIncident map[int64]int64
	cleanSince      map[int64]bool
	flagged         map[int64]bool
	// related holds vessels named as the other vessel of a stored pair
	// finding. The store protects their history like a flagged track's
	// (store.Prune), so the replay index must too.
	related map[int64]bool
	// lastAnomalyAt is the newest emitted finding for a vessel. cooldown is
	// set by a teleport or simultaneous-position finding and cleared only after
	// a full quiet period with no emitted findings.
	lastAnomalyAt map[int64]time.Time
	cooldown      map[int64]bool

	anomalies   []core.Anomaly
	incidentSeq int64
	// ramBytes is the evictable part of the RAM budget: history and pending
	// anomalies. ramTotalLocked adds the rest.
	ramBytes int64
	// ramFixes counts the fixes in history and newestLive is the newest fix
	// time seen, so Stats (polled by /health) never walks the maps.
	ramFixes   int
	newestLive time.Time
	// interference is the GNSS interference tracker shared by the default
	// detectors (live.go); nil with a custom detector. interferenceBytes is
	// its size, refreshed once per snapshot.
	interference      *detector.Interference
	interferenceBytes int64
	// outages are the ingest outages the dark-gap rule ignores gaps over
	// (finding B8): two successful polls more than detector.OutageMinGap
	// apart, a restart included. lastPoll is the newest successful poll,
	// restored from the store's ingest state by Load.
	outages  *detector.IngestOutages
	lastPoll time.Time

	// version changes once per applied ingest snapshot. API handlers use it to
	// generate ETags and to share cached responses until the next snapshot.
	version atomic.Uint64
}

// Version identifies the current data snapshot. It is zero until the first
// ingest, and increases by one for every successful snapshot.
func (b *Buffer) Version() uint64 { return b.version.Load() }

// New creates an empty buffer. Call Load to rebuild its state from disk, or
// use Open for both steps.
func New(st *store.Store, cfg Config, opts ...Option) *Buffer {
	b := &Buffer{
		store:           st,
		cfg:             cfg.withDefaults(),
		detector:        detector.NewDefaultSet(),
		batchDetector:   detector.NewDefaultBatch(),
		log:             log.Default(),
		now:             time.Now,
		latest:          map[int64]core.Fix{},
		history:         map[int64]*histTrack{},
		hires:           newHires(),
		lastRecorded:    map[int64]time.Time{},
		savedCode:       map[int64]string{},
		savedAt:         map[int64]time.Time{},
		pendingCode:     map[int64]string{},
		currentIncident: map[int64]int64{},
		cleanSince:      map[int64]bool{},
		flagged:         map[int64]bool{},
		related:         map[int64]bool{},
		lastAnomalyAt:   map[int64]time.Time{},
		cooldown:        map[int64]bool{},
	}
	for _, opt := range opts {
		opt(b)
	}
	b.outages = detector.NewIngestOutages()
	if set, ok := b.detector.(*detector.Set); ok {
		if b.landMask != nil {
			set.WithLandMask(b.landMask)
		}
		set.WithCoverage(b.coverage).WithOutages(b.outages.Func())
	}
	b.newInterferenceLocked()
	b.replay = newReplayIndex(b.cfg.ReplayIndexBytes)
	b.vessels = newVesselCache()
	return b
}

// Open creates a buffer and restores its state from the on-disk traffic.
func Open(ctx context.Context, st *store.Store, cfg Config, opts ...Option) (*Buffer, error) {
	b := New(st, cfg, opts...)
	if err := b.Load(ctx); err != nil {
		return nil, err
	}
	return b, nil
}

// Load rebuilds RAM state from the persistent store. Flags and incidents keep
// their persisted identities, so a restart does not split or merge incidents.
// It seeds the replay index, the newest fix and the detector window of every
// track from the stored history; the history itself stays on disk.
func (b *Buffer) Load(ctx context.Context) error {
	anomalies, err := b.store.Anomalies(ctx, time.Time{}, time.Time{}, loadLimit)
	if err != nil {
		return fmt.Errorf("load anomalies: %w", err)
	}
	ingest, err := b.store.IngestState(ctx, b.cfg.Source)
	if err != nil {
		return fmt.Errorf("load ingest state: %w", err)
	}

	// The tracks are streamed under the write lock: nothing may observe a
	// half-loaded buffer, and Load runs at startup or on an explicit reset.
	b.mu.Lock()
	defer b.mu.Unlock()
	b.latest = map[int64]core.Fix{}
	b.history = map[int64]*histTrack{}
	b.hires = newHires()
	b.replay = newReplayIndex(b.cfg.ReplayIndexBytes)
	b.vessels.reset()
	b.lastRecorded = map[int64]time.Time{}
	b.savedCode = map[int64]string{}
	b.savedAt = map[int64]time.Time{}
	b.pendingCode = map[int64]string{}
	b.currentIncident = map[int64]int64{}
	b.cleanSince = map[int64]bool{}
	b.flagged = map[int64]bool{}
	b.related = map[int64]bool{}
	b.lastAnomalyAt = map[int64]time.Time{}
	b.cooldown = map[int64]bool{}
	b.anomalies = nil
	b.incidentSeq = 0
	b.ramBytes = 0
	b.ramFixes = 0
	b.newestLive = time.Time{}
	b.newInterferenceLocked()
	b.resetPersistLocked()
	b.lastPoll = ingest.LastSuccessAt

	legacy := map[legacyKey]int64{}
	for _, a := range anomalies {
		if a.IncidentID <= 0 {
			key := legacyKey{mmsi: a.MMSI, code: a.Code, started: a.StartedAt.UnixMilli()}
			id, ok := legacy[key]
			if !ok {
				b.incidentSeq++
				id = b.incidentSeq
				legacy[key] = id
			}
			a.IncidentID = id
		}
		if a.IncidentID > b.incidentSeq {
			b.incidentSeq = a.IncidentID
		}
		if a.MMSI == 0 {
			// A regional finding (INTERFERENCE_ZONE) has no track to flag.
			continue
		}
		b.flagged[a.MMSI] = true
		if a.RelatedMMSI != 0 {
			b.related[a.RelatedMMSI] = true
		}
		if id := b.currentIncident[a.MMSI]; a.IncidentID > id {
			b.currentIncident[a.MMSI] = a.IncidentID
		}
		ended := a.EndedAt
		if ended.Before(a.StartedAt) {
			ended = a.StartedAt
		}
		if last, ok := b.lastAnomalyAt[a.MMSI]; !ok || ended.After(last) {
			b.lastAnomalyAt[a.MMSI] = ended
		}
		if cooldownKey(a) != "" {
			b.cooldown[a.MMSI] = true
		}
	}

	// EachTrack returns each vessel oldest first and reuses the slice, so
	// everything kept here is copied out of it.
	positions, err := b.store.EachTrack(ctx, loadLimit, func(mmsi int64, fixes []core.Fix) error {
		b.replay.seed(mmsi, fixes)
		last := fixes[len(fixes)-1]
		if last.EventTS.After(b.newestLive) {
			b.newestLive = last.EventTS
		}
		b.latest[mmsi] = last
		b.lastRecorded[mmsi] = last.EventTS
		b.hires.seed(mmsi, fixes)
		b.pendingCode[mmsi] = last.FlagCode
		b.cleanSince[mmsi] = last.FlagCode == ""
		// The last persisted fix defines the throttle window after a restart,
		// whether it carried a flag or was a clean fix on an incident track.
		b.savedCode[mmsi] = last.FlagCode
		b.savedAt[mmsi] = last.EventTS
		return nil
	})
	if err != nil {
		return fmt.Errorf("load positions: %w", err)
	}
	ids := make([]any, 0, len(b.latest))
	for mmsi := range b.latest {
		ids = append(ids, mmsi)
	}
	metadata, err := b.store.VesselsByMMSI(ctx, ids)
	if err != nil {
		return fmt.Errorf("load vessel metadata: %w", err)
	}
	b.seedLocked(metadata)
	b.enforceLimitLocked()
	b.enforceTrackLimitLocked()

	if positions >= loadLimit {
		// EachTrack is ordered by MMSI, so a truncated load misses whole
		// vessels. Only times after the loaded data are complete in RAM;
		// SQLite answers everything older.
		b.replay.horizon = b.replay.newest + 1
		b.log.Printf("replay index: database has more than %d positions; replay before %s reads from disk",
			loadLimit, time.UnixMilli(b.replay.horizon).UTC().Format(time.RFC3339))
	}
	if b.replay.bytes > b.replay.maxBytes {
		b.replay.trim()
	}
	b.log.Printf("loaded previous session data from database: %d positions, %d tracks, %d flags",
		positions, len(b.latest), len(anomalies))
	return nil
}

type legacyKey struct {
	mmsi    int64
	code    string
	started int64
}

// Ingest applies one polling snapshot: vessels are stored directly, fixes go
// through the sampling and flag rules.
func (b *Buffer) Ingest(ctx context.Context, fixes []core.Fix, vessels []core.Vessel, now time.Time) (Result, error) {
	var result Result
	if len(vessels) > 0 {
		n, err := b.store.UpsertVessels(ctx, vessels)
		// Invalidate even on error; a stale cache entry is worse than a miss.
		b.vessels.invalidate(vessels)
		if err != nil {
			return result, fmt.Errorf("store vessels: %w", err)
		}
		result.Vessels = n
	}
	b.recordClasses(fixes, vessels)
	b.recordPoll(now)
	byMMSI, zones := b.observeInterference(fixes)
	result.Anomalies += zones
	result.PersistedAnomalies += zones
	if byMMSI == nil {
		byMMSI = map[int64][]core.Anomaly{}
	}
	for _, a := range b.runBatch(fixes, vessels) {
		byMMSI[a.MMSI] = append(byMMSI[a.MMSI], a)
	}

	affected := map[int64]bool{}
	var newest time.Time
	for _, f := range fixes {
		affected[f.MMSI] = true
		if f.EventTS.After(newest) {
			newest = f.EventTS
		}
		one, err := b.applyFix(ctx, f, byMMSI[f.MMSI])
		if err != nil {
			return result, err
		}
		result.Fixes += one.Fixes
		result.Anomalies += one.Anomalies
		result.RAMFixes += one.RAMFixes
		result.PersistedFixes += one.PersistedFixes
		result.PersistedAnomalies += one.PersistedAnomalies
		result.PendingAnomalies += one.PendingAnomalies
	}
	result.AffectedMMSI = len(affected)
	// applyFix only queued the flagged traffic; write it in one transaction
	// now that the lock is free, and before Prune so new findings protect
	// their tracks.
	if err := b.persistQueued(ctx); err != nil {
		return result, err
	}
	// Enforce once per snapshot: sorting all tracks for every fix would make a
	// large upstream snapshot quadratic. applyFix releases the lock per fix,
	// so take it again for the shared maps.
	b.mu.Lock()
	b.enforceTrackLimitLocked()
	if newest.After(b.newestLive) {
		b.newestLive = newest
	}
	b.mu.Unlock()

	pruned, err := b.store.Prune(ctx, now)
	if err != nil {
		return result, fmt.Errorf("prune: %w", err)
	}
	result.Pruned = pruned
	// Keep the replay index in step with what disk keeps, so replay never
	// shows positions the store has deleted.
	unflaggedCut, flaggedCut := b.store.PruneCutoffs(now)
	b.mu.Lock()
	b.replay.prune(unflaggedCut.UnixMilli(), flaggedCut.UnixMilli(), func(mmsi int64) bool {
		return b.flagged[mmsi] || b.related[mmsi]
	})
	b.mu.Unlock()

	state, err := b.store.IngestState(ctx, b.cfg.Source)
	if err != nil {
		return result, err
	}
	state.LastSuccessAt = now
	state.LastError = ""
	state.Snapshots++
	state.RowsTotal += result.Fixes
	if err := b.store.SetIngestState(ctx, state); err != nil {
		return result, err
	}
	b.version.Add(1)
	return result, nil
}

// recordPoll notes a successful poll at now, and an ingest outage if the
// previous one was more than detector.OutageMinGap earlier.
func (b *Buffer) recordPoll(now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.lastPoll.IsZero() && now.Sub(b.lastPoll) > detector.OutageMinGap {
		b.outages.Add(b.lastPoll, now)
	}
	if now.After(b.lastPoll) {
		b.lastPoll = now
	}
}

// recordClasses keeps the type and length of every vessel that is tracked
// or reports in this snapshot, for the per-vessel detectors.
func (b *Buffer) recordClasses(fixes []core.Fix, vessels []core.Vessel) {
	if len(vessels) == 0 {
		return
	}
	reporting := make(map[int64]bool, len(fixes))
	for _, f := range fixes {
		reporting[f.MMSI] = true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, v := range vessels {
		if _, tracked := b.hires.tracks[v.MMSI]; tracked || reporting[v.MMSI] {
			b.hires.setClass(v)
		}
	}
}

// runBatch evaluates cross-vessel detectors over the snapshot plus the raw
// per-vessel windows already in RAM. Findings are aligned with the newest fix
// for each MMSI so the normal incident and sampling rules still apply.
func (b *Buffer) runBatch(fixes []core.Fix, vessels []core.Vessel) []core.Anomaly {
	if b.batchDetector == nil || len(fixes) == 0 {
		return nil
	}
	var now time.Time
	for _, f := range fixes {
		if f.EventTS.After(now) {
			now = f.EventTS
		}
	}
	b.mu.RLock()
	tracks := b.hires.fleet(now, b.cfg.Source)
	b.mu.RUnlock()
	for _, f := range fixes {
		tracks[f.MMSI] = append(tracks[f.MMSI], f)
	}
	metadata := map[int64]core.Vessel{}
	b.mu.RLock()
	for mmsi := range tracks {
		// Vessels missing from this poll's metadata keep their last known
		// type and length (the encounter rule needs the type).
		if c := b.hires.class(mmsi); c.ShipType != nil || c.LengthM > 0 {
			v := core.Vessel{MMSI: mmsi, ShipType: c.ShipType}
			if c.LengthM > 0 {
				v.LengthM = core.Ptr(c.LengthM)
			}
			metadata[mmsi] = v
		}
	}
	b.mu.RUnlock()
	for _, v := range vessels {
		metadata[v.MMSI] = v
	}
	latest := map[int64]time.Time{}
	for _, f := range fixes {
		if f.EventTS.After(latest[f.MMSI]) {
			latest[f.MMSI] = f.EventTS
		}
	}
	out := []core.Anomaly{}
	for _, a := range b.batchDetector.Evaluate(tracks, metadata) {
		if at, ok := latest[a.MMSI]; ok {
			out = append(out, detector.NormaliseForFix(a, at))
		}
	}
	return out
}

func (b *Buffer) applyFix(ctx context.Context, f core.Fix, batchFindings []core.Anomaly) (Result, error) {
	var result Result
	b.mu.Lock()
	defer b.mu.Unlock()

	mmsi := f.MMSI
	result.Fixes = 1
	if prev, ok := b.latest[mmsi]; ok && prev.EventTS.Equal(f.EventTS) {
		// The snapshot returned the same AIS second again: refresh the live
		// position but never detect or store the fix twice.
		b.latest[mmsi] = f
		return result, nil
	}

	found := b.liveFindingsLocked(f, batchFindings)
	found = b.applyCooldown(mmsi, found, f.EventTS)
	result.Anomalies = len(found)

	codes := []string{}
	seen := map[string]bool{}
	for _, a := range found {
		if !seen[a.Code] {
			seen[a.Code] = true
			codes = append(codes, a.Code)
		}
	}
	sort.Strings(codes)
	signature := strings.Join(codes, ",")
	// The flag signature travels with the fix so a graceful flush preserves
	// incident state across restarts.
	f.FlagCode = signature

	if signature != "" {
		if b.cleanSince[mmsi] || b.pendingCode[mmsi] != signature {
			b.incidentSeq++
			b.currentIncident[mmsi] = b.incidentSeq
		}
		for i := range found {
			found[i].IncidentID = b.currentIncident[mmsi]
		}
		b.cleanSince[mmsi] = false
		b.pendingCode[mmsi] = signature
	}

	recordedAt, hasRecorded := b.lastRecorded[mmsi]
	savedAt, hasSaved := b.savedAt[mmsi]
	switch {
	case signature != "":
		if !b.flagged[mmsi] {
			// The first flag promotes the whole RAM track to disk.
			if h := b.history[mmsi]; h != nil {
				result.PersistedFixes += h.len()
			}
			b.flushHistoryLocked(mmsi)
			b.flagged[mmsi] = true
		}
		// A different flag, a new incident after a clean fix, or five minutes
		// since the last stored datapoint all force a write. A repeated flag
		// inside the window stays temporary in RAM.
		save := !hasSaved || signature != b.savedCode[mmsi] || !f.EventTS.Before(savedAt.Add(b.cfg.FlagInterval))
		if save {
			b.queueFixesLocked(f)
			b.replay.add(f)
			b.queueAnomaliesLocked(found)
			b.savedCode[mmsi] = signature
			b.savedAt[mmsi] = f.EventTS
			b.lastRecorded[mmsi] = f.EventTS
			result.PersistedFixes++
			result.PersistedAnomalies += len(found)
		} else {
			b.anomalies = append(b.anomalies, found...)
			for _, a := range found {
				b.ramBytes += approxAnomalyBytes(a)
			}
			result.PendingAnomalies += len(found)
		}
	case b.flagged[mmsi]:
		// Clean fixes on an incident track use the same five-minute resolution
		// as repeated flags. Only a *stored* clean fix proves the event stopped,
		// so a short clean gap keeps the current incident open.
		if !hasSaved || !f.EventTS.Before(savedAt.Add(b.cfg.FlagInterval)) {
			b.queueFixesLocked(f)
			b.replay.add(f)
			b.savedCode[mmsi] = ""
			b.savedAt[mmsi] = f.EventTS
			b.lastRecorded[mmsi] = f.EventTS
			b.cleanSince[mmsi] = true
			result.PersistedFixes++
		}
	default:
		b.cleanSince[mmsi] = true
		if !hasRecorded || !f.EventTS.Before(recordedAt.Add(b.cfg.NormalInterval)) {
			h := b.history[mmsi]
			if h == nil {
				h = &histTrack{}
				b.history[mmsi] = h
				b.ramBytes += h.bytes()
			}
			before := h.bytes()
			h.append(encodeStored(f, &b.sources))
			b.ramBytes += h.bytes() - before
			b.replay.add(f)
			b.lastRecorded[mmsi] = f.EventTS
			b.ramFixes++
			result.RAMFixes++
		}
		// Otherwise the fix replaces the previous temporary fix; only the
		// newest position is kept in RAM for the UI.
	}

	result.PersistedFixes += b.persistEvidenceLocked(f, found)

	b.latest[mmsi] = f
	b.enforceLimitLocked()
	return result, nil
}

// applyCooldown enforces the one-event rule for the finding families that can
// otherwise repeat on every poll: teleports (including their outlier variant)
// and simultaneous positions. The lock for a vessel reopens only after a full
// quiet period with no emitted findings for that vessel.
func (b *Buffer) applyCooldown(mmsi int64, found []core.Anomaly, at time.Time) []core.Anomaly {
	if last, ok := b.lastAnomalyAt[mmsi]; ok && !at.Before(last.Add(b.cfg.AnomalyCooldown)) {
		delete(b.cooldown, mmsi)
	}
	if len(found) == 0 {
		return found
	}
	kept := make([]core.Anomaly, 0, len(found))
	emitted := map[string]bool{}
	triggered := false
	for _, a := range found {
		key := cooldownKey(a)
		if key != "" && (b.cooldown[mmsi] || emitted[key]) {
			continue
		}
		kept = append(kept, a)
		if key != "" {
			emitted[key] = true
			triggered = true
		}
	}
	// Any emitted finding counts as anomalous activity, even when this cooldown
	// suppresses it. Otherwise continuous teleports would reopen the lock after
	// 60 minutes despite the vessel never having been quiet.
	b.lastAnomalyAt[mmsi] = at
	if triggered {
		b.cooldown[mmsi] = true
	}
	return kept
}

func cooldownKey(a core.Anomaly) string {
	switch {
	case a.Code == "MMSI_SIMULTANEOUS_POSITIONS":
		return "simultaneous"
	case a.Code == "TELEPORT":
		return "teleport"
	case a.Code == "POSITION_OUTLIER" && a.DetectorVersion == detector.TeleportVersion:
		return "teleport"
	default:
		return ""
	}
}

// flushHistoryLocked queues one track's RAM history for disk. It is used when
// a track first becomes flagged so its incident has the complete preceding
// track.
func (b *Buffer) flushHistoryLocked(mmsi int64) {
	h := b.history[mmsi]
	if h == nil {
		return
	}
	b.queueFixesLocked(h.fixes(mmsi, &b.sources, 0)...)
	b.dropHistoryLocked(mmsi)
}

// dropHistoryLocked forgets one track's RAM history.
func (b *Buffer) dropHistoryLocked(mmsi int64) {
	h := b.history[mmsi]
	if h == nil {
		return
	}
	b.ramBytes -= h.bytes()
	b.ramFixes -= h.len()
	delete(b.history, mmsi)
}

// ramTotalLocked is everything the RAM budget counts.
func (b *Buffer) ramTotalLocked() int64 {
	return b.ramBytes + b.liveBytesLocked() + b.replay.bytes + b.vessels.bytes()
}

// liveBytesLocked approximates the newest fixes, the high-resolution
// detector rings and the interference tracker.
func (b *Buffer) liveBytesLocked() int64 {
	return int64(len(b.latest))*approxLatestBytes + b.hires.bytes + b.interferenceBytes
}

// enforceLimitLocked drops the oldest RAM-only normal fixes, then pending
// anomalies, until the whole RAM total fits the budget. The newest fix per
// track, the high-resolution detector rings and the replay index (which has its own cap)
// are never evicted here, so the total can stay above a budget too small for
// them.
//
// Once over budget it evicts down to 15/16 of it, so a buffer running at the
// budget evicts in batches instead of on every recorded fix. The oldest
// fixes come off a heap of track heads: O(k log n) for k evictions over n
// tracks, where a scan of all tracks per eviction cost ~1,000 map steps per
// fix at 1,000 vessels.
func (b *Buffer) enforceLimitLocked() {
	if b.cfg.MaxRAMBytes <= 0 || b.ramTotalLocked() <= b.cfg.MaxRAMBytes {
		return
	}
	target := b.cfg.MaxRAMBytes - b.cfg.MaxRAMBytes/16
	heads := make(trackHeads, 0, len(b.history))
	for mmsi, h := range b.history {
		heads = append(heads, trackHead{ts: h.first().ts, mmsi: mmsi, h: h})
	}
	heap.Init(&heads)
	for b.ramTotalLocked() > target && len(heads) > 0 {
		head := &heads[0]
		if head.h.len() == 1 {
			b.dropHistoryLocked(head.mmsi)
			heap.Pop(&heads)
			continue
		}
		before := head.h.bytes()
		head.h.dropFirst()
		b.ramBytes += head.h.bytes() - before
		b.ramFixes--
		head.ts = head.h.first().ts
		heap.Fix(&heads, 0)
	}
	for b.ramTotalLocked() > target && len(b.anomalies) > 0 {
		b.ramBytes -= approxAnomalyBytes(b.anomalies[0])
		b.anomalies = b.anomalies[1:]
	}
}

// trackHeads is a min-heap of history tracks by their oldest fix.
type trackHead struct {
	ts   int64
	mmsi int64
	h    *histTrack
}

type trackHeads []trackHead

func (q trackHeads) Len() int { return len(q) }
func (q trackHeads) Less(i, j int) bool {
	if q[i].ts == q[j].ts {
		return q[i].mmsi < q[j].mmsi
	}
	return q[i].ts < q[j].ts
}
func (q trackHeads) Swap(i, j int) { q[i], q[j] = q[j], q[i] }
func (q *trackHeads) Push(x any)   { *q = append(*q, x.(trackHead)) }
func (q *trackHeads) Pop() any {
	old := *q
	x := old[len(old)-1]
	*q = old[:len(old)-1]
	return x
}

type trackAge struct {
	mmsi int64
	at   time.Time
}

// enforceTrackLimitLocked bounds the number of live tracks. Flagged tracks are
// kept because their history is evidence; unflagged tracks are the ones the
// disk-side store can reconstruct on demand. Evicting a track drops only its
// RAM view, never a persisted row.
func (b *Buffer) enforceTrackLimitLocked() {
	if b.cfg.MaxTracks <= 0 || len(b.latest) <= b.cfg.MaxTracks {
		return
	}
	excess := len(b.latest) - b.cfg.MaxTracks
	victims := make([]trackAge, 0, len(b.latest))
	for mmsi, f := range b.latest {
		if !b.flagged[mmsi] {
			victims = append(victims, trackAge{mmsi: mmsi, at: f.EventTS})
		}
	}
	drop := excess
	if len(victims) < drop {
		drop = len(victims) // All remaining tracks are flagged; keep them.
	}
	sort.Slice(victims, func(i, j int) bool {
		if victims[i].at.Equal(victims[j].at) {
			return victims[i].mmsi < victims[j].mmsi
		}
		return victims[i].at.Before(victims[j].at)
	})
	for _, victim := range victims[:drop] {
		b.dropTrackLocked(victim.mmsi)
	}
}

func (b *Buffer) dropTrackLocked(mmsi int64) {
	b.dropHistoryLocked(mmsi)
	delete(b.latest, mmsi)
	b.hires.drop(mmsi)
	delete(b.lastRecorded, mmsi)
	delete(b.savedCode, mmsi)
	delete(b.savedAt, mmsi)
	delete(b.pendingCode, mmsi)
	delete(b.currentIncident, mmsi)
	delete(b.cleanSince, mmsi)
	delete(b.flagged, mmsi)
	delete(b.lastAnomalyAt, mmsi)
	delete(b.cooldown, mmsi)
}

// Flush writes every remaining RAM fix and flag result to disk. Called on a
// graceful shutdown and after a one-shot ingest.
func (b *Buffer) Flush(ctx context.Context) (int, error) {
	// Queued flagged traffic goes first so a newer RAM copy of a fix wins.
	if err := b.persistQueued(ctx); err != nil {
		return 0, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()

	flagCount := len(b.anomalies)
	byKey := map[fixKey]core.Fix{}
	for mmsi, h := range b.history {
		for _, f := range h.fixes(mmsi, &b.sources, 0) {
			byKey[fixKey{mmsi: f.MMSI, ts: f.EventTS.UnixMilli()}] = f
		}
	}
	for _, f := range b.latest {
		byKey[fixKey{mmsi: f.MMSI, ts: f.EventTS.UnixMilli()}] = f
	}
	fixes := make([]core.Fix, 0, len(byKey))
	for _, f := range byKey {
		fixes = append(fixes, f)
	}
	sortFixes(fixes)

	written := 0
	if len(fixes) > 0 {
		n, err := b.store.UpsertFixes(ctx, fixes)
		if err != nil {
			return written, fmt.Errorf("flush positions: %w", err)
		}
		written = n
		// The temporary newest fixes are recorded now, so replay shows them.
		for _, f := range b.latest {
			b.replay.add(f)
		}
	}
	if len(b.anomalies) > 0 {
		if _, err := b.store.UpsertAnomalies(ctx, b.anomalies); err != nil {
			return written, fmt.Errorf("flush flags: %w", err)
		}
	}

	b.history = map[int64]*histTrack{}
	b.anomalies = nil
	b.ramBytes = 0
	b.ramFixes = 0
	b.log.Printf("saved live traffic to database: %d positions, %d flags", written, flagCount)
	return written, nil
}

// Fixes returns the merged stored/RAM track for one MMSI. RAM wins on a
// duplicate key because it holds the freshest version of a fix.
func (b *Buffer) Fixes(ctx context.Context, mmsi int64, from, to time.Time, limit int) ([]core.Fix, error) {
	n := limit
	if n <= 0 {
		n = 5000
	}
	// Both sources are chronological. Asking for the newest n from each is
	// enough: the newest n of the union can only come from those subsets.
	// Loading the entire history and sorting it per request was the main cost
	// of the map/flags endpoint on small servers.
	//
	// RAM is read before SQLite: a fix moving from the persist queue to disk
	// is then always seen in one of the two.
	b.mu.RLock()
	var history []core.Fix
	if h := b.history[mmsi]; h != nil {
		history = h.fixes(mmsi, &b.sources, n)
	}
	unsaved := b.unsavedFixesLocked(mmsi)
	live := make([]core.Fix, 0, len(history)+len(unsaved)+1)
	live = append(live, history...)
	live = append(live, unsaved...)
	if f, ok := b.latest[mmsi]; ok {
		live = append(live, f)
	}
	sortFixes(live)
	if len(live) > n {
		live = live[len(live)-n:]
	}
	b.mu.RUnlock()
	stored, err := b.store.Fixes(ctx, mmsi, from, to, n)
	if err != nil {
		return nil, err
	}
	merged := mergeFixes(stored, live)
	merged = filterFixes(merged, from, to)
	if len(merged) > n {
		merged = merged[len(merged)-n:]
	}
	return merged, nil
}

// Latest returns the newest fix per MMSI at or before at, overlaid with RAM
// positions. Historical times inside the replay index are answered from RAM
// with no SQLite query except the vessel metadata read; the current time and
// times older than the index use the store.
func (b *Buffer) Latest(ctx context.Context, bbox core.BBox, at time.Time, limit int) ([]core.VesselPosition, error) {
	if at.IsZero() {
		at = b.now().UTC()
	}
	atMS := at.UnixMilli()
	b.mu.RLock()
	if b.replay.covers(atMS) && atMS < b.replay.newest {
		fixes := b.replay.asOf(atMS, bbox, b.latest)
		b.mu.RUnlock()
		return b.withVessels(ctx, fixes, limit)
	}
	b.mu.RUnlock()
	// The final bbox filter runs after this query, so the store must receive
	// the caller's bbox. The limit must be bounded too: store.Latest sizes its
	// result slices from it, and loadLimit would allocate ~176 MiB per poll.
	sqlLimit := limit
	if sqlLimit <= 0 {
		sqlLimit = 1000
	}
	stored, err := b.store.Latest(ctx, bbox, at, sqlLimit)
	if err != nil {
		return nil, err
	}
	b.mu.RLock()
	live := map[int64]core.Fix{}
	for mmsi, f := range b.latest {
		live[mmsi] = f
	}
	b.mu.RUnlock()

	byMMSI := map[int64]core.VesselPosition{}
	ids := make([]any, 0, len(stored)+len(live))
	for _, row := range stored {
		byMMSI[row.Fix.MMSI] = row
		ids = append(ids, row.Fix.MMSI)
	}
	for mmsi, f := range live {
		// A future fix must not hide the newest stored fix at or before `at`.
		if !fixInBBox(f, bbox) || f.EventTS.After(at) {
			continue
		}
		row, ok := byMMSI[mmsi]
		if !ok {
			row = core.VesselPosition{Vessel: core.Vessel{MMSI: mmsi, Flag: "??", Source: f.Source}}
			ids = append(ids, mmsi)
		}
		row.Fix = f
		byMMSI[mmsi] = row
	}
	vessels, err := b.store.VesselsByMMSI(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]core.VesselPosition, 0, len(byMMSI))
	for mmsi, row := range byMMSI {
		if v, ok := vessels[mmsi]; ok {
			row.Vessel = v
		}
		if !fixInBBox(row.Fix, bbox) {
			continue
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Fix.EventTS.Equal(out[j].Fix.EventTS) {
			return out[i].Fix.MMSI < out[j].Fix.MMSI
		}
		return out[i].Fix.EventTS.After(out[j].Fix.EventTS)
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// withVessels attaches metadata to fixes already sorted newest first.
func (b *Buffer) withVessels(ctx context.Context, fixes []core.Fix, limit int) ([]core.VesselPosition, error) {
	if limit > 0 && len(fixes) > limit {
		fixes = fixes[:limit]
	}
	ids := make([]int64, len(fixes))
	for i, f := range fixes {
		ids[i] = f.MMSI
	}
	vessels, err := b.vessels.get(ctx, b.store, ids)
	if err != nil {
		return nil, err
	}
	out := make([]core.VesselPosition, len(fixes))
	for i, f := range fixes {
		v, ok := vessels[f.MMSI]
		if !ok {
			v = core.Vessel{MMSI: f.MMSI, Flag: "??", Source: f.Source}
		}
		out[i] = core.VesselPosition{Vessel: v, Fix: f}
	}
	return out, nil
}

// Vessel returns metadata plus the newest fix, including RAM-only positions.
func (b *Buffer) Vessel(ctx context.Context, mmsi int64) (*core.Vessel, *core.Fix, error) {
	v, fix, err := b.store.Vessel(ctx, mmsi)
	if err != nil {
		return nil, nil, err
	}
	b.mu.RLock()
	live, ok := b.latest[mmsi]
	b.mu.RUnlock()
	if ok && (fix == nil || live.EventTS.After(fix.EventTS) || live.EventTS.Equal(fix.EventTS)) {
		fix = &live
	}
	if v == nil && fix != nil {
		vessels, err := b.store.VesselsByMMSI(ctx, []any{mmsi})
		if err != nil {
			return nil, nil, err
		}
		if found, ok := vessels[mmsi]; ok {
			v = &found
		} else {
			v = &core.Vessel{MMSI: mmsi, Flag: "??", Source: fix.Source}
		}
	}
	return v, fix, nil
}

// AllFixes returns stored fixes grouped by MMSI, for batch detectors.
func (b *Buffer) AllFixes(ctx context.Context, from, to time.Time, maxRows int) (map[int64][]core.Fix, error) {
	return b.store.AllFixes(ctx, from, to, maxRows)
}

// ResetIncidents clears all live anomaly and incident state after the
// on-disk incident table has been replaced. The caller is responsible for
// stopping ingestion before this call so no snapshot is half-evaluated.
func (b *Buffer) ResetIncidents(ctx context.Context) error {
	if err := b.Load(ctx); err != nil {
		return err
	}
	b.version.Add(1)
	return nil
}

// Anomalies merges persisted flags with pending RAM-only results.
func (b *Buffer) Anomalies(ctx context.Context, from, to time.Time, limit int) ([]core.Anomaly, error) {
	n := limit
	if n <= 0 {
		n = 5000
	}
	// Over-fetch slightly so merged/deduplicated rows can still fill the cap.
	// The store already applies ORDER BY started_at DESC LIMIT.
	fetch := n * 2
	// RAM first, as in Fixes, so a queued anomaly is never missed.
	b.mu.RLock()
	pending := append(b.unsavedAnomaliesLocked(), b.anomalies...)
	b.mu.RUnlock()
	stored, err := b.store.Anomalies(ctx, from, to, fetch)
	if err != nil {
		return nil, err
	}
	sort.Slice(pending, func(i, j int) bool {
		return pending[i].StartedAt.Before(pending[j].StartedAt)
	})
	if len(pending) > fetch {
		pending = pending[len(pending)-fetch:]
	}
	type anomalyKey struct {
		mmsi    int64
		code    string
		version string
		start   int64
		end     int64
	}
	byKey := map[anomalyKey]core.Anomaly{}
	for _, a := range append(stored, pending...) {
		key := anomalyKey{a.MMSI, a.Code, a.DetectorVersion, a.StartedAt.UnixMilli(), a.EndedAt.UnixMilli()}
		if _, ok := byKey[key]; !ok {
			byKey[key] = a
		}
	}
	out := make([]core.Anomaly, 0, len(byKey))
	for _, a := range byKey {
		if !from.IsZero() && a.StartedAt.Before(from) {
			continue
		}
		if !to.IsZero() && a.StartedAt.After(to) {
			continue
		}
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].StartedAt.Equal(out[j].StartedAt) {
			return out[i].ID > out[j].ID
		}
		return out[i].StartedAt.After(out[j].StartedAt)
	})
	if len(out) > n {
		out = out[:n]
	}
	return out, nil
}

// Stats reports RAM usage and the merged time span of the live view.
func (b *Buffer) Stats(ctx context.Context) (Stats, error) {
	stats := Stats{MaxRAMBytes: b.cfg.MaxRAMBytes, MaxTracks: b.cfg.MaxTracks}
	b.mu.RLock()
	stats.HistoryBytes = b.ramBytes
	stats.LiveBytes = b.liveBytesLocked()
	stats.VesselCacheBytes = b.vessels.bytes()
	stats.RAMBytes = b.ramTotalLocked()
	stats.ReplayFixes = b.replay.fixes
	stats.ReplayBytes = b.replay.bytes
	stats.Tracks = len(b.latest)
	stats.PendingAnomalies = len(b.anomalies)
	stats.RAMPositions = b.ramFixes + len(b.latest)
	// Every recorded fix is in the replay index, and a track's first fix is
	// always recorded, so the index's ends plus the newest live fix give the
	// span without walking the RAM maps.
	if b.replay.fixes > 0 {
		stats = extendSpan(stats, time.UnixMilli(b.replay.oldest).UTC())
		stats = extendSpan(stats, time.UnixMilli(b.replay.newest).UTC())
	}
	stats = extendSpan(stats, b.newestLive)
	b.mu.RUnlock()

	if stats.FirstFix.IsZero() || stats.LastFix.IsZero() {
		stored, err := b.store.Stats(ctx)
		if err != nil {
			return stats, err
		}
		if stats.FirstFix.IsZero() {
			stats.FirstFix = stored.FirstFix
		}
		if stats.LastFix.IsZero() {
			stats.LastFix = stored.LastFix
		}
	}
	return stats, nil
}

func extendSpan(s Stats, ts time.Time) Stats {
	if ts.IsZero() {
		return s
	}
	if s.FirstFix.IsZero() || ts.Before(s.FirstFix) {
		s.FirstFix = ts
	}
	if s.LastFix.IsZero() || ts.After(s.LastFix) {
		s.LastFix = ts
	}
	return s
}

type fixKey struct {
	mmsi int64
	ts   int64
}

func mergeFixes(a, b []core.Fix) []core.Fix {
	byKey := map[fixKey]core.Fix{}
	for _, f := range a {
		byKey[fixKey{f.MMSI, f.EventTS.UnixMilli()}] = f
	}
	for _, f := range b {
		byKey[fixKey{f.MMSI, f.EventTS.UnixMilli()}] = f
	}
	out := make([]core.Fix, 0, len(byKey))
	for _, f := range byKey {
		out = append(out, f)
	}
	sortFixes(out)
	return out
}

func sortFixes(fixes []core.Fix) {
	sort.Slice(fixes, func(i, j int) bool {
		if fixes[i].EventTS.Equal(fixes[j].EventTS) {
			return fixes[i].MMSI < fixes[j].MMSI
		}
		return fixes[i].EventTS.Before(fixes[j].EventTS)
	})
}

func filterFixes(fixes []core.Fix, from, to time.Time) []core.Fix {
	out := make([]core.Fix, 0, len(fixes))
	for _, f := range fixes {
		if !from.IsZero() && f.EventTS.Before(from) {
			continue
		}
		if !to.IsZero() && f.EventTS.After(to) {
			continue
		}
		out = append(out, f)
	}
	return out
}

func fixInBBox(f core.Fix, bbox core.BBox) bool {
	return f.Lon >= bbox.MinLon && f.Lon <= bbox.MaxLon && f.Lat >= bbox.MinLat && f.Lat <= bbox.MaxLat
}

func approxAnomalyBytes(a core.Anomaly) int64 {
	return int64(approxAnomalyOverhead + len(a.Summary) + len(a.Evidence))
}
