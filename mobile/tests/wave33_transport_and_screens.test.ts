import assert from 'node:assert/strict';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import path from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import { ed25519 } from '@noble/curves/ed25519';
import {
  bytesToUtf8,
  decodeB64Url,
  decryptAesGcm,
  deriveSessionKeys,
  encodeB64Url,
  encryptAesGcm,
  generateX25519Keypair,
  handshakeTranscriptHash,
  randomBytes,
  utf8ToBytes,
  x25519SharedSecret,
} from '../src/crypto/e2ee.ts';
import {
  ConnectClient,
  isReadOnlyRpcAction,
  resetPinnedBindReqNonceForTests,
} from '../src/transport/client.ts';
import type { AutomationRule, PairedHostRecord } from '../src/types.ts';

const require = createRequire(import.meta.url);
const ts = require('typescript') as typeof import('typescript');

const MOBILE_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');

class FakeWebSocket {
  static instances: FakeWebSocket[] = [];
  readyState = 0;
  onopen: (() => void) | null = null;
  onmessage: ((ev: { data: string }) => void) | null = null;
  onclose: (() => void) | null = null;
  onerror: (() => void) | null = null;
  url: string;
  closed = false;

  constructor(url: string) {
    this.url = url;
    FakeWebSocket.instances.push(this);
    setTimeout(() => {
      if (this.readyState === 0) {
        this.readyState = 1;
        this.onopen?.();
      }
    }, 2);
  }

  send(_data: string) {}
  close() {
    this.closed = true;
    if (this.readyState === 3) return;
    this.readyState = 3;
    this.onclose?.();
  }
}

interface MockServerState {
  lanAlive: boolean;
  lanRpcMode: 'ok' | 'network_error' | 'http_502' | 'http_503' | 'http_504' | 'hang_until_abort';
  relayAlive: boolean;
  relayRpcMode: 'ok' | 'network_error' | 'http_503';
  handshakes: Array<{ url: string; sessionId: string; route: 'lan' | 'relay' }>;
  rpcCalls: Array<{
    url: string;
    route: 'lan' | 'relay';
    sessionId: string;
    action: string;
    payload: Record<string, unknown>;
    clientRequestId?: string;
  }>;
  lastAbortSignalSeen: AbortSignal | null;
}

