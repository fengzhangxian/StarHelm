import assert from 'node:assert/strict';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import path from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';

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

function extractJsxPropBySiblingLabel(
  relPath: string,
  componentName: string,
  labelValue: string,
  targetPropName: string,
): string {
  const { src, sf } = parseTsx(relPath);
  let found: string | null = null;

  const visit = (node: import('typescript').Node) => {
    if (found) return;
    if (
      (ts.isJsxSelfClosingElement(node) || ts.isJsxOpeningElement(node)) &&
      ts.isIdentifier(node.tagName) &&
      node.tagName.text === componentName
    ) {
      let hasLabel = false;
      let propExpr: import('typescript').Expression | null = null;
      for (const attr of node.attributes.properties) {
        if (!ts.isJsxAttribute(attr) || !ts.isIdentifier(attr.name) || !attr.initializer) continue;
        if (
          attr.name.text === 'label' &&
          ts.isStringLiteral(attr.initializer) &&
          attr.initializer.text === labelValue
        ) {
          hasLabel = true;
        }
        if (
          attr.name.text === targetPropName &&
          ts.isJsxExpression(attr.initializer) &&
          attr.initializer.expression
        ) {
          propExpr = attr.initializer.expression;
        }
      }
      if (hasLabel && propExpr) {
        found = src.slice(propExpr.getStart(sf), propExpr.getEnd());
        return;
      }
    }
    ts.forEachChild(node, visit);
  };

  visit(sf);
  assert.ok(found, `expected <${componentName} label="${labelValue}" ${targetPropName}={...} /> in ${relPath}`);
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
      if (--left <= 0) resolve();
      else queueMicrotask(step);
    };
    queueMicrotask(step);
  });
}

async function trackUnhandledRejections(fn: () => Promise<void>): Promise<unknown[]> {
  const unhandled: unknown[] = [];
  const onUnhandled = (reason: unknown) => {
    unhandled.push(reason);
  };
  process.on('unhandledRejection', onUnhandled);
  try {
    await fn();
    await flushMicrotasks();
    await new Promise<void>(resolve => setImmediate(resolve));
  } finally {
    process.off('unhandledRejection', onUnhandled);
  }
  return unhandled;
}

// ---------------------------------------------------------------------------
// W45-9: DispatchSheet — Unlock submittingRef on resolved early-return Promise
// ---------------------------------------------------------------------------

