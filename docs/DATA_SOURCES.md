# Data Sources

> Facts below were checked against public documentation in **November 2026**.
> Free services change terms and limits without much notice. Phase 0 of the plan
> re-verifies every row before code is committed to a source.

## 1. Requirements

| Requirement | Target for MVP |
|---|---|
| Geography | Baltic Sea, `52.5°N–66.5°N, 8.5°E–31.0°E`, with sub-region presets |
| Live latency | p95 < 60 s from AIS report to map |
| History | ≥ 90 days replayable; 2+ years desirable |
| History granularity | Position reports ≤ 10 min apart in covered areas |
| Access | No paid contract required for development or a public demo |
| License | Storage, derived analysis, and display permitted; attribution feasible |
| Stability | Documented API or bulk archive; reconnect/replay semantics known |
| Cost | Fits a single-VPS budget (≈ €50–100/month) |

## 2. Comparison

| Source | Coverage | Live | History | Auth / cost | License / terms | Verdict |
|---|---|---|---|---|---|---|
| **Digitraffic** (Fintraffic, FI) | Finnish waters, Gulf of Finland, Åland Sea, Bothnian Sea/Bothnia, parts of central Baltic | MQTT over WSS + REST | REST `from`/`to` (retention to verify) | No key; `Digitraffic-User` header required | CC BY 4.0 | **Primary live + regional history** |
| **DMA / Beredskabsstyrelsen** (DK) | Danish waters: Kattegat, Skagerrak, Danish straits, western Baltic | Not documented as open live | Daily ZIP CSV from 2006 → present, ≈ 0.6–0.9 GB/day | No key | Free reuse under Danish PSI legislation; attribution terms to confirm | **Historical backbone** |
| **HELCOM AIS** | Entire Baltic Sea since 2005, jointly shared by coastal states | Restricted | Full regional archive | Application / authority or research agreement | HELCOM data policy; redistribution restricted | **Apply in Phase 0; gold standard** |
| **AISStream.io** | Global terrestrial, crowdsourced; Baltic coverage varies | WebSocket, JSON | No documented replay | Free GitHub account key; 3 subscribed connections | Terms do not clearly grant storage/redistribution | **Optional live gap-filler, not archived by default** |
| **Open Waters AIS** | Norway + Finland live, world via AISHub, volunteer stations | WebSocket (aisstream-compatible) | REST tracks up to 366 days/request | Free token, beta | Per-source terms published | **Watch / optional** |
| **AISHub** | Global, member-funded | XML/JSON/CSV polling | Limited | Requires contributing a receiver feed; ≤ 1 req/min | Membership terms | **Not viable without hardware** |
| **Kystverket** (NO) | Norway incl. Skagerrak approach | Open API | Some | Open | NLOD / Norwegian terms | **Optional for Skagerrak edge** |
| **Own receiver** (RTL-SDR + AIS-catcher) | 20–60 nm around the antenna | Yes | Local | Hardware ≈ €50–150 | Own data | **Future community coverage** |
| **MarineTraffic / Spire / Lloyd's List** | Global, satellite, SLA | Yes | Yes | Paid contract | Commercial | **Upgrade path only** |

## 3. Source profiles

### 3.1 Digitraffic (Finland) — primary

- **What**: AIS position messages and vessel metadata from Finnish Transport
  Infrastructure Agency / Fintraffic shore stations.
- **Endpoints**:
  - REST: `https://meri.digitraffic.fi/api/ais/v1/locations` (GeoJSON, supports
    `mmsi`, `from`, `to`, `latitude`, `longitude`, `radius`; default window 24 h).
  - REST: `https://meri.digitraffic.fi/api/ais/v1/vessels` (static metadata).
  - MQTT over WSS: `wss://meri.digitraffic.fi:443/mqtt`, topics
    `vessels-v2/<mmsi>/location` and `vessels-v2/<mmsi>/metadata`.
- **Auth**: none, but requests must send a distinctive `Digitraffic-User` header
  (e.g. `AISScope/0.1 (+https://example.org/ais-scope)`). Unidentified clients
  are limited to about 60 requests/minute.
- **License**: CC BY 4.0. Display "AIS data: Fintraffic / Digitraffic, CC BY 4.0".
- **Quirks**:
  - MQTT location message timestamps are epoch **seconds**; metadata timestamps
    are epoch **milliseconds**. The REST `from`/`to` query parameters are epoch
    **milliseconds**.
  - REST requires `Accept-Encoding: gzip`; a plain `curl` without it gets HTTP 406.
  - REST returns the **latest fix per MMSI** in the requested window, not a full
    message history. The app therefore polls the snapshot on an interval and
    builds its own bounded time series.
  - Fishing vessels (AIS type 30) are filtered out by Digitraffic.
  - AIS fields are already decoded; `timestamp` inside the message is the AIS
    UTC second, `timestampExternal` is receiver time in ms.
  - Coverage is Finnish-station-centric; offshore and foreign-EEZ gaps are real.
