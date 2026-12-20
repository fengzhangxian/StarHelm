import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import { gzipSync } from 'node:zlib';
import { sha256 } from '@noble/hashes/sha256';
import {
  bytesToHex,
  bytesToUtf8,
  decodeB64Url,
  encodeB64Url,
  generateEd25519Keypair,
  randomBytes,
  utf8ToBytes,
} from '../src/crypto/e2ee.ts';
import {
  OfflineMailboxClient,
  deriveEpochSubkeys,
  encryptSyncBlob,
  hydrateTaskBlobsFromMailbox,
  replaySyncOpsToTasks,
  type MobileOfflineOpRecord,
} from '../src/transport/mailboxSync.ts';
import {
  SpaceFailoverCoordinator,
  SpaceRouter,
  attemptSpaceHostFailover,
  drainPendingOutbox,
  enrichSpaceRoutedPayload,
  type OutboxRpcClient,
} from '../src/transport/spaceRouter.ts';
import { buildAutomationRpcPayload } from '../src/utils/automationHelpers.ts';
import {
  drainWidgetAndOfflineQueues,
  drainWidgetQueuesToOfflineMailbox,
  projectWidgetItems,
  resolveOfflineWidgetPeers,
  type OfflineTaskDraft,
  type PendingWidgetAction,
  type StarHelmWidgetBridgeAPI,
  type WidgetPeerOption,
} from '../src/widget/widgetSync.ts';
import type {
  MobileSyncSpaceInfo,
  MobileTaskSummary,
  OfflineMailboxConfig,
  PairedHostRecord,
  PendingOutboxItem,
  TaskStep,
} from '../src/types.ts';

describe('Track F4 Item 1: Automation RPC syncKey enrichment', () => {
  it('populates syncKey for save/delete/toggle/runNow/listRuns/clearRuns from rule or lookup list', () => {
    const rules = [
      { id: 'auto_local_1', syncKey: 'auto:space-1:daily-report' },
      { id: 'auto_local_2' },
    ];

    assert.equal(
      buildAutomationRpcPayload('mobile.saveAutomation', { id: 'auto_local_1', name: '日报' }, rules[0], rules).syncKey,
      'auto:space-1:daily-report',
    );
    assert.equal(
      buildAutomationRpcPayload('mobile.deleteAutomation', { id: 'auto_local_1' }, undefined, rules).syncKey,
      'auto:space-1:daily-report',
    );
    assert.equal(
      buildAutomationRpcPayload('mobile.toggleAutomation', { id: 'auto_local_1', enabled: false }, rules[0], rules)
        .syncKey,
      'auto:space-1:daily-report',
    );
    assert.equal(
      buildAutomationRpcPayload('mobile.runAutomationNow', { id: 'auto_local_1' }, rules[0], rules).syncKey,
      'auto:space-1:daily-report',
    );
    assert.equal(
      buildAutomationRpcPayload('mobile.listAutomationRuns', { limit: 80, automationId: 'auto_local_1' }, undefined, rules)
        .syncKey,
      'auto:space-1:daily-report',
    );
    assert.equal(
      buildAutomationRpcPayload('mobile.clearAutomationRuns', { automationId: 'auto_local_1' }, undefined, rules)
        .syncKey,
      'auto:space-1:daily-report',
    );
    assert.equal(
      buildAutomationRpcPayload('mobile.deleteAutomation', { id: 'auto_local_2' }, rules[1], rules).syncKey,
      undefined,
    );
  });
});

