import assert from 'node:assert/strict';
import { describe, it } from 'node:test';
import {
  encodeB64Url,
  generateEd25519Keypair,
  randomBytes,
} from '../src/crypto/e2ee.ts';
import {
  enqueuePendingOutboxToKV,
  loadPendingOutboxFromKV,
  removePendingOutboxFromKV,
  type SimpleKVStorage,
} from '../src/storage/spaceStore.ts';
import {
  OfflineMailboxClient,
  replaySyncOpsToTasks,
  type MobileOfflineOpRecord,
} from '../src/transport/mailboxSync.ts';
import {
  SpaceRouter,
  alignTaskDetailToLocalId,
  drainPendingOutbox,
  enrichSpaceRoutedPayload,
  isLiveControlAction,
  isMatchingTaskDetail,
  type OutboxRpcClient,
} from '../src/transport/spaceRouter.ts';
import {
  drainWidgetAndOfflineQueues,
  projectWidgetItems,
  type PendingWidgetAction,
  type StarHelmWidgetBridgeAPI,
} from '../src/widget/widgetSync.ts';
import type { MobileSyncSpaceInfo, MobileTaskDetail, MobileTaskSummary, OfflineMailboxConfig } from '../src/types.ts';

function createMemoryKV(): SimpleKVStorage {
  const map = new Map<string, string>();
  return {
    async getItem(key: string) {
      return map.has(key) ? map.get(key)! : null;
    },
    async setItem(key: string, value: string) {
      map.set(key, value);
    },
    async removeItem(key: string) {
      map.delete(key);
    },
  };
}

