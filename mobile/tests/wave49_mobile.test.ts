import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import ts from 'typescript';
import { ed25519 } from '@noble/curves/ed25519';
import { encodeB64Url } from '../src/crypto/e2ee.ts';
import { ConnectClient } from '../src/transport/client.ts';
import type { CodeReviewFinding, PairedHostRecord, RouteCandidate } from '../src/types.ts';
import { formatLocalYMD, parseLocalQuickInput } from '../src/widget/widgetSync.ts';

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

async function flushMicrotasks(rounds = 6): Promise<void> {
  for (let i = 0; i < rounds; i++) {
    await Promise.resolve();
  }
}

function extractConstFnSource(relPath: string, varName: string): string {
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
      found = src.slice(node.initializer.getStart(sf), node.initializer.getEnd());
      return;
    }
    ts.forEachChild(node, visit);
  };
  visit(sf);
  assert.ok(found, `Could not find const "${varName}" in ${relPath}`);
  return found;
}

function extractUseEffectCallback(relPath: string, predicate: (bodyText: string) => boolean): string {
  const src = readMobileFile(relPath);
  const sf = ts.createSourceFile(relPath, src, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
  let found: string | null = null;
  const visit = (node: ts.Node) => {
    if (found) return;
    if (
      ts.isCallExpression(node) &&
      ts.isIdentifier(node.expression) &&
      node.expression.text === 'useEffect' &&
      node.arguments.length >= 1
    ) {
      const cbText = src.slice(node.arguments[0].getStart(sf), node.arguments[0].getEnd());
      if (predicate(cbText)) {
        found = cbText;
        return;
      }
    }
    ts.forEachChild(node, visit);
  };
  visit(sf);
  assert.ok(found, `Could not find matching useEffect callback in ${relPath}`);
  return found;
}

function compileInContext<T>(exprSrc: string, context: Record<string, unknown>, filename: string): T {
  const transpiled = ts.transpileModule(`exports.fn = (${exprSrc});`, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  });
  const mod: { exports: { fn?: T } } = { exports: {} };
  vm.runInNewContext(
    transpiled.outputText,
    { ...context, exports: mod.exports, module: mod },
    { filename },
  );
  assert.ok(mod.exports.fn, `Compiled expression missing export for ${filename}`);
  return mod.exports.fn;
}

// ---------------------------------------------------------------------------
// Finding 4.1: ConnectClient.selectBestRoute — 0 redundant Relay/Tailscale probes
// ---------------------------------------------------------------------------

