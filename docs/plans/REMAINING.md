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

## Detection plan: left to do

1. **Step 6 (interference once per transit): done.** See the plan's
   "Step 6 status" section.
   - Done before the split: land mask (`internal/detector/landraster.go`),
     zone and per-vessel episode detection
     (`internal/detector/interference.go`, codes `INTERFERENCE_ZONE` and
     `INTERFERENCE_EPISODE`), and exclusion of spoofed fixes, both in
     `reevaluate` and live (`internal/traffic/live.go`).
   - a. Done (ticket 03): `regional` array in `/api/v1/map/flags`, zones
     drawn in the UI.
   - b. Done (ticket 05): `ANOMALY_DETECTION.md` §5.1a and catalog entries,
     the report's `isJump` (now includes `INTERFERENCE_EPISODE`), the
     plan's step 6 status.
   - c. Done (ticket 04): `CORRELATED_POSITION_JUMPS` retired (ADR-029).
   - d. Done (ticket 04): reseeding skips spoofed headings.
   - e. Done (ticket 05): dry-run diff recorded in the plan. All sink
     collisions are gone; long jumps collapsed only partly (sparse stored
     history). It also found and fixed a per-fix episode re-report after
     the 24 h limit.
2. **Step 5: rework gaps as blackout-as-cover** (B4, B5, B8). This needs:
   - a coverage mask generated from observed fixes and committed as GeoJSON
     with its generator script;
   - the harbour mask passed to DarkGap;
   - a reachability corridor instead of dead reckoning;
   - pre-gap SOG above v_max rejected;
   - gaps that overlap ingest outages ignored;
   - the gap codes merged into one.

   Un-skip the three gap noise fixtures (ferry, bad SOG, stationary). They
   currently fail live. This is the biggest remaining noise source: about
   58 of the 59 vessels in the UI's High priority tab are there only
   because of gap codes.
3. **Step 7: rarity-based significance** (B7). Compute
   `significance = rarity × (1 − P(false positive))` on each anomaly and
   expose it in the API. The UI already ranks by a numeric `significance`
   field when present (`web/incident-priority.js`). Document the formula
   in `ANOMALY_DETECTION.md`.
4. **Step 9: final pass.** Bump the remaining detector versions, run the
   dry-run on a DB copy, compare with the baseline, and update docs.

## Known small issues

- Live, a large ship can get both `SPEED_DROP` and `ANCHOR_DROP` when its
  nav status changes more than 5 min after the stop.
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
- `INTERFERENCE_EPISODE` has no UI family yet and lists under "Other"
  (`web/incident-priority.js`).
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
  and the newest frame still uses the SQLite path. The incident window is
  1 h, set as a Go constant in `internal/api/flagtrack.go`; it must match
  `INCIDENT_WINDOW_MS` in `web/track-sections.js`.
- The persist queue isn't counted in RAM accounting. Size constants were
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
