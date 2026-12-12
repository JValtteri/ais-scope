# Plan: Event and incident detection tuning

Branch: `detect/rule-tuning`. Investigated 2026-12-11/12 against the
reference database (`data/ais-scope.db`, 255k positions, 70 h, 231 findings
on 96 vessels). Reproduce every number here with
`python3 -I scripts/analysis/anomaly-audit.py <copy of the db>`.

## What the user wants detected (priority order)

The user stated these on 2026-12-12. They decide what the detectors are
tuned for.

1. **Collisions, rendezvous and interdictions.** Two vessels come close at
   sea, or one stops another away from port.
2. **Sudden speed changes consistent with dropping an anchor while
   underway.**
3. **Significant sideslip while underway**: a sign of something abnormal,
   such as dragging an anchor (the Eagle S / Balticconnector pattern).
4. **AIS blackout used as cover.** Contact is lost and the ship reappears
   much later, or somewhere quite different from where it could plausibly
   be, which suggests it deviated from its course.
5. **Teleports and GNSS interference** should be noted, but **only once per
   transit through the interference area**, not per jump.

**Significance rule:** the severity shown to the user must correlate with how
**rare** the event is and how **unlikely it is to be a false positive**.
Common, well-explained patterns (spoofing in the eastern Gulf of Finland,
ferries leaving coverage) must rank low.

## Findings

### A. The priority detectors cannot fire (most important)

| # | Finding | Evidence |
|---|---|---|
| A1 | **The rendezvous/interdiction detector (ENCOUNTER) can never fire, live or in `reevaluate`.** It needs ≥ 15 min within 100 m plus ≥ 45 min of separation afterwards, with fixes ≤ 5 min apart. **Live**, the batch stage only sees each vessel's `recent` window: 32 fixes ≈ 30 min at Digitraffic's ~1 fix/min. **Reevaluate** reads stored tracks, which are mostly 10 min apart, more than `MaxFixGap`. | `traffic.go` `recentWindow = 32` and `runBatch`; `encounter.go` `DefaultEncounterConfig`. Zero ENCOUNTER findings in the DB. |
| A2 | **Collision, speed change and sideslip only work live, and only on that short window.** They need fixes 1–2 min apart (collision interpolates over ≤ 60 s; speed change uses 5 min windows with ≥ 3 samples; sideslip uses 10 min with ≥ 5 fixes). Stored history is 10 min apart. | Stored fix spacing: 70,315 intervals of 9–11 min vs 2,885 under 2 min. Zero SIDESLIP and zero SUSPECTED_COLLISION findings in the DB. The single SPEED_DROP/SPEED_SPIKE are spoofing artefacts (55→33 kn, 43→75 kn). |
| A3 | **`reevaluate` deletes findings it cannot reproduce.** `replay.Run` → `ReplaceIncidents` replaces the whole anomaly table using findings from the sparse stored tracks. Any live collision, sideslip or speed finding is lost for good. | `internal/replay/replay.go`, `store.ReplaceIncidents`. |
| A4 | **Sideslip's sensor-bias suppression never works live.** It needs 6 h of history (`ConstantBiasDuration`) to recognise a constant heading offset (a misaligned compass), but the live window is about 30 min. Once A2 is fixed, vessels with a constant offset will produce false sideslips unless this is fixed too. | `sideslip.go:143` |
| A5 | **Speed-change thresholds miss anchor drops.** It needs a 12 kn change within 5 min (`MaxDeltaKn`). A vessel at 10 kn dropping anchor never reaches that. Nothing uses vessel size/class, nav-status changes (to "at anchor", 1) or the slow-down profile that follows. | `speedchange.go` `DefaultSpeedChangeConfig` |
| A6 | **Gap findings can never fire live.** DarkGap needs 5 fixes after the gap but ends its finding on the first of them (`EndedAt = b`). The live buffer keeps only findings that end on the newest fix, so every live gap finding is dropped; only `GAP_AT_BERTH` (no post-gap window) can survive. The 119 GAP findings in the reference DB therefore come from `reevaluate`, not from live detection. | `darkgap.go` `makeAnomaly(..., a.EventTS, b.EventTS, ...)`; `traffic.go` `applyFix` keeps `a.EndedAt.Equal(f.EventTS)`. Found by the `priority-blackout-cover` fixture (live mode). |
| A7 | **In `reevaluate`, the pair detectors only look at the newest window of each pair.** Collision evaluates the last 10 min (`PairWindow`) before the pair's newest fix, encounter the last 2 h. Over a 70 h history everything earlier is invisible, even with dense data. | `collision.go` `evaluatePair` (`start := end.Add(-PairWindow)`), `encounter.go` `EvaluatePair`. |

### B. Noise from interference and missing context

