import type {
  MobileBootstrapData,
  MobilePeerRepoEntry,
  MobileSpaceMember,
  MobileSpacePeer,
  MobileStationOption,
  MobileStationSubAgent,
  MobileSyncSpaceInfo,
  PairedHostRecord,
} from '../types';

export type EffectiveStationOption = MobileStationOption & {
  peerReady: boolean;
};

/**
 * Formats a concise status/load string for a desktop peer chip:
 * - offline -> "离线"
 * - online & 0 runs -> "空闲"
 * - online & activeRuns > 0 & maxConcurrency > 0 -> "activeRuns/maxConcurrency"
 * - online & activeRuns > 0 (legacy peer without maxConcurrency) -> "activeRuns"
 */
export function formatPeerLoadLabel(
  peer: Pick<MobileSpacePeer, 'online' | 'activeRuns' | 'maxConcurrency'>,
): string {
  if (!peer.online) return '离线';
  const runs = Math.max(0, Number(peer.activeRuns) || 0);
  if (runs === 0) return '空闲';
  if (typeof peer.maxConcurrency === 'number' && Number.isFinite(peer.maxConcurrency) && peer.maxConcurrency > 0) {
    return `${runs}/${peer.maxConcurrency}`;
  }
  return `${runs}`;
}

function mergePeerSubAgents(
  peerSubIds: string[] | undefined,
  bsSubAgents: MobileStationSubAgent[] | undefined,
): MobileStationSubAgent[] | undefined {
  if (!Array.isArray(peerSubIds) || peerSubIds.length === 0) {
    return bsSubAgents;
  }
  const bsById = new Map<string, MobileStationSubAgent>();
  for (const sa of bsSubAgents || []) {
    if (sa?.id) bsById.set(sa.id, sa);
  }
  return peerSubIds
    .map(id => String(id || '').trim())
    .filter(Boolean)
    .map((id, idx) => {
      const existing = bsById.get(id);
      if (existing) return existing;
      return { id, name: id, default: idx === 0 };
    });
}

/**
 * Resolves the station list to display for a chosen target peer:
 * - If the peer advertises non-empty `readyStations`, uses/annotates them as authoritative:
 *   ready stations on that peer come first (`peerReady: true`), while stations from
 *   `bootstrapStations` that are not ready on the peer are kept dimmed (`peerReady: false`).
 * - Falls back cleanly to `bootstrapStations` for older peers without `readyStations`.
 */
export function resolveEffectiveStationsForPeer(
  bootstrapStations: ReadonlyArray<MobileStationOption>,
  targetPeer?: MobileSpacePeer | null,
): EffectiveStationOption[] {
  const bsList = Array.isArray(bootstrapStations) ? bootstrapStations : [];
  const peerStations = targetPeer?.readyStations;
  if (!Array.isArray(peerStations) || peerStations.length === 0) {
    return bsList.map(st => ({ ...st, peerReady: Boolean(st.ready) }));
  }

  const bsById = new Map<string, MobileStationOption>();
  for (const st of bsList) {
    if (st?.id) bsById.set(st.id, st);
  }

  const readyOut: EffectiveStationOption[] = [];
  const unreadyOut: EffectiveStationOption[] = [];
  const seen = new Set<string>();

  for (const pst of peerStations) {
    const id = String(pst?.id || '').trim();
    if (!id || seen.has(id)) continue;
    seen.add(id);
    const bs = bsById.get(id);
    const isPeerReady = pst.ready !== false;
    const merged: EffectiveStationOption = {
      id,
      name: String(pst.name || bs?.name || id).trim() || id,
      ready: isPeerReady,
      defaultModel: pst.defaultModel || bs?.defaultModel,
      availableModels: bs?.availableModels,
      subAgents: mergePeerSubAgents(pst.subAgents, bs?.subAgents),
      peerReady: isPeerReady,
    };
    if (isPeerReady) {
      readyOut.push(merged);
    } else {
      unreadyOut.push(merged);
    }
  }

  for (const bs of bsList) {
    if (!bs?.id || seen.has(bs.id)) continue;
    seen.add(bs.id);
    unreadyOut.push({ ...bs, peerReady: false });
  }

  return [...readyOut, ...unreadyOut];
}

