# Anomaly Detection

This document defines what "suspicious" means in AIS Scope, how each detector
works, how false positives are controlled, and how the results are presented.

## 1. Principles

1. **Physical plausibility, not intent.** A flag says "this track is inconsistent
   with the reported motion or with the data we have", not "this ship is doing
   something illegal".
2. **Evidence first.** Every detection carries the numbers, timestamps, geometry,
   detector version, and config hash that produced it.
3. **Observed, derived, projected.** Never mix them. A projected position is drawn
   dashed and labelled; it is never used as evidence of where a ship was.
4. **Coverage-aware.** Most "AIS gaps" are receiver gaps. Suppress them unless the
   area is known to be covered.
5. **Deterministic and versioned.** Same input + same config → same output. Re-runs
   are comparable.
6. **Conservative by default.** Precision matters more than recall at launch; a
   short list of well-evidenced flags beats a flood of maybes.

## 2. Pipeline

```
raw fixes
  → clean (sentinels, placeholders, ordering, dedupe)
  → identity epochs / static changes
  → segment (split on gaps, identity changes, long port stays)
  → build context (fixes, segments, coverage, ports, land, config)
  → interference tracker (every fix, in time order; marks spoofed fixes, §5.1a)
  → per-vessel detectors (spoofed fixes excluded)
  → optional cross-vessel stage (suspected collision pairs, encounters)
  → score + confidence
  → store anomaly events
  → group per vessel/window for the list API
```

Each step is a pure function over values except the loading/storing at the edges.
The context builder is the only place that knows about coverage and port masks.

## 3. Cleaning rules

Applied before any detector, in this order. Every rule has a test.

| Rule | Condition | Action |
|---|---|---|
| Invalid coordinate | `lat ∉ [-90, 90]`, `lon ∉ [-180, 180]` | Drop |
| Sentinel coordinate | `lat = 91`, `lon = 181`, both `0` | Drop |
| Placeholder MMSI | `< 100000000`, ends `000000`/`999999`, `111111111` | Drop from vessel analysis |
| Base station | MMSI `00xxxxxxx` | Store separately, never a vessel |
| AtoN | MMSI `99xxxxxxx` | Store separately, exclude |
| SAR aircraft | MMSI `111xxxxxx` | Exclude from vessel list |
| SOG sentinel | `sog ≥ 102.2` | Null SOG |
| COG sentinel | `cog ≥ 360` | Null COG |
| Heading sentinel | `heading = 511` | Null heading |
| ROT sentinel | `rot = -128` (or out of range) | Null ROT |
| Duplicate key | same `(mmsi, event_ts)` | Keep best: `pos_accuracy`, then source priority, then closest to neighbours |
| Out of order | `event_ts < previous` | Sort; if duplicate, keep first per key |
| Clock skew | `received_at - event_ts` outside [-5 min, 24 h] | Keep with `quality=clock_suspect`; exclude from gap severity |
| Identity change | static hash changes | Start new identity epoch; emit identity evidence |
| Long gap | `Δt > segment_gap` (default 6 h) | New segment |
| Port stay | SOG < 1 kn inside port polygon for > 2 h | New segment, `ended_reason=port` |

Notes:

- `event_ts` is the AIS-reported time resolved to a full UTC date. `received_at` is
  the ingestor's clock. See ADR-021.
- Dedupe keeps one fix per `(mmsi, event_ts)`. AIS timestamps have 1 s resolution, so
  reports within the same second are merged; that is sufficient for track analysis
  and prevents duplicate-receiver noise.
- Multi-source duplicates with different positions are kept as one fix; the
  disagreement is recorded as a quality flag and can feed the identity detector.

## 4. Geodesy primitives

All distances use WGS84. For short distances, a local equirectangular projection is
accurate enough (error < 0.1% at Baltic latitudes over < 100 km); great-circle
formulas are used for long legs.

```go
const earthRadiusM = 6_371_008.8

type LatLon struct{ Lat, Lon float64 } // degrees

func HaversineM(a, b LatLon) float64 {
    phi1, phi2 := a.Lat*math.Pi/180, b.Lat*math.Pi/180
    dPhi := phi2 - phi1
    dLambda := (b.Lon - a.Lon) * math.Pi/180
    h := math.Sin(dPhi/2)*math.Sin(dPhi/2) +
        math.Cos(phi1)*math.Cos(phi2)*math.Sin(dLambda/2)*math.Sin(dLambda/2)
    return 2 * earthRadiusM * math.Asin(math.Sqrt(h))
}

func InitialBearingDeg(a, b LatLon) float64 {
    phi1, phi2 := a.Lat*math.Pi/180, b.Lat*math.Pi/180
    dLambda := (b.Lon - a.Lon) * math.Pi/180
    y := math.Sin(dLambda) * math.Cos(phi2)
    x := math.Cos(phi1)*math.Sin(phi2) -
        math.Sin(phi1)*math.Cos(phi2)*math.Cos(dLambda)
    return math.Mod(math.Atan2(y, x)*180/math.Pi+360, 360)
}

func Wrap180(deg float64) float64 {
    return math.Mod(math.Mod(deg+180, 360)+360, 360) - 180
}

func Destination(a LatLon, bearingDeg, distanceM float64) LatLon {
    delta := distanceM / earthRadiusM
    theta := bearingDeg * math.Pi / 180
    phi1, lambda1 := a.Lat*math.Pi/180, a.Lon*math.Pi/180
    phi2 := math.Asin(math.Sin(phi1)*math.Cos(delta) +
        math.Cos(phi1)*math.Sin(delta)*math.Cos(theta))
    lambda2 := lambda1 + math.Atan2(
        math.Sin(theta)*math.Sin(delta)*math.Cos(phi1),
        math.Cos(delta)-math.Sin(phi1)*math.Sin(phi2),
    )
    return LatLon{
        Lat: phi2 * 180 / math.Pi,
        Lon: math.Mod(lambda2*180/math.Pi+540, 360) - 180,
    }
}
```

Derived per consecutive pair:

```go
dtS := fix2.EventTS.Sub(fix1.EventTS).Seconds()
dM := HaversineM(fix1.Pos, fix2.Pos)
vImpliedKn := dM / dtS * 1.943844
bearing := InitialBearingDeg(fix1.Pos, fix2.Pos)
```

Along-track / cross-track relative to the earlier course:

```go
delta := Wrap180(bearing - fix1.COG)
alongM := dM * math.Cos(delta*math.Pi/180)
crossM := dM * math.Sin(delta*math.Pi/180)
```

## 5. Detector catalog

Detector IDs are stable strings used in the database and API. Codes are the
specific reason variants shown in the UI.

### 5.1 `teleport` — implausible position jump

**Question:** did the vessel move farther than physically possible between two
reports?

**Inputs:** consecutive fixes, reported SOG/COG, ship type, position accuracy.

**Formula:**

```
threshold_kn = max(50, v_max_type_kn + 20)
flag if:
    Δt ≥ 2 s
    d ≥ 2 km
    v_implied_kn > threshold_kn
```

`v_max_type_kn` defaults: cargo 25, tanker 20, passenger 40, high-speed 45, tug 15,
fishing 15, other 40. The hard floor of 50 kn avoids flagging fast craft; the
type-aware part catches a cargo ship "moving" at 54 kn.

**Exclusions / downgrades:**

- Single-axis jumps (`|Δlat| / |Δlon| > 50` or inverse): likely coordinate bit
  error → code `POSITION_OUTLIER`, severity ≤ 0.3, confidence ≤ 0.4.
- `Δt < 2 s`: duplicate/multipath → ignore.
- The next fix returns near the previous location: single bad fix → low severity.
  Collapse an outbound-and-return pair through one outlier into a single
  `POSITION_OUTLIER` event (do not emit one event per leg).
- The next fix stays near the new location: persistent jump → high severity.
- Both endpoints inside the same port polygon and `d < 10 km`: berth/reporting
  glitch → suppress.

**Severity:**

```
r = v_implied_kn / threshold_kn
severity = min(0.95, 0.40 + 0.55 × max(0, log10(r)))  # 1×→0.40, 3×→0.66, 10×→0.95
```

**Confidence:** base 0.55; +0.15 if next fix confirms; +0.10 if `pos_accuracy`;
+0.10 if two sources agree; +0.10 if clustered; −0.20 if axis-aligned; cap 0.95.

**Evidence:**

