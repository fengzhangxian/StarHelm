import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  ActivityIndicator,
  Alert,
  Animated,
  AppState,
  BackHandler,
  Easing,
  FlatList,
  Keyboard,
  PanResponder,
  Platform,
  Pressable,
  RefreshControl,
  ScrollView,
  StyleSheet,
  Text,
  TextInput,
  useWindowDimensions,
  View,
} from 'react-native';
import { LinearGradient } from 'expo-linear-gradient';
import * as Haptics from 'expo-haptics';
import { Ionicons } from '@expo/vector-icons';
import { BottomSheet } from '../components/BottomSheet';
import { GlassSurface } from '../components/LiquidGlass';
import { stripMarkdownPreview } from '../components/MarkdownView';
import {
  addDaysLocalDate,
  buildTaskBucketRows,
  buildTaskMetaIndex,
  computeTimeScopeCounts,
  countActiveFilters,
  DEFAULT_TASK_FILTER_STATE,
  formatTaskDateChip,
  formatYmdLocal,
  isAutomationTask,
  isHandedOffTask,
  matchesAdvancedFiltersWithMeta,
  matchesSourceLower,
  matchesTimeScopeWithMeta,
  TIME_SCOPE_OPTIONS,
  type SortOrder,
  type SourceFilter,
  type TaskDateChip,
  type TaskFilter,
  type TaskFilterState,
  type TaskListRow,
  type TaskSortField,
  type TimeScope,
} from '../utils/taskBuckets';
import { RADIUS, type ThemePalette } from '../theme';
import { resolvePeerHostName } from '../utils/dispatchHelpers';
import type {
  ConnectionSnapshot,
  MobileStationOption,
  MobileSyncSpaceInfo,
  MobileTaskSummary,
  PairedHostRecord,
} from '../types';

const SORT_FIELD_OPTIONS: ReadonlyArray<{ id: TaskSortField; label: string }> = [
  { id: 'updated', label: '更新时间' },
  { id: 'due', label: '截止时间' },
  { id: 'priority', label: '优先级' },
  { id: 'created', label: '提出时间' },
  { id: 'title', label: '标题' },
];

const TOP_SOURCE_PILL_ORDER: ReadonlyArray<{ id: SourceFilter; label: string }> = [
  { id: 'all', label: '全部' },
  { id: 'dingtalk', label: '钉钉' },
  { id: 'yunxiao', label: '云效' },
  { id: 'local', label: '本地' },
  { id: 'dida365', label: '滴答' },
];

const SOURCE_FILTER_OPTIONS: ReadonlyArray<{ id: SourceFilter; label: string }> = [
  { id: 'all', label: '全部' },
  { id: 'dingtalk', label: '钉钉' },
  { id: 'yunxiao', label: '云效' },
  { id: 'local', label: '本地' },
  { id: 'dida365', label: '滴答' },
];

type PriorityTone = 'err' | 'high' | 'warn' | 'accent' | 'muted';

const PRIORITY_FILTER_OPTIONS: ReadonlyArray<{
  val: number | null;
  label: string;
  tone?: PriorityTone;
}> = [
  { val: null, label: '全部' },
  { val: 5, label: '紧急 (5)', tone: 'err' },
  { val: 4, label: '高 (4)', tone: 'high' },
  { val: 3, label: '中 (3)', tone: 'warn' },
  { val: 1, label: '低 (1)', tone: 'accent' },
];

const BATCH_PRIORITY_OPTIONS: ReadonlyArray<{
  val: number;
  label: string;
  tone: PriorityTone;
}> = [
  { val: 5, label: '紧急 (5)', tone: 'err' },
  { val: 4, label: '高优先级 (4)', tone: 'high' },
  { val: 3, label: '中优先级 (3)', tone: 'warn' },
  { val: 1, label: '低优先级 (1)', tone: 'accent' },
  { val: 0, label: '无优先级 (0)', tone: 'muted' },
];

function resolvePriorityPalette(
  tone: PriorityTone | undefined,
  theme: ThemePalette,
): { color: string; softBg: string; border: string } | null {
  if (!tone) return null;
  if (tone === 'err') return { color: theme.err, softBg: theme.errSoft, border: theme.errBorder };
  if (tone === 'high') {
    return {
      color: theme.mode === 'dark' ? '#FB923C' : '#C2410C',
      softBg: theme.warnSoft,
      border: theme.warnBorder,
    };
  }
  if (tone === 'warn') return { color: theme.warn, softBg: theme.warnSoft, border: theme.warnBorder };
  if (tone === 'accent') return { color: theme.accent, softBg: theme.accentSoft, border: theme.accentBorder };
  return { color: theme.text3, softBg: theme.sub, border: theme.border };
}

interface TasksScreenProps {
  active?: boolean;
  theme: ThemePalette;
  host: PairedHostRecord | null;
  spaceHosts?: PairedHostRecord[];
  syncSpace?: MobileSyncSpaceInfo | null;
  conn: ConnectionSnapshot;
  tasks: MobileTaskSummary[];
  stations: MobileStationOption[];
  cachedAt?: number;
  pendingOutboxCount?: number;
  offlineMailboxMode?: boolean;
  refreshing: boolean;
  syncingSources: boolean;
  onOpenHostSwitcher: () => void;
  navSignal?: {
    seq: number;
    mode?: 'calendar' | 'list';
    date?: string;
    scope?: TimeScope;
  };
  onOpenQuickCreate: (presetDue?: string) => void;
  onRefresh: () => void;
  onSyncSources: () => void;
  onSelectTask: (task: MobileTaskSummary) => void;
  onDispatchTasks: (tasks: MobileTaskSummary[], stationId?: string) => void;
  onPostponeTasks?: (taskIds: string[], scopeLabel?: string) => Promise<void>;
  onBatchSetDue?: (taskIds: string[], targetDate: string) => Promise<void>;
  onBatchSetPriority?: (taskIds: string[], priority: number) => Promise<void>;
  onBatchCompleteTasks?: (taskIds: string[]) => Promise<void>;
  onQuickCloseTask?: (task: MobileTaskSummary) => Promise<void>;
  onQuickToggleShelve?: (task: MobileTaskSummary) => Promise<void>;
  onQuickTogglePin?: (task: MobileTaskSummary) => Promise<void>;
  onQuickToggleStar?: (task: MobileTaskSummary) => Promise<void>;
  onQuickReopenTask?: (task: MobileTaskSummary) => Promise<void>;
  onReconnect?: () => void;
}

const ROUTE_SHORT: Record<string, string> = {
  lan: '局域网',
  tailscale: 'Tailscale',
  relay: '中继',
};

const STATUS_BADGE: Record<string, { label: string; tone: 'ok' | 'warn' | 'err' | 'accent' | 'muted' }> = {
  needs_me: { label: '待审批', tone: 'warn' },
  review: { label: '待验收', tone: 'accent' },
  running: { label: '执行中', tone: 'accent' },
  queued: { label: '排队中', tone: 'muted' },
  inbox: { label: '待派发', tone: 'muted' },
  done: { label: '已完成', tone: 'ok' },
  failed: { label: '失败', tone: 'err' },
  cancelled: { label: '已取消', tone: 'muted' },
  shelved: { label: '已搁置', tone: 'muted' },
  archived: { label: '已归档', tone: 'muted' },
};

function fadeTransparentColor(hex: string): string {
  const m = String(hex || '').trim().match(/^#([0-9a-f]{6})$/i);
  if (!m) return 'rgba(0,0,0,0)';
  const n = parseInt(m[1], 16);
  return `rgba(${(n >> 16) & 255},${(n >> 8) & 255},${n & 255},0)`;
}

function fmtIsoAgo(iso?: string): string {
  if (!iso) return '';
  const ts = Date.parse(iso);
  if (!Number.isFinite(ts)) return '';
  const s = Math.max(0, Math.floor((Date.now() - ts) / 1000));
  if (s < 60) return '刚刚';
  if (s < 3600) return `${Math.floor(s / 60)} 分钟前`;
  if (s < 86400) return `${Math.floor(s / 3600)} 小时前`;
  const days = Math.floor(s / 86400);
  if (days < 7) return `${days} 天前`;
  const d = new Date(ts);
  return `${d.getMonth() + 1}-${String(d.getDate()).padStart(2, '0')}`;
}

interface DropRect {
  x: number;
  y: number;
  w: number;
  h: number;
}

/**
 * Tactile drag handle using PanResponder so dragging never fights vertical FlatList scrolling.
 */
function TaskDragGrip({
  theme,
  label,
  subtle,
  disabled,
  onDragStart,
  onDragMove,
  onDragEnd,
  onDragCancel,
}: {
  theme: ThemePalette;
  label?: string;
  subtle?: boolean;
  disabled?: boolean;
  onDragStart: (pageX: number, pageY: number) => void;
  onDragMove: (pageX: number, pageY: number) => void;
  onDragEnd: (pageX: number, pageY: number) => void;
  onDragCancel: () => void;
}) {
  const cbRef = useRef({ onDragStart, onDragMove, onDragEnd, onDragCancel, disabled });
  cbRef.current = { onDragStart, onDragMove, onDragEnd, onDragCancel, disabled };
  const activeRef = useRef(false);

  useEffect(() => {
    return () => {
      if (activeRef.current) {
        activeRef.current = false;
        cbRef.current.onDragCancel();
      }
    };
  }, []);

  const pan = useRef(
    PanResponder.create({
      onStartShouldSetPanResponder: () => !cbRef.current.disabled,
      onStartShouldSetPanResponderCapture: () => !cbRef.current.disabled,
      onMoveShouldSetPanResponder: () => !cbRef.current.disabled,
      onMoveShouldSetPanResponderCapture: () => !cbRef.current.disabled,
      onPanResponderTerminationRequest: () => false,
      onShouldBlockNativeResponder: () => true,
      onPanResponderGrant: e => {
        activeRef.current = true;
        Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Medium).catch(() => {});
        cbRef.current.onDragStart(e.nativeEvent.pageX, e.nativeEvent.pageY);
      },
      onPanResponderMove: e => {
        if (!activeRef.current) return;
        cbRef.current.onDragMove(e.nativeEvent.pageX, e.nativeEvent.pageY);
      },
      onPanResponderRelease: e => {
        if (!activeRef.current) return;
        activeRef.current = false;
        cbRef.current.onDragEnd(e.nativeEvent.pageX, e.nativeEvent.pageY);
      },
      onPanResponderTerminate: () => {
        if (!activeRef.current) return;
        activeRef.current = false;
        cbRef.current.onDragCancel();
      },
    }),
  ).current;

  return (
    <View
      {...pan.panHandlers}
      hitSlop={{ top: 10, bottom: 10, left: 10, right: 10 }}
      style={[
        subtle ? styles.dragGripSubtle : styles.dragGrip,
        {
          backgroundColor: theme.sub,
          opacity: disabled ? 0.35 : subtle ? 0.72 : 1,
        },
      ]}
    >
      <Ionicons name="reorder-two-outline" size={subtle ? 14 : 13.5} color={subtle ? theme.text3 : theme.text2} />
      {label ? <Text style={{ color: theme.text2, fontSize: 11.5, fontWeight: '600' }}>{label}</Text> : null}
    </View>
  );
}

interface SwipeActionItem {
  key: string;
  label: string;
  icon: keyof typeof Ionicons.glyphMap;
  bg: string;
  border: string;
  fg: string;
  onPress: () => void;
}

/**
 * Lightweight zero-dependency horizontal swipe-left action wrapper that cleanly yields
 * to vertical FlatList scrolling and existing TaskDragGrip gestures.
 */
