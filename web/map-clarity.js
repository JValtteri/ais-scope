// Pure geometry for keeping the overview map readable: position jumps drawn as
// short stubs instead of full-length lines, and incident markers clustered at
// low zoom. Nothing here touches the canvas, so it is tested headlessly and the
// renderer only caches and paints the results.

// --- position jumps --------------------------------------------------------

// Minimum segment length (projected units) that counts as a position jump in a
// flagged-track section. A dark-gap line is evidence of where the vessel went
// while silent, so it keeps its full line unless it is far longer than any
// plausible gap (a spoofed fix reached through a gap).
const JUMP_FACTOR = { teleport: 1, flag: 1, reviewed: 1, gap: 4 };

export function jumpThreshold(section, base) {
  const factor = JUMP_FACTOR[section];
  return factor ? base * factor : Infinity;
}

// Split a projected polyline at every segment at least minLength long (in
// projected units). The short pieces are drawn as ordinary track; each long
// segment becomes a jump { a, b }. Points are not copied.
export function splitJumps(points = [], minLength = Infinity) {
  const pieces = [];
  const jumps = [];
  let piece = [];
  let previous = null;
  const minSq = minLength * minLength;
  for (const point of points) {
    if (!point || !Number.isFinite(point.x) || !Number.isFinite(point.y)) continue;
    if (previous) {
      const dx = point.x - previous.x;
      const dy = point.y - previous.y;
      if (dx * dx + dy * dy >= minSq) {
        jumps.push({ a: previous, b: point });
        if (piece.length >= 2) pieces.push(piece);
        piece = [];
      }
    }
    piece.push(point);
    previous = point;
  }
  if (piece.length >= 2) pieces.push(piece);
  return { pieces, jumps };
}

// Screen-space stub for one jump from (ax, ay) towards (bx, by). Writes into
// `out` (no allocation): the stub ends at (x, y) and (ux, uy) is the unit
// direction for the arrowhead. When the jump is short on screen the stub is the
// whole segment, so the arrow lands on the destination itself (out.full).
// Returns false for a zero-length jump.
export function jumpStub(ax, ay, bx, by, stubPx, out) {
  const dx = bx - ax;
  const dy = by - ay;
  const length = Math.hypot(dx, dy);
  if (!(length > 0.001)) return false;
  out.ux = dx / length;
  out.uy = dy / length;
  out.full = length <= stubPx * 2;
  const reach = out.full ? length : stubPx;
  out.x = ax + out.ux * reach;
  out.y = ay + out.uy * reach;
  out.length = length;
  return true;
}

// --- incident clusters -----------------------------------------------------

// Zoom is quantised to half-octaves so clusters are recomputed only when the
// zoom changes by ~41 %, never on pan or on a playback refresh.
export function clusterLevel(scale) {
  return Math.round(Math.log2(Math.max(scale, 1e-9)) * 2);
}

export function levelScale(level) {
  return Math.pow(2, level / 2);
}

const KIND_RANK = { pending: 4, teleport: 3, gap: 2, reviewed: 1 };

// Greedy distance clustering in projected space. `radius` is in projected
// units. `kindOf(marker)` names the marker style; `pinned(marker)` keeps a
// marker out of every cluster (the selected vessel's incidents). Returns the
// drawable items: original markers for singletons/pinned ones, and
// { kind: "cluster", x, y, count, members, markerKind } for groups.
export function clusterMarkers(markers = [], radius = 0, kindOf = () => "pending", pinned = () => false) {
  const items = [];
  if (!(radius > 0)) {
    for (const marker of markers) {
      if (Number.isFinite(marker?.x) && Number.isFinite(marker?.y)) items.push(marker);
    }
    return items;
  }
  const cell = radius;
  const grid = new Map();
  const candidates = [];
  for (const marker of markers) {
    if (!Number.isFinite(marker?.x) || !Number.isFinite(marker?.y)) continue;
    if (pinned(marker)) {
      items.push(marker);
      continue;
    }
    const entry = { marker, cx: Math.floor(marker.x / cell), cy: Math.floor(marker.y / cell), taken: false };
    candidates.push(entry);
    const key = `${entry.cx},${entry.cy}`;
    let bucket = grid.get(key);
    if (!bucket) grid.set(key, (bucket = []));
    bucket.push(entry);
  }
  const radiusSq = radius * radius;
  for (const seed of candidates) {
    if (seed.taken) continue;
    seed.taken = true;
    const members = [seed.marker];
    for (let ix = seed.cx - 1; ix <= seed.cx + 1; ix++) {
      for (let iy = seed.cy - 1; iy <= seed.cy + 1; iy++) {
        const bucket = grid.get(`${ix},${iy}`);
        if (!bucket) continue;
        for (const other of bucket) {
          if (other.taken) continue;
          const dx = other.marker.x - seed.marker.x;
          const dy = other.marker.y - seed.marker.y;
          if (dx * dx + dy * dy > radiusSq) continue;
          other.taken = true;
          members.push(other.marker);
        }
      }
    }
    if (members.length === 1) {
      items.push(seed.marker);
      continue;
    }
    let sx = 0, sy = 0, bestRank = -1, markerKind = "pending";
    let minX = Infinity, minY = Infinity, maxX = -Infinity, maxY = -Infinity;
    for (const m of members) {
      sx += m.x; sy += m.y;
      if (m.x < minX) minX = m.x;
      if (m.x > maxX) maxX = m.x;
      if (m.y < minY) minY = m.y;
      if (m.y > maxY) maxY = m.y;
      const kind = kindOf(m);
      const rank = KIND_RANK[kind] ?? 0;
      if (rank > bestRank) { bestRank = rank; markerKind = kind; }
    }
    items.push({
      kind: "cluster", x: sx / members.length, y: sy / members.length,
      count: members.length, members, markerKind,
      bounds: { minX, minY, maxX, maxY },
    });
  }
  return items;
}
