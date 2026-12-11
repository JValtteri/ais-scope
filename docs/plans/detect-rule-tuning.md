# Plan: Event and incident detection tuning

Branch: `detect/rule-tuning`. Investigated 2026-12-11 against the local
database: 231 findings on 96 vessels, of which 103 are
GAP_PROJECTION_DEVIATION, 89 TELEPORT, 15 POSITION_OUTLIER and
15 GAP_COURSE_CHANGE.

## Findings

| # | Finding | Evidence |
|---|---|---|
| D1 | **One GNSS-spoofing phenomenon appears as 59 separate jumps.** All 59 jumps over 100 km go to or from the same point, **57.67°N 32.53°E** (±0.02°). That point is inland Russia, about 350 km from the eastern Gulf of Finland, where the jumps start. | About 35 vessels over 3 days, 1–2 events per hour. CORRELATED_JUMPS never fires because it needs ≥ 3 vessels within **30 min** and a 100 m target radius; these events are spread over hours. |
| D2 | **Spoofed fixes poison the other detectors.** The spoofed position and its SOG are fed into gap, speed and motion detection. | 36 GAP findings start at the sink and 36 end there. 40 GAP findings have SOG-before > 30 kn. SPEED_SPIKE 43→75 kn and SPEED_DROP 55→33 kn on cargo ships come from the same cause. |
| D3 | **The dark-gap detector has no coverage or port context.** `coverage == nil` means every gap counts as covered (`coverage_ok: true` on all of them). Port is `nil`/`NoPort`, so berth suppression never runs. | Ferries that sail out of Finnish coverage get flagged on every crossing: VIKING GRACE (×4), VIKING GLORY, SILJA SYMPHONY, BIRKA GOTLAND, FINNLADY (a 2,180 km "deviation"). Tugs (TRUVOR ×8, VYATICH) too. |
| D4 | **Dead reckoning runs over the whole gap, and severity grows with gap length.** The projection uses the pre-gap SOG for up to 52 h, and `gapScore` raises severity for longer gaps. It should do the opposite, because a longer gap says less. | One vessel moved **3 km in 17 h** (implied 0.11 kn) but was projected **1,952 km** away because its pre-gap SOG was 62 kn. Overall, **105 of 119 GAP findings fail at least one basic check**: gap > 2 h (69), SOG > 30 kn (40), moved < 5 km (61), or touches the spoof sink (36 + 36). |
| D5 | **The land detector never runs in production.** `Set.WithLandMask` is never called, although `web/data/baltic_land.geojson` is in the repo. | The spoof sink is more than 300 km inland, which should be a trivial LAND_CROSSING. |
| D6 | **Small repeated jumps re-open every hour.** About 8 km jumps around 60.43–60.52°N, 27.85–28.2°E (Vyborg Bay / Vysotsk) toggle between two clusters. The 60-minute cooldown re-opens each time. | RATNIK ×11, YORUNGE ×5, ASTERIY, SVYATOGOR, DERIN, CAPTAIN LEANDROS, VIKING. The ~7.6 km offset is the same across unrelated vessels, so this also looks like regional interference. |
| D7 | **Duplicate and flat signals.** GAP_COURSE_CHANGE and GAP_PROJECTION_DEVIATION are the same measurement with the same summary text. POSITION_OUTLIER has a constant severity of 0.35. | |
| D8 | **`Batch.seen` grows forever.** In a long-running server, the batch dedupe map is never pruned. This is a memory leak on the Pi. | `detector/batch.go` |
| D9 | **Nothing guards against server or ingest outages.** A restart or upstream outage creates a gap on every underway vessel. This database has no fleet-wide outage longer than 15 min, so it is latent, but every restart will hit it. | |
| D10 | **There is no evaluation set.** Thresholds have been tuned by eye; there are no per-pattern expected counts. | |

## Plan (in order)

1. **Evaluation harness first.** Add `reevaluate --dry-run --report=json`
   that prints per-code counts and a per-pattern breakdown. Turn the patterns
   above into small synthetic fixtures under `internal/detector/testdata`:
   spoof sink, ferry leaving coverage, bad-SOG gap, stationary-vessel gap,
   and Vyborg toggling. Add golden tests that assert the expected outcome for
   each. Record the baseline: today's counts on the local DB.
2. **Wire in the missing context (D3, D5).** Load the land mask from the
   bundled GeoJSON (with an `-land-mask` flag). Pass `HarbourDistanceM`/port
   to DarkGap, SpeedChange, Motion and Sideslip. Add a Digitraffic
   coverage mask, derived empirically from grid cells with observed fixes and
   stored as a small committed GeoJSON with a generator script.
3. **Spoof-sink detector (D1, D6).** Over a sliding 24 h window, cluster jump
   destinations within ~2 km. When ≥ 3 distinct MMSIs land in a cluster, mark
   it as a *sink*. Emit one regional `GNSS_SPOOFING` incident per sink with
   member vessels, time span and source area. A per-vessel jump into a known
   sink becomes evidence on that incident instead of a separate TELEPORT.
   Generalise CORRELATED_JUMPS the same way (window 6–24 h, target radius
   1–2 km).
4. **Spoof-aware per-vessel detectors (D2).** Fixes inside a sink radius, or
   marked as outliers, are excluded from the gap, speed, motion and sideslip
   windows, and so is the SOG reported while spoofed.
5. **Dark-gap rework (D4, D7).** Replace whole-gap dead reckoning with a
   **reachability check**: flag only when the reappearance falls outside the
   area reachable at the class v_max, or when the gap is short enough
   (≤ ~60–90 min) for a projection to mean something. Reject pre-gap SOG
   above the class v_max. Require real displacement. Make severity *fall*
   with gap length. Fold course change into the evidence of one GAP code.
6. **Recurrence (D6).** Merge repeated same-code findings for a vessel within
   24 h into one incident with a count. Escalate the cooldown instead of
   resetting it after 60 min.
7. **Severity calibration (D7).** Write one table per code in
   `ANOMALY_DETECTION.md`, and scale POSITION_OUTLIER by implied speed and
   confirmation.
8. **Outage guard (D9).** Record poll success and failure timestamps. Ignore
   gaps that overlap ingest downtime.
9. **Bound `Batch.seen` (D8)** by evicting entries older than the longest
   detector window.
10. Bump detector versions, run `reevaluate` on a DB copy, compare with the
    baseline, and update `docs/ANOMALY_DETECTION.md`.

## Target on the current dataset

- The 59 sink jumps collapse into 1–3 regional GNSS_SPOOFING incidents.
- GAP_* findings drop by ≥ 80 %, and the ferry routes above produce none.
- Spoofing-derived findings no longer show up as SPEED_* or MOTION_*.
- Every remaining finding passes the sanity checks in D4.

## Coordination with the other branches

- This branch owns `internal/detector`, `internal/replay`, and the detector
  wiring in `traffic.New` and `cmd/ais-scope`.
- A new regional incident means a new item shape in `/map/flags` (no single
  MMSI). Add it as a separate top-level array (`regional`) so the existing
  `items` contract and the UI branch keep working. Rendering it is a
  follow-up for the UI once both branches merge.
