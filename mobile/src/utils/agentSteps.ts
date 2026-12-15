import type { TaskStep } from '../types';

export type StepRole = 'user' | 'assistant' | 'diff' | 'error' | 'process';

export interface CleanedStep {
  id: string | number;
  ts: string;
  rawKind: string;
  label: string;
  role: StepRole;
  title: string;
  diff: string;
  raw: string;
}

export type ConversationItem =
  | { type: 'user'; step: CleanedStep }
  | { type: 'assistant'; step: CleanedStep }
  | { type: 'diff'; step: CleanedStep }
  | { type: 'error'; step: CleanedStep }
  | { type: 'process_group'; steps: CleanedStep[]; summary: string; ts: string };

export function stripAnsiLite(raw: string): string {
  return String(raw || '')
    .replace(/\u001b\][^\u0007\u001b]*(?:\u0007|\u001b\\)/g, '')
    .replace(/\u001b\[[0-9;?]*[ -/]*[@-~]/g, '')
    .replace(/\u001b[@-Z\\-_]/g, '')
    .replace(/\r\n/g, '\n')
    .replace(/\r/g, '\n');
}

/**
 * Translates raw backend step kinds into natural Chinese labels (no raw `SYSTEM` / `TOOL` badges).
 */
export function localizeStepKind(kindRaw: string): string {
  const k = (kindRaw || '').trim().toLowerCase();
  if (!k) return '进度';
  if (k.includes('err') || k.includes('fail')) return '异常';
  if (k.includes('diff') || k.includes('edit') || k.includes('write') || k.includes('file')) return '改动';
  if (k.includes('cmd') || k.includes('shell') || k.includes('exec') || k.includes('bash') || k.includes('run')) return '命令';
  if (k.includes('think') || k.includes('plan')) return '思考';
  if (k.includes('tool') || k.includes('search') || k.includes('read')) return '工具';
  if (k.includes('user') || k.includes('prompt')) return '指令';
  if (k.includes('sys') || k.includes('init') || k.includes('status') || k.includes('info')) return '系统';
  if (k.includes('assistant') || k.includes('reply') || k.includes('msg') || k.includes('summary') || k.includes('done')) return '回复';
  return '进度';
}

/**
 * Cleans internal debug clutter (CLI bullet dots, `term_<uuid>` IDs, `模式=autonomous_local`, verbose launch boilerplate)
 * so mobile step rows read cleanly like T3 Code / Orca.
 */
export function sanitizeStepTitle(rawTitle: string): string {
  let s = stripAnsiLite(rawTitle).trim();
  if (!s) return '';

  // Remove duplicate leading CLI glyphs (`● `, `• `, `○ `)
  s = s.replace(/^[●•○◯▸]\s+/, '');

  // Condense verbose workspace init line
  const initM = s.match(/^Init workspace\s*\(([^)]+)\)(.*)$/i);
  if (initM) {
    const ws = initM[1].trim();
    const rest = initM[2] || '';
    const modelM = rest.match(/模型[=：:]\s*([^\s·]+)/);
    return modelM ? `初始化工作区 ${ws} · ${modelM[1]}` : `初始化工作区 ${ws}`;
  }

  // Condense verbose Orca visible-session launch message & hide internal UUID `term_xxx`
  const orcaOpenM = s.match(/^Orca\s*桌面端已打开可见会话[（(]([^）)]+)[）)]/i);
  if (orcaOpenM) {
    const cleanedInner = orcaOpenM[1]
      .replace(/[·•]\s*终端[：:]\s*term_[A-Za-z0-9-]+/gi, '')
      .replace(/终端[：:]\s*term_[A-Za-z0-9-]+/gi, '')
      .replace(/\s*[·•]\s*$/, '')
      .trim();
    return cleanedInner ? `已在 Orca 打开会话（${cleanedInner}）` : '已在 Orca 打开会话';
  }

  // Strip stray internal terminal UUIDs & permission-mode enums anywhere else
  s = s
    .replace(/\s*[·•]\s*模式[=：:]\s*[a-z_]+/gi, '')
    .replace(/\s*[·•]\s*终端[：:]\s*term_[A-Za-z0-9-]+/gi, '')
    .replace(/\bterm_[0-9a-f]{8}-[0-9a-f-]{12,}\b/gi, '终端会话');

  return s.trim();
}

