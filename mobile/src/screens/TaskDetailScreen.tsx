import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  Animated,
  BackHandler,
  Dimensions,
  Easing,
  Image,
  KeyboardAvoidingView,
  Linking,
  PanResponder,
  Platform,
  Pressable,
  ScrollView,
  StyleSheet,
  Text,
  TextInput,
  View,
} from 'react-native';
import { useSafeAreaInsets } from 'react-native-safe-area-context';
import { LinearGradient } from 'expo-linear-gradient';
import * as Haptics from 'expo-haptics';
import { Ionicons } from '@expo/vector-icons';
import { GlassButton, GlassSurface } from '../components/LiquidGlass';
import { InlineMarkdownText, InlinePreviewImage, MarkdownView } from '../components/MarkdownView';
import { AgentWorkbenchCard } from '../components/AgentOutputView';
import { usePreview } from '../context/PreviewContext';
import { formatDueBadge } from '../utils/agentSteps';
import { splitRoleMeta } from '../utils/splitHelpers';
import { isBareImageUrl, isHtmlExt, isImageExt, extractExt, formatFileSize } from '../utils/fileRef';
import { pickCompressedScreenshot, type PickedImageAttachment } from '../utils/media';
import { RADIUS, type ThemePalette } from '../theme';
import type { MobileTaskDetail } from '../types';

type DetailTabKey = 'overview' | 'summary' | 'comments' | 'agent';

interface DetailTabDef {
  key: DetailTabKey;
  label: string;
  icon: keyof typeof Ionicons.glyphMap;
}

interface TaskDetailScreenProps {
  theme: ThemePalette;
  task: MobileTaskDetail;
  online: boolean;
  screenText: string;
  loadingScreen: boolean;
  lastScreenUpdatedAt?: number;
  busy: boolean;
  onBack: () => void;
  onLoadScreen: () => void;
  onOpenDispatch: () => void;
  onOpenSplit: () => void;
  onRefreshSplitChildren: () => void;
  onRetrySplitChild: (childId: string) => void;
  onRemoveSplitChild: (childId: string) => void;
  onJumpToTask: (taskId: string) => void;
  refreshingSplit?: boolean;
  onOpenCheckpoint: () => void;
  onQuickReplyCheckpointOption?: (opt: string) => void;
  onReviewAccept: () => void;
  onReviewRework: (reason: string) => void;
  onCancelTurn: () => void;
  onAbortTask: () => void;
  onWithdrawQueued: () => void;
  onCloseTask: () => void;
  onSendMessage: (text: string, mode: 'steer' | 'queue', image: PickedImageAttachment | null) => Promise<void>;
}

const TASK_STATUS_LABEL: Record<string, string> = {
  needs_me: '待审批',
  review: '待验收',
  running: '执行中',
  queued: '排队中',
  inbox: '待派发',
  done: '已完成',
  failed: '失败',
  cancelled: '已取消',
  shelved: '已搁置',
};

const RAIL_ITEM_H = 44;
const RAIL_W = 38;
const RAIL_EDGE = 5;

