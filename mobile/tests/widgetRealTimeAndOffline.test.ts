import assert from 'node:assert/strict';
import { describe, it } from 'node:test';
import { ed25519 } from '@noble/curves/ed25519';
import {
  decodeB64Url,
  encodeB64Url,
  encryptAesGcm,
  generateEd25519Keypair,
  generateX25519Keypair,
  handshakeTranscriptHash,
  randomBytes,
  utf8ToBytes,
  x25519SharedSecret,
  deriveSessionKeys,
} from '../src/crypto/e2ee.ts';
import {
  OfflineMailboxClient,
  deriveEpochSubkeys,
  encryptSyncObject,
  extractMailboxObjectTimestampMs,
  type MailboxSnapshotCursorCache,
  type MobileOfflineOpRecord,
  type OpChunkEnvelope,
} from '../src/transport/mailboxSync.ts';
import { ConnectClient } from '../src/transport/client.ts';
import {
  createNotificationHandler,
  isSilentWidgetSyncData,
  resolveNotificationBehavior,
} from '../src/push/notifications.ts';
import {
  drainWidgetAndOfflineQueues,
  drainWidgetQueuesToOfflineMailbox,
  resetWidgetSyncDedupCache,
  syncTasksToHomeWidget,
  type OfflineTaskDraft,
  type PendingWidgetAction,
  type StarHelmWidgetBridgeAPI,
} from '../src/widget/widgetSync.ts';
import type { MobileTaskSummary, OfflineMailboxConfig, PairedHostRecord } from '../src/types.ts';

function encodeHexMs(ms: number): string {
  return ms.toString(16).padStart(16, '0');
}

function encryptEnvelopeForHost(
  cfg: OfflineMailboxConfig,
  hostId: string,
  objectKey: string,
  envelope: OpChunkEnvelope,
): Uint8Array {
  const subkeys = deriveEpochSubkeys(decodeB64Url(cfg.epochKeyB64), cfg.spaceId, cfg.epoch);
  return encryptSyncObject(
    subkeys.opsKey,
    cfg.spaceId,
    cfg.epoch,
    hostId,
    objectKey,
    utf8ToBytes(JSON.stringify(envelope)),
  );
}

