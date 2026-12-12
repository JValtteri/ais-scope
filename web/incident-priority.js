// Triage split between the two review tabs. The High priority tab holds the
// events the reviewer cares about first; everything else, mostly GNSS
// interference and coverage noise, goes to the lower tab grouped by family.
//
// Code -> tab mapping (codes from internal/detector):
//   High priority
//     SUSPECTED_COLLISION              collision
//     ENCOUNTER                        rendezvous / interdiction
//     SPEED_DROP, ANCHOR_DROP          sudden stop underway (anchor drop)
//     SIDESLIP, HEADING_OFFSET_PERSISTENT
//                                      sideslip underway (anchor drag)
//     GAP_DEVIATION                    AIS blackout as cover: the ship
//                                      reappears outside its route corridor,
//                                      or much later than the route needs
//     GAP_PROJECTION_DEVIATION, GAP_COURSE_CHANGE
//                                      the same, as stored by dark_gap-v0.2
//   Lower priority (family)
//     jumps     TELEPORT, POSITION_OUTLIER, CORRELATED_POSITION_JUMPS,
//               LAND_CROSSING, GAP_IMPOSSIBLE_SPEED (interference episodes:
//               a jump that the receiver happened not to see is still a jump)
//     gaps      GAP_UNCOVERED, GAP_AT_BERTH (coverage holes, port calls)
//     speed     SPEED_SPIKE, SPEED_INCONSISTENT_WITH_TRACK,
//               MOTION_SPEED_MISMATCH, MOTION_DIRECTION_MISMATCH (reported
//               SOG/COG against a displaced track: an interference signature)
//     identity  MMSI_SIMULTANEOUS_POSITIONS, IMO_INVALID, MID_MISMATCH,
//               DIMENSIONS_CHANGED, TYPE_CHANGED, IDENTITY_CHANGED, IMO_CONFLICT
//     other     anything not listed (new detectors, regional findings)

export const HIGH_PRIORITY_CODES = new Set([
  "SUSPECTED_COLLISION",
  "ENCOUNTER",
  "SPEED_DROP", "ANCHOR_DROP",
  "SIDESLIP", "HEADING_OFFSET_PERSISTENT",
  "GAP_DEVIATION", "GAP_PROJECTION_DEVIATION", "GAP_COURSE_CHANGE",
]);

export const LOW_PRIORITY_FAMILIES = [
  { id: "jumps", label: "Position jumps", codes: ["TELEPORT", "POSITION_OUTLIER",
    "CORRELATED_POSITION_JUMPS", "LAND_CROSSING", "GAP_IMPOSSIBLE_SPEED"] },
  { id: "gaps", label: "Reception gaps", codes: ["GAP_UNCOVERED", "GAP_AT_BERTH"] },
  { id: "speed", label: "Speed and motion", codes: ["SPEED_SPIKE",
    "SPEED_INCONSISTENT_WITH_TRACK", "MOTION_SPEED_MISMATCH", "MOTION_DIRECTION_MISMATCH"] },
  { id: "identity", label: "Identity", codes: ["MMSI_SIMULTANEOUS_POSITIONS", "IMO_INVALID",
    "MID_MISMATCH", "DIMENSIONS_CHANGED", "TYPE_CHANGED", "IDENTITY_CHANGED", "IMO_CONFLICT"] },
  { id: "other", label: "Other", codes: [] },
];

const FAMILY_OF_CODE = new Map(
  LOW_PRIORITY_FAMILIES.flatMap((f) => f.codes.map((code) => [code, f.id])));

export function familyOf(code) {
  return FAMILY_OF_CODE.get(code) || "other";
}

export function isHighPriorityIncident(incident) {
  return HIGH_PRIORITY_CODES.has(incident?.code);
}

// One incident can carry several detector codes (for example a speed and a
// direction mismatch over the same displacement), but the API marks only one
// of them first_in_incident, and that choice ignores triage priority. Group
// the raw anomalies by incident_key instead and lead each incident with its
// most important code, so an incident is high priority if any of its codes is.
function priorityRank(a) {
  return [
    HIGH_PRIORITY_CODES.has(a?.code) ? 1 : 0,
    Number(a?.severity) || 0,
    Number(a?.confidence) || 0,
  ];
}

function outranks(a, b) {
  const ra = priorityRank(a);
  const rb = priorityRank(b);
  for (let i = 0; i < ra.length; i++) {
    if (ra[i] !== rb[i]) return ra[i] > rb[i];
  }
  return false;
}

