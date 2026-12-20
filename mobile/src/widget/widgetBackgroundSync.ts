import { deriveHostId } from '../crypto/e2ee';
import {
  enqueuePendingOutbox,
  getOrCreateDeviceIdentity,
  loadActiveHostId,
  loadHostCache,
  loadMailboxCursorCache,
  loadOfflineMailboxConfig,
  loadPairedHosts,
  loadPendingOutbox,
  removePendingOutbox,
  saveHostCache,
  saveMailboxCursorCache,
  upsertPairedHost,
} from '../storage/store';
import { ConnectClient } from '../transport/client';
import { applyMemberAliasesToPeers, OfflineMailboxClient } from '../transport/mailboxSync';
import { buildSpaceFailoverOrder, drainPendingOutbox } from '../transport/spaceRouter';
import type { MobileBootstrapData, MobileSpacePeer, MobileTaskSummary, PairedHostRecord, RouteCandidate } from '../types';
import { setDynamicStatutoryDays } from '../utils/lunar';
import {
  drainWidgetAndOfflineQueues,
  drainWidgetQueuesToOfflineMailbox,
  resolveOfflineWidgetPeers,
  syncTasksToHomeWidget,
} from './widgetSync';

export const WIDGET_SYNC_HEADLESS_TASK = 'StarHelmWidgetSyncTask';

let inFlightSync: Promise<void> | null = null;

function withTimeout<T>(promise: Promise<T>, ms: number, label: string): Promise<T> {
  return new Promise<T>((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error(`${label} timeout (${ms}ms)`)), ms);
    promise.then(
      val => {
        clearTimeout(timer);
        resolve(val);
      },
      err => {
        clearTimeout(timer);
        reject(err);
      },
    );
  });
}

