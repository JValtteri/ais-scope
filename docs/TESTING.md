# Testing Strategy

The request explicitly requires unit tests. This document defines what is tested,
how, and what "green" means. The short version: pure logic gets fast exhaustive
unit tests, detectors get scenario fixtures and property tests, infrastructure gets
real Postgres integration tests, and the replay/triage flows get Playwright E2E.

## 1. Test pyramid

```
                 ┌──────────────────────┐
                 │  E2E (Playwright)    │  few, critical user journeys
                 ├──────────────────────┤
                 │  Contract (OpenAPI)  │
                 ├──────────────────────┤
                 │  Integration (Go + testcontainers) │
                 ├──────────────────────┤
                 │  Frontend unit (Vitest + RTL) │
                 ├──────────────────────┤
                 │  Unit + property (go test + rapid) │  many, fast
                 └──────────────────────┘
```

| Layer | Tool | Runtime target | Runs on |
|---|---|---|---|
| Backend unit | `go test`, `rapid` | < 60 s | every push |
| Detector scenarios | `go test` (YAML fixtures) | < 30 s | every push |
| Frontend unit | Vitest, React Testing Library, MSW | < 60 s | every push |
| Integration | `go test`, testcontainers-go (Timescale + PostGIS + Redis) | < 5 min | every PR |
| Contract | `kin-openapi`, OpenAPI snapshot; optional schemathesis job | < 2 min | every PR |
| E2E | Playwright + axe-core | < 8 min | every PR (seeded DB) |
| Performance | k6, Go benchmarks | nightly | schedule |
| Golden day | `go test` + fixture day | nightly | schedule |

## 1.1 Current frontend validation

The shipped UI has no build step. In addition to `node --check web/app.js` and
`node --check web/renderer.js`, `make test-frontend` runs
`web/renderer-alignment.test.html` in headless Chromium. That test builds small
deterministic scenes and checks, at four view states covering zoom and pan, that
the shoreline pixel, inland-water pixel, vessel sprite pixel, `pick()` result and
pointer-to-view round trip all agree on the same projected point. It also checks
that both canvases are measured from `#map`'s content box rather than its border
box; this is the regression test for land/feature drift and for pointer
coordinates that are off by the map border. The runner also executes
`web/timeline.test.html`, which pins hour-aligned tick selection at desktop and
phone widths, requires a local 0:00 tick for multi-day ranges, hides the date on
today's ticks, verifies screen-space clustering of incident markers, and checks
that motion speed mismatch is routed to the lower-priority tab.

The same page tests track-section classification and painting. Overlapping
incident windows must resolve to one kind (pending evidence outranks reviewed,
teleport outranks gap and generic flags), section runs must reuse the boundary
fix, and a selected track must paint dashed anomalous sections exactly once with
solid normal sections on both sides. The pixel check also verifies that the old
underlying orange/violet dashes are not painted beneath the selected section.

The current release gate checks:

- No uncaught exceptions or console errors after boot and data load.
- Both canvases are sized to the map stage at the device pixel ratio, and both
  contain drawn pixels; the feature canvas has visible vessel colours for each
  active ship type rather than only the fallback colour.
- Wheel zoom keeps the world point under the cursor fixed (drift was ~0.002
  projected units in the measured run); real pointer drags move the view by the
  expected screen delta; a two-finger pinch halves the view width as expected.
- Clicking a vessel, flagged track or incident keeps the zoom and centres the
  clicked object. Clicking a historic track point shows the historical-position
  warning and Prev/Next controls without changing zoom. Empty-map clicks and
  Escape clear the selection.
- Hover picking returns the vessel under the cursor and shows its label; page
  scroll refreshes the cached map rectangle so tooltip coordinates stay correct.
- At 390 × 844 CSS pixels with DPR 2, there is no horizontal page scroll, the
  canvases resize to 664 × 768 device pixels, and full traffic still renders.
- Review decisions, playhead and view survive reload through `localStorage`;
  review state is never written to the database.

The live full-load pass uses the real local Baltic DB rather than a synthetic
fixture. The measured baseline had 254,790 stored positions, roughly 950 vessels
in the default viewport, 96 flagged MMSIs, 231 anomalies and 25,099 flagged
track points after the per-vessel cap. `/map/flags` now simplifies those tracks
outside incident windows, so the same DB sends 5,134 points (see 1.3).

### 1.2 Playback performance regressions

`make test-frontend` also runs these focused headless pages:

- `web/timeline.test.html` pins playback arithmetic, replay-bucket quantisation
  and short-range behaviour.
- `web/vessel-loader.test.html` covers identical-key deduplication, abort on
  supersede, A→B→A races, waiter/apply ordering, `reset()` and error recovery.
- `web/replay-frames.test.html` covers batched playback: the frame grid and
  batch requests, interpolation between frames (course wraparound across
  north, no glide across gaps longer than the threshold, vessels appearing
  and disappearing, newest-first order), frame bracketing, the playback clock
  (`setSpeed`, pause/resume) and the one-at-a-time batch prefetcher.
