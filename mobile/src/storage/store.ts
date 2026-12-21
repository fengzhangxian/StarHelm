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
  OfflineMailboxConfig,
  PairedHostRecord,
  PendingOutboxItem,
  ThemePreference,
  TypographyPrefs,
  UpdatePrefs,
} from '../types';
import {
  enqueuePendingOutboxToKV,
  loadOfflineMailboxConfigFromKV,
  loadPendingOutboxFromKV,
  reconcileSpacePeers,
  removePendingOutboxFromKV,
  saveOfflineMailboxConfigToKV,
  withStorageKeyLock,
  type EnqueuePendingOutboxInput,
  type SecretKVStorage,
  type SimpleKVStorage,
} from './spaceStore';
import { createHostCacheStore, type HostLocalCache } from './hostCacheStore';
import { compactSyncOps, type MailboxSnapshotCursorCache } from '../transport/mailboxSync';

export { reconcileSpacePeers, withStorageKeyLock, type HostLocalCache };

const KEY_DEVICE_PRIV = 'starhelm_device_ed25519_priv_v1';
const KEY_DEVICE_PUB = 'starhelm_device_ed25519_pub_v1';
const KEY_HOSTS = 'starhelm_paired_hosts_v1';
const KEY_ACTIVE_HOST = 'starhelm_active_host_v1';
const KEY_THEME = 'starhelm_theme_pref_v1';
const KEY_TYPOGRAPHY = 'starhelm_typography_v1';
const KEY_UPDATE_PREFS = 'starhelm_update_prefs_v1';
const KEY_NOTIF = 'starhelm_notif_prefs_v1';
const KEY_FEATURE_PREFS = 'starhelm_feature_prefs_v1';
const KEY_MAILBOX_CURSOR_PREFIX = 'starhelm_mailbox_cursor_v1_';

const mailboxCursorMem = new Map<string, MailboxSnapshotCursorCache>();
const mailboxCursorSerializedMem = new Map<string, string>();
let cachedDeviceIdentity: DeviceIdentity | null = null;
let identityInFlight: Promise<DeviceIdentity> | null = null;

function getPlatformOS(): string {
  try {
    // eslint-disable-next-line @typescript-eslint/no-require-imports
    const rn = require('react-native') as { Platform?: { OS?: string } };
    return rn?.Platform?.OS || 'web';
  } catch {
    return 'web';
  }
}

function tryDecodeDeviceIdentity(
  privB64: string | null | undefined,
  pubB64: string | null | undefined,
): DeviceIdentity | null {
  if (!privB64 || !pubB64) return null;
  try {
    const priv = decodeB64Url(privB64);
    const pub = decodeB64Url(pubB64);
    if (priv.length === 32 && pub.length === 32) {
      return { priv, pub, pubB64 };
    }
  } catch {
    // Ignore malformed base64url payloads
  }
  return null;
}

export function resetDeviceIdentityCache(): void {
  cachedDeviceIdentity = null;
  identityInFlight = null;
}

export function resetMailboxCursorCache(): void {
  mailboxCursorMem.clear();
  mailboxCursorSerializedMem.clear();
}

const asyncKVAdapter: SimpleKVStorage = {
  getItem: key => AsyncStorage.getItem(key),
  setItem: (key, value) => AsyncStorage.setItem(key, value),
  removeItem: key => AsyncStorage.removeItem(key),
};

const defaultHostCache = createHostCacheStore(asyncKVAdapter);

export function clearHostCache(hostId?: string): void {
  defaultHostCache.clearHostCache(hostId);
}

export const DEFAULT_FEATURE_PREFS: MobileFeaturePrefs = {
  aiSplitEnabled: false,
  codeReviewEnabled: false,
};

export interface DeviceIdentity {
  pub: Uint8Array;
  priv: Uint8Array;
  pubB64: string;
}

