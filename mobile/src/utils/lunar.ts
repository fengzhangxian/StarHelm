// Chinese Lunar Calendar, 24 Solar Terms, Festivals & Statutory Holiday Engine
// Ported from StarHelm Desktop Widget (ui/widget.js) — Zero external dependencies, cached.

export type CalendarDayKind = 'holiday' | 'festival' | 'term' | 'lunar-month' | 'lunar';
export type CalendarRestType = 'off' | 'work' | '';

export interface CalendarDayMeta {
  label: string;
  kind: CalendarDayKind;
  restType: CalendarRestType;
  lunarFull: string;
  solarTerm: string;
}

const SOLAR_TERM_NAMES = [
  '小寒', '大寒', '立春', '雨水', '惊蛰', '春分',
  '清明', '谷雨', '立夏', '小满', '芒种', '夏至',
  '小暑', '大暑', '立秋', '处暑', '白露', '秋分',
  '寒露', '霜降', '立冬', '小雪', '大雪', '冬至',
] as const;

const SOLAR_TERM_OFFSETS = [
  0, 21208, 42467, 63836, 85337, 107014,
  128867, 150921, 173149, 195551, 218072, 240693,
  263343, 285989, 308563, 331033, 353350, 375494,
  397447, 419210, 440795, 462224, 483532, 504758,
] as const;

const LUNAR_MONTH_CN = [
  '', '正月', '二月', '三月', '四月', '五月', '六月',
  '七月', '八月', '九月', '十月', '十一月', '腊月',
] as const;

const LUNAR_DAY_CN = [
  '', '初一', '初二', '初三', '初四', '初五', '初六', '初七', '初八', '初九', '初十',
  '十一', '十二', '十三', '十四', '十五', '十六', '十七', '十八', '十九', '二十',
  '廿一', '廿二', '廿三', '廿四', '廿五', '廿六', '廿七', '廿八', '廿九', '三十',
] as const;

const SOLAR_HOLIDAYS_MAJOR: Record<string, string> = {
  '01-01': '元旦',
  '05-01': '劳动节',
  '10-01': '国庆节',
};

const SOLAR_FESTIVALS: Record<string, string> = {
  '02-14': '情人节',
  '03-08': '妇女节',
  '04-01': '愚人节',
  '05-04': '青年节',
  '06-01': '儿童节',
  '07-01': '建党节',
  '08-01': '建军节',
  '09-10': '教师节',
  '12-24': '平安夜',
  '12-25': '圣诞节',
};

const LUNAR_HOLIDAYS_MAJOR: Record<string, string> = {
  '正月-1': '春节',
  '五月-5': '端午',
  '八月-15': '中秋',
};

const LUNAR_FESTIVALS: Record<string, string> = {
  '正月-15': '元宵',
  '二月-2': '龙抬头',
  '七月-7': '七夕',
  '七月-15': '中元',
  '九月-9': '重阳',
  '腊月-8': '腊八',
  '腊月-23': '小年',
};

function pad2(n: number): string {
  return String(n).padStart(2, '0');
}

