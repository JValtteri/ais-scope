#!/usr/bin/env python3
"""Replay-playback load simulator for ais-scope.

Mimics the web UI: one /api/v1/vessels?t=<bucket> request per snapshot
bucket (200 buckets over the stored range, see web/replay-clock.js),
serialised, paced every 200 ms. Reports latency percentiles and HTTP status
counts (429 = rate limited).

--frames simulates batched playback instead (web/replay-frames.js): one
/api/v1/replay/frames request per 20-frame batch, at most one in flight,
asked for when the playhead comes within PREFETCH_AHEAD batches, plus
/api/v1/replay/vessels for MMSIs the boot-time /vessels snapshot did not
cover, plus the UI's /health poll every 5 s. It reports requests, latency,
status codes, and stalls (a batch that arrived after the playhead needed it),
and exits non-zero if any request was rate limited (429).

Usage: python3 scripts/analysis/playback-bench.py [BASE_URL] [--no-pace] [--steps N] [--frames]
Run against a server started on a COPY of the database with -poll 0.
Wait ~30 s between runs so the per-IP rate-limit bucket refills.
"""
import argparse, datetime as dt, json, math, time, urllib.error, urllib.request

ap = argparse.ArgumentParser()
ap.add_argument("base", nargs="?", default="http://127.0.0.1:8080")
ap.add_argument("--steps", type=int, default=200)
ap.add_argument("--no-pace", action="store_true")
ap.add_argument("--frames", action="store_true", help="simulate batched /replay/frames playback")
args = ap.parse_args()

health = json.load(urllib.request.urlopen(args.base + "/api/v1/health"))
parse = lambda s: dt.datetime.fromisoformat(s.replace("Z", "+00:00")).timestamp() * 1000
first, last = parse(health["store"]["first_fix"]), parse(health["store"]["last_fix"])
step = max(1000, math.ceil((last - first) / 200 / 1000) * 1000)  # replaySnapshotMs
iso = lambda ms: dt.datetime.fromtimestamp(ms / 1000, dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%f")[:-3] + "Z"
BBOX = "8.5,52.5,36.5,66.5"  # web/app.js BBOX


def fetch(url):
    s = time.time()
    try:
        r = urllib.request.urlopen(urllib.request.Request(url, headers={"Accept-Encoding": "gzip"}))
        body = r.read(); code = r.status
    except urllib.error.HTTPError as e:
        body, code = b"", e.code
    return code, body, (time.time() - s) * 1000


def frames_mode():
    import gzip
    DURATION, BATCH, AHEAD = 40.0, 20, 2
    count = math.ceil((last - first) / step) + 1  # replay-frames.js frameGrid
    batches = max(1, math.ceil((count - 1) / BATCH))
    frame_t = lambda k: last if k >= count - 1 else first + k * step
    play_at = lambda ms: (ms - first) / (last - first) * DURATION  # playback seconds
    # Boot: the UI's latest snapshot seeds the metadata cache (not counted).
    _, body, _ = fetch(f"{args.base}/api/v1/vessels?bbox={BBOX}&limit=1000")
    known = {v["mmsi"] for v in json.loads(gzip.decompress(body) if body[:2] == b"\x1f\x8b" else body)["items"]}
    stats = {"frames": [], "vessels": [], "health": []}
    codes, nbytes, stalls = {}, 0, 0
    t0 = time.time()
    next_health = 5.0

    def record(kind, code, body, el):
        nonlocal nbytes
        stats[kind].append(el); codes[code] = codes.get(code, 0) + 1
        if kind == "frames":
            nbytes += len(body)

    def wait_until(sec):
        nonlocal next_health
        while not args.no_pace:
            now = time.time() - t0
            if now >= next_health and next_health <= sec:
                record("health", *fetch(args.base + "/api/v1/health")); next_health += 5.0
                continue
            if now >= sec:
                return
            time.sleep(min(sec, next_health) - now if next_health <= sec else sec - now)

    for b in range(batches):
        k0 = b * BATCH
        to = last if b == batches - 1 else frame_t(k0 + BATCH - 1)
        wanted_at = max(0.0, play_at(frame_t(max(0, k0 - AHEAD * BATCH))))
        wait_until(wanted_at)
        url = (f"{args.base}/api/v1/replay/frames?bbox={BBOX}&from={iso(frame_t(k0))}"
               f"&to={iso(to)}&step={step}&limit=1000&delta=1")
        code, body, el = fetch(url)
        record("frames", code, body, el)
        if not args.no_pace and time.time() - t0 > play_at(frame_t(k0)) + 0.05 and b > 0:
            stalls += 1
        if code == 200:
            data = json.loads(gzip.decompress(body) if body[:2] == b"\x1f\x8b" else body)
            missing = sorted({m for f in data["frames"] for m in f["mmsi"]} - known)
            for i in range(0, len(missing), 500):
                chunk = missing[i:i + 500]
                record("vessels", *fetch(f"{args.base}/api/v1/replay/vessels?mmsi=" + ",".join(map(str, chunk))))
                known.update(chunk)
    wait_until(DURATION)
    for kind, lat in stats.items():
        lat.sort()
    allf = stats["frames"]
    pct = lambda xs, p: xs[min(len(xs) - 1, int(len(xs) * p))] if xs else 0
    total = sum(len(v) for v in stats.values())
    print(f"frames mode: wall={time.time()-t0:.1f}s requests={total} "
          f"(frames={len(allf)} vessels={len(stats['vessels'])} health={len(stats['health'])}) status={codes} "
          f"stalls={stalls} frames p50={pct(allf,.5):.1f}ms p95={pct(allf,.95):.1f}ms max={allf[-1]:.1f}ms "
          f"avg_frames_gzip_bytes={nbytes // max(1, len(allf))}")
    if codes.get(429):
        # Plan gate (docs/TESTING.md): batched playback is never rate limited.
        raise SystemExit(f"FAIL: {codes[429]} rate-limited (429) responses during frames playback")


if args.frames:
    frames_mode()
    raise SystemExit
lat, codes, nbytes = [], {}, 0
t0 = time.time()
for i in range(args.steps):
    ms = min(last, first + i * step)
    url = f"{args.base}/api/v1/vessels?bbox=8.5,52.5,31,66.5&limit=1000&t={iso(ms)}"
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
