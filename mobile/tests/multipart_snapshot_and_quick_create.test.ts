import assert from 'node:assert/strict';
import { describe, it } from 'node:test';
import { gzipSync } from 'node:zlib';
import {
  encodeB64Url,
  generateEd25519Keypair,
  randomBytes,
  utf8ToBytes,
} from '../src/crypto/e2ee.ts';
import {
  OfflineMailboxClient,
  deriveEpochSubkeys,
  encryptSyncObject,
  extractMailboxObjectTimestampMs,
  formatHLC,
  parseSnapshotKey,
  selectLatestCompleteSnapshotGen,
  snapshotGenerationKey,
  type OpChunkEnvelope,
} from '../src/transport/mailboxSync.ts';
import {
  TargetPeerUnreachableError,
  executeOnlineQuickCreate,
  type OutboxRpcClient,
} from '../src/transport/spaceRouter.ts';

describe('Multi-part snapshot (_pNNNofMMM.enc) parsing & complete-generation selection', () => {
  it('parseSnapshotKey & snapshotGenerationKey handle _pNNNofMMM.enc, legacy _pNNN.enc, single-part, and invalid suffixes', () => {
    assert.deepEqual(
      parseSnapshotKey('hosts/h1/snapshots/snap_0000019b00000001-0000-h1_p000of003.enc'),
      {
        genKey: 'hosts/h1/snapshots/snap_0000019b00000001-0000-h1',
        partIdx: 0,
        totalParts: 3,
        hasTotal: true,
      },
    );
    assert.deepEqual(
      parseSnapshotKey('hosts/h1/snapshots/snap_0000019b00000001-0000-h1_p002of003.enc'),
      {
        genKey: 'hosts/h1/snapshots/snap_0000019b00000001-0000-h1',
        partIdx: 2,
        totalParts: 3,
        hasTotal: true,
      },
    );
    assert.equal(
      snapshotGenerationKey('hosts/h1/snapshots/snap_0000019b00000001-0000-h1_p001of003.enc'),
      'hosts/h1/snapshots/snap_0000019b00000001-0000-h1',
    );

    // Legacy _pNNN.enc
    assert.deepEqual(
      parseSnapshotKey('hosts/h1/snapshots/snap_0000019b00000001-0000-h1_p012.enc'),
      {
        genKey: 'hosts/h1/snapshots/snap_0000019b00000001-0000-h1',
        partIdx: 12,
        totalParts: 0,
        hasTotal: false,
      },
    );

    // Single-part snap_<hlc>.enc
    assert.deepEqual(
      parseSnapshotKey('hosts/h1/snapshots/snap_0000019b00000001-0000-h1.enc'),
      {
        genKey: 'hosts/h1/snapshots/snap_0000019b00000001-0000-h1',
        partIdx: 0,
        totalParts: 1,
        hasTotal: false,
      },
    );

    // Malformed / non-part suffixes remain part of genKey (matching Go engine.go)
    assert.deepEqual(
      parseSnapshotKey('hosts/h1/snapshots/snap_0000019b00000001-0000-h1_p003of003.enc'),
      {
        genKey: 'hosts/h1/snapshots/snap_0000019b00000001-0000-h1_p003of003',
        partIdx: 0,
        totalParts: 1,
        hasTotal: false,
      },
    );
    assert.deepEqual(
      parseSnapshotKey('hosts/h1/snapshots/snap_0000019b00000001-0000-h1_p000of000.enc'),
      {
        genKey: 'hosts/h1/snapshots/snap_0000019b00000001-0000-h1_p000of000',
        partIdx: 0,
        totalParts: 1,
        hasTotal: false,
      },
    );
    assert.deepEqual(
      parseSnapshotKey('hosts/h1/snapshots/snap_0000019b00000001-0000-h1_prod.enc'),
      {
        genKey: 'hosts/h1/snapshots/snap_0000019b00000001-0000-h1_prod',
        partIdx: 0,
        totalParts: 1,
        hasTotal: false,
      },
    );

    // Timestamp extraction works on _pNNNofMMM.enc
    const hlc = formatHLC(1766200000000, 1, 'h1');
    assert.equal(
      extractMailboxObjectTimestampMs(`hosts/h1/snapshots/snap_${hlc}_p000of003.enc`),
      1766200000000,
    );
  });

  it('selectLatestCompleteSnapshotGen returns ALL 3 parts in ascending order (0, 1, 2) for a complete 3-part generation', () => {
    const genOld = 'hosts/h1/snapshots/snap_0000019b00000001-0000-h1';
    const genNew = 'hosts/h1/snapshots/snap_0000019b00000002-0000-h1';
    const keys = [
      `${genNew}_p002of003.enc`,
      `${genOld}.enc`,
      `${genNew}_p000of003.enc`,
      `${genNew}_p001of003.enc`,
    ];

    const selected = selectLatestCompleteSnapshotGen(keys);
    assert.equal(selected.latestGen, genNew);
    assert.deepEqual(selected.latestParts, [
      `${genNew}_p000of003.enc`,
      `${genNew}_p001of003.enc`,
      `${genNew}_p002of003.enc`,
    ]);
    assert.equal(selected.latestKey, `${genNew}_p002of003.enc`);
  });

  it('selectLatestCompleteSnapshotGen skips an incomplete newer generation and falls back to the previous complete generation', () => {
    const genOld = 'hosts/h1/snapshots/snap_0000019b00000001-0000-h1';
    const genNew = 'hosts/h1/snapshots/snap_0000019b00000002-0000-h1';

    // Newer generation missing _p002of003.enc -> must fall back to complete 2-part older generation
    const selectedFromMulti = selectLatestCompleteSnapshotGen([
      `${genOld}_p001of002.enc`,
      `${genOld}_p000of002.enc`,
      `${genNew}_p000of003.enc`,
      `${genNew}_p001of003.enc`,
    ]);
    assert.equal(selectedFromMulti.latestGen, genOld);
    assert.deepEqual(selectedFromMulti.latestParts, [
      `${genOld}_p000of002.enc`,
      `${genOld}_p001of002.enc`,
    ]);
    assert.equal(selectedFromMulti.latestKey, `${genOld}_p001of002.enc`);

    // Newer generation missing _p000of003.enc -> falls back to older single-part generation
    const selectedFromSingle = selectLatestCompleteSnapshotGen([
      `${genOld}.enc`,
      `${genNew}_p001of003.enc`,
      `${genNew}_p002of003.enc`,
    ]);
    assert.equal(selectedFromSingle.latestGen, genOld);
    assert.deepEqual(selectedFromSingle.latestParts, [`${genOld}.enc`]);

    // Conflicting totalParts in newer generation -> skipped
    const selectedConflicting = selectLatestCompleteSnapshotGen([
      `${genOld}.enc`,
      `${genNew}_p000of002.enc`,
      `${genNew}_p001of003.enc`,
    ]);
    assert.equal(selectedConflicting.latestGen, genOld);
    assert.deepEqual(selectedConflicting.latestParts, [`${genOld}.enc`]);

    // Only an incomplete generation exists -> returns empty
    const selectedNone = selectLatestCompleteSnapshotGen([
      `${genNew}_p000of003.enc`,
      `${genNew}_p001of003.enc`,
    ]);
    assert.deepEqual(selectedNone, { latestGen: '', latestParts: [], latestKey: '' });
  });

  it('selectLatestCompleteSnapshotGen preserves support for legacy _pNNN.enc and single-part snap_<hlc>.enc', () => {
    const genSingle = 'hosts/h1/snapshots/snap_0000019b00000001-0000-h1';
    const genLegacy = 'hosts/h1/snapshots/snap_0000019b00000002-0000-h1';

    const legacySel = selectLatestCompleteSnapshotGen([
      `${genSingle}.enc`,
      `${genLegacy}_p001.enc`,
      `${genLegacy}_p000.enc`,
    ]);
    assert.equal(legacySel.latestGen, genLegacy);
    assert.deepEqual(legacySel.latestParts, [
      `${genLegacy}_p000.enc`,
      `${genLegacy}_p001.enc`,
    ]);
    assert.equal(legacySel.latestKey, `${genLegacy}_p001.enc`);

    const singleSel = selectLatestCompleteSnapshotGen([`${genSingle}.enc`]);
    assert.equal(singleSel.latestGen, genSingle);
    assert.deepEqual(singleSel.latestParts, [`${genSingle}.enc`]);
    assert.equal(singleSel.latestKey, `${genSingle}.enc`);
  });

  it('end-to-end offline mailbox pull loads & merges tasks from BOTH parts of a complete _p000of002 + _p001of002 snapshot while skipping an incomplete newer generation', async () => {
    const devKeys = generateEd25519Keypair();
    const masterKey = randomBytes(32);
    const spaceId = 'multipart-of-space-01';
    const epoch = 4;
    const desktopId = 'desktop-of-01';
    const mobileDeviceId = 'mobile-of-01';
    const subkeys = deriveEpochSubkeys(masterKey, spaceId, epoch);

    const completeHlc1 = formatHLC(1766200000000, 1, desktopId);
    const completeHlc2 = formatHLC(1766200000000, 2, desktopId);
    const incompleteHlc = formatHLC(1766300000000, 1, desktopId);

    const completePart0 = `hosts/${desktopId}/snapshots/snap_${completeHlc1}_p000of002.enc`;
    const completePart1 = `hosts/${desktopId}/snapshots/snap_${completeHlc1}_p001of002.enc`;
    // Partial newer upload (missing p002of003) that must be skipped!
    const incompletePart0 = `hosts/${desktopId}/snapshots/snap_${incompleteHlc}_p000of003.enc`;
    const incompletePart1 = `hosts/${desktopId}/snapshots/snap_${incompleteHlc}_p001of003.enc`;

    const sealSnap = (key: string, ops: OpChunkEnvelope['ops']) => {
      const env: OpChunkEnvelope = {
        protocolMajor: 1,
        protocolMinor: 0,
        kind: 'snapshot',
        spaceId,
        epoch,
        hostId: desktopId,
        createdAt: '2026-12-20T08:00:00Z',
        ops,
      };
      const gz = new Uint8Array(gzipSync(utf8ToBytes(JSON.stringify(env))));
      return encryptSyncObject(subkeys.opsKey, spaceId, epoch, desktopId, key, gz);
    };

    const objects = new Map<string, Uint8Array>([
      // Listed intentionally out of order
      [
        incompletePart1,
        sealSnap(incompletePart1, [
          {
            opId: 'inc-p1',
            hlc: incompleteHlc,
            hostId: desktopId,
            entityType: 'task',
            entityKey: 'local:incomplete-task',
            field: 'title',
            opKind: 'set',
            valueJson: JSON.stringify('半截快照任务不应加载'),
            createdAt: '2026-12-20T09:00:00Z',
          },
        ]),
      ],
      [
        incompletePart0,
        sealSnap(incompletePart0, [
          {
            opId: 'inc-p0',
            hlc: incompleteHlc,
            hostId: desktopId,
            entityType: 'task',
            entityKey: 'local:incomplete-task-0',
            field: 'title',
            opKind: 'set',
            valueJson: JSON.stringify('半截快照任务0不应加载'),
            createdAt: '2026-12-20T09:00:00Z',
          },
        ]),
      ],
      [
        completePart1,
        sealSnap(completePart1, [
          {
            opId: 'ok-p1-1',
            hlc: completeHlc1,
            hostId: desktopId,
            entityType: 'task',
            entityKey: 'yunxiao:org1:PART-2',
            field: 'title',
            opKind: 'set',
            valueJson: JSON.stringify('完整分片1任务B'),
            createdAt: '2026-12-20T08:00:00Z',
          },
          {
            opId: 'ok-p1-2',
            hlc: completeHlc2,
            hostId: desktopId,
            entityType: 'task',
            entityKey: 'yunxiao:org1:PART-1',
            field: 'summary',
            opKind: 'set',
            valueJson: JSON.stringify('来自p001of002的跨分片摘要'),
            createdAt: '2026-12-20T08:00:01Z',
          },
        ]),
      ],
      [
        completePart0,
        sealSnap(completePart0, [
          {
            opId: 'ok-p0-1',
            hlc: completeHlc1,
            hostId: desktopId,
            entityType: 'task',
            entityKey: 'yunxiao:org1:PART-1',
            field: 'title',
            opKind: 'set',
            valueJson: JSON.stringify('完整分片0任务A'),
            createdAt: '2026-12-20T08:00:00Z',
          },
        ]),
      ],
    ]);

    const fetchedKeys: string[] = [];
    const mockFetch: typeof fetch = async (input, init) => {
      const url = new URL(String(input));
      const method = (init?.method || 'GET').toUpperCase();
      const listPath = `/v1/sync/spaces/${spaceId}/objects`;
      if (method === 'GET' && url.pathname === listPath) {
        const prefix = url.searchParams.get('prefix') || '';
        const list = Array.from(objects.keys())
          .filter(k => !prefix || k.startsWith(prefix))
          .map(key => ({ key, size: objects.get(key)!.length }));
        return new Response(JSON.stringify({ objects: list }), { status: 200 });
      }
      const objPrefix = `${listPath}/`;
      if (method === 'GET' && url.pathname.startsWith(objPrefix)) {
        const key = decodeURIComponent(url.pathname.slice(objPrefix.length));
        fetchedKeys.push(key);
        const data = objects.get(key);
        if (!data) return new Response('not found', { status: 404 });
        return new Response(data as unknown as BodyInit, { status: 200, headers: { ETag: '"of"' } });
      }
      return new Response('not found', { status: 404 });
    };

    const client = new OfflineMailboxClient({
      config: {
        enabled: true,
        spaceId,
        epoch,
        mailboxKind: 'relay',
        baseUrl: 'https://relay.example.com',
        epochKeyB64: encodeB64Url(masterKey),
        mobileDeviceId,
      },
      devicePriv: devKeys.priv,
      devicePub: devKeys.pub,
      fetchImpl: mockFetch,
    });

    const result = await client.fetchSnapshotTasks();
    assert.deepEqual(fetchedKeys, [completePart0, completePart1]);
    assert.deepEqual(result.snapshotKeys, [completePart0, completePart1]);
    assert.equal(result.tasks.length, 2);

    const taskA = result.tasks.find(t => t.syncKey === 'yunxiao:org1:PART-1');
    const taskB = result.tasks.find(t => t.syncKey === 'yunxiao:org1:PART-2');
    assert.ok(taskA, 'task from _p000of002 must be loaded');
    assert.equal(taskA.title, '完整分片0任务A');
    assert.equal(taskA.latestSummary, '来自p001of002的跨分片摘要');
    assert.ok(taskB, 'task from _p001of002 must be loaded');
    assert.equal(taskB.title, '完整分片1任务B');
    assert.equal(
      result.tasks.some(t => t.syncKey?.startsWith('local:incomplete')),
      false,
      'incomplete newer generation must not be loaded',
    );
  });
});

