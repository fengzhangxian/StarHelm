import assert from 'node:assert/strict';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import os from 'node:os';
import path from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import type { OfflineMailboxClient } from '../src/transport/mailboxSync.ts';
import type { MobileTaskSummary, PairedHostRecord } from '../src/types.ts';
import {
  drainWidgetAndOfflineQueues,
  drainWidgetQueuesToOfflineMailbox,
  resetWidgetSyncDedupCache,
  syncTasksToHomeWidget,
  type OfflineTaskDraft,
  type PendingWidgetAction,
  type StarHelmWidgetBridgeAPI,
} from '../src/widget/widgetSync.ts';

const require = createRequire(import.meta.url);
const ts = require('typescript') as typeof import('typescript');

const MOBILE_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');

function makeDeferred<T = void>() {
  let resolve!: (val: T | PromiseLike<T>) => void;
  let reject!: (err?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeTask(id: string, title: string, extra?: Partial<MobileTaskSummary>): MobileTaskSummary {
  const iso = '2026-12-20T09:00:00.000Z';
  return {
    id,
    syncKey: `local:${id}`,
    title,
    status: 'inbox',
    source: 'local',
    priority: 1,
    updatedAt: iso,
    createdAt: iso,
    ...extra,
  };
}

function makeMailboxStub(opts?: {
  onCreate?: (input: Record<string, unknown>) => Promise<void> | void;
  onAppendOps?: (ops: Array<Record<string, unknown>>) => Promise<void> | void;
}) {
  const created: Array<Record<string, unknown>> = [];
  const ops: Array<Record<string, unknown>> = [];
  const dummyEnv = {
    protocolMajor: 1,
    protocolMinor: 0,
    kind: 'ops' as const,
    spaceId: 'sp-w28',
    epoch: 1,
    hostId: 'mob-w28',
    createdAt: '2026-12-20T10:00:00Z',
    ops: [],
  };
  const mailbox = {
    async quickCreateTaskOffline(input: Record<string, unknown>) {
      if (opts?.onCreate) await opts.onCreate(input);
      created.push(input);
      return {
        objectKey: 'hosts/mob/ops/create.enc',
        entityKey: String(input.entityKey || 'local:mob_1'),
        opIds: ['op_c1'],
        hlc: 'hlc_c1',
        etag: '"e1"',
        envelope: dummyEnv,
      };
    },
    async appendMobileOps(inputs: Array<Record<string, unknown>>) {
      if (opts?.onAppendOps) await opts.onAppendOps(inputs);
      ops.push(...inputs);
      return {
        objectKey: 'hosts/mob/ops/ops.enc',
        opIds: ['op_1'],
        hlc: 'hlc_1',
        etag: '"e2"',
        envelope: dummyEnv,
      };
    },
  };
  return { mailbox: mailbox as unknown as OfflineMailboxClient, created, ops };
}

interface WidgetSyncHarnessExports {
  syncTasksToHomeWidget: typeof syncTasksToHomeWidget;
  resetWidgetSyncDedupCache: typeof resetWidgetSyncDedupCache;
}

function loadWidgetSyncWithMockFs(fileSystemMock: Record<string, unknown>): WidgetSyncHarnessExports {
  const filePath = path.join(MOBILE_ROOT, 'src', 'widget', 'widgetSync.ts');
  const src = fs.readFileSync(filePath, 'utf8');
  const transpiled = ts.transpileModule(src, {
    compilerOptions: {
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2022,
      esModuleInterop: true,
    },
  });

  const customRequire = (specifier: string): unknown => {
    if (specifier === 'expo-file-system') return fileSystemMock;
    if (specifier === '@react-native-async-storage/async-storage') return null;
    if (specifier === 'react-native') return { NativeModules: {}, Platform: { OS: 'android' } };
    if (specifier === '../utils/dispatchHelpers.ts' || specifier === '../utils/dispatchHelpers') {
      return { resolvePeerHostName: (_id: string, _peers: unknown, fallback?: string) => fallback || _id };
    }
    if (specifier === '../utils/lunar.ts' || specifier === '../utils/lunar') {
      return { getDynamicStatutoryDays: () => ({}) };
    }
    throw new Error(`Unexpected require in widgetSync harness: ${specifier}`);
  };

  const mod: { exports: Record<string, unknown> } = { exports: {} };
  const fn = vm.runInThisContext(
    `(function(exports, require, module) {\n${transpiled.outputText}\n})`,
    { filename: 'widgetSync.wave28.cjs' },
  ) as (
    exports: Record<string, unknown>,
    req: (s: string) => unknown,
    mod: { exports: Record<string, unknown> },
  ) => void;
  fn(mod.exports, customRequire, mod);
  return mod.exports as unknown as WidgetSyncHarnessExports;
}

interface BackgroundSyncHarnessMocks {
  loadPairedHosts: () => Promise<PairedHostRecord[]>;
  loadActiveHostId: () => Promise<string | null>;
  getOrCreateDeviceIdentity: () => Promise<{ priv: Uint8Array; pub: Uint8Array; pubB64: string }>;
  onConnectHost?: (hostId: string, reason: string) => Promise<void>;
}

function loadWidgetBackgroundSyncHarness(mocks: BackgroundSyncHarnessMocks): {
  runWidgetBackgroundSync: (taskData?: { reason?: string }) => Promise<void>;
} {
  const filePath = path.join(MOBILE_ROOT, 'src', 'widget', 'widgetBackgroundSync.ts');
  const src = fs.readFileSync(filePath, 'utf8');
  const transpiled = ts.transpileModule(src, {
    compilerOptions: {
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2022,
      esModuleInterop: true,
    },
  });

  class FakeConnectClient {
    host: PairedHostRecord;
    constructor(opts: { host: PairedHostRecord }) {
      this.host = opts.host;
    }
    async connect() {
      if (mocks.onConnectHost) {
        await mocks.onConnectHost(this.host.hostId, 'connect');
      }
      throw new Error('offline');
    }
    async call() {
      return {};
    }
    stop() {}
  }

  const customRequire = (specifier: string): unknown => {
    if (specifier === '../crypto/e2ee') {
      return { deriveHostId: () => 'mob-dev-id' };
    }
    if (specifier === '../storage/store') {
      return {
        enqueuePendingOutbox: async () => {},
        getOrCreateDeviceIdentity: mocks.getOrCreateDeviceIdentity,
        loadActiveHostId: mocks.loadActiveHostId,
        loadHostCache: async () => null,
        loadMailboxCursorCache: async () => null,
        loadOfflineMailboxConfig: async () => null,
        loadPairedHosts: mocks.loadPairedHosts,
        loadPendingOutbox: async () => [],
        removePendingOutbox: async () => {},
        saveHostCache: async () => {},
        saveMailboxCursorCache: async () => {},
        upsertPairedHost: async () => {},
      };
    }
    if (specifier === '../transport/client') {
      return { ConnectClient: FakeConnectClient };
    }
    if (specifier === '../transport/mailboxSync') {
      return {
        applyMemberAliasesToPeers: (peers: unknown[]) => peers,
        OfflineMailboxClient: class {},
      };
    }
    if (specifier === '../transport/spaceRouter') {
      return {
        buildSpaceFailoverOrder: (hosts: PairedHostRecord[]) => hosts,
        drainPendingOutbox: async () => {},
      };
    }
    if (specifier === '../utils/lunar') {
      return { setDynamicStatutoryDays: () => {} };
    }
    if (specifier === './widgetSync') {
      return {
        drainWidgetAndOfflineQueues: async () => ({ syncedCompletions: 0, syncedCreates: 0, syncedActions: 0 }),
        drainWidgetQueuesToOfflineMailbox: async () => ({ uploadedCreates: 0, uploadedActions: 0 }),
        resolveOfflineWidgetPeers: () => [],
        syncTasksToHomeWidget: async () => {},
      };
    }
    throw new Error(`Unexpected require in widgetBackgroundSync harness: ${specifier}`);
  };

  const mod: { exports: Record<string, unknown> } = { exports: {} };
  const fn = vm.runInThisContext(
    `(function(exports, require, module) {\n${transpiled.outputText}\n})`,
    { filename: 'widgetBackgroundSync.wave28.cjs' },
  ) as (
    exports: Record<string, unknown>,
    req: (s: string) => unknown,
    mod: { exports: Record<string, unknown> },
  ) => void;
  fn(mod.exports, customRequire, mod);
  return mod.exports as unknown as {
    runWidgetBackgroundSync: (taskData?: { reason?: string }) => Promise<void>;
  };
}

describe('Wave-28 P1 #3: Thumbnail cache refresh parity (native plugin + JS dedup hash)', () => {
  it('withStarHelmWidget keeps 22 .kt files and refreshes all widgets after updateImageCache', () => {
    const plugin = require('../plugins/withStarHelmWidget.js') as {
      writeAndroidWidgetFiles: (root: string) => void;
    };
    const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'sh-wave28-widget-'));
    try {
      plugin.writeAndroidWidgetFiles(tmp);
      const ktDir = path.join(tmp, 'app', 'src', 'main', 'java', 'dev', 'starhelm', 'mobile', 'widget');
      const files = fs.readdirSync(ktDir).filter(f => f.endsWith('.kt')).sort();
      assert.equal(files.length, 22, 'generated .kt file count must remain exactly 22');

      const storeKt = fs.readFileSync(path.join(ktDir, 'StarHelmWidgetStore.kt'), 'utf8');
      const bridgeKt = fs.readFileSync(path.join(ktDir, 'StarHelmWidgetBridgeModule.kt'), 'utf8');

      assert.equal(
        storeKt.includes('private fun invalidateSnapshotCache()'),
        false,
        'invalidateSnapshotCache must be accessible from StarHelmWidgetBridgeModule',
      );
      assert.ok(storeKt.includes('fun invalidateSnapshotCache()'));

      const updateImgStart = bridgeKt.indexOf('fun updateImageCache(');
      assert.ok(updateImgStart >= 0, 'updateImageCache must exist');
      const updateImgBody = bridgeKt.slice(updateImgStart, updateImgStart + 420);
      assert.ok(updateImgBody.includes('StarHelmWidgetStore.saveImageCacheJson(reactCtx, imageCacheJson)'));
      assert.ok(updateImgBody.includes('StarHelmWidgetStore.invalidateSnapshotCache()'));
      assert.ok(updateImgBody.includes('StarHelmWidgetStore.updateAllWidgetTypes(reactCtx)'));
    } finally {
      fs.rmSync(tmp, { recursive: true, force: true });
    }
  });

  it('does not prematurely advance lastPushedWidgetPayloadHash on updateImageCache so next sync pushes patched previewUrls', async () => {
    const files = new Map<string, { content: string; size: number; mtime: number }>();
    const mockFs = {
      cacheDirectory: 'file:///cache/',
      EncodingType: { Base64: 'base64' },
      async makeDirectoryAsync() {},
      async readDirectoryAsync() {
        return Array.from(files.keys()).map(u => u.split('/').pop() || '');
      },
      async getInfoAsync(uri: string) {
        const hit = files.get(uri);
        if (!hit) return { exists: false };
        return { exists: true, size: hit.size, modificationTime: hit.mtime };
      },
      async writeAsStringAsync(uri: string, content: string) {
        files.set(uri, { content, size: content.length, mtime: Date.now() / 1000 });
      },
      async deleteAsync(uri: string) {
        files.delete(uri);
      },
    };

    const { syncTasksToHomeWidget: syncWithFs, resetWidgetSyncDedupCache: resetWithFs } =
      loadWidgetSyncWithMockFs(mockFs);
    resetWithFs();

    const pushedTaskPayloads: Array<{ tasks: Array<{ attachments?: Array<{ previewUrl?: string }> }> }> = [];
    const pushedImageCaches: Array<Record<string, string>> = [];
    const bridge: StarHelmWidgetBridgeAPI = {
      async updateTasks(json: string) {
        pushedTaskPayloads.push(JSON.parse(json));
        return true;
      },
      async updateImageCache(json: string) {
        pushedImageCaches.push(JSON.parse(json));
        return true;
      },
      async getPendingActions() {
        return '[]';
      },
      async clearPendingActions() {
        return true;
      },
    };

    const taskWithImg = makeTask('t_img_1', '带图片任务', {
      attachments: [
        {
          id: 'att_1',
          name: 'photo.jpg',
          kind: 'image',
          mimeType: 'image/jpeg',
          target: 'uploads/photo.jpg',
          previewUrl: 'https://example.invalid/auth-photo.jpg',
        },
      ],
    });

    await syncWithFs([taskWithImg], undefined, {
      online: true,
      awaitThumbnails: true,
      bridgeOverride: bridge,
      callPreviewRpc: async <T = unknown>() =>
        ({ dataUrl: 'data:image/jpeg;base64,AAAA' }) as unknown as T,
    });

    assert.equal(pushedTaskPayloads.length, 1, 'initial push happens before thumbnail download');
    assert.equal(pushedImageCaches.length, 1, 'background thumbnail job updates native imageCache');
    const cachedFileUri = pushedImageCaches[0]['uploads/photo.jpg'];
    assert.ok(cachedFileUri && cachedFileUri.startsWith('file:///cache/widget_imgs_hd/'));

    // Next sync with the exact same task list must NOT be deduplicated away: it must push patched file:// previewUrl!
    await syncWithFs([taskWithImg], undefined, {
      online: true,
      bridgeOverride: bridge,
    });

    assert.equal(pushedTaskPayloads.length, 2, 'second sync must push tasks with patched previewUrl');
    assert.equal(pushedTaskPayloads[1].tasks[0].attachments?.[0]?.previewUrl, cachedFileUri);
  });
});

