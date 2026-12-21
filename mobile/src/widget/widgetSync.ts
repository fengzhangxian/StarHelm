import type { ConnectClient } from '../transport/client.ts';
import type { MobileOfflineOpInput, OfflineMailboxClient } from '../transport/mailboxSync.ts';
import type { MobileTaskDetail, MobileTaskSummary, MobileWidgetAttachment, TaskStatus } from '../types.ts';
import { resolvePeerHostName } from '../utils/dispatchHelpers.ts';
import { getDynamicStatutoryDays } from '../utils/lunar.ts';

function getAsyncStorage(): { getItem(k: string): Promise<string | null>; setItem(k: string, v: string): Promise<void> } | null {
  try {
    // eslint-disable-next-line @typescript-eslint/no-require-imports
    const mod = require('@react-native-async-storage/async-storage');
    return mod?.default || mod || null;
  } catch {
    return null;
  }
}

const KEY_OFFLINE_CREATES = 'starhelm_offline_task_creates_v1';

export interface WidgetStationOption {
  id: string;
  name: string;
  ready?: boolean;
}

export interface WidgetPeerOption {
  hostId: string;
  hostName: string;
  online: boolean;
  activeRuns: number;
  maxConcurrency?: number;
}

/**
 * Merges fresh `mailbox.fetchPeerProfiles()` results with cached peers and marks every peer
 * `online: false` when all desktop Connect hosts failed to dial, preventing stale `online: true`
 * badges on Android home-screen widgets.
 */
export function resolveOfflineWidgetPeers<T extends WidgetPeerOption>(
  freshPeers?: ReadonlyArray<T> | null,
  cachedPeers?: ReadonlyArray<T> | null,
): T[] {
  const byId = new Map<string, T>();
  for (const p of cachedPeers || []) {
    if (p?.hostId) {
      byId.set(p.hostId, { ...p, online: false });
    }
  }
  for (const p of freshPeers || []) {
    if (p?.hostId) {
      const prev = byId.get(p.hostId);
      byId.set(p.hostId, { ...(prev || {}), ...p, online: false });
    }
  }
  return Array.from(byId.values());
}

export interface StarHelmWidgetBridgeAPI {
  updateTasks(tasksJson: string): Promise<boolean>;
  updateImageCache?(imageCacheJson: string): Promise<boolean>;
  updateStations?(stationsJson: string): Promise<boolean>;
  updatePeers?(peersJson: string): Promise<boolean>;
  getPendingActions(): Promise<string>;
  removePendingActions?(keysJson: string): Promise<boolean>;
  clearPendingActions(): Promise<boolean>;
  getPendingCreates?(): Promise<string>;
  removePendingCreates?(idsJson: string): Promise<boolean>;
}

export type WidgetPreviewRPCCall = <T = unknown>(
  action: string,
  payload?: Record<string, unknown>,
  opts?: { idempotent?: boolean; timeoutMs?: number },
) => Promise<T>;

export interface SyncWidgetOptions {
  online?: boolean;
  callPreviewRpc?: WidgetPreviewRPCCall | null;
  holidays?: Record<string, 'off' | 'work'>;
  peers?: WidgetPeerOption[] | null;
  memberAliases?: Record<string, string> | null;
  force?: boolean;
  awaitThumbnails?: boolean;
  bridgeOverride?: StarHelmWidgetBridgeAPI | null;
  loadOfflineQueueOverride?: () => Promise<OfflineTaskDraft[]>;
}

export interface WidgetImageRef {
  taskId: string;
  src: string;
  keys: string[];
  inlineDataUrl?: string;
}

export interface OfflineTaskDraft {
  id: string;
  syncKey?: string;
  title: string;
  description: string;
  startAt?: string;
  due?: string;
  priority: number;
  pinned?: boolean;
  dispatchAfter?: boolean;
  stationId?: string;
  targetHostId?: string;
  createdAt: number;
}

export type WidgetActionType =
  | 'complete'
  | 'reopen'
  | 'postpone_overdue'
  | 'edit_task'
  | 'toggle_pin'
  | 'shelve'
  | 'dispatch';

export interface PendingWidgetActionPayload {
  title?: string;
  description?: string;
  startAt?: string;
  due?: string;
  priority?: number;
  reason?: string;
}

export interface PendingWidgetAction {
  id?: string;
  taskId: string;
  syncKey?: string;
  action: WidgetActionType;
  at: number;
  stationId?: string;
  targetHostId?: string;
  payload?: PendingWidgetActionPayload;
}

export interface WidgetTaskItem {
  id: string;
  syncKey?: string;
  title: string;
  description: string;
  attachments: Array<{
    id: string;
    name: string;
    kind: string;
    mimeType: string;
    target: string;
    previewUrl: string;
    sizeBytes: number;
  }>;
  latestSummary: string;
  source: string;
  sourceLabel: string;
  sourceStatus: string;
  sourceAssignee: string;
  tags: string[];
  repoName: string;
  stationId: string;
  model: string;
  ownerHostName?: string;
  targetHostName?: string;
  checkpointTitle: string;
  splitCount: number;
  releaseStage: string;
  updatedLabel: string;
  status: TaskStatus;
  priority: number;
  pinned?: boolean;
  startAt?: string;
  startYmd?: string;
  spanLabel?: string;
  dueAt: string;
  dueYmd: string;
  dueLabel: string;
  overdue: boolean;
  isToday: boolean;
  isTomorrow: boolean;
  inNext7Days: boolean;
}

