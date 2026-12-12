# Architecture

## 1. Context

```
                    ┌──────────────────────────────────────────────┐
                    │                  Browser                     │
                    │  React + MapLibre + deck.gl                  │
                    │  live map · replay · vessel · triage         │
                    └───────────────┬──────────────────────────────┘
                        HTTPS/JSON  │  WSS live  │  Arrow (bulk)
                                    ▼            ▼
                    ┌──────────────────────────────────────────────┐
                    │              API (Go + chi)                  │
                    │  REST /api/v1 · OpenAPI · WS /live · authz    │
                    └───────┬───────────────────────┬──────────────┘
                            │ SQL                   │ pub/sub
                            ▼                       ▼
              ┌──────────────────────────┐   ┌──────────────┐
              │ PostgreSQL 17            │   │ Redis 7      │
              │ + TimescaleDB + PostGIS  │   │ cache/stream │
              └──────────▲───────────────┘   └──────▲───────┘
                         │ COPY/merge               │
              ┌──────────┴───────────────┐   ┌──────┴───────┐
              │ Ingestor (worker)        │   │ Analyzer     │
              │ MQTT · WSS · REST · ZIP  │   │ batch rules  │
              └──────────▲───────────────┘   └──────▲───────┘
                         │                          │
        ┌────────────────┴─────────┐      ┌─────────┴──────────────┐
        │ Digitraffic (FI)         │      │ Parquet archive (S3)   │
        │ DMA archive (DK)         │      │ fixtures · backfill    │
        │ AISStream (optional)     │      │ model experiments      │
        └──────────────────────────┘      └────────────────────────┘
```

Three application processes plus two stateful services:

| Process | Command | Responsibility |
|---|---|---|
| `web` | static files behind Caddy | React SPA |
| `api` | `ais-scope-api` | REST, WS, read-only queries |
| `worker` | `ais-scope-worker` | ingest, backfill, detectors, maintenance |
| `db` | Timescale image | storage |
| `cache` | Redis | live fan-out, cache, lightweight queue |

## 2. Design principles

1. **Pure core.** Decoding, cleaning, segmentation, and detectors do not import
   `net/http`, `pgx`, Redis, or source adapters. They are unit-testable with values
   in and values out.
2. **Observed vs derived vs projected.** The data model and UI keep these separate.
   A gap is never silently interpolated (ADR-011).
3. **Everything is replayable.** Raw-enough observations are retained so detectors
   can be re-run with new thresholds; results carry a detector version.
4. **Explainability over cleverness.** Every flag has numbers and a track segment.
5. **Boring infrastructure.** One database, one cache, one host, Docker Compose.
6. **Licensing is a first-class field.** Sources, attribution, and retention are
   recorded next to the data, not in a wiki.

## 3. Data flow

### 3.1 Live path

```
source adapter → decoder/normalizer → bounded queue → batch writer
   → position (staging merge) → Redis Stream → WS /live → browser
```

- The adapter owns connection, reconnect/backoff, and source metadata.
- Normalization maps every source to one `PositionFix` model:
  `mmsi, event_ts, received_at, lat, lon, sog_kn, cog_deg, heading_deg,
  rot_deg_min, nav_status, pos_accuracy, raim, msg_type, source`.
- Cleaning rejects sentinels and placeholders, resolves dates, and sorts.
- The writer batches 1–5k rows with `COPY` into `position_staging`, then merges into
  `position` with `ON CONFLICT`/dedupe.
- Redis Streams fans out the latest fix per MMSI to WS subscribers; the stream is
  trimmed to keep memory bounded.

### 3.2 Backfill path

```
manifest → download (ZIP) → verify → CSV → Parquet → normalize → COPY → merge
```

- One manifest per source/day: URL, bytes, sha256, fetched_at, license.
- Parquet partitioned by `date`, sorted by `mmsi, event_ts`; the Go worker reads
  it with `parquet-go`. Offline evaluation may use DuckDB or Python notebooks
  against the same files; neither is a production dependency.
- Loader uses the same normalizer and merge as live, so results are identical.
- Resumable per file; a failed day does not block the rest.

### 3.3 Analysis path

```
window → load tracks (DB + Parquet) → clean/segment → build context
  → per-vessel detectors → cross-vessel stage (collision pairs, encounters)
  → score → store anomaly events → API → triage UI
```

- Runs nightly for the previous day and on demand for an arbitrary window.
- Idempotent: `(mmsi, related_mmsi, detector, detector_version, started_at,
  ended_at)` is unique; re-running replaces results for the same detector version.
- Per-vessel parallelism with a bounded worker pool; progress + failures recorded
  in `job_run`.
- Cross-vessel stage runs after per-vessel results and adds identity-conflict,
  suspected-collision and encounter pairs.

## 4. Data model

Illustrative DDL. Final types/indexes are set in migrations and reviewed with
`EXPLAIN` on real data.

### 4.1 Vessels and identity