describe('Wave-28 P1 #4: Concurrent syncTasksToHomeWidget staleness guard', () => {
  it('aborts slower older sync call so it never overwrites fresher tasks, stations, or peers', async () => {
    resetWidgetSyncDedupCache();
    const pushedTasks: string[] = [];
    const pushedStations: string[] = [];
    const pushedPeers: string[] = [];

    const bridge: StarHelmWidgetBridgeAPI = {
      async updateTasks(json: string) {
        pushedTasks.push(json);
        return true;
      },
      async updateStations(json: string) {
        pushedStations.push(json);
        return true;
      },
      async updatePeers(json: string) {
        pushedPeers.push(json);
        return true;
      },
      async getPendingActions() {
        return '[]';
      },
      async clearPendingActions() {
        return true;
      },
    };

    const slowGate = makeDeferred<OfflineTaskDraft[]>();

    const olderPromise = syncTasksToHomeWidget(
      [makeTask('t_stale', '旧任务快照')],
      [{ id: 'st-old', name: 'Old Station', ready: true }],
      {
        bridgeOverride: bridge,
        peers: [{ hostId: 'h-old', hostName: 'Old Host', online: false, activeRuns: 0 }],
        loadOfflineQueueOverride: () => slowGate.promise,
      },
    );

    const newerPromise = syncTasksToHomeWidget(
      [makeTask('t_fresh', '最新任务快照')],
      [{ id: 'st-new', name: 'New Station', ready: true }],
      {
        bridgeOverride: bridge,
        peers: [{ hostId: 'h-new', hostName: 'New Host', online: true, activeRuns: 2 }],
        loadOfflineQueueOverride: async () => [],
      },
    );

    await newerPromise;
    assert.equal(pushedTasks.length, 1);
    assert.ok(pushedTasks[0].includes('t_fresh'));
    assert.equal(pushedStations.length, 1);
    assert.ok(pushedStations[0].includes('st-new'));
    assert.equal(pushedPeers.length, 1);
    assert.ok(pushedPeers[0].includes('h-new'));

    // Now unblock the slower older sync — it MUST bail out without touching bridge!
    slowGate.resolve([]);
    await olderPromise;

    assert.equal(pushedTasks.length, 1, 'stale sync must NOT overwrite updateTasks');
    assert.equal(pushedStations.length, 1, 'stale sync must NOT overwrite updateStations');
    assert.equal(pushedPeers.length, 1, 'stale sync must NOT overwrite updatePeers');
  });
});