describe('W45-9: DispatchSheet handleDispatch settles submittingRef on resolved & rejected Promise', () => {
  it('unlocks submittingRef after resolved async onSubmit without toggling submitting prop, while blocking same-tick double-tap', async () => {
    const fnSrc = extractConstFnSource('src/components/DispatchSheet.tsx', 'handleDispatch');
    const submittingRef = { current: false };
    let submitCalls = 0;

    const handleDispatch = compileFn<() => void>(
      fnSrc,
      {
        tasks: [{ id: 'task-1', syncKey: 'local:task-1' }],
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
        // Early-return async onSubmit that resolves immediately without ever flipping `submitting` prop
        onSubmit: async () => {
          submitCalls++;
          return undefined;
        },
      },
      'DispatchSheet.handleDispatch.w45.test.cjs',
    );

    // Same-tick double-tap must invoke onSubmit strictly once
    handleDispatch();
    handleDispatch();
    assert.equal(submitCalls, 1, 'same-tick double-tap must invoke onSubmit strictly once');
    assert.equal(submittingRef.current, true, 'submittingRef must be locked synchronously');

    // After microtasks flush, resolved promise must unlock submittingRef even though `submitting` stayed false
    await flushMicrotasks();
    assert.equal(submittingRef.current, false, 'resolved async onSubmit must unlock submittingRef');

    // A subsequent tap must now succeed
    handleDispatch();
    assert.equal(submitCalls, 2, 'second tap after settlement must succeed');
    assert.equal(submittingRef.current, true);
    await flushMicrotasks();
    assert.equal(submittingRef.current, false);
  });

  it('keeps submittingRef locked while async Promise is pending, unlocks on resolve/reject, and preserves sync undefined behavior', async () => {
    const fnSrc = extractConstFnSource('src/components/DispatchSheet.tsx', 'handleDispatch');
    const submittingRef = { current: false };
    let submitCalls = 0;
    let nextReturn: unknown = undefined;

    const handleDispatch = compileFn<() => void>(
      fnSrc,
      {
        tasks: [{ id: 'task-2', syncKey: 'local:task-2' }],
        stationId: 'codex',
        submittingRef,
        submitting: false,
        spacePeers: [],
        targetHostId: '',
        isBatch: false,
        strategy: 'single',
        subAgent: '',
        model: '',
        effort: '',
        isCrossHost: false,
        repoPath: '',
        repoCanonicalId: '',
        isGitWorkspace: false,
        selectedPeerRepo: null,
        useWorktree: true,
        extraNotes: '',
        Haptics: {
          ImpactFeedbackStyle: { Medium: 'medium' },
          impactAsync: () => Promise.resolve(),
        },
        onSubmit: () => {
          submitCalls++;
          return nextReturn;
        },
      },
      'DispatchSheet.handleDispatch.w45.pending.test.cjs',
    );

    // 1) Pending deferred promise stays locked across microtasks until resolved
    const defOk = createDeferred<void>();
    nextReturn = defOk.promise;
    handleDispatch();
    handleDispatch();
    assert.equal(submitCalls, 1);
    await flushMicrotasks();
    assert.equal(submittingRef.current, true, 'must stay locked while promise is pending');
    defOk.resolve();
    await flushMicrotasks();
    assert.equal(submittingRef.current, false, 'must unlock once promise resolves');

    // 2) Rejected promise unlocks cleanly without unhandled rejection
    const defErr = createDeferred<void>();
    nextReturn = defErr.promise;
    const unhandled = await trackUnhandledRejections(async () => {
      handleDispatch();
      assert.equal(submitCalls, 2);
      assert.equal(submittingRef.current, true);
      defErr.reject(new Error('dispatch failed'));
      await flushMicrotasks();
    });
    assert.equal(unhandled.length, 0);
    assert.equal(submittingRef.current, false);

    // 3) Synchronous undefined return stays locked for prop-driven unlock (wave35 compat)
    nextReturn = undefined;
    handleDispatch();
    assert.equal(submitCalls, 3);
    await flushMicrotasks();
    assert.equal(submittingRef.current, true, 'sync undefined return keeps submittingRef locked until prop reset');
  });
});

// ---------------------------------------------------------------------------
// W45-10: SettingsScreen — DND Validation/Draft & Action Button In-Flight Locks
// ---------------------------------------------------------------------------

