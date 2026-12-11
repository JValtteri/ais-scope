// State for the "still loading" feedback. Loads are named and reference counted
// so replay can ask for many snapshots without the badge flickering, and a
// backend throttle stays visible long enough to be noticed even when a retry
// succeeds immediately.

export const DEFAULT_SHOW_DELAY_MS = 200;
export const DEFAULT_HIDE_DELAY_MS = 150;
export const DEFAULT_THROTTLE_MS = 5000;
export const DEFAULT_READY_MS = 3000;

export function formatLoadingText(labels) {
  const unique = [...new Set(labels.filter(Boolean))];
  if (!unique.length) return "Loading…";
  if (unique.length === 1) return `Loading ${unique[0]}…`;
  if (unique.length <= 3) {
    return `Loading ${unique.slice(0, -1).join(", ")} and ${unique[unique.length - 1]}…`;
  }
  return `Loading ${unique[0]}, ${unique[1]} and ${unique.length - 2} more…`;
}

export function describeThrottle(throttle) {
  if (!throttle) return "";
  const source = throttle.status === 503 ? "Server busy" : "Server rate limit";
  return throttle.retrying
    ? `${source} — retrying (${throttle.attempt}/${throttle.totalAttempts})…`
    : `${source} — request failed after ${throttle.totalAttempts} attempts`;
}

export function createLoadTracker(options = {}) {
  const {
    onChange = () => {},
    showDelayMs = DEFAULT_SHOW_DELAY_MS,
    hideDelayMs = DEFAULT_HIDE_DELAY_MS,
    throttleMs = DEFAULT_THROTTLE_MS,
    readyMs = DEFAULT_READY_MS,
  } = options;
  const pending = new Map();
  let shown = false;
  let mode = "loading";
  let throttle = null;
  let showTimer = null;
  let hideTimer = null;
  let throttleTimer = null;
  let readyTimer = null;

  function snapshot() {
    return {
      shown,
      mode,
      labels: [...pending.values()].map((entry) => entry.label),
      throttle: throttle ? { ...throttle } : null,
    };
  }

  function emit() {
    onChange(snapshot());
  }

  function show() {
    if (shown) return;
    shown = true;
    emit();
  }

  function hide() {
    if (!shown) return;
    shown = false;
    mode = "loading";
    emit();
  }

  function start(key, label) {
    clearTimeout(hideTimer);
    hideTimer = null;
    clearTimeout(readyTimer);
    readyTimer = null;
    const entry = pending.get(key);
    if (entry) entry.count += 1;
    else pending.set(key, { label, count: 1 });
    if (shown && mode === "ready") mode = "loading";
    if (!shown && !showTimer) {
      showTimer = setTimeout(() => {
        showTimer = null;
        mode = "loading";
        show();
      }, showDelayMs);
    }
    emit();
  }

  function finish(key) {
    const entry = pending.get(key);
    if (!entry) return;
    entry.count -= 1;
    if (entry.count <= 0) pending.delete(key);
    if (!pending.size) {
      clearTimeout(showTimer);
      showTimer = null;
      if (shown) {
        clearTimeout(hideTimer);
        hideTimer = setTimeout(() => {
          hideTimer = null;
          hide();
        }, hideDelayMs);
      }
    }
    emit();
  }

  function noteThrottle(info) {
    throttle = {
      status: info.status === 503 ? 503 : 429,
      attempt: info.attempt,
      totalAttempts: info.totalAttempts,
      retrying: info.retrying !== false,
      retryAfter: info.retryAfter,
    };
    clearTimeout(throttleTimer);
    throttleTimer = setTimeout(() => {
      throttleTimer = null;
      throttle = null;
      emit();
    }, throttleMs);
    emit();
  }

  // Called once after boot so a user arriving on a slow server knows exactly
  // when the first complete view is on screen.
  function ready() {
    clearTimeout(showTimer);
    showTimer = null;
    clearTimeout(hideTimer);
    hideTimer = null;
    clearTimeout(readyTimer);
    if (pending.size) return;
    mode = "ready";
    shown = true;
    emit();
    readyTimer = setTimeout(() => {
      readyTimer = null;
      hide();
    }, readyMs);
  }

  return {
    start,
    finish,
    noteThrottle,
    ready,
    isPending: (key) => pending.has(key),
    snapshot,
  };
}