describe('Wave-28 P1 #5: drainWidgetAndOfflineQueues dirty re-run adopts latest client & defaultStationId', () => {
  it('adopts failover client and resolved defaultStationId queued while a prior drain is in flight', async () => {
    let pendingActions: PendingWidgetAction[] = [
      { id: 'act_c1', taskId: 't_close', syncKey: 'local:t_close', action: 'complete', at: Date.now() },
      { id: 'act_d1', taskId: 't_disp', syncKey: 'local:t_disp', action: 'dispatch', at: Date.now() },
    ];

    const bridge: StarHelmWidgetBridgeAPI = {
      async updateTasks() {
        return true;
      },
      async getPendingActions() {
        return JSON.stringify(pendingActions);
      },
      async removePendingActions(keysJson: string) {
        const keys = new Set<string>(JSON.parse(keysJson));
        pendingActions = pendingActions.filter(a => !keys.has(a.id || '') && !keys.has(a.taskId));
        return true;
      },
      async clearPendingActions() {
        pendingActions = [];
        return true;
      },
      async getPendingCreates() {
        return '[]';
      },
      async removePendingCreates() {
        return true;
      },
    };

    const closeGate = makeDeferred<void>();
    const closeStarted = makeDeferred<void>();
    const clientACalls: Array<{ action: string; payload: Record<string, unknown> }> = [];
    const clientBCalls: Array<{ action: string; payload: Record<string, unknown> }> = [];

    const clientA = {
      async call<T = unknown>(action: string, payload: Record<string, unknown> = {}) {
        clientACalls.push({ action, payload });
        if (action === 'mobile.closeTask') {
          closeStarted.resolve();
          await closeGate.promise;
        }
        return { ok: true } as unknown as T;
      },
    };

    const clientB = {
      async call<T = unknown>(action: string, payload: Record<string, unknown> = {}) {
        clientBCalls.push({ action, payload });
        return { ok: true } as unknown as T;
      },
    };

    const emptyQueue = { load: async () => [] as OfflineTaskDraft[], save: async () => {} };

    // Pass 1 starts with clientA and NO defaultStationId (so act_d1 dispatch is skipped during pass 1)
    const p1 = drainWidgetAndOfflineQueues(clientA, undefined, bridge, emptyQueue, { activeHostId: 'host-A' });
    await closeStarted.promise;

    // While Pass 1 is in flight, failover arrives with clientB + resolved defaultStationId 'st-failover'
    const p2 = drainWidgetAndOfflineQueues(clientB, 'st-failover', bridge, emptyQueue, { activeHostId: 'host-B' });
    closeGate.resolve();

    const [r1, r2] = await Promise.all([p1, p2]);
    assert.deepEqual(r1, r2);
    assert.equal(r1.syncedCompletions, 1);
    assert.equal(r1.syncedActions, 2);

    assert.equal(clientACalls.length, 1);
    assert.equal(clientACalls[0].action, 'mobile.closeTask');
    assert.equal(clientBCalls.length, 1, 'dirty re-run must adopt newer clientB');
    assert.equal(clientBCalls[0].action, 'mobile.dispatchTask');
    assert.equal(clientBCalls[0].payload.stationId, 'st-failover', 'dirty re-run must adopt newer defaultStationId');
    assert.equal(pendingActions.length, 0);
  });
});

