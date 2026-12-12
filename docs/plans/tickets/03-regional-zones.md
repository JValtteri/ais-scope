# 03 — Regional interference zones in `/map/flags` and the UI (REMAINING 1a)

**Status: done** — `/map/flags` now has a `regional` array (MMSI-0 `INTERFERENCE_ZONE` moved out of `items`); the map draws a zone circle with count and UTC span and hides the jump rings and stubs stacked on it.

- Add a top-level `regional` array to `/api/v1/map/flags` holding the MMSI-0
  `INTERFERENCE_ZONE` findings: centre, radius, vessel count, start and end.
  Leave `items` unchanged. The findings are already stored.
- UI: draw a zone circle with its count and time span. Replace the ~70 jump
  stubs stacked on the sink position.
- Tests: an API test for the new array, and a frontend test for rendering.
