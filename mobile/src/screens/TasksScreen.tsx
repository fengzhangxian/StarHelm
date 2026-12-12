import React, { useMemo, useState } from 'react';
import {
  FlatList,
  Pressable,
  RefreshControl,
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
import { RADIUS, type ThemePalette } from '../theme';
import type { ConnectionSnapshot, MobileTaskSummary, PairedHostRecord } from '../types';

type TaskFilter = 'attention' | 'active' | 'inbox' | 'done';

interface TasksScreenProps {
  theme: ThemePalette;
  host: PairedHostRecord | null;
  conn: ConnectionSnapshot;
  tasks: MobileTaskSummary[];
  cachedAt?: number;
  refreshing: boolean;
  syncingSources: boolean;
  onOpenHostSwitcher: () => void;
  onOpenQuickCreate: () => void;
  onRefresh: () => void;
  onSyncSources: () => void;
  onSelectTask: (task: MobileTaskSummary) => void;
  onQuickDispatch: (task: MobileTaskSummary) => void;
  onReconnect: () => void;
}

const ROUTE_SHORT: Record<string, string> = {
  lan: '局域网',
  tailscale: 'Tailscale',
  relay: '托管中继',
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

export function TasksScreen({
  theme,
  host,
  conn,
  tasks,
  cachedAt,
  refreshing,
  syncingSources,
  onOpenHostSwitcher,
  onOpenQuickCreate,
  onRefresh,
  onSyncSources,
  onSelectTask,
  onQuickDispatch,
  onReconnect,
}: TasksScreenProps) {
  const [filter, setFilter] = useState<TaskFilter>('attention');
  const [query, setQuery] = useState('');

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
    return tasks.filter(t => {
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
  }, [tasks, filter, query]);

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
    <View style={styles.root}>
      {/* Frosted Liquid Glass Header */}
      <View style={styles.header}>
        <Pressable
          onPress={() => {
            Haptics.selectionAsync().catch(() => {});
            onOpenHostSwitcher();
          }}
          style={styles.hostWrap}
        >
          <GlassSurface theme={theme} strong radius={RADIUS.pill}>
            <View style={styles.hostPillInner}>
              <View style={[styles.dot, { backgroundColor: dotColor, shadowColor: dotColor }]} />
              <Text style={[styles.hostName, { color: theme.text1 }]} numberOfLines={1}>
                {host?.hostName || '未配对电脑'}
              </Text>
              {conn.state === 'connected' && conn.routeKind && (
                <Text style={[styles.routeBadge, { color: theme.text3 }]}>
                  {ROUTE_SHORT[conn.routeKind]}
                </Text>
              )}
              <Ionicons name="chevron-down" size={14} color={theme.text3} />
            </View>
          </GlassSurface>
        </Pressable>

        <View style={styles.hdActions}>
          <Pressable
            disabled={conn.state !== 'connected' || syncingSources}
            onPress={() => {
              Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light).catch(() => {});
              onSyncSources();
            }}
            style={{ opacity: conn.state !== 'connected' ? 0.45 : 1 }}
          >
            <GlassSurface theme={theme} radius={RADIUS.pill}>
              <View style={styles.syncPillInner}>
                <Ionicons name="sync-outline" size={15} color={theme.text2} />
                <Text style={[styles.syncTxt, { color: theme.text2 }]}>
                  {syncingSources ? '同步中' : '同步来源'}
                </Text>
              </View>
            </GlassSurface>
          </Pressable>

          <Pressable
            disabled={conn.state !== 'connected'}
            onPress={() => {
              Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Medium).catch(() => {});
              onOpenQuickCreate();
            }}
            style={[
              styles.fab,
              {
                opacity: conn.state === 'connected' ? 1 : 0.45,
                shadowColor: theme.accent,
              },
            ]}
          >
            <LinearGradient
              colors={[theme.accent, theme.accent2]}
              start={{ x: 0, y: 0 }}
              end={{ x: 1, y: 1 }}
              style={[StyleSheet.absoluteFill, { borderRadius: 20 }]}
            />
            <Ionicons name="add" size={22} color={theme.accentFg} />
          </Pressable>
        </View>
      </View>

      {conn.state !== 'connected' && host && (
        <Pressable onPress={onReconnect} style={styles.offlineWrap}>
          <GlassSurface
            theme={theme}
            strong
            radius={RADIUS.md}
            style={{ borderColor: 'rgba(251, 191, 36, 0.35)' }}
          >
            <View style={styles.offlineBar}>
              <Ionicons name="cloud-offline-outline" size={16} color={theme.warn} />
              <Text style={[styles.offlineTxt, { color: theme.warn }]}>
                {conn.state === 'connecting'
                  ? '正在重连桌面端…'
                  : `电脑当前离线${cachedAt ? ` · 缓存 ${fmtAgo(cachedAt)}` : ''}`}
              </Text>
              <Text style={[styles.retryTxt, { color: theme.accent }]}>重连</Text>
            </View>
          </GlassSurface>
        </Pressable>
      )}

      {/* Glass Search Input */}
      <View style={styles.searchWrap}>
        <GlassSurface theme={theme} radius={RADIUS.md}>
          <View style={styles.searchRow}>
            <Ionicons name="search-outline" size={16} color={theme.text3} />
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
                <Ionicons name="close-circle" size={16} color={theme.text3} />
              </Pressable>
            ) : null}
          </View>
        </GlassSurface>
      </View>

      {/* Glass Filter Segment Row */}
      <View style={styles.tabs}>
        {(
          [
            ['attention', '需我处理', counts.attention],
            ['active', '进行中', counts.active],
            ['inbox', '待派发', counts.inbox],
            ['done', '已完成', counts.done],
          ] as Array<[TaskFilter, string, number]>
        ).map(([k, lbl, cnt]) => {
          const active = filter === k;
          return (
            <Pressable
              key={k}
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
                    fontSize: 13,
                    fontWeight: active ? '700' : '500',
                  }}
                >
                  {lbl}
                </Text>
                {cnt > 0 && (
                  <View
                    style={[
                      styles.cntBadge,
                      {
                        backgroundColor:
                          k === 'attention'
                            ? theme.warnSoft
                            : active
                              ? theme.accentSoft
                              : theme.sub,
                      },
                    ]}
                  >
                    <Text
                      style={{
                        color: k === 'attention' ? theme.warn : active ? theme.accent : theme.text2,
                        fontSize: 11,
                        fontWeight: '700',
                        fontVariant: ['tabular-nums'],
                      }}
                    >
                      {cnt}
                    </Text>
                  </View>
                )}
              </View>
            </Pressable>
          );
        })}
      </View>

      {/* Task List */}
      <FlatList
        data={filtered}
        keyExtractor={item => item.id}
        contentContainerStyle={styles.list}
        showsVerticalScrollIndicator={false}
        refreshControl={
          <RefreshControl refreshing={refreshing} onRefresh={onRefresh} tintColor={theme.accent} />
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
          const canQuickDispatch = conn.state === 'connected' && (item.status === 'inbox' || item.status === 'failed');

          return (
            <Pressable
              onPress={() => {
                Haptics.selectionAsync().catch(() => {});
                onSelectTask(item);
              }}
              style={({ pressed }) => [{ opacity: pressed ? 0.88 : 1 }]}
            >
              <GlassSurface theme={theme} radius={RADIUS.lg}>
                <View style={styles.cardInner}>
                  <View style={styles.cardTop}>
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

                  {(item.stationId || canQuickDispatch) && (
                    <View style={[styles.cardFoot, { borderTopColor: theme.border }]}>
                      <View style={styles.stationRow}>
                        {item.stationId ? (
                          <>
                            <Ionicons name="hardware-chip-outline" size={13} color={theme.text3} />
                            <Text style={{ color: theme.text3, fontSize: 12 }}>
                              {item.stationId}
                              {item.model ? ` · ${item.model}` : ''}
                            </Text>
                          </>
                        ) : (
                          <View />
                        )}
                      </View>
                      {canQuickDispatch && (
                        <Pressable
                          style={[styles.dispatchPill, { backgroundColor: theme.accentSoft }]}
                          onPress={e => {
                            e.stopPropagation();
                            Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light).catch(() => {});
                            onQuickDispatch(item);
                          }}
                        >
                          <Ionicons name="paper-plane-outline" size={12.5} color={theme.accent} />
                          <Text style={{ color: theme.accent, fontSize: 12.5, fontWeight: '700' }}>派发</Text>
                        </Pressable>
                      )}
                    </View>
                  )}
                </View>
              </GlassSurface>
            </Pressable>
          );
        }}
      />
    </View>
  );
}

