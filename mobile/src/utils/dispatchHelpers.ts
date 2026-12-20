import type {
  MobilePeerRepoEntry,
  MobileSpacePeer,
  MobileStationOption,
  MobileStationSubAgent,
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
