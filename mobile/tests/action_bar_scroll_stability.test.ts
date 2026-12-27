import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import ts from 'typescript';
import { redactTerminalSecrets, segmentTerminalOutput } from '../src/utils/markdownParser.ts';
import {
  clearTaskScreen,
  getTaskScreenSnapshot,
  pushTaskScreenPacket,
  setTaskScreenFull,
  setTaskScreenIfEmpty,
  subscribeTaskScreen,
} from '../src/utils/liveStreamStore.ts';

function loadDecideFn(): (input: {
  isCollapsed: boolean;
  isUserDragging: boolean;
  isUserMomentum?: boolean;
  inAnimCooldown: boolean;
  reworkOpen: boolean;
  keyboardOpen: boolean;
  y: number;
  lastY: number;
  dragAnchorY: number;
  contentHeight: number;
  viewportHeight: number;
}) => { nextCollapsed: boolean; nextDragAnchorY: number } {
  const srcPath = resolve(process.cwd(), 'src/screens/TaskDetailScreen.tsx');
  const src = readFileSync(srcPath, 'utf8');
  const sf = ts.createSourceFile(srcPath, src, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
  let fnText = '';
  sf.forEachChild(node => {
    if (ts.isFunctionDeclaration(node) && node.name?.text === 'decidePinnedActionBarCollapse') {
      fnText = src.slice(node.pos, node.end);
    }
  });
  assert.ok(fnText, 'decidePinnedActionBarCollapse must be exported from TaskDetailScreen.tsx');
  const js = ts.transpileModule(fnText, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
  }).outputText;
  const mod = { exports: {} as Record<string, unknown> };
  // eslint-disable-next-line no-new-func
  new Function('exports', 'module', js)(mod.exports, mod);
  return mod.exports.decidePinnedActionBarCollapse as ReturnType<typeof loadDecideFn>;
}