export function getOrCreateDeviceIdentity(): Promise<DeviceIdentity> {
  if (cachedDeviceIdentity) {
    return Promise.resolve(cachedDeviceIdentity);
  }
  if (identityInFlight) {
    return identityInFlight;
  }

  let job: Promise<DeviceIdentity> | null = null;
  job = (async () => {
    try {
      return await withStorageKeyLock(KEY_DEVICE_PRIV, async () => {
        if (cachedDeviceIdentity) {
          return cachedDeviceIdentity;
        }

        const isNative = getPlatformOS() !== 'web';
        let existing: DeviceIdentity | null = null;

        if (isNative) {
          // On native Android/iOS, propagate transient SecureStore errors instead of
          // falling through to AsyncStorage and minting a new keypair (which silently unpairs).
          const [privB64, pubB64] = await Promise.all([
            SecureStore.getItemAsync(KEY_DEVICE_PRIV),
            SecureStore.getItemAsync(KEY_DEVICE_PUB),
          ]);
          existing = tryDecodeDeviceIdentity(privB64, pubB64);
        } else {
          try {
            const [privB64, pubB64] = await Promise.all([
              SecureStore.getItemAsync(KEY_DEVICE_PRIV),
              SecureStore.getItemAsync(KEY_DEVICE_PUB),
            ]);
            existing = tryDecodeDeviceIdentity(privB64, pubB64);
          } catch {
            // SecureStore unavailable on web / non-native
          }
          if (!existing) {
            try {
              const [privB64, pubB64] = await Promise.all([
                AsyncStorage.getItem(KEY_DEVICE_PRIV),
                AsyncStorage.getItem(KEY_DEVICE_PUB),
              ]);
              existing = tryDecodeDeviceIdentity(privB64, pubB64);
            } catch {
              // Fall through to mint new identity
            }
          }
        }

        if (existing) {
          cachedDeviceIdentity = existing;
          return existing;
        }

        const kp = generateEd25519Keypair();
        const privB64 = encodeB64Url(kp.priv);
        const pubB64 = encodeB64Url(kp.pub);
        if (isNative) {
          await Promise.all([
            SecureStore.setItemAsync(KEY_DEVICE_PRIV, privB64, {
              keychainAccessible: SecureStore.AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY,
            }),
            SecureStore.setItemAsync(KEY_DEVICE_PUB, pubB64, {
              keychainAccessible: SecureStore.AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY,
            }),
          ]);
        } else {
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
            await Promise.all([
              AsyncStorage.setItem(KEY_DEVICE_PRIV, privB64),
              AsyncStorage.setItem(KEY_DEVICE_PUB, pubB64),
            ]);
          }
        }

        const created: DeviceIdentity = { priv: kp.priv, pub: kp.pub, pubB64 };
        cachedDeviceIdentity = created;
        return created;
      });
    } finally {
      if (identityInFlight === job) {
        identityInFlight = null;
      }
    }
  })();

  identityInFlight = job;
  return job;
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
  return withStorageKeyLock(KEY_HOSTS, async () => {
    const list = await loadPairedHosts();
    const idx = list.findIndex(h => h.hostId === host.hostId);
    if (idx >= 0) {
      list[idx] = { ...list[idx], ...host };
    } else {
      list.unshift(host);
    }
    await savePairedHosts(list);
    return list;
  });
}

export async function removePairedHost(hostId: string): Promise<PairedHostRecord[]> {
  return withStorageKeyLock(KEY_HOSTS, async () => {
    const list = (await loadPairedHosts()).filter(h => h.hostId !== hostId);
    await savePairedHosts(list);
    clearHostCache(hostId);
    const removeKeys = defaultHostCache.getRemovalKeys(hostId);
    await Promise.all(removeKeys.map(k => AsyncStorage.removeItem(k).catch(() => {})));
    return list;
  });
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

export function loadHostCache(hostId: string): Promise<HostLocalCache | null> {
  return defaultHostCache.loadHostCache(hostId);
}

export function saveHostCache(hostId: string, patch: Partial<HostLocalCache>): Promise<void> {
  return defaultHostCache.saveHostCache(hostId, patch);
}

function normalizeMailboxCursorKey(spaceKey: string): string {
  return `${KEY_MAILBOX_CURSOR_PREFIX}${String(spaceKey || 'default').replace(/[^a-zA-Z0-9._:-]/g, '_')}`;
}

function normalizeLegacyMemberAliases(raw: unknown): Record<string, string> | undefined {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return undefined;
  const entries = Object.entries(raw as Record<string, unknown>)
    .filter(([k, v]) => typeof k === 'string' && k.length > 0 && typeof v === 'string' && v.length > 0)
    .sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0));
  if (entries.length === 0) return undefined;
  const out: Record<string, string> = {};
  for (const [k, v] of entries) {
    out[k] = v as string;
  }
  return out;
}

