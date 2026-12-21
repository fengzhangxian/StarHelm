import type {
  MobileStationOption,
  MobileStationSubAgent,
  MobileTaskDetail,
  RepoEntry,
  SplitRoleConfig,
  SubtaskSplitItem,
  SubtaskSplitProposal,
  YunxiaoWorkitemTypeOption,
} from '../types';

export interface SplitRoleOption {
  value: string;
  label: string;
  owner: 'self' | 'other';
  tone: string;
}

export const SPLIT_ROLE_TONES = ['app', 'algo', 'self', 'other', 'fe', 'qa', 'ops', 'data'] as const;

export const SPLIT_ROLE_TONE_COLORS: Record<string, string> = {
  app: '#38bdf8',
  algo: '#a78bfa',
  self: '#34d399',
  other: '#2dd4bf',
  fe: '#fbbf24',
  qa: '#fb7185',
  ops: '#fb923c',
  data: '#818cf8',
};

export const SPLIT_ROLE_TONE_LIGHT_COLORS: Record<string, string> = {
  app: '#0284c7',
  algo: '#7c3aed',
  self: '#059669',
  other: '#0d9488',
  fe: '#b45309',
  qa: '#e11d48',
  ops: '#ea580c',
  data: '#4f46e5',
};

export function splitRoleToneColor(tone?: string, mode: 'dark' | 'light' = 'dark'): string {
  const k = String(tone || '').toLowerCase();
  if (mode === 'light') {
    return SPLIT_ROLE_TONE_LIGHT_COLORS[k] || '#0d9488';
  }
  return SPLIT_ROLE_TONE_COLORS[k] || '#2dd4bf';
}

export const SPLIT_ROLE_OPTIONS: SplitRoleOption[] = [
  { value: 'app', label: 'APP 开发', owner: 'other', tone: 'app' },
  { value: 'algorithm', label: '算法支持', owner: 'other', tone: 'algo' },
  { value: 'backend_self', label: '后端（自己）', owner: 'self', tone: 'self' },
  { value: 'backend_other', label: '后端（其他服务）', owner: 'other', tone: 'other' },
  { value: 'frontend', label: '前端 / Web', owner: 'other', tone: 'fe' },
  { value: 'qa', label: '测试验收', owner: 'other', tone: 'qa' },
];

export function normalizeSplitRoleOptions(roles?: SplitRoleConfig[] | null): SplitRoleOption[] {
  if (!Array.isArray(roles) || roles.length === 0) return SPLIT_ROLE_OPTIONS;
  const out: SplitRoleOption[] = [];
  const seen = new Set<string>();
  for (const r of roles) {
    if (!r) continue;
    const val = String(r.id || '').trim().toLowerCase();
    const lbl = String(r.label || '').trim();
    if (!val || !lbl || seen.has(val)) continue;
    seen.add(val);
    const toneRaw = String(r.tone || '').toLowerCase();
    const tone = SPLIT_ROLE_TONE_COLORS[toneRaw]
      ? toneRaw
      : SPLIT_ROLE_TONES[out.length % SPLIT_ROLE_TONES.length];
    out.push({
      value: val,
      label: lbl,
      owner: r.ownerScope === 'self' ? 'self' : 'other',
      tone,
    });
  }
  return out.length > 0 ? out : SPLIT_ROLE_OPTIONS;
}

export function splitRoleMeta(role?: string, customRoles?: SplitRoleOption[]): SplitRoleOption {
  const k = String(role || '').toLowerCase();
  const list = customRoles && customRoles.length > 0 ? customRoles : SPLIT_ROLE_OPTIONS;
  const hit = list.find(r => r.value === k) || SPLIT_ROLE_OPTIONS.find(r => r.value === k);
  if (hit) return hit;
  return {
    value: k || 'backend_self',
    label: k ? String(role) : '后端（自己）',
    owner: 'other',
    tone: 'other',
  };
}

export function isSplitHostStation(stationId: string): boolean {
  return stationId === 'orca' || stationId === 't3code';
}

