# Decision Record

This is the project's architecture decision record (ADR). It captures **what** we
chose, **why**, what we rejected, and what the choice costs us. It is the file the
request asked for: decisions and their reasoning live here.

## How to use this file

- Every non-trivial decision gets an entry. Copy the template at the end.
- Status is one of `Proposed`, `Accepted`, `Superseded by ADR-xxx`, `Rejected`.
- Never rewrite history: supersede an entry with a new one and link both.
- If a decision changes a threshold, schema, or dependency, update the relevant
  doc (`ARCHITECTURE.md`, `ANOMALY_DETECTION.md`, `TESTING.md`) in the same PR.
- Phase 0 findings can flip `Proposed` entries to `Accepted` or `Rejected`.

## Index

| ID | Decision | Status |
|---|---|---|
| 001 | Baltic-first regional scope, land-based open AIS | Accepted |
| 002 | Government open data first; crowdsourced stream optional | Accepted |
| 003 | Go backend | Accepted |
| 004 | PostgreSQL + TimescaleDB + PostGIS | Accepted |
| 005 | Two-tier storage with tiered retention | Accepted |
| 006 | Push ingest, at-least-once, idempotent writes | Accepted |
| 007 | Explainable rule-based detectors before ML | Accepted |
| 008 | Pure detector functions with versioned YAML config | Accepted |
| 009 | Group flags per vessel/window; score with noisy-OR | Accepted |
| 010 | Client-side playback clock over server-side windows | Accepted |
| 011 | Never fabricate positions in gaps | Accepted |
| 012 | MapLibre GL JS + deck.gl + OpenFreeMap | Accepted |
| 013 | React + TypeScript + Vite; Query + Zustand + URL state | Accepted |
| 014 | REST/OpenAPI + WebSocket; Arrow for bulk tracks | Accepted |
| 015 | Photos from Wikimedia Commons + licensed uploads only | Accepted |
| 016 | No accounts in MVP; anonymous, rate-limited review | Accepted |
| 017 | Test pyramid with scenario fixtures and golden day | Accepted |
| 018 | Single-VPS Docker Compose deployment | Accepted |
| 019 | OpenTelemetry + Prometheus/Grafana + Sentry | Accepted |
| 020 | Neutral language, evidence-first, human review | Accepted |
| 021 | UTC everywhere; event time vs receive time | Accepted |
| 022 | Modular monolith, pure core package, separate worker | Accepted |
| 023 | Coverage mask as the primary false-positive control | Accepted |
| 024 | Downsample for display, keep raw for analysis | Accepted |
| 025 | Ads-free, public read-only demo in v1 | Accepted |
| 026 | Suspected-collision detector, unconfirmed by design | Accepted |
| 027 | RAM traffic buffer with shutdown flush and incident sampling (POC) | Accepted |
| 028 | Canvas2D + sprite renderer for the map | Accepted |
| 029 | Retire `CORRELATED_POSITION_JUMPS`; `INTERFERENCE_ZONE` covers it | Accepted |

---

## ADR-001 — Baltic-first regional scope, land-based open AIS

**Status:** Accepted

**Context.** The request is "at least the Baltic Sea" from free sources. Global
and satellite AIS are expensive/hard to license. Free feeds differ by country.
Trying to be global on day one would force a scale and licensing strategy the
project cannot validate yet.

**Decision.** v1 targets the Baltic bounding box `52.5°N–66.5°N, 8.5°E–31.0°E` and
land-based open AIS. The map can display other areas, but only where data exists.
The product states coverage limits in the UI.

**Alternatives considered.**
- *Global terrestrial + satellite*: requires commercial contracts, 100× volume,
  different storage, and a much larger ops burden.
- *Single-country (Finland only)*: easiest, but too narrow for a Baltic product
  and for cross-border anomaly stories.
- *World map with sparse data*: misleading; users assume blank sea means no ships.

**Consequences.**
- Data-source adapters must remain pluggable for HELCOM or commercial feeds.
- The UI must communicate coverage per sub-region; this is a product feature, not
  an apology.
- Detector thresholds and sea-state assumptions are tuned for the Baltic.

---

## ADR-002 — Government open data first; crowdsourced stream optional

**Status:** Accepted

**Context.** Free AIS sources have very different licenses. Digitraffic is
explicitly CC BY 4.0. The Danish archive is free under PSI rules. AISStream is free
but its documentation does not clearly grant storage/redistribution rights, and it
offers no replay. HELCOM is the only true basin-wide source but is access-restricted.

**Decision.**
1. **Archive of record**: Digitraffic + Danish Maritime Authority. These are
   stored, replayed, and analyzed.
2. **HELCOM**: apply in Phase 0; adopt if access is granted.
3. **AISStream**: optional live-only gap-filler, behind a feature flag, never the
   archive, and disabled if terms cannot be confirmed in writing.
4. Every source gets an adapter with explicit license/attribution metadata.

**Alternatives considered.**
- *AISStream as primary*: simplest live path, unacceptable licensing/stability
  risk and no history.
- *AISHub*: requires operating a receiver and sharing a feed; 1 request/minute is
  too slow for a live map.
- *Commercial provider*: correct for an SLA but conflicts with "free sources" and
  the MVP budget.

**Consequences.**
- Coverage is uneven (Finland + Denmark strong, central Baltic partial).
- Two very different ingest paths (live MQTT, daily CSV archives) must be built.
- The source adapter boundary is non-negotiable; it is the escape hatch for both
  licensing and coverage.

---

## ADR-003 — Go backend

**Status:** Accepted

**Context.** The workload is: decode/normalize AIS, store time series + geometry,
run geospatial/statistical detectors, serve map/API traffic, and support fast
experimentation. The team is small. Throughput at Baltic scale is modest
(order 10²–10³ messages/s average, higher peaks), but the service must be cheap to
operate, easy to deploy, and predictable under bursty ingest. The product owner
chose Go for the backend.

**Decision.** Go 1.26+ with:

