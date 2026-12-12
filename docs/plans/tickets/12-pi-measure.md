# 12 — On-Pi measurements (needs a shell on the Pi)

The HTTP side was measured remotely on 2026-12-12 (see README.md). Still
missing:
- VmRSS from `/proc/<pid>/status`, compared with `ram.bytes` from `/health`
  (13 MB at measurement).
- A 24 h soak: per-poll CPU with the hires rings and the interference
  tracker (`pidstat -p <pid> 60`).
- SD-card write rate (`/proc/<pid>/io` write_bytes over 1 h).
Record the results in `perf-pi-playback.md` under Measurements.
