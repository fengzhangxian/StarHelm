import type { MobileTaskSummary } from '../types.ts';
import { parseDueMeta } from './widgetSync.ts';

const DUE_PREFIX = 'starhelm_due:';
const MAX_SCHEDULED_REMINDERS = 24;
const LOOKAHEAD_MS = 7 * 24 * 60 * 60 * 1000;

export interface ScheduledNotificationLike {
  identifier: string;
  content?: {
    title?: string | null;
    body?: string | null;
    data?: Record<string, unknown> | null;
  };
  trigger?: {
    value?: number;
    date?: number | Date;
    [k: string]: unknown;
  } | null;
}

export interface DueReminderNotificationsAPI {
  getPermissionsAsync(): Promise<{ status: string }>;
  getAllScheduledNotificationsAsync(): Promise<ScheduledNotificationLike[]>;
  cancelScheduledNotificationAsync(identifier: string): Promise<void>;
  scheduleNotificationAsync(request: {
    identifier: string;
    content: {
      title: string;
      body: string;
      sound: string;
      data: Record<string, unknown>;
    };
    trigger: {
      type: unknown;
      date: Date;
      channelId?: string;
    };
  }): Promise<unknown>;
  SchedulableTriggerInputTypes?: { DATE?: unknown };
}

export interface SyncDueRemindersDeps {
  platformOS?: string;
  now?: Date;
  notifications?: DueReminderNotificationsAPI;
  ensureChannels?: () => Promise<void>;
  alertChannelId?: string;
}

function loadRuntimeDeps(): SyncDueRemindersDeps | null {
  try {
    // eslint-disable-next-line @typescript-eslint/no-require-imports
    const rn = require('react-native');
    // eslint-disable-next-line @typescript-eslint/no-require-imports
    const Notifications = require('expo-notifications');
    // eslint-disable-next-line @typescript-eslint/no-require-imports
    const pushMod = require('../push/notifications');
    return {
      platformOS: rn?.Platform?.OS || 'web',
      notifications: Notifications,
      ensureChannels: pushMod?.ensureNotificationChannels,
      alertChannelId: pushMod?.CHANNEL_ALERTS || 'starhelm_alerts',
    };
  } catch {
    return null;
  }
}

function extractScheduledTriggerMinute(item: ScheduledNotificationLike): number | null {
  const dataMin = item.content?.data?.triggerMinute;
  if (typeof dataMin === 'number' && Number.isFinite(dataMin)) {
    return Math.floor(dataMin);
  }
  const trig = item.trigger;
  if (!trig || typeof trig !== 'object') return null;
  if (typeof trig.value === 'number' && Number.isFinite(trig.value)) {
    return Math.floor(trig.value / 60000);
  }
  if (trig.date instanceof Date && Number.isFinite(trig.date.getTime())) {
    return Math.floor(trig.date.getTime() / 60000);
  }
  if (typeof trig.date === 'number' && Number.isFinite(trig.date)) {
    return Math.floor(trig.date / 60000);
  }
  return null;
}

let lastScheduledSig = '';
let syncChain: Promise<void> = Promise.resolve();

export function resetDueRemindersCache(): void {
  lastScheduledSig = '';
}

/**
 * Schedules deterministic local due-date reminder notifications on Android/iOS so task reminders
 * fire reliably even when the user's host PC is asleep or offline.
 * Uses differential diffing against existing scheduled notifications and parallel Promise.all IPCs
 * (0 native calls when unchanged; only added/changed/removed entries cross the bridge).
 */
export function syncLocalDueReminders(
  tasks: MobileTaskSummary[],
  hostId?: string,
  depsOverride?: SyncDueRemindersDeps,
): Promise<void> {
  syncChain = syncChain
    .catch(() => {})
    .then(() => runSyncLocalDueReminders(tasks, hostId, depsOverride));
  return syncChain;
}