const SwipeableTaskRow = React.memo(function SwipeableTaskRow({
  open,
  disabled,
  actions,
  onOpen,
  onClose,
  children,
}: {
  open: boolean;
  disabled?: boolean;
  actions: SwipeActionItem[];
  onOpen: () => void;
  onClose: () => void;
  children: React.ReactNode;
}) {
  const trayWidth = actions.length * 64;
  const tx = useRef(new Animated.Value(0)).current;
  const curOffsetRef = useRef(0);
  const animSeqRef = useRef(0);
  const draggingRef = useRef(false);
  const [trayMounted, setTrayMounted] = useState(Boolean(open && !disabled && actions.length > 0));
  const trayMountedRef = useRef(trayMounted);
  trayMountedRef.current = trayMounted;
  const metaRef = useRef({ open, disabled, trayWidth, onOpen, onClose, hasActions: actions.length > 0 });
  metaRef.current = { open, disabled, trayWidth, onOpen, onClose, hasActions: actions.length > 0 };

  useEffect(() => {
    if (actions.length === 0) {
      animSeqRef.current++;
      draggingRef.current = false;
      tx.stopAnimation();
      tx.setValue(0);
      curOffsetRef.current = 0;
      setTrayMounted(false);
      return;
    }
    if (draggingRef.current) return;
    const shouldBeOpen = Boolean(open && !disabled);
    const target = shouldBeOpen ? -trayWidth : 0;
    if (target === curOffsetRef.current && !trayMountedRef.current) {
      return;
    }
    const seq = ++animSeqRef.current;
    curOffsetRef.current = target;
    if (shouldBeOpen) {
      setTrayMounted(true);
    }
    Animated.spring(tx, {
      toValue: target,
      useNativeDriver: true,
      bounciness: 4,
      speed: 20,
    }).start(({ finished }) => {
      if (finished && seq === animSeqRef.current && !draggingRef.current && !shouldBeOpen && curOffsetRef.current === 0 && !metaRef.current.open) {
        setTrayMounted(false);
      }
    });
  }, [open, disabled, trayWidth, actions.length, tx]);

  const pan = useRef(
    PanResponder.create({
      onMoveShouldSetPanResponder: (_, g) => {
        const m = metaRef.current;
        if (m.disabled || !m.hasActions) return false;
        const absX = Math.abs(g.dx);
        const absY = Math.abs(g.dy);
        if (absX < 14 || absX <= absY * 1.65) return false;
        if (!m.open && g.dx >= 0) return false;
        return true;
      },
      onPanResponderTerminationRequest: () => false,
      onPanResponderGrant: () => {
        draggingRef.current = true;
        animSeqRef.current++;
        tx.stopAnimation();
        setTrayMounted(true);
      },
      onPanResponderMove: (_, g) => {
        const m = metaRef.current;
        const base = m.open ? -m.trayWidth : 0;
        const next = Math.max(-m.trayWidth - 18, Math.min(0, base + g.dx));
        curOffsetRef.current = next;
        tx.setValue(next);
      },
      onPanResponderRelease: (_, g) => {
        draggingRef.current = false;
        const m = metaRef.current;
        const seq = ++animSeqRef.current;
        const base = m.open ? -m.trayWidth : 0;
        const endX = base + g.dx;
        // Asymmetric threshold: easy to open (~36% left swipe) AND easy to close (~35% right swipe)
        const threshold = m.open ? -m.trayWidth * 0.65 : -m.trayWidth * 0.36;
        const shouldOpen = endX < threshold || g.vx < -0.45;
        if (shouldOpen && g.vx <= 0.35) {
          setTrayMounted(true);
          curOffsetRef.current = -m.trayWidth;
          Animated.spring(tx, { toValue: -m.trayWidth, useNativeDriver: true, bounciness: 4, speed: 20 }).start();
          if (!m.open) {
            Haptics.selectionAsync().catch(() => {});
            m.onOpen();
          }
        } else {
          curOffsetRef.current = 0;
          Animated.spring(tx, { toValue: 0, useNativeDriver: true, bounciness: 4, speed: 20 }).start(({ finished }) => {
            if (finished && seq === animSeqRef.current && !draggingRef.current && curOffsetRef.current === 0 && !metaRef.current.open) {
              setTrayMounted(false);
            }
          });
          if (m.open) m.onClose();
        }
      },
      onPanResponderTerminate: () => {
        draggingRef.current = false;
        const m = metaRef.current;
        const seq = ++animSeqRef.current;
        const target = m.open ? -m.trayWidth : 0;
        curOffsetRef.current = target;
        if (target !== 0) setTrayMounted(true);
        Animated.spring(tx, { toValue: target, useNativeDriver: true, bounciness: 4, speed: 20 }).start(({ finished }) => {
          if (finished && seq === animSeqRef.current && !draggingRef.current && target === 0 && curOffsetRef.current === 0 && !metaRef.current.open) {
            setTrayMounted(false);
          }
        });
      },
    }),
  ).current;

  if (actions.length === 0) return <>{children}</>;

  // Slide the action tray side-by-side with the card's right edge so it never overlaps
  // behind the translucent GlassSurface card at rest, on tap, or mid-swipe.
  const actionsTranslateX = tx.interpolate({
    inputRange: [-trayWidth, 0],
    outputRange: [0, trayWidth],
    extrapolate: 'clamp',
  });
  const actionsOpacity = tx.interpolate({
    inputRange: [-trayWidth, -12, 0],
    outputRange: [1, 0.85, 0],
    extrapolate: 'clamp',
  });

  return (
    <View style={[styles.swipeWrap, { overflow: trayMounted ? 'hidden' : 'visible' }]}>
      {trayMounted && (
        <Animated.View
          pointerEvents={open ? 'auto' : 'none'}
          style={[
            styles.swipeActionsRow,
            {
              width: trayWidth,
              opacity: actionsOpacity,
              transform: [{ translateX: actionsTranslateX }],
            },
          ]}
        >
          {actions.map(act => (
            <Pressable
              key={act.key}
              onPress={() => {
                Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light).catch(() => {});
                onClose();
                act.onPress();
              }}
              style={[
                styles.swipeActionBtn,
                {
                  backgroundColor: act.bg,
                },
              ]}
            >
              <Ionicons name={act.icon} size={17} color={act.fg} />
              <Text style={{ color: act.fg, fontSize: 11, fontWeight: '700' }} numberOfLines={1}>
                {act.label}
              </Text>
            </Pressable>
          ))}
        </Animated.View>
      )}
      <Animated.View style={{ transform: [{ translateX: tx }] }} {...pan.panHandlers}>
        {children}
      </Animated.View>
    </View>
  );
});

const taskRowKeyExtractor = (row: TaskListRow) => row.key;

function resolveBadgeColors(
  theme: ThemePalette,
  tone: 'ok' | 'warn' | 'err' | 'accent' | 'muted',
) {
  switch (tone) {
    case 'ok':
      return { bg: theme.okSoft, fg: theme.ok };
    case 'warn':
      return { bg: theme.warnSoft, fg: theme.warn };
    case 'err':
      return { bg: theme.errSoft, fg: theme.err };
    case 'accent':
      return { bg: theme.accentSoft, fg: theme.accent };
    default:
      return { bg: theme.sub, fg: theme.text2 };
  }
}

type TaskSectionRowData = Extract<TaskListRow, { type: 'section' }>;

const TaskSectionHeaderRow = React.memo(function TaskSectionHeaderRow({
  row,
  theme,
  showPostpone,
  postponingBatch,
  onToggleCollapse,
  onPostponeOverdue,
}: {
  row: TaskSectionRowData;
  theme: ThemePalette;
  showPostpone: boolean;
  postponingBatch: boolean;
  onToggleCollapse: (sectionId: string, currentCollapsed: boolean) => void;
  onPostponeOverdue: (overdueIds: string[], scopeLabel?: string) => void;
}) {
  const dotColor =
    row.dotColor ||
    (row.tone === 'err'
      ? theme.err
      : row.tone === 'accent'
        ? theme.accent
        : row.tone === 'done'
          ? theme.ok
          : theme.text3);
  const titleColor =
    row.tone === 'err'
      ? theme.err
      : row.tone === 'accent'
        ? theme.accent
        : row.tone === 'done'
          ? theme.ok
          : theme.text2;
  const countBg =
    row.tone === 'err'
      ? theme.errSoft
      : row.tone === 'accent'
        ? theme.accentSoft
        : row.tone === 'done'
          ? theme.okSoft
          : theme.sub;
  const countColor =
    row.tone === 'err'
      ? theme.err
      : row.tone === 'accent'
        ? theme.accent
        : row.tone === 'done'
          ? theme.ok
          : theme.text3;

  const handleToggle = useCallback(() => {
    onToggleCollapse(row.sectionId, row.collapsed);
  }, [onToggleCollapse, row.sectionId, row.collapsed]);

  const handlePostpone = useCallback(() => {
    if (!row.overdueIds?.length) return;
    onPostponeOverdue(row.overdueIds, row.title);
  }, [onPostponeOverdue, row.overdueIds, row.title]);

  return (
    <View style={styles.bucketHeaderRow}>
      <Pressable onPress={handleToggle} style={styles.bucketHeaderLeft} hitSlop={6}>
        <Ionicons
          name={row.collapsed ? 'chevron-forward' : 'chevron-down'}
          size={13}
          color={theme.text3}
        />
        <View style={[styles.bucketStatusDot, { backgroundColor: dotColor }]} />
        <Text style={[styles.bucketTitle, { color: titleColor }]} numberOfLines={1}>
          {row.title}
        </Text>
        <View style={[styles.bucketCountPill, { backgroundColor: countBg }]}>
          <Text
            style={{
              color: countColor,
              fontSize: 11,
              fontWeight: '700',
              fontVariant: ['tabular-nums'],
            }}
          >
            {row.count}
          </Text>
        </View>
      </Pressable>
      {showPostpone && (
        <Pressable
          disabled={postponingBatch}
          onPress={handlePostpone}
          hitSlop={6}
          style={[
            styles.bucketPostponeBtn,
            {
              backgroundColor: theme.errSoft,
              opacity: postponingBatch ? 0.6 : 1,
            },
          ]}
        >
          <Ionicons name="arrow-forward-circle-outline" size={12.5} color={theme.err} />
          <Text style={{ color: theme.err, fontSize: 11, fontWeight: '700' }}>
            {postponingBatch
              ? '顺延中…'
              : row.overdueIds && row.overdueIds.length > 1
                ? `顺延 (${row.overdueIds.length})`
                : '顺延'}
          </Text>
        </Pressable>
      )}
    </View>
  );
});

