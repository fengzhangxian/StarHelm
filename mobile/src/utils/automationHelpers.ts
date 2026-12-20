import type {
  AutomationCallback,
  AutomationCallbackKind,
  AutomationRule,
  AutomationTrigger,
  AutomationTriggerKind,
} from '../types';

export interface AutoPromptVar {
  token: string;
  label: string;
  tip: string;
}

export const AUTO_PROMPT_VARS: ReadonlyArray<AutoPromptVar> = [
  { token: '{{date}}', label: '今天日期', tip: '自动替换为当天日期（YYYY-MM-DD）' },
  { token: '{{weekday}}', label: '星期', tip: '自动替换为当天星期（如 周三）' },
  { token: '{{week_range}}', label: '本周范围', tip: '自动替换为本周起止日期（周一 ~ 周日）' },
  { token: '{{repo}}', label: '仓库名', tip: '自动替换为所选工作区仓库目录名' },
  { token: '{{rule_name}}', label: '规则名', tip: '自动替换为当前自动化规则名称' },
];

export const TRIGGER_KIND_OPTIONS: ReadonlyArray<{ kind: AutomationTriggerKind; label: string }> = [
  { kind: 'cron', label: 'Cron' },
  { kind: 'interval', label: '固定间隔' },
  { kind: 'daily', label: '每天' },
  { kind: 'weekly', label: '每周' },
  { kind: 'event', label: '事件' },
  { kind: 'manual', label: '仅手动' },
];

export const CRON_PRESETS: ReadonlyArray<{ expr: string; label: string }> = [
  { expr: '*/30 * * * *', label: '每 30 分钟' },
  { expr: '0 * * * *', label: '每小时整点' },
  { expr: '0 9 * * 1-5', label: '工作日 09:00' },
  { expr: '30 18 * * 1-5', label: '工作日 18:30' },
  { expr: '0 17 * * 5', label: '每周五 17:00' },
];

export const INTERVAL_PRESETS: ReadonlyArray<{ minutes: number; label: string }> = [
  { minutes: 10, label: '10 分钟' },
  { minutes: 30, label: '30 分钟' },
  { minutes: 60, label: '1 小时' },
  { minutes: 120, label: '2 小时' },
  { minutes: 360, label: '6 小时' },
];

export const TIME_PRESETS: ReadonlyArray<string> = ['08:30', '09:00', '12:00', '18:00', '21:00'];

export const WEEKDAY_OPTIONS: ReadonlyArray<{ value: number; label: string }> = [
  { value: 1, label: '周一' },
  { value: 2, label: '周二' },
  { value: 3, label: '周三' },
  { value: 4, label: '周四' },
  { value: 5, label: '周五' },
  { value: 6, label: '周六' },
  { value: 0, label: '周日' },
];

export const EFFORT_OPTIONS: ReadonlyArray<{ value: string; label: string }> = [
  { value: '', label: '默认' },
  { value: 'low', label: '低' },
  { value: 'medium', label: '中' },
  { value: 'high', label: '高' },
  { value: 'xhigh', label: '超高' },
  { value: 'max', label: 'Max' },
];

export const PERMISSION_OPTIONS: ReadonlyArray<{ value: string; label: string }> = [
  { value: 'readonly', label: '只读调研' },
  { value: 'editable', label: '可读写代码' },
  { value: 'autonomous_local', label: '全自动本地' },
];

export const CALLBACK_KIND_OPTIONS: ReadonlyArray<{ value: AutomationCallbackKind; label: string }> = [
  { value: 'webhook', label: 'Webhook' },
  { value: 'dingtalk', label: '钉钉通知' },
  { value: 'notify', label: '桌面通知' },
  { value: 'create_task', label: '后续待办' },
];

export const CALLBACK_KIND_LABEL: Record<string, string> = {
  webhook: 'Webhook',
  dingtalk: '钉钉通知',
  notify: '桌面通知',
  create_task: '后续待办',
};

export const STATION_FALLBACK_LABEL: Record<string, string> = {
  orca: 'Orca',
  claude: 'Claude Code',
  codex: 'Codex',
  cloud_ai: '云端 AI',
  antigravity: 'Antigravity',
  cursor: 'Cursor',
  t3: 'T3 Code',
};