const styles = StyleSheet.create({
  root: { flex: 1 },
  header: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    paddingHorizontal: 18,
    paddingTop: 10,
    paddingBottom: 10,
    gap: 10,
  },
  hostWrap: { flexShrink: 1 },
  hostPillInner: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingHorizontal: 13,
    paddingVertical: 9,
  },
  dot: {
    width: 8,
    height: 8,
    borderRadius: 4,
    shadowOpacity: 0.75,
    shadowRadius: 5,
    shadowOffset: { width: 0, height: 0 },
  },
  hostName: { fontSize: 14, fontWeight: '700', maxWidth: 136, letterSpacing: -0.2 },
  routeBadge: { fontSize: 11.5, fontWeight: '500' },
  hdActions: { flexDirection: 'row', alignItems: 'center', gap: 8 },
  syncPillInner: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    paddingHorizontal: 12,
    paddingVertical: 9,
  },
  syncTxt: { fontSize: 12.5, fontWeight: '600' },
  fab: {
    width: 38,
    height: 38,
    borderRadius: 19,
    alignItems: 'center',
    justifyContent: 'center',
    shadowOpacity: 0.38,
    shadowRadius: 12,
    shadowOffset: { width: 0, height: 4 },
    elevation: 5,
  },
  offlineWrap: { paddingHorizontal: 18, marginBottom: 10 },
  offlineBar: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingHorizontal: 14,
    paddingVertical: 10,
  },
  offlineTxt: { flex: 1, fontSize: 12.5, fontWeight: '500' },
  retryTxt: { fontSize: 12.5, fontWeight: '700' },
  searchWrap: { paddingHorizontal: 18, marginBottom: 12 },
  searchRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingHorizontal: 14,
    height: 42,
  },
  searchInput: { flex: 1, fontSize: 14, paddingVertical: 0 },
  tabs: {
    flexDirection: 'row',
    paddingHorizontal: 18,
    gap: 8,
    marginBottom: 12,
  },
  tabPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 13,
    paddingVertical: 7,
    borderRadius: RADIUS.pill,
    borderWidth: 1,
  },
  cntBadge: {
    paddingHorizontal: 6,
    paddingVertical: 1.5,
    borderRadius: RADIUS.pill,
    minWidth: 20,
    alignItems: 'center',
  },
  list: {
    paddingHorizontal: 18,
    paddingTop: 2,
    paddingBottom: 104,
    gap: 12,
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
  cardInner: { padding: 16, gap: 10 },
  cardTop: { flexDirection: 'row', alignItems: 'center', gap: 7, flexWrap: 'wrap' },
  badge: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    paddingHorizontal: 9,
    paddingVertical: 3.5,
    borderRadius: RADIUS.pill,
  },
  badgeDot: { width: 5.5, height: 5.5, borderRadius: 3 },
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
  cardTitle: { fontSize: 15.5, fontWeight: '700', lineHeight: 22, letterSpacing: -0.2 },
  cpAlert: {
    flexDirection: 'row',
    alignItems: 'flex-start',
    gap: 7,
    paddingHorizontal: 11,
    paddingVertical: 8,
    borderRadius: RADIUS.sm,
  },
  summary: { fontSize: 13.5, lineHeight: 20 },
  cardFoot: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    marginTop: 2,
    paddingTop: 10,
    borderTopWidth: StyleSheet.hairlineWidth,
  },
  stationRow: { flexDirection: 'row', alignItems: 'center', gap: 5 },
  dispatchPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    paddingHorizontal: 12,
    paddingVertical: 6,
    borderRadius: RADIUS.pill,
  },
});