- `web/geometry-cache.test.html` checks that a 5,000-fix track is projected
  exactly once, that 50 subsequent cache reads return the same object, and that
  those reads take under 50 ms. It is a cache guard, not a full-frame benchmark.

The renderer alignment page additionally checks that a vessel-only scene update
does not clear the basemap, while a pan or replaced static geometry does. This
guards the bitmap cache without depending on wall-clock timing.

On the backend, replay is measured the way the UI plays it: 200 distinct
buckets in sequence, never a warm one. `TestPlaybackDistinctBucketsBudget` in
`internal/traffic` keeps the average under 2 ms per bucket on x86 (about
0.4 ms on its 18,000-fix fixture; the old SQLite snapshot path took ~11 ms)
and asserts that the WAL does not change, so playback never writes. Race
builds relax only the timing to 50 ms. `TestReplayIndexMatchesStore` and
`TestReplayIndexTrimFallsBackToStore` compare the in-memory index with the
SQLite query, before and after the index is trimmed; `TestReplayShowsRAMOnlyTraffic`
covers fixes that never reached disk. `compact_test.go` covers the compact fix
series. In `internal/store`, `TestHistoricalLookupBudgetAndReadOnly` keeps the
read-only fallback query under 20 ms on 5,000 fixes. `make bench` runs the
playback benchmarks; set `AIS_SCOPE_BENCH_DB` to a database file to include
`BenchmarkPlaybackReferenceDB`, which copies the file before opening it.

### 1.3 Performance budgets (Raspberry Pi playback gate)

These are the gate for `docs/plans/perf-pi-playback.md`. Each budget names the
test that enforces it; budgets without one are checked by hand before a
release, on a copy of the reference DB with `serve -poll 0`.

| Budget | Enforced by |
|---|---|
| Distinct replay bucket ≤ 2 ms average on x86 (200 buckets, never warm; 50 ms under `-race`) | `TestPlaybackDistinctBucketsBudget` (`internal/traffic`) |
| No SQLite writes during playback (WAL size unchanged) | `TestPlaybackDistinctBucketsBudget`; `TestHistoricalLookupBudgetAndReadOnly` for the store fallback |
| Read-only historical fallback ≤ 20 ms per lookup on 5,000 fixes | `TestHistoricalLookupBudgetAndReadOnly` (`internal/store`) |
| Zero 429s in batched frames playback: page boot, then a full 200-frame playback in 20-frame batches with metadata lookups and health polls, unpaced, played twice | `TestFramesPlaybackHasNo429` (`internal/api`); on a real server, `scripts/analysis/playback-bench.py --frames` exits non-zero on any 429 |
| `/map/flags` ≤ 8 KB raw JSON per flagged vessel (500-fix track, one finding; unsimplified ≈ 18 KB), with every fix within ±1 h of a finding sent | `TestMapFlagsPayloadBudget`, `TestSimplifyFlagTrackKeepsIncidentWindows` (`internal/api`) |
| `/map/flags?limit=100` on the reference DB ≤ 700 KB raw and ≤ 160 KB gzip (measured 622 KB / 138 KB, was 1,332 KB / 426 KB) | by hand: `curl -s -o /dev/null -w '%{size_download}'`, with and without `Accept-Encoding: gzip` |
| Playback on the Pi 3B+ (armv7) and RSS against the memory budget | by hand, see the plan's Acceptance section |

The Playwright/Vitest stack below remains the longer-term automated target; the
checks above are the automated headless/Go gate used for the no-build frontend.

### 1.3 Layout checks

`web/layout.test.html` (also run by `make test-frontend`) loads the real
`index.html` in a 1440×900 and a 390×844 iframe with the API stubbed by a
deterministic fixture (1,000 vessels, 60 high- and 40 lower-priority tracks),
so it needs no backend or database. At both sizes it asserts that the page has
no horizontal scroll, the sidebar tab row and the header each stay on one row,
and the map uses at least 60 % of the viewport height; on the phone size only
the part above the peeking bottom sheet counts. On desktop it also checks that
the sidebar sits beside the map.

## 2. Backend unit tests

### 2.1 What must be pure and tested

- AIS decoding (if a raw NMEA source is added): pure-Go NMEA parser, multipart
  messages, bad checksums, 6-bit ASCII, message types 1/2/3/5/18/19/24/27.
- Geodesy: haversine, bearing, destination, `Wrap180`, local along/cross-track.
- Cleaning: sentinels, placeholder MMSI, base stations, AtoN, duplicates,
  out-of-order, date resolution, clock-skew flags.
- Identity: MID lookup, IMO checksum, static hash, identity epochs.
- Segmentation: gap splits, port stays, identity changes, segment statistics.
- Scoring: noisy-OR, weights, multi-family bonus, caps, mutual exclusion.
- Every detector: positive, negative, boundary, and known false-positive traps.
- The suspected-collision pair stage: CPA, kinematic triggers, port suppression,
  and anti-double-counting with speed-change detectors.
- Query/filter parsing: bbox, time ranges, detector lists, cursor encoding.
- Time formatting and URL serialization (shared with frontend via fixtures).

### 2.2 Test data builders

