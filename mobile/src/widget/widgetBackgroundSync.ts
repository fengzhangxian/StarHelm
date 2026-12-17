import {
  getOrCreateDeviceIdentity,
  loadActiveHostId,
  loadPairedHosts,
  saveHostCache,
  upsertPairedHost,
} from '../storage/store';
import { ConnectClient } from '../transport/client';
import type { MobileTaskSummary, RouteCandidate } from '../types';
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

async function runSyncOnce(reason: string): Promise<void> {
  const [hosts, activeId] = await Promise.all([loadPairedHosts(), loadActiveHostId()]);
  if (!hosts || hosts.length === 0) return;
  const host = hosts.find(h => h.hostId === activeId) || hosts[0];
  if (!host || !host.hostId) return;

  const identity = await getOrCreateDeviceIdentity();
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
    await withTimeout(client.connect({ silent: true }), 11000, `widget-sync-connect(${reason})`);
    // 1. Push any offline widget checkbox completions or quick-add drafts immediately to Desktop StarHelm
    await withTimeout(drainWidgetAndOfflineQueues(client), 6000, 'widget-sync-drain').catch(() => {});
    // 2. Pull the freshest task list and push to all 4 Android Home Screen Widgets + local cache
    const res = await withTimeout(
      client.call<{ tasks?: MobileTaskSummary[] }>('mobile.listTasks', {}),
      9000,
      'widget-sync-listTasks',
    );
    const tasks = Array.isArray(res?.tasks) ? res.tasks : null;
    if (tasks) {
      await Promise.all([
        syncTasksToHomeWidget(tasks),
        saveHostCache(host.hostId, { tasks }).catch(() => {}),
      ]);
    }
  } catch {
    // Silent background failure — keep existing cached widget tasks intact
  } finally {
    try {
      client.stop();
    } catch {
      // Ignore cleanup error
    }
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
