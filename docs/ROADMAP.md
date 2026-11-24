# Implementation Roadmap

This roadmap translates [PLAN.md](PLAN.md) into an ordered, testable build
sequence. The early single-source baseline steps are complete; the project is no
longer a POC and is now moving toward a feature-complete product. The remaining
phases introduce larger infrastructure only where the measured workload needs it.

## 0. Environment constraints (override the planning envelope)

The development environment has a hard data budget. These limits apply until
they are explicitly revised:

| Limit | Value | Enforcement |
|---|---|---|
| Total project data on disk | **1 GB absolute maximum** | `du -sh data testdata` in smoke checks; no dataset download may exceed the remaining budget |
| Local database | 50 MB default, 1000 MB absolute ceiling | retention pruning + size-based pruning after every ingest batch |
| Committed fixture data | ≤ 5 MB | small recorded JSON snapshots only, with attribution |
| Live history horizon (baseline) | 24 h, configurable | oldest positions deleted by retention job |
| External services | none | single SQLite file, no Docker dependency in the current deployment |
| Data sources | **Digitraffic only** | one adapter; other sources stay behind the adapter boundary |

The current build is not the eventual production architecture. SQLite replaces
Postgres/TimescaleDB/PostGIS and REST polling replaces MQTT **for this deployment**.
The core types, normalizer, and detector interfaces are written so they can be
reused unchanged when the production store and live connector arrive.

## 1. Build order

Build in this order. Each step has an exit gate; do not move on until it passes.
The reason for the order is dependency direction: bad normalization or storage
decisions are expensive to undo, while UI and detectors are cheap to add once
clean positions exist.

| # | Step | Build | Test before proceeding | Exit gate |
|---|---|---|---|---|
| 1 | Source contract spike | Record one Digitraffic `locations` response and one `vessels` response as fixtures. Document units, required headers, and retention semantics. | Contract test decodes the recorded fixture and asserts field shapes (lon/lat order, epoch-ms `timestampExternal`, second-of-minute `timestamp`). | We can decode the source without live network access. |
| 2 | Pure core | `core.Fix`, `core.Vessel`, geodesy, AIS sentinel normalization, dedupe key `(mmsi, event_ts)`. | Table-driven unit tests for coordinates, placeholder MMSIs, unavailable SOG/heading/ROT, out-of-order input, duplicate collapse. ≥ 90% coverage on `core`/normalizer. | No invalid fix reaches storage in tests. |
| 3 | Bounded store | SQLite schema for `position`, `vessel`, `ingest_state`; upsert, latest-fix query, track query, retention + size pruning. | Integration tests against a temp file DB: upsert idempotency, query correctness, pruning. A tiny-cap test asserts the file shrinks below the cap after inserts. | Repeated ingest is idempotent and DB stays under budget. |
| 4 | Ingest adapter + CLI | Digitraffic REST client (`Digitraffic-User`, gzip), `ingest` command for fixture or live polling, ingest state and error recording. | `httptest` fake source tests for request headers, decode, retry/backoff limits, and malformed payloads. Manual 10-minute live poll smoke. | 10 minutes of polling leaves < 1% rejected rows and a healthy `ingest_state`. |
| 5 | Read API | `/api/v1/health`, `/vessels`, `/vessels/{mmsi}`, `/vessels/{mmsi}/track`. JSON only in the baseline. | `httptest` handler tests seeded from the fixture: bbox filter, time filter, pagination limits, 404/400 paths, health fields. | API responses are deterministic from a fixture and bounded in size. |
| 6 | First detector + evidence | Teleport detector with versioned evidence: distance, dt, implied speed, outlier flag, caveats. | Synthetic unit tests: implausible jump flagged, single outlier downgraded, normal transit not flagged, axis-aligned jump downgraded, long gaps skipped. Fixture smoke checks the anomaly endpoint shape. | Every returned anomaly has non-empty evidence and a detector version. |
| 7 | Minimal UI | Vanilla HTML/CSS/JS: Baltic bbox map, vessel list, detail panel, track, time slider, anomaly list, attribution and coverage caveat. No build step, no CDN dependency. | Manual smoke with Playwright not yet required: load page, click vessel, scrub time, open evidence. Keyboard-reachable controls checked by hand. | A reviewer can reproduce a vessel track and an anomaly from the UI. |
| 8 | Baseline review | Volume measurement from the sample, updated ADRs, cleanup list. | `go test ./...`, `go vet ./...`, `make smoke`, `du -sh data testdata`. | Baseline demo passes with < 50 MB DB and no unexplained rejected rows. |

### Completed product increments

The first product increment stays on SQLite and one source while moving toward
the full product. It adds map pan/zoom, an offline shoreline layer, flagged-track
and flag-event overlays, selected-track indicators, click-to-select on tracks,
a detail panel above tabbed Vessels/Flagged lists (with a flagged-track count
badge), verbal ship types, flag emoji, WAL durability with a persistence test,
and browser-side view/session persistence. Its exit gate is the existing
`go test ./...`, `go vet ./...`, and `make smoke`, plus a manual check that a
synthetic flagged track renders on the map. Docker and Postgres are deliberately
not introduced in this increment.