```sql
CREATE TABLE vessel (
    mmsi             bigint PRIMARY KEY,
    imo              bigint,
    callsign         text,
    name             text,
    ship_type        smallint,
    ship_type_group  text,              -- cargo, tanker, passenger, ...
    flag             char(2),           -- derived from MMSI MID
    length_m         real,
    beam_m           real,
    draught_m        real,
    destination      text,
    eta              timestamptz,
    first_seen       timestamptz NOT NULL,
    last_seen        timestamptz NOT NULL,
    photo_id         uuid,
    updated_at       timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE vessel_static_history (
    id            bigserial PRIMARY KEY,
    mmsi          bigint NOT NULL REFERENCES vessel(mmsi),
    observed_at   timestamptz NOT NULL,
    source        text NOT NULL,
    fields_hash   bytea NOT NULL,       -- detect changes cheaply
    fields        jsonb NOT NULL,       -- name, imo, type, dims, destination, ...
    UNIQUE (mmsi, observed_at, fields_hash)
);

-- Identity epochs: one MMSI may be reused by different physical ships.
CREATE TABLE identity_epoch (
    id            bigserial PRIMARY KEY,
    mmsi          bigint NOT NULL,
    imo           bigint,
    started_at    timestamptz NOT NULL,
    ended_at      timestamptz,
    reason        text,                 -- static change, long gap, conflict
    UNIQUE (mmsi, started_at)
);
```

### 4.2 Positions

```sql
CREATE TABLE position (
    event_ts      timestamptz NOT NULL,
    received_at   timestamptz NOT NULL,
    mmsi          bigint NOT NULL,
    geom          geometry(Point, 4326) NOT NULL,
    sog_kn        real,
    cog_deg       real,
    heading_deg   real,
    rot_deg_min   real,
    nav_status    smallint,
    pos_accuracy  boolean,
    raim          boolean,
    msg_type      smallint,
    source        text NOT NULL
);

SELECT create_hypertable(
    'position', 'event_ts',
    chunk_time_interval => interval '1 day',
    partitioning_column => 'mmsi',
    number_partitions => 16
);

CREATE INDEX position_mmsi_ts_idx ON position (mmsi, event_ts DESC);
CREATE INDEX position_geom_idx ON position USING gist (geom);
CREATE INDEX position_ts_brin ON position USING brin (event_ts);

ALTER TABLE position SET (
    timescaledb.compress,
    timescaledb.compress_segmentby = 'mmsi',
    timescaledb.compress_orderby = 'event_ts DESC'
);
SELECT add_compression_policy('position', interval '7 days');
```

Notes:

- No single-column primary key; uniqueness is enforced by the merge key
  `(mmsi, event_ts)` in the ingest path. Timescale unique indexes must include the
  time column, so a plain `UNIQUE` constraint is not used here.
- `received_at` is kept for lag, debugging, and tie-breaking, never for the track.
- Raw source payloads are not stored by default; a 7-day debug sample can be enabled.

### 4.3 Aggregates and segments

```sql
CREATE MATERIALIZED VIEW track_1min
WITH (timescaledb.continuous) AS
SELECT time_bucket('1 minute', event_ts) AS bucket,
       mmsi,
       last(geom, event_ts)          AS geom,
       avg(sog_kn)                   AS sog_kn,
       last(cog_deg, event_ts)       AS cog_deg,
       count(*)                      AS fixes
FROM position
GROUP BY bucket, mmsi;

CREATE MATERIALIZED VIEW track_15min
WITH (timescaledb.continuous) AS
SELECT time_bucket('15 minutes', event_ts) AS bucket,
       mmsi,
       last(geom, event_ts)          AS geom,
       avg(sog_kn)                   AS sog_kn,
       count(*)                      AS fixes
FROM position
GROUP BY bucket, mmsi;
```

Caveats: continuous aggregates have type/function restrictions that vary by
Timescale version. Verify `geometry` + `last()` support on the chosen image; if it
is not supported, use a regular materialized view refreshed by the analyzer job (the
API contract is unchanged). Add refresh policies for both aggregates and test that
they never bridge a detector-defined gap.

`track_segment` is derived by the analyzer, not a continuous aggregate, because it
needs gap rules and identity boundaries:

```sql
CREATE TABLE track_segment (
    id           bigserial PRIMARY KEY,
    mmsi         bigint NOT NULL,
    started_at   timestamptz NOT NULL,
    ended_at     timestamptz NOT NULL,
    start_geom   geometry(Point, 4326) NOT NULL,
    end_geom     geometry(Point, 4326) NOT NULL,
    distance_nm  real NOT NULL,
    avg_sog_kn   real,
    max_sog_kn   real,
    point_count  integer NOT NULL,
    gap_before   interval,
    ended_reason text,                  -- coverage, port, unknown, end_of_data
    UNIQUE (mmsi, started_at, ended_at)
);
CREATE INDEX track_segment_mmsi_time_idx ON track_segment (mmsi, started_at DESC);
```

### 4.4 Anomalies, coverage, review

