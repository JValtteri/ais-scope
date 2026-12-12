# Remaining work (as of 2026-12-12)

All three improvement branches are merged into `main`. The perf
(`perf-pi-playback.md`) and UI (`ui-triage-and-layout.md`) plans are
fully implemented. The detection plan (`detect-rule-tuning.md`) is partly
done. Read that plan's status sections for details. This file lists only
what is left, in the recommended order.

## Rules for whoever resumes

- Reference data is `data/ais-scope.db`. It is gitignored and lives only on
  the developer machine. **Never run `reevaluate` on it.** Copy it first:
  `mkdir -p /tmp/x && cp data/ais-scope.db* /tmp/x/`.
- Baselines: `python3 -I scripts/analysis/anomaly-audit.py /tmp/x/ais-scope.db`
  and `ais-scope reevaluate -db /tmp/x/ais-scope.db -dry-run -report=json`.
- Scenario fixtures live in `internal/detector/testdata/scenarios/`. A
  requirement that is not met yet carries a `pending: step N` marker. Remove
  the marker when a step makes the requirement pass; the test fails until
  you do.
- Keep each agent or session to one item below. Each item touches a
  separate area.
- **The work is split into tickets in `tickets/`** (see `tickets/README.md`),
  including two new high-priority bugs found on the Pi on 2026-12-12: live
  `ENCOUNTER` re-fires every poll (ticket 01), and stale findings pin the
  DB at its size cap, so the Pi keeps only about 11 h of traffic (ticket 02).

## Detection plan: done

Steps 1 to 9 are implemented (tickets 01 to 11): the interference tracker
(step 6), blackout-as-cover gaps (step 5, ticket 07), rarity-based
significance (step 7, ticket 08; four rates fitted, see
`ANOMALY_DETECTION.md` 6.5) and the final pass (step 9, ticket 11:
`interference-v0.2`, dry-run recorded in the plan's "Step 9 status").

## Still open

1. **Ticket 12: on-Pi RSS, 24 h soak and I/O.** Needs a shell on the Pi.
   See the last section.
2. **Production Pi DB cleanup.** The user's decision. Procedures: ticket 01
   (delete repeated live `ENCOUNTER` rows, SQL below) and ticket 02 (stale
   findings pinning the DB at its size cap). Run them on a copy first.
3. **Drop `incidents` from `/map/flags`.** The field is still served and is
   redundant with the replay data.
4. **Newest replay frame still on SQLite.** Every other frame is served from
   RAM.
5. **Persist queue missing from RAM accounting.**

## Known small issues

- The 8 live findings in the reference DB predate the `reevaluated` evidence
  mark. Reevaluate treats them as live forever, so delete them by hand if
  rules change.
- Live `ENCOUNTER` rows from `encounter-v0.2` repeat one meeting about once a
  minute (ticket 01; Pi 2026-12-12: 511 rows, 25 meetings). They have no
  `reevaluated` mark, so reevaluate keeps them. On a copy of the DB, delete
  every live row that an earlier live row of the same pair overlaps:

  ```sql
  DELETE FROM anomaly WHERE id IN (
    SELECT a.id FROM anomaly a
    WHERE a.code = 'ENCOUNTER'
      AND json_extract(a.evidence, '$.reevaluated') IS NULL
      AND EXISTS (SELECT 1 FROM anomaly b
        WHERE b.code = 'ENCOUNTER' AND b.id <> a.id
          AND b.mmsi = a.mmsi AND b.related_mmsi = a.related_mmsi
          AND json_extract(b.evidence, '$.reevaluated') IS NULL
          AND b.started_at < a.started_at
          AND unixepoch(json_extract(b.evidence, '$.encounter_ended_at')) * 1000
              >= a.started_at));
  ```

  Checked against the Pi export: 486 deleted, 25 kept. On the local
  reference DB: 186 of 195.
- The land mask (step 6) adds 27 `LAND_CROSSING` on the reference DB.
  About 16 are sink jumps slower than the 200 kn opening rule on sparse
  stored history, so the tracker misses them; the rest are straight lines
  across the coast over long gaps. See the plan's step 6 status.
- Recommended next detection additions:
  - seabed cable/pipeline corridors, which would raise anchor-drag severity;
  - more harbours outside the Gulf of Finland.

## UI / perf leftovers (minor)

- No `hashchange` listener: editing the URL hash by hand needs a reload.
  Playback speed is neither saved nor put in the hash.
- Jump stubs can't be hovered or clicked. About 70 markers are stacked on
  the exact sink position; the `regional` zone rendering (1a) should
  replace them.
- The gap line colour has 2.15:1 contrast against water.
- Replay frames: there is no delta encoding (about 35 % of entries repeat),
  and the newest frame still uses the SQLite path (open item 4). The incident window is
  1 h, set as a Go constant in `internal/api/flagtrack.go`; it must match
  `INCIDENT_WINDOW_MS` in `web/track-sections.js`.
- The persist queue isn't counted in RAM accounting (open item 5). Size constants were
  measured on amd64, so they overestimate on 32-bit ARM.

## Not yet done anywhere: measure on the Pi

HTTP latency was measured remotely on 2026-12-12 (`tickets/README.md`):
the Pi is 6–8× slower than x86 on CPU-bound handlers, and 10–12× on
SQLite-heavy ones. Still missing: RSS, the soak test, and I/O (ticket 12).
1. Run `make build-pi` and copy `bin/ais-scope-linux-armv7` plus `web/` to
   the Pi (see README "Deploying on a Raspberry Pi").
2. From a laptop, run
   `python3 -I scripts/analysis/playback-bench.py http://<pi>:<port> --frames`
   and read VmRSS from `/proc/<pid>/status`.
3. Run a 24 h soak to check per-poll CPU with the hires rings and the
   interference tracker.
4. Record the results in `docs/plans/perf-pi-playback.md`.
