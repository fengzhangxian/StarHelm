import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import { ed25519 } from '@noble/curves/ed25519';
import {
  counterNonce,
  decodeB64Url,
  decryptAesGcm,
  deriveSessionKeys,
  DIR_CLIENT_TO_SERVER,
  DIR_SERVER_TO_CLIENT,
  encodeB64Url,
  encryptAesGcm,
  generateX25519Keypair,
  handshakeTranscriptHash,
  randomBytes,
  utf8ToBytes,
  bytesToUtf8,
  x25519SharedSecret,
} from '../src/crypto/e2ee.ts';
import { ConnectClient } from '../src/transport/client.ts';
import {
  OfflineMailboxClient,
  DEFAULT_MAILBOX_METADATA_TIMEOUT_MS,
  DEFAULT_MAILBOX_DOWNLOAD_TIMEOUT_MS,
} from '../src/transport/mailboxSync.ts';
import { drainPendingOutbox, type OutboxRpcClient } from '../src/transport/spaceRouter.ts';
import type {
  ConnectionSnapshot,
  OfflineMailboxConfig,
  PairedHostRecord,
  PendingOutboxItem,
} from '../src/types.ts';

// ---------------------------------------------------------------------------
// 1. P0 #7 — Per-Entity Ordering Barrier, Follow-Up Protection & Single-Flight Lock
// ---------------------------------------------------------------------------

