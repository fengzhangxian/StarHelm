import assert from 'node:assert/strict';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import path from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import { formatLocalYMD, parseLocalQuickInput } from '../src/widget/widgetSync.ts';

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

function extractJsxPropExpr(relPath: string, componentName: string, propName: string): string {
  const { src, sf } = parseTsx(relPath);
  let found: string | null = null;

  const visit = (node: import('typescript').Node) => {
    if (found) return;
    if (
      (ts.isJsxSelfClosingElement(node) || ts.isJsxOpeningElement(node)) &&
      ts.isIdentifier(node.tagName) &&
      node.tagName.text === componentName
    ) {
      for (const attr of node.attributes.properties) {
        if (
          ts.isJsxAttribute(attr) &&
          ts.isIdentifier(attr.name) &&
          attr.name.text === propName &&
          attr.initializer &&
          ts.isJsxExpression(attr.initializer) &&
          attr.initializer.expression
        ) {
          found = src.slice(attr.initializer.expression.getStart(sf), attr.initializer.expression.getEnd());
          return;
        }
      }
    }
    ts.forEachChild(node, visit);
  };

  visit(sf);
  assert.ok(found, `expected JSX prop ${componentName}.${propName} in ${relPath}`);
  return found;
}

function addDaysLocal(d: Date, delta: number): Date {
  const n = new Date(d.getFullYear(), d.getMonth(), d.getDate(), 0, 0, 0, 0);
  n.setDate(n.getDate() + delta);
  return n;
}

function resolveQuickCreateDue(customDue: string, parsedDue: string, fallbackDue: string): string {
  return customDue.trim() || parsedDue.trim() || fallbackDue.trim();
}

interface QuickCreateAIResultFixture {
  title?: string;
  description?: string;
  due?: string;
  priority?: number;
  engine?: string;
}

interface QuickCreateHarness {
  mountedRef: { current: boolean };
  openSeqRef: { current: number };
  submittingRef: { current: boolean };
  closeCalls: () => number;
  getState: () => {
    title: string;
    desc: string;
    priority: number;
    prioManuallySet: boolean;
    customDue: string;
    aiBusy: boolean;
    aiNote: string;
    err: string;
    submitting: boolean;
    connected: boolean;
  };
  setState: (patch: Partial<{
    title: string;
    desc: string;
    priority: number;
    prioManuallySet: boolean;
    customDue: string;
    aiBusy: boolean;
    aiNote: string;
    err: string;
    submitting: boolean;
    connected: boolean;
  }>) => void;
  simulateCloseAndReopen: () => void;
  simulateUnmount: () => void;
  handleAiParse: () => Promise<void>;
  handleSave: (dispatchAfter?: boolean) => Promise<void>;
  resetAndClose: () => void;
}

