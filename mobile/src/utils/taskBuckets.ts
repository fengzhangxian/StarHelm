import type { MobileTaskSummary } from '../types';

export type TimeScope = 'all' | 'today' | 'tomorrow' | 'week';
export type TaskFilter = 'all' | 'inbox' | 'running' | 'review' | 'shelved' | 'done' | 'other';
export type TaskSortField = 'updated' | 'due' | 'priority' | 'created' | 'title';
export type SortOrder = 'asc' | 'desc';
export type SourceFilter = 'all' | 'local' | 'yunxiao' | 'dingtalk' | 'dida365';

export interface TaskFilterState {
  source: SourceFilter;
  priority: number | null; // null = 全部, 5 | 4 | 3 | 1
  pinnedOnly: boolean;
  overdueOnly: boolean;
  sortBy: TaskSortField;
  sortOrder: SortOrder;
}

export const DEFAULT_TASK_FILTER_STATE: TaskFilterState = {
  source: 'all',
  priority: null,
  pinnedOnly: false,
  overdueOnly: false,
  sortBy: 'updated',
  sortOrder: 'desc',
};

export interface ParsedTaskDate {
  date: Date;
  ymd: string;
  dayOffset: number;
  hasTime: boolean;
  isToday: boolean;
  isTomorrow: boolean;
  inNext7Days: boolean;
  overdue: boolean;
  label: string;
}

export interface TaskDateSpan {
  startYmd: string;
  endYmd: string;
  isMultiDay: boolean;
  startInfo: ParsedTaskDate | null;
  dueInfo: ParsedTaskDate;
  spanLabel: string;
}

export interface TaskDateChip {
  label: string;
  tone: 'err' | 'warn' | 'accent' | 'muted';
  isMultiDay: boolean;
  overdue: boolean;
}

export interface StatusFilterOption {
  id: TaskFilter;
  label: string;
  count: number;
}

export type TaskSectionTone =
  | 'err'
  | 'accent'
  | 'muted'
  | 'done'
  | 'starred'
  | 'shelved'
  | 'attn'
  | 'active'
  | 'inbox'
  | 'split'
  | 'auto'
  | 'history'
  | 'handoff';

export type TaskListRow =
  | {
      type: 'section';
      key: string;
      sectionId: string;
      title: string;
      count: number;
      tone: TaskSectionTone;
      dotColor?: string;
      collapsed: boolean;
      overdueIds?: string[];
    }
  | {
      type: 'task';
      key: string;
      sectionId: string;
      task: MobileTaskSummary;
    };

export const DESKTOP_GROUP_DOT_COLORS = {
  starred: '#f59e0b',
  shelved: '#7c5cff',
  attn: '#b26bff',
  active: '#38bdf8',
  inbox: '#d99b26',
  splitTrack: '#1ea866',
  autoTasks: '#0ea5c6',
  history: '#64748b',
  handedOff: '#38bdf8',
} as const;

export const TIME_SCOPE_OPTIONS: ReadonlyArray<{ id: TimeScope; label: string }> = [
  { id: 'today', label: '今天' },
  { id: 'tomorrow', label: '明天' },
  { id: 'week', label: '最近7天' },
  { id: 'all', label: '所有' },
];

export const STATUS_FILTER_DEFS: ReadonlyArray<{ id: TaskFilter; label: string }> = [
  { id: 'all', label: '全部' },
  { id: 'inbox', label: '待派发' },
  { id: 'running', label: '执行中' },
  { id: 'review', label: '待验收' },
  { id: 'shelved', label: '已搁置' },
  { id: 'done', label: '已完成' },
  { id: 'other', label: '其他' },
];

const WEEKDAYS_SHORT = ['周日', '周一', '周二', '周三', '周四', '周五', '周六'] as const;
const OTHER_STATUS_SET = new Set(['queued', 'needs_me', 'paused', 'failed']);
const ZH_COLLATOR =
  typeof Intl !== 'undefined' && typeof Intl.Collator === 'function'
    ? new Intl.Collator('zh-Hans-CN')
    : null;

export interface TaskComputedMeta {
  span: TaskDateSpan | null;
  dueMs: number | null;
  updatedMs: number;
  createdMs: number;
  updatedYmd: string;
  haystackLower: string;
  dateChip: TaskDateChip | null;
  overdue: boolean;
  isActive: boolean;
  isDone: boolean;
  sourceLower: string;
}

export interface TaskMetaIndex {
  now: Date;
  todayYmd: string;
  tomYmd: string;
  weekEndYmd: string;
  byId: Map<string, TaskComputedMeta>;
}

function pad2(n: number): string {
  return String(n).padStart(2, '0');
}

