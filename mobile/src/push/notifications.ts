import { Platform, Vibration } from 'react-native';
import * as Notifications from 'expo-notifications';
import * as Haptics from 'expo-haptics';
import type { ConnectClient } from '../transport/client';
import type { NotificationPrefs } from '../types';
import {
  findTaskForDeepLink,
  resolvePushTargetHost,
  type DeepLinkTaskCandidate,
  type PushDeepLinkTarget,
  type PushHostResolution,
} from './routing';

export {
  findTaskForDeepLink,
  resolvePushTargetHost,
  type DeepLinkTaskCandidate,
  type PushDeepLinkTarget,
  type PushHostResolution,
};

export const CHANNEL_ALERTS = 'starhelm_alerts_v1';
export const CHANNEL_SILENT = 'starhelm_silent_v1';

let channelsReady = false;

if (Platform.OS !== 'web') {
  Notifications.setNotificationHandler({
    handleNotification: async () => ({
      shouldShowAlert: true,
      shouldShowBanner: true,
      shouldShowList: true,
      shouldPlaySound: true,
      shouldSetBadge: true,
    }),
  });
}

/**
 * Ensures Android 8+ high-importance notification channels exist with system sound + vibration
 * so local & remote notifications pop up as heads-up banners and play audible alerts immediately.
 */
export async function ensureNotificationChannels(): Promise<void> {
  if (Platform.OS !== 'android' || channelsReady) return;
  try {
    await Notifications.setNotificationChannelAsync(CHANNEL_ALERTS, {
      name: '星舵任务与审批提醒',
      importance: Notifications.AndroidImportance.MAX,
      sound: 'default',
      enableVibrate: true,
      vibrationPattern: [0, 180, 90, 220],
      lightColor: '#7A9BFF',
      lockscreenVisibility: Notifications.AndroidNotificationVisibility.PUBLIC,
    });
    await Notifications.setNotificationChannelAsync(CHANNEL_SILENT, {
      name: '星舵静音通知',
      importance: Notifications.AndroidImportance.DEFAULT,
      sound: null,
      enableVibrate: false,
      lockscreenVisibility: Notifications.AndroidNotificationVisibility.PUBLIC,
    });
    channelsReady = true;
  } catch {}
}

/**
 * Returns true if `now` falls inside the user's configured HH:MM - HH:MM quiet hours (supports overnight ranges like 23:00-08:00).
 */
export function isInDndWindow(dndStart?: string, dndEnd?: string, now = new Date()): boolean {
  const parseMin = (s?: string): number | null => {
    const m = String(s || '').trim().match(/^(\d{1,2}):(\d{2})$/);
    if (!m) return null;
    const h = Number(m[1]);
    const mi = Number(m[2]);
    if (h < 0 || h > 23 || mi < 0 || mi > 59) return null;
    return h * 60 + mi;
  };
  const start = parseMin(dndStart);
  const end = parseMin(dndEnd);
  if (start === null || end === null || start === end) return false;
  const cur = now.getHours() * 60 + now.getMinutes();
  if (start < end) return cur >= start && cur < end;
  return cur >= start || cur < end;
}

/**
 * Triggers a native OS heads-up notification + audible chime + haptic vibration immediately
 * (works 100% locally over LAN/Relay WebSocket without requiring external Google FCM / APNs setup).
 */