- **History**: the REST endpoint accepts `from`/`to`, and observers have obtained
  multi-year data from it, but retention is not documented as a guarantee. A
  spike on 2026-11-19 found recent windows useful (a 3-minute window returned
  362 fixes) while windows 6–72 h back returned only a handful of latest fixes,
  so REST is treated as a snapshot source until the horizon is verified. For
  bulk backfill, prefer the DMA archive; use Digitraffic history to fill Finnish
  gaps and recent days.
- **Measured baseline sizes (2026-11-19)**: locations snapshot ≈ 35 kB for roughly
  1000 vessels; metadata snapshot ≈ 42 kB for roughly 800 vessels. Well within
  the development budget when retained for 24 h.

### 3.2 Danish Maritime Authority / Beredskabsstyrelsen — history

- **What**: Danish land-based AIS, stored as CSV ZIP files per day.
- **Access**: `http://aisdata.ais.dk/` (bucket listing and daily files such as
  `aisdk-2026-10-10.zip`). Data from March 2006 onward. Daily files are roughly
  0.55–0.9 GB compressed and contain millions of rows.
- **Schema**: 26 columns including timestamp, mobile type, MMSI, lat/lon,
  navigational status, ROT, SOG, COG, heading, IMO, callsign, name, ship type,
  cargo type, dimensions, draught, destination, ETA, position-fixing device, and
  reference-point offsets.
- **License**: free reuse under Danish PSI legislation. Confirm required
  attribution wording; include "AIS data: Danish Maritime Authority /
  Beredskabsstyrelsen" in the About panel.
- **Why it matters**: gives a legally clean, multi-year, high-resolution archive
  for the Danish straits and western Baltic, and a realistic dataset for detector
  calibration and replay.
- **Quirks**: multiple CSV dialects across years (comma/22 columns, semicolon with
  decimal commas, comma/26 columns); "Unknown"/sentinel values; base stations and
  AtoN included; duplicate rows across receivers. Timestamps are basestation time
  in `DD/MM/YYYY HH:MM:SS`.
- **1 GB constraint**: one compressed daily ZIP is 0.4–0.9 GB for recent years,
  so a single file barely fits; the uncompressed CSV (≈1.5–2.6 GB) does not.
  Filter while streaming and keep only a small bbox/time slice. Older files have
  been moved to external storage.

### 3.3 HELCOM AIS — the only true Baltic-wide dataset

- **What**: regional AIS network operated since 2005 by the Baltic coastal states;
  the world's longest regional AIS time series. Stored/curated via Denmark and
  Norway.
- **Access**: not open by default. Requires an application and a data-sharing or
  research agreement. Redistribution is restricted.
- **Role in this project**: apply in Phase 0. If granted, it replaces the
  FI+DK union for basin-wide replay and makes detector calibration far better.
  If not granted, the product must state its coverage limits plainly.
- **Fallback**: use published HELCOM density maps and the open FI/DK feeds.

### 3.4 AISStream.io — optional live

- **What**: free global terrestrial AIS WebSocket feed, JSON messages with
  `MetaData` and decoded `Message`.
- **Access**: GitHub/Google login → API key; server-side only (browser connections
  are not permitted); 3 subscribed connections per account and 3 open connections
  per IP; one subscription update per second; initial subscription within 3 s.
- **Coverage**: crowdsourced, variable. A Baltic bounding box is cheap and useful,
  but density depends on volunteer receivers.
- **No replay**: events are not durably replayed and there is no SLA, so it can
  only build history from the moment you start capturing it.
- **Terms risk**: the service is free but does not publish clear permission to
  store and redistribute the data. Do **not** make it the archive of record.
  Options:
  1. Use it only for live display, with attribution, and keep no long-term copy.
  2. Seek written clarification before archiving.
  3. Disable it in production if terms remain unclear.
- **Quirks**: slow consumers get messages dropped; negotiate permessage-deflate;
  reconnects are the client's responsibility.

### 3.5 Open Waters AIS — optional / watch

- Claims an aisstream-compatible stream plus REST historical tracks (up to 366
  days per request), source attribution per event, and published per-source terms.
- Still beta with no SLA. Useful as a secondary live source or for spot-checking
  coverage, but not a dependency for v1.

### 3.6 Not selected

- **AISHub**: requires operating and sharing a receiver; 1 request/minute is too
  slow for a live map. Revisit if the project adds a community receiver network.
