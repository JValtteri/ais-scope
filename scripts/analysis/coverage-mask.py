#!/usr/bin/env python3
"""Build the receiver-coverage mask from observed fixes (step 5, finding B4).

Grids the stored positions into cells of CELL_LAT x CELL_LON degrees and
keeps the cells with sustained reception: fixes from at least --min-vessels
distinct vessels in at least --min-hours distinct UTC hours. Fixes that are
isolated position spikes (implied speed to both neighbours above
--max-speed-kn) are ignored first, and cells that lie wholly inland are
dropped, so GNSS spoofing sinks on land do not become "coverage". The kept
cells are smoothed with a morphological closing (fills the holes between
shipping lanes that the receivers still hear) and isolated cells are
removed. The result is written as GeoJSON rectangles, one per run of
covered cells in a grid row; every feature carries the cell size, which the
Go loader (internal/detector/coverage.go) needs to rebuild the grid.

Usage (always on a copy of the reference DB):
  mkdir -p /tmp/x && cp data/ais-scope.db* /tmp/x/
  python3 -I scripts/analysis/coverage-mask.py /tmp/x/ais-scope.db \\
      > web/data/coverage.geojson
"""
import argparse, collections, json, math, os, sqlite3, sys

CELL_LAT, CELL_LON = 0.05, 0.1  # about 5.5 km square at 60 N

ap = argparse.ArgumentParser(description=__doc__.split("\n")[0])
ap.add_argument("db")
ap.add_argument("--min-vessels", type=int, default=2)
ap.add_argument("--min-hours", type=int, default=2)
ap.add_argument("--max-speed-kn", type=float, default=50)
ap.add_argument("--close", type=int, default=1, help="closing radius in cells")
here = os.path.dirname(os.path.abspath(__file__))
ap.add_argument("--land", default=os.path.join(here, "../../web/data/baltic_land.geojson"))
ap.add_argument("--water", default=os.path.join(here, "../../web/data/inland_water.geojson"))
args = ap.parse_args()


def km(lat1, lon1, lat2, lon2):
    return math.hypot((lat2 - lat1) * 111.2, (lon2 - lon1) * 111.2 * math.cos(math.radians(lat1)))


# ---- fixes -> cells -------------------------------------------------------
db = sqlite3.connect(f"file:{args.db}?mode=ro", uri=True)
rows = db.execute("""select mmsi, event_ts, lat, lon from position
                     where lat between -90 and 90 and lon between -180 and 180
                       and not (lat = 0 and lon = 0)
                     order by mmsi, event_ts""").fetchall()
span = (min(r[1] for r in rows), max(r[1] for r in rows)) if rows else (0, 0)


def speed_kn(a, b):
    dt = abs(b[1] - a[1]) / 3.6e6  # hours
    return math.inf if dt == 0 else km(a[2], a[3], b[2], b[3]) / 1.852 / dt