export function getSplitSubAgentsForStation(
  stations: MobileStationOption[],
  stationId: string,
): MobileStationSubAgent[] {
  if (!isSplitHostStation(stationId)) return [];
  const host = stations.find(s => s.id === stationId);
  if (Array.isArray(host?.subAgents) && host.subAgents.length > 0) {
    return host.subAgents.filter(a => a && a.id);
  }
  const byId = Object.fromEntries(stations.map(s => [s.id, s]));
  if (stationId === 't3code') {
    return [
      { id: 'claudeAgent', name: 'Claude Code', availableModels: byId.claude?.availableModels || ['opus', 'sonnet', 'haiku'] },
      { id: 'antigravity', name: 'Antigravity', availableModels: byId.agy?.availableModels || ['gemini-4-neon-high', 'gemini-4-neon'] },
      { id: 'codex', name: 'Codex', availableModels: byId.codex?.availableModels || ['gpt-5.4', 'o3'] },
    ];
  }
  return [
    { id: 'claude', name: 'Claude Code', availableModels: byId.claude?.availableModels || ['sonnet', 'opus', 'haiku'] },
    { id: 'antigravity', name: 'Antigravity', availableModels: byId.agy?.availableModels || ['gemini-4-neon-high', 'gemini-4-neon'] },
    { id: 'codex', name: 'Codex', availableModels: byId.codex?.availableModels || ['gpt-5.4', 'o3'] },
    { id: 'cursor', name: 'Cursor', availableModels: byId.cursor?.availableModels || ['auto', 'claude-4-sonnet'] },
  ];
}

export function getSplitModelsForStation(
  stations: MobileStationOption[],
  stationId: string,
  subAgentId: string,
): string[] {
  const models: string[] = [];
  const seen = new Set<string>();
  const pushM = (m?: string) => {
    const s = String(m || '').trim();
    if (!s || seen.has(s.toLowerCase())) return;
    seen.add(s.toLowerCase());
    models.push(s);
  };
  if (isSplitHostStation(stationId)) {
    const subs = getSplitSubAgentsForStation(stations, stationId);
    const target = String(subAgentId || '').trim().toLowerCase();
    const hit =
      (target && subs.find(a => a.id.toLowerCase() === target)) ||
      subs.find(a => a.default) ||
      subs[0];
    if (hit) {
      const driverLow = String(hit.driver || hit.id || '').toLowerCase();
      const directId =
        driverLow === 'antigravity' || driverLow === 'agy'
          ? 'agy'
          : driverLow === 'claude' || driverLow === 'claudeagent'
            ? 'claude'
            : driverLow;
      const directSt = stations.find(s => s.id === directId);
      if (Array.isArray(directSt?.availableModels)) {
        directSt.availableModels.forEach(pushM);
      }
      if (hit.defaultModel) pushM(hit.defaultModel);
      (hit.availableModels || []).forEach(pushM);
    }
    return models;
  }
  const st = stations.find(s => s.id === stationId);
  if (st?.defaultModel) pushM(st.defaultModel);
  if (Array.isArray(st?.availableModels)) st.availableModels.forEach(pushM);
  return models;
}

export function splitStationSupportsEffort(stationId: string, subAgentId: string): boolean {
  const id = String(stationId || '');
  if (id === '' || id === 'claude' || id === 'codex' || id === 'agy') return true;
  if (isSplitHostStation(id)) {
    return String(subAgentId || '').toLowerCase() !== 'cursor';
  }
  return false;
}

export function collectSplitRepoCandidates(
  task: Pick<MobileTaskDetail, 'workspacePath' | 'repoPath' | 'repo'>,
  repos: RepoEntry[],
  selectedPaths: string[] = [],
): Array<{ path: string; label: string; isCurrent: boolean; description?: string; excludeFromSplit?: boolean }> {
  const cfgByPath = new Map<string, RepoEntry>();
  for (const r of repos || []) {
    const k = String(r?.path || '').trim().toLowerCase();
    if (k && !cfgByPath.has(k)) cfgByPath.set(k, r);
  }
  const seen = new Set<string>();
  const list: Array<{ path: string; label: string; isCurrent: boolean; description?: string; excludeFromSplit?: boolean }> = [];
  const add = (p?: string, label?: string, isCurrent = false, desc?: string, excl?: boolean) => {
    const clean = String(p || '').trim();
    if (!clean) return;
    const key = clean.toLowerCase();
    if (seen.has(key)) return;
    seen.add(key);
    const meta = cfgByPath.get(key);
    const shortLbl =
      String(label || meta?.name || '').trim() || clean.replace(/\\/g, '/').split('/').pop() || clean;
    const effDesc = String(desc || meta?.description || '').trim();
    const effExcl = Boolean(excl || meta?.excludeFromSplit);
    list.push({ path: clean, label: shortLbl, isCurrent, description: effDesc, excludeFromSplit: effExcl });
  };
  if (task.workspacePath) add(task.workspacePath, task.repo, true);
  if (task.repoPath) add(task.repoPath, task.repo, true);
  for (const r of repos || []) add(r.path, r.name, false, r.description, r.excludeFromSplit);
  for (const p of selectedPaths) add(p, '', false);
  return list;
}

