// Batched replay frames and the interpolation between them.
//
// Playback fetches /api/v1/replay/frames in batches of FRAME_BATCH frames on
// the same time grid as replaySnapshotMs (replay-clock.js), so a 40 s replay
// of the full range is about a dozen requests instead of 200. Between two
// frames each vessel moves linearly from one fix to the next by fix time.
// Everything here is pure so the headless test can pin the rules.

import { snapshotStepMs } from "./replay-clock.js";

export const FRAME_BATCH = 20;
// Two fixes further apart than this are drawn as a jump, not a glide: a long
// gap may be an AIS blackout and must not look like continuous motion.
export const MIN_INTERPOLATION_GAP_MS = 30 * 60 * 1000;
// Ages are whole seconds, so fix times decoded from two frames can differ by
// up to a second for the same fix.
const SAME_FIX_TOLERANCE_MS = 1500;

// The frame grid for a replay range: first, first + step, ... before last,
// then last itself. count is the number of frames, including last.
export function frameGrid(first, last) {
  if (!Number.isFinite(first) || !Number.isFinite(last) || last <= first) return null;
  const step = snapshotStepMs(first, last);
  const onGrid = Math.ceil((last - first) / step); // frames strictly before last
  return { first, last, step, count: onGrid + 1 };
}

export function frameTime(grid, k) {
  return k >= grid.count - 1 ? grid.last : grid.first + k * grid.step;
}

// Batches split the grid frames before last into runs of size; the final
// batch also carries last, so it has up to size + 1 frames (the server allows
// 32). The full range at 200 buckets is 10 requests.
export function batchCount(grid, size = FRAME_BATCH) {
  return Math.max(1, Math.ceil((grid.count - 1) / size));
}

// The batch holding the newest frame at or before ms.
export function batchIndexFor(grid, ms, size = FRAME_BATCH) {
  const clamped = Math.max(grid.first, Math.min(grid.last, ms));
  const k = Math.floor((clamped - grid.first) / grid.step);
  return Math.max(0, Math.min(batchCount(grid, size) - 1, Math.floor(k / size)));
}

// The request for batch b: from and to are frame times on the grid. The last
// batch ends at grid.last, which the server adds as an off-grid final frame.
export function batchRequest(grid, b, size = FRAME_BATCH) {
  const n = batchCount(grid, size);
  if (b < 0 || b >= n) return null;
  const k0 = b * size;
  const to = b === n - 1 ? grid.last : frameTime(grid, k0 + size - 1);
  return { index: b, from: frameTime(grid, k0), to, step: grid.step };
}

// Decodes one /replay/frames response into frames with a per-MMSI index and
// absolute fix times. With delta=1 (data.delta) the first frame is whole and
// each later frame holds only new or changed vessels plus "drop", the MMSIs
// that left; every other vessel keeps the previous frame's values and fix
// time. Columns stay sorted by MMSI.
export function decodeFrames(data) {
  const out = [];
  let prev = null;
  for (const f of data?.frames || []) {
    let frame = wholeFrame(f);
    if (data?.delta && prev) frame = applyDelta(prev, frame, f.drop || []);
    out.push(frame);
    prev = frame;
  }
  return out;
}

function wholeFrame(f) {
  const n = f.mmsi.length;
  const fix = new Array(n);
  const index = new Map();
  for (let i = 0; i < n; i++) {
    fix[i] = f.t - f.age[i] * 1000;
    index.set(f.mmsi[i], i);
  }
  return {
    t: f.t, mmsi: f.mmsi, lon: f.lon, lat: f.lat,
    cog: f.cog, sog: f.sog, heading: f.heading, fix, index,
  };
}

// Merges a delta frame's changes into the previous whole frame.
function applyDelta(prev, changes, drop) {
  const dropped = new Set(drop);
  const cols = ["mmsi", "lon", "lat", "cog", "sog", "heading", "fix"];
  const next = { t: changes.t, index: new Map() };
  for (const c of cols) next[c] = [];
  const push = (src, i) => {
    next.index.set(src.mmsi[i], next.mmsi.length);
    for (const c of cols) next[c].push(src[c][i]);
  };
  let i = 0;
  let j = 0;
  while (i < prev.mmsi.length || j < changes.mmsi.length) {
    const a = i < prev.mmsi.length ? prev.mmsi[i] : Infinity;
    const b = j < changes.mmsi.length ? changes.mmsi[j] : Infinity;
    if (b <= a) {
      push(changes, j++);
      if (a === b) i++;
    } else {
      if (!dropped.has(a)) push(prev, i);
      i++;
    }
  }
  return next;
}

// Signed shortest turn from a to b in degrees, in [-180, 180).
export function angleDelta(a, b) {
  return ((((b - a) % 360) + 540) % 360) - 180;
}

// Interpolates a course or heading across north: 350 -> 10 passes 0, not 180.
export function lerpAngle(a, b, f) {
  if (a === null || a === undefined) return f < 0.5 ? a ?? b : b;
  if (b === null || b === undefined) return f < 0.5 ? a : b ?? a;
  const v = a + angleDelta(a, b) * f;
  return ((v % 360) + 360) % 360;
}

