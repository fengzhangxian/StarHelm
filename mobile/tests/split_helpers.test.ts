import test from 'node:test';
import assert from 'node:assert/strict';
import {
  buildDefaultYunxiaoSubtaskDesc,
  collectSplitRepoCandidates,
  computeSplitFooterStats,
  formatSplitDepOptionLabel,
  fuzzyMatchMemberScore,
  getSplitTypesForCat,
  normalizeApplySplitItems,
  normalizeProposalItems,
  normalizeSplitRoleOptions,
  resolveSplitTypeForCat,
  splitRoleMeta,
} from '../src/utils/splitHelpers.ts';
import type { SubtaskSplitProposal } from '../src/types.ts';

const SAMPLE_PROPOSAL: SubtaskSplitProposal = {
  taskId: 't-1',
  canCreateYunxiao: true,
  yunxiaoProjectId: 'proj-1',
  yunxiaoProjectName: 'APP & Darwin',
  defaultTaskTypeId: 'wt-task-1',
  defaultReqTypeId: 'wt-req-prod',
  defaultBugTypeId: 'wt-bug-1',
  defaultSprintId: 'sp-doing',
  workitemTypes: [
    { id: 'wt-req-prod', name: '产品类需求', category: 'Req' },
    { id: 'wt-req-tech', name: '技术类需求', category: 'Req' },
    { id: 'wt-task-1', name: '任务', category: 'Task' },
    { id: 'wt-bug-1', name: '缺陷', category: 'Bug' },
  ],
  sprints: [
    { id: 'sp-doing', name: '1.4.0 迭代', status: 'DOING' },
    { id: 'sp-todo', name: '1.5.0 迭代', status: 'TODO' },
  ],
  versions: [{ id: 'ver-1', name: 'v1.4.0', status: 'DOING' }],
  items: [
    {
      title: '[算法] 优化 MySQL 表空间',
      description: '定位并优化高占用表',
      dependsOnIndex: -1,
      role: 'algorithm',
      ownerScope: 'other',
      assigneeId: 'u-algo',
      assigneeName: '欧阳文',
      createYunxiao: true,
      workitemCategory: 'Req',
      workitemTypeId: 'wt-req-tech',
      workitemTypeName: '技术类需求',
    },
  ],
};

test('getSplitTypesForCat filters concrete workitem subtypes by category', () => {
  const reqTypes = getSplitTypesForCat(SAMPLE_PROPOSAL, 'Req');
  assert.deepEqual(
    reqTypes.map(t => t.name),
    ['产品类需求', '技术类需求'],
  );
  assert.deepEqual(
    getSplitTypesForCat(SAMPLE_PROPOSAL, 'Task').map(t => t.id),
    ['wt-task-1'],
  );
  assert.deepEqual(
    getSplitTypesForCat(SAMPLE_PROPOSAL, 'Bug').map(t => t.id),
    ['wt-bug-1'],
  );
});

test('resolveSplitTypeForCat honors preferredId within category and falls back to default', () => {
  const tech = resolveSplitTypeForCat(SAMPLE_PROPOSAL, 'Req', 'wt-req-tech');
  assert.deepEqual(tech, { id: 'wt-req-tech', name: '技术类需求' });

  const defReq = resolveSplitTypeForCat(SAMPLE_PROPOSAL, 'Req', '');
  assert.deepEqual(defReq, { id: 'wt-req-prod', name: '产品类需求' });

  // Stale preferredId from another category must fall back to target category default
  const stale = resolveSplitTypeForCat(SAMPLE_PROPOSAL, 'Task', 'wt-req-tech');
  assert.deepEqual(stale, { id: 'wt-task-1', name: '任务' });
});

test('normalizeProposalItems & normalizeApplySplitItems preserve workitemType, sprint and extra params', () => {
  const norm = normalizeProposalItems(SAMPLE_PROPOSAL);
  assert.equal(norm.length, 1);
  assert.equal(norm[0].workitemTypeId, 'wt-req-tech');
  assert.equal(norm[0].workitemTypeName, '技术类需求');
  assert.equal(norm[0].sprintId, 'sp-doing');
  assert.equal(norm[0].sprintName, '1.4.0 迭代');

  const applied = normalizeApplySplitItems(
    [
      {
        ...norm[0],
        sprintId: 'sp-todo',
        sprintName: '1.5.0 迭代',
        versionIds: ['ver-1', ''],
        participantIds: ['u-p1'],
        trackerIds: ['u-t1', 'u-t2'],
        verifierId: 'u-qa',
      },
    ],
    SAMPLE_PROPOSAL,
  );
  assert.equal(applied.length, 1);
  assert.equal(applied[0].workitemTypeId, 'wt-req-tech');
  assert.equal(applied[0].workitemTypeName, '技术类需求');
  assert.equal(applied[0].sprintId, 'sp-todo');
  assert.equal(applied[0].sprintName, '1.5.0 迭代');
  assert.deepEqual(applied[0].versionIds, ['ver-1']);
  assert.deepEqual(applied[0].participantIds, ['u-p1']);
  assert.deepEqual(applied[0].trackerIds, ['u-t1', 'u-t2']);
  assert.equal(applied[0].verifierId, 'u-qa');
});

