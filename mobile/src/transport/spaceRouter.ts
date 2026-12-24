import { normalizeRouteCandidate, normalizeRouteCandidates } from '../storage/spaceStore.ts';
import type {
  MobileSpacePeer,
  MobileSyncSpaceInfo,
  MobileTaskDetail,
  MobileTaskSummary,
  PairedHostRecord,
  PendingOutboxItem,
  RouteKind,
} from '../types.ts';

export const LIVE_CONTROL_ACTIONS = new Set<string>([
  'mobile.getTaskScreen',
  'mobile.getTaskDetail',
  'mobile.replyCheckpoint',
  'mobile.sendSteer',
  'mobile.sendTerminalInput',
  'mobile.cancelCurrentTurn',
  'mobile.abortTask',
  'mobile.adviseCheckpoint',
  'mobile.reviewRework',
  'mobile.reviewAccept',
  'mobile.enqueueMessage',
  'mobile.withdrawQueued',
  'mobile.feedLinkedContextToAgent',
  'mobile.attachImage',
  'mobile.previewLocalFile',
  'mobile.previewLocalImage',
  'mobile.previewInlineImage',
  'mobile.previewSourceMedia',
]);

export function isLiveControlAction(action: string): boolean {
  return LIVE_CONTROL_ACTIONS.has(String(action || '').trim());
}

const ROUTE_RANK: Record<RouteKind, number> = {
  lan: 0,
  tailscale: 1,
  relay: 2,
};

function bestRouteRank(peer: MobileSpacePeer): number {
  const routes = Array.isArray(peer.routes) ? peer.routes : [];
  if (routes.length === 0) return 9;
  let best = 9;
  for (const r of routes) {
    const normalized = normalizeRouteCandidate(r);
    if (!normalized) continue;
    const rank = ROUTE_RANK[normalized.kind] ?? 9;
    if (rank < best) best = rank;
  }
  return best;
}

function heartbeatMs(peer: MobileSpacePeer): number {
  if (!peer.lastHeartbeat) return 0;
  const ms = Date.parse(peer.lastHeartbeat);
  return Number.isNaN(ms) ? 0 : ms;
}

function peerLoadRatio(peer: MobileSpacePeer): number {
  const runs = Math.max(0, Number(peer.activeRuns) || 0);
  const cap =
    typeof peer.maxConcurrency === 'number' && Number.isFinite(peer.maxConcurrency) && peer.maxConcurrency > 0
      ? peer.maxConcurrency
      : 4;
  return runs / cap;
}

/**
 * Returns true when a space peer is both online and reachable for live Mobile Connect RPCs
 * (excludes sync-only peers where `mobileConnectEnabled === false` or `connectEnabled === false`).
 */
export function isPeerConnectReachable(
  p?: {
    hostId?: string;
    online?: boolean;
    connectEnabled?: boolean;
    mobileConnectEnabled?: boolean;
  } | null,
): boolean {
  return Boolean(
    p && p.hostId && p.online && p.mobileConnectEnabled !== false && p.connectEnabled !== false,
  );
}

/**
 * Recommends the best online Connect-reachable desktop peer for dispatching a new task:
 * ranks reachable online peers by load ratio (`activeRuns / (maxConcurrency || 4)`), tie-breaking by
 * fewer active runs, local route quality (LAN > Tailscale > Relay), and freshest heartbeat.
 */
export function recommendDispatchHost(peers: MobileSpacePeer[]): MobileSpacePeer | null {
  const online = (peers || []).filter(p => isPeerConnectReachable(p));
  if (online.length === 0) return null;
  const sorted = [...online].sort((a, b) => {
    const ratioDiff = peerLoadRatio(a) - peerLoadRatio(b);
    if (Math.abs(ratioDiff) > 1e-9) return ratioDiff;
    const runsDiff = (a.activeRuns ?? 0) - (b.activeRuns ?? 0);
    if (runsDiff !== 0) return runsDiff;
    const routeDiff = bestRouteRank(a) - bestRouteRank(b);
    if (routeDiff !== 0) return routeDiff;
    return heartbeatMs(b) - heartbeatMs(a);
  });
  return sorted[0] || null;
}

/**
 * Builds an ordered list of hosts for multi-host failover (e.g. home screen widget sync):
 * starts with the active host, followed by any remaining peers sharing the same `spaceId`
 * (preferring peers marked online with fewer active runs). Standalone hosts return `[primary]`.
 */
