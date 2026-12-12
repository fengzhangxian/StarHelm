import test from 'node:test';
import assert from 'node:assert/strict';
import {
  normalizeFlattenedMarkdown,
  parseInlineTokens,
  parseMarkdownBlocks,
  segmentTerminalOutput,
  stripMarkdownPreview,
} from '../src/utils/markdownParser.ts';
import { isLikelyLocalFilePath, parseLocalFileRef } from '../src/utils/fileRef.ts';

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