```sql
CREATE TABLE anomaly (
    id               uuid PRIMARY KEY,
    mmsi             bigint NOT NULL,
    related_mmsi     bigint NOT NULL DEFAULT 0,  -- second vessel for pair events; 0 = none
    detector         text NOT NULL,
    detector_version text NOT NULL,
    config_hash      text NOT NULL,
    code             text NOT NULL,       -- TELEPORT, GAP_PROJECTION_DEVIATION, SUSPECTED_COLLISION, ...
    severity         real NOT NULL CHECK (severity BETWEEN 0 AND 1),
    confidence       real NOT NULL CHECK (confidence BETWEEN 0 AND 1),
    score            real NOT NULL CHECK (score BETWEEN 0 AND 1),
    started_at       timestamptz NOT NULL,
    ended_at         timestamptz NOT NULL,
    geom             geometry(Geometry, 4326),  -- point, linestring, or multilinestring
    summary          text NOT NULL,
    evidence         jsonb NOT NULL,
    coverage_ok      boolean,
    status           text NOT NULL DEFAULT 'new',  -- new, confirmed, dismissed
    created_at       timestamptz NOT NULL DEFAULT now(),
    UNIQUE (mmsi, related_mmsi, detector, detector_version, started_at, ended_at)
);
CREATE INDEX anomaly_time_sev_idx ON anomaly (started_at DESC, severity DESC);
CREATE INDEX anomaly_mmsi_idx ON anomaly (mmsi, started_at DESC);
CREATE INDEX anomaly_related_mmsi_idx ON anomaly (related_mmsi, started_at DESC)
    WHERE related_mmsi <> 0;
CREATE INDEX anomaly_geom_idx ON anomaly USING gist (geom);

CREATE TABLE anomaly_feedback (
    id             bigserial PRIMARY KEY,
    anomaly_id     uuid NOT NULL REFERENCES anomaly(id),
    client_id      text NOT NULL,
    verdict        text NOT NULL,        -- confirmed, dismissed
    reason_code    text NOT NULL,
    note           text,
    created_at     timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE coverage_cell (
    cell           text NOT NULL,        -- H3 res 7 cell id, e.g. "872830828ffffff"
    hour_bucket    timestamptz NOT NULL,
    fixes          integer NOT NULL,
    vessels        integer NOT NULL,
    sources        smallint NOT NULL,
    version        text NOT NULL,
    PRIMARY KEY (cell, hour_bucket, version)
);

CREATE TABLE detector_config (
    version        text PRIMARY KEY,
    config         jsonb NOT NULL,
    created_at     timestamptz NOT NULL DEFAULT now(),
    active         boolean NOT NULL DEFAULT false
);

CREATE TABLE ingest_cursor (
    source         text NOT NULL,
    cursor_key     text NOT NULL,
    cursor_value   text NOT NULL,
    updated_at     timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (source, cursor_key)
);

CREATE TABLE job_run (
    id             bigserial PRIMARY KEY,
    job            text NOT NULL,
    started_at     timestamptz NOT NULL,
    finished_at    timestamptz,
    status         text NOT NULL,       -- running, ok, failed
    stats          jsonb,
    error          text
);
```

`related_mmsi` uses `0` internally as the "not a pair event" sentinel so the unique
key stays enforceable (SQL unique constraints treat `NULL` values as distinct).
The API maps `0` to `null` and never exposes the sentinel.

### 4.5 Photos and ports

```sql
CREATE TABLE photo (
    id             uuid PRIMARY KEY,
    mmsi           bigint,
    imo            bigint,
    source         text NOT NULL,       -- commons, upload, provider
    source_url     text NOT NULL,
    author         text,
    license        text NOT NULL,
    license_url    text,
    attribution    text NOT NULL,
    width          integer,
    height         integer,
    variants       jsonb NOT NULL,      -- {"320": "...", "800": "...", "1600": "..."}
    match_confidence real,
    reviewed_by    text,
    fetched_at     timestamptz NOT NULL,
    created_at     timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE port_area (
    id             bigserial PRIMARY KEY,
    name           text NOT NULL,
    kind           text NOT NULL,       -- port, anchorage, marina
    geom           geometry(Polygon, 4326) NOT NULL,
    source         text NOT NULL
);
CREATE INDEX port_area_geom_idx ON port_area USING gist (geom);
```

## 5. API

Base: `/api/v1`. OpenAPI is generated and committed as a snapshot.

### 5.1 Vessels and tracks

```http
GET /vessels?bbox=9.0,53.0,30.5,66.5&t=2026-11-14T12:00:00Z
GET /vessels/{mmsi}
GET /vessels/{mmsi}/track?from=...&to=...&resolution=raw
GET /vessels/{mmsi}/static-history
GET /vessels/{mmsi}/gaps?from=...&to=...
GET /vessels/{mmsi}/photo
```

Track response (columnar JSON; Arrow when large):

