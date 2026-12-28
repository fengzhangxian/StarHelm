import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  ActivityIndicator,
  Alert,
  Animated,
  BackHandler,
  Easing,
  Image,
  Keyboard,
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
import { LinearGradient } from 'expo-linear-gradient';
import * as Haptics from 'expo-haptics';
import { Ionicons } from '@expo/vector-icons';
import { GlassButton, GlassSurface } from '../components/LiquidGlass';
import { InlineMarkdownText, InlinePreviewImage, MarkdownView } from '../components/MarkdownView';
import { AgentWorkbenchCard } from '../components/AgentOutputView';
import {
  TaskAttributeSheet,
  formatSourceStatus,
  priorityLabel,
  type AttributeSheetMode,
} from '../components/TaskAttributeSheet';
import { DingTalkReplySheet } from '../components/DingTalkReplySheet';
import { BottomSheet } from '../components/BottomSheet';
import { usePreviewActions } from '../context/PreviewContext';
import { formatDueBadge } from '../utils/agentSteps';
import { formatTaskDateChip } from '../utils/taskBuckets';
import { priorityToneKey } from '../utils/taskAttributes';
import { normalizeSplitRoleOptions, splitRoleMeta } from '../utils/splitHelpers';
import { isBareImageUrl, isHtmlExt, isImageExt, extractExt, formatFileSize } from '../utils/fileRef';
import { pickCompressedScreenshot, type PickedImageAttachment } from '../utils/media';
import { RADIUS, type ThemePalette } from '../theme';
import { resolvePeerHostName } from '../utils/dispatchHelpers';
import type {
  DingTalkDirectory,
  DingTalkGroupOption,
  DingTalkPersonOption,
  DingTalkReplyContext,
  DingTalkReplyRequest,
  DingTalkReplyResult,
  DingTalkVoiceProfile,
  LinkedContextItem,
  MobileHandoffTaskResult,
  MobileSpacePeer,
  MobileTaskDetail,
  PolishReplyRequest,
  PolishReplyResult,
  SplitRoleConfig,
  TaskCommentItem,
  TaskEditPatch,
  TaskRemoteMeta,
} from '../types';

type DetailTabKey = 'overview' | 'summary' | 'comments' | 'agent';

interface DetailTabDef {
  key: DetailTabKey;
  label: string;
  icon: keyof typeof Ionicons.glyphMap;
}

interface TaskDetailScreenProps {
  theme: ThemePalette;
  task: MobileTaskDetail;
  loadingDetail?: boolean;
  online: boolean;
  offlineMailboxMode?: boolean;
  canOfflineMutate?: boolean;
  screenText: string;
  loadingScreen: boolean;
  lastScreenUpdatedAt?: number;
  remoteScreenOffline?: boolean;
  remoteScreenError?: string;
  busy: boolean;
  handoffAvailable?: boolean;
  spacePeers?: MobileSpacePeer[];
  memberAliases?: Record<string, string> | null;
  onHandoffTask?: () => Promise<MobileHandoffTaskResult | null | void>;
  onOpenChat?: () => void;
  onBack: () => void;
  onLoadScreen: () => void;
  onOpenDispatch: () => void;
  onOpenSplit: () => void;
  aiSplitEnabled?: boolean;
  splitRoles?: SplitRoleConfig[];
  onRefreshSplitChildren: () => void;
  onSyncSplitChildren?: () => void;
  onRetrySplitChild: (childId: string) => void;
  onRemoveSplitChild: (childId: string) => void;
  onJumpToTask: (taskId: string) => void;
  refreshingSplit?: boolean;
  syncingSplit?: boolean;
  onOpenCheckpoint: () => void;
  onQuickReplyCheckpointOption?: (opt: string) => void;
  onReviewAccept: () => void;
  onReviewRework: (reason: string) => void | Promise<boolean | void>;
  onCancelTurn: () => void;
  onAbortTask: () => void;
  onWithdrawQueued: () => void;
  onCloseTask: () => void;
  onSendMessage: (text: string, mode: 'steer' | 'queue', image: PickedImageAttachment | null) => Promise<boolean | void>;
  taskMeta?: TaskRemoteMeta | null;
  loadingMeta?: boolean;
  currentUserId?: string;
  currentUserName?: string;
  dwsReady?: boolean;
  onFetchTaskMeta?: (taskId: string, force?: boolean) => Promise<TaskRemoteMeta | null>;
  onEditTask?: (patch: TaskEditPatch) => Promise<void>;
  onPostponeTask?: () => Promise<void>;
  onTogglePin?: () => Promise<void>;
  onToggleStar?: () => Promise<void>;
  onToggleShelve?: () => Promise<void>;
  onReopenTask?: () => Promise<void>;
  onArchiveTask?: () => Promise<void>;
  onAddComment?: (
    content: string,
    replyTo?: { id?: string; author?: string; snippet?: string },
  ) => Promise<void>;
  onEditComment?: (commentId: string, content: string) => Promise<void>;
  onDeleteComment?: (commentId: string) => Promise<void>;
  onLoadDingTalkContext?: (taskId: string) => Promise<DingTalkReplyContext | null>;
  onLoadDingTalkDirectory?: (refresh: boolean) => Promise<DingTalkDirectory | null>;
  onSearchDingTalkGroups?: (query: string) => Promise<DingTalkGroupOption[]>;
  onLoadDingTalkGroupMembers?: (groupId: string, groupName: string) => Promise<DingTalkPersonOption[]>;
  onPolishDingTalkReply?: (req: PolishReplyRequest) => Promise<PolishReplyResult>;
  onLoadDingTalkVoiceProfile?: () => Promise<DingTalkVoiceProfile | null>;
  onLearnDingTalkVoice?: () => Promise<DingTalkVoiceProfile>;
  onSendDingTalkReply?: (req: DingTalkReplyRequest) => Promise<DingTalkReplyResult>;
  onDingTalkSent?: (res: DingTalkReplyResult) => void;
  onSearchLinkableContexts?: (query: string, kind: string) => Promise<LinkedContextItem[]>;
  onLinkContext?: (ctx: Partial<LinkedContextItem>) => Promise<void>;
  onGetLinkedContextDetail?: (contextId: string) => Promise<{
    context?: LinkedContextItem;
    mediaPreviews?: Array<{ id: string; name: string; kind: string; mimeType?: string; localPath?: string; dataUrl?: string; error?: string }>;
  } | null>;
  onResolveLinkedContext?: (contextId: string, action: 'confirm' | 'dismiss' | 'unlink') => Promise<void>;
  onFeedLinkedContext?: (contextId?: string) => Promise<void>;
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
  archived: '已归档',
};

export interface ActionBarScrollDecisionInput {
  isCollapsed: boolean;
  isUserDragging: boolean;
  inAnimCooldown: boolean;
  reworkOpen: boolean;
  keyboardOpen: boolean;
  isUserMomentum?: boolean;
  y: number;
  lastY: number;
  dragAnchorY: number;
  contentHeight: number;
  viewportHeight: number;
}

export interface ActionBarScrollDecision {
  nextCollapsed: boolean;
  nextDragAnchorY: number;
}

/**
 * Pure scroll-hysteresis controller for the pinned task action bar.
 * Prevents layout-height oscillation (maxHeight 54 -> 0 shrinking ScrollView offset),
 * live terminal spinner/checklist reflow jitter, programmatic scrollToEnd flicker,
 * short-content ping-pong, and stuck-hidden bar after momentum flings to top.
 */
export function decidePinnedActionBarCollapse(input: ActionBarScrollDecisionInput): ActionBarScrollDecision {
  const {
    isCollapsed,
    isUserDragging,
    isUserMomentum = false,
    inAnimCooldown,
    reworkOpen,
    keyboardOpen,
    y,
    lastY,
    contentHeight,
    viewportHeight,
  } = input;

  if (reworkOpen) {
    return { nextCollapsed: false, nextDragAnchorY: y };
  }
  if (keyboardOpen) {
    return { nextCollapsed: true, nextDragAnchorY: y };
  }
  // Ignore scroll events emitted while the bar's own height animation is resizing the ScrollView viewport.
  if (inAnimCooldown) {
    return { nextCollapsed: isCollapsed, nextDragAnchorY: y };
  }

  // Always recover the pinned action bar when scroll reaches the top (including momentum flings
  // after the user lifts their finger) or when content shrinks to fit within the viewport.
  if (y <= 12) {
    return { nextCollapsed: false, nextDragAnchorY: y };
  }
  const overflow = contentHeight > 0 && viewportHeight > 0 ? contentHeight - viewportHeight : 0;
  if (isCollapsed && contentHeight > 0 && viewportHeight > 0 && overflow <= 20) {
    return { nextCollapsed: false, nextDragAnchorY: y };
  }

  let anchorY = input.dragAnchorY;
  // Reset directional anchor whenever travel direction reverses so we measure continuous travel.
  const movingDown = y > lastY;
  const movingUp = y < lastY;
  if ((movingDown && lastY < anchorY) || (movingUp && lastY > anchorY)) {
    anchorY = lastY;
  }

  // When not actively dragging, never collapse (prevents live terminal reflow / scrollToEnd jitter),
  // but still allow an upward momentum fling to reveal a hidden bar smoothly.
  if (!isUserDragging) {
    if (isUserMomentum && isCollapsed && anchorY - y >= 40) {
      return { nextCollapsed: false, nextDragAnchorY: y };
    }
    return { nextCollapsed: isCollapsed, nextDragAnchorY: isUserMomentum ? anchorY : y };
  }

  if (!isCollapsed) {
    // Require meaningful downward drag (>= 40px) AND enough scrollable headroom (>= 140px)
    // so collapsing the ~63px action bar cannot clamp y back to <= 12 and ping-pong.
    if (y > 48 && y - anchorY >= 40 && overflow >= 140) {
      return { nextCollapsed: true, nextDragAnchorY: y };
    }
    return { nextCollapsed: false, nextDragAnchorY: anchorY };
  }

  if (anchorY - y >= 40) {
    return { nextCollapsed: false, nextDragAnchorY: y };
  }
  return { nextCollapsed: true, nextDragAnchorY: anchorY };
}