A second increment stays on the same storage and source while improving
review ergonomics: clicking a selected track fits it in the map using
aspect-correct screen-to-viewBox geometry; the playhead has time and flag ticks;
the map has offline city labels and a filter menu; flagged tracks have distinct
pending/reviewed styling and a Mark reviewed action; and the database health
indicator is a bar. Review decisions live in browser `localStorage`, so a new
incident starts pending again without any server write. Storage limits are
supplied through CLI flags (size limit, unflagged retention, and a one-year
default for flagged history); no runtime settings or admin endpoints are
exposed. Tracks with a flag keep their positions until their flagged retention
expires. All of this is still offline, read-only from the API, and has no auth
layer.

A small follow-up restores the original ship marker size in wide map containers,
changes the default serve polling interval to one minute, logs
Digitraffic HTTP 429 responses (including `Retry-After`) to the server log, and
displays UI/log times in the local timezone with the zone labelled. Stored and
API timestamps remain UTC.

A further UI pass drops today's date from displayed timestamps, removes zone
labels from playhead ticks, shortens the stale-marker threshold from 10 minutes
to 5 minutes, compresses the header into one row with the health summary and
ⓘ popover, and
scrolls the sidebar to Vessel detail when a new track is selected.

The frontend is now a full Canvas2D + sprite renderer rather than an SVG map
with a temporary canvas gesture layer. The basemap canvas caches the grid,
shoreline and city labels; the feature canvas draws pre-rasterised vessel glyphs,
flagged tracks, incidents, the selected track and track points. Picking uses
projected spatial grids and screen-space segment tests. Ordinary clicks centre
on the clicked object without changing zoom; the explicit **Fit track** control
frames the whole track. The renderer was validated against the full local Baltic
dataset, including dense traffic and phone-sized viewports, before replacing the
old path. This is the current frontend baseline.

After step 8, continue with the production phases in [PLAN.md](PLAN.md) §9,
reordered as follows so risk decreases fastest:

1. **Production foundation** — replace SQLite with Postgres + TimescaleDB,
   keep the same core types; add migrations, read-only API role, Docker Compose.
   Test with testcontainers and run the same fixture golden tests.
2. **Live ingestion** — Digitraffic MQTT connector behind the existing source
   interface; keep REST polling only as fallback. Test reconnect/backoff with a
   fake broker and a 24-hour continuity soak.
3. **History and replay** — larger bounded archive, segmentation, resolution
   policy, timeline URL state. Test with a golden day and scrub-latency budget.
4. **Remaining detectors and triage UI** — add detectors one at a time, each
   with scenario fixtures, precision note, and evidence card before it appears
   in the UI. Suspected collision stays unconfirmed and review-first.
5. **Second source** — only after the adapter and data-quality rules are
   stable; DMA first for history, then evaluate HELCOM/AISStream. Compare
   coverage on the same fixture hour before enabling.
6. **Hardening** — load tests, backups, alerts, accessibility, and release
   checks from PLAN.md §5.

## 2. Testing policy for each layer

| Layer | Tool | Runs | Notes |
|---|---|---|---|
| Pure logic | `go test` | every change | No clock, network, filesystem, or DB. Table-driven tests with fixed times. |
| Store | `go test` + temp SQLite file | every change | Each test gets its own DB; no shared state. |
| Source adapter | `go test` + `httptest` | every change | Recorded fixture only; never call Digitraffic in CI. |
| API | `go test` + `httptest` | every change | Seed DB from fixture, assert status codes and JSON shape. |
| Detector | `go test` + synthetic tracks + fixture golden | every change | Positive, negative, boundary, and known false-positive trap per detector. |
| Smoke | `make smoke` | before demo | Starts the CLI with the fixture, curls health/API/UI, checks disk budget. |
| Live soak | manual | after ingest changes | 10–30 min of real polling; record rejected rows, lag, and DB growth. |

Rules:

- No test may require internet access. The live client is covered by a fake
  HTTP server; the real endpoint is a manual smoke.
- Fixtures are small and versioned. They include the source, capture time, and
  license/attribution string in a sidecar `README.md`.
- Time is injected or fixed in tests. The AIS second-of-minute field is never
  used as a full timestamp.
- Every anomaly test asserts the evidence payload, not just the boolean flag.
- The 1 GB cap is tested, not just documented: a test uses a tiny cap and
  verifies pruning reduces both row count and file size.

## 3. Completed baseline definition of done

- [x] `go test ./...` and `go vet ./...` pass without network access.
- [x] `make smoke` starts from a fixture and serves the UI and API.
- [x] One file DB is ≤ 50 MB by default and refuses caps over 1 GB.
- [x] UI shows stored vessels and their tracks; anomalies appear with numbers,
      detector version, and caveats whenever the detector has produced them
      (synthetic detector scenarios are covered by unit tests).
- [x] Attributions for Digitraffic/CC BY 4.0 and the coverage caveat are visible.
- [x] `docs/ROADMAP.md`, `README.md`, and `docs/DATA_SOURCES.md` reflect what was
      actually built and what was learned about the source.