describe('Online QuickCreate cross-host dispatch routing (executeOnlineQuickCreate)', () => {
  interface RecordedCall {
    host: string;
    action: string;
    payload: Record<string, unknown>;
  }

  function makeMockClient(
    hostLabel: string,
    log: RecordedCall[],
    createdTask = { id: `tsk_${hostLabel}_1`, syncKey: `local:${hostLabel}_sk_1` },
  ): OutboxRpcClient {
    return {
      async call<T = unknown>(action: string, payload: Record<string, unknown> = {}): Promise<T> {
        log.push({ host: hostLabel, action, payload });
        if (action === 'mobile.createTask') {
          return { task: createdTask } as T;
        }
        return { ok: true } as T;
      },
    };
  }

  it('connects to target peer FIRST and sends createTask, all attachImage, and dispatchTask directly to PC B', async () => {
    const events: string[] = [];
    const calls: RecordedCall[] = [];
    const clientA = makeMockClient('PC-A', calls);
    const clientB = makeMockClient('PC-B', calls, { id: 'tsk_B_77', syncKey: 'local:sk_B_77' });

    const res = await executeOnlineQuickCreate(
      {
        title: '跨机新建并派发',
        description: '详细需求',
        startAt: '2026-12-20',
        due: '2026-12-21',
        priority: 3,
        images: [
          { name: 'img1.png', mimeType: 'image/png', dataBase64: 'AAA=' },
          { name: 'img2.jpg', mimeType: 'image/jpeg', dataBase64: 'BBB=' },
        ],
        dispatchAfter: true,
        targetHostId: 'HOST-B',
        defaultStationId: 'station-b-1',
      },
      {
        activeHostId: 'host-a',
        activeClient: clientA,
        getOrConnectPeerClient: async targetId => {
          events.push(`connect:${targetId}`);
          return clientB;
        },
        peerDisplayName: () => '随身笔记本',
      },
    );

    assert.deepEqual(events, ['connect:HOST-B']);
    assert.equal(res.routedToTargetPeer, true);
    assert.equal(res.dispatched, true);
    assert.equal(res.taskId, 'tsk_B_77');
    assert.equal(res.syncKey, 'local:sk_B_77');

    // ZERO calls sent to PC-A; all 4 RPCs sent in exact order to PC-B
    assert.equal(
      calls.filter(c => c.host === 'PC-A').length,
      0,
      'PC-A must not receive createTask/attachImage/dispatchTask when targeting PC-B',
    );
    assert.deepEqual(
      calls.map(c => `${c.host}:${c.action}`),
      [
        'PC-B:mobile.createTask',
        'PC-B:mobile.attachImage',
        'PC-B:mobile.attachImage',
        'PC-B:mobile.dispatchTask',
      ],
    );
    assert.equal(calls[1].payload.taskId, 'tsk_B_77');
    assert.equal(calls[1].payload.name, 'img1.png');
    assert.equal(calls[2].payload.taskId, 'tsk_B_77');
    assert.equal(calls[2].payload.name, 'img2.jpg');
    assert.equal(calls[3].payload.taskId, 'tsk_B_77');
    assert.equal(calls[3].payload.syncKey, 'local:sk_B_77');
    assert.equal(calls[3].payload.stationId, 'station-b-1');
    assert.equal(calls[3].payload.targetHostId, 'HOST-B');
  });

  it('aborts with clear Chinese error BEFORE creating on PC A when target peer PC B is unreachable', async () => {
    const calls: RecordedCall[] = [];
    const clientA = makeMockClient('PC-A', calls);

    await assert.rejects(
      () =>
        executeOnlineQuickCreate(
          {
            title: '不应在A创建',
            description: '',
            due: '2026-12-21',
            priority: 2,
            images: [{ name: 'shot.png', mimeType: 'image/png', dataBase64: 'AAA=' }],
            dispatchAfter: true,
            targetHostId: 'host-b',
            defaultStationId: 'station-1',
          },
          {
            activeHostId: 'host-a',
            activeClient: clientA,
            getOrConnectPeerClient: async () => null,
            peerDisplayName: () => '家里台式机',
          },
        ),
      err => {
        assert.ok(err instanceof TargetPeerUnreachableError);
        assert.match(err.message, /家里台式机/);
        assert.match(err.message, /无法连接/);
        assert.match(err.message, /未创建任务/);
        return true;
      },
    );

    assert.equal(calls.length, 0, 'must NOT create task or attach images on PC A when PC B is unreachable');
  });

  it('uses activeHost directly (without connecting to a peer client) when targeting activeHostId (case-insensitive) or saving without dispatch', async () => {
    const calls: RecordedCall[] = [];
    let peerConnectCount = 0;
    const clientA = makeMockClient('PC-A', calls, { id: 'tsk_A_9', syncKey: 'local:sk_A_9' });

    // Case 1: dispatchAfter targeting activeHostId with different casing
    const r1 = await executeOnlineQuickCreate(
      {
        title: '同机派发',
        description: '',
        due: '2026-12-21',
        priority: 1,
        dispatchAfter: true,
        targetHostId: 'HOST-A',
        defaultStationId: 'station-a',
      },
      {
        activeHostId: 'host-a',
        activeClient: clientA,
        getOrConnectPeerClient: async () => {
          peerConnectCount++;
          return null;
        },
      },
    );
    assert.equal(peerConnectCount, 0);
    assert.equal(r1.routedToTargetPeer, false);
    assert.equal(r1.dispatched, true);
    assert.deepEqual(
      calls.map(c => `${c.host}:${c.action}`),
      ['PC-A:mobile.createTask', 'PC-A:mobile.dispatchTask'],
    );

    // Case 2: dispatchAfter=false even if targetHostId is set -> saves on activeHost
    calls.length = 0;
    const r2 = await executeOnlineQuickCreate(
      {
        title: '仅保存不派发',
        description: '',
        due: '2026-12-21',
        priority: 0,
        dispatchAfter: false,
        targetHostId: 'host-b',
        defaultStationId: 'station-b',
      },
      {
        activeHostId: 'host-a',
        activeClient: clientA,
        getOrConnectPeerClient: async () => {
          peerConnectCount++;
          return null;
        },
      },
    );
    assert.equal(peerConnectCount, 0);
    assert.equal(r2.routedToTargetPeer, false);
    assert.equal(r2.dispatched, false);
    assert.deepEqual(
      calls.map(c => `${c.host}:${c.action}`),
      ['PC-A:mobile.createTask'],
    );
  });
});