| # | Finding | Evidence |
|---|---|---|
| B1 | **One spoofing point appears as many separate jumps.** 54 of 59 jumps over 100 km start or end within 2 km of **57.68°N 32.53°E**: 36 vessels, inland Russia, about 350 km from where they start in the eastern Gulf of Finland. CORRELATED_JUMPS never fires because it needs ≥ 3 vessels within 30 min; these events are spread at 1–2 per hour. | Audit script, "sink" section |
| B2 | **The same vessel is flagged on every jump.** RATNIK has 11 TELEPORTs; YORUNGE, ASTERIY, SVYATOGOR, DERIN and CAPTAIN LEANDROS have several each. They are ~8 km jumps around Vyborg Bay (60.43–60.52°N, 27.85–28.2°E), and the 60-minute cooldown re-opens each time. This contradicts "once per transit". | |
| B3 | **Spoofed fixes poison the other detectors.** Spoofed positions and SOG feed gap, speed and motion detection. | 39 GAP findings touch a sink. 40 have pre-gap SOG > 30 kn. The speed spike/drop above have the same cause. |
| B4 | **The gap detector has no coverage or port context.** Coverage is nil (every gap counts as covered) and port is nil/`NoPort`. | Ferries leaving Finnish coverage get flagged on every crossing: VIKING GRACE ×4, VIKING GLORY, SILJA SYMPHONY, BIRKA GOTLAND, FINNLADY (a 2,180 km "deviation"). |
| B5 | **Gap projection math is wrong.** It dead-reckons the pre-gap SOG over the entire gap (up to 52 h), and severity *rises* with gap length. | One vessel moved 3 km in 17 h but was projected 1,952 km away (SOG 62 kn). **105 of 119 GAP findings fail at least one sanity check.** |
| B6 | **The land detector never runs in production.** `Set.WithLandMask` is never called, although `web/data/baltic_land.geojson` exists. | The sink is more than 300 km inland. |
| B7 | **Severity is a hand-set constant per code, not based on rarity or false-positive likelihood.** POSITION_OUTLIER is fixed at 0.35. GAP_COURSE_CHANGE and GAP_PROJECTION_DEVIATION duplicate each other. | |
| B8 | **Nothing guards against ingest outages.** A server restart or upstream outage creates a gap on every vessel. No outage exists in this DB, but every restart will hit it. | |
| B9 | **`Batch.seen` grows forever**, a memory leak on a 1 GB Pi. | `detector/batch.go` |
| B10 | **There is no evaluation set.** Fixed by step 1 (see "Step 1 status"). | |

## Plan (in order)

1. **Evaluation harness.** Add `reevaluate --dry-run --report=json` (per-code
   and per-pattern counts) and use `scripts/analysis/anomaly-audit.py` as the
   baseline. Add synthetic scenario fixtures under
   `internal/detector/testdata` for each priority event:
   - rendezvous: two vessels at sea within 100 m for 20 min, then separating;
   - interdiction: one vessel approaching at speed, the other slowing to a
     stop, side by side away from harbour;
   - anchor drop: 10 kn → < 2 kn in 3–6 min away from port, nav status → 1;
   - anchor drag: 6–8 kn with sustained 20–40° COG–heading divergence over
     several km, plus SOG sawtooth;
   - blackout cover: a 3 h gap in coverage, reappearing 40 km off the
     reachable corridor.

   Add one for each noise pattern as well: spoof sink, Vyborg toggling, a
   ferry leaving coverage, a gap with bad SOG, a stationary vessel's gap.
   Golden tests assert the expected outcome for every fixture.
2. **Give the detectors the data they need (A1, A2, A4, A6).** Keep a separate,
   compact **high-resolution ring buffer per vessel**: every raw fix for the
   last ~3 h (≈ 180 fixes; about 20 MB for 5,000 tracks at ~24 B per compact
   fix, which fits the Pi). Feed it to the batch stage (collision, encounter)
   and to sideslip and speed change instead of `recent`. Keep a long,
   *downsampled* heading-offset statistic per vessel (running mean/std over
   6–24 h) for sideslip bias suppression. Coordinate the compact fix type
   with `perf/pi-playback` step 2; one shared type is ideal.
   Make live findings that end before the newest fix survive (A6): either
   the buffer accepts not-yet-emitted findings anywhere in the window, or
   DarkGap ends its finding on the fix that completes the post-gap window.
   Update `scenario.LiveWindow` to the ring-buffer size.
3. **Persist evidence windows, and make `reevaluate` additive (A3, A7).** When a
   priority finding fires live, persist the raw fixes for ±30 min around it
   at full resolution, for both vessels in pair findings. `reevaluate` must
   never delete findings whose detector cannot run on stored data. Either
   keep those codes untouched, or re-run them only on stored evidence
   windows. Pair detectors in `reevaluate` must slide their window over the
   history (or over each evidence window), not look only at its end (A7).
4. **Rework the priority detectors (A5, A4).**
   - *Anchor drop:* deceleration relative to what the vessel class/length
     can do; final SOG < 2 kn; away from harbour and anchorage; corroborated
     by a nav-status change to 1, or by the heading swinging to the wind or
     current within 30 min.
   - *Anchor drag / sideslip:* sustained COG–heading divergence above the
     vessel's own baseline bias while SOG > 2 kn, lateral displacement
     ≥ 500 m, no ROT. Severity rises with duration and distance dragged,
     and with proximity to seabed infrastructure (cable/pipeline corridors,
     if a dataset can be added later).
   - *Rendezvous/interdiction:* the encounter detector running on the ring
     buffer. It distinguishes *rendezvous* (both slow and alongside) from
     *interdiction* (one vessel approaches fast and the other stops), and
     excludes pilot, tug, SAR and law-enforcement types (50–55) when the
     other vessel is in a harbour approach.
   - *Collision:* keep the current logic, now fed by the ring buffer.
5. **Blackout-as-cover rework (B4, B5, B8).** Wire in a Digitraffic
   coverage mask, derived from grid cells with observed fixes and committed
   as a small GeoJSON with a generator script, and pass the harbour/port
   mask to DarkGap. Replace whole-gap dead reckoning with a **reachability
   corridor**: where could the vessel be, given class v_max and route
   continuity? Flag when it reappears outside the corridor, or much later
   than a plausible transit time, and only where coverage was available
   along the expected path. Reject pre-gap SOG above v_max, require real
   displacement, and ignore gaps that overlap ingest outages. Merge the
   course-change code into one GAP code, keeping course change as evidence.
6. **Interference: once per transit (B1, B2, B3, B6).** Wire the land mask
   in. Add a sink/interference-zone detector: over a sliding 24 h window,
   cluster jump endpoints within ~2 km. ≥ 3 distinct MMSIs means a known
   sink; points on land also qualify. A vessel's **interference episode**
   opens at its first jump into or within a zone, and closes when it has
   reported plausible positions outside the zone for ≥ 1 h, or has left the
   area. One finding per episode carries the jump count, the duration and
   the zone. Fixes inside an episode are excluded from the gap, speed,
   motion and sideslip windows, and so is their SOG.
