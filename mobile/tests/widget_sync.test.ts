import assert from 'node:assert/strict';
import test from 'node:test';
import {
  drainWidgetAndOfflineQueues,
  parseDueMeta,
  projectWidgetItems,
  type PendingWidgetAction,
  type StarHelmWidgetBridgeAPI,
} from '../src/widget/widgetSync.ts';
import type { MobileTaskSummary } from '../src/types.ts';

test('parseDueMeta parses Chinese relative due dates with explicit time suffixes', () => {
  const now = new Date(2026, 11, 16, 21, 30, 0, 0);

  const today2359 = parseDueMeta('今日 23:59', now);
  assert.ok(today2359);
  assert.equal(today2359.isToday, true);
  assert.equal(today2359.overdue, false);
  assert.equal(today2359.label, '23:59');

  const today2359Suffix = parseDueMeta('今日 23:59 截止', now);
  assert.ok(today2359Suffix);
  assert.equal(today2359Suffix.isToday, true);
  assert.equal(today2359Suffix.label, '23:59');

  const todayOverdue = parseDueMeta('今天 18:00', now);
  assert.ok(todayOverdue);
  assert.equal(todayOverdue.isToday, true);
  assert.equal(todayOverdue.overdue, true);
  assert.equal(todayOverdue.label, '18:00');

  const tomorrowTime = parseDueMeta('明日 10:30', now);
  assert.ok(tomorrowTime);
  assert.equal(tomorrowTime.isToday, false);
  assert.equal(tomorrowTime.overdue, false);
  assert.equal(tomorrowTime.label, '明天 10:30');

  const pastDate = parseDueMeta('2026-12-15', now);
  assert.ok(pastDate);
  assert.equal(pastDate.isToday, false);
  assert.equal(pastDate.overdue, true);
  assert.equal(pastDate.label, '12-15');

  const nextYearShort = parseDueMeta('01-18', now);
  assert.ok(nextYearShort);
  assert.equal(nextYearShort.ymd, '2027-01-18');
  assert.equal(nextYearShort.overdue, false);
  assert.equal(nextYearShort.isToday, false);
  assert.equal(nextYearShort.label, '2027-01-18');
});

test('projectWidgetItems sets isToday=false for undated backlog tasks and sorts overdue first', () => {
  const now = new Date(2026, 11, 16, 21, 30, 0, 0);
  const ts = '2026-12-16T12:00:00Z';
  const tasks: MobileTaskSummary[] = [
    { id: 't_backlog', title: '技术债', status: 'inbox', source: 'yunxiao', priority: 3, updatedAt: ts, createdAt: ts },
    { id: 't_today', title: '今日任务', status: 'inbox', source: 'dingtalk', priority: 1, dueAt: '今日 23:59', updatedAt: ts, createdAt: ts },
    { id: 't_over', title: '逾期任务', status: 'inbox', source: 'local', priority: 0, dueAt: '2026-12-15', updatedAt: ts, createdAt: ts },
    { id: 't_done', title: '已完成', status: 'done', source: 'local', priority: 5, updatedAt: ts, createdAt: ts },
  ];

  const items = projectWidgetItems(tasks, now);
  assert.equal(items.length, 3);
  assert.equal(items[0].id, 't_over');
  assert.equal(items[0].overdue, true);
  assert.equal(items[0].dueLabel, '12-15');

  const todayItem = items.find(x => x.id === 't_today')!;
  assert.equal(todayItem.isToday, true);
  assert.equal(todayItem.dueLabel, '23:59');

  const backlogItem = items.find(x => x.id === 't_backlog')!;
  assert.equal(backlogItem.isToday, false);
  assert.equal(backlogItem.dueLabel, '');
});

