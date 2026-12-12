# 10 — Small UI leftovers

**Status: done** — hash follows hand edits and carries/saves playback speed; gap line #5a7aff (3.4:1 on water); detector.Set keeps one of an overlapping SPEED_DROP/ANCHOR_DROP pair (the earlier-decided one), live and full.

- Add a `hashchange` listener. Save playback speed and put it in the hash.
- The gap line has 2.15:1 contrast against water; raise it to at least 3:1.
- Live, a large ship can get both `SPEED_DROP` and `ANCHOR_DROP` when its nav
  status changes more than 5 min after the stop. Suppress the second one
  (`internal/traffic/live.go`). This item is the detector side.