const TaskListRowItem = React.memo(function TaskListRowItem({
  task,
  theme,
  isSelected,
  isSwipedOpen,
  isMultiMode,
  isSplitSelect,
  online,
  canMutate,
  isDragging,
  showDragGrip,
  multiDragCount,
  dateChip,
  ownerBadge,
  hostLabel,
  hostLabelScheduled,
  onSwipeOpen,
  onSwipeClose,
  onPressTask,
  onLongPressTask,
  onQuickCloseTask,
  onQuickReopenTask,
  onQuickToggleShelve,
  onQuickTogglePin,
  onQuickToggleStar,
  onPostponeTask,
  onDispatchTask,
  onDragStartTask,
  onDragMove,
  onDragEndTask,
  onDragCancel,
}: {
  task: MobileTaskSummary;
  theme: ThemePalette;
  isSelected: boolean;
  isSwipedOpen: boolean;
  isMultiMode: boolean;
  isSplitSelect: boolean;
  online: boolean;
  canMutate: boolean;
  isDragging: boolean;
  showDragGrip: boolean;
  multiDragCount: number;
  dateChip: TaskDateChip | null;
  ownerBadge: string;
  hostLabel: string;
  hostLabelScheduled: boolean;
  onSwipeOpen: (taskId: string) => void;
  onSwipeClose: (taskId: string) => void;
  onPressTask: (task: MobileTaskSummary) => void;
  onLongPressTask: (taskId: string) => void;
  onQuickCloseTask?: (task: MobileTaskSummary) => Promise<void>;
  onQuickReopenTask?: (task: MobileTaskSummary) => Promise<void>;
  onQuickToggleShelve?: (task: MobileTaskSummary) => Promise<void>;
  onQuickTogglePin?: (task: MobileTaskSummary) => Promise<void>;
  onQuickToggleStar?: (task: MobileTaskSummary) => Promise<void>;
  onPostponeTask?: (taskId: string) => void;
  onDispatchTask: (task: MobileTaskSummary) => void;
  onDragStartTask: (task: MobileTaskSummary, x: number, y: number) => void;
  onDragMove: (x: number, y: number) => void;
  onDragEndTask: (x: number, y: number, task: MobileTaskSummary) => void;
  onDragCancel: () => void;
}) {
  const st = isHandedOffTask(task)
    ? {
        label: task.handedOffTo ? `已转交 · ${task.handedOffTo}` : '已转交',
        tone: 'accent' as const,
      }
    : STATUS_BADGE[task.status] || { label: task.status, tone: 'muted' as const };
  const c = resolveBadgeColors(theme, st.tone);
  const isDispatchable = task.status === 'inbox' || task.status === 'failed';
  const canQuickDispatch = online && isDispatchable;
  const updatedAgo = fmtIsoAgo(task.updatedAt);
  const rawMetaParts = [task.repoName, task.sourceLabel].filter(Boolean);
  const metaParts = isSplitSelect
    ? (rawMetaParts[0] || '').split(' · ')[0]
    : rawMetaParts.join(' · ');
  const isMultiDrag = multiDragCount > 1;
  const showProminentDrag = isDispatchable || isMultiDrag;
  const showFoot = Boolean(
    task.stationId || updatedAgo || (!isMultiMode && isDispatchable) || showDragGrip,
  );

  const swipeActions = useMemo<SwipeActionItem[]>(() => {
    const acts: SwipeActionItem[] = [];
    if (!canMutate || isMultiMode) return acts;
    if (task.status !== 'done' && task.status !== 'running' && onQuickCloseTask) {
      acts.push({
        key: 'done',
        label: '完成',
        icon: 'checkmark-done-outline',
        bg: theme.okSoft,
        border: theme.okBorder,
        fg: theme.ok,
        onPress: () => {
          Alert.alert('确认标记完成', `将「${task.title}」移入已完成？`, [
            { text: '取消', style: 'cancel' },
            { text: '标记完成', onPress: () => void onQuickCloseTask(task) },
          ]);
        },
      });
    } else if ((task.status === 'done' || task.status === 'cancelled') && onQuickReopenTask) {
      acts.push({
        key: 'reopen',
        label: '重开',
        icon: 'refresh-circle-outline',
        bg: theme.accentSoft,
        border: theme.accentBorder,
        fg: theme.accent,
        onPress: () => void onQuickReopenTask(task),
      });
    }
    if (task.status !== 'running' && onQuickToggleShelve) {
      const isSh = task.status === 'shelved';
      acts.push({
        key: 'shelve',
        label: isSh ? '恢复' : '搁置',
        icon: isSh ? 'sunny-outline' : 'moon-outline',
        bg: isSh ? theme.accentSoft : theme.warnSoft,
        border: isSh ? theme.accentBorder : theme.warnBorder,
        fg: isSh ? theme.accent : theme.warn,
        onPress: () => void onQuickToggleShelve(task),
      });
    }
    if (onQuickToggleStar) {
      acts.push({
        key: 'star',
        label: task.starred ? '取消收藏' : '收藏',
        icon: task.starred ? 'bookmark' : 'bookmark-outline',
        bg: task.starred ? theme.warnSoft : theme.sub,
        border: task.starred ? theme.warnBorder : theme.border,
        fg: task.starred ? theme.warn : theme.text2,
        onPress: () => void onQuickToggleStar(task),
      });
    }
    if (onQuickTogglePin) {
      acts.push({
        key: 'pin',
        label: task.pinned ? '取消置顶' : '置顶',
        icon: task.pinned ? 'pin' : 'pin-outline',
        bg: task.pinned ? theme.accentSoft : theme.sub,
        border: task.pinned ? theme.accentBorder : theme.border,
        fg: task.pinned ? theme.accent : theme.text2,
        onPress: () => void onQuickTogglePin(task),
      });
    }
    return acts;
  }, [
    canMutate,
    isMultiMode,
    task,
    theme,
    onQuickCloseTask,
    onQuickReopenTask,
    onQuickToggleShelve,
    onQuickToggleStar,
    onQuickTogglePin,
  ]);

  const handleSwipeOpen = useCallback(() => {
    onSwipeOpen(task.id);
  }, [onSwipeOpen, task.id]);

  const handleSwipeClose = useCallback(() => {
    onSwipeClose(task.id);
  }, [onSwipeClose, task.id]);

  const handlePress = useCallback(() => {
    onPressTask(task);
  }, [onPressTask, task]);

  const handleLongPress = useCallback(() => {
    onLongPressTask(task.id);
  }, [onLongPressTask, task.id]);

  const handleDragStart = useCallback(
    (x: number, y: number) => {
      onDragStartTask(task, x, y);
    },
    [onDragStartTask, task],
  );

  const handleDragEnd = useCallback(
    (x: number, y: number) => {
      onDragEndTask(x, y, task);
    },
    [onDragEndTask, task],
  );

  return (
    <SwipeableTaskRow
      open={isSwipedOpen}
      disabled={!canMutate || isMultiMode || isDragging}
      actions={swipeActions}
      onOpen={handleSwipeOpen}
      onClose={handleSwipeClose}
    >
      <Pressable
        onPress={handlePress}
        onLongPress={handleLongPress}
        delayLongPress={450}
        style={({ pressed }) => [{ opacity: pressed ? 0.9 : 1 }]}
      >
        <GlassSurface
          theme={theme}
          blur={false}
          radius={RADIUS.lg}
          style={[
            isSelected ? { borderColor: theme.accent, backgroundColor: theme.accentSoft } : undefined,
            task.status === 'done' ? { opacity: 0.72 } : undefined,
          ]}
        >
          <View style={styles.cardInner}>
            {/* Row 1: Title-first hierarchy + compact status pill */}
            <View style={styles.cardTitleRow}>
              {isMultiMode && (
                <Ionicons
                  name={isSelected ? 'checkmark-circle' : 'ellipse-outline'}
                  size={19}
                  color={isSelected ? theme.accent : theme.text3}
                  style={{ marginTop: 1 }}
                />
              )}
              <Text
                style={[
                  styles.cardTitle,
                  { color: theme.text1 },
                  task.status === 'done' && { textDecorationLine: 'line-through', color: theme.text3 },
                ]}
                numberOfLines={2}
              >
                {task.pinned ? '★ ' : ''}
                {task.title}
              </Text>
              <View style={[styles.badge, { backgroundColor: c.bg }]}>
                <View style={[styles.badgeDot, { backgroundColor: c.fg }]} />
                <Text style={{ color: c.fg, fontSize: 11, fontWeight: '600' }}>{st.label}</Text>
              </View>
            </View>

            {/* Row 2: Single non-wrapping quiet meta line + owner host / target host / due / split pills */}
            {(metaParts ||
              dateChip ||
              ownerBadge ||
              hostLabel ||
              (task.splitCount && task.splitCount > 0)) && (
              <View style={styles.cardMetaRow}>
                <View style={styles.metaQuietWrap}>
                  {task.repoName ? (
                    <Ionicons name="git-branch-outline" size={11.5} color={theme.text3} />
                  ) : null}
                  <Text style={[styles.metaQuietTxt, { color: theme.text3 }]} numberOfLines={1}>
                    {metaParts}
                  </Text>
                </View>
                <View style={styles.metaPillsRight}>
                  {ownerBadge ? (
                    <View style={[styles.metaChip, { backgroundColor: theme.sub }]}>
                      <Ionicons name="desktop-outline" size={10} color={theme.text3} />
                      <Text
                        style={[styles.metaChipTxt, { color: theme.text2, maxWidth: 86 }]}
                        numberOfLines={1}
                      >
                        {ownerBadge}
                      </Text>
                    </View>
                  ) : hostLabel && hostLabelScheduled ? (
                    <View style={[styles.metaChip, { backgroundColor: theme.accentSoft }]}>
                      <Text
                        style={[styles.metaChipTxt, { color: theme.accent, fontWeight: '600', maxWidth: 108 }]}
                        numberOfLines={1}
                      >
                        {`⏰ → ${hostLabel}`}
                      </Text>
                    </View>
                  ) : hostLabel ? (
                    <View style={[styles.metaChip, { backgroundColor: theme.sub }]}>
                      <Ionicons name="desktop-outline" size={10} color={theme.text3} />
                      <Text
                        style={[styles.metaChipTxt, { color: theme.text2, maxWidth: 96 }]}
                        numberOfLines={1}
                      >
                        {`→ ${hostLabel}`}
                      </Text>
                    </View>
                  ) : null}
                  {task.splitCount && task.splitCount > 0 ? (
                    <View style={[styles.metaChip, { backgroundColor: theme.accentSoft }]}>
                      <Ionicons name="layers-outline" size={10} color={theme.accent} />
                      <Text style={[styles.metaChipTxt, { color: theme.accent, fontWeight: '600' }]}>
                        已拆 {task.splitCount}
                      </Text>
                    </View>
                  ) : null}
                  {dateChip ? (
                    <View
                      style={[
                        styles.metaChip,
                        {
                          backgroundColor:
                            dateChip.tone === 'err'
                              ? theme.errSoft
                              : dateChip.tone === 'warn'
                                ? theme.warnSoft
                                : dateChip.tone === 'accent'
                                  ? theme.accentSoft
                                  : theme.sub,
                        },
                      ]}
                    >
                      <Ionicons
                        name={dateChip.isMultiDay ? 'calendar-number-outline' : 'calendar-outline'}
                        size={10.5}
                        color={
                          dateChip.tone === 'err'
                            ? theme.err
                            : dateChip.tone === 'warn'
                              ? theme.warn
                              : dateChip.tone === 'accent'
                                ? theme.accent
                                : theme.text3
                        }
                      />
                      <Text
                        style={[
                          styles.metaChipTxt,
                          {
                            color:
                              dateChip.tone === 'err'
                                ? theme.err
                                : dateChip.tone === 'warn'
                                  ? theme.warn
                                  : dateChip.tone === 'accent'
                                    ? theme.accent
                                    : theme.text2,
                            fontWeight: dateChip.tone === 'muted' ? '500' : '600',
                          },
                        ]}
                      >
                        {dateChip.label}
                      </Text>
                    </View>
                  ) : null}
                  {dateChip?.overdue && canMutate && onPostponeTask && !isMultiMode ? (
                    <Pressable
                      onPress={e => {
                        e.stopPropagation();
                        Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light).catch(() => {});
                        onPostponeTask(task.id);
                      }}
                      hitSlop={6}
                      style={[
                        styles.postponeChip,
                        {
                          backgroundColor: theme.errSoft,
                        },
                      ]}
                    >
                      <Text style={{ color: theme.err, fontSize: 10.5, fontWeight: '700' }}>顺延</Text>
                    </Pressable>
                  ) : null}
                </View>
              </View>
            )}

            {task.checkpointTitle ? (
              <View style={[styles.cpAlert, { backgroundColor: theme.warnSoft }]}>
                <Ionicons name="hand-left-outline" size={14} color={theme.warn} />
                <Text style={{ color: theme.warn, fontSize: 12.5, flex: 1, lineHeight: 18 }} numberOfLines={2}>
                  {stripMarkdownPreview(task.checkpointTitle)}
                </Text>
              </View>
            ) : task.latestSummary ? (
              <Text style={[styles.summary, { color: theme.text2 }]} numberOfLines={2}>
                {stripMarkdownPreview(task.latestSummary)}
              </Text>
            ) : null}

            {showFoot && (
              <View style={[styles.cardFoot, { borderTopColor: theme.border }]}>
                <View style={styles.stationRow}>
                  {task.stationId ? (
                    <>
                      <Ionicons name="hardware-chip-outline" size={12.5} color={theme.text3} />
                      <Text
                        style={{ color: theme.text3, fontSize: 11.5, flexShrink: 1 }}
                        numberOfLines={1}
                      >
                        {task.stationId}
                        {task.model ? ` · ${task.model}` : ''}
                      </Text>
                    </>
                  ) : !updatedAgo ? (
                    <Text style={{ color: theme.text3, fontSize: 11.5 }} numberOfLines={1}>
                      拖到左侧工位或长按多选
                    </Text>
                  ) : null}
                  {updatedAgo ? (
                    <Text
                      style={{ color: theme.text3, fontSize: 11.5, flexShrink: 0, opacity: 0.85 }}
                      numberOfLines={1}
                    >
                      {task.stationId ? `· ${updatedAgo}` : updatedAgo}
                    </Text>
                  ) : null}
                </View>
                <View style={styles.cardFootActs}>
                  {showDragGrip && (
                    <TaskDragGrip
                      theme={theme}
                      subtle={!showProminentDrag}
                      disabled={!online}
                      label={
                        isMultiDrag
                          ? `拖 ${multiDragCount} 项`
                          : isDispatchable
                            ? '拖拽'
                            : undefined
                      }
                      onDragStart={handleDragStart}
                      onDragMove={onDragMove}
                      onDragEnd={handleDragEnd}
                      onDragCancel={onDragCancel}
                    />
                  )}
                  {!isMultiMode && isDispatchable && (
                    <Pressable
                      disabled={!online}
                      hitSlop={6}
                      style={[
                        styles.dispatchPill,
                        { backgroundColor: theme.accentSoft, opacity: online ? 1 : 0.4 },
                      ]}
                      onPress={e => {
                        e.stopPropagation();
                        if (!canQuickDispatch) return;
                        Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light).catch(() => {});
                        onDispatchTask(task);
                      }}
                    >
                      <Ionicons name="paper-plane-outline" size={12} color={theme.accent} />
                      <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '700' }}>派发</Text>
                    </Pressable>
                  )}
                </View>
              </View>
            )}
          </View>
        </GlassSurface>
      </Pressable>
    </SwipeableTaskRow>
  );
});