// Returns one representative per incident, in first-seen order. The
// representative is a shallow copy of the highest-ranked anomaly with
// related_codes listing the incident's other codes. Anomalies without an
// incident_key are their own incident. Grouping an already grouped list
// returns the same codes, so callers may apply it more than once.
export function groupIncidents(anomalies) {
  const groups = new Map();
  let anon = 0;
  for (const a of anomalies || []) {
    if (!a) continue;
    const key = a.incident_key || `\u0000${anon++}`;
    const group = groups.get(key);
    if (group) group.push(a);
    else groups.set(key, [a]);
  }
  const out = [];
  for (const members of groups.values()) {
    let lead = members[0];
    for (const a of members) if (outranks(a, lead)) lead = a;
    const codes = new Set();
    for (const a of members) {
      if (a.code) codes.add(a.code);
      for (const code of a.related_codes || []) codes.add(code);
    }
    codes.delete(lead.code);
    const related = [...codes].sort((x, y) =>
      Number(HIGH_PRIORITY_CODES.has(y)) - Number(HIGH_PRIORITY_CODES.has(x)) || x.localeCompare(y));
    out.push({ ...lead, first_in_incident: true, related_codes: related });
  }
  return out;
}

// --- ranking flagged vessels ----------------------------------------------
// detect/rule-tuning adds a rarity-based numeric `significance` to anomalies.
// When any vessel in a list carries one, the list ranks by max significance
// (vessels without one sort last); until then it ranks by max severity. Ties
// fall back to severity and then to the most recent incident end.

function finiteOr(value, fallback) {
  const n = typeof value === "number" ? value : NaN;
  return Number.isFinite(n) ? n : fallback;
}

export function incidentTimeMs(a) {
  const ts = Date.parse(a?.ended_at || a?.started_at);
  return Number.isFinite(ts) ? ts : 0;
}

// Rank key of one flagged vessel. `incidents` defaults to the item's grouped
// incidents, then its raw anomalies.
export function flaggedRankKey(item, incidents = item?.incidents || item?.anomalies || []) {
  let significance = finiteOr(item?.max_significance, null);
  let severity = finiteOr(Number(item?.max_severity), -Infinity);
  let recency = 0;
  for (const a of [...incidents, ...(item?.anomalies || [])]) {
    const sig = finiteOr(a?.significance, null);
    if (sig !== null && (significance === null || sig > significance)) significance = sig;
    severity = Math.max(severity, finiteOr(Number(a?.severity), -Infinity));
    recency = Math.max(recency, incidentTimeMs(a));
  }
  return { significance, severity, recency };
}

// Comparator over rank keys, most important first.
export function compareRankKeys(a, b, useSignificance) {
  if (useSignificance) {
    const sa = a.significance ?? -Infinity;
    const sb = b.significance ?? -Infinity;
    if (sa !== sb) return sb - sa;
  }
  if (a.severity !== b.severity) return b.severity - a.severity;
  return b.recency - a.recency;
}

// Returns a new array: pending vessels before reviewed ones, each ranked by
// significance (when the data has it) or severity, then recency.
export function rankFlagged(items, incidentsOf = (item) => item?.incidents || item?.anomalies || []) {
  const keyed = (items || []).map((item) => ({ item, key: flaggedRankKey(item, incidentsOf(item)) }));
  const useSignificance = keyed.some(({ key }) => key.significance !== null);
  keyed.sort((a, b) =>
    Number(Boolean(a.item.reviewed)) - Number(Boolean(b.item.reviewed)) ||
    compareRankKeys(a.key, b.key, useSignificance));
  return keyed.map(({ item }) => item);
}

// The incident a list row leads with: a high-priority code first, then the
// highest significance or severity, then the newest.
export function leadIncident(incidents) {
  let best = null;
  let bestRank = null;
  for (const a of incidents || []) {
    if (!a) continue;
    const rank = [
      HIGH_PRIORITY_CODES.has(a.code) ? 1 : 0,
      finiteOr(a.significance, -Infinity),
      finiteOr(Number(a.severity), -Infinity),
      incidentTimeMs(a),
    ];
    let better = best === null;
    for (let i = 0; !better && i < rank.length; i++) {
      if (rank[i] !== bestRank[i]) {
        better = rank[i] > bestRank[i];
        break;
      }
    }
    if (better) {
      best = a;
      bestRank = rank;
    }
  }
  return best;
}

// Splits already ranked lower-priority vessels into detector families, in
// LOW_PRIORITY_FAMILIES order, skipping empty ones. A vessel goes to the
// family of its lead incident so it appears once. Order inside a family is
// the input order.
export function groupByFamily(items, incidentsOf = (item) => item?.incidents || item?.anomalies || []) {
  const buckets = new Map(LOW_PRIORITY_FAMILIES.map((f) => [f.id, []]));
  for (const item of items || []) {
    const lead = leadIncident(incidentsOf(item));
    buckets.get(familyOf(lead?.code)).push(item);
  }
  return LOW_PRIORITY_FAMILIES
    .map((f) => ({ id: f.id, label: f.label, items: buckets.get(f.id) }))
    .filter((group) => group.items.length);
}