describe('Wave-49 Track 4.1: selectBestRoute aborts & skips redundant non-LAN probes when cached LAN wins', () => {
  function makeClient(fetchImpl: typeof fetch, lastRoutes: RouteCandidate[]) {
    const devPriv = ed25519.utils.randomPrivateKey();
    const devPub = ed25519.getPublicKey(devPriv);
    const hostPriv = ed25519.utils.randomPrivateKey();
    const hostPub = ed25519.getPublicKey(hostPriv);
    const host: PairedHostRecord = {
      hostId: 'host-w49-lan',
      hostName: 'Office-PC',
      hostPubKey: encodeB64Url(hostPub),
      deviceId: 'dev-w49-1',
      relayUrl: 'https://relay.w49.test',
      lastRoutes,
    };
    return new ConnectClient({
      host,
      devicePub: devPub,
      devicePriv: devPriv,
      devicePubB64: encodeB64Url(devPub),
      fetchImpl,
    });
  }

  it('aborts in-flight fetchRelayRoutes and fires 0 Relay/Tailscale /health probes when cached LAN wins first', async () => {
    const relayRoutesDeferred = createDeferred<Response>();
    let relayRoutesSignalAborted = false;
    const probedUrls: string[] = [];

    const mockFetch: typeof fetch = async (input, init) => {
      const url = String(input);
      if (url.includes('/v1/hosts/')) {
        const sig = init?.signal;
        if (sig) {
          sig.addEventListener('abort', () => {
            relayRoutesSignalAborted = true;
          });
        }
        return await relayRoutesDeferred.promise;
      }
      probedUrls.push(url);
      if (url === 'http://192.168.1.88:32199/health') {
        return new Response(JSON.stringify({ ok: true }), { status: 200 });
      }
      return new Response(JSON.stringify({ ok: true }), { status: 200 });
    };

    const client = makeClient(mockFetch, [
      { kind: 'lan', baseUrl: 'http://192.168.1.88:32199', priority: 1 },
      { kind: 'tailscale', baseUrl: 'http://100.64.0.9:32199', priority: 2 },
      { kind: 'relay', baseUrl: 'https://relay.w49.test/h/host-w49-lan', priority: 3 },
    ]);

    const picked = await client.selectBestRoute();
    assert.equal(picked.route.kind, 'lan');
    assert.equal(picked.route.baseUrl, 'http://192.168.1.88:32199');
    assert.equal(relayRoutesSignalAborted, true, 'fetchRelayRoutes AbortSignal must be aborted once cached LAN wins');

    // Even if relay /routes resolves late (e.g., fetch implementation ignored signal),
    // discoveredPromise must immediately bail out and NEVER probe Tailscale/Relay /health.
    relayRoutesDeferred.resolve(
      new Response(
        JSON.stringify({
          online: true,
          routes: [
            { kind: 'tailscale', baseUrl: 'http://100.64.0.9:32199', priority: 2 },
            { kind: 'relay', baseUrl: 'https://relay.w49.test/h/host-w49-lan', priority: 3 },
          ],
        }),
        { status: 200 },
      ),
    );

    await new Promise(r => setTimeout(r, 460));
    client.stop();

    const nonLanHealthProbes = probedUrls.filter(
      u => u.includes('100.64.0.9') || u.includes('relay.w49.test/h/'),
    );
    assert.equal(nonLanHealthProbes.length, 0, `expected 0 Relay/Tailscale /health probes, got: ${nonLanHealthProbes.join(', ')}`);
  });

  it('cancels waitForOtherStart timer and fires 0 Relay/Tailscale /health probes when relay /routes resolves before cached LAN wins', async () => {
    const lanDeferred = createDeferred<Response>();
    const probedUrls: string[] = [];

    const mockFetch: typeof fetch = async input => {
      const url = String(input);
      if (url.includes('/v1/hosts/')) {
        return new Response(
          JSON.stringify({
            online: true,
            routes: [
              { kind: 'lan', baseUrl: 'http://192.168.1.88:32199', priority: 1 },
              { kind: 'tailscale', baseUrl: 'http://100.64.0.9:32199', priority: 2 },
              { kind: 'relay', baseUrl: 'https://relay.w49.test/h/host-w49-lan', priority: 3 },
            ],
          }),
          { status: 200 },
        );
      }
      probedUrls.push(url);
      if (url === 'http://192.168.1.88:32199/health') {
        return await lanDeferred.promise;
      }
      return new Response(JSON.stringify({ ok: true }), { status: 200 });
    };

    const client = makeClient(mockFetch, [
      { kind: 'lan', baseUrl: 'http://192.168.1.88:32199', priority: 1 },
    ]);

    const selectPromise = client.selectBestRoute();
    // Let relayRoutesPromise resolve and enter waitForOtherStart first
    await new Promise(r => setTimeout(r, 25));
    lanDeferred.resolve(new Response(JSON.stringify({ ok: true }), { status: 200 }));

    const picked = await selectPromise;
    assert.equal(picked.route.kind, 'lan');

    // Wait beyond the 400ms head-start window to ensure timer was cancelled and no delayed probe fires
    await new Promise(r => setTimeout(r, 450));
    client.stop();

    const nonLanHealthProbes = probedUrls.filter(
      u => u.includes('100.64.0.9') || u.includes('relay.w49.test/h/'),
    );
    assert.equal(nonLanHealthProbes.length, 0, `expected 0 delayed Relay/Tailscale probes, got: ${nonLanHealthProbes.join(', ')}`);
  });

  it('still falls back to Relay/Tailscale when cached LAN probe fails', async () => {
    const probedUrls: string[] = [];
    const mockFetch: typeof fetch = async input => {
      const url = String(input);
      if (url.includes('/v1/hosts/')) {
        return new Response(
          JSON.stringify({
            online: true,
            routes: [
              { kind: 'tailscale', baseUrl: 'http://100.64.0.9:32199', priority: 2 },
              { kind: 'relay', baseUrl: 'https://relay.w49.test/h/host-w49-lan', priority: 3 },
            ],
          }),
          { status: 200 },
        );
      }
      probedUrls.push(url);
      if (url.includes('192.168.1.88')) {
        throw new Error('LAN unreachable');
      }
      if (url === 'http://100.64.0.9:32199/health') {
        return new Response(JSON.stringify({ ok: true }), { status: 200 });
      }
      return new Response('slow', { status: 503 });
    };

    const client = makeClient(mockFetch, [
      { kind: 'lan', baseUrl: 'http://192.168.1.88:32199', priority: 1 },
    ]);

    const picked = await client.selectBestRoute();
    client.stop();
    assert.equal(picked.route.kind, 'tailscale');
    assert.ok(probedUrls.includes('http://100.64.0.9:32199/health'));
  });
});

