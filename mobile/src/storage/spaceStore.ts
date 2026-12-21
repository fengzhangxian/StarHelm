import { bytesToUtf8, decodeB64Url, randomToken } from '../crypto/e2ee.ts';
import type {
  MobileSpacePeer,
  MobileSyncSpaceInfo,
  OfflineMailboxConfig,
  PairedHostRecord,
  PendingOutboxItem,
  RouteCandidate,
  RouteCandidateInput,
  RouteKind,
} from '../types.ts';

export const KEY_PENDING_OUTBOX = 'starhelm_pending_outbox_v1';
export const KEY_OFFLINE_MAILBOX_META = 'starhelm_offline_mailbox_meta_v1';
export const KEY_OFFLINE_MAILBOX_EPOCH_KEY = 'starhelm_offline_mailbox_epoch_key_v1';
export const KEY_OFFLINE_MAILBOX_WEBDAV_PWD = 'starhelm_offline_mailbox_webdav_pwd_v1';

const storageKeyLocks = new Map<string, Promise<unknown>>();

/**
 * Serializes read-modify-write operations on the same AsyncStorage/KV key
 * so concurrent callers cannot clobber each other's updates.
 */
export function withStorageKeyLock<T>(key: string, fn: () => Promise<T>): Promise<T> {
  const prev = storageKeyLocks.get(key) ?? Promise.resolve();
  const run = prev.catch(() => undefined).then(() => fn());
  const tail = run.then(
    () => undefined,
    () => undefined,
  );
  storageKeyLocks.set(key, tail);
  tail.finally(() => {
    if (storageKeyLocks.get(key) === tail) {
      storageKeyLocks.delete(key);
    }
  });
  return run;
}

export interface SimpleKVStorage {
  getItem(key: string): Promise<string | null>;
  setItem(key: string, value: string): Promise<void>;
  removeItem(key: string): Promise<void>;
}

export interface SecretKVStorage {
  getSecret(key: string): Promise<string | null>;
  setSecret(key: string, value: string): Promise<void>;
  deleteSecret(key: string): Promise<void>;
}

const ROUTE_KIND_RANK: Record<RouteKind, number> = {
  lan: 0,
  tailscale: 1,
  relay: 2,
};

function defaultRoutePriority(kind: RouteKind): number {
  if (kind === 'lan') return 1;
  if (kind === 'tailscale') return 2;
  return 3;
}

function extractUrlParts(rawUrl: string): { host: string; pathname: string } {
  const trimmed = String(rawUrl || '').trim();
  try {
    const parsed = new URL(trimmed.includes('://') ? trimmed : `http://${trimmed}`);
    return {
      host: parsed.hostname.toLowerCase().replace(/^\[|\]$/g, ''),
      pathname: parsed.pathname || '',
    };
  } catch {
    const noScheme = trimmed.replace(/^[a-zA-Z][a-zA-Z0-9+.-]*:\/\//, '');
    const slashIdx = noScheme.indexOf('/');
    const hostPort = (slashIdx >= 0 ? noScheme.slice(0, slashIdx) : noScheme).toLowerCase();
    const pathname = slashIdx >= 0 ? noScheme.slice(slashIdx) : '';
    const host = hostPort.startsWith('[')
      ? hostPort.replace(/^\[([^\]]+)\].*$/, '$1')
      : hostPort.replace(/:\d+$/, '');
    return { host, pathname };
  }
}

export function inferRouteKind(baseUrl: string): RouteKind {
  const trimmed = String(baseUrl || '').trim();
  if (!trimmed) return 'relay';
  const { host, pathname } = extractUrlParts(trimmed);
  if (pathname.includes('/h/')) return 'relay';

  // Tailscale MagicDNS, CGNAT 100.64.0.0/10, or Tailscale IPv6 ULA fd7a:115c:a1e0::/48
  if (host.endsWith('.ts.net') || host.startsWith('fd7a:115c:a1e0:')) {
    return 'tailscale';
  }
  const ipv4Match = host.match(/^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/);
  if (ipv4Match) {
    const a = Number(ipv4Match[1]);
    const b = Number(ipv4Match[2]);
    if (a === 100 && b >= 64 && b <= 127) {
      return 'tailscale';
    }
    if (
      a === 10 ||
      a === 127 ||
      (a === 192 && b === 168) ||
      (a === 172 && b >= 16 && b <= 31) ||
      (a === 169 && b === 254)
    ) {
      return 'lan';
    }
  }
  if (host === 'localhost' || host === '::1' || host.endsWith('.local') || host.endsWith('.lan')) {
    return 'lan';
  }
  return 'relay';
}

