import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import {
  hasSplitSubConstraint,
  isSplitTypeSubCompatible,
  normalizeProposalItems,
  resolveSplitTypeForCat,
} from '../src/utils/splitHelpers.ts';
import type { SubtaskSplitProposal } from '../src/types.ts';

const MOBILE_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');

function readMobileFile(relPath: string): string {
  return fs.readFileSync(path.join(MOBILE_ROOT, relPath), 'utf8');
}

const UNCONSTRAINED_PROPOSAL: SubtaskSplitProposal = {
  taskId: 't-unconstrained',
  canCreateYunxiao: true,
  yunxiaoProjectId: 'proj-1',
  defaultTaskTypeId: 'wt-task-1',
  defaultReqTypeId: 'wt-req-prod',
  defaultBugTypeId: 'wt-bug-1',
  workitemTypes: [
    { id: 'wt-req-prod', name: '产品类需求', category: 'Req' },
    { id: 'wt-req-tech', name: '技术类需求', category: 'Req' },
    { id: 'wt-task-1', name: '任务', category: 'Task' },
    { id: 'wt-bug-1', name: '缺陷', category: 'Bug' },
  ],
  items: [],
};

const CONSTRAINED_PROPOSAL: SubtaskSplitProposal = {
  taskId: 't-constrained',
  canCreateYunxiao: true,
  yunxiaoProjectId: 'proj-1',
  defaultTaskTypeId: 'wt-task-legacy',
  defaultReqTypeId: 'wt-req-prod',
  defaultBugTypeId: 'wt-bug-1',
  workitemTypes: [
    { id: 'wt-req-prod', name: '产品类需求', category: 'Req', subCompatible: false, systemDefault: true },
    { id: 'wt-req-sub', name: '子需求', category: 'Req', subCompatible: true },
    { id: 'wt-task-legacy', name: '普通任务', category: 'Task', subCompatible: false },
    { id: 'wt-task-sub', name: '子任务', category: 'Task', subCompatible: true },
    { id: 'wt-task-sub-def', name: '开发子任务', category: 'Task', subCompatible: true, systemDefault: true },
    { id: 'wt-bug-1', name: '缺陷', category: 'Bug', subCompatible: false },
  ],
  items: [],
};

