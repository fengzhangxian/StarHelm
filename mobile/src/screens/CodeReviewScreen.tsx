import React, { useMemo, useState } from 'react';
import {
  ActivityIndicator,
  Alert,
  FlatList,
  Pressable,
  RefreshControl,
  ScrollView,
  StyleSheet,
  Text,
  TextInput,
  View,
} from 'react-native';
import * as Haptics from 'expo-haptics';
import { Ionicons } from '@expo/vector-icons';
import { BottomSheet } from '../components/BottomSheet';
import { GlassButton, GlassSurface } from '../components/LiquidGlass';
import { stripMarkdownPreview } from '../components/MarkdownView';
import { RADIUS, type ThemePalette } from '../theme';
import type { CodeReviewItem } from '../types';

interface CodeReviewScreenProps {
  theme: ThemePalette;
  items: CodeReviewItem[];
  repos?: Array<{ name: string; path?: string }>;
  online: boolean;
  refreshing: boolean;
  onSync: () => void;
  onTriggerManual: (input: string) => Promise<void>;
  onSelect: (item: CodeReviewItem) => void;
}

type CRFilterKey = 'all' | 'pending' | 'active' | 'issues' | 'passed';

const CR_STATUS_LABEL: Record<string, string> = {
  queued: '排队中',
  reviewing: '评审中',
  awaiting_confirm: '待确认',
  draft_saved: '云效草稿',
  passed: '已通过',
  commented: '已提意见',
  rejected: '未通过',
  manual_taken: '已人工审',
  skipped: '已忽略',
  closed: '已关闭',
  failed: '评审失败',
};

function relTime(iso?: string): string {
  if (!iso) return '';
  const t = Date.parse(iso);
  if (!Number.isFinite(t)) return '';
  const sec = Math.max(0, Math.floor((Date.now() - t) / 1000));
  if (sec < 60) return '刚刚';
  if (sec < 3600) return `${Math.floor(sec / 60)}分钟前`;
  if (sec < 86400) return `${Math.floor(sec / 3600)}小时前`;
  return `${Math.floor(sec / 86400)}天前`;
}

