# 07 — Gap rework: blackout-as-cover (step 5; B4, B5, B8). After 06.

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
