import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { gzipSync } from 'node:zlib';
import {
  bytesToUtf8,
  encodeB64Url,
  generateEd25519Keypair,
  randomBytes,
  utf8ToBytes,
  verifyEd25519,
} from '../src/crypto/e2ee.ts';
import {
  enqueuePendingOutboxToKV,
  inferRouteKind,
  loadOfflineMailboxConfigFromKV,
  loadPendingOutboxFromKV,
  mergePeerRoutes,
  parseSyncJoinUriToOfflineConfig,
  reconcileSpacePeers,
  removePendingOutboxFromKV,
  saveOfflineMailboxConfigToKV,
  type SecretKVStorage,
  type SimpleKVStorage,
} from '../src/storage/spaceStore.ts';
import {
  SpaceRouter,
  buildSpaceFailoverOrder,
  drainPendingOutbox,
  recommendDispatchHost,
  type OutboxRpcClient,
} from '../src/transport/spaceRouter.ts';
import {
  OfflineMailboxClient,
  assertMobileWritableKey,
  buildSyncAuthMessage,
  canonicalSyncSignUri,
  decryptSyncObject,
  deriveEpochSubkeys,
  encryptSyncObject,
  formatHLC,
  gunzipPure,
  maybeGunzip,
  parseSyncPeerProfile,
  replaySyncOpsToTasks,
  snapshotGenerationKey,
  type OpChunkEnvelope,
} from '../src/transport/mailboxSync.ts';
import { resolvePushTargetHost } from '../src/push/routing.ts';
import {
  enrichHostsConnectEnabled,
  priorityLabel,
  priorityToneKey,
  resolveHostConnectStatus,
} from '../src/utils/taskAttributes.ts';
import type {
  MobileSpacePeer,
  MobileSyncSpaceInfo,
  OfflineMailboxConfig,
  PairedHostRecord,
  SyncSpaceMemberInfo,
} from '../src/types.ts';

function createMemoryKV(): SimpleKVStorage & { dump: () => Map<string, string> } {
  const map = new Map<string, string>();
  return {
    async getItem(k) {
      return map.has(k) ? map.get(k)! : null;
    },
    async setItem(k, v) {
      map.set(k, v);
    },
    async removeItem(k) {
      map.delete(k);
    },
    dump: () => map,
  };
}

function createMemorySecrets(): SecretKVStorage & { dump: () => Map<string, string> } {
  const map = new Map<string, string>();
  return {
    async getSecret(k) {
      return map.has(k) ? map.get(k)! : null;
    },
    async setSecret(k, v) {
      map.set(k, v);
    },
    async deleteSecret(k) {
      map.delete(k);
    },
    dump: () => map,
  };
}

describe('reconcileSpacePeers (single-scan discovery & legacy collapse)', () => {
  it('auto-discovers unseen space peers and collapses previously individually-paired hosts sharing spaceId', () => {
    const legacyHosts: PairedHostRecord[] = [
      {
        hostId: 'host-a',
        hostName: '旧名-办公室PC',
        hostPubKey: 'pub-a',
        deviceId: 'dev-1',
        relayUrl: 'https://relay.example.com',
        lastRoutes: [{ kind: 'lan', baseUrl: 'http://192.168.1.10:19876', priority: 1 }],
        lastConnectedAt: 1700000000000,
      },
      {
        // Previously individually paired host B (no spaceId yet!)
        hostId: 'host-b',
        hostName: '家里Mac',
        hostPubKey: 'pub-b',
        deviceId: 'dev-2',
        relayUrl: 'https://relay.example.com',
        lastRoutes: [{ kind: 'relay', baseUrl: 'https://relay.example.com/h/host-b', priority: 3 }],
      },
      {
        // Unrelated standalone PC not in any Sync Space
        hostId: 'standalone-pc',
        hostName: '独立测试机',
        hostPubKey: 'pub-standalone',
        deviceId: 'dev-standalone',
        relayUrl: 'https://relay.example.com',
        lastRoutes: [{ kind: 'lan', baseUrl: 'http://10.0.0.8:19876', priority: 1 }],
      },
    ];

    const spaceInfo: MobileSyncSpaceInfo = {
      spaceId: 'abcdefghijklmnopqrst',
      groupEpoch: 3,
      mailboxKind: 'relay',
      relayUrl: 'https://relay.example.com',
      peers: [
        {
          hostId: 'host-a',
          hostName: '办公室主力机',
          hostPubKey: 'pub-a',
          online: true,
          activeRuns: 1,
          routes: [{ kind: 'lan', baseUrl: 'http://192.168.1.10:19876', priority: 1 }],
          lastHeartbeat: '2026-12-19T06:00:00Z',
        },
        {
          hostId: 'host-b',
          hostName: '家里Mac',
          hostPubKey: 'pub-b',
          online: false,
          activeRuns: 0,
          routes: [{ kind: 'tailscale', baseUrl: 'http://100.64.0.2:19876', priority: 2 }],
          lastHeartbeat: '2026-12-18T22:00:00Z',
        },
        {
          // Newly discovered third PC in the same space without re-scanning
          hostId: 'host-c',
          hostName: '笔记本C',
          hostPubKey: 'pub-c',
          online: true,
          activeRuns: 0,
          routes: [{ kind: 'tailscale', baseUrl: 'http://100.64.0.3:19876', priority: 2 }],
          lastHeartbeat: '2026-12-19T06:01:00Z',
        },
      ],
    };

    const next = reconcileSpacePeers(legacyHosts, spaceInfo, 'host-a');
    assert.equal(next.length, 4);

    const a = next.find(h => h.hostId === 'host-a')!;
    const b = next.find(h => h.hostId === 'host-b')!;
    const c = next.find(h => h.hostId === 'host-c')!;
    const standalone = next.find(h => h.hostId === 'standalone-pc')!;

    // Host A & legacy individually-paired Host B collapsed into unified spaceId
    assert.equal(a.spaceId, 'abcdefghijklmnopqrst');
    assert.equal(a.hostName, '办公室主力机');
    assert.equal(a.online, true);
    assert.equal(a.activeRuns, 1);
    assert.equal(a.deviceId, 'dev-1');

    assert.equal(b.spaceId, 'abcdefghijklmnopqrst');
    assert.equal(b.online, false);
    assert.equal(b.deviceId, 'dev-2');

    // Host C auto-discovered with inherited space deviceId and synthesized relay route
    assert.equal(c.spaceId, 'abcdefghijklmnopqrst');
    assert.equal(c.hostName, '笔记本C');
    assert.equal(c.deviceId, 'dev-1');
    assert.equal(c.online, true);
    assert.ok(c.lastRoutes.some(r => r.kind === 'tailscale'));
    assert.ok(c.lastRoutes.some(r => r.kind === 'relay' && r.baseUrl === 'https://relay.example.com/h/host-c'));

    // Standalone host preserved untouched
    assert.equal(standalone.spaceId, undefined);
    assert.equal(standalone.hostName, '独立测试机');
  });

  it('deduplicates duplicate records sharing the same hostPubKey when collapsing', () => {
    const dupHosts: PairedHostRecord[] = [
      {
        hostId: 'old-id-a',
        hostName: '旧记录A',
        hostPubKey: 'pub-a',
        deviceId: 'dev-1',
        relayUrl: 'https://relay.example.com',
        lastRoutes: [],
      },
      {
        hostId: 'host-a',
        hostName: '新记录A',
        hostPubKey: 'pub-a',
        deviceId: 'dev-1',
        relayUrl: 'https://relay.example.com',
        lastRoutes: [],
      },
    ];
    const spaceInfo: MobileSyncSpaceInfo = {
      spaceId: 'space123456789012345',
      groupEpoch: 1,
      mailboxKind: 'relay',
      peers: [
        {
          hostId: 'host-a',
          hostName: '主力机A',
          hostPubKey: 'pub-a',
          online: true,
          activeRuns: 0,
          routes: [],
        },
      ],
    };
    const next = reconcileSpacePeers(dupHosts, spaceInfo, 'host-a');
    assert.equal(next.length, 1);
    assert.equal(next[0].hostId, 'host-a');
    assert.equal(next[0].spaceId, 'space123456789012345');
  });
});

describe('SpaceRouter (ledger routing, live control routing, offline fallback & dispatch recommendation)', () => {
  const peers: MobileSpacePeer[] = [
    {
      hostId: 'pc-busy',
      hostName: '办公室PC',
      hostPubKey: 'pub-1',
      online: true,
      activeRuns: 3,
      routes: [{ kind: 'lan', baseUrl: 'http://192.168.1.10:19876', priority: 1 }],
      lastHeartbeat: '2026-12-19T06:00:00Z',
    },
    {
      hostId: 'pc-idle',
      hostName: '笔记本',
      hostPubKey: 'pub-2',
      online: true,
      activeRuns: 0,
      routes: [{ kind: 'relay', baseUrl: 'https://relay.example.com/h/pc-idle', priority: 3 }],
      lastHeartbeat: '2026-12-19T06:00:05Z',
    },
    {
      hostId: 'pc-off',
      hostName: '家里台式机',
      hostPubKey: 'pub-3',
      online: false,
      activeRuns: 1,
      routes: [{ kind: 'relay', baseUrl: 'https://relay.example.com/h/pc-off', priority: 3 }],
      lastHeartbeat: '2026-12-18T20:00:00Z',
    },
  ];

  const spaceInfo: MobileSyncSpaceInfo = {
    spaceId: 'sp000000000000000001',
    groupEpoch: 2,
    mailboxKind: 'relay',
    peers,
  };

  it('routes ledger operations to active online host or best reachable online peer', () => {
    const router = new SpaceRouter(spaceInfo, 'pc-busy');
    const r1 = router.routeAction('mobile.listTasks');
    assert.equal(r1.kind, 'ledger');
    assert.equal(r1.hostId, 'pc-busy');
    assert.equal(r1.fallbackUsed, false);

    // When active host is offline, picks best reachable online peer
    router.setActiveHostId('pc-off');
    const r2 = router.routeAction('mobile.createTask');
    assert.equal(r2.kind, 'ledger');
    assert.equal(r2.hostId, 'pc-busy'); // LAN beats Relay
    assert.equal(r2.fallbackUsed, true);
  });

  it('routes live execution control directly to online ownerHostId without manual switch', () => {
    const router = new SpaceRouter(spaceInfo, 'pc-busy');
    for (const action of [
      'mobile.getTaskScreen',
      'mobile.replyCheckpoint',
      'mobile.sendSteer',
      'mobile.cancelCurrentTurn',
      'mobile.abortTask',
    ]) {
      const dec = router.routeAction(action, {
        task: { ownerHostId: 'pc-idle', ownerHostName: '笔记本' },
      });
      assert.equal(dec.kind, 'live_control');
      assert.equal(dec.hostId, 'pc-idle');
      assert.equal(dec.routedToOwner, true);
      assert.equal(dec.handoffAvailable, false);
    }
  });

  it('falls back cleanly to online peer with handoffAvailable=true when ownerHostId is offline', () => {
    const router = new SpaceRouter(spaceInfo, 'pc-busy');
    const dec = router.routeAction('mobile.getTaskScreen', {
      task: { ownerHostId: 'pc-off', ownerHostName: '家里台式机' },
    });
    assert.equal(dec.kind, 'live_control');
    assert.equal(dec.hostId, 'pc-busy');
    assert.equal(dec.routedToOwner, false);
    assert.equal(dec.fallbackUsed, true);
    assert.equal(dec.handoffAvailable, true);
  });

  it('recommendDispatchHost picks the online desktop peer with fewest activeRuns', () => {
    const rec = recommendDispatchHost(peers);
    assert.ok(rec);
    assert.equal(rec.hostId, 'pc-idle');
    assert.equal(rec.activeRuns, 0);

    // If all peers are offline, returns null
    const none = recommendDispatchHost(peers.map(p => ({ ...p, online: false })));
    assert.equal(none, null);
  });

  it('buildSpaceFailoverOrder orders primary host first then remaining same-space online peers', () => {
    const hosts: PairedHostRecord[] = [
      { hostId: 'pc-off', hostName: '家里', hostPubKey: 'p3', deviceId: 'd', relayUrl: '', lastRoutes: [], spaceId: 'sp1', online: false, activeRuns: 0 },
      { hostId: 'pc-busy', hostName: '办公', hostPubKey: 'p1', deviceId: 'd', relayUrl: '', lastRoutes: [], spaceId: 'sp1', online: true, activeRuns: 2 },
      { hostId: 'pc-idle', hostName: '笔记', hostPubKey: 'p2', deviceId: 'd', relayUrl: '', lastRoutes: [], spaceId: 'sp1', online: true, activeRuns: 0 },
      { hostId: 'other-pc', hostName: '他空间', hostPubKey: 'p4', deviceId: 'd', relayUrl: '', lastRoutes: [], spaceId: 'sp2', online: true, activeRuns: 0 },
    ];
    const order = buildSpaceFailoverOrder(hosts, 'pc-off');
    assert.deepEqual(
      order.map(h => h.hostId),
      ['pc-off', 'pc-idle', 'pc-busy'],
    );
  });
});

