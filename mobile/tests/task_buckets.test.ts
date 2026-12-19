import assert from 'node:assert/strict';
import test from 'node:test';
import {
  buildTaskBucketRows,
  computeStatusCounts,
  computeTimeScopeCounts,
  countActiveFilters,
  DEFAULT_TASK_FILTER_STATE,
  formatTaskDateChip,
  getTaskDateSpan,
  getVisibleStatusFilters,
  matchesTimeScope,
  sortTaskList,
  type TaskFilterState,
} from '../src/utils/taskBuckets.ts';
import type { MobileTaskSummary } from '../src/types.ts';

function mkTask(overrides: Partial<MobileTaskSummary> & { id: string; title: string }): MobileTaskSummary {
  return {
    status: 'inbox',
    source: 'local',
    priority: 0,
    updatedAt: '2026-12-19T08:00:00Z',
    createdAt: '2026-12-18T08:00:00Z',
    ...overrides,
  };
}

test('getVisibleStatusFilters hides zero-count secondary pills while keeping all and active', () => {
  const counts = {
    all: 5,
    inbox: 3,
    running: 0,
    review: 2,
    shelved: 0,
    done: 4,
    other: 0,
  };

  const defaultVis = getVisibleStatusFilters(counts, 'all');
  assert.deepEqual(
    defaultVis.map(x => x.id),
    ['all', 'inbox', 'review', 'done'],
  );

  // Even when running has count 0, keep it visible if it is currently active
  const activeZeroVis = getVisibleStatusFilters(counts, 'running');
  assert.deepEqual(
    activeZeroVis.map(x => x.id),
    ['all', 'inbox', 'running', 'review', 'done'],
  );
});

test('multi-day tasks (startAt..dueAt) produce range badges and match overlapping time scopes', () => {
  const now = new Date(2026, 11, 19, 10, 0, 0); // 2026-12-19
  const spanTask = mkTask({
    id: 'span1',
    title: '版本发布窗口',
    startAt: '2026-12-19',
    dueAt: '2026-12-22',
  });

  const span = getTaskDateSpan(spanTask, now);
  assert.ok(span);
  assert.equal(span.isMultiDay, true);
  assert.equal(span.spanLabel, '12-19 ~ 12-22');

  const chip = formatTaskDateChip(spanTask, now);
  assert.ok(chip);
  assert.equal(chip.isMultiDay, true);
  assert.equal(chip.label, '12-19 ~ 12-22');
  assert.equal(chip.tone, 'accent');

  assert.equal(matchesTimeScope(spanTask, 'today', now), true);
  assert.equal(matchesTimeScope(spanTask, 'tomorrow', now), true);
  assert.equal(matchesTimeScope(spanTask, 'week', now), true);

  const overdueSpan = mkTask({
    id: 'span2',
    title: '已逾期多日任务',
    startAt: '2026-12-15',
    dueAt: '2026-12-18',
  });
  const overdueChip = formatTaskDateChip(overdueSpan, now);
  assert.ok(overdueChip);
  assert.equal(overdueChip.overdue, true);
  assert.equal(overdueChip.tone, 'err');
  assert.equal(overdueChip.label, '已逾期 · 12-15 ~ 12-18');
});

test('sortTaskList keeps pinned tasks first across all sort fields and orders', () => {
  const now = new Date(2026, 11, 19, 10, 0, 0);
  const tPinnedLow = mkTask({
    id: 'pin',
    title: 'Z 置顶任务',
    pinned: true,
    priority: 1,
    dueAt: '2026-12-29',
    updatedAt: '2026-12-10T00:00:00Z',
    createdAt: '2026-12-10T00:00:00Z',
  });
  const tUrgent = mkTask({
    id: 'urg',
    title: 'A 紧急任务',
    priority: 5,
    dueAt: '2026-12-19',
    updatedAt: '2026-12-19T09:00:00Z',
    createdAt: '2026-12-19T01:00:00Z',
  });
  const tNoDue = mkTask({
    id: 'nodue',
    title: 'B 无截止任务',
    priority: 3,
    updatedAt: '2026-12-18T09:00:00Z',
    createdAt: '2026-12-17T01:00:00Z',
  });

  const byPrio = sortTaskList([tNoDue, tUrgent, tPinnedLow], 'priority', 'desc', now);
  assert.deepEqual(byPrio.map(t => t.id), ['pin', 'urg', 'nodue']);

  const byDueAsc = sortTaskList([tNoDue, tUrgent, tPinnedLow], 'due', 'asc', now);
  assert.deepEqual(byDueAsc.map(t => t.id), ['pin', 'urg', 'nodue']);

  const byTitleAsc = sortTaskList([tNoDue, tUrgent, tPinnedLow], 'title', 'asc', now);
  assert.deepEqual(byTitleAsc.map(t => t.id), ['pin', 'urg', 'nodue']);
});