7. **Rarity-based significance (B7).** Replace fixed severities with
   `significance = rarity × (1 − P(false positive))`.
   - *Rarity:* each code's base rate per vessel-hour, computed from the
     stored history and refreshed daily, mapped through −log so the
     significance range stays steady. Spoof-zone jumps in the Gulf of
     Finland become common, so they rank low on their own.
   - *P(false positive):* from the evidence. Coverage, sample density,
     position accuracy, vessel type, nearness to harbour, an interference
     episode in progress, and whether the other vessel in a pair is a
     service craft.

   Document the formula and the per-code inputs in `ANOMALY_DETECTION.md`.
   Make the UI's priority tabs follow significance (coordinate with the UI
   branch).
8. **Bound `Batch.seen` (B9)** by time, like `Encounter.prune`. *Done:*
   entries expire 24 h after the last snapshot that produced them.
9. Bump detector versions, run `reevaluate --dry-run` on a DB copy, compare
   with the baseline, and update `docs/ANOMALY_DETECTION.md`.

## Step 1 status: evaluation harness (done 2026-12-12)

### Tools

- `ais-scope reevaluate -db COPY.db -max-db-mb 1000 -retention 8760h
  -dry-run -report=json > report.json` prints a JSON report to stdout
  (progress and logs go to stderr). `stored` describes the anomaly table as
  it is; `reevaluated` describes what the current rules produce from the
  stored positions. Each has per-code counts (findings, vessels, incidents),
  per-pattern counts (findings, vessels) and the spoofing sinks found.
  Patterns mirror `anomaly-audit.py`: `priority_event`, `jump_over_100km`,
  `jump_touches_sink`, `jump_vyborg_bay`, `jump_repeat_same_vessel`,
  `gap_over_2h`, `gap_pre_sog_over_30kn`, `gap_moved_under_5km`,
  `gap_touches_sink`, `gap_fails_sanity`, `gap_no_coverage_mask`,
  `gap_passenger_or_tug`. GAP patterns skip `GAP_AT_BERTH`. Dry-run never
  writes the anomaly table, but `store.Open` still runs its schema
  migration and `latest_position` backfill, so always use a copy.
  `replay.PriorityCodes` is the list behind `priority_event`; later steps
  that add priority codes add them there.
- Scenario fixtures: `internal/detector/testdata/scenarios/*.json`, run by
  `go test ./internal/detector/scenario/`. Each vessel is a start point plus
  legs (course/speed ramps, heading offset, sawtooth SOG, dark legs,
  reported-SOG override, spoofed position or circle). Each requirement is a
  count range for a set of codes (`@priority` expands to
  `replay.PriorityCodes`), optionally per vessel or filtered by evidence.
  Every fixture runs in two modes: `full` (`replay.Evaluate` over the whole
  1 fix/min track: what the detectors can do with the data) and `live` (a
  poll-by-poll emulation of `traffic.Buffer` with its 32-fix window,
  `scenario.LiveWindow`).
- **Pending markers.** A requirement the current rules fail has
  `"pending": {"full"|"live"|"*": "step N: reason"}`. The test still runs
  it: it is skipped while it fails, and **fails once it passes**, telling
  you to delete the marker. To un-skip, delete the entry.

### Fixture status (P = passes now, S = pending, with the step that fixes it)

| Fixture | Requirement | live | full |
|---|---|---|---|
| priority-rendezvous | one ENCOUNTER | P (step 4) | P (step 4) |
| | kind = rendezvous | P (step 4) | P (step 4) |
| | no SUSPECTED_COLLISION | P | P |
| priority-interdiction | one ENCOUNTER | P (step 4) | P (step 4) |
| | kind = interdiction | P (step 4) | P (step 4) |
| | no SUSPECTED_COLLISION | P (step 4) | P (step 4) |
| priority-anchor-drop | one ANCHOR_DROP (step 4), no SPEED_DROP | P | P |
| | no SIDESLIP at anchor | P | P |
| priority-anchor-drag | SIDESLIP fires | P | P |
| | one finding per drag | P (step 4) | P (step 4) |
| noise-compass-offset | no SIDESLIP | P (step 4) | P (step 4) |
| priority-blackout-cover | one GAP finding (`GAP_DEVIATION`, off corridor, since step 5) | P (step 2) | P |
| | no teleport | P | P |
| noise-spoof-sink | no priority code | P (step 6) | P (step 6) |
| | one jump/episode per vessel | P | P |
| | one zone finding | P (step 6) | P (step 6) |
| noise-vyborg-toggling | no priority code | P | P |
| | one jump/episode per vessel | P (step 6) | P (step 6) |
| noise-ferry-leaves-coverage | no priority code | P (step 5) | P (step 5) |
| noise-gap-bad-sog | no priority code | P (step 5) | P (step 5) |
| noise-stationary-gap | no priority code | P (step 5) | P (step 5) |

The rendezvous and interdiction fixtures are detected in full mode if the
encounter rule's 5 kn limit is lifted for the departure, so the geometry is
sound; the limit is the only blocker there. When step 2 fixes A6, the three
gap noise fixtures will start failing in live mode; step 2 must then mark
them `"live": "step 5: ..."`.

Undecided: the code names `ANCHOR_DROP`, `INTERFERENCE_EPISODE` and
`INTERFERENCE_ZONE` in the fixtures are placeholders accepted alongside the
current codes; steps 4 and 6 may rename them. The `kind` evidence key for
encounters is likewise a proposal. Whether SUSPECTED_COLLISION may also fire
for an interdiction is open; the fixture says it should not.

### Baseline (reference DB copy, 2026-12-12)

958 vessels, 254,790 positions. `anomaly-audit.py` and the dry-run report
agree.