test('normalizeSplitRoleOptions & splitRoleMeta support custom added/renamed/deleted roles', () => {
  const custom = normalizeSplitRoleOptions([
    { id: 'ops_deploy', label: '运维部署', ownerScope: 'other', tone: 'ops' },
    { id: 'backend_self', label: '核心后端（自己）', ownerScope: 'self', tone: 'self' },
  ]);
  assert.equal(custom.length, 2);
  assert.deepEqual(splitRoleMeta('ops_deploy', custom), {
    value: 'ops_deploy',
    label: '运维部署',
    owner: 'other',
    tone: 'ops',
  });
  assert.equal(splitRoleMeta('backend_self', custom).label, '核心后端（自己）');
  assert.equal(splitRoleMeta('backend_self', custom).owner, 'self');

  assert.equal(
    formatSplitDepOptionLabel({ title: '配置 K8s 监控告警', role: 'ops_deploy' }, 0, true, custom),
    '#1 [运维部署] 配置 K8s 监控告警',
  );

  const customProp: SubtaskSplitProposal = {
    ...SAMPLE_PROPOSAL,
    splitRoles: [
      { id: 'ops_deploy', label: '运维部署', ownerScope: 'self', tone: 'ops' },
    ],
    items: [
      {
        title: '配置 K8s 发布',
        description: '补充流水线',
        dependsOnIndex: -1,
        role: 'ops_deploy',
        createYunxiao: true,
      },
    ],
  };
  const norm = normalizeProposalItems(customProp);
  assert.equal(norm[0].role, 'ops_deploy');
  assert.equal(norm[0].roleLabel, '运维部署');
  assert.equal(norm[0].ownerScope, 'self');
  assert.equal(norm[0].createLocalTask, true);
});

test('buildDefaultYunxiaoSubtaskDesc uses Task/Req/Bug section templates and omits source header for non-Yunxiao tasks', () => {
  const item = {
    workitemCategory: 'Task' as const,
    serviceName: 'bffoona',
    description: '1) TD-01：开启原图转存开关。2) TD-07：迁出 11.07 GB 历史原图。',
    acceptance: '1. 新增原图仅写对象存储；2. 老作品读写正常。',
  };
  for (const src of ['dingtalk', 'dida365', 'local']) {
    const md = buildDefaultYunxiaoSubtaskDesc(
      { title: '原需求标题', srcLbl: '钉钉 · 单聊', sourceUrl: 'https://example.com', source: src },
      item,
    );
    assert.equal(md.includes('关联原需求'), false, `${src} should omit source header`);
    assert.equal(
      md,
      '### 背景与范围\n\n- **涉及服务**：bffoona\n\n### 任务要求\n\n- **TD-01**：开启原图转存开关。\n- **TD-07**：迁出 11.07 GB 历史原图。\n\n### 验收标准\n\n1. 新增原图仅写对象存储；\n2. 老作品读写正常。',
    );
  }
  const yxMd = buildDefaultYunxiaoSubtaskDesc(
    {
      title: '图片去 Base64',
      srcLbl: '云效 · WTFP-1755',
      sourceUrl: 'https://devops.aliyun.com/projex/project/p1/workitem/w1',
      source: 'yunxiao',
    },
    item,
  );
  assert.equal(
    yxMd.startsWith('### 背景与范围\n\n- **关联原需求**：[WTFP-1755 · 图片去 Base64](https://devops.aliyun.com/projex/project/p1/workitem/w1)'),
    true,
  );
  const reqMd = buildDefaultYunxiaoSubtaskDesc(
    { title: '需求', srcLbl: '', sourceUrl: '', source: 'local' },
    { workitemCategory: 'Req', serviceName: '管理后台', description: '- 列表筛选：新增筛选框', acceptance: '筛选生效' },
  );
  assert.equal(reqMd.includes('### 需求背景与目标') && reqMd.includes('### 功能要求'), true);
  const bugMd = buildDefaultYunxiaoSubtaskDesc(
    { title: '缺陷', srcLbl: '', sourceUrl: '', source: 'local' },
    { workitemCategory: 'Bug', serviceName: 'bffoona', description: '- 问题定位：查日志', acceptance: '恢复正常' },
  );
  assert.equal(bugMd.includes('### 问题现象与范围') && bugMd.includes('### 排查与修复要求'), true);
});

