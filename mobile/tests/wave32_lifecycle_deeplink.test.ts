import assert from 'node:assert/strict';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import path from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import type { CodeReviewItem, PairedHostRecord } from '../src/types.ts';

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

interface ExtractedEffect {
  callbackSrc: string;
  deps: string[];
  depExprs: string[];
}

function extractUseEffectByMarker(relPath: string, marker: string): ExtractedEffect {
  const { src, sf } = parseTsx(relPath);
  const matches: ExtractedEffect[] = [];

  const visit = (node: import('typescript').Node) => {
    if (
      ts.isCallExpression(node) &&
      ts.isIdentifier(node.expression) &&
      node.expression.text === 'useEffect' &&
      node.arguments.length >= 2
    ) {
      const cbNode = node.arguments[0];
      const depsNode = node.arguments[1];
      const cbSrc = src.slice(cbNode.getStart(sf), cbNode.getEnd());
      if (cbSrc.includes(marker) && ts.isArrayLiteralExpression(depsNode)) {
        const depExprs = depsNode.elements.map(el => src.slice(el.getStart(sf), el.getEnd()).trim());
        const deps = depsNode.elements.map(el => (ts.isIdentifier(el) ? el.text : src.slice(el.getStart(sf), el.getEnd()).trim()));
        matches.push({ callbackSrc: cbSrc, deps, depExprs });
      }
    }
    ts.forEachChild(node, visit);
  };

  visit(sf);
  assert.equal(matches.length, 1, `expected exactly 1 useEffect matching "${marker}" in ${relPath}, found ${matches.length}`);
  return matches[0];
}