export function TaskDetailScreen({
  theme,
  task,
  online,
  screenText,
  loadingScreen,
  lastScreenUpdatedAt,
  busy,
  onBack,
  onLoadScreen,
  onOpenDispatch,
  onOpenSplit,
  onRefreshSplitChildren,
  onRetrySplitChild,
  onRemoveSplitChild,
  onJumpToTask,
  refreshingSplit = false,
  onOpenCheckpoint,
  onQuickReplyCheckpointOption,
  onReviewAccept,
  onReviewRework,
  onCancelTurn,
  onAbortTask,
  onWithdrawQueued,
  onCloseTask,
  onSendMessage,
}: TaskDetailScreenProps) {
  const [input, setInput] = useState('');
  const [sendMode, setSendMode] = useState<'queue' | 'steer'>('queue');
  const [image, setImage] = useState<PickedImageAttachment | null>(null);
  const [reworkOpen, setReworkOpen] = useState(false);
  const [reworkReason, setReworkReason] = useState('');
  const [railTucked, setRailTucked] = useState(false);
  const [railSide, setRailSide] = useState<'left' | 'right'>('right');

  const winInit = Dimensions.get('window');
  const stageSizeRef = useRef({ w: winInit.width, h: Math.max(360, winInit.height - 220) });
  const railPosRef = useRef({ x: winInit.width - RAIL_W - RAIL_EDGE, y: 320 });
  const railAnim = useRef(new Animated.ValueXY({ x: winInit.width - RAIL_W - RAIL_EDGE, y: 320 })).current;
  const railInitDoneRef = useRef(false);
  const railHeightRef = useRef(210);
  const railSideRef = useRef<'left' | 'right'>('right');
  const dragStartPosRef = useRef({ x: 0, y: 0 });

  const insets = useSafeAreaInsets();
  const { openFilePreview } = usePreview();
  const dueBadge = formatDueBadge(task.due, task.st === 'done');

  const isRunning = task.st === 'running';
  const isQueued = task.st === 'queued';
  const isReview = task.st === 'review';
  const isInbox = task.st === 'inbox';
  const hasCP = Boolean(task.activeCheckpoint && !task.activeCheckpoint.resolvedAt);

  const hasSummaryTab = Boolean(
    task.summary || task.verifyResult || task.caveats || task.latestProgress || task.lastError,
  );
  const commentsCount = (task.comments || []).length;
  const stepsCount = (task.steps || []).length;

  const tabs = useMemo<DetailTabDef[]>(() => {
    const list: DetailTabDef[] = [{ key: 'overview', label: '详情', icon: 'document-text-outline' }];
    if (hasSummaryTab) {
      list.push({ key: 'summary', label: '摘要', icon: 'sparkles-outline' });
    }
    if (commentsCount > 0) {
      list.push({ key: 'comments', label: '备注', icon: 'chatbubbles-outline' });
    }
    list.push({ key: 'agent', label: '输出', icon: 'pulse-outline' });
    return list;
  }, [hasSummaryTab, commentsCount]);

  railHeightRef.current = tabs.length * RAIL_ITEM_H + 38;

  const railPan = useRef(
    PanResponder.create({
      onStartShouldSetPanResponder: () => false,
      onMoveShouldSetPanResponder: (_, gs) => Math.abs(gs.dx) > 6 || Math.abs(gs.dy) > 6,
      onMoveShouldSetPanResponderCapture: (_, gs) => Math.abs(gs.dx) > 6 || Math.abs(gs.dy) > 6,
      onPanResponderTerminationRequest: () => false,
      onShouldBlockNativeResponder: () => true,
      onPanResponderGrant: () => {
        Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light).catch(() => {});
        dragStartPosRef.current = { ...railPosRef.current };
      },
      onPanResponderMove: (_, gs) => {
        const { w, h } = stageSizeRef.current;
        const rh = railHeightRef.current;
        const nextX = Math.max(RAIL_EDGE, Math.min(w - RAIL_W - RAIL_EDGE, dragStartPosRef.current.x + gs.dx));
        const nextY = Math.max(8, Math.min(Math.max(8, h - rh - 8), dragStartPosRef.current.y + gs.dy));
        railPosRef.current = { x: nextX, y: nextY };
        railAnim.setValue({ x: nextX, y: nextY });
      },
      onPanResponderRelease: () => {
        const { w, h } = stageSizeRef.current;
        const rh = railHeightRef.current;
        const centerX = railPosRef.current.x + RAIL_W / 2;
        const nextSide: 'left' | 'right' = centerX < w / 2 ? 'left' : 'right';
        const snapX = nextSide === 'left' ? RAIL_EDGE : Math.max(RAIL_EDGE, w - RAIL_W - RAIL_EDGE);
        const snapY = Math.max(8, Math.min(Math.max(8, h - rh - 8), railPosRef.current.y));
        railPosRef.current = { x: snapX, y: snapY };
        if (railSideRef.current !== nextSide) {
          railSideRef.current = nextSide;
          setRailSide(nextSide);
        }
        Haptics.selectionAsync().catch(() => {});
        Animated.spring(railAnim, {
          toValue: { x: snapX, y: snapY },
          useNativeDriver: true,
          speed: 24,
          bounciness: 5,
        }).start();
      },
      onPanResponderTerminate: () => {
        const { w, h } = stageSizeRef.current;
        const rh = railHeightRef.current;
        const snapX = railSideRef.current === 'left' ? RAIL_EDGE : Math.max(RAIL_EDGE, w - RAIL_W - RAIL_EDGE);
        const snapY = Math.max(8, Math.min(Math.max(8, h - rh - 8), railPosRef.current.y));
        railPosRef.current = { x: snapX, y: snapY };
        Animated.spring(railAnim, {
          toValue: { x: snapX, y: snapY },
          useNativeDriver: true,
          speed: 24,
          bounciness: 5,
        }).start();
      },
    }),
  ).current;

  const pickDefaultTab = useCallback((): DetailTabKey => {
    if ((task.st === 'running' || task.st === 'needs_me') && stepsCount > 0) return 'agent';
    if (task.st === 'review' && hasSummaryTab) return 'summary';
    return 'overview';
  }, [task.st, stepsCount, hasSummaryTab]);

  const [activeTab, setActiveTab] = useState<DetailTabKey>(pickDefaultTab);
  const scrollRef = useRef<ScrollView | null>(null);

  // Immersive reading mode: collapse pinned action bar & auto-tuck floating rail while scrolling down
  const [actionsHidden, setActionsHidden] = useState(false);
  const actionsHiddenRef = useRef(false);
  const lastScrollYRef = useRef(0);
  const actionsVisAnim = useRef(new Animated.Value(1)).current;

  const setActionsCollapsed = useCallback(
    (hide: boolean) => {
      if (actionsHiddenRef.current === hide) return;
      actionsHiddenRef.current = hide;
      setActionsHidden(hide);
      Animated.timing(actionsVisAnim, {
        toValue: hide ? 0 : 1,
        duration: 180,
        easing: Easing.out(Easing.cubic),
        useNativeDriver: false,
      }).start();
    },
    [actionsVisAnim],
  );

  useEffect(() => {
    if (reworkOpen) setActionsCollapsed(false);
  }, [reworkOpen, setActionsCollapsed]);

  const handleContentScroll = useCallback(
    (e: { nativeEvent: { contentOffset: { y: number } } }) => {
      const y = e.nativeEvent.contentOffset.y;
      const dy = y - lastScrollYRef.current;
      lastScrollYRef.current = y;
      if (y <= 16) {
        setActionsCollapsed(false);
        return;
      }
      if (!reworkOpen && dy > 14 && y > 44) {
        setActionsCollapsed(true);
        setRailTucked(prev => (prev ? prev : true));
      } else if (dy < -18) {
        setActionsCollapsed(false);
      }
    },
    [reworkOpen, setActionsCollapsed],
  );

  // Smooth GPU-accelerated tab transition + sliding pill indicator
  const fadeAnim = useRef(new Animated.Value(1)).current;
  const slideAnim = useRef(new Animated.Value(0)).current;
  const indicatorY = useRef(new Animated.Value(0)).current;

  // Reset tab smoothly only when navigating to a different task ID
  const lastTaskIdRef = useRef(task.id);
  useEffect(() => {
    if (lastTaskIdRef.current !== task.id) {
      lastTaskIdRef.current = task.id;
      setActiveTab(pickDefaultTab());
      setActionsCollapsed(false);
      lastScrollYRef.current = 0;
    }
  }, [task.id, pickDefaultTab, setActionsCollapsed]);

  // Ensure activeTab remains valid if tabs list changes dynamically
  useEffect(() => {
    if (!tabs.some(t => t.key === activeTab)) {
      setActiveTab('overview');
    }
  }, [tabs, activeTab]);

  const activeIdx = Math.max(0, tabs.findIndex(t => t.key === activeTab));

  useEffect(() => {
    Animated.spring(indicatorY, {
      toValue: activeIdx * RAIL_ITEM_H,
      useNativeDriver: true,
      speed: 26,
      bounciness: 5,
    }).start();
  }, [activeIdx, indicatorY]);

  useEffect(() => {
    // Smooth GPU-accelerated entrance on tab switch (keep opacity 1 on summary so Android WebView/Mermaid never dims)
    slideAnim.setValue(8);
    if (activeTab === 'summary') {
      fadeAnim.setValue(1);
      Animated.timing(slideAnim, {
        toValue: 0,
        duration: 180,
        easing: Easing.out(Easing.cubic),
        useNativeDriver: true,
      }).start();
    } else {
      fadeAnim.setValue(0.88);
      Animated.parallel([
        Animated.timing(fadeAnim, {
          toValue: 1,
          duration: 160,
          easing: Easing.out(Easing.cubic),
          useNativeDriver: true,
        }),
        Animated.timing(slideAnim, {
          toValue: 0,
          duration: 180,
          easing: Easing.out(Easing.cubic),
          useNativeDriver: true,
        }),
      ]).start();
    }
  }, [activeTab, fadeAnim, slideAnim]);

  const switchTab = useCallback(
    (next: DetailTabKey) => {
      setActionsCollapsed(false);
      lastScrollYRef.current = 0;
      if (next === activeTab) {
        scrollRef.current?.scrollTo({ y: 0, animated: true });
        return;
      }
      Haptics.selectionAsync().catch(() => {});
      setActiveTab(next);
      scrollRef.current?.scrollTo({ y: 0, animated: false });
    },
    [activeTab, setActionsCollapsed],
  );

  useEffect(() => {
    const sub = BackHandler.addEventListener('hardwareBackPress', () => {
      onBack();
      return true;
    });
    return () => sub.remove();
  }, [onBack]);

  // Filter attachment shelf: keep local attachments + non-inline sourceMedia (avoid duplicating inline images
  // or showing bogus non-image web links mistakenly cached as `inl_*` in older versions).
  const shelfSourceMedia = useMemo(() => {
    const all = task.sourceMedia || [];
    const textPool = `${task.description || ''}\n${(task.comments || []).map(c => c.content).join('\n')}`;
    const hasInlineImgSyntax = /!\[|mediaId=|<img\b/i.test(textPool);
    return all.filter(sm => {
      if (sm.remoteUrl && !isBareImageUrl(sm.remoteUrl) && !sm.localPath && !sm.previewUrl && sm.kind === 'image') {
        // Reject non-image webpage URLs (e.g. Yunxiao workitem page links)
        return false;
      }
      if (sm.inline && hasInlineImgSyntax) {
        return false;
      }
      return true;
    });
  }, [task.sourceMedia, task.description, task.comments]);

  const hasAttachmentsOrMedia = (task.attachments?.length || 0) + shelfSourceMedia.length > 0;

  const handleSend = async () => {
    if ((!input.trim() && !image) || !online || busy) return;
    const text = input.trim();
    const img = image;
    setInput('');
    setImage(null);
    Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light).catch(() => {});
    await onSendMessage(text, isRunning ? sendMode : 'steer', img);
  };

  const handlePickImage = async () => {
    try {
      const picked = await pickCompressedScreenshot();
      if (picked) setImage(picked);
    } catch {}
  };

  const statusTone =
    task.st === 'done'
      ? { bg: theme.okSoft, fg: theme.ok }
      : task.st === 'needs_me'
        ? { bg: theme.warnSoft, fg: theme.warn }
        : task.st === 'failed'
          ? { bg: theme.errSoft, fg: theme.err }
          : { bg: theme.accentSoft, fg: theme.accent };

  return (
    <KeyboardAvoidingView
      style={styles.root}
      behavior={Platform.OS === 'ios' ? 'padding' : undefined}
      keyboardVerticalOffset={Platform.OS === 'ios' ? insets.top : 0}
    >
      {/* Compact Top Navigation + Status Pill */}
      <View style={styles.nav}>
        <Pressable onPress={onBack} hitSlop={10}>
          <GlassSurface theme={theme} strong radius={RADIUS.pill}>
            <View style={styles.backPill}>
              <Ionicons name="chevron-back" size={16} color={theme.text1} />
              <Text style={{ color: theme.text1, fontSize: 13, fontWeight: '600' }}>返回</Text>
            </View>
          </GlassSurface>
        </Pressable>
        <Text style={[styles.navTitle, { color: theme.text1 }]} numberOfLines={1}>
          {task.title}
        </Text>
        <View style={[styles.navStatusPill, { backgroundColor: statusTone.bg }]}>
          <Text style={{ color: statusTone.fg, fontSize: 11, fontWeight: '700' }}>
            {TASK_STATUS_LABEL[task.st] || task.st}
          </Text>
        </View>
      </View>

      {/* Pinned Single-Row Action Bar — collapses smoothly while scrolling down for immersive reading */}
      {(hasCP || isInbox || task.st === 'failed' || isReview || isRunning || isQueued || task.st !== 'done') && (
        <Animated.View
          pointerEvents={actionsHidden ? 'none' : 'auto'}
          style={[
            styles.pinnedActionsWrap,
            {
              borderBottomColor: theme.border,
              maxHeight: actionsVisAnim.interpolate({
                inputRange: [0, 1],
                outputRange: [0, reworkOpen ? 120 : 54],
              }),
              opacity: actionsVisAnim,
              paddingBottom: actionsVisAnim.interpolate({
                inputRange: [0, 1],
                outputRange: [0, 9],
              }),
              borderBottomWidth: actionsHidden ? 0 : StyleSheet.hairlineWidth,
              overflow: 'hidden',
            },
          ]}
        >
          <View style={styles.actions}>
            {hasCP && (
              <GlassButton
                theme={theme}
                variant="warn"
                size="sm"
                icon="hand-left-outline"
                label="审批"
                disabled={!online || busy}
                onPress={onOpenCheckpoint}
                style={{ flex: 1 }}
              />
            )}
            {(isInbox || task.st === 'failed') && (
              <GlassButton
                theme={theme}
                variant="primary"
                size="sm"
                icon="paper-plane-outline"
                label="派发"
                disabled={!online || busy}
                onPress={onOpenDispatch}
                style={{ flex: 1 }}
              />
            )}
            {!isRunning && (
              <GlassButton
                theme={theme}
                variant="glass"
                size="sm"
                icon="sparkles-outline"
                label="AI拆单"
                disabled={!online || busy}
                onPress={onOpenSplit}
                style={{ flex: 1 }}
              />
            )}
            {isReview && (
              <>
                <GlassButton
                  theme={theme}
                  variant="success"
                  size="sm"
                  icon="checkmark-circle-outline"
                  label="验收通过"
                  disabled={!online || busy}
                  onPress={onReviewAccept}
                  style={{ flex: 1 }}
                />
                <GlassButton
                  theme={theme}
                  variant="warn"
                  size="sm"
                  icon="refresh-outline"
                  label="打回返工"
                  disabled={!online || busy}
                  onPress={() => setReworkOpen(v => !v)}
                  style={{ flex: 1 }}
                />
              </>
            )}
            {isRunning && (
              <>
                <GlassButton
                  theme={theme}
                  variant="warn"
                  size="sm"
                  icon="pause-circle-outline"
                  label="停止本轮"
                  disabled={!online || busy}
                  onPress={onCancelTurn}
                  style={{ flex: 1 }}
                />
                <GlassButton
                  theme={theme}
                  variant="danger"
                  size="sm"
                  icon="stop-circle-outline"
                  label="彻底中止"
                  disabled={!online || busy}
                  onPress={onAbortTask}
                  style={{ flex: 1 }}
                />
              </>
            )}
            {isQueued && (
              <GlassButton
                theme={theme}
                variant="glass"
                size="sm"
                label="撤回排队"
                disabled={!online || busy}
                onPress={onWithdrawQueued}
                style={{ flex: 1 }}
              />
            )}
            {task.st !== 'done' && !isRunning && (
              <GlassButton
                theme={theme}
                variant="glass"
                size="sm"
                icon="checkmark-done-outline"
                label="标记完成"
                disabled={!online || busy}
                onPress={onCloseTask}
                style={{ flex: 1 }}
              />
            )}
          </View>

          {reworkOpen && (
            <View style={styles.reworkBox}>
              <TextInput
                style={[styles.reworkInput, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
                value={reworkReason}
                onChangeText={setReworkReason}
                placeholder="输入返工修改意见"
                placeholderTextColor={theme.text3}
              />
              <GlassButton
                theme={theme}
                variant="warn"
                size="sm"
                label="确认返工"
                onPress={() => {
                  if (!reworkReason.trim()) return;
                  onReviewRework(reworkReason.trim());
                  setReworkReason('');
                  setReworkOpen(false);
                }}
              />
            </View>
          )}
        </Animated.View>
      )}

      {/* Main Content Area + Draggable Edge-Snapping Floating Liquid Glass Tab Rail */}
      <View
        style={styles.stage}
        onLayout={e => {
          const { width, height } = e.nativeEvent.layout;
          if (width <= 0 || height <= 0) return;
          stageSizeRef.current = { w: width, h: height };
          const rh = railHeightRef.current;
          const snapX = railSideRef.current === 'left' ? RAIL_EDGE : Math.max(RAIL_EDGE, width - RAIL_W - RAIL_EDGE);
          // Default anchor in lower-right thumb zone (~64%) so top controls, Agent Workbench & `展开` stay 100% unobstructed
          let initY = railPosRef.current.y;
          if (!railInitDoneRef.current) {
            railInitDoneRef.current = true;
            initY = Math.round(height * 0.64);
          }
          const snapY = Math.max(8, Math.min(Math.max(8, height - rh - 8), initY));
          railPosRef.current = { x: snapX, y: snapY };
          railAnim.setValue({ x: snapX, y: snapY });
        }}
      >
        <ScrollView
          ref={scrollRef}
          contentContainerStyle={styles.body}
          keyboardShouldPersistTaps="handled"
          showsVerticalScrollIndicator={false}
          onScroll={handleContentScroll}
          scrollEventThrottle={16}
        >
          <Animated.View
            style={{
              opacity: fadeAnim,
              transform: [{ translateY: slideAnim }],
              gap: 12,
            }}
          >
            {/* Prominent Inline Agent Inquiry / Checkpoint Card (full on Overview, compact strip on other tabs) */}
            {hasCP && task.activeCheckpoint && activeTab === 'overview' && (
              <GlassSurface
                theme={theme}
                strong
                radius={RADIUS.lg}
                style={{
                  borderColor:
                    task.activeCheckpoint.highRisk || task.activeCheckpoint.kind === 'high_risk'
                      ? theme.errBorder
                      : theme.warnBorder,
                }}
              >
                <View style={styles.cardInner}>
                  <View style={styles.splitHeadRow}>
                    <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6, flex: 1 }}>
                      <Ionicons
                        name={task.activeCheckpoint.highRisk ? 'warning-outline' : 'help-circle-outline'}
                        size={16}
                        color={task.activeCheckpoint.highRisk ? theme.err : theme.warn}
                      />
                      <Text
                        style={{
                          flex: 1,
                          color: task.activeCheckpoint.highRisk ? theme.err : theme.warn,
                          fontSize: 13,
                          fontWeight: '700',
                        }}
                        numberOfLines={1}
                      >
                        {task.activeCheckpoint.title || '智能体等待你的回复'}
                      </Text>
                    </View>
                    <Pressable
                      disabled={!online || busy}
                      onPress={onOpenCheckpoint}
                      style={[
                        styles.splitMiniBtn,
                        { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder },
                      ]}
                    >
                      <Ionicons name="sparkles-outline" size={12} color={theme.accent} />
                      <Text style={{ color: theme.accent, fontSize: 11, fontWeight: '700' }}>
                        回复 / 参谋
                      </Text>
                    </Pressable>
                  </View>

                  {task.activeCheckpoint.prompt ? (
                    <MarkdownView
                      theme={theme}
                      content={task.activeCheckpoint.prompt}
                      compact
                      taskId={task.id}
                    />
                  ) : null}

                  {Array.isArray(task.activeCheckpoint.options) &&
                    task.activeCheckpoint.options.length > 0 &&
                    !task.activeCheckpoint.multiSelect &&
                    onQuickReplyCheckpointOption && (
                      <View style={{ flexDirection: 'row', flexWrap: 'wrap', gap: 7, marginTop: 2 }}>
                        {task.activeCheckpoint.options.slice(0, 4).map(opt => (
                          <Pressable
                            key={opt}
                            disabled={!online || busy}
                            onPress={() => {
                              Haptics.selectionAsync().catch(() => {});
                              onQuickReplyCheckpointOption(opt);
                            }}
                            style={[
                              styles.cpQuickOpt,
                              { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder },
                            ]}
                          >
                            <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '600' }} numberOfLines={2}>
                              {opt}
                            </Text>
                          </Pressable>
                        ))}
                      </View>
                    )}

                  {task.activeCheckpoint.multiSelect && (
                    <GlassButton
                      theme={theme}
                      variant="warn"
                      size="sm"
                      icon="checkbox-outline"
                      label="打开多选回复"
                      disabled={!online || busy}
                      onPress={onOpenCheckpoint}
                    />
                  )}
                </View>
              </GlassSurface>
            )}

            {/* TAB 1: 详情（通栏无框阅读画布 + 独立结构化模块） */}
            {activeTab === 'overview' && (
              <>
                <View style={styles.readingCanvas}>
                  <InlineMarkdownText
                    theme={theme}
                    content={task.title}
                    taskId={task.id}
                    style={{ ...styles.title, color: theme.text1 }}
                  />
                  <View style={styles.metaRow}>
                    {task.repo ? (
                      <View style={[styles.chip, { backgroundColor: theme.sub }]}>
                        <Ionicons name="git-branch-outline" size={11.5} color={theme.text3} />
                        <Text style={{ color: theme.text2, fontSize: 11.5 }}>{task.repo}</Text>
                      </View>
                    ) : null}
                    {task.bay ? (
                      <View style={[styles.chip, { backgroundColor: theme.sub }]}>
                        <Ionicons name="hardware-chip-outline" size={11.5} color={theme.text3} />
                        <Text style={{ color: theme.text2, fontSize: 11.5 }}>
                          {task.bay}
                          {task.model ? ` · ${task.model}` : ''}
                        </Text>
                      </View>
                    ) : null}
                    {dueBadge ? (
                      <View
                        style={[
                          styles.chip,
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
                          size={11.5}
                          color={
                            dueBadge.tone === 'err'
                              ? theme.err
                              : dueBadge.tone === 'warn'
                                ? theme.warn
                                : theme.text3
                          }
                        />
                        <Text
                          style={{
                            color:
                              dueBadge.tone === 'err'
                                ? theme.err
                                : dueBadge.tone === 'warn'
                                  ? theme.warn
                                  : theme.text2,
                            fontSize: 11.5,
                            fontWeight: dueBadge.tone === 'muted' ? '500' : '600',
                          }}
                        >
                          {dueBadge.label}
                        </Text>
                      </View>
                    ) : null}
                  </View>

                  {task.description ? (
                    <View style={[styles.canvasBodyDivider, { borderTopColor: theme.border }]}>
                      <MarkdownView theme={theme} content={task.description} taskId={task.id} />
                    </View>
                  ) : (
                    <Text style={{ color: theme.text3, fontSize: 13 }}>暂无详细需求描述</Text>
                  )}

                  {task.splitReviewed && !(task.splitChildren && task.splitChildren.length > 0) && (
                    <Pressable
                      onPress={onOpenSplit}
                      disabled={!online}
                      style={[
                        styles.splitReviewedBar,
                        { backgroundColor: theme.okSoft, borderColor: theme.okBorder },
                      ]}
                    >
                      <Ionicons name="checkmark-circle-outline" size={14} color={theme.ok} />
                      <Text style={{ flex: 1, color: theme.ok, fontSize: 12, fontWeight: '600' }}>
                        已评估不拆{task.splitReviewNote ? ` · ${task.splitReviewNote}` : ''}
                      </Text>
                      <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '600' }}>管理</Text>
                    </Pressable>
                  )}
                </View>

                {/* Split Children Collaboration Tracker */}
                {Array.isArray(task.splitChildren) && task.splitChildren.length > 0 && (() => {
                  const list = task.splitChildren!;
                  const yxCount = list.filter(c => c.yunxiaoId).length;
                  const doneCount = list.filter(c =>
                    /完成|已关闭|已修复|done|closed/i.test(String(c.yunxiaoStatus || '')),
                  ).length;
                  return (
                    <GlassSurface theme={theme} strong radius={RADIUS.lg}>
                      <View style={styles.cardInner}>
                        <View style={styles.splitHeadRow}>
                          <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6, flex: 1 }}>
                            <Ionicons name="git-branch-outline" size={14.5} color={theme.accent} />
                            <Text style={[styles.secLbl, { color: theme.text2 }]}>
                              已拆分子单 ({doneCount}/{list.length})
                            </Text>
                          </View>
                          <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                            {yxCount > 0 && (
                              <Pressable
                                disabled={!online || refreshingSplit}
                                onPress={onRefreshSplitChildren}
                                style={[styles.splitMiniBtn, { backgroundColor: theme.sub, borderColor: theme.border }]}
                              >
                                <Ionicons name="refresh-outline" size={12} color={theme.text2} />
                                <Text style={{ color: theme.text2, fontSize: 11, fontWeight: '600' }}>
                                  {refreshingSplit ? '刷新中' : '刷新'}
                                </Text>
                              </Pressable>
                            )}
                            <Pressable
                              disabled={!online}
                              onPress={onOpenSplit}
                              style={[styles.splitMiniBtn, { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder }]}
                            >
                              <Ionicons name="sparkles-outline" size={12} color={theme.accent} />
                              <Text style={{ color: theme.accent, fontSize: 11, fontWeight: '700' }}>继续拆</Text>
                            </Pressable>
                          </View>
                        </View>

                        <View style={{ gap: 8 }}>
                          {list.map(ch => {
                            const rm = splitRoleMeta(ch.role);
                            const stTxt = ch.yunxiaoStatus || (ch.syncError ? '建单失败' : ch.localTaskId ? '已建本地待办' : '已记录');
                            const isDone = /完成|已关闭|已修复|done|closed/i.test(stTxt);
                            const isErr = Boolean(ch.syncError);
                            const stColor = isDone ? theme.ok : isErr ? theme.err : theme.accent;
                            const stBg = isDone ? theme.okSoft : isErr ? theme.errSoft : theme.accentSoft;
                            return (
                              <View
                                key={ch.id}
                                style={[styles.splitChildCard, { backgroundColor: theme.sub, borderColor: theme.border }]}
                              >
                                <View style={styles.splitChildTop}>
                                  <View style={[styles.splitRolePill, { backgroundColor: theme.accentSoft }]}>
                                    <Text style={{ color: theme.accent, fontSize: 10.5, fontWeight: '700' }}>
                                      {ch.roleLabel || rm.label}
                                    </Text>
                                  </View>
                                  <Text style={{ flex: 1, color: theme.text1, fontSize: 13, fontWeight: '600' }} numberOfLines={2}>
                                    {ch.title}
                                  </Text>
                                  <View style={[styles.splitRolePill, { backgroundColor: stBg }]}>
                                    <Text style={{ color: stColor, fontSize: 10.5, fontWeight: '700' }}>{stTxt}</Text>
                                  </View>
                                </View>

                                <View style={styles.splitChildMeta}>
                                  <Text style={{ color: theme.text3, fontSize: 11.5 }}>
                                    负责人：{ch.assigneeName || (ch.ownerScope === 'self' ? '我自己' : '未指定')}
                                  </Text>
                                  {ch.yunxiaoId ? (
                                    <Pressable
                                      onPress={() => {
                                        if (ch.yunxiaoUrl) void Linking.openURL(ch.yunxiaoUrl).catch(() => {});
                                      }}
                                    >
                                      <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '600' }}>
                                        {ch.yunxiaoSerial || '云效单'} ↗
                                      </Text>
                                    </Pressable>
                                  ) : null}
                                  {ch.localTaskId ? (
                                    <Pressable onPress={() => onJumpToTask(ch.localTaskId!)}>
                                      <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '600' }}>
                                        查看待办 →
                                      </Text>
                                    </Pressable>
                                  ) : null}
                                </View>

                                {Array.isArray(ch.dependsOnLabels) && ch.dependsOnLabels.length > 0 && (
                                  <Text style={{ color: theme.text3, fontSize: 11 }}>
                                    前置依赖：{ch.dependsOnLabels.join('；')}
                                  </Text>
                                )}

                                {ch.syncError ? (
                                  <View style={[styles.splitErrRow, { backgroundColor: theme.errSoft, borderColor: theme.errBorder }]}>
                                    <Text style={{ flex: 1, color: theme.err, fontSize: 11.5 }}>
                                      建单失败：{ch.syncError}
                                    </Text>
                                    <Pressable
                                      disabled={!online || busy}
                                      onPress={() => onRetrySplitChild(ch.id)}
                                      style={[styles.splitMiniBtn, { backgroundColor: theme.card, borderColor: theme.errBorder }]}
                                    >
                                      <Text style={{ color: theme.err, fontSize: 11, fontWeight: '700' }}>重试</Text>
                                    </Pressable>
                                    <Pressable
                                      disabled={!online || busy}
                                      onPress={() => onRemoveSplitChild(ch.id)}
                                      hitSlop={6}
                                    >
                                      <Ionicons name="close" size={14} color={theme.text3} />
                                    </Pressable>
                                  </View>
                                ) : null}
                              </View>
                            );
                          })}
                        </View>
                      </View>
                    </GlassSurface>
                  );
                })()}

                {hasAttachmentsOrMedia && (
                  <GlassSurface theme={theme} radius={RADIUS.lg}>
                    <View style={styles.cardInner}>
                      <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                        <Ionicons name="attach-outline" size={15} color={theme.accent} />
                        <Text style={[styles.secLbl, { color: theme.text3 }]}>
                          附件与图片（{(task.attachments?.length || 0) + shelfSourceMedia.length}）
                        </Text>
                      </View>
                      <View style={{ gap: 8 }}>
                        {(task.attachments || []).map((att, idx) => {
                          const attPath = att.storedPath || att.path || '';
                          const attSize = att.sizeBytes ?? att.size;
                          const ext = extractExt(attPath || att.name);
                          const isImg = isImageExt(ext) || Boolean(att.mimeType?.startsWith('image/'));
                          const isHtml = isHtmlExt(ext);
                          if (isImg && attPath) {
                            return (
                              <InlinePreviewImage
                                key={att.id || `att_${idx}`}
                                theme={theme}
                                target={attPath}
                                alt={att.name}
                                taskId={task.id}
                                compact
                              />
                            );
                          }
                          if (!attPath) return null;
                          return (
                            <Pressable
                              key={att.id || `att_${idx}`}
                              onPress={() => openFilePreview(attPath, { title: att.name, taskId: task.id })}
                              style={[
                                styles.fileRow,
                                {
                                  backgroundColor: isHtml ? theme.okSoft : theme.sub,
                                  borderColor: theme.border,
                                },
                              ]}
                            >
                              <Ionicons
                                name={isHtml ? 'globe-outline' : 'document-text-outline'}
                                size={16}
                                color={isHtml ? theme.ok : theme.accent}
                              />
                              <View style={{ flex: 1 }}>
                                <Text style={{ color: theme.text1, fontSize: 13, fontWeight: '600' }} numberOfLines={1}>
                                  {att.name}
                                </Text>
                                {attSize ? (
                                  <Text style={{ color: theme.text3, fontSize: 11 }}>{formatFileSize(attSize)}</Text>
                                ) : null}
                              </View>
                              <Text style={{ color: isHtml ? theme.ok : theme.accent, fontSize: 12, fontWeight: '600' }}>
                                {isHtml ? '网页预览' : '预览'}
                              </Text>
                            </Pressable>
                          );
                        })}
                        {shelfSourceMedia.map((sm, idx) => {
                          const ext = extractExt(sm.localPath || sm.name || '');
                          const isImg =
                            sm.kind === 'image' ||
                            isImageExt(ext) ||
                            Boolean(sm.mimeType?.startsWith('image/'));
                          if (isImg) {
                            const target = sm.previewUrl || sm.localPath || `source-media:${sm.id}`;
                            return (
                              <InlinePreviewImage
                                key={sm.id || `sm_${idx}`}
                                theme={theme}
                                target={target}
                                alt={sm.name || '来源图片'}
                                taskId={task.id}
                                compact
                              />
                            );
                          }
                          const target = sm.localPath || '';
                          if (!target) return null;
                          const isHtml = isHtmlExt(ext);
                          return (
                            <Pressable
                              key={sm.id || `sm_${idx}`}
                              onPress={() => openFilePreview(target, { title: sm.name || '来源文件', taskId: task.id })}
                              style={[styles.fileRow, { backgroundColor: theme.sub, borderColor: theme.border }]}
                            >
                              <Ionicons
                                name={isHtml ? 'globe-outline' : 'document-text-outline'}
                                size={16}
                                color={isHtml ? theme.ok : theme.accent}
                              />
                              <Text style={{ color: theme.text1, fontSize: 13, fontWeight: '600', flex: 1 }} numberOfLines={1}>
                                {sm.name || target}
                              </Text>
                              <Text style={{ color: isHtml ? theme.ok : theme.accent, fontSize: 12, fontWeight: '600' }}>
                                {isHtml ? '网页预览' : '预览'}
                              </Text>
                            </Pressable>
                          );
                        })}
                      </View>
                    </View>
                  </GlassSurface>
                )}

                {task.files && task.files.length > 0 && (
                  <GlassSurface theme={theme} radius={RADIUS.lg}>
                    <View style={styles.cardInner}>
                      <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                        <Ionicons name="code-slash-outline" size={15} color={theme.accent} />
                        <Text style={[styles.secLbl, { color: theme.text3 }]}>
                          涉及文件（{task.files.length} · 点击预览）
                        </Text>
                      </View>
                      <View style={{ gap: 6 }}>
                        {task.files.slice(0, 24).map((f, idx) => {
                          const isHtml = isHtmlExt(extractExt(f.path));
                          return (
                            <Pressable
                              key={`${f.path}_${idx}`}
                              onPress={() => openFilePreview(f.path, { taskId: task.id })}
                              style={[styles.fileRow, { backgroundColor: theme.sub, borderColor: theme.border }]}
                            >
                              <Ionicons
                                name={isHtml ? 'globe-outline' : 'document-text-outline'}
                                size={14}
                                color={isHtml ? theme.ok : theme.accent}
                              />
                              <Text style={{ color: theme.text1, fontSize: 12.5, flex: 1 }} numberOfLines={1}>
                                {f.path}
                              </Text>
                              {(f.added || f.deleted) ? (
                                <Text style={{ fontSize: 11, fontWeight: '600', color: theme.text3 }}>
                                  {f.added ? `+${f.added}` : ''}
                                  {f.added && f.deleted ? ' / ' : ''}
                                  {f.deleted ? `-${f.deleted}` : ''}
                                </Text>
                              ) : null}
                            </Pressable>
                          );
                        })}
                      </View>
                    </View>
                  </GlassSurface>
                )}
              </>
            )}

            {/* TAB 2: 交付摘要 / 验证结果 / 注意事项 / 异常（通栏阅读画布） */}
            {activeTab === 'summary' && (
              <>
                {(task.summary || task.verifyResult || task.caveats || task.latestProgress) && (
                  <View style={styles.readingCanvas}>
                    <View style={[styles.canvasSecHead, { borderBottomColor: theme.border }]}>
                      <Ionicons name="sparkles-outline" size={14} color={theme.accent} />
                      <Text style={[styles.secLbl, { color: theme.text3 }]}>
                        {task.summary ? '交付摘要' : '最新进展'}
                      </Text>
                    </View>
                    {task.summary ? (
                      <MarkdownView theme={theme} content={task.summary} taskId={task.id} />
                    ) : task.latestProgress ? (
                      <MarkdownView theme={theme} content={task.latestProgress} taskId={task.id} />
                    ) : null}
                    {task.verifyResult ? (
                      <View style={[styles.subSec, { borderTopColor: theme.border }]}>
                        <Text style={[styles.subSecLbl, { color: theme.ok }]}>验证结果</Text>
                        <MarkdownView theme={theme} content={task.verifyResult} compact taskId={task.id} />
                      </View>
                    ) : null}
                    {task.caveats ? (
                      <View style={[styles.subSec, { borderTopColor: theme.border }]}>
                        <Text style={[styles.subSecLbl, { color: theme.warn }]}>注意事项</Text>
                        <MarkdownView theme={theme} content={task.caveats} compact taskId={task.id} />
                      </View>
                    ) : null}
                  </View>
                )}

                {task.lastError ? (
                  <GlassSurface theme={theme} radius={RADIUS.lg} style={{ borderColor: theme.errBorder }}>
                    <View style={styles.cardInner}>
                      <Text style={[styles.subSecLbl, { color: theme.err }]}>最近异常</Text>
                      <MarkdownView theme={theme} content={task.lastError} compact taskId={task.id} />
                    </View>
                  </GlassSurface>
                ) : null}
              </>
            )}

            {/* TAB 3: 备注与进展历史（通栏阅读画布） */}
            {activeTab === 'comments' && (
              <View style={styles.readingCanvas}>
                <View style={[styles.canvasSecHead, { borderBottomColor: theme.border }]}>
                  <Ionicons name="chatbubbles-outline" size={14} color={theme.accent} />
                  <Text style={[styles.secLbl, { color: theme.text3 }]}>
                    备注与进展记录（{commentsCount}）
                  </Text>
                </View>
                <View style={{ gap: 12 }}>
                  {(task.comments || []).slice(-25).map((cm, idx) => (
                    <View
                      key={cm.id || idx}
                      style={[
                        styles.commentItem,
                        idx > 0 && { borderTopColor: theme.border, borderTopWidth: StyleSheet.hairlineWidth, paddingTop: 12 },
                      ]}
                    >
                      <View style={{ flexDirection: 'row', justifyContent: 'space-between', marginBottom: 4 }}>
                        <Text style={{ color: theme.text2, fontSize: 12, fontWeight: '700' }}>
                          {cm.author || '记录'}
                        </Text>
                        {cm.createdAt ? (
                          <Text style={{ color: theme.text3, fontSize: 11 }}>{cm.createdAt}</Text>
                        ) : null}
                      </View>
                      <MarkdownView theme={theme} content={cm.content} compact taskId={task.id} />
                    </View>
                  ))}
                </View>
              </View>
            )}

            {/* TAB 4: 智能体工作台（全宽通栏） */}
            {activeTab === 'agent' && (
              <View style={styles.readingCanvas}>
                <View style={[styles.canvasSecHead, { borderBottomColor: theme.border }]}>
                  <Ionicons name="pulse-outline" size={15} color={theme.accent} />
                  <Text style={[styles.secLbl, { color: theme.text3 }]}>智能体工作台</Text>
                </View>
                <AgentWorkbenchCard
                  theme={theme}
                  steps={task.steps || []}
                  screenText={screenText || task.liveScreen || ''}
                  loadingScreen={loadingScreen}
                  isRunning={isRunning}
                  lastScreenUpdatedAt={lastScreenUpdatedAt}
                  taskId={task.id}
                  onRequestTerminal={onLoadScreen}
                />
              </View>
            )}
          </Animated.View>
        </ScrollView>

        {/* Draggable & Edge-Snapping Floating Liquid Glass Tab Rail */}
        {railTucked ? (
          <Pressable
            onPress={() => {
              Haptics.selectionAsync().catch(() => {});
              setRailTucked(false);
            }}
            style={[
              styles.railTuckedWrap,
              railSide === 'left' ? { left: 2 } : { right: 2 },
              { top: Math.max(24, Math.min(stageSizeRef.current.h - 68, railPosRef.current.y + 40)), opacity: 0.82 },
            ]}
            hitSlop={8}
          >
            <GlassSurface theme={theme} strong radius={RADIUS.pill}>
              <View style={styles.railTuckedBtn}>
                <Ionicons
                  name={railSide === 'left' ? 'chevron-forward' : 'chevron-back'}
                  size={15}
                  color={theme.accent}
                />
              </View>
            </GlassSurface>
          </Pressable>
        ) : (
          <Animated.View
            {...railPan.panHandlers}
            style={[
              styles.railWrap,
              {
                transform: [
                  { translateX: railAnim.x },
                  { translateY: railAnim.y },
                ],
              },
            ]}
          >
            <GlassSurface
              theme={theme}
              radius={20}
              style={{
                backgroundColor: theme.railBg,
              }}
            >
              <View style={styles.railInner}>
                {/* Subtle drag grip pill at top */}
                <View style={[styles.railDragPill, { backgroundColor: theme.glassHighlight }]} />

                <View style={{ position: 'relative' }}>
                  {/* Sliding Spring Indicator Pill */}
                  <Animated.View
                    pointerEvents="none"
                    style={[
                      styles.railIndicator,
                      {
                        backgroundColor: theme.accentSoft,
                        borderColor: theme.accentBorder,
                        transform: [{ translateY: indicatorY }],
                      },
                    ]}
                  />
                  {tabs.map(t => {
                    const active = t.key === activeTab;
                    return (
                      <Pressable
                        key={t.key}
                        onPress={() => switchTab(t.key)}
                        style={styles.railItem}
                      >
                        <Ionicons
                          name={t.icon}
                          size={16}
                          color={active ? theme.accent : theme.text3}
                        />
                        <Text
                          style={{
                            color: active ? theme.accent : theme.text3,
                            fontSize: 10,
                            fontWeight: active ? '700' : '500',
                            marginTop: 2,
                          }}
                        >
                          {t.label}
                        </Text>
                      </Pressable>
                    );
                  })}
                </View>

                <Pressable
                  onPress={() => {
                    Haptics.selectionAsync().catch(() => {});
                    setRailTucked(true);
                  }}
                  style={[styles.railTuckRow, { borderTopColor: theme.border }]}
                  hitSlop={6}
                >
                  <Ionicons
                    name={railSide === 'left' ? 'chevron-back' : 'chevron-forward'}
                    size={13}
                    color={theme.text3}
                  />
                </Pressable>
              </View>
            </GlassSurface>
          </Animated.View>
        )}
      </View>

      {/* Floating Liquid Glass Composer */}
      <View style={styles.composerWrap}>
        <GlassSurface theme={theme} strong radius={RADIUS.xl}>
          <View style={styles.composer}>
            {image && (
              <View style={styles.imgPreviewRow}>
                <Image source={{ uri: image.uri }} style={styles.imgThumb} />
                <Text style={{ color: theme.text2, fontSize: 12.5, flex: 1 }} numberOfLines={1}>
                  {image.name} ({Math.max(1, Math.round((image.dataBase64.length * 3) / 4 / 1024))} KB)
                </Text>
                <Pressable onPress={() => setImage(null)} hitSlop={8}>
                  <Ionicons name="close-circle" size={18} color={theme.err} />
                </Pressable>
              </View>
            )}
            {isRunning && (
              <View style={styles.modeRow}>
                <Pressable
                  style={[
                    styles.modeChip,
                    { backgroundColor: sendMode === 'queue' ? theme.accentSoft : theme.sub },
                  ]}
                  onPress={() => setSendMode('queue')}
                >
                  <Text style={{ color: sendMode === 'queue' ? theme.accent : theme.text3, fontSize: 12, fontWeight: '600' }}>
                    排队等待本轮结束
                  </Text>
                </Pressable>
                <Pressable
                  style={[
                    styles.modeChip,
                    { backgroundColor: sendMode === 'steer' ? theme.warnSoft : theme.sub },
                  ]}
                  onPress={() => setSendMode('steer')}
                >
                  <Text style={{ color: sendMode === 'steer' ? theme.warn : theme.text3, fontSize: 12, fontWeight: '600' }}>
                    立即插话打断
                  </Text>
                </Pressable>
              </View>
            )}
            <View style={styles.inputRow}>
              <Pressable
                style={[styles.iconBtn, { backgroundColor: theme.sub, borderColor: theme.border }]}
                disabled={!online || busy}
                onPress={handlePickImage}
              >
                <Ionicons name="image-outline" size={18} color={theme.text2} />
              </Pressable>
              <TextInput
                style={[styles.input, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
                value={input}
                onChangeText={setInput}
                placeholder={isRunning ? '给执行中的智能体发指令…' : '补充要求或继续追问…'}
                placeholderTextColor={theme.text3}
                editable={online && !busy}
                multiline
              />
              <Pressable
                disabled={(!input.trim() && !image) || !online || busy}
                onPress={handleSend}
                style={[
                  styles.sendBtn,
                  { opacity: (input.trim() || image) && online && !busy ? 1 : 0.4 },
                ]}
              >
                <LinearGradient
                  colors={[theme.accent, theme.accent2]}
                  start={{ x: 0, y: 0 }}
                  end={{ x: 1, y: 1 }}
                  style={[StyleSheet.absoluteFill, { borderRadius: 19 }]}
                />
                <Ionicons name="arrow-up" size={19} color={theme.accentFg} />
              </Pressable>
            </View>
          </View>
        </GlassSurface>
      </View>
    </KeyboardAvoidingView>
  );
}

