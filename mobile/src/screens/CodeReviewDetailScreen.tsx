import React, { useEffect, useState } from 'react';
import {
  BackHandler,
  KeyboardAvoidingView,
  Linking,
  Platform,
  Pressable,
  ScrollView,
  StyleSheet,
  Text,
  TextInput,
  View,
} from 'react-native';
import { useSafeAreaInsets } from 'react-native-safe-area-context';
import * as Haptics from 'expo-haptics';
import { Ionicons } from '@expo/vector-icons';
import { GlassButton, GlassSurface } from '../components/LiquidGlass';
import { InlineMarkdownText, MarkdownView } from '../components/MarkdownView';
import { DiffCodeView } from '../components/AgentOutputView';
import { usePreview } from '../context/PreviewContext';
import { RADIUS, type ThemePalette } from '../theme';
import type { CodeReviewFinding, CodeReviewItem } from '../types';

interface CodeReviewDetailScreenProps {
  theme: ThemePalette;
  item: CodeReviewItem;
  online: boolean;
  diffText: string | null;
  loadingDiff: boolean;
  submitting: boolean;
  onBack: () => void;
  onLoadDiff: () => void;
  onRerun: () => void;
  onSubmit: (opinion: 'PASS' | 'COMMENT_ONLY' | 'NOT_PASS', summary: string, findings: CodeReviewFinding[]) => void;
}