describe('Cross-host callSpaceRouted syncKey enrichment, owner routing & detail alignment', () => {
  const spaceInfo: MobileSyncSpaceInfo = {
    spaceId: 'sp-f3',
    groupEpoch: 1,
    mailboxKind: 'relay',
    peers: [
      {
        hostId: 'host-A',
        hostName: '办公主台式',
        hostPubKey: 'pub-A',
        online: true,
        activeRuns: 1,
        routes: [{ kind: 'lan', baseUrl: 'http://192.168.1.10:3120' }],
      },
      {
        hostId: 'host-B',
        hostName: '随身笔记本',
        hostPubKey: 'pub-B',
        online: true,
        activeRuns: 0,
        routes: [{ kind: 'lan', baseUrl: 'http://192.168.1.11:3120' }],
      },
    ],
  };

  it('routes all single-task live/owner actions (including attachImage & getTaskDetail) directly to online ownerHostId', () => {
    const router = new SpaceRouter(spaceInfo, 'host-B');
    const ownerActions = [
      'mobile.getTaskScreen',
      'mobile.getTaskDetail',
      'mobile.sendSteer',
      'mobile.replyCheckpoint',
      'mobile.adviseCheckpoint',
      'mobile.sendTerminalInput',
      'mobile.cancelCurrentTurn',
      'mobile.abortTask',
      'mobile.reviewRework',
      'mobile.reviewAccept',
      'mobile.enqueueMessage',
      'mobile.withdrawQueued',
      'mobile.attachImage',
    ];
    for (const action of ownerActions) {
      assert.equal(isLiveControlAction(action), true, `expected ${action} in LIVE_CONTROL_ACTIONS`);
      const dec = router.routeAction(action, {
        task: { id: 'tsk_B_1', syncKey: 'yunxiao:org1:YX-42', ownerHostId: 'host-A', ownerHostName: '办公主台式' },
      });
      assert.equal(dec.hostId, 'host-A');
      assert.equal(dec.routedToOwner, true);
      assert.equal(dec.kind, 'live_control');
    }
  });

  it('enrichSpaceRoutedPayload auto-populates syncKey from ctx.task, selectedTask, or tasks list', () => {
    const selectedTask: Pick<MobileTaskDetail, 'id' | 'syncKey'> = {
      id: 'tsk_B_sel',
      syncKey: 'yunxiao:org1:SEL-9',
    };
    const tasks: Array<Pick<MobileTaskSummary, 'id' | 'syncKey'>> = [
      { id: 'tsk_B_list', syncKey: 'dida365:proj:LIST-7' },
      { id: 'tsk_B_list2', syncKey: 'local:abc_2' },
    ];

    // 1. From ctx.task
    const p1 = enrichSpaceRoutedPayload(
      'mobile.attachImage',
      { taskId: 'tsk_B_ctx', name: 'shot.png', mimeType: 'image/png', dataBase64: 'AA==' },
      { task: { id: 'tsk_B_ctx', syncKey: 'yunxiao:org1:CTX-1' } },
      { selectedTask, tasks },
    );
    assert.equal(p1.syncKey, 'yunxiao:org1:CTX-1');

    // 2. From selectedTaskRef fallback
    const p2 = enrichSpaceRoutedPayload(
      'mobile.sendSteer',
      { taskId: 'tsk_B_sel', text: '继续执行' },
      { ownerHostId: 'host-A' },
      { selectedTask, tasks },
    );
    assert.equal(p2.syncKey, 'yunxiao:org1:SEL-9');

    // 3. From tasksRef fallback
    const p3 = enrichSpaceRoutedPayload(
      'mobile.getTaskDetail',
      { taskId: 'tsk_B_list' },
      { ownerHostId: 'host-A' },
      { selectedTask, tasks },
    );
    assert.equal(p3.syncKey, 'dida365:proj:LIST-7');

    // 4. Never overwrites explicit syncKey
    const p4 = enrichSpaceRoutedPayload(
      'mobile.getTaskScreen',
      { taskId: 'tsk_B_sel', syncKey: 'explicit:key' },
      { task: { id: 'tsk_B_sel', syncKey: 'yunxiao:org1:SEL-9' } },
      { selectedTask, tasks },
    );
    assert.equal(p4.syncKey, 'explicit:key');

    // 5. Auto-populates syncKeys array for batch mobile.dispatchTask
    const p5 = enrichSpaceRoutedPayload(
      'mobile.dispatchTask',
      { taskIds: ['tsk_B_sel', 'tsk_B_list', 'tsk_unknown'], stationId: 'st-1' },
      { targetHostId: 'host-A' },
      { selectedTask, tasks },
    );
    assert.deepEqual(p5.syncKeys, ['yunxiao:org1:SEL-9', 'dida365:proj:LIST-7', '']);
  });

  it('matches cross-host task detail by syncKey and preserves local list ID when Host A ID differs from Host B ID', () => {
    const remoteDetailFromHostA: MobileTaskDetail = {
      id: 'tsk_A_999',
      syncKey: 'yunxiao:org1:YX-42',
      title: '跨机实时步骤任务',
      st: 'running',
      ownerHostId: 'host-A',
      ownerHostName: '办公主台式',
      steps: [{ id: 1, kind: 'assistant', title: 'Host A 最新步骤' }],
    };

    assert.equal(
      isMatchingTaskDetail(remoteDetailFromHostA, { id: 'tsk_B_101', syncKey: 'yunxiao:org1:YX-42' }),
      true,
    );
    assert.equal(
      isMatchingTaskDetail(remoteDetailFromHostA, { id: 'tsk_B_101', syncKey: 'yunxiao:org1:OTHER' }),
      false,
    );

    const aligned = alignTaskDetailToLocalId(remoteDetailFromHostA, 'tsk_B_101', 'yunxiao:org1:YX-42');
    assert.equal(aligned.id, 'tsk_B_101');
    assert.equal(aligned.syncKey, 'yunxiao:org1:YX-42');
    assert.equal(aligned.steps?.[0]?.title, 'Host A 最新步骤');
  });
});