| Code | stored (rows / vessels / incidents) | reevaluated |
|---|---|---|
| GAP_PROJECTION_DEVIATION | 103 / 50 / 96 | 103 / 50 / 96 |
| TELEPORT | 89 / 48 / 89 | 89 / 48 / 89 |
| GAP_COURSE_CHANGE | 15 / 15 / 15 | 15 / 15 / 15 |
| POSITION_OUTLIER | 15 / 14 / 15 | 15 / 14 / 15 |
| MOTION_SPEED_MISMATCH | 5 / 3 / 4 | 2 / 2 / 2 |
| GAP_IMPOSSIBLE_SPEED | 1 / 1 / 1 | 1 / 1 / 1 |
| MOTION_DIRECTION_MISMATCH | 1 / 1 / 1 | 1 / 1 / 1 |
| SPEED_DROP | 1 / 1 / 1 | 1 / 1 / 1 |
| SPEED_SPIKE | 1 / 1 / 1 | 1 / 1 / 1 |
| **Total** | **231** | **228** |

| Pattern (findings / vessels) | stored = reevaluated |
|---|---|
| priority_event | 121 / 60 |
| jump_over_100km | 59 / 39 |
| jump_touches_sink | 54 / 36 |
| jump_repeat_same_vessel | 53 / 27 |
| jump_vyborg_bay | 17 / 7 |
| gap_fails_sanity | 105 / 54 (of 119 GAP findings) |
| gap_over_2h | 69 / 46 |
| gap_moved_under_5km | 61 / 27 |
| gap_pre_sog_over_30kn | 40 / 15 |
| gap_touches_sink | 39 / 14 |
| gap_passenger_or_tug | 54 / 18 |
| gap_no_coverage_mask | 119 / 58 |

Sinks: 57.68N 32.53E (54 jump ends, 36 vessels), 60.05N 28.59E (3, 3),
60.16N 28.07E (3, 3). Zero ENCOUNTER, SIDESLIP and SUSPECTED_COLLISION.
Stored fix spacing: 2,885 intervals under 2 min, 70,315 of 9–11 min.

## Step 2 status: high-resolution live window (done 2026-12-12)

Also fixed on the way: `ais.ParseVessels` divided the AIS reference points
by 10, but they are whole metres (only draught is 1/10 m), so every
length/beam was 10x too small. Stored rows heal on the next metadata poll.

- **Shared type.** `internal/traffic/compact.go` (+ test) is a byte-for-byte
  copy from `perf/pi-playback` 0a78c41. Never edit it on this branch.
- **Ring** (`internal/traffic/hires.go`). Every raw fix, the newest
  `detector.LiveWindowFixes` = 180 per vessel (count-bounded, so the
  pre-gap fixes of a long blackout stay), in a `Series` plus 6 B/fix for
  ROT, nav status, message type, RAIM and a "persisted" bit. Capacity is
  held at 200, so a full ring is 6.5 KB with its heading statistic:
  **31 MiB at 5,000 vessels** (`TestHiresMemoryAt5000Vessels`). It counts
  towards `MaxRAMBytes` (history is evicted first; rings never are) and
  `Stats.RAMBytes`.
- **Per-vessel detectors** (`Set.EvaluateLive`): speed change and sideslip
  get the whole ring; teleport, dark gap, motion, identity and land the
  newest `LiveShortFixes` = 32 (enough for them, and cheaper on the Pi).
  Custom `traffic.Detector`s still get 32 fixes.
- **Batch stage**: every vessel's newest 32 fixes; vessels that
  `detector.PairCandidates` finds within ~1 km of another at a common
  5-min sample get the last `LivePairSpan` = 2 h 15 min, which the
  encounter rule needs. With the 5 kn encounter limit lifted, the
  rendezvous fixture is detected live, so A1's live half is fixed and only
  step 4 remains.
- **A4**: `detector.HeadingStats`, 24 hourly buckets of the signed crab
  angle, one sample per 5 min while straight at >= 4 kn, ~400 B per vessel.
  When >= 6 h of coverage show a spread < 5 deg, live sideslip measures crab
  from that offset (evidence `baseline_offset_deg`). A drag widens the
  spread, so it does not hide itself. Sideslip now also judges "underway"
  per 10-min window instead of over the whole track.
- **A6**: `detector.DecidedLate` (dark gap) findings are accepted on the
  fix that completes them, once (per-vessel key set, pruned by window).
  `Load` seeds the rings from the store and primes the per-vessel late keys
  and the batch's `seen`/encounter state, so a restart does not re-emit
  findings whose fixes are now stored as evidence.
- **Evidence windows** (step 3, `internal/traffic/evidence.go`): a live
  finding with a `replay.PriorityCodes` or `replay.KeptCodes` code writes
  the raw fixes from 30 min before its start to 30 min after its end, for
  both vessels of a pair. Ring copies already stored are skipped so flag
  codes are not overwritten. `store.Prune` now protects `related_mmsi` too.
- **Harness**: `scenario.RunLive` mirrors all of this by hand (plain
  `[]core.Fix` ring; it reuses `EvaluateLive`, `PairCandidates`,
  `HeadingStats`, `DecidedLate`). `traffic` has an end-to-end test on the
  blackout fixture, including the restart.
- **Reference DB**: `reevaluate --dry-run` is identical to the step-3
  report (step 2 only changes the live path; the sideslip per-window change
  alters nothing there).

Not measured: per-poll CPU on the Pi. A synthetic Buffer benchmark here
was dominated by per-poll SQLite work (Prune, ingest state) on both this
branch and its base, so the 24 h soak in "Targets" is still the real check.

Merge notes for `perf/pi-playback`: `traffic.go` conflicts are expected
but small: the `recent` field (now `hires`), `New`/`Load` (seed call),
`Stats.RAMBytes`, and `applyFix` (where perf adds `b.replay.add`). Evidence
writes go through `writeFixesLocked` and are not added to perf's replay
index, which is fine at its 10-min resolution. `store.go`: only the two
`Prune` SQL statements changed (perf changed the `defer` above them).

## Step 3 status: additive `reevaluate` and whole-history pair detectors (done 2026-12-12)

