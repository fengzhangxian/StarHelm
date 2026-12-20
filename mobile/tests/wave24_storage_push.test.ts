import assert from 'node:assert/strict';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import os from 'node:os';
import path from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import { decodeB64Url, encodeB64Url, generateEd25519Keypair } from '../src/crypto/e2ee.ts';
import {
  findTaskForDeepLink,
  registerPushTokenWithHost,
  type PushChannel,
} from '../src/push/notifications.ts';
import {
  createHostCacheStore,
  KEY_CACHE_SLICE_PREFIX,
} from '../src/storage/hostCacheStore.ts';
import { withStorageKeyLock, type SimpleKVStorage } from '../src/storage/spaceStore.ts';
import { compactSyncOps, type MailboxSnapshotCursorCache } from '../src/transport/mailboxSync.ts';
import type { MobileBootstrapData, MobileTaskSummary, NotificationPrefs } from '../src/types.ts';
import {
  resetDueRemindersCache,
  syncLocalDueReminders,
  type DueReminderNotificationsAPI,
  type ScheduledNotificationLike,
} from '../src/widget/dueReminders.ts';

const require = createRequire(import.meta.url);
const ts = require('typescript') as typeof import('typescript');

const MOBILE_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');

interface MockSecureStore {
  AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY: string;
  getItemAsync(key: string): Promise<string | null>;
  setItemAsync(key: string, value: string, opts?: unknown): Promise<void>;
  deleteItemAsync(key: string): Promise<void>;
}

interface StoreTestHarness {
  getOrCreateDeviceIdentity: () => Promise<{ pub: Uint8Array; priv: Uint8Array; pubB64: string }>;
  resetDeviceIdentityCache: () => void;
  saveMailboxCursorCache: (spaceKey: string, cache: MailboxSnapshotCursorCache) => Promise<void>;
  loadMailboxCursorCache: (spaceKey: string) => Promise<MailboxSnapshotCursorCache | null>;
  resetMailboxCursorCache: () => void;
}

/**
 * Loads the live `src/storage/store.ts` module via TypeScript transpilation so tests
 * execute the real production code with controllable SecureStore, AsyncStorage, and Platform mocks.
 */
function loadStoreModuleWithMocks(opts: {
  platformOS: string;
  secureStore: MockSecureStore;
  asyncStorage: SimpleKVStorage;
  onGenerateKeypair?: () => void;
}): StoreTestHarness {
  const storePath = path.join(MOBILE_ROOT, 'src', 'storage', 'store.ts');
  const src = fs.readFileSync(storePath, 'utf8');
  const transpiled = ts.transpileModule(src, {
    compilerOptions: {
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2022,
      esModuleInterop: true,
    },
  });

  const customRequire = (specifier: string): unknown => {
    if (specifier === '@react-native-async-storage/async-storage') {
      return { __esModule: true, default: opts.asyncStorage };
    }
    if (specifier === 'expo-secure-store') {
      return opts.secureStore;
    }
    if (specifier === 'react-native') {
      return { Platform: { OS: opts.platformOS } };
    }
    if (specifier === '../crypto/e2ee' || specifier === '../crypto/e2ee.ts') {
      return {
        decodeB64Url,
        encodeB64Url,
        generateEd25519Keypair: () => {
          opts.onGenerateKeypair?.();
          return generateEd25519Keypair();
        },
      };
    }
    if (specifier === './spaceStore' || specifier === './spaceStore.ts') {
      return {
        withStorageKeyLock,
        enqueuePendingOutboxToKV: async () => {
          throw new Error('unused');
        },
        loadOfflineMailboxConfigFromKV: async () => null,
        loadPendingOutboxFromKV: async () => [],
        reconcileSpacePeers: () => [],
        removePendingOutboxFromKV: async () => [],
        saveOfflineMailboxConfigToKV: async () => {},
      };
    }
    if (specifier === './hostCacheStore' || specifier === './hostCacheStore.ts') {
      return { createHostCacheStore };
    }
    if (specifier === '../transport/mailboxSync' || specifier === '../transport/mailboxSync.ts') {
      return { compactSyncOps };
    }
    if (specifier === '../theme' || specifier === '../theme.ts') {
      return { isValidThemePreference: () => true };
    }
    if (specifier === '../typography' || specifier === '../typography.ts') {
      return { DEFAULT_TYPOGRAPHY: {}, normalizeTypographyPrefs: (v: unknown) => v };
    }
    throw new Error(`Unexpected require in store.ts harness: ${specifier}`);
  };

  const mod: { exports: Record<string, unknown> } = { exports: {} };
  const fn = vm.runInThisContext(
    `(function(exports, require, module) {\n${transpiled.outputText}\n})`,
    { filename: 'store.wave24.cjs' },
  ) as (exports: Record<string, unknown>, req: (s: string) => unknown, mod: { exports: Record<string, unknown> }) => void;

  fn(mod.exports, customRequire, mod);
  return mod.exports as unknown as StoreTestHarness;
}

