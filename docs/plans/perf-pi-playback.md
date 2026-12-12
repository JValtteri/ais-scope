# Plan: Raspberry Pi performance, mainly replay playback

Branch: `perf/pi-playback`. Investigated 2026-12-11 against a copy of the local
database (254,790 positions, 958 tracks, 70 h span, 42 MB), on x86. No ARM
emulator was available, so the Pi numbers below are estimates: pure-Go SQLite
on 32-bit ARM with an SD card is typically 10–20× slower than these figures.

## Findings

| # | Finding | Evidence |
|---|---|---|
| P1 | **Every playback bucket is a SQLite write transaction.** `Store.historicalFixes` builds a `replay_snapshot` per new bucket: it copies the previous snapshot (~1,000 rows), overlays a correlated `MAX(event_ts)` subquery, prunes, and commits. Playback never re-reads a warm bucket. | 200 sequential buckets: **48 ms avg, 101 ms worst** per bucket on x86. The WAL grew 4.4 MB during one playback. 70 % of CPU is in `sqlite3VdbeExec` and B-tree seeks. The same lookup by binary search over the in-RAM tracks: **0.18 ms** per bucket (~270× faster). On a Pi, that is roughly 0.5–1 s per bucket, but the UI asks for a new bucket every 200 ms. |
| P2 | **Replay never shows RAM-only traffic.** Normal fixes reach disk only on a graceful shutdown. Historical `Latest` reads disk snapshots and overlays only `b.latest`, and skips it when it is newer than `t`. Fixes in `b.history` are never consulted. | Replaying any time since the last restart shows vessels frozen at their last persisted fix, or missing. This is a correctness bug, and the fix for P1 solves it too. |
| P3 | **The per-IP rate limiter throttles playback.** The limit is 2 req/s with a burst of 60. Playback asks for 5 req/s for 40 s, plus the health polls. | Simulated at the UI's real pacing (serialized, 200 ms): **61 of 200 requests returned 429**. |
| P4 | **Ingest wipes the replay cache and blocks readers.** Every `UpsertFixes` call clears all replay snapshots. A flagged-track fix is written in its own transaction while `applyFix` holds the buffer's write lock, so API reads wait on SD-card fsyncs. | `traffic.go` `applyFix` → `writeFixesLocked` per fix; `store.go` `clearReplaySnapshots`. |
| P5 | **`/health` is uncached and scans everything.** It runs `COUNT(*)` over `position`, `MIN/MAX(event_ts)`, and `Buffer.Stats` loops over every RAM fix. Every open tab polls it every 5 s. | 40 ms per call on x86, which is roughly 0.5 s on a Pi. |
| P6 | **`/map/flags` is huge and rebuilt on every ingest.** It carries 96 vessels with full tracks: 25k points, **1.3 MB raw / 344 KB gzip**. It is rebuilt whenever the data version changes (every 60 s poll), with one SQLite track query per vessel. | 230 ms cold on x86. |
| P7 | **The memory budget undercounts actual RAM use.** `Load()` copies the entire disk history into `b.history`, so data on disk is duplicated in RAM. `core.Fix` has 5 pointer fields, and the budget assumes 192 B per fix. | **RSS 227 MB** while the budget reports 49 MB. A full 100 MiB budget would mean about 450+ MB RSS, which risks out-of-memory kills on a 1 GB Pi. |
| P8 | **The target is a Pi 3B+ on 32-bit Raspbian**, as the user confirmed: 4× Cortex-A53 at 1.4 GHz, **1 GB RAM**, SD card. `build_arm_binary.sh` builds GOARCH=arm (armv7, the correct target). It also sets `ARM=7`, which Go ignores; GOARM happens to default to 7 anyway. modernc SQLite does a lot of 64-bit integer math, which is slow on 32-bit ARM. | arm64 is **not** an option without reinstalling the OS, so assume armv7. CPU work and SQLite I/O are the real cost, and 1 GB RAM makes P7 critical. |
| P9 | **The playback payload is bloated.** Each bucket returns 18 fields per vessel, including flag emoji, country name and type label: 273 KB raw / 37 KB gzip. Playback needs about 6 fields, and metadata does not change between buckets. | `vesselPositionJSON` |
| P10 | **The benchmarks measure the wrong path.** `BenchmarkLatestHistoricalSnapshot` and the budget test time a *repeated warm* bucket, which playback never does. | `store_test.go:713` |