export function CodeReviewDetailScreen({
  theme,
  item,
  online,
  diffText,
  loadingDiff,
  submitting,
  onBack,
  onLoadDiff,
  onRerun,
  onSubmit,
}: CodeReviewDetailScreenProps) {
  const [tab, setTab] = useState<'review' | 'diff'>('review');
  const [summary, setSummary] = useState(item.summary || '');
  const [editingSummary, setEditingSummary] = useState(false);
  const [findings, setFindings] = useState<CodeReviewFinding[]>(item.findings || []);
  const insets = useSafeAreaInsets();
  const { openFilePreview } = usePreview();

  useEffect(() => {
    const sub = BackHandler.addEventListener('hardwareBackPress', () => {
      onBack();
      return true;
    });
    return () => sub.remove();
  }, [onBack]);

  const includedCnt = findings.filter(f => f.included !== false).length;
  const isWorking = item.status === 'queued' || item.status === 'reviewing';
  const canSubmit = online && !isWorking && item.status !== 'passed' && item.status !== 'closed';

  const toggleFinding = (idx: number) => {
    Haptics.selectionAsync().catch(() => {});
    setFindings(prev =>
      prev.map((f, i) => (i === idx ? { ...f, included: f.included === false } : f)),
    );
  };

  const openDiff = () => {
    Haptics.selectionAsync().catch(() => {});
    setTab('diff');
    if (diffText === null) onLoadDiff();
  };

  const handleSubmit = (op: 'PASS' | 'COMMENT_ONLY' | 'NOT_PASS') => {
    if (!canSubmit || submitting) return;
    Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
    onSubmit(op, summary.trim(), findings);
  };

  return (
    <KeyboardAvoidingView
      style={styles.root}
      behavior={Platform.OS === 'ios' ? 'padding' : undefined}
      keyboardVerticalOffset={Platform.OS === 'ios' ? insets.top : 0}
    >
      {/* Floating Liquid Glass Nav */}
      <View style={styles.nav}>
        <Pressable onPress={onBack} hitSlop={10}>
          <GlassSurface theme={theme} strong radius={RADIUS.pill}>
            <View style={styles.navPill}>
              <Ionicons name="chevron-back" size={16} color={theme.text1} />
              <Text style={{ color: theme.text1, fontSize: 13.5, fontWeight: '600' }}>返回</Text>
            </View>
          </GlassSurface>
        </Pressable>

        <Text style={[styles.navTitle, { color: theme.text1 }]} numberOfLines={1}>
          {item.repoName} #{item.localId}
        </Text>

        <Pressable disabled={!online || submitting} onPress={onRerun} hitSlop={10}>
          <GlassSurface theme={theme} radius={RADIUS.pill}>
            <View style={styles.navPill}>
              <Ionicons name="refresh-outline" size={14} color={online ? theme.accent : theme.text3} />
              <Text style={{ color: online ? theme.accent : theme.text3, fontSize: 13, fontWeight: '600' }}>重评</Text>
            </View>
          </GlassSurface>
        </Pressable>
      </View>

      {/* Glass Segmented Switcher */}
      <View style={styles.segWrap}>
        <GlassSurface theme={theme} radius={RADIUS.pill}>
          <View style={styles.segRow}>
            <Pressable
              style={[
                styles.segBtn,
                tab === 'review' && { backgroundColor: theme.accentSoft },
              ]}
              onPress={() => setTab('review')}
            >
              <Text style={{ color: tab === 'review' ? theme.accent : theme.text2, fontWeight: '700', fontSize: 13 }}>
                评审意见 ({findings.length})
              </Text>
            </Pressable>
            <Pressable
              style={[
                styles.segBtn,
                tab === 'diff' && { backgroundColor: theme.accentSoft },
              ]}
              onPress={openDiff}
            >
              <Text style={{ color: tab === 'diff' ? theme.accent : theme.text2, fontWeight: '700', fontSize: 13 }}>
                变更 Diff ({item.changedFiles || 0})
              </Text>
            </Pressable>
          </View>
        </GlassSurface>
      </View>

      <ScrollView
        contentContainerStyle={styles.body}
        keyboardShouldPersistTaps="handled"
        showsVerticalScrollIndicator={false}
      >
        <View style={{ flexDirection: 'row', alignItems: 'flex-start', justifyContent: 'space-between', gap: 10 }}>
          <Text style={[styles.title, { color: theme.text1, flex: 1 }]}>{item.title || item.displayTitle}</Text>
          {item.url ? (
            <Pressable
              onPress={() => {
                Haptics.selectionAsync().catch(() => {});
                void Linking.openURL(item.url!).catch(() => {});
              }}
              hitSlop={8}
              style={{
                flexDirection: 'row',
                alignItems: 'center',
                gap: 3,
                paddingHorizontal: 9,
                paddingVertical: 5,
                borderRadius: RADIUS.pill,
                borderWidth: StyleSheet.hairlineWidth,
                borderColor: theme.accentBorder,
                backgroundColor: theme.accentSoft,
              }}
            >
              <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '600' }}>云效打开</Text>
              <Ionicons name="open-outline" size={12} color={theme.accent} />
            </Pressable>
          ) : null}
        </View>
        {item.highRisk && (item.riskFlags || []).length > 0 && (
          <GlassSurface theme={theme} radius={RADIUS.md} style={{ borderColor: theme.warnBorder }}>
            <View style={styles.riskInner}>
              {(item.riskFlags || []).map(rf => (
                <View key={rf} style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                  <Ionicons name="warning" size={14} color={theme.warn} />
                  <Text style={{ color: theme.warn, fontSize: 12.5, fontWeight: '500' }}>{rf}</Text>
                </View>
              ))}
            </View>
          </GlassSurface>
        )}

        {tab === 'diff' ? (
          loadingDiff ? (
            <GlassSurface theme={theme} strong radius={RADIUS.lg}>
              <View style={styles.diffCard}>
                <Text style={{ color: theme.text3, fontSize: 13 }}>正在按需加载 Diff…</Text>
              </View>
            </GlassSurface>
          ) : diffText ? (
            <DiffCodeView theme={theme} diff={diffText} maxLines={260} />
          ) : (
            <GlassSurface theme={theme} strong radius={RADIUS.lg}>
              <View style={styles.diffCard}>
                <Text style={{ color: theme.text3, fontSize: 13 }}>暂无 Diff 内容</Text>
              </View>
            </GlassSurface>
          )
        ) : (
          <>
            <GlassSurface theme={theme} radius={RADIUS.lg}>
              <View style={styles.cardInner}>
                <View style={{ flexDirection: 'row', justifyContent: 'space-between', alignItems: 'center' }}>
                  <Text style={[styles.secLbl, { color: theme.text3 }]}>云效评审意见</Text>
                  {canSubmit && (
                    <Pressable onPress={() => setEditingSummary(v => !v)} hitSlop={8}>
                      <Text style={{ color: theme.accent, fontSize: 12.5, fontWeight: '600' }}>
                        {editingSummary ? '预览渲染' : '编辑原文'}
                      </Text>
                    </Pressable>
                  )}
                </View>
                {editingSummary && canSubmit ? (
                  <TextInput
                    style={[styles.ta, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
                    value={summary}
                    onChangeText={setSummary}
                    multiline
                  />
                ) : summary.trim() ? (
                  <MarkdownView theme={theme} content={summary} />
                ) : (
                  <Text style={{ color: theme.text3, fontSize: 13 }}>暂无总结意见</Text>
                )}
                {item.writebackNote ? (
                  <View style={{ marginTop: 4 }}>
                    <MarkdownView theme={theme} content={item.writebackNote} compact />
                  </View>
                ) : null}
              </View>
            </GlassSurface>

            <View style={{ gap: 10 }}>
              <Text style={[styles.secLbl, { color: theme.text3, paddingHorizontal: 4 }]}>
                问题明细（已勾选 {includedCnt}/{findings.length} 条回写）
              </Text>
              {findings.length === 0 ? (
                <GlassSurface theme={theme} radius={RADIUS.lg}>
                  <View style={styles.cardInner}>
                    <Text style={{ color: theme.ok, fontSize: 14, fontWeight: '500' }}>未发现阻塞或风险问题</Text>
                  </View>
                </GlassSurface>
              ) : (
                findings.map((f, idx) => {
                  const inc = f.included !== false;
                  const sevColor = f.severity === 'blocker' ? theme.err : theme.accent;
                  return (
                    <Pressable key={f.id || idx} onPress={() => canSubmit && toggleFinding(idx)}>
                      <GlassSurface
                        theme={theme}
                        radius={RADIUS.lg}
                        style={{ opacity: inc ? 1 : 0.48 }}
                      >
                        <View style={styles.cardInner}>
                          <View style={styles.fTop}>
                            <Ionicons
                              name={inc ? 'checkbox' : 'square-outline'}
                              size={18}
                              color={inc ? theme.accent : theme.text3}
                            />
                            <Text style={{ color: sevColor, fontSize: 11.5, fontWeight: '700' }}>
                              {(f.severity || 'suggestion').toUpperCase()}
                            </Text>
                            <Pressable
                              style={{ flex: 1, flexDirection: 'row', alignItems: 'center', gap: 4 }}
                              onPress={e => {
                                e.stopPropagation();
                                if (f.filePath) openFilePreview(f.filePath);
                              }}
                              hitSlop={6}
                            >
                              <Ionicons name="document-text-outline" size={12.5} color={theme.accent} />
                              <Text
                                style={{ color: theme.accent, fontSize: 11.5, flex: 1, textDecorationLine: 'underline' }}
                                numberOfLines={1}
                              >
                                {f.filePath}
                                {f.line ? `:${f.line}` : ''}
                              </Text>
                            </Pressable>
                          </View>
                          <InlineMarkdownText
                            theme={theme}
                            content={f.title}
                            style={{ ...styles.fTitle, color: theme.text1 }}
                          />
                          {f.detail ? <MarkdownView theme={theme} content={f.detail} compact /> : null}
                          {f.suggestion ? (
                            <View style={{ paddingTop: 4 }}>
                              <MarkdownView theme={theme} content={`**建议：** ${f.suggestion}`} compact />
                            </View>
                          ) : null}
                        </View>
                      </GlassSurface>
                    </Pressable>
                  );
                })
              )}
            </View>
          </>
        )}
      </ScrollView>

      {canSubmit && (
        <View style={styles.footWrap}>
          <GlassSurface theme={theme} strong radius={RADIUS.xl}>
            <View style={styles.foot}>
              <GlassButton
                theme={theme}
                variant="glass"
                size="sm"
                label="仅评论"
                disabled={submitting}
                onPress={() => handleSubmit('COMMENT_ONLY')}
                style={{ flex: 1 }}
              />
              <GlassButton
                theme={theme}
                variant="danger"
                size="sm"
                label="不通过"
                disabled={submitting}
                onPress={() => handleSubmit('NOT_PASS')}
                style={{ flex: 1 }}
              />
              <GlassButton
                theme={theme}
                variant="success"
                size="sm"
                icon="checkmark"
                label="通过"
                disabled={submitting}
                onPress={() => handleSubmit('PASS')}
                style={{ flex: 1 }}
              />
            </View>
          </GlassSurface>
        </View>
      )}
    </KeyboardAvoidingView>
  );
}

