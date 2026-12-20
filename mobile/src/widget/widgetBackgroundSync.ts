import { deriveHostId } from '../crypto/e2ee';
import {
  getOrCreateDeviceIdentity,
  loadActiveHostId,
  loadHostCache,
  loadOfflineMailboxConfig,
  loadPairedHosts,
  loadPendingOutbox,
  removePendingOutbox,
  saveHostCache,
  upsertPairedHost,
} from '../storage/store';
import { ConnectClient } from '../transport/client';
import { OfflineMailboxClient } from '../transport/mailboxSync';
import { buildSpaceFailoverOrder, drainPendingOutbox } from '../transport/spaceRouter';
import type { MobileTaskSummary, PairedHostRecord, RouteCandidate } from '../types';
import { setDynamicStatutoryDays } from '../utils/lunar';
import { drainWidgetAndOfflineQueues, syncTasksToHomeWidget } from './widgetSync';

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
  identity: Awaited<ReturnType<typeof getOrCreateDeviceIdentity>>,
  reason: string,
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

  try {
    await withTimeout(client.connect({ silent: true }), 9000, `widget-sync-connect(${reason}:${host.hostId})`);
    const cached = await loadHostCache(host.hostId).catch(() => null);
    const cachedStations = cached?.bootstrap?.stations;
    const cachedHolidays = cached?.bootstrap?.calendarHolidays;
    if (cachedHolidays) {
      setDynamicStatutoryDays(cachedHolidays);
    }
    const defStation = cachedStations?.find(s => s.ready)?.id;
    // 1. Push any offline widget actions, quick-add drafts, and space pendingOutbox items
    await Promise.all([
      withTimeout(drainWidgetAndOfflineQueues(client, defStation), 18000, 'widget-sync-drain').catch(() => {}),
      withTimeout(
        drainPendingOutbox(client, {
          load: loadPendingOutbox,
          remove: removePendingOutbox,
          spaceId: host.spaceId,
          defaultStationId: defStation,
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
      const saves: Promise<unknown>[] = [
        syncTasksToHomeWidget(tasks, cachedStations, cachedHolidays ? { holidays: cachedHolidays } : undefined),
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
    try {
      client.stop();
    } catch {
      // Ignore cleanup error
    }
  }
}

async function runSyncOnce(reason: string): Promise<void> {
  const [hosts, activeId] = await Promise.all([loadPairedHosts(), loadActiveHostId()]);
  if (!hosts || hosts.length === 0) return;
  const candidates = buildSpaceFailoverOrder(hosts, activeId);
  if (candidates.length === 0) return;

  const primary = candidates[0];
  const identity = await getOrCreateDeviceIdentity();

  // Multi-host failover: try primary host first, then automatically fall back to remaining space peers
  for (const host of candidates) {
    const ok = await syncFromSingleHost(host, primary.hostId, identity, reason);
    if (ok) return;
  }

  // P3 opt-in fallback when ALL desktop hosts in the space are offline: read latest snapshot directly from blind mailbox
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
      const snap = await withTimeout(
        mailbox.fetchLatestTasksFromSnapshots(),
        10_000,
        'widget-sync-mailbox',
      );
      if (snap.tasks.length > 0) {
        const primaryCache = await loadHostCache(primary.hostId).catch(() => null);
        const primaryHolidays = primaryCache?.bootstrap?.calendarHolidays;
        if (primaryHolidays) {
          setDynamicStatutoryDays(primaryHolidays);
        }
        await Promise.all([
          syncTasksToHomeWidget(
            snap.tasks,
            primaryCache?.bootstrap?.stations,
            primaryHolidays ? { holidays: primaryHolidays } : undefined,
          ),
          saveHostCache(primary.hostId, { tasks: snap.tasks }).catch(() => {}),
        ]);
      }
    }
  } catch {
    // Silent background failure — keep existing cached widget tasks intact
  }
}

export async function runWidgetBackgroundSync(taskData?: { reason?: string }): Promise<void> {
  const reason = String(taskData?.reason || 'background');
  if (inFlightSync) {
    return inFlightSync;
  }
  const job = runSyncOnce(reason).finally(() => {
    if (inFlightSync === job) {
      inFlightSync = null;
    }
  });
  inFlightSync = job;
  return job;
}