function createQuickCreateHarness(opts: {
  onAiParse?: (rawText: string, hasImage: boolean) => Promise<QuickCreateAIResultFixture | null>;
  onCreate?: (payload: Record<string, unknown>) => Promise<void>;
}): QuickCreateHarness {
  const rel = 'src/components/QuickCreateSheet.tsx';
  const handleAiParseSrc = extractConstCallbackSource(rel, 'handleAiParse');
  const resetAndCloseSrc = extractConstCallbackSource(rel, 'resetAndClose');
  const handleSaveSrc = extractConstCallbackSource(rel, 'handleSave');

  const source = `
    let title = '';
    let desc = '';
    let mdPreview = false;
    let expanded = false;
    let duePreset = 'today';
    let customStartAt = '';
    let customDue = '';
    let dpTime = '';
    let datePickerOpen = false;
    let priority = 0;
    let prioManuallySet = false;
    let images = [];
    let targetHostId = '';
    let aiBusy = false;
    let aiNote = '';
    let err = '';
    let submitting = false;
    let connected = true;
    let closeCount = 0;

    const mountedRef = { current: true };
    const openSeqRef = { current: 1 };
    const submittingRef = { current: false };

    const setTitle = (v) => { title = typeof v === 'function' ? v(title) : v; };
    const setDesc = (v) => { desc = typeof v === 'function' ? v(desc) : v; };
    const setMdPreview = (v) => { mdPreview = typeof v === 'function' ? v(mdPreview) : v; };
    const setExpanded = (v) => { expanded = typeof v === 'function' ? v(expanded) : v; };
    const setDuePreset = (v) => { duePreset = typeof v === 'function' ? v(duePreset) : v; };
    const setCustomStartAt = (v) => { customStartAt = typeof v === 'function' ? v(customStartAt) : v; };
    const setCustomDue = (v) => { customDue = typeof v === 'function' ? v(customDue) : v; };
    const setDpTime = (v) => { dpTime = typeof v === 'function' ? v(dpTime) : v; };
    const setDatePickerOpen = (v) => { datePickerOpen = typeof v === 'function' ? v(datePickerOpen) : v; };
    const setPriority = (v) => { priority = typeof v === 'function' ? v(priority) : v; };
    const setPrioManuallySet = (v) => { prioManuallySet = typeof v === 'function' ? v(prioManuallySet) : v; };
    const setImages = (v) => { images = typeof v === 'function' ? v(images) : v; };
    const setAiBusy = (v) => { aiBusy = typeof v === 'function' ? v(aiBusy) : v; };
    const setAiNote = (v) => { aiNote = typeof v === 'function' ? v(aiNote) : v; };
    const setErr = (v) => { err = typeof v === 'function' ? v(err) : v; };
    const onClose = () => { closeCount += 1; };

    const handleAiParse = ${handleAiParseSrc};
    const resetAndClose = ${resetAndCloseSrc};
    const handleSave = ${handleSaveSrc};

    module.exports = {
      mountedRef,
      openSeqRef,
      submittingRef,
      closeCalls: () => closeCount,
      getState: () => ({
        title,
        desc,
        priority,
        prioManuallySet,
        customDue,
        aiBusy,
        aiNote,
        err,
        submitting,
        connected,
      }),
      setState: (patch) => {
        if ('title' in patch) title = patch.title;
        if ('desc' in patch) desc = patch.desc;
        if ('priority' in patch) priority = patch.priority;
        if ('prioManuallySet' in patch) prioManuallySet = patch.prioManuallySet;
        if ('customDue' in patch) customDue = patch.customDue;
        if ('aiBusy' in patch) aiBusy = patch.aiBusy;
        if ('aiNote' in patch) aiNote = patch.aiNote;
        if ('err' in patch) err = patch.err;
        if ('submitting' in patch) submitting = patch.submitting;
        if ('connected' in patch) connected = patch.connected;
      },
      simulateCloseAndReopen: () => {
        // Mirrors visible: true -> false then false -> true effect transitions
        openSeqRef.current += 1;
        setAiBusy(false);
        openSeqRef.current += 1;
        setAiBusy(false);
      },
      simulateUnmount: () => {
        mountedRef.current = false;
        openSeqRef.current += 1;
      },
      handleAiParse,
      handleSave,
      resetAndClose,
    };
  `;

  const transpiled = ts.transpileModule(source, {
    compilerOptions: {
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2022,
    },
  });

  const mod: { exports: unknown } = { exports: {} };
  const factory = vm.runInThisContext(
    `(function(module, exports, parseLocalQuickInput, formatLocalYMD, addDaysLocal, resolveQuickCreateDue, onAiParse, onCreate) {\n${transpiled.outputText}\n})`,
    { filename: 'QuickCreateSheet.wave30.harness.cjs' },
  ) as (...args: unknown[]) => void;

  factory(
    mod,
    mod.exports,
    parseLocalQuickInput,
    formatLocalYMD,
    addDaysLocal,
    resolveQuickCreateDue,
    opts.onAiParse,
    opts.onCreate ?? (async () => {}),
  );

  return mod.exports as QuickCreateHarness;
}

