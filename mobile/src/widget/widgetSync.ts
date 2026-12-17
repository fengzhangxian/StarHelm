import type { ConnectClient } from '../transport/client';
import type { MobileTaskSummary } from '../types';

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

interface StarHelmWidgetBridgeAPI {
  updateTasks(tasksJson: string): Promise<boolean>;
  getPendingActions(): Promise<string>;
  removePendingActions?(taskIdsJson: string): Promise<boolean>;
  clearPendingActions(): Promise<boolean>;
  getPendingCreates?(): Promise<string>;
  removePendingCreates?(idsJson: string): Promise<boolean>;
}

export interface OfflineTaskDraft {
  id: string;
  title: string;
  description: string;
  due?: string;
  priority: number;
  dispatchAfter?: boolean;
  createdAt: number;
}

interface PendingWidgetAction {
  taskId: string;
  action: 'complete';
  at: number;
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

  const mRel = s.match(/^(今日|今天|明日|明天)(?:\s+(\d{1,2}):(\d{2})(?::(\d{2}))?)?$/);
  if (mRel) {
    const isTom = /明/.test(mRel[1]);
    const base = new Date(now.getFullYear(), now.getMonth(), now.getDate() + (isTom ? 1 : 0));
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
  preset: 'today' | 'tomorrow' | 'none',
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
  const tmMatch = title.match(/(今天|今日|明天|明日)?\s*(\d{1,2}):(\d{2})/);
  if (tmMatch) {
    const hh = Number(tmMatch[2]);
    const mm = Number(tmMatch[3]);
    if (hh >= 0 && hh <= 23 && mm >= 0 && mm <= 59) {
      const base = tmMatch[1]
        ? /明/.test(tmMatch[1])
          ? new Date(now.getTime() + 86400000)
          : now
        : preset === 'tomorrow'
          ? new Date(now.getTime() + 86400000)
          : now;
      due = `${formatLocalYMD(base)} ${pad2(hh)}:${pad2(mm)}`;
      if (strip) {
        title = title.replace(tmMatch[0], ' ').replace(/\s+/g, ' ').trim();
      }
    }
  }
  if (!due) {
    if (/明天|明日/.test(title) || preset === 'tomorrow') {
      due = formatLocalYMD(new Date(now.getTime() + 86400000));
    } else if (preset === 'today') {
      due = formatLocalYMD(now);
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

export function projectWidgetItems(tasks: MobileTaskSummary[], now = new Date()) {
  const projected = tasks
    .filter(
      t =>
        t.status !== 'done' &&
        t.status !== 'cancelled' &&
        t.status !== 'shelved' &&
        String(t.status) !== 'archived',
    )
    .map(t => {
      const dueMeta = parseDueMeta(t.dueAt, now);
      let updatedLabel = '';
      if (t.updatedAt) {
        const ud = new Date(t.updatedAt);
        if (!Number.isNaN(ud.getTime())) {
          updatedLabel = `${pad2(ud.getMonth() + 1)}-${pad2(ud.getDate())} ${pad2(ud.getHours())}:${pad2(ud.getMinutes())}`;
        }
      }
      const stripDtAnchor = (raw?: string) =>
        String(raw || '')
          .replace(/\r\n/g, '\n')
          .replace(/^[ \t]*dingtalk:[A-Za-z0-9+/=_-]+(?::[A-Za-z0-9+/=_-]+)+[ \t]*$/gm, '')
          .replace(/\n{3,}/g, '\n\n')
          .trim();
      const cleanSrcLbl = String(t.sourceLabel || '').replace(/钉钉→滴答/g, '钉钉');
      return {
        id: t.id,
        title: t.title,
        description: stripDtAnchor(t.description).slice(0, 1500),
        attachments: Array.isArray(t.attachments)
          ? t.attachments.slice(0, 8).map(a => ({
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
        checkpointTitle: String(t.checkpointTitle || ''),
        splitCount: Number(t.splitCount || 0),
        releaseStage: String(t.releaseStage || ''),
        updatedLabel,
        status: t.status,
        priority: Number(t.priority || 0),
        dueAt: t.dueAt || '',
        dueYmd: dueMeta ? dueMeta.ymd : '',
        dueLabel: dueMeta ? dueMeta.label : '',
        overdue: Boolean(dueMeta?.overdue),
        isToday: Boolean(dueMeta?.isToday),
        isTomorrow: Boolean(dueMeta?.isTomorrow),
        inNext7Days: Boolean(dueMeta?.inNext7Days),
        _dueMs: dueMeta ? dueMeta.date.getTime() : Number.MAX_SAFE_INTEGER,
      };
    });

  // Sort BEFORE slicing so urgent/overdue tasks are never truncated when >60 active tasks exist.
  projected.sort((a, b) => {
    if (a.overdue !== b.overdue) return a.overdue ? -1 : 1;
    if (b.priority !== a.priority) return b.priority - a.priority;
    return a._dueMs - b._dueMs;
  });

  return projected.slice(0, 120).map(({ _dueMs: _, ...rest }) => rest);
}

export async function syncTasksToHomeWidget(tasks: MobileTaskSummary[]): Promise<void> {
  const bridge = getNativeBridge();
  if (!bridge) return;
  try {
    const offlineDrafts = await loadOfflineTaskQueue();
    const seenIds = new Set(tasks.map(t => t.id));
    const merged: MobileTaskSummary[] = [...tasks];
    for (const d of offlineDrafts) {
      if (!d?.id || seenIds.has(d.id)) continue;
      seenIds.add(d.id);
      merged.unshift({
        id: d.id,
        title: d.title,
        description: d.description || '',
        status: 'inbox',
        source: 'local',
        sourceLabel: '离线暂存',
        dueAt: d.due || undefined,
        priority: d.priority || 0,
        updatedAt: new Date(d.createdAt || Date.now()).toISOString(),
        createdAt: new Date(d.createdAt || Date.now()).toISOString(),
      });
    }
    const payload = projectWidgetItems(merged);
    await bridge.updateTasks(JSON.stringify(payload));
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

export async function enqueueOfflineTask(draft: Omit<OfflineTaskDraft, 'id' | 'createdAt'>): Promise<OfflineTaskDraft> {
  const cur = await loadOfflineTaskQueue();
  const entry: OfflineTaskDraft = {
    ...draft,
    id: `offline_${Date.now()}_${Math.random().toString(36).slice(2, 7)}`,
    createdAt: Date.now(),
  };
  const storage = getAsyncStorage();
  if (storage) await storage.setItem(KEY_OFFLINE_CREATES, JSON.stringify([...cur, entry]));
  return entry;
}

// Single-flight + dirty-rerun lock prevents concurrent double-drains from creating duplicate desktop tasks.
let drainInFlight: Promise<{ syncedCompletions: number; syncedCreates: number }> | null = null;
let drainDirty = false;

export async function drainWidgetAndOfflineQueues(
  client: ConnectClient,
  defaultStationId?: string,
): Promise<{ syncedCompletions: number; syncedCreates: number }> {
  if (drainInFlight) {
    drainDirty = true;
    return drainInFlight;
  }

  const run = (async () => {
    let totalCompletions = 0;
    let totalCreates = 0;

    do {
      drainDirty = false;
      const cancelledOfflineIds = new Set<string>();

      // 1. Drain offline checkbox completions recorded by the Android home screen widget
      const bridge = getNativeBridge();
      if (bridge) {
        try {
          const raw = await bridge.getPendingActions();
          const parsed = JSON.parse(raw || '[]');
          const actions: PendingWidgetAction[] = Array.isArray(parsed) ? parsed : [];
          if (actions.length > 0) {
            const doneIds: string[] = [];
            for (const act of actions) {
              if (!act?.taskId) continue;
              // If user completed a local offline_* or widget_* draft before it was synced, simply cancel that draft locally!
              if (act.taskId.startsWith('offline_') || act.taskId.startsWith('widget_')) {
                cancelledOfflineIds.add(act.taskId);
                doneIds.push(act.taskId);
                continue;
              }
              try {
                await client.call(
                  'mobile.closeTask',
                  { taskId: act.taskId, syncRemote: true },
                  { idempotent: true, timeoutMs: 10000 },
                );
                doneIds.push(act.taskId);
                totalCompletions++;
              } catch (e) {
                const msg = e instanceof Error ? e.message : String(e);
                if (/不存在|not found/i.test(msg)) {
                  doneIds.push(act.taskId);
                }
              }
            }
            if (doneIds.length > 0) {
              if (typeof bridge.removePendingActions === 'function') {
                await bridge.removePendingActions(JSON.stringify(doneIds));
              } else if (doneIds.length === actions.length) {
                await bridge.clearPendingActions();
              }
            }
          }
        } catch {
          // Ignore bridge read failures
        }
      }

      // 1b. Drain tasks created from the native Android floating home-screen Quick-Add overlay
      if (bridge && typeof bridge.getPendingCreates === 'function') {
        try {
          const rawCreates = await bridge.getPendingCreates();
          const parsedCreates = JSON.parse(rawCreates || '[]');
          const nativeCreates: OfflineTaskDraft[] = Array.isArray(parsedCreates) ? parsedCreates : [];
          if (nativeCreates.length > 0) {
            const doneCreateIds: string[] = [];
            for (const item of nativeCreates) {
              if (!item?.id || !item?.title) continue;
              if (cancelledOfflineIds.has(item.id)) {
                doneCreateIds.push(item.id);
                continue;
              }
              try {
                await client.call<{ task?: { id: string }; id?: string }>(
                  'mobile.createTask',
                  {
                    title: item.title,
                    description: item.description || '',
                    due: item.due || '',
                    priority: item.priority || 0,
                  },
                  { idempotent: true, timeoutMs: 12000 },
                );
                doneCreateIds.push(item.id);
                totalCreates++;
              } catch {
                // Keep failed item for next sync
              }
            }
            if (doneCreateIds.length > 0 && typeof bridge.removePendingCreates === 'function') {
              await bridge.removePendingCreates(JSON.stringify(doneCreateIds));
            }
          }
        } catch {
          // Ignore bridge read failures
        }
      }

      // 2. Drain offline quick-add tasks saved while host PC was unreachable
      const queued = await loadOfflineTaskQueue();
      if (queued.length > 0) {
        const processedIds = new Set<string>(cancelledOfflineIds);
        for (const item of queued) {
          if (cancelledOfflineIds.has(item.id)) continue;
          try {
            const res = await client.call<{ task?: { id: string }; id?: string }>(
              'mobile.createTask',
              {
                title: item.title,
                description: item.description,
                due: item.due || '',
                priority: item.priority || 0,
              },
              { idempotent: true, timeoutMs: 12000 },
            );
            const tid = res?.task?.id || res?.id;
            if (item.dispatchAfter && tid && defaultStationId) {
              await client
                .call(
                  'mobile.dispatchTask',
                  { taskId: tid, stationId: defaultStationId },
                  { idempotent: true, timeoutMs: 12000 },
                )
                .catch(() => {});
            }
            processedIds.add(item.id);
            totalCreates++;
          } catch {
            // Keep failed item for next reconnect
          }
        }
        if (processedIds.size > 0) {
          // Re-read latest queue before filtering so tasks added mid-drain are NEVER overwritten!
          const latest = await loadOfflineTaskQueue();
          const remaining = latest.filter(x => !processedIds.has(x.id));
          const storage = getAsyncStorage();
          if (storage) await storage.setItem(KEY_OFFLINE_CREATES, JSON.stringify(remaining));
        }
      }
    } while (drainDirty);

    return { syncedCompletions: totalCompletions, syncedCreates: totalCreates };
  })();

  drainInFlight = run;
  try {
    return await run;
  } finally {
    drainInFlight = null;
  }
}