export function buildSpaceFailoverOrder(
  hosts: PairedHostRecord[],
  activeHostId: string,
): PairedHostRecord[] {
  if (!Array.isArray(hosts) || hosts.length === 0) return [];
  const primary = hosts.find(h => h.hostId === activeHostId) || hosts[0];
  if (!primary || !primary.hostId) return [];
  if (!primary.spaceId) return [primary];

  const others = hosts
    .filter(h => h.spaceId === primary.spaceId && h.hostId !== primary.hostId)
    .sort((a, b) => {
      if (Boolean(a.online) !== Boolean(b.online)) return a.online ? -1 : 1;
      return (a.activeRuns ?? 0) - (b.activeRuns ?? 0);
    });
  return [primary, ...others];
}

export interface SpaceFailoverResult {
  switchedToHostId: string | null;
  probedHostIds: string[];
  allPeersUnreachable: boolean;
  skippedByCooldown?: boolean;
}

/**
 * Probes same-space desktop peers in `buildSpaceFailoverOrder` order (excluding `activeHostId`
 * and peers with `mobileConnectEnabled === false` or `connectEnabled === false`) and returns
 * the first reachable peer ID.
 */
export async function attemptSpaceHostFailover(params: {
  hosts: PairedHostRecord[];
  activeHostId: string;
  probeHost: (host: PairedHostRecord) => Promise<boolean>;
  isCancelled?: () => boolean;
}): Promise<SpaceFailoverResult> {
  const order = buildSpaceFailoverOrder(params.hosts, params.activeHostId);
  const cleanActiveId = String(params.activeHostId || '').trim().toLowerCase();
  const candidates = order.filter(
    h =>
      Boolean(h && h.hostId) &&
      h.hostId.trim().toLowerCase() !== cleanActiveId &&
      h.mobileConnectEnabled !== false &&
      h.connectEnabled !== false,
  );
  if (candidates.length === 0) {
    return { switchedToHostId: null, probedHostIds: [], allPeersUnreachable: true };
  }
  const probedHostIds: string[] = [];
  for (const candidate of candidates) {
    if (params.isCancelled?.()) {
      return { switchedToHostId: null, probedHostIds, allPeersUnreachable: false };
    }
    probedHostIds.push(candidate.hostId);
    const reachable = await params.probeHost(candidate).catch(() => false);
    if (params.isCancelled?.()) {
      return { switchedToHostId: null, probedHostIds, allPeersUnreachable: false };
    }
    if (reachable) {
      return { switchedToHostId: candidate.hostId, probedHostIds, allPeersUnreachable: false };
    }
  }
  return { switchedToHostId: null, probedHostIds, allPeersUnreachable: true };
}

/**
 * Single-flight + cooldown-guarded failover controller for multi-host Sync Spaces:
 * - Prevents concurrent failover storms when `conn.state` transitions to `'offline'`.
 * - Probes other same-space desktop peers in `buildSpaceFailoverOrder` order and invokes
 *   `onSwitchHost(hostId)` as soon as a peer connects.
 * - If all peers fail (or none exist / cooldown skips probing while still offline), ALWAYS invokes
 *   `onAllOffline()` so the blind offline mailbox fallback is never deadlocked by stale `peers`.
 */
export class SpaceFailoverCoordinator {
  private readonly cooldownMs: number;
  private readonly nowFn: () => number;
  private inFlight: Promise<SpaceFailoverResult> | null = null;
  private lastAttemptAt = 0;

  constructor(opts?: { cooldownMs?: number; now?: () => number }) {
    this.cooldownMs = Math.max(0, opts?.cooldownMs ?? 12_000);
    this.nowFn = opts?.now ?? (() => Date.now());
  }

  public reset(): void {
    this.lastAttemptAt = 0;
  }

  public async handleOffline(params: {
    hosts: PairedHostRecord[];
    activeHostId: string;
    probeHost: (host: PairedHostRecord) => Promise<boolean>;
    onSwitchHost: (hostId: string) => void | Promise<void>;
    onAllOffline?: () => void | Promise<void>;
    isCancelled?: () => boolean;
  }): Promise<SpaceFailoverResult> {
    if (this.inFlight) {
      return this.inFlight;
    }
    const now = this.nowFn();
    if (this.lastAttemptAt > 0 && now - this.lastAttemptAt < this.cooldownMs) {
      if (!params.isCancelled?.() && params.onAllOffline) {
        await params.onAllOffline();
      }
      return {
        switchedToHostId: null,
        probedHostIds: [],
        allPeersUnreachable: true,
        skippedByCooldown: true,
      };
    }

    this.lastAttemptAt = now;
    const job = (async (): Promise<SpaceFailoverResult> => {
      const res = await attemptSpaceHostFailover({
        hosts: params.hosts,
        activeHostId: params.activeHostId,
        probeHost: params.probeHost,
        isCancelled: params.isCancelled,
      });
      if (params.isCancelled?.()) return res;
      if (res.switchedToHostId) {
        await params.onSwitchHost(res.switchedToHostId);
      } else if (res.allPeersUnreachable && params.onAllOffline) {
        await params.onAllOffline();
      }
      return res;
    })().finally(() => {
      if (this.inFlight === job) {
        this.inFlight = null;
      }
    });

    this.inFlight = job;
    return job;
  }
}

