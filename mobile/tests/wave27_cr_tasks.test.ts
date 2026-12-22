import assert from 'node:assert/strict';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import path from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import type { CodeReviewFinding, MobileTaskSummary } from '../src/types.ts';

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

async function flushMicrotasks(rounds = 6): Promise<void> {
  for (let i = 0; i < rounds; i++) {
    await Promise.resolve();
  }
}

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

function extractJsxPropExpressionSource(relPath: string, componentName: string, propName: string): string {
  const { src, sf } = parseTsx(relPath);
  let found: string | null = null;

  const visit = (node: import('typescript').Node) => {
    if (found) return;
    if (
      ts.isJsxSelfClosingElement(node) &&
      ts.isIdentifier(node.tagName) &&
      node.tagName.text === componentName
    ) {
      for (const prop of node.attributes.properties) {
        if (
          ts.isJsxAttribute(prop) &&
          ts.isIdentifier(prop.name) &&
          prop.name.text === propName &&
          prop.initializer &&
          ts.isJsxExpression(prop.initializer) &&
          prop.initializer.expression
        ) {
          const expr = prop.initializer.expression;
          found = src.slice(expr.getStart(sf), expr.getEnd());
          return;
        }
      }
    }
    ts.forEachChild(node, visit);
  };

  visit(sf);
  assert.ok(found, `expected <${componentName} ${propName}={...} /> in ${relPath}`);
  return found;
}

function compileExpression<T extends (...args: never[]) => unknown>(
  exprSrc: string,
  label: string,
  bindings: Record<string, unknown>,
): T {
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
    { filename: `${label}.cjs` },
  ) as (...args: unknown[]) => void;
  runner(mod.exports, ...Object.values(bindings));
  assert.equal(typeof mod.exports.fn, 'function', `${label} must compile to a function`);
  return mod.exports.fn as T;
}

interface FakeTimer {
  id: number;
  fn: () => void;
  delay: number;
  cleared: boolean;
}

function createFakeTimers() {
  let nextId = 1;
  const timers = new Map<number, FakeTimer>();
  return {
    timers,
    setTimeout(fn: () => void, delay: number) {
      const id = nextId++;
      timers.set(id, { id, fn, delay, cleared: false });
      return id as unknown as ReturnType<typeof setTimeout>;
    },
    clearTimeout(id: ReturnType<typeof setTimeout>) {
      const t = timers.get(id as unknown as number);
      if (t) t.cleared = true;
      timers.delete(id as unknown as number);
    },
    fireAll() {
      const pending = [...timers.values()];
      timers.clear();
      for (const t of pending) {
        if (!t.cleared) t.fn();
      }
    },
    get activeCount() {
      return timers.size;
    },
  };
}

interface AlertCall {
  title: string;
  msg: string;
  buttons: Array<{ text: string; style?: string; onPress?: () => void }>;
  options?: { cancelable?: boolean; onDismiss?: () => void };
}

function makeFakeHaptics() {
  return {
    ImpactFeedbackStyle: { Light: 'light', Medium: 'medium' },
    NotificationFeedbackType: { Success: 'success' },
    impactAsync: () => Promise.resolve(),
    notificationAsync: () => Promise.resolve(),
    selectionAsync: () => Promise.resolve(),
  };
}

