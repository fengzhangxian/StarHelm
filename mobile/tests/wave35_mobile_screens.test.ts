import assert from 'node:assert/strict';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import path from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import { decodeB64Url, encodeB64Url, randomBytes } from '../src/crypto/e2ee.ts';
import {
  pickValidStationIdForPeer,
  resolveEffectiveStationsForPeer,
  resolvePeerRepoEntries,
} from '../src/utils/dispatchHelpers.ts';
import type { MobileSpacePeer, MobileStationOption } from '../src/types.ts';

const require = createRequire(import.meta.url);
const ts = require('typescript') as typeof import('typescript');

const MOBILE_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');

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

function extractExportedFnSource(relPath: string, fnName: string): string {
  const { src, sf } = parseTsx(relPath);
  let found: string | null = null;

  const visit = (node: import('typescript').Node) => {
    if (ts.isFunctionDeclaration(node) && node.name && node.name.text === fnName) {
      const raw = src.slice(node.getStart(sf), node.getEnd());
      found = raw.replace(/^export\s+/, '');
    }
    if (!found) ts.forEachChild(node, visit);
  };

  visit(sf);
  assert.ok(found, `expected to find exported function ${fnName} in ${relPath}`);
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

// ---------------------------------------------------------------------------
// W35-D1: TaskDetailScreen — Double-Submit Ref Guards, Draft Recovery & URL Safety
// ---------------------------------------------------------------------------

describe('W35-D1: TaskDetailScreen double-submit guards, draft recovery & safe external URLs', () => {
  it('declares synchronous ref locks, resets them on task change/unmount, and routes all openURL through openSafeExternalUrl', () => {
    const src = readMobileFile('src/screens/TaskDetailScreen.tsx');
    assert.match(src, /const\s+sendingRef\s*=\s*useRef\(false\)/);
    assert.match(src, /const\s+handoffRef\s*=\s*useRef\(false\)/);
    assert.match(src, /const\s+commentSubmitRef\s*=\s*useRef\(false\)/);
    assert.match(src, /const\s+commentEditRef\s*=\s*useRef\(false\)/);

    const openUrlMatches = src.match(/Linking\.openURL\(/g) || [];
    assert.equal(
      openUrlMatches.length,
      1,
      'TaskDetailScreen must only call Linking.openURL inside openSafeExternalUrl',
    );
    assert.match(src, /openSafeExternalUrl\(task\.sourceUrl\)/);
    assert.match(src, /openSafeExternalUrl\(ch\.yunxiaoUrl\)/);
  });

  it('openSafeExternalUrl allows trimmed http/https URLs with .catch and blocks non-http(s) schemes', async () => {
    const fnSrc = extractExportedFnSource('src/screens/TaskDetailScreen.tsx', 'openSafeExternalUrl');
    const opened: string[] = [];
    let shouldRejectOpen = false;
    const openSafeExternalUrl = compileFn<(raw?: string) => boolean>(
      fnSrc,
      {
        Linking: {
          openURL: (url: string) => {
            opened.push(url);
            return shouldRejectOpen ? Promise.reject(new Error('cannot open')) : Promise.resolve();
          },
        },
      },
      'TaskDetailScreen.openSafeExternalUrl.test.cjs',
    );

    assert.equal(openSafeExternalUrl('https://example.com/task/1'), true);
    assert.equal(openSafeExternalUrl('  http://192.168.1.10:8080/a  '), true);
    assert.equal(openSafeExternalUrl('HTTPS://YUNXIAO.EXAMPLE/item'), true);
    assert.deepEqual(opened, [
      'https://example.com/task/1',
      'http://192.168.1.10:8080/a',
      'HTTPS://YUNXIAO.EXAMPLE/item',
    ]);

    // Rejected Linking.openURL must be swallowed by .catch(() => {})
    shouldRejectOpen = true;
    assert.equal(openSafeExternalUrl('https://example.com/fail-open'), true);
    await flushMicrotasks();

    // Dangerous / unsupported schemes must be blocked without invoking Linking.openURL
    opened.length = 0;
    for (const bad of [
      undefined,
      '',
      '   ',
      'intent://scan/#Intent;scheme=zxing;end',
      'tel:+8613800138000',
      'file:///etc/passwd',
      'javascript:alert(1)',
      'data:text/html,<h1>hi</h1>',
    ]) {
      assert.equal(openSafeExternalUrl(bad), false, `expected ${String(bad)} to be blocked`);
    }
    assert.equal(opened.length, 0);
  });

  it('handleSend blocks same-tick double-taps, recovers draft on false/rejection without clobbering fresh text, and respects task switch', async () => {
    const fnSrc = extractConstFnSource('src/screens/TaskDetailScreen.tsx', 'handleSend');

    const runScenario = (opts: {
      initialInput: string;
      initialImage: { uri: string } | null;
      onSendMessage: (
        text: string,
        mode: 'steer' | 'queue',
        img: { uri: string } | null,
      ) => Promise<boolean | void>;
    }) => {
      let curInput = opts.initialInput;
      let curImage = opts.initialImage;
      const sendingRef = { current: false };
      const lastTaskIdRef = { current: 'task-1' };
      const stickBottomAfterSendRef = { current: false };
      const nearBottomRef = { current: false };
      const alerts: Array<[string, string]> = [];

      const handleSend = compileFn<() => Promise<void>>(
        fnSrc,
        {
          sendingRef,
          input: opts.initialInput,
          image: opts.initialImage,
          online: true,
          busy: false,
          task: { id: 'task-1' },
          isRunning: true,
          sendMode: 'queue',
          activeTab: 'agent',
          setActiveTab: () => {},
          setInput: (val: string | ((prev: string) => string)) => {
            curInput = typeof val === 'function' ? val(curInput) : val;
          },
          setImage: (
            val: { uri: string } | null | ((prev: { uri: string } | null) => { uri: string } | null),
          ) => {
            curImage = typeof val === 'function' ? val(curImage) : val;
          },
          Haptics: {
            ImpactFeedbackStyle: { Light: 'light' },
            impactAsync: () => Promise.resolve(),
          },
          stickBottomAfterSendRef,
          nearBottomRef,
          scheduleUiTimer: () => {},
          lastTaskIdRef,
          scrollRef: { current: { scrollToEnd: () => {} } },
          onSendMessage: opts.onSendMessage,
          Alert: { alert: (t: string, m: string) => alerts.push([t, m]) },
        },
        'TaskDetailScreen.handleSend.test.cjs',
      );

      return {
        handleSend,
        sendingRef,
        lastTaskIdRef,
        stickBottomAfterSendRef,
        alerts,
        getInput: () => curInput,
        setLiveInput: (v: string) => {
          curInput = v;
        },
        getImage: () => curImage,
      };
    };

    // 1) Same-tick double-tap + false return restores draft & unlocks ref
    let sendCalls = 0;
    const defFalse = createDeferred<boolean>();
    const s1 = runScenario({
      initialInput: 'hello agent',
      initialImage: { uri: 'file:///shot.png' },
      onSendMessage: () => {
        sendCalls++;
        return defFalse.promise;
      },
    });
    const p1a = s1.handleSend();
    const p1b = s1.handleSend();
    assert.equal(sendCalls, 1, 'same-tick double-tap must call onSendMessage strictly once');
    assert.equal(s1.sendingRef.current, true);
    assert.equal(s1.getInput(), '');
    assert.equal(s1.getImage(), null);

    defFalse.resolve(false);
    await Promise.all([p1a, p1b]);
    assert.equal(s1.sendingRef.current, false);
    assert.equal(s1.getInput(), 'hello agent', 'draft text must be restored on false return');
    assert.deepEqual(s1.getImage(), { uri: 'file:///shot.png' }, 'draft image must be restored');
    assert.equal(s1.stickBottomAfterSendRef.current, false);
    assert.equal(s1.alerts.length, 0);

    // 2) Rejected onSendMessage restores draft, alerts user, unlocks ref, and does NOT clobber fresh user typing
    const defReject = createDeferred<boolean>();
    const s2 = runScenario({
      initialInput: 'original message',
      initialImage: { uri: 'file:///a.png' },
      onSendMessage: () => defReject.promise,
    });
    const p2 = s2.handleSend();
    // Simulate user already typing fresh text while send is in flight
    s2.setLiveInput('freshly typed text');
    defReject.reject(new Error('transport disconnected'));
    await p2;
    assert.equal(s2.sendingRef.current, false);
    assert.equal(
      s2.getInput(),
      'freshly typed text',
      'must NOT clobber fresh text typed while request was in flight',
    );
    assert.deepEqual(s2.getImage(), { uri: 'file:///a.png' }, 'empty image slot still restored');
    assert.equal(s2.stickBottomAfterSendRef.current, false);
    assert.equal(s2.alerts.length, 1);
    assert.match(s2.alerts[0][1], /transport disconnected/);

    // 3) Task switch while send is in flight must not restore draft or alert for old task
    const defSwitch = createDeferred<boolean>();
    const s3 = runScenario({
      initialInput: 'old task msg',
      initialImage: null,
      onSendMessage: () => defSwitch.promise,
    });
    const p3 = s3.handleSend();
    s3.lastTaskIdRef.current = 'task-2';
    defSwitch.reject(new Error('stale failure'));
    await p3;
    assert.equal(s3.getInput(), '');
    assert.equal(s3.alerts.length, 0);
  });

  it('handleHandoffPress guards double-tap synchronously and catches rejections with Alert.alert', async () => {
    const fnSrc = extractConstFnSource('src/screens/TaskDetailScreen.tsx', 'handleHandoffPress');
    const handoffRef = { current: false };
    const lastTaskIdRef = { current: 'task-1' };
    const alerts: Array<[string, string]> = [];
    const handingStates: boolean[] = [];
    let calls = 0;
    const def = createDeferred<{ ok?: boolean; ownerHostId?: string; ownerHostName?: string }>();

    const handleHandoffPress = compileFn<() => Promise<void>>(
      fnSrc,
      {
        handoffRef,
        handingOff: false,
        busy: false,
        task: { id: 'task-1' },
        lastTaskIdRef,
        spacePeers: [],
        memberAliases: null,
        resolvePeerHostName: () => 'PC-1',
        setHandingOff: (v: boolean) => handingStates.push(v),
        setHandoffBanner: () => {},
        Haptics: {
          ImpactFeedbackStyle: { Medium: 'medium' },
          impactAsync: () => Promise.resolve(),
        },
        Alert: { alert: (t: string, m: string) => alerts.push([t, m]) },
        onHandoffTask: () => {
          calls++;
          return def.promise;
        },
      },
      'TaskDetailScreen.handleHandoffPress.test.cjs',
    );

    const p1 = handleHandoffPress();
    const p2 = handleHandoffPress();
    assert.equal(calls, 1, 'same-tick double-tap must call onHandoffTask strictly once');
    assert.equal(handoffRef.current, true);

    def.reject(new Error('peer rejected handoff'));
    await Promise.all([p1, p2]);
    assert.equal(handoffRef.current, false, 'handoffRef must reset in finally');
    assert.deepEqual(handingStates, [true, false]);
    assert.equal(alerts.length, 1);
    assert.match(alerts[0][1], /peer rejected handoff/);
  });

  it('handleSubmitComment & handleSaveCommentEdit block same-tick double-taps and reset refs in finally', async () => {
    const submitSrc = extractConstFnSource('src/screens/TaskDetailScreen.tsx', 'handleSubmitComment');
    const editSrc = extractConstFnSource('src/screens/TaskDetailScreen.tsx', 'handleSaveCommentEdit');

    const commentSubmitRef = { current: false };
    const commentEditRef = { current: false };
    const lastTaskIdRef = { current: 'task-1' };

    let addCalls = 0;
    const addDef = createDeferred<void>();
    const handleSubmitComment = compileFn<() => Promise<void>>(
      submitSrc,
      {
        commentInput: 'looks good',
        commentSubmitRef,
        online: true,
        commentSubmitting: false,
        task: { id: 'task-1' },
        lastTaskIdRef,
        replyTarget: null,
        Keyboard: { dismiss: () => {} },
        commentInputRef: { current: { blur: () => {} } },
        setCommentSubmitting: () => {},
        setCommentInput: () => {},
        setReplyTarget: () => {},
        Haptics: {
          NotificationFeedbackType: { Success: 'success' },
          notificationAsync: () => Promise.resolve(),
        },
        onAddComment: () => {
          addCalls++;
          return addDef.promise;
        },
      },
      'TaskDetailScreen.handleSubmitComment.test.cjs',
    );

    const c1 = handleSubmitComment();
    const c2 = handleSubmitComment();
    assert.equal(addCalls, 1, 'handleSubmitComment must fire strictly once on double-tap');
    assert.equal(commentSubmitRef.current, true);
    addDef.reject(new Error('network error'));
    await Promise.all([c1, c2]);
    assert.equal(commentSubmitRef.current, false);

    let editCalls = 0;
    const editDef = createDeferred<void>();
    const handleSaveCommentEdit = compileFn<() => Promise<void>>(
      editSrc,
      {
        commentEditRef,
        editingCommentId: 'cmt-1',
        editingCommentText: 'updated text',
        savingCommentEdit: false,
        task: { id: 'task-1' },
        lastTaskIdRef,
        Keyboard: { dismiss: () => {} },
        setSavingCommentEdit: () => {},
        setEditingCommentId: () => {},
        setEditingCommentText: () => {},
        Haptics: {
          NotificationFeedbackType: { Success: 'success' },
          notificationAsync: () => Promise.resolve(),
        },
        onEditComment: () => {
          editCalls++;
          return editDef.promise;
        },
      },
      'TaskDetailScreen.handleSaveCommentEdit.test.cjs',
    );

    const e1 = handleSaveCommentEdit();
    const e2 = handleSaveCommentEdit();
    assert.equal(editCalls, 1, 'handleSaveCommentEdit must fire strictly once on double-tap');
    assert.equal(commentEditRef.current, true);
    editDef.resolve();
    await Promise.all([e1, e2]);
    assert.equal(commentEditRef.current, false);
  });
});

// ---------------------------------------------------------------------------
// W35-D2: DispatchSheet — Fresh Refs in Peer-Offline Fallback & Sync submittingRef Lock
// ---------------------------------------------------------------------------

describe('W35-D2: DispatchSheet fresh refs on peer-offline fallback & synchronous submittingRef lock', () => {
  it('maintains fresh render-time refs and uses them in peer-offline fallback effect', () => {
    const src = readMobileFile('src/components/DispatchSheet.tsx');
    assert.match(src, /const\s+repoCanonicalIdRef\s*=\s*useRef\(repoCanonicalId\)/);
    assert.match(src, /repoCanonicalIdRef\.current\s*=\s*repoCanonicalId/);
    assert.match(src, /const\s+stationsRef\s*=\s*useRef\(stations\)/);
    assert.match(src, /stationsRef\.current\s*=\s*stations/);
    assert.match(src, /const\s+bootstrapHostIdRef\s*=\s*useRef\(bootstrap\?\.hostId\)/);
    assert.match(src, /bootstrapHostIdRef\.current\s*=\s*bootstrap\?\.hostId/);
    assert.match(src, /const\s+submittingRef\s*=\s*useRef\(false\)/);
    assert.match(
      src,
      /if\s*\(!visible\s*\|\|\s*\(prevSubmittingRef\.current\s*&&\s*!submitting\)\)\s*\{\s*submittingRef\.current\s*=\s*false;/,
    );
    assert.match(
      src,
      /resolveDispatchPeerFallback\(\s*spacePeers,\s*targetHostIdRef\.current,\s*bootstrapHostIdRef\.current,?\s*\)/,
    );
  });

  it('applyPeerSelection reads fresh repoCanonicalIdRef & stationsRef so peer-offline fallback clears incompatible repoCanonicalId and picks valid station', () => {
    const fnSrc = extractConstFnSource('src/components/DispatchSheet.tsx', 'applyPeerSelection');

    const freshStations: MobileStationOption[] = [
      { id: 'claude', name: 'Claude', ready: true, defaultModel: 'claude-sonnet' },
      { id: 'codex', name: 'Codex', ready: true, defaultModel: 'gpt-5-codex' },
    ];
    const stationIdRef = { current: 'claude' };
    const repoCanonicalIdRef = { current: 'repo-only-on-peer-a' };
    const stationsRef = { current: freshStations };

    let latestStationId = 'claude';
    let latestModel = 'claude-sonnet';
    let latestRepoCanonicalId = 'repo-only-on-peer-a';

    const applyPeerSelection = compileFn<(peer: MobileSpacePeer | null, currentStationId: string) => void>(
      fnSrc,
      {
        stationsRef,
        stationIdRef,
        repoCanonicalIdRef,
        resolveEffectiveStationsForPeer,
        pickValidStationIdForPeer,
        resolvePeerRepoEntries,
        setStationId: (v: string) => {
          latestStationId = v;
        },
        setSubAgent: () => {},
        setModel: (v: string) => {
          latestModel = v;
        },
        setRepoCanonicalId: (v: string) => {
          latestRepoCanonicalId = v;
        },
      },
      'DispatchSheet.applyPeerSelection.test.cjs',
    );

    // Peer B only supports 'codex' and 'repo-on-peer-b' (NOT 'claude' or 'repo-only-on-peer-a')
    const peerB: MobileSpacePeer = {
      hostId: 'host-b',
      hostName: 'Laptop-B',
      hostPubKey: 'pub-b',
      online: true,
      activeRuns: 0,
      routes: [],
      readyStations: [{ id: 'codex', name: 'Codex', ready: true, defaultModel: 'gpt-5-codex' }],
      repoEntries: [{ canonicalId: 'repo-on-peer-b', name: 'Repo B' }],
    };

    applyPeerSelection(peerB, stationIdRef.current);

    assert.equal(latestStationId, 'codex', 'must switch to valid station from fresh stationsRef');
    assert.equal(stationIdRef.current, 'codex');
    assert.equal(latestModel, 'gpt-5-codex');
    assert.equal(
      latestRepoCanonicalId,
      '',
      'must clear user-selected incompatible repoCanonicalId via fresh repoCanonicalIdRef',
    );
    assert.equal(repoCanonicalIdRef.current, '');

    // When user selects a repo that IS present on peer C, keep it intact
    repoCanonicalIdRef.current = 'repo-shared';
    latestRepoCanonicalId = 'repo-shared';
    const peerC: MobileSpacePeer = {
      hostId: 'host-c',
      hostName: 'Desktop-C',
      hostPubKey: 'pub-c',
      online: true,
      activeRuns: 0,
      routes: [],
      readyStations: [{ id: 'codex', name: 'Codex', ready: true, defaultModel: 'gpt-5-codex' }],
      repoEntries: [{ canonicalId: 'repo-shared', name: 'Shared Repo' }],
    };
    applyPeerSelection(peerC, stationIdRef.current);
    assert.equal(latestRepoCanonicalId, 'repo-shared');
    assert.equal(repoCanonicalIdRef.current, 'repo-shared');
  });

  it('handleDispatch blocks same-tick double-tap synchronously and resets submittingRef on throw or rejected promise', async () => {
    const fnSrc = extractConstFnSource('src/components/DispatchSheet.tsx', 'handleDispatch');

    const submittingRef = { current: false };
    let submitCalls = 0;
    let mode: 'sync_ok' | 'sync_throw' | 'async_reject' = 'sync_ok';

    const handleDispatch = compileFn<() => void>(
      fnSrc,
      {
        tasks: [{ id: 't-1', syncKey: 'local:t-1' }],
        stationId: 'codex',
        submittingRef,
        submitting: false,
        spacePeers: [{ hostId: 'host-a', online: true }],
        targetHostId: 'host-a',
        isBatch: false,
        strategy: 'single',
        subAgent: '',
        model: 'gpt-5',
        effort: '',
        isCrossHost: false,
        repoPath: '/repo',
        repoCanonicalId: '',
        isGitWorkspace: true,
        selectedPeerRepo: null,
        useWorktree: true,
        extraNotes: '',
        Haptics: {
          ImpactFeedbackStyle: { Medium: 'medium' },
          impactAsync: () => Promise.resolve(),
        },
        onSubmit: () => {
          submitCalls++;
          if (mode === 'sync_throw') throw new Error('sync boom');
          if (mode === 'async_reject') return Promise.reject(new Error('async boom'));
          return undefined;
        },
      },
      'DispatchSheet.handleDispatch.test.cjs',
    );

    // 1) Same-tick double-tap invokes onSubmit strictly once
    handleDispatch();
    handleDispatch();
    assert.equal(submitCalls, 1, 'same-tick double-tap must invoke onSubmit strictly once');
    assert.equal(submittingRef.current, true);

    // Reset as useEffect([visible, submitting]) would when submission finishes
    submittingRef.current = false;

    // 2) Synchronous throw resets submittingRef to false
    mode = 'sync_throw';
    handleDispatch();
    assert.equal(submitCalls, 2);
    assert.equal(submittingRef.current, false, 'sync throw must clear submittingRef');

    // 3) Rejected promise clears submittingRef without unhandled rejection
    mode = 'async_reject';
    handleDispatch();
    assert.equal(submitCalls, 3);
    assert.equal(submittingRef.current, true, 'locked while promise is pending');
    await flushMicrotasks();
    assert.equal(submittingRef.current, false, 'rejected promise must clear submittingRef');
  });
});

// ---------------------------------------------------------------------------
// W35-D3: SettingsScreen — Manual Mailbox Validation, Relay URL & Safe Release URL
// ---------------------------------------------------------------------------

describe('W35-D3: SettingsScreen URL/key validation, manual mailbox guard & safe release URL', () => {
  const FALLBACK_RELEASES = 'https://github.com/example/starhelm/releases';

  function loadSettingsHelpers() {
    const isValidHttpUrlSrc = extractExportedFnSource('src/screens/SettingsScreen.tsx', 'isValidHttpUrl');
    const isValidEpochKeyB64Src = extractExportedFnSource(
      'src/screens/SettingsScreen.tsx',
      'isValidEpochKeyB64',
    );
    const resolveSafeReleaseUrlSrc = extractExportedFnSource(
      'src/screens/SettingsScreen.tsx',
      'resolveSafeReleaseUrl',
    );

    const isValidHttpUrl = compileFn<(raw: string) => boolean>(
      isValidHttpUrlSrc,
      {},
      'SettingsScreen.isValidHttpUrl.test.cjs',
    );
    const isValidEpochKeyB64 = compileFn<(raw: string) => boolean>(
      isValidEpochKeyB64Src,
      { decodeB64Url },
      'SettingsScreen.isValidEpochKeyB64.test.cjs',
    );
    const resolveSafeReleaseUrl = compileFn<(releaseUrl?: string | null) => string>(
      resolveSafeReleaseUrlSrc,
      { isValidHttpUrl, RELEASES_PAGE_URL: FALLBACK_RELEASES },
      'SettingsScreen.resolveSafeReleaseUrl.test.cjs',
    );

    return { isValidHttpUrl, isValidEpochKeyB64, resolveSafeReleaseUrl };
  }

  it('isValidHttpUrl and isValidEpochKeyB64 accurately validate HTTP(S) URLs and 32-byte keys', () => {
    const { isValidHttpUrl, isValidEpochKeyB64 } = loadSettingsHelpers();

    // Valid URLs
    assert.equal(isValidHttpUrl('https://relay.example.com'), true);
    assert.equal(isValidHttpUrl('http://192.168.1.50:8080/dav/starhelm'), true);
    assert.equal(isValidHttpUrl('  https://www.fengzx.net/starhelm-relay  '), true);

    // Invalid URLs
    for (const bad of [
      '',
      '   ',
      'ftp://example.com',
      'javascript:alert(1)',
      'intent://evil',
      'https://',
      'https:///missing-host',
      'https://has space.example.com',
      'example.com/no-scheme',
    ]) {
      assert.equal(isValidHttpUrl(bad), false, `expected URL "${bad}" to be invalid`);
    }

    // Valid 32-byte keys (base64url unpadded & standard base64 padded)
    const key32 = randomBytes(32);
    const b64Url32 = encodeB64Url(key32);
    const stdB6432 = Buffer.from(key32).toString('base64');
    assert.equal(isValidEpochKeyB64(b64Url32), true);
    assert.equal(isValidEpochKeyB64(`  ${b64Url32}  `), true);
    assert.equal(isValidEpochKeyB64(stdB6432), true);

    // Invalid keys (wrong byte length, invalid chars, malformed padding)
    assert.equal(isValidEpochKeyB64(''), false);
    assert.equal(isValidEpochKeyB64(encodeB64Url(randomBytes(16))), false);
    assert.equal(isValidEpochKeyB64(encodeB64Url(randomBytes(31))), false);
    assert.equal(isValidEpochKeyB64(encodeB64Url(randomBytes(33))), false);
    assert.equal(isValidEpochKeyB64('not!valid@base64#chars$$$'), false);
    assert.equal(isValidEpochKeyB64(`${b64Url32}==`), false);
  });

  it('handleSaveManualMailbox validates URL/key with Alert.alert and enforces synchronous mbSavingRef lock', async () => {
    const { isValidHttpUrl, isValidEpochKeyB64 } = loadSettingsHelpers();
    const fnSrc = extractConstFnSource('src/screens/SettingsScreen.tsx', 'handleSaveManualMailbox');
    const validKey = encodeB64Url(randomBytes(32));

    const runManualSave = (overrides: {
      mbSpaceId?: string;
      mbBaseUrl?: string;
      mbEpochKey?: string;
      saveDeferred?: ReturnType<typeof createDeferred<void>>;
    }) => {
      const mbSavingRef = { current: false };
      const alerts: Array<[string, string]> = [];
      const feedbacks: Array<{ tone: string; text: string } | null> = [];
      let saveCalls = 0;

      const handleSaveManualMailbox = compileFn<() => Promise<void>>(
        fnSrc,
        {
          mbSavingRef,
          mbSaving: false,
          mbSpaceId: overrides.mbSpaceId ?? 'space-1',
          mbBaseUrl: overrides.mbBaseUrl ?? 'https://relay.example.com/',
          mbEpochKey: overrides.mbEpochKey ?? validKey,
          mbEpoch: '2',
          mbKind: 'relay',
          mbWebdavUser: '',
          mbWebdavPass: '',
          resolvedMobileDeviceId: 'dev-1',
          isValidHttpUrl,
          isValidEpochKeyB64,
          setMbSaving: () => {},
          setMbFeedback: (fb: { tone: string; text: string } | null) => feedbacks.push(fb),
          hydrateMailboxFields: () => {},
          onOfflineMailboxConfigChanged: () => {},
          Alert: { alert: (t: string, m: string) => alerts.push([t, m]) },
          saveOfflineMailboxConfig: () => {
            saveCalls++;
            return overrides.saveDeferred ? overrides.saveDeferred.promise : Promise.resolve();
          },
        },
        'SettingsScreen.handleSaveManualMailbox.test.cjs',
      );

      return {
        handleSaveManualMailbox,
        mbSavingRef,
        alerts,
        feedbacks,
        getSaveCalls: () => saveCalls,
      };
    };

    // 1) Invalid URL rejected with Alert.alert without persisting
    const badUrl = runManualSave({ mbBaseUrl: 'javascript:alert(1)' });
    await badUrl.handleSaveManualMailbox();
    assert.equal(badUrl.getSaveCalls(), 0);
    assert.equal(badUrl.alerts.length, 1);
    assert.equal(badUrl.mbSavingRef.current, false);

    // 2) Invalid 16-byte epoch key rejected with Alert.alert without persisting
    const badKey = runManualSave({ mbEpochKey: encodeB64Url(randomBytes(16)) });
    await badKey.handleSaveManualMailbox();
    assert.equal(badKey.getSaveCalls(), 0);
    assert.equal(badKey.alerts.length, 1);
    assert.equal(badKey.mbSavingRef.current, false);

    // 3) Valid config: same-tick double-tap invokes saveOfflineMailboxConfig strictly once
    const def = createDeferred<void>();
    const okCase = runManualSave({ saveDeferred: def });
    const p1 = okCase.handleSaveManualMailbox();
    const p2 = okCase.handleSaveManualMailbox();
    assert.equal(okCase.getSaveCalls(), 1, 'same-tick double-tap must save strictly once');
    assert.equal(okCase.mbSavingRef.current, true);
    def.resolve();
    await Promise.all([p1, p2]);
    assert.equal(okCase.mbSavingRef.current, false);
    assert.equal(okCase.alerts.length, 0);
  });

  it('handleApplyRelayUrl validates non-empty URL while allowing empty string to clear relay override', () => {
    const { isValidHttpUrl } = loadSettingsHelpers();
    const fnSrc = extractConstFnSource('src/screens/SettingsScreen.tsx', 'handleApplyRelayUrl');

    const runRelayApply = (relayDraft: string) => {
      const alerts: Array<[string, string]> = [];
      const updated: Array<[string, string]> = [];
      const handleApplyRelayUrl = compileFn<() => void>(
        fnSrc,
        {
          activeHost: { hostId: 'host-1' },
          relayDraft,
          isValidHttpUrl,
          Alert: { alert: (t: string, m: string) => alerts.push([t, m]) },
          onUpdateRelayUrl: (hostId: string, url: string) => updated.push([hostId, url]),
        },
        'SettingsScreen.handleApplyRelayUrl.test.cjs',
      );
      handleApplyRelayUrl();
      return { alerts, updated };
    };

    const invalid = runRelayApply('ftp://invalid-relay');
    assert.equal(invalid.updated.length, 0);
    assert.equal(invalid.alerts.length, 1);

    const cleared = runRelayApply('   ');
    assert.equal(cleared.alerts.length, 0);
    assert.deepEqual(cleared.updated, [['host-1', '']]);

    const valid = runRelayApply('  https://relay.example.com/starhelm  ');
    assert.equal(valid.alerts.length, 0);
    assert.deepEqual(valid.updated, [['host-1', 'https://relay.example.com/starhelm']]);
  });

  it('resolveSafeReleaseUrl enforces http/https with RELEASES_PAGE_URL fallback and SettingsScreen attaches .catch to Linking.openURL', () => {
    const { resolveSafeReleaseUrl } = loadSettingsHelpers();
    assert.equal(
      resolveSafeReleaseUrl('  https://github.com/org/repo/releases/tag/v2.0.0  '),
      'https://github.com/org/repo/releases/tag/v2.0.0',
    );
    assert.equal(resolveSafeReleaseUrl('javascript:alert(1)'), FALLBACK_RELEASES);
    assert.equal(resolveSafeReleaseUrl('intent://evil'), FALLBACK_RELEASES);
    assert.equal(resolveSafeReleaseUrl('file:///etc/hosts'), FALLBACK_RELEASES);
    assert.equal(resolveSafeReleaseUrl(''), FALLBACK_RELEASES);
    assert.equal(resolveSafeReleaseUrl(undefined), FALLBACK_RELEASES);

    const src = readMobileFile('src/screens/SettingsScreen.tsx');
    assert.match(
      src,
      /Linking\.openURL\(resolveSafeReleaseUrl\(updateInfo\?\.releaseUrl\)\)\.catch\(\(\)\s*=>\s*\{\}\)/,
    );
  });
});