export function normalizeRouteCandidate(
  raw: RouteCandidateInput | null | undefined,
): RouteCandidate | null {
  if (!raw) return null;
  if (typeof raw === 'string') {
    const baseUrl = raw.trim().replace(/\/+$/, '');
    if (!baseUrl) return null;
    const kind = inferRouteKind(baseUrl);
    return { kind, baseUrl, priority: defaultRoutePriority(kind) };
  }
  if (typeof raw === 'object') {
    const baseUrl = String(raw.baseUrl || '').trim().replace(/\/+$/, '');
    if (!baseUrl) return null;
    const kind: RouteKind =
      raw.kind === 'lan' || raw.kind === 'tailscale' || raw.kind === 'relay'
        ? raw.kind
        : inferRouteKind(baseUrl);
    const priority =
      typeof raw.priority === 'number' && Number.isFinite(raw.priority) && raw.priority > 0
        ? raw.priority
        : defaultRoutePriority(kind);
    return { kind, baseUrl, priority };
  }
  return null;
}

export function normalizeRouteCandidates(
  routes?: ReadonlyArray<RouteCandidateInput | null | undefined> | null,
): RouteCandidate[] {
  if (!Array.isArray(routes) || routes.length === 0) return [];
  const dedup = new Map<string, RouteCandidate>();
  for (const raw of routes) {
    const norm = normalizeRouteCandidate(raw);
    if (!norm) continue;
    const key = `${norm.kind}|${norm.baseUrl.replace(/\/+$/, '')}`;
    const prev = dedup.get(key);
    if (!prev || (norm.priority ?? 9) < (prev.priority ?? 9)) {
      dedup.set(key, norm);
    }
  }
  return Array.from(dedup.values()).sort((a, b) => {
    const kindDiff = (ROUTE_KIND_RANK[a.kind] ?? 9) - (ROUTE_KIND_RANK[b.kind] ?? 9);
    if (kindDiff !== 0) return kindDiff;
    return (a.priority ?? defaultRoutePriority(a.kind)) - (b.priority ?? defaultRoutePriority(b.kind));
  });
}

function stripRelayHostSuffix(baseUrl: string): string {
  const trimmed = String(baseUrl || '').trim().replace(/\/+$/, '');
  const idx = trimmed.indexOf('/h/');
  return idx >= 0 ? trimmed.slice(0, idx) : trimmed;
}

function derivePeerRelayUrl(
  peer: MobileSpacePeer,
  spaceInfo: MobileSyncSpaceInfo,
  fallbackRelayUrl: string,
): string {
  const relayRoute = normalizeRouteCandidates(peer.routes).find(r => r.kind === 'relay' && r.baseUrl);
  if (relayRoute) return stripRelayHostSuffix(relayRoute.baseUrl);
  if (spaceInfo.relayUrl) return String(spaceInfo.relayUrl).trim().replace(/\/+$/, '');
  return fallbackRelayUrl;
}

export function mergePeerRoutes(
  peer: Pick<MobileSpacePeer, 'hostId' | 'routes'>,
  existingRoutes: ReadonlyArray<RouteCandidateInput> | undefined,
  relayUrl: string,
): RouteCandidate[] {
  const incoming = normalizeRouteCandidates(peer.routes);
  const existing = normalizeRouteCandidates(existingRoutes);
  const base: RouteCandidate[] = incoming.length > 0 ? [...incoming] : [...existing];
  const cleanRelay = String(relayUrl || '').trim().replace(/\/+$/, '');
  if (cleanRelay && !base.some(r => r.kind === 'relay')) {
    base.push({
      kind: 'relay',
      baseUrl: `${cleanRelay}/h/${peer.hostId}`,
      priority: 3,
    });
  }
  return normalizeRouteCandidates(base);
}

function parseHeartbeatMs(hb?: string): number | undefined {
  if (!hb) return undefined;
  const ms = Date.parse(hb);
  return Number.isNaN(ms) ? undefined : ms;
}