describe('Wave-30 #6: QuickCreateSheet stale AI-parse isolation & synchronous double-tap save guard', () => {
  it('ignores stale onAiParse result after close/reopen so new sheet fields are never overwritten', async () => {
    const firstAi = createDeferred<QuickCreateAIResultFixture | null>();
    let calls = 0;

    const h = createQuickCreateHarness({
      onAiParse: async () => {
        calls += 1;
        return firstAi.promise;
      },
    });

    h.setState({ title: '旧任务草稿', desc: '旧描述' });
    const p1 = h.handleAiParse();
    assert.equal(calls, 1);
    assert.equal(h.getState().aiBusy, true);

    // User closes and reopens QuickCreateSheet, then types a fresh task
    h.simulateCloseAndReopen();
    assert.equal(h.getState().aiBusy, false);
    h.setState({
      title: '新任务标题',
      desc: '新任务描述',
      priority: 1,
      customDue: '2026-12-29',
      aiNote: '',
    });

    // Stale AI parse from session #1 finally resolves
    firstAi.resolve({
      title: '被旧 AI 覆盖的标题',
      description: '被旧 AI 覆盖的描述',
      priority: 5,
      due: '2026-12-22 10:00',
      engine: 'cloud',
    });
    await p1;

    assert.equal(h.getState().title, '新任务标题');
    assert.equal(h.getState().desc, '新任务描述');
    assert.equal(h.getState().priority, 1);
    assert.equal(h.getState().customDue, '2026-12-29');
    assert.equal(h.getState().aiNote, '');
  });

  it('prevents stale AI parse rejection/finally from clobbering a newer in-flight AI parse', async () => {
    const firstAi = createDeferred<QuickCreateAIResultFixture | null>();
    const secondAi = createDeferred<QuickCreateAIResultFixture | null>();
    let idx = 0;

    const h = createQuickCreateHarness({
      onAiParse: async () => {
        idx += 1;
        return idx === 1 ? firstAi.promise : secondAi.promise;
      },
    });

    h.setState({ title: '第一次解析' });
    const p1 = h.handleAiParse();

    // Close & reopen, then kick off a second AI parse
    h.simulateCloseAndReopen();
    h.setState({ title: '第二次解析' });
    const p2 = h.handleAiParse();
    assert.equal(h.getState().aiBusy, true);

    // First parse fails while second is still running
    firstAi.reject(new Error('stale timeout'));
    await p1;

    assert.equal(h.getState().aiBusy, true, 'stale finally must NOT clear aiBusy of active parse');
    assert.equal(h.getState().err, '', 'stale catch must NOT overwrite err on reopened sheet');

    // Second parse resolves cleanly
    secondAi.resolve({
      title: '第二次整理完成',
      priority: 3,
      due: '2026-12-30 14:00',
      engine: 'llm',
    });
    await p2;

    assert.equal(h.getState().title, '第二次整理完成');
    assert.equal(h.getState().priority, 3);
    assert.equal(h.getState().customDue, '2026-12-30 14:00');
    assert.equal(h.getState().aiBusy, false);
  });

  it('drops stale AI parse result if component unmounts before resolution', async () => {
    const pendingAi = createDeferred<QuickCreateAIResultFixture | null>();
    const h = createQuickCreateHarness({
      onAiParse: async () => pendingAi.promise,
    });

    h.setState({ title: '卸载前标题' });
    const p = h.handleAiParse();
    h.simulateUnmount();

    pendingAi.resolve({ title: '卸载后返回', priority: 5 });
    await p;

    assert.equal(h.getState().title, '卸载前标题');
    assert.equal(h.getState().priority, 0);
  });

  it('blocks synchronous double-taps in handleSave via submittingRef even when submitting prop stays false', async () => {
    const createDeferred1 = createDeferred<void>();
    const payloads: Array<Record<string, unknown>> = [];

    const h = createQuickCreateHarness({
      onCreate: async payload => {
        payloads.push(payload);
        // Simulate offline mode where App.tsx awaits loadOfflineMailboxConfig() before setBusy(true)
        await createDeferred1.promise;
      },
    });

    h.setState({ title: '离线双点防重测试', submitting: false, connected: false });

    const tap1 = h.handleSave(false);
    const tap2 = h.handleSave(false);
    const tap3 = h.handleSave(true);

    assert.equal(h.submittingRef.current, true);
    assert.equal(payloads.length, 1, 'rapid double-taps must invoke onCreate strictly once');

    createDeferred1.resolve();
    await Promise.all([tap1, tap2, tap3]);

    assert.equal(h.submittingRef.current, false, 'submittingRef must be released in finally');
    assert.equal(h.closeCalls(), 1);
  });

  it('releases submittingRef on create failure so the user can retry', async () => {
    let attempts = 0;
    const h = createQuickCreateHarness({
      onCreate: async () => {
        attempts += 1;
        if (attempts === 1) throw new Error('离线存储写入失败');
      },
    });

    h.setState({ title: '失败后重试测试' });
    await h.handleSave(false);

    assert.equal(attempts, 1);
    assert.equal(h.submittingRef.current, false);
    assert.equal(h.getState().err, '离线存储写入失败');
    assert.equal(h.closeCalls(), 0);

    await h.handleSave(false);
    assert.equal(attempts, 2);
    assert.equal(h.submittingRef.current, false);
    assert.equal(h.closeCalls(), 1);
  });

  it('QuickCreateSheet declares mountedRef, openSeqRef, submittingRef with unmount cleanup', () => {
    const src = readMobileFile('src/components/QuickCreateSheet.tsx');
    assert.match(src, /const mountedRef = useRef\(true\);/);
    assert.match(src, /const openSeqRef = useRef\(0\);/);
    assert.match(src, /const submittingRef = useRef\(false\);/);
    assert.match(src, /mountedRef\.current = false;[\s\S]*openSeqRef\.current \+= 1;/);
    assert.match(src, /if \(!title\.trim\(\) \|\| submittingRef\.current \|\| submitting\) return;/);
  });
});