describe('TaskDetailScreen pinned action bar scroll stability (anti-jitter)', () => {
  const decide = loadDecideFn();

  it('ignores non-user scroll events from live terminal reflow, spinner shrink, or scrollToEnd', () => {
    // Spinner shrinks terminal content by 100px while streaming (isUserDragging=false): must NOT expand/jitter!
    const shrinkRes = decide({
      isCollapsed: true,
      isUserDragging: false,
      inAnimCooldown: false,
      reworkOpen: false,
      keyboardOpen: false,
      y: 220,
      lastY: 320,
      dragAnchorY: 320,
      contentHeight: 900,
      viewportHeight: 600,
    });
    assert.equal(shrinkRes.nextCollapsed, true);

    // Programmatic scrollToEnd pushes y down while isUserDragging=false: must NOT collapse unexpectedly!
    const growRes = decide({
      isCollapsed: false,
      isUserDragging: false,
      inAnimCooldown: false,
      reworkOpen: false,
      keyboardOpen: false,
      y: 420,
      lastY: 300,
      dragAnchorY: 300,
      contentHeight: 1100,
      viewportHeight: 600,
    });
    assert.equal(growRes.nextCollapsed, false);
  });

  it('suppresses layout-height feedback oscillation during animation cooldown', () => {
    // Action bar collapses by 63px -> Android clamps ScrollView y down by -63px while finger is still down
    const res = decide({
      isCollapsed: true,
      isUserDragging: true,
      inAnimCooldown: true,
      reworkOpen: false,
      keyboardOpen: false,
      y: 137,
      lastY: 200,
      dragAnchorY: 200,
      contentHeight: 900,
      viewportHeight: 663,
    });
    assert.equal(res.nextCollapsed, true);
    assert.equal(res.nextDragAnchorY, 137);
  });

  it('refuses to collapse when scrollable overflow is too small (< 140px) to prevent short-content ping-pong', () => {
    const res = decide({
      isCollapsed: false,
      isUserDragging: true,
      inAnimCooldown: false,
      reworkOpen: false,
      keyboardOpen: false,
      y: 75,
      lastY: 60,
      dragAnchorY: 0,
      contentHeight: 680,
      viewportHeight: 600, // overflow = 80px < 140px
    });
    assert.equal(res.nextCollapsed, false);
  });

  it('collapses smoothly once on deliberate downward drag >= 40px and expands on upward drag >= 40px', () => {
    // Small 15px jittery nudge does not collapse
    const smallDown = decide({
      isCollapsed: false,
      isUserDragging: true,
      inAnimCooldown: false,
      reworkOpen: false,
      keyboardOpen: false,
      y: 65,
      lastY: 50,
      dragAnchorY: 50,
      contentHeight: 1200,
      viewportHeight: 600,
    });
    assert.equal(smallDown.nextCollapsed, false);
    assert.equal(smallDown.nextDragAnchorY, 50);

    // Deliberate 45px downward drag collapses
    const bigDown = decide({
      isCollapsed: false,
      isUserDragging: true,
      inAnimCooldown: false,
      reworkOpen: false,
      keyboardOpen: false,
      y: 95,
      lastY: 65,
      dragAnchorY: 50,
      contentHeight: 1200,
      viewportHeight: 600,
    });
    assert.equal(bigDown.nextCollapsed, true);

    // Small 15px upward wiggle stays collapsed
    const smallUp = decide({
      isCollapsed: true,
      isUserDragging: true,
      inAnimCooldown: false,
      reworkOpen: false,
      keyboardOpen: false,
      y: 185,
      lastY: 200,
      dragAnchorY: 200,
      contentHeight: 1200,
      viewportHeight: 600,
    });
    assert.equal(smallUp.nextCollapsed, true);

    // Deliberate 45px upward drag expands
    const bigUp = decide({
      isCollapsed: true,
      isUserDragging: true,
      inAnimCooldown: false,
      reworkOpen: false,
      keyboardOpen: false,
      y: 155,
      lastY: 185,
      dragAnchorY: 200,
      contentHeight: 1200,
      viewportHeight: 600,
    });
    assert.equal(bigUp.nextCollapsed, false);
  });

  it('respects reworkOpen (always expanded) and keyboardOpen (stays collapsed)', () => {
    const rw = decide({
      isCollapsed: true,
      isUserDragging: true,
      inAnimCooldown: false,
      reworkOpen: true,
      keyboardOpen: true,
      y: 300,
      lastY: 200,
      dragAnchorY: 100,
      contentHeight: 1200,
      viewportHeight: 600,
    });
    assert.equal(rw.nextCollapsed, false);

    const kb = decide({
      isCollapsed: true,
      isUserDragging: true,
      inAnimCooldown: false,
      reworkOpen: false,
      keyboardOpen: true,
      y: 0,
      lastY: 50,
      dragAnchorY: 100,
      contentHeight: 1200,
      viewportHeight: 600,
    });
    assert.equal(kb.nextCollapsed, true);
  });

  it('recovers hidden action bar when momentum fling lands at top (y <= 12) or moves up >= 40px', () => {
    // Finger lifted, momentum glides to y = 0 -> bar MUST expand so user is never stuck!
    const topGlide = decide({
      isCollapsed: true,
      isUserDragging: false,
      isUserMomentum: true,
      inAnimCooldown: false,
      reworkOpen: false,
      keyboardOpen: false,
      y: 0,
      lastY: 28,
      dragAnchorY: 240,
      contentHeight: 1200,
      viewportHeight: 600,
    });
    assert.equal(topGlide.nextCollapsed, false);

    // Upward momentum fling of 50px mid-page also reveals hidden bar
    const midUpFling = decide({
      isCollapsed: true,
      isUserDragging: false,
      isUserMomentum: true,
      inAnimCooldown: false,
      reworkOpen: false,
      keyboardOpen: false,
      y: 190,
      lastY: 215,
      dragAnchorY: 240,
      contentHeight: 1200,
      viewportHeight: 600,
    });
    assert.equal(midUpFling.nextCollapsed, false);

    // Content shrinks below viewport (overflow <= 20) while bar is collapsed -> auto-recovers
    const shrunk = decide({
      isCollapsed: true,
      isUserDragging: false,
      isUserMomentum: false,
      inAnimCooldown: false,
      reworkOpen: false,
      keyboardOpen: false,
      y: 18,
      lastY: 18,
      dragAnchorY: 18,
      contentHeight: 590,
      viewportHeight: 600,
    });
    assert.equal(shrunk.nextCollapsed, false);
  });
});