describe('pendingOutbox enqueue & idempotent drain with clientRequestId', () => {
  it('deduplicates by clientRequestId and replays items preserving exact clientRequestId', async () => {
    const kv = createMemoryKV();
    const item1 = await enqueuePendingOutboxToKV(kv, {
      clientRequestId: 'req-offline-001',
      action: 'mobile.createTask',
      payload: { title: '离线快录任务', description: '待同步', priority: 3 },
      spaceId: 'sp1',
      createdAt: 1000,
    });
    // Re-enqueuing with same clientRequestId must be idempotent
    const dup = await enqueuePendingOutboxToKV(kv, {
      clientRequestId: 'req-offline-001',
      action: 'mobile.createTask',
      payload: { title: '离线快录任务', description: '待同步', priority: 3 },
      spaceId: 'sp1',
      createdAt: 1005,
    });
    assert.equal(dup.id, item1.id);

    await enqueuePendingOutboxToKV(kv, {
      clientRequestId: 'req-offline-002',
      action: 'mobile.addComment',
      payload: { taskId: 't-1', content: '离线备注' },
      spaceId: 'sp1',
      createdAt: 2000,
    });

    const queued = await loadPendingOutboxFromKV(kv);
    assert.equal(queued.length, 2);

    const calls: Array<{ action: string; payload: Record<string, unknown>; clientRequestId?: string }> = [];
    let failSecondOnce = true;
    const mockClient: OutboxRpcClient = {
      async call<T>(action: string, payload: Record<string, unknown> = {}, opts?: { clientRequestId?: string }) {
        calls.push({ action, payload, clientRequestId: opts?.clientRequestId });
        if (action === 'mobile.addComment' && failSecondOnce) {
          failSecondOnce = false;
          throw new Error('temporary network error');
        }
        return { ok: true } as T;
      },
    };

    const firstPass = await drainPendingOutbox(mockClient, {
      load: () => loadPendingOutboxFromKV(kv),
      remove: id => removePendingOutboxFromKV(kv, id),
      spaceId: 'sp1',
    });
    assert.equal(firstPass.drained, 1);
    assert.equal(firstPass.failed, 1);
    assert.equal(firstPass.remaining, 1);
    assert.equal(calls[0].clientRequestId, 'req-offline-001');
    assert.equal(calls[1].clientRequestId, 'req-offline-002');

    // Second pass replays the failed item with the SAME clientRequestId
    const secondPass = await drainPendingOutbox(mockClient, {
      load: () => loadPendingOutboxFromKV(kv),
      remove: id => removePendingOutboxFromKV(kv, id),
      spaceId: 'sp1',
    });
    assert.equal(secondPass.drained, 1);
    assert.equal(secondPass.failed, 0);
    assert.equal(secondPass.remaining, 0);
    assert.equal(calls[2].clientRequestId, 'req-offline-002');
  });

  it('stores OfflineMailboxConfig secrets only in SecretKVStorage and clears them when disabled', async () => {
    const kv = createMemoryKV();
    const secrets = createMemorySecrets();
    const cfg: OfflineMailboxConfig = {
      enabled: true,
      spaceId: 'sp123456789012345678',
      epoch: 4,
      mailboxKind: 'webdav',
      baseUrl: 'https://dav.example.com/dav',
      epochKeyB64: encodeB64Url(randomBytes(32)),
      mobileDeviceId: 'mob-dev-1',
      webdavUsername: 'alice',
      webdavPassword: 'super-secret-password',
    };
    await saveOfflineMailboxConfigToKV(kv, secrets, cfg);
    // Plain KV must NOT contain epochKeyB64 or webdavPassword
    const rawMeta = JSON.stringify(Array.from(kv.dump().entries()));
    assert.equal(rawMeta.includes(cfg.epochKeyB64), false);
    assert.equal(rawMeta.includes('super-secret-password'), false);

    const loaded = await loadOfflineMailboxConfigFromKV(kv, secrets);
    assert.deepEqual(loaded, cfg);

    // Disabling P3 wipes secrets immediately
    await saveOfflineMailboxConfigToKV(kv, secrets, { ...cfg, enabled: false });
    assert.equal(secrets.dump().size, 0);
    assert.equal(await loadOfflineMailboxConfigFromKV(kv, secrets), null);
  });
});