Use small, explicit builders so tests read like the scenario:

```go
// backend/internal/detectors/builders_test.go
package detectors_test

import (
    "testing"
    "time"

    "ais-scope/internal/core"
)

var t0 = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

type fixOpt func(*core.Fix)

func fix(offsetS float64, lat, lon float64, opts ...fixOpt) core.Fix {
    f := core.Fix{
        MMSI:       230000001,
        EventTS:    t0.Add(time.Duration(offsetS * float64(time.Second))),
        ReceivedAt: t0.Add(time.Duration((offsetS + 1) * float64(time.Second))),
        Pos:        core.LatLon{Lat: lat, Lon: lon},
        SOGKn:      10,
        COG:        90,
        Heading:    core.Ptr(90.0),
        PosAccuracy: true,
        MsgType:    1,
        Source:     "test",
    }
    for _, opt := range opts {
        opt(&f)
    }
    return f
}

func withMMSI(v int64) fixOpt  { return func(f *core.Fix) { f.MMSI = v } }
func withSOG(v float64) fixOpt { return func(f *core.Fix) { f.SOGKn = v } }
func withCOG(v float64) fixOpt { return func(f *core.Fix) { f.COG = v } }
func withHDG(v float64) fixOpt { return func(f *core.Fix) { f.Heading = core.Ptr(v) } }

func track(fixes ...core.Fix) core.Track {
    return core.Track{MMSI: fixes[0].MMSI, Fixes: fixes}
}
```

### 2.3 Example: teleport detector

```go
// backend/internal/detectors/teleport_test.go
func TestImplausibleJumpIsFlagged(t *testing.T) {
    cfg := loadTestConfig(t).Teleport
    tr := track(
        fix(0, 59.000, 24.000, withSOG(12), withCOG(90)),
        fix(10, 59.000, 24.500, withSOG(12), withCOG(90)), // ~28 km in 10 s
    )

    dets := detectors.NewTeleport(cfg).Evaluate(detectors.BuildContext(tr))

    require.Len(t, dets, 1)
    d := dets[0]
    require.Equal(t, "TELEPORT", d.Code)
    require.Greater(t, d.Evidence["implied_speed_kn"].(float64), 5000.0)
    require.False(t, d.Evidence["next_fix_confirms"].(bool))
    require.GreaterOrEqual(t, d.Severity, 0.8)
}

func TestSingleBadFixThenReturnIsLowSeverity(t *testing.T) {
    cfg := loadTestConfig(t).Teleport
    tr := track(
        fix(0, 59.000, 24.000),
        fix(10, 59.000, 24.500), // outlier
        fix(20, 59.000, 24.001), // back home
    )

    dets := detectors.NewTeleport(cfg).Evaluate(detectors.BuildContext(tr))

    require.Len(t, dets, 1)
    require.Equal(t, "POSITION_OUTLIER", dets[0].Code)
    require.LessOrEqual(t, dets[0].Severity, 0.35)
}

func TestNormalTransitIsNotFlagged(t *testing.T) {
    cfg := loadTestConfig(t).Teleport
    tr := track(
        fix(0, 59.000, 24.000, withSOG(12), withCOG(90)),
        fix(60, 59.000, 24.0064, withSOG(12), withCOG(90)), // ~12 kn
    )

    require.Empty(t, detectors.NewTeleport(cfg).Evaluate(detectors.BuildContext(tr)))
}

func TestAxisAlignedJumpIsDowngraded(t *testing.T) {
    cfg := loadTestConfig(t).Teleport
    tr := track(
        fix(0, 59.000, 24.000),
        fix(10, 59.000, 27.000), // pure east jump
    )

    dets := detectors.NewTeleport(cfg).Evaluate(detectors.BuildContext(tr))

    require.Len(t, dets, 1)
    require.Equal(t, "POSITION_OUTLIER", dets[0].Code)
    require.True(t, dets[0].Evidence["axis_aligned"].(bool))
}
```

### 2.4 Example: dark gap

```go
func TestGapOffProjectionIsFlagged(t *testing.T) {
    cfg := loadTestConfig(t).DarkGap
    var fixes []core.Fix
    for s := 0; s < 3600; s += 60 {
        lon := 20.0 + float64(s)*13/3600/60/math.Cos(59*math.Pi/180)
        fixes = append(fixes, fix(float64(s), 59.0, lon, withSOG(13), withCOG(90)))
    }
    // Silent for 4 h, then reappears ~60 km north of the projection.
    fixes = append(fixes, fix(3540+4*3600, 59.54, 20.2, withSOG(9), withCOG(0)))

    dets := detectors.NewDarkGap(cfg).Evaluate(
        detectors.BuildContext(track(fixes...), detectors.Covered),
    )

    require.Len(t, dets, 1)
    require.Equal(t, "GAP_PROJECTION_DEVIATION", dets[0].Code)
    require.InDelta(t, 4*3600, dets[0].Evidence["gap_s"].(float64), 120)
    require.Greater(t, dets[0].Evidence["projection_error_km"].(float64), 20.0)
}

func TestGapInUncoveredAreaIsSuppressed(t *testing.T) {
    cfg := loadTestConfig(t).DarkGap
    tr := track(
        fix(0, 59.0, 20.0, withSOG(12), withCOG(90)),
        fix(4*3600, 59.0, 20.5, withSOG(12), withCOG(90)),
    )

    dets := detectors.NewDarkGap(cfg).Evaluate(
        detectors.BuildContext(tr, detectors.Uncovered),
    )

    for _, d := range dets {
        require.LessOrEqual(t, d.Severity, 0.3)
    }
}
```

