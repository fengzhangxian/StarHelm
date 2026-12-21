import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import ts from 'typescript';
import { ed25519 } from '@noble/curves/ed25519';
import {
  DIR_SERVER_TO_CLIENT,
  counterNonce,
  decodeB64Url,
  encodeB64Url,
  encryptAesGcm,
  generateX25519Keypair,
  handshakeTranscriptHash,
  randomBytes,
  utf8ToBytes,
} from '../src/crypto/e2ee.ts';
import { ConnectClient, type ActiveSession, type WSEventMessage } from '../src/transport/client.ts';
import {
  clearTaskScreen,
  getTaskScreenSnapshot,
  pushTaskScreenPacket,
  subscribeTaskScreen,
} from '../src/utils/liveStreamStore.ts';
import type { DownloadHandle } from '../src/utils/updater.ts';
import type {
  MobileTaskSummary,
  PairedHostRecord,
  SplitJobSummary,
  UpdateCheckResult,
  UpdateDownloadProgress,
} from '../src/types.ts';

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

async function flushMicrotasks(rounds = 8): Promise<void> {
  for (let i = 0; i < rounds; i++) {
    await Promise.resolve();
  }
}

interface VNode {
  type: unknown;
  props: Record<string, unknown> | null;
  children: unknown[];
}

function makeFakeReact() {
  const createElement = (
    type: unknown,
    props: Record<string, unknown> | null,
    ...children: unknown[]
  ): VNode => ({
    type,
    props,
    children: children.flat(Infinity),
  });
  const Fragment = Symbol('Fragment');
  return {
    createElement,
    Fragment,
    memo: <T,>(fn: T): T => fn,
  };
}

function findNodes(root: unknown, pred: (n: VNode) => boolean, acc: VNode[] = []): VNode[] {
  if (!root || typeof root !== 'object') return acc;
  if (Array.isArray(root)) {
    for (const item of root) findNodes(item, pred, acc);
    return acc;
  }
  const node = root as VNode;
  if ('type' in node && 'children' in node) {
    if (pred(node)) acc.push(node);
    if (Array.isArray(node.children)) {
      for (const ch of node.children) findNodes(ch, pred, acc);
    }
  }
  return acc;
}

function nodeText(node: unknown): string {
  if (node == null || typeof node === 'boolean') return '';
  if (typeof node === 'string' || typeof node === 'number') return String(node);
  if (Array.isArray(node)) return node.map(nodeText).join('');
  if (typeof node === 'object' && 'children' in (node as VNode)) {
    return ((node as VNode).children || []).map(nodeText).join('');
  }
  return '';
}