// ---------------------------------------------------------------------------
// Finding 4.2: QuickCreateSheet — openSeqRef guard in handleSave & stale draft reset
// ---------------------------------------------------------------------------

describe('Wave-49 Track 4.2: QuickCreateSheet openSeqRef guard & presetDue stale start/time reset', () => {
  function addLocalDays(d: Date, delta: number): Date {
    const n = new Date(d.getFullYear(), d.getMonth(), d.getDate(), 0, 0, 0, 0);
    n.setDate(n.getDate() + delta);
    return n;
  }

  it('handleSave ignores stale completion/error after close+reopen (openSeqRef bump) while releasing submittingRef', async () => {
    const handleSaveSrc = extractConstFnSource('src/components/QuickCreateSheet.tsx', 'handleSave');
    const openSeqRef = { current: 1 };
    const submittingRef = { current: false };
    const mountedRef = { current: true };
    let resetCalls = 0;
    const errHistory: string[] = [];
    let pending = createDeferred<void>();

    const handleSave = compileInContext<(dispatchAfter?: boolean) => Promise<void>>(
      handleSaveSrc,
      {
        title: '旧会话待办',
        desc: '',
        duePreset: 'today',
        priority: 0,
        prioManuallySet: false,
        customStartAt: '',
        customDue: '',
        images: [],
        targetHostId: '',
        submitting: false,
        submittingRef,
        mountedRef,
        openSeqRef,
        setErr: (v: string) => errHistory.push(v),
        formatLocalYMD,
        addDaysLocal: addLocalDays,
        parseLocalQuickInput,
        resolveQuickCreateDue: (c: string, p: string, f: string) => c.trim() || p.trim() || f.trim(),
        onCreate: () => pending.promise,
        resetAndClose: () => {
          resetCalls += 1;
        },
      },
      'QuickCreateSheet.handleSave.w49.cjs',
    );

    // 1. Stale resolve after close+reopen must NOT call resetAndClose(), but MUST release submittingRef
    const p1 = handleSave(false);
    assert.equal(submittingRef.current, true);
    openSeqRef.current += 2; // closed + reopened
    pending.resolve();
    await p1;
    assert.equal(resetCalls, 0, 'stale onCreate resolve must not reset/close the newly opened sheet');
    assert.equal(submittingRef.current, false, 'submittingRef must be released in finally');

    // 2. Stale error after close+reopen must NOT call setErr on the new sheet, but MUST release submittingRef
    errHistory.length = 0;
    pending = createDeferred<void>();
    const p2 = handleSave(false);
    assert.equal(submittingRef.current, true);
    openSeqRef.current += 2;
    pending.reject(new Error('old network timeout'));
    await p2;
    assert.deepEqual(errHistory, [''], 'stale error must not write err into newly opened sheet');
    assert.equal(submittingRef.current, false, 'submittingRef must be released in finally after stale error');

    // 3. Matching openSeqRef while mounted DOES call resetAndClose()
    pending = createDeferred<void>();
    const p3 = handleSave(false);
    pending.resolve();
    await p3;
    assert.equal(resetCalls, 1, 'same-session onCreate resolve should call resetAndClose()');
    assert.equal(submittingRef.current, false);
  });

  it('visible open effect resets customStartAt, dpTime, err, and aiNote when presetDue is applied', () => {
    const effectCbSrc = extractUseEffectCallback(
      'src/components/QuickCreateSheet.tsx',
      body => body.includes('wasVisibleRef.current') && body.includes('if (presetDue)'),
    );

    const state = {
      duePreset: 'today',
      customDue: '2026-01-01',
      customStartAt: '2026-01-01',
      dpTime: '09:30',
      err: '旧草稿报错',
      aiNote: '旧 AI 提示',
      aiBusy: true,
      targetHostId: 'old-host',
    };
    const wasVisibleRef = { current: false };
    const openSeqRef = { current: 1 };
    const aiBusyRef = { current: true };
    const targetHostIdRef = { current: 'old-host' };

    const futurePresetDue = formatLocalYMD(addLocalDays(new Date(), 45));
    const runOpenEffect = compileInContext<() => void>(
      effectCbSrc,
      {
        visible: true,
        presetDue: futurePresetDue,
        wasVisibleRef,
        openSeqRef,
        aiBusyRef,
        targetHostIdRef,
        spacePeers: [],
        recommendDispatchHost: () => null,
        formatLocalYMD,
        addDaysLocal: addLocalDays,
        setAiBusy: (v: boolean) => {
          state.aiBusy = v;
        },
        setTargetHostId: (v: string) => {
          state.targetHostId = v;
        },
        setDuePreset: (v: string) => {
          state.duePreset = v;
        },
        setCustomDue: (v: string) => {
          state.customDue = v;
        },
        setCustomStartAt: (v: string) => {
          state.customStartAt = v;
        },
        setDpTime: (v: string) => {
          state.dpTime = v;
        },
        setErr: (v: string) => {
          state.err = v;
        },
        setAiNote: (v: string) => {
          state.aiNote = v;
        },
      },
      'QuickCreateSheet.openEffect.w49.cjs',
    );

    runOpenEffect();
    assert.equal(state.customDue, futurePresetDue);
    assert.equal(state.customStartAt, '', 'stale customStartAt must be cleared on presetDue open');
    assert.equal(state.dpTime, '', 'stale dpTime must be cleared on presetDue open');
    assert.equal(state.err, '', 'stale err must be cleared on presetDue open');
    assert.equal(state.aiNote, '', 'stale aiNote must be cleared on presetDue open');
  });
});

