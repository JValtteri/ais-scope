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

export function spansMultipleDays(first, last) {
  const start = new Date(first);
  const end = new Date(last);
  return start.getFullYear() !== end.getFullYear() ||
    start.getMonth() !== end.getMonth() ||
    start.getDate() !== end.getDate();
}

export function hourTickTimes(first, last, stepMs) {
  if (!Number.isFinite(first) || !Number.isFinite(last) || last <= first || stepMs <= 0) return [];
  const times = [];
  const cursor = new Date(first);
  cursor.setMinutes(0, 0, 0);
  if (spansMultipleDays(first, last)) {
    // Anchor multi-day ranges to local midnight so 0:00 is always a labelled
    // tick, including when the step is a whole number of days.
    cursor.setHours(0, 0, 0, 0);
    if (cursor.getTime() < first) cursor.setDate(cursor.getDate() + 1);
  } else if (cursor.getTime() < first) {
    cursor.setHours(cursor.getHours() + 1);
  }
  const hours = stepMs / (60 * 60 * 1000);
  while (cursor.getTime() <= last) {
    times.push(cursor.getTime());
    // Day-sized steps use setDate so local midnight survives DST changes.
    if (hours % 24 === 0) cursor.setDate(cursor.getDate() + hours / 24);
    else cursor.setHours(cursor.getHours() + hours);
  }
  return times;
}

export function tickLabel(clock, parts, multiDay, todayParts) {
  if (!multiDay || !parts || !todayParts) return clock;
  const sameDay = parts.year === todayParts.year &&
    parts.month === todayParts.month &&
    parts.day === todayParts.day;
  return sameDay ? clock : `${Number(parts.month)}/${Number(parts.day)} ${clock}`;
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
