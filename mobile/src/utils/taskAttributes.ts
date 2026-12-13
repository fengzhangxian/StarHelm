import type { MobileTaskDetail, TaskRemoteMeta, TaskStatusOption } from '../types';

const SRC_STATUS_ZH: Record<string, string> = {
  undone: '未完成',
  completed: '已完成',
  abandoned: '已放弃',
  open: '未完成',
  closed: '已完成',
  inbox: '待派发',
  done: '已完成',
  cancelled: '已中止',
  shelved: '已搁置',
};

const TASK_ST_LBL: Record<string, string> = {
  inbox: '待派发',
  queued: '排队中',
  running: '执行中',
  needs_me: '待审批',
  review: '待验收',
  done: '已完成',
  cancelled: '已中止',
  failed: '失败',
  shelved: '已搁置',
};

export function formatSourceStatus(raw?: string, task?: Pick<MobileTaskDetail, 'source' | 'st'>): string {
  const s = String(raw || '').trim();
  if (s) return SRC_STATUS_ZH[s.toLowerCase()] || s;
  if (task?.source === 'local') return TASK_ST_LBL[task.st] || '待派发';
  return '未完成';
}

export function priorityLabel(priority?: number): string {
  switch (Number(priority) || 0) {
    case 5:
      return '高';
    case 3:
      return '中';
    case 1:
      return '低';
    default:
      return '无';
  }
}

export function formatDuePresetDate(offsetDays: number, targetWeekday?: number): string {
  const now = new Date();
  const dt = new Date(now.getFullYear(), now.getMonth(), now.getDate());
  if (typeof targetWeekday === 'number') {
    const cur = dt.getDay();
    let diff = (targetWeekday - cur + 7) % 7;
    if (diff === 0) diff = 7;
    dt.setDate(dt.getDate() + diff);
  } else {
    dt.setDate(dt.getDate() + offsetDays);
  }
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${dt.getFullYear()}-${pad(dt.getMonth() + 1)}-${pad(dt.getDate())}`;
}

export function buildFallbackStatuses(
  task: Pick<MobileTaskDetail, 'source' | 'sourceProjectId' | 'externalId'>,
  meta: TaskRemoteMeta | null,
): TaskStatusOption[] {
  if (meta?.statuses && meta.statuses.length > 0) {
    return meta.statuses;
  }
  const isPureNativeDt =
    task.source === 'dingtalk_dida' &&
    (!task.sourceProjectId || String(task.externalId || '').startsWith('dingtalk:'));
  if (task.source === 'dida365' || (task.source === 'dingtalk_dida' && !isPureNativeDt)) {
    return [
      { id: 'undone', name: '未完成' },
      { id: 'completed', name: '已完成' },
      { id: 'abandoned', name: '已放弃' },
    ];
  }
  if (task.source === 'local' || isPureNativeDt) {
    return [
      { id: 'inbox', name: '待派发' },
      { id: 'done', name: '已完成' },
      { id: 'cancelled', name: '已中止' },
    ];
  }
  return [];
}
