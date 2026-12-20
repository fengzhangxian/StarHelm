import test from 'node:test';
import assert from 'node:assert/strict';
import {
  cleanMarkdownImageTarget,
  computeTableColumnWidths,
  normalizeFlattenedMarkdown,
  parseInlineTokens,
  parseMarkdownBlocks,
  segmentTerminalOutput,
  stripMarkdownPreview,
} from '../src/utils/markdownParser.ts';
import {
  getParentDir,
  isBareImageUrl,
  isLikelyLocalFilePath,
  parseLocalFileRef,
  resolveRelativeToBaseDir,
} from '../src/utils/fileRef.ts';
import {
  buildAgentConversationGroups,
  formatDueBadge,
  localizeStepKind,
  sanitizeStepTitle,
  sortTasksByUpdatedDesc,
} from '../src/utils/agentSteps.ts';
import {
  ALL_THEME_IDS,
  DARK_THEME_LIST,
  LIGHT_THEME_LIST,
  THEMES,
  isValidThemePreference,
  resolveTheme,
} from '../src/theme.ts';
import {
  buildDefaultYunxiaoSubtaskDesc,
  computeSplitFooterStats,
  detectSplitDepCycles,
  getEffectiveYunxiaoSubtaskDesc,
  getSplitModelsForStation,
  normalizeApplySplitItems,
} from '../src/utils/splitHelpers.ts';

test('normalizeFlattenedMarkdown expands single-line summary markdown', () => {
  const flat = '### 交付总结  已完成优化 - **移动端渲染** - `service.go` 预览接口 --- ### 验证 全部通过';
  const norm = normalizeFlattenedMarkdown(flat);
  assert.ok(norm.includes('\n'), 'expected newlines to be inserted');
  const blocks = parseMarkdownBlocks(flat);
  assert.ok(blocks.some(b => b.type === 'heading' && b.level === 3), 'expected heading block');
  assert.ok(blocks.some(b => b.type === 'list'), 'expected bullet list block');
  assert.ok(blocks.some(b => b.type === 'hr'), 'expected horizontal rule block');
});

test('parseInlineTokens supports nested bold + inline code + links + file/HTML pills + images', () => {
  const toks = parseInlineTokens(
    '已完成 **修改 `internal/app/service.go:120` 并生成 [验收报告](file:///D:/mywork/report.html)**，截图见 ![预览图](D:\\mywork\\shot.png)',
  );
  const bold = toks.find(t => t.type === 'bold');
  assert.ok(bold && bold.type === 'bold', 'expected bold token');
  const hasFileInBold = bold.children.some(c => c.type === 'file' && c.path === 'internal/app/service.go');
  const hasHtmlInBold = bold.children.some(c => c.type === 'file' && c.isHtml && c.path.endsWith('report.html'));
  assert.ok(hasFileInBold, 'expected clickable file pill nested inside bold');
  assert.ok(hasHtmlInBold, 'expected clickable HTML pill nested inside bold');

  const img = toks.find(t => t.type === 'image');
  assert.ok(img && img.type === 'image' && img.target.endsWith('shot.png'), 'expected inline image token');
});

test('parseInlineTokens handles __bold__ word-boundary safely and DingTalk media tokens', () => {
  const toks = parseInlineTokens('__重要__：保留 __init__.py，看图 [图片消息](mediaId=@lQLPJx123) 和 [design.html](fileId=fid999)');
  assert.ok(toks.some(t => t.type === 'bold'), 'expected __重要__ to parse as bold');
  assert.ok(
    toks.some(t => t.type === 'image' && t.target === 'dingtalk-media://@lQLPJx123'),
    'expected DingTalk image mediaId token',
  );
  assert.ok(
    toks.some(t => t.type === 'file' && t.isHtml && t.path === 'dingtalk-file://fileId:fid999'),
    'expected DingTalk HTML fileId token',
  );
});