```json
{
  "mmsi": 230000001,
  "from": "2026-11-14T00:00:00Z",
  "to": "2026-11-14T06:00:00Z",
  "resolution_s": 10,
  "columns": ["lon", "lat", "ts", "sog", "cog", "hdg"],
  "segments": [
    {
      "started_at": "2026-11-14T00:00:00Z",
      "ended_at": "2026-11-14T02:13:10Z",
      "points": [[24.951, 60.169, 1762992000, 12.1, 91.2, 90.0]]
    }
  ],
  "simplified": true,
  "gaps": [
    {"from": "...", "to": "...", "duration_s": 4020, "coverage_ok": false}
  ]
}
```

`GET /tracks` (viewport, many vessels):

```http
GET /tracks?bbox=...&from=...&to=...&resolution=auto&max_points=20000
```

Returns the same columnar shape per vessel, thinned to `max_points` overall. If the
window is long and the viewport is wide, the API returns a density tile/heatmap
descriptor instead of individual tracks (or the client requests `/density`).

### 5.2 Anomalies / suspicious tracks

```http
GET /anomalies
  ?from=2026-11-07T00:00:00Z
  &to=2026-11-14T00:00:00Z
  &bbox=...
  &detectors=teleport,dark_gap,speed_change,sideslip,suspected_collision
  &min_score=0.4
  &min_severity=medium
  &ship_type=tanker,cargo
  &flag=FI,EE,LV,LT,PL,DE,DK,SE
  &length_min=100
  &status=new
  &group_by=vessel
  &sort=-score
  &cursor=...
```

`min_severity` filters on the maximum atomic event severity; `min_score` filters on
the aggregated triage score. They are independent, and both are exposed in the UI.

```json
{
  "items": [
    {
      "mmsi": 230000001,
      "related_mmsi": null,
      "vessel": {
        "name": "EXAMPLE", "flag": "FI", "ship_type_group": "cargo",
        "length_m": 180, "photo_url": null
      },
      "score": 0.58,
      "severity": "high",
      "window": {"from": "...", "to": "..."},
      "reasons": [
        {
          "code": "GAP_PROJECTION_DEVIATION",
          "label": "AIS gap with projected-position deviation",
          "severity": 0.82,
          "confidence": 0.78,
          "summary": "3 h 12 min not observed while underway; reappeared 61 km from the projected position, course changed 78°.",
          "evidence": {
            "gap_s": 11520,
            "last_fix": [24.95, 60.16],
            "projected": [25.71, 60.03],
            "reappeared": [25.12, 59.72],
            "projection_error_km": 61.2,
            "along_track_error_km": 18.4,
            "cross_track_error_km": 58.3,
            "sog_before_kn": 13.2,
            "sog_after_kn": 9.1,
            "course_change_deg": 78,
            "coverage_ok": true
          },
          "geometry": {"type": "LineString", "coordinates": [[...], [...]]},
          "detector_version": "2026-11-01"
        }
      ],
      "status": "new",
      "review": null
    }
  ],
  "next_cursor": "eyJzY29yZSI6MC41OCwiaWQiOiIuLi4ifQ=="
}
```

A pair event uses the same envelope with `related_mmsi` set and a multi-track
geometry:

```json
{
  "mmsi": 230000001,
  "related_mmsi": 230000002,
  "score": 0.63,
  "severity": "high",
  "reasons": [
    {
      "code": "SUSPECTED_COLLISION",
      "label": "Suspected collision (unconfirmed)",
      "severity": 0.88,
      "confidence": 0.72,
      "summary": "Two vessels came within 84 m at 14:32 UTC; one lost 11 kn in 40 s. AIS cannot confirm contact.",
      "evidence": {
        "cpa_m": 84,
        "cpa_at": "2026-11-13T14:32:10Z",
        "cpa_interpolated": true,
        "closing_speed_kn": 14.1,
        "pre_sog_kn": [12.4, 11.0],
        "post_sog_kn": [1.2, 8.6],
        "deceleration_kn_per_min": 16.8,
        "course_change_deg": [4, 41],
        "track_end": false,
        "port_distance_km": 7.4,
        "coverage_frac": 0.98,
        "triggers": ["speed_loss", "course_change"]
      },
      "geometry": {
        "type": "MultiLineString",
        "coordinates": [[[...], [...]], [[...], [...]]]
      },
      "detector_version": "2026-11-01"
    }
  ]
}
```

Other endpoints:

```http
GET  /anomalies/{id}
POST /anomalies/{id}/feedback      {verdict, reason_code, note}
GET  /anomalies/stats?from=...&to=...   # counts by detector/severity/status
GET  /coverage?bbox=...&from=...&to=... # debug/coverage layer
GET  /meta/sources                       # active sources + attribution
GET  /health
GET  /metrics                            # Prometheus, internal only
WS   /live?bbox=...                      # latest positions, thinned
```

Error format: RFC 7807 problem details. All timestamps ISO 8601 UTC with `Z`.
Limits: max 7 days per track request at raw resolution; max 50k points; 100 items
per page; 60 requests/min/IP default.