### 2.5 Example: sideslip

```go
func TestSustainedCrabAngleIsFlagged(t *testing.T) {
    cfg := loadTestConfig(t).Sideslip
    var fixes []core.Fix
    for s := 0; s < 20*60; s += 30 {
        fixes = append(fixes, fix(float64(s), 59.0, 20.0+float64(s)/3600*0.005,
            withSOG(10), withCOG(128), withHDG(90)))
    }

    dets := detectors.NewSideslip(cfg).Evaluate(detectors.BuildContext(track(fixes...)))

    require.Len(t, dets, 1)
    require.Equal(t, "SIDESLIP", dets[0].Code)
    require.InDelta(t, 38, dets[0].Evidence["median_crab_deg"].(float64), 1)
}

func TestConstantSmallBiasIsSensorNoticeOnly(t *testing.T) {
    cfg := loadTestConfig(t).Sideslip
    var fixes []core.Fix
    for s := 0; s < 8*3600; s += 60 {
        fixes = append(fixes, fix(float64(s), 59.0, 20.0+float64(s)/3600*0.005,
            withSOG(10), withCOG(102), withHDG(90)))
    }

    dets := detectors.NewSideslip(cfg).Evaluate(detectors.BuildContext(track(fixes...)))

    require.Len(t, dets, 1)
    require.Equal(t, "HEADING_OFFSET_PERSISTENT", dets[0].Code)
    require.Less(t, dets[0].Severity, 0.5)
}

func TestTurnIsNotSideslip(t *testing.T) {
    cfg := loadTestConfig(t).Sideslip
    var fixes []core.Fix
    for s := 0; s < 3*60; s += 30 {
        fixes = append(fixes, fix(float64(s), 59.0, 20.0+float64(s)/3600*0.002,
            withSOG(10), withCOG(90+float64(s)/60), withHDG(90)))
    }

    require.Empty(t, detectors.NewSideslip(cfg).Evaluate(detectors.BuildContext(track(fixes...))))
}
```

### 2.6 Example: suspected collision

Unit tests must cover both the positive pair and the benign look-alikes:
close passing, berthing, a lock, a tug operation, one vessel without AIS, and a
single position glitch that creates a false close approach.

```go
func TestSuspectedCollisionPair(t *testing.T) {
    cfg := loadTestConfig(t).SuspectedCollision
    a := track(
        fix(0, 59.0000, 20.0000, withMMSI(230000001), withSOG(12), withCOG(90)),
        fix(60, 59.0000, 20.0065, withMMSI(230000001), withSOG(12), withCOG(90)),
        fix(120, 59.0000, 20.0066, withMMSI(230000001), withSOG(1), withCOG(90)),
    )
    b := track(
        fix(0, 59.0008, 20.0128, withMMSI(230000002), withSOG(11), withCOG(250)),
        fix(60, 59.0008, 20.0068, withMMSI(230000002), withSOG(9), withCOG(250)),
        fix(120, 59.0008, 20.0025, withMMSI(230000002), withSOG(8), withCOG(300)),
    )

    dets := detectors.NewSuspectedCollision(cfg).EvaluatePair(
        a, b, detectors.Covered, detectors.NoPort,
    )

    require.Len(t, dets, 1)
    d := dets[0]
    require.Equal(t, "SUSPECTED_COLLISION", d.Code)
    require.Equal(t, int64(230000002), d.RelatedMMSI)
    require.GreaterOrEqual(t, d.Severity, 0.60)
    require.LessOrEqual(t, d.Confidence, 0.90)
    require.Contains(t, d.Evidence, "cpa_m")
    require.Contains(t, d.Evidence, "both_tracks")
}

func TestPortBerthIsSuppressed(t *testing.T) {
    cfg := loadTestConfig(t).SuspectedCollision
    a, b := closePairTracks(t) // helper builds a 60 m approach at a berth

    dets := detectors.NewSuspectedCollision(cfg).EvaluatePair(
        a, b, detectors.Covered, detectors.InPort,
    )

    require.Empty(t, dets)
}

func TestClosePassWithoutKinematicsIsNotFlagged(t *testing.T) {
    cfg := loadTestConfig(t).SuspectedCollision
    a, b := parallelPassTracks(t, 150) // 150 m CPA, both keep 10 kn

    dets := detectors.NewSuspectedCollision(cfg).EvaluatePair(
        a, b, detectors.Covered, detectors.NoPort,
    )

    require.Empty(t, dets)
}
```

The collision detector must also assert that it does not double-count the same
event through `speed_change` or `motion_inconsistent`; that is a scoring-layer test,
not a per-detector snapshot.