/**
 * Reconciles locally paired hosts against the space peer manifest returned by `mobile.bootstrap`:
 * - Auto-discovers desktop peers sharing the same `spaceId` without re-scanning.
 * - Collapses previously individually-paired hosts that now belong to the same `spaceId`
 *   into unified space membership (deduplicating by hostId / hostPubKey).
 * - Leaves unrelated standalone hosts untouched for 100% backward compatibility.
 */
export function reconcileSpacePeers(
  hosts: PairedHostRecord[],
  spaceInfo?: MobileSyncSpaceInfo | null,
  sourceHostId?: string,
): PairedHostRecord[] {
  if (!spaceInfo || !spaceInfo.spaceId || !Array.isArray(spaceInfo.peers) || spaceInfo.peers.length === 0) {
    return hosts;
  }

  const spaceId = spaceInfo.spaceId.trim();
  if (!spaceId) return hosts;

  const peerById = new Map<string, MobileSpacePeer>();
  const peerByPub = new Map<string, MobileSpacePeer>();
  for (const p of spaceInfo.peers) {
    if (!p?.hostId) continue;
    peerById.set(p.hostId, p);
    if (p.hostPubKey) peerByPub.set(p.hostPubKey.trim(), p);
  }
  if (peerById.size === 0) return hosts;

  const seedHost =
    hosts.find(h => sourceHostId && h.hostId === sourceHostId) ||
    hosts.find(h => h.spaceId === spaceId) ||
    hosts.find(h => peerById.has(h.hostId) || (h.hostPubKey && peerByPub.has(h.hostPubKey.trim())));

  const sharedDeviceId = seedHost?.deviceId || '';
  const sharedRelayUrl =
    (spaceInfo.relayUrl || '').trim().replace(/\/+$/, '') ||
    (seedHost?.relayUrl || '').trim().replace(/\/+$/, '');

  const next: PairedHostRecord[] = [];
  const emittedHostIds = new Set<string>();
  const resolveAliasName = (hostId: string): string => {
    const aliases = spaceInfo.memberAliases;
    if (!aliases || typeof aliases !== 'object') return '';
    const targetLower = hostId.trim().toLowerCase();
    for (const [k, v] of Object.entries(aliases)) {
      if (String(k || '').trim().toLowerCase() === targetLower && String(v || '').trim()) {
        return String(v).trim();
      }
    }
    return '';
  };

  for (const existing of hosts) {
    const matchedPeer =
      peerById.get(existing.hostId) ||
      (existing.hostPubKey ? peerByPub.get(existing.hostPubKey.trim()) : undefined);

    if (matchedPeer) {
      if (emittedHostIds.has(matchedPeer.hostId)) {
        // Collapse duplicate legacy entries referencing the same physical host
        continue;
      }
      emittedHostIds.add(matchedPeer.hostId);
      const relayUrl = derivePeerRelayUrl(matchedPeer, spaceInfo, existing.relayUrl || sharedRelayUrl);
      const lastRoutes = mergePeerRoutes(matchedPeer, existing.lastRoutes, relayUrl);
      const hbMs = parseHeartbeatMs(matchedPeer.lastHeartbeat);
      const aliasName = resolveAliasName(matchedPeer.hostId);
      const customName = String(matchedPeer.customName || '').trim();
      const rawHostName = String(matchedPeer.hostName || '').trim();
      const reconciledExisting: PairedHostRecord = {
        ...existing,
        hostId: matchedPeer.hostId,
        hostName: aliasName || customName || rawHostName || existing.hostName || matchedPeer.hostId,
        hostPubKey: matchedPeer.hostPubKey || existing.hostPubKey,
        deviceId: existing.deviceId || sharedDeviceId,
        relayUrl,
        lastRoutes,
        lastConnectedAt: existing.lastConnectedAt || hbMs,
        spaceId,
        role: existing.role || 'desktop_admin',
        activeRuns: typeof matchedPeer.activeRuns === 'number' ? matchedPeer.activeRuns : existing.activeRuns ?? 0,
        online: Boolean(matchedPeer.online),
      };
      if (typeof matchedPeer.connectEnabled === 'boolean') {
        reconciledExisting.connectEnabled = matchedPeer.connectEnabled;
      }
      if (typeof matchedPeer.mobileConnectEnabled === 'boolean') {
        reconciledExisting.mobileConnectEnabled = matchedPeer.mobileConnectEnabled;
      }
      next.push(reconciledExisting);
      continue;
    }

    if (sourceHostId && existing.hostId === sourceHostId) {
      if (emittedHostIds.has(existing.hostId)) continue;
      emittedHostIds.add(existing.hostId);
      next.push({
        ...existing,
        spaceId,
        role: existing.role || 'desktop_admin',
        online: true,
      });
      continue;
    }

    // Previously belonged to this space but not currently listed in peers -> keep record as offline
    if (existing.spaceId === spaceId) {
      if (emittedHostIds.has(existing.hostId)) continue;
      emittedHostIds.add(existing.hostId);
      next.push({
        ...existing,
        online: false,
      });
      continue;
    }

    // Standalone host or host in a different space -> preserve untouched
    next.push(existing);
  }

  // Append newly discovered peers from the space manifest that were never individually paired
  for (const peer of spaceInfo.peers) {
    if (!peer?.hostId || emittedHostIds.has(peer.hostId)) continue;
    emittedHostIds.add(peer.hostId);
    const relayUrl = derivePeerRelayUrl(peer, spaceInfo, sharedRelayUrl);
    const lastRoutes = mergePeerRoutes(peer, undefined, relayUrl);
    const hbMs = parseHeartbeatMs(peer.lastHeartbeat);
    const aliasName = resolveAliasName(peer.hostId);
    const customName = String(peer.customName || '').trim();
    const rawHostName = String(peer.hostName || '').trim();
    const discoveredPeer: PairedHostRecord = {
      hostId: peer.hostId,
      hostName: aliasName || customName || rawHostName || peer.hostId,
      hostPubKey: peer.hostPubKey || '',
      deviceId: sharedDeviceId,
      relayUrl,
      lastRoutes,
      lastConnectedAt: hbMs,
      spaceId,
      role: 'desktop_admin',
      activeRuns: typeof peer.activeRuns === 'number' ? peer.activeRuns : 0,
      online: Boolean(peer.online),
    };
    if (typeof peer.connectEnabled === 'boolean') {
      discoveredPeer.connectEnabled = peer.connectEnabled;
    }
    if (typeof peer.mobileConnectEnabled === 'boolean') {
      discoveredPeer.mobileConnectEnabled = peer.mobileConnectEnabled;
    }
    next.push(discoveredPeer);
  }

  return next;
}

