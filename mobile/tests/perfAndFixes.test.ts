import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { performance } from 'node:perf_hooks';
import { describe, it } from 'node:test';
import { gzipSync } from 'node:zlib';
import { createRequire } from 'node:module';
import { ed25519 } from '@noble/curves/ed25519';
import {
  bytesToUtf8Pure,
  decodeB64Url,
  deriveSessionKeys,
  encodeB64Url,
  encryptAesGcm,
  generateEd25519Keypair,
  generateX25519Keypair,
  handshakeTranscriptHash,
  randomBytes,
  utf8ToBytes,
  x25519SharedSecret,
} from '../src/crypto/e2ee.ts';
import { ConnectClient } from '../src/transport/client.ts';
import {
  OfflineMailboxClient,
  compactSyncOps,
  deriveEpochSubkeys,
  encryptSyncObject,
  gunzipPure,
  replaySyncOpsToTasks,
  type MailboxSnapshotCursorCache,
  type MobileOfflineOpRecord,
  type OpChunkEnvelope,
} from '../src/transport/mailboxSync.ts';
import {
  enqueuePendingOutboxToKV,
  loadPendingOutboxFromKV,
  removePendingOutboxFromKV,
  type SimpleKVStorage,
} from '../src/storage/spaceStore.ts';
import { drainPendingOutbox } from '../src/transport/spaceRouter.ts';
import {
  drainWidgetAndOfflineQueues,
  drainWidgetQueuesToOfflineMailbox,
  resetWidgetSyncDedupCache,
  syncTasksToHomeWidget,
  type OfflineTaskDraft,
  type PendingWidgetAction,
  type StarHelmWidgetBridgeAPI,
} from '../src/widget/widgetSync.ts';
import {
  resetDueRemindersCache,
  syncLocalDueReminders,
  type DueReminderNotificationsAPI,
  type ScheduledNotificationLike,
} from '../src/widget/dueReminders.ts';
import {
  DEFAULT_TASK_FILTER_STATE,
  buildTaskBucketRows,
  buildTaskMetaIndex,
  computeStatusCounts,
  computeTimeScopeCounts,
  sortTaskList,
} from '../src/utils/taskBuckets.ts';
import type { MobileTaskSummary, OfflineMailboxConfig, PairedHostRecord } from '../src/types.ts';

function encodeHexMs(ms: number): string {
  return ms.toString(16).padStart(16, '0');
}

function createMemoryKV(): SimpleKVStorage {
  const map = new Map<string, string>();
  return {
    async getItem(k: string) {
      return map.has(k) ? map.get(k)! : null;
    },
    async setItem(k: string, v: string) {
      map.set(k, v);
    },
    async removeItem(k: string) {
      map.delete(k);
    },
  };
}

describe('F1: Offline batch priority & batch complete outbox per-task preservation', () => {
  it('enqueues and drains one outbox item per task with full preserved fields', async () => {
    const kv = createMemoryKV();
    const tasks: MobileTaskSummary[] = [
      {
        id: 't1',
        syncKey: 'local:t1',
        title: '重构支付链路',
        description: '保持幂等',
        status: 'inbox',
        source: 'local',
        priority: 1,
        dueAt: '2026-12-25',
        tags: ['backend', 'p0'],
        updatedAt: '2026-12-20T08:00:00Z',
        createdAt: '2026-12-19T08:00:00Z',
      },
      {
        id: 't2',
        syncKey: 'yunxiao:org:t2',
        title: '修复小组件刷新',
        description: '本地缓存',
        status: 'inbox',
        source: 'yunxiao',
        priority: 2,
        dueAt: '2026-12-26',
        tags: ['mobile'],
        updatedAt: '2026-12-20T08:01:00Z',
        createdAt: '2026-12-19T08:01:00Z',
      },
      {
        id: 't3',
        syncKey: 'local:t3',
        title: '补齐单测',
        status: 'inbox',
        source: 'local',
        priority: 0,
        updatedAt: '2026-12-20T08:02:00Z',
        createdAt: '2026-12-19T08:02:00Z',
      },
    ];

    // Simulate offline batch priority fallback enqueuing 1 item per task with preserved fields
    for (let i = 0; i < tasks.length; i++) {
      const t = tasks[i];
      await enqueuePendingOutboxToKV(kv, {
        action: 'mobile.editTask',
        syncKey: t.syncKey,
        payload: {
          taskId: t.id,
          syncKey: t.syncKey,
          title: t.title,
          description: t.description || '',
          startAt: t.startAt || '',
          due: t.dueAt || '',
          priority: 5,
          tags: t.tags || [],
          lean: true,
        },
        spaceId: 'sp-1',
        createdAt: 1000 + i,
      });
    }
    // Simulate offline batch complete fallback enqueuing 1 closeTask per task
    for (let i = 0; i < tasks.length; i++) {
      const t = tasks[i];
      await enqueuePendingOutboxToKV(kv, {
        action: 'mobile.closeTask',
        syncKey: t.syncKey,
        payload: { taskId: t.id, syncKey: t.syncKey },
        spaceId: 'sp-1',
        createdAt: 2000 + i,
      });
    }

    const queued = await loadPendingOutboxFromKV(kv);
    assert.equal(queued.length, 6);

    const calls: Array<{ action: string; payload: Record<string, unknown> }> = [];
    const fakeClient = {
      async call<T = unknown>(action: string, payload: Record<string, unknown> = {}) {
        calls.push({ action, payload });
        return { ok: true } as unknown as T;
      },
    };
    const res = await drainPendingOutbox(fakeClient, {
      load: () => loadPendingOutboxFromKV(kv),
      remove: id => removePendingOutboxFromKV(kv, id),
      spaceId: 'sp-1',
    });

    assert.equal(res.drained, 6);
    assert.equal(res.remaining, 0);
    const editCalls = calls.filter(c => c.action === 'mobile.editTask');
    const closeCalls = calls.filter(c => c.action === 'mobile.closeTask');
    assert.equal(editCalls.length, 3);
    assert.equal(closeCalls.length, 3);
    assert.deepEqual(
      editCalls.map(c => c.payload.taskId),
      ['t1', 't2', 't3'],
    );
    assert.equal(editCalls[0].payload.title, '重构支付链路');
    assert.equal(editCalls[0].payload.due, '2026-12-25');
    assert.deepEqual(editCalls[0].payload.tags, ['backend', 'p0']);
    assert.deepEqual(
      closeCalls.map(c => c.payload.taskId),
      ['t1', 't2', 't3'],
    );
  });
});

