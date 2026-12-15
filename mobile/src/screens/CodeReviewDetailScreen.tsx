import React, { useEffect, useMemo, useRef, useState } from 'react';
import {
  ActivityIndicator,
  Alert,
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
import { BottomSheet } from '../components/BottomSheet';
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
  diffError?: string;
  loadingDiff: boolean;
  submitting: boolean;
  onBack: () => void;
  onLoadDiff: () => void;
  onLoadFileDiff: (filePath: string) => Promise<string>;
  onSaveDraft: (summary: string, findings: CodeReviewFinding[]) => Promise<void>;
  onRerun: (extraInstruction?: string) => Promise<void>;
  onStop: () => Promise<void>;
  onDismiss: () => Promise<void>;
  onDelete: () => Promise<void>;
  onSubmit: (
    opinion: 'PASS' | 'COMMENT_ONLY' | 'NOT_PASS',
    summary: string,
    findings: CodeReviewFinding[],
    opts?: { commentFormat?: 'inline_and_summary' | 'global_only'; asDraft?: boolean },
  ) => Promise<boolean>;
}

interface FindingEditorState {
  index: number; // -1 for new finding
  severity: 'blocker' | 'suggestion';
  filePath: string;
  line: string;
  title: string;
  detail: string;
  suggestion: string;
}