export type EnqueuePendingOutboxInput = Omit<PendingOutboxItem, 'id' | 'clientRequestId' | 'createdAt'> & {
  id?: string;
  clientRequestId?: string;
  createdAt?: number;
};

export async function loadPendingOutboxFromKV(kv: SimpleKVStorage): Promise<PendingOutboxItem[]> {
  try {
    const raw = await kv.getItem(KEY_PENDING_OUTBOX);
    if (!raw) return [];
    const parsed = JSON.parse(raw);
    if (!Array.isArray(parsed)) return [];
    return parsed.filter(
      (item): item is PendingOutboxItem =>
        Boolean(item && typeof item.id === 'string' && typeof item.clientRequestId === 'string' && typeof item.action === 'string'),
    );
  } catch {
    return [];
  }
}

export async function enqueuePendingOutboxToKV(
  kv: SimpleKVStorage,
  input: EnqueuePendingOutboxInput,
): Promise<PendingOutboxItem> {
  return withStorageKeyLock(KEY_PENDING_OUTBOX, async () => {
    const list = await loadPendingOutboxFromKV(kv);
    const clientRequestId = (input.clientRequestId || '').trim() || `outbox_${randomToken(10)}`;
    const existing = list.find(item => item.clientRequestId === clientRequestId);
    if (existing) {
      return existing;
    }
    const createdAt = typeof input.createdAt === 'number' ? input.createdAt : Date.now();
    const id = (input.id || '').trim() || `outbox_${createdAt}_${randomToken(4)}`;
    const rawPayload = { ...(input.payload || {}) };
    const resolvedSyncKey =
      String(input.syncKey || (typeof rawPayload.syncKey === 'string' ? rawPayload.syncKey : '')).trim() ||
      (input.action === 'mobile.createTask' ? `local:mob_${clientRequestId}` : '');
    if (resolvedSyncKey && !rawPayload.syncKey) {
      rawPayload.syncKey = resolvedSyncKey;
    }
    const entry: PendingOutboxItem = {
      id,
      clientRequestId,
      action: input.action,
      payload: rawPayload,
      ...(resolvedSyncKey ? { syncKey: resolvedSyncKey } : {}),
      ...(input.spaceId ? { spaceId: input.spaceId } : {}),
      createdAt,
    };
    await kv.setItem(KEY_PENDING_OUTBOX, JSON.stringify([...list, entry]));
    return entry;
  });
}