export function formatSplitMarkdownBlock(
  raw: string,
  listStyle: 'bullet' | 'ordered' = 'bullet',
): string {
  const text = String(raw || '').replace(/\r\n/g, '\n').trim();
  if (!text) return '';
  const isOrdered = listStyle === 'ordered';
  const boldLeadLabel = (line: string): string => {
    const m = line.match(/^(\d{1,2}\.\s+|[-*]\s+)([^：:\n*`\[\]]{2,20})([：:])(.*)$/);
    if (!m) return line;
    const [, prefix, rawLbl, colon, rest] = m;
    const label = rawLbl.trim();
    if (!label || /[，。；;,！？/\\]/.test(label) || /https?:|www\./i.test(label)) return line;
    if (colon === ':' && (!rest || (rest[0] !== ' ' && rest.charCodeAt(0) < 128))) return line;
    return `${prefix}**${label}**${colon}${rest}`;
  };
  const splitInlineSeq = (line: string): string[] | null => {
    const re = /(?:^|[。；;！？!?\s])(?:(\d{1,2})[)）、.]|[\(（](\d{1,2})[\)）])\s*/g;
    const hits: Array<{ num: number; markerBeg: number; contentAt: number }> = [];
    let m: RegExpExecArray | null;
    while ((m = re.exec(line)) !== null) {
      const num = Number(m[1] || m[2]);
      if (!Number.isFinite(num) || num < 1 || num > 20) continue;
      const end = m.index + m[0].length;
      if (end < line.length && line[end] >= '0' && line[end] <= '9') continue;
      let markerBeg = m.index;
      if (m.index > 0 || /[。；;！？!?\s]/.test(line[m.index])) {
        const inner = line.slice(m.index, end);
        const off = inner.search(/[\d(（]/);
        if (off > 0) markerBeg = m.index + off;
      }
      hits.push({ num, markerBeg, contentAt: end });
    }
    const chain: typeof hits = [];
    let want = 1;
    for (const h of hits) {
      if (h.num === want) {
        chain.push(h);
        want++;
      }
    }
    if (chain.length < 2) return null;
    const parts: string[] = [];
    const lead = line.slice(0, chain[0].markerBeg).trim();
    if (lead) parts.push(lead, '');
    for (let i = 0; i < chain.length; i++) {
      const h = chain[i];
      const segEnd = i + 1 < chain.length ? chain[i + 1].markerBeg : line.length;
      const seg = line.slice(h.contentAt, segEnd).trim();
      if (seg) parts.push(boldLeadLabel(isOrdered ? `${h.num}. ${seg}` : `- ${seg}`));
    }
    return parts.length >= 2 ? parts : null;
  };
  const out: string[] = [];
  let inFence = false;
  let ordSeq = 1;
  for (const rawLine of text.split('\n')) {
    const trimmed = rawLine.trim();
    if (trimmed.startsWith('```')) {
      inFence = !inFence;
      out.push(rawLine);
      continue;
    }
    if (inFence || !trimmed) {
      out.push(rawLine);
      continue;
    }
    if (trimmed.startsWith('#')) {
      ordSeq = 1;
      out.push(trimmed);
      continue;
    }
    const expanded = splitInlineSeq(trimmed);
    if (expanded) {
      out.push(...expanded);
      ordSeq += expanded.length;
      continue;
    }
    if (isOrdered) {
      const lm =
        trimmed.match(/^(?:\((\d{1,2})\)|（(\d{1,2})）|(\d{1,2})[)）、.]|[-*•·])\s+(.+)$/) ||
        trimmed.match(/^(?:\((\d{1,2})\)|（(\d{1,2})）|(\d{1,2})[)）、])\s*(.+)$/);
      if (lm) {
        out.push(boldLeadLabel(`${ordSeq}. ${lm[4].trim()}`));
        ordSeq++;
        continue;
      }
      out.push(`${ordSeq}. ${trimmed}`);
      ordSeq++;
      continue;
    }
    const nm = trimmed.match(/^(?:\((\d{1,2})\)|（(\d{1,2})）|(\d{1,2})[)）、])\s*(.+)$/);
    if (nm) {
      out.push(boldLeadLabel(`- ${nm[4].trim()}`));
      continue;
    }
    if (/^(?:\d{1,2}\.\s+|[-*]\s+)/.test(trimmed)) {
      out.push(boldLeadLabel(trimmed));
      continue;
    }
    out.push(rawLine);
  }
  return out.join('\n').replace(/\n{3,}/g, '\n\n').trim();
}

