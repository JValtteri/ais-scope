// Package store owns the bounded local SQLite database used by the POC.
// Production will replace this package with Postgres/TimescaleDB but keep the
// same read/write methods.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"ais-scope/internal/core"
)

const schema = `
CREATE TABLE IF NOT EXISTS position (
    mmsi         INTEGER NOT NULL,
    event_ts     INTEGER NOT NULL,
    received_at  INTEGER NOT NULL,
    lat          REAL NOT NULL,
    lon          REAL NOT NULL,
    sog          REAL,
    cog          REAL,
    heading      REAL,
    rot          REAL,
    nav_status   INTEGER,
    pos_accuracy INTEGER NOT NULL,
    raim         INTEGER NOT NULL,
    msg_type     INTEGER NOT NULL,
    source       TEXT NOT NULL,
    flag_code    TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (mmsi, event_ts)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS position_event_ts_idx ON position(event_ts);

-- One row per MMSI keeps the "latest position" API an indexed lookup instead
-- of a window-function sort over the whole history on every request.
CREATE TABLE IF NOT EXISTS latest_position (
    mmsi         INTEGER NOT NULL,
    event_ts     INTEGER NOT NULL,
    received_at  INTEGER NOT NULL,
    lat          REAL NOT NULL,
    lon          REAL NOT NULL,
    sog          REAL,
    cog          REAL,
    heading      REAL,
    rot          REAL,
    nav_status   INTEGER,
    pos_accuracy INTEGER NOT NULL,
    raim         INTEGER NOT NULL,
    msg_type     INTEGER NOT NULL,
    source       TEXT NOT NULL,
    flag_code    TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (mmsi)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS latest_position_event_ts_idx ON latest_position(event_ts);

CREATE TABLE IF NOT EXISTS vessel (
    mmsi        INTEGER PRIMARY KEY,
    name        TEXT NOT NULL DEFAULT '',
    call_sign   TEXT NOT NULL DEFAULT '',
    imo         INTEGER,
    ship_type   INTEGER,
    flag        TEXT NOT NULL DEFAULT '??',
    length_m    REAL,
    beam_m      REAL,
    draught_m   REAL,
    destination TEXT NOT NULL DEFAULT '',
    updated_at  INTEGER NOT NULL,
    source      TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS ingest_state (
    source         TEXT PRIMARY KEY,
    last_success_at INTEGER,
    last_error     TEXT NOT NULL DEFAULT '',
    snapshots      INTEGER NOT NULL DEFAULT 0,
    rows_total     INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS anomaly (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    mmsi             INTEGER NOT NULL,
    code             TEXT NOT NULL,
    detector_version TEXT NOT NULL,
    started_at       INTEGER NOT NULL,
    ended_at         INTEGER NOT NULL,
    severity         REAL NOT NULL,
    confidence       REAL NOT NULL,
    summary          TEXT NOT NULL,
    evidence         TEXT NOT NULL,
    incident_id      INTEGER NOT NULL DEFAULT 0,
    related_mmsi     INTEGER NOT NULL DEFAULT 0,
    UNIQUE (mmsi, code, detector_version, started_at, ended_at)
);
CREATE INDEX IF NOT EXISTS anomaly_started_at_idx ON anomaly(started_at);
CREATE INDEX IF NOT EXISTS anomaly_mmsi_idx ON anomaly(mmsi);
`

const fixColumns = `mmsi, event_ts, received_at, lat, lon, sog, cog, heading, rot,
    nav_status, pos_accuracy, raim, msg_type, source, flag_code`

// flaggedMMSI selects every vessel named by a finding, as subject or as the
// other vessel of a pair.
const flaggedMMSI = `SELECT mmsi FROM anomaly UNION SELECT related_mmsi FROM anomaly WHERE related_mmsi <> 0`

// DefaultFlaggedRetention keeps tracks with review flags for a year; unflagged
// history uses the shorter retention supplied to Open.
const DefaultFlaggedRetention = 365 * 24 * time.Hour

// flaggedCapRatio bounds flagged history under cap pressure: once the size
// cap has cut unflagged traffic back to a horizon of H, flagged history older
// than flaggedCapRatio*H ages out too. Flagged tracks still outlive ordinary
// traffic, but stale findings can no longer pin the file at its cap while
// unflagged retention collapses to hours.
const flaggedCapRatio = 4

// Store is a single-file, size-bounded store.
type Store struct {
	db        *sql.DB
	healthDB  *sql.DB
	path      string
	maxBytes  int64
	retention time.Duration

	// Row counters for /health, counted once at Open and then kept up to
	// date from upsert and prune results, so health never scans a table.
	// They cover writes made through this Store; another process writing the
	// same file is only picked up on the next Open.
	countMu   sync.Mutex
	positions int
	anomalies int
	vesselIDs map[int64]struct{}

	// capCutoffUnflagged and capCutoffAll (Unix ms) are the newest event times
	// the size cap has deleted below, for unflagged tracks and for all tracks.
	// PruneCutoffs reports them so RAM mirrors of the history (the replay
	// index) can drop the same rows. Guarded by countMu.
	capCutoffUnflagged int64
	capCutoffAll       int64
	// capCutoffFlagged is the horizon below which the size cap has deleted
	// flagged history while unflagged traffic was still stored.
	capCutoffFlagged int64

	// balance is the flagged/unflagged split as of the prune at balanceAt.
	// Guarded by countMu.
	balance   historyBalance
	balanceAt time.Time
}

// Open creates or opens a database. maxBytes is a hard ceiling: the ingestor
// prunes old positions until the file is below 80% of it.
func Open(path string, maxBytes int64, retention time.Duration) (*Store, error) {
	if maxBytes <= 0 {
		return nil, fmt.Errorf("maxBytes must be positive")
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// One connection keeps the POC free of SQLite lock contention.
	db.SetMaxOpenConns(1)
	s := &Store{db: db, path: path, maxBytes: maxBytes, retention: retention}
	// auto_vacuum must be selected before WAL is enabled; SQLite silently
	// ignores the change once a WAL file exists. Both must be set before the
	// schema is created.
	for _, pragma := range []string{
		"PRAGMA auto_vacuum = INCREMENTAL",
		"PRAGMA busy_timeout = 5000",
		"PRAGMA synchronous = NORMAL",
	} {
		if _, err := db.Exec(pragma); err != nil {
			db.Close()
			return nil, fmt.Errorf("%s: %w", pragma, err)
		}
	}
	// WAL keeps committed rows durable across an abrupt restart while the API
	// reads concurrently with ingestion. The byte budget below counts the WAL
	// and shared-memory files too, so enabling it cannot hide data growth.
	var journalMode string
	if err := db.QueryRow("PRAGMA journal_mode = WAL").Scan(&journalMode); err != nil {
		db.Close()
		return nil, fmt.Errorf("PRAGMA journal_mode = WAL: %w", err)
	}
	if _, err := db.Exec(fmt.Sprintf("PRAGMA journal_size_limit = %d", journalLimit(maxBytes))); err != nil {
		db.Close()
		return nil, fmt.Errorf("PRAGMA journal_size_limit: %w", err)
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("create schema: %w", err)
	}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate schema: %w", err)
	}
	if err := s.backfillLatest(); err != nil {
		db.Close()
		return nil, fmt.Errorf("backfill latest positions: %w", err)
	}
	if err := s.loadCounts(); err != nil {
		db.Close()
		return nil, fmt.Errorf("count rows: %w", err)
	}
	healthDB, err := openHealthDB(path)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("open health read pool: %w", err)
	}
	s.healthDB = healthDB
	return s, nil
}