test('projectWidgetItems supports multi-day startAt..dueAt spans, pinned sorting, and up to 15 recent shelved tasks', () => {
  const now = new Date(2026, 11, 20, 10, 0, 0, 0); // 2026-12-20
  const tasks: MobileTaskSummary[] = [
    {
      id: 't_over',
      title: '逾期任务',
      status: 'inbox',
      source: 'local',
      priority: 5,
      dueAt: '2026-12-18',
      updatedAt: '2026-12-18T10:00:00Z',
      createdAt: '2026-12-18T09:00:00Z',
    },
    {
      id: 't_pin',
      title: '置顶跨日任务',
      status: 'inbox',
      source: 'yunxiao',
      priority: 1,
      pinned: true,
      startAt: '2026-12-19',
      dueAt: '2026-12-22',
      updatedAt: '2026-12-19T10:00:00Z',
      createdAt: '2026-12-19T09:00:00Z',
    },
    {
      id: 't_span_future',
      title: '未来跨日任务',
      status: 'running',
      source: 'local',
      priority: 3,
      startAt: '2026-12-21',
      dueAt: '2026-12-25',
      updatedAt: '2026-12-20T08:00:00Z',
      createdAt: '2026-12-20T07:00:00Z',
    },
  ];
  // Add 18 shelved tasks to verify max-15 newest cap
  for (let i = 1; i <= 18; i++) {
    tasks.push({
      id: `sh_${i}`,
      title: `搁置任务 ${i}`,
      status: 'shelved',
      source: 'local',
      priority: 0,
      updatedAt: new Date(Date.UTC(2026, 11, 1, i, 0, 0)).toISOString(),
      createdAt: '2026-12-01T00:00:00Z',
    });
  }

  const items = projectWidgetItems(tasks, now);
  const active = items.filter(x => x.status !== 'shelved');
  const shelved = items.filter(x => x.status === 'shelved');

  assert.equal(active.length, 3);
  assert.equal(active[0].id, 't_pin'); // pinned always first, ahead of overdue!
  assert.equal(active[0].pinned, true);
  assert.equal(active[0].startYmd, '2026-12-19');
  assert.equal(active[0].dueYmd, '2026-12-22');
  assert.equal(active[0].spanLabel, '12-19~12-22');
  assert.equal(active[0].isToday, true); // 2026-12-20 is inside 12-19..12-22
  assert.equal(active[0].isTomorrow, true); // 2026-12-21 is inside 12-19..12-22
  assert.equal(active[0].inNext7Days, true);
  assert.equal(active[0].overdue, false);

  assert.equal(active[1].id, 't_over');
  assert.equal(active[2].id, 't_span_future');
  assert.equal(active[2].isToday, false);
  assert.equal(active[2].isTomorrow, true); // starts 12-21
  assert.equal(active[2].inNext7Days, true);

  assert.equal(shelved.length, 15);
  assert.equal(shelved[0].id, 'sh_18'); // newest updatedAt first
  assert.equal(shelved[14].id, 'sh_4');
});

