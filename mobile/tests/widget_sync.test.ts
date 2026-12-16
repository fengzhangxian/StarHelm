import assert from 'node:assert/strict';
import test from 'node:test';
import { parseDueMeta, projectWidgetItems } from '../src/widget/widgetSync.ts';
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