function getYunxiaoStyleHeadings(cat?: string): {
  bgHeading: string;
  bodyHeading: string;
  svcLabel: string;
} {
  const low = String(cat || '').trim().toLowerCase();
  if (low === 'req' || low === '需求' || low === '子需求') {
    return { bgHeading: '### 需求背景与目标', bodyHeading: '### 功能要求', svcLabel: '涉及范围' };
  }
  if (low === 'bug' || low === '缺陷' || low === '故障') {
    return { bgHeading: '### 问题现象与范围', bodyHeading: '### 排查与修复要求', svcLabel: '涉及服务' };
  }
  return { bgHeading: '### 背景与范围', bodyHeading: '### 任务要求', svcLabel: '涉及服务' };
}

export function buildDefaultYunxiaoSubtaskDesc(
  task: Pick<MobileTaskDetail, 'title' | 'srcLbl' | 'sourceUrl' | 'source'>,
  item: Pick<SubtaskSplitItem, 'description' | 'acceptance' | 'workitemCategory' | 'serviceName'>,
): string {
  const st = getYunxiaoStyleHeadings(item?.workitemCategory);
  const desc = formatSplitMarkdownBlock(item?.description || '', 'bullet');
  const acc = formatSplitMarkdownBlock(item?.acceptance || '', 'ordered');
  const metaBullets: string[] = [];
  if (task?.source === 'yunxiao') {
    let parentRef = String(task?.title || '').trim();
    let lbl = String(task?.srcLbl || '').trim();
    if (lbl.startsWith('云效 · ')) lbl = lbl.slice('云效 · '.length).trim();
    if (lbl) parentRef = parentRef ? `${lbl} · ${parentRef}` : lbl;
    const url = String(task?.sourceUrl || '').trim();
    if (url && parentRef) metaBullets.push(`- **关联原需求**：[${parentRef}](${url})`);
    else if (parentRef) metaBullets.push(`- **关联原需求**：${parentRef}`);
  }
  const svc = String(item?.serviceName || '').trim();
  if (svc && !desc.includes(`**${st.svcLabel}**`)) {
    metaBullets.push(`- **${st.svcLabel}**：${svc}`);
  }
  const sections: string[] = [];
  const hasCustomBg =
    desc.startsWith('### 背景') ||
    desc.startsWith('### 需求背景') ||
    desc.startsWith('### 问题现象');
  if (metaBullets.length > 0 && !hasCustomBg) {
    sections.push(`${st.bgHeading}\n\n${metaBullets.join('\n')}`);
  }
  if (desc) {
    sections.push(desc.startsWith('### ') ? desc : `${st.bodyHeading}\n\n${desc}`);
  }
  if (acc && !desc.includes('### 验收标准')) {
    sections.push(`### 验收标准\n\n${acc}`);
  }
  return sections.join('\n\n').trim();
}

export function getEffectiveYunxiaoSubtaskDesc(
  task: Pick<MobileTaskDetail, 'title' | 'srcLbl' | 'sourceUrl' | 'source'>,
  item: Pick<SubtaskSplitItem, 'description' | 'acceptance' | 'yunxiaoDescription' | 'workitemCategory' | 'serviceName'>,
): string {
  const custom = String(item?.yunxiaoDescription || '').trim();
  return custom || buildDefaultYunxiaoSubtaskDesc(task, item);
}

export function detectSplitDepCycles(items: Array<{ dependsOnIndex?: number }>): Set<number> {
  const inCycle = new Set<number>();
  const list = Array.isArray(items) ? items : [];
  for (let i = 0; i < list.length; i++) {
    const seen = new Map<number, number>();
    let cur = i;
    let step = 0;
    while (cur >= 0 && cur < list.length) {
      const prev = seen.get(cur);
      if (prev !== undefined) {
        for (const [k, sIdx] of seen.entries()) {
          if (sIdx >= prev) inCycle.add(k);
        }
        break;
      }
      seen.set(cur, step++);
      const nxt = Number(list[cur]?.dependsOnIndex);
      if (!Number.isInteger(nxt) || nxt < 0 || nxt >= list.length || nxt === cur) break;
      cur = nxt;
    }
  }
  return inCycle;
}

