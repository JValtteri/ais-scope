# 02 — Stale findings pin the DB at its cap on the Pi

**Status: done** — under cap pressure flagged history may reach at most 4× as far back as unflagged (old low-severity findings go first, then flagged positions past that horizon); `/health` reports the flagged share and unflagged horizon; the README holds the production-DB procedure, which has not been run on the Pi.

**Evidence (Pi, 2026-12-12):** `db_bytes` is 104.5 MB against a 104.9 MB
cap. The oldest position is from 09:40 UTC today, even though retention is
96 h. There are 13,285 stored findings, mostly from rule versions that have
since been retuned. 6,483 are `SUSPECTED_COLLISION` v0.2 rows from before
today; others are `MOTION_*` (4,341), `TELEPORT` (537) and
`CORRELATED_POSITION_JUMPS` (318). Every flagged MMSI keeps its positions for
`DefaultFlaggedRetention` (8,760 h), so the size cap
(`capCutoffUnflagged` in `store.PruneCutoffs`) cuts only unflagged traffic.
Normal history shrinks to hours.

**Do:**
- Under cap pressure, age out flagged history too, oldest and lowest
  severity first. Don't let unflagged retention collapse while
  year-old low-confidence findings stay.
- Expose in `/health` how much of the DB the flagged history takes, and the
  effective unflagged horizon.
- Write a safe procedure for the production DB: back up, then delete
  findings whose `detector_version` is superseded, or run `reevaluate` on a
  copy and swap it in. The user decides whether the Pi DB may be rewritten.