```json
{
  "from": [24.951, 60.169],
  "to": [25.402, 59.881],
  "distance_km": 46.8,
  "dt_s": 10,
  "implied_speed_kn": 9097,
  "reported_sog_kn": 12.4,
  "threshold_kn": 50.0,
  "next_fix_confirms": true,
  "axis_aligned": false
}
```

**UI summary:** "Position jump: 46.8 km in 10 s (implied 9,097 kn)."

---

### 5.1a `interference` — GNSS interference, once per transit

**Question:** is this vessel's position being spoofed or jammed, and where
are vessels being sent to?

GNSS spoofing in the eastern Gulf of Finland makes a vessel's reported
position jump, often to a shared "sink" far inland (57.68 N 32.53 E), and
back, many times in one passage. Reported per jump, it buried every other
finding. `interference-v0.2` (`internal/detector/interference.go`) is a
stateful, causal tracker. It sees every fix once, in time order (ties by
MMSI), **before** the other detectors. Live (`traffic.Buffer`) and
`reevaluate` (`replay`) feed it in the same order, so they agree.

**Episode rule (per vessel):**

```
plausible = the vessel's last fix not marked spoofed
open episode on a fix f if:
    d(plausible, f) ≥ 1 km and Δt ≤ 12 h and implied speed ≥ 200 kn  (the teleport rule)
    or f is inside a known zone and d ≥ 1 km
  episode start = plausible.ts (f.ts if plausible is older than 12 h)
while open, f is spoofed unless:
    d(plausible, f) ≤ 500 m + (1.5 × min(SOG, 40) + 5 kn) × Δt   (30 kn without SOG)
    and f is not in a zone and not ≥ 20 km inland
close when:
    ≥ 1 h of plausible fixes since the last spoofed one and ≥ 20 km from every
    place the vessel was interfered with (it left the area),
    or 6 h without fixes, or 24 h after the start
adoption: 5 mutually plausible spoofed fixes over ≥ 30 min, outside zones and
not far inland, become the plausible track (a vessel first seen while spoofed
is not locked out)
```

A vessel moored or anchored inside the area stays in one episode (up to the
24 h limit, then a new one).

**Exclusion:** spoofed fixes and their SOG are removed from the gap, speed,
anchor-drop, sideslip, motion, land, collision and encounter inputs
(`Set.Interference`, `Batch.Interference`); identity loses only the zone and
inland ones. A gap that spoofed reports fill is not a gap.

**Finding:** one per episode, decided 1 h after it opened (or when it
closes, if sooner), carried by the vessel's fix at that time. Later jumps of
the same episode add nothing. The code depends on what the episode turned
out to be:

| Episode | Code | Severity | Confidence |
|---|---|---|---|
| in a zone, far inland, ≥ 2 jumps, or out and back with ≥ 2 spoofed fixes | `INTERFERENCE_EPISODE` | 0.4 | 0.85 |
| one bad fix, then back | `POSITION_OUTLIER` | 0.3 | 0.6 |
| a jump to a new track the vessel keeps (adopted) | `TELEPORT` | 0.5 + (v − 200) / 2000, ≤ 0.95 | 0.8 |

**Evidence (episode):** `from_*`/`to_*` (first jump), `distance_m`,
`implied_speed_kn` (highest), `jumps`, `spoofed_fixes`, `episode_start`,
`last_spoofed_at`, `duration_s`, `ongoing`, `inland_km`,
`max_reported_sog_kn`, `zone` (`id`, `lat`, `lon`, `radius_m`, `vessels`,
`inland`) or null, and a caveat.

**UI summary:** "Position interference: 4 jump(s), 23 spoofed fix(es) over
2 h 10 min (zone 57.67 N 32.53 E); reported once per transit."

**Zone rule (regional):** the far ends of jumps are kept for 24 h. Ends of
≥ 3 distinct MMSIs within 2 km, or of ≥ 2 MMSIs ≥ 20 km inland on the coarse
land mask (§5.6), make a zone. Its centre is the mean of those ends, its
radius their spread (≤ 2 km). A zone is reported **once**, when it first
qualifies, as `INTERFERENCE_ZONE` with **MMSI 0** (severity 0.6, confidence
0.85), and lives while ends keep arriving. Evidence: `zone_id`, `lat`,
`lon`, `radius_m`, `vessel_count`, `sample_mmsis`, `jump_ends`, `inland`,
`window_s`, `regional: true`, and the caveat "possible GNSS interference or
spoofing target; not a determination about any individual ship".
`/api/v1/map/flags` returns these in its top-level `regional` array, not in
`items`; the map draws each as a circle with its vessel count and time span.

**Report (`reevaluate -report=json`):** the jump patterns
(`jump_over_100km`, `jump_touches_sink`, `jump_repeat_same_vessel`,
`jump_vyborg_bay`) and the sink clusters count findings that carry one
jump's endpoints: `TELEPORT`, `POSITION_OUTLIER` and `INTERFERENCE_EPISODE`
(its first jump). Since step 6 they count episodes rather than single
jumps, so `jump_repeat_same_vessel` counts vessels with more than one
episode, and the sinks stay visible. `scripts/analysis/anomaly-audit.py`
uses the same set. `INTERFERENCE_ZONE` carries no jump and counts only per
code.

---

### 5.2 `dark_gap` — blackout as cover (`dark_gap-v0.3`)

**Question:** while the vessel was making way, we stopped hearing it, although
we would have heard it on its route. When it reappeared, was it somewhere its
route cannot take it, or much later than the route needs?

v0.3 (plan step 5, findings B4, B5, B8) replaced whole-gap dead reckoning,
which projected the pre-gap SOG over up to 52 h, with a reachability
corridor, and merged `GAP_PROJECTION_DEVIATION`, `GAP_COURSE_CHANGE` and
`GAP_IMPOSSIBLE_SPEED` into one code, `GAP_DEVIATION`. `GAP_UNCOVERED` is
no longer emitted: an uncovered gap is ignored.

**Definition of a gap:** `Δt` between consecutive fixes greater than
`max(15 min, 5 × median interval)`, the median taken over the 25 intervals
around it, so a sparse Class B reporter is not flagged for its normal interval.

**Ignored gaps**, in this order:

1. **Spoofed reports in between.** Interference saw the vessel transmit
   (spoofed positions removed from the track), so it was not dark.
2. **Ingest outage** (B8). The gap overlaps an interval in which our ingest
   was down. Live, `traffic.Buffer` records one whenever two successful polls
   are more than 10 min apart, a restart included: `Load` restores the last
   successful poll from `ingest_state`. `reevaluate` infers them from the
   stored fleet: runs of ≥ 10 min in which every minute has under a tenth of
   the fixes of the median non-empty minute.
3. **Berth stay.** Either end within 3 km of a built-in harbour (the
   `HarbourDistanceM` list, B4) with SOG < 2 kn. The gap is dropped silently;
   `GAP_AT_BERTH` is emitted only with `ReportBerthStays`, so port calls do
   not add rows and flagged tracks.
4. **Not making way.** The median SOG of the 5 fixes before and of the 5
   after, and the SOG of the fixes on each side of the gap, must all be
   ≥ 3 kn. A reported SOG above the vessel's v_max is rejected (B5) and
   replaced by the speed its positions show (`sog_before_source: "track"`).
5. **No real displacement.** It reappears < 2 km from where it vanished.
6. **Reception hole** (B4). The start of the gap is outside the receiver
   coverage mask (`web/data/coverage.geojson`, `-coverage-mask`), or under
   60 % of the expected route (the pre-gap course line from the last fix, as
   long as the distance actually covered) is inside it. A teleport is
   reported regardless.

**Corridor.** In a local plane at the last fix, with `along`/`cross` the
reappearance relative to the pre-gap course:

```
half_width = max(10 km, along × tan 20°)
off        = max(0, |cross| − half_width), or −along − 10 km if further behind
explained  = off == 0
          or one turn explains it: legs a → P on cog_before and P → b on the
             course it reappeared on (the first fix's COG), P up to 10 km
             behind a, both legs forward, total ≤ v_max × Δt
```

v_max is per AIS type (`maxSpeedKn`: cargo 22, tanker 18, passenger 30,
high-speed 50, tug/pilot 15, others 25).

**Flag** (`deviation` in the evidence):