describe('W45-10: SettingsScreen DND validation, draft commit, and action button in-flight locks', () => {
  function loadIsValidDndTime() {
    const src = extractExportedFnSource('src/screens/SettingsScreen.tsx', 'isValidDndTime');
    return compileFn<(raw: string) => boolean>(src, {}, 'SettingsScreen.isValidDndTime.test.cjs');
  }

  it('isValidDndTime accurately validates 24-hour HH:MM matrix', () => {
    const isValidDndTime = loadIsValidDndTime();

    for (const valid of ['00:00', '08:00', '09:59', '12:30', '19:05', '23:59', '  23:00  ']) {
      assert.equal(isValidDndTime(valid), true, `expected "${valid}" to be valid`);
    }

    for (const invalid of [
      '24:00',
      '23:60',
      '23:',
      '9:00',
      '23',
      '2',
      '',
      '   ',
      'ab:cd',
      '23:00:00',
      '-1:00',
    ]) {
      assert.equal(isValidDndTime(invalid), false, `expected "${invalid}" to be invalid`);
    }
  });

  it('DND draft editing does NOT fire onUpdateNotifPrefs on partial keystrokes and commits valid time once on blur/endEditing', () => {
    const isValidDndTime = loadIsValidDndTime();
    const changeSrc = extractConstFnSource('src/screens/SettingsScreen.tsx', 'handleChangeDndDraft');
    const commitSrc = extractConstFnSource('src/screens/SettingsScreen.tsx', 'commitDndDraft');

    let dndStartDraft = '';
    let dndEndDraft = '';
    let dndHint = '';
    const dndStartDraftRef = { current: '' };
    const dndEndDraftRef = { current: '' };
    const lastCommittedDndRef = { current: { dndStart: '', dndEnd: '' } };
    const notifPrefs = {
      notifyCheckpoint: true,
      notifyDone: true,
      notifyCodeReview: true,
      dndStart: '',
      dndEnd: '',
    };
    const updates: Array<Record<string, unknown>> = [];
    const alerts: Array<[string, string]> = [];

    const bindings = {
      dndStartDraftRef,
      dndEndDraftRef,
      lastCommittedDndRef,
      notifPrefs,
      isValidDndTime,
      setDndStartDraft: (v: string) => {
        dndStartDraft = v;
      },
      setDndEndDraft: (v: string) => {
        dndEndDraft = v;
      },
      setDndHint: (v: string) => {
        dndHint = v;
      },
      onUpdateNotifPrefs: (next: Record<string, unknown>) => {
        updates.push(next);
      },
      Alert: {
        alert: (title: string, msg: string) => alerts.push([title, msg]),
      },
    };

    const handleChangeDndDraft = compileFn<(field: 'dndStart' | 'dndEnd', value: string) => void>(
      changeSrc,
      bindings,
      'SettingsScreen.handleChangeDndDraft.test.cjs',
    );
    const commitDndDraft = compileFn<(field: 'dndStart' | 'dndEnd', explicitValue?: string) => void>(
      commitSrc,
      bindings,
      'SettingsScreen.commitDndDraft.test.cjs',
    );

    // 1) Partial keystrokes update local draft without calling onUpdateNotifPrefs
    for (const partial of ['2', '23', '23:', '23:0', '23:00']) {
      handleChangeDndDraft('dndStart', partial);
    }
    assert.equal(dndStartDraft, '23:00');
    assert.equal(updates.length, 0, 'partial keystrokes must never call onUpdateNotifPrefs');

    // 2) Back-to-back onEndEditing + onBlur commits valid "23:00" strictly once
    commitDndDraft('dndStart');
    commitDndDraft('dndStart');
    assert.equal(updates.length, 1, 'valid DND time must commit strictly once across onEndEditing + onBlur');
    assert.equal(updates[0].dndStart, '23:00');
    assert.equal(alerts.length, 0);
    assert.equal(dndHint, '');

    // 3) Invalid draft on blur resets draft back to saved value, shows Alert once, and does NOT call onUpdateNotifPrefs
    handleChangeDndDraft('dndStart', '24:00');
    commitDndDraft('dndStart');
    commitDndDraft('dndStart');
    assert.equal(updates.length, 1, 'invalid DND time must not call onUpdateNotifPrefs');
    assert.equal(dndStartDraft, '23:00', 'invalid draft must revert to last saved DND value');
    assert.equal(alerts.length, 1, 'invalid blur must alert once');
    assert.ok(dndHint.length > 0, 'invalid blur must set inline hint');

    // 4) Clearing DND to empty string commits once without alert
    handleChangeDndDraft('dndStart', '   ');
    commitDndDraft('dndStart');
    assert.equal(updates.length, 2);
    assert.equal(updates[1].dndStart, '');
    assert.equal(dndStartDraft, '');
    assert.equal(alerts.length, 1);

    // 5) Verify JSX wires DND TextInputs to local draft handlers (not direct onUpdateNotifPrefs)
    const src = readMobileFile('src/screens/SettingsScreen.tsx');
    assert.match(src, /value=\{dndStartDraft\}/);
    assert.match(src, /onChangeText=\{v => handleChangeDndDraft\('dndStart', v\)\}/);
    assert.match(src, /onEndEditing=\{\(\) => commitDndDraft\('dndStart'\)\}/);
    assert.match(src, /onBlur=\{\(\) => commitDndDraft\('dndStart'\)\}/);
    assert.match(src, /value=\{dndEndDraft\}/);
    assert.match(src, /onChangeText=\{v => handleChangeDndDraft\('dndEnd', v\)\}/);
  });

  it('handleTestHostNotification enforces synchronous double-tap lock, error Alert, and mountedRef guard', async () => {
    const fnSrc = extractConstFnSource('src/screens/SettingsScreen.tsx', 'handleTestHostNotification');
    const testingHostNotifRef = { current: false };
    const mountedRef = { current: true };
    const stateHistory: boolean[] = [];
    const alerts: Array<[string, string]> = [];
    let calls = 0;
    let activeDef = createDeferred<void>();

    const handleTestHostNotification = compileFn<() => Promise<void>>(
      fnSrc,
      {
        conn: { state: 'connected' },
        testingHostNotifRef,
        mountedRef,
        setTestingHostNotif: (v: boolean) => stateHistory.push(v),
        onTestHostNotification: () => {
          calls++;
          return activeDef.promise;
        },
        Alert: {
          alert: (title: string, msg: string) => alerts.push([title, msg]),
        },
      },
      'SettingsScreen.handleTestHostNotification.test.cjs',
    );

    // 1) Same-tick double-tap invokes onTestHostNotification strictly once
    const p1 = handleTestHostNotification();
    const p2 = handleTestHostNotification();
    assert.equal(calls, 1, 'same-tick double-tap must invoke onTestHostNotification strictly once');
    assert.equal(testingHostNotifRef.current, true);
    assert.deepEqual(stateHistory, [true]);

    activeDef.resolve();
    await Promise.all([p1, p2]);
    assert.equal(testingHostNotifRef.current, false);
    assert.deepEqual(stateHistory, [true, false]);
    assert.equal(alerts.length, 0);

    // 2) Rejection surfaces Alert.alert and unlocks cleanly with zero unhandled rejections
    activeDef = createDeferred<void>();
    const unhandled = await trackUnhandledRejections(async () => {
      const pErr = handleTestHostNotification();
      activeDef.reject(new Error('host offline'));
      await pErr;
    });
    assert.equal(unhandled.length, 0);
    assert.equal(calls, 2);
    assert.equal(testingHostNotifRef.current, false);
    assert.deepEqual(alerts, [['电脑测试通知失败', 'host offline']]);

    // 3) Unmounted component skips Alert and setState in catch/finally while still releasing ref lock
    alerts.length = 0;
    stateHistory.length = 0;
    activeDef = createDeferred<void>();
    const pUnmount = handleTestHostNotification();
    mountedRef.current = false;
    activeDef.reject(new Error('late error'));
    await pUnmount;
    assert.equal(testingHostNotifRef.current, false, 'ref lock must still release after unmount');
    assert.equal(alerts.length, 0, 'must not show Alert after unmount');
    assert.deepEqual(stateHistory, [true], 'must not call setTestingHostNotif(false) after unmount');
  });

  it('local test notification button enforces synchronous testingLocalNotifRef lock when mounted', async () => {
    const exprSrc = extractJsxPropBySiblingLabel(
      'src/screens/SettingsScreen.tsx',
      'GlassButton',
      '发送本机测试提醒',
      'onPress',
    );
    const testingLocalNotifRef = { current: false };
    const mountedRef = { current: true };
    const stateHistory: boolean[] = [];
    const alerts: Array<[string, string]> = [];
    let calls = 0;
    const def = createDeferred<boolean>();

    const onPress = compileFn<() => Promise<void>>(
      exprSrc,
      {
        notifPrefs: { notifyCheckpoint: true, notifyDone: true, notifyCodeReview: true, dndStart: '', dndEnd: '' },
        testingLocalNotifRef,
        mountedRef,
        setTestingLocalNotif: (v: boolean) => stateHistory.push(v),
        triggerLocalAlertNotification: () => {
          calls++;
          return def.promise;
        },
        Alert: {
          alert: (title: string, msg: string) => alerts.push([title, msg]),
        },
      },
      'SettingsScreen.localTestNotif.w45.test.cjs',
    );

    const p1 = onPress();
    const p2 = onPress();
    assert.equal(calls, 1, 'same-tick double-tap must trigger local notification strictly once');
    assert.equal(testingLocalNotifRef.current, true);
    assert.deepEqual(stateHistory, [true]);

    def.resolve(true);
    await Promise.all([p1, p2]);
    assert.equal(testingLocalNotifRef.current, false);
    assert.deepEqual(stateHistory, [true, false]);
    assert.equal(alerts.length, 0);
  });

  it('split max-concurrency and ambiguity-policy actions share synchronous savingSplitPrefRef lock and catch errors safely', async () => {
    const concSrc = extractConstFnSource('src/screens/SettingsScreen.tsx', 'handleChangeSplitMaxConcurrency');
    const policySrc = extractConstFnSource('src/screens/SettingsScreen.tsx', 'handleChangeSplitAmbiguityPolicy');

    const savingSplitPrefRef = { current: false };
    const mountedRef = { current: true };
    const stateHistory: boolean[] = [];
    const alerts: Array<[string, string]> = [];
    const concCalls: number[] = [];
    const policyCalls: string[] = [];
    let concDef = createDeferred<void>();
    let policyDef = createDeferred<void>();

    const sharedBindings = {
      conn: { state: 'connected' },
      savingSplitPrefRef,
      mountedRef,
      splitMaxConcurrency: 3,
      splitAmbiguityPolicy: 'draft_with_warning',
      setSavingSplitPref: (v: boolean) => stateHistory.push(v),
      Haptics: { selectionAsync: () => Promise.resolve() },
      Alert: {
        alert: (title: string, msg: string) => alerts.push([title, msg]),
      },
      onChangeSplitMaxConcurrency: (n: number) => {
        concCalls.push(n);
        return concDef.promise;
      },
      onChangeSplitAmbiguityPolicy: (p: string) => {
        policyCalls.push(p);
        return policyDef.promise;
      },
    };

    const handleChangeSplitMaxConcurrency = compileFn<(n: number) => Promise<void>>(
      concSrc,
      sharedBindings,
      'SettingsScreen.handleChangeSplitMaxConcurrency.test.cjs',
    );
    const handleChangeSplitAmbiguityPolicy = compileFn<(p: 'draft_with_warning' | 'clarify_first') => Promise<void>>(
      policySrc,
      sharedBindings,
      'SettingsScreen.handleChangeSplitAmbiguityPolicy.test.cjs',
    );

    // 1) Same-tick double-tap on concurrency + overlapping policy tap: only first call fires
    const p1 = handleChangeSplitMaxConcurrency(4);
    const p2 = handleChangeSplitMaxConcurrency(5);
    const p3 = handleChangeSplitAmbiguityPolicy('clarify_first');
    assert.deepEqual(concCalls, [4], 'same-tick double-tap must invoke onChangeSplitMaxConcurrency once');
    assert.deepEqual(policyCalls, [], 'overlapping policy tap must be blocked while split pref save is in flight');
    assert.equal(savingSplitPrefRef.current, true);

    concDef.resolve();
    await Promise.all([p1, p2, p3]);
    assert.equal(savingSplitPrefRef.current, false);
    assert.deepEqual(stateHistory, [true, false]);

    // 2) Policy save rejection alerts user and unlocks cleanly with zero unhandled rejections
    const unhandled = await trackUnhandledRejections(async () => {
      const pPolicy = handleChangeSplitAmbiguityPolicy('clarify_first');
      const pDup = handleChangeSplitAmbiguityPolicy('clarify_first');
      assert.deepEqual(policyCalls, ['clarify_first']);
      assert.equal(savingSplitPrefRef.current, true);
      policyDef.reject(new Error('rpc rejected'));
      await Promise.all([pPolicy, pDup]);
    });
    assert.equal(unhandled.length, 0);
    assert.equal(savingSplitPrefRef.current, false);
    assert.deepEqual(alerts, [['保存需求歧义策略失败', 'rpc rejected']]);
  });
});