- `net/http` + `chi` for routing, `oapi-codegen` for the committed OpenAPI contract;
- `pgx/v5` + `sqlc` for PostgreSQL, `goose` for migrations;
- `koanf` + `go-playground/validator` for YAML/env config validation;
- `log/slog` for structured logs; `coder/websocket` for live updates;
- `go-redis/v9` for Redis Streams/cache; `paho.mqtt.golang` for Digitraffic MQTT;
- `orb`, `h3-go/v4`, and `gonum` for geodesy, coverage cells, and statistics;
- `parquet-go` for archive read/write; standard `archive/zip` and `encoding/csv`
  for DMA archives.

Production runtime contains **no Python service**. Offline research may use
DuckDB or Python notebooks against exported Parquet, but that is not a deployment
dependency.

**Alternatives considered.**
- *Python + FastAPI*: richest geospatial/scientific ecosystem and fastest detector
  iteration, but a larger runtime/ops footprint and the product owner selected Go.
  The cost of Go is that detector formulas, median filters, DBSCAN, and evidence
  assembly are implemented and property-tested directly instead of imported.
- *Node/TypeScript*: one language across the stack, but weaker numeric/geospatial
  libraries and less predictable CPU behaviour under batch analysis.
- *Rust*: best performance and memory control, highest development cost; premature
  for a regional MVP.

**Consequences.**
- Heavy spatial filtering stays in PostGIS; the Go layer owns pure geodesy and
  detector logic, not a general GIS engine.
- No scikit-learn dependency: DBSCAN for correlated jumps is a small, tested
  pure-Go function; suspected-collision candidates use H3 bucket neighbourhoods.
- The API compiles to one static binary, starts in milliseconds, and can run with a
  small memory limit; the worker uses bounded goroutines rather than a process pool.
- Numeric edge cases (NaN, sentinel values, angle wrapping) need explicit Go tests;
  the property-based suite is not optional.
- If ML becomes core, add a separate research/batch service behind the same data
  contract rather than replacing the API.

---

## ADR-004 — PostgreSQL + TimescaleDB + PostGIS

**Status:** Accepted

**Context.** We need time-series scans by vessel and time, geospatial viewport
queries, relational metadata, review state, and transactions. A single small team
must operate it.

**Decision.** PostgreSQL 17 with TimescaleDB and PostGIS. One primary database.

- `position` is a hypertable, 1-day chunks, space-partitioned by `mmsi`.
- Compression after 7 days (`segmentby=mmsi`, `orderby=ts DESC`).
- Continuous aggregates for 1 min and 15 min tracks.
- PostGIS geometry + GiST for bbox/geometry queries.
- Parquet in object storage for raw archives and offline experiments.

**Alternatives considered.**
- *ClickHouse*: far faster at huge scans and compression, but weaker transactions,
  point updates, and no PostGIS. Better as a future scaling step for global data.
- *InfluxDB*: good time series, poor relational/geospatial fit, extra system.
- *DuckDB + Parquet only*: excellent for batch research, unsuitable for concurrent
  map serving and review writes.
- *Elasticsearch*: good geo/search, expensive and operationally heavy for this size.

**Consequences.**
- TimescaleDB adds an extension and some license nuance (community features are
  free; some features are source-available). Plain PostgreSQL partitioning is the
  fallback if that becomes a problem.
- We must tune indexes and use aggregates; a naive `SELECT *` over a month will
  still be slow.
- Migration to ClickHouse remains possible by keeping the API's query layer
  isolated.

---

## ADR-005 — Two-tier storage with tiered retention

**Status:** Accepted

**Context.** Re-running detectors with new thresholds requires the original
observations. Serving every raw fix forever is expensive and unnecessary.

**Decision.**
- **Raw/derived serving tier in Postgres**: `position` keeps full-resolution fixes
  for 90 days (configurable), compressed after 7 days.
- **Aggregates**: 1 min for 1 year, 15 min for 3 years.
- **Archive tier**: daily Parquet of normalized fixes in S3-compatible storage,
  immutable, kept while licenses allow.