const styles = StyleSheet.create({
  root: { flex: 1 },
  nav: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    paddingHorizontal: 12,
    paddingTop: 8,
    paddingBottom: 8,
    gap: 8,
  },
  backPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 2,
    paddingHorizontal: 10,
    paddingVertical: 6.5,
  },
  navTitle: { flex: 1, fontSize: 15, fontWeight: '700', letterSpacing: -0.2, textAlign: 'center', marginHorizontal: 6 },
  navStatusPill: {
    paddingHorizontal: 9,
    paddingVertical: 4,
    borderRadius: RADIUS.pill,
  },
  pinnedActionsWrap: {
    paddingHorizontal: 12,
    paddingBottom: 9,
    borderBottomWidth: StyleSheet.hairlineWidth,
    gap: 8,
  },
  stage: {
    flex: 1,
    position: 'relative',
  },
  body: { paddingHorizontal: 10, paddingTop: 8, paddingBottom: 36, gap: 12 },
  readingCanvas: { paddingHorizontal: 6, paddingTop: 2, gap: 10 },
  canvasBodyDivider: {
    marginTop: 4,
    paddingTop: 10,
    borderTopWidth: StyleSheet.hairlineWidth,
  },
  canvasSecHead: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingBottom: 7,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  cardInner: { paddingHorizontal: 12, paddingVertical: 12, gap: 9 },
  title: { fontSize: 17, fontWeight: '700', lineHeight: 23, letterSpacing: -0.25 },
  metaRow: { flexDirection: 'row', gap: 6, flexWrap: 'wrap' },
  chip: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 9,
    paddingVertical: 4,
    borderRadius: RADIUS.pill,
  },
  actions: { flexDirection: 'row', flexWrap: 'nowrap', gap: 7 },
  reworkBox: { flexDirection: 'row', gap: 8, alignItems: 'center' },
  reworkInput: {
    flex: 1,
    borderWidth: 1,
    borderRadius: RADIUS.md,
    paddingHorizontal: 12,
    height: 36,
    fontSize: 13,
  },
  secLbl: { fontSize: 12.5, fontWeight: '700', letterSpacing: 0.2 },
  subSec: {
    marginTop: 6,
    paddingTop: 10,
    borderTopWidth: StyleSheet.hairlineWidth,
    gap: 6,
  },
  subSecLbl: { fontSize: 12, fontWeight: '700' },
  fileRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingHorizontal: 11,
    paddingVertical: 9,
    borderRadius: RADIUS.sm,
    borderWidth: StyleSheet.hairlineWidth,
  },
  splitReviewedBar: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 10,
    paddingVertical: 7,
    borderRadius: RADIUS.sm,
    borderWidth: StyleSheet.hairlineWidth,
    marginTop: 4,
  },
  splitHeadRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 8,
  },
  splitMiniBtn: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 8,
    paddingVertical: 4,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  splitChildCard: {
    padding: 10,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    gap: 6,
  },
  splitChildTop: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
  },
  splitRolePill: {
    paddingHorizontal: 7,
    paddingVertical: 2.5,
    borderRadius: RADIUS.pill,
  },
  splitChildMeta: {
    flexDirection: 'row',
    flexWrap: 'wrap',
    alignItems: 'center',
    gap: 10,
  },
  splitErrRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 8,
    paddingVertical: 6,
    borderRadius: RADIUS.sm,
    borderWidth: StyleSheet.hairlineWidth,
  },
  cpQuickOpt: {
    paddingHorizontal: 11,
    paddingVertical: 7,
    borderRadius: RADIUS.md,
    borderWidth: 1,
  },
  commentItem: { gap: 2 },
  railWrap: {
    position: 'absolute',
    left: 0,
    top: 0,
    zIndex: 15,
  },
  railInner: {
    width: RAIL_W,
    paddingTop: 5,
    paddingBottom: 4,
    paddingHorizontal: 3,
    alignItems: 'center',
  },
  railDragPill: {
    width: 16,
    height: 3,
    borderRadius: 2,
    marginBottom: 4,
    opacity: 0.7,
  },
  railIndicator: {
    position: 'absolute',
    left: 0,
    right: 0,
    height: RAIL_ITEM_H - 6,
    top: 3,
    borderRadius: 13,
    borderWidth: StyleSheet.hairlineWidth,
  },
  railItem: {
    width: 32,
    height: RAIL_ITEM_H,
    alignItems: 'center',
    justifyContent: 'center',
  },
  railTuckRow: {
    width: '100%',
    alignItems: 'center',
    paddingTop: 5,
    marginTop: 3,
    borderTopWidth: StyleSheet.hairlineWidth,
  },
  railTuckedWrap: {
    position: 'absolute',
    zIndex: 15,
  },
  railTuckedBtn: {
    width: 22,
    height: 46,
    alignItems: 'center',
    justifyContent: 'center',
  },
  composerWrap: {
    paddingHorizontal: 14,
    paddingBottom: Platform.OS === 'ios' ? 8 : 12,
    paddingTop: 4,
  },
  composer: { padding: 11, gap: 9 },
  imgPreviewRow: { flexDirection: 'row', alignItems: 'center', gap: 10 },
  imgThumb: { width: 38, height: 38, borderRadius: 9 },
  modeRow: { flexDirection: 'row', gap: 8 },
  modeChip: { paddingHorizontal: 11, paddingVertical: 5, borderRadius: RADIUS.pill },
  inputRow: { flexDirection: 'row', alignItems: 'flex-end', gap: 8 },
  iconBtn: {
    width: 38,
    height: 38,
    borderRadius: 19,
    borderWidth: 1,
    alignItems: 'center',
    justifyContent: 'center',
  },
  input: {
    flex: 1,
    borderWidth: 1,
    borderRadius: 18,
    paddingHorizontal: 14,
    paddingVertical: 9,
    maxHeight: 100,
    fontSize: 14,
  },
  sendBtn: {
    width: 38,
    height: 38,
    borderRadius: 19,
    alignItems: 'center',
    justifyContent: 'center',
    overflow: 'hidden',
  },
});
