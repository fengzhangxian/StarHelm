import test from 'node:test';
import assert from 'node:assert/strict';
import {
  formatSourceStatus,
  priorityLabel,
  formatDuePresetDate,
  buildFallbackStatuses,
} from '../src/utils/taskAttributes.ts';
import { computePostponedDue } from '../src/utils/agentSteps.ts';

test('formatSourceStatus normalizes remote and local statuses cleanly', () => {
  assert.equal(formatSourceStatus('undone', { source: 'dida365', st: 'inbox' }), '未完成');
  assert.equal(formatSourceStatus('completed', { source: 'dida365', st: 'done' }), '已完成');
  assert.equal(formatSourceStatus('处理中', { source: 'yunxiao', st: 'inbox' }), '处理中');
  assert.equal(formatSourceStatus('', { source: 'local', st: 'inbox' }), '待派发');
  assert.equal(formatSourceStatus('', { source: 'local', st: 'shelved' }), '已搁置');
});

test('priorityLabel maps StarHelm 0/1/3/5 priority levels', () => {
  assert.equal(priorityLabel(5), '高');
  assert.equal(priorityLabel(3), '中');
  assert.equal(priorityLabel(1), '低');
  assert.equal(priorityLabel(0), '无');
  assert.equal(priorityLabel(undefined), '无');
});

test('formatDuePresetDate produces YYYY-MM-DD', () => {
  assert.match(formatDuePresetDate(0), /^\d{4}-\d{2}-\d{2}$/);
  assert.match(formatDuePresetDate(1), /^\d{4}-\d{2}-\d{2}$/);
  assert.match(formatDuePresetDate(0, 5), /^\d{4}-\d{2}-\d{2}$/);
});

test('buildFallbackStatuses returns meta statuses first, else sensible source defaults', () => {
  const fromMeta = buildFallbackStatuses(
    { source: 'yunxiao' },
    { taskId: 't1', source: 'yunxiao', statuses: [{ id: 's1', name: '待处理' }, { id: 's2', name: '已修复' }] },
  );
  assert.deepEqual(
    fromMeta.map(s => s.name),
    ['待处理', '已修复'],
  );

  const localDef = buildFallbackStatuses({ source: 'local' }, null);
  assert.deepEqual(
    localDef.map(s => s.id),
    ['inbox', 'done', 'cancelled'],
  );

  const didaDef = buildFallbackStatuses({ source: 'dida365' }, null);
  assert.deepEqual(
    didaDef.map(s => s.id),
    ['undone', 'completed', 'abandoned'],
  );
});

test('computePostponedDue moves overdue dates to today preserving explicit HH:MM', () => {
  const refMs = new Date(2026, 11, 14, 0, 15, 0).getTime();
  assert.equal(computePostponedDue('2026-12-13 23:59', refMs), '2026-12-14 23:59');
  assert.equal(computePostponedDue('2026-12-13 18:30', refMs), '2026-12-14 18:30');
  assert.equal(computePostponedDue('2026-12-13 00:00', refMs), '2026-12-14 23:59');
  assert.equal(computePostponedDue('2026-12-13', refMs), '2026-12-14 23:59');
  assert.equal(computePostponedDue('12-12 09:15', refMs, '2026-12-15'), '2026-12-15 09:15');
});
