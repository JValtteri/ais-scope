// Projected geometry only depends on the raw fix array and the incident-window
// signature used to classify sections. Playback refreshes vessel positions far
// more often than either of those changes, so keep the derived points next to
// the raw array instead of rebuilding them on every scene sync.

const cache = new WeakMap();

export function cachedProjection(source, key, build) {
  if (!source || typeof source !== "object") return build();
  const previous = cache.get(source);
  if (previous && previous.key === key) return previous.value;
  const value = build();
  cache.set(source, { key, value });
  return value;
}
