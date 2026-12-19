import type { PairedHostRecord } from '../types.ts';

export interface PushDeepLinkTarget {
  hostId: string;
  targetType: 'task' | 'codereview';
  targetId: string;
  spaceId?: string;
  syncKey?: string;
}

export interface PushHostResolution {
  hostId: string;
  host: PairedHostRecord | null;
  fallbackUsed: boolean;
}

export interface DeepLinkTaskCandidate {
  id: string;
  syncKey?: string;
}

/**
 * Matches a deep-link notification target against the current task list:
 * 1. Prefers exact match by local `targetId`.
 * 2. If not found, immediately falls back to matching by cross-host `syncKey`.
 */
export function findTaskForDeepLink<T extends DeepLinkTaskCandidate>(
  tasks: readonly T[],
  target: { targetId?: string; syncKey?: string },
): T | undefined {
  const cleanId = String(target.targetId || '').trim();
  const cleanSyncKey = String(target.syncKey || '').trim();
  if (cleanId) {
    const byId = tasks.find(t => t.id === cleanId);
    if (byId) return byId;
  }
  if (cleanSyncKey) {
    const bySyncKey = tasks.find(t => String(t.syncKey || '').trim() === cleanSyncKey);
    if (bySyncKey) return bySyncKey;
  }
  return undefined;
}

/**
 * Resolves which paired desktop host should handle a tapped push notification:
 * 1. When `activeHostId` is provided, currently online, belongs to the same Sync Space as the target,
 *    and the target is a task, stays on `activeHostId` in-place (avoiding unnecessary host switching,
 *    since desktop/mobile support live screen & in-place handoff within the same Space).
 * 2. Otherwise prefers `target.hostId` when it is currently online.
 * 3. If `target.hostId` is offline and belongs to a Sync Space (`target.spaceId` or matched host's `spaceId`),
 *    falls back to the least-busy online peer in the same `spaceId` (never crossing spaces).
 * 4. If no peer in the space is online, retains `target.hostId` (or space fallback) for cached read-only view.
 */
export function resolvePushTargetHost(
  target: PushDeepLinkTarget,
  hosts: PairedHostRecord[],
  onlineHostIds: Iterable<string>,
  activeHostId?: string,
): PushHostResolution {
  const onlineSet = onlineHostIds instanceof Set ? onlineHostIds : new Set(onlineHostIds);
  const targetHostId = String(target.hostId || '').trim();
  const matchedHost = targetHostId ? hosts.find(h => h.hostId === targetHostId) || null : null;
  const effectiveSpaceId = String(target.spaceId || matchedHost?.spaceId || '').trim();

  const cleanActiveHostId = String(activeHostId || '').trim();
  if (
    cleanActiveHostId &&
    target.targetType === 'task' &&
    effectiveSpaceId &&
    onlineSet.has(cleanActiveHostId)
  ) {
    const activeHost = hosts.find(h => h.hostId === cleanActiveHostId) || null;
    if (activeHost && activeHost.spaceId === effectiveSpaceId) {
      return {
        hostId: activeHost.hostId,
        host: activeHost,
        fallbackUsed: Boolean(targetHostId && activeHost.hostId !== targetHostId),
      };
    }
  }

  if (targetHostId && onlineSet.has(targetHostId)) {
    return {
      hostId: targetHostId,
      host: matchedHost,
      fallbackUsed: false,
    };
  }

  if (effectiveSpaceId) {
    const onlinePeers = hosts
      .filter(h => h.spaceId === effectiveSpaceId && h.hostId !== targetHostId && onlineSet.has(h.hostId))
      .sort((a, b) => (a.activeRuns ?? 0) - (b.activeRuns ?? 0));
    if (onlinePeers.length > 0) {
      return {
        hostId: onlinePeers[0].hostId,
        host: onlinePeers[0],
        fallbackUsed: true,
      };
    }
  }

  if (matchedHost) {
    return {
      hostId: matchedHost.hostId,
      host: matchedHost,
      fallbackUsed: false,
    };
  }

  if (effectiveSpaceId) {
    const anySpacePeer = hosts.find(h => h.spaceId === effectiveSpaceId) || null;
    if (anySpacePeer) {
      return {
        hostId: anySpacePeer.hostId,
        host: anySpacePeer,
        fallbackUsed: anySpacePeer.hostId !== targetHostId,
      };
    }
  }

  return {
    hostId: targetHostId,
    host: null,
    fallbackUsed: false,
  };
}
