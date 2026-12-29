import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  ActivityIndicator,
  Alert,
  FlatList,
  Pressable,
  RefreshControl,
  StyleSheet,
  Text,
  TextInput,
  View,
} from 'react-native';
import * as Haptics from 'expo-haptics';
import { Ionicons } from '@expo/vector-icons';
import { ElapsedText } from '../components/ElapsedText';
import { GlassButton, GlassSurface, GlassSwitch } from '../components/LiquidGlass';
import { resolvePeerHostName } from '../utils/dispatchHelpers';
import { RADIUS, type ThemePalette } from '../theme';
import type {
  BatchSplitStartResult,
  MobileSyncSpaceInfo,
  MobileTaskSummary,
  SplitJobStatus,
  SplitJobSummary,
} from '../types';

type SplitTab = 'queue' | 'unsplit' | 'done';

interface SplitWorkbenchScreenProps {
  active?: boolean;
  theme: ThemePalette;
  tasks: MobileTaskSummary[];
  splitJobs: SplitJobSummary[];
  activeHostId?: string;
  syncSpace?: MobileSyncSpaceInfo | null;
  memberAliases?: Record<string, string> | null;
  online: boolean;
  refreshing: boolean;
  hasRepos: boolean;
  openingTaskId?: string | null;
  onRefresh: () => void;
  onOpenTaskSplit: (taskId: string) => void;
  onBatchStart: (
    taskIds: string[],
    opts: { inspectCode: boolean },
  ) => Promise<BatchSplitStartResult>;
  onMergeStart?: (
    primaryTaskId: string,
    mergedTaskIds: string[],
    opts: { inspectCode: boolean },
  ) => Promise<void>;
  onCancelJob: (taskId: string) => Promise<void>;
  onRetryJob: (taskId: string) => Promise<void>;
  onDismissJob: (taskId: string) => Promise<void>;
  onClearFinished: () => Promise<void>;
}

function isRunningStatus(st?: SplitJobStatus): boolean {
  return st === 'queued' || st === 'preparing' || st === 'analyzing' || st === 'applying';
}

interface SplitRowEntry {
  id: string;
  task?: MobileTaskSummary;
  job?: SplitJobSummary;
}

const splitRowKeyExtractor = (item: SplitRowEntry) => item.id;

function renderSplitStatusPill(
  theme: ThemePalette,
  job?: SplitJobSummary,
  task?: MobileTaskSummary,
  active = true,
) {
  if (job) {
    if (job.status === 'queued') {
      return (
        <View style={[styles.badge, { backgroundColor: theme.sub }]}>
          <Text style={{ color: theme.text2, fontSize: 11, fontWeight: '600' }}>排队中</Text>
        </View>
      );
    }
    if (job.status === 'preparing' || job.status === 'analyzing' || job.status === 'applying') {
      return (
        <View style={[styles.badge, { backgroundColor: theme.accentSoft }]}>
          <ElapsedText
            active={active}
            startedAt={job.startedAt || job.createdAt}
            prefix={`${job.stage || '拆解中'} · `}
            style={{ color: theme.accent, fontSize: 11, fontWeight: '700' }}
            numberOfLines={1}
          />
        </View>
      );
    }
    if (job.status === 'ready') {
      if (job.error) {
        return (
          <View style={[styles.badge, { backgroundColor: theme.errSoft }]}>
            <Text style={{ color: theme.err, fontSize: 11, fontWeight: '700' }} numberOfLines={1}>
              {job.stage || '建单失败'}
            </Text>
          </View>
        );
      }
      if (job.draftHeld) {
        const cnt = Number(job.blockingClarificationCount || job.clarificationCount || 0);
        if (cnt === 0) {
          return (
            <View style={[styles.badge, { backgroundColor: theme.okSoft }]}>
              <Text style={{ color: theme.ok, fontSize: 11, fontWeight: '700' }}>
                ✓ 预审清晰
              </Text>
            </View>
          );
        }
        return (
          <View style={[styles.badge, { backgroundColor: theme.warnSoft }]}>
            <Text style={{ color: theme.warn, fontSize: 11, fontWeight: '700' }}>
              待澄清 · {cnt} 项
            </Text>
          </View>
        );
      }
      const clarCnt = Number(job.clarificationCount || 0);
      if (Number(job.itemCount || 0) === 0 && clarCnt === 0) return null;
      return (
        <View style={[styles.badge, { backgroundColor: theme.okSoft }]}>
          <Text style={{ color: theme.ok, fontSize: 11, fontWeight: '700' }}>
            待审 · {job.itemCount || 0} 条{clarCnt > 0 ? ` · ${clarCnt} 待澄清` : ''}
          </Text>
        </View>
      );
    }
    if (job.status === 'failed') {
      return (
        <View style={[styles.badge, { backgroundColor: theme.errSoft }]}>
          <Text style={{ color: theme.err, fontSize: 11, fontWeight: '700' }}>拆单失败</Text>
        </View>
      );
    }
    if (job.status === 'done') {
      return (
        <View style={[styles.badge, { backgroundColor: theme.okSoft }]}>
          <Text style={{ color: theme.ok, fontSize: 11, fontWeight: '600' }}>
            {job.stage || '已完成'}
          </Text>
        </View>
      );
    }
    if (job.status === 'cancelled') {
      return (
        <View style={[styles.badge, { backgroundColor: theme.sub }]}>
          <Text style={{ color: theme.text3, fontSize: 11 }}>已取消</Text>
        </View>
      );
    }
  }
  if (task?.splitCount && task.splitCount > 0) {
    return (
      <View style={[styles.badge, { backgroundColor: theme.okSoft }]}>
        <Text style={{ color: theme.ok, fontSize: 11, fontWeight: '600' }}>
          已拆 {task.splitCount} 条
        </Text>
      </View>
    );
  }
  if (task?.splitReviewed) {
    return (
      <View style={[styles.badge, { backgroundColor: theme.sub }]}>
        <Text style={{ color: theme.text3, fontSize: 11 }}>已标不拆</Text>
      </View>
    );
  }
  return null;
}