export interface SpaceRouteContext {
  task?: Partial<
    Pick<MobileTaskSummary | MobileTaskDetail, 'id' | 'syncKey' | 'ownerHostId' | 'ownerHostName' | 'targetHostId'>
  > | null;
  ownerHostId?: string;
  targetHostId?: string;
  preferredHostId?: string;
}

export interface SyncKeyLookupSources {
  selectedTask?: Pick<MobileTaskDetail, 'id' | 'syncKey'> | null;
  tasks?: ReadonlyArray<Pick<MobileTaskSummary, 'id' | 'syncKey'>> | null;
}

export function resolveSyncKeyForTaskId(
  taskId: string,
  ctx?: SpaceRouteContext,
  lookup?: SyncKeyLookupSources,
): string {
  const tid = String(taskId || '').trim();
  const ctxTask = ctx?.task;
  const ctxSk = String(ctxTask?.syncKey || '').trim();
  if (ctxSk && (!tid || !ctxTask?.id || ctxTask.id === tid)) {
    return ctxSk;
  }
  if (tid) {
    if (lookup?.selectedTask?.id === tid && String(lookup.selectedTask.syncKey || '').trim()) {
      return String(lookup.selectedTask.syncKey).trim();
    }
    if (Array.isArray(lookup?.tasks)) {
      const hit = lookup.tasks.find(t => t && t.id === tid && String(t.syncKey || '').trim());
      if (hit?.syncKey) return String(hit.syncKey).trim();
    }
  }
  return '';
}

/**
 * Automatically attaches `syncKey` (for single-task RPCs containing `taskId`) and `syncKeys`
 * (for batch/single `mobile.dispatchTask` containing `taskIds`) so cross-PC RPCs always resolve
 * to the exact task even when local SQLite task IDs differ between desktops.
 */
export function enrichSpaceRoutedPayload(
  action: string,
  payload: Record<string, unknown>,
  ctx?: SpaceRouteContext,
  lookup?: SyncKeyLookupSources,
): Record<string, unknown> {
  if (!payload || typeof payload !== 'object') return payload;
  const cleanAction = String(action || '').trim();
  let next: Record<string, unknown> | null = null;

  if (cleanAction === 'mobile.dispatchTask' && Array.isArray(payload.taskIds) && payload.taskIds.length > 0) {
    const taskIds = payload.taskIds;
    const existingSyncKeys = Array.isArray(payload.syncKeys) ? payload.syncKeys : [];
    const needsFill =
      existingSyncKeys.length !== taskIds.length ||
      existingSyncKeys.some(
        (sk, i) => !String(sk || '').trim() && Boolean(resolveSyncKeyForTaskId(String(taskIds[i] || ''), ctx, lookup)),
      );
    if (needsFill) {
      const filled = taskIds.map((rawId, idx) => {
        const existing = String(existingSyncKeys[idx] || '').trim();
        if (existing) return existing;
        return resolveSyncKeyForTaskId(String(rawId || ''), ctx, lookup);
      });
      next = { ...(next || payload), syncKeys: filled };
    }
  }

  const rawTaskId = typeof payload.taskId === 'string' ? payload.taskId.trim() : '';
  const rawSyncKey = typeof payload.syncKey === 'string' ? payload.syncKey.trim() : '';
  if (rawTaskId && !rawSyncKey) {
    const resolved = resolveSyncKeyForTaskId(rawTaskId, ctx, lookup);
    if (resolved) {
      next = { ...(next || payload), syncKey: resolved };
    }
  }

  return next || payload;
}

export function isMatchingTaskDetail(
  det: Pick<MobileTaskDetail, 'id' | 'syncKey'> | null | undefined,
  expected: { id?: string; syncKey?: string } | null | undefined,
): boolean {
  if (!det?.id || !expected) return false;
  const expId = String(expected.id || '').trim();
  if (expId && det.id === expId) return true;
  const detSk = String(det.syncKey || '').trim();
  const expSk = String(expected.syncKey || '').trim();
  return Boolean(detSk && expSk && detSk === expSk);
}

