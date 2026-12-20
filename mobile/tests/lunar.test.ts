import assert from 'node:assert/strict';
import test from 'node:test';
import {
  getCalendarDayMeta,
  getDynamicStatutoryDays,
  getSolarTermForDay,
  getStatutoryRestType,
  setDynamicStatutoryDays,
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
  assert.equal(xmas.lunarFull, '十一月十七');

  // Regression guard for Android Hermes (no ICU u-ca-chinese): pure bitmask lunar must stay exact
  const dongyue = getCalendarDayMeta(new Date(2026, 11, 9), '2026-12-09');
  assert.equal(dongyue.label, '冬月');
  assert.equal(dongyue.lunarFull, '十一月初一');

  const dec19 = getCalendarDayMeta(new Date(2026, 11, 19), '2026-12-19');
  assert.equal(dec19.label, '十一');
  assert.equal(dec19.lunarFull, '十一月十一');

  const jan1_2027 = getCalendarDayMeta(new Date(2027, 0, 1), '2027-01-01');
  assert.equal(jan1_2027.label, '元旦');
  assert.equal(jan1_2027.lunarFull, '十一月廿四');

  // Official GB/T 33661-2017 (Purple Mountain Observatory): 2027 CNY is 2027-02-06 (2026 腊月小, no 大年三十)
  const eve2027 = getCalendarDayMeta(new Date(2027, 1, 5), '2027-02-05');
  assert.equal(eve2027.label, '除夕');
  const spring2027 = getCalendarDayMeta(new Date(2027, 1, 6), '2027-02-06');
  assert.equal(spring2027.label, '春节');
});

test('setDynamicStatutoryDays overlays future years while preserving 2025-2026 fallback and clearing cache', () => {
  // Warm cache for 2027-01-01 before applying dynamic statutory days
  assert.equal(getCalendarDayMeta(new Date(2027, 0, 1), '2027-01-01').restType, '');

  try {
    setDynamicStatutoryDays({
      '2027-01-01': 'off',
      '2027-01-04': 'work',
      'not-a-date': 'off',
      '2027-01-05': 'unknown',
    });

    assert.equal(getStatutoryRestType('2027-01-01'), 'off');
    assert.equal(getStatutoryRestType('2027-01-04'), 'work');
    assert.equal(getStatutoryRestType('2027-01-05'), '');

    // Day-meta cache must be invalidated so updated restType is returned immediately
    const jan1 = getCalendarDayMeta(new Date(2027, 0, 1), '2027-01-01');
    assert.equal(jan1.label, '元旦');
    assert.equal(jan1.restType, 'off');
    const jan4 = getCalendarDayMeta(new Date(2027, 0, 4), '2027-01-04');
    assert.equal(jan4.restType, 'work');

    // Built-in 2025-2026 fallback must remain intact
    assert.equal(getStatutoryRestType('2025-01-01'), 'off');
    assert.equal(getStatutoryRestType('2026-01-04'), 'work');
    assert.equal(getStatutoryRestType('2026-10-01'), 'off');

    // Shallow copy check
    const copy = getDynamicStatutoryDays();
    assert.deepEqual(copy, { '2027-01-01': 'off', '2027-01-04': 'work' });
    copy['2027-01-01'] = 'work';
    assert.equal(getStatutoryRestType('2027-01-01'), 'off');
  } finally {
    setDynamicStatutoryDays(null);
  }

  assert.equal(getStatutoryRestType('2027-01-01'), '');
  assert.equal(getStatutoryRestType('2026-01-01'), 'off');
});