### 2.7 Property-based tests

`pgregory.net/rapid` is used for invariants, not for reproducing exact thresholds:

```go
// backend/internal/detectors/invariants_test.go
func TestTeleportNeverFiresOnPhysicallyPossibleTrack(t *testing.T) {
    cfg := loadTestConfig(t).Teleport
    rapid.Check(t, func(t *rapid.T) {
        multipliers := rapid.SliceOfN(
            rapid.Float64Range(-1, 1), 5, 200,
        ).Draw(t, "multipliers")
        tr := makeRandomTrack(t, multipliers, 20, 1)
        require.Empty(t, detectors.NewTeleport(cfg).Evaluate(detectors.BuildContext(tr)))
    })
}

func TestWrap180IsCanonical(t *testing.T) {
    rapid.Check(t, func(t *rapid.T) {
        a := rapid.Float64Range(-1e6, 1e6).Draw(t, "angle")
        w := core.Wrap180(a)
        require.GreaterOrEqual(t, w, -180.0)
        require.Less(t, w, 180.0)
        require.InDelta(t, w, core.Wrap180(a+360), 1e-9)
        require.InDelta(t, w, core.Wrap180(a-360), 1e-9)
    })
}

func TestHaversineIdentity(t *testing.T) {
    rapid.Check(t, func(t *rapid.T) {
        p := core.LatLon{
            Lat: rapid.Float64Range(-90, 90).Draw(t, "lat"),
            Lon: rapid.Float64Range(-180, 180).Draw(t, "lon"),
        }
        require.InDelta(t, 0, core.HaversineM(p, p), 1e-6)
    })
}

func TestDetectorIsTimeShiftInvariant(t *testing.T) {
    cfg := loadTestConfig(t).Teleport
    rapid.Check(t, func(t *rapid.T) {
        fixes := drawFixes(t, 2, 20)
        a := detectors.NewTeleport(cfg).Evaluate(detectors.BuildContext(track(fixes...)))
        shifted := make([]core.Fix, len(fixes))
        for i, f := range fixes {
            f.EventTS = f.EventTS.Add(37 * time.Hour)
            f.ReceivedAt = f.ReceivedAt.Add(37 * time.Hour)
            shifted[i] = f
        }
        b := detectors.NewTeleport(cfg).Evaluate(detectors.BuildContext(track(shifted...)))
        require.Equal(t, codes(a), codes(b))
    })
}
```

Also test:

- Shuffling input fixes then sorting yields identical detections.
- Splitting a track at a gap and evaluating segments separately yields the same
  per-segment detections.
- Changing only `received_at` does not change track-based detections.
- `severity`, `confidence`, and `score` always stay within `[0, 1]`.
- A collision pair is symmetric: evaluating `(a,b)` and `(b,a)` yields the same CPA
  and severity, and storage always keeps the lower MMSI as primary.

### 2.8 Scenario fixtures

Each detector has YAML scenarios consumed by a table-driven test. The schema:

```yaml
# data/scenarios/teleport_basic.yaml
id: teleport_basic
description: Cargo ship jumps 47 km in 10 s and stays there
vessel: {mmsi: 230000001, ship_type: 70, length_m: 180}
coverage: covered
track:
  - {t: 0,    lat: 60.000, lon: 24.000, sog: 12, cog: 90, hdg: 90}
  - {t: 600,  lat: 60.000, lon: 24.300, sog: 12, cog: 90, hdg: 90}
  - {t: 610,  lat: 60.300, lon: 24.900, sog: 12, cog: 35, hdg: 35}
expect:
  - detector: teleport
    code: TELEPORT
    min_severity: 0.8
    max_severity: 1.0
```

A collision scenario adds a second track and the context flags:

```yaml
# data/scenarios/suspected_collision_open_water.yaml
id: suspected_collision_open_water
description: Two cargo ships converge to 80 m; one stops abruptly
coverage: covered
context: {port: false, anchorage: false}
track:
  - {mmsi: 230000001, t: 0, lat: 59.0000, lon: 20.0000, sog: 12, cog: 90, hdg: 90}
  - {mmsi: 230000001, t: 60, lat: 59.0000, lon: 20.0065, sog: 12, cog: 90, hdg: 90}
  - {mmsi: 230000001, t: 120, lat: 59.0000, lon: 20.0066, sog: 1, cog: 90, hdg: 90}
  - {mmsi: 230000002, t: 0, lat: 59.0008, lon: 20.0128, sog: 11, cog: 250, hdg: 250}
  - {mmsi: 230000002, t: 60, lat: 59.0008, lon: 20.0068, sog: 9, cog: 250, hdg: 250}
  - {mmsi: 230000002, t: 120, lat: 59.0008, lon: 20.0025, sog: 8, cog: 300, hdg: 300}
expect:
  - detector: suspected_collision
    code: SUSPECTED_COLLISION
    min_severity: 0.6
    max_severity: 1.0
    max_confidence: 0.9
```