export function alignTaskDetailToLocalId(
  det: MobileTaskDetail,
  localTaskId?: string,
  fallbackSyncKey?: string,
): MobileTaskDetail {
  const cleanLocalId = String(localTaskId || '').trim();
  const cleanSyncKey = String(det.syncKey || fallbackSyncKey || '').trim();
  return {
    ...det,
    id: cleanLocalId || det.id,
    ...(cleanSyncKey ? { syncKey: cleanSyncKey } : {}),
  };
}

export interface SpaceRouteDecision {
  host: MobileSpacePeer | null;
  hostId: string;
  kind: 'ledger' | 'live_control' | 'dispatch';
  routedToOwner: boolean;
  fallbackUsed: boolean;
  handoffAvailable: boolean;
  reason: string;
}

export interface OutboxRpcClient {
  call<T = unknown>(
    action: string,
    payload?: Record<string, unknown>,
    opts?: { idempotent?: boolean; clientRequestId?: string; timeoutMs?: number },
  ): Promise<T>;
}

export interface OutboxDrainOptions {
  load: () => Promise<PendingOutboxItem[]>;
  remove: (idOrClientRequestId: string) => Promise<unknown>;
  enqueue?: (item: Omit<PendingOutboxItem, 'id'>) => Promise<unknown>;
  spaceId?: string;
  defaultStationId?: string;
  activeHostId?: string;
  getOrConnectPeerClient?: (targetHostId: string) => Promise<OutboxRpcClient | null>;
}

export interface OutboxDrainResult {
  drained: number;
  failed: number;
  remaining: number;
}

const activeDrains = new Map<string, Promise<OutboxDrainResult>>();

/**
 * Replays queued offline quick-create / comment / edit mutations with their original
 * `clientRequestId` once any host in the space comes online.
 */
