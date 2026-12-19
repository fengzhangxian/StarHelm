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

/**
 * Resolves which paired desktop host should handle a tapped push notification:
 * 1. Prefers `target.hostId` when it is currently online.
 * 2. If `target.hostId` is offline and belongs to a Sync Space (`target.spaceId` or matched host's `spaceId`),
 *    falls back to the least-busy online peer in the same `spaceId` (never crossing spaces).
 * 3. If no peer in the space is online, retains `target.hostId` (or space fallback) for cached read-only view.
 */
export function resolvePushTargetHost(
  target: PushDeepLinkTarget,
  hosts: PairedHostRecord[],
  onlineHostIds: Iterable<string>,
): PushHostResolution {
  const onlineSet = onlineHostIds instanceof Set ? onlineHostIds : new Set(onlineHostIds);
  const targetHostId = String(target.hostId || '').trim();
  const matchedHost = targetHostId ? hosts.find(h => h.hostId === targetHostId) || null : null;

  if (targetHostId && onlineSet.has(targetHostId)) {
    return {
      hostId: targetHostId,
      host: matchedHost,
      fallbackUsed: false,
    };
  }

  const effectiveSpaceId = String(target.spaceId || matchedHost?.spaceId || '').trim();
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