export function formatSplitDepOptionLabel(
  it: Pick<SubtaskSplitItem, 'title' | 'role'>,
  j: number,
  isReqMode: boolean,
  customRoles?: SplitRoleOption[],
): string {
  const rawTitle = String(it?.title || '').trim();
  const shortTitle = rawTitle.length > 14 ? `${rawTitle.slice(0, 14)}…` : rawTitle;
  if (isReqMode) {
    const rm = splitRoleMeta(it?.role, customRoles);
    const roleShort = rm.label.replace(/（.*?）/g, '');
    return shortTitle ? `#${j + 1} [${roleShort}] ${shortTitle}` : `#${j + 1} [${roleShort}]`;
  }
  return shortTitle ? `#${j + 1} ${shortTitle}` : `依赖子任务 #${j + 1}`;
}

export function computeSplitFooterStats(
  items: SubtaskSplitItem[],
  canCreateYunxiao: boolean,
): {
  validCount: number;
  yxPlanCount: number;
  localPlanCount: number;
  collabOnlyCount: number;
  unassignedOtherCount: number;
  hasCycle: boolean;
  cycleSet: Set<number>;
  summaryHint: string;
} {
  const valid = items.filter(it => String(it.title || '').trim().length > 0);
  const yxPlanCount = valid.filter(it => it.createYunxiao && canCreateYunxiao).length;
  const localPlanCount = valid.filter(it => it.createLocalTask).length;
  const collabOnlyCount = valid.filter(
    it => it.createYunxiao && canCreateYunxiao && !it.createLocalTask,
  ).length;
  const unassignedOtherCount = valid.filter(
    it =>
      it.createYunxiao &&
      canCreateYunxiao &&
      it.ownerScope === 'other' &&
      !String(it.assigneeId || '').trim(),
  ).length;
  const cycleSet = detectSplitDepCycles(items);
  const hasCycle = cycleSet.size > 0;
  const parts: string[] = [];
  if (hasCycle) parts.push('⚠ 存在循环依赖');
  if (unassignedOtherCount > 0) parts.push(`⚠ ${unassignedOtherCount} 条待选负责人`);
  if (yxPlanCount > 0) parts.push(`建 ${yxPlanCount} 条云效子单`);
  if (localPlanCount > 0) parts.push(`${localPlanCount} 条进我的待办`);
  if (collabOnlyCount > 0) parts.push(`${collabOnlyCount} 条仅协作追踪`);
  return {
    validCount: valid.length,
    yxPlanCount,
    localPlanCount,
    collabOnlyCount,
    unassignedOtherCount,
    hasCycle,
    cycleSet,
    summaryHint: parts.join(' · '),
  };
}

export function hasSplitSubConstraint(proposal: SubtaskSplitProposal | null): boolean {
  const types = Array.isArray(proposal?.workitemTypes) ? proposal.workitemTypes : [];
  return types.some(x => Boolean(x && x.subCompatible === true));
}

export function getSplitTypesForCat(
  proposal: SubtaskSplitProposal | null,
  cat: string,
): YunxiaoWorkitemTypeOption[] {
  const types = Array.isArray(proposal?.workitemTypes) ? proposal.workitemTypes : [];
  const want = cat === 'Req' ? 'Req' : cat === 'Bug' ? 'Bug' : 'Task';
  return types.filter(x => x && x.id && x.category === want);
}

