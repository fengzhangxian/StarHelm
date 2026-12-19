export const DEFAULT_ALERT_ID_TTL_MS = 60_000;
export const DEFAULT_FALLBACK_TTL_MS = 10_000;
export const DEFAULT_ALERT_DEDUP_MAX_ENTRIES = 200;

export interface AlertDedupInput {
  alertId?: string;
  event?: string;
  syncKey?: string;
  taskId?: string;
  title?: string;
}

export interface AlertDeduplicatorOptions {
  alertIdTtlMs?: number;
  fallbackTtlMs?: number;
  maxEntries?: number;
}

export interface OriginHostLabelOptions {
  activeHostId?: string;
  originHostId?: string;
  originHostName?: string;
}

/**
 * Builds a lightweight fallback debounce signature `event|syncKey|taskId|title`
 * for legacy or alertId-less events.
 */
export function buildFallbackAlertSignature(input: AlertDedupInput): string {
  const event = String(input.event || '').trim();
  const syncKey = String(input.syncKey || '').trim();
  const taskId = String(input.taskId || '').trim();
  const title = String(input.title || '').trim();
  return `${event}|${syncKey}|${taskId}|${title}`;
}

/**
 * Prefixes the alert body with the real origin computer name when a cross-host
 * alert was relayed from a different host than the currently connected activeHost.
 * Keeps the original clean format when triggered by the current active host.
 */
export function formatAlertBodyWithOriginHost(
  body: string,
  opts: OriginHostLabelOptions,
): string {
  const cleanBody = String(body || '').trim();
  const originHostId = String(opts.originHostId || '').trim();
  const activeHostId = String(opts.activeHostId || '').trim();
  const originHostName = String(opts.originHostName || '').trim();
  if (originHostId && originHostId !== activeHostId && originHostName) {
    const prefix = `来自 ${originHostName}`;
    if (!cleanBody) return prefix;
    if (cleanBody.startsWith(prefix)) return cleanBody;
    return `${prefix} · ${cleanBody}`;
  }
  return cleanBody;
}

/**
 * Lightweight sliding-window deduplicator for cross-host alerts:
 * - Events carrying `alertId`: deduplicated for 60s (default).
 * - Events without `alertId`: debounced via `event|syncKey|taskId|title` for 10s (default).
 * - Enforces a bounded capacity (default 200 entries) and automatically prunes expired items.
 */
export class AlertDeduplicator {
  private readonly entries = new Map<string, number>();
  private readonly alertIdTtlMs: number;
  private readonly fallbackTtlMs: number;
  private readonly maxEntries: number;

  constructor(opts: AlertDeduplicatorOptions = {}) {
    this.alertIdTtlMs =
      typeof opts.alertIdTtlMs === 'number' && opts.alertIdTtlMs > 0
        ? opts.alertIdTtlMs
        : DEFAULT_ALERT_ID_TTL_MS;
    this.fallbackTtlMs =
      typeof opts.fallbackTtlMs === 'number' && opts.fallbackTtlMs > 0
        ? opts.fallbackTtlMs
        : DEFAULT_FALLBACK_TTL_MS;
    this.maxEntries =
      typeof opts.maxEntries === 'number' && opts.maxEntries > 0
        ? Math.floor(opts.maxEntries)
        : DEFAULT_ALERT_DEDUP_MAX_ENTRIES;
  }

  /** Removes all entries whose TTL has elapsed at `nowMs`. */
  prune(nowMs = Date.now()): number {
    let removed = 0;
    for (const [key, expiresAt] of this.entries) {
      if (expiresAt <= nowMs) {
        this.entries.delete(key);
        removed++;
      }
    }
    return removed;
  }

  /**
   * Returns `true` if the alert has not been seen within its dedup window (and records it),
   * or `false` if it is a duplicate that should be suppressed.
   */
  shouldNotify(input: AlertDedupInput, nowMs = Date.now()): boolean {
    this.prune(nowMs);

    const cleanAlertId = String(input.alertId || '').trim();
    let key: string;
    let ttlMs: number;
    if (cleanAlertId) {
      key = `id:${cleanAlertId}`;
      ttlMs = this.alertIdTtlMs;
    } else {
      const sig = buildFallbackAlertSignature(input);
      if (sig === '|||') return true;
      key = `sig:${sig}`;
      ttlMs = this.fallbackTtlMs;
    }

    if (this.entries.has(key)) {
      return false;
    }

    while (this.entries.size >= this.maxEntries) {
      const oldestKey = this.entries.keys().next().value;
      if (oldestKey === undefined) break;
      this.entries.delete(oldestKey);
    }

    this.entries.set(key, nowMs + ttlMs);
    return true;
  }

  get size(): number {
    return this.entries.size;
  }

  clear(): void {
    this.entries.clear();
  }
}

export function createAlertDeduplicator(opts?: AlertDeduplicatorOptions): AlertDeduplicator {
  return new AlertDeduplicator(opts);
}
