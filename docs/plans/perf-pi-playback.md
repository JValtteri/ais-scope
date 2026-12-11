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
| P8 | **The binary is 32-bit ARM.** `build_arm_binary.sh` builds GOARCH=arm. It also sets `ARM=7`, which Go ignores (it happens to default to GOARM=7). modernc SQLite does a lot of 64-bit integer math, which is slow on 32-bit ARM. | If the Pi runs a 64-bit OS (Pi 3/4/5 can), an arm64 build is a cheap win. |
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
9. **Build.** Add Makefile targets for `GOARCH=arm64` and `GOARCH=arm GOARM=7`,
   fix the `ARM=7` typo, and document which one to use per Pi model/OS.
10. **Gate.** Update `docs/TESTING.md` budgets: ≤ 2 ms per distinct bucket on
    x86, no SQLite writes during playback, and zero 429s in the playback
    simulation.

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
