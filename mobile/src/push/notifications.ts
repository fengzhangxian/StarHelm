import { Platform } from 'react-native';
import * as Notifications from 'expo-notifications';
import type { ConnectClient } from '../transport/client';
import type { NotificationPrefs } from '../types';

export interface PushDeepLinkTarget {
  hostId: string;
  targetType: 'task' | 'codereview';
  targetId: string;
}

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

export async function registerPushTokenWithHost(
  client: ConnectClient,
  prefs: NotificationPrefs,
): Promise<{ token: string; channel: string }> {
  let token = '';
  let channel = Platform.OS === 'ios' ? 'apns' : Platform.OS === 'android' ? 'fcm' : 'none';
  if (Platform.OS !== 'web') {
    try {
      const perm = await Notifications.getPermissionsAsync();
      let status = perm.status;
      if (status !== 'granted') {
        const req = await Notifications.requestPermissionsAsync();
        status = req.status;
      }
      if (status === 'granted') {
        const expTok = await Notifications.getExpoPushTokenAsync().catch(() => null);
        if (expTok?.data) {
          token = expTok.data;
        } else {
          const devTok = await Notifications.getDevicePushTokenAsync().catch(() => null);
          if (devTok?.data) token = String(devTok.data);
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
  const sub = Notifications.addNotificationResponseReceivedListener(resp => {
    const data = resp.notification.request.content.data as Partial<PushDeepLinkTarget> | undefined;
    if (data?.hostId && data?.targetType) {
      onTarget({
        hostId: String(data.hostId),
        targetType: data.targetType === 'codereview' ? 'codereview' : 'task',
        targetId: String(data.targetId || ''),
      });
    }
  });
  return () => sub.remove();
}
