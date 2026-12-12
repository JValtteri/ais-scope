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

// The replay snapshot tables are created on first historical lookup so a
// freshly installed database does not spend pages on a feature that may never
// be used. This also keeps the tiny-database byte-cap tests meaningful.
const replaySchema = `
CREATE TABLE IF NOT EXISTS replay_snapshot (
    snapshot_ms  INTEGER NOT NULL,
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
    PRIMARY KEY (snapshot_ms, mmsi)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS replay_snapshot_ts_idx ON replay_snapshot(snapshot_ms, event_ts);
CREATE TABLE IF NOT EXISTS replay_snapshot_meta (
    snapshot_ms INTEGER PRIMARY KEY,
    last_used   INTEGER NOT NULL
);
`

const fixColumns = `mmsi, event_ts, received_at, lat, lon, sog, cog, heading, rot,
    nav_status, pos_accuracy, raim, msg_type, source, flag_code`

// Only a handful of replay buckets are kept. Each row is one MMSI, so sixteen
// snapshots of 5,000 tracks stay well below the 100 MiB database budget.
const maxReplaySnapshots = 16

// flaggedMMSI selects every vessel named by a finding, as subject or as the
// other vessel of a pair.
const flaggedMMSI = `SELECT mmsi FROM anomaly UNION SELECT related_mmsi FROM anomaly WHERE related_mmsi <> 0`

// DefaultFlaggedRetention keeps tracks with review flags for a year; unflagged
// history uses the shorter retention supplied to Open.
const DefaultFlaggedRetention = 365 * 24 * time.Hour

// Store is a single-file, size-bounded store.
type Store struct {
	db        *sql.DB
	healthDB  *sql.DB
	path      string
	maxBytes  int64
	retention time.Duration
	// replayMu serialises lazy snapshot construction; the SQLite pool itself
	// has one connection, but this also prevents a duplicate build on the
	// first two requests for the same bucket.
	replayMu sync.Mutex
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
	healthDB, err := openHealthDB(path)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("open health read pool: %w", err)
	}
	s.healthDB = healthDB
	return s, nil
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
	// Historical reads build snapshots across several statements; they must not
	// observe a table being invalidated halfway through.
	s.replayMu.Lock()
	defer s.replayMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `
INSERT INTO position
 (mmsi, event_ts, received_at, lat, lon, sog, cog, heading, rot, nav_status,
  pos_accuracy, raim, msg_type, source, flag_code)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(mmsi, event_ts) DO UPDATE SET
 received_at=excluded.received_at, lat=excluded.lat, lon=excluded.lon,
 sog=excluded.sog, cog=excluded.cog, heading=excluded.heading, rot=excluded.rot,
 nav_status=excluded.nav_status, pos_accuracy=excluded.pos_accuracy,
 raim=excluded.raim, msg_type=excluded.msg_type, source=excluded.source,
 flag_code=excluded.flag_code`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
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
	for _, f := range fixes {
		if _, err := stmt.ExecContext(ctx, fixArgs(f)...); err != nil {
			return 0, fmt.Errorf("upsert fix %d/%s: %w", f.MMSI, f.EventTS, err)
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
	if err := clearReplaySnapshots(ctx, tx); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(fixes), nil
}

func fixArgs(f core.Fix) []any {
	return []any{
		f.MMSI, f.EventTS.UnixMilli(), f.ReceivedAt.UnixMilli(),
		f.Lat, f.Lon, nullableFloat(f.SOG), nullableFloat(f.COG),
		nullableFloat(f.Heading), nullableFloat(f.ROT), nullableInt(f.NavStatus),
		boolInt(f.PosAccuracy), boolInt(f.RAIM), f.MsgType, f.Source, f.FlagCode,
	}
}

type sqlExecer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// clearReplaySnapshots must run in the same transaction as any position write,
// so a committed fix can never coexist with a snapshot that predates it.
// Tables are created lazily, so a write before the first replay lookup simply
// has nothing to clear. DELETE (rather than DROP) avoids DDL churn and leaves
// concurrent readers with a well-formed, empty snapshot table.
func clearReplaySnapshots(ctx context.Context, exec sqlExecer) error {
	for _, table := range []string{"replay_snapshot", "replay_snapshot_meta"} {
		var exists int
		if err := exec.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&exists); err != nil {
			return fmt.Errorf("check replay table %s: %w", table, err)
		}
		if exists == 0 {
			continue
		}
		if _, err := exec.ExecContext(ctx, "DELETE FROM "+table); err != nil {
			return fmt.Errorf("clear %s: %w", table, err)
		}
	}
	return nil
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
	return len(vessels), nil
}

