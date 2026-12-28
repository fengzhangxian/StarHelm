import assert from 'node:assert/strict';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import path from 'node:path';
import { afterEach, describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import {
  MAX_LIVE_SCREEN_LINES,
  clearTaskScreen,
  getTaskScreenBaseLineOffset,
  getTaskScreenSnapshot,
  pushTaskScreenPacket,
  setTaskScreenFull,
} from '../src/utils/liveStreamStore.ts';

const require = createRequire(import.meta.url);
const ts = require('typescript') as typeof import('typescript');

const MOBILE_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');

function readMobileFile(relPath: string): string {
  return fs.readFileSync(path.join(MOBILE_ROOT, relPath), 'utf8');
}

type SliceTerminalTailFn = (text: string, maxChars?: number) => string;

/**
 * Extracts and compiles the real `TERMINAL_PARSE_MAX_CHARS` and `sliceTerminalTailForParse`
 * from `src/components/AgentOutputView.tsx` without importing the React Native runtime.
 */
function loadSliceTerminalTailForParse(): {
  maxChars: number;
  sliceTerminalTailForParse: SliceTerminalTailFn;
} {
  const src = readMobileFile('src/components/AgentOutputView.tsx');
  const sf = ts.createSourceFile(
    'AgentOutputView.tsx',
    src,
    ts.ScriptTarget.Latest,
    true,
    ts.ScriptKind.TSX,
  );
  const snippets: string[] = [];

  for (const stmt of sf.statements) {
    if (
      ts.isVariableStatement(stmt) &&
      stmt.declarationList.declarations.some(
        d => ts.isIdentifier(d.name) && d.name.text === 'TERMINAL_PARSE_MAX_CHARS',
      )
    ) {
      snippets.push(src.slice(stmt.getStart(sf), stmt.getEnd()));
    } else if (
      ts.isFunctionDeclaration(stmt) &&
      stmt.name?.text === 'sliceTerminalTailForParse'
    ) {
      snippets.push(src.slice(stmt.getStart(sf), stmt.getEnd()));
    }
  }

  assert.ok(
    snippets.some(s => s.includes('export function sliceTerminalTailForParse')),
    'expected exported sliceTerminalTailForParse in src/components/AgentOutputView.tsx',
  );

  const transpiled = ts.transpileModule(snippets.join('\n\n'), {
    compilerOptions: {
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2022,
    },
  });

  const mod: { exports: Record<string, unknown> } = { exports: {} };
  const factory = vm.runInThisContext(
    `(function(exports, module) {\n${transpiled.outputText}\n})`,
    { filename: 'AgentOutputView.sliceTerminalTailForParse.cjs' },
  ) as (
    exports: Record<string, unknown>,
    module: { exports: Record<string, unknown> },
  ) => void;
  factory(mod.exports, mod);

  const fn = mod.exports.sliceTerminalTailForParse;
  const maxChars = mod.exports.TERMINAL_PARSE_MAX_CHARS;
  assert.equal(typeof fn, 'function', 'sliceTerminalTailForParse must be a function');
  assert.equal(typeof maxChars, 'number', 'TERMINAL_PARSE_MAX_CHARS must be a number');

  return {
    maxChars: maxChars as number,
    sliceTerminalTailForParse: fn as SliceTerminalTailFn,
  };
}

function makeNumberedLines(count: number, startIdx = 0): string[] {
  const out: string[] = [];
  for (let i = 0; i < count; i++) {
    out.push(`line-${startIdx + i}`);
  }
  return out;
}

describe('Wave-32 M1: liveStreamStore bounded screenLines with screenBaseLineOffset', () => {
  afterEach(() => {
    clearTaskScreen();
  });

  it('exports MAX_LIVE_SCREEN_LINES = 2000', () => {
    assert.equal(MAX_LIVE_SCREEN_LINES, 2000);
  });

  it('trims full screen snapshots > 2000 lines and preserves exact tail alignment on subsequent deltas', () => {
    const initialLines = makeNumberedLines(2500);
    let now = 1_000_000;

    const okFull = pushTaskScreenPacket(
      'task-m1-full',
      { screen: initialLines.join('\n') },
      { now, throttleMs: 0 },
    );
    assert.equal(okFull, true);
    assert.equal(getTaskScreenBaseLineOffset(), 500);

    const snap1 = getTaskScreenSnapshot();
    const lines1 = snap1.text.split('\n');
    assert.equal(lines1.length, MAX_LIVE_SCREEN_LINES);
    assert.equal(lines1[0], 'line-500');
    assert.equal(lines1[lines1.length - 1], 'line-2499');

    // Delta 1: overwrite last line (2499) and append 2 new lines (2500, 2501)
    now += 400;
    pushTaskScreenPacket(
      'task-m1-full',
      { delta: true, keepLines: 2499, tail: 'line-2499-edited\nline-2500\nline-2501' },
      { now, throttleMs: 0 },
    );
    assert.equal(getTaskScreenBaseLineOffset(), 502);

    const lines2 = getTaskScreenSnapshot().text.split('\n');
    assert.equal(lines2.length, MAX_LIVE_SCREEN_LINES);
    assert.equal(lines2[0], 'line-502');
    assert.deepEqual(lines2.slice(-4), [
      'line-2498',
      'line-2499-edited',
      'line-2500',
      'line-2501',
    ]);

    // Delta 2: rewrite earlier lines inside the active window without overflowing
    now += 400;
    pushTaskScreenPacket(
      'task-m1-full',
      { delta: true, keepLines: 2498, tail: 'line-2498-v2\nline-2499-v2' },
      { now, throttleMs: 0 },
    );
    assert.equal(getTaskScreenBaseLineOffset(), 502);

    const lines3 = getTaskScreenSnapshot().text.split('\n');
    assert.equal(lines3.length, 1998);
    assert.equal(lines3[0], 'line-502');
    assert.deepEqual(lines3.slice(-3), ['line-2497', 'line-2498-v2', 'line-2499-v2']);

    // Delta 3: push 5 more lines -> advances base offset by 3
    now += 400;
    pushTaskScreenPacket(
      'task-m1-full',
      {
        delta: true,
        keepLines: 2500,
        tail: 'line-2500-a\nline-2501-a\nline-2502-a\nline-2503-a\nline-2504-a',
      },
      { now, throttleMs: 0 },
    );
    assert.equal(getTaskScreenBaseLineOffset(), 505);

    const lines4 = getTaskScreenSnapshot().text.split('\n');
    assert.equal(lines4.length, MAX_LIVE_SCREEN_LINES);
    assert.equal(lines4[0], 'line-505');
    assert.deepEqual(lines4.slice(-6), [
      'line-2499-v2',
      'line-2500-a',
      'line-2501-a',
      'line-2502-a',
      'line-2503-a',
      'line-2504-a',
    ]);
  });

  it('caps growing delta streams at 2000 lines and stays aligned across repeated evictions', () => {
    let now = 2_000_000;
    const batch1 = makeNumberedLines(1500, 0);
    pushTaskScreenPacket(
      'task-m1-grow',
      { delta: true, keepLines: 0, tail: batch1.join('\n') },
      { now, throttleMs: 0 },
    );
    assert.equal(getTaskScreenBaseLineOffset(), 0);
    assert.equal(getTaskScreenSnapshot().text.split('\n').length, 1500);

    // Append 700 lines -> total 2200 -> trimmed to 2000 with offset 200
    now += 400;
    const batch2 = makeNumberedLines(700, 1500);
    pushTaskScreenPacket(
      'task-m1-grow',
      { delta: true, keepLines: 1500, tail: batch2.join('\n') },
      { now, throttleMs: 0 },
    );
    assert.equal(getTaskScreenBaseLineOffset(), 200);
    const afterBatch2 = getTaskScreenSnapshot().text.split('\n');
    assert.equal(afterBatch2.length, MAX_LIVE_SCREEN_LINES);
    assert.equal(afterBatch2[0], 'line-200');
    assert.equal(afterBatch2[afterBatch2.length - 1], 'line-2199');

    // Stream 50 single-line delta updates like a live spinner/log tail
    let totalLines = 2200;
    for (let step = 0; step < 50; step++) {
      now += 350;
      pushTaskScreenPacket(
        'task-m1-grow',
        { delta: true, keepLines: totalLines - 1, tail: `line-${totalLines - 1}-done\nline-${totalLines}` },
        { now, throttleMs: 0 },
      );
      totalLines += 1;
    }

    assert.equal(getTaskScreenBaseLineOffset(), 250);
    const finalLines = getTaskScreenSnapshot().text.split('\n');
    assert.equal(finalLines.length, MAX_LIVE_SCREEN_LINES);
    assert.equal(finalLines[0], 'line-250');
    assert.equal(finalLines[finalLines.length - 2], 'line-2248-done');
    assert.equal(finalLines[finalLines.length - 1], 'line-2249');
  });

  it('recovers cleanly when a delta shrinks keepLines below screenBaseLineOffset (e.g. terminal clear)', () => {
    let now = 3_000_000;
    pushTaskScreenPacket(
      'task-m1-reset',
      { screen: makeNumberedLines(2300).join('\n') },
      { now, throttleMs: 0 },
    );
    assert.equal(getTaskScreenBaseLineOffset(), 300);

    // Terminal clears and restarts at line 0
    now += 400;
    pushTaskScreenPacket(
      'task-m1-reset',
      { delta: true, keepLines: 0, tail: 'fresh-0\nfresh-1' },
      { now, throttleMs: 0 },
    );
    assert.equal(getTaskScreenBaseLineOffset(), 0);
    assert.deepEqual(getTaskScreenSnapshot().text.split('\n'), ['fresh-0', 'fresh-1']);

    // Subsequent delta against cleared screen aligns normally
    now += 400;
    pushTaskScreenPacket(
      'task-m1-reset',
      { delta: true, keepLines: 2, tail: 'fresh-2' },
      { now, throttleMs: 0 },
    );
    assert.equal(getTaskScreenBaseLineOffset(), 0);
    assert.deepEqual(getTaskScreenSnapshot().text.split('\n'), ['fresh-0', 'fresh-1', 'fresh-2']);
  });

  it('trims setTaskScreenFull > 2000 lines and resets offset on task switch or clearTaskScreen', () => {
    setTaskScreenFull('task-a', makeNumberedLines(2150).join('\n'), 4_000_000);
    assert.equal(getTaskScreenBaseLineOffset(), 150);
    const snapA = getTaskScreenSnapshot().text.split('\n');
    assert.equal(snapA.length, MAX_LIVE_SCREEN_LINES);
    assert.equal(snapA[0], 'line-150');

    // Delta against task-a stays aligned
    pushTaskScreenPacket(
      'task-a',
      { delta: true, keepLines: 2150, tail: 'line-2150' },
      { now: 4_000_500, throttleMs: 0 },
    );
    assert.equal(getTaskScreenBaseLineOffset(), 151);
    assert.equal(getTaskScreenSnapshot().text.split('\n').at(-1), 'line-2150');

    // Switch to task-b -> offset resets to 0
    pushTaskScreenPacket(
      'task-b',
      { screen: 'hello-b\nworld-b' },
      { now: 4_001_000, throttleMs: 0 },
    );
    assert.equal(getTaskScreenBaseLineOffset(), 0);
    assert.equal(getTaskScreenSnapshot().text, 'hello-b\nworld-b');

    clearTaskScreen();
    assert.equal(getTaskScreenBaseLineOffset(), 0);
  });
});

describe('Wave-32 M1: sliceTerminalTailForParse newline alignment within 32 KB', () => {
  const { maxChars, sliceTerminalTailForParse } = loadSliceTerminalTailForParse();

  it('defaults to 32768 chars and returns short strings untouched', () => {
    assert.equal(maxChars, 32768);
    assert.equal(sliceTerminalTailForParse(''), '');
    assert.equal(sliceTerminalTailForParse('hello\nworld'), 'hello\nworld');
    const exact = 'a'.repeat(32768);
    assert.equal(sliceTerminalTailForParse(exact), exact);
  });

  it('aligns forward to the next newline boundary when slicing > 32 KB logs', () => {
    // Construct 1,500 lines of ~52 chars each (~78 KB total)
    const lines = Array.from({ length: 1500 }, (_, i) =>
      `[LOG-${String(i).padStart(4, '0')}] executing build step payload #${i} ok`,
    );
    const fullLog = lines.join('\n');
    assert.ok(fullLog.length > 60_000, `expected > 60000 chars, got ${fullLog.length}`);

    const sliced = sliceTerminalTailForParse(fullLog);
    assert.ok(sliced.length <= 32768, `expected <= 32768 chars, got ${sliced.length}`);
    assert.ok(sliced.length > 32000, 'should preserve nearly the full 32 KB window');
    const firstSlicedLine = sliced.split('\n')[0];
    assert.ok(
      /^\[LOG-\d{4}\] executing build step payload #\d+ ok$/.test(firstSlicedLine),
      `first line must be cleanly newline-aligned, got: ${firstSlicedLine}`,
    );
    assert.ok(sliced.endsWith(lines[lines.length - 1]), 'must preserve the exact tail');
  });

  it('keeps the complete line when start lands right after a newline boundary', () => {
    const text = 'first\nsecond\nthird';
    // 'second\nthird' is 12 chars; text[text.length - 12 - 1] === '\n'
    assert.equal(sliceTerminalTailForParse(text, 12), 'second\nthird');
    // 13 chars lands on 't' of 'first' -> advances forward past '\n' to 'second\nthird'
    assert.equal(sliceTerminalTailForParse(text, 13), 'second\nthird');
  });

  it('handles giant single lines without newlines or with only a trailing newline', () => {
    const noNl = 'x'.repeat(40_000);
    const res1 = sliceTerminalTailForParse(noNl);
    assert.equal(res1.length, 32768);
    assert.equal(res1, 'x'.repeat(32768));

    const trailingNl = `${'y'.repeat(40_000)}\n`;
    const res2 = sliceTerminalTailForParse(trailingNl);
    assert.equal(res2.length, 32768);
    assert.ok(res2.endsWith('y\n'));
  });

  it('applies sliceTerminalTailForParse before stripAnsi and segmentTerminalOutput in AgentTerminalView', () => {
    const src = readMobileFile('src/components/AgentOutputView.tsx');
    const termIdx = src.indexOf('export const AgentTerminalView = React.memo(');
    assert.ok(termIdx > 0, 'AgentTerminalView must exist');
    const termSlice = src.slice(termIdx, termIdx + 4800);
    assert.ok(
      /stripAnsi\(sliceTerminalTailForParse\((?:text|effectiveText)\)\)/.test(termSlice) ||
        (/sliceTerminalTailForParse\((?:text|effectiveText)\)/.test(termSlice) &&
          /stripAnsi\(rawTail\)/.test(termSlice) &&
          /segmentTerminalOutput\(rawTail/.test(termSlice)),
      'AgentTerminalView must slice terminal text via sliceTerminalTailForParse before stripAnsi/segmentTerminalOutput',
    );
  });
});

describe('Wave-32 M2: Incremental pagination invariants in AgentOutputView and MarkdownView', () => {
  it('paginates 全部步骤 with allVisibleLimit (default 40, reset on taskId, +40 per tap) instead of hard slice(-60)', () => {
    const src = readMobileFile('src/components/AgentOutputView.tsx');
    assert.equal(
      src.includes('allSteps.slice(-60)'),
      false,
      '全部步骤 must not silently drop steps via hardcoded allSteps.slice(-60)',
    );
    assert.ok(src.includes('const ALL_STEPS_PAGE_SIZE = 40;'));
    assert.ok(src.includes('const [allVisibleLimit, setAllVisibleLimit] = useState(ALL_STEPS_PAGE_SIZE);'));
    assert.ok(src.includes('allSteps.slice(-allVisibleLimit)'));
    assert.ok(src.includes('setAllVisibleLimit(prev => prev + ALL_STEPS_PAGE_SIZE)'));
    assert.ok(src.includes('加载更早 ${Math.min(ALL_STEPS_PAGE_SIZE, allHiddenCount)} 条（剩余 ${allHiddenCount} 条）'));

    // Reset on taskId change
    const resetIdx = src.indexOf('setAllVisibleLimit(ALL_STEPS_PAGE_SIZE);');
    assert.ok(resetIdx > 0, 'allVisibleLimit must reset on task change');
    const aroundReset = src.slice(Math.max(0, resetIdx - 120), resetIdx + 120);
    assert.ok(aroundReset.includes('[taskId]'), 'allVisibleLimit reset effect must depend on [taskId]');
  });

  it('paginates 精简对话 incrementally with convVisibleLimit stepping by 20 per tap', () => {
    const src = readMobileFile('src/components/AgentOutputView.tsx');
    assert.equal(
      src.includes('showEarlier'),
      false,
      '精简对话 must replace one-shot showEarlier boolean with incremental convVisibleLimit',
    );
    assert.ok(src.includes('const CONV_PAGE_STEP = 20;'));
    assert.ok(src.includes('const [convVisibleLimit, setConvVisibleLimit] = useState(CONV_INITIAL_LIMIT);'));
    assert.ok(src.includes('convItems.slice(-convVisibleLimit)'));
    assert.ok(src.includes('setConvVisibleLimit(prev => prev + CONV_PAGE_STEP)'));
  });

  it('paginates expanded ProcessAccordion steps starting at 25 and stepping by 25', () => {
    const src = readMobileFile('src/components/AgentOutputView.tsx');
    assert.ok(src.includes('const ACCORDION_PAGE_SIZE = 25;'));

    const accStart = src.indexOf('function ProcessAccordion(');
    const accEnd = src.indexOf('export const AgentWorkbenchCard =');
    assert.ok(accStart > 0 && accEnd > accStart);
    const accSrc = src.slice(accStart, accEnd);

    assert.ok(accSrc.includes('useState(ACCORDION_PAGE_SIZE)'));
    assert.ok(accSrc.includes('steps.slice(0, visibleCount)'));
    assert.ok(accSrc.includes('setVisibleCount(prev => prev + ACCORDION_PAGE_SIZE)'));
    assert.ok(accSrc.includes('展开更多（剩余 ${hiddenCount} 步）'));
  });

  it('paginates MarkdownView DiffCodeBlock by DIFF_PAGE_STEP = 150 while keeping DIFF_INITIAL_LINE_CAP = 160 intact', () => {
    const src = readMobileFile('src/components/MarkdownView.tsx');
    assert.ok(src.includes('export const DIFF_INITIAL_LINE_CAP = 160;'));
    assert.ok(src.includes('export const DIFF_PAGE_STEP = 150;'));

    const diffStart = src.indexOf('const DiffCodeBlock = React.memo(');
    const diffEnd = src.indexOf('interface MarkdownViewProps');
    assert.ok(diffStart > 0 && diffEnd > diffStart);
    const diffSrc = src.slice(diffStart, diffEnd);

    assert.equal(
      diffSrc.includes('setExpanded('),
      false,
      'DiffCodeBlock must replace one-shot boolean expanded with incremental visibleCount',
    );
    assert.ok(diffSrc.includes('const [visibleCount, setVisibleCount] = useState(DIFF_INITIAL_LINE_CAP);'));
    assert.ok(diffSrc.includes('lines.slice(0, visibleCount)'));
    assert.ok(diffSrc.includes('setVisibleCount(prev => prev + DIFF_PAGE_STEP)'));
    assert.ok(
      diffSrc.includes('展开更多 {Math.min(DIFF_PAGE_STEP, hiddenCount)} 行（剩余 {hiddenCount} 行）'),
    );
    assert.ok(
      diffSrc.includes('展开剩余 {hiddenCount} 行'),
      'must keep Wave-21 final-chunk label intact',
    );
  });
});