## Plan (in order)

1. **Benchmark first.** Add a benchmark and a budget test for "200 sequential
   distinct buckets" (the real playback pattern) and an HTTP-level playback
   simulator (`scripts/playback-bench.py` or a Go test) that reports latency
   and status codes. Record the baseline on x86 **and on the Pi**.
2. **In-memory replay index (fixes P1, P2).** Add a compact per-MMSI time
   series to `traffic.Buffer`: column slices of `ts int64`, `lat/lon float32`,
   and `sog/cog int16` (tenths). Append every recorded fix to it, whether it
   is RAM-only or persisted, and seed it from disk in `Load`. `AsOf(t, bbox)`
   binary-searches each track. Use the SQLite path only for times older than
   the index horizon. Remove the `replay_snapshot` tables and drop them on
   open.
3. **Batched compact frames (fixes P3, P9).** Add an endpoint such as
   `/api/v1/replay/frames?from=&to=&step=` that returns N buckets per request
   as columnar arrays (`mmsi[]`, `lon[]`, `lat[]`, `cog[]`, `sog[]`, `age[]`).
   Fetch vessel metadata once per MMSI and cache it on the client. The client
   prefetches ahead of the playhead and **interpolates** between frames, which
   also fixes vessels jumping between 21-minute buckets. A 40 s playback then
   takes about 10–20 requests instead of 200.
4. **Rate limiter.** Don't charge 304s and response-cache hits against the
   budget, or weight requests by cost. Keep the heavy-endpoint semaphore.
5. **Ingest writes.** Collect the flagged fixes and anomalies to persist while
   holding the lock, then write them in **one transaction per snapshot after
   releasing the lock**. With step 2 done, nothing invalidates a replay cache
   any more.
6. **Cheap health.** Keep counters up to date incrementally from
   upsert/prune results and the index's first/last fix. Cache the response
   for the poll interval.
7. **Lighter flags payload.** Simplify tracks server-side (Douglas–Peucker
   to the screen tolerance at full-map zoom). Send full points only for
   incident windows, and fetch the full track on selection, which `/track`
   already does. Consider `?since=version` deltas.
8. **Memory.** Stop loading the persisted history into `b.history`; the
   index from step 2 covers replay. Use the compact representation for
   `history` and `recent`, and fix `approxFixBytes` so it matches measured
   RSS. Add a test that checks RSS against the budget.
9. **Build.** Add a `make build-pi` target (`GOOS=linux GOARCH=arm GOARM=7
   CGO_ENABLED=0`), fix the `ARM=7` typo, and pass `-ldflags="-s -w"` to cut
   binary size. Set a sensible `GOMEMLIMIT` default (e.g. 300 MiB) for the
   1 GB Pi. Mention in the docs that 64-bit Raspberry Pi OS would help, as
   an optional operations change, but don't assume it.
10. **Gate.** Update `docs/TESTING.md` budgets: ≤ 2 ms per distinct bucket on
    x86, no SQLite writes during playback, and zero 429s in the playback
    simulation.

## Measurements

Distinct-bucket playback is measured at two levels:

- Go: `go test ./internal/traffic -run Playback -bench Playback -benchtime 3x`
  plays 200 distinct buckets through `Buffer.Latest` (the `/api/v1/vessels`
  path). `TestPlaybackDistinctBucketsBudget` guards the average per bucket.
  `BenchmarkPlaybackReferenceDB` runs the same playback over a real database
  when `AIS_SCOPE_BENCH_DB` points at one; it copies the file to a temporary
  directory first.