Pair events (`SUSPECTED_COLLISION`) set `related_mmsi` in the anomaly and are
returned for both vessels without duplicating the event. When the list is queried
from the related vessel's perspective, the API swaps `mmsi`/`related_mmsi` for
display but keeps the same anomaly `id`, so feedback and status are shared. The
evidence includes the CPA, both tracks, and which kinematic conditions were met.
`/anomalies` can filter on `suspected_collision` like any other detector.

### 5.3 Live WebSocket

Client sends a subscription:

```json
{"type": "subscribe", "bbox": [9.0, 53.0, 30.5, 66.5], "throttle_ms": 1000}
```

Server sends:

```json
{"type": "positions", "t": "2026-11-14T12:00:01Z",
 "vessels": [[230000001, 24.951, 60.169, 12.1, 91.2, 90, 1762992001000]]}
```

- Columns are fixed and documented; this keeps frames small.
- Server drops/summarizes updates for vessels outside the bbox or below zoom.
- Slow clients get coalesced frames, never unbounded queues.

## 6. Replay design

### 6.1 State

```ts
type PlaybackState = {
  range: { from: number; to: number };   // epoch ms
  playhead: number;                       // epoch ms
  playing: boolean;
  speed: number;                          // 1, 10, 60, 600, 3600
  buffered: Array<{ from: number; to: number }>;
};
```

- The URL is the source of truth for `range`, `playhead`, `speed`, viewport,
  selected MMSI, and filters. State changes are debounced into `replaceState`.
- The clock uses `performance.now()` deltas, not wall-clock timestamps, so NTP
  adjustments and tab throttling do not jump the playhead.
- On `visibilitychange`, the clock pauses and shows "paused while hidden" (or
  catches up at the same offset, configurable).

### 6.2 Buffering

- Window size = 10 min for ≤ 6 h ranges, 1 h for 24 h, 6 h for 7 d (tunable).
- Prefetch 2 windows ahead; cancel in-flight requests on seek.
- A seek inside the buffer renders immediately; outside, show a skeleton and keep
  the old frame dimmed until the new window arrives.
- If the clock outruns the buffer by > 2 s, pause and show "buffering" rather than
  rendering stale positions as current.

### 6.3 Rendering

- `observed` points come from the API; `projected` points exist only when the user
  enables the toggle and are visually distinct.
- Trail length is a UI setting (default 30 min of playhead time, capped by points).
- Interpolation between fixes only if `Δevent_ts ≤ max_gap` (default 10 min) and
  the implied speed is plausible; otherwise hold the last observed position with a
  stale ring.
- Resolution is displayed ("10 s resolution") whenever it is not raw.

### 6.4 Timeline

- Density sparkline from `/tracks/density` (or a coarse count endpoint).
- Event ticks from `/anomalies` for the current viewport, colored by severity.
- Brushing sets `range`; dragging the playhead only moves `playhead`.
- "Step to next event" queries the next anomaly/gap after the playhead.

### 6.5 Current replay implementation

The runnable app implements a simpler version of the design above:

- `web/replay-clock.js` maps the 40-second full-range playback to the slider and
  quantises the playhead into at most 200 replay buckets (1-second floor). The
  UI clock advances with `requestAnimationFrame`; the tab pauses on hide.
- `web/vessel-loader.js` allows one vessel request at a time. Superseded requests
  are aborted, queued seeks replace one another, and a caller's promise settles
  only after its own snapshot is applied. This keeps playback inside the API
  rate limit and prevents stale frames.
- `internal/traffic` keeps an in-memory replay index: every recorded fix
  (RAM-only or persisted, seeded from disk on start) in compact per-MMSI
  column series (`compact.go`, 23 bytes per fix). A historical bucket is a
  binary search per vessel, with no SQLite write; vessel metadata comes from a
  small cache that ingest invalidates. The index is capped at 32 MiB; when
  trimmed, times before its horizon fall back to a read-only per-MMSI `MAX`
  query in `internal/store`. Current-time lookups still use `latest_position`.

## 7. Frontend architecture

### 7.1 Current implementation

The runnable app has no build step, CDN or external tile dependency. `web/app.js`
owns application state, data loading, filters, replay and the sidebar;
`web/renderer.js` is the only component that draws map pixels.

```
state ──▶ syncScene() ──▶ MapRenderer.setScene() ──▶ two Canvas2D layers
  ▲                              │                       ├─ basemap: grid, land, water, labels
  │                              │                       └─ features: sprites, tracks, flags
  └──────── pointer/clientToView ◀┘ pick() ──▶ spatial grids + screen segments
```

- **Basemap canvas** is a cached bitmap: it is redrawn only when the view,
  canvas size/DPR, or static geometry changes, never on a vessel-only playback
  refresh. The shoreline and inland-water GeoJSON become reusable `Path2D`
  objects once.
  Lakes and navigable waterways are painted after land but beneath all features;
  harbour and water labels appear by zoom level. Those paths are in projected map
  coordinates, so the static-layer transform must subtract `view.x`/`view.y`
  exactly like `toScreen()`; `make test-frontend` verifies this for land, water
  and vessels at several zoom and pan states.
