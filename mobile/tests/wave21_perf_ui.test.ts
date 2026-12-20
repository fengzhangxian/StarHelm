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

type SplitFn = (text: string) => { finalized: string[]; active: string };

/**
 * Extracts and executes the pure `splitFinalizedMarkdownBlocks` helper directly from
 * `src/components/ChatModal.tsx` via the TypeScript compiler API so tests exercise
 * the live implementation without pulling in the React Native runtime.
 */
function loadSplitFinalizedMarkdownBlocks(): SplitFn {
  const src = readMobileFile('src/components/ChatModal.tsx');
  const sf = ts.createSourceFile('ChatModal.tsx', src, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
  const snippets: string[] = [];

  for (const stmt of sf.statements) {
    if (ts.isFunctionDeclaration(stmt) && stmt.name) {
      const name = stmt.name.text;
      if (name === 'isMarkdownFenceClose' || name === 'splitFinalizedMarkdownBlocks') {
        snippets.push(src.slice(stmt.getStart(sf), stmt.getEnd()));
      }
    }
  }

  assert.ok(
    snippets.some(s => s.includes('export function splitFinalizedMarkdownBlocks')),
    'expected exported splitFinalizedMarkdownBlocks in src/components/ChatModal.tsx',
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
    { filename: 'ChatModal.splitFinalizedMarkdownBlocks.cjs' },
  ) as (exports: Record<string, unknown>, module: { exports: Record<string, unknown> }) => void;
  factory(mod.exports, mod);
  const fn = mod.exports.splitFinalizedMarkdownBlocks;
  assert.equal(typeof fn, 'function', 'splitFinalizedMarkdownBlocks must be a function');
  return fn as SplitFn;
}

/**
 * Extracts the exported numeric constant `DIFF_INITIAL_LINE_CAP` directly from
 * `src/components/MarkdownView.tsx` via AST inspection without loading React Native.
 */
function loadDiffInitialLineCap(): number {
  const src = readMobileFile('src/components/MarkdownView.tsx');
  const sf = ts.createSourceFile('MarkdownView.tsx', src, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);

  for (const stmt of sf.statements) {
    if (
      ts.isVariableStatement(stmt) &&
      stmt.modifiers?.some(m => m.kind === ts.SyntaxKind.ExportKeyword)
    ) {
      for (const decl of stmt.declarationList.declarations) {
        if (ts.isIdentifier(decl.name) && decl.name.text === 'DIFF_INITIAL_LINE_CAP' && decl.initializer) {
          if (ts.isNumericLiteral(decl.initializer)) {
            return Number(decl.initializer.text);
          }
        }
      }
    }
  }

  assert.fail('expected exported numeric literal DIFF_INITIAL_LINE_CAP in src/components/MarkdownView.tsx');
}

describe('Wave-21 P0 #3: splitFinalizedMarkdownBlocks & isolated streaming footer', () => {
  const splitFinalizedMarkdownBlocks = loadSplitFinalizedMarkdownBlocks();

  it('handles empty string and blank-only input', () => {
    assert.deepEqual(splitFinalizedMarkdownBlocks(''), { finalized: [], active: '' });
    assert.deepEqual(splitFinalizedMarkdownBlocks('   \n\n  '), { finalized: [], active: '' });
  });

  it('keeps a single paragraph in active without premature splitting', () => {
    assert.deepEqual(splitFinalizedMarkdownBlocks('单行回复内容'), {
      finalized: [],
      active: '单行回复内容',
    });
    assert.deepEqual(splitFinalizedMarkdownBlocks('第一行\n第二行'), {
      finalized: [],
      active: '第一行\n第二行',
    });
    assert.deepEqual(splitFinalizedMarkdownBlocks('第一行\n'), {
      finalized: [],
      active: '第一行',
    });
  });

  it('splits completed paragraphs on blank lines while keeping the trailing paragraph active', () => {
    const res = splitFinalizedMarkdownBlocks('段落一\n续行一\n\n段落二\r\n\r\n段落三正在输出');
    assert.deepEqual(res, {
      finalized: ['段落一\n续行一', '段落二'],
      active: '段落三正在输出',
    });
  });

  it('keeps an unclosed fenced code block (including internal blank lines) intact in active', () => {
    const input = [
      '先看代码示例：',
      '',
      '```ts',
      'function demo() {',
      '',
      '  return 42;',
    ].join('\n');

    const res = splitFinalizedMarkdownBlocks(input);
    assert.deepEqual(res, {
      finalized: ['先看代码示例：'],
      active: ['```ts', 'function demo() {', '', '  return 42;'].join('\n'),
    });
  });

  it('moves a closed fenced code block (backtick or tilde) into finalized once followed by a blank line', () => {
    const input = [
      '```ts',
      'const a = 1;',
      '',
      'const b = 2;',
      '```',
      '',
      '~~~bash',
      'echo hi',
      '',
      'echo bye',
      '~~~',
      '',
      '后续总结',
    ].join('\n');

    const res = splitFinalizedMarkdownBlocks(input);
    assert.deepEqual(res, {
      finalized: [
        ['```ts', 'const a = 1;', '', 'const b = 2;', '```'].join('\n'),
        ['~~~bash', 'echo hi', '', 'echo bye', '~~~'].join('\n'),
      ],
      active: '后续总结',
    });
  });

  it('keeps a multi-line markdown table intact until a blank line terminates it', () => {
    const tableLines = [
      '| 指标 | 变更前 | 变更后 |',
      '| --- | --- | --- |',
      '| 帧率 | 25fps | 60fps |',
      '| 重渲染 | 整页 | 仅尾部块 |',
    ];

    const streaming = tableLines.join('\n');
    assert.deepEqual(splitFinalizedMarkdownBlocks(streaming), {
      finalized: [],
      active: streaming,
    });

    const completed = `${streaming}\n\n验收结论：流畅。`;
    assert.deepEqual(splitFinalizedMarkdownBlocks(completed), {
      finalized: [streaming],
      active: '验收结论：流畅。',
    });
  });

  it('does not treat single-line inline triple-backtick code as an unclosed fence', () => {
    const input = '```inline``` 示例\n\n下一段';
    assert.deepEqual(splitFinalizedMarkdownBlocks(input), {
      finalized: ['```inline``` 示例'],
      active: '下一段',
    });
  });

  it('isolates useChatStream out of ConnectedChatModal/ChatModalInner into memoized ChatStreamFooter', () => {
    const appSrc = readMobileFile('App.tsx');
    assert.equal(
      appSrc.includes('useChatStream'),
      false,
      'App.tsx / ConnectedChatModal must not subscribe to useChatStream()',
    );

    const chatSrc = readMobileFile('src/components/ChatModal.tsx');
    const chatStreamUses = chatSrc.match(/\buseChatStream\s*\(/g) || [];
    assert.equal(chatStreamUses.length, 1, 'useChatStream() should be called strictly once in ChatModal.tsx');

    const footerIdx = chatSrc.indexOf('const ChatStreamFooter = memo(');
    const innerIdx = chatSrc.indexOf('function ChatModalInner(');
    const callIdx = chatSrc.indexOf('useChatStream()');
    assert.ok(footerIdx > 0 && innerIdx > footerIdx, 'ChatStreamFooter should be defined before ChatModalInner');
    assert.ok(
      callIdx > footerIdx && callIdx < innerIdx,
      'useChatStream() must live inside ChatStreamFooter, not ChatModalInner',
    );
  });
});

describe('Wave-21 P1 #8: MarkdownView DiffCodeBlock line cap', () => {
  it('exports sensible DIFF_INITIAL_LINE_CAP = 160 and renders an on-demand expand button', () => {
    const cap = loadDiffInitialLineCap();
    assert.equal(cap, 160);
    assert.ok(cap >= 80 && cap <= 300, 'DIFF_INITIAL_LINE_CAP should balance initial mount speed and readability');

    const mdSrc = readMobileFile('src/components/MarkdownView.tsx');
    assert.ok(mdSrc.includes('const DiffCodeBlock = React.memo('), 'DiffCodeBlock must be React.memo');
    assert.ok(mdSrc.includes('<DiffCodeBlock code={b.code} theme={theme} />'), 'fenced diff blocks must use DiffCodeBlock');
    assert.ok(mdSrc.includes('展开剩余 {hiddenCount} 行'), 'DiffCodeBlock must render inline expand button');
  });
});

describe('Wave-21 P1 #7 & #9: FlatList memoization/windowing & LunarDatePicker contrast', () => {
  it('hoists keyExtractor, memoizes row cards, stabilizes renderItem, and configures windowing on all 3 screens', () => {
    const checks: Array<{ file: string; keyFn: string; rowMemo: string }> = [
      {
        file: 'src/screens/CodeReviewScreen.tsx',
        keyFn: 'const codeReviewKeyExtractor =',
        rowMemo: 'const CodeReviewRowItem = React.memo(',
      },
      {
        file: 'src/screens/SplitWorkbenchScreen.tsx',
        keyFn: 'const splitRowKeyExtractor =',
        rowMemo: 'const SplitWorkbenchRowItem = React.memo(',
      },
      {
        file: 'src/screens/AutomationsScreen.tsx',
        keyFn: 'const automationRuleKeyExtractor =',
        rowMemo: 'const AutomationRuleRowItem = React.memo(',
      },
    ];

    for (const c of checks) {
      const src = readMobileFile(c.file);
      assert.ok(src.includes(c.keyFn), `${c.file} must hoist keyExtractor`);
      assert.ok(src.includes(c.rowMemo), `${c.file} must extract React.memo row component`);
      assert.ok(src.includes('windowSize={7}'), `${c.file} must set windowSize={7}`);
      assert.ok(src.includes('maxToRenderPerBatch={10}'), `${c.file} must set maxToRenderPerBatch={10}`);
      assert.ok(src.includes('initialNumToRender={10}'), `${c.file} must set initialNumToRender={10}`);
    }

    const autoSrc = readMobileFile('src/screens/AutomationsScreen.tsx');
    assert.ok(autoSrc.includes('const automationRunKeyExtractor ='), 'AutomationsScreen must hoist run keyExtractor');
    assert.ok(autoSrc.includes('const AutomationRunRowItem = React.memo('), 'AutomationsScreen must memoize run row');
  });

  it('replaces hardcoded rgba(255,255,255,0.92) in LunarDatePicker with theme.accentFg + 0.88 opacity', () => {
    const src = readMobileFile('src/components/LunarDatePicker.tsx');
    assert.equal(
      src.includes('rgba(255,255,255,0.92)'),
      false,
      'LunarDatePicker must not hardcode white rgba(255,255,255,0.92) on selected accent cells',
    );
    assert.ok(src.includes('if (selected) return theme.accentFg;'), 'lunarColorForKind must return theme.accentFg');
    assert.ok(
      src.includes('color: isEndpoint ? theme.accentFg : restColor'),
      'rest badge on selected endpoints must use theme.accentFg',
    );
    assert.ok(
      src.includes('opacity: isEndpoint ? 0.88 :'),
      'selected lunar/rest labels must use 0.88 opacity with theme.accentFg',
    );
  });
});
