import type {
  AutomationRule,
  AutomationRun,
  CodeReviewItem,
  MobileBootstrapData,
  MobileTaskSummary,
} from '../types.ts';
import type { SimpleKVStorage } from './spaceStore.ts';

export const KEY_CACHE_PREFIX = 'starhelm_host_cache_v1_';
export const KEY_CACHE_SLICE_PREFIX = 'starhelm_host_cache_v2_';

export const HOST_CACHE_SLICES = ['bootstrap', 'tasks', 'codeReviews', 'automations', 'automationRuns'] as const;
export type HostCacheSliceKey = (typeof HOST_CACHE_SLICES)[number];

export interface HostLocalCache {
  bootstrap?: MobileBootstrapData;
  tasks?: MobileTaskSummary[];
  codeReviews?: CodeReviewItem[];
  automations?: AutomationRule[];
  automationRuns?: AutomationRun[];
  savedAt: number;
}

export interface HostCacheStore {
  loadHostCache(hostId: string): Promise<HostLocalCache | null>;
  saveHostCache(hostId: string, patch: Partial<HostLocalCache>): Promise<void>;
  clearHostCache(hostId?: string): void;
  getRemovalKeys(hostId: string): string[];
}

export function createHostCacheStore(kv: SimpleKVStorage): HostCacheStore {
  const hostCacheMem = new Map<string, HostLocalCache>();
  const hostCacheHydrated = new Set<string>();
  const hostCacheInFlight = new Map<string, Promise<HostLocalCache | null>>();
  const hostSliceSerializedMem = new Map<string, string>();
  const hostSlicePersistedRef = new Map<string, unknown>();

  function getRemovalKeys(hostId: string): string[] {
    return [
      KEY_CACHE_PREFIX + hostId,
      `${KEY_CACHE_SLICE_PREFIX}${hostId}_meta`,
      ...HOST_CACHE_SLICES.map(slice => `${KEY_CACHE_SLICE_PREFIX}${hostId}_${slice}`),
    ];
  }

  let clearGen = 0;

  function clearHostCache(hostId?: string): void {
    clearGen++;
    if (hostId) {
      hostCacheMem.delete(hostId);
      hostCacheHydrated.delete(hostId);
      hostCacheInFlight.delete(hostId);
      const prefix = `${KEY_CACHE_SLICE_PREFIX}${hostId}_`;
      for (const key of Array.from(hostSliceSerializedMem.keys())) {
        if (key.startsWith(prefix)) hostSliceSerializedMem.delete(key);
      }
      for (const key of Array.from(hostSlicePersistedRef.keys())) {
        if (key.startsWith(prefix)) hostSlicePersistedRef.delete(key);
      }
      return;
    }
    hostCacheMem.clear();
    hostCacheHydrated.clear();
    hostCacheInFlight.clear();
    hostSliceSerializedMem.clear();
    hostSlicePersistedRef.clear();
  }

  async function loadHostCache(hostId: string): Promise<HostLocalCache | null> {
    if (!hostId) return null;
    if (hostCacheHydrated.has(hostId)) {
      const cachedMem = hostCacheMem.get(hostId);
      if (cachedMem) return cachedMem;
    }
    const existingReq = hostCacheInFlight.get(hostId);
    if (existingReq) return existingReq;

    const startClearGen = clearGen;
    const job = (async (): Promise<HostLocalCache | null> => {
      try {
        const metaKey = `${KEY_CACHE_SLICE_PREFIX}${hostId}_meta`;
        const sliceKeys = HOST_CACHE_SLICES.map(s => `${KEY_CACHE_SLICE_PREFIX}${hostId}_${s}`);
        const keysToRead = [metaKey, ...sliceKeys];
        const pairs = await Promise.all(keysToRead.map(async k => [k, await kv.getItem(k)] as const));

        let hasV2 = false;
        let savedAt = 0;
        const out: HostLocalCache = { savedAt: 0 };
        if (pairs[0][1]) {
          hasV2 = true;
          try {
            const meta = JSON.parse(pairs[0][1]) as { savedAt?: number };
            if (typeof meta?.savedAt === 'number') savedAt = meta.savedAt;
          } catch {}
        }
        for (let i = 0; i < HOST_CACHE_SLICES.length; i++) {
          const slice = HOST_CACHE_SLICES[i];
          const raw = pairs[i + 1][1];
          if (!raw) continue;
          hasV2 = true;
          if (!hostSliceSerializedMem.has(pairs[i + 1][0])) {
            hostSliceSerializedMem.set(pairs[i + 1][0], raw);
          }
          try {
            const parsedSlice = JSON.parse(raw);
            (out as unknown as Record<string, unknown>)[slice] = parsedSlice;
            if (!hostSlicePersistedRef.has(pairs[i + 1][0])) {
              hostSlicePersistedRef.set(pairs[i + 1][0], parsedSlice);
            }
          } catch {}
        }

        const mergeWithPreHydrated = (diskCache: HostLocalCache | null): HostLocalCache | null => {
          if (clearGen !== startClearGen) return null;
          const preMem = hostCacheMem.get(hostId);
          if (!diskCache && !preMem) return null;
          const merged: HostLocalCache = {
            ...(diskCache || { savedAt: 0 }),
            ...(preMem || {}),
            savedAt: Math.max(diskCache?.savedAt || 0, preMem?.savedAt || 0) || Date.now(),
          };
          hostCacheMem.set(hostId, merged);
          hostCacheHydrated.add(hostId);
          return merged;
        };

        if (hasV2) {
          out.savedAt = savedAt || Date.now();
          return mergeWithPreHydrated(out);
        }

        // Transparent fallback to legacy monolithic v1 key
        const rawLegacy = await kv.getItem(KEY_CACHE_PREFIX + hostId);
        if (rawLegacy) {
          const parsed = JSON.parse(rawLegacy) as HostLocalCache;
          if (parsed && typeof parsed === 'object') {
            return mergeWithPreHydrated(parsed);
          }
        }
        return mergeWithPreHydrated(null);
      } catch {
        return hostCacheMem.get(hostId) || null;
      } finally {
        if (clearGen === startClearGen) {
          hostCacheInFlight.delete(hostId);
        }
      }
    })();

    hostCacheInFlight.set(hostId, job);
    return job;
  }

  async function saveHostCache(hostId: string, patch: Partial<HostLocalCache>): Promise<void> {
    if (!hostId || !patch || typeof patch !== 'object') return;
    const now = Date.now();
    const startClearGen = clearGen;
    const prevMem = hostCacheMem.get(hostId);
    const nextMem: HostLocalCache = { ...(prevMem || { savedAt: now }), ...patch, savedAt: now };
    hostCacheMem.set(hostId, nextMem);

    const writes: Promise<void>[] = [];
    for (const slice of HOST_CACHE_SLICES) {
      if (!(slice in patch)) continue;
      const val = (patch as Record<HostCacheSliceKey, unknown>)[slice];
      if (val === undefined) continue;
      const storageKey = `${KEY_CACHE_SLICE_PREFIX}${hostId}_${slice}`;
      if (hostSlicePersistedRef.get(storageKey) === val && hostSliceSerializedMem.has(storageKey)) {
        continue;
      }
      const serialized = JSON.stringify(val);
      if (hostSliceSerializedMem.get(storageKey) === serialized) {
        hostSlicePersistedRef.set(storageKey, val);
        continue;
      }
      writes.push(
        kv.setItem(storageKey, serialized).then(() => {
          if (clearGen === startClearGen) {
            hostSliceSerializedMem.set(storageKey, serialized);
            hostSlicePersistedRef.set(storageKey, val);
          }
        }),
      );
    }

    if (writes.length > 0) {
      writes.push(kv.setItem(`${KEY_CACHE_SLICE_PREFIX}${hostId}_meta`, JSON.stringify({ savedAt: now })));
      await Promise.all(writes);
    }
  }

  return {
    loadHostCache,
    saveHostCache,
    clearHostCache,
    getRemovalKeys,
  };
}