describe('OfflineMailboxClient.fetchSnapshotTasks incremental skipping, bounded concurrency & cursor cache', () => {
  it('skips pre-snapshot op chunks, downloads incremental chunks concurrently (<= 6), and reuses cursor cache', async () => {
    const kp = generateEd25519Keypair();
    const cfg: OfflineMailboxConfig = {
      enabled: true,
      spaceId: 'sp-fast-mb',
      epoch: 1,
      mailboxKind: 'relay',
      baseUrl: 'https://relay.example.test',
      epochKeyB64: encodeB64Url(randomBytes(32)),
      mobileDeviceId: 'mob-dev-1',
    };

    const hostA = 'host-A';
    const snapTimeMs = Date.UTC(2026, 11, 20, 12, 0, 0); // 2026-12-20T12:00:00Z
    const snapHlc = `${encodeHexMs(snapTimeMs)}-0001-${hostA}`;
    const snapKey = `hosts/${hostA}/snapshots/snap_${snapHlc}.enc`;

    // 3 strictly pre-snapshot op chunks (> 5 min before snapshot) -> MUST be skipped!
    const oldOpKeys = [10, 20, 30].map(
      min => `hosts/${hostA}/ops/${encodeHexMs(snapTimeMs - min * 60_000)}_00000001_00000002.enc`,
    );
    // 1 chunk within the 5-minute skew margin (2 min before snapshot) -> MUST be fetched!
    const skewMarginKey = `hosts/${hostA}/ops/${encodeHexMs(snapTimeMs - 2 * 60_000)}_00000003_00000004.enc`;
    // 8 post-snapshot incremental chunks -> MUST be fetched with bounded concurrency <= 6!
    const freshOpKeys = Array.from({ length: 8 }, (_, idx) => {
      const ts = snapTimeMs + (idx + 1) * 30_000;
      return `hosts/${hostA}/ops/${encodeHexMs(ts)}_0000001${idx}_0000001${idx}.enc`;
    });

    assert.equal(extractMailboxObjectTimestampMs(snapKey), snapTimeMs);
    assert.equal(extractMailboxObjectTimestampMs(oldOpKeys[0]), snapTimeMs - 10 * 60_000);

    const store = new Map<string, Uint8Array>();

    const snapEnv: OpChunkEnvelope = {
      protocolMajor: 1,
      protocolMinor: 0,
      kind: 'snapshot',
      spaceId: cfg.spaceId,
      epoch: cfg.epoch,
      hostId: hostA,
      createdAt: new Date(snapTimeMs).toISOString(),
      ops: [
        {
          opId: 'snap_op_1',
          hlc: `${encodeHexMs(snapTimeMs - 60_000)}-0001-${hostA}`,
          hostId: hostA,
          entityType: 'task',
          entityKey: 'local:base_1',
          field: 'title',
          opKind: 'set',
          valueJson: JSON.stringify('快照基线任务'),
          createdAt: new Date(snapTimeMs - 60_000).toISOString(),
        },
      ],
    };
    store.set(snapKey, encryptEnvelopeForHost(cfg, hostA, snapKey, snapEnv));

    const putOpChunk = (key: string, op: MobileOfflineOpRecord) => {
      const env: OpChunkEnvelope = {
        protocolMajor: 1,
        protocolMinor: 0,
        kind: 'ops',
        spaceId: cfg.spaceId,
        epoch: cfg.epoch,
        hostId: hostA,
        createdAt: op.createdAt,
        ops: [op],
      };
      store.set(key, encryptEnvelopeForHost(cfg, hostA, key, env));
    };

    for (let i = 0; i < oldOpKeys.length; i++) {
      putOpChunk(oldOpKeys[i], {
        opId: `old_${i}`,
        hlc: `${encodeHexMs(snapTimeMs - (i + 1) * 10 * 60_000)}-0001-${hostA}`,
        hostId: hostA,
        entityType: 'task',
        entityKey: `local:stale_${i}`,
        field: 'title',
        opKind: 'set',
        valueJson: JSON.stringify(`旧任务 ${i}`),
        createdAt: new Date(snapTimeMs - (i + 1) * 10 * 60_000).toISOString(),
      });
    }

    putOpChunk(skewMarginKey, {
      opId: 'skew_1',
      hlc: `${encodeHexMs(snapTimeMs - 2 * 60_000)}-0001-${hostA}`,
      hostId: hostA,
      entityType: 'task',
      entityKey: 'local:skew_task',
      field: 'title',
      opKind: 'set',
      valueJson: JSON.stringify('边界窗口内增量任务'),
      createdAt: new Date(snapTimeMs - 2 * 60_000).toISOString(),
    });

    for (let i = 0; i < freshOpKeys.length; i++) {
      const ts = snapTimeMs + (i + 1) * 30_000;
      putOpChunk(freshOpKeys[i], {
        opId: `fresh_${i}`,
        hlc: `${encodeHexMs(ts)}-0001-${hostA}`,
        hostId: hostA,
        entityType: 'task',
        entityKey: `local:fresh_${i}`,
        field: 'title',
        opKind: 'set',
        valueJson: JSON.stringify(`增量任务 ${i}`),
        createdAt: new Date(ts).toISOString(),
      });
    }

    const fetchedKeys: string[] = [];
    let activeGets = 0;
    let peakConcurrentGets = 0;

    const fakeFetch: typeof fetch = (async (input: string | URL | Request) => {
      const url = new URL(String(input));
      const listPath = `/v1/sync/spaces/${cfg.spaceId}/objects`;
      if (url.pathname === listPath) {
        const objects = Array.from(store.keys()).map(k => ({ key: k, size: store.get(k)!.byteLength }));
        return new Response(JSON.stringify({ objects }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        });
      }
      const marker = `${listPath}/`;
      const idx = url.pathname.indexOf(marker);
      assert.ok(idx >= 0, `unexpected path ${url.pathname}`);
      const objectKey = url.pathname
        .slice(idx + marker.length)
        .split('/')
        .map(seg => decodeURIComponent(seg))
        .join('/');
      fetchedKeys.push(objectKey);
      activeGets++;
      if (activeGets > peakConcurrentGets) peakConcurrentGets = activeGets;
      await new Promise(r => setTimeout(r, 15));
      activeGets--;
      const bytes = store.get(objectKey);
      if (!bytes) return new Response('not found', { status: 404 });
      return new Response(bytes, { status: 200, headers: { etag: '"e1"' } });
    }) as typeof fetch;

    const client = new OfflineMailboxClient({
      config: cfg,
      devicePriv: kp.priv,
      devicePub: kp.pub,
      fetchImpl: fakeFetch,
    });

    let savedCache: MailboxSnapshotCursorCache | null = null;
    const res1 = await client.fetchSnapshotTasks({
      onCacheUpdate: c => {
        savedCache = c;
      },
    });

    // All 3 pre-snapshot chunks were skipped!
    assert.equal(res1.skippedPreSnapshotOps, 3);
    for (const oldKey of oldOpKeys) {
      assert.equal(fetchedKeys.includes(oldKey), false, `pre-snapshot chunk ${oldKey} must not be downloaded`);
    }
    // Snapshot + skew margin chunk + 8 fresh chunks = 10 total tasks
    assert.equal(res1.tasks.length, 10);
    assert.ok(res1.tasks.some(t => t.syncKey === 'local:base_1'));
    assert.ok(res1.tasks.some(t => t.syncKey === 'local:skew_task'));
    assert.ok(res1.tasks.some(t => t.syncKey === 'local:fresh_7'));
    // Bounded concurrency > 1 and <= 6
    assert.ok(peakConcurrentGets >= 2, `expected parallel downloads, peak=${peakConcurrentGets}`);
    assert.ok(peakConcurrentGets <= 6, `expected concurrency <= 6, peak=${peakConcurrentGets}`);
    assert.ok(savedCache, 'expected onCacheUpdate to emit cursor cache');

    // Now add 1 brand-new chunk and call fetchSnapshotTasks with cursor cache
    const newestTs = snapTimeMs + 10 * 60_000;
    const newestKey = `hosts/${hostA}/ops/${encodeHexMs(newestTs)}_00000099_00000099.enc`;
    putOpChunk(newestKey, {
      opId: 'fresh_new_99',
      hlc: `${encodeHexMs(newestTs)}-0001-${hostA}`,
      hostId: hostA,
      entityType: 'task',
      entityKey: 'local:fresh_new_99',
      field: 'title',
      opKind: 'set',
      valueJson: JSON.stringify('最新增量任务'),
      createdAt: new Date(newestTs).toISOString(),
    });

    fetchedKeys.length = 0;
    const res2 = await client.fetchSnapshotTasks({
      cache: savedCache,
      onCacheUpdate: c => {
        savedCache = c;
      },
    });
    // Cursor cache skips snapshot AND all previously applied chunks; downloads ONLY the 1 new chunk!
    assert.deepEqual(fetchedKeys, [newestKey]);
    assert.equal(res2.tasks.length, 11);
    assert.ok(res2.tasks.some(t => t.syncKey === 'local:fresh_new_99'));
  });
});