test('parseInlineTokens converts bare local image & HTML paths to visual image / HTML pill', () => {
  const toks = parseInlineTokens('打开 D:\\mywork\\preview.html 查看，截图在 C:/tmp/ui_check.png');
  assert.ok(
    toks.some(t => t.type === 'file' && t.isHtml && t.path === 'D:\\mywork\\preview.html'),
    'expected bare Windows HTML path as clickable HTML file pill',
  );
  assert.ok(
    toks.some(t => t.type === 'image' && t.target === 'C:/tmp/ui_check.png'),
    'expected bare local PNG path as inline image token',
  );
});

test('parseMarkdownBlocks parses h5/h6, tables immediately after paragraph, escaped pipes, nested lists, and standalone images', () => {
  const md = [
    '说明文本',
    '| 模块 | 结果 | 详情 |',
    '| --- | --- | --- |',
    '| **预览** | `OK` | 支持 `a \\| b` |',
    '',
    '##### 细项',
    '1. 第一步',
    '   - [x] 子项已完成',
    '   - [ ] 子项待做',
    '',
    'D:\\mywork\\final.png',
  ].join('\n');

  const blocks = parseMarkdownBlocks(md);
  const table = blocks.find(b => b.type === 'table');
  assert.ok(table && table.type === 'table', 'expected table even without blank line before it');
  assert.equal(table.rows[0][2], '支持 `a | b`');

  const h5 = blocks.find(b => b.type === 'heading' && b.level === 5);
  assert.ok(h5, 'expected h5 heading');

  const list = blocks.find(b => b.type === 'list');
  assert.ok(list && list.type === 'list' && list.items[0].sub?.length === 2, 'expected nested checklist sub-items');

  const img = blocks.find(b => b.type === 'image');
  assert.ok(img && img.type === 'image' && img.target === 'D:\\mywork\\final.png', 'expected standalone image block');
});

test('segmentTerminalOutput separates prompts, tool activities, diffs, and renders assistant markdown', () => {
  const term = [
    '❯ 请修复移动端 md 渲染',
    '● Thought for 5.2s',
    '● Ran (npm run typecheck)',
    '  └ exit code 0',
    '────────────────────────',
    '● ### 修复总结',
    '',
    '- 已修复 **表格** 与 `MarkdownView.tsx` 渲染',
    '- 报告见 D:\\mywork\\report.html',
    '',
    'diff --git a/a.ts b/a.ts',
    '+const ok = true;',
    '-const ok = false;',
  ].join('\n');

  const segs = segmentTerminalOutput(term);
  assert.ok(segs.some(s => s.type === 'prompt' && s.text.includes('修复移动端')), 'expected prompt segment');
  assert.ok(segs.some(s => s.type === 'activity' && s.kind === 'thought'), 'expected thought activity');
  assert.ok(segs.some(s => s.type === 'activity' && s.kind === 'tool' && s.text.includes('exit code 0')), 'expected tool activity');
  const mdSeg = segs.find(s => s.type === 'markdown');
  assert.ok(mdSeg && mdSeg.type === 'markdown' && mdSeg.text.includes('### 修复总结'), 'expected markdown segment with stripped bullet');
  assert.ok(segs.some(s => s.type === 'diff' && s.text.includes('+const ok = true;')), 'expected diff segment');
});

test('stripMarkdownPreview removes tables, images, html tags, and emphasis cleanly', () => {
  const clean = stripMarkdownPreview(
    '### 标题\n**加粗** __重点__ *斜体* <br/> ![图](a.png) | A | B |\n|---|---|\n| 1 | 2 |',
  );
  assert.ok(!clean.includes('###') && !clean.includes('**') && !clean.includes('<br') && !clean.includes('---'));
  assert.ok(clean.includes('加粗') && clean.includes('重点') && clean.includes('[图片:图]'));
});

test('fileRef detects local HTML/image/code paths accurately', () => {
  assert.equal(isLikelyLocalFilePath('D:\\mywork\\demo.html'), true);
  assert.equal(isLikelyLocalFilePath('file:///D:/mywork/shot.png'), true);
  assert.equal(isLikelyLocalFilePath('internal/app/service.go:120-135'), true);
  assert.equal(isLikelyLocalFilePath('https://example.com/a.html'), false);
  const parsed = parseLocalFileRef('file:///D:/mywork/demo.html#L10-L20');
  assert.equal(parsed.filePart, 'D:/mywork/demo.html');
  assert.equal(parsed.linePart, '10-20');
  assert.equal(parsed.isHtml, true);
});