const DEFAULT_NOTIF_PREFS: NotificationPrefs = {
  notifyCheckpoint: true,
  notifyDone: true,
  notifyCodeReview: true,
  dndStart: '',
  dndEnd: '',
};

describe('Wave-24 P0 #1: Ed25519 Device Identity concurrency & native SecureStore safety', () => {
  it('deduplicates concurrent cold-boot calls via single-flight + lock and mints exactly one keypair', async () => {
    const secureMap = new Map<string, string>();
    const asyncMap = new Map<string, string>();
    let keygenCount = 0;
    let getCalls = 0;
    let setCalls = 0;

    const delay = (ms: number) => new Promise<void>(resolve => setTimeout(resolve, ms));
    const secureStore: MockSecureStore = {
      AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY: 'AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY',
      async getItemAsync(key: string) {
        getCalls++;
        await delay(15);
        return secureMap.get(key) ?? null;
      },
      async setItemAsync(key: string, value: string) {
        setCalls++;
        await delay(15);
        secureMap.set(key, value);
      },
      async deleteItemAsync(key: string) {
        secureMap.delete(key);
      },
    };
    const asyncStorage: SimpleKVStorage = {
      async getItem(key: string) {
        return asyncMap.get(key) ?? null;
      },
      async setItem(key: string, value: string) {
        asyncMap.set(key, value);
      },
      async removeItem(key: string) {
        asyncMap.delete(key);
      },
    };

    const store = loadStoreModuleWithMocks({
      platformOS: 'android',
      secureStore,
      asyncStorage,
      onGenerateKeypair: () => {
        keygenCount++;
      },
    });
    store.resetDeviceIdentityCache();

    // Simulate foreground boot + HeadlessJS widget sync racing concurrently
    const results = await Promise.all(
      Array.from({ length: 10 }, () => store.getOrCreateDeviceIdentity()),
    );

    assert.equal(keygenCount, 1, 'concurrent cold-boot calls must mint at most 1 keypair');
    assert.equal(setCalls, 2, 'only 1 PRIV + 1 PUB write should hit SecureStore');
    assert.equal(asyncMap.size, 0, 'native boot must not write identity keys to AsyncStorage');

    const first = results[0];
    assert.equal(first.priv.length, 32);
    assert.equal(first.pub.length, 32);
    for (const id of results) {
      assert.equal(id, first, 'all concurrent callers must receive the exact same identity');
    }

    // Subsequent call must hit in-memory cache with 0 extra SecureStore reads
    const getsBefore = getCalls;
    const cached = await store.getOrCreateDeviceIdentity();
    assert.equal(cached, first);
    assert.equal(getCalls, getsBefore, 'cached identity must not re-read SecureStore');
  });

  it('rethrows transient SecureStore errors on native without minting a new keypair or falling back to AsyncStorage', async () => {
    const original = generateEd25519Keypair();
    const origPrivB64 = encodeB64Url(original.priv);
    const origPubB64 = encodeB64Url(original.pub);

    const secureMap = new Map<string, string>([
      ['starhelm_device_ed25519_priv_v1', origPrivB64],
      ['starhelm_device_ed25519_pub_v1', origPubB64],
    ]);
    const asyncMap = new Map<string, string>();
    let failSecureRead = true;
    let keygenCount = 0;

    const secureStore: MockSecureStore = {
      AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY: 'AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY',
      async getItemAsync(key: string) {
        if (failSecureRead) {
          throw new Error('Android Keystore temporarily locked');
        }
        return secureMap.get(key) ?? null;
      },
      async setItemAsync(key: string, value: string) {
        secureMap.set(key, value);
      },
      async deleteItemAsync(key: string) {
        secureMap.delete(key);
      },
    };
    const asyncStorage: SimpleKVStorage = {
      async getItem(key: string) {
        return asyncMap.get(key) ?? null;
      },
      async setItem(key: string, value: string) {
        asyncMap.set(key, value);
      },
      async removeItem(key: string) {
        asyncMap.delete(key);
      },
    };

    const store = loadStoreModuleWithMocks({
      platformOS: 'android',
      secureStore,
      asyncStorage,
      onGenerateKeypair: () => {
        keygenCount++;
      },
    });
    store.resetDeviceIdentityCache();

    await assert.rejects(
      () => store.getOrCreateDeviceIdentity(),
      /Keystore temporarily locked/,
      'native transient SecureStore read failure must propagate',
    );
    assert.equal(keygenCount, 0, 'transient SecureStore error must NEVER mint a replacement keypair');
    assert.equal(asyncMap.size, 0, 'native path must not touch AsyncStorage on SecureStore failure');

    // Once Keystore unlocks, retry succeeds and loads the original paired identity intact
    failSecureRead = false;
    const recovered = await store.getOrCreateDeviceIdentity();
    assert.equal(recovered.pubB64, origPubB64);
    assert.equal(keygenCount, 0, 'recovery must load existing keypair without minting');
  });

  it('preserves AsyncStorage fallback on web and recovers cleanly from corrupted key payloads', async () => {
    const asyncMap = new Map<string, string>([
      ['starhelm_device_ed25519_priv_v1', 'not-valid-32-bytes'],
      ['starhelm_device_ed25519_pub_v1', 'short'],
    ]);
    let keygenCount = 0;

    const secureStore: MockSecureStore = {
      AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY: 'AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY',
      async getItemAsync() {
        throw new Error('SecureStore not available on web');
      },
      async setItemAsync() {
        throw new Error('SecureStore not available on web');
      },
      async deleteItemAsync() {
        throw new Error('SecureStore not available on web');
      },
    };
    const asyncStorage: SimpleKVStorage = {
      async getItem(key: string) {
        return asyncMap.get(key) ?? null;
      },
      async setItem(key: string, value: string) {
        asyncMap.set(key, value);
      },
      async removeItem(key: string) {
        asyncMap.delete(key);
      },
    };

    const store = loadStoreModuleWithMocks({
      platformOS: 'web',
      secureStore,
      asyncStorage,
      onGenerateKeypair: () => {
        keygenCount++;
      },
    });
    store.resetDeviceIdentityCache();

    const minted = await store.getOrCreateDeviceIdentity();
    assert.equal(keygenCount, 1);
    assert.equal(minted.priv.length, 32);
    assert.equal(minted.pub.length, 32);
    assert.equal(asyncMap.get('starhelm_device_ed25519_pub_v1'), minted.pubB64);

    // Reloading from AsyncStorage after cache reset restores the exact persisted web identity
    store.resetDeviceIdentityCache();
    const reloaded = await store.getOrCreateDeviceIdentity();
    assert.equal(reloaded.pubB64, minted.pubB64);
    assert.equal(keygenCount, 1);
  });
});