export function CodeReviewScreen({
  theme,
  items,
  repos = [],
  online,
  refreshing,
  onSync,
  onTriggerManual,
  onSelect,
}: CodeReviewScreenProps) {
  const [triggerOpen, setTriggerOpen] = useState(false);
  const [mrInput, setMrInput] = useState('');
  const [submitting, setSubmitting] = useState(false);
  const [search, setSearch] = useState('');
  const [filter, setFilter] = useState<CRFilterKey>('all');

  const counts = useMemo(
    () => ({
      all: items.length,
      pending: items.filter(x => x.status === 'awaiting_confirm' || x.status === 'draft_saved' || x.status === 'failed').length,
      active: items.filter(x => x.status === 'queued' || x.status === 'reviewing').length,
      issues: items.filter(x => x.verdict === 'issues' || x.status === 'commented' || x.status === 'rejected').length,
      passed: items.filter(x => x.status === 'passed').length,
    }),
    [items],
  );

  const filtered = useMemo(() => {
    const q = search.trim().toLowerCase();
    return items.filter(it => {
      if (filter === 'pending' && !['awaiting_confirm', 'draft_saved', 'failed'].includes(it.status)) return false;
      if (filter === 'active' && !['queued', 'reviewing'].includes(it.status)) return false;
      if (filter === 'issues' && !(it.verdict === 'issues' || it.status === 'commented' || it.status === 'rejected')) return false;
      if (filter === 'passed' && it.status !== 'passed') return false;
      if (q) {
        const hay = `${it.repoName || ''} #${it.localId || ''} ${it.title || ''} ${it.authorName || ''} ${it.sourceBranch || ''} ${it.targetBranch || ''}`.toLowerCase();
        if (!hay.includes(q)) return false;
      }
      return true;
    });
  }, [items, filter, search]);

  const handleTrigger = async () => {
    const raw = mrInput.trim();
    if (!raw || submitting) return;
    setSubmitting(true);
    try {
      await onTriggerManual(raw);
      Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
      setMrInput('');
      setTriggerOpen(false);
    } catch (e) {
      Alert.alert('发起评审失败', e instanceof Error ? e.message : String(e));
    } finally {
      setSubmitting(false);
    }
  };

  const filterChips: ReadonlyArray<readonly [CRFilterKey, string]> = [
    ['all', '全部'],
    ['pending', '待确认'],
    ['active', '进行中'],
    ['issues', '有问题'],
    ['passed', '已通过'],
  ];

  return (
    <View style={styles.root}>
      <View style={styles.header}>
        <Text style={[styles.title, { color: theme.text1 }]}>代码评审</Text>
        <View style={styles.acts}>
          <Pressable
            disabled={!online || refreshing}
            onPress={() => {
              Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light).catch(() => {});
              onSync();
            }}
            style={{ opacity: online ? 1 : 0.45 }}
          >
            <GlassSurface theme={theme} radius={RADIUS.pill}>
              <View style={styles.pillInner}>
                <Ionicons name="sync-outline" size={14} color={theme.text2} />
                <Text style={{ color: theme.text2, fontSize: 12.5, fontWeight: '600' }}>
                  {refreshing ? '同步中' : '同步'}
                </Text>
              </View>
            </GlassSurface>
          </Pressable>

          <GlassButton
            theme={theme}
            variant="primary"
            size="sm"
            icon="add"
            label="发起评审"
            disabled={!online}
            onPress={() => setTriggerOpen(true)}
          />
        </View>
      </View>

      {/* Search + Status Filter Chips */}
      <View style={styles.ctrlWrap}>
        <View style={[styles.searchBox, { backgroundColor: theme.sub, borderColor: theme.border }]}>
          <Ionicons name="search-outline" size={15} color={theme.text3} />
          <TextInput
            style={[styles.searchInput, { color: theme.text1 }]}
            value={search}
            onChangeText={setSearch}
            placeholder="搜索仓库 / #编号 / 标题 / 提交人"
            placeholderTextColor={theme.text3}
            returnKeyType="search"
          />
          {search.length > 0 && (
            <Pressable onPress={() => setSearch('')} hitSlop={8}>
              <Ionicons name="close-circle" size={15} color={theme.text3} />
            </Pressable>
          )}
        </View>

        <ScrollView
          horizontal
          showsHorizontalScrollIndicator={false}
          contentContainerStyle={styles.filterRow}
        >
          {filterChips.map(([key, lbl]) => {
            const active = filter === key;
            const cnt = counts[key];
            return (
              <Pressable
                key={key}
                onPress={() => {
                  Haptics.selectionAsync().catch(() => {});
                  setFilter(key);
                }}
                style={[
                  styles.filterChip,
                  {
                    backgroundColor: active ? theme.accentSoft : theme.sub,
                    borderColor: active ? theme.accentBorder : theme.border,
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
                  {lbl}
                  {cnt > 0 ? ` ${cnt}` : ''}
                </Text>
              </Pressable>
            );
          })}
        </ScrollView>
      </View>

      <FlatList
        data={filtered}
        keyExtractor={it => it.id}
        contentContainerStyle={styles.list}
        showsVerticalScrollIndicator={false}
        refreshControl={
          <RefreshControl
            refreshing={refreshing}
            onRefresh={onSync}
            tintColor={theme.accent}
            colors={[theme.accent]}
            progressBackgroundColor={theme.bg}
          />
        }
        ListEmptyComponent={
          <GlassSurface theme={theme} radius={RADIUS.lg} style={styles.emptyCard}>
            <View style={styles.emptyInner}>
              <View style={[styles.emptyIcon, { backgroundColor: theme.sub }]}>
                <Ionicons name="git-pull-request-outline" size={24} color={theme.text3} />
              </View>
              <Text style={{ color: theme.text2, fontSize: 14, fontWeight: '600' }}>
                {items.length > 0 ? '当前筛选下没有匹配的 MR' : '暂无代码评审记录'}
              </Text>
              <Text style={{ color: theme.text3, fontSize: 12.5, textAlign: 'center', lineHeight: 19, paddingHorizontal: 18 }}>
                {items.length > 0
                  ? '切换状态筛选或清空搜索词即可查看全部记录'
                  : '桌面端同步云效 MR 后会自动展示，也可以点击右上角「发起评审」手动触发 AI 审查'}
              </Text>
            </View>
          </GlassSurface>
        }
        renderItem={({ item }) => {
          const isAttention = item.status === 'awaiting_confirm' || item.status === 'draft_saved';
          const isWorking = item.status === 'reviewing' || item.status === 'queued';
          const isOk = item.status === 'passed';
          const isErr = item.status === 'failed' || item.status === 'rejected';
          const stBg = isAttention
            ? theme.warnSoft
            : isOk
              ? theme.okSoft
              : isErr
                ? theme.errSoft
                : isWorking
                  ? theme.accentSoft
                  : theme.sub;
          const stFg = isAttention
            ? theme.warn
            : isOk
              ? theme.ok
              : isErr
                ? theme.err
                : isWorking
                  ? theme.accent
                  : theme.text2;
          const findingsList = item.findings || [];
          const findingsCnt = findingsList.length;
          const blockerCnt = findingsList.filter(f => f.included !== false && f.severity === 'blocker').length;
          const liveStage = isWorking ? (item.progressText || item.stage || '') : '';
          const ts = relTime(item.updatedAt || item.lastReviewedAt);

          return (
            <Pressable
              onPress={() => {
                Haptics.selectionAsync().catch(() => {});
                onSelect(item);
              }}
              style={({ pressed }) => [{ opacity: pressed ? 0.88 : 1 }]}
            >
              <GlassSurface theme={theme} radius={RADIUS.lg}>
                <View style={styles.cardInner}>
                  <View style={styles.cardTop}>
                    <View style={[styles.badge, { backgroundColor: stBg }]}>
                      {item.status === 'reviewing' && (
                        <ActivityIndicator size={10} color={stFg} />
                      )}
                      <Text style={{ color: stFg, fontSize: 11.5, fontWeight: '700' }}>
                        {CR_STATUS_LABEL[item.status] || item.status}
                      </Text>
                    </View>
                    <View style={[styles.repoChip, { backgroundColor: theme.sub }]}>
                      <Text style={{ color: theme.text2, fontSize: 12, fontWeight: '600' }}>
                        {item.repoName} #{item.localId}
                      </Text>
                    </View>
                    {item.highRisk && (
                      <View style={[styles.badge, { backgroundColor: theme.warnSoft }]}>
                        <Ionicons name="warning-outline" size={12} color={theme.warn} />
                        <Text style={{ color: theme.warn, fontSize: 11, fontWeight: '700' }}>高风险</Text>
                      </View>
                    )}
                    {ts ? (
                      <Text style={{ color: theme.text3, fontSize: 11, marginLeft: 'auto' }}>{ts}</Text>
                    ) : null}
                  </View>

                  <Text style={[styles.cardTitle, { color: theme.text1 }]} numberOfLines={2}>
                    {item.title || item.displayTitle}
                  </Text>

                  {(item.sourceBranch || item.targetBranch) && (
                    <Text style={{ color: theme.text3, fontSize: 11.5 }} numberOfLines={1}>
                      {item.sourceBranch || '?'} → {item.targetBranch || '?'}
                    </Text>
                  )}

                  {liveStage ? (
                    <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '600' }} numberOfLines={1}>
                      {liveStage}
                    </Text>
                  ) : null}

                  {item.status === 'failed' && item.errorMsg ? (
                    <Text style={{ color: theme.err, fontSize: 12 }} numberOfLines={2}>
                      ⚠ {item.errorMsg}
                    </Text>
                  ) : null}

                  <View style={styles.cardMetaRow}>
                    <Text style={{ color: theme.text3, fontSize: 12 }}>
                      {item.authorName ? `${item.authorName} · ` : ''}
                      {item.changedFiles || 0} 文件 ·{' '}
                      <Text style={{ color: theme.ok, fontWeight: '600' }}>+{item.addedLines || 0}</Text>
                      {' / '}
                      <Text style={{ color: theme.err, fontWeight: '600' }}>-{item.deletedLines || 0}</Text>
                    </Text>
                    {blockerCnt > 0 ? (
                      <Text style={{ color: theme.err, fontSize: 12, fontWeight: '700' }}>
                        {blockerCnt} 需修改 / {findingsCnt} 条
                      </Text>
                    ) : findingsCnt > 0 ? (
                      <Text style={{ color: theme.warn, fontSize: 12, fontWeight: '600' }}>
                        {findingsCnt} 条意见
                      </Text>
                    ) : null}
                  </View>

                  {item.summary && !liveStage ? (
                    <Text style={[styles.summary, { color: theme.text2 }]} numberOfLines={2}>
                      {stripMarkdownPreview(item.summary)}
                    </Text>
                  ) : null}
                </View>
              </GlassSurface>
            </Pressable>
          );
        }}
      />

      <BottomSheet
        visible={triggerOpen}
        title="手动发起代码评审"
        theme={theme}
        onClose={() => setTriggerOpen(false)}
      >
        <View style={{ gap: 12, paddingBottom: 8 }}>
          <Text style={{ color: theme.text3, fontSize: 12, fontWeight: '600' }}>
            云效 MR 链接或仓库编号
          </Text>
          <TextInput
            style={[styles.input, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
            value={mrInput}
            onChangeText={setMrInput}
            placeholder="例：bffoona #245 或粘贴完整 MR URL"
            placeholderTextColor={theme.text3}
            autoCapitalize="none"
          />
          {repos.length > 0 && (
            <ScrollView horizontal showsHorizontalScrollIndicator={false} contentContainerStyle={styles.repoQuickRow}>
              {repos.slice(0, 8).map(r => (
                <Pressable
                  key={r.name}
                  onPress={() => {
                    Haptics.selectionAsync().catch(() => {});
                    setMrInput(`${r.name} #`);
                  }}
                  style={[styles.repoQuickChip, { backgroundColor: theme.sub, borderColor: theme.border }]}
                >
                  <Text style={{ color: theme.text2, fontSize: 12, fontWeight: '600' }}>{r.name} #</Text>
                </Pressable>
              ))}
            </ScrollView>
          )}
          <GlassButton
            theme={theme}
            variant="primary"
            size="lg"
            icon="sparkles-outline"
            label={submitting ? '正在发起…' : '开始 AI 代码评审'}
            disabled={!mrInput.trim() || submitting}
            onPress={() => void handleTrigger()}
          />
        </View>
      </BottomSheet>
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
    paddingTop: 12,
    paddingBottom: 8,
  },
  title: { fontSize: 22, fontWeight: '700', letterSpacing: -0.4 },
  acts: { flexDirection: 'row', alignItems: 'center', gap: 8 },
  pillInner: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    paddingHorizontal: 12,
    paddingVertical: 8,
  },
  ctrlWrap: { paddingHorizontal: 18, paddingBottom: 10, gap: 8 },
  searchBox: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    borderWidth: 1,
    borderRadius: RADIUS.md,
    paddingHorizontal: 12,
    minHeight: 38,
  },
  searchInput: {
    flex: 1,
    fontSize: 13.5,
    lineHeight: 19,
    paddingVertical: 0,
    textAlignVertical: 'center',
    includeFontPadding: false,
  },
  filterRow: { flexDirection: 'row', gap: 7 },
  filterChip: {
    paddingHorizontal: 11,
    paddingVertical: 5.5,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  list: { paddingHorizontal: 18, paddingTop: 2, paddingBottom: 156, gap: 12 },
  emptyCard: { marginTop: 24 },
  emptyInner: { paddingVertical: 42, alignItems: 'center', gap: 12 },
  emptyIcon: { width: 48, height: 48, borderRadius: 24, alignItems: 'center', justifyContent: 'center' },
  cardInner: { padding: 15, gap: 8 },
  cardTop: { flexDirection: 'row', alignItems: 'center', gap: 7, flexWrap: 'wrap' },
  badge: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 9,
    paddingVertical: 3.5,
    borderRadius: RADIUS.pill,
  },
  repoChip: { paddingHorizontal: 9, paddingVertical: 3.5, borderRadius: RADIUS.pill },
  cardTitle: { fontSize: 15.5, fontWeight: '700', lineHeight: 22, letterSpacing: -0.2 },
  cardMetaRow: { flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between' },
  summary: { fontSize: 13.5, lineHeight: 20 },
  input: {
    borderWidth: 1,
    borderRadius: RADIUS.md,
    paddingHorizontal: 14,
    minHeight: 44,
    paddingVertical: 0,
    fontSize: 14,
    lineHeight: 20,
    textAlignVertical: 'center',
    includeFontPadding: false,
  },
  repoQuickRow: { flexDirection: 'row', gap: 7 },
  repoQuickChip: {
    paddingHorizontal: 10,
    paddingVertical: 6,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
});
