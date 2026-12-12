# 09 — Pi latency: `/map/flags` and replay frames

**Status: done** — flags 207→47 ms and frames 68→6 ms (delta) on x86, about 70 ms per batch estimated on the Pi; see perf-pi-playback.md "Ticket 09 notes" (branch ticket/09).

Measured 2026-12-12; see the table in README.md.
- `/map/flags` takes 4.4 s of server time and 1.26 MB on the Pi, and is
  rebuilt every time the data version changes. Consider building it
  incrementally per MMSI, simplifying tracks server-side, or splitting
  tracks out into a lazy per-vessel fetch. Ticket 02 also shrinks it.
- `/replay/frames` takes 771 ms per 20-frame batch against a 150 ms p95
  target. Profile on x86 with `-cpuprofile` and scale by about 12×. Delta
  encoding (about 35 % of entries repeat) and serving the newest frame from
  the replay index (REMAINING UI/perf leftovers) are the known levers.
- The persist queue is not counted in RAM accounting, and the size
  constants overestimate on 32-bit ARM.