describe('Wave-46 Track 3: Split subCompatible helpers', () => {
  it('hasSplitSubConstraint returns true iff at least one workitemType has subCompatible === true', () => {
    assert.equal(hasSplitSubConstraint(null), false);
    assert.equal(hasSplitSubConstraint({ taskId: 'empty', items: [] }), false);
    assert.equal(hasSplitSubConstraint(UNCONSTRAINED_PROPOSAL), false);
    assert.equal(
      hasSplitSubConstraint({
        taskId: 'all-false',
        items: [],
        workitemTypes: [
          { id: 't1', name: '任务', category: 'Task', subCompatible: false },
          { id: 'r1', name: '需求', category: 'Req' },
        ],
      }),
      false,
    );
    assert.equal(hasSplitSubConstraint(CONSTRAINED_PROPOSAL), true);
  });

  it('resolveSplitTypeForCat prefers subCompatible types when constrained unless exact preferredId is forced', () => {
    // Non-subCompatible defaultReqTypeId should be bypassed in favor of subCompatible 'wt-req-sub'
    assert.deepEqual(resolveSplitTypeForCat(CONSTRAINED_PROPOSAL, 'Req'), {
      id: 'wt-req-sub',
      name: '子需求',
    });

    // When multiple subCompatible types exist in Task and defaultTaskTypeId is non-subCompatible,
    // prefer subCompatible + systemDefault ('wt-task-sub-def')
    assert.deepEqual(resolveSplitTypeForCat(CONSTRAINED_PROPOSAL, 'Task'), {
      id: 'wt-task-sub-def',
      name: '开发子任务',
    });

    // When defaultId IS subCompatible, honor it over systemDefault
    const withCompatDefault: SubtaskSplitProposal = {
      ...CONSTRAINED_PROPOSAL,
      defaultTaskTypeId: 'wt-task-sub',
    };
    assert.deepEqual(resolveSplitTypeForCat(withCompatDefault, 'Task'), {
      id: 'wt-task-sub',
      name: '子任务',
    });

    // Exact preferredId is still honored even if non-subCompatible
    assert.deepEqual(resolveSplitTypeForCat(CONSTRAINED_PROPOSAL, 'Req', 'wt-req-prod'), {
      id: 'wt-req-prod',
      name: '产品类需求',
    });

    // Category with no subCompatible types falls back to default/first type in that category
    assert.deepEqual(resolveSplitTypeForCat(CONSTRAINED_PROPOSAL, 'Bug'), {
      id: 'wt-bug-1',
      name: '缺陷',
    });

    // Unconstrained proposals keep existing default behavior
    assert.deepEqual(resolveSplitTypeForCat(UNCONSTRAINED_PROPOSAL, 'Req'), {
      id: 'wt-req-prod',
      name: '产品类需求',
    });
  });

  it('isSplitTypeSubCompatible evaluates constraint state and resolved workitem type accurately', () => {
    // Unconstrained proposals are always sub-compatible
    assert.equal(isSplitTypeSubCompatible(null, 'Task'), true);
    assert.equal(isSplitTypeSubCompatible(UNCONSTRAINED_PROPOSAL, 'Req'), true);
    assert.equal(isSplitTypeSubCompatible(UNCONSTRAINED_PROPOSAL, 'Bug', 'wt-bug-1'), true);

    // Constrained proposal: Task & Req resolve to subCompatible types by default
    assert.equal(isSplitTypeSubCompatible(CONSTRAINED_PROPOSAL, 'Task'), true);
    assert.equal(isSplitTypeSubCompatible(CONSTRAINED_PROPOSAL, 'Req'), true);
    assert.equal(isSplitTypeSubCompatible(CONSTRAINED_PROPOSAL, 'Req', 'wt-req-sub'), true);

    // Explicitly selecting a non-subCompatible type or category without subCompatible types returns false
    assert.equal(isSplitTypeSubCompatible(CONSTRAINED_PROPOSAL, 'Req', 'wt-req-prod'), false);
    assert.equal(isSplitTypeSubCompatible(CONSTRAINED_PROPOSAL, 'Task', 'wt-task-legacy'), false);
    assert.equal(isSplitTypeSubCompatible(CONSTRAINED_PROPOSAL, 'Bug'), false);
    assert.equal(isSplitTypeSubCompatible(CONSTRAINED_PROPOSAL, 'Bug', 'wt-bug-1'), false);
  });

  it('normalizeProposalItems selects subCompatible type automatically when item has no preset workitemTypeId', () => {
    const norm = normalizeProposalItems({
      ...CONSTRAINED_PROPOSAL,
      items: [
        {
          title: '后端接口改造',
          description: '实现新字段',
          dependsOnIndex: -1,
          role: 'backend_self',
          createYunxiao: true,
          workitemCategory: 'Req',
        },
      ],
    });
    assert.equal(norm.length, 1);
    assert.equal(norm[0].workitemTypeId, 'wt-req-sub');
    assert.equal(norm[0].workitemTypeName, '子需求');
  });

  it('TaskSplitModal wires subCompatible annotations and inline association hint', () => {
    const modalSrc = readMobileFile('src/components/TaskSplitModal.tsx');
    assert.match(modalSrc, /hasSplitSubConstraint/);
    assert.match(modalSrc, /isSplitTypeSubCompatible/);
    assert.ok(
      modalSrc.includes('（仅关联）'),
      'TaskSplitModal should annotate non-subCompatible categories/types with （仅关联）',
    );
    assert.ok(
      modalSrc.includes('当前父单不支持挂为子项，将建为关联项'),
      'TaskSplitModal should show inline hint when non-subCompatible type is selected',
    );
  });
});