// ---------------------------------------------------------------------------
// Finding 4.3: TaskDetailScreen — rework double-tap, offline & error draft preservation
// ---------------------------------------------------------------------------

describe('Wave-49 Track 4.3: TaskDetailScreen rework submit guard & draft preservation', () => {
  it('widens onReviewRework prop type, disables button on offline/busy/empty/submitting, and resets on task switch & unmount', () => {
    const src = readMobileFile('src/screens/TaskDetailScreen.tsx');
    assert.match(
      src,
      /onReviewRework:\s*\(reason:\s*string\)\s*=>\s*void\s*\|\s*Promise<boolean\s*\|\s*void>/,
      'onReviewRework prop must accept sync void or async Promise<boolean | void>',
    );
    assert.match(src, /const reworkSubmitRef = useRef\(false\);/);
    assert.match(src, /const \[reworkSubmitting, setReworkSubmitting\] = useState\(false\);/);
    assert.match(
      src,
      /disabled=\{!online \|\| busy \|\| !reworkReason\.trim\(\) \|\| reworkSubmitting\}/,
      '确认返工 button must be disabled when offline, busy, empty, or submitting',
    );
  });

  it('guards double-tap, offline, error/false return draft preservation, and task-switch/unmount races', async () => {
    const fnSrc = extractConstFnSource('src/screens/TaskDetailScreen.tsx', 'handleSubmitRework');

    const createHarness = (opts: {
      online?: boolean;
      busy?: boolean;
      taskId?: string;
      initialReason?: string;
      onReviewRework: (reason: string) => void | Promise<boolean | void>;
    }) => {
      const state = {
        reworkReason: opts.initialReason ?? '请补齐边界单元测试',
        reworkOpen: true,
        reworkSubmitting: false,
      };
      const reworkSubmitRef = { current: false };
      const mountedRef = { current: true };
      const lastTaskIdRef = { current: opts.taskId ?? 'task-1' };
      const ctx = {
        online: opts.online ?? true,
        busy: opts.busy ?? false,
        task: { id: opts.taskId ?? 'task-1' },
        get reworkReason() {
          return state.reworkReason;
        },
        get reworkSubmitting() {
          return state.reworkSubmitting;
        },
        reworkSubmitRef,
        mountedRef,
        lastTaskIdRef,
        onReviewRework: opts.onReviewRework,
        setReworkSubmitting: (v: boolean) => {
          state.reworkSubmitting = v;
        },
        setReworkReason: (v: string) => {
          state.reworkReason = v;
        },
        setReworkOpen: (v: boolean) => {
          state.reworkOpen = v;
        },
      };
      const handleSubmitRework = compileInContext<() => Promise<void>>(
        fnSrc,
        ctx,
        'TaskDetailScreen.handleSubmitRework.w49.cjs',
      );
      return { handleSubmitRework, state, reworkSubmitRef, mountedRef, lastTaskIdRef };
    };

    // 1. Offline blocks submission and preserves draft
    let called = 0;
    const hOffline = createHarness({
      online: false,
      onReviewRework: () => {
        called += 1;
      },
    });
    await hOffline.handleSubmitRework();
    assert.equal(called, 0);
    assert.equal(hOffline.state.reworkReason, '请补齐边界单元测试');
    assert.equal(hOffline.state.reworkOpen, true);

    // 2. Rapid double-tap invokes onReviewRework once; false result preserves typed draft
    const dFalse = createDeferred<boolean>();
    const callsFalse: string[] = [];
    const hFalse = createHarness({
      onReviewRework: reason => {
        callsFalse.push(reason);
        return dFalse.promise;
      },
    });
    const f1 = hFalse.handleSubmitRework();
    const f2 = hFalse.handleSubmitRework();
    assert.equal(callsFalse.length, 1, 'double-tap must be deduplicated by reworkSubmitRef');
    assert.equal(hFalse.state.reworkSubmitting, true);
    dFalse.resolve(false);
    await Promise.all([f1, f2]);
    assert.equal(hFalse.state.reworkReason, '请补齐边界单元测试', 'false return must preserve typed reworkReason');
    assert.equal(hFalse.state.reworkOpen, true, 'false return must keep reworkOpen true');
    assert.equal(hFalse.state.reworkSubmitting, false);
    assert.equal(hFalse.reworkSubmitRef.current, false);

    // 3. Thrown error preserves typed draft and releases lock
    const hErr = createHarness({
      onReviewRework: async () => {
        throw new Error('RPC failed');
      },
    });
    await hErr.handleSubmitRework();
    assert.equal(hErr.state.reworkReason, '请补齐边界单元测试', 'rejected promise must preserve typed reworkReason');
    assert.equal(hErr.state.reworkOpen, true, 'rejected promise must keep reworkOpen true');
    assert.equal(hErr.state.reworkSubmitting, false);
    assert.equal(hErr.reworkSubmitRef.current, false);

    // 4. Task switch mid-flight prevents stale completion from clearing new task's state
    const dSwitch = createDeferred<boolean>();
    const hSwitch = createHarness({
      taskId: 'task-A',
      onReviewRework: () => dSwitch.promise,
    });
    const swP = hSwitch.handleSubmitRework();
    hSwitch.lastTaskIdRef.current = 'task-B';
    hSwitch.state.reworkReason = '任务 B 的新意见';
    hSwitch.state.reworkOpen = true;
    dSwitch.resolve(true);
    await swP;
    assert.equal(hSwitch.state.reworkReason, '任务 B 的新意见');
    assert.equal(hSwitch.state.reworkOpen, true);

    // 5. Success on active mounted task clears draft & closes rework box
    const hOk = createHarness({
      onReviewRework: async () => true,
    });
    await hOk.handleSubmitRework();
    assert.equal(hOk.state.reworkReason, '');
    assert.equal(hOk.state.reworkOpen, false);
    assert.equal(hOk.state.reworkSubmitting, false);
    assert.equal(hOk.reworkSubmitRef.current, false);
  });
});