describe('Widget offline queue & pendingOutbox cross-host syncKey + idempotency', () => {
  it('projects syncKey on WidgetTaskItem and sends stable clientRequestId + deterministic syncKey on offline creates and actions', async () => {
    const now = new Date(2026, 11, 20, 10, 0, 0, 0);
    const projected = projectWidgetItems(
      [
        {
          id: 'tsk_A_1',
          syncKey: 'yunxiao:org1:W-1',
          title: '小组件同步任务',
          status: 'inbox',
          source: 'yunxiao',
          priority: 3,
          updatedAt: '2026-12-20T09:00:00Z',
          createdAt: '2026-12-20T08:00:00Z',
        },
      ],
      now,
    );
    assert.equal(projected[0].syncKey, 'yunxiao:org1:W-1');

    const calls: Array<{
      action: string;
      payload: Record<string, unknown>;
      opts?: { idempotent?: boolean; clientRequestId?: string; timeoutMs?: number };
    }> = [];

    let pendingActions: PendingWidgetAction[] = [
      { id: 'act_1', taskId: 'tsk_A_1', syncKey: 'yunxiao:org1:W-1', action: 'complete', at: 1 },
      { id: 'act_2', taskId: 'tsk_A_2', syncKey: 'yunxiao:org1:W-2', action: 'reopen', at: 2 },
      { id: 'act_3', taskId: 'tsk_A_3', syncKey: 'yunxiao:org1:W-3', action: 'toggle_pin', at: 3 },
      { id: 'act_4', taskId: 'tsk_A_4', syncKey: 'yunxiao:org1:W-4', action: 'shelve', at: 4 },
      { id: 'act_5', taskId: 'tsk_A_5', syncKey: 'yunxiao:org1:W-5', action: 'dispatch', stationId: 'st-1', at: 5 },
      {
        id: 'act_6',
        taskId: 'tsk_A_6',
        syncKey: 'yunxiao:org1:W-6',
        action: 'edit_task',
        at: 6,
        payload: { title: '跨机修改后标题' },
      },
    ];
    let pendingCreates = [
      {
        id: 'widget_20261220_8888',
        title: '断网快速创建',
        description: '切机重试绝不重复',
        startAt: '2026-12-20',
        due: '2026-12-22',
        priority: 3,
        dispatchAfter: true,
        stationId: 'st-2',
        createdAt: 100,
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
        return JSON.stringify(pendingCreates);
      },
      async removePendingCreates(idsJson: string) {
        const ids = new Set<string>(JSON.parse(idsJson));
        pendingCreates = pendingCreates.filter(c => !ids.has(c.id));
        return true;
      },
    };

    // Simulate first attempt on Host A where createTask response drops after server commit
    let failCreateOnce = true;
    const hostBClient = {
      async call<T = unknown>(
        action: string,
        payload: Record<string, unknown> = {},
        opts?: { idempotent?: boolean; clientRequestId?: string; timeoutMs?: number },
      ): Promise<T> {
        calls.push({ action, payload, opts });
        if (action === 'mobile.createTask' && failCreateOnce) {
          failCreateOnce = false;
          throw new Error('connection dropped after commit');
        }
        if (action === 'mobile.getTaskDetail') {
          // Host B resolves by syncKey even though taskId is Host A's ID
          assert.equal(payload.syncKey, 'yunxiao:org1:W-6');
          return {
            task: {
              id: 'tsk_B_666',
              syncKey: 'yunxiao:org1:W-6',
              title: '旧标题',
              description: '',
              priority: 1,
            },
          } as T;
        }
        if (action === 'mobile.createTask') {
          return { task: { id: 'tsk_B_new', syncKey: String(payload.syncKey || '') } } as T;
        }
        return { ok: true } as T;
      },
    };

    const pass1 = await drainWidgetAndOfflineQueues(hostBClient, 'st-def', fakeBridge);
    assert.equal(pass1.syncedActions, 6);
    assert.equal(pass1.syncedCreates, 0);
    assert.equal(pendingActions.length, 0);
    assert.equal(pendingCreates.length, 1);

    // Verify all 6 offline actions passed syncKey
    assert.equal(calls.find(c => c.action === 'mobile.closeTask')?.payload.syncKey, 'yunxiao:org1:W-1');
    assert.equal(calls.find(c => c.action === 'mobile.reopenTask')?.payload.syncKey, 'yunxiao:org1:W-2');
    assert.equal(calls.find(c => c.action === 'mobile.togglePinTask')?.payload.syncKey, 'yunxiao:org1:W-3');
    assert.equal(calls.find(c => c.action === 'mobile.shelveTask')?.payload.syncKey, 'yunxiao:org1:W-4');
    assert.equal(calls.find(c => c.action === 'mobile.dispatchTask')?.payload.syncKey, 'yunxiao:org1:W-5');
    assert.equal(calls.find(c => c.action === 'mobile.editTask')?.payload.syncKey, 'yunxiao:org1:W-6');
    assert.equal(calls.find(c => c.action === 'mobile.editTask')?.payload.taskId, 'tsk_B_666');

    // Retry on Host B: must send the exact same clientRequestId and deterministic syncKey
    const pass2 = await drainWidgetAndOfflineQueues(hostBClient, 'st-def', fakeBridge);
    assert.equal(pass2.syncedCreates, 1);
    assert.equal(pendingCreates.length, 0);

    const createCalls = calls.filter(c => c.action === 'mobile.createTask');
    assert.equal(createCalls.length, 2);
    assert.equal(createCalls[0].opts?.clientRequestId, 'widget_20261220_8888');
    assert.equal(createCalls[1].opts?.clientRequestId, 'widget_20261220_8888');
    assert.equal(createCalls[0].payload.syncKey, 'local:mob_widget_20261220_8888');
    assert.equal(createCalls[1].payload.syncKey, 'local:mob_widget_20261220_8888');

    const followDispatch = calls[calls.length - 1];
    assert.equal(followDispatch.action, 'mobile.dispatchTask');
    assert.equal(followDispatch.payload.syncKey, 'local:mob_widget_20261220_8888');
    assert.equal(followDispatch.opts?.clientRequestId, 'widget_20261220_8888:dispatch');
  });

  it('pendingOutbox preserves syncKey and chains offline create/blind-mailbox follow-up attachImage + dispatchTask safely', async () => {
    const kv = createMemoryKV();
    const now = Date.now();
    const entityKey = 'local:mob_blind_001';

    await enqueuePendingOutboxToKV(kv, {
      clientRequestId: `${entityKey}:img:0`,
      action: 'mobile.attachImage',
      syncKey: entityKey,
      payload: { taskId: entityKey, syncKey: entityKey, name: 'err.png', mimeType: 'image/png', dataBase64: 'AAAA' },
      spaceId: 'sp1',
      createdAt: now,
    });
    await enqueuePendingOutboxToKV(kv, {
      clientRequestId: `${entityKey}:dispatch`,
      action: 'mobile.dispatchTask',
      syncKey: entityKey,
      payload: { taskId: entityKey, syncKey: entityKey },
      spaceId: 'sp1',
      createdAt: now + 1,
    });

    const stored = await loadPendingOutboxFromKV(kv);
    assert.equal(stored.length, 2);
    assert.equal(stored[0].syncKey, entityKey);
    assert.equal(stored[1].syncKey, entityKey);

    // First pass: desktop hasn't pulled blind mailbox yet -> returns not found; fresh local:mob_* follow-ups MUST NOT be dropped!
    let mailboxSynced = false;
    const calls: Array<{ action: string; payload: Record<string, unknown> }> = [];
    const client: OutboxRpcClient = {
      async call<T>(action: string, payload: Record<string, unknown> = {}) {
        calls.push({ action, payload });
        if (!mailboxSynced) {
          throw new Error('任务不存在');
        }
        return { ok: true } as T;
      },
    };

    const r1 = await drainPendingOutbox(client, {
      load: () => loadPendingOutboxFromKV(kv),
      remove: id => removePendingOutboxFromKV(kv, id),
      spaceId: 'sp1',
      defaultStationId: 'st-ready',
    });
    assert.equal(r1.drained, 0);
    assert.equal(r1.failed, 2);
    assert.equal(r1.remaining, 2);

    // Second pass after desktop pulls mailbox op: both attachImage and dispatchTask succeed with syncKey & defaultStationId
    mailboxSynced = true;
    const r2 = await drainPendingOutbox(client, {
      load: () => loadPendingOutboxFromKV(kv),
      remove: id => removePendingOutboxFromKV(kv, id),
      spaceId: 'sp1',
      defaultStationId: 'st-ready',
    });
    assert.equal(r2.drained, 2);
    assert.equal(r2.remaining, 0);
    const lastTwo = calls.slice(-2);
    assert.equal(lastTwo[0].action, 'mobile.attachImage');
    assert.equal(lastTwo[0].payload.syncKey, entityKey);
    assert.equal(lastTwo[1].action, 'mobile.dispatchTask');
    assert.equal(lastTwo[1].payload.syncKey, entityKey);
    assert.equal(lastTwo[1].payload.stationId, 'st-ready');
  });
});