test('HTML img tags, image links, Chinese paths, and DingTalk anchor stripping work cleanly', () => {
  const md = [
    '原话内容',
    '<img src="https://devops.aliyun.com/projex/api/workitem/file/url?fileIdentifier=abc123" alt="测试截图.png" />',
    '附件见 [效果图.png](https://devops.aliyun.com/projex/api/workitem/file/url?fileIdentifier=def456) 和 docs/效果对比.png',
    'dingtalk:cidCuzZWSJ46vd43TUatCg5kg==:msgWRBCnHaC1Su67w8+9Ftcsg==',
  ].join('\n');

  const blocks = parseMarkdownBlocks(md);
  assert.ok(
    blocks.some(b => b.type === 'image' && b.target.includes('fileIdentifier=abc123')),
    'expected standalone HTML <img> to parse as image block',
  );
  assert.ok(
    !blocks.some(b => b.type === 'paragraph' && b.text.includes('dingtalk:cidCuz')),
    'expected internal dingtalk:cid:msg anchor line to be hidden',
  );
  const para = blocks.find(b => b.type === 'paragraph' && b.text.includes('效果图'));
  assert.ok(para && para.type === 'paragraph');
  const toks = parseInlineTokens(para.text);
  assert.ok(
    toks.some(t => t.type === 'image' && t.target.includes('fileIdentifier=def456')),
    'expected [效果图.png](yunxiao-url) to parse as inline image',
  );
  assert.ok(
    toks.some(t => t.type === 'image' && t.target === 'docs/效果对比.png'),
    'expected Chinese relative image path to parse as inline image',
  );
});

test('agentSteps sanitizes debug noise, localizes SYSTEM, and groups consecutive process steps', () => {
  assert.equal(localizeStepKind('SYSTEM'), '系统');
  const cleanedInit = sanitizeStepTitle('Init workspace (D:/赢他科技) · 模型=gemini-4-neon-high · 推理=high · 模式=autonomous_local');
  assert.ok(!cleanedInit.includes('autonomous_local') && cleanedInit.includes('初始化工作区'));
  const cleanedOrca = sanitizeStepTitle('Orca 桌面端已打开可见会话 (工作区：赢他科技 · 引擎：antigravity · 终端：term_f260a14b-5b13-416e-8e2c-f3eb42169663)，可随时切到 Orca 继续对话');
  assert.ok(!cleanedOrca.includes('term_f260a14b'));
  assert.equal(sanitizeStepTitle('● Explored 11 files'), 'Explored 11 files');

  const groups = buildAgentConversationGroups([
    { kind: 'user', title: '派发补充说明：请输出方案', ts: '01:19:14' },
    { kind: 'tool', title: 'Init workspace (D:/赢他科技)', ts: '01:19:14' },
    { kind: 'tool', title: 'Orca · 检查桌面端运行状态', ts: '01:19:14' },
    { kind: 'system', title: 'Orca 桌面端已打开可见会话 (工作区：赢他科技)', ts: '01:19:20' },
    { kind: 'tool', title: '● Explored 11 files', ts: '01:19:31' },
    { kind: 'progress', title: '已从生产夜莺拉取监控数据。\n\n---\n\n### 一、近 7 天流量\n\n| 指标 | 值 |\n| --- | --- |\n| QPS | 0.035 |', ts: '22:37:28' },
  ]);
  assert.equal(groups.length, 3);
  assert.equal(groups[0].type, 'user');
  assert.equal(groups[0].step.title, '请输出方案');
  assert.equal(groups[1].type, 'process_group');
  if (groups[1].type === 'process_group') {
    assert.equal(groups[1].steps.length, 4);
  }
  assert.equal(groups[2].type, 'assistant');
});