describe('drainWidgetAndOfflineQueues local draft folding & drainWidgetQueuesToOfflineMailbox', () => {
  it('folds edit_task, toggle_pin, and dispatch onto offline_* drafts instead of dropping them', async () => {
    const calls: Array<{ action: string; payload: Record<string, unknown> }> = [];
    let pendingActions: PendingWidgetAction[] = [
      {
        id: 'act_edit_draft',
        taskId: 'offline_draft_1',
        action: 'edit_task',
        at: 100,
        payload: {
          title: '编辑后的离线草稿标题',
          description: '补充详细内容',
          startAt: '2026-12-21',
          due: '2026-12-24 18:00',
          priority: 5,
        },
      },
      { id: 'act_pin_draft', taskId: 'offline_draft_1', action: 'toggle_pin', at: 101 },
      { id: 'act_disp_draft', taskId: 'offline_draft_1', action: 'dispatch', stationId: 'st_gpu', at: 102 },
      // Even-count toggle_pin on widget_draft_2 should cancel out (not call togglePinTask)
      { id: 'act_pin_a', taskId: 'widget_draft_2', action: 'toggle_pin', at: 103 },
      { id: 'act_pin_b', taskId: 'widget_draft_2', action: 'toggle_pin', at: 104 },
    ];

    let nativeCreates: OfflineTaskDraft[] = [
      {
        id: 'widget_draft_2',
        title: '小组件草稿2',
        description: '',
        priority: 1,
        createdAt: 50,
      },
    ];
    let offlineQueue: OfflineTaskDraft[] = [
      {
        id: 'offline_draft_1',
        title: '原始离线标题',
        description: '旧描述',
        due: '2026-12-20',
        priority: 0,
        createdAt: 40,
      },
    ];

    const fakeBridge: StarHelmWidgetBridgeAPI = {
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
        return JSON.stringify(nativeCreates);
      },
      async removePendingCreates(idsJson: string) {
        const ids = new Set<string>(JSON.parse(idsJson));
        nativeCreates = nativeCreates.filter(c => !ids.has(c.id));
        return true;
      },
    };

    const fakeClient = {
      async call<T = unknown>(action: string, payload: Record<string, unknown>): Promise<T> {
        calls.push({ action, payload });
        if (action === 'mobile.createTask') {
          return { task: { id: `srv_${payload.syncKey}`, syncKey: String(payload.syncKey || '') } } as T;
        }
        return { ok: true } as T;
      },
    };

    const res = await drainWidgetAndOfflineQueues(fakeClient, 'st_default', fakeBridge, {
      load: async () => offlineQueue,
      save: async next => {
        offlineQueue = next;
      },
    });

    assert.equal(res.syncedCreates, 2);
    assert.equal(pendingActions.length, 0);
    assert.equal(nativeCreates.length, 0);
    assert.equal(offlineQueue.length, 0);

    const offlineCreate = calls.find(
      c => c.action === 'mobile.createTask' && c.payload.syncKey === 'local:mob_offline_draft_1',
    );
    assert.ok(offlineCreate, 'expected createTask for offline_draft_1');
    assert.equal(offlineCreate.payload.title, '编辑后的离线草稿标题');
    assert.equal(offlineCreate.payload.description, '补充详细内容');
    assert.equal(offlineCreate.payload.startAt, '2026-12-21');
    assert.equal(offlineCreate.payload.due, '2026-12-24 18:00');
    assert.equal(offlineCreate.payload.priority, 5);

    const pinCalls = calls.filter(c => c.action === 'mobile.togglePinTask');
    assert.equal(pinCalls.length, 1, 'expected exactly 1 togglePinTask (offline_draft_1 pinned, widget_draft_2 cancelled out)');
    assert.equal(pinCalls[0].payload.syncKey, 'local:mob_offline_draft_1');

    const dispCalls = calls.filter(c => c.action === 'mobile.dispatchTask');
    assert.equal(dispCalls.length, 1);
    assert.equal(dispCalls[0].payload.syncKey, 'local:mob_offline_draft_1');
    assert.equal(dispCalls[0].payload.stationId, 'st_gpu');
  });

  it('drainWidgetQueuesToOfflineMailbox uploads widget creates & ledger actions to mailbox and leaves dispatch/postpone_overdue intact', async () => {
    let pendingActions: PendingWidgetAction[] = [
      { id: 'a1', taskId: 't_1', syncKey: 'yunxiao:org:1', action: 'complete', at: 200 },
      {
        id: 'a2',
        taskId: 't_2',
        syncKey: 'local:t2',
        action: 'edit_task',
        at: 201,
        payload: { title: '离线编辑标题', priority: 4 },
      },
      { id: 'a3', taskId: 't_2', syncKey: 'local:t2', action: 'toggle_pin', at: 202 },
      { id: 'a4', taskId: 't_3', syncKey: 'local:t3', action: 'dispatch', stationId: 'st-1', at: 203 },
      { id: 'a5', taskId: '__all__', action: 'postpone_overdue', at: 204 },
      { id: 'a6', taskId: 'widget_new_1', action: 'edit_task', at: 205, payload: { title: '离线新建+改名' } },
    ];
    let pendingCreates: OfflineTaskDraft[] = [
      { id: 'widget_new_1', title: '初始名', description: '说明', priority: 2, createdAt: 199 },
    ];

    const fakeBridge: StarHelmWidgetBridgeAPI = {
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

    const uploadedCreates: Array<Record<string, unknown>> = [];
    const uploadedOps: Array<Record<string, unknown>> = [];
    const fakeMailbox = {
      async quickCreateTaskOffline(input: Record<string, unknown>) {
        uploadedCreates.push(input);
        return {
          objectKey: 'hosts/mob/ops/1.enc',
          entityKey: String(input.entityKey || 'local:mob_1'),
          opIds: ['op1'],
          hlc: 'hlc1',
          etag: '"e1"',
          envelope: { protocolMajor: 1, protocolMinor: 0, kind: 'ops', spaceId: 'sp', epoch: 1, hostId: 'mob', createdAt: '', ops: [] },
        };
      },
      async appendMobileOps(inputs: Array<Record<string, unknown>>) {
        uploadedOps.push(...inputs);
        return {
          objectKey: 'hosts/mob/ops/2.enc',
          opIds: ['op2'],
          hlc: 'hlc2',
          etag: '"e2"',
          envelope: { protocolMajor: 1, protocolMinor: 0, kind: 'ops', spaceId: 'sp', epoch: 1, hostId: 'mob', createdAt: '', ops: [] },
        };
      },
    };

    const res = await drainWidgetQueuesToOfflineMailbox(fakeMailbox as unknown as OfflineMailboxClient, {
      bridgeOverride: fakeBridge,
      cachedTasks: [{ id: 't_2', syncKey: 'local:t2', pinned: false }],
    });

    assert.equal(res.uploadedCreates, 1);
    assert.equal(res.uploadedActions, 3);
    assert.equal(uploadedCreates[0].title, '离线新建+改名');
    assert.equal(pendingCreates.length, 0);
    // Only dispatch + postpone_overdue remain for desktop online drain!
    assert.deepEqual(
      pendingActions.map(a => a.action),
      ['dispatch', 'postpone_overdue'],
    );
    assert.ok(uploadedOps.some(o => o.entityKey === 'yunxiao:org:1' && o.field === 'lifecycle_bundle'));
    assert.ok(uploadedOps.some(o => o.entityKey === 'local:t2' && o.field === 'title' && o.value === '离线编辑标题'));
    assert.ok(uploadedOps.some(o => o.entityKey === 'local:t2' && o.field === 'pinned' && o.value === true));
  });
});