async function syncFromSingleHost(
  host: PairedHostRecord,
  primaryHostId: string,
  allCandidates: PairedHostRecord[],
  identity: Awaited<ReturnType<typeof getOrCreateDeviceIdentity>>,
  reason: string,
  connectTimeoutMs = 8000,
): Promise<boolean> {
  const client = new ConnectClient({
    host,
    devicePriv: identity.priv,
    devicePub: identity.pub,
    devicePubB64: identity.pubB64,
    onRoutesUpdated: (routes: RouteCandidate[]) => {
      upsertPairedHost({ ...host, lastRoutes: routes }).catch(() => {});
    },
  });
  const peerClients = new Map<string, ConnectClient>();
  const getOrConnectPeerClient = async (targetHostId: string): Promise<ConnectClient | null> => {
    const cleanId = String(targetHostId || '').trim();
    if (!cleanId) return client;
    if (cleanId.toLowerCase() === host.hostId.toLowerCase()) return client;
    const peerHost = allCandidates.find(h => h.hostId.toLowerCase() === cleanId.toLowerCase());
    if (!peerHost) return null;
    const existing = peerClients.get(peerHost.hostId);
    if (existing) return existing;
    const pc = new ConnectClient({
      host: peerHost,
      devicePriv: identity.priv,
      devicePub: identity.pub,
      devicePubB64: identity.pubB64,
    });
    try {
      await withTimeout(pc.connect({ silent: true }), 5000, `widget-sync-peer(${peerHost.hostId})`);
      peerClients.set(peerHost.hostId, pc);
      return pc;
    } catch {
      try {
        pc.stop();
      } catch {}
      return null;
    }
  };

  try {
    await withTimeout(client.connect({ silent: true }), connectTimeoutMs, `widget-sync-connect(${reason}:${host.hostId})`);
    const cached = await loadHostCache(host.hostId).catch(() => null);
    let fallbackCached = null;
    if (!cached?.bootstrap && primaryHostId && primaryHostId !== host.hostId) {
      fallbackCached = await loadHostCache(primaryHostId).catch(() => null);
    }
    let effectiveBootstrap: MobileBootstrapData | undefined = cached?.bootstrap || fallbackCached?.bootstrap;
    if (!effectiveBootstrap) {
      effectiveBootstrap = await withTimeout(
        client.call<MobileBootstrapData>('mobile.bootstrap', {}),
        5000,
        'widget-sync-bootstrap',
      ).catch(() => undefined);
      if (effectiveBootstrap) {
        void saveHostCache(host.hostId, { bootstrap: effectiveBootstrap }).catch(() => {});
      }
    }
    const cachedStations = effectiveBootstrap?.stations || fallbackCached?.bootstrap?.stations;
    const cachedHolidays = effectiveBootstrap?.calendarHolidays || fallbackCached?.bootstrap?.calendarHolidays;
    const cachedPeers = effectiveBootstrap?.syncSpace?.peers || fallbackCached?.bootstrap?.syncSpace?.peers;
    const cachedMemberAliases =
      effectiveBootstrap?.syncSpace?.memberAliases ||
      effectiveBootstrap?.memberAliases ||
      fallbackCached?.bootstrap?.syncSpace?.memberAliases ||
      fallbackCached?.bootstrap?.memberAliases;
    if (cachedHolidays) {
      setDynamicStatutoryDays(cachedHolidays);
    }
    const defStation = cachedStations?.find(s => s.ready)?.id;
    // 1. Push any offline widget actions, quick-add drafts, and space pendingOutbox items
    await Promise.all([
      withTimeout(
        drainWidgetAndOfflineQueues(client, defStation, undefined, undefined, {
          activeHostId: host.hostId,
          getOrConnectPeerClient,
          onDispatchError: async ({ taskId, syncKey, stationId, targetHostId, clientRequestId }) => {
            await enqueuePendingOutbox({
              clientRequestId,
              action: 'mobile.dispatchTask',
              syncKey: syncKey || undefined,
              payload: {
                ...(taskId ? { taskId } : {}),
                ...(syncKey ? { syncKey } : {}),
                stationId,
                ...(targetHostId ? { targetHostId } : {}),
              },
              spaceId: host.spaceId,
              createdAt: Date.now(),
            });
          },
        }),
        18000,
        'widget-sync-drain',
      ).catch(() => {}),
      withTimeout(
        drainPendingOutbox(client, {
          load: loadPendingOutbox,
          remove: removePendingOutbox,
          enqueue: enqueuePendingOutbox,
          spaceId: host.spaceId,
          defaultStationId: defStation,
          activeHostId: host.hostId,
          getOrConnectPeerClient,
        }),
        8000,
        'widget-sync-outbox',
      ).catch(() => {}),
    ]);
    // 2. Pull the freshest task list and push to all 4 Android Home Screen Widgets + local cache
    const res = await withTimeout(
      client.call<{ tasks?: MobileTaskSummary[] }>('mobile.listTasks', {}),
      9000,
      'widget-sync-listTasks',
    );
    const tasks = Array.isArray(res?.tasks) ? res.tasks : null;
    if (tasks) {
      const callPreviewRpc = <T = unknown>(
        action: string,
        payload: Record<string, unknown> = {},
        opts?: { idempotent?: boolean; timeoutMs?: number },
      ): Promise<T> => client.call<T>(action, payload, opts);
      const saves: Promise<unknown>[] = [
        withTimeout(
          syncTasksToHomeWidget(tasks, cachedStations, {
            online: true,
            callPreviewRpc,
            awaitThumbnails: true,
            ...(cachedHolidays ? { holidays: cachedHolidays } : {}),
            ...(cachedPeers ? { peers: cachedPeers } : {}),
            ...(cachedMemberAliases ? { memberAliases: cachedMemberAliases } : {}),
          }),
          10_000,
          'widget-sync-push-home',
        ).catch(() => {}),
        saveHostCache(host.hostId, { tasks }).catch(() => {}),
      ];
      if (primaryHostId && primaryHostId !== host.hostId) {
        saves.push(saveHostCache(primaryHostId, { tasks }).catch(() => {}));
      }
      await Promise.all(saves);
      return true;
    }
    return false;
  } catch {
    return false;
  } finally {
    for (const pc of peerClients.values()) {
      try {
        pc.stop();
      } catch {
        // Ignore cleanup error
      }
    }
    try {
      client.stop();
    } catch {
      // Ignore cleanup error
    }
  }
}

