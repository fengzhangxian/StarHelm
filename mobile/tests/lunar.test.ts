import assert from 'node:assert/strict';
import test from 'node:test';
import {
  getCalendarDayMeta,
  getSolarTermForDay,
  getStatutoryRestType,
} from '../src/utils/lunar.ts';

test('getStatutoryRestType matches 2025-2026 State Council holiday & makeup workday schedule', () => {
  assert.equal(getStatutoryRestType('2025-01-01'), 'off');
  assert.equal(getStatutoryRestType('2025-01-26'), 'work');
  assert.equal(getStatutoryRestType('2025-10-08'), 'off');
  assert.equal(getStatutoryRestType('2025-10-11'), 'work');

  assert.equal(getStatutoryRestType('2026-01-01'), 'off');
  assert.equal(getStatutoryRestType('2026-01-04'), 'work');
  assert.equal(getStatutoryRestType('2026-02-14'), 'work');
  assert.equal(getStatutoryRestType('2026-02-17'), 'off');
  assert.equal(getStatutoryRestType('2026-02-28'), 'work');
  assert.equal(getStatutoryRestType('2026-05-01'), 'off');
  assert.equal(getStatutoryRestType('2026-05-09'), 'work');
  assert.equal(getStatutoryRestType('2026-10-01'), 'off');
  assert.equal(getStatutoryRestType('2026-10-10'), 'work');
  assert.equal(getStatutoryRestType('2026-03-15'), '');
});

test('getSolarTermForDay computes 24 solar terms including 2026 Mangzhong midnight override', () => {
  assert.equal(getSolarTermForDay(2026, 4, 5), '清明');
  assert.equal(getSolarTermForDay(2026, 6, 5), '芒种');
  assert.equal(getSolarTermForDay(2026, 6, 6), '');
  assert.equal(getSolarTermForDay(2026, 12, 22), '冬至');
});

test('getCalendarDayMeta returns holidays, festivals, solar terms, lunar dates, and rest badges', () => {
  const newYear = getCalendarDayMeta(new Date(2026, 0, 1), '2026-01-01');
  assert.equal(newYear.label, '元旦');
  assert.equal(newYear.kind, 'holiday');
  assert.equal(newYear.restType, 'off');

  const eve2026 = getCalendarDayMeta(new Date(2026, 1, 16), '2026-02-16');
  assert.equal(eve2026.label, '除夕');
  assert.equal(eve2026.kind, 'holiday');
  assert.equal(eve2026.restType, 'off');

  const springFest2026 = getCalendarDayMeta(new Date(2026, 1, 17), '2026-02-17');
  assert.equal(springFest2026.label, '春节');
  assert.equal(springFest2026.kind, 'holiday');
  assert.equal(springFest2026.restType, 'off');

  const qingming = getCalendarDayMeta(new Date(2026, 3, 5), '2026-04-05');
  assert.equal(qingming.label, '清明');
  assert.equal(qingming.kind, 'holiday');
  assert.equal(qingming.restType, 'off');

  const xmas = getCalendarDayMeta(new Date(2026, 11, 25), '2026-12-25');
  assert.equal(xmas.label, '圣诞节');
  assert.equal(xmas.kind, 'festival');
  assert.ok(xmas.lunarFull.length > 0);
});