// loadCounts seeds the /health row counters. It runs once, before any write.
func (s *Store) loadCounts() error {
	if err := s.db.QueryRow("SELECT COUNT(*) FROM position").Scan(&s.positions); err != nil {
		return err
	}
	if err := s.db.QueryRow("SELECT COUNT(*) FROM anomaly").Scan(&s.anomalies); err != nil {
		return err
	}
	rows, err := s.db.Query("SELECT mmsi FROM vessel")
	if err != nil {
		return err
	}
	defer rows.Close()
	s.vesselIDs = map[int64]struct{}{}
	for rows.Next() {
		var mmsi int64
		if err := rows.Scan(&mmsi); err != nil {
			return err
		}
		s.vesselIDs[mmsi] = struct{}{}
	}
	return rows.Err()
}

// addCounts applies a committed change to the row counters.
func (s *Store) addCounts(positions, anomalies int) {
	s.countMu.Lock()
	s.positions += positions
	s.anomalies += anomalies
	if s.positions < 0 {
		s.positions = 0
	}
	if s.anomalies < 0 {
		s.anomalies = 0
	}
	s.countMu.Unlock()
}

// openHealthDB returns a read-only connection used only by /health counters.
// The main pool has one connection so a long map query cannot block these
// lightweight reads; WAL mode lets both connections read committed data.
func openHealthDB(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	for _, pragma := range []string{
		"PRAGMA busy_timeout = 5000",
		"PRAGMA query_only = 1",
	} {
		if _, err := db.Exec(pragma); err != nil {
			db.Close()
			return nil, fmt.Errorf("%s: %w", pragma, err)
		}
	}
	return db, nil
}

// readDB is the connection used for committed-data reads that must stay
// responsive while the main pool is busy.
func (s *Store) readDB() *sql.DB {
	if s.healthDB != nil {
		return s.healthDB
	}
	return s.db
}

// backfillLatest populates or repairs the indexed latest-position table for
// databases created before it existed. The timestamp guard keeps a newer row
// written by a concurrent process intact.
func (s *Store) backfillLatest() error {
	_, err := s.db.Exec(`
INSERT INTO latest_position
 (mmsi, event_ts, received_at, lat, lon, sog, cog, heading, rot,
  nav_status, pos_accuracy, raim, msg_type, source, flag_code)
SELECT p.mmsi, p.event_ts, p.received_at, p.lat, p.lon, p.sog, p.cog, p.heading,
       p.rot, p.nav_status, p.pos_accuracy, p.raim, p.msg_type, p.source, p.flag_code
FROM position p
JOIN (SELECT mmsi, MAX(event_ts) AS event_ts FROM position GROUP BY mmsi) newest
  ON newest.mmsi = p.mmsi AND newest.event_ts = p.event_ts
ON CONFLICT(mmsi) DO UPDATE SET
 event_ts=excluded.event_ts, received_at=excluded.received_at, lat=excluded.lat,
 lon=excluded.lon, sog=excluded.sog, cog=excluded.cog, heading=excluded.heading,
 rot=excluded.rot, nav_status=excluded.nav_status, pos_accuracy=excluded.pos_accuracy,
 raim=excluded.raim, msg_type=excluded.msg_type, source=excluded.source,
 flag_code=excluded.flag_code
WHERE excluded.event_ts >= latest_position.event_ts`)
	return err
}

// unflaggedRetention is the retention supplied at open time, with a POC default.
func (s *Store) unflaggedRetention() time.Duration {
	if s.retention > 0 {
		return s.retention
	}
	return 24 * time.Hour
}

func journalLimit(maxBytes int64) int64 {
	limit := maxBytes / 8
	if limit < 64<<10 {
		limit = 64 << 10
	}
	return limit
}

// migrate adds columns introduced after the first POC schema. CREATE TABLE
// IF NOT EXISTS cannot update an existing file, so each addition is explicit.
func (s *Store) migrate() error {
	for table, columns := range map[string][]string{
		"position": {"flag_code"},
		"anomaly":  {"incident_id", "related_mmsi"},
	} {
		names, err := s.tableColumns(table)
		if err != nil {
			return err
		}
		for _, column := range columns {
			if names[column] {
				continue
			}
			def := "INTEGER"
			if column == "flag_code" {
				def = "TEXT NOT NULL DEFAULT ''"
			} else if column == "incident_id" || column == "related_mmsi" {
				def = "INTEGER NOT NULL DEFAULT 0"
			}
			if _, err := s.db.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, column, def)); err != nil {
				return err
			}
		}
	}
	// Indexes the flagged-vessel set reads without touching anomaly rows
	// (findings carry kilobytes of evidence each). It needs related_mmsi, so
	// it is created here rather than in the schema.
	if _, err := s.db.Exec("CREATE INDEX IF NOT EXISTS anomaly_related_mmsi_idx ON anomaly(related_mmsi)"); err != nil {
		return fmt.Errorf("create anomaly_related_mmsi_idx: %w", err)
	}
	// Older versions materialised replay buckets in SQLite. Replay now reads
	// the in-memory index in the traffic package, so the tables are dead
	// weight; dropping a table also drops its index.
	for _, table := range []string{"replay_snapshot", "replay_snapshot_meta"} {
		if _, err := s.db.Exec("DROP TABLE IF EXISTS " + table); err != nil {
			return fmt.Errorf("drop %s: %w", table, err)
		}
	}
	return nil
}

func (s *Store) tableColumns(table string) (map[string]bool, error) {
	rows, err := s.db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var cid, notNull, pk int
		var name, typ string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			return nil, err
		}
		out[name] = true
	}
	return out, rows.Err()
}

// Close checkpoints the WAL into the main file so a clean shutdown leaves a
// single self-contained database that can be copied or reopened elsewhere.
func (s *Store) Close() error {
	// Close the independent reader before checkpointing so it cannot hold a
	// WAL read lock open during the truncate.
	if s.healthDB != nil {
		_ = s.healthDB.Close()
		s.healthDB = nil
	}
	if _, err := s.db.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		_ = s.db.Close()
		return err
	}
	return s.db.Close()
}

func (s *Store) DB() *sql.DB { return s.db }

// IngestState is the health record for one source.
type IngestState struct {
	Source        string
	LastSuccessAt time.Time
	LastError     string
	Snapshots     int
	RowsTotal     int
}

type Stats struct {
	Positions         int
	Vessels           int
	Anomalies         int
	DBBytes           int64
	MaxDBBytes        int64
	RetentionH        float64
	FlaggedRetentionH float64
	FirstFix          time.Time
	LastFix           time.Time
	// FlaggedPositions is how many stored positions belong to tracks with a
	// finding, and UnflaggedHorizonH how far back unflagged history reaches,
	// both as of the last prune (zero before the first). The size cap can
	// pull the horizon well under RetentionH.
	FlaggedPositions  int
	UnflaggedHorizonH float64
}

type scanner interface {
	Scan(dest ...any) error
}

