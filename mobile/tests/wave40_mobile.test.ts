import assert from 'node:assert/strict';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import path from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import {
  DARK_THEME,
  DARK_THEME_LIST,
  LIGHT_THEME,
  LIGHT_THEME_LIST,
  THEMES,
} from '../src/theme.ts';
import { parseTaskDate } from '../src/utils/taskBuckets.ts';
import {
  addLocalDays,
  formatLocalYMD,
  parseDueMeta,
  parseLocalQuickInput,
} from '../src/widget/widgetSync.ts';

const require = createRequire(import.meta.url);
const ts = require('typescript') as typeof import('typescript');

const MOBILE_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');

function readMobileFile(relPath: string): string {
  return fs.readFileSync(path.join(MOBILE_ROOT, relPath), 'utf8');
}

function extractConstFnSource(relPath: string, varName: string): string {
  const src = readMobileFile(relPath);
  const sf = ts.createSourceFile(
    path.basename(relPath),
    src,
    ts.ScriptTarget.Latest,
    true,
    ts.ScriptKind.TSX,
  );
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

function parseHexRgb(hex: string): [number, number, number] {
  const clean = hex.replace('#', '').trim();
  assert.equal(clean.length, 6, `expected 6-digit hex color, got ${hex}`);
  return [
    parseInt(clean.slice(0, 2), 16),
    parseInt(clean.slice(2, 4), 16),
    parseInt(clean.slice(4, 6), 16),
  ];
}

function relativeLuminance(hex: string): number {
  const [r, g, b] = parseHexRgb(hex).map(v => {
    const s = v / 255;
    return s <= 0.03928 ? s / 12.92 : Math.pow((s + 0.055) / 1.055, 2.4);
  });
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

function contrastRatio(hexA: string, hexB: string): number {
  const l1 = relativeLuminance(hexA);
  const l2 = relativeLuminance(hexB);
  const hi = Math.max(l1, l2);
  const lo = Math.min(l1, l2);
  return (hi + 0.05) / (lo + 0.05);
}

// ---------------------------------------------------------------------------
// W40-8: "后天" / 'dayAfter' & DST-Safe Calendar Arithmetic
// ---------------------------------------------------------------------------

describe('W40-8: "后天" / dayAfter quick-create parsing & DST-safe calendar arithmetic', () => {
  it('replaces + 86400000 day arithmetic with DST-safe addLocalDays in widgetSync.ts', () => {
    const src = readMobileFile('src/widget/widgetSync.ts');
    assert.doesNotMatch(src, /\+\s*86400000/, 'widgetSync.ts must not use + 86400000 day arithmetic');

    // Verify calendar rollover across month & year boundaries
    const dec30 = new Date(2026, 11, 30, 23, 30, 0, 0);
    assert.equal(formatLocalYMD(addLocalDays(dec30, 2)), '2027-01-01');
    assert.equal(formatLocalYMD(addLocalDays(dec30, -1)), '2026-12-29');
  });

  it('parseLocalQuickInput handles dayAfter preset and explicit "后天" in time-attached and date-only inputs', () => {
    const now = new Date();
    const todayYmd = formatLocalYMD(addLocalDays(now, 0));
    const tomorrowYmd = formatLocalYMD(addLocalDays(now, 1));
    const dayAfterYmd = formatLocalYMD(addLocalDays(now, 2));

    const rTimePreset = parseLocalQuickInput('15:00 开会', 'dayAfter', 0);
    assert.equal(rTimePreset.title, '开会');
    assert.equal(rTimePreset.due, `${dayAfterYmd} 15:00`);

    const rDateOnlyExplicit = parseLocalQuickInput('后天 提交周报', 'today', 0);
    assert.equal(rDateOnlyExplicit.due, dayAfterYmd);

    const rTimeExplicit = parseLocalQuickInput('后天 09:30 发布', 'today', 0);
    assert.equal(rTimeExplicit.title, '发布');
    assert.equal(rTimeExplicit.due, `${dayAfterYmd} 09:30`);

    const rDateOnlyPreset = parseLocalQuickInput('梳理方案', 'dayAfter', 0);
    assert.equal(rDateOnlyPreset.due, dayAfterYmd);

    const rExplicitOverridesPreset = parseLocalQuickInput('明天 14:00 评审', 'dayAfter', 0);
    assert.equal(rExplicitOverridesPreset.title, '评审');
    assert.equal(rExplicitOverridesPreset.due, `${tomorrowYmd} 14:00`);

    const rTodayExplicit = parseLocalQuickInput('今天 整理待办', 'dayAfter', 0);
    assert.equal(rTodayExplicit.due, todayYmd);
  });

  it('parseDueMeta recognizes "后天" (+2) and "昨天|昨日" (-1) identically to taskBuckets.parseTaskDate', () => {
    const refNow = new Date(2026, 11, 21, 10, 0, 0, 0);

    const mDayAfterTime = parseDueMeta('后天 10:00', refNow);
    const bDayAfterTime = parseTaskDate('后天 10:00', refNow);
    assert.ok(mDayAfterTime && bDayAfterTime);
    assert.equal(mDayAfterTime.ymd, '2026-12-23');
    assert.equal(mDayAfterTime.ymd, bDayAfterTime.ymd);
    assert.equal(mDayAfterTime.dayOffset, 2);
    assert.equal(mDayAfterTime.dayOffset, bDayAfterTime.dayOffset);
    assert.equal(mDayAfterTime.hasTime, true);
    assert.equal(mDayAfterTime.date.getHours(), 10);
    assert.equal(mDayAfterTime.date.getMinutes(), 0);

    const mDayAfter = parseDueMeta('后天', refNow);
    const bDayAfter = parseTaskDate('后天', refNow);
    assert.ok(mDayAfter && bDayAfter);
    assert.equal(mDayAfter.ymd, '2026-12-23');
    assert.equal(mDayAfter.ymd, bDayAfter.ymd);
    assert.equal(mDayAfter.dayOffset, 2);
    assert.equal(mDayAfter.hasTime, false);

    const mYesterday = parseDueMeta('昨天', refNow);
    const bYesterday = parseTaskDate('昨天', refNow);
    assert.ok(mYesterday && bYesterday);
    assert.equal(mYesterday.ymd, '2026-12-20');
    assert.equal(mYesterday.ymd, bYesterday.ymd);
    assert.equal(mYesterday.dayOffset, -1);
    assert.equal(mYesterday.overdue, true);

    const mYesterdayAlt = parseDueMeta('昨日 08:30', refNow);
    const bYesterdayAlt = parseTaskDate('昨日 08:30', refNow);
    assert.ok(mYesterdayAlt && bYesterdayAlt);
    assert.equal(mYesterdayAlt.ymd, '2026-12-20');
    assert.equal(mYesterdayAlt.ymd, bYesterdayAlt.ymd);
    assert.equal(mYesterdayAlt.dayOffset, -1);
    assert.equal(mYesterdayAlt.hasTime, true);
    assert.equal(mYesterdayAlt.overdue, true);
  });

  it('QuickCreateSheet passes duePreset directly to parseLocalQuickInput without mapping dayAfter to none', async () => {
    const src = readMobileFile('src/components/QuickCreateSheet.tsx');
    assert.doesNotMatch(
      src,
      /duePreset\s*===\s*['"]dayAfter['"]\s*\?\s*['"]none['"]/,
      'QuickCreateSheet must not map dayAfter to none before calling parseLocalQuickInput',
    );

    const dayAfterYmd = formatLocalYMD(addLocalDays(new Date(), 2));
    const handleSaveSrc = extractConstFnSource('src/components/QuickCreateSheet.tsx', 'handleSave');
    const createdPayloads: Array<Record<string, unknown>> = [];

    const handleSave = compileFn<(dispatchAfter?: boolean) => Promise<void>>(
      handleSaveSrc,
      {
        title: '15:00 开会',
        desc: '',
        duePreset: 'dayAfter',
        priority: 0,
        prioManuallySet: false,
        customStartAt: '',
        customDue: '',
        images: [],
        targetHostId: '',
        submitting: false,
        submittingRef: { current: false },
        mountedRef: { current: true },
        setErr: () => {},
        formatLocalYMD,
        addDaysLocal: addLocalDays,
        parseLocalQuickInput,
        resolveQuickCreateDue: (c: string, p: string, f: string) => c.trim() || p.trim() || f.trim(),
        onCreate: async (payload: Record<string, unknown>) => {
          createdPayloads.push(payload);
        },
        resetAndClose: () => {},
      },
      'QuickCreateSheet.handleSave.w40.test.cjs',
    );

    await handleSave(false);
    assert.equal(createdPayloads.length, 1);
    assert.equal(createdPayloads[0].title, '开会');
    assert.equal(createdPayloads[0].due, `${dayAfterYmd} 15:00`);

    // Also verify offline handleAiParse preserves dayAfter preset when time is typed
    const handleAiParseSrc = extractConstFnSource('src/components/QuickCreateSheet.tsx', 'handleAiParse');
    let nextTitle = '15:00 开会';
    let nextCustomDue = '';
    const handleAiParse = compileFn<() => Promise<void>>(
      handleAiParseSrc,
      {
        title: '15:00 开会',
        desc: '',
        duePreset: 'dayAfter',
        priority: 0,
        prioManuallySet: false,
        images: [],
        aiBusy: false,
        aiBusyRef: { current: false },
        connected: false,
        onAiParse: undefined,
        mountedRef: { current: true },
        openSeqRef: { current: 1 },
        setErr: () => {},
        setAiBusy: () => {},
        setAiNote: () => {},
        setTitle: (v: string) => {
          nextTitle = v;
        },
        setDesc: () => {},
        setPriority: () => {},
        setPrioManuallySet: () => {},
        setCustomDue: (v: string) => {
          nextCustomDue = v;
        },
        parseLocalQuickInput,
      },
      'QuickCreateSheet.handleAiParse.w40.test.cjs',
    );

    await handleAiParse();
    assert.equal(nextTitle, '开会');
    assert.equal(nextCustomDue, `${dayAfterYmd} 15:00`);
  });
});

// ---------------------------------------------------------------------------
// W40-9: AutomationsScreen Sync Locks & mountedRef Guards
// ---------------------------------------------------------------------------

describe('W40-9: AutomationsScreen sync locks (enablingTplRef, clearingRunsRef) & mountedRef guards', () => {
  it('declares mountedRef unmount cleanup, enablingTplRef, and clearingRunsRef in AutomationsScreen.tsx', () => {
    const src = readMobileFile('src/screens/AutomationsScreen.tsx');
    assert.match(src, /const\s+mountedRef\s*=\s*useRef\(true\)/);
    assert.match(src, /mountedRef\.current\s*=\s*false/);
    assert.match(src, /const\s+enablingTplRef\s*=\s*useRef<string\s*\|\s*null>\(null\)/);
    assert.match(src, /const\s+clearingRunsRef\s*=\s*useRef\(false\)/);
  });

  it('synchronous double-tap on handleEnableTemplate calls onSaveRule strictly once and unlocks in finally', async () => {
    const fnSrc = extractConstFnSource('src/screens/AutomationsScreen.tsx', 'handleEnableTemplate');
    const deferred = createDeferred<void>();
    let saveCalls = 0;
    const enablingTplRef = { current: null as string | null };
    const mountedRef = { current: true };
    const enablingIdHistory: Array<string | null> = [];
    const templatesOpenHistory: boolean[] = [];
    const alerts: Array<[string, string]> = [];

    const handleEnableTemplate = compileFn<(tpl: { id: string; rule: Record<string, unknown> }) => Promise<void>>(
      fnSrc,
      {
        online: true,
        enablingTplRef,
        mountedRef,
        setEnablingTplId: (v: string | null) => enablingIdHistory.push(v),
        setTemplatesOpen: (v: boolean) => templatesOpenHistory.push(v),
        onSaveRule: async () => {
          saveCalls += 1;
          return deferred.promise;
        },
        Haptics: {
          NotificationFeedbackType: { Success: 'success' },
          notificationAsync: () => Promise.resolve(),
        },
        Alert: { alert: (t: string, m: string) => alerts.push([t, m]) },
      },
      'AutomationsScreen.handleEnableTemplate.doubleTap.test.cjs',
    );

    const tpl = { id: 'tpl-1', rule: { name: '每日汇总', enabled: false } };
    const p1 = handleEnableTemplate(tpl);
    const p2 = handleEnableTemplate(tpl);

    assert.equal(saveCalls, 1, 'same-tick double-tap must call onSaveRule strictly once');
    assert.equal(enablingTplRef.current, 'tpl-1');

    deferred.resolve();
    await Promise.all([p1, p2]);

    assert.equal(enablingTplRef.current, null, 'enablingTplRef must reset in finally');
    assert.deepEqual(enablingIdHistory, ['tpl-1', null]);
    assert.deepEqual(templatesOpenHistory, [false]);
    assert.equal(alerts.length, 0);
  });

  it('synchronous double-tap on handleConfirmClearRuns calls onClearRuns strictly once and unlocks in finally', async () => {
    const fnSrc = extractConstFnSource('src/screens/AutomationsScreen.tsx', 'handleConfirmClearRuns');
    const deferred = createDeferred<number>();
    let clearCalls = 0;
    const clearingRunsRef = { current: false };
    const mountedRef = { current: true };
    const alerts: Array<[string, string]> = [];

    const handleConfirmClearRuns = compileFn<(targetId: string) => void>(
      fnSrc,
      {
        onClearRuns: async () => {
          clearCalls += 1;
          return deferred.promise;
        },
        clearingRunsRef,
        mountedRef,
        Alert: { alert: (t: string, m: string) => alerts.push([t, m]) },
      },
      'AutomationsScreen.handleConfirmClearRuns.doubleTap.test.cjs',
    );

    handleConfirmClearRuns('');
    handleConfirmClearRuns('');
    assert.equal(clearCalls, 1, 'same-tick double-tap must call onClearRuns strictly once');
    assert.equal(clearingRunsRef.current, true);

    deferred.resolve(3);
    await flushMicrotasks();
    assert.equal(clearingRunsRef.current, false, 'clearingRunsRef must reset in finally');
    assert.equal(alerts.length, 0);
  });

  it('suppresses all post-unmount state mutations and alerts across handleToggle, handleRunNow, handleEnableTemplate, and handleConfirmClearRuns while resetting refs', async () => {
    const toggleSrc = extractConstFnSource('src/screens/AutomationsScreen.tsx', 'handleToggle');
    const runNowSrc = extractConstFnSource('src/screens/AutomationsScreen.tsx', 'handleRunNow');
    const enableTplSrc = extractConstFnSource('src/screens/AutomationsScreen.tsx', 'handleEnableTemplate');
    const clearRunsSrc = extractConstFnSource('src/screens/AutomationsScreen.tsx', 'handleConfirmClearRuns');

    const hapticsStub = {
      ImpactFeedbackStyle: { Medium: 'medium' },
      NotificationFeedbackType: { Success: 'success' },
      impactAsync: () => Promise.resolve(),
      notificationAsync: () => Promise.resolve(),
    };

    // 1) handleToggle rejects after unmount
    {
      const def = createDeferred<void>();
      const mountedRef = { current: true };
      const busyRuleIdRef = { current: null as string | null };
      const postUnmountCalls: string[] = [];
      const handleToggle = compileFn<(rule: { id: string }, next: boolean) => void>(
        toggleSrc,
        {
          online: true,
          busyRuleIdRef,
          mountedRef,
          setBusyRuleId: (v: string | null) => {
            if (!mountedRef.current) postUnmountCalls.push(`setBusyRuleId(${String(v)})`);
          },
          onToggleRule: () => def.promise,
          Alert: {
            alert: (t: string) => {
              if (!mountedRef.current) postUnmountCalls.push(`Alert(${t})`);
            },
          },
        },
        'AutomationsScreen.handleToggle.unmount.test.cjs',
      );
      handleToggle({ id: 'r1' }, true);
      mountedRef.current = false;
      def.reject(new Error('network lost'));
      await flushMicrotasks();
      assert.equal(busyRuleIdRef.current, null, 'busyRuleIdRef must reset unconditionally on unmount');
      assert.deepEqual(postUnmountCalls, []);
    }

    // 2) handleRunNow resolves & rejects after unmount
    for (const outcome of ['resolve', 'reject'] as const) {
      const def = createDeferred<void>();
      const mountedRef = { current: true };
      const busyRuleIdRef = { current: null as string | null };
      const postUnmountCalls: string[] = [];
      const handleRunNow = compileFn<(rule: { id: string }) => void>(
        runNowSrc,
        {
          online: true,
          busyRuleIdRef,
          mountedRef,
          Haptics: hapticsStub,
          setBusyRuleId: (v: string | null) => {
            if (!mountedRef.current) postUnmountCalls.push(`setBusyRuleId(${String(v)})`);
          },
          setRunsRuleFilter: (v: string) => {
            if (!mountedRef.current) postUnmountCalls.push(`setRunsRuleFilter(${v})`);
          },
          setSubTab: (v: string) => {
            if (!mountedRef.current) postUnmountCalls.push(`setSubTab(${v})`);
          },
          onRunRuleNow: () => def.promise,
          Alert: {
            alert: (t: string) => {
              if (!mountedRef.current) postUnmountCalls.push(`Alert(${t})`);
            },
          },
        },
        `AutomationsScreen.handleRunNow.unmount.${outcome}.test.cjs`,
      );
      handleRunNow({ id: 'r2' });
      mountedRef.current = false;
      if (outcome === 'resolve') def.resolve();
      else def.reject(new Error('boom'));
      await flushMicrotasks();
      assert.equal(busyRuleIdRef.current, null);
      assert.deepEqual(postUnmountCalls, []);
    }

    // 3) handleEnableTemplate resolves & rejects after unmount
    for (const outcome of ['resolve', 'reject'] as const) {
      const def = createDeferred<void>();
      const mountedRef = { current: true };
      const enablingTplRef = { current: null as string | null };
      const postUnmountCalls: string[] = [];
      const handleEnableTemplate = compileFn<(tpl: { id: string; rule: Record<string, unknown> }) => Promise<void>>(
        enableTplSrc,
        {
          online: true,
          enablingTplRef,
          mountedRef,
          Haptics: hapticsStub,
          setEnablingTplId: (v: string | null) => {
            if (!mountedRef.current) postUnmountCalls.push(`setEnablingTplId(${String(v)})`);
          },
          setTemplatesOpen: (v: boolean) => {
            if (!mountedRef.current) postUnmountCalls.push(`setTemplatesOpen(${String(v)})`);
          },
          onSaveRule: () => def.promise,
          Alert: {
            alert: (t: string) => {
              if (!mountedRef.current) postUnmountCalls.push(`Alert(${t})`);
            },
          },
        },
        `AutomationsScreen.handleEnableTemplate.unmount.${outcome}.test.cjs`,
      );
      const p = handleEnableTemplate({ id: 'tpl-2', rule: { name: '模板' } });
      mountedRef.current = false;
      if (outcome === 'resolve') def.resolve();
      else def.reject(new Error('save failed'));
      await p;
      assert.equal(enablingTplRef.current, null);
      assert.deepEqual(postUnmountCalls, []);
    }

    // 4) handleConfirmClearRuns rejects after unmount
    {
      const def = createDeferred<number>();
      const mountedRef = { current: true };
      const clearingRunsRef = { current: false };
      const postUnmountCalls: string[] = [];
      const handleConfirmClearRuns = compileFn<(targetId: string) => void>(
        clearRunsSrc,
        {
          onClearRuns: () => def.promise,
          clearingRunsRef,
          mountedRef,
          Alert: {
            alert: (t: string) => {
              if (!mountedRef.current) postUnmountCalls.push(`Alert(${t})`);
            },
          },
        },
        'AutomationsScreen.handleConfirmClearRuns.unmount.test.cjs',
      );
      handleConfirmClearRuns('r3');
      mountedRef.current = false;
      def.reject(new Error('clear failed'));
      await flushMicrotasks();
      assert.equal(clearingRunsRef.current, false);
      assert.deepEqual(postUnmountCalls, []);
    }
  });
});

// ---------------------------------------------------------------------------
// W40-10: Mobile WCAG AA >= 4.5:1 Theme Contrast Calibration
// ---------------------------------------------------------------------------

describe('W40-10: WCAG 2.1 AA >= 4.5:1 contrast across ALL exported mobile themes', () => {
  it('applies calibrated tokens to obsidian, tokyo_dusk, frost_glass, warm_paper, and sage_mist', () => {
    assert.equal(DARK_THEME.accentFg, '#0B1120');
    assert.equal(THEMES.tokyo_dusk.accentFg, '#120B24');
    assert.equal(LIGHT_THEME.accent, '#3B63D9');
    assert.equal(LIGHT_THEME.accent2, '#2E54C7');
    assert.equal(LIGHT_THEME.err, '#C2384F');
    assert.equal(THEMES.warm_paper.accent, '#A45A30');
    assert.equal(THEMES.warm_paper.accent2, '#894822');
    assert.equal(THEMES.warm_paper.err, '#B83C4B');
    assert.equal(THEMES.sage_mist.err, '#BA3C4F');
  });

  it('meets >= 4.5:1 WCAG 2.1 contrast for (accent, accentFg), (text1/text2/ok/warn/err, bg) across all 24 themes', () => {
    const allThemes = [...DARK_THEME_LIST, ...LIGHT_THEME_LIST];
    assert.equal(allThemes.length, Object.keys(THEMES).length);

    const failures: string[] = [];
    for (const t of allThemes) {
      const checks: Array<[string, string, string]> = [
        ['accent/accentFg', t.accent, t.accentFg],
        ['text1/bg', t.text1, t.bg],
        ['text2/bg', t.text2, t.bg],
        ['ok/bg', t.ok, t.bg],
        ['warn/bg', t.warn, t.bg],
        ['err/bg', t.err, t.bg],
      ];
      for (const [label, a, b] of checks) {
        const ratio = contrastRatio(a, b);
        if (ratio < 4.5) {
          failures.push(`${t.id} ${label}=${ratio.toFixed(2)} (${a} vs ${b})`);
        }
      }
    }
    assert.deepEqual(failures, [], `WCAG AA contrast failures:\n${failures.join('\n')}`);
  });
});
