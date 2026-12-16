import * as Notifications from 'expo-notifications';
import { Platform } from 'react-native';
import { CHANNEL_ALERTS, ensureNotificationChannels } from '../push/notifications';
import type { MobileTaskSummary } from '../types';
import { parseDueMeta } from './widgetSync';

const DUE_PREFIX = 'starhelm_due:';
const MAX_SCHEDULED_REMINDERS = 24;
const LOOKAHEAD_MS = 7 * 24 * 60 * 60 * 1000;

let lastScheduledSig = '';
let syncChain: Promise<void> = Promise.resolve();

/**
 * Schedules deterministic local due-date reminder notifications on Android/iOS so task reminders
 * fire reliably even when the user's host PC is asleep or offline.
 * Serialized via syncChain to prevent concurrent cancel/schedule interleaving.
 */
export function syncLocalDueReminders(tasks: MobileTaskSummary[], hostId?: string): Promise<void> {
  syncChain = syncChain
    .catch(() => {})
    .then(() => runSyncLocalDueReminders(tasks, hostId));
  return syncChain;
}

async function runSyncLocalDueReminders(tasks: MobileTaskSummary[], hostId?: string): Promise<void> {
  if (Platform.OS === 'web') return;
  const now = new Date();
  const nowMs = now.getTime();

  const desired: Array<{ id: string; taskId: string; title: string; triggerAt: Date; dueLabel: string }> = [];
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
      title: t.title,
      triggerAt,
      dueLabel: meta.label,
    });
  }

  desired.sort((a, b) => a.triggerAt.getTime() - b.triggerAt.getTime());
  const top = desired.slice(0, MAX_SCHEDULED_REMINDERS);
  const sig =
    String(hostId || '') +
    '|' +
    top.map(x => `${x.id}@${Math.floor(x.triggerAt.getTime() / 60000)}:${x.title}`).join('|');
  if (sig === lastScheduledSig) return;

  try {
    const perm = await Notifications.getPermissionsAsync();
    if (perm.status !== 'granted') return;
    await ensureNotificationChannels();

    const existing = await Notifications.getAllScheduledNotificationsAsync();
    const desiredIds = new Set(top.map(x => x.id));

    for (const item of existing) {
      if (item.identifier.startsWith(DUE_PREFIX) && !desiredIds.has(item.identifier)) {
        await Notifications.cancelScheduledNotificationAsync(item.identifier).catch(() => {});
      }
    }

    for (const entry of top) {
      await Notifications.cancelScheduledNotificationAsync(entry.id).catch(() => {});
      await Notifications.scheduleNotificationAsync({
        identifier: entry.id,
        content: {
          title: '星舵 · 待办到期提醒',
          body: `${entry.title}${entry.dueLabel ? `（${entry.dueLabel}）` : ''}`,
          sound: 'default',
          data: {
            hostId: hostId || '',
            targetType: 'task',
            targetId: entry.taskId,
          },
        },
        trigger: {
          type: Notifications.SchedulableTriggerInputTypes.DATE,
          date: entry.triggerAt,
          ...(Platform.OS === 'android' ? { channelId: CHANNEL_ALERTS } : {}),
        },
      }).catch(() => {});
    }
    lastScheduledSig = sig;
  } catch {
    // Best-effort local notification scheduling
  }
}