// UpsertFixes inserts or updates fixes using (mmsi, event_ts) as the key. The
// indexed latest-position table is updated in the same transaction.
func (s *Store) UpsertFixes(ctx context.Context, fixes []core.Fix) (int, error) {
	if len(fixes) == 0 {
		return 0, nil
	}
	if err := s.PersistBatch(ctx, fixes, nil); err != nil {
		return 0, err
	}
	return len(fixes), nil
}

// PersistBatch writes fixes and anomalies in one transaction, in order, so a
// later fix for the same key wins. The live buffer uses it to write one
// ingest snapshot's flagged traffic with a single commit (one fsync on the
// SD card) instead of one transaction per fix.
func (s *Store) PersistBatch(ctx context.Context, fixes []core.Fix, anomalies []core.Anomaly) error {
	if len(fixes) == 0 && len(anomalies) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	newFixes, err := upsertFixesTx(ctx, tx, fixes)
	if err != nil {
		return err
	}
	newAnomalies, err := upsertAnomaliesTx(ctx, tx, anomalies)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.addCounts(newFixes, newAnomalies)
	return nil
}

// upsertFixesTx writes fixes and returns how many were new rows. The insert
// and the update are separate statements because an upsert reports one
// change either way, and the row counters need to tell them apart.
func upsertFixesTx(ctx context.Context, tx *sql.Tx, fixes []core.Fix) (int, error) {
	if len(fixes) == 0 {
		return 0, nil
	}
	stmt, err := tx.PrepareContext(ctx, `
INSERT INTO position
 (mmsi, event_ts, received_at, lat, lon, sog, cog, heading, rot, nav_status,
  pos_accuracy, raim, msg_type, source, flag_code)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(mmsi, event_ts) DO NOTHING`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	updateStmt, err := tx.PrepareContext(ctx, `
UPDATE position SET
 received_at=?3, lat=?4, lon=?5, sog=?6, cog=?7, heading=?8, rot=?9,
 nav_status=?10, pos_accuracy=?11, raim=?12, msg_type=?13, source=?14,
 flag_code=?15
WHERE mmsi=?1 AND event_ts=?2`)
	if err != nil {
		return 0, err
	}
	defer updateStmt.Close()
	latestStmt, err := tx.PrepareContext(ctx, `
INSERT INTO latest_position
 (mmsi, event_ts, received_at, lat, lon, sog, cog, heading, rot, nav_status,
  pos_accuracy, raim, msg_type, source, flag_code)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(mmsi) DO UPDATE SET
 event_ts=excluded.event_ts, received_at=excluded.received_at, lat=excluded.lat,
 lon=excluded.lon, sog=excluded.sog, cog=excluded.cog, heading=excluded.heading,
 rot=excluded.rot, nav_status=excluded.nav_status, pos_accuracy=excluded.pos_accuracy,
 raim=excluded.raim, msg_type=excluded.msg_type, source=excluded.source,
 flag_code=excluded.flag_code
WHERE excluded.event_ts >= latest_position.event_ts`)
	if err != nil {
		return 0, err
	}
	defer latestStmt.Close()

	// Only the newest fix per MMSI can change the live position.
	newest := make(map[int64]core.Fix)
	inserted := 0
	for _, f := range fixes {
		args := fixArgs(f)
		res, err := stmt.ExecContext(ctx, args...)
		if err != nil {
			return 0, fmt.Errorf("upsert fix %d/%s: %w", f.MMSI, f.EventTS, err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			inserted++
		} else if _, err := updateStmt.ExecContext(ctx, args...); err != nil {
			return 0, fmt.Errorf("update fix %d/%s: %w", f.MMSI, f.EventTS, err)
		}
		if old, ok := newest[f.MMSI]; !ok || !f.EventTS.Before(old.EventTS) {
			newest[f.MMSI] = f
		}
	}
	for _, f := range newest {
		if _, err := latestStmt.ExecContext(ctx, fixArgs(f)...); err != nil {
			return 0, fmt.Errorf("upsert latest fix %d/%s: %w", f.MMSI, f.EventTS, err)
		}
	}
	return inserted, nil
}

func fixArgs(f core.Fix) []any {
	return []any{
		f.MMSI, f.EventTS.UnixMilli(), f.ReceivedAt.UnixMilli(),
		f.Lat, f.Lon, nullableFloat(f.SOG), nullableFloat(f.COG),
		nullableFloat(f.Heading), nullableFloat(f.ROT), nullableInt(f.NavStatus),
		boolInt(f.PosAccuracy), boolInt(f.RAIM), f.MsgType, f.Source, f.FlagCode,
	}
}

// UpsertVessels stores the latest metadata snapshot.
func (s *Store) UpsertVessels(ctx context.Context, vessels []core.Vessel) (int, error) {
	if len(vessels) == 0 {
		return 0, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `
INSERT INTO vessel
 (mmsi, name, call_sign, imo, ship_type, flag, length_m, beam_m, draught_m,
  destination, updated_at, source)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(mmsi) DO UPDATE SET
 name=excluded.name, call_sign=excluded.call_sign, imo=excluded.imo,
 ship_type=excluded.ship_type, flag=excluded.flag, length_m=excluded.length_m,
 beam_m=excluded.beam_m, draught_m=excluded.draught_m,
 destination=excluded.destination, updated_at=excluded.updated_at,
 source=excluded.source`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	for _, v := range vessels {
		_, err := stmt.ExecContext(ctx,
			v.MMSI, v.Name, v.CallSign, nullableInt64(v.IMO), nullableInt(v.ShipType),
			v.Flag, nullableFloat(v.LengthM), nullableFloat(v.BeamM),
			nullableFloat(v.DraughtM), v.Destination, v.UpdatedAt.UnixMilli(), v.Source)
		if err != nil {
			return 0, fmt.Errorf("upsert vessel %d: %w", v.MMSI, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	s.countMu.Lock()
	for _, v := range vessels {
		s.vesselIDs[v.MMSI] = struct{}{}
	}
	s.countMu.Unlock()
	return len(vessels), nil
}

// Anomalies are upserted as an insert plus an update by the unique key, so
// the row counters can tell new findings from refreshed ones.
const (
	insertAnomalySQL = `
INSERT INTO anomaly
 (mmsi, code, detector_version, started_at, ended_at, severity, confidence, summary, evidence, incident_id, related_mmsi)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(mmsi, code, detector_version, started_at, ended_at) DO NOTHING`
	updateAnomalySQL = `
UPDATE anomaly SET
 severity=?6, confidence=?7, summary=?8, evidence=?9, incident_id=?10, related_mmsi=?11
WHERE mmsi=?1 AND code=?2 AND detector_version=?3 AND started_at=?4 AND ended_at=?5`
)

type anomalyStmts struct{ insert, update *sql.Stmt }

func prepareAnomalyStmts(ctx context.Context, tx *sql.Tx) (anomalyStmts, func(), error) {
	insert, err := tx.PrepareContext(ctx, insertAnomalySQL)
	if err != nil {
		return anomalyStmts{}, nil, err
	}
	update, err := tx.PrepareContext(ctx, updateAnomalySQL)
	if err != nil {
		insert.Close()
		return anomalyStmts{}, nil, err
	}
	return anomalyStmts{insert, update}, func() { insert.Close(); update.Close() }, nil
}

// insertAnomaly upserts one finding and reports whether it was a new row.
func insertAnomaly(ctx context.Context, stmts anomalyStmts, a core.Anomaly) (bool, error) {
	evidence := a.Evidence
	if len(evidence) == 0 {
		evidence = json.RawMessage(`{}`)
	}
	args := []any{a.MMSI, a.Code, a.DetectorVersion,
		a.StartedAt.UnixMilli(), a.EndedAt.UnixMilli(), a.Severity,
		a.Confidence, a.Summary, string(evidence), a.IncidentID, a.RelatedMMSI}
	res, err := stmts.insert.ExecContext(ctx, args...)
	if err != nil {
		return false, fmt.Errorf("insert anomaly %d: %w", a.MMSI, err)
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return true, nil
	}
	if _, err := stmts.update.ExecContext(ctx, args...); err != nil {
		return false, fmt.Errorf("update anomaly %d: %w", a.MMSI, err)
	}
	return false, nil
}

// UpsertAnomalies stores detector results idempotently.
func (s *Store) UpsertAnomalies(ctx context.Context, anomalies []core.Anomaly) (int, error) {
	if len(anomalies) == 0 {
		return 0, nil
	}
	if err := s.PersistBatch(ctx, nil, anomalies); err != nil {
		return 0, err
	}
	return len(anomalies), nil
}

func upsertAnomaliesTx(ctx context.Context, tx *sql.Tx, anomalies []core.Anomaly) (int, error) {
	if len(anomalies) == 0 {
		return 0, nil
	}
	stmts, closeStmts, err := prepareAnomalyStmts(ctx, tx)
	if err != nil {
		return 0, err
	}
	defer closeStmts()
	inserted := 0
	for _, a := range anomalies {
		isNew, err := insertAnomaly(ctx, stmts, a)
		if err != nil {
			return 0, err
		}
		if isNew {
			inserted++
		}
	}
	return inserted, nil
}

// DeleteAnomalies removes stored findings by their unique key (MMSI, code,
// detector version, start and end) and returns how many rows went. Keys not
// stored are ignored. The live buffer uses it to retract a finding that a
// later, more specific one superseded.
func (s *Store) DeleteAnomalies(ctx context.Context, anomalies []core.Anomaly) (int, error) {
	if len(anomalies) == 0 {
		return 0, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `
DELETE FROM anomaly
WHERE mmsi=? AND code=? AND detector_version=? AND started_at=? AND ended_at=?`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	deleted := 0
	for _, a := range anomalies {
		res, err := stmt.ExecContext(ctx, a.MMSI, a.Code, a.DetectorVersion,
			a.StartedAt.UnixMilli(), a.EndedAt.UnixMilli())
		if err != nil {
			return 0, fmt.Errorf("delete anomaly %d: %w", a.MMSI, err)
		}
		n, _ := res.RowsAffected()
		deleted += int(n)
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	s.addCounts(0, -deleted)
	return deleted, nil
}

// RelabelFlagCode swaps one detector code for another in the flag signature
// of a vessel's stored positions with event_ts in [from, until]. The live
// buffer uses it when a later finding supersedes an emitted one, so no stored
// flag names a finding that was retracted. The signature stays sorted and
// without duplicates.
func (s *Store) RelabelFlagCode(ctx context.Context, mmsi int64, oldCode, newCode string, from, until time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, table := range []string{"position", "latest_position"} {
		rows, err := tx.QueryContext(ctx,
			"SELECT event_ts, flag_code FROM "+table+" WHERE mmsi=? AND event_ts>=? AND event_ts<=? AND flag_code<>''",
			mmsi, from.UnixMilli(), until.UnixMilli())
		if err != nil {
			return err
		}
		type change struct {
			ts   int64
			code string
		}
		var changes []change
		for rows.Next() {
			var ts int64
			var code string
			if err := rows.Scan(&ts, &code); err != nil {
				rows.Close()
				return err
			}
			parts := strings.Split(code, ",")
			if !slices.Contains(parts, oldCode) {
				continue
			}
			set := map[string]bool{newCode: true}
			for _, p := range parts {
				if p != oldCode {
					set[p] = true
				}
			}
			out := make([]string, 0, len(set))
			for p := range set {
				out = append(out, p)
			}
			sort.Strings(out)
			changes = append(changes, change{ts, strings.Join(out, ",")})
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, c := range changes {
			if _, err := tx.ExecContext(ctx,
				"UPDATE "+table+" SET flag_code=? WHERE mmsi=? AND event_ts=?", c.code, mmsi, c.ts); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// FlagCodeUpdate refreshes the flag signature stored alongside a position.
// Keeping it in step with the anomaly table prevents the live buffer from
// restoring stale incident state on the next restart.
type FlagCodeUpdate struct {
	MMSI    int64
	EventTS time.Time
	Code    string
}

// ReplaceIncidents atomically swaps all stored findings for a freshly
// re-evaluated set and refreshes the flag codes of the positions they came
// from. A failed migration therefore never leaves the database half-updated.
func (s *Store) ReplaceIncidents(ctx context.Context, anomalies []core.Anomaly, flagCodes []FlagCodeUpdate) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "DELETE FROM anomaly"); err != nil {
		return 0, fmt.Errorf("delete old anomalies: %w", err)
	}
	stmts, closeStmts, err := prepareAnomalyStmts(ctx, tx)
	if err != nil {
		return 0, err
	}
	defer closeStmts()
	rows := 0
	for _, a := range anomalies {
		isNew, err := insertAnomaly(ctx, stmts, a)
		if err != nil {
			return 0, err
		}
		if isNew {
			rows++
		}
	}
	for _, update := range flagCodes {
		ts := update.EventTS.UnixMilli()
		if _, err := tx.ExecContext(ctx,
			"UPDATE position SET flag_code=? WHERE mmsi=? AND event_ts=?",
			update.Code, update.MMSI, ts); err != nil {
			return 0, fmt.Errorf("update position flag code: %w", err)
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE latest_position SET flag_code=? WHERE mmsi=? AND event_ts=?",
			update.Code, update.MMSI, ts); err != nil {
			return 0, fmt.Errorf("update latest flag code: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	s.countMu.Lock()
	s.anomalies = rows
	s.countMu.Unlock()
	return len(anomalies), nil
}

// MaxIncidentID returns the highest incident id currently stored. Re-evaluation
// continues from it so a browser's review markers never silently move to a
// different incident.
func (s *Store) MaxIncidentID(ctx context.Context) (int64, error) {
	var maxID int64
	if err := s.db.QueryRowContext(ctx, "SELECT COALESCE(MAX(incident_id), 0) FROM anomaly").Scan(&maxID); err != nil {
		return 0, err
	}
	return maxID, nil
}

// Latest returns the newest fix per MMSI at or before at, limited to bbox.
// Current-time lookups use the indexed latest-position table. Historical
// lookups are a read-only per-MMSI MAX query. Replay playback normally never
// reaches it: traffic.Buffer answers historical times from its in-memory
// index and only falls back here for times older than that index.
func (s *Store) Latest(ctx context.Context, bbox core.BBox, at time.Time, limit int) ([]core.VesselPosition, error) {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	if limit <= 0 {
		limit = 1000
	}
	prealloc := limit
	if prealloc > 1024 {
		prealloc = 1024
	}
	var newest sql.NullInt64
	if err := s.db.QueryRowContext(ctx, "SELECT MAX(event_ts) FROM latest_position").Scan(&newest); err != nil {
		return nil, err
	}
	var fixes []core.Fix
	if !newest.Valid || at.UnixMilli() >= newest.Int64 {
		rows, err := s.db.QueryContext(ctx, `SELECT `+fixColumns+`
FROM latest_position
WHERE event_ts <= ? AND lon >= ? AND lon <= ? AND lat >= ? AND lat <= ?
ORDER BY event_ts DESC LIMIT ?`,
			at.UnixMilli(), bbox.MinLon, bbox.MaxLon, bbox.MinLat, bbox.MaxLat, limit)
		if err != nil {
			return nil, err
		}
		fixes, err = readFixes(rows, prealloc)
		if err != nil {
			return nil, err
		}
	} else {
		var err error
		fixes, err = s.historicalFixes(ctx, bbox, at, prealloc)
		if err != nil {
			return nil, err
		}
		sort.Slice(fixes, func(i, j int) bool {
			if fixes[i].EventTS.Equal(fixes[j].EventTS) {
				return fixes[i].MMSI < fixes[j].MMSI
			}
			return fixes[i].EventTS.After(fixes[j].EventTS)
		})
		if len(fixes) > limit {
			fixes = fixes[:limit]
		}
	}
	ids := make([]any, 0, len(fixes))
	for _, fix := range fixes {
		ids = append(ids, fix.MMSI)
	}
	vessels, err := s.vesselsByMMSI(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]core.VesselPosition, 0, len(fixes))
	for _, fix := range fixes {
		v, ok := vessels[fix.MMSI]
		if !ok {
			v = core.Vessel{MMSI: fix.MMSI, Flag: "??", Source: fix.Source}
		}
		out = append(out, core.VesselPosition{Vessel: v, Fix: fix})
	}
	return out, nil
}

func fixInBBox(fix core.Fix, bbox core.BBox) bool {
	return fix.Lon >= bbox.MinLon && fix.Lon <= bbox.MaxLon &&
		fix.Lat >= bbox.MinLat && fix.Lat <= bbox.MaxLat
}

func readFixes(rows *sql.Rows, prealloc int) ([]core.Fix, error) {
	defer rows.Close()
	fixes := make([]core.Fix, 0, prealloc)
	for rows.Next() {
		fix, err := scanFix(rows)
		if err != nil {
			return nil, err
		}
		fixes = append(fixes, fix)
	}
	return fixes, rows.Err()
}

// historicalFixes returns, for every MMSI, its newest fix at or before at if
// that fix lies inside bbox. It never writes. The inner GROUP BY walks the
// (mmsi, event_ts) primary key; the join reads one row per vessel.
func (s *Store) historicalFixes(ctx context.Context, bbox core.BBox, at time.Time, prealloc int) ([]core.Fix, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT p.mmsi, p.event_ts, p.received_at, p.lat, p.lon, p.sog, p.cog, p.heading,
       p.rot, p.nav_status, p.pos_accuracy, p.raim, p.msg_type, p.source, p.flag_code
FROM (SELECT mmsi, MAX(event_ts) AS ts FROM position WHERE event_ts <= ? GROUP BY mmsi) m
JOIN position p ON p.mmsi = m.mmsi AND p.event_ts = m.ts
WHERE p.lon >= ? AND p.lon <= ? AND p.lat >= ? AND p.lat <= ?`,
		at.UnixMilli(), bbox.MinLon, bbox.MaxLon, bbox.MinLat, bbox.MaxLat)
	if err != nil {
		return nil, err
	}
	return readFixes(rows, prealloc)
}

// Vessel returns the latest metadata and the newest fix for one MMSI.
func (s *Store) Vessel(ctx context.Context, mmsi int64) (*core.Vessel, *core.Fix, error) {
	vessels, err := s.vesselsByMMSI(ctx, []any{mmsi})
	if err != nil {
		return nil, nil, err
	}
	v, ok := vessels[mmsi]
	if !ok {
		return nil, nil, nil
	}
	var fix *core.Fix
	row := s.db.QueryRowContext(ctx, `
SELECT mmsi, event_ts, received_at, lat, lon, sog, cog, heading, rot,
       nav_status, pos_accuracy, raim, msg_type, source, flag_code
FROM position WHERE mmsi = ? ORDER BY event_ts DESC LIMIT 1`, mmsi)
	scanned, err := scanFix(row)
	if err == nil {
		fix = &scanned
	} else if err != sql.ErrNoRows {
		return nil, nil, err
	}
	return &v, fix, nil
}

// Fixes returns one vessel's fixes in chronological order.
func (s *Store) Fixes(ctx context.Context, mmsi int64, from, to time.Time, limit int) ([]core.Fix, error) {
	if limit <= 0 {
		limit = 5000
	}
	query := `
SELECT mmsi, event_ts, received_at, lat, lon, sog, cog, heading, rot,
       nav_status, pos_accuracy, raim, msg_type, source, flag_code
FROM position WHERE mmsi = ?`
	args := []any{mmsi}
	if !from.IsZero() {
		query += " AND event_ts >= ?"
		args = append(args, from.UnixMilli())
	}
	if !to.IsZero() {
		query += " AND event_ts <= ?"
		args = append(args, to.UnixMilli())
	}
	// Fetch the newest rows, not the oldest ones: the API asks for a bounded
	// tail of the track and must not scan/return the whole history just to
	// discard it in memory.
	query += " ORDER BY event_ts DESC LIMIT ?"
	args = append(args, limit)
	fixes, err := queryFixes(ctx, s.db, query, args...)
	if err != nil {
		return nil, err
	}
	// Keep the public contract chronological.
	for i, j := 0, len(fixes)-1; i < j; i, j = i+1, j-1 {
		fixes[i], fixes[j] = fixes[j], fixes[i]
	}
	return fixes, nil
}

// AllFixes returns bounded fixes in a time window, grouped by MMSI. It is used
// by the batch detector runner, not by the map API.
func (s *Store) AllFixes(ctx context.Context, from, to time.Time, maxRows int) (map[int64][]core.Fix, error) {
	if maxRows <= 0 {
		maxRows = 100000
	}
	query := `
SELECT mmsi, event_ts, received_at, lat, lon, sog, cog, heading, rot,
       nav_status, pos_accuracy, raim, msg_type, source, flag_code
FROM position WHERE 1 = 1`
	args := []any{}
	if !from.IsZero() {
		query += " AND event_ts >= ?"
		args = append(args, from.UnixMilli())
	}
	if !to.IsZero() {
		query += " AND event_ts <= ?"
		args = append(args, to.UnixMilli())
	}
	query += " ORDER BY mmsi, event_ts LIMIT ?"
	args = append(args, maxRows)
	fixes, err := queryFixes(ctx, s.db, query, args...)
	if err != nil {
		return nil, err
	}
	out := make(map[int64][]core.Fix)
	for _, fix := range fixes {
		out[fix.MMSI] = append(out[fix.MMSI], fix)
	}
	return out, nil
}

// EachTrack streams every stored position, one vessel at a time in MMSI
// order, oldest first, stopping after maxRows rows. fn receives a slice that
// is reused for the next vessel and must not keep it. It returns the number
// of rows read. Unlike AllFixes it never holds more than one vessel's rows,
// so a restart does not need a second copy of the whole history in RAM.
func (s *Store) EachTrack(ctx context.Context, maxRows int, fn func(mmsi int64, fixes []core.Fix) error) (int, error) {
	if maxRows <= 0 {
		maxRows = 100000
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+fixColumns+`
FROM position ORDER BY mmsi, event_ts LIMIT ?`, maxRows)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var track []core.Fix
	n := 0
	for rows.Next() {
		f, err := scanFix(rows)
		if err != nil {
			return n, err
		}
		n++
		if len(track) > 0 && track[0].MMSI != f.MMSI {
			if err := fn(track[0].MMSI, track); err != nil {
				return n, err
			}
			clear(track)
			track = track[:0]
		}
		track = append(track, f)
	}
	if err := rows.Err(); err != nil {
		return n, err
	}
	if len(track) > 0 {
		if err := fn(track[0].MMSI, track); err != nil {
			return n, err
		}
	}
	return n, nil
}

// Anomalies returns detector results in a time window.
func (s *Store) Anomalies(ctx context.Context, from, to time.Time, limit int) ([]core.Anomaly, error) {
	if limit <= 0 {
		limit = 500
	}
	query := `SELECT id, mmsi, code, detector_version, started_at, ended_at,
	                 severity, confidence, summary, evidence, incident_id, related_mmsi
	          FROM anomaly WHERE 1 = 1`
	args := []any{}
	if !from.IsZero() {
		query += " AND started_at >= ?"
		args = append(args, from.UnixMilli())
	}
	if !to.IsZero() {
		query += " AND started_at <= ?"
		args = append(args, to.UnixMilli())
	}
	query += " ORDER BY started_at DESC LIMIT ?"
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []core.Anomaly{}
	for rows.Next() {
		var a core.Anomaly
		var started, ended int64
		var evidence string
		if err := rows.Scan(&a.ID, &a.MMSI, &a.Code, &a.DetectorVersion, &started,
			&ended, &a.Severity, &a.Confidence, &a.Summary, &evidence, &a.IncidentID,
			&a.RelatedMMSI); err != nil {
			return nil, err
		}
		a.StartedAt = time.UnixMilli(started).UTC()
		a.EndedAt = time.UnixMilli(ended).UTC()
		a.Evidence = json.RawMessage(evidence)
		out = append(out, a)
	}
	return out, rows.Err()
}

// SetIngestState records a successful snapshot or the last failure.
func (s *Store) SetIngestState(ctx context.Context, state IngestState) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO ingest_state (source, last_success_at, last_error, snapshots, rows_total)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(source) DO UPDATE SET
 last_success_at=excluded.last_success_at, last_error=excluded.last_error,
 snapshots=excluded.snapshots, rows_total=excluded.rows_total`,
		state.Source, nullableTime(state.LastSuccessAt), state.LastError,
		state.Snapshots, state.RowsTotal)
	return err
}

func (s *Store) IngestState(ctx context.Context, source string) (IngestState, error) {
	var state IngestState
	var success sql.NullInt64
	err := s.readDB().QueryRowContext(ctx, `
SELECT source, last_success_at, last_error, snapshots, rows_total
FROM ingest_state WHERE source = ?`, source).Scan(
		&state.Source, &success, &state.LastError, &state.Snapshots, &state.RowsTotal)
	if err == sql.ErrNoRows {
		return IngestState{Source: source}, nil
	}
	if err != nil {
		return state, err
	}
	if success.Valid {
		state.LastSuccessAt = time.UnixMilli(success.Int64).UTC()
	}
	return state, nil
}

// Prune enforces retention and the byte cap. Tracks with a review flag keep
// their full history for one year. Unflagged tracks use the shorter retention
// supplied to Open.
func (s *Store) Prune(ctx context.Context, now time.Time) (removed int, err error) {
	defer func() {
		// The stale latest-position cleanup has to finish even if the caller's
		// context was cancelled while pruning.
		if err == nil {
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			err = s.cleanupLatest(cleanupCtx)
		}
	}()

	now = now.UTC()
	unflaggedCutoff := now.Add(-s.unflaggedRetention()).UnixMilli()
	flaggedCutoff := now.Add(-DefaultFlaggedRetention).UnixMilli()

	// Once a finding is older than the flagged retention it no longer protects
	// the vessel's history.
	res, err := s.db.ExecContext(ctx, "DELETE FROM anomaly WHERE started_at < ?", flaggedCutoff)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		s.addCounts(0, -int(n))
	}
	// The other vessel of a pair finding is protected too: its evidence
	// window is half of the finding's evidence.
	res, err = s.db.ExecContext(ctx, `
DELETE FROM position
WHERE (mmsi IN (`+flaggedMMSI+`) AND event_ts < ?)
   OR (mmsi NOT IN (`+flaggedMMSI+`) AND event_ts < ?)`,
		flaggedCutoff, unflaggedCutoff)
	if err != nil {
		return 0, err
	}
	removedRows, _ := res.RowsAffected()
	s.addCounts(-int(removedRows), 0)

	capped, err := s.enforceCap(ctx, now)
	removedRows += capped
	if err != nil {
		return int(removedRows), err
	}
	s.refreshBalance(ctx, now, capped > 0)
	return int(removedRows), nil
}

// enforceCap deletes history in batches until the file is under the byte
// cap and reports the positions it removed.
func (s *Store) enforceCap(ctx context.Context, now time.Time) (int64, error) {
	target := int64(float64(s.maxBytes) * 0.8)
	var removedRows int64
	for {
		size, err := s.fileSize()
		if err != nil || size <= s.maxBytes {
			return removedRows, err
		}
		n, progressed, err := s.capStep(ctx, now)
		s.addCounts(-int(n), 0)
		removedRows += n
		if err != nil {
			return removedRows, err
		}
		if !progressed {
			if err := s.truncateToTarget(ctx, target); err != nil {
				return removedRows, err
			}
			size, err := s.fileSize()
			if err != nil || size <= s.maxBytes {
				return removedRows, err
			}
			return removedRows, fmt.Errorf("database %d bytes exceeds cap %d but no rows remain", size, s.maxBytes)
		}
		if err := s.incrementalVacuum(ctx); err != nil {
			return removedRows, err
		}
	}
}

// capStep makes one size-cap deletion and reports the positions it removed
// and whether it deleted anything at all (a finding counts).
//
// Unflagged history goes first, but flagged history may only be
// flaggedCapRatio times older than the oldest unflagged position. Past that
// horizon the step first drops findings, lowest severity and oldest first,
// so their tracks lose protection; when no finding is that old it drops the
// flagged positions older than the horizon.
func (s *Store) capStep(ctx context.Context, now time.Time) (int64, bool, error) {
	bal, err := s.historyBalance(ctx)
	if err != nil {
		return 0, false, err
	}
	if !bal.unflaggedOldest.IsZero() && !bal.flaggedOldest.IsZero() {
		uAge := max(now.Sub(bal.unflaggedOldest), 0)
		horizon := now.Add(-flaggedCapRatio * uAge).UnixMilli()
		if bal.flaggedOldest.UnixMilli() < horizon {
			n, err := s.capDeleteFindings(ctx, horizon)
			if err != nil {
				return 0, false, err
			}
			if n > 0 {
				s.addCounts(0, -int(n))
				return 0, true, nil
			}
			s.countMu.Lock()
			s.capCutoffFlagged = max(s.capCutoffFlagged, horizon)
			s.countMu.Unlock()
			res, err := s.db.ExecContext(ctx, `
DELETE FROM position WHERE mmsi IN (`+flaggedMMSI+`) AND event_ts < ?`, horizon)
			if err != nil {
				return 0, false, err
			}
			deleted, _ := res.RowsAffected()
			return deleted, deleted > 0, nil
		}
	}
	// Prefer unflagged history when the hard cap forces an early deletion.
	s.noteCapCutoff(ctx, false)
	res, err := s.db.ExecContext(ctx, `
DELETE FROM position WHERE (mmsi, event_ts) IN (
  SELECT mmsi, event_ts FROM position
  WHERE mmsi NOT IN (`+flaggedMMSI+`)
  ORDER BY event_ts LIMIT MAX(1, (SELECT COUNT(*) FROM position) / 10)
)`)
	if err != nil {
		return 0, false, err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return n, true, nil
	}
	// Only flagged history is left. The cap still wins, oldest rows first.
	s.noteCapCutoff(ctx, true)
	res, err = s.db.ExecContext(ctx, `
DELETE FROM position WHERE (mmsi, event_ts) IN (
  SELECT mmsi, event_ts FROM position ORDER BY event_ts
  LIMIT MAX(1, (SELECT COUNT(*) FROM position) / 10)
)`)
	if err != nil {
		return 0, false, err
	}
	n, _ := res.RowsAffected()
	return n, n > 0, nil
}

// capDeleteFindings deletes the oldest tenth of the findings that started
// before horizon, oldest first, severity breaking ties within the same day.
// A flag code that only a deleted finding backed is cleared from the vessel's
// positions, so no stored flag names a finding that is gone.
func (s *Store) capDeleteFindings(ctx context.Context, horizon int64) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `
SELECT id, mmsi, code FROM anomaly WHERE started_at < ?
ORDER BY started_at / 86400000, severity, started_at
LIMIT MAX(1, (SELECT COUNT(*) FROM anomaly) / 10)`, horizon)
	if err != nil {
		return 0, err
	}
	type victim struct {
		mmsi int64
		code string
	}
	var ids []int64
	victims := map[victim]bool{}
	for rows.Next() {
		var id int64
		var v victim
		if err := rows.Scan(&id, &v.mmsi, &v.code); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
		victims[v] = true
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, "DELETE FROM anomaly WHERE id=?", id); err != nil {
			return 0, err
		}
	}
	for v := range victims {
		var left int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM anomaly WHERE mmsi=? AND code=?", v.mmsi, v.code).Scan(&left); err != nil {
			return 0, err
		}
		if left > 0 {
			continue
		}
		if err := stripFlagCode(ctx, tx, v.mmsi, v.code); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return int64(len(ids)), nil
}

// stripFlagCode removes one code from the flag signature of a vessel's stored
// positions.
func stripFlagCode(ctx context.Context, tx *sql.Tx, mmsi int64, code string) error {
	for _, table := range []string{"position", "latest_position"} {
		rows, err := tx.QueryContext(ctx,
			"SELECT event_ts, flag_code FROM "+table+" WHERE mmsi=? AND flag_code LIKE ?",
			mmsi, "%"+code+"%")
		if err != nil {
			return err
		}
		type change struct {
			ts   int64
			code string
		}
		var changes []change
		for rows.Next() {
			var ts int64
			var flags string
			if err := rows.Scan(&ts, &flags); err != nil {
				rows.Close()
				return err
			}
			parts := strings.Split(flags, ",")
			if !slices.Contains(parts, code) {
				continue
			}
			parts = slices.DeleteFunc(parts, func(p string) bool { return p == code })
			changes = append(changes, change{ts, strings.Join(parts, ",")})
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, c := range changes {
			if _, err := tx.ExecContext(ctx,
				"UPDATE "+table+" SET flag_code=? WHERE mmsi=? AND event_ts=?", c.code, mmsi, c.ts); err != nil {
				return err
			}
		}
	}
	return nil
}

// historyBalance is how the stored history splits between flagged and
// unflagged tracks. It scans the position table, so Prune caches it for
// Stats rather than /health running it per request.
type historyBalance struct {
	flaggedPositions int
	flaggedOldest    time.Time
	unflaggedOldest  time.Time
}

const historyBalanceQuery = `
WITH f(mmsi) AS MATERIALIZED (` + flaggedMMSI + `)
SELECT
  (SELECT COUNT(*) FROM position WHERE mmsi IN (SELECT mmsi FROM f)),
  (SELECT MIN((SELECT event_ts FROM position p WHERE p.mmsi = f.mmsi ORDER BY event_ts LIMIT 1)) FROM f),
  (SELECT event_ts FROM position WHERE mmsi NOT IN (SELECT mmsi FROM f) ORDER BY event_ts LIMIT 1)`

func (s *Store) historyBalance(ctx context.Context) (historyBalance, error) {
	var bal historyBalance
	var fOldest, uOldest sql.NullInt64
	err := s.db.QueryRowContext(ctx, historyBalanceQuery).Scan(
		&bal.flaggedPositions, &fOldest, &uOldest)
	if err != nil {
		return bal, err
	}
	if fOldest.Valid {
		bal.flaggedOldest = time.UnixMilli(fOldest.Int64).UTC()
	}
	if uOldest.Valid {
		bal.unflaggedOldest = time.UnixMilli(uOldest.Int64).UTC()
	}
	return bal, nil
}

// balanceRefresh is how often Prune recounts the flagged share for /health
// when the size cap did not force a deletion.
const balanceRefresh = 10 * time.Minute

// refreshBalance updates the cached history balance after a prune: always
// when the cap deleted rows, otherwise at most every balanceRefresh. A failed
// count keeps the previous values.
func (s *Store) refreshBalance(ctx context.Context, now time.Time, force bool) {
	s.countMu.Lock()
	due := force || s.balanceAt.IsZero() || now.Sub(s.balanceAt) >= balanceRefresh
	s.countMu.Unlock()
	if !due {
		return
	}
	bal, err := s.historyBalance(ctx)
	if err != nil {
		return
	}
	s.countMu.Lock()
	s.balance = bal
	s.balanceAt = now
	s.countMu.Unlock()
}

// noteCapCutoff records the newest event time the next size-cap deletion
// removes, before it runs. The deletion takes the oldest tenth of the rows by
// event time, so everything older than the returned row goes. Rows that
// share the boundary time may survive; a mirror that keeps them only holds
// slightly more than disk. A failed lookup records nothing.
func (s *Store) noteCapCutoff(ctx context.Context, all bool) {
	where := "WHERE mmsi NOT IN (" + flaggedMMSI + ")"
	if all {
		where = ""
	}
	var ts int64
	err := s.db.QueryRowContext(ctx, `
SELECT event_ts FROM position `+where+`
ORDER BY event_ts LIMIT 1 OFFSET MAX(1, (SELECT COUNT(*) FROM position) / 10) - 1`).Scan(&ts)
	if err != nil {
		return
	}
	s.countMu.Lock()
	defer s.countMu.Unlock()
	if all {
		s.capCutoffAll = max(s.capCutoffAll, ts)
	}
	s.capCutoffUnflagged = max(s.capCutoffUnflagged, ts)
}

// PruneCutoffs reports what Prune(now) keeps: positions of unflagged tracks
// at or after unflagged, and of tracks with a stored finding at or after
// flagged. Both include deletions forced by the size cap so far. A track
// counts as flagged while the anomaly table holds a finding naming it, as
// subject or as the related vessel of a pair.
func (s *Store) PruneCutoffs(now time.Time) (unflagged, flagged time.Time) {
	now = now.UTC()
	u := now.Add(-s.unflaggedRetention()).UnixMilli()
	f := now.Add(-DefaultFlaggedRetention).UnixMilli()
	s.countMu.Lock()
	u = max(u, s.capCutoffUnflagged, s.capCutoffAll)
	f = max(f, s.capCutoffAll, s.capCutoffFlagged)
	s.countMu.Unlock()
	return time.UnixMilli(u).UTC(), time.UnixMilli(f).UTC()
}

// cleanupLatest drops live-position rows whose history has been pruned away.
func (s *Store) cleanupLatest(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `
DELETE FROM latest_position
WHERE mmsi NOT IN (SELECT DISTINCT mmsi FROM position)`)
	return err
}

func (s *Store) truncateToTarget(ctx context.Context, target int64) error {
	if target <= 0 {
		return nil
	}
	size, err := s.fileSize()
	if err == nil && size <= target {
		return nil
	}
	// Last resort: drop the oldest findings.
	res, err := s.db.ExecContext(ctx, `
DELETE FROM anomaly WHERE id IN (
  SELECT id FROM anomaly ORDER BY started_at
  LIMIT MAX(1, (SELECT COUNT(*) FROM anomaly) / 10)
)`)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		s.addCounts(0, -int(n))
	}
	return s.incrementalVacuum(ctx)
}

func (s *Store) incrementalVacuum(ctx context.Context) error {
	// A fixed number of pages per call keeps the operation bounded. The
	// pragma returns no rows, so Exec is the correct driver call.
	if _, err := s.db.ExecContext(ctx, "PRAGMA incremental_vacuum(100)"); err != nil {
		return err
	}
	// Fold freed pages back into the main file and truncate the WAL. A passive
	// checkpoint reuses the WAL file, which would hide the reclaimed bytes
	// from the size cap.
	_, err := s.db.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)")
	return err
}

// Stats reports bounded counters for /health. Row counts come from the
// in-memory counters; the time span is two seeks on the event_ts index.
func (s *Store) Stats(ctx context.Context) (Stats, error) {
	stats := Stats{
		MaxDBBytes:        s.maxBytes,
		RetentionH:        s.unflaggedRetention().Hours(),
		FlaggedRetentionH: DefaultFlaggedRetention.Hours(),
	}
	s.countMu.Lock()
	stats.Positions = s.positions
	stats.Anomalies = s.anomalies
	stats.Vessels = len(s.vesselIDs)
	stats.FlaggedPositions = s.balance.flaggedPositions
	if !s.balance.unflaggedOldest.IsZero() {
		stats.UnflaggedHorizonH = s.balanceAt.Sub(s.balance.unflaggedOldest).Hours()
	}
	s.countMu.Unlock()
	read := s.readDB()
	// Two scalar subqueries let SQLite use the index for both ends; a
	// combined MIN/MAX in one SELECT scans the whole index.
	var first, last sql.NullInt64
	if err := read.QueryRowContext(ctx,
		"SELECT (SELECT MIN(event_ts) FROM position), (SELECT MAX(event_ts) FROM position)").Scan(&first, &last); err != nil {
		return stats, err
	}
	if first.Valid {
		stats.FirstFix = time.UnixMilli(first.Int64).UTC()
	}
	if last.Valid {
		stats.LastFix = time.UnixMilli(last.Int64).UTC()
	}
	stats.DBBytes, _ = s.fileSize()
	return stats, nil
}

func (s *Store) fileSize() (int64, error) {
	var total int64
	for _, suffix := range []string{"", "-wal", "-shm"} {
		info, err := os.Stat(s.path + suffix)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return 0, err
		}
		total += info.Size()
	}
	return total, nil
}

// VesselsByMMSI returns metadata for the requested MMSIs. Missing vessels are
// simply absent from the result; callers fill in a minimal identity as needed.
func (s *Store) VesselsByMMSI(ctx context.Context, ids []any) (map[int64]core.Vessel, error) {
	return s.vesselsByMMSI(ctx, ids)
}

// maxVesselIDs keeps each query below SQLite's limit on bound parameters.
// Callers such as the live map can ask for tens of thousands of MMSIs at once.
const maxVesselIDs = 500

func (s *Store) vesselsByMMSI(ctx context.Context, ids []any) (map[int64]core.Vessel, error) {
	out := map[int64]core.Vessel{}
	queryChunk := func(chunk []any) error {
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")
		rows, err := s.db.QueryContext(ctx, `
SELECT mmsi, name, call_sign, imo, ship_type, flag, length_m, beam_m, draught_m,
       destination, updated_at, source
FROM vessel WHERE mmsi IN (`+placeholders+`)`, chunk...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			v, err := scanVessel(rows)
			if err != nil {
				return err
			}
			out[v.MMSI] = v
		}
		return rows.Err()
	}
	for start := 0; start < len(ids); start += maxVesselIDs {
		end := start + maxVesselIDs
		if end > len(ids) {
			end = len(ids)
		}
		if err := queryChunk(ids[start:end]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func queryFixes(ctx context.Context, db *sql.DB, query string, args ...any) ([]core.Fix, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []core.Fix{}
	for rows.Next() {
		fix, err := scanFix(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, fix)
	}
	return out, rows.Err()
}

func scanFix(row scanner) (core.Fix, error) {
	var f core.Fix
	var ts, received int64
	var sog, cog, heading, rot sql.NullFloat64
	var nav sql.NullInt64
	var posAcc, raim int
	if err := row.Scan(&f.MMSI, &ts, &received, &f.Lat, &f.Lon, &sog, &cog,
		&heading, &rot, &nav, &posAcc, &raim, &f.MsgType, &f.Source, &f.FlagCode); err != nil {
		return f, err
	}
	f.EventTS = time.UnixMilli(ts).UTC()
	f.ReceivedAt = time.UnixMilli(received).UTC()
	f.SOG = nullFloatPtr(sog)
	f.COG = nullFloatPtr(cog)
	f.Heading = nullFloatPtr(heading)
	f.ROT = nullFloatPtr(rot)
	if nav.Valid {
		n := int(nav.Int64)
		f.NavStatus = &n
	}
	f.PosAccuracy = posAcc != 0
	f.RAIM = raim != 0
	return f, nil
}

func scanVessel(row scanner) (core.Vessel, error) {
	var v core.Vessel
	var imo, shipType sql.NullInt64
	var length, beam, draught sql.NullFloat64
	var updated int64
	if err := row.Scan(&v.MMSI, &v.Name, &v.CallSign, &imo, &shipType, &v.Flag,
		&length, &beam, &draught, &v.Destination, &updated, &v.Source); err != nil {
		return v, err
	}
	v.UpdatedAt = time.UnixMilli(updated).UTC()
	if imo.Valid {
		n := imo.Int64
		v.IMO = &n
	}
	if shipType.Valid {
		n := int(shipType.Int64)
		v.ShipType = &n
	}
	v.LengthM = nullFloatPtr(length)
	v.BeamM = nullFloatPtr(beam)
	v.DraughtM = nullFloatPtr(draught)
	return v, nil
}

func nullableFloat(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

func nullableInt(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

func nullableInt64(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func nullableTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UnixMilli()
}

func nullFloatPtr(n sql.NullFloat64) *float64 {
	if !n.Valid {
		return nil
	}
	return &n.Float64
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