describe('Silent widget_sync notification handler', () => {
  it('suppresses alerts, banners, sound, and badge for silent=true or eventType=widget_sync', async () => {
    assert.equal(isSilentWidgetSyncData({ silent: true }), true);
    assert.equal(isSilentWidgetSyncData({ silent: 'true' }), true);
    assert.equal(isSilentWidgetSyncData({ eventType: 'widget_sync' }), true);
    assert.equal(isSilentWidgetSyncData({ eventType: 'checkpoint' }), false);

    const handler = createNotificationHandler();
    const silentRes = await handler.handleNotification({
      request: { content: { data: { eventType: 'widget_sync', hostId: 'h1' } } },
    } as never);
    assert.deepEqual(silentRes, {
      shouldShowAlert: false,
      shouldShowBanner: false,
      shouldShowList: false,
      shouldPlaySound: false,
      shouldSetBadge: false,
    });

    const silentFlagRes = resolveNotificationBehavior({
      request: { content: { data: { silent: true } } },
    });
    assert.equal(silentFlagRes.shouldShowAlert, false);
    assert.equal(silentFlagRes.shouldPlaySound, false);

    const normalRes = resolveNotificationBehavior({
      request: { content: { data: { eventType: 'task_done', hostId: 'h1', targetId: 't1' } } },
    });
    assert.deepEqual(normalRes, {
      shouldShowAlert: true,
      shouldShowBanner: true,
      shouldShowList: true,
      shouldPlaySound: true,
      shouldSetBadge: true,
    });
  });
});