function createFailoverHarness(hostId: string) {
  resetPinnedBindReqNonceForTests();
  FakeWebSocket.instances = [];

  const devPriv = ed25519.utils.randomPrivateKey();
  const devPub = ed25519.getPublicKey(devPriv);
  const hostPriv = ed25519.utils.randomPrivateKey();
  const hostPub = ed25519.getPublicKey(hostPriv);

  const lanBase = 'http://192.168.1.50:19412';
  const relayOrigin = 'https://relay.example.test';
  const relayBase = `${relayOrigin}/h/${hostId}`;

  const host: PairedHostRecord = {
    hostId,
    hostName: 'Work-PC',
    hostPubKey: encodeB64Url(hostPub),
    deviceId: 'dev-w33',
    relayUrl: relayOrigin,
    lastRoutes: [
      { kind: 'lan', baseUrl: lanBase, priority: 1 },
      { kind: 'relay', baseUrl: relayBase, priority: 3 },
    ],
  };

  const state: MockServerState = {
    lanAlive: true,
    lanRpcMode: 'ok',
    relayAlive: true,
    relayRpcMode: 'ok',
    handshakes: [],
    rpcCalls: [],
    lastAbortSignalSeen: null,
  };

  const sessions = new Map<
    string,
    { c2sKey: Uint8Array; s2cKey: Uint8Array; bindReqNonce: boolean; route: 'lan' | 'relay' }
  >();
  let sessionSeq = 0;

  const mockFetch: typeof fetch = async (input, init) => {
    const url = String(input);
    const isLan = url.startsWith(lanBase);
    const isRelay = url.startsWith(relayBase);
    const route: 'lan' | 'relay' = isLan ? 'lan' : 'relay';

    if (url.endsWith(`/v1/hosts/${hostId}/routes`)) {
      if (!state.relayAlive) {
        throw new TypeError('Relay routes unreachable');
      }
      const routes = [];
      if (state.lanAlive) routes.push({ kind: 'lan', baseUrl: lanBase, priority: 1 });
      routes.push({ kind: 'relay', baseUrl: relayBase, priority: 3 });
      return new Response(JSON.stringify({ online: true, routes }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      });
    }

    if (url.endsWith('/health')) {
      if (isLan && !state.lanAlive) {
        throw new TypeError('LAN host unreachable');
      }
      if (isRelay && !state.relayAlive) {
        throw new TypeError('Relay unreachable');
      }
      return new Response(JSON.stringify({ ok: true }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      });
    }

    if (url.endsWith('/api/handshake')) {
      if (isLan && !state.lanAlive) {
        throw new TypeError('LAN handshake failed');
      }
      if (isRelay && !state.relayAlive) {
        throw new TypeError('Relay handshake failed');
      }
      sessionSeq++;
      const req = JSON.parse(String(init?.body || '{}')) as {
        clientXPub: string;
        tsMs: number;
        nonce: string;
        bindReqNonce?: boolean;
      };
      const bindReqNonce = Boolean(req.bindReqNonce);
      const hostX = generateX25519Keypair();
      const th = handshakeTranscriptHash(
        hostId,
        hostPub,
        devPub,
        decodeB64Url(req.clientXPub),
        hostX.pub,
        req.tsMs,
        req.nonce,
        bindReqNonce,
      );
      const hostSignature = encodeB64Url(ed25519.sign(th, hostPriv));
      const shared = x25519SharedSecret(hostX.priv, decodeB64Url(req.clientXPub));
      const keys = deriveSessionKeys(shared, th);
      const sessionId = `sess-${route}-${sessionSeq}`;
      sessions.set(sessionId, { ...keys, bindReqNonce, route });
      state.handshakes.push({ url, sessionId, route });
      return new Response(
        JSON.stringify({
          sessionId,
          token: `tok-${sessionId}`,
          hostXPub: encodeB64Url(hostX.pub),
          hostSignature,
          expiresAtMs: Date.now() + 3600_000,
          bindReqNonce,
        }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      );
    }

    if (url.endsWith('/api/rpc')) {
      state.lastAbortSignalSeen = (init?.signal as AbortSignal | undefined) ?? null;
      const body = JSON.parse(String(init?.body || '{}')) as {
        sessionId: string;
        tsMs: number;
        nonce: string;
        ciphertext: string;
      };
      const sess = sessions.get(body.sessionId);
      assert.ok(sess, `unknown sessionId ${body.sessionId}`);

      const plain = decryptAesGcm(
        sess.c2sKey,
        decodeB64Url(body.nonce),
        decodeB64Url(body.ciphertext),
        utf8ToBytes(`${body.sessionId}|${body.tsMs}`),
      );
      const decoded = JSON.parse(bytesToUtf8(plain)) as {
        action: string;
        payload: Record<string, unknown>;
        clientRequestId?: string;
      };
      state.rpcCalls.push({
        url,
        route,
        sessionId: body.sessionId,
        action: decoded.action,
        payload: decoded.payload,
        clientRequestId: decoded.clientRequestId,
      });

      const mode = isLan ? state.lanRpcMode : state.relayRpcMode;
      if (mode === 'hang_until_abort') {
        return await new Promise<Response>((_resolve, reject) => {
          const sig = init?.signal;
          const abortErr = Object.assign(new Error('The operation was aborted'), { name: 'AbortError' });
          if (sig?.aborted) {
            reject(abortErr);
            return;
          }
          sig?.addEventListener('abort', () => reject(abortErr), { once: true });
        });
      }
      if (mode === 'network_error') {
        throw new TypeError('Network request failed');
      }
      if (mode === 'http_502') {
        return new Response('<html>502 Bad Gateway</html>', { status: 502 });
      }
      if (mode === 'http_503') {
        return new Response(JSON.stringify({ error: 'Relay upstream offline' }), {
          status: 503,
          headers: { 'Content-Type': 'application/json' },
        });
      }
      if (mode === 'http_504') {
        return new Response(JSON.stringify({ error: 'Gateway timeout' }), {
          status: 504,
          headers: { 'Content-Type': 'application/json' },
        });
      }

      const respTs = Date.now();
      const respNonce = randomBytes(12);
      const respAAD = utf8ToBytes(
        sess.bindReqNonce
          ? `${body.sessionId}|${respTs}|${body.nonce}`
          : `${body.sessionId}|${respTs}`,
      );
      const respCt = encryptAesGcm(
        sess.s2cKey,
        respNonce,
        utf8ToBytes(
          JSON.stringify({
            ok: true,
            data: {
              route,
              sessionId: body.sessionId,
              action: decoded.action,
              clientRequestId: decoded.clientRequestId ?? null,
            },
          }),
        ),
        respAAD,
      );
      return new Response(
        JSON.stringify({
          sessionId: body.sessionId,
          tsMs: respTs,
          nonce: encodeB64Url(respNonce),
          ciphertext: encodeB64Url(respCt),
        }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      );
    }

    return new Response('not found', { status: 404 });
  };

  const client = new ConnectClient({
    host,
    devicePub: devPub,
    devicePriv: devPriv,
    devicePubB64: encodeB64Url(devPub),
    fetchImpl: mockFetch,
    wsCtor: FakeWebSocket as unknown as typeof WebSocket,
  });

  return { client, state };
}

describe('Wave-33 C1 — ConnectClient.call() dead session invalidation & route failover', () => {
  it('classifies pure read-only RPC actions accurately and excludes mutating/sync methods', () => {
    for (const ro of [
      'mobile.bootstrap',
      'mobile.getTask',
      'mobile.getTaskDetail',
      'mobile.listTasks',
      'mobile.searchChatRefs',
      'mobile.previewLocalFile',
      'mobile.ping',
      'mobile.health',
      'mobile.status',
    ]) {
      assert.equal(isReadOnlyRpcAction(ro), true, `expected ${ro} to be read-only`);
    }

    for (const mut of [
      'mobile.syncSources',
      'mobile.syncCodeReviews',
      'mobile.syncSplitClarification',
      'mobile.sendSteer',
      'mobile.closeTask',
      'mobile.createTask',
      'mobile.dispatchTask',
      'mobile.runAutomationNow',
      'mobile.toggleAutomation',
      'mobile.fetchTaskMeta',
      '',
    ]) {
      assert.equal(isReadOnlyRpcAction(mut), false, `expected ${mut} NOT to be read-only`);
    }
  });

  it('invalidates dead LAN session and fails over to Relay on network error for read-only mobile.getTask', async () => {
    const { client, state } = createFailoverHarness('host-w33-net-ro');
    try {
      const initial = await client.connect();
      assert.equal(initial.routeKind, 'lan');
      assert.equal(initial.sessionId, 'sess-lan-1');
      const lanWs = FakeWebSocket.instances[0];
      assert.ok(lanWs);

      // Simulate user walking out of Wi-Fi: LAN IP is now unreachable
      state.lanAlive = false;
      state.lanRpcMode = 'network_error';

      const res = await client.call<{ route: string; sessionId: string; action: string }>(
        'mobile.getTask',
        { taskId: 't-1' },
      );

      assert.equal(res.route, 'relay');
      assert.equal(res.sessionId, 'sess-relay-2');
      assert.equal(res.action, 'mobile.getTask');
      assert.equal(lanWs.closed, true, 'dead LAN WebSocket must be closed on failover');
      assert.equal(client.getStatus().routeKind, 'relay');
      assert.equal(state.rpcCalls.length, 2);
      assert.equal(state.rpcCalls[0].route, 'lan');
      assert.equal(state.rpcCalls[1].route, 'relay');
    } finally {
      client.stop();
    }
  });

  it('invalidates dead LAN session and fails over to Relay on network error for clientRequestId write mobile.closeTask', async () => {
    const { client, state } = createFailoverHarness('host-w33-net-idem');
    try {
      const initial = await client.connect();
      assert.equal(initial.routeKind, 'lan');

      state.lanAlive = false;
      state.lanRpcMode = 'network_error';

      const res = await client.call<{
        route: string;
        sessionId: string;
        clientRequestId: string | null;
      }>('mobile.closeTask', { taskId: 't-42' }, { clientRequestId: 'req-close-42' });

      assert.equal(res.route, 'relay');
      assert.equal(res.sessionId, 'sess-relay-2');
      assert.equal(res.clientRequestId, 'req-close-42');
      assert.equal(state.rpcCalls.length, 2);
      assert.equal(state.rpcCalls[0].clientRequestId, 'req-close-42');
      assert.equal(state.rpcCalls[1].clientRequestId, 'req-close-42');
    } finally {
      client.stop();
    }
  });

  it('invalidates dead session and fails over to Relay on HTTP 503 gateway error', async () => {
    const { client, state } = createFailoverHarness('host-w33-503');
    try {
      const initial = await client.connect();
      assert.equal(initial.routeKind, 'lan');
      const lanWs = FakeWebSocket.instances[0];
      assert.ok(lanWs);

      state.lanAlive = false;
      state.lanRpcMode = 'http_503';

      const res = await client.call<{ route: string; sessionId: string }>('mobile.listTasks', {});
      assert.equal(res.route, 'relay');
      assert.equal(res.sessionId, 'sess-relay-2');
      assert.equal(lanWs.closed, true);
      assert.equal(state.rpcCalls.length, 2);
      assert.equal(state.rpcCalls[0].route, 'lan');
      assert.equal(state.rpcCalls[1].route, 'relay');
    } finally {
      client.stop();
    }
  });

  it('invalidates dead session on non-idempotent write without clientRequestId, rethrows without double-sending, and next tap connects fresh via Relay', async () => {
    const { client, state } = createFailoverHarness('host-w33-non-idem');
    try {
      const initial = await client.connect();
      assert.equal(initial.routeKind, 'lan');
      const lanWs = FakeWebSocket.instances[0];
      assert.ok(lanWs);

      state.lanAlive = false;
      state.lanRpcMode = 'network_error';

      await assert.rejects(
        () => client.call('mobile.sendSteer', { taskId: 't-7', text: 'hello' }),
        /Network request failed/,
      );

      // Must NOT double-send or retry automatically
      assert.equal(state.rpcCalls.length, 1);
      assert.equal(state.rpcCalls[0].route, 'lan');
      assert.equal(lanWs.closed, true, 'dead LAN WebSocket must be closed even when not auto-retried');
      assert.equal(state.handshakes.length, 1);

      // User's immediate next tap connects fresh via Relay instead of hammering dead LAN
      const nextRes = await client.call<{ route: string; sessionId: string }>('mobile.sendSteer', {
        taskId: 't-7',
        text: 'hello',
      });
      assert.equal(nextRes.route, 'relay');
      assert.equal(nextRes.sessionId, 'sess-relay-2');
      assert.equal(state.rpcCalls.length, 2);
      assert.equal(state.rpcCalls[1].route, 'relay');
    } finally {
      client.stop();
    }
  });

  it('invalidates dead session on HTTP 504 for non-idempotent write without double-sending', async () => {
    const { client, state } = createFailoverHarness('host-w33-504-non-idem');
    try {
      await client.connect();
      state.lanAlive = false;
      state.lanRpcMode = 'http_504';

      await assert.rejects(
        () => client.call('mobile.sendSteer', { taskId: 't-8', text: 'ping' }),
        /Gateway timeout/,
      );
      assert.equal(state.rpcCalls.length, 1);

      const retryByUser = await client.call<{ route: string }>('mobile.sendSteer', {
        taskId: 't-8',
        text: 'ping',
      });
      assert.equal(retryByUser.route, 'relay');
      assert.equal(state.rpcCalls.length, 2);
    } finally {
      client.stop();
    }
  });

  it('does NOT invalidate healthy session or retry when caller opts.signal aborts', async () => {
    const { client, state } = createFailoverHarness('host-w33-caller-abort');
    try {
      const initial = await client.connect();
      assert.equal(initial.routeKind, 'lan');
      assert.equal(initial.sessionId, 'sess-lan-1');
      await new Promise(r => setTimeout(r, 15));
      const lanWs = FakeWebSocket.instances[0];
      assert.ok(lanWs);
      assert.equal(lanWs.readyState, 1);

      // 1) Mid-flight caller abort
      state.lanRpcMode = 'hang_until_abort';
      const ctrl = new AbortController();
      const pending = client.call('mobile.getTask', { taskId: 't-99' }, { signal: ctrl.signal });
      await new Promise(r => setTimeout(r, 10));
      ctrl.abort();

      await assert.rejects(
        () => pending,
        (err: unknown) => err instanceof Error && err.name === 'AbortError',
      );
      assert.equal(state.rpcCalls.length, 1, 'caller-aborted RPC must NOT retry');
      assert.equal(state.handshakes.length, 1, 'caller-aborted RPC must NOT trigger reconnect');
      assert.equal(lanWs.closed, false, 'healthy WebSocket must stay open after caller abort');
      assert.equal(lanWs.readyState, 1);

      // 2) Pre-aborted caller signal must not even hit fetch or invalidate session
      const preAborted = new AbortController();
      preAborted.abort();
      await assert.rejects(
        () => client.call('mobile.getTask', { taskId: 't-100' }, { signal: preAborted.signal }),
        (err: unknown) => err instanceof Error && err.name === 'AbortError',
      );
      assert.equal(state.rpcCalls.length, 1);
      assert.equal(state.handshakes.length, 1);

      // 3) Follow-up RPC reuses the exact same healthy sess-lan-1 without re-handshaking
      state.lanRpcMode = 'ok';
      const okRes = await client.call<{ route: string; sessionId: string }>('mobile.getTask', {
        taskId: 't-101',
      });
      assert.equal(okRes.route, 'lan');
      assert.equal(okRes.sessionId, 'sess-lan-1');
      assert.equal(state.handshakes.length, 1);
    } finally {
      client.stop();
    }
  });
});

// ---------------------------------------------------------------------------
// Helpers for Wave-33 C2 screen handler extraction & live double-tap execution
// ---------------------------------------------------------------------------

function readMobileFile(relPath: string): string {
  return fs.readFileSync(path.join(MOBILE_ROOT, relPath), 'utf8');
}

function parseTsx(relPath: string): { src: string; sf: import('typescript').SourceFile } {
  const src = readMobileFile(relPath);
  const sf = ts.createSourceFile(
    path.basename(relPath),
    src,
    ts.ScriptTarget.Latest,
    true,
    ts.ScriptKind.TSX,
  );
  return { src, sf };
}

function extractConstFnSource(relPath: string, varName: string): string {
  const { src, sf } = parseTsx(relPath);
  let found: string | null = null;

  const visit = (node: import('typescript').Node) => {
    if (
      ts.isVariableDeclaration(node) &&
      ts.isIdentifier(node.name) &&
      node.name.text === varName &&
      node.initializer
    ) {
      let expr = node.initializer;
      if (
        ts.isCallExpression(expr) &&
        ts.isIdentifier(expr.expression) &&
        expr.expression.text === 'useCallback' &&
        expr.arguments.length >= 1
      ) {
        expr = expr.arguments[0];
      }
      found = src.slice(expr.getStart(sf), expr.getEnd());
    }
    if (!found) ts.forEachChild(node, visit);
  };

  visit(sf);
  assert.ok(found, `expected to find const ${varName} in ${relPath}`);
  return found;
}

function compileFn<T extends (...args: never[]) => unknown>(
  fnSrc: string,
  bindings: Record<string, unknown>,
  filename: string,
): T {
  const transpiled = ts.transpileModule(`exports.fn = (${fnSrc});`, {
    compilerOptions: {
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2022,
    },
    fileName: `${filename}.ts`,
  });
  const argNames = ['exports', ...Object.keys(bindings)];
  const mod: { exports: { fn?: unknown } } = { exports: {} };
  const runner = vm.runInThisContext(
    `(function(${argNames.join(', ')}) {\n${transpiled.outputText}\n})`,
    { filename },
  ) as (...args: unknown[]) => void;
  runner(mod.exports, ...Object.values(bindings));
  assert.equal(typeof mod.exports.fn, 'function');
  return mod.exports.fn as T;
}

function createDeferred<T = void>() {
  let resolve!: (val: T | PromiseLike<T>) => void;
  let reject!: (err?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function flushMicrotasks(ticks = 6): Promise<void> {
  return new Promise(resolve => {
    let left = ticks;
    const step = () => {
      left--;
      if (left <= 0) resolve();
      else setImmediate(step);
    };
    setImmediate(step);
  });
}

describe('Wave-33 C2 — Synchronous double-tap re-entrancy guards in SplitWorkbenchScreen & AutomationsScreen', () => {
  it('SplitWorkbenchScreen declares synchronous ref locks and removes render-time busyJobIdsRef clobber', () => {
    const src = readMobileFile('src/screens/SplitWorkbenchScreen.tsx');
    assert.match(src, /const\s+launchingBatchRef\s*=\s*useRef\(false\)/);
    assert.equal(
      /busyJobIdsRef\.current\s*=\s*busyJobIds\b/.test(src),
      false,
      'SplitWorkbenchScreen must NOT clobber busyJobIdsRef.current during render',
    );
    const runJobSrc = extractConstFnSource('src/screens/SplitWorkbenchScreen.tsx', 'runJobAction');
    assert.match(runJobSrc, /busyJobIdsRef\.current\s*=\s*\{\s*\.\.\.busyJobIdsRef\.current,\s*\[taskId\]:\s*true\s*\}/);
    const batchSrc = extractConstFnSource('src/screens/SplitWorkbenchScreen.tsx', 'handleBatchLaunch');
    assert.match(batchSrc, /launchingBatchRef\.current\s*=\s*true/);
    assert.match(batchSrc, /launchingBatchRef\.current\s*=\s*false/);
    const mergeSrc = extractConstFnSource('src/screens/SplitWorkbenchScreen.tsx', 'handleMergeLaunch');
    assert.match(mergeSrc, /launchingBatchRef\.current\s*=\s*true/);
    assert.match(mergeSrc, /launchingBatchRef\.current\s*=\s*false/);
  });

  it('SplitWorkbenchScreen runJobAction blocks synchronous double-tap for same taskId while allowing distinct taskIds and unlocking in finally', async () => {
    const fnSrc = extractConstFnSource('src/screens/SplitWorkbenchScreen.tsx', 'runJobAction');
    const busyJobIdsRef = { current: {} as Record<string, boolean> };
    const alerts: Array<[string, string]> = [];
    const setBusyJobIds = (_updater: unknown) => {
      // Intentionally do NOT re-render to prove the synchronous ref lock guards same-tick taps
    };
    const runJobAction = compileFn<(taskId: string, label: string, fn: () => Promise<void>) => Promise<void>>(
      fnSrc,
      {
        online: true,
        busyJobIdsRef,
        setBusyJobIds,
        Alert: { alert: (t: string, m: string) => alerts.push([t, m]) },
      },
      'SplitWorkbenchScreen.runJobAction.test.cjs',
    );

    const d1 = createDeferred<void>();
    const d2 = createDeferred<void>();
    let task1Calls = 0;
    let task2Calls = 0;

    // Two synchronous taps on task-1 in the same tick
    const p1a = runJobAction('task-1', '重试拆单', () => {
      task1Calls++;
      return d1.promise;
    });
    const p1b = runJobAction('task-1', '重试拆单', () => {
      task1Calls++;
      return d1.promise;
    });
    // Distinct task-2 should still run concurrently
    const p2 = runJobAction('task-2', '停止拆单', () => {
      task2Calls++;
      return d2.promise;
    });

    assert.equal(task1Calls, 1, 'same-tick double tap on task-1 must invoke RPC strictly once');
    assert.equal(task2Calls, 1, 'different taskId must not be blocked by task-1 lock');
    assert.equal(busyJobIdsRef.current['task-1'], true);
    assert.equal(busyJobIdsRef.current['task-2'], true);

    // Reject task-1 to ensure finally unlocks even on error
    d1.reject(new Error('rpc failed'));
    d2.resolve();
    await Promise.all([p1a, p1b, p2]);

    assert.equal(busyJobIdsRef.current['task-1'], undefined);
    assert.equal(busyJobIdsRef.current['task-2'], undefined);
    assert.equal(alerts.length, 1);

    // Subsequent tap after settlement succeeds
    await runJobAction('task-1', '重试拆单', async () => {
      task1Calls++;
    });
    assert.equal(task1Calls, 2);
  });

  it('SplitWorkbenchScreen handleBatchLaunch & handleMergeLaunch share launchingBatchRef to block same-tick double-taps', async () => {
    const batchSrc = extractConstFnSource('src/screens/SplitWorkbenchScreen.tsx', 'handleBatchLaunch');
    const mergeSrc = extractConstFnSource('src/screens/SplitWorkbenchScreen.tsx', 'handleMergeLaunch');

    const launchingBatchRef = { current: false };
    const alerts: Array<[string, string]> = [];
    let batchCalls = 0;
    let mergeCalls = 0;
    let currentBatchDef = createDeferred<{ started?: string[]; skipped?: string[]; errors?: Record<string, string> }>();
    let currentMergeDef = createDeferred<void>();

    const sharedBindings = {
      visibleSelectedIds: ['t-1', 't-2'],
      online: true,
      launchingBatchRef,
      setLaunchingBatch: () => {},
      batchInspectCode: false,
      hasRepos: false,
      setSelectedIds: () => {},
      setTab: () => {},
      tasks: [
        { id: 't-1', source: 'yunxiao' },
        { id: 't-2', source: 'manual' },
      ],
      Haptics: {
        NotificationFeedbackType: { Success: 'success' },
        notificationAsync: () => Promise.resolve(),
      },
      Alert: { alert: (t: string, m: string) => alerts.push([t, m]) },
      onBatchStart: () => {
        batchCalls++;
        return currentBatchDef.promise;
      },
      onMergeStart: () => {
        mergeCalls++;
        return currentMergeDef.promise;
      },
    };

    const handleBatchLaunch = compileFn<() => Promise<void>>(
      batchSrc,
      sharedBindings,
      'SplitWorkbenchScreen.handleBatchLaunch.test.cjs',
    );
    const handleMergeLaunch = compileFn<() => Promise<void>>(
      mergeSrc,
      sharedBindings,
      'SplitWorkbenchScreen.handleMergeLaunch.test.cjs',
    );

    // Rapid double-tap on batch launch + immediate cross-tap on merge launch
    const b1 = handleBatchLaunch();
    const b2 = handleBatchLaunch();
    const mCross = handleMergeLaunch();

    assert.equal(batchCalls, 1, 'handleBatchLaunch must invoke onBatchStart strictly once');
    assert.equal(mergeCalls, 0, 'handleMergeLaunch must be blocked while batch launch is in flight');
    assert.equal(launchingBatchRef.current, true);

    currentBatchDef.reject(new Error('network blip'));
    await Promise.all([b1, b2, mCross]);
    assert.equal(launchingBatchRef.current, false, 'launchingBatchRef must reset in finally');

    // Now rapid double-tap on merge launch
    const m1 = handleMergeLaunch();
    const m2 = handleMergeLaunch();
    assert.equal(mergeCalls, 1, 'handleMergeLaunch must invoke onMergeStart strictly once');
    assert.equal(launchingBatchRef.current, true);

    currentMergeDef.resolve();
    await Promise.all([m1, m2]);
    assert.equal(launchingBatchRef.current, false);
  });

  it('AutomationsScreen removes render-time busyRuleIdRef clobber and guards handleToggle / handleRunNow synchronously', async () => {
    const src = readMobileFile('src/screens/AutomationsScreen.tsx');
    assert.equal(
      /busyRuleIdRef\.current\s*=\s*busyRuleId\b/.test(src),
      false,
      'AutomationsScreen must NOT clobber busyRuleIdRef.current during render',
    );

    const toggleSrc = extractConstFnSource('src/screens/AutomationsScreen.tsx', 'handleToggle');
    const runNowSrc = extractConstFnSource('src/screens/AutomationsScreen.tsx', 'handleRunNow');

    const busyRuleIdRef = { current: null as string | null };
    const alerts: Array<[string, string]> = [];
    let toggleCalls = 0;
    let runNowCalls = 0;
    let toggleDef = createDeferred<void>();
    let runNowDef = createDeferred<void>();

    const sharedBindings = {
      online: true,
      busyRuleIdRef,
      setBusyRuleId: () => {},
      setRunsRuleFilter: () => {},
      setSubTab: () => {},
      Haptics: {
        ImpactFeedbackStyle: { Medium: 'medium' },
        impactAsync: () => Promise.resolve(),
      },
      Alert: { alert: (t: string, m: string) => alerts.push([t, m]) },
      onToggleRule: (_id: string, _enabled: boolean) => {
        toggleCalls++;
        return toggleDef.promise;
      },
      onRunRuleNow: (_id: string) => {
        runNowCalls++;
        return runNowDef.promise;
      },
    };

    const handleToggle = compileFn<(rule: AutomationRule, nextEnabled: boolean) => void>(
      toggleSrc,
      sharedBindings,
      'AutomationsScreen.handleToggle.test.cjs',
    );
    const handleRunNow = compileFn<(rule: AutomationRule) => void>(
      runNowSrc,
      sharedBindings,
      'AutomationsScreen.handleRunNow.test.cjs',
    );

    const rule = { id: 'rule-1', name: 'Nightly', enabled: false } as AutomationRule;

    // Two synchronous calls to handleToggle + cross-tap handleRunNow in the same tick
    handleToggle(rule, true);
    handleToggle(rule, true);
    handleRunNow(rule);

    assert.equal(toggleCalls, 1, 'handleToggle must invoke onToggleRule strictly once');
    assert.equal(runNowCalls, 0, 'handleRunNow must be blocked while handleToggle is in flight');
    assert.equal(busyRuleIdRef.current, 'rule-1');

    toggleDef.reject(new Error('toggle failed'));
    await flushMicrotasks();
    assert.equal(busyRuleIdRef.current, null, 'busyRuleIdRef must reset to null in finally after toggle error');
    assert.equal(alerts.length, 1);

    // Two synchronous calls to handleRunNow in the same tick
    handleRunNow(rule);
    handleRunNow(rule);
    assert.equal(runNowCalls, 1, 'handleRunNow must invoke onRunRuleNow strictly once');
    assert.equal(busyRuleIdRef.current, 'rule-1');

    runNowDef.resolve();
    await flushMicrotasks();
    assert.equal(busyRuleIdRef.current, null, 'busyRuleIdRef must reset to null in finally after runNow');
  });
});
