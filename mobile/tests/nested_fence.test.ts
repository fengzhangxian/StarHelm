import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import { parseMarkdownBlocks, segmentTerminalOutput } from '../src/utils/markdownParser.ts';

describe('Nested fenced code blocks in markdownParser', () => {
  it('keeps indented ```json blocks inside outer ```markdown intact without splitting or creating trailing empty code blocks', () => {
    const sample = [
      '以下草稿可直接复制：',
      '',
      '```markdown',
      '服务端已完成改动。',
      '',
      '### 2. 脱敏请求 / 响应样例',
      '- **提交请求**：',
      '  ```json',
      '  {"action":"submit","age_range":"14_17"}',
      '  ```',
      '- **写后回包**：',
      '  ```json',
      '  {"code":0,"message":"ok"}',
      '  ```',
      '',
      '### 3. 兼容策略',
      '@陈念鹏 现在可以直接联调。',
      '```',
      '```',
    ].join('\n');

    const blocks = parseMarkdownBlocks(sample);
    const codeBlocks = blocks.filter(b => b.type === 'code');
    assert.equal(codeBlocks.length, 1, `expected exactly 1 code block, got ${codeBlocks.length}`);
    const mdBlock = codeBlocks[0];
    assert.equal(mdBlock.type, 'code');
    if (mdBlock.type === 'code') {
      assert.equal(mdBlock.lang, 'markdown');
      assert.ok(mdBlock.code.includes('### 2. 脱敏请求 / 响应样例'));
      assert.ok(mdBlock.code.includes('"age_range":"14_17"'));
      assert.ok(mdBlock.code.includes('"message":"ok"'));
      assert.ok(mdBlock.code.includes('### 3. 兼容策略'));
      assert.ok(mdBlock.code.includes('@陈念鹏 现在可以直接联调。'));
    }
  });

  it('keeps unindented nested ```json inside ```markdown intact and preserves subsequent standalone code blocks', () => {
    const sample = [
      '```markdown',
      '说明：',
      '```json',
      '{"a":1}',
      '```',
      '结尾',
      '```',
      '',
      '验证命令：',
      '```sh',
      'echo ok',
      '```',
    ].join('\n');

    const blocks = parseMarkdownBlocks(sample);
    const codeBlocks = blocks.filter(b => b.type === 'code');
    assert.equal(codeBlocks.length, 2);
    if (codeBlocks[0].type === 'code' && codeBlocks[1].type === 'code') {
      assert.equal(codeBlocks[0].lang, 'markdown');
      assert.ok(codeBlocks[0].code.includes('{"a":1}'));
      assert.ok(codeBlocks[0].code.includes('结尾'));
      assert.equal(codeBlocks[1].lang, 'sh');
      assert.equal(codeBlocks[1].code.trim(), 'echo ok');
    }
  });

  it('keeps nested fences inside a single terminal markdown segment', () => {
    const term = [
      '```markdown',
      '### 1. 说明',
      '  ```json',
      '  {"ok":true}',
      '  ```',
      '### 2. 结尾',
      '```',
    ].join('\n');
    const segs = segmentTerminalOutput(term);
    assert.equal(segs.length, 1);
    assert.equal(segs[0].type, 'markdown');
    if (segs[0].type === 'markdown') {
      assert.ok(segs[0].text.includes('### 2. 结尾'));
    }
  });
});
