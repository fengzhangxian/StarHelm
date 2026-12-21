import type * as ExpoNotifications from 'expo-notifications';
import type * as ExpoHaptics from 'expo-haptics';
import type { ConnectClient } from '../transport/client.ts';
import type { NotificationPrefs } from '../types.ts';
import {
  findTaskForDeepLink,
  resolvePushTargetHost,
  type DeepLinkTaskCandidate,
  type PushDeepLinkTarget,
  type PushHostResolution,
} from './routing.ts';

export {
  findTaskForDeepLink,
  resolvePushTargetHost,
  type DeepLinkTaskCandidate,
  type PushDeepLinkTarget,
  type PushHostResolution,
};

export const CHANNEL_ALERTS = 'starhelm_alerts_v1';
export const CHANNEL_ALERTS_SOUND_ONLY = 'starhelm_alerts_sound_only_v1';
export const CHANNEL_ALERTS_VIBE_ONLY = 'starhelm_alerts_vibe_only_v1';
export const CHANNEL_SILENT = 'starhelm_silent_v1';

export function selectAndroidAlertChannelId(playSound: boolean, playVibe: boolean): string {
  if (playSound && playVibe) return CHANNEL_ALERTS;
  if (playSound) return CHANNEL_ALERTS_SOUND_ONLY;
  if (playVibe) return CHANNEL_ALERTS_VIBE_ONLY;
  return CHANNEL_SILENT;
}

let channelsReady = false;

interface RNCompat {
  Platform?: { OS?: string };
  Vibration?: { vibrate: (pattern: number | number[]) => void };
}

function getReactNative(): RNCompat | null {
  try {
    // eslint-disable-next-line @typescript-eslint/no-require-imports
    return require('react-native') as RNCompat;
  } catch {
    return null;
  }
}

function getPlatformOS(): string {
  return getReactNative()?.Platform?.OS || 'web';
}

function getNotificationsModule(): typeof ExpoNotifications | null {
  try {
    // eslint-disable-next-line @typescript-eslint/no-require-imports
    return require('expo-notifications') as typeof ExpoNotifications;
  } catch {
    return null;
  }
}

function getHapticsModule(): typeof ExpoHaptics | null {
  try {
    // eslint-disable-next-line @typescript-eslint/no-require-imports
    return require('expo-haptics') as typeof ExpoHaptics;
  } catch {
    return null;
  }
}

export interface NotificationBehaviorDecision {
  shouldShowAlert: boolean;
  shouldShowBanner: boolean;
  shouldShowList: boolean;
  shouldPlaySound: boolean;
  shouldSetBadge: boolean;
}

export function isSilentWidgetSyncData(data: Record<string, unknown> | null | undefined): boolean {
  if (!data || typeof data !== 'object') return false;
  const silent = data.silent;
  const eventType = typeof data.eventType === 'string' ? data.eventType.trim() : '';
  return (
    silent === true ||
    silent === 'true' ||
    silent === '1' ||
    silent === 1 ||
    eventType === 'widget_sync'
  );
}

export function resolveNotificationBehavior(notification?: {
  request?: { content?: { data?: Record<string, unknown> | null } | null } | null;
} | null): NotificationBehaviorDecision {
  const data = notification?.request?.content?.data;
  if (isSilentWidgetSyncData(data)) {
    return {
      shouldShowAlert: false,
      shouldShowBanner: false,
      shouldShowList: false,
      shouldPlaySound: false,
      shouldSetBadge: false,
    };
  }
  return {
    shouldShowAlert: true,
    shouldShowBanner: true,
    shouldShowList: true,
    shouldPlaySound: true,
    shouldSetBadge: true,
  };
}

export function createNotificationHandler(): ExpoNotifications.NotificationHandler {
  return {
    handleNotification: async notification =>
      resolveNotificationBehavior(
        notification as {
          request?: { content?: { data?: Record<string, unknown> | null } | null } | null;
        },
      ),
  };
}

{
  const Notifications = getNotificationsModule();
  if (getPlatformOS() !== 'web' && Notifications?.setNotificationHandler) {
    Notifications.setNotificationHandler(createNotificationHandler());
  }
}

/**
 * Ensures Android 8+ high-importance notification channels exist with system sound + vibration
 * so local & remote notifications pop up as heads-up banners and play audible alerts immediately.
 */
export async function ensureNotificationChannels(): Promise<void> {
  const Notifications = getNotificationsModule();
  if (getPlatformOS() !== 'android' || channelsReady || !Notifications) return;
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
    await Notifications.setNotificationChannelAsync(CHANNEL_ALERTS_SOUND_ONLY, {
      name: '星舵提醒（仅声音）',
      importance: Notifications.AndroidImportance.MAX,
      sound: 'default',
      enableVibrate: false,
      lightColor: '#7A9BFF',
      lockscreenVisibility: Notifications.AndroidNotificationVisibility.PUBLIC,
    });
    await Notifications.setNotificationChannelAsync(CHANNEL_ALERTS_VIBE_ONLY, {
      name: '星舵提醒（仅震动）',
      importance: Notifications.AndroidImportance.MAX,
      sound: null,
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
  const platformOS = getPlatformOS();
  if (platformOS === 'web') return false;
  const { title, body, prefs, data, urgent = false, ignoreDnd = false } = params;
  if (!ignoreDnd && isInDndWindow(prefs.dndStart, prefs.dndEnd)) {
    return false;
  }

  const playSound = prefs.soundEnabled !== false;
  const playVibe = prefs.vibrateEnabled !== false;
  const triggerHapticFallback = () => {
    if (!playVibe) return;
    const Haptics = getHapticsModule();
    Haptics?.notificationAsync(
      urgent ? Haptics.NotificationFeedbackType.Warning : Haptics.NotificationFeedbackType.Success,
    ).catch(() => {});
  };

  const Notifications = getNotificationsModule();
  if (!Notifications) {
    triggerHapticFallback();
    return false;
  }

  try {
    await ensureNotificationChannels();
    const perm = await Notifications.getPermissionsAsync();
    let status = perm.status;
    if (status !== 'granted') {
      const req = await Notifications.requestPermissionsAsync();
      status = req.status;
    }
    if (status !== 'granted') {
      triggerHapticFallback();
      return false;
    }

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
        platformOS === 'android'
          ? { channelId: selectAndroidAlertChannelId(playSound, playVibe) }
          : null,
    });
    if (platformOS !== 'android') {
      triggerHapticFallback();
    }
    return true;
  } catch {
    triggerHapticFallback();
    return false;
  }
}