- HTTP: `scripts/analysis/playback-bench.py`, paced (UI timing) and
  `--no-pace`, 30 s apart, against a server on a copy of the reference DB
  with `-poll 0`. With `--no-pace` most requests hit the rate limiter (P3),
  so its percentiles mix 429s with real responses; use the Go benchmark for
  raw per-bucket cost.

| When | Where | Go fixture (300 vessels, 18k fixes) | Go reference DB | HTTP paced | HTTP `--no-pace` |
|---|---|---|---|---|---|
| Step 1 baseline, 2026-12-12 | x86 (Ryzen 3 4450U) | 11.4 ms/bucket, worst 23 ms | 36.7 ms/bucket, worst 95 ms | 138×200, 62×429; p50 70 ms, p90 94 ms, p99 151 ms; WAL grew to 4.4 MB | 66×200, 134×429; p50 0.6 ms (429s), p90 67 ms, max 127 ms |
| Step 2 (replay index), 2026-12-12 | x86 (Ryzen 3 4450U) | 0.40–0.45 ms/bucket, worst 2.4 ms | 0.90 ms/bucket, worst 8.6 ms | 138×200, 62×429; p50 27 ms, p90 35 ms, p99 44 ms; WAL unchanged | 61×200, 139×429; p50 0.8 ms (429s), p90 26 ms, max 30 ms; WAL unchanged |
| Step 3 (batched frames), 2026-12-12 | x86 (Ryzen 3 4450U) | — | — | `--frames`: 18 requests (10 frames + 8 health), 0×429, 0 stalls; frames p50 52 ms, p95 84 ms; 308 KB gzip per 20-frame batch | `--frames --no-pace`: 10×200; p50 62 ms, max 80 ms |
| Steps 4–6, 2026-12-12 | x86 (Ryzen 3 4450U) | — | — | before → after: `--frames` 18 requests, 0×429, frames p50 60→61 ms, p95 80→86 ms (unchanged, noise); legacy paced 138×200 / 62×429 both before and after (200 distinct buckets are all cache misses, so all are still charged) | — |
| Steps 1–6, 2026-12-12 (remote, live DB) | Pi 3B+ | — | — | `--frames`: 20 requests, 0×429, 0 stalls; frames p50 841 ms, p95 1,099 ms; 402 KB gzip per batch (fails the 150 ms target). See `tickets/README.md` for per-endpoint ratios (6–12× x86) | — |

After step 2 the HTTP time is mostly JSON encoding and gzip of the
~1,000-vessel, 18-field payload (P9, step 3). The 429 share is unchanged
because the rate limiter is step 4.

`/health` on the reference DB copy (x86, 20 sequential curls): **70 ms p50,
74 ms max before steps 4–6**; after, 0.5 ms p50 / 1.0 ms max for cached hits
and 0.7–1.3 ms when the cache has expired and the body is rebuilt.

### Ticket 09 notes (Pi latency: flags, frames, flagged share)

x86 (Ryzen 3 4450U), server on a copy of the reference DB with `-poll 0
-retention 96h`, ticket probe (median cache miss minus cache hit, 3 samples).
Pi estimate: x86 times 7 for `/map/flags` (CPU-bound now) and 12 for frames.
"Pi-shaped" rebuilds `/map/flags` from the Pi's own `/map/flags` response
(3,487 findings, 1.22 MB gzip; `BenchmarkPiShapedFlags`).

