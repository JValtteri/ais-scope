# 03 — Regional interference zones in `/map/flags` and the UI (REMAINING 1a)

- Add a top-level `regional` array to `/api/v1/map/flags` holding the MMSI-0
  `INTERFERENCE_ZONE` findings: centre, radius, vessel count, start and end.
  Leave `items` unchanged. The findings are already stored.
- UI: draw a zone circle with its count and time span. Replace the ~70 jump
  stubs stacked on the sink position.
- Tests: an API test for the new array, and a frontend test for rendering.
