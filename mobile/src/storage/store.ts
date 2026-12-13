import AsyncStorage from '@react-native-async-storage/async-storage';
import * as SecureStore from 'expo-secure-store';
import { decodeB64Url, encodeB64Url, generateEd25519Keypair } from '../crypto/e2ee';
import { isValidThemePreference } from '../theme';
import { DEFAULT_TYPOGRAPHY, normalizeTypographyPrefs } from '../typography';
import type {
  AutomationRule,
  AutomationRun,
  CodeReviewItem,
  MobileBootstrapData,
  MobileFeaturePrefs,
  MobileTaskSummary,
  NotificationPrefs,
  PairedHostRecord,
  ThemePreference,
  TypographyPrefs,
  UpdatePrefs,
} from '../types';

const KEY_DEVICE_PRIV = 'starhelm_device_ed25519_priv_v1';
const KEY_DEVICE_PUB = 'starhelm_device_ed25519_pub_v1';
const KEY_HOSTS = 'starhelm_paired_hosts_v1';
const KEY_ACTIVE_HOST = 'starhelm_active_host_v1';
const KEY_THEME = 'starhelm_theme_pref_v1';
const KEY_TYPOGRAPHY = 'starhelm_typography_v1';
const KEY_UPDATE_PREFS = 'starhelm_update_prefs_v1';
const KEY_NOTIF = 'starhelm_notif_prefs_v1';
const KEY_FEATURE_PREFS = 'starhelm_feature_prefs_v1';
const KEY_CACHE_PREFIX = 'starhelm_host_cache_v1_';

export const DEFAULT_FEATURE_PREFS: MobileFeaturePrefs = {
  aiSplitEnabled: false,
  codeReviewEnabled: false,
};

export interface DeviceIdentity {
  pub: Uint8Array;
  priv: Uint8Array;
  pubB64: string;
}

export interface HostLocalCache {
  bootstrap?: MobileBootstrapData;
  tasks?: MobileTaskSummary[];
  codeReviews?: CodeReviewItem[];
  automations?: AutomationRule[];
  automationRuns?: AutomationRun[];
  savedAt: number;
}

export async function getOrCreateDeviceIdentity(): Promise<DeviceIdentity> {
  try {
    const [privB64, pubB64] = await Promise.all([
      SecureStore.getItemAsync(KEY_DEVICE_PRIV),
      SecureStore.getItemAsync(KEY_DEVICE_PUB),
    ]);
    if (privB64 && pubB64) {
      return {
        priv: decodeB64Url(privB64),
        pub: decodeB64Url(pubB64),
        pubB64,
      };
    }
  } catch {
    // Web / test fallback: read from AsyncStorage before minting a new keypair
    try {
      const [privB64, pubB64] = await Promise.all([
        AsyncStorage.getItem(KEY_DEVICE_PRIV),
        AsyncStorage.getItem(KEY_DEVICE_PUB),
      ]);
      if (privB64 && pubB64) {
        return {
          priv: decodeB64Url(privB64),
          pub: decodeB64Url(pubB64),
          pubB64,
        };
      }
    } catch {
      // Fall through to mint new identity
    }
  }

  const kp = generateEd25519Keypair();
  const privB64 = encodeB64Url(kp.priv);
  const pubB64 = encodeB64Url(kp.pub);
  try {
    await Promise.all([
      SecureStore.setItemAsync(KEY_DEVICE_PRIV, privB64, {
        keychainAccessible: SecureStore.AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY,
      }),
      SecureStore.setItemAsync(KEY_DEVICE_PUB, pubB64, {
        keychainAccessible: SecureStore.AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY,
      }),
    ]);
  } catch {
    await AsyncStorage.setItem(KEY_DEVICE_PRIV, privB64);
    await AsyncStorage.setItem(KEY_DEVICE_PUB, pubB64);
  }
  return { priv: kp.priv, pub: kp.pub, pubB64 };
}

export async function loadPairedHosts(): Promise<PairedHostRecord[]> {
  try {
    const raw = await AsyncStorage.getItem(KEY_HOSTS);
    if (!raw) return [];
    const parsed = JSON.parse(raw);
    return Array.isArray(parsed) ? parsed : [];
  } catch {
    return [];
  }
}

export async function savePairedHosts(hosts: PairedHostRecord[]): Promise<void> {
  await AsyncStorage.setItem(KEY_HOSTS, JSON.stringify(hosts));
}

export async function upsertPairedHost(host: PairedHostRecord): Promise<PairedHostRecord[]> {
  const list = await loadPairedHosts();
  const idx = list.findIndex(h => h.hostId === host.hostId);
  if (idx >= 0) {
    list[idx] = { ...list[idx], ...host };
  } else {
    list.unshift(host);
  }
  await savePairedHosts(list);
  return list;
}

