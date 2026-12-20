import assert from 'node:assert/strict';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import path from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import { recommendDispatchHost } from '../src/transport/spaceRouter.ts';
import type { MobileSpacePeer } from '../src/types.ts';
import { formatLocalYMD, parseLocalQuickInput } from '../src/widget/widgetSync.ts';

const require = createRequire(import.meta.url);
const ts = require('typescript') as typeof import('typescript');

const MOBILE_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');

function readMobileFile(relPath: string): string {
  return fs.readFileSync(path.join(MOBILE_ROOT, relPath), 'utf8');
}

function loadExportedFunctions<T extends Record<string, unknown>>(
  relPath: string,
  names: string[],
  injectedBindings: Record<string, unknown> = {},
): T {
  const src = readMobileFile(relPath);
  const sf = ts.createSourceFile(path.basename(relPath), src, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
  const snippets: string[] = [];

  for (const stmt of sf.statements) {
    if (ts.isFunctionDeclaration(stmt) && stmt.name && names.includes(stmt.name.text)) {
      snippets.push(src.slice(stmt.getStart(sf), stmt.getEnd()));
    }
  }

  for (const name of names) {
    assert.ok(
      snippets.some(s => s.includes(`function ${name}`)),
      `expected exported function ${name} in ${relPath}`,
    );
  }

  const transpiled = ts.transpileModule(snippets.join('\n\n'), {
    compilerOptions: {
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2022,
    },
  });

  const argNames = ['exports', 'module', ...Object.keys(injectedBindings)];
  const mod: { exports: Record<string, unknown> } = { exports: {} };
  const factory = vm.runInThisContext(
    `(function(${argNames.join(', ')}) {\n${transpiled.outputText}\n})`,
    { filename: `${path.basename(relPath)}.helpers.cjs` },
  ) as (...args: unknown[]) => void;

  factory(mod.exports, mod, ...Object.values(injectedBindings));

  for (const name of names) {
    assert.equal(typeof mod.exports[name], 'function', `${name} must be exported as a function`);
  }
  return mod.exports as T;
}

interface EffectDescriptor {
  bodyText: string;
  deps: string[];
}

function extractUseEffects(relPath: string): EffectDescriptor[] {
  const src = readMobileFile(relPath);
  const sf = ts.createSourceFile(path.basename(relPath), src, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
  const effects: EffectDescriptor[] = [];

  const visit = (node: import('typescript').Node) => {
    if (
      ts.isCallExpression(node) &&
      ts.isIdentifier(node.expression) &&
      node.expression.text === 'useEffect' &&
      node.arguments.length >= 2
    ) {
      const bodyText = src.slice(node.arguments[0].getStart(sf), node.arguments[0].getEnd());
      const depArg = node.arguments[1];
      const deps: string[] = [];
      if (ts.isArrayLiteralExpression(depArg)) {
        for (const el of depArg.elements) {
          deps.push(src.slice(el.getStart(sf), el.getEnd()).trim());
        }
      }
      effects.push({ bodyText, deps });
    }
    ts.forEachChild(node, visit);
  };

  visit(sf);
  return effects;
}

function makePeer(
  hostId: string,
  opts: Partial<MobileSpacePeer> = {},
): MobileSpacePeer {
  return {
    hostId,
    hostName: opts.hostName ?? hostId,
    role: opts.role ?? 'desktop',
    hostPubKey: opts.hostPubKey ?? `pub-${hostId}`,
    online: opts.online ?? true,
    activeRuns: opts.activeRuns ?? 0,
    maxConcurrency: opts.maxConcurrency ?? 4,
    lastHeartbeat: opts.lastHeartbeat ?? '2026-12-20T12:00:00Z',
    routes: opts.routes ?? [{ kind: 'lan', baseUrl: 'http://192.168.1.10:3900' }],
    ...opts,
  };
}

function addDaysLocal(d: Date, delta: number): Date {
  const n = new Date(d.getFullYear(), d.getMonth(), d.getDate(), 0, 0, 0, 0);
  n.setDate(n.getDate() + delta);
  return n;
}

describe('Wave-22 P1 #2: QuickCreateSheet due-date precedence (customDue > parsed.due > fallbackDue)', () => {
  const { resolveQuickCreateDue } = loadExportedFunctions<{
    resolveQuickCreateDue: (customDue: string, parsedDue: string, fallbackDue: string) => string;
  }>('src/components/QuickCreateSheet.tsx', ['resolveQuickCreateDue']);

  it('preserves inline-parsed "明天 15:00" when user picked "后天" (dayAfter) preset', () => {
    const now = new Date();
    const tomorrowYmd = formatLocalYMD(addDaysLocal(now, 1));
    const dayAfterYmd = formatLocalYMD(addDaysLocal(now, 2));

    const parsed = parseLocalQuickInput('明天 15:00 发版', 'none', 0, {
      respectExplicitPriority: false,
    });
    assert.equal(parsed.title, '发版');
    assert.equal(parsed.due, `${tomorrowYmd} 15:00`);

    const resolved = resolveQuickCreateDue('', parsed.due, dayAfterYmd);
    assert.equal(
      resolved,
      `${tomorrowYmd} 15:00`,
      'inline-parsed due date/time must beat dayAfter fallbackDue',
    );
  });

  it('uses fallbackDue for "后天" (dayAfter) when title contains no inline date/time', () => {
    const dayAfterYmd = formatLocalYMD(addDaysLocal(new Date(), 2));
    const parsed = parseLocalQuickInput('整理接口评审文档', 'none', 0, {
      respectExplicitPriority: false,
    });
    assert.equal(parsed.due, '');

    const resolved = resolveQuickCreateDue('', parsed.due, dayAfterYmd);
    assert.equal(resolved, dayAfterYmd);
  });

  it('gives customDue highest priority over both parsed.due and fallbackDue', () => {
    const resolved = resolveQuickCreateDue('2026-12-30 18:00', '2026-12-21 15:00', '2026-12-22');
    assert.equal(resolved, '2026-12-30 18:00');
  });

  it('ignores whitespace-only higher-precedence strings and returns empty when all are blank', () => {
    assert.equal(resolveQuickCreateDue('   ', '2026-12-21 15:00', '2026-12-22'), '2026-12-21 15:00');
    assert.equal(resolveQuickCreateDue('', '  ', '2026-12-22'), '2026-12-22');
    assert.equal(resolveQuickCreateDue(' ', '', '  '), '');
  });
});

describe('Wave-22 P1 #1 & #2: Peer fallback preservation vs offline/removed fallback', () => {
  const { resolveDispatchPeerFallback } = loadExportedFunctions<{
    resolveDispatchPeerFallback: (
      spacePeers: ReadonlyArray<MobileSpacePeer>,
      currentTargetHostId: string,
      activeHostId?: string,
    ) => { changed: boolean; nextHostId: string; nextPeer: MobileSpacePeer | null };
  }>('src/components/DispatchSheet.tsx', ['resolveDispatchPeerFallback'], {
    recommendDispatchHost,
  });

  const { resolveQuickCreatePeerFallback } = loadExportedFunctions<{
    resolveQuickCreatePeerFallback: (
      spacePeers: ReadonlyArray<MobileSpacePeer>,
      currentTargetHostId: string,
    ) => { changed: boolean; nextHostId: string };
  }>('src/components/QuickCreateSheet.tsx', ['resolveQuickCreatePeerFallback'], {
    recommendDispatchHost,
  });

  it('DispatchSheet preserves user-selected online peer across fresh spacePeers references even if another peer is less busy', () => {
    const refreshedPeers = [
      makePeer('host-idle', { online: true, activeRuns: 0 }),
      makePeer('host-chosen', { online: true, activeRuns: 3 }),
    ];

    const res = resolveDispatchPeerFallback(refreshedPeers, 'host-chosen', 'host-idle');
    assert.equal(res.changed, false);
    assert.equal(res.nextHostId, 'host-chosen');
    assert.equal(res.nextPeer?.hostId, 'host-chosen');
  });

  it('DispatchSheet falls back cleanly when selected peer goes offline or disappears', () => {
    const wentOffline = [
      makePeer('host-a', { online: true, activeRuns: 1 }),
      makePeer('host-chosen', { online: false, activeRuns: 0 }),
    ];
    const resOffline = resolveDispatchPeerFallback(wentOffline, 'host-chosen', 'host-a');
    assert.equal(resOffline.changed, true);
    assert.equal(resOffline.nextHostId, 'host-a');
    assert.equal(resOffline.nextPeer?.hostId, 'host-a');

    const removedPeers = [makePeer('host-b', { online: true, activeRuns: 0 })];
    const resRemoved = resolveDispatchPeerFallback(removedPeers, 'host-chosen', 'host-b');
    assert.equal(resRemoved.changed, true);
    assert.equal(resRemoved.nextHostId, 'host-b');
    assert.equal(resRemoved.nextPeer?.hostId, 'host-b');
  });

  it('DispatchSheet clears targetHostId when all peers go offline or list empties, then stays idempotent', () => {
    const allOffline = [
      makePeer('host-a', { online: false }),
      makePeer('host-b', { online: false }),
    ];
    const cleared = resolveDispatchPeerFallback(allOffline, 'host-a', 'host-a');
    assert.deepEqual(cleared, { changed: true, nextHostId: '', nextPeer: null });

    const stableOffline = resolveDispatchPeerFallback(allOffline, '', 'host-a');
    assert.deepEqual(stableOffline, { changed: false, nextHostId: '', nextPeer: null });

    const emptied = resolveDispatchPeerFallback([], 'host-a', 'host-a');
    assert.deepEqual(emptied, { changed: true, nextHostId: '', nextPeer: null });

    const stableEmpty = resolveDispatchPeerFallback([], '', 'host-a');
    assert.deepEqual(stableEmpty, { changed: false, nextHostId: '', nextPeer: null });

    const recovered = resolveDispatchPeerFallback([makePeer('host-c', { online: true })], '', 'host-a');
    assert.equal(recovered.changed, true);
    assert.equal(recovered.nextHostId, 'host-c');
  });

  it('QuickCreateSheet preserves selected online peer on refresh and falls back only when offline/removed', () => {
    const refreshedPeers = [
      makePeer('host-idle', { online: true, activeRuns: 0 }),
      makePeer('host-picked', { online: true, activeRuns: 2 }),
    ];
    assert.deepEqual(resolveQuickCreatePeerFallback(refreshedPeers, 'host-picked'), {
      changed: false,
      nextHostId: 'host-picked',
    });

    const offlinePeers = [
      makePeer('host-idle', { online: true, activeRuns: 0 }),
      makePeer('host-picked', { online: false, activeRuns: 0 }),
    ];
    assert.deepEqual(resolveQuickCreatePeerFallback(offlinePeers, 'host-picked'), {
      changed: true,
      nextHostId: 'host-idle',
    });

    const removedPeers = [makePeer('host-only', { online: true, activeRuns: 1 })];
    assert.deepEqual(resolveQuickCreatePeerFallback(removedPeers, 'host-picked'), {
      changed: true,
      nextHostId: 'host-only',
    });

    const allOffline = [makePeer('host-picked', { online: false })];
    assert.deepEqual(resolveQuickCreatePeerFallback(allOffline, 'host-picked'), {
      changed: true,
      nextHostId: '',
    });
    assert.deepEqual(resolveQuickCreatePeerFallback(allOffline, ''), {
      changed: false,
      nextHostId: '',
    });
    assert.deepEqual(resolveQuickCreatePeerFallback([], 'host-picked'), {
      changed: true,
      nextHostId: '',
    });
    assert.deepEqual(resolveQuickCreatePeerFallback([], ''), {
      changed: false,
      nextHostId: '',
    });
  });
});

describe('Wave-22 Structural invariants in DispatchSheet.tsx and QuickCreateSheet.tsx', () => {
  it('DispatchSheet gates full init on initKeyRef without spacePeers dep and isolates peer fallback effect', () => {
    const src = readMobileFile('src/components/DispatchSheet.tsx');
    assert.ok(src.includes("const initKeyRef = useRef('')"), 'DispatchSheet must declare initKeyRef');
    assert.ok(
      src.includes("`${visible ? taskKey : ''}|${initialStationId || ''}|${bootstrap?.hostId || ''}`"),
      'DispatchSheet initKey must be keyed on visible/taskKey/initialStationId/bootstrap?.hostId',
    );

    const effects = extractUseEffects('src/components/DispatchSheet.tsx');
    assert.equal(effects.length, 2, 'DispatchSheet should have exactly 2 useEffect hooks (init + narrow peer fallback)');

    const [initEffect, peerEffect] = effects;
    assert.deepEqual(initEffect.deps, ['visible', 'taskKey', 'initialStationId', 'bootstrap?.hostId']);
    assert.equal(
      initEffect.deps.includes('spacePeers'),
      false,
      'DispatchSheet full-init useEffect must NOT depend on spacePeers',
    );
    assert.ok(
      initEffect.bodyText.includes("initKeyRef.current = ''"),
      'DispatchSheet must reset initKeyRef.current when visible becomes false',
    );
    assert.ok(
      initEffect.bodyText.includes('if (initKeyRef.current === nextInitKey) return;'),
      'DispatchSheet init effect must short-circuit when initKey matches',
    );

    assert.deepEqual(peerEffect.deps, ['visible', 'spacePeers']);
    assert.ok(peerEffect.bodyText.includes('resolveDispatchPeerFallback('));
    assert.ok(peerEffect.bodyText.includes('applyPeerSelection('));
    for (const forbidden of [
      'setExtraNotes',
      'setRepoPath',
      'setUseWorktree',
      'setShowAdvanced',
      'setEffort',
      'setStrategy',
    ]) {
      assert.equal(
        peerEffect.bodyText.includes(forbidden),
        false,
        `DispatchSheet narrow peer effect must not call ${forbidden}`,
      );
    }
  });

  it('QuickCreateSheet gates open init on wasVisibleRef without spacePeers dep, isolates peer fallback, and uses resolveQuickCreateDue', () => {
    const src = readMobileFile('src/components/QuickCreateSheet.tsx');
    assert.ok(src.includes('const wasVisibleRef = useRef(false)'), 'QuickCreateSheet must declare wasVisibleRef');
    assert.ok(
      src.includes('due: resolveQuickCreateDue(customDue, parsed.due, fallbackDue)'),
      'QuickCreateSheet handleSave must use resolveQuickCreateDue(customDue, parsed.due, fallbackDue)',
    );
    assert.equal(
      src.includes('customDue || fallbackDue || parsed.due'),
      false,
      'QuickCreateSheet must not retain the old fallbackDue-before-parsed.due bug',
    );

    const effects = extractUseEffects('src/components/QuickCreateSheet.tsx');
    assert.equal(effects.length, 2, 'QuickCreateSheet should have exactly 2 useEffect hooks (open init + narrow peer fallback)');

    const [initEffect, peerEffect] = effects;
    assert.equal(
      initEffect.deps.includes('spacePeers'),
      false,
      'QuickCreateSheet open-init useEffect must NOT depend on spacePeers',
    );
    assert.ok(
      initEffect.bodyText.includes('wasVisibleRef.current = false'),
      'QuickCreateSheet must reset wasVisibleRef on close',
    );
    assert.ok(
      initEffect.bodyText.includes('if (wasVisibleRef.current) return;'),
      'QuickCreateSheet open-init effect must run only on false -> true transition',
    );

    assert.deepEqual(peerEffect.deps, ['visible', 'spacePeers']);
    assert.ok(peerEffect.bodyText.includes('resolveQuickCreatePeerFallback('));
    assert.ok(peerEffect.bodyText.includes('setTargetHostId('));
    for (const forbidden of [
      'setDuePreset',
      'setCustomDue',
      'setCustomStartAt',
      'setTitle',
      'setDesc',
      'setPriority',
    ]) {
      assert.equal(
        peerEffect.bodyText.includes(forbidden),
        false,
        `QuickCreateSheet narrow peer effect must not call ${forbidden}`,
      );
    }
  });
});