describe('Track F4 Item 2: scheduleDetailRefresh routing, offline failover & cross-host outbox dispatch', () => {
  it('routes scheduleDetailRefresh mobile.getTaskDetail to online ownerHostId with syncKey instead of activeHost', () => {
    const spaceInfo: MobileSyncSpaceInfo = {
      spaceId: 'sp-multi',
      groupEpoch: 1,
      mailboxKind: 'relay',
      peers: [
        {
          hostId: 'host-A',
          hostName: '办公台式 A',
          hostPubKey: 'pub-A',
          online: true,
          activeRuns: 0,
          routes: [{ kind: 'lan', baseUrl: 'http://192.168.1.10:3120' }],
        },
        {
          hostId: 'host-B',
          hostName: '研发主机 B',
          hostPubKey: 'pub-B',
          online: true,
          activeRuns: 1,
          routes: [{ kind: 'lan', baseUrl: 'http://192.168.1.11:3120' }],
        },
      ],
    };

    const router = new SpaceRouter(spaceInfo, 'host-A');
    const selectedTask = {
      id: 'tsk_local_on_A',
      syncKey: 'yunxiao:org1:TASK-88',
      ownerHostId: 'host-B',
      ownerHostName: '研发主机 B',
    };

    const decision = router.routeAction('mobile.getTaskDetail', {
      task: selectedTask,
      ownerHostId: selectedTask.ownerHostId,
    });
    assert.equal(decision.hostId, 'host-B');
    assert.equal(decision.routedToOwner, true);
    assert.equal(decision.kind, 'live_control');

    const enriched = enrichSpaceRoutedPayload(
      'mobile.getTaskDetail',
      { taskId: selectedTask.id },
      { task: selectedTask, ownerHostId: selectedTask.ownerHostId },
      { selectedTask },
    );
    assert.equal(enriched.syncKey, 'yunxiao:org1:TASK-88');

    // Verify App.tsx scheduleDetailRefresh calls callSpaceRoutedRef rather than client.call directly
    const appSrc = readFileSync(fileURLToPath(new URL('../App.tsx', import.meta.url).href), 'utf8');
    const schedIdx = appSrc.indexOf('const scheduleDetailRefresh = (tid: string)');
    assert.ok(schedIdx > 0, 'expected scheduleDetailRefresh in App.tsx');
    const schedBlock = appSrc.slice(schedIdx, schedIdx + 900);
    assert.ok(
      schedBlock.includes('callSpaceRoutedRef'),
      'scheduleDetailRefresh must route mobile.getTaskDetail through callSpaceRoutedRef',
    );
    assert.equal(
      schedBlock.includes("client\n              .call") || schedBlock.includes('client.call('),
      false,
      'scheduleDetailRefresh must not call activeHost client.call directly',
    );
  });

  it('probes same-space peers in buildSpaceFailoverOrder, switches activeHost on connect, and respects cooldown', async () => {
    const hosts: PairedHostRecord[] = [
      {
        hostId: 'host-A',
        hostName: '主办公机',
        hostPubKey: 'pub-A',
        deviceId: 'dev-1',
        relayUrl: 'https://relay.test',
        lastRoutes: [],
        spaceId: 'sp-1',
        online: true,
        activeRuns: 2,
      },
      {
        hostId: 'host-B',
        hostName: '备用台式',
        hostPubKey: 'pub-B',
        deviceId: 'dev-1',
        relayUrl: 'https://relay.test',
        lastRoutes: [],
        spaceId: 'sp-1',
        online: true,
        activeRuns: 1,
      },
      {
        hostId: 'host-C',
        hostName: '随身本',
        hostPubKey: 'pub-C',
        deviceId: 'dev-1',
        relayUrl: 'https://relay.test',
        lastRoutes: [],
        spaceId: 'sp-1',
        online: true,
        activeRuns: 0,
      },
      {
        hostId: 'host-D-disabled',
        hostName: '未开移动端',
        hostPubKey: 'pub-D',
        deviceId: 'dev-1',
        relayUrl: 'https://relay.test',
        lastRoutes: [],
        spaceId: 'sp-1',
        online: true,
        activeRuns: 0,
        connectEnabled: false,
      },
      {
        hostId: 'host-E-peer-relay-only',
        hostName: '仅桌面互联',
        hostPubKey: 'pub-E',
        deviceId: 'dev-1',
        relayUrl: 'https://relay.test',
        lastRoutes: [],
        spaceId: 'sp-1',
        online: true,
        activeRuns: 0,
        connectEnabled: true,
        mobileConnectEnabled: false,
      },
    ];

    let now = 100_000;
    const coord = new SpaceFailoverCoordinator({ cooldownMs: 10_000, now: () => now });
    const switched: string[] = [];
    let allOfflineCount = 0;

    // host-C has fewer activeRuns than host-B so buildSpaceFailoverOrder tries host-C first, then host-B
    const r1 = await coord.handleOffline({
      hosts,
      activeHostId: 'host-A',
      probeHost: async h => h.hostId === 'host-B',
      onSwitchHost: id => {
        switched.push(id);
      },
      onAllOffline: () => {
        allOfflineCount++;
      },
    });
    assert.deepEqual(r1.probedHostIds, ['host-C', 'host-B']);
    assert.equal(r1.switchedToHostId, 'host-B');
    assert.deepEqual(switched, ['host-B']);
    assert.equal(allOfflineCount, 0);

    // Within cooldown window, skips redundant probing but still allows onAllOffline so mailbox never deadlocks
    now += 2_000;
    const r2 = await coord.handleOffline({
      hosts,
      activeHostId: 'host-A',
      probeHost: async () => true,
      onSwitchHost: id => {
        switched.push(id);
      },
      onAllOffline: () => {
        allOfflineCount++;
      },
    });
    assert.equal(r2.skippedByCooldown, true);
    assert.equal(allOfflineCount, 1);

    // After reset (e.g. reconnected) and all peers fail -> onAllOffline fires even though peers had online: true
    coord.reset();
    const r3 = await coord.handleOffline({
      hosts,
      activeHostId: 'host-A',
      probeHost: async () => false,
      onSwitchHost: id => {
        switched.push(id);
      },
      onAllOffline: () => {
        allOfflineCount++;
      },
    });
    assert.deepEqual(r3.probedHostIds, ['host-C', 'host-B']);
    assert.equal(r3.switchedToHostId, null);
    assert.equal(r3.allPeersUnreachable, true);
    assert.equal(allOfflineCount, 2);

    // Standalone / direct attemptSpaceHostFailover skips connectEnabled === false AND mobileConnectEnabled === false
    const direct = await attemptSpaceHostFailover({
      hosts,
      activeHostId: 'host-A',
      probeHost: async () => false,
    });
    assert.equal(direct.probedHostIds.includes('host-D-disabled'), false);
    assert.equal(direct.probedHostIds.includes('host-E-peer-relay-only'), false);
  });

  it('drainPendingOutbox creates & dispatches directly on targetHostId peer and preserves failed dispatches for retry', async () => {
    let items: PendingOutboxItem[] = [
      {
        id: 'ob_1',
        clientRequestId: 'req_cross_1',
        action: 'mobile.createTask',
        syncKey: 'local:mob_req_cross_1',
        payload: {
          title: '定向派发到 PC B 的离线任务',
          description: '正文',
          priority: 3,
          dispatchAfter: true,
          targetHostId: 'host-B',
        },
        spaceId: 'sp-1',
        createdAt: 1000,
      },
    ];

    const hostACalls: Array<{ action: string; payload: Record<string, unknown> }> = [];
    const hostBCalls: Array<{ action: string; payload: Record<string, unknown> }> = [];
    let failDispatchOnB = true;

    const clientA: OutboxRpcClient = {
      async call<T>(action: string, payload: Record<string, unknown> = {}) {
        hostACalls.push({ action, payload });
        return { task: { id: 'tsk_A_wrong', syncKey: String(payload.syncKey || '') } } as T;
      },
    };
    const clientB: OutboxRpcClient = {
      async call<T>(action: string, payload: Record<string, unknown> = {}) {
        hostBCalls.push({ action, payload });
        if (action === 'mobile.createTask') {
          return { task: { id: 'tsk_B_right', syncKey: String(payload.syncKey || '') } } as T;
        }
        if (action === 'mobile.dispatchTask' && failDispatchOnB) {
          throw new Error('station busy on B');
        }
        return { ok: true } as T;
      },
    };

    // Pass 1: create succeeds on B, dispatch fails on B -> MUST NOT swallow error; enqueues retryable dispatch!
    const r1 = await drainPendingOutbox(clientA, {
      load: async () => [...items],
      remove: async id => {
        items = items.filter(x => x.clientRequestId !== id && x.id !== id);
      },
      enqueue: async next => {
        items.push({ ...next, id: `enq_${items.length + 1}` });
      },
      spaceId: 'sp-1',
      defaultStationId: 'codex',
      activeHostId: 'host-A',
      getOrConnectPeerClient: async targetId => (targetId === 'host-B' ? clientB : null),
    });

    assert.equal(hostACalls.length, 0, 'must NOT create task on activeHost A when targetHostId is host-B');
    assert.deepEqual(
      hostBCalls.map(c => c.action),
      ['mobile.createTask', 'mobile.dispatchTask'],
    );
    assert.equal(r1.failed, 1);
    assert.equal(r1.remaining, 1);
    assert.equal(items[0].action, 'mobile.dispatchTask');
    assert.equal(items[0].payload.taskId, 'tsk_B_right');
    assert.equal(items[0].payload.targetHostId, 'host-B');

    // Pass 2: dispatch succeeds on B -> queue empties cleanly
    failDispatchOnB = false;
    const r2 = await drainPendingOutbox(clientA, {
      load: async () => [...items],
      remove: async id => {
        items = items.filter(x => x.clientRequestId !== id && x.id !== id);
      },
      spaceId: 'sp-1',
      defaultStationId: 'codex',
      activeHostId: 'host-A',
      getOrConnectPeerClient: async targetId => (targetId === 'host-B' ? clientB : null),
    });
    assert.equal(r2.drained, 1);
    assert.equal(r2.remaining, 0);
    assert.equal(hostACalls.length, 0);
  });

  it('drainWidgetAndOfflineQueues routes cross-host create+dispatch to targetHostId and keeps failed dispatch retryable', async () => {
    let offlineQueue: OfflineTaskDraft[] = [
      {
        id: 'offline_cross_1',
        title: '小组件定向派发任务',
        description: '跨机执行',
        priority: 4,
        dispatchAfter: true,
        stationId: 'codex',
        targetHostId: 'host-B',
        createdAt: 100,
      },
    ];
    const hostACalls: string[] = [];
    const hostBCalls: Array<{ action: string; payload: Record<string, unknown> }> = [];
    let failDispatch = true;

    const clientA = {
      async call<T>(action: string) {
        hostACalls.push(action);
        return { ok: true } as T;
      },
    };
    const clientB = {
      async call<T>(action: string, payload: Record<string, unknown> = {}) {
        hostBCalls.push({ action, payload });
        if (action === 'mobile.createTask') {
          return { task: { id: 'tsk_B_w1', syncKey: String(payload.syncKey || '') } } as T;
        }
        if (action === 'mobile.dispatchTask' && failDispatch) {
          throw new Error('dispatch failed transiently');
        }
        return { ok: true } as T;
      },
    };

    // Pass 1 without onDispatchError: dispatch failure keeps draft in queue for idempotent retry
    const pass1 = await drainWidgetAndOfflineQueues(
      clientA,
      'codex',
      null,
      {
        load: async () => [...offlineQueue],
        save: async next => {
          offlineQueue = next;
        },
      },
      {
        activeHostId: 'host-A',
        getOrConnectPeerClient: async targetId => (targetId === 'host-B' ? clientB : null),
      },
    );
    assert.equal(hostACalls.length, 0);
    assert.equal(pass1.syncedCreates, 0);
    assert.equal(offlineQueue.length, 1, 'failed dispatch must NOT silently drop the draft');

    // Pass 2: dispatch succeeds on B -> draft cleared
    failDispatch = false;
    const pass2 = await drainWidgetAndOfflineQueues(
      clientA,
      'codex',
      null,
      {
        load: async () => [...offlineQueue],
        save: async next => {
          offlineQueue = next;
        },
      },
      {
        activeHostId: 'host-A',
        getOrConnectPeerClient: async targetId => (targetId === 'host-B' ? clientB : null),
      },
    );
    assert.equal(pass2.syncedCreates, 1);
    assert.equal(offlineQueue.length, 0);
    assert.equal(hostACalls.length, 0);
  });
});