describe('Wave-27 P1 #5: CodeReviewDetailScreen cross-MR draft, dirtyRef & double-submit safety', () => {
  it('App.tsx onSaveDraft passes explicit itemId instead of reading mutable selectedCR.id', async () => {
    const exprSrc = extractJsxPropExpressionSource('App.tsx', 'CodeReviewDetailScreen', 'onSaveDraft');
    assert.ok(!exprSrc.includes('selectedCR'), 'App.tsx onSaveDraft must not read mutable selectedCR');

    const rpcCalls: Array<{ action: string; payload: Record<string, unknown> }> = [];
    const selectedCR = { id: 'mr-B' };
    const clientRef = {
      current: {
        call: async (action: string, payload: Record<string, unknown>) => {
          rpcCalls.push({ action, payload });
        },
      },
    };

    const onSaveDraft = compileExpression<
      (itemId: string, summary: string, findings: CodeReviewFinding[]) => Promise<void>
    >(exprSrc, 'App.onSaveDraft', { clientRef, selectedCR });

    await onSaveDraft('mr-A', 'Draft for A', []);
    assert.equal(rpcCalls.length, 1);
    assert.equal(rpcCalls[0].action, 'mobile.saveCodeReviewDraft');
    assert.equal(rpcCalls[0].payload.id, 'mr-A');
    assert.equal(rpcCalls[0].payload.summary, 'Draft for A');

    // Empty itemId is a safe no-op
    await onSaveDraft('', 'Ignored', []);
    assert.equal(rpcCalls.length, 1);
  });

  it('CodeReviewDetailScreen declares explicit itemId prop signature and cleans up timers/seqs on item.id switch', () => {
    const src = readMobileFile('src/screens/CodeReviewDetailScreen.tsx');

    assert.match(
      src,
      /onSaveDraft:\s*\(itemId:\s*string,\s*summary:\s*string,\s*findings:\s*CodeReviewFinding\[\]\)\s*=>\s*Promise<void>;/,
    );
    assert.match(src, /const draftSaveSeqRef = useRef\(0\);/);
    assert.match(src, /const submitInFlightRef = useRef\(false\);/);

    // Verify item.id change useEffect clears saveTimerRef, increments both seq refs, and clears fileDiffLoading
    const normSrc = src.replace(/\r\n/g, '\n');
    const switchStart = normSrc.indexOf('if (lastItemIdRef.current !== item.id) {');
    assert.ok(switchStart >= 0, 'item.id switch branch must exist');
    const switchEnd = normSrc.indexOf('return;\n    }', switchStart);
    assert.ok(switchEnd > switchStart, 'item.id switch branch must be bounded');
    const switchBody = normSrc.slice(switchStart, switchEnd);

    assert.match(switchBody, /if \(saveTimerRef\.current\)/);
    assert.match(switchBody, /clearTimeout\(saveTimerRef\.current\)/);
    assert.match(switchBody, /saveTimerRef\.current = null/);
    assert.match(switchBody, /draftSaveSeqRef\.current \+= 1/);
    assert.match(switchBody, /fileDiffSeqRef\.current \+= 1/);
    assert.match(switchBody, /setFileDiffLoading\(false\)/);
  });

  it('scheduleDraftSave captures itemId, preserves dirtyRef across overlapping edits, and ignores stale switches', async () => {
    const exprSrc = extractConstCallbackSource('src/screens/CodeReviewDetailScreen.tsx', 'scheduleDraftSave');
    const fakeTimers = createFakeTimers();
    const dirtyRef = { current: false };
    const saveTimerRef = { current: null as ReturnType<typeof setTimeout> | null };
    const draftSaveSeqRef = { current: 0 };
    const lastItemIdRef = { current: 'mr-A' };
    const mountedRef = { current: true };
    const saveCalls: Array<{ itemId: string; summary: string; deferred: Deferred<void> }> = [];

    const onSaveDraft = (itemId: string, summary: string, _findings: CodeReviewFinding[]) => {
      const deferred = createDeferred<void>();
      saveCalls.push({ itemId, summary, deferred });
      return deferred.promise;
    };

    const makeScheduler = (currentItemId: string) =>
      compileExpression<(nextSummary: string, nextFindings: CodeReviewFinding[]) => void>(
        exprSrc,
        'CodeReviewDetailScreen.scheduleDraftSave',
        {
          item: { id: currentItemId },
          dirtyRef,
          saveTimerRef,
          draftSaveSeqRef,
          lastItemIdRef,
          mountedRef,
          onSaveDraft,
          setTimeout: fakeTimers.setTimeout,
          clearTimeout: fakeTimers.clearTimeout,
        },
      );

    const scheduleA = makeScheduler('mr-A');

    // 1. Edit #1 on MR A -> timer fires -> RPC #1 in-flight
    scheduleA('edit-1', []);
    assert.equal(dirtyRef.current, true);
    assert.equal(fakeTimers.activeCount, 1);
    fakeTimers.fireAll();
    assert.equal(saveCalls.length, 1);
    assert.equal(saveCalls[0].itemId, 'mr-A');
    assert.equal(saveCalls[0].summary, 'edit-1');

    // 2. Edit #2 happens while RPC #1 is still in-flight
    scheduleA('edit-2', []);
    assert.equal(dirtyRef.current, true);

    // RPC #1 resolves late -> MUST NOT clear dirtyRef because edit #2 bumped draftSaveSeqRef
    saveCalls[0].deferred.resolve();
    await flushMicrotasks();
    assert.equal(dirtyRef.current, true, 'newer edit must keep dirtyRef true after older save resolves');

    // 3. Fire timer for Edit #2 -> RPC #2 resolves -> dirtyRef clears
    fakeTimers.fireAll();
    assert.equal(saveCalls.length, 2);
    assert.equal(saveCalls[1].itemId, 'mr-A');
    assert.equal(saveCalls[1].summary, 'edit-2');
    saveCalls[1].deferred.resolve();
    await flushMicrotasks();
    assert.equal(dirtyRef.current, false, 'latest save resolving for active item clears dirtyRef');

    // 4. Edit on MR A, then switch to MR B before timer fires -> MR A timer must never fire RPC
    scheduleA('edit-before-switch', []);
    assert.equal(fakeTimers.activeCount, 1);
    // Simulate item.id switch cleanup (clearing timer & bumping seq)
    lastItemIdRef.current = 'mr-B';
    if (saveTimerRef.current) {
      fakeTimers.clearTimeout(saveTimerRef.current);
      saveTimerRef.current = null;
    }
    draftSaveSeqRef.current += 1;
    dirtyRef.current = false;

    fakeTimers.fireAll();
    assert.equal(saveCalls.length, 2, 'cleared timer must not save MR A after switching to MR B');

    // 5. Edit on MR A starts RPC #3, then switch to MR B & edit MR B -> RPC #3 resolving must NOT clear MR B dirtyRef
    lastItemIdRef.current = 'mr-A';
    scheduleA('mr-A-inflight', []);
    fakeTimers.fireAll();
    assert.equal(saveCalls.length, 3);
    assert.equal(saveCalls[2].itemId, 'mr-A');

    lastItemIdRef.current = 'mr-B';
    draftSaveSeqRef.current += 1;
    dirtyRef.current = true; // User already edited MR B
    saveCalls[2].deferred.resolve();
    await flushMicrotasks();
    assert.equal(dirtyRef.current, true, 'MR A save resolving must not clear MR B dirtyRef');
  });

  it('confirmAndSubmit enforces synchronous submitInFlightRef, preserves dirtyRef on failure, and guards post-await state', async () => {
    const exprSrc = extractConstCallbackSource('src/screens/CodeReviewDetailScreen.tsx', 'confirmAndSubmit');
    const fakeTimers = createFakeTimers();
    const dirtyRef = { current: true };
    const saveTimerRef = { current: null as ReturnType<typeof setTimeout> | null };
    const draftSaveSeqRef = { current: 1 };
    const submitInFlightRef = { current: false };
    const lastItemIdRef = { current: 'mr-A' };
    const mountedRef = { current: true };
    const alerts: AlertCall[] = [];
    const submitCalls: Array<{
      op: string;
      summary: string;
      opts: { commentFormat?: string; asDraft?: boolean };
      deferred: Deferred<boolean>;
    }> = [];
    let republishResetCount = 0;

    const Alert = {
      alert: (
        title: string,
        msg: string,
        buttons: AlertCall['buttons'],
        options?: AlertCall['options'],
      ) => {
        alerts.push({ title, msg, buttons, options });
      },
    };

    const onSubmit = (
      op: string,
      summary: string,
      _findings: CodeReviewFinding[],
      opts: { commentFormat?: string; asDraft?: boolean },
    ) => {
      const deferred = createDeferred<boolean>();
      submitCalls.push({ op, summary, opts, deferred });
      return deferred.promise;
    };

    const confirmAndSubmit = compileExpression<
      (op: 'PASS' | 'COMMENT_ONLY' | 'NOT_PASS', asDraft?: boolean) => void
    >(exprSrc, 'CodeReviewDetailScreen.confirmAndSubmit', {
      canSubmit: true,
      canEditOpinion: true,
      submitting: false,
      submitInFlightRef,
      item: { id: 'mr-A', highRisk: false },
      buildSubmitFindings: () => [],
      saveTimerRef,
      draftSaveSeqRef,
      dirtyRef,
      mountedRef,
      lastItemIdRef,
      summary: '  LGTM  ',
      commentFormat: 'inline_and_summary',
      onSubmit,
      setRepublishIds: () => {
        republishResetCount++;
      },
      Haptics: makeFakeHaptics(),
      unresolvedBlockerCnt: 0,
      pendingPublishCnt: 0,
      publishInfo: { isPublished: false },
      republishSelectedCnt: 0,
      unpublishedSelectedCnt: 0,
      Alert,
      clearTimeout: fakeTimers.clearTimeout,
    });

    // 1. Rapid double-tap on asDraft=true fires only ONE onSubmit
    confirmAndSubmit('COMMENT_ONLY', true);
    confirmAndSubmit('COMMENT_ONLY', true);
    assert.equal(submitInFlightRef.current, true);
    assert.equal(submitCalls.length, 1);
    // dirtyRef MUST NOT be cleared before onSubmit resolves
    assert.equal(dirtyRef.current, true, 'dirtyRef must stay true while onSubmit is in-flight');

    // Failure (ok === false) preserves dirtyRef and releases submitInFlightRef
    submitCalls[0].deferred.resolve(false);
    await flushMicrotasks();
    assert.equal(dirtyRef.current, true, 'failed submit must not clear dirtyRef');
    assert.equal(republishResetCount, 0);
    assert.equal(submitInFlightRef.current, false, 'submitInFlightRef resets in finally after failure');

    // 2. Rapid double-tap on non-draft opens only ONE Alert; cancel releases submitInFlightRef
    confirmAndSubmit('PASS', false);
    confirmAndSubmit('PASS', false);
    assert.equal(alerts.length, 1, 'second rapid tap must not open a second Alert');
    assert.equal(submitInFlightRef.current, true);

    const cancelBtn = alerts[0].buttons.find(b => b.style === 'cancel');
    assert.ok(cancelBtn?.onPress, 'cancel button must release submitInFlightRef');
    cancelBtn.onPress();
    assert.equal(submitInFlightRef.current, false, 'cancelling Alert must clear submitInFlightRef');

    // Android onDismiss also releases submitInFlightRef
    confirmAndSubmit('NOT_PASS', false);
    assert.equal(alerts.length, 2);
    assert.equal(submitInFlightRef.current, true);
    alerts[1].options?.onDismiss?.();
    assert.equal(submitInFlightRef.current, false, 'dismissing Alert must clear submitInFlightRef');

    // 3. Confirming Alert runs onSubmit; ok=true on active mounted item clears dirtyRef and resets republishIds
    confirmAndSubmit('PASS', false);
    assert.equal(alerts.length, 3);
    const confirmBtn = alerts[2].buttons.find(b => b.style !== 'cancel');
    assert.ok(confirmBtn?.onPress);
    confirmBtn.onPress();
    // Even if Android fires onDismiss after confirm button, submitInFlightRef remains locked
    alerts[2].options?.onDismiss?.();
    assert.equal(submitInFlightRef.current, true);
    assert.equal(submitCalls.length, 2);
    assert.equal(dirtyRef.current, true, 'dirtyRef still true before confirm RPC resolves');

    submitCalls[1].deferred.resolve(true);
    await flushMicrotasks();
    assert.equal(dirtyRef.current, false, 'dirtyRef clears after ok === true on active item');
    assert.equal(republishResetCount, 1);
    assert.equal(submitInFlightRef.current, false);

    // 4. Switching item while onSubmit is in-flight prevents stale dirtyRef clear & setRepublishIds
    dirtyRef.current = true;
    confirmAndSubmit('COMMENT_ONLY', true);
    assert.equal(submitCalls.length, 3);
    lastItemIdRef.current = 'mr-B';
    submitCalls[2].deferred.resolve(true);
    await flushMicrotasks();
    assert.equal(dirtyRef.current, true, 'stale submit resolving after switch must not clear MR B dirtyRef');
    assert.equal(republishResetCount, 1, 'stale submit resolving after switch must not reset MR B republishIds');
    assert.equal(submitInFlightRef.current, false);
  });
});