export async function drainPendingOutbox(
  client: OutboxRpcClient,
  opts: OutboxDrainOptions,
): Promise<OutboxDrainResult> {
  const lockKey = String(opts.spaceId || '').trim() || '__global__';
  const existing = activeDrains.get(lockKey);
  if (existing) return existing;

  const job = (async (): Promise<OutboxDrainResult> => {
    const all = await opts.load();
    const candidates = all
      .filter(item => !opts.spaceId || !item.spaceId || item.spaceId === opts.spaceId)
      .sort((a, b) => (a.createdAt || 0) - (b.createdAt || 0));

    let drained = 0;
    let failed = 0;
    const createdTaskIdBySyncKey = new Map<string, string>();
    const failedEntityKeys = new Set<string>();
    const failedCreateEntityKeys = new Set<string>();

    for (const item of candidates) {
      const rawPayload = { ...(item.payload || {}) };
      const dispatchAfter = Boolean(rawPayload.dispatchAfter);
      const createTargetHostId =
        item.action === 'mobile.createTask' && typeof rawPayload.targetHostId === 'string'
          ? rawPayload.targetHostId.trim()
          : '';
      const createStationId =
        item.action === 'mobile.createTask' && typeof rawPayload.stationId === 'string'
          ? rawPayload.stationId.trim()
          : '';
      if ('dispatchAfter' in rawPayload) {
        delete rawPayload.dispatchAfter;
      }
      if (item.action === 'mobile.createTask' && 'targetHostId' in rawPayload) {
        delete rawPayload.targetHostId;
      }
      if (item.action === 'mobile.createTask' && 'stationId' in rawPayload) {
        delete rawPayload.stationId;
      }
      const itemSyncKey = String(
        item.syncKey ||
          (typeof rawPayload.syncKey === 'string' ? rawPayload.syncKey : '') ||
          (item.action === 'mobile.createTask' ? `local:mob_${item.clientRequestId}` : ''),
      ).trim();
      const rawTaskId = typeof rawPayload.taskId === 'string' ? rawPayload.taskId.trim() : '';
      const entityKeysForItem = new Set<string>();
      if (itemSyncKey) entityKeysForItem.add(itemSyncKey);
      if (rawTaskId) entityKeysForItem.add(rawTaskId);
      if (Array.isArray(rawPayload.taskIds)) {
        for (const id of rawPayload.taskIds) {
          if (typeof id === 'string' && id.trim()) {
            entityKeysForItem.add(id.trim());
          }
        }
      }

      let blockedByEarlierFailure = false;
      for (const k of entityKeysForItem) {
        if (failedEntityKeys.has(k)) {
          blockedByEarlierFailure = true;
          break;
        }
      }
      if (blockedByEarlierFailure) {
        failed++;
        continue;
      }

      if (itemSyncKey && !rawPayload.syncKey) {
        rawPayload.syncKey = itemSyncKey;
      }
      if (itemSyncKey && item.action !== 'mobile.createTask') {
        const createdTid = createdTaskIdBySyncKey.get(itemSyncKey);
        if (createdTid) {
          const curTid = typeof rawPayload.taskId === 'string' ? rawPayload.taskId.trim() : '';
          if (!curTid || curTid === itemSyncKey) {
            rawPayload.taskId = createdTid;
          }
        }
      }
      if (item.action === 'mobile.dispatchTask') {
        const curStation = typeof rawPayload.stationId === 'string' ? rawPayload.stationId.trim() : '';
        const defaultStation = typeof opts.defaultStationId === 'string' ? opts.defaultStationId.trim() : '';
        if (curStation) {
          rawPayload.stationId = curStation;
        } else if (defaultStation) {
          rawPayload.stationId = defaultStation;
        } else {
          for (const k of entityKeysForItem) {
            failedEntityKeys.add(k);
          }
          failed++;
          continue;
        }
      }
      const cleanActiveHostId = String(opts.activeHostId || '').trim();
      const dispatchTargetHostId =
        item.action === 'mobile.dispatchTask' && typeof rawPayload.targetHostId === 'string'
          ? rawPayload.targetHostId.trim()
          : '';
      const targetPeerHostId =
        item.action === 'mobile.createTask' && dispatchAfter && createTargetHostId
          ? createTargetHostId
          : dispatchTargetHostId;
      const shouldRouteToPeer = Boolean(
        targetPeerHostId &&
          opts.getOrConnectPeerClient &&
          (!cleanActiveHostId || targetPeerHostId.toLowerCase() !== cleanActiveHostId.toLowerCase()),
      );

      try {
        let effectiveClient: OutboxRpcClient = client;
        if (shouldRouteToPeer) {
          const peerClient = await opts.getOrConnectPeerClient!(targetPeerHostId);
          if (!peerClient) {
            throw new TargetPeerUnreachableError(
              targetPeerHostId,
              `目标电脑「${targetPeerHostId}」当前离线，已保留在待同步队列`,
            );
          }
          effectiveClient = peerClient;
        }
        const res = await effectiveClient.call<{ task?: { id: string; syncKey?: string }; id?: string }>(
          item.action,
          rawPayload,
          {
            idempotent: true,
            clientRequestId: item.clientRequestId,
            timeoutMs: 12_000,
          },
        );
        if (item.action === 'mobile.createTask') {
          const tid = res?.task?.id || res?.id;
          const createdSk = String(res?.task?.syncKey || itemSyncKey || '').trim();
          if (tid && createdSk) {
            createdTaskIdBySyncKey.set(createdSk, tid);
          }
          const dispatchStationId = createStationId || String(opts.defaultStationId || '').trim();
          if (dispatchAfter && (tid || createdSk) && dispatchStationId) {
            const dispatchPayload: Record<string, unknown> = {
              ...(tid ? { taskId: tid } : {}),
              ...(createdSk ? { syncKey: createdSk } : {}),
              stationId: dispatchStationId,
              ...(createTargetHostId ? { targetHostId: createTargetHostId } : {}),
            };
            try {
              await effectiveClient.call('mobile.dispatchTask', dispatchPayload, {
                idempotent: true,
                clientRequestId: `${item.clientRequestId}:dispatch`,
                timeoutMs: 12_000,
              });
            } catch (dispatchErr) {
              // Do NOT silently swallow dispatch errors: either persist a dedicated retryable
              // dispatch follow-up item (removing the completed create) or rethrow so the item stays retryable.
              if (opts.enqueue) {
                await opts.enqueue({
                  clientRequestId: `${item.clientRequestId}:dispatch`,
                  action: 'mobile.dispatchTask',
                  syncKey: createdSk || undefined,
                  payload: dispatchPayload,
                  spaceId: item.spaceId || opts.spaceId,
                  createdAt: Date.now(),
                });
                await opts.remove(item.clientRequestId);
                for (const k of entityKeysForItem) {
                  failedEntityKeys.add(k);
                }
                failed++;
                continue;
              }
              throw dispatchErr;
            }
          } else if (dispatchAfter && (tid || createdSk) && !dispatchStationId) {
            // Preserve the user's AI dispatch request when no default station is ready yet:
            // persist a retryable mobile.dispatchTask follow-up (omitting empty stationId)
            // and remove the completed createTask so createTask is not replayed.
            if (opts.enqueue) {
              const deferredDispatchPayload: Record<string, unknown> = {
                ...(tid ? { taskId: tid } : {}),
                ...(createdSk ? { syncKey: createdSk } : {}),
                ...(createTargetHostId ? { targetHostId: createTargetHostId } : {}),
              };
              await opts.enqueue({
                clientRequestId: `${item.clientRequestId}:dispatch`,
                action: 'mobile.dispatchTask',
                syncKey: createdSk || undefined,
                payload: deferredDispatchPayload,
                spaceId: item.spaceId || opts.spaceId,
                createdAt: item.createdAt || Date.now(),
              });
              await opts.remove(item.clientRequestId);
              for (const k of entityKeysForItem) {
                failedEntityKeys.add(k);
              }
              if (tid) failedEntityKeys.add(tid);
              if (createdSk) failedEntityKeys.add(createdSk);
              failed++;
              continue;
            }
            throw new Error('mobile.dispatchTask deferred: no default station ready yet');
          }
        }
        await opts.remove(item.clientRequestId);
        drained++;
      } catch (err) {
        const msg = err instanceof Error ? err.message : String(err);
        const targetsOfflineCreatedTask =
          itemSyncKey.startsWith('local:mob_') ||
          rawTaskId.startsWith('local:mob_') ||
          (Array.isArray(rawPayload.taskIds) &&
            rawPayload.taskIds.some(id => typeof id === 'string' && id.trim().startsWith('local:mob_')));
        let createFailedInPass = false;
        for (const k of entityKeysForItem) {
          if (failedCreateEntityKeys.has(k)) {
            createFailedInPass = true;
            break;
          }
        }
        // Keep ALL follow-up mutations targeting offline-created local:mob_* tasks or any entity whose
        // createTask failed in this pass so they are never permanently deleted on transient "not found".
        const isFreshOfflineFollowup =
          item.action !== 'mobile.createTask' && (targetsOfflineCreatedTask || createFailedInPass);
        // Drop unrecoverable "not found" items on close/edit for non-offline tasks so queue never blocks forever
        if (item.action !== 'mobile.createTask' && !isFreshOfflineFollowup && /不存在|not found/i.test(msg)) {
          await opts.remove(item.clientRequestId);
        } else {
          for (const k of entityKeysForItem) {
            failedEntityKeys.add(k);
            if (item.action === 'mobile.createTask') {
              failedCreateEntityKeys.add(k);
            }
          }
          failed++;
        }
      }
    }

    const left = await opts.load();
    return { drained, failed, remaining: left.length };
  })().finally(() => {
    if (activeDrains.get(lockKey) === job) {
      activeDrains.delete(lockKey);
    }
  });

  activeDrains.set(lockKey, job);
  return job;
}

