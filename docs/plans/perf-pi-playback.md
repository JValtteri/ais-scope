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
| Steps 1–2 | Pi 3B+ | not measured yet | | | |

After step 2 the HTTP time is mostly JSON encoding and gzip of the
~1,000-vessel, 18-field payload (P9, step 3). The 429 share is unchanged
because the rate limiter is step 4.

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