export function formatStationLabel(stationId?: string, map?: Map<string, string>): string {
  const key = String(stationId || '').trim();
  if (!key) return 'Orca';
  if (map?.has(key)) return map.get(key)!;
  if (STATION_FALLBACK_LABEL[key]) return STATION_FALLBACK_LABEL[key];
  if (key.startsWith('custom:')) return `自定义 · ${key.slice(7)}`;
  return key;
}

export const CALLBACK_STATUS_OPTIONS: ReadonlyArray<{ value: string; label: string }> = [
  { value: 'all', label: '成功与失败' },
  { value: 'completed', label: '仅成功时' },
  { value: 'failed', label: '仅失败时' },
];

export const TRIGGER_REASON_LABEL: Record<string, string> = {
  cron: 'Cron 定时',
  interval: '定时间隔',
  daily: '每天定时',
  weekly: '每周定时',
  manual: '手动触发',
  manual_test: '回调测试',
  event: '事件触发',
  'event:task_completed': '任务完成事件',
  'event:task_failed': '任务失败事件',
};

export function formatAutoDuration(sec?: number): string {
  const s = Math.max(0, Math.floor(Number(sec) || 0));
  if (s <= 0) return '';
  if (s < 60) return `${s}秒`;
  const m = Math.floor(s / 60);
  const rem = s % 60;
  return rem ? `${m}分${rem}秒` : `${m}分`;
}

export interface SchedulePreviewResult {
  ok: boolean;
  human?: string;
  nextRuns?: string[];
  error?: string;
}

const WEEKDAY_NAMES = ['周日', '周一', '周二', '周三', '周四', '周五', '周六'];

function pad2(n: number): string {
  return String(n).padStart(2, '0');
}