describe('Track F4 Item 3: Widget ownerHostName fallback, offline peers, app offline draft drain & blob hydration', () => {
  it('projectWidgetItems prefers live memberAliases & peers over stale ownerHostName and falls back when peer is unknown', () => {
    const now = new Date(2026, 11, 20, 10, 0, 0, 0);
    const tasks: MobileTaskSummary[] = [
      {
        id: 't1',
        syncKey: 'local:t1',
        title: '缺 ownerHostName 的跨机任务',
        status: 'running',
        source: 'local',
        priority: 3,
        ownerHostId: 'host-B',
        ownerHostName: '',
        updatedAt: '2026-12-20T09:00:00Z',
        createdAt: '2026-12-20T08:00:00Z',
      },
      {
        id: 't2',
        syncKey: 'local:t2',
        title: '已有旧 ownerHostName 的任务',
        status: 'running',
        source: 'local',
        priority: 2,
        ownerHostId: 'host-B',
        ownerHostName: '旧主机名',
        updatedAt: '2026-12-20T09:00:00Z',
        createdAt: '2026-12-20T08:00:00Z',
      },
      {
        id: 't3',
        syncKey: 'local:t3',
        title: '未知离线主机保留显式 ownerHostName',
        status: 'running',
        source: 'local',
        priority: 1,
        ownerHostId: 'host-Z',
        ownerHostName: '显式主机名',
        updatedAt: '2026-12-20T09:00:00Z',
        createdAt: '2026-12-20T08:00:00Z',
      },
    ];
    const peers = [
      { hostId: 'host-A', hostName: '办公主台式', online: true, activeRuns: 0 },
      { hostId: 'host-B', hostName: 'GPU 工作站', online: true, activeRuns: 1 },
    ];

    const projected = projectWidgetItems(tasks, now, peers);
    assert.equal(projected.find(x => x.id === 't1')?.ownerHostName, 'GPU 工作站');
    assert.equal(projected.find(x => x.id === 't2')?.ownerHostName, 'GPU 工作站');
    assert.equal(projected.find(x => x.id === 't3')?.ownerHostName, '显式主机名');

    const projectedAliased = projectWidgetItems(tasks, now, peers, { 'host-B': '自定义算力节点' });
    assert.equal(projectedAliased.find(x => x.id === 't2')?.ownerHostName, '自定义算力节点');
    assert.equal(projectedAliased.find(x => x.id === 't3')?.ownerHostName, '显式主机名');
  });

  it('resolveOfflineWidgetPeers merges fresh peer profiles and marks all peers online=false when Connect hosts failed', () => {
    const cached: WidgetPeerOption[] = [
      { hostId: 'host-A', hostName: '旧名字A', online: true, activeRuns: 2 },
      { hostId: 'host-B', hostName: '主机B', online: true, activeRuns: 1 },
    ];
    const fresh: WidgetPeerOption[] = [
      { hostId: 'host-A', hostName: '新名字A', online: true, activeRuns: 0, maxConcurrency: 6 },
      { hostId: 'host-C', hostName: '新加入主机C', online: true, activeRuns: 0 },
    ];
    const merged = resolveOfflineWidgetPeers(fresh, cached);
    assert.equal(merged.length, 3);
    for (const p of merged) {
      assert.equal(p.online, false, `peer ${p.hostId} must be marked online=false in offline fallback`);
    }
    assert.equal(merged.find(p => p.hostId === 'host-A')?.hostName, '新名字A');
    assert.equal(merged.find(p => p.hostId === 'host-A')?.maxConcurrency, 6);
    assert.equal(merged.find(p => p.hostId === 'host-C')?.hostName, '新加入主机C');
  });

  it('drainWidgetQueuesToOfflineMailbox drains AsyncStorage app offline_* drafts with folded widget edits & dispatch followup', async () => {
    let pendingActions: PendingWidgetAction[] = [
      {
        id: 'act_edit_app_draft',
        taskId: 'offline_app_1',
        action: 'edit_task',
        at: 500,
        payload: { title: '离线编辑后的 App 草稿', priority: 5 },
      },
      {
        id: 'act_pin_app_draft',
        taskId: 'offline_app_1',
        action: 'toggle_pin',
        at: 501,
      },
    ];
    let appOfflineQueue: OfflineTaskDraft[] = [
      {
        id: 'offline_app_1',
        title: '原始 App 离线草稿',
        description: '离线创建说明',
        due: '2026-12-25',
        priority: 2,
        dispatchAfter: true,
        targetHostId: 'host-B',
        createdAt: 400,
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
        return '[]';
      },
      async removePendingCreates() {
        return true;
      },
    };

    const uploadedCreates: Array<Record<string, unknown>> = [];
    const followups: Array<{ syncKey: string; stationId?: string; targetHostId?: string; clientRequestId: string }> = [];

    const fakeMailbox = {
      async quickCreateTaskOffline(input: Record<string, unknown>) {
        uploadedCreates.push(input);
        return {
          objectKey: 'hosts/mob/ops/1.enc',
          entityKey: String(input.entityKey || ''),
          opIds: ['op1'],
          hlc: 'hlc1',
          etag: '"e1"',
          envelope: {
            protocolMajor: 1,
            protocolMinor: 0,
            kind: 'ops',
            spaceId: 'sp',
            epoch: 1,
            hostId: 'mob',
            createdAt: '',
            ops: [],
          },
        };
      },
      async appendMobileOps() {
        return {
          objectKey: 'hosts/mob/ops/2.enc',
          opIds: ['op2'],
          hlc: 'hlc2',
          etag: '"e2"',
          envelope: {
            protocolMajor: 1,
            protocolMinor: 0,
            kind: 'ops',
            spaceId: 'sp',
            epoch: 1,
            hostId: 'mob',
            createdAt: '',
            ops: [],
          },
        };
      },
    };

    const res = await drainWidgetQueuesToOfflineMailbox(fakeMailbox as unknown as OfflineMailboxClient, {
      bridgeOverride: fakeBridge,
      offlineQueueOverride: {
        load: async () => [...appOfflineQueue],
        save: async next => {
          appOfflineQueue = next;
        },
      },
      defaultStationId: 'codex',
      onDispatchFollowup: async p => {
        followups.push(p);
      },
    });

    assert.equal(res.uploadedCreates, 1);
    assert.equal(appOfflineQueue.length, 0);
    assert.equal(pendingActions.length, 0, 'folded actions targeting drained offline_* draft should be cleaned up');
    assert.equal(uploadedCreates.length, 1);
    assert.equal(uploadedCreates[0].title, '离线编辑后的 App 草稿');
    assert.equal(uploadedCreates[0].priority, 5);
    assert.equal(uploadedCreates[0].pinned, true);
    assert.equal(uploadedCreates[0].entityKey, 'local:mob_offline_app_1');
    assert.deepEqual(followups, [
      {
        syncKey: 'local:mob_offline_app_1',
        stationId: 'codex',
        targetHostId: 'host-B',
        clientRequestId: 'offline_app_1:dispatch',
      },
    ]);
  });

  it('OfflineMailboxClient.downloadBlob decrypts & gunzips blobs/<sha>.enc and hydrates screen + steps offline', async () => {
    const kp = generateEd25519Keypair();
    const masterKey = randomBytes(32);
    const cfg: OfflineMailboxConfig = {
      enabled: true,
      spaceId: 'sp-blobs',
      epoch: 2,
      mailboxKind: 'relay',
      baseUrl: 'https://relay.example.test',
      epochKeyB64: encodeB64Url(masterKey),
      mobileDeviceId: 'mob-blob-1',
    };

    const subkeysEpoch2 = deriveEpochSubkeys(decodeB64Url(cfg.epochKeyB64), cfg.spaceId, 2);
    const subkeysEpoch1 = deriveEpochSubkeys(decodeB64Url(cfg.epochKeyB64), cfg.spaceId, 1);

    const screenText = '=== StarHelm 离线终端屏幕 ===\n$ go test ./...\nPASS ok 1.42s\n';
    const screenGz = new Uint8Array(gzipSync(Buffer.from(screenText, 'utf8')));
    const screenSha = bytesToHex(sha256(screenGz));
    const screenCt = encryptSyncBlob(subkeysEpoch2.blobKey, cfg.spaceId, screenSha, screenGz);

    const stepsData: TaskStep[] = [
      { id: 1, ts: '2026-12-20T10:00:00Z', kind: 'tool', title: '执行单元测试' },
      { id: 2, ts: '2026-12-20T10:00:05Z', kind: 'assistant', title: '全部 147 项测试通过' },
    ];
    const stepsGz = new Uint8Array(gzipSync(Buffer.from(JSON.stringify(stepsData), 'utf8')));
    const stepsSha = bytesToHex(sha256(stepsGz));
    // Encrypt steps under previous epoch 1 to also verify same-key epoch lookback!
    const stepsCt = encryptSyncBlob(subkeysEpoch1.blobKey, cfg.spaceId, stepsSha, stepsGz);

    const rawPlain = utf8ToBytes('plain-uncompressed-blob');
    const rawSha = bytesToHex(sha256(rawPlain));
    const rawCt = encryptSyncBlob(subkeysEpoch2.blobKey, cfg.spaceId, rawSha, rawPlain);

    const store = new Map<string, Uint8Array>([
      [`blobs/${screenSha}.enc`, screenCt],
      [`blobs/${stepsSha}.enc`, stepsCt],
      [`blobs/${rawSha}.enc`, rawCt],
    ]);

    const fakeFetch: typeof fetch = (async (input: string | URL | Request) => {
      const url = new URL(String(input));
      const marker = `/v1/sync/spaces/${cfg.spaceId}/objects/`;
      const idx = url.pathname.indexOf(marker);
      assert.ok(idx >= 0);
      const objKey = url.pathname
        .slice(idx + marker.length)
        .split('/')
        .map(s => decodeURIComponent(s))
        .join('/');
      const data = store.get(objKey);
      if (!data) return new Response('not found', { status: 404 });
      return new Response(data, { status: 200, headers: { etag: '"b1"' } });
    }) as typeof fetch;

    const mailbox = new OfflineMailboxClient({
      config: cfg,
      devicePriv: kp.priv,
      devicePub: kp.pub,
      fetchImpl: fakeFetch,
    });

    // 1. Decrypt + auto-gunzip round-trip
    const gotScreen = await mailbox.downloadBlob(screenSha);
    assert.ok(gotScreen);
    assert.equal(bytesToUtf8(gotScreen), screenText);

    // 2. gunzip: false returns exact compressed gzip bytes
    const gotScreenRawGz = await mailbox.downloadBlob(screenSha, { gunzip: false });
    assert.ok(gotScreenRawGz);
    assert.deepEqual(gotScreenRawGz, screenGz);

    // 3. Uncompressed blob passes through cleanly
    const gotPlain = await mailbox.downloadBlob(rawSha);
    assert.ok(gotPlain);
    assert.equal(bytesToUtf8(gotPlain), 'plain-uncompressed-blob');

    // 4. Missing (404) & invalid sha return null
    assert.equal(await mailbox.downloadBlob('a'.repeat(64)), null);
    assert.equal(await mailbox.downloadBlob('not-a-sha256'), null);

    // 5. maxBytes enforced
    await assert.rejects(() => mailbox.downloadBlob(screenSha, { maxBytes: 10 }), /exceeds max/i);

    // 6. replaySyncOpsToTasks preserves screen_blob_sha256 & steps_blob_sha256
    const ops: MobileOfflineOpRecord[] = [
      {
        opId: 'op_b1',
        hlc: '0000019500000100-0001-hostA',
        hostId: 'hostA',
        entityType: 'task',
        entityKey: 'local:blob_task_1',
        field: 'title',
        opKind: 'set',
        valueJson: JSON.stringify('带离线终端快照的任务'),
        createdAt: '2026-12-20T10:00:00Z',
      },
      {
        opId: 'op_b2',
        hlc: '0000019500000101-0001-hostA',
        hostId: 'hostA',
        entityType: 'task',
        entityKey: 'local:blob_task_1',
        field: 'screen_blob_sha256',
        opKind: 'set',
        valueJson: JSON.stringify(screenSha),
        createdAt: '2026-12-20T10:00:01Z',
      },
      {
        opId: 'op_b3',
        hlc: '0000019500000102-0001-hostA',
        hostId: 'hostA',
        entityType: 'task',
        entityKey: 'local:blob_task_1',
        field: 'steps_blob_sha256',
        opKind: 'set',
        valueJson: JSON.stringify(stepsSha),
        createdAt: '2026-12-20T10:00:02Z',
      },
    ];
    const replayed = replaySyncOpsToTasks(ops);
    assert.equal(replayed.length, 1);
    assert.equal(replayed[0].screenBlobSha256, screenSha);
    assert.equal(replayed[0].stepsBlobSha256, stepsSha);

    // 7. hydrateTaskBlobsFromMailbox hydrates both screen and steps (including epoch lookback)
    const hydrated = await hydrateTaskBlobsFromMailbox(mailbox, replayed[0]);
    assert.equal(hydrated.liveScreen, screenText);
    assert.deepEqual(hydrated.steps, stepsData);
  });
});