test('normalizeProposalItems & normalizeApplySplitItems preserve subtask attachments', () => {
  const attProp: SubtaskSplitProposal = {
    ...SAMPLE_PROPOSAL,
    items: [
      {
        ...SAMPLE_PROPOSAL.items[0],
        attachments: [
          { id: 'a1', name: 'shot.png', storedPath: '/tmp/shot.png', isImage: true, source: 'attachment' },
          { id: 'empty', name: 'bad', storedPath: '' },
        ],
      },
    ],
  };
  const norm = normalizeProposalItems(attProp);
  assert.equal(norm[0].attachments?.length, 1);
  assert.equal(norm[0].attachments?.[0].storedPath, '/tmp/shot.png');
  assert.equal(norm[0].attachments?.[0].isImage, true);

  const applied = normalizeApplySplitItems(norm, attProp);
  assert.equal(applied[0].attachments?.length, 1);
  assert.equal(applied[0].attachments?.[0].name, 'shot.png');
});

test('collectSplitRepoCandidates merges repo description and excludeFromSplit onto task workspace/repoPath', () => {
  const cands = collectSplitRepoCandidates(
    { workspacePath: 'D:\\work\\oona', repoPath: 'D:\\work\\bffoona', repo: '' },
    [
      { name: 'oona', path: 'D:\\work\\oona', description: '旧 Python 仓', excludeFromSplit: true },
      { name: 'bffoona', path: 'D:\\work\\bffoona', description: '新版 OONA 后端' },
      { name: 'community', path: 'D:\\work\\community', description: '社区主服务' },
    ],
  );
  assert.equal(cands.length, 3);
  assert.equal(cands[0].excludeFromSplit, true);
  assert.equal(cands[0].description, '旧 Python 仓');
  assert.equal(cands[1].description, '新版 OONA 后端');
  assert.equal(cands[1].excludeFromSplit, false);
});

test('computeSplitFooterStats places cycle and unassigned warnings ahead of counts', () => {
  const stats = computeSplitFooterStats(
    [
      {
        title: 'A',
        description: '',
        dependsOnIndex: 1,
        role: 'backend_other',
        ownerScope: 'other',
        assigneeId: '',
        createYunxiao: true,
        createLocalTask: false,
      },
      {
        title: 'B',
        description: '',
        dependsOnIndex: 0,
        role: 'backend_self',
        ownerScope: 'self',
        assigneeId: 'u1',
        createYunxiao: true,
        createLocalTask: true,
      },
    ],
    true,
  );
  assert.equal(stats.hasCycle, true);
  assert.equal(stats.unassignedOtherCount, 1);
  assert.equal(stats.summaryHint.startsWith('⚠ 存在循环依赖 · ⚠ 1 条待选负责人'), true);
});

test('fuzzyMatchMemberScore ranks exact > prefix > substring > multi-token > subsequence', () => {
  const exact = fuzzyMatchMemberScore('梁子实', '梁子实', '前端开发');
  const prefix = fuzzyMatchMemberScore('梁子', '梁子实', '前端开发');
  const sub = fuzzyMatchMemberScore('子实', '梁子实', '前端开发');
  const fieldHit = fuzzyMatchMemberScore('前端', '梁子实', '前端开发');
  const multi = fuzzyMatchMemberScore('梁 前端', '梁子实', '前端开发');
  const cnSubseq = fuzzyMatchMemberScore('梁实', '梁子实', '前端开发');
  const asciiSubseq = fuzzyMatchMemberScore('hgj', '黄国俊', 'huangguojun', '后端');
  const miss = fuzzyMatchMemberScore('不存在', '梁子实', '前端开发');

  assert.ok(exact > prefix && prefix > sub && sub > fieldHit && fieldHit > multi && multi > cnSubseq && cnSubseq > 0);
  assert.ok(asciiSubseq > 0, 'ASCII subsequence should match romanized username');
  assert.equal(miss, 0);
});