export function formatAutoTime(iso?: string | null): string {
  if (!iso) return '—';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '—';
  return `${pad2(d.getMonth() + 1)}-${pad2(d.getDate())} ${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
}

export function formatAutoPreviewStamp(d: Date): string {
  return `${pad2(d.getMonth() + 1)}-${pad2(d.getDate())} ${WEEKDAY_NAMES[d.getDay()]} ${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
}

export function formatAutoTriggerSummary(tr?: AutomationTrigger | null): string {
  if (!tr) return '仅手动触发';
  switch (tr.kind) {
    case 'cron': {
      const pv = computeAutoSchedulePreview(tr);
      if (pv.ok && pv.human) return pv.human.replace(/\s*执行$/, '');
      return tr.cronExpr ? `Cron ${tr.cronExpr}` : 'Cron 定时';
    }
    case 'interval': {
      const mins = Math.max(1, Number(tr.intervalMinutes) || 60);
      if (mins >= 60 && mins % 60 === 0) return `每 ${mins / 60} 小时`;
      return `每 ${mins} 分钟`;
    }
    case 'daily':
      return `每天 ${tr.timeOfDay || '09:00'}`;
    case 'weekly': {
      const days = Array.isArray(tr.weekdays) ? [...tr.weekdays] : [];
      if (days.length === 0) return '每周 · 未选日期';
      const sorted = [...new Set(days)].sort((a, b) => (a === 0 ? 7 : a) - (b === 0 ? 7 : b));
      if (sorted.length === 5 && sorted.join(',') === '1,2,3,4,5') {
        return `工作日 ${tr.timeOfDay || '09:00'}`;
      }
      const names = sorted.map(w => WEEKDAY_NAMES[w] ?? `周${w}`).join('、');
      return `每${names} ${tr.timeOfDay || '09:00'}`;
    }
    case 'event':
      return tr.eventKind === 'task_failed' ? '事件 · 任务失败时' : '事件 · 任务完成时';
    default:
      return '仅手动触发';
  }
}

export function parseCronField(
  expr: string,
  minVal: number,
  maxVal: number,
  allowSevenAsZero: boolean,
): { set?: Set<number>; error?: string } {
  const s = String(expr || '').trim();
  if (!s) return { error: '字段为空' };
  const set = new Set<number>();
  for (const rawPart of s.split(',')) {
    const part = rawPart.trim();
    if (!part) return { error: `无效片段 "${s}"` };
    let step = 1;
    let rangeStr = part;
    const slashIdx = part.indexOf('/');
    if (slashIdx >= 0) {
      rangeStr = part.slice(0, slashIdx);
      const st = Number(part.slice(slashIdx + 1).trim());
      if (!Number.isInteger(st) || st <= 0) return { error: `步长无效 "${part}"` };
      step = st;
    }
    let lo: number;
    let hi: number;
    if (rangeStr === '*' || rangeStr === '') {
      lo = minVal;
      hi = maxVal;
    } else if (rangeStr.includes('-')) {
      const [aStr, bStr] = rangeStr.split('-');
      const a = Number(aStr.trim());
      const b = Number(bStr.trim());
      if (!Number.isInteger(a) || !Number.isInteger(b)) return { error: `区间无效 "${part}"` };
      lo = a;
      hi = b;
    } else {
      const v = Number(rangeStr.trim());
      if (!Number.isInteger(v)) return { error: `数值无效 "${part}"` };
      lo = v;
      hi = slashIdx >= 0 ? maxVal : v;
    }
    const maxAllowed = allowSevenAsZero && maxVal < 7 ? 7 : maxVal;
    if (lo < minVal || hi > maxAllowed || lo > hi) {
      return { error: `数值越界 "${part}"（允许 ${minVal}..${maxAllowed}）` };
    }
    for (let v = lo; v <= hi; v += step) {
      set.add(allowSevenAsZero && v === 7 ? 0 : v);
    }
  }
  if (set.size === 0) return { error: `无匹配值 "${s}"` };
  return { set };
}

function describeCronHuman(
  fields: string[],
  mins: Set<number>,
  hours: Set<number>,
  dows: Set<number>,
): string {
  const [fMin, fHr, fDom, fMon, fDow] = fields;
  let timePart = '';
  if (fMin.startsWith('*/') && fHr === '*') {
    timePart = `每隔 ${fMin.slice(2)} 分钟`;
  } else if (fMin === '0' && fHr === '*') {
    timePart = '每小时整点';
  } else if (fMin === '0' && fHr.startsWith('*/')) {
    timePart = `每隔 ${fHr.slice(2)} 小时整点`;
  } else if (mins.size === 1 && hours.size === 1) {
    timePart = `${pad2([...hours][0])}:${pad2([...mins][0])}`;
  } else if (mins.size === 1 && hours.size <= 4) {
    const m = pad2([...mins][0]);
    timePart = [...hours]
      .sort((a, b) => a - b)
      .map(h => `${pad2(h)}:${m}`)
      .join('、');
  } else {
    timePart = `${fHr === '*' ? '每小时' : `${fHr} 时`} ${fMin === '*' ? '每分钟' : `${fMin} 分`}`;
  }

  let dayPart = '';
  if (fMon !== '*') {
    dayPart += `${fMon} 月 `;
  }
  if (fDom === '*' && fDow === '*') {
    dayPart += fHr === '*' ? '' : '每天 ';
  } else if (fDom === '*') {
    const sorted = [...dows].sort((a, b) => a - b);
    if (sorted.length === 5 && sorted.join(',') === '1,2,3,4,5') dayPart += '工作日 ';
    else if (sorted.length === 2 && sorted.join(',') === '0,6') dayPart += '周末 ';
    else if (sorted.length === 7) dayPart += '每天 ';
    else dayPart += `每${sorted.map(w => WEEKDAY_NAMES[w]).join('、')} `;
  } else if (fDow === '*') {
    dayPart += `每月 ${fDom} 日 `;
  } else {
    dayPart += `每月 ${fDom} 日或每周 ${fDow} `;
  }
  return `${(dayPart + timePart).trim()} 执行`;
}

export function computeAutoSchedulePreview(
  tr?: AutomationTrigger | null,
  nowInput?: Date,
): SchedulePreviewResult {
  if (!tr) return { ok: true, human: '仅手动触发', nextRuns: [] };
  const kind = tr.kind || 'cron';
  const now = nowInput ? new Date(nowInput.getTime()) : new Date();

  if (kind === 'manual') {
    return { ok: true, human: '仅手动点击或 MCP 调用触发', nextRuns: [] };
  }
  if (kind === 'event') {
    const evLabel =
      tr.eventKind === 'task_failed'
        ? '任意任务执行失败时自动触发'
        : '任意任务执行完成时自动触发';
    return { ok: true, human: evLabel, nextRuns: [] };
  }
  if (kind === 'interval') {
    const mins = Number(tr.intervalMinutes);
    if (!Number.isFinite(mins) || mins < 1) {
      return { ok: false, error: '固定间隔分钟数须 >= 1' };
    }
    const rounded = Math.round(mins);
    const human =
      rounded >= 60 && rounded % 60 === 0
        ? `每隔 ${rounded / 60} 小时循环执行`
        : `每隔 ${rounded} 分钟循环执行`;
    const nextRuns = [1, 2, 3].map(k =>
      formatAutoPreviewStamp(new Date(now.getTime() + k * rounded * 60_000)),
    );
    return { ok: true, human, nextRuns };
  }
  if (kind === 'daily' || kind === 'weekly') {
    const parts = String(tr.timeOfDay || '09:00')
      .trim()
      .split(':');
    const hh = Number(parts[0]);
    const mm = Number(parts[1]);
    if (
      parts.length !== 2 ||
      !Number.isInteger(hh) ||
      !Number.isInteger(mm) ||
      hh < 0 ||
      hh > 23 ||
      mm < 0 ||
      mm > 59
    ) {
      return { ok: false, error: '时间格式须为合法 24 小时制 HH:MM' };
    }
    const hhmm = `${pad2(hh)}:${pad2(mm)}`;
    if (kind === 'daily') {
      const nextRuns: string[] = [];
      let cur = new Date(now.getFullYear(), now.getMonth(), now.getDate(), hh, mm, 0, 0);
      if (cur <= now) cur.setDate(cur.getDate() + 1);
      for (let i = 0; i < 3; i++) {
        nextRuns.push(formatAutoPreviewStamp(cur));
        cur = new Date(cur.getFullYear(), cur.getMonth(), cur.getDate() + 1, hh, mm, 0, 0);
      }
      return { ok: true, human: `每天 ${hhmm} 执行`, nextRuns };
    }
    const wDays = new Set(
      Array.isArray(tr.weekdays)
        ? tr.weekdays.map(Number).filter(n => Number.isInteger(n) && n >= 0 && n <= 6)
        : [],
    );
    if (wDays.size === 0) {
      return { ok: false, error: '每周定时至少需要选择 1 个星期' };
    }
    const sorted = [...wDays].sort((a, b) => (a === 0 ? 7 : a) - (b === 0 ? 7 : b));
    const human =
      sorted.length === 5 && sorted.join(',') === '1,2,3,4,5'
        ? `每个工作日 ${hhmm} 执行`
        : `每${sorted.map(w => WEEKDAY_NAMES[w]).join('、')} ${hhmm} 执行`;
    const nextRuns: string[] = [];
    const cursor = new Date(now.getFullYear(), now.getMonth(), now.getDate(), hh, mm, 0, 0);
    for (let off = 0; off < 28 && nextRuns.length < 3; off++) {
      const cand = new Date(
        cursor.getFullYear(),
        cursor.getMonth(),
        cursor.getDate() + off,
        hh,
        mm,
        0,
        0,
      );
      if (cand > now && wDays.has(cand.getDay())) {
        nextRuns.push(formatAutoPreviewStamp(cand));
      }
    }
    return { ok: true, human, nextRuns };
  }

  // Standard 5-field Cron expression matching backend scheduler.NextCronTime
  const rawExpr = String(tr.cronExpr || '').trim();
  const fields = rawExpr.split(/\s+/).filter(Boolean);
  if (fields.length !== 5) {
    return { ok: false, error: 'Cron 表达式须为 5 段（分 时 日 月 周），例如 0 9 * * 1-5' };
  }
  const mins = parseCronField(fields[0], 0, 59, false);
  if (mins.error || !mins.set) return { ok: false, error: `分钟字段错误：${mins.error}` };
  const hours = parseCronField(fields[1], 0, 23, false);
  if (hours.error || !hours.set) return { ok: false, error: `小时字段错误：${hours.error}` };
  const doms = parseCronField(fields[2], 1, 31, false);
  if (doms.error || !doms.set) return { ok: false, error: `日期字段错误：${doms.error}` };
  const mons = parseCronField(fields[3], 1, 12, false);
  if (mons.error || !mons.set) return { ok: false, error: `月份字段错误：${mons.error}` };
  const dows = parseCronField(fields[4], 0, 6, true);
  if (dows.error || !dows.set) return { ok: false, error: `星期字段错误：${dows.error}` };

  const domWild = fields[2] === '*';
  const dowWild = fields[4] === '*';
  const nextRuns: string[] = [];
  let cur = new Date(now.getTime());
  cur.setSeconds(0, 0);
  cur = new Date(cur.getTime() + 60_000);
  const limitMs = cur.getTime() + 4 * 366 * 86_400_000;
  let guard = 0;

  while (cur.getTime() < limitMs && nextRuns.length < 3 && guard < 100_000) {
    guard++;
    if (!mons.set.has(cur.getMonth() + 1)) {
      cur = new Date(cur.getFullYear(), cur.getMonth() + 1, 1, 0, 0, 0, 0);
      continue;
    }
    const dayOK =
      domWild && dowWild
        ? true
        : domWild
          ? dows.set.has(cur.getDay())
          : dowWild
            ? doms.set.has(cur.getDate())
            : doms.set.has(cur.getDate()) || dows.set.has(cur.getDay());
    if (!dayOK) {
      cur = new Date(cur.getFullYear(), cur.getMonth(), cur.getDate() + 1, 0, 0, 0, 0);
      continue;
    }
    if (!hours.set.has(cur.getHours())) {
      const nextH = new Date(
        cur.getFullYear(),
        cur.getMonth(),
        cur.getDate(),
        cur.getHours() + 1,
        0,
        0,
        0,
      );
      cur = nextH > cur ? nextH : new Date(cur.getTime() + 3_600_000);
      continue;
    }
    if (!mins.set.has(cur.getMinutes())) {
      cur = new Date(cur.getTime() + 60_000);
      continue;
    }
    nextRuns.push(formatAutoPreviewStamp(cur));
    cur = new Date(cur.getTime() + 60_000);
  }
  if (nextRuns.length === 0) {
    return { ok: false, error: '未来几年内没有匹配该 Cron 表达式的时间' };
  }
  const human = describeCronHuman(fields, mins.set, hours.set, dows.set);
  return { ok: true, human, nextRuns };
}

export function createBlankAutomationRule(defaultStationId = 'orca'): AutomationRule {
  return {
    id: '',
    runOnHostId: '',
    name: '',
    description: '',
    enabled: true,
    trigger: {
      kind: 'cron',
      cronExpr: '0 9 * * 1-5',
      intervalMinutes: 60,
      timeOfDay: '09:00',
      weekdays: [1, 2, 3, 4, 5],
      eventKind: 'task_completed',
    },
    prompt: '',
    stationId: defaultStationId || 'orca',
    subAgent: '',
    model: '',
    effort: '',
    repoPath: '',
    isCodeTask: false,
    permissionMode: 'autonomous_local',
    autoAccept: false,
    skipIfRunning: true,
    callbacks: [],
  };
}

export function cloneAutomationRule(rule: AutomationRule): AutomationRule {
  return {
    ...rule,
    id: '',
    name: rule.name ? `${rule.name} (副本)` : '新自动化规则 (副本)',
    trigger: {
      ...(rule.trigger || { kind: 'cron' }),
      weekdays: Array.isArray(rule.trigger?.weekdays) ? [...rule.trigger.weekdays] : undefined,
    },
    callbacks: Array.isArray(rule.callbacks)
      ? rule.callbacks.map(cb => ({
          ...cb,
          headers: cb.headers ? { ...cb.headers } : undefined,
        }))
      : [],
    lastRunAt: null,
    nextRunAt: null,
    lastStatus: '',
    runCount: 0,
  };
}

export function createBlankCallback(kind: AutomationCallbackKind = 'webhook'): AutomationCallback {
  return {
    id: `cb_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 6)}`,
    kind,
    enabled: true,
    onStatus: 'all',
    url: '',
    secret: '',
    dingTalkMode: 'group',
    dingTalkTarget: '',
    followUpTitle: '',
    followUpPrompt: '',
  };
}

export function validateAutomationDraft(rule: AutomationRule): string | null {
  if (!String(rule.name || '').trim()) return '请填写自动化规则名称';
  if (!String(rule.prompt || '').trim()) return '请填写执行提示词（Prompt）';
  const pv = computeAutoSchedulePreview(rule.trigger);
  if (!pv.ok) return pv.error || '触发规则配置无效';
  return null;
}

export function buildAutoAdvSummary(rule: AutomationRule): string {
  const permMap: Record<string, string> = {
    readonly: '只读调研',
    editable: '可读写代码',
    autonomous_local: '全自动本地',
  };
  const effMap: Record<string, string> = {
    low: '低思考',
    medium: '中思考',
    high: '高思考',
    xhigh: '超高思考',
    max: 'Max',
  };
  const parts: string[] = [];
  if (rule.subAgent) parts.push(rule.subAgent);
  if (rule.model) parts.push(rule.model);
  if (rule.effort) parts.push(effMap[rule.effort] || rule.effort);
  parts.push(permMap[rule.permissionMode || 'autonomous_local'] || '全自动本地');
  if (rule.isCodeTask) parts.push('记录 Git');
  return parts.join(' · ');
}

export function normalizeRuleForCompare(rule: AutomationRule | null): string {
  if (!rule) return '';
  const tr = rule.trigger || { kind: 'cron' };
  return JSON.stringify({
    name: String(rule.name || '').trim(),
    runOnHostId: String(rule.runOnHostId || '').trim(),
    description: String(rule.description || '').trim(),
    enabled: Boolean(rule.enabled),
    prompt: String(rule.prompt || '').trim(),
    stationId: rule.stationId || '',
    subAgent: rule.subAgent || '',
    model: rule.model || '',
    effort: rule.effort || '',
    repoPath: rule.repoPath || '',
    isCodeTask: Boolean(rule.isCodeTask),
    permissionMode: rule.permissionMode || 'autonomous_local',
    autoAccept: Boolean(rule.autoAccept),
    skipIfRunning: Boolean(rule.skipIfRunning),
    maxRetainRuns: Math.max(0, Number(rule.maxRetainRuns) || 0),
    maxRetainDays: Math.max(0, Number(rule.maxRetainDays) || 0),
    trigger: {
      kind: tr.kind || 'cron',
      cronExpr: String(tr.cronExpr || '').trim(),
      intervalMinutes: Number(tr.intervalMinutes) || 60,
      timeOfDay: String(tr.timeOfDay || '09:00').trim(),
      weekdays: Array.isArray(tr.weekdays) ? [...tr.weekdays].sort((a, b) => a - b) : [],
      eventKind: tr.eventKind || 'task_completed',
    },
    callbacks: (rule.callbacks || []).map(cb => ({
      kind: cb.kind,
      enabled: cb.enabled !== false,
      onStatus: cb.onStatus || 'all',
      url: String(cb.url || '').trim(),
      secret: String(cb.secret || '').trim(),
      dingTalkMode: cb.dingTalkMode || 'group',
      dingTalkTarget: String(cb.dingTalkTarget || '').trim(),
      followUpTitle: String(cb.followUpTitle || '').trim(),
      followUpPrompt: String(cb.followUpPrompt || '').trim(),
    })),
  });
}

export type AutomationSyncKeyAction =
  | 'mobile.saveAutomation'
  | 'mobile.deleteAutomation'
  | 'mobile.toggleAutomation'
  | 'mobile.runAutomationNow'
  | 'mobile.listAutomationRuns'
  | 'mobile.clearAutomationRuns';

/**
 * Enriches mobile automation RPC payloads with `syncKey: rule?.syncKey || undefined`
 * so cross-host automation edits, toggles, runs, and run queries resolve reliably even when
 * local SQLite automation IDs differ across PCs in a Sync Space.
 */
export function buildAutomationRpcPayload(
  action: AutomationSyncKeyAction,
  payload: Record<string, unknown>,
  rule?: Pick<AutomationRule, 'id' | 'syncKey'> | null,
  rules?: ReadonlyArray<Pick<AutomationRule, 'id' | 'syncKey'>>,
): Record<string, unknown> {
  const directSyncKey =
    (typeof payload.syncKey === 'string' && payload.syncKey.trim()) ||
    (rule?.syncKey ? String(rule.syncKey).trim() : '');
  let resolvedSyncKey = directSyncKey;
  if (!resolvedSyncKey && Array.isArray(rules)) {
    const lookupId = String(
      rule?.id ||
        (action === 'mobile.clearAutomationRuns' || action === 'mobile.listAutomationRuns'
          ? payload.automationId
          : payload.id) ||
        '',
    ).trim();
    if (lookupId) {
      const matched = rules.find(r => r && r.id === lookupId && r.syncKey);
      if (matched?.syncKey) resolvedSyncKey = String(matched.syncKey).trim();
    }
  }
  return {
    ...payload,
    syncKey: resolvedSyncKey || undefined,
  };
}