```
implied_avg_kn > 50                         → TELEPORT (teleport_from_gap)
implied_avg_kn > v_max + 5                  → unreachable
not explained                               → off_corridor
Δt > 3 × transit and Δt − transit ≥ 2 h     → late
   transit = route length / pre-gap speed; only when the course run for the
   whole gap (capped at 500 km) stays ≥ 60 % in coverage, so a trip out of
   coverage and back does not count, and not for types that loiter for a
   living (30–35 fishing, towing, dredging, diving, military; 50–55 service
   craft)
```

**Severity** no longer rises with gap length (B5):

```
off_corridor: 0.55 + 0.35 × clamp(off_km / 50, 0, 1)
late:         0.45 + 0.30 × clamp((Δt − transit) / 12 h, 0, 1)
unreachable:  0.90
TELEPORT:     0.95
```

**Confidence:** 0.7; +0.1 with a coverage mask; +0.1 if both fixes have
position accuracy; −0.1 if the reported SOG was rejected.

**Codes:**

- `GAP_DEVIATION`: the one blackout code, a priority event.
- `TELEPORT`: reappearance implies over 50 kn.
- `GAP_AT_BERTH`: suppressed, only with `ReportBerthStays`.
- Stored by v0.2 and earlier, still recognised by the UI and the report:
  `GAP_PROJECTION_DEVIATION`, `GAP_COURSE_CHANGE`, `GAP_IMPOSSIBLE_SPEED`,
  `GAP_UNCOVERED`.

**Evidence:** `gap_s`, `from_*`/`to_*`, `deviation`, `along_km`, `cross_km`,
`corridor_half_width_km`, `off_corridor_km`, `route_km`, `route_turn`,
`transit_s`, `implied_avg_kn`, `required_speed_delta_kn`,
`required_course_delta_deg`, `sog_before_kn`, `sog_before_source`,
`sog_after_kn`, `cog_before_deg`, `cog_after_deg`, `course_change_deg`,
`start_covered`, `coverage_fraction`, `coverage_mask`, `v_max_kn`.

**UI summary:** "Not observed for 3 h 1 min while underway; reappeared 26.2 km
outside the corridor of its route."

**Wording:** "not observed", never "went dark" in the primary label. The evidence
card may say "AIS gap" and explain coverage.
card may say "AIS gap" and explain coverage.

---

### 5.3 `speed_change` — sharp speed change while underway

**Question:** did reported SOG change faster than this vessel can physically
accelerate or decelerate under its own power?

**Preprocessing:** median-filter SOG with a 5-sample window to remove single-sample
glitches; drop sentinel values.

**Speed-change limit (`a_max`, kn/min), `speed_change-v0.2`:** with a known length
`L` (AIS dimensions, metres), `a_max = clamp(330 / L, 0.75, 6)`. Stopping distance
scales with size: a 330 m VLCC sheds about 1 kn/min in a crash stop, a 100 m coaster
about 3.3. Without a length the type limit applies. Live, the traffic buffer keeps
each tracked vessel's type and length from the metadata polls (restored from the
store on restart); re-evaluation reads them from the store.

**Type limits (fallback without a length):**

| Group | Limit |
|---|---|
| Tanker | 1.5 |
| Cargo | 2.0 |
| Passenger/ferry | 5.0 |
| High-speed craft | 8.0 |
| Tug / pilot / towing | 6.0 |
| Fishing | 4.0 |
| Other / unknown | 4.0 |

**Formula:** compare median SOG in a 5-minute window before vs after the candidate
point.

```
Δsog = |sog_after - sog_before|
threshold = min(12, a_max × 5)      # cap for very maneuverable types
flag if Δsog ≥ threshold
    and sog_before > 2 kn                       # was making way, so a stop is real
    and not inside a port/anchorage polygon     # exclude berthing and anchoring
    and ROT < 20 °/min at the transition
    and (a rise, or no fix in the after-window reports nav status 1)
```

A drop into a stop that the vessel reports as "at anchor" is left to
`anchor_drop` (5.3a), so one event is not reported twice. A 10 kn → 1.5 kn anchor
drop of a 120 m ship (8.5 kn in 5 min) stays below this trigger (12 kn); it is the
anchor-drop rule that catches it.

**Corroboration:** compute the same change from positions (displacement over the
window). If the track shows it, the change is physically real: `corroborated=true`.
If not, it is likely a transponder/reporting glitch: `corroborated=false` and the
severity is reduced.

**Severity:**

```
ratio = Δsog / threshold
base  = 0.35 + 0.30 × min(1, (ratio - 1) / 2)
if corroborated: severity = base
else:            severity = min(0.35, base × 0.6)
```

**Confidence:** base 0.6; +0.15 if corroborated; +0.10 if ≥ 5 clean samples on each
side; −0.25 if ROT is high or the vessel is in a port; cap 0.9.

**Codes:** `SPEED_SPIKE`, `SPEED_DROP`, `SPEED_INCONSISTENT_WITH_TRACK`.

**Evidence:** before/after median SOG, timestamps, Δsog, implied acceleration
(kn/min), type limit, ROT, corroborated flag, distance covered.

**UI summary:** "Speed 14.2 → 3.1 kn in 2 min (5.6 kn/min; cargo limit ~2)."

---

### 5.3a `anchor_drop` — anchor dropped while underway

**Question:** did the vessel stop abruptly in open water and then behave like a ship
at anchor? This is the user's priority 2 (`anchor_drop-v0.1`, plan step 4, finding
A5). It runs live on the high-resolution ring; stored history (10-min fixes) cannot
show it, so `ANCHOR_DROP` is one of `replay.KeptCodes`.

**Preprocessing:** a *trailing* 3-sample median of SOG (`trailingMedianSOG`). It
never looks ahead, so every value the rule uses at a fix depends only on that fix
and earlier ones, and a live window decides the finding on the same fix as a full
re-run.

**Rule**, for each stop `s` (the first fix whose filtered SOG falls below 2 kn):

```
cruise   = highest 5-min median SOG in the 20 min before s   ≥ 5 kn
u        = last fix before s with SOG ≥ 0.8 × cruise, at most 15 min before s
decel    = (sog_u − sog_s) / (t_s − t_u)                     kn/min
ratio    = decel / a_max                                     ≥ 0.4  (a_max as in 5.3)
underway before u: no majority of nav status 1/5/6 in the 5 min before u
s outside the port/anchorage mask and ≥ 5 km from the nearest harbour
stopped: median SOG of s.. < 2 kn over ≥ 3 fixes, none ≥ 3 kn (else under way again)
corroborated within 30 min of s by
    nav status 1 (at anchor) on any fix, or
    the heading swinging ≥ 30° (to the wind or current)
```