test('formatDueBadge and sortTasksByUpdatedDesc handle deadlines and desc ordering accurately', () => {
  const now = new Date(2026, 11, 12, 10, 0, 0).getTime(); // 2026-12-12 10:00
  const overdue = formatDueBadge('2026-12-11 18:00', false, now);
  assert.ok(overdue && overdue.tone === 'err' && overdue.label.includes('已逾期'));

  const today = formatDueBadge('今日', false, now);
  assert.ok(today && today.tone === 'warn' && today.label.includes('今日'));

  const upcoming = formatDueBadge('12-15 18:00', false, now);
  assert.ok(upcoming && upcoming.tone === 'muted' && upcoming.label.includes('12-15 18:00'));

  const sorted = sortTasksByUpdatedDesc([
    { id: 'old', updatedAt: '2026-12-10T08:00:00Z' },
    { id: 'newest', updatedAt: '2026-12-12T10:00:00Z' },
    { id: 'mid', updatedAt: '2026-12-11T12:00:00Z' },
  ]);
  assert.deepEqual(
    sorted.map(x => x.id),
    ['newest', 'mid', 'old'],
  );
});

test('bare Yunxiao workitem and DingTalk Alidocs links remain clickable links, NOT broken images', () => {
  const yxPage = 'https://devops.aliyun.com/projex/project/d244baeeb30ef4d046336def7a/req/4e4d7a6b8eed5a6a0b';
  const alidoc = 'https://alidocs.dingtalk.com/i/nodes/1OQX0akWmX1PvYpXCN90EvOZ8GlDd3mE';
  const yxImg = 'https://devops.aliyun.com/projex/api/workitem/file/url?fileIdentifier=1cd0bbb9427ae8096703df1e19';

  assert.equal(isBareImageUrl(yxPage), false);
  assert.equal(isBareImageUrl(alidoc), false);
  assert.equal(isBareImageUrl(yxImg), true);

  const toks = parseInlineTokens(`见需求 ${yxPage} 和文档 ${alidoc}，截图 ${yxImg}`);
  assert.ok(toks.some(t => t.type === 'link' && t.href === yxPage), 'expected Yunxiao req URL to be link');
  assert.ok(toks.some(t => t.type === 'link' && t.href === alidoc), 'expected Alidocs URL to be link');
  assert.ok(toks.some(t => t.type === 'image' && t.target === yxImg), 'expected Yunxiao fileIdentifier URL to be image');
});

test('deep theme system resolves all 24 themes + legacy prefs with complete Mermaid & code tokens', () => {
  assert.equal(ALL_THEME_IDS.length, 24);
  assert.equal(DARK_THEME_LIST.length, 13);
  assert.equal(LIGHT_THEME_LIST.length, 11);

  for (const id of ALL_THEME_IDS) {
    assert.equal(isValidThemePreference(id), true, `expected ${id} to be valid`);
    const t = resolveTheme(id, 'dark');
    assert.equal(t.id, id);
    assert.equal(t.bgGradient.length, 3);
    assert.ok(t.codeBlockBg && t.codeBlockText, `${id} missing codeBlock tokens`);
    assert.ok(t.termBg && t.termRawBg && t.termText && t.diffBg, `${id} missing terminal/diff tokens`);
    assert.ok(t.railBg && t.backdropOverlay && t.accentBorder && t.errBorder, `${id} missing surface tokens`);
    assert.ok(
      t.mermaid.bg && t.mermaid.fg && t.mermaid.nodeBg && t.mermaid.nodeBorder && t.mermaid.lineColor,
      `${id} missing mermaid tokens`,
    );
  }

  assert.equal(resolveTheme('system', 'dark').id, 'obsidian');
  assert.equal(resolveTheme('system', 'light').id, 'frost_glass');
  assert.equal(resolveTheme('dark', 'light').id, 'obsidian');
  assert.equal(resolveTheme('light', 'dark').id, 'frost_glass');
  assert.equal(isValidThemePreference('invalid_theme'), false);
  assert.equal(Object.keys(THEMES).length, 24);
});