describe('Wave-24 P1 #6: Disk-persist dedup maps never poison before kv.setItem resolves', () => {
  it('saveHostCache retries cleanly with the same object reference after a rejected kv.setItem', async () => {
    const disk = new Map<string, string>();
    const failKeys = new Set<string>([`${KEY_CACHE_SLICE_PREFIX}host-a_tasks`]);
    let setAttempts = 0;

    const kv: SimpleKVStorage = {
      async getItem(key: string) {
        return disk.get(key) ?? null;
      },
      async setItem(key: string, value: string) {
        setAttempts++;
        if (failKeys.has(key)) {
          throw new Error(`SQLITE_FULL on ${key}`);
        }
        disk.set(key, value);
      },
      async removeItem(key: string) {
        disk.delete(key);
      },
    };

    const cacheStore = createHostCacheStore(kv);
    const tasks: MobileTaskSummary[] = [
      { id: 't1', title: 'Retry persistence', status: 'inbox', source: 'local', priority: 3, updatedAt: '', createdAt: '' },
    ];
    const bootstrap: MobileBootstrapData = {
      hostId: 'host-a',
      hostName: 'Host A',
      stations: [],
      repos: [],
      codeReviewEnabled: false,
      serverTimeMs: 1234,
    };

    // 1. First write: bootstrap succeeds, tasks fails -> Promise.all rejects
    await assert.rejects(
      () => cacheStore.saveHostCache('host-a', { tasks, bootstrap }),
      /SQLITE_FULL/,
    );
    assert.ok(disk.has(`${KEY_CACHE_SLICE_PREFIX}host-a_bootstrap`), 'succeeded slice should persist');
    assert.equal(disk.has(`${KEY_CACHE_SLICE_PREFIX}host-a_tasks`), false, 'failed slice must not be on disk');

    // 2. Retry with the EXACT same references once disk error clears -> tasks MUST retry, bootstrap skipped
    failKeys.clear();
    const attemptsBeforeRetry = setAttempts;
    await cacheStore.saveHostCache('host-a', { tasks, bootstrap });
    assert.equal(
      setAttempts - attemptsBeforeRetry,
      2,
      'retry must write only the failed tasks slice + meta (bootstrap already persisted)',
    );
    assert.ok(disk.has(`${KEY_CACHE_SLICE_PREFIX}host-a_tasks`), 'tasks slice must now be persisted');

    // 3. Subsequent save with the exact same references short-circuits with 0 writes
    const attemptsAfterSuccess = setAttempts;
    await cacheStore.saveHostCache('host-a', { tasks, bootstrap });
    assert.equal(setAttempts, attemptsAfterSuccess, 'already-persisted slices must dedup to 0 KV writes');
  });

  it('saveMailboxCursorCache retries cleanly after AsyncStorage.setItem rejection', async () => {
    const disk = new Map<string, string>();
    let shouldFail = true;
    let setCalls = 0;

    const asyncStorage: SimpleKVStorage = {
      async getItem(key: string) {
        return disk.get(key) ?? null;
      },
      async setItem(key: string, value: string) {
        setCalls++;
        if (shouldFail) {
          throw new Error('AsyncStorage transient write failure');
        }
        disk.set(key, value);
      },
      async removeItem(key: string) {
        disk.delete(key);
      },
    };
    const secureStore: MockSecureStore = {
      AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY: 'AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY',
      async getItemAsync() {
        return null;
      },
      async setItemAsync() {},
      async deleteItemAsync() {},
    };

    const store = loadStoreModuleWithMocks({
      platformOS: 'android',
      secureStore,
      asyncStorage,
    });
    store.resetMailboxCursorCache();

    const cursor: MailboxSnapshotCursorCache = {
      snapshotKeys: ['snap-1'],
      appliedOpKeys: ['op-1'],
      ops: [],
      updatedAt: 1_700_000_000_000,
    };

    await assert.rejects(
      () => store.saveMailboxCursorCache('space-1', cursor),
      /transient write failure/,
    );
    assert.equal(setCalls, 1);
    assert.equal(disk.size, 0);

    // Retry with identical payload MUST NOT be suppressed by poisoned dedup map
    shouldFail = false;
    await store.saveMailboxCursorCache('space-1', cursor);
    assert.equal(setCalls, 2, 'retry must invoke AsyncStorage.setItem again');
    assert.equal(disk.size, 1);

    // Subsequent call with identical core payload deduplicates cleanly
    await store.saveMailboxCursorCache('space-1', { ...cursor, updatedAt: 1_700_000_005_000 });
    assert.equal(setCalls, 2, 'persisted cursor payload must dedup subsequent identical writes');
  });
});