vessels = collections.defaultdict(set)
hours = collections.defaultdict(set)
spikes = 0
for i, r in enumerate(rows):
    prev = rows[i - 1] if i > 0 and rows[i - 1][0] == r[0] else None
    nxt = rows[i + 1] if i + 1 < len(rows) and rows[i + 1][0] == r[0] else None
    near = [n for n in (prev, nxt) if n is not None]
    if near and all(speed_kn(r, n) > args.max_speed_kn for n in near):
        spikes += 1
        continue
    cell = (math.floor(r[2] / CELL_LAT), math.floor(r[3] / CELL_LON))
    vessels[cell].add(r[0])
    hours[cell].add(r[1] // 3_600_000)
covered = {c for c in vessels if len(vessels[c]) >= args.min_vessels and len(hours[c]) >= args.min_hours}
sustained = len(covered)


# ---- land test ------------------------------------------------------------
def rings(path, nested):
    out = []
    with open(path) as f:
        for feat in json.load(f)["features"]:
            g = feat["geometry"]
            if g["type"] == "Polygon":
                polys = [g["coordinates"]]
            elif g["type"] == "MultiPolygon":
                polys = g["coordinates"]
            else:
                continue
            for p in polys:
                # The inland-water file stores a Polygon as a bare ring.
                ring = p[0] if p and isinstance(p[0][0], list) else p
                xs = [pt[0] for pt in ring]; ys = [pt[1] for pt in ring]
                out.append((min(xs), max(xs), min(ys), max(ys), ring))
    return out


def inside(polys, lat, lon):
    for x0, x1, y0, y1, ring in polys:
        if not (x0 <= lon <= x1 and y0 <= lat <= y1):
            continue
        hit = False
        j = len(ring) - 1
        for i in range(len(ring)):
            xi, yi = ring[i][0], ring[i][1]; xj, yj = ring[j][0], ring[j][1]
            if (yi > lat) != (yj > lat) and lon < (xj - xi) * (lat - yi) / (yj - yi) + xi:
                hit = not hit
            j = i
        if hit:
            return True
    return False


land = rings(args.land, True)
water = rings(args.water, False) if os.path.exists(args.water) else []
inland_memo = {}


def inland(cell):
    """A cell is inland when its centre and all four corners are land."""
    if cell not in inland_memo:
        r, c = cell
        pts = [((r + 0.5) * CELL_LAT, (c + 0.5) * CELL_LON)] + \
              [((r + dr) * CELL_LAT, (c + dc) * CELL_LON) for dr in (0, 1) for dc in (0, 1)]
        inland_memo[cell] = all(inside(land, la, lo) and not inside(water, la, lo) for la, lo in pts)
    return inland_memo[cell]


covered = {c for c in covered if not inland(c)}


# ---- smoothing ------------------------------------------------------------
def neighbours(cell, radius):
    r, c = cell
    return [(r + dr, c + dc) for dr in range(-radius, radius + 1)
            for dc in range(-radius, radius + 1) if dr or dc]


k = args.close
dilated = covered | {n for c in covered for n in neighbours(c, k)}
closed = {c for c in dilated if all(n in dilated for n in neighbours(c, k))}
closed = {c for c in closed if not inland(c)}
mask = {c for c in closed if any(n in closed for n in neighbours(c, 1))}


# ---- GeoJSON --------------------------------------------------------------
def deg(i, step):
    return round(i * step, 6)


props = {"kind": "coverage", "cell_lat_deg": CELL_LAT, "cell_lon_deg": CELL_LON}
features = []
by_row = collections.defaultdict(list)
for r, c in mask:
    by_row[r].append(c)
for r in sorted(by_row):
    cols = sorted(by_row[r])
    start = prev = cols[0]
    for c in cols[1:] + [None]:
        if c is not None and c == prev + 1:
            prev = c
            continue
        s, n = deg(r, CELL_LAT), deg(r + 1, CELL_LAT)
        w, e = deg(start, CELL_LON), deg(prev + 1, CELL_LON)
        features.append({"type": "Feature", "properties": props, "geometry": {
            "type": "Polygon", "coordinates": [[[w, s], [e, s], [e, n], [w, n], [w, s]]]}})
        if c is not None:
            start = prev = c

doc = {"type": "FeatureCollection", "name": "coverage",
       "generator": "scripts/analysis/coverage-mask.py",
       "criteria": {"min_vessels": args.min_vessels, "min_hours": args.min_hours,
                    "max_speed_kn": args.max_speed_kn, "close_radius_cells": k},
       "observed_utc_ms": list(span), "features": features}
json.dump(doc, sys.stdout, separators=(",", ":"))
sys.stdout.write("\n")
print(f"{len(rows)} fixes ({spikes} spikes skipped), {len(vessels)} cells seen, "
      f"{sustained} sustained, {len(mask)} after land filter and smoothing, "
      f"{len(features)} rectangles", file=sys.stderr)