describe('Wave-28 P1 #6: Offline widget drain data-loss fixes', () => {
  it('does NOT prune widget_* draft actions when getPendingCreates throws (host drain & mailbox drain)', async () => {
    const initialActions: PendingWidgetAction[] = [
      { id: 'act_w1', taskId: 'widget_draft_42', action: 'edit_task', at: 100, payload: { title: '重要编辑' } },
      { id: 'act_o1', taskId: 'offline_draft_77', action: 'toggle_pin', at: 101 },
    ];

    // 1) Host drain with throwing getPendingCreates + throwing offlineQueue.load
    let hostActions = [...initialActions];
    const hostBridge: StarHelmWidgetBridgeAPI = {
      async updateTasks() {
        return true;
      },
      async getPendingActions() {
        return JSON.stringify(hostActions);
      },
      async removePendingActions(keysJson: string) {
        const keys = new Set<string>(JSON.parse(keysJson));
        hostActions = hostActions.filter(a => !keys.has(a.id || '') && !keys.has(a.taskId));
        return true;
      },
      async clearPendingActions() {
        hostActions = [];
        return true;
      },
      async getPendingCreates() {
        throw new Error('bridge native read failure');
      },
      async removePendingCreates() {
        return true;
      },
    };

    const dummyClient = {
      async call<T = unknown>() {
        return { ok: true } as unknown as T;
      },
    };

    await drainWidgetAndOfflineQueues(dummyClient, 'st-1', hostBridge, {
      load: async () => {
        throw new Error('AsyncStorage read failure');
      },
      save: async () => {},
    });

    assert.deepEqual(
      hostActions.map(a => a.id),
      ['act_w1', 'act_o1'],
      'host drain must preserve both widget_* and offline_* actions when draft queues failed to load',
    );

    // 2) Mailbox drain with throwing getPendingCreates + throwing offlineQueue.load
    let mbActions = [...initialActions];
    const mbBridge: StarHelmWidgetBridgeAPI = {
      ...hostBridge,
      async getPendingActions() {
        return JSON.stringify(mbActions);
      },
      async removePendingActions(keysJson: string) {
        const keys = new Set<string>(JSON.parse(keysJson));
        mbActions = mbActions.filter(a => !keys.has(a.id || '') && !keys.has(a.taskId));
        return true;
      },
    };

    const { mailbox } = makeMailboxStub();
    await drainWidgetQueuesToOfflineMailbox(mailbox, {
      bridgeOverride: mbBridge,
      offlineQueueOverride: {
        load: async () => {
          throw new Error('AsyncStorage read failure');
        },
        save: async () => {},
      },
    });

    assert.deepEqual(
      mbActions.map(a => a.id),
      ['act_w1', 'act_o1'],
      'mailbox drain must preserve both widget_* and offline_* actions when draft queues failed to load',
    );
  });

  it('marks postpone_overdue done in mailbox drain when cachedTasks has 0 overdue tasks', async () => {
    const fixedNow = new Date(2026, 11, 20, 14, 0, 0).getTime();
    let pendingActions: PendingWidgetAction[] = [
      { id: 'act_postpone_empty', taskId: '__all__', action: 'postpone_overdue', at: fixedNow },
    ];
    const bridge: StarHelmWidgetBridgeAPI = {
      async updateTasks() {
        return true;
      },
      async getPendingActions() {
        return JSON.stringify(pendingActions);
      },
      async removePendingActions(keysJson: string) {
        const keys = new Set<string>(JSON.parse(keysJson));
        pendingActions = pendingActions.filter(a => !keys.has(a.id || '') && !keys.has(a.taskId));
        return true;
      },
      async clearPendingActions() {
        pendingActions = [];
        return true;
      },
      async getPendingCreates() {
        return '[]';
      },
      async removePendingCreates() {
        return true;
      },
    };

    const { mailbox, ops } = makeMailboxStub();
    const res = await drainWidgetQueuesToOfflineMailbox(mailbox, {
      bridgeOverride: bridge,
      cachedTasks: [
        { id: 't_fut', syncKey: 'local:t_fut', pinned: false, status: 'inbox', dueAt: '2026-12-28' },
        { id: 't_done', syncKey: 'local:t_done', pinned: false, status: 'done', dueAt: '2026-12-10' },
      ],
    });

    assert.equal(ops.length, 0);
    assert.equal(res.uploadedActions, 0);
    assert.equal(pendingActions.length, 0, 'postpone_overdue with 0 overdue tasks must be cleared from pending queue');

    // Also verify empty cachedTasks: [] clears postpone_overdue cleanly
    pendingActions = [{ id: 'act_postpone_zero', taskId: '__all__', action: 'postpone_overdue', at: fixedNow }];
    await drainWidgetQueuesToOfflineMailbox(mailbox, {
      bridgeOverride: bridge,
      cachedTasks: [],
    });
    assert.equal(pendingActions.length, 0, 'postpone_overdue with empty cachedTasks [] must be cleared');
  });

  it('does NOT drop draft or folded dispatch action when onDispatchFollowup throws in mailbox drain', async () => {
    let pendingActions: PendingWidgetAction[] = [
      { id: 'act_wd', taskId: 'widget_auto_1', action: 'dispatch', stationId: 'st-gpu', at: 500 },
    ];
    let pendingCreates: OfflineTaskDraft[] = [
      { id: 'widget_auto_1', title: '自动派发任务', description: 'desc', priority: 2, createdAt: 490 },
    ];
    let appDrafts: OfflineTaskDraft[] = [
      {
        id: 'offline_auto_2',
        title: 'App自动派发',
        description: 'desc',
        priority: 3,
        dispatchAfter: true,
        stationId: 'st-cpu',
        createdAt: 495,
      },
    ];

    const bridge: StarHelmWidgetBridgeAPI = {
      async updateTasks() {
        return true;
      },
      async getPendingActions() {
        return JSON.stringify(pendingActions);
      },
      async removePendingActions(keysJson: string) {
        const keys = new Set<string>(JSON.parse(keysJson));
        pendingActions = pendingActions.filter(a => !keys.has(a.id || '') && !keys.has(a.taskId));
        return true;
      },
      async clearPendingActions() {
        pendingActions = [];
        return true;
      },
      async getPendingCreates() {
        return JSON.stringify(pendingCreates);
      },
      async removePendingCreates(idsJson: string) {
        const ids = new Set<string>(JSON.parse(idsJson));
        pendingCreates = pendingCreates.filter(c => !ids.has(c.id));
        return true;
      },
    };

    const { mailbox } = makeMailboxStub();
    const res = await drainWidgetQueuesToOfflineMailbox(mailbox, {
      bridgeOverride: bridge,
      offlineQueueOverride: {
        load: async () => [...appDrafts],
        save: async next => {
          appDrafts = next;
        },
      },
      onDispatchFollowup: async () => {
        throw new Error('outbox storage write failed');
      },
    });

    assert.equal(res.uploadedCreates, 0, 'failed onDispatchFollowup must NOT count draft as consumed');
    assert.equal(pendingCreates.length, 1, 'widget_* draft must remain queued for retry');
    assert.equal(appDrafts.length, 1, 'offline_* draft must remain queued for retry');
    assert.equal(pendingActions.length, 1, 'folded dispatch action must remain queued for retry');
  });
});