describe('Wave-24 P1 #5: Due reminders syncKey failover, failed schedule retry & push channel accuracy', () => {
  it('embeds syncKey for cross-host deep-link failover and does not cache sig when schedule/cancel fails', async () => {
    resetDueRemindersCache();
    const scheduled = new Map<string, ScheduledNotificationLike>();
    let failScheduleOnce = true;
    let failCancelOnce = false;
    let scheduleAttempts = 0;
    let cancelAttempts = 0;

    const mockNotif: DueReminderNotificationsAPI = {
      async getPermissionsAsync() {
        return { status: 'granted' };
      },
      async getAllScheduledNotificationsAsync() {
        return Array.from(scheduled.values());
      },
      async cancelScheduledNotificationAsync(id: string) {
        cancelAttempts++;
        if (failCancelOnce) {
          failCancelOnce = false;
          throw new Error('OS alarm manager busy');
        }
        scheduled.delete(id);
      },
      async scheduleNotificationAsync(req) {
        scheduleAttempts++;
        if (failScheduleOnce && req.identifier === 'starhelm_due:t-failover') {
          failScheduleOnce = false;
          throw new Error('Transient schedule failure');
        }
        scheduled.set(req.identifier, {
          identifier: req.identifier,
          content: req.content,
          trigger: { value: req.trigger.date.getTime() },
        });
      },
      SchedulableTriggerInputTypes: { DATE: 'date' },
    };

    const now = new Date(2026, 11, 20, 10, 0, 0);
    const tasks: MobileTaskSummary[] = [
      {
        id: 't-failover',
        syncKey: 'yunxiao:space-x:7788',
        title: '跨电脑截止任务',
        status: 'inbox',
        source: 'yunxiao',
        priority: 4,
        dueAt: '2026-12-20 16:00',
        updatedAt: '',
        createdAt: '',
      },
    ];

    // 1. First sync fails scheduling -> must NOT poison lastScheduledSig
    await syncLocalDueReminders(tasks, 'host-primary', { platformOS: 'android', now, notifications: mockNotif });
    assert.equal(scheduleAttempts, 1);
    assert.equal(scheduled.size, 0);

    // 2. Second sync with identical tasks MUST retry and persist syncKey in content.data
    await syncLocalDueReminders(tasks, 'host-primary', { platformOS: 'android', now, notifications: mockNotif });
    assert.equal(scheduleAttempts, 2, 'failed schedule must not cache lastScheduledSig');
    const saved = scheduled.get('starhelm_due:t-failover');
    assert.ok(saved, 'reminder should now be scheduled');
    assert.equal(saved.content?.data?.syncKey, 'yunxiao:space-x:7788');
    assert.equal(saved.content?.data?.targetId, 't-failover');

    // Verify failover host with a different local task ID resolves via syncKey
    const peerTasks = [{ id: 'peer-local-999', syncKey: 'yunxiao:space-x:7788' }];
    const matched = findTaskForDeepLink(peerTasks, {
      targetId: String(saved.content?.data?.targetId || ''),
      syncKey: String(saved.content?.data?.syncKey || ''),
    });
    assert.equal(matched?.id, 'peer-local-999', 'failover peer host must resolve due reminder via syncKey');

    // 3. Cancel failure when task completes must also prevent caching sig so retry succeeds
    failCancelOnce = true;
    const completedTasks: MobileTaskSummary[] = [{ ...tasks[0], status: 'done' }];
    await syncLocalDueReminders(completedTasks, 'host-primary', { platformOS: 'android', now, notifications: mockNotif });
    assert.equal(cancelAttempts, 1);
    assert.equal(scheduled.size, 1, 'failed cancel left notification scheduled');

    await syncLocalDueReminders(completedTasks, 'host-primary', { platformOS: 'android', now, notifications: mockNotif });
    assert.equal(cancelAttempts, 2, 'failed cancel must not cache lastScheduledSig');
    assert.equal(scheduled.size, 0, 'retry must remove completed reminder');
  });

  it('tags native tokens as fcm/apns and Expo Push tokens as expo in registerPushTokenWithHost', async () => {
    const cases: Array<{
      label: string;
      platformOS: 'android' | 'ios' | 'web';
      permStatus: string;
      deviceToken: string | null;
      expoToken: string | null;
      expectedToken: string;
      expectedChannel: PushChannel;
    }> = [
      {
        label: 'Android native FCM token',
        platformOS: 'android',
        permStatus: 'granted',
        deviceToken: 'fcm-native-token-123',
        expoToken: 'ExponentPushToken[ignored]',
        expectedToken: 'fcm-native-token-123',
        expectedChannel: 'fcm',
      },
      {
        label: 'Android fallback to Expo Push token',
        platformOS: 'android',
        permStatus: 'granted',
        deviceToken: null,
        expoToken: 'ExponentPushToken[android-fallback-xyz]',
        expectedToken: 'ExponentPushToken[android-fallback-xyz]',
        expectedChannel: 'expo',
      },
      {
        label: 'iOS Expo Push token',
        platformOS: 'ios',
        permStatus: 'granted',
        deviceToken: 'apns-native-token-abc',
        expoToken: 'ExponentPushToken[ios-primary-xyz]',
        expectedToken: 'ExponentPushToken[ios-primary-xyz]',
        expectedChannel: 'expo',
      },
      {
        label: 'iOS fallback to native APNs token',
        platformOS: 'ios',
        permStatus: 'granted',
        deviceToken: 'apns-native-token-abc',
        expoToken: null,
        expectedToken: 'apns-native-token-abc',
        expectedChannel: 'apns',
      },
      {
        label: 'Android permission denied reports none',
        platformOS: 'android',
        permStatus: 'denied',
        deviceToken: 'should-not-read',
        expoToken: 'should-not-read',
        expectedToken: '',
        expectedChannel: 'none',
      },
      {
        label: 'Web reports none',
        platformOS: 'web',
        permStatus: 'granted',
        deviceToken: 'unused',
        expoToken: 'unused',
        expectedToken: '',
        expectedChannel: 'none',
      },
    ];

    for (const tc of cases) {
      const sentCalls: Array<Record<string, unknown>> = [];
      const client = {
        async call<T = unknown>(_method: string, params?: Record<string, unknown>): Promise<T> {
          if (params) sentCalls.push(params);
          return {} as T;
        },
      };

      const res = await registerPushTokenWithHost(client, DEFAULT_NOTIF_PREFS, {
        platformOS: tc.platformOS,
        ensureChannels: async () => {},
        notifications: {
          getPermissionsAsync: async () => ({ status: tc.permStatus } as never),
          requestPermissionsAsync: async () => ({ status: tc.permStatus } as never),
          getDevicePushTokenAsync: async () =>
            tc.deviceToken ? ({ type: tc.platformOS, data: tc.deviceToken } as never) : (null as never),
          getExpoPushTokenAsync: async () =>
            tc.expoToken ? ({ type: 'expo', data: tc.expoToken } as never) : (null as never),
        },
      });

      assert.equal(sentCalls.length, 1, `${tc.label}: expected 1 registerPush RPC call`);
      const sentParams = sentCalls[0];
      assert.equal(res.token, tc.expectedToken, `${tc.label}: returned token mismatch`);
      assert.equal(res.channel, tc.expectedChannel, `${tc.label}: returned channel mismatch`);
      assert.equal(sentParams.pushToken, tc.expectedToken, `${tc.label}: RPC pushToken mismatch`);
      assert.equal(sentParams.pushChannel, tc.expectedChannel, `${tc.label}: RPC pushChannel mismatch`);
    }
  });
});