- **Kystverket**: excellent for Norway/Skagerrak, irrelevant to most of the Baltic.
- **Commercial providers**: the correct answer if the project needs guaranteed
  basin-wide coverage, satellite AIS, or an SLA. Budget several thousand euros per
  month; keep the source adapter interface so a switch is possible.

## 4. Expected coverage by sub-region

`Strong` = continuous shore coverage expected; `Partial` = coastal/opportunistic;
`Weak` = occasional; `—` = not covered by that source.

| Sub-region | Digitraffic | DMA | AISStream | HELCOM |
|---|---|---|---|---|
| Gulf of Finland | Strong | — | Partial | Strong |
| Finnish archipelago / Åland Sea | Strong | — | Partial | Strong |
| Gulf of Bothnia | Strong | — | Weak | Strong |
| Northern Baltic proper | Partial | — | Partial | Strong |
| Stockholm archipelago | Partial | — | Partial | Strong |
| Gotland basin | Weak | Partial | Partial | Strong |
| Danish straits / Kattegat | — | Strong | Partial | Strong |
| Bornholm basin | — | Partial | Partial | Strong |
| Gdansk Bay | — | — | Partial | Strong |
| Estonian / Latvian coast | — | — | Partial | Strong |

This table is an expectation, not a measurement. Phase 0 produces a measured
coverage map from a 24-hour sample and stores it as a fixture.

## 5. Licensing and attribution matrix

| Source | Store raw | Store derived | Redistribute | Required attribution |
|---|---|---|---|---|
| Digitraffic | Yes | Yes | Yes (CC BY 4.0) | "AIS data: Fintraffic / Digitraffic, CC BY 4.0" |
| DMA | Yes | Yes | Confirm PSI terms | "AIS data: Danish Maritime Authority / Beredskabsstyrelsen" |
| HELCOM | Per agreement | Per agreement | Usually restricted | Per agreement |
| AISStream | Unclear → avoid | Live-only by default | No | "Live AIS: aisstream.io" if used |
| Open Waters AIS | Per source terms | Per source terms | Per source terms | Per-event source string |
| OSM / OpenFreeMap | N/A | N/A | Yes | "© OpenStreetMap contributors", OpenFreeMap/OpenMapTiles |
| Wikimedia Commons photos | Cache allowed | Yes | Yes with license | Author, license, source link per image |

The About panel must show the active sources for the current view, because
coverage and attribution differ by region and time.

## 6. Ingestion strategy

### Live

```
Digitraffic MQTT ──┐
AISStream (opt.) ──┼─▶ normalize ─▶ dedupe ─▶ position (Timescale) ─▶ Redis ─▶ WebSocket
REST snapshot ─────┘
```

- Prefer MQTT/WebSocket push over polling.
- Poll Digitraffic REST only as a fallback and for static metadata (every 10 min).
- Identify the app in every request; respect 60 req/min for unidentified clients.
- Back off exponentially on 4xx/5xx; never hot-loop.
- Health metric: seconds since last message per source; alert if > 5 min.

### Historical backfill

```
DMA daily ZIP ─▶ download (idempotent) ─▶ stream/filter CSV ─▶ clean/normalize ─▶ COPY
HELCOM (by application) ─▶ agreed extract ─▶ clean/normalize ─▶ COPY
AISStream.io ─▶ filtered WebSocket ─▶ persist locally from now on ─▶ COPY
```

- **Digitraffic cannot be backfilled.** Its OpenAPI spec exposes only
  `/locations`, `/vessels` and `/vessels/{mmsi}`; there is no history endpoint.
  `/locations` stores one *latest fix per MMSI* and merely filters that table by
  timestamp. Verified in 2026-11: a 3-minute window returned ~360 unique MMSIs,
  while a fixed 2024-03-01 window returned 5 stale rows. Longer rolling windows
  accumulate distinct MMSIs, not trajectories. The local track therefore has to
  be built by polling from now on.
- Download once, verify size/hash, keep the ZIP in object storage with a
  `manifest.json` (source, date, bytes, sha256, license).
- Convert CSV to Parquet partitioned by `date`; this is 3–5× smaller and much
  faster for detector experiments.
- Load with `COPY` into a staging table, then merge/dedupe into `position`.
- Make every step resumable and idempotent; store a cursor per source/date.
- Backfill 30–90 days before launch so replay and the suspicious list are useful
  on day one.

### Sampling and fixtures

Capture one 24-hour slice of each source into `data/fixtures/` (downsampled where
needed for size). Fixtures drive integration tests, coverage measurement, and
detector calibration. Check the license before committing real tracks; if in
doubt, keep the fixture out of git and download it in CI.