/**
 * Smart transport router for a StarHelm Sync Space:
 * - Routes ledger ops (listTasks, createTask, editTask, closeTask, saveCodeReviewDraft, etc.)
 *   to the best reachable online host (preferring active or idle host).
 * - Routes live execution control ops (getTaskScreen, replyCheckpoint, sendSteer,
 *   cancelCurrentTurn, abortTask) directly to `task.ownerHostId` when online; falls back to
 *   another online peer with `handoffAvailable: true` when the owner is offline.
 * - Recommends the least-busy online desktop peer for new dispatches.
 */
export class SpaceRouter {
  private spaceId = '';
  private peers: MobileSpacePeer[] = [];
  private activeHostId = '';

  constructor(spaceInfo?: MobileSyncSpaceInfo | null, activeHostId = '') {
    this.updateSpace(spaceInfo, activeHostId);
  }

  public updateSpace(spaceInfo?: MobileSyncSpaceInfo | null, activeHostId?: string): void {
    this.spaceId = spaceInfo?.spaceId?.trim() || '';
    this.peers = Array.isArray(spaceInfo?.peers)
      ? spaceInfo.peers.map(p => ({
          ...p,
          routes: normalizeRouteCandidates(p?.routes),
        }))
      : [];
    if (typeof activeHostId === 'string') {
      this.activeHostId = activeHostId.trim();
    }
  }

  public setActiveHostId(hostId: string): void {
    this.activeHostId = String(hostId || '').trim();
  }

  public getSpaceId(): string {
    return this.spaceId;
  }

  public getPeers(): MobileSpacePeer[] {
    return [...this.peers];
  }

  public getOnlinePeers(): MobileSpacePeer[] {
    return this.peers.filter(p => isPeerConnectReachable(p));
  }

  public recommendDispatchHost(): MobileSpacePeer | null {
    return recommendDispatchHost(this.peers);
  }