describe('Wave-19 P0 #7: drainPendingOutbox ordering barrier, follow-up protection & process-wide lock', () => {
  it('blocks all follow-up mutations for an entity when createTask transiently fails, without deleting them, while unrelated tasks still drain', async () => {
    const syncKey = 'local:mob_req_create_1';
    let items: PendingOutboxItem[] = [
      {
        id: 'ob-1',
        clientRequestId: 'req_create_1',
        action: 'mobile.createTask',
        syncKey,
        payload: { title: '离线任务 A' },
        spaceId: 'sp-order-1',
        createdAt: 1000,
      },
      {
        id: 'ob-2',
        clientRequestId: 'req_edit_1',
        action: 'mobile.editTask',
        syncKey,
        payload: { taskId: syncKey, title: '离线任务 A-改' },
        spaceId: 'sp-order-1',
        createdAt: 1001,
      },
      {
        id: 'ob-3',
        clientRequestId: 'req_comment_1',
        action: 'mobile.addComment',
        syncKey,
        payload: { taskId: syncKey, content: '补充说明' },
        spaceId: 'sp-order-1',
        createdAt: 1002,
      },
      {
        id: 'ob-4',
        clientRequestId: 'req_close_1',
        action: 'mobile.closeTask',
        syncKey,
        payload: { taskId: syncKey },
        spaceId: 'sp-order-1',
        createdAt: 1003,
      },
      {
        id: 'ob-5',
        clientRequestId: 'req_other_task',
        action: 'mobile.addComment',
        syncKey: 'sk-other-task',
        payload: { taskId: 'task-other', content: '其他任务备注' },
        spaceId: 'sp-order-1',
        createdAt: 1004,
      },
    ];

    let failCreate = true;
    const calls: Array<{ action: string; clientRequestId?: string; taskId?: unknown }> = [];
    const client: OutboxRpcClient = {
      async call<T>(action: string, payload: Record<string, unknown> = {}, opts?: { clientRequestId?: string }) {
        calls.push({ action, clientRequestId: opts?.clientRequestId, taskId: payload.taskId });
        if (action === 'mobile.createTask' && failCreate) {
          throw new Error('503 temporary network timeout');
        }
        if (action === 'mobile.createTask') {
          return { task: { id: 'srv-task-1', syncKey } } as T;
        }
        return { ok: true } as T;
      },
    };

    const pass1 = await drainPendingOutbox(client, {
      load: async () => [...items],
      remove: async id => {
        items = items.filter(x => x.clientRequestId !== id && x.id !== id);
      },
      spaceId: 'sp-order-1',
    });

    // Only createTask (failed) and the unrelated task (succeeded) should have been called!
    assert.deepEqual(
      calls.map(c => c.clientRequestId),
      ['req_create_1', 'req_other_task'],
    );
    assert.equal(pass1.drained, 1);
    assert.equal(pass1.failed, 4); // 1 failed createTask + 3 skipped follow-ups
    assert.equal(pass1.remaining, 4);
    assert.deepEqual(
      items.map(i => i.clientRequestId),
      ['req_create_1', 'req_edit_1', 'req_comment_1', 'req_close_1'],
    );

    // Pass 2: createTask succeeds -> all follow-ups replay in causal order with mapped server taskId!
    failCreate = false;
    calls.length = 0;
    const pass2 = await drainPendingOutbox(client, {
      load: async () => [...items],
      remove: async id => {
        items = items.filter(x => x.clientRequestId !== id && x.id !== id);
      },
      spaceId: 'sp-order-1',
    });

    assert.equal(pass2.drained, 4);
    assert.equal(pass2.failed, 0);
    assert.equal(pass2.remaining, 0);
    assert.deepEqual(
      calls.map(c => c.action),
      ['mobile.createTask', 'mobile.editTask', 'mobile.addComment', 'mobile.closeTask'],
    );
    assert.equal(calls[1].taskId, 'srv-task-1');
    assert.equal(calls[2].taskId, 'srv-task-1');
    assert.equal(calls[3].taskId, 'srv-task-1');
  });

  it('blocks editTask #2 in the same pass when editTask #1 transiently fails for the same entity', async () => {
    let items: PendingOutboxItem[] = [
      {
        id: 'e-1',
        clientRequestId: 'edit-1',
        action: 'mobile.editTask',
        payload: { taskId: 'task-42', title: 'v1' },
        spaceId: 'sp-order-2',
        createdAt: 1000,
      },
      {
        id: 'e-2',
        clientRequestId: 'edit-2',
        action: 'mobile.editTask',
        payload: { taskId: 'task-42', title: 'v2' },
        spaceId: 'sp-order-2',
        createdAt: 1001,
      },
      {
        id: 'e-3',
        clientRequestId: 'edit-other',
        action: 'mobile.editTask',
        payload: { taskId: 'task-99', title: 'other' },
        spaceId: 'sp-order-2',
        createdAt: 1002,
      },
    ];

    let failFirstEdit = true;
    const calledIds: string[] = [];
    const client: OutboxRpcClient = {
      async call<T>(_action: string, _payload: Record<string, unknown> = {}, opts?: { clientRequestId?: string }) {
        calledIds.push(String(opts?.clientRequestId || ''));
        if (opts?.clientRequestId === 'edit-1' && failFirstEdit) {
          throw new Error('ECONNRESET');
        }
        return { ok: true } as T;
      },
    };

    const r1 = await drainPendingOutbox(client, {
      load: async () => [...items],
      remove: async id => {
        items = items.filter(x => x.clientRequestId !== id && x.id !== id);
      },
      spaceId: 'sp-order-2',
    });

    assert.deepEqual(calledIds, ['edit-1', 'edit-other']);
    assert.equal(r1.drained, 1);
    assert.equal(r1.failed, 2);
    assert.equal(r1.remaining, 2);

    // Pass 2 replays edit-1 then edit-2 in order
    failFirstEdit = false;
    calledIds.length = 0;
    const r2 = await drainPendingOutbox(client, {
      load: async () => [...items],
      remove: async id => {
        items = items.filter(x => x.clientRequestId !== id && x.id !== id);
      },
      spaceId: 'sp-order-2',
    });
    assert.deepEqual(calledIds, ['edit-1', 'edit-2']);
    assert.equal(r2.drained, 2);
    assert.equal(r2.remaining, 0);
  });

  it('never permanently deletes offline local:mob_* follow-up mutations on "not found", while dropping unrecoverable non-offline "not found"', async () => {
    const oldCreatedAt = Date.now() - 2 * 60 * 60 * 1000; // 2 hours old (offline flight scenario)
    let items: PendingOutboxItem[] = [
      {
        id: 'f-1',
        clientRequestId: 'mob-edit',
        action: 'mobile.editTask',
        syncKey: 'local:mob_offline_a',
        payload: { taskId: 'local:mob_offline_a', title: 'edited' },
        spaceId: 'sp-notfound',
        createdAt: oldCreatedAt,
      },
      {
        id: 'f-2',
        clientRequestId: 'mob-comment',
        action: 'mobile.addComment',
        payload: { taskId: 'local:mob_offline_b', content: 'hi' },
        spaceId: 'sp-notfound',
        createdAt: oldCreatedAt + 1,
      },
      {
        id: 'f-3',
        clientRequestId: 'mob-close',
        action: 'mobile.closeTask',
        syncKey: 'local:mob_offline_c',
        payload: { taskId: 'local:mob_offline_c' },
        spaceId: 'sp-notfound',
        createdAt: oldCreatedAt + 2,
      },
      {
        id: 'f-4',
        clientRequestId: 'mob-postpone',
        action: 'mobile.postponeTasks',
        payload: { taskIds: ['local:mob_offline_d'], days: 1 },
        spaceId: 'sp-notfound',
        createdAt: oldCreatedAt + 3,
      },
      {
        id: 'f-5',
        clientRequestId: 'mob-shelve',
        action: 'mobile.shelveTask',
        payload: { taskId: 'local:mob_offline_e' },
        spaceId: 'sp-notfound',
        createdAt: oldCreatedAt + 4,
      },
      {
        id: 'f-6',
        clientRequestId: 'mob-archive',
        action: 'mobile.archiveTask',
        payload: { taskId: 'local:mob_offline_f' },
        spaceId: 'sp-notfound',
        createdAt: oldCreatedAt + 5,
      },
      {
        id: 'f-7',
        clientRequestId: 'server-deleted-close',
        action: 'mobile.closeTask',
        payload: { taskId: 'tsk_deleted_on_desktop' },
        spaceId: 'sp-notfound',
        createdAt: oldCreatedAt + 6,
      },
    ];

    const client: OutboxRpcClient = {
      async call() {
        throw new Error('任务不存在 / task not found');
      },
    };

    const res = await drainPendingOutbox(client, {
      load: async () => [...items],
      remove: async id => {
        items = items.filter(x => x.clientRequestId !== id && x.id !== id);
      },
      spaceId: 'sp-notfound',
    });

    assert.equal(res.drained, 0);
    assert.equal(res.failed, 6);
    assert.equal(res.remaining, 6);
    assert.deepEqual(
      items.map(i => i.clientRequestId),
      ['mob-edit', 'mob-comment', 'mob-close', 'mob-postpone', 'mob-shelve', 'mob-archive'],
    );
  });

  it('enforces process-wide single-flight drain lock across two distinct client instances sharing the same spaceId', async () => {
    let items: PendingOutboxItem[] = [
      {
        id: 'sf-1',
        clientRequestId: 'req-sf-1',
        action: 'mobile.addComment',
        payload: { taskId: 't-1', content: 'once only' },
        spaceId: 'sp-single-flight',
        createdAt: 1000,
      },
    ];

    let releaseFirstCall!: () => void;
    const firstCallGate = new Promise<void>(resolve => {
      releaseFirstCall = resolve;
    });

    let clientACalls = 0;
    let clientBCalls = 0;

    const clientA: OutboxRpcClient = {
      async call<T>() {
        clientACalls++;
        await firstCallGate;
        return { ok: true } as T;
      },
    };
    const clientB: OutboxRpcClient = {
      async call<T>() {
        clientBCalls++;
        return { ok: true } as T;
      },
    };

    let loadCalls = 0;
    const opts = {
      load: async () => {
        loadCalls++;
        return [...items];
      },
      remove: async (id: string) => {
        items = items.filter(x => x.clientRequestId !== id && x.id !== id);
      },
      spaceId: 'sp-single-flight',
    };

    const p1 = drainPendingOutbox(clientA, opts);
    const p2 = drainPendingOutbox(clientB, opts);

    releaseFirstCall();
    const [r1, r2] = await Promise.all([p1, p2]);
    assert.equal(clientACalls, 1);
    assert.equal(clientBCalls, 0);
    // load() called twice inside single job (initial snapshot + remaining count), NEVER doubled by clientB
    assert.equal(loadCalls, 2);
    assert.deepEqual(r1, r2);
    assert.equal(r1.drained, 1);
    assert.equal(r1.remaining, 0);
  });
});