describe('Mobile live terminal segmentation & streaming dedup', () => {
  it('merges PTY-wrapped Calling MCP tool calls and strips (ctrl+o to expand) cleanly', () => {
    const sample = [
      'Calling 1 MCP tool (magpie/',
      'yunxiao__execute_pipeline_job_run) (ctrl+o to',
      'expand)',
      '⣿ 4/5 steps · Calling MCP tool... 3s',
      '└ ✓ Verify prod branch baseline and pipeline',
      '✓ Merge fix branch into release/prod',
      '✓ Deploy bffoona production pipeline',
      '✓ Verify prod rollout and publish Phase 1 Apollo',
      'Verify live prod capabilities and merge back main',
    ].join('\n');

    const segs = segmentTerminalOutput(sample, { skipCache: true });
    assert.equal(segs.length, 2, 'should produce 1 activity + 1 checklist without raw markdown leaks');
    assert.equal(segs[0].type, 'activity');
    if (segs[0].type === 'activity') {
      assert.equal(segs[0].kind, 'tool');
      assert.equal(segs[0].text, 'Calling 1 MCP tool (magpie/yunxiao__execute_pipeline_job_run)');
      assert.ok(!segs[0].text.includes('ctrl+o'), 'CLI expand hint must be stripped');
    }
    assert.equal(segs[1].type, 'checklist');
    if (segs[1].type === 'checklist') {
      assert.equal(segs[1].items.length, 5);
      assert.equal(segs[1].items.filter(x => x.state === 'done').length, 4);
      assert.equal(segs[1].items[4].state, 'active');
      assert.equal(segs[1].items[4].text, 'Verify live prod capabilities and merge back main');
    }
  });

  it('converts collapsed braille checklist header without item lines into compact tool activity', () => {
    const segs = segmentTerminalOutput('⠏ 4/5 steps · Calling MCP tool... 3s (ctrl+o to expand)', {
      skipCache: true,
    });
    assert.equal(segs.length, 1);
    assert.equal(segs[0].type, 'activity');
    if (segs[0].type === 'activity') {
      assert.equal(segs[0].text, '4/5 steps · Calling MCP tool... 3s');
    }
  });

  it('does not swallow blank-line-separated prose after collapsed checklist or normal English prose', () => {
    const sample = [
      '⠏ 4/5 steps · Calling MCP tool... 3s',
      '',
      '● Deployment succeeded.',
      'Reading the log shows everything is healthy.',
      '● Explored src/components/',
      '```ts',
      'const x = 1;',
      '```',
    ].join('\n');

    const segs = segmentTerminalOutput(sample, { skipCache: true });
    assert.equal(segs[0].type, 'activity');
    assert.equal(segs[1].type, 'markdown');
    if (segs[1].type === 'markdown') {
      assert.ok(segs[1].text.includes('Deployment succeeded.'));
      assert.ok(segs[1].text.includes('Reading the log shows everything is healthy.'));
    }
    assert.equal(segs[2].type, 'activity');
    assert.equal(segs[3].type, 'markdown');
    if (segs[3].type === 'markdown') {
      assert.ok(segs[3].text.includes('```ts'), 'code fence opener after trailing-slash activity must stay intact');
    }
  });

  it('preserves fence parity across 260-line sliding window and orphaned 32KB closers', () => {
    const prefix = ['```ts', 'const a = 1;', 'const b = 2;', '```'];
    const filler = Array.from({ length: 258 }, (_, i) => `line ${i}`);
    // Opener scrolled past 260-line window while closing ``` remains inside the window
    const segs = segmentTerminalOutput([...prefix, ...filler, '● All tests passed.'].join('\n'), {
      skipCache: true,
    });
    assert.ok(
      segs.some(s => s.type === 'markdown' && s.text.includes('All tests passed.')),
      'stray closing fence must not invert fence parity for subsequent output',
    );
    // Standalone orphaned closer from a 32KB cut
    const orphanSegs = segmentTerminalOutput('```\n❯ next prompt\n● Updated the parser and all 42 tests pass.', {
      skipCache: true,
    });
    assert.equal(orphanSegs[0].type, 'prompt');
    assert.equal(orphanSegs[1].type, 'markdown');
    if (orphanSegs[1].type === 'markdown') {
      assert.ok(orphanSegs[1].text.includes('Updated the parser'));
    }
  });

  it('keeps indented prose outside diffs and handles .md diff context fences + Claude Code tools + wrapped checklists', () => {
    const diffSample = [
      'diff --git a/README.md b/README.md',
      '@@ -10,4 +10,4 @@',
      '-old()',
      '+new()',
      ' ```',
      '  ',
      '  ● Updated the parser and all 42 tests pass.',
      '  ❯ deploy',
    ].join('\n');
    const diffSegs = segmentTerminalOutput(diffSample, { skipCache: true });
    assert.equal(diffSegs[0].type, 'diff');
    assert.equal(diffSegs[1].type, 'markdown');
    assert.equal(diffSegs[2].type, 'prompt');

    const claudeSample = [
      '● Bash(npm test)',
      '  └ API_KEY=sk-secret-value-123456',
      '✻ Cogitating… (esc to interrupt · 8s)',
      '⠋ 正在分析依赖…',
      '═══ Phase 1: Migration ═══',
      '1/3 steps · Working',
      '└ ✓ Inspect markdownParser.ts for',
      '  streaming edge cases',
      '│ ⠋ Run tests',
      '│ ○ Verify',
    ].join('\n');
    const claudeSegs = segmentTerminalOutput(claudeSample, { skipCache: true });
    assert.equal(claudeSegs[0].type, 'activity');
    if (claudeSegs[0].type === 'activity') {
      assert.ok(claudeSegs[0].text.includes('Bash(npm test)'));
      assert.ok(claudeSegs[0].text.includes('API_KEY=***'), 'sub-tree secrets must be redacted');
      assert.ok(!claudeSegs[0].text.includes('sk-secret-value-123456'));
    }
    assert.equal(claudeSegs[1].type, 'activity');
    assert.equal(claudeSegs[2].type, 'activity');
    assert.equal(claudeSegs[3].type, 'markdown');
    if (claudeSegs[3].type === 'markdown') {
      assert.ok(claudeSegs[3].text.includes('Phase 1: Migration'));
    }
    assert.equal(claudeSegs[4].type, 'checklist');
    if (claudeSegs[4].type === 'checklist') {
      assert.equal(claudeSegs[4].items.length, 3, 'wrapped checklist line must append to item 1 instead of creating fake item');
      assert.equal(claudeSegs[4].items[0].text, 'Inspect markdownParser.ts for streaming edge cases');
      assert.equal(claudeSegs[4].items[1].state, 'active');
      assert.equal(claudeSegs[4].items[1].text, 'Run tests');
    }
    assert.equal(redactTerminalSecrets('TOKEN=abcdef123456'), 'TOKEN=***');
  });

  it('joins wrapped collapsed checklist header cleanly without leaking continuation lines', () => {
    const wrapped = [
      '4/5 steps · Calling 1 MCP tool (magpie/',
      'yunxiao__get) (ctrl+o to',
      'expand)',
    ].join('\n');
    const segs = segmentTerminalOutput(wrapped, { skipCache: true });
    assert.equal(segs.length, 1);
    assert.equal(segs[0].type, 'activity');
    if (segs[0].type === 'activity') {
      assert.equal(segs[0].text, '4/5 steps · Calling 1 MCP tool (magpie/yunxiao__get)');
    }
  });

  it('keeps unified diff blank context lines, no-newline markers, and rename headers intact', () => {
    const unified = [
      'diff --git a/old.ts b/new.ts',
      'similarity index 95%',
      'rename from old.ts',
      'rename to new.ts',
      '--- a/old.ts',
      '+++ b/new.ts',
      '@@ -1,4 +1,6 @@',
      ' function a() {',
      '   return 1;',
      ' }',
      ' ',
      '-const b = 2;',
      '\\ No newline at end of file',
      '+const b = 3;',
    ].join('\n');
    const segs = segmentTerminalOutput(unified, { skipCache: true });
    assert.equal(segs.length, 1, 'entire rename/blank-context/no-newline diff must remain 1 diff segment');
    assert.equal(segs[0].type, 'diff');
    if (segs[0].type === 'diff') {
      assert.ok(segs[0].text.includes('+const b = 3;'));
    }
  });

  it('stops checklists before tool calls/spinners/prose, handles lowercase MCP tools, and avoids swallowing prose after trailing / or ...', () => {
    const sample = [
      '⋮ 1/2 steps · Fixing parser',
      '└ ✓ Read markdownParser.ts',
      '○ Update diff continuation',
      '● magpie - memory_search (MCP)(query: "foo")',
      '  └ API_KEY=sk-secret-value-999999',
      '✻ Cogitating… (esc to interrupt · 8s)',
      '● Updated `markdownParser.ts` and `MarkdownView.tsx` to fix the cache.',
      '● Explored src/components/',
      'Found 3 files that handle rendering.',
      '⠏ 4/5 steps · Calling MCP tool...',
      'Deployment completed successfully.',
    ].join('\n');
    const segs = segmentTerminalOutput(sample, { skipCache: true });
    assert.equal(segs[0].type, 'checklist');
    if (segs[0].type === 'checklist') {
      assert.equal(segs[0].items.length, 2);
    }
    assert.equal(segs[1].type, 'activity');
    if (segs[1].type === 'activity') {
      assert.ok(segs[1].text.includes('magpie - memory_search (MCP)'));
      assert.ok(segs[1].text.includes('API_KEY=***'));
      assert.ok(!segs[1].text.includes('sk-secret-value-999999'));
    }
    assert.equal(segs[2].type, 'activity');
    assert.equal(segs[3].type, 'markdown');
    if (segs[3].type === 'markdown') {
      assert.ok(segs[3].text.includes('Updated `markdownParser.ts`'));
    }
    assert.equal(segs[4].type, 'activity');
    if (segs[4].type === 'activity') {
      assert.equal(segs[4].text, 'Explored src/components/');
    }
    assert.equal(segs[5].type, 'markdown');
    if (segs[5].type === 'markdown') {
      assert.equal(segs[5].text, 'Found 3 files that handle rendering.');
    }
    assert.equal(segs[6].type, 'activity');
    assert.equal(segs[7].type, 'markdown');
    if (segs[7].type === 'markdown') {
      assert.equal(segs[7].text, 'Deployment completed successfully.');
    }
  });

  it('setTaskScreenIfEmpty ignores stale snapshot belonging to a different taskId and flushes first real content immediately', () => {
    clearTaskScreen();
    try {
      setTaskScreenFull('task-A', 'old screen A', 1000);
      // Task B receives a dockOnly packet before full screen arrives -> screenBufferTaskId becomes task-B,
      // while screenSnapshot still holds task-A's text.
      pushTaskScreenPacket('task-B', { dockOnly: true, dockScreen: 'dock' }, { now: 2000 });
      setTaskScreenIfEmpty('task-B', 'real screen B', 3000);
      assert.equal(getTaskScreenSnapshot().taskId, 'task-B');
      assert.equal(getTaskScreenSnapshot().text, 'real screen B');

      // Empty setTaskScreenFull followed immediately (<300ms) by first real WS screen packet flushes immediately
      setTaskScreenFull('task-C', '', 4000);
      pushTaskScreenPacket('task-C', { screen: 'first live line' }, { now: 4050, throttleMs: 300 });
      assert.equal(getTaskScreenSnapshot().taskId, 'task-C');
      assert.equal(getTaskScreenSnapshot().text, 'first live line');
    } finally {
      clearTaskScreen();
    }
  });

  it('keeps >260-line diffs intact across window, does not swallow post-diff lists/HRs, and handles divider/prose/spinner/redaction checklist boundaries', () => {
    // 1) >260-line diff spanning startIdx (with .md fence inside window)
    const bigDiff = [
      'diff --git a/README.md b/README.md',
      '@@ -1,280 +1,280 @@',
      ...Array.from({ length: 50 }, (_, i) => ` ctx ${i}`),
      ' ```ts',
      '+const added = 1;',
      ...Array.from({ length: 240 }, (_, i) => ` tail ${i}`),
    ].join('\n');
    const bigDiffSegs = segmentTerminalOutput(bigDiff, { skipCache: true });
    assert.equal(bigDiffSegs.length, 1);
    assert.equal(bigDiffSegs[0].type, 'diff');

    // 2) Post-diff blank line followed by Markdown bullets & HR stays outside diff
    const postDiff = [
      'diff --git a/src/foo.ts b/src/foo.ts',
      '@@ -1,2 +1,2 @@',
      '-const a = 1;',
      '+const a = 2;',
      '',
      '- Updated `a` from 1 to 2',
      '- Verified unit tests pass',
    ].join('\n');
    const postDiffSegs = segmentTerminalOutput(postDiff, { skipCache: true });
    assert.equal(postDiffSegs.length, 2);
    assert.equal(postDiffSegs[0].type, 'diff');
    assert.equal(postDiffSegs[1].type, 'markdown');

    // 3) Checklist stops at dividers, does not swallow collapsed-checklist `● ` prose or spinner activities, and redacts secrets
    const chkBoundary = [
      '⋮ 1/2 steps · Ran (API_KEY=sk-1234567890)',
      '└ ✓ Verify TOKEN=abcdef123456',
      '────────────────────────',
      'All critical checks finished cleanly.',
      '⋮ 3/5 steps · Checking files (3s)',
      '● I checked the repository and found two issues:',
      'The config loader skips default values.',
      '⋮ 2/5 steps · Investigating bug',
      '⠋ Calling 1 MCP tool (magpie/',
      'yunxiao__get_work_item)',
      '● Searched for 2 patterns, read 3 files (ctrl+o to expand)',
      '● Reading src/utils/markdownParser.ts',
    ].join('\n');
    const cbSegs = segmentTerminalOutput(chkBoundary, { skipCache: true });
    assert.equal(cbSegs[0].type, 'checklist');
    if (cbSegs[0].type === 'checklist') {
      assert.equal(cbSegs[0].items.length, 1);
      assert.ok(!cbSegs[0].title.includes('sk-1234567890'));
      assert.ok(!cbSegs[0].items[0].text.includes('abcdef123456'));
    }
    assert.equal(cbSegs[1].type, 'markdown');
    assert.equal(cbSegs[2].type, 'activity');
    assert.equal(cbSegs[3].type, 'markdown');
    assert.equal(cbSegs[4].type, 'activity');
    assert.equal(cbSegs[5].type, 'activity');
    if (cbSegs[5].type === 'activity') {
      assert.equal(cbSegs[5].text, 'Calling 1 MCP tool (magpie/yunxiao__get_work_item)');
    }
    assert.equal(cbSegs[6].type, 'activity');
    if (cbSegs[6].type === 'activity') {
      assert.ok(!cbSegs[6].text.includes('ctrl+o'));
    }
    assert.equal(cbSegs[7].type, 'activity');
  });

  it('skips redundant subscriber emission when flushed terminal text is identical', () => {
    clearTaskScreen();
    let count = 0;
    const unsub = subscribeTaskScreen(() => {
      count++;
    });
    try {
      pushTaskScreenPacket('tsk_dedup', { screen: 'hello world' }, { now: 1000, throttleMs: 0 });
      assert.equal(count, 1);
      pushTaskScreenPacket('tsk_dedup', { screen: 'hello world' }, { now: 2000, throttleMs: 0 });
      assert.equal(count, 1, 'identical screen text should not re-emit to subscribers');
      pushTaskScreenPacket('tsk_dedup', { screen: 'hello world 2' }, { now: 3000, throttleMs: 0 });
      assert.equal(count, 2, 'changed screen text must emit');
    } finally {
      unsub();
      clearTaskScreen();
    }
  });

  it('segments Codex/AGY prompts, Codex spinners, and bullet tool calls consistently with Claude Code', () => {
    const sample = [
      '> 检查 Codex 与 Antigravity 渲染一致性',
      '• Working (12s • esc to interrupt)',
      '• Ran git status',
      '  └ M ui/app.js',
      '• 这是一条正常的中文要点说明，不是工具调用。',
      '▸ Thought for 3s',
    ].join('\n');
    const segs = segmentTerminalOutput(sample, { skipCache: true });
    assert.equal(segs[0].type, 'prompt');
    assert.equal(segs[1].type, 'activity');
    assert.equal(segs[2].type, 'activity');
    if (segs[2].type === 'activity') {
      assert.ok(segs[2].text.includes('Ran git status'));
      assert.ok(segs[2].text.includes('M ui/app.js'));
    }
    assert.equal(segs[3].type, 'markdown', 'normal Chinese bullet prose must stay markdown');
    assert.equal(segs[4].type, 'activity');
    if (segs[4].type === 'activity') {
      assert.equal(segs[4].kind, 'thought');
    }
  });

  it('decodes expandable OSC tool details, handles zero-space Codex prompt, and runs cross-turn sanitizer on mobile', () => {
    const b64 = Buffer.from(JSON.stringify([
      { n: 'Read', t: 'ui/app.js' },
      { n: 'Bash', t: 'go test ./internal/agents/...' },
    ])).toString('base64url');
    const sample = [
      '> 任务：《实测跨回合清洗与工具展开》',
      `● Called 2 tool(s) (Read, Bash)\x1b]777;sh-tools:${b64}\x07`,
      '> [Image: original 2000x1000, displayed at 1000x500. Multiply coordinates by 2 to map to original image.]',
      '> Base directory for this skill: C:\\Users\\Admin\\.claude\\skills\\ego-browser',
      '  # ego-browser',
      '  Before any browser task, run:',
      '❯\u00a0任务：《实测跨回合清洗与工具展开》',
      '  Thought for 12s, read 2 files',
      '● Write(round-01.mjs)',
      '  ⎿ Wrote 6 lines',
      '已完成分析，详细结论如下：',
      '│ 引用结论：移动端与桌面端渲染保持一致。',
      '  ▎ 引用结论：移动端与桌面端渲染保持一致。',
      '›无空格Codex首帧提问',
    ].join('\n');
    const segs = segmentTerminalOutput(sample, { skipCache: true });
    assert.equal(segs[0].type, 'prompt');
    assert.equal(segs[1].type, 'activity');
    if (segs[1].type === 'activity') {
      assert.equal(segs[1].text, 'Called 2 tool(s) (Read, Bash)');
      assert.equal(segs[1].details?.length, 2);
      assert.equal(segs[1].details?.[0].name, 'Read');
      assert.equal(segs[1].details?.[0].target, 'ui/app.js');
    }
    const allText = segs.map(s => ('text' in s ? s.text : '')).join('\n');
    assert.ok(!allText.includes('Base directory for this skill'), 'injected skill block must be stripped on mobile');
    assert.ok(!allText.includes('Write(round-01.mjs)'), 'redundant PTY tool block must be stripped on mobile');
    assert.equal((allText.match(/实测跨回合清洗与工具展开/g) || []).length, 1, 'duplicate prompt must be collapsed');
    assert.equal((allText.match(/引用结论：移动端与桌面端渲染保持一致/g) || []).length, 1, 'duplicate ▎ blockquote must be collapsed');
    const lastSeg = segs[segs.length - 1];
    assert.equal(lastSeg.type, 'prompt', 'zero-space Codex › prompt must render as prompt');
    if (lastSeg.type === 'prompt') {
      assert.equal(lastSeg.text, '无空格Codex首帧提问');
    }
  });
});