Done: A3 (additive reevaluate), A7 (pair detectors over the whole
history) and, after step 2, live evidence windows (see "Step 2 status").
Step 8 (bound `Batch.seen`, B9) is also done.

- **Kept codes.** `replay.KeptCodes` lists the codes whose detectors need
  denser fixes than are stored, so `reevaluate` cannot reproduce them:
  SUSPECTED_COLLISION (≤ 60 s gaps), ENCOUNTER (≤ 5 min gaps), SPEED_DROP,
  SPEED_SPIKE, SPEED_INCONSISTENT_WITH_TRACK (3 fixes in 5 min), SIDESLIP,
  HEADING_OFFSET_PERSISTENT (5 fixes in 10 min), MOTION_SPEED_MISMATCH,
  MOTION_DIRECTION_MISMATCH (5 fixes in 10 min, gaps ≤ 2 min) and
  MMSI_SIMULTANEOUS_POSITIONS (2 × 2 fixes in 10 min). For these codes
  `reevaluate` is additive. It keeps every stored row that live detection
  wrote, unchanged except for its renumbered incident id. It still runs their
  detectors and adds what they find, with `"reevaluated": true` in the
  evidence, so the next run replaces its own earlier output. A reproduction
  of a kept live row is dropped and the live original kept. Every other code
  is rebuilt from the positions as before. Rows written before this change
  carry no mark and so count as live: in the reference DB all 8 kept-code
  rows were really written by an earlier `reevaluate`, and they stay until
  someone deletes them by hand.
- **Whole-history pair detectors.** `Batch.History` (set by `replay`) makes
  collision evaluate the window that a live run ending at each fix time
  would see. It does this only where the two tracks can be within 100 m at
  a common time, and keeps one finding per close approach. Encounter samples
  each pair's whole overlap, returns every encounter, and ends each finding
  with its separation. Live behaviour is unchanged.
- **Report.** `reevaluate -report=json` adds `kept_codes`, `kept` (stored
  live rows kept) and `written` (the table a real run writes, that is
  `reevaluated` plus the kept rows, minus their reproductions).
  `reevaluated` stays the rule output.

### Reference DB after step 3 (dry-run on a fresh copy, compared with the step-1 baseline)

| | baseline | now |
|---|---|---|
| reevaluated findings | 228 | 241 (+13 SUSPECTED_COLLISION, 12 vessels) |
| priority_event pattern | 121 / 60 | 134 / 66 |
| kept stored rows | (all deleted) | 8: MOTION_SPEED_MISMATCH 5, MOTION_DIRECTION_MISMATCH 1, SPEED_DROP 1, SPEED_SPIKE 1 |
| written | 228 | 244 (MOTION_SPEED_MISMATCH 5 instead of 2; 5 reproductions dropped for their kept originals) |

Every other code, pattern and sink count is unchanged. The 13 new
collisions are the A7 fix exposing what the sparse store does contain. **12
of them are at the spoofing sink** (57.67 N 32.53 E: spoofed positions of
different vessels coincide, 75–83 kn "before" the stop). They are B1/B3
noise for step 6 to remove; fixes inside an interference episode must not
feed the pair detectors either. The 13th is two pilot boats (type 50) 3 m
apart at 59.81 N 22.91 E (23.7 → 0 kn), which step 4's service-craft
exclusion should cover. Because SUSPECTED_COLLISION is a kept code, a real
run writes these with the `reevaluated` mark, so a later run with step 6
rules removes them again.

A real run on a throwaway copy kept the 8 kept-code rows byte for byte. A
second run was a no-op: 244 rows, 0 flag-code updates. Runtime on the
reference DB is about 9 s.

## Step 4 status: priority detectors (done 2026-12-12)

- **Anchor drop: done.** New detector `anchor_drop` (code `ANCHOR_DROP`,
  `anchor_drop-v0.1`, in `PriorityCodes` and `KeptCodes`). Rule: cruise
  ≥ 5 kn, then to < 2 kn within 15 min at ≥ 40% of the vessel's
  speed-change limit (330/length kn/min, else by type), ≥ 5 km from
  harbour, confirmed by 3 stopped fixes and corroborated within 30 min by
  nav status 1 or a ≥ 30° heading swing. Causal (trailing-median SOG), so
  live decides it once on the deciding fix. `speed_change-v0.2` uses the
  same length-based limit and leaves drops into nav status 1 to it.
  Per-vessel detectors now get a `detector.VesselClass`; `traffic` keeps
  each tracked vessel's type/length from the metadata polls (restored in
  `Load`) and also fills missing batch metadata from it. New noise fixture
  `noise-anchorage-arrival` (25-min slow-down) must stay quiet.
- **Sideslip / anchor drag: done.** `sideslip-v0.2`. Rule: each fix is
  judged from its 5-min trail (median SOG > 2 kn, no |ROT| ≥ 10 °/min or
  ≥ 30° COG change, underway, not in port); trail median |COG − heading −
  baseline| ≥ 20° is drag, < 10° clean. The baseline is the step-2 24 h
  heading-offset statistic (reevaluate builds it along the track). An
  episode needs a ≥ 10-min clean onset, ends 10 min after its last drag
  fix, and is reported once if ≥ 15 min and ≥ 500 m sideways, or at 90 min
  if still running. Severity rises with duration (to 2 h) and distance
  dragged (to 20 km). The finding is `DecidedLate` (keyed by start/end), so
  live and full give the same single finding; the onset rule keeps an
  episode from being found again once its onset leaves the ring, and keeps a
  compass offset quiet before the baseline knows it. The live path no longer
  emits `HEADING_OFFSET_PERSISTENT` (reevaluate only). New noise fixture
  `noise-compass-offset` (32° offset from first sight through a turn and a
  slow-down, plus 15° leeway) must stay quiet; v0.1 gave 45 findings there.
  Not done: proximity to seabed infrastructure (no dataset yet).
