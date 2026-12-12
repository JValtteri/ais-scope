# 04 — Correlated-jumps decision and reseed heading skip (REMAINING 1c, 1d)

- `CORRELATED_POSITION_JUMPS` can no longer fire live, and the default `Batch`
  has no test left. The Pi still stored 22 of them today, before the
  interference tracker was deployed. Decide whether `INTERFERENCE_ZONE` makes
  the code redundant. Then either remove it (detector, catalog and UI
  labels) or restore it with a test.
- Reseeded hires rings still count spoofed headings in the heading-offset
  statistic. Skip spoofed fixes while seeding, and add a test.
