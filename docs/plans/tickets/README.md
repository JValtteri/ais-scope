# Tickets (split from REMAINING.md, 2026-12-12)

One ticket per agent or session. Read `../REMAINING.md` "Rules for whoever
resumes" first: never run `reevaluate` on `data/ais-scope.db`; work on a copy.

| # | Ticket | Area | Depends on | Priority | Status |
|---|---|---|---|---|---|
| 01 | [Live ENCOUNTER re-fires every poll](01-encounter-refire.md) | `internal/detector/encounter.go` | — | **high** (bug, live) | done |
| 02 | [Stale findings pin the DB at its cap on the Pi](02-db-cap-stale-findings.md) | `internal/store` | — | **high** (Pi keeps only ~11 h of traffic) | done |
| 03 | [Regional interference zones in `/map/flags` and UI](03-regional-zones.md) | `internal/api/flags*`, `web/` | — | medium | done |
| 04 | [Correlated-jumps decision + reseed heading skip](04-correlated-jumps-and-reseed.md) | `internal/detector` | — | medium | done |
| 05 | [Step 6 docs and dry-run diff](05-step6-docs-dryrun.md) | `docs/` | 03, 04 | medium | open |
| 06 | [Coverage mask generator](06-coverage-mask.md) | `scripts/`, `web/data/` | — | medium | done |
| 07 | [Gap rework: blackout-as-cover](07-gap-rework.md) | `internal/detector/darkgap*` | 06 | **high** (biggest noise source) | open |
| 08 | [Rarity-based significance](08-significance.md) | `internal/detector`, `internal/api` | 07 preferred | medium | open |
| 09 | [Pi latency: `/map/flags` and replay frames](09-pi-latency.md) | `internal/api`, `internal/traffic` | 02, 03 | medium | open |
| 10 | [Small UI leftovers](10-ui-leftovers.md) | `web/` | — | low | done |
| 11 | [Final pass (step 9)](11-final-pass.md) | all | everything else | last | open |
| 12 | [On-Pi measurements (needs shell on the Pi)](12-pi-measure.md) | ops | — | user | open |

Closing a ticket: add `**Status: done**` (with commit refs) under its title
and set its row here to `done`.

Tickets 01, 02, 03, 04, 06, 10 can run in parallel: they touch separate files.

## Pi vs x86, measured 2026-12-12

Pi 3B+ (armv7) at https://ais.512.fi against the dev laptop (Ryzen 3 PRO 4450U)
running the same build on a copy of `data/ais-scope.db` with `-poll 0`.
"Server" = median cache-miss time minus median cache-hit time on a kept-alive
connection (3 samples each), so network and TLS are subtracted.

| Request | x86 bytes | x86 server | Pi bytes | Pi server | Ratio |
|---|---|---|---|---|---|
| `/vessels` latest, bbox, limit 1000 | 64 KB | 51 ms | 65 KB | 370 ms | **7.3×** |
| `/anomalies?limit=500` | 80 KB | 37 ms | 60 KB | 228 ms | **6.2×** |
| `/replay/frames`, 20 × 60 s | 394 KB | 64 ms | 400 KB | 771 ms | **12×** |
| `/map/flags` | 259 KB | 192 ms | 1.26 MB | 4,439 ms | 4.8× per byte, 23× absolute |
| `playback-bench.py --frames` (40 s) | 110 KB/batch | p50 27, p95 90 ms | 402 KB/batch | p50 841, p95 1,099 ms | — |

Rule of thumb: **CPU-bound handlers are 6–8× slower on the Pi; SQLite or
allocation-heavy paths 10–12×.** The older estimate in `perf-pi-playback.md`
(10–20×) was pessimistic for JSON paths. Playback had 0 stalls and 0×429,
but frames p95 is 1.1 s against the 150 ms acceptance target.

Pi state at measurement: 17.97 M rows ingested, 1,790 live tracks, RAM budget
13 MB used, DB **104.5 MB of 104.9 MB cap**, oldest position 09:40 UTC today
(retention is 96 h), 13,285 stored findings going back to 2026-11-26.
