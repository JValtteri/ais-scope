// Pure replay-timeline helpers shared by the app and its headless regression
// test. Keeping the spacing and clustering rules here makes them checkable
// without booting the whole UI.

export const TICK_STEPS_H = [1, 2, 3, 6, 12, 24, 48, 72, 96, 168, 336];
export const TICK_MIN_SPACE_PX = 74;
export const EVENT_SLOT_PX = 12;

export function niceTickStep(spanMs, width) {
  const maxLabels = Math.max(2, Math.floor(width / TICK_MIN_SPACE_PX) + 1);
  for (const hours of TICK_STEPS_H) {
    const step = hours * 60 * 60 * 1000;
    if (Math.ceil(spanMs / step) + 1 <= maxLabels) return step;
  }
  return TICK_STEPS_H[TICK_STEPS_H.length - 1] * 60 * 60 * 1000;
}

export function hourTickTimes(first, last, stepMs) {
  if (!Number.isFinite(first) || !Number.isFinite(last) || last <= first || stepMs <= 0) return [];
  const times = [];
  const cursor = new Date(first);
  cursor.setMinutes(0, 0, 0);
  if (cursor.getTime() < first) cursor.setHours(cursor.getHours() + 1);
  const hours = stepMs / (60 * 60 * 1000);
  while (cursor.getTime() <= last) {
    times.push(cursor.getTime());
    cursor.setHours(cursor.getHours() + hours);
  }
  return times;
}

// Incident markers are grouped into screen-space slots so a dense replay range
// stays legible. The most severe finding in a slot owns the red tick, and the
// count preserves how many findings were folded into it.
export function clusterEvents(events, first, last, width) {
  if (!Number.isFinite(first) || !Number.isFinite(last) || last <= first) return [];
  const slots = Math.max(1, Math.floor(width / EVENT_SLOT_PX));
  const chosen = new Map();
  for (const event of events) {
    const ts = Number(event.ts);
    if (!Number.isFinite(ts) || ts < first || ts > last) continue;
    const slot = Math.min(slots - 1, Math.floor(((ts - first) / (last - first)) * slots));
    const severity = Number(event.severity ?? 0);
    const previous = chosen.get(slot);
    if (!previous || severity > previous.severity) {
      chosen.set(slot, { ...event, ts, severity, count: previous ? previous.count + 1 : 1 });
    } else {
      previous.count++;
    }
  }
  return [...chosen.values()].sort((a, b) => a.ts - b.ts);
}
