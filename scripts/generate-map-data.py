#!/usr/bin/env python3
"""Build the offline basemap GeoJSON from Natural Earth 1:10m source files.

Usage:
  python3 scripts/generate-map-data.py --source-dir /path/to/natural-earth

Expected source files in --source-dir:
  ne_10m_land.geojson
  ne_10m_lakes.geojson
  ne_10m_rivers_lake_centerlines.geojson

They are available from https://github.com/nvkelso/natural-earth-vector and are
public domain. The app itself never fetches them; only the generated files in
web/data are shipped.
"""

import argparse
import json
import math
from pathlib import Path

BBOX = (8.5, 52.5, 36.5, 66.5)


def load(path):
    with open(path, encoding="utf-8") as fh:
        return json.load(fh)


def dedupe(ring):
    out = []
    for point in ring:
        point = [round(point[0], 4), round(point[1], 4)]
        if not out or abs(point[0] - out[-1][0]) > 1e-9 or abs(point[1] - out[-1][1]) > 1e-9:
            out.append(point)
    if len(out) > 1 and out[0] == out[-1]:
        out.pop()
    return out


def area(ring):
    total = 0.0
    for i, p in enumerate(ring):
        q = ring[(i + 1) % len(ring)]
        total += p[0] * q[1] - q[0] * p[1]
    return abs(total) / 2


def clip_ring(ring, axis, bound, keep_greater):
    def inside(p):
        return p[axis] >= bound if keep_greater else p[axis] <= bound

    def intersect(a, b):
        t = (bound - a[axis]) / (b[axis] - a[axis])
        return [a[0] + t * (b[0] - a[0]), a[1] + t * (b[1] - a[1])]

    output = []
    for i, current in enumerate(ring):
        previous = ring[i - 1]
        current_in, previous_in = inside(current), inside(previous)
        if current_in != previous_in:
            output.append(intersect(previous, current))
        if current_in:
            output.append(current)
    return output


def clip_polygon_ring(ring):
    result = dedupe(ring)
    for axis, bound, keep_greater in [
        (0, BBOX[0], True), (0, BBOX[2], False),
        (1, BBOX[1], True), (1, BBOX[3], False),
    ]:
        if len(result) < 3:
            return []
        result = dedupe(clip_ring(result, axis, bound, keep_greater))
    if len(result) < 3 or area(result) < 1e-5:
        return []
    result.append(result[0])
    return result


def rdp(points, epsilon):
    if len(points) < 3:
        return points
    ax, ay = points[0]
    bx, by = points[-1]
    dx, dy = bx - ax, by - ay
    length = math.hypot(dx, dy)
    farthest, index = -1, 0
    for i, (px, py) in enumerate(points[1:-1], 1):
        if length == 0:
            distance = math.hypot(px - ax, py - ay)
        else:
            distance = abs(dy * px - dx * py + bx * ay - by * ax) / length
        if distance > farthest:
            farthest, index = distance, i
    if farthest <= epsilon:
        return [points[0], points[-1]]
    return rdp(points[:index + 1], epsilon)[:-1] + rdp(points[index:], epsilon)


def simplify_ring(ring, epsilon):
    if len(ring) < 4:
        return ring
    simplified = rdp(ring[:-1], epsilon)
    if len(simplified) < 3:
        return ring
    simplified.append(simplified[0])
    return simplified


def simplify_line(line, epsilon):
    if len(line) < 3:
        return line
    simplified = rdp(line, epsilon)
    return simplified if len(simplified) >= 2 else line