```go
func TestScenarios(t *testing.T) {
    for _, sc := range loadScenarios(t, "../../data/scenarios") {
        sc := sc
        t.Run(sc.ID, func(t *testing.T) {
            dets := runDetectors(t, sc)
            assertMatches(t, dets, sc.Expect)
        })
    }
}
```

`assertMatches` checks detector id, code, severity/confidence ranges, and required
evidence keys. It also asserts that no *unexpected* high-severity detection appears,
which catches over-firing.

### 2.9 Scoring tests

```go
func TestNoisyORIsMonotonic(t *testing.T) {
    require.Greater(t,
        score([]detection{d(0.5, 0.8), d(0.6, 0.8)}),
        score([]detection{d(0.5, 0.8)}),
    )
}

func TestSideslipAndMotionInconsistentDoNotDoubleCount(t *testing.T) {
    both := score([]detection{sideslip(0.7), motion(0.7)})
    stronger := score([]detection{sideslip(0.7)})
    require.InDelta(t, stronger, both, 0.12)
}

func TestCollisionSubsumesOverlappingKinematics(t *testing.T) {
    got := score([]detection{collision(0.8), speedChange(0.6), motion(0.6)})
    want := score([]detection{collision(0.8)})
    require.InDelta(t, want, got, 1e-9)
}

func TestScoreIsCapped(t *testing.T) {
    many := make([]detection, 20)
    for i := range many {
        many[i] = d(1.0, 1.0)
    }
    require.LessOrEqual(t, score(many), 0.99)
}
```

## 3. Frontend unit tests

### 3.1 Playback clock

The clock is the most bug-prone client logic. Test it as a pure state machine with a
fake clock:

```ts
// frontend/src/features/playback/clock.test.ts
import { createPlaybackClock } from "./clock";

it("advances at the selected speed", () => {
  const c = createPlaybackClock({ start: 1_000_000, speed: 60 });
  c.tick(2_000);           // +2 s wall time
  expect(c.now()).toBe(1_000_000 + 120_000);
});

it("pauses without drift", () => {
  const c = createPlaybackClock({ start: 1_000_000, speed: 60 });
  c.play(); c.tick(1_000); c.pause(); c.tick(10_000);
  expect(c.now()).toBe(1_060_000);
});

it("clamps at the range end and reports ended", () => {
  const c = createPlaybackClock({ start: 0, end: 10_000, speed: 10 });
  c.tick(2_000);
  expect(c.now()).toBe(10_000);
  expect(c.ended()).toBe(true);
});

it("seeks inside the buffer without fetching", () => {
  const c = createPlaybackClock({ start: 0, end: 100_000, speed: 1 });
  expect(c.seek(50_000).needsFetch).toBe(false);
});

it("does not fabricate positions across a gap", () => {
  const points = interpolateVisible([
    { t: 0, lat: 60, lon: 24 },
    { t: 6 * 3600_000, lat: 60.5, lon: 25 },
  ]);
  expect(points).toHaveLength(1);   // hold last observed, no synthetic bridge
});
```

### 3.2 URL state

- Round-trip: parse → serialize → parse is stable.
- Unknown params are ignored; invalid numbers fall back to defaults.
- Legacy filter names migrate or are dropped without crashing.
- Time ranges clamp to the available archive.
- Selected MMSI survives reload.
- Very long URLs are pruned to the canonical set.

### 3.3 Filters and table

- Detector multi-select serializes as a comma list, sorted and deduplicated.
- Bbox is rounded to 4 decimals to keep URLs stable.
- Filter changes reset the cursor.
- Empty results show the correct empty state.
- Reason chips render in severity order and cap at three with "+N".
- The collision chip reads "Suspected collision (unconfirmed)" and never implies
  contact in its tooltip.
- Keyboard navigation works through rows and chips.
- No color-only severity (assert text/icon presence).

### 3.4 Components

React Testing Library + MSW for API mocks:

- Vessel panel renders identity, missing-field placeholders, photo attribution, and
  fallback silhouette.
- Evidence card renders all numbers and the disclaimer.
- A collision evidence card shows both vessels, CPA, and the unconfirmed label.
- Stale vessel shows an age label.
- Error boundary catches a failed track request and offers retry.
- Timeline is reachable by keyboard and announces the playhead time.

## 4. Integration tests

Real services via testcontainers-go, behind the `integration` build tag:

```go
//go:build integration

package integration

import (
    "context"
    "testing"

    "github.com/stretchr/testify/require"
    "github.com/testcontainers/testcontainers-go"
    "github.com/testcontainers/testcontainers-go/modules/postgres"
    "github.com/testcontainers/testcontainers-go/wait"

    "ais-scope/internal/store/migrate"
)

func TestMigrationsAndMerge(t *testing.T) {
    ctx := context.Background()
    pg, err := postgres.Run(ctx, "timescale/timescaledb-ha:pg17",
        postgres.WithDatabase("ais"),
        postgres.WithUsername("ais"),
        postgres.WithPassword("ais"),
        testcontainers.WithWaitStrategy(
            wait.ForLog("database system is ready to accept connections").
                WithOccurrence(2),
        ),
    )
    require.NoError(t, err)
    t.Cleanup(func() { _ = pg.Terminate(ctx) })

    dsn, err := pg.ConnectionString(ctx, "sslmode=disable")
    require.NoError(t, err)
    require.NoError(t, migrate.Up(dsn))

    // COPY a fixture twice, then assert the merge is idempotent.
}
```