  public pickBestLedgerHost(preferredHostId?: string): SpaceRouteDecision {
    const pref = String(preferredHostId || this.activeHostId || '').trim();
    const online = this.getOnlinePeers();
    if (online.length === 0) {
      return {
        host: null,
        hostId: '',
        kind: 'ledger',
        routedToOwner: false,
        fallbackUsed: false,
        handoffAvailable: false,
        reason: 'all_offline',
      };
    }

    if (pref) {
      const activeOnline = online.find(p => p.hostId === pref);
      if (activeOnline) {
        return {
          host: activeOnline,
          hostId: activeOnline.hostId,
          kind: 'ledger',
          routedToOwner: false,
          fallbackUsed: false,
          handoffAvailable: false,
          reason: 'active_host_online',
        };
      }
    }

    // Prefer best local route (LAN > Tailscale > Relay) and idle host (fewest activeRuns)
    const sorted = [...online].sort((a, b) => {
      const routeDiff = bestRouteRank(a) - bestRouteRank(b);
      if (routeDiff !== 0) return routeDiff;
      const runsDiff = (a.activeRuns ?? 0) - (b.activeRuns ?? 0);
      if (runsDiff !== 0) return runsDiff;
      return heartbeatMs(b) - heartbeatMs(a);
    });
    const best = sorted[0];
    return {
      host: best,
      hostId: best.hostId,
      kind: 'ledger',
      routedToOwner: false,
      fallbackUsed: Boolean(pref && pref !== best.hostId),
      handoffAvailable: false,
      reason: 'best_online_idle_peer',
    };
  }

  public routeAction(action: string, ctx?: SpaceRouteContext): SpaceRouteDecision {
    const cleanAction = String(action || '').trim();

    if (cleanAction === 'mobile.dispatchTask') {
      const targetId = String(ctx?.targetHostId || ctx?.task?.targetHostId || '').trim();
      if (targetId) {
        const target = this.peers.find(p => p.hostId === targetId);
        if (target && isPeerConnectReachable(target)) {
          return {
            host: target,
            hostId: target.hostId,
            kind: 'dispatch',
            routedToOwner: true,
            fallbackUsed: false,
            handoffAvailable: false,
            reason: 'target_host_online',
          };
        }
        if (this.peers.length > 0) {
          return {
            host: null,
            hostId: '',
            kind: 'dispatch',
            routedToOwner: false,
            fallbackUsed: false,
            handoffAvailable: false,
            reason: 'target_host_offline',
          };
        }
      }
      const recommended = this.recommendDispatchHost();
      if (recommended) {
        return {
          host: recommended,
          hostId: recommended.hostId,
          kind: 'dispatch',
          routedToOwner: false,
          fallbackUsed: false,
          handoffAvailable: false,
          reason: 'recommended_least_busy',
        };
      }
      return {
        host: null,
        hostId: '',
        kind: 'dispatch',
        routedToOwner: false,
        fallbackUsed: false,
        handoffAvailable: false,
        reason: 'all_offline',
      };
    }

    if (isLiveControlAction(cleanAction)) {
      const ownerId = String(ctx?.ownerHostId || ctx?.task?.ownerHostId || '').trim();
      if (ownerId) {
        const owner = this.peers.find(p => p.hostId === ownerId);
        if (owner && isPeerConnectReachable(owner)) {
          return {
            host: owner,
            hostId: owner.hostId,
            kind: 'live_control',
            routedToOwner: true,
            fallbackUsed: false,
            handoffAvailable: false,
            reason: 'owner_online',
          };
        }
        const fallback = this.pickBestLedgerHost(ctx?.preferredHostId);
        if (fallback.host) {
          return {
            host: fallback.host,
            hostId: fallback.hostId,
            kind: 'live_control',
            routedToOwner: false,
            fallbackUsed: true,
            handoffAvailable: true,
            reason: 'owner_offline_fallback',
          };
        }
        return {
          host: null,
          hostId: '',
          kind: 'live_control',
          routedToOwner: false,
          fallbackUsed: false,
          handoffAvailable: false,
          reason: 'all_offline',
        };
      }
      const ledger = this.pickBestLedgerHost(ctx?.preferredHostId);
      return { ...ledger, kind: 'live_control' };
    }

    return this.pickBestLedgerHost(ctx?.preferredHostId);
  }

  public drainPendingOutbox(
    client: OutboxRpcClient,
    opts: Omit<OutboxDrainOptions, 'spaceId'> & { spaceId?: string },
  ): Promise<OutboxDrainResult> {
    return drainPendingOutbox(client, {
      ...opts,
      spaceId: opts.spaceId ?? (this.spaceId || undefined),
    });
  }
}

export interface QuickCreateImageInput {
  name: string;
  mimeType: string;
  dataBase64: string;
}

export interface OnlineQuickCreateInput {
  title: string;
  description: string;
  startAt?: string;
  due: string;
  priority: number;
  images?: QuickCreateImageInput[];
  dispatchAfter?: boolean;
  targetHostId?: string;
  defaultStationId?: string;
}

