import assert from 'node:assert/strict';
import test from 'node:test';
import {
  buildTaskBucketRows,
  computeStatusCounts,
  computeTimeScopeCounts,
  countActiveFilters,
  DEFAULT_TASK_FILTER_STATE,
  DESKTOP_GROUP_DOT_COLORS,
  formatTaskDateChip,
  getTaskDateSpan,
  getVisibleStatusFilters,
  isAutomationTask,
  isHandedOffTask,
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

test('buildTaskBucketRows aligns all+all view with Desktop sidebar groups and preserves week day-by-day buckets', () => {
  const now = new Date(2026, 11, 19, 10, 0, 0); // Saturday 2026-12-19
  const tasks: MobileTaskSummary[] = [
    mkTask({ id: 'sh1', title: '搁置项', status: 'shelved' }),
    mkTask({ id: 'rv1', title: '待验收项', status: 'review', dueAt: '2026-12-17' }),
    mkTask({ id: 'nm1', title: '待审批项', status: 'needs_me' }),
    mkTask({ id: 'rn1', title: '执行中项', status: 'running', dueAt: '2026-12-19' }),
    mkTask({ id: 'qd1', title: '排队中项', status: 'queued' }),
    mkTask({ id: 'in1', title: '待派发项', status: 'inbox', dueAt: '2026-12-20' }),
    mkTask({ id: 'sp1', title: '已拆父单', status: 'inbox', splitCount: 3, dueAt: '2026-12-21' }),
    mkTask({ id: 'auto_tsk_1', title: '定时巡检任务', status: 'done' }),
    mkTask({ id: 'dn1', title: '已完成项', status: 'done', updatedAt: '2026-12-19T09:00:00Z' }),
    mkTask({ id: 'fl1', title: '异常失败项', status: 'failed', updatedAt: '2026-12-19T08:30:00Z' }),
    mkTask({ id: 'ho1', title: '转交同事项', status: 'archived', handedOffTo: '张三' }),
    mkTask({ id: 'ho_batch_child', title: '批量子单不进已转交', status: 'archived', handedOffTo: '李四', parentBatchId: 'batch_1' }),
    mkTask({ id: 'arch_plain', title: '普通归档不显示', status: 'archived' }),
  ];

  assert.equal(isHandedOffTask(tasks.find(t => t.id === 'ho1')!), true);
  assert.equal(isHandedOffTask(tasks.find(t => t.id === 'ho_batch_child')!), false);
  assert.equal(isHandedOffTask(tasks.find(t => t.id === 'arch_plain')!), false);
  assert.equal(isAutomationTask(tasks.find(t => t.id === 'auto_tsk_1')!), true);

  // 1. All + All scope: exact 8 Desktop sidebar groups in order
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
  const sections = allRes.rows.filter(r => r.type === 'section');
  assert.deepEqual(
    sections.map(s => [s.sectionId, s.title, s.count, s.collapsed, s.dotColor]),
    [
      ['shelved', '搁置', 1, true, DESKTOP_GROUP_DOT_COLORS.shelved],
      ['attn', '需要你确认', 2, false, DESKTOP_GROUP_DOT_COLORS.attn],
      ['active', '执行与排队', 2, false, DESKTOP_GROUP_DOT_COLORS.active],
      ['inbox', '待派发', 1, false, DESKTOP_GROUP_DOT_COLORS.inbox],
      ['splitTrack', '拆分追踪', 1, true, DESKTOP_GROUP_DOT_COLORS.splitTrack],
      ['autoTasks', '自动化任务', 1, true, DESKTOP_GROUP_DOT_COLORS.autoTasks],
      ['history', '已完成与异常', 2, true, DESKTOP_GROUP_DOT_COLORS.history],
      ['handedOff', '已转交', 1, true, DESKTOP_GROUP_DOT_COLORS.handedOff],
    ],
  );
  assert.deepEqual(allRes.overdueIds, ['rv1']);
  assert.equal(allRes.doneCount, 2);

  // Default collapsed sections hide their task rows until toggled open
  const visibleIds = allRes.visibleTasks.map(t => t.id);
  assert.equal(visibleIds.includes('rv1'), true);
  assert.equal(visibleIds.includes('rn1'), true);
  assert.equal(visibleIds.includes('in1'), true);
  assert.equal(visibleIds.includes('sh1'), false);
  assert.equal(visibleIds.includes('sp1'), false);
  assert.equal(visibleIds.includes('auto_tsk_1'), false);
  assert.equal(visibleIds.includes('dn1'), false);
  assert.equal(visibleIds.includes('ho1'), false);
  assert.equal(visibleIds.includes('ho_batch_child'), false);
  assert.equal(visibleIds.includes('arch_plain'), false);

  // Explicitly toggling collapsed sections open reveals their tasks
  const toggledRes = buildTaskBucketRows({
    tasks,
    timeScope: 'all',
    statusFilter: 'all',
    filters: DEFAULT_TASK_FILTER_STATE,
    query: '',
    collapsedSections: { shelved: false, splitTrack: false, history: false, handedOff: false },
    doneExpanded: false,
    now,
  });
  const toggledIds = toggledRes.visibleTasks.map(t => t.id);
  assert.equal(toggledIds.includes('sh1'), true);
  assert.equal(toggledIds.includes('sp1'), true);
  assert.equal(toggledIds.includes('dn1'), true);
  assert.equal(toggledIds.includes('fl1'), true);
  assert.equal(toggledIds.includes('ho1'), true);

  // Search auto-expands splitTrack, autoTasks, history, handedOff
  const searchRes = buildTaskBucketRows({
    tasks,
    timeScope: 'all',
    statusFilter: 'all',
    filters: DEFAULT_TASK_FILTER_STATE,
    query: '转交',
    collapsedSections: {},
    doneExpanded: false,
    now,
  });
  assert.equal(searchRes.visibleTasks.some(t => t.id === 'ho1'), true);

  // Running/attention automation task auto-expands autoTasks and formats title like Desktop
  const autoActiveTasks: MobileTaskSummary[] = [
    mkTask({ id: 'auto_tsk_run', title: '自动同步', status: 'running' }),
    mkTask({ id: 'auto_tsk_rev', title: '自动验收', status: 'review', sourceLabel: '自动化' }),
    mkTask({ id: 'dn_only', title: '已完成', status: 'done' }),
  ];
  const autoRes = buildTaskBucketRows({
    tasks: autoActiveTasks,
    timeScope: 'all',
    statusFilter: 'all',
    filters: DEFAULT_TASK_FILTER_STATE,
    query: '',
    collapsedSections: {},
    doneExpanded: false,
    now,
  });
  const autoSections = autoRes.rows.filter(r => r.type === 'section');
  // Empty 待派发 0 is still shown when no narrow filter/search is active
  const inboxSec = autoSections.find(s => s.sectionId === 'inbox');
  assert.ok(inboxSec);
  assert.equal(inboxSec.title, '待派发');
  assert.equal(inboxSec.count, 0);

  const autoSec = autoSections.find(s => s.sectionId === 'autoTasks');
  assert.ok(autoSec);
  assert.equal(autoSec.title, '自动化任务 · 1 运行中 · 1 待处理');
  assert.equal(autoSec.collapsed, false);

  // History-only tasks auto-expand 已完成与异常
  const historyOnlyRes = buildTaskBucketRows({
    tasks: [mkTask({ id: 'only_done', title: '唯一完成项', status: 'done' })],
    timeScope: 'all',
    statusFilter: 'all',
    filters: DEFAULT_TASK_FILTER_STATE,
    query: '',
    collapsedSections: {},
    doneExpanded: false,
    now,
  });
  assert.equal(historyOnlyRes.visibleTasks.some(t => t.id === 'only_done'), true);

  // 2. Week scope still creates overdue + day-by-day sub-buckets (今天 / 明天 / 12-21 周一)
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

test('buildTaskBucketRows puts starred tasks of any status exclusively in top 收藏 section', () => {
  const now = new Date(2026, 11, 19, 10, 0, 0);
  const tasks: MobileTaskSummary[] = [
    mkTask({ id: 'st_done', title: '收藏已完成', status: 'done', starred: true }),
    mkTask({ id: 'st_shelved', title: '收藏搁置', status: 'shelved', starred: true }),
    mkTask({ id: 'st_arch', title: '收藏归档', status: 'archived', starred: true }),
    mkTask({ id: 'st_ho', title: '收藏已转交', status: 'archived', handedOffTo: '张三', starred: true }),
    mkTask({ id: 'st_inbox', title: '收藏待派发', status: 'inbox', starred: true }),
    mkTask({ id: 'st_auto', title: 'auto_tsk_star', status: 'done', sourceLabel: '自动化', starred: true }),
    mkTask({ id: 'in_norm', title: '普通待派发', status: 'inbox' }),
    mkTask({ id: 'dn_norm', title: '普通已完成', status: 'done' }),
  ];

  const res = buildTaskBucketRows({
    tasks,
    timeScope: 'all',
    statusFilter: 'all',
    filters: DEFAULT_TASK_FILTER_STATE,
    query: '',
    collapsedSections: {},
    doneExpanded: false,
    now,
  });

  const sections = res.rows.filter(r => r.type === 'section');
  assert.deepEqual(
    sections.map(s => [s.sectionId, s.title, s.count, s.collapsed, s.dotColor]),
    [
      ['starred', '收藏', 6, false, DESKTOP_GROUP_DOT_COLORS.starred],
      ['inbox', '待派发', 1, false, DESKTOP_GROUP_DOT_COLORS.inbox],
      ['history', '已完成与异常', 1, true, DESKTOP_GROUP_DOT_COLORS.history],
    ],
  );

  // Every starred task appears once in starred section and nowhere else
  const taskRows = res.rows.filter(r => r.type === 'task');
  const starredRowIds = taskRows.filter(r => r.sectionId === 'starred').map(r => r.task.id);
  assert.equal(starredRowIds.length, 6);
  for (const id of ['st_done', 'st_shelved', 'st_arch', 'st_ho', 'st_inbox', 'st_auto']) {
    assert.equal(starredRowIds.includes(id), true);
    assert.equal(taskRows.filter(r => r.task.id === id).length, 1);
  }
  // totalActiveCount still includes the active starred inbox task + normal inbox task
  assert.equal(res.totalActiveCount, 2);
});