Cases:

- Migrations apply from scratch and from the previous release.
- `COPY` + merge dedupes `(mmsi, event_ts)` and keeps the best fix.
- Ingest of a fixture batch is idempotent (run twice → same row count).
- Backfill of one DMA day produces the expected counts and a manifest.
- `track_1min` / `track_15min` produce the expected buckets and do not bridge gaps.
- `/tracks` respects bbox, time, resolution, max points, and returns `resolution_s`.
- `/anomalies` filters, grouping, cursor pagination, and sorting are correct.
- A `SUSPECTED_COLLISION` event is returned for both `mmsi` and `related_mmsi`
  with the same anomaly `id`, without creating a duplicate row.
- `/vessels/{mmsi}` joins static history and gaps correctly.
- Feedback endpoint is rate-limited and validates reason codes.
- Detector batch is idempotent and records `job_run`.
- Retention/compression jobs keep the expected rows.
- Timezone tests: UTC storage, DST boundaries, leap day.

Run with `go test -tags=integration ./test/integration/...`; unit CI does not need
Docker.

## 5. Contract tests

- Commit `openapi.json` as the source of truth and generate Go server types with
  `oapi-codegen`; CI fails if regenerated code or the schema snapshot changes
  without a deliberate update.
- Validate representative responses against the schema with `kin-openapi`.
- Optionally run `schemathesis` as an external fuzzing job; it is a CLI, not a
  backend dependency.
- Snapshot tests for representative JSON responses (track, anomaly list, vessel).
- Fuzz filter values: huge bbox, inverted time range, unknown detector, negative
  length, malformed cursor, 10k-char search string.
- Enforce limits: 7-day raw track cap, 50k points, 100 items/page.
- Problem-details error shape is consistent.
- Collision responses include `related_mmsi`, both track geometries, and the
  unconfirmed label.

## 6. End-to-end tests

Playwright against a seeded database with a deterministic fixture day.

### 6.1 Replay

```ts
test("replay moves vessels and preserves time in the URL", async ({ page }) => {
  await page.goto("/?t=2026-03-01T12:00:00Z&range=6h&speed=60");
  await expect(page.getByTestId("vessel-count")).not.toHaveText("0");

  const before = await vesselScreenPosition(page, "230000001");
  await page.getByRole("button", { name: "Play" }).click();
  await page.waitForTimeout(1500);
  await page.getByRole("button", { name: "Pause" }).click();

  const after = await vesselScreenPosition(page, "230000001");
  expect(after).not.toEqual(before);
  await expect(page).toHaveURL(/t=2026-03-01T12%3A/);
});
```

### 6.2 Triage flow

```ts
test("filter, select a reason, see evidence", async ({ page }) => {
  await page.goto("/anomalies?from=2026-03-01&to=2026-03-02&min_severity=medium");
  await expect(page.getByRole("row")).toHaveCountGreaterThan(1);

  await page.getByRole("button", { name: /AIS gap/ }).first().click();
  await expect(page.getByTestId("evidence-card")).toContainText("Projection error");
  await expect(page.getByTestId("evidence-card")).toContainText("not a determination");
  await expect(page.getByTestId("highlighted-segment")).toBeVisible();
});
```

### 6.3 Collision flow

```ts
test("suspected collision shows both tracks and stays unconfirmed", async ({ page }) => {
  await page.goto("/anomalies?detectors=suspected_collision&min_severity=medium");

  await page.getByRole("button", { name: /Suspected collision/ }).first().click();
  await expect(page.getByTestId("evidence-card")).toContainText("unconfirmed");
  await expect(page.getByTestId("evidence-card")).toContainText("CPA");
  await expect(page.getByTestId("collision-pair")).toBeVisible();
});
```

### 6.4 Other critical journeys

- Open live map → click vessel → panel shows identity and photo/fallback.
- Change filter → URL updates → reload reproduces the same list.
- Confirm/dismiss a flag → status persists and row disappears from "new".
- Export CSV → download contains the filtered rows.
- Share link at a playhead → new context opens the same time and vessel.
- Empty state → widen range → results appear.
- Keyboard-only: tab to map controls, table, chips; activate with Enter.
- Mobile viewport: map and list usable at 390 px width.
- Reduced motion: no trail animation; positions still update.

Run `@axe-core/playwright` on the map, vessel, and anomalies routes; fail on serious
or critical violations.

## 7. Performance and load tests

### 7.1 API (k6)

- Steady state: 50 virtual users, 10 min.
- Scenarios: live viewport, 24 h track, anomaly list, vessel detail.
- Thresholds: p95 < 300 ms, p99 < 800 ms, error rate < 1%.
- Large bbox/long range returns a 4xx or a downsampled response, never a timeout.
- WS: 100 concurrent clients, 1k vessels, frames < 100 KB, no unbounded queue.

### 7.2 Frontend