export type PushChannel = 'fcm' | 'apns' | 'expo' | 'none';

export interface RegisterPushDeps {
  platformOS?: string;
  notifications?: Pick<
    typeof ExpoNotifications,
    'getPermissionsAsync' | 'requestPermissionsAsync' | 'getDevicePushTokenAsync' | 'getExpoPushTokenAsync'
  > | null;
  ensureChannels?: () => Promise<void>;
}

export async function registerPushTokenWithHost(
  client: Pick<ConnectClient, 'call'>,
  prefs: NotificationPrefs,
  depsOverride?: RegisterPushDeps,
): Promise<{ token: string; channel: PushChannel }> {
  const platformOS = depsOverride?.platformOS ?? getPlatformOS();
  const Notifications =
    depsOverride && 'notifications' in depsOverride
      ? depsOverride.notifications
      : getNotificationsModule();
  const ensureChannels = depsOverride?.ensureChannels ?? ensureNotificationChannels;
  let token = '';
  let channel: PushChannel = 'none';
  if (platformOS !== 'web' && Notifications) {
    await ensureChannels();
    try {
      const perm = await Notifications.getPermissionsAsync();
      let status = perm.status;
      if (status !== 'granted') {
        const req = await Notifications.requestPermissionsAsync();
        status = req.status;
      }
      if (status === 'granted') {
        if (platformOS === 'android') {
          const devTok = await Notifications.getDevicePushTokenAsync().catch(() => null);
          const rawDev = devTok?.data ? String(devTok.data).trim() : '';
          if (rawDev) {
            token = rawDev;
            channel = 'fcm';
          } else {
            const expTok = await Notifications.getExpoPushTokenAsync().catch(() => null);
            const rawExp = expTok?.data ? String(expTok.data).trim() : '';
            if (rawExp) {
              token = rawExp;
              channel = 'expo';
            }
          }
        } else {
          const expTok = await Notifications.getExpoPushTokenAsync().catch(() => null);
          const rawExp = expTok?.data ? String(expTok.data).trim() : '';
          if (rawExp) {
            token = rawExp;
            channel = 'expo';
          } else {
            const devTok = await Notifications.getDevicePushTokenAsync().catch(() => null);
            const rawDev = devTok?.data ? String(devTok.data).trim() : '';
            if (rawDev) {
              token = rawDev;
              channel = platformOS === 'ios' ? 'apns' : 'fcm';
            }
          }
        }
      }
    } catch {
      token = '';
      channel = 'none';
    }
  }

  const effectiveChannel: PushChannel = token ? channel : 'none';
  await client.call('mobile.registerPush', {
    pushToken: token,
    platform: platformOS === 'ios' ? 'ios' : platformOS === 'android' ? 'android' : 'web',
    pushChannel: effectiveChannel,
    notifyCheckpoint: prefs.notifyCheckpoint,
    notifyDone: prefs.notifyDone,
    notifyCodeReview: prefs.notifyCodeReview,
    dndStart: prefs.dndStart,
    dndEnd: prefs.dndEnd,
  });

  return { token, channel: effectiveChannel };
}

export function subscribeNotificationReceived(
  onReceived: (data: Record<string, unknown>, silent: boolean) => void,
): () => void {
  const Notifications = getNotificationsModule();
  if (getPlatformOS() === 'web' || !Notifications?.addNotificationReceivedListener) return () => {};
  const sub = Notifications.addNotificationReceivedListener(notification => {
    const data = (notification?.request?.content?.data || {}) as Record<string, unknown>;
    onReceived(data, isSilentWidgetSyncData(data));
  });
  return () => sub.remove();
}

let lastHandledNotificationId = '';

export function subscribePushDeepLinks(
  onTarget: (target: PushDeepLinkTarget) => void,
): () => void {
  const Notifications = getNotificationsModule();
  if (getPlatformOS() === 'web' || !Notifications) return () => {};
  let disposed = false;
  const handleResp = (resp: ExpoNotifications.NotificationResponse | null | undefined) => {
    if (disposed) return;
    if (!resp) return;
    const id = String(resp.notification.request.identifier || '');
    if (id && id === lastHandledNotificationId) return;
    const data = resp.notification.request.content.data as Partial<PushDeepLinkTarget> | undefined;
    if (data?.targetType && (data?.hostId || data?.targetId || data?.syncKey)) {
      if (id) lastHandledNotificationId = id;
      const clearLastResp = (
        Notifications as unknown as { clearLastNotificationResponseAsync?: () => Promise<void> }
      ).clearLastNotificationResponseAsync;
      if (typeof clearLastResp === 'function') {
        void clearLastResp().catch(() => {});
      }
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
  return () => {
    disposed = true;
    sub.remove();
  };
}