// ---------------------------------------------------------------------------
// Finding 4.4: CodeReviewDetailScreen — cross-MR modal reset & stale Alert confirm block
// ---------------------------------------------------------------------------

describe('Wave-49 Track 4.4: CodeReviewDetailScreen cross-MR modal reset & stale Alert confirm guard', () => {
  it('resets findingEditor, rerunSheetOpen, moreSheetOpen, and submitInFlightRef on MR switch and unmount', () => {
    const resetCbSrc = extractUseEffectCallback(
      'src/screens/CodeReviewDetailScreen.tsx',
      body => body.includes('lastItemIdRef.current !== item.id'),
    );
    const unmountCbSrc = extractUseEffectCallback(
      'src/screens/CodeReviewDetailScreen.tsx',
      body => body.includes('draftSaveSeqRef.current += 1') && body.includes('return () =>'),
    );

    const state = {
      findingEditor: { index: 0, title: 'MR-A finding' } as unknown,
      rerunSheetOpen: true,
      moreSheetOpen: true,
      tab: 'diff',
    };
    const lastItemIdRef = { current: 'mr-A' };
    const saveTimerRef = { current: null as ReturnType<typeof setTimeout> | null };
    const draftSaveSeqRef = { current: 1 };
    const fileDiffSeqRef = { current: 1 };
    const dirtyRef = { current: true };
    const submitInFlightRef = { current: true };
    const toastTimerRef = { current: null as ReturnType<typeof setTimeout> | null };

    const runResetEffect = compileInContext<() => void>(
      resetCbSrc,
      {
        item: { id: 'mr-B', summary: 'Summary B', findings: [], files: [{ path: 'b.ts' }] },
        lastItemIdRef,
        saveTimerRef,
        draftSaveSeqRef,
        fileDiffSeqRef,
        dirtyRef,
        submitInFlightRef,
        toastTimerRef,
        clearTimeout,
        setSummary: () => {},
        setFindings: () => {},
        setRepublishIds: () => {},
        setDescExpanded: () => {},
        setCompactHeroExpanded: () => {},
        setToastMsg: () => {},
        setSummaryMode: () => {},
        setSelectedFile: () => {},
        setFileDiffCache: () => {},
        setFileDiffErr: () => {},
        setFileDiffLoading: () => {},
        setFindingEditor: (v: unknown) => {
          state.findingEditor = v;
        },
        setRerunSheetOpen: (v: boolean) => {
          state.rerunSheetOpen = v;
        },
        setMoreSheetOpen: (v: boolean) => {
          state.moreSheetOpen = v;
        },
        setTab: (v: string) => {
          state.tab = v;
        },
      },
      'CodeReviewDetailScreen.resetEffect.w49.cjs',
    );

    runResetEffect();
    assert.equal(lastItemIdRef.current, 'mr-B');
    assert.equal(state.findingEditor, null, 'switching MR must close findingEditor');
    assert.equal(state.rerunSheetOpen, false, 'switching MR must close rerunSheetOpen');
    assert.equal(state.moreSheetOpen, false, 'switching MR must close moreSheetOpen');
    assert.equal(submitInFlightRef.current, false, 'switching MR must reset submitInFlightRef');

    // Verify unmount cleanup also resets submitInFlightRef
    submitInFlightRef.current = true;
    const runUnmountSetup = compileInContext<() => () => void>(
      unmountCbSrc,
      {
        saveTimerRef,
        toastTimerRef,
        draftSaveSeqRef,
        fileDiffSeqRef,
        submitInFlightRef,
        clearTimeout,
      },
      'CodeReviewDetailScreen.unmountEffect.w49.cjs',
    );
    const cleanup = runUnmountSetup();
    cleanup();
    assert.equal(submitInFlightRef.current, false, 'unmount cleanup must reset submitInFlightRef');
  });

  it('blocks stale Alert confirm and stale executeSubmit after MR switch or unmount without calling onSubmit', async () => {
    const fnSrc = extractConstFnSource('src/screens/CodeReviewDetailScreen.tsx', 'confirmAndSubmit');
    const submitInFlightRef = { current: false };
    const lastItemIdRef = { current: 'mr-A' };
    const mountedRef = { current: true };
    const draftSaveSeqRef = { current: 1 };
    const dirtyRef = { current: true };
    const saveTimerRef = { current: null as ReturnType<typeof setTimeout> | null };
    const submitCalls: Array<{ op: string; summary: string }> = [];
    const alerts: Array<{
      buttons: Array<{ text: string; style?: string; onPress?: () => void }>;
    }> = [];

    const confirmAndSubmit = compileInContext<
      (op: 'PASS' | 'COMMENT_ONLY' | 'NOT_PASS', asDraft?: boolean) => void
    >(
      fnSrc,
      {
        canSubmit: true,
        canEditOpinion: true,
        submitting: false,
        submitInFlightRef,
        item: { id: 'mr-A', highRisk: false },
        buildSubmitFindings: (): CodeReviewFinding[] => [],
        saveTimerRef,
        draftSaveSeqRef,
        dirtyRef,
        mountedRef,
        lastItemIdRef,
        summary: 'MR-A review',
        commentFormat: 'inline_and_summary',
        onSubmit: async (op: string, summary: string) => {
          submitCalls.push({ op, summary });
          return true;
        },
        setRepublishIds: () => {},
        Haptics: {
          notificationAsync: async () => {},
          NotificationFeedbackType: { Success: 'success' },
        },
        unresolvedBlockerCnt: 0,
        pendingPublishCnt: 0,
        publishInfo: { isPublished: false },
        republishSelectedCnt: 0,
        unpublishedSelectedCnt: 0,
        Alert: {
          alert: (_title: string, _msg: string, buttons: Array<{ text: string; style?: string; onPress?: () => void }>) => {
            alerts.push({ buttons });
          },
        },
        clearTimeout,
      },
      'CodeReviewDetailScreen.confirmAndSubmit.w49.cjs',
    );

    // 1. Open Alert for MR-A, switch to MR-B before user taps Confirm -> onSubmit MUST NOT run
    confirmAndSubmit('PASS', false);
    assert.equal(alerts.length, 1);
    assert.equal(submitInFlightRef.current, true);
    lastItemIdRef.current = 'mr-B';
    const confirmBtn1 = alerts[0].buttons.find(b => b.style !== 'cancel');
    assert.ok(confirmBtn1?.onPress);
    confirmBtn1.onPress();
    await flushMicrotasks();
    assert.equal(submitCalls.length, 0, 'stale Alert confirm after MR switch must NOT call onSubmit');
    assert.equal(submitInFlightRef.current, false, 'releaseOnCancel must release submitInFlightRef');

    // 2. Open Alert for MR-A, unmount before user taps Confirm -> onSubmit MUST NOT run
    lastItemIdRef.current = 'mr-A';
    mountedRef.current = true;
    confirmAndSubmit('NOT_PASS', false);
    assert.equal(alerts.length, 2);
    mountedRef.current = false;
    const confirmBtn2 = alerts[1].buttons.find(b => b.style !== 'cancel');
    assert.ok(confirmBtn2?.onPress);
    confirmBtn2.onPress();
    await flushMicrotasks();
    assert.equal(submitCalls.length, 0, 'stale Alert confirm after unmount must NOT call onSubmit');
    assert.equal(submitInFlightRef.current, false);

    // 3. Direct executeSubmit (asDraft=true) while unmounted or switched -> onSubmit MUST NOT run
    mountedRef.current = false;
    lastItemIdRef.current = 'mr-A';
    confirmAndSubmit('COMMENT_ONLY', true);
    await flushMicrotasks();
    assert.equal(submitCalls.length, 0, 'executeSubmit must guard against unmounted state before calling onSubmit');
    assert.equal(submitInFlightRef.current, false);
  });
});