export async function triggerLocalAlertNotification(params: {
  title: string;
  body: string;
  prefs: NotificationPrefs;
  data?: PushDeepLinkTarget;
  urgent?: boolean;
  ignoreDnd?: boolean;
}): Promise<boolean> {
  if (Platform.OS === 'web') return false;
  const { title, body, prefs, data, urgent = false, ignoreDnd = false } = params;
  if (!ignoreDnd && isInDndWindow(prefs.dndStart, prefs.dndEnd)) {
    return false;
  }

  const playSound = prefs.soundEnabled !== false;
  const playVibe = prefs.vibrateEnabled !== false;

  if (playVibe) {
    Haptics.notificationAsync(
      urgent ? Haptics.NotificationFeedbackType.Warning : Haptics.NotificationFeedbackType.Success,
    ).catch(() => {});
    if (Platform.OS === 'android') {
      try {
        Vibration.vibrate(urgent ? [0, 140, 80, 180] : 110);
      } catch {}
    }
  }

  try {
    await ensureNotificationChannels();
    const perm = await Notifications.getPermissionsAsync();
    let status = perm.status;
    if (status !== 'granted') {
      const req = await Notifications.requestPermissionsAsync();
      status = req.status;
    }
    if (status !== 'granted') return false;

    await Notifications.scheduleNotificationAsync({
      content: {
        title,
        body,
        sound: playSound ? 'default' : false,
        priority: urgent
          ? Notifications.AndroidNotificationPriority.MAX
          : Notifications.AndroidNotificationPriority.HIGH,
        data: data ? ({ ...data } as Record<string, unknown>) : undefined,
      },
      trigger:
        Platform.OS === 'android'
          ? { channelId: playSound ? CHANNEL_ALERTS : CHANNEL_SILENT }
          : null,
    });
    return true;
  } catch {
    return false;
  }
}

export async function registerPushTokenWithHost(
  client: ConnectClient,
  prefs: NotificationPrefs,
): Promise<{ token: string; channel: string }> {
  let token = '';
  let channel = Platform.OS === 'ios' ? 'apns' : Platform.OS === 'android' ? 'fcm' : 'none';
  if (Platform.OS !== 'web') {
    await ensureNotificationChannels();
    try {
      const perm = await Notifications.getPermissionsAsync();
      let status = perm.status;
      if (status !== 'granted') {
        const req = await Notifications.requestPermissionsAsync();
        status = req.status;
      }
      if (status === 'granted') {
        if (Platform.OS === 'android') {
          const devTok = await Notifications.getDevicePushTokenAsync().catch(() => null);
          if (devTok?.data) {
            token = String(devTok.data);
            channel = 'fcm';
          } else {
            const expTok = await Notifications.getExpoPushTokenAsync().catch(() => null);
            if (expTok?.data) token = expTok.data;
          }
        } else {
          const expTok = await Notifications.getExpoPushTokenAsync().catch(() => null);
          if (expTok?.data) {
            token = expTok.data;
          } else {
            const devTok = await Notifications.getDevicePushTokenAsync().catch(() => null);
            if (devTok?.data) token = String(devTok.data);
          }
        }
      }
    } catch {
      channel = 'none';
    }
  }

  await client.call('mobile.registerPush', {
    pushToken: token,
    platform: Platform.OS === 'ios' ? 'ios' : Platform.OS === 'android' ? 'android' : 'web',
    pushChannel: token ? channel : 'none',
    notifyCheckpoint: prefs.notifyCheckpoint,
    notifyDone: prefs.notifyDone,
    notifyCodeReview: prefs.notifyCodeReview,
    dndStart: prefs.dndStart,
    dndEnd: prefs.dndEnd,
  });

  return { token, channel };
}

export function subscribePushDeepLinks(
  onTarget: (target: PushDeepLinkTarget) => void,
): () => void {
  if (Platform.OS === 'web') return () => {};
  let lastHandledId = '';
  const handleResp = (resp: Notifications.NotificationResponse | null | undefined) => {
    if (!resp) return;
    const id = String(resp.notification.request.identifier || '');
    if (id && id === lastHandledId) return;
    const data = resp.notification.request.content.data as Partial<PushDeepLinkTarget> | undefined;
    if (data?.targetType && (data?.hostId || data?.targetId || data?.syncKey)) {
      if (id) lastHandledId = id;
      onTarget({
        hostId: String(data.hostId || ''),
        targetType: data.targetType === 'codereview' ? 'codereview' : 'task',
        targetId: String(data.targetId || ''),
        ...(data.spaceId ? { spaceId: String(data.spaceId) } : {}),
        ...(data.syncKey ? { syncKey: String(data.syncKey) } : {}),
      });
    }
  };
  void Notifications.getLastNotificationResponseAsync().then(handleResp).catch(() => {});
  const sub = Notifications.addNotificationResponseReceivedListener(handleResp);
  return () => sub.remove();
}
