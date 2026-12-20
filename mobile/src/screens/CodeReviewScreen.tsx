import React, { useMemo, useState } from 'react';
import {
  ActivityIndicator,
  Alert,
  FlatList,
  Platform,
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
import { resolvePeerHostName } from '../utils/dispatchHelpers';
import { RADIUS, type ThemePalette } from '../theme';
import type { CodeReviewItem, MobileSyncSpaceInfo } from '../types';

const MONO_FONT = Platform.select({ ios: 'Menlo', android: 'monospace', default: 'monospace' });

type ExtendedCodeReviewItem = CodeReviewItem & {
  submittedAt?: string;
  submittedOpinion?: string;
  reviewRound?: number;
  publishedToYunxiao?: boolean;
  lastAction?: string;
  publishMessage?: string;
};

interface CodeReviewScreenProps {
  theme: ThemePalette;
  items: CodeReviewItem[];
  repos?: Array<{ name: string; path?: string }>;
  activeHostId?: string;
  syncSpace?: MobileSyncSpaceInfo | null;
  memberAliases?: Record<string, string> | null;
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
  commented: '已发意见',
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

function formatClockTime(iso?: string): string {
  if (!iso) return '';
  const t = Date.parse(iso);
  if (!Number.isFinite(t)) return '';
  const d = new Date(t);
  const now = new Date();
  const hh = String(d.getHours()).padStart(2, '0');
  const mm = String(d.getMinutes()).padStart(2, '0');
  const sameDay =
    d.getFullYear() === now.getFullYear() &&
    d.getMonth() === now.getMonth() &&
    d.getDate() === now.getDate();
  if (sameDay) return `${hh}:${mm}`;
  const mo = String(d.getMonth() + 1).padStart(2, '0');
  const dy = String(d.getDate()).padStart(2, '0');
  return `${mo}-${dy} ${hh}:${mm}`;
}

function inspectListPublishState(rawItem: CodeReviewItem) {
  const it = rawItem as ExtendedCodeReviewItem;
  const findings = it.findings || [];
  const publishedFindings = findings.filter(f => Boolean(f.published) && !f.isDraft).length;
  const note = (it.writebackNote || it.publishMessage || '').trim();
  const inlineMatch = note.match(/行内\s*(\d+)\s*条/);
  const inlineCount = inlineMatch ? Number(inlineMatch[1]) : 0;
  const op = (it.submittedOpinion || it.lastAction || '').toUpperCase();
  const noteSaysPublished =
    /已发布评审意见|已提交云效/.test(note) && !/失败|保存草稿/.test(note);

  const hasPublishedOpinion =
    it.status === 'commented' ||
    it.status === 'submitted' ||
    it.status === 'passed' ||
    it.status === 'rejected' ||
    Boolean(it.publishedToYunxiao) ||
    publishedFindings > 0 ||
    op === 'COMMENT_ONLY' ||
    op === 'PASS' ||
    op === 'NOT_PASS' ||
    (Boolean(it.submittedAt) && it.status !== 'draft_saved') ||
    noteSaysPublished;

  const count = inlineCount > 0 ? inlineCount : publishedFindings;
  const timeLabel = formatClockTime(it.submittedAt || (hasPublishedOpinion ? it.updatedAt : undefined));
  const detailSuffix = count > 0 ? `${count}条` : timeLabel;

  return {
    hasPublishedOpinion,
    publishedFindings,
    inlineCount,
    timeLabel,
    detailSuffix,
  };
}

export const CodeReviewScreen = React.memo(function CodeReviewScreen({
  theme,
  items,
  repos = [],
  activeHostId,
  syncSpace,
  memberAliases,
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
          const pub = inspectListPublishState(item);
          const isAttention = item.status === 'awaiting_confirm' || item.status === 'draft_saved';
          const isWorking = item.status === 'reviewing' || item.status === 'queued';
          const isOk = item.status === 'passed' || item.status === 'commented' || item.status === 'submitted';
          const isErr = item.status === 'failed' || item.status === 'rejected';
          const stBg = isOk
            ? theme.okSoft
            : isAttention
              ? theme.warnSoft
              : isErr
                ? theme.errSoft
                : isWorking
                  ? theme.accentSoft
                  : theme.sub;
          const stBorder = isOk
            ? theme.okBorder
            : isAttention
              ? theme.warnBorder
              : isErr
                ? theme.errBorder
                : isWorking
                  ? theme.accentBorder
                  : theme.border;
          const stFg = isOk
            ? theme.ok
            : isAttention
              ? theme.warn
              : isErr
                ? theme.err
                : isWorking
                  ? theme.accent
                  : theme.text2;
          const findingsList = item.findings || [];
          const findingsCnt = findingsList.length;
          const unpublishedCnt = findingsList.filter(f => !(Boolean(f.published) && !f.isDraft) && f.included !== false).length;
          const blockerCnt = findingsList.filter(f => f.included !== false && f.severity === 'blocker').length;
          const liveStage = isWorking ? (item.progressText || item.stage || '') : '';
          const ts = relTime(item.updatedAt || item.lastReviewedAt);

          // Show a distinct emerald "✓ 已发意见" pill whenever opinions were published and primary status isn't already "commented"
          const showExtraPublishedBadge =
            pub.hasPublishedOpinion &&
            item.status !== 'commented' &&
            item.status !== 'submitted' &&
            !(item.status === 'passed' && pub.publishedFindings === 0 && pub.inlineCount === 0);

          const statusLabel =
            item.status === 'commented' || item.status === 'submitted'
              ? pub.detailSuffix
                ? `已发意见 · ${pub.detailSuffix}`
                : '已发意见'
              : CR_STATUS_LABEL[item.status] || item.status;

          const reviewerHostId = String(item.reviewerHostId || '').trim();
          const localHostId = String(activeHostId || '').trim();
          const reviewerHostLabel =
            reviewerHostId && (!localHostId || reviewerHostId.toLowerCase() !== localHostId.toLowerCase())
              ? resolvePeerHostName(
                  reviewerHostId,
                  syncSpace?.peers,
                  undefined,
                  memberAliases || syncSpace?.memberAliases,
                )
              : '';

          return (
            <Pressable
              onPress={() => {
                Haptics.selectionAsync().catch(() => {});
                onSelect(item);
              }}
              style={({ pressed }) => [{ opacity: pressed ? 0.88 : 1 }]}
            >
              <GlassSurface
                theme={theme}
                blur={false}
                radius={RADIUS.lg}
                style={pub.hasPublishedOpinion ? { borderColor: theme.okBorder } : undefined}
              >
                <View style={styles.cardInner}>
                  <View style={styles.cardTop}>
                    <View style={[styles.badge, { backgroundColor: stBg, borderColor: stBorder }]}>
                      {item.status === 'reviewing' ? (
                        <ActivityIndicator size={10} color={stFg} />
                      ) : isOk ? (
                        <Ionicons name="checkmark-circle" size={12} color={stFg} />
                      ) : item.status === 'draft_saved' ? (
                        <Ionicons name="document-text-outline" size={11.5} color={stFg} />
                      ) : null}
                      <Text style={{ color: stFg, fontSize: 11.5, fontWeight: '700' }}>
                        {statusLabel}
                      </Text>
                    </View>

                    {showExtraPublishedBadge && (
                      <View style={[styles.badge, { backgroundColor: theme.okSoft, borderColor: theme.okBorder }]}>
                        <Ionicons name="checkmark-circle" size={12} color={theme.ok} />
                        <Text style={{ color: theme.ok, fontSize: 11, fontWeight: '700' }}>
                          {pub.detailSuffix ? `已发意见 · ${pub.detailSuffix}` : '已发意见'}
                        </Text>
                      </View>
                    )}

                    <View style={[styles.repoChip, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                      <Text style={{ color: theme.text2, fontSize: 11.5, fontWeight: '600' }}>
                        {item.repoName} #{item.localId}
                      </Text>
                    </View>

                    {reviewerHostLabel ? (
                      <View style={[styles.badge, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                        <Ionicons name="desktop-outline" size={11} color={theme.text2} />
                        <Text style={{ color: theme.text2, fontSize: 11, fontWeight: '600' }} numberOfLines={1}>
                          {reviewerHostLabel}
                        </Text>
                      </View>
                    ) : null}

                    {item.highRisk && (
                      <View style={[styles.badge, { backgroundColor: theme.warnSoft, borderColor: theme.warnBorder }]}>
                        <Ionicons name="warning-outline" size={11.5} color={theme.warn} />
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
                    <View style={[styles.branchPill, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                      <Ionicons name="git-branch-outline" size={11.5} color={theme.text3} />
                      <Text style={[styles.branchTxt, { color: theme.text3 }]} numberOfLines={1} ellipsizeMode="middle">
                        {item.sourceBranch || '?'}
                      </Text>
                      <Ionicons name="arrow-forward" size={10.5} color={theme.text3} />
                      <Text style={[styles.branchTxt, { color: theme.text2, fontWeight: '600' }]} numberOfLines={1}>
                        {item.targetBranch || '?'}
                      </Text>
                    </View>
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
                    <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6, flexShrink: 1 }}>
                      <Text style={{ color: theme.text3, fontSize: 12 }} numberOfLines={1}>
                        {item.authorName ? `${item.authorName} · ` : ''}
                        {item.changedFiles || 0} 文件
                      </Text>
                      <View style={[styles.diffPill, { backgroundColor: theme.sub }]}>
                        <Text style={[styles.monoNum, { color: theme.ok }]}>+{item.addedLines || 0}</Text>
                        <Text style={{ color: theme.text3, fontSize: 10.5 }}>/</Text>
                        <Text style={[styles.monoNum, { color: theme.err }]}>-{item.deletedLines || 0}</Text>
                      </View>
                    </View>

                    {pub.hasPublishedOpinion && unpublishedCnt === 0 && findingsCnt > 0 ? (
                      <Text style={{ color: theme.ok, fontSize: 11.5, fontWeight: '700' }}>
                        ✓ {findingsCnt} 条已发
                      </Text>
                    ) : blockerCnt > 0 ? (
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
});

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
  cardInner: { padding: 15, gap: 9 },
  cardTop: { flexDirection: 'row', alignItems: 'center', gap: 6, flexWrap: 'wrap' },
  badge: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 8.5,
    paddingVertical: 3,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  repoChip: {
    paddingHorizontal: 8.5,
    paddingVertical: 3,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  cardTitle: { fontSize: 15.5, fontWeight: '700', lineHeight: 22, letterSpacing: -0.2 },
  branchPill: {
    flexDirection: 'row',
    alignItems: 'center',
    alignSelf: 'flex-start',
    maxWidth: '100%',
    gap: 5,
    paddingHorizontal: 8,
    paddingVertical: 4,
    borderRadius: RADIUS.sm,
    borderWidth: StyleSheet.hairlineWidth,
  },
  branchTxt: {
    fontSize: 11,
    fontFamily: MONO_FONT,
    flexShrink: 1,
  },
  cardMetaRow: { flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between', gap: 8 },
  diffPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 3,
    paddingHorizontal: 6.5,
    paddingVertical: 2,
    borderRadius: RADIUS.sm,
  },
  monoNum: {
    fontSize: 11,
    fontWeight: '700',
    fontFamily: MONO_FONT,
  },
  summary: { fontSize: 13.2, lineHeight: 19.5 },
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