interface SplitWorkbenchRowItemProps {
  active?: boolean;
  item: SplitRowEntry;
  tab: SplitTab;
  theme: ThemePalette;
  checked: boolean;
  isOpening: boolean;
  anyOpening: boolean;
  isBusyAction: boolean;
  online: boolean;
  mergedParent?: SplitJobSummary;
  activeHostId?: string;
  syncSpace?: MobileSyncSpaceInfo | null;
  memberAliases?: Record<string, string> | null;
  onToggleSelect: (id: string) => void;
  onOpenTaskSplit: (taskId: string) => void;
  onCancelRowJob: (id: string) => void;
  onRetryRowJob: (id: string) => void;
  onDismissRowJob: (id: string) => void;
}

const SplitWorkbenchRowItem = React.memo(function SplitWorkbenchRowItem({
  active = true,
  item,
  tab,
  theme,
  checked,
  isOpening,
  anyOpening,
  isBusyAction,
  online,
  mergedParent,
  activeHostId,
  syncSpace,
  memberAliases,
  onToggleSelect,
  onOpenTaskSplit,
  onCancelRowJob,
  onRetryRowJob,
  onDismissRowJob,
}: SplitWorkbenchRowItemProps) {
  const { id, task, job } = item;
  const busy = isRunningStatus(job?.status);
  const mergedChildCnt = Array.isArray(job?.mergedTasks) ? job!.mergedTasks!.length : 0;
  const title = task?.title || job?.taskTitle || id;
  const meta = [task?.sourceLabel || job?.sourceLabel, job?.sourceProject || task?.repoName]
    .filter(Boolean)
    .join(' · ');
  const jobOwnerHostId = String(job?.ownerHostId || '').trim();
  const localHostId = String(activeHostId || '').trim();
  const peerHostLabel =
    busy &&
    jobOwnerHostId &&
    (!localHostId || jobOwnerHostId.toLowerCase() !== localHostId.toLowerCase())
      ? resolvePeerHostName(
          jobOwnerHostId,
          syncSpace?.peers,
          undefined,
          memberAliases || syncSpace?.memberAliases,
        )
      : '';

  return (
    <GlassSurface theme={theme} blur={false} radius={RADIUS.lg} style={{ marginBottom: 8 }}>
      <View style={styles.cardRow}>
        {tab === 'unsplit' && (
          <Pressable
            disabled={busy || Boolean(mergedParent)}
            accessibilityRole="checkbox"
            accessibilityLabel={`选择 ${title}`}
            accessibilityState={{ checked }}
            onPress={() => onToggleSelect(id)}
            style={({ pressed }) => [
              styles.chkTouchZone,
              { opacity: busy || mergedParent ? 0.3 : pressed ? 0.65 : 1 },
            ]}
          >
            <Ionicons
              name={checked ? 'checkbox' : 'square-outline'}
              size={21}
              color={checked ? theme.accent : theme.text3}
            />
          </Pressable>
        )}

        <Pressable
          disabled={!online || anyOpening}
          onPress={() => onOpenTaskSplit(mergedParent ? mergedParent.taskId : id)}
          style={({ pressed }) => [
            styles.cardBodyTouch,
            tab === 'unsplit' && { paddingLeft: 2 },
            (!online || (anyOpening && !isOpening)) && { opacity: 0.6 },
            pressed && { opacity: 0.82 },
          ]}
        >
          <View style={{ flex: 1, minWidth: 0, gap: 4 }}>
            <Text style={[styles.cardTitle, { color: theme.text1 }]} numberOfLines={2}>
              {title}
            </Text>
            {meta ? (
              <Text style={{ color: theme.text3, fontSize: 11.5 }} numberOfLines={1}>
                {meta}
              </Text>
            ) : null}
            {job?.error ? (
              <Text style={{ color: theme.err, fontSize: 11.5, lineHeight: 16 }} numberOfLines={2}>
                {job.error}
              </Text>
            ) : null}

            <View style={styles.cardFoot}>
              <View style={{ flexDirection: 'row', alignItems: 'center', gap: 5, flexWrap: 'wrap', flex: 1 }}>
                {renderSplitStatusPill(theme, job, task, active)}
                {peerHostLabel ? (
                  <View
                    style={[
                      styles.badge,
                      {
                        backgroundColor: theme.sub,
                        borderWidth: StyleSheet.hairlineWidth,
                        borderColor: theme.border,
                        flexDirection: 'row',
                        alignItems: 'center',
                        gap: 3,
                      },
                    ]}
                  >
                    <Ionicons name="desktop-outline" size={11} color={theme.text2} />
                    <Text style={{ color: theme.text2, fontSize: 11, fontWeight: '600' }} numberOfLines={1}>
                      {peerHostLabel}
                    </Text>
                  </View>
                ) : null}
                {mergedChildCnt > 0 && (
                  <View style={[styles.badge, { backgroundColor: theme.accentSoft }]}>
                    <Text style={{ color: theme.accent, fontSize: 11, fontWeight: '600' }}>
                      合并 {mergedChildCnt + 1} 条
                    </Text>
                  </View>
                )}
                {mergedParent && (
                  <View style={[styles.badge, { backgroundColor: theme.accentSoft }]}>
                    <Text style={{ color: theme.accent, fontSize: 11, fontWeight: '600' }} numberOfLines={1}>
                      已合并入主单
                    </Text>
                  </View>
                )}
              </View>
              <View style={styles.cardActs}>
                {busy && job?.status !== 'applying' && (
                  <Pressable
                    hitSlop={6}
                    disabled={!online || isBusyAction}
                    onPress={() => onCancelRowJob(id)}
                    style={[
                      styles.miniBtn,
                      {
                        borderColor: theme.border,
                        backgroundColor: theme.sub,
                        opacity: !online || isBusyAction ? 0.45 : 1,
                      },
                    ]}
                  >
                    <Text style={{ color: theme.text2, fontSize: 11.5, fontWeight: '600' }}>停止</Text>
                  </Pressable>
                )}
                {job && (job.status === 'failed' || job.status === 'cancelled') && (
                  <Pressable
                    hitSlop={6}
                    disabled={!online || isBusyAction}
                    onPress={() => onRetryRowJob(id)}
                    style={[
                      styles.miniBtn,
                      {
                        borderColor: theme.accentBorder,
                        backgroundColor: theme.accentSoft,
                        opacity: !online || isBusyAction ? 0.45 : 1,
                      },
                    ]}
                  >
                    <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '600' }}>重试</Text>
                  </Pressable>
                )}
                {tab === 'queue' && job && !busy && (
                  <Pressable
                    hitSlop={6}
                    disabled={!online || isBusyAction}
                    onPress={() => onDismissRowJob(id)}
                    style={[
                      styles.miniBtn,
                      {
                        borderColor: theme.border,
                        backgroundColor: theme.sub,
                        opacity: !online || isBusyAction ? 0.45 : 1,
                      },
                    ]}
                  >
                    <Text style={{ color: theme.text3, fontSize: 11.5 }}>移除</Text>
                  </Pressable>
                )}
              </View>
            </View>
          </View>

          {isOpening ? (
            <ActivityIndicator size="small" color={theme.accent} style={{ alignSelf: 'center', marginLeft: 4 }} />
          ) : (
            <Ionicons name="chevron-forward" size={16} color={theme.text3} style={{ alignSelf: 'center', marginLeft: 4 }} />
          )}
        </Pressable>
      </View>
    </GlassSurface>
  );
});

