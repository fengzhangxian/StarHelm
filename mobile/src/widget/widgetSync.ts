import AsyncStorage from '@react-native-async-storage/async-storage';
import { NativeModules, Platform } from 'react-native';
import type { ConnectClient } from '../transport/client';
import type { MobileTaskSummary } from '../types';

const KEY_OFFLINE_CREATES = 'starhelm_offline_task_creates_v1';

interface StarHelmWidgetBridgeAPI {
  updateTasks(tasksJson: string): Promise<boolean>;
  getPendingActions(): Promise<string>;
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

export function parseDueMeta(raw?: string, now = new Date()): ParsedDueMeta | null {
  const s = String(raw || '').trim();
  if (!s) return null;
  let d: Date | null = null;
  let hasTime = false;
  const m = s.match(/^(\d{4})[-/](\d{1,2})[-/](\d{1,2})(?:[T\s](\d{1,2}):(\d{2}))?/);
  if (m) {
    hasTime = m[4] !== undefined;
    d = new Date(
      Number(m[1]),
      Number(m[2]) - 1,
      Number(m[3]),
      hasTime ? Number(m[4]) : 23,
      hasTime ? Number(m[5]) : 59,
      0,
      0,
    );
  } else {
    const parsed = new Date(s);
    if (!Number.isNaN(parsed.getTime())) {
      d = parsed;
      hasTime = /T\d{2}:\d{2}|\s\d{2}:\d{2}/.test(s);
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
): { title: string; due: string; priority: number } {
  let title = String(rawTitle || '').trim();
  let priority = basePriority;
  if (/!!|！{2}|紧急|高优/.test(title)) {
    priority = Math.max(priority, 5);
    title = title.replace(/!!|！{2}/g, '').trim();
  } else if (/^!/.test(title)) {
    priority = Math.max(priority, 3);
    title = title.replace(/^!+/, '').trim();
  }
  const now = new Date();
  let due = '';
  const tmMatch = title.match(/(今天|明天)?\s*(\d{1,2}):(\d{2})/);
  if (tmMatch) {
    const base = tmMatch[1] === '明天' ? new Date(now.getTime() + 86400000) : now;
    due = `${formatLocalYMD(base)} ${pad2(Number(tmMatch[2]))}:${tmMatch[3]}`;
  } else if (/明天/.test(title) || preset === 'tomorrow') {
    due = `${formatLocalYMD(new Date(now.getTime() + 86400000))} 23:59`;
  } else if (preset === 'today') {
    due = `${formatLocalYMD(now)} 23:59`;
  }
  return { title: title || rawTitle.trim(), due, priority };
}

function getNativeBridge(): StarHelmWidgetBridgeAPI | null {
  if (Platform.OS !== 'android') return null;
  const mod = NativeModules?.StarHelmWidgetBridge as StarHelmWidgetBridgeAPI | undefined;
  return mod && typeof mod.updateTasks === 'function' ? mod : null;
}

export function projectWidgetItems(tasks: MobileTaskSummary[], now = new Date()) {
  return tasks
    .filter(
      t =>
        t.status !== 'done' &&
        t.status !== 'cancelled' &&
        t.status !== 'shelved',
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
      };
    })
    .slice(0, 60);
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

export async function drainWidgetAndOfflineQueues(
  client: ConnectClient,
  defaultStationId?: string,
): Promise<{ syncedCompletions: number; syncedCreates: number }> {
  let syncedCompletions = 0;
  let syncedCreates = 0;

  // 1. Drain offline checkbox completions recorded by the Android home screen widget
  const bridge = getNativeBridge();
  if (bridge) {
    try {
      const raw = await bridge.getPendingActions();
      const parsed = JSON.parse(raw || '[]');
      const actions: PendingWidgetAction[] = Array.isArray(parsed) ? parsed : [];
      if (actions.length > 0) {
        let allOk = true;
        for (const act of actions) {
          if (!act?.taskId) continue;
          try {
            await client.call(
              'mobile.closeTask',
              { taskId: act.taskId, syncRemote: true },
              { idempotent: true, timeoutMs: 10000 },
            );
            syncedCompletions++;
          } catch {
            allOk = false;
          }
        }
        if (allOk || syncedCompletions > 0) {
          await bridge.clearPendingActions();
        }
      }
    } catch {
      // Ignore bridge read failures
    }
  }

  // 2. Drain offline quick-add tasks saved while host PC was unreachable
  const queued = await loadOfflineTaskQueue();
  if (queued.length > 0) {
    const remaining: OfflineTaskDraft[] = [];
    for (const item of queued) {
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
        syncedCreates++;
      } catch {
        remaining.push(item);
      }
    }
    await AsyncStorage.setItem(KEY_OFFLINE_CREATES, JSON.stringify(remaining));
  }

  return { syncedCompletions, syncedCreates };
}