- **Debug tier**: optional raw payload sample for 7 days (off by default).
- Anomalies, review decisions, and detector configs are kept indefinitely (they
  are small and are the product's memory).

**Alternatives considered.**
- *Keep everything in Postgres forever*: simple, but storage and vacuum cost grow
  without bound.
- *Only aggregates*: fast but destroys the ability to re-run detectors or inspect
  the exact second of an event.
- *Only object storage*: cheap, but interactive replay needs a database.

**Consequences.**
- A re-analysis job spans Postgres (recent) and Parquet (old); the batch layer must
  abstract both.
- Retention policy is configuration, not hard-coded, and is shown in the About data
  panel.
- Deletion jobs need tests and monitoring; silent data loss is a real risk.

---

## ADR-006 — Push ingest, at-least-once, idempotent writes

**Status:** Accepted

**Context.** MQTT/WebSocket feeds can reconnect, duplicate, and reorder. AIS itself
produces duplicates when multiple receivers hear the same transmission.

**Decision.**
- Prefer push (MQTT for Digitraffic, WebSocket for AISStream) over polling.
- Buffer in bounded Go channels; batch `COPY` into a staging table.
- At-least-once delivery; idempotency via a natural key and merge step.
- Dedupe key: `(mmsi, event_ts)` after cleaning; keep `received_at` and source.
- Reject invalid rows to a dead-letter table with a reason; never silently drop.
- Per-source cursor and manifest for backfills; every step resumable.

**Alternatives considered.**
- *Exactly-once*: not achievable end-to-end with these feeds; complexity not worth it.
- *Kafka/NATS JetStream*: durable and replayable, but overkill for one region and
  one consumer group. Redis Streams is enough initially.

**Consequences.**
- Storage must tolerate duplicates; unique constraints and merge logic are tested.
- A dead-letter queue and metrics are required, not optional.
- Backfill and live ingest can race; the merge is the single source of truth.

---

## ADR-007 — Explainable rule-based detectors before ML

**Status:** Accepted

**Context.** The user wants specific behaviours flagged (teleport, dark gap with
projection deviation, sharp speed change, sideslip). These are physically definable.
ML route-deviation models need labelled data, are harder to explain, and drift.

**Decision.** v1 uses deterministic, physically motivated rules with explicit
thresholds and evidence. ML is deferred until there is a labelled dataset and the
rules baseline is stable. Clustering across vessels is used to raise confidence for
GNSS-interference-like events, not to replace per-vessel rules.

**Alternatives considered.**
- *Unsupervised anomaly detection (autoencoders, isolation forest)*: attractive for
  "unknown unknowns", but produces unexplainable flags and needs tuning per region.
- *Supervised spoofing classifier*: no reliable Baltic labels at launch.
- *Commercial anomaly API*: cost and opacity; defeats the learning goal.

**Consequences.**
- Thresholds are the product. They must be versioned, calibrated, and documented.
- We will miss novel anomaly types until a new rule or model is added.
- The evidence schema and UI are first-class, not an afterthought.

---

## ADR-008 — Pure detector functions with versioned YAML config

**Status:** Accepted

**Context.** Detectors are the core logic and the most likely thing to change.
They must be unit-testable without a database, and results must be reproducible.

**Decision.**
- A detector is a pure function: `Evaluate(ctx Context) []Detection`.
- Context contains a cleaned, ordered track (fixes + static identity + segments),
  a coverage view, port/land masks, and a validated config struct.
- No I/O, no clock, no randomness inside detectors.
- Thresholds live in YAML, validated by `koanf` + `go-playground/validator`, with a
  `version` string.
- Every anomaly records `detector` + `detector_version` + config hash.
- Detectors can be re-run over history and compared side by side.

**Alternatives considered.**
- *DB-backed detectors*: easier to write initially, impossible to test in isolation
  and painful to reproduce.
- *Hard-coded thresholds*: fast, but every tuning change becomes a code deploy and
  historical results become incomparable.

**Consequences.**
- We need a small context builder and fixtures; that is extra plumbing.
- Some cross-vessel detectors (correlated jumps, suspected collision) need a second
  stage over many per-vessel results; the interface supports this by separating
  stage 1 and stage 2.
- Config changes require re-running the batch job to update results; the version
  field prevents mixing old and new results.

---

## ADR-009 — Group flags per vessel/window; score with noisy-OR

**Status:** Accepted

**Context.** One vessel can trigger several detectors in a day. A list of raw events
would repeat the same ship and bury the strongest case. The user asked for a list of
suspicious **tracks** with the reasons highlighted.

**Decision.**
- Store atomic `anomaly` events.
- The suspicious list groups events by `(mmsi, selected time window)` and returns one
  row per vessel (with an optional "expand events" view).
- Pair events with `related_mmsi` appear on both vessels but count once in the
  aggregate; the row shows the other vessel as context.
- Score = `1 - Π(1 - severity_i × confidence_i × weight_i)`, then a bonus of
  0.03 per extra distinct detector family, capped at +0.10, with the total
  capped at 0.99.
- Severity is derived from threshold exceedance; confidence from evidence quality
  (fix count, position accuracy, source diversity, coverage, corroboration).
- Sort by score, then recency. Show up to three reason chips plus "+N".

**Alternatives considered.**
- *One row per event*: noisy, duplicates vessels, worse triage.
- *Simple max severity*: loses the "several independent signals" effect.
- *Learned ranking*: no labels yet.

**Consequences.**
- Noisy-OR assumes rough independence; correlated detectors (sideslip and
  reported-vs-actual motion) can double-count. The scoring doc defines which
  detectors are mutually exclusive for this reason.
- Window choice changes grouping; the UI must show the window clearly and keep it
  in the URL.
- Score is a triage aid, not a probability of wrongdoing; the UI says so.

---

## ADR-010 — Client-side playback clock over server-side windows

**Status:** Accepted

**Context.** Replay must feel immediate on scrub, work at 3600×, and support
shareable URLs. Server-rendered frames would add latency and load.

**Decision.**
- The server returns compact tracks for a bounded time window (plus aggregates).
- The browser owns the clock: monotonic time × speed, pause/seek locally.
- The client prefetches 2 windows ahead and renders from a buffer.
- If data is missing, the UI shows a buffering hint rather than freezing the clock.
- Seeking outside the buffer triggers a new fetch; coarse preview first, refine after.
- Resolution is chosen server-side by window length and zoom.

**Alternatives considered.**
- *Server-side frame rendering*: simple consistency, high latency and bandwidth.
- *Server-side WebSocket choreography*: complex reconnection/seek semantics.
- *Pre-rendered video*: not interactive, not queryable.

**Consequences.**
- Playback correctness lives in client tests (clock, seek, speed, boundaries).
- Network stalls are visible; the clock must not jump.
- Very long ranges rely on aggregates; the UI must state the resolution.

---

## ADR-011 — Never fabricate positions in gaps

**Status:** Accepted

**Context.** Smooth animation is tempting: interpolate across a 6-hour gap and the
ship "moves" continuously. That is fiction and would mislead an investigator.

**Decision.**
- Interpolate only between fixes closer than the configured maximum gap (default
  10 min) and only when implied speed is plausible.
- Across a larger gap, render the last known position with a stale indicator, and
  start a new trail segment at the next fix; do not connect them.
- "Show projected position" is an explicit, off-by-default toggle that draws a
  dashed dead-reckoned line labelled "projected, not observed".
- The vessel panel and evidence cards always separate observed from projected.

**Alternatives considered.**
- *Always interpolate*: visually smooth, factually wrong.
- *Never interpolate*: jerky at 2 s reporting intervals; unnecessary.
- *Hide gaps*: conceals the most important investigative signal.

**Consequences.**
- The map looks "broken" during gaps, which is the honest representation.
- Playback needs segment-aware data, not one polyline per vessel.
- Tests must assert that no synthetic point is emitted across a gap.

---

## ADR-012 — MapLibre GL JS + deck.gl + OpenFreeMap

**Status:** Accepted

**Context.** We need a basemap without a mandatory API key, GPU rendering for
thousands of animated tracks, time-aware trails, and no vendor lock-in.

**Decision.**
- MapLibre GL JS for the basemap, camera, labels, and attribution.
- deck.gl (via `@deck.gl/mapbox` overlay) for vessel icons, trails, heatmaps,
  anomaly markers, and time animation (`TripsLayer`-style trails).
- OpenFreeMap public tiles for the MVP; self-hosted Protomaps/OpenMapTiles as the
  reliability and licensing fallback.
- Optional OpenSeaMap seamark overlay for maritime context.

**Alternatives considered.**
- *Google Maps*: excellent UX, but cost, key management, and closed data model.
- *Mapbox GL JS*: mature, but proprietary license and usage-based pricing.
- *Leaflet*: simple, but weak for 100k animated points and GPU effects.
- *Cesium/3D globe*: impressive but unnecessary for a 2D operational map, heavier.
- *kepler.gl*: great prototype, hard to customize into a product UI.

**Consequences.**
- We own layer styling and legend; more work than a turnkey map.
- OpenFreeMap has no SLA; self-hosting must be tested before launch.
- deck.gl + MapLibre integration needs care with camera sync and picking.

---

## ADR-013 — React + TypeScript + Vite; Query + Zustand + URL state

**Status:** Accepted

**Context.** The app is a data-heavy SPA: map, table, filters, timeline, detail
panel. Server state and high-frequency playback state have different needs.

**Decision.**
- React 19 + TypeScript (strict) + Vite.
- TanStack Query for server state: caching, prefetch, cancellation, retries.
- Zustand for ephemeral playback/filter UI state and imperative map interactions.
- URL search params (typed via a small schema) for shareable state: time, range,
  speed, viewport, selected MMSI, filters.
- Tailwind CSS + shadcn/ui (Radix) for accessible primitives.
- uPlot for telemetry charts; TanStack Table + Virtual for the results list.

**Alternatives considered.**
- *Next.js*: SSR is not needed for an authenticated-style data app; adds complexity.
- *Redux Toolkit*: capable, but heavier than needed; Query + Zustand cover both
  state categories with less ceremony.
- *Svelte/Vue*: excellent, but the deck.gl/MapLibre/React ecosystem and hiring pool
  favor React.

**Consequences.**
- Two state systems require a clear rule: server data never goes into Zustand.
- URL state must be validated and migrated when filters change.
- High-frequency clock updates must be isolated (Zustand selectors, refs) to avoid
  re-rendering the whole tree.

---

## ADR-014 — REST/OpenAPI + WebSocket; Arrow for bulk tracks

**Status:** Accepted

**Context.** Map queries are cacheable and parametric; live updates are push; large
track payloads are columnar. One protocol will not fit all three well.

**Decision.**
- REST under `/api/v1`, documented with OpenAPI, examples in the spec.
- GeoJSON for single tracks and small collections; columnar JSON for medium
  payloads; Arrow IPC stream when a response exceeds ~20k points.
- WebSocket `/api/v1/live` for live positions, viewport-subscribed and thinned.
- Cursor pagination for anomalies; time-bounded queries elsewhere.
- ETag/Cache-Control for immutable historical windows; gzip/brotli everywhere.
- No GraphQL and no gRPC in v1: GraphQL complicates caching and map query tuning;
  gRPC is awkward in browsers and unnecessary at this scale.

**Alternatives considered.**
- *GraphQL*: flexible clients, but N+1 risk, harder caching, more server work.
- *tRPC*: great for a TypeScript monorepo, but ties clients to the backend and is
  less friendly to external/API consumers.
- *MVT for everything*: efficient for density, but lossy for per-vessel evidence.

**Consequences.**
- Two encodings (JSON/Arrow) need contract tests and client branching.
- Versioning is explicit; breaking changes require `/api/v2`.
- WebSocket reconnect and backpressure are client responsibilities with a clear
  fallback to REST snapshots.

---

## ADR-015 — Photos from Wikimedia Commons + licensed uploads only

**Status:** Accepted

**Context.** Users expect a ship photo. Most ship-photo sites (MarineTraffic,
VesselFinder, ShipSpotting) host copyrighted images and forbid scraping. Hotlinking
is both fragile and legally risky.

**Decision.**
- Lookup order: curated local photo → Wikimedia Commons by IMO → Commons by name
  with an unambiguous match → generated silhouette.
- Store source URL, author, license, license URL, attribution, fetch date, match
  confidence, and reviewer.
- Download and re-host derivatives (EXIF stripped, 320/800/1600 WebP/AVIF); never
  hotlink.
- Allow manual upload only with an explicit license attestation and reviewer.
- Provide a takedown contact and a one-click remove action.
- Optional commercial provider adapter only if a license is purchased.

**Alternatives considered.**
- *Scrape MarineTraffic/VesselFinder*: copyright violation, brittle.
- *Hotlink Commons*: allowed in some cases, but slow, fragile, and hard to resize;
  re-hosting with attribution is safer.
- *No photos*: misses a requested feature; a silhouette is a poor substitute when a
  licensed photo exists.

**Consequences.**
- Coverage will be incomplete, especially for small or new vessels.
- Matching by name alone is error-prone; require IMO or manual confirmation.
- Image storage/CDN and license metadata become part of the data model.

---

## ADR-016 — No accounts in MVP; anonymous, rate-limited review

**Status:** Accepted

**Context.** The core value is public AIS analysis. Accounts add auth, GDPR, abuse,
and UI work before the product is validated. But detector tuning needs feedback.

**Decision.**
- Public read-only access; no login required.
- Review actions are allowed with an anonymous, signed client id stored locally,
  plus IP rate limits and a simple proof-of-work/captcha if abused.
- Decisions store client id (pseudonymous), timestamp, reason, detector version.
- Accounts/OIDC are a later feature for saved views, teams, and audit trails.

**Alternatives considered.**
- *Mandatory login*: better abuse control, high friction for a public demo.
- *No feedback at all*: simplest, but loses the calibration signal.
- *Third-party comments*: privacy and moderation burden.

**Consequences.**
- Anonymous feedback is noisy and can be gamed; aggregate trends, not individual
  votes, drive tuning.
- A public write endpoint needs CSRF/rate-limit/abuse tests from day one.
- If the app becomes operational, migrate decisions to real users with an audit log.

---

## ADR-017 — Test pyramid with scenario fixtures and golden day

**Status:** Accepted

**Context.** The request requires unit tests. Beyond that, detectors are easy to
break silently, and playback bugs are hard to see in code review.

**Decision.**
- Unit tests for decoding, geodesy, cleaning, segmentation, scoring, and every
  detector; property-based tests for invariants.
- Table-driven synthetic scenarios (YAML) for each detector: positive, negative,
  boundary, and known false-positive traps.
- A "golden day" of real, licensed, downsampled data with a snapshot of detector
  counts and API responses, reviewed when thresholds change.
- Integration tests with real Postgres/Timescale/PostGIS via testcontainers.
- Contract tests against the committed OpenAPI schema (Go `kin-openapi`; optional
  `schemathesis` fuzzing as an external CI job).
- Frontend unit tests for the playback clock, filters, and formatting; Playwright
  E2E for replay and triage flows; axe-core accessibility checks.
- Load tests with k6; detector benchmarks on 1M+ rows.

**Alternatives considered.**
- *Only E2E*: slow, flaky, poor failure localization.
- *Only unit*: misses schema, migration, and integration bugs.
- *Mock the database*: hides the exact bugs (indexes, types, time zones) that hurt.

**Consequences.**
- CI needs service containers; builds are slower but trustworthy.
- Golden-day snapshots must be updated deliberately, with a diff review.
- Fixtures must be license-clean; large real datasets stay out of git.

See [TESTING.md](TESTING.md) for the detailed matrix.

---

## ADR-018 — Single-VPS Docker Compose deployment

**Status:** Accepted

**Context.** MVP scale is one region, a few thousand vessels, tens of concurrent
users, and a modest budget. Kubernetes would be undiluted ops overhead.

**Decision.**
- **Recommended production**: one VPS (8 vCPU / 32 GB RAM / 1 TB NVMe) running
  Docker Compose: Caddy, web, API, worker, Postgres+Timescale, Redis, optional
  MinIO. Add 2–4 TB of external object storage for Parquet, photos, and backups.
- **Minimum viable host**: 4 vCPU / 16 GB RAM / 500 GB NVMe for FI+DK feeds,
  90 days of raw data, and low concurrency. It is a budget floor, not the target.
- **Local development**: 4 vCPU / 8 GB RAM / 80 GB free disk.
- **Scale-up trigger**: > 60M messages/day, > 500M rows scanned per analytics
  query, or sustained API/WS pressure. Move PostgreSQL to 16 vCPU / 64 GB and the
  worker to a separate 8 vCPU / 16–32 GB host before adding ClickHouse.
- Images built in CI and pulled by tag; migrations run as a one-shot job.
- Object storage/backups external (Hetzner Storage Box, Backblaze B2, or S3).
- Horizontal scaling path: managed Postgres, separate worker host, CDN for images
  and tiles; the API is stateless except for WS fan-out via Redis.

**Sizing model.** Assumes 20–60M AIS messages/day and 90 days of raw positions;
Phase 0 replaces this with measured volume.

| Resource | Estimate | Main driver |
|---|---|---|
| RAM | 16 GB minimum; 32 GB recommended | PostgreSQL shared buffers + OS page cache + Redis + worker |
| Hot storage | 150–500 GB for 90 days; 1 TB NVMe budget | messages/day × row width × indexes; Timescale compression after 7 days |
| Archive | 0.3–1 TB/year in object storage | Parquet of normalized fixes; DMA ZIPs and backups add more |
| CPU | 4 vCPU floor; 8 vCPU recommended | peak ingest, PostgreSQL writes, compression, nightly detector batch |
| Go API | 100–300 MB RSS per instance | connections, query buffers, WS fan-out |
| Go worker | 0.5–2 GB RSS per concurrent detector job | per-vessel windows and cross-vessel pair scan |

These are planning envelopes, not guarantees. See
[ARCHITECTURE.md](ARCHITECTURE.md) §9.1 for the formula and headroom rules.

**Alternatives considered.**
- *Kubernetes*: resilient and scalable, but a full-time ops cost for one region.
- *Serverless*: poor fit for long-lived WebSockets, background jobs, and a
  stateful Timescale instance.
- *Managed everything*: convenient, but costs more than the MVP budget and reduces
  control over Postgres extensions.

**Consequences.**
- Single point of failure; acceptable for a demo, documented in the runbook.
- Vertical scaling has a ceiling; the ClickHouse/global path is the exit.
- Backups and restore drills are mandatory, not optional.

---

## ADR-019 — OpenTelemetry + Prometheus/Grafana + Sentry

**Status:** Accepted

**Context.** Silent ingest failure is the worst failure mode: the map looks fine but
is empty/stale. Detector regressions are also invisible without metrics.

**Decision.**
- OpenTelemetry traces for API and jobs; Prometheus metrics via `/metrics`.
- Grafana dashboards: ingest rate/lag, duplicates, rejects, DB size, query p95,
  WS clients, detector runtime, flags by detector/severity.
- Sentry for exceptions (backend + frontend), with PII scrubbing.
- Structured JSON logs with request/job ids; no coordinates in logs unless debug.
- Alerts: source silent > 5 min, lag > 10 min, detector job failure, disk > 80%,
  error rate > 1%, backup failure.

**Alternatives considered.**
- *Logs only*: cheap, but slow to diagnose and impossible to alert on trends.
- *Hosted APM*: nice, but cost and data residency; OTel keeps options open.

**Consequences.**
- Instrumentation is part of DoD for every feature.
- Dashboards and alerts need ownership; stale alerts get ignored.
- Cardinaity must be controlled (no MMSI as a metric label).

---

## ADR-020 — Neutral language, evidence-first, human review

**Status:** Accepted

**Context.** AIS anomalies have many causes: receiver errors, multipath, MMSI reuse,
sensor faults, GNSS interference affecting many vessels, and deliberate spoofing.
Calling a vessel "illegal" or "spoofing" from AIS alone is unsound and potentially
defamatory.

**Decision.**
- UI says "flagged for review", "anomaly", "not observed", "possible".
- A collision flag says "Suspected collision (unconfirmed)"; AIS proximity and
  kinematics are evidence of a possible event, not proof of contact.
- Every flag shows confidence, data-quality caveats, and detector version.
- No automated reporting to authorities; no public accusation feeds.
- Human review records confirmation/dismissal with a reason.
- A visible disclaimer and a contact/takedown path.
- Detector docs state known false-positive causes and limits.

**Alternatives considered.**
- *Sensational labels*: better clicks, unacceptable harm and legal risk.
- *Hide uncertainty*: simpler UI, misleading.
- *Only aggregate statistics*: safe, but fails the user's triage need.

**Consequences.**
- The UI is more verbose; education is required.
- We must maintain a false-positive taxonomy and tune against it.
- Journalists can still misuse the data; the disclaimer and evidence trail are the
  mitigation, not a guarantee.

---

## ADR-021 — UTC everywhere; event time vs receive time

**Status:** Accepted; display rule amended for the current UI

**Context.** AIS timestamps are UTC seconds with no date, receiver clocks drift, and
messages arrive out of order. Mixing local time and receive time creates subtle,
serious bugs in replay and gap detection.

**Decision.**
- Store all timestamps as `timestamptz` in UTC (or epoch ms in APIs).
- Keep `event_ts` (AIS-reported, date-resolved) and `received_at` (ingestor) separate.
- Use `event_ts` for tracks and detectors; use `received_at` for lag and ordering
  tie-breaks.
- Resolve the AIS second-of-day against the receiver date; reject implausible dates.
- Store and exchange timestamps in UTC; never parse dates with the server's
  local timezone.
- Display times in the viewer's local timezone, labelled with its abbreviation
  and offset. The POC UI does this in the browser and still sends UTC RFC 3339
  timestamps to the API. Today's date is omitted as redundant, and the compact
  playhead ticks show only the local clock time.

**Alternatives considered.**
- *Local time storage*: convenient for one country, wrong for a basin-wide product.
- *Receive time only*: hides transponder clock errors and breaks replay fidelity.
- *Naive timestamps*: invites DST bugs; rejected.

**Consequences.**
- The API and UI must be explicit about which time is shown.
- Tests must include DST boundaries, leap day, out-of-order arrivals, and clock skew.
- Gap duration uses `event_ts`, but "data freshness" uses `received_at`.

---

## ADR-022 — Modular monolith, pure core package, separate worker

**Status:** Accepted

**Context.** Microservices would multiply deployment and testing cost for a small
team. But coupling detectors to the web framework or database would make them hard
to test and reuse.

**Decision.**
- One Go module with clear packages:
  `internal/core` (pure: models, geo, cleaning, identity), `internal/detectors`
  (pure), `internal/ingest`, `internal/store`, `internal/api`, `internal/jobs`.
- Two commands from one image: `ais-scope-api` and `ais-scope-worker`.
- The pure packages must not import `net/http`, `pgx`, Redis, or source adapters.
- Frontend is a separate app with its own build.

**Alternatives considered.**
- *Microservices*: independent scaling, much higher operational cost.
- *Single giant module*: fastest start, worst testability and coupling.
- *Shared TypeScript everywhere*: see ADR-003 (Go was selected for the backend).

**Consequences.**
- Import boundaries must be enforced (lint rule or architecture test).
- The worker can scale independently of the API.
- Extraction to services later is straightforward if the boundaries hold.

---

## ADR-023 — Coverage mask as the primary false-positive control

**Status:** Accepted

**Context.** "AIS gap" is the most requested and most misleading signal: most gaps
are simply areas with no receiver. Blaming vessels for coverage holes would destroy
trust immediately.

**Decision.**
- Build a coverage mask from historical observations: H3 resolution-7 grid cell
  (≈ 5 km²) × hour bucket → fix count and distinct vessels.
- A cell/hour is "covered" if it exceeds a configurable density threshold and is
  near a contributing receiver region.
- For each gap, sample the great-circle path and endpoints; if coverage is below
  threshold, mark the gap as coverage-explained and suppress/downgrade it.
- Combine with port/anchorage polygons and distance-to-shore.
- Recompute weekly; store the mask version with each anomaly.
- Show coverage in the UI (debug layer and an "expected coverage" note in evidence).

**Alternatives considered.**
- *No mask, lower thresholds*: misses real gaps or floods false positives.
- *Static receiver list*: brittle and incomplete; coverage varies by day/season.
- *Only distance-to-shore*: crude; busy offshore lanes can be well covered.

**Consequences.**
- The mask builder is a real subsystem with its own tests and schedule.
- Sparse sources mean some real dark gaps are suppressed; recall is traded for
  precision, deliberately.
- The mask itself must be explained in the UI so users understand suppression.

---

## ADR-024 — Downsample for display, keep raw for analysis

**Status:** Accepted

**Context.** A 30-day view with full-resolution fixes is hundreds of millions of
points. Browsers cannot render it, and the network cannot carry it.

**Decision.**
- Server-side resolution policy by window length and zoom:
  ≤ 2 h/raw, ≤ 24 h/10 s, ≤ 7 d/1 min, > 7 d/15 min + density heatmap.
- Keep segment boundaries and gap markers during downsampling; never bridge a gap.
- Per-vessel drilldown can request raw fixes (capped ~50k points).
- Use `ST_SimplifyPreserveTopology` for polylines; time-bucket `last()` for
  positions; Arrow for large payloads.
- The API returns `resolution_s` so the UI can state what is shown.

**Alternatives considered.**
- *Client-side downsampling*: too much data to download first.
- *Fixed 1-minute resolution everywhere*: hides short teleports, the key signal.
- *MVT only*: efficient for density, but lossy for evidence and per-vessel tracks.

**Consequences.**
- A short anomaly may be invisible at a wide zoom; clicking the flag must fetch
  full resolution for that vessel/window.
- Resolution policy is part of the API contract and is tested.
- Aggregates must be recomputed/refreshed reliably.

---

## ADR-025 — Ads-free, public read-only demo in v1

**Status:** Accepted

**Context.** Monetization and accounts would distract from validating the core
experience. Public AIS data also raises ethical questions about surveillance.

**Decision.**
- No ads, no tracking pixels, no resale of data in v1.
- Public read-only demo; anonymous review only.
- Donation/notice page rather than a paywall.
- Attribution and data-source list are prominent.
- Revisit monetization only after usage and legal review.

**Alternatives considered.**
- *Freemium with accounts*: revenue potential, but auth/abuse/billing work now.
- *Internal-only tool*: easier legally, but misses the public-interest value.
- *Ad-supported*: conflicts with a privacy-respecting analytics tool.

**Consequences.**
- Hosting costs are borne by the maintainer/donors in v1.
- Rate limits protect the service without monetization.
- A future commercial tier must respect the upstream licenses.

---

## ADR-026 — Suspected-collision detector, unconfirmed by design

**Status:** Accepted

**Context.** The request adds "suspected collision" as a reason to flag a track.
AIS can show two vessels converging, one losing speed abruptly, or a track ending
near another vessel, but it cannot prove physical contact. Collisions are rare,
consequences are serious, and a wrong public label is harmful. The detector
therefore has to be high-signal, cross-vessel, and explicitly unconfirmed.

**Decision.**
- Add a cross-vessel detector `suspected_collision` with code
  `SUSPECTED_COLLISION`.
- A pair is a candidate only when both tracks are clean, at least 500 m from a
  port or anchorage, no more than 120 minutes older than the snapshot, and have a
  closest point of approach (CPA) ≤ 100 m at a common projected time. At least
  one vessel must have a median SOG ≥ 3 kn in the last three fixes before CPA;
  a majority at-anchor/moored/aground status suppresses the pair.
- Require a kinematic discontinuity on at least one vessel: ≥ 2 kn speed change
  within 3 minutes (including ≥ 70% loss), ≥ 30° course change, or ≥ 30° sideslip
  change. Deceleration beyond type limits and a track ending near the other
  vessel with confirmed coverage corroborate but do not trigger on their own.
- Emit one pair event with `mmsi` and `related_mmsi`; the list surfaces it on both
  vessels without duplicating the event. The lower MMSI is stored as primary so the
  pair is symmetric and idempotent. Evidence includes CPA and both projected
  positions at that instant, closing speed, pre/post SOG, deceleration, course
  change, track termination, port distance, and coverage.
- Severity is elevated by construction (0.60–0.95), but confidence is capped at 0.90
  and the UI label is always "Suspected collision (unconfirmed)".
- Never call it a collision in the primary label, never auto-report it, and never
  infer injury, cargo, or intent.
- Suppress or heavily downgrade berthing, locks, anchorages, tug/pilot operations,
  and known close-quarters traffic. Every suppression is recorded in the evidence.

**Alternatives considered.**
- *Skip collision detection*: safest, but misses a specifically requested and
  genuinely useful triage signal.
- *Use only a distance threshold*: flags ferries, tugs, races, and moored pairs;
  unusable precision.
- *Use only per-vessel speed drop*: catches every engine failure and berthing;
  lacks the pair context that makes collision plausible.
- *Claim confirmed collisions*: unsupported by AIS and defamatory in the false
  positives.

**Consequences.**
- The anomaly schema needs `related_mmsi` and the API must surface pair events on
  both vessels.
- Collision precision will be lower than teleport/gap precision; every event is
  review-first and should be described as a possible close-quarters event.
- The detector cannot see a collision involving a vessel with no AIS, or one that
  is outside coverage. The UI must state that absence of a flag is not evidence of
  safety.
- Pair scanning is O(candidate pairs) per window; use a spatial grid/H3 bucket to
  avoid all-pairs comparison at basin scale.

---

## ADR-027 — RAM traffic buffer with shutdown flush and incident sampling (POC)

**Status:** Accepted

**Context.** The POC was persisting every polled position immediately, so a busy
minute-by-minute feed filled SQLite with routine traffic while the UI still
showed the same positions. Reviewers care about the newest position of every
track and about flagged segments, not about a dense archive of unremarkable fixes.
The request sets a 100 MB default traffic budget and distinct disk rules for
normal and flagged data.

**Decision.** Normal traffic lives in a bounded RAM buffer (default 100 MiB) and
is sampled to one stored fix per ten minutes per track; the newest fix is always
retained for the read API. On a graceful shutdown, and after one-shot ingest, the
buffer is flushed to SQLite and reloaded on the next start. A flag is persisted
immediately together with the preceding RAM history of that track. One incident
is one kind of suspicious behaviour: a first flag and a different kind of flag
are saved immediately, while repeated flags of the same kind and clean fixes on
an incident track are stored at five-minute resolution. Only a stored clean fix
ends the incident, so a brief clean gap does not split a jamming event. The map
draws every saved anomalous position while the review list shows one row per
incident.

**Alternatives considered.**
- *Persist everything, prune aggressively*: simplest, but loses the newest
  positions the UI needs and makes incidents hard to reconstruct.
- *Drop normal traffic entirely*: cheapest, but a first flag would have no track
  context and a restart would lose the visible live picture.
- *Five-minute sampling for every track*: uniform, but discards far more normal
  detail than needed and makes flag context coarse.

**Consequences.**
- The RAM budget is approximate (sized from fix payloads); the disk cap defaults
  to 100 MiB so a full flush fits.
- A hard kill (SIGKILL) loses everything still in RAM. Graceful `SIGTERM`/`Ctrl+C`
  and the one-shot `ingest` command flush explicitly.
- Incident IDs are persisted with flags, so grouping is stable across restarts;
  legacy rows without an ID are treated as single-fixing incidents until flushed.

---

## ADR-028 — Canvas2D + sprite renderer for the map

**Status:** Accepted

**Date:** 2026-11-24

**Context.** The map started as SVG layers with a temporary canvas stand-in used
only during pan/pinch. At full Baltic load the browser has roughly 950 visible
vessels, 96 flagged tracks with about 25,000 stored points, and hundreds of
incident markers. SVG style recalculation and DOM hit targets made dense traffic
hard to read, and mixed SVG/canvas geometry made clicks zoom and recenter in ways
that felt arbitrary. The server target is a low-power ARM device sharing hardware
with other services, so the browser must do its own culling without adding new
server endpoints or heavyweight queries. Mobile touch input must work at the same
data volume as desktop.

**Decision.** One `MapRenderer` owns all map pixels using two Canvas2D layers:
a basemap canvas for the grid, shoreline, inland water and place labels, and a
feature canvas for vessels, flag tracks, incidents, the selected track and track
points. Vessel
glyphs are pre-rasterised into a heading/type sprite atlas; each frame is mostly
`drawImage` calls rather than per-ship paths or DOM nodes. The renderer rebuilds
a scene from application state and uses projected-coordinate spatial grids plus
screen-space segment tests for picking. Culling, dash clipping and point
decimation happen in screen space. Camera gestures only change the view; clicking
a feature centres it at the current zoom, while an explicit **Fit track** button
changes zoom. No gesture-only stand-in or SVG map layer remains.

**Alternatives considered.**
- *Keep SVG and improve culling*: cheaper to patch, but thousands of transform
  updates and DOM hit targets still compete with the low-power backend and
  mobile browser, and the two coordinate systems kept focus behaviour confusing.
- *WebGL*: faster for very large point clouds, but overkill for roughly a
  thousand visible vessels and a bounded number of tracks. It would add shader
  and context-loss complexity without a measured need at Baltic scale.
- *Server-side raster tiles*: moves work off the client but needs new endpoints,
  caching and storage on the constrained server, and makes live replay and
  per-fix interaction harder.

**Consequences.**
- Renderer code now owns palette, projection, hit testing and drawing; these must
  stay in sync with the application's scene builder.
- The backend stays unchanged: JSON limits, caching and gzip are still what keep
  the low-power server viable.
- Keyboard, mouse, wheel and pointer-event paths are tested against real Baltic
  data at desktop and phone viewport sizes; visual regression checks use canvas
  pixels rather than SVG selectors. `make test-frontend` is a fast deterministic
  check that shoreline, inland water, vessel sprites, picking and pointer
  coordinates agree across zoom and pan states; it also checks hour-aligned,
  width-aware replay ticks and screen-space incident clustering. Track sections
  are classified once into reviewed,
  flag, gap or teleport runs, so overlapping incident windows cannot stack two
  dashed colours on the same fixes or leave a selected section blank.
- If the dataset grows by an order of magnitude, revisit WebGL or server tiles
  with measurements from this renderer first.

---

## ADR-029 — Retire `CORRELATED_POSITION_JUMPS`; `INTERFERENCE_ZONE` covers it

**Status:** Accepted

**Date:** 2026-12-12

**Context.** `correlated_jumps` clustered TELEPORT findings: ≥ 3 MMSIs whose
jumps start within 10 km and end within 100 m of each other inside 30 min
gave one area-level finding. The interference tracker (plan step 6,
`internal/detector/interference.go`) now sees every fix first, opens an
episode on the same jump rule (≥ 1 km at ≥ 200 kn), marks the far end
spoofed and keeps it from every other rule. Ends of ≥ 3 MMSIs within 2 km in
24 h make an `INTERFERENCE_ZONE` (MMSI 0, reported once). Because the Batch
stage only saw TELEPORTs from unspoofed fixes, the correlated rule could no
longer fire live or in `reevaluate`, and no test exercised it through
`Batch`. The Pi stored 22 of them on 2026-12-12, all from before the tracker
was deployed.

Evidence, on a copy of the reference DB (1,214 vessels, 59,517 positions;
TELEPORTs computed from raw, unfiltered tracks, so the old rule had every
input it ever had):

| Rule run on the 470 raw TELEPORTs | Clusters | Within 2.5 km of a zone centre |
|---|---|---|
| Default (30 min, source 10 km, target 100 m) | 0 | — |
| Target radius 2 km | 3 | 3 |
| 2 h, source 50 km, target 2 km | 20 | 20 |

The tracker found 8 zones on the same data. Even with relaxed thresholds,
every cluster the old rule could form is inside or next to a zone, and in
principle its condition (3 MMSIs ending within 100 m in 30 min) is a strict
subset of the zone condition (3 MMSIs ending within 2 km in 24 h) on the
same jumps.

**Decision.** Remove the detector (`internal/detector/correlated.go`), its
`Batch.Correlated` wiring and the now-unused `Batch.Teleport`, its catalog
entry and its UI family entry. `CORRELATED_POSITION_JUMPS` stays out of
`replay.KeptCodes`, so a `reevaluate` drops the legacy rows; until then the
UI lists them under "Other" in the low-priority tab.

**Alternatives considered.**
- *Restore it with a test*, fed from raw tracks: it would duplicate the zone
  finding for the same sink, and the 100 m target radius missed the real
  sink (0 clusters on the reference DB), which spreads over ~1 km.
- *Merge its evidence into the zone* (source centroid): the zone already
  records `sample_mmsis`; the episodes carry each vessel's origin.

**Consequences.** One fewer cross-vessel rule on the Pi, and one way to
report a sink instead of two. A spoofing pattern with a shared *source* but
scattered targets is not detected by either rule; neither was it before.
Legacy rows on the Pi age out with retention or are removed by the next
`reevaluate`.

---

## Decisions deferred

| Topic | Why deferred | Trigger to revisit |
|---|---|---|
| HELCOM as primary source | Access application pending | Written approval |
| ClickHouse for analytics | Timescale is sufficient at Baltic scale | > 60M msgs/day, > 5B retained rows, or global scope |
| ML route-deviation detector | No labels, rules first | 3 months of reviewed flags |
| Streaming detectors | Batch is testable and explainable | Sub-minute alerting requirement |
| Accounts / OIDC | Not needed for read-only demo | Teams, saved views, audit |
| Real-time alerting | Scope | User request or operational use |
| Current-corrected sideslip | Extra data dependency | Sideslip false-positive rate > 20% |
| Native mobile | Responsive web first | Mobile usage > 40% |
| Commercial AIS/photo API | Budget and licensing | Coverage or photo gap blocks launch |
| Multi-language UI | MVP is English | User demand / public funding |

## ADR template

```markdown
## ADR-xxx — Title

**Status:** Proposed | Accepted | Superseded by ADR-yyy | Rejected
**Date:** YYYY-MM-DD

**Context.** What forces are at play? What constraint or problem makes a decision
necessary? Include the facts, not preferences.

**Decision.** What we will do. Be specific enough to implement and test.

**Alternatives considered.** What else was plausible, and why not? Include the
strongest counter-argument.

**Consequences.** What becomes easier, harder, more expensive, or impossible?
Include negative consequences and follow-ups.
```