export const TasksScreen = React.memo(function TasksScreen({
  active = true,
  theme,
  host,
  spaceHosts,
  syncSpace,
  conn,
  tasks,
  stations,
  pendingOutboxCount = 0,
  offlineMailboxMode = false,
  refreshing,
  syncingSources,
  onOpenHostSwitcher,
  navSignal,
  onOpenQuickCreate,
  onRefresh,
  onSyncSources,
  onSelectTask,
  onDispatchTasks,
  onPostponeTasks,
  onBatchSetDue,
  onBatchSetPriority,
  onBatchCompleteTasks,
  onQuickCloseTask,
  onQuickToggleShelve,
  onQuickTogglePin,
  onQuickToggleStar,
  onQuickReopenTask,
}: TasksScreenProps) {
  const { width: screenWidth } = useWindowDimensions();
  // Root SafeAreaView already applies edges={['top', 'bottom']}; align dock offset with FloatingTabDock without double-counting insets.bottom.
  const baseDockBottom = 14;
  const [timeScope, setTimeScope] = useState<TimeScope>('all');
  const [filter, setFilter] = useState<TaskFilter>('all');
  const [filterState, setFilterState] = useState<TaskFilterState>({ ...DEFAULT_TASK_FILTER_STATE });
  const [scopeSheetOpen, setScopeSheetOpen] = useState(false);
  const [filterSheetOpen, setFilterSheetOpen] = useState(false);
  const [batchPrioSheetOpen, setBatchPrioSheetOpen] = useState(false);
  const [batchBusy, setBatchBusy] = useState(false);
  const [collapsedSections, setCollapsedSections] = useState<Record<string, boolean>>({});
  const [doneExpanded, setDoneExpanded] = useState(false);
  const [swipedTaskId, setSwipedTaskId] = useState('');
  const [query, setQuery] = useState('');
  const deferredQuery = React.useDeferredValue(query);
  const [searchOpen, setSearchOpen] = useState(false);
  const searchInputRef = useRef<TextInput | null>(null);
  const listRef = useRef<FlatList<TaskListRow> | null>(null);
  const [selectMode, setSelectMode] = useState(false);
  const [selectedIds, setSelectedIds] = useState<Set<string>>(() => new Set());

  // Active touch drag state (ghost badge + magnetic vertical left station drop rail)
  const [dragTasks, setDragTasks] = useState<MobileTaskSummary[] | null>(null);
  const dragXY = useRef(new Animated.ValueXY({ x: 0, y: 0 })).current;
  const [hoverStationId, setHoverStationId] = useState<string | null>(null);
  const rootOriginRef = useRef<{ x: number; y: number }>({ x: 0, y: 0 });
  const rootRef = useRef<View | null>(null);
  const stationRefs = useRef<Record<string, View | null>>({});
  const stationRectsRef = useRef<Record<string, DropRect>>({});
  const hoverStationRef = useRef<string | null>(null);
  const railAnim = useRef(new Animated.Value(0)).current;
  const uiTimersRef = useRef<Set<ReturnType<typeof setTimeout>>>(new Set());
  const mountedRef = useRef(true);
  const batchBusyRef = useRef(false);
  const postponingOverdueRef = useRef(false);
  const postponingIdsRef = useRef<Set<string>>(new Set());

  const scheduleUiTimer = useCallback((fn: () => void, ms: number) => {
    const id = setTimeout(() => {
      uiTimersRef.current.delete(id);
      if (mountedRef.current) fn();
    }, ms);
    uiTimersRef.current.add(id);
  }, []);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      for (const t of uiTimersRef.current) clearTimeout(t);
      uiTimersRef.current.clear();
    };
  }, []);

  // Handle deep-link navigation from Android Home Screen Widgets (e.g. Today / Week / All)
  useEffect(() => {
    if (!navSignal || navSignal.seq === 0) return;
    if (navSignal.scope) setTimeScope(navSignal.scope);
  }, [navSignal?.seq]);

  const online = conn.state === 'connected';
  // Never leave a stale swipedTaskId eating taps after filter/search/connection changes
  useEffect(() => {
    setSwipedTaskId('');
  }, [filter, timeScope, filterState, query, selectMode, dragTasks, online]);
  const readyStations = useMemo(() => stations.filter(s => s.ready), [stations]);
  const runningByStation = useMemo(() => {
    const map: Record<string, number> = {};
    for (const t of tasks) {
      if ((t.status === 'running' || t.status === 'queued') && t.stationId) {
        map[t.stationId] = (map[t.stationId] || 0) + 1;
      }
    }
    return map;
  }, [tasks]);

  // Smooth dot breathing while actively connecting (opacity-only, zero layout shift).
  const dotPulse = useRef(new Animated.Value(1)).current;

  useEffect(() => {
    if (!active || conn.state !== 'connecting') {
      dotPulse.setValue(1);
      return undefined;
    }
    const loop = Animated.loop(
      Animated.sequence([
        Animated.timing(dotPulse, { toValue: 0.35, duration: 550, easing: Easing.inOut(Easing.ease), useNativeDriver: true }),
        Animated.timing(dotPulse, { toValue: 1, duration: 550, easing: Easing.inOut(Easing.ease), useNativeDriver: true }),
      ]),
    );
    loop.start();
    return () => loop.stop();
  }, [active, conn.state, dotPulse]);

  const taskMeta = useMemo(() => buildTaskMetaIndex(tasks), [tasks]);

  const timeCounts = useMemo(
    () => computeTimeScopeCounts(tasks, filter, filterState, deferredQuery, taskMeta.now, taskMeta),
    [tasks, filter, filterState, deferredQuery, taskMeta],
  );

  const visibleSourcePills = useMemo(() => {
    const baseFilter: TaskFilterState = { ...filterState, source: 'all' };
    const qLower = deferredQuery.trim().toLowerCase();
    const countMap: Record<SourceFilter, number> = {
      all: 0,
      dingtalk: 0,
      yunxiao: 0,
      local: 0,
      dida365: 0,
    };
    let pureDidaCount = 0;
    for (let i = 0; i < tasks.length; i++) {
      const t = tasks[i];
      if (!t.starred) {
        if (isHandedOffTask(t) || isAutomationTask(t)) continue;
        if (t.status === 'archived' || t.status === 'done' || t.status === 'failed' || t.status === 'cancelled') continue;
      }
      const meta = taskMeta.byId.get(t.id);
      if (!meta) continue;
      if (!matchesTimeScopeWithMeta(meta, timeScope, taskMeta.todayYmd, taskMeta.tomYmd, taskMeta.weekEndYmd)) continue;
      if (!matchesAdvancedFiltersWithMeta(t, meta, baseFilter, qLower)) continue;
      countMap.all += 1;
      const src = meta.sourceLower;
      if (matchesSourceLower(src, 'dingtalk') || src.startsWith('dingtalk_')) countMap.dingtalk += 1;
      if (matchesSourceLower(src, 'yunxiao')) countMap.yunxiao += 1;
      if (matchesSourceLower(src, 'local')) countMap.local += 1;
      if (src === 'dida365') {
        countMap.dida365 += 1;
        pureDidaCount += 1;
      }
    }
    return TOP_SOURCE_PILL_ORDER.filter(
      opt => opt.id !== 'dida365' || pureDidaCount > 0 || filterState.source === 'dida365',
    ).map(opt => ({
      id: opt.id,
      label: opt.label,
      count: countMap[opt.id],
    }));
  }, [tasks, timeScope, filterState, deferredQuery, taskMeta]);

  const activeFilterCount = useMemo(() => countActiveFilters(filterState), [filterState]);
  const filterSheetBadgeCount = activeFilterCount - (filterState.source !== 'all' ? 1 : 0);

  const activeScopeDef = useMemo(
    () => TIME_SCOPE_OPTIONS.find(o => o.id === timeScope) || TIME_SCOPE_OPTIONS[3],
    [timeScope],
  );

  const bucketed = useMemo(
    () =>
      buildTaskBucketRows({
        tasks,
        timeScope,
        statusFilter: filter,
        filters: filterState,
        query: deferredQuery,
        collapsedSections,
        doneExpanded,
        now: taskMeta.now,
        metaIndex: taskMeta,
      }),
    [tasks, timeScope, filter, filterState, deferredQuery, collapsedSections, doneExpanded, taskMeta],
  );

  const filtered = bucketed.visibleTasks;

  // Clear swipedTaskId if live snapshot updates remove the swiped card from the current filtered view
  useEffect(() => {
    if (swipedTaskId && !filtered.some(t => t.id === swipedTaskId)) {
      setSwipedTaskId('');
    }
  }, [filtered, swipedTaskId]);

  const [postponingBatch, setPostponingBatch] = useState(false);

  const selectedTaskList = useMemo(() => {
    if (selectedIds.size === 0) return [];
    return tasks.filter(t => selectedIds.has(t.id));
  }, [selectedIds, tasks]);

  const showBatchActionBar = (selectMode || selectedIds.size > 0) && selectedTaskList.length > 0 && !dragTasks;
  const listBottomPadding = showBatchActionBar
    ? baseDockBottom + 148
    : 96;

  const toggleSectionCollapse = useCallback((sectionId: string, currentCollapsed: boolean) => {
    Haptics.selectionAsync().catch(() => {});
    if (sectionId === 'done') {
      setDoneExpanded(v => !v);
      return;
    }
    setCollapsedSections(prev => ({ ...prev, [sectionId]: !currentCollapsed }));
  }, []);

  const showStationDock =
    online && readyStations.length > 0 && (selectMode || selectedTaskList.length > 0 || Boolean(dragTasks));
  const isSplitSelect = online && readyStations.length > 0 && (selectMode || selectedTaskList.length > 0);

  const measureDropTargets = useCallback(() => {
    rootRef.current?.measureInWindow((rx, ry) => {
      rootOriginRef.current = { x: rx, y: ry };
    });
    for (const st of readyStations) {
      const node = stationRefs.current[st.id];
      if (!node) continue;
      node.measureInWindow((x, y, w, h) => {
        if (w > 0 && h > 0) {
          stationRectsRef.current[st.id] = { x, y, w, h };
        }
      });
    }
  }, [readyStations]);

  useEffect(() => {
    stationRectsRef.current = {};
  }, [readyStations]);

  useEffect(() => {
    if (!showStationDock) {
      stationRectsRef.current = {};
      railAnim.setValue(0);
      return;
    }
    railAnim.setValue(0);
    Animated.timing(railAnim, {
      toValue: 1,
      duration: 145,
      easing: Easing.out(Easing.cubic),
      useNativeDriver: true,
    }).start(() => {
      measureDropTargets();
    });
  }, [showStationDock, railAnim, measureDropTargets]);

  const hitTestStation = useCallback((pageX: number, pageY: number): string | null => {
    const entries = Object.entries(stationRectsRef.current);
    if (entries.length === 0) return null;
    const PAD_X = 20;
    const PAD_Y = 5;
    for (const [sid, r] of entries) {
      if (
        pageX >= Math.max(0, r.x - 16) &&
        pageX <= r.x + r.w + PAD_X &&
        pageY >= r.y - PAD_Y &&
        pageY <= r.y + r.h + PAD_Y
      ) {
        return sid;
      }
    }
    // Magnetic left-edge vertical fallback when finger is inside the left rail corridor
    const railRightBound = rootOriginRef.current.x + 148;
    if (pageX <= railRightBound) {
      let bestId: string | null = null;
      let bestDist = 34;
      for (const [sid, r] of entries) {
        const cy = r.y + r.h / 2;
        const d = Math.abs(pageY - cy);
        if (d < bestDist) {
          bestDist = d;
          bestId = sid;
        }
      }
      return bestId;
    }
    return null;
  }, []);

  const toggleSelect = useCallback((id: string) => {
    Haptics.selectionAsync().catch(() => {});
    setSelectedIds(prev => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  }, []);

  const exitSelectMode = useCallback(() => {
    setSelectMode(false);
    setSelectedIds(new Set());
  }, []);

  const updateDragGhostXY = useCallback(
    (pageX: number, pageY: number) => {
      const relX = pageX - rootOriginRef.current.x;
      const relY = pageY - rootOriginRef.current.y;
      const ghostLeft =
        relX < 185
          ? Math.min(screenWidth - 186, Math.max(138, relX + 18))
          : Math.min(screenWidth - 186, Math.max(16, relX - 84));
      dragXY.setValue({ x: ghostLeft, y: Math.max(16, relY - 38) });
    },
    [dragXY, screenWidth],
  );

  const startDrag = useCallback(
    (payloadTasks: MobileTaskSummary[], pageX: number, pageY: number) => {
      if (!online || payloadTasks.length === 0) return;
      updateDragGhostXY(pageX, pageY);
      setDragTasks(payloadTasks);
      setHoverStationId(null);
      hoverStationRef.current = null;
      // Measure station drop dock right after it mounts/settles
      scheduleUiTimer(measureDropTargets, 60);
      scheduleUiTimer(measureDropTargets, 180);
    },
    [online, measureDropTargets, updateDragGhostXY, scheduleUiTimer],
  );

  const moveDrag = useCallback(
    (pageX: number, pageY: number) => {
      updateDragGhostXY(pageX, pageY);
      const hit = hitTestStation(pageX, pageY);
      if (hit !== hoverStationRef.current) {
        hoverStationRef.current = hit;
        setHoverStationId(hit);
        if (hit) {
          Haptics.selectionAsync().catch(() => {});
        }
      }
    },
    [hitTestStation, updateDragGhostXY],
  );

  const cancelDrag = useCallback(() => {
    setDragTasks(null);
    setHoverStationId(null);
    hoverStationRef.current = null;
  }, []);

  // Ensure an interrupted drag (backgrounding or Back press) can never leave FlatList scroll locked
  useEffect(() => {
    if (!dragTasks) return undefined;
    const appSub = AppState.addEventListener('change', st => {
      if (st !== 'active') cancelDrag();
    });
    const backSub = BackHandler.addEventListener('hardwareBackPress', () => {
      cancelDrag();
      return true;
    });
    return () => {
      appSub.remove();
      backSub.remove();
    };
  }, [dragTasks, cancelDrag]);

  // Cancel any in-flight drag immediately if host connection drops
  useEffect(() => {
    if (!online && dragTasks) {
      cancelDrag();
    }
  }, [online, dragTasks, cancelDrag]);

  // Clean up transient drag/swipe state whenever the Tasks tab is hidden
  useEffect(() => {
    if (active) return;
    if (dragTasks) cancelDrag();
    if (swipedTaskId) setSwipedTaskId('');
  }, [active, dragTasks, swipedTaskId, cancelDrag]);

  const endDrag = useCallback(
    (pageX: number, pageY: number, payloadTasks: MobileTaskSummary[]) => {
      const hit = hitTestStation(pageX, pageY) || hoverStationRef.current;
      setDragTasks(null);
      setHoverStationId(null);
      hoverStationRef.current = null;
      if ((typeof online === 'undefined' || online) && hit && payloadTasks.length > 0) {
        Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
        onDispatchTasks(payloadTasks, hit);
        exitSelectMode();
      }
    },
    [online, hitTestStation, onDispatchTasks, exitSelectMode],
  );

  const headerHostName =
    (host?.hostId
      ? resolvePeerHostName(host.hostId, syncSpace?.peers, host.hostName, syncSpace?.memberAliases)
      : host?.hostName) || '未配对电脑';
  const headerSpaceCount = useMemo(() => {
    const spaceId = (syncSpace?.spaceId || host?.spaceId || '').trim();
    if (!spaceId) return null;
    const peers = syncSpace?.peers && syncSpace.peers.length > 0 ? syncSpace.peers : null;
    if (peers && peers.length > 1) {
      const onlineCount = peers.filter(p =>
        p.hostId === host?.hostId ? conn.state === 'connected' : Boolean(p.online),
      ).length;
      return { onlineCount, totalCount: peers.length };
    }
    const members = (spaceHosts || []).filter(h => h.spaceId === spaceId);
    if (members.length > 1) {
      const onlineCount = members.filter(h =>
        h.hostId === host?.hostId ? conn.state === 'connected' : Boolean(h.online),
      ).length;
      return { onlineCount, totalCount: members.length };
    }
    return null;
  }, [syncSpace, spaceHosts, host, conn.state]);

  const dotColor =
    conn.state === 'connected'
      ? theme.ok
      : conn.state === 'connecting'
        ? theme.warn
        : offlineMailboxMode
          ? theme.accent
          : theme.text3;
  const routeLabel =
    conn.state === 'connected' && conn.routeKind
      ? ROUTE_SHORT[conn.routeKind] || ''
      : conn.state === 'connecting'
        ? '连接中'
        : offlineMailboxMode
          ? '离线信箱'
          : conn.state === 'offline'
            ? '离线'
            : '';
  const routeColor =
    conn.state === 'connecting'
      ? theme.warn
      : !online && offlineMailboxMode
        ? theme.accent
        : theme.text3;
  const canMutate = online || Boolean(offlineMailboxMode) || Boolean(host);
  const canQuickCreate = canMutate;
  const isMultiMode = selectMode || selectedIds.size > 0;
  const isDragging = Boolean(dragTasks);
  const hasReadyStations = readyStations.length > 0;
  const hasQuery = query.trim().length > 0;

  const swipedTaskIdRef = useRef(swipedTaskId);
  swipedTaskIdRef.current = swipedTaskId;
  const canMutateRef = useRef(canMutate);
  canMutateRef.current = canMutate;
  const isMultiModeRef = useRef(isMultiMode);
  isMultiModeRef.current = isMultiMode;
  const selectedIdsRef = useRef(selectedIds);
  selectedIdsRef.current = selectedIds;
  const selectedTaskListRef = useRef(selectedTaskList);
  selectedTaskListRef.current = selectedTaskList;

  const handleScrollBeginDrag = useCallback(() => {
    if (swipedTaskIdRef.current) setSwipedTaskId('');
  }, []);

  const handleSwipeOpen = useCallback((taskId: string) => {
    setSwipedTaskId(taskId);
  }, []);

  const handleSwipeClose = useCallback((taskId: string) => {
    setSwipedTaskId(prev => (prev === taskId ? '' : prev));
  }, []);

  const handleRowPress = useCallback(
    (task: MobileTaskSummary) => {
      if (swipedTaskIdRef.current) {
        setSwipedTaskId('');
        return;
      }
      Haptics.selectionAsync().catch(() => {});
      if (isMultiModeRef.current) {
        toggleSelect(task.id);
      } else {
        Keyboard.dismiss();
        onSelectTask(task);
      }
    },
    [toggleSelect, onSelectTask],
  );

  const handleRowLongPress = useCallback((taskId: string) => {
    if (!canMutateRef.current) return;
    Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Medium).catch(() => {});
    setSelectMode(true);
    setSelectedIds(prev => {
      if (prev.has(taskId)) return prev;
      const next = new Set(prev);
      next.add(taskId);
      return next;
    });
  }, []);

  const handlePostponeOverdue = useCallback(
    (overdueIds: string[], scopeLabel?: string) => {
      if (!onPostponeTasks || postponingOverdueRef.current || overdueIds.length === 0) return;
      postponingOverdueRef.current = true;
      Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light).catch(() => {});
      setPostponingBatch(true);
      void (async () => {
        try {
          await onPostponeTasks(overdueIds, scopeLabel || '已逾期');
        } catch {
          // Caller handles user-facing error reporting
        } finally {
          postponingOverdueRef.current = false;
          if (mountedRef.current) setPostponingBatch(false);
        }
      })();
    },
    [onPostponeTasks],
  );

  const handlePostponeSingle = useCallback(
    (taskId: string) => {
      if (!onPostponeTasks || !taskId || postponingIdsRef.current.has(taskId)) return;
      postponingIdsRef.current.add(taskId);
      void (async () => {
        try {
          await onPostponeTasks([taskId]);
        } catch {
          // Caller handles user-facing error reporting
        } finally {
          postponingIdsRef.current.delete(taskId);
        }
      })();
    },
    [onPostponeTasks],
  );

  const handleBatchSetDue = useCallback(
    async (targetDate: string) => {
      if (!onBatchSetDue || batchBusyRef.current) return;
      const ids = selectedTaskListRef.current.map(t => t.id);
      if (ids.length === 0) return;
      batchBusyRef.current = true;
      Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light).catch(() => {});
      setBatchBusy(true);
      try {
        await onBatchSetDue(ids, targetDate);
        if (mountedRef.current) exitSelectMode();
      } catch {
        // Caller handles user-facing error alerts
      } finally {
        batchBusyRef.current = false;
        if (mountedRef.current) setBatchBusy(false);
      }
    },
    [onBatchSetDue, exitSelectMode],
  );

  const handleBatchComplete = useCallback(() => {
    if (!onBatchCompleteTasks || batchBusyRef.current) return;
    const ids = selectedTaskListRef.current.map(t => t.id);
    if (ids.length === 0) return;
    batchBusyRef.current = true;
    let settled = false;
    const releaseOnCancel = () => {
      if (settled) return;
      settled = true;
      batchBusyRef.current = false;
    };
    Alert.alert(
      '批量标记完成',
      `确认将选中的 ${ids.length} 项任务移入已完成？`,
      [
        { text: '取消', style: 'cancel', onPress: releaseOnCancel },
        {
          text: '标记完成',
          onPress: () => {
            if (settled) return;
            settled = true;
            void (async () => {
              Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
              if (mountedRef.current) setBatchBusy(true);
              try {
                await onBatchCompleteTasks(ids);
                if (mountedRef.current) exitSelectMode();
              } catch {
                // Caller handles user-facing error alerts
              } finally {
                batchBusyRef.current = false;
                if (mountedRef.current) setBatchBusy(false);
              }
            })();
          },
        },
      ],
      { cancelable: true, onDismiss: releaseOnCancel },
    );
  }, [onBatchCompleteTasks, exitSelectMode]);

  const handleBatchSetPriority = useCallback(
    async (priority: number) => {
      if (!onBatchSetPriority || batchBusyRef.current) return;
      const ids = selectedTaskListRef.current.map(t => t.id);
      if (ids.length === 0) return;
      batchBusyRef.current = true;
      setBatchPrioSheetOpen(false);
      Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light).catch(() => {});
      setBatchBusy(true);
      try {
        await onBatchSetPriority(ids, priority);
        if (mountedRef.current) exitSelectMode();
      } catch {
        // Caller handles user-facing error alerts
      } finally {
        batchBusyRef.current = false;
        if (mountedRef.current) setBatchBusy(false);
      }
    },
    [onBatchSetPriority, exitSelectMode],
  );

  const handleDispatchFromRow = useCallback(
    (task: MobileTaskSummary) => {
      const sel = selectedTaskListRef.current;
      const payload = selectedIdsRef.current.has(task.id) && sel.length > 1 ? sel : [task];
      onDispatchTasks(payload);
    },
    [onDispatchTasks],
  );

  const handleDragStartFromRow = useCallback(
    (task: MobileTaskSummary, x: number, y: number) => {
      const sel = selectedTaskListRef.current;
      const payload = selectedIdsRef.current.has(task.id) && sel.length > 1 ? sel : [task];
      startDrag(payload, x, y);
    },
    [startDrag],
  );

  const handleDragEndFromRow = useCallback(
    (x: number, y: number, task: MobileTaskSummary) => {
      const sel = selectedTaskListRef.current;
      const payload = selectedIdsRef.current.has(task.id) && sel.length > 1 ? sel : [task];
      endDrag(x, y, payload);
    },
    [endDrag],
  );

  const handleResetFilters = useCallback(() => {
    setFilterState({ ...DEFAULT_TASK_FILTER_STATE });
  }, []);

  const handleClearSearch = useCallback(() => {
    setQuery('');
  }, []);

  const listContentContainerStyle = useMemo(
    () => [
      styles.list,
      { paddingBottom: listBottomPadding },
      isSplitSelect && styles.listWithLeftRail,
    ],
    [listBottomPadding, isSplitSelect],
  );

  const listEmptyComponent = useMemo(
    () => (
      <GlassSurface theme={theme} blur={false} radius={RADIUS.lg} style={styles.emptyCard}>
        <View style={styles.emptyInner}>
          <View style={[styles.emptyIcon, { backgroundColor: theme.sub }]}>
            <Ionicons name="checkmark-done-outline" size={24} color={theme.text3} />
          </View>
          <Text style={[styles.emptyTitle, { color: theme.text2 }]}>
            {hasQuery && activeFilterCount > 0
              ? '当前搜索和筛选条件下暂无匹配任务'
              : hasQuery
                ? '没有找到匹配的任务'
                : activeFilterCount > 0
                  ? '当前筛选条件下暂无匹配任务'
                  : filter === 'done'
                    ? '暂无已完成记录'
                    : filter === 'shelved'
                      ? '暂无已搁置任务'
                      : '当前范围暂无任务'}
          </Text>
          {(hasQuery || activeFilterCount > 0) && (
            <View style={{ flexDirection: 'row', alignItems: 'center', justifyContent: 'center', flexWrap: 'wrap', gap: 8 }}>
              {hasQuery && (
                <Pressable
                  onPress={handleClearSearch}
                  style={[
                    styles.emptyResetBtn,
                    { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder },
                  ]}
                >
                  <Text style={{ color: theme.accent, fontSize: 12.5, fontWeight: '600' }}>清空搜索</Text>
                </Pressable>
              )}
              {activeFilterCount > 0 && (
                <Pressable
                  onPress={handleResetFilters}
                  style={[
                    styles.emptyResetBtn,
                    { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder },
                  ]}
                >
                  <Text style={{ color: theme.accent, fontSize: 12.5, fontWeight: '600' }}>重置筛选条件</Text>
                </Pressable>
              )}
            </View>
          )}
        </View>
      </GlassSurface>
    ),
    [theme, filter, activeFilterCount, hasQuery, handleClearSearch, handleResetFilters],
  );

  const renderTaskRow = useCallback(
    ({ item: row }: { item: TaskListRow }) => {
      if (row.type === 'section') {
        const showPostpone = Boolean(
          row.overdueIds &&
            row.overdueIds.length > 0 &&
            canMutate &&
            onPostponeTasks &&
            !isMultiMode,
        );
        return (
          <TaskSectionHeaderRow
            row={row}
            theme={theme}
            showPostpone={showPostpone}
            postponingBatch={postponingBatch}
            onToggleCollapse={toggleSectionCollapse}
            onPostponeOverdue={handlePostponeOverdue}
          />
        );
      }

      const item = row.task;
      const isSelected = selectedIds.has(item.id);
      const dateChip = taskMeta.byId.get(item.id)?.dateChip ?? formatTaskDateChip(item, taskMeta.now);
      const activeHostIdLower = (host?.hostId || '').trim().toLowerCase();
      const itemOwnerIdLower = (item.ownerHostId || '').trim().toLowerCase();
      const isPeerOwnerHost = itemOwnerIdLower
        ? Boolean(activeHostIdLower && itemOwnerIdLower !== activeHostIdLower)
        : Boolean(
            item.ownerHostName &&
              headerHostName &&
              item.ownerHostName.trim() !== headerHostName.trim(),
          );
      const ownerBadge = isPeerOwnerHost
        ? resolvePeerHostName(item.ownerHostId, syncSpace?.peers, item.ownerHostName, syncSpace?.memberAliases)
        : '';
      const itemTargetIdLower = (item.targetHostId || '').trim().toLowerCase();
      const isPeerTargetHost = Boolean(
        itemTargetIdLower && (!activeHostIdLower || itemTargetIdLower !== activeHostIdLower),
      );
      const scheduledTargetHostName =
        !ownerBadge && item.scheduledDispatchAt && item.targetHostId
          ? resolvePeerHostName(item.targetHostId, syncSpace?.peers, host, syncSpace?.memberAliases)
          : '';
      const pendingTargetHostName =
        !ownerBadge && !scheduledTargetHostName && isPeerTargetHost && item.targetHostId
          ? resolvePeerHostName(item.targetHostId, syncSpace?.peers, host, syncSpace?.memberAliases)
          : '';
      const hostLabel = scheduledTargetHostName || pendingTargetHostName;
      const hostLabelScheduled = Boolean(scheduledTargetHostName);
      const showDragGrip =
        !isMultiMode && hasReadyStations && (item.status === 'inbox' || item.status === 'failed');
      const multiDragCount = isSelected && selectedTaskList.length > 1 ? selectedTaskList.length : 0;

      return (
        <TaskListRowItem
          task={item}
          theme={theme}
          isSelected={isSelected}
          isSwipedOpen={swipedTaskId === item.id}
          isMultiMode={isMultiMode}
          isSplitSelect={isSplitSelect}
          online={online}
          canMutate={canMutate}
          isDragging={isDragging}
          showDragGrip={showDragGrip}
          multiDragCount={multiDragCount}
          dateChip={dateChip}
          ownerBadge={ownerBadge}
          hostLabel={hostLabel}
          hostLabelScheduled={hostLabelScheduled}
          onSwipeOpen={handleSwipeOpen}
          onSwipeClose={handleSwipeClose}
          onPressTask={handleRowPress}
          onLongPressTask={handleRowLongPress}
          onQuickCloseTask={onQuickCloseTask}
          onQuickReopenTask={onQuickReopenTask}
          onQuickToggleShelve={onQuickToggleShelve}
          onQuickTogglePin={onQuickTogglePin}
          onQuickToggleStar={onQuickToggleStar}
          onPostponeTask={onPostponeTasks ? handlePostponeSingle : undefined}
          onDispatchTask={handleDispatchFromRow}
          onDragStartTask={handleDragStartFromRow}
          onDragMove={moveDrag}
          onDragEndTask={handleDragEndFromRow}
          onDragCancel={cancelDrag}
        />
      );
    },
    [
      canMutate,
      onPostponeTasks,
      isMultiMode,
      theme,
      postponingBatch,
      toggleSectionCollapse,
      handlePostponeOverdue,
      selectedIds,
      taskMeta,
      syncSpace?.peers,
      syncSpace?.memberAliases,
      host,
      headerHostName,
      hasReadyStations,
      selectedTaskList.length,
      swipedTaskId,
      isSplitSelect,
      online,
      isDragging,
      handleSwipeOpen,
      handleSwipeClose,
      handleRowPress,
      handleRowLongPress,
      onQuickCloseTask,
      onQuickReopenTask,
      onQuickToggleShelve,
      onQuickTogglePin,
      onQuickToggleStar,
      handlePostponeSingle,
      handleDispatchFromRow,
      handleDragStartFromRow,
      moveDrag,
      handleDragEndFromRow,
      cancelDrag,
    ],
  );

  return (
    <View
      ref={r => {
        rootRef.current = r;
      }}
      style={styles.root}
    >
      {/* Header Row (All controls neatly aligned in 1 single row) */}
      <View style={styles.header}>
        <View style={styles.hostSlot}>
          <Pressable
            hitSlop={6}
            onPress={() => {
              Haptics.selectionAsync().catch(() => {});
              onOpenHostSwitcher();
            }}
            style={styles.hostWrap}
          >
            <GlassSurface
              theme={theme}
              strong
              blur={false}
              radius={RADIUS.pill}
              style={styles.hostPillSurface}
              contentStyle={styles.hostPillContent}
            >
              <View style={styles.hostPillInner}>
                <Animated.View style={[styles.dot, { backgroundColor: dotColor, opacity: dotPulse }]} />
                <Text
                  style={[styles.hostName, { color: theme.text1 }]}
                  numberOfLines={1}
                  ellipsizeMode="tail"
                >
                  {headerHostName}
                </Text>
                {headerSpaceCount ? (
                  <View
                    accessibilityLabel={`空间 ${headerSpaceCount.onlineCount}/${headerSpaceCount.totalCount} 台在线`}
                    style={[
                      styles.spaceCountPill,
                      {
                        backgroundColor:
                          headerSpaceCount.onlineCount > 0 ? theme.accentSoft : theme.sub,
                      },
                    ]}
                  >
                    <Text
                      style={[
                        styles.spaceCountText,
                        { color: headerSpaceCount.onlineCount > 0 ? theme.accent : theme.text3 },
                      ]}
                      numberOfLines={1}
                    >
                      {`${headerSpaceCount.onlineCount}/${headerSpaceCount.totalCount}`}
                    </Text>
                  </View>
                ) : null}
                {routeLabel ? (
                  <Text style={[styles.routeBadge, { color: routeColor }]} numberOfLines={1}>
                    {headerSpaceCount ? `· ${routeLabel}` : routeLabel}
                  </Text>
                ) : null}
                <Ionicons name="chevron-down" size={12.5} color={theme.text3} style={styles.hostChevron} />
              </View>
            </GlassSurface>
          </Pressable>
        </View>

        <View style={styles.hdActions}>
          <Pressable
            accessibilityLabel="搜索任务"
            hitSlop={6}
            onPress={() => {
              Haptics.selectionAsync().catch(() => {});
              if (searchOpen && !query) {
                setSearchOpen(false);
              } else if (searchOpen && query) {
                setQuery('');
                setSearchOpen(false);
              } else {
                setSearchOpen(true);
                scheduleUiTimer(() => searchInputRef.current?.focus(), 60);
              }
            }}
          >
            <GlassSurface
              theme={theme}
              blur={false}
              bordered={Boolean(searchOpen || query)}
              radius={RADIUS.pill}
              style={
                searchOpen || query
                  ? { borderColor: theme.accentBorder, backgroundColor: theme.accentSoft }
                  : { backgroundColor: theme.sub }
              }
            >
              <View style={styles.iconPillInner}>
                <Ionicons
                  name="search-outline"
                  size={15}
                  color={searchOpen || query ? theme.accent : theme.text2}
                />
              </View>
            </GlassSurface>
          </Pressable>

          <Pressable
            disabled={!canMutate}
            hitSlop={6}
            onPress={() => {
              Haptics.selectionAsync().catch(() => {});
              if (selectMode) exitSelectMode();
              else setSelectMode(true);
            }}
            style={{ opacity: canMutate ? 1 : 0.4 }}
          >
            <GlassSurface
              theme={theme}
              blur={false}
              bordered={selectMode}
              radius={RADIUS.pill}
              style={
                selectMode
                  ? { borderColor: theme.accentBorder, backgroundColor: theme.accentSoft }
                  : { backgroundColor: theme.sub }
              }
            >
              <View style={styles.syncPillInner}>
                <Ionicons
                  name={selectMode ? 'close' : 'checkbox-outline'}
                  size={14}
                  color={selectMode ? theme.accent : theme.text2}
                />
                <Text style={[styles.syncTxt, { color: selectMode ? theme.accent : theme.text2 }]}>
                  {selectMode ? '退出' : '多选'}
                </Text>
              </View>
            </GlassSurface>
          </Pressable>

          <Pressable
            accessibilityLabel="同步来源"
            disabled={!online || syncingSources}
            hitSlop={6}
            onPress={() => {
              Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light).catch(() => {});
              onSyncSources();
            }}
            style={{ opacity: online ? 1 : 0.4 }}
          >
            <GlassSurface
              theme={theme}
              blur={false}
              bordered={syncingSources}
              radius={RADIUS.pill}
              style={
                syncingSources
                  ? { borderColor: theme.accentBorder, backgroundColor: theme.accentSoft }
                  : { backgroundColor: theme.sub }
              }
            >
              <View style={styles.iconPillInner}>
                {syncingSources ? (
                  <ActivityIndicator size={14} color={theme.accent} />
                ) : (
                  <Ionicons
                    name="sync-outline"
                    size={15}
                    color={theme.text2}
                  />
                )}
              </View>
            </GlassSurface>
          </Pressable>

          <Pressable
            disabled={!canQuickCreate}
            hitSlop={6}
            onPress={() => {
              Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Medium).catch(() => {});
              onOpenQuickCreate();
            }}
            style={[styles.fab, { opacity: canQuickCreate ? 1 : 0.4 }]}
          >
            <LinearGradient
              colors={[theme.accent, theme.accent2]}
              start={{ x: 0, y: 0 }}
              end={{ x: 1, y: 1 }}
              style={[StyleSheet.absoluteFill, { borderRadius: 17 }]}
            />
            <Ionicons name="add" size={20} color={theme.accentFg} />
          </Pressable>
        </View>
      </View>

      {/* Offline Blind Mailbox / Pending Outbox compact status bar */}
      {((!online && offlineMailboxMode) || pendingOutboxCount > 0) && (
        <View style={styles.offlineStatusStrip}>
          {!online && offlineMailboxMode ? (
            <View
              style={[
                styles.offlineModeBadge,
                { backgroundColor: theme.accentSoft },
              ]}
            >
              <Ionicons name="mail-unread-outline" size={13} color={theme.accent} />
              <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '700' }}>
                离线盲信箱模式
              </Text>
              <Text style={{ color: theme.text2, fontSize: 11, flexShrink: 1 }} numberOfLines={1}>
                支持离线编辑与新建
              </Text>
            </View>
          ) : null}
          {pendingOutboxCount > 0 ? (
            <View
              style={[
                styles.outboxBadge,
                { backgroundColor: theme.warnSoft },
              ]}
            >
              <Ionicons name="cloud-upload-outline" size={12.5} color={theme.warn} />
              <Text style={{ color: theme.warn, fontSize: 11, fontWeight: '700' }}>
                待同步 {pendingOutboxCount}
              </Text>
            </View>
          ) : null}
        </View>
      )}

      {/* On-Demand Search Bar */}
      {(searchOpen || query.length > 0) && (
        <View style={styles.searchWrap}>
          <GlassSurface theme={theme} blur={false} radius={RADIUS.md}>
            <View style={styles.searchRow}>
              <Ionicons name="search-outline" size={15} color={theme.text3} />
              <TextInput
                ref={searchInputRef}
                style={[styles.searchInput, { color: theme.text1 }]}
                value={query}
                onChangeText={setQuery}
                placeholder="搜索任务标题 / 仓库 / 来源"
                placeholderTextColor={theme.text3}
                returnKeyType="search"
              />
              {query ? (
                <Pressable onPress={() => setQuery('')} hitSlop={8}>
                  <Ionicons name="close-circle" size={15} color={theme.text3} />
                </Pressable>
              ) : (
                <Pressable
                  onPress={() => {
                    Haptics.selectionAsync().catch(() => {});
                    setSearchOpen(false);
                  }}
                  hitSlop={8}
                >
                  <Text style={{ color: theme.text3, fontSize: 12, fontWeight: '600' }}>收起</Text>
                </Pressable>
              )}
            </View>
          </GlassSurface>
        </View>
      )}

      {/* Sleek Single-Row Compact Control Bar: [Time Scope Dropdown] [Desktop-Aligned Source Pills] [Filter & Sort] */}
      <View style={styles.controlBar}>
        <Pressable
          accessibilityLabel="切换时间范围"
          hitSlop={6}
          onPress={() => {
            Haptics.selectionAsync().catch(() => {});
            setScopeSheetOpen(true);
          }}
          style={[
            styles.scopeDropPill,
            {
              backgroundColor: timeScope !== 'all' ? theme.accentSoft : theme.sub,
              borderWidth: timeScope !== 'all' ? StyleSheet.hairlineWidth : 0,
              borderColor: timeScope !== 'all' ? theme.accentBorder : 'transparent',
            },
          ]}
        >
          <Text
            style={{
              color: timeScope !== 'all' ? theme.accent : theme.text1,
              fontSize: 12,
              fontWeight: '700',
            }}
            numberOfLines={1}
          >
            {activeScopeDef.label}
          </Text>
          <Text
            style={{
              color: timeScope !== 'all' ? theme.accent : theme.text3,
              fontSize: 11,
              fontWeight: '600',
              fontVariant: ['tabular-nums'],
            }}
          >
            {timeCounts[timeScope]}
          </Text>
          <Ionicons
            name="chevron-down"
            size={12}
            color={timeScope !== 'all' ? theme.accent : theme.text3}
          />
        </Pressable>

        <View style={styles.statusScrollWrap}>
          <ScrollView
            horizontal
            showsHorizontalScrollIndicator={false}
            style={styles.statusScrollFlex}
            contentContainerStyle={styles.statusPillScroll}
          >
            {visibleSourcePills.map(src => {
              const active = filterState.source === src.id;
              return (
                <Pressable
                  key={src.id}
                  hitSlop={6}
                  onPress={() => {
                    Haptics.selectionAsync().catch(() => {});
                    if (filter !== 'all') setFilter('all');
                    if (filterState.source === src.id) {
                      listRef.current?.scrollToOffset({ offset: 0, animated: true });
                    } else {
                      setFilterState(prev => ({ ...prev, source: src.id }));
                      listRef.current?.scrollToOffset({ offset: 0, animated: false });
                    }
                  }}
                  style={[
                    styles.statusPill,
                    {
                      backgroundColor: active ? theme.accentSoft : theme.sub,
                      borderWidth: active ? StyleSheet.hairlineWidth : 0,
                      borderColor: active ? theme.accentBorder : 'transparent',
                    },
                  ]}
                >
                  <Text
                    style={{
                      color: active ? theme.accent : theme.text2,
                      fontSize: 12,
                      fontWeight: active ? '700' : '500',
                    }}
                  >
                    {src.label}
                  </Text>
                  <Text
                    style={{
                      color: active ? theme.accent : theme.text3,
                      fontSize: 11,
                      fontWeight: '600',
                      fontVariant: ['tabular-nums'],
                    }}
                  >
                    {src.count}
                  </Text>
                </Pressable>
              );
            })}
          </ScrollView>
        </View>

        <Pressable
          accessibilityLabel="筛选与排序"
          hitSlop={6}
          onPress={() => {
            Haptics.selectionAsync().catch(() => {});
            setFilterSheetOpen(true);
          }}
          style={[
            styles.filterBtn,
            {
              backgroundColor: filterSheetBadgeCount > 0 ? theme.accentSoft : theme.sub,
              borderWidth: filterSheetBadgeCount > 0 ? StyleSheet.hairlineWidth : 0,
              borderColor: filterSheetBadgeCount > 0 ? theme.accentBorder : 'transparent',
            },
          ]}
        >
          <Ionicons
            name="options-outline"
            size={14.5}
            color={filterSheetBadgeCount > 0 ? theme.accent : theme.text2}
          />
          {filterSheetBadgeCount > 0 ? (
            <View style={[styles.filterBadgeDot, { backgroundColor: theme.accent }]}>
              <Text style={{ color: theme.accentFg, fontSize: 9.5, fontWeight: '800' }}>
                {filterSheetBadgeCount}
              </Text>
            </View>
          ) : null}
        </Pressable>
      </View>

      {/* Multi-Select Action Strip (1 crisp row) */}
      {(selectMode || selectedIds.size > 0) && (
        <View style={styles.selBarWrap}>
          <GlassSurface theme={theme} strong blur={false} radius={RADIUS.md} style={{ borderColor: theme.accent }}>
            <View style={styles.selBar}>
              <View style={{ flex: 1, minWidth: 0 }}>
                <Text style={{ color: theme.text1, fontSize: 12.5, fontWeight: '700' }} numberOfLines={1}>
                  {selectedTaskList.length > 0
                    ? `已选 ${selectedTaskList.length} 项 · 下方批量操作或点左侧工位`
                    : '多选模式 · 点选任务进行批量处理或派发'}
                </Text>
              </View>
              <View style={styles.selBarActs}>
                <Pressable
                  onPress={() => {
                    Haptics.selectionAsync().catch(() => {});
                    setSelectedIds(prev =>
                      prev.size === filtered.length ? new Set() : new Set(filtered.map(t => t.id)),
                    );
                  }}
                  hitSlop={6}
                >
                  <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '600' }}>
                    {selectedIds.size === filtered.length && filtered.length > 0 ? '清空' : '全选'}
                  </Text>
                </Pressable>
                {selectedTaskList.length > 0 && (
                  <TaskDragGrip
                    theme={theme}
                    label="拖到左侧"
                    disabled={!online}
                    onDragStart={(x, y) => startDrag(selectedTaskList, x, y)}
                    onDragMove={moveDrag}
                    onDragEnd={(x, y) => endDrag(x, y, selectedTaskList)}
                    onDragCancel={cancelDrag}
                  />
                )}
              </View>
            </View>
          </GlassSurface>
        </View>
      )}

      {/* Portrait Body Area: Full-width smart bucketed list; Vertical Left Station Rail during drag or multi-select */}
      <View style={styles.bodyArea}>
        {/* Task List — ALWAYS keep RefreshControl mounted (never unmount mid-touch on Android!) */}
        <FlatList
          ref={listRef}
          data={bucketed.rows}
          keyExtractor={taskRowKeyExtractor}
          scrollEnabled={!dragTasks}
          onScrollBeginDrag={handleScrollBeginDrag}
          initialNumToRender={8}
          maxToRenderPerBatch={6}
          windowSize={5}
          updateCellsBatchingPeriod={40}
          keyboardShouldPersistTaps="handled"
          contentContainerStyle={listContentContainerStyle}
          showsVerticalScrollIndicator={false}
          refreshControl={
            <RefreshControl
              refreshing={refreshing}
              onRefresh={onRefresh}
              tintColor={theme.accent}
              colors={[theme.accent]}
              progressBackgroundColor={theme.glassBgStrong}
              enabled={!dragTasks && !selectMode}
            />
          }
          ListEmptyComponent={listEmptyComponent}
          renderItem={renderTaskRow}
        />

        {/* Subtle dim scrim while actively dragging; tapping it acts as an escape hatch if a gesture was dropped */}
        {dragTasks && !isSplitSelect && (
          <Pressable
            onPress={cancelDrag}
            style={[
              StyleSheet.absoluteFill,
              {
                backgroundColor: theme.mode === 'dark' ? 'rgba(0,0,0,0.24)' : 'rgba(15,23,42,0.12)',
                zIndex: 15,
              },
            ]}
          />
        )}

        {/* Portrait-Native Vertical Left Agent Station Rail (shows all stations top-to-bottom without horizontal scroll) */}
        {showStationDock && (
          <Animated.View
            style={[
              styles.stationRailWrap,
              {
                width: dragTasks ? 120 : 112,
                bottom: showBatchActionBar
                  ? baseDockBottom + 130
                  : baseDockBottom + 66,
                opacity: railAnim,
                transform: [
                  {
                    translateX: railAnim.interpolate({
                      inputRange: [0, 1],
                      outputRange: [-18, 0],
                    }),
                  },
                ],
              },
            ]}
            onLayout={() => {
              scheduleUiTimer(measureDropTargets, 40);
            }}
          >
            <View
              style={[
                styles.stationRailBacking,
                {
                  borderRadius: RADIUS.xl,
                },
              ]}
            >
              <GlassSurface
                theme={theme}
                strong
                blur={false}
                radius={RADIUS.xl}
                style={{
                  borderColor:
                    dragTasks || selectedTaskList.length > 0 ? theme.accent : theme.glassBorder,
                }}
              >
                <View style={styles.stationRailInner}>
                  <View style={[styles.stationRailHead, { borderBottomColor: theme.border }]}>
                    <Ionicons name="hardware-chip-outline" size={13} color={theme.accent} />
                    <Text
                      style={{ color: theme.text1, fontSize: 11.5, fontWeight: '700', flex: 1 }}
                      numberOfLines={1}
                    >
                      {dragTasks
                        ? `拖入 ${dragTasks.length} 项`
                        : selectedTaskList.length > 0
                          ? `派发 ${selectedTaskList.length} 项`
                          : '智能工位'}
                    </Text>
                  </View>

                  <ScrollView
                    showsVerticalScrollIndicator={false}
                    scrollEnabled={!dragTasks}
                    onScrollEndDrag={() => scheduleUiTimer(measureDropTargets, 40)}
                    onMomentumScrollEnd={() => scheduleUiTimer(measureDropTargets, 40)}
                    contentContainerStyle={styles.stationRailCol}
                  >
                    {readyStations.map(st => {
                      const isHover = hoverStationId === st.id;
                      const runningCnt = runningByStation[st.id] || 0;
                      const canTapDispatch = !dragTasks && selectedTaskList.length > 0;
                      return (
                        <View
                          key={st.id}
                          ref={node => {
                            stationRefs.current[st.id] = node;
                          }}
                          collapsable={false}
                          onLayout={() => {
                            scheduleUiTimer(measureDropTargets, 30);
                          }}
                        >
                          <Pressable
                            disabled={!canTapDispatch}
                            onPress={() => {
                              if (selectedTaskList.length === 0) return;
                              Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Medium).catch(() => {});
                              onDispatchTasks(selectedTaskList, st.id);
                              exitSelectMode();
                            }}
                            style={({ pressed }) => [
                              styles.stationVerticalSlot,
                              {
                                backgroundColor: isHover
                                  ? theme.accent
                                  : pressed && canTapDispatch
                                    ? theme.accentSoft
                                    : theme.sub,
                                borderColor: isHover
                                  ? theme.accent
                                  : canTapDispatch
                                    ? theme.accentSoft
                                    : theme.border,
                                opacity: !dragTasks && !canTapDispatch ? 0.72 : 1,
                                transform: [
                                  { scale: isHover ? 1.04 : 1 },
                                  { translateX: isHover ? 4 : 0 },
                                ],
                              },
                            ]}
                          >
                            <View style={styles.stationSlotTop}>
                              <View
                                style={[
                                  styles.stationLiveDot,
                                  { backgroundColor: isHover ? theme.accentFg : theme.ok },
                                ]}
                              />
                              <Text
                                style={{
                                  color: isHover ? theme.accentFg : theme.text1,
                                  fontSize: 11,
                                  fontWeight: '700',
                                  flex: 1,
                                }}
                                numberOfLines={1}
                              >
                                {st.name}
                              </Text>
                            </View>
                            {isHover ? (
                              <Text
                                style={{
                                  color: theme.accentFg,
                                  fontSize: 10,
                                  fontWeight: '700',
                                  marginTop: 2,
                                }}
                                numberOfLines={1}
                              >
                                松手立即派发
                              </Text>
                            ) : runningCnt > 0 ? (
                              <Text
                                style={{
                                  color: theme.accent,
                                  fontSize: 10,
                                  fontWeight: '600',
                                  marginTop: 2,
                                }}
                                numberOfLines={1}
                              >
                                运行中 {runningCnt}
                              </Text>
                            ) : st.defaultModel ? (
                              <Text
                                style={{
                                  color: theme.text3,
                                  fontSize: 9.5,
                                  marginTop: 2,
                                }}
                                numberOfLines={1}
                              >
                                {st.defaultModel}
                              </Text>
                            ) : null}
                          </Pressable>
                        </View>
                      );
                    })}
                  </ScrollView>
                </View>
              </GlassSurface>
            </View>
          </Animated.View>
        )}

        {/* Floating Multi-Select Batch Action Bar — cleanly docked above FloatingTabDock, never overlapping left station rail */}
        {showBatchActionBar && (
          <View
            style={[
              styles.batchBarWrap,
              { bottom: baseDockBottom + 64 },
            ]}
            pointerEvents="box-none"
          >
            <GlassSurface
              theme={theme}
              strong
              radius={RADIUS.xl}
              style={{
                borderColor: theme.accentBorder,
              }}
            >
              <View style={[styles.batchBarRow, { opacity: batchBusy ? 0.6 : 1 }]}>
                <Pressable
                  disabled={!online || batchBusy}
                  onPress={() => {
                    if (batchBusyRef.current) return;
                    Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light).catch(() => {});
                    const targets = [...selectedTaskList];
                    exitSelectMode();
                    onDispatchTasks(targets);
                  }}
                  style={[styles.batchBtn, { backgroundColor: theme.accentSoft, opacity: online ? 1 : 0.4 }]}
                >
                  <Ionicons name="paper-plane-outline" size={15} color={theme.accent} />
                  <Text style={[styles.batchBtnTxt, { color: theme.accent }]} numberOfLines={1}>
                    派给 AI
                  </Text>
                </Pressable>

                <Pressable
                  disabled={!canMutate || batchBusy || !onBatchSetDue}
                  onPress={() => {
                    void handleBatchSetDue(formatYmdLocal(new Date()));
                  }}
                  style={[styles.batchBtn, { backgroundColor: theme.sub }]}
                >
                  <Ionicons name="today-outline" size={15} color={theme.text1} />
                  <Text style={[styles.batchBtnTxt, { color: theme.text1 }]} numberOfLines={1}>
                    今天
                  </Text>
                </Pressable>

                <Pressable
                  disabled={!canMutate || batchBusy || !onBatchSetDue}
                  onPress={() => {
                    void handleBatchSetDue(formatYmdLocal(addDaysLocalDate(new Date(), 1)));
                  }}
                  style={[styles.batchBtn, { backgroundColor: theme.sub }]}
                >
                  <Ionicons name="calendar-outline" size={15} color={theme.text1} />
                  <Text style={[styles.batchBtnTxt, { color: theme.text1 }]} numberOfLines={1}>
                    明天
                  </Text>
                </Pressable>

                <Pressable
                  disabled={!canMutate || batchBusy || !onBatchSetPriority}
                  onPress={() => {
                    if (batchBusyRef.current) return;
                    Haptics.selectionAsync().catch(() => {});
                    setBatchPrioSheetOpen(true);
                  }}
                  style={[styles.batchBtn, { backgroundColor: theme.sub }]}
                >
                  <Ionicons name="flag-outline" size={15} color={theme.warn} />
                  <Text style={[styles.batchBtnTxt, { color: theme.text1 }]} numberOfLines={1}>
                    优先级
                  </Text>
                </Pressable>

                <Pressable
                  disabled={!canMutate || batchBusy || !onBatchCompleteTasks}
                  onPress={handleBatchComplete}
                  style={[styles.batchBtn, { backgroundColor: theme.okSoft }]}
                >
                  <Ionicons name="checkmark-done-outline" size={15} color={theme.ok} />
                  <Text style={[styles.batchBtnTxt, { color: theme.ok }]} numberOfLines={1}>
                    完成
                  </Text>
                </Pressable>
              </View>
            </GlassSurface>
          </View>
        )}
      </View>

      {/* Time Scope Picker Sheet */}
      <BottomSheet
        visible={scopeSheetOpen}
        title="时间范围"
        theme={theme}
        onClose={() => setScopeSheetOpen(false)}
      >
        <View style={{ gap: 8, paddingBottom: 8 }}>
          {TIME_SCOPE_OPTIONS.map(opt => {
            const active = timeScope === opt.id;
            const iconName: keyof typeof Ionicons.glyphMap =
              opt.id === 'today'
                ? 'today-outline'
                : opt.id === 'tomorrow'
                  ? 'sunny-outline'
                  : opt.id === 'week'
                    ? 'calendar-outline'
                    : 'albums-outline';
            return (
              <Pressable
                key={opt.id}
                onPress={() => {
                  Haptics.selectionAsync().catch(() => {});
                  setTimeScope(opt.id);
                  setScopeSheetOpen(false);
                  listRef.current?.scrollToOffset({ offset: 0, animated: false });
                }}
                style={[
                  styles.sheetOptRow,
                  {
                    backgroundColor: active ? theme.accentSoft : theme.sub,
                    borderWidth: active ? StyleSheet.hairlineWidth : 0,
                    borderColor: active ? theme.accentBorder : 'transparent',
                  },
                ]}
              >
                <Ionicons name={iconName} size={17} color={active ? theme.accent : theme.text2} />
                <Text
                  style={{
                    flex: 1,
                    color: active ? theme.accent : theme.text1,
                    fontSize: 14,
                    fontWeight: active ? '700' : '600',
                  }}
                >
                  {opt.label}
                </Text>
                <Text
                  style={{
                    color: active ? theme.accent : theme.text3,
                    fontSize: 13,
                    fontWeight: '700',
                    fontVariant: ['tabular-nums'],
                  }}
                >
                  {timeCounts[opt.id]}
                </Text>
                {active ? <Ionicons name="checkmark-circle" size={18} color={theme.accent} /> : null}
              </Pressable>
            );
          })}
        </View>
      </BottomSheet>

      {/* Unified Filter & Sort Bottom Sheet */}
      <BottomSheet
        visible={filterSheetOpen}
        title="筛选与排序"
        theme={theme}
        onClose={() => setFilterSheetOpen(false)}
      >
        <ScrollView showsVerticalScrollIndicator={false} style={{ maxHeight: 460 }}>
          <View style={{ gap: 16, paddingBottom: 12 }}>
            {/* Sort Section */}
            <View style={{ gap: 8 }}>
              <View style={styles.sheetSecHead}>
                <Text style={[styles.sheetSecLbl, { color: theme.text2 }]}>排序方式</Text>
                <Pressable
                  onPress={() => {
                    Haptics.selectionAsync().catch(() => {});
                    setFilterState(prev => ({
                      ...prev,
                      sortOrder: prev.sortOrder === 'desc' ? 'asc' : 'desc',
                    }));
                  }}
                  style={[
                    styles.sortDirPill,
                    { backgroundColor: theme.accentSoft },
                  ]}
                >
                  <Ionicons
                    name={filterState.sortOrder === 'desc' ? 'arrow-down' : 'arrow-up'}
                    size={12.5}
                    color={theme.accent}
                  />
                  <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '700' }}>
                    {filterState.sortOrder === 'desc' ? '降序' : '升序'}
                  </Text>
                </Pressable>
              </View>
              <View style={styles.sheetChipGrid}>
                {SORT_FIELD_OPTIONS.map(opt => {
                  const active = filterState.sortBy === opt.id;
                  return (
                    <Pressable
                      key={opt.id}
                      onPress={() => {
                        Haptics.selectionAsync().catch(() => {});
                        setFilterState(prev => {
                          const defaultOrder: SortOrder = opt.id === 'due' || opt.id === 'title' ? 'asc' : 'desc';
                          return {
                            ...prev,
                            sortBy: opt.id,
                            sortOrder: prev.sortBy === opt.id ? prev.sortOrder : defaultOrder,
                          };
                        });
                      }}
                      style={[
                        styles.sheetChip,
                        {
                          backgroundColor: active ? theme.accentSoft : theme.sub,
                          borderWidth: active ? StyleSheet.hairlineWidth : 0,
                          borderColor: active ? theme.accentBorder : 'transparent',
                        },
                      ]}
                    >
                      <Text
                        style={{
                          color: active ? theme.accent : theme.text2,
                          fontSize: 12.5,
                          fontWeight: active ? '700' : '500',
                        }}
                      >
                        {opt.label}
                      </Text>
                    </Pressable>
                  );
                })}
              </View>
              <Text style={{ color: theme.text3, fontSize: 11 }}>
                置顶任务始终排在对应分组最前
              </Text>
            </View>

            {/* Source Section */}
            <View style={{ gap: 8 }}>
              <Text style={[styles.sheetSecLbl, { color: theme.text2 }]}>任务来源</Text>
              <View style={styles.sheetChipGrid}>
                {SOURCE_FILTER_OPTIONS.map(opt => {
                  const active = filterState.source === opt.id;
                  return (
                    <Pressable
                      key={opt.id}
                      onPress={() => {
                        Haptics.selectionAsync().catch(() => {});
                        setFilterState(prev => ({ ...prev, source: opt.id }));
                      }}
                      style={[
                        styles.sheetChip,
                        {
                          backgroundColor: active ? theme.accentSoft : theme.sub,
                          borderWidth: active ? StyleSheet.hairlineWidth : 0,
                          borderColor: active ? theme.accentBorder : 'transparent',
                        },
                      ]}
                    >
                      <Text
                        style={{
                          color: active ? theme.accent : theme.text2,
                          fontSize: 12.5,
                          fontWeight: active ? '700' : '500',
                        }}
                      >
                        {opt.label}
                      </Text>
                    </Pressable>
                  );
                })}
              </View>
            </View>

            {/* Priority Section */}
            <View style={{ gap: 8 }}>
              <Text style={[styles.sheetSecLbl, { color: theme.text2 }]}>优先级</Text>
              <View style={styles.sheetChipGrid}>
                {PRIORITY_FILTER_OPTIONS.map(opt => {
                  const active = filterState.priority === opt.val;
                  const pal = resolvePriorityPalette(opt.tone, theme);
                  return (
                    <Pressable
                      key={String(opt.val)}
                      onPress={() => {
                        Haptics.selectionAsync().catch(() => {});
                        setFilterState(prev => ({ ...prev, priority: opt.val }));
                      }}
                      style={[
                        styles.sheetChip,
                        {
                          backgroundColor: active ? (pal ? pal.softBg : theme.accentSoft) : theme.sub,
                          borderWidth: active ? StyleSheet.hairlineWidth : 0,
                          borderColor: active ? (pal ? pal.border : theme.accentBorder) : 'transparent',
                        },
                      ]}
                    >
                      {pal ? (
                        <View style={[styles.prioMiniDot, { backgroundColor: pal.color }]} />
                      ) : null}
                      <Text
                        style={{
                          color: active ? (pal ? pal.color : theme.accent) : theme.text2,
                          fontSize: 12.5,
                          fontWeight: active ? '700' : '500',
                        }}
                      >
                        {opt.label}
                      </Text>
                    </Pressable>
                  );
                })}
              </View>
            </View>

            {/* Quick Toggles */}
            <View style={{ gap: 8 }}>
              <Text style={[styles.sheetSecLbl, { color: theme.text2 }]}>快捷条件</Text>
              <View style={styles.sheetChipGrid}>
                <Pressable
                  onPress={() => {
                    Haptics.selectionAsync().catch(() => {});
                    setFilterState(prev => ({ ...prev, pinnedOnly: !prev.pinnedOnly }));
                  }}
                  style={[
                    styles.sheetChip,
                    {
                      backgroundColor: filterState.pinnedOnly ? theme.accentSoft : theme.sub,
                      borderWidth: filterState.pinnedOnly ? StyleSheet.hairlineWidth : 0,
                      borderColor: filterState.pinnedOnly ? theme.accentBorder : 'transparent',
                    },
                  ]}
                >
                  <Ionicons
                    name={filterState.pinnedOnly ? 'star' : 'star-outline'}
                    size={13.5}
                    color={filterState.pinnedOnly ? theme.accent : theme.text2}
                  />
                  <Text
                    style={{
                      color: filterState.pinnedOnly ? theme.accent : theme.text2,
                      fontSize: 12.5,
                      fontWeight: filterState.pinnedOnly ? '700' : '500',
                    }}
                  >
                    仅看置顶
                  </Text>
                </Pressable>

                <Pressable
                  onPress={() => {
                    Haptics.selectionAsync().catch(() => {});
                    setFilterState(prev => ({ ...prev, overdueOnly: !prev.overdueOnly }));
                  }}
                  style={[
                    styles.sheetChip,
                    {
                      backgroundColor: filterState.overdueOnly ? theme.errSoft : theme.sub,
                      borderWidth: filterState.overdueOnly ? StyleSheet.hairlineWidth : 0,
                      borderColor: filterState.overdueOnly ? theme.errBorder : 'transparent',
                    },
                  ]}
                >
                  <Ionicons
                    name="time-outline"
                    size={13.5}
                    color={filterState.overdueOnly ? theme.err : theme.text2}
                  />
                  <Text
                    style={{
                      color: filterState.overdueOnly ? theme.err : theme.text2,
                      fontSize: 12.5,
                      fontWeight: filterState.overdueOnly ? '700' : '500',
                    }}
                  >
                    仅看逾期
                  </Text>
                </Pressable>
              </View>
            </View>
          </View>
        </ScrollView>

        <View style={[styles.sheetFootRow, { borderTopColor: theme.border }]}>
          <Pressable
            onPress={() => {
              Haptics.selectionAsync().catch(() => {});
              setFilterState({ ...DEFAULT_TASK_FILTER_STATE });
            }}
            style={[styles.sheetFootReset, { backgroundColor: theme.sub }]}
          >
            <Text style={{ color: theme.text2, fontSize: 13.5, fontWeight: '600' }}>重置筛选</Text>
          </Pressable>
          <Pressable
            onPress={() => setFilterSheetOpen(false)}
            style={[styles.sheetFootDone, { backgroundColor: theme.accent }]}
          >
            <Text style={{ color: theme.accentFg, fontSize: 13.5, fontWeight: '700' }}>完成</Text>
          </Pressable>
        </View>
      </BottomSheet>

      {/* Batch Priority Picker Sheet */}
      <BottomSheet
        visible={batchPrioSheetOpen}
        title={`批量设置优先级（${selectedTaskList.length} 项）`}
        theme={theme}
        onClose={() => setBatchPrioSheetOpen(false)}
      >
        <View style={{ gap: 8, paddingBottom: 8 }}>
          {BATCH_PRIORITY_OPTIONS.map(opt => {
            const pal = resolvePriorityPalette(opt.tone, theme)!;
            return (
              <Pressable
                key={opt.val}
                disabled={batchBusy}
                onPress={() => {
                  void handleBatchSetPriority(opt.val);
                }}
                style={[
                  styles.sheetOptRow,
                  { backgroundColor: theme.sub },
                ]}
              >
                <View style={[styles.prioMiniDot, { backgroundColor: pal.color, width: 10, height: 10, borderRadius: 5 }]} />
                <Text style={{ flex: 1, color: theme.text1, fontSize: 14, fontWeight: '600' }}>
                  {opt.label}
                </Text>
                <Ionicons name="chevron-forward" size={15} color={theme.text3} />
              </Pressable>
            );
          })}
        </View>
      </BottomSheet>

      {/* Floating Drag Ghost Badge — driven by Animated.ValueXY for zero React re-renders during drag */}
      {dragTasks && (() => {
        const hoverStation = hoverStationId
          ? readyStations.find(s => s.id === hoverStationId)
          : null;
        return (
          <Animated.View
            pointerEvents="none"
            style={[
              styles.dragGhost,
              {
                left: 0,
                top: 0,
                transform: dragXY.getTranslateTransform(),
                backgroundColor: theme.glassBgStrong,
                borderColor: hoverStation ? theme.ok : theme.accent,
              },
            ]}
          >
            <Ionicons
              name={hoverStation ? 'checkmark-circle' : 'paper-plane'}
              size={14}
              color={hoverStation ? theme.ok : theme.accent}
            />
            <Text
              style={{ color: theme.text1, fontSize: 12.5, fontWeight: '700', maxWidth: 145 }}
              numberOfLines={1}
            >
              {hoverStation
                ? `→ ${hoverStation.name}`
                : dragTasks.length > 1
                  ? `派发 ${dragTasks.length} 个任务`
                  : dragTasks[0].title}
            </Text>
          </Animated.View>
        );
      })()}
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
    gap: 8,
  },
  hostSlot: {
    flex: 1,
    minWidth: 0,
    flexDirection: 'row',
    alignItems: 'center',
  },
  hostWrap: { maxWidth: '100%', flexShrink: 1 },
  hostPillSurface: { maxWidth: '100%' },
  hostPillContent: { minWidth: 0 },
  hostPillInner: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    paddingLeft: 10,
    paddingRight: 8,
    height: 34,
    minWidth: 0,
  },
  dot: {
    width: 6.5,
    height: 6.5,
    borderRadius: 3.5,
    flexShrink: 0,
  },
  hostName: {
    flexShrink: 1,
    minWidth: 0,
    fontSize: 13.5,
    fontWeight: '700',
    letterSpacing: -0.2,
  },
  spaceCountPill: {
    flexShrink: 0,
    paddingHorizontal: 5,
    paddingVertical: 1,
    borderRadius: RADIUS.pill,
  },
  spaceCountText: {
    fontSize: 10.5,
    fontWeight: '700',
    fontVariant: ['tabular-nums'],
  },
  routeBadge: {
    fontSize: 11,
    fontWeight: '500',
    flexShrink: 0,
  },
  hostChevron: { flexShrink: 0 },
  hdActions: { flexDirection: 'row', alignItems: 'center', gap: 6, flexShrink: 0 },
  iconPillInner: {
    width: 34,
    height: 34,
    alignItems: 'center',
    justifyContent: 'center',
  },
  syncPillInner: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 10,
    height: 34,
  },
  syncTxt: { fontSize: 12, fontWeight: '600' },
  fab: {
    width: 34,
    height: 34,
    borderRadius: 17,
    alignItems: 'center',
    justifyContent: 'center',
  },
  searchWrap: { paddingHorizontal: 16, marginBottom: 10 },
  searchRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingHorizontal: 13,
    height: 40,
  },
  searchInput: { flex: 1, fontSize: 13.5, paddingVertical: 0 },
  tabsWrap: {
    paddingHorizontal: 16,
    marginBottom: 10,
  },
  segTrack: {
    flexDirection: 'row',
    alignItems: 'center',
    borderRadius: RADIUS.lg,
    borderWidth: StyleSheet.hairlineWidth,
    padding: 3,
    gap: 2,
  },
  segItem: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 4,
    paddingHorizontal: 4,
    paddingVertical: 7,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
  },
  selBarWrap: {
    paddingHorizontal: 16,
    marginBottom: 10,
  },
  selBar: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    paddingHorizontal: 12,
    paddingVertical: 8,
  },
  selBarActs: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 10,
  },
  bodyArea: {
    flex: 1,
    position: 'relative',
  },
  list: {
    paddingHorizontal: 16,
    paddingTop: 2,
    paddingBottom: 168,
    gap: 10,
  },
  listWithLeftRail: {
    paddingLeft: 126,
    paddingRight: 14,
  },
  emptyCard: { marginTop: 24 },
  emptyInner: {
    paddingVertical: 42,
    paddingHorizontal: 20,
    alignItems: 'center',
    gap: 12,
  },
  emptyIcon: {
    width: 48,
    height: 48,
    borderRadius: 24,
    alignItems: 'center',
    justifyContent: 'center',
  },
  emptyTitle: { fontSize: 14, fontWeight: '500' },
  cardInner: { paddingHorizontal: 14, paddingVertical: 13, gap: 8 },
  cardTitleRow: {
    flexDirection: 'row',
    alignItems: 'flex-start',
    gap: 8,
  },
  cardTitle: {
    flex: 1,
    fontSize: 15.5,
    fontWeight: '700',
    lineHeight: 21,
    letterSpacing: -0.2,
  },
  badge: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4.5,
    paddingHorizontal: 8,
    paddingVertical: 3,
    borderRadius: RADIUS.pill,
    flexShrink: 0,
    marginTop: 1,
  },
  badgeDot: { width: 5, height: 5, borderRadius: 3 },
  cardMetaRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 8,
  },
  metaQuietWrap: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    flex: 1,
    minWidth: 0,
  },
  metaQuietTxt: {
    fontSize: 12,
    flexShrink: 1,
  },
  metaPillsRight: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    flexShrink: 0,
  },
  metaChip: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 3.5,
    paddingHorizontal: 7,
    paddingVertical: 2.5,
    borderRadius: RADIUS.pill,
  },
  metaChipTxt: { fontSize: 11, fontWeight: '500' },
  offlineStatusStrip: {
    flexDirection: 'row',
    alignItems: 'center',
    flexWrap: 'wrap',
    gap: 6,
    paddingHorizontal: 16,
    paddingBottom: 6,
  },
  offlineModeBadge: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    paddingHorizontal: 10,
    paddingVertical: 5,
    borderRadius: RADIUS.pill,
    flexShrink: 1,
  },
  outboxBadge: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 9,
    paddingVertical: 5,
    borderRadius: RADIUS.pill,
  },
  postponeChip: {
    paddingHorizontal: 7,
    paddingVertical: 2.5,
    borderRadius: RADIUS.pill,
  },
  overdueBar: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 8,
    paddingHorizontal: 11,
    paddingVertical: 7,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
  },
  overdueBarBtn: {
    paddingHorizontal: 10,
    paddingVertical: 4.5,
    borderRadius: RADIUS.pill,
  },
  cpAlert: {
    flexDirection: 'row',
    alignItems: 'flex-start',
    gap: 7,
    paddingHorizontal: 10,
    paddingVertical: 7,
    borderRadius: RADIUS.sm,
  },
  summary: { fontSize: 13, lineHeight: 19 },
  cardFoot: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 8,
    marginTop: 1,
    paddingTop: 8,
    borderTopWidth: StyleSheet.hairlineWidth,
  },
  stationRow: { flexDirection: 'row', alignItems: 'center', gap: 5, flex: 1, minWidth: 0 },
  cardFootActs: { flexDirection: 'row', alignItems: 'center', gap: 6, flexShrink: 0 },
  dragGrip: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 9,
    paddingVertical: 5,
    borderRadius: RADIUS.pill,
  },
  dragGripSubtle: {
    width: 28,
    height: 26,
    alignItems: 'center',
    justifyContent: 'center',
    borderRadius: RADIUS.pill,
  },
  dispatchPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 10,
    paddingVertical: 5.5,
    borderRadius: RADIUS.pill,
  },
  stationRailWrap: {
    position: 'absolute',
    left: 10,
    top: 2,
    zIndex: 25,
    justifyContent: 'flex-start',
  },
  stationRailBacking: {
    maxHeight: '100%',
    flexShrink: 1,
    shadowColor: '#000',
    shadowOffset: { width: 0, height: 6 },
    shadowOpacity: Platform.OS === 'ios' ? 0.24 : 0,
    shadowRadius: 12,
    elevation: 0,
  },
  stationRailInner: {
    paddingHorizontal: 8,
    paddingVertical: 9,
    gap: 7,
    maxHeight: '100%',
  },
  stationRailHead: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    paddingHorizontal: 2,
    paddingBottom: 6,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  stationRailCol: {
    gap: 6,
    paddingBottom: 2,
  },
  stationVerticalSlot: {
    paddingHorizontal: 8,
    paddingVertical: 8,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    minHeight: 42,
    justifyContent: 'center',
  },
  stationSlotTop: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
  },
  stationLiveDot: {
    width: 6,
    height: 6,
    borderRadius: 3,
  },
  dragGhost: {
    position: 'absolute',
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 13,
    paddingVertical: 9,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
    shadowColor: '#000',
    shadowOffset: { width: 0, height: 4 },
    shadowOpacity: 0.25,
    shadowRadius: 8,
    elevation: 10,
    zIndex: 99,
  },
  swipeWrap: {
    position: 'relative',
    overflow: 'hidden',
    borderRadius: RADIUS.lg,
  },
  swipeActionsRow: {
    position: 'absolute',
    right: 0,
    top: 2,
    bottom: 2,
    flexDirection: 'row',
    alignItems: 'stretch',
    justifyContent: 'flex-end',
    gap: 6,
    paddingLeft: 6,
  },
  swipeActionBtn: {
    width: 58,
    borderRadius: RADIUS.md,
    alignItems: 'center',
    justifyContent: 'center',
    gap: 4,
  },
  controlBar: {
    flexDirection: 'row',
    alignItems: 'center',
    paddingHorizontal: 16,
    paddingBottom: 8,
    gap: 6,
    height: 40,
  },
  scopeDropPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    height: 31,
    paddingHorizontal: 10,
    borderRadius: RADIUS.pill,
    flexShrink: 0,
  },
  statusScrollWrap: {
    flex: 1,
    minWidth: 0,
    position: 'relative',
  },
  statusScrollFlex: {
    flex: 1,
    minWidth: 0,
  },
  statusPillScroll: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingRight: 18,
  },
  statusFadeMask: {
    position: 'absolute',
    right: 0,
    top: 0,
    bottom: 0,
    width: 22,
  },
  statusPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    height: 31,
    paddingHorizontal: 10,
    borderRadius: RADIUS.pill,
  },
  filterBtn: {
    position: 'relative',
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    width: 32,
    height: 31,
    borderRadius: RADIUS.pill,
    flexShrink: 0,
  },
  filterBadgeDot: {
    position: 'absolute',
    top: -4,
    right: -3,
    minWidth: 15,
    height: 15,
    borderRadius: 8,
    paddingHorizontal: 3,
    alignItems: 'center',
    justifyContent: 'center',
  },
  bucketHeaderRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    paddingTop: 8,
    paddingBottom: 3,
    paddingHorizontal: 2,
  },
  bucketHeaderLeft: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    flex: 1,
    minWidth: 0,
  },
  bucketStatusDot: {
    width: 8,
    height: 8,
    borderRadius: 4,
    flexShrink: 0,
  },
  bucketTitle: {
    fontSize: 12.5,
    fontWeight: '700',
    letterSpacing: -0.1,
    flexShrink: 1,
  },
  bucketCountPill: {
    paddingHorizontal: 6.5,
    paddingVertical: 1.5,
    borderRadius: RADIUS.pill,
  },
  bucketPostponeBtn: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 3.5,
    paddingHorizontal: 8.5,
    paddingVertical: 3.5,
    borderRadius: RADIUS.pill,
  },
  emptyResetBtn: {
    paddingHorizontal: 14,
    paddingVertical: 7,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
    marginTop: 2,
  },
  batchBarWrap: {
    position: 'absolute',
    left: 12,
    right: 12,
    zIndex: 35,
  },
  batchBarRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    padding: 5,
  },
  batchBtn: {
    flex: 1,
    height: 44,
    borderRadius: 15,
    alignItems: 'center',
    justifyContent: 'center',
    gap: 2,
    paddingHorizontal: 2,
  },
  batchBtnTxt: {
    fontSize: 10.5,
    fontWeight: '700',
  },
  sheetOptRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 10,
    borderRadius: RADIUS.md,
    paddingHorizontal: 13,
    paddingVertical: 12,
  },
  sheetSecHead: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
  },
  sheetSecLbl: {
    fontSize: 12.5,
    fontWeight: '700',
  },
  sortDirPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 10,
    paddingVertical: 4,
    borderRadius: RADIUS.pill,
  },
  sheetChipGrid: {
    flexDirection: 'row',
    flexWrap: 'wrap',
    gap: 8,
  },
  sheetChip: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    paddingHorizontal: 12,
    paddingVertical: 7,
    borderRadius: RADIUS.pill,
  },
  prioMiniDot: {
    width: 8,
    height: 8,
    borderRadius: 4,
  },
  sheetFootRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 10,
    paddingTop: 12,
    marginTop: 4,
    borderTopWidth: StyleSheet.hairlineWidth,
  },
  sheetFootReset: {
    flex: 1,
    height: 42,
    borderRadius: RADIUS.md,
    alignItems: 'center',
    justifyContent: 'center',
  },
  sheetFootDone: {
    flex: 1.4,
    height: 42,
    borderRadius: RADIUS.md,
    alignItems: 'center',
    justifyContent: 'center',
  },
});
