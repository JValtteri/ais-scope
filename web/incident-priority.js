// Triage split between the two review tabs. Only the detector families that
// need first-pass attention are high priority; speed mismatch, gaps, jumps,
// land and encounter findings stay in the lower-priority tab.

export const HIGH_PRIORITY_CODES = new Set([
  // Sustained course/heading mismatch
  "SIDESLIP", "HEADING_OFFSET_PERSISTENT", "MOTION_DIRECTION_MISMATCH",
  // Contradictory identity
  "MMSI_SIMULTANEOUS_POSITIONS", "IMO_INVALID", "MID_MISMATCH",
  "DIMENSIONS_CHANGED", "TYPE_CHANGED", "IDENTITY_CHANGED", "IMO_CONFLICT",
  // Suspected collision
  "SUSPECTED_COLLISION",
]);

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
