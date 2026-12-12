# 07 — Gap rework: blackout-as-cover (step 5; B4, B5, B8). After 06.

**Status: done** — `dark_gap-v0.3`: one `GAP_DEVIATION` code judged against a reachability corridor, with coverage mask, harbour list, v_max SOG rejection and ingest outages; reference DB gap findings 110 → 1 (detect-rule-tuning.md "Step 5 status").

This is the biggest noise source: about 58 of the 59 vessels in the
High-priority tab are there only because of gap codes.
- Pass the harbour mask to DarkGap.
- Use a reachability corridor instead of dead reckoning.
- Reject a pre-gap SOG above v_max.
- Ignore gaps that overlap ingest outages, and gaps that start outside the
  coverage mask (06).
- Merge the gap codes into one.
- Un-skip the three gap noise fixtures (ferry, bad SOG, stationary) and
  remove their `pending: step 5` markers.
- Bump `dark_gap-v0.2`. Dry-run on a DB copy and record the diff.
