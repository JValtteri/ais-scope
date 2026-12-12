# 08 — Rarity-based significance (step 7; B7)

**Status: done**

Significance = rarity x (1 - P(FP)) from prior per-code rates, exposed as `significance` in the API (ANOMALY_DETECTION.md 6.5).

- Compute `significance = rarity × (1 − P(false positive))` for each finding
  and expose it in the API. `web/incident-priority.js` already ranks by a
  numeric `significance` field when present.
- Document the formula in `ANOMALY_DETECTION.md`. Best done after 07, so
  that rarity isn't fitted to gap noise.