export const SplitWorkbenchScreen = React.memo(function SplitWorkbenchScreen({
  active = true,
  theme,
  tasks,
  splitJobs,
  activeHostId,
  syncSpace,
  memberAliases,
  online,
  refreshing,
  hasRepos,
  openingTaskId = null,
  onRefresh,
  onOpenTaskSplit,
  onBatchStart,
  onMergeStart,
  onCancelJob,
  onRetryJob,
  onDismissJob,
  onClearFinished,
}: SplitWorkbenchScreenProps) {
  const [tab, setTab] = useState<SplitTab>(splitJobs.length > 0 ? 'queue' : 'unsplit');
  const [query, setQuery] = useState('');
  const [selectedIds, setSelectedIds] = useState<string[]>([]);
  const [batchInspectCode, setBatchInspectCode] = useState(hasRepos);
  const userToggledInspectRef = useRef(false);
  const mountedRef = useRef(true);
  const [launchingBatch, setLaunchingBatch] = useState(false);
  const launchingBatchRef = useRef(false);
  const [busyJobIds, setBusyJobIds] = useState<Record<string, boolean>>({});
  const [clearingFinished, setClearingFinished] = useState(false);
  const clearingFinishedRef = useRef(false);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  useEffect(() => {
    if (hasRepos && !userToggledInspectRef.current) {
      setBatchInspectCode(true);
    }
  }, [hasRepos]);

  const jobByTaskId = useMemo(() => {
    const m = new Map<string, SplitJobSummary>();
    for (const j of splitJobs) m.set(j.taskId, j);
    return m;
  }, [splitJobs]);

  const mergedIntoJobByTaskId = useMemo(() => {
    const m = new Map<string, SplitJobSummary>();
    for (const j of splitJobs) {
      if (j.status === 'cancelled' || j.status === 'failed') continue;
      for (const mt of j.mergedTasks || []) {
        if (mt?.id && mt.id !== j.taskId) m.set(mt.id, j);
      }
    }
    return m;
  }, [splitJobs]);

  const taskById = useMemo(() => {
    const m = new Map<string, MobileTaskSummary>();
    for (const t of tasks) m.set(t.id, t);
    return m;
  }, [tasks]);

  const { unsplitTasks, doneTasks } = useMemo(() => {
    const unsplit: MobileTaskSummary[] = [];
    const done: MobileTaskSummary[] = [];
    for (const t of tasks) {
      if (String(t.status) === 'archived') continue;
      if ((t.splitCount && t.splitCount > 0) || t.splitReviewed) {
        done.push(t);
      } else if (
        !t.isSplitChild &&
        t.status !== 'done' &&
        t.status !== 'failed' &&
        t.status !== 'cancelled' &&
        t.status !== 'shelved'
      ) {
        unsplit.push(t);
      }
    }
    return { unsplitTasks: unsplit, doneTasks: done };
  }, [tasks]);

  const activeCnt = useMemo(() => splitJobs.filter(j => isRunningStatus(j.status)).length, [splitJobs]);
  const readyCnt = useMemo(
    () =>
      splitJobs.filter(
        j => j.status === 'ready' && (Number(j.itemCount || 0) > 0 || Boolean(j.draftHeld) || Boolean(j.error)),
      ).length,
    [splitJobs],
  );
  const finishedCnt = useMemo(
    () =>
      splitJobs.filter(j => j.status === 'done' || j.status === 'failed' || j.status === 'cancelled')
        .length,
    [splitJobs],
  );

  const q = query.trim().toLowerCase();

  const rows = useMemo<SplitRowEntry[]>(() => {
    if (tab === 'queue') {
      return splitJobs
        .filter(j => {
          if (!q) return true;
          const tk = taskById.get(j.taskId);
          return `${j.taskTitle} ${tk?.title || ''} ${j.sourceLabel || ''} ${j.stage || ''}`
            .toLowerCase()
            .includes(q);
        })
        .map(j => ({ id: j.taskId, task: taskById.get(j.taskId), job: j }));
    }
    const base = tab === 'done' ? doneTasks : unsplitTasks;
    return base
      .filter(t => {
        if (!q) return true;
        return `${t.title} ${t.sourceLabel || ''} ${t.repoName || ''}`.toLowerCase().includes(q);
      })
      .map(t => ({ id: t.id, task: t, job: jobByTaskId.get(t.id) }));
  }, [tab, splitJobs, doneTasks, unsplitTasks, q, taskById, jobByTaskId]);

  const validSelectableIds = useMemo(() => {
    const set = new Set<string>();
    for (const t of unsplitTasks) {
      const j = jobByTaskId.get(t.id);
      if ((!j || !isRunningStatus(j.status)) && !mergedIntoJobByTaskId.has(t.id)) set.add(t.id);
    }
    return set;
  }, [unsplitTasks, jobByTaskId, mergedIntoJobByTaskId]);

  useEffect(() => {
    setSelectedIds(prev => {
      const next = prev.filter(id => validSelectableIds.has(id));
      return next.length === prev.length ? prev : next;
    });
  }, [validSelectableIds]);

  const selectedSet = useMemo(() => new Set(selectedIds), [selectedIds]);
  const selectableUnsplitIds = useMemo(
    () =>
      tab === 'unsplit'
        ? rows
            .filter(r => (!r.job || !isRunningStatus(r.job.status)) && !mergedIntoJobByTaskId.has(r.id))
            .map(r => r.id)
        : [],
    [tab, rows, mergedIntoJobByTaskId],
  );
  const visibleSelectedIds = useMemo(
    () => selectableUnsplitIds.filter(id => selectedSet.has(id)),
    [selectableUnsplitIds, selectedSet],
  );
  const hiddenSelectedCount = Math.max(0, selectedIds.length - visibleSelectedIds.length);
  const allSelected =
    selectableUnsplitIds.length > 0 && visibleSelectedIds.length === selectableUnsplitIds.length;

  const busyJobIdsRef = useRef<Record<string, boolean>>({});

  const runJobAction = useCallback(async (taskId: string, label: string, fn: () => Promise<void>) => {
    if (!online || busyJobIdsRef.current[taskId]) return;
    busyJobIdsRef.current = { ...busyJobIdsRef.current, [taskId]: true };
    if (typeof mountedRef === 'undefined' || mountedRef.current) {
      setBusyJobIds(prev => ({ ...prev, [taskId]: true }));
    }
    try {
      await fn();
    } catch (e) {
      if (typeof mountedRef === 'undefined' || mountedRef.current) {
        Alert.alert(`${label}失败`, e instanceof Error ? e.message : String(e));
      }
    } finally {
      const nextRef = { ...busyJobIdsRef.current };
      delete nextRef[taskId];
      busyJobIdsRef.current = nextRef;
      if (typeof mountedRef === 'undefined' || mountedRef.current) {
        setBusyJobIds(prev => {
          if (!prev[taskId]) return prev;
          const next = { ...prev };
          delete next[taskId];
          return next;
        });
      }
    }
  }, [online]);

  const handleCancelRowJob = useCallback(
    (id: string) => {
      void runJobAction(id, '停止拆单', () => onCancelJob(id));
    },
    [runJobAction, onCancelJob],
  );

  const handleRetryRowJob = useCallback(
    (id: string) => {
      void runJobAction(id, '重试拆单', () => onRetryJob(id));
    },
    [runJobAction, onRetryJob],
  );

  const handleDismissRowJob = useCallback(
    (id: string) => {
      void runJobAction(id, '移除记录', () => onDismissJob(id));
    },
    [runJobAction, onDismissJob],
  );

  const handleClearFinished = async () => {
    if (!online || clearingFinishedRef.current) return;
    clearingFinishedRef.current = true;
    if (typeof mountedRef === 'undefined' || mountedRef.current) {
      setClearingFinished(true);
    }
    try {
      await onClearFinished();
    } catch (e) {
      if (typeof mountedRef === 'undefined' || mountedRef.current) {
        Alert.alert('清理失败', e instanceof Error ? e.message : String(e));
      }
    } finally {
      clearingFinishedRef.current = false;
      if (typeof mountedRef === 'undefined' || mountedRef.current) {
        setClearingFinished(false);
      }
    }
  };

  const toggleSelect = useCallback((id: string) => {
    Haptics.selectionAsync().catch(() => {});
    setSelectedIds(prev => (prev.includes(id) ? prev.filter(x => x !== id) : [...prev, id]));
  }, []);

  const toggleSelectAll = () => {
    Haptics.selectionAsync().catch(() => {});
    const visibleSet = new Set(selectableUnsplitIds);
    if (allSelected) {
      setSelectedIds(prev => prev.filter(id => !visibleSet.has(id)));
    } else {
      setSelectedIds(prev => {
        const next = new Set(prev);
        for (const id of selectableUnsplitIds) next.add(id);
        return Array.from(next);
      });
    }
  };

  const handleBatchLaunch = async () => {
    if (!visibleSelectedIds.length || !online || launchingBatchRef.current) return;
    launchingBatchRef.current = true;
    if (typeof mountedRef === 'undefined' || mountedRef.current) {
      setLaunchingBatch(true);
    }
    try {
      const res = await onBatchStart(visibleSelectedIds, {
        inspectCode: Boolean(batchInspectCode && hasRepos),
      });
      if (typeof mountedRef !== 'undefined' && !mountedRef.current) return;
      setSelectedIds([]);
      setTab('queue');
      const startedCnt = res?.started?.length || 0;
      const skippedCnt = res?.skipped?.length || 0;
      const errCnt = res?.errors ? Object.keys(res.errors).length : 0;
      Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
      const parts: string[] = [];
      if (startedCnt > 0) parts.push(`已并行启动 ${startedCnt} 条 AI 拆单`);
      if (skippedCnt > 0) parts.push(`跳过 ${skippedCnt} 条进行中`);
      if (errCnt > 0) parts.push(`${errCnt} 条启动失败`);
      if (parts.length > 0) {
        Alert.alert('批量拆单已启动', parts.join('，'));
      }
    } catch (e) {
      if (typeof mountedRef === 'undefined' || mountedRef.current) {
        Alert.alert('批量拆单启动失败', e instanceof Error ? e.message : String(e));
      }
    } finally {
      launchingBatchRef.current = false;
      if (typeof mountedRef === 'undefined' || mountedRef.current) {
        setLaunchingBatch(false);
      }
    }
  };

  const handleMergeLaunch = async () => {
    if (visibleSelectedIds.length < 2 || !online || !onMergeStart || launchingBatchRef.current) return;
    launchingBatchRef.current = true;
    if (typeof mountedRef === 'undefined' || mountedRef.current) {
      setLaunchingBatch(true);
    }
    try {
      const byId = new Map(tasks.map(t => [t.id, t]));
      const primaryId = visibleSelectedIds.find(id => byId.get(id)?.source === 'yunxiao') || visibleSelectedIds[0];
      const secondaryIds = visibleSelectedIds.filter(id => id !== primaryId);
      await onMergeStart(primaryId, secondaryIds, {
        inspectCode: Boolean(batchInspectCode && hasRepos),
      });
      if (typeof mountedRef !== 'undefined' && !mountedRef.current) return;
      setSelectedIds([]);
      setTab('queue');
      Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
      Alert.alert('合并拆单已启动', `已将 ${visibleSelectedIds.length} 条关联需求合并为 1 个拆单任务，完成后可在「进度」中审阅。`);
    } catch (e) {
      if (typeof mountedRef === 'undefined' || mountedRef.current) {
        Alert.alert('合并拆单启动失败', e instanceof Error ? e.message : String(e));
      }
    } finally {
      launchingBatchRef.current = false;
      if (typeof mountedRef === 'undefined' || mountedRef.current) {
        setLaunchingBatch(false);
      }
    }
  };

  const renderSplitRow = useCallback(
    ({ item }: { item: SplitRowEntry }) => (
      <SplitWorkbenchRowItem
        active={active}
        item={item}
        tab={tab}
        theme={theme}
        checked={selectedSet.has(item.id)}
        isOpening={openingTaskId === item.id}
        anyOpening={Boolean(openingTaskId)}
        isBusyAction={Boolean(busyJobIds[item.id])}
        online={online}
        mergedParent={mergedIntoJobByTaskId.get(item.id)}
        activeHostId={activeHostId}
        syncSpace={syncSpace}
        memberAliases={memberAliases}
        onToggleSelect={toggleSelect}
        onOpenTaskSplit={onOpenTaskSplit}
        onCancelRowJob={handleCancelRowJob}
        onRetryRowJob={handleRetryRowJob}
        onDismissRowJob={handleDismissRowJob}
      />
    ),
    [
      active,
      tab,
      theme,
      selectedSet,
      openingTaskId,
      busyJobIds,
      online,
      mergedIntoJobByTaskId,
      activeHostId,
      syncSpace,
      memberAliases,
      toggleSelect,
      onOpenTaskSplit,
      handleCancelRowJob,
      handleRetryRowJob,
      handleDismissRowJob,
    ],
  );

  return (
    <View style={styles.root}>
      {/* Header */}
      <View style={styles.header}>
        <Text style={[styles.title, { color: theme.text1 }]}>AI 拆单</Text>
        <View style={styles.headRight}>
          {activeCnt > 0 && (
            <View style={[styles.statPill, { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder }]}>
              <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '700' }}>
                拆解中 {activeCnt}
              </Text>
            </View>
          )}
          {readyCnt > 0 && (
            <View style={[styles.statPill, { backgroundColor: theme.okSoft, borderColor: theme.okBorder }]}>
              <Text style={{ color: theme.ok, fontSize: 11.5, fontWeight: '700' }}>
                待审 {readyCnt}
              </Text>
            </View>
          )}
        </View>
      </View>

      {/* Tabs + Search */}
      <View style={styles.controlsWrap}>
        <View style={[styles.segTrack, { backgroundColor: theme.sub, borderColor: theme.border }]}>
          {(
            [
              ['queue', `进度 (${splitJobs.length})`],
              ['unsplit', `未拆 (${unsplitTasks.length})`],
              ['done', `已拆 (${doneTasks.length})`],
            ] as Array<[SplitTab, string]>
          ).map(([k, lbl]) => {
            const active = tab === k;
            return (
              <Pressable
                key={k}
                onPress={() => {
                  Haptics.selectionAsync().catch(() => {});
                  setTab(k);
                }}
                style={[
                  styles.segPill,
                  active && { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder },
                ]}
              >
                <Text
                  style={{
                    color: active ? theme.accent : theme.text3,
                    fontSize: 12,
                    fontWeight: active ? '700' : '600',
                  }}
                >
                  {lbl}
                </Text>
              </Pressable>
            );
          })}
        </View>

        <GlassSurface theme={theme} radius={RADIUS.md}>
          <View style={styles.searchRow}>
            <Ionicons name="search-outline" size={15} color={theme.text3} />
            <TextInput
              style={[styles.searchInput, { color: theme.text1 }]}
              value={query}
              onChangeText={setQuery}
              placeholder="搜索需求、项目…"
              placeholderTextColor={theme.text3}
            />
            {query ? (
              <Pressable onPress={() => setQuery('')} hitSlop={8}>
                <Ionicons name="close-circle" size={15} color={theme.text3} />
              </Pressable>
            ) : null}
          </View>
        </GlassSurface>

        {tab === 'unsplit' && (
          <View style={[styles.subBar, styles.subBarUnsplit]}>
            <Pressable
              onPress={toggleSelectAll}
              style={({ pressed }) => [styles.selectAllBtn, pressed && { opacity: 0.7 }]}
              hitSlop={8}
              accessibilityRole="checkbox"
              accessibilityState={{ checked: allSelected }}
            >
              <View style={styles.selectAllChkBox}>
                <Ionicons
                  name={allSelected ? 'checkbox' : 'square-outline'}
                  size={21}
                  color={allSelected ? theme.accent : theme.text3}
                />
              </View>
              <Text style={{ color: theme.text2, fontSize: 12.5, fontWeight: '600' }}>
                全选 ({selectableUnsplitIds.length})
              </Text>
            </Pressable>
            {selectedIds.length > 0 && (
              <Pressable onPress={() => setSelectedIds([])} hitSlop={8}>
                <Text style={{ color: theme.text3, fontSize: 12 }}>清空选择</Text>
              </Pressable>
            )}
          </View>
        )}

        {tab === 'queue' && finishedCnt > 0 && (
          <View style={styles.subBar}>
            <Text style={{ color: theme.text3, fontSize: 12 }}>
              已完成 {finishedCnt} 条
            </Text>
            <Pressable
              disabled={!online || clearingFinished}
              onPress={() => void handleClearFinished()}
              style={{ opacity: !online || clearingFinished ? 0.45 : 1 }}
              hitSlop={8}
            >
              <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '600' }}>
                {clearingFinished ? '清理中…' : '清理已完成'}
              </Text>
            </Pressable>
          </View>
        )}
      </View>

      {/* Offline indicator */}
      {!online && (
        <View style={{ paddingHorizontal: 16, marginBottom: 8 }}>
          <View style={[styles.badge, { maxWidth: '100%', backgroundColor: theme.warnSoft, paddingVertical: 6, paddingHorizontal: 12, borderRadius: RADIUS.md }]}>
            <Text style={{ color: theme.warn, fontSize: 12, fontWeight: '600' }}>
              当前离线，等待重连桌面端后可打开或发起拆单
            </Text>
          </View>
        </View>
      )}

      {/* Batch Action Bar */}
      {tab === 'unsplit' && (visibleSelectedIds.length > 0 || hiddenSelectedCount > 0) && (
        <View style={{ paddingHorizontal: 16, marginBottom: 10 }}>
          <GlassSurface theme={theme} strong radius={RADIUS.lg}>
            <View style={styles.batchBar}>
              <View style={styles.batchRow}>
                <Text style={{ color: theme.text1, fontSize: 13, fontWeight: '700' }}>
                  已选 {visibleSelectedIds.length} 条{hiddenSelectedCount > 0 ? `（另有 ${hiddenSelectedCount} 条已隐藏）` : '需求'}
                </Text>
                {hasRepos && (
                  <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                    <Text style={{ color: theme.text2, fontSize: 12 }}>AI 自动查代码</Text>
                    <GlassSwitch
                      theme={theme}
                      value={batchInspectCode}
                      onValueChange={v => {
                        userToggledInspectRef.current = true;
                        setBatchInspectCode(v);
                      }}
                    />
                  </View>
                )}
              </View>
              {visibleSelectedIds.length > 0 && (
                <View style={{ flexDirection: 'row', gap: 8 }}>
                  {visibleSelectedIds.length >= 2 && onMergeStart && (
                    <View style={{ flex: 1 }}>
                      <GlassButton
                        theme={theme}
                        variant="glass"
                        size="md"
                        icon="git-merge-outline"
                        disabled={!online || launchingBatch}
                        label={launchingBatch ? '启动中…' : `合并拆单 (${visibleSelectedIds.length})`}
                        onPress={() => void handleMergeLaunch()}
                      />
                    </View>
                  )}
                  <View style={{ flex: 1 }}>
                    <GlassButton
                      theme={theme}
                      variant="primary"
                      size="md"
                      icon="sparkles"
                      disabled={!online || launchingBatch}
                      label={launchingBatch ? '正在启动…' : visibleSelectedIds.length >= 2 ? `分别拆 (${visibleSelectedIds.length})` : `批量 AI 拆单 (${visibleSelectedIds.length})`}
                      onPress={() => void handleBatchLaunch()}
                    />
                  </View>
                </View>
              )}
            </View>
          </GlassSurface>
        </View>
      )}

      {/* List */}
      <FlatList
        data={rows}
        keyExtractor={splitRowKeyExtractor}
        contentContainerStyle={styles.listContent}
        keyboardShouldPersistTaps="handled"
        keyboardDismissMode="on-drag"
        windowSize={7}
        maxToRenderPerBatch={10}
        initialNumToRender={10}
        updateCellsBatchingPeriod={40}
        refreshControl={
          <RefreshControl
            refreshing={refreshing}
            onRefresh={onRefresh}
            tintColor={theme.accent}
            colors={[theme.accent]}
            progressBackgroundColor={theme.glassBgStrong}
          />
        }
        ListEmptyComponent={
          <GlassSurface theme={theme} blur={false} radius={RADIUS.lg} style={styles.emptyCard}>
            <View style={styles.emptyInner}>
              <View style={[styles.emptyIcon, { backgroundColor: theme.sub }]}>
                <Ionicons name="sparkles-outline" size={24} color={theme.text3} />
              </View>
              <Text style={{ color: theme.text2, fontSize: 14, fontWeight: '600' }}>
                {tab === 'queue'
                  ? '暂无进行中或待审的拆单任务'
                  : tab === 'done'
                    ? '暂无已拆或已标不拆的需求'
                    : '暂无未拆分需求'}
              </Text>
            </View>
          </GlassSurface>
        }
        renderItem={renderSplitRow}
      />
    </View>
  );
});