describe('OfflineMailboxClient (Go EncryptObject AAD compatibility & mobile_client write boundary)', () => {
  it('decrypts Go EncryptObject AES-256-GCM format with exact AAD and rejects tampered AAD', () => {
    const masterKey = randomBytes(32);
    const spaceId = 'abcdefghijklmnopqrst';
    const epoch = 2;
    const hostId = 'desktop-host-a';
    const objKey = `hosts/${hostId}/snapshots/snap_0000019b12345678-0000-${hostId}.enc`;
    const subkeys = deriveEpochSubkeys(masterKey, spaceId, epoch);

    const payload = utf8ToBytes(JSON.stringify({ tasks: [{ id: 't1', title: '离线快照任务', status: 'review' }] }));
    const wireCiphertext = encryptSyncObject(subkeys.opsKey, spaceId, epoch, hostId, objKey, payload);

    // Wire format must be [12-byte nonce][ciphertext + 16-byte GCM tag]
    assert.equal(wireCiphertext.length, 12 + payload.length + 16);

    const decrypted = decryptSyncObject(subkeys.opsKey, spaceId, epoch, hostId, objKey, wireCiphertext);
    assert.equal(bytesToUtf8(decrypted), bytesToUtf8(payload));

    // Wrong spaceId / epoch / hostId / objectKey MUST fail authentication
    assert.throws(() =>
      decryptSyncObject(subkeys.opsKey, 'wrongspaceid12345678', epoch, hostId, objKey, wireCiphertext),
    );
    assert.throws(() =>
      decryptSyncObject(subkeys.opsKey, spaceId, epoch + 1, hostId, objKey, wireCiphertext),
    );
    assert.throws(() =>
      decryptSyncObject(subkeys.opsKey, spaceId, epoch, 'other-host', objKey, wireCiphertext),
    );
    assert.throws(() =>
      decryptSyncObject(subkeys.opsKey, spaceId, epoch, hostId, `hosts/${hostId}/snapshots/other.enc`, wireCiphertext),
    );
  });

  it('fetches & decrypts host snapshots and restricts writes strictly to hosts/<mobileDeviceId>/ops/', async () => {
    const devKeys = generateEd25519Keypair();
    const masterKey = randomBytes(32);
    const spaceId = 'abcdefghijklmnopqrst';
    const epoch = 3;
    const mobileDeviceId = 'mobile-iphone-01';
    const subkeys = deriveEpochSubkeys(masterKey, spaceId, epoch);

    const hostSnapKey = 'hosts/desktop-a/snapshots/snap_0000019b00000001-0000-desktop-a.enc';
    const snapPlain = utf8ToBytes(
      JSON.stringify({
        tasks: [
          {
            id: 'task-1',
            syncKey: 'yunxiao:1001',
            title: '修复订单状态机',
            status: 'review',
            source: 'yunxiao',
            latestSummary: '已完成回归测试',
            ownerHostId: 'desktop-a',
            ownerHostName: '办公室PC',
            updatedAt: '2026-12-19T05:30:00Z',
            createdAt: '2026-12-19T04:00:00Z',
          },
        ],
      }),
    );
    const encryptedSnap = encryptSyncObject(subkeys.opsKey, spaceId, epoch, 'desktop-a', hostSnapKey, snapPlain);

    const objects = new Map<string, Uint8Array>([[hostSnapKey, encryptedSnap]]);
    const putKeys: string[] = [];

    const mockFetch: typeof fetch = async (input, init) => {
      const url = new URL(String(input));
      const method = (init?.method || 'GET').toUpperCase();
      const headers = new Headers(init?.headers);

      // Verify Relay Ed25519 signature (`starhelm-sync-v1|...`) on every request!
      const pubB64 = headers.get('X-StarHelm-Pub') || '';
      const tsMs = Number(headers.get('X-StarHelm-Ts') || '0');
      const nonce = headers.get('X-StarHelm-Nonce') || '';
      const sigB64 = headers.get('X-StarHelm-Sig') || '';
      const bodyBytes =
        init?.body instanceof Uint8Array
          ? init.body
          : init?.body
            ? new Uint8Array(await new Response(init.body).arrayBuffer())
            : new Uint8Array(0);
      const reqUri = `${url.pathname}${url.search}`;
      const msg = buildSyncAuthMessage(method, reqUri, bodyBytes, tsMs, nonce);
      assert.equal(pubB64, encodeB64Url(devKeys.pub));
      assert.equal(verifyEd25519(devKeys.pub, msg, sigB64), true);

      const listPath = `/v1/sync/spaces/${spaceId}/objects`;
      if (method === 'GET' && url.pathname === listPath) {
        const prefix = url.searchParams.get('prefix') || '';
        const list = Array.from(objects.keys())
          .filter(k => !prefix || k.startsWith(prefix))
          .map(key => ({ key, size: objects.get(key)!.length }));
        return new Response(JSON.stringify({ objects: list }), { status: 200 });
      }
      const objPrefix = `${listPath}/`;
      if (url.pathname.startsWith(objPrefix)) {
        const key = decodeURIComponent(url.pathname.slice(objPrefix.length));
        if (method === 'GET') {
          const data = objects.get(key);
          if (!data) return new Response('not found', { status: 404 });
          return new Response(data as unknown as BodyInit, { status: 200, headers: { ETag: '"etag-1"' } });
        }
        if (method === 'PUT') {
          putKeys.push(key);
          objects.set(key, bodyBytes);
          return new Response('', { status: 201, headers: { ETag: '"etag-new"' } });
        }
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

    // 1. Upload mobile quick-create task -> valid OpChunkEnvelope{kind: "ops"} with standard Go fields (NO quick_create!)
    const uploaded = await client.quickCreateTaskOffline({
      title: '全离线快录任务',
      description: '地铁上记录',
      priority: 3,
      sourceLabel: '离线信箱',
      tags: ['移动端', '紧急'],
      dueAt: '2026-12-20T18:00:00Z',
      pinned: true,
      clientRequestId: 'mob-req-1',
      nowMs: 1766123456789,
    });
    assert.ok(uploaded.objectKey.startsWith(`hosts/${mobileDeviceId}/ops/`));
    assert.ok(uploaded.objectKey.endsWith('.enc'));
    assert.deepEqual(putKeys, [uploaded.objectKey]);

    // Verify wire bytes decrypt & gunzip to a real Go-compatible OpChunkEnvelope{kind: "ops"}
    const rawUploadedCipher = objects.get(uploaded.objectKey)!;
    const decryptedUploaded = await maybeGunzip(
      decryptSyncObject(subkeys.opsKey, spaceId, epoch, mobileDeviceId, uploaded.objectKey, rawUploadedCipher),
    );
    const decodedEnv = JSON.parse(bytesToUtf8(decryptedUploaded)) as OpChunkEnvelope;
    assert.equal(decodedEnv.protocolMajor, 1);
    assert.equal(decodedEnv.protocolMinor, 0);
    assert.equal(decodedEnv.kind, 'ops');
    assert.equal(decodedEnv.spaceId, spaceId);
    assert.equal(decodedEnv.epoch, epoch);
    assert.equal(decodedEnv.hostId, mobileDeviceId);
    assert.ok(Array.isArray(decodedEnv.ops) && decodedEnv.ops.length >= 6);
    assert.equal(
      decodedEnv.ops.some(op => op.field === 'quick_create'),
      false,
      'must never emit non-standard quick_create field',
    );
    const fieldMap = new Map(decodedEnv.ops.map(op => [op.field, JSON.parse(op.valueJson)]));
    assert.equal(fieldMap.get('title'), '全离线快录任务');
    assert.equal(fieldMap.get('description'), '地铁上记录');
    assert.equal(fieldMap.get('priority'), 3);
    assert.equal(fieldMap.get('source'), 'local');
    assert.deepEqual(fieldMap.get('lifecycle_bundle'), { st: 'inbox' });
    assert.equal(fieldMap.get('due_at'), '2026-12-20T18:00:00Z');
    assert.equal(fieldMap.get('pinned'), true);
    assert.equal(fieldMap.get('tags:item:移动端'), '移动端');
    assert.equal(fieldMap.get('tags:item:紧急'), '紧急');

    // Round-trip decoded envelope directly through replaySyncOpsToTasks
    const roundTripped = replaySyncOpsToTasks(decodedEnv.ops);
    assert.equal(roundTripped.length, 1);
    assert.equal(roundTripped[0].title, '全离线快录任务');
    assert.equal(roundTripped[0].description, '地铁上记录');
    assert.equal(roundTripped[0].priority, 3);
    assert.equal(roundTripped[0].status, 'inbox');
    assert.equal(roundTripped[0].source, 'local');
    assert.equal(roundTripped[0].pinned, true);
    assert.deepEqual(roundTripped[0].tags?.slice().sort(), ['移动端', '紧急'].sort());

    // 2. Fetch legacy {tasks:[...]} snapshot + overlay Go-standard mobile OpChunkEnvelope -> both appear
    const res = await client.fetchSnapshotTasks();
    assert.equal(res.snapshotKeys.length, 1);
    assert.equal(res.tasks.length, 2);
    assert.ok(res.tasks.some(t => t.id === 'task-1' && t.latestSummary === '已完成回归测试'));
    assert.ok(res.tasks.some(t => t.title === '全离线快录任务' && t.sourceLabel === '离线信箱' && t.status === 'inbox'));

    // 3. Security boundary: NEVER allow writing group.json, leases/, blobs/, or another host's directory!
    for (const forbidden of [
      'group.json',
      '/group.json',
      'leases/abcdef0123456789abcdef01.lease.enc',
      'blobs/deadbeef.enc',
      'hosts/desktop-a/ops/001.enc',
      `hosts/${mobileDeviceId}/snapshots/snap_1.enc`,
      `hosts/${mobileDeviceId}/ops/../profile.enc`,
    ]) {
      assert.throws(() => assertMobileWritableKey(mobileDeviceId, forbidden));
      await assert.rejects(() => client.putMobileObject(forbidden, new Uint8Array(32)));
    }
    // Verify no forbidden key ever reached network PUT
    assert.equal(putKeys.length, 1);
  });

  it('decodes REAL gzipped Go OpChunkEnvelope{kind: "snapshot"} + desktop ops/*.enc + tombstones (including pure-JS Hermes gunzip)', async () => {
    const devKeys = generateEd25519Keypair();
    const masterKey = randomBytes(32);
    const spaceId = 'go-wire-compat-12345';
    const epoch = 4;
    const desktopId = 'desktop-win-01';
    const mobileDeviceId = 'mobile-hermes-01';
    const subkeys = deriveEpochSubkeys(masterKey, spaceId, epoch);

    const hlcT1 = formatHLC(1766100000000, 1, desktopId);
    const hlcT2 = formatHLC(1766100005000, 1, desktopId);
    const hlcT3 = formatHLC(1766100010000, 2, desktopId);
    const hlcDel = formatHLC(1766100020000, 1, desktopId);

    // Real Go OpChunkEnvelope{kind: "snapshot", ops: [...]}
    const goSnapshotEnv: OpChunkEnvelope = {
      protocolMajor: 1,
      protocolMinor: 0,
      kind: 'snapshot',
      spaceId,
      epoch,
      hostId: desktopId,
      createdAt: '2026-12-19T06:00:00Z',
      ops: [
        // Task 1: active yunxiao task
        {
          opId: 'op-1',
          hlc: hlcT1,
          hostId: desktopId,
          entityType: 'task',
          entityKey: 'yunxiao:org1:2001',
          field: 'title',
          opKind: 'set',
          valueJson: JSON.stringify('支付回调幂等重构'),
          createdAt: '2026-12-19T05:00:00Z',
        },
        {
          opId: 'op-2',
          hlc: hlcT1,
          hostId: desktopId,
          entityType: 'task',
          entityKey: 'yunxiao:org1:2001',
          field: 'description',
          opKind: 'set',
          valueJson: JSON.stringify('确保重复回调不会重复扣款'),
          createdAt: '2026-12-19T05:00:00Z',
        },
        {
          opId: 'op-3',
          hlc: hlcT1,
          hostId: desktopId,
          entityType: 'task',
          entityKey: 'yunxiao:org1:2001',
          field: 'source',
          opKind: 'set',
          valueJson: JSON.stringify('yunxiao'),
          createdAt: '2026-12-19T05:00:00Z',
        },
        {
          opId: 'op-4',
          hlc: hlcT1,
          hostId: desktopId,
          entityType: 'task',
          entityKey: 'yunxiao:org1:2001',
          field: 'priority',
          opKind: 'set',
          valueJson: JSON.stringify(5),
          createdAt: '2026-12-19T05:00:00Z',
        },
        {
          opId: 'op-5',
          hlc: hlcT1,
          hostId: desktopId,
          entityType: 'task',
          entityKey: 'yunxiao:org1:2001',
          field: 'lifecycle_bundle',
          opKind: 'set',
          valueJson: JSON.stringify({ st: 'paused', manuallyReopened: false }),
          createdAt: '2026-12-19T05:00:00Z',
        },
        {
          opId: 'op-6',
          hlc: hlcT1,
          hostId: desktopId,
          entityType: 'task',
          entityKey: 'yunxiao:org1:2001',
          field: 'summary',
          opKind: 'set',
          valueJson: JSON.stringify('已完成核心锁逻辑'),
          createdAt: '2026-12-19T05:00:00Z',
        },
        {
          opId: 'op-7',
          hlc: hlcT1,
          hostId: desktopId,
          entityType: 'task',
          entityKey: 'yunxiao:org1:2001',
          field: 'tags:item:backend',
          opKind: 'add',
          valueJson: JSON.stringify('backend'),
          createdAt: '2026-12-19T05:00:00Z',
        },
        {
          opId: 'op-8',
          hlc: hlcT1,
          hostId: desktopId,
          entityType: 'task',
          entityKey: 'yunxiao:org1:2001',
          field: 'tags:item:obsolete',
          opKind: 'add',
          valueJson: JSON.stringify('obsolete'),
          createdAt: '2026-12-19T05:00:00Z',
        },
        {
          opId: 'op-9',
          hlc: hlcT1,
          hostId: desktopId,
          entityType: 'task',
          entityKey: 'yunxiao:org1:2001',
          field: 'due_at',
          opKind: 'set',
          valueJson: JSON.stringify('2026-12-21T12:00:00Z'),
          createdAt: '2026-12-19T05:00:00Z',
        },
        {
          opId: 'op-10',
          hlc: hlcT1,
          hostId: desktopId,
          entityType: 'task',
          entityKey: 'yunxiao:org1:2001',
          field: 'pinned',
          opKind: 'set',
          valueJson: JSON.stringify(true),
          createdAt: '2026-12-19T05:00:00Z',
        },
        {
          opId: 'op-11',
          hlc: hlcT1,
          hostId: desktopId,
          entityType: 'task',
          entityKey: 'yunxiao:org1:2001',
          field: 'repo_label',
          opKind: 'set',
          valueJson: JSON.stringify('order-service'),
          createdAt: '2026-12-19T05:00:00Z',
        },
        {
          opId: 'op-12',
          hlc: hlcT1,
          hostId: desktopId,
          entityType: 'task',
          entityKey: 'yunxiao:org1:2001',
          field: 'owner_host_id',
          opKind: 'set',
          valueJson: JSON.stringify(desktopId),
          createdAt: '2026-12-19T05:00:00Z',
        },
        {
          opId: 'op-13',
          hlc: hlcT1,
          hostId: desktopId,
          entityType: 'task',
          entityKey: 'yunxiao:org1:2001',
          field: 'owner_host_name',
          opKind: 'set',
          valueJson: JSON.stringify('办公室Windows主力机'),
          createdAt: '2026-12-19T05:00:00Z',
        },
        // Task 2: will be suppressed by Go tombstone
        {
          opId: 'op-20',
          hlc: hlcT1,
          hostId: desktopId,
          entityType: 'task',
          entityKey: 'local:deleted-task-99',
          field: 'title',
          opKind: 'set',
          valueJson: JSON.stringify('已删除的草稿任务'),
          createdAt: '2026-12-19T05:00:00Z',
        },
        {
          opId: 'op-21',
          hlc: hlcT1,
          hostId: desktopId,
          entityType: 'task',
          entityKey: 'local:deleted-task-99',
          field: 'lifecycle_bundle',
          opKind: 'set',
          valueJson: JSON.stringify({ st: 'inbox' }),
          createdAt: '2026-12-19T05:00:00Z',
        },
        {
          opId: 'op-22',
          hlc: hlcDel,
          hostId: desktopId,
          entityType: 'tombstone',
          entityKey: 'task:local:deleted-task-99',
          field: 'deleted',
          opKind: 'set',
          valueJson: JSON.stringify({
            entityType: 'task',
            syncKey: 'local:deleted-task-99',
            deletedHlc: hlcDel,
            deletedAt: '2026-12-19T05:30:00Z',
          }),
          createdAt: '2026-12-19T05:30:00Z',
        },
      ],
    };

    // Incremental desktop op chunk updating Task 1 status to review, updating summary, and removing obsolete tag
    const desktopIncOps: OpChunkEnvelope = {
      protocolMajor: 1,
      protocolMinor: 0,
      kind: 'ops',
      spaceId,
      epoch,
      hostId: desktopId,
      createdAt: '2026-12-19T06:05:00Z',
      ops: [
        {
          opId: 'op-30',
          hlc: hlcT2,
          hostId: desktopId,
          entityType: 'task',
          entityKey: 'yunxiao:org1:2001',
          field: 'lifecycle_bundle',
          opKind: 'set',
          valueJson: JSON.stringify({ st: 'review' }),
          createdAt: '2026-12-19T06:05:00Z',
        },
        {
          opId: 'op-31',
          hlc: hlcT3,
          hostId: desktopId,
          entityType: 'task',
          entityKey: 'yunxiao:org1:2001',
          field: 'summary',
          opKind: 'set',
          valueJson: JSON.stringify('单测与回归测试全部通过，待验收'),
          createdAt: '2026-12-19T06:06:00Z',
        },
        {
          opId: 'op-32',
          hlc: hlcT3,
          hostId: desktopId,
          entityType: 'task',
          entityKey: 'yunxiao:org1:2001',
          field: 'tags:item:obsolete',
          opKind: 'remove',
          valueJson: JSON.stringify('obsolete'),
          createdAt: '2026-12-19T06:06:00Z',
        },
      ],
    };

    const gzSnapBytes = new Uint8Array(gzipSync(utf8ToBytes(JSON.stringify(goSnapshotEnv))));
    const gzIncBytes = new Uint8Array(gzipSync(utf8ToBytes(JSON.stringify(desktopIncOps))));

    // Verify pure-JS RFC 1952/1951 gunzipPure decodes real zlib gzip output (Hermes path!)
    assert.equal(gzSnapBytes[0], 0x1f);
    assert.equal(gzSnapBytes[1], 0x8b);
    assert.equal(bytesToUtf8(gunzipPure(gzSnapBytes)), JSON.stringify(goSnapshotEnv));
    assert.equal(bytesToUtf8(gunzipPure(gzIncBytes)), JSON.stringify(desktopIncOps));
    // Also test stored (level 0) and high-compression dynamic Huffman gzip payloads in pure JS
    const largeUtf8 = JSON.stringify({ repeated: '中文同步测试-StarHelm-'.repeat(400), env: goSnapshotEnv });
    assert.equal(bytesToUtf8(gunzipPure(new Uint8Array(gzipSync(utf8ToBytes(largeUtf8), { level: 0 })))), largeUtf8);
    assert.equal(bytesToUtf8(gunzipPure(new Uint8Array(gzipSync(utf8ToBytes(largeUtf8), { level: 9 })))), largeUtf8);

    const snapKey = `hosts/${desktopId}/snapshots/snap_${hlcT1}.enc`;
    const incKey = `hosts/${desktopId}/ops/00000001_00000003_1766100010000.enc`;
    const objects = new Map<string, Uint8Array>([
      [snapKey, encryptSyncObject(subkeys.opsKey, spaceId, epoch, desktopId, snapKey, gzSnapBytes)],
      [incKey, encryptSyncObject(subkeys.opsKey, spaceId, epoch, desktopId, incKey, gzIncBytes)],
    ]);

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
        const data = objects.get(key);
        if (!data) return new Response('not found', { status: 404 });
        return new Response(data as unknown as BodyInit, { status: 200, headers: { ETag: '"e1"' } });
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
    assert.deepEqual(result.snapshotKeys, [snapKey]);
    // Tombstoned task MUST be excluded, only Task 1 remains with replayed incremental ops
    assert.equal(result.tasks.length, 1);
    const task = result.tasks[0];
    assert.equal(task.syncKey, 'yunxiao:org1:2001');
    assert.equal(task.title, '支付回调幂等重构');
    assert.equal(task.description, '确保重复回调不会重复扣款');
    assert.equal(task.status, 'review'); // Updated from paused -> review by desktop ops/*.enc
    assert.equal(task.priority, 5);
    assert.equal(task.source, 'yunxiao');
    assert.equal(task.latestSummary, '单测与回归测试全部通过，待验收');
    assert.deepEqual(task.tags, ['backend']); // obsolete removed by incremental op
    assert.equal(task.dueAt, '2026-12-21T12:00:00Z');
    assert.equal(task.pinned, true);
    assert.equal(task.repoName, 'order-service');
    assert.equal(task.ownerHostId, desktopId);
    assert.equal(task.ownerHostName, '办公室Windows主力机');
  });

  it('signs canonical /v1/sync/spaces/... URI when Relay baseUrl includes a reverse-proxy subpath', async () => {
    const devKeys = generateEd25519Keypair();
    const masterKey = randomBytes(32);
    const spaceId = 'subpath-space-123456';
    const epoch = 1;
    const mobileDeviceId = 'mobile-subpath-01';

    assert.equal(
      canonicalSyncSignUri('https://www.fengzx.net/starhelm-relay/v1/sync/spaces/sp1/objects?prefix=hosts%2F'),
      '/v1/sync/spaces/sp1/objects?prefix=hosts%2F',
    );

    const seenRequests: Array<{ fullPathname: string; signedCanonicalUri: string; method: string }> = [];

    const mockFetch: typeof fetch = async (input, init) => {
      const url = new URL(String(input));
      const method = (init?.method || 'GET').toUpperCase();
      const headers = new Headers(init?.headers);
      const tsMs = Number(headers.get('X-StarHelm-Ts') || '0');
      const nonce = headers.get('X-StarHelm-Nonce') || '';
      const sigB64 = headers.get('X-StarHelm-Sig') || '';
      const bodyBytes =
        init?.body instanceof Uint8Array
          ? init.body
          : init?.body
            ? new Uint8Array(await new Response(init.body).arrayBuffer())
            : new Uint8Array(0);

      // The HTTP request MUST hit the reverse-proxy subpath `/starhelm-relay/v1/sync/spaces/...`
      assert.ok(url.pathname.startsWith('/starhelm-relay/v1/sync/spaces/'));

      // The Ed25519 signature MUST sign canonical `/v1/sync/spaces/...` (matching Relay server after subpath strip)
      const canonicalUri = `${url.pathname.slice('/starhelm-relay'.length)}${url.search}`;
      const canonicalMsg = buildSyncAuthMessage(method, canonicalUri, bodyBytes, tsMs, nonce);
      assert.equal(verifyEd25519(devKeys.pub, canonicalMsg, sigB64), true);

      // Verify raw unstripped subpath does NOT verify (proving canonical URI was actually signed)
      const bodyHashHex = createHash('sha256').update(bodyBytes).digest('hex');
      const rawWithSubpath = utf8ToBytes(
        `starhelm-sync-v1|${method}|${url.pathname}${url.search}|${bodyHashHex}|${tsMs}|${nonce}`,
      );
      assert.equal(verifyEd25519(devKeys.pub, rawWithSubpath, sigB64), false);

      seenRequests.push({ fullPathname: url.pathname, signedCanonicalUri: canonicalUri, method });

      if (method === 'GET') {
        return new Response(JSON.stringify({ objects: [] }), { status: 200 });
      }
      return new Response('', { status: 201, headers: { ETag: '"subpath-etag"' } });
    };

    const client = new OfflineMailboxClient({
      config: {
        enabled: true,
        spaceId,
        epoch,
        mailboxKind: 'relay',
        baseUrl: 'https://www.fengzx.net/starhelm-relay',
        epochKeyB64: encodeB64Url(masterKey),
        mobileDeviceId,
      },
      devicePriv: devKeys.priv,
      devicePub: devKeys.pub,
      fetchImpl: mockFetch,
    });

    await client.listObjects('hosts/');
    await client.quickCreateTaskOffline({ title: '子路径签名验证任务', nowMs: 1766123456789 });

    assert.equal(seenRequests.length, 2);
    assert.equal(seenRequests[0].method, 'GET');
    assert.equal(seenRequests[0].fullPathname, `/starhelm-relay/v1/sync/spaces/${spaceId}/objects`);
    assert.equal(seenRequests[0].signedCanonicalUri, `/v1/sync/spaces/${spaceId}/objects?prefix=hosts%2F`);
    assert.equal(seenRequests[1].method, 'PUT');
    assert.ok(seenRequests[1].fullPathname.startsWith(`/starhelm-relay/v1/sync/spaces/${spaceId}/objects/hosts/`));
    assert.ok(seenRequests[1].signedCanonicalUri.startsWith(`/v1/sync/spaces/${spaceId}/objects/hosts/`));
  });

  it('keeps HLC strictly monotonic when 16-bit counter wraps past 0xffff', () => {
    const devKeys = generateEd25519Keypair();
    const masterKey = randomBytes(32);
    const fixedMs = 1766123456789;
    const hostId = 'mob-hlc-wrap';

    // Direct formatHLC overflow carry check
    const atMax = formatHLC(fixedMs, 0xffff, hostId);
    const wrapped = formatHLC(fixedMs, 0x10000, hostId);
    assert.equal(wrapped, formatHLC(fixedMs + 1, 0, hostId));
    assert.ok(wrapped > atMax, `expected ${wrapped} > ${atMax}`);

    // Client nextHlc monotonic wrap across full 16-bit range at constant wall time
    const client = new OfflineMailboxClient({
      config: {
        enabled: true,
        spaceId: 'hlc-wrap-space-12345',
        epoch: 1,
        mailboxKind: 'relay',
        baseUrl: 'https://relay.example.com',
        epochKeyB64: encodeB64Url(masterKey),
        mobileDeviceId: hostId,
      },
      devicePriv: devKeys.priv,
      devicePub: devKeys.pub,
    });

    let prev = client.nextHlc(fixedMs);
    assert.equal(prev, formatHLC(fixedMs, 0, hostId));

    for (let i = 1; i <= 0xffff; i++) {
      const cur = client.nextHlc(fixedMs);
      assert.ok(cur > prev, `HLC regressed at i=${i}: ${cur} <= ${prev}`);
      prev = cur;
    }
    assert.equal(prev, formatHLC(fixedMs, 0xffff, hostId));

    // 65537th call at the exact same wall ms MUST increment physicalMs += 1 and reset counter = 0
    const afterWrap0 = client.nextHlc(fixedMs);
    assert.equal(afterWrap0, formatHLC(fixedMs + 1, 0, hostId));
    assert.ok(afterWrap0 > prev);

    const afterWrap1 = client.nextHlc(fixedMs);
    assert.equal(afterWrap1, formatHLC(fixedMs + 1, 1, hostId));
    assert.ok(afterWrap1 > afterWrap0);
  });

  it('decrypts previous-epoch host snapshots under the same EpochMasterKey while writing at current epoch', async () => {
    const devKeys = generateEd25519Keypair();
    const masterKey = randomBytes(32);
    const otherMasterKey = randomBytes(32);
    const spaceId = 'epoch-bump-space-123';
    const desktopId = 'desktop-epoch-a';
    const mobileDeviceId = 'mobile-epoch-01';

    // Desktop produced a snapshot at epoch = 2 before ApproveJoinMember bumped epoch to 3 (same EpochMasterKey)
    const subEpoch2 = deriveEpochSubkeys(masterKey, spaceId, 2);
    const subEpoch3 = deriveEpochSubkeys(masterKey, spaceId, 3);
    const hlc = formatHLC(1766200000000, 1, desktopId);
    const snapKey = `hosts/${desktopId}/snapshots/snap_${hlc}.enc`;
    const snapEnv: OpChunkEnvelope = {
      protocolMajor: 1,
      protocolMinor: 0,
      kind: 'snapshot',
      spaceId,
      epoch: 2,
      hostId: desktopId,
      createdAt: '2026-12-19T07:00:00Z',
      ops: [
        {
          opId: 'op-ep2-1',
          hlc,
          hostId: desktopId,
          entityType: 'task',
          entityKey: 'yunxiao:org1:3001',
          field: 'title',
          opKind: 'set',
          valueJson: JSON.stringify('跨 epoch 兼容快照任务'),
          createdAt: '2026-12-19T07:00:00Z',
        },
        {
          opId: 'op-ep2-2',
          hlc,
          hostId: desktopId,
          entityType: 'task',
          entityKey: 'yunxiao:org1:3001',
          field: 'lifecycle_bundle',
          opKind: 'set',
          valueJson: JSON.stringify({ st: 'review' }),
          createdAt: '2026-12-19T07:00:00Z',
        },
      ],
    };
    const gzSnap = new Uint8Array(gzipSync(utf8ToBytes(JSON.stringify(snapEnv))));
    const ctEpoch2 = encryptSyncObject(subEpoch2.opsKey, spaceId, 2, desktopId, snapKey, gzSnap);

    const objects = new Map<string, Uint8Array>([[snapKey, ctEpoch2]]);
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
      if (url.pathname.startsWith(objPrefix)) {
        const key = decodeURIComponent(url.pathname.slice(objPrefix.length));
        if (method === 'GET') {
          const data = objects.get(key);
          if (!data) return new Response('not found', { status: 404 });
          return new Response(data as unknown as BodyInit, { status: 200, headers: { ETag: '"ep2"' } });
        }
        if (method === 'PUT') {
          const bodyBytes =
            init?.body instanceof Uint8Array
              ? init.body
              : new Uint8Array(await new Response(init?.body).arrayBuffer());
          objects.set(key, bodyBytes);
          return new Response('', { status: 201, headers: { ETag: '"ep3-new"' } });
        }
      }
      return new Response('not found', { status: 404 });
    };

    const clientAtEpoch3 = new OfflineMailboxClient({
      config: {
        enabled: true,
        spaceId,
        epoch: 3,
        mailboxKind: 'relay',
        baseUrl: 'https://relay.example.com',
        epochKeyB64: encodeB64Url(masterKey),
        mobileDeviceId,
      },
      devicePriv: devKeys.priv,
      devicePub: devKeys.pub,
      fetchImpl: mockFetch,
    });

    // Direct decryptHostObject falls back from epoch 3 -> epoch 2
    const decryptedRaw = clientAtEpoch3.decryptHostObject(desktopId, snapKey, ctEpoch2);
    assert.deepEqual(decryptedRaw, gzSnap);

    // End-to-end fetchSnapshotTasks decodes the epoch 2 snapshot seamlessly
    const fetched = await clientAtEpoch3.fetchSnapshotTasks();
    assert.deepEqual(fetched.snapshotKeys, [snapKey]);
    assert.equal(fetched.tasks.length, 1);
    assert.equal(fetched.tasks[0].title, '跨 epoch 兼容快照任务');
    assert.equal(fetched.tasks[0].status, 'review');

    // Writes still use primary epoch = 3
    const uploaded = await clientAtEpoch3.quickCreateTaskOffline({
      title: '新 epoch 写入任务',
      nowMs: 1766200010000,
    });
    assert.equal(uploaded.envelope.epoch, 3);
    const uploadedCipher = objects.get(uploaded.objectKey)!;
    const uploadedPlain = await maybeGunzip(
      decryptSyncObject(subEpoch3.opsKey, spaceId, 3, mobileDeviceId, uploaded.objectKey, uploadedCipher),
    );
    assert.equal((JSON.parse(bytesToUtf8(uploadedPlain)) as OpChunkEnvelope).epoch, 3);
    assert.throws(() =>
      decryptSyncObject(subEpoch2.opsKey, spaceId, 2, mobileDeviceId, uploaded.objectKey, uploadedCipher),
    );

    // Different EpochMasterKey MUST still be rejected
    const wrongKeySub2 = deriveEpochSubkeys(otherMasterKey, spaceId, 2);
    const ctWrongKey = encryptSyncObject(wrongKeySub2.opsKey, spaceId, 2, desktopId, snapKey, gzSnap);
    assert.throws(() => clientAtEpoch3.decryptHostObject(desktopId, snapKey, ctWrongKey));

    // Bounded lookback window: at epoch = 10, minEpoch = 2, so epoch = 2 succeeds while epoch = 1 fails
    const clientAtEpoch10 = new OfflineMailboxClient({
      config: {
        enabled: true,
        spaceId,
        epoch: 10,
        mailboxKind: 'relay',
        baseUrl: 'https://relay.example.com',
        epochKeyB64: encodeB64Url(masterKey),
        mobileDeviceId,
      },
      devicePriv: devKeys.priv,
      devicePub: devKeys.pub,
      fetchImpl: mockFetch,
    });
    assert.deepEqual(clientAtEpoch10.decryptHostObject(desktopId, snapKey, ctEpoch2), gzSnap);
    const subEpoch1 = deriveEpochSubkeys(masterKey, spaceId, 1);
    const ctEpoch1 = encryptSyncObject(subEpoch1.opsKey, spaceId, 1, desktopId, snapKey, gzSnap);
    assert.throws(() => clientAtEpoch10.decryptHostObject(desktopId, snapKey, ctEpoch1));
  });

  it('falls back to Depth: 1 recursive BFS in WebDAV listObjects when Depth: infinity returns 403', async () => {
    const devKeys = generateEd25519Keypair();
    const masterKey = randomBytes(32);
    const spaceId = 'webdav-bfs-space-123';
    const mobileDeviceId = 'mobile-webdav-01';
    const rootPath = `/dav/spaces/${spaceId}`;

    // Map directory path (without trailing slash) -> multistatus XML body for Depth: 1
    const dirListings = new Map<string, string>([
      [
        `${rootPath}/hosts`,
        `<?xml version="1.0" encoding="utf-8"?>
<d:multistatus xmlns:d="DAV:">
  <d:response>
    <d:href>${rootPath}/hosts/</d:href>
    <d:propstat>
      <d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop>
      <d:status>HTTP/1.1 200 OK</d:status>
    </d:propstat>
  </d:response>
  <d:response>
    <d:href>${rootPath}/hosts/desktop-b</d:href>
    <d:propstat>
      <d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop>
      <d:status>HTTP/1.1 200 OK</d:status>
    </d:propstat>
  </d:response>
  <d:response>
    <d:href>${rootPath}/hosts/desktop-a/</d:href>
    <d:propstat>
      <d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop>
      <d:status>HTTP/1.1 200 OK</d:status>
    </d:propstat>
  </d:response>
</d:multistatus>`,
      ],
      [
        `${rootPath}/hosts/desktop-b`,
        `<?xml version="1.0" encoding="utf-8"?>
<d:multistatus xmlns:d="DAV:">
  <d:response>
    <d:href>${rootPath}/hosts/desktop-b/</d:href>
    <d:propstat>
      <d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop>
      <d:status>HTTP/1.1 200 OK</d:status>
    </d:propstat>
  </d:response>
  <d:response>
    <d:href>${rootPath}/hosts/desktop-b/snapshots/</d:href>
    <d:propstat>
      <d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop>
      <d:status>HTTP/1.1 200 OK</d:status>
    </d:propstat>
  </d:response>
</d:multistatus>`,
      ],
      [
        `${rootPath}/hosts/desktop-b/snapshots`,
        `<?xml version="1.0" encoding="utf-8"?>
<d:multistatus xmlns:d="DAV:">
  <d:response>
    <d:href>${rootPath}/hosts/desktop-b/snapshots/</d:href>
    <d:propstat>
      <d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop>
      <d:status>HTTP/1.1 200 OK</d:status>
    </d:propstat>
  </d:response>
  <d:response>
    <d:href>${rootPath}/hosts/desktop-b/snapshots/snap_002.enc</d:href>
    <d:propstat>
      <d:prop>
        <d:resourcetype/>
        <d:getcontentlength>512</d:getcontentlength>
        <d:getetag>"etag-b-snap"</d:getetag>
      </d:prop>
      <d:status>HTTP/1.1 200 OK</d:status>
    </d:propstat>
  </d:response>
</d:multistatus>`,
      ],
      [
        `${rootPath}/hosts/desktop-a`,
        `<?xml version="1.0" encoding="utf-8"?>
<d:multistatus xmlns:d="DAV:">
  <d:response>
    <d:href>${rootPath}/hosts/desktop-a/</d:href>
    <d:propstat>
      <d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop>
      <d:status>HTTP/1.1 200 OK</d:status>
    </d:propstat>
  </d:response>
  <d:response>
    <d:href>${rootPath}/hosts/desktop-a/snapshots/</d:href>
    <d:propstat>
      <d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop>
      <d:status>HTTP/1.1 200 OK</d:status>
    </d:propstat>
  </d:response>
  <d:response>
    <d:href>${rootPath}/hosts/desktop-a/ops/</d:href>
    <d:propstat>
      <d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop>
      <d:status>HTTP/1.1 200 OK</d:status>
    </d:propstat>
  </d:response>
</d:multistatus>`,
      ],
      [
        `${rootPath}/hosts/desktop-a/snapshots`,
        `<?xml version="1.0" encoding="utf-8"?>
<d:multistatus xmlns:d="DAV:">
  <d:response>
    <d:href>${rootPath}/hosts/desktop-a/snapshots/</d:href>
    <d:propstat>
      <d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop>
      <d:status>HTTP/1.1 200 OK</d:status>
    </d:propstat>
  </d:response>
  <d:response>
    <d:href>${rootPath}/hosts/desktop-a/snapshots/snap_001.enc</d:href>
    <d:propstat>
      <d:prop>
        <d:resourcetype/>
        <d:getcontentlength>256</d:getcontentlength>
        <d:getetag>"etag-a-snap"</d:getetag>
      </d:prop>
      <d:status>HTTP/1.1 200 OK</d:status>
    </d:propstat>
  </d:response>
</d:multistatus>`,
      ],
      [
        `${rootPath}/hosts/desktop-a/ops`,
        `<?xml version="1.0" encoding="utf-8"?>
<d:multistatus xmlns:d="DAV:">
  <d:response>
    <d:href>${rootPath}/hosts/desktop-a/ops/</d:href>
    <d:propstat>
      <d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop>
      <d:status>HTTP/1.1 200 OK</d:status>
    </d:propstat>
  </d:response>
  <d:response>
    <d:href>${rootPath}/hosts/desktop-a/ops/0001.enc</d:href>
    <d:propstat>
      <d:prop>
        <d:resourcetype/>
        <d:getcontentlength>128</d:getcontentlength>
        <d:getetag>"etag-a-op1"</d:getetag>
      </d:prop>
      <d:status>HTTP/1.1 200 OK</d:status>
    </d:propstat>
  </d:response>
  <d:response>
    <d:href>${rootPath}/hosts/desktop-a/ops/0001.enc</d:href>
    <d:propstat>
      <d:prop>
        <d:resourcetype/>
        <d:getcontentlength>128</d:getcontentlength>
      </d:prop>
      <d:status>HTTP/1.1 200 OK</d:status>
    </d:propstat>
  </d:response>
</d:multistatus>`,
      ],
    ]);

    const seenPropfinds: Array<{ pathname: string; depth: string }> = [];
    const mockFetch: typeof fetch = async (input, init) => {
      const url = new URL(String(input));
      const method = (init?.method || 'GET').toUpperCase();
      const headers = new Headers(init?.headers);
      assert.equal(method, 'PROPFIND');
      assert.ok((headers.get('Authorization') || '').startsWith('Basic '));

      const depth = headers.get('Depth') || '';
      seenPropfinds.push({ pathname: url.pathname, depth });

      if (depth === 'infinity') {
        return new Response('Depth infinity forbidden', { status: 403 });
      }
      if (depth === '1') {
        const key = url.pathname.replace(/\/+$/, '');
        const body = dirListings.get(key);
        if (!body) return new Response('not found', { status: 404 });
        return new Response(body, { status: 207, headers: { 'Content-Type': 'application/xml' } });
      }
      return new Response('bad depth', { status: 400 });
    };

    const client = new OfflineMailboxClient({
      config: {
        enabled: true,
        spaceId,
        epoch: 1,
        mailboxKind: 'webdav',
        baseUrl: 'https://dav.example.com/dav',
        epochKeyB64: encodeB64Url(masterKey),
        mobileDeviceId,
        webdavUsername: 'alice',
        webdavPassword: 'secret',
      },
      devicePriv: devKeys.priv,
      devicePub: devKeys.pub,
      fetchImpl: mockFetch,
    });

    const entries = await client.listObjects('hosts/');
    assert.equal(seenPropfinds[0].depth, 'infinity');
    assert.equal(seenPropfinds[0].pathname, `${rootPath}/hosts/`);
    assert.ok(seenPropfinds.slice(1).every(r => r.depth === '1'));
    assert.equal(seenPropfinds.length, 1 + dirListings.size);

    // Deduplicated and sorted lexicographically by key
    assert.deepEqual(
      entries.map(e => ({ key: e.key, size: e.size, etag: e.etag })),
      [
        { key: 'hosts/desktop-a/ops/0001.enc', size: 128, etag: 'etag-a-op1' },
        { key: 'hosts/desktop-a/snapshots/snap_001.enc', size: 256, etag: 'etag-a-snap' },
        { key: 'hosts/desktop-b/snapshots/snap_002.enc', size: 512, etag: 'etag-b-snap' },
      ],
    );
  });

  it('fetchSnapshotTasks reads ALL parts of a host latest multi-part snapshot while ignoring earlier generations', async () => {
    const devKeys = generateEd25519Keypair();
    const masterKey = randomBytes(32);
    const spaceId = 'multipart-snap-space-01';
    const epoch = 3;
    const desktopId = 'desktop-multi-01';
    const mobileDeviceId = 'mobile-multi-01';
    const subkeys = deriveEpochSubkeys(masterKey, spaceId, epoch);

    // Verify snapshotGenerationKey helper matches Go engine.go semantics
    assert.equal(
      snapshotGenerationKey('hosts/h1/snapshots/snap_0000019b00000001-0000-h1_p000.enc'),
      'hosts/h1/snapshots/snap_0000019b00000001-0000-h1',
    );
    assert.equal(
      snapshotGenerationKey('hosts/h1/snapshots/snap_0000019b00000001-0000-h1_p012.enc'),
      'hosts/h1/snapshots/snap_0000019b00000001-0000-h1',
    );
    assert.equal(
      snapshotGenerationKey('hosts/h1/snapshots/snap_0000019b00000001-0000-h1.enc'),
      'hosts/h1/snapshots/snap_0000019b00000001-0000-h1',
    );
    assert.equal(
      snapshotGenerationKey('hosts/h1/snapshots/snap_0000019b00000001-0000-h1_prod.enc'),
      'hosts/h1/snapshots/snap_0000019b00000001-0000-h1_prod',
    );

    const oldHlc = formatHLC(1766100000000, 1, desktopId);
    const newHlc1 = formatHLC(1766200000000, 1, desktopId);
    const newHlc2 = formatHLC(1766200000000, 2, desktopId);

    const oldSingleKey = `hosts/${desktopId}/snapshots/snap_${oldHlc}.enc`;
    const oldPart0Key = `hosts/${desktopId}/snapshots/snap_${oldHlc}_p000.enc`;
    const oldPart1Key = `hosts/${desktopId}/snapshots/snap_${oldHlc}_p001.enc`;
    const newPart0Key = `hosts/${desktopId}/snapshots/snap_${newHlc1}_p000.enc`;
    const newPart1Key = `hosts/${desktopId}/snapshots/snap_${newHlc1}_p001.enc`;

    const sealSnap = (key: string, ops: OpChunkEnvelope['ops']) => {
      const env: OpChunkEnvelope = {
        protocolMajor: 1,
        protocolMinor: 0,
        kind: 'snapshot',
        spaceId,
        epoch,
        hostId: desktopId,
        createdAt: '2026-12-19T08:00:00Z',
        ops,
      };
      const gz = new Uint8Array(gzipSync(utf8ToBytes(JSON.stringify(env))));
      return encryptSyncObject(subkeys.opsKey, spaceId, epoch, desktopId, key, gz);
    };

    const objects = new Map<string, Uint8Array>([
      // Obsolete earlier generations (must NOT be downloaded or applied)
      [
        oldSingleKey,
        sealSnap(oldSingleKey, [
          {
            opId: 'old-single-1',
            hlc: oldHlc,
            hostId: desktopId,
            entityType: 'task',
            entityKey: 'local:obsolete-single',
            field: 'title',
            opKind: 'set',
            valueJson: JSON.stringify('过时单分片任务'),
            createdAt: '2026-12-19T06:00:00Z',
          },
        ]),
      ],
      [
        oldPart0Key,
        sealSnap(oldPart0Key, [
          {
            opId: 'old-p0-1',
            hlc: oldHlc,
            hostId: desktopId,
            entityType: 'task',
            entityKey: 'local:obsolete-multi',
            field: 'title',
            opKind: 'set',
            valueJson: JSON.stringify('过时多分片任务'),
            createdAt: '2026-12-19T06:00:00Z',
          },
        ]),
      ],
      [
        oldPart1Key,
        sealSnap(oldPart1Key, [
          {
            opId: 'old-p1-1',
            hlc: oldHlc,
            hostId: desktopId,
            entityType: 'task',
            entityKey: 'local:obsolete-multi-2',
            field: 'title',
            opKind: 'set',
            valueJson: JSON.stringify('过时多分片任务2'),
            createdAt: '2026-12-19T06:00:00Z',
          },
        ]),
      ],
      // Latest generation: split across _p000 and _p001 (listed out of order to verify sorting!)
      [
        newPart1Key,
        sealSnap(newPart1Key, [
          {
            opId: 'new-p1-1',
            hlc: newHlc1,
            hostId: desktopId,
            entityType: 'task',
            entityKey: 'yunxiao:org1:5002',
            field: 'title',
            opKind: 'set',
            valueJson: JSON.stringify('分片1任务B'),
            createdAt: '2026-12-19T08:00:00Z',
          },
          {
            opId: 'new-p1-2',
            hlc: newHlc2,
            hostId: desktopId,
            entityType: 'task',
            entityKey: 'yunxiao:org1:5001',
            field: 'summary',
            opKind: 'set',
            valueJson: JSON.stringify('来自p001的跨分片摘要'),
            createdAt: '2026-12-19T08:00:01Z',
          },
        ]),
      ],
      [
        newPart0Key,
        sealSnap(newPart0Key, [
          {
            opId: 'new-p0-1',
            hlc: newHlc1,
            hostId: desktopId,
            entityType: 'task',
            entityKey: 'yunxiao:org1:5001',
            field: 'title',
            opKind: 'set',
            valueJson: JSON.stringify('分片0任务A'),
            createdAt: '2026-12-19T08:00:00Z',
          },
          {
            opId: 'new-p0-2',
            hlc: newHlc1,
            hostId: desktopId,
            entityType: 'task',
            entityKey: 'yunxiao:org1:5001',
            field: 'lifecycle_bundle',
            opKind: 'set',
            valueJson: JSON.stringify({ st: 'review' }),
            createdAt: '2026-12-19T08:00:00Z',
          },
        ]),
      ],
    ]);

    const fetchedObjectKeys: string[] = [];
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
        fetchedObjectKeys.push(key);
        const data = objects.get(key);
        if (!data) return new Response('not found', { status: 404 });
        return new Response(data as unknown as BodyInit, { status: 200, headers: { ETag: '"mp"' } });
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
    // Both parts of the latest generation fetched in sorted order; zero obsolete parts fetched
    assert.deepEqual(fetchedObjectKeys, [newPart0Key, newPart1Key]);
    assert.deepEqual(result.snapshotKeys, [newPart0Key, newPart1Key]);

    assert.equal(result.tasks.length, 2);
    const taskA = result.tasks.find(t => t.syncKey === 'yunxiao:org1:5001');
    const taskB = result.tasks.find(t => t.syncKey === 'yunxiao:org1:5002');
    assert.ok(taskA, 'task from _p000 must be present');
    assert.equal(taskA.title, '分片0任务A');
    assert.equal(taskA.status, 'review');
    assert.equal(taskA.latestSummary, '来自p001的跨分片摘要');
    assert.ok(taskB, 'task from _p001 must be present');
    assert.equal(taskB.title, '分片1任务B');
    assert.equal(
      result.tasks.some(t => t.syncKey?.startsWith('local:obsolete')),
      false,
      'earlier snapshot generations must be ignored',
    );
  });

  it('quickCreateTaskOffline on WebDAV issues recursive MKCOL before PUT and caches ensured dirs', async () => {
    const devKeys = generateEd25519Keypair();
    const masterKey = randomBytes(32);
    const spaceId = 'webdav-mkcol-space-01';
    const epoch = 2;
    const mobileDeviceId = 'mobile-dav-01';
    const subkeys = deriveEpochSubkeys(masterKey, spaceId, epoch);
    const basePrefix = '/dav';

    // Strict RFC 4918 WebDAV server state: only `/dav` and `/dav/spaces` initially exist.
    const existingDirs = new Set<string>([basePrefix, `${basePrefix}/spaces`]);
    const storedFiles = new Map<string, Uint8Array>();
    const requestLog: Array<{ method: string; pathname: string }> = [];

    const mockFetch: typeof fetch = async (input, init) => {
      const url = new URL(String(input));
      const method = (init?.method || 'GET').toUpperCase();
      const headers = new Headers(init?.headers);
      assert.ok((headers.get('Authorization') || '').startsWith('Basic '));

      const pathname = url.pathname;
      requestLog.push({ method, pathname });

      const trimmed = pathname.replace(/\/+$/, '');
      const parentDir = trimmed.slice(0, trimmed.lastIndexOf('/')) || '/';

      if (method === 'MKCOL') {
        if (!existingDirs.has(parentDir)) {
          // RFC 4918 Section 9.3.1: MKCOL without existing intermediate collections MUST return 409 Conflict
          return new Response('Conflict: missing parent collection', { status: 409 });
        }
        if (existingDirs.has(trimmed)) {
          return new Response('Method Not Allowed: already exists', { status: 405 });
        }
        existingDirs.add(trimmed);
        return new Response('', { status: 201 });
      }

      if (method === 'PUT') {
        if (!existingDirs.has(parentDir)) {
          // RFC 4918: PUT to missing parent collection MUST fail with 409 Conflict
          return new Response('Conflict: parent collection does not exist', { status: 409 });
        }
        const bodyBytes =
          init?.body instanceof Uint8Array
            ? init.body
            : init?.body
              ? new Uint8Array(await new Response(init.body).arrayBuffer())
              : new Uint8Array(0);
        storedFiles.set(trimmed, bodyBytes);
        return new Response('', { status: 201, headers: { ETag: '"dav-etag-1"' } });
      }

      return new Response('not found', { status: 404 });
    };

    const client = new OfflineMailboxClient({
      config: {
        enabled: true,
        spaceId,
        epoch,
        mailboxKind: 'webdav',
        baseUrl: `https://dav.example.com${basePrefix}`,
        epochKeyB64: encodeB64Url(masterKey),
        mobileDeviceId,
        webdavUsername: 'alice',
        webdavPassword: 'secret',
      },
      devicePriv: devKeys.priv,
      devicePub: devKeys.pub,
      fetchImpl: mockFetch,
    });

    const first = await client.quickCreateTaskOffline({
      title: 'WebDAV 首次离线快录',
      description: '验证递归 MKCOL',
      nowMs: 1766300000000,
    });

    // Must recursively MKCOL each segment before PUT, accepting 405 for `/dav/spaces/` and 201 for new dirs
    assert.deepEqual(requestLog.slice(0, 5), [
      { method: 'MKCOL', pathname: `${basePrefix}/spaces/` },
      { method: 'MKCOL', pathname: `${basePrefix}/spaces/${spaceId}/` },
      { method: 'MKCOL', pathname: `${basePrefix}/spaces/${spaceId}/hosts/` },
      { method: 'MKCOL', pathname: `${basePrefix}/spaces/${spaceId}/hosts/${mobileDeviceId}/` },
      { method: 'MKCOL', pathname: `${basePrefix}/spaces/${spaceId}/hosts/${mobileDeviceId}/ops/` },
    ]);
    assert.equal(requestLog.length, 6);
    assert.equal(requestLog[5].method, 'PUT');
    assert.equal(requestLog[5].pathname, `${basePrefix}/spaces/${spaceId}/${first.objectKey}`);

    // Verify stored encrypted blob decrypts cleanly
    const storedCipher = storedFiles.get(`${basePrefix}/spaces/${spaceId}/${first.objectKey}`)!;
    assert.ok(storedCipher);
    const plain = await maybeGunzip(
      decryptSyncObject(subkeys.opsKey, spaceId, epoch, mobileDeviceId, first.objectKey, storedCipher),
    );
    const env = JSON.parse(bytesToUtf8(plain)) as OpChunkEnvelope;
    assert.equal(env.kind, 'ops');
    assert.equal(env.hostId, mobileDeviceId);
    assert.ok(env.ops.some(op => op.field === 'title' && JSON.parse(op.valueJson) === 'WebDAV 首次离线快录'));

    // Second PUT to the same ops/ directory uses cached ensuredWebdavDirs (0 extra MKCOLs!)
    requestLog.length = 0;
    const second = await client.quickCreateTaskOffline({
      title: 'WebDAV 第二次离线快录',
      nowMs: 1766300005000,
    });
    assert.equal(requestLog.length, 1);
    assert.equal(requestLog[0].method, 'PUT');
    assert.equal(requestLog[0].pathname, `${basePrefix}/spaces/${spaceId}/${second.objectKey}`);
  });
});

describe('resolvePushTargetHost (single-source push fallback when original host is offline)', () => {
  const hosts: PairedHostRecord[] = [
    {
      hostId: 'host-a',
      hostName: '办公室PC',
      hostPubKey: 'pub-a',
      deviceId: 'd1',
      relayUrl: '',
      lastRoutes: [],
      spaceId: 'space-alpha',
      activeRuns: 2,
    },
    {
      hostId: 'host-b',
      hostName: '家里Mac',
      hostPubKey: 'pub-b',
      deviceId: 'd1',
      relayUrl: '',
      lastRoutes: [],
      spaceId: 'space-alpha',
      activeRuns: 0,
    },
    {
      hostId: 'host-other',
      hostName: '独立机',
      hostPubKey: 'pub-o',
      deviceId: 'd2',
      relayUrl: '',
      lastRoutes: [],
      spaceId: 'space-beta',
      activeRuns: 0,
    },
  ];

  it('prefers target.hostId when online', () => {
    const res = resolvePushTargetHost(
      { hostId: 'host-a', spaceId: 'space-alpha', syncKey: 'yunxiao:1', targetType: 'task', targetId: 't1' },
      hosts,
      ['host-a', 'host-b'],
    );
    assert.equal(res.hostId, 'host-a');
    assert.equal(res.fallbackUsed, false);
  });

  it('falls back to online peer in the same spaceId when target.hostId is offline', () => {
    const res = resolvePushTargetHost(
      { hostId: 'host-a', spaceId: 'space-alpha', syncKey: 'yunxiao:1', targetType: 'task', targetId: 't1' },
      hosts,
      ['host-b', 'host-other'],
    );
    assert.equal(res.hostId, 'host-b');
    assert.equal(res.fallbackUsed, true);
  });

  it('infers spaceId from paired host record when push payload omits spaceId', () => {
    const res = resolvePushTargetHost(
      { hostId: 'host-a', targetType: 'task', targetId: 't1' },
      hosts,
      ['host-b'],
    );
    assert.equal(res.hostId, 'host-b');
    assert.equal(res.fallbackUsed, true);
  });

  it('never falls back across different spaces when all same-space peers are offline', () => {
    const res = resolvePushTargetHost(
      { hostId: 'host-a', spaceId: 'space-alpha', targetType: 'task', targetId: 't1' },
      hosts,
      ['host-other'],
    );
    assert.equal(res.hostId, 'host-a');
    assert.equal(res.fallbackUsed, false);
  });
});

describe('RouteCandidate normalization, SpaceRouter explicit offline target check & sync-join URI parsing', () => {
  it('mergePeerRoutes normalizes both RouteCandidate[] and legacy string[] routes preserving LAN > Tailscale > Relay ranking', () => {
    assert.equal(inferRouteKind('http://192.168.10.22:19876'), 'lan');
    assert.equal(inferRouteKind('http://100.88.12.34:19876'), 'tailscale');
    assert.equal(inferRouteKind('http://my-pc.tail99.ts.net:19876'), 'tailscale');
    assert.equal(inferRouteKind('https://relay.example.com/h/pc-1'), 'relay');

    const merged = mergePeerRoutes(
      {
        hostId: 'pc-1',
        routes: [
          'https://relay.example.com/h/pc-1/',
          { kind: 'tailscale', baseUrl: 'http://100.100.1.5:19876/', priority: 2 },
          'http://192.168.1.50:19876/',
          // Duplicate of the LAN URL as structured object should deduplicate cleanly
          { kind: 'lan', baseUrl: 'http://192.168.1.50:19876', priority: 1 },
        ],
      },
      undefined,
      'https://relay.example.com',
    );

    assert.equal(merged.length, 3);
    assert.deepEqual(
      merged.map(r => r.kind),
      ['lan', 'tailscale', 'relay'],
    );
    assert.equal(merged[0].baseUrl, 'http://192.168.1.50:19876');
    assert.equal(merged[1].baseUrl, 'http://100.100.1.5:19876');
    assert.equal(merged[2].baseUrl, 'https://relay.example.com/h/pc-1');

    // SpaceRouter & recommendDispatchHost also rank legacy string[] routes properly (LAN > Tailscale > Relay)
    const legacyPeers: MobileSpacePeer[] = [
      {
        hostId: 'pc-relay',
        hostName: '中继机',
        hostPubKey: 'pub-r',
        online: true,
        activeRuns: 0,
        routes: ['https://relay.example.com/h/pc-relay'],
      },
      {
        hostId: 'pc-ts',
        hostName: 'TS机',
        hostPubKey: 'pub-t',
        online: true,
        activeRuns: 0,
        routes: ['http://100.80.2.3:19876'],
      },
      {
        hostId: 'pc-lan',
        hostName: '局域网机',
        hostPubKey: 'pub-l',
        online: true,
        activeRuns: 0,
        routes: ['http://192.168.1.88:19876'],
      },
    ];
    const rec = recommendDispatchHost(legacyPeers);
    assert.ok(rec);
    assert.equal(rec.hostId, 'pc-lan');

    const router = new SpaceRouter(
      { spaceId: 'sp-routes', groupEpoch: 1, mailboxKind: 'relay', peers: legacyPeers },
      'offline-host',
    );
    const ledger = router.routeAction('mobile.listTasks');
    assert.equal(ledger.hostId, 'pc-lan');
  });

  it('SpaceRouter rejects an explicit offline dispatch target instead of silently rerouting to another host', () => {
    const router = new SpaceRouter(
      {
        spaceId: 'sp-explicit',
        groupEpoch: 1,
        mailboxKind: 'relay',
        peers: [
          {
            hostId: 'pc-online',
            hostName: '在线机',
            hostPubKey: 'p1',
            online: true,
            activeRuns: 0,
            routes: [{ kind: 'lan', baseUrl: 'http://192.168.1.10:19876', priority: 1 }],
          },
          {
            hostId: 'pc-offline',
            hostName: '离线机',
            hostPubKey: 'p2',
            online: false,
            activeRuns: 0,
            routes: [{ kind: 'relay', baseUrl: 'https://relay.example.com/h/pc-offline', priority: 3 }],
          },
        ],
      },
      'pc-online',
    );

    // Explicit offline target -> must NOT silently route to pc-online
    const offDec = router.routeAction('mobile.dispatchTask', { targetHostId: 'pc-offline' });
    assert.equal(offDec.kind, 'dispatch');
    assert.equal(offDec.host, null);
    assert.equal(offDec.hostId, '');
    assert.equal(offDec.reason, 'target_host_offline');

    // Explicit online target -> routes directly to that target
    const onDec = router.routeAction('mobile.dispatchTask', { targetHostId: 'pc-online' });
    assert.equal(onDec.hostId, 'pc-online');
    assert.equal(onDec.routedToOwner, true);
    assert.equal(onDec.reason, 'target_host_online');

    // No explicit target -> auto-recommends least-busy online host
    const autoDec = router.routeAction('mobile.dispatchTask');
    assert.equal(autoDec.hostId, 'pc-online');
    assert.equal(autoDec.reason, 'recommended_least_busy');
  });

  it('parseSyncJoinUriToOfflineConfig parses starhelm://sync-join?d=... into OfflineMailboxConfig cleanly', () => {
    const epochKey = encodeB64Url(randomBytes(32));
    const relayPayload = {
      v: 1,
      spaceId: 'sp_demo_relay_01',
      epoch: 3,
      epochKey,
      mailboxKind: 'relay',
      relayUrl: 'https://www.fengzx.net/starhelm-relay/',
      inviterHostId: 'host_pc_1',
    };
    const relayUri = `starhelm://sync-join?d=${encodeB64Url(utf8ToBytes(JSON.stringify(relayPayload)))}`;
    const parsedRelay = parseSyncJoinUriToOfflineConfig(relayUri, 'mob_dev_001');
    assert.equal(parsedRelay.enabled, true);
    assert.equal(parsedRelay.spaceId, 'sp_demo_relay_01');
    assert.equal(parsedRelay.epoch, 3);
    assert.equal(parsedRelay.mailboxKind, 'relay');
    assert.equal(parsedRelay.baseUrl, 'https://www.fengzx.net/starhelm-relay');
    assert.equal(parsedRelay.epochKeyB64, epochKey);
    assert.equal(parsedRelay.mobileDeviceId, 'mob_dev_001');

    const webdavPayload = {
      v: 1,
      spaceId: 'sp_demo_dav_02',
      epoch: 2,
      epochKey,
      mailboxKind: 'webdav',
      webdavUrl: 'https://dav.example.com/starhelm-sync/',
      webdavUsername: 'alice',
      webdavPassword: 'secret-password',
    };
    const davUri = `starhelm://sync-join?d=${encodeURIComponent(
      encodeB64Url(utf8ToBytes(JSON.stringify(webdavPayload))),
    )}`;
    const parsedDav = parseSyncJoinUriToOfflineConfig(davUri, 'mob_dev_002');
    assert.equal(parsedDav.enabled, true);
    assert.equal(parsedDav.mailboxKind, 'webdav');
    assert.equal(parsedDav.baseUrl, 'https://dav.example.com/starhelm-sync');
    assert.equal(parsedDav.webdavUsername, 'alice');
    assert.equal(parsedDav.webdavPassword, 'secret-password');

    // Rejects malformed / incomplete inputs cleanly
    assert.throws(() => parseSyncJoinUriToOfflineConfig('', 'mob_dev_001'));
    assert.throws(() => parseSyncJoinUriToOfflineConfig('starhelm://sync-join?x=1', 'mob_dev_001'));
    assert.throws(() =>
      parseSyncJoinUriToOfflineConfig(
        `starhelm://sync-join?d=${encodeB64Url(utf8ToBytes(JSON.stringify({ spaceId: 'sp1' })))}`,
        'mob_dev_001',
      ),
    );
  });
});

describe('priorityLabel & priorityToneKey (0..5 full range consistency)', () => {
  it('maps every numeric priority 0..5 and edge values consistently across label and tone', () => {
    const cases: Array<[number | undefined, string, string]> = [
      [5, '高', 'err'],
      [4, '高', 'err'],
      [3, '中', 'warn'],
      [2, '中', 'warn'],
      [1, '低', 'accent'],
      [0, '无', 'muted'],
      [-1, '无', 'muted'],
      [6, '高', 'err'],
      [undefined, '无', 'muted'],
      [Number.NaN, '无', 'muted'],
    ];
    for (const [input, expectedLabel, expectedTone] of cases) {
      assert.equal(priorityLabel(input), expectedLabel, `priorityLabel(${String(input)})`);
      assert.equal(priorityToneKey(input), expectedTone, `priorityToneKey(${String(input)})`);
    }
  });
});

describe('Sync-Online vs Connect-Reachable host classification (connectEnabled)', () => {
  it('marks sync-online host with connectEnabled=false as syncOnlyOnline and blocks switching while another Connect host is active', () => {
    const hostA: PairedHostRecord = {
      hostId: 'pc-a',
      hostName: 'DESKTOP-34RI8QB',
      hostPubKey: 'pub-a',
      deviceId: 'dev-1',
      relayUrl: 'https://relay.example.com',
      lastRoutes: [],
      spaceId: 'sp-live',
      online: true,
      connectEnabled: true,
    };
    const hostB: PairedHostRecord = {
      hostId: 'pc-b',
      hostName: 'OFFICE-PC',
      hostPubKey: 'pub-b',
      deviceId: 'dev-1',
      relayUrl: 'https://relay.example.com',
      lastRoutes: [],
      spaceId: 'sp-live',
      online: true,
      connectEnabled: false,
    };
    const peerB: SyncSpaceMemberInfo = {
      hostId: 'pc-b',
      hostName: 'OFFICE-PC',
      hostPubKey: 'pub-b',
      online: true,
      connectEnabled: false,
      activeRuns: 0,
      routes: [],
    };

    // Active host A connected -> reachable & never blocked
    const stA = resolveHostConnectStatus({
      host: hostA,
      peer: null,
      isActive: true,
      connState: 'connected',
    });
    assert.equal(stA.syncOnline, true);
    assert.equal(stA.connectReachable, true);
    assert.equal(stA.syncOnlyOnline, false);
    assert.equal(stA.shouldBlockSwitch, false);

    // Sync-only peer B while A is connected -> NOT green Connect-reachable, blocks switching
    const stBWhileConnected = resolveHostConnectStatus({
      host: hostB,
      peer: peerB,
      isActive: false,
      connState: 'connected',
    });
    assert.equal(stBWhileConnected.syncOnline, true);
    assert.equal(stBWhileConnected.connectEnabled, false);
    assert.equal(stBWhileConnected.connectReachable, false);
    assert.equal(stBWhileConnected.syncOnlyOnline, true);
    assert.equal(stBWhileConnected.shouldBlockSwitch, true);

    // Sync-only peer B when active host A is offline -> still syncOnlyOnline, does not block inspecting cache
    const stBWhileOffline = resolveHostConnectStatus({
      host: hostB,
      peer: peerB,
      isActive: false,
      connState: 'offline',
    });
    assert.equal(stBWhileOffline.syncOnlyOnline, true);
    assert.equal(stBWhileOffline.connectReachable, false);
    assert.equal(stBWhileOffline.shouldBlockSwitch, false);
  });

  it('preserves backwards-compatible Connect-reachable behavior when connectEnabled is undefined (older desktops)', () => {
    const legacyHost: PairedHostRecord = {
      hostId: 'pc-legacy',
      hostName: 'OLD-PC',
      hostPubKey: 'pub-legacy',
      deviceId: 'dev-1',
      relayUrl: 'https://relay.example.com',
      lastRoutes: [],
      spaceId: 'sp-live',
      online: true,
    };
    const legacyPeer: MobileSpacePeer = {
      hostId: 'pc-legacy',
      hostName: 'OLD-PC',
      hostPubKey: 'pub-legacy',
      online: true,
      activeRuns: 1,
      routes: [],
    };

    const st = resolveHostConnectStatus({
      host: legacyHost,
      peer: legacyPeer,
      isActive: false,
      connState: 'connected',
    });
    assert.equal(st.syncOnline, true);
    assert.equal(st.connectEnabled, undefined);
    assert.equal(st.connectReachable, true);
    assert.equal(st.syncOnlyOnline, false);
    assert.equal(st.shouldBlockSwitch, false);
  });

  it('enrichHostsConnectEnabled copies peer connectEnabled onto reconciled hosts and clears stale false values', () => {
    const hosts: PairedHostRecord[] = [
      {
        hostId: 'pc-a',
        hostName: 'PC-A',
        hostPubKey: 'pub-a',
        deviceId: 'dev-1',
        relayUrl: '',
        lastRoutes: [],
        spaceId: 'sp-1',
        online: true,
        connectEnabled: false, // stale
      },
      {
        hostId: 'pc-b',
        hostName: 'PC-B',
        hostPubKey: 'pub-b',
        deviceId: 'dev-1',
        relayUrl: '',
        lastRoutes: [],
        spaceId: 'sp-1',
        online: true,
      },
      {
        hostId: 'pc-legacy',
        hostName: 'PC-Legacy',
        hostPubKey: 'pub-l',
        deviceId: 'dev-1',
        relayUrl: '',
        lastRoutes: [],
        spaceId: 'sp-1',
        online: true,
        connectEnabled: false, // stale from earlier state
      },
    ];
    const space: MobileSyncSpaceInfo = {
      spaceId: 'sp-1',
      groupEpoch: 2,
      mailboxKind: 'relay',
      peers: [
        { hostId: 'pc-a', hostName: 'PC-A', hostPubKey: 'pub-a', online: true, connectEnabled: true, activeRuns: 0, routes: [] },
        { hostId: 'pc-b', hostName: 'PC-B', hostPubKey: 'pub-b', online: true, connectEnabled: false, activeRuns: 0, routes: [] },
        { hostId: 'pc-legacy', hostName: 'PC-Legacy', hostPubKey: 'pub-l', online: true, activeRuns: 0, routes: [] },
      ],
    };

    const enriched = enrichHostsConnectEnabled(hosts, space, 'pc-a');
    assert.equal(enriched.find(h => h.hostId === 'pc-a')?.connectEnabled, true);
    assert.equal(enriched.find(h => h.hostId === 'pc-b')?.connectEnabled, false);
    assert.equal(enriched.find(h => h.hostId === 'pc-legacy')?.connectEnabled, undefined);
  });

  it('treats peerRelayOnly host (connectEnabled=true, mobileConnectEnabled=false) as syncOnlyOnline and propagates mobileConnectEnabled', () => {
    const parsedPeerRelayOnly = parseSyncPeerProfile(
      {
        hostId: 'pc-peer-relay',
        hostName: 'OFFICE-RELAY-ONLY',
        hostPubKey: 'pub-pr',
        online: true,
        connectEnabled: true,
        mobileConnectEnabled: false,
        activeRuns: 0,
        connectRoutes: ['https://relay.example.com/h/pc-peer-relay'],
      },
      'pc-peer-relay',
    );
    assert.ok(parsedPeerRelayOnly);
    assert.equal(parsedPeerRelayOnly.connectEnabled, true);
    assert.equal(parsedPeerRelayOnly.mobileConnectEnabled, false);

    const parsedFullConnect = parseSyncPeerProfile(
      {
        hostId: 'pc-full',
        hostName: 'HOME-FULL',
        hostPubKey: 'pub-full',
        online: true,
        connectEnabled: true,
        mobileConnectEnabled: true,
        activeRuns: 0,
      },
      'pc-full',
    );
    assert.ok(parsedFullConnect);
    assert.equal(parsedFullConnect.mobileConnectEnabled, true);

    const hostPeerRelayOnly: PairedHostRecord = {
      hostId: 'pc-peer-relay',
      hostName: 'OFFICE-RELAY-ONLY',
      hostPubKey: 'pub-pr',
      deviceId: 'dev-1',
      relayUrl: 'https://relay.example.com',
      lastRoutes: [],
      spaceId: 'sp-live',
      online: true,
      connectEnabled: true,
      mobileConnectEnabled: false,
    };

    // With peer profile present
    const stConnected = resolveHostConnectStatus({
      host: hostPeerRelayOnly,
      peer: parsedPeerRelayOnly,
      isActive: false,
      connState: 'connected',
    });
    assert.equal(stConnected.syncOnline, true);
    assert.equal(stConnected.connectEnabled, true);
    assert.equal(stConnected.mobileConnectEnabled, false);
    assert.equal(stConnected.connectReachable, false);
    assert.equal(stConnected.syncOnlyOnline, true);
    assert.equal(stConnected.shouldBlockSwitch, true);

    // Without peer profile (falls back to host.mobileConnectEnabled before host.connectEnabled)
    const stFromHostOnly = resolveHostConnectStatus({
      host: hostPeerRelayOnly,
      peer: null,
      isActive: false,
      connState: 'connected',
    });
    assert.equal(stFromHostOnly.mobileConnectEnabled, false);
    assert.equal(stFromHostOnly.syncOnlyOnline, true);
    assert.equal(stFromHostOnly.connectReachable, false);
    assert.equal(stFromHostOnly.shouldBlockSwitch, true);

    // enrichHostsConnectEnabled copies mobileConnectEnabled and clears stale false when absent
    const hosts: PairedHostRecord[] = [
      {
        hostId: 'pc-peer-relay',
        hostName: 'OFFICE-RELAY-ONLY',
        hostPubKey: 'pub-pr',
        deviceId: 'dev-1',
        relayUrl: '',
        lastRoutes: [],
        spaceId: 'sp-live',
        online: true,
      },
      {
        hostId: 'pc-legacy',
        hostName: 'OLD-PC',
        hostPubKey: 'pub-old',
        deviceId: 'dev-1',
        relayUrl: '',
        lastRoutes: [],
        spaceId: 'sp-live',
        online: true,
        mobileConnectEnabled: false, // stale
      },
    ];
    const space: MobileSyncSpaceInfo = {
      spaceId: 'sp-live',
      groupEpoch: 2,
      mailboxKind: 'relay',
      peers: [
        parsedPeerRelayOnly,
        {
          hostId: 'pc-legacy',
          hostName: 'OLD-PC',
          hostPubKey: 'pub-old',
          online: true,
          connectEnabled: true,
          activeRuns: 0,
          routes: [],
        },
      ],
    };
    const enriched = enrichHostsConnectEnabled(hosts, space, 'pc-full');
    assert.equal(enriched.find(h => h.hostId === 'pc-peer-relay')?.connectEnabled, true);
    assert.equal(enriched.find(h => h.hostId === 'pc-peer-relay')?.mobileConnectEnabled, false);
    assert.equal(enriched.find(h => h.hostId === 'pc-legacy')?.connectEnabled, true);
    assert.equal(enriched.find(h => h.hostId === 'pc-legacy')?.mobileConnectEnabled, undefined);
  });
});