describe('Wave-30 #4: Tasks source-sync error handling & live ActivityIndicator spinner', () => {
  it('handleSyncSourcesScreen guards offline state, alerts on error, and always clears syncingSources', async () => {
    const fnSrc = extractConstCallbackSource('App.tsx', 'handleSyncSourcesScreen');
    const alerts: Array<{ title: string; message: string }> = [];
    const calls: string[] = [];
    let syncingSources = false;
    let connState = 'disconnected';
    let shouldFail = false;

    const transpiled = ts.transpileModule(`module.exports = ${fnSrc};`, {
      compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
    });

    const mod: { exports: unknown } = { exports: {} };
    const factory = vm.runInThisContext(
      `(function(module, exports, activeHost, clientRef, connStateRef, setSyncingSources, refreshAllFromHost, Alert) {\n${transpiled.outputText}\n})`,
      { filename: 'handleSyncSourcesScreen.cjs' },
    ) as (...args: unknown[]) => void;

    const connStateRef = { get current() { return connState; } };
    const clientRef = {
      current: {
        call: async (action: string) => {
          calls.push(action);
          if (shouldFail) throw new Error('云效 token 已过期');
          return {};
        },
      },
    };
    factory(
      mod,
      mod.exports,
      { hostId: 'host-1' },
      clientRef,
      connStateRef,
      (v: boolean) => { syncingSources = v; },
      async () => { calls.push('refreshAllFromHost'); },
      { alert: (title: string, message: string) => alerts.push({ title, message }) },
    );

    const handleSyncSourcesScreen = mod.exports as () => Promise<void>;

    // 1) Offline guard: returns early without RPC or spinner hang
    await handleSyncSourcesScreen();
    assert.deepEqual(calls, []);
    assert.equal(syncingSources, false);
    assert.equal(alerts.length, 0);

    // 2) Online + RPC failure: caught, alerted, spinner reset
    connState = 'connected';
    shouldFail = true;
    await handleSyncSourcesScreen();
    assert.deepEqual(calls, ['mobile.syncSources']);
    assert.equal(syncingSources, false);
    assert.equal(alerts.length, 1);
    assert.equal(alerts[0].title, '同步来源失败');
    assert.match(alerts[0].message, /云效 token 已过期/);

    // 3) Online + success: syncs then refreshes and clears spinner
    calls.length = 0;
    alerts.length = 0;
    shouldFail = false;
    await handleSyncSourcesScreen();
    assert.deepEqual(calls, ['mobile.syncSources', 'refreshAllFromHost']);
    assert.equal(syncingSources, false);
    assert.equal(alerts.length, 0);
  });

  it('TasksScreen renders ActivityIndicator inside the source-sync button while syncingSources is true', () => {
    const src = readMobileFile('src/screens/TasksScreen.tsx');
    assert.match(src, /import\s*\{[\s\S]*\bActivityIndicator\b[\s\S]*\}\s*from\s*'react-native'/);

    const btnIdx = src.indexOf('accessibilityLabel="同步来源"');
    assert.ok(btnIdx >= 0, 'expected source-sync Pressable in TasksScreen.tsx');
    const btnEnd = src.indexOf('</Pressable>', btnIdx);
    assert.ok(btnEnd > btnIdx, 'expected closing </Pressable> for source-sync button');
    const btnBlock = src.slice(btnIdx, btnEnd);
    assert.match(btnBlock, /syncingSources\s*\?\s*\(\s*<ActivityIndicator\b[^>]*color=\{theme\.accent\}/);
    assert.match(btnBlock, /<Ionicons[\s\S]*name="sync-outline"/);
  });
});

describe('Wave-30 #5: Offline pull-to-refresh guards & awaited mobile.listSplitJobs', () => {
  it('Split, Automations, and CodeReview refresh/sync handlers require connected state and use try/finally', async () => {
    const splitRefreshSrc = extractJsxPropExpr('App.tsx', 'SplitWorkbenchScreen', 'onRefresh');
    const autoRefreshSrc = extractJsxPropExpr('App.tsx', 'AutomationsScreen', 'onRefresh');
    const crSyncSrc = extractJsxPropExpr('App.tsx', 'CodeReviewScreen', 'onSync');

    for (const [label, code] of [
      ['SplitWorkbenchScreen.onRefresh', splitRefreshSrc],
      ['AutomationsScreen.onRefresh', autoRefreshSrc],
      ['CodeReviewScreen.onSync', crSyncSrc],
    ] as const) {
      assert.match(code, /connStateRef\.current\s*!==\s*'connected'/, `${label} must guard offline state`);
      assert.match(code, /finally\s*\{\s*setRefreshing\(false\);\s*\}/, `${label} must clear refreshing in finally`);
    }

    // Execute Split & Automations handlers under offline & throwing online conditions
    const runHandler = async (
      fnSrc: string,
      connState: string,
      throwOnFetch: boolean,
    ): Promise<{ states: boolean[]; fetchCount: number }> => {
      const states: boolean[] = [];
      let fetchCount = 0;
      const transpiled = ts.transpileModule(`module.exports = ${fnSrc};`, {
        compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
      });
      const mod: { exports: unknown } = { exports: {} };
      const factory = vm.runInThisContext(
        `(function(module, exports, clientRef, activeHost, connStateRef, setRefreshing, refreshAllFromHost, refreshAutomationsFromHost, setCodeReviews, Alert) {\n${transpiled.outputText}\n})`,
        { filename: 'tab_refresh.cjs' },
      ) as (...args: unknown[]) => void;

      factory(
        mod,
        mod.exports,
        {
          current: {
            call: async () => {
              fetchCount += 1;
              if (throwOnFetch) throw new Error('network down');
              return { items: [] };
            },
          },
        },
        { hostId: 'host-1' },
        { current: connState },
        (v: boolean) => states.push(v),
        async () => {
          fetchCount += 1;
          if (throwOnFetch) throw new Error('boom');
        },
        async () => {
          fetchCount += 1;
          if (throwOnFetch) throw new Error('boom');
        },
        () => {},
        { alert: () => {} },
      );

      const fn = mod.exports as () => Promise<void>;
      try {
        await fn();
      } catch {
        // expected when throwOnFetch is true and handler propagates after finally
      }
      return { states, fetchCount };
    };

    for (const src of [splitRefreshSrc, autoRefreshSrc, crSyncSrc]) {
      const offline = await runHandler(src, 'reconnecting', false);
      assert.deepEqual(offline.states, [], 'offline pull-to-refresh must never start refreshing spinner');
      assert.equal(offline.fetchCount, 0, 'offline pull-to-refresh must not call host RPC');

      const onlineThrow = await runHandler(src, 'connected', true);
      assert.deepEqual(onlineThrow.states, [true, false], 'finally must always reset refreshing to false on error');
    }
  });

  it('refreshAllFromHost awaits mobile.listSplitJobs via Promise.allSettled and remains non-blocking on split error', async () => {
    const refreshSrc = extractConstCallbackSource('App.tsx', 'refreshAllFromHost');
    assert.doesNotMatch(
      refreshSrc,
      /void\s+client\s*\.call<[^>]*>\('mobile\.listSplitJobs'/,
      'mobile.listSplitJobs must no longer be fire-and-forget',
    );
    assert.match(refreshSrc, /Promise\.allSettled\(\[[\s\S]*mobile\.listSplitJobs[\s\S]*refreshAutomationsFromHost/);

    const buildRefreshHarness = (splitDeferred: Deferred<{ jobs?: Array<{ taskId: string }> }>) => {
      const appliedSplitJobs: Array<Array<{ taskId: string }>> = [];
      let cachedSaves = 0;
      let autoCalls = 0;

      const transpiled = ts.transpileModule(`module.exports = ${refreshSrc};`, {
        compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
      });
      const mod: { exports: unknown } = { exports: {} };
      const factory = vm.runInThisContext(
        `(function(module, exports, refreshInFlightRef, refreshPendingRef, refreshDebounceTimerRef, clientRef, setBootstrap, setDynamicStatutoryDays, spaceRouterRef, hostsRef, setHosts, savePairedHosts, enrichHostsConnectEnabled, reconcileSpacePeers, tasksHydratedRef, setTasks, setCodeReviews, applySplitJobs, refreshAutomationsFromHost, setCachedAt, scheduleSaveHostCache) {\n${transpiled.outputText}\n})`,
        { filename: 'refreshAllFromHost.cjs' },
      ) as (...args: unknown[]) => void;

      factory(
        mod,
        mod.exports,
        { current: null },
        { current: false },
        { current: null },
        { current: null },
        () => {},
        () => {},
        { current: { updateSpace: () => {} } },
        { current: [] },
        () => {},
        async () => {},
        (h: unknown) => h,
        (h: unknown) => h,
        { current: false },
        () => {},
        () => {},
        (jobs: Array<{ taskId: string }>) => appliedSplitJobs.push(jobs),
        async () => {
          autoCalls += 1;
          return { rules: [], runs: [] };
        },
        () => {},
        () => { cachedSaves += 1; },
      );

      const client = {
        call: async (action: string) => {
          if (action === 'mobile.bootstrap') return { codeReviewEnabled: false };
          if (action === 'mobile.listTasks') return { tasks: [] };
          if (action === 'mobile.listSplitJobs') return splitDeferred.promise;
          return {};
        },
      };

      const fn = mod.exports as (c: typeof client, hostId: string) => Promise<void>;
      return {
        run: () => fn(client, 'host-1'),
        appliedSplitJobs,
        getStats: () => ({ cachedSaves, autoCalls }),
      };
    };

    // Case 1: refreshAllFromHost waits until mobile.listSplitJobs resolves
    const d1 = createDeferred<{ jobs?: Array<{ taskId: string }> }>();
    const h1 = buildRefreshHarness(d1);
    let done1 = false;
    const p1 = h1.run().then(() => { done1 = true; });
    await new Promise(r => setTimeout(r, 20));
    assert.equal(done1, false, 'refreshAllFromHost must wait for mobile.listSplitJobs before resolving');

    d1.resolve({ jobs: [{ taskId: 'split-task-1' }] });
    await p1;
    assert.equal(done1, true);
    assert.deepEqual(h1.appliedSplitJobs, [[{ taskId: 'split-task-1' }]]);
    assert.equal(h1.getStats().autoCalls, 1);
    assert.equal(h1.getStats().cachedSaves, 1);

    // Case 2: mobile.listSplitJobs failure does NOT block automations or host cache save
    const d2 = createDeferred<{ jobs?: Array<{ taskId: string }> }>();
    const h2 = buildRefreshHarness(d2);
    d2.reject(new Error('split RPC timed out'));
    await h2.run();
    assert.deepEqual(h2.appliedSplitJobs, []);
    assert.equal(h2.getStats().autoCalls, 1);
    assert.equal(h2.getStats().cachedSaves, 1);
  });
});
