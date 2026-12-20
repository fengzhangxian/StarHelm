import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import { ed25519 } from '@noble/curves/ed25519';
import { sha256 } from '@noble/hashes/sha256';
import {
  concatBytes,
  counterNonce,
  decodeB64Url,
  deriveHostId,
  deriveSessionKeys,
  DIR_SERVER_TO_CLIENT,
  encodeB64Url,
  encryptAesGcm,
  generateEd25519Keypair,
  generateX25519Keypair,
  handshakeTranscriptHash,
  randomBytes,
  utf8ToBytes,
  x25519SharedSecret,
} from '../src/crypto/e2ee.ts';
import {
  ConnectClient,
  resetPinnedBindReqNonceForTests,
  type WSEventMessage,
} from '../src/transport/client.ts';
import {
  drainWidgetAndOfflineQueues,
  type OfflineTaskDraft,
} from '../src/widget/widgetSync.ts';
import type { PairedHostRecord } from '../src/types.ts';

const MOBILE_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');

class FakeWebSocket {
  static instances: FakeWebSocket[] = [];
  readyState = 0;
  onopen: (() => void) | null = null;
  onmessage: ((ev: { data: string }) => void) | null = null;
  onclose: (() => void) | null = null;
  onerror: (() => void) | null = null;
  url: string;

  constructor(url: string) {
    this.url = url;
    FakeWebSocket.instances.push(this);
    setTimeout(() => {
      if (this.readyState === 0) {
        this.readyState = 1;
        this.onopen?.();
      }
    }, 5);
  }

  send(_data: string) {}
  close() {
    if (this.readyState === 3) return;
    this.readyState = 3;
    this.onclose?.();
  }
}

