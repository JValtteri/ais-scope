# 01 — Live ENCOUNTER re-fires every poll

**Status: done** — `encounter-v0.3` dedupes per pair on interval overlap; fixture `priority-rendezvous-long` (45 live findings before, 1 after); cleanup SQL in REMAINING "Known small issues".

**Evidence (Pi, 2026-12-12):** 508 `ENCOUNTER` rows from 23 vessel pairs and 43
incidents in one day. One pair (230035440 / 230109170) has a new row about
every 70 s: `started_at` 16:04:58, 16:06:11, 16:07:28 …, and each
`close_duration_min` is 1–1.5 min shorter than the one before.

**Cause:** `encounter.go:374` dedupes on
`encounterID{pair, closeStart: startedAt.Unix()/60}`. Live, the pair window
trails the newest fix, so the first close sample (and with it `startedAt`)
moves forward on every poll, and the key never repeats.

**Do:**
- Dedupe per pair on interval overlap: skip when an emitted encounter for the
  pair ends after the new candidate's start, or extend that one.
- Add a scenario fixture that replays a 90 min rendezvous through the live
  path poll by poll and expects exactly one finding per vessel.
- Bump `encounter-v0.2` → `v0.3`.
- Write down the cleanup: the existing duplicates are live rows without the
  `reevaluated` mark (see REMAINING "Known small issues"), so reevaluate will
  not remove them.