describe('Offline blind mailbox replay completeness (active_checkpoint, blob_ref, source_media, start_at, split/release, manuallyArchived)', () => {
  it('replays blob_ref (with remove tombstones), active_checkpoint, source_media, start_at, split_children, release, and manuallyArchived filtering', () => {
    const ops: MobileOfflineOpRecord[] = [
      // Task 1: active task with checkpoint, start_at, blob_ref add + remove, source_media, split_children, release waiting_gate
      {
        opId: 'op1',
        hlc: '0000019500000001-0001-hostA',
        hostId: 'hostA',
        entityType: 'task',
        entityKey: 'yunxiao:org1:T1',
        field: 'title',
        opKind: 'set',
        valueJson: JSON.stringify('带完整元数据的离线任务'),
        createdAt: '2026-12-20T08:00:00Z',
      },
      {
        opId: 'op2',
        hlc: '0000019500000002-0001-hostA',
        hostId: 'hostA',
        entityType: 'task',
        entityKey: 'yunxiao:org1:T1',
        field: 'start_at',
        opKind: 'set',
        valueJson: JSON.stringify('2026-12-20'),
        createdAt: '2026-12-20T08:00:01Z',
      },
      {
        opId: 'op3',
        hlc: '0000019500000003-0001-hostA',
        hostId: 'hostA',
        entityType: 'task',
        entityKey: 'yunxiao:org1:T1',
        field: 'active_checkpoint',
        opKind: 'set',
        valueJson: JSON.stringify({
          checkpoint: { id: 'cp_9', title: '确认发布灰度范围' },
          resolved: false,
        }),
        createdAt: '2026-12-20T08:00:02Z',
      },
      {
        opId: 'op4',
        hlc: '0000019500000004-0001-hostA',
        hostId: 'hostA',
        entityType: 'blob_ref',
        entityKey: 'yunxiao:org1:T1',
        field: 'att:att_keep',
        opKind: 'set',
        valueJson: JSON.stringify({
          id: 'att_keep',
          taskSyncKey: 'yunxiao:org1:T1',
          name: 'architecture.png',
          mimeType: 'image/png',
          sizeBytes: 20480,
          blobSha256: 'deadbeef01',
        }),
        createdAt: '2026-12-20T08:00:03Z',
      },
      {
        opId: 'op5',
        hlc: '0000019500000005-0001-hostA',
        hostId: 'hostA',
        entityType: 'blob_ref',
        entityKey: 'yunxiao:org1:T1',
        field: 'att:att_del',
        opKind: 'set',
        valueJson: JSON.stringify({
          id: 'att_del',
          taskSyncKey: 'yunxiao:org1:T1',
          name: 'obsolete.log',
          mimeType: 'text/plain',
          sizeBytes: 120,
          blobSha256: 'deadbeef02',
        }),
        createdAt: '2026-12-20T08:00:04Z',
      },
      {
        opId: 'op6',
        hlc: '0000019500000006-0001-hostA',
        hostId: 'hostA',
        entityType: 'blob_ref',
        entityKey: 'yunxiao:org1:T1',
        field: 'att:att_del',
        opKind: 'remove',
        valueJson: JSON.stringify({ id: 'att_del', taskSyncKey: 'yunxiao:org1:T1' }),
        createdAt: '2026-12-20T08:00:05Z',
      },
      {
        opId: 'op7',
        hlc: '0000019500000007-0001-hostA',
        hostId: 'hostA',
        entityType: 'task',
        entityKey: 'yunxiao:org1:T1',
        field: 'source_media',
        opKind: 'set',
        valueJson: JSON.stringify([
          {
            id: 'sm_1',
            name: 'bug_shot.jpg',
            kind: 'image',
            mimeType: 'image/jpeg',
            remoteUrl: 'https://cdn.example.com/bug_shot.jpg',
            sizeBytes: 4096,
          },
        ]),
        createdAt: '2026-12-20T08:00:06Z',
      },
      {
        opId: 'op8',
        hlc: '0000019500000008-0001-hostA',
        hostId: 'hostA',
        entityType: 'task',
        entityKey: 'yunxiao:org1:T1',
        field: 'split_children',
        opKind: 'set',
        valueJson: JSON.stringify([{ id: 'c1' }, { id: 'c2' }, { id: 'c3' }]),
        createdAt: '2026-12-20T08:00:07Z',
      },
      {
        opId: 'op9',
        hlc: '0000019500000009-0001-hostA',
        hostId: 'hostA',
        entityType: 'task',
        entityKey: 'yunxiao:org1:T1',
        field: 'release',
        opKind: 'set',
        valueJson: JSON.stringify({
          stage: 'pending_prod',
          deployMode: 'deploy',
          pipelineSteps: [
            { id: 'step_1', title: '构建', status: 'done' },
            { id: 'step_gate', title: '等待人工放行生产', status: 'waiting_gate' },
          ],
        }),
        createdAt: '2026-12-20T08:00:08Z',
      },
      // Task 2: checkpoint created then resolved -> hasCheckpoint should be false/undefined
      {
        opId: 'op10',
        hlc: '0000019500000010-0001-hostA',
        hostId: 'hostA',
        entityType: 'task',
        entityKey: 'yunxiao:org1:T2',
        field: 'title',
        opKind: 'set',
        valueJson: JSON.stringify('审批已关闭任务'),
        createdAt: '2026-12-20T08:01:00Z',
      },
      {
        opId: 'op11',
        hlc: '0000019500000011-0001-hostA',
        hostId: 'hostA',
        entityType: 'task',
        entityKey: 'yunxiao:org1:T2',
        field: 'active_checkpoint',
        opKind: 'set',
        valueJson: JSON.stringify({ checkpoint: { id: 'cp_old', title: '旧审批' }, resolved: false }),
        createdAt: '2026-12-20T08:01:01Z',
      },
      {
        opId: 'op12',
        hlc: '0000019500000012-0001-hostA',
        hostId: 'hostA',
        entityType: 'task',
        entityKey: 'yunxiao:org1:T2',
        field: 'active_checkpoint',
        opKind: 'set',
        valueJson: JSON.stringify({ checkpoint: { id: 'cp_old', title: '旧审批' }, resolved: true }),
        createdAt: '2026-12-20T08:01:02Z',
      },
      // Task 3: manuallyArchived via lifecycle_bundle -> MUST be filtered out
      {
        opId: 'op13',
        hlc: '0000019500000013-0001-hostA',
        hostId: 'hostA',
        entityType: 'task',
        entityKey: 'yunxiao:org1:T3_ARCHIVED',
        field: 'title',
        opKind: 'set',
        valueJson: JSON.stringify('已手工归档隐藏任务'),
        createdAt: '2026-12-20T08:02:00Z',
      },
      {
        opId: 'op14',
        hlc: '0000019500000014-0001-hostA',
        hostId: 'hostA',
        entityType: 'task',
        entityKey: 'yunxiao:org1:T3_ARCHIVED',
        field: 'lifecycle_bundle',
        opKind: 'set',
        valueJson: JSON.stringify({ st: 'done', manuallyArchived: true }),
        createdAt: '2026-12-20T08:02:01Z',
      },
    ];

    const tasks = replaySyncOpsToTasks(ops);
    assert.equal(tasks.length, 2);
    assert.equal(tasks.some(t => t.syncKey === 'yunxiao:org1:T3_ARCHIVED'), false);

    const t1 = tasks.find(t => t.syncKey === 'yunxiao:org1:T1')!;
    assert.ok(t1);
    assert.equal(t1.startAt, '2026-12-20');
    assert.equal(t1.hasCheckpoint, true);
    assert.equal(t1.checkpointId, 'cp_9');
    assert.equal(t1.checkpointTitle, '确认发布灰度范围');
    assert.equal(t1.splitCount, 3);
    assert.equal(t1.releaseStage, 'pending_prod');
    assert.equal(t1.releaseDeployMode, 'deploy');
    assert.equal(t1.waitingGateStepId, 'step_gate');
    assert.equal(t1.waitingGateTitle, '等待人工放行生产');

    // Attachments: att_keep (blob_ref) + sm_1 (source_media), while att_del was removed
    assert.ok(Array.isArray(t1.attachments));
    assert.equal(t1.attachments.length, 2);
    assert.deepEqual(
      t1.attachments.map(a => a.id),
      ['att_keep', 'sm_1'],
    );
    assert.equal(t1.attachments[0].kind, 'image');
    assert.equal(t1.attachments[0].target, 'blob:deadbeef01');
    assert.equal(t1.attachments[1].previewUrl, 'https://cdn.example.com/bug_shot.jpg');

    const t2 = tasks.find(t => t.syncKey === 'yunxiao:org1:T2')!;
    assert.ok(t2);
    assert.equal(Boolean(t2.hasCheckpoint), false);
    assert.equal(t2.checkpointId, undefined);
  });

  it('quickCreateTaskOffline emits start_at op that round-trips cleanly through replaySyncOpsToTasks', async () => {
    const kp = generateEd25519Keypair();
    const cfg: OfflineMailboxConfig = {
      enabled: true,
      spaceId: 'sp-startat',
      epoch: 1,
      mailboxKind: 'relay',
      baseUrl: 'https://relay.example.com',
      epochKeyB64: encodeB64Url(randomBytes(32)),
      mobileDeviceId: 'mob-test-device',
    };
    const fakeFetch: typeof fetch = (async () =>
      new Response('', { status: 200, headers: { etag: '"e1"' } })) as typeof fetch;

    const client = new OfflineMailboxClient({
      config: cfg,
      devicePriv: kp.priv,
      devicePub: kp.pub,
      fetchImpl: fakeFetch,
    });
    const created = await client.quickCreateTaskOffline({
      title: '离线含开始日期任务',
      description: '正文',
      startAt: '2026-12-21',
      dueAt: '2026-12-25',
      priority: 3,
      clientRequestId: 'req_start_1',
    });

    const startOp = created.envelope.ops.find(op => op.field === 'start_at');
    assert.ok(startOp, 'expected start_at op in quickCreateTaskOffline envelope');
    assert.equal(JSON.parse(startOp.valueJson), '2026-12-21');

    const replayed = replaySyncOpsToTasks(created.envelope.ops);
    assert.equal(replayed.length, 1);
    assert.equal(replayed[0].startAt, '2026-12-21');
    assert.equal(replayed[0].dueAt, '2026-12-25');
    assert.equal(replayed[0].syncKey, 'local:mob_req_start_1');
  });
});