export async function loadMailboxCursorCache(spaceKey: string): Promise<MailboxSnapshotCursorCache | null> {
  if (!spaceKey) return null;
  const k = normalizeMailboxCursorKey(spaceKey);
  const mem = mailboxCursorMem.get(k);
  if (mem) return mem;
  try {
    const raw = await AsyncStorage.getItem(k);
    if (!raw) return null;
    const parsed = JSON.parse(raw) as MailboxSnapshotCursorCache;
    if (!parsed || !Array.isArray(parsed.snapshotKeys) || !Array.isArray(parsed.appliedOpKeys) || !Array.isArray(parsed.ops)) {
      return null;
    }
    const legacyMemberAliases = normalizeLegacyMemberAliases(parsed.legacyMemberAliases);
    const normalized: MailboxSnapshotCursorCache = {
      ...parsed,
      ...(legacyMemberAliases ? { legacyMemberAliases } : {}),
    };
    if (!legacyMemberAliases) {
      delete normalized.legacyMemberAliases;
    }
    mailboxCursorMem.set(k, normalized);
    mailboxCursorSerializedMem.set(
      k,
      JSON.stringify({
        snapshotKeys: parsed.snapshotKeys,
        appliedOpKeys: parsed.appliedOpKeys,
        ops: parsed.ops,
        ...(Array.isArray(parsed.legacyTasks) && parsed.legacyTasks.length > 0 ? { legacyTasks: parsed.legacyTasks } : {}),
        ...(legacyMemberAliases ? { legacyMemberAliases } : {}),
      }),
    );
    return normalized;
  } catch {
    return null;
  }
}

export async function saveMailboxCursorCache(spaceKey: string, cache: MailboxSnapshotCursorCache): Promise<void> {
  if (!spaceKey || !cache) return;
  const k = normalizeMailboxCursorKey(spaceKey);
  const compactedOps = compactSyncOps(Array.isArray(cache.ops) ? cache.ops : []);
  const legacyMemberAliases = normalizeLegacyMemberAliases(cache.legacyMemberAliases);
  const corePayload = {
    snapshotKeys: Array.isArray(cache.snapshotKeys) ? cache.snapshotKeys : [],
    appliedOpKeys: Array.isArray(cache.appliedOpKeys) ? cache.appliedOpKeys : [],
    ops: compactedOps,
    ...(Array.isArray(cache.legacyTasks) && cache.legacyTasks.length > 0 ? { legacyTasks: cache.legacyTasks } : {}),
    ...(legacyMemberAliases ? { legacyMemberAliases } : {}),
  };
  const compacted: MailboxSnapshotCursorCache = {
    ...corePayload,
    updatedAt: typeof cache.updatedAt === 'number' ? cache.updatedAt : Date.now(),
  };
  mailboxCursorMem.set(k, compacted);
  const coreSerialized = JSON.stringify(corePayload);
  if (mailboxCursorSerializedMem.get(k) === coreSerialized) {
    return;
  }
  await AsyncStorage.setItem(k, JSON.stringify(compacted));
  mailboxCursorSerializedMem.set(k, coreSerialized);
}

export const secureSecretAdapter: SecretKVStorage = {
  async getSecret(key: string): Promise<string | null> {
    if (getPlatformOS() !== 'web') {
      // On native Android/iOS, fail closed: propagate SecureStore errors instead of
      // silently reading secrets from unencrypted AsyncStorage.
      return await SecureStore.getItemAsync(key);
    }
    try {
      return await SecureStore.getItemAsync(key);
    } catch {
      try {
        return await AsyncStorage.getItem(key);
      } catch {
        return null;
      }
    }
  },
  async setSecret(key: string, value: string): Promise<void> {
    if (getPlatformOS() !== 'web') {
      // On native Android/iOS, fail closed: never fall back to persisting plaintext
      // secrets into unencrypted AsyncStorage when SecureStore fails.
      await SecureStore.setItemAsync(key, value, {
        keychainAccessible: SecureStore.AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY,
      });
      return;
    }
    try {
      await SecureStore.setItemAsync(key, value, {
        keychainAccessible: SecureStore.AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY,
      });
    } catch {
      await AsyncStorage.setItem(key, value);
    }
  },
  async deleteSecret(key: string): Promise<void> {
    try {
      await SecureStore.deleteItemAsync(key);
    } catch {
      // Ignore SecureStore unavailable on web/test
    }
    await AsyncStorage.removeItem(key).catch(() => {});
  },
};

export function loadPendingOutbox(): Promise<PendingOutboxItem[]> {
  return loadPendingOutboxFromKV(asyncKVAdapter);
}

export function enqueuePendingOutbox(item: EnqueuePendingOutboxInput): Promise<PendingOutboxItem> {
  return enqueuePendingOutboxToKV(asyncKVAdapter, item);
}

export function removePendingOutbox(idOrClientRequestId: string): Promise<PendingOutboxItem[]> {
  return removePendingOutboxFromKV(asyncKVAdapter, idOrClientRequestId);
}

export function loadOfflineMailboxConfig(): Promise<OfflineMailboxConfig | null> {
  return loadOfflineMailboxConfigFromKV(asyncKVAdapter, secureSecretAdapter);
}

export function saveOfflineMailboxConfig(cfg: OfflineMailboxConfig | null): Promise<void> {
  return saveOfflineMailboxConfigToKV(asyncKVAdapter, secureSecretAdapter, cfg);
}