- **Collision controlled-approach suppression: done.**
  `suspected_collision-v0.3`. The range closing rate over the 60 s before
  CPA, measured on the whole supplied tracks (fix brackets ≤ 180 s), must
  be ≥ 3 kn; below that the vessels were brought alongside under control
  and the finding is dropped. Unmeasurable (sparse fixes) keeps the
  finding, evidence `approach_closing_kn: "unknown"`. Decided inside the
  collision detector, since the encounter finding comes 45 min later. The
  interdiction fixture's collision (CPA when the two lying-alongside ships
  depart, closing 0.1 kn) is gone in both modes. On the reference DB all 13
  collisions are "unknown" (stored fixes too sparse), so this rule alone
  removes none of them.
- **Rendezvous vs interdiction: done.** `encounter-v0.2` (v0.3 only changes
  the dedupe to per-pair interval overlap, ticket 01). Only the close
  phase (≤ 100 m, both < 5 kn, ≥ 15 min) must be slow; the departure
  before the 500 m / 45 min separation may be at any speed (v0.1's
  "below 5 kn until 500 m apart" was the blocker for both fixtures).
  Evidence `kind`: `interdiction` when, in the 20 min before the close
  phase, one vessel's top SOG is ≥ 15 kn and ≥ 1.5× the other's, the
  other was under way (≥ 3 kn) and its median SOG while close is ≤ 1 kn;
  otherwise `rendezvous`. Severity 0.5 / 0.35. Live evaluates the 2 h pair
  window plus the 20 min approach (the 180-fix ring covers it).
  Service craft (AIS types 50–55) within 15 km of a harbour
  (`ServiceCraftHarbourM`) are excluded from both ENCOUNTER and
  SUSPECTED_COLLISION; the pair detectors now take the vessel metadata the
  batch stage already had. The built-in harbour list gains 16 Gulf of
  Finland ports (Hanko, Inkoo, Vuosaari, Sköldvik, Loviisa Valko, Kotka
  Mussalo, Hamina, Paldiski, Muuga, Kunda, Sillamäe, Ust-Luga, Primorsk,
  Vysotsk, Vyborg, St Petersburg), so the type-50 pair at 59.81 N 22.91 E
  (3.6 km from Hanko) is excluded. This also moves anchor drop's 5 km
  harbour gate for those ports. The rendezvous and interdiction fixtures
  pass in both modes; all their step-4 pending markers are gone. Whether
  SUSPECTED_COLLISION may fire for an interdiction is settled: it does not
  when the approach was controlled.

### Reference DB after step 4 (dry-run on a fresh copy, compared with the step-1 baseline)

| | baseline | after step 3 | after step 4 |
|---|---|---|---|
| reevaluated findings | 228 | 241 | 240 |
| SUSPECTED_COLLISION (findings / vessels) | 0 | 13 / 12 | 12 / 11 |
| priority_event pattern | 121 / 60 | 134 / 66 | 133 / 65 |
| written | 228 | 244 | 243 |

Every other code, pattern, sink and the 8 kept rows are unchanged; no
ANCHOR_DROP, SIDESLIP or ENCOUNTER on the reference DB. The removed
collision is the type-50 pilot-boat pair at 59.81 N 22.91 E (service craft
3.6 km from Hanko). The 12 left are all at the 57.67 N 32.53 E spoofing
sink, for step 6: every one has `approach_closing_kn: "unknown"`, because
the sparse stored fixes give no bracket ≤ 180 s a minute before CPA, so the
controlled-approach rule cannot judge them.

## Step 6 status: interference once per transit (done 2026-12-12)

- **Land mask: done** (`land-v0.2`, B6). `serve` and `reevaluate` load the
  bundled coastline minus inland water as a raster
  (`internal/detector/landraster.go`); only depth ≥ 20 km counts on it.
- **Interference tracker: done** (`interference-v0.2`,
  `internal/detector/interference.go`; B1, B2, B3). Episodes per vessel
  (`INTERFERENCE_EPISODE`, one finding per episode) and regional zones
  (`INTERFERENCE_ZONE`, MMSI 0, reported once). Spoofed fixes and their SOG
  are excluded from every other rule, live (`internal/traffic/live.go`) and
  in `reevaluate`. Rules: `ANOMALY_DETECTION.md` §5.1a. The spoof-sink and
  Vyborg fixtures pass in both modes.
- **Regional zones in `/map/flags` and the UI: done** (ticket 03). Top-level
  `regional` array; the map draws a circle with count and time span.
- **Correlated jumps: retired** (ticket 04, ADR-029); `INTERFERENCE_ZONE`
  covers them. Reseeded hires rings skip spoofed headings (ticket 04).
- **Docs and report: done** (ticket 05). `ANOMALY_DETECTION.md` §5.1a, the
  summary table, pipeline and config; detector catalog category
  `interference` (`/api/v1/detectors`, now 11). The report's `isJump` (and
  `anomaly-audit.py`) now counts `INTERFERENCE_EPISODE` as a jump, so the
  jump patterns and sinks count episodes, not single jumps.
- **Bug fixed by the dry-run** (ticket 05): a vessel lying in a zone for
  more than 24 h got one `INTERFERENCE_EPISODE` per fix after the 24 h
  limit (one vessel: 12 rows with the same start). The reopened episode
  took its start from the stale plausible fix, so it closed again on the
  next fix. It now starts at the fix when the reference is older than the
  12 h jump gap. Test: `TestInterferenceLongStayInZoneIsNotReportedPerFix`.

### Reference DB after step 6 (dry-run, ticket 05)

The reference DB has grown since the step-1 baseline: it is now 1,214
vessels and 59,517 positions (the live server aged out unflagged history;
see ticket 02), with 662 stored findings, 368 of them kept-code live rows.
The step-1/3/4 tables above are therefore not comparable. The baseline here
is the code just before step 6 (`da1a81d`, the step-4 docs commit) run on
the same fresh copy; "after" is this branch. Both are `reevaluate -dry-run
-report=json`; runtime about 9 s.