describe('Wave-29 #2: Authenticated bindReqNonce transcript hash & anti-downgrade pinning', () => {
  it('handshakeTranscriptHash appends |bindReqNonce=1 only when bindReqNonce === true', () => {
    const host = generateEd25519Keypair();
    const dev = generateEd25519Keypair();
    const cx = generateX25519Keypair();
    const hx = generateX25519Keypair();
    const hostId = deriveHostId(host.pub);
    const tsMs = 1770000000123;
    const nonce = 'nonce-wave29';

    const thDefault = handshakeTranscriptHash(hostId, host.pub, dev.pub, cx.pub, hx.pub, tsMs, nonce);
    const thFalse = handshakeTranscriptHash(hostId, host.pub, dev.pub, cx.pub, hx.pub, tsMs, nonce, false);
    const thTrue = handshakeTranscriptHash(hostId, host.pub, dev.pub, cx.pub, hx.pub, tsMs, nonce, true);

    assert.deepEqual(thDefault, thFalse, 'omitted and false bindReqNonce must produce identical hashes');
    assert.notDeepEqual(thTrue, thFalse, 'bindReqNonce=true must produce a distinct transcript hash');

    const expectedLegacy = sha256(
      concatBytes(
        utf8ToBytes(`starhelm-hs-v1|${hostId}|`),
        host.pub,
        dev.pub,
        cx.pub,
        hx.pub,
        utf8ToBytes(`|${tsMs}|${nonce}`),
      ),
    );
    const expectedBound = sha256(
      concatBytes(
        utf8ToBytes(`starhelm-hs-v1|${hostId}|`),
        host.pub,
        dev.pub,
        cx.pub,
        hx.pub,
        utf8ToBytes(`|${tsMs}|${nonce}|bindReqNonce=1`),
      ),
    );
    assert.deepEqual(thFalse, expectedLegacy);
    assert.deepEqual(thTrue, expectedBound);
  });

  it('verifies transcript with bindReqNonce=true, pins hostId, and rejects downgrade to bindReqNonce=false', async () => {
    resetPinnedBindReqNonceForTests();

    const dev = generateEd25519Keypair();
    const devPubB64 = encodeB64Url(dev.pub);
    const hostKeys = generateEd25519Keypair();
    const hostId = deriveHostId(hostKeys.pub);

    const host: PairedHostRecord = {
      hostId,
      hostName: 'Wave29-PC',
      hostPubKey: encodeB64Url(hostKeys.pub),
      deviceId: 'dev-w29',
      relayUrl: 'https://relay.example.test',
      lastRoutes: [{ kind: 'relay', baseUrl: `https://relay.example.test/h/${hostId}`, priority: 3 }],
    };

    let serverMode: 'forged-flag' | 'bound' | 'downgrade' = 'forged-flag';
    let sessionKeys: { c2sKey: Uint8Array; s2cKey: Uint8Array } | null = null;
    let hsCounter = 0;

    const mockFetch: typeof fetch = async (input, init) => {
      const url = String(input);
      if (url.endsWith(`/v1/hosts/${hostId}/routes`)) {
        return new Response(JSON.stringify({ online: true, routes: host.lastRoutes }), { status: 200 });
      }
      if (url.endsWith('/health')) {
        return new Response(JSON.stringify({ ok: true }), { status: 200 });
      }
      if (url.endsWith('/api/handshake')) {
        hsCounter++;
        const req = JSON.parse(String(init?.body || '{}')) as {
          clientXPub: string;
          tsMs: number;
          nonce: string;
        };
        const hostX = generateX25519Keypair();
        const signBound = serverMode === 'bound';
        const advertiseBound = serverMode === 'bound' || serverMode === 'forged-flag';
        const th = handshakeTranscriptHash(
          hostId,
          hostKeys.pub,
          dev.pub,
          decodeB64Url(req.clientXPub),
          hostX.pub,
          req.tsMs,
          req.nonce,
          signBound,
        );
        const shared = x25519SharedSecret(hostX.priv, decodeB64Url(req.clientXPub));
        sessionKeys = deriveSessionKeys(shared, th);
        const hostSignature = encodeB64Url(ed25519.sign(th, hostKeys.priv));
        return new Response(
          JSON.stringify({
            sessionId: `sess-w29-${hsCounter}`,
            token: `tok-w29-${hsCounter}`,
            hostXPub: encodeB64Url(hostX.pub),
            hostSignature,
            expiresAtMs: Date.now() + 3600_000,
            ...(advertiseBound ? { bindReqNonce: true } : {}),
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        );
      }
      if (url.endsWith('/api/rpc')) {
        const reqEnv = JSON.parse(String(init?.body || '{}')) as {
          sessionId: string;
          nonce: string;
        };
        assert.ok(sessionKeys);
        const respTs = Date.now();
        const respNonce = randomBytes(12);
        const ct = encryptAesGcm(
          sessionKeys.s2cKey,
          respNonce,
          utf8ToBytes(JSON.stringify({ ok: true, data: { ok: 1 } })),
          utf8ToBytes(`${reqEnv.sessionId}|${respTs}|${reqEnv.nonce}`),
        );
        return new Response(
          JSON.stringify({
            sessionId: reqEnv.sessionId,
            tsMs: respTs,
            nonce: encodeB64Url(respNonce),
            ciphertext: encodeB64Url(ct),
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        );
      }
      return new Response('not found', { status: 404 });
    };

    const client = new ConnectClient({
      host,
      devicePub: dev.pub,
      devicePriv: dev.priv,
      devicePubB64: devPubB64,
      fetchImpl: mockFetch,
      wsCtor: FakeWebSocket as unknown as typeof WebSocket,
    });

    try {
      // 1) Forged bindReqNonce=true signed against legacy transcript MUST fail signature verification
      await assert.rejects(() => client.connect({ force: true }), /签名校验失败/);

      // 2) Properly authenticated bindReqNonce=true handshake succeeds & derives matching keys
      serverMode = 'bound';
      const sess = await client.connect({ force: true });
      assert.equal(sess.bindReqNonce, true);
      const rpcRes = await client.call<{ ok: number }>('mobile.ping', {});
      assert.equal(rpcRes.ok, 1);

      // 3) Subsequent handshake attempting to downgrade bindReqNonce -> false MUST be rejected!
      serverMode = 'downgrade';
      await assert.rejects(() => client.connect({ force: true }), /降级|downgrade/i);
    } finally {
      client.stop();
      resetPinnedBindReqNonceForTests();
    }
  });
});

describe('Wave-29 #3: WS event sequence gap triggers synthetic resync_required', () => {
  it('emits synthetic resync_required before advancing lastEventSeq on seq gap and avoids duplicate when server sends resync_required', async () => {
    resetPinnedBindReqNonceForTests();
    FakeWebSocket.instances = [];

    const dev = generateEd25519Keypair();
    const hostKeys = generateEd25519Keypair();
    const hostId = deriveHostId(hostKeys.pub);
    const host: PairedHostRecord = {
      hostId,
      hostName: 'WS-Gap-PC',
      hostPubKey: encodeB64Url(hostKeys.pub),
      deviceId: 'dev-wsgap',
      relayUrl: 'https://relay.example.test',
      lastRoutes: [{ kind: 'relay', baseUrl: `https://relay.example.test/h/${hostId}`, priority: 3 }],
    };

    let s2cKey: Uint8Array | null = null;
    const sessionId = 'sess-wsgap-1';

    const mockFetch: typeof fetch = async (input, init) => {
      const url = String(input);
      if (url.endsWith(`/v1/hosts/${hostId}/routes`)) {
        return new Response(JSON.stringify({ online: true, routes: host.lastRoutes }), { status: 200 });
      }
      if (url.endsWith('/health')) {
        return new Response(JSON.stringify({ ok: true }), { status: 200 });
      }
      if (url.endsWith('/api/handshake')) {
        const req = JSON.parse(String(init?.body || '{}')) as {
          clientXPub: string;
          tsMs: number;
          nonce: string;
        };
        const hostX = generateX25519Keypair();
        const th = handshakeTranscriptHash(
          hostId,
          hostKeys.pub,
          dev.pub,
          decodeB64Url(req.clientXPub),
          hostX.pub,
          req.tsMs,
          req.nonce,
          true,
        );
        const shared = x25519SharedSecret(hostX.priv, decodeB64Url(req.clientXPub));
        s2cKey = deriveSessionKeys(shared, th).s2cKey;
        return new Response(
          JSON.stringify({
            sessionId,
            token: 'tok-wsgap',
            hostXPub: encodeB64Url(hostX.pub),
            hostSignature: encodeB64Url(ed25519.sign(th, hostKeys.priv)),
            expiresAtMs: Date.now() + 3600_000,
            bindReqNonce: true,
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        );
      }
      return new Response('not found', { status: 404 });
    };

    const delivered: WSEventMessage[] = [];
    let throwOnceOnResync = false;
    const client = new ConnectClient({
      host,
      devicePub: dev.pub,
      devicePriv: dev.priv,
      devicePubB64: encodeB64Url(dev.pub),
      fetchImpl: mockFetch,
      wsCtor: FakeWebSocket as unknown as typeof WebSocket,
      onEvent: ev => {
        delivered.push(ev);
        if (throwOnceOnResync && ev.type === 'resync_required') {
          throwOnceOnResync = false;
          throw new Error('listener boom');
        }
      },
    });

    try {
      await client.connect();
      const ws = FakeWebSocket.instances[0];
      assert.ok(ws && s2cKey);

      let frameSeq = 0;
      const sendServerEvent = (ev: WSEventMessage) => {
        frameSeq++;
        const ct = encryptAesGcm(
          s2cKey!,
          counterNonce(DIR_SERVER_TO_CLIENT, frameSeq),
          utf8ToBytes(JSON.stringify(ev)),
          utf8ToBytes(sessionId),
        );
        ws.onmessage?.({ data: JSON.stringify({ seq: frameSeq, ciphertext: encodeB64Url(ct) }) });
      };

      // Contiguous events: seq 1, then seq 2 -> no resync_required
      sendServerEvent({ seq: 1, type: 'event', event: 'task:changed', tsMs: 1000 });
      sendServerEvent({ seq: 2, type: 'event', event: 'task:changed', tsMs: 1001 });
      assert.equal(delivered.length, 2);
      assert.equal(delivered[0].seq, 1);
      assert.equal(delivered[1].seq, 2);

      // Gap: seq 2 -> seq 5 (missed 3, 4). Also verify a throwing listener doesn't close WS!
      throwOnceOnResync = true;
      sendServerEvent({ seq: 5, type: 'event', event: 'task:changed', tsMs: 1005 });
      assert.equal(ws.readyState !== 3, true, 'throwing listener on synthetic resync_required must not close WS');
      assert.equal(delivered.length, 4);
      assert.equal(delivered[2].type, 'resync_required');
      assert.equal(delivered[2].seq, 5);
      assert.deepEqual(delivered[2].data, { reason: 'seq_gap', expected: 3, got: 5 });
      assert.equal(delivered[3].type, 'event');
      assert.equal(delivered[3].seq, 5);

      // Server-sent resync_required with a gap (seq 5 -> seq 8) must NOT emit a duplicate synthetic event
      sendServerEvent({ seq: 8, type: 'resync_required', tsMs: 1008 });
      assert.equal(delivered.length, 5);
      assert.equal(delivered[4].type, 'resync_required');
      assert.equal(delivered[4].seq, 8);
    } finally {
      client.stop();
      resetPinnedBindReqNonceForTests();
    }
  });
});

describe('Wave-29 #4: Preserve dispatchAfter when defaultStationId is not ready', () => {
  it('hands off to onDispatchError with empty stationId instead of dropping dispatch intent', async () => {
    let queue: OfflineTaskDraft[] = [
      {
        id: 'offline_w29_1',
        title: 'Urgent dispatch task',
        description: '',
        startAt: '',
        due: '',
        priority: 2,
        dispatchAfter: true,
        stationId: '',
        createdAt: Date.now(),
      },
    ];

    const calls: Array<{ action: string; payload: Record<string, unknown> }> = [];
    const mockClient = {
      call: async <T = unknown>(action: string, payload: Record<string, unknown> = {}): Promise<T> => {
        calls.push({ action, payload });
        if (action === 'mobile.createTask') {
          return { task: { id: 'task-w29-1', syncKey: String(payload.syncKey || '') } } as T;
        }
        return {} as T;
      },
    };

    const dispatchErrors: Array<{
      draftId: string;
      taskId?: string;
      syncKey?: string;
      stationId: string;
      clientRequestId: string;
    }> = [];

    const result = await drainWidgetAndOfflineQueues(
      mockClient,
      undefined, // defaultStationId not ready!
      null,
      {
        load: async () => queue,
        save: async next => {
          queue = next;
        },
      },
      {
        onDispatchError: async params => {
          dispatchErrors.push({
            draftId: params.draftId,
            taskId: params.taskId,
            syncKey: params.syncKey,
            stationId: params.stationId,
            clientRequestId: params.clientRequestId,
          });
        },
      },
    );

    assert.equal(result.syncedCreates, 1);
    assert.equal(queue.length, 0, 'draft is resolved once dispatch intent is handed off to outbox');
    assert.deepEqual(
      calls.map(c => c.action),
      ['mobile.createTask'],
    );
    assert.equal(dispatchErrors.length, 1);
    assert.equal(dispatchErrors[0].draftId, 'offline_w29_1');
    assert.equal(dispatchErrors[0].taskId, 'task-w29-1');
    assert.equal(dispatchErrors[0].syncKey, 'local:mob_offline_w29_1');
    assert.equal(dispatchErrors[0].stationId, '');
    assert.equal(dispatchErrors[0].clientRequestId, 'offline_w29_1:dispatch');
  });

  it('keeps draft queued when defaultStationId is unready and no onDispatchError handler is provided, then dispatches once ready', async () => {
    let queue: OfflineTaskDraft[] = [
      {
        id: 'offline_w29_2',
        title: 'Retry dispatch when station ready',
        description: '',
        startAt: '',
        due: '',
        priority: 1,
        dispatchAfter: true,
        stationId: '',
        createdAt: Date.now(),
      },
    ];

    const calls: Array<{ action: string; payload: Record<string, unknown> }> = [];
    const mockClient = {
      call: async <T = unknown>(action: string, payload: Record<string, unknown> = {}): Promise<T> => {
        calls.push({ action, payload });
        if (action === 'mobile.createTask') {
          return { task: { id: 'task-w29-2', syncKey: String(payload.syncKey || '') } } as T;
        }
        return {} as T;
      },
    };

    // Pass 1: no defaultStationId and no onDispatchError -> must NOT mark draft resolved
    const pass1 = await drainWidgetAndOfflineQueues(mockClient, undefined, null, {
      load: async () => queue,
      save: async next => {
        queue = next;
      },
    });
    assert.equal(pass1.syncedCreates, 0);
    assert.equal(queue.length, 1, 'draft must stay queued for idempotent retry when station is unready');
    assert.deepEqual(
      calls.map(c => c.action),
      ['mobile.createTask'],
    );

    // Pass 2: station becomes ready -> idempotent create + dispatch succeed and queue clears
    const pass2 = await drainWidgetAndOfflineQueues(mockClient, 'station-ready-1', null, {
      load: async () => queue,
      save: async next => {
        queue = next;
      },
    });
    assert.equal(pass2.syncedCreates, 1);
    assert.equal(queue.length, 0);
    const dispatchCall = calls.find(c => c.action === 'mobile.dispatchTask');
    assert.ok(dispatchCall, 'mobile.dispatchTask must fire once station is ready');
    assert.equal(dispatchCall.payload.stationId, 'station-ready-1');
    assert.equal(dispatchCall.payload.taskId, 'task-w29-2');
  });
});

describe('Wave-29 #5 & #7: WebView hardening & ChatModal UX safety structural checks', () => {
  it('MermaidBlock uses strict securityLevel and removes allowUniversalAccessFromFileURLs while retaining allowFileAccess', () => {
    const src = fs.readFileSync(path.join(MOBILE_ROOT, 'src', 'components', 'MermaidBlock.tsx'), 'utf8');
    assert.match(src, /securityLevel:\s*'strict'/);
    assert.doesNotMatch(src, /securityLevel:\s*'loose'/);
    assert.doesNotMatch(src, /allowUniversalAccessFromFileURLs/);
    assert.match(src, /\ballowFileAccess\b/);
  });

  it('FilePreviewModal removes allowUniversalAccessFromFileURLs and gates allowFileAccess & file:// baseUrl strictly to Mermaid previews', () => {
    const src = fs.readFileSync(path.join(MOBILE_ROOT, 'src', 'components', 'FilePreviewModal.tsx'), 'utf8');
    assert.doesNotMatch(src, /allowUniversalAccessFromFileURLs/);
    assert.match(src, /const isMermaidPreview\s*=\s*Boolean\(payload\?\.name && payload\.name\.includes\('Mermaid'\)\)/);
    assert.match(src, /allowFileAccess=\{isMermaidPreview\}/);
    assert.match(src, /baseUrl:\s*isMermaidPreview\s*\?/);
    // Ensure there is no unguarded boolean `allowFileAccess` prop on any NativeWebView
    assert.doesNotMatch(src, /allowFileAccess\s*\r?\n/);
  });

  it('ChatModal guards active-view switching in handleSend and exposes loadError inline retry banner', () => {
    const src = fs.readFileSync(path.join(MOBILE_ROOT, 'src', 'components', 'ChatModal.tsx'), 'utf8');

    // Mid-send hijack guard in handleSend
    const sendStart = src.indexOf('const handleSend = async');
    assert.ok(sendStart >= 0);
    const sendEnd = src.indexOf('const applyQueueSession =', sendStart);
    assert.ok(sendEnd > sendStart);
    const sendBody = src.slice(sendStart, sendEnd);

    assert.match(
      sendBody,
      /if\s*\(\s*activeIdRef\.current === sentSessionId \|\| activeIdRef\.current === nextId\s*\)/,
      'handleSend must guard active-view switch against mid-send navigation',
    );
    const sessionsUpdateIdx = sendBody.indexOf('setSessions(prev => [nextSess');
    const guardIdx = sendBody.indexOf('if (activeIdRef.current === sentSessionId || activeIdRef.current === nextId)');
    const setActiveIdx = sendBody.indexOf('setActiveId(nextId);');
    assert.ok(sessionsUpdateIdx >= 0 && guardIdx > sessionsUpdateIdx, 'sessions list must still update before the active-view guard');
    assert.ok(setActiveIdx > guardIdx, 'setActiveId(nextId) must sit inside the mid-send guard');

    // loadError state + fetchDetailSafe + refreshSessions + retry banner
    assert.match(src, /const \[loadError, setLoadError\] = useState<string \| null>\(null\)/);
    assert.match(src, /加载失败，点击重试/);

    const fetchStart = src.indexOf('const fetchDetailSafe = useCallback');
    const refreshStart = src.indexOf('const refreshSessions = useCallback');
    const afterRefresh = src.indexOf('useEffect(() => {', refreshStart);
    const fetchBody = src.slice(fetchStart, refreshStart);
    const refreshBody = src.slice(refreshStart, afterRefresh);
    assert.match(fetchBody, /setLoadError\(/, 'fetchDetailSafe must set/clear loadError');
    assert.match(refreshBody, /setLoadError\(/, 'refreshSessions must set/clear loadError');
  });
});