test('AI split helpers match desktop Yunxiao description, cycle detection, and apply normalization', () => {
  const parent = {
    source: 'yunxiao',
    title: 'OONA 推荐流支持灰度开关',
    srcLbl: '云效 · WTFP-1520',
    sourceUrl: 'https://devops.aliyun.com/projex/req/1520',
  };
  const item = {
    title: '后端增加灰度配置',
    description: '在 Apollo 增加开关并在 recommendFeed 读取',
    acceptance: '开关关闭时走默认推荐链路',
    yunxiaoDescription: '',
    dependsOnIndex: -1,
    role: 'backend_self',
    ownerScope: 'self',
    createYunxiao: true,
    createLocalTask: true,
    workitemCategory: 'Task',
  };
  const defDesc = buildDefaultYunxiaoSubtaskDesc(parent, item);
  assert.ok(defDesc.includes('[WTFP-1520 · OONA 推荐流支持灰度开关](https://devops.aliyun.com/projex/req/1520)'));
  assert.ok(defDesc.includes('### 任务要求\n\n在 Apollo 增加开关并在 recommendFeed 读取'));
  assert.ok(defDesc.includes('### 验收标准\n\n1. 开关关闭时走默认推荐链路'));
  assert.equal(getEffectiveYunxiaoSubtaskDesc(parent, item), defDesc);
  assert.equal(
    getEffectiveYunxiaoSubtaskDesc(parent, { ...item, yunxiaoDescription: '自定义云效正文' }),
    '自定义云效正文',
  );

  // Cycle detection: 0 -> 1 -> 0
  const cycles = detectSplitDepCycles([{ dependsOnIndex: 1 }, { dependsOnIndex: 0 }, { dependsOnIndex: -1 }]);
  assert.equal(cycles.has(0), true);
  assert.equal(cycles.has(1), true);
  assert.equal(cycles.has(2), false);

  // Footer stats & apply normalization (drops blank title at index 0 and remaps dep 2 -> 1)
  const items = [
    { ...item, title: '   ', dependsOnIndex: -1 },
    { ...item, title: '后端改造', dependsOnIndex: -1 },
    { ...item, title: 'APP 联调', role: 'app', ownerScope: 'other', assigneeId: '', createLocalTask: false, dependsOnIndex: 1 },
  ];
  const stats = computeSplitFooterStats(items, true);
  assert.equal(stats.validCount, 2);
  assert.equal(stats.yxPlanCount, 2);
  assert.equal(stats.localPlanCount, 1);
  assert.equal(stats.unassignedOtherCount, 1);

  const normalized = normalizeApplySplitItems(items, {
    taskId: 't1',
    items: [],
    defaultTaskTypeId: 'type_task_1',
    workitemTypes: [{ id: 'type_task_1', name: '任务', category: 'Task' }],
  });
  assert.equal(normalized.length, 2);
  assert.equal(normalized[1].dependsOnIndex, 0);
  assert.equal(normalized[0].workitemTypeId, 'type_task_1');

  // Host station model resolution prefers direct station models
  const models = getSplitModelsForStation(
    [
      { id: 'agy', name: 'Antigravity', ready: true, availableModels: ['gemini-4-neon-high', 'gemini-4-neon'] },
      { id: 'orca', name: 'Orca', ready: true, subAgents: [{ id: 'antigravity', name: 'Antigravity', driver: 'antigravity', availableModels: ['old-model'] }] },
    ],
    'orca',
    'antigravity',
  );
  assert.equal(models[0], 'gemini-4-neon-high');
});