test('drainWidgetAndOfflineQueues drains all new widget action types and creates with startAt + dispatch', async () => {
  const calls: Array<{ action: string; payload: Record<string, unknown> }> = [];
  let pendingActions: PendingWidgetAction[] = [
    { id: 'a_cmp', taskId: 't_1', action: 'complete', at: 1 },
    { id: 'a_reopen', taskId: 't_2', action: 'reopen', at: 2 },
    { id: 'a_postpone', taskId: '__all__', action: 'postpone_overdue', at: 3 },
    {
      id: 'a_edit',
      taskId: 't_3',
      action: 'edit_task',
      at: 4,
      payload: { priority: 5, due: '2026-12-24', startAt: '2026-12-21' },
    },
    { id: 'a_pin', taskId: 't_4', action: 'toggle_pin', at: 5 },
    { id: 'a_shelve', taskId: 't_5', action: 'shelve', at: 6 },
    { id: 'a_disp1', taskId: 't_6', action: 'dispatch', stationId: 'st_custom', at: 7 },
    { id: 'a_disp2', taskId: 't_7', action: 'dispatch', at: 8 },
    { id: 'a_cancel_draft', taskId: 'widget_cancel_me', action: 'complete', at: 9 },
  ];
  let pendingCreates = [
    {
      id: 'widget_cancel_me',
      title: '已取消的草稿',
      description: '',
      due: '2026-12-20',
      priority: 0,
      createdAt: 10,
    },
    {
      id: 'widget_create_1',
      title: '多日派发任务',
      description: '详细内容',
      startAt: '2026-12-20',
      due: '2026-12-23 18:00',
      priority: 4,
      dispatchAfter: true,
      stationId: 'st_picked',
      createdAt: 11,
    },
  ];

  const fakeBridge: StarHelmWidgetBridgeAPI = {
    async updateTasks() {
      return true;
    },
    async getPendingActions() {
      return JSON.stringify(pendingActions);
    },
    async removePendingActions(keysJson: string) {
      const keys = new Set<string>(JSON.parse(keysJson));
      pendingActions = pendingActions.filter(a => !keys.has(a.id || '') && !keys.has(a.taskId));
      return true;
    },
    async clearPendingActions() {
      pendingActions = [];
      return true;
    },
    async getPendingCreates() {
      return JSON.stringify(pendingCreates);
    },
    async removePendingCreates(idsJson: string) {
      const ids = new Set<string>(JSON.parse(idsJson));
      pendingCreates = pendingCreates.filter(c => !ids.has(c.id));
      return true;
    },
  };

  const fakeClient = {
    async call<T = unknown>(action: string, payload: Record<string, unknown>): Promise<T> {
      calls.push({ action, payload });
      if (action === 'mobile.getTaskDetail') {
        return {
          task: {
            id: payload.taskId,
            title: '原始标题',
            description: '原始描述',
            extraNotes: '保留备注',
            startAt: '',
            due: '2026-12-20',
            priority: 1,
            tags: ['tagA'],
            sourceAssignee: '张三',
            sourceAssigneeId: 'u1',
            progress: 30,
          },
        } as T;
      }
      if (action === 'mobile.createTask') {
        return { task: { id: 'srv_created_99' } } as T;
      }
      return { ok: true } as T;
    },
  };

  const res = await drainWidgetAndOfflineQueues(fakeClient, 'st_default', fakeBridge);
  assert.equal(res.syncedCompletions, 1);
  assert.equal(res.syncedActions, 8);
  assert.equal(res.syncedCreates, 1);
  assert.equal(pendingActions.length, 0);
  assert.equal(pendingCreates.length, 0);

  assert.deepEqual(
    calls.map(c => c.action),
    [
      'mobile.closeTask',
      'mobile.reopenTask',
      'mobile.postponeOverdue',
      'mobile.getTaskDetail',
      'mobile.editTask',
      'mobile.togglePinTask',
      'mobile.shelveTask',
      'mobile.dispatchTask',
      'mobile.dispatchTask',
      'mobile.createTask',
      'mobile.dispatchTask',
    ],
  );

  // Verify edit_task preserved untouched fields while applying new priority/startAt/due
  const editCall = calls.find(c => c.action === 'mobile.editTask')!;
  assert.equal(editCall.payload.title, '原始标题');
  assert.equal(editCall.payload.description, '原始描述');
  assert.equal(editCall.payload.extraNotes, '保留备注');
  assert.deepEqual(editCall.payload.tags, ['tagA']);
  assert.equal(editCall.payload.priority, 5);
  assert.equal(editCall.payload.startAt, '2026-12-21');
  assert.equal(editCall.payload.due, '2026-12-24');

  // Verify shelve reason
  const shelveCall = calls.find(c => c.action === 'mobile.shelveTask')!;
  assert.equal(shelveCall.payload.reason, '小组件搁置');

  // Verify dispatch station resolution (explicit + default + create-and-dispatch with deterministic syncKey)
  const dispCalls = calls.filter(c => c.action === 'mobile.dispatchTask');
  assert.deepEqual(dispCalls[0].payload, { taskId: 't_6', stationId: 'st_custom' });
  assert.deepEqual(dispCalls[1].payload, { taskId: 't_7', stationId: 'st_default' });
  assert.deepEqual(dispCalls[2].payload, {
    taskId: 'srv_created_99',
    syncKey: 'local:mob_widget_create_1',
    stationId: 'st_picked',
  });

  // Verify createTask included startAt + deterministic syncKey and did NOT create the cancelled widget draft
  const createCalls = calls.filter(c => c.action === 'mobile.createTask');
  assert.equal(createCalls.length, 1);
  assert.equal(createCalls[0].payload.startAt, '2026-12-20');
  assert.equal(createCalls[0].payload.due, '2026-12-23 18:00');
  assert.equal(createCalls[0].payload.syncKey, 'local:mob_widget_create_1');
});