describe('syncTasksToHomeWidget deterministic payload hash deduplication', () => {
  it('skips duplicate bridge.updateTasks calls when payload is unchanged and pushes on change or force', async () => {
    resetWidgetSyncDedupCache();
    let updateTasksCount = 0;
    let updateStationsCount = 0;
    const bridge: StarHelmWidgetBridgeAPI = {
      async updateTasks() {
        updateTasksCount++;
        return true;
      },
      async updateStations() {
        updateStationsCount++;
        return true;
      },
      async getPendingActions() {
        return '[]';
      },
      async clearPendingActions() {
        return true;
      },
    };

    const tasks: MobileTaskSummary[] = [
      {
        id: 't1',
        syncKey: 'local:t1',
        title: '去重测试任务',
        status: 'inbox',
        source: 'local',
        priority: 3,
        dueAt: '2026-12-20',
        updatedAt: '2026-12-20T08:00:00Z',
        createdAt: '2026-12-20T07:00:00Z',
      },
    ];
    const stations = [{ id: 'st-1', name: 'Claude', ready: true }];
    const holidays: Record<string, 'off' | 'work'> = { '2026-10-01': 'off' };

    // 1st push -> writes both tasks & stations
    await syncTasksToHomeWidget(tasks, stations, { bridgeOverride: bridge, holidays });
    assert.equal(updateTasksCount, 1);
    assert.equal(updateStationsCount, 1);

    // 2nd identical push -> skipped!
    await syncTasksToHomeWidget(tasks, stations, { bridgeOverride: bridge, holidays });
    assert.equal(updateTasksCount, 1);
    assert.equal(updateStationsCount, 1);

    // 3rd push with force: true -> pushes even though identical!
    await syncTasksToHomeWidget(tasks, stations, { bridgeOverride: bridge, holidays, force: true });
    assert.equal(updateTasksCount, 2);
    assert.equal(updateStationsCount, 2);

    // 4th push with modified task title -> pushes tasks, skips unchanged stations!
    await syncTasksToHomeWidget(
      [{ ...tasks[0], title: '已更新标题' }],
      stations,
      { bridgeOverride: bridge, holidays },
    );
    assert.equal(updateTasksCount, 3);
    assert.equal(updateStationsCount, 2);
  });
});

