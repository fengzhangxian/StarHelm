import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import { gzipSync } from 'node:zlib';
import ts from 'typescript';
import { ed25519 } from '@noble/curves/ed25519';
import {
  encodeB64Url,
  generateEd25519Keypair,
  randomBytes,
  utf8ToBytes,
} from '../src/crypto/e2ee.ts';
import { ConnectClient } from '../src/transport/client.ts';
import {
  OfflineMailboxClient,
  deriveEpochSubkeys,
  encryptSyncObject,
  formatHLC,
  type MailboxSnapshotCursorCache,
  type OpChunkEnvelope,
} from '../src/transport/mailboxSync.ts';
import type { ChatMessage, ChatSession, ConnectionSnapshot, PairedHostRecord } from '../src/types.ts';

const MOBILE_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');

function readMobileFile(relPath: string): string {
  return fs.readFileSync(path.join(MOBILE_ROOT, relPath), 'utf8');
}

function createDeferred<T>() {
  let resolve!: (v: T | PromiseLike<T>) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

// ---------------------------------------------------------------------------
// Finding 4A: ConnectClient.performHandshake 403 device_revoked stops reconnect
// ---------------------------------------------------------------------------

describe('Wave-47 4A: ConnectClient stops cleanly on 403 device_revoked without reconnect storm', () => {
  it('calls stop() before onRevoked, marks status offline with error, and never schedules reconnect', async () => {
    const devPriv = ed25519.utils.randomPrivateKey();
    const devPub = ed25519.getPublicKey(devPriv);
    const hostPriv = ed25519.utils.randomPrivateKey();
    const hostPub = ed25519.getPublicKey(hostPriv);
    const hostId = 'host-revoked-test';

    const host: PairedHostRecord = {
      hostId,
      hostName: 'Desktop-Revoked',
      hostPubKey: encodeB64Url(hostPub),
      deviceId: 'dev-revoked-1',
      relayUrl: 'https://relay.example.test',
      lastRoutes: [{ kind: 'relay', baseUrl: `https://relay.example.test/h/${hostId}`, priority: 3 }],
    };

    let handshakeCalls = 0;
    const mockFetch: typeof fetch = async input => {
      const url = String(input);
      if (url.endsWith(`/v1/hosts/${hostId}/routes`)) {
        return new Response(
          JSON.stringify({
            online: true,
            routes: [{ kind: 'relay', baseUrl: `https://relay.example.test/h/${hostId}`, priority: 3 }],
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
        handshakeCalls++;
        return new Response(
          JSON.stringify({ code: 'device_revoked', error: 'revoked by desktop' }),
          { status: 403, headers: { 'Content-Type': 'application/json' } },
        );
      }
      return new Response('not found', { status: 404 });
    };

    const statuses: ConnectionSnapshot[] = [];
    let revokedCalls = 0;
    let stoppedWhenRevokedFired = false;
    let statusWhenRevokedFired: ConnectionSnapshot | null = null;

    const client = new ConnectClient({
      host,
      devicePub: devPub,
      devicePriv: devPriv,
      devicePubB64: encodeB64Url(devPub),
      fetchImpl: mockFetch,
      onStatusChange: s => statuses.push({ ...s }),
      onRevoked: () => {
        revokedCalls++;
        const priv = client as unknown as { stopped: boolean; reconnectTimer: unknown };
        stoppedWhenRevokedFired = priv.stopped;
        statusWhenRevokedFired = { ...client.getStatus() };
      },
    });

    await assert.rejects(() => client.connect(), /当前手机授权已被电脑端吊销/);

    assert.equal(handshakeCalls, 1, 'must not retry handshake after 403 device_revoked');
    assert.equal(revokedCalls, 1, 'onRevoked callback must fire once');
    assert.equal(stoppedWhenRevokedFired, true, 'this.stop() must execute BEFORE onRevoked()');
    const capturedStatus = statusWhenRevokedFired as ConnectionSnapshot | null;
    assert.equal(capturedStatus?.state, 'offline');
    assert.equal(capturedStatus?.error, '当前手机授权已被电脑端吊销');

    const priv = client as unknown as {
      stopped: boolean;
      reconnectTimer: unknown;
      reconnectAttempts: number;
    };
    assert.equal(priv.stopped, true, 'client must stay stopped after connect() rejects');
    assert.equal(priv.reconnectTimer, null, 'must never schedule a reconnect timer');
    assert.equal(priv.reconnectAttempts, 0, 'must not increment reconnectAttempts');
    assert.equal(client.getStatus().state, 'offline');
    assert.equal(client.getStatus().error, '当前手机授权已被电脑端吊销');
    assert.ok(
      statuses.some(s => s.state === 'offline' && s.error === '当前手机授权已被电脑端吊销'),
      'onStatusChange must receive offline status with revocation message',
    );

    // Subsequent foreground resume must short-circuit because client is stopped.
    const resumed = await client.onForegroundResume();
    assert.equal(resumed, false);
    assert.equal(handshakeCalls, 1, 'onForegroundResume must not issue further handshakes once revoked');
  });

  it('still stays stopped with no reconnect timer even if onRevoked callback throws', async () => {
    const devPriv = ed25519.utils.randomPrivateKey();
    const devPub = ed25519.getPublicKey(devPriv);
    const hostPriv = ed25519.utils.randomPrivateKey();
    const hostPub = ed25519.getPublicKey(hostPriv);
    const hostId = 'host-revoked-throw';

    const client = new ConnectClient({
      host: {
        hostId,
        hostName: 'Desktop-Throw',
        hostPubKey: encodeB64Url(hostPub),
        deviceId: 'dev-revoked-2',
        relayUrl: 'https://relay.example.test',
        lastRoutes: [{ kind: 'lan', baseUrl: 'http://192.168.1.9:9900', priority: 1 }],
      },
      devicePub: devPub,
      devicePriv: devPriv,
      devicePubB64: encodeB64Url(devPub),
      fetchImpl: async input => {
        const url = String(input);
        if (url.endsWith('/health')) return new Response('{"ok":true}', { status: 200 });
        if (url.endsWith('/api/handshake')) {
          return new Response(JSON.stringify({ code: 'device_revoked' }), { status: 403 });
        }
        return new Response('{}', { status: 404 });
      },
      onRevoked: () => {
        throw new Error('ui listener boom');
      },
    });

    await assert.rejects(() => client.connect(), /ui listener boom/);
    const priv = client as unknown as { stopped: boolean; reconnectTimer: unknown };
    assert.equal(priv.stopped, true);
    assert.equal(priv.reconnectTimer, null);
  });
});

// ---------------------------------------------------------------------------
// Finding 4B: ChatModal handleSendQueuedNow & handlePickImage guards
// ---------------------------------------------------------------------------

function extractConstCallbackSource(relPath: string, varName: string): string {
  const src = readMobileFile(relPath);
  const sf = ts.createSourceFile(relPath, src, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
  let found: string | null = null;
  const visit = (node: ts.Node) => {
    if (found) return;
    if (
      ts.isVariableDeclaration(node) &&
      ts.isIdentifier(node.name) &&
      node.name.text === varName &&
      node.initializer
    ) {
      let expr: ts.Expression = node.initializer;
      if (
        ts.isCallExpression(expr) &&
        ts.isIdentifier(expr.expression) &&
        expr.expression.text === 'useCallback' &&
        expr.arguments.length >= 1
      ) {
        expr = expr.arguments[0];
      }
      found = src.slice(expr.getStart(sf), expr.getEnd());
      return;
    }
    ts.forEachChild(node, visit);
  };
  visit(sf);
  assert.ok(found, `Could not find declaration "${varName}" in ${relPath}`);
  return found;
}

interface PickedImageResult {
  name: string;
  mimeType: string;
  dataBase64: string;
  uri: string;
}

function createChatModal4BHarness(opts: {
  onSendQueuedNow?: (
    sessionId: string,
    queuedId: string,
  ) => Promise<{ session?: ChatSession; userMessage?: ChatMessage }>;
  pickCompressedScreenshot?: () => Promise<PickedImageResult | null>;
}) {
  const sendQueuedSrc = extractConstCallbackSource('src/components/ChatModal.tsx', 'handleSendQueuedNow');
  const pickImgSrc = extractConstCallbackSource('src/components/ChatModal.tsx', 'handlePickImage');

  const source = `
    const MAX_PENDING_IMAGES = 3;
    let sessions = [];
    let detail = null;
    let pendingImgs = [];
    let stalePendingImgsClosure = null;
    const refreshSessions = async () => {};
    const setSessions = (next) => {
      sessions = typeof next === 'function' ? next(sessions) : next;
    };
    const setDetail = (next) => {
      detail = typeof next === 'function' ? next(detail) : next;
    };
    const setPendingImgs = (next) => {
      pendingImgs = typeof next === 'function' ? next(pendingImgs) : next;
    };
    // Wrapper so a test can simulate stale closure on pendingImgs.length while actual state moved ahead.
    const getPendingImgs = () => (stalePendingImgsClosure !== null ? stalePendingImgsClosure : pendingImgs);
    const handleSendQueuedNow = ${sendQueuedSrc};
    const handlePickImage = ${pickImgSrc.replace(/\bpendingImgs\.length\b/g, 'getPendingImgs().length')};

    exports.harness = {
      handleSendQueuedNow,
      handlePickImage,
      getState: () => ({ sessions, detail, pendingImgs }),
      setState: (patch) => {
        if ('sessions' in patch) sessions = patch.sessions;
        if ('detail' in patch) detail = patch.detail;
        if ('pendingImgs' in patch) pendingImgs = patch.pendingImgs;
        if ('stalePendingImgsClosure' in patch) stalePendingImgsClosure = patch.stalePendingImgsClosure;
      },
    };
  `;

  const transpiled = ts.transpileModule(source, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  });

  const mountedRef = { current: true };
  const activeIdRef = { current: '' };
  const listReqSeqRef = { current: 0 };
  const nearBottomRef = { current: false };
  const queueOpInFlightRef = { current: false };
  const pickingImgRef = { current: false };
  const alerts: Array<{ title: string; message?: string }> = [];
  const callbacksRef = {
    current: {
      onSendQueuedNow: opts.onSendQueuedNow,
    },
  };
  const pickCompressedScreenshot =
    opts.pickCompressedScreenshot ?? (async () => null);
  const Alert = {
    alert: (title: string, message?: string) => {
      alerts.push({ title, message });
    },
  };

  const mod: {
    exports: {
      harness?: {
        handleSendQueuedNow: (qid: string) => Promise<void>;
        handlePickImage: () => Promise<void>;
        getState: () => {
          sessions: ChatSession[];
          detail: { session: ChatSession; messages: ChatMessage[]; running?: boolean } | null;
          pendingImgs: Array<{ id: string; name: string }>;
        };
        setState: (patch: Record<string, unknown>) => void;
      };
    };
  } = { exports: {} };

  const runner = vm.runInThisContext(
    `(function(exports, mountedRef, activeIdRef, listReqSeqRef, nearBottomRef, queueOpInFlightRef, pickingImgRef, callbacksRef, pickCompressedScreenshot, Alert) {\n${transpiled.outputText}\n})`,
    { filename: 'ChatModal.wave47.harness.cjs' },
  ) as (...args: unknown[]) => void;

  runner(
    mod.exports,
    mountedRef,
    activeIdRef,
    listReqSeqRef,
    nearBottomRef,
    queueOpInFlightRef,
    pickingImgRef,
    callbacksRef,
    pickCompressedScreenshot,
    Alert,
  );

  assert.ok(mod.exports.harness, 'ChatModal 4B harness must compile');
  return {
    ...mod.exports.harness,
    mountedRef,
    activeIdRef,
    pickingImgRef,
    queueOpInFlightRef,
    alerts,
  };
}

function makeChatSession(id: string, title = `Session ${id}`): ChatSession {
  return {
    id,
    title,
    includeWorkspaceCtx: true,
    createdAt: '2026-12-21T00:00:00Z',
    updatedAt: '2026-12-21T00:00:00Z',
    messageCount: 1,
  };
}

describe('Wave-47 4B: ChatModal cross-session send-now guard & image-picker single-flight/session/cap guards', () => {
  it('declares pickingImgRef and guards handleSendQueuedNow & handlePickImage in ChatModal.tsx', () => {
    const src = readMobileFile('src/components/ChatModal.tsx');
    assert.match(src, /const\s+pickingImgRef\s*=\s*useRef\(false\)/);
  });

  it('handleSendQueuedNow does NOT overwrite detail when user switches to another session mid-flight', async () => {
    const def = createDeferred<{ session?: ChatSession; userMessage?: ChatMessage }>();
    const h = createChatModal4BHarness({
      onSendQueuedNow: () => def.promise,
    });
    const s1 = makeChatSession('s1', 'First');
    const s2 = makeChatSession('s2', 'Second');
    h.activeIdRef.current = 's1';
    h.setState({
      sessions: [s1, s2],
      detail: { session: s1, messages: [] },
    });

    const p = h.handleSendQueuedNow('q-1');
    // User switches to s2 before RPC resolves
    h.activeIdRef.current = 's2';
    h.setState({
      detail: { session: s2, messages: [{ id: 'm-s2', role: 'user', content: 'hi s2', createdAt: '2026-12-21T00:00:01Z' }] },
    });

    def.resolve({
      session: { ...s1, title: 'First (updated)' },
      userMessage: { id: 'm-q1', sessionId: 's1', role: 'user', content: 'queued msg', createdAt: '2026-12-21T00:00:02Z' },
    });
    await p;

    const st = h.getState();
    assert.equal(st.detail?.session.id, 's2', 'active session s2 detail must NOT be overwritten by s1');
    assert.equal(st.detail?.messages.length, 1);
    assert.equal(st.detail?.messages[0].id, 'm-s2');
    assert.equal(
      st.sessions.find(s => s.id === 's1')?.title,
      'First (updated)',
      'sessions list metadata should still refresh for s1',
    );
  });

  it('handleSendQueuedNow updates detail normally when active session matches cur', async () => {
    const s1 = makeChatSession('s1');
    const h = createChatModal4BHarness({
      onSendQueuedNow: async () => ({
        session: s1,
        userMessage: { id: 'm-q1', sessionId: 's1', role: 'user', content: 'from queue', createdAt: '2026-12-21T00:00:02Z' },
      }),
    });
    h.activeIdRef.current = 's1';
    h.setState({
      sessions: [s1],
      detail: { session: s1, messages: [] },
    });

    await h.handleSendQueuedNow('q-1');
    const st = h.getState();
    assert.equal(st.detail?.session.id, 's1');
    assert.equal(st.detail?.running, true);
    assert.equal(st.detail?.messages.length, 1);
    assert.equal(st.detail?.messages[0].id, 'm-q1');
  });

  it('handlePickImage enforces single-flight, drops cross-session picks, and respects MAX_PENDING_IMAGES cap inside updater', async () => {
    let pickCalls = 0;
    let currentDeferred = createDeferred<PickedImageResult | null>();
    const h = createChatModal4BHarness({
      pickCompressedScreenshot: () => {
        pickCalls++;
        return currentDeferred.promise;
      },
    });

    // 1) Single-flight guard prevents concurrent picker invocations
    h.activeIdRef.current = 's1';
    const p1 = h.handlePickImage();
    const p2 = h.handlePickImage();
    assert.equal(pickCalls, 1, 'rapid double-tap must only invoke picker once');
    assert.equal(h.pickingImgRef.current, true);

    // 2) Session switches mid-pick -> picked image must be discarded
    h.activeIdRef.current = 's2';
    currentDeferred.resolve({ name: 'leak.png', mimeType: 'image/png', dataBase64: 'AAA', uri: 'file:///leak.png' });
    await Promise.all([p1, p2]);
    assert.equal(h.pickingImgRef.current, false, 'pickingImgRef must reset in finally');
    assert.equal(h.getState().pendingImgs.length, 0, 'image picked for s1 must not leak into s2');

    // 3) Error path resets pickingImgRef in finally
    currentDeferred = createDeferred<PickedImageResult | null>();
    const pErr = h.handlePickImage();
    currentDeferred.reject(new Error('picker failed'));
    await pErr;
    assert.equal(h.pickingImgRef.current, false, 'pickingImgRef must reset after error');
    assert.equal(h.alerts.length, 1);

    // 4) Stale closure cap race: closure saw 2 images, actual state already has 3 -> updater must NOT append 4th
    currentDeferred = createDeferred<PickedImageResult | null>();
    h.setState({
      pendingImgs: [
        { id: 'i1', name: '1.png' },
        { id: 'i2', name: '2.png' },
        { id: 'i3', name: '3.png' },
      ],
      stalePendingImgsClosure: [
        { id: 'i1', name: '1.png' },
        { id: 'i2', name: '2.png' },
      ],
    });
    const pCap = h.handlePickImage();
    currentDeferred.resolve({ name: '4.png', mimeType: 'image/png', dataBase64: 'BBB', uri: 'file:///4.png' });
    await pCap;
    assert.equal(h.getState().pendingImgs.length, 3, 'pendingImgs must never exceed MAX_PENDING_IMAGES');

    // 5) Normal same-session pick succeeds when under cap
    currentDeferred = createDeferred<PickedImageResult | null>();
    h.setState({
      pendingImgs: [{ id: 'i1', name: '1.png' }],
      stalePendingImgsClosure: null,
    });
    const pOk = h.handlePickImage();
    currentDeferred.resolve({ name: '2.png', mimeType: 'image/png', dataBase64: 'CCC', uri: 'file:///2.png' });
    await pOk;
    assert.equal(h.getState().pendingImgs.length, 2);
    assert.equal(h.getState().pendingImgs[1].name, '2.png');
  });
});

// ---------------------------------------------------------------------------
// Finding 4C: exportFile.ts SSRF IPv6 tunnel/NAT64 & non-standard IPv4 guards
// ---------------------------------------------------------------------------

interface ExportFileMod {
  validateSafeRemoteExportUrl: (rawUrl: string) => string;
  parseFlexibleIpv4Octets: (host: string) => [number, number, number, number] | null;
}

function loadExportFileModule(customURL?: typeof URL): ExportFileMod {
  const src = readMobileFile('src/utils/exportFile.ts');
  const transpiled = ts.transpileModule(src, {
    compilerOptions: {
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2022,
      esModuleInterop: true,
    },
  });

  const customRequire = (specifier: string): unknown => {
    if (specifier === 'react-native') return { Platform: { OS: 'android' } };
    if (specifier === 'expo-file-system') {
      return { cacheDirectory: 'file:///cache/', EncodingType: { Base64: 'base64', UTF8: 'utf8' } };
    }
    if (specifier === 'expo-sharing') return { isAvailableAsync: async () => true, shareAsync: async () => {} };
    if (specifier === 'expo-media-library') {
      return { requestPermissionsAsync: async () => ({ granted: true }), saveToLibraryAsync: async () => {} };
    }
    throw new Error(`Unexpected require in exportFile.ts harness: ${specifier}`);
  };

  const mod: { exports: Record<string, unknown> } = { exports: {} };
  const fn = vm.runInThisContext(
    `(function(exports, require, module, URL) {\n${transpiled.outputText}\n})`,
    { filename: 'exportFile.wave47.cjs' },
  ) as (
    exports: Record<string, unknown>,
    req: (s: string) => unknown,
    m: { exports: Record<string, unknown> },
    urlCtor: typeof URL,
  ) => void;

  fn(mod.exports, customRequire, mod, customURL ?? URL);
  return mod.exports as unknown as ExportFileMod;
}

/**
 * Minimal non-canonicalizing URL shim mimicking Hermes / react-native-url-polyfill
 * where octal, hex, or shorthand IPv4 hostnames remain un-normalized in `parsed.hostname`.
 */
class RawHostURL {
  protocol: string;
  username = '';
  password = '';
  hostname: string;
  private readonly raw: string;

  constructor(raw: string) {
    const m = String(raw).match(/^([a-zA-Z][a-zA-Z0-9+.-]*):\/\/([^/?#]*)(.*)$/);
    if (!m) throw new TypeError('Invalid URL');
    this.protocol = `${m[1].toLowerCase()}:`;
    let authority = m[2];
    const at = authority.lastIndexOf('@');
    if (at >= 0) {
      const creds = authority.slice(0, at);
      const colon = creds.indexOf(':');
      this.username = colon >= 0 ? creds.slice(0, colon) : creds;
      this.password = colon >= 0 ? creds.slice(colon + 1) : '';
      authority = authority.slice(at + 1);
    }
    if (authority.startsWith('[')) {
      const end = authority.indexOf(']');
      if (end < 0) throw new TypeError('Invalid IPv6 URL');
      this.hostname = authority.slice(0, end + 1);
    } else {
      const colon = authority.indexOf(':');
      this.hostname = colon >= 0 ? authority.slice(0, colon) : authority;
    }
    this.raw = raw;
  }

  toString(): string {
    return this.raw;
  }
}

describe('Wave-47 4C: exportFile.ts SSRF IPv6 tunnel/NAT64 & non-standard IPv4 guards', () => {
  it('blocks Local-Use NAT64, 6to4, Teredo, and Discard-Only IPv6 ranges while allowing public IPv6', () => {
    const mod = loadExportFileModule();

    const blockedIpv6 = [
      // 64:ff9b:1::/48 Local-Use NAT64
      'https://[64:ff9b:1::1]/secret.png',
      'https://[64:ff9b:1::93.184.216.34]/secret.png',
      'https://[64:ff9b:1:ffff::1]/secret.png',
      // 2002::/16 6to4
      'https://[2002:7f00:0001::1]/secret.png',
      'https://[2002:0a00:0001::1]/secret.png',
      'https://[2002:c0a8:0101::1]/secret.png',
      // 2001:0000::/32 Teredo
      'https://[2001:0000:4136:e378:8000:63bf:3fff:fdd2]/secret.png',
      'https://[2001::1]/secret.png',
      // 0100::/64 Discard-Only
      'https://[100::1]/secret.png',
      'https://[0100:0:0:0:abcd::1]/secret.png',
    ];
    for (const u of blockedIpv6) {
      assert.throws(() => mod.validateSafeRemoteExportUrl(u), Error, `expected IPv6 SSRF block: ${u}`);
    }

    const allowedIpv6 = [
      'https://[2606:4700:4700::1111]/img.png',
      'https://[2001:4860:4860::8888]/img.png',
      'https://[64:ff9b::93.184.216.34]/img.png',
      'https://[0100:0:0:1::1]/img.png',
    ];
    for (const u of allowedIpv6) {
      assert.doesNotThrow(() => mod.validateSafeRemoteExportUrl(u), `expected public IPv6 allowed: ${u}`);
    }
  });

  it('blocks octal, hex, shorthand 1-3 part IPv4, and malformed numeric hostnames even without URL pre-normalization', () => {
    const rawMod = loadExportFileModule(RawHostURL as unknown as typeof URL);
    const stdMod = loadExportFileModule();

    // Direct WHATWG IPv4 parser checks
    assert.deepEqual(rawMod.parseFlexibleIpv4Octets('0177.0.0.1'), [127, 0, 0, 1]);
    assert.deepEqual(rawMod.parseFlexibleIpv4Octets('0x7f.0.0.1'), [127, 0, 0, 1]);
    assert.deepEqual(rawMod.parseFlexibleIpv4Octets('0x7f.1'), [127, 0, 0, 1]);
    assert.deepEqual(rawMod.parseFlexibleIpv4Octets('127.1'), [127, 0, 0, 1]);
    assert.deepEqual(rawMod.parseFlexibleIpv4Octets('169.254.43518'), [169, 254, 169, 254]);
    assert.deepEqual(rawMod.parseFlexibleIpv4Octets('01200000001'), [10, 0, 0, 1]); // octal 10.0.0.1, NOT decimal 71.135.2.1!
    assert.deepEqual(rawMod.parseFlexibleIpv4Octets('0x5db8d822'), [93, 184, 216, 34]);
    assert.equal(rawMod.parseFlexibleIpv4Octets('0178.0.0.1'), null);
    assert.equal(rawMod.parseFlexibleIpv4Octets('1.2.3.4.5'), null);
    assert.equal(rawMod.parseFlexibleIpv4Octets('127..1'), null);

    const blockedUrls = [
      // Octal
      'https://0177.0.0.1/a.png',
      'https://012.0.0.1/a.png',
      'https://0251.0376.0251.0376/a.png',
      'https://017700000001/a.png',
      'https://01200000001/a.png',
      // Hex
      'https://0x7f.0.0.1/a.png',
      'https://0x7f.0x0.0x0.0x1/a.png',
      'https://0x7f.1/a.png',
      'https://0xa9.0xfe.0xa9fe/a.png',
      'https://0x7f000001/a.png',
      'https://0x0a000001/a.png',
      // Shorthand decimal (1-3 parts)
      'https://127.1/a.png',
      'https://127.0.1/a.png',
      'https://10.1/a.png',
      'https://169.254.43518/a.png',
      'https://192.168.258/a.png',
      'https://2130706433/a.png',
      // Malformed numeric hostnames (fail-closed)
      'https://0178.0.0.1/a.png',
      'https://09.0.0.1/a.png',
      'https://1.2.3.4.5/a.png',
      'https://256.1.1.1/a.png',
      'https://127..1/a.png',
      'https://0x.0.0.1/a.png',
      'https://127.16777216/a.png',
      'https://foo.127/a.png',
    ];

    for (const bad of blockedUrls) {
      assert.throws(
        () => rawMod.validateSafeRemoteExportUrl(bad),
        Error,
        `expected non-canonical URL SSRF block: ${bad}`,
      );
      assert.throws(
        () => stdMod.validateSafeRemoteExportUrl(bad),
        Error,
        `expected standard URL SSRF block: ${bad}`,
      );
    }

    const allowedUrls = [
      'https://cdn.example.com/img.png',
      'https://123.example.com/img.png',
      'https://0x1.example.com/img.png',
      'https://93.184.216.34/assets/pic.png',
      'https://[2606:4700:4700::1111]/img.png',
    ];
    for (const ok of allowedUrls) {
      assert.doesNotThrow(() => rawMod.validateSafeRemoteExportUrl(ok), `expected allowed (raw): ${ok}`);
      assert.doesNotThrow(() => stdMod.validateSafeRemoteExportUrl(ok), `expected allowed (std): ${ok}`);
    }
  });
});

// ---------------------------------------------------------------------------
// Finding 4D: mailboxSync partial multi-part snapshot & WebDAV BFS cap
// ---------------------------------------------------------------------------

function sealSnapshotObject(
  opsKey: Uint8Array,
  spaceId: string,
  epoch: number,
  hostId: string,
  objectKey: string,
  ops: OpChunkEnvelope['ops'],
): Uint8Array {
  const env: OpChunkEnvelope = {
    protocolMajor: 1,
    protocolMinor: 0,
    kind: 'snapshot',
    spaceId,
    epoch,
    hostId,
    createdAt: '2026-12-21T01:00:00Z',
    ops,
  };
  const gz = new Uint8Array(gzipSync(utf8ToBytes(JSON.stringify(env))));
  return encryptSyncObject(opsKey, spaceId, epoch, hostId, objectKey, gz);
}

describe('Wave-47 4D: mailboxSync partial snapshot non-poisoning & WebDAV BFS fail-closed', () => {
  it('throws and refuses to poison cache when the only host has a partially failing multi-part snapshot', async () => {
    const devKeys = generateEd25519Keypair();
    const masterKey = randomBytes(32);
    const spaceId = 'w47-partial-only-host';
    const epoch = 2;
    const hostA = 'desktop-a';
    const subkeys = deriveEpochSubkeys(masterKey, spaceId, epoch);
    const hlc = formatHLC(1766200000000, 1, hostA);

    const part0 = `hosts/${hostA}/snapshots/snap_${hlc}_p000of002.enc`;
    const part1 = `hosts/${hostA}/snapshots/snap_${hlc}_p001of002.enc`;

    const part0Bytes = sealSnapshotObject(subkeys.opsKey, spaceId, epoch, hostA, part0, [
      {
        opId: 'op-a-0',
        hlc,
        hostId: hostA,
        entityType: 'task',
        entityKey: 'local:task-a0',
        field: 'title',
        opKind: 'set',
        valueJson: JSON.stringify('Part 0 Task'),
        createdAt: '2026-12-21T01:00:00Z',
      },
    ]);

    const mockFetch: typeof fetch = async (input, init) => {
      const url = new URL(String(input));
      const method = (init?.method || 'GET').toUpperCase();
      const listPath = `/v1/sync/spaces/${spaceId}/objects`;
      if (method === 'GET' && url.pathname === listPath) {
        return new Response(
          JSON.stringify({
            objects: [
              { key: part0, size: part0Bytes.length },
              { key: part1, size: 128 },
            ],
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        );
      }
      const objPrefix = `${listPath}/`;
      if (method === 'GET' && url.pathname.startsWith(objPrefix)) {
        const key = decodeURIComponent(url.pathname.slice(objPrefix.length));
        if (key === part0) {
          return new Response(part0Bytes as unknown as BodyInit, { status: 200 });
        }
        if (key === part1) {
          return new Response('server error', { status: 500 });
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
        baseUrl: 'https://relay.example.test',
        epochKeyB64: encodeB64Url(masterKey),
        mobileDeviceId: 'mobile-w47',
      },
      devicePriv: devKeys.priv,
      devicePub: devKeys.pub,
      fetchImpl: mockFetch,
    });

    let cacheUpdates = 0;
    await assert.rejects(
      () =>
        client.fetchSnapshotTasks({
          onCacheUpdate: () => {
            cacheUpdates++;
          },
        }),
      /all host snapshots failed/i,
    );
    assert.equal(cacheUpdates, 0, 'must NOT persist cache when all host snapshots fail');
  });

  it('excludes a partially failing host from snapshotKeys, appliedSnapMsByHost, and emitted tasks while keeping healthy hosts', async () => {
    const devKeys = generateEd25519Keypair();
    const masterKey = randomBytes(32);
    const spaceId = 'w47-partial-multi-host';
    const epoch = 3;
    const hostA = 'desktop-a';
    const hostB = 'desktop-b';
    const subkeys = deriveEpochSubkeys(masterKey, spaceId, epoch);

    const hlcA = formatHLC(1766200000000, 1, hostA);
    const hlcB = formatHLC(1766200000000, 2, hostB);

    const aPart0 = `hosts/${hostA}/snapshots/snap_${hlcA}_p000of002.enc`;
    const aPart1 = `hosts/${hostA}/snapshots/snap_${hlcA}_p001of002.enc`;
    const bSnap = `hosts/${hostB}/snapshots/snap_${hlcB}.enc`;

    const aPart0Bytes = sealSnapshotObject(subkeys.opsKey, spaceId, epoch, hostA, aPart0, [
      {
        opId: 'op-a-0',
        hlc: hlcA,
        hostId: hostA,
        entityType: 'task',
        entityKey: 'local:task-a-partial',
        field: 'title',
        opKind: 'set',
        valueJson: JSON.stringify('Partial Host A Task'),
        createdAt: '2026-12-21T01:00:00Z',
      },
    ]);
    // Corrupt ciphertext for aPart1 -> decryption fails
    const aPart1Corrupt = randomBytes(64);

    const bSnapBytes = sealSnapshotObject(subkeys.opsKey, spaceId, epoch, hostB, bSnap, [
      {
        opId: 'op-b-0',
        hlc: hlcB,
        hostId: hostB,
        entityType: 'task',
        entityKey: 'local:task-b-healthy',
        field: 'title',
        opKind: 'set',
        valueJson: JSON.stringify('Healthy Host B Task'),
        createdAt: '2026-12-21T01:00:00Z',
      },
    ]);

    const objects = new Map<string, Uint8Array>([
      [aPart0, aPart0Bytes],
      [aPart1, aPart1Corrupt],
      [bSnap, bSnapBytes],
    ]);

    const mockFetch: typeof fetch = async (input, init) => {
      const url = new URL(String(input));
      const method = (init?.method || 'GET').toUpperCase();
      const listPath = `/v1/sync/spaces/${spaceId}/objects`;
      if (method === 'GET' && url.pathname === listPath) {
        return new Response(
          JSON.stringify({
            objects: Array.from(objects.entries()).map(([key, bytes]) => ({ key, size: bytes.length })),
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        );
      }
      const objPrefix = `${listPath}/`;
      if (method === 'GET' && url.pathname.startsWith(objPrefix)) {
        const key = decodeURIComponent(url.pathname.slice(objPrefix.length));
        const bytes = objects.get(key);
        if (bytes) {
          return new Response(bytes as unknown as BodyInit, { status: 200 });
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
        baseUrl: 'https://relay.example.test',
        epochKeyB64: encodeB64Url(masterKey),
        mobileDeviceId: 'mobile-w47',
      },
      devicePriv: devKeys.priv,
      devicePub: devKeys.pub,
      fetchImpl: mockFetch,
    });

    let savedCache: MailboxSnapshotCursorCache | null = null;
    const res = await client.fetchSnapshotTasks({
      onCacheUpdate: c => {
        savedCache = c;
      },
    });

    assert.deepEqual(res.snapshotKeys, [bSnap], 'failed host partial part0 must be excluded from snapshotKeys');
    assert.deepEqual(
      res.tasks.map(t => t.syncKey),
      ['local:task-b-healthy'],
      'failed host partial tasks must be excluded from emitted tasks',
    );
    assert.ok(savedCache, 'cache should still save healthy host');
    assert.deepEqual(
      (savedCache as MailboxSnapshotCursorCache).snapshotKeys,
      [bSnap],
      'cache snapshotKeys must not include partial host A keys',
    );
  });

  it('WebDAV listObjects BFS throws fail-closed when discovered directories exceed WEBDAV_MAX_BFS_DIRS (512)', async () => {
    const devKeys = generateEd25519Keypair();
    const masterKey = randomBytes(32);
    const spaceId = 'w47-webdav-bfs-cap';
    const baseDavUrl = 'https://dav.example.test/dav/starhelm';

    const buildMultistatus = (items: Array<{ href: string; isDir: boolean; size?: number }>) => {
      const body = items
        .map(it =>
          it.isDir
            ? `<d:response><d:href>${it.href}</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`
            : `<d:response><d:href>${it.href}</d:href><d:propstat><d:prop><d:resourcetype/><d:getcontentlength>${it.size ?? 10}</d:getcontentlength></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`,
        )
        .join('');
      return `<?xml version="1.0" encoding="utf-8"?><d:multistatus xmlns:d="DAV:">${body}</d:multistatus>`;
    };

    const makeClient = (subdirCount: number) =>
      new OfflineMailboxClient({
        config: {
          enabled: true,
          spaceId,
          epoch: 1,
          mailboxKind: 'webdav',
          baseUrl: baseDavUrl,
          epochKeyB64: encodeB64Url(masterKey),
          mobileDeviceId: 'mobile-w47',
        },
        devicePriv: devKeys.priv,
        devicePub: devKeys.pub,
        fetchImpl: async (input, init) => {
          const url = String(input);
          const headers = (init?.headers ?? {}) as Record<string, string>;
          const depth = headers.Depth || headers.depth || '';
          if (depth === 'infinity') {
            return new Response('Forbidden', { status: 403 });
          }
          if (url.endsWith('/hosts/')) {
            const entries: Array<{ href: string; isDir: boolean }> = [
              { href: `/dav/starhelm/spaces/${spaceId}/hosts/`, isDir: true },
            ];
            for (let i = 1; i <= subdirCount; i++) {
              entries.push({
                href: `/dav/starhelm/spaces/${spaceId}/hosts/d${String(i).padStart(3, '0')}/`,
                isDir: true,
              });
            }
            return new Response(buildMultistatus(entries), { status: 207 });
          }
          // Leaf directory response
          const m = url.match(/\/hosts\/(d\d{3})\/$/);
          if (m) {
            const dir = m[1];
            const items: Array<{ href: string; isDir: boolean; size?: number }> = [
              { href: `/dav/starhelm/spaces/${spaceId}/hosts/${dir}/`, isDir: true },
            ];
            if (dir === 'd511') {
              items.push({
                href: `/dav/starhelm/spaces/${spaceId}/hosts/${dir}/snap.enc`,
                isDir: false,
                size: 42,
              });
            }
            return new Response(buildMultistatus(items), { status: 207 });
          }
          return new Response('Not Found', { status: 404 });
        },
      });

    // 512 subdirs + root 'hosts' = 513 dirs > 512 cap -> must throw fail-closed!
    const overflowClient = makeClient(512);
    await assert.rejects(
      () => overflowClient.listObjects('hosts/'),
      /WebDAV 目录数量超过上限，停止截断同步/,
    );

    // 511 subdirs + root 'hosts' = 512 dirs == exact cap -> must succeed without truncation!
    const boundaryClient = makeClient(511);
    const entries = await boundaryClient.listObjects('hosts/');
    assert.deepEqual(
      entries.map(e => e.key),
      ['hosts/d511/snap.enc'],
    );
  });
});