| Request | Before | After | Pi estimate after |
|---|---|---|---|
| `/map/flags` (reference DB, 259 KB gzip) | 179–207 ms | 47 ms | ~0.3 s |
| `/map/flags` Pi-shaped (1.22 MB gzip) | 264 ms (Pi measured 4.4 s) | 114 ms | ~0.8–1.9 s (7–17×) |
| `/replay/frames` 20 × 60 s, full | 66–68 ms, 394 KB | 20 ms, 394 KB | ~240 ms |
| `/replay/frames` 20 × 60 s, `delta=1` (the UI's request) | — | 6 ms, 59 KB | **~70 ms** (target 150 ms) |
| flagged-share recount (`historyBalance`, 13k findings) | 33 ms | 8.7 ms | ~0.1 s |

- `/map/flags`: tracks come from the replay index (`Buffer.MapTrack`), not
  one SQLite query per vessel. Vessel and related-vessel names come from the
  metadata cache in one batch. Each finding's JSON is reused from the last
  build when none of its inputs changed (`internal/api/flagjson.go`), and
  the payload is assembled by hand in sorted key order. The bytes are
  identical to before on the reference DB. Incidents are now fully ordered,
  so an unchanged data set keeps its ETag. ETags use CRC-64 instead of
  SHA-256, which has no assembly on 32-bit ARM.
- Remaining `/map/flags` cost on the Pi is gzip of the ~8.4 MB raw payload,
  and the anomaly query. About 37 % of the raw bytes is the per-item
  `incidents` array, which the UI rebuilds from `anomalies` (`loadFlags`).
  Dropping it is the next lever, but it changes the API contract, so it was
  not done here. Ticket 02's prune of stale findings also shrinks the payload.
- `/replay/frames`: `Buffer.FrameEntries` walks an MMSI-sorted track list,
  looks up the live overlay once per batch, cuts to `limit` by quickselect,
  and writes numbers from the fixed-point integers. With `delta=1`
  (`web/replay-frames.js` `decodeFrames`), every frame after a batch's
  first sends only new or changed vessels plus `drop`. On the reference DB,
  85 % of entries repeat at a 60 s step, because history keeps one fix per
  5–10 min.
- `/health` flagged share: the recount used to read the anomaly table (and
  its evidence) three times. It now uses a materialised flagged-MMSI set
  over the new `anomaly_related_mmsi_idx` index, one primary-key seek per
  flagged vessel for the oldest fix, and an early-exit walk of the event-time
  index for the oldest unflagged fix. The Prune deletes use the same index.
- Not done: the newest frame (`t` at or after the newest recorded fix) still
  uses the SQLite `Latest` path, and the persist queue is still not counted
  in RAM accounting (its constants are amd64).
- UI: regional zones are drawn and picked only when the replay time is
  inside their span, padded by `INCIDENT_WINDOW_MS`. The live view shows all
  zones. Every zone still hides the jump markers stacked on it
  (`zonesAt`, `scene.visibleZones`).

### Step 7 notes (flags payload)

Reference DB copy on x86, `serve -poll 0`, first request of each encoding
to `/api/v1/map/flags?limit=100` (both are cache misses; the cache is keyed
per encoding):

| | raw | gzip (BestSpeed) | points (96 vessels) | cold latency |
|---|---|---|---|---|
| Before | 1,332 KB | 426 KB | 25,099 | 247 ms raw, 193 ms gzip |
| After | 622 KB | 138 KB | 5,134 | 239 ms raw, 210 ms gzip |

- `internal/api/flagtrack.go`: every fix within ±1 h of any finding (all
  findings, not just the first per incident, so it is a superset of the
  client's `INCIDENT_WINDOW_MS` windows), its two neighbours, and the track
  endpoints are sent unchanged; the rest is Douglas–Peucker at 0.01° (about
  half a pixel at full-map zoom). The client draws flagged tracks only inside
  incident windows (`incidentTrackSegments` → `classifiedTrackRuns`), and
  selection fetches `/vessels/{mmsi}/track?limit=5000` (`loadSelection`), so
  nothing visible changes.
- Contract: `items` and every field are unchanged; added `points_total` (fix
  count before simplification).
- The remaining raw bytes are mostly `anomalies`/`incidents` evidence.
- Cold latency is unchanged: it is the per-vessel `vesselInfo` and track
  queries, not encoding. Not addressed here; `?since=version` deltas also not
  done.

### Step 10 notes (gate)

- Budgets are listed with the test that enforces each in `docs/TESTING.md`
  section 1.3. New: `TestFramesPlaybackHasNo429` (boot plus two full unpaced
  200-frame playbacks through one server; 19 of 60 burst tokens charged) and
  `TestMapFlagsPayloadBudget` (100 vessels × 500 fixes: 5.4 KB/vessel against
  an 8 KB budget; it fails at 17.7 KB/vessel with simplification off).
  `playback-bench.py --frames` now exits non-zero on any 429.
- Re-run on the reference DB copy after step 7: `--frames` paced 18×200,
  0×429, 0 stalls, frames p50 60 ms / p95 73 ms; `--frames --no-pace` 10×200.
  WAL size and mtime unchanged across playback (it grows once at startup).
- Still by hand: reference-DB flags size, and everything on the Pi.

### Step 8 notes (memory)

Reference DB copy on x86, `serve -poll 0`, VmRSS from `/proc/<pid>/status`
after load, then after a `--frames --no-pace` and a legacy `--no-pace`
playback run:

| | RSS after load | RSS after playback (peak) | Accounted (`/health` `ram.bytes`) |
|---|---|---|---|
| Before (6801d60) | 231 MB | 198 MB (peak 259 MB) | 51.7 MB (history only; replay index not counted) |
| After step 8 | 48 MB | 70 MB (peak 72 MB) | 12.7 MB (live 7.4, replay 5.1, vessel cache 0.2; no RAM-only history yet) |

The remaining ~35 MB of RSS over the accounted total is fixed overhead: the
Go runtime and GC headroom, the mapped binary, SQLite's page cache, and the
response cache during playback. Synthetic load (`TestRAMAccountingMatchesHeap`,
1,000 vessels × 70 h recorded at 10 min, 420k RAM-only history fixes):
accounted 54.3 MiB vs. measured heap 57.6 MiB (ratio 1.06), test-process
RSS 131 MiB. With a 24 MiB budget: accounted 22.7 MiB, heap 22.3 MiB, RSS
65 MiB. `AIS_SCOPE_MEM_FULL=1` feeds the full 1 fix/min stream (4.2 M
fixes, ~35 s); same numbers, because history keeps one fix per 10 min.

- `Load` streams the stored tracks one vessel at a time
  (`store.EachTrack`) into the replay index, `latest`, `recent` and the
  incident state. The disk history is no longer copied into `history`, so
  `Flush` after a restart writes only the newest fixes, and `/health`
  `ram.positions` counts RAM-only fixes plus one per track.
- `history` (`history.go`) holds RAM-only fixes as a pointer-free 72-byte
  `storedFix` instead of a 160-byte `core.Fix` plus up to five heap
  objects. It is lossless (full-precision floats, presence bits, nanosecond
  times, interned source); `FlagCode` is not stored because history fixes
  never carry one. Each track manages its own array, so eviction from the
  front releases memory and the accounted bytes are the held bytes.
- `recent` is unchanged (still `[]core.Fix`, same semantics), because the
  detectors and `detect/rule-tuning` read it directly. It is counted in the
  budget (~230 B per fix).
- The RAM budget (`MaxRAMBytes`) now counts everything: history and pending
  flags (evictable), newest fixes and detector windows, the replay index and
  the vessel metadata cache. Only history and pending flags are evicted;
  the replay index keeps its own 32 MiB cap inside the total. Eviction now
  goes down to 15/16 of the budget through a heap of track heads, instead
  of a scan over all tracks per evicted fix (that was ~1,000 map steps per
  fix at the budget). Per-item constants were measured on amd64; they
  overestimate on 32-bit ARM.
- Pending (RAM-only) anomalies were evicted against `ramBytes` but never
  added to it; they are now counted when queued.
- The replay index is pruned after each `Store.Prune`, using
  `Store.PruneCutoffs`: unflagged tracks lose fixes older than the
  unflagged retention, flagged tracks (per `Buffer.flagged`) older than the
  flagged retention, both raised by any size-cap deletion so far. RAM-only
  history is pruned from the index the same way, so replay matches what
  disk will hold. A track whose findings have expired from the anomaly
  table still counts as flagged in RAM until restart, so the index can keep
  slightly more than disk.
- The response cache has a 16 MiB body cap (entries closest to expiry go
  first; bodies over 4 MiB are not cached). Before, 256 entries of replay
  frames could hold 75–190 MB.
- Not done: the persist queue is still not counted (empty between
  snapshots); 32-bit ARM RSS not measured.

### Steps 4–6 notes

- Step 4 (`internal/api/limits.go`): a request still needs a token to be
  admitted, but the token is refunded when the handler calls `markFree`:
  a response-cache hit (200 or 304) and a cached `/health`. Only cache misses
  use up the budget. Rate and burst are unchanged, and so is the
  heavy-endpoint semaphore. The legacy one-`/vessels`-per-bucket playback
  still gets 62 of 200 requests rejected, because every distinct bucket is a
  miss. The UI no longer plays back that way (step 3). Seeking while paused
  still uses it, but at human pace. Weighting misses by cost was not needed.
- Step 5 (`internal/traffic/persist.go`, `store.PersistBatch`): `applyFix`
  no longer writes. It queues the flagged fix, its anomalies and, on a first
  flag, the promoted RAM history. `Ingest` writes the queue in one
  transaction after the fix loop, outside `Buffer.mu`, and before `Prune` as
  before. `Flush` drains the queue first, so a newer RAM copy of a fix wins.
  - Visibility: `Fixes` and `Anomalies` merge the queued and in-flight rows,
    and now read RAM before SQLite, so a row moving to disk is always seen
    in one of the two.
  - Failure: a failed batch goes back to the front of the queue, and the
    next snapshot or `Flush` retries it. Writers are serialized, so batches
    commit in queue order. Upserts are idempotent, so a retry cannot
    duplicate rows. While the disk keeps failing, the queue is capped at
    50k fixes and 10k anomalies, oldest dropped and logged. Ingest returns
    the error and does not bump the version, as before.
  - Crash: a crash before the commit loses that snapshot's flagged rows,
    the same as a crash before the old per-fix writes. `Load` clears the
    queue, because after `ResetIncidents` queued rows would carry stale
    incident ids.
  - Merge note for `detect/rule-tuning`: `writeFixesLocked` and
    `writeAnomaliesLocked` are gone. Persist evidence windows with
    `queueFixesLocked` and `queueAnomaliesLocked` under the lock; they are
    then written in the same snapshot transaction.
  - Queued fixes are not counted in `ramBytes`; the queue is empty between
    snapshots.
- Step 6 (`internal/api/health.go`, `Store.Stats`, `Buffer.Stats`):
  - Store row counts are counted once at `Open`, then kept from upsert
    results and prune deletes. Upserts are now an `INSERT … DO NOTHING`
    plus an `UPDATE` when the row exists, because a single upsert reports
    one change either way. Vessel MMSIs are kept as a set. Writes by
    another process to the same file are only picked up on the next `Open`.
  - The span now uses two scalar `MIN`/`MAX` subqueries. A combined
    `SELECT MIN(), MAX()` makes SQLite scan the whole index.
  - `Buffer.Stats` keeps a history fix counter and the newest live fix time,
    and takes the span from the replay index's oldest and newest fix (the
    index tracks `oldest`; trim recomputes it).
  - `/health` is cached for 5 s, the UI poll interval, and is rebuilt
    earlier when the data version changes. Concurrent polls coalesce.
- `make test-frontend`: the earlier failure on `replay-frames.test.html`
  that printed no results was most likely the fixed port 18191. A concurrent
  run from another worktree served its own `web/`, so the page came back as
  a 404 with no results block. The page passed 20 of 20 runs on its own
  port. The script now picks a free port, checks that its own server is the
  one answering, and prints the page dump when it holds no results.

### Step 3 notes

- Endpoints (`internal/api/replay.go`):
  `GET /api/v1/replay/frames?from=&to=&step=<ms>[&bbox=][&limit=]` returns
  frames at `from, from+step, … ≤ to`, plus `to` itself when it is off the
  grid. Each frame is `{"t": <ms>, "mmsi": [], "lon": [], "lat": [], "cog": [],
  "sog": [], "heading": [], "age": []}`, sorted by MMSI; lon/lat have 5
  decimals, motion 1 decimal or null, age is whole seconds. Each frame holds
  exactly the fixes `/vessels?t=` returns (`TestReplayFramesMatchPerBucketVessels`).
  Caps: 32 frames and 40,000 entries per response, cut after a whole frame,
  with `truncated` and `next`. `limit` is per frame, as on `/vessels`.
  `GET /api/v1/replay/vessels?mmsi=a,b,…` (≤ 1,000) returns the metadata
  fields of a `/vessels` item, served from the traffic metadata cache. Both
  go through the response cache/ETag and the heavy-endpoint semaphore.
  `traffic.Buffer.Frames` answers all index-covered frames under one read
  lock; the current time and pre-horizon times fall back to `Latest`.
- The response cache now gzips at `BestSpeed`: a 750 KB frames batch took
  ~40 ms at the default level and ~8 ms at level 1, for ~11 % more bytes.
  This also applies to `/map/flags`.
- Client (`web/replay-frames.js`, `createBatchPrefetcher` in
  `web/vessel-loader.js`, `createPlaybackClock` in `web/replay-clock.js`):
  the frame grid is the existing 200-bucket snapshot grid; batches are 20
  frames (the last one also carries the newest fix), so the full range is 10
  requests. The batch under the playhead and two ahead are kept loaded, one
  request at a time; a failed batch is retried after 1 s. Frames are kept
  across playbacks while the stored range is unchanged. If the playhead
  reaches unloaded frames the clock pauses ("buffering") and resumes at the
  same rate. Metadata is seeded from every `/vessels` response and fetched in
  chunks of 500 for MMSIs never seen; vessels without metadata yet render
  with placeholders.
- Interpolation is by fix time, not frame time; course and heading turn the
  short way. Two fixes more than `max(30 min, 2 × step)` apart (42 min on
  the reference range) are drawn as a jump at the newer fix's time, so an
  AIS gap never looks like continuous motion. A vessel missing from the next
  frame stays at its last fix until that frame; one that is new appears at
  its first fix time. `stale_s` is measured from the newest real fix at or
  before the playhead.
- The map redraws every animation frame during playback; the sidebar list
  refreshes at most every 500 ms. Pausing keeps the interpolated positions;
  seeking while paused uses the single-snapshot `/vessels` path as before;
  the end of playback hands over to a `/vessels` snapshot.
- The clock exposes `setSpeed(speed, now)` (0.25–8×, keeps the playhead) and
  `pause`/`resume`. `app.js` wraps it as `setPlaybackSpeed()` and, until a
  control exists, `window.aisScopePlayback.setSpeed()`. The speed is kept
  across plays.
- Real UI, headless Chromium over CDP (40 s playback of the full range from
  0): 19 API requests in total: 10 `/replay/frames` (all 200, 45–80 ms),
  8 `/health` polls, 1 final `/vessels`; 0 metadata requests (the boot
  snapshot covered every MMSI); no 429s. Before: 200 `/vessels` requests,
  62 of them 429.
- Not done: delta encoding between frames (35 % of entries repeat the
  previous frame's fix; gzip already removes much of that), and the final
  frame at the newest fix still goes through the SQLite `Latest` path.

### Step 2 notes

- The compact fix storage is `internal/traffic/compact.go` (`CompactFix`,
  `Series`), kept free of buffer state so other code, such as the planned
  high-resolution ring buffer in `detect/rule-tuning`, can reuse it.
- Deviations from the plan, chosen as the conservative option:
  - Coordinates are int32 fixed-point at 1e-7 degree instead of float32.
    It is the same 4 bytes, but has uniform ~1 cm precision and round-trips
    the API's 7-decimal output exactly.
  - Heading (int16 tenths) and the position-accuracy bit are kept too, so
    the `/vessels` response for a replay bucket has the same fields as before.
    A fix is 23 bytes.
  - Vessel metadata for replay comes from a small cache in `traffic`
    (`vesselcache.go`), invalidated by `Ingest` when it writes metadata.
    Without it the per-bucket `VesselsByMMSI` query was 80 % of the cost
    (4.1 ms/bucket on the reference DB).
- The index is capped by `Config.ReplayIndexBytes` (32 MiB, about 1.3 M
  fixes; the reference DB uses ~6 MB). When it is trimmed, a horizon advances
  by an eighth of the indexed span. Each vessel keeps its newest fix before the
  horizon as an anchor. A vessel that was silent for more than 24 h before the
  horizon is dropped. Times before the horizon use a read-only SQLite
  `MAX(event_ts) GROUP BY mmsi` query (~3.5 ms on the 5,000-fix store fixture,
  so expect far more on a Pi; it should be rare).
- If the database has at least `loadLimit` (1 M) positions, `Load` cannot
  seed the index completely. `AllFixes` is ordered by MMSI, so whole vessels
  are missing. The horizon is then set just after the loaded data, and all
  older times read SQLite.
- The index is not pruned when the store prunes. Replay can show positions
  that are no longer on disk. This includes RAM-only history the RAM budget
  evicted from `history`.
- Current-time lookups (at or after the index's newest fix) still use the old
  `latest_position` path unchanged.
- Step 8 should account for the index in the RAM budget. It is reported in
  `traffic.Stats` (`ReplayFixes`, `ReplayBytes`) but not counted against
  `MaxRAMBytes`.

## Handoff: how to start (for a fresh session)

- Read this file, then the code in the order of the findings table. The main
  paths are `internal/store/store.go` (`Latest`, `historicalFixes`,
  `buildReplaySnapshot`), `internal/traffic/traffic.go` (`Load`, `applyFix`,
  `Latest`, `Stats`), `internal/api/{server,cache,limits}.go`, and
  `web/{app.js,replay-clock.js,vessel-loader.js}`.
- Reference data: `data/ais-scope.db` is gitignored and lives only on the
  developer machine. **Always work on a copy**, e.g.
  `cp data/ais-scope.db* /tmp/x/`.
- Reproduce the baseline:
  ```bash
  go build -o /tmp/x/ais-scope ./cmd/ais-scope
  /tmp/x/ais-scope serve -db /tmp/x/ais-scope.db -web web -addr 127.0.0.1:18080 -poll 0 &
  python3 -I scripts/analysis/playback-bench.py http://127.0.0.1:18080
  ```
  Baseline on x86, 2026-12-11: about 30 % 429s at UI pacing, p50 ≈ 70 ms per
  bucket. Use `--no-pace` for raw latency, and wait 30 s between runs.
- On the Pi, run the same script from a laptop against the Pi's address.
  Record the results in this file before and after each step.
- Steps 1–2 come first; most of the rest depends on the replay index.
  Commit each numbered step separately with its test.

## Acceptance (measured on the Pi)

- A 40 s playback of the full range has zero 429s and p95 request latency
  under 150 ms. Vessels move smoothly, with no 20-minute jumps.
- Replaying the time since the last restart shows the same vessels as live view
  did at that time.
- No SQLite writes happen during playback (WAL size unchanged).
- RSS stays within the configured RAM budget plus a fixed overhead.

## Coordination with the other branches

- This branch owns `web/replay-clock.js`, `web/vessel-loader.js`, the
  playback/slider handlers in `web/app.js`, `internal/store`, the read paths
  in `internal/traffic`, and `internal/api/{cache,limits}.go`.
- `ui/triage-and-layout` avoids the playback handlers. If it adds
  speed/URL controls, they go through the clock API added here.
- `detect/rule-tuning` changes detector wiring in `traffic.New` and
  `cmd/ais-scope`. Rebase to pick it up; there is no logical overlap.