| Code (findings / vessels) | before step 6 | after step 6 |
|---|---|---|
| TELEPORT | 91 / 49 | 5 / 5 |
| POSITION_OUTLIER | 16 / 14 | 2 / 2 |
| INTERFERENCE_EPISODE | — | 74 / 51 (119 jumps, 69 with a zone) |
| INTERFERENCE_ZONE | — | 8 (7 near Vyborg Bay, 1 inland at the 57.67 N 32.52 E sink) |
| SUSPECTED_COLLISION | 28 / 24 | 17 / 14 |
| GAP_PROJECTION_DEVIATION | 125 / 59 | 89 / 48 |
| GAP_IMPOSSIBLE_SPEED | 1 / 1 | 0 |
| LAND_CROSSING | 0 | 27 / 20 (new: land mask) |
| MOTION_SPEED / DIRECTION_MISMATCH | 41 / 13, 9 / 5 | 37 / 11, 6 / 3 |
| SPEED_DROP / SPIKE / INCONSISTENT | 8 / 4, 5 / 4, 5 / 2 | 6 / 2, 3 / 2, 6 / 2 |
| MMSI_SIMULTANEOUS_POSITIONS | 0 | 1 / 1 |
| ANCHOR_DROP, ENCOUNTER, GAP_COURSE_CHANGE | 91, 9, 21 | unchanged |
| **reevaluated** | **450** | **402** |
| **written** (with 368 kept live rows) | **660** | **617** |

| Pattern (findings / vessels) | before | after |
|---|---|---|
| priority_event | 288 / 119 | 236 / 103 |
| jump_over_100km | 59 / 39 | 43 / 35 (episodes) |
| jump_touches_sink | 54 / 36 | 40 / 32 (episodes) |
| jump_repeat_same_vessel | 55 / 27 | 25 / 17 |
| jump_vyborg_bay | 17 / 7 | 4 / 4 |
| gap_touches_sink | 39 / 14 | 2 / 2 |
| gap_pre_sog_over_30kn | 40 / 15 | 3 / 3 |
| gap_moved_under_5km | 69 / 33 | 36 / 23 |
| gap_fails_sanity | 122 / 62 | 86 / 52 |

Sinks: before 57.68 N 32.53 E (54 ends, 36 vessels), 60.05 N 28.59 E (3, 3),
60.16 N 28.07 E (3, 3); after 57.68 N 32.53 E (40, 32), 60.33 N 28.72 E
(8, 5).

Against the expectation:

- **Sink collisions: all gone.** On this copy there were 11 reevaluated
  `SUSPECTED_COLLISION` at the sink (the step-4 "12"; one fewer on the
  grown DB); after step 6 there are 0. The 17 left are the 13 elsewhere plus
  4 reproductions of the 20 live rows, none within 0.1° of the sink.
- **Long jumps: partly collapsed.** The 107 per-jump findings (TELEPORT +
  POSITION_OUTLIER) became 74 episodes + 7. Sink-touching jump findings went
  from 54 on 36 vessels to 40 episodes on 32 vessels (1.25 per vessel); the
  repeats are mostly on different days, i.e. separate transits. The
  collapse is smaller than hoped because the stored history is sparse:
  most vessels had only one or two stored jumps per transit to begin with.
- **Gaps:** the spoofed-SOG gaps are gone (gap_touches_sink 39 → 2,
  pre-gap SOG > 30 kn 40 → 3); the rest is step 5.

Left for later (not step 6 scope):

- **27 new `LAND_CROSSING`** from the land mask. About 16 are interference
  the tracker missed: on sparse stored history the opening jump is often
  slower than 200 kn (e.g. 330 km in 85 min = 125 kn to the sink), so it is
  not a jump; the vessel then "adopts" the sink and the real position looks
  like the jump. The other ~11 are straight lines across the Finnish coast
  over long sparse gaps. Not a priority code (UI family "jumps"). A
  sink-aware opening rule (a jump into a zone or far inland at any speed)
  and a gap limit on the land path rule would remove most of them.
- `INTERFERENCE_EPISODE` is not in a UI family yet, so it lists under
  "Other" in the low-priority tab (`web/incident-priority.js`).

## Step 5 status: blackout-as-cover (done 2026-12-12, ticket 07)

`dark_gap-v0.3`; rule in `docs/ANOMALY_DETECTION.md` §5.2.

- **Coverage (B4).** The ticket-06 mask is wired in: `-coverage-mask` (default
  `web/data/coverage.geojson`, `""` disables) on `serve`, `ingest` and
  `reevaluate`; `traffic.WithCoverage`, `replay.Options.Coverage`,
  `Set.WithCoverage`; the scenario harness loads it in both modes. A gap
  whose start is outside the mask, or whose expected route (the pre-gap
  course line, as long as the distance covered) is under 60 % inside it, is
  ignored. `GAP_UNCOVERED` is no longer emitted.
- **Harbours (B4).** The default set gives DarkGap the built-in harbour list
  (`HarbourPort`, 3 km). A berth stay is dropped silently;
  `GAP_AT_BERTH` only with `ReportBerthStays` (with it on, the reference DB
  got 149 berth rows, each a stored row and a flagged track).
- **Corridor (B5).** No more dead reckoning. Explained: inside ±max(10 km,
  along × tan 20°) of the course line (up to 10 km behind), or one turn onto
  the course it reappeared on (first post-gap COG, so a port call in the
  after-window does not set it) within v_max × Δt. Flagged: `off_corridor`,
  `late` (> 3 × transit and ≥ 2 h extra, the course run for the whole gap in
  coverage, not for loitering types 30–35 and 50–55), `unreachable`
  (> v_max + 5 kn). Severity follows the excess, not the gap length.
  Per-vessel v_max now comes from the vessel's type (`DarkGap.EvaluateClass`).
- **Bad SOG (B5).** A reported SOG above v_max is replaced by the track speed;
  the fixes on both sides of the gap must also be making way, and it must
  move ≥ 2 km.