export interface OnlineQuickCreateDeps {
  activeHostId: string;
  activeClient: OutboxRpcClient;
  getOrConnectPeerClient: (targetHostId: string) => Promise<OutboxRpcClient | null>;
  callSpaceRoutedDispatch?: (
    payload: Record<string, unknown>,
    ctx: SpaceRouteContext,
    opts?: { idempotent?: boolean; clientRequestId?: string; timeoutMs?: number },
  ) => Promise<unknown>;
  peerDisplayName?: (targetHostId: string) => string;
}

export interface OnlineQuickCreateResult {
  taskId: string;
  syncKey: string;
  routedToTargetPeer: boolean;
  targetHostId: string;
  dispatched: boolean;
}

export class TargetPeerUnreachableError extends Error {
  public readonly targetHostId: string;

  constructor(targetHostId: string, message: string) {
    super(message);
    this.name = 'TargetPeerUnreachableError';
    this.targetHostId = targetHostId;
  }
}

/**
 * Executes an online QuickCreate ("保存" / "保存并派发").
 * When `dispatchAfter` targets a non-active peer (`targetHostId !== activeHostId`, case-insensitive),
 * connects to that peer FIRST (before creating the task) and sends `mobile.createTask`, every
 * `mobile.attachImage`, and `mobile.dispatchTask` directly to that peer so the brand-new task and
 * attachments exist locally on the dispatching host. If the target peer cannot be reached, throws
 * `TargetPeerUnreachableError` without creating an orphaned task on the active host.
 */
export async function executeOnlineQuickCreate(
  input: OnlineQuickCreateInput,
  deps: OnlineQuickCreateDeps,
): Promise<OnlineQuickCreateResult> {
  const cleanTargetHostId = String(input.targetHostId || '').trim();
  const cleanActiveHostId = String(deps.activeHostId || '').trim();
  const isCrossHostDispatch = Boolean(
    input.dispatchAfter &&
      cleanTargetHostId &&
      cleanActiveHostId &&
      cleanTargetHostId.toLowerCase() !== cleanActiveHostId.toLowerCase(),
  );

  let createClient: OutboxRpcClient = deps.activeClient;
  if (isCrossHostDispatch) {
    const targetClient = await deps.getOrConnectPeerClient(cleanTargetHostId);
    if (!targetClient) {
      const peerLabel = deps.peerDisplayName?.(cleanTargetHostId) || cleanTargetHostId;
      throw new TargetPeerUnreachableError(
        cleanTargetHostId,
        `目标电脑「${peerLabel}」当前无法连接，未创建任务，请选择其他在线电脑或稍后重试`,
      );
    }
    createClient = targetClient;
  }

  const created = await createClient.call<{ task?: { id: string; syncKey?: string }; id?: string }>(
    'mobile.createTask',
    {
      title: input.title,
      description: input.description,
      startAt: input.startAt || '',
      due: input.due,
      priority: input.priority,
    },
    { idempotent: true },
  );
  const taskId = String(created?.task?.id || created?.id || '').trim();
  const syncKey = String(created?.task?.syncKey || '').trim();

  const uploadImages = Array.isArray(input.images) ? input.images : [];
  if (taskId && uploadImages.length > 0) {
    for (const img of uploadImages) {
      await createClient.call(
        'mobile.attachImage',
        {
          taskId,
          ...(syncKey ? { syncKey } : {}),
          name: img.name,
          mimeType: img.mimeType,
          dataBase64: img.dataBase64,
        },
        { idempotent: true },
      );
    }
  }

  let dispatched = false;
  if (input.dispatchAfter && taskId && input.defaultStationId) {
    const dispatchPayload: Record<string, unknown> = {
      taskId,
      ...(syncKey ? { syncKey } : {}),
      stationId: input.defaultStationId,
      ...(cleanTargetHostId ? { targetHostId: cleanTargetHostId } : {}),
    };
    if (isCrossHostDispatch) {
      await createClient.call('mobile.dispatchTask', dispatchPayload, { idempotent: true });
    } else if (deps.callSpaceRoutedDispatch) {
      await deps.callSpaceRoutedDispatch(
        dispatchPayload,
        { targetHostId: cleanTargetHostId || cleanActiveHostId || undefined },
        { idempotent: true },
      );
    } else {
      await createClient.call('mobile.dispatchTask', dispatchPayload, { idempotent: true });
    }
    dispatched = true;
  }

  return {
    taskId,
    syncKey,
    routedToTargetPeer: isCrossHostDispatch,
    targetHostId: isCrossHostDispatch ? cleanTargetHostId : cleanActiveHostId,
    dispatched,
  };
}