export function resolveSplitTypeForCat(
  proposal: SubtaskSplitProposal | null,
  cat: string,
  preferredId = '',
): { id: string; name: string } {
  const types = Array.isArray(proposal?.workitemTypes) ? proposal.workitemTypes : [];
  const want = cat === 'Req' ? 'Req' : cat === 'Bug' ? 'Bug' : 'Task';
  if (preferredId) {
    const exact = types.find(x => x && x.id === preferredId && x.category === want);
    if (exact) return { id: exact.id, name: exact.name || want };
  }
  const catTypes = types.filter(x => x && x.id && x.category === want);
  const defaultId =
    want === 'Req'
      ? proposal?.defaultReqTypeId
      : want === 'Bug'
        ? proposal?.defaultBugTypeId
        : proposal?.defaultTaskTypeId;
  const fallbackName = want === 'Req' ? '需求' : want === 'Bug' ? '缺陷' : '任务';

  if (hasSplitSubConstraint(proposal)) {
    const compatTypes = catTypes.filter(x => x.subCompatible === true);
    if (compatTypes.length > 0) {
      if (defaultId) {
        const defCompat = compatTypes.find(x => x.id === defaultId);
        if (defCompat) return { id: defCompat.id, name: defCompat.name || fallbackName };
      }
      const sysDefCompat = compatTypes.find(x => x.systemDefault === true);
      if (sysDefCompat) return { id: sysDefCompat.id, name: sysDefCompat.name || fallbackName };
      return { id: compatTypes[0].id, name: compatTypes[0].name || fallbackName };
    }
  }

  if (defaultId) {
    const m = types.find(x => x && x.id === defaultId);
    return { id: defaultId, name: m?.name || fallbackName };
  }
  const sysDef = catTypes.find(x => x.systemDefault === true);
  if (sysDef) return { id: sysDef.id, name: sysDef.name || fallbackName };
  const found = catTypes[0];
  return found
    ? { id: found.id, name: found.name }
    : { id: '', name: fallbackName };
}

export function isSplitTypeSubCompatible(
  proposal: SubtaskSplitProposal | null,
  cat: string,
  preferredId = '',
): boolean {
  if (!hasSplitSubConstraint(proposal)) return true;
  const types = Array.isArray(proposal?.workitemTypes) ? proposal.workitemTypes : [];
  const want = cat === 'Req' ? 'Req' : cat === 'Bug' ? 'Bug' : 'Task';
  const resolved = resolveSplitTypeForCat(proposal, want, preferredId);
  if (!resolved.id) return false;
  const hit =
    types.find(x => x && x.id === resolved.id && x.category === want) ||
    types.find(x => x && x.id === resolved.id);
  return hit?.subCompatible === true;
}

/**
 * Ranks fuzzy matches (exact > prefix > substring > multi-token > ordered subsequence like "梁实"->"梁子实" / "hgj"->"huangguojun").
 * Returns 0 when unmatched; higher score means stronger match.
 */
export function fuzzyMatchMemberScore(query: string, ...fields: Array<string | undefined | null>): number {
  const q = String(query || '').trim().toLowerCase();
  if (!q) return 1;
  const hay = fields
    .map(f => String(f || '').trim().toLowerCase())
    .filter(Boolean)
    .join(' ');
  if (!hay) return 0;
  const primary = String(fields[0] || '').trim().toLowerCase();
  if (primary === q) return 100;
  if (primary.startsWith(q)) return 90;
  if (primary.includes(q)) return 80;
  if (hay.includes(q)) return 70;

  const tokens = q.split(/\s+/).filter(Boolean);
  if (tokens.length > 1 && tokens.every(tok => hay.includes(tok))) {
    return 60;
  }

  // Ordered subsequence match on primary name (then combined fields)
  const isSubseq = (needle: string, target: string): boolean => {
    let ni = 0;
    for (let ti = 0; ti < target.length && ni < needle.length; ti++) {
      if (target[ti] === needle[ni]) ni++;
    }
    return ni === needle.length;
  };
  const compactQ = q.replace(/\s+/g, '');
  if (compactQ.length >= 2) {
    if (isSubseq(compactQ, primary)) return 50;
    if (isSubseq(compactQ, hay)) return 40;
  }
  return 0;
}