function lerpNullable(a, b, f) {
  if (a === null || a === undefined || b === null || b === undefined) return f < 0.5 ? a ?? b : b ?? a;
  return a + (b - a) * f;
}

function entry(frame, i) {
  return {
    mmsi: frame.mmsi[i], lon: frame.lon[i], lat: frame.lat[i],
    cog: frame.cog[i], sog: frame.sog[i], heading: frame.heading[i], fix: frame.fix[i],
  };
}

function positioned(e, t) {
  return {
    mmsi: e.mmsi, lon: e.lon, lat: e.lat,
    cog_deg: e.cog, sog_kn: e.sog, heading_deg: e.heading,
    fix_ms: e.fix, stale_s: Math.max(0, Math.round((t - e.fix) / 1000)),
  };
}

// Vessel positions at t between frames a (a.t <= t) and b (t <= b.t). Pass
// b = null (or a === b) to show frame a as it is.
//
// Rules, per vessel:
// - in both frames with the same fix: drawn at that fix;
// - in both, fixes at most maxGapMs apart: moves linearly by fix time,
//   course and heading the short way round;
// - in both, fixes further apart: stays at the older fix until the newer
//   fix's time, then jumps;
// - only in a (left the area or the limit): drawn at its last fix until b;
// - only in b (first fix after a.t): appears at its fix time.
// stale_s is measured from the newest real fix at or before t.
// The result is newest fix first, like /api/v1/vessels.
export function interpolateFrames(a, b, t, maxGapMs = MIN_INTERPOLATION_GAP_MS) {
  const out = [];
  if (!a) return out;
  if (!b || b === a || b.t <= a.t) {
    for (let i = 0; i < a.mmsi.length; i++) out.push(positioned(entry(a, i), Math.max(t, a.t)));
    out.sort((x, y) => y.fix_ms - x.fix_ms || x.mmsi - y.mmsi);
    return out;
  }
  for (let i = 0; i < a.mmsi.length; i++) {
    const ea = entry(a, i);
    const j = b.index.get(ea.mmsi);
    if (j === undefined) {
      out.push(positioned(ea, t));
      continue;
    }
    const eb = entry(b, j);
    const gap = eb.fix - ea.fix;
    if (Math.abs(gap) <= SAME_FIX_TOLERANCE_MS && ea.lon === eb.lon && ea.lat === eb.lat) {
      out.push(positioned(ea, t));
      continue;
    }
    if (gap > maxGapMs || gap <= 0) {
      out.push(positioned(t >= eb.fix ? eb : ea, t));
      continue;
    }
    if (t >= eb.fix) {
      out.push(positioned(eb, t));
      continue;
    }
    const f = Math.max(0, Math.min(1, (t - ea.fix) / gap));
    const v = positioned(ea, t);
    v.lon = ea.lon + (eb.lon - ea.lon) * f;
    v.lat = ea.lat + (eb.lat - ea.lat) * f;
    v.sog_kn = lerpNullable(ea.sog, eb.sog, f);
    v.cog_deg = lerpAngle(ea.cog, eb.cog, f);
    v.heading_deg = lerpAngle(ea.heading, eb.heading, f);
    out.push(v);
  }
  for (let j = 0; j < b.mmsi.length; j++) {
    if (a.index.has(b.mmsi[j]) || b.fix[j] > t) continue;
    out.push(positioned(entry(b, j), t));
  }
  out.sort((x, y) => y.fix_ms - x.fix_ms || x.mmsi - y.mmsi);
  return out;
}

// The gap threshold for a grid: frames themselves are one step apart, so a
// vessel reporting normally has fixes about a step apart in adjacent frames.
export function interpolationGapMs(grid) {
  return Math.max(MIN_INTERPOLATION_GAP_MS, grid ? 2 * grid.step : 0);
}

// Holds decoded frames from any number of batches, sorted by time.
export class FrameStore {
  constructor() {
    this.frames = [];
  }

  clear() {
    this.frames = [];
  }

  add(frames) {
    if (!frames.length) return;
    const byT = new Map(this.frames.map((f) => [f.t, f]));
    for (const f of frames) byT.set(f.t, f);
    this.frames = [...byT.values()].sort((x, y) => x.t - y.t);
  }

  // The frames around t: a is the newest frame at or before t, b the next.
  // null when no loaded frame is at or before t, or when the next grid frame
  // is not loaded yet (the caller then keeps what it shows).
  bracket(t, grid) {
    const fs = this.frames;
    let lo = 0;
    let hi = fs.length;
    while (lo < hi) {
      const mid = (lo + hi) >> 1;
      if (fs[mid].t <= t) lo = mid + 1;
      else hi = mid;
    }
    if (lo === 0) return null;
    const a = fs[lo - 1];
    const b = fs[lo] || null;
    if (grid && a.t < grid.last) {
      const expected = Math.min(grid.last, a.t + grid.step);
      if (!b || b.t !== expected) return t === a.t ? { a, b: null } : null;
    }
    return { a, b };
  }
}