describe('ConnectClient 401 session_rekey_required clean re-handshake', () => {
  it('invalidates rejected sessionId on 401 session_rekey_required and completes RPC with fresh session', async () => {
    const devPriv = ed25519.utils.randomPrivateKey();
    const devPub = ed25519.getPublicKey(devPriv);
    const hostPriv = ed25519.utils.randomPrivateKey();
    const hostPub = ed25519.getPublicKey(hostPriv);
    const hostId = 'host-rekey-test';

    const host: PairedHostRecord = {
      hostId,
      hostName: 'Rekey-PC',
      hostPubKey: encodeB64Url(hostPub),
      deviceId: 'dev-rekey',
      relayUrl: '',
      lastRoutes: [{ kind: 'lan', baseUrl: 'http://192.168.1.50:3120', priority: 1 }],
    };

    const wsUrls: string[] = [];
    class MockWS {
      readyState = 1;
      onopen: (() => void) | null = null;
      onmessage: ((ev: { data: string }) => void) | null = null;
      onclose: (() => void) | null = null;
      onerror: (() => void) | null = null;
      constructor(url: string) {
        wsUrls.push(url);
        setTimeout(() => this.onopen?.(), 1);
      }
      send() {}
      close() {
        if (this.readyState === 3) return;
        this.readyState = 3;
        this.onclose?.();
      }
    }

    let handshakeNum = 0;
    const sessionKeys = new Map<string, { c2sKey: Uint8Array; s2cKey: Uint8Array }>();
    let rpcCalls = 0;

    const mockFetch: typeof fetch = (async (input: string | URL | Request, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith('/health')) {
        return new Response(JSON.stringify({ ok: true }), { status: 200 });
      }
      if (url.endsWith('/api/handshake')) {
        handshakeNum++;
        const req = JSON.parse(String(init?.body || '{}')) as {
          clientXPub: string;
          tsMs: number;
          nonce: string;
        };
        const hostX = generateX25519Keypair();
        const th = handshakeTranscriptHash(
          hostId,
          hostPub,
          devPub,
          decodeB64Url(req.clientXPub),
          hostX.pub,
          req.tsMs,
          req.nonce,
        );
        const shared = x25519SharedSecret(hostX.priv, decodeB64Url(req.clientXPub));
        const keys = deriveSessionKeys(shared, th);
        const sid = `rekey-sess-${handshakeNum}`;
        sessionKeys.set(sid, keys);
        return new Response(
          JSON.stringify({
            sessionId: sid,
            token: `tok-${handshakeNum}`,
            hostXPub: encodeB64Url(hostX.pub),
            hostSignature: encodeB64Url(ed25519.sign(th, hostPriv)),
            expiresAtMs: Date.now() + 3600_000,
          }),
          { status: 200 },
        );
      }
      if (url.endsWith('/api/rpc')) {
        rpcCalls++;
        const body = JSON.parse(String(init?.body || '{}')) as { sessionId: string };
        if (rpcCalls === 1) {
          assert.equal(body.sessionId, 'rekey-sess-1');
          return new Response(JSON.stringify({ code: 'session_rekey_required', error: 'rekey' }), {
            status: 401,
            headers: { 'Content-Type': 'application/json' },
          });
        }
        assert.equal(body.sessionId, 'rekey-sess-2', 'retry must use freshly handshaked session');
        const keys = sessionKeys.get(body.sessionId)!;
        const respTs = Date.now();
        const respNonce = randomBytes(12);
        const ct = encryptAesGcm(
          keys.s2cKey,
          respNonce,
          utf8ToBytes(JSON.stringify({ ok: true, data: { tasks: [{ id: 't_ok' }] } })),
          utf8ToBytes(`${body.sessionId}|${respTs}`),
        );
        return new Response(
          JSON.stringify({
            sessionId: body.sessionId,
            tsMs: respTs,
            nonce: encodeB64Url(respNonce),
            ciphertext: encodeB64Url(ct),
          }),
          { status: 200 },
        );
      }
      return new Response('not found', { status: 404 });
    }) as typeof fetch;

    const client = new ConnectClient({
      host,
      devicePub: devPub,
      devicePriv: devPriv,
      devicePubB64: encodeB64Url(devPub),
      fetchImpl: mockFetch,
      wsCtor: MockWS as unknown as typeof WebSocket,
    });

    try {
      const data = await client.call<{ tasks: Array<{ id: string }> }>('mobile.listTasks', {});
      assert.equal(data.tasks[0].id, 't_ok');
      assert.equal(handshakeNum, 2);
      assert.equal(wsUrls.length, 2);
      assert.ok(wsUrls[0].includes('sid=rekey-sess-1'));
      assert.ok(wsUrls[1].includes('sid=rekey-sess-2'));
    } finally {
      client.stop();
    }
  });
});

