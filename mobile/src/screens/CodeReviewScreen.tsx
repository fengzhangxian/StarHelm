import React, { useState } from 'react';
import {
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
import { BottomSheet } from '../components/BottomSheet';
import { GlassButton, GlassSurface } from '../components/LiquidGlass';
import { stripMarkdownPreview } from '../components/MarkdownView';
import { RADIUS, type ThemePalette } from '../theme';
import type { CodeReviewItem } from '../types';

interface CodeReviewScreenProps {
  theme: ThemePalette;
  items: CodeReviewItem[];
  online: boolean;
  refreshing: boolean;
  onSync: () => void;
  onTriggerManual: (input: string) => Promise<void>;
  onSelect: (item: CodeReviewItem) => void;
}

const CR_STATUS_LABEL: Record<string, string> = {
  queued: '排队中',
  reviewing: '评审中',
  awaiting_confirm: '待确认',
  draft_saved: '云效草稿',
  passed: '已通过',
  commented: '已提意见',
  rejected: '未通过',
  manual_taken: '已人工审',
  closed: '已关闭',
  failed: '失败',
};

export function CodeReviewScreen({
  theme,
  items,
  online,
  refreshing,
  onSync,
  onTriggerManual,
  onSelect,
}: CodeReviewScreenProps) {
  const [triggerOpen, setTriggerOpen] = useState(false);
  const [mrInput, setMrInput] = useState('');
  const [submitting, setSubmitting] = useState(false);

  const handleTrigger = async () => {
    if (!mrInput.trim() || submitting) return;
    setSubmitting(true);
    try {
      await onTriggerManual(mrInput.trim());
      setMrInput('');
      setTriggerOpen(false);
    } finally {
      setSubmitting(false);
    }
  };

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

      <FlatList
        data={items}
        keyExtractor={it => it.id}
        contentContainerStyle={styles.list}
        showsVerticalScrollIndicator={false}
        refreshControl={
          <RefreshControl
            refreshing={refreshing}
            onRefresh={onSync}
            tintColor={theme.accent}
            colors={[theme.accent]}
            progressBackgroundColor={theme.glassBgStrong}
          />
        }
        ListEmptyComponent={
          <GlassSurface theme={theme} radius={RADIUS.lg} style={styles.emptyCard}>
            <View style={styles.emptyInner}>
              <View style={[styles.emptyIcon, { backgroundColor: theme.sub }]}>
                <Ionicons name="git-pull-request-outline" size={24} color={theme.text3} />
              </View>
              <Text style={{ color: theme.text2, fontSize: 14, fontWeight: '600' }}>暂无代码评审记录</Text>
              <Text style={{ color: theme.text3, fontSize: 12.5, textAlign: 'center', lineHeight: 19 }}>
                桌面端同步云效 MR 后会自动展示，也可以点击右上角「发起评审」手动触发 AI 审查
              </Text>
            </View>
          </GlassSurface>
        }
        renderItem={({ item }) => {
          const isAttention = item.status === 'awaiting_confirm' || item.status === 'draft_saved';
          const isOk = item.status === 'passed';
          const isErr = item.status === 'failed' || item.status === 'rejected';
          const stBg = isAttention ? theme.warnSoft : isOk ? theme.okSoft : isErr ? theme.errSoft : theme.sub;
          const stFg = isAttention ? theme.warn : isOk ? theme.ok : isErr ? theme.err : theme.text2;
          const findingsCnt = (item.findings || []).length;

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
                  </View>

                  <Text style={[styles.cardTitle, { color: theme.text1 }]} numberOfLines={2}>
                    {item.title || item.displayTitle}
                  </Text>

                  <View style={styles.cardMetaRow}>
                    <Text style={{ color: theme.text3, fontSize: 12 }}>
                      {item.authorName ? `${item.authorName} · ` : ''}
                      {item.changedFiles || 0} 文件 ·{' '}
                      <Text style={{ color: theme.ok, fontWeight: '600' }}>+{item.addedLines || 0}</Text>
                      {' / '}
                      <Text style={{ color: theme.err, fontWeight: '600' }}>-{item.deletedLines || 0}</Text>
                    </Text>
                    {findingsCnt > 0 && (
                      <Text style={{ color: theme.warn, fontSize: 12, fontWeight: '600' }}>
                        {findingsCnt} 条意见
                      </Text>
                    )}
                  </View>

                  {item.summary ? (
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
    paddingBottom: 12,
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
  list: { paddingHorizontal: 18, paddingTop: 2, paddingBottom: 104, gap: 12 },
  emptyCard: { marginTop: 24 },
  emptyInner: { paddingVertical: 42, alignItems: 'center', gap: 12 },
  emptyIcon: { width: 48, height: 48, borderRadius: 24, alignItems: 'center', justifyContent: 'center' },
  cardInner: { padding: 16, gap: 9 },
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
    paddingVertical: 12,
    fontSize: 14,
  },
});