- **Feature canvas** draws pre-rasterised heading/type vessel sprites, classified
  track sections, incident markers, the selected track and its points.
  `web/track-sections.js` resolves overlapping incident windows to one section
  kind (reviewed, flag, gap or teleport) so a stretch of track is painted once:
  dashed for anomalous sections, solid for ordinary selected fixes. Screen-space
  clipping and point decimation bound the work even with the full Baltic dataset.
- **Picking** is done in projected coordinates using per-feature spatial grids;
  a screen-space segment pass handles long track lines. The canvases have no DOM
  hit targets and never receive pointer events themselves.
- **Camera** is a single `{x, y, w, h}` projected rectangle. Wheel, pinch, drag
  and keyboard gestures only change it. Clicking a feature centres the current
  view on that feature; fitting the whole track is a separate explicit action.
- **Playback scene sync** caches projected track/flagged geometry by raw fix
  array and incident signature, and derives hover text only for the picked
  feature. The sidebar reconciles `<li>` rows by MMSI instead of rebuilding up
  to 1,000 rows per tick.
- **Backend contract** stays small: the existing read endpoints and gzip/caching
  are sufficient. Historical `t` lookups use the in-memory replay index
  described in §6.5; rendering work stays in the browser.

The React/TanStack/deck.gl structure below is the **longer-term production
target** if the product outgrows the current single-page app. It is not the code
that runs today.

```
URL params ──▶ typed schema ──▶ filter/time store ──▶ query keys
                                                   │
                                                   ▼
                                        TanStack Query cache
                                         │             │
                                         ▼             ▼
                                   map layers     list/table
                                         ▲
playback store (clock, speed) ───────────┘  (Zustand selectors, refs)
```

- **Server state** lives only in TanStack Query; it is never copied into Zustand.
- **High-frequency state** (playhead, hover, camera) is kept in refs/selectors and
  consumed imperatively by deck.gl to avoid React re-renders at 60 fps.
- **URL schema** is validated on load; invalid/old params fall back to defaults and
  are normalized with `replaceState`.
- **Map layers** are plain classes/functions with `update({props})`, not React
  components per point.
- **Accessibility**: semantic landmarks, keyboard focus for map alternatives, a
  "results table view" that does not require the map, aria-live for filter counts.

### Layer plan

| Layer | Technology | Notes |
|---|---|---|
| Basemap | MapLibre style | OpenFreeMap MVP; self-host fallback |
| Density | deck.gl `HeatmapLayer`/MVT | Wide zoom/long range |
| Trails | deck.gl `PathLayer`/`TripsLayer` | Segment-aware, time-faded |
| Vessels | deck.gl `IconLayer`/`ScatterplotLayer` | Rotation, type color, stale ring |
| Anomalies | deck.gl `IconLayer` + `PathLayer` | Badge + highlighted segment |
| Selection | MapLibre source/layer | Outline, fit bounds |
| Coverage (debug) | MVT/grid layer | Toggle in dev/admin |

## 8. Performance budgets

| Path | Budget | How |
|---|---|---|
| Live map update | ≤ 5 s visible latency, 30 fps | WS thinning, icon layer, refs |
| Scrub 24 h | < 300 ms | buffered window, client clock |
| Initial 24 h view | < 3 s on 10 Mbps | resolution policy, gzip, prefetch |
| Track payload | ≤ 2 MB / viewport | max points, Arrow for large |
| Anomaly list query | p95 < 300 ms | composite indexes, cursor |
| Vessel detail query | p95 < 200 ms | mmsi/time index, limit |
| Replay bucket lookup | ≤ 2 ms average per distinct bucket on x86, no database writes | `TestPlaybackDistinctBucketsBudget`; `make bench` |
| 5,000-fix geometry reuse (browser) | one build + < 50 ms for 50 cached reads | `web/geometry-cache.test.html` in `make test-frontend` |
| Detector batch (24 h) | < 10 min | per-vessel parallelism, Go worker, H3 candidate buckets |
| Backfill (1 day DMA) | < 30 min | Parquet, COPY, parallel files |
| DB size at 90 days | 150–500 GB; budget 1 TB NVMe | compression, aggregates, 20–30% free headroom |

The two replay/geometry guards above run in `make test` and `make test-frontend`;
`make bench` reports the per-bucket playback cost locally. The wider p95 targets in
this table remain design targets: this repository does not yet run k6 benchmarks
in CI.

## 9. Deployment

```
                    Caddy (TLS, compression, security headers)
                      │                │
              static  │                │ /api, /live
                      ▼                ▼
                   web (SPA)        api (Go, 2 replicas)
                                         │
                    ┌────────────────────┼────────────────────┐
                    ▼                    ▼                    ▼
              postgres:17          redis:7              worker (Go, 1–2)
              + timescale          cache/stream         ingest + jobs
              + postgis
                    │
                    ▼
              object storage (backups, Parquet, photos)
```

- Caddy terminates TLS and serves the SPA with long-lived asset caching.
- API and worker use the same Go image with different commands
  (`ais-scope-api` / `ais-scope-worker`).
