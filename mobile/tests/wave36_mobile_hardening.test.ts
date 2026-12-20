import assert from 'node:assert/strict';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import path from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import { THEMES } from '../src/theme.ts';
import type { ChatSession, ChatSessionDetail, CodeReviewItem } from '../src/types.ts';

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
    if (found) return;
    if (
      ts.isVariableDeclaration(node) &&
      ts.isIdentifier(node.name) &&
      node.name.text === varName &&
      node.initializer
    ) {
      let expr: import('typescript').Expression = node.initializer;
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
  assert.ok(found, `expected to find const ${varName} in ${relPath}`);
  return found;
}

function extractJsxPropSource(
  relPath: string,
  tagName: string,
  propName: string,
  predicate?: (attrsText: string) => boolean,
): string {
  const { src, sf } = parseTsx(relPath);
  let found: string | null = null;

  const inspectAttributes = (attrs: import('typescript').JsxAttributes) => {
    const attrsText = src.slice(attrs.getStart(sf), attrs.getEnd());
    if (predicate && !predicate(attrsText)) return;
    for (const prop of attrs.properties) {
      if (ts.isJsxAttribute(prop) && ts.isIdentifier(prop.name) && prop.name.text === propName) {
        if (!prop.initializer) {
          found = 'true';
        } else if (ts.isJsxExpression(prop.initializer) && prop.initializer.expression) {
          found = src.slice(
            prop.initializer.expression.getStart(sf),
            prop.initializer.expression.getEnd(),
          );
        } else {
          found = src.slice(prop.initializer.getStart(sf), prop.initializer.getEnd());
        }
        return;
      }
    }
  };

  const visit = (node: import('typescript').Node) => {
    if (found) return;
    if (ts.isJsxSelfClosingElement(node) && node.tagName.getText(sf) === tagName) {
      inspectAttributes(node.attributes);
    } else if (ts.isJsxOpeningElement(node) && node.tagName.getText(sf) === tagName) {
      inspectAttributes(node.attributes);
    }
    if (!found) ts.forEachChild(node, visit);
  };

  visit(sf);
  assert.ok(found, `expected <${tagName} ${propName}={...}> in ${relPath}`);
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

function makeCR(id: string, status: CodeReviewItem['status'] = 'reviewing'): CodeReviewItem {
  return {
    id,
    repoName: 'starhelm',
    localId: id.replace(/\D/g, '') || '1',
    title: `MR ${id}`,
    displayTitle: `MR ${id}`,
    summary: '',
    status,
    findings: [],
  };
}

function makeSession(id: string, title = `Session ${id}`): ChatSession {
  return {
    id,
    title,
    includeWorkspaceCtx: true,
    createdAt: '2026-12-20T00:00:00Z',
    updatedAt: '2026-12-20T00:00:00Z',
  };
}

// ---------------------------------------------------------------------------
// W36-D1: CodeReviewDetailScreen + App.tsx stale-nav resurrection & guards
// ---------------------------------------------------------------------------

describe('W36-D1: CodeReviewDetailScreen + App.tsx stale-nav resurrection & offline/double-tap guards', () => {
  it('declares crActionInFlightRef and synchronously clears selectedCRIdRef in handleCloseCRDetail', () => {
    const appSrc = readMobileFile('App.tsx');
    assert.match(appSrc, /const\s+crActionInFlightRef\s*=\s*useRef\(false\)/);
    const closeSrc = extractConstFnSource('App.tsx', 'handleCloseCRDetail');
    assert.match(closeSrc, /selectedCRIdRef\.current\s*=\s*null/);
  });

  it('prevents Back nav from resurrecting selectedCR during onRerun and prevents MR-B overwrite during onStop', async () => {
    const onRerunSrc = extractJsxPropSource('App.tsx', 'CodeReviewDetailScreen', 'onRerun');
    const onStopSrc = extractJsxPropSource('App.tsx', 'CodeReviewDetailScreen', 'onStop');

    const crA = makeCR('cr-1', 'awaiting_confirm');
    const crAUpdated = makeCR('cr-1', 'queued');
    const crB = makeCR('cr-2', 'reviewing');

    const rerunDef = createDeferred<{ items?: CodeReviewItem[]; item?: CodeReviewItem }>();
    const stopDef = createDeferred<{ items?: CodeReviewItem[]; item?: CodeReviewItem }>();

    const selectedCRIdRef: { current: string | null } = { current: crA.id };
    const crActionInFlightRef = { current: false };
    const setSelectedCRCalls: Array<CodeReviewItem | null> = [];
    const setCodeReviewsCalls: CodeReviewItem[][] = [];
    const alerts: Array<{ title: string; msg: string }> = [];
    const rpcCalls: Array<{ method: string; params: unknown }> = [];

    const clientRef = {
      current: {
        call: (method: string, params: unknown) => {
          rpcCalls.push({ method, params });
          if (method === 'mobile.rerunCodeReview') return rerunDef.promise;
          if (method === 'mobile.stopCodeReview') return stopDef.promise;
          throw new Error(`unexpected method ${method}`);
        },
      },
    };

    const makeBindings = (selectedCR: CodeReviewItem) => ({
      clientRef,
      selectedCR,
      selectedCRIdRef,
      crActionInFlightRef,
      busy: false,
      setBusy: () => {},
      setCodeReviews: (items: CodeReviewItem[]) => setCodeReviewsCalls.push(items),
      setSelectedCR: (next: CodeReviewItem | null) => setSelectedCRCalls.push(next),
      Alert: { alert: (title: string, msg: string) => alerts.push({ title, msg }) },
    });

    // 1. User presses Back while onRerun is in flight -> selectedCR must NOT be resurrected
    const onRerun = compileFn<(extra?: string) => Promise<void>>(
      onRerunSrc,
      makeBindings(crA),
      'App.onRerun.test.cjs',
    );
    const pRerun1 = onRerun('check locks');
    // Same-tick double tap must be blocked by crActionInFlightRef even while busy closure is still false
    const pRerun2 = onRerun('duplicate');
    assert.equal(rpcCalls.length, 1);
    assert.equal(crActionInFlightRef.current, true);

    selectedCRIdRef.current = null; // user pressed Back
    rerunDef.resolve({ items: [crAUpdated, crB], item: crAUpdated });
    await Promise.all([pRerun1, pRerun2]);

    assert.equal(crActionInFlightRef.current, false);
    assert.equal(setCodeReviewsCalls.length, 1);
    assert.equal(setSelectedCRCalls.length, 0, 'Back navigation must not resurrect CodeReviewDetailScreen');
    assert.equal(alerts.length, 0);

    // 2. User switches to MR-B while MR-A onStop is in flight -> MR-B must NOT be overwritten
    selectedCRIdRef.current = crA.id;
    const onStop = compileFn<() => Promise<void>>(
      onStopSrc,
      makeBindings(crA),
      'App.onStop.test.cjs',
    );
    const pStop = onStop();
    assert.equal(crActionInFlightRef.current, true);
    selectedCRIdRef.current = crB.id; // user navigated to MR-B
    stopDef.resolve({ items: [crA, crB], item: makeCR('cr-1', 'awaiting_confirm') });
    await pStop;

    assert.equal(crActionInFlightRef.current, false);
    assert.equal(setSelectedCRCalls.length, 0, 'MR-A stop response must not overwrite MR-B');

    // 3. When user stays on MR-A, setSelectedCR IS updated
    const stayDef = createDeferred<{ items?: CodeReviewItem[]; item?: CodeReviewItem }>();
    selectedCRIdRef.current = crA.id;
    const stayBindings = {
      ...makeBindings(crA),
      clientRef: {
        current: {
          call: () => stayDef.promise,
        },
      },
    };
    const onStopStay = compileFn<() => Promise<void>>(onStopSrc, stayBindings, 'App.onStopStay.test.cjs');
    const pStay = onStopStay();
    stayDef.resolve({ items: [crAUpdated], item: crAUpdated });
    await pStay;
    assert.equal(setSelectedCRCalls.length, 1);
    assert.equal(setSelectedCRCalls[0]?.id, crA.id);
    assert.equal(setSelectedCRCalls[0]?.status, 'queued');
  });

  it('prevents MR-A onDismiss and onDelete from closing MR-B after switching, and enforces crActionInFlightRef', async () => {
    const onDismissSrc = extractJsxPropSource('App.tsx', 'CodeReviewDetailScreen', 'onDismiss');
    const onDeleteSrc = extractJsxPropSource('App.tsx', 'CodeReviewDetailScreen', 'onDelete');

    const crA = makeCR('cr-10', 'awaiting_confirm');
    const crB = makeCR('cr-20', 'awaiting_confirm');

    const selectedCRIdRef: { current: string | null } = { current: crA.id };
    const crActionInFlightRef = { current: false };
    let closeCalls = 0;
    const rpcMethods: string[] = [];
    let currentDef = createDeferred<{ items?: CodeReviewItem[] }>();

    const bindings = {
      clientRef: {
        current: {
          call: (method: string) => {
            rpcMethods.push(method);
            return currentDef.promise;
          },
        },
      },
      selectedCR: crA,
      selectedCRIdRef,
      crActionInFlightRef,
      busy: false,
      setBusy: () => {},
      setCodeReviews: () => {},
      handleCloseCRDetail: () => {
        closeCalls++;
        selectedCRIdRef.current = null;
      },
      Alert: { alert: () => {} },
    };

    const onDismiss = compileFn<() => Promise<void>>(onDismissSrc, bindings, 'App.onDismiss.test.cjs');
    const onDelete = compileFn<() => Promise<void>>(onDeleteSrc, bindings, 'App.onDelete.test.cjs');

    // Cross-action same-tick lock: onDismiss blocks concurrent onDelete
    const pDismiss = onDismiss();
    const pBlockedDelete = onDelete();
    assert.deepEqual(rpcMethods, ['mobile.dismissCodeReview']);
    assert.equal(crActionInFlightRef.current, true);

    // Switch to MR-B before dismiss completes -> must NOT close MR-B
    selectedCRIdRef.current = crB.id;
    currentDef.resolve({ items: [crB] });
    await Promise.all([pDismiss, pBlockedDelete]);
    assert.equal(crActionInFlightRef.current, false);
    assert.equal(closeCalls, 0, 'MR-A onDismiss must not close MR-B');

    // Now test onDelete while switching to MR-B -> must NOT close MR-B
    selectedCRIdRef.current = crA.id;
    currentDef = createDeferred<{ items?: CodeReviewItem[] }>();
    const pDel = onDelete();
    selectedCRIdRef.current = crB.id;
    currentDef.resolve({ items: [crB] });
    await pDel;
    assert.equal(closeCalls, 0, 'MR-A onDelete must not close MR-B');

    // Staying on MR-A -> onDelete DOES call handleCloseCRDetail()
    selectedCRIdRef.current = crA.id;
    currentDef = createDeferred<{ items?: CodeReviewItem[] }>();
    const pDelStay = onDelete();
    currentDef.resolve({ items: [crB] });
    await pDelStay;
    assert.equal(closeCalls, 1);
    assert.equal(crActionInFlightRef.current, false);

    // Rejection resets crActionInFlightRef
    selectedCRIdRef.current = crA.id;
    currentDef = createDeferred<{ items?: CodeReviewItem[] }>();
    const pDelFail = onDelete();
    currentDef.reject(new Error('network down'));
    await pDelFail;
    assert.equal(crActionInFlightRef.current, false);
  });

  it('disables Stop, Rerun Start, Overflow Dismiss, and Overflow Delete buttons when !online || submitting and guards press handlers', () => {
    const file = 'src/screens/CodeReviewDetailScreen.tsx';

    const buttonSpecs: Array<{ labelMatch: string; name: string }> = [
      { labelMatch: 'label="停止"', name: 'Stop button' },
      { labelMatch: '开始重评', name: 'Rerun sheet Start button' },
      { labelMatch: 'label="忽略此 MR"', name: 'Overflow Dismiss button' },
      { labelMatch: 'label="删除本地记录"', name: 'Overflow Delete button' },
    ];

    for (const spec of buttonSpecs) {
      const disabledExpr = extractJsxPropSource(file, 'GlassButton', 'disabled', attrs =>
        attrs.includes(spec.labelMatch),
      );
      assert.match(
        disabledExpr,
        /!online\s*\|\|\s*submitting|submitting\s*\|\|\s*!online/,
        `${spec.name} must disable on !online || submitting`,
      );
      const onPressExpr = extractJsxPropSource(file, 'GlassButton', 'onPress', attrs =>
        attrs.includes(spec.labelMatch),
      );
      assert.match(
        onPressExpr,
        /if\s*\(\s*!online\s*\|\|\s*submitting\s*\)\s*return/,
        `${spec.name} onPress must guard !online || submitting`,
      );
    }
  });
});

// ---------------------------------------------------------------------------
// W36-D2: ChatModal cross-host remount & turn/message action guards
// ---------------------------------------------------------------------------

describe('W36-D2: ChatModal cross-host remount & turn/message action guards', () => {
  it('keys ConnectedChatModal by activeHost?.hostId || "none" in App.tsx', () => {
    const keyExpr = extractJsxPropSource('App.tsx', 'ConnectedChatModal', 'key');
    assert.equal(keyExpr.replace(/\s+/g, ' ').trim(), "activeHost?.hostId || 'none'");
  });

  it('declares stoppingRef and msgActionInFlightRef in ChatModal.tsx', () => {
    const src = readMobileFile('src/components/ChatModal.tsx');
    assert.match(src, /const\s+stoppingRef\s*=\s*useRef\(false\)/);
    assert.match(src, /const\s+msgActionInFlightRef\s*=\s*useRef\(false\)/);
  });

  it('enforces sync double-tap suppression, offline guards, and mountedRef guards on ChatModal actions', async () => {
    const file = 'src/components/ChatModal.tsx';
    const handleStopSrc = extractConstFnSource(file, 'handleStop');
    const handleConvertTaskSrc = extractConstFnSource(file, 'handleConvertTask');
    const handleRegenerateSrc = extractConstFnSource(file, 'handleRegenerate');
    const updateMetaPatchSrc = extractConstFnSource(file, 'updateMetaPatch');
    const handleCommitRenameSrc = extractConstFnSource(file, 'handleCommitRename');

    let online = true;
    let activeId = 'sess-1';
    let renameText = 'New Title';
    const mountedRef = { current: true };
    const activeIdRef = { current: 'sess-1' };
    const stoppingRef = { current: false };
    const msgActionInFlightRef = { current: false };
    const alerts: Array<{ title: string; msg?: string }> = [];
    const rpcLog: string[] = [];
    let draftStationId = '';
    let detailUpdates = 0;
    let sessionUpdates = 0;
    let fetchDetailCalls = 0;

    let stopDef = createDeferred<void>();
    let convertDef = createDeferred<{ task?: { id: string } }>();
    let regenDef = createDeferred<void>();
    let updateDef = createDeferred<ChatSession>();

    const callbacksRef = {
      current: {
        onStopTurn: (id: string) => {
          rpcLog.push(`stop:${id}`);
          return stopDef.promise;
        },
        onConvertToTask: (sid: string, mid: string) => {
          rpcLog.push(`convert:${sid}:${mid}`);
          return convertDef.promise;
        },
        onRegenerateMessage: (sid: string, mid: string) => {
          rpcLog.push(`regen:${sid}:${mid}`);
          return regenDef.promise;
        },
        onUpdateSession: (patch: Record<string, unknown>) => {
          rpcLog.push(`update:${String(patch.id)}`);
          return updateDef.promise;
        },
      },
    };

    const buildHandlers = () => {
      const common = {
        online,
        activeId,
        renameText,
        mountedRef,
        activeIdRef,
        stopping: false,
        stoppingRef,
        msgActionInFlightRef,
        callbacksRef,
        setStopping: () => {},
        setDraftStationId: (v: string) => { draftStationId = v; },
        setDraftRepoPath: () => {},
        setDraftIncludeCtx: () => {},
        setRenamingId: () => {},
        setSessions: (fn: (prev: ChatSession[]) => ChatSession[]) => {
          sessionUpdates++;
          fn([makeSession('sess-1')]);
        },
        setDetail: (fn: (prev: ChatSessionDetail | null) => ChatSessionDetail | null) => {
          detailUpdates++;
          fn({ session: makeSession('sess-1'), messages: [], running: true });
        },
        fetchDetailSafe: async () => {
          fetchDetailCalls++;
        },
        onClose: () => {},
        onJumpToTask: () => {},
        Haptics: {
          notificationAsync: () => Promise.resolve(),
          impactAsync: () => Promise.resolve(),
          NotificationFeedbackType: { Success: 'success' },
          ImpactFeedbackStyle: { Light: 'light' },
        },
        Alert: {
          alert: (title: string, msg?: string) => alerts.push({ title, msg }),
        },
      };
      return {
        handleStop: compileFn<() => Promise<void>>(handleStopSrc, common, 'ChatModal.handleStop.cjs'),
        handleConvertTask: compileFn<(msgId: string) => Promise<void>>(
          handleConvertTaskSrc,
          common,
          'ChatModal.handleConvertTask.cjs',
        ),
        handleRegenerate: compileFn<(msgId: string) => Promise<void>>(
          handleRegenerateSrc,
          common,
          'ChatModal.handleRegenerate.cjs',
        ),
        updateMetaPatch: compileFn<(patch: Record<string, unknown>) => Promise<void>>(
          updateMetaPatchSrc,
          common,
          'ChatModal.updateMetaPatch.cjs',
        ),
        handleCommitRename: compileFn<(sessId: string) => Promise<void>>(
          handleCommitRenameSrc,
          common,
          'ChatModal.handleCommitRename.cjs',
        ),
      };
    };

    // 1. Offline blocks all remote mutations, but local blank-draft updateMetaPatch still works
    online = false;
    activeId = 'sess-1';
    let h = buildHandlers();
    await h.handleStop();
    await h.handleConvertTask('m1');
    await h.handleRegenerate('m1');
    await h.updateMetaPatch({ stationId: 'st-1' });
    await h.handleCommitRename('sess-1');
    assert.deepEqual(rpcLog, [], 'offline must block all remote chat actions');

    activeId = '';
    h = buildHandlers();
    await h.updateMetaPatch({ stationId: 'st-local' });
    assert.equal(draftStationId, 'st-local', 'blank draft patch must still work offline');

    // 2. Online same-tick double-tap suppression on handleStop
    online = true;
    activeId = 'sess-1';
    h = buildHandlers();
    const pStop1 = h.handleStop();
    const pStop2 = h.handleStop();
    assert.deepEqual(rpcLog, ['stop:sess-1']);
    assert.equal(stoppingRef.current, true);
    stopDef.resolve();
    await Promise.all([pStop1, pStop2]);
    assert.equal(stoppingRef.current, false);
    assert.equal(detailUpdates, 1);

    // 3. Same-tick double-tap suppression across handleConvertTask & handleRegenerate
    rpcLog.length = 0;
    const pConv1 = h.handleConvertTask('m1');
    const pConv2 = h.handleConvertTask('m1');
    const pRegenBlocked = h.handleRegenerate('m1');
    assert.deepEqual(rpcLog, ['convert:sess-1:m1']);
    assert.equal(msgActionInFlightRef.current, true);
    convertDef.resolve({ task: { id: 't-1' } });
    await Promise.all([pConv1, pConv2, pRegenBlocked]);
    assert.equal(msgActionInFlightRef.current, false);
    assert.equal(alerts.length, 1);

    // 4. Unmounted mid-flight suppresses post-await state updates and Alert.alert on success AND error
    alerts.length = 0;
    detailUpdates = 0;
    sessionUpdates = 0;
    fetchDetailCalls = 0;

    // 4a: handleStop fails after unmount
    stopDef = createDeferred<void>();
    mountedRef.current = true;
    const pStopUnmount = h.handleStop();
    mountedRef.current = false;
    stopDef.reject(new Error('host switched'));
    await pStopUnmount;
    assert.equal(stoppingRef.current, false);
    assert.equal(alerts.length, 0);

    // 4b: handleConvertTask resolves after unmount
    convertDef = createDeferred<{ task?: { id: string } }>();
    mountedRef.current = true;
    const pConvUnmount = h.handleConvertTask('m2');
    mountedRef.current = false;
    convertDef.resolve({ task: { id: 't-2' } });
    await pConvUnmount;
    assert.equal(msgActionInFlightRef.current, false);
    assert.equal(alerts.length, 0);

    // 4c: handleRegenerate resolves after unmount -> must NOT call fetchDetailSafe
    regenDef = createDeferred<void>();
    mountedRef.current = true;
    const pRegenUnmount = h.handleRegenerate('m2');
    mountedRef.current = false;
    regenDef.resolve();
    await pRegenUnmount;
    assert.equal(msgActionInFlightRef.current, false);
    assert.equal(fetchDetailCalls, 0);

    // 4d: handleCommitRename fails after unmount -> must NOT alert
    updateDef = createDeferred<ChatSession>();
    mountedRef.current = true;
    const pRenUnmount = h.handleCommitRename('sess-1');
    mountedRef.current = false;
    updateDef.reject(new Error('disconnected'));
    await pRenUnmount;
    assert.equal(msgActionInFlightRef.current, false);
    assert.equal(sessionUpdates, 0);
    assert.equal(alerts.length, 0);

    // 4e: updateMetaPatch fails after unmount -> must NOT alert
    updateDef = createDeferred<ChatSession>();
    mountedRef.current = true;
    const pPatchUnmount = h.updateMetaPatch({ repoPath: '/repo' });
    mountedRef.current = false;
    updateDef.reject(new Error('disconnected'));
    await pPatchUnmount;
    assert.equal(msgActionInFlightRef.current, false);
    assert.equal(alerts.length, 0);
  });
});

// ---------------------------------------------------------------------------
// W36-D3: CodeReviewScreen, QuickCreateSheet & LunarDatePicker
// ---------------------------------------------------------------------------

describe('W36-D3: CodeReviewScreen offline/lock, QuickCreateSheet races & LunarDatePicker theme tokens', () => {
  it('guards CodeReviewScreen RefreshControl onRefresh against offline/refreshing and disables modal submit when offline', () => {
    const file = 'src/screens/CodeReviewScreen.tsx';
    const onRefreshSrc = extractJsxPropSource(file, 'RefreshControl', 'onRefresh');

    let syncCalls = 0;
    const makeRefresh = (online: boolean, refreshing: boolean) =>
      compileFn<() => void>(
        onRefreshSrc,
        {
          online,
          refreshing,
          onSync: () => {
            syncCalls++;
          },
        },
        'CodeReviewScreen.onRefresh.cjs',
      );

    makeRefresh(false, false)();
    makeRefresh(true, true)();
    makeRefresh(false, true)();
    assert.equal(syncCalls, 0);

    makeRefresh(true, false)();
    assert.equal(syncCalls, 1);

    const submitDisabled = extractJsxPropSource(file, 'GlassButton', 'disabled', attrs =>
      attrs.includes('开始 AI 代码评审'),
    );
    assert.match(submitDisabled, /!online/);
    assert.match(submitDisabled, /submitting/);
  });

  it('guards CodeReviewScreen handleTrigger with online, submittingRef, and mountedRef', async () => {
    const file = 'src/screens/CodeReviewScreen.tsx';
    const handleTriggerSrc = extractConstFnSource(file, 'handleTrigger');

    let triggerCalls = 0;
    let clearedInput = false;
    let closedSheet = false;
    const alerts: string[] = [];
    const mountedRef = { current: true };
    const submittingRef = { current: false };
    let triggerDef = createDeferred<void>();

    const makeTrigger = (online: boolean) =>
      compileFn<() => Promise<void>>(
        handleTriggerSrc,
        {
          mrInput: 'bffoona #245',
          online,
          submitting: false,
          submittingRef,
          mountedRef,
          setSubmitting: () => {},
          onTriggerManual: () => {
            triggerCalls++;
            return triggerDef.promise;
          },
          setMrInput: () => {
            clearedInput = true;
          },
          setTriggerOpen: () => {
            closedSheet = true;
          },
          Haptics: {
            notificationAsync: () => Promise.resolve(),
            NotificationFeedbackType: { Success: 'success' },
          },
          Alert: { alert: (t: string) => alerts.push(t) },
        },
        'CodeReviewScreen.handleTrigger.cjs',
      );

    // Offline must bail out
    await makeTrigger(false)();
    assert.equal(triggerCalls, 0);

    // Online double-tap is suppressed by submittingRef
    const triggerOnline = makeTrigger(true);
    const p1 = triggerOnline();
    const p2 = triggerOnline();
    assert.equal(triggerCalls, 1);
    assert.equal(submittingRef.current, true);
    triggerDef.resolve();
    await Promise.all([p1, p2]);
    assert.equal(submittingRef.current, false);
    assert.equal(clearedInput, true);
    assert.equal(closedSheet, true);

    // Unmount mid-flight suppresses Alert.alert on error
    triggerDef = createDeferred<void>();
    mountedRef.current = true;
    const pUnmount = triggerOnline();
    mountedRef.current = false;
    triggerDef.reject(new Error('network error'));
    await pUnmount;
    assert.equal(submittingRef.current, false);
    assert.equal(alerts.length, 0);
  });

  it('discards stale QuickCreateSheet handlePick image after openSeqRef change or unmount, and dedups handleAiParse via aiBusyRef', async () => {
    const file = 'src/components/QuickCreateSheet.tsx';
    const src = readMobileFile(file);
    assert.match(src, /const\s+aiBusyRef\s*=\s*useRef\(false\)/);

    const handlePickSrc = extractConstFnSource(file, 'handlePick');
    const handleAiParseSrc = extractConstFnSource(file, 'handleAiParse');

    // --- handlePick ---
    const mountedRef = { current: true };
    const openSeqRef = { current: 1 };
    const images: unknown[] = [];
    const errs: string[] = [];
    let pickDef = createDeferred<{ name: string } | null>();

    const handlePick = compileFn<() => Promise<void>>(
      handlePickSrc,
      {
        mountedRef,
        openSeqRef,
        setErr: (m: string) => {
          if (m) errs.push(m);
        },
        pickCompressedScreenshot: () => pickDef.promise,
        setImages: (fn: (prev: unknown[]) => unknown[]) => {
          const next = fn(images);
          images.length = 0;
          images.push(...next);
        },
      },
      'QuickCreateSheet.handlePick.cjs',
    );

    // Sheet closes/reopens while picker is open -> stale image must be discarded
    const pStalePick = handlePick();
    openSeqRef.current = 2;
    pickDef.resolve({ name: 'stale.jpg' });
    await pStalePick;
    assert.equal(images.length, 0, 'stale picked image after reopen must be discarded');

    // Picker rejects after unmount -> error must be discarded
    pickDef = createDeferred<{ name: string } | null>();
    const pUnmountPick = handlePick();
    mountedRef.current = false;
    pickDef.reject(new Error('cancelled'));
    await pUnmountPick;
    assert.equal(errs.length, 0, 'error after unmount must be discarded');

    // Fresh pick while open and mounted -> accepted
    mountedRef.current = true;
    pickDef = createDeferred<{ name: string } | null>();
    const pFreshPick = handlePick();
    pickDef.resolve({ name: 'fresh.jpg' });
    await pFreshPick;
    assert.equal(images.length, 1);

    // --- handleAiParse ---
    const aiBusyRef = { current: false };
    let aiCalls = 0;
    let aiBusyState = false;
    let aiDef1 = createDeferred<{ title?: string; description?: string; due?: string } | null>();

    const makeAiParse = (onAiParse: () => Promise<unknown>) =>
      compileFn<() => Promise<void>>(
        handleAiParseSrc,
        {
          title: '明天修复构建脚本',
          desc: '',
          aiBusy: false,
          aiBusyRef,
          openSeqRef,
          mountedRef,
          connected: true,
          images: [],
          duePreset: 'today',
          priority: 0,
          prioManuallySet: false,
          onAiParse,
          setErr: () => {},
          setAiBusy: (v: boolean) => {
            aiBusyState = v;
          },
          setAiNote: () => {},
          setTitle: () => {},
          setDesc: () => {},
          setPriority: () => {},
          setPrioManuallySet: () => {},
          setCustomDue: () => {},
          parseLocalQuickInput: () => ({ title: '修复构建脚本', due: '2026-12-21', priority: 1 }),
        },
        'QuickCreateSheet.handleAiParse.cjs',
      );

    openSeqRef.current = 5;
    mountedRef.current = true;
    const parse1 = makeAiParse(() => {
      aiCalls++;
      return aiDef1.promise;
    });

    // Same-tick double-tap must be suppressed by aiBusyRef
    const pa1 = parse1();
    const pa2 = parse1();
    assert.equal(aiCalls, 1);
    assert.equal(aiBusyRef.current, true);
    assert.equal(aiBusyState, true);

    // Simulate close+reopen (openSeqRef bumps + aiBusyRef reset) and starting run #2 before run #1 finishes
    openSeqRef.current = 6;
    aiBusyRef.current = false;
    const aiDef2 = createDeferred<{ title?: string } | null>();
    const parse2 = makeAiParse(() => {
      aiCalls++;
      return aiDef2.promise;
    });
    const pb = parse2();
    assert.equal(aiCalls, 2);
    assert.equal(aiBusyRef.current, true);

    // Run #1 finishes late -> must NOT unlock run #2's aiBusyRef
    aiDef1.resolve({ title: 'stale' });
    await Promise.all([pa1, pa2]);
    assert.equal(aiBusyRef.current, true, 'stale AI parse finally must not clear newer session aiBusyRef');

    // Run #2 finishes -> unlocks cleanly
    aiDef2.resolve({ title: 'fresh' });
    await pb;
    assert.equal(aiBusyRef.current, false);
    assert.equal(aiBusyState, false);
  });

  it('uses calibrated theme.ok/err/okSoft/errSoft tokens in LunarDatePicker with zero hardcoded hex/rgba rest colors', () => {
    const src = readMobileFile('src/components/LunarDatePicker.tsx');
    assert.doesNotMatch(src, /#10B981/i);
    assert.doesNotMatch(src, /#EF4444/i);
    assert.doesNotMatch(src, /rgba\(\s*16\s*,\s*185\s*,\s*129/i);
    assert.doesNotMatch(src, /rgba\(\s*239\s*,\s*68\s*,\s*68/i);

    assert.match(src, /theme\.ok\b/);
    assert.match(src, /theme\.err\b/);
    assert.match(src, /theme\.okSoft\b/);
    assert.match(src, /theme\.errSoft\b/);

    for (const palette of Object.values(THEMES)) {
      assert.ok(palette.ok, `palette ${palette.id} missing ok`);
      assert.ok(palette.err, `palette ${palette.id} missing err`);
      assert.ok(palette.okSoft, `palette ${palette.id} missing okSoft`);
      assert.ok(palette.errSoft, `palette ${palette.id} missing errSoft`);
    }
  });
});
