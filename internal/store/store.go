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
	"strconv"
	"strings"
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
    reviewed_at      INTEGER,
    UNIQUE (mmsi, code, detector_version, started_at, ended_at)
);
CREATE INDEX IF NOT EXISTS anomaly_started_at_idx ON anomaly(started_at);
CREATE INDEX IF NOT EXISTS anomaly_mmsi_idx ON anomaly(mmsi);

CREATE TABLE IF NOT EXISTS setting (
    key         TEXT PRIMARY KEY,
    value       TEXT NOT NULL,
    updated_at  INTEGER NOT NULL
);
`

const (
	// DefaultFlaggedRetention keeps tracks with review flags for a year. It is
	// only reached through the admin settings; unflagged history is shorter.
	DefaultFlaggedRetention = 365 * 24 * time.Hour

	settingMaxDBBytes         = "max_db_bytes"
	settingUnflaggedRetention = "unflagged_retention_seconds"
	settingFlaggedRetention   = "flagged_retention_seconds"
)

// Settings are the runtime-adjustable storage policies exposed to the admin UI.
type Settings struct {
	MaxDBBytes         int64
	UnflaggedRetention time.Duration
	FlaggedRetention   time.Duration
}

// Store is a single-file, size-bounded store.
type Store struct {
	db        *sql.DB
	path      string
	maxBytes  int64
	retention time.Duration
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
	if err := s.seedSettings(); err != nil {
		db.Close()
		return nil, fmt.Errorf("seed settings: %w", err)
	}
	// Admin settings can lower the cap below the CLI default; use the persisted
	// value after reopening so the WAL budget matches the enforced limit.
	cfg, err := s.Settings(context.Background())
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("load settings: %w", err)
	}
	if _, err := s.db.Exec(fmt.Sprintf("PRAGMA journal_size_limit = %d", journalLimit(cfg.MaxDBBytes))); err != nil {
		db.Close()
		return nil, fmt.Errorf("PRAGMA journal_size_limit: %w", err)
	}
	return s, nil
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
		"anomaly":  {"incident_id", "reviewed_at"},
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
			} else if column == "incident_id" {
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

// seedSettings persists the CLI defaults once. Admin changes survive restarts
// because INSERT OR IGNORE leaves an existing setting untouched.
func (s *Store) seedSettings() error {
	unflagged := s.retention
	if unflagged <= 0 {
		unflagged = 24 * time.Hour
	}
	_, err := s.db.Exec(`INSERT OR IGNORE INTO setting (key, value, updated_at) VALUES
		(?, ?, ?), (?, ?, ?), (?, ?, ?)`,
		settingMaxDBBytes, strconv.FormatInt(s.maxBytes, 10), time.Now().UnixMilli(),
		settingUnflaggedRetention, strconv.FormatInt(int64(unflagged.Seconds()), 10), time.Now().UnixMilli(),
		settingFlaggedRetention, strconv.FormatInt(int64(DefaultFlaggedRetention.Seconds()), 10), time.Now().UnixMilli())
	return err
}

// Close checkpoints the WAL into the main file so a clean shutdown leaves a
// single self-contained database that can be copied or reopened elsewhere.
func (s *Store) Close() error {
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

// UpsertFixes inserts or updates fixes using (mmsi, event_ts) as the key.
func (s *Store) UpsertFixes(ctx context.Context, fixes []core.Fix) (int, error) {
	if len(fixes) == 0 {
		return 0, nil
	}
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
	for _, f := range fixes {
		_, err := stmt.ExecContext(ctx,
			f.MMSI, f.EventTS.UnixMilli(), f.ReceivedAt.UnixMilli(),
			f.Lat, f.Lon, nullableFloat(f.SOG), nullableFloat(f.COG),
			nullableFloat(f.Heading), nullableFloat(f.ROT), nullableInt(f.NavStatus),
			boolInt(f.PosAccuracy), boolInt(f.RAIM), f.MsgType, f.Source, f.FlagCode)
		if err != nil {
			return 0, fmt.Errorf("upsert fix %d/%s: %w", f.MMSI, f.EventTS, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(fixes), nil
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
	stmt, err := tx.PrepareContext(ctx, `
