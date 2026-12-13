import test from 'node:test';
import assert from 'node:assert/strict';
import {
  getSplitTypesForCat,
  normalizeApplySplitItems,
  normalizeProposalItems,
  resolveSplitTypeForCat,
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