## 7. Data-quality issues to design for

| Issue | Example | Handling |
|---|---|---|
| Sentinel coordinates | lat 91, lon 181, `0,0` | Drop before storage |
| Placeholder MMSI | ends in `000000`/`999999`, `111111111` | Exclude from vessel analysis |
| Base stations / AtoN | MMSI `00…`, `99…` | Separate tables; not vessels |
| MMSI reuse | same number, different ship over time | Identity epochs keyed by MMSI + IMO + static hash |
| Duplicate reports | several receivers hear one transmission | Dedupe by `(mmsi, ts)`; prefer `posAcc`, then source priority |
| Out-of-order / clock skew | receiver timestamps out of order | Sort by event time; record `received_at` separately |
| Sentinels in motion fields | SOG 102.3 kn, COG 360°, heading 511 | Null them; never use in detectors |
| Static data changes | name/type/dimensions change mid-voyage | Emit identity-inconsistency evidence |
| Fishing-vessel filtering | Digitraffic drops type 30 | Coverage note; do not infer absence |
| GNSS interference | many ships jump to one target | Cluster across vessels before blaming one |
| Axis-aligned jumps | one coordinate clearly corrupt | Suppress single-axis jumps (likely bit error) |

These rules are implemented in the cleaning layer and tested directly; see
[ANOMALY_DETECTION.md](ANOMALY_DETECTION.md) §3.

## 8. Phase 0 verification checklist

- [x] Digitraffic REST: gzip requirement, epoch-ms `from`/`to`, latest-per-MMSI
      semantics, response size, `Digitraffic-User` header. Verified in the source spike.
- [ ] Digitraffic: actual history horizon, rate limit under sustained polling,
      and MQTT stability over 24 h.
- [ ] DMA: latest available date, daily row count, schema for 2026, attribution
      wording, bulk download throughput.
- [ ] HELCOM: application route, timeline, cost, redistribution constraints.
- [ ] AISStream: written answer on storage/redistribution; Baltic message rate and
      coverage compared with Digitraffic for the same hour.
- [ ] Measure real Baltic volume: messages/hour, distinct MMSI, peak rate.
- [ ] Capture the 24-hour multi-source fixture and a coverage map.
- [ ] Record every finding in `docs/DECISIONS.md` (ADR-001/002) or a dated note.

## 9. Open questions

1. Is AISStream data allowed to be stored for replay, or only displayed live?
2. Can HELCOM access be obtained for a public, non-commercial app, and on what
   timeline?
3. Does Digitraffic history cover enough years to avoid depending on DMA for
   Finnish waters?
4. What attribution string does DMA require?
5. Is a commercial photo/vessel-data license available at a reasonable price if
   Commons coverage proves too thin?
6. Is the deployment public (legal review, abuse handling) or internal?

## 10. Offline reference data (UI)

These datasets are not AIS sources. They are vendored so the UI works with no
network access and stay far below the fixture budget.

| Data | File | License / attribution | Processing |
|---|---|---|---|
| Baltic land polygons | `web/data/baltic_land.geojson` | Natural Earth 1:50m land, public domain | Clipped to the Baltic bbox from `ne_50m_land.geojson`, coordinates rounded to 4 decimals; 32 kB |
| Receiver coverage mask | `web/data/coverage.geojson` | Derived from our own Digitraffic fixes | `scripts/analysis/coverage-mask.py`: 0.05° × 0.1° cells with fixes from ≥ 2 vessels in ≥ 2 distinct hours, position spikes and wholly inland cells dropped, closed by one cell; written as row-run rectangles; 64 kB. Loaded by `detector.LoadCoverageMaskFile` |
| MID → flag state | `internal/core/mid.go` | ITU-R M.585 assignments via [mids.json](https://github.com/michaeljfazio/MIDs), Apache-2.0 | Generated Go map with ISO 3166-1 alpha-2 code and country name; rendered as Unicode flag emoji |
| AIS ship type labels | `internal/core/shiptype.go` | ITU-R M.1371 / USCG AIS code tables | Hand-written range table; the code is operator-entered and unverified |

The shoreline is a coarse basemap only. It must not be used for navigation or
for judging land-crossing anomalies; a production detector needs a dedicated,
validated coastline source.

Regenerate the coverage mask from a copy of the reference DB (never the DB
itself), then run `make test`, which checks a few named points:

```sh
mkdir -p /tmp/x && cp data/ais-scope.db* /tmp/x/
python3 -I scripts/analysis/coverage-mask.py /tmp/x/ais-scope.db > web/data/coverage.geojson
```

The mask only knows where traffic was seen, so open water with no traffic
reads as uncovered. Regenerate it after collecting a longer or wider span.