const styles = StyleSheet.create({
  root: { flex: 1 },
  nav: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    paddingHorizontal: 18,
    paddingTop: 10,
    paddingBottom: 10,
  },
  navPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 11,
    paddingVertical: 7,
  },
  navTitle: { fontSize: 16, fontWeight: '700', maxWidth: 165, letterSpacing: -0.2 },
  segWrap: { paddingHorizontal: 18, marginBottom: 10 },
  segRow: { flexDirection: 'row', padding: 4, gap: 4 },
  segBtn: {
    flex: 1,
    alignItems: 'center',
    justifyContent: 'center',
    paddingVertical: 9,
    borderRadius: RADIUS.pill,
  },
  body: { paddingHorizontal: 18, paddingTop: 4, paddingBottom: 28, gap: 12 },
  title: { fontSize: 17, fontWeight: '700', lineHeight: 24, letterSpacing: -0.3 },
  riskInner: { padding: 12, gap: 6 },
  cardInner: { padding: 15, gap: 9 },
  secLbl: { fontSize: 12.5, fontWeight: '700' },
  ta: {
    borderWidth: 1,
    borderRadius: RADIUS.md,
    padding: 12,
    minHeight: 84,
    fontSize: 14,
    lineHeight: 20,
    textAlignVertical: 'top',
  },
  fTop: { flexDirection: 'row', alignItems: 'center', gap: 8 },
  fTitle: { fontSize: 14.5, fontWeight: '700', lineHeight: 20 },
  fDesc: { fontSize: 13.5, lineHeight: 20 },
  diffCard: { padding: 14 },
  diffTxt: {
    fontSize: 11.5,
    lineHeight: 17,
    fontFamily: Platform.select({ ios: 'Menlo', android: 'monospace', default: 'monospace' }),
  },
  footWrap: {
    paddingHorizontal: 14,
    paddingBottom: Platform.OS === 'ios' ? 20 : 12,
    paddingTop: 4,
  },
  foot: { flexDirection: 'row', gap: 8, padding: 10 },
});