function extractFunctionDeclSource(relPath: string, fnName: string): string {
  const src = readMobileFile(relPath);
  const sf = ts.createSourceFile(relPath, src, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
  let found: string | null = null;
  const visit = (node: ts.Node) => {
    if (found) return;
    if (ts.isFunctionDeclaration(node) && node.name?.text === fnName) {
      found = src.slice(node.getStart(sf), node.getEnd()).replace(/^export\s+/, '');
      return;
    }
    ts.forEachChild(node, visit);
  };
  visit(sf);
  assert.ok(found, `Could not find function "${fnName}" in ${relPath}`);
  return found;
}

function extractMemoInnerFnSource(relPath: string, constName: string): string {
  const src = readMobileFile(relPath);
  const sf = ts.createSourceFile(relPath, src, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
  let found: string | null = null;
  const visit = (node: ts.Node) => {
    if (found) return;
    if (
      ts.isVariableDeclaration(node) &&
      ts.isIdentifier(node.name) &&
      node.name.text === constName &&
      node.initializer &&
      ts.isCallExpression(node.initializer) &&
      node.initializer.arguments.length >= 1
    ) {
      const arg = node.initializer.arguments[0];
      found = src.slice(arg.getStart(sf), arg.getEnd());
      return;
    }
    ts.forEachChild(node, visit);
  };
  visit(sf);
  assert.ok(found, `Could not find React.memo const "${constName}" in ${relPath}`);
  return found;
}

function compileTsx<T>(code: string, scope: Record<string, unknown>, filename: string): T {
  const transpiled = ts.transpileModule(code, {
    compilerOptions: {
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2022,
      jsx: ts.JsxEmit.React,
    },
  });
  const mod: { exports: { value?: T } } = { exports: {} };
  vm.runInNewContext(
    transpiled.outputText,
    {
      exports: mod.exports,
      module: mod,
      setTimeout,
      clearTimeout,
      Promise,
      Date,
      Math,
      Map,
      Set,
      Array,
      Object,
      Error,
      String,
      Number,
      Boolean,
      ...scope,
    },
    { filename },
  );
  assert.ok(mod.exports.value !== undefined, `Failed to compile ${filename}`);
  return mod.exports.value;
}

function createHooksRuntime() {
  const stateSlots: unknown[] = [];
  const refSlots: Array<{ current: unknown }> = [];
  const memoSlots: Array<{ value: unknown; deps?: unknown[] }> = [];
  const effectSlots: Array<{ deps?: unknown[]; cleanup?: (() => void) | void }> = [];
  const stateSettersLog: Array<{ slot: number; value: unknown }> = [];
  let stateIdx = 0;
  let refIdx = 0;
  let memoIdx = 0;
  let effectIdx = 0;
  let pendingEffects: Array<{ idx: number; fn: () => (() => void) | void; deps?: unknown[] }> = [];

  const depsChanged = (prev?: unknown[], next?: unknown[]) => {
    if (!prev || !next || prev.length !== next.length) return true;
    for (let i = 0; i < prev.length; i++) {
      if (!Object.is(prev[i], next[i])) return true;
    }
    return false;
  };

  const hooks = {
    useState: <T,>(init: T | (() => T)): [T, (next: T | ((prev: T) => T)) => void] => {
      const idx = stateIdx++;
      if (!(idx in stateSlots)) {
        stateSlots[idx] = typeof init === 'function' ? (init as () => T)() : init;
      }
      const setter = (next: T | ((prev: T) => T)) => {
        const val =
          typeof next === 'function' ? (next as (prev: T) => T)(stateSlots[idx] as T) : next;
        stateSlots[idx] = val;
        stateSettersLog.push({ slot: idx, value: val });
      };
      return [stateSlots[idx] as T, setter];
    },
    useRef: <T,>(init: T): { current: T } => {
      const idx = refIdx++;
      if (!refSlots[idx]) refSlots[idx] = { current: init };
      return refSlots[idx] as { current: T };
    },
    useMemo: <T,>(factory: () => T, deps?: unknown[]): T => {
      const idx = memoIdx++;
      const slot = memoSlots[idx];
      if (!slot || depsChanged(slot.deps, deps)) {
        const val = factory();
        memoSlots[idx] = { value: val, deps };
        return val;
      }
      return slot.value as T;
    },
    useCallback: <T,>(fn: T, deps?: unknown[]): T => {
      const idx = memoIdx++;
      const slot = memoSlots[idx];
      if (!slot || depsChanged(slot.deps, deps)) {
        memoSlots[idx] = { value: fn, deps };
        return fn;
      }
      return slot.value as T;
    },
    useEffect: (fn: () => (() => void) | void, deps?: unknown[]) => {
      const idx = effectIdx++;
      const prev = effectSlots[idx];
      if (!prev || depsChanged(prev.deps, deps)) {
        pendingEffects.push({ idx, fn, deps });
      }
    },
  };

  function render<P>(Component: (props: P) => unknown, props: P): unknown {
    stateIdx = 0;
    refIdx = 0;
    memoIdx = 0;
    effectIdx = 0;
    pendingEffects = [];
    const tree = Component(props);
    for (const eff of pendingEffects) {
      const prev = effectSlots[eff.idx];
      if (prev?.cleanup) prev.cleanup();
      const cleanup = eff.fn();
      effectSlots[eff.idx] = { deps: eff.deps, cleanup };
    }
    return tree;
  }

  function unmount() {
    for (const slot of effectSlots) {
      if (slot?.cleanup) slot.cleanup();
    }
  }

  return { hooks, render, unmount, stateSettersLog, stateSlots };
}

const FAKE_THEME = {
  mode: 'dark',
  accent: '#5b8cff',
  accentSoft: '#1a2744',
  accentBorder: '#3b5ca8',
  ok: '#22c55e',
  okSoft: '#13301f',
  okBorder: '#235a38',
  warn: '#f59e0b',
  warnSoft: '#35260e',
  err: '#ef4444',
  errSoft: '#3a1618',
  errBorder: '#7f1d1d',
  text1: '#f8fafc',
  text2: '#cbd5e1',
  text3: '#94a3b8',
  sub: '#1e293b',
  border: '#334155',
  backdropOverlay: 'rgba(0,0,0,0.6)',
  shadowColor: '#000',
  glassBgStrong: '#0f172a',
};

// ---------------------------------------------------------------------------
// 4.1 UpdateModal installRunSeqRef race guard
// ---------------------------------------------------------------------------

describe('Wave-52 T4-1: UpdateModal installRunSeqRef stale run isolation', () => {
  function compileUpdateModal(
    downloadImpl: (
      info: UpdateCheckResult,
      onProgress: (p: UpdateDownloadProgress) => void,
      onHandle: (h: DownloadHandle) => void,
    ) => Promise<void>,
    hapticsLog: string[],
  ) {
    const React = makeFakeReact();
    const rt = createHooksRuntime();
    const src = extractFunctionDeclSource('src/components/UpdateModal.tsx', 'UpdateModal');
    const fn = compileTsx<(props: Record<string, unknown>) => unknown>(
      `${src}\nexports.value = UpdateModal;`,
      {
        React,
        ...rt.hooks,
        Platform: { OS: 'android' },
        Linking: { openURL: () => Promise.resolve() },
        Pressable: 'Pressable',
        ScrollView: 'ScrollView',
        Text: 'Text',
        View: 'View',
        Ionicons: 'Ionicons',
        OverlayPortal: 'OverlayPortal',
        GlassButton: 'GlassButton',
        GlassSurface: 'GlassSurface',
        StarHelmLogo: 'StarHelmLogo',
        MarkdownView: 'MarkdownView',
        RADIUS: { xl: 24, lg: 16, md: 12 },
        Haptics: {
          ImpactFeedbackStyle: { Medium: 'medium' },
          NotificationFeedbackType: { Success: 'success', Error: 'error' },
          impactAsync: async () => {
            hapticsLog.push('impact');
          },
          notificationAsync: async (t: string) => {
            hapticsLog.push(`notify:${t}`);
          },
        },
        downloadAndInstallApk: downloadImpl,
        formatBytes: (n: number) => `${n}B`,
        resolveSafeUpdateReleaseUrl: (u: string) => u,
        styles: new Proxy({}, { get: () => ({}) }),
      },
      'UpdateModal.tsx',
    );
    return { UpdateModal: fn, rt };
  }

  const sampleInfo: UpdateCheckResult = {
    currentVersion: '1.0.0',
    latestVersion: '1.1.0',
    hasUpdate: true,
    releaseUrl: 'https://example.test/release',
    releaseName: 'v1.1.0',
    assetUrl: 'https://example.test/app.apk',
    assetName: 'app.apk',
    assetSize: 1024,
    releaseNotes: 'notes',
    publishedAt: '2026-12-21T00:00:00Z',
  };

  it('start#1 -> cancel -> start#2 -> reject#1 isolates progress, errorMsg, handleRef, installingRef, and cancels late handles', async () => {
    const runs: Array<{
      deferred: ReturnType<typeof createDeferred<void>>;
      onProgress: (p: UpdateDownloadProgress) => void;
      onHandle: (h: DownloadHandle) => void;
    }> = [];
    const hapticsLog: string[] = [];

    const { UpdateModal, rt } = compileUpdateModal((_info, onProgress, onHandle) => {
      const deferred = createDeferred<void>();
      runs.push({ deferred, onProgress, onHandle });
      return deferred.promise;
    }, hapticsLog);

    const baseProps = {
      visible: true,
      theme: FAKE_THEME,
      info: sampleInfo,
      onClose: () => {},
      onIgnoreVersion: () => {},
    };

    const findGlassBtn = (tree: unknown, labelSubstr: string) => {
      const btns = findNodes(
        tree,
        n => n.type === 'GlassButton' && typeof n.props?.label === 'string' && n.props.label.includes(labelSubstr),
      );
      assert.equal(btns.length, 1, `Expected 1 GlassButton matching "${labelSubstr}"`);
      return btns[0];
    };

    // 1. Start #1
    let tree = rt.render(UpdateModal, baseProps);
    const startBtn1 = findGlassBtn(tree, '立即下载并安装');
    const p1 = (startBtn1.props!.onPress as () => Promise<void>)();
    assert.equal(runs.length, 1);

    let h1Cancelled = 0;
    const h1: DownloadHandle = {
      cancel: async () => {
        h1Cancelled++;
      },
    };
    runs[0].onHandle(h1);
    runs[0].onProgress({ stage: 'downloading', percent: 30, downloadedBytes: 300, totalBytes: 1024, message: '下载中 30%' });
    tree = rt.render(UpdateModal, baseProps);

    // 2. Cancel #1
    const cancelBtn1 = findGlassBtn(tree, '取消下载');
    await (cancelBtn1.props!.onPress as () => Promise<void>)();
    assert.equal(h1Cancelled, 1);
    tree = rt.render(UpdateModal, baseProps);

    // 3. Start #2 immediately while #1's promise is still pending
    const startBtn2 = findGlassBtn(tree, '立即下载并安装');
    const p2 = (startBtn2.props!.onPress as () => Promise<void>)();
    assert.equal(runs.length, 2);

    let h2Cancelled = 0;
    const h2: DownloadHandle = {
      cancel: async () => {
        h2Cancelled++;
      },
    };
    runs[1].onHandle(h2);
    runs[1].onProgress({ stage: 'downloading', percent: 65, downloadedBytes: 650, totalBytes: 1024, message: '下载中 65%' });
    tree = rt.render(UpdateModal, baseProps);
    assert.ok(nodeText(tree).includes('下载中 65%'));

    // 4. Stale run #1 emits late progress + late handle + rejects
    runs[0].onProgress({ stage: 'downloading', percent: 99, downloadedBytes: 990, totalBytes: 1024, message: 'STALE_PROGRESS_1' });
    let lateHandle1Cancelled = 0;
    runs[0].onHandle({
      cancel: async () => {
        lateHandle1Cancelled++;
      },
    });
    assert.equal(lateHandle1Cancelled, 1, 'late handle for stale run #1 must be cancelled immediately');

    runs[0].deferred.reject(new Error('STALE_ERR_1'));
    await p1;
    await flushMicrotasks();

    // Verify run #2 state is completely untouched
    tree = rt.render(UpdateModal, baseProps);
    const rendered = nodeText(tree);
    assert.ok(rendered.includes('下载中 65%'), 'run #2 progress must remain intact');
    assert.ok(!rendered.includes('STALE_PROGRESS_1'), 'stale progress must not overwrite run #2');
    assert.ok(!rendered.includes('STALE_ERR_1'), 'stale error must not render errorMsg');
    assert.ok(!hapticsLog.includes('notify:error'), 'stale reject must not fire error haptics');

    // Verify run #1's finally did NOT clear handleRef (cancelling now must cancel h2!)
    const cancelBtn2 = findGlassBtn(tree, '取消下载');
    await (cancelBtn2.props!.onPress as () => Promise<void>)();
    assert.equal(h2Cancelled, 1, 'run #2 handle must still be owned and cancelled cleanly');

    runs[1].deferred.resolve();
    await p2;
  });

  it('slow cancelDownload resolving after start#2 does not wipe run#2 progress, and hide/unmount cancels late handles', async () => {
    const runs: Array<{
      deferred: ReturnType<typeof createDeferred<void>>;
      onProgress: (p: UpdateDownloadProgress) => void;
      onHandle: (h: DownloadHandle) => void;
    }> = [];
    const { UpdateModal, rt } = compileUpdateModal((_info, onProgress, onHandle) => {
      const deferred = createDeferred<void>();
      runs.push({ deferred, onProgress, onHandle });
      return deferred.promise;
    }, []);

    const baseProps = {
      visible: true,
      theme: FAKE_THEME,
      info: sampleInfo,
      onClose: () => {},
      onIgnoreVersion: () => {},
    };

    // Start #1 with slow cancel
    let tree = rt.render(UpdateModal, baseProps);
    const startBtn1 = findNodes(tree, n => n.type === 'GlassButton')[0];
    const p1 = (startBtn1.props!.onPress as () => Promise<void>)();
    const slowCancelDeferred = createDeferred<void>();
    runs[0].onHandle({ cancel: () => slowCancelDeferred.promise });
    runs[0].onProgress({ stage: 'downloading', percent: 20, downloadedBytes: 200, totalBytes: 1024, message: '下载中 20%' });
    tree = rt.render(UpdateModal, baseProps);

    // Click cancel (suspends on slowCancelDeferred)
    const cancelBtn = findNodes(tree, n => n.type === 'GlassButton')[0];
    const cancelPromise = (cancelBtn.props!.onPress as () => Promise<void>)();
    tree = rt.render(UpdateModal, baseProps);

    // Start #2 while cancel#1 is still awaiting handle.cancel()
    const startBtn2 = findNodes(tree, n => n.type === 'GlassButton')[0];
    const p2 = (startBtn2.props!.onPress as () => Promise<void>)();
    runs[1].onProgress({ stage: 'downloading', percent: 45, downloadedBytes: 450, totalBytes: 1024, message: '下载中 45%' });

    // Now slowCancelDeferred finishes
    slowCancelDeferred.resolve();
    await cancelPromise;
    tree = rt.render(UpdateModal, baseProps);
    assert.ok(nodeText(tree).includes('下载中 45%'), 'stale cancelDownload must not clear run #2 progress');

    // Hide modal -> increments installRunSeqRef, late handle from #2 is immediately cancelled
    rt.render(UpdateModal, { ...baseProps, visible: false });
    let lateAfterHideCancelled = 0;
    runs[1].onHandle({
      cancel: async () => {
        lateAfterHideCancelled++;
      },
    });
    assert.equal(lateAfterHideCancelled, 1);

    // Unmount -> rejects do not touch state
    const logLenBeforeUnmount = rt.stateSettersLog.length;
    rt.unmount();
    runs[0].deferred.reject(new Error('late-1'));
    runs[1].deferred.reject(new Error('late-2'));
    await Promise.all([p1, p2]);
    await flushMicrotasks();
    assert.equal(rt.stateSettersLog.length, logLenBeforeUnmount);
  });
});

// ---------------------------------------------------------------------------
// 4.2 ConnectClient stale ws.onmessage & stale pongTimeout isolation
// ---------------------------------------------------------------------------

describe('Wave-52 T4-2: ConnectClient ws.onmessage and sendProbePing guards', () => {
  class ControlledWS {
    static instances: ControlledWS[] = [];
    readyState = 0;
    onopen: (() => void) | null = null;
    onmessage: ((ev: { data: string }) => void) | null = null;
    onclose: (() => void) | null = null;
    onerror: (() => void) | null = null;
    sent: string[] = [];
    closed = false;
    url: string;

    constructor(url: string) {
      this.url = url;
      ControlledWS.instances.push(this);
    }

    openNow() {
      this.readyState = 1;
      this.onopen?.();
    }

    send(data: string) {
      this.sent.push(data);
    }

    close() {
      if (this.readyState === 3) return;
      this.closed = true;
      this.readyState = 3;
      this.onclose?.();
    }
  }

  function makeS2CFrame(sess: ActiveSession, seq: number, ev: WSEventMessage): string {
    const ct = encryptAesGcm(
      sess.s2cKey,
      counterNonce(DIR_SERVER_TO_CLIENT, seq),
      utf8ToBytes(JSON.stringify(ev)),
      utf8ToBytes(sess.sessionId),
    );
    return JSON.stringify({ seq, ciphertext: encodeB64Url(ct) });
  }

  function createClientHarness() {
    ControlledWS.instances = [];
    const devPriv = ed25519.utils.randomPrivateKey();
    const devPub = ed25519.getPublicKey(devPriv);
    const hostPriv = ed25519.utils.randomPrivateKey();
    const hostPub = ed25519.getPublicKey(hostPriv);
    const hostId = 'host-w52-ws';
    let handshakeCount = 0;

    const host: PairedHostRecord = {
      hostId,
      hostName: 'W52-PC',
      hostPubKey: encodeB64Url(hostPub),
      deviceId: 'dev-w52',
      relayUrl: 'https://relay.example.test',
      lastRoutes: [{ kind: 'lan', baseUrl: 'http://192.168.1.50:9900', priority: 1 }],
    };

    const mockFetch: typeof fetch = async (input, init) => {
      const url = String(input);
      if (url.endsWith('/health')) {
        return new Response(JSON.stringify({ ok: true }), { status: 200 });
      }
      if (url.endsWith('/api/handshake')) {
        handshakeCount++;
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
        const hostSignature = encodeB64Url(ed25519.sign(th, hostPriv));
        return new Response(
          JSON.stringify({
            sessionId: `sess-w52-${handshakeCount}`,
            token: `tok-${handshakeCount}`,
            hostXPub: encodeB64Url(hostX.pub),
            hostSignature,
            expiresAtMs: Date.now() + 3600_000,
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        );
      }
      return new Response('not found', { status: 404 });
    };

    const events: WSEventMessage[] = [];
    let revokedCount = 0;
    const client = new ConnectClient({
      host,
      devicePub: devPub,
      devicePriv: devPriv,
      devicePubB64: encodeB64Url(devPub),
      fetchImpl: mockFetch,
      wsCtor: ControlledWS as unknown as typeof WebSocket,
      onEvent: ev => events.push(ev),
      onRevoked: () => {
        revokedCount++;
      },
    });

    return {
      client,
      events,
      getRevokedCount: () => revokedCount,
      getHandshakeCount: () => handshakeCount,
    };
  }

  it('superseded ws.onmessage never mutates lastS2CSeq, clears active pongTimeout, or fires onEvent/onRevoked', async () => {
    const { client, events, getRevokedCount } = createClientHarness();
    const internal = client as unknown as {
      session: ActiveSession | null;
      lastS2CSeq: number;
      lastEventSeq: number;
      pongTimeout: ReturnType<typeof setTimeout> | null;
      sendProbePing: (timeoutMs: number) => Promise<boolean>;
    };

    const sess1 = await client.connect({ force: true });
    const ws1 = ControlledWS.instances[0];
    assert.ok(ws1);
    const savedWs1OnMessage = ws1.onmessage!;
    assert.ok(savedWs1OnMessage);
    ws1.openNow();

    // Deliver normal event seq=1 on ws1
    savedWs1OnMessage({
      data: makeS2CFrame(sess1, 1, { seq: 1, type: 'event', event: 'task:updated', data: { id: 't1' }, tsMs: 1000 }),
    });
    assert.equal(events.length, 1);
    assert.equal(internal.lastS2CSeq, 1);

    // Force reconnect -> creates ws2 with sess2
    const sess2 = await client.connect({ force: true });
    const ws2 = ControlledWS.instances[1];
    assert.ok(ws2);
    ws2.openNow();
    assert.equal(internal.lastS2CSeq, 0);

    // Start a probe ping on ws2 so pongTimeout is armed
    const probe2Promise = internal.sendProbePing(5000);
    assert.ok(internal.pongTimeout, 'ws2 pongTimeout should be armed');
    const armedTimer = internal.pongTimeout;

    // Now stale ws1 delivers late pong, revoked, and event frames (simulating native queued callback)
    savedWs1OnMessage({
      data: makeS2CFrame(sess1, 2, { seq: 0, type: 'pong', tsMs: 2000 }),
    });
    assert.equal(internal.lastS2CSeq, 0, 'stale ws1 pong must not mutate ws2 lastS2CSeq');
    assert.equal(internal.pongTimeout, armedTimer, 'stale ws1 pong must not clear ws2 pongTimeout');

    savedWs1OnMessage({
      data: makeS2CFrame(sess1, 3, { seq: 0, type: 'revoked', tsMs: 2001 }),
    });
    assert.equal(getRevokedCount(), 0, 'stale ws1 revoked must not trigger onRevoked');
    assert.equal(client.getStatus().state, 'connected');

    savedWs1OnMessage({
      data: makeS2CFrame(sess1, 4, { seq: 99, type: 'event', event: 'task:updated', data: { id: 'stale' }, tsMs: 2002 }),
    });
    assert.equal(events.length, 1, 'stale ws1 event must not fire onEvent');
    assert.equal(internal.lastEventSeq, 1, 'stale ws1 event must not advance lastEventSeq');

    // Deliver genuine pong on active ws2 -> resolves probe2 cleanly
    ws2.onmessage!({
      data: makeS2CFrame(sess2, 1, { seq: 0, type: 'pong', tsMs: 3000 }),
    });
    const probe2Ok = await probe2Promise;
    assert.equal(probe2Ok, true);
    assert.equal(internal.lastS2CSeq, 1);

    // Stop client -> subsequent ws2.onmessage and sendProbePing are both ignored
    const savedWs2OnMessage = ws2.onmessage;
    client.stop();
    savedWs2OnMessage?.({
      data: makeS2CFrame(sess2, 2, { seq: 2, type: 'revoked', tsMs: 4000 }),
    });
    assert.equal(getRevokedCount(), 0);
    const stoppedProbe = await internal.sendProbePing(100);
    assert.equal(stoppedProbe, false);
  });

  it('stale sendProbePing pongTimeout callback bails out if ws was replaced or client stopped', async () => {
    const { client, getHandshakeCount } = createClientHarness();
    const internal = client as unknown as {
      ws: ControlledWS | null;
      session: ActiveSession | null;
      pongTimeout: ReturnType<typeof setTimeout> | null;
      sendProbePing: (timeoutMs: number) => Promise<boolean>;
    };

    const sess1 = await client.connect({ force: true });
    const ws1 = ControlledWS.instances[0];
    ws1.openNow();

    // Arm probe ping on ws1 with short timeout (35ms)
    const probe1Promise = internal.sendProbePing(35);
    assert.ok(internal.pongTimeout);

    // Simulate ws1 being superseded by a newer live socket ws2 without clearing ws1's already-queued timeout
    const ws2 = new ControlledWS('ws://192.168.1.50:9900/ws?sid=sess-newer');
    ws2.readyState = 1;
    const newerSess: ActiveSession = {
      ...sess1,
      sessionId: 'sess-newer',
      c2sKey: randomBytes(32),
      s2cKey: randomBytes(32),
    };
    internal.ws = ws2;
    internal.session = newerSess;

    const handshakesBefore = getHandshakeCount();
    const probe1Ok = await probe1Promise;
    assert.equal(probe1Ok, false, 'stale pongTimeout should resolve its own probe promise to false');

    // Wait a tiny bit to ensure no reconnect was triggered
    await new Promise(r => setTimeout(r, 20));
    assert.equal(internal.ws, ws2, 'stale pongTimeout must NOT close or replace ws2');
    assert.equal(ws2.closed, false, 'ws2 must remain open');
    assert.equal(internal.session?.sessionId, 'sess-newer', 'newer session must remain intact');
    assert.equal(getHandshakeCount(), handshakesBefore, 'stale pongTimeout must NOT trigger reconnect');

    client.stop();
  });
});

// ---------------------------------------------------------------------------
// 4.3 SplitWorkbenchScreen toggleSelectAll, clearingFinishedRef, mountedRef
// ---------------------------------------------------------------------------

describe('Wave-52 T4-3: SplitWorkbenchScreen selection, double-tap lock, and mountedRef guards', () => {
  function compileSplitWorkbench(alerts: Array<{ title: string; message?: string }>) {
    const React = makeFakeReact();
    const rt = createHooksRuntime();
    const src = extractMemoInnerFnSource(
      'src/screens/SplitWorkbenchScreen.tsx',
      'SplitWorkbenchScreen',
    );
    const fn = compileTsx<(props: Record<string, unknown>) => unknown>(
      `exports.value = (${src});`,
      {
        React,
        ...rt.hooks,
        Alert: {
          alert: (title: string, message?: string) => {
            alerts.push({ title, message });
          },
        },
        FlatList: 'FlatList',
        Pressable: 'Pressable',
        RefreshControl: 'RefreshControl',
        Text: 'Text',
        TextInput: 'TextInput',
        View: 'View',
        Ionicons: 'Ionicons',
        GlassButton: 'GlassButton',
        GlassSurface: 'GlassSurface',
        GlassSwitch: 'GlassSwitch',
        SplitWorkbenchRowItem: 'SplitWorkbenchRowItem',
        RADIUS: { xl: 24, lg: 16, md: 12 },
        Haptics: {
          NotificationFeedbackType: { Success: 'success', Error: 'error' },
          selectionAsync: async () => {},
          notificationAsync: async () => {},
        },
        isRunningStatus: (st: string) => st === 'queued' || st === 'analyzing' || st === 'running',
        splitRowKeyExtractor: (item: { id: string }) => item.id,
        styles: new Proxy({}, { get: () => ({}) }),
      },
      'SplitWorkbenchScreen.tsx',
    );
    return { SplitWorkbenchScreen: fn, rt };
  }

  function makeTask(id: string, title: string): MobileTaskSummary {
    return {
      id,
      title,
      status: 'inbox',
      priority: 1,
      source: 'local',
      createdAt: '2026-12-21T00:00:00Z',
      updatedAt: '2026-12-21T00:00:00Z',
    };
  }

  function makeJob(taskId: string, status: SplitJobSummary['status']): SplitJobSummary {
    return {
      taskId,
      taskTitle: `Job ${taskId}`,
      status,
      round: 1,
      itemCount: 0,
      updatedAt: '2026-12-21T00:00:00Z',
    };
  }

  it('toggleSelectAll only adds/removes visible selectableUnsplitIds while preserving hidden selections', () => {
    const alerts: Array<{ title: string; message?: string }> = [];
    const { SplitWorkbenchScreen, rt } = compileSplitWorkbench(alerts);

    const tasks = [
      makeTask('t1', 'Alpha Login'),
      makeTask('t2', 'Alpha Profile'),
      makeTask('t3', 'Beta Billing'),
    ];
    const props = {
      theme: FAKE_THEME,
      tasks,
      splitJobs: [],
      online: true,
      refreshing: false,
      hasRepos: false,
      onRefresh: () => {},
      onOpenTaskSplit: () => {},
      onBatchStart: async () => ({ started: [], skipped: [], errors: {} }),
      onMergeStart: async () => {},
      onCancelJob: async () => {},
      onRetryJob: async () => {},
      onDismissJob: async () => {},
      onClearFinished: async () => {},
    };

    // Initial render starts on 'unsplit' tab (splitJobs is empty)
    let tree = rt.render(SplitWorkbenchScreen, props);

    // Select t3 ("Beta Billing") via FlatList renderItem -> SplitWorkbenchRowItem.onToggleSelect
    const flatList = findNodes(tree, n => n.type === 'FlatList')[0];
    const renderItem = flatList.props!.renderItem as (info: { item: { id: string; task: MobileTaskSummary } }) => VNode;
    const rowT3 = renderItem({ item: { id: 't3', task: tasks[2] } });
    (rowT3.props!.onToggleSelect as (id: string) => void)('t3');
    tree = rt.render(SplitWorkbenchScreen, props);

    // Filter search to "Alpha" -> visible rows are [t1, t2], t3 is hidden but selected
    const searchInput = findNodes(tree, n => n.type === 'TextInput')[0];
    (searchInput.props!.onChangeText as (q: string) => void)('Alpha');
    tree = rt.render(SplitWorkbenchScreen, props);
    assert.ok(nodeText(tree).includes('已选 0 条（另有 1 条已隐藏）'));

    // Tap Select All -> should add t1 & t2 while keeping t3 selected
    const selectAllBtn1 = findNodes(
      tree,
      n => n.type === 'Pressable' && nodeText(n).includes('全选 (2)'),
    )[0];
    assert.ok(selectAllBtn1);
    (selectAllBtn1.props!.onPress as () => void)();
    tree = rt.render(SplitWorkbenchScreen, props);
    assert.ok(
      nodeText(tree).includes('已选 2 条（另有 1 条已隐藏）'),
      'Select All must preserve hidden selection t3 while selecting visible t1, t2',
    );

    // Tap Select All again (now allSelected === true) -> should remove ONLY visible t1 & t2, keeping t3!
    const selectAllBtn2 = findNodes(
      tree,
      n => n.type === 'Pressable' && nodeText(n).includes('全选 (2)'),
    )[0];
    (selectAllBtn2.props!.onPress as () => void)();
    tree = rt.render(SplitWorkbenchScreen, props);
    assert.ok(
      nodeText(tree).includes('已选 0 条（另有 1 条已隐藏）'),
      'Deselect All must remove only visible items and keep hidden selection t3',
    );
  });

  it('clearingFinishedRef prevents duplicate RPC on synchronous double-tap', async () => {
    const alerts: Array<{ title: string; message?: string }> = [];
    const { SplitWorkbenchScreen, rt } = compileSplitWorkbench(alerts);

    let clearCalls = 0;
    const clearDeferred = createDeferred<void>();
    const props = {
      theme: FAKE_THEME,
      tasks: [makeTask('t1', 'Task 1')],
      splitJobs: [makeJob('t1', 'done')],
      online: true,
      refreshing: false,
      hasRepos: false,
      onRefresh: () => {},
      onOpenTaskSplit: () => {},
      onBatchStart: async () => ({ started: [], skipped: [], errors: {} }),
      onMergeStart: async () => {},
      onCancelJob: async () => {},
      onRetryJob: async () => {},
      onDismissJob: async () => {},
      onClearFinished: () => {
        clearCalls++;
        return clearDeferred.promise;
      },
    };

    const tree = rt.render(SplitWorkbenchScreen, props);
    const clearBtn = findNodes(
      tree,
      n => n.type === 'Pressable' && nodeText(n).includes('清理已完成'),
    )[0];
    assert.ok(clearBtn, 'Expected 清理已完成 button on queue tab');

    // Synchronous double tap before React re-renders
    const pA = (clearBtn.props!.onPress as () => Promise<void>)();
    const pB = (clearBtn.props!.onPress as () => Promise<void>)();
    assert.equal(clearCalls, 1, 'Double-tapping 清理已完成 must fire only 1 RPC');

    clearDeferred.resolve();
    await Promise.all([pA, pB]);
  });

  it('mountedRef suppresses setState and Alert.alert after unmount across runJobAction, handleClearFinished, handleBatchLaunch, handleMergeLaunch', async () => {
    // 1. Test runJobAction + handleClearFinished on queue tab
    {
      const alerts: Array<{ title: string; message?: string }> = [];
      const { SplitWorkbenchScreen, rt } = compileSplitWorkbench(alerts);
      const cancelDeferred = createDeferred<void>();
      const clearDeferred = createDeferred<void>();
      const jobs = [makeJob('j1', 'analyzing'), makeJob('j2', 'done')];
      const props = {
        theme: FAKE_THEME,
        tasks: [makeTask('j1', 'Run'), makeTask('j2', 'Done')],
        splitJobs: jobs,
        online: true,
        refreshing: false,
        hasRepos: false,
        onRefresh: () => {},
        onOpenTaskSplit: () => {},
        onBatchStart: async () => ({ started: [], skipped: [], errors: {} }),
        onMergeStart: async () => {},
        onCancelJob: () => cancelDeferred.promise,
        onRetryJob: async () => {},
        onDismissJob: async () => {},
        onClearFinished: () => clearDeferred.promise,
      };

      const tree = rt.render(SplitWorkbenchScreen, props);
      const flatList = findNodes(tree, n => n.type === 'FlatList')[0];
      const renderItem = flatList.props!.renderItem as (info: { item: { id: string; job: SplitJobSummary } }) => VNode;
      const row = renderItem({ item: { id: 'j1', job: jobs[0] } });
      const clearBtn = findNodes(
        tree,
        n => n.type === 'Pressable' && nodeText(n).includes('清理已完成'),
      )[0];

      // Start both async actions
      (row.props!.onCancelRowJob as (id: string) => void)('j1');
      (clearBtn.props!.onPress as () => void)();

      // Unmount before promises settle
      rt.unmount();
      const settersCountAtUnmount = rt.stateSettersLog.length;

      cancelDeferred.reject(new Error('cancel-boom'));
      clearDeferred.reject(new Error('clear-boom'));
      await flushMicrotasks();

      assert.equal(
        rt.stateSettersLog.length,
        settersCountAtUnmount,
        'No setState allowed after unmount in runJobAction / handleClearFinished',
      );
      assert.equal(alerts.length, 0, 'No Alert.alert allowed after unmount');
    }

    // 2. Test handleBatchLaunch (resolve) + handleMergeLaunch (reject) after unmount
    for (const mode of ['batch-resolve', 'merge-reject'] as const) {
      const alerts: Array<{ title: string; message?: string }> = [];
      const { SplitWorkbenchScreen, rt } = compileSplitWorkbench(alerts);
      const batchDeferred = createDeferred<{ started: string[]; skipped: string[]; errors: Record<string, string> }>();
      const mergeDeferred = createDeferred<void>();
      const tasks = [makeTask('u1', 'Req 1'), makeTask('u2', 'Req 2')];
      const props = {
        theme: FAKE_THEME,
        tasks,
        splitJobs: [],
        online: true,
        refreshing: false,
        hasRepos: false,
        onRefresh: () => {},
        onOpenTaskSplit: () => {},
        onBatchStart: () => batchDeferred.promise,
        onMergeStart: () => mergeDeferred.promise,
        onCancelJob: async () => {},
        onRetryJob: async () => {},
        onDismissJob: async () => {},
        onClearFinished: async () => {},
      };

      let tree = rt.render(SplitWorkbenchScreen, props);
      const selectAllBtn = findNodes(
        tree,
        n => n.type === 'Pressable' && nodeText(n).includes('全选 (2)'),
      )[0];
      (selectAllBtn.props!.onPress as () => void)();
      tree = rt.render(SplitWorkbenchScreen, props);

      if (mode === 'batch-resolve') {
        const batchBtn = findNodes(
          tree,
          n => n.type === 'GlassButton' && typeof n.props?.label === 'string' && n.props.label.includes('分别拆'),
        )[0];
        assert.ok(batchBtn);
        (batchBtn.props!.onPress as () => void)();
        rt.unmount();
        const settersCountAtUnmount = rt.stateSettersLog.length;
        batchDeferred.resolve({ started: ['u1', 'u2'], skipped: [], errors: {} });
        await flushMicrotasks();
        assert.equal(rt.stateSettersLog.length, settersCountAtUnmount);
        assert.equal(alerts.length, 0);
      } else {
        const mergeBtn = findNodes(
          tree,
          n => n.type === 'GlassButton' && typeof n.props?.label === 'string' && n.props.label.includes('合并拆单'),
        )[0];
        assert.ok(mergeBtn);
        (mergeBtn.props!.onPress as () => void)();
        rt.unmount();
        const settersCountAtUnmount = rt.stateSettersLog.length;
        mergeDeferred.reject(new Error('merge-boom'));
        await flushMicrotasks();
        assert.equal(rt.stateSettersLog.length, settersCountAtUnmount);
        assert.equal(alerts.length, 0);
      }
    }
  });
});

// ---------------------------------------------------------------------------
// 4.4 liveStreamStore dockOnly dirty flush & empty-task no-throttle
// ---------------------------------------------------------------------------

describe('Wave-52 T4-4: liveStreamStore pushTaskScreenPacket dockOnly handling', () => {
  it('flushes pending dirty delta immediately on dockOnly instead of emitting stale preservedText', async () => {
    clearTaskScreen();
    const emitted: Array<{ taskId: string; text: string; updatedAt: number | undefined }> = [];
    const unsub = subscribeTaskScreen(() => {
      emitted.push({ ...getTaskScreenSnapshot() });
    });

    try {
      // Initial screen packet at t=1000
      assert.equal(
        pushTaskScreenPacket('task-dirty', { screen: 'line-1' }, { now: 1000, throttleMs: 300 }),
        true,
      );
      assert.equal(getTaskScreenSnapshot().text, 'line-1');
      assert.equal(emitted.length, 1);

      // Pending delta at t=1100 (within 300ms throttle -> buffered as dirty, timer scheduled)
      assert.equal(
        pushTaskScreenPacket(
          'task-dirty',
          { delta: true, keepLines: 1, tail: 'line-2' },
          { now: 1100, throttleMs: 300 },
        ),
        true,
      );
      assert.equal(getTaskScreenSnapshot().text, 'line-1', 'delta should be throttled initially');
      assert.equal(emitted.length, 1);

      // dockOnly arrives at t=1200 (even while <500ms and while delta is dirty) -> must flush pending delta immediately
      assert.equal(
        pushTaskScreenPacket(
          'task-dirty',
          { dockOnly: true, dockScreen: 'dock-bar' },
          { now: 1200, throttleMs: 300 },
        ),
        true,
      );
      assert.equal(emitted.length, 2);
      assert.deepEqual(getTaskScreenSnapshot(), {
        taskId: 'task-dirty',
        text: 'line-1\nline-2',
        updatedAt: 1200,
      });

      // Verify the earlier scheduled flush timer was cancelled (no stray extra emission)
      await new Promise(r => setTimeout(r, 350));
      assert.equal(emitted.length, 2, 'cancelled flush timer must not emit duplicate snapshot');
    } finally {
      unsub();
      clearTaskScreen();
    }
  });

  it('does NOT throttle the first real screen packet after a dockOnly packet on a newly opened task', () => {
    clearTaskScreen();
    const emitted: Array<{ taskId: string; text: string; updatedAt: number | undefined }> = [];
    const unsub = subscribeTaskScreen(() => {
      emitted.push({ ...getTaskScreenSnapshot() });
    });

    try {
      // 1. Brand-new task receives dockOnly first at t=5000
      assert.equal(
        pushTaskScreenPacket(
          'task-new',
          { dockOnly: true, dockScreen: 'dock-status' },
          { now: 5000, throttleMs: 300 },
        ),
        true,
      );
      assert.equal(emitted.length, 0, 'dockOnly on empty task must not emit empty heartbeat');

      // 2. First real screen packet arrives only 50ms later (<300ms throttle) -> must flush immediately!
      assert.equal(
        pushTaskScreenPacket(
          'task-new',
          { screen: 'hello real terminal' },
          { now: 5050, throttleMs: 300 },
        ),
        true,
      );
      assert.equal(emitted.length, 1);
      assert.deepEqual(getTaskScreenSnapshot(), {
        taskId: 'task-new',
        text: 'hello real terminal',
        updatedAt: 5050,
      });

      // 3. Switching to another task when previous snapshot belongs to task-new: dockOnly must also not throttle
      assert.equal(
        pushTaskScreenPacket(
          'task-second',
          { dockOnly: true, dockScreen: 'dock-2' },
          { now: 6000, throttleMs: 300 },
        ),
        true,
      );
      assert.equal(emitted.length, 1, 'dockOnly for task-second with stale task-new snapshot must not emit');

      assert.equal(
        pushTaskScreenPacket(
          'task-second',
          { screen: 'second task output' },
          { now: 6050, throttleMs: 300 },
        ),
        true,
      );
      assert.equal(emitted.length, 2);
      assert.deepEqual(getTaskScreenSnapshot(), {
        taskId: 'task-second',
        text: 'second task output',
        updatedAt: 6050,
      });

      // 4. Non-dirty existing task still emits heartbeat on dockOnly after >=500ms
      assert.equal(
        pushTaskScreenPacket(
          'task-second',
          { dockOnly: true, dockScreen: 'dock-hb-early' },
          { now: 6400, throttleMs: 300 },
        ),
        true,
      );
      assert.equal(emitted.length, 2, 'heartbeat <500ms should be throttled');

      assert.equal(
        pushTaskScreenPacket(
          'task-second',
          { dockOnly: true, dockScreen: 'dock-hb-ready' },
          { now: 6600, throttleMs: 300 },
        ),
        true,
      );
      assert.equal(emitted.length, 3, 'heartbeat >=500ms on non-empty task should emit');
      assert.deepEqual(getTaskScreenSnapshot(), {
        taskId: 'task-second',
        text: 'second task output',
        updatedAt: 6600,
      });
    } finally {
      unsub();
      clearTaskScreen();
    }
  });
});
