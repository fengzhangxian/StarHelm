import React, { memo, useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  ActivityIndicator,
  Alert,
  FlatList,
  Image,
  KeyboardAvoidingView,
  Platform,
  Pressable,
  ScrollView,
  Share,
  StyleSheet,
  Text,
  TextInput,
  View,
} from 'react-native';
import { SafeAreaView, useSafeAreaInsets } from 'react-native-safe-area-context';
import * as Haptics from 'expo-haptics';
import { Ionicons } from '@expo/vector-icons';
import { OverlayPortal } from '../context/OverlayPortalContext';
import { usePreviewActions } from '../context/PreviewContext';
import { BottomSheet } from './BottomSheet';
import {
  GlassBlurLayer,
  GlassButton,
  GlassTopSheen,
  LiquidBackdrop,
  resolveAndroidBlurSurfaceBg,
  resolveAndroidOpaqueSurfaceBg,
} from './LiquidGlass';
import { InlinePreviewImage, MarkdownView } from './MarkdownView';
import { pickCompressedScreenshot } from '../utils/media';
import { resolvePeerHostName } from '../utils/dispatchHelpers';
import { useChatStream } from '../utils/liveStreamStore';
import { RADIUS, type ThemePalette } from '../theme';
import type {
  ChatMessage,
  ChatReference,
  ChatSession,
  ChatSessionDetail,
  MobileStationOption,
  MobileSyncSpaceInfo,
  RepoEntry,
} from '../types';

const MAX_PENDING_IMAGES = 3;

const STARTER_PROMPTS = [
  {
    label: '盘点今日待办',
    text: '结合星舵当前工作概览，帮我盘点今天最需要优先处理的任务和已逾期/待确认事项，按优先级列一个简洁清单。',
    autoSend: true,
  },
  {
    label: '总结本周进展',
    text: '结合星舵当前任务与评审状态，帮我整理一份简洁清晰的工作进展同步，适合直接发给团队或负责人。',
    autoSend: true,
  },
  {
    label: '分析报错/截图',
    text: '请结合我附带的截图或报错日志分析原因，并给出具体排查步骤：',
    autoSend: false,
  },
  {
    label: '润色钉钉回复',
    text: '帮我把下面这段打算发到钉钉群的沟通内容润色得更自然简洁：\n\n',
    autoSend: false,
  },
];

interface PendingImage {
  id: string;
  name: string;
  mimeType: string;
  dataBase64: string;
  previewUri: string;
}

export interface ChatModalProps {
  visible: boolean;
  theme: ThemePalette;
  online: boolean;
  stations: MobileStationOption[];
  repos: RepoEntry[];
  syncSpace?: MobileSyncSpaceInfo | null;
  memberAliases?: Record<string, string> | null;
  contextRefSuggestion?: ChatReference | null;
  eventTick: number;
  onClose: () => void;
  onListSessions: () => Promise<ChatSession[]>;
  onGetSession: (id: string) => Promise<ChatSessionDetail>;
  onUpdateSession: (patch: Record<string, unknown>) => Promise<ChatSession>;
  onDeleteSession: (id: string) => Promise<void>;
  onSendMessage: (req: Record<string, unknown>) => Promise<{ session?: ChatSession; userMessage?: ChatMessage; queued?: boolean }>;
  onStopTurn: (sessionId: string) => Promise<void>;
  onRegenerateMessage?: (sessionId: string, messageId: string) => Promise<void>;
  onUpdateQueuedMessage?: (sessionId: string, queuedId: string, content: string) => Promise<ChatSession>;
  onRemoveQueuedMessage?: (sessionId: string, queuedId: string) => Promise<ChatSession>;
  onReorderQueuedMessages?: (sessionId: string, orderedIds: string[]) => Promise<ChatSession>;
  onClearQueuedMessages?: (sessionId: string) => Promise<ChatSession>;
  onSendQueuedNow?: (sessionId: string, queuedId: string) => Promise<{ session?: ChatSession; userMessage?: ChatMessage }>;
  onSearchRefs: (query: string) => Promise<ChatReference[]>;
  onConvertToTask: (sessionId: string, messageId: string) => Promise<{ task?: { id: string } }>;
  onConvertToAutomation: (seedPrompt: string) => void;
  onJumpToTask?: (taskId: string) => void;
}

function fmtChatDuration(ms?: number): string {
  const n = Number(ms || 0);
  if (n <= 0) return '';
  if (n < 1000) return `${n}ms`;
  if (n < 60000) return `${(n / 1000).toFixed(1)}s`;
  return `${Math.floor(n / 60000)}分${Math.round((n % 60000) / 1000)}秒`;
}

function getMobileGreeting(): string {
  const h = new Date().getHours();
  if (h < 6) return '夜深了，有什么需要协助？';
  if (h < 12) return '早上好，想先聊点什么？';
  if (h < 18) return '下午好，有什么可以帮你？';
  return '晚上好，想先处理什么？';
}

interface ChatMessageRowProps {
  msg: ChatMessage;
  prevUserText?: string;
  repoPath?: string;
  theme: ThemePalette;
  busy?: boolean;
  onRegenerate?: (msgId: string) => void | Promise<void>;
  onConvertTask: (msgId: string) => void | Promise<void>;
  onConvertAuto: (seed: string) => void;
}

const chatMessageKeyExtractor = (item: ChatMessage) => item.id;

const ChatMessageRow = memo(function ChatMessageRow({
  msg,
  prevUserText,
  repoPath,
  theme,
  busy,
  onRegenerate,
  onConvertTask,
  onConvertAuto,
}: ChatMessageRowProps) {
  const { openFilePreview } = usePreviewActions();
  const isUser = msg.role === 'user';
  const durStr = fmtChatDuration(msg.durationMs);
  const footMeta = [msg.engine || 'AI 助手', durStr, msg.stopped ? '已停止' : ''].filter(Boolean).join(' · ');
  const imgAttachments = (msg.attachments || []).filter(a => a.isImage && a.path);
  const otherAttachments = (msg.attachments || []).filter(a => !(a.isImage && a.path));
  return (
    <View style={[styles.msgRow, isUser ? styles.msgUser : styles.msgAssistant]}>
      {isUser && ((msg.refs && msg.refs.length > 0) || otherAttachments.length > 0) && (
        <View style={styles.refWrap}>
          {(msg.refs || []).map((r, ri) => (
            <View key={`${r.kind}:${r.id}:${ri}`} style={[styles.refPill, { backgroundColor: theme.sub, borderColor: theme.border }]}>
              <Text style={{ color: theme.accent, fontSize: 10.5 }}>
                @{r.kind === 'codereview' ? 'MR' : '任务'} {r.label}
              </Text>
            </View>
          ))}
          {otherAttachments.map((a, ai) =>
            a.path ? (
              <Pressable
                key={`${a.id || a.name}:${ai}`}
                onPress={() => openFilePreview(a.path!, { title: a.name, baseDir: repoPath || undefined })}
                style={({ pressed }) => [
                  styles.refPill,
                  { backgroundColor: theme.sub, borderColor: theme.accentBorder, opacity: pressed ? 0.78 : 1 },
                ]}
              >
                <Ionicons name="document-text-outline" size={12} color={theme.accent} />
                <Text style={{ color: theme.accent, fontSize: 10.5, fontWeight: '600' }} numberOfLines={1}>
                  {a.name}
                </Text>
              </Pressable>
            ) : (
              <View key={`${a.id || a.name}:${ai}`} style={[styles.refPill, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                <Text style={{ color: theme.text2, fontSize: 10.5 }}>
                  {a.isImage ? '🖼' : '📎'} {a.name}
                </Text>
              </View>
            ),
          )}
        </View>
      )}
      {isUser && imgAttachments.length > 0 && (
        <View style={styles.chatImgWrap}>
          {imgAttachments.map((a, ai) => (
            <View key={`${a.id || a.name}:img:${ai}`} style={styles.chatImgThumbBox}>
              <InlinePreviewImage
                theme={theme}
                target={a.path!}
                alt={a.name}
                baseDir={repoPath || undefined}
                compact
              />
            </View>
          ))}
        </View>
      )}
      {isUser ? (
        <View
          style={[
            styles.bubble,
            styles.userBubble,
            { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder },
          ]}
        >
          <Text selectable style={{ color: theme.text1, fontSize: 13.5, lineHeight: 20 }}>
            {msg.content || '（已发送附件）'}
          </Text>
        </View>
      ) : msg.error ? (
        <View
          style={[
            styles.assistantErrBox,
            { backgroundColor: theme.errSoft, borderColor: theme.errBorder },
          ]}
        >
          <Text selectable style={{ color: theme.err, fontSize: 12.5, lineHeight: 19 }}>
            {msg.error}
          </Text>
        </View>
      ) : (
        <View style={styles.assistantCanvas}>
          <MarkdownView content={msg.content} theme={theme} baseDir={repoPath || undefined} />
        </View>
      )}
      {!isUser && (
        <View style={styles.msgFoot}>
          <Text style={{ color: theme.text3, fontSize: 11, flexShrink: 1 }} numberOfLines={1}>
            {footMeta}
          </Text>
          <View style={styles.msgActs}>
            {Boolean(onRegenerate) && !busy && (
              <Pressable
                onPress={() => onRegenerate?.(msg.id)}
                style={[styles.miniAct, { backgroundColor: theme.sub, borderColor: theme.border }]}
                hitSlop={4}
              >
                <Text style={{ color: theme.text2, fontSize: 11.5 }}>{msg.error ? '重试' : '重生成'}</Text>
              </Pressable>
            )}
            {Boolean(msg.content) && (
              <>
                <Pressable
                  onPress={() => void Share.share({ message: msg.content })}
                  style={[styles.miniAct, { backgroundColor: theme.sub, borderColor: theme.border }]}
                  hitSlop={4}
                >
                  <Text style={{ color: theme.text2, fontSize: 11.5 }}>分享</Text>
                </Pressable>
                <Pressable
                  onPress={() => onConvertTask(msg.id)}
                  style={[styles.miniAct, { backgroundColor: theme.sub, borderColor: theme.border }]}
                  hitSlop={4}
                >
                  <Text style={{ color: theme.text2, fontSize: 11.5 }}>转任务</Text>
                </Pressable>
                <Pressable
                  onPress={() => {
                    const seed = [prevUserText, msg.content].filter(Boolean).join('\n\n').slice(0, 1200);
                    onConvertAuto(seed);
                  }}
                  style={[styles.miniAct, { backgroundColor: theme.sub, borderColor: theme.border }]}
                  hitSlop={4}
                >
                  <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '600' }}>转自动化</Text>
                </Pressable>
              </>
            )}
          </View>
        </View>
      )}
    </View>
  );
});