test('segmentTerminalOutput strips CLI quota/model footers and parses native step checklists', () => {
  const sample = [
    '● Called 29 tool(s) (call_mcp_tool×18, run_command×2)',
    '● Thought for 2m 7s (Target databases confirmed)',
    "● Ran ($env:APOLLO_UAT_TOKEN='4b4c030fb3c54b1cd1ef9b2fccaa8408'; python -c 'ok') failed",
    '… 15 more actions (4 reads, 1 edit, 1 command, 9 tools) …',
    '● Explored 1 file (output.txt) (ctrl+o to expand)',
    '⋮ 0/5 steps · Identified four target tables containing virtual columns. 19s',
    '└ ● Create and copy test databases',
    '○ Grant permissions and verify row counts',
    '✓ Switch Apollo configs for bffoona',
    '╭──────────────────────────────────────────╮',
    '❯ ',
    '╰──────────────────────────────────────────╯',
    '召 🤖 Gemini 4 Neon (High) 囱',
    '召 💾 · · · · · · · · · · 440.5K/1.0M (42.0%) >200k 囱',
    '召 ⏳ · · · ● · · · · · · 93.4% 剩余 | 🔄 重置: 3h 38m 囱',
    '召 📅 · · · · · · · · · ● 31.1% 剩余 | 🔄 重置: 20h 42m 囱',
  ].join('\n');

  const segs = segmentTerminalOutput(sample);
  const allText = JSON.stringify(segs);
  assert.ok(!allText.includes('Gemini 4 Neon'), 'should strip model status footer');
  assert.ok(!allText.includes('440.5K/1.0M'), 'should strip context quota footer');
  assert.ok(!allText.includes('93.4% 剩余'), 'should strip rate-limit footer');
  assert.ok(!allText.includes('ctrl+o to expand'), 'should strip CLI keybinding hint');
  assert.ok(!allText.includes('4b4c030fb3c54b1cd1ef'), 'should redact secret token values in reading view');
  assert.ok(allText.includes('APOLLO_UAT_TOKEN'), 'should keep env variable name while masking value');
  assert.ok(!segs.some(s => s.type === 'prompt'), 'should not emit empty prompt box');

  const chk = segs.find(s => s.type === 'checklist');
  assert.ok(chk && chk.type === 'checklist', 'expected parsed checklist segment');
  assert.equal(chk.items.length, 3);
  assert.equal(chk.items[0].state, 'active');
  assert.equal(chk.items[1].state, 'pending');
  assert.equal(chk.items[2].state, 'done');
});

