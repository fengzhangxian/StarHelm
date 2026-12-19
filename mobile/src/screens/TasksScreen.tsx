import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  Alert,
  Animated,
  AppState,
  BackHandler,
  Easing,
  FlatList,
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
import { useSafeAreaInsets } from 'react-native-safe-area-context';
import { GlassSurface } from '../components/LiquidGlass';
import { stripMarkdownPreview } from '../components/MarkdownView';
import { formatDueBadge, sortTasksByUpdatedDesc } from '../utils/agentSteps';
import { priorityToneKey } from '../utils/taskAttributes';
import { formatLocalYMD, parseDueMeta } from '../widget/widgetSync';
import { RADIUS, type ThemePalette } from '../theme';
import type {
  ConnectionSnapshot,
  MobileStationOption,
  MobileSyncSpaceInfo,
  MobileTaskSummary,
  PairedHostRecord,
} from '../types';

type TimeScope = 'all' | 'today' | 'tomorrow' | 'week';
type TaskFilter = 'all' | 'inbox' | 'running' | 'review' | 'shelved' | 'done' | 'other';
type ViewMode = 'list' | 'calendar';

const WEEKDAYS_CN = ['一', '二', '三', '四', '五', '六', '日'];
const WEEKDAYS_FULL = ['周日', '周一', '周二', '周三', '周四', '周五', '周六'];
const OTHER_STATUS_SET = new Set(['queued', 'needs_me', 'paused', 'failed']);

function addDaysLocal(d: Date, delta: number): Date {
  const n = new Date(d.getFullYear(), d.getMonth(), d.getDate(), 0, 0, 0, 0);
  n.setDate(n.getDate() + delta);
  return n;
}

function isActiveStatus(status: string): boolean {
  return status !== 'done' && status !== 'cancelled' && status !== 'shelved' && status !== 'archived';
}

function matchesTimeScopeMobile(t: MobileTaskSummary, scope: TimeScope, now: Date): boolean {
  if (scope === 'all') return true;
  const meta = parseDueMeta(t.dueAt, now);
  if (!meta) return false;
  if (scope === 'today') return meta.overdue || meta.isToday;
  if (scope === 'tomorrow') return meta.isTomorrow;
  if (scope === 'week') return meta.overdue || meta.inNext7Days;
  return true;
}

function matchesStatusMobile(t: MobileTaskSummary, f: TaskFilter): boolean {
  if (f === 'all') return isActiveStatus(t.status);
  if (f === 'other') return OTHER_STATUS_SET.has(t.status) || Boolean(t.hasCheckpoint) || Boolean(t.waitingGateStepId);
  if (f === 'done') return t.status === 'done' || t.status === 'cancelled';
  return t.status === f;
}