const insertAnomalySQL = `
INSERT INTO anomaly
 (mmsi, code, detector_version, started_at, ended_at, severity, confidence, summary, evidence, incident_id, related_mmsi)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(mmsi, code, detector_version, started_at, ended_at) DO UPDATE SET
 severity=excluded.severity, confidence=excluded.confidence,
 summary=excluded.summary, evidence=excluded.evidence,
 incident_id=excluded.incident_id, related_mmsi=excluded.related_mmsi`

func insertAnomaly(ctx context.Context, stmt *sql.Stmt, a core.Anomaly) error {
	evidence := a.Evidence
	if len(evidence) == 0 {
		evidence = json.RawMessage(`{}`)
	}
	_, err := stmt.ExecContext(ctx, a.MMSI, a.Code, a.DetectorVersion,
		a.StartedAt.UnixMilli(), a.EndedAt.UnixMilli(), a.Severity,
		a.Confidence, a.Summary, string(evidence), a.IncidentID, a.RelatedMMSI)
	if err != nil {
		return fmt.Errorf("insert anomaly %d: %w", a.MMSI, err)
	}
	return nil
}

// UpsertAnomalies stores detector results idempotently.
func (s *Store) UpsertAnomalies(ctx context.Context, anomalies []core.Anomaly) (int, error) {
	if len(anomalies) == 0 {
		return 0, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, insertAnomalySQL)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	for _, a := range anomalies {
		if err := insertAnomaly(ctx, stmt, a); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(anomalies), nil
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
	s.replayMu.Lock()
	defer s.replayMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "DELETE FROM anomaly"); err != nil {
		return 0, fmt.Errorf("delete old anomalies: %w", err)
	}
	stmt, err := tx.PrepareContext(ctx, insertAnomalySQL)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	for _, a := range anomalies {
		if err := insertAnomaly(ctx, stmt, a); err != nil {
			return 0, err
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
	if err := clearReplaySnapshots(ctx, tx); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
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
// lookups read a bounded, lazily built as-of snapshot so scrubbing never has
// to rank the whole position history on every request.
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
		snapshot, err := s.historicalFixes(ctx, at)
		if err != nil {
			return nil, err
		}
		fixes = make([]core.Fix, 0, prealloc)
		for _, fix := range snapshot {
			if fixInBBox(fix, bbox) {
				fixes = append(fixes, fix)
			}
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

// historicalFixes returns every MMSI's newest fix at or before at. Repeated
// seeks to the quantised replay buckets read the materialised table directly.
func (s *Store) historicalFixes(ctx context.Context, at time.Time) ([]core.Fix, error) {
	key := at.UnixMilli()
	s.replayMu.Lock()
	defer s.replayMu.Unlock()
	if _, err := s.db.ExecContext(ctx, replaySchema); err != nil {
		return nil, fmt.Errorf("create replay snapshot schema: %w", err)
	}

	var count int
	if err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM replay_snapshot_meta WHERE snapshot_ms=?", key).Scan(&count); err != nil {
		return nil, err
	}
	if count == 0 {
		if err := s.buildReplaySnapshot(ctx, key); err != nil {
			return nil, err
		}
	} else if _, err := s.db.ExecContext(ctx,
		"UPDATE replay_snapshot_meta SET last_used=? WHERE snapshot_ms=?", time.Now().UnixMilli(), key); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+fixColumns+" FROM replay_snapshot WHERE snapshot_ms=?", key)
	if err != nil {
		return nil, err
	}
	return readFixes(rows, 1024)
}

// buildReplaySnapshot derives one bucket from the nearest earlier bucket when
// possible: copy the previous per-MMSI state, then overlay the last fix in the
// interval. Only a cold seek needs the full per-MMSI window query.
func (s *Store) buildReplaySnapshot(ctx context.Context, key int64) error {
	var previous sql.NullInt64
	if err := s.db.QueryRowContext(ctx,
		"SELECT MAX(snapshot_ms) FROM replay_snapshot_meta WHERE snapshot_ms < ?", key).Scan(&previous); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "DELETE FROM replay_snapshot WHERE snapshot_ms=?", key); err != nil {
		return err
	}
	insert := `INSERT INTO replay_snapshot (snapshot_ms, ` + fixColumns + `)`
	if previous.Valid {
		if _, err := tx.ExecContext(ctx, insert+`
SELECT ?, `+fixColumns+`
FROM replay_snapshot WHERE snapshot_ms=?`, key, previous.Int64); err != nil {
			return fmt.Errorf("copy replay snapshot: %w", err)
		}
		if _, err := tx.ExecContext(ctx, insert+`
SELECT ?, `+fixColumns+`
FROM position p
WHERE p.event_ts > ? AND p.event_ts <= ?
  AND p.event_ts = (
    SELECT MAX(p2.event_ts) FROM position p2
    WHERE p2.mmsi = p.mmsi AND p2.event_ts > ? AND p2.event_ts <= ?
  )
ON CONFLICT(snapshot_ms, mmsi) DO UPDATE SET
  event_ts=excluded.event_ts, received_at=excluded.received_at,
  lat=excluded.lat, lon=excluded.lon, sog=excluded.sog, cog=excluded.cog,
  heading=excluded.heading, rot=excluded.rot, nav_status=excluded.nav_status,
  pos_accuracy=excluded.pos_accuracy, raim=excluded.raim, msg_type=excluded.msg_type,
  source=excluded.source, flag_code=excluded.flag_code`,
			key, previous.Int64, key, previous.Int64, key); err != nil {
			return fmt.Errorf("update replay snapshot: %w", err)
		}
	} else {
		if _, err := tx.ExecContext(ctx, insert+`
SELECT ?, `+fixColumns+`
FROM (
  SELECT p.*, ROW_NUMBER() OVER (PARTITION BY mmsi ORDER BY event_ts DESC) AS rn
  FROM position p WHERE event_ts <= ?
) ranked
WHERE rn = 1`, key, key); err != nil {
			return fmt.Errorf("build replay snapshot: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO replay_snapshot_meta (snapshot_ms, last_used) VALUES (?, ?)",
		key, time.Now().UnixMilli()); err != nil {
		return err
	}
	if err := pruneReplaySnapshots(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

func pruneReplaySnapshots(ctx context.Context, tx *sql.Tx) error {
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM replay_snapshot_meta").Scan(&count); err != nil {
		return err
	}
	if count <= maxReplaySnapshots {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM replay_snapshot_meta
WHERE snapshot_ms IN (
  SELECT snapshot_ms FROM replay_snapshot_meta
  ORDER BY last_used DESC, snapshot_ms DESC LIMIT -1 OFFSET ?
)`, maxReplaySnapshots); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM replay_snapshot
WHERE snapshot_ms NOT IN (SELECT snapshot_ms FROM replay_snapshot_meta)`)
	return err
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
		// Even a failed prune may have committed position deletes before the
		// error, so never leave snapshots that can describe removed fixes.
		// Invalidation has to finish even if the caller's context was cancelled
		// while pruning; otherwise a half-cleared snapshot would look like a
		// cache hit with no fixes.
		s.replayMu.Lock()
		defer s.replayMu.Unlock()
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if removed > 0 || err != nil {
			tx, beginErr := s.db.BeginTx(cleanupCtx, nil)
			if beginErr != nil {
				if err == nil {
					err = beginErr
				}
				return
			}
			defer tx.Rollback()
			if clearErr := clearReplaySnapshots(cleanupCtx, tx); clearErr != nil {
				if err == nil {
					err = clearErr
				}
				return
			}
			// Both DELETEs must commit together: a meta row without its
			// snapshot would be treated as a warm, empty bucket.
			if commitErr := tx.Commit(); commitErr != nil && err == nil {
				err = commitErr
				return
			}
		}
		if err == nil {
			err = s.cleanupLatest(cleanupCtx)
		}
	}()

	now = now.UTC()
	unflaggedCutoff := now.Add(-s.unflaggedRetention()).UnixMilli()
	flaggedCutoff := now.Add(-DefaultFlaggedRetention).UnixMilli()

	// Once a finding is older than the flagged retention it no longer protects
	// the vessel's history.
	if _, err := s.db.ExecContext(ctx, "DELETE FROM anomaly WHERE started_at < ?", flaggedCutoff); err != nil {
		return 0, err
	}
	// The other vessel of a pair finding is protected too: its evidence
	// window is half of the finding's evidence.
	res, err := s.db.ExecContext(ctx, `
DELETE FROM position
WHERE (mmsi IN (`+flaggedMMSI+`) AND event_ts < ?)
   OR (mmsi NOT IN (`+flaggedMMSI+`) AND event_ts < ?)`,
		flaggedCutoff, unflaggedCutoff)
	if err != nil {
		return 0, err
	}
	removedRows, _ := res.RowsAffected()

	target := int64(float64(s.maxBytes) * 0.8)
	for {
		size, err := s.fileSize()
		if err != nil || size <= s.maxBytes {
			return int(removedRows), err
		}
		// Prefer unflagged history when the hard cap forces an early deletion.
		res, err := s.db.ExecContext(ctx, `
DELETE FROM position WHERE (mmsi, event_ts) IN (
  SELECT mmsi, event_ts FROM position
  WHERE mmsi NOT IN (`+flaggedMMSI+`)
  ORDER BY event_ts LIMIT MAX(1, (SELECT COUNT(*) FROM position) / 10)
)`)
		if err != nil {
			return int(removedRows), err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			// Only flagged history is left. The cap still wins, but drop the
			// oldest findings first so the track loses its protected status in
			// a predictable order.
			res, err = s.db.ExecContext(ctx, `
DELETE FROM position WHERE (mmsi, event_ts) IN (
  SELECT mmsi, event_ts FROM position ORDER BY event_ts
  LIMIT MAX(1, (SELECT COUNT(*) FROM position) / 10)
)`)
			if err != nil {
				return int(removedRows), err
			}
			n, _ = res.RowsAffected()
		}
		removedRows += n
		if n == 0 {
			if err := s.truncateToTarget(ctx, target); err != nil {
				return int(removedRows), err
			}
			size, err := s.fileSize()
			if err != nil || size <= s.maxBytes {
				return int(removedRows), err
			}
			return int(removedRows), fmt.Errorf("database %d bytes exceeds cap %d but no rows remain", size, s.maxBytes)
		}
		if err := s.incrementalVacuum(ctx); err != nil {
			return int(removedRows), err
		}
	}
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
	if _, err := s.db.ExecContext(ctx, `
DELETE FROM anomaly WHERE id IN (
  SELECT id FROM anomaly ORDER BY started_at
  LIMIT MAX(1, (SELECT COUNT(*) FROM anomaly) / 10)
)`); err != nil {
		return err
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

// Stats reports bounded counters for /health.
func (s *Store) Stats(ctx context.Context) (Stats, error) {
	stats := Stats{
		MaxDBBytes:        s.maxBytes,
		RetentionH:        s.unflaggedRetention().Hours(),
		FlaggedRetentionH: DefaultFlaggedRetention.Hours(),
	}
	read := s.readDB()
	if err := read.QueryRowContext(ctx, "SELECT COUNT(*) FROM position").Scan(&stats.Positions); err != nil {
		return stats, err
	}
	if err := read.QueryRowContext(ctx, "SELECT COUNT(*) FROM vessel").Scan(&stats.Vessels); err != nil {
		return stats, err
	}
	if err := read.QueryRowContext(ctx, "SELECT COUNT(*) FROM anomaly").Scan(&stats.Anomalies); err != nil {
		return stats, err
	}
	var first, last sql.NullInt64
	if err := read.QueryRowContext(ctx, "SELECT MIN(event_ts), MAX(event_ts) FROM position").Scan(&first, &last); err != nil {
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