export interface ParsedDueMeta {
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

function pad2(n: number): string {
  return String(n).padStart(2, '0');
}

export function formatLocalYMD(d: Date): string {
  return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}`;
}

export function addLocalDays(base: Date, delta: number): Date {
  return new Date(base.getFullYear(), base.getMonth(), base.getDate() + delta);
}

function inferYearNear(ref: Date, month1: number, day: number): number {
  const yr = ref.getFullYear();
  const cand = new Date(yr, month1 - 1, day, 12, 0, 0, 0);
  const diffDays = (cand.getTime() - ref.getTime()) / 86400000;
  if (diffDays > 180) return yr - 1;
  if (diffDays < -180) return yr + 1;
  return yr;
}

export function parseDueMeta(raw?: string, now = new Date()): ParsedDueMeta | null {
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
    const base = addLocalDays(now, delta);
    const hh = mRel[2] !== undefined ? Number(mRel[2]) : 23;
    const mm = mRel[3] !== undefined ? Number(mRel[3]) : 59;
    showClockTime = mRel[2] !== undefined && !(hh === 0 && mm === 0);
    hasTime = mRel[2] !== undefined && !(hh === 0 && mm === 0) && !(hh === 23 && mm === 59);
    d = new Date(base.getFullYear(), base.getMonth(), base.getDate(), hh, mm, 0, 0);
  } else if (/(?:Z|[+-]\d{2}:?\d{2})$/i.test(s)) {
    // ISO-8601 with explicit UTC/offset suffix: let Date convert to local time accurately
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
      const mShort = s.match(/^(\d{1,2})[-/](\d{1,2})(?:\s+(\d{1,2}):(\d{2}))?$/);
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
  const ymd = formatLocalYMD(d);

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

export function parseLocalQuickInput(
  rawTitle: string,
  preset: 'today' | 'tomorrow' | 'dayAfter' | 'none',
  basePriority: number,
  options?: { respectExplicitPriority?: boolean; stripTokens?: boolean },
): { title: string; due: string; priority: number } {
  let title = String(rawTitle || '').trim();
  let priority = basePriority;
  const strip = options?.stripTokens !== false;
  if (!options?.respectExplicitPriority) {
    if (/!!|！{2}|紧急|高优/.test(title)) {
      priority = Math.max(priority, 5);
      if (strip) title = title.replace(/!!|！{2}/g, '').trim();
    } else if (/^!/.test(title)) {
      priority = Math.max(priority, 3);
      if (strip) title = title.replace(/^!+/, '').trim();
    }
  }
  const now = new Date();
  let due = '';
  const tmMatch = title.match(/(今天|今日|明天|明日|后天)?\s*(\d{1,2}):(\d{2})/);
  if (tmMatch) {
    const hh = Number(tmMatch[2]);
    const mm = Number(tmMatch[3]);
    if (hh >= 0 && hh <= 23 && mm >= 0 && mm <= 59) {
      let delta = 0;
      if (tmMatch[1]) {
        if (/明/.test(tmMatch[1])) delta = 1;
        else if (tmMatch[1] === '后天') delta = 2;
      } else if (preset === 'tomorrow') {
        delta = 1;
      } else if (preset === 'dayAfter') {
        delta = 2;
      }
      const base = addLocalDays(now, delta);
      due = `${formatLocalYMD(base)} ${pad2(hh)}:${pad2(mm)}`;
      if (strip) {
        title = title.replace(tmMatch[0], ' ').replace(/\s+/g, ' ').trim();
      }
    }
  }
  if (!due) {
    if (/后天/.test(title)) {
      due = formatLocalYMD(addLocalDays(now, 2));
    } else if (/明天|明日/.test(title)) {
      due = formatLocalYMD(addLocalDays(now, 1));
    } else if (/今天|今日/.test(title)) {
      due = formatLocalYMD(addLocalDays(now, 0));
    } else if (preset === 'dayAfter') {
      due = formatLocalYMD(addLocalDays(now, 2));
    } else if (preset === 'tomorrow') {
      due = formatLocalYMD(addLocalDays(now, 1));
    } else if (preset === 'today') {
      due = formatLocalYMD(addLocalDays(now, 0));
    }
  }
  return { title: title || rawTitle.trim(), due, priority };
}

function getNativeBridge(): StarHelmWidgetBridgeAPI | null {
  try {
    // eslint-disable-next-line @typescript-eslint/no-require-imports
    const { NativeModules, Platform } = require('react-native');
    if (Platform?.OS !== 'android') return null;
    const mod = NativeModules?.StarHelmWidgetBridge as StarHelmWidgetBridgeAPI | undefined;
    return mod && typeof mod.updateTasks === 'function' ? mod : null;
  } catch {
    return null;
  }
}

export function projectWidgetItems(
  tasks: MobileTaskSummary[],
  now = new Date(),
  peers?: ReadonlyArray<Pick<WidgetPeerOption, 'hostId' | 'hostName'> & { customName?: string }> | null,
  memberAliases?: Record<string, string> | null,
): WidgetTaskItem[] {
  const todayYmd = formatLocalYMD(now);
  const tomDate = new Date(now.getFullYear(), now.getMonth(), now.getDate() + 1, 12, 0, 0, 0);
  const tomYmd = formatLocalYMD(tomDate);
  const wkEndDate = new Date(now.getFullYear(), now.getMonth(), now.getDate() + 6, 12, 0, 0, 0);
  const wkEndYmd = formatLocalYMD(wkEndDate);

  const stripDtAnchor = (raw?: string) =>
    String(raw || '')
      .replace(/\r\n/g, '\n')
      .replace(/^[ \t]*dingtalk:[A-Za-z0-9+/=_-]+(?::[A-Za-z0-9+/=_-]+)+[ \t]*$/gm, '')
      .replace(/\n{3,}/g, '\n\n')
      .trim();

  const toProjected = (t: MobileTaskSummary) => {
    const startMeta = parseDueMeta(t.startAt, now);
    const dueMeta = parseDueMeta(t.dueAt, now);
    const startYmd = startMeta ? startMeta.ymd : '';
    const dueYmd = dueMeta ? dueMeta.ymd : '';
    const hasSpan = Boolean(startYmd && dueYmd && startYmd < dueYmd);
    const spanLabel = hasSpan ? `${startYmd.slice(5)}~${dueYmd.slice(5)}` : '';

    const spansDay = (dayYmd: string) => {
      if (startYmd && dueYmd && startYmd <= dueYmd) {
        return startYmd <= dayYmd && dayYmd <= dueYmd;
      }
      if (dueYmd) return dueYmd === dayYmd;
      if (startYmd) return startYmd === dayYmd;
      return false;
    };

    const isToday = Boolean(dueMeta?.isToday || spansDay(todayYmd));
    const isTomorrow = Boolean(dueMeta?.isTomorrow || spansDay(tomYmd));
    const inNext7Days = Boolean(
      dueMeta?.inNext7Days ||
        (startYmd && dueYmd && startYmd <= wkEndYmd && dueYmd >= todayYmd) ||
        (!dueYmd && startYmd && startYmd >= todayYmd && startYmd <= wkEndYmd),
    );

    let updatedLabel = '';
    let updatedMs = 0;
    if (t.updatedAt) {
      const ud = new Date(t.updatedAt);
      if (!Number.isNaN(ud.getTime())) {
        updatedMs = ud.getTime();
        updatedLabel = `${pad2(ud.getMonth() + 1)}-${pad2(ud.getDate())} ${pad2(ud.getHours())}:${pad2(ud.getMinutes())}`;
      }
    }
    const cleanSrcLbl = String(t.sourceLabel || '').replace(/钉钉→滴答/g, '钉钉');
    const resolvedOwnerHostName =
      t.ownerHostId || t.ownerHostName
        ? resolvePeerHostName(t.ownerHostId, peers, t.ownerHostName, memberAliases)
        : '';
    const resolvedTargetCandidate = t.targetHostId
      ? resolvePeerHostName(t.targetHostId, peers, '', memberAliases)
      : '';
    const hasKnownTargetName = Boolean(
      t.targetHostId && resolvedTargetCandidate && resolvedTargetCandidate !== t.targetHostId,
    );
    const resolvedTargetHostName = t.targetHostId
      ? hasKnownTargetName
        ? resolvedTargetCandidate
        : t.scheduledDispatchAt
          ? t.targetHostId
          : ''
      : '';
    return {
      id: t.id,
      syncKey: String(t.syncKey || ''),
      title: t.title,
      description: stripDtAnchor(t.description).slice(0, 1500),
      attachments: Array.isArray(t.attachments)
        ? t.attachments.slice(0, 8).map((a: MobileWidgetAttachment) => ({
            id: String(a.id || ''),
            name: String(a.name || ''),
            kind: String(a.kind || 'file'),
            mimeType: String(a.mimeType || ''),
            target: String(a.target || ''),
            previewUrl: String(a.previewUrl || '').slice(0, 180000),
            sizeBytes: Number(a.sizeBytes || 0),
          }))
        : [],
      latestSummary: stripDtAnchor(t.latestSummary).slice(0, 500),
      source: String(t.source || ''),
      sourceLabel: cleanSrcLbl,
      sourceStatus: String(t.sourceStatus || ''),
      sourceAssignee: String(t.sourceAssignee || ''),
      tags: Array.isArray(t.tags) ? t.tags.filter(Boolean).slice(0, 8) : [],
      repoName: String(t.repoName || ''),
      stationId: String(t.stationId || ''),
      model: String(t.model || ''),
      ownerHostName: String(resolvedOwnerHostName || ''),
      targetHostName: String(resolvedTargetHostName || ''),
      checkpointTitle: String(t.checkpointTitle || ''),
      splitCount: Number(t.splitCount || 0),
      releaseStage: String(t.releaseStage || ''),
      updatedLabel,
      status: t.status,
      priority: Number(t.priority || 0),
      pinned: Boolean(t.pinned),
      startAt: t.startAt || '',
      startYmd,
      spanLabel,
      dueAt: t.dueAt || '',
      dueYmd,
      dueLabel: dueMeta ? dueMeta.label : startMeta ? startMeta.label : '',
      overdue: Boolean(dueMeta?.overdue),
      isToday,
      isTomorrow,
      inNext7Days,
      _dueMs: dueMeta ? dueMeta.date.getTime() : startMeta ? startMeta.date.getTime() : Number.MAX_SAFE_INTEGER,
      _updatedMs: updatedMs,
    };
  };

  const active = tasks
    .filter(
      t =>
        t.status !== 'done' &&
        t.status !== 'cancelled' &&
        t.status !== 'shelved' &&
        String(t.status) !== 'archived',
    )
    .map(toProjected);

  // Sort BEFORE slicing: pinned desc -> overdue desc -> priority desc -> _dueMs asc (matching Desktop Sticky Widget).
  active.sort((a, b) => {
    if (a.pinned !== b.pinned) return a.pinned ? -1 : 1;
    if (a.overdue !== b.overdue) return a.overdue ? -1 : 1;
    if (b.priority !== a.priority) return b.priority - a.priority;
    return a._dueMs - b._dueMs;
  });

  // Also include up to 15 recent shelved tasks so users can filter 「已搁置」 without polluting active counts.
  const shelved = tasks
    .filter(t => t.status === 'shelved')
    .map(toProjected)
    .sort((a, b) => b._updatedMs - a._updatedMs)
    .slice(0, 15);

  return [...active.slice(0, 120), ...shelved].map(({ _dueMs: _, _updatedMs: __, ...rest }) => rest);
}

const MAX_WIDGET_THUMB_FILES = 40;
const MAX_WIDGET_THUMB_TASKS = 20;
const WIDGET_THUMB_CONCURRENCY = 3;
const WIDGET_THUMB_FAIL_COOLDOWN_MS = 5 * 60 * 1000;

interface ExpoFSCompat {
  cacheDirectory?: string | null;
  EncodingType?: { Base64?: string };
  getInfoAsync?: (uri: string) => Promise<{ exists: boolean; size?: number; modificationTime?: number }>;
  makeDirectoryAsync?: (uri: string, opts?: { intermediates?: boolean }) => Promise<void>;
  writeAsStringAsync?: (uri: string, content: string, opts?: { encoding?: string }) => Promise<void>;
  readDirectoryAsync?: (uri: string) => Promise<string[]>;
  deleteAsync?: (uri: string, opts?: { idempotent?: boolean }) => Promise<void>;
}

function getExpoFileSystem(): ExpoFSCompat | null {
  try {
    // eslint-disable-next-line @typescript-eslint/no-require-imports
    const mod = require('expo-file-system');
    return (mod?.default || mod || null) as ExpoFSCompat | null;
  } catch {
    return null;
  }
}

function stableThumbHash(input: string): string {
  // 64-bit-ish dual FNV-1a hex hash for collision-resistant cache filenames
  let h1 = 2166136261;
  let h2 = 0x811c9dc5 ^ 0x9e3779b9;
  for (let i = 0; i < input.length; i++) {
    const c = input.charCodeAt(i);
    h1 ^= c;
    h1 = Math.imul(h1, 16777619);
    h2 ^= c + i;
    h2 = Math.imul(h2, 16777619);
  }
  return `${(h1 >>> 0).toString(16).padStart(8, '0')}${(h2 >>> 0).toString(16).padStart(8, '0')}`;
}

const widgetThumbMemCache = new Map<string, string>();
const widgetThumbFailUntil = new Map<string, number>();
let widgetThumbPushSeq = 0;

/**
 * Extracts image references from top active widget tasks (attachments with kind='image'
 * plus Markdown `![alt](src)`, HTML `<img src="...">`, and `dingtalk-media://...` in descriptions).
 */
export function extractWidgetImageRefs(
  items: WidgetTaskItem[],
  maxTasks = MAX_WIDGET_THUMB_TASKS,
): WidgetImageRef[] {
  const byHash = new Map<string, WidgetImageRef>();
  const addRef = (taskId: string, srcRaw: string, extraKeys: string[] = [], inlineDataUrl?: string) => {
    const src = String(srcRaw || '').trim().replace(/^<|>$/g, '');
    if (!src) return;
    if (/^file:\/\//i.test(src)) return;
    if (/^data:image\//i.test(src) && !inlineDataUrl) return;
    const keySet = new Set<string>();
    if (!/^data:/i.test(src)) keySet.add(src);
    for (const k of extraKeys) {
      const ck = String(k || '').trim();
      if (ck && !/^data:/i.test(ck) && !/^file:\/\//i.test(ck)) keySet.add(ck);
    }
    if (keySet.size === 0) return;

    const hashKey = stableThumbHash(src);
    const existing = byHash.get(hashKey);
    if (existing) {
      for (const k of keySet) {
        if (!existing.keys.includes(k)) existing.keys.push(k);
      }
      if (!existing.inlineDataUrl && inlineDataUrl) {
        existing.inlineDataUrl = inlineDataUrl;
      }
      return;
    }
    byHash.set(hashKey, {
      taskId,
      src,
      keys: Array.from(keySet),
      inlineDataUrl,
    });
  };

  const activeItems = items.filter(t => t.status !== 'shelved').slice(0, maxTasks);
  for (const item of activeItems) {
    // 1. Image attachments
    for (const att of item.attachments || []) {
      const isImg = att.kind === 'image' || /^image\//i.test(att.mimeType || '');
      if (!isImg) continue;
      const preview = String(att.previewUrl || '').trim();
      const target = String(att.target || '').trim();
      if (/^file:\/\//i.test(preview)) continue;
      if (/^data:image\//i.test(preview)) {
        // Tiny inline data URLs are already embedded cleanly; only materialize larger ones
        if (preview.length < 16_000) continue;
        const primaryKey = target || (att.id ? `source-media:${att.id}` : '');
        if (primaryKey) {
          addRef(item.id, primaryKey, [target], preview);
        }
        continue;
      }
      const fetchSrc = target || preview || (att.id ? `source-media:${att.id}` : '');
      if (fetchSrc) {
        addRef(item.id, fetchSrc, [target, preview]);
      }
    }

    // 2. Inline images inside task description
    const desc = String(item.description || '');
    if (!desc) continue;

    // Markdown: ![alt](src "title") or ![alt](<src>)
    const mdImgRe = /!\[[^\]]*\]\(\s*(?:<([^>\r\n]+)>|([^)\s]+))(?:\s+["'][^"']*["'])?\s*\)/g;
    let m: RegExpExecArray | null;
    while ((m = mdImgRe.exec(desc)) !== null) {
      const src = (m[1] || m[2] || '').trim();
      if (src) addRef(item.id, src, [src]);
    }

    // HTML: <img ... src="...">
    const htmlImgRe = /<img\b[^>]*\bsrc\s*=\s*(?:"([^"]+)"|'([^']+)'|([^\s>]+))/gi;
    while ((m = htmlImgRe.exec(desc)) !== null) {
      const src = (m[1] || m[2] || m[3] || '').trim();
      if (src) addRef(item.id, src, [src]);
    }

    // Bare dingtalk-media:// references
    const dtMediaRe = /dingtalk-media:\/\/[^\s"'<>)\]]+/gi;
    while ((m = dtMediaRe.exec(desc)) !== null) {
      const src = (m[0] || '').trim();
      if (src) addRef(item.id, src, [src]);
    }
  }

  return Array.from(byHash.values());
}

/**
 * Applies cached local `file://...` thumbnail URIs to image attachments in widget payload items.
 */
export function applyImageCacheToWidgetItems(
  items: WidgetTaskItem[],
  imageCache: Record<string, string>,
): WidgetTaskItem[] {
  const keys = Object.keys(imageCache);
  if (keys.length === 0) return items;
  return items.map(item => {
    if (!item.attachments || item.attachments.length === 0) return item;
    let changed = false;
    const nextAtts = item.attachments.map(att => {
      const isImg = att.kind === 'image' || /^image\//i.test(att.mimeType || '');
      if (!isImg) return att;
      const hit =
        (att.target && imageCache[att.target]) ||
        (att.previewUrl && imageCache[att.previewUrl]) ||
        (att.id && imageCache[`source-media:${att.id}`]) ||
        '';
      if (hit && hit !== att.previewUrl) {
        changed = true;
        return { ...att, previewUrl: hit };
      }
      return att;
    });
    return changed ? { ...item, attachments: nextAtts } : item;
  });
}

let memoizedThumbDir: string | null | undefined = undefined;
let legacyThumbsCleaned = false;

async function getWidgetThumbDir(fs: ExpoFSCompat): Promise<string | null> {
  if (memoizedThumbDir !== undefined) return memoizedThumbDir;
  const base = fs.cacheDirectory;
  if (!base || typeof fs.makeDirectoryAsync !== 'function') {
    memoizedThumbDir = null;
    return null;
  }
  const prefix = base.endsWith('/') ? base : `${base}/`;
  const dir = `${prefix}widget_imgs_hd/`;
  try {
    await fs.makeDirectoryAsync(dir, { intermediates: true });
    // Clean up legacy 360px low-res thumbnail cache once per process in background
    if (!legacyThumbsCleaned && typeof fs.deleteAsync === 'function') {
      legacyThumbsCleaned = true;
      void fs.deleteAsync(`${prefix}widget_thumbs/`, { idempotent: true }).catch(() => {});
    }
    memoizedThumbDir = dir;
    return dir;
  } catch {
    return null;
  }
}

async function pruneWidgetThumbCache(fs: ExpoFSCompat, dir: string): Promise<void> {
  if (
    typeof fs.readDirectoryAsync !== 'function' ||
    typeof fs.getInfoAsync !== 'function' ||
    typeof fs.deleteAsync !== 'function'
  ) {
    return;
  }
  try {
    const names = await fs.readDirectoryAsync(dir);
    if (names.length <= MAX_WIDGET_THUMB_FILES) return;
    const stats = await Promise.all(
      names.map(async name => {
        const uri = `${dir}${name}`;
        try {
          const info = await fs.getInfoAsync!(uri);
          return { uri, mtime: Number(info?.modificationTime || 0) };
        } catch {
          return { uri, mtime: 0 };
        }
      }),
    );
    stats.sort((a, b) => b.mtime - a.mtime);
    const stale = stats.slice(MAX_WIDGET_THUMB_FILES);
    for (const s of stale) {
      await fs.deleteAsync(s.uri, { idempotent: true }).catch(() => {});
      for (const [k, v] of widgetThumbMemCache.entries()) {
        if (v === s.uri) widgetThumbMemCache.delete(k);
      }
    }
  } catch {
    // Best-effort cleanup
  }
}

async function writeDataUrlToThumbFile(fs: ExpoFSCompat, fileUri: string, dataUrl: string): Promise<boolean> {
  if (typeof fs.writeAsStringAsync !== 'function') return false;
  const m = String(dataUrl || '').match(/^data:image\/([a-z0-9.+-]+);base64,([\s\S]+)$/i);
  if (!m) return false;
  if (m[1].toLowerCase().includes('svg')) return false;
  try {
    await fs.writeAsStringAsync(fileUri, m[2], {
      encoding: fs.EncodingType?.Base64 || 'base64',
    });
    return true;
  } catch {
    return false;
  }
}

async function collectCachedWidgetThumbs(
  fs: ExpoFSCompat,
  dir: string,
  refs: WidgetImageRef[],
): Promise<{ cache: Record<string, string>; missing: WidgetImageRef[] }> {
  const cache: Record<string, string> = {};
  const missing: WidgetImageRef[] = [];
  const unresolved: Array<{ ref: WidgetImageRef; fileName: string; fileUri: string }> = [];

  for (const ref of refs) {
    const fileName = `${stableThumbHash(ref.src)}.jpg`;
    const fileUri = `${dir}${fileName}`;
    if (widgetThumbMemCache.get(ref.src) === fileUri) {
      for (const k of ref.keys) cache[k] = fileUri;
    } else {
      unresolved.push({ ref, fileName, fileUri });
    }
  }

  if (unresolved.length === 0) {
    return { cache, missing };
  }

  // Replace N serial getInfoAsync IPCs with 1 readDirectoryAsync -> Set lookup!
  let dirFiles: Set<string> | null = null;
  if (typeof fs.readDirectoryAsync === 'function') {
    try {
      const names = await fs.readDirectoryAsync(dir);
      dirFiles = new Set(names);
    } catch {
      dirFiles = null;
    }
  }

  if (dirFiles !== null) {
    for (const { ref, fileName, fileUri } of unresolved) {
      if (dirFiles.has(fileName)) {
        widgetThumbMemCache.set(ref.src, fileUri);
        for (const k of ref.keys) cache[k] = fileUri;
      } else {
        widgetThumbMemCache.delete(ref.src);
        missing.push(ref);
      }
    }
    return { cache, missing };
  }

  // Fallback when readDirectoryAsync is unavailable
  for (const { ref, fileUri } of unresolved) {
    let exists = false;
    if (typeof fs.getInfoAsync === 'function') {
      try {
        const info = await fs.getInfoAsync(fileUri);
        exists = Boolean(info?.exists && (info.size === undefined || info.size > 0));
      } catch {
        exists = false;
      }
    }
    if (exists) {
      widgetThumbMemCache.set(ref.src, fileUri);
      for (const k of ref.keys) cache[k] = fileUri;
    } else {
      widgetThumbMemCache.delete(ref.src);
      missing.push(ref);
    }
  }
  return { cache, missing };
}

async function fetchSingleWidgetThumb(
  ref: WidgetImageRef,
  callPreviewRpc: WidgetPreviewRPCCall,
): Promise<string> {
  if (ref.inlineDataUrl) return ref.inlineDataUrl;
  const src = ref.src;
  if (src.startsWith('source-media:')) {
    const mediaId = src.slice('source-media:'.length);
    const res = await callPreviewRpc<{ dataUrl?: string }>(
      'mobile.previewSourceMedia',
      { taskId: ref.taskId, mediaId, thumb: false },
      { timeoutMs: 15_000 },
    );
    return res?.dataUrl || '';
  }
  if (/^(?:https?:\/\/|dingtalk-media:\/\/)/i.test(src)) {
    const res = await callPreviewRpc<{ dataUrl?: string }>(
      'mobile.previewInlineImage',
      { taskId: ref.taskId, url: src, thumb: false },
      { timeoutMs: 15_000 },
    );
    return res?.dataUrl || '';
  }
  const res = await callPreviewRpc<{ dataUrl?: string }>(
    'mobile.previewLocalImage',
    { taskId: ref.taskId, path: src, thumb: false },
    { timeoutMs: 15_000 },
  );
  return res?.dataUrl || '';
}

let lastPushedWidgetPayloadHash = '';
let lastPushedStationsHash = '';
let lastPushedPeersHash = '';

export function resetWidgetSyncDedupCache(): void {
  lastPushedWidgetPayloadHash = '';
  lastPushedStationsHash = '';
  lastPushedPeersHash = '';
  memoizedThumbDir = undefined;
  legacyThumbsCleaned = false;
  widgetThumbMemCache.clear();
}

function canonicalizeRecord(rec: Record<string, string> | undefined): Record<string, string> | undefined {
  if (!rec) return undefined;
  const keys = Object.keys(rec);
  if (keys.length === 0) return undefined;
  keys.sort();
  const out: Record<string, string> = {};
  for (const k of keys) out[k] = rec[k];
  return out;
}

function serializeWidgetPayloadWithHash(
  tasks: WidgetTaskItem[],
  imageCache: Record<string, string>,
  holidays?: Record<string, 'off' | 'work'>,
): { hash: string; json: string } {
  const canonCache = canonicalizeRecord(imageCache) || {};
  const canonHolidays = canonicalizeRecord(holidays);
  const json = JSON.stringify({
    tasks,
    imageCache: canonCache,
    ...(canonHolidays ? { holidays: canonHolidays } : {}),
  });
  return {
    hash: `${json.length.toString(16)}_${stableThumbHash(json)}`,
    json,
  };
}

export function computeWidgetPayloadHash(
  tasks: WidgetTaskItem[],
  imageCache: Record<string, string>,
  holidays?: Record<string, 'off' | 'work'>,
): string {
  return serializeWidgetPayloadWithHash(tasks, imageCache, holidays).hash;
}

async function pushWidgetTasksAndCache(
  bridge: StarHelmWidgetBridgeAPI,
  payload: WidgetTaskItem[],
  imageCache: Record<string, string>,
  holidays?: Record<string, 'off' | 'work'>,
  force = false,
  expectedSeq?: number,
): Promise<boolean> {
  if (expectedSeq !== undefined && expectedSeq !== widgetThumbPushSeq) {
    return false;
  }
  const patched = applyImageCacheToWidgetItems(payload, imageCache);
  const { hash: nextHash, json } = serializeWidgetPayloadWithHash(patched, imageCache, holidays);
  if (!force && nextHash === lastPushedWidgetPayloadHash) {
    return false;
  }
  await bridge.updateTasks(json);
  if (expectedSeq === undefined || expectedSeq === widgetThumbPushSeq) {
    lastPushedWidgetPayloadHash = nextHash;
  }
  return true;
}

export async function syncTasksToHomeWidget(
  tasks: MobileTaskSummary[],
  stations?: WidgetStationOption[],
  opts?: SyncWidgetOptions,
): Promise<void> {
  const bridge = opts?.bridgeOverride !== undefined ? opts.bridgeOverride : getNativeBridge();
  if (!bridge) return;
  const syncSeq = ++widgetThumbPushSeq;
  try {
    const offlineDrafts = opts?.loadOfflineQueueOverride
      ? await opts.loadOfflineQueueOverride()
      : await loadOfflineTaskQueue();
    if (syncSeq !== widgetThumbPushSeq) return;
    let merged: MobileTaskSummary[];
    if (offlineDrafts.length === 0) {
      merged = tasks;
    } else {
      const seenIds = new Set(tasks.map(t => t.id));
      const draftSummaries: MobileTaskSummary[] = [];
      for (const d of offlineDrafts) {
        if (!d?.id || seenIds.has(d.id)) continue;
        seenIds.add(d.id);
        const createdIso = new Date(d.createdAt || Date.now()).toISOString();
        draftSummaries.push({
          id: d.id,
          syncKey: d.syncKey || `local:mob_${d.id}`,
          title: d.title,
          description: d.description || '',
          status: 'inbox',
          source: 'local',
          sourceLabel: '离线暂存',
          startAt: d.startAt || undefined,
          dueAt: d.due || undefined,
          priority: d.priority || 0,
          pinned: Boolean(d.pinned),
          updatedAt: createdIso,
          createdAt: createdIso,
        });
      }
      draftSummaries.reverse();
      merged = draftSummaries.length > 0 ? [...draftSummaries, ...tasks] : tasks;
    }
    const payload = projectWidgetItems(merged, new Date(), opts?.peers, opts?.memberAliases);
    const refs = extractWidgetImageRefs(payload);
    const effectiveHolidays =
      opts?.holidays && Object.keys(opts.holidays).length > 0 ? opts.holidays : getDynamicStatutoryDays();

    // Fast path: when there are no image refs, check hash & push without touching FileSystem at all
    const fs = refs.length > 0 ? getExpoFileSystem() : null;
    const thumbDir = fs && refs.length > 0 ? await getWidgetThumbDir(fs) : null;

    let initialCache: Record<string, string> = {};
    let missingRefs: WidgetImageRef[] = [];
    if (fs && thumbDir && refs.length > 0) {
      const checked = await collectCachedWidgetThumbs(fs, thumbDir, refs);
      initialCache = checked.cache;
      missingRefs = checked.missing;
    }

    // Staleness guard: never allow a slower older sync to overwrite a fresher native push
    if (syncSeq !== widgetThumbPushSeq) return;

    // Write immediate widget payload first (deduplicated by deterministic content hash unless forced)
    await pushWidgetTasksAndCache(bridge, payload, initialCache, effectiveHolidays, Boolean(opts?.force), syncSeq);
    if (syncSeq !== widgetThumbPushSeq) return;
    if (Array.isArray(stations) && typeof bridge.updateStations === 'function') {
      const compactStations = stations
        .filter(s => s && s.id)
        .map(s => ({ id: String(s.id), name: String(s.name || s.id), ready: Boolean(s.ready) }));
      const stationsJson = JSON.stringify(compactStations);
      const stationsHash = `${stationsJson.length.toString(16)}_${stableThumbHash(stationsJson)}`;
      if (opts?.force || stationsHash !== lastPushedStationsHash) {
        if (syncSeq !== widgetThumbPushSeq) return;
        await bridge.updateStations(stationsJson);
        if (syncSeq === widgetThumbPushSeq) {
          lastPushedStationsHash = stationsHash;
        }
      }
    }
    if (syncSeq !== widgetThumbPushSeq) return;
    if (Array.isArray(opts?.peers) && typeof bridge.updatePeers === 'function') {
      const compactPeers = opts.peers
        .filter(p => p && p.hostId)
        .map(p => ({
          hostId: String(p.hostId),
          hostName: resolvePeerHostName(p.hostId, opts.peers, p.hostName, opts?.memberAliases) || String(p.hostName || p.hostId),
          online: Boolean(p.online),
          activeRuns: Math.max(0, Number(p.activeRuns) || 0),
          ...(typeof p.maxConcurrency === 'number' && p.maxConcurrency > 0
            ? { maxConcurrency: Math.floor(p.maxConcurrency) }
            : {}),
        }));
      const peersJson = JSON.stringify(compactPeers);
      const peersHash = `${peersJson.length.toString(16)}_${stableThumbHash(peersJson)}`;
      if (opts?.force || peersHash !== lastPushedPeersHash) {
        if (syncSeq !== widgetThumbPushSeq) return;
        await bridge.updatePeers(peersJson);
        if (syncSeq === widgetThumbPushSeq) {
          lastPushedPeersHash = peersHash;
        }
      }
    }

    // Background best-effort thumbnail pre-caching when online (or materializing large inline data URLs)
    if (fs && thumbDir && missingRefs.length > 0) {
      const now = Date.now();
      const eligible = missingRefs.filter(ref => {
        if (ref.inlineDataUrl) return true;
        if (!opts?.online || !opts?.callPreviewRpc) return false;
        const failUntil = widgetThumbFailUntil.get(ref.src) || 0;
        return failUntil <= now;
      });
      if (eligible.length > 0) {
        const thumbJob = (async () => {
          const updatedCache: Record<string, string> = { ...initialCache };
          let newlyCached = 0;
          let cursor = 0;
          const workerCount = Math.min(WIDGET_THUMB_CONCURRENCY, eligible.length);
          await Promise.all(
            Array.from({ length: workerCount }, async () => {
              while (cursor < eligible.length) {
                const idx = cursor++;
                const ref = eligible[idx];
                if (!ref) break;
                const fileUri = `${thumbDir}${stableThumbHash(ref.src)}.jpg`;
                try {
                  const dataUrl = ref.inlineDataUrl
                    ? ref.inlineDataUrl
                    : await fetchSingleWidgetThumb(ref, opts!.callPreviewRpc!);
                  if (dataUrl && (await writeDataUrlToThumbFile(fs, fileUri, dataUrl))) {
                    widgetThumbMemCache.set(ref.src, fileUri);
                    widgetThumbFailUntil.delete(ref.src);
                    for (const k of ref.keys) updatedCache[k] = fileUri;
                    newlyCached++;
                  } else if (!ref.inlineDataUrl) {
                    widgetThumbFailUntil.set(ref.src, Date.now() + WIDGET_THUMB_FAIL_COOLDOWN_MS);
                  }
                } catch {
                  if (!ref.inlineDataUrl) {
                    widgetThumbFailUntil.set(ref.src, Date.now() + WIDGET_THUMB_FAIL_COOLDOWN_MS);
                  }
                }
              }
            }),
          );
          if (newlyCached > 0) {
            await pruneWidgetThumbCache(fs, thumbDir);
            // Only update the image cache map — NEVER re-push the earlier `payload` task snapshot here,
            // because the user may have checked off a task on the home widget while thumbnails downloaded!
            // Keep `lastPushedWidgetPayloadHash` at the last actually-pushed `updateTasks` hash so the
            // next `syncTasksToHomeWidget` pushes tasks with patched `previewUrl`s cleanly.
            if (typeof bridge.updateImageCache === 'function') {
              await bridge.updateImageCache(JSON.stringify(updatedCache)).catch(() => {});
            }
          }
        })();
        if (opts?.awaitThumbnails) {
          await thumbJob;
        } else {
          void thumbJob;
        }
      }
    }
  } catch (e) {
    console.warn('[StarHelmWidget] syncTasksToHomeWidget failed:', e);
  }
}

export async function loadOfflineTaskQueue(): Promise<OfflineTaskDraft[]> {
  try {
    const storage = getAsyncStorage();
    if (!storage) return [];
    const raw = await storage.getItem(KEY_OFFLINE_CREATES);
    if (!raw) return [];
    const parsed = JSON.parse(raw);
    return Array.isArray(parsed) ? parsed : [];
  } catch {
    return [];
  }
}

async function loadOfflineTaskQueueStrict(
  overrideLoad?: () => Promise<OfflineTaskDraft[]>,
): Promise<{ loaded: boolean; items: OfflineTaskDraft[] }> {
  if (overrideLoad) {
    try {
      const items = await overrideLoad();
      return { loaded: true, items: Array.isArray(items) ? items : [] };
    } catch {
      return { loaded: false, items: [] };
    }
  }
  try {
    const storage = getAsyncStorage();
    if (!storage) return { loaded: false, items: [] };
    const raw = await storage.getItem(KEY_OFFLINE_CREATES);
    if (!raw) return { loaded: true, items: [] };
    const parsed = JSON.parse(raw);
    return { loaded: Array.isArray(parsed), items: Array.isArray(parsed) ? parsed : [] };
  } catch {
    return { loaded: false, items: [] };
  }
}

export async function enqueueOfflineTask(draft: Omit<OfflineTaskDraft, 'id' | 'createdAt'>): Promise<OfflineTaskDraft> {
  return withWidgetQueueLock(async () => {
    const cur = await loadOfflineTaskQueue();
    const id = `offline_${Date.now()}_${Math.random().toString(36).slice(2, 7)}`;
    const entry: OfflineTaskDraft = {
      ...draft,
      id,
      syncKey: String(draft.syncKey || '').trim() || `local:mob_${id}`,
      createdAt: Date.now(),
    };
    const storage = getAsyncStorage();
    if (storage) await storage.setItem(KEY_OFFLINE_CREATES, JSON.stringify([...cur, entry]));
    return entry;
  });
}

interface LocalDraftFoldPatch {
  title?: string;
  description?: string;
  startAt?: string;
  due?: string;
  priority?: number;
  togglePinCount: number;
  dispatchAfter?: boolean;
  stationId?: string;
  targetHostId?: string;
}

function foldActionOntoDraft(
  act: PendingWidgetAction,
  cancelledOfflineIds: Set<string>,
  draftFoldMap: Map<string, LocalDraftFoldPatch>,
): void {
  const tid = act.taskId;
  if (!tid) return;
  if (act.action === 'complete' || act.action === 'shelve') {
    cancelledOfflineIds.add(tid);
    return;
  }
  if (act.action === 'reopen') {
    cancelledOfflineIds.delete(tid);
    return;
  }
  const cur: LocalDraftFoldPatch = draftFoldMap.get(tid) || { togglePinCount: 0 };
  if (act.action === 'edit_task') {
    const p = act.payload || {};
    if (p.title !== undefined) cur.title = p.title;
    if (p.description !== undefined) cur.description = p.description;
    if (p.startAt !== undefined) cur.startAt = p.startAt;
    if (p.due !== undefined) cur.due = p.due;
    if (p.priority !== undefined) cur.priority = p.priority;
    draftFoldMap.set(tid, cur);
  } else if (act.action === 'toggle_pin') {
    cur.togglePinCount += 1;
    draftFoldMap.set(tid, cur);
  } else if (act.action === 'dispatch') {
    cur.dispatchAfter = true;
    if (act.stationId) cur.stationId = act.stationId;
    if (act.targetHostId) cur.targetHostId = act.targetHostId;
    draftFoldMap.set(tid, cur);
  }
}

function applyDraftFoldPatch(
  item: OfflineTaskDraft,
  fold?: LocalDraftFoldPatch,
): {
  title: string;
  description: string;
  startAt: string;
  due: string;
  priority: number;
  pinned: boolean;
  dispatchAfter: boolean;
  stationId?: string;
  targetHostId?: string;
} {
  const togglePin = Boolean(fold && fold.togglePinCount % 2 === 1);
  return {
    title: fold?.title !== undefined ? fold.title : item.title,
    description: fold?.description !== undefined ? fold.description : item.description || '',
    startAt: fold?.startAt !== undefined ? fold.startAt : item.startAt || '',
    due: fold?.due !== undefined ? fold.due : item.due || '',
    priority: fold?.priority !== undefined ? fold.priority : item.priority || 0,
    pinned: Boolean(item.pinned) !== togglePin,
    dispatchAfter: Boolean(item.dispatchAfter || fold?.dispatchAfter),
    stationId: fold?.stationId || item.stationId,
    targetHostId: fold?.targetHostId || item.targetHostId,
  };
}

// Single-flight + dirty-rerun lock prevents concurrent double-drains from creating duplicate desktop tasks.
let widgetQueueLockTail: Promise<void> = Promise.resolve();
function withWidgetQueueLock<T>(fn: () => Promise<T>): Promise<T> {
  const prev = widgetQueueLockTail;
  let release!: () => void;
  widgetQueueLockTail = new Promise<void>(r => {
    release = r;
  });
  return prev
    .catch(() => {})
    .then(fn)
    .finally(release);
}

interface PendingDrainOverride {
  client: Pick<ConnectClient, 'call'>;
  defaultStationId?: string;
  bridgeOverride?: StarHelmWidgetBridgeAPI | null;
  offlineQueueOverride?: {
    load: () => Promise<OfflineTaskDraft[]>;
    save: (next: OfflineTaskDraft[]) => Promise<void>;
  };
  drainOpts?: DrainWidgetQueuesOptions;
}

let drainInFlight: Promise<{ syncedCompletions: number; syncedCreates: number; syncedActions: number }> | null = null;
let drainDirty = false;
let pendingDrainOverride: PendingDrainOverride | null = null;

export interface DrainWidgetQueuesOptions {
  activeHostId?: string;
  getOrConnectPeerClient?: (targetHostId: string) => Promise<Pick<ConnectClient, 'call'> | null>;
  onDispatchError?: (params: {
    draftId: string;
    taskId?: string;
    syncKey?: string;
    stationId: string;
    targetHostId?: string;
    clientRequestId: string;
    error: unknown;
  }) => void | Promise<void>;
}

export async function drainWidgetAndOfflineQueues(
  client: Pick<ConnectClient, 'call'>,
  defaultStationId?: string,
  bridgeOverride?: StarHelmWidgetBridgeAPI | null,
  offlineQueueOverride?: {
    load: () => Promise<OfflineTaskDraft[]>;
    save: (next: OfflineTaskDraft[]) => Promise<void>;
  },
  drainOpts?: DrainWidgetQueuesOptions,
): Promise<{ syncedCompletions: number; syncedCreates: number; syncedActions: number }> {
  if (drainInFlight) {
    pendingDrainOverride = {
      client,
      defaultStationId,
      bridgeOverride,
      offlineQueueOverride,
      drainOpts,
    };
    drainDirty = true;
    return drainInFlight;
  }

  let activeClient = client;
  let activeDefaultStationId = defaultStationId;
  let activeBridgeOverride = bridgeOverride;
  let activeOfflineQueueOverride = offlineQueueOverride;
  let activeDrainOpts = drainOpts;

  const run = withWidgetQueueLock(async () => {
    let totalCompletions = 0;
    let totalCreates = 0;
    let totalActions = 0;

    do {
      drainDirty = false;
      if (pendingDrainOverride) {
        const nextOverride = pendingDrainOverride;
        pendingDrainOverride = null;
        const clientChanged = nextOverride.client !== activeClient;
        activeClient = nextOverride.client;
        if (nextOverride.defaultStationId !== undefined || clientChanged) {
          activeDefaultStationId = nextOverride.defaultStationId;
        }
        if (nextOverride.bridgeOverride !== undefined) {
          activeBridgeOverride = nextOverride.bridgeOverride;
        }
        if (nextOverride.offlineQueueOverride !== undefined) {
          activeOfflineQueueOverride = nextOverride.offlineQueueOverride;
        }
        if (nextOverride.drainOpts !== undefined || clientChanged) {
          activeDrainOpts = nextOverride.drainOpts;
        }
      }

      const loadQueue = activeOfflineQueueOverride ? activeOfflineQueueOverride.load : loadOfflineTaskQueue;
      const saveQueue = activeOfflineQueueOverride
        ? activeOfflineQueueOverride.save
        : async (next: OfflineTaskDraft[]) => {
            const storage = getAsyncStorage();
            if (storage) await storage.setItem(KEY_OFFLINE_CREATES, JSON.stringify(next));
          };

      const cancelledOfflineIds = new Set<string>();
      const draftFoldMap = new Map<string, LocalDraftFoldPatch>();
      const draftActionKeysByDraftId = new Map<string, string[]>();
      let allLoadedActionsCount = 0;
      const immediateDoneActionKeys: string[] = [];

      // 1. Drain offline widget actions recorded by the Android home screen widgets & floating popups
      const bridge = activeBridgeOverride !== undefined ? activeBridgeOverride : getNativeBridge();
      if (bridge) {
        try {
          const raw = await bridge.getPendingActions();
          const parsed = JSON.parse(raw || '[]');
          const actions: PendingWidgetAction[] = Array.isArray(parsed) ? parsed : [];
          allLoadedActionsCount = actions.length;
          if (actions.length > 0) {
            for (const act of actions) {
              if (!act?.action) continue;
              const actionKey = act.id || act.taskId;
              const isLocalDraft =
                Boolean(act.taskId) && (act.taskId.startsWith('offline_') || act.taskId.startsWith('widget_'));

              if (act.action === 'postpone_overdue') {
                try {
                  await activeClient.call('mobile.postponeOverdue', {}, { idempotent: true, timeoutMs: 12000 });
                  if (actionKey) immediateDoneActionKeys.push(actionKey);
                  totalActions++;
                } catch {
                  // Retry next sync
                }
                continue;
              }

              if (!act.taskId) continue;

              // If user acted on a local offline_* or widget_* draft before it was synced,
              // fold edit_task / toggle_pin / dispatch (and cancel/reopen) onto the queued draft!
              if (isLocalDraft) {
                foldActionOntoDraft(act, cancelledOfflineIds, draftFoldMap);
                if (actionKey) {
                  const list = draftActionKeysByDraftId.get(act.taskId) || [];
                  list.push(actionKey);
                  draftActionKeysByDraftId.set(act.taskId, list);
                }
                continue;
              }

              try {
                const actSyncKey = String(act.syncKey || '').trim();
                const syncKeyPart = actSyncKey ? { syncKey: actSyncKey } : {};
                const actReqId = actionKey ? `widget:${actionKey}` : undefined;
                switch (act.action) {
                  case 'complete': {
                    await activeClient.call(
                      'mobile.closeTask',
                      { taskId: act.taskId, ...syncKeyPart, syncRemote: true },
                      { idempotent: true, ...(actReqId ? { clientRequestId: actReqId } : {}), timeoutMs: 15000 },
                    );
                    if (actionKey) immediateDoneActionKeys.push(actionKey);
                    totalCompletions++;
                    totalActions++;
                    break;
                  }
                  case 'reopen': {
                    await activeClient.call(
                      'mobile.reopenTask',
                      { taskId: act.taskId, ...syncKeyPart },
                      { idempotent: true, ...(actReqId ? { clientRequestId: actReqId } : {}), timeoutMs: 10000 },
                    );
                    if (actionKey) immediateDoneActionKeys.push(actionKey);
                    totalActions++;
                    break;
                  }
                  case 'toggle_pin': {
                    await activeClient.call(
                      'mobile.togglePinTask',
                      { taskId: act.taskId, ...syncKeyPart },
                      { idempotent: true, ...(actReqId ? { clientRequestId: actReqId } : {}), timeoutMs: 10000 },
                    );
                    if (actionKey) immediateDoneActionKeys.push(actionKey);
                    totalActions++;
                    break;
                  }
                  case 'shelve': {
                    await activeClient.call(
                      'mobile.shelveTask',
                      { taskId: act.taskId, ...syncKeyPart, reason: act.payload?.reason || '小组件搁置' },
                      { idempotent: true, ...(actReqId ? { clientRequestId: actReqId } : {}), timeoutMs: 10000 },
                    );
                    if (actionKey) immediateDoneActionKeys.push(actionKey);
                    totalActions++;
                    break;
                  }
                  case 'dispatch': {
                    const targetStation = act.stationId || activeDefaultStationId;
                    if (!targetStation) {
                      // Wait until bootstrap provides a ready stationId
                      break;
                    }
                    const cleanTargetHostId = String(act.targetHostId || '').trim();
                    const cleanActiveHostId = String(activeDrainOpts?.activeHostId || '').trim();
                    let dispatchClient: Pick<ConnectClient, 'call'> = activeClient;
                    if (
                      cleanTargetHostId &&
                      activeDrainOpts?.getOrConnectPeerClient &&
                      (!cleanActiveHostId || cleanTargetHostId.toLowerCase() !== cleanActiveHostId.toLowerCase())
                    ) {
                      const peerClient = await activeDrainOpts.getOrConnectPeerClient(cleanTargetHostId);
                      if (!peerClient) {
                        throw new Error(`target host ${cleanTargetHostId} is unreachable`);
                      }
                      dispatchClient = peerClient;
                    }
                    await dispatchClient.call(
                      'mobile.dispatchTask',
                      {
                        taskId: act.taskId,
                        ...syncKeyPart,
                        stationId: targetStation,
                        ...(cleanTargetHostId ? { targetHostId: cleanTargetHostId } : {}),
                      },
                      { idempotent: true, ...(actReqId ? { clientRequestId: actReqId } : {}), timeoutMs: 12000 },
                    );
                    if (actionKey) immediateDoneActionKeys.push(actionKey);
                    totalActions++;
                    break;
                  }
                  case 'edit_task': {
                    const detRes = await activeClient.call<{ task?: MobileTaskDetail } | MobileTaskDetail>(
                      'mobile.getTaskDetail',
                      { taskId: act.taskId, ...syncKeyPart },
                      { timeoutMs: 10000 },
                    );
                    const full = (detRes as { task?: MobileTaskDetail })?.task || (detRes as MobileTaskDetail);
                    if (!full?.id) throw new Error('任务不存在');
                    const p = act.payload || {};
                    const editSyncKey = String(full.syncKey || actSyncKey || '').trim();
                    await activeClient.call(
                      'mobile.editTask',
                      {
                        taskId: full.id,
                        ...(editSyncKey ? { syncKey: editSyncKey } : {}),
                        title: p.title !== undefined ? p.title : full.title || '',
                        description: p.description !== undefined ? p.description : full.description || '',
                        extraNotes: full.extraNotes || '',
                        startAt: p.startAt !== undefined ? p.startAt : full.startAt || '',
                        due: p.due !== undefined ? p.due : full.due || '',
                        priority: p.priority !== undefined ? p.priority : full.priority || 0,
                        tags: full.tags || [],
                        assignee: full.sourceAssignee || '',
                        assigneeId: full.sourceAssigneeId || '',
                        progress: full.progress || 0,
                        lean: true,
                      },
                      { idempotent: true, ...(actReqId ? { clientRequestId: actReqId } : {}), timeoutMs: 15000 },
                    );
                    if (actionKey) immediateDoneActionKeys.push(actionKey);
                    totalActions++;
                    break;
                  }
                  default: {
                    if (actionKey) immediateDoneActionKeys.push(actionKey);
                    break;
                  }
                }
              } catch (e) {
                const msg = e instanceof Error ? e.message : String(e);
                const ageMs = Date.now() - Number(act.at || 0);
                // Only discard "not found" after a 5-minute grace period so a temporary failover to a
                // peer host that hasn't synced the task yet never silently drops a completion action.
                if (/不存在|not found/i.test(msg) && ageMs > 5 * 60 * 1000) {
                  if (actionKey) immediateDoneActionKeys.push(actionKey);
                }
              }
            }
          }
        } catch {
          // Ignore bridge read failures
        }
      }

      const knownDraftIds = new Set<string>();
      const resolvedDraftIds = new Set<string>();
      let nativeCreatesLoaded = false;
      let appCreatesLoaded = false;

      const createDraftOnHost = async (item: OfflineTaskDraft): Promise<boolean> => {
        knownDraftIds.add(item.id);
        if (cancelledOfflineIds.has(item.id)) {
          resolvedDraftIds.add(item.id);
          return true;
        }
        const effective = applyDraftFoldPatch(item, draftFoldMap.get(item.id));
        const deterministicSyncKey = String(item.syncKey || '').trim() || `local:mob_${item.id}`;
        const cleanTargetHostId = String(effective.targetHostId || '').trim();
        const cleanActiveHostId = String(activeDrainOpts?.activeHostId || '').trim();
        const isCrossHostCreate = Boolean(
          effective.dispatchAfter &&
            cleanTargetHostId &&
            activeDrainOpts?.getOrConnectPeerClient &&
            (!cleanActiveHostId || cleanTargetHostId.toLowerCase() !== cleanActiveHostId.toLowerCase()),
        );
        let targetClient: Pick<ConnectClient, 'call'> = activeClient;
        if (isCrossHostCreate) {
          const peerClient = await activeDrainOpts!.getOrConnectPeerClient!(cleanTargetHostId);
          if (!peerClient) {
            throw new Error(`target host ${cleanTargetHostId} is unreachable`);
          }
          targetClient = peerClient;
        }
        const res = await targetClient.call<{ task?: { id: string; syncKey?: string }; id?: string }>(
          'mobile.createTask',
          {
            title: effective.title,
            description: effective.description,
            startAt: effective.startAt,
            due: effective.due,
            priority: effective.priority,
            syncKey: deterministicSyncKey,
          },
          { idempotent: true, clientRequestId: item.id, timeoutMs: 12000 },
        );
        const tid = res?.task?.id || res?.id;
        const resolvedSyncKey = String(res?.task?.syncKey || deterministicSyncKey).trim();
        if (effective.pinned && (tid || resolvedSyncKey)) {
          await targetClient
            .call(
              'mobile.togglePinTask',
              {
                ...(tid ? { taskId: tid } : {}),
                ...(resolvedSyncKey ? { syncKey: resolvedSyncKey } : {}),
              },
              { idempotent: true, clientRequestId: `${item.id}:pin`, timeoutMs: 10000 },
            )
            .catch(() => {});
        }
        const dispatchSt = effective.stationId || activeDefaultStationId;
        if (effective.dispatchAfter && (tid || resolvedSyncKey)) {
          if (!dispatchSt) {
            const missingStationErr = new Error('default station is not ready for dispatch');
            if (activeDrainOpts?.onDispatchError) {
              await activeDrainOpts.onDispatchError({
                draftId: item.id,
                taskId: tid,
                syncKey: resolvedSyncKey,
                stationId: '',
                targetHostId: cleanTargetHostId || undefined,
                clientRequestId: `${item.id}:dispatch`,
                error: missingStationErr,
              });
            } else {
              throw missingStationErr;
            }
          } else {
            try {
              await targetClient.call(
                'mobile.dispatchTask',
                {
                  ...(tid ? { taskId: tid } : {}),
                  ...(resolvedSyncKey ? { syncKey: resolvedSyncKey } : {}),
                  stationId: dispatchSt,
                  ...(cleanTargetHostId ? { targetHostId: cleanTargetHostId } : {}),
                },
                { idempotent: true, clientRequestId: `${item.id}:dispatch`, timeoutMs: 12000 },
              );
            } catch (dispatchErr) {
              // Do NOT silently swallow dispatch errors: either hand off to caller's retryable outbox
              // handler, or rethrow so this draft remains queued for idempotent retry.
              if (activeDrainOpts?.onDispatchError) {
                await activeDrainOpts.onDispatchError({
                  draftId: item.id,
                  taskId: tid,
                  syncKey: resolvedSyncKey,
                  stationId: dispatchSt,
                  targetHostId: cleanTargetHostId || undefined,
                  clientRequestId: `${item.id}:dispatch`,
                  error: dispatchErr,
                });
              } else {
                throw dispatchErr;
              }
            }
          }
        }
        resolvedDraftIds.add(item.id);
        totalCreates++;
        return true;
      };

      // 1b. Drain tasks created from the native Android floating home-screen Quick-Add overlay
      if (bridge && typeof bridge.getPendingCreates === 'function') {
        try {
          const rawCreates = await bridge.getPendingCreates();
          const parsedCreates = JSON.parse(rawCreates || '[]');
          const nativeCreates: OfflineTaskDraft[] = Array.isArray(parsedCreates) ? parsedCreates : [];
          if (Array.isArray(parsedCreates)) {
            nativeCreatesLoaded = true;
          }
          if (nativeCreates.length > 0) {
            const doneCreateIds: string[] = [];
            for (const item of nativeCreates) {
              if (!item?.id || !item?.title) continue;
              try {
                if (await createDraftOnHost(item)) {
                  doneCreateIds.push(item.id);
                }
              } catch {
                // Keep failed item (and its folded actions) for next sync
              }
            }
            if (doneCreateIds.length > 0 && typeof bridge.removePendingCreates === 'function') {
              await bridge.removePendingCreates(JSON.stringify(doneCreateIds));
            }
          }
        } catch {
          // Ignore bridge read failures; keep nativeCreatesLoaded = false so widget_* actions are not pruned
        }
      }

      // 2. Drain offline quick-add tasks saved while host PC was unreachable
      const appLoad = await loadOfflineTaskQueueStrict(activeOfflineQueueOverride?.load);
      appCreatesLoaded = appLoad.loaded;
      const queued = appLoad.items;
      if (queued.length > 0) {
        const processedIds = new Set<string>(cancelledOfflineIds);
        for (const item of queued) {
          try {
            if (await createDraftOnHost(item)) {
              processedIds.add(item.id);
            }
          } catch {
            // Keep failed item (and its folded actions) for next reconnect
          }
        }
        if (processedIds.size > 0) {
          // Re-read latest queue before filtering so tasks added mid-drain are NEVER overwritten!
          const latest = await loadQueue();
          const remaining = latest.filter(x => !processedIds.has(x.id));
          await saveQueue(remaining);
        }
      }

      // 3. Remove all completed non-draft actions + folded actions for resolved or already-gone drafts
      if (bridge && allLoadedActionsCount > 0) {
        const allDoneKeys = [...immediateDoneActionKeys];
        for (const [draftId, keys] of draftActionKeysByDraftId.entries()) {
          if (resolvedDraftIds.has(draftId)) {
            allDoneKeys.push(...keys);
            continue;
          }
          const ownerQueueLoaded = draftId.startsWith('widget_')
            ? nativeCreatesLoaded
            : draftId.startsWith('offline_')
              ? appCreatesLoaded
              : nativeCreatesLoaded && appCreatesLoaded;
          if (ownerQueueLoaded && !knownDraftIds.has(draftId)) {
            allDoneKeys.push(...keys);
          }
        }
        if (allDoneKeys.length > 0) {
          try {
            if (typeof bridge.removePendingActions === 'function') {
              await bridge.removePendingActions(JSON.stringify(allDoneKeys));
            } else if (allDoneKeys.length >= allLoadedActionsCount) {
              await bridge.clearPendingActions();
            }
          } catch {
            // Ignore cleanup errors
          }
        }
      }
    } while (drainDirty);

    return { syncedCompletions: totalCompletions, syncedCreates: totalCreates, syncedActions: totalActions };
  });

  drainInFlight = run;
  try {
    return await run;
  } finally {
    drainInFlight = null;
    drainDirty = false;
    pendingDrainOverride = null;
  }
}

export interface DrainToOfflineMailboxOptions {
  bridgeOverride?: StarHelmWidgetBridgeAPI | null;
  offlineQueueOverride?: {
    load: () => Promise<OfflineTaskDraft[]>;
    save: (next: OfflineTaskDraft[]) => Promise<void>;
  };
  cachedTasks?: ReadonlyArray<
    Pick<MobileTaskSummary, 'id' | 'syncKey' | 'pinned'> & Partial<Pick<MobileTaskSummary, 'dueAt' | 'status'>>
  > | null;
  defaultStationId?: string;
  onDispatchFollowup?: (params: {
    syncKey: string;
    stationId?: string;
    targetHostId?: string;
    clientRequestId: string;
  }) => Promise<void>;
}

/**
 * Drains native widget pending creates/actions AND AsyncStorage app offline drafts (`offline_*`)
 * directly into the blind OfflineMailboxClient when ALL desktop hosts in the Sync Space are offline,
 * clearing drained items cleanly BEFORE pulling fresh snapshots. Shares a single-flight lock with
 * `drainWidgetAndOfflineQueues`.
 */
export async function drainWidgetQueuesToOfflineMailbox(
  mailbox: Pick<OfflineMailboxClient, 'quickCreateTaskOffline' | 'appendMobileOps'>,
  opts?: DrainToOfflineMailboxOptions,
): Promise<{ uploadedCreates: number; uploadedActions: number }> {
  return withWidgetQueueLock(async () => {
    const bridge = opts?.bridgeOverride !== undefined ? opts.bridgeOverride : getNativeBridge();
    const loadQueue = opts?.offlineQueueOverride ? opts.offlineQueueOverride.load : loadOfflineTaskQueue;
    const saveQueue = opts?.offlineQueueOverride
      ? opts.offlineQueueOverride.save
      : async (next: OfflineTaskDraft[]) => {
          const storage = getAsyncStorage();
          if (storage) await storage.setItem(KEY_OFFLINE_CREATES, JSON.stringify(next));
        };

    let uploadedCreates = 0;
    let uploadedActions = 0;

    let actions: PendingWidgetAction[] = [];
    if (bridge) {
      try {
        const raw = await bridge.getPendingActions();
        const parsed = JSON.parse(raw || '[]');
        if (Array.isArray(parsed)) actions = parsed;
      } catch {
        actions = [];
      }
    }

    let nativeCreates: OfflineTaskDraft[] = [];
    let nativeCreatesLoaded = false;
    if (bridge && typeof bridge.getPendingCreates === 'function') {
      try {
        const rawCreates = await bridge.getPendingCreates();
        const parsedCreates = JSON.parse(rawCreates || '[]');
        if (Array.isArray(parsedCreates)) {
          nativeCreates = parsedCreates;
          nativeCreatesLoaded = true;
        }
      } catch {
        nativeCreates = [];
        nativeCreatesLoaded = false;
      }
    }

    const cancelledOfflineIds = new Set<string>();
    const draftFoldMap = new Map<string, LocalDraftFoldPatch>();
    const draftActionKeysByDraftId = new Map<string, string[]>();
    const nonDraftActions: PendingWidgetAction[] = [];

    for (const act of actions) {
      if (!act?.action) continue;
      const actionKey = act.id || act.taskId;
      const isLocalDraft =
        Boolean(act.taskId) && (act.taskId.startsWith('offline_') || act.taskId.startsWith('widget_'));
      if (isLocalDraft) {
        foldActionOntoDraft(act, cancelledOfflineIds, draftFoldMap);
        if (actionKey) {
          const list = draftActionKeysByDraftId.get(act.taskId) || [];
          list.push(actionKey);
          draftActionKeysByDraftId.set(act.taskId, list);
        }
      } else {
        nonDraftActions.push(act);
      }
    }

    // 1. Drain native widget quick-add drafts AND AsyncStorage app offline drafts (`offline_*`) to mailbox
    const knownDraftIds = new Set<string>();
    const resolvedDraftIds = new Set<string>();

    const uploadDraftToMailbox = async (item: OfflineTaskDraft): Promise<boolean> => {
      knownDraftIds.add(item.id);
      if (cancelledOfflineIds.has(item.id)) {
        resolvedDraftIds.add(item.id);
        return true;
      }
      const effective = applyDraftFoldPatch(item, draftFoldMap.get(item.id));
      const deterministicSyncKey = String(item.syncKey || '').trim() || `local:mob_${item.id}`;
      await mailbox.quickCreateTaskOffline({
        title: effective.title,
        description: effective.description,
        startAt: effective.startAt || undefined,
        dueAt: effective.due || undefined,
        priority: effective.priority,
        pinned: effective.pinned ? true : undefined,
        entityKey: deterministicSyncKey,
        clientRequestId: item.id,
        sourceLabel: '离线信箱',
      });
      if (effective.dispatchAfter && opts?.onDispatchFollowup) {
        await opts.onDispatchFollowup({
          syncKey: deterministicSyncKey,
          stationId: effective.stationId || opts.defaultStationId,
          targetHostId: effective.targetHostId || undefined,
          clientRequestId: `${item.id}:dispatch`,
        });
      }
      resolvedDraftIds.add(item.id);
      uploadedCreates++;
      return true;
    };

    const doneCreateIds: string[] = [];
    for (const item of nativeCreates) {
      if (!item?.id || !item?.title) continue;
      try {
        if (await uploadDraftToMailbox(item)) {
          doneCreateIds.push(item.id);
        }
      } catch {
        // Keep item for retry
      }
    }

    if (bridge && doneCreateIds.length > 0 && typeof bridge.removePendingCreates === 'function') {
      await bridge.removePendingCreates(JSON.stringify(doneCreateIds)).catch(() => {});
    }

    // 1b. Drain AsyncStorage app-created offline drafts (`offline_*`)
    const appLoad = await loadOfflineTaskQueueStrict(opts?.offlineQueueOverride?.load);
    const appCreatesLoaded = appLoad.loaded;
    const appOfflineDrafts = appLoad.items;
    if (appOfflineDrafts.length > 0) {
      const processedOfflineIds = new Set<string>(cancelledOfflineIds);
      for (const item of appOfflineDrafts) {
        if (!item?.id || !item?.title) continue;
        try {
          if (await uploadDraftToMailbox(item)) {
            processedOfflineIds.add(item.id);
          }
        } catch {
          // Keep failed draft for next sync
        }
      }
      if (processedOfflineIds.size > 0) {
        // Re-read latest queue before filtering so drafts added mid-drain are never overwritten
        const latest = await loadQueue().catch(() => appOfflineDrafts);
        const remaining = latest.filter(x => !processedOfflineIds.has(x.id));
        await saveQueue(remaining).catch(() => {});
      }
    }

    // 2. Drain ledger widget actions (complete, reopen, shelve, toggle_pin, edit_task, postpone_overdue, dispatch)
    const cachedById = new Map<
      string,
      Pick<MobileTaskSummary, 'id' | 'syncKey' | 'pinned'> & Partial<Pick<MobileTaskSummary, 'dueAt' | 'status'>>
    >();
    const cachedBySyncKey = new Map<
      string,
      Pick<MobileTaskSummary, 'id' | 'syncKey' | 'pinned'> & Partial<Pick<MobileTaskSummary, 'dueAt' | 'status'>>
    >();
    for (const t of opts?.cachedTasks || []) {
      if (t?.id) cachedById.set(t.id, t);
      if (t?.syncKey) cachedBySyncKey.set(t.syncKey, t);
    }
    const pinnedState = new Map<string, boolean>();
    const opsToUpload: MobileOfflineOpInput[] = [];
    const uploadedActionKeys: string[] = [];
    const doneActionKeys: string[] = [];

    for (const act of nonDraftActions) {
      const actionKey = act.id || act.taskId;
      const nowMs = typeof act.at === 'number' && act.at > 0 ? act.at : Date.now();

      if (act.action === 'postpone_overdue') {
        if (!Array.isArray(opts?.cachedTasks)) {
          continue;
        }
        const hasScheduleSnapshot =
          opts.cachedTasks.length === 0 ||
          opts.cachedTasks.some(t => t?.dueAt !== undefined || t?.status !== undefined);
        if (!hasScheduleSnapshot) {
          continue;
        }
        const nowDate = new Date(nowMs);
        const todayYmd = formatLocalYMD(nowDate);
        let overdueCount = 0;
        for (const t of opts.cachedTasks) {
          const sk = String(t?.syncKey || '').trim();
          if (!sk) continue;
          const st = String(t.status || '');
          if (st === 'done' || st === 'cancelled' || st === 'shelved' || st === 'archived') continue;
          const meta = parseDueMeta(t.dueAt, nowDate);
          if (!meta || !meta.overdue) continue;
          const nextDue = meta.hasTime
            ? `${todayYmd} ${pad2(meta.date.getHours())}:${pad2(meta.date.getMinutes())}`
            : todayYmd;
          opsToUpload.push({
            entityType: 'task',
            entityKey: sk,
            field: 'due_at',
            opKind: 'set',
            value: nextDue,
            nowMs,
          });
          overdueCount++;
        }
        if (overdueCount > 0 && actionKey) {
          uploadedActionKeys.push(actionKey);
        } else if (overdueCount === 0 && actionKey) {
          doneActionKeys.push(actionKey);
        }
        continue;
      }

      if (!act.taskId) continue;

      const cached = cachedById.get(act.taskId) || (act.syncKey ? cachedBySyncKey.get(act.syncKey) : undefined);
      const syncKey = String(act.syncKey || cached?.syncKey || '').trim();
      if (!syncKey) continue;

      if (act.action === 'dispatch') {
        if (opts?.onDispatchFollowup) {
          try {
            await opts.onDispatchFollowup({
              syncKey,
              stationId: act.stationId || opts.defaultStationId,
              targetHostId: act.targetHostId || undefined,
              clientRequestId: actionKey ? `widget:${actionKey}:dispatch` : `${syncKey}:dispatch`,
            });
            if (actionKey) doneActionKeys.push(actionKey);
            uploadedActions++;
          } catch {
            // Keep dispatch action for retry
          }
        }
        continue;
      }

      let emitted = false;

      switch (act.action) {
        case 'complete':
          opsToUpload.push({
            entityType: 'task',
            entityKey: syncKey,
            field: 'lifecycle_bundle',
            opKind: 'set',
            value: { st: 'done' },
            nowMs,
          });
          emitted = true;
          break;
        case 'reopen':
          opsToUpload.push({
            entityType: 'task',
            entityKey: syncKey,
            field: 'lifecycle_bundle',
            opKind: 'set',
            value: { st: 'inbox' },
            nowMs,
          });
          emitted = true;
          break;
        case 'shelve':
          opsToUpload.push({
            entityType: 'task',
            entityKey: syncKey,
            field: 'lifecycle_bundle',
            opKind: 'set',
            value: { st: 'shelved', shelveReason: act.payload?.reason || '小组件搁置' },
            nowMs,
          });
          emitted = true;
          break;
        case 'toggle_pin': {
          const curPinned = pinnedState.has(syncKey) ? pinnedState.get(syncKey)! : Boolean(cached?.pinned);
          const nextPinned = !curPinned;
          pinnedState.set(syncKey, nextPinned);
          opsToUpload.push({
            entityType: 'task',
            entityKey: syncKey,
            field: 'pinned',
            opKind: 'set',
            value: nextPinned,
            nowMs,
          });
          emitted = true;
          break;
        }
        case 'edit_task': {
          const p = act.payload || {};
          if (p.title !== undefined) {
            opsToUpload.push({ entityType: 'task', entityKey: syncKey, field: 'title', opKind: 'set', value: p.title, nowMs });
            emitted = true;
          }
          if (p.description !== undefined) {
            opsToUpload.push({ entityType: 'task', entityKey: syncKey, field: 'description', opKind: 'set', value: p.description, nowMs });
            emitted = true;
          }
          if (p.startAt !== undefined) {
            opsToUpload.push({ entityType: 'task', entityKey: syncKey, field: 'start_at', opKind: 'set', value: p.startAt, nowMs });
            emitted = true;
          }
          if (p.due !== undefined) {
            opsToUpload.push({ entityType: 'task', entityKey: syncKey, field: 'due_at', opKind: 'set', value: p.due, nowMs });
            emitted = true;
          }
          if (p.priority !== undefined) {
            opsToUpload.push({ entityType: 'task', entityKey: syncKey, field: 'priority', opKind: 'set', value: p.priority, nowMs });
            emitted = true;
          }
          break;
        }
      }
      if (emitted && actionKey) {
        uploadedActionKeys.push(actionKey);
      }
    }

    if (opsToUpload.length > 0) {
      try {
        await mailbox.appendMobileOps(opsToUpload);
        doneActionKeys.push(...uploadedActionKeys);
        uploadedActions += uploadedActionKeys.length;
      } catch {
        // Keep actions for retry
      }
    }

    for (const [draftId, keys] of draftActionKeysByDraftId.entries()) {
      if (resolvedDraftIds.has(draftId)) {
        doneActionKeys.push(...keys);
        continue;
      }
      const ownerQueueLoaded = draftId.startsWith('widget_')
        ? nativeCreatesLoaded
        : draftId.startsWith('offline_')
          ? appCreatesLoaded
          : nativeCreatesLoaded && appCreatesLoaded;
      if (ownerQueueLoaded && !knownDraftIds.has(draftId)) {
        doneActionKeys.push(...keys);
      }
    }

    if (bridge && doneActionKeys.length > 0) {
      try {
        if (typeof bridge.removePendingActions === 'function') {
          await bridge.removePendingActions(JSON.stringify(doneActionKeys));
        } else if (doneActionKeys.length >= actions.length) {
          await bridge.clearPendingActions();
        }
      } catch {
        // Ignore cleanup errors
      }
    }

    return { uploadedCreates, uploadedActions };
  });
}