The finding runs from `u` to the deciding fix: the first fix at which the stop is
confirmed and corroborated. Without corroboration nothing is reported. Routine
arrival at an anchorage sheds speed over 15–30 min (≈ 0.4 kn/min, a fifth of a
180 m ship's ability), so it fails the deceleration ratio; the
`noise-anchorage-arrival` fixture holds this.

**Severity:** `0.55 + 0.25 × clamp((ratio − 0.4) / 1.1, 0, 1)`, +0.10 when both nav
status and a swing corroborate (only when both arrive on the same fix), cap 0.9.
Step 7 replaces this with rarity-based significance.

**Confidence:** 0.6; +0.1 for nav status, +0.05 for a swing alone, +0.2 for both.

**Evidence:** `cruise_sog_kn`, `sog_before_kn`, `sog_after_kn`, `drop_duration_min`,
`deceleration_kn_min`, `decel_limit_kn_min`, `decel_ratio`, `nav_status_anchor`,
`heading_swing_deg`, `corroboration` (`nav_status`, `heading_swing`,
`nav_status_and_heading_swing`), `stopped_at`, `harbour_distance_m`, `length_m`,
`ship_type`.

**UI summary:** "Stopped from 10.0 to 1.5 kn in 4 min away from harbour (77% of the
vessel's stopping ability), then reported at anchor."

---

### 5.4 `sideslip` — anchor drag / sustained heading-course mismatch

**Question:** is the vessel moving significantly sideways relative to where its bow
points, beyond its own usual offset, for longer than currents or a turn can
explain? The target is an anchor dragged while underway (the Eagle S pattern):
COG holds while the heading sits well off it, at a few knots, for tens of
minutes. Version `sideslip-v0.2` (plan step 4).

**Definitions:**

```
rel_crab_deg = wrap180(cog - heading - baseline_offset)
trail        = the fixes in the 5 min ending at a fix
dragged_m    = path length over the episode
lateral_m    = dragged_m × sin(median |rel_crab|)
```

`baseline_offset` is the vessel's constant heading offset from the 24 h
heading-offset statistic (step 2, finding A4): used once it covers ≥ 6 h with a
spread < 5°, otherwise 0. A drag widens the spread, so it cannot teach the
baseline to hide itself unless it lasts most of a day. Reevaluate builds the
same statistic along the track, so each fix is judged against the baseline
known at its time.

**Per-fix state** (from the trail; a fix whose trail is cut off by the start
of the input is not judged): trail median SOG > 2 kn; not in port; no majority
of nav status 1/5/6; no |ROT| ≥ 10 °/min and |ΔCOG| < 30° over the trail; at
least 3 fixes with heading. Then the trail median |rel_crab| makes the fix
*drag* (≥ 20°), *clean* (< 10°) or in between.

**Episode:**

```
onset:  a run of clean fixes spanning ≥ 10 min (≥ 3 fixes) that ends
        ≤ 10 min before the first drag fix
ends:   on the first fix ≥ 10 min after the last drag fix
report: duration (first to last drag fix) ≥ 15 min
        and ≥ 5 drag fixes and lateral_m ≥ 500
```

One finding per episode. It is decided causally: on the fix that ends the
episode, or, if the episode is still running, on the fix at which it reaches
90 min (evidence `ongoing: true`; the rest of that episode is not reported
again). The finding runs from the first drag fix to the last (or the 90 min
fix), so it is decided after its own end: `DecidedLate` lets the live path
emit it once, keyed by start and end. The onset rule keeps a vessel whose
heading is offset from the moment it is first seen (a compass error the
baseline has not learnt) quiet, and stops a live ring from finding an episode
again once its onset has left the ring; the 90 min cap keeps onset plus
episode inside the ~3 h ring, so live and reevaluate decide the same finding.
An episode still open at the end of the data, or whose vessel goes silent and
never reports again, is not reported.

Why 20° above the vessel's own offset? At 10 kn with a 1 kn cross-current the
current-induced crab is about 5.7°; severe leeway is typically < 10°. The
anchor-drag fixture drags at 25–35°.

**Variants:**

- **Constant bias** (reevaluate only): standard deviation of `crab_deg` < 5° and
  duration > 6 h over the whole track. Code `HEADING_OFFSET_PERSISTENT`,
  severity 0.35, confidence 0.6, note "possible compass or installation error".
  Not a strong suspicion. The live path does not emit it.
- **Drag episode**: code `SIDESLIP`, severity 0.45–0.95 by duration and
  distance dragged.

**Severity:**

```
duration_score = clamp(duration_h / 2, 0, 1)
distance_score = clamp(dragged_m / 20000, 0, 1)
ang_score      = clamp((median_abs_rel_crab - 20) / 40, 0, 1)
severity = min(0.95, 0.45 + 0.25 × duration_score + 0.20 × distance_score + 0.05 × ang_score)
```

A 15 min drag at 7 kn (3.2 km) gives ≈ 0.51; the 58 min, 12.6 km fixture drag
≈ 0.71; a 2 h, 20 km drag ≈ 0.90+. Proximity to seabed cables and pipelines
should raise it further once such a dataset is added.

**Confidence:** base 0.6; +0.15 if heading is present on every episode fix,
otherwise −0.2; +0.10 if `pos_accuracy` on every fix.

**Evidence:** median/max relative crab angle, signed mean, duration, median SOG,
distance dragged, lateral offset, heading availability, `ongoing`,
`baseline_offset_deg` when a baseline was used, start and end positions.

**UI summary:** "Heading and course differ by 30° for 58 min at 6.8 kn: dragged
12.6 km, ≈ 6.3 km sideways."

**Optional improvement:** subtract Copernicus CMEMS surface currents to get a
through-water course before computing crab; this reduces false positives in strong
current areas. Deferred (ADR deferred list).

---

### 5.5 `motion_inconsistent` — reported motion does not match the track

**Question:** does the reported SOG/COG vector disagree with the actual displacement
over a sustained window?

**Formula:** over a 10-minute window with ≥ 5 fixes:

```
actual_speed_kn = distance / duration × 1.943844
actual_bearing  = bearing(first, last)
speed_error_kn  = |actual_speed_kn - median_sog_kn|
dir_error_deg   = |wrap180(actual_bearing - median_cog_deg)|
```

**Flag:**

```
speed_error_kn ≥ 3
or (dir_error_deg ≥ 30 and actual_speed_kn ≥ 3)
```

Exclude turns (ROT/ΔCOG), port polygons, and windows spanning a gap.

**Why it matters:** it catches manipulated SOG/COG even when heading is unavailable,
and it corroborates sideslip and speed-change flags.

**Severity:** 0.45–0.8 by error magnitude; **confidence** 0.6–0.85 with clean fixes.

**Codes:** `MOTION_SPEED_MISMATCH`, `MOTION_DIRECTION_MISMATCH`.

**Interaction:** `motion_inconsistent` and `sideslip` overlap. When both fire for the
same window, count only the stronger one in the vessel score (ADR-009 consequence).

---

### 5.6 `land` — track crosses land

**Question:** does the track pass over land in a way that cannot be explained by a
canal, map error, or a single bad fix?

**Land mask (`land-v0.2`):** `serve` and `reevaluate` load the bundled map
coastline `web/data/baltic_land.geojson` minus the lakes in
`web/data/inland_water.geojson` (flags `-land-mask`, `-water-mask`; `""`
disables the rule). It is rasterised once at 0.005° × 0.01° (about 550 m,
1 MB), so a point test is O(1) on the Pi. That outline is coarse: about
4,400 vertices for the Baltic, Helsinki South Harbour 600 m and Turku harbour
4.8 km "inland", the Bothnian coast off by more than 10 km. With it the rule
uses `CoarseLandConfig`: only depth ≥ 20 km counts. That still catches the
spoofing sink at 57.68 N 32.53 E, hundreds of km inland (finding B6). A
validated coastline (Natural Earth 10m with canals whitelisted) could use the
original thresholds below.

**Rule:** sample the segment every 1 km (coarse mask; 200 m with a validated
one); flag if either

- ≥ 3 consecutive fixes are ≥ 20 km inland (1 km), or
- the sampled path spends ≥ 20 km inland continuously (2 km).

**Suppression:** a single fix inland → `POSITION_OUTLIER` low severity, not `LAND`.
Coordinates inside a known lake/port basin are not land.

**Severity:** 0.5 + 0.4 × clamp(max_inland_km / 10, 0, 1).

**Confidence:** 0.7 if ≥ 3 fixes with `pos_accuracy`; 0.5 if only one source; 0.9 if
multiple sources agree.

**Code:** `LAND_CROSSING`.

**Evidence:** inland distance, fix count, start/end, sampled polygon intersection,
map/land-mask version.

**Note:** this is also a data-quality signal; the evidence card says "could be a
positioning error, a map generalization error, or manipulated position".

---

### 5.7 `identity` — contradictory identity or simultaneous positions

**Question:** is this MMSI being used by more than one transmitter, or is the static
identity internally inconsistent?

**Checks:**

| Check | Code | Severity |
|---|---|---|
| Same MMSI in two clusters > 50 km apart within 10 min, each with ≥ 2 fixes | `MMSI_SIMULTANEOUS_POSITIONS` | 0.85 |
| IMO checksum invalid | `IMO_INVALID` | 0.30 |
| MID in MMSI does not match flag/callsign pattern | `MID_MISMATCH` | 0.35 |
| Dimensions change > 20% mid-voyage | `DIMENSIONS_CHANGED` | 0.40 |
| Ship type changes mid-voyage | `TYPE_CHANGED` | 0.45 |
| Name/callsign changes without a long gap or port call | `IDENTITY_CHANGED` | 0.40 |
| Two MMSIs report the same IMO simultaneously far apart | `IMO_CONFLICT` | 0.75 |

**Confidence:** high for simultaneous positions (0.7–0.9); lower for static
inconsistencies (0.5–0.7), because misconfigured transponders are common.

**Clustering:** use a simple grid/DBSCAN over the 10-minute window, not a full
trajectory model. The evidence includes both clusters and the alternating timestamps.

---

### 5.8 `correlated_jumps` — retired

Retired on 2026-12-12 (ADR-029). It clustered TELEPORT findings of ≥ 3
vessels with a shared source (10 km) and target (100 m) in 30 min, code
`CORRELATED_POSITION_JUMPS`. The interference tracker now marks the far end
of every such jump spoofed before any other rule sees it and reports the
shared target as one `INTERFERENCE_ZONE`, so the rule could no longer fire.
Stored rows with the code are legacy; `reevaluate` drops them.

---

### 5.9 `suspected_collision` — close approach plus incompatible kinematics

**Question:** did two vessels come into close proximity while at least one showed a
kinematic discontinuity consistent with a physical contact, without a benign
explanation such as berthing, a lock, or a tug operation?

AIS cannot prove contact. The detector looks for the *combination* of geometry and
kinematics that makes a collision plausible; the output is always a review item.

**Stage:** cross-vessel pair scan after cleaning and segmentation. Candidate pairs
are found with an H3/grid bucket, not all-pairs comparison.

**Candidate conditions (all required):**

```
CPA ≤ 100 m at a common, projected position
both vessels have ≥ 3 clean fixes within the pair window
median SOG ≥ 3 kn in the last three pre-CPA fixes of at least one vessel
both vessels' newest fixes are ≤ 120 min older than the snapshot's newest fix
no track fix or projected CPA lies within 500 m of a port or anchorage
```

CPA is derived from linear interpolation between observed fixes at one shared
instant and is labelled "estimated". It is not rendered as an observed position
and cannot be used as the sole evidence. Raw fixes taken minutes apart are not
compared as if they were simultaneous. Candidate pairs are compared within a
`pair_window_min` (10 min) window, and interpolation is only allowed across fixes
≤ `max_interpolation_s` (60 s); longer gaps are not bridged. A fix outside the
window is no longer allowed to fall back to the whole stored track. The 500 m
port rule is a hard gate; tracks 500–1000 m from a port are downweighted by the
confidence rule below. The mask is injected with `Batch.WithPort`/`WithHarbour`;
without a deployment dataset the detector falls back to a small built-in Baltic
harbour-point list, so authoritative port and anchorage polygons are recommended.

The lower MMSI is stored as `mmsi` and the higher as `related_mmsi`. That stable
ordering makes the pair symmetric, idempotent, and safe to re-run; presentation may
swap the perspective, but storage does not.

**Kinematic trigger (at least one):**

```
A) speed change: |ΔSOG| ≥ 2 kn within ≤ 3 min (≥ 70% drop or 6 kn → 2 kn is enough)
B) course change: |ΔCOG| ≥ 30° between adjacent fixes near CPA
C) sideslip change: |Δ(COG − heading)| ≥ 30° between adjacent fixes near CPA
```

**Controlled approach (`suspected_collision-v0.3`):** a ship that hits another
closes the range at about its own speed until contact; one that is brought
alongside (pilot boarding, a patrol stopping a ship, a planned rendezvous) has
shed nearly all of it by then. The detector measures the mean range closing rate
over the `approach_lookback` (60 s) before CPA, from positions interpolated on the
whole supplied tracks (the approach can start before the pair window), between
fixes at most 180 s apart:

```
approach_closing_kn = max(0, range(cpa_time − 60 s) − cpa_m) / 60 s
approach_closing_kn < 3 kn  →  suppress (controlled alongside approach)
```

3 kn sits between the two cases: a ship that runs into another at 5 kn or more
closes at about that speed in its last minute, while a vessel stopping alongside from 20 kn with a 4-min
deceleration closes the last minute at about 2–3 kn, and two ships already lying
alongside that then depart close at well under 1 kn. When the rate cannot be
measured (a fix gap over 180 s at the lookback time, or CPA within a minute of
the first fix), the finding is kept and `approach_closing_kn` is `"unknown"`.
The decision is local to the collision detector: the encounter finding that
would describe the same meeting comes only after 45 min of separation.

Excess deceleration beyond 2× the type limit and a silent track end within
500 m of the other vessel are corroborating evidence, not standalone triggers.
A majority of at-anchor/moored/aground status in the pre-CPA window suppresses a
finding: COG is noisy at anchor and can otherwise imitate a turn.

Require a second corroborating signal for high confidence: both vessels show a
discontinuity or a track ends with confirmed coverage. CPA ≤ 100 m is now a hard
candidate gate, not a confidence bonus. A single speed drop near a passing vessel
is not enough for a high-confidence flag.

**Severity:**

```
drop_ratio = (pre_sog - post_sog) / max(pre_sog, 0.1)
absolute_stop = pre_sog >= 6 and post_sog <= 2

closeness  = clamp((300 - cpa_m) / 300, 0, 1)
speed      = clamp((drop_ratio - 0.70) / 0.30, 0, 1)
if absolute_stop and speed < 0.5: speed = 0.5   # 6 kn → 2 kn is still meaningful
course     = clamp((|Δcog| - 30) / 60, 0, 1)
termination = 1 if C else 0
kinematic  = max(speed, course, termination)

severity = min(0.95, 0.60 + 0.25 × closeness + 0.15 × kinematic)  # 0.60–0.95
```

**Confidence:** base 0.40; +0.15 if both tracks have ≥ 5 clean fixes; +0.10 if
both vessels show a discontinuity; +0.10 if a track ends and coverage is confirmed;
+0.10 if two independent sources agree; −0.20 if either track comes within
`port_buffer_km` (1 km) of a port/anchorage boundary; −0.15 if coverage is uncertain
or only one source; clamp to 0.05–0.90. The ≤ 100 m CPA bonus was removed because
it is now a required gate.

**Exclusions / downgrades:**

- Either track or the projected CPA within 500 m of a port, anchorage, lock, or
  canal: suppress.
- A majority of at-anchor/moored/aground reports on either vessel: suppress.
- Either vessel's newest fix more than 120 min older than the snapshot: suppress,
  while keeping replay relative to the newest fix in the historic snapshot.
- One vessel is service craft (AIS type 50–55: pilot, SAR, tug, port tender,
  anti-pollution, law enforcement) and the CPA is within 15 km of a harbour
  (`ServiceCraftHarbourM`, the harbour approach where pilots board and tugs
  make fast): suppress. Farther out the normal rule applies.
- The range closed at < 3 kn over the last minute before CPA (controlled
  alongside approach, see above): suppress.
- Routine ferry berthing, close passing in a narrow channel, or a race: suppress
  when the kinematic trigger is absent.
- A single position outlier that creates a false close approach: remove via the
  teleport cleaning rules before pairing.
- One vessel has no AIS or is outside coverage: not detectable. State this
  limitation in the evidence card.

**Evidence:** both MMSIs, CPA and time, observed vs interpolated flag, projected
positions at CPA, closing speed, approach closing rate, pre/post SOG, deceleration, course change,
track-end flag, distance to port, coverage fraction, and both track segments.
The UI summary is "Two vessels came within 84 m at 14:32 UTC; one lost 11 kn in
40 s. AIS cannot confirm contact."

**Label:** `Suspected collision (unconfirmed)`. Never "collision", "hit", "struck",
or "accident" in the primary label.

---

### 5.9a `encounter` — rendezvous or interdiction at sea

**Question:** did two vessels meet alongside, away from harbour, and what kind of
meeting was it?

**Stage:** cross-vessel, same candidate pairs as `suspected_collision`. Live, it
runs on the high-resolution ring (step 2) over the 2 h pair window plus the
20 min approach window before it; re-evaluation covers each pair's whole history.
Both tracks are resampled every 30 s; a fix gap over 5 min makes a sample unusable.

**Rule (`encounter-v0.3`):**

```
close phase:  ≤ 100 m apart and both SOG < 5 kn, for ≥ 15 min
separation:   > 500 m apart for ≥ 45 min after the close phase (any speed)
every sample from close start to separation start usable, not in port,
  and ≥ 5 km from a harbour
no SUSPECTED_COLLISION for the pair within the encounter (±5 min)
service craft (AIS 50–55) within 15 km of a harbour: excluded
```

v0.1 also required both vessels below 5 kn until they were 500 m apart, so a
meeting that ended with a normal departure at 10 kn was never reported. Only the
close phase must be slow now.

A pair is reported once per meeting: a candidate is dropped while an encounter
already emitted for the pair ends (separation start + 45 min) at or after the
candidate's close start. v0.2 deduped on the close start rounded to a minute.
Live, the pair window trails the newest fix, so in a close phase longer than
the window the first close sample moved forward on every poll and the same
meeting was re-emitted about once a minute (Pi, 2026-12-12: 508 rows from 23
pairs).

**Kind** (evidence `kind`), read from the 20 min before the close phase:

```
interdiction: one vessel's top SOG ≥ 15 kn and ≥ 1.5 × the other's top SOG,
              the other's top SOG ≥ 3 kn (it was under way),
              and the other's median SOG while close ≤ 1 kn (it stopped)
rendezvous:   everything else: both slow and alongside
```

Interdiction needs positive evidence; a meeting whose approach is not in the
window (fix gaps, the pair first seen alongside) is a rendezvous. Evidence has
`approach_max_sog_kn` (per vessel, `"unknown"` without approach samples),
`close_median_sog_kn`, and for an interdiction `approaching_mmsi` and
`stopped_mmsi`.

**Severity / confidence:** rendezvous 0.35, interdiction 0.5; confidence 0.6.
The finding is emitted once the separation is complete, 45 min after it starts.

**Exclusions:** the harbour distance uses the injected port mask and harbour
function; the built-in fallback list now includes the Gulf of Finland ports
(Hanko, Inkoo, Vuosaari, Sköldvik, Loviisa, Kotka Mussalo, Hamina, Paldiski,
Muuga, Kunda, Sillamäe, Ust-Luga, Primorsk, Vysotsk, Vyborg, St Petersburg), so
pilot boats working the Hanko approach (59.81 N 22.91 E) are excluded.

---

### 5.10 Detector summary table

| ID | Code(s) | Primary input | Key threshold | Typical severity |
|---|---|---|---|---|
| `teleport` | `TELEPORT`, `POSITION_OUTLIER` | consecutive fixes | implied > max(50 kn, type max + 20 kn) | 0.4–0.95 |
| `interference` | `INTERFERENCE_EPISODE`, `INTERFERENCE_ZONE` (MMSI 0, regional) | every fix in time order, land mask | episode: ≥ 1 km at ≥ 200 kn from the last plausible fix, one finding per episode; zone: jump ends of ≥ 3 MMSIs within 2 km in 24 h | 0.4 (episode), 0.6 (zone) |
| `dark_gap` | `GAP_DEVIATION`, `TELEPORT`, `GAP_AT_BERTH` | gap + reachability corridor | outside a ±max(10 km, 20°) corridor or a one-turn route, or > 3× the transit time; covered start and route; no ingest outage; > 50 kn becomes teleport | 0.45–0.95 |
| `speed_change` | `SPEED_SPIKE`, `SPEED_DROP`, `SPEED_INCONSISTENT_WITH_TRACK` | median SOG | ΔSOG ≥ min(12 kn, a_max × 5 min), a_max by length or type | 0.21–0.65 |
| `anchor_drop` | `ANCHOR_DROP` | trailing-median SOG, nav status, heading | stop to < 2 kn at ≥ 40% of a_max, ≥ 5 km from harbour, nav status 1 or ≥ 30° swing within 30 min | 0.55–0.9 |
| `sideslip` | `SIDESLIP`, `HEADING_OFFSET_PERSISTENT` | COG vs heading, 24 h offset baseline | ≥ 20° above baseline for ≥ 15 min, > 2 kn, ≥ 500 m sideways, after a normal-heading onset; one per episode | 0.35–0.95 |
| `motion_inconsistent` | `MOTION_*` | reported vs actual vector | speed error ≥ 3 kn or direction ≥ 30° | 0.45–0.8 |
| `land` | `LAND_CROSSING` | land mask | ≥ 20 km inland on the coarse mask, ≥ 3 fixes | 0.5–0.9 |
| `identity` | `MMSI_*`, `IMO_*`, `IDENTITY_*` | static + simultaneous fixes | 50 km / 10 min | 0.3–0.85 |
| `suspected_collision` | `SUSPECTED_COLLISION` | pair tracks + kinematics | CPA ≤ 100 m, ≥ 3 kn pre-speed, ≥ 500 m from port, track ≤ 120 min old + speed/course/sideslip change; closing ≥ 3 kn in the last minute | 0.60–0.95 |
| `encounter` | `ENCOUNTER` (`kind` rendezvous/interdiction) | pair tracks, 30 s resampling | ≤ 100 m and < 5 kn for ≥ 15 min, then > 500 m for ≥ 45 min, ≥ 5 km from harbour; interdiction: ≥ 15 kn approach, other stops | 0.35–0.5 |

## 6. Scoring and grouping

### 6.1 Atomic detection

```
contribution_i = severity_i × confidence_i × weight_detector
```

Default weights: `teleport 1.0`, `suspected_collision 1.0`,
`dark_gap 0.9`, `land 0.8`, `sideslip 0.75`, `motion_inconsistent 0.7`,
`speed_change 0.6`, `identity 0.5`, `position_outlier 0.2`.

Weights express how much a detector's signal should move the triage score, not its
truth. They are config, not code.

### 6.2 Vessel/window score

```
score = 1 - Π(1 - contribution_i)
bonus = min(0.10, 0.03 × max(0, distinct_families - 1))
score = min(0.99, score + bonus)
```

- `distinct_families` counts independent detector families (teleport, gap, speed,
  sideslip, land, identity, collision). The bonus is capped at +0.10.
- Mutually exclusive pairs: `sideslip` + `motion_inconsistent` (keep the stronger);
  `teleport` + `land` for the same fixes (keep `teleport`, which is more specific).
- When `suspected_collision` fires, suppress the overlapping `speed_change`,
  `motion_inconsistent`, and `sideslip` events on **both vessels in the pair** and
  in the same window, so the same kinematic event is not counted three times.
- Score is a **triage rank**, not a probability and not a verdict.

### 6.3 Score bands

`severity` on a detection is the physical seriousness of that event; the score band
is the triage rank of the vessel/window row.

| Score band | Label | UI treatment |
|---|---|---|
| < 0.25 | Info | Grey, hidden by default |
| 0.25–0.44 | Low | Blue/grey chip |
| 0.45–0.64 | Medium | Amber chip |
| 0.65–0.84 | High | Orange chip |
| ≥ 0.85 | Critical | Red chip, bold row |

Color is never the only signal: every chip has a label and an icon.

The same bands label atomic severity in API responses: a row's `severity` is the
maximum severity of its detections, while its score band is computed from the
aggregate. A high-severity event can therefore sit in a medium score band when its
confidence is low.

### 6.4 Grouping

- API default: one row per `(mmsi, selected window)`.
- Each row contains all detections in the window, the top three reasons, and the
  total count.
- A "show events" toggle expands to atomic detections.
- Grouping must not hide a severe event: if any detection is high/critical, the row
  is high/critical even if the aggregate score is lower (defensive rule).

**Baseline incident rule.** The runnable single-source app treats one kind of
suspicious behaviour (for example, repeated apparent teleports during GPS
jamming) as one incident. The first flag is saved immediately, repeated flags of
that kind are saved at five-minute resolution, and a different kind of flag
starts a new incident that is also saved immediately. Clean positions on an
incident track are stored at the same five-minute resolution; only a stored
clean position ends the incident, so a short clean gap does not reopen it as a
new incident. Every saved anomalous position is drawn as an individual map
point, but the review list shows only the first flag of each incident.
`incident_id` is persisted with each flag so a restart does not split or merge
an incident. Normal positions are sampled at ten-minute resolution in the RAM
buffer and persisted on graceful shutdown.

### 6.5 Significance

Each finding in the API carries `significance = rarity x (1 - P(false positive))`, in [0, 1]. The UI's priority lists rank by it (`web/incident-priority.js`).

- **Rarity** = `-log10(rate) / 6`, clamped to [0, 1], where `rate` is the code's prior base rate in findings per vessel-hour (`internal/detector/significance.go`). Common patterns (`INTERFERENCE_ZONE` 1e-2, `INTERFERENCE_EPISODE` 8e-3, `ANCHOR_DROP` 1e-2) rank low; `SUSPECTED_COLLISION` (1e-6) and `ENCOUNTER` (5e-5) rank high. `GAP_DEVIATION` uses its `deviation` sub-kind: `late` 5e-4, `off_corridor` 1e-4, `unreachable` 2e-5. Four rates are fitted from the reference DB (2026-12-12 dry-run of `reevaluate`, 59,517 positions, 9,347 vessel-hours counted as distinct vessel-hours with at least one stored position): `ANCHOR_DROP` 91 findings (1e-2), `INTERFERENCE_EPISODE` 74 (8e-3), `MOTION_SPEED_MISMATCH` 37 (4e-3), `LAND_CROSSING` 27 (3e-3). Every other rate, the gap sub-kinds included, is still a prior: each has under 20 findings there, or is not a per-vessel rate (`INTERFERENCE_ZONE`). `SUSPECTED_COLLISION` (17 findings) is deliberately not fitted: its reference-DB hits are mostly close passes, and fitting would rank the priority detector as common. The denominator is approximate, because unflagged vessels are stored at ten-minute resolution. Refit from a Pi export once it has run for a while.
- **P(false positive)** starts at `1 - confidence` (confidence already counts coverage mask and position accuracy), plus 0.2 when the gap start was not covered, plus 0.1 when the reported SOG was rejected (`sog_before_source = track`). Capped at 0.95.

## 7. False-positive controls

| Cause | Detector affected | Control |
|---|---|---|
| No receiver coverage | `dark_gap` | Coverage mask: gap start and expected route must be covered |
| Ingest outage or restart | `dark_gap` | Poll gaps (live) or fleet-wide quiet minutes (`reevaluate`) |
| Port/anchorage stay | `dark_gap`, `speed_change` | Port polygons, SOG < 2, suppression |
| Normal manoeuvring | `speed_change`, `sideslip` | ROT/ΔCOG exclusion, type limits, persistence |
| GPS multipath / glitch | `teleport`, `land` | Single-fix outlier handling, next-fix confirmation |
| Coordinate bit error | `teleport` | Axis-aligned jump filter |
| MMSI reuse | all | Identity epochs, simultaneous-position detector |
| Clock skew | `dark_gap`, `speed_change` | `event_ts` vs `received_at`, quality flag |
| Duplicate/out-of-order | all | Dedupe and sort before detectors |
| Current / leeway | `sideslip` | 20° above baseline, lateral offset, optional CMEMS correction |
| Compass bias | `sideslip` | 24 h offset baseline, onset rule, constant-bias variant |
| Legitimate fast craft | `teleport` | Type-aware max speed and 50 kn floor |
| Berthing / lock / narrow channel | `suspected_collision` | Hard 500 m port exclusion, CPA + kinematic requirement, routine-close-pass suppression |
| Anchored vessels swinging | `suspected_collision` | 3 kn median pre-speed, majority at-anchor/moored status suppression |
| Stale stored track | `suspected_collision` | 120 min snapshot-relative age gate; no fallback to the whole track |
| Tug / pilot / towing operation | `suspected_collision`, `encounter` | AIS types 50–55 within 15 km of a harbour excluded; farther out, never treat proximity alone as a flag |
| Vessel brought alongside under control (pilot boarding, interdiction, rendezvous) | `suspected_collision` | Range closing < 3 kn over the minute before CPA suppresses |
| Single position glitch creating a pair | `suspected_collision` | Clean and outlier-filter tracks before pairing |
| Close ferry passing or race | `suspected_collision` | Require a kinematic discontinuity, not just distance |
| AIS not present on one vessel | `suspected_collision` | Explicit "not detectable" limitation; no inference from absence |
| Weather/ice avoidance | all | Route deviation is not a v1 detector; human review |
| GNSS interference (many ships) | `teleport`, `land` | The interference tracker reports one episode per vessel and one area-level zone |

The coverage mask is the single most important control. It must be built and tested
before the `dark_gap` detector ships.

## 8. Detector configuration

Validated by `koanf` + `go-playground/validator`. Stored in `detector_config`; the
active version is explicit. Example (`backend/internal/config/detectors.yaml`):

```yaml
version: "2026-11-01"
coverage:
  cell_resolution: 7          # H3 resolution (~5 km²)
  min_fixes_per_hour: 20
  min_vessels_per_hour: 5
  path_sample_km: 5
  min_coverage_fraction: 0.6

teleport:
  min_distance_km: 2
  min_dt_s: 2
  hard_floor_kn: 50
  type_margin_kn: 20
  max_v_kn: {cargo: 25, tanker: 20, passenger: 40, high_speed: 45, tug: 15, fishing: 15, other: 40}
  axis_ratio: 50
  cluster:
    window_min: 30
    source_eps_km: 10
    target_eps_km: 0.1
    min_vessels: 3

dark_gap:
  min_gap_min: 15
  interval_multiplier: 5
  enroute_min_sog_kn: 3
  harbour_berth_km: 3
  min_displacement_km: 2
  corridor_min_km: 10
  corridor_half_angle_deg: 20
  late_factor: 3
  late_min_extra_h: 2
  teleport_speed_kn: 50
  impossible_speed_margin_kn: 5
  min_coverage_fraction: 0.6
  outage_min_gap_min: 10

speed_change:
  window_min: 5
  min_sog_kn: 2
  max_rot_deg_min: 20
  a_max_kn_min: {tanker: 1.5, cargo: 2.0, passenger: 5.0, high_speed: 8.0, tug: 6.0, fishing: 4.0, other: 4.0}
  threshold_cap_kn: 12

sideslip:
  min_drag_sog_kn: 2
  baseline_sample_sog_kn: 4
  trail_window_min: 5
  min_crab_deg: 20
  clean_crab_deg: 10
  min_duration_min: 15
  max_episode_min: 90
  onset_clean_min: 10
  onset_gap_min: 10
  end_quiet_min: 10
  min_fixes: 5
  min_lateral_offset_m: 500
  max_rot_deg_min: 10
  max_cog_change_deg: 30
  persistent_bias_std_deg: 5
  persistent_bias_min_h: 6

motion_inconsistent:
  window_min: 10
  min_fixes: 5
  speed_error_kn: 3
  direction_error_deg: 30

land:              # CoarseLandConfig, for the bundled map coastline
  sample_step_m: 1000
  min_inland_km: 20
  min_inland_fixes: 3
  land_buffer_m: 20000

interference:      # DefaultInterferenceConfig
  jump_min_m: 1000
  jump_min_kn: 200
  jump_max_gap_h: 12
  speed_factor: 1.5            # plausible: slack + (factor x min(SOG, max) + margin) x dt
  max_sog_kn: 40
  margin_kn: 5
  no_sog_kn: 30
  slack_m: 500
  decide_after_min: 60
  quiet_close_min: 60
  leave_km: 20
  silence_close_h: 6
  max_episode_h: 24
  adopt_fixes: 5
  adopt_span_min: 30
  zone_window_h: 24
  zone_radius_m: 2000
  zone_min_vessels: 3
  zone_inland_vessels: 2
  inland_km: 20

identity:
  simultaneous_radius_km: 50
  simultaneous_window_min: 10
  min_cluster_fixes: 2

suspected_collision:
  pair_window_min: 10
  cpa_max_m: 300          # severity scale only
  hard_cpa_m: 100         # rejection gate
  fix_time_tolerance_s: 60
  min_fixes_per_vessel: 3
  min_pre_sog_kn: 3       # median of last three pre-CPA fixes
  max_track_age_min: 120
  port_exclusion_m: 500
  speed_change_kn: 2
  speed_drop_ratio: 0.70
  speed_drop_window_min: 3
  stop_from_sog_kn: 6
  stop_sog_kn: 2
  course_change_deg: 30
  sideslip_change_deg: 30
  decel_factor: 2.0
  track_end_radius_m: 500
  track_end_min: 30
  port_buffer_km: 1
  max_interpolation_s: 60
  approach_lookback_s: 60       # range closing rate measured over this
  min_approach_closing_kn: 3    # below: controlled alongside approach, suppress
  service_craft_harbour_km: 15  # types 50-55 this close to a harbour: suppress

encounter:
  pair_window_min: 120
  sample_step_s: 30
  max_fix_gap_min: 5
  min_harbour_distance_m: 5000
  close_distance_m: 100
  min_close_min: 15
  max_close_sog_kn: 5           # close phase only
  end_distance_m: 500
  min_end_min: 45
  approach_window_min: 20
  fast_approach_kn: 15          # interdiction: approacher top SOG
  fast_approach_ratio: 1.5      #   and at least this times the other's
  underway_kn: 3                #   the other was under way
  stop_sog_kn: 1                #   and stopped (median while close)
  service_craft_harbour_km: 15

scoring:
  weights:
    teleport: 1.0
    suspected_collision: 1.0
    dark_gap: 0.9
    land: 0.8
    sideslip: 0.75
    motion_inconsistent: 0.7
    speed_change: 0.6
    identity: 0.5
    position_outlier: 0.2
  multi_family_bonus: 0.03
  multi_family_cap: 0.10
```

Every threshold above is a starting point, not a validated constant. Phase 3
calibrates them on a labelled 30-day sample and freezes v1.

## 9. Evaluation and calibration

### 9.1 Labelled set

- 30 days of Baltic data stratified by sub-region, season, and ship type.
- 100–200 events hand-labelled by replaying the track and checking independent
  context: port calls, weather, known spoofing studies, and consistency across
  nearby vessels. Add every available suspected-collision event and an equal
  number of hard negatives (close passes, berthings, tug operations).
- Include the four categories:
  1. true anomaly (confirmed),
  2. data-quality artefact,
  3. normal operation (hard negative),
  4. ambiguous (excluded from precision/recall but kept for review).

### 9.2 Metrics

| Metric | Target |
|---|---|
| Precision at medium+ (excluding suspected collision) | ≥ 0.80 |
| Recall for teleport | ≥ 0.70 |
| Recall for dark gap | ≥ 0.70 |
| Precision for suspected collision at medium+ | ≥ 0.70; review-first and always labelled unconfirmed |
| Collision recall on the labelled event set | Measured, no launch target; events are rare and AIS-incomplete |
| False positives per 1,000 vessel-days | < 5 for sideslip/speed |
| Score calibration | monotonic: higher bins have higher precision |
| Runtime for 24 h | < 10 min |

Report per detector, per ship type, and per sub-region. A detector that is excellent
in the Gulf of Finland and poor in the Danish straits is not ready.

### 9.3 Process

1. Tune on days 1–15, validate on days 16–30. Never tune on the validation split.
2. Freeze a config version; store its hash with every anomaly.
3. Run a backtest over 90 days and compare flag counts per detector.
4. Review the top 50 flags manually; record why each is right or wrong.
5. Publish the precision/recall note in the release PR.
6. Re-evaluate quarterly or when the data source changes.

### 9.4 Regression protection

- Synthetic scenarios in `internal/detector/testdata/scenarios/` for golden
  tests (`go test ./internal/detector/scenario/`); see the step 1 status in
  `docs/plans/detect-rule-tuning.md` for the format and pending markers.
- `ais-scope reevaluate -dry-run -report=json` on a database copy for
  per-code and per-pattern counts against the stored baseline.
- A downsampled "golden day" fixture for end-to-end detector counts.
- A CI job that fails if the flag count for the golden day changes by more than a
  set tolerance without an explicit config version bump.

## 10. Presentation in the UI

The runnable app exposes the detector catalog through `GET /api/v1/detectors`
and renders it in the UI's **Thresholds** tab. Categories that are not yet
evaluated by the current app are labelled "Planned"; the active teleport thresholds are
read from the same config used by the tracker.

### 10.1 List row

```
EXAMPLE  🇫🇮  Cargo · 180 m · MMSI 230000001          score 0.87 · CRITICAL
AIS gap · Teleport · Sideslip                          3 reasons
Last seen 2026-11-13 22:41 UTC · window 24 h
```

- The vessel name is a link to the vessel panel.
- Reason chips are buttons; clicking one zooms/highlights that segment.
- A confidence bar and "data quality" icon sit next to the score.
- The row has a keyboard-accessible expand action for all evidence.

### 10.2 Evidence card

Sections: What happened (summary), Numbers (table), Track (mini-map with observed
solid / projected dashed), Data quality (fix count, sources, accuracy, coverage),
Detector (id, version, config hash), Disclaimer.

Example numbers table for a gap:

| Field | Value |
|---|---|
| Not observed | 3 h 12 min |
| Last fix | 60.169°N, 24.951°E |
| Projected | 60.030°N, 25.710°E |
| Reappeared | 59.720°N, 25.120°E |
| Projection error | 61.2 km |
| Along-track error | 18.4 km |
| Cross-track error | 58.3 km |
| Speed before / after | 13.2 / 9.1 kn |
| Course change | 78° |
| Expected coverage on path | 84% (covered) |

### 10.3 Map highlighting

- Observed segment: solid, normal track color.
- Flagged segment: thicker accent color with a subtle glow.
- Projected segment: dashed, 40% opacity, "projected" label.
- Gap interval: hollow/dotted connector only when "show projected" is on.
- Anomaly marker at the most diagnostic point (jump target, reappearance, max
  sideslip, inland point, collision CPA).
- Suspected collision: both observed tracks are highlighted and the CPA is marked;
  neither track is extrapolated beyond observed fixes.
- Clicking elsewhere in the row clears the highlight.

### 10.4 Language

Use: "flagged for review", "not observed", "projected", "possible", "suspected
collision (unconfirmed)", "consistent with", "anomaly".

Avoid: "illegal", "dark ship", "spoofing vessel", "smuggler", "guilty",
"collision" as a statement of fact, "hit", "struck", "accident", or "confirmed
attack" (unless a human reviewer explicitly confirms and the evidence supports it).

The evidence card always includes: "AIS is self-reported and can be affected by
receiver errors, transponder faults, and radio-frequency interference. This flag is
not a determination of wrongdoing."

## 11. Future detectors (not v1)

| Detector | Idea | Why later |
|---|---|---|
| Route deviation | Learn common routes (density/HMM/map-matching); flag large deviations | Needs route baselines and labels |
| Dark rendezvous | A gap starts/ends near another vessel's track | Requires correlating gaps and tracks |
| Unusual loitering | Stop in an area with no anchorage and no port | Needs good anchorage polygons |
| Draft inconsistency | Draft changes without a port call | Requires reliable static messages |
| Jamming | Simultaneous AIS loss for many vessels in an area | Receiver-side data and area model |
| Identity via RF fingerprint | Carrier frequency offset / RSSI | Needs raw radio data |
| Current-corrected sideslip | Subtract CMEMS currents | Extra dependency; only if false positives justify |
| Fishing behaviour | Loitering/trawling patterns | Digitraffic filters fishing vessels; other sources needed |

## 12. Test scenarios

| Scenario | Expected |
|---|---|
| Straight transit, 12 kn, 2 s fixes | No flags |
| Single 50 km jump then return | `POSITION_OUTLIER` low, not `TELEPORT` |
| Persistent 50 km jump | `TELEPORT` high |
| 4 h gap, straight projection, covered area | No flag (or low) |
| 4 h gap, 60 km off projection, covered | `GAP_PROJECTION_DEVIATION` high |
| 4 h gap, off projection but speed delta ≤ 1.5 kn | No projection deviation |
| 4 h gap implying > 50 kn | `TELEPORT` with gap evidence |
| 4 h gap, 60 km off projection, uncovered | Suppressed / low |
| Gap at berth | Suppressed (`GAP_AT_BERTH`) |
| Cargo 14 → 3 kn in 2 min, positions agree | `SPEED_DROP` medium |
| Cargo SOG spike 12 → 40 → 12 in 10 s | `SPEED_INCONSISTENT_WITH_TRACK` low |
| 30° crab for 20 min at 10 kn | `SIDESLIP` medium/high |
| Constant 12° crab for 8 h | `HEADING_OFFSET_PERSISTENT` low |
| Track crosses 3 km of land | `LAND_CROSSING` high |
| Two clusters 300 km apart, alternating | `MMSI_SIMULTANEOUS_POSITIONS` high |
| Five ships jump to same target in 10 min | `INTERFERENCE_ZONE` (one regional finding) |
| Two cargo ships reach 80 m in open water; one drops 12 → 0 kn in 40 s, other turns 40° | `SUSPECTED_COLLISION` high severity, medium confidence |
| Ferry berths at a terminal with a nearby moored vessel | Suppressed (within 500 m of port) |
| Two vessels pass 150 m apart in a narrow channel, no discontinuity | No flag (CPA > 100 m) |
| Anchored ships sway until their COG differs by 40° | Suppressed (pre-speed median < 3 kn, anchored status) |
| One vessel stops in a lock beside another | Suppressed (within 500 m of port) |
| Suspected collision with only one vessel in coverage | Not detectable; limitation stated, no flag |
| Duplicate/out-of-order fixes | No flags |
| Clock skew + 30 min gap | Gap flagged with low confidence or suppressed |

The scenarios in this table are unit tests in `internal/detector/*_test.go`.
The priority-event and noise-pattern fixtures live in
`internal/detector/testdata/scenarios/*.json`, with expected codes and counts
asserted by `internal/detector/scenario`. See [TESTING.md](TESTING.md).
