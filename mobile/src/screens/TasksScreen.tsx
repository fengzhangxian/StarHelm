import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  Animated,
  Easing,
  FlatList,
  PanResponder,
  Pressable,
  RefreshControl,
  ScrollView,
  StyleSheet,
  Text,
  TextInput,
  View,
} from 'react-native';
import { LinearGradient } from 'expo-linear-gradient';
import * as Haptics from 'expo-haptics';
import { Ionicons } from '@expo/vector-icons';
import { GlassSurface } from '../components/LiquidGlass';
import { stripMarkdownPreview } from '../components/MarkdownView';
import { formatDueBadge, sortTasksByUpdatedDesc } from '../utils/agentSteps';
import { RADIUS, type ThemePalette } from '../theme';
import type {
  ConnectionSnapshot,
  MobileStationOption,
  MobileTaskSummary,
  PairedHostRecord,
} from '../types';

type TaskFilter = 'attention' | 'active' | 'inbox' | 'done';

interface TasksScreenProps {
  theme: ThemePalette;
  host: PairedHostRecord | null;
  conn: ConnectionSnapshot;
  tasks: MobileTaskSummary[];
  stations: MobileStationOption[];
  cachedAt?: number;
  refreshing: boolean;
  syncingSources: boolean;
  onOpenHostSwitcher: () => void;
  onOpenQuickCreate: () => void;
  onRefresh: () => void;
  onSyncSources: () => void;
  onSelectTask: (task: MobileTaskSummary) => void;
  onDispatchTasks: (tasks: MobileTaskSummary[], stationId?: string) => void;
  onReconnect: () => void;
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

function fmtAgo(ts?: number): string {
  if (!ts) return '';
  const s = Math.max(0, Math.floor((Date.now() - ts) / 1000));
  if (s < 60) return '刚刚';
  if (s < 3600) return `${Math.floor(s / 60)} 分钟前`;
  return `${Math.floor(s / 3600)} 小时前`;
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
  disabled,
  onDragStart,
  onDragMove,
  onDragEnd,
}: {
  theme: ThemePalette;
  label?: string;
  disabled?: boolean;
  onDragStart: (pageX: number, pageY: number) => void;
  onDragMove: (pageX: number, pageY: number) => void;
  onDragEnd: (pageX: number, pageY: number) => void;
}) {
  const cbRef = useRef({ onDragStart, onDragMove, onDragEnd, disabled });
  cbRef.current = { onDragStart, onDragMove, onDragEnd, disabled };
  const activeRef = useRef(false);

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
      hitSlop={{ top: 8, bottom: 8, left: 8, right: 8 }}
      style={[
        styles.dragGrip,
        {
          backgroundColor: theme.sub,
          borderColor: theme.border,
          opacity: disabled ? 0.4 : 1,
        },
      ]}
    >
      <Ionicons name="move-outline" size={13} color={theme.text2} />
      {label ? <Text style={{ color: theme.text2, fontSize: 11.5, fontWeight: '600' }}>{label}</Text> : null}
    </View>
  );
}