/**
 * Returns `currentStationId` if it is ready on the chosen peer; otherwise auto-switches
 * to the first peer-ready station (or first station if none are marked ready).
 */
export function pickValidStationIdForPeer(
  currentStationId: string,
  effectiveStations: ReadonlyArray<EffectiveStationOption>,
): string {
  if (!Array.isArray(effectiveStations) || effectiveStations.length === 0) return '';
  const cur = effectiveStations.find(s => s.id === currentStationId);
  if (cur && cur.peerReady) return cur.id;
  const firstReady = effectiveStations.find(s => s.peerReady);
  if (firstReady) return firstReady.id;
  return cur?.id || effectiveStations[0]?.id || '';
}

function deriveRepoDisplayName(canonicalId: string): string {
  const clean = String(canonicalId || '').trim().replace(/\/+$/, '').replace(/\.git$/i, '');
  if (!clean) return '';
  const segs = clean.split(/[/:]/).filter(Boolean);
  return segs[segs.length - 1] || clean;
}

/**
 * Resolves selectable cross-host repos from `peer.repoEntries` (preferred) or legacy `peer.mappedRepos`.
 */
export function resolvePeerRepoEntries(targetPeer?: MobileSpacePeer | null): MobilePeerRepoEntry[] {
  if (!targetPeer) return [];
  const out: MobilePeerRepoEntry[] = [];
  const seen = new Set<string>();
  if (Array.isArray(targetPeer.repoEntries) && targetPeer.repoEntries.length > 0) {
    for (const r of targetPeer.repoEntries) {
      const cid = String(r?.canonicalId || '').trim();
      if (!cid || seen.has(cid)) continue;
      seen.add(cid);
      out.push({
        canonicalId: cid,
        name: String(r.name || deriveRepoDisplayName(cid) || cid).trim(),
      });
    }
    return out;
  }
  if (Array.isArray(targetPeer.mappedRepos) && targetPeer.mappedRepos.length > 0) {
    for (const raw of targetPeer.mappedRepos) {
      const cid = String(raw || '').trim();
      if (!cid || seen.has(cid)) continue;
      seen.add(cid);
      out.push({
        canonicalId: cid,
        name: deriveRepoDisplayName(cid) || cid,
      });
    }
  }
  return out;
}

function lookupMemberAlias(
  memberAliases: Record<string, string> | null | undefined,
  idLower: string,
): string {
  if (!memberAliases || typeof memberAliases !== 'object' || !idLower) return '';
  for (const [k, v] of Object.entries(memberAliases)) {
    if (String(k || '').trim().toLowerCase() === idLower) {
      const clean = String(v || '').trim();
      if (clean) return clean;
    }
  }
  return '';
}

/**
 * Resolves a human-friendly host name for a `hostId` with strict custom-name priority:
 * 1) live `memberAliases[hostId]` (case-insensitive)
 * 2) live `peer.customName` / `peer.hostName` in `peers`
 * 3) fallback name string (e.g. stale `task.ownerHostName`) or fallback host record
 * 4) `hostId`
 */
