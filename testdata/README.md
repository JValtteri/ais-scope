# Test fixtures

| File | Source | Captured | Contents |
|---|---|---|---|
| `digitraffic_locations.json` | Digitraffic `/api/ais/v1/locations` | 2026-11-19T17:14:51Z | 30 moving-vessel position features from the live snapshot |
| `digitraffic_vessels.json` | Digitraffic `/api/ais/v1/vessels` | 2026-11-19 | First 40 metadata rows from the live snapshot |

Source: Fintraffic / Digitraffic. License: CC BY 4.0. Attribution:
**AIS data: Fintraffic / Digitraffic, CC BY 4.0**.

These are small, real recorded samples used for offline tests and demos. No raw
AIS payloads are stored. The files contain no credentials and are under the
project's 5 MB fixture budget. The REST endpoint returns only the latest fix
per MMSI, so a single fixture is a snapshot, not a track.

Synthetic fixes used by detector unit tests are built in Go with fixed clocks;
they are not presented as observed AIS data in the UI.
