# Implementation Plan

## 1. Summary

**AIS Scope** is a web app for exploring Baltic Sea AIS traffic, rewinding and
replaying it, inspecting individual vessels, and triaging tracks that behave
physically implausibly. It is built on free/open AIS sources first, with a clean
adapter boundary for a commercial or HELCOM feed later.

The product's differentiator is not the map — many services show ships — it is
**explainable anomaly triage**: every flagged vessel carries the evidence, the
thresholds, and a highlighted track segment that justify the flag.

**Current status.** The project is no longer a POC. The runnable single-source
build is being developed toward a feature-complete product on PC and mobile. The
map is now a full Canvas2D + sprite renderer that has been checked against the
complete local Baltic dataset; remaining product work is described in
[ROADMAP.md](ROADMAP.md). The larger stack in this plan remains a target, not the
current deployment.

## 2. Users and jobs to be done

| User | Job | What success looks like |
|---|---|---|
| Maritime analyst / researcher | Find and review unusual vessel behaviour in the Baltic | A ranked, filterable list with enough evidence to accept or dismiss a flag in under a minute |
| Journalist / OSINT investigator | Reconstruct where a vessel was and what changed | Trustworthy replay, shareable time-stamped links, exportable track and evidence |
| Developer / hobbyist | Learn from open AIS data | Clear API, documented data model, runnable local stack |
| Port / logistics observer | Understand traffic and delays | Fast live map, vessel details, historical replay |
| Project maintainer | Keep the system honest | Versioned detectors, measurable false-positive rate, tests and dashboards |

Assumption: a single experienced full-stack developer with domain curiosity, or
two developers (backend + frontend). No dedicated designer or ops staff.

## 3. Goals

1. Show live AIS traffic on a usable map with vessel identity.
2. Replay any archived window with intuitive time controls.
3. Let a user inspect one vessel in depth, including a photo when licensed.
4. Surface suspicious tracks with explicit reasons and evidence.
5. Make detector behaviour testable, versioned, and tunable without code changes.
6. Keep the whole system runnable on one modest server and legally clean.

## 4. Non-goals for v1

- Global/satellite AIS or guaranteed basin-wide coverage.
- Collision avoidance, navigation advice, or safety-critical use. A suspected
  collision flag is retrospective AIS triage, not an alerting or avoidance system.
- Automated accusations, reporting to authorities, or "illegal vessel" labels.
- Route prediction, ETA prediction, fleet management, crewing, or port ops.
- Native mobile apps, offline maps, or multi-tenant accounts.
- Real-time alerting (email/SMS/webhooks). The design allows adding it later.
- A general-purpose vessel database or ship-photo social network.

## 5. Scope

### 5.1 MVP

| Area | Included |
|---|---|
| Geography | Baltic bbox + sub-region presets; world map visible but data limited to stored areas |
| Sources | Digitraffic live + history, DMA archive, optional AISStream live |
| Live view | Vessel positions, identity on hover/click, trails, staleness indication |
| Replay | 90+ days, play/pause, 1×–3600×, scrub, step, loop, URL state |
| Vessel page | Identity, static history, track, gaps, anomaly list, photo/fallback |
| Suspicious tab | Per-vessel grouping, reason chips, severity/confidence, filters, sorting |
| Detectors | Teleport, dark gap + projection deviation, speed change, sideslip, land crossing, identity conflict, correlated jumps, suspected collision |
| Evidence | Numbers, timestamps, map highlight, detector version, caveats |
| Review | Mark confirmed/dismissed with a reason (anonymous, rate-limited) |
| Export | CSV/GeoJSON of the current filtered list and a vessel track |
| Ops | Docker Compose deploy, migrations, backups, metrics, logs, alerts |

### 5.2 Explicitly deferred