const styles = StyleSheet.create({
  root: { flex: 1 },
  header: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    paddingHorizontal: 16,
    paddingTop: 12,
    paddingBottom: 10,
    minHeight: 54,
  },
  title: { fontSize: 22, fontWeight: '700', letterSpacing: -0.4 },
  headRight: { flexDirection: 'row', alignItems: 'center', gap: 6 },
  statPill: {
    paddingHorizontal: 9,
    paddingVertical: 3,
    borderRadius: 999,
  },
  controlsWrap: {
    paddingHorizontal: 16,
    gap: 8,
    marginBottom: 8,
  },
  segTrack: {
    flexDirection: 'row',
    padding: 3,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    gap: 3,
  },
  segPill: {
    flex: 1,
    alignItems: 'center',
    justifyContent: 'center',
    paddingVertical: 6,
    borderRadius: RADIUS.sm,
    borderWidth: StyleSheet.hairlineWidth,
    borderColor: 'transparent',
  },
  searchRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingHorizontal: 12,
    height: 38,
  },
  searchInput: { flex: 1, fontSize: 13.5, paddingVertical: 0 },
  subBar: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    paddingHorizontal: 2,
  },
  subBarUnsplit: {
    paddingHorizontal: 0,
    paddingLeft: StyleSheet.hairlineWidth,
    paddingRight: 4,
  },
  selectAllBtn: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 2,
    minHeight: 32,
  },
  selectAllChkBox: {
    width: 44,
    alignItems: 'center',
    justifyContent: 'center',
  },
  batchBar: { padding: 12, gap: 10 },
  batchRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 8,
  },
  listContent: {
    paddingHorizontal: 16,
    paddingBottom: 136,
  },
  cardRow: {
    flexDirection: 'row',
    alignItems: 'stretch',
  },
  chkTouchZone: {
    width: 44,
    alignItems: 'center',
    justifyContent: 'center',
  },
  cardBodyTouch: {
    flex: 1,
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingVertical: 12,
    paddingHorizontal: 12,
    minWidth: 0,
  },
  cardTitle: { fontSize: 14, fontWeight: '600', lineHeight: 20 },
  cardFoot: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 6,
    marginTop: 2,
  },
  cardActs: { flexDirection: 'row', alignItems: 'center', gap: 6 },
  badge: {
    paddingHorizontal: 8,
    paddingVertical: 2.5,
    borderRadius: 999,
    maxWidth: '72%',
  },
  miniBtn: {
    minHeight: 32,
    paddingHorizontal: 11,
    paddingVertical: 5,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
    alignItems: 'center',
    justifyContent: 'center',
  },
  emptyCard: {
    marginTop: 20,
  },
  emptyInner: {
    paddingVertical: 38,
    paddingHorizontal: 20,
    alignItems: 'center',
    gap: 10,
  },
  emptyIcon: {
    width: 48,
    height: 48,
    borderRadius: 24,
    alignItems: 'center',
    justifyContent: 'center',
  },
});