- Set `GOMAXPROCS` from the container CPU limit; keep API replicas stateless and
  put the worker behind a single-writer lock per job type.
- Migrations run as a one-shot Compose service before API rollout.
- Backups: nightly `pg_dump`/pgBackRest full + WAL archiving; monthly restore drill.
- Secrets via environment/secret files, never baked into images.
- Health checks: `/health` (readiness), `/health/live` (liveness), DB/Redis checks.
- Rollback: keep the previous image tag; migrations must be backward compatible for
  one release.

### 9.1 Backend sizing

These are **planning envelopes**. They assume 20–60M AIS messages/day, 90 days of
raw positions in TimescaleDB, 2+ years of Parquet in object storage, and peak
ingest around 1,500–2,500 messages/s. Phase 0 measures the real volume and replaces
the assumption.

| Tier | vCPU | RAM | Hot NVMe | Object storage | Notes |
|---|---|---|---|---|---|
| Local development | 4 | 8 GB | 80 GB free | — | 1–7 days of fixtures, full Compose stack |
| Minimum / MVP | 4 | 16 GB | 500 GB | 1 TB | FI+DK, 90 days, low concurrency |
| Recommended | 8 | 32 GB | 1 TB | 2–4 TB | 90 days raw, 2+ years archive, 100+ users |
| Scale-up | 16 DB + 8 workers | 64 GB DB + 16–32 GB workers | 2 TB+ | 5 TB+ | > 60M msgs/day or heavy analytics |

The 500 GB MVP host is sized for roughly **≤ 30M messages/day**; at 60M, use the
recommended 1 TB NVMe tier even if concurrency is low.

**RAM breakdown (32 GB recommended).**

| Component | Typical | Why |
|---|---|---|
| PostgreSQL | 8–10 GB | `shared_buffers` ≈ 8 GB, work_mem for sorts, compression/backfill headroom |
| OS page cache | 8–10 GB | Keeps hot indexes and compressed chunks in memory |
| Redis | 0.5–2 GB | Streams trimmed by length/time; WS fan-out buffers are bounded |
| Go API (2 replicas) | 0.2–0.6 GB | 100–300 MB RSS each at this scale |
| Go worker | 0.5–2 GB per active job | One vessel window in memory at a time; bounded pair scan |
| Headroom | 4–6 GB | Kernel, Docker, spikes, deploys |

The ranges sum to roughly 21–31 GB, so 32 GB fits with little spare and 16 GB is a
real constraint: it forces a smaller `shared_buffers`, a smaller worker concurrency,
and no overlap between compression and backfills.

**Storage breakdown.**

Assumptions: a normalized fix is about **150 B** before indexes, older-than-7-days
chunks compress **3–6×**, and indexes/WAL/headroom add about **50%**.

```
daily_raw   = messages_per_day × 150 B
hot_db      ≈ (7 days × daily_raw) + (83 days × daily_raw / compression_ratio)
budget      = hot_db × 1.5          # indexes, WAL, bloat, 20–30% free space
```

| Messages/day | Raw/day | Budget at 3× | Budget at 6× | Planning range |
|---|---|---|---|---|
| 20M | ~3 GB | ~156 GB | ~94 GB | 100–160 GB |
| 40M | ~6 GB | ~312 GB | ~188 GB | 190–320 GB |
| 60M | ~9 GB | ~468 GB | ~281 GB | 280–470 GB |

That is why the plan budgets **150–500 GB** for the 90-day hot database and
**1 TB NVMe** on the recommended host: it absorbs the 3× case plus WAL, vacuum,
compression working space, and restore headroom.

- **WAL and temporary files:** allow 10–20% of the database size, more during large
  backfills and `VACUUM`.
- **Aggregates:** `track_1min` and `track_15min` add roughly 5–15% of the raw fix
  volume; the 50% overhead in the table covers them.
- **Parquet archive:** 20–60M rows/day is 7–22B rows/year. At 15–40 B/row in
  Parquet, budget **0.3–1 TB/year**; retaining DMA source ZIPs adds more. Keep raw
  ZIPs only if the license and budget allow.
- **Photos:** typically small; budget 20–100 GB for variants and originals.
- **Backups:** at least one full copy plus WAL retention. The recommended 2–4 TB
  object-storage envelope covers archive, photos, and backup rotation.

**Processing power.**

| Workload | Envelope | Notes |
|---|---|---|
| Ingest | 0.5–2 vCPU | 230–690 msg/s average, 1.5–2.5k msg/s peak; decode is cheap, PostgreSQL writes dominate |
| API + WS | 0.2–1 vCPU | 100+ concurrent users; p95 targets in §8 |
| Detector batch, 24 h | 2–6 vCPU for < 10 min | 20–60M fixes; per-vessel parallelism; DB reads and evidence writes dominate |
| Cross-vessel pair scan | 1–4 vCPU | H3 candidate buckets; skip port cells and slow vessels before CPA |
| Timescale compression | 0.5–2 vCPU, bursty | runs after the 7-day hot window |
| DMA backfill | 2–6 vCPU for < 30 min/day | Parquet read + `COPY`; parallel files |