describe('Wave-46 Track 3: CodeReviewDetailScreen selectable copy parity', () => {
  it('renders selectable on MR metadata, description, summary, findings, suggestions, diff path/code, and history', () => {
    const screenSrc = readMobileFile('src/screens/CodeReviewDetailScreen.tsx');
    const markdownSrc = readMobileFile('src/components/MarkdownView.tsx');
    const agentOutputSrc = readMobileFile('src/components/AgentOutputView.tsx');

    // 1) MR title & repo/number/author/branch metadata
    assert.match(
      screenSrc,
      /<Text[^<>]*\bselectable\b[^<>]*>\s*\{\s*item\.repoName\s*\}\s*#\{\s*item\.localId\s*\}/,
      'Nav MR repo/number title should be selectable',
    );
    assert.match(
      screenSrc,
      /<Text\s+style=\{\[styles\.title,\s*\{\s*color:\s*theme\.text1\s*\}\]\}\s+selectable>/,
      'MR overview title should be selectable',
    );
    assert.match(
      screenSrc,
      /<Text[^<>]*\bselectable\b[^<>]*>\s*\{item\.authorName\}\s*<\/Text>/,
      'MR author metadata should be selectable',
    );
    assert.match(
      screenSrc,
      /<Text[^<>]*\bselectable\b[^<>]*>\s*\{item\.sourceBranch \|\| '\?'\}\s*<\/Text>/,
      'Source branch should be selectable',
    );
    assert.match(
      screenSrc,
      /<Text[^<>]*\bselectable\b[^<>]*>\s*\{item\.targetBranch \|\| '\?'\}\s*<\/Text>/,
      'Target branch should be selectable',
    );

    // 2) AI summary (when not in TextInput) & MR description & history summaries via MarkdownView
    assert.match(
      screenSrc,
      /<MarkdownView\s+theme=\{theme\}\s+content=\{summary\}/,
      'AI summary preview should render via MarkdownView',
    );
    assert.match(
      screenSrc,
      /<MarkdownView\s+theme=\{theme\}\s+content=\{item\.description\}/,
      'MR description body should render via MarkdownView',
    );
    assert.match(
      screenSrc,
      /<MarkdownView\s+theme=\{theme\}\s+content=\{h\.summary\}/,
      'History round summary should render via MarkdownView',
    );
    assert.match(
      markdownSrc,
      /<Text\s+style=\{\[baseStyle,\s*textStyleExtra\]\}\s+selectable=\{allowSelectable\}>/,
      'MarkdownView paragraphs must render selectable Text',
    );
    assert.match(
      markdownSrc,
      /<Text[^<>]*styles\.codeTxt[^<>]*\bselectable\b/,
      'MarkdownView code blocks must render selectable Text',
    );

    // 3) Findings: card uses non-blocking View wrapper + title, file location, detail, and suggestion (建议改法)
    assert.match(
      screenSrc,
      /<View key=\{fKey\}>/,
      'Finding card wrapper should be a View so Pressable does not block text selection',
    );
    assert.match(
      screenSrc,
      /<InlineMarkdownText[^<>]*content=\{f\.title\}[^<>]*\bselectable\b/,
      'Finding title InlineMarkdownText must pass selectable',
    );
    assert.match(
      screenSrc,
      /<Text[^<>]*styles\.fileLocName[^<>]*\bselectable\b[^<>]*>\s*\{loc\.fileName\}\s*<\/Text>/,
      'Finding file name should be selectable',
    );
    assert.match(
      screenSrc,
      /<Text[^<>]*styles\.lineNumText[^<>]*\bselectable\b[^<>]*>\s*\{loc\.lineLabel\}\s*<\/Text>/,
      'Finding line label should be selectable',
    );
    assert.match(
      screenSrc,
      /<Text[^<>]*styles\.fileLocDir[^<>]*\bselectable\b[^<>]*>\s*\{loc\.dirHint\}\s*<\/Text>/,
      'Finding directory hint should be selectable',
    );
    assert.match(
      screenSrc,
      /<MarkdownView\s+theme=\{theme\}\s+content=\{f\.detail\}/,
      'Finding detail should render via MarkdownView',
    );
    assert.match(
      screenSrc,
      /建议改法[\s\S]{0,220}<MarkdownView\s+theme=\{theme\}\s+content=\{f\.suggestion\}/,
      'Finding suggestion (改法) should render via MarkdownView',
    );

    // 4) Diff file path and diff code lines
    assert.match(
      screenSrc,
      /<Text[^<>]*styles\.diffPathText[^<>]*\bselectable\b[^<>]*>\s*\{activeDiffFile\}\s*<\/Text>/,
      'Diff file path bar should be selectable',
    );
    assert.match(
      screenSrc,
      /<DiffCodeView\s+theme=\{theme\}\s+diff=\{fileDiffCache\[activeDiffFile\]\}/,
      'Per-file diff should render via DiffCodeView',
    );
    assert.match(
      screenSrc,
      /<DiffCodeView\s+theme=\{theme\}\s+diff=\{diffText\}/,
      'Full diff should render via DiffCodeView',
    );
    assert.match(
      agentOutputSrc,
      /<Text[^<>]*styles\.diffLine[^<>]*\bselectable\b/,
      'DiffCodeView code lines must render selectable Text',
    );
  });
});