export function normalizeApplySplitItems(
  items: SubtaskSplitItem[],
  proposal: SubtaskSplitProposal | null,
  yunxiaoProjectId = '',
): SubtaskSplitItem[] {
  const idxMap = new Map<number, number>();
  const validItems: SubtaskSplitItem[] = [];
  const fallbackProj = yunxiaoProjectId || proposal?.yunxiaoProjectId || '';
  items.forEach((it, origIdx) => {
    const title = String(it.title || '').trim();
    if (!title) return;
    idxMap.set(origIdx, validItems.length);
    const cat = it.workitemCategory === 'Req' ? 'Req' : it.workitemCategory === 'Bug' ? 'Bug' : 'Task';
    const wt = resolveSplitTypeForCat(proposal, cat, it.workitemTypeId || '');
    validItems.push({
      ...it,
      title,
      workitemCategory: cat,
      yunxiaoDescription: String(it.yunxiaoDescription || '').trim(),
      workitemTypeId: it.workitemTypeId || wt.id,
      workitemTypeName: it.workitemTypeName || wt.name,
      sprintId: it.sprintId || '',
      sprintName: it.sprintName || '',
      versionIds: Array.isArray(it.versionIds) ? it.versionIds.filter(Boolean) : [],
      participantIds: Array.isArray(it.participantIds) ? it.participantIds.filter(Boolean) : [],
      trackerIds: Array.isArray(it.trackerIds) ? it.trackerIds.filter(Boolean) : [],
      verifierId: it.verifierId || '',
      yunxiaoProjectId: it.yunxiaoProjectId || fallbackProj,
      attachments: Array.isArray(it.attachments)
        ? it.attachments
            .filter(a => a && String(a.storedPath || '').trim())
            .map(a => ({
              id: a.id || '',
              name: a.name || '',
              storedPath: String(a.storedPath || '').trim(),
              isImage: Boolean(a.isImage),
              source: a.source || '',
            }))
        : [],
    });
  });
  return validItems.map((it, newIdx) => {
    const origDep = Number(it.dependsOnIndex);
    const mappedDep =
      origDep >= 0 && idxMap.has(origDep) && idxMap.get(origDep) !== newIdx
        ? (idxMap.get(origDep) as number)
        : -1;
    return { ...it, dependsOnIndex: mappedDep };
  });
}

export function normalizeProposalItems(
  proposal: SubtaskSplitProposal,
  customRoles?: SplitRoleOption[],
): SubtaskSplitItem[] {
  const canYX = Boolean(proposal?.canCreateYunxiao);
  const projId = proposal?.yunxiaoProjectId || '';
  const defSprintId = proposal?.defaultSprintId || '';
  const sprints = Array.isArray(proposal?.sprints) ? proposal.sprints : [];
  const roleOpts =
    customRoles && customRoles.length > 0
      ? customRoles
      : normalizeSplitRoleOptions(proposal?.splitRoles);
  return (proposal?.items || []).map(it => {
    const rm = splitRoleMeta(it.role, roleOpts);
    const ownerScope = it.ownerScope || rm.owner;
    const createYunxiao = Boolean(it.createYunxiao && canYX);
    const createLocalTask =
      typeof it.createLocalTask === 'boolean'
        ? it.createLocalTask
        : !(createYunxiao && ownerScope === 'other');
    const cat = it.workitemCategory === 'Req' ? 'Req' : it.workitemCategory === 'Bug' ? 'Bug' : 'Task';
    const wt = resolveSplitTypeForCat(proposal, cat, it.workitemTypeId || '');
    const spId = it.sprintId || defSprintId;
    const spObj = sprints.find(s => s.id === spId);
    return {
      title: it.title || '',
      description: it.description || '',
      acceptance: it.acceptance || '',
      yunxiaoDescription: it.yunxiaoDescription || '',
      rationale: it.rationale || '',
      warning: it.warning || '',
      locked: Boolean(it.locked),
      dependsOnIndex: typeof it.dependsOnIndex === 'number' ? it.dependsOnIndex : -1,
      role: rm.value,
      roleLabel: it.roleLabel || rm.label,
      serviceName: it.serviceName || '',
      ownerScope,
      assigneeId: it.assigneeId || '',
      assigneeName: it.assigneeName || '',
      assigneeReason: it.assigneeReason || '',
      createYunxiao,
      createLocalTask,
      workitemCategory: cat,
      workitemTypeId: it.workitemTypeId || wt.id || '',
      workitemTypeName: it.workitemTypeName || wt.name || '',
      sprintId: spId,
      sprintName: it.sprintName || spObj?.name || '',
      versionIds: Array.isArray(it.versionIds) ? [...it.versionIds] : [],
      participantIds: Array.isArray(it.participantIds) ? [...it.participantIds] : [],
      trackerIds: Array.isArray(it.trackerIds) ? [...it.trackerIds] : [],
      verifierId: it.verifierId || '',
      yunxiaoProjectId: it.yunxiaoProjectId || projId,
      attachments: Array.isArray(it.attachments)
        ? it.attachments
            .filter(a => a && String(a.storedPath || '').trim())
            .map(a => ({
              id: a.id || '',
              name: a.name || '',
              storedPath: String(a.storedPath || '').trim(),
              isImage: Boolean(a.isImage),
              source: a.source || '',
            }))
        : [],
    };
  });
}
