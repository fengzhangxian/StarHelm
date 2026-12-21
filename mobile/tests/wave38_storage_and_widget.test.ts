import assert from 'node:assert/strict';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import os from 'node:os';
import path from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import { decodeB64Url, encodeB64Url, generateEd25519Keypair } from '../src/crypto/e2ee.ts';
import { createHostCacheStore } from '../src/storage/hostCacheStore.ts';
import {
  KEY_OFFLINE_MAILBOX_EPOCH_KEY,
  KEY_OFFLINE_MAILBOX_WEBDAV_PWD,
  loadOfflineMailboxConfigFromKV,
  saveOfflineMailboxConfigToKV,
  withStorageKeyLock,
  type SecretKVStorage,
  type SimpleKVStorage,
} from '../src/storage/spaceStore.ts';
import { compactSyncOps, type MailboxSnapshotCursorCache } from '../src/transport/mailboxSync.ts';
import type { OfflineMailboxConfig } from '../src/types.ts';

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
  secureSecretAdapter: SecretKVStorage;
  loadOfflineMailboxConfig: () => Promise<OfflineMailboxConfig | null>;
  saveOfflineMailboxConfig: (cfg: OfflineMailboxConfig | null) => Promise<void>;
  saveMailboxCursorCache: (spaceKey: string, cache: MailboxSnapshotCursorCache) => Promise<void>;
  loadMailboxCursorCache: (spaceKey: string) => Promise<MailboxSnapshotCursorCache | null>;
  resetMailboxCursorCache: () => void;
}