test('buildTaskBucketRows creates overdue, primary, undated, day-by-day week, and collapsible done buckets', () => {
  const now = new Date(2026, 11, 19, 10, 0, 0); // Saturday 2026-12-19
  const tasks: MobileTaskSummary[] = [
    mkTask({ id: 'od1', title: '逾期项', dueAt: '2026-12-17' }),
    mkTask({ id: 'td1', title: '今日项', dueAt: '2026-12-19' }),
    mkTask({ id: 'tm1', title: '明日项', dueAt: '2026-12-20' }),
    mkTask({ id: 'd3', title: '周一项', dueAt: '2026-12-21' }),
    mkTask({ id: 'ud1', title: '无日期项' }),
    mkTask({ id: 'dn1', title: '已完成项', status: 'done', updatedAt: '2026-12-19T09:00:00Z' }),
  ];

  // 1. All scope: overdue + primary + undated + collapsed done
  const allRes = buildTaskBucketRows({
    tasks,
    timeScope: 'all',
    statusFilter: 'all',
    filters: DEFAULT_TASK_FILTER_STATE,
    query: '',
    collapsedSections: {},
    doneExpanded: false,
    now,
  });
  const sectionTitles = allRes.rows.filter(r => r.type === 'section').map(r => r.title);
  assert.deepEqual(sectionTitles, ['已逾期', '进行中 / 已排期', '未设日期', '已完成']);
  assert.deepEqual(allRes.overdueIds, ['od1']);
  assert.equal(allRes.doneCount, 1);
  // Done is collapsed by default so dn1 is NOT in visible task rows yet
  assert.equal(allRes.rows.some(r => r.type === 'task' && r.task.id === 'dn1'), false);

  // Expanding done reveals dn1
  const expandedDoneRes = buildTaskBucketRows({
    tasks,
    timeScope: 'all',
    statusFilter: 'all',
    filters: DEFAULT_TASK_FILTER_STATE,
    query: '',
    collapsedSections: {},
    doneExpanded: true,
    now,
  });
  assert.equal(expandedDoneRes.rows.some(r => r.type === 'task' && r.task.id === 'dn1'), true);

  // 2. Week scope: overdue + day-by-day sub-buckets (今天 / 明天 / 12-21 周一)
  const weekRes = buildTaskBucketRows({
    tasks,
    timeScope: 'week',
    statusFilter: 'all',
    filters: DEFAULT_TASK_FILTER_STATE,
    query: '',
    collapsedSections: {},
    doneExpanded: false,
    now,
  });
  const weekSectionTitles = weekRes.rows.filter(r => r.type === 'section').map(r => r.title);
  assert.deepEqual(weekSectionTitles, ['已逾期', '今天', '明天', '12-21 周一']);
});

test('advanced filters and countActiveFilters work accurately', () => {
  const now = new Date(2026, 11, 19, 10, 0, 0);
  const tasks: MobileTaskSummary[] = [
    mkTask({ id: 'yx', title: '云效需求', source: 'yunxiao', priority: 5, pinned: true, dueAt: '2026-12-18' }),
    mkTask({ id: 'dt', title: '钉钉待办', source: 'dingtalk_dida', priority: 3, dueAt: '2026-12-19' }),
    mkTask({ id: 'lo', title: '本地记录', source: 'local', priority: 1 }),
  ];

  const customFilter: TaskFilterState = {
    source: 'yunxiao',
    priority: 5,
    pinnedOnly: true,
    overdueOnly: true,
    sortBy: 'priority',
    sortOrder: 'desc',
  };
  assert.equal(countActiveFilters(DEFAULT_TASK_FILTER_STATE), 0);
  assert.equal(countActiveFilters(customFilter), 5);

  const stCounts = computeStatusCounts(tasks, 'all', customFilter, '', now);
  assert.equal(stCounts.all, 1);
  assert.equal(stCounts.inbox, 1);

  const tmCounts = computeTimeScopeCounts(tasks, 'all', customFilter, '', now);
  assert.equal(tmCounts.all, 1);
  assert.equal(tmCounts.today, 1);
  assert.equal(tmCounts.tomorrow, 0);
});