export function formatYmdLocal(d: Date): string {
  return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}`;
}

export function addDaysLocalDate(d: Date, delta: number): Date {
  const n = new Date(d.getFullYear(), d.getMonth(), d.getDate(), 0, 0, 0, 0);
  n.setDate(n.getDate() + delta);
  return n;
}

function inferYearNear(ref: Date, month1: number, day: number): number {
  const yr = ref.getFullYear();
  const cand = new Date(yr, month1 - 1, day, 12, 0, 0, 0);
  const diffDays = (cand.getTime() - ref.getTime()) / 86400000;
  if (diffDays > 180) return yr - 1;
  if (diffDays < -180) return yr + 1;
  return yr;
}

export function parseTaskDate(raw?: string | null, now = new Date()): ParsedTaskDate | null {
  const s = String(raw || '').replace(/截止$/g, '').trim();
  if (!s) return null;
  let d: Date | null = null;
  let hasTime = false;
  let showClockTime = false;

  const mRel = s.match(/^(今日|今天|明日|明天|昨日|昨天|后天)(?:\s+(\d{1,2}):(\d{2})(?::(\d{2}))?)?$/);
  if (mRel) {
    let delta = 0;
    if (mRel[1] === '明日' || mRel[1] === '明天') delta = 1;
    else if (mRel[1] === '后天') delta = 2;
    else if (mRel[1] === '昨日' || mRel[1] === '昨天') delta = -1;
    const base = addDaysLocalDate(now, delta);
    const hh = mRel[2] !== undefined ? Number(mRel[2]) : 23;
    const mm = mRel[3] !== undefined ? Number(mRel[3]) : 59;
    showClockTime = mRel[2] !== undefined && !(hh === 0 && mm === 0);
    hasTime = showClockTime && !(hh === 23 && mm === 59);
    d = new Date(base.getFullYear(), base.getMonth(), base.getDate(), hh, mm, 0, 0);
  } else if (/(?:Z|[+-]\d{2}:?\d{2})$/i.test(s)) {
    const parsed = new Date(s);
    if (!Number.isNaN(parsed.getTime())) {
      d = parsed;
      showClockTime = !(d.getHours() === 0 && d.getMinutes() === 0 && d.getSeconds() === 0);
      hasTime = showClockTime && !(d.getHours() === 23 && d.getMinutes() === 59);
    }
  } else {
    const mFull = s.match(/^(\d{4})[-/](\d{1,2})[-/](\d{1,2})(?:[T\s](\d{1,2}):(\d{2})(?::(\d{2}))?)?$/);
    if (mFull) {
      const hh = mFull[4] !== undefined ? Number(mFull[4]) : 23;
      const mm = mFull[5] !== undefined ? Number(mFull[5]) : 59;
      showClockTime = mFull[4] !== undefined && !(hh === 0 && mm === 0);
      hasTime = showClockTime && !(hh === 23 && mm === 59);
      d = new Date(Number(mFull[1]), Number(mFull[2]) - 1, Number(mFull[3]), hh, mm, 0, 0);
    } else {
      const mShort = s.match(/^(\d{1,2})[-/月](\d{1,2})日?(?:[T\s](\d{1,2}):(\d{2}))?$/);
      if (mShort) {
        const mo = Number(mShort[1]);
        const da = Number(mShort[2]);
        const yr = inferYearNear(now, mo, da);
        const hh = mShort[3] !== undefined ? Number(mShort[3]) : 23;
        const mm = mShort[4] !== undefined ? Number(mShort[4]) : 59;
        showClockTime = mShort[3] !== undefined && !(hh === 0 && mm === 0);
        hasTime = showClockTime && !(hh === 23 && mm === 59);
        d = new Date(yr, mo - 1, da, hh, mm, 0, 0);
      } else {
        const parsed = new Date(s);
        if (!Number.isNaN(parsed.getTime())) {
          d = parsed;
          showClockTime = /T\d{2}:\d{2}|\s\d{2}:\d{2}/.test(s);
          hasTime = showClockTime && !(d.getHours() === 23 && d.getMinutes() === 59);
        }
      }
    }
  }

  if (!d || Number.isNaN(d.getTime())) return null;

  const startToday = new Date(now.getFullYear(), now.getMonth(), now.getDate(), 0, 0, 0, 0);
  const dueDayStart = new Date(d.getFullYear(), d.getMonth(), d.getDate(), 0, 0, 0, 0);
  const dayOffset = Math.round((dueDayStart.getTime() - startToday.getTime()) / 86400000);
  const ymd = formatYmdLocal(d);
  const isToday = dayOffset === 0;
  const isTomorrow = dayOffset === 1;
  const inNext7Days = dayOffset >= 0 && dayOffset <= 6;
  const overdue = dayOffset < 0 || (isToday && hasTime && d.getTime() < now.getTime());

  let label = '';
  if (isToday) {
    label = showClockTime ? `${pad2(d.getHours())}:${pad2(d.getMinutes())}` : '今天';
  } else if (isTomorrow) {
    label = showClockTime ? `明天 ${pad2(d.getHours())}:${pad2(d.getMinutes())}` : '明天';
  } else if (d.getFullYear() !== now.getFullYear()) {
    label = hasTime ? `${ymd} ${pad2(d.getHours())}:${pad2(d.getMinutes())}` : ymd;
  } else {
    const md = `${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}`;
    label = hasTime ? `${md} ${pad2(d.getHours())}:${pad2(d.getMinutes())}` : md;
  }

  return { date: d, ymd, dayOffset, hasTime, isToday, isTomorrow, inNext7Days, overdue, label };
}

function shortDateDisplay(ymd: string, curYear: number): string {
  const m = ymd.match(/^(\d{4})-(\d{2})-(\d{2})$/);
  if (!m) return ymd;
  return Number(m[1]) === curYear ? `${m[2]}-${m[3]}` : ymd;
}

export function getTaskDateSpan(
  task: { startAt?: string | null; dueAt?: string | null; due?: string | null },
  now = new Date(),
): TaskDateSpan | null {
  const startInfo = parseTaskDate(task.startAt, now);
  const dueInfo = parseTaskDate(task.dueAt ?? task.due, now);
  if (!startInfo && !dueInfo) return null;
  if (startInfo && dueInfo && startInfo.ymd < dueInfo.ymd) {
    const yr = now.getFullYear();
    const sLbl = shortDateDisplay(startInfo.ymd, yr);
    const eLbl = shortDateDisplay(dueInfo.ymd, yr);
    return {
      startYmd: startInfo.ymd,
      endYmd: dueInfo.ymd,
      isMultiDay: true,
      startInfo,
      dueInfo,
      spanLabel: `${sLbl} ~ ${eLbl}`,
    };
  }
  const single = dueInfo || startInfo!;
  return {
    startYmd: single.ymd,
    endYmd: single.ymd,
    isMultiDay: false,
    startInfo: startInfo || null,
    dueInfo: single,
    spanLabel: '',
  };
}

function formatDateChipFromSpan(
  span: TaskDateSpan | null,
  status: string,
  todayYmd: string,
): TaskDateChip | null {
  if (!span) return null;
  const isDone = status === 'done' || status === 'cancelled';
  const isShelved = status === 'shelved';
  const overdue = !isDone && !isShelved && span.dueInfo.overdue;

  if (span.isMultiDay) {
    if (overdue) {
      return {
        label: `已逾期 · ${span.spanLabel}`,
        tone: 'err',
        isMultiDay: true,
        overdue: true,
      };
    }
    const coversToday = span.startYmd <= todayYmd && span.endYmd >= todayYmd;
    return {
      label: span.spanLabel,
      tone: isDone ? 'muted' : coversToday ? 'accent' : 'muted',
      isMultiDay: true,
      overdue: false,
    };
  }

  const info = span.dueInfo;
  if (overdue) {
    const disp = info.isToday ? `今日 ${info.label}` : info.label;
    return { label: `已逾期 · ${disp}`, tone: 'err', isMultiDay: false, overdue: true };
  }
  if (!isDone && info.isToday) {
    return {
      label: info.hasTime ? `今日 ${info.label}` : '今日截止',
      tone: 'warn',
      isMultiDay: false,
      overdue: false,
    };
  }
  if (info.isTomorrow) {
    return { label: info.label, tone: 'muted', isMultiDay: false, overdue: false };
  }
  return { label: info.label, tone: 'muted', isMultiDay: false, overdue: false };
}

export function formatTaskDateChip(
  task: { startAt?: string | null; dueAt?: string | null; due?: string | null; status?: string; st?: string },
  now = new Date(),
): TaskDateChip | null {
  const span = getTaskDateSpan(task, now);
  const status = task.status ?? task.st ?? '';
  return formatDateChipFromSpan(span, status, formatYmdLocal(now));
}

export function buildTaskMetaIndex(tasks: MobileTaskSummary[], now = new Date()): TaskMetaIndex {
  const todayYmd = formatYmdLocal(now);
  const tomYmd = formatYmdLocal(addDaysLocalDate(now, 1));
  const weekEndYmd = formatYmdLocal(addDaysLocalDate(now, 6));
  const curYear = now.getFullYear();
  const byId = new Map<string, TaskComputedMeta>();

  for (let i = 0; i < tasks.length; i++) {
    const t = tasks[i];
    const startInfo = t.startAt ? parseTaskDate(t.startAt, now) : null;
    const dueInfo = t.dueAt ? parseTaskDate(t.dueAt, now) : null;
    let span: TaskDateSpan | null = null;
    if (startInfo || dueInfo) {
      if (startInfo && dueInfo && startInfo.ymd < dueInfo.ymd) {
        span = {
          startYmd: startInfo.ymd,
          endYmd: dueInfo.ymd,
          isMultiDay: true,
          startInfo,
          dueInfo,
          spanLabel: `${shortDateDisplay(startInfo.ymd, curYear)} ~ ${shortDateDisplay(dueInfo.ymd, curYear)}`,
        };
      } else {
        const single = dueInfo || startInfo!;
        span = {
          startYmd: single.ymd,
          endYmd: single.ymd,
          isMultiDay: false,
          startInfo: startInfo || null,
          dueInfo: single,
          spanLabel: '',
        };
      }
    }

    const isActive = isActiveTaskStatus(t.status);
    const isDone = isDoneTaskStatus(t.status);
    const updatedMs = Date.parse(t.updatedAt || t.createdAt || '') || 0;
    const createdMs = Date.parse(t.createdAt || t.updatedAt || '') || 0;
    const updatedYmd = !span && isDone && updatedMs > 0 ? formatYmdLocal(new Date(updatedMs)) : '';
    const tagsPart = Array.isArray(t.tags) && t.tags.length > 0 ? t.tags.join('\0') : '';
    const haystackLower = `${t.title || ''}\0${t.repoName || ''}\0${t.sourceLabel || ''}\0${tagsPart}`.toLowerCase();

    byId.set(t.id, {
      span,
      dueMs: dueInfo ? dueInfo.date.getTime() : null,
      updatedMs,
      createdMs,
      updatedYmd,
      haystackLower,
      dateChip: formatDateChipFromSpan(span, t.status, todayYmd),
      overdue: isActive && Boolean(dueInfo && dueInfo.overdue),
      isActive,
      isDone,
      sourceLower: String(t.source || '').toLowerCase(),
    });
  }

  return { now, todayYmd, tomYmd, weekEndYmd, byId };
}

export function matchesTimeScopeWithMeta(
  meta: TaskComputedMeta,
  scope: TimeScope,
  todayYmd: string,
  tomYmd: string,
  weekEndYmd: string,
): boolean {
  if (scope === 'all') return true;
  const span = meta.span;
  if (!span) {
    if (meta.isDone && scope === 'today') {
      return meta.updatedYmd === todayYmd;
    }
    return false;
  }
  const info = span.dueInfo;
  if (scope === 'today') {
    return info.overdue || info.isToday || (span.isMultiDay && span.startYmd <= todayYmd && span.endYmd >= todayYmd);
  }
  if (scope === 'tomorrow') {
    return info.isTomorrow || (span.isMultiDay && span.startYmd <= tomYmd && span.endYmd >= tomYmd);
  }
  if (scope === 'week') {
    return info.overdue || info.inNext7Days || (span.isMultiDay && span.startYmd <= weekEndYmd && span.endYmd >= todayYmd);
  }
  return true;
}

export function matchesSourceLower(sourceLower: string, source: SourceFilter): boolean {
  if (source === 'all') return true;
  if (source === 'local') return sourceLower === 'local' || sourceLower === '';
  if (source === 'yunxiao') return sourceLower === 'yunxiao';
  if (source === 'dingtalk') return sourceLower === 'dingtalk' || sourceLower === 'dingtalk_dida';
  if (source === 'dida365') return sourceLower === 'dida365' || sourceLower === 'dingtalk_dida';
  return sourceLower === source;
}

export function matchesAdvancedFiltersWithMeta(
  task: MobileTaskSummary,
  meta: TaskComputedMeta,
  filters: TaskFilterState,
  qLower: string,
): boolean {
  if (qLower && !meta.haystackLower.includes(qLower)) return false;
  if (!matchesSourceLower(meta.sourceLower, filters.source)) return false;
  if (!matchesPriorityFilter(task.priority, filters.priority)) return false;
  if (filters.pinnedOnly && !task.pinned) return false;
  if (filters.overdueOnly && !meta.overdue) return false;
  return true;
}

export function isActiveTaskStatus(status: string): boolean {
  return status !== 'done' && status !== 'cancelled' && status !== 'shelved' && status !== 'archived';
}

export function isDoneTaskStatus(status: string): boolean {
  return status === 'done' || status === 'cancelled';
}

export function isHandedOffTask(task: MobileTaskSummary): boolean {
  return (
    task.status === 'archived' &&
    !task.parentBatchId &&
    Boolean(String(task.handedOffTo || '').trim())
  );
}

export function isAutomationTask(task: MobileTaskSummary): boolean {
  return (
    String(task.id || '').startsWith('auto_tsk_') ||
    String(task.sourceLabel || '').trim() === '自动化'
  );
}

export function isSplitTrackTask(task: MobileTaskSummary): boolean {
  return task.status === 'inbox' && Number(task.splitCount || 0) > 0;
}

export function matchesTimeScope(task: MobileTaskSummary, scope: TimeScope, now = new Date()): boolean {
  if (scope === 'all') return true;
  const span = getTaskDateSpan(task, now);
  const todayYmd = formatYmdLocal(now);
  if (!span) {
    if (isDoneTaskStatus(task.status) && scope === 'today') {
      const ts = Date.parse(task.updatedAt || '');
      if (Number.isFinite(ts)) {
        return formatYmdLocal(new Date(ts)) === todayYmd;
      }
    }
    return false;
  }
  const info = span.dueInfo;
  if (scope === 'today') {
    return info.overdue || info.isToday || (span.isMultiDay && span.startYmd <= todayYmd && span.endYmd >= todayYmd);
  }
  if (scope === 'tomorrow') {
    const tomYmd = formatYmdLocal(addDaysLocalDate(now, 1));
    return info.isTomorrow || (span.isMultiDay && span.startYmd <= tomYmd && span.endYmd >= tomYmd);
  }
  if (scope === 'week') {
    const weekEndYmd = formatYmdLocal(addDaysLocalDate(now, 6));
    return info.overdue || info.inNext7Days || (span.isMultiDay && span.startYmd <= weekEndYmd && span.endYmd >= todayYmd);
  }
  return true;
}

export function matchesStatusFilter(task: MobileTaskSummary, filter: TaskFilter): boolean {
  if (filter === 'all') return isActiveTaskStatus(task.status);
  if (filter === 'other') {
    return OTHER_STATUS_SET.has(task.status) || Boolean(task.hasCheckpoint) || Boolean(task.waitingGateStepId);
  }
  if (filter === 'done') return isDoneTaskStatus(task.status);
  return task.status === filter;
}

export function matchesSourceFilter(task: MobileTaskSummary, source: SourceFilter): boolean {
  if (source === 'all') return true;
  const s = String(task.source || '').toLowerCase();
  if (source === 'local') return s === 'local' || s === '';
  if (source === 'yunxiao') return s === 'yunxiao';
  if (source === 'dingtalk') return s === 'dingtalk' || s === 'dingtalk_dida';
  if (source === 'dida365') return s === 'dida365' || s === 'dingtalk_dida';
  return s === source;
}

export function matchesPriorityFilter(priority: number | undefined, target: number | null): boolean {
  if (target === null) return true;
  const p = Number(priority || 0);
  if (target >= 5) return p >= 5;
  if (target === 4) return p === 4;
  if (target === 3) return p === 3 || p === 2;
  if (target === 1) return p === 1;
  return p === target;
}

export function matchesSearchQuery(task: MobileTaskSummary, query: string): boolean {
  const q = query.trim().toLowerCase();
  if (!q) return true;
  if (task.title.toLowerCase().includes(q)) return true;
  if ((task.repoName || '').toLowerCase().includes(q)) return true;
  if ((task.sourceLabel || '').toLowerCase().includes(q)) return true;
  if (Array.isArray(task.tags) && task.tags.some(tag => tag.toLowerCase().includes(q))) return true;
  return false;
}

export function isTaskOverdue(task: MobileTaskSummary, now = new Date()): boolean {
  if (!isActiveTaskStatus(task.status)) return false;
  const info = parseTaskDate(task.dueAt, now);
  return Boolean(info && info.overdue);
}

export function matchesAdvancedFilters(
  task: MobileTaskSummary,
  filters: TaskFilterState,
  query: string,
  now = new Date(),
): boolean {
  if (!matchesSearchQuery(task, query)) return false;
  if (!matchesSourceFilter(task, filters.source)) return false;
  if (!matchesPriorityFilter(task.priority, filters.priority)) return false;
  if (filters.pinnedOnly && !task.pinned) return false;
  if (filters.overdueOnly && !isTaskOverdue(task, now)) return false;
  return true;
}

export function countActiveFilters(filters: TaskFilterState): number {
  let n = 0;
  if (filters.source !== 'all') n++;
  if (filters.priority !== null) n++;
  if (filters.pinnedOnly) n++;
  if (filters.overdueOnly) n++;
  if (
    filters.sortBy !== DEFAULT_TASK_FILTER_STATE.sortBy ||
    filters.sortOrder !== DEFAULT_TASK_FILTER_STATE.sortOrder
  ) {
    n++;
  }
  return n;
}

export function computeStatusCounts(
  tasks: MobileTaskSummary[],
  timeScope: TimeScope,
  filters: TaskFilterState,
  query: string,
  now = new Date(),
  metaIndex?: TaskMetaIndex,
): Record<TaskFilter, number> {
  const idx = metaIndex || buildTaskMetaIndex(tasks, now);
  const qLower = query.trim().toLowerCase();
  const c: Record<TaskFilter, number> = {
    all: 0,
    inbox: 0,
    running: 0,
    review: 0,
    shelved: 0,
    done: 0,
    other: 0,
  };
  for (let i = 0; i < tasks.length; i++) {
    const t = tasks[i];
    const meta = idx.byId.get(t.id);
    if (!meta) continue;
    if (!matchesTimeScopeWithMeta(meta, timeScope, idx.todayYmd, idx.tomYmd, idx.weekEndYmd)) continue;
    if (!matchesAdvancedFiltersWithMeta(t, meta, filters, qLower)) continue;
    if (meta.isActive) c.all++;
    if (t.status === 'inbox') c.inbox++;
    else if (t.status === 'running') c.running++;
    else if (t.status === 'review') c.review++;
    else if (t.status === 'shelved') c.shelved++;
    else if (meta.isDone) c.done++;
    if (OTHER_STATUS_SET.has(t.status) || Boolean(t.hasCheckpoint) || Boolean(t.waitingGateStepId)) {
      c.other++;
    }
  }
  return c;
}

export function computeTimeScopeCounts(
  tasks: MobileTaskSummary[],
  statusFilter: TaskFilter,
  filters: TaskFilterState,
  query: string,
  now = new Date(),
  metaIndex?: TaskMetaIndex,
): Record<TimeScope, number> {
  const idx = metaIndex || buildTaskMetaIndex(tasks, now);
  const qLower = query.trim().toLowerCase();
  const out: Record<TimeScope, number> = { today: 0, tomorrow: 0, week: 0, all: 0 };
  for (let i = 0; i < tasks.length; i++) {
    const t = tasks[i];
    if (!matchesStatusFilter(t, statusFilter)) continue;
    const meta = idx.byId.get(t.id);
    if (!meta) continue;
    if (!matchesAdvancedFiltersWithMeta(t, meta, filters, qLower)) continue;
    out.all++;
    if (matchesTimeScopeWithMeta(meta, 'today', idx.todayYmd, idx.tomYmd, idx.weekEndYmd)) out.today++;
    if (matchesTimeScopeWithMeta(meta, 'tomorrow', idx.todayYmd, idx.tomYmd, idx.weekEndYmd)) out.tomorrow++;
    if (matchesTimeScopeWithMeta(meta, 'week', idx.todayYmd, idx.tomYmd, idx.weekEndYmd)) out.week++;
  }
  return out;
}

/**
 * Auto-hide-zero status pills matching Desktop Widget (ui/widget.js:588-591):
 * 'all' and the currently active status filter are ALWAYS visible;
 * secondary statuses appear ONLY when count > 0.
 */
export function getVisibleStatusFilters(
  counts: Record<TaskFilter, number>,
  activeFilter: TaskFilter,
): StatusFilterOption[] {
  return STATUS_FILTER_DEFS.filter(st => {
    if (st.id === 'all' || st.id === activeFilter) return true;
    return (counts[st.id] || 0) > 0;
  }).map(st => ({
    id: st.id,
    label: st.label,
    count: counts[st.id] || 0,
  }));
}

export function sortTaskList(
  list: MobileTaskSummary[],
  sortBy: TaskSortField,
  sortOrder: SortOrder,
  now = new Date(),
  metaIndex?: TaskMetaIndex,
): MobileTaskSummary[] {
  if (list.length <= 1) return [...list];
  const dir = sortOrder === 'asc' ? 1 : -1;

  // Precompute numeric sort keys once (O(N)) instead of parsing dates inside O(N log N) comparator!
  const keys = new Map<string, { dueMs: number | null; createdMs: number; updatedMs: number }>();
  for (let i = 0; i < list.length; i++) {
    const t = list[i];
    const m = metaIndex?.byId.get(t.id);
    if (m) {
      keys.set(t.id, { dueMs: m.dueMs, createdMs: m.createdMs, updatedMs: m.updatedMs });
    } else {
      const dueMs = sortBy === 'due' ? (parseTaskDate(t.dueAt, now)?.date.getTime() ?? null) : null;
      const updatedMs = Date.parse(t.updatedAt || t.createdAt || '') || 0;
      const createdMs = sortBy === 'created' ? (Date.parse(t.createdAt || t.updatedAt || '') || 0) : 0;
      keys.set(t.id, { dueMs, createdMs, updatedMs });
    }
  }

  return [...list].sort((a, b) => {
    // Pinned tasks ALWAYS stay first regardless of sort field or direction
    if (Boolean(b.pinned) !== Boolean(a.pinned)) return b.pinned ? 1 : -1;

    const ka = keys.get(a.id)!;
    const kb = keys.get(b.id)!;
    let cmp = 0;
    if (sortBy === 'due') {
      const da = ka.dueMs;
      const db = kb.dueMs;
      if (da !== null && db === null) return -1;
      if (da === null && db !== null) return 1;
      if (da !== null && db !== null) cmp = (da - db) * dir;
    } else if (sortBy === 'priority') {
      cmp = (Number(a.priority || 0) - Number(b.priority || 0)) * dir;
    } else if (sortBy === 'created') {
      cmp = (ka.createdMs - kb.createdMs) * dir;
    } else if (sortBy === 'title') {
      cmp = (ZH_COLLATOR ? ZH_COLLATOR.compare(a.title, b.title) : a.title.localeCompare(b.title, 'zh-Hans-CN')) * dir;
    } else {
      cmp = (ka.updatedMs - kb.updatedMs) * dir;
    }

    if (cmp !== 0) return cmp;
    // Stable fallback tie-breaker: updatedAt desc
    return kb.updatedMs - ka.updatedMs;
  });
}

function formatDayBucketTitle(ymd: string, todayYmd: string, tomYmd: string): string {
  if (ymd === todayYmd) return '今天';
  if (ymd === tomYmd) return '明天';
  const m = ymd.match(/^(\d{4})-(\d{2})-(\d{2})$/);
  if (!m) return ymd;
  const d = new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3]));
  return `${m[2]}-${m[3]} ${WEEKDAYS_SHORT[d.getDay()]}`;
}

export interface BuildBucketsOptions {
  tasks: MobileTaskSummary[];
  timeScope: TimeScope;
  statusFilter: TaskFilter;
  filters: TaskFilterState;
  query: string;
  collapsedSections: Record<string, boolean>;
  doneExpanded: boolean;
  now?: Date;
  metaIndex?: TaskMetaIndex;
}

export interface BuildBucketsResult {
  rows: TaskListRow[];
  visibleTasks: MobileTaskSummary[];
  totalActiveCount: number;
  overdueIds: string[];
  doneCount: number;
}

function hasNarrowTaskFilter(filters: TaskFilterState, qLower: string): boolean {
  return Boolean(
    qLower ||
      filters.source !== 'all' ||
      filters.priority !== null ||
      filters.pinnedOnly ||
      filters.overdueOnly,
  );
}

function resolveDesktopSectionCollapsed(
  sectionId: string,
  defaultExpanded: boolean,
  autoExpand: boolean,
  collapsedSections: Record<string, boolean>,
  doneExpanded = false,
): boolean {
  if (typeof collapsedSections[sectionId] === 'boolean') {
    return collapsedSections[sectionId];
  }
  if (sectionId === 'history' && doneExpanded) {
    return false;
  }
  if (autoExpand) {
    return false;
  }
  return !defaultExpanded;
}

function collectOverdueIds(list: MobileTaskSummary[], idx: TaskMetaIndex): string[] {
  const ids: string[] = [];
  for (let i = 0; i < list.length; i++) {
    const t = list[i];
    if (idx.byId.get(t.id)?.overdue) ids.push(t.id);
  }
  return ids;
}

export function buildTaskBucketRows(opts: BuildBucketsOptions): BuildBucketsResult {
  const {
    tasks,
    timeScope,
    statusFilter,
    filters,
    query,
    collapsedSections,
    doneExpanded,
    now = new Date(),
  } = opts;

  const idx = opts.metaIndex || buildTaskMetaIndex(tasks, now);
  const { todayYmd, tomYmd, weekEndYmd } = idx;
  const qLower = query.trim().toLowerCase();

  // Desktop-aligned left sidebar grouping for the default All + All view
  if (timeScope === 'all' && statusFilter === 'all') {
    const starredRaw: MobileTaskSummary[] = [];
    const shelvedRaw: MobileTaskSummary[] = [];
    const attnRaw: MobileTaskSummary[] = [];
    const activeRaw: MobileTaskSummary[] = [];
    const inboxRaw: MobileTaskSummary[] = [];
    const splitTrackRaw: MobileTaskSummary[] = [];
    const autoRunningRaw: MobileTaskSummary[] = [];
    const autoAttentionRaw: MobileTaskSummary[] = [];
    const autoOtherRaw: MobileTaskSummary[] = [];
    const historyRaw: MobileTaskSummary[] = [];
    const handedOffRaw: MobileTaskSummary[] = [];

    for (let i = 0; i < tasks.length; i++) {
      const t = tasks[i];
      const meta = idx.byId.get(t.id);
      if (!meta) continue;
      if (!matchesAdvancedFiltersWithMeta(t, meta, filters, qLower)) continue;

      if (t.starred) {
        starredRaw.push(t);
        continue;
      }
      if (isHandedOffTask(t)) {
        handedOffRaw.push(t);
        continue;
      }
      if (t.status === 'archived') {
        continue;
      }
      if (isAutomationTask(t)) {
        if (t.status === 'running' || t.status === 'queued') {
          autoRunningRaw.push(t);
        } else if (t.status === 'needs_me' || t.status === 'paused' || t.status === 'review') {
          autoAttentionRaw.push(t);
        } else {
          autoOtherRaw.push(t);
        }
        continue;
      }

      switch (t.status) {
        case 'shelved':
          shelvedRaw.push(t);
          break;
        case 'needs_me':
        case 'paused':
        case 'review':
          attnRaw.push(t);
          break;
        case 'running':
        case 'queued':
          activeRaw.push(t);
          break;
        case 'inbox':
          if (isSplitTrackTask(t)) splitTrackRaw.push(t);
          else inboxRaw.push(t);
          break;
        case 'done':
        case 'failed':
        case 'cancelled':
          historyRaw.push(t);
          break;
      }
    }

    const starred = sortTaskList(starredRaw, filters.sortBy, filters.sortOrder, idx.now, idx);
    const shelved = sortTaskList(shelvedRaw, filters.sortBy, filters.sortOrder, idx.now, idx);
    const attn = sortTaskList(attnRaw, filters.sortBy, filters.sortOrder, idx.now, idx);
    const active = sortTaskList(activeRaw, filters.sortBy, filters.sortOrder, idx.now, idx);
    const inbox = sortTaskList(inboxRaw, filters.sortBy, filters.sortOrder, idx.now, idx);
    const splitTrack = sortTaskList(splitTrackRaw, filters.sortBy, filters.sortOrder, idx.now, idx);
    const autoRunning = sortTaskList(autoRunningRaw, filters.sortBy, filters.sortOrder, idx.now, idx);
    const autoAttention = sortTaskList(autoAttentionRaw, filters.sortBy, filters.sortOrder, idx.now, idx);
    const autoOther = sortTaskList(autoOtherRaw, filters.sortBy, filters.sortOrder, idx.now, idx);
    const autoTasks = [...autoRunning, ...autoAttention, ...autoOther];
    const history = sortTaskList(historyRaw, filters.sortBy, filters.sortOrder, idx.now, idx);
    const handedOff = sortTaskList(handedOffRaw, filters.sortBy, filters.sortOrder, idx.now, idx);

    const isSearching = qLower.length > 0;
    const hasNarrowFilter = hasNarrowTaskFilter(filters, qLower);
    const nonHistoryCount =
      starred.length +
      shelved.length +
      attn.length +
      active.length +
      inbox.length +
      splitTrack.length +
      autoTasks.length +
      handedOff.length;

    const rows: TaskListRow[] = [];
    const visibleTasks: MobileTaskSummary[] = [];
    const allOverdueIds: string[] = [];

    const pushDesktopSection = (spec: {
      sectionId: string;
      title: string;
      tone: TaskSectionTone;
      dotColor: string;
      list: MobileTaskSummary[];
      defaultExpanded: boolean;
      autoExpand?: boolean;
      showWhenEmpty?: boolean;
      includeOverdue?: boolean;
    }) => {
      if (spec.list.length === 0 && !spec.showWhenEmpty) return;
      const secOverdue = spec.includeOverdue ? collectOverdueIds(spec.list, idx) : [];
      if (secOverdue.length > 0) allOverdueIds.push(...secOverdue);
      const collapsed = resolveDesktopSectionCollapsed(
        spec.sectionId,
        spec.defaultExpanded,
        Boolean(spec.autoExpand),
        collapsedSections,
        doneExpanded,
      );
      rows.push({
        type: 'section',
        key: `sec:${spec.sectionId}`,
        sectionId: spec.sectionId,
        title: spec.title,
        count: spec.list.length,
        tone: spec.tone,
        dotColor: spec.dotColor,
        collapsed,
        overdueIds: secOverdue.length > 0 ? secOverdue : undefined,
      });
      if (!collapsed) {
        for (let i = 0; i < spec.list.length; i++) {
          const task = spec.list[i];
          rows.push({ type: 'task', key: `task:${task.id}`, sectionId: spec.sectionId, task });
          visibleTasks.push(task);
        }
      }
    };

    // 0. 收藏 (default expanded; exclusive across all statuses)
    pushDesktopSection({
      sectionId: 'starred',
      title: '收藏',
      tone: 'starred',
      dotColor: DESKTOP_GROUP_DOT_COLORS.starred,
      list: starred,
      defaultExpanded: true,
      autoExpand: isSearching,
      includeOverdue: true,
    });

    // 1. 搁置 (default collapsed)
    pushDesktopSection({
      sectionId: 'shelved',
      title: '搁置',
      tone: 'shelved',
      dotColor: DESKTOP_GROUP_DOT_COLORS.shelved,
      list: shelved,
      defaultExpanded: false,
    });

    // 2. 需要你确认 (default expanded)
    pushDesktopSection({
      sectionId: 'attn',
      title: '需要你确认',
      tone: 'attn',
      dotColor: DESKTOP_GROUP_DOT_COLORS.attn,
      list: attn,
      defaultExpanded: true,
      includeOverdue: true,
    });

    // 3. 执行与排队 (default expanded)
    pushDesktopSection({
      sectionId: 'active',
      title: '执行与排队',
      tone: 'active',
      dotColor: DESKTOP_GROUP_DOT_COLORS.active,
      list: active,
      defaultExpanded: true,
      includeOverdue: true,
    });

    // 4. 待派发 (default expanded; shown even when count === 0 if no narrow filter/search and tasks exist)
    pushDesktopSection({
      sectionId: 'inbox',
      title: '待派发',
      tone: 'inbox',
      dotColor: DESKTOP_GROUP_DOT_COLORS.inbox,
      list: inbox,
      defaultExpanded: true,
      showWhenEmpty: !hasNarrowFilter && tasks.length > 0,
      includeOverdue: true,
    });

    // 5. 拆分追踪 (default collapsed; auto-expands when searching)
    pushDesktopSection({
      sectionId: 'splitTrack',
      title: '拆分追踪',
      tone: 'split',
      dotColor: DESKTOP_GROUP_DOT_COLORS.splitTrack,
      list: splitTrack,
      defaultExpanded: false,
      autoExpand: isSearching,
      includeOverdue: true,
    });

    // 6. 自动化任务 (default collapsed; auto-expands when running/needs-attention or searching)
    const autoParts: string[] = [];
    if (autoRunning.length > 0) autoParts.push(`${autoRunning.length} 运行中`);
    if (autoAttention.length > 0) autoParts.push(`${autoAttention.length} 待处理`);
    const autoTitle = autoParts.length > 0 ? `自动化任务 · ${autoParts.join(' · ')}` : '自动化任务';
    pushDesktopSection({
      sectionId: 'autoTasks',
      title: autoTitle,
      tone: 'auto',
      dotColor: DESKTOP_GROUP_DOT_COLORS.autoTasks,
      list: autoTasks,
      defaultExpanded: false,
      autoExpand: isSearching || autoRunning.length + autoAttention.length > 0,
      includeOverdue: true,
    });

    // 7. 已完成与异常 (default collapsed; auto-expands on search or when only history matches)
    pushDesktopSection({
      sectionId: 'history',
      title: '已完成与异常',
      tone: 'history',
      dotColor: DESKTOP_GROUP_DOT_COLORS.history,
      list: history,
      defaultExpanded: false,
      autoExpand: isSearching || (history.length > 0 && nonHistoryCount === 0),
    });

    // 8. 已转交 (default collapsed; auto-expands on search)
    pushDesktopSection({
      sectionId: 'handedOff',
      title: '已转交',
      tone: 'handoff',
      dotColor: DESKTOP_GROUP_DOT_COLORS.handedOff,
      list: handedOff,
      defaultExpanded: false,
      autoExpand: isSearching,
    });

    const starredActiveCount = starred.reduce((acc, t) => acc + (isActiveTaskStatus(t.status) ? 1 : 0), 0);
    return {
      rows,
      visibleTasks,
      totalActiveCount:
        starredActiveCount +
        attn.length +
        active.length +
        inbox.length +
        splitTrack.length +
        autoRunning.length +
        autoAttention.length,
      overdueIds: allOverdueIds,
      doneCount: history.length,
    };
  }

  const matched: MobileTaskSummary[] = [];
  const doneCandidates: MobileTaskSummary[] = [];
  const collectDone = statusFilter === 'all' && !filters.overdueOnly;

  for (let i = 0; i < tasks.length; i++) {
    const t = tasks[i];
    const meta = idx.byId.get(t.id);
    if (!meta) continue;
    if (!matchesTimeScopeWithMeta(meta, timeScope, todayYmd, tomYmd, weekEndYmd)) continue;
    if (!matchesAdvancedFiltersWithMeta(t, meta, filters, qLower)) continue;
    if (matchesStatusFilter(t, statusFilter)) {
      matched.push(t);
    } else if (collectDone && meta.isDone) {
      doneCandidates.push(t);
    }
  }

  // Explicit Done or Shelved status filter -> clean flat sorted list
  if (statusFilter === 'done' || statusFilter === 'shelved') {
    const sorted = sortTaskList(matched, filters.sortBy, filters.sortOrder, idx.now, idx);
    const rows: TaskListRow[] = sorted.map(task => ({
      type: 'task',
      key: `task:${task.id}`,
      sectionId: statusFilter,
      task,
    }));
    return {
      rows,
      visibleTasks: sorted,
      totalActiveCount: sorted.length,
      overdueIds: [],
      doneCount: statusFilter === 'done' ? sorted.length : 0,
    };
  }

  const overdueRaw: MobileTaskSummary[] = [];
  const primaryRaw: MobileTaskSummary[] = [];
  const undatedRaw: MobileTaskSummary[] = [];

  for (let i = 0; i < matched.length; i++) {
    const t = matched[i];
    const meta = idx.byId.get(t.id);
    const span = meta ? meta.span : getTaskDateSpan(t, idx.now);
    if (!span) {
      undatedRaw.push(t);
    } else if (span.dueInfo.overdue && !isDoneTaskStatus(t.status) && t.status !== 'shelved') {
      overdueRaw.push(t);
    } else {
      primaryRaw.push(t);
    }
  }

  const overdue = sortTaskList(overdueRaw, filters.sortBy, filters.sortOrder, idx.now, idx);
  const primary = sortTaskList(primaryRaw, filters.sortBy, filters.sortOrder, idx.now, idx);
  const undated = sortTaskList(undatedRaw, filters.sortBy, filters.sortOrder, idx.now, idx);

  // Collapsible Done section when viewing 'all' status (and not filtering overdueOnly)
  const doneTasks =
    doneCandidates.length > 0 ? sortTaskList(doneCandidates, 'updated', 'desc', idx.now, idx).slice(0, 40) : [];

  const rows: TaskListRow[] = [];
  const visibleTasks: MobileTaskSummary[] = [];

  // 1. Overdue bucket
  if (overdue.length > 0) {
    const collapsed = Boolean(collapsedSections.overdue);
    rows.push({
      type: 'section',
      key: 'sec:overdue',
      sectionId: 'overdue',
      title: '已逾期',
      count: overdue.length,
      tone: 'err',
      collapsed,
      overdueIds: overdue.map(t => t.id),
    });
    if (!collapsed) {
      for (const task of overdue) {
        rows.push({ type: 'task', key: `task:${task.id}`, sectionId: 'overdue', task });
        visibleTasks.push(task);
      }
    }
  }

  // 2. Primary scheduled bucket (day-by-day for 'week', single bucket otherwise)
  if (timeScope === 'week' && primary.length > 0) {
    const byDay = new Map<string, MobileTaskSummary[]>();
    for (const t of primary) {
      const span = idx.byId.get(t.id)?.span ?? getTaskDateSpan(t, idx.now);
      let key = span?.dueInfo.ymd || 'other';
      // Multi-day task covering today surfaces under Today in 7-day view
      if (span?.isMultiDay && span.startYmd <= todayYmd && span.endYmd >= todayYmd) {
        key = todayYmd;
      } else if (span?.isMultiDay && span.startYmd > todayYmd && span.startYmd <= weekEndYmd) {
        key = span.startYmd;
      }
      const arr = byDay.get(key);
      if (arr) arr.push(t);
      else byDay.set(key, [t]);
    }
    const sortedDays = [...byDay.keys()].sort();
    for (const ymd of sortedDays) {
      const dayTasks = byDay.get(ymd) || [];
      const secId = `day_${ymd}`;
      const collapsed = Boolean(collapsedSections[secId]);
      rows.push({
        type: 'section',
        key: `sec:${secId}`,
        sectionId: secId,
        title: formatDayBucketTitle(ymd, todayYmd, tomYmd),
        count: dayTasks.length,
        tone: ymd === todayYmd ? 'accent' : 'muted',
        collapsed,
      });
      if (!collapsed) {
        for (const task of dayTasks) {
          rows.push({ type: 'task', key: `task:${task.id}`, sectionId: secId, task });
          visibleTasks.push(task);
        }
      }
    }
  } else if (primary.length > 0) {
    const secLabel =
      timeScope === 'today'
        ? '今日'
        : timeScope === 'tomorrow'
          ? '明天'
          : '进行中 / 已排期';
    const showHeader = overdue.length > 0 || undated.length > 0 || doneTasks.length > 0;
    const collapsed = showHeader && Boolean(collapsedSections.primary);
    if (showHeader) {
      rows.push({
        type: 'section',
        key: 'sec:primary',
        sectionId: 'primary',
        title: secLabel,
        count: primary.length,
        tone: timeScope === 'today' ? 'accent' : 'muted',
        collapsed,
      });
    }
    if (!collapsed) {
      for (const task of primary) {
        rows.push({ type: 'task', key: `task:${task.id}`, sectionId: 'primary', task });
        visibleTasks.push(task);
      }
    }
  }

  // 3. Undated bucket
  if (undated.length > 0) {
    const showHeader = overdue.length > 0 || primary.length > 0 || doneTasks.length > 0;
    const collapsed = showHeader && Boolean(collapsedSections.undated);
    if (showHeader) {
      rows.push({
        type: 'section',
        key: 'sec:undated',
        sectionId: 'undated',
        title: '未设日期',
        count: undated.length,
        tone: 'muted',
        collapsed,
      });
    }
    if (!collapsed) {
      for (const task of undated) {
        rows.push({ type: 'task', key: `task:${task.id}`, sectionId: 'undated', task });
        visibleTasks.push(task);
      }
    }
  }

  // 4. Collapsible Completed section (collapsed by default)
  if (doneTasks.length > 0) {
    const collapsed = !doneExpanded;
    rows.push({
      type: 'section',
      key: 'sec:done',
      sectionId: 'done',
      title: '已完成',
      count: doneTasks.length,
      tone: 'done',
      collapsed,
    });
    if (!collapsed) {
      for (const task of doneTasks) {
        rows.push({ type: 'task', key: `task:${task.id}`, sectionId: 'done', task });
        visibleTasks.push(task);
      }
    }
  }

  return {
    rows,
    visibleTasks,
    totalActiveCount: overdue.length + primary.length + undated.length,
    overdueIds: overdue.map(t => t.id),
    doneCount: doneTasks.length,
  };
}