function loadStoreModuleWithMocks(opts: {
  platformOS: string;
  secureStore: MockSecureStore;
  asyncStorage: SimpleKVStorage;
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
      return { decodeB64Url, encodeB64Url, generateEd25519Keypair };
    }
    if (specifier === './spaceStore' || specifier === './spaceStore.ts') {
      return {
        withStorageKeyLock,
        enqueuePendingOutboxToKV: async () => {
          throw new Error('unused');
        },
        loadOfflineMailboxConfigFromKV,
        loadPendingOutboxFromKV: async () => [],
        reconcileSpacePeers: () => [],
        removePendingOutboxFromKV: async () => [],
        saveOfflineMailboxConfigToKV,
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
    { filename: 'store.wave38.cjs' },
  ) as (
    exports: Record<string, unknown>,
    req: (s: string) => unknown,
    mod: { exports: Record<string, unknown> },
  ) => void;

  fn(mod.exports, customRequire, mod);
  return mod.exports as unknown as StoreTestHarness;
}

describe('W38-8: Fail-Closed Native secureSecretAdapter & Mailbox Cursor legacyMemberAliases', () => {
  for (const nativeOS of ['android', 'ios']) {
    it(`secureSecretAdapter fails closed on ${nativeOS}: rejects on SecureStore failure without touching AsyncStorage`, async () => {
      const asyncMap = new Map<string, string>([
        ['secret_key', 'legacy-plaintext-secret'],
        [KEY_OFFLINE_MAILBOX_EPOCH_KEY, 'legacy-epoch-key'],
      ]);
      let asyncGetCalls = 0;
      let asyncSetCalls = 0;

      const asyncStorage: SimpleKVStorage = {
        async getItem(key: string) {
          asyncGetCalls++;
          return asyncMap.get(key) ?? null;
        },
        async setItem(key: string, value: string) {
          asyncSetCalls++;
          asyncMap.set(key, value);
        },
        async removeItem(key: string) {
          asyncMap.delete(key);
        },
      };

      const secureStore: MockSecureStore = {
        AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY: 'AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY',
        async getItemAsync() {
          throw new Error(`Keystore locked on ${nativeOS}`);
        },
        async setItemAsync() {
          throw new Error(`Keystore write failed on ${nativeOS}`);
        },
        async deleteItemAsync() {},
      };

      const store = loadStoreModuleWithMocks({
        platformOS: nativeOS,
        secureStore,
        asyncStorage,
      });

      await assert.rejects(
        () => store.secureSecretAdapter.setSecret('secret_key', 'top-secret'),
        new RegExp(`Keystore write failed on ${nativeOS}`),
      );
      assert.equal(asyncSetCalls, 0, `${nativeOS} must never fall back to AsyncStorage.setItem`);

      await assert.rejects(
        () => store.secureSecretAdapter.getSecret('secret_key'),
        new RegExp(`Keystore locked on ${nativeOS}`),
      );
      assert.equal(asyncGetCalls, 0, `${nativeOS} must never fall back to AsyncStorage.getItem`);

      // End-to-end saveOfflineMailboxConfig must also reject and not persist plaintext secrets to AsyncStorage
      await assert.rejects(
        () =>
          store.saveOfflineMailboxConfig({
            enabled: true,
            spaceId: 'space-1',
            epoch: 2,
            mailboxKind: 'webdav',
            baseUrl: 'https://dav.example.com/starhelm',
            epochKeyB64: 'c2VjcmV0LWVwb2NoLWtleQ',
            webdavUsername: 'alice',
            webdavPassword: 'super-secret-password',
            mobileDeviceId: 'dev-1',
          }),
        new RegExp(`Keystore write failed on ${nativeOS}`),
      );
      assert.equal(asyncMap.get(KEY_OFFLINE_MAILBOX_EPOCH_KEY), 'legacy-epoch-key');
      assert.equal(asyncMap.has(KEY_OFFLINE_MAILBOX_WEBDAV_PWD), false);
    });
  }

  it('secureSecretAdapter preserves AsyncStorage fallback strictly on web and deleteSecret scrubs both stores', async () => {
    const secureMap = new Map<string, string>();
    const asyncMap = new Map<string, string>();
    let secureDeleteCalls = 0;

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

    // Web: SecureStore unavailable -> falls back to AsyncStorage cleanly
    const webStore = loadStoreModuleWithMocks({
      platformOS: 'web',
      secureStore: {
        AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY: 'AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY',
        async getItemAsync() {
          throw new Error('SecureStore unavailable on web');
        },
        async setItemAsync() {
          throw new Error('SecureStore unavailable on web');
        },
        async deleteItemAsync() {
          secureDeleteCalls++;
          throw new Error('SecureStore unavailable on web');
        },
      },
      asyncStorage,
    });

    await webStore.secureSecretAdapter.setSecret('web_secret', 'web-val-123');
    assert.equal(asyncMap.get('web_secret'), 'web-val-123');
    assert.equal(await webStore.secureSecretAdapter.getSecret('web_secret'), 'web-val-123');

    await webStore.secureSecretAdapter.deleteSecret('web_secret');
    assert.equal(secureDeleteCalls, 1);
    assert.equal(asyncMap.has('web_secret'), false);

    // Native: deleteSecret still scrubs BOTH SecureStore and any pre-existing legacy AsyncStorage entry
    secureMap.set('legacy_key', 'secure-val');
    asyncMap.set('legacy_key', 'legacy-async-val');

    const nativeStore = loadStoreModuleWithMocks({
      platformOS: 'android',
      secureStore: {
        AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY: 'AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY',
        async getItemAsync(key: string) {
          return secureMap.get(key) ?? null;
        },
        async setItemAsync(key: string, value: string) {
          secureMap.set(key, value);
        },
        async deleteItemAsync(key: string) {
          secureMap.delete(key);
        },
      },
      asyncStorage,
    });

    await nativeStore.secureSecretAdapter.deleteSecret('legacy_key');
    assert.equal(secureMap.has('legacy_key'), false, 'SecureStore entry must be deleted');
    assert.equal(asyncMap.has('legacy_key'), false, 'legacy AsyncStorage entry must also be scrubbed');
  });

  it('saveMailboxCursorCache and loadMailboxCursorCache round-trip legacyMemberAliases and track changes in dedup cache', async () => {
    const disk = new Map<string, string>();
    let setCalls = 0;

    const asyncStorage: SimpleKVStorage = {
      async getItem(key: string) {
        return disk.get(key) ?? null;
      },
      async setItem(key: string, value: string) {
        setCalls++;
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

    const initial: MailboxSnapshotCursorCache = {
      snapshotKeys: ['snap-1'],
      appliedOpKeys: ['op-1'],
      ops: [],
      legacyMemberAliases: {
        'host-b': 'Workstation B',
        'host-a': 'Laptop A',
      },
      updatedAt: 1_700_000_000_000,
    };

    await store.saveMailboxCursorCache('space-alias', initial);
    assert.equal(setCalls, 1);

    // In-memory read preserves legacyMemberAliases
    const memLoaded = await store.loadMailboxCursorCache('space-alias');
    assert.deepEqual(memLoaded?.legacyMemberAliases, {
      'host-a': 'Laptop A',
      'host-b': 'Workstation B',
    });

    // Identical aliases (even with reversed key order) + new updatedAt must deduplicate
    await store.saveMailboxCursorCache('space-alias', {
      ...initial,
      legacyMemberAliases: {
        'host-a': 'Laptop A',
        'host-b': 'Workstation B',
      },
      updatedAt: 1_700_000_010_000,
    });
    assert.equal(setCalls, 1, 'identical legacyMemberAliases should dedup cleanly');

    // Updating legacyMemberAliases alone MUST persist a new write
    await store.saveMailboxCursorCache('space-alias', {
      ...initial,
      legacyMemberAliases: {
        'host-a': 'Laptop A Renamed',
        'host-b': 'Workstation B',
      },
      updatedAt: 1_700_000_020_000,
    });
    assert.equal(setCalls, 2, 'changing legacyMemberAliases must bypass dedup and write to storage');

    // Cold reload from AsyncStorage preserves legacyMemberAliases and seeds dedup cache
    store.resetMailboxCursorCache();
    const diskLoaded = await store.loadMailboxCursorCache('space-alias');
    assert.deepEqual(diskLoaded?.legacyMemberAliases, {
      'host-a': 'Laptop A Renamed',
      'host-b': 'Workstation B',
    });

    // Saving the same cursor after cold reload deduplicates cleanly
    await store.saveMailboxCursorCache('space-alias', {
      ...initial,
      legacyMemberAliases: {
        'host-a': 'Laptop A Renamed',
        'host-b': 'Workstation B',
      },
      updatedAt: 1_700_000_030_000,
    });
    assert.equal(setCalls, 2, 'cold-loaded legacyMemberAliases must match serialized dedup key');

    // Empty legacyMemberAliases is omitted cleanly
    await store.saveMailboxCursorCache('space-empty', {
      snapshotKeys: ['snap-2'],
      appliedOpKeys: [],
      ops: [],
      legacyMemberAliases: {},
      updatedAt: 1_700_000_040_000,
    });
    store.resetMailboxCursorCache();
    const emptyLoaded = await store.loadMailboxCursorCache('space-empty');
    assert.equal(emptyLoaded?.legacyMemberAliases, undefined);
  });
});

describe('W38-9: Android Calendar & Compact Widget Light-Theme Contrast & 22 .kt Invariant', () => {
  it('emits cal_nav_pill, Light-theme contrast branches in Calendar/Compact widgets, and keeps exactly 22 .kt files', () => {
    const plugin = require('../plugins/withStarHelmWidget.js') as {
      writeAndroidWidgetFiles: (root: string) => void;
    };
    const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'sh-w38-widget-'));
    try {
      plugin.writeAndroidWidgetFiles(tmp);
      const ktDir = path.join(tmp, 'app', 'src', 'main', 'java', 'dev', 'starhelm', 'mobile', 'widget');
      const layoutDir = path.join(tmp, 'app', 'src', 'main', 'res', 'layout');

      const ktFiles = fs.readdirSync(ktDir).filter(f => f.endsWith('.kt')).sort();
      assert.equal(ktFiles.length, 22, 'generated .kt file count must remain strictly 22');

      // 1. Calendar layout XML has @+id/cal_nav_pill on the < 今 > container
      const calLayoutXml = fs.readFileSync(path.join(layoutDir, 'widget_starhelm_calendar.xml'), 'utf8');
      assert.ok(
        calLayoutXml.includes('android:id="@+id/cal_nav_pill"'),
        'WIDGET_CALENDAR_LAYOUT_XML must define android:id="@+id/cal_nav_pill"',
      );

      // 2. StarHelmCalendarWidgetProvider applies Light-theme contrast fixes
      const calKt = fs.readFileSync(path.join(ktDir, 'StarHelmCalendarWidgetProvider.kt'), 'utf8');
      assert.ok(
        calKt.includes('views.setInt(R.id.cal_nav_pill, "setBackgroundResource", cfg.pillInactiveBg())'),
        'StarHelmCalendarWidgetProvider must theme cal_nav_pill with cfg.pillInactiveBg()',
      );
      assert.ok(
        calKt.includes('val calAccentColor = if (cfg.isLight()) 0xFF2563EB.toInt() else 0xFF7BB4FF.toInt()'),
        'StarHelmCalendarWidgetProvider must compute Light-aware calAccentColor',
      );
      assert.ok(
        calKt.includes('views.setTextColor(R.id.cal_btn_today, calAccentColor)'),
        'cal_btn_today must use calAccentColor',
      );
      assert.ok(
        calKt.includes('views.setTextColor(R.id.cal_agenda_add, calAccentColor)'),
        'cal_agenda_add must use calAccentColor',
      );
      assert.ok(
        calKt.includes('views.setTextViewTextSize(R.id.cal_btn_week_toggle, TypedValue.COMPLEX_UNIT_SP, cfg.calMetaSp() * gridComp)'),
        'cal_btn_week_toggle must scale text size alongside sibling header buttons',
      );
      assert.ok(
        calKt.includes('views.setTextColor(R.id.cal_btn_week_toggle, if (weekCollapsed) calAccentColor else cfg.secondaryTextColor())'),
        'cal_btn_week_toggle must use calAccentColor when active and cfg.secondaryTextColor() when inactive',
      );

      // TAG_IDS[i] Light-mode high-contrast colors + preserved Dark-mode pastel colors
      const tagIdx = calKt.indexOf('val tagColor = if (cfg.isLight())');
      const tagEndIdx = calKt.indexOf('val tagTxt = when', tagIdx);
      assert.ok(tagIdx > 0 && tagEndIdx > tagIdx, 'TAG_IDS tagColor must branch on cfg.isLight()');
      const tagSlice = calKt.slice(tagIdx, tagEndIdx);
      for (const expected of [
        '0xFFB91C1C.toInt()',
        '0xFFB45309.toInt()',
        '0xFF4338CA.toInt()',
        '0xFF1D4ED8.toInt()',
        'Color.parseColor("#FFD4D1")',
        'Color.parseColor("#FFF0BF")',
        'Color.parseColor("#E0E7FF")',
        'Color.parseColor("#CFE2FF")',
      ]) {
        assert.ok(tagSlice.includes(expected), `TAG_IDS tagColor block missing ${expected}`);
      }

      // 3. StarHelmCompactWidgetProvider Light-aware colors for compact_month_wk & compact_overdue_pill
      const compactKt = fs.readFileSync(path.join(ktDir, 'StarHelmCompactWidgetProvider.kt'), 'utf8');
      assert.ok(
        compactKt.includes('R.id.compact_month_wk,\n                    if (cfg.isLight()) 0xFF2563EB.toInt() else 0xFF8EA8D8.toInt()') ||
          compactKt.includes('R.id.compact_month_wk,\r\n                    if (cfg.isLight()) 0xFF2563EB.toInt() else 0xFF8EA8D8.toInt()'),
        'StarHelmCompactWidgetProvider must apply Light-aware text color to compact_month_wk',
      );
      assert.ok(
        compactKt.includes('R.id.compact_overdue_pill,\n                        if (cfg.isLight()) 0xFFDC2626.toInt() else 0xFFFF7B75.toInt()') ||
          compactKt.includes('R.id.compact_overdue_pill,\r\n                        if (cfg.isLight()) 0xFFDC2626.toInt() else 0xFFFF7B75.toInt()'),
        'StarHelmCompactWidgetProvider must apply Light-aware text color to compact_overdue_pill',
      );
    } finally {
      fs.rmSync(tmp, { recursive: true, force: true });
    }
  });
});