Rule of thumb: a pure-Go detector pass costs on the order of **5 µs per fix**
(~100 CPU-seconds per 20M fixes, ~300 CPU-seconds per 60M fixes); the practical
runtime is set by decoding, segmentation, database I/O, and evidence assembly, not
by the arithmetic. Benchmark with `go test -bench` on a real day before locking the
batch budget.

- 4 vCPU is the floor: PostgreSQL needs 2–4 for ingest/compression and the API
  needs little.
- 8 vCPU is recommended so the nightly detector batch, a DMA backfill, and normal
  API traffic can overlap without starving each other.
- The Go API is not the bottleneck; PostgreSQL writes, Timescale compression, and
  cross-vessel pair scanning are. Measure peak `msg/s`, commit latency, and batch
  runtime before scaling vertically.
- Scale-up trigger: sustained > 60M msgs/day, > 500M rows per analytics scan, or
  detector batch > 10 minutes with the recommended host.

Network is modest: ingest is small MQTT/JSON or daily ZIPs; API egress is dominated
by track/Arrow payloads. Plan for 100 Mbps with burst, not 1 Gbps.

## 10. Observability

- **Metrics**: ingest msg/s and lag per source, rows written, duplicates, rejects,
  DB size, compression job, detector runtime and counts, API p50/p95/p99, WS
  clients, cache hit rate, photo lookup success, backup status.
- **Traces**: API request → SQL; job → per-vessel detector spans (sampled).
- **Logs**: structured JSON, request/job id, source, error code; no raw coordinates
  or MMSI at info level (debug only, short retention).
- **Alerts**: source silent, lag, detector failure, disk, backup failure, 5xx rate.
- **Dashboards**: "Data health", "API", "Detectors", "Jobs".

## 11. Security and privacy

- Public read-only API; write endpoints (feedback) are rate-limited and CSRF-safe.
- API uses a read-only DB role; the worker uses a read-write role.
- Strict CORS allowlist; CSP; HSTS; no inline scripts except the map style.
- All third-party fetches (photos, tiles) are server-side or explicitly allowlisted.
- No user accounts, no tracking pixels, no ad tech in v1.
- Logs avoid precise vessel positions and personal data; AIS is public but patterns
  can be sensitive.
- Dependency and container scanning in CI; images run as non-root.
- Image uploads (if enabled) are re-encoded, size-limited, and served from a
  separate origin/path with `Content-Disposition` and no executable types.
- Data retention and deletion are documented; a takedown contact is visible.

## 12. Directory layout

```
ais-scope/
├─ backend/
│  ├─ go.mod
│  ├─ cmd/
│  │  ├─ api/             # HTTP/WS entrypoint
│  │  └─ worker/          # ingest, backfill, detectors, maintenance
│  ├─ internal/
│  │  ├─ core/            # models, geodesy, decoding, cleaning, identity
│  │  ├─ detectors/       # pure detectors + registry + collision pairing
│  │  ├─ ingest/          # source adapters, normalizer, writer
│  │  ├─ store/           # pgx/sqlc queries, repositories
│  │  ├─ api/             # chi routes, schemas, middleware
│  │  ├─ jobs/            # scheduling, batch runner, coverage
│  │  └─ config/          # koanf loading, detector YAML
│  ├─ migrations/         # goose SQL migrations
│  └─ test/
│     ├─ integration/
│     ├─ contract/
│     └─ fixtures/
├─ frontend/
│  ├─ src/
│  │  ├─ app/             # routing, layout, providers
│  │  ├─ features/
│  │  │  ├─ map/
│  │  │  ├─ playback/
│  │  │  ├─ vessel/
│  │  │  ├─ anomalies/
│  │  │  └─ filters/
│  │  ├─ components/      # shared UI primitives
│  │  ├─ lib/             # api client, url state, format, geo
│  │  └─ styles/
│  ├─ e2e/
│  └─ tests/
├─ db/
│  └─ seeds/              # ship types, MIDs, ports
├─ data/
│  ├─ fixtures/           # small, license-clean samples
│  └─ scenarios/          # synthetic detector tracks
├─ infra/
│  ├─ compose.yaml
│  ├─ Caddyfile
│  ├─ grafana/
│  └─ prometheus/
├─ docs/
└─ README.md
```

## 13. Scaling path

| Stage | Trigger | Change |
|---|---|---|
| MVP | Baltic, < 100 concurrent users | single VPS, Timescale, one worker |
| Growth | > 60M msgs/day, > 5B retained rows, or heavy analytics | add ClickHouse/Parquet lake for scans; keep Postgres for serving |
| Multi-region | Global or several basins | shard ingest by region; per-region workers; central metadata |
| Satellite | Commercial feed | separate high-latency source adapter; different dedupe/coverage model |
| Real-time alerts | Sub-minute requirements | streaming detector state in Redis; alert service + webhooks |

The API/storage boundary and the pure detector package are what make these steps
incremental rather than rewrites.