async function runSyncOnce(reason: string): Promise<void> {
  try {
    const [hosts, activeId] = await Promise.all([loadPairedHosts(), loadActiveHostId()]);
    if (!hosts || hosts.length === 0) return;
    const candidates = buildSpaceFailoverOrder(hosts, activeId);
    if (candidates.length === 0) return;

    const primary = candidates[0];
    const identity = await getOrCreateDeviceIdentity();

    // Multi-host failover: cap combined offline-host connect attempts to 18s so the blind mailbox
    // fallback always retains a full 45s+ budget inside the 65s WorkManager HeadlessJS timeout.
    const HOST_FAILOVER_CONNECT_BUDGET_MS = 18_000;
    const failoverStartedAt = Date.now();
    for (const host of candidates) {
      if (
        host.hostId !== primary.hostId &&
        (host.mobileConnectEnabled === false || host.connectEnabled === false)
      ) {
        continue;
      }
      const remaining = HOST_FAILOVER_CONNECT_BUDGET_MS - (Date.now() - failoverStartedAt);
      if (remaining < 2500) break;
      const ok = await syncFromSingleHost(host, primary.hostId, candidates, identity, reason, Math.min(8000, remaining));
      if (ok) return;
    }

    // P3 opt-in fallback when ALL desktop hosts in the space are offline:
    // 1) Drain native widget creates & actions into blind OfflineMailboxClient FIRST
    // 2) Pull latest snapshot + incremental ops from blind mailbox with persisted cursor cache
    try {
      const mbCfg = await loadOfflineMailboxConfig();
      if (mbCfg?.enabled && mbCfg.epochKeyB64 && (!primary.spaceId || mbCfg.spaceId === primary.spaceId)) {
        const effectiveCfg = {
          ...mbCfg,
          mobileDeviceId: identity?.pub ? deriveHostId(identity.pub) : mbCfg.mobileDeviceId,
        };
        const mailbox = new OfflineMailboxClient({
          config: effectiveCfg,
          devicePriv: identity.priv,
          devicePub: identity.pub,
          devicePubB64: identity.pubB64,
        });
        const primaryCache = await loadHostCache(primary.hostId).catch(() => null);
        const primaryStations = primaryCache?.bootstrap?.stations;
        const defaultStationId = primaryStations?.find(s => s.ready)?.id;

        await withTimeout(
          drainWidgetQueuesToOfflineMailbox(mailbox, {
            cachedTasks: primaryCache?.tasks,
            defaultStationId,
            onDispatchFollowup: async ({ syncKey, stationId, targetHostId, clientRequestId }) => {
              await enqueuePendingOutbox({
                clientRequestId,
                action: 'mobile.dispatchTask',
                syncKey,
                payload: {
                  taskId: syncKey,
                  syncKey,
                  ...(stationId ? { stationId } : {}),
                  ...(targetHostId ? { targetHostId } : {}),
                },
                spaceId: primary.spaceId,
                createdAt: Date.now(),
              });
            },
          }),
          15_000,
          'widget-sync-mailbox-drain',
        ).catch(() => {});

        const cursorKey = `${effectiveCfg.spaceId || primary.spaceId || primary.hostId}:${effectiveCfg.epoch}:${effectiveCfg.mailboxKind}`;
        const cursorCache = await loadMailboxCursorCache(cursorKey).catch(() => null);
        const [snap, freshPeers] = await Promise.all([
          withTimeout(
            mailbox.fetchSnapshotTasks({
              cache: cursorCache,
              onCacheUpdate: async nextCache => {
                await saveMailboxCursorCache(cursorKey, nextCache).catch(() => {});
              },
            }),
            25_000,
            'widget-sync-mailbox',
          ),
          withTimeout(mailbox.fetchPeerProfiles(), 10_000, 'widget-sync-mailbox-peers').catch(
            () => [] as MobileSpacePeer[],
          ),
        ]);
        if (snap.tasks.length > 0) {
          const primaryHolidays = primaryCache?.bootstrap?.calendarHolidays;
          const offlineAliases =
            snap.memberAliases ||
            primaryCache?.bootstrap?.syncSpace?.memberAliases ||
            primaryCache?.bootstrap?.memberAliases;
          const offlinePeers = applyMemberAliasesToPeers(
            resolveOfflineWidgetPeers(freshPeers, primaryCache?.bootstrap?.syncSpace?.peers),
            offlineAliases,
          );
          if (primaryHolidays) {
            setDynamicStatutoryDays(primaryHolidays);
          }
          await Promise.all([
            syncTasksToHomeWidget(snap.tasks, primaryStations, {
              online: false,
              ...(primaryHolidays ? { holidays: primaryHolidays } : {}),
              ...(offlinePeers.length > 0 ? { peers: offlinePeers } : {}),
              ...(offlineAliases ? { memberAliases: offlineAliases } : {}),
            }),
            saveHostCache(primary.hostId, { tasks: snap.tasks }).catch(() => {}),
          ]);
        }
      }
    } catch {
      // Silent background failure — keep existing cached widget tasks intact
    }
  } catch {
    // Silent background failure — never propagate unhandled rejection to HeadlessJS
  }
}

let pendingResyncReason: string | null = null;

export async function runWidgetBackgroundSync(taskData?: { reason?: string }): Promise<void> {
  const reason = String(taskData?.reason || 'background');
  if (inFlightSync) {
    // Remember the latest mid-flight trigger (e.g. a widget_action tap) so it runs right after.
    pendingResyncReason = reason;
    return inFlightSync;
  }
  const job = (async () => {
    let pass = 1;
    try {
      await runSyncOnce(reason);
    } catch {
      // Defensive guard: never allow an unhandled rejection to escape HeadlessJS
    }
    while (pendingResyncReason && pass < 3) {
      const followUp = pendingResyncReason;
      pendingResyncReason = null;
      pass++;
      try {
        await runSyncOnce(followUp);
      } catch {
        // Defensive guard: never allow an unhandled rejection to escape HeadlessJS
      }
    }
  })().finally(() => {
    pendingResyncReason = null;
    if (inFlightSync === job) {
      inFlightSync = null;
    }
  });
  inFlightSync = job;
  return job;
}