interface TasksScreenProps {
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
  onQuickCloseTask?: (task: MobileTaskSummary) => Promise<void>;
  onQuickToggleShelve?: (task: MobileTaskSummary) => Promise<void>;
  onQuickTogglePin?: (task: MobileTaskSummary) => Promise<void>;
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
};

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
      onPanResponderTerminate: e => {
        if (!activeRef.current) return;
        activeRef.current = false;
        cbRef.current.onDragEnd(e.nativeEvent.pageX, e.nativeEvent.pageY);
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
          backgroundColor: subtle ? 'transparent' : theme.sub,
          borderColor: subtle ? theme.border : theme.border,
          opacity: disabled ? 0.35 : subtle ? 0.72 : 1,
        },
      ]}
    >
      <Ionicons name="move-outline" size={subtle ? 13.5 : 13} color={subtle ? theme.text3 : theme.text2} />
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
function SwipeableTaskRow({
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
                  borderColor: act.border,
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
}

export function TasksScreen({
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
  onQuickCloseTask,
  onQuickToggleShelve,
  onQuickTogglePin,
  onQuickReopenTask,
}: TasksScreenProps) {
  const { width: screenWidth } = useWindowDimensions();
  const insets = useSafeAreaInsets();
  const listBottomPadding = Math.max(168, Math.max(insets.bottom, 14) + 154);
  const [viewMode, setViewMode] = useState<ViewMode>('list');
  const [timeScope, setTimeScope] = useState<TimeScope>('all');
  const [filter, setFilter] = useState<TaskFilter>('all');
  const [calYear, setCalYear] = useState(() => new Date().getFullYear());
  const [calMonth, setCalMonth] = useState(() => new Date().getMonth());
  const [calSelectedYmd, setCalSelectedYmd] = useState(() => formatLocalYMD(new Date()));
  const [ymPickerOpen, setYmPickerOpen] = useState(false);
  const [swipedTaskId, setSwipedTaskId] = useState('');
  const [query, setQuery] = useState('');
  const [searchOpen, setSearchOpen] = useState(false);
  const searchInputRef = useRef<TextInput | null>(null);
  const listRef = useRef<FlatList<MobileTaskSummary> | null>(null);
  const [selectMode, setSelectMode] = useState(false);
  const [selectedIds, setSelectedIds] = useState<string[]>([]);

  // Active touch drag state (ghost badge + magnetic vertical left station drop rail)
  const [dragTasks, setDragTasks] = useState<MobileTaskSummary[] | null>(null);
  const [dragPos, setDragPos] = useState<{ x: number; y: number } | null>(null);
  const [hoverStationId, setHoverStationId] = useState<string | null>(null);
  const rootOriginRef = useRef<{ x: number; y: number }>({ x: 0, y: 0 });
  const rootRef = useRef<View | null>(null);
  const stationRefs = useRef<Record<string, View | null>>({});
  const stationRectsRef = useRef<Record<string, DropRect>>({});
  const hoverStationRef = useRef<string | null>(null);
  const railAnim = useRef(new Animated.Value(0)).current;

  // Handle deep-link navigation from Android Home Screen Widgets (e.g. Calendar / Today / Date)
  useEffect(() => {
    if (!navSignal || navSignal.seq === 0) return;
    if (navSignal.mode) setViewMode(navSignal.mode);
    if (navSignal.scope) setTimeScope(navSignal.scope);
    if (navSignal.date) {
      const m = navSignal.date.match(/^(\d{4})-(\d{2})-(\d{2})$/);
      if (m) {
        setCalYear(Number(m[1]));
        setCalMonth(Number(m[2]) - 1);
        setCalSelectedYmd(navSignal.date);
      }
    }
  }, [navSignal?.seq]);

  const online = conn.state === 'connected';
  // Never leave a stale swipedTaskId eating taps after filter/search/mode/connection changes
  useEffect(() => {
    setSwipedTaskId('');
  }, [filter, query, selectMode, dragTasks, online]);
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
    if (conn.state !== 'connecting') {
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
  }, [conn.state, dotPulse]);

  const counts = useMemo(() => {
    const now = new Date();
    const ymPrefix = `${calYear}-${String(calMonth + 1).padStart(2, '0')}-`;
    const c: Record<TaskFilter, number> = {
      all: 0,
      inbox: 0,
      running: 0,
      review: 0,
      shelved: 0,
      done: 0,
      other: 0,
    };
    for (const t of tasks) {
      if (viewMode === 'calendar') {
        const meta = parseDueMeta(t.dueAt, now);
        if (!meta || !meta.ymd.startsWith(ymPrefix)) continue;
      } else if (!matchesTimeScopeMobile(t, timeScope, now)) {
        continue;
      }
      if (isActiveStatus(t.status)) c.all++;
      if (t.status === 'inbox') c.inbox++;
      else if (t.status === 'running') c.running++;
      else if (t.status === 'review') c.review++;
      else if (t.status === 'shelved') c.shelved++;
      else if (t.status === 'done' || t.status === 'cancelled') c.done++;
      if (OTHER_STATUS_SET.has(t.status) || Boolean(t.hasCheckpoint) || Boolean(t.waitingGateStepId)) {
        c.other++;
      }
    }
    return c;
  }, [tasks, timeScope, viewMode, calYear, calMonth]);

  const timeCounts = useMemo(() => {
    const now = new Date();
    const out: Record<TimeScope, number> = { today: 0, tomorrow: 0, week: 0, all: 0 };
    for (const t of tasks) {
      if (!matchesStatusMobile(t, filter)) continue;
      out.all++;
      if (matchesTimeScopeMobile(t, 'today', now)) out.today++;
      if (matchesTimeScopeMobile(t, 'tomorrow', now)) out.tomorrow++;
      if (matchesTimeScopeMobile(t, 'week', now)) out.week++;
    }
    return out;
  }, [tasks, filter]);

  // Horizontal swipe gesture on the Monthly Calendar card to smoothly jump prev/next month
  const calSwipeResponder = useMemo(
    () =>
      PanResponder.create({
        onMoveShouldSetPanResponder: (_evt, gs) =>
          Math.abs(gs.dx) > 22 && Math.abs(gs.dx) > Math.abs(gs.dy) * 1.4,
        onPanResponderRelease: (_evt, gs) => {
          if (Math.abs(gs.dx) < 42) return;
          Haptics.selectionAsync().catch(() => {});
          if (gs.dx < 0) {
            // Swipe left -> next month
            setCalMonth(m => {
              if (m === 11) {
                setCalYear(y => y + 1);
                return 0;
              }
              return m + 1;
            });
          } else {
            // Swipe right -> prev month
            setCalMonth(m => {
              if (m === 0) {
                setCalYear(y => y - 1);
                return 11;
              }
              return m - 1;
            });
          }
        },
      }),
    [],
  );

  const calendarByDate = useMemo(() => {
    const now = new Date();
    const map = new Map<string, MobileTaskSummary[]>();
    for (const t of tasks) {
      if (!matchesStatusMobile(t, filter)) continue;
      const meta = parseDueMeta(t.dueAt, now);
      if (!meta) continue;
      const list = map.get(meta.ymd);
      if (list) list.push(t);
      else map.set(meta.ymd, [t]);
    }
    return map;
  }, [tasks, filter]);

  // Keep calSelectedYmd synced inside the displayed month whenever user swipes or jumps months
  // so the Agenda below NEVER contradicts the month-scoped status counts!
  useEffect(() => {
    const ymPrefix = `${calYear}-${String(calMonth + 1).padStart(2, '0')}-`;
    if (calSelectedYmd.startsWith(ymPrefix)) return;
    const todayStr = formatLocalYMD(new Date());
    if (todayStr.startsWith(ymPrefix)) {
      setCalSelectedYmd(todayStr);
      return;
    }
    // Pick the first day in this month that has tasks, otherwise the 1st of the month
    const sortedMonthDates = Array.from(calendarByDate.keys())
      .filter(k => k.startsWith(ymPrefix))
      .sort();
    setCalSelectedYmd(sortedMonthDates[0] || `${ymPrefix}01`);
  }, [calYear, calMonth, calSelectedYmd, calendarByDate]);

  const calendarCells = useMemo(() => {
    const first = new Date(calYear, calMonth, 1);
    const startWd = (first.getDay() + 6) % 7;
    const daysInMonth = new Date(calYear, calMonth + 1, 0).getDate();
    const total = startWd + daysInMonth > 35 ? 42 : 35;
    const gridStart = addDaysLocal(first, -startWd);
    return Array.from({ length: total }, (_, i) => {
      const d = addDaysLocal(gridStart, i);
      return {
        ymd: formatLocalYMD(d),
        day: d.getDate(),
        inMonth: d.getMonth() === calMonth,
      };
    });
  }, [calYear, calMonth]);

  const filtered = useMemo(() => {
    const now = new Date();
    const q = query.trim().toLowerCase();
    const matched = tasks.filter(t => {
      if (q) {
        return (
          t.title.toLowerCase().includes(q) ||
          (t.repoName || '').toLowerCase().includes(q) ||
          (t.sourceLabel || '').toLowerCase().includes(q)
        );
      }
      if (!matchesStatusMobile(t, filter)) return false;
      if (viewMode === 'calendar') {
        const meta = parseDueMeta(t.dueAt, now);
        return Boolean(meta && meta.ymd === calSelectedYmd);
      }
      return matchesTimeScopeMobile(t, timeScope, now);
    });
    return sortTasksByUpdatedDesc(matched);
  }, [tasks, filter, query, timeScope, viewMode, calSelectedYmd]);

  // Clear swipedTaskId if live snapshot updates remove the swiped card from the current filtered view
  useEffect(() => {
    if (swipedTaskId && !filtered.some(t => t.id === swipedTaskId)) {
      setSwipedTaskId('');
    }
  }, [filtered, swipedTaskId]);

  const overdueFilteredIds = useMemo(() => {
    if (filter === 'done') return [];
    const out: string[] = [];
    for (const t of filtered) {
      if (t.status === 'done') continue;
      const b = formatDueBadge(t.dueAt, false);
      if (b?.tone === 'err') out.push(t.id);
    }
    return out;
  }, [filtered, filter]);
  const [postponingBatch, setPostponingBatch] = useState(false);

  const selectedTaskList = useMemo(() => {
    if (selectedIds.length === 0) return [];
    const byId = new Map(tasks.map(t => [t.id, t]));
    return selectedIds.map(id => byId.get(id)).filter((t): t is MobileTaskSummary => Boolean(t));
  }, [selectedIds, tasks]);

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
    setSelectedIds(prev => (prev.includes(id) ? prev.filter(x => x !== id) : [...prev, id]));
  }, []);

  const exitSelectMode = useCallback(() => {
    setSelectMode(false);
    setSelectedIds([]);
  }, []);

  const startDrag = useCallback(
    (payloadTasks: MobileTaskSummary[], pageX: number, pageY: number) => {
      if (!online || payloadTasks.length === 0) return;
      setDragTasks(payloadTasks);
      setDragPos({ x: pageX, y: pageY });
      setHoverStationId(null);
      hoverStationRef.current = null;
      // Measure station drop dock right after it mounts/settles
      setTimeout(measureDropTargets, 60);
      setTimeout(measureDropTargets, 180);
    },
    [online, measureDropTargets],
  );

  const moveDrag = useCallback(
    (pageX: number, pageY: number) => {
      setDragPos({ x: pageX, y: pageY });
      const hit = hitTestStation(pageX, pageY);
      if (hit !== hoverStationRef.current) {
        hoverStationRef.current = hit;
        setHoverStationId(hit);
        if (hit) {
          Haptics.selectionAsync().catch(() => {});
        }
      }
    },
    [hitTestStation],
  );

  const cancelDrag = useCallback(() => {
    setDragTasks(null);
    setDragPos(null);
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

  const endDrag = useCallback(
    (pageX: number, pageY: number, payloadTasks: MobileTaskSummary[]) => {
      const hit = hitTestStation(pageX, pageY) || hoverStationRef.current;
      setDragTasks(null);
      setDragPos(null);
      setHoverStationId(null);
      hoverStationRef.current = null;
      if (hit && payloadTasks.length > 0) {
        Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
        onDispatchTasks(payloadTasks, hit);
        exitSelectMode();
      }
    },
    [hitTestStation, onDispatchTasks, exitSelectMode],
  );

  const headerHostName = host?.hostName || '未配对电脑';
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
  const canQuickCreate = online || offlineMailboxMode || Boolean(host);

  const badgeColors = (tone: 'ok' | 'warn' | 'err' | 'accent' | 'muted') => {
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
  };

  return (
    <View
      ref={r => {
        rootRef.current = r;
      }}
      style={styles.root}
    >
      {/* Header Row (All controls neatly aligned in 1 single row) */}
      <View style={styles.header}>
        <Pressable
          onPress={() => {
            Haptics.selectionAsync().catch(() => {});
            onOpenHostSwitcher();
          }}
          style={styles.hostWrap}
        >
          <GlassSurface
            theme={theme}
            strong
            radius={RADIUS.pill}
            style={styles.hostPillSurface}
            contentStyle={styles.hostPillContent}
          >
            <View style={styles.hostPillInner}>
              <Animated.View style={[styles.dot, { backgroundColor: dotColor, opacity: dotPulse }]} />
              <View style={styles.hostNameGroup}>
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
                        borderColor:
                          headerSpaceCount.onlineCount > 0 ? theme.accentBorder : theme.border,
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
              </View>
              {routeLabel ? (
                <Text style={[styles.routeBadge, { color: routeColor }]} numberOfLines={1}>
                  {routeLabel}
                </Text>
              ) : null}
              <Ionicons name="chevron-down" size={13} color={theme.text3} style={styles.hostChevron} />
            </View>
          </GlassSurface>
        </Pressable>

        <View style={styles.hdActions}>
          <Pressable
            accessibilityLabel="搜索任务"
            onPress={() => {
              Haptics.selectionAsync().catch(() => {});
              if (searchOpen && !query) {
                setSearchOpen(false);
              } else if (searchOpen && query) {
                setQuery('');
                setSearchOpen(false);
              } else {
                setSearchOpen(true);
                setTimeout(() => searchInputRef.current?.focus(), 60);
              }
            }}
          >
            <GlassSurface
              theme={theme}
              radius={RADIUS.pill}
              style={searchOpen || query ? { borderColor: theme.accent, backgroundColor: theme.accentSoft } : undefined}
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
            disabled={!online}
            onPress={() => {
              Haptics.selectionAsync().catch(() => {});
              if (selectMode) exitSelectMode();
              else setSelectMode(true);
            }}
            style={{ opacity: online ? 1 : 0.4 }}
          >
            <GlassSurface
              theme={theme}
              radius={RADIUS.pill}
              style={selectMode ? { borderColor: theme.accent } : undefined}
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
            onPress={() => {
              Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light).catch(() => {});
              onSyncSources();
            }}
            style={{ opacity: online ? 1 : 0.4 }}
          >
            <GlassSurface
              theme={theme}
              radius={RADIUS.pill}
              style={syncingSources ? { borderColor: theme.accent } : undefined}
            >
              <View style={styles.iconPillInner}>
                <Ionicons
                  name="sync-outline"
                  size={15}
                  color={syncingSources ? theme.accent : theme.text2}
                />
              </View>
            </GlassSurface>
          </Pressable>

          <Pressable
            disabled={!canQuickCreate}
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
              style={[StyleSheet.absoluteFill, { borderRadius: 18 }]}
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
                { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder },
              ]}
            >
              <Ionicons name="mail-unread-outline" size={13} color={theme.accent} />
              <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '700' }}>
                离线盲信箱模式
              </Text>
              <Text style={{ color: theme.text2, fontSize: 11, flexShrink: 1 }} numberOfLines={1}>
                只读查看 · 支持离线新建
              </Text>
            </View>
          ) : null}
          {pendingOutboxCount > 0 ? (
            <View
              style={[
                styles.outboxBadge,
                { backgroundColor: theme.warnSoft, borderColor: theme.warnBorder },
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
          <GlassSurface theme={theme} radius={RADIUS.md}>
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

      {/* Dimension 1: Pure Time Scope + List/Calendar Mode Switch (Desktop-Aligned) */}
      <View style={styles.dimBarWrap}>
        {viewMode === 'list' ? (
          <ScrollView horizontal showsHorizontalScrollIndicator={false} contentContainerStyle={styles.timeRow}>
            {(
              [
                ['today', '今天'],
                ['tomorrow', '明天'],
                ['week', '最近7天'],
                ['all', '所有'],
              ] as Array<[TimeScope, string]>
            ).map(([k, lbl]) => {
              const active = timeScope === k;
              return (
                <Pressable
                  key={k}
                  onPress={() => {
                    Haptics.selectionAsync().catch(() => {});
                    setTimeScope(k);
                  }}
                  style={[
                    styles.timePill,
                    {
                      backgroundColor: active ? theme.accentSoft : theme.sub,
                      borderColor: active ? theme.accentBorder : theme.glassBorder,
                    },
                  ]}
                >
                  <Text style={{ color: active ? theme.accent : theme.text2, fontSize: 12, fontWeight: active ? '700' : '500' }}>
                    {lbl}
                  </Text>
                  <Text
                    style={{
                      color: active ? theme.accent : theme.text3,
                      fontSize: 11,
                      fontWeight: '600',
                      fontVariant: ['tabular-nums'],
                    }}
                  >
                    {timeCounts[k]}
                  </Text>
                </Pressable>
              );
            })}
          </ScrollView>
        ) : (
          <View style={styles.calHeaderLeft}>
            <Pressable
              style={styles.calMonthBtn}
              onPress={() => {
                Haptics.selectionAsync().catch(() => {});
                setYmPickerOpen(v => !v);
              }}
            >
              <Text style={{ color: theme.text1, fontSize: 15, fontWeight: '700' }}>
                {calYear}年{calMonth + 1}月
              </Text>
              <Ionicons name={ymPickerOpen ? 'chevron-up' : 'chevron-down'} size={14} color={theme.text2} />
            </Pressable>
            <View style={[styles.calNavGroup, { backgroundColor: theme.sub, borderColor: theme.glassBorder }]}>
              <Pressable
                style={styles.calNavBtn}
                onPress={() => {
                  if (calMonth === 0) {
                    setCalYear(y => y - 1);
                    setCalMonth(11);
                  } else {
                    setCalMonth(m => m - 1);
                  }
                }}
              >
                <Ionicons name="chevron-back" size={14} color={theme.text2} />
              </Pressable>
              <Pressable
                style={styles.calTodayBtn}
                onPress={() => {
                  const now = new Date();
                  setCalYear(now.getFullYear());
                  setCalMonth(now.getMonth());
                  setCalSelectedYmd(formatLocalYMD(now));
                }}
              >
                <Text style={{ color: theme.text2, fontSize: 11.5, fontWeight: '600' }}>今天</Text>
              </Pressable>
              <Pressable
                style={styles.calNavBtn}
                onPress={() => {
                  if (calMonth === 11) {
                    setCalYear(y => y + 1);
                    setCalMonth(0);
                  } else {
                    setCalMonth(m => m + 1);
                  }
                }}
              >
                <Ionicons name="chevron-forward" size={14} color={theme.text2} />
              </Pressable>
            </View>
          </View>
        )}

        <View style={[styles.modeToggle, { backgroundColor: theme.sub, borderColor: theme.glassBorder }]}>
          <Pressable
            style={[styles.modeBtn, viewMode === 'list' && { backgroundColor: theme.accentSoft }]}
            onPress={() => {
              Haptics.selectionAsync().catch(() => {});
              setViewMode('list');
              setYmPickerOpen(false);
            }}
          >
            <Ionicons name="list-outline" size={14} color={viewMode === 'list' ? theme.accent : theme.text3} />
            <Text style={{ color: viewMode === 'list' ? theme.accent : theme.text3, fontSize: 11.5, fontWeight: '600' }}>清单</Text>
          </Pressable>
          <Pressable
            style={[styles.modeBtn, viewMode === 'calendar' && { backgroundColor: theme.accentSoft }]}
            onPress={() => {
              Haptics.selectionAsync().catch(() => {});
              setViewMode('calendar');
            }}
          >
            <Ionicons name="calendar-outline" size={13.5} color={viewMode === 'calendar' ? theme.accent : theme.text3} />
            <Text style={{ color: viewMode === 'calendar' ? theme.accent : theme.text3, fontSize: 11.5, fontWeight: '600' }}>日历</Text>
          </Pressable>
        </View>
      </View>

      {/* Dimension 2: Clean Orthogonal Status Filter Strip (Desktop-Aligned 7 Pills) */}
      <View style={styles.tabsWrap}>
        <ScrollView horizontal showsHorizontalScrollIndicator={false} contentContainerStyle={styles.statusPillScroll}>
          {(
            [
              ['all', '全部', counts.all],
              ['inbox', '待派发', counts.inbox],
              ['running', '执行中', counts.running],
              ['review', '待验收', counts.review],
              ['shelved', '已搁置', counts.shelved],
              ['done', '已完成', counts.done],
              ['other', '其他', counts.other],
            ] as Array<[TaskFilter, string, number]>
          ).map(([k, lbl, cnt]) => {
            const active = filter === k;
            return (
              <Pressable
                key={k}
                onPress={() => {
                  Haptics.selectionAsync().catch(() => {});
                  if (filter === k) {
                    listRef.current?.scrollToOffset({ offset: 0, animated: true });
                  } else {
                    setFilter(k);
                    listRef.current?.scrollToOffset({ offset: 0, animated: false });
                  }
                }}
                style={[
                  styles.statusPill,
                  {
                    backgroundColor: active ? theme.accentSoft : theme.sub,
                    borderColor: active ? theme.accentBorder : theme.glassBorder,
                  },
                ]}
              >
                <Text style={{ color: active ? theme.accent : theme.text2, fontSize: 12, fontWeight: active ? '700' : '500' }}>
                  {lbl}
                </Text>
                <Text
                  style={{
                    color: active ? theme.accent : theme.text3,
                    fontSize: 11,
                    fontWeight: '600',
                    fontVariant: ['tabular-nums'],
                  }}
                >
                  {cnt}
                </Text>
              </Pressable>
            );
          })}
        </ScrollView>
      </View>

      {/* Monthly Calendar Card (when viewMode === 'calendar') */}
      {viewMode === 'calendar' && (
        <View style={styles.calWrap}>
          {ymPickerOpen && (
            <GlassSurface theme={theme} strong radius={RADIUS.md} style={styles.ymCard}>
              <View style={styles.ymYearRow}>
                <Pressable onPress={() => setCalYear(y => y - 1)} hitSlop={8}>
                  <Ionicons name="chevron-back" size={16} color={theme.text2} />
                </Pressable>
                <Text style={{ color: theme.text1, fontSize: 14, fontWeight: '700' }}>{calYear}年</Text>
                <Pressable onPress={() => setCalYear(y => y + 1)} hitSlop={8}>
                  <Ionicons name="chevron-forward" size={16} color={theme.text2} />
                </Pressable>
              </View>
              <View style={styles.ymMonthGrid}>
                {Array.from({ length: 12 }, (_, m) => {
                  const active = m === calMonth;
                  return (
                    <Pressable
                      key={m}
                      style={[
                        styles.ymMonthCell,
                        { backgroundColor: active ? theme.accent : theme.sub },
                      ]}
                      onPress={() => {
                        setCalMonth(m);
                        setYmPickerOpen(false);
                      }}
                    >
                      <Text style={{ color: active ? '#fff' : theme.text1, fontSize: 12.5, fontWeight: active ? '700' : '500' }}>
                        {m + 1}月
                      </Text>
                    </Pressable>
                  );
                })}
              </View>
            </GlassSurface>
          )}
          <GlassSurface theme={theme} radius={RADIUS.md} style={styles.calCard}>
            <View {...calSwipeResponder.panHandlers}>
            <View style={styles.calWeekRow}>
              {WEEKDAYS_CN.map(w => (
                <Text key={w} style={[styles.calWeekTxt, { color: theme.text3 }]}>
                  {w}
                </Text>
              ))}
            </View>
            <View style={styles.calGrid}>
              {calendarCells.map(cell => {
                const todayStr = formatLocalYMD(new Date());
                const isToday = cell.ymd === todayStr;
                const isSel = cell.ymd === calSelectedYmd;
                const dayTasks = calendarByDate.get(cell.ymd) || [];
                const topDots = dayTasks.slice(0, 3);
                const extraCount = dayTasks.length > 3 ? dayTasks.length - 3 : 0;
                return (
                  <Pressable
                    key={cell.ymd}
                    style={[
                      styles.calCell,
                      isSel && { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder, borderWidth: 1 },
                    ]}
                    onPress={() => {
                      Haptics.selectionAsync().catch(() => {});
                      setCalSelectedYmd(cell.ymd);
                    }}
                  >
                    <View style={styles.calCellTop}>
                      <View style={[styles.calNumBadge, isToday && { backgroundColor: theme.accent }]}>
                        <Text
                          style={{
                            color: isToday ? '#fff' : cell.inMonth ? theme.text1 : theme.text3,
                            opacity: cell.inMonth || isToday ? 1 : 0.38,
                            fontSize: 12,
                            fontWeight: isToday || isSel ? '700' : '500',
                          }}
                        >
                          {cell.day}
                        </Text>
                      </View>
                      {extraCount > 0 ? (
                        <Text style={[styles.calMoreTxt, { color: theme.accent }]}>+{extraCount}</Text>
                      ) : null}
                    </View>
                    <View style={styles.calDotsRow}>
                      {topDots.map(dt => (
                        <View
                          key={dt.id}
                          style={[
                            styles.calDot,
                            {
                              backgroundColor:
                                priorityToneKey(dt.priority) === 'err'
                                  ? '#E5534B'
                                  : priorityToneKey(dt.priority) === 'warn'
                                    ? '#E3A018'
                                    : theme.accent,
                            },
                          ]}
                        />
                      ))}
                    </View>
                  </Pressable>
                );
              })}
            </View>
            </View>
          </GlassSurface>
          <View style={styles.calAgendaBar}>
            <Text style={{ color: theme.text1, fontSize: 13, fontWeight: '700' }}>
              {(() => {
                const m = calSelectedYmd.match(/^(\d{4})-(\d{2})-(\d{2})$/);
                if (!m) return `${calSelectedYmd} (${filtered.length})`;
                const d = new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3]));
                const rel = calSelectedYmd === formatLocalYMD(new Date()) ? ' · 今天' : '';
                return `${Number(m[2])}月${Number(m[3])}日 ${WEEKDAYS_FULL[d.getDay()]}${rel} (${filtered.length})`;
              })()}
            </Text>
            <Pressable
              style={[styles.calAddBtn, { backgroundColor: theme.accentSoft }]}
              onPress={() => onOpenQuickCreate(calSelectedYmd)}
            >
              <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '600' }}>+ 添加到当日</Text>
            </Pressable>
          </View>
        </View>
      )}

      {/* Overdue Group Quick Postpone Strip */}
      {online &&
        onPostponeTasks &&
        overdueFilteredIds.length > 0 &&
        !selectMode &&
        selectedIds.length === 0 && (
          <View style={styles.selBarWrap}>
            <View
              style={[
                styles.overdueBar,
                {
                  backgroundColor: theme.errSoft,
                  borderColor: theme.errBorder,
                },
              ]}
            >
              <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6, flex: 1, minWidth: 0 }}>
                <Ionicons name="time-outline" size={14} color={theme.err} />
                <Text style={{ color: theme.err, fontSize: 12, fontWeight: '600' }} numberOfLines={1}>
                  当前分组有 {overdueFilteredIds.length} 项已逾期
                </Text>
              </View>
              <Pressable
                disabled={postponingBatch}
                onPress={async () => {
                  if (postponingBatch) return;
                  Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light).catch(() => {});
                  setPostponingBatch(true);
                  try {
                    const grpName =
                      filter === 'all'
                        ? '全部'
                        : filter === 'inbox'
                          ? '待派发'
                          : filter === 'running'
                            ? '执行中'
                            : filter === 'review'
                              ? '待验收'
                              : '其他';
                    await onPostponeTasks(overdueFilteredIds, grpName);
                  } finally {
                    setPostponingBatch(false);
                  }
                }}
                hitSlop={6}
                style={[
                  styles.overdueBarBtn,
                  {
                    backgroundColor: theme.err,
                    opacity: postponingBatch ? 0.6 : 1,
                  },
                ]}
              >
                <Text style={{ color: '#fff', fontSize: 11.5, fontWeight: '700' }}>
                  {postponingBatch
                    ? '顺延中…'
                    : overdueFilteredIds.length > 1
                      ? `顺延 (${overdueFilteredIds.length})`
                      : '顺延'}
                </Text>
              </Pressable>
            </View>
          </View>
        )}

      {/* Multi-Select Action Strip (1 crisp row) */}
      {(selectMode || selectedIds.length > 0) && (
        <View style={styles.selBarWrap}>
          <GlassSurface theme={theme} strong radius={RADIUS.md} style={{ borderColor: theme.accent }}>
            <View style={styles.selBar}>
              <View style={{ flex: 1, minWidth: 0 }}>
                <Text style={{ color: theme.text1, fontSize: 12.5, fontWeight: '700' }} numberOfLines={1}>
                  {selectedTaskList.length > 0 ? `已选 ${selectedTaskList.length} 项` : '多选派发 · 点选任务后点击左侧工位'}
                </Text>
              </View>
              <View style={styles.selBarActs}>
                <Pressable
                  onPress={() => {
                    Haptics.selectionAsync().catch(() => {});
                    const allIds = filtered.map(t => t.id);
                    setSelectedIds(prev => (prev.length === allIds.length ? [] : allIds));
                  }}
                  hitSlop={6}
                >
                  <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '600' }}>
                    {selectedIds.length === filtered.length && filtered.length > 0 ? '清空' : '全选本页'}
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

      {/* Portrait Body Area: Full-width list by default; Vertical Left Station Rail during drag or multi-select */}
      <View style={styles.bodyArea}>
        {/* Task List — ALWAYS keep RefreshControl mounted (never unmount mid-touch on Android!) */}
        <FlatList
          ref={listRef}
          data={filtered}
          keyExtractor={item => item.id}
          scrollEnabled={!dragTasks}
          onScrollBeginDrag={() => {
            if (swipedTaskId) setSwipedTaskId('');
          }}
          initialNumToRender={10}
          maxToRenderPerBatch={10}
          windowSize={7}
          contentContainerStyle={[
            styles.list,
            { paddingBottom: listBottomPadding },
            isSplitSelect && styles.listWithLeftRail,
          ]}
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
        ListEmptyComponent={
          <GlassSurface theme={theme} radius={RADIUS.lg} style={styles.emptyCard}>
            <View style={styles.emptyInner}>
              <View style={[styles.emptyIcon, { backgroundColor: theme.sub }]}>
                <Ionicons name="checkmark-done-outline" size={24} color={theme.text3} />
              </View>
              <Text style={[styles.emptyTitle, { color: theme.text2 }]}>
                {viewMode === 'calendar'
                  ? '当日暂无匹配任务'
                  : filter === 'done'
                    ? '暂无已完成记录'
                    : filter === 'shelved'
                      ? '暂无已搁置任务'
                      : '当前筛选下暂无任务'}
              </Text>
            </View>
          </GlassSurface>
        }
        renderItem={({ item }) => {
          const st = STATUS_BADGE[item.status] || { label: item.status, tone: 'muted' as const };
          const c = badgeColors(st.tone);
          const isMultiMode = selectMode || selectedIds.length > 0;
          const isDispatchable = item.status === 'inbox' || item.status === 'failed';
          const canQuickDispatch = online && isDispatchable;
          const isSelected = selectedIds.includes(item.id);
          const dragPayload =
            isSelected && selectedTaskList.length > 1 ? selectedTaskList : [item];
          const dueBadge = formatDueBadge(item.dueAt, item.status === 'done');
          const updatedAgo = fmtIsoAgo(item.updatedAt);
          const rawMetaParts = [item.repoName, item.sourceLabel].filter(Boolean);
          const metaParts = isSplitSelect
            ? (rawMetaParts[0] || '').split(' · ')[0]
            : rawMetaParts.join(' · ');
          const isMultiDrag = isSelected && selectedTaskList.length > 1;
          const showProminentDrag = isDispatchable || isMultiDrag;
          const hasDragGrip = !isMultiMode && readyStations.length > 0 && item.status !== 'done';
          const showFoot = Boolean(
            item.stationId || updatedAgo || (!isMultiMode && isDispatchable) || hasDragGrip,
          );

          const swipeActions: SwipeActionItem[] = [];
          if (online && !isMultiMode) {
            if (item.status !== 'done' && item.status !== 'running' && onQuickCloseTask) {
              swipeActions.push({
                key: 'done',
                label: '完成',
                icon: 'checkmark-done-outline',
                bg: theme.okSoft,
                border: theme.okBorder,
                fg: theme.ok,
                onPress: () => {
                  Alert.alert('确认标记完成', `将「${item.title}」移入已完成？`, [
                    { text: '取消', style: 'cancel' },
                    { text: '标记完成', onPress: () => void onQuickCloseTask(item) },
                  ]);
                },
              });
            } else if ((item.status === 'done' || item.status === 'cancelled') && onQuickReopenTask) {
              swipeActions.push({
                key: 'reopen',
                label: '重开',
                icon: 'refresh-circle-outline',
                bg: theme.accentSoft,
                border: theme.accentBorder,
                fg: theme.accent,
                onPress: () => void onQuickReopenTask(item),
              });
            }
            if (item.status !== 'running' && onQuickToggleShelve) {
              const isSh = item.status === 'shelved';
              swipeActions.push({
                key: 'shelve',
                label: isSh ? '恢复' : '搁置',
                icon: isSh ? 'sunny-outline' : 'moon-outline',
                bg: isSh ? theme.accentSoft : theme.warnSoft,
                border: isSh ? theme.accentBorder : theme.warnBorder,
                fg: isSh ? theme.accent : theme.warn,
                onPress: () => void onQuickToggleShelve(item),
              });
            }
            if (onQuickTogglePin) {
              swipeActions.push({
                key: 'pin',
                label: item.pinned ? '取消置顶' : '置顶',
                icon: item.pinned ? 'pin' : 'pin-outline',
                bg: item.pinned ? theme.accentSoft : theme.sub,
                border: item.pinned ? theme.accentBorder : theme.border,
                fg: item.pinned ? theme.accent : theme.text2,
                onPress: () => void onQuickTogglePin(item),
              });
            }
          }

          return (
            <SwipeableTaskRow
              open={swipedTaskId === item.id}
              disabled={!online || isMultiMode || Boolean(dragTasks)}
              actions={swipeActions}
              onOpen={() => setSwipedTaskId(item.id)}
              onClose={() => setSwipedTaskId(prev => (prev === item.id ? '' : prev))}
            >
            <Pressable
              onPress={() => {
                if (swipedTaskId) {
                  setSwipedTaskId('');
                  return;
                }
                Haptics.selectionAsync().catch(() => {});
                if (selectMode || selectedIds.length > 0) {
                  toggleSelect(item.id);
                } else {
                  onSelectTask(item);
                }
              }}
              onLongPress={() => {
                if (!online) return;
                Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Medium).catch(() => {});
                setSelectMode(true);
                setSelectedIds(prev => (prev.includes(item.id) ? prev : [...prev, item.id]));
              }}
              delayLongPress={450}
              style={({ pressed }) => [{ opacity: pressed ? 0.9 : 1 }]}
            >
              <GlassSurface
                theme={theme}
                radius={RADIUS.lg}
                style={isSelected ? { borderColor: theme.accent, backgroundColor: theme.accentSoft } : undefined}
              >
                <View style={styles.cardInner}>
                  {/* Row 1: Title-first hierarchy + compact status pill */}
                  <View style={styles.cardTitleRow}>
                    {(selectMode || selectedIds.length > 0) && (
                      <Ionicons
                        name={isSelected ? 'checkmark-circle' : 'ellipse-outline'}
                        size={19}
                        color={isSelected ? theme.accent : theme.text3}
                        style={{ marginTop: 1 }}
                      />
                    )}
                    <Text style={[styles.cardTitle, { color: theme.text1 }]} numberOfLines={2}>
                      {item.pinned ? '★ ' : ''}
                      {item.title}
                    </Text>
                    <View style={[styles.badge, { backgroundColor: c.bg }]}>
                      <View style={[styles.badgeDot, { backgroundColor: c.fg }]} />
                      <Text style={{ color: c.fg, fontSize: 11, fontWeight: '600' }}>{st.label}</Text>
                    </View>
                  </View>

                  {/* Row 2: Single non-wrapping quiet meta line + owner host / due / split pills */}
                  {(metaParts || dueBadge || item.ownerHostName || (item.splitCount && item.splitCount > 0)) && (
                    <View style={styles.cardMetaRow}>
                      <View style={styles.metaQuietWrap}>
                        {item.repoName ? (
                          <Ionicons name="git-branch-outline" size={11.5} color={theme.text3} />
                        ) : null}
                        <Text style={[styles.metaQuietTxt, { color: theme.text3 }]} numberOfLines={1}>
                          {metaParts}
                        </Text>
                      </View>
                      <View style={styles.metaPillsRight}>
                        {item.ownerHostName ? (
                          <View style={[styles.metaChip, { backgroundColor: theme.sub }]}>
                            <Ionicons name="desktop-outline" size={10} color={theme.text3} />
                            <Text
                              style={[styles.metaChipTxt, { color: theme.text2, maxWidth: 86 }]}
                              numberOfLines={1}
                            >
                              {item.ownerHostName}
                            </Text>
                          </View>
                        ) : null}
                        {item.splitCount && item.splitCount > 0 ? (
                          <View style={[styles.metaChip, { backgroundColor: theme.accentSoft }]}>
                            <Ionicons name="layers-outline" size={10} color={theme.accent} />
                            <Text style={[styles.metaChipTxt, { color: theme.accent, fontWeight: '600' }]}>
                              已拆 {item.splitCount}
                            </Text>
                          </View>
                        ) : null}
                        {dueBadge ? (
                          <View
                            style={[
                              styles.metaChip,
                              {
                                backgroundColor:
                                  dueBadge.tone === 'err'
                                    ? theme.errSoft
                                    : dueBadge.tone === 'warn'
                                      ? theme.warnSoft
                                      : theme.sub,
                              },
                            ]}
                          >
                            <Ionicons
                              name="calendar-outline"
                              size={10.5}
                              color={
                                dueBadge.tone === 'err'
                                  ? theme.err
                                  : dueBadge.tone === 'warn'
                                    ? theme.warn
                                    : theme.text3
                              }
                            />
                            <Text
                              style={[
                                styles.metaChipTxt,
                                {
                                  color:
                                    dueBadge.tone === 'err'
                                      ? theme.err
                                      : dueBadge.tone === 'warn'
                                        ? theme.warn
                                        : theme.text2,
                                  fontWeight: dueBadge.tone === 'muted' ? '500' : '600',
                                },
                              ]}
                            >
                              {dueBadge.label}
                            </Text>
                          </View>
                        ) : null}
                        {dueBadge?.tone === 'err' && online && onPostponeTasks && !isMultiMode ? (
                          <Pressable
                            onPress={e => {
                              e.stopPropagation();
                              Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light).catch(() => {});
                              void onPostponeTasks([item.id]);
                            }}
                            hitSlop={6}
                            style={[
                              styles.postponeChip,
                              {
                                backgroundColor: theme.errSoft,
                                borderColor: theme.errBorder,
                              },
                            ]}
                          >
                            <Text style={{ color: theme.err, fontSize: 10.5, fontWeight: '700' }}>顺延</Text>
                          </Pressable>
                        ) : null}
                      </View>
                    </View>
                  )}

                  {item.checkpointTitle ? (
                    <View style={[styles.cpAlert, { backgroundColor: theme.warnSoft }]}>
                      <Ionicons name="hand-left-outline" size={14} color={theme.warn} />
                      <Text style={{ color: theme.warn, fontSize: 12.5, flex: 1, lineHeight: 18 }} numberOfLines={2}>
                        {stripMarkdownPreview(item.checkpointTitle)}
                      </Text>
                    </View>
                  ) : item.latestSummary ? (
                    <Text style={[styles.summary, { color: theme.text2 }]} numberOfLines={2}>
                      {stripMarkdownPreview(item.latestSummary)}
                    </Text>
                  ) : null}

                  {showFoot && (
                    <View style={[styles.cardFoot, { borderTopColor: theme.border }]}>
                      <View style={styles.stationRow}>
                        {item.stationId ? (
                          <>
                            <Ionicons name="hardware-chip-outline" size={12.5} color={theme.text3} />
                            <Text
                              style={{ color: theme.text3, fontSize: 11.5, flexShrink: 1 }}
                              numberOfLines={1}
                            >
                              {item.stationId}
                              {item.model ? ` · ${item.model}` : ''}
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
                            {item.stationId ? `· ${updatedAgo}` : updatedAgo}
                          </Text>
                        ) : null}
                      </View>
                      <View style={styles.cardFootActs}>
                        {hasDragGrip && (
                          <TaskDragGrip
                            theme={theme}
                            subtle={!showProminentDrag}
                            disabled={!online}
                            label={
                              isMultiDrag
                                ? `拖 ${selectedTaskList.length} 项`
                                : isDispatchable
                                  ? '拖拽'
                                  : undefined
                            }
                            onDragStart={(x, y) => startDrag(dragPayload, x, y)}
                            onDragMove={moveDrag}
                            onDragEnd={(x, y) => endDrag(x, y, dragPayload)}
                            onDragCancel={cancelDrag}
                          />
                        )}
                        {!isMultiMode && isDispatchable && (
                          <Pressable
                            disabled={!online}
                            style={[
                              styles.dispatchPill,
                              { backgroundColor: theme.accentSoft, opacity: online ? 1 : 0.4 },
                            ]}
                            onPress={e => {
                              e.stopPropagation();
                              if (!canQuickDispatch) return;
                              Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light).catch(() => {});
                              onDispatchTasks(dragPayload);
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
        }}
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
                bottom: Platform.OS === 'android' ? 102 : 92,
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
              setTimeout(measureDropTargets, 40);
            }}
          >
            <View
              style={[
                styles.stationRailBacking,
                {
                  backgroundColor: theme.bg,
                  borderRadius: RADIUS.xl,
                },
              ]}
            >
              <GlassSurface
                theme={theme}
                strong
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
                    onScrollEndDrag={() => setTimeout(measureDropTargets, 40)}
                    onMomentumScrollEnd={() => setTimeout(measureDropTargets, 40)}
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
                            setTimeout(measureDropTargets, 30);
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
      </View>

      {/* Floating Drag Ghost Badge — shifts right of the left station rail so labels stay 100% legible */}
      {dragTasks && dragPos && (() => {
        const relX = dragPos.x - rootOriginRef.current.x;
        const relY = dragPos.y - rootOriginRef.current.y;
        const ghostLeft =
          relX < 185
            ? Math.min(screenWidth - 186, Math.max(138, relX + 18))
            : Math.min(screenWidth - 186, Math.max(16, relX - 84));
        const hoverStation = hoverStationId
          ? readyStations.find(s => s.id === hoverStationId)
          : null;
        return (
          <View
            pointerEvents="none"
            style={[
              styles.dragGhost,
              {
                left: ghostLeft,
                top: Math.max(16, relY - 38),
                backgroundColor: theme.bg,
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
          </View>
        );
      })()}
    </View>
  );
}

const styles = StyleSheet.create({
  root: { flex: 1 },
  header: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    paddingHorizontal: 16,
    paddingTop: 10,
    paddingBottom: 10,
    gap: 8,
  },
  hostWrap: { flex: 1, minWidth: 0 },
  hostPillSurface: { width: '100%' },
  hostPillContent: { width: '100%', minWidth: 0 },
  hostPillInner: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    paddingLeft: 10,
    paddingRight: 8,
    height: 34,
    width: '100%',
    minWidth: 0,
  },
  dot: {
    width: 7,
    height: 7,
    borderRadius: 4,
    flexShrink: 0,
  },
  hostNameGroup: {
    flex: 1,
    minWidth: 0,
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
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
    paddingVertical: 1.5,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  spaceCountText: {
    fontSize: 10.5,
    fontWeight: '700',
  },
  routeBadge: {
    fontSize: 11,
    fontWeight: '500',
    flexShrink: 0,
    textAlign: 'right',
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
    paddingHorizontal: 14,
    paddingBottom: 6,
  },
  offlineModeBadge: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    paddingHorizontal: 10,
    paddingVertical: 5,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
    flexShrink: 1,
  },
  outboxBadge: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 9,
    paddingVertical: 5,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  postponeChip: {
    paddingHorizontal: 7,
    paddingVertical: 2.5,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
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
    borderWidth: StyleSheet.hairlineWidth,
  },
  dragGripSubtle: {
    width: 28,
    height: 26,
    alignItems: 'center',
    justifyContent: 'center',
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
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
    shadowOpacity: 0.24,
    shadowRadius: 12,
    elevation: 8,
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
    borderWidth: 1,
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
    borderWidth: 1.5,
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
    borderWidth: StyleSheet.hairlineWidth,
    alignItems: 'center',
    justifyContent: 'center',
    gap: 4,
  },
  dimBarWrap: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    paddingHorizontal: 14,
    paddingBottom: 6,
    gap: 8,
  },
  timeRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
  },
  timePill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    height: 30,
    paddingHorizontal: 10,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  modeToggle: {
    flexDirection: 'row',
    alignItems: 'center',
    padding: 2,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    gap: 2,
  },
  modeBtn: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 8,
    paddingVertical: 4,
    borderRadius: RADIUS.sm,
  },
  statusPillScroll: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingRight: 8,
  },
  statusPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 10,
    paddingVertical: 5,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  calHeaderLeft: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    flex: 1,
  },
  calMonthBtn: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
  },
  calNavGroup: {
    flexDirection: 'row',
    alignItems: 'center',
    borderRadius: RADIUS.sm,
    borderWidth: StyleSheet.hairlineWidth,
    padding: 2,
  },
  calNavBtn: {
    paddingHorizontal: 5,
    paddingVertical: 3,
  },
  calTodayBtn: {
    paddingHorizontal: 7,
    paddingVertical: 3,
  },
  calWrap: {
    paddingHorizontal: 14,
    paddingBottom: 6,
    gap: 8,
  },
  ymCard: {
    padding: 10,
  },
  ymYearRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    marginBottom: 8,
    paddingHorizontal: 4,
  },
  ymMonthGrid: {
    flexDirection: 'row',
    flexWrap: 'wrap',
    gap: 6,
  },
  ymMonthCell: {
    width: '23%',
    height: 32,
    borderRadius: RADIUS.sm,
    alignItems: 'center',
    justifyContent: 'center',
  },
  calCard: {
    padding: 8,
  },
  calWeekRow: {
    flexDirection: 'row',
    marginBottom: 4,
  },
  calWeekTxt: {
    flex: 1,
    textAlign: 'center',
    fontSize: 11,
    fontWeight: '600',
  },
  calGrid: {
    flexDirection: 'row',
    flexWrap: 'wrap',
  },
  calCell: {
    width: '14.285%',
    height: 44,
    borderRadius: RADIUS.sm,
    alignItems: 'center',
    justifyContent: 'center',
    gap: 2,
  },
  calCellTop: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 2,
  },
  calMoreTxt: {
    fontSize: 9.5,
    fontWeight: '700',
    fontVariant: ['tabular-nums'],
  },
  calNumBadge: {
    width: 22,
    height: 22,
    borderRadius: 11,
    alignItems: 'center',
    justifyContent: 'center',
  },
  calDotsRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 2,
    height: 5,
  },
  calDot: {
    width: 4,
    height: 4,
    borderRadius: 2,
  },
  calAgendaBar: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    paddingHorizontal: 2,
  },
  calAddBtn: {
    paddingHorizontal: 10,
    paddingVertical: 5,
    borderRadius: RADIUS.pill,
  },
});