export async function removePendingOutboxFromKV(
  kv: SimpleKVStorage,
  idOrClientRequestId: string,
): Promise<PendingOutboxItem[]> {
  return withStorageKeyLock(KEY_PENDING_OUTBOX, async () => {
    const key = String(idOrClientRequestId || '').trim();
    const list = await loadPendingOutboxFromKV(kv);
    if (!key) return list;
    const remaining = list.filter(item => item.id !== key && item.clientRequestId !== key);
    if (remaining.length !== list.length) {
      await kv.setItem(KEY_PENDING_OUTBOX, JSON.stringify(remaining));
    }
    return remaining;
  });
}

interface StoredMailboxMeta {
  enabled: boolean;
  spaceId: string;
  epoch: number;
  mailboxKind: string;
  baseUrl: string;
  mobileDeviceId: string;
  webdavUsername?: string;
}

export async function loadOfflineMailboxConfigFromKV(
  kv: SimpleKVStorage,
  secrets: SecretKVStorage,
): Promise<OfflineMailboxConfig | null> {
  try {
    const raw = await kv.getItem(KEY_OFFLINE_MAILBOX_META);
    if (!raw) return null;
    const meta = JSON.parse(raw) as Partial<StoredMailboxMeta>;
    if (!meta || !meta.spaceId || !meta.baseUrl || !meta.mobileDeviceId) return null;
    const [epochKeyB64, webdavPassword] = await Promise.all([
      secrets.getSecret(KEY_OFFLINE_MAILBOX_EPOCH_KEY),
      secrets.getSecret(KEY_OFFLINE_MAILBOX_WEBDAV_PWD),
    ]);
    return {
      enabled: meta.enabled === true && Boolean(epochKeyB64),
      spaceId: String(meta.spaceId),
      epoch: typeof meta.epoch === 'number' && meta.epoch > 0 ? meta.epoch : 1,
      mailboxKind: String(meta.mailboxKind || 'relay'),
      baseUrl: String(meta.baseUrl),
      epochKeyB64: epochKeyB64 || '',
      mobileDeviceId: String(meta.mobileDeviceId),
      ...(meta.webdavUsername ? { webdavUsername: String(meta.webdavUsername) } : {}),
      ...(webdavPassword ? { webdavPassword } : {}),
    };
  } catch {
    return null;
  }
}

export async function saveOfflineMailboxConfigToKV(
  kv: SimpleKVStorage,
  secrets: SecretKVStorage,
  cfg: OfflineMailboxConfig | null,
): Promise<void> {
  if (!cfg || !cfg.enabled) {
    await Promise.all([
      kv.removeItem(KEY_OFFLINE_MAILBOX_META).catch(() => {}),
      secrets.deleteSecret(KEY_OFFLINE_MAILBOX_EPOCH_KEY).catch(() => {}),
      secrets.deleteSecret(KEY_OFFLINE_MAILBOX_WEBDAV_PWD).catch(() => {}),
    ]);
    return;
  }
  const meta: StoredMailboxMeta = {
    enabled: true,
    spaceId: cfg.spaceId.trim(),
    epoch: cfg.epoch > 0 ? cfg.epoch : 1,
    mailboxKind: (cfg.mailboxKind || 'relay').trim(),
    baseUrl: cfg.baseUrl.trim(),
    mobileDeviceId: cfg.mobileDeviceId.trim(),
    ...(cfg.webdavUsername ? { webdavUsername: cfg.webdavUsername } : {}),
  };
  await kv.setItem(KEY_OFFLINE_MAILBOX_META, JSON.stringify(meta));
  if (cfg.epochKeyB64) {
    await secrets.setSecret(KEY_OFFLINE_MAILBOX_EPOCH_KEY, cfg.epochKeyB64);
  } else {
    await secrets.deleteSecret(KEY_OFFLINE_MAILBOX_EPOCH_KEY).catch(() => {});
  }
  if (cfg.webdavPassword) {
    await secrets.setSecret(KEY_OFFLINE_MAILBOX_WEBDAV_PWD, cfg.webdavPassword);
  } else {
    await secrets.deleteSecret(KEY_OFFLINE_MAILBOX_WEBDAV_PWD).catch(() => {});
  }
}