test('markdown images inside .md files resolve relative baseDir, titles, URL-encoded Chinese, and Obsidian wiki links', () => {
  assert.equal(cleanMarkdownImageTarget('./images/arch.png "架构图"'), './images/arch.png');
  assert.equal(cleanMarkdownImageTarget("<./images/my shot.png>"), './images/my shot.png');
  assert.equal(getParentDir('D:\\赢他科技\\文档\\设计\\foo.md'), 'D:\\赢他科技\\文档\\设计');
  assert.equal(
    resolveRelativeToBaseDir('./images/%E6%88%AA%E5%9B%BE%201.png', 'D:\\赢他科技\\文档\\设计'),
    'D:\\赢他科技\\文档\\设计\\images\\截图 1.png',
  );
  assert.equal(
    resolveRelativeToBaseDir('../shots/after.png', 'D:\\赢他科技\\文档\\设计'),
    'D:\\赢他科技\\文档\\shots\\after.png',
  );

  const md = [
    '![首页](./images/home.png "首页截图")',
    '![[assets/flow.svg|600]]',
    '![[diagram.png|流程图]]',
    '<img src=shots/unquoted.png alt="未加引号" />',
    '表格对比：![[inline_shot.png]] 和 ![内联](./a.png "标题")',
  ].join('\n\n');

  const blocks = parseMarkdownBlocks(md);
  const imgs = blocks.filter(b => b.type === 'image');
  assert.equal(imgs.length, 4);
  assert.equal(imgs[0].type === 'image' && imgs[0].target, './images/home.png');
  assert.equal(imgs[1].type === 'image' && imgs[1].target, 'assets/flow.svg');
  assert.equal(imgs[2].type === 'image' && imgs[2].alt, '流程图');
  assert.equal(imgs[3].type === 'image' && imgs[3].target, 'shots/unquoted.png');

  const paraToks = parseInlineTokens('见 ![[inline_shot.png]] 与 ![内联](./a.png "标题")');
  const inlineImgs = paraToks.filter(t => t.type === 'image');
  assert.equal(inlineImgs.length, 2);
  assert.equal(inlineImgs[0].type === 'image' && inlineImgs[0].target, 'inline_shot.png');
  assert.equal(inlineImgs[1].type === 'image' && inlineImgs[1].target, './a.png');

  // Bare example image filenames inside backticks (e.g. `data.png` in specs) must stay inline code,
  // NOT turn into broken image boxes! While real path-bearing backticks stay file links.
  const specToks = parseInlineTokens('旧版不带 `mode` 仍返回 `data.png` ，真实路径 `./images/shot.png` 保留。');
  assert.ok(specToks.some(t => t.type === 'code' && t.code === 'data.png'), 'bare `data.png` should stay code');
  assert.ok(!specToks.some(t => t.type === 'file' && t.path === 'data.png'), 'bare `data.png` must not become image file');
  assert.ok(specToks.some(t => t.type === 'file' && t.isImage && t.path === './images/shot.png'), 'path-bearing image should stay file');

  // Audit edge cases: API routes (/app/..., /data/...), JS framework names (Node.js/Next.js),
  // DingTalk file attachments (dingtalk-file://), bare relative S3 keys, and example bare HTTPS image URLs.
  assert.equal(isLikelyLocalFilePath('/app/community/cover.png'), false);
  assert.equal(isLikelyLocalFilePath('/data/works/thumb.webp'), false);
  assert.equal(isLikelyLocalFilePath('Node.js'), false);
  assert.equal(isLikelyLocalFilePath('Next.js'), false);
  assert.equal(isLikelyLocalFilePath('Vue.js'), false);

  const dtFileToks = parseInlineTokens('[文件] 设计稿.png fileId: fid_123');
  assert.ok(dtFileToks.some(t => t.type === 'file' && t.path === 'dingtalk-file://fileId:fid_123' && !t.isImage));

  const s3Toks = parseInlineTokens('存储键 s3/works/thumb.png 与示例链接 https://cdn.example.com/demo.png');
  assert.ok(s3Toks.some(t => t.type === 'image' && t.speculative === true && t.target === 's3/works/thumb.png'));
  assert.ok(s3Toks.some(t => t.type === 'image' && t.speculative === true && t.target === 'https://cdn.example.com/demo.png'));
});

test('computeTableColumnWidths produces aligned fixed column widths scaled by fontScale', () => {
  const headers = ['优先级', '服务 / 事项', '现状与动作', '建议分工'];
  const rows = [
    ['P0 (12-11)', 'Grafana 面板', '新建《OONA 服务基础与发版监控》大盘（5 行完整指标）', '后端'],
    ['P1 (下周)', '`bffoona` (:8080)', '接入 `/actuator/prometheus` 指标', '研发 + 运维'],
  ];
  const w100 = computeTableColumnWidths(headers, rows, 100);
  const w116 = computeTableColumnWidths(headers, rows, 116);
  assert.equal(w100.length, 4);
  assert.ok(w100[2] > w100[0], 'long description column should be wider than short priority column');
  assert.ok(w100[0] >= 100 && w100[0] <= 180, `unexpected col0 width ${w100[0]}`);
  assert.ok(w116[2] > w100[2], '116% fontScale should widen table columns');

  // Narrow 2-column table stretches to fill card neatly
  const narrow = computeTableColumnWidths(['项', '值'], [['A', '1']], 100, 310);
  assert.ok(narrow[0] + narrow[1] >= 308);
});

test('stripMarkdownPreview strips truncated unclosed markdown links cleanly', () => {
  const truncatedBracket = stripMarkdownPreview(
    '已对照 bffoona 源码完成对 [OONA 服务端图片传输去 Base...',
  );
  assert.equal(truncatedBracket, '已对照 bffoona 源码完成对 OONA 服务端图片传输去 Base...');

  const truncatedParen = stripMarkdownPreview(
    '请先查看 [发布方案文档](https://docs.example.com/very-long-url',
  );
  assert.equal(truncatedParen, '请先查看 发布方案文档');
});
