#!/usr/bin/env python3
"""Replay-playback load simulator for ais-scope.

Mimics the web UI: one /api/v1/vessels?t=<bucket> request per snapshot
bucket (200 buckets over the stored range, see web/replay-clock.js),
serialised, paced every 200 ms. Reports latency percentiles and HTTP status
counts (429 = rate limited).

Usage: python3 scripts/analysis/playback-bench.py [BASE_URL] [--no-pace] [--steps N]
Run against a server started on a COPY of the database with -poll 0.
Wait ~30 s between runs so the per-IP rate-limit bucket refills.
"""
import argparse, datetime as dt, json, math, time, urllib.error, urllib.request

ap = argparse.ArgumentParser()
ap.add_argument("base", nargs="?", default="http://127.0.0.1:8080")
ap.add_argument("--steps", type=int, default=200)
ap.add_argument("--no-pace", action="store_true")
args = ap.parse_args()

health = json.load(urllib.request.urlopen(args.base + "/api/v1/health"))
parse = lambda s: dt.datetime.fromisoformat(s.replace("Z", "+00:00")).timestamp() * 1000
first, last = parse(health["store"]["first_fix"]), parse(health["store"]["last_fix"])
step = max(1000, math.ceil((last - first) / 200 / 1000) * 1000)  # replaySnapshotMs
lat, codes, nbytes = [], {}, 0
t0 = time.time()
for i in range(args.steps):
    ms = min(last, first + i * step)
    iso = dt.datetime.fromtimestamp(ms / 1000, dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%f")[:-3] + "Z"
    url = f"{args.base}/api/v1/vessels?bbox=8.5,52.5,31,66.5&limit=1000&t={iso}"
    s = time.time()
    try:
        r = urllib.request.urlopen(urllib.request.Request(url, headers={"Accept-Encoding": "gzip"}))
        nbytes += len(r.read()); code = r.status
    except urllib.error.HTTPError as e:
        code = e.code
    el = time.time() - s
    lat.append(el * 1000); codes[code] = codes.get(code, 0) + 1
    if not args.no_pace:
        time.sleep(max(0, 0.2 - el))
lat.sort()
pct = lambda p: lat[min(len(lat) - 1, int(len(lat) * p))]
print(f"steps={args.steps} wall={time.time()-t0:.1f}s status={codes} "
      f"p50={pct(.5):.1f}ms p90={pct(.9):.1f}ms p99={pct(.99):.1f}ms max={lat[-1]:.1f}ms "
      f"avg_gzip_bytes={nbytes // max(1, codes.get(200, 1))}")