| Item | Why deferred | Revisit |
|---|---|---|
| HELCOM basin-wide archive | Access application and redistribution constraints | After Phase 0 answer |
| ML route-deviation detector | Needs labelled data and a stable baseline first | After 3 months of flags |
| Live streaming detectors | Batch is easier to test and explain; live adds state complexity | Post-v1 |
| Accounts, teams, saved views | Not needed for a public read-only demo | When review workflow needs identity |
| Current-corrected sideslip (CMEMS) | Nice accuracy win, extra dependency and latency | Post-v1 |
| Rendezvous / dark-transfer detector | High false-positive risk without domain tuning | Post-v1 |
| Native mobile | Responsive web is enough | Product-market fit first |
| Satellite AIS | Cost | Only with funding |

### 5.3 Coverage statement shown in the app

> Coverage is the union of open land-based AIS feeds. It is strong around Finland
> and Denmark, partial in the central Baltic, and absent in some offshore areas.
> A gap may mean no receiver heard the vessel, not that the vessel switched off
> its transponder.

## 6. User stories and acceptance criteria

### US-1 Live map

As an analyst, I want to see current traffic so I know what is happening now.

- Given the app is open, vessel positions appear within 10 s of the latest stored
  report and refresh at least every 5 s.
- Vessels are rotated by course/heading, colored by ship type, and sized by length.
- A vessel with a report older than 10 min is visually stale and labelled with age.
- Hovering shows name, MMSI, type, SOG/COG, and last report age.
- Clicking opens the vessel panel without losing the map position.
- At low zoom, vessels cluster; at high zoom, individual vessels are visible.
- Map attribution and data-source attribution are always visible.

### US-2 Rewind and replay

As an investigator, I want to replay a time range so I can reconstruct an event.

- A timeline shows the available range and the current playhead.
- Play, pause, step ±10 s/±1 min, speed 1×/10×/60×/600×/3600×, and loop work.
- Dragging the playhead updates positions within 300 ms for a 24 h window.
- Vessels appear/disappear according to their report times; no vessel is shown
  before its first fix or after its last fix plus a staleness grace period.
- Gaps are visible as dashed connections only when the user enables "show
  projected"; by default no position is fabricated.
- The URL encodes time, range, speed, viewport, selected vessel, and filters, so a
  shared link reproduces the view.
- Playback holds ≥ 30 fps with 1,000 visible vessels on a mid-range laptop.

### US-3 Vessel inspection

As an investigator, I want the full picture of one vessel.

- Header shows name, flag, MMSI, IMO, callsign, type, dimensions, destination,
  ETA, and last-seen time, each with its source.
- A photo is shown when a licensed image exists, with author/license/source link;
  otherwise a type-based silhouette and "no licensed photo available".
- The track is colored by speed; detected gaps are annotated.
- Static-data changes are listed with timestamps and old/new values.
- The vessel's anomalies in the selected window are listed with evidence.
- A "copy link at this time" action captures the playhead and vessel.

### US-4 Suspicious tracks tab

As an analyst, I want a ranked list of suspicious tracks and the reason for each.

- One row per vessel per selected window (not one row per detector event).
- Each row shows vessel identity, score, severity, top reasons, time window, and
  key metrics (gap length, implied speed, sideslip angle, etc.).
- Reasons are chips with neutral labels; severity is not conveyed by color alone.
- Filters: time range, area (viewport or drawn polygon), detector type, minimum
  severity/confidence, ship type, flag, length, SOG, has-photo, review status,
  and free-text MMSI/IMO/name.
- Sorting: score, most recent, longest gap, highest implied speed.
- Selecting a row fits the map to the vessel's window and highlights each reason's
  segment; selecting a reason zooms to that segment.
- The evidence card shows the formula inputs (e.g. "2.3 km in 10 s → 447 kn"),
  detector version, data-quality caveats, and a "not a determination of
  wrongdoing" note.
- Empty state explains how to widen the range or lower the severity.
- Export the current selection to CSV and GeoJSON.