// ---------------------------------------------------------------------------
// 2. P0 #8 — Zombie WebSockets & Foreground Resume Race
// ---------------------------------------------------------------------------

describe('Wave-19 P0 #8: ConnectClient zombie WS elimination & foreground resume', () => {
  function makeHandshakeMock(opts: {
    hostId: string;
    hostPriv: Uint8Array;
    hostPub: Uint8Array;
    devPub: Uint8Array;
    expiresInMs?: () => number;
    onSessionCreated?: (info: { sessionId: string; c2sKey: Uint8Array; s2cKey: Uint8Array }) => void;
  }) {
    let handshakeCount = 0;
    const mockFetch: typeof fetch = async (input, init) => {
      const url = String(input);
      if (url.endsWith(`/v1/hosts/${opts.hostId}/routes`)) {
        return new Response(
          JSON.stringify({
            online: true,
            routes: [{ kind: 'lan', baseUrl: `http://127.0.0.1:9999`, priority: 1 }],
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        );
      }
      if (url.endsWith('/health')) {
        return new Response(JSON.stringify({ ok: true }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        });
      }
      if (url.endsWith('/api/handshake')) {
        handshakeCount++;
        const req = JSON.parse(String(init?.body || '{}')) as {
          clientXPub: string;
          tsMs: number;
          nonce: string;
        };
        const hostX = generateX25519Keypair();
        const clientXPub = decodeB64Url(req.clientXPub);
        const th = handshakeTranscriptHash(
          opts.hostId,
          opts.hostPub,
          opts.devPub,
          clientXPub,
          hostX.pub,
          req.tsMs,
          req.nonce,
        );
        const hostSignature = encodeB64Url(ed25519.sign(th, opts.hostPriv));
        const sessionId = `sess-${handshakeCount}`;
        const shared = x25519SharedSecret(hostX.priv, clientXPub);
        const keys = deriveSessionKeys(shared, th);
        opts.onSessionCreated?.({ sessionId, c2sKey: keys.c2sKey, s2cKey: keys.s2cKey });
        const ttl = opts.expiresInMs ? opts.expiresInMs() : 3600_000;
        return new Response(
          JSON.stringify({
            sessionId,
            token: `tok-${handshakeCount}`,
            hostXPub: encodeB64Url(hostX.pub),
            hostSignature,
            expiresAtMs: Date.now() + ttl,
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        );
      }
      return new Response('not found', { status: 404 });
    };
    return { mockFetch, getHandshakeCount: () => handshakeCount };
  }

  it('sendWS throwing on dead socket triggers forced reconnect instead of uncaught throw in sendProbePing / onForegroundResume', async () => {
    const devPriv = ed25519.utils.randomPrivateKey();
    const devPub = ed25519.getPublicKey(devPriv);
    const hostPriv = ed25519.utils.randomPrivateKey();
    const hostPub = ed25519.getPublicKey(hostPriv);
    const hostId = 'host-dead-ws';

    class ThrowingFirstWS {
      static instances: ThrowingFirstWS[] = [];
      readyState = 0;
      closed = false;
      onopen: (() => void) | null = null;
      onmessage: ((ev: { data: string }) => void) | null = null;
      onclose: (() => void) | null = null;
      onerror: (() => void) | null = null;
      throwOnSend: boolean;

      constructor(_url: string) {
        this.throwOnSend = ThrowingFirstWS.instances.length === 0;
        ThrowingFirstWS.instances.push(this);
        setTimeout(() => {
          if (this.readyState === 0) {
            this.readyState = 1;
            this.onopen?.();
          }
        }, 5);
      }

      send(_data: string) {
        if (this.throwOnSend) {
          throw new Error('InvalidStateError: socket already dead');
        }
      }

      close() {
        if (this.readyState === 3) return;
        this.readyState = 3;
        this.closed = true;
        this.onclose?.();
      }
    }

    const { mockFetch, getHandshakeCount } = makeHandshakeMock({
      hostId,
      hostPriv,
      hostPub,
      devPub,
    });

    const host: PairedHostRecord = {
      hostId,
      hostName: 'Test-PC',
      hostPubKey: encodeB64Url(hostPub),
      deviceId: 'dev-1',
      relayUrl: 'https://relay.example.test',
      lastRoutes: [{ kind: 'lan', baseUrl: 'http://127.0.0.1:9999', priority: 1 }],
    };

    const client = new ConnectClient({
      host,
      devicePub: devPub,
      devicePriv: devPriv,
      devicePubB64: encodeB64Url(devPub),
      fetchImpl: mockFetch,
      wsCtor: ThrowingFirstWS as unknown as typeof WebSocket,
    });

    const sess1 = await client.connect();
    assert.equal(sess1.sessionId, 'sess-1');
    await new Promise(r => setTimeout(r, 20));
    assert.equal(ThrowingFirstWS.instances.length, 1);
    assert.equal(ThrowingFirstWS.instances[0].readyState, 1);

    // Foreground resume probes the dead WS -> ws.send throws -> caught, dead WS closed, forced reconnect succeeds!
    const live = await client.onForegroundResume();
    assert.equal(live, true);
    assert.equal(ThrowingFirstWS.instances[0].closed, true);
    assert.equal(getHandshakeCount(), 2);
    assert.equal(ThrowingFirstWS.instances.length, 2);
    assert.equal(client.getStatus().state, 'connected');

    client.stop();
  });

  it('onForegroundResume resolves true immediately when live probe pong arrives and forces reconnect when session is expiring', async () => {
    const devPriv = ed25519.utils.randomPrivateKey();
    const devPub = ed25519.getPublicKey(devPriv);
    const hostPriv = ed25519.utils.randomPrivateKey();
    const hostPub = ed25519.getPublicKey(hostPriv);
    const hostId = 'host-pong-ws';

    const sessions = new Map<string, { c2sKey: Uint8Array; s2cKey: Uint8Array; s2cSeq: number }>();

    class PongRespondingWS {
      static instances: PongRespondingWS[] = [];
      readyState = 0;
      onopen: (() => void) | null = null;
      onmessage: ((ev: { data: string }) => void) | null = null;
      onclose: (() => void) | null = null;
      onerror: (() => void) | null = null;
      sessionId: string;

      constructor(url: string) {
        const m = /[?&]sid=([^&]+)/.exec(url);
        this.sessionId = m ? decodeURIComponent(m[1]) : '';
        PongRespondingWS.instances.push(this);
        setTimeout(() => {
          if (this.readyState === 0) {
            this.readyState = 1;
            this.onopen?.();
          }
        }, 5);
      }

      send(data: string) {
        const sess = sessions.get(this.sessionId);
        if (!sess) return;
        const frame = JSON.parse(data) as { seq: number; ciphertext: string };
        const pt = decryptAesGcm(
          sess.c2sKey,
          counterNonce(DIR_CLIENT_TO_SERVER, frame.seq),
          decodeB64Url(frame.ciphertext),
          utf8ToBytes(this.sessionId),
        );
        const ev = JSON.parse(bytesToUtf8(pt)) as { type: string };
        if (ev.type === 'ping') {
          sess.s2cSeq++;
          const pongCt = encryptAesGcm(
            sess.s2cKey,
            counterNonce(DIR_SERVER_TO_CLIENT, sess.s2cSeq),
            utf8ToBytes(JSON.stringify({ seq: 0, type: 'pong', tsMs: Date.now() })),
            utf8ToBytes(this.sessionId),
          );
          setTimeout(() => {
            this.onmessage?.({ data: JSON.stringify({ seq: sess.s2cSeq, ciphertext: encodeB64Url(pongCt) }) });
          }, 5);
        }
      }

      close() {
        if (this.readyState === 3) return;
        this.readyState = 3;
        this.onclose?.();
      }
    }

    let nextTtlMs = 3600_000;
    const { mockFetch, getHandshakeCount } = makeHandshakeMock({
      hostId,
      hostPriv,
      hostPub,
      devPub,
      expiresInMs: () => nextTtlMs,
      onSessionCreated: info => {
        sessions.set(info.sessionId, { c2sKey: info.c2sKey, s2cKey: info.s2cKey, s2cSeq: 0 });
      },
    });

    const host: PairedHostRecord = {
      hostId,
      hostName: 'Test-PC',
      hostPubKey: encodeB64Url(hostPub),
      deviceId: 'dev-1',
      relayUrl: 'https://relay.example.test',
      lastRoutes: [{ kind: 'lan', baseUrl: 'http://127.0.0.1:9999', priority: 1 }],
    };

    const client = new ConnectClient({
      host,
      devicePub: devPub,
      devicePriv: devPriv,
      devicePubB64: encodeB64Url(devPub),
      fetchImpl: mockFetch,
      wsCtor: PongRespondingWS as unknown as typeof WebSocket,
    });

    // 1) Normal healthy session -> probe ping gets pong -> resolves true without reconnecting
    await client.connect();
    await new Promise(r => setTimeout(r, 20));
    const okLive = await client.onForegroundResume();
    assert.equal(okLive, true);
    assert.equal(getHandshakeCount(), 1);

    // 2) Expiring session (< 15s left) -> forces reconnect even though WS readyState === 1
    nextTtlMs = 5_000; // within 15_000ms expiry margin
    await client.connect({ force: true });
    await new Promise(r => setTimeout(r, 20));
    assert.equal(getHandshakeCount(), 2);

    nextTtlMs = 3600_000;
    const okRefreshed = await client.onForegroundResume();
    assert.equal(okRefreshed, true);
    assert.equal(getHandshakeCount(), 3);

    client.stop();
  });

  it('openWebSocket openTimeout aborts stalled CONNECTING socket and transitions offline to schedule reconnect', async () => {
    const devPriv = ed25519.utils.randomPrivateKey();
    const devPub = ed25519.getPublicKey(devPriv);
    const hostPriv = ed25519.utils.randomPrivateKey();
    const hostPub = ed25519.getPublicKey(hostPriv);
    const hostId = 'host-stalled-ws';

    class NeverOpenWS {
      static instances: NeverOpenWS[] = [];
      readyState = 0; // stuck CONNECTING forever
      closed = false;
      onopen: (() => void) | null = null;
      onmessage: ((ev: { data: string }) => void) | null = null;
      onclose: (() => void) | null = null;
      onerror: (() => void) | null = null;

      constructor(_url: string) {
        NeverOpenWS.instances.push(this);
      }

      send(_data: string) {}
      close() {
        this.closed = true;
        this.readyState = 3;
      }
    }

    const { mockFetch } = makeHandshakeMock({ hostId, hostPriv, hostPub, devPub });
    const statuses: ConnectionSnapshot[] = [];
    const client = new ConnectClient({
      host: {
        hostId,
        hostName: 'Stall-PC',
        hostPubKey: encodeB64Url(hostPub),
        deviceId: 'dev-1',
        relayUrl: 'https://relay.example.test',
        lastRoutes: [{ kind: 'lan', baseUrl: 'http://127.0.0.1:9999', priority: 1 }],
      },
      devicePub: devPub,
      devicePriv: devPriv,
      devicePubB64: encodeB64Url(devPub),
      fetchImpl: mockFetch,
      wsCtor: NeverOpenWS as unknown as typeof WebSocket,
      wsOpenTimeoutMs: 40,
      onStatusChange: s => statuses.push(s),
    });

    await client.connect();
    assert.equal(NeverOpenWS.instances.length, 1);
    assert.equal(NeverOpenWS.instances[0].readyState, 0);

    await new Promise(r => setTimeout(r, 80));
    assert.equal(NeverOpenWS.instances[0].closed, true);
    assert.equal(client.getStatus().state, 'offline');
    assert.ok(statuses.some(s => s.state === 'offline'));

    client.stop();
  });
});

// ---------------------------------------------------------------------------
// 3. P1 #9 — OfflineMailboxClient AbortController Timeouts on All 5 fetch() Paths
// ---------------------------------------------------------------------------

describe('Wave-19 P1 #9: OfflineMailboxClient AbortController fetch timeouts', () => {
  function makeConfig(mailboxKind: 'relay' | 'webdav'): OfflineMailboxConfig {
    return {
      enabled: true,
      spaceId: 'sp123456789012345678',
      epoch: 1,
      mailboxKind,
      baseUrl: mailboxKind === 'relay' ? 'https://relay.example.test' : 'https://dav.example.test/dav',
      epochKeyB64: encodeB64Url(randomBytes(32)),
      mobileDeviceId: 'mob-dev-timeout-1',
      ...(mailboxKind === 'webdav' ? { webdavUsername: 'u', webdavPassword: 'p' } : {}),
    };
  }

  function makeHangingFetch(observed: Array<{ url: string; method: string; signal?: AbortSignal | null }>): typeof fetch {
    return (input, init) => {
      const sig = init?.signal ?? null;
      observed.push({
        url: String(input),
        method: String(init?.method || 'GET'),
        signal: sig,
      });
      return new Promise<Response>((_resolve, reject) => {
        if (sig) {
          sig.addEventListener(
            'abort',
            () => {
              reject(new Error('aborted by AbortController'));
            },
            { once: true },
          );
        }
      });
    };
  }

  it('exposes 15s metadata and 25s download default timeouts', () => {
    assert.equal(DEFAULT_MAILBOX_METADATA_TIMEOUT_MS, 15_000);
    assert.equal(DEFAULT_MAILBOX_DOWNLOAD_TIMEOUT_MS, 25_000);
  });

  it('aborts hanging relay fetch calls (listObjects, getObject, putMobileObject) via AbortController', async () => {
    const devPriv = ed25519.utils.randomPrivateKey();
    const observed: Array<{ url: string; method: string; signal?: AbortSignal | null }> = [];
    const client = new OfflineMailboxClient({
      config: makeConfig('relay'),
      devicePriv: devPriv,
      fetchImpl: makeHangingFetch(observed),
      metadataTimeoutMs: 35,
      downloadTimeoutMs: 45,
    });

    await assert.rejects(() => client.listObjects('hosts/'), /timeout|aborted/i);
    assert.equal(observed[0].method, 'GET');
    assert.equal(observed[0].signal?.aborted, true);

    await assert.rejects(() => client.getObject('hosts/pc1/snapshots/snap_1.enc'), /timeout|aborted/i);
    assert.equal(observed[1].method, 'GET');
    assert.equal(observed[1].signal?.aborted, true);

    await assert.rejects(
      () => client.putMobileObject('hosts/mob-dev-timeout-1/ops/op_1.enc', new Uint8Array([1, 2, 3])),
      /timeout|aborted/i,
    );
    assert.equal(observed[2].method, 'PUT');
    assert.equal(observed[2].signal?.aborted, true);
  });

  it('aborts hanging WebDAV fetch calls (PROPFIND, MKCOL, GET, PUT) via AbortController', async () => {
    const devPriv = ed25519.utils.randomPrivateKey();
    const observed: Array<{ url: string; method: string; signal?: AbortSignal | null }> = [];
    const client = new OfflineMailboxClient({
      config: makeConfig('webdav'),
      devicePriv: devPriv,
      fetchImpl: makeHangingFetch(observed),
      metadataTimeoutMs: 35,
      downloadTimeoutMs: 45,
    });

    // 1) PROPFIND (listObjects)
    await assert.rejects(() => client.listObjects('hosts/'), /timeout|aborted/i);
    assert.equal(observed[0].method, 'PROPFIND');
    assert.equal(observed[0].signal?.aborted, true);

    // 2) GET (getObject)
    await assert.rejects(() => client.getObject('hosts/pc1/snapshots/snap_1.enc'), /timeout|aborted/i);
    assert.equal(observed[1].method, 'GET');
    assert.equal(observed[1].signal?.aborted, true);

    // 3) MKCOL (ensureWebdavDir inside putMobileObject)
    await assert.rejects(
      () => client.putMobileObject('hosts/mob-dev-timeout-1/ops/op_1.enc', new Uint8Array([1, 2, 3])),
      /timeout|aborted/i,
    );
    assert.equal(observed[2].method, 'MKCOL');
    assert.equal(observed[2].signal?.aborted, true);

    // 4) PUT (when MKCOL succeeds immediately, PUT itself must still abort on timeout)
    const putObserved: Array<{ method: string; signal?: AbortSignal | null }> = [];
    const clientPut = new OfflineMailboxClient({
      config: makeConfig('webdav'),
      devicePriv: devPriv,
      fetchImpl: (input, init) => {
        const method = String(init?.method || 'GET');
        putObserved.push({ method, signal: init?.signal ?? null });
        if (method === 'MKCOL') {
          return Promise.resolve(new Response('', { status: 201 }));
        }
        // Hang PUT even if fetch ignores abort (simulating wedged Android OkHttp socket)
        void input;
        return new Promise<Response>(() => {});
      },
      metadataTimeoutMs: 35,
      downloadTimeoutMs: 45,
    });

    await assert.rejects(
      () => clientPut.putMobileObject('hosts/mob-dev-timeout-1/ops/op_2.enc', new Uint8Array([4, 5, 6])),
      /timeout/i,
    );
    const putCall = putObserved.find(x => x.method === 'PUT');
    assert.ok(putCall, 'expected PUT call after MKCOL');
    assert.equal(putCall.signal?.aborted, true);
  });
});