function formatYMD(d: Date): string {
  return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}`;
}

function addDays(d: Date, delta: number): Date {
  const n = new Date(d.getFullYear(), d.getMonth(), d.getDate(), 12, 0, 0, 0);
  n.setDate(n.getDate() + delta);
  return n;
}

// China State Council statutory holidays ('off') & makeup workdays ('work') for 2025-2026
const CN_STATUTORY_DAYS: Record<string, Exclude<CalendarRestType, ''>> = (() => {
  const m: Record<string, Exclude<CalendarRestType, ''>> = Object.create(null);
  const mark = (arr: string[], kind: Exclude<CalendarRestType, ''>) => {
    for (const d of arr) m[d] = kind;
  };
  const range = (y: number, mo: number, d1: number, d2: number, kind: Exclude<CalendarRestType, ''>) => {
    for (let d = d1; d <= d2; d++) m[`${y}-${pad2(mo)}-${pad2(d)}`] = kind;
  };
  // 2025 State Council schedule
  mark(['2025-01-01'], 'off');
  range(2025, 1, 28, 31, 'off');
  range(2025, 2, 1, 4, 'off');
  mark(['2025-01-26', '2025-02-08'], 'work');
  range(2025, 4, 4, 6, 'off');
  range(2025, 5, 1, 5, 'off');
  mark(['2025-04-27'], 'work');
  mark(['2025-05-31', '2025-06-01', '2025-06-02'], 'off');
  range(2025, 10, 1, 8, 'off');
  mark(['2025-09-28', '2025-10-11'], 'work');
  // 2026 official State Council schedule
  range(2026, 1, 1, 3, 'off');
  mark(['2026-01-04'], 'work');
  range(2026, 2, 15, 23, 'off');
  mark(['2026-02-14', '2026-02-28'], 'work');
  range(2026, 4, 4, 6, 'off');
  range(2026, 5, 1, 5, 'off');
  mark(['2026-05-09'], 'work');
  range(2026, 6, 19, 21, 'off');
  range(2026, 9, 25, 27, 'off');
  range(2026, 10, 1, 7, 'off');
  mark(['2026-09-20', '2026-10-10'], 'work');
  return m;
})();

// Astronomical midnight-CST corrections for solar terms near 23:45-00:15 Beijing Time
const SOLAR_TERM_OVERRIDES: Record<string, Record<string, string>> = {
  '2026': { '06-05': '芒种', '06-06': '' },
};

// 1900-2100 Chinese Lunar bitmask table (zero Intl/ICU dependency — 100% accurate on Android Hermes).
// Bits 0..3: leap month (1..12, 0 if none); bit 16: leap month has 30 days;
// bits 15..4: normal months 1..12 length (1=30 days, 0=29 days; month 1 = bit 15).
const LUNAR_START_UTC_MS = Date.UTC(1900, 0, 31); // 1900-01-31 = Lunar 1900 正月初一
const LUNAR_INFO: readonly number[] = [
  0x04bd8, 0x04ae0, 0x0a570, 0x054d5, 0x0d260, 0x0d950, 0x16554, 0x056a0, 0x09ad0, 0x055d2,
  0x04ae0, 0x0a5b6, 0x0a4d0, 0x0d250, 0x1d255, 0x0b540, 0x0d6a0, 0x18da3, 0x095b0, 0x14977,
  0x04970, 0x0a4b0, 0x1b0b6, 0x06a50, 0x06d40, 0x1ab54, 0x02b60, 0x09570, 0x052f2, 0x04970,
  0x06566, 0x0d4a0, 0x0ea50, 0x16a95, 0x05ad0, 0x02b60, 0x186e3, 0x092e0, 0x1c8d7, 0x0c950,
  0x0d4a0, 0x1d8a6, 0x0b550, 0x056a0, 0x1a5b4, 0x025d0, 0x092d0, 0x0d2b2, 0x0a950, 0x0b557,
  0x06ca0, 0x0b550, 0x15355, 0x04db0, 0x025b0, 0x18573, 0x052b0, 0x0a9a8, 0x0e950, 0x06aa0,
  0x0aea6, 0x0ab50, 0x04b60, 0x0aae4, 0x0a570, 0x05260, 0x0f263, 0x0d950, 0x05b57, 0x056a0,
  0x096d0, 0x04dd5, 0x04ad0, 0x0a4d0, 0x0d4d4, 0x0d250, 0x0d558, 0x0b540, 0x0b6a0, 0x195a6,
  0x095b0, 0x049b0, 0x0a974, 0x0a4b0, 0x0b27a, 0x06a50, 0x06d40, 0x1ad47, 0x0ab60, 0x09570,
  0x04af5, 0x04970, 0x064b0, 0x074a3, 0x0ea50, 0x06b58, 0x05ac0, 0x0ab60, 0x096e5, 0x092e0,
  0x0c960, 0x0d954, 0x0d4a0, 0x0da50, 0x07552, 0x056a0, 0x0abb7, 0x025d0, 0x092d0, 0x0cab5,
  0x0a950, 0x0b4a0, 0x0bca4, 0x0ad50, 0x055d9, 0x04ba0, 0x0a5b0, 0x15176, 0x05270, 0x0a930,
  0x07954, 0x06aa0, 0x0ad50, 0x05b52, 0x04b60, 0x0a6e6, 0x0a4e0, 0x0d260, 0x0ea65, 0x0d520,
  0x0daa0, 0x076a3, 0x096d0, 0x04afb, 0x04ad0, 0x0a4d0, 0x1d0b6, 0x0d250, 0x0d520, 0x0dd45,
  0x0b5a0, 0x056d0, 0x055b2, 0x049b0, 0x0a577, 0x0a4b0, 0x0aa50, 0x1b255, 0x06d20, 0x0ada0,
  0x14b63, 0x09370, 0x049f8, 0x04970, 0x064b0, 0x168a6, 0x0ea50, 0x06b20, 0x1a6c4, 0x0aae0,
  0x092e0, 0x0d2e3, 0x0c960, 0x0d557, 0x0d4a0, 0x0da50, 0x05d55, 0x056a0, 0x0a6d0, 0x055d4,
  0x092d0, 0x0a9b8, 0x0a950, 0x0b4a0, 0x0b6a6, 0x0ad50, 0x055a0, 0x0aba4, 0x0a5b0, 0x052b0,
  0x0b273, 0x06930, 0x07337, 0x06aa0, 0x0ad50, 0x14b55, 0x04b60, 0x0a570, 0x054e4, 0x0d160,
  0x0e968, 0x0d520, 0x0daa0, 0x16aa6, 0x056d0, 0x04ae0, 0x0a9d4, 0x0a2d0, 0x0d150, 0x0f252,
  0x0d520,
];

const _solarTermYearCache = new Map<number, Record<string, string>>();
const _calDayMetaCache = new Map<string, CalendarDayMeta>();
const SOLAR_TERM_CACHE_CAP = 32;
const CAL_DAY_META_CACHE_CAP = 512;
const YMD_KEY_RE = /^\d{4}-\d{2}-\d{2}$/;
let dynamicStatutoryDays: Record<string, Exclude<CalendarRestType, ''>> = Object.create(null);

function daysFromCivil(y: number, m: number, d: number): number {
  const yr = m <= 2 ? y - 1 : y;
  const era = Math.floor(yr >= 0 ? yr / 400 : (yr - 399) / 400);
  const yoe = yr - era * 400;
  const mp = m > 2 ? m - 3 : m + 9;
  const doy = Math.floor((153 * mp + 2) / 5) + d - 1;
  const doe = yoe * 365 + Math.floor(yoe / 4) - Math.floor(yoe / 100) + doy;
  return era * 146097 + doe - 719468;
}

const LUNAR_START_CIVIL_DAY = daysFromCivil(1900, 1, 31);

export function setDynamicStatutoryDays(map?: Record<string, string> | null): void {
  const next: Record<string, Exclude<CalendarRestType, ''>> = Object.create(null);
  if (map && typeof map === 'object') {
    for (const [rawKey, rawVal] of Object.entries(map)) {
      const key = rawKey.trim();
      if (!YMD_KEY_RE.test(key)) continue;
      if (rawVal === 'off' || rawVal === 'work') {
        next[key] = rawVal;
      }
    }
  }
  dynamicStatutoryDays = next;
  _calDayMetaCache.clear();
}

export function getDynamicStatutoryDays(): Record<string, 'off' | 'work'> {
  return Object.assign({}, dynamicStatutoryDays);
}

function lunarYearDays(idx: number): number {
  const info = LUNAR_INFO[idx];
  let sum = 348; // 12 * 29
  for (let bit = 0x8000; bit > 0x8; bit >>= 1) {
    if (info & bit) sum += 1;
  }
  const leap = info & 0xf;
  if (leap) sum += (info & 0x10000) ? 30 : 29;
  return sum;
}

// 202-entry prefix-sum table (cumulative days before lunar year 1900 + idx) for O(1) lookup
const LUNAR_YEAR_CUMULATIVE = (() => {
  const arr = new Int32Array(LUNAR_INFO.length + 1);
  for (let i = 0; i < LUNAR_INFO.length; i++) {
    arr[i + 1] = arr[i] + lunarYearDays(i);
  }
  return arr;
})();
const LUNAR_TOTAL_SPAN_DAYS = LUNAR_YEAR_CUMULATIVE[LUNAR_INFO.length];

export function getStatutoryRestType(ymd: string): CalendarRestType {
  return dynamicStatutoryDays[ymd] || CN_STATUTORY_DAYS[ymd] || '';
}

export function getSolarTermForDay(year: number, month1: number, day: number): string {
  let yearMap = _solarTermYearCache.get(year);
  if (yearMap) {
    _solarTermYearCache.delete(year);
    _solarTermYearCache.set(year, yearMap);
  } else {
    yearMap = Object.create(null) as Record<string, string>;
    for (let i = 0; i < 24; i++) {
      const ms = 31556925974.7 * (year - 1900) + SOLAR_TERM_OFFSETS[i] * 60000 + Date.UTC(1900, 0, 6, 2, 5);
      const dt = new Date(ms);
      const m1 = Math.floor(i / 2) + 1;
      yearMap[`${pad2(m1)}-${pad2(dt.getUTCDate())}`] = SOLAR_TERM_NAMES[i];
    }
    const ov = SOLAR_TERM_OVERRIDES[String(year)];
    if (ov) {
      for (const [k, v] of Object.entries(ov)) {
        if (v) yearMap[k] = v;
        else delete yearMap[k];
      }
    }
    if (_solarTermYearCache.size >= SOLAR_TERM_CACHE_CAP) {
      const oldest = _solarTermYearCache.keys().next().value;
      if (oldest !== undefined) _solarTermYearCache.delete(oldest);
    }
    _solarTermYearCache.set(year, yearMap);
  }
  return yearMap[`${pad2(month1)}-${pad2(day)}`] || '';
}

function getRawLunarPartsFromOffset(dayOffset: number): { month: string; dayNum: number } | null {
  if (dayOffset < 0 || dayOffset >= LUNAR_TOTAL_SPAN_DAYS) return null;
  const maxIdx = LUNAR_INFO.length - 1;
  let idx = Math.floor(dayOffset / 365.2422);
  if (idx < 0) idx = 0;
  else if (idx > maxIdx) idx = maxIdx;
  while (idx < maxIdx && dayOffset >= LUNAR_YEAR_CUMULATIVE[idx + 1]) idx++;
  while (idx > 0 && dayOffset < LUNAR_YEAR_CUMULATIVE[idx]) idx--;
  let offset = dayOffset - LUNAR_YEAR_CUMULATIVE[idx];
  const info = LUNAR_INFO[idx];
  const leap = info & 0xf;
  let isLeap = false;
  let lm = 1;
  for (; lm <= 12; lm++) {
    const md = (info & (0x8000 >> (lm - 1))) ? 30 : 29;
    if (offset < md) break;
    offset -= md;
    if (leap === lm) {
      const lmd = (info & 0x10000) ? 30 : 29;
      if (offset < lmd) {
        isLeap = true;
        break;
      }
      offset -= lmd;
    }
  }
  const baseMonth = LUNAR_MONTH_CN[lm] || `${lm}月`;
  const month = isLeap ? `闰${baseMonth}` : baseMonth;
  return { month, dayNum: offset + 1 };
}

export function getCalendarDayMeta(dateObj: Date, ymd?: string): CalendarDayMeta {
  const key = ymd || formatYMD(dateObj);
  const cached = _calDayMetaCache.get(key);
  if (cached) {
    _calDayMetaCache.delete(key);
    _calDayMetaCache.set(key, cached);
    return cached;
  }

  const y = dateObj.getFullYear();
  const m1 = dateObj.getMonth() + 1;
  const d = dateObj.getDate();
  const md = `${pad2(m1)}-${pad2(d)}`;
  const restType = getStatutoryRestType(key);
  const solarTerm = getSolarTermForDay(y, m1, d);
  const dayOffset = daysFromCivil(y, m1, d) - LUNAR_START_CIVIL_DAY;
  const lunar = getRawLunarPartsFromOffset(dayOffset);

  let lunarMonth = '';
  let lunarDay = '';
  let lunarFull = '';
  let isEve = false;
  let lunarKey = '';
  if (lunar) {
    lunarMonth = lunar.month === '十一月' ? '冬月' : lunar.month;
    lunarDay = LUNAR_DAY_CN[lunar.dayNum] || String(lunar.dayNum);
    lunarFull = `${lunar.month}${lunarDay}`;
    lunarKey = `${lunar.month}-${lunar.dayNum}`;
    if (lunar.month === '腊月' && lunar.dayNum >= 29) {
      const tom = getRawLunarPartsFromOffset(dayOffset + 1);
      if (tom && tom.month === '正月' && tom.dayNum === 1) isEve = true;
    }
  }

  let label = '';
  let kind: CalendarDayKind = 'lunar';
  if (isEve) {
    label = '除夕';
    kind = 'holiday';
  } else if (LUNAR_HOLIDAYS_MAJOR[lunarKey]) {
    label = LUNAR_HOLIDAYS_MAJOR[lunarKey];
    kind = 'holiday';
  } else if (SOLAR_HOLIDAYS_MAJOR[md]) {
    label = SOLAR_HOLIDAYS_MAJOR[md];
    kind = 'holiday';
  } else if (solarTerm === '清明') {
    label = '清明';
    kind = 'holiday';
  } else if (LUNAR_FESTIVALS[lunarKey]) {
    label = LUNAR_FESTIVALS[lunarKey];
    kind = 'festival';
  } else if (SOLAR_FESTIVALS[md]) {
    label = SOLAR_FESTIVALS[md];
    kind = 'festival';
  } else if (solarTerm) {
    label = solarTerm;
    kind = 'term';
  } else if (lunar && lunar.dayNum === 1) {
    label = lunarMonth;
    kind = 'lunar-month';
  } else if (lunarDay) {
    label = lunarDay;
    kind = 'lunar';
  }

  const meta: CalendarDayMeta = { label, kind, restType, lunarFull, solarTerm };
  if (_calDayMetaCache.size >= CAL_DAY_META_CACHE_CAP) {
    const oldest = _calDayMetaCache.keys().next().value;
    if (oldest !== undefined) _calDayMetaCache.delete(oldest);
  }
  _calDayMetaCache.set(key, meta);
  return meta;
}