function isMarkdownFenceClose(trimmed: string, ch: string, minLen: number): boolean {
  if (trimmed.length < minLen) return false;
  let count = 0;
  while (count < trimmed.length && trimmed[count] === ch) count++;
  return count >= minLen && count === trimmed.length;
}

export function splitFinalizedMarkdownBlocks(
  text: string,
): { finalized: string[]; active: string } {
  const normalized = String(text || '').replace(/\r\n/g, '\n');
  if (!normalized) return { finalized: [], active: '' };
  const lines = normalized.split('\n');
  const finalized: string[] = [];
  let buf: string[] = [];
  let fenceChar = '';
  let fenceLen = 0;

  for (let i = 0; i < lines.length; i++) {
    const ln = lines[i];
    const tr = ln.trim();
    if (!fenceChar) {
      const fm = tr.match(/^(`{3,}|~{3,})/);
      if (fm && !(fm[1][0] === '`' && tr.slice(fm[1].length).includes('`'))) {
        fenceChar = fm[1][0];
        fenceLen = fm[1].length;
        buf.push(ln);
        continue;
      }
      if (tr === '') {
        if (buf.length > 0 && i < lines.length - 1) {
          finalized.push(buf.join('\n'));
          buf = [];
        }
        continue;
      }
      buf.push(ln);
    } else {
      buf.push(ln);
      if (isMarkdownFenceClose(tr, fenceChar, fenceLen)) {
        fenceChar = '';
        fenceLen = 0;
      }
    }
  }

  return { finalized, active: buf.join('\n') };
}

const FinalizedMarkdownBlock = memo(function FinalizedMarkdownBlock({
  content,
  theme,
  baseDir,
}: {
  content: string;
  theme: ThemePalette;
  baseDir?: string;
}) {
  return <MarkdownView content={content} theme={theme} baseDir={baseDir} />;
});

interface ChatStreamFooterProps {
  activeId: string;
  isRunning: boolean;
  isLocalRunning: boolean;
  isRemoteRunning: boolean;
  remoteHostLabel: string;
  sending: boolean;
  fallbackText: string;
  fallbackEngine: string;
  repoPath?: string;
  theme: ThemePalette;
}

const ChatStreamFooter = memo(function ChatStreamFooter({
  activeId,
  isRunning,
  isLocalRunning,
  isRemoteRunning,
  remoteHostLabel,
  sending,
  fallbackText,
  fallbackEngine,
  repoPath,
  theme,
}: ChatStreamFooterProps) {
  const streamState = useChatStream();
  const matchedStream =
    streamState && activeId && streamState.sessionId === activeId ? streamState : null;
  const liveStreamText = matchedStream?.text || fallbackText || '';
  const liveStreamEngine = matchedStream?.engine || fallbackEngine || '';

  const { finalized, active } = useMemo(
    () => splitFinalizedMarkdownBlocks(liveStreamText),
    [liveStreamText],
  );

  if (!isRunning && !sending && !matchedStream?.text) {
    return null;
  }

  const baseDir = repoPath || undefined;
  const hasStreamBody = finalized.length > 0 || Boolean(active.trim());

  return (
    <View style={{ gap: 8 }}>
      {hasStreamBody && (
        <View style={styles.assistantCanvas}>
          <View style={styles.streamMdStack}>
            {finalized.map((blk, i) => (
              <FinalizedMarkdownBlock
                key={i}
                content={blk}
                theme={theme}
                baseDir={baseDir}
              />
            ))}
            {Boolean(active.trim()) && (
              <MarkdownView content={active} theme={theme} baseDir={baseDir} />
            )}
          </View>
        </View>
      )}
      <View
        style={[
          styles.thinkingBox,
          {
            backgroundColor: theme.card,
            borderColor: isRemoteRunning && !isLocalRunning ? theme.accentBorder : theme.border,
          },
        ]}
      >
        <ActivityIndicator size="small" color={theme.accent} />
        {isRemoteRunning && !isLocalRunning && remoteHostLabel ? (
          <View
            style={[
              styles.remoteHostPill,
              { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder },
            ]}
          >
            <Ionicons name="desktop-outline" size={11} color={theme.accent} />
            <Text
              style={{ color: theme.accent, fontSize: 11, fontWeight: '700' }}
              numberOfLines={1}
            >
              {remoteHostLabel}
            </Text>
          </View>
        ) : null}
        <Text style={{ color: theme.text2, fontSize: 12.5, flexShrink: 1 }}>
          {sending
            ? '正在发送…'
            : isRemoteRunning && !isLocalRunning
              ? '远端主机正在生成回复…'
              : liveStreamText
                ? `${liveStreamEngine ? liveStreamEngine + ' · ' : ''}正在输出…`
                : `${liveStreamEngine ? liveStreamEngine + ' ' : ''}正在思考…`}
        </Text>
      </View>
    </View>
  );
});

export function ChatModal(props: ChatModalProps) {
  if (!props.visible) return null;
  return <ChatModalInner {...props} />;
}

function ChatModalInner({
  visible,
  theme,
  online,
  stations,
  repos,
  syncSpace,
  memberAliases,
  contextRefSuggestion,
  eventTick,
  onClose,
  onListSessions,
  onGetSession,
  onUpdateSession,
  onDeleteSession,
  onSendMessage,
  onStopTurn,
  onRegenerateMessage,
  onUpdateQueuedMessage,
  onRemoveQueuedMessage,
  onReorderQueuedMessages,
  onClearQueuedMessages,
  onSendQueuedNow,
  onSearchRefs,
  onConvertToTask,
  onConvertToAutomation,
  onJumpToTask,
}: ChatModalProps) {
  const insets = useSafeAreaInsets();
  const { openImagePreview } = usePreviewActions();
  const scrollRef = useRef<FlatList<ChatMessage> | null>(null);
  const nearBottomRef = useRef(true);

  const callbacksRef = useRef({
    onListSessions,
    onGetSession,
    onUpdateSession,
    onDeleteSession,
    onSendMessage,
    onStopTurn,
    onRegenerateMessage,
    onUpdateQueuedMessage,
    onRemoveQueuedMessage,
    onReorderQueuedMessages,
    onClearQueuedMessages,
    onSendQueuedNow,
    onSearchRefs,
    onConvertToTask,
  });
  callbacksRef.current = {
    onListSessions,
    onGetSession,
    onUpdateSession,
    onDeleteSession,
    onSendMessage,
    onStopTurn,
    onRegenerateMessage,
    onUpdateQueuedMessage,
    onRemoveQueuedMessage,
    onReorderQueuedMessages,
    onClearQueuedMessages,
    onSendQueuedNow,
    onSearchRefs,
    onConvertToTask,
  };

  const mountedRef = useRef(true);
  const initialLoadedRef = useRef(false);
  const activeIdRef = useRef('');
  const detailReqSeqRef = useRef(0);
  const listReqSeqRef = useRef(0);
  const sendingRef = useRef(false);
  const stoppingRef = useRef(false);
  const msgActionInFlightRef = useRef(false);
  const queueOpInFlightRef = useRef(false);
  const pickingImgRef = useRef(false);
  const refSearchTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const refSearchSeqRef = useRef(0);

  const [sessions, setSessions] = useState<ChatSession[]>([]);
  const [activeId, setActiveId] = useState('');
  const [detail, setDetail] = useState<ChatSessionDetail | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [input, setInput] = useState('');
  const [sending, setSending] = useState(false);
  const [stopping, setStopping] = useState(false);
  const [pendingRefs, setPendingRefs] = useState<ChatReference[]>([]);
  const [pendingImgs, setPendingImgs] = useState<PendingImage[]>([]);

  const [draftStationId, setDraftStationId] = useState('');
  const [draftRepoPath, setDraftRepoPath] = useState('');
  const [draftIncludeCtx, setDraftIncludeCtx] = useState(true);

  const [sessionsSheetOpen, setSessionsSheetOpen] = useState(false);
  const [renamingId, setRenamingId] = useState('');
  const [renameText, setRenameText] = useState('');
  const [refSheetOpen, setRefSheetOpen] = useState(false);
  const [refQuery, setRefQuery] = useState('');
  const [refItems, setRefItems] = useState<ChatReference[]>([]);
  const [repoSheetOpen, setRepoSheetOpen] = useState(false);
  const [engineSheetOpen, setEngineSheetOpen] = useState(false);
  const [editingQueuedId, setEditingQueuedId] = useState('');
  const [editingQueuedText, setEditingQueuedText] = useState('');

  activeIdRef.current = activeId;

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      listReqSeqRef.current++;
      detailReqSeqRef.current++;
      if (refSearchTimerRef.current) clearTimeout(refSearchTimerRef.current);
    };
  }, []);

  const fetchDetailSafe = useCallback(async (id: string) => {
    if (!id) return;
    const seq = ++detailReqSeqRef.current;
    try {
      const det = await callbacksRef.current.onGetSession(id);
      if (!mountedRef.current || detailReqSeqRef.current !== seq || activeIdRef.current !== id) return;
      setDetail(det);
      setLoadError(null);
    } catch (e) {
      if (!mountedRef.current || detailReqSeqRef.current !== seq || activeIdRef.current !== id) return;
      setLoadError(e instanceof Error ? e.message : '加载对话详情失败');
    }
  }, []);

  const refreshSessions = useCallback(async (autoPickFirst: boolean) => {
    if (!online) return;
    const seq = ++listReqSeqRef.current;
    try {
      const list = await callbacksRef.current.onListSessions();
      if (!mountedRef.current || seq !== listReqSeqRef.current) return;
      setSessions(list);
      setLoadError(null);
      const curId = activeIdRef.current;
      if (curId && list.some(s => s.id === curId)) {
        await fetchDetailSafe(curId);
      } else if (curId && !list.some(s => s.id === curId)) {
        activeIdRef.current = '';
        setActiveId('');
        setDetail(null);
      } else if (autoPickFirst && !curId && list.length > 0) {
        const first = list[0].id;
        activeIdRef.current = first;
        setActiveId(first);
        await fetchDetailSafe(first);
      }
    } catch (e) {
      if (!mountedRef.current || seq !== listReqSeqRef.current) return;
      setLoadError(e instanceof Error ? e.message : '加载会话列表失败');
    }
  }, [online, fetchDetailSafe]);

  useEffect(() => {
    if (!visible || !online) return;
    const isInitial = !initialLoadedRef.current;
    initialLoadedRef.current = true;
    void refreshSessions(isInitial);
  }, [visible, online, refreshSessions]);

  useEffect(() => {
    if (!visible || !online || eventTick === 0) return;
    // Never hijack an explicit blank new-chat draft when a background chat:changed event fires.
    void refreshSessions(false);
  }, [eventTick, visible, online, refreshSessions]);

  const currentMeta = useMemo(() => {
    if (detail?.session && detail.session.id === activeId) return detail.session;
    const hit = sessions.find(s => s.id === activeId);
    if (hit) return hit;
    return {
      id: '',
      title: '新对话',
      stationId: draftStationId,
      repoPath: draftRepoPath,
      includeWorkspaceCtx: draftIncludeCtx,
      createdAt: '',
      updatedAt: '',
    } as ChatSession;
  }, [detail, sessions, activeId, draftStationId, draftRepoPath, draftIncludeCtx]);

  // Stable safety-net poll while a reply is actively running (local or on a peer host).
  const activeDetailMatches = detail?.session?.id === activeId;
  const isLocalRunning = Boolean(activeDetailMatches && detail?.running);
  const isRemoteRunning = Boolean(
    (activeDetailMatches && (detail?.remoteRunning || detail?.session?.remoteRunning)) ||
      (!activeDetailMatches && currentMeta.remoteRunning),
  );
  const isRunning = isLocalRunning || isRemoteRunning;
  const remoteHostId =
    (activeDetailMatches ? detail?.activeHostId || detail?.session?.activeHostId : undefined) ||
    currentMeta.activeHostId ||
    '';
  const remoteHostLabel = useMemo(() => {
    if (!remoteHostId) return '';
    return resolvePeerHostName(
      remoteHostId,
      syncSpace?.peers,
      undefined,
      memberAliases || syncSpace?.memberAliases,
    );
  }, [remoteHostId, syncSpace?.peers, syncSpace?.memberAliases, memberAliases]);

  useEffect(() => {
    if (!visible || !online || !activeId || !isRunning) return;
    const t = setInterval(() => {
      const cur = activeIdRef.current;
      if (!cur) return;
      void fetchDetailSafe(cur);
    }, 2500);
    return () => clearInterval(t);
  }, [visible, online, activeId, isRunning, fetchDetailSafe]);

  const messages = detail?.session?.id === activeId ? detail.messages || [] : [];
  const queuedMessages = detail?.session?.id === activeId ? detail.session.queuedMessages || [] : [];

  const updateMetaPatch = async (patch: Record<string, unknown>) => {
    if (!activeId) {
      if ('stationId' in patch) setDraftStationId(String(patch.stationId || ''));
      if ('repoPath' in patch) setDraftRepoPath(String(patch.repoPath || ''));
      if ('includeWorkspaceCtx' in patch) setDraftIncludeCtx(Boolean(patch.includeWorkspaceCtx));
      return;
    }
    if (!online || msgActionInFlightRef.current) return;
    msgActionInFlightRef.current = true;
    try {
      const updated = await callbacksRef.current.onUpdateSession({ id: activeId, ...patch });
      if (!mountedRef.current) return;
      setSessions(prev => prev.map(s => (s.id === updated.id ? { ...s, ...updated } : s)));
      setDetail(prev => (prev && prev.session.id === updated.id ? { ...prev, session: { ...prev.session, ...updated } } : prev));
    } catch (e) {
      if (!mountedRef.current) return;
      Alert.alert('更新失败', e instanceof Error ? e.message : String(e));
    } finally {
      msgActionInFlightRef.current = false;
    }
  };

  const handleNewChat = () => {
    Haptics.selectionAsync().catch(() => {});
    detailReqSeqRef.current++;
    listReqSeqRef.current++;
    activeIdRef.current = '';
    setActiveId('');
    setDetail(null);
    setLoadError(null);
    setInput('');
    setPendingRefs([]);
    setPendingImgs([]);
    setRenamingId('');
    setSessionsSheetOpen(false);
  };

  const handleSend = async (overrideText?: string, queueMode?: 'now' | 'queue') => {
    const text = (overrideText !== undefined ? overrideText : input).trim();
    if ((!text && pendingImgs.length === 0) || sendingRef.current || sending || !online) return;
    sendingRef.current = true;
    const resolvedMode: 'now' | 'queue' = queueMode || (isRunning || queuedMessages.length > 0 ? 'queue' : 'now');
    const sentSessionId = activeIdRef.current;
    const refsSnapshot = [...pendingRefs];
    const imgsSnapshot = [...pendingImgs];
    try {
      Haptics.selectionAsync().catch(() => {});
      const atts = imgsSnapshot.map(i => ({
        name: i.name,
        mimeType: i.mimeType,
        dataBase64: i.dataBase64,
      }));
      setSending(true);
      setInput('');
      setPendingRefs([]);
      setPendingImgs([]);
      if (resolvedMode === 'now') nearBottomRef.current = true;
      listReqSeqRef.current++;
      const res = await callbacksRef.current.onSendMessage({
        sessionId: sentSessionId || '',
        content: text,
        attachments: atts,
        refs: refsSnapshot,
        stationId: currentMeta.stationId || '',
        repoPath: currentMeta.repoPath || '',
        includeWorkspaceCtx: currentMeta.includeWorkspaceCtx !== false,
        queueMode: resolvedMode,
      });
      if (!mountedRef.current) return;
      const nextSess = res?.session;
      const nextId = nextSess?.id || sentSessionId;
      if (nextSess || nextId) {
        listReqSeqRef.current++;
      }
      if (res?.queued && nextSess) {
        setSessions(prev => [nextSess, ...prev.filter(s => s.id !== nextSess.id)]);
        if (activeIdRef.current === sentSessionId || activeIdRef.current === nextSess.id) {
          setDetail(prev => (prev && prev.session.id === nextSess.id ? { ...prev, session: { ...prev.session, ...nextSess } } : prev));
        }
        return;
      }
      if (nextId) {
        if (nextSess) {
          setSessions(prev => [nextSess, ...prev.filter(s => s.id !== nextSess.id)]);
        }
        // Guard active-view switch so navigating to another session mid-send is never hijacked.
        if (activeIdRef.current === sentSessionId || activeIdRef.current === nextId) {
          activeIdRef.current = nextId;
          setActiveId(nextId);
          setLoadError(null);
          // Optimistically render user bubble + running state immediately without risking false send errors.
          if (nextSess) {
            setDetail(prev => {
              const existingMsgs = prev?.session?.id === nextId ? prev.messages || [] : [];
              const nextMsgs =
                res?.userMessage && !existingMsgs.some(m => m.id === res.userMessage!.id)
                  ? [...existingMsgs, res.userMessage!]
                  : existingMsgs;
              return { session: { ...nextSess, running: true }, messages: nextMsgs, running: true };
            });
          }
        }
        void refreshSessions(false);
      }
    } catch (e) {
      if (!mountedRef.current) return;
      if (mountedRef.current && activeIdRef.current === sentSessionId) {
        setInput(text);
        setPendingRefs(refsSnapshot);
        setPendingImgs(imgsSnapshot);
      }
      Alert.alert(resolvedMode === 'queue' ? '加入队列失败' : '发送失败', e instanceof Error ? e.message : String(e));
    } finally {
      sendingRef.current = false;
      if (mountedRef.current) setSending(false);
    }
  };

  const applyQueueSession = useCallback((updated: ChatSession) => {
    if (!mountedRef.current || !updated?.id) return;
    setSessions(prev => prev.map(s => (s.id === updated.id ? { ...s, ...updated } : s)));
    setDetail(prev => (prev && prev.session.id === updated.id ? { ...prev, session: { ...prev.session, ...updated } } : prev));
  }, []);

  const handleSaveQueuedEdit = async (qid: string) => {
    const cur = activeIdRef.current;
    const clean = editingQueuedText.trim();
    if (!cur || !clean || !callbacksRef.current.onUpdateQueuedMessage || queueOpInFlightRef.current) return;
    queueOpInFlightRef.current = true;
    setEditingQueuedId('');
    setEditingQueuedText('');
    try {
      const updated = await callbacksRef.current.onUpdateQueuedMessage(cur, qid, clean);
      applyQueueSession(updated);
    } catch (e) {
      if (mountedRef.current) Alert.alert('修改失败', e instanceof Error ? e.message : String(e));
    } finally {
      queueOpInFlightRef.current = false;
    }
  };

  const handleMoveQueued = async (qid: string, delta: -1 | 1) => {
    const cur = activeIdRef.current;
    if (!cur || !callbacksRef.current.onReorderQueuedMessages || queueOpInFlightRef.current) return;
    const ids = queuedMessages.map(m => m.id);
    const idx = ids.indexOf(qid);
    const nextIdx = idx + delta;
    if (idx < 0 || nextIdx < 0 || nextIdx >= ids.length) return;
    [ids[idx], ids[nextIdx]] = [ids[nextIdx], ids[idx]];
    queueOpInFlightRef.current = true;
    try {
      const updated = await callbacksRef.current.onReorderQueuedMessages(cur, ids);
      applyQueueSession(updated);
    } catch (e) {
      if (mountedRef.current) Alert.alert('排序失败', e instanceof Error ? e.message : String(e));
    } finally {
      queueOpInFlightRef.current = false;
    }
  };

  const handleRemoveQueued = async (qid: string) => {
    const cur = activeIdRef.current;
    if (!cur || !callbacksRef.current.onRemoveQueuedMessage || queueOpInFlightRef.current) return;
    queueOpInFlightRef.current = true;
    try {
      const updated = await callbacksRef.current.onRemoveQueuedMessage(cur, qid);
      applyQueueSession(updated);
    } catch (e) {
      if (mountedRef.current) Alert.alert('移除失败', e instanceof Error ? e.message : String(e));
    } finally {
      queueOpInFlightRef.current = false;
    }
  };

  const handleClearQueued = async () => {
    const cur = activeIdRef.current;
    if (!cur || !callbacksRef.current.onClearQueuedMessages || queueOpInFlightRef.current) return;
    queueOpInFlightRef.current = true;
    try {
      const updated = await callbacksRef.current.onClearQueuedMessages(cur);
      applyQueueSession(updated);
    } catch (e) {
      if (mountedRef.current) Alert.alert('清空失败', e instanceof Error ? e.message : String(e));
    } finally {
      queueOpInFlightRef.current = false;
    }
  };

  const handleSendQueuedNow = async (qid: string) => {
    const cur = activeIdRef.current;
    if (!cur || !callbacksRef.current.onSendQueuedNow || queueOpInFlightRef.current) return;
    queueOpInFlightRef.current = true;
    nearBottomRef.current = true;
    listReqSeqRef.current++;
    try {
      const res = await callbacksRef.current.onSendQueuedNow(cur, qid);
      if (!mountedRef.current) return;
      if (res?.session) {
        listReqSeqRef.current++;
        const nextSess = { ...res.session, running: true };
        setSessions(prev => prev.map(s => (s.id === nextSess.id ? { ...s, ...nextSess } : s)));
        if (activeIdRef.current === cur || (nextSess?.id && activeIdRef.current === nextSess.id)) {
          setDetail(prev => {
            const existingMsgs = prev?.session?.id === nextSess.id ? prev.messages || [] : [];
            const nextMsgs =
              res.userMessage && !existingMsgs.some(m => m.id === res.userMessage!.id)
                ? [...existingMsgs, res.userMessage!]
                : existingMsgs;
            return { session: nextSess, messages: nextMsgs, running: true };
          });
        }
      }
      void refreshSessions(false);
    } catch (e) {
      if (mountedRef.current) Alert.alert('立即发送失败', e instanceof Error ? e.message : String(e));
    } finally {
      queueOpInFlightRef.current = false;
    }
  };

  const handleStop = async () => {
    const cur = activeIdRef.current;
    if (!cur || !online || stopping || stoppingRef.current) return;
    stoppingRef.current = true;
    setStopping(true);
    try {
      await callbacksRef.current.onStopTurn(cur);
      if (!mountedRef.current) return;
      setDetail(prev => (prev && prev.session.id === cur ? { ...prev, running: false, session: { ...prev.session, running: false } } : prev));
    } catch (e) {
      if (!mountedRef.current) return;
      Alert.alert('停止失败', e instanceof Error ? e.message : String(e));
    } finally {
      stoppingRef.current = false;
      if (mountedRef.current) setStopping(false);
    }
  };

  const handlePickImage = async () => {
    if (pickingImgRef.current) return;
    if (pendingImgs.length >= MAX_PENDING_IMAGES) {
      Alert.alert('附件已达上限', `单条消息最多附带 ${MAX_PENDING_IMAGES} 张截图`);
      return;
    }
    pickingImgRef.current = true;
    const originSid = activeIdRef.current;
    try {
      const picked = await pickCompressedScreenshot();
      if (!picked || !mountedRef.current || activeIdRef.current !== originSid) return;
      setPendingImgs(prev =>
        prev.length >= MAX_PENDING_IMAGES
          ? prev
          : [
              ...prev,
              {
                id: `img_${Date.now()}_${Math.random().toString(36).slice(2, 6)}`,
                name: picked.name,
                mimeType: picked.mimeType,
                dataBase64: `data:${picked.mimeType};base64,${picked.dataBase64}`,
                previewUri: picked.uri,
              },
            ],
      );
    } catch (e) {
      if (!mountedRef.current) return;
      Alert.alert('选择图片失败', e instanceof Error ? e.message : String(e));
    } finally {
      pickingImgRef.current = false;
    }
  };

  const openRefPicker = () => {
    setRefQuery('');
    setRefSheetOpen(true);
    const seq = ++refSearchSeqRef.current;
    void callbacksRef.current
      .onSearchRefs('')
      .then(list => {
        if (mountedRef.current && refSearchSeqRef.current === seq) setRefItems(list);
      })
      .catch(() => {});
  };

  const handleSearchRefText = (q: string) => {
    setRefQuery(q);
    if (refSearchTimerRef.current) clearTimeout(refSearchTimerRef.current);
    const seq = ++refSearchSeqRef.current;
    refSearchTimerRef.current = setTimeout(() => {
      void callbacksRef.current
        .onSearchRefs(q)
        .then(list => {
          if (mountedRef.current && refSearchSeqRef.current === seq) setRefItems(list);
        })
        .catch(() => {});
    }, 200);
  };

  const handleConvertTask = useCallback(
    async (msgId: string) => {
      const cur = activeIdRef.current;
      if (!cur || !online || msgActionInFlightRef.current) return;
      msgActionInFlightRef.current = true;
      try {
        const res = await callbacksRef.current.onConvertToTask(cur, msgId);
        if (!mountedRef.current) return;
        Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
        Alert.alert('已转为本地任务', '已添加到待派发列表中。', [
          { text: '留在对话', style: 'cancel' },
          ...(res?.task?.id && onJumpToTask
            ? [{ text: '查看任务', onPress: () => { onClose(); onJumpToTask(res.task!.id); } }]
            : []),
        ]);
      } catch (e) {
        if (!mountedRef.current) return;
        Alert.alert('转换失败', e instanceof Error ? e.message : String(e));
      } finally {
        msgActionInFlightRef.current = false;
      }
    },
    [online, onClose, onJumpToTask],
  );

  const handleRegenerate = useCallback(async (msgId: string) => {
    const cur = activeIdRef.current;
    if (!cur || !online || !callbacksRef.current.onRegenerateMessage || msgActionInFlightRef.current) return;
    msgActionInFlightRef.current = true;
    Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light).catch(() => {});
    try {
      await callbacksRef.current.onRegenerateMessage(cur, msgId);
      if (!mountedRef.current) return;
      await fetchDetailSafe(cur);
    } catch (e) {
      if (!mountedRef.current) return;
      Alert.alert('重新生成失败', e instanceof Error ? e.message : String(e));
    } finally {
      msgActionInFlightRef.current = false;
    }
  }, [online, fetchDetailSafe]);

  const handleConvertAuto = useCallback(
    (seed: string) => {
      onClose();
      onConvertToAutomation(seed);
    },
    [onClose, onConvertToAutomation],
  );

  const handleConfirmDeleteSession = (sess: ChatSession) => {
    Alert.alert('确认删除对话', `删除「${sess.title || '新对话'}」后将清空该会话全部聊天记录。`, [
      { text: '取消', style: 'cancel' },
      {
        text: '删除',
        style: 'destructive',
        onPress: () => {
          listReqSeqRef.current++;
          void callbacksRef.current
            .onDeleteSession(sess.id)
            .then(async () => {
              if (!mountedRef.current) return;
              const seq = ++listReqSeqRef.current;
              if (activeIdRef.current === sess.id) {
                detailReqSeqRef.current++;
                activeIdRef.current = '';
                setActiveId('');
                setDetail(null);
                setLoadError(null);
              }
              const next = await callbacksRef.current.onListSessions();
              if (!mountedRef.current || seq !== listReqSeqRef.current) return;
              setSessions(next);
            })
            .catch(e => {
              if (mountedRef.current) Alert.alert('删除失败', e instanceof Error ? e.message : String(e));
            });
        },
      },
    ]);
  };

  const handleCommitRename = async (sessId: string) => {
    const nextTitle = renameText.trim();
    setRenamingId('');
    if (!nextTitle || !online || msgActionInFlightRef.current) return;
    msgActionInFlightRef.current = true;
    try {
      const updated = await callbacksRef.current.onUpdateSession({ id: sessId, title: nextTitle });
      if (!mountedRef.current) return;
      setSessions(prev => prev.map(s => (s.id === updated.id ? { ...s, ...updated } : s)));
      setDetail(prev => (prev && prev.session.id === updated.id ? { ...prev, session: { ...prev.session, ...updated } } : prev));
    } catch (e) {
      if (!mountedRef.current) return;
      Alert.alert('重命名失败', e instanceof Error ? e.message : String(e));
    } finally {
      msgActionInFlightRef.current = false;
    }
  };

  const showQuickCtxRef =
    Boolean(contextRefSuggestion?.id) &&
    !pendingRefs.some(r => r.kind === contextRefSuggestion?.kind && r.id === contextRefSuggestion?.id);

  const activeRepoName = useMemo(() => {
    const rp = (currentMeta.repoPath || '').trim();
    if (!rp) return '无仓库';
    const hit = repos.find(r => r.path === rp);
    return hit?.name || rp.split(/[\\/]/).pop() || rp;
  }, [currentMeta.repoPath, repos]);

  const activeStationName = useMemo(() => {
    const sid = (currentMeta.stationId || '').trim();
    if (!sid) return '自动引擎';
    return stations.find(s => s.id === sid)?.name || sid;
  }, [currentMeta.stationId, stations]);

  const messagesRef = useRef<ChatMessage[]>(messages);
  messagesRef.current = messages;

  const renderMessageItem = useCallback(
    ({ item, index }: { item: ChatMessage; index: number }) => {
      const prev = index > 0 ? messagesRef.current[index - 1] : undefined;
      return (
        <ChatMessageRow
          msg={item}
          prevUserText={prev?.role === 'user' ? prev.content : undefined}
          repoPath={currentMeta.repoPath}
          theme={theme}
          busy={isRunning || sending}
          onRegenerate={onRegenerateMessage ? handleRegenerate : undefined}
          onConvertTask={handleConvertTask}
          onConvertAuto={handleConvertAuto}
        />
      );
    },
    [
      currentMeta.repoPath,
      theme,
      isRunning,
      sending,
      onRegenerateMessage,
      handleRegenerate,
      handleConvertTask,
      handleConvertAuto,
    ],
  );

  const fallbackStreamingText =
    detail?.session?.id === activeId ? detail.streamingText || '' : '';
  const fallbackStreamingEngine =
    detail?.session?.id === activeId ? detail.streamingEngine || '' : '';

  const listFooterComponent = useMemo(
    () => (
      <ChatStreamFooter
        activeId={activeId}
        isRunning={isRunning}
        isLocalRunning={isLocalRunning}
        isRemoteRunning={isRemoteRunning}
        remoteHostLabel={remoteHostLabel}
        sending={sending}
        fallbackText={fallbackStreamingText}
        fallbackEngine={fallbackStreamingEngine}
        repoPath={currentMeta.repoPath}
        theme={theme}
      />
    ),
    [
      activeId,
      isRunning,
      isLocalRunning,
      isRemoteRunning,
      remoteHostLabel,
      sending,
      fallbackStreamingText,
      fallbackStreamingEngine,
      currentMeta.repoPath,
      theme,
    ],
  );

  const headerBg =
    Platform.OS === 'android'
      ? resolveAndroidBlurSurfaceBg(theme.railBg, theme.mode, false)
      : theme.railBg;
  const composerBg =
    Platform.OS === 'android'
      ? resolveAndroidOpaqueSurfaceBg(theme)
      : theme.glassBgStrong;
  const hasDraft = Boolean(input.trim() || pendingImgs.length > 0);
  const showComposerActBar = hasDraft && (isRunning || queuedMessages.length > 0);

  return (
    <OverlayPortal visible={visible} zIndex={155} onRequestClose={onClose}>
      <LiquidBackdrop theme={theme}>
        <SafeAreaView style={styles.safe} edges={['top']}>
          <KeyboardAvoidingView
            style={styles.flex1}
            behavior={Platform.OS === 'ios' ? 'padding' : 'height'}
            keyboardVerticalOffset={0}
          >
            {/* Header */}
            <View
              style={[
                styles.header,
                {
                  borderBottomColor: theme.glassBorder,
                  backgroundColor: headerBg,
                  overflow: 'hidden',
                },
              ]}
            >
              <GlassBlurLayer theme={theme} />
              <Pressable
                onPress={onClose}
                style={[styles.circleBtn, { backgroundColor: theme.sub, borderColor: theme.border }]}
                hitSlop={6}
              >
                <Ionicons name="close" size={18} color={theme.text1} />
              </Pressable>
              <Pressable
                onPress={() => setSessionsSheetOpen(true)}
                style={styles.headerMid}
              >
                <View style={{ flexDirection: 'row', alignItems: 'center', gap: 4 }}>
                  <Ionicons name="sparkles" size={14} color={theme.accent} />
                  <Text style={[styles.headerTitle, { color: theme.text1 }]} numberOfLines={1}>
                    {currentMeta.title || '星舵助手'}
                  </Text>
                  <Ionicons name="chevron-down" size={14} color={theme.text3} />
                </View>
                <Text style={{ color: theme.text3, fontSize: 11 }}>
                  {sessions.length} 个会话 · 桌面端实时同步
                </Text>
              </Pressable>
              <Pressable
                onPress={handleNewChat}
                style={[styles.circleBtn, { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder }]}
                hitSlop={6}
              >
                <Ionicons name="add" size={20} color={theme.accent} />
              </Pressable>
            </View>

            {/* Context Capsules Strip */}
            <View style={[styles.capsuleStrip, { borderBottomColor: theme.border }]}>
              <ScrollView horizontal showsHorizontalScrollIndicator={false} contentContainerStyle={styles.capsuleRow}>
                <Pressable
                  onPress={() => void updateMetaPatch({ includeWorkspaceCtx: currentMeta.includeWorkspaceCtx === false })}
                  style={[
                    styles.capsule,
                    {
                      backgroundColor: currentMeta.includeWorkspaceCtx !== false ? theme.accentSoft : theme.sub,
                      borderColor: currentMeta.includeWorkspaceCtx !== false ? theme.accent : theme.border,
                    },
                  ]}
                >
                  <Ionicons
                    name="layers-outline"
                    size={13}
                    color={currentMeta.includeWorkspaceCtx !== false ? theme.accent : theme.text3}
                  />
                  <Text
                    style={{
                      color: currentMeta.includeWorkspaceCtx !== false ? theme.accent : theme.text2,
                      fontSize: 12,
                      fontWeight: currentMeta.includeWorkspaceCtx !== false ? '700' : '500',
                    }}
                  >
                    工作概览
                  </Text>
                </Pressable>
                <Pressable
                  onPress={() => setRepoSheetOpen(true)}
                  style={[
                    styles.capsule,
                    {
                      backgroundColor: currentMeta.repoPath ? theme.accentSoft : theme.sub,
                      borderColor: currentMeta.repoPath ? theme.accent : theme.border,
                    },
                  ]}
                >
                  <Ionicons
                    name="git-branch-outline"
                    size={13}
                    color={currentMeta.repoPath ? theme.accent : theme.text3}
                  />
                  <Text
                    style={{
                      color: currentMeta.repoPath ? theme.accent : theme.text2,
                      fontSize: 12,
                      fontWeight: currentMeta.repoPath ? '700' : '500',
                    }}
                  >
                    {currentMeta.repoPath ? `只读 · ${activeRepoName}` : '关联仓库'}
                  </Text>
                </Pressable>
                <Pressable
                  onPress={() => setEngineSheetOpen(true)}
                  style={[
                    styles.capsule,
                    {
                      backgroundColor: currentMeta.stationId ? theme.accentSoft : theme.sub,
                      borderColor: currentMeta.stationId ? theme.accent : theme.border,
                    },
                  ]}
                >
                  <Ionicons
                    name="hardware-chip-outline"
                    size={13}
                    color={currentMeta.stationId ? theme.accent : theme.text3}
                  />
                  <Text
                    style={{
                      color: currentMeta.stationId ? theme.accent : theme.text2,
                      fontSize: 12,
                      fontWeight: currentMeta.stationId ? '700' : '500',
                    }}
                  >
                    {activeStationName}
                  </Text>
                </Pressable>
                {isRemoteRunning && (
                  <View
                    style={[
                      styles.capsule,
                      {
                        backgroundColor: theme.accentSoft,
                        borderColor: theme.accentBorder,
                      },
                    ]}
                  >
                    <Ionicons name="desktop-outline" size={12.5} color={theme.accent} />
                    <Text
                      style={{ color: theme.accent, fontSize: 12, fontWeight: '700' }}
                      numberOfLines={1}
                    >
                      {remoteHostLabel || '远端主机'}
                    </Text>
                  </View>
                )}
              </ScrollView>
            </View>

            {loadError ? (
              <Pressable
                onPress={() => {
                  setLoadError(null);
                  if (sessions.length === 0) {
                    void refreshSessions(!activeIdRef.current);
                  } else if (activeIdRef.current) {
                    void fetchDetailSafe(activeIdRef.current);
                  } else {
                    void refreshSessions(false);
                  }
                }}
                style={[
                  styles.loadErrBanner,
                  {
                    backgroundColor: theme.errSoft,
                    borderBottomColor: theme.border,
                  },
                ]}
              >
                <Ionicons name="alert-circle-outline" size={15} color={theme.err} />
                <Text style={[styles.loadErrTxt, { color: theme.err }]} numberOfLines={2}>
                  加载失败，点击重试{loadError ? `（${loadError}）` : ''}
                </Text>
                <Ionicons name="refresh-outline" size={15} color={theme.err} />
              </Pressable>
            ) : null}

            {/* Messages */}
            <FlatList
              ref={scrollRef}
              data={messages}
              keyExtractor={chatMessageKeyExtractor}
              renderItem={renderMessageItem}
              style={styles.flex1}
              contentContainerStyle={styles.msgList}
              keyboardShouldPersistTaps="handled"
              scrollEventThrottle={120}
              windowSize={7}
              maxToRenderPerBatch={12}
              initialNumToRender={16}
              onScroll={e => {
                const { layoutMeasurement, contentOffset, contentSize } = e.nativeEvent;
                nearBottomRef.current = layoutMeasurement.height + contentOffset.y >= contentSize.height - 80;
              }}
              onContentSizeChange={() => {
                if (nearBottomRef.current) {
                  scrollRef.current?.scrollToEnd({ animated: true });
                }
              }}
              ListEmptyComponent={
                !isRunning && !sending ? (
                  <View style={styles.emptyWrap}>
                    <View style={[styles.emptyIcon, { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder }]}>
                      <Ionicons name="sparkles" size={24} color={theme.accent} />
                    </View>
                    <Text style={[styles.emptyTitle, { color: theme.text1 }]}>{getMobileGreeting()}</Text>
                    <View style={styles.startersWrap}>
                      {STARTER_PROMPTS.map((st, idx) => (
                        <Pressable
                          key={idx}
                          disabled={sending}
                          onPress={() => {
                            if (sendingRef.current) return;
                            if (st.autoSend) void handleSend(st.text);
                            else setInput(st.text);
                          }}
                          style={[
                            styles.starterChip,
                            { backgroundColor: theme.card, borderColor: theme.border, opacity: sending ? 0.6 : 1 },
                          ]}
                        >
                          <Text style={{ color: theme.text1, fontSize: 12.5 }}>{st.label}</Text>
                        </Pressable>
                      ))}
                    </View>
                  </View>
                ) : null
              }
              ListFooterComponent={listFooterComponent}
            />

            {/* Composer */}
            <View
              style={[
                styles.composerWrap,
                {
                  borderTopColor: theme.border,
                  backgroundColor: composerBg,
                  paddingBottom: Math.max(insets.bottom, 12) + 8,
                  overflow: 'hidden',
                },
              ]}
            >
              <GlassBlurLayer theme={theme} strong />
              <GlassTopSheen theme={theme} inset={12} />
              {queuedMessages.length > 0 && (
                <View style={[styles.queueTray, { backgroundColor: theme.card, borderColor: theme.border }]}>
                  <View style={styles.queueHd}>
                    <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '700' }}>
                      待发队列 ({queuedMessages.length})
                    </Text>
                    <Pressable onPress={() => void handleClearQueued()} hitSlop={6}>
                      <Text style={{ color: theme.text3, fontSize: 11.5 }}>清空</Text>
                    </Pressable>
                  </View>
                  <ScrollView style={{ maxHeight: 120 }} contentContainerStyle={{ gap: 5 }}>
                    {queuedMessages.map((qm, qIdx) => {
                      const isEd = editingQueuedId === qm.id;
                      return (
                        <View key={qm.id} style={[styles.queueItem, { backgroundColor: theme.sub, borderColor: isEd ? theme.accent : theme.border }]}>
                          <Text style={{ color: theme.accent, fontSize: 11, fontWeight: '700' }}>#{qIdx + 1}</Text>
                          {isEd ? (
                            <>
                              <TextInput
                                style={[styles.queueEditInp, { color: theme.text1, backgroundColor: theme.card, borderColor: theme.accent }]}
                                value={editingQueuedText}
                                onChangeText={setEditingQueuedText}
                                autoFocus
                                returnKeyType="done"
                                onSubmitEditing={() => void handleSaveQueuedEdit(qm.id)}
                              />
                              <Pressable
                                hitSlop={6}
                                onPress={() => void handleSaveQueuedEdit(qm.id)}
                                style={[styles.queueBtn, { backgroundColor: theme.accent }]}
                              >
                                <Text style={{ color: theme.accentFg, fontSize: 11, fontWeight: '600' }}>存</Text>
                              </Pressable>
                              <Pressable
                                hitSlop={6}
                                onPress={() => { setEditingQueuedId(''); setEditingQueuedText(''); }}
                                style={[styles.queueBtn, { borderColor: theme.border, borderWidth: StyleSheet.hairlineWidth }]}
                              >
                                <Text style={{ color: theme.text3, fontSize: 11 }}>取消</Text>
                              </Pressable>
                            </>
                          ) : (
                            <>
                              <Pressable
                                style={{ flex: 1, minWidth: 0, flexDirection: 'row', alignItems: 'center', gap: 6 }}
                                onPress={() => { setEditingQueuedId(qm.id); setEditingQueuedText(qm.content || ''); }}
                              >
                                <Text style={{ color: theme.text1, fontSize: 12, flex: 1 }} numberOfLines={1}>
                                  {qm.content || '（附件消息）'}
                                </Text>
                                {qm.attachments && qm.attachments.length > 0 ? (
                                  <View
                                    style={[
                                      styles.queueAttBadge,
                                      { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder },
                                    ]}
                                  >
                                    <Ionicons
                                      name={qm.attachments.some(a => a.isImage) ? 'image-outline' : 'attach-outline'}
                                      size={11}
                                      color={theme.accent}
                                    />
                                    <Text style={{ color: theme.accent, fontSize: 10.5, fontWeight: '700' }}>
                                      {qm.attachments.length}
                                    </Text>
                                  </View>
                                ) : null}
                              </Pressable>
                              {queuedMessages.length > 1 && (
                                <>
                                  <Pressable
                                    hitSlop={6}
                                    disabled={qIdx === 0}
                                    onPress={() => void handleMoveQueued(qm.id, -1)}
                                    style={[styles.queueMiniIco, { opacity: qIdx === 0 ? 0.3 : 1 }]}
                                  >
                                    <Ionicons name="chevron-up" size={14} color={theme.text2} />
                                  </Pressable>
                                  <Pressable
                                    hitSlop={6}
                                    disabled={qIdx === queuedMessages.length - 1}
                                    onPress={() => void handleMoveQueued(qm.id, 1)}
                                    style={[styles.queueMiniIco, { opacity: qIdx === queuedMessages.length - 1 ? 0.3 : 1 }]}
                                  >
                                    <Ionicons name="chevron-down" size={14} color={theme.text2} />
                                  </Pressable>
                                </>
                              )}
                              <Pressable
                                hitSlop={6}
                                onPress={() => void handleSendQueuedNow(qm.id)}
                                style={[styles.queueBtn, { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder, borderWidth: StyleSheet.hairlineWidth }]}
                              >
                                <Text style={{ color: theme.accent, fontSize: 11, fontWeight: '600' }}>立即发</Text>
                              </Pressable>
                              <Pressable
                                hitSlop={6}
                                onPress={() => void handleRemoveQueued(qm.id)}
                                style={styles.queueMiniIco}
                              >
                                <Ionicons name="close" size={14} color={theme.text3} />
                              </Pressable>
                            </>
                          )}
                        </View>
                      );
                    })}
                  </ScrollView>
                </View>
              )}

              {(showQuickCtxRef || pendingRefs.length > 0 || pendingImgs.length > 0) && (
                <ScrollView horizontal showsHorizontalScrollIndicator={false} contentContainerStyle={styles.pendingStrip}>
                  {showQuickCtxRef && contextRefSuggestion && (
                    <Pressable
                      onPress={() => setPendingRefs(prev => [...prev, contextRefSuggestion])}
                      style={[styles.refPill, { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder }]}
                    >
                      <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '600' }}>
                        + 引用当前{contextRefSuggestion.kind === 'codereview' ? '评审' : '任务'}
                      </Text>
                    </Pressable>
                  )}
                  {pendingRefs.map((r, i) => (
                    <Pressable
                      key={`${r.kind}:${r.id}`}
                      onPress={() => setPendingRefs(prev => prev.filter((_, idx) => idx !== i))}
                      style={[styles.refPill, { backgroundColor: theme.sub, borderColor: theme.border }]}
                    >
                      <Text style={{ color: theme.accent, fontSize: 11.5 }}>
                        @{r.kind === 'codereview' ? 'MR' : '任务'} {r.label} ×
                      </Text>
                    </Pressable>
                  ))}
                  {pendingImgs.map((img, i) => (
                    <View
                      key={img.id}
                      style={[styles.refPill, { backgroundColor: theme.sub, borderColor: theme.border, paddingRight: 6 }]}
                    >
                      <Pressable
                        accessibilityLabel={`预览待发图片 ${img.name}`}
                        onPress={() => openImagePreview(img.previewUri, { title: img.name })}
                        style={{ flexDirection: 'row', alignItems: 'center', gap: 5 }}
                      >
                        <Image source={{ uri: img.previewUri }} style={{ width: 18, height: 18, borderRadius: 4 }} />
                        <Text style={{ color: theme.text2, fontSize: 11.5, maxWidth: 110 }} numberOfLines={1}>
                          {img.name}
                        </Text>
                      </Pressable>
                      <Pressable
                        accessibilityLabel="移除待发图片"
                        onPress={() => setPendingImgs(prev => prev.filter((_, idx) => idx !== i))}
                        hitSlop={8}
                        style={{ paddingLeft: 2 }}
                      >
                        <Ionicons name="close-circle" size={14} color={theme.text3} />
                      </Pressable>
                    </View>
                  ))}
                </ScrollView>
              )}

              {showComposerActBar && (
                <View style={[styles.composerActBar, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                  <View style={styles.composerActMeta}>
                    <Ionicons
                      name={isRunning ? 'sparkles-outline' : 'layers-outline'}
                      size={13}
                      color={theme.accent}
                    />
                    <Text
                      style={{ color: theme.text2, fontSize: 11.5, fontWeight: '600', flexShrink: 1 }}
                      numberOfLines={1}
                    >
                      {isRunning ? '回复中' : '待发队列'}
                    </Text>
                  </View>
                  <View style={styles.composerActBtns}>
                    <GlassButton
                      theme={theme}
                      variant="primary"
                      size="sm"
                      label="排队"
                      disabled={!online || sending}
                      onPress={() => void handleSend(undefined, 'queue')}
                    />
                    <GlassButton
                      theme={theme}
                      variant="glass"
                      size="sm"
                      label="立即发"
                      disabled={!online || sending}
                      onPress={() => void handleSend(undefined, 'now')}
                    />
                    {isRunning && (
                      <GlassButton
                        theme={theme}
                        variant="danger"
                        size="sm"
                        label={stopping ? '停止中…' : '停止'}
                        disabled={stopping}
                        onPress={() => void handleStop()}
                      />
                    )}
                  </View>
                </View>
              )}

              <View style={[styles.inputRow, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                <Pressable onPress={openRefPicker} style={styles.toolIcon}>
                  <Ionicons name="at-outline" size={20} color={theme.text2} />
                </Pressable>
                <Pressable onPress={() => void handlePickImage()} style={styles.toolIcon}>
                  <Ionicons name="image-outline" size={19} color={theme.text2} />
                </Pressable>
                <TextInput
                  style={[styles.textInput, { color: theme.text1 }]}
                  value={input}
                  onChangeText={setInput}
                  placeholder={
                    !online
                      ? '未连接到桌面端'
                      : isRunning
                        ? '可继续输入加入排队，或点停止…'
                        : '输入问题，或点 @ 引用任务/评审…'
                  }
                  placeholderTextColor={theme.text3}
                  editable={online && !sending}
                  multiline
                />
                {showComposerActBar ? null : isRunning ? (
                  <GlassButton
                    theme={theme}
                    variant="danger"
                    size="sm"
                    label={stopping ? '停止中…' : '停止'}
                    disabled={stopping}
                    onPress={() => void handleStop()}
                  />
                ) : (
                  <GlassButton
                    theme={theme}
                    variant="primary"
                    size="sm"
                    icon={sending ? undefined : 'arrow-up'}
                    label={sending ? '发送中…' : '发送'}
                    disabled={!online || sending || !hasDraft}
                    onPress={() => void handleSend(undefined, 'now')}
                  />
                )}
              </View>
            </View>
          </KeyboardAvoidingView>

          {/* Session Switcher BottomSheet (zIndex > ChatModal's 155) */}
          <BottomSheet
            visible={sessionsSheetOpen}
            zIndex={180}
            theme={theme}
            title={`对话历史 (${sessions.length})`}
            onClose={() => {
              setSessionsSheetOpen(false);
              setRenamingId('');
            }}
          >
            <ScrollView style={{ maxHeight: 420 }} contentContainerStyle={{ gap: 8, paddingBottom: 16 }}>
              <GlassButton theme={theme} variant="primary" size="sm" icon="add" label="新建对话" onPress={handleNewChat} />
              {sessions.map(s => {
                const active = s.id === activeId;
                const isRen = renamingId === s.id;
                return (
                  <Pressable
                    key={s.id}
                    onPress={() => {
                      if (isRen) return;
                      setSessionsSheetOpen(false);
                      listReqSeqRef.current++;
                      setLoadError(null);
                      activeIdRef.current = s.id;
                      setActiveId(s.id);
                      void fetchDetailSafe(s.id);
                    }}
                    style={[
                      styles.sheetRow,
                      {
                        backgroundColor: active ? theme.accentSoft : theme.sub,
                        borderColor: active ? theme.accent : theme.border,
                      },
                    ]}
                  >
                    <View style={{ flex: 1, minWidth: 0, gap: 2 }}>
                      {isRen ? (
                        <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                          <TextInput
                            style={[styles.renameInput, { backgroundColor: theme.card, borderColor: theme.accent, color: theme.text1 }]}
                            value={renameText}
                            onChangeText={setRenameText}
                            autoFocus
                            returnKeyType="done"
                            onSubmitEditing={() => void handleCommitRename(s.id)}
                          />
                          <Pressable
                            onPress={() => void handleCommitRename(s.id)}
                            style={[styles.sheetIconBtn, { backgroundColor: theme.accentSoft }]}
                          >
                            <Ionicons name="checkmark" size={16} color={theme.accent} />
                          </Pressable>
                        </View>
                      ) : (
                        <>
                          <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                            <Text style={{ color: theme.text1, fontSize: 13.5, fontWeight: '600', flexShrink: 1 }} numberOfLines={1}>
                              {s.pinned ? '★ ' : ''}{s.title || '新对话'}
                            </Text>
                            {s.remoteRunning && (
                              <View
                                style={[
                                  styles.remoteHostPill,
                                  { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder },
                                ]}
                              >
                                <Ionicons name="desktop-outline" size={10} color={theme.accent} />
                                <Text style={{ color: theme.accent, fontSize: 10, fontWeight: '700' }} numberOfLines={1}>
                                  {s.activeHostId
                                    ? resolvePeerHostName(
                                        s.activeHostId,
                                        syncSpace?.peers,
                                        undefined,
                                        memberAliases || syncSpace?.memberAliases,
                                      )
                                    : '远端生成中'}
                                </Text>
                              </View>
                            )}
                          </View>
                          {Boolean(s.lastPreview) && (
                            <Text style={{ color: theme.text3, fontSize: 11.5 }} numberOfLines={1}>
                              {s.lastPreview}
                            </Text>
                          )}
                        </>
                      )}
                    </View>
                    {!isRen && (
                      <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                        <Pressable
                          onPress={e => {
                            e.stopPropagation();
                            void callbacksRef.current
                              .onUpdateSession({ id: s.id, pinned: !s.pinned })
                              .then(() => refreshSessions(false))
                              .catch(err => Alert.alert('操作失败', err instanceof Error ? err.message : String(err)));
                          }}
                          style={[styles.sheetIconBtn, { backgroundColor: theme.card }]}
                        >
                          <Ionicons name={s.pinned ? 'star' : 'star-outline'} size={16} color={s.pinned ? theme.warn : theme.text3} />
                        </Pressable>
                        <Pressable
                          onPress={e => {
                            e.stopPropagation();
                            setRenamingId(s.id);
                            setRenameText(s.title || '');
                          }}
                          style={[styles.sheetIconBtn, { backgroundColor: theme.card }]}
                        >
                          <Ionicons name="pencil-outline" size={15} color={theme.text2} />
                        </Pressable>
                        <Pressable
                          onPress={e => {
                            e.stopPropagation();
                            handleConfirmDeleteSession(s);
                          }}
                          style={[styles.sheetIconBtn, { backgroundColor: theme.errSoft }]}
                        >
                          <Ionicons name="trash-outline" size={15} color={theme.err} />
                        </Pressable>
                      </View>
                    )}
                  </Pressable>
                );
              })}
            </ScrollView>
          </BottomSheet>

          {/* @Reference Picker BottomSheet */}
          <BottomSheet
            visible={refSheetOpen}
            zIndex={180}
            theme={theme}
            title="引用任务或代码评审"
            onClose={() => setRefSheetOpen(false)}
          >
            <View style={{ gap: 10 }}>
              <TextInput
                style={[styles.sheetSearch, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
                value={refQuery}
                onChangeText={handleSearchRefText}
                placeholder="搜索任务标题、编号或 MR…"
                placeholderTextColor={theme.text3}
              />
              <ScrollView style={{ maxHeight: 340 }} contentContainerStyle={{ gap: 6, paddingBottom: 16 }}>
                {refItems.map(it => (
                  <Pressable
                    key={`${it.kind}:${it.id}`}
                    onPress={() => {
                      if (!pendingRefs.some(r => r.kind === it.kind && r.id === it.id)) {
                        setPendingRefs(prev => [...prev, it]);
                      }
                      setRefSheetOpen(false);
                    }}
                    style={[styles.sheetRow, { backgroundColor: theme.sub, borderColor: theme.border }]}
                  >
                    <View style={{ flex: 1, minWidth: 0 }}>
                      <Text style={{ color: theme.text1, fontSize: 13, fontWeight: '600' }} numberOfLines={1}>
                        [{it.kind === 'codereview' ? 'MR' : '任务'}] {it.label}
                      </Text>
                      {Boolean(it.sub) && (
                        <Text style={{ color: theme.text3, fontSize: 11 }}>{it.sub}</Text>
                      )}
                    </View>
                  </Pressable>
                ))}
                {refItems.length === 0 && (
                  <Text style={{ color: theme.text3, textAlign: 'center', paddingVertical: 18, fontSize: 12.5 }}>
                    未找到匹配项
                  </Text>
                )}
              </ScrollView>
            </View>
          </BottomSheet>

          {/* Repo Picker Sheet */}
          <BottomSheet visible={repoSheetOpen} zIndex={180} theme={theme} title="只读关联本地仓库" onClose={() => setRepoSheetOpen(false)}>
            <ScrollView style={{ maxHeight: 340 }} contentContainerStyle={{ gap: 6, paddingBottom: 16 }}>
              {[{ name: '不关联仓库', path: '' }, ...repos].map(r => {
                const active = (currentMeta.repoPath || '') === r.path;
                return (
                  <Pressable
                    key={r.path || '__none__'}
                    onPress={() => {
                      setRepoSheetOpen(false);
                      void updateMetaPatch({ repoPath: r.path });
                    }}
                    style={[
                      styles.sheetRow,
                      {
                        backgroundColor: active ? theme.accentSoft : theme.sub,
                        borderColor: active ? theme.accent : theme.border,
                      },
                    ]}
                  >
                    <View style={{ flex: 1, minWidth: 0 }}>
                      <Text style={{ color: active ? theme.accent : theme.text1, fontSize: 13, fontWeight: '600' }}>
                        {r.name}
                      </Text>
                      {Boolean(r.path) && (
                        <Text style={{ color: theme.text3, fontSize: 11 }} numberOfLines={1}>
                          {r.path}
                        </Text>
                      )}
                    </View>
                  </Pressable>
                );
              })}
            </ScrollView>
          </BottomSheet>

          {/* Engine Picker Sheet */}
          <BottomSheet visible={engineSheetOpen} zIndex={180} theme={theme} title="选择对话 AI 引擎" onClose={() => setEngineSheetOpen(false)}>
            <ScrollView style={{ maxHeight: 340 }} contentContainerStyle={{ gap: 6, paddingBottom: 16 }}>
              {[{ id: '', name: '自动选择（推荐）' }, ...stations.filter(s => s.ready)].map(st => {
                const active = (currentMeta.stationId || '') === st.id;
                return (
                  <Pressable
                    key={st.id || '__auto__'}
                    onPress={() => {
                      setEngineSheetOpen(false);
                      void updateMetaPatch({ stationId: st.id });
                    }}
                    style={[
                      styles.sheetRow,
                      {
                        backgroundColor: active ? theme.accentSoft : theme.sub,
                        borderColor: active ? theme.accent : theme.border,
                      },
                    ]}
                  >
                    <Text style={{ color: active ? theme.accent : theme.text1, fontSize: 13.5, fontWeight: '600' }}>
                      {st.name}
                    </Text>
                  </Pressable>
                );
              })}
            </ScrollView>
          </BottomSheet>
        </SafeAreaView>
      </LiquidBackdrop>
    </OverlayPortal>
  );
}

const styles = StyleSheet.create({
  safe: { flex: 1 },
  flex1: { flex: 1 },
  header: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 10,
    paddingHorizontal: 14,
    paddingVertical: 10,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  headerMid: { flex: 1, minWidth: 0, alignItems: 'center', paddingVertical: 2 },
  headerTitle: { fontSize: 15.5, fontWeight: '700', maxWidth: 210 },
  circleBtn: {
    width: 38,
    height: 38,
    borderRadius: 19,
    alignItems: 'center',
    justifyContent: 'center',
  },
  capsuleStrip: {
    borderBottomWidth: StyleSheet.hairlineWidth,
    paddingVertical: 8,
  },
  capsuleRow: {
    paddingHorizontal: 14,
    gap: 8,
    alignItems: 'center',
  },
  capsule: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    paddingHorizontal: 12,
    minHeight: 34,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  loadErrBanner: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingHorizontal: 14,
    paddingVertical: 8,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  loadErrTxt: {
    flex: 1,
    fontSize: 12.5,
    fontWeight: '600',
  },
  msgList: {
    paddingHorizontal: 16,
    paddingTop: 14,
    paddingBottom: 22,
    gap: 16,
    flexGrow: 1,
  },
  emptyWrap: {
    flex: 1,
    alignItems: 'center',
    justifyContent: 'center',
    gap: 14,
    paddingVertical: 40,
  },
  emptyIcon: {
    width: 52,
    height: 52,
    borderRadius: 16,
    borderWidth: StyleSheet.hairlineWidth,
    alignItems: 'center',
    justifyContent: 'center',
  },
  emptyTitle: { fontSize: 17, fontWeight: '700' },
  startersWrap: {
    flexDirection: 'row',
    flexWrap: 'wrap',
    justifyContent: 'center',
    gap: 8,
    paddingHorizontal: 8,
  },
  starterChip: {
    paddingHorizontal: 14,
    paddingVertical: 9,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  msgRow: { gap: 6 },
  msgUser: { alignItems: 'flex-end' },
  msgAssistant: { alignItems: 'flex-start' },
  bubble: {
    paddingHorizontal: 13,
    paddingVertical: 10,
    borderRadius: RADIUS.lg,
    borderWidth: StyleSheet.hairlineWidth,
  },
  userBubble: {
    maxWidth: '86%',
    alignSelf: 'flex-end',
  },
  assistantCanvas: {
    width: '100%',
    paddingVertical: 2,
  },
  assistantErrBox: {
    width: '100%',
    paddingHorizontal: 12,
    paddingVertical: 9,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
  },
  refWrap: { flexDirection: 'row', flexWrap: 'wrap', gap: 5, justifyContent: 'flex-end' },
  chatImgWrap: {
    flexDirection: 'row',
    flexWrap: 'wrap',
    gap: 6,
    justifyContent: 'flex-end',
    maxWidth: '86%',
  },
  chatImgThumbBox: {
    width: 170,
    maxWidth: '100%',
  },
  queueAttBadge: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 2,
    paddingHorizontal: 5,
    paddingVertical: 1,
    borderRadius: RADIUS.pill,
  },
  refPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 10,
    minHeight: 28,
    borderRadius: RADIUS.pill,
  },
  msgFoot: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    flexWrap: 'wrap',
    width: '100%',
    paddingHorizontal: 2,
    rowGap: 6,
    columnGap: 8,
  },
  msgActs: {
    flexDirection: 'row',
    alignItems: 'center',
    flexWrap: 'wrap',
    gap: 6,
    flexShrink: 1,
  },
  miniAct: {
    paddingHorizontal: 10,
    minHeight: 30,
    justifyContent: 'center',
    borderRadius: RADIUS.pill,
  },
  thinkingBox: {
    flexDirection: 'row',
    alignItems: 'center',
    flexWrap: 'wrap',
    gap: 8,
    paddingHorizontal: 12,
    paddingVertical: 9,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    alignSelf: 'flex-start',
    maxWidth: '100%',
  },
  remoteHostPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 3,
    paddingHorizontal: 7,
    paddingVertical: 2,
    borderRadius: RADIUS.pill,
  },
  streamMdStack: {
    gap: 11,
  },
  composerWrap: {
    borderTopWidth: StyleSheet.hairlineWidth,
    paddingHorizontal: 14,
    paddingTop: 10,
    gap: 8,
  },
  queueTray: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.md,
    paddingHorizontal: 10,
    paddingVertical: 7,
    gap: 6,
  },
  queueHd: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
  },
  queueItem: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingHorizontal: 8,
    paddingVertical: 5,
    borderRadius: RADIUS.sm,
    borderWidth: StyleSheet.hairlineWidth,
  },
  queueEditInp: {
    flex: 1,
    minHeight: 28,
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 5,
    paddingHorizontal: 7,
    paddingVertical: 3,
    fontSize: 12,
  },
  queueBtn: {
    paddingHorizontal: 7,
    paddingVertical: 3,
    borderRadius: 6,
  },
  queueMiniIco: {
    width: 24,
    height: 24,
    alignItems: 'center',
    justifyContent: 'center',
  },
  pendingStrip: { gap: 6, alignItems: 'center', paddingBottom: 2 },
  composerActBar: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    flexWrap: 'wrap',
    rowGap: 6,
    columnGap: 8,
    paddingHorizontal: 10,
    paddingVertical: 6,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
  },
  composerActMeta: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    flexShrink: 1,
    minWidth: 0,
  },
  composerActBtns: {
    flexDirection: 'row',
    alignItems: 'center',
    flexWrap: 'wrap',
    gap: 6,
  },
  inputRow: {
    flexDirection: 'row',
    alignItems: 'flex-end',
    gap: 4,
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.lg,
    paddingHorizontal: 6,
    paddingVertical: 6,
  },
  toolIcon: {
    width: 36,
    height: 36,
    borderRadius: 18,
    alignItems: 'center',
    justifyContent: 'center',
  },
  textInput: {
    flex: 1,
    minHeight: 36,
    maxHeight: 110,
    fontSize: 13.5,
    lineHeight: 19,
    paddingVertical: 7,
  },
  sheetRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 10,
    paddingHorizontal: 12,
    paddingVertical: 10,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
  },
  sheetIconBtn: {
    width: 36,
    height: 36,
    borderRadius: 18,
    alignItems: 'center',
    justifyContent: 'center',
  },
  renameInput: {
    flex: 1,
    height: 36,
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.sm,
    paddingHorizontal: 10,
    fontSize: 13,
  },
  sheetSearch: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.md,
    paddingHorizontal: 12,
    height: 40,
    fontSize: 13.5,
  },
});