- Lighthouse on the map route: performance ≥ 80 desktop, LCP < 2.5 s.
- Playback benchmark: 1,000 vessels × 60 points, ≥ 30 fps for 60 s.
- Memory: no growth > 10% over a 10-minute replay.
- Bundle budget: initial JS < 350 KB gzip (map library excluded from the critical
  path or lazy-loaded).

### 7.3 Detectors

- Go benchmarks on 1M fixes: full detector pass < 10 s on one core at the target
  VPS (≈ 5 µs/fix); the 24 h batch budget in
  [ARCHITECTURE.md](ARCHITECTURE.md) §9.1 allows for DB I/O and evidence assembly.
- `go test -bench=. -benchmem` records allocations; no per-fix heap growth in the
  hot loop.
- Worker memory < 2 GB per concurrent job; collision pair scan is bucketed, not
  all-pairs.
- Backfill 1 day DMA < 30 min including load.

## 8. Golden-day regression

A downsampled, license-cleared day (or a synthetic equivalent) is loaded in CI/nightly:

- Run all detectors with the frozen config.
- Assert per-detector flag counts within ±10% of the committed snapshot.
- Assert API response snapshots for representative vessels/windows.
- Assert coverage mask statistics.
- A change beyond tolerance requires a config version bump and a note in the PR.

This catches accidental threshold or cleaning regressions that unit tests miss.

## 9. CI pipeline

```yaml
jobs:
  lint:
    steps:
      - gofmt -l .
      - go vet ./...
      - staticcheck ./...
      - golangci-lint run
      - eslint + tsc --noEmit
  unit:
    steps:
      - go test -race -coverprofile=coverage.out ./...
      - go tool cover -func=coverage.out
      - vitest run --coverage
  integration:
    services: [timescaledb, redis]
    steps:
      - go test -tags=integration ./test/integration/...
  contract:
    steps:
      - go generate ./...
      - git diff --exit-code -- '*.gen.go' openapi.json
      - go test ./test/contract/...
  e2e:
    steps:
      - seed fixture DB
      - playwright test
      - axe checks
  build:
    steps:
      - docker build backend + frontend
      - trivy scan
```

Coverage gates:

| Scope | Minimum |
|---|---|
| `internal/core` | 90% lines |
| `internal/detectors` | 90% lines, all branches for thresholds |
| Backend overall | 75% |
| Frontend logic (`lib`, stores, reducers) | 80% |
| Frontend overall | 60% (UI-heavy) |

Coverage is a floor, not a goal. A detector with 95% coverage but no scenario fixture
is not considered tested. `go test -race` is mandatory for the worker and API
packages because collision pairing and WS fan-out use concurrency.

## 10. Manual QA checklist (release)

- [ ] Live map loads in a fresh browser; attribution visible.
- [ ] Replay a 24 h window at 1×, 60×, 3600×; pause/seek/loop behave.
- [ ] Cross a DST boundary and a midnight boundary; timestamps stay correct.
- [ ] Select a vessel with no photo; fallback and attribution render.
- [ ] Open a flag with a gap; evidence numbers match the track.
- [ ] Toggle "show projected"; dashed line appears only for gaps.
- [ ] Open a suspected collision; both tracks and the "unconfirmed" label render.
- [ ] Filter by each detector; counts change and are announced.
- [ ] Confirm and dismiss; status persists after reload.
- [ ] Export; CSV opens with the expected columns.
- [ ] Share link in a private window; state reproduces.
- [ ] Slow network (throttle 3G); buffering indicator appears, clock does not jump.
- [ ] Keyboard-only pass; focus is visible; no traps.
- [ ] Screen reader: map description, table headers, chip labels.
- [ ] 390 px viewport; no horizontal scroll on main flows.
- [ ] Empty/error/404 states; retry works.
- [ ] Health and metrics endpoints respond; a stopped source triggers an alert.

## 11. Test data management

- **License-clean fixtures only.** Small synthetic tracks are preferred for
  detectors; real tracks are used only where their license allows redistribution.
- **No secrets or PII** in fixtures. MMSIs are public, but avoid real crew names
  (AIS does not carry them) and precise sensitive locations if requested.
- **Stable IDs and times.** Fixtures use a fixed base time (`2026-03-01T12:00:00Z`)
  so snapshots are deterministic.
- **Size limits.** Keep the repo fixture set < 20 MB; larger datasets are downloaded
  by a script and cached outside git.
- **Provenance.** Each fixture directory has a `README` with source, license,
  capture date, and any downsampling applied.

## 12. Definition of test-done

A feature is test-done when:

- Its logic has unit tests, including boundary and failure cases.
- A detector has at least one positive and one negative YAML scenario, plus a
  false-positive trap case.
- The collision detector has a positive pair, a port/berth negative, a close-pass
  negative, and a symmetry test.
- DB/API changes have an integration test and a contract/snapshot update.
- User-visible flows have an E2E path or a documented manual check.
- Performance budget is measured if the path is on a hot route.
- The golden-day snapshot is updated deliberately (or unchanged).
- CI is green; no skipped tests without a linked issue.