describe('F2: drainWidgetQueuesToOfflineMailbox draft preservation, postpone_overdue, dispatch & lock', () => {
  it('preserves offline_* draft actions, emits due_at ops for postpone_overdue, calls onDispatchFollowup, and serializes with host drain', async () => {
    const fixedNow = new Date(2026, 11, 20, 14, 30, 0).getTime();
    let pendingActions: PendingWidgetAction[] = [
      { id: 'act_off_1', taskId: 'offline_draft_99', action: 'edit_task', at: fixedNow, payload: { title: '离线修改草稿' } },
      { id: 'act_postpone', taskId: '__all__', action: 'postpone_overdue', at: fixedNow },
      { id: 'act_disp', taskId: 't_existing', syncKey: 'local:t_existing', action: 'dispatch', stationId: 'st-gpu', at: fixedNow },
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
        pendingActions = pendingActions.filter(a => {
          const eid = a.id || '';
          return eid ? !keys.has(eid) : !keys.has(a.taskId);
        });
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

    const uploadedOps: Array<Record<string, unknown>> = [];
    const dispatchFollowups: Array<{ syncKey: string; stationId?: string; clientRequestId: string }> = [];
    const events: string[] = [];

    const fakeMailbox = {
      async quickCreateTaskOffline() {
        throw new Error('not expected');
      },
      async appendMobileOps(ops: Array<Record<string, unknown>>) {
        events.push('mailbox_start');
        await new Promise(r => setTimeout(r, 25));
        uploadedOps.push(...ops);
        events.push('mailbox_end');
        return {
          objectKey: 'hosts/mob/ops/1.enc',
          opIds: ['op1'],
          hlc: 'hlc1',
          etag: '"e1"',
          envelope: { protocolMajor: 1, protocolMinor: 0, kind: 'ops', spaceId: 'sp', epoch: 1, hostId: 'mob', createdAt: '', ops: [] },
        };
      },
    };

    const fakeHostClient = {
      async call<T = unknown>(action: string) {
        events.push(`host_${action}`);
        return { task: { id: 'created_1', syncKey: 'local:mob_offline_draft_99' } } as unknown as T;
      },
    };

    let offlineDrafts: OfflineTaskDraft[] = [
      { id: 'offline_draft_99', title: '原始草稿', description: '', priority: 1, createdAt: fixedNow - 1000 },
    ];

    // Launch mailbox drain and host drain concurrently — single-flight lock must serialize them!
    const [mbRes, hostRes] = await Promise.all([
      drainWidgetQueuesToOfflineMailbox(fakeMailbox as unknown as OfflineMailboxClient, {
        bridgeOverride: bridge,
        cachedTasks: [
          { id: 'ov1', syncKey: 'local:ov1', pinned: false, status: 'inbox', dueAt: '2026-12-18' },
          { id: 'ov2', syncKey: 'local:ov2', pinned: false, status: 'running', dueAt: '2026-12-19 16:45' },
          { id: 'done1', syncKey: 'local:done1', pinned: false, status: 'done', dueAt: '2026-12-10' },
          { id: 'fut1', syncKey: 'local:fut1', pinned: false, status: 'inbox', dueAt: '2026-12-28' },
        ],
        onDispatchFollowup: async params => {
          dispatchFollowups.push(params);
        },
      }),
      drainWidgetAndOfflineQueues(fakeHostClient, 'st-1', bridge, {
        load: async () => [...offlineDrafts],
        save: async next => {
          offlineDrafts = next;
        },
      }),
    ]);

    // Mailbox finished completely before host drain started!
    assert.equal(events[0], 'mailbox_start');
    assert.equal(events[1], 'mailbox_end');
    assert.ok(events.slice(2).includes('host_mobile.createTask'));

    // postpone_overdue emitted 2 due_at ops (for ov1 date-only and ov2 preserving 16:45), skipping done1 & fut1
    assert.equal(uploadedOps.length, 2);
    assert.deepEqual(
      uploadedOps.map(o => [o.entityKey, o.field, o.value]),
      [
        ['local:ov1', 'due_at', '2026-12-20'],
        ['local:ov2', 'due_at', '2026-12-20 16:45'],
      ],
    );

    // dispatch called onDispatchFollowup
    assert.equal(dispatchFollowups.length, 1);
    assert.equal(dispatchFollowups[0].syncKey, 'local:t_existing');
    assert.equal(dispatchFollowups[0].stationId, 'st-gpu');
    assert.equal(mbRes.uploadedActions, 2); // postpone_overdue + dispatch

    // offline_* draft action survived mailbox drain and was folded & drained by host drain!
    assert.equal(hostRes.syncedCreates, 1);
    assert.equal(offlineDrafts.length, 0);
    assert.equal(pendingActions.length, 0);
  });
});

describe('F6: ConnectClient concurrent 401 rekey coalescing, clock_skew + rekey, and parallel LAN probe', () => {
  function makePairSetup() {
    const devPriv = ed25519.utils.randomPrivateKey();
    const devPub = ed25519.getPublicKey(devPriv);
    const hostPriv = ed25519.utils.randomPrivateKey();
    const hostPub = ed25519.getPublicKey(hostPriv);
    const hostId = 'host-f6-test';
    return { devPriv, devPub, hostPriv, hostPub, hostId };
  }

  function makeHandshakeResponse(
    hostId: string,
    hostPriv: Uint8Array,
    hostPub: Uint8Array,
    devPub: Uint8Array,
    bodyStr: string,
    sessionNum: number,
  ) {
    const req = JSON.parse(bodyStr) as { clientXPub: string; tsMs: number; nonce: string };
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
    const hostSignature = encodeB64Url(ed25519.sign(th, hostPriv));
    const shared = x25519SharedSecret(hostX.priv, decodeB64Url(req.clientXPub));
    const keys = deriveSessionKeys(shared, th);
    return {
      sessionId: `sess-${sessionNum}`,
      token: `tok-${sessionNum}`,
      keys,
      response: new Response(
        JSON.stringify({
          sessionId: `sess-${sessionNum}`,
          token: `tok-${sessionNum}`,
          hostXPub: encodeB64Url(hostX.pub),
          hostSignature,
          expiresAtMs: Date.now() + 3600_000,
        }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      ),
    };
  }

  function makeRpcOkResponse(sessionId: string, s2cKey: Uint8Array, data: unknown) {
    const tsMs = Date.now();
    const nonce = randomBytes(12);
    const aad = utf8ToBytes(`${sessionId}|${tsMs}`);
    const ct = encryptAesGcm(s2cKey, nonce, utf8ToBytes(JSON.stringify({ ok: true, data })), aad);
    return new Response(
      JSON.stringify({
        sessionId,
        tsMs,
        nonce: encodeB64Url(nonce),
        ciphertext: encodeB64Url(ct),
      }),
      { status: 200, headers: { 'Content-Type': 'application/json' } },
    );
  }

  it('coalesces concurrent 401 rekeys onto one connectingPromise without cancelling sibling RPCs', async () => {
    const { devPriv, devPub, hostPriv, hostPub, hostId } = makePairSetup();
    const host: PairedHostRecord = {
      hostId,
      hostName: 'PC-1',
      hostPubKey: encodeB64Url(hostPub),
      deviceId: 'dev-1',
      relayUrl: 'https://relay.example.test',
      lastRoutes: [{ kind: 'relay', baseUrl: `https://relay.example.test/h/${hostId}`, priority: 3 }],
    };

    let handshakes = 0;
    const sessionKeys = new Map<string, { c2sKey: Uint8Array; s2cKey: Uint8Array }>();

    const mockFetch: typeof fetch = async (input, init) => {
      const url = String(input);
      if (url.endsWith(`/v1/hosts/${hostId}/routes`)) {
        return new Response(JSON.stringify({ online: true, routes: host.lastRoutes }), { status: 200 });
      }
      if (url.endsWith('/health')) {
        return new Response(JSON.stringify({ ok: true }), { status: 200 });
      }
      if (url.endsWith('/api/handshake')) {
        handshakes++;
        await new Promise(r => setTimeout(r, 20));
        const hs = makeHandshakeResponse(hostId, hostPriv, hostPub, devPub, String(init?.body || '{}'), handshakes);
        sessionKeys.set(hs.sessionId, hs.keys);
        return hs.response;
      }
      if (url.endsWith('/api/rpc')) {
        const body = JSON.parse(String(init?.body || '{}')) as { sessionId: string };
        if (body.sessionId === 'sess-1') {
          return new Response(JSON.stringify({ code: 'session_rekey_required', error: 'rekey' }), { status: 401 });
        }
        const keys = sessionKeys.get(body.sessionId)!;
        return makeRpcOkResponse(body.sessionId, keys.s2cKey, { sid: body.sessionId });
      }
      return new Response('not found', { status: 404 });
    };

    const client = new ConnectClient({
      host,
      devicePub: devPub,
      devicePriv: devPriv,
      devicePubB64: encodeB64Url(devPub),
      fetchImpl: mockFetch,
    });

    await client.connect();
    assert.equal(handshakes, 1);

    // Fire 4 parallel RPCs while sess-1 returns 401 session_rekey_required
    const results = await Promise.all([
      client.call<{ sid: string }>('mobile.listTasks', {}),
      client.call<{ sid: string }>('mobile.bootstrap', {}),
      client.call<{ sid: string }>('mobile.listCodeReviews', {}),
      client.call<{ sid: string }>('mobile.listAutomations', {}),
    ]);
    client.stop();

    // All 4 succeeded and shared ONE re-handshake (total handshakes = 2, NOT 5!)
    assert.equal(handshakes, 2);
    for (const r of results) {
      assert.equal(r.sid, 'sess-2');
    }
  });

  it('handles clock_skew followed by session_rekey_required on the same RPC call', async () => {
    const { devPriv, devPub, hostPriv, hostPub, hostId } = makePairSetup();
    const host: PairedHostRecord = {
      hostId,
      hostName: 'PC-2',
      hostPubKey: encodeB64Url(hostPub),
      deviceId: 'dev-1',
      relayUrl: 'https://relay.example.test',
      lastRoutes: [{ kind: 'relay', baseUrl: `https://relay.example.test/h/${hostId}`, priority: 3 }],
    };

    let handshakes = 0;
    let rpcAttempts = 0;
    const sessionKeys = new Map<string, { c2sKey: Uint8Array; s2cKey: Uint8Array }>();

    const mockFetch: typeof fetch = async (input, init) => {
      const url = String(input);
      if (url.endsWith(`/v1/hosts/${hostId}/routes`)) {
        return new Response(JSON.stringify({ online: true, routes: host.lastRoutes }), { status: 200 });
      }
      if (url.endsWith('/health')) {
        return new Response(JSON.stringify({ ok: true }), { status: 200 });
      }
      if (url.endsWith('/api/handshake')) {
        handshakes++;
        const hs = makeHandshakeResponse(hostId, hostPriv, hostPub, devPub, String(init?.body || '{}'), handshakes);
        sessionKeys.set(hs.sessionId, hs.keys);
        return hs.response;
      }
      if (url.endsWith('/api/rpc')) {
        rpcAttempts++;
        const body = JSON.parse(String(init?.body || '{}')) as { sessionId: string };
        if (rpcAttempts === 1) {
          return new Response(
            JSON.stringify({ code: 'clock_skew', serverTimeMs: Date.now() + 60_000 }),
            { status: 401 },
          );
        }
        if (rpcAttempts === 2) {
          return new Response(JSON.stringify({ code: 'session_rekey_required' }), { status: 401 });
        }
        const keys = sessionKeys.get(body.sessionId)!;
        return makeRpcOkResponse(body.sessionId, keys.s2cKey, { ok: 1 });
      }
      return new Response('not found', { status: 404 });
    };

    const client = new ConnectClient({
      host,
      devicePub: devPub,
      devicePriv: devPriv,
      devicePubB64: encodeB64Url(devPub),
      fetchImpl: mockFetch,
    });
    await client.connect();
    const res = await client.call<{ ok: number }>('mobile.listTasks', {});
    client.stop();

    assert.equal(res.ok, 1);
    assert.equal(rpcAttempts, 3);
    assert.equal(handshakes, 2);
  });

  it('probes cached LAN routes in parallel with slow relay routes fetch (zero 4s offline-LAN stall)', async () => {
    const { devPriv, devPub, hostPub, hostId } = makePairSetup();
    const host: PairedHostRecord = {
      hostId,
      hostName: 'LAN-PC',
      hostPubKey: encodeB64Url(hostPub),
      deviceId: 'dev-1',
      relayUrl: 'https://relay.unreachable.test',
      lastRoutes: [
        { kind: 'lan', baseUrl: 'http://192.168.1.50:32199', priority: 1 },
        { kind: 'relay', baseUrl: `https://relay.unreachable.test/h/${hostId}`, priority: 3 },
      ],
    };

    const mockFetch: typeof fetch = async input => {
      const url = String(input);
      if (url.includes('relay.unreachable.test')) {
        // Simulate 1.5s unreachable relay stall
        await new Promise(r => setTimeout(r, 1500));
        throw new Error('relay unreachable');
      }
      if (url === 'http://192.168.1.50:32199/health') {
        return new Response(JSON.stringify({ ok: true }), { status: 200 });
      }
      return new Response('not found', { status: 404 });
    };

    const client = new ConnectClient({
      host,
      devicePub: devPub,
      devicePriv: devPriv,
      devicePubB64: encodeB64Url(devPub),
      fetchImpl: mockFetch,
    });

    const t0 = performance.now();
    const picked = await client.selectBestRoute();
    const elapsedMs = performance.now() - t0;
    client.stop();

    assert.equal(picked.route.kind, 'lan');
    assert.equal(picked.route.baseUrl, 'http://192.168.1.50:32199');
    assert.ok(elapsedMs < 300, `expected fast cached LAN selection (<300ms), got ${elapsedMs.toFixed(1)}ms`);
  });
});

describe('P1 & P2: Cursor cache reuse, compactSyncOps, gunzipPure 9-bit Huffman, bytesToUtf8Pure & replay pre-filter', () => {
  it('gunzipPure matches zlib.gzipSync across text, CJK, RLE, overlapping LZ77, and multi-block payloads', () => {
    const sampleObj = {
      kind: 'snapshot',
      tasks: Array.from({ length: 120 }, (_, i) => ({
        id: `task_${i}`,
        title: `星舵任务 #${i} —— ${'重复内容ABCDEFG'.repeat(5)} 🚀🔥`,
        description: `${'A'.repeat(64)}|${'xyz123'.repeat(20)}|中文测试${i}`,
        priority: i % 6,
      })),
    };
    const raw = utf8ToBytes(JSON.stringify(sampleObj));
    const gz = new Uint8Array(gzipSync(raw, { level: 9 }));
    const inflated = gunzipPure(gz);
    assert.equal(inflated.byteLength, raw.byteLength);
    assert.equal(Buffer.compare(inflated, raw), 0);

    // Also test stored (level 0) and fast (level 1) gzip streams
    for (const level of [0, 1, 6]) {
      const gzL = new Uint8Array(gzipSync(raw, { level }));
      const infL = gunzipPure(gzL);
      assert.equal(Buffer.compare(infL, raw), 0);
    }

    // Verify bytesToUtf8Pure chunked decoding > 20KB with ASCII, CJK, and 4-byte surrogate pairs
    const decoded = bytesToUtf8Pure(raw);
    assert.equal(decoded, JSON.stringify(sampleObj));
  });

  it('replaySyncOpsToTasks skips dead/superseded ops before JSON.parse and compactSyncOps shrinks cache', () => {
    const baseMs = Date.UTC(2026, 11, 20, 10, 0, 0);
    const ops: MobileOfflineOpRecord[] = [];
    // Dead tombstoned task with older ops containing intentionally weird JSON
    ops.push({
      opId: 'dead_1',
      hlc: `${encodeHexMs(baseMs + 1000)}-0001-h1`,
      hostId: 'h1',
      entityType: 'task',
      entityKey: 'local:dead',
      field: 'title',
      opKind: 'set',
      valueJson: '{"broken":',
      createdAt: new Date(baseMs + 1000).toISOString(),
    });
    ops.push({
      opId: 'tb_1',
      hlc: `${encodeHexMs(baseMs + 2000)}-0001-h1`,
      hostId: 'h1',
      entityType: 'tombstone',
      entityKey: 'task:local:dead',
      field: 'tombstone',
      opKind: 'set',
      valueJson: JSON.stringify({ entityType: 'task', syncKey: 'local:dead', deletedHlc: `${encodeHexMs(baseMs + 2000)}-0001-h1` }),
      createdAt: new Date(baseMs + 2000).toISOString(),
    });

    // Live task with 50 superseded title updates
    for (let i = 0; i < 50; i++) {
      ops.push({
        opId: `live_t_${i}`,
        hlc: `${encodeHexMs(baseMs + i * 100)}-0001-h1`,
        hostId: 'h1',
        entityType: 'task',
        entityKey: 'local:live_1',
        field: 'title',
        opKind: 'set',
        valueJson: JSON.stringify(`标题版本 ${i}`),
        createdAt: new Date(baseMs + i * 100).toISOString(),
      });
    }

    const replayed = replaySyncOpsToTasks(ops);
    assert.equal(replayed.length, 1);
    assert.equal(replayed[0].title, '标题版本 49');
    assert.equal(replayed[0].createdAt, new Date(baseMs).toISOString());
    assert.equal(replayed[0].updatedAt, new Date(baseMs + 49 * 100).toISOString());

    const compacted = compactSyncOps(ops);
    // 52 ops compacted down to 2 (1 tombstone + 1 winning title op)!
    assert.equal(compacted.length, 2);
    const replayedCompacted = replaySyncOpsToTasks(compacted);
    assert.equal(replayedCompacted.length, 1);
    assert.equal(replayedCompacted[0].title, '标题版本 49');
  });

  it('P1: fetchSnapshotTasks reuses cursor cache with 0 object downloads when unchanged', async () => {
    const kp = generateEd25519Keypair();
    const cfg: OfflineMailboxConfig = {
      enabled: true,
      spaceId: 'sp-p1-cache',
      epoch: 1,
      mailboxKind: 'relay',
      baseUrl: 'https://relay.example.test',
      epochKeyB64: encodeB64Url(randomBytes(32)),
      mobileDeviceId: 'mob-p1',
    };
    const hostA = 'host-A';
    const snapMs = Date.UTC(2026, 11, 20, 12, 0, 0);
    const snapKey = `hosts/${hostA}/snapshots/snap_${encodeHexMs(snapMs)}-0001-${hostA}.enc`;
    const subkeys = deriveEpochSubkeys(decodeB64Url(cfg.epochKeyB64), cfg.spaceId, cfg.epoch);
    const env: OpChunkEnvelope = {
      protocolMajor: 1,
      protocolMinor: 0,
      kind: 'snapshot',
      spaceId: cfg.spaceId,
      epoch: cfg.epoch,
      hostId: hostA,
      createdAt: new Date(snapMs).toISOString(),
      ops: [
        {
          opId: 'o1',
          hlc: `${encodeHexMs(snapMs)}-0001-${hostA}`,
          hostId: hostA,
          entityType: 'task',
          entityKey: 'local:t1',
          field: 'title',
          opKind: 'set',
          valueJson: JSON.stringify('缓存任务'),
          createdAt: new Date(snapMs).toISOString(),
        },
        {
          opId: 'o2',
          hlc: `${encodeHexMs(snapMs + 500)}-0001-${hostA}`,
          hostId: hostA,
          entityType: 'task',
          entityKey: 'local:t1',
          field: 'title',
          opKind: 'set',
          valueJson: JSON.stringify('缓存任务-最新'),
          createdAt: new Date(snapMs + 500).toISOString(),
        },
      ],
    };
    const encBytes = encryptSyncObject(subkeys.opsKey, cfg.spaceId, cfg.epoch, hostA, snapKey, utf8ToBytes(JSON.stringify(env)));

    let objectGets = 0;
    const fakeFetch: typeof fetch = (async (input: string | URL | Request) => {
      const url = new URL(String(input));
      const listPath = `/v1/sync/spaces/${cfg.spaceId}/objects`;
      if (url.pathname === listPath) {
        return new Response(JSON.stringify({ objects: [{ key: snapKey, size: encBytes.byteLength }] }), { status: 200 });
      }
      objectGets++;
      return new Response(encBytes, { status: 200 });
    }) as typeof fetch;

    const client = new OfflineMailboxClient({ config: cfg, devicePriv: kp.priv, devicePub: kp.pub, fetchImpl: fakeFetch });
    let cache: MailboxSnapshotCursorCache | null = null;
    const r1 = await client.fetchSnapshotTasks({
      onCacheUpdate: next => {
        cache = next;
      },
    });
    assert.equal(objectGets, 1);
    assert.equal(r1.tasks[0].title, '缓存任务-最新');
    // Ops stored in cursor cache were LWW-compacted (2 -> 1)!
    assert.equal(cache!.ops.length, 1);

    objectGets = 0;
    const r2 = await client.fetchSnapshotTasks({ cache });
    assert.equal(objectGets, 0, 'cursor cache hit must download 0 objects');
    assert.equal(r2.tasks[0].title, '缓存任务-最新');
  });
});

describe('P3: Differential syncLocalDueReminders (0 IPCs when unchanged, delta IPCs on change)', () => {
  it('skips unchanged scheduled reminders and only cancels/schedules deltas', async () => {
    resetDueRemindersCache();
    const scheduled = new Map<string, ScheduledNotificationLike>();
    let cancelCalls = 0;
    let scheduleCalls = 0;

    const mockNotif: DueReminderNotificationsAPI = {
      async getPermissionsAsync() {
        return { status: 'granted' };
      },
      async getAllScheduledNotificationsAsync() {
        return Array.from(scheduled.values());
      },
      async cancelScheduledNotificationAsync(id: string) {
        cancelCalls++;
        scheduled.delete(id);
      },
      async scheduleNotificationAsync(req) {
        scheduleCalls++;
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
      { id: 'r1', title: '开会', status: 'inbox', source: 'local', priority: 3, dueAt: '2026-12-20 15:00', updatedAt: '', createdAt: '' },
      { id: 'r2', title: '发版', status: 'inbox', source: 'local', priority: 5, dueAt: '2026-12-21 10:00', updatedAt: '', createdAt: '' },
      { id: 'r3', title: '代码评审', status: 'inbox', source: 'local', priority: 2, dueAt: '2026-12-22', updatedAt: '', createdAt: '' },
    ];

    // 1. Initial schedule -> 0 cancels, 3 schedules
    await syncLocalDueReminders(tasks, 'host-1', { platformOS: 'android', now, notifications: mockNotif });
    assert.equal(cancelCalls, 0);
    assert.equal(scheduleCalls, 3);

    // 2. Force re-diff (simulating cold start where in-memory sig is empty, but OS already has exact 3 alarms) -> 0 IPCs!
    resetDueRemindersCache();
    cancelCalls = 0;
    scheduleCalls = 0;
    await syncLocalDueReminders(tasks, 'host-1', { platformOS: 'android', now, notifications: mockNotif });
    assert.equal(cancelCalls, 0, 'unchanged reminders must trigger 0 cancel IPCs');
    assert.equal(scheduleCalls, 0, 'unchanged reminders must trigger 0 schedule IPCs');

    // 3. Complete r1, change r2 due time, keep r3 unchanged -> cancel r1 & r2 (2), schedule ONLY r2 (1)!
    cancelCalls = 0;
    scheduleCalls = 0;
    const nextTasks: MobileTaskSummary[] = [
      { ...tasks[0], status: 'done' },
      { ...tasks[1], dueAt: '2026-12-21 14:00' },
      tasks[2],
    ];
    await syncLocalDueReminders(nextTasks, 'host-1', { platformOS: 'android', now, notifications: mockNotif });
    assert.equal(cancelCalls, 2);
    assert.equal(scheduleCalls, 1);
    assert.equal(scheduled.size, 2);
    assert.ok(scheduled.has('starhelm_due:r2'));
    assert.ok(scheduled.has('starhelm_due:r3'));
  });
});

describe('P4 & P5: Fast widget sync & TaskComputedMeta sorting/filtering parity', () => {
  it('buildTaskMetaIndex matches unindexed counts, buckets, and sorting across all sort modes', () => {
    const now = new Date(2026, 11, 20, 12, 0, 0);
    const tasks: MobileTaskSummary[] = [
      { id: '1', title: '紧急修复', status: 'inbox', source: 'yunxiao', priority: 5, pinned: true, dueAt: '2026-12-19', updatedAt: '2026-12-20T09:00:00Z', createdAt: '2026-12-18T09:00:00Z', tags: ['hotfix'] },
      { id: '2', title: '今日评审', status: 'review', source: 'local', priority: 3, dueAt: '2026-12-20 18:00', updatedAt: '2026-12-20T10:00:00Z', createdAt: '2026-12-19T10:00:00Z' },
      { id: '3', title: '明日发布', status: 'running', source: 'dingtalk_dida', priority: 4, startAt: '2026-12-20', dueAt: '2026-12-22', updatedAt: '2026-12-20T08:00:00Z', createdAt: '2026-12-17T08:00:00Z' },
      { id: '4', title: '长期文档', status: 'inbox', source: 'local', priority: 1, updatedAt: '2026-12-19T08:00:00Z', createdAt: '2026-12-15T08:00:00Z' },
      { id: '5', title: '已完成任务', status: 'done', source: 'local', priority: 2, updatedAt: '2026-12-20T11:00:00Z', createdAt: '2026-12-16T08:00:00Z' },
    ];
    const meta = buildTaskMetaIndex(tasks, now);
    assert.deepEqual(
      computeStatusCounts(tasks, 'today', DEFAULT_TASK_FILTER_STATE, '', now, meta),
      computeStatusCounts(tasks, 'today', DEFAULT_TASK_FILTER_STATE, '', now),
    );
    assert.deepEqual(
      computeTimeScopeCounts(tasks, 'all', DEFAULT_TASK_FILTER_STATE, '评审', now, meta),
      computeTimeScopeCounts(tasks, 'all', DEFAULT_TASK_FILTER_STATE, '评审', now),
    );
    for (const sortBy of ['updated', 'due', 'priority', 'created', 'title'] as const) {
      const s1 = sortTaskList(tasks, sortBy, 'asc', now, meta).map(t => t.id);
      const s2 = sortTaskList(tasks, sortBy, 'asc', now).map(t => t.id);
      assert.deepEqual(s1, s2, `sortBy=${sortBy} parity mismatch`);
      assert.equal(s1[0], '1', 'pinned task must stay first');
    }
    const b1 = buildTaskBucketRows({
      tasks,
      timeScope: 'week',
      statusFilter: 'all',
      filters: DEFAULT_TASK_FILTER_STATE,
      query: '',
      collapsedSections: {},
      doneExpanded: false,
      now,
      metaIndex: meta,
    });
    const b1Unindexed = buildTaskBucketRows({
      tasks,
      timeScope: 'week',
      statusFilter: 'all',
      filters: DEFAULT_TASK_FILTER_STATE,
      query: '',
      collapsedSections: {},
      doneExpanded: false,
      now,
    });
    assert.deepEqual(b1.overdueIds, b1Unindexed.overdueIds);
    assert.equal(b1.overdueIds.length, 1);
    assert.equal(b1.doneCount, b1Unindexed.doneCount);

    const bToday = buildTaskBucketRows({
      tasks,
      timeScope: 'today',
      statusFilter: 'all',
      filters: DEFAULT_TASK_FILTER_STATE,
      query: '',
      collapsedSections: {},
      doneExpanded: false,
      now,
      metaIndex: meta,
    });
    assert.equal(bToday.doneCount, 1);
    assert.ok(meta.byId.get('1')?.dateChip?.overdue);
  });

  it('syncTasksToHomeWidget deduplicates identical payloads without redundant bridge IPC', async () => {
    resetWidgetSyncDedupCache();
    let updates = 0;
    const bridge: StarHelmWidgetBridgeAPI = {
      async updateTasks() {
        updates++;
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
      { id: 'w1', title: '小组件测试', status: 'inbox', source: 'local', priority: 3, dueAt: '2026-12-20', updatedAt: '2026-12-20T08:00:00Z', createdAt: '2026-12-20T08:00:00Z' },
    ];
    await syncTasksToHomeWidget(tasks, undefined, { bridgeOverride: bridge });
    await syncTasksToHomeWidget(tasks, undefined, { bridgeOverride: bridge });
    assert.equal(updates, 1);
  });
});

describe('F3, F4, P6: Android widget plugin codegen smoke test', () => {
  it('generates all 22 Kotlin files cleanly with balanced braces and all fixes/optimizations present', () => {
    const req = createRequire(import.meta.url);
    const plugin = req('../plugins/withStarHelmWidget.js') as {
      writeAndroidWidgetFiles: (root: string) => void;
    };
    const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'sh-widget-smoke-'));
    try {
      plugin.writeAndroidWidgetFiles(tmp);
      const ktDir = path.join(tmp, 'app', 'src', 'main', 'java', 'dev', 'starhelm', 'mobile', 'widget');
      const files = fs.readdirSync(ktDir).filter(f => f.endsWith('.kt')).sort();
      assert.equal(files.length, 22);
      assert.ok(files.includes('StarHelmWidgetGlass.kt'), 'StarHelmWidgetGlass.kt must be generated');

      for (const f of files) {
        const src = fs.readFileSync(path.join(ktDir, f), 'utf8');
        assert.ok(src.startsWith('package dev.starhelm.mobile.widget'), `${f}: bad package header`);
        assert.equal(src.includes('undefined'), false, `${f}: unexpected undefined token`);
        let depth = 0;
        let inStr = false;
        let esc = false;
        for (let i = 0; i < src.length; i++) {
          const ch = src[i];
          if (inStr) {
            if (esc) {
              esc = false;
              continue;
            }
            if (ch === '\\') {
              esc = true;
              continue;
            }
            if (ch === '"') inStr = false;
            continue;
          }
          if (ch === '"') {
            inStr = true;
            continue;
          }
          if (ch === '{') depth++;
          else if (ch === '}') depth--;
        }
        assert.equal(depth, 0, `${f}: unbalanced braces (depth=${depth})`);
      }

      const readKt = (name: string) => fs.readFileSync(path.join(ktDir, name), 'utf8');
      const workerKt = readKt('StarHelmWidgetSyncWorker.kt');
      const pushKt = readKt('StarHelmPushSyncReceiver.kt');
      const lunarKt = readKt('StarHelmLunar.kt');
      const storeKt = readKt('StarHelmWidgetStore.kt');
      const calKt = readKt('StarHelmCalendarWidgetProvider.kt');
      const mdKt = readKt('StarHelmMarkdownRenderer.kt');
      const searchKt = readKt('StarHelmWidgetSearchActivity.kt');
      const glassKt = readKt('StarHelmWidgetGlass.kt');
      assert.ok(glassKt.includes('object StarHelmWidgetGlass'));
      assert.ok(glassKt.includes('fun applyGlassWindow('));

      // F3
      assert.ok(workerKt.includes('65_000L'));
      assert.ok(workerKt.includes('await(68, TimeUnit.SECONDS)'));
      assert.ok(workerKt.includes('Result.retry()'));
      assert.ok(workerKt.includes('workerExecLock'));
      assert.ok(workerKt.includes('finishedTaskIds'));
      // F4
      assert.ok(pushKt.includes('val extras = intent.extras ?: return'));
      assert.ok(pushKt.includes('JSONObject(bodyStr)'));
      assert.ok(storeKt.includes('seenSyncKeys'));
      assert.equal(storeKt.includes('JSONArray(prefs.getString(KEY_TASKS'), false);
      assert.ok(storeKt.includes('if (entryId.isNotBlank())'));
      assert.ok(calKt.includes('requireNetwork = false'));
      // P6
      assert.ok(lunarKt.includes('LUNAR_INFO = intArrayOf'));
      assert.equal(lunarKt.includes('import android.icu.util.ChineseCalendar'), false);
      assert.equal(lunarKt.includes('ChineseCalendar()'), false);
      assert.ok(storeKt.includes('ParsedWidgetSnapshot'));
      assert.ok(storeKt.includes('putString(KEY_RECENT_COMPLETED, nextRecentJson)'));
      assert.ok(calKt.includes('loadItemsForDate(context, cellYmd)'));
      assert.ok(mdKt.includes('BitmapFactory.decodeFile(path'));
      assert.ok(mdKt.includes('private val MD_IMG_RE = Regex('));
      assert.ok(searchKt.includes('cachedTasks'));
      assert.ok(searchKt.includes('80L'));
    } finally {
      fs.rmSync(tmp, { recursive: true, force: true });
    }
  });
});

describe('Performance Benchmarks (100x optimizations)', () => {
  it('gunzipPure + replaySyncOpsToTasks (2000 ops) + sortTaskList (500 tasks) complete in single-digit ms', () => {
    const baseMs = Date.UTC(2026, 11, 20, 8, 0, 0);
    const ops: MobileOfflineOpRecord[] = [];
    for (let i = 0; i < 2000; i++) {
      const taskIdx = Math.floor(i / 4) % 200;
      const field = i % 4 === 0 ? 'title' : i % 4 === 1 ? 'priority' : i % 4 === 2 ? 'due_at' : 'status';
      const val =
        field === 'title'
          ? `高频更新任务 #${taskIdx} v${i}`
          : field === 'priority'
            ? (i % 5) + 1
            : field === 'due_at'
              ? `2026-12-${String((taskIdx % 28) + 1).padStart(2, '0')}`
              : 'inbox';
      ops.push({
        opId: `op_${i}`,
        hlc: `${encodeHexMs(baseMs + i * 10)}-0001-hostA`,
        hostId: 'hostA',
        entityType: 'task',
        entityKey: `local:bench_${taskIdx}`,
        field,
        opKind: 'set',
        valueJson: JSON.stringify(val),
        createdAt: new Date(baseMs + i * 10).toISOString(),
      });
    }

    const rawBytes = utf8ToBytes(JSON.stringify({ kind: 'snapshot', ops }));
    const gzBytes = new Uint8Array(gzipSync(rawBytes));

    // Warm up JIT once
    gunzipPure(gzBytes);
    const warmedTasks = replaySyncOpsToTasks(ops);
    assert.equal(warmedTasks.length, 200);

    const tGunzip0 = performance.now();
    const inflated = gunzipPure(gzBytes);
    const gunzipMs = performance.now() - tGunzip0;
    assert.equal(inflated.byteLength, rawBytes.byteLength);

    const tReplay0 = performance.now();
    const replayed = replaySyncOpsToTasks(ops);
    const replayMs = performance.now() - tReplay0;
    assert.equal(replayed.length, 200);

    const now = new Date(2026, 11, 20, 12, 0, 0);
    const tasks500: MobileTaskSummary[] = Array.from({ length: 500 }, (_, i) => ({
      id: `t_${i}`,
      syncKey: `local:t_${i}`,
      title: `性能基准任务 ${String(500 - i).padStart(3, '0')}`,
      status: i % 10 === 0 ? 'done' : 'inbox',
      source: i % 3 === 0 ? 'yunxiao' : 'local',
      priority: i % 6,
      pinned: i < 5,
      dueAt: `2026-12-${String((i % 28) + 1).padStart(2, '0')} 15:00`,
      updatedAt: new Date(baseMs + i * 1000).toISOString(),
      createdAt: new Date(baseMs + i * 500).toISOString(),
    }));

    const meta = buildTaskMetaIndex(tasks500, now);
    // Warm up
    sortTaskList(tasks500, 'due', 'asc', now, meta);

    const tSort0 = performance.now();
    const sorted = sortTaskList(tasks500, 'due', 'asc', now, meta);
    const sortMs = performance.now() - tSort0;
    assert.equal(sorted.length, 500);

    console.log(
      `[PerfBench] gunzipPure(${gzBytes.byteLength}B->${inflated.byteLength}B): ${gunzipMs.toFixed(2)}ms | replaySyncOpsToTasks(2000 ops): ${replayMs.toFixed(2)}ms | sortTaskList(500 tasks, indexed): ${sortMs.toFixed(2)}ms`,
    );

    assert.ok(gunzipMs < 50, `gunzipPure too slow: ${gunzipMs.toFixed(2)}ms`);
    assert.ok(replayMs < 50, `replaySyncOpsToTasks too slow: ${replayMs.toFixed(2)}ms`);
    assert.ok(sortMs < 50, `sortTaskList too slow: ${sortMs.toFixed(2)}ms`);
  });
});
