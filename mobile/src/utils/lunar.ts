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

let _lunarFmt: Intl.DateTimeFormat | null = null;
try {
  _lunarFmt = new Intl.DateTimeFormat('zh-CN-u-ca-chinese', { month: 'long', day: 'numeric' });
} catch {
  _lunarFmt = null;
}

const _solarTermYearCache = new Map<number, Record<string, string>>();
const _calDayMetaCache = new Map<string, CalendarDayMeta>();

function normalizeLunarMonth(raw: string): string {
  const s = raw.trim();
  if (!s) return '';
  if (s === '一月') return '正月';
  if (s === '十二月') return '腊月';
  if (s === '冬月') return '十一月';
  const leapNum = s.match(/^闰(\d{1,2})月?$/);
  if (leapNum) {
    const idx = Number(leapNum[1]);
    if (idx >= 1 && idx <= 12) return `闰${LUNAR_MONTH_CN[idx]}`;
  }
  const numOnly = s.match(/^(\d{1,2})月?$/);
  if (numOnly) {
    const idx = Number(numOnly[1]);
    if (idx >= 1 && idx <= 12) return LUNAR_MONTH_CN[idx];
  }
  return s;
}

export function getStatutoryRestType(ymd: string): CalendarRestType {
  return CN_STATUTORY_DAYS[ymd] || '';
}

export function getSolarTermForDay(year: number, month1: number, day: number): string {
  let yearMap = _solarTermYearCache.get(year);
  if (!yearMap) {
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
    if (_solarTermYearCache.size > 16) _solarTermYearCache.clear();
    _solarTermYearCache.set(year, yearMap);
  }
  return yearMap[`${pad2(month1)}-${pad2(day)}`] || '';
}

function getRawLunarParts(dateObj: Date): { month: string; dayNum: number } | null {
  if (!_lunarFmt) return null;
  try {
    const noon = new Date(dateObj.getFullYear(), dateObj.getMonth(), dateObj.getDate(), 12, 0, 0);
    const parts = _lunarFmt.formatToParts(noon);
    let month = '';
    let dayNum = 0;
    for (let i = 0; i < parts.length; i++) {
      if (parts[i].type === 'month') month = normalizeLunarMonth(parts[i].value);
      else if (parts[i].type === 'day') dayNum = parseInt(parts[i].value, 10) || 0;
    }
    if (!month || !dayNum) return null;
    return { month, dayNum };
  } catch {
    return null;
  }
}

export function getCalendarDayMeta(dateObj: Date, ymd?: string): CalendarDayMeta {
  const key = ymd || formatYMD(dateObj);
  const cached = _calDayMetaCache.get(key);
  if (cached) return cached;

  const y = dateObj.getFullYear();
  const m1 = dateObj.getMonth() + 1;
  const d = dateObj.getDate();
  const md = `${pad2(m1)}-${pad2(d)}`;
  const restType = getStatutoryRestType(key);
  const solarTerm = getSolarTermForDay(y, m1, d);
  const lunar = getRawLunarParts(dateObj);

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
      const tom = getRawLunarParts(addDays(dateObj, 1));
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
  if (_calDayMetaCache.size > 400) _calDayMetaCache.clear();
  _calDayMetaCache.set(key, meta);
  return meta;
}