- **Ingest outages (B8).** `detector.IngestOutages`. Live: two successful
  polls > 10 min apart (restart included, from `ingest_state.last_success_at`).
  `reevaluate`: fleet-wide quiet minutes (`IngestOutagesFromTimes`). Scenario
  fixtures do not use outages (one vessel's blackout would be one).
- **One code.** `GAP_DEVIATION` replaces `GAP_PROJECTION_DEVIATION`,
  `GAP_COURSE_CHANGE` and `GAP_IMPOSSIBLE_SPEED` (still in
  `replay.PriorityCodes` and the UI's code sets, for stored rows).
- **Fixtures.** The three gap noise fixtures pass in both modes, markers
  removed. `priority-blackout-cover` moved from 59.4 N 20.6 E (no observed
  traffic there, so outside the mask) into the covered Gulf of Finland lane
  off Paldiski, same geometry; it expects one `GAP_DEVIATION` with
  `deviation: off_corridor`.

### Reference DB after step 5 (dry-run on a fresh copy, against `integrate/remaining` b85e3b8, steps 1–4 and 6, on the same copy)

The reference DB has changed since step 1 (now 1,214 vessels, 59,517
positions, 662 stored rows, 368 kept), so the baseline here is the
integrate tip, not the step-1 table.

| | before | after |
|---|---|---|
| reevaluated findings | 402 | 293 |
| written | 617 | 508 |
| GAP_PROJECTION_DEVIATION / GAP_COURSE_CHANGE | 89 / 48 vessels, 21 / 21 | 0 |
| GAP_DEVIATION | — | 1 / 1 |
| priority_event pattern | 236 / 103 | 127 / 51 |
| gap_fails_sanity | 86 / 52 | 1 / 1 |
| gap_over_2h / gap_moved_under_5km | 75 / 45, 36 / 23 | 1 / 1, 0 |
| gap_passenger_or_tug | 56 / 24 | 1 / 1 |
| gap_no_coverage_mask | 110 / 62 | 0 |
| gap_pre_sog_over_30kn / gap_touches_sink | 3 / 3, 2 / 2 | 0, 0 |

Every other code, pattern and sink is unchanged. **Gap findings 110 → 1
(−99 %)**; the target was −80 %. Why each of the 110 went (first rule that
dropped it): ingest outage 28 (the data hole 11-24 11:20 → 12-12 08:25, and
a real outage 12-12 13:58 → 15:52 that hit every vessel), reception hole 27
(mostly ferries leaving for or coming from Stockholm), explained by the
corridor 27, not making way 15, under 2 km 8, berth 4. None of the ferries in
B4 (VIKING GRACE, VIKING GLORY, SILJA SYMPHONY, BIRKA GOTLAND, BALTIC
PRINCESS/QUEEN) is flagged. The one left is SKRAKEN (a small Stockholm
archipelago passenger ferry), `late`: 3.2 h for 5.7 km at 8 kn. Not tuned
away, since a type-60 vessel loitering for 3 h is what `late` is for.

## Step 9 status: final pass (done 2026-12-13, ticket 11)

- `interference-v0.2` (ticket 05 changed the tracker's behaviour without a
  bump). The other detector versions were checked and need no change.
- Dry-run on a fresh copy of the reference DB (1,214 vessels, 59,517
  positions, 368 kept), `integrate/remaining` 4bf0ce3 against this branch:
  the JSON reports are identical (508 written, 293 reevaluated, gap findings
  1, priority_event 127 / 51, sinks 57.68N 32.53E and 60.33N 28.72E). The
  version bump only changes the version string of the stored rows. Against
  the step-1 baseline the totals are those of the step 5 table: gap findings
  110 to 1, no sink collisions, interference once per vessel.
- The live stored-flag fix (ticket 10 leftover) and the fitted significance
  rates (ANOMALY_DETECTION.md 6.5) do not change the dry-run.

## Targets

- Every scenario fixture for the priority events is detected with the right
  code. No noise fixture produces a priority-event finding.
- On the reference DB: the sink jumps become ≤ 1 episode per vessel transit
  plus 1–3 zone findings; GAP findings drop by ≥ 80 %; none of the ferries
  above are flagged.
- Live on the Pi: a 24 h soak run produces ENCOUNTER/SIDESLIP/collision
  candidates where they exist. Run with `-max-tracks` defaults, and check
  that RSS stays within budget with the ring buffer.

## Handoff: how to start (for a fresh session)

- Detector code: `internal/detector/` (`set.go` and `batch.go` wire them).
  Live evaluation: `internal/traffic/traffic.go` (`applyFix`, `runBatch`,
  `recentWindow`). Re-evaluation: `internal/replay/replay.go`. Design notes:
  `docs/ANOMALY_DETECTION.md`.
- Reference data: `data/ais-scope.db` is gitignored and lives only on the
  developer machine. **Never run `reevaluate` on it**, because it replaces
  the anomaly table, which is the baseline. Copy it first:
  `mkdir -p /tmp/x && cp data/ais-scope.db* /tmp/x/`.
- Baseline: `python3 -I scripts/analysis/anomaly-audit.py /tmp/x/ais-scope.db`.
- The detectors are pure functions of fix slices, so build each step
  test-first with the synthetic fixtures. Step 1 comes first, then steps 2–3,
  because the priority detectors depend on them.
- Do the work in this order: 1 → 2 → 3 → 4 (priority events) → 6 → 5 → 7 →
  8 → 9. Commit each step separately with its tests.

## Coordination with the other branches

- This branch owns `internal/detector`, `internal/replay`, the detector
  wiring and the high-res ring buffer in `internal/traffic`, and
  `cmd/ais-scope` flags.
- `perf/pi-playback` also changes `internal/traffic` (the replay index and
  compact history). Agree on one compact fix type. Whichever branch lands
  first defines it, and the other rebases.
- A zone or episode finding without a single MMSI goes into a new top-level
  `regional` array in `/map/flags`, which keeps the `items` contract for the
  UI branch.
