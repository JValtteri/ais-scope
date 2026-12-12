<img src="web/favicon.svg" alt="logo" width=60>

# AIS Scope

A Baltic Sea AIS tracking and analysis app: live vessel map, time rewind/replay,
vessel inspection with photos where available, and a triage view of physically
suspicious tracks with explicit, human-readable evidence.

> **App in active development, working towards a v0.1 release. Documentation isn't yet human friendly, and there's still a lot to do. If you want, you can build the binary and run it yourself. See [quick start](#quickstart) for details.**
>
> An automatic Docker release build is planned, but that's once I have time from more pressing issues.
>
> The basic functionality exists, but usability and performance require tweaking

![](img/screenshot.png)

The repository contains a runnable single-source app: a bounded in-memory traffic
buffer with SQLite persistence, Digitraffic REST ingestion, a read API, versioned
detectors with human-readable evidence, and an interactive Canvas2D web UI.
SQLite is intentionally retained while the product and detector workflow mature;
Docker/PostgreSQL are deferred and will be re-assessed later. One local file and
one data source keep the development dataset within the 1 GB cap. See
[docs/ROADMAP.md](docs/ROADMAP.md) for the remaining work and test gates.

## What the app will do

1. **Live map** of AIS traffic from free/open sources, initially the Baltic Sea.
2. **Rewind and replay** any archived time range, with play/pause, speed control,
   scrubbing, and shareable URLs.
3. **Vessel inspection**: identity, flag, type, dimensions, destination, static
   data history, track, and a photo when a properly licensed one exists.
4. **Suspicious tracks tab**: filter by area, time, detector type, severity,
   vessel type, flag, and more. Each vessel is listed once with the reasons it was
   flagged (teleport, dark gap with projection deviation, sharp speed change,
   sustained sideslip, land crossing, identity conflict, suspected collision, and
   so on). Selecting a reason highlights the exact track segment and shows the
   numbers behind it. A suspected collision is always labelled **unconfirmed**:
   AIS shows proximity and kinematics, not physical contact.
5. **Evidence, not verdicts**: every flag is explainable, versioned, and marked
   for human review. AIS anomalies have many innocent causes, including receiver
   errors, GNSS interference, and transponder faults.

## Documentation

| Document | Contents |
|---|---|
| [docs/ROADMAP.md](docs/ROADMAP.md) | Remaining implementation steps, test gates, release criteria |
| [docs/PLAN.md](docs/PLAN.md) | Product scope, user stories, phases, estimates, risks, acceptance criteria |
| [docs/DECISIONS.md](docs/DECISIONS.md) | Decision record (ADR-style) with alternatives and reasoning |
| [docs/DATA_SOURCES.md](docs/DATA_SOURCES.md) | Free AIS source evaluation, coverage, licensing, backfill strategy |
| [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) | Components, data model, API, replay design, deployment |
| [docs/ANOMALY_DETECTION.md](docs/ANOMALY_DETECTION.md) | Detector formulas, thresholds, scoring, false-positive controls |
| [docs/TESTING.md](docs/TESTING.md) | Unit, property, integration, E2E, performance, and detector-evaluation tests |

## Quickstart

Requires Go 1.26+ (the module pins the toolchain), `jq` for the smoke check, and
Chromium for the frontend alignment and timeline checks. No Docker, database server, or API
key is needed.

```bash
make test                 # unit, store, adapter, API, and detector tests
make test-frontend        # Canvas2D alignment, replay timeline/loader/frames, map-clarity and desktop/phone layout checks in headless Chromium
make bench                # replay playback benchmarks (200 distinct buckets)
make smoke                # offline fixture ingest + API/UI + 1 GB budget check

go run ./cmd/ais-scope ingest --fixture-locations testdata/digitraffic_locations.json \
  --fixture-vessels testdata/digitraffic_vessels.json
go run ./cmd/ais-scope serve
# open http://localhost:8080
```

For a real single-source run, omit the fixture flags: `ingest` polls Digitraffic
once, and `serve` polls every minute by default. Normal positions stay in a RAM
buffer (default 100 MiB, `--max-ram-mb`) at a 10-minute per-track resolution and
are written to SQLite only on a graceful shutdown. The newest position of every
track is kept in RAM and overlaid on all read endpoints, so the UI shows live
traffic despite the sparse disk history. The live view holds at most 5,000
tracks by default (`--max-tracks`); flagged tracks are kept first, and evicted
tracks remain available from the disk history.

A position that triggers a flag is persisted immediately, together with the
history of its track. An incident is one kind of suspicious behaviour: the first
flag of a new incident is always saved immediately, while repeated flags of the
same kind are stored at 5-minute resolution. A different kind of flag is a new
incident and is also saved immediately. Clean positions on an incident track
follow the same 5-minute resolution; only a clean position that was actually
stored ends the incident, so a brief clean gap does not split a jamming event
into several incidents. The map draws every saved anomalous position, while the
review list under vessel details shows only the first flag of each incident.

All detector families in the catalog are implemented. Per-vessel detectors
(teleport, dark gap, speed change, sideslip, motion mismatch, identity, and
land) run on each incoming fix; cross-vessel detectors (fleet identity
conflicts, correlated jumps, suspected collisions, and encounters) run on a
fleet-wide window during ingest. The land detector needs a validated coastline
mask and stays silent until one is supplied, because the bundled shoreline is
only a rendering layer. The encounter detector uses a small offline list of
Baltic harbour points; a meeting inside 5 km of one of them is not reported.
Deployments with a real port or anchorage dataset can inject it with
`Batch.WithPort` and `Batch.WithHarbour`; the same inputs drive the collision
exclusion. Every finding carries a detector version, a human-readable summary,
and the numbers used to reach it; suspected collisions are always labelled
unconfirmed.

A collision needs projected positions within 100 m at a common time, a median
pre-event SOG of at least 3 kn on one vessel, and a significant speed, course, or
sideslip change during the encounter. Pairs within 500 m of a port or anchorage,
pairs with a majority anchored/moored status, and tracks whose newest fix is more
than 120 minutes older than the snapshot are suppressed. A stale track can only
be part of a collision if it was stationary below 0.5 kn. Teleport and
simultaneous-position findings trigger once per vessel until that vessel has had
no anomalous findings for 60 minutes.
An encounter needs both vessels below 5 kn, within 100 m for at least 15 min,
and at least 5 km from a harbour; it ends once they are over 500 m apart for
45 min.

The local DB defaults to 100 MiB so a full RAM flush fits, with 24 h retention
for unflagged history; caps over 1000 MiB are rejected. Flagged tracks keep
their history for one year. When the byte cap forces deletions, unflagged
history goes first, but flagged history may stay at most 4× as far back as the
oldest unflagged position. Older findings are dropped first, lowest severity
first, and then the flagged positions past that horizon. `/api/v1/health`
reports `flagged_positions`, `flagged_position_share`, `flagged_db_bytes_est`
and `unflagged_horizon_hours` (how far back unflagged traffic really reaches),
all as of the last prune. These limits are set with CLI flags only; there is
no runtime settings endpoint or admin UI. Data is pruned after each ingest
batch. WAL journaling keeps committed data durable across restarts; the byte
budget counts the database and its WAL/shared-memory files. The one-shot
`ingest` command flushes before exiting because it has no long-running shutdown.

To bring an older database up to the current detector rules, stop the server and
run `ais-scope reevaluate --db data/ais-scope.db`. It replays every stored
position with the present per-vessel and cross-vessel detectors, replaces the
anomaly table in one transaction, and updates position flag codes. Live
findings whose detectors need denser fixes than are stored (collisions,
encounters, speed changes, sideslip, motion mismatches; see
`replay.KeptCodes`) are kept rather than deleted. The command
prints a progress indicator with object count, percent complete, and ETA. Use
`--dry-run` to preview the result without writing.

API endpoints: `/api/v1/health`, `/api/v1/detectors`, `/api/v1/vessels`,
`/api/v1/vessels/{mmsi}`, `/api/v1/vessels/{mmsi}/track`,
`/api/v1/anomalies`, `/api/v1/map/flags` (flagged tracks and event
geometry for the map, in one bounded response), and for replay playback
`/api/v1/replay/frames?from=&to=&step=` (up to 32 time frames per request as
column arrays; `&delta=1` sends only the vessels whose fix changed since the previous frame) plus `/api/v1/replay/vessels?mmsi=` (metadata, fetched once per
vessel). The API is read-only: a client
cannot modify the database, so no auth layer is needed in this offline, read-only app.
API requests are limited per client IP (60-request burst, then 2/s) and
expensive map queries are capped at four concurrent requests; health checks use
a separate read-only SQLite connection so they stay responsive under load.
Behind a reverse proxy, configure the proxy to preserve client IPs if per-client
limits are required. Successful read responses are cached in-process for 15
seconds, keyed by request URI and the current ingest version, and carry an ETag
so unchanged data can be revalidated with `304 Not Modified`. Larger JSON
responses are gzip-compressed when the client accepts it. `/health` reports
`data_version`, which increases once per applied ingest snapshot.

### Canvas map UI

The UI has no build step, CDN, or external tiles:

- The map is drawn entirely in Canvas2D. A cached basemap canvas holds the grid,
  shoreline and city labels; a feature canvas holds vessel sprites, flagged
  tracks, incidents, the selected track and its points. Vessel glyphs are
  pre-rasterised into a heading/type sprite atlas, and picking uses projected
  spatial grids plus screen-space segment tests. There is no SVG layer, no
  gesture-only stand-in, and no full DOM restyle during pan or zoom.
- Pan by dragging; zoom with the wheel, a two-finger pinch, `+`/`−` buttons, or
  keyboard arrows; `0` resets the view. Markers, labels and stroke widths use
  fixed pixel sizes at every zoom and on every screen width, so dense traffic
  stays readable on phones as well as desktops. The map view covers the whole
  map panel on wide and narrow windows; the excess is cropped instead of
  leaving empty letterbox bars. The view, selected vessel, and playhead position
  are saved in browser `localStorage`.
- An offline Natural Earth shoreline and inland-water layer gives the map a
  recognisable Baltic and Karelian outline without network access. Major lakes
  and connecting waterways are drawn beneath the vessel layer, and harbour and
  inland-port labels appear as the user zooms in. Paths are projected once and
  reused by every frame. To refresh them from upstream Natural Earth data, run
  `python3 scripts/generate-map-data.py --source-dir <dir-with-ne_10m-geojson>`.
- The replay time turns warning-orange when the playhead is earlier than the
  latest stored data. Timeline ticks sit on hour boundaries with a spacing that
  adapts to the available width; multi-day ranges include 0:00, and ticks on
  today omit the date. Incident ticks are clustered so dense ranges stay
  readable. Lower-priority findings use a slate-blue palette instead of the
  high-priority red; motion speed mismatch is one of them.
- The UI checks `/health` every five seconds and whenever the browser tab becomes
  visible again, and only re-fetches the map endpoints when the reported
  `data_version` changes (or a review decision forces a refresh). Identical
  in-flight requests are coalesced and playback steps are throttled to 400 ms so
  a slow server is not flooded. Playback, selection and view are preserved
  across refreshes. Offscreen features are culled, long screen-space segments are
  clipped, and grid indices keep hit testing proportional to what is under the
  cursor rather than to the whole 250k-position dataset. Draws are coalesced into
  one animation frame; a small badge marks heavier scene rebuilds.
- Clicking a vessel, flag, incident or track keeps the current zoom and centres
  the map on the thing that was clicked. Only the explicit **Fit track** button
  changes zoom to frame the whole track, which avoids surprising jumps. Stale
  tracks are dimmed relative to fresh ones, and stale ship markers keep their
  ship-type colour at reduced opacity. Direction arrows, current-position
  crosshair and flag evidence stay aligned at every zoom level.
- Every fix on the selected track has a small clickable marker. Clicking one
  shows the vessel's position report at that time, with a warning that the fix is
  historical; the Prev/Next buttons step through the track and **Back to latest**
  returns to the current position. Details are grouped into Identity, Vessel,
  Position report and Voyage sections in two columns while the right-hand value
  cells can show at least 14 characters; narrower side panels fall back to one
  column. Speed/course and coordinates lead each position report, and position
  age turns orange past 30 minutes and red past 60 minutes. Clicking empty map
  space or pressing Esc clears the current selection.
- Tracks with pending review flags are drawn in red; reviewed tracks stay in the
  list with muted styling and are excluded from the tab's pending count. Use
  **Dismiss** in the vessel's incident list to review them. Review decisions are
  saved only in this browser's `localStorage`; they are never written to the
  database. Dismissing does not hide old flags, but a new incident starts
  pending again. Every flagged point is drawn so geographic clustering can be
  inspected, while the review list and timeline show one entry per incident.
  The Flagged list also shows the type of each ship's latest incident; teleport
  incidents use the standard dashed incident-track style. Clicking an incident
  in a ship's review list moves the playhead to the event time, and the other
  vessel named in a pair incident is a link that selects that ship.
- The **Thresholds** tab lists every documented anomaly category, its codes,
  and its threshold values. The active values come from the detector config;
  the other rows are marked as planned rather than presented as live rules.
- The playhead has time and flag ticks for easier seeking, the map includes
  small offline city labels, and the Filters menu can narrow vessels by name,
  MMSI, flag, ship type (checkboxes with the same colour icons as the markers),
  speed, maximum location age (5/10/20/30/60/120 min dropdown, 60 min by
  default), staleness (> 20 min), and flagged status.
  Displayed times use the
  browser's local timezone; today's date and seconds are omitted and playhead
  ticks show only the clock time. API payloads remain UTC.
- The compact header shows labelled database and RAM usage bars with their
  current size and cap; data-source details live behind the ⓘ button. Storage
  limits come from CLI flags; flagged history defaults to one year, while
  unflagged history uses the shorter retention.
- Vessel lists and detail panels show flag emoji plus flag-state name and a
  human-readable AIS ship type (e.g. "Cargo ship", code 70).

## Deploying on a Raspberry Pi

Target: Raspberry Pi 3B+ (1 GB RAM) running 32-bit Raspbian (armv7).

```bash
make build-pi             # bin/ais-scope-linux-armv7, static, CGO-free
scp bin/ais-scope-linux-armv7 pi@raspberrypi:ais-scope/ais-scope
scp -r web pi@raspberrypi:ais-scope/
# on the Pi
cd ais-scope && ./ais-scope serve --web web --db data/ais-scope.db --addr :8080
```

The binary sets a soft Go memory limit of 300 MiB at startup so the garbage
collector stays well inside the 1 GB budget. Override it by setting
`GOMEMLIMIT` (for example `GOMEMLIMIT=200MiB ./ais-scope serve`); any value in
the environment disables the built-in default. 64-bit Raspberry Pi OS (arm64)
would give a little more headroom and speed but is optional.

### Clearing superseded findings from a production database

Findings from retuned rules keep their tracks protected until the size cap
ages them out. The current binary does that by itself under cap pressure, so
rewriting the database is optional. If you do want to rewrite it, follow
these steps. `reevaluate` alone is not enough: it keeps every stored live
finding whose code is in `replay.KeptCodes` (collisions, encounters, speed
changes, motion mismatches) whatever its `detector_version`.

1. Stop the server so nothing writes to the file. A copy taken while it runs
   can miss the WAL.
2. Back up every file of the database:
   `mkdir -p backup && cp data/ais-scope.db* backup/`.
3. List what is stored, and list the current versions in the source tree:

   ```bash
   sqlite3 data/ais-scope.db \
     "SELECT detector_version, code, COUNT(*) FROM anomaly GROUP BY 1, 2 ORDER BY 1"
   grep -h 'Version *= "' internal/detector/*.go
   ```

   A version is superseded when the same detector family has a newer one
   (for example `suspected_collision-v0.2` once the code says `-v0.3`).
4. Delete only the superseded versions. As of 2026-12-12 these are:

   ```bash
   sqlite3 data/ais-scope.db "DELETE FROM anomaly WHERE detector_version IN
     ('suspected_collision-v0.2', 'encounter-v0.1', 'sideslip-v0.1', 'speed_change-v0.1');
     PRAGMA wal_checkpoint(TRUNCATE);"
   ```

5. Optionally, bring the remaining findings up to the current rules. Run
   `reevaluate` on a copy, check it, then swap the copy in:

   ```bash
   mkdir -p /tmp/reeval && cp data/ais-scope.db* /tmp/reeval/
   ./ais-scope reevaluate -db /tmp/reeval/ais-scope.db -max-db-mb 100 -retention 96h
   mv /tmp/reeval/ais-scope.db data/ais-scope.db && rm -f data/ais-scope.db-wal data/ais-scope.db-shm
   ```

   Pass the same `-max-db-mb` and `-retention` that `serve` uses. Before the
   `mv`, the copy must have no `-wal` file left, or the swap loses its last
   writes.
6. Start the server. Unprotected history older than the unflagged retention
   goes on the first prune. Watch `flagged_position_share` drop and
   `unflagged_horizon_hours` grow in `/api/v1/health`. To restore the backup,
   stop the server and copy the `backup/` files back.

## Recommended stack at a glance

| Layer | Recommended | Main reason |
|---|---|---|
| Backend | Go 1.26+, `net/http` + chi, pgx + sqlc, goose | Single static binary, low RAM, strong concurrency, simple deployment |
| Database | PostgreSQL 17 + TimescaleDB + PostGIS | One store for time series, geometry, relational metadata, and review state |
| Ingest | MQTT/WebSocket connectors, pure-Go AIS decoder, batched `COPY` | Handles Baltic volume comfortably; official feeds are decoded JSON |
| Batch analysis | Go worker, gonum, H3; Parquet/DuckDB for offline research | Reproducible analysis without a Python runtime in production |
| Live fan-out | Redis Streams / pub-sub | Simple, already useful for cache and job queue |
| API | REST + OpenAPI, WebSocket for live positions, Arrow for bulk tracks | Cacheable map queries; straightforward client code |
| Frontend | React 19 + TypeScript + Vite | Ecosystem, map/table tooling, testability |
| Map | MapLibre GL JS + deck.gl + OpenFreeMap | No API key, GPU rendering for many tracks, time-aware trail layers |
| Charts/table | uPlot, TanStack Table + Virtual | Fast vessel telemetry charts and long result lists |
| Tests | `go test`, rapid, testify, testcontainers-go, kin-openapi, Vitest, Playwright, k6 | Covers pure detectors, DB/API integration, UI replay, and load |
| Deploy | Docker Compose on one VPS, S3-compatible backups | Right-sized for a Baltic regional service; clear scale-up path |

## Backend sizing at a glance

These are planning envelopes, not measured benchmarks. The model assumes
**20–60 million AIS messages/day**, 90 days of raw positions in the database,
2+ years of Parquet archive, and peak ingest of roughly 1,500–2,500 messages/s.
Phase 0 replaces the assumption with measured volume.

| Tier | vCPU | RAM | Hot NVMe | Object storage | Fits |
|---|---|---|---|---|---|
| Local development | 4 | 8 GB | 80 GB free | — | Fixtures, 1–7 days of data, Docker Compose |
| MVP / low traffic | 4 | 16 GB | 500 GB | 1 TB | FI+DK feeds, 90 days, tens of users |
| Recommended production | 8 | 32 GB | 1 TB | 2–4 TB | 90 days raw, 2+ years Parquet, 100+ concurrent users |
| Scale-up | 16 DB + 8 workers | 64 GB DB + 16–32 GB workers | 2 TB+ | 5 TB+ | > 60M msgs/day or heavy analytics |

Rules of thumb:

- **Storage** ≈ `[7 days × messages/day + 83 days × messages/day ÷ compression] ×
  150 B × 1.5`, with 3–6× compression after 7 days. Budget **150–500 GB** for the
  90-day hot database and **0.3–1 TB/year** of Parquet, depending on source mix and
  deduplication.
- **RAM** is mostly PostgreSQL (`shared_buffers` ≈ 25% of host RAM) plus OS page
  cache. The Go API itself typically uses 100–300 MB; the Go detector worker is
  sized for 0.5–2 GB per concurrent job.
- **CPU** is bursty: ingest and nightly detection matter more than average load.
  4 vCPU is the floor; 8 vCPU leaves room for PostgreSQL, compression, backfills,
  and a 24-hour detector run under 10 minutes.
- Keep at least **20–30% free disk** for WAL, vacuum, compression, and restore
  headroom.

See [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) §9.1 for the detailed model.

## MVP scope

- **Area**: Baltic Sea bounding box `52.5°N–66.5°N, 8.5°E–31.0°E`, plus named
  sub-region presets (Gulf of Finland, Åland Sea, Bothnian Sea, Danish straits).
- **Data**: Finnish Digitraffic (live + history), Danish Maritime Authority daily
  archives (history), optional AISStream live gap-filler. HELCOM AIS access is the
  path to true basin-wide coverage and is an explicit Phase 0 action.
- **History**: at least 90 days available for replay; raw positions compressed
  after 7 days and aggregated after 90 days.
- **Detectors**: teleport/position jump, dark gap with projection deviation,
  sharp speed change, sustained sideslip, land crossing, identity conflict,
  correlated position anomalies across vessels, and suspected collision
  (unconfirmed).
- **Users**: anonymous, read-only triage UI; no accounts in the MVP. Review
  feedback is stored with a local anonymous identity and rate limits.
- **Platform**: responsive desktop-first web app; no native mobile app.

## Coverage reality check

No free source provides complete, uniform, high-resolution Baltic coverage.
The honest MVP statement is:

> AIS Scope shows the union of open Finnish and Danish land-based AIS feeds,
> optionally supplemented by a free crowdsourced live stream. Coverage is strong
> around Finland and Denmark, partial in the central Baltic and Swedish/Polish/
> Baltic-state offshore areas, and not guaranteed anywhere. Basin-wide coverage
> needs HELCOM AIS access or a commercial feed.

This is documented in detail in [docs/DATA_SOURCES.md](docs/DATA_SOURCES.md).

## Data licensing and attribution

- **Digitraffic** (Fintraffic): CC BY 4.0. Attribution required.
- **Danish Maritime Authority / Beredskabsstyrelsen**: free historical AIS under
  Danish PSI rules. Attribution terms to be confirmed in the Phase 0 spike.
- **AISStream.io**: free live WebSocket, terms for storage/redistribution not
  clearly documented. Treated as an optional, non-archived live source until
  written clarification is obtained.
- **OpenStreetMap / OpenFreeMap**: ODbL and OpenFreeMap attribution shown on the map.
- **Photos**: only images with recorded license and attribution (Wikimedia
  Commons, public domain, or explicitly licensed community uploads).

Attribution strings are shown in the "About data" panel.

## Non-goals for v1

- Global or satellite AIS coverage.
- Collision avoidance, collision-risk warnings, or navigation advice. A
  *suspected collision* flag is retrospective triage of AIS kinematics, not a
  safety system.
- Automated reporting to authorities, or claims that a vessel has broken the law.
- Predictive ETA, fleet management, multi-tenant accounts, native mobile apps.
- Real-time anomaly alerts by email/SMS (the architecture leaves room for it).

## Ethical and legal stance

AIS is a public safety broadcast, but publishing "suspicious vessel" labels can
harm operators and is technically uncertain. The app therefore:

- uses neutral wording ("flagged for review", "anomaly", "not observed");
- shows confidence and data-quality caveats next to every flag;
- keeps a human in the loop and records dismissals with reasons;
- never asserts intent or identity from AIS alone;
- documents detector versions and thresholds so results are reproducible.

See ADR-020 in [docs/DECISIONS.md](docs/DECISIONS.md).
