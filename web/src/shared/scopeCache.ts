// Feature-scoped caches register a clearer here. clearScope() aborts
// in-flight requests and clears all registered caches atomically.
const clearers = new Set<() => void>();

export function registerScopedCache(clearer: () => void): () => void {
  clearers.add(clearer);
  return () => clearers.delete(clearer);
}

export function clearScopedCaches(): void {
  for (const clear of clearers) {
    try {
      clear();
    } catch {
      // Cache clearing must never block scope reset.
    }
  }
}

export function resetScopedCacheRegistry(): void {
  clearers.clear();
}