describe('Android widget plugin real-time push sync, calendar refresh & offline edit overlay invariants', () => {
  it('verifies generated Kotlin/XML templates include push receiver, non-cancelling WorkManager policy, calendar refresh button, and edit/pin overlays', async () => {
    const fs = await import('node:fs');
    const path = await import('node:path');
    const workerSrc = fs.readFileSync(
      path.resolve(import.meta.dirname, '../plugins/starhelmWidgetSyncWorker.js'),
      'utf8',
    );
    const pluginSrc = fs.readFileSync(
      path.resolve(import.meta.dirname, '../plugins/withStarHelmWidget.js'),
      'utf8',
    );

    assert.ok(workerSrc.includes('PASSIVE_COOLDOWN_MS = 20_000L'));
    assert.equal(workerSrc.includes('ExistingWorkPolicy.REPLACE'), false);
    assert.ok(workerSrc.includes('ExistingWorkPolicy.KEEP'));
    assert.ok(workerSrc.includes('ExistingWorkPolicy.APPEND_OR_REPLACE'));
    assert.ok(workerSrc.includes('KEY_SYNC_AGAIN'));
    assert.ok(workerSrc.includes('class StarHelmPushSyncReceiver : BroadcastReceiver()'));
    assert.ok(workerSrc.includes('com.google.android.c2dm.intent.RECEIVE'));

    assert.ok(pluginSrc.includes('StarHelmPushSyncReceiver'));
    assert.ok(pluginSrc.includes('com.google.android.c2dm.permission.SEND'));
    assert.ok(pluginSrc.includes('cal_btn_refresh'));
    assert.ok(pluginSrc.includes('ACTION_CAL_REFRESH'));
    assert.ok(pluginSrc.includes('cal_manual_refresh'));
    assert.ok(pluginSrc.includes('cal_today'));
    assert.ok(pluginSrc.includes('computePendingFieldOverridesLocked'));
    assert.equal(pluginSrc.includes('"list_switch_view"'), false);
    assert.equal(pluginSrc.includes('"list_set_status"'), false);
    assert.equal(pluginSrc.includes('"widget_open_detail"'), false);
  });
});
