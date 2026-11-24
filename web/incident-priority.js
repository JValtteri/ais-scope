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