### US-5 Review workflow

As an analyst, I want to record that a flag is confirmed or a false positive.

- Confirm/dismiss requires choosing a reason (e.g. "known manoeuvre", "coverage
  gap", "receiver error", "GNSS interference", "other").
- The decision is stored with timestamp, anonymous client id, detector version.
- Dismissed items are hidden by default and visible via the status filter.
- Aggregate dismissal rates per detector are shown in an internal stats page.

### US-6 Data health

As the maintainer, I want to know when ingestion or detection breaks.

- `/health` reports DB, Redis, per-source last-message age, and queue depth.
- Metrics: messages/s, rows/s, ingest lag, duplicates, rejected rows, detector
  runtime, API p95, WS clients.
- Alerts fire when a source is silent > 5 min, ingest lag > 10 min, detector job
  fails, disk > 80%, or error rate > 1%.

## 7. Feature specification

### 7.1 Map

**Current implementation.** The no-build frontend uses two Canvas2D layers. The
basemap canvas caches the grid, coarse shoreline and city labels; the feature
canvas draws pre-rasterised vessel sprites, flagged tracks, incidents and the
selected track. Picking uses projected spatial grids and screen-space segment
tests, so no SVG nodes or per-feature DOM hit targets are involved. Ordinary
clicks centre the clicked object without changing zoom; the explicit **Fit track**
control changes zoom. The renderer must remain usable with roughly a thousand
visible vessels and tens of thousands of flagged points on phone-sized screens.

**Longer-term target:**

- Basemap: MapLibre style from OpenFreeMap; self-hosted Protomaps fallback.
- Layers (bottom → top): basemap, AIS density heatmap (optional), track trails,
  projected/dead-reckoned segments (off by default, dashed), vessel icons,
  anomaly markers, selection/highlight, coverage mask (debug toggle).
- Vessel icon: SVG hull shape rotated to COG (fallback heading), color by type
  group, outline by severity if the vessel has an active flag.
- Trails: last 30–60 min (configurable), fading opacity, speed-colored option.
- Clustering: deck.gl `GridLayer`/supercluster at z < 8; icons above.
- Anomaly marker: small badge at the evidence location; clicking selects the
  vessel and reason.
- Legend is collapsible and explains colors, staleness, and confidence.
- Every layer has a keyboard-reachable toggle and a text description for a11y.

### 7.2 Timeline and playback

- Range selector: last 1 h / 6 h / 24 h / 7 d / 30 d / custom.
- Timeline shows density sparkline of reports and tick marks for detector events.
- Playhead can be dragged; while dragging, the map renders a coarse preview, then
  refines on release.
- Speed presets plus a custom multiplier; "follow live" resumes real time.
- "Step to next event" jumps to the next anomaly/gap in the viewport.
- Playback clock: monotonic, unaffected by network stalls; data fetch is
  decoupled and may lag the clock by a bounded amount (show a buffering hint).
- Reduced-motion mode: no animated trails, positions update at 1 Hz.

### 7.3 Vessel panel

Sections: Identity, Current voyage, Track, AIS gaps, Flags, Static history, Photo,
Raw messages (collapsible, last 50). Each section can be deep-linked.

### 7.4 Suspicious tracks

- Default window: 24 h; default severity: medium+; default status: new.
- Group detections by `(mmsi, window)`; score with noisy-OR; show up to 3 reason
  chips plus "+N more".
- Reason chips: `Teleport`, `AIS gap`, `Speed change`, `Sideslip`, `Land`,
  `Identity`, `Correlated`, `Suspected collision`.
- The collision chip reads "Suspected collision (unconfirmed)"; its tooltip says
  AIS shows proximity and kinematics, not contact.
- Each chip has a tooltip with a one-sentence definition and the key number.
- The table is virtualized; 10k rows must scroll smoothly.
- The map and list share selection state; filters apply to both.
- Query parameters are canonical and shareable.

### 7.5 Photos

- Lookup order: curated local photo → Wikimedia Commons by IMO → Commons by name
  (only if IMO/name match is unambiguous) → silhouette.
- Store image metadata: source URL, author, license, license URL, attribution
  string, fetched_at, confidence, reviewer.
- Never hotlink third-party images; download, strip EXIF, resize to 320/800/1600,
  convert to WebP/AVIF, serve from our object storage/CDN.
- Respect rate limits and cache negative lookups for 30 days.
- A manual override lets a reviewer attach a licensed image or remove a wrong one.

## 8. UX flows

### Flow A: "What is this ship?"

```
Open app (live) → click vessel → panel opens → photo/identity/track
→ click "Replay last 6 h" → timeline seeks to vessel's first fix in range
```

### Flow B: "Find something odd"

```
Open Suspicious tab → filter last 7 d, Baltic proper, tankers, severity high
→ sort by score → select row → map fits track → click "AIS gap" chip
→ evidence card + highlighted segment → confirm/dismiss
```

### Flow C: "Share what I found"

```
Select vessel + playhead → "Copy link at this time" → URL contains window,
speed, viewport, mmsi → recipient opens the same state
```

### Flow D: "Investigate a gap"

```
Vessel panel → AIS gaps list → choose gap → map shows last fix, projected
position, reappearance, and coverage score → toggle "show projected"
```

## 9. Phases, deliverables, and estimates

Estimates are focused developer-days (1 day ≈ 6 productive hours), excluding
waiting for HELCOM/legal responses. A solo developer should add ~20% buffer.

### Phase 0 — Discovery and spike (3–5 days)

**Goal:** de-risk data, licensing, and volume before architecture is frozen.

Deliverables:

- Measured 24 h sample from Digitraffic + DMA + optional AISStream.
- Volume report: messages/day, peak msg/s, distinct MMSI, bytes/day, compressed
  bytes/day.
- Validate the sizing model in [ARCHITECTURE.md](ARCHITECTURE.md) §9.1 against the
  measured volume; adjust the RAM, storage, and CPU envelope if it is off.
- Coverage map for the sample; confirmed gaps.
- Verified history horizon, rate limits, attribution requirements.
- AISStream written answer (or documented decision to disable it).
- HELCOM application sent.
- Updated ADR-001/002 and `DATA_SOURCES.md`.

Exit gate: we know where the data comes from, that we may store/display it, and
that one server can hold 90 days.

### Phase 1 — Foundation and live map (10–12 days)

**Goal:** ingest real data and show it live.

Deliverables:

- Monorepo, lint/typecheck/test/CI, Docker Compose (Postgres+Timescale, Redis).
- Migrations for `vessel`, `vessel_static_history`, `position`, `ingest_cursor`.
- Digitraffic MQTT live connector + REST metadata sync.
- Normalize/dedupe/clean pipeline with unit tests.
- API: `/vessels`, `/vessels/{mmsi}`, `/tracks` (live window), `/health`, WS live.
- Map shell, basemap, live vessel layer, hover/click, vessel panel skeleton.
- Ingest dashboards and lag alert.

Exit gate: 24 h of continuous live ingest with < 1% rejected rows; map updates.

### Phase 2 — History, replay, vessel detail (12–15 days)

**Goal:** time travel.

Deliverables:

- DMA archive downloader → Parquet → loader; 30–90 days loaded.
- Track segmentation, `track_segment`, 1 min/15 min aggregates.
- Resolution policy and `/tracks` window API; Arrow/JSON encoding.
- Playback state machine, timeline, controls, URL state.
- Vessel panel: identity, static history, track, gaps, photo placeholder.
- Prefetch/buffer strategy and performance budget tests.
- End-to-end test: replay a fixture day and assert positions/times.

Exit gate: 24 h window loads in < 3 s; scrub latency < 300 ms; 30 fps at 1k vessels.

### Phase 3 — Anomaly engine and triage (18–22 days)

**Goal:** the differentiator.

Deliverables:

- Cleaning/segmentation edge cases and coverage mask.
- Detectors v1: teleport, dark gap + projection deviation, speed change,
  sideslip, land crossing, identity conflict, correlated jumps, suspected
  collision (cross-vessel pair stage).
- Pure detector API, YAML config, versioning, evidence schema.
- Batch job (nightly + on-demand window), `anomaly` table, indexes.
- Scoring, confidence, per-vessel grouping.
- `/anomalies` API with filters, cursor pagination, and map geometry.
- Suspicious tracks tab, reason chips, evidence card, segment highlighting.
- Synthetic scenario fixtures + detector unit tests.
- Calibration on 30 days: precision/recall report; thresholds frozen for v1.

Exit gate: precision ≥ 0.8 at medium+ on the labelled set (≥ 0.70 for suspected
collision); p95 list query < 300 ms; every flag has a non-empty evidence card and a
detector version.

### Phase 4 — Enrichment and polish (8–10 days)

**Goal:** make it pleasant and trustworthy.

Deliverables:

- Photos: Commons lookup, upload, license metadata, image pipeline, fallback.
- Flag/MID/IMO validation and identity epochs.
- Port/anchorage polygons and berth-gap suppression.
- Review workflow + aggregate detector stats.
- Export CSV/GeoJSON; saved filters; share links.
- Accessibility pass (keyboard, contrast, screen readers, reduced motion).
- Empty/error/loading states; onboarding hints.

Exit gate: axe-core clean on main routes; photo pipeline licensed and cacheable;
review actions audited.

### Phase 5 — Hardening and release (8–10 days)

**Goal:** run it without babysitting.

Deliverables:

- Load tests (k6), query-plan review, index tuning, compression/retention jobs.
- OpenTelemetry, Prometheus/Grafana, Sentry, log aggregation.
- Backups (pgBackRest/WAL-G) + restore drill; object-storage lifecycle.
- Security review: secrets, headers, CORS, rate limits, read-only DB user.
- Docs: runbook, data dictionary, detector tuning guide, incident checklist.
- Public demo dataset and About/licenses page.
- Deploy to production domain; smoke tests; status page link.

Exit gate: restore drill passed; alerts wired; runbook covers source outage,
DB full, detector regression, and rollback.

### Total

| Phase | Dev-days |
|---|---|
| 0 Discovery | 3–5 |
| 1 Foundation | 10–12 |
| 2 History/replay | 12–15 |
| 3 Anomaly engine | 18–22 |
| 4 Enrichment | 8–10 |
| 5 Hardening | 8–10 |
| **Total** | **59–74** |

With two developers, frontend work (Phase 1 map shell, Phase 2 playback, Phase 3
triage UI) runs in parallel with backend, giving roughly **8–10 calendar weeks**
plus Phase 0 and review waits. Solo: roughly **13–16 calendar weeks**.

## 10. Work breakdown (epics → tickets)

The phase table above is the planning baseline. The epic ranges below decompose
that work for scheduling; several epics span phases and the ranges are not
additive, so do not total them as a second estimate.

### Epic A — Platform (3–4 d)

- A1 Monorepo, Go modules, pnpm, gofmt/go vet/staticcheck/golangci-lint,
  eslint/prettier, pre-commit.
- A2 Docker Compose: Timescale, Redis, MinIO, API, worker, web, Caddy.
- A3 CI: lint, typecheck, unit, integration, build, e2e smoke.
- A4 ADR template + docs skeleton + `Makefile`/`justfile`.

### Epic B — Ingest (8–10 d)

- B1 Source adapter interface (connect, backfill, health, attribution).
- B2 Digitraffic MQTT connector with reconnect/backoff/queue bounds.
- B3 Digitraffic REST poller (fallback + vessels metadata).
- B4 DMA downloader with manifest, checksum, resumability.
- B5 CSV → Parquet converter handling all historical dialects.
- B6 Normalize/clean/dedupe; staging + merge into `position`.
- B7 Fixture capture tool and 24 h sample.
- B8 Ingest metrics, lag alert, dead-letter queue.

### Epic C — Storage and API (8–10 d)

- C1 Migrations and seed data (ship types, MIDs, ports).
- C2 Repositories and query objects; read-only DB role.
- C3 `/tracks` with resolution policy, bbox, simplification, Arrow.
- C4 `/vessels/{mmsi}` with static history and gaps.
- C5 `/anomalies` filters, grouping, cursor pagination.
- C6 `/live` WebSocket with viewport subscription and thinning.
- C7 OpenAPI examples + kin-openapi contract tests (optional schemathesis job).

### Epic D — Map and replay UI (10–12 d)

- D1 App shell, routing, error boundaries, design tokens.
- D2 MapLibre + deck.gl integration, attribution, legend.
- D3 Vessel layers, clustering, hover/click, staleness styling.
- D4 Trail layer + speed coloring.
- D5 Timeline, playhead, transport controls, event ticks.
- D6 Playback clock, buffering, prefetch, URL state.
- D7 Vessel panel (identity, static history, track, gaps, photo).
- D8 Responsive layout, keyboard shortcuts, reduced motion.

### Epic E — Detectors (15–19 d)

- E1 Cleaning edge cases + segmentation + identity epochs.
- E2 Coverage mask builder and coverage-aware suppression.
- E3 Teleport detector + correlated cluster stage.
- E4 Dark gap detector + projection/reachable-set logic.
- E5 Speed-change detector with type-specific acceleration.
- E6 Sideslip detector (crab angle + reported-vs-actual motion).
- E7 Land-crossing and identity-conflict detectors.
- E8 Suspected-collision pair stage: CPA, kinematic trigger, port suppression.
- E9 Scoring, evidence schema, config loader, versioning.
- E10 Batch runner, scheduling, idempotency, re-run tool.
- E11 Evaluation harness, labelled set, precision/recall report.
- E12 Threshold calibration and freeze for v1.

### Epic F — Triage UI (6–8 d)

- F1 Filter panel and URL serialization.
- F2 Virtualized results table with reason chips.
- F3 Map/list selection sync and fit-to-track.
- F4 Evidence card with numbers and segment highlight.
- F5 Review actions and status filter.
- F6 CSV/GeoJSON export.

### Epic G — Enrichment (5–7 d)

- G1 Commons photo lookup, matching, negative cache.
- G2 Image download/strip/resize/convert pipeline + storage.
- G3 Upload/admin curation with license fields.
- G4 MID/flag table, IMO checksum, identity epochs.
- G5 Port/anchorage polygons and suppression rules.
- G6 Ship-type taxonomy and icon set.

### Epic H — Hardening and launch (7–9 d)

- H1 Load tests and index/query tuning.
- H2 Metrics, traces, dashboards, alerts, Sentry.
- H3 Backups, restore drill, retention/compression jobs.
- H4 Security review and dependency scanning.
- H5 Runbook, data dictionary, tuning guide, About/licenses.
- H6 Production deploy and smoke test.

## 11. Risks and mitigations

| Risk | Likelihood | Impact | Mitigation |
|---|---|---|---|
| HELCOM access denied or slow | High | High | Ship FI+DK MVP; state coverage honestly; keep application open; design adapter for later |
| AISStream terms forbid storage | Medium | Medium | Live-only by default; official feeds for archive; written clarification; kill switch |
| Coverage gaps create false "dark ship" flags | High | High | Coverage mask, port suppression, confidence downgrade, neutral wording |
| False positives erode trust | High | High | Conservative thresholds, evidence, human review, measured precision, feedback loop |
| Suspected collision falsely implies contact | Medium | High | Pair + kinematic requirement, port/tug suppression, unconfirmed label, review-first workflow, no auto-reporting |
| Data volume outgrows one host | Medium | Medium | Compression, 1 min/15 min aggregates, 90-day retention, scale-up to ClickHouse path |
| MMSI reuse / bad identities | High | Medium | Identity epochs, IMO/MID validation, placeholder filtering, simultaneous-position detector |
| Playback performance | Medium | Medium | Resolution policy, server simplification, Arrow, GPU layers, budgets and load tests |
| Timestamp/clock quality | High | Medium | Separate event/received time, ordering, dedupe, quality flags, tests |
| Legal/ethical complaint about "suspicious" labels | Medium | High | Neutral language, disclaimers, no auto-reporting, right-of-reply contact, audit trail |
| Photo licensing | Medium | Medium | Commons/public-domain only, license metadata, takedown process, fallback |
| Scope creep (ML, global, accounts) | High | Medium | Explicit non-goals, phase gates, MVP cut list |
| Digitraffic rate limit / outage | Medium | Medium | Identify app, cache, backoff, REST fallback, status alert, DMA for history |

## 12. Success metrics

| Metric | Target |
|---|---|
| Live ingest continuity | ≥ 99% of 5-min windows have a fresh message per active source |
| Ingest lag p95 | < 2 min |
| 24 h viewport load | < 3 s on a 10 Mbps connection |
| Scrub latency | < 300 ms |
| Playback frame rate | ≥ 30 fps with 1,000 visible vessels |
| Suspicious list query p95 | < 300 ms for 10k rows |
| Detector precision (excluding collision, medium+) | ≥ 0.80 |
| Collision precision (medium+ on labelled set) | ≥ 0.70; review-first and labelled unconfirmed |
| Detector recall (teleport, gap) | ≥ 0.70 |
| Dismissal rate after 1 month | < 25% (tune thresholds if higher) |
| Test coverage | ≥ 90% core/detectors, ≥ 75% backend, ≥ 80% frontend logic |
| Cost | < €100/month at MVP scale |

## 13. Open questions

1. Public app or internal tool? (Affects abuse handling, accounts, legal review.)
2. Target concurrent users and peak map viewport size?
3. Is 90 days of replay enough, or is multi-year required?
4. Is a paid photo/vessel-metadata provider acceptable if Commons is thin?
5. Which languages: English only, or Finnish/Swedish/Estonian?
6. Should review decisions be shared publicly or kept internal?
7. What is the acceptable false-positive rate for the "suspicious" list?
8. Is there a domain/name preference beyond "AIS Scope"?
9. Who owns the HELCOM relationship and the data-protection review?
10. Is real-time alerting a launch requirement or a later feature?

## 14. Definition of Done (per feature)

- [ ] Acceptance criteria met and demonstrated on staging.
- [ ] Unit tests for logic and edge cases; integration test if it touches DB/API.
- [ ] Detector changes include a scenario fixture and before/after precision note.
- [ ] Error, empty, loading, and permission states handled.
- [ ] Keyboard and screen-reader path verified; contrast checked.
- [ ] Metrics/logs added for the new path; no PII in logs.
- [ ] Docs updated (`README`, API examples, data dictionary, ADR if a decision changed).
- [ ] Migration is reversible or has a documented rollback.
- [ ] Reviewed by a second person (or a self-review checklist for solo work).
- [ ] Deployed to staging and smoke-tested.

## 15. Immediate next actions

1. Run the Phase 0 spike: capture 24 h, measure volume, verify licenses.
2. Send the HELCOM AIS application and the AISStream clarification email.
3. Freeze ADR-001 (scope), ADR-002 (sources), ADR-003 (Go), ADR-004 (storage).
4. Scaffold the Go monorepo and Docker Compose (Epic A).
5. Build the Digitraffic connector and a throwaway map to validate the data feel.
