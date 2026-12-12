# 06 — Coverage mask generator (step 5 prerequisite)

**Status: done** — `scripts/analysis/coverage-mask.py` writes `web/data/coverage.geojson` (1,242 cells); `detector.LoadCoverageMaskFile` + `CoverageMask.Covered`/`Func` in `internal/detector/coverage.go`; regeneration documented in `docs/DATA_SOURCES.md` §10.

- Write a script under `scripts/analysis/` that builds a receiver-coverage
  mask from the observed fixes in a DB copy: grid cells with sustained
  reception, smoothed, written out as GeoJSON.
- Commit both the script and `web/data/coverage.geojson`, and document how
  to regenerate it.
- Add a Go loader with a lookup like `landraster.go`, plus a test.