describe('Wave-27 P2 #7: TasksScreen synchronous ref double-submit & unmount guards', () => {
  it('TasksScreen declares mountedRef, batchBusyRef, postponingOverdueRef, postponingIdsRef and cleans up on unmount', () => {
    const src = readMobileFile('src/screens/TasksScreen.tsx');
    assert.match(src, /const mountedRef = useRef\(true\);/);
    assert.match(src, /const batchBusyRef = useRef\(false\);/);
    assert.match(src, /const postponingOverdueRef = useRef\(false\);/);
    assert.match(src, /const postponingIdsRef = useRef<Set<string>>\(new Set\(\)\);/);
    assert.match(src, /mountedRef\.current = false;/);

    // Verify JSX batch buttons wire into the guarded handlers
    assert.match(src, /void handleBatchSetDue\(formatYmdLocal\(new Date\(\)\)\)/);
    assert.match(src, /void handleBatchSetDue\(formatYmdLocal\(addDaysLocalDate\(new Date\(\), 1\)\)\)/);
    assert.match(src, /onPress=\{handleBatchComplete\}/);
    assert.match(src, /void handleBatchSetPriority\(opt\.val\)/);
  });

  it('handleBatchSetDue & handleBatchSetPriority block synchronous double-taps and guard unmount state updates', async () => {
    const dueSrc = extractConstCallbackSource('src/screens/TasksScreen.tsx', 'handleBatchSetDue');
    const prioSrc = extractConstCallbackSource('src/screens/TasksScreen.tsx', 'handleBatchSetPriority');

    const batchBusyRef = { current: false };
    const mountedRef = { current: true };
    const selectedTaskListRef = {
      current: [{ id: 't1' }, { id: 't2' }] as MobileTaskSummary[],
    };
    const busyStates: boolean[] = [];
    let exitCount = 0;
    let prioSheetOpen: boolean | null = null;
    const dueCalls: Array<{ ids: string[]; targetDate: string; deferred: Deferred<void> }> = [];
    const prioCalls: Array<{ ids: string[]; priority: number; deferred: Deferred<void> }> = [];

    const handleBatchSetDue = compileExpression<(targetDate: string) => Promise<void>>(
      dueSrc,
      'TasksScreen.handleBatchSetDue',
      {
        onBatchSetDue: (ids: string[], targetDate: string) => {
          const deferred = createDeferred<void>();
          dueCalls.push({ ids, targetDate, deferred });
          return deferred.promise;
        },
        batchBusyRef,
        selectedTaskListRef,
        mountedRef,
        setBatchBusy: (v: boolean) => busyStates.push(v),
        exitSelectMode: () => {
          exitCount++;
        },
        Haptics: makeFakeHaptics(),
      },
    );

    const handleBatchSetPriority = compileExpression<(priority: number) => Promise<void>>(
      prioSrc,
      'TasksScreen.handleBatchSetPriority',
      {
        onBatchSetPriority: (ids: string[], priority: number) => {
          const deferred = createDeferred<void>();
          prioCalls.push({ ids, priority, deferred });
          return deferred.promise;
        },
        batchBusyRef,
        selectedTaskListRef,
        mountedRef,
        setBatchPrioSheetOpen: (v: boolean) => {
          prioSheetOpen = v;
        },
        setBatchBusy: (v: boolean) => busyStates.push(v),
        exitSelectMode: () => {
          exitCount++;
        },
        Haptics: makeFakeHaptics(),
      },
    );

    // Rapid double-tap on "今天" -> only 1 call
    const p1 = handleBatchSetDue('2026-12-20');
    const p2 = handleBatchSetDue('2026-12-20');
    assert.equal(batchBusyRef.current, true);
    assert.equal(dueCalls.length, 1);
    assert.deepEqual(dueCalls[0].ids, ['t1', 't2']);

    // Cross-action tap on priority sheet while due is in-flight is also blocked!
    await handleBatchSetPriority(3);
    assert.equal(prioCalls.length, 0);

    dueCalls[0].deferred.resolve();
    await Promise.all([p1, p2]);
    assert.equal(batchBusyRef.current, false);
    assert.equal(exitCount, 1);
    assert.deepEqual(busyStates, [true, false]);

    // Unmount mid-flight on priority update -> skips exitSelectMode and setBatchBusy(false)
    const p3 = handleBatchSetPriority(1);
    assert.equal(prioSheetOpen, false);
    assert.equal(prioCalls.length, 1);
    assert.equal(batchBusyRef.current, true);
    mountedRef.current = false;
    prioCalls[0].deferred.resolve();
    await p3;
    assert.equal(batchBusyRef.current, false);
    assert.equal(exitCount, 1, 'unmounted component must not call exitSelectMode');
    assert.deepEqual(busyStates, [true, false, true], 'unmounted component must not call setBatchBusy(false)');
  });

  it('handleBatchComplete sets batchBusyRef BEFORE Alert.alert, clears on cancel/dismiss, and guards unmount', async () => {
    const completeSrc = extractConstCallbackSource('src/screens/TasksScreen.tsx', 'handleBatchComplete');
    const batchBusyRef = { current: false };
    const mountedRef = { current: true };
    const selectedTaskListRef = {
      current: [{ id: 't10' }, { id: 't11' }] as MobileTaskSummary[],
    };
    const alerts: AlertCall[] = [];
    const busyStates: boolean[] = [];
    let exitCount = 0;
    const completeCalls: Array<{ ids: string[]; deferred: Deferred<void> }> = [];

    const Alert = {
      alert: (
        title: string,
        msg: string,
        buttons: AlertCall['buttons'],
        options?: AlertCall['options'],
      ) => {
        alerts.push({ title, msg, buttons, options });
      },
    };

    const handleBatchComplete = compileExpression<() => void>(
      completeSrc,
      'TasksScreen.handleBatchComplete',
      {
        onBatchCompleteTasks: (ids: string[]) => {
          const deferred = createDeferred<void>();
          completeCalls.push({ ids, deferred });
          return deferred.promise;
        },
        batchBusyRef,
        selectedTaskListRef,
        mountedRef,
        setBatchBusy: (v: boolean) => busyStates.push(v),
        exitSelectMode: () => {
          exitCount++;
        },
        Haptics: makeFakeHaptics(),
        Alert,
      },
    );

    // Double-tap before Alert opens -> only 1 Alert, batchBusyRef locked synchronously
    handleBatchComplete();
    handleBatchComplete();
    assert.equal(batchBusyRef.current, true);
    assert.equal(alerts.length, 1);

    // Cancel clears batchBusyRef
    alerts[0].buttons.find(b => b.style === 'cancel')?.onPress?.();
    assert.equal(batchBusyRef.current, false);

    // Dismiss clears batchBusyRef
    handleBatchComplete();
    assert.equal(alerts.length, 2);
    assert.equal(batchBusyRef.current, true);
    alerts[1].options?.onDismiss?.();
    assert.equal(batchBusyRef.current, false);

    // Confirm runs onBatchCompleteTasks and guards unmount
    handleBatchComplete();
    assert.equal(alerts.length, 3);
    alerts[2].buttons.find(b => b.style !== 'cancel')?.onPress?.();
    alerts[2].options?.onDismiss?.(); // Must not unlock while async call is running
    assert.equal(batchBusyRef.current, true);
    assert.equal(completeCalls.length, 1);
    assert.deepEqual(completeCalls[0].ids, ['t10', 't11']);

    mountedRef.current = false;
    completeCalls[0].deferred.resolve();
    await flushMicrotasks();
    assert.equal(batchBusyRef.current, false);
    assert.equal(exitCount, 0, 'unmounted component must not call exitSelectMode');
    assert.deepEqual(busyStates, [true], 'unmounted component must not call setBatchBusy(false)');
  });

  it('handlePostponeSingle deduplicates per taskId via postponingIdsRef and releases in finally', async () => {
    const singleSrc = extractConstCallbackSource('src/screens/TasksScreen.tsx', 'handlePostponeSingle');
    const postponingIdsRef = { current: new Set<string>() };
    const calls: Array<{ ids: string[]; deferred: Deferred<void> }> = [];

    const handlePostponeSingle = compileExpression<(taskId: string) => void>(
      singleSrc,
      'TasksScreen.handlePostponeSingle',
      {
        onPostponeTasks: (ids: string[]) => {
          const deferred = createDeferred<void>();
          calls.push({ ids, deferred });
          return deferred.promise;
        },
        postponingIdsRef,
      },
    );

    // Rapid double-tap on same task -> only 1 call
    handlePostponeSingle('task-1');
    handlePostponeSingle('task-1');
    assert.equal(calls.length, 1);
    assert.deepEqual(calls[0].ids, ['task-1']);
    assert.equal(postponingIdsRef.current.has('task-1'), true);

    // Different task can proceed concurrently
    handlePostponeSingle('task-2');
    assert.equal(calls.length, 2);
    assert.deepEqual(calls[1].ids, ['task-2']);

    // Failure on task-1 still removes it from postponingIdsRef in finally
    calls[0].deferred.reject(new Error('network error'));
    await flushMicrotasks();
    assert.equal(postponingIdsRef.current.has('task-1'), false);
    assert.equal(postponingIdsRef.current.has('task-2'), true);

    // Task-1 can be retried now
    handlePostponeSingle('task-1');
    assert.equal(calls.length, 3);
    calls[1].deferred.resolve();
    calls[2].deferred.resolve();
    await flushMicrotasks();
    assert.equal(postponingIdsRef.current.size, 0);
  });

  it('handlePostponeOverdue blocks synchronous double-taps via postponingOverdueRef and guards unmount', async () => {
    const overdueSrc = extractConstCallbackSource('src/screens/TasksScreen.tsx', 'handlePostponeOverdue');
    const postponingOverdueRef = { current: false };
    const mountedRef = { current: true };
    const batchStates: boolean[] = [];
    const calls: Array<{ ids: string[]; label?: string; deferred: Deferred<void> }> = [];

    const handlePostponeOverdue = compileExpression<(overdueIds: string[]) => void>(
      overdueSrc,
      'TasksScreen.handlePostponeOverdue',
      {
        onPostponeTasks: (ids: string[], label?: string) => {
          const deferred = createDeferred<void>();
          calls.push({ ids, label, deferred });
          return deferred.promise;
        },
        postponingOverdueRef,
        mountedRef,
        setPostponingBatch: (v: boolean) => batchStates.push(v),
        Haptics: makeFakeHaptics(),
      },
    );

    // Rapid double-tap before React re-renders -> only 1 call
    handlePostponeOverdue(['o1', 'o2']);
    handlePostponeOverdue(['o1', 'o2']);
    assert.equal(postponingOverdueRef.current, true);
    assert.equal(calls.length, 1);
    assert.deepEqual(calls[0].ids, ['o1', 'o2']);
    assert.equal(calls[0].label, '已逾期');

    // Unmount mid-flight -> finally resets ref without calling setPostponingBatch(false)
    mountedRef.current = false;
    calls[0].deferred.resolve();
    await flushMicrotasks();
    assert.equal(postponingOverdueRef.current, false);
    assert.deepEqual(batchStates, [true], 'unmounted component must not call setPostponingBatch(false)');
  });
});
