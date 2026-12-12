# 05 — Step 6 docs and dry-run diff (REMAINING 1b, 1e). After 03 and 04.

**Status: done** — §5.1a and catalog entry `interference` written, report `isJump` counts episodes, dry-run diff recorded in the plan (all sink collisions gone, long jumps partly collapsed), and a per-fix episode re-report bug fixed.

- `docs/ANOMALY_DETECTION.md`: sections and catalog entries for
  `INTERFERENCE_ZONE` and `INTERFERENCE_EPISODE`, and the report's `isJump`
  classification.
- On a DB copy: `ais-scope reevaluate -dry-run -report=json`. Record the
  diff against the baseline in `detect-rule-tuning.md` step 6. Expected: the
  12 sink collisions and most of the 59 long jumps collapse into episodes.