export function resolvePeerHostName(
  hostId: string | undefined,
  peers?: ReadonlyArray<Pick<MobileSpacePeer, 'hostId' | 'hostName'> & { customName?: string }> | null,
  fallback?: string | { hostId?: string; hostName?: string } | null,
  memberAliases?: Record<string, string> | null,
): string {
  const id = String(hostId || '').trim();
  const fallbackStr = typeof fallback === 'string' ? fallback.trim() : '';
  if (!id) return fallbackStr;
  const idLower = id.toLowerCase();

  // 1) Live custom alias map ALWAYS takes highest priority
  const alias = lookupMemberAlias(memberAliases, idLower);
  if (alias) return alias;

  // 2) Live peer profile (customName -> hostName) beats stale task.ownerHostName
  if (Array.isArray(peers)) {
    const hit = peers.find(p => p && String(p.hostId || '').trim().toLowerCase() === idLower);
    const peerCustom = String(hit?.customName || '').trim();
    if (peerCustom) return peerCustom;
    const peerName = String(hit?.hostName || '').trim();
    if (peerName) return peerName;
  }

  // 3) Fallback name string or host record
  if (fallbackStr) return fallbackStr;
  if (fallback && typeof fallback === 'object') {
    const fbId = String(fallback.hostId || '').trim().toLowerCase();
    const fbName = String(fallback.hostName || '').trim();
    if (fbId && fbId === idLower && fbName) return fbName;
  }

  // 4) Raw hostId
  return id;
}

export interface RenameSyncMemberResponse {
  ok?: boolean;
  syncSpace?: MobileSyncSpaceInfo;
  syncStatus?: {
    hostId?: string;
    hostName?: string;
    memberAliases?: Record<string, string>;
    peers?: Array<{
      hostId: string;
      hostName?: string;
      customName?: string;
      role?: string;
      online?: boolean;
    }>;
    members?: MobileSpaceMember[];
  };
}

/**
 * Merges a `mobile.renameSyncMember` RPC response into `MobileBootstrapData` safely:
 * - Prefers typed `res.syncSpace` (returned by modern desktop `handleMobileRenameSyncMember`) when present.
 * - Falls back safely for older desktops returning only `res.syncStatus`: NEVER overwrites
 *   `prev.syncSpace.peers` with `res.syncStatus.peers` (which lacks self host, `routes`, `hostPubKey`,
 *   `readyStations`, and `repoEntries`); patches `hostName` & `customName` in place instead.
 * - When clearing an alias (`customName === ''`), cleanly reverts `hostName` to the member's
 *   original OS `hostName` and deletes the alias entry (even when Go `omitempty` omits empty maps).
 */