async function runSyncLocalDueReminders(
  tasks: MobileTaskSummary[],
  hostId?: string,
  depsOverride?: SyncDueRemindersDeps,
): Promise<void> {
  const deps = depsOverride || loadRuntimeDeps();
  if (!deps || !deps.notifications) return;
  const platformOS = deps.platformOS ?? 'android';
  if (platformOS === 'web') return;

  const now = deps.now || new Date();
  const nowMs = now.getTime();
  const normHostId = hostId || '';

  const desired: Array<{
    id: string;
    taskId: string;
    syncKey: string;
    title: string;
    body: string;
    triggerAt: Date;
    triggerMinute: number;
    dueLabel: string;
  }> = [];
  for (const t of tasks) {
    if (
      t.status === 'done' ||
      t.status === 'cancelled' ||
      t.status === 'shelved' ||
      String(t.status) === 'archived'
    ) {
      continue;
    }
    const meta = parseDueMeta(t.dueAt, now);
    if (!meta) continue;
    // Date-only deadlines trigger a calm 09:00 AM reminder; explicit clock times trigger at the deadline.
    const triggerAt = meta.hasTime
      ? meta.date
      : new Date(meta.date.getFullYear(), meta.date.getMonth(), meta.date.getDate(), 9, 0, 0, 0);
    const diff = triggerAt.getTime() - nowMs;
    if (diff < 30_000 || diff > LOOKAHEAD_MS) continue;
    desired.push({
      id: `${DUE_PREFIX}${t.id}`,
      taskId: t.id,
      syncKey: String(t.syncKey || '').trim(),
      title: t.title,
      body: `${t.title}${meta.label ? `（${meta.label}）` : ''}`,
      triggerAt,
      triggerMinute: Math.floor(triggerAt.getTime() / 60000),
      dueLabel: meta.label,
    });
  }

  desired.sort((a, b) => a.triggerAt.getTime() - b.triggerAt.getTime());
  const top = desired.slice(0, MAX_SCHEDULED_REMINDERS);
  const sig =
    normHostId +
    '|' +
    top.map(x => `${x.id}@${x.triggerMinute}:${x.syncKey}:${x.body}`).join('|');
  if (sig === lastScheduledSig) return;

  try {
    const notif = deps.notifications;
    const perm = await notif.getPermissionsAsync();
    if (perm.status !== 'granted') return;
    if (deps.ensureChannels) {
      await deps.ensureChannels();
    }

    const existing = await notif.getAllScheduledNotificationsAsync();
    const existingById = new Map<string, ScheduledNotificationLike>();
    for (const item of existing) {
      if (item?.identifier?.startsWith(DUE_PREFIX)) {
        existingById.set(item.identifier, item);
      }
    }

    const desiredIds = new Set<string>();
    const toCancel: string[] = [];
    const toSchedule: typeof top = [];

    for (const entry of top) {
      desiredIds.add(entry.id);
      const prev = existingById.get(entry.id);
      if (prev) {
        const prevMin = extractScheduledTriggerMinute(prev);
        const prevBody = String(prev.content?.body || '');
        const prevHostId = String(prev.content?.data?.hostId || '');
        const prevSyncKey = String(prev.content?.data?.syncKey || '');
        if (
          prevMin === entry.triggerMinute &&
          prevBody === entry.body &&
          prevHostId === normHostId &&
          prevSyncKey === entry.syncKey
        ) {
          // Exact match already scheduled — skip cancel + re-schedule IPC completely!
          continue;
        }
        toCancel.push(entry.id);
      }
      toSchedule.push(entry);
    }

    for (const id of existingById.keys()) {
      if (!desiredIds.has(id)) {
        toCancel.push(id);
      }
    }

    let allOk = true;

    if (toCancel.length > 0) {
      await Promise.all(
        toCancel.map(id =>
          notif.cancelScheduledNotificationAsync(id).catch(() => {
            allOk = false;
          }),
        ),
      );
    }

    if (toSchedule.length > 0) {
      const dateTriggerType = notif.SchedulableTriggerInputTypes?.DATE ?? 'date';
      const channelId = deps.alertChannelId || 'starhelm_alerts';
      await Promise.all(
        toSchedule.map(entry =>
          notif
            .scheduleNotificationAsync({
              identifier: entry.id,
              content: {
                title: '星舵 · 待办到期提醒',
                body: entry.body,
                sound: 'default',
                data: {
                  hostId: normHostId,
                  targetType: 'task',
                  targetId: entry.taskId,
                  syncKey: entry.syncKey,
                  triggerMinute: entry.triggerMinute,
                },
              },
              trigger: {
                type: dateTriggerType,
                date: entry.triggerAt,
                ...(platformOS === 'android' ? { channelId } : {}),
              },
            })
            .catch(() => {
              allOk = false;
            }),
        ),
      );
    }

    if (allOk) {
      lastScheduledSig = sig;
    }
  } catch {
    // Best-effort local notification scheduling
  }
}
