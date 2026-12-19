import type {
  ConnectionSnapshot,
  MobileSpacePeer,
  MobileSyncSpaceInfo,
  MobileTaskDetail,
  PairedHostRecord,
  TaskRemoteMeta,
  TaskStatusOption,
} from '../types';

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
  const n = Number(priority);
  if (!Number.isFinite(n) || n < 1) return '无';
  if (n >= 4) return '高';
  if (n >= 2) return '中';
  return '低';
}

export type PriorityToneKey = 'err' | 'warn' | 'accent' | 'muted';

export function priorityToneKey(priority?: number): PriorityToneKey {
  const n = Number(priority);
  if (!Number.isFinite(n) || n < 1) return 'muted';
  if (n >= 4) return 'err';
  if (n >= 2) return 'warn';
  return 'accent';
}

export interface HostConnectStatus {
  syncOnline: boolean;
  connectEnabled: boolean | undefined;
  connectReachable: boolean;
  syncOnlyOnline: boolean;
  shouldBlockSwitch: boolean;
}

export function resolveHostConnectStatus(params: {
  host: Pick<PairedHostRecord, 'hostId' | 'online' | 'connectEnabled'>;
  peer?: Pick<MobileSpacePeer, 'online' | 'connectEnabled'> | null;
  isActive: boolean;
  connState: ConnectionSnapshot['state'];
}): HostConnectStatus {
  const { host, peer, isActive, connState } = params;
  const activeConnected = connState === 'connected';
  const syncOnline = isActive
    ? activeConnected
    : typeof peer?.online === 'boolean'
      ? peer.online
      : Boolean(host.online);
  const rawConnectEnabled =
    typeof peer?.connectEnabled === 'boolean' ? peer.connectEnabled : host.connectEnabled;
  const connectEnabled = isActive && activeConnected ? true : rawConnectEnabled;
  const connectReachable = isActive ? activeConnected : syncOnline && connectEnabled !== false;
  const syncOnlyOnline = !isActive && syncOnline && connectEnabled === false;
  const shouldBlockSwitch = !isActive && connectEnabled === false && activeConnected;
  return {
    syncOnline,
    connectEnabled,
    connectReachable,
    syncOnlyOnline,
    shouldBlockSwitch,
  };
}

export function enrichHostsConnectEnabled(
  hosts: PairedHostRecord[],
  syncSpace?: MobileSyncSpaceInfo | null,
  activeHostId?: string,
): PairedHostRecord[] {
  if (!syncSpace || !Array.isArray(syncSpace.peers) || syncSpace.peers.length === 0) {
    return hosts;
  }
  const peerById = new Map<string, MobileSpacePeer>();
  const peerByPub = new Map<string, MobileSpacePeer>();
  for (const p of syncSpace.peers) {
    if (!p?.hostId) continue;
    peerById.set(p.hostId, p);
    if (p.hostPubKey) peerByPub.set(p.hostPubKey.trim(), p);
  }
  return hosts.map(h => {
    const matched =
      peerById.get(h.hostId) ||
      (h.hostPubKey ? peerByPub.get(h.hostPubKey.trim()) : undefined);
    if (!matched) {
      if (activeHostId && h.hostId === activeHostId && h.connectEnabled === false) {
        const { connectEnabled: _drop, ...rest } = h;
        return rest;
      }
      return h;
    }
    if (typeof matched.connectEnabled === 'boolean') {
      return h.connectEnabled === matched.connectEnabled
        ? h
        : { ...h, connectEnabled: matched.connectEnabled };
    }
    if (h.connectEnabled !== undefined) {
      const { connectEnabled: _drop, ...rest } = h;
      return rest;
    }
    return h;
  });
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