export async function removePairedHost(hostId: string): Promise<PairedHostRecord[]> {
  const list = (await loadPairedHosts()).filter(h => h.hostId !== hostId);
  await savePairedHosts(list);
  await AsyncStorage.removeItem(KEY_CACHE_PREFIX + hostId);
  return list;
}

export async function loadActiveHostId(): Promise<string> {
  return (await AsyncStorage.getItem(KEY_ACTIVE_HOST)) || '';
}

export async function saveActiveHostId(hostId: string): Promise<void> {
  await AsyncStorage.setItem(KEY_ACTIVE_HOST, hostId);
}

export async function loadThemePref(): Promise<ThemePreference> {
  const v = await AsyncStorage.getItem(KEY_THEME);
  if (isValidThemePreference(v)) return v;
  return 'system';
}

export async function saveThemePref(v: ThemePreference): Promise<void> {
  await AsyncStorage.setItem(KEY_THEME, v);
}

export async function loadTypographyPrefs(): Promise<TypographyPrefs> {
  try {
    const raw = await AsyncStorage.getItem(KEY_TYPOGRAPHY);
    if (raw) return normalizeTypographyPrefs(JSON.parse(raw));
  } catch {}
  return { ...DEFAULT_TYPOGRAPHY };
}

export async function saveTypographyPrefs(prefs: TypographyPrefs): Promise<void> {
  await AsyncStorage.setItem(KEY_TYPOGRAPHY, JSON.stringify(normalizeTypographyPrefs(prefs)));
}

export async function loadUpdatePrefs(): Promise<UpdatePrefs> {
  try {
    const raw = await AsyncStorage.getItem(KEY_UPDATE_PREFS);
    if (raw) {
      const parsed = JSON.parse(raw);
      return {
        autoCheck: parsed?.autoCheck !== false,
        ignoredVersion: typeof parsed?.ignoredVersion === 'string' ? parsed.ignoredVersion : '',
      };
    }
  } catch {}
  return { autoCheck: true, ignoredVersion: '' };
}

export async function saveUpdatePrefs(prefs: UpdatePrefs): Promise<void> {
  await AsyncStorage.setItem(
    KEY_UPDATE_PREFS,
    JSON.stringify({
      autoCheck: prefs.autoCheck !== false,
      ignoredVersion: prefs.ignoredVersion || '',
    }),
  );
}

export async function loadNotifPrefs(): Promise<NotificationPrefs> {
  try {
    const raw = await AsyncStorage.getItem(KEY_NOTIF);
    if (raw) return { notifyCheckpoint: true, notifyDone: true, notifyCodeReview: true, dndStart: '', dndEnd: '', ...JSON.parse(raw) };
  } catch {}
  return { notifyCheckpoint: true, notifyDone: true, notifyCodeReview: true, dndStart: '', dndEnd: '' };
}

export async function saveNotifPrefs(p: NotificationPrefs): Promise<void> {
  await AsyncStorage.setItem(KEY_NOTIF, JSON.stringify(p));
}

export async function loadFeaturePrefs(): Promise<MobileFeaturePrefs> {
  try {
    const raw = await AsyncStorage.getItem(KEY_FEATURE_PREFS);
    if (raw) {
      const parsed = JSON.parse(raw);
      return {
        aiSplitEnabled: parsed?.aiSplitEnabled === true,
        codeReviewEnabled: parsed?.codeReviewEnabled === true,
      };
    }
  } catch {}
  return { ...DEFAULT_FEATURE_PREFS };
}

export async function saveFeaturePrefs(prefs: MobileFeaturePrefs): Promise<void> {
  await AsyncStorage.setItem(
    KEY_FEATURE_PREFS,
    JSON.stringify({
      aiSplitEnabled: prefs.aiSplitEnabled === true,
      codeReviewEnabled: prefs.codeReviewEnabled === true,
    }),
  );
}

export async function loadHostCache(hostId: string): Promise<HostLocalCache | null> {
  if (!hostId) return null;
  try {
    const raw = await AsyncStorage.getItem(KEY_CACHE_PREFIX + hostId);
    return raw ? (JSON.parse(raw) as HostLocalCache) : null;
  } catch {
    return null;
  }
}

export async function saveHostCache(hostId: string, patch: Partial<HostLocalCache>): Promise<void> {
  if (!hostId) return;
  const prev = (await loadHostCache(hostId)) || { savedAt: Date.now() };
  const next: HostLocalCache = { ...prev, ...patch, savedAt: Date.now() };
  await AsyncStorage.setItem(KEY_CACHE_PREFIX + hostId, JSON.stringify(next));
}