def land_features(source_dir):
    data = load(source_dir / "ne_10m_land.geojson")
    features = []
    for feature in data["features"]:
        geom = feature["geometry"]
        polygons = [geom["coordinates"]] if geom["type"] == "Polygon" else geom["coordinates"]
        for polygon in polygons:
            for ring in polygon:
                clipped = clip_polygon_ring(ring)
                clipped = simplify_ring(clipped, 0.02) if clipped else []
                if clipped and area(clipped[:-1]) > 5e-4:
                    features.append({
                        "type": "Feature",
                        "properties": {"name": "land"},
                        "geometry": {"type": "Polygon", "coordinates": [clipped]},
                    })
    # Drop exact duplicates created where Natural Earth splits shared borders.
    seen = set()
    unique = []
    for feature in features:
        key = json.dumps(feature["geometry"]["coordinates"], separators=(",", ":"))
        if key not in seen:
            seen.add(key)
            unique.append(feature)
    return unique


def in_bbox(bbox):
    return (bbox and bbox[0] <= BBOX[2] and bbox[2] >= BBOX[0]
            and bbox[1] <= BBOX[3] and bbox[3] >= BBOX[1])


def water_features(source_dir):
    features = []
    for filename, kind, max_rank in [
        ("ne_10m_lakes.geojson", "lake", 6),
        ("ne_10m_rivers_lake_centerlines.geojson", "waterway", 7),
    ]:
        data = load(source_dir / filename)
        for feature in data["features"]:
            props = feature["properties"]
            rank = props.get("scalerank")
            name = props.get("name")
            if not in_bbox(feature.get("bbox")):
                continue
            if rank is None or rank > max_rank:
                continue
            geom = feature["geometry"]
            if kind == "lake":
                polygons = [geom["coordinates"]] if geom["type"] == "Polygon" else geom["coordinates"]
                rings = []
                for polygon in polygons:
                    for ring in polygon:
                        clean = simplify_ring(dedupe(ring), 0.01)
                        if len(clean) >= 4 and area(clean[:-1]) > 1e-5:
                            rings.append(clean)
                if not rings:
                    continue
                geometry = ({"type": "Polygon", "coordinates": rings[0]} if len(rings) == 1
                            else {"type": "MultiPolygon", "coordinates": [[ring] for ring in rings]})
            else:
                lines = [geom["coordinates"]] if geom["type"] == "LineString" else geom["coordinates"]
                lines = [simplify_line([[round(x, 4), round(y, 4)] for x, y in line], 0.015)
                         for line in lines]
                lines = [line for line in lines if len(line) >= 2]
                if not lines:
                    continue
                geometry = ({"type": "LineString", "coordinates": lines[0]} if len(lines) == 1
                            else {"type": "MultiLineString", "coordinates": lines})
            features.append({
                "type": "Feature",
                "properties": {"name": name or kind, "kind": kind},
                "geometry": geometry,
            })

    # The Saimaa Canal links the Finnish lake district to Vyborg Bay; Natural
    # Earth omits it at this scale.
    features.append({
        "type": "Feature",
        "properties": {"name": "Saimaa Canal", "kind": "waterway"},
        "geometry": {
            "type": "LineString",
            "coordinates": [
                [28.19, 61.06], [28.28, 60.98], [28.36, 60.88],
                [28.45, 60.75], [28.51, 60.64],
            ],
        },
    })
    return features


def write(path, data):
    with open(path, "w", encoding="utf-8") as fh:
        json.dump(data, fh, separators=(",", ":"), ensure_ascii=False)
    print(f"{path}: {len(data['features'])} features, {path.stat().st_size} bytes")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--source-dir", type=Path, required=True,
                        help="directory containing the raw Natural Earth GeoJSON files")
    parser.add_argument("--out-dir", type=Path, default=Path("web/data"),
                        help="destination for the generated files (default: web/data)")
    args = parser.parse_args()

    args.out_dir.mkdir(parents=True, exist_ok=True)
    write(args.out_dir / "baltic_land.geojson", {
        "type": "FeatureCollection", "name": "baltic_land", "bbox": list(BBOX),
        "features": land_features(args.source_dir),
    })
    write(args.out_dir / "inland_water.geojson", {
        "type": "FeatureCollection", "name": "inland_water", "bbox": list(BBOX),
        "features": water_features(args.source_dir),
    })


if __name__ == "__main__":
    main()
