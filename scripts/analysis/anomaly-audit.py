#!/usr/bin/env python3
"""Audit stored anomalies for known false-positive patterns.

Prints per-code counts, GAP_* sanity-check failures, and clusters of jump
destinations shared by several MMSIs (GNSS spoofing "sinks").

Usage: python3 -I scripts/analysis/anomaly-audit.py PATH/TO/COPY.db
Always point it at a copy: never run `reevaluate` on the reference DB
data/ais-scope.db, because it replaces the anomaly table (the baseline).
"""
import collections, json, math, sqlite3, sys

db = sqlite3.connect(sys.argv[1] if len(sys.argv) > 1 else "data/ais-scope.db")

def km(lat1, lon1, lat2, lon2):
    return math.hypot((lat2 - lat1) * 111.2, (lon2 - lon1) * 111.2 * math.cos(math.radians(lat1)))

print("== findings per code (rows, vessels, incidents)")
for row in db.execute("""select code, count(*), count(distinct mmsi), count(distinct incident_id)
                         from anomaly group by code order by 2 desc"""):
    print("  ", *row)

print("\n== jump destinations shared by >=3 MMSIs (2 km clusters)")
jumps = []
for mmsi, ev in db.execute("select mmsi, evidence from anomaly where code in ('TELEPORT','POSITION_OUTLIER','INTERFERENCE_EPISODE')"):
    e = json.loads(ev)
    if "to_lat" in e and e.get("distance_m", 0) > 100_000:
        jumps.append((mmsi, e["from_lat"], e["from_lon"], e["to_lat"], e["to_lon"]))
points = [(m, la, lo) for m, a, b, c, d in jumps for la, lo in ((a, b), (c, d))]
clusters = []
for m, la, lo in points:
    for c in clusters:
        if km(la, lo, c["lat"], c["lon"]) < 2:
            c["mmsi"].add(m); c["n"] += 1; break
    else:
        clusters.append({"lat": la, "lon": lo, "mmsi": {m}, "n": 1})
for c in sorted(clusters, key=lambda c: -c["n"]):
    if len(c["mmsi"]) >= 3:
        print(f"   sink {c['lat']:.2f},{c['lon']:.2f}: {c['n']} jump ends, {len(c['mmsi'])} vessels")
sinks = [c for c in clusters if len(c["mmsi"]) >= 3]
print(f"   jumps >100 km: {len(jumps)}, touching a sink: "
      f"{sum(any(km(a,b,s['lat'],s['lon'])<2 or km(c,d,s['lat'],s['lon'])<2 for s in sinks) for _,a,b,c,d in jumps)}")

print("\n== GAP_* sanity checks")
checks = collections.Counter(); failing = 0; rows = 0
for code, ev, st in db.execute("""select a.code, a.evidence, v.ship_type from anomaly a
                                  left join vessel v using(mmsi) where a.code like 'GAP_%'"""):
    e = json.loads(ev); rows += 1; bad = False
    tests = {
        "gap > 2 h": e.get("gap_s", 0) > 7200,
        "pre-gap SOG > 30 kn": e.get("sog_before_kn", 0) > 30,
        "moved < 5 km": km(e["from_lat"], e["from_lon"], e["to_lat"], e["to_lon"]) < 5,
        "touches spoof sink": any(km(e[f"{p}_lat"], e[f"{p}_lon"], s["lat"], s["lon"]) < 2
                                  for s in sinks for p in ("from", "to")),
        "coverage_ok always true (no mask)": e.get("coverage_ok") is True and e.get("coverage_fraction") == 1,
    }
    for name, hit in tests.items():
        if hit:
            checks[name] += 1
            if not name.startswith("coverage"):
                bad = True
    if st == 52 or (st and 60 <= st <= 69):
        checks["passenger ship or tug (info)"] += 1
    failing += bad
for name, n in checks.items():
    print(f"   {name}: {n}")
print(f"   GAP findings: {rows}, failing >=1 sanity check: {failing}")

print("\n== stored fix spacing (detectors needing ~1 min data cannot run on this)")
for label, lo, hi in (("< 2 min", 0, 120_000), ("9-11 min", 540_000, 660_000)):
    n = db.execute(f"""select count(*) from (select event_ts - lag(event_ts) over
        (partition by mmsi order by event_ts) d from position) where d >= {lo} and d < {hi}""").fetchone()[0]
    print(f"   intervals {label}: {n}")