export function CodeReviewDetailScreen({
  theme,
  item,
  online,
  diffText,
  diffError = '',
  loadingDiff,
  submitting,
  onBack,
  onLoadDiff,
  onLoadFileDiff,
  onSaveDraft,
  onRerun,
  onStop,
  onDismiss,
  onDelete,
  onSubmit,
}: CodeReviewDetailScreenProps) {
  const [tab, setTab] = useState<'review' | 'diff' | 'history'>('review');
  const [summary, setSummary] = useState(item.summary || '');
  const [summaryMode, setSummaryMode] = useState<'edit' | 'preview'>('edit');
  const [commentFormat, setCommentFormat] = useState<'inline_and_summary' | 'global_only'>('inline_and_summary');
  const [findings, setFindings] = useState<CodeReviewFinding[]>(item.findings || []);
  const [descExpanded, setDescExpanded] = useState(false);

  // Rerun / More / Finding editor bottom sheets
  const [rerunSheetOpen, setRerunSheetOpen] = useState(false);
  const [rerunHint, setRerunHint] = useState('');
  const [moreSheetOpen, setMoreSheetOpen] = useState(false);
  const [findingEditor, setFindingEditor] = useState<FindingEditorState | null>(null);

  // Per-file diff cache for interactive file switching
  const [selectedFile, setSelectedFile] = useState<string>('');
  const [fileDiffCache, setFileDiffCache] = useState<Record<string, string>>({});
  const [fileDiffLoading, setFileDiffLoading] = useState(false);
  const [fileDiffErr, setFileDiffErr] = useState('');

  // Dirty draft guard so background refreshes don't overwrite active edits
  const dirtyRef = useRef(false);
  const saveTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const lastItemIdRef = useRef(item.id);
  const insets = useSafeAreaInsets();
  const { openFilePreview } = usePreview();

  useEffect(() => {
    if (lastItemIdRef.current !== item.id) {
      lastItemIdRef.current = item.id;
      dirtyRef.current = false;
      setSummary(item.summary || '');
      setFindings(item.findings || []);
      setSelectedFile(item.files?.[0]?.path || '');
      setFileDiffCache({});
      setFileDiffErr('');
      setTab('review');
      return;
    }
    if (!dirtyRef.current) {
      setSummary(item.summary || '');
      setFindings(item.findings || []);
    }
  }, [item.id, item.updatedAt, item.status, item.summary, item.findings]);

  useEffect(() => {
    return () => {
      if (saveTimerRef.current) clearTimeout(saveTimerRef.current);
    };
  }, []);

  useEffect(() => {
    const sub = BackHandler.addEventListener('hardwareBackPress', () => {
      if (findingEditor) { setFindingEditor(null); return true; }
      if (rerunSheetOpen) { setRerunSheetOpen(false); return true; }
      if (moreSheetOpen) { setMoreSheetOpen(false); return true; }
      onBack();
      return true;
    });
    return () => sub.remove();
  }, [onBack, findingEditor, rerunSheetOpen, moreSheetOpen]);

  const scheduleDraftSave = (nextSummary: string, nextFindings: CodeReviewFinding[]) => {
    dirtyRef.current = true;
    if (saveTimerRef.current) clearTimeout(saveTimerRef.current);
    saveTimerRef.current = setTimeout(() => {
      saveTimerRef.current = null;
      void onSaveDraft(nextSummary, nextFindings)
        .then(() => { dirtyRef.current = false; })
        .catch(() => {});
    }, 800);
  };

  const includedCnt = findings.filter(f => f.included !== false).length;
  const blockerCnt = findings.filter(f => f.included !== false && f.severity === 'blocker').length;
  const isWorking = item.status === 'queued' || item.status === 'reviewing';
  const canEditOpinion = online && !isWorking && item.status !== 'closed';
  const canSubmit = canEditOpinion && item.status !== 'passed';
  const hasIssues = includedCnt > 0;
  const files = item.files || [];
  const historyList = useMemo(() => [...(item.history || [])].reverse(), [item.history]);

  const orderedFindings = useMemo(
    () =>
      findings
        .map((f, idx) => ({ f, idx }))
        .sort((a, b) => {
          const ab = a.f.severity === 'blocker' ? 0 : 1;
          const bb = b.f.severity === 'blocker' ? 0 : 1;
          return ab !== bb ? ab - bb : a.idx - b.idx;
        }),
    [findings],
  );

  const toggleFinding = (idx: number) => {
    Haptics.selectionAsync().catch(() => {});
    setFindings(prev => {
      const next = prev.map((f, i) => (i === idx ? { ...f, included: f.included === false } : f));
      scheduleDraftSave(summary, next);
      return next;
    });
  };

  const loadSingleFile = async (fp: string) => {
    if (!fp) return;
    setSelectedFile(fp);
    if (Object.prototype.hasOwnProperty.call(fileDiffCache, fp)) {
      setFileDiffErr('');
      return;
    }
    setFileDiffLoading(true);
    setFileDiffErr('');
    try {
      const diff = await onLoadFileDiff(fp);
      setFileDiffCache(prev => ({ ...prev, [fp]: diff }));
    } catch (e) {
      setFileDiffErr(e instanceof Error ? e.message : String(e));
    } finally {
      setFileDiffLoading(false);
    }
  };

  const openDiff = () => {
    Haptics.selectionAsync().catch(() => {});
    setTab('diff');
    if (files.length > 0) {
      const fp = selectedFile || files[0].path;
      void loadSingleFile(fp);
    } else if (diffText === null) {
      onLoadDiff();
    }
  };

  const confirmAndSubmit = (op: 'PASS' | 'COMMENT_ONLY' | 'NOT_PASS', asDraft = false) => {
    if ((!canSubmit && !(canEditOpinion && op === 'COMMENT_ONLY')) || submitting) return;
    if (asDraft) {
      void (async () => {
        dirtyRef.current = false;
        const ok = await onSubmit(op, summary.trim(), findings, { commentFormat, asDraft: true });
        if (ok) Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
      })();
      return;
    }

    let title = '确认提交';
    let msg = '';
    if (op === 'PASS') {
      const warns: string[] = [];
      if (blockerCnt > 0) warns.push(`仍有 ${blockerCnt} 条「需修改」意见`);
      else if (includedCnt > 0) warns.push(`已勾选 ${includedCnt} 条意见`);
      if (item.highRisk) warns.push('命中高风险护栏');
      title = '确认通过 (PASS)';
      msg = warns.length
        ? `${warns.join(' · ')}，仍要向云效提交评审通过吗？`
        : '确认向云效提交评审通过（PASS）？';
    } else if (op === 'NOT_PASS') {
      title = '确认提交不通过';
      msg = `将向云效提交「不通过 (NOT_PASS)」并阻塞合并${includedCnt > 0 ? `，附带 ${includedCnt} 条意见` : ''}。`;
    } else {
      title = '确认发布评审意见';
      msg = `将向云效发布${includedCnt > 0 ? ` ${includedCnt} 条意见与` : ''}评审总结（不阻塞合并）。`;
    }

    Alert.alert(title, msg, [
      { text: '取消', style: 'cancel' },
      {
        text: op === 'NOT_PASS' ? '确认不通过' : '确认提交',
        style: op === 'NOT_PASS' ? 'destructive' : 'default',
        onPress: () => {
          void (async () => {
            dirtyRef.current = false;
            const ok = await onSubmit(op, summary.trim(), findings, { commentFormat, asDraft: false });
            if (ok) Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
          })();
        },
      },
    ]);
  };

  const saveFindingEditor = () => {
    if (!findingEditor) return;
    const title = findingEditor.title.trim();
    if (!title) {
      Alert.alert('提示', '请输入问题标题');
      return;
    }
    const lineNum = Math.max(0, Number(findingEditor.line) || 0);
    const nextItem: CodeReviewFinding = {
      id:
        findingEditor.index >= 0 && findings[findingEditor.index]?.id
          ? findings[findingEditor.index].id
          : `crf_m_${Date.now().toString(36)}`,
      severity: findingEditor.severity,
      filePath: findingEditor.filePath.trim(),
      line: lineNum,
      title,
      detail: findingEditor.detail.trim() || title,
      suggestion: findingEditor.suggestion.trim(),
      included: findingEditor.index >= 0 ? findings[findingEditor.index].included : true,
      inlineValid: Boolean(findingEditor.filePath.trim() && lineNum > 0),
    };
    setFindings(prev => {
      const next =
        findingEditor.index >= 0
          ? prev.map((f, i) => (i === findingEditor.index ? nextItem : f))
          : [...prev, nextItem];
      scheduleDraftSave(summary, next);
      return next;
    });
    setFindingEditor(null);
  };

  const deleteEditingFinding = () => {
    if (!findingEditor || findingEditor.index < 0) return;
    const idx = findingEditor.index;
    setFindings(prev => {
      const next = prev.filter((_, i) => i !== idx);
      scheduleDraftSave(summary, next);
      return next;
    });
    setFindingEditor(null);
  };

  return (
    <KeyboardAvoidingView
      style={styles.root}
      behavior="padding"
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

        <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
          {isWorking ? (
            <Pressable disabled={!online || submitting} onPress={() => void onStop()} hitSlop={8}>
              <GlassSurface theme={theme} radius={RADIUS.pill}>
                <View style={styles.navPill}>
                  <Ionicons name="stop-circle-outline" size={14} color={theme.err} />
                  <Text style={{ color: theme.err, fontSize: 13, fontWeight: '600' }}>停止</Text>
                </View>
              </GlassSurface>
            </Pressable>
          ) : (
            <Pressable
              disabled={!online || submitting}
              onPress={() => {
                setRerunHint('');
                setRerunSheetOpen(true);
              }}
              hitSlop={8}
            >
              <GlassSurface theme={theme} radius={RADIUS.pill}>
                <View style={styles.navPill}>
                  <Ionicons name="refresh-outline" size={14} color={online ? theme.accent : theme.text3} />
                  <Text style={{ color: online ? theme.accent : theme.text3, fontSize: 13, fontWeight: '600' }}>重评</Text>
                </View>
              </GlassSurface>
            </Pressable>
          )}
          <Pressable disabled={!online} onPress={() => setMoreSheetOpen(true)} hitSlop={8}>
            <GlassSurface theme={theme} radius={RADIUS.pill}>
              <View style={[styles.navPill, { paddingHorizontal: 9 }]}>
                <Ionicons name="ellipsis-horizontal" size={15} color={theme.text2} />
              </View>
            </GlassSurface>
          </Pressable>
        </View>
      </View>

      {/* Glass Segmented Switcher */}
      <View style={styles.segWrap}>
        <GlassSurface theme={theme} radius={RADIUS.pill}>
          <View style={styles.segRow}>
            <Pressable
              style={[styles.segBtn, tab === 'review' && { backgroundColor: theme.accentSoft }]}
              onPress={() => setTab('review')}
            >
              <Text style={{ color: tab === 'review' ? theme.accent : theme.text2, fontWeight: '700', fontSize: 12.5 }}>
                评审意见 ({findings.length})
              </Text>
            </Pressable>
            <Pressable
              style={[styles.segBtn, tab === 'diff' && { backgroundColor: theme.accentSoft }]}
              onPress={openDiff}
            >
              <Text style={{ color: tab === 'diff' ? theme.accent : theme.text2, fontWeight: '700', fontSize: 12.5 }}>
                变更 Diff ({item.changedFiles || 0})
              </Text>
            </Pressable>
            <Pressable
              style={[styles.segBtn, tab === 'history' && { backgroundColor: theme.accentSoft }]}
              onPress={() => setTab('history')}
            >
              <Text style={{ color: tab === 'history' ? theme.accent : theme.text2, fontWeight: '700', fontSize: 12.5 }}>
                历史 ({historyList.length})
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

        {/* Sub-meta row */}
        <Text style={{ color: theme.text3, fontSize: 12 }}>
          {item.authorName ? `${item.authorName} · ` : ''}
          {item.sourceBranch || '?'} → {item.targetBranch || '?'} ·{' '}
          <Text style={{ color: theme.ok, fontWeight: '600' }}>+{item.addedLines || 0}</Text>
          {' / '}
          <Text style={{ color: theme.err, fontWeight: '600' }}>-{item.deletedLines || 0}</Text>
        </Text>

        {/* Live Reviewing Progress Banner */}
        {isWorking && (
          <GlassSurface theme={theme} radius={RADIUS.md} style={{ borderColor: theme.accentBorder }}>
            <View style={styles.liveRow}>
              <ActivityIndicator size="small" color={theme.accent} />
              <View style={{ flex: 1, gap: 2 }}>
                <Text style={{ color: theme.text1, fontSize: 13, fontWeight: '600' }}>
                  {item.progressText || item.stage || (item.status === 'reviewing' ? 'AI 正在只读分析代码改动…' : '排队等待评审槽位…')}
                </Text>
                {(item.totalBatches || 0) > 1 && (
                  <Text style={{ color: theme.text3, fontSize: 11.5 }}>
                    批次进度：{Math.min(item.totalBatches || 1, (item.completedBatches || 0) + 1)} / {item.totalBatches}
                  </Text>
                )}
              </View>
              <GlassButton
                theme={theme}
                variant="danger"
                size="sm"
                label="停止"
                disabled={submitting}
                onPress={() => void onStop()}
              />
            </View>
          </GlassSurface>
        )}

        {/* Failed Banner */}
        {item.status === 'failed' && item.errorMsg ? (
          <GlassSurface theme={theme} radius={RADIUS.md} style={{ borderColor: theme.err }}>
            <View style={styles.liveRow}>
              <Ionicons name="alert-circle" size={18} color={theme.err} />
              <Text style={{ color: theme.err, fontSize: 12.5, flex: 1, lineHeight: 18 }}>
                {item.errorMsg}
              </Text>
              <GlassButton
                theme={theme}
                variant="primary"
                size="sm"
                label="重试"
                disabled={submitting || !online}
                onPress={() => void onRerun('')}
              />
            </View>
          </GlassSurface>
        ) : null}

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
          files.length > 0 ? (
            <View style={{ gap: 10 }}>
              <ScrollView
                horizontal
                showsHorizontalScrollIndicator={false}
                contentContainerStyle={{ gap: 7, paddingVertical: 2 }}
              >
                {files.map(f => {
                  const active = (selectedFile || files[0].path) === f.path;
                  const base = f.path.split('/').pop() || f.path;
                  const fCnt = findings.filter(x => x.included !== false && x.filePath && (x.filePath === f.path || f.path.endsWith('/' + x.filePath))).length;
                  return (
                    <Pressable
                      key={f.path}
                      onPress={() => void loadSingleFile(f.path)}
                      style={[
                        styles.fileChip,
                        {
                          backgroundColor: active ? theme.accentSoft : theme.sub,
                          borderColor: active ? theme.accentBorder : theme.border,
                        },
                      ]}
                    >
                      <Text style={{ color: active ? theme.accent : theme.text1, fontSize: 12, fontWeight: active ? '700' : '500' }}>
                        {base}
                      </Text>
                      <Text style={{ color: theme.ok, fontSize: 10.5, fontWeight: '600' }}>+{f.added || 0}</Text>
                      <Text style={{ color: theme.err, fontSize: 10.5, fontWeight: '600' }}>-{f.deletedLines || 0}</Text>
                      {fCnt > 0 && (
                        <View style={[styles.fileBadge, { backgroundColor: theme.warnSoft }]}>
                          <Text style={{ color: theme.warn, fontSize: 10, fontWeight: '700' }}>{fCnt}</Text>
                        </View>
                      )}
                    </Pressable>
                  );
                })}
              </ScrollView>

              {fileDiffLoading ? (
                <GlassSurface theme={theme} strong radius={RADIUS.lg}>
                  <View style={styles.diffCard}>
                    <Text style={{ color: theme.text3, fontSize: 13 }}>正在加载该文件 Diff…</Text>
                  </View>
                </GlassSurface>
              ) : fileDiffErr ? (
                <GlassSurface theme={theme} strong radius={RADIUS.lg}>
                  <View style={[styles.diffCard, { gap: 10 }]}>
                    <Text style={{ color: theme.err, fontSize: 13 }}>加载失败：{fileDiffErr}</Text>
                    <GlassButton
                      theme={theme}
                      variant="glass"
                      size="sm"
                      label="重新加载"
                      onPress={() => {
                        const fp = selectedFile || files[0].path;
                        setFileDiffCache(prev => {
                          const next = { ...prev };
                          delete next[fp];
                          return next;
                        });
                        void loadSingleFile(fp);
                      }}
                    />
                  </View>
                </GlassSurface>
              ) : fileDiffCache[selectedFile || files[0].path] ? (
                <DiffCodeView theme={theme} diff={fileDiffCache[selectedFile || files[0].path]} maxLines={320} />
              ) : (
                <GlassSurface theme={theme} strong radius={RADIUS.lg}>
                  <View style={styles.diffCard}>
                    <Text style={{ color: theme.text3, fontSize: 13 }}>该文件无文本 Diff 内容</Text>
                  </View>
                </GlassSurface>
              )}
            </View>
          ) : loadingDiff ? (
            <GlassSurface theme={theme} strong radius={RADIUS.lg}>
              <View style={styles.diffCard}>
                <Text style={{ color: theme.text3, fontSize: 13 }}>正在按需加载 Diff…</Text>
              </View>
            </GlassSurface>
          ) : diffError ? (
            <GlassSurface theme={theme} strong radius={RADIUS.lg}>
              <View style={[styles.diffCard, { gap: 10 }]}>
                <Text style={{ color: theme.err, fontSize: 13 }}>加载 Diff 失败：{diffError}</Text>
                <GlassButton theme={theme} variant="glass" size="sm" label="重试" onPress={onLoadDiff} />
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
        ) : tab === 'history' ? (
          historyList.length === 0 ? (
            <GlassSurface theme={theme} radius={RADIUS.lg}>
              <View style={styles.cardInner}>
                <Text style={{ color: theme.text3, fontSize: 13 }}>当前为第 1 轮评审，尚无历史轮次</Text>
              </View>
            </GlassSurface>
          ) : (
            <View style={{ gap: 10 }}>
              {historyList.map(h => (
                <GlassSurface key={`${h.round}_${h.commitSha || ''}`} theme={theme} radius={RADIUS.lg}>
                  <View style={styles.cardInner}>
                    <View style={styles.fTop}>
                      <Text style={{ color: theme.text1, fontSize: 13.5, fontWeight: '700' }}>第 {h.round} 轮</Text>
                      {h.commitSha ? (
                        <Text style={{ color: theme.text3, fontSize: 11.5 }}>{h.commitSha.slice(0, 7)}</Text>
                      ) : null}
                      <View
                        style={[
                          styles.miniBadge,
                          { backgroundColor: h.verdict === 'pass' ? theme.okSoft : theme.warnSoft },
                        ]}
                      >
                        <Text style={{ color: h.verdict === 'pass' ? theme.ok : theme.warn, fontSize: 11, fontWeight: '700' }}>
                          {h.verdict === 'pass' ? '通过' : `${(h.findings || []).length} 处问题`}
                        </Text>
                      </View>
                      {h.submittedAs ? (
                        <Text style={{ color: theme.text3, fontSize: 11, marginLeft: 'auto' }}>{h.submittedAs}</Text>
                      ) : null}
                    </View>
                    {h.summary ? <MarkdownView theme={theme} content={h.summary} compact /> : null}
                  </View>
                </GlassSurface>
              ))}
            </View>
          )
        ) : (
          <>
            {item.description && item.description.trim() ? (
              <GlassSurface theme={theme} radius={RADIUS.lg}>
                <View style={styles.cardInner}>
                  <View style={{ flexDirection: 'row', justifyContent: 'space-between', alignItems: 'center' }}>
                    <Text style={[styles.secLbl, { color: theme.text3 }]}>MR 说明</Text>
                    {item.description.length > 140 && (
                      <Pressable onPress={() => setDescExpanded(v => !v)} hitSlop={8}>
                        <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '600' }}>
                          {descExpanded ? '收起' : '展开'}
                        </Text>
                      </Pressable>
                    )}
                  </View>
                  <MarkdownView
                    theme={theme}
                    content={
                      descExpanded || item.description.length <= 140
                        ? item.description
                        : `${item.description.slice(0, 140)}…`
                    }
                    compact
                  />
                </View>
              </GlassSurface>
            ) : null}

            <GlassSurface theme={theme} radius={RADIUS.lg}>
              <View style={styles.cardInner}>
                <View style={{ flexDirection: 'row', justifyContent: 'space-between', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
                  <Text style={[styles.secLbl, { color: theme.text3 }]}>云效评审意见（可修改）</Text>
                  <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                    {canEditOpinion && (
                      <View style={[styles.miniSegTrack, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                        <Pressable
                          onPress={() => {
                            Haptics.selectionAsync().catch(() => {});
                            setCommentFormat('inline_and_summary');
                          }}
                          style={[
                            styles.miniSegBtn,
                            commentFormat === 'inline_and_summary' && { backgroundColor: theme.accentSoft },
                          ]}
                        >
                          <Text
                            style={{
                              color: commentFormat === 'inline_and_summary' ? theme.accent : theme.text3,
                              fontSize: 11,
                              fontWeight: '700',
                            }}
                          >
                            行内+总结
                          </Text>
                        </Pressable>
                        <Pressable
                          onPress={() => {
                            Haptics.selectionAsync().catch(() => {});
                            setCommentFormat('global_only');
                          }}
                          style={[
                            styles.miniSegBtn,
                            commentFormat === 'global_only' && { backgroundColor: theme.accentSoft },
                          ]}
                        >
                          <Text
                            style={{
                              color: commentFormat === 'global_only' ? theme.accent : theme.text3,
                              fontSize: 11,
                              fontWeight: '700',
                            }}
                          >
                            仅全局
                          </Text>
                        </Pressable>
                      </View>
                    )}
                    {canEditOpinion && (
                      <Pressable
                        onPress={() => {
                          Haptics.selectionAsync().catch(() => {});
                          setSummaryMode(m => (m === 'edit' ? 'preview' : 'edit'));
                        }}
                        hitSlop={6}
                        style={[styles.miniModePill, { backgroundColor: theme.sub, borderColor: theme.border }]}
                      >
                        <Text style={{ color: theme.accent, fontSize: 11, fontWeight: '700' }}>
                          {summaryMode === 'edit' ? '预览' : '编辑'}
                        </Text>
                      </Pressable>
                    )}
                  </View>
                </View>
                {canEditOpinion && summaryMode === 'edit' ? (
                  <TextInput
                    style={[styles.ta, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
                    value={summary}
                    onChangeText={txt => {
                      setSummary(txt);
                      scheduleDraftSave(txt, findings);
                    }}
                    multiline
                    placeholder="输入或修改将发布到云效的评审意见…"
                    placeholderTextColor={theme.text3}
                  />
                ) : summary.trim() ? (
                  <MarkdownView theme={theme} content={summary} />
                ) : (
                  <Text style={{ color: theme.text3, fontSize: 13 }}>
                    {isWorking ? '正在生成评审意见…' : '暂无评审意见，可直接编辑输入后发布'}
                  </Text>
                )}
                {item.writebackNote ? (
                  <View style={{ marginTop: 4 }}>
                    <MarkdownView theme={theme} content={item.writebackNote} compact />
                  </View>
                ) : null}
              </View>
            </GlassSurface>

            <View style={{ gap: 10 }}>
              <View style={{ flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between', paddingHorizontal: 4 }}>
                <Text style={[styles.secLbl, { color: theme.text3 }]}>
                  问题明细（已勾选 {includedCnt}/{findings.length} 条回写）
                </Text>
                {canEditOpinion && (
                  <Pressable
                    onPress={() =>
                      setFindingEditor({
                        index: -1,
                        severity: 'blocker',
                        filePath: '',
                        line: '',
                        title: '',
                        detail: '',
                        suggestion: '',
                      })
                    }
                    hitSlop={8}
                    style={{ flexDirection: 'row', alignItems: 'center', gap: 3 }}
                  >
                    <Ionicons name="add-circle-outline" size={14} color={theme.accent} />
                    <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '600' }}>添加意见</Text>
                  </Pressable>
                )}
              </View>

              {findings.length === 0 ? (
                !isWorking && item.status !== 'failed' && item.verdict === 'pass' ? (
                  <GlassSurface theme={theme} radius={RADIUS.lg}>
                    <View style={styles.cardInner}>
                      <Text style={{ color: theme.ok, fontSize: 14, fontWeight: '600' }}>✓ 未发现阻塞或风险问题</Text>
                    </View>
                  </GlassSurface>
                ) : !isWorking ? (
                  <GlassSurface theme={theme} radius={RADIUS.lg}>
                    <View style={styles.cardInner}>
                      <Text style={{ color: theme.text3, fontSize: 13 }}>暂无具体问题条目</Text>
                    </View>
                  </GlassSurface>
                ) : null
              ) : (
                orderedFindings.map(({ f, idx }) => {
                  const inc = f.included !== false;
                  const isBlocker = f.severity === 'blocker';
                  const sevColor = isBlocker ? theme.err : theme.warn;
                  return (
                    <Pressable key={f.id || idx} onPress={() => canEditOpinion && toggleFinding(idx)}>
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
                            <View
                              style={[
                                styles.miniBadge,
                                { backgroundColor: isBlocker ? theme.errSoft : theme.warnSoft },
                              ]}
                            >
                              <Text style={{ color: sevColor, fontSize: 11, fontWeight: '700' }}>
                                {isBlocker ? '需修改' : '建议'}
                              </Text>
                            </View>
                            {f.filePath ? (
                              <Pressable
                                style={{ flex: 1, flexDirection: 'row', alignItems: 'center', gap: 4 }}
                                onPress={e => {
                                  e.stopPropagation();
                                  openFilePreview(f.filePath);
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
                            ) : (
                              <Text style={{ color: theme.text3, fontSize: 11.5, flex: 1 }}>全局意见</Text>
                            )}
                            {f.published ? (
                              <View style={[styles.miniBadge, { backgroundColor: theme.okSoft }]}>
                                <Text style={{ color: theme.ok, fontSize: 10, fontWeight: '700' }}>已发</Text>
                              </View>
                            ) : f.isDraft ? (
                              <View style={[styles.miniBadge, { backgroundColor: theme.warnSoft }]}>
                                <Text style={{ color: theme.warn, fontSize: 10, fontWeight: '700' }}>草稿</Text>
                              </View>
                            ) : commentFormat === 'inline_and_summary' && f.inlineValid ? (
                              <View style={[styles.miniBadge, { backgroundColor: theme.accentSoft }]}>
                                <Text style={{ color: theme.accent, fontSize: 10, fontWeight: '700' }}>行内</Text>
                              </View>
                            ) : null}
                            {canEditOpinion && (
                              <Pressable
                                hitSlop={8}
                                onPress={e => {
                                  e.stopPropagation();
                                  setFindingEditor({
                                    index: idx,
                                    severity: isBlocker ? 'blocker' : 'suggestion',
                                    filePath: f.filePath || '',
                                    line: f.line ? String(f.line) : '',
                                    title: f.title || '',
                                    detail: f.detail || '',
                                    suggestion: f.suggestion || '',
                                  });
                                }}
                              >
                                <Ionicons name="create-outline" size={15} color={theme.text3} />
                              </Pressable>
                            )}
                          </View>
                          <InlineMarkdownText
                            theme={theme}
                            content={f.title}
                            style={{ ...styles.fTitle, color: theme.text1 }}
                          />
                          {f.detail && f.detail !== f.title ? (
                            <MarkdownView theme={theme} content={f.detail} compact />
                          ) : null}
                          {f.suggestion ? (
                            <View style={{ paddingTop: 4 }}>
                              <MarkdownView theme={theme} content={`**改法：** ${f.suggestion}`} compact />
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

      {canEditOpinion && (
        <View style={styles.footWrap}>
          <GlassSurface theme={theme} strong radius={RADIUS.xl}>
            {canSubmit ? (
              <View style={styles.footCol}>
                <View style={styles.foot}>
                  <GlassButton
                    theme={theme}
                    variant={hasIssues ? 'primary' : 'glass'}
                    size="sm"
                    icon="send-outline"
                    label={submitting ? '提交中…' : hasIssues ? `发布意见 (${includedCnt})` : '发布意见'}
                    disabled={submitting || (!summary.trim() && includedCnt === 0)}
                    onPress={() => confirmAndSubmit('COMMENT_ONLY', false)}
                    style={{ flex: 1.25 }}
                  />
                  <GlassButton
                    theme={theme}
                    variant="danger"
                    size="sm"
                    label="不通过"
                    disabled={submitting}
                    onPress={() => confirmAndSubmit('NOT_PASS', false)}
                    style={{ flex: 0.9 }}
                  />
                  <GlassButton
                    theme={theme}
                    variant={hasIssues ? 'glass' : 'success'}
                    size="sm"
                    icon="checkmark"
                    label={hasIssues ? '直接通过' : '通过'}
                    disabled={submitting}
                    onPress={() => confirmAndSubmit('PASS', false)}
                    style={{ flex: 1 }}
                  />
                </View>
                {hasIssues && (
                  <Pressable
                    disabled={submitting}
                    onPress={() => confirmAndSubmit('COMMENT_ONLY', true)}
                    style={styles.draftLinkRow}
                  >
                    <Ionicons name="document-outline" size={13} color={theme.text3} />
                    <Text style={{ color: theme.text3, fontSize: 12, fontWeight: '600' }}>
                      存为云效草稿（仅自己可见）
                    </Text>
                  </Pressable>
                )}
              </View>
            ) : (
              <View style={styles.foot}>
                <GlassButton
                  theme={theme}
                  variant="primary"
                  size="sm"
                  icon="send-outline"
                  label={submitting ? '发布中…' : '追加发布评审意见到云效'}
                  disabled={submitting || !summary.trim()}
                  onPress={() => confirmAndSubmit('COMMENT_ONLY', false)}
                  style={{ flex: 1 }}
                />
              </View>
            )}
          </GlassSurface>
        </View>
      )}

      {/* Rerun with optional extra instruction */}
      <BottomSheet
        visible={rerunSheetOpen}
        title="重新发起 AI 评审"
        theme={theme}
        onClose={() => setRerunSheetOpen(false)}
      >
        <View style={{ gap: 12, paddingBottom: 8 }}>
          <Text style={{ color: theme.text3, fontSize: 12, fontWeight: '600' }}>
            补充本次重评关注点（可选）
          </Text>
          <TextInput
            style={[styles.sheetInput, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
            value={rerunHint}
            onChangeText={setRerunHint}
            placeholder="例：重点核对空指针、并发安全与事务边界"
            placeholderTextColor={theme.text3}
          />
          <GlassButton
            theme={theme}
            variant="primary"
            size="lg"
            icon="refresh-outline"
            label={submitting ? '正在排队…' : '开始重评'}
            disabled={submitting}
            onPress={() => {
              const hint = rerunHint.trim();
              setRerunSheetOpen(false);
              void onRerun(hint);
            }}
          />
        </View>
      </BottomSheet>

      {/* Overflow Menu BottomSheet */}
      <BottomSheet
        visible={moreSheetOpen}
        title="更多操作"
        theme={theme}
        onClose={() => setMoreSheetOpen(false)}
      >
        <View style={{ gap: 10, paddingBottom: 8 }}>
          <GlassButton
            theme={theme}
            variant="glass"
            size="lg"
            icon="eye-off-outline"
            label="忽略此 MR"
            onPress={() => {
              setMoreSheetOpen(false);
              Alert.alert('确认忽略此 MR', '忽略后不再自动跟进，仍可手动重新评审。', [
                { text: '取消', style: 'cancel' },
                { text: '确认忽略', onPress: () => void onDismiss() },
              ]);
            }}
          />
          <GlassButton
            theme={theme}
            variant="danger"
            size="lg"
            icon="trash-outline"
            label="删除本地记录"
            onPress={() => {
              setMoreSheetOpen(false);
              Alert.alert('确认删除', '仅删除本地评审记录，不影响云效上的 MR 与评论。', [
                { text: '取消', style: 'cancel' },
                { text: '确认删除', style: 'destructive', onPress: () => void onDelete() },
              ]);
            }}
          />
        </View>
      </BottomSheet>

      {/* Add / Edit Finding BottomSheet */}
      <BottomSheet
        visible={Boolean(findingEditor)}
        title={findingEditor && findingEditor.index >= 0 ? '编辑评审意见' : '添加评审意见'}
        theme={theme}
        onClose={() => setFindingEditor(null)}
      >
        {findingEditor && (
          <View style={{ gap: 10, paddingBottom: 8 }}>
            <View style={{ flexDirection: 'row', gap: 8 }}>
              {(['blocker', 'suggestion'] as const).map(sev => {
                const active = findingEditor.severity === sev;
                return (
                  <Pressable
                    key={sev}
                    onPress={() => setFindingEditor({ ...findingEditor, severity: sev })}
                    style={[
                      styles.sevChoice,
                      {
                        backgroundColor: active ? (sev === 'blocker' ? theme.errSoft : theme.warnSoft) : theme.sub,
                        borderColor: active ? (sev === 'blocker' ? theme.err : theme.warn) : theme.border,
                      },
                    ]}
                  >
                    <Text
                      style={{
                        color: active ? (sev === 'blocker' ? theme.err : theme.warn) : theme.text2,
                        fontSize: 12.5,
                        fontWeight: '700',
                      }}
                    >
                      {sev === 'blocker' ? '需修改' : '建议'}
                    </Text>
                  </Pressable>
                );
              })}
            </View>
            <View style={{ flexDirection: 'row', gap: 8 }}>
              <TextInput
                style={[styles.sheetInput, { flex: 1, backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
                value={findingEditor.filePath}
                onChangeText={v => setFindingEditor({ ...findingEditor, filePath: v })}
                placeholder="文件路径（可选）"
                placeholderTextColor={theme.text3}
                autoCapitalize="none"
              />
              <TextInput
                style={[styles.sheetInput, { width: 82, backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
                value={findingEditor.line}
                onChangeText={v => setFindingEditor({ ...findingEditor, line: v.replace(/[^0-9]/g, '') })}
                placeholder="行号"
                placeholderTextColor={theme.text3}
                keyboardType="number-pad"
              />
            </View>
            <TextInput
              style={[styles.sheetInput, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
              value={findingEditor.title}
              onChangeText={v => setFindingEditor({ ...findingEditor, title: v })}
              placeholder="问题标题 *"
              placeholderTextColor={theme.text3}
            />
            <TextInput
              style={[styles.ta, { minHeight: 70, backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
              value={findingEditor.detail}
              onChangeText={v => setFindingEditor({ ...findingEditor, detail: v })}
              placeholder="问题描述（可选）"
              placeholderTextColor={theme.text3}
              multiline
            />
            <TextInput
              style={[styles.sheetInput, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
              value={findingEditor.suggestion}
              onChangeText={v => setFindingEditor({ ...findingEditor, suggestion: v })}
              placeholder="改法建议（可选）"
              placeholderTextColor={theme.text3}
            />
            <View style={{ flexDirection: 'row', gap: 8, marginTop: 4 }}>
              {findingEditor.index >= 0 && (
                <GlassButton
                  theme={theme}
                  variant="danger"
                  size="md"
                  label="删除"
                  onPress={deleteEditingFinding}
                  style={{ flex: 0.7 }}
                />
              )}
              <GlassButton
                theme={theme}
                variant="primary"
                size="md"
                label="保存意见"
                onPress={saveFindingEditor}
                style={{ flex: 1 }}
              />
            </View>
          </View>
        )}
      </BottomSheet>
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
  navTitle: { fontSize: 15.5, fontWeight: '700', maxWidth: 148, letterSpacing: -0.2 },
  segWrap: { paddingHorizontal: 18, marginBottom: 10 },
  segRow: { flexDirection: 'row', padding: 4, gap: 4 },
  segBtn: {
    flex: 1,
    alignItems: 'center',
    justifyContent: 'center',
    paddingVertical: 8.5,
    borderRadius: RADIUS.pill,
  },
  body: { paddingHorizontal: 18, paddingTop: 4, paddingBottom: 96, gap: 12 },
  title: { fontSize: 17, fontWeight: '700', lineHeight: 24, letterSpacing: -0.3 },
  liveRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 10,
    padding: 12,
  },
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
  sheetInput: {
    borderWidth: 1,
    borderRadius: RADIUS.md,
    paddingHorizontal: 12,
    minHeight: 42,
    paddingVertical: 0,
    fontSize: 14,
    lineHeight: 20,
    textAlignVertical: 'center',
    includeFontPadding: false,
  },
  sevChoice: {
    flex: 1,
    alignItems: 'center',
    paddingVertical: 9,
    borderRadius: RADIUS.md,
    borderWidth: 1,
  },
  fTop: { flexDirection: 'row', alignItems: 'center', gap: 7, flexWrap: 'wrap' },
  miniBadge: {
    paddingHorizontal: 7,
    paddingVertical: 2,
    borderRadius: RADIUS.pill,
  },
  fTitle: { fontSize: 14.5, fontWeight: '700', lineHeight: 20 },
  fileChip: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    paddingHorizontal: 10,
    paddingVertical: 6.5,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  fileBadge: {
    paddingHorizontal: 5,
    paddingVertical: 1,
    borderRadius: RADIUS.pill,
  },
  diffCard: { padding: 14 },
  footWrap: {
    paddingHorizontal: 14,
    paddingBottom: Platform.OS === 'ios' ? 20 : 12,
    paddingTop: 4,
  },
  footCol: { padding: 10, gap: 8 },
  foot: { flexDirection: 'row', gap: 8 },
  draftLinkRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 5,
    paddingVertical: 2,
  },
  miniSegTrack: {
    flexDirection: 'row',
    alignItems: 'center',
    padding: 2,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
    gap: 2,
  },
  miniSegBtn: {
    paddingHorizontal: 8,
    paddingVertical: 3,
    borderRadius: RADIUS.pill,
  },
  miniModePill: {
    paddingHorizontal: 9,
    paddingVertical: 4,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
});
