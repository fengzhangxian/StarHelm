import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  ActivityIndicator,
  Alert,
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
import * as ImagePicker from 'expo-image-picker';
import { Ionicons } from '@expo/vector-icons';
import { OverlayPortal } from '../context/OverlayPortalContext';
import { BottomSheet } from './BottomSheet';
import { GlassButton, GlassSurface, LiquidBackdrop } from './LiquidGlass';
import { MarkdownView } from './MarkdownView';
import { RADIUS, type ThemePalette } from '../theme';
import type {
  ChatMessage,
  ChatReference,
  ChatSession,
  ChatSessionDetail,
  MobileStationOption,
  RepoEntry,
} from '../types';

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
  contextRefSuggestion?: ChatReference | null;
  eventTick: number;
  onClose: () => void;
  onListSessions: () => Promise<ChatSession[]>;
  onGetSession: (id: string) => Promise<ChatSessionDetail>;
  onUpdateSession: (patch: Record<string, unknown>) => Promise<ChatSession>;
  onDeleteSession: (id: string) => Promise<void>;
  onSendMessage: (req: Record<string, unknown>) => Promise<{ session?: ChatSession; userMessage?: ChatMessage }>;
  onStopTurn: (sessionId: string) => Promise<void>;
  onSearchRefs: (query: string) => Promise<ChatReference[]>;
  onConvertToTask: (sessionId: string, messageId: string) => Promise<{ task?: { id: string } }>;
  onConvertToAutomation: (seedPrompt: string) => void;
  onJumpToTask?: (taskId: string) => void;
}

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
  contextRefSuggestion,
  eventTick,
  onClose,
  onListSessions,
  onGetSession,
  onUpdateSession,
  onDeleteSession,
  onSendMessage,
  onStopTurn,
  onSearchRefs,
  onConvertToTask,
  onConvertToAutomation,
  onJumpToTask,
}: ChatModalProps) {
  const insets = useSafeAreaInsets();
  const scrollRef = useRef<ScrollView | null>(null);

  const [sessions, setSessions] = useState<ChatSession[]>([]);
  const [activeId, setActiveId] = useState('');
  const [detail, setDetail] = useState<ChatSessionDetail | null>(null);
  const [input, setInput] = useState('');
  const [sending, setSending] = useState(false);
  const [pendingRefs, setPendingRefs] = useState<ChatReference[]>([]);
  const [pendingImgs, setPendingImgs] = useState<PendingImage[]>([]);

  const [draftStationId, setDraftStationId] = useState('');
  const [draftRepoPath, setDraftRepoPath] = useState('');
  const [draftIncludeCtx, setDraftIncludeCtx] = useState(true);

  const [sessionsSheetOpen, setSessionsSheetOpen] = useState(false);
  const [refSheetOpen, setRefSheetOpen] = useState(false);
  const [refQuery, setRefQuery] = useState('');
  const [refItems, setRefItems] = useState<ChatReference[]>([]);
  const [repoSheetOpen, setRepoSheetOpen] = useState(false);
  const [engineSheetOpen, setEngineSheetOpen] = useState(false);

  const loadListAndDetail = useCallback(
    async (preferId?: string) => {
      if (!online) return;
      try {
        const list = await onListSessions();
        setSessions(list);
        const targetId = preferId !== undefined ? preferId : activeId;
        if (targetId && list.some(s => s.id === targetId)) {
          const det = await onGetSession(targetId);
          setActiveId(targetId);
          setDetail(det);
        } else if (!targetId && list.length > 0 && preferId === undefined) {
          const first = list[0].id;
          const det = await onGetSession(first);
          setActiveId(first);
          setDetail(det);
        }
      } catch {}
    },
    [online, activeId, onListSessions, onGetSession],
  );

  useEffect(() => {
    if (!visible || !online) return;
    void loadListAndDetail();
  }, [visible, online]);

  useEffect(() => {
    if (!visible || !online || eventTick === 0) return;
    void loadListAndDetail(activeId || undefined);
  }, [eventTick]);

  // Light polling safety net while a reply is actively running
  const isRunning = Boolean(detail?.running && detail.session.id === activeId) || sending;
  useEffect(() => {
    if (!visible || !online || !activeId || !isRunning) return;
    const t = setInterval(() => {
      void onGetSession(activeId)
        .then(det => {
          setDetail(det);
          if (!det.running) {
            void onListSessions().then(setSessions).catch(() => {});
          }
        })
        .catch(() => {});
    }, 2500);
    return () => clearInterval(t);
  }, [visible, online, activeId, isRunning, onGetSession, onListSessions]);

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

  const messages = detail?.session?.id === activeId ? detail.messages || [] : [];

  useEffect(() => {
    if (messages.length > 0 || isRunning) {
      setTimeout(() => scrollRef.current?.scrollToEnd({ animated: true }), 60);
    }
  }, [messages.length, isRunning]);

  const updateMetaPatch = async (patch: Record<string, unknown>) => {
    if (!activeId) {
      if ('stationId' in patch) setDraftStationId(String(patch.stationId || ''));
      if ('repoPath' in patch) setDraftRepoPath(String(patch.repoPath || ''));
      if ('includeWorkspaceCtx' in patch) setDraftIncludeCtx(Boolean(patch.includeWorkspaceCtx));
      return;
    }
    try {
      const updated = await onUpdateSession({ id: activeId, ...patch });
      setSessions(prev => prev.map(s => (s.id === updated.id ? { ...s, ...updated } : s)));
      setDetail(prev => (prev && prev.session.id === updated.id ? { ...prev, session: { ...prev.session, ...updated } } : prev));
    } catch (e) {
      Alert.alert('更新失败', e instanceof Error ? e.message : String(e));
    }
  };

  const handleNewChat = () => {
    Haptics.selectionAsync().catch(() => {});
    setActiveId('');
    setDetail(null);
    setInput('');
    setPendingRefs([]);
    setPendingImgs([]);
    setSessionsSheetOpen(false);
  };

  const handleSend = async (overrideText?: string) => {
    const text = (overrideText !== undefined ? overrideText : input).trim();
    if ((!text && pendingImgs.length === 0) || sending || !online) return;
    Haptics.selectionAsync().catch(() => {});
    const refs = [...pendingRefs];
    const atts = pendingImgs.map(i => ({
      name: i.name,
      mimeType: i.mimeType,
      dataBase64: i.dataBase64,
    }));
    setSending(true);
    setInput('');
    setPendingRefs([]);
    setPendingImgs([]);
    try {
      const res = await onSendMessage({
        sessionId: activeId || '',
        content: text,
        attachments: atts,
        refs,
        stationId: currentMeta.stationId || '',
        repoPath: currentMeta.repoPath || '',
        includeWorkspaceCtx: currentMeta.includeWorkspaceCtx !== false,
      });
      const nextId = res?.session?.id || activeId;
      if (nextId) {
        setActiveId(nextId);
        const [list, det] = await Promise.all([onListSessions(), onGetSession(nextId)]);
        setSessions(list);
        setDetail(det);
      }
    } catch (e) {
      setInput(text);
      Alert.alert('发送失败', e instanceof Error ? e.message : String(e));
    } finally {
      setSending(false);
    }
  };

  const handleStop = async () => {
    if (!activeId) return;
    try {
      await onStopTurn(activeId);
      setDetail(prev => (prev ? { ...prev, running: false } : prev));
      setSending(false);
    } catch {}
  };

  const handlePickImage = async () => {
    try {
      const res = await ImagePicker.launchImageLibraryAsync({
        mediaTypes: ['images'],
        base64: true,
        quality: 0.75,
      });
      if (res.canceled || !res.assets?.length) return;
      const asset = res.assets[0];
      if (!asset.base64) return;
      const mime = asset.mimeType || 'image/jpeg';
      const name = asset.fileName || `image-${Date.now()}.jpg`;
      setPendingImgs(prev => [
        ...prev,
        { name, mimeType: mime, dataBase64: `data:${mime};base64,${asset.base64}`, previewUri: asset.uri },
      ]);
    } catch (e) {
      Alert.alert('选择图片失败', e instanceof Error ? e.message : String(e));
    }
  };

  const openRefPicker = async () => {
    setRefQuery('');
    setRefSheetOpen(true);
    try {
      const list = await onSearchRefs('');
      setRefItems(list);
    } catch {}
  };

  const handleSearchRefText = (q: string) => {
    setRefQuery(q);
    void onSearchRefs(q).then(setRefItems).catch(() => {});
  };

  const handleConvertTask = async (msgId: string) => {
    if (!activeId) return;
    try {
      const res = await onConvertToTask(activeId, msgId);
      Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
      Alert.alert('已转为本地任务', '已添加到待派发列表中。', [
        { text: '留在对话', style: 'cancel' },
        ...(res?.task?.id && onJumpToTask
          ? [{ text: '查看任务', onPress: () => { onClose(); onJumpToTask(res.task!.id); } }]
          : []),
      ]);
    } catch (e) {
      Alert.alert('转换失败', e instanceof Error ? e.message : String(e));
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

  return (
    <OverlayPortal visible={visible} zIndex={155} onRequestClose={onClose}>
      <LiquidBackdrop theme={theme}>
        <SafeAreaView style={styles.safe} edges={['top', 'bottom']}>
          <KeyboardAvoidingView
            style={styles.flex1}
            behavior="padding"
            keyboardVerticalOffset={insets.top}
          >
            {/* Header */}
            <View style={[styles.header, { borderBottomColor: theme.border }]}>
              <Pressable
                onPress={onClose}
                style={[styles.circleBtn, { backgroundColor: theme.sub, borderColor: theme.border }]}
                hitSlop={8}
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
                hitSlop={8}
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
                    size={12}
                    color={currentMeta.includeWorkspaceCtx !== false ? theme.accent : theme.text3}
                  />
                  <Text
                    style={{
                      color: currentMeta.includeWorkspaceCtx !== false ? theme.accent : theme.text2,
                      fontSize: 11.5,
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
                    size={12}
                    color={currentMeta.repoPath ? theme.accent : theme.text3}
                  />
                  <Text
                    style={{
                      color: currentMeta.repoPath ? theme.accent : theme.text2,
                      fontSize: 11.5,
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
                    size={12}
                    color={currentMeta.stationId ? theme.accent : theme.text3}
                  />
                  <Text
                    style={{
                      color: currentMeta.stationId ? theme.accent : theme.text2,
                      fontSize: 11.5,
                      fontWeight: currentMeta.stationId ? '700' : '500',
                    }}
                  >
                    {activeStationName}
                  </Text>
                </Pressable>
              </ScrollView>
            </View>

            {/* Messages */}
            <ScrollView
              ref={scrollRef}
              style={styles.flex1}
              contentContainerStyle={styles.msgList}
              keyboardShouldPersistTaps="handled"
            >
              {messages.length === 0 && !isRunning ? (
                <View style={styles.emptyWrap}>
                  <View style={[styles.emptyIcon, { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder }]}>
                    <Ionicons name="sparkles" size={24} color={theme.accent} />
                  </View>
                  <Text style={[styles.emptyTitle, { color: theme.text1 }]}>星舵助手</Text>
                  <View style={styles.startersWrap}>
                    {STARTER_PROMPTS.map((st, idx) => (
                      <Pressable
                        key={idx}
                        onPress={() => {
                          if (st.autoSend) void handleSend(st.text);
                          else setInput(st.text);
                        }}
                        style={[styles.starterChip, { backgroundColor: theme.card, borderColor: theme.border }]}
                      >
                        <Text style={{ color: theme.text1, fontSize: 12.5 }}>{st.label}</Text>
                      </Pressable>
                    ))}
                  </View>
                </View>
              ) : (
                <>
                  {messages.map((m, idx) => {
                    const isUser = m.role === 'user';
                    const prevUser = idx > 0 && messages[idx - 1]?.role === 'user' ? messages[idx - 1] : null;
                    return (
                      <View key={m.id} style={[styles.msgRow, isUser ? styles.msgUser : styles.msgAssistant]}>
                        {isUser && ((m.refs && m.refs.length > 0) || (m.attachments && m.attachments.length > 0)) && (
                          <View style={styles.refWrap}>
                            {(m.refs || []).map((r, ri) => (
                              <View key={ri} style={[styles.refPill, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                                <Text style={{ color: theme.accent, fontSize: 10.5 }}>
                                  @{r.kind === 'codereview' ? 'MR' : '任务'} {r.label}
                                </Text>
                              </View>
                            ))}
                            {(m.attachments || []).map((a, ai) => (
                              <View key={ai} style={[styles.refPill, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                                <Text style={{ color: theme.text2, fontSize: 10.5 }}>
                                  {a.isImage ? '🖼' : '📎'} {a.name}
                                </Text>
                              </View>
                            ))}
                          </View>
                        )}
                        <View
                          style={[
                            styles.bubble,
                            isUser
                              ? { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder, alignSelf: 'flex-end' }
                              : { backgroundColor: theme.card, borderColor: theme.border, width: '100%' },
                          ]}
                        >
                          {isUser ? (
                            <Text style={{ color: theme.text1, fontSize: 13.5, lineHeight: 20 }}>
                              {m.content || '（已发送附件）'}
                            </Text>
                          ) : m.error ? (
                            <Text style={{ color: theme.err, fontSize: 12.5 }}>{m.error}</Text>
                          ) : (
                            <MarkdownView content={m.content} theme={theme} />
                          )}
                        </View>
                        {!isUser && (
                          <View style={styles.msgFoot}>
                            <Text style={{ color: theme.text3, fontSize: 10.5 }} numberOfLines={1}>
                              {m.engine || 'AI 助手'}
                            </Text>
                            {Boolean(m.content) && (
                              <View style={styles.msgActs}>
                                <Pressable
                                  onPress={() => void Share.share({ message: m.content })}
                                  style={[styles.miniAct, { backgroundColor: theme.sub, borderColor: theme.border }]}
                                >
                                  <Text style={{ color: theme.text2, fontSize: 11 }}>分享</Text>
                                </Pressable>
                                <Pressable
                                  onPress={() => void handleConvertTask(m.id)}
                                  style={[styles.miniAct, { backgroundColor: theme.sub, borderColor: theme.border }]}
                                >
                                  <Text style={{ color: theme.text2, fontSize: 11 }}>转任务</Text>
                                </Pressable>
                                <Pressable
                                  onPress={() => {
                                    const seed = [prevUser?.content, m.content].filter(Boolean).join('\n\n').slice(0, 1200);
                                    onClose();
                                    onConvertToAutomation(seed);
                                  }}
                                  style={[styles.miniAct, { backgroundColor: theme.sub, borderColor: theme.border }]}
                                >
                                  <Text style={{ color: theme.accent, fontSize: 11, fontWeight: '600' }}>转自动化</Text>
                                </Pressable>
                              </View>
                            )}
                          </View>
                        )}
                      </View>
                    );
                  })}
                  {isRunning && (
                    <View style={[styles.thinkingBox, { backgroundColor: theme.card, borderColor: theme.border }]}>
                      <ActivityIndicator size="small" color={theme.accent} />
                      <Text style={{ color: theme.text2, fontSize: 12.5 }}>正在思考并整理回复…</Text>
                    </View>
                  )}
                </>
              )}
            </ScrollView>

            {/* Composer */}
            <View
              style={[
                styles.composerWrap,
                {
                  borderTopColor: theme.border,
                  backgroundColor: theme.bg,
                  paddingBottom: Math.max(insets.bottom, 10) + 4,
                },
              ]}
            >
              {(showQuickCtxRef || pendingRefs.length > 0 || pendingImgs.length > 0) && (
                <ScrollView horizontal showsHorizontalScrollIndicator={false} contentContainerStyle={styles.pendingStrip}>
                  {showQuickCtxRef && contextRefSuggestion && (
                    <Pressable
                      onPress={() => setPendingRefs(prev => [...prev, contextRefSuggestion])}
                      style={[styles.refPill, { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder }]}
                    >
                      <Text style={{ color: theme.accent, fontSize: 11, fontWeight: '600' }}>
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
                      <Text style={{ color: theme.accent, fontSize: 11 }}>
                        @{r.kind === 'codereview' ? 'MR' : '任务'} {r.label} ×
                      </Text>
                    </Pressable>
                  ))}
                  {pendingImgs.map((img, i) => (
                    <Pressable
                      key={img.previewUri}
                      onPress={() => setPendingImgs(prev => prev.filter((_, idx) => idx !== i))}
                      style={[styles.refPill, { backgroundColor: theme.sub, borderColor: theme.border }]}
                    >
                      <Image source={{ uri: img.previewUri }} style={{ width: 16, height: 16, borderRadius: 3 }} />
                      <Text style={{ color: theme.text2, fontSize: 11 }}>{img.name} ×</Text>
                    </Pressable>
                  ))}
                </ScrollView>
              )}

              <View style={[styles.inputRow, { backgroundColor: theme.card, borderColor: theme.border }]}>
                <Pressable onPress={() => void openRefPicker()} style={styles.toolIcon} hitSlop={6}>
                  <Ionicons name="at-outline" size={20} color={theme.text2} />
                </Pressable>
                <Pressable onPress={() => void handlePickImage()} style={styles.toolIcon} hitSlop={6}>
                  <Ionicons name="image-outline" size={19} color={theme.text2} />
                </Pressable>
                <TextInput
                  style={[styles.textInput, { color: theme.text1 }]}
                  value={input}
                  onChangeText={setInput}
                  placeholder={online ? '输入问题，或点 @ 引用任务/评审…' : '未连接到桌面端'}
                  placeholderTextColor={theme.text3}
                  editable={online && !sending}
                  multiline
                />
                {isRunning ? (
                  <GlassButton theme={theme} variant="danger" size="sm" label="停止" onPress={() => void handleStop()} />
                ) : (
                  <GlassButton
                    theme={theme}
                    variant="primary"
                    size="sm"
                    label="发送"
                    disabled={!online || (!input.trim() && pendingImgs.length === 0)}
                    onPress={() => void handleSend()}
                  />
                )}
              </View>
            </View>
          </KeyboardAvoidingView>

          {/* Session Switcher BottomSheet */}
          <BottomSheet
            visible={sessionsSheetOpen}
            theme={theme}
            title={`对话历史 (${sessions.length})`}
            onClose={() => setSessionsSheetOpen(false)}
          >
            <ScrollView style={{ maxHeight: 420 }} contentContainerStyle={{ gap: 8, paddingBottom: 16 }}>
              <GlassButton theme={theme} variant="primary" size="sm" icon="add" label="新建对话" onPress={handleNewChat} />
              {sessions.map(s => {
                const active = s.id === activeId;
                return (
                  <Pressable
                    key={s.id}
                    onPress={async () => {
                      setSessionsSheetOpen(false);
                      setActiveId(s.id);
                      try {
                        const det = await onGetSession(s.id);
                        setDetail(det);
                      } catch {}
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
                      <Text style={{ color: theme.text1, fontSize: 13.5, fontWeight: '600' }} numberOfLines={1}>
                        {s.pinned ? '★ ' : ''}{s.title || '新对话'}
                      </Text>
                      {Boolean(s.lastPreview) && (
                        <Text style={{ color: theme.text3, fontSize: 11.5 }} numberOfLines={1}>
                          {s.lastPreview}
                        </Text>
                      )}
                    </View>
                    <View style={{ flexDirection: 'row', gap: 6 }}>
                      <Pressable
                        onPress={async e => {
                          e.stopPropagation();
                          await onUpdateSession({ id: s.id, pinned: !s.pinned });
                          void onListSessions().then(setSessions).catch(() => {});
                        }}
                        hitSlop={8}
                      >
                        <Ionicons name={s.pinned ? 'star' : 'star-outline'} size={17} color={s.pinned ? theme.warn : theme.text3} />
                      </Pressable>
                      <Pressable
                        onPress={async e => {
                          e.stopPropagation();
                          await onDeleteSession(s.id);
                          const next = await onListSessions();
                          setSessions(next);
                          if (activeId === s.id) {
                            setActiveId('');
                            setDetail(null);
                          }
                        }}
                        hitSlop={8}
                      >
                        <Ionicons name="trash-outline" size={17} color={theme.err} />
                      </Pressable>
                    </View>
                  </Pressable>
                );
              })}
            </ScrollView>
          </BottomSheet>

          {/* @Reference Picker BottomSheet */}
          <BottomSheet
            visible={refSheetOpen}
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
          <BottomSheet visible={repoSheetOpen} theme={theme} title="只读关联本地仓库" onClose={() => setRepoSheetOpen(false)}>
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
          <BottomSheet visible={engineSheetOpen} theme={theme} title="选择对话 AI 引擎" onClose={() => setEngineSheetOpen(false)}>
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
  headerMid: { flex: 1, minWidth: 0, alignItems: 'center' },
  headerTitle: { fontSize: 15.5, fontWeight: '700', maxWidth: 210 },
  circleBtn: {
    width: 34,
    height: 34,
    borderRadius: 17,
    borderWidth: StyleSheet.hairlineWidth,
    alignItems: 'center',
    justifyContent: 'center',
  },
  capsuleStrip: {
    borderBottomWidth: StyleSheet.hairlineWidth,
    paddingVertical: 7,
  },
  capsuleRow: {
    paddingHorizontal: 14,
    gap: 7,
    alignItems: 'center',
  },
  capsule: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 10,
    paddingVertical: 5,
    borderRadius: RADIUS.pill,
    borderWidth: 1,
  },
  msgList: {
    paddingHorizontal: 14,
    paddingTop: 14,
    paddingBottom: 20,
    gap: 12,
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
    borderWidth: 1,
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
    paddingHorizontal: 13,
    paddingVertical: 8,
    borderRadius: RADIUS.pill,
    borderWidth: 1,
  },
  msgRow: { gap: 5 },
  msgUser: { alignItems: 'flex-end' },
  msgAssistant: { alignItems: 'flex-start' },
  bubble: {
    maxWidth: '92%',
    paddingHorizontal: 13,
    paddingVertical: 10,
    borderRadius: RADIUS.lg,
    borderWidth: 1,
  },
  refWrap: { flexDirection: 'row', flexWrap: 'wrap', gap: 5, justifyContent: 'flex-end' },
  refPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 8,
    paddingVertical: 4,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  msgFoot: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    width: '100%',
    paddingHorizontal: 2,
    gap: 8,
  },
  msgActs: { flexDirection: 'row', alignItems: 'center', gap: 6 },
  miniAct: {
    paddingHorizontal: 8,
    paddingVertical: 4,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  thinkingBox: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingHorizontal: 12,
    paddingVertical: 9,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    alignSelf: 'flex-start',
  },
  composerWrap: {
    borderTopWidth: StyleSheet.hairlineWidth,
    paddingHorizontal: 12,
    paddingTop: 8,
    gap: 7,
  },
  pendingStrip: { gap: 6, alignItems: 'center', paddingBottom: 2 },
  inputRow: {
    flexDirection: 'row',
    alignItems: 'flex-end',
    gap: 6,
    borderWidth: 1,
    borderRadius: RADIUS.lg,
    paddingHorizontal: 8,
    paddingVertical: 6,
  },
  toolIcon: { padding: 5, alignItems: 'center', justifyContent: 'center' },
  textInput: {
    flex: 1,
    minHeight: 34,
    maxHeight: 110,
    fontSize: 13.5,
    lineHeight: 19,
    paddingVertical: 6,
  },
  sheetRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 10,
    paddingHorizontal: 12,
    paddingVertical: 11,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
  },
  sheetSearch: {
    borderWidth: 1,
    borderRadius: RADIUS.md,
    paddingHorizontal: 12,
    height: 40,
    fontSize: 13.5,
  },
});