describe('Wave-24 P2 #9a: Expo Widget Plugin media loader confinement, manual redirect loop & OOM safety', () => {
  it('enforces canonical directory confinement, <=3 HTTPS-only manual redirects, disconnect per hop, and Throwable catch across 22 Kotlin files', () => {
    const plugin = require('../plugins/withStarHelmWidget.js') as {
      writeAndroidWidgetFiles: (root: string) => void;
    };
    const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'sh-wave24-widget-'));
    try {
      plugin.writeAndroidWidgetFiles(tmp);
      const ktDir = path.join(tmp, 'app', 'src', 'main', 'java', 'dev', 'starhelm', 'mobile', 'widget');
      const files = fs.readdirSync(ktDir).filter(f => f.endsWith('.kt')).sort();
      assert.equal(files.length, 22, 'generated .kt file count must stay exactly 22');

      const storeKt = fs.readFileSync(path.join(ktDir, 'StarHelmWidgetStore.kt'), 'utf8');
      const mdKt = fs.readFileSync(path.join(ktDir, 'StarHelmMarkdownRenderer.kt'), 'utf8');

      // Canonical directory confinement in StarHelmWidgetStore
      assert.ok(
        storeKt.includes('fun normalizeLocalFilePath(context: Context, src: String): String?'),
        'normalizeLocalFilePath must take Context for canonical directory confinement',
      );
      assert.ok(storeKt.includes('context.cacheDir?.canonicalPath'), 'must allow app cacheDir canonicalPath');
      assert.ok(storeKt.includes('context.filesDir?.canonicalPath'), 'must allow app filesDir canonicalPath');
      assert.ok(storeKt.includes('f.canonicalPath'), 'must canonicalize candidate file path before check');
      assert.ok(storeKt.includes('isInsideAllowedLocalDir(context, canonical)'), 'must confine local paths to allowed dirs');
      assert.equal(
        storeKt.includes('return f.absolutePath'),
        false,
        'normalizeLocalFilePath must not return unconfined f.absolutePath',
      );

      // Manual bounded redirect loop + HTTPS-only + auth-gate check + disconnect per hop + Throwable catch
      assert.equal(
        mdKt.includes('instanceFollowRedirects = true'),
        false,
        'decodeBitmap must NOT enable automatic instanceFollowRedirects',
      );
      assert.ok(mdKt.includes('instanceFollowRedirects = false'), 'decodeBitmap must disable auto redirects');
      assert.ok(mdKt.includes('MAX_IMAGE_REDIRECTS = 3'), 'redirect loop must be bounded to <= 3 hops');
      assert.ok(mdKt.includes('for (hop in 0..MAX_IMAGE_REDIRECTS)'), 'must execute bounded redirect loop');
      assert.ok(
        mdKt.includes('resolved.protocol.equals("https", ignoreCase = true)'),
        'every redirect hop must validate https (no protocol downgrade)',
      );
      assert.ok(
        mdKt.includes('if (isAuthGatedOrProxyRequired(candidate)) return null'),
        'every redirect hop must validate !isAuthGatedOrProxyRequired(nextUrl)',
      );
      assert.ok(
        mdKt.includes('finally {') && mdKt.includes('conn.disconnect()'),
        'every redirect hop must call conn.disconnect() in finally',
      );
      assert.ok(
        mdKt.includes('catch (_: Throwable)'),
        'decodeBitmap must catch Throwable to prevent OutOfMemoryError crashes',
      );
    } finally {
      fs.rmSync(tmp, { recursive: true, force: true });
    }
  });
});