const TOOL_CMD_PREFIX_RE =
  /^(?:Init workspace|Orca\s*·|已在 Orca 打开会话|Explored\s+\d+|Read\s+|Wrote\s+|Edited\s+|Ran\s*\(|Ran\s+|Called\s+|Used\s+|Searched\s+|Created\s+|Updated\s+|Deleted\s+|Thinking\b|Thought\b|Running\b|\$env:|python\s|git\s|npm\s|go\s|pwsh\s)/i;

export function hasBlockMarkdown(raw?: string | null): boolean {
  const s = String(raw || '').trim();
  if (!s) return false;
  if (s.includes('\n')) return true;
  return /(?:^|\s)(?:#{1,6}\s|---\s|>\s|```|\|\s*---)/.test(s);
}

export function classifyStep(st: TaskStep, idx: number): CleanedStep {
  const kindRaw = String(st.kind || '').trim();
  const k = kindRaw.toLowerCase();
  const rawTitle = stripAnsiLite(st.title || '').trim();
  let title = sanitizeStepTitle(rawTitle);
  const raw = stripAnsiLite(st.raw || '').trim();
  const diff = stripAnsiLite(st.diff || '').trim();
  const ts = String(st.ts || '').trim();

  const isToolOrSysKind =
    k.includes('tool') ||
    k.includes('cmd') ||
    k.includes('shell') ||
    k.includes('exec') ||
    k.includes('bash') ||
    k.includes('sys') ||
    k.includes('init') ||
    k.includes('think') ||
    k.includes('plan') ||
    k.includes('search') ||
    k.includes('read');

  const isProseMarkdownStep =
    !isToolOrSysKind &&
    !TOOL_CMD_PREFIX_RE.test(title) &&
    (hasBlockMarkdown(title) || hasBlockMarkdown(raw) || title.length >= 90);

  let role: StepRole = 'process';

  if (
    k.includes('err') ||
    k.includes('fail') ||
    /^(?:启动失败|执行失败|派发失败|失败[：:]|错误[：:])/.test(title)
  ) {
    role = 'error';
  } else if (diff) {
    role = 'diff';
  } else if (
    k.includes('user') ||
    k.includes('prompt') ||
    /^(?:派发补充说明|补充指令|用户指令|追问)[：:]/.test(title)
  ) {
    role = 'user';
    title = title.replace(/^(?:派发补充说明|补充指令|用户指令|追问)[：:]\s*/, '');
  } else if (
    ((k.includes('assistant') ||
      k.includes('reply') ||
      k.includes('msg') ||
      k.includes('summary') ||
      k.includes('done') ||
      k.includes('final') ||
      k.includes('answer')) &&
      !TOOL_CMD_PREFIX_RE.test(title)) ||
    isProseMarkdownStep
  ) {
    role = 'assistant';
  } else {
    role = 'process';
  }

  return {
    id: st.id ?? idx,
    ts,
    rawKind: kindRaw,
    label: role === 'user' ? '指令' : role === 'assistant' ? '回复' : localizeStepKind(kindRaw),
    role,
    title,
    diff,
    raw,
  };
}

function summarizeProcessGroup(steps: CleanedStep[]): string {
  if (steps.length === 1) {
    return steps[0].title || `${steps[0].label} 1 步`;
  }
  let initCnt = 0;
  let readCnt = 0;
  let cmdCnt = 0;
  let editCnt = 0;
  let thinkCnt = 0;
  for (const s of steps) {
    const low = `${s.rawKind} ${s.title}`.toLowerCase();
    if (/running|ran\b|cmd|shell|exec|bash|test|build|编译|测试/.test(low)) cmdCnt++;
    else if (/explor|read|search|grep|glob|查|检/.test(low)) readCnt++;
    else if (/edit|write|file|改动|修改/.test(low)) editCnt++;
    else if (/think|plan|思考/.test(low)) thinkCnt++;
    else if (/init workspace|orca|会话|检查桌面端|启动智能体|等待智能体|system/.test(low)) initCnt++;
  }
  if (initCnt === steps.length) {
    return `已完成环境初始化与会话启动（${steps.length} 步）`;
  }
  const parts: string[] = [];
  if (initCnt > 0) parts.push('初始化');
  if (readCnt > 0) parts.push('检索代码');
  if (editCnt > 0) parts.push('修改文件');
  if (cmdCnt > 0) parts.push('执行命令');
  if (thinkCnt > 0 && parts.length === 0) parts.push('分析思考');
  if (parts.length === 0) {
    return `已执行 ${steps.length} 步过程操作`;
  }
  return `已执行 ${steps.length} 步（${parts.slice(0, 3).join(' · ')}）`;
}

/**
 * Groups raw agent steps into a T3 Code / Orca-style conversation feed:
 * user prompts, assistant conclusions, code diffs, and errors stay prominent,
 * while consecutive system/init/tool/search steps collapse into a single compact row.
 */
export function buildAgentConversationGroups(steps: TaskStep[]): ConversationItem[] {
  if (!steps || steps.length === 0) return [];
  const items: ConversationItem[] = [];
  let procBuf: CleanedStep[] = [];

  const flushProc = () => {
    if (procBuf.length === 0) return;
    items.push({
      type: 'process_group',
      steps: procBuf,
      summary: summarizeProcessGroup(procBuf),
      ts: procBuf[procBuf.length - 1].ts || procBuf[0].ts || '',
    });
    procBuf = [];
  };

  for (let i = 0; i < steps.length; i++) {
    const c = classifyStep(steps[i], i);
    if (!c.title && !c.diff && !c.raw) continue;
    if (c.role === 'process') {
      procBuf.push(c);
    } else {
      flushProc();
      if (c.role === 'user') items.push({ type: 'user', step: c });
      else if (c.role === 'diff') items.push({ type: 'diff', step: c });
      else if (c.role === 'error') items.push({ type: 'error', step: c });
      else items.push({ type: 'assistant', step: c });
    }
  }
  flushProc();
  return items;
}

export interface DueBadgeInfo {
  label: string;
  tone: 'err' | 'warn' | 'muted';
}

/**
 * Formats StarHelm task `dueAt` (`今日`, `12-12 18:00`, `2026-12-12 23:59`, `01-18`, ISO)
 * into a concise mobile deadline badge with overdue / today / upcoming visual tone.
 */
export function formatDueBadge(dueRaw?: string | null, isDone = false, nowMs = Date.now()): DueBadgeInfo | null {
  const s = String(dueRaw || '').trim();
  if (!s) return null;

  const now = new Date(nowMs);
  const startOfToday = new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime();
  const endOfToday = startOfToday + 24 * 60 * 60 * 1000 - 1;

  if (s.includes('今日') || s.includes('今天')) {
    const timePart = s.replace(/今日|今天/g, '').trim();
    const hmM = timePart.match(/^(\d{1,2}):(\d{2})$/);
    if (!isDone && hmM) {
      const hh = Number(hmM[1]);
      const mm = Number(hmM[2]);
      if (hh >= 0 && hh <= 23 && mm >= 0 && mm <= 59 && !((hh === 0 && mm === 0) || (hh === 23 && mm === 59))) {
        const dueMs = new Date(now.getFullYear(), now.getMonth(), now.getDate(), hh, mm, 59).getTime();
        if (dueMs < nowMs) {
          return {
            label: `已逾期 · 今日 ${timePart}`,
            tone: 'err',
          };
        }
      }
    }
    return {
      label: timePart ? `今日 ${timePart} 截止` : '今日截止',
      tone: isDone ? 'muted' : 'warn',
    };
  }
  if (s.includes('明天') || s.includes('明日')) {
    const timePart = s.replace(/明天|明日/g, '').trim();
    return {
      label: timePart ? `明日 ${timePart} 截止` : '明日截止',
      tone: 'muted',
    };
  }

  let parsedMs: number | null = null;
  let shortDisplay = s;

  // Match YYYY-MM-DD( HH:MM)? or MM-DD( HH:MM)?
  const fullM = s.match(/^(\d{4})[-/](\d{1,2})[-/](\d{1,2})(?:[T\s](\d{1,2}):(\d{2}))?/);
  const mdM = !fullM ? s.match(/^(\d{1,2})[-/](\d{1,2})(?:\s+(\d{1,2}):(\d{2}))?/) : null;

  if (fullM) {
    const y = Number(fullM[1]);
    const mo = Number(fullM[2]);
    const d = Number(fullM[3]);
    const hh = fullM[4] !== undefined ? Number(fullM[4]) : 23;
    const mm = fullM[5] !== undefined ? Number(fullM[5]) : 59;
    parsedMs = new Date(y, mo - 1, d, hh, mm, 59).getTime();
    const pad = (n: number) => String(n).padStart(2, '0');
    shortDisplay =
      y === now.getFullYear()
        ? `${pad(mo)}-${pad(d)}${fullM[4] !== undefined ? ` ${pad(hh)}:${pad(mm)}` : ''}`
        : `${y}-${pad(mo)}-${pad(d)}`;
  } else if (mdM) {
    const mo = Number(mdM[1]);
    const d = Number(mdM[2]);
    const hh = mdM[3] !== undefined ? Number(mdM[3]) : 23;
    const mm = mdM[4] !== undefined ? Number(mdM[4]) : 59;
    let y = now.getFullYear();
    const cand = new Date(y, mo - 1, d, hh, mm, 59).getTime();
    // Handle year-wrap (e.g. Dec showing Jan 18)
    if (cand < nowMs - 180 * 24 * 60 * 60 * 1000) {
      y += 1;
    }
    parsedMs = new Date(y, mo - 1, d, hh, mm, 59).getTime();
    const pad = (n: number) => String(n).padStart(2, '0');
    shortDisplay = `${pad(mo)}-${pad(d)}${mdM[3] !== undefined ? ` ${pad(hh)}:${pad(mm)}` : ''}`;
  } else {
    const d = Date.parse(s);
    if (!Number.isNaN(d)) parsedMs = d;
  }

  if (isDone || parsedMs === null) {
    return { label: `截止 ${shortDisplay}`, tone: 'muted' };
  }
  if (parsedMs < nowMs) {
    return { label: `已逾期 · ${shortDisplay}`, tone: 'err' };
  }
  if (parsedMs >= startOfToday && parsedMs <= endOfToday) {
    return { label: `今日截止 · ${shortDisplay.replace(/^\d{2}-\d{2}\s*/, '') || '今日'}`, tone: 'warn' };
  }
  return { label: `截止 ${shortDisplay}`, tone: 'muted' };
}

export function computePostponedDue(dueRaw?: string | null, nowMs = Date.now(), targetDate = ''): string {
  const now = new Date(nowMs);
  const pad = (n: number) => String(n).padStart(2, '0');
  const day =
    String(targetDate || '').trim() ||
    `${now.getFullYear()}-${pad(now.getMonth() + 1)}-${pad(now.getDate())}`;
  let hm = '23:59';
  const m = String(dueRaw || '').match(/(?:^|\D)(\d{2}):(\d{2})(?:$|\D)/);
  if (m) {
    const hh = Number(m[1]);
    const mm = Number(m[2]);
    if (hh >= 0 && hh <= 23 && mm >= 0 && mm <= 59 && !(hh === 0 && mm === 0)) {
      hm = `${pad(hh)}:${pad(mm)}`;
    }
  }
  return `${day} ${hm}`;
}

export function sortTasksByUpdatedDesc<T extends { updatedAt?: string; createdAt?: string }>(list: T[]): T[] {
  return [...list].sort((a, b) => {
    const ta = Date.parse(a.updatedAt || a.createdAt || '') || 0;
    const tb = Date.parse(b.updatedAt || b.createdAt || '') || 0;
    return tb - ta;
  });
}
