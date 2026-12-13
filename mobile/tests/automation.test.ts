import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import {
  buildAutoAdvSummary,
  cloneAutomationRule,
  computeAutoSchedulePreview,
  createBlankAutomationRule,
  formatAutoTriggerSummary,
  normalizeRuleForCompare,
  parseCronField,
  validateAutomationDraft,
} from '../src/utils/automationHelpers.ts';

describe('automationHelpers', () => {
  it('parses standard 5-field cron expressions and handles 7 as Sunday', () => {
    const dow = parseCronField('1-5,7', 0, 6, true);
    assert.equal(dow.error, undefined);
    assert.deepEqual([...dow.set!].sort((a, b) => a - b), [0, 1, 2, 3, 4, 5]);

    const bad = parseCronField('*/0', 0, 59, false);
    assert.ok(bad.error);
  });

  it('computes next 3 runs for cron, interval, daily, weekly, event, and manual', () => {
    // Fixed Wednesday 2026-12-16 08:30 local time
    const now = new Date(2026, 11, 16, 8, 30, 0, 0);

    const cronPv = computeAutoSchedulePreview({ kind: 'cron', cronExpr: '0 9 * * 1-5' }, now);
    assert.equal(cronPv.ok, true);
    assert.equal(cronPv.human, '工作日 09:00 执行');
    assert.equal(cronPv.nextRuns?.length, 3);
    assert.match(cronPv.nextRuns![0], /^12-16 周三 09:00$/);
    assert.match(cronPv.nextRuns![1], /^12-17 周四 09:00$/);
    assert.match(cronPv.nextRuns![2], /^12-18 周五 09:00$/);

    const intPv = computeAutoSchedulePreview({ kind: 'interval', intervalMinutes: 120 }, now);
    assert.equal(intPv.ok, true);
    assert.equal(intPv.human, '每隔 2 小时循环执行');
    assert.equal(intPv.nextRuns?.length, 3);

    const dailyPv = computeAutoSchedulePreview({ kind: 'daily', timeOfDay: '08:00' }, now);
    assert.equal(dailyPv.ok, true);
    assert.match(dailyPv.nextRuns![0], /^12-17 周四 08:00$/);

    const weeklyPv = computeAutoSchedulePreview({ kind: 'weekly', timeOfDay: '17:00', weekdays: [5] }, now);
    assert.equal(weeklyPv.ok, true);
    assert.equal(weeklyPv.human, '每周五 17:00 执行');
    assert.match(weeklyPv.nextRuns![0], /^12-18 周五 17:00$/);

    const evPv = computeAutoSchedulePreview({ kind: 'event', eventKind: 'task_failed' }, now);
    assert.equal(evPv.ok, true);
    assert.equal(evPv.human, '任意任务执行失败时自动触发');

    const manPv = computeAutoSchedulePreview({ kind: 'manual' }, now);
    assert.equal(manPv.ok, true);
    assert.deepEqual(manPv.nextRuns, []);
  });

  it('rejects invalid cron, daily time, and empty weekly weekdays', () => {
    assert.equal(computeAutoSchedulePreview({ kind: 'cron', cronExpr: '0 9 *' }).ok, false);
    assert.equal(computeAutoSchedulePreview({ kind: 'daily', timeOfDay: '25:99' }).ok, false);
    assert.equal(computeAutoSchedulePreview({ kind: 'weekly', timeOfDay: '09:00', weekdays: [] }).ok, false);
    assert.equal(computeAutoSchedulePreview({ kind: 'interval', intervalMinutes: 0 }).ok, false);
  });

  it('formats concise trigger summaries and validates drafts', () => {
    assert.equal(formatAutoTriggerSummary({ kind: 'interval', intervalMinutes: 30 }), '每 30 分钟');
    assert.equal(formatAutoTriggerSummary({ kind: 'interval', intervalMinutes: 120 }), '每 2 小时');
    assert.equal(
      formatAutoTriggerSummary({ kind: 'weekly', timeOfDay: '09:00', weekdays: [1, 2, 3, 4, 5] }),
      '工作日 09:00',
    );

    const blank = createBlankAutomationRule('claude');
    assert.equal(validateAutomationDraft(blank), '请填写自动化规则名称');
    blank.name = '每日巡检';
    assert.equal(validateAutomationDraft(blank), '请填写执行提示词（Prompt）');
    blank.prompt = '检查今日报错日志';
    assert.equal(validateAutomationDraft(blank), null);
  });

  it('clones rule cleanly and detects dirty edits', () => {
    const orig = createBlankAutomationRule('orca');
    orig.id = 'auto_1';
    orig.name = '周报生成';
    orig.prompt = '整理 {{week_range}} 周报';
    orig.runCount = 5;
    orig.lastStatus = 'completed';

    const copy = cloneAutomationRule(orig);
    assert.equal(copy.id, '');
    assert.equal(copy.name, '周报生成 (副本)');
    assert.equal(copy.runCount, 0);
    assert.equal(copy.lastStatus, '');
    assert.notEqual(normalizeRuleForCompare(orig), normalizeRuleForCompare(copy));

    assert.match(buildAutoAdvSummary({ ...orig, model: 'claude-sonnet-4-6', isCodeTask: true }), /claude-sonnet-4-6.*记录 Git/);
  });
});