describe('Wave-28 P2 #7: runWidgetBackgroundSync error safety & bounded resync loop', () => {
  it('catches storage and identity load errors cleanly without rejecting HeadlessJS', async () => {
    let phase = 0;
    const { runWidgetBackgroundSync } = loadWidgetBackgroundSyncHarness({
      loadPairedHosts: async () => {
        if (phase === 0) throw new Error('AsyncStorage corrupted');
        return [{ hostId: 'h1', name: 'Host 1', hostPubB64: 'pub', spaceId: 'sp1', routes: [] } as unknown as PairedHostRecord];
      },
      loadActiveHostId: async () => {
        if (phase === 1) throw new Error('activeHost read failed');
        return 'h1';
      },
      getOrCreateDeviceIdentity: async () => {
        if (phase === 2) throw new Error('SecureStore unavailable');
        return { priv: new Uint8Array(32), pub: new Uint8Array(32), pubB64: 'pub' };
      },
    });

    phase = 0;
    await assert.doesNotReject(() => runWidgetBackgroundSync({ reason: 'err_hosts' }));

    phase = 1;
    await assert.doesNotReject(() => runWidgetBackgroundSync({ reason: 'err_active' }));

    phase = 2;
    await assert.doesNotReject(() => runWidgetBackgroundSync({ reason: 'err_identity' }));

    // After errors, inFlightSync must be cleared so subsequent sync still executes
    phase = 3;
    await assert.doesNotReject(() => runWidgetBackgroundSync({ reason: 'recovered' }));
  });

  it('drains up to 3 triggers in a bounded loop and clears pendingResyncReason in finally', async () => {
    let passCount = 0;
    const passGates = [makeDeferred<void>(), makeDeferred<void>(), makeDeferred<void>(), makeDeferred<void>()];
    const passStarted = [makeDeferred<void>(), makeDeferred<void>(), makeDeferred<void>(), makeDeferred<void>()];

    const { runWidgetBackgroundSync } = loadWidgetBackgroundSyncHarness({
      loadPairedHosts: async () => {
        const idx = passCount++;
        if (passStarted[idx]) passStarted[idx].resolve();
        if (passGates[idx]) await passGates[idx].promise;
        return [];
      },
      loadActiveHostId: async () => null,
      getOrCreateDeviceIdentity: async () => ({ priv: new Uint8Array(32), pub: new Uint8Array(32), pubB64: 'pub' }),
    });

    // Trigger 1 starts pass 1
    const p1 = runWidgetBackgroundSync({ reason: 'trigger-1' });
    await passStarted[0].promise;

    // Trigger 2 arrives during pass 1
    const p2 = runWidgetBackgroundSync({ reason: 'trigger-2' });
    passGates[0].resolve();
    await passStarted[1].promise;

    // Trigger 3 arrives during pass 2
    const p3 = runWidgetBackgroundSync({ reason: 'trigger-3' });
    passGates[1].resolve();
    await passStarted[2].promise;

    // Trigger 4 arrives during pass 3 — must NOT cause a 4th pass and must NOT leak!
    const p4 = runWidgetBackgroundSync({ reason: 'trigger-4' });
    passGates[2].resolve();

    await Promise.all([p1, p2, p3, p4]);
    assert.equal(passCount, 3, 'bounded loop must run at most 3 passes');

    // Now invoke a completely fresh sync — it must execute exactly 1 pass (proving trigger-4 did NOT leak!)
    passGates[3].resolve();
    await runWidgetBackgroundSync({ reason: 'fresh-after-bound' });
    assert.equal(passCount, 4, 'fresh call must run exactly 1 pass with no leaked pendingResyncReason');
  });
});