export function TasksScreen({
  theme,
  host,
  conn,
  tasks,
  stations,
  cachedAt,
  refreshing,
  syncingSources,
  onOpenHostSwitcher,
  onOpenQuickCreate,
  onRefresh,
  onSyncSources,
  onSelectTask,
  onDispatchTasks,
  onReconnect,
}: TasksScreenProps) {
  const [filter, setFilter] = useState<TaskFilter>('attention');
  const [query, setQuery] = useState('');
  const [selectMode, setSelectMode] = useState(false);
  const [selectedIds, setSelectedIds] = useState<string[]>([]);

  // Active touch drag state (ghost badge + magnetic station drop target)
  const [dragTasks, setDragTasks] = useState<MobileTaskSummary[] | null>(null);
  const [dragPos, setDragPos] = useState<{ x: number; y: number } | null>(null);
  const [hoverStationId, setHoverStationId] = useState<string | null>(null);
  const rootOriginRef = useRef<{ x: number; y: number }>({ x: 0, y: 0 });
  const rootRef = useRef<View | null>(null);
  const stationRefs = useRef<Record<string, View | null>>({});
  const stationRectsRef = useRef<Record<string, DropRect>>({});
  const hoverStationRef = useRef<string | null>(null);

  const online = conn.state === 'connected';
  const readyStations = useMemo(() => stations.filter(s => s.ready), [stations]);

  // Zero-jitter connection UX: NEVER flash a layout-shifting reconnect banner during quick cold-start
  // or foreground resume probes; only reveal offline banner after persistent offline >= 2000ms.
  const [showOfflineBar, setShowOfflineBar] = useState(false);
  const dotPulse = useRef(new Animated.Value(1)).current;
  useEffect(() => {
    if (conn.state === 'offline' && host) {
      const t = setTimeout(() => setShowOfflineBar(true), 2000);
      return () => clearTimeout(t);
    }
    setShowOfflineBar(false);
    return undefined;
  }, [conn.state, host?.hostId]);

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
    let attention = 0;
    let active = 0;
    let inbox = 0;
    let done = 0;
    for (const t of tasks) {
      if (t.status === 'needs_me' || t.status === 'review' || t.status === 'failed' || t.hasCheckpoint) {
        attention++;
      } else if (t.status === 'running' || t.status === 'queued') {
        active++;
      } else if (t.status === 'inbox') {
        inbox++;
      } else if (t.status === 'done') {
        done++;
      }
    }
    return { attention, active, inbox, done };
  }, [tasks]);

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase();
    const matched = tasks.filter(t => {
      if (filter === 'attention') {
        if (!(t.status === 'needs_me' || t.status === 'review' || t.status === 'failed' || t.hasCheckpoint)) {
          return false;
        }
      } else if (filter === 'active') {
        if (!(t.status === 'running' || t.status === 'queued')) return false;
      } else if (filter === 'inbox') {
        if (t.status !== 'inbox') return false;
      } else if (filter === 'done') {
        if (t.status !== 'done') return false;
      }
      if (!q) return true;
      return (
        t.title.toLowerCase().includes(q) ||
        (t.repoName || '').toLowerCase().includes(q) ||
        (t.sourceLabel || '').toLowerCase().includes(q)
      );
    });
    return sortTasksByUpdatedDesc(matched);
  }, [tasks, filter, query]);

  const selectedTaskList = useMemo(() => {
    if (selectedIds.length === 0) return [];
    const byId = new Map(tasks.map(t => [t.id, t]));
    return selectedIds.map(id => byId.get(id)).filter((t): t is MobileTaskSummary => Boolean(t));
  }, [selectedIds, tasks]);

  const showStationDock = online && readyStations.length > 0 && (selectedTaskList.length > 0 || Boolean(dragTasks));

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

  const hitTestStation = useCallback((pageX: number, pageY: number): string | null => {
    const PAD = 10;
    for (const [sid, r] of Object.entries(stationRectsRef.current)) {
      if (pageX >= r.x - PAD && pageX <= r.x + r.w + PAD && pageY >= r.y - PAD && pageY <= r.y + r.h + PAD) {
        return sid;
      }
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

  const dotColor =
    conn.state === 'connected' ? theme.ok : conn.state === 'connecting' ? theme.warn : theme.text3;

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
          style={[styles.hostWrap, { borderRadius: RADIUS.pill, overflow: 'hidden' }]}
        >
          <GlassSurface theme={theme} strong radius={RADIUS.pill}>
            <View style={styles.hostPillInner}>
              <Animated.View style={[styles.dot, { backgroundColor: dotColor, opacity: dotPulse }]} />
              <Text style={[styles.hostName, { color: theme.text1 }]} numberOfLines={1}>
                {host?.hostName || '未配对电脑'}
              </Text>
              {conn.state === 'connected' && conn.routeKind ? (
                <Text style={[styles.routeBadge, { color: theme.text3 }]}>
                  {ROUTE_SHORT[conn.routeKind]}
                </Text>
              ) : conn.state === 'connecting' ? (
                <Text style={[styles.routeBadge, { color: theme.warn }]}>连接中</Text>
              ) : conn.state === 'offline' ? (
                <Text style={[styles.routeBadge, { color: theme.text3 }]}>离线</Text>
              ) : null}
              <Ionicons name="chevron-down" size={13} color={theme.text3} />
            </View>
          </GlassSurface>
        </Pressable>

        <View style={styles.hdActions}>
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
                  name={selectMode ? 'checkmark-done' : 'checkbox-outline'}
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
            disabled={!online || syncingSources}
            onPress={() => {
              Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light).catch(() => {});
              onSyncSources();
            }}
            style={{ opacity: online ? 1 : 0.4 }}
          >
            <GlassSurface theme={theme} radius={RADIUS.pill}>
              <View style={styles.syncPillInner}>
                <Ionicons name="sync-outline" size={14} color={theme.text2} />
                <Text style={[styles.syncTxt, { color: theme.text2 }]}>
                  {syncingSources ? '同步中' : '同步'}
                </Text>
              </View>
            </GlassSurface>
          </Pressable>

          <Pressable
            disabled={!online}
            onPress={() => {
              Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Medium).catch(() => {});
              onOpenQuickCreate();
            }}
            style={[styles.fab, { opacity: online ? 1 : 0.4 }]}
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

      {showOfflineBar && conn.state === 'offline' && host && (
        <Pressable onPress={onReconnect} style={styles.offlineWrap}>
          <GlassSurface
            theme={theme}
            strong
            radius={RADIUS.md}
            style={{ borderColor: theme.warnBorder }}
          >
            <View style={styles.offlineBar}>
              <Ionicons name="cloud-offline-outline" size={15} color={theme.warn} />
              <Text style={[styles.offlineTxt, { color: theme.warn }]}>
                {`电脑当前离线${cachedAt ? ` · 缓存 ${fmtAgo(cachedAt)}` : ''}`}
              </Text>
              <Text style={[styles.retryTxt, { color: theme.accent }]}>重连</Text>
            </View>
          </GlassSurface>
        </Pressable>
      )}

      {/* Search Bar */}
      <View style={styles.searchWrap}>
        <GlassSurface theme={theme} radius={RADIUS.md}>
          <View style={styles.searchRow}>
            <Ionicons name="search-outline" size={15} color={theme.text3} />
            <TextInput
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
            ) : null}
          </View>
        </GlassSurface>
      </View>

      {/* Single-Row Even Filter Tabs */}
      <View style={styles.tabs}>
        {(
          [
            ['attention', '需处理', counts.attention],
            ['active', '进行中', counts.active],
            ['inbox', '待派发', counts.inbox],
            ['done', '已完成', counts.done],
          ] as Array<[TaskFilter, string, number]>
        ).map(([k, lbl, cnt]) => {
          const active = filter === k;
          return (
            <Pressable
              key={k}
              style={{ flex: 1 }}
              onPress={() => {
                Haptics.selectionAsync().catch(() => {});
                setFilter(k);
              }}
            >
              <View
                style={[
                  styles.tabPill,
                  {
                    backgroundColor: active ? theme.accentSoft : theme.glassBg,
                    borderColor: active ? theme.accent : theme.glassBorder,
                  },
                ]}
              >
                <Text
                  style={{
                    color: active ? theme.accent : theme.text2,
                    fontSize: 12.5,
                    fontWeight: active ? '700' : '500',
                  }}
                  numberOfLines={1}
                >
                  {lbl}
                </Text>
                {cnt > 0 && (
                  <Text
                    style={{
                      color: k === 'attention' ? theme.warn : active ? theme.accent : theme.text3,
                      fontSize: 11,
                      fontWeight: '700',
                      fontVariant: ['tabular-nums'],
                    }}
                  >
                    {cnt}
                  </Text>
                )}
              </View>
            </Pressable>
          );
        })}
      </View>

      {/* Multi-Select Action Strip (1 crisp row) */}
      {(selectMode || selectedIds.length > 0) && (
        <View style={styles.selBarWrap}>
          <GlassSurface theme={theme} strong radius={RADIUS.md} style={{ borderColor: theme.accent }}>
            <View style={styles.selBar}>
              <Text style={{ color: theme.text1, fontSize: 12.5, fontWeight: '700' }}>
                已选 {selectedTaskList.length} 项
              </Text>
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
                    label="拖到工位"
                    disabled={!online}
                    onDragStart={(x, y) => startDrag(selectedTaskList, x, y)}
                    onDragMove={moveDrag}
                    onDragEnd={(x, y) => endDrag(x, y, selectedTaskList)}
                  />
                )}
              </View>
            </View>
          </GlassSurface>
        </View>
      )}

      {/* Task List — ALWAYS keep RefreshControl mounted (never unmount mid-touch on Android!) */}
      <FlatList
        data={filtered}
        keyExtractor={item => item.id}
        scrollEnabled={!dragTasks}
        contentContainerStyle={[
          styles.list,
          showStationDock && { paddingBottom: 176 },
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
                {filter === 'attention'
                  ? '暂无待处理事项'
                  : filter === 'active'
                    ? '当前没有执行中的任务'
                    : filter === 'inbox'
                      ? '收件箱已清空'
                      : '暂无已完成记录'}
              </Text>
            </View>
          </GlassSurface>
        }
        renderItem={({ item }) => {
          const st = STATUS_BADGE[item.status] || { label: item.status, tone: 'muted' as const };
          const c = badgeColors(st.tone);
          const canQuickDispatch = online && (item.status === 'inbox' || item.status === 'failed');
          const isSelected = selectedIds.includes(item.id);
          const dragPayload =
            isSelected && selectedTaskList.length > 1 ? selectedTaskList : [item];
          const dueBadge = formatDueBadge(item.dueAt, item.status === 'done');

          return (
            <Pressable
              onPress={() => {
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
                  <View style={styles.cardTop}>
                    {(selectMode || selectedIds.length > 0) && (
                      <Ionicons
                        name={isSelected ? 'checkmark-circle' : 'ellipse-outline'}
                        size={19}
                        color={isSelected ? theme.accent : theme.text3}
                      />
                    )}
                    <View style={[styles.badge, { backgroundColor: c.bg }]}>
                      <View style={[styles.badgeDot, { backgroundColor: c.fg }]} />
                      <Text style={{ color: c.fg, fontSize: 11.5, fontWeight: '600' }}>{st.label}</Text>
                    </View>
                    {item.repoName ? (
                      <View style={[styles.metaChip, { backgroundColor: theme.sub }]}>
                        <Ionicons name="git-branch-outline" size={11} color={theme.text3} />
                        <Text style={[styles.metaChipTxt, { color: theme.text2 }]}>{item.repoName}</Text>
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
                          size={11}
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
                    {item.splitCount && item.splitCount > 0 ? (
                      <View style={[styles.metaChip, { backgroundColor: theme.accentSoft }]}>
                        <Ionicons name="layers-outline" size={10.5} color={theme.accent} />
                        <Text style={[styles.metaChipTxt, { color: theme.accent, fontWeight: '600' }]}>
                          已拆 {item.splitCount}
                        </Text>
                      </View>
                    ) : null}
                    {item.sourceLabel ? (
                      <Text style={[styles.srcLabel, { color: theme.text3 }]} numberOfLines={1}>
                        {item.sourceLabel}
                      </Text>
                    ) : null}
                  </View>

                  <Text style={[styles.cardTitle, { color: theme.text1 }]} numberOfLines={2}>
                    {item.title}
                  </Text>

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

                  {(item.stationId || canQuickDispatch || (online && item.status !== 'done')) && (
                    <View style={[styles.cardFoot, { borderTopColor: theme.border }]}>
                      <View style={styles.stationRow}>
                        {item.stationId ? (
                          <>
                            <Ionicons name="hardware-chip-outline" size={13} color={theme.text3} />
                            <Text style={{ color: theme.text3, fontSize: 12 }} numberOfLines={1}>
                              {item.stationId}
                              {item.model ? ` · ${item.model}` : ''}
                            </Text>
                          </>
                        ) : (
                          <Text style={{ color: theme.text3, fontSize: 11.5 }}>长按多选或右侧拖拽</Text>
                        )}
                      </View>
                      <View style={styles.cardFootActs}>
                        {online && readyStations.length > 0 && item.status !== 'done' && (
                          <TaskDragGrip
                            theme={theme}
                            label={isSelected && selectedTaskList.length > 1 ? `拖 ${selectedTaskList.length} 项` : '拖拽'}
                            onDragStart={(x, y) => startDrag(dragPayload, x, y)}
                            onDragMove={moveDrag}
                            onDragEnd={(x, y) => endDrag(x, y, dragPayload)}
                          />
                        )}
                        {canQuickDispatch && (
                          <Pressable
                            style={[styles.dispatchPill, { backgroundColor: theme.accentSoft }]}
                            onPress={e => {
                              e.stopPropagation();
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
          );
        }}
      />

      {/* Desktop-Style Floating Station Drop Dock (appears during drag OR multi-select!) */}
      {showStationDock && (
        <View
          style={styles.stationDockWrap}
          onLayout={() => {
            setTimeout(measureDropTargets, 40);
          }}
        >
          <GlassSurface
            theme={theme}
            strong
            radius={RADIUS.xl}
            style={{ borderColor: dragTasks ? theme.accent : theme.glassBorder }}
          >
            <View style={styles.stationDockInner}>
              <View style={styles.stationDockHead}>
                <Ionicons name="hardware-chip-outline" size={13.5} color={theme.accent} />
                <Text style={{ color: theme.text2, fontSize: 12, fontWeight: '600', flex: 1 }}>
                  {dragTasks
                    ? `拖放到下方工位派发（${dragTasks.length} 个任务）`
                    : `点选或拖放到工位批量派发（已选 ${selectedTaskList.length} 项）`}
                </Text>
              </View>
              <ScrollView
                horizontal
                showsHorizontalScrollIndicator={false}
                contentContainerStyle={styles.stationDockRow}
              >
                {readyStations.map(st => {
                  const isHover = hoverStationId === st.id;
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
                        onPress={() => {
                          if (selectedTaskList.length === 0) return;
                          Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Medium).catch(() => {});
                          onDispatchTasks(selectedTaskList, st.id);
                          exitSelectMode();
                        }}
                        style={[
                          styles.stationDropChip,
                          {
                            backgroundColor: isHover ? theme.accent : theme.sub,
                            borderColor: isHover ? theme.accent : theme.border,
                            transform: [{ scale: isHover ? 1.06 : 1 }],
                          },
                        ]}
                      >
                        <View
                          style={[
                            styles.stationLiveDot,
                            { backgroundColor: isHover ? theme.accentFg : theme.ok },
                          ]}
                        />
                        <Text
                          style={{
                            color: isHover ? theme.accentFg : theme.text1,
                            fontSize: 12.5,
                            fontWeight: '700',
                          }}
                        >
                          {st.name}
                        </Text>
                      </Pressable>
                    </View>
                  );
                })}
              </ScrollView>
            </View>
          </GlassSurface>
        </View>
      )}

      {/* Floating Drag Ghost Badge tracking user's finger */}
      {dragTasks && dragPos && (
        <View
          pointerEvents="none"
          style={[
            styles.dragGhost,
            {
              left: Math.max(16, dragPos.x - rootOriginRef.current.x - 84),
              top: Math.max(16, dragPos.y - rootOriginRef.current.y - 34),
              backgroundColor: theme.glassBgStrong,
              borderColor: hoverStationId ? theme.ok : theme.accent,
            },
          ]}
        >
          <Ionicons
            name={hoverStationId ? 'checkmark-circle' : 'paper-plane'}
            size={14}
            color={hoverStationId ? theme.ok : theme.accent}
          />
          <Text style={{ color: theme.text1, fontSize: 12.5, fontWeight: '700', maxWidth: 150 }} numberOfLines={1}>
            {dragTasks.length > 1 ? `派发 ${dragTasks.length} 个任务` : dragTasks[0].title}
          </Text>
        </View>
      )}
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
  hostWrap: { flexShrink: 1 },
  hostPillInner: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 7,
    paddingHorizontal: 11,
    paddingVertical: 8,
  },
  dot: {
    width: 7,
    height: 7,
    borderRadius: 4,
  },
  hostName: { fontSize: 13.5, fontWeight: '700', maxWidth: 110, letterSpacing: -0.2 },
  routeBadge: { fontSize: 11, fontWeight: '500' },
  hdActions: { flexDirection: 'row', alignItems: 'center', gap: 6 },
  syncPillInner: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 10,
    paddingVertical: 8,
  },
  syncTxt: { fontSize: 12, fontWeight: '600' },
  fab: {
    width: 34,
    height: 34,
    borderRadius: 17,
    alignItems: 'center',
    justifyContent: 'center',
  },
  offlineWrap: { paddingHorizontal: 16, marginBottom: 8 },
  offlineBar: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingHorizontal: 12,
    paddingVertical: 9,
  },
  offlineTxt: { flex: 1, fontSize: 12.5, fontWeight: '500' },
  retryTxt: { fontSize: 12.5, fontWeight: '700' },
  searchWrap: { paddingHorizontal: 16, marginBottom: 10 },
  searchRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingHorizontal: 13,
    height: 40,
  },
  searchInput: { flex: 1, fontSize: 13.5, paddingVertical: 0 },
  tabs: {
    flexDirection: 'row',
    paddingHorizontal: 16,
    gap: 6,
    marginBottom: 10,
  },
  tabPill: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 4,
    paddingHorizontal: 6,
    paddingVertical: 7,
    borderRadius: RADIUS.pill,
    borderWidth: 1,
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
  list: {
    paddingHorizontal: 16,
    paddingTop: 2,
    paddingBottom: 104,
    gap: 10,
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
  cardInner: { padding: 14, gap: 9 },
  cardTop: { flexDirection: 'row', alignItems: 'center', gap: 6, flexWrap: 'wrap' },
  badge: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    paddingHorizontal: 8,
    paddingVertical: 3,
    borderRadius: RADIUS.pill,
  },
  badgeDot: { width: 5, height: 5, borderRadius: 3 },
  metaChip: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 8,
    paddingVertical: 3,
    borderRadius: RADIUS.pill,
  },
  metaChipTxt: { fontSize: 11.5, fontWeight: '500' },
  srcLabel: { fontSize: 11.5, flexShrink: 1 },
  cardTitle: { fontSize: 15, fontWeight: '700', lineHeight: 21, letterSpacing: -0.2 },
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
    marginTop: 2,
    paddingTop: 9,
    borderTopWidth: StyleSheet.hairlineWidth,
  },
  stationRow: { flexDirection: 'row', alignItems: 'center', gap: 5, flex: 1 },
  cardFootActs: { flexDirection: 'row', alignItems: 'center', gap: 6 },
  dragGrip: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 9,
    paddingVertical: 5,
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
  stationDockWrap: {
    position: 'absolute',
    left: 14,
    right: 14,
    bottom: 78,
    zIndex: 20,
  },
  stationDockInner: {
    paddingHorizontal: 12,
    paddingVertical: 10,
    gap: 8,
  },
  stationDockHead: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
  },
  stationDockRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingRight: 4,
  },
  stationDropChip: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 12,
    paddingVertical: 8,
    borderRadius: RADIUS.pill,
    borderWidth: 1,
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
    zIndex: 99,
  },
});