export function applyRenameSyncMemberToBootstrap(
  prev: MobileBootstrapData | null,
  hostId: string,
  customName: string,
  res?: RenameSyncMemberResponse | null,
): MobileBootstrapData | null {
  if (!prev) return prev;
  const cleanHostId = String(hostId || '').trim();
  const cleanName = String(customName || '').trim();
  const targetLower = cleanHostId.toLowerCase();
  if (!targetLower) return prev;

  const serverAliases = res?.syncSpace?.memberAliases ?? res?.syncStatus?.memberAliases;
  const nextAliases: Record<string, string> = serverAliases
    ? { ...serverAliases }
    : { ...(prev.syncSpace?.memberAliases || prev.memberAliases || {}) };
  if (!serverAliases) {
    for (const k of Object.keys(nextAliases)) {
      if (k.trim().toLowerCase() === targetLower) delete nextAliases[k];
    }
    if (cleanName) nextAliases[cleanHostId] = cleanName;
  }

  let nextSyncSpace: MobileSyncSpaceInfo | undefined = prev.syncSpace;
  let resolvedSelfHostName = '';

  if (res?.syncSpace) {
    nextSyncSpace = {
      ...(prev.syncSpace || {}),
      ...res.syncSpace,
      memberAliases: nextAliases,
    };
    if (prev.hostId.trim().toLowerCase() === targetLower) {
      const selfPeer = (nextSyncSpace.peers || []).find(
        p => p.hostId.trim().toLowerCase() === targetLower,
      );
      const selfMember = (nextSyncSpace.members || []).find(
        m => m.hostId.trim().toLowerCase() === targetLower,
      );
      resolvedSelfHostName =
        cleanName ||
        String(selfPeer?.hostName || res?.syncStatus?.hostName || selfMember?.hostName || '').trim();
    }
  } else if (prev.syncSpace) {
    const nextMembers: MobileSpaceMember[] | undefined = Array.isArray(res?.syncStatus?.members)
      ? res.syncStatus.members
      : prev.syncSpace.members?.map(m =>
          m.hostId.trim().toLowerCase() === targetLower
            ? { ...m, customName: cleanName || undefined }
            : m,
        );
    const matchedMember = nextMembers?.find(
      m => m.hostId.trim().toLowerCase() === targetLower,
    );
    const matchedStatusPeer = res?.syncStatus?.peers?.find(
      p => p.hostId.trim().toLowerCase() === targetLower,
    );
    const isSelfTarget = prev.hostId.trim().toLowerCase() === targetLower;
    const selfStatusName = isSelfTarget ? String(res?.syncStatus?.hostName || '').trim() : '';
    const revertedOsHostName = String(
      matchedMember?.hostName || selfStatusName || matchedStatusPeer?.hostName || '',
    ).trim();

    const nextPeers: MobileSpacePeer[] = (prev.syncSpace.peers || []).map(p => {
      if (p.hostId.trim().toLowerCase() !== targetLower) return p;
      return {
        ...p,
        hostName: cleanName || revertedOsHostName || p.hostName,
        customName: cleanName || undefined,
      };
    });

    nextSyncSpace = {
      ...prev.syncSpace,
      peers: nextPeers,
      ...(nextMembers ? { members: nextMembers } : {}),
      memberAliases: nextAliases,
    };

    if (isSelfTarget) {
      resolvedSelfHostName = cleanName || revertedOsHostName;
    }
  } else if (prev.hostId.trim().toLowerCase() === targetLower) {
    const matchedMember = res?.syncStatus?.members?.find(
      m => m.hostId.trim().toLowerCase() === targetLower,
    );
    resolvedSelfHostName =
      cleanName || String(res?.syncStatus?.hostName || matchedMember?.hostName || '').trim();
  }

  return {
    ...prev,
    ...(prev.hostId.trim().toLowerCase() === targetLower && resolvedSelfHostName
      ? { hostName: resolvedSelfHostName }
      : {}),
    memberAliases: nextAliases,
    ...(nextSyncSpace ? { syncSpace: nextSyncSpace } : {}),
  };
}

/**
 * Updates cached `PairedHostRecord[]` host display names after a member rename/alias clear.
 */
export function applyRenameSyncMemberToHosts(
  hosts: ReadonlyArray<PairedHostRecord>,
  hostId: string,
  customName: string,
  res?: RenameSyncMemberResponse | null,
  prevSyncSpace?: MobileSyncSpaceInfo | null,
): PairedHostRecord[] {
  const cleanName = String(customName || '').trim();
  const targetLower = String(hostId || '').trim().toLowerCase();
  if (!targetLower) return [...hosts];

  const matchedSpacePeer = res?.syncSpace?.peers?.find(
    p => p.hostId.trim().toLowerCase() === targetLower,
  );
  const matchedSpaceMem = res?.syncSpace?.members?.find(
    m => m.hostId.trim().toLowerCase() === targetLower,
  );
  const matchedStatusMem = res?.syncStatus?.members?.find(
    m => m.hostId.trim().toLowerCase() === targetLower,
  );
  const matchedStatusPeer = res?.syncStatus?.peers?.find(
    p => p.hostId.trim().toLowerCase() === targetLower,
  );
  const matchedPrevMem = prevSyncSpace?.members?.find(
    m => m.hostId.trim().toLowerCase() === targetLower,
  );

  return hosts.map(h => {
    if (h.hostId.trim().toLowerCase() !== targetLower) return h;
    const updatedName =
      cleanName ||
      String(
        matchedSpacePeer?.hostName ||
          matchedSpaceMem?.hostName ||
          matchedStatusMem?.hostName ||
          matchedStatusPeer?.hostName ||
          matchedPrevMem?.hostName ||
          h.hostName,
      ).trim() ||
      h.hostName;
    return { ...h, hostName: updatedName };
  });
}