function compileEffectFn(
  effectSrc: string,
  bindings: Record<string, unknown>,
  filename: string,
): () => void | (() => void) {
  const transpiled = ts.transpileModule(`exports.fn = (${effectSrc});`, {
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
  return mod.exports.fn as () => void | (() => void);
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

function makeHost(hostId: string, spaceId = 'space-1', overrides: Partial<PairedHostRecord> = {}): PairedHostRecord {
  return {
    hostId,
    hostName: overrides.hostName ?? `Host ${hostId}`,
    hostPubKey: overrides.hostPubKey ?? 'pub',
    deviceId: overrides.deviceId ?? `dev-${hostId}`,
    relayUrl: overrides.relayUrl ?? 'wss://relay.example',
    lastRoutes: overrides.lastRoutes ?? [],
    spaceId,
    ...overrides,
  };
}

function makeCRItem(id: string, overrides: Partial<CodeReviewItem> = {}): CodeReviewItem {
  return {
    id,
    repoName: overrides.repoName ?? 'starhelm',
    localId: overrides.localId ?? '42',
    title: overrides.title ?? `CR ${id}`,
    displayTitle: overrides.displayTitle ?? `CR ${id}`,
    status: overrides.status ?? 'awaiting_confirm',
    summary: overrides.summary ?? 'Looks good',
    ...overrides,
  };
}

describe('Wave-32 M3 — AppState Foreground Resume effect stability', () => {
  it('uses stable primitive host/space IDs instead of mutable activeHost object in deps and body', () => {
    const effect = extractUseEffectByMarker('App.tsx', 'cli.onForegroundResume()');
    assert.equal(
      effect.depExprs.includes('activeHost'),
      false,
      `AppState resume effect must NOT depend on mutable activeHost object; got [${effect.depExprs.join(', ')}]`,
    );
    assert.ok(
      effect.depExprs.includes('resolvedActiveHostId'),
      `AppState resume effect must depend on stable resolvedActiveHostId; got [${effect.depExprs.join(', ')}]`,
    );
    assert.ok(
      effect.depExprs.includes('activeSpaceId'),
      `AppState resume effect must depend on stable activeSpaceId; got [${effect.depExprs.join(', ')}]`,
    );
    assert.equal(
      /\bactiveHost\b/.test(effect.callbackSrc),
      false,
      'AppState resume effect body must read latest host from hostsRef.current instead of closing over activeHost',
    );
  });

  it('onRoutesUpdated -> setHosts() during cli.onForegroundResume() does NOT abort drain/refresh, while real host switch DOES', async () => {
    const effect = extractUseEffectByMarker('App.tsx', 'cli.onForegroundResume()');

    const appStateListeners: Array<(state: string) => void> = [];
    let removedCount = 0;
    const AppState = {
      addEventListener: (_event: string, fn: (state: string) => void) => {
        appStateListeners.push(fn);
        return {
          remove: () => {
            removedCount++;
          },
        };
      },
    };

    const resumeDef = createDeferred<boolean>();
    const hostsRef = { current: [makeHost('host-1', 'space-A')] };
    const activeHostIdRef = { current: 'host-1' };
    const bootstrapRef = { current: { stations: [{ id: 'st-1', ready: true }] } };
    const getOrConnectPeerClientRef = { current: () => null };

    const cli = {
      onForegroundResume: async () => {
        // Simulate onRoutesUpdated -> setHosts() replacing host object reference mid-resume
        hostsRef.current = [
          makeHost('host-1', 'space-A', {
            lastConnectedAt: 1_700_000_000_000,
          }),
        ];
        return resumeDef.promise;
      },
      getStatus: () => ({ state: 'connected' as const }),
    };
    const clientRef = { current: cli };

    const widgetDrainCalls: Array<{ activeHostId?: string }> = [];
    const outboxDrainCalls: Array<{ activeHostId?: string; spaceId?: string }> = [];
    const refreshCalls: Array<{ hostId: string; delayMs: number }> = [];
    const outboxCounts: number[] = [];

    const runEffect = compileEffectFn(
      effect.callbackSrc,
      {
        AppState,
        flushPendingHostCaches: () => {},
        clientRef,
        activeHostIdRef,
        resolvedActiveHostId: 'host-1',
        activeSpaceId: 'space-A',
        hostsRef,
        bootstrapRef,
        getOrConnectPeerClientRef,
        drainWidgetAndOfflineQueues: async (
          _c: unknown,
          _st: unknown,
          _b: unknown,
          _q: unknown,
          opts: { activeHostId?: string },
        ) => {
          widgetDrainCalls.push({ activeHostId: opts.activeHostId });
          return { syncedCompletions: 1, syncedCreates: 0, syncedActions: 0 };
        },
        drainPendingOutbox: async (_c: unknown, opts: { activeHostId?: string; spaceId?: string }) => {
          outboxDrainCalls.push({ activeHostId: opts.activeHostId, spaceId: opts.spaceId });
          return { drained: 1, remaining: 0, failed: 0 };
        },
        loadPendingOutbox: async () => [],
        removePendingOutbox: async () => {},
        enqueuePendingOutbox: async () => {},
        setPendingOutboxCount: (n: number) => outboxCounts.push(n),
        scheduleRefreshAllFromHost: (_c: unknown, hostId: string, delayMs: number) => {
          refreshCalls.push({ hostId, delayMs });
        },
      },
      'App.foregroundResume.test.cjs',
    );

    const cleanup = runEffect();
    assert.equal(appStateListeners.length, 1, 'AppState listener must be registered');
    const emitAppState = appStateListeners[0];

    // Trigger foreground resume; because resolvedActiveHostId/activeSpaceId did not change on setHosts(), cleanup is NOT called
    emitAppState('active');
    resumeDef.resolve(true);
    await flushMicrotasks();

    assert.equal(removedCount, 0, 'effect cleanup must not run on host metadata update');
    assert.deepEqual(widgetDrainCalls, [{ activeHostId: 'host-1' }]);
    assert.deepEqual(outboxDrainCalls, [{ activeHostId: 'host-1', spaceId: 'space-A' }]);
    assert.deepEqual(outboxCounts, [0]);
    assert.deepEqual(refreshCalls, [{ hostId: 'host-1', delayMs: 120 }]);

    // Now simulate a real host switch tearing down the effect while a second resume is in flight
    const resumeDef2 = createDeferred<boolean>();
    cli.onForegroundResume = () => resumeDef2.promise;
    emitAppState('active');
    if (typeof cleanup === 'function') cleanup();
    resumeDef2.resolve(true);
    await flushMicrotasks();

    assert.equal(removedCount, 1);
    assert.equal(widgetDrainCalls.length, 1, 'cleanup resumeGen++ must abort stale host foreground drain');
    assert.equal(outboxDrainCalls.length, 1);
  });
});

describe('Wave-32 M3 — Connected Queue Drain effect stability', () => {
  it('depends on stable primitive IDs and guards redundant drains with lastConnectedDrainKeyRef', () => {
    const effect = extractUseEffectByMarker('App.tsx', 'prevConnStateForSyncRef.current');
    assert.equal(
      effect.depExprs.includes('activeHost'),
      false,
      `connected drain effect must NOT depend on mutable activeHost object; got [${effect.depExprs.join(', ')}]`,
    );
    assert.ok(effect.depExprs.includes('conn.state'));
    assert.ok(effect.depExprs.includes('resolvedActiveHostId'));
    assert.ok(effect.depExprs.includes('activeSpaceId'));
    assert.ok(
      effect.callbackSrc.includes('lastConnectedDrainKeyRef'),
      'connected drain effect must track lastConnectedDrainKeyRef',
    );
    assert.equal(
      /\bactiveHost\b/.test(effect.callbackSrc),
      false,
      'connected drain effect body must not close over mutable activeHost object',
    );
  });

  it('drains once per connected host/space transition, skips duplicate drains while connected, and drains again after reconnect or host switch', async () => {
    const effect = extractUseEffectByMarker('App.tsx', 'prevConnStateForSyncRef.current');

    const prevConnStateForSyncRef = { current: 'connecting' as string };
    const lastConnectedDrainKeyRef = { current: '' };
    const hostsRef = { current: [makeHost('host-1', 'space-A'), makeHost('host-2', 'space-B')] };
    const activeHostIdRef = { current: 'host-1' };
    const bootstrapRef = { current: { stations: [{ id: 'st-1', ready: true }] } };
    const tasksRef = { current: [] as unknown[] };
    const pendingDeepLinkTaskIdRef = { current: '' };
    const pendingDeepLinkSyncKeyRef = { current: '' };
    const getOrConnectPeerClientRef = { current: () => null };
    const openTaskDetailRef = { current: async () => {} };
    const openFetchedRemoteTaskDetailRef = { current: () => {} };

    let clientState = 'connected';
    const client = {
      getStatus: () => ({ state: clientState }),
      call: async () => ({}),
    };
    const clientRef = { current: client };

    const widgetDrainCalls: Array<{ activeHostId?: string }> = [];
    const outboxDrainCalls: Array<{ activeHostId?: string; spaceId?: string }> = [];
    const refreshCalls: Array<{ hostId: string; delayMs: number }> = [];

    const runWith = (connState: string, resolvedActiveHostId: string, activeSpaceId: string) => {
      activeHostIdRef.current = resolvedActiveHostId;
      const fn = compileEffectFn(
        effect.callbackSrc,
        {
          conn: { state: connState },
          prevConnStateForSyncRef,
          lastConnectedDrainKeyRef,
          clientRef,
          hostsRef,
          resolvedActiveHostId,
          activeHostIdRef,
          activeSpaceId,
          setOfflineMailboxMode: () => {},
          bootstrapRef,
          getOrConnectPeerClientRef,
          drainWidgetAndOfflineQueues: async (
            _c: unknown,
            _st: unknown,
            _b: unknown,
            _q: unknown,
            opts: { activeHostId?: string },
          ) => {
            widgetDrainCalls.push({ activeHostId: opts.activeHostId });
            return { syncedCompletions: 0, syncedCreates: 0, syncedActions: 0 };
          },
          drainPendingOutbox: async (_c: unknown, opts: { activeHostId?: string; spaceId?: string }) => {
            outboxDrainCalls.push({ activeHostId: opts.activeHostId, spaceId: opts.spaceId });
            return { drained: 0, remaining: 0, failed: 0 };
          },
          loadPendingOutbox: async () => [],
          removePendingOutbox: async () => {},
          enqueuePendingOutbox: async () => {},
          setPendingOutboxCount: () => {},
          scheduleRefreshAllFromHost: (_c: unknown, hostId: string, delayMs: number) => {
            refreshCalls.push({ hostId, delayMs });
          },
          pendingDeepLinkTaskIdRef,
          pendingDeepLinkSyncKeyRef,
          tasksRef,
          findTaskForDeepLink: () => null,
          openTaskDetailRef,
          openFetchedRemoteTaskDetailRef,
        },
        'App.connectedDrain.test.cjs',
      );
      return fn();
    };

    // 1. Initial transition connecting -> connected on host-1 drains once
    runWith('connected', 'host-1', 'space-A');
    await flushMicrotasks();
    assert.equal(widgetDrainCalls.length, 1);
    assert.equal(outboxDrainCalls.length, 1);
    assert.equal(refreshCalls.length, 1);
    assert.equal(lastConnectedDrainKeyRef.current, 'host-1|space-A');

    // 2. Metadata update while still connected on host-1 must NOT redundantly re-drain
    hostsRef.current = [makeHost('host-1', 'space-A', { lastConnectedAt: 9999 }), makeHost('host-2', 'space-B')];
    runWith('connected', 'host-1', 'space-A');
    await flushMicrotasks();
    assert.equal(widgetDrainCalls.length, 1, 'must not re-drain when already connected to same host/space');
    assert.equal(outboxDrainCalls.length, 1);

    // 3. Disconnect resets key; reconnect drains cleanly again
    runWith('offline', 'host-1', 'space-A');
    assert.equal(lastConnectedDrainKeyRef.current, '');
    runWith('connected', 'host-1', 'space-A');
    await flushMicrotasks();
    assert.equal(widgetDrainCalls.length, 2);
    assert.equal(outboxDrainCalls.length, 2);

    // 4. Mid-host-switch where React conn.state is still 'connected' from old host but new client is 'connecting'
    clientState = 'connecting';
    runWith('connected', 'host-2', 'space-B');
    await flushMicrotasks();
    assert.equal(widgetDrainCalls.length, 2, 'must not drain while new host client is still connecting');
    assert.equal(lastConnectedDrainKeyRef.current, '');

    // 5. New host-2 client finishes connecting -> drains for host-2
    clientState = 'connected';
    runWith('connected', 'host-2', 'space-B');
    await flushMicrotasks();
    assert.equal(widgetDrainCalls.length, 3);
    assert.deepEqual(outboxDrainCalls[2], { activeHostId: 'host-2', spaceId: 'space-B' });
    assert.equal(lastConnectedDrainKeyRef.current, 'host-2|space-B');
  });
});

describe('Wave-32 M4 — Defer CodeReview Push Deep-Links on Cold Start & Cross-Host Switch', () => {
  it('declares pendingDeepLinkCRIdRef and resolves deferred CR deep-links with primitive effect dependencies', () => {
    const src = readMobileFile('App.tsx');
    assert.ok(
      src.includes('pendingDeepLinkCRIdRef = useRef<string | null>(null)'),
      'App.tsx must declare pendingDeepLinkCRIdRef = useRef<string | null>(null)',
    );
    const resolver = extractUseEffectByMarker('App.tsx', 'const pendingCRId = pendingDeepLinkCRIdRef.current');
    assert.equal(
      resolver.depExprs.includes('bootstrap'),
      false,
      'CR deep-link resolver must use primitive bootstrapHostId/bootstrapCodeReviewEnabled instead of mutable bootstrap object',
    );
    assert.ok(resolver.depExprs.includes('conn.state'));
    assert.ok(resolver.depExprs.includes('resolvedActiveHostId'));
    assert.ok(resolver.depExprs.includes('bootstrapCodeReviewEnabled'));
  });

  function createDeepLinkHarness() {
    const subEffect = extractUseEffectByMarker('App.tsx', 'subscribePushDeepLinks(target =>');
    const resolverEffect = extractUseEffectByMarker('App.tsx', 'const pendingCRId = pendingDeepLinkCRIdRef.current');

    let pushHandler: ((target: Record<string, unknown>) => void) | null = null;
    const hostsRef = { current: [makeHost('host-A', 'space-1'), makeHost('host-B', 'space-1')] };
    const activeHostIdRef = { current: '' };
    const pushDeepLinkedHostRef = { current: '' };
    const connStateRef = { current: 'idle' as string };
    const bootstrapRef = { current: null as { hostId?: string; codeReviewEnabled?: boolean; syncSpace?: { peers?: unknown[] } } | null };
    const featurePrefsRef = { current: { codeReviewEnabled: false } };
    const tasksRef = { current: [] as unknown[] };
    const pendingDeepLinkTaskIdRef = { current: '' };
    const pendingDeepLinkSyncKeyRef = { current: '' };
    const pendingDeepLinkCRIdRef = { current: null as string | null };
    const pendingDeepLinkCRHostIdRef = { current: '' };
    const openTaskDetailRef = { current: async () => {} };
    const openFetchedRemoteTaskDetailRef = { current: () => {} };

    const tabChanges: string[] = [];
    const activeHostChanges: string[] = [];
    const selectedCRChanges: Array<CodeReviewItem | null> = [];
    const crDiffTexts: Array<string | null> = [];
    const rpcCalls: Array<{ action: string; payload: Record<string, unknown> }> = [];

    let clientState = 'idle';
    const makeClient = (crMap: Record<string, { item: CodeReviewItem; repoPath?: string }>) => ({
      getStatus: () => ({ state: clientState }),
      call: async (action: string, payload: Record<string, unknown>) => {
        rpcCalls.push({ action, payload });
        if (action === 'mobile.getCodeReview') {
          return crMap[String(payload.id || '')] || {};
        }
        return {};
      },
    });
    const clientRef: { current: ReturnType<typeof makeClient> | null } = { current: null };

    const subscribeFn = compileEffectFn(
      subEffect.callbackSrc,
      {
        subscribePushDeepLinks: (cb: (target: Record<string, unknown>) => void) => {
          pushHandler = cb;
          return () => {};
        },
        activeHostIdRef,
        connStateRef,
        bootstrapRef,
        hostsRef,
        resolvePushTargetHost: (
          target: { hostId?: string },
          _hosts: PairedHostRecord[],
          _online: Set<string>,
          curActive: string,
        ) => ({
          hostId: target.hostId || curActive || '',
        }),
        pushDeepLinkedHostRef,
        setActiveHostId: (id: string) => activeHostChanges.push(id),
        saveActiveHostId: async () => {},
        setSelectedTask: () => {},
        pendingDeepLinkTaskIdRef,
        pendingDeepLinkSyncKeyRef,
        pendingDeepLinkCRIdRef,
        pendingDeepLinkCRHostIdRef,
        featurePrefsRef,
        setTab: (t: string) => tabChanges.push(t),
        clientRef,
        setCrDiffText: (txt: string | null) => crDiffTexts.push(txt),
        setCrDiffError: () => {},
        setSelectedCR: (cr: CodeReviewItem | null) => selectedCRChanges.push(cr),
        tasksRef,
        findTaskForDeepLink: () => null,
        openTaskDetailRef,
        openFetchedRemoteTaskDetailRef,
        scheduleRefreshAllFromHost: () => {},
      },
      'App.pushDeepLinks.test.cjs',
    );
    subscribeFn();
    assert.ok(pushHandler, 'subscribePushDeepLinks callback must be registered');

    const runResolver = (opts: {
      connState: string;
      resolvedActiveHostId: string;
      bootstrap: { hostId?: string; codeReviewEnabled?: boolean } | null;
      featureCodeReviewEnabled: boolean;
    }) => {
      connStateRef.current = opts.connState;
      bootstrapRef.current = opts.bootstrap;
      featurePrefsRef.current = { codeReviewEnabled: opts.featureCodeReviewEnabled };
      const fn = compileEffectFn(
        resolverEffect.callbackSrc,
        {
          pendingDeepLinkCRIdRef,
          pendingDeepLinkCRHostIdRef,
          conn: { state: opts.connState },
          clientRef,
          resolvedActiveHostId: opts.resolvedActiveHostId,
          bootstrapHostId: opts.bootstrap?.hostId || '',
          bootstrapCodeReviewEnabled: opts.bootstrap ? Boolean(opts.bootstrap.codeReviewEnabled) : null,
          featurePrefs: { codeReviewEnabled: opts.featureCodeReviewEnabled },
          setSelectedTask: () => {},
          setTab: (t: string) => tabChanges.push(t),
          setCrDiffText: (txt: string | null) => crDiffTexts.push(txt),
          setCrDiffError: () => {},
          setSelectedCR: (cr: CodeReviewItem | null) => selectedCRChanges.push(cr),
        },
        'App.crDeepLinkResolver.test.cjs',
      );
      return fn();
    };

    return {
      push: (target: Record<string, unknown>) => pushHandler!(target),
      runResolver,
      makeClient,
      setClientState: (st: string) => {
        clientState = st;
      },
      activeHostIdRef,
      connStateRef,
      bootstrapRef,
      featurePrefsRef,
      clientRef,
      pendingDeepLinkCRIdRef,
      pendingDeepLinkCRHostIdRef,
      tabChanges,
      activeHostChanges,
      selectedCRChanges,
      crDiffTexts,
      rpcCalls,
    };
  }

  it('defers CodeReview push deep-link on cold start without falling back to tasks tab, then opens CR once connected & hydrated', async () => {
    const h = createDeepLinkHarness();

    // Cold start: not connected, bootstrap null, featurePrefs not hydrated yet
    h.push({ targetType: 'codereview', targetId: 'cr-cold-1', hostId: 'host-A' });
    assert.equal(h.pendingDeepLinkCRIdRef.current, 'cr-cold-1');
    assert.equal(h.pendingDeepLinkCRHostIdRef.current, 'host-A');
    assert.deepEqual(h.tabChanges, [], 'must NOT fall into setTab("tasks") and discard pending CR deep-link');
    assert.deepEqual(h.activeHostChanges, ['host-A']);

    // Resolver runs while still connecting -> keeps pending CR queued
    h.setClientState('connecting');
    h.clientRef.current = h.makeClient({
      'cr-cold-1': {
        item: makeCRItem('cr-cold-1', {
          title: 'Fix mobile lifecycle',
          diffPreview: '+const activeSpaceId = ...',
        }),
        repoPath: '/repo/starhelm',
      },
    });
    h.runResolver({
      connState: 'connecting',
      resolvedActiveHostId: 'host-A',
      bootstrap: null,
      featureCodeReviewEnabled: true,
    });
    assert.equal(h.pendingDeepLinkCRIdRef.current, 'cr-cold-1');

    // Now host-A connects & bootstrap hydrates with codeReviewEnabled: true
    h.setClientState('connected');
    h.runResolver({
      connState: 'connected',
      resolvedActiveHostId: 'host-A',
      bootstrap: { hostId: 'host-A', codeReviewEnabled: true },
      featureCodeReviewEnabled: true,
    });
    await flushMicrotasks();

    assert.equal(h.pendingDeepLinkCRIdRef.current, null);
    assert.deepEqual(h.tabChanges, ['codereview']);
    assert.deepEqual(h.rpcCalls, [{ action: 'mobile.getCodeReview', payload: { id: 'cr-cold-1' } }]);
    assert.equal(h.selectedCRChanges.length, 1);
    assert.equal(h.selectedCRChanges[0]?.id, 'cr-cold-1');
    assert.equal(h.selectedCRChanges[0]?.repoPath, '/repo/starhelm');
    assert.deepEqual(h.crDiffTexts, ['+const activeSpaceId = ...']);
  });

  it('defers CodeReview push deep-link during cross-host switch and waits past stale source-host bootstrap', async () => {
    const h = createDeepLinkHarness();

    // Currently connected on host-A where codeReviewEnabled is FALSE
    h.activeHostIdRef.current = 'host-A';
    h.connStateRef.current = 'connected';
    h.setClientState('connected');
    h.bootstrapRef.current = { hostId: 'host-A', codeReviewEnabled: false };
    h.featurePrefsRef.current = { codeReviewEnabled: true };
    h.clientRef.current = h.makeClient({});

    // Push arrives for host-B's CodeReview item
    h.push({ targetType: 'codereview', targetId: 'cr-host-b', hostId: 'host-B' });
    assert.deepEqual(h.activeHostChanges, ['host-B']);
    assert.equal(h.pendingDeepLinkCRIdRef.current, 'cr-host-b');
    assert.equal(h.pendingDeepLinkCRHostIdRef.current, 'host-B');
    assert.deepEqual(h.tabChanges, [], 'must not drop CR deep-link to tasks tab during host switch');

    // Immediately after setActiveHostId('host-B'), stale host-A bootstrap is still in state while host-B connects
    h.setClientState('connecting');
    h.clientRef.current = h.makeClient({
      'cr-host-b': {
        item: makeCRItem('cr-host-b', {
          localId: '99',
          title: 'Cross-host MR',
        }),
      },
    });
    h.runResolver({
      connState: 'connected', // stale React conn.state from host-A before host-B flips it
      resolvedActiveHostId: 'host-B',
      bootstrap: { hostId: 'host-A', codeReviewEnabled: false },
      featureCodeReviewEnabled: true,
    });
    assert.equal(
      h.pendingDeepLinkCRIdRef.current,
      'cr-host-b',
      'stale host-A bootstrap with codeReviewEnabled=false must NOT wipe host-B pending CR deep-link',
    );

    // host-B connects, still waiting for host-B bootstrap
    h.setClientState('connected');
    h.runResolver({
      connState: 'connected',
      resolvedActiveHostId: 'host-B',
      bootstrap: { hostId: 'host-A', codeReviewEnabled: false },
      featureCodeReviewEnabled: true,
    });
    assert.equal(
      h.pendingDeepLinkCRIdRef.current,
      'cr-host-b',
      'mismatched bootstrap.hostId must NOT resolve or wipe pending CR deep-link',
    );

    // host-B bootstrap hydrates with codeReviewEnabled: true -> opens cr-host-b!
    h.runResolver({
      connState: 'connected',
      resolvedActiveHostId: 'host-B',
      bootstrap: { hostId: 'host-B', codeReviewEnabled: true },
      featureCodeReviewEnabled: true,
    });
    await flushMicrotasks();

    assert.equal(h.pendingDeepLinkCRIdRef.current, null);
    assert.deepEqual(h.tabChanges, ['codereview']);
    assert.equal(h.selectedCRChanges.length, 1);
    assert.equal(h.selectedCRChanges[0]?.id, 'cr-host-b');
  });

  it('clears pendingDeepLinkCRIdRef cleanly when target host bootstrap reports codeReviewEnabled: false', async () => {
    const h = createDeepLinkHarness();

    h.push({ targetType: 'codereview', targetId: 'cr-disabled', hostId: 'host-A' });
    assert.equal(h.pendingDeepLinkCRIdRef.current, 'cr-disabled');

    h.setClientState('connected');
    h.clientRef.current = h.makeClient({});
    h.runResolver({
      connState: 'connected',
      resolvedActiveHostId: 'host-A',
      bootstrap: { hostId: 'host-A', codeReviewEnabled: false },
      featureCodeReviewEnabled: true,
    });
    await flushMicrotasks();

    assert.equal(h.pendingDeepLinkCRIdRef.current, null, 'must clear pending CR ID when host disables CR');
    assert.deepEqual(h.tabChanges, []);
    assert.deepEqual(h.rpcCalls, []);
  });

  it('clears stale pendingDeepLinkCRIdRef if a subsequent task push deep-link arrives', () => {
    const h = createDeepLinkHarness();

    h.push({ targetType: 'codereview', targetId: 'cr-old', hostId: 'host-A' });
    assert.equal(h.pendingDeepLinkCRIdRef.current, 'cr-old');

    h.push({ targetType: 'task', targetId: 'task-123', hostId: 'host-A' });
    assert.equal(h.pendingDeepLinkCRIdRef.current, null);
    assert.deepEqual(h.tabChanges, ['tasks']);
  });
});