interface RawSyncPairPayload {
  spaceId?: unknown;
  epoch?: unknown;
  epochKey?: unknown;
  epochKeyB64?: unknown;
  mailboxKind?: unknown;
  relayUrl?: unknown;
  webdavUrl?: unknown;
  baseUrl?: unknown;
  webdavUsername?: unknown;
  webdavPassword?: unknown;
  mobileDeviceId?: unknown;
}

/**
 * Parses a desktop `starhelm://sync-join?d=<base64url(json)>` pairing URI (or raw base64url/JSON payload)
 * into a ready-to-save `OfflineMailboxConfig` for opt-in all-desktops-offline blind mailbox access.
 */
export function parseSyncJoinUriToOfflineConfig(
  rawInput: string,
  mobileDeviceId?: string,
): OfflineMailboxConfig {
  const trimmed = String(rawInput || '').trim();
  if (!trimmed) {
    throw new Error('请输入同步配对串');
  }

  let jsonText = '';
  if (trimmed.startsWith('{')) {
    jsonText = trimmed;
  } else {
    let encoded = trimmed;
    const prefix = 'starhelm://sync-join';
    if (trimmed.toLowerCase().startsWith(prefix)) {
      const qIdx = trimmed.indexOf('?');
      if (qIdx < 0) {
        throw new Error('同步配对串缺少参数 d');
      }
      const query = trimmed.slice(qIdx + 1);
      const match = query.match(/(?:^|&)d=([^&]+)/);
      if (!match || !match[1]) {
        throw new Error('同步配对串缺少参数 d');
      }
      encoded = decodeURIComponent(match[1]);
    }
    try {
      jsonText = bytesToUtf8(decodeB64Url(encoded));
    } catch {
      throw new Error('无效的同步配对串（Base64 解码失败）');
    }
  }

  let payload: RawSyncPairPayload;
  try {
    payload = JSON.parse(jsonText) as RawSyncPairPayload;
  } catch {
    throw new Error('解析同步配对串失败（JSON 格式无效）');
  }
  if (!payload || typeof payload !== 'object') {
    throw new Error('解析同步配对串失败');
  }

  const spaceId = String(payload.spaceId || '').trim();
  const epochKeyB64 = String(payload.epochKey || payload.epochKeyB64 || '').trim();
  if (!spaceId || !epochKeyB64) {
    throw new Error('配对串缺少空间 ID 或加密密钥');
  }
  try {
    const keyBytes = decodeB64Url(epochKeyB64);
    if (keyBytes.length === 0) {
      throw new Error('empty key');
    }
  } catch {
    throw new Error('配对串中的空间密钥格式无效');
  }

  const rawEpoch = Number(payload.epoch);
  const epoch = Number.isFinite(rawEpoch) && rawEpoch > 0 ? Math.floor(rawEpoch) : 1;

  const relayUrl = String(payload.relayUrl || '').trim().replace(/\/+$/, '');
  const webdavUrl = String(payload.webdavUrl || '').trim().replace(/\/+$/, '');
  const genericBaseUrl = String(payload.baseUrl || '').trim().replace(/\/+$/, '');
  const rawKind = String(payload.mailboxKind || '').trim().toLowerCase();
  const mailboxKind = rawKind || (webdavUrl && !relayUrl ? 'webdav' : 'relay');
  const baseUrl =
    mailboxKind === 'webdav' ? webdavUrl || genericBaseUrl : relayUrl || genericBaseUrl;
  if (!baseUrl) {
    throw new Error('配对串缺少盲信箱服务地址');
  }

  const resolvedDeviceId =
    String(mobileDeviceId || payload.mobileDeviceId || 'mobile_client').trim() || 'mobile_client';
  const webdavUsername =
    typeof payload.webdavUsername === 'string' ? payload.webdavUsername.trim() : '';
  const webdavPassword =
    typeof payload.webdavPassword === 'string' ? payload.webdavPassword : '';

  return {
    enabled: true,
    spaceId,
    epoch,
    mailboxKind,
    baseUrl,
    epochKeyB64,
    mobileDeviceId: resolvedDeviceId,
    ...(webdavUsername ? { webdavUsername } : {}),
    ...(webdavPassword ? { webdavPassword } : {}),
  };
}