INSERT INTO anomaly
 (mmsi, code, detector_version, started_at, ended_at, severity, confidence, summary, evidence, incident_id)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(mmsi, code, detector_version, started_at, ended_at) DO UPDATE SET
 severity=excluded.severity, confidence=excluded.confidence,
 summary=excluded.summary, evidence=excluded.evidence`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	for _, a := range anomalies {
		evidence := a.Evidence
		if len(evidence) == 0 {
			evidence = json.RawMessage(`{}`)
		}
		_, err := stmt.ExecContext(ctx, a.MMSI, a.Code, a.DetectorVersion,
			a.StartedAt.UnixMilli(), a.EndedAt.UnixMilli(), a.Severity,
			a.Confidence, a.Summary, string(evidence), a.IncidentID)
		if err != nil {
			return 0, fmt.Errorf("upsert anomaly %d: %w", a.MMSI, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(anomalies), nil
}

// Latest returns the newest fix per MMSI at or before at, limited to bbox.
func (s *Store) Latest(ctx context.Context, bbox core.BBox, at time.Time, limit int) ([]core.VesselPosition, error) {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	if limit <= 0 {
		limit = 1000
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT mmsi, event_ts, received_at, lat, lon, sog, cog, heading, rot,
       nav_status, pos_accuracy, raim, msg_type, source, flag_code
FROM (
  SELECT p.*, ROW_NUMBER() OVER (PARTITION BY mmsi ORDER BY event_ts DESC) AS rn
  FROM position p WHERE event_ts <= ?
)
WHERE rn = 1 AND lon >= ? AND lon <= ? AND lat >= ? AND lat <= ?
ORDER BY event_ts DESC LIMIT ?`,
		at.UnixMilli(), bbox.MinLon, bbox.MaxLon, bbox.MinLat, bbox.MaxLat, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	// The limit is a row cap, not a sizing hint for a huge buffer. Keep a
	// modest initial capacity and let append grow it if needed.
	prealloc := limit
	if prealloc > 1024 {
		prealloc = 1024
	}
	fixes := make([]core.Fix, 0, prealloc)
	ids := make([]any, 0, prealloc)
	for rows.Next() {
		fix, err := scanFix(rows)
		if err != nil {
			return nil, err
		}
		fixes = append(fixes, fix)
		ids = append(ids, fix.MMSI)
	}
	if err := rows.Err(); err != nil {
		return nil, err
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
	query += " ORDER BY event_ts ASC LIMIT ?"
	args = append(args, limit)
	return queryFixes(ctx, s.db, query, args...)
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
	                 severity, confidence, summary, evidence, incident_id, reviewed_at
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
		var reviewed sql.NullInt64
		if err := rows.Scan(&a.ID, &a.MMSI, &a.Code, &a.DetectorVersion, &started,
			&ended, &a.Severity, &a.Confidence, &a.Summary, &evidence, &a.IncidentID, &reviewed); err != nil {
			return nil, err
		}
		a.StartedAt = time.UnixMilli(started).UTC()
		a.EndedAt = time.UnixMilli(ended).UTC()
		a.Evidence = json.RawMessage(evidence)
		if reviewed.Valid {
			a.ReviewedAt = time.UnixMilli(reviewed.Int64).UTC()
		}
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
	err := s.db.QueryRowContext(ctx, `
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

// Settings returns the persisted admin settings, falling back to the values
// supplied when the store was opened for keys that have never been written.
func (s *Store) Settings(ctx context.Context) (Settings, error) {
	cfg := Settings{
		MaxDBBytes:         s.maxBytes,
		UnflaggedRetention: s.retention,
		FlaggedRetention:   DefaultFlaggedRetention,
	}
	if cfg.UnflaggedRetention <= 0 {
		cfg.UnflaggedRetention = 24 * time.Hour
	}
	for _, key := range []string{settingMaxDBBytes, settingUnflaggedRetention, settingFlaggedRetention} {
		raw, ok, err := s.settingValue(ctx, key)
		if err != nil {
			return cfg, err
		}
		if !ok {
			continue
		}
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return cfg, fmt.Errorf("invalid setting %s: %w", key, err)
		}
		switch key {
		case settingMaxDBBytes:
			cfg.MaxDBBytes = n
		case settingUnflaggedRetention:
			cfg.UnflaggedRetention = time.Duration(n) * time.Second
		case settingFlaggedRetention:
			cfg.FlaggedRetention = time.Duration(n) * time.Second
		}
	}
	return cfg, nil
}

func (s *Store) settingValue(ctx context.Context, key string) (string, bool, error) {
	var value string
	err := s.db.QueryRowContext(ctx, "SELECT value FROM setting WHERE key = ?", key).Scan(&value)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	return value, err == nil, err
}

// UpdateSettings validates and persists admin changes. The byte ceiling is
// capped at the same 1 GiB absolute maximum as the CLI flag.
func (s *Store) UpdateSettings(ctx context.Context, cfg Settings) (Settings, error) {
	if cfg.MaxDBBytes < 1<<20 || cfg.MaxDBBytes > 1000<<20 {
		return Settings{}, fmt.Errorf("max_db_bytes must be between 1 and 1000 MiB")
	}
	if cfg.UnflaggedRetention <= 0 || cfg.FlaggedRetention <= 0 {
		return Settings{}, fmt.Errorf("retention values must be positive")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Settings{}, err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `
INSERT INTO setting (key, value, updated_at) VALUES (?, ?, ?)
ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`)
	if err != nil {
		return Settings{}, err
	}
	defer stmt.Close()
	now := time.Now().UnixMilli()
	rows := []struct {
		key   string
		value string
	}{
		{settingMaxDBBytes, strconv.FormatInt(cfg.MaxDBBytes, 10)},
		{settingUnflaggedRetention, strconv.FormatInt(int64(cfg.UnflaggedRetention.Seconds()), 10)},
		{settingFlaggedRetention, strconv.FormatInt(int64(cfg.FlaggedRetention.Seconds()), 10)},
	}
	for _, row := range rows {
		if _, err := stmt.ExecContext(ctx, row.key, row.value, now); err != nil {
			return Settings{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Settings{}, err
	}
	if _, err := s.db.ExecContext(ctx, fmt.Sprintf("PRAGMA journal_size_limit = %d", journalLimit(cfg.MaxDBBytes))); err != nil {
		return Settings{}, err
	}
	return cfg, nil
}

// SetAnomaliesReviewed marks every finding for an MMSI reviewed or pending.
// Newly stored anomalies have a NULL reviewed_at, so a fresh event reopens the
// track without any extra bookkeeping.
func (s *Store) SetAnomaliesReviewed(ctx context.Context, mmsi int64, reviewed bool) (int, error) {
	var reviewedAt any
	if reviewed {
		reviewedAt = time.Now().UTC().UnixMilli()
	}
	res, err := s.db.ExecContext(ctx, "UPDATE anomaly SET reviewed_at = ? WHERE mmsi = ?", reviewedAt, mmsi)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// ClearResult reports how much data an admin cleared.
type ClearResult struct {
	Positions int64
	Vessels   int64
	Anomalies int64
}

// Clear removes all operational data but keeps the admin settings.
func (s *Store) Clear(ctx context.Context) (ClearResult, error) {
	var result ClearResult
	counts := []struct {
		query string
		dest  *int64
	}{
		{"SELECT COUNT(*) FROM position", &result.Positions},
		{"SELECT COUNT(*) FROM vessel", &result.Vessels},
		{"SELECT COUNT(*) FROM anomaly", &result.Anomalies},
	}
	for _, c := range counts {
		if err := s.db.QueryRowContext(ctx, c.query).Scan(c.dest); err != nil {
			return result, err
		}
	}
	for _, table := range []string{"position", "anomaly", "vessel", "ingest_state"} {
		if _, err := s.db.ExecContext(ctx, "DELETE FROM "+table); err != nil {
			return result, err
		}
	}
	if _, err := s.db.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		return result, err
	}
	if _, err := s.db.ExecContext(ctx, "VACUUM"); err != nil {
		return result, err
	}
	return result, nil
}

// Prune enforces retention and the byte cap. Tracks with a review flag keep
// their full history until they pass the (admin-adjustable, one-year default)
// flagged retention. Unflagged tracks use the shorter retention.
func (s *Store) Prune(ctx context.Context, now time.Time) (int, error) {
	cfg, err := s.Settings(ctx)
	if err != nil {
		return 0, err
	}
	now = now.UTC()
	unflaggedCutoff := now.Add(-cfg.UnflaggedRetention).UnixMilli()
	flaggedCutoff := now.Add(-cfg.FlaggedRetention).UnixMilli()

	// Once a finding is older than the flagged retention it no longer protects
	// the vessel's history.
	if _, err := s.db.ExecContext(ctx, "DELETE FROM anomaly WHERE started_at < ?", flaggedCutoff); err != nil {
		return 0, err
	}
	res, err := s.db.ExecContext(ctx, `
DELETE FROM position
WHERE (mmsi IN (SELECT DISTINCT mmsi FROM anomaly) AND event_ts < ?)
   OR (mmsi NOT IN (SELECT DISTINCT mmsi FROM anomaly) AND event_ts < ?)`,
		flaggedCutoff, unflaggedCutoff)
	if err != nil {
		return 0, err
	}
	removed, _ := res.RowsAffected()

	target := int64(float64(cfg.MaxDBBytes) * 0.8)
	for {
		size, err := s.fileSize()
		if err != nil || size <= cfg.MaxDBBytes {
			return int(removed), err
		}
		// Prefer unflagged history when the hard cap forces an early deletion.
		res, err := s.db.ExecContext(ctx, `
DELETE FROM position WHERE (mmsi, event_ts) IN (
  SELECT mmsi, event_ts FROM position
  WHERE mmsi NOT IN (SELECT DISTINCT mmsi FROM anomaly)
  ORDER BY event_ts LIMIT MAX(1, (SELECT COUNT(*) FROM position) / 10)
)`)
		if err != nil {
			return int(removed), err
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
				return int(removed), err
			}
			n, _ = res.RowsAffected()
		}
		removed += n
		if n == 0 {
			if err := s.truncateToTarget(ctx, target); err != nil {
				return int(removed), err
			}
			size, err := s.fileSize()
			if err != nil || size <= cfg.MaxDBBytes {
				return int(removed), err
			}
			return int(removed), fmt.Errorf("database %d bytes exceeds cap %d but no rows remain", size, cfg.MaxDBBytes)
		}
		if err := s.incrementalVacuum(ctx); err != nil {
			return int(removed), err
		}
	}
}

func (s *Store) truncateToTarget(ctx context.Context, target int64) error {
	if target <= 0 {
		return nil
	}
	size, err := s.fileSize()
	if err == nil && size <= target {
		return nil
	}
	// Last resort: drop the oldest findings, not every review decision.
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
	cfg, err := s.Settings(ctx)
	if err != nil {
		return Stats{}, err
	}
	stats := Stats{
		MaxDBBytes:        cfg.MaxDBBytes,
		RetentionH:        cfg.UnflaggedRetention.Hours(),
		FlaggedRetentionH: cfg.FlaggedRetention.Hours(),
	}
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM position").Scan(&stats.Positions); err != nil {
		return stats, err
	}
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM vessel").Scan(&stats.Vessels); err != nil {
		return stats, err
	}
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM anomaly").Scan(&stats.Anomalies); err != nil {
		return stats, err
	}
	var first, last sql.NullInt64
	if err := s.db.QueryRowContext(ctx, "SELECT MIN(event_ts), MAX(event_ts) FROM position").Scan(&first, &last); err != nil {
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

func (s *Store) vesselsByMMSI(ctx context.Context, ids []any) (map[int64]core.Vessel, error) {
	out := map[int64]core.Vessel{}
	if len(ids) == 0 {
		return out, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	rows, err := s.db.QueryContext(ctx, `
SELECT mmsi, name, call_sign, imo, ship_type, flag, length_m, beam_m, draught_m,
       destination, updated_at, source
FROM vessel WHERE mmsi IN (`+placeholders+`)`, ids...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		v, err := scanVessel(rows)
		if err != nil {
			return nil, err
		}
		out[v.MMSI] = v
	}
	return out, rows.Err()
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