export function openSafeExternalUrl(raw?: string): boolean {
  const url = typeof raw === 'string' ? raw.trim() : '';
  if (!/^https?:\/\//i.test(url)) return false;
  void Linking.openURL(url).catch(() => {});
  return true;
}

export function TaskDetailScreen({
  theme,
  task,
  loadingDetail = false,
  online,
  offlineMailboxMode = false,
  canOfflineMutate = false,
  screenText,
  loadingScreen,
  lastScreenUpdatedAt,
  remoteScreenOffline = false,
  remoteScreenError,
  busy,
  handoffAvailable = false,
  spacePeers = [],
  memberAliases = null,
  onHandoffTask,
  onOpenChat,
  onBack,
  onLoadScreen,
  onOpenDispatch,
  onOpenSplit,
  aiSplitEnabled = false,
  splitRoles,
  onRefreshSplitChildren,
  onSyncSplitChildren,
  onRetrySplitChild,
  onRemoveSplitChild,
  onJumpToTask,
  refreshingSplit = false,
  syncingSplit = false,
  onOpenCheckpoint,
  onQuickReplyCheckpointOption,
  onReviewAccept,
  onReviewRework,
  onCancelTurn,
  onAbortTask,
  onWithdrawQueued,
  onCloseTask,
  onSendMessage,
  taskMeta = null,
  loadingMeta = false,
  currentUserId,
  currentUserName,
  dwsReady = false,
  onFetchTaskMeta,
  onEditTask,
  onPostponeTask,
  onTogglePin,
  onToggleStar,
  onToggleShelve,
  onReopenTask,
  onArchiveTask,
  onAddComment,
  onEditComment,
  onDeleteComment,
  onLoadDingTalkContext,
  onLoadDingTalkDirectory,
  onSearchDingTalkGroups,
  onLoadDingTalkGroupMembers,
  onPolishDingTalkReply,
  onLoadDingTalkVoiceProfile,
  onLearnDingTalkVoice,
  onSendDingTalkReply,
  onDingTalkSent,
  onSearchLinkableContexts,
  onLinkContext,
  onGetLinkedContextDetail,
  onResolveLinkedContext,
  onFeedLinkedContext,
}: TaskDetailScreenProps) {
  const canMutate = online || Boolean(offlineMailboxMode) || Boolean(canOfflineMutate);
  const [input, setInput] = useState('');
  const [sendMode, setSendMode] = useState<'queue' | 'steer'>('queue');
  const [image, setImage] = useState<PickedImageAttachment | null>(null);
  const [reworkOpen, setReworkOpen] = useState(false);
  const [reworkReason, setReworkReason] = useState('');
  const [reworkSubmitting, setReworkSubmitting] = useState(false);
  const [handingOff, setHandingOff] = useState(false);
  const [handoffBanner, setHandoffBanner] = useState<{ hostName: string; worktreePath?: string } | null>(null);
  const [linkPickerOpen, setLinkPickerOpen] = useState(false);
  const [linkQuery, setLinkQuery] = useState('');
  const [linkSearching, setLinkSearching] = useState(false);
  const [linkCandidates, setLinkCandidates] = useState<LinkedContextItem[]>([]);
  const [linkBusyId, setLinkBusyId] = useState('');
  const [lcInspectItem, setLcInspectItem] = useState<LinkedContextItem | null>(null);
  const [lcInspectLoading, setLcInspectLoading] = useState(false);
  const [lcInspectError, setLcInspectError] = useState('');
  const [lcInspectMedia, setLcInspectMedia] = useState<
    Array<{ id: string; name: string; kind: string; mimeType?: string; localPath?: string; dataUrl?: string; error?: string }>
  >([]);
  const lcInspectSeqRef = useRef(0);

  const cleanLcDisplayText = useCallback((raw?: string) => {
    return String(raw || '')
      .replace(/\r\n/g, '\n')
      .replace(/注意\s*[:：]\s*如需下载[^\n]*/gi, '')
      .replace(/\[([^\]]{0,32})\]\((?:mediaId|fileId)=[^)\s\n]*\)?/gi, (_, lbl: string) => {
        const l = String(lbl || '').trim();
        if (l.includes('图')) return '[图片]';
        if (l.includes('文件')) return '[文件]';
        if (l.includes('视频')) return '[视频]';
        if (l.includes('语音')) return '[语音]';
        return l ? `[${l}]` : '[附件]';
      })
      .replace(/\b(?:mediaId|fileId)\s*[:=]\s*\S+/gi, '')
      .replace(/[ \t]{2,}/g, ' ')
      .replace(/\n{3,}/g, '\n\n')
      .trim();
  }, []);

  const openLinkedContextInspect = useCallback(
    (lc: LinkedContextItem) => {
      const seq = ++lcInspectSeqRef.current;
      setLcInspectItem(lc);
      setLcInspectMedia([]);
      setLcInspectError('');
      if (!online || !onGetLinkedContextDetail) {
        setLcInspectLoading(false);
        return;
      }
      setLcInspectLoading(true);
      void onGetLinkedContextDetail(lc.id)
        .then(res => {
          if (!mountedRef.current || lcInspectSeqRef.current !== seq) return;
          if (res?.context) setLcInspectItem(prev => (prev && prev.id === lc.id ? { ...prev, ...res.context } : res.context!));
          setLcInspectMedia(Array.isArray(res?.mediaPreviews) ? res.mediaPreviews : []);
        })
        .catch(err => {
          if (!mountedRef.current || lcInspectSeqRef.current !== seq) return;
          setLcInspectError(err instanceof Error ? err.message : String(err || '拉取失败'));
        })
        .finally(() => {
          if (mountedRef.current && lcInspectSeqRef.current === seq) setLcInspectLoading(false);
        });
    },
    [online, onGetLinkedContextDetail],
  );
  const mountedRef = useRef(true);
  const lastTaskIdRef = useRef(task.id);
  const sendingRef = useRef(false);
  const handoffRef = useRef(false);
  const reworkSubmitRef = useRef(false);
  const commentSubmitRef = useRef(false);
  const commentEditRef = useRef(false);

  const handleHandoffPress = useCallback(async () => {
    const lock = typeof handoffRef !== 'undefined' ? handoffRef : null;
    if (!onHandoffTask || lock?.current || handingOff || busy) return;
    if (lock) lock.current = true;
    const startedTaskId = task.id;
    Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Medium).catch(() => {});
    setHandingOff(true);
    try {
      const res = await onHandoffTask();
      if (lastTaskIdRef.current !== startedTaskId) return;
      if (res && res.ok !== false) {
        const resolvedHandoffName =
          resolvePeerHostName(res.ownerHostId, spacePeers, res.ownerHostName, memberAliases) ||
          res.ownerHostName ||
          '在线电脑';
        setHandoffBanner({
          hostName: resolvedHandoffName,
          worktreePath: res.worktreePath,
        });
      }
    } catch (err) {
      if (lastTaskIdRef.current !== startedTaskId) return;
      if (typeof Alert !== 'undefined') {
        Alert.alert('接管失败', err instanceof Error ? err.message : String(err));
      }
    } finally {
      if (lastTaskIdRef.current !== startedTaskId) return;
      if (lock) lock.current = false;
      setHandingOff(false);
    }
  }, [task.id, onHandoffTask, handingOff, busy, spacePeers, memberAliases]);

  // Attribute editor / More sheet & DingTalk reply sheet
  const [attrSheetMode, setAttrSheetMode] = useState<AttributeSheetMode | null>(null);
  const [savingAttr, setSavingAttr] = useState(false);
  const [dtReplyOpen, setDtReplyOpen] = useState(false);

  // Comment composer & inline edit state
  const [commentInput, setCommentInput] = useState('');
  const [commentSubmitting, setCommentSubmitting] = useState(false);
  const [replyTarget, setReplyTarget] = useState<{ id?: string; author: string; snippet: string } | null>(null);
  const [editingCommentId, setEditingCommentId] = useState<string | null>(null);
  const [editingCommentText, setEditingCommentText] = useState('');
  const [savingCommentEdit, setSavingCommentEdit] = useState(false);
  const commentInputRef = useRef<TextInput | null>(null);

  const insets = useSafeAreaInsets();
  const { openFilePreview, openImagePreview } = usePreviewActions();
  const uiTimersRef = useRef<Set<ReturnType<typeof setTimeout>>>(new Set());
  const scheduleUiTimer = (fn: () => void, ms: number) => {
    const id = setTimeout(() => {
      uiTimersRef.current.delete(id);
      fn();
    }, ms);
    uiTimersRef.current.add(id);
  };
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      lastTaskIdRef.current = '';
      sendingRef.current = false;
      handoffRef.current = false;
      reworkSubmitRef.current = false;
      commentSubmitRef.current = false;
      commentEditRef.current = false;
      for (const t of uiTimersRef.current) clearTimeout(t);
      uiTimersRef.current.clear();
    };
  }, []);
  const dueBadge = formatDueBadge(task.due, task.st === 'done');
  const dateChip = formatTaskDateChip({ startAt: task.startAt, due: task.due, st: task.st });
  const splitRoleOptions = useMemo(() => normalizeSplitRoleOptions(splitRoles), [splitRoles]);

  const isRunning = task.st === 'running';
  const isQueued = task.st === 'queued';
  const isReview = task.st === 'review';
  const isInbox = task.st === 'inbox';
  const isFailed = task.st === 'failed';
  const isShelved = task.st === 'shelved';
  const isDoneOrCancelled = task.st === 'done' || task.st === 'cancelled';
  const hasCP = Boolean(task.activeCheckpoint && !task.activeCheckpoint.resolvedAt);
  const showPinnedActionBar = Boolean(
    hasCP || isReview || isRunning || isQueued || isInbox || isFailed || isShelved || (isDoneOrCancelled && onReopenTask),
  );

  const commentsList: TaskCommentItem[] = task.comments || [];
  const commentsCount = commentsList.length;
  const stepsCount = (task.steps || []).length;
  const latestProgressCovered = useMemo(() => {
    const lp = String(task.latestProgress || '').replace(/\s+/g, '').trim();
    if (!lp || commentsList.length === 0) return false;
    return commentsList.slice(0, 3).some(c => {
      const cc = String(c?.content || '').replace(/\s+/g, '').trim();
      if (!cc) return false;
      if (cc === lp) return true;
      const a = lp.replace(/\.\.\.$/, '');
      const b = cc.replace(/\.\.\.$/, '');
      return a.length >= 24 && b.length >= 24 && (a.startsWith(b) || b.startsWith(a));
    });
  }, [task.latestProgress, commentsList]);
  const effectiveLatestProgress = latestProgressCovered ? '' : (task.latestProgress || '');
  const hasSummaryTab = Boolean(
    task.summary || task.verifyResult || task.caveats || effectiveLatestProgress || task.lastError,
  );

  useEffect(() => {
    if (online && onFetchTaskMeta) {
      void onFetchTaskMeta(task.id, false);
    }
  }, [task.id, online, onFetchTaskMeta]);

  const tabs = useMemo<DetailTabDef[]>(() => {
    const list: DetailTabDef[] = [{ key: 'overview', label: '详情', icon: 'document-text-outline' }];
    if (hasSummaryTab) {
      list.push({ key: 'summary', label: '摘要', icon: 'sparkles-outline' });
    }
    list.push({
      key: 'comments',
      label: commentsCount > 0 ? `评论 ${commentsCount}` : '评论',
      icon: 'chatbubbles-outline',
    });
    list.push({ key: 'agent', label: '输出', icon: 'pulse-outline' });
    return list;
  }, [hasSummaryTab, commentsCount]);

  const pickDefaultTab = useCallback((): DetailTabKey => {
    if ((task.st === 'running' || task.st === 'needs_me') && stepsCount > 0) return 'agent';
    if (task.st === 'review' && hasSummaryTab) return 'summary';
    return 'overview';
  }, [task.st, stepsCount, hasSummaryTab]);

  const [activeTab, setActiveTab] = useState<DetailTabKey>(pickDefaultTab);
  const [workbenchTab, setWorkbenchTab] = useState<'clean' | 'all' | 'term'>('clean');
  const [termMode, setTermMode] = useState<'rich' | 'raw'>('rich');
  const [isNearBottom, setIsNearBottom] = useState(true);
  const [hasUnreadLiveOutput, setHasUnreadLiveOutput] = useState(false);
  const scrollRef = useRef<ScrollView | null>(null);
  const composerInputRef = useRef<TextInput | null>(null);

  // Immersive reading mode: collapse pinned action bar only on deliberate user drags
  // (never on live terminal streaming reflow, programmatic scrollToEnd, or own height animation clamping).
  const [actionsHidden, setActionsHidden] = useState(false);
  const actionsHiddenRef = useRef(false);
  const lastScrollYRef = useRef(0);
  const dragAnchorYRef = useRef(0);
  const isUserDraggingRef = useRef(false);
  const isUserMomentumRef = useRef(false);
  const keyboardOpenRef = useRef(false);
  const wasCollapsedBeforeKbRef = useRef(false);
  const actionsAnimLockUntilRef = useRef(0);
  const programmaticScrollUntilRef = useRef(0);
  const scrollingToBottomRef = useRef(false);
  const loadingScreenRef = useRef(loadingScreen);
  loadingScreenRef.current = loadingScreen;
  const prevContentHRef = useRef(0);
  const viewportHRef = useRef(0);
  const pendingTermTailScrollRef = useRef(false);
  const prevTaskStatusRef = useRef(task.st);
  const prevHasCPRef = useRef(hasCP);
  const actionsVisAnim = useRef(new Animated.Value(1)).current;

  const setActionsCollapsed = useCallback(
    (hide: boolean) => {
      if (actionsHiddenRef.current === hide) return;
      actionsHiddenRef.current = hide;
      actionsAnimLockUntilRef.current = Date.now() + 300;
      setActionsHidden(hide);
      Animated.timing(actionsVisAnim, {
        toValue: hide ? 0 : 1,
        duration: 180,
        easing: Easing.out(Easing.cubic),
        useNativeDriver: false,
      }).start(({ finished }) => {
        // Recover if user flicked back to top (y <= 12) while animation cooldown was active.
        if (
          finished &&
          hide &&
          actionsHiddenRef.current &&
          lastScrollYRef.current <= 12 &&
          !keyboardOpenRef.current &&
          !reworkOpen
        ) {
          actionsHiddenRef.current = false;
          actionsAnimLockUntilRef.current = Date.now() + 300;
          setActionsHidden(false);
          Animated.timing(actionsVisAnim, {
            toValue: 1,
            duration: 160,
            easing: Easing.out(Easing.cubic),
            useNativeDriver: false,
          }).start();
        }
      });
    },
    [actionsVisAnim, reworkOpen],
  );

  useEffect(() => {
    if (reworkOpen) setActionsCollapsed(false);
  }, [reworkOpen, setActionsCollapsed]);

  // Expand pinned action bar automatically when an actionable status or checkpoint arrives
  // so critical buttons (审批回复 / 验收通过 / 重新执行) are never left hidden off-screen.
  useEffect(() => {
    const cpJustAppeared = !prevHasCPRef.current && hasCP;
    const statusJustBecameActionable =
      prevTaskStatusRef.current !== task.st &&
      (task.st === 'needs_me' || task.st === 'review' || task.st === 'failed');
    prevHasCPRef.current = hasCP;
    prevTaskStatusRef.current = task.st;
    if (cpJustAppeared || statusJustBecameActionable) {
      setActionsCollapsed(false);
    }
  }, [hasCP, task.st, setActionsCollapsed]);

  const reconcileViewportFit = useCallback(
    (contentH: number, viewportH: number) => {
      if (contentH <= 0 || viewportH <= 0) return;
      if (actionsHiddenRef.current && contentH - viewportH <= 20 && !keyboardOpenRef.current) {
        setActionsCollapsed(false);
      }
      if (
        activeTab === 'agent' &&
        !nearBottomRef.current &&
        viewportH + lastScrollYRef.current >= contentH - 80
      ) {
        nearBottomRef.current = true;
        setIsNearBottom(true);
        setHasUnreadLiveOutput(false);
      }
    },
    [activeTab, setActionsCollapsed],
  );

  // Collapse pinned action buttons while soft keyboard is open so reading area stays spacious,
  // and restore previous bar state when keyboard dismisses.
  useEffect(() => {
    const showSub = Keyboard.addListener('keyboardDidShow', () => {
      // Only snapshot pre-keyboard state on the initial open; Android IME height changes
      // can emit duplicate keyboardDidShow events after we already collapsed the bar.
      if (!keyboardOpenRef.current) {
        wasCollapsedBeforeKbRef.current = actionsHiddenRef.current;
      }
      keyboardOpenRef.current = true;
      if (!reworkOpen) setActionsCollapsed(true);
    });
    const hideSub = Keyboard.addListener('keyboardDidHide', () => {
      keyboardOpenRef.current = false;
      composerInputRef.current?.blur();
      commentInputRef.current?.blur();
      if (lastScrollYRef.current <= 24 || !wasCollapsedBeforeKbRef.current) {
        setActionsCollapsed(false);
      }
      reconcileViewportFit(prevContentHRef.current, viewportHRef.current);
    });
    return () => {
      showSub.remove();
      hideSub.remove();
    };
  }, [reworkOpen, setActionsCollapsed, reconcileViewportFit]);

  const scrollToBottomSafely = useCallback((animated = false) => {
    scrollingToBottomRef.current = true;
    programmaticScrollUntilRef.current = Date.now() + (animated ? 1200 : 320);
    isUserMomentumRef.current = false;
    nearBottomRef.current = true;
    setIsNearBottom(true);
    setHasUnreadLiveOutput(false);
    scrollRef.current?.scrollToEnd({ animated });
  }, []);

  const handleResumeLive = useCallback(() => {
    scrollToBottomSafely(true);
  }, [scrollToBottomSafely]);

  const handleScrollBeginDrag = useCallback(
    (e: { nativeEvent: { contentOffset: { y: number } } }) => {
      const y = e.nativeEvent.contentOffset.y;
      isUserDraggingRef.current = true;
      isUserMomentumRef.current = false;
      scrollingToBottomRef.current = false;
      programmaticScrollUntilRef.current = 0;
      pendingTermTailScrollRef.current = false;
      lastScrollYRef.current = y;
      dragAnchorYRef.current = y;
    },
    [],
  );

  const handleScrollEndDrag = useCallback(() => {
    isUserDraggingRef.current = false;
    if (
      actionsHiddenRef.current &&
      lastScrollYRef.current <= 12 &&
      !keyboardOpenRef.current &&
      !reworkOpen
    ) {
      setActionsCollapsed(false);
    }
  }, [reworkOpen, setActionsCollapsed]);

  const handleMomentumScrollBegin = useCallback(() => {
    if (Date.now() >= programmaticScrollUntilRef.current) {
      isUserMomentumRef.current = true;
    }
  }, []);

  const handleMomentumScrollEnd = useCallback(() => {
    isUserDraggingRef.current = false;
    isUserMomentumRef.current = false;
    if (
      actionsHiddenRef.current &&
      lastScrollYRef.current <= 12 &&
      !keyboardOpenRef.current &&
      !reworkOpen
    ) {
      setActionsCollapsed(false);
    }
  }, [reworkOpen, setActionsCollapsed]);

  const handleContentSizeChange = useCallback(
    (_w: number, nextH: number) => {
      const prevH = prevContentHRef.current;
      prevContentHRef.current = nextH;
      if (nextH <= 0) return;

      const vpH = viewportHRef.current;
      reconcileViewportFit(nextH, vpH);

      if (activeTab !== 'agent') return;

      if (pendingTermTailScrollRef.current) {
        if (vpH > 0 && nextH > vpH + 40) {
          pendingTermTailScrollRef.current = false;
          scrollToBottomSafely(false);
        } else if (vpH > 0 && nextH > 0 && !loadingScreen) {
          pendingTermTailScrollRef.current = false;
        }
        return;
      }

      if (stickBottomAfterSendRef.current) {
        stickBottomAfterSendRef.current = false;
        scrollToBottomSafely(false);
        return;
      }

      // If user tapped "回到底部" while terminal was frozen, re-scroll once unfrozen Markdown
      // commits its taller height so we always land at the true bottom.
      if (scrollingToBottomRef.current && Date.now() >= programmaticScrollUntilRef.current) {
        scrollingToBottomRef.current = false;
      }
      if (scrollingToBottomRef.current && nextH > prevH && !isUserDraggingRef.current) {
        scrollToBottomSafely(false);
        return;
      }

      if (
        isRunning &&
        nextH > prevH &&
        nearBottomRef.current &&
        !isUserDraggingRef.current &&
        !isUserMomentumRef.current
      ) {
        scrollToBottomSafely(false);
      }
    },
    [activeTab, isRunning, loadingScreen, reconcileViewportFit, scrollToBottomSafely],
  );

  const handlePausedTerminalUpdate = useCallback(() => {
    if (!nearBottomRef.current) {
      setHasUnreadLiveOutput(true);
    }
  }, []);

  const handleWorkbenchTabChange = useCallback(
    (next: 'clean' | 'all' | 'term') => {
      if (next === workbenchTab) {
        if (next === 'term') {
          scrollToBottomSafely(true);
        }
        return;
      }
      setWorkbenchTab(next);
      scrollingToBottomRef.current = false;
      stickBottomAfterSendRef.current = false;
      prevContentHRef.current = 0;
      if (next === 'term') {
        nearBottomRef.current = true;
        setIsNearBottom(true);
        setHasUnreadLiveOutput(false);
        // Arm tail-scroll for async layout/fetch AND add a fallback timer in case the new tab
        // happens to have the exact same content height (so onContentSizeChange does not fire).
        pendingTermTailScrollRef.current = true;
        scheduleUiTimer(() => {
          if (pendingTermTailScrollRef.current && !loadingScreenRef.current && !isUserDraggingRef.current) {
            pendingTermTailScrollRef.current = false;
            scrollToBottomSafely(false);
          }
        }, 120);
      } else {
        pendingTermTailScrollRef.current = false;
      }
    },
    [workbenchTab, scheduleUiTimer, scrollToBottomSafely],
  );

  const handleContentScroll = useCallback(
    (e: {
      nativeEvent: {
        contentOffset: { y: number };
        contentSize?: { height: number };
        layoutMeasurement?: { height: number };
      };
    }) => {
      const y = e.nativeEvent.contentOffset.y;
      const contentH = e.nativeEvent.contentSize?.height ?? 0;
      const viewportH = e.nativeEvent.layoutMeasurement?.height ?? 0;
      if (viewportH > 0) viewportHRef.current = viewportH;
      const now = Date.now();
      if (scrollingToBottomRef.current && now >= programmaticScrollUntilRef.current) {
        scrollingToBottomRef.current = false;
      }
      const inProgrammaticScroll =
        !isUserDraggingRef.current &&
        (now < programmaticScrollUntilRef.current || scrollingToBottomRef.current);
      if (contentH > 0 && viewportH > 0) {
        const nextNear = viewportH + y >= contentH - 80;
        if (nextNear) {
          scrollingToBottomRef.current = false;
        }
        // During animated scrollToEnd(), intermediate frames still have y far above the bottom;
        // never let them flip nearBottom back to false and re-pause live terminal mid-animation.
        if (nextNear !== nearBottomRef.current && (!inProgrammaticScroll || nextNear)) {
          nearBottomRef.current = nextNear;
          setIsNearBottom(nextNear);
          if (nextNear) setHasUnreadLiveOutput(false);
        }
      }
      const prevY = lastScrollYRef.current;
      lastScrollYRef.current = y;

      const decision = decidePinnedActionBarCollapse({
        isCollapsed: actionsHiddenRef.current,
        isUserDragging: isUserDraggingRef.current,
        isUserMomentum: isUserMomentumRef.current,
        inAnimCooldown: Date.now() < actionsAnimLockUntilRef.current,
        reworkOpen,
        keyboardOpen: keyboardOpenRef.current,
        y,
        lastY: prevY,
        dragAnchorY: dragAnchorYRef.current,
        contentHeight: contentH,
        viewportHeight: viewportH,
      });
      dragAnchorYRef.current = decision.nextDragAnchorY;
      if (decision.nextCollapsed !== actionsHiddenRef.current) {
        setActionsCollapsed(decision.nextCollapsed);
      }
    },
    [reworkOpen, setActionsCollapsed],
  );

  // Smooth GPU-accelerated tab transition & detail loading shimmer
  const fadeAnim = useRef(new Animated.Value(1)).current;
  const slideAnim = useRef(new Animated.Value(0)).current;
  const skeletonAnim = useRef(new Animated.Value(0.45)).current;
  const userSwitchedTabRef = useRef(false);
  const prevLoadingDetailRef = useRef(loadingDetail);

  useEffect(() => {
    if (!loadingDetail) {
      skeletonAnim.setValue(0.45);
      return undefined;
    }
    const pulse = Animated.loop(
      Animated.sequence([
        Animated.timing(skeletonAnim, {
          toValue: 0.85,
          duration: 680,
          easing: Easing.inOut(Easing.ease),
          useNativeDriver: true,
        }),
        Animated.timing(skeletonAnim, {
          toValue: 0.42,
          duration: 680,
          easing: Easing.inOut(Easing.ease),
          useNativeDriver: true,
        }),
      ]),
    );
    pulse.start();
    return () => pulse.stop();
  }, [loadingDetail, skeletonAnim]);

  useEffect(() => {
    const wasLoading = prevLoadingDetailRef.current;
    prevLoadingDetailRef.current = loadingDetail;
    if (wasLoading && !loadingDetail) {
      const targetTab = !userSwitchedTabRef.current ? pickDefaultTab() : activeTab;
      if (!userSwitchedTabRef.current && targetTab !== activeTab) {
        setActiveTab(targetTab);
      }
      if (targetTab === 'agent' && isRunning) {
        prevContentHRef.current = 0;
        nearBottomRef.current = true;
        setIsNearBottom(true);
        setHasUnreadLiveOutput(false);
        pendingTermTailScrollRef.current = true;
      }
      slideAnim.setValue(8);
      fadeAnim.setValue(targetTab === 'summary' ? 1 : 0.01);
      Animated.parallel([
        Animated.timing(fadeAnim, {
          toValue: 1,
          duration: 180,
          easing: Easing.out(Easing.cubic),
          useNativeDriver: true,
        }),
        Animated.timing(slideAnim, {
          toValue: 0,
          duration: 200,
          easing: Easing.out(Easing.cubic),
          useNativeDriver: true,
        }),
      ]).start();
    }
  }, [loadingDetail, activeTab, isRunning, pickDefaultTab, fadeAnim, slideAnim]);

  const stickBottomAfterSendRef = useRef(false);
  const nearBottomRef = useRef(true);
  const prevStepsLenRef = useRef((task.steps || []).length);

  // Reset transient drafts, modals, tab, and refs when navigating to a different task ID
  useEffect(() => {
    if (lastTaskIdRef.current !== task.id) {
      lastTaskIdRef.current = task.id;
      sendingRef.current = false;
      handoffRef.current = false;
      reworkSubmitRef.current = false;
      commentSubmitRef.current = false;
      commentEditRef.current = false;
      for (const t of uiTimersRef.current) clearTimeout(t);
      uiTimersRef.current.clear();
      setInput('');
      setImage(null);
      setReworkOpen(false);
      setReworkReason('');
      setReworkSubmitting(false);
      setHandingOff(false);
      setHandoffBanner(null);
      setAttrSheetMode(null);
      setSavingAttr(false);
      setDtReplyOpen(false);
      lcInspectSeqRef.current += 1;
      setLcInspectItem(null);
      setLcInspectMedia([]);
      setLcInspectError('');
      setLcInspectLoading(false);
      setCommentInput('');
      setCommentSubmitting(false);
      setReplyTarget(null);
      setEditingCommentId(null);
      setEditingCommentText('');
      setSavingCommentEdit(false);
      setActiveTab(pickDefaultTab());
      setWorkbenchTab('clean');
      setTermMode('rich');
      setIsNearBottom(true);
      setHasUnreadLiveOutput(false);
      userSwitchedTabRef.current = false;
      setActionsCollapsed(false);
      lastScrollYRef.current = 0;
      dragAnchorYRef.current = 0;
      isUserDraggingRef.current = false;
      isUserMomentumRef.current = false;
      wasCollapsedBeforeKbRef.current = false;
      actionsAnimLockUntilRef.current = 0;
      programmaticScrollUntilRef.current = 0;
      scrollingToBottomRef.current = false;
      prevContentHRef.current = 0;
      pendingTermTailScrollRef.current = false;
      prevTaskStatusRef.current = task.st;
      prevHasCPRef.current = hasCP;
      stickBottomAfterSendRef.current = false;
      nearBottomRef.current = true;
      prevStepsLenRef.current = (task.steps || []).length;
    }
  }, [task.id, pickDefaultTab, setActionsCollapsed]);

  // Ensure activeTab remains valid if tabs list changes dynamically
  useEffect(() => {
    if (!tabs.some(t => t.key === activeTab)) {
      setActiveTab('overview');
    }
  }, [tabs, activeTab]);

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
      userSwitchedTabRef.current = true;
      Keyboard.dismiss();
      setActionsCollapsed(false);
      lastScrollYRef.current = 0;
      dragAnchorYRef.current = 0;
      isUserDraggingRef.current = false;
      isUserMomentumRef.current = false;
      scrollingToBottomRef.current = false;
      stickBottomAfterSendRef.current = false;
      programmaticScrollUntilRef.current = Date.now() + 260;
      if (next === activeTab) {
        scrollRef.current?.scrollTo({ y: 0, animated: true });
        return;
      }
      Haptics.selectionAsync().catch(() => {});
      setActiveTab(next);
      prevContentHRef.current = 0;
      if (next === 'agent' && workbenchTab === 'term') {
        nearBottomRef.current = true;
        setIsNearBottom(true);
        setHasUnreadLiveOutput(false);
        pendingTermTailScrollRef.current = true;
        scheduleUiTimer(() => {
          if (pendingTermTailScrollRef.current && !loadingScreenRef.current && !isUserDraggingRef.current) {
            pendingTermTailScrollRef.current = false;
            scrollToBottomSafely(false);
          }
        }, 120);
      } else {
        pendingTermTailScrollRef.current = false;
        scrollRef.current?.scrollTo({ y: 0, animated: false });
      }
    },
    [activeTab, workbenchTab, scheduleUiTimer, scrollToBottomSafely, setActionsCollapsed],
  );

  useEffect(() => {
    const sub = BackHandler.addEventListener('hardwareBackPress', () => {
      onBack();
      return true;
    });
    return () => sub.remove();
  }, [onBack]);

  const taskBaseDir = task.workspacePath || task.repoPath || undefined;

  // Filter attachment shelf: keep local attachments + sourceMedia not already rendered inline in markdown
  // (deduplicated per-item, and rejecting bogus non-image web links mistakenly cached as `inl_*` in older versions).
  const shelfSourceMedia = useMemo(() => {
    const all = task.sourceMedia || [];
    const textPool = [
      task.description || '',
      task.extraNotes || '',
      ...(task.fields || []).map(f => f.v || ''),
      ...(task.comments || []).map(c => c.content || ''),
    ].join('\n');
    const seen = new Set<string>();
    const isReferencedInline = (sm: NonNullable<MobileTaskDetail['sourceMedia']>[number]): boolean => {
      if (!sm.inline || !textPool) return false;
      const candidates = [sm.remoteUrl, sm.remoteId, sm.localPath]
        .map(v => String(v || '').trim())
        .filter(Boolean);
      for (const c of candidates) {
        if (textPool.includes(c)) return true;
        const base = c.split(/[\\/]/).pop() || '';
        if (base.length >= 6 && !/^https?:/i.test(c) && textPool.includes(base)) return true;
      }
      return false;
    };
    return all.filter(sm => {
      if (sm.remoteUrl && !isBareImageUrl(sm.remoteUrl) && !sm.localPath && !sm.previewUrl && sm.kind === 'image') {
        // Reject non-image webpage URLs (e.g. Yunxiao workitem page links)
        return false;
      }
      const ext = extractExt(sm.localPath || sm.name || '');
      const isImg =
        sm.kind === 'image' ||
        isImageExt(ext) ||
        Boolean(sm.mimeType?.startsWith('image/'));
      if (!isImg && !sm.localPath && !sm.id && !sm.remoteUrl) {
        return false;
      }
      if (isReferencedInline(sm)) {
        return false;
      }
      const key = String(sm.remoteUrl || sm.localPath || sm.id || sm.name || '').trim().toLowerCase();
      if (key) {
        if (seen.has(key)) return false;
        seen.add(key);
      }
      return true;
    });
  }, [task.sourceMedia, task.description, task.extraNotes, task.fields, task.comments]);

  const hasAttachmentsOrMedia = (task.attachments?.length || 0) + shelfSourceMedia.length > 0;

  useEffect(() => {
    const curLen = (task.steps || []).length;
    if (activeTab === 'agent' && curLen > prevStepsLenRef.current) {
      const shouldScroll = stickBottomAfterSendRef.current || (isRunning && nearBottomRef.current);
      if (shouldScroll) {
        stickBottomAfterSendRef.current = false;
        requestAnimationFrame(() => {
          scrollToBottomSafely(true);
        });
      } else if (isRunning && !nearBottomRef.current) {
        setHasUnreadLiveOutput(true);
      }
    }
    prevStepsLenRef.current = curLen;
  }, [task.steps?.length, activeTab, isRunning, scrollToBottomSafely]);

  const handleSend = async () => {
    const lock = typeof sendingRef !== 'undefined' ? sendingRef : null;
    if (lock?.current || (!input.trim() && !image) || !online || busy) return;
    if (lock) lock.current = true;
    const startedTaskId = task.id;
    const text = input.trim();
    const img = image;
    const restoreDraft = () => {
      if (text) {
        setInput(prev => (prev.trim() ? prev : text));
      }
      if (img) {
        setImage(prev => prev ?? img);
      }
      stickBottomAfterSendRef.current = false;
    };
    setInput('');
    setImage(null);
    Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light).catch(() => {});
    // Switch directly to the Agent Output tab and scroll to bottom so the user sees their sent message immediately
    stickBottomAfterSendRef.current = true;
    nearBottomRef.current = true;
    if (typeof setIsNearBottom === 'function') setIsNearBottom(true);
    if (typeof setHasUnreadLiveOutput === 'function') setHasUnreadLiveOutput(false);
    if (typeof scrollingToBottomRef !== 'undefined') scrollingToBottomRef.current = true;
    if (typeof programmaticScrollUntilRef !== 'undefined') programmaticScrollUntilRef.current = Date.now() + 1200;
    const scrollBottom = () => {
      if (typeof scrollToBottomSafely === 'function') {
        scrollToBottomSafely(true);
      } else {
        nearBottomRef.current = true;
        scrollRef.current?.scrollToEnd({ animated: true });
      }
    };
    if (activeTab !== 'agent') {
      if (typeof userSwitchedTabRef !== 'undefined') userSwitchedTabRef.current = true;
      if (typeof lastScrollYRef !== 'undefined') lastScrollYRef.current = 0;
      if (typeof dragAnchorYRef !== 'undefined') dragAnchorYRef.current = 0;
      if (typeof wasCollapsedBeforeKbRef !== 'undefined') wasCollapsedBeforeKbRef.current = false;
      if (typeof prevContentHRef !== 'undefined') prevContentHRef.current = 0;
      if (typeof pendingTermTailScrollRef !== 'undefined' && typeof workbenchTab !== 'undefined') {
        pendingTermTailScrollRef.current = workbenchTab === 'term';
      }
      setActiveTab('agent');
    }
    scheduleUiTimer(() => {
      if (lastTaskIdRef.current !== startedTaskId) return;
      scrollBottom();
    }, 90);
    try {
      const ok = await onSendMessage(text, isRunning ? sendMode : 'steer', img);
      if (lastTaskIdRef.current !== startedTaskId) return;
      if (ok === false) {
        restoreDraft();
        return;
      }
      scheduleUiTimer(() => {
        if (lastTaskIdRef.current !== startedTaskId) return;
        scrollBottom();
      }, 120);
    } catch (err) {
      if (lastTaskIdRef.current !== startedTaskId) return;
      restoreDraft();
      if (typeof Alert !== 'undefined') {
        Alert.alert('发送失败', err instanceof Error ? err.message : String(err));
      }
    } finally {
      if (lock && lastTaskIdRef.current === startedTaskId) {
        lock.current = false;
      }
    }
  };

  const handleSubmitRework = async () => {
    const trimmed = reworkReason.trim();
    if (!online || busy || !trimmed || reworkSubmitting || reworkSubmitRef.current) return;
    reworkSubmitRef.current = true;
    const startedTaskId = task.id;
    setReworkSubmitting(true);
    try {
      const ok = await onReviewRework(trimmed);
      if (ok !== false && mountedRef.current && lastTaskIdRef.current === startedTaskId) {
        setReworkReason('');
        setReworkOpen(false);
      }
    } catch {
      // Preserve user's typed rework instructions when rework submission fails
    } finally {
      if (lastTaskIdRef.current === startedTaskId) {
        reworkSubmitRef.current = false;
        if (mountedRef.current) {
          setReworkSubmitting(false);
        }
      }
    }
  };

  const handlePickImage = async () => {
    const startedTaskId = task.id;
    try {
      const picked = await pickCompressedScreenshot();
      if (lastTaskIdRef.current !== startedTaskId) return;
      if (picked) setImage(picked);
    } catch {}
  };

  const handleSaveAttrPatch = async (patch: TaskEditPatch) => {
    if (!onEditTask) return;
    const startedTaskId = task.id;
    setSavingAttr(true);
    try {
      await onEditTask(patch);
    } finally {
      if (lastTaskIdRef.current !== startedTaskId) return;
      setSavingAttr(false);
    }
  };

  const handleSubmitComment = async () => {
    const lock = typeof commentSubmitRef !== 'undefined' ? commentSubmitRef : null;
    const text = commentInput.trim();
    if (lock?.current || !text || !online || commentSubmitting || !onAddComment) return;
    if (lock) lock.current = true;
    const startedTaskId = task.id;
    Keyboard.dismiss();
    commentInputRef.current?.blur();
    setCommentSubmitting(true);
    try {
      await onAddComment(
        text,
        replyTarget
          ? { id: replyTarget.id, author: replyTarget.author, snippet: replyTarget.snippet }
          : undefined,
      );
      if (lastTaskIdRef.current !== startedTaskId) return;
      setCommentInput('');
      setReplyTarget(null);
      Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
    } catch {
      /* Alert already shown by parent; preserve draft input */
    } finally {
      if (lastTaskIdRef.current !== startedTaskId) return;
      if (lock) lock.current = false;
      setCommentSubmitting(false);
    }
  };

  const handleSaveCommentEdit = async () => {
    const lock = typeof commentEditRef !== 'undefined' ? commentEditRef : null;
    if (
      lock?.current ||
      !editingCommentId ||
      !editingCommentText.trim() ||
      !onEditComment ||
      savingCommentEdit
    ) {
      return;
    }
    if (lock) lock.current = true;
    const startedTaskId = task.id;
    Keyboard.dismiss();
    setSavingCommentEdit(true);
    try {
      await onEditComment(editingCommentId, editingCommentText.trim());
      if (lastTaskIdRef.current !== startedTaskId) return;
      setEditingCommentId(null);
      setEditingCommentText('');
      Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
    } catch {
      /* Alert already shown by parent; preserve draft input */
    } finally {
      if (lastTaskIdRef.current !== startedTaskId) return;
      if (lock) lock.current = false;
      setSavingCommentEdit(false);
    }
  };

  const sourcePlatformLabel =
    task.source === 'dingtalk_dida'
      ? '钉钉'
      : task.source === 'yunxiao'
        ? '云效'
        : task.source === 'dida365'
          ? '滴答清单'
          : '本地任务';

  const canAssignee = Boolean(taskMeta?.supportsAssignee || task.source === 'yunxiao' || task.source === 'local');
  const canStatus = Boolean(
    (taskMeta?.statuses && taskMeta.statuses.length > 0) ||
      task.source === 'yunxiao' ||
      task.source === 'dida365' ||
      task.source === 'dingtalk_dida' ||
      task.source === 'local',
  );
  const canDue = Boolean(taskMeta?.supportsStartDue || task.source !== 'yunxiao');
  const canPrio = Boolean(taskMeta?.supportsPriority || task.source !== 'yunxiao');
  const canTags = Boolean(taskMeta?.supportsTags || task.source !== 'yunxiao');
  const canProg = Boolean(
    taskMeta?.supportsProgress ||
      task.source === 'dida365' ||
      task.source === 'dingtalk_dida' ||
      (Number(task.progress) || 0) > 0,
  );
  const prioKey = priorityToneKey(task.priority);
  const prioTone =
    prioKey === 'err'
      ? { bg: theme.errSoft, border: theme.errBorder, fg: theme.err }
      : prioKey === 'warn'
        ? { bg: theme.warnSoft, border: theme.warnBorder, fg: theme.warn }
        : prioKey === 'accent'
          ? { bg: theme.accentSoft, border: theme.accentBorder, fg: theme.accent }
          : { bg: theme.sub, border: theme.border, fg: theme.text2 };

  const visibleExtraFields = useMemo(() => {
    const skip = new Set([
      '来源群聊',
      '提出人',
      '提出时间',
      '来源项目',
      '来源清单',
      '处理人',
      '创建人',
      '创建时间',
      '描述',
      '说明',
    ]);
    return (task.fields || []).filter(f => f && f.k && f.v && !skip.has(f.k.trim()));
  }, [task.fields]);
  const hasDingTalkStructuredFields = useMemo(
    () =>
      task.source === 'dingtalk_dida' &&
      visibleExtraFields.some(f => f.k === '要做' || f.k === '原话' || f.k === '上下文'),
    [task.source, visibleExtraFields],
  );

  const orderedComments = useMemo(() => {
    return [...commentsList].reverse();
  }, [commentsList]);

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
      behavior="padding"
      keyboardVerticalOffset={Platform.OS === 'ios' ? insets.top : 0}
    >
      {/* Compact Top Navigation + Status Pill */}
      <View style={styles.nav}>
        <Pressable onPress={onBack} hitSlop={10}>
          <GlassSurface theme={theme} strong blur={false} radius={RADIUS.pill}>
            <View style={styles.backPill}>
              <Ionicons name="chevron-back" size={16} color={theme.text1} />
              <Text style={{ color: theme.text1, fontSize: 13, fontWeight: '600' }}>返回</Text>
            </View>
          </GlassSurface>
        </Pressable>
        <View style={{ flex: 1, flexDirection: 'row', alignItems: 'center', justifyContent: 'center', marginHorizontal: 6, gap: 4 }}>
          {task.starred ? (
            <Ionicons name="bookmark" size={13} color={theme.warn} />
          ) : null}
          <Text style={[styles.navTitle, { color: theme.text1, flex: 0, flexShrink: 1, marginHorizontal: 0 }]} numberOfLines={1}>
            {task.pinned ? '📌 ' : ''}
            {task.title}
          </Text>
        </View>
        <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
          <Pressable
            onPress={() => {
              Haptics.selectionAsync().catch(() => {});
              setAttrSheetMode('status');
            }}
            hitSlop={8}
            accessibilityLabel="快捷切换任务状态"
            style={[styles.navStatusPill, { backgroundColor: statusTone.bg }]}
          >
            <Text style={{ color: statusTone.fg, fontSize: 11, fontWeight: '700' }}>
              {task.st === 'archived' && task.handedOffTo
                ? '已转交'
                : TASK_STATUS_LABEL[task.st] || task.st}
            </Text>
            <Ionicons name="chevron-down" size={11} color={statusTone.fg} />
          </Pressable>
          {onOpenChat ? (
            <Pressable
              onPress={() => {
                Haptics.selectionAsync().catch(() => {});
                onOpenChat();
              }}
              hitSlop={8}
              accessibilityLabel="打开 AI 对话"
            >
              <GlassSurface theme={theme} strong blur={false} radius={RADIUS.pill}>
                <View style={styles.morePill}>
                  <Ionicons name="sparkles-outline" size={15} color={theme.accent} />
                </View>
              </GlassSurface>
            </Pressable>
          ) : null}
          <Pressable
            onPress={() => {
              Haptics.selectionAsync().catch(() => {});
              setAttrSheetMode('more');
            }}
            hitSlop={8}
            accessibilityLabel="更多操作"
          >
            <GlassSurface theme={theme} strong blur={false} radius={RADIUS.pill}>
              <View style={styles.morePill}>
                <Ionicons name="ellipsis-horizontal" size={16} color={theme.text1} />
              </View>
            </GlassSurface>
          </Pressable>
        </View>
      </View>

      {/* Pinned Single-Row Action Bar — strictly max 2 core actions per state; secondary actions live in ••• */}
      {showPinnedActionBar && (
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
            {hasCP ? (
              <>
                <GlassButton
                  theme={theme}
                  variant="warn"
                  size="sm"
                  icon="hand-left-outline"
                  label="审批回复"
                  disabled={!online || busy}
                  onPress={onOpenCheckpoint}
                  style={{ flex: 1.25 }}
                />
                {isRunning && (
                  <GlassButton
                    theme={theme}
                    variant="glass"
                    size="sm"
                    icon="pause-circle-outline"
                    label="停止本轮"
                    disabled={!online || busy}
                    onPress={onCancelTurn}
                    style={{ flex: 1 }}
                  />
                )}
              </>
            ) : isReview ? (
              <>
                <GlassButton
                  theme={theme}
                  variant="success"
                  size="sm"
                  icon="checkmark-circle-outline"
                  label="验收通过"
                  disabled={!online || busy}
                  onPress={onReviewAccept}
                  style={{ flex: 1.25 }}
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
            ) : isRunning ? (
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
                  onPress={() =>
                    Alert.alert('确认彻底中止', '中止后智能体会立即停止当前任务，确定继续吗？', [
                      { text: '取消', style: 'cancel' },
                      { text: '彻底中止', style: 'destructive', onPress: onAbortTask },
                    ])
                  }
                  style={{ flex: 1 }}
                />
              </>
            ) : isQueued ? (
              <GlassButton
                theme={theme}
                variant="glass"
                size="sm"
                icon="arrow-undo-outline"
                label="撤回排队"
                disabled={!online || busy}
                onPress={onWithdrawQueued}
                style={{ flex: 1 }}
              />
            ) : isShelved ? (
              <>
                <GlassButton
                  theme={theme}
                  variant="primary"
                  size="sm"
                  icon="sunny-outline"
                  label="恢复搁置"
                  disabled={!canMutate || busy}
                  onPress={() => void onToggleShelve?.()}
                  style={{ flex: 1.25 }}
                />
                <GlassButton
                  theme={theme}
                  variant="glass"
                  size="sm"
                  icon="checkmark-done-outline"
                  label="标记完成"
                  disabled={!canMutate || busy}
                  onPress={() =>
                    Alert.alert('确认标记完成', '将此任务移入「已完成」列表？', [
                      { text: '取消', style: 'cancel' },
                      { text: '标记完成', onPress: onCloseTask },
                    ])
                  }
                  style={{ flex: 1 }}
                />
              </>
            ) : isDoneOrCancelled ? (
              <GlassButton
                theme={theme}
                variant="glass"
                size="sm"
                icon="refresh-circle-outline"
                label="重新打开任务"
                disabled={!canMutate || busy}
                onPress={() => void onReopenTask?.()}
                style={{ flex: 1 }}
              />
            ) : (
              <>
                <GlassButton
                  theme={theme}
                  variant="primary"
                  size="sm"
                  icon="paper-plane-outline"
                  label="派发"
                  disabled={!online || busy}
                  onPress={onOpenDispatch}
                  style={{ flex: 1.15 }}
                />
                {aiSplitEnabled ? (
                  <>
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
                    <Pressable
                      disabled={!canMutate || busy}
                      hitSlop={6}
                      accessibilityLabel="标记完成"
                      onPress={() => {
                        Haptics.selectionAsync().catch(() => {});
                        Alert.alert('确认标记完成', '将此任务移入「已完成」列表？', [
                          { text: '取消', style: 'cancel' },
                          { text: '标记完成', onPress: onCloseTask },
                        ]);
                      }}
                      style={[
                        styles.quickCompleteIconBtn,
                        {
                          backgroundColor: theme.okSoft,
                          borderColor: theme.okBorder,
                          opacity: !canMutate || busy ? 0.45 : 1,
                        },
                      ]}
                    >
                      <Ionicons name="checkmark-done" size={17} color={theme.ok} />
                    </Pressable>
                  </>
                ) : (
                  <GlassButton
                    theme={theme}
                    variant="glass"
                    size="sm"
                    icon="checkmark-done-outline"
                    label="标记完成"
                    disabled={!canMutate || busy}
                    onPress={() =>
                      Alert.alert('确认标记完成', '将此任务移入「已完成」列表？', [
                        { text: '取消', style: 'cancel' },
                        { text: '标记完成', onPress: onCloseTask },
                      ])
                    }
                    style={{ flex: 1 }}
                  />
                )}
              </>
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
                editable={!reworkSubmitting}
              />
              <GlassButton
                theme={theme}
                variant="warn"
                size="sm"
                label={reworkSubmitting ? '提交中…' : '确认返工'}
                disabled={!online || busy || !reworkReason.trim() || reworkSubmitting}
                onPress={() => void handleSubmitRework()}
              />
            </View>
          )}
        </Animated.View>
      )}

      {/* Zero-Overlap Segmented Section Tab Bar (full-bleed reading canvas below) */}
      <View style={styles.tabBarWrap}>
        <View style={[styles.tabTrack, { backgroundColor: theme.sub, borderColor: theme.glassBorder }]}>
          {tabs.map(t => {
            const active = t.key === activeTab;
            return (
              <Pressable
                key={t.key}
                style={{ flex: 1 }}
                hitSlop={6}
                onPress={() => switchTab(t.key)}
              >
                <View
                  style={[
                    styles.tabItem,
                    {
                      backgroundColor: active ? theme.glassBgStrong : 'transparent',
                      borderColor: active ? theme.accentBorder : 'transparent',
                    },
                  ]}
                >
                  <Ionicons
                    name={t.icon}
                    size={13.5}
                    color={active ? theme.accent : theme.text3}
                  />
                  <Text
                    style={{
                      color: active ? theme.text1 : theme.text2,
                      fontSize: 12,
                      fontWeight: active ? '700' : '500',
                    }}
                    numberOfLines={1}
                  >
                    {t.label}
                  </Text>
                </View>
              </Pressable>
            );
          })}
        </View>
      </View>

      {/* Full-Bleed Unobstructed Content Area */}
      <View style={styles.stage}>
        {loadingDetail ? (
          <View style={styles.detailLoadingWrap}>
            <View style={styles.detailLoadingHead}>
              <ActivityIndicator size="small" color={theme.accent} />
              <Text style={[styles.detailLoadingTxt, { color: theme.text3 }]}>正在加载任务详情…</Text>
            </View>
            <Animated.View style={{ opacity: skeletonAnim, gap: 12 }}>
              <View style={[styles.skeletonCard, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                <View style={[styles.skeletonBar, { width: '58%', height: 12, backgroundColor: theme.border }]} />
                <View style={[styles.skeletonBar, { width: '82%', height: 11, backgroundColor: theme.border }]} />
                <View style={styles.skeletonGrid}>
                  <View style={[styles.skeletonBar, { flex: 1, height: 34, borderRadius: RADIUS.md, backgroundColor: theme.border }]} />
                  <View style={[styles.skeletonBar, { flex: 1, height: 34, borderRadius: RADIUS.md, backgroundColor: theme.border }]} />
                </View>
              </View>
              <View style={[styles.skeletonCard, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                <View style={[styles.skeletonBar, { width: '34%', height: 13, backgroundColor: theme.border }]} />
                <View style={[styles.skeletonBar, { width: '96%', height: 11, backgroundColor: theme.border }]} />
                <View style={[styles.skeletonBar, { width: '88%', height: 11, backgroundColor: theme.border }]} />
                <View style={[styles.skeletonBar, { width: '74%', height: 11, backgroundColor: theme.border }]} />
                <View style={[styles.skeletonBar, { width: '62%', height: 11, backgroundColor: theme.border }]} />
              </View>
            </Animated.View>
          </View>
        ) : (
        <>
        {hasCP && task.activeCheckpoint && activeTab !== 'overview' && (
          <View
            style={[
              styles.stickyCpStrip,
              {
                backgroundColor:
                  task.activeCheckpoint.highRisk || task.activeCheckpoint.kind === 'high_risk'
                    ? theme.errSoft
                    : theme.warnSoft,
                borderColor:
                  task.activeCheckpoint.highRisk || task.activeCheckpoint.kind === 'high_risk'
                    ? theme.errBorder
                    : theme.warnBorder,
              },
            ]}
          >
            <Ionicons
              name={task.activeCheckpoint.highRisk ? 'warning-outline' : 'help-circle-outline'}
              size={15}
              color={task.activeCheckpoint.highRisk ? theme.err : theme.warn}
            />
            <Text
              style={{
                flex: 1,
                color: task.activeCheckpoint.highRisk ? theme.err : theme.warn,
                fontSize: 12.5,
                fontWeight: '700',
              }}
              numberOfLines={1}
            >
              {task.activeCheckpoint.title || '智能体等待你的审批回复'}
            </Text>
            <Pressable
              disabled={!online || busy}
              hitSlop={6}
              onPress={onOpenCheckpoint}
              style={[
                styles.splitMiniBtn,
                { backgroundColor: theme.card, borderColor: theme.accentBorder },
              ]}
            >
              <Ionicons name="sparkles-outline" size={11.5} color={theme.accent} />
              <Text style={{ color: theme.accent, fontSize: 11, fontWeight: '700' }}>审批回复</Text>
            </Pressable>
          </View>
        )}
        <ScrollView
          ref={scrollRef}
          contentContainerStyle={styles.body}
          keyboardShouldPersistTaps={activeTab === 'comments' ? 'always' : 'handled'}
          keyboardDismissMode="on-drag"
          showsVerticalScrollIndicator={false}
          onLayout={e => {
            const vpH = e.nativeEvent.layout.height;
            viewportHRef.current = vpH;
            reconcileViewportFit(prevContentHRef.current, vpH);
            if (activeTab === 'agent' && pendingTermTailScrollRef.current && prevContentHRef.current > 0 && vpH > 0) {
              if (prevContentHRef.current > vpH + 40) {
                pendingTermTailScrollRef.current = false;
                scrollToBottomSafely(false);
              } else if (!loadingScreenRef.current) {
                pendingTermTailScrollRef.current = false;
              }
            }
          }}
          onContentSizeChange={handleContentSizeChange}
          onScrollBeginDrag={handleScrollBeginDrag}
          onScrollEndDrag={handleScrollEndDrag}
          onMomentumScrollBegin={handleMomentumScrollBegin}
          onMomentumScrollEnd={handleMomentumScrollEnd}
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
                blur={false}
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
                      hitSlop={6}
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
                      baseDir={taskBaseDir}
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

                  {/* Clean 2-line typographic metadata strip (replaces pill soup) */}
                  {(() => {
                    const line1Parts = [
                      sourcePlatformLabel,
                      task.sourceChannel || task.sourceProject || '',
                      task.sourceCategory || '',
                    ].filter(Boolean);

                    const ownerHostLabel =
                      task.ownerHostId || task.ownerHostName
                        ? resolvePeerHostName(task.ownerHostId, spacePeers, task.ownerHostName, memberAliases)
                        : '';
                    const targetHostLabel =
                      !ownerHostLabel && task.targetHostId
                        ? resolvePeerHostName(task.targetHostId, spacePeers, undefined, memberAliases)
                        : '';
                    const hostMetaTxt = ownerHostLabel
                      ? handoffAvailable
                        ? `${ownerHostLabel}（离线）`
                        : ownerHostLabel
                      : targetHostLabel
                        ? task.scheduledDispatchAt
                          ? `定时派发 → ${targetHostLabel}`
                          : `目标 ${targetHostLabel}`
                        : '';
                    const line2Parts = [
                      task.repo || '',
                      task.bay ? `${task.bay}${task.model ? ` / ${task.model}` : ''}` : '',
                      hostMetaTxt,
                    ].filter(Boolean);

                    return (
                      <View style={styles.metaStrip}>
                        <View style={styles.metaStripRow}>
                          <Text
                            style={[styles.metaStripPrimary, { color: theme.text2 }]}
                            numberOfLines={1}
                            ellipsizeMode="tail"
                          >
                            {line1Parts.join(' · ')}
                          </Text>
                          <View style={styles.metaStripActions}>
                            {task.sourceUrl ? (
                              <Pressable
                                onPress={() => void openSafeExternalUrl(task.sourceUrl)}
                                hitSlop={8}
                              >
                                <Text style={[styles.metaStripActTxt, { color: theme.accent }]}>
                                  原单 ↗
                                </Text>
                              </Pressable>
                            ) : null}
                            {canMutate && onEditTask ? (
                              <Pressable
                                onPress={() => setAttrSheetMode('edit')}
                                hitSlop={8}
                              >
                                <Text style={[styles.metaStripActTxt, { color: theme.accent }]}>
                                  编辑
                                </Text>
                              </Pressable>
                            ) : null}
                          </View>
                        </View>
                        {(line2Parts.length > 0 || (handoffAvailable && onHandoffTask)) && (
                          <View style={styles.metaStripRow}>
                            <Text
                              style={[
                                styles.metaStripSecondary,
                                { color: handoffAvailable ? theme.warn : theme.text3 },
                              ]}
                              numberOfLines={1}
                              ellipsizeMode="tail"
                            >
                              {line2Parts.join(' · ')}
                            </Text>
                            {handoffAvailable && onHandoffTask ? (
                              <Pressable
                                disabled={handingOff || busy}
                                onPress={() => void handleHandoffPress()}
                                hitSlop={8}
                                style={{ opacity: handingOff || busy ? 0.55 : 1 }}
                              >
                                <Text style={[styles.metaStripActTxt, { color: theme.accent }]}>
                                  {handingOff ? '接管中…' : '在线接管'}
                                </Text>
                              </Pressable>
                            ) : null}
                          </View>
                        )}
                      </View>
                    );
                  })()}

                  {(() => {
                    if (!remoteScreenOffline) return null;
                    const ownerPeer = task.ownerHostId
                      ? spacePeers.find(
                          p => p.hostId.trim().toLowerCase() === task.ownerHostId!.trim().toLowerCase(),
                        ) || null
                      : null;
                    const ownerOnlineNoDirect = Boolean(ownerPeer?.online);
                    return (
                      <View
                        style={[
                          styles.handoffToast,
                          { backgroundColor: theme.warnSoft, borderColor: theme.warnBorder },
                        ]}
                      >
                        <Ionicons
                          name={ownerOnlineNoDirect ? 'link-outline' : 'cloud-offline-outline'}
                          size={16}
                          color={theme.warn}
                        />
                        <View style={{ flex: 1, gap: 2 }}>
                          <Text style={{ color: theme.warn, fontSize: 12.5, fontWeight: '700' }}>
                            {ownerOnlineNoDirect
                              ? '归属电脑在线 · 未建立直连隧道（展示同步快照）'
                              : '归属电脑离线，展示最近同步快照'}
                          </Text>
                          {remoteScreenError ? (
                            <Text style={{ color: theme.text2, fontSize: 11.5 }} numberOfLines={2}>
                              {remoteScreenError}
                            </Text>
                          ) : null}
                        </View>
                      </View>
                    );
                  })()}

                  {handoffBanner ? (
                    <View
                      style={[
                        styles.handoffToast,
                        { backgroundColor: theme.okSoft, borderColor: theme.okBorder },
                      ]}
                    >
                      <Ionicons name="checkmark-circle-outline" size={16} color={theme.ok} />
                      <View style={{ flex: 1, gap: 2 }}>
                        <Text style={{ color: theme.ok, fontSize: 12.5, fontWeight: '700' }}>
                          已由「{handoffBanner.hostName}」成功接管
                        </Text>
                        {handoffBanner.worktreePath ? (
                          <Text
                            style={{ color: theme.text2, fontSize: 11.5 }}
                            numberOfLines={2}
                          >
                            工作树已恢复：{handoffBanner.worktreePath}
                          </Text>
                        ) : null}
                      </View>
                      <Pressable onPress={() => setHandoffBanner(null)} hitSlop={8}>
                        <Ionicons name="close" size={15} color={theme.text3} />
                      </Pressable>
                    </View>
                  ) : null}

                  {/* Cross-source Linked Contexts (suggestions + confirmed items + manual bind) */}
                  {(() => {
                    const allLc = Array.isArray(task.linkedContexts)
                      ? task.linkedContexts.filter(x => x && (x.state === 'confirmed' || x.state === 'suggested'))
                      : [];
                    const suggestedLc = allLc.filter(x => x.state === 'suggested');
                    const confirmedLc = allLc.filter(x => x.state === 'confirmed');
                    const unfedCount = confirmedLc.filter(x => !x.fedToAgentAt).length;
                    const isTerminalLc = task.st === 'done' || task.st === 'cancelled' || task.st === 'archived';
                    const isAgentLc = ['running', 'needs_me', 'paused', 'review', 'queued'].includes(task.st);
                    const feedLcLbl = isAgentLc ? '发给智能体' : '写入补充说明';
                    const canLinkOps = online && Boolean(onResolveLinkedContext || onLinkContext || onFeedLinkedContext);
                    if (!allLc.length && !canLinkOps) return null;
                    return (
                      <View style={{ gap: 8, marginBottom: 10 }}>
                        {suggestedLc.map(lc => (
                          <View
                            key={lc.id}
                            style={{
                              padding: 10,
                              borderRadius: RADIUS.md,
                              borderWidth: 1,
                              borderColor: theme.warnBorder,
                              backgroundColor: theme.warnSoft,
                              gap: 6,
                            }}
                          >
                            <Pressable onPress={() => openLinkedContextInspect(lc)} style={{ gap: 4 }}>
                              <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                                <Text style={{ color: theme.warn, fontSize: 11, fontWeight: '700' }}>
                                  {lc.kind === 'yunxiao' ? '云效' : '钉钉'} · 可能相关
                                </Text>
                                {lc.reason ? (
                                  <Text style={{ color: theme.text3, fontSize: 11, flex: 1 }} numberOfLines={1}>
                                    {lc.reason}
                                  </Text>
                                ) : null}
                                <Text style={{ color: theme.accent, fontSize: 11, fontWeight: '600' }}>查看详情 ›</Text>
                              </View>
                              <Text style={{ color: theme.text1, fontSize: 13, fontWeight: '600' }} numberOfLines={2}>
                                {lc.kind === 'yunxiao'
                                  ? `${lc.sourceRef ? `${lc.sourceRef} ` : ''}${lc.title || ''}`
                                  : `${lc.title || lc.channel || '钉钉讨论'}${cleanLcDisplayText(lc.summary || lc.detail) ? `：${cleanLcDisplayText(lc.summary || lc.detail)}` : ''}`}
                              </Text>
                            </Pressable>
                            {onResolveLinkedContext ? (
                              <View style={{ flexDirection: 'row', gap: 8 }}>
                                <Pressable
                                  disabled={!online || linkBusyId === lc.id}
                                  onPress={async () => {
                                    setLinkBusyId(lc.id);
                                    try {
                                      await onResolveLinkedContext(lc.id, 'confirm');
                                    } finally {
                                      setLinkBusyId('');
                                    }
                                  }}
                                  style={{
                                    paddingHorizontal: 10,
                                    paddingVertical: 5,
                                    borderRadius: RADIUS.sm,
                                    backgroundColor: theme.accent,
                                  }}
                                >
                                  <Text style={{ color: '#fff', fontSize: 12, fontWeight: '600' }}>确认关联</Text>
                                </Pressable>
                                <Pressable
                                  disabled={!online || linkBusyId === lc.id}
                                  onPress={async () => {
                                    setLinkBusyId(lc.id);
                                    try {
                                      await onResolveLinkedContext(lc.id, 'dismiss');
                                    } finally {
                                      setLinkBusyId('');
                                    }
                                  }}
                                  style={{
                                    paddingHorizontal: 10,
                                    paddingVertical: 5,
                                    borderRadius: RADIUS.sm,
                                    backgroundColor: theme.sub,
                                  }}
                                >
                                  <Text style={{ color: theme.text2, fontSize: 12, fontWeight: '600' }}>忽略</Text>
                                </Pressable>
                              </View>
                            ) : null}
                          </View>
                        ))}

                        {(confirmedLc.length > 0 || canLinkOps) && (
                          <GlassSurface theme={theme} blur={false} radius={RADIUS.lg}>
                            <View style={{ padding: 12, gap: 8 }}>
                              <View style={{ flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between', gap: 8 }}>
                                <Text style={{ color: theme.text2, fontSize: 12.5, fontWeight: '700' }}>
                                  关联上下文{confirmedLc.length > 0 ? `（${confirmedLc.length}）` : ''}
                                </Text>
                                <View style={{ flexDirection: 'row', alignItems: 'center', gap: 8 }}>
                                  {!isTerminalLc && unfedCount > 0 && onFeedLinkedContext && online ? (
                                    <Pressable
                                      disabled={linkBusyId === 'feed_all'}
                                      onPress={async () => {
                                        setLinkBusyId('feed_all');
                                        try {
                                          await onFeedLinkedContext('');
                                        } finally {
                                          setLinkBusyId('');
                                        }
                                      }}
                                    >
                                      <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '600' }}>
                                        {feedLcLbl} ({unfedCount})
                                      </Text>
                                    </Pressable>
                                  ) : null}
                                  {onLinkContext && online ? (
                                    <Pressable
                                      onPress={() => {
                                        const next = !linkPickerOpen;
                                        setLinkPickerOpen(next);
                                        if (next && onSearchLinkableContexts && linkCandidates.length === 0) {
                                          setLinkSearching(true);
                                          void onSearchLinkableContexts('', 'all')
                                            .then(res => setLinkCandidates(res || []))
                                            .finally(() => setLinkSearching(false));
                                        }
                                      }}
                                    >
                                      <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '600' }}>
                                        {linkPickerOpen ? '收起' : '+ 关联'}
                                      </Text>
                                    </Pressable>
                                  ) : null}
                                </View>
                              </View>

                              {linkPickerOpen && onLinkContext ? (
                                <View style={{ gap: 6, paddingTop: 2 }}>
                                  <View style={{ flexDirection: 'row', gap: 6 }}>
                                    <TextInput
                                      value={linkQuery}
                                      onChangeText={setLinkQuery}
                                      placeholder="输入云效单号（如 WTFP-2041）或关键词"
                                      placeholderTextColor={theme.text3}
                                      style={{
                                        flex: 1,
                                        height: 34,
                                        borderRadius: RADIUS.sm,
                                        borderWidth: 1,
                                        borderColor: theme.border,
                                        backgroundColor: theme.sub,
                                        color: theme.text1,
                                        paddingHorizontal: 9,
                                        fontSize: 12.5,
                                      }}
                                    />
                                    <Pressable
                                      disabled={linkSearching}
                                      onPress={async () => {
                                        if (!onSearchLinkableContexts) return;
                                        setLinkSearching(true);
                                        try {
                                          const res = await onSearchLinkableContexts(linkQuery.trim(), 'all');
                                          setLinkCandidates(res || []);
                                        } finally {
                                          setLinkSearching(false);
                                        }
                                      }}
                                      style={{
                                        height: 34,
                                        paddingHorizontal: 12,
                                        borderRadius: RADIUS.sm,
                                        backgroundColor: theme.accentSoft,
                                        alignItems: 'center',
                                        justifyContent: 'center',
                                      }}
                                    >
                                      <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '600' }}>
                                        {linkSearching ? '…' : '搜索'}
                                      </Text>
                                    </Pressable>
                                  </View>
                                  {(() => {
                                    const m = linkQuery.trim().match(/\b([A-Za-z][A-Za-z0-9]{1,9}-\d{1,7})\b/);
                                    const directSerial = m ? m[1].toUpperCase() : '';
                                    const alreadyInList =
                                      Boolean(directSerial) &&
                                      linkCandidates.some(
                                        c => String(c.sourceRef || '').toUpperCase() === directSerial,
                                      );
                                    if (!directSerial || alreadyInList) return null;
                                    return (
                                      <View
                                        style={{
                                          flexDirection: 'row',
                                          alignItems: 'center',
                                          justifyContent: 'space-between',
                                          gap: 8,
                                          padding: 8,
                                          borderRadius: RADIUS.sm,
                                          backgroundColor: theme.accentSoft,
                                        }}
                                      >
                                        <Text
                                          style={{ color: theme.accent, fontSize: 12.5, fontWeight: '600', flex: 1 }}
                                          numberOfLines={1}
                                        >
                                          按单号直接关联 {directSerial}
                                        </Text>
                                        <Pressable
                                          disabled={linkBusyId === directSerial}
                                          onPress={async () => {
                                            setLinkBusyId(directSerial);
                                            try {
                                              await onLinkContext({
                                                kind: 'yunxiao',
                                                sourceRef: directSerial,
                                                title: directSerial,
                                              });
                                              setLinkPickerOpen(false);
                                            } finally {
                                              setLinkBusyId('');
                                            }
                                          }}
                                          style={{
                                            paddingHorizontal: 9,
                                            paddingVertical: 4,
                                            borderRadius: RADIUS.sm,
                                            backgroundColor: theme.accent,
                                          }}
                                        >
                                          <Text style={{ color: '#fff', fontSize: 11.5, fontWeight: '600' }}>关联</Text>
                                        </Pressable>
                                      </View>
                                    );
                                  })()}
                                  {linkCandidates.slice(0, 5).map(cand => (
                                    <View
                                      key={cand.id}
                                      style={{
                                        flexDirection: 'row',
                                        alignItems: 'center',
                                        justifyContent: 'space-between',
                                        gap: 8,
                                        padding: 8,
                                        borderRadius: RADIUS.sm,
                                        backgroundColor: theme.sub,
                                      }}
                                    >
                                      <View style={{ flex: 1 }}>
                                        <Text style={{ color: theme.text1, fontSize: 12.5, fontWeight: '600' }} numberOfLines={1}>
                                          [{cand.kind === 'yunxiao' ? '云效' : '钉钉'}] {cand.sourceRef ? `${cand.sourceRef} ` : ''}{cand.title || cand.channel}
                                        </Text>
                                        {cand.summary ? (
                                          <Text style={{ color: theme.text3, fontSize: 11.5 }} numberOfLines={1}>
                                            {cand.summary}
                                          </Text>
                                        ) : null}
                                      </View>
                                      <Pressable
                                        disabled={linkBusyId === cand.id}
                                        onPress={async () => {
                                          setLinkBusyId(cand.id);
                                          try {
                                            await onLinkContext(cand);
                                            setLinkPickerOpen(false);
                                          } finally {
                                            setLinkBusyId('');
                                          }
                                        }}
                                        style={{
                                          paddingHorizontal: 9,
                                          paddingVertical: 4,
                                          borderRadius: RADIUS.sm,
                                          backgroundColor: theme.accent,
                                        }}
                                      >
                                        <Text style={{ color: '#fff', fontSize: 11.5, fontWeight: '600' }}>关联</Text>
                                      </Pressable>
                                    </View>
                                  ))}
                                </View>
                              ) : null}

                              {confirmedLc.length > 0 &&
                                confirmedLc.map(lc => (
                                  <View
                                    key={lc.id}
                                    style={{
                                      padding: 9,
                                      borderRadius: RADIUS.md,
                                      backgroundColor: theme.sub,
                                      gap: 4,
                                    }}
                                  >
                                    <Pressable onPress={() => openLinkedContextInspect(lc)} style={{ gap: 4 }}>
                                      <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                                        <Text style={{ color: theme.accent, fontSize: 11, fontWeight: '700' }}>
                                          {lc.kind === 'yunxiao' ? '云效' : '钉钉'}
                                        </Text>
                                        <Text style={{ color: theme.text1, fontSize: 12.5, fontWeight: '600', flex: 1 }} numberOfLines={1}>
                                          {lc.kind === 'yunxiao'
                                            ? `${lc.sourceRef ? `${lc.sourceRef} ` : ''}${lc.title || ''}`
                                            : lc.title || lc.channel || '钉钉消息'}
                                        </Text>
                                        {lc.remoteStatus ? (
                                          <Text style={{ color: theme.text3, fontSize: 11 }}>{lc.remoteStatus}</Text>
                                        ) : null}
                                      </View>
                                      {cleanLcDisplayText(lc.summary || lc.detail) ? (
                                        <Text style={{ color: theme.text2, fontSize: 12 }} numberOfLines={2}>
                                          {cleanLcDisplayText(lc.summary || lc.detail)}
                                        </Text>
                                      ) : null}
                                    </Pressable>
                                    <View style={{ flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between', marginTop: 2 }}>
                                      <Text style={{ color: theme.text3, fontSize: 11 }}>
                                        {[lc.author, lc.occurredAt].filter(Boolean).join(' · ')}
                                      </Text>
                                      <View style={{ flexDirection: 'row', alignItems: 'center', gap: 10 }}>
                                        {lc.fedToAgentAt ? (
                                          <Text style={{ color: theme.ok, fontSize: 11, fontWeight: '600' }}>✓ 已同步</Text>
                                        ) : !isTerminalLc && onFeedLinkedContext && online ? (
                                          <Pressable
                                            disabled={linkBusyId === lc.id}
                                            onPress={async () => {
                                              setLinkBusyId(lc.id);
                                              try {
                                                await onFeedLinkedContext(lc.id);
                                              } finally {
                                                setLinkBusyId('');
                                              }
                                            }}
                                          >
                                            <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '600' }}>{feedLcLbl}</Text>
                                          </Pressable>
                                        ) : null}
                                        {onResolveLinkedContext && online ? (
                                          <Pressable
                                            disabled={linkBusyId === lc.id}
                                            onPress={async () => {
                                              setLinkBusyId(lc.id);
                                              try {
                                                await onResolveLinkedContext(lc.id, 'unlink');
                                              } finally {
                                                setLinkBusyId('');
                                              }
                                            }}
                                          >
                                            <Text style={{ color: theme.text3, fontSize: 11.5 }}>取消</Text>
                                          </Pressable>
                                        ) : null}
                                      </View>
                                    </View>
                                  </View>
                                ))}
                            </View>
                          </GlassSurface>
                        )}
                      </View>
                    );
                  })()}

                  {/* Aligned 2-column Key-Value Attributes Grid Card */}
                  <GlassSurface theme={theme} blur={false} radius={RADIUS.lg}>
                    <View style={styles.attrPanel}>
                      <View style={styles.attrKvGrid}>
                        {canAssignee ? (
                          <Pressable
                            disabled={!online || savingAttr}
                            onPress={() => setAttrSheetMode('assignee')}
                            style={[styles.attrKvCell, { backgroundColor: theme.sub }]}
                          >
                            <Text style={[styles.attrKey, { color: theme.text3 }]}>处理人</Text>
                            <View style={styles.attrKvValRow}>
                              <Text style={[styles.attrVal, { color: theme.text1 }]} numberOfLines={1}>
                                {task.sourceAssignee || '未指定'}
                              </Text>
                              <Ionicons name="chevron-down" size={11.5} color={theme.text3} />
                            </View>
                          </Pressable>
                        ) : task.sourceAssignee ? (
                          <View style={[styles.attrKvCell, { backgroundColor: theme.sub }]}>
                            <Text style={[styles.attrKey, { color: theme.text3 }]}>处理人</Text>
                            <Text style={[styles.attrVal, { color: theme.text1 }]} numberOfLines={1}>
                              {task.sourceAssignee}
                            </Text>
                          </View>
                        ) : null}

                        {canStatus ? (
                          <Pressable
                            disabled={!online || savingAttr}
                            onPress={() => setAttrSheetMode('status')}
                            style={[styles.attrKvCell, { backgroundColor: theme.sub }]}
                          >
                            <Text style={[styles.attrKey, { color: theme.text3 }]}>状态</Text>
                            <View style={styles.attrKvValRow}>
                              <Text style={[styles.attrVal, { color: theme.text1 }]} numberOfLines={1}>
                                {formatSourceStatus(task.sourceStatus, task)}
                              </Text>
                              <Ionicons name="chevron-down" size={11.5} color={theme.text3} />
                            </View>
                          </Pressable>
                        ) : task.sourceStatus ? (
                          <View style={[styles.attrKvCell, { backgroundColor: theme.sub }]}>
                            <Text style={[styles.attrKey, { color: theme.text3 }]}>状态</Text>
                            <Text style={[styles.attrVal, { color: theme.text1 }]} numberOfLines={1}>
                              {formatSourceStatus(task.sourceStatus, task)}
                            </Text>
                          </View>
                        ) : null}

                        {canPrio && (
                          <Pressable
                            disabled={!canMutate || savingAttr}
                            onPress={() => setAttrSheetMode('priority')}
                            style={[
                              styles.attrKvCell,
                              { backgroundColor: prioKey === 'muted' ? theme.sub : prioTone.bg },
                            ]}
                          >
                            <Text style={[styles.attrKey, { color: theme.text3 }]}>优先级</Text>
                            <View style={styles.attrKvValRow}>
                              <Text style={[styles.attrVal, { color: prioTone.fg }]} numberOfLines={1}>
                                {priorityLabel(task.priority)}
                              </Text>
                              <Ionicons name="chevron-down" size={11.5} color={prioTone.fg} />
                            </View>
                          </Pressable>
                        )}

                        {canDue && (
                          <Pressable
                            disabled={!canMutate || savingAttr}
                            onPress={() => setAttrSheetMode('due')}
                            style={[
                              styles.attrKvCell,
                              {
                                backgroundColor:
                                  dueBadge?.tone === 'err'
                                    ? theme.errSoft
                                    : dueBadge?.tone === 'warn'
                                      ? theme.warnSoft
                                      : theme.sub,
                              },
                            ]}
                          >
                            <View style={styles.attrKvHeadRow}>
                              <Text style={[styles.attrKey, { color: theme.text3 }]}>
                                {dateChip?.isMultiDay ? '起止日期' : '截止日期'}
                              </Text>
                              {dueBadge?.tone === 'err' && onPostponeTask ? (
                                <Pressable
                                  disabled={!canMutate || savingAttr}
                                  hitSlop={6}
                                  onPress={e => {
                                    e.stopPropagation();
                                    Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light).catch(() => {});
                                    void onPostponeTask();
                                  }}
                                >
                                  <Text style={{ color: theme.err, fontSize: 10.5, fontWeight: '700' }}>
                                    顺延
                                  </Text>
                                </Pressable>
                              ) : null}
                            </View>
                            <View style={styles.attrKvValRow}>
                              <Text
                                style={[
                                  styles.attrVal,
                                  {
                                    color:
                                      dueBadge?.tone === 'err'
                                        ? theme.err
                                        : dueBadge?.tone === 'warn'
                                          ? theme.warn
                                          : dateChip?.isMultiDay
                                            ? theme.accent
                                            : theme.text1,
                                  },
                                ]}
                                numberOfLines={1}
                              >
                                {dateChip?.isMultiDay
                                  ? dateChip.label
                                  : (dueBadge?.label || task.due || '未设置')
                                      .replace(/^截止\s+/, '')
                                      .replace(/\s*截止$/, '')}
                              </Text>
                              <Ionicons name="chevron-down" size={11.5} color={theme.text3} />
                            </View>
                          </Pressable>
                        )}

                        {task.startAt && !dateChip?.isMultiDay ? (
                          <Pressable
                            disabled={!canDue || !canMutate || savingAttr}
                            onPress={() => canDue && setAttrSheetMode('due')}
                            style={[styles.attrKvCell, { backgroundColor: theme.sub }]}
                          >
                            <Text style={[styles.attrKey, { color: theme.text3 }]}>开始日期</Text>
                            <View style={styles.attrKvValRow}>
                              <Text style={[styles.attrVal, { color: theme.text1 }]} numberOfLines={1}>
                                {task.startAt}
                              </Text>
                              {canDue ? <Ionicons name="chevron-down" size={11.5} color={theme.text3} /> : null}
                            </View>
                          </Pressable>
                        ) : null}

                        {canProg && (
                          <Pressable
                            disabled={!canMutate || savingAttr}
                            onPress={() => setAttrSheetMode('progress')}
                            style={[styles.attrKvCell, { backgroundColor: theme.sub }]}
                          >
                            <Text style={[styles.attrKey, { color: theme.text3 }]}>完成进度</Text>
                            <View style={styles.attrKvValRow}>
                              <Text style={[styles.attrVal, { color: theme.accent }]} numberOfLines={1}>
                                {Number(task.progress) || 0}%
                              </Text>
                              <Ionicons name="chevron-down" size={11.5} color={theme.text3} />
                            </View>
                          </Pressable>
                        )}
                      </View>

                      {/* Tags row (editable or read-only) */}
                      {(canTags || (task.tags && task.tags.length > 0)) && (
                        <View style={[styles.tagsRow, { borderTopColor: theme.border }]}>
                          <Text style={[styles.attrKey, { color: theme.text3 }]}>标签</Text>
                          <View style={{ flexDirection: 'row', flexWrap: 'wrap', gap: 6, flex: 1 }}>
                            {(task.tags || []).map(tag => (
                              <Pressable
                                key={tag}
                                disabled={!canTags || !canMutate || savingAttr}
                                onPress={() => canTags && setAttrSheetMode('tags')}
                                style={[
                                  styles.tagChip,
                                  { backgroundColor: theme.accentSoft },
                                ]}
                              >
                                <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '600' }}>
                                  #{tag}
                                </Text>
                              </Pressable>
                            ))}
                            {canTags && (
                              <Pressable
                                disabled={!canMutate || savingAttr}
                                onPress={() => setAttrSheetMode('tags')}
                                style={[styles.tagChip, { backgroundColor: theme.sub }]}
                              >
                                <Ionicons name="add" size={12} color={theme.text2} />
                                <Text style={{ color: theme.text2, fontSize: 11.5, fontWeight: '600' }}>
                                  {task.tags && task.tags.length > 0 ? '编辑' : '添加标签'}
                                </Text>
                              </Pressable>
                            )}
                          </View>
                        </View>
                      )}

                      {/* Read-only requester / created time metadata */}
                      {(task.sourceRequester || task.sourceCreatedAt) && (
                        <View style={[styles.subMetaRow, { borderTopColor: theme.border }]}>
                          <Text style={{ color: theme.text3, fontSize: 11.5 }} numberOfLines={1}>
                            {[
                              task.sourceRequester ? `提出人 ${task.sourceRequester}` : '',
                              task.sourceCreatedAt ? `创建于 ${task.sourceCreatedAt}` : '',
                            ]
                              .filter(Boolean)
                              .join(' · ')}
                          </Text>
                        </View>
                      )}
                    </View>
                  </GlassSurface>

                  {!hasDingTalkStructuredFields && (
                    task.description ? (
                      <View style={[styles.canvasBodyDivider, { borderTopColor: theme.border }]}>
                        <MarkdownView theme={theme} content={task.description} taskId={task.id} baseDir={taskBaseDir} />
                      </View>
                    ) : visibleExtraFields.length === 0 ? (
                      <Text style={{ color: theme.text3, fontSize: 13 }}>暂无详细需求描述</Text>
                    ) : null
                  )}

                  {task.extraNotes ? (
                    <View style={[styles.extraNotesBox, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                      <Text style={{ color: theme.text3, fontSize: 11.5, fontWeight: '700' }}>补充备注</Text>
                      <MarkdownView theme={theme} content={task.extraNotes} compact taskId={task.id} baseDir={taskBaseDir} />
                    </View>
                  ) : null}

                  {visibleExtraFields.length > 0 && (
                    <View style={[styles.extraFieldsBox, { borderTopColor: theme.border }]}>
                      {visibleExtraFields.map((f, idx) => (
                        <View key={`${f.k}_${idx}`} style={styles.extraFieldItem}>
                          <Text style={{ color: theme.text3, fontSize: 11.5, fontWeight: '700' }}>{f.k}</Text>
                          <MarkdownView theme={theme} content={f.v} compact taskId={task.id} baseDir={taskBaseDir} />
                        </View>
                      ))}
                    </View>
                  )}

                  {task.splitReviewed && !(task.splitChildren && task.splitChildren.length > 0) && (
                    <Pressable
                      onPress={aiSplitEnabled ? onOpenSplit : undefined}
                      disabled={!online || !aiSplitEnabled}
                      style={[
                        styles.splitReviewedBar,
                        { backgroundColor: theme.okSoft, borderColor: theme.okBorder },
                      ]}
                    >
                      <Ionicons name="checkmark-circle-outline" size={14} color={theme.ok} />
                      <Text style={{ flex: 1, color: theme.ok, fontSize: 12, fontWeight: '600' }}>
                        已评估不拆{task.splitReviewNote ? ` · ${task.splitReviewNote}` : ''}
                      </Text>
                      {aiSplitEnabled && (
                        <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '600' }}>管理</Text>
                      )}
                    </Pressable>
                  )}
                </View>

                {/* Split Children Collaboration Tracker */}
                {(!Array.isArray(task.splitChildren) || task.splitChildren.length === 0) &&
                  task.source === 'yunxiao' &&
                  Boolean(task.externalId) &&
                  !task.isSplitChild &&
                  Boolean(onSyncSplitChildren) && (
                    <GlassSurface theme={theme} strong blur={false} radius={RADIUS.lg}>
                      <View style={styles.cardInner}>
                        <View style={styles.splitHeadRow}>
                          <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6, flex: 1 }}>
                            <Ionicons name="git-branch-outline" size={14.5} color={theme.accent} />
                            <Text style={[styles.secLbl, { color: theme.text2 }]}>拆分子单</Text>
                          </View>
                          <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                            <Pressable
                              disabled={!online || syncingSplit}
                              hitSlop={6}
                              onPress={onSyncSplitChildren}
                              style={[styles.splitMiniBtn, { backgroundColor: theme.sub, borderColor: theme.border }]}
                            >
                              <Ionicons name="sync-outline" size={12} color={theme.text2} />
                              <Text style={{ color: theme.text2, fontSize: 11, fontWeight: '600' }}>
                                {syncingSplit ? '同步中' : '同步云效子单'}
                              </Text>
                            </Pressable>
                            {aiSplitEnabled && (
                              <Pressable
                                disabled={!online}
                                hitSlop={6}
                                onPress={onOpenSplit}
                                style={[styles.splitMiniBtn, { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder }]}
                              >
                                <Ionicons name="sparkles-outline" size={12} color={theme.accent} />
                                <Text style={{ color: theme.accent, fontSize: 11, fontWeight: '700' }}>AI 拆单</Text>
                              </Pressable>
                            )}
                          </View>
                        </View>
                      </View>
                    </GlassSurface>
                  )}

                {Array.isArray(task.splitChildren) && task.splitChildren.length > 0 && (() => {
                  const list = task.splitChildren!;
                  const yxCount = list.filter(c => c.yunxiaoId).length;
                  const canSyncYx = task.source === 'yunxiao' && Boolean(task.externalId) && Boolean(onSyncSplitChildren);
                  const doneCount = list.filter(c =>
                    /完成|已关闭|已修复|done|closed/i.test(String(c.yunxiaoStatus || '')),
                  ).length;
                  return (
                    <GlassSurface theme={theme} strong blur={false} radius={RADIUS.lg}>
                      <View style={styles.cardInner}>
                        <View style={styles.splitHeadRow}>
                          <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6, flex: 1 }}>
                            <Ionicons name="git-branch-outline" size={14.5} color={theme.accent} />
                            <Text style={[styles.secLbl, { color: theme.text2 }]}>
                              已拆分子单 ({doneCount}/{list.length})
                            </Text>
                          </View>
                          <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                            {(yxCount > 0 || canSyncYx) && (
                              <Pressable
                                disabled={!online || refreshingSplit || syncingSplit}
                                hitSlop={6}
                                onPress={yxCount > 0 ? onRefreshSplitChildren : onSyncSplitChildren}
                                style={[styles.splitMiniBtn, { backgroundColor: theme.sub, borderColor: theme.border }]}
                              >
                                <Ionicons name="refresh-outline" size={12} color={theme.text2} />
                                <Text style={{ color: theme.text2, fontSize: 11, fontWeight: '600' }}>
                                  {refreshingSplit || syncingSplit ? '同步中' : (yxCount > 0 ? '刷新' : '同步云效')}
                                </Text>
                              </Pressable>
                            )}
                            {aiSplitEnabled && (
                              <Pressable
                                disabled={!online}
                                hitSlop={6}
                                onPress={onOpenSplit}
                                style={[styles.splitMiniBtn, { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder }]}
                              >
                                <Ionicons name="sparkles-outline" size={12} color={theme.accent} />
                                <Text style={{ color: theme.accent, fontSize: 11, fontWeight: '700' }}>继续拆</Text>
                              </Pressable>
                            )}
                          </View>
                        </View>

                        <View style={{ gap: 8 }}>
                          {list.map(ch => {
                            const rm = splitRoleMeta(ch.role, splitRoleOptions);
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
                                        if (ch.yunxiaoUrl) openSafeExternalUrl(ch.yunxiaoUrl);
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
                                      hitSlop={6}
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
                  <GlassSurface theme={theme} blur={false} radius={RADIUS.lg}>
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
                                baseDir={taskBaseDir}
                                compact
                              />
                            );
                          }
                          if (!attPath) return null;
                          return (
                            <Pressable
                              key={att.id || `att_${idx}`}
                              onPress={() => openFilePreview(attPath, { title: att.name, taskId: task.id, baseDir: taskBaseDir })}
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
                                baseDir={taskBaseDir}
                                compact
                              />
                            );
                          }
                          const target = sm.localPath || (sm.id ? `source-media:${sm.id}` : sm.remoteUrl || '');
                          if (!target) return null;
                          const isHtml = isHtmlExt(ext);
                          return (
                            <Pressable
                              key={sm.id || `sm_${idx}`}
                              onPress={() => openFilePreview(target, { title: sm.name || '来源文件', taskId: task.id, baseDir: taskBaseDir })}
                              style={[styles.fileRow, { backgroundColor: theme.sub, borderColor: theme.border }]}
                            >
                              <Ionicons
                                name={isHtml ? 'globe-outline' : 'document-text-outline'}
                                size={16}
                                color={isHtml ? theme.ok : theme.accent}
                              />
                              <Text style={{ color: theme.text1, fontSize: 13, fontWeight: '600', flex: 1 }} numberOfLines={1}>
                                {sm.name || (target.startsWith('source-media:') ? '来源文件' : target)}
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
                  <GlassSurface theme={theme} blur={false} radius={RADIUS.lg}>
                    <View style={styles.cardInner}>
                      <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                        <Ionicons name="code-slash-outline" size={15} color={theme.accent} />
                        <Text style={[styles.secLbl, { color: theme.text3 }]}>
                          涉及文件（{task.files.length} · 点击预览）
                        </Text>
                      </View>
                      <View style={{ gap: 6 }}>
                        {task.files.slice(0, 24).map((f, idx) => {
                          const filePath = String(f?.path || f?.name || '').trim();
                          if (!filePath) return null;
                          const isHtml = isHtmlExt(extractExt(filePath));
                          const addTxt = f?.add
                            ? String(f.add).trim()
                            : (typeof f?.added === 'number' && f.added > 0 ? `+${f.added}` : '');
                          const delTxt = f?.del
                            ? String(f.del).trim()
                            : (typeof f?.deleted === 'number' && f.deleted > 0 ? `-${f.deleted}` : '');
                          const statTxt = [addTxt, delTxt].filter(Boolean).join(' / ');
                          return (
                            <Pressable
                              key={`${filePath}_${idx}`}
                              onPress={() => openFilePreview(filePath, { taskId: task.id, baseDir: taskBaseDir })}
                              style={[styles.fileRow, { backgroundColor: theme.sub, borderColor: theme.border }]}
                            >
                              <Ionicons
                                name={isHtml ? 'globe-outline' : 'document-text-outline'}
                                size={14}
                                color={isHtml ? theme.ok : theme.accent}
                              />
                              <Text style={{ color: theme.text1, fontSize: 12.5, flex: 1 }} numberOfLines={1}>
                                {filePath}
                              </Text>
                              {statTxt ? (
                                <Text style={{ fontSize: 11, fontWeight: '600', color: theme.text3 }}>
                                  {statTxt}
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
                {(task.summary || task.verifyResult || task.caveats || effectiveLatestProgress) && (
                  <View style={styles.readingCanvas}>
                    <View style={[styles.canvasSecHead, { borderBottomColor: theme.border }]}>
                      <Ionicons name="sparkles-outline" size={14} color={theme.accent} />
                      <Text style={[styles.secLbl, { color: theme.text3 }]}>
                        {task.summary ? '交付摘要' : '最新进展'}
                      </Text>
                    </View>
                    {task.summary ? (
                      <MarkdownView theme={theme} content={task.summary} taskId={task.id} baseDir={taskBaseDir} />
                    ) : effectiveLatestProgress ? (
                      <MarkdownView theme={theme} content={effectiveLatestProgress} taskId={task.id} baseDir={taskBaseDir} />
                    ) : null}
                    {task.verifyResult ? (
                      <View style={[styles.subSec, { borderTopColor: theme.border }]}>
                        <Text style={[styles.subSecLbl, { color: theme.ok }]}>验证结果</Text>
                        <MarkdownView theme={theme} content={task.verifyResult} compact taskId={task.id} baseDir={taskBaseDir} />
                      </View>
                    ) : null}
                    {task.caveats ? (
                      <View style={[styles.subSec, { borderTopColor: theme.border }]}>
                        <Text style={[styles.subSecLbl, { color: theme.warn }]}>注意事项</Text>
                        <MarkdownView theme={theme} content={task.caveats} compact taskId={task.id} baseDir={taskBaseDir} />
                      </View>
                    ) : null}
                  </View>
                )}

                {task.lastError ? (
                  <GlassSurface theme={theme} blur={false} radius={RADIUS.lg} style={{ borderColor: theme.errBorder }}>
                    <View style={styles.cardInner}>
                      <Text style={[styles.subSecLbl, { color: theme.err }]}>最近异常</Text>
                      <MarkdownView theme={theme} content={task.lastError} compact taskId={task.id} baseDir={taskBaseDir} />
                    </View>
                  </GlassSurface>
                ) : null}
              </>
            )}

            {/* TAB 3: 评论与备注（支持新增、回复、编辑、删除） */}
            {activeTab === 'comments' && (
              <View style={styles.readingCanvas}>
                <View style={[styles.canvasSecHead, { borderBottomColor: theme.border }]}>
                  <Ionicons name="chatbubbles-outline" size={14} color={theme.accent} />
                  <Text style={[styles.secLbl, { color: theme.text3, flex: 1 }]}>
                    评论与备注（{commentsCount}）
                  </Text>
                  {onFetchTaskMeta ? (
                    <Pressable
                      disabled={!online || loadingMeta}
                      hitSlop={6}
                      onPress={() => void onFetchTaskMeta(task.id, true)}
                      style={[
                        styles.splitMiniBtn,
                        { backgroundColor: theme.sub, borderColor: theme.border, opacity: online ? 1 : 0.45 },
                      ]}
                    >
                      <Ionicons name="refresh-outline" size={12} color={theme.text2} />
                      <Text style={{ color: theme.text2, fontSize: 11, fontWeight: '600' }}>
                        {loadingMeta ? '刷新中' : '刷新'}
                      </Text>
                    </Pressable>
                  ) : null}
                </View>

                {/* Inline Comment Composer */}
                {onAddComment && (
                  <GlassSurface theme={theme} strong blur={false} radius={RADIUS.lg}>
                    <View style={styles.commentComposer}>
                      {replyTarget ? (
                        <View
                          style={[
                            styles.replyBanner,
                            { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder },
                          ]}
                        >
                          <Text style={{ flex: 1, color: theme.accent, fontSize: 12 }} numberOfLines={1}>
                            回复 @{replyTarget.author}：{replyTarget.snippet}
                          </Text>
                          <Pressable onPress={() => setReplyTarget(null)} hitSlop={8}>
                            <Ionicons name="close" size={15} color={theme.accent} />
                          </Pressable>
                        </View>
                      ) : null}
                      <TextInput
                        ref={commentInputRef}
                        style={[
                          styles.commentTextInput,
                          { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 },
                        ]}
                        value={commentInput}
                        onChangeText={setCommentInput}
                        placeholder="写一条评论或进展备注…"
                        placeholderTextColor={theme.text3}
                        editable={online && !commentSubmitting}
                        multiline
                        textAlignVertical="top"
                      />
                      <View style={styles.commentComposerFoot}>
                        <Text style={{ color: theme.text3, fontSize: 11.5 }}>
                          {task.source === 'yunxiao'
                            ? '将同步到云效评论'
                            : task.source === 'dida365' && Boolean(taskMeta?.supportsStatus)
                              ? '将同步到滴答评论'
                              : '保存至任务备注'}
                        </Text>
                        <GlassButton
                          theme={theme}
                          variant="primary"
                          size="sm"
                          icon="send-outline"
                          label={commentSubmitting ? '发送中…' : '发布评论'}
                          disabled={!online || commentSubmitting || !commentInput.trim()}
                          onPress={() => void handleSubmitComment()}
                        />
                      </View>
                    </View>
                  </GlassSurface>
                )}

                {orderedComments.length === 0 ? (
                  <View style={styles.emptyCommentsBox}>
                    <Ionicons name="chatbubble-outline" size={24} color={theme.text3} />
                    <Text style={{ color: theme.text3, fontSize: 13 }}>暂无评论，可在上方添加第一条记录</Text>
                  </View>
                ) : (
                  <View style={{ gap: 12 }}>
                    {orderedComments.map((cm, idx) => {
                      const cid = cm.id || '';
                      const isEditing = Boolean(cid && editingCommentId === cid);
                      const isYunxiaoCmt = cm.source === 'yunxiao';
                      const canModify = Boolean(
                        cid && !isYunxiaoCmt && (cm.isMine || cm.source === 'local' || !cm.source),
                      );
                      const srcTag =
                        cm.source === 'yunxiao'
                          ? '云效'
                          : cm.source === 'dida365'
                            ? '滴答'
                            : cm.source === 'local'
                              ? '本地'
                              : '';
                      return (
                        <View
                          key={cid || `cmt_${idx}`}
                          style={[
                            styles.commentItem,
                            idx > 0 && {
                              borderTopColor: theme.border,
                              borderTopWidth: StyleSheet.hairlineWidth,
                              paddingTop: 12,
                            },
                          ]}
                        >
                          <View style={styles.commentHead}>
                            <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6, flex: 1 }}>
                              <Text style={{ color: theme.text2, fontSize: 12.5, fontWeight: '700' }}>
                                {cm.author || '记录'}
                              </Text>
                              {cm.isMine && (cm.author || '').trim() !== '我' ? (
                                <View style={[styles.commentBadge, { backgroundColor: theme.accentSoft }]}>
                                  <Text style={{ color: theme.accent, fontSize: 10, fontWeight: '700' }}>我</Text>
                                </View>
                              ) : null}
                              {srcTag ? (
                                <View style={[styles.commentBadge, { backgroundColor: theme.sub }]}>
                                  <Text style={{ color: theme.text3, fontSize: 10, fontWeight: '600' }}>{srcTag}</Text>
                                </View>
                              ) : null}
                              {cm.edited ? (
                                <Text style={{ color: theme.text3, fontSize: 10.5 }}>已编辑</Text>
                              ) : null}
                            </View>
                            {cm.createdAt ? (
                              <Text style={{ color: theme.text3, fontSize: 11 }}>{cm.createdAt}</Text>
                            ) : null}
                          </View>

                          {cm.replyToAuthor ? (
                            <Text style={{ color: theme.text3, fontSize: 11.5, marginBottom: 4 }}>
                              回复 @{cm.replyToAuthor}
                            </Text>
                          ) : null}

                          {isEditing ? (
                            <View style={{ gap: 8, marginTop: 4 }}>
                              <TextInput
                                style={[
                                  styles.commentTextInput,
                                  { backgroundColor: theme.sub, borderColor: theme.accentBorder, color: theme.text1 },
                                ]}
                                value={editingCommentText}
                                onChangeText={setEditingCommentText}
                                multiline
                                textAlignVertical="top"
                              />
                              <View style={{ flexDirection: 'row', justifyContent: 'flex-end', gap: 8 }}>
                                <GlassButton
                                  theme={theme}
                                  variant="glass"
                                  size="sm"
                                  label="取消"
                                  onPress={() => {
                                    setEditingCommentId(null);
                                    setEditingCommentText('');
                                  }}
                                />
                                <GlassButton
                                  theme={theme}
                                  variant="primary"
                                  size="sm"
                                  label={savingCommentEdit ? '保存中…' : '保存'}
                                  disabled={!editingCommentText.trim() || savingCommentEdit}
                                  onPress={() => void handleSaveCommentEdit()}
                                />
                              </View>
                            </View>
                          ) : (
                            <>
                              <MarkdownView theme={theme} content={cm.content} compact taskId={task.id} baseDir={taskBaseDir} />
                              {(onAddComment || (isYunxiaoCmt && cm.isMine && task.sourceUrl) || (canModify && (onEditComment || onDeleteComment))) && (
                                <View style={[styles.commentActions, !online && { opacity: 0.4 }]}>
                                  {onAddComment && (
                                    <Pressable
                                      disabled={!online}
                                      onPress={() => {
                                        setReplyTarget({
                                          id: cid || undefined,
                                          author: cm.author || '记录',
                                          snippet: cm.content.replace(/\s+/g, ' ').slice(0, 40),
                                        });
                                        scrollRef.current?.scrollTo({ y: 0, animated: true });
                                        scheduleUiTimer(() => commentInputRef.current?.focus(), 120);
                                      }}
                                      hitSlop={6}
                                    >
                                      <Text style={{ color: theme.text3, fontSize: 11.5, fontWeight: '600' }}>回复</Text>
                                    </Pressable>
                                  )}
                                  {isYunxiaoCmt && cm.isMine && task.sourceUrl ? (
                                    <Pressable
                                      onPress={() => void openSafeExternalUrl(task.sourceUrl)}
                                      hitSlop={6}
                                    >
                                      <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '600' }}>
                                        云效网页修改 ↗
                                      </Text>
                                    </Pressable>
                                  ) : null}
                                  {canModify && onEditComment && (
                                    <Pressable
                                      disabled={!online}
                                      onPress={() => {
                                        setEditingCommentId(cid);
                                        setEditingCommentText(cm.content);
                                      }}
                                      hitSlop={6}
                                    >
                                      <Text style={{ color: theme.text3, fontSize: 11.5, fontWeight: '600' }}>编辑</Text>
                                    </Pressable>
                                  )}
                                  {canModify && onDeleteComment && (
                                    <Pressable
                                      disabled={!online}
                                      onPress={() => {
                                        Alert.alert('删除评论', '确定删除这条评论吗？', [
                                          { text: '取消', style: 'cancel' },
                                          {
                                            text: '删除',
                                            style: 'destructive',
                                            onPress: () => void onDeleteComment(cid),
                                          },
                                        ]);
                                      }}
                                      hitSlop={6}
                                    >
                                      <Text style={{ color: theme.err, fontSize: 11.5, fontWeight: '600' }}>删除</Text>
                                    </Pressable>
                                  )}
                                </View>
                              )}
                            </>
                          )}
                        </View>
                      );
                    })}
                  </View>
                )}
              </View>
            )}

            {/* TAB 4: 智能体工作台（全宽通栏） */}
            {activeTab === 'agent' && (
              <View style={styles.readingCanvas}>
                <AgentWorkbenchCard
                  theme={theme}
                  steps={task.steps || []}
                  screenText={screenText || task.liveScreen || ''}
                  loadingScreen={loadingScreen}
                  isRunning={isRunning}
                  lastScreenUpdatedAt={lastScreenUpdatedAt}
                  taskId={task.id}
                  remoteScreenOffline={remoteScreenOffline}
                  remoteOwnerOnline={Boolean(
                    remoteScreenOffline &&
                      task.ownerHostId &&
                      spacePeers.some(
                        p =>
                          p.hostId.trim().toLowerCase() === task.ownerHostId!.trim().toLowerCase() &&
                          p.online,
                      ),
                  )}
                  remoteScreenError={remoteScreenError}
                  onRequestTerminal={onLoadScreen}
                  tab={workbenchTab}
                  onTabChange={handleWorkbenchTabChange}
                  termMode={termMode}
                  onTermModeChange={setTermMode}
                  paused={Boolean(isRunning && workbenchTab === 'term' && !isNearBottom)}
                  onPausedUpdate={handlePausedTerminalUpdate}
                  onResumeLive={handleResumeLive}
                />
              </View>
            )}
          </Animated.View>
        </ScrollView>
        {activeTab === 'agent' && !isNearBottom && (
          <Pressable
            accessibilityLabel="回到底部"
            onPress={() => {
              Haptics.selectionAsync().catch(() => {});
              scrollToBottomSafely(true);
            }}
            style={({ pressed }) => [
              styles.jumpBottomPill,
              {
                backgroundColor: hasUnreadLiveOutput ? theme.accent : theme.glassBgStrong,
                borderColor: hasUnreadLiveOutput ? theme.accent : theme.glassBorder,
                opacity: pressed ? 0.8 : 0.96,
              },
            ]}
          >
            <Ionicons
              name="arrow-down"
              size={13}
              color={hasUnreadLiveOutput ? '#fff' : theme.accent}
            />
            <Text
              style={{
                color: hasUnreadLiveOutput ? '#fff' : theme.text1,
                fontSize: 11.5,
                fontWeight: '700',
              }}
            >
              {hasUnreadLiveOutput ? '有新输出 · 回到底部' : '回到底部'}
            </Text>
          </Pressable>
        )}
        </>
        )}
      </View>

      {/* Floating Liquid Glass Composer (hidden on Comments tab or terminal done/cancelled tasks) */}
      {activeTab !== 'comments' && task.st !== 'done' && task.st !== 'cancelled' && (
      <View style={[styles.composerWrap, { borderTopColor: theme.border }]}>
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
                    {
                      backgroundColor: sendMode === 'queue' ? theme.accentSoft : theme.sub,
                      borderColor: sendMode === 'queue' ? theme.accentBorder : theme.border,
                    },
                  ]}
                  onPress={() => setSendMode('queue')}
                >
                  <Text style={{ color: sendMode === 'queue' ? theme.accent : theme.text2, fontSize: 12, fontWeight: '600' }}>
                    排队等待本轮结束
                  </Text>
                </Pressable>
                <Pressable
                  style={[
                    styles.modeChip,
                    {
                      backgroundColor: sendMode === 'steer' ? theme.warnSoft : theme.sub,
                      borderColor: sendMode === 'steer' ? theme.warnBorder : theme.border,
                    },
                  ]}
                  onPress={() => setSendMode('steer')}
                >
                  <Text style={{ color: sendMode === 'steer' ? theme.warn : theme.text2, fontSize: 12, fontWeight: '600' }}>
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
                ref={composerInputRef}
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
      )}

      {/* Attribute Editor / More Actions Bottom Sheet */}
      <TaskAttributeSheet
        mode={attrSheetMode}
        theme={theme}
        task={task}
        meta={taskMeta}
        loadingMeta={loadingMeta}
        saving={savingAttr}
        online={online}
        canMutate={canMutate}
        currentUserId={currentUserId}
        currentUserName={currentUserName}
        aiSplitEnabled={aiSplitEnabled}
        onClose={() => setAttrSheetMode(null)}
        onSavePatch={handleSaveAttrPatch}
        onOpenDingTalkReply={() => setDtReplyOpen(true)}
        onOpenSplit={onOpenSplit}
        onCloseTask={onCloseTask}
        onTogglePin={async () => {
          if (onTogglePin) await onTogglePin();
        }}
        onToggleStar={
          onToggleStar
            ? async () => {
                await onToggleStar();
              }
            : undefined
        }
        onToggleShelve={async () => {
          if (onToggleShelve) await onToggleShelve();
        }}
        onReopenTask={async () => {
          if (onReopenTask) await onReopenTask();
        }}
        onArchiveTask={async () => {
          if (onArchiveTask) await onArchiveTask();
        }}
        onRefreshMeta={async () => {
          if (onFetchTaskMeta) await onFetchTaskMeta(task.id, true);
        }}
        onSwitchMode={next => setAttrSheetMode(next)}
      />

      {/* DingTalk Reply Sheet */}
      {onLoadDingTalkContext &&
        onLoadDingTalkDirectory &&
        onSearchDingTalkGroups &&
        onLoadDingTalkGroupMembers &&
        onPolishDingTalkReply &&
        onSendDingTalkReply && (
          <DingTalkReplySheet
            visible={dtReplyOpen}
            theme={theme}
            task={task}
            online={online}
            dwsReady={dwsReady}
            onClose={() => setDtReplyOpen(false)}
            onLoadContext={onLoadDingTalkContext}
            onLoadDirectory={onLoadDingTalkDirectory}
            onSearchGroups={onSearchDingTalkGroups}
            onLoadGroupMembers={onLoadDingTalkGroupMembers}
            onPolish={onPolishDingTalkReply}
            onLoadVoiceProfile={onLoadDingTalkVoiceProfile}
            onLearnVoice={onLearnDingTalkVoice}
            onSend={onSendDingTalkReply}
            onSentSuccess={onDingTalkSent}
          />
        )}

        <BottomSheet
          visible={Boolean(lcInspectItem)}
          title={
            lcInspectItem
              ? `${lcInspectItem.kind === 'yunxiao' ? '云效' : '钉钉'} · ${lcInspectItem.state === 'suggested' ? '关联推荐详情' : '已关联详情'}`
              : '关联详情'
          }
          theme={theme}
          onClose={() => {
            lcInspectSeqRef.current += 1;
            setLcInspectItem(null);
            setLcInspectMedia([]);
            setLcInspectError('');
            setLcInspectLoading(false);
          }}
        >
          {lcInspectItem ? (
            <View style={{ gap: 10 }}>
              <ScrollView style={{ maxHeight: 380 }} nestedScrollEnabled showsVerticalScrollIndicator={false}>
                <View style={{ gap: 10, paddingBottom: 6 }}>
                  <Text style={{ color: theme.text1, fontSize: 15, fontWeight: '700', lineHeight: 21 }}>
                    {lcInspectItem.kind === 'yunxiao'
                      ? `${lcInspectItem.sourceRef ? `${lcInspectItem.sourceRef} ` : ''}${lcInspectItem.title || ''}`
                      : lcInspectItem.title || lcInspectItem.channel || '钉钉消息'}
                  </Text>
                  <Text style={{ color: theme.text3, fontSize: 12 }}>
                    {[
                      lcInspectItem.channel,
                      lcInspectItem.author,
                      lcInspectItem.occurredAt,
                      lcInspectItem.remoteStatus,
                      lcInspectItem.reason,
                    ]
                      .filter(Boolean)
                      .join(' · ')}
                  </Text>
                  <View
                    style={{
                      padding: 10,
                      borderRadius: RADIUS.md,
                      backgroundColor: theme.sub,
                    }}
                  >
                    <Text selectable style={{ color: theme.text1, fontSize: 13.5, lineHeight: 20 }}>
                      {cleanLcDisplayText(lcInspectItem.detail || lcInspectItem.summary) || '暂无正文内容'}
                    </Text>
                  </View>
                  {lcInspectLoading ? (
                    <View style={{ flexDirection: 'row', alignItems: 'center', gap: 8, paddingVertical: 6 }}>
                      <ActivityIndicator size="small" color={theme.accent} />
                      <Text style={{ color: theme.text3, fontSize: 12 }}>正在拉取图片与完整上下文…</Text>
                    </View>
                  ) : null}
                  {!online && !lcInspectLoading && lcInspectItem.kind === 'dingtalk' && lcInspectMedia.length === 0 ? (
                    <Text style={{ color: theme.text3, fontSize: 12 }}>桌面端当前离线，暂无法拉取新图片</Text>
                  ) : null}
                  {lcInspectError ? (
                    <View
                      style={{
                        flexDirection: 'row',
                        alignItems: 'center',
                        justifyContent: 'space-between',
                        gap: 8,
                        padding: 8,
                        borderRadius: RADIUS.sm,
                        backgroundColor: theme.errSoft || theme.sub,
                      }}
                    >
                      <Text style={{ color: theme.err, fontSize: 12, flex: 1 }}>拉取失败：{lcInspectError}</Text>
                      <Pressable
                        onPress={() => openLinkedContextInspect(lcInspectItem)}
                        style={{ paddingHorizontal: 10, paddingVertical: 4, borderRadius: RADIUS.sm, backgroundColor: theme.sub }}
                      >
                        <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '600' }}>重试</Text>
                      </Pressable>
                    </View>
                  ) : null}
                  {lcInspectMedia.length > 0 ? (
                    <View style={{ gap: 8 }}>
                      {lcInspectMedia.map(m =>
                        m.dataUrl ? (
                          <Pressable
                            key={m.id}
                            onPress={() => openImagePreview(m.dataUrl!, { title: m.name || '钉钉图片', taskId: task.id })}
                            style={{
                              borderRadius: RADIUS.md,
                              overflow: 'hidden',
                              borderWidth: 1,
                              borderColor: theme.border,
                              backgroundColor: theme.sub,
                            }}
                          >
                            <Image source={{ uri: m.dataUrl }} style={{ width: '100%', height: 196 }} resizeMode="contain" />
                            <Text style={{ color: theme.text2, fontSize: 11.5, padding: 6 }} numberOfLines={1}>
                              {m.name || '钉钉图片'} · 点击查看大图
                            </Text>
                          </Pressable>
                        ) : (
                          <Pressable
                            key={m.id}
                            disabled={!m.localPath || Boolean(m.error)}
                            onPress={() => {
                              if (m.localPath) {
                                openFilePreview(m.localPath, { title: m.name || '附件', taskId: task.id, baseDir: taskBaseDir });
                              }
                            }}
                            style={{
                              padding: 8,
                              borderRadius: RADIUS.sm,
                              backgroundColor: theme.sub,
                            }}
                          >
                            <Text style={{ color: m.error ? theme.err : theme.text2, fontSize: 12 }}>
                              {m.name || '附件'}
                              {m.error ? `（加载失败：${m.error}）` : m.localPath ? ' · 点击预览' : ''}
                            </Text>
                          </Pressable>
                        ),
                      )}
                    </View>
                  ) : null}
                </View>
              </ScrollView>

              {/* Sticky footer actions so confirm/dismiss/feed/unlink are always reachable */}
              <View style={{ flexDirection: 'row', gap: 8, paddingTop: 6, borderTopWidth: StyleSheet.hairlineWidth, borderTopColor: theme.border }}>
                {/^https?:\/\//i.test(String(lcInspectItem.remoteUrl || '').trim()) ? (
                  <Pressable
                    onPress={() => void openSafeExternalUrl(lcInspectItem.remoteUrl)}
                    style={{
                      paddingHorizontal: 12,
                      paddingVertical: 10,
                      borderRadius: RADIUS.md,
                      backgroundColor: theme.sub,
                      alignItems: 'center',
                    }}
                  >
                    <Text style={{ color: theme.text2, fontSize: 13, fontWeight: '600' }}>原单 ↗</Text>
                  </Pressable>
                ) : null}
                {lcInspectItem.state === 'suggested' && onResolveLinkedContext ? (
                  <>
                    <Pressable
                      disabled={!online || linkBusyId === lcInspectItem.id}
                      onPress={async () => {
                        const id = lcInspectItem.id;
                        setLcInspectItem(null);
                        setLinkBusyId(id);
                        try {
                          await onResolveLinkedContext(id, 'confirm');
                        } finally {
                          setLinkBusyId('');
                        }
                      }}
                      style={{
                        flex: 1,
                        paddingVertical: 10,
                        borderRadius: RADIUS.md,
                        backgroundColor: theme.accent,
                        alignItems: 'center',
                        opacity: !online ? 0.45 : 1,
                      }}
                    >
                      <Text style={{ color: '#fff', fontSize: 13.5, fontWeight: '700' }}>确认关联</Text>
                    </Pressable>
                    <Pressable
                      disabled={!online || linkBusyId === lcInspectItem.id}
                      onPress={async () => {
                        const id = lcInspectItem.id;
                        setLcInspectItem(null);
                        setLinkBusyId(id);
                        try {
                          await onResolveLinkedContext(id, 'dismiss');
                        } finally {
                          setLinkBusyId('');
                        }
                      }}
                      style={{
                        paddingHorizontal: 18,
                        paddingVertical: 10,
                        borderRadius: RADIUS.md,
                        backgroundColor: theme.sub,
                        alignItems: 'center',
                        opacity: !online ? 0.45 : 1,
                      }}
                    >
                      <Text style={{ color: theme.text2, fontSize: 13.5, fontWeight: '600' }}>忽略</Text>
                    </Pressable>
                  </>
                ) : null}
                {lcInspectItem.state === 'confirmed' ? (
                  <>
                    {lcInspectItem.fedToAgentAt ? (
                      <View style={{ flex: 1, justifyContent: 'center' }}>
                        <Text style={{ color: theme.ok, fontSize: 12.5, fontWeight: '600' }}>✓ 已同步给智能体</Text>
                      </View>
                    ) : !['done', 'cancelled', 'archived'].includes(task.st) && onFeedLinkedContext ? (
                      <Pressable
                        disabled={!online || linkBusyId === lcInspectItem.id}
                        onPress={async () => {
                          const id = lcInspectItem.id;
                          setLcInspectItem(null);
                          setLinkBusyId(id);
                          try {
                            await onFeedLinkedContext(id);
                          } finally {
                            setLinkBusyId('');
                          }
                        }}
                        style={{
                          flex: 1,
                          paddingVertical: 10,
                          borderRadius: RADIUS.md,
                          backgroundColor: theme.accent,
                          alignItems: 'center',
                          opacity: !online ? 0.45 : 1,
                        }}
                      >
                        <Text style={{ color: '#fff', fontSize: 13.5, fontWeight: '700' }}>
                          {['running', 'needs_me', 'paused', 'review', 'queued'].includes(task.st) ? '发给智能体' : '写入补充说明'}
                        </Text>
                      </Pressable>
                    ) : null}
                    {onResolveLinkedContext ? (
                      <Pressable
                        disabled={!online || linkBusyId === lcInspectItem.id}
                        onPress={async () => {
                          const id = lcInspectItem.id;
                          setLcInspectItem(null);
                          setLinkBusyId(id);
                          try {
                            await onResolveLinkedContext(id, 'unlink');
                          } finally {
                            setLinkBusyId('');
                          }
                        }}
                        style={{
                          paddingHorizontal: 14,
                          paddingVertical: 10,
                          borderRadius: RADIUS.md,
                          backgroundColor: theme.sub,
                          alignItems: 'center',
                          opacity: !online ? 0.45 : 1,
                        }}
                      >
                        <Text style={{ color: theme.text2, fontSize: 13, fontWeight: '600' }}>取消关联</Text>
                      </Pressable>
                    ) : null}
                  </>
                ) : null}
              </View>
            </View>
          ) : null}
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
    paddingHorizontal: 14,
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
    flexDirection: 'row',
    alignItems: 'center',
    gap: 3,
    paddingHorizontal: 9,
    paddingVertical: 4.5,
    borderRadius: RADIUS.pill,
  },
  quickCompleteIconBtn: {
    width: 40,
    height: 35,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
    alignItems: 'center',
    justifyContent: 'center',
  },
  morePill: {
    width: 30,
    height: 30,
    alignItems: 'center',
    justifyContent: 'center',
  },
  attrPanel: {
    paddingHorizontal: 11,
    paddingVertical: 10,
    gap: 9,
  },
  attrKvGrid: {
    flexDirection: 'row',
    flexWrap: 'wrap',
    gap: 7,
  },
  attrKvCell: {
    width: '48.6%',
    flexGrow: 1,
    minWidth: 132,
    borderRadius: RADIUS.md,
    paddingHorizontal: 10,
    paddingVertical: 7.5,
    gap: 3,
  },
  attrKvHeadRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 6,
  },
  attrKvValRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 4,
  },
  attrKey: { fontSize: 10.5, fontWeight: '600' },
  attrVal: { fontSize: 12.5, fontWeight: '700', flex: 1, minWidth: 0 },
  metaStrip: {
    gap: 3,
    paddingVertical: 1,
  },
  metaStripRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 10,
  },
  metaStripPrimary: {
    flex: 1,
    minWidth: 0,
    fontSize: 12.5,
    fontWeight: '600',
    lineHeight: 18,
  },
  metaStripSecondary: {
    flex: 1,
    minWidth: 0,
    fontSize: 12,
    lineHeight: 17,
  },
  metaStripActions: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 12,
    flexShrink: 0,
  },
  metaStripActTxt: {
    fontSize: 12,
    fontWeight: '600',
  },
  tagsRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingTop: 8,
    borderTopWidth: StyleSheet.hairlineWidth,
  },
  tagChip: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 3,
    paddingHorizontal: 8,
    paddingVertical: 3.5,
    borderRadius: RADIUS.pill,
  },
  subMetaRow: {
    flexDirection: 'row',
    flexWrap: 'wrap',
    gap: 10,
    paddingTop: 7,
    borderTopWidth: StyleSheet.hairlineWidth,
  },
  extraNotesBox: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.md,
    paddingHorizontal: 11,
    paddingVertical: 9,
    gap: 4,
  },
  extraFieldsBox: {
    marginTop: 4,
    paddingTop: 10,
    borderTopWidth: StyleSheet.hairlineWidth,
    gap: 8,
  },
  extraFieldItem: { gap: 3 },
  commentComposer: { padding: 11, gap: 9 },
  replyBanner: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingHorizontal: 10,
    paddingVertical: 6,
    borderRadius: RADIUS.sm,
    borderWidth: StyleSheet.hairlineWidth,
  },
  commentTextInput: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.md,
    paddingHorizontal: 11,
    paddingVertical: 8,
    minHeight: 74,
    fontSize: 13.5,
    lineHeight: 19,
  },
  commentComposerFoot: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 8,
  },
  emptyCommentsBox: {
    alignItems: 'center',
    justifyContent: 'center',
    gap: 8,
    paddingVertical: 28,
  },
  commentHead: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 8,
    marginBottom: 4,
  },
  commentBadge: {
    paddingHorizontal: 6,
    paddingVertical: 1.5,
    borderRadius: RADIUS.pill,
  },
  commentActions: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 14,
    marginTop: 6,
  },
  pinnedActionsWrap: {
    paddingHorizontal: 14,
    paddingBottom: 9,
    borderBottomWidth: StyleSheet.hairlineWidth,
    gap: 8,
  },
  stage: {
    flex: 1,
    position: 'relative',
  },
  body: { paddingHorizontal: 14, paddingTop: 8, paddingBottom: 64, gap: 12 },
  stickyCpStrip: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    marginHorizontal: 14,
    marginTop: 6,
    marginBottom: 2,
    paddingHorizontal: 10,
    paddingVertical: 7,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
  },
  jumpBottomPill: {
    position: 'absolute',
    right: 14,
    bottom: 12,
    zIndex: 20,
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    paddingHorizontal: 12,
    paddingVertical: 7,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
    shadowColor: '#000',
    shadowOffset: { width: 0, height: 3 },
    shadowOpacity: 0.22,
    shadowRadius: 6,
    elevation: 4,
  },
  readingCanvas: { paddingHorizontal: 2, paddingTop: 2, gap: 10 },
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
  actions: { flexDirection: 'row', flexWrap: 'nowrap', gap: 10 },
  reworkBox: { flexDirection: 'row', gap: 8, alignItems: 'center' },
  reworkInput: {
    flex: 1,
    borderWidth: StyleSheet.hairlineWidth,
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
    borderWidth: StyleSheet.hairlineWidth,
  },
  commentItem: { gap: 2 },
  tabBarWrap: {
    paddingHorizontal: 14,
    paddingTop: 6,
    paddingBottom: 6,
  },
  tabTrack: {
    flexDirection: 'row',
    alignItems: 'center',
    borderRadius: RADIUS.lg,
    borderWidth: StyleSheet.hairlineWidth,
    padding: 3,
    gap: 2,
  },
  tabItem: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 4.5,
    paddingHorizontal: 6,
    paddingVertical: 7.5,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
  },
  composerWrap: {
    paddingHorizontal: 14,
    paddingBottom: Platform.OS === 'ios' ? 8 : 12,
    paddingTop: 8,
    borderTopWidth: StyleSheet.hairlineWidth,
  },
  composer: { padding: 11, gap: 9 },
  imgPreviewRow: { flexDirection: 'row', alignItems: 'center', gap: 10 },
  imgThumb: { width: 38, height: 38, borderRadius: 9 },
  modeRow: { flexDirection: 'row', gap: 8 },
  modeChip: {
    paddingHorizontal: 11,
    paddingVertical: 5,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  inputRow: { flexDirection: 'row', alignItems: 'flex-end', gap: 8 },
  iconBtn: {
    width: 38,
    height: 38,
    borderRadius: 19,
    alignItems: 'center',
    justifyContent: 'center',
  },
  input: {
    flex: 1,
    borderWidth: StyleSheet.hairlineWidth,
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
  handoffToast: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingHorizontal: 11,
    paddingVertical: 9,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
  },
  detailLoadingWrap: {
    flex: 1,
    paddingHorizontal: 14,
    paddingTop: 14,
    gap: 14,
  },
  detailLoadingHead: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 8,
    paddingVertical: 6,
  },
  detailLoadingTxt: {
    fontSize: 12.5,
    fontWeight: '500',
  },
  skeletonCard: {
    borderRadius: RADIUS.lg,
    borderWidth: StyleSheet.hairlineWidth,
    padding: 14,
    gap: 10,
  },
  skeletonBar: {
    borderRadius: 6,
  },
  skeletonGrid: {
    flexDirection: 'row',
    gap: 10,
    paddingTop: 4,
  },
});
