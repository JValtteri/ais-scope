# Plan: UI triage, map clarity and mobile layout

Branch: `ui/triage-and-layout`. Investigated 2026-12-11 with headless Chromium
at 1440×900 and 390×844, against the local database.

## Findings

| # | Finding | Evidence |
|---|---|---|
| U1 | **The High priority tab shows 0 although a high-priority finding exists.** `/map/flags` lists one representative per incident. When codes share an incident, the representative is whichever finding sorts first, not the most important one. | YORUNGE incident 4136 contains MOTION_DIRECTION_MISMATCH (high) and MOTION_SPEED_MISMATCH (low). Only the low one is listed, so the vessel sits in "Lower priority". |
| U2 | **Lower priority is an unranked dump.** All 96 flagged vessels sit in one tab; there is no severity ranking or grouping. | Screenshot: "High priority 0 · Lower priority 96". |
| U3 | **Teleport lines clutter the map.** Dozens of long dashed jump lines run from the Gulf of Finland to the spoof sink and dominate the eastern map at default zoom. | Desktop screenshot. Detection branch D1 will reduce how many there are, but drawing one full-length line per jump stays a problem. |
| U4 | **The legend always covers the map.** It takes about 25 % of the desktop map and about 40 % of the phone map. | Both screenshots. |
| U5 | **The mobile layout wastes the screen.** The header is 3 lines of stats. The map is only ~430 px tall. Controls wrap: *Latest* sits on its own row and the tabs wrap. The sidebar is below the fold, under the map and a help paragraph. | 390×844 screenshot. |
| U6 | **The header leads with developer telemetry.** Stored/RAM position counts and DB/RAM bars come first; data freshness, which users need, is buried. | |
| U7 | **The vessel list order is unhelpful.** The top rows are stationary pilot boats, `NAVI TEST` and "Other type" at 0.0 kn. There is no sort control. | Desktop screenshot. |
| U8 | **Playback lacks what the README promises.** There is no speed control and no shareable URL state, and vessels jump between ~21-minute buckets. | README "What the app will do" §2. Interpolation belongs to the perf branch. |

## Plan (in order)

1. **Fix incident priority (U1), client-side only.** Group `item.anomalies`
   by `incident_key`. An incident is high priority if *any* of its anomalies
   is. Show the highest-priority code as its title and list the others as
   secondary chips. Add a case to a headless test (new
   `incident-priority.test.html`), wired into `scripts/test-frontend-alignment.sh`.
2. **Rank and group the lists (U2, U7).** Sort flagged vessels by max
   severity, then recency. Group the lower-priority tab by detector family
   (jumps / gaps / speed / identity) with counts. Add a sort selector to the
   vessel list (last seen, speed, name). Optionally add a "hide stationary
   small craft" filter.
3. **Map clarity (U3).** Draw a jump as a short stub plus an arrowhead
   pointing at the destination, with a marker at the destination. Draw the
   full line only for the selected vessel. Cluster incident markers at low
   zoom.
4. **Collapsible legend (U4).** Add a toggle button, collapsed by default
   under 700 px, with the state saved in `localStorage` like other view
   state.
5. **Mobile layout (U5, U6).** Use a single-row header with title, freshness
   dot and ⓘ, and move the DB/RAM bars and counts into the ⓘ popover. Let the
   map take `calc(100dvh − header − controls)`. Put the sidebar in a bottom
   sheet or tabs (Map / List) under 700 px. Collapse the help text behind
   ⓘ. Keep tabs on one row (scrollable) instead of wrapping.
6. **Playback controls (U8, UI side only).** Add a speed selector (0.5×, 1×,
   2×, 4×) and put `t=` / `mmsi=` / view in the URL hash for shareable
   links. Both go through the clock/loader API from `perf/pi-playback`, so
   implement them after that branch merges, or behind a small adapter.
7. **Check accessibility.** Check the contrast of the dimmed stale markers
   and lower-priority palette, and keyboard focus order in the new legend
   and sheet.
8. Add screenshot checks at 1440×900 and 390×844 to the frontend test script
   (layout assertions: map height ≥ 60 % of the viewport on phones, no
   wrapped tab row).

## Acceptance

- YORUNGE (or a fixture equivalent) appears under High priority.
- On a 390×844 viewport, the map uses ≥ 60 % of the height, the legend is
  collapsed, and no control row wraps.
- At default zoom, jump lines no longer dominate the eastern Gulf of Finland.

## Coordination with the other branches

- This branch must not modify `web/replay-clock.js`, `web/vessel-loader.js`
  or the slider/play handlers in `web/app.js`; `perf/pi-playback` owns them.
- Keep coding against `incident_key` and the existing `items` fields. A
  regional GNSS_SPOOFING incident from `detect/rule-tuning` arrives as a new
  `regional` array; rendering it is a follow-up once both branches merge.
- Avoid changing `internal/api/server.go`. U1 is fixed client-side for
  exactly this reason.
