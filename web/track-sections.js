// Shared classification for the coloured/dashed parts of AIS tracks.
//
// One fix can fall inside several incident windows. The renderer must paint a
// single section style for that stretch of track, so classification lives here
// instead of being inferred independently by the flagged-track and selected-
// track painters.

// GAP_DEVIATION is the one blackout code since dark_gap-v0.3; the others are
// kept for findings stored by earlier versions.
export const DARK_GAP_CODES = new Set([
  "GAP_DEVIATION", "GAP_AT_BERTH",
  "GAP_PROJECTION_DEVIATION", "GAP_COURSE_CHANGE", "GAP_IMPOSSIBLE_SPEED", "GAP_UNCOVERED",
]);

export const INCIDENT_WINDOW_MS = 60 * 60 * 1000;

// Higher priority wins where incident windows overlap. Pending evidence outranks
// a reviewed finding; teleport and dark gap outrank a generic flag.
export const SECTION_PRIORITY = { reviewed: 0, flag: 1, gap: 2, teleport: 3 };

export function incidentSectionKind(incident, itemReviewed = false) {
  if (itemReviewed || incident?.reviewed) return "reviewed";
  if (incident?.code === "TELEPORT") return "teleport";
  if (DARK_GAP_CODES.has(incident?.code)) return "gap";
  return "flag";
}

export function incidentTrackWindows(incidents = [], itemReviewed = false, windowMs = INCIDENT_WINDOW_MS) {
  const windows = [];
  for (const incident of incidents) {
    const started = Date.parse(incident?.started_at);
    if (!Number.isFinite(started)) continue;
    const ended = Date.parse(incident?.ended_at);
    const to = (Number.isFinite(ended) ? ended : started) + windowMs;
    const kind = incidentSectionKind(incident, itemReviewed);
    windows.push({ from: started - windowMs, to, kind, priority: SECTION_PRIORITY[kind] });
  }
  windows.sort((a, b) => a.from - b.from || b.priority - a.priority);
  return windows;
}

export function sectionKindAt(timestamp, windows) {
  const ts = Number(timestamp);
  if (!Number.isFinite(ts)) return null;
  let best = null;
  let bestPriority = -1;
  for (const window of windows) {
    if (ts < window.from || ts > window.to) continue;
    const priority = Number.isFinite(window.priority)
      ? window.priority : (SECTION_PRIORITY[window.kind] ?? 0);
    if (priority > bestPriority) {
      best = window;
      bestPriority = priority;
    }
  }
  return best ? best.kind : null;
}

// Group raw [lon, lat, timestamp] fixes into contiguous runs of one section
// kind. Each inter-fix segment belongs to one run; a change starts a new run at
// the previous fix so the connecting segment is drawn in exactly the new style.
export function classifiedTrackRuns(points = [], windows = []) {
  const runs = [];
  let current = null;
  let previous = null;
  for (const point of points) {
    const kind = sectionKindAt(point?.[2], windows);
    if (!kind) {
      current = null;
      previous = point;
      continue;
    }
    if (!current || current.kind !== kind) {
      current = { kind, points: previous ? [previous] : [] };
      runs.push(current);
    }
    current.points.push(point);
    previous = point;
  }
  return runs.filter((run) => run.points.length >= 2);
}

// Same grouping for points that already carry their section (the selected
// track). Each inter-fix segment belongs to its destination fix's section, so a
// boundary segment is painted once rather than once per neighbouring style.
export function sectionedTrackRuns(points = []) {
  const runs = [];
  let current = null;
  for (let i = 0; i < points.length; i++) {
    const point = points[i];
    const section = point?.section || null;
    if (!current || current.section !== section) {
      current = { section, points: i > 0 ? [points[i - 1]] : [] };
      runs.push(current);
    }
    current.points.push(point);
  }
  return runs.filter((run) => run.points.length >= 2);
}
