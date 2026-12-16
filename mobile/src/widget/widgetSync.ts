import AsyncStorage from '@react-native-async-storage/async-storage';
import { NativeModules, Platform } from 'react-native';
import type { ConnectClient } from '../transport/client';
import type { MobileTaskSummary } from '../types';

const KEY_OFFLINE_CREATES = 'starhelm_offline_task_creates_v1';

interface StarHelmWidgetBridgeAPI {
  updateTasks(tasksJson: string): Promise<boolean>;
  getPendingActions(): Promise<string>;
  removePendingActions?(taskIdsJson: string): Promise<boolean>;
  clearPendingActions(): Promise<boolean>;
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
  hasTime: boolean;
  isToday: boolean;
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
  const s = String(raw || '').trim();
  if (!s) return null;
  let d: Date | null = null;
  let hasTime = false;

  if (/^(今日|今天)$/.test(s)) {
    d = new Date(now.getFullYear(), now.getMonth(), now.getDate(), 23, 59, 0, 0);
    hasTime = false;
  } else if (/^(明日|明天)$/.test(s)) {
    const tm = new Date(now.getFullYear(), now.getMonth(), now.getDate() + 1, 23, 59, 0, 0);
    d = tm;
    hasTime = false;
  } else if (/(?:Z|[+-]\d{2}:?\d{2})$/i.test(s)) {
    // ISO-8601 with explicit UTC/offset suffix: let Date convert to local time accurately
    const parsed = new Date(s);
    if (!Number.isNaN(parsed.getTime())) {
      d = parsed;
      hasTime =
        !(d.getHours() === 0 && d.getMinutes() === 0 && d.getSeconds() === 0) &&
        !(d.getHours() === 23 && d.getMinutes() === 59);
    }
  } else {
    const mFull = s.match(/^(\d{4})[-/](\d{1,2})[-/](\d{1,2})(?:[T\s](\d{1,2}):(\d{2})(?::(\d{2}))?)?$/);
    if (mFull) {
      const hh = mFull[4] !== undefined ? Number(mFull[4]) : 23;
      const mm = mFull[5] !== undefined ? Number(mFull[5]) : 59;
      hasTime = mFull[4] !== undefined && !(hh === 0 && mm === 0) && !(hh === 23 && mm === 59);
      d = new Date(Number(mFull[1]), Number(mFull[2]) - 1, Number(mFull[3]), hh, mm, 0, 0);
    } else {
      const mShort = s.match(/^(\d{1,2})[-/](\d{1,2})(?:\s+(\d{1,2}):(\d{2}))?$/);
      if (mShort) {
        const mo = Number(mShort[1]);
        const da = Number(mShort[2]);
        const yr = inferYearNear(now, mo, da);
        const hh = mShort[3] !== undefined ? Number(mShort[3]) : 23;
        const mm = mShort[4] !== undefined ? Number(mShort[4]) : 59;
        hasTime = mShort[3] !== undefined && !(hh === 0 && mm === 0) && !(hh === 23 && mm === 59);
        d = new Date(yr, mo - 1, da, hh, mm, 0, 0);
      } else {
        const parsed = new Date(s);
        if (!Number.isNaN(parsed.getTime())) {
          d = parsed;
          hasTime = /T\d{2}:\d{2}|\s\d{2}:\d{2}/.test(s);
        }
      }
    }
  }
  if (!d || Number.isNaN(d.getTime())) return null;

  const startToday = new Date(now.getFullYear(), now.getMonth(), now.getDate(), 0, 0, 0, 0);
  const endToday = new Date(now.getFullYear(), now.getMonth(), now.getDate(), 23, 59, 59, 999);
  const startTomorrow = new Date(startToday.getTime() + 86400000);
  const endTomorrow = new Date(endToday.getTime() + 86400000);

  const isToday = d >= startToday && d <= endToday;
  const isTomorrow = d >= startTomorrow && d <= endTomorrow;
  const overdue = hasTime ? d.getTime() < now.getTime() : d.getTime() < startToday.getTime();

  let label = '';
  if (isToday) {
    label = hasTime ? `${pad2(d.getHours())}:${pad2(d.getMinutes())}` : '今天';
  } else if (isTomorrow) {
    label = hasTime ? `明天 ${pad2(d.getHours())}:${pad2(d.getMinutes())}` : '明天';
  } else {
    const md = `${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}`;
    label = hasTime ? `${md} ${pad2(d.getHours())}:${pad2(d.getMinutes())}` : md;
  }
  return { date: d, hasTime, isToday, overdue, label };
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
  if (Platform.OS !== 'android') return null;
  const mod = NativeModules?.StarHelmWidgetBridge as StarHelmWidgetBridgeAPI | undefined;
  return mod && typeof mod.updateTasks === 'function' ? mod : null;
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
      return {
        id: t.id,
        title: t.title,
        status: t.status,
        priority: Number(t.priority || 0),
        dueAt: t.dueAt || '',
        dueLabel: dueMeta ? dueMeta.label : '',
        overdue: Boolean(dueMeta?.overdue),
        isToday: dueMeta ? dueMeta.isToday : true,
        _dueMs: dueMeta ? dueMeta.date.getTime() : Number.MAX_SAFE_INTEGER,
      };
    });

  // Sort BEFORE slicing so urgent/overdue tasks are never truncated when >60 active tasks exist.
  projected.sort((a, b) => {
    if (a.overdue !== b.overdue) return a.overdue ? -1 : 1;
    if (b.priority !== a.priority) return b.priority - a.priority;
    return a._dueMs - b._dueMs;
  });

  return projected.slice(0, 60).map(({ _dueMs: _, ...rest }) => rest);
}

export async function syncTasksToHomeWidget(tasks: MobileTaskSummary[]): Promise<void> {
  const bridge = getNativeBridge();
  if (!bridge) return;
  try {
    const payload = projectWidgetItems(tasks);
    await bridge.updateTasks(JSON.stringify(payload));
  } catch {
    // Non-fatal: widget may not be added on home screen yet
  }
}

export async function loadOfflineTaskQueue(): Promise<OfflineTaskDraft[]> {
  try {
    const raw = await AsyncStorage.getItem(KEY_OFFLINE_CREATES);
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
  await AsyncStorage.setItem(KEY_OFFLINE_CREATES, JSON.stringify([...cur, entry]));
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
              // If user completed a local offline_* draft before it was synced, simply cancel that draft locally!
              if (act.taskId.startsWith('offline_')) {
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
          await AsyncStorage.setItem(KEY_OFFLINE_CREATES, JSON.stringify(remaining));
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
