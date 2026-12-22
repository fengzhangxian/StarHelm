import assert from 'node:assert/strict';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import path from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import type { MobileHandoffTaskResult, MobileTaskDetail, MobileTaskSummary } from '../src/types.ts';

const require = createRequire(import.meta.url);
const ts = require('typescript') as typeof import('typescript');

const MOBILE_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');

function readMobileFile(relPath: string): string {
  return fs.readFileSync(path.join(MOBILE_ROOT, relPath), 'utf8');
}

function parseTsx(relPath: string): { src: string; sf: import('typescript').SourceFile } {
  const src = readMobileFile(relPath);
  const sf = ts.createSourceFile(path.basename(relPath), src, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
  return { src, sf };
}

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T | PromiseLike<T>) => void;
  reject: (reason?: unknown) => void;
}

function createDeferred<T>(): Deferred<T> {
  let resolve!: (value: T | PromiseLike<T>) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

/**
 * Extracts a `const <name> = ...` arrow/useCallback initializer expression from a TSX file
 * so tests execute the real production callback body in a controllable harness.
 */
function extractConstCallbackSource(relPath: string, varName: string): string {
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
  assert.ok(found, `expected const ${varName} in ${relPath}`);
  return found;
}

function compileLiveCallback<T extends (...args: never[]) => unknown>(
  relPath: string,
  varName: string,
  bindings: Record<string, unknown>,
): T {
  const exprSrc = extractConstCallbackSource(relPath, varName);
  const transpiled = ts.transpileModule(`exports.fn = ${exprSrc};`, {
    compilerOptions: {
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2022,
    },
  });
  const argNames = ['exports', ...Object.keys(bindings)];
  const mod: { exports: { fn?: unknown } } = { exports: {} };
  const runner = vm.runInThisContext(
    `(function(${argNames.join(', ')}) {\n${transpiled.outputText}\n})`,
    { filename: `${path.basename(relPath)}.${varName}.cjs` },
  ) as (...args: unknown[]) => void;
  runner(mod.exports, ...Object.values(bindings));
  assert.equal(typeof mod.exports.fn, 'function', `${varName} must compile to a function`);
  return mod.exports.fn as T;
}

function makeTaskDetail(id: string, overrides: Partial<MobileTaskDetail> = {}): MobileTaskDetail {
  return {
    id,
    title: overrides.title ?? `Task ${id}`,
    st: overrides.st ?? 'running',
    ...overrides,
  };
}

interface AppReloadHarness {
  detailReqSeqRef: { current: number };
  selectedTaskIdRef: { current: string };
  selectedTaskRef: { current: MobileTaskDetail | null };
  tasksRef: { current: MobileTaskSummary[] };
  taskScreenRemoteNoticeRef: { current: { remoteReachable?: boolean; remoteError?: string } | null };
  lastWsScreenAtRef: { current: number };
  setSelectedTaskCalls: Array<MobileTaskDetail | null>;
  clearedScreens: number;
  fullScreenUpdates: Array<{ taskId: string; screen: string }>;
  rpcCalls: Array<{ action: string; payload: Record<string, unknown> }>;
  reloadSelectedTaskDetail: (taskId: string, opts?: { navigate?: boolean }) => Promise<void>;
  handleCloseTaskDetail: () => void;
  switchToTask: (task: MobileTaskDetail) => number;
}

function createAppReloadHarness(
  rpcHandler: (action: string, payload: Record<string, unknown>) => Promise<unknown>,
  initialTask: MobileTaskDetail | null = null,
): AppReloadHarness {
  const detailReqSeqRef = { current: 0 };
  const selectedTaskRef = { current: initialTask };
  const selectedTaskIdRef = { current: initialTask?.id || '' };
  const tasksRef = { current: [] as MobileTaskSummary[] };
  const taskScreenRemoteNoticeRef = {
    current: null as { remoteReachable?: boolean; remoteError?: string } | null,
  };
  const lastWsScreenAtRef = { current: 1234 };
  const setSelectedTaskCalls: Array<MobileTaskDetail | null> = [];
  const fullScreenUpdates: Array<{ taskId: string; screen: string }> = [];
  const rpcCalls: Array<{ action: string; payload: Record<string, unknown> }> = [];
  let clearedScreens = 0;

  const clientRef = {
    current: {
      call: (action: string, payload: Record<string, unknown>) => {
        rpcCalls.push({ action, payload });
        return rpcHandler(action, payload);
      },
    },
  };

  const setSelectedTask = (next: MobileTaskDetail | null) => {
    setSelectedTaskCalls.push(next);
    selectedTaskRef.current = next;
    selectedTaskIdRef.current = next?.id || '';
  };

  const clearTaskScreen = () => {
    clearedScreens++;
  };

  const setTaskScreenFull = (taskId: string, screen: string) => {
    fullScreenUpdates.push({ taskId, screen });
  };

  const setTaskScreenRemoteNotice = (
    notice: { remoteReachable?: boolean; remoteError?: string } | null,
  ) => {
    taskScreenRemoteNoticeRef.current = notice;
  };

  const isMatchingTaskDetail = (
    det: MobileTaskDetail | null | undefined,
    expected: { id: string; syncKey?: string },
  ) => Boolean(det?.id && (det.id === expected.id || (expected.syncKey && det.syncKey === expected.syncKey)));

  const alignTaskDetailToLocalId = (det: MobileTaskDetail, localId: string, syncKey?: string) => ({
    ...det,
    id: localId,
    ...(syncKey && !det.syncKey ? { syncKey } : {}),
  });

  const sharedBindings = {
    clientRef,
    detailReqSeqRef,
    selectedTaskIdRef,
    selectedTaskRef,
    tasksRef,
    taskScreenRemoteNoticeRef,
    lastWsScreenAtRef,
    setSelectedTask,
    setLoadingTaskDetail: () => {},
    clearTaskScreen,
    setTaskScreenFull,
    setTaskScreenRemoteNotice,
    isMatchingTaskDetail,
    alignTaskDetailToLocalId,
  };

  const reloadSelectedTaskDetail = compileLiveCallback<
    (taskId: string, opts?: { navigate?: boolean }) => Promise<void>
  >('App.tsx', 'reloadSelectedTaskDetail', sharedBindings);

  const handleCloseTaskDetail = compileLiveCallback<() => void>(
    'App.tsx',
    'handleCloseTaskDetail',
    sharedBindings,
  );

  return {
    detailReqSeqRef,
    selectedTaskIdRef,
    selectedTaskRef,
    tasksRef,
    taskScreenRemoteNoticeRef,
    lastWsScreenAtRef,
    setSelectedTaskCalls,
    get clearedScreens() {
      return clearedScreens;
    },
    fullScreenUpdates,
    rpcCalls,
    reloadSelectedTaskDetail,
    handleCloseTaskDetail,
    switchToTask(task: MobileTaskDetail) {
      const seq = ++detailReqSeqRef.current;
      selectedTaskIdRef.current = task.id;
      selectedTaskRef.current = task;
      return seq;
    },
  };
}

describe('Wave-25 P1 #8a: App.tsx reloadSelectedTaskDetail race guards & TaskDetailScreen key', () => {
  it('pressing Back while reloadSelectedTaskDetail(A) is in-flight never resurrects the closed screen', async () => {
    const taskA = makeTaskDetail('task-a', { title: 'Task A initial' });
    const deferred = createDeferred<{ task: MobileTaskDetail }>();
    const h = createAppReloadHarness(() => deferred.promise, taskA);

    const inflight = h.reloadSelectedTaskDetail('task-a');
    assert.equal(h.detailReqSeqRef.current, 1);

    // User taps Back before RPC finishes
    h.handleCloseTaskDetail();
    assert.equal(h.selectedTaskRef.current, null);
    assert.equal(h.selectedTaskIdRef.current, '');
    assert.equal(h.detailReqSeqRef.current, 2);

    // Stale reload resolves late
    deferred.resolve({ task: makeTaskDetail('task-a', { title: 'Task A stale' }) });
    await inflight;

    assert.equal(h.selectedTaskRef.current, null, 'closed detail screen must never be resurrected');
    assert.deepEqual(h.setSelectedTaskCalls, [null], 'only the Back close should have called setSelectedTask');
  });

  it('switching to Task B while Task A reload is in-flight never overwrites Task B with Task A', async () => {
    const taskA = makeTaskDetail('task-a', { title: 'Task A' });
    const taskB = makeTaskDetail('task-b', { title: 'Task B' });
    const deferredA = createDeferred<{ task: MobileTaskDetail }>();
    const h = createAppReloadHarness(() => deferredA.promise, taskA);

    const inflightA = h.reloadSelectedTaskDetail('task-a');
    h.switchToTask(taskB);

    deferredA.resolve({ task: makeTaskDetail('task-a', { title: 'Task A updated' }) });
    await inflightA;

    assert.equal(h.selectedTaskRef.current?.id, 'task-b');
    assert.equal(h.selectedTaskRef.current?.title, 'Task B');
    assert.equal(h.setSelectedTaskCalls.length, 0);
  });

  it('out-of-order concurrent reloads for the same task ignore the stale earlier response', async () => {
    const taskA = makeTaskDetail('task-a', { title: 'Task A v0' });
    const req1 = createDeferred<{ task: MobileTaskDetail }>();
    const req2 = createDeferred<{ task: MobileTaskDetail }>();
    let callIdx = 0;
    const h = createAppReloadHarness(() => (++callIdx === 1 ? req1.promise : req2.promise), taskA);

    const p1 = h.reloadSelectedTaskDetail('task-a');
    const p2 = h.reloadSelectedTaskDetail('task-a');
    assert.equal(h.detailReqSeqRef.current, 2);

    // Newer reload resolves first
    req2.resolve({ task: makeTaskDetail('task-a', { title: 'Task A v2 fresh' }) });
    await p2;
    assert.equal(h.selectedTaskRef.current?.title, 'Task A v2 fresh');

    // Older reload resolves late and must be discarded
    req1.resolve({ task: makeTaskDetail('task-a', { title: 'Task A v1 stale' }) });
    await p1;
    assert.equal(h.selectedTaskRef.current?.title, 'Task A v2 fresh');
    assert.equal(h.setSelectedTaskCalls.length, 1);
  });

  it('non-navigate reload for a non-active task exits early without bumping detailReqSeqRef or calling RPC', async () => {
    const taskB = makeTaskDetail('task-b', { title: 'Task B' });
    const h = createAppReloadHarness(async () => ({ task: makeTaskDetail('task-a') }), taskB);
    h.detailReqSeqRef.current = 7;

    await h.reloadSelectedTaskDetail('task-a');

    assert.equal(h.detailReqSeqRef.current, 7, 'stale non-navigate reload must not cancel Task B request sequence');
    assert.equal(h.rpcCalls.length, 0, 'stale non-navigate reload must not fire RPC');
    assert.equal(h.selectedTaskRef.current?.id, 'task-b');
  });

  it('explicit navigate reload sets selectedTaskIdRef before await, guards against Back/re-jump, and restores ref on failure', async () => {
    const taskA = makeTaskDetail('task-a', { title: 'Task A' });
    const defB = createDeferred<{ task: MobileTaskDetail }>();
    const defC = createDeferred<{ task: MobileTaskDetail }>();
    const h = createAppReloadHarness((_action, payload) => {
      if (payload.taskId === 'task-b') return defB.promise;
      if (payload.taskId === 'task-c') return defC.promise;
      return Promise.reject(new Error('network error'));
    }, taskA);

    // Rapid jump A -> B -> C while B is still in-flight
    const jumpB = h.reloadSelectedTaskDetail('task-b', { navigate: true });
    assert.equal(h.selectedTaskIdRef.current, 'task-b', 'navigate must set selectedTaskIdRef before await');

    const jumpC = h.reloadSelectedTaskDetail('task-c', { navigate: true });
    assert.equal(h.selectedTaskIdRef.current, 'task-c');

    defC.resolve({ task: makeTaskDetail('task-c', { title: 'Task C', liveScreen: 'screen-c' }) });
    await jumpC;
    assert.equal(h.selectedTaskRef.current?.id, 'task-c');
    assert.deepEqual(h.fullScreenUpdates, [{ taskId: 'task-c', screen: 'screen-c' }]);

    // Late resolution of B must NOT overwrite C
    defB.resolve({ task: makeTaskDetail('task-b', { title: 'Task B late' }) });
    await jumpB;
    assert.equal(h.selectedTaskRef.current?.id, 'task-c');

    // Failed navigate reload must restore selectedTaskIdRef back to current selectedTaskRef
    await h.reloadSelectedTaskDetail('task-err', { navigate: true });
    assert.equal(h.selectedTaskIdRef.current, 'task-c');
    assert.equal(h.selectedTaskRef.current?.id, 'task-c');
  });

  it('App.tsx renders <TaskDetailScreen key={selectedTask.id} />, passes { navigate: true } in onJumpToTask, and avoids clobbering selectedTaskIdRef on unrelated re-renders', () => {
    const { src, sf } = parseTsx('App.tsx');

    let foundTaskDetailKey = false;
    let foundOnJumpNavigate = false;

    const visit = (node: import('typescript').Node) => {
      if (
        (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) &&
        ts.isIdentifier(node.tagName) &&
        node.tagName.text === 'TaskDetailScreen'
      ) {
        for (const prop of node.attributes.properties) {
          if (ts.isJsxAttribute(prop) && ts.isIdentifier(prop.name)) {
            if (prop.name.text === 'key' && prop.initializer) {
              const keyText = src.slice(prop.initializer.getStart(sf), prop.initializer.getEnd());
              if (keyText === '{selectedTask.id}') {
                foundTaskDetailKey = true;
              }
            }
            if (prop.name.text === 'onJumpToTask' && prop.initializer) {
              const jumpText = src.slice(prop.initializer.getStart(sf), prop.initializer.getEnd());
              if (jumpText.includes('reloadSelectedTaskDetail(targetTaskId, { navigate: true })')) {
                foundOnJumpNavigate = true;
              }
            }
          }
        }
      }
      ts.forEachChild(node, visit);
    };
    visit(sf);

    assert.ok(foundTaskDetailKey, 'App.tsx must render <TaskDetailScreen key={selectedTask.id} ... />');
    assert.ok(
      foundOnJumpNavigate,
      'App.tsx onJumpToTask fallback must call reloadSelectedTaskDetail(targetTaskId, { navigate: true })',
    );
    assert.ok(
      src.includes('prevRenderedSelectedTaskIdRef.current !== curRenderedSelectedTaskId'),
      'App.tsx must only overwrite selectedTaskIdRef on render when selectedTask?.id actually changes',
    );
  });
});

describe('Wave-25 P1 #8b: TaskDetailScreen draft/modal reset & post-await task-ID guards', () => {
  it('resets all transient drafts, modals, banners, timers, and prevStepsLenRef in the [task.id] effect and clears lastTaskIdRef on unmount', () => {
    const { src, sf } = parseTsx('src/screens/TaskDetailScreen.tsx');
    const effects: Array<{ body: string; deps: string[] }> = [];

    const visit = (node: import('typescript').Node) => {
      if (
        ts.isCallExpression(node) &&
        ts.isIdentifier(node.expression) &&
        node.expression.text === 'useEffect' &&
        node.arguments.length >= 2
      ) {
        const body = src.slice(node.arguments[0].getStart(sf), node.arguments[0].getEnd());
        const depsArg = node.arguments[1];
        const deps: string[] = [];
        if (ts.isArrayLiteralExpression(depsArg)) {
          for (const el of depsArg.elements) {
            deps.push(src.slice(el.getStart(sf), el.getEnd()).trim());
          }
        }
        effects.push({ body, deps });
      }
      ts.forEachChild(node, visit);
    };
    visit(sf);

    const taskSwitchEffect = effects.find(
      e => e.deps.includes('task.id') && e.body.includes('lastTaskIdRef.current !== task.id'),
    );
    assert.ok(taskSwitchEffect, 'expected [task.id] reset effect guarded by lastTaskIdRef.current !== task.id');

    const requiredResets = [
      'lastTaskIdRef.current = task.id',
      "setInput('')",
      'setImage(null)',
      'setReworkOpen(false)',
      "setReworkReason('')",
      'setHandingOff(false)',
      'setHandoffBanner(null)',
      'setAttrSheetMode(null)',
      'setSavingAttr(false)',
      'setDtReplyOpen(false)',
      "setCommentInput('')",
      'setCommentSubmitting(false)',
      'setReplyTarget(null)',
      'setEditingCommentId(null)',
      "setEditingCommentText('')",
      'setSavingCommentEdit(false)',
      'prevStepsLenRef.current =',
    ];
    for (const token of requiredResets) {
      assert.ok(
        taskSwitchEffect.body.includes(token),
        `[task.id] reset effect must contain "${token}"`,
      );
    }

    const unmountEffect = effects.find(
      e => e.deps.length === 0 && e.body.includes('uiTimersRef.current') && e.body.includes("lastTaskIdRef.current = ''"),
    );
    assert.ok(unmountEffect, 'unmount cleanup effect must clear lastTaskIdRef.current and pending uiTimersRef');
  });

  it('handleHandoffPress drops late banner and handingOff reset if task switched or unmounted before await resolves', async () => {
    const def = createDeferred<MobileHandoffTaskResult | null>();
    const lastTaskIdRef = { current: 'task-a' };
    let handingOff = false;
    let handoffBanner: { hostName: string; worktreePath?: string } | null = null;
    const setHandingOffCalls: boolean[] = [];

    const runHandoff = compileLiveCallback<() => Promise<void>>(
      'src/screens/TaskDetailScreen.tsx',
      'handleHandoffPress',
      {
        task: { id: 'task-a' },
        onHandoffTask: () => def.promise,
        handingOff: false,
        busy: false,
        spacePeers: [],
        memberAliases: null,
        lastTaskIdRef,
        Haptics: {
          ImpactFeedbackStyle: { Medium: 'medium' },
          impactAsync: async () => {},
        },
        resolvePeerHostName: (_id: string, _peers: unknown, fallback?: string) => fallback || 'Mac-B',
        setHandingOff: (v: boolean) => {
          handingOff = v;
          setHandingOffCalls.push(v);
        },
        setHandoffBanner: (b: { hostName: string; worktreePath?: string } | null) => {
          handoffBanner = b;
        },
      },
    );

    const pending = runHandoff();
    assert.equal(handingOff, true);

    // User switches to Task B before handoff resolves (and Task B begins its own handoff)
    lastTaskIdRef.current = 'task-b';
    def.resolve({ ok: true, taskId: 'task-a', ownerHostId: 'host-2', ownerHostName: 'Mac-B', worktreePath: '/wt/a' });
    await pending;

    assert.equal(handoffBanner, null, 'stale Task A handoff must never paint banner onto Task B');
    assert.deepEqual(setHandingOffCalls, [true], 'stale Task A finally must not reset Task B handingOff');

    // Verify normal same-task path still displays banner and clears handingOff
    const defSame = createDeferred<MobileHandoffTaskResult | null>();
    lastTaskIdRef.current = 'task-b';
    let sameBanner: { hostName: string; worktreePath?: string } | null = null;
    const sameHandingOffCalls: boolean[] = [];
    const runSame = compileLiveCallback<() => Promise<void>>(
      'src/screens/TaskDetailScreen.tsx',
      'handleHandoffPress',
      {
        task: { id: 'task-b' },
        onHandoffTask: () => defSame.promise,
        handingOff: false,
        busy: false,
        spacePeers: [],
        memberAliases: null,
        lastTaskIdRef,
        Haptics: {
          ImpactFeedbackStyle: { Medium: 'medium' },
          impactAsync: async () => {},
        },
        resolvePeerHostName: (_id: string, _peers: unknown, fallback?: string) => fallback || 'Mac-B',
        setHandingOff: (v: boolean) => {
          sameHandingOffCalls.push(v);
        },
        setHandoffBanner: (b: { hostName: string; worktreePath?: string } | null) => {
          sameBanner = b;
        },
      },
    );
    const pSame = runSame();
    defSame.resolve({ ok: true, taskId: 'task-b', ownerHostId: 'host-2', ownerHostName: 'Mac-B', worktreePath: '/wt/b' });
    await pSame;
    assert.deepEqual(sameBanner, { hostName: 'Mac-B', worktreePath: '/wt/b' });
    assert.deepEqual(sameHandingOffCalls, [true, false]);
  });

  it('handleSend never restores Task A text/image or scrolls Task B if onSendMessage fails after switching tasks', async () => {
    const def = createDeferred<boolean>();
    const lastTaskIdRef = { current: 'task-a' };
    const stickBottomAfterSendRef = { current: false };
    const nearBottomRef = { current: true };
    let scrollCalls = 0;
    const scrollRef = { current: { scrollToEnd: () => { scrollCalls++; } } };
    const scheduledTimers: Array<() => void> = [];
    let currentInput = 'Draft from Task A';
    let currentImage: { base64: string } | null = { base64: 'img-a' };

    const handleSend = compileLiveCallback<() => Promise<void>>(
      'src/screens/TaskDetailScreen.tsx',
      'handleSend',
      {
        task: { id: 'task-a' },
        input: currentInput,
        image: currentImage,
        online: true,
        busy: false,
        isRunning: true,
        sendMode: 'steer',
        activeTab: 'agent',
        lastTaskIdRef,
        stickBottomAfterSendRef,
        nearBottomRef,
        scrollRef,
        setInput: (v: string) => {
          currentInput = v;
        },
        setImage: (v: { base64: string } | null) => {
          currentImage = v;
        },
        setActiveTab: () => {},
        Haptics: {
          ImpactFeedbackStyle: { Light: 'light' },
          impactAsync: async () => {},
        },
        scheduleUiTimer: (fn: () => void) => {
          scheduledTimers.push(fn);
        },
        onSendMessage: () => def.promise,
      },
    );

    const pending = handleSend();
    assert.equal(currentInput, '');
    assert.equal(currentImage, null);

    // User switches to Task B and types a fresh draft
    lastTaskIdRef.current = 'task-b';
    currentInput = 'Task B draft';
    currentImage = null;

    // Task A's pre-await scroll timer fires late -> must be guarded
    for (const fn of scheduledTimers) fn();
    assert.equal(scrollCalls, 0, 'Task A scheduled scroll timer must not scroll Task B');

    // Task A's send fails late -> must NOT overwrite Task B's draft or restore Task A's image
    def.resolve(false);
    await pending;

    assert.equal(currentInput, 'Task B draft', 'failed Task A send must not restore Task A text onto Task B');
    assert.equal(currentImage, null, 'failed Task A send must not restore Task A image onto Task B');
    assert.equal(scrollCalls, 0);
  });

  it('handleSubmitComment never wipes Task B comment draft/replyTarget/submitting flag when Task A resolves late', async () => {
    const def = createDeferred<void>();
    const lastTaskIdRef = { current: 'task-a' };
    let commentInput = 'Comment for Task A';
    let replyTarget: { id?: string; author: string; snippet: string } | null = {
      id: 'c-1',
      author: 'Alice',
      snippet: 'old',
    };
    let commentSubmitting = false;
    let hapticCount = 0;

    const handleSubmitComment = compileLiveCallback<() => Promise<void>>(
      'src/screens/TaskDetailScreen.tsx',
      'handleSubmitComment',
      {
        task: { id: 'task-a' },
        commentInput,
        online: true,
        commentSubmitting: false,
        onAddComment: () => def.promise,
        replyTarget,
        lastTaskIdRef,
        Keyboard: { dismiss: () => {} },
        commentInputRef: { current: { blur: () => {} } },
        setCommentSubmitting: (v: boolean) => {
          commentSubmitting = v;
        },
        setCommentInput: (v: string) => {
          commentInput = v;
        },
        setReplyTarget: (v: typeof replyTarget) => {
          replyTarget = v;
        },
        Haptics: {
          NotificationFeedbackType: { Success: 'success' },
          notificationAsync: async () => {
            hapticCount++;
          },
        },
      },
    );

    const pending = handleSubmitComment();
    assert.equal(commentSubmitting, true);

    // User switches to Task B and starts composing a reply
    lastTaskIdRef.current = 'task-b';
    commentInput = 'In-progress Task B comment';
    replyTarget = { id: 'c-b', author: 'Bob', snippet: 'task B' };
    commentSubmitting = true;

    def.resolve();
    await pending;

    assert.equal(commentInput, 'In-progress Task B comment');
    assert.deepEqual(replyTarget, { id: 'c-b', author: 'Bob', snippet: 'task B' });
    assert.equal(commentSubmitting, true, 'late Task A finally must not clear Task B submitting state');
    assert.equal(hapticCount, 0);
  });

  it('handleSaveCommentEdit never clears Task B inline edit state when Task A save resolves late', async () => {
    const def = createDeferred<void>();
    const lastTaskIdRef = { current: 'task-a' };
    let editingCommentId: string | null = 'c-a';
    let editingCommentText = 'Edited A';
    let savingCommentEdit = false;
    let hapticCount = 0;

    const handleSaveCommentEdit = compileLiveCallback<() => Promise<void>>(
      'src/screens/TaskDetailScreen.tsx',
      'handleSaveCommentEdit',
      {
        task: { id: 'task-a' },
        editingCommentId,
        editingCommentText,
        onEditComment: () => def.promise,
        savingCommentEdit: false,
        lastTaskIdRef,
        Keyboard: { dismiss: () => {} },
        setSavingCommentEdit: (v: boolean) => {
          savingCommentEdit = v;
        },
        setEditingCommentId: (v: string | null) => {
          editingCommentId = v;
        },
        setEditingCommentText: (v: string) => {
          editingCommentText = v;
        },
        Haptics: {
          NotificationFeedbackType: { Success: 'success' },
          notificationAsync: async () => {
            hapticCount++;
          },
        },
      },
    );

    const pending = handleSaveCommentEdit();
    assert.equal(savingCommentEdit, true);

    // User switches to Task B and edits a comment there
    lastTaskIdRef.current = 'task-b';
    editingCommentId = 'c-b';
    editingCommentText = 'Editing B';
    savingCommentEdit = true;

    def.resolve();
    await pending;

    assert.equal(editingCommentId, 'c-b');
    assert.equal(editingCommentText, 'Editing B');
    assert.equal(savingCommentEdit, true);
    assert.equal(hapticCount, 0);
  });
});
