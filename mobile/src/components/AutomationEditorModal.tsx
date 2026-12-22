import React, { useEffect, useMemo, useRef, useState } from 'react';
import {
  ActivityIndicator,
  Alert,
  KeyboardAvoidingView,
  Platform,
  Pressable,
  ScrollView,
  StyleSheet,
  Text,
  TextInput,
  View,
} from 'react-native';
import { SafeAreaView, useSafeAreaInsets } from 'react-native-safe-area-context';
import * as Haptics from 'expo-haptics';
import { Ionicons } from '@expo/vector-icons';
import { OverlayPortal } from '../context/OverlayPortalContext';
import { GlassBlurLayer, GlassButton, GlassSurface, GlassSwitch, GlassTopSheen, LiquidBackdrop } from './LiquidGlass';
import { MarkdownView } from './MarkdownView';
import {
  AUTO_PROMPT_VARS,
  CALLBACK_KIND_OPTIONS,
  CALLBACK_STATUS_OPTIONS,
  CRON_PRESETS,
  EFFORT_OPTIONS,
  INTERVAL_PRESETS,
  PERMISSION_OPTIONS,
  TIME_PRESETS,
  TRIGGER_KIND_OPTIONS,
  WEEKDAY_OPTIONS,
  buildAutoAdvSummary,
  cloneAutomationRule,
  computeAutoSchedulePreview,
  createBlankAutomationRule,
  createBlankCallback,
  normalizeRuleForCompare,
  validateAutomationDraft,
} from '../utils/automationHelpers';
import { RADIUS, type ThemePalette } from '../theme';
import type {
  AutomationCallback,
  AutomationCallbackResult,
  AutomationDraftRequest,
  AutomationDraftResult,
  AutomationRule,
  AutomationTrigger,
  MobileSpacePeer,
  MobileStationOption,
  MobileSyncSpaceInfo,
  RepoEntry,
} from '../types';
import { formatPeerLoadLabel, resolvePeerHostName } from '../utils/dispatchHelpers';

const MONO = Platform.select({ ios: 'Menlo', android: 'monospace', default: 'monospace' });

export interface AutomationEditorModalProps {
  visible: boolean;
  theme: ThemePalette;
  initialRule: AutomationRule | null;
  stations: MobileStationOption[];
  repos: RepoEntry[];
  spacePeers?: MobileSpacePeer[];
  syncSpace?: MobileSyncSpaceInfo | null;
  preferredExecHostId?: string;
  memberAliases?: Record<string, string> | null;
  dingTalkSuggestions: string[];
  online: boolean;
  onClose: () => void;
  onSave: (rule: AutomationRule) => Promise<AutomationRule>;
  onDelete: (id: string) => Promise<void>;
  onRunNow: (id: string) => Promise<void>;
  onTestCallback: (cb: AutomationCallback) => Promise<AutomationCallbackResult>;
  onGenerateDraft?: (req: AutomationDraftRequest) => Promise<AutomationDraftResult>;
  onCancelGenerateDraft?: (requestId: string) => Promise<void>;
  initialAISeed?: string;
}

export function formatAutoExecHostChipLabel(
  syncSpace: MobileSyncSpaceInfo | null | undefined,
  activeName: string,
  preferredExecHostName: string,
): string {
  const mode = String(syncSpace?.execMode || '').trim().toLowerCase();
  switch (mode) {
    case 'ordered':
      return activeName ? `自动（顺序优先：${activeName}）` : '自动（顺序优先）';
    case 'round_robin':
      return '自动（轮换均衡）';
    case 'random':
      return '自动（随机分配）';
    case 'least_busy':
      return '自动（最闲优先）';
    case 'auto':
      return '自动（任意在线电脑）';
    default:
      return preferredExecHostName
        ? `自动（优先：${preferredExecHostName}）`
        : '自动（任意在线电脑）';
  }
}

export function AutomationEditorModal(props: AutomationEditorModalProps) {
  if (!props.visible) return null;
  return <AutomationEditorModalInner {...props} />;
}

function AutomationEditorModalInner({
  visible,
  theme,
  initialRule,
  stations,
  repos,
  spacePeers = [],
  syncSpace = null,
  preferredExecHostId,
  memberAliases = null,
  dingTalkSuggestions,
  online,
  onClose,
  onSave,
  onDelete,
  onRunNow,
  onTestCallback,
  onGenerateDraft,
  onCancelGenerateDraft,
  initialAISeed,
}: AutomationEditorModalProps) {
  const insets = useSafeAreaInsets();
  const defaultStationId = stations[0]?.id || 'orca';

  const [draft, setDraft] = useState<AutomationRule>(() =>
    createBlankAutomationRule(defaultStationId),
  );
  const [baselineSig, setBaselineSig] = useState('');
  const [advOpen, setAdvOpen] = useState(false);
  const [promptMode, setPromptMode] = useState<'preview' | 'edit'>('edit');
  const [saving, setSaving] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [running, setRunning] = useState(false);
  const [testingCbId, setTestingCbId] = useState<string | null>(null);
  const [cbTestRes, setCbTestRes] = useState<Record<string, { ok: boolean; detail: string }>>({});

  // Inline AI Create & Refine state
  const [aiOpen, setAiOpen] = useState(false);
  const [aiInput, setAiInput] = useState('');
  const [aiHistory, setAiHistory] = useState<string[]>([]);
  const [aiRounds, setAiRounds] = useState(0);
  const [aiLoading, setAiLoading] = useState(false);
  const [aiSummary, setAiSummary] = useState('');
  const [aiEngine, setAiEngine] = useState('');
  const [aiFallback, setAiFallback] = useState(false);
  const [aiErrorDetail, setAiErrorDetail] = useState('');
  const [aiPreferredEngine, setAiPreferredEngine] = useState('');
  const [aiNextRunHint, setAiNextRunHint] = useState('');
  const aiReqIdRef = useRef('');
  const aiBeforeDraftRef = useRef<AutomationRule | null>(null);

  const normalizeIncomingRule = (raw: AutomationRule): AutomationRule => {
    const blank = createBlankAutomationRule(defaultStationId);
    return {
      ...blank,
      ...raw,
      trigger: {
        ...blank.trigger,
        ...(raw.trigger || {}),
        weekdays: Array.isArray(raw.trigger?.weekdays)
          ? [...raw.trigger.weekdays]
          : [1, 2, 3, 4, 5],
      },
      callbacks: Array.isArray(raw.callbacks) ? raw.callbacks.map(cb => ({ ...cb })) : [],
    };
  };

  const resetAIState = (open: boolean) => {
    if (aiReqIdRef.current && onCancelGenerateDraft) {
      const rid = aiReqIdRef.current;
      aiReqIdRef.current = '';
      void onCancelGenerateDraft(rid);
    }
    aiBeforeDraftRef.current = null;
    setAiOpen(open);
    setAiInput('');
    setAiHistory([]);
    setAiRounds(0);
    setAiLoading(false);
    setAiSummary('');
    setAiEngine('');
    setAiFallback(false);
    setAiErrorDetail('');
    setAiNextRunHint('');
  };

  const initializedRef = useRef(false);
  const cancelDraftRef = useRef(onCancelGenerateDraft);
  cancelDraftRef.current = onCancelGenerateDraft;

  useEffect(() => {
    if (!visible || initializedRef.current) return;
    initializedRef.current = true;
    const base = initialRule
      ? normalizeIncomingRule(initialRule)
      : createBlankAutomationRule(defaultStationId);
    setDraft(base);
    setBaselineSig(normalizeRuleForCompare(base));
    setAdvOpen(false);
    setPromptMode(base.id && base.prompt.trim() ? 'preview' : 'edit');
    setCbTestRes({});
    resetAIState(!base.id || Boolean(initialAISeed));
    if (initialAISeed) {
      setAiInput(initialAISeed);
    }
  }, [visible, initialRule, defaultStationId, initialAISeed]);

  // Cancel any in-flight AI generation if the modal is force-unmounted.
  useEffect(() => {
    return () => {
      const rid = aiReqIdRef.current;
      if (rid && cancelDraftRef.current) {
        aiReqIdRef.current = '';
        void cancelDraftRef.current(rid);
      }
    };
  }, []);

  const isEditingExisting = Boolean(draft.id);
  const isDirty = useMemo(
    () => normalizeRuleForCompare(draft) !== baselineSig,
    [draft, baselineSig],
  );
  const schedulePreview = useMemo(
    () => computeAutoSchedulePreview(draft.trigger),
    [draft.trigger],
  );

  const effectivePreferredExecHostId = (
    preferredExecHostId ||
    syncSpace?.preferredExecHostId ||
    ''
  ).trim();
  const effectiveAliases = memberAliases || syncSpace?.memberAliases || null;
  const effectivePeers = useMemo(
    () => (spacePeers.length > 0 ? spacePeers : syncSpace?.peers || []),
    [spacePeers, syncSpace?.peers],
  );
  const preferredExecHostName = useMemo(() => {
    if (!effectivePreferredExecHostId) return '';
    return resolvePeerHostName(
      effectivePreferredExecHostId,
      effectivePeers,
      undefined,
      effectiveAliases,
    );
  }, [effectivePreferredExecHostId, effectivePeers, effectiveAliases]);

  const activeExecHostName = useMemo(() => {
    const activeId = (
      syncSpace?.activeExecHostId ||
      (Array.isArray(syncSpace?.execHostOrder) ? syncSpace.execHostOrder[0] : '') ||
      effectivePreferredExecHostId ||
      ''
    ).trim();
    if (!activeId) return '';
    return resolvePeerHostName(activeId, effectivePeers, undefined, effectiveAliases);
  }, [
    syncSpace?.activeExecHostId,
    syncSpace?.execHostOrder,
    effectivePreferredExecHostId,
    effectivePeers,
    effectiveAliases,
  ]);

  const autoExecHostLabel = useMemo(
    () => formatAutoExecHostChipLabel(syncSpace, activeExecHostName, preferredExecHostName),
    [syncSpace, activeExecHostName, preferredExecHostName],
  );

  const curStation = stations.find(s => s.id === draft.stationId);
  const subAgents = curStation?.subAgents || [];
  const curSub = subAgents.find(a => a.id === draft.subAgent);
  const modelOptions = curSub?.availableModels?.length
    ? curSub.availableModels
    : curStation?.availableModels || [];

  const updateDraft = (patch: Partial<AutomationRule>) => {
    setDraft(prev => ({ ...prev, ...patch }));
  };

  const updateTrigger = (patch: Partial<AutomationTrigger>) => {
    setDraft(prev => ({
      ...prev,
      trigger: { ...(prev.trigger || { kind: 'cron' }), ...patch },
    }));
  };

  const updateCallback = (idx: number, patch: Partial<AutomationCallback>) => {
    setDraft(prev => ({
      ...prev,
      callbacks: (prev.callbacks || []).map((cb, i) => (i === idx ? { ...cb, ...patch } : cb)),
    }));
  };

  const removeCallback = (idx: number) => {
    Haptics.selectionAsync().catch(() => {});
    setDraft(prev => ({
      ...prev,
      callbacks: (prev.callbacks || []).filter((_, i) => i !== idx),
    }));
  };

  const addCallback = () => {
    Haptics.selectionAsync().catch(() => {});
    setDraft(prev => ({
      ...prev,
      callbacks: [...(prev.callbacks || []), createBlankCallback('webhook')],
    }));
  };

  const handleRequestClose = () => {
    if (saving || deleting) return;
    const closeNow = () => {
      if (aiReqIdRef.current && onCancelGenerateDraft) {
        const rid = aiReqIdRef.current;
        aiReqIdRef.current = '';
        void onCancelGenerateDraft(rid);
      }
      onClose();
    };
    if (isDirty) {
      Alert.alert('放弃未保存修改？', '当前自动化规则有尚未保存的改动，确定离开吗？', [
        { text: '继续编辑', style: 'cancel' },
        { text: '放弃修改', style: 'destructive', onPress: closeNow },
      ]);
      return;
    }
    closeNow();
  };

  const handleGenerateAI = async () => {
    if (!onGenerateDraft || aiLoading || !online) return;
    const desc = aiInput.trim();
    if (!desc) {
      Alert.alert('请输入需求描述', '请先用自然语言描述想要创建的自动化任务或调整内容');
      return;
    }
    Haptics.selectionAsync().catch(() => {});
    if (!aiBeforeDraftRef.current) {
      aiBeforeDraftRef.current = normalizeIncomingRule(draft);
    }
    const reqId = `auto_ai_m_${Date.now()}_${Math.random().toString(36).slice(2, 6)}`;
    aiReqIdRef.current = reqId;
    setAiLoading(true);
    try {
      const includeCurrent = aiRounds > 0 || Boolean(draft.id);
      const res = await onGenerateDraft({
        description: desc,
        currentDraft: includeCurrent ? draft : undefined,
        history: aiHistory,
        preferredEngine: aiPreferredEngine || undefined,
        requestId: reqId,
      });
      if (aiReqIdRef.current !== reqId) return;
      aiReqIdRef.current = '';
      setAiLoading(false);
      if (res?.rule) {
        const nextRule = normalizeIncomingRule(res.rule);
        setDraft(nextRule);
        setAiRounds(r => r + 1);
        setAiHistory(prev => [...prev, desc]);
        setAiInput('');
        setAiSummary(res.summary || '已生成自动化规则草稿');
        setAiEngine(res.engine || '');
        setAiFallback(Boolean(res.fallback));
        setAiErrorDetail(res.errorDetail || '');
        setAiNextRunHint(res.nextRunHint || '');
        setPromptMode(nextRule.prompt.trim() ? 'preview' : 'edit');
        Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
      }
    } catch (e) {
      if (aiReqIdRef.current !== reqId) return;
      aiReqIdRef.current = '';
      setAiLoading(false);
      const msg = e instanceof Error ? e.message : String(e);
      if (!msg.includes('取消')) {
        Alert.alert('AI 生成失败', msg);
      }
    }
  };

  const handleStopAI = () => {
    if (!aiReqIdRef.current) return;
    const rid = aiReqIdRef.current;
    aiReqIdRef.current = '';
    setAiLoading(false);
    if (onCancelGenerateDraft) {
      void onCancelGenerateDraft(rid);
    }
  };

  const handleDiscardAI = () => {
    Haptics.selectionAsync().catch(() => {});
    const restored = aiBeforeDraftRef.current
      ? normalizeIncomingRule(aiBeforeDraftRef.current)
      : createBlankAutomationRule(defaultStationId);
    setDraft(restored);
    setPromptMode(restored.id && restored.prompt.trim() ? 'preview' : 'edit');
    resetAIState(!restored.id);
  };

  const handleSave = async () => {
    if (saving || !online) return;
    const err = validateAutomationDraft(draft);
    if (err) {
      Alert.alert('请完善规则配置', err);
      return;
    }
    setSaving(true);
    try {
      const payload: AutomationRule = {
        ...draft,
        runOnHostId: (draft.runOnHostId || '').trim(),
        name: draft.name.trim(),
        description: (draft.description || '').trim(),
        prompt: draft.prompt.trim(),
        trigger: {
          ...draft.trigger,
          cronExpr: (draft.trigger.cronExpr || '').trim(),
          intervalMinutes: Math.max(1, Number(draft.trigger.intervalMinutes) || 60),
          timeOfDay: (draft.trigger.timeOfDay || '09:00').trim(),
          weekdays:
            draft.trigger.kind === 'weekly'
              ? Array.isArray(draft.trigger.weekdays) && draft.trigger.weekdays.length > 0
                ? draft.trigger.weekdays
                : [1, 2, 3, 4, 5]
              : draft.trigger.weekdays,
        },
      };
      const saved = await onSave(payload);
      Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
      setDraft(saved);
      setBaselineSig(normalizeRuleForCompare(saved));
      onClose();
    } catch (e) {
      Alert.alert('保存失败', e instanceof Error ? e.message : String(e));
    } finally {
      setSaving(false);
    }
  };

  const handleDelete = () => {
    if (!draft.id || deleting || !online) return;
    Alert.alert('确认删除规则', `删除「${draft.name || '该自动化规则'}」后将停止调度并清理关联执行历史。`, [
      { text: '取消', style: 'cancel' },
      {
        text: '删除规则',
        style: 'destructive',
        onPress: () => {
          setDeleting(true);
          void onDelete(draft.id)
            .then(() => {
              Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
              onClose();
            })
            .catch(e => {
              Alert.alert('删除失败', e instanceof Error ? e.message : String(e));
            })
            .finally(() => setDeleting(false));
        },
      },
    ]);
  };

  const handleDuplicate = () => {
    Haptics.selectionAsync().catch(() => {});
    const copy = cloneAutomationRule(draft);
    setDraft(copy);
    setBaselineSig('');
    setPromptMode('edit');
    resetAIState(false);
  };

  const handleRunNow = async () => {
    if (!draft.id || running || !online) return;
    setRunning(true);
    try {
      let targetId = draft.id;
      if (isDirty) {
        const saved = await onSave(draft);
        setBaselineSig(normalizeRuleForCompare(saved));
        targetId = saved.id || draft.id;
      }
      await onRunNow(targetId);
      Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
      onClose();
    } catch (e) {
      Alert.alert('触发运行失败', e instanceof Error ? e.message : String(e));
    } finally {
      setRunning(false);
    }
  };

  const handleTestCb = async (cb: AutomationCallback) => {
    if (!online || testingCbId) return;
    setTestingCbId(cb.id);
    try {
      const res = await onTestCallback(cb);
      setCbTestRes(prev => ({
        ...prev,
        [cb.id]: {
          ok: Boolean(res?.success),
          detail: res?.detail || (res?.success ? '测试发送成功' : '测试失败'),
        },
      }));
      Haptics.notificationAsync(
        res?.success
          ? Haptics.NotificationFeedbackType.Success
          : Haptics.NotificationFeedbackType.Warning,
      ).catch(() => {});
    } catch (e) {
      setCbTestRes(prev => ({
        ...prev,
        [cb.id]: { ok: false, detail: e instanceof Error ? e.message : String(e) },
      }));
    } finally {
      setTestingCbId(null);
    }
  };

  const tr = draft.trigger || { kind: 'cron' };
  const cbs = draft.callbacks || [];
  const promptText = draft.prompt || '';
  const promptLines = promptText ? promptText.split('\n').length : 0;

  return (
    <OverlayPortal
      visible={visible}
      zIndex={150}
      onRequestClose={handleRequestClose}
    >
      <LiquidBackdrop theme={theme}>
        <SafeAreaView style={styles.safe} edges={['top']}>
          <KeyboardAvoidingView
            style={styles.flex1}
            behavior={Platform.OS === 'ios' ? 'padding' : 'height'}
            keyboardVerticalOffset={0}
          >
            {/* Header */}
            <View style={[styles.header, { borderBottomColor: theme.border }]}>
              <Pressable
                onPress={handleRequestClose}
                style={[styles.circleBtn, { backgroundColor: theme.sub, borderColor: theme.border }]}
                hitSlop={8}
              >
                <Ionicons name="close" size={18} color={theme.text1} />
              </Pressable>
              <View style={{ flex: 1, minWidth: 0 }}>
                <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                  <Text style={[styles.headerTitle, { color: theme.text1 }]} numberOfLines={1}>
                    {isEditingExisting ? draft.name || '编辑自动化规则' : '新建自动化规则'}
                  </Text>
                  {isDirty && (
                    <View style={[styles.dirtyBadge, { backgroundColor: theme.warnSoft }]}>
                      <Text style={{ color: theme.warn, fontSize: 10, fontWeight: '700' }}>未保存</Text>
                    </View>
                  )}
                </View>
                <Text style={{ color: theme.text3, fontSize: 11.5 }} numberOfLines={1}>
                  {draft.enabled ? '规则已启用 · 满足触发条件自动运行' : '规则已停用 · 仅可手动触发'}
                </Text>
              </View>
              {isEditingExisting && onGenerateDraft && (
                <Pressable
                  onPress={() => {
                    Haptics.selectionAsync().catch(() => {});
                    setAiOpen(v => !v);
                  }}
                  style={[
                    styles.aiHeaderPill,
                    {
                      backgroundColor: aiOpen ? theme.accentSoft : theme.sub,
                      borderColor: aiOpen ? theme.accent : theme.border,
                    },
                  ]}
                  hitSlop={6}
                >
                  <Ionicons name="sparkles" size={12} color={aiOpen ? theme.accent : theme.text2} />
                  <Text style={{ color: aiOpen ? theme.accent : theme.text2, fontSize: 11.5, fontWeight: '700' }}>
                    AI 调整
                  </Text>
                </Pressable>
              )}
              <GlassSwitch
                theme={theme}
                value={Boolean(draft.enabled)}
                onValueChange={v => updateDraft({ enabled: v })}
              />
            </View>

            <ScrollView
              contentContainerStyle={styles.scrollBody}
              keyboardShouldPersistTaps="handled"
              showsVerticalScrollIndicator={false}
            >
              {/* Inline AI Create / Refine Card */}
              {onGenerateDraft && (!isEditingExisting || aiOpen) && (
                <GlassSurface theme={theme} strong blur={false} radius={RADIUS.lg}>
                  <View
                    style={[
                      styles.cardInner,
                      {
                        borderRadius: RADIUS.lg,
                        backgroundColor: theme.accentSoft,
                      },
                    ]}
                  >
                    <View style={styles.rowBetween}>
                      <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6, flexWrap: 'wrap', flex: 1 }}>
                        <Ionicons name="sparkles" size={15} color={theme.accent} />
                        <Text style={[styles.secTitle, { color: theme.accent }]}>
                          {isEditingExisting ? 'AI 调整规则' : 'AI 智能创建'}
                        </Text>
                        {aiRounds > 0 && (
                          <View style={[styles.dirtyBadge, { backgroundColor: theme.card }]}>
                            <Text style={{ color: theme.accent, fontSize: 10.5, fontWeight: '700' }}>
                              第 {aiRounds} 轮{aiEngine ? ` · ${aiEngine}` : ''}
                            </Text>
                          </View>
                        )}
                      </View>
                      {isEditingExisting && (
                        <Pressable onPress={() => setAiOpen(false)} hitSlop={8}>
                          <Text style={{ color: theme.text3, fontSize: 12 }}>收起</Text>
                        </Pressable>
                      )}
                    </View>

                    <View style={styles.chipWrap}>
                      {[{ id: '', name: '自动引擎' }, ...stations.filter(s => s.ready).slice(0, 5)].map(st => {
                        const active = aiPreferredEngine === st.id;
                        return (
                          <Pressable
                            key={st.id || '__auto__'}
                            disabled={aiLoading}
                            onPress={() => setAiPreferredEngine(st.id)}
                            style={[
                              styles.miniChip,
                              {
                                backgroundColor: active ? theme.card : 'transparent',
                                borderColor: active ? theme.accent : theme.border,
                              },
                            ]}
                          >
                            <Text
                              style={{
                                color: active ? theme.accent : theme.text2,
                                fontSize: 11,
                                fontWeight: active ? '700' : '500',
                              }}
                            >
                              {st.name}
                            </Text>
                          </Pressable>
                        );
                      })}
                    </View>

                    <TextInput
                      style={[
                        styles.aiInput,
                        { backgroundColor: theme.card, borderColor: theme.border, color: theme.text1 },
                      ]}
                      value={aiInput}
                      onChangeText={setAiInput}
                      editable={!aiLoading && online}
                      multiline
                      placeholder={
                        aiRounds > 0
                          ? '补充要求让 AI 基于当前配置重新调整，例如：改成每天 18:30、失败时钉钉通知…'
                          : isEditingExisting
                            ? '描述想如何调整这条规则，例如：改成工作日每小时执行、保留最近 30 条记录…'
                            : '描述自动化需求，例如：工作日 9-21 点每 30 分钟同步 OONA 提测表，运行中跳过，保留 20 条'
                      }
                      placeholderTextColor={theme.text3}
                    />

                    <View style={styles.rowBetween}>
                      <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6, flex: 1 }}>
                        {aiLoading && <ActivityIndicator size="small" color={theme.accent} />}
                        <Text style={{ color: theme.text3, fontSize: 11.5, flex: 1 }} numberOfLines={1}>
                          {aiLoading ? 'AI 正在生成规则配置…' : '生成后可手动修改或继续补充'}
                        </Text>
                      </View>
                      <View style={{ flexDirection: 'row', alignItems: 'center', gap: 8 }}>
                        {aiLoading ? (
                          <GlassButton
                            theme={theme}
                            variant="danger"
                            size="sm"
                            label="停止生成"
                            onPress={handleStopAI}
                          />
                        ) : (
                          <GlassButton
                            theme={theme}
                            variant="primary"
                            size="sm"
                            icon="sparkles"
                            label={aiRounds > 0 ? '补充重新生成' : isEditingExisting ? 'AI 调整' : 'AI 生成'}
                            disabled={!online || !aiInput.trim()}
                            onPress={() => void handleGenerateAI()}
                          />
                        )}
                      </View>
                    </View>

                    {Boolean(aiSummary) && (
                      <View
                        style={[
                          styles.aiResultBox,
                          {
                            backgroundColor: theme.card,
                            borderColor: aiFallback ? theme.warn : theme.border,
                          },
                        ]}
                      >
                        <Text style={{ color: theme.text1, fontSize: 12, lineHeight: 17 }}>
                          {aiSummary}
                        </Text>
                        {aiFallback && Boolean(aiErrorDetail) && (
                          <Text style={{ color: theme.warn, fontSize: 11, lineHeight: 15 }}>
                            原因：{aiErrorDetail}
                          </Text>
                        )}
                        {Boolean(aiNextRunHint) && (
                          <Text style={{ color: theme.text3, fontSize: 11 }}>
                            下次计划：{aiNextRunHint}
                          </Text>
                        )}
                        <View style={{ flexDirection: 'row', alignItems: 'center', gap: 8, marginTop: 4 }}>
                          <GlassButton
                            theme={theme}
                            variant="glass"
                            size="sm"
                            label="放弃草稿"
                            disabled={aiLoading || saving}
                            onPress={handleDiscardAI}
                            style={{ flex: 1 }}
                          />
                          <GlassButton
                            theme={theme}
                            variant="primary"
                            size="sm"
                            icon="checkmark-outline"
                            label={saving ? '保存中…' : '应用并保存'}
                            disabled={!online || saving || aiLoading}
                            onPress={() => void handleSave()}
                            style={{ flex: 1 }}
                          />
                        </View>
                      </View>
                    )}
                  </View>
                </GlassSurface>
              )}

              {/* Section 1: Basic Info */}
              <GlassSurface theme={theme} strong blur={false} radius={RADIUS.lg}>
                <View style={styles.cardInner}>
                  <View style={styles.secHead}>
                    <Ionicons name="information-circle-outline" size={15} color={theme.accent} />
                    <Text style={[styles.secTitle, { color: theme.text1 }]}>基本信息</Text>
                  </View>

                  <View style={styles.field}>
                    <Text style={[styles.lbl, { color: theme.text3 }]}>规则名称 *</Text>
                    <TextInput
                      style={[
                        styles.input,
                        { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 },
                      ]}
                      value={draft.name}
                      onChangeText={v => updateDraft({ name: v })}
                      placeholder="例如：每日线上缺陷巡检与汇总"
                      placeholderTextColor={theme.text3}
                    />
                  </View>

                  <View style={styles.field}>
                    <Text style={[styles.lbl, { color: theme.text3 }]}>规则说明</Text>
                    <TextInput
                      style={[
                        styles.descInput,
                        { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 },
                      ]}
                      value={draft.description || ''}
                      onChangeText={v => updateDraft({ description: v })}
                      multiline
                      textAlignVertical="top"
                      placeholder="简述该自动化的目标与产出"
                      placeholderTextColor={theme.text3}
                    />
                  </View>

                  <View style={styles.swRow}>
                    <View style={{ flex: 1, paddingRight: 10 }}>
                      <Text style={{ color: theme.text1, fontSize: 13, fontWeight: '600' }}>
                        完成后自动归档验收
                      </Text>
                    </View>
                    <GlassSwitch
                      theme={theme}
                      value={Boolean(draft.autoAccept)}
                      onValueChange={v => updateDraft({ autoAccept: v })}
                    />
                  </View>
                </View>
              </GlassSurface>

              {/* Section 2: Trigger */}
              <GlassSurface theme={theme} strong blur={false} radius={RADIUS.lg}>
                <View style={styles.cardInner}>
                  <View style={styles.secHead}>
                    <Ionicons name="time-outline" size={15} color={theme.accent} />
                    <Text style={[styles.secTitle, { color: theme.text1 }]}>触发方式</Text>
                  </View>

                  <View style={styles.triggerGrid}>
                    {TRIGGER_KIND_OPTIONS.map(opt => {
                      const active = tr.kind === opt.kind;
                      return (
                        <Pressable
                          key={opt.kind}
                          onPress={() => {
                            Haptics.selectionAsync().catch(() => {});
                            updateTrigger({ kind: opt.kind });
                          }}
                          style={[
                            styles.triggerChip,
                            {
                              backgroundColor: active ? theme.accentSoft : theme.sub,
                              borderColor: active ? theme.accent : theme.border,
                            },
                          ]}
                        >
                          <Text
                            style={{
                              color: active ? theme.accent : theme.text2,
                              fontSize: 12.5,
                              fontWeight: active ? '700' : '500',
                            }}
                            numberOfLines={1}
                          >
                            {opt.label}
                          </Text>
                        </Pressable>
                      );
                    })}
                  </View>

                  {tr.kind === 'cron' && (
                    <View style={styles.field}>
                      <Text style={[styles.lbl, { color: theme.text3 }]}>
                        5 段 Cron 表达式（分 时 日 月 周）
                      </Text>
                      <TextInput
                        style={[
                          styles.input,
                          {
                            backgroundColor: theme.sub,
                            borderColor: theme.border,
                            color: theme.text1,
                            fontFamily: MONO,
                          },
                        ]}
                        value={tr.cronExpr || ''}
                        onChangeText={v => updateTrigger({ cronExpr: v })}
                        placeholder="0 9 * * 1-5"
                        placeholderTextColor={theme.text3}
                        autoCapitalize="none"
                        autoCorrect={false}
                      />
                      <View style={styles.chipWrap}>
                        {CRON_PRESETS.map(p => {
                          const active = (tr.cronExpr || '').trim() === p.expr;
                          return (
                            <Pressable
                              key={p.expr}
                              onPress={() => {
                                Haptics.selectionAsync().catch(() => {});
                                updateTrigger({ cronExpr: p.expr });
                              }}
                              style={[
                                styles.miniChip,
                                {
                                  backgroundColor: active ? theme.accentSoft : theme.sub,
                                  borderColor: active ? theme.accent : theme.border,
                                },
                              ]}
                            >
                              <Text
                                style={{
                                  color: active ? theme.accent : theme.text2,
                                  fontSize: 11.5,
                                  fontWeight: active ? '700' : '500',
                                }}
                              >
                                {p.label}
                              </Text>
                            </Pressable>
                          );
                        })}
                      </View>
                    </View>
                  )}

                  {tr.kind === 'interval' && (
                    <View style={styles.field}>
                      <Text style={[styles.lbl, { color: theme.text3 }]}>固定时间间隔（分钟）</Text>
                      <TextInput
                        style={[
                          styles.input,
                          { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 },
                        ]}
                        value={String(tr.intervalMinutes || '')}
                        onChangeText={v => {
                          const n = parseInt(v.replace(/[^0-9]/g, ''), 10);
                          updateTrigger({ intervalMinutes: Number.isFinite(n) ? n : 0 });
                        }}
                        keyboardType="number-pad"
                        placeholder="60"
                        placeholderTextColor={theme.text3}
                      />
                      <View style={styles.chipWrap}>
                        {INTERVAL_PRESETS.map(p => {
                          const active = Number(tr.intervalMinutes) === p.minutes;
                          return (
                            <Pressable
                              key={p.minutes}
                              onPress={() => {
                                Haptics.selectionAsync().catch(() => {});
                                updateTrigger({ intervalMinutes: p.minutes });
                              }}
                              style={[
                                styles.miniChip,
                                {
                                  backgroundColor: active ? theme.accentSoft : theme.sub,
                                  borderColor: active ? theme.accent : theme.border,
                                },
                              ]}
                            >
                              <Text
                                style={{
                                  color: active ? theme.accent : theme.text2,
                                  fontSize: 11.5,
                                  fontWeight: active ? '700' : '500',
                                }}
                              >
                                {p.label}
                              </Text>
                            </Pressable>
                          );
                        })}
                      </View>
                    </View>
                  )}

                  {(tr.kind === 'daily' || tr.kind === 'weekly') && (
                    <View style={styles.field}>
                      <Text style={[styles.lbl, { color: theme.text3 }]}>执行时间（24 小时制 HH:MM）</Text>
                      <TextInput
                        style={[
                          styles.input,
                          {
                            backgroundColor: theme.sub,
                            borderColor: theme.border,
                            color: theme.text1,
                            fontFamily: MONO,
                          },
                        ]}
                        value={tr.timeOfDay || ''}
                        onChangeText={v => updateTrigger({ timeOfDay: v })}
                        placeholder="09:00"
                        placeholderTextColor={theme.text3}
                        autoCapitalize="none"
                      />
                      <View style={styles.chipWrap}>
                        {TIME_PRESETS.map(tm => {
                          const active = (tr.timeOfDay || '').trim() === tm;
                          return (
                            <Pressable
                              key={tm}
                              onPress={() => {
                                Haptics.selectionAsync().catch(() => {});
                                updateTrigger({ timeOfDay: tm });
                              }}
                              style={[
                                styles.miniChip,
                                {
                                  backgroundColor: active ? theme.accentSoft : theme.sub,
                                  borderColor: active ? theme.accent : theme.border,
                                },
                              ]}
                            >
                              <Text
                                style={{
                                  color: active ? theme.accent : theme.text2,
                                  fontSize: 11.5,
                                  fontWeight: active ? '700' : '500',
                                }}
                              >
                                {tm}
                              </Text>
                            </Pressable>
                          );
                        })}
                      </View>
                    </View>
                  )}

                  {tr.kind === 'weekly' && (
                    <View style={styles.field}>
                      <Text style={[styles.lbl, { color: theme.text3 }]}>每周重复日期</Text>
                      <View style={styles.chipWrap}>
                        {WEEKDAY_OPTIONS.map(wd => {
                          const list = Array.isArray(tr.weekdays) ? tr.weekdays : [];
                          const active = list.includes(wd.value);
                          return (
                            <Pressable
                              key={wd.value}
                              onPress={() => {
                                Haptics.selectionAsync().catch(() => {});
                                const next = active
                                  ? list.filter(x => x !== wd.value)
                                  : [...list, wd.value].sort((a, b) => a - b);
                                updateTrigger({ weekdays: next });
                              }}
                              style={[
                                styles.miniChip,
                                {
                                  backgroundColor: active ? theme.accentSoft : theme.sub,
                                  borderColor: active ? theme.accent : theme.border,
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
                                {wd.label}
                              </Text>
                            </Pressable>
                          );
                        })}
                      </View>
                    </View>
                  )}

                  {tr.kind === 'event' && (
                    <View style={styles.field}>
                      <Text style={[styles.lbl, { color: theme.text3 }]}>监听星舵事件</Text>
                      <View style={styles.chipWrap}>
                        {(
                          [
                            ['task_completed', '任意任务执行完成时'],
                            ['task_failed', '任意任务执行失败时'],
                          ] as const
                        ).map(([k, lbl]) => {
                          const active = (tr.eventKind || 'task_completed') === k;
                          return (
                            <Pressable
                              key={k}
                              onPress={() => {
                                Haptics.selectionAsync().catch(() => {});
                                updateTrigger({ eventKind: k });
                              }}
                              style={[
                                styles.chip,
                                {
                                  backgroundColor: active ? theme.accentSoft : theme.sub,
                                  borderColor: active ? theme.accent : theme.border,
                                },
                              ]}
                            >
                              <Text
                                style={{
                                  color: active ? theme.accent : theme.text2,
                                  fontSize: 12.5,
                                  fontWeight: active ? '700' : '500',
                                }}
                              >
                                {lbl}
                              </Text>
                            </Pressable>
                          );
                        })}
                      </View>
                    </View>
                  )}

                  {/* Live Schedule Preview Box */}
                  <View
                    style={[
                      styles.previewBox,
                      {
                        backgroundColor: schedulePreview.ok ? theme.accentSoft : theme.errSoft,
                        borderColor: schedulePreview.ok ? theme.accentBorder : theme.errBorder,
                      },
                    ]}
                  >
                    {schedulePreview.ok ? (
                      <>
                        <Text style={{ color: theme.accent, fontSize: 12.5, fontWeight: '700' }}>
                          {schedulePreview.human}
                        </Text>
                        {schedulePreview.nextRuns && schedulePreview.nextRuns.length > 0 && (
                          <View style={styles.nextRunsBlock}>
                            <Text style={{ color: theme.text3, fontSize: 11, fontWeight: '600' }}>
                              接下来 3 次
                            </Text>
                            <View
                              style={[
                                styles.nextRunsCard,
                                { backgroundColor: theme.card, borderColor: theme.border },
                              ]}
                            >
                              {schedulePreview.nextRuns.map((stamp, idx) => (
                                <View
                                  key={idx}
                                  style={[
                                    styles.nextRunRow,
                                    idx > 0 && {
                                      borderTopWidth: StyleSheet.hairlineWidth,
                                      borderTopColor: theme.border,
                                    },
                                  ]}
                                >
                                  <Text
                                    style={{
                                      color: theme.accent,
                                      fontSize: 10.5,
                                      fontWeight: '700',
                                      fontFamily: MONO,
                                      width: 20,
                                    }}
                                  >
                                    #{idx + 1}
                                  </Text>
                                  <Text
                                    style={{
                                      color: theme.text2,
                                      fontSize: 11.5,
                                      fontFamily: MONO,
                                      flex: 1,
                                    }}
                                    numberOfLines={1}
                                  >
                                    {stamp}
                                  </Text>
                                </View>
                              ))}
                            </View>
                          </View>
                        )}
                      </>
                    ) : (
                      <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                        <Ionicons name="alert-circle-outline" size={14} color={theme.err} />
                        <Text style={{ color: theme.err, fontSize: 12, flex: 1 }}>
                          {schedulePreview.error}
                        </Text>
                      </View>
                    )}
                  </View>

                  {tr.kind !== 'manual' && (
                    <View style={styles.swRow}>
                      <View style={{ flex: 1, paddingRight: 10 }}>
                        <Text style={{ color: theme.text1, fontSize: 13, fontWeight: '600' }}>
                          上次未完成时跳过
                        </Text>
                      </View>
                      <GlassSwitch
                        theme={theme}
                        value={Boolean(draft.skipIfRunning)}
                        onValueChange={v => updateDraft({ skipIfRunning: v })}
                      />
                    </View>
                  )}

                  {/* Retention Policy (max runs count & max days) */}
                  <View style={{ gap: 10, paddingTop: 6, borderTopWidth: StyleSheet.hairlineWidth, borderTopColor: theme.border }}>
                    <View style={styles.field}>
                      <Text style={[styles.lbl, { color: theme.text3 }]}>
                        最多保留条数
                      </Text>
                      <View style={styles.chipWrap}>
                        {([
                          [0, '不限'],
                          [10, '10 条'],
                          [30, '30 条'],
                          [50, '50 条'],
                          [100, '100 条'],
                        ] as Array<[number, string]>).map(([n, lbl]) => {
                          const active = (Number(draft.maxRetainRuns) || 0) === n;
                          return (
                            <Pressable
                              key={n}
                              onPress={() => {
                                Haptics.selectionAsync().catch(() => {});
                                updateDraft({ maxRetainRuns: n });
                              }}
                              style={[
                                styles.chip,
                                {
                                  backgroundColor: active ? theme.accentSoft : theme.sub,
                                  borderColor: active ? theme.accent : theme.border,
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
                              </Text>
                            </Pressable>
                          );
                        })}
                        <TextInput
                          style={[
                            styles.input,
                            {
                              width: 72,
                              height: 32,
                              paddingVertical: 0,
                              paddingHorizontal: 10,
                              fontSize: 12.5,
                              backgroundColor: theme.sub,
                              borderColor: theme.border,
                              color: theme.text1,
                            },
                          ]}
                          keyboardType="number-pad"
                          value={String(Math.max(0, Number(draft.maxRetainRuns) || 0))}
                          onChangeText={v => {
                            const num = Math.max(0, Math.min(1000, parseInt(v.replace(/\D/g, ''), 10) || 0));
                            updateDraft({ maxRetainRuns: num });
                          }}
                          placeholder="0"
                          placeholderTextColor={theme.text3}
                        />
                      </View>
                    </View>

                    <View style={styles.field}>
                      <Text style={[styles.lbl, { color: theme.text3 }]}>
                        执行记录保留天数（0 = 不限）
                      </Text>
                      <View style={styles.chipWrap}>
                        {([
                          [0, '不限'],
                          [1, '1 天'],
                          [3, '3 天'],
                          [7, '7 天'],
                          [30, '30 天'],
                        ] as Array<[number, string]>).map(([n, lbl]) => {
                          const active = (Number(draft.maxRetainDays) || 0) === n;
                          return (
                            <Pressable
                              key={n}
                              onPress={() => {
                                Haptics.selectionAsync().catch(() => {});
                                updateDraft({ maxRetainDays: n });
                              }}
                              style={[
                                styles.chip,
                                {
                                  backgroundColor: active ? theme.accentSoft : theme.sub,
                                  borderColor: active ? theme.accent : theme.border,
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
                              </Text>
                            </Pressable>
                          );
                        })}
                        <TextInput
                          style={[
                            styles.input,
                            {
                              width: 72,
                              height: 32,
                              paddingVertical: 0,
                              paddingHorizontal: 10,
                              fontSize: 12.5,
                              backgroundColor: theme.sub,
                              borderColor: theme.border,
                              color: theme.text1,
                            },
                          ]}
                          keyboardType="number-pad"
                          value={String(Math.max(0, Number(draft.maxRetainDays) || 0))}
                          onChangeText={v => {
                            const num = Math.max(0, Math.min(3650, parseInt(v.replace(/\D/g, ''), 10) || 0));
                            updateDraft({ maxRetainDays: num });
                          }}
                          placeholder="0"
                          placeholderTextColor={theme.text3}
                        />
                      </View>
                    </View>
                  </View>
                </View>
              </GlassSurface>

              {/* Section 3: Execution & Prompt */}
              <GlassSurface theme={theme} strong blur={false} radius={RADIUS.lg}>
                <View style={styles.cardInner}>
                  <View style={styles.secHead}>
                    <Ionicons name="hardware-chip-outline" size={15} color={theme.accent} />
                    <Text style={[styles.secTitle, { color: theme.text1 }]}>执行工位与提示词</Text>
                  </View>

                  <View style={styles.field}>
                    <Text style={[styles.lbl, { color: theme.text3 }]}>执行工位</Text>
                    <View style={styles.chipWrap}>
                      {stations.map(st => {
                        const active = st.id === draft.stationId;
                        return (
                          <Pressable
                            key={st.id}
                            onPress={() => {
                              Haptics.selectionAsync().catch(() => {});
                              const defSub = st.subAgents?.find(a => a.default);
                              updateDraft({
                                stationId: st.id,
                                subAgent: defSub?.id || '',
                                model: defSub?.defaultModel || st.defaultModel || '',
                              });
                            }}
                            style={[
                              styles.chip,
                              {
                                backgroundColor: active ? theme.accentSoft : theme.sub,
                                borderColor: active ? theme.accent : theme.border,
                              },
                            ]}
                          >
                            <Text
                              style={{
                                color: active ? theme.accent : theme.text1,
                                fontSize: 12.5,
                                fontWeight: active ? '700' : '500',
                              }}
                            >
                              {st.name}
                            </Text>
                          </Pressable>
                        );
                      })}
                      {stations.length === 0 && (
                        <Text style={{ color: theme.warn, fontSize: 12 }}>当前暂无已就绪工位</Text>
                      )}
                    </View>
                  </View>

                  {(effectivePeers.length > 0 || Boolean(draft.runOnHostId)) && (
                    <View style={styles.field}>
                      <Text style={[styles.lbl, { color: theme.text3 }]}>执行电脑</Text>
                      <View style={styles.chipWrap}>
                        <Pressable
                          onPress={() => {
                            Haptics.selectionAsync().catch(() => {});
                            updateDraft({ runOnHostId: '' });
                          }}
                          style={[
                            styles.chip,
                            styles.hostChip,
                            {
                              backgroundColor: !draft.runOnHostId ? theme.accentSoft : theme.sub,
                              borderColor: !draft.runOnHostId ? theme.accent : theme.border,
                            },
                          ]}
                        >
                          <Ionicons
                            name="globe-outline"
                            size={12}
                            color={!draft.runOnHostId ? theme.accent : theme.text3}
                          />
                          <Text
                            style={{
                              color: !draft.runOnHostId ? theme.accent : theme.text1,
                              fontSize: 12.5,
                              fontWeight: !draft.runOnHostId ? '700' : '500',
                            }}
                          >
                            {autoExecHostLabel}
                          </Text>
                        </Pressable>
                        {effectivePeers.map(peer => {
                          const active = draft.runOnHostId === peer.hostId;
                          const isPreferred =
                            Boolean(effectivePreferredExecHostId) &&
                            peer.role !== 'mobile_client' &&
                            peer.hostId === effectivePreferredExecHostId;
                          const loadText = formatPeerLoadLabel(peer);
                          return (
                            <Pressable
                              key={peer.hostId}
                              onPress={() => {
                                Haptics.selectionAsync().catch(() => {});
                                updateDraft({ runOnHostId: peer.hostId });
                              }}
                              style={[
                                styles.chip,
                                styles.hostChip,
                                {
                                  backgroundColor: active ? theme.accentSoft : theme.sub,
                                  borderColor: active ? theme.accent : theme.border,
                                  opacity: peer.online || active ? 1 : 0.65,
                                },
                              ]}
                            >
                              <View
                                style={[
                                  styles.hostDot,
                                  { backgroundColor: peer.online ? theme.ok : theme.text3 },
                                ]}
                              />
                              <Text
                                style={{
                                  color: active ? theme.accent : theme.text1,
                                  fontSize: 12.5,
                                  fontWeight: active ? '700' : '500',
                                  maxWidth: 130,
                                }}
                                numberOfLines={1}
                              >
                                {resolvePeerHostName(
                                  peer.hostId,
                                  effectivePeers,
                                  peer.hostName,
                                  effectiveAliases,
                                )}
                              </Text>
                              {isPreferred && (
                                <Text
                                  style={{
                                    color: theme.accent,
                                    fontSize: 10.5,
                                    fontWeight: '700',
                                  }}
                                >
                                  ★ 优先
                                </Text>
                              )}
                              <Text
                                style={{
                                  color: active ? theme.accent : theme.text3,
                                  fontSize: 11,
                                }}
                              >
                                {loadText}
                              </Text>
                            </Pressable>
                          );
                        })}
                        {Boolean(draft.runOnHostId) &&
                          !effectivePeers.some(p => p.hostId === draft.runOnHostId) && (
                            <Pressable
                              onPress={() => {
                                Haptics.selectionAsync().catch(() => {});
                                updateDraft({ runOnHostId: draft.runOnHostId });
                              }}
                              style={[
                                styles.chip,
                                styles.hostChip,
                                {
                                  backgroundColor: theme.accentSoft,
                                  borderColor: theme.accent,
                                },
                              ]}
                            >
                              <View style={[styles.hostDot, { backgroundColor: theme.text3 }]} />
                              <Text
                                style={{ color: theme.accent, fontSize: 12.5, fontWeight: '700' }}
                                numberOfLines={1}
                              >
                                {draft.runOnHostId}
                              </Text>
                            </Pressable>
                          )}
                      </View>
                    </View>
                  )}

                  {/* Collapsible Advanced Execution Options */}
                  <Pressable
                    onPress={() => {
                      Haptics.selectionAsync().catch(() => {});
                      setAdvOpen(v => !v);
                    }}
                    style={[styles.collapseRow, { backgroundColor: theme.sub, borderColor: theme.border }]}
                  >
                    <Ionicons name="options-outline" size={14} color={theme.accent} />
                    <Text style={{ flex: 1, color: theme.text2, fontSize: 12 }} numberOfLines={1}>
                      高级参数 · {buildAutoAdvSummary(draft)}
                    </Text>
                    <Ionicons name={advOpen ? 'chevron-up' : 'chevron-down'} size={14} color={theme.text3} />
                  </Pressable>

                  {advOpen && (
                    <View style={[styles.subPanel, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                      {subAgents.length > 0 && (
                        <View style={styles.field}>
                          <Text style={[styles.lbl, { color: theme.text3 }]}>宿主子智能体</Text>
                          <View style={styles.chipWrap}>
                            <Pressable
                              onPress={() => updateDraft({ subAgent: '' })}
                              style={[
                                styles.miniChip,
                                {
                                  backgroundColor: !draft.subAgent ? theme.accentSoft : theme.card,
                                  borderColor: !draft.subAgent ? theme.accent : theme.border,
                                },
                              ]}
                            >
                              <Text style={{ color: !draft.subAgent ? theme.accent : theme.text2, fontSize: 12 }}>
                                默认
                              </Text>
                            </Pressable>
                            {subAgents.map(sa => {
                              const active = draft.subAgent === sa.id;
                              return (
                                <Pressable
                                  key={sa.id}
                                  onPress={() =>
                                    updateDraft({
                                      subAgent: sa.id,
                                      ...(sa.defaultModel ? { model: sa.defaultModel } : {}),
                                    })
                                  }
                                  style={[
                                    styles.miniChip,
                                    {
                                      backgroundColor: active ? theme.accentSoft : theme.card,
                                      borderColor: active ? theme.accent : theme.border,
                                    },
                                  ]}
                                >
                                  <Text style={{ color: active ? theme.accent : theme.text2, fontSize: 12 }}>
                                    {sa.name || sa.id}
                                  </Text>
                                </Pressable>
                              );
                            })}
                          </View>
                        </View>
                      )}

                      <View style={styles.field}>
                        <Text style={[styles.lbl, { color: theme.text3 }]}>模型</Text>
                        {modelOptions.length > 0 && (
                          <ScrollView horizontal showsHorizontalScrollIndicator={false}>
                            <View style={{ flexDirection: 'row', gap: 6, paddingBottom: 4 }}>
                              {modelOptions.slice(0, 10).map(m => {
                                const active = draft.model === m;
                                return (
                                  <Pressable
                                    key={m}
                                    onPress={() => updateDraft({ model: active ? '' : m })}
                                    style={[
                                      styles.miniChip,
                                      {
                                        backgroundColor: active ? theme.accentSoft : theme.card,
                                        borderColor: active ? theme.accent : theme.border,
                                      },
                                    ]}
                                  >
                                    <Text style={{ color: active ? theme.accent : theme.text2, fontSize: 11.5 }}>
                                      {m}
                                    </Text>
                                  </Pressable>
                                );
                              })}
                            </View>
                          </ScrollView>
                        )}
                        <TextInput
                          style={[
                            styles.smInput,
                            { backgroundColor: theme.card, borderColor: theme.border, color: theme.text1 },
                          ]}
                          value={draft.model || ''}
                          onChangeText={v => updateDraft({ model: v })}
                          placeholder="留空使用默认模型，或手填模型 ID"
                          placeholderTextColor={theme.text3}
                          autoCapitalize="none"
                        />
                      </View>

                      <View style={styles.field}>
                        <Text style={[styles.lbl, { color: theme.text3 }]}>思考深度</Text>
                        <View style={styles.chipWrap}>
                          {EFFORT_OPTIONS.map(ef => {
                            const active = (draft.effort || '') === ef.value;
                            return (
                              <Pressable
                                key={ef.value || 'def'}
                                onPress={() => updateDraft({ effort: ef.value })}
                                style={[
                                  styles.miniChip,
                                  {
                                    backgroundColor: active ? theme.accentSoft : theme.card,
                                    borderColor: active ? theme.accent : theme.border,
                                  },
                                ]}
                              >
                                <Text style={{ color: active ? theme.accent : theme.text2, fontSize: 12 }}>
                                  {ef.label}
                                </Text>
                              </Pressable>
                            );
                          })}
                        </View>
                      </View>

                      {repos.length > 0 && (
                        <View style={styles.field}>
                          <Text style={[styles.lbl, { color: theme.text3 }]}>工作区 / 仓库</Text>
                          <View style={styles.chipWrap}>
                            <Pressable
                              onPress={() => updateDraft({ repoPath: '' })}
                              style={[
                                styles.miniChip,
                                {
                                  backgroundColor: !draft.repoPath ? theme.accentSoft : theme.card,
                                  borderColor: !draft.repoPath ? theme.accent : theme.border,
                                },
                              ]}
                            >
                              <Text style={{ color: !draft.repoPath ? theme.accent : theme.text2, fontSize: 12 }}>
                                不限定仓库
                              </Text>
                            </Pressable>
                            {repos.slice(0, 12).map(r => {
                              const active = draft.repoPath === r.path;
                              return (
                                <Pressable
                                  key={r.path}
                                  onPress={() => updateDraft({ repoPath: r.path })}
                                  style={[
                                    styles.miniChip,
                                    {
                                      backgroundColor: active ? theme.accentSoft : theme.card,
                                      borderColor: active ? theme.accent : theme.border,
                                    },
                                  ]}
                                >
                                  <Text style={{ color: active ? theme.accent : theme.text2, fontSize: 12 }}>
                                    {r.name}
                                  </Text>
                                </Pressable>
                              );
                            })}
                          </View>
                        </View>
                      )}

                      <View style={styles.field}>
                        <Text style={[styles.lbl, { color: theme.text3 }]}>执行权限模式</Text>
                        <View style={styles.chipWrap}>
                          {PERMISSION_OPTIONS.map(pm => {
                            const active = (draft.permissionMode || 'autonomous_local') === pm.value;
                            return (
                              <Pressable
                                key={pm.value}
                                onPress={() => updateDraft({ permissionMode: pm.value })}
                                style={[
                                  styles.miniChip,
                                  {
                                    backgroundColor: active ? theme.accentSoft : theme.card,
                                    borderColor: active ? theme.accent : theme.border,
                                  },
                                ]}
                              >
                                <Text style={{ color: active ? theme.accent : theme.text2, fontSize: 12 }}>
                                  {pm.label}
                                </Text>
                              </Pressable>
                            );
                          })}
                        </View>
                      </View>

                      <View style={styles.swRow}>
                        <Text style={{ color: theme.text1, fontSize: 12.5, fontWeight: '600', flex: 1 }}>
                          作为代码任务执行（记录 Git 变更）
                        </Text>
                        <GlassSwitch
                          theme={theme}
                          value={Boolean(draft.isCodeTask)}
                          onValueChange={v => updateDraft({ isCodeTask: v })}
                        />
                      </View>
                    </View>
                  )}

                  {/* Prompt + Markdown Preview/Edit + Dynamic Variable Chips */}
                  <View style={styles.field}>
                    <View style={styles.rowBetween}>
                      <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6, flex: 1 }}>
                        <Text style={[styles.lbl, { color: theme.text3 }]}>执行提示词（Prompt）*</Text>
                        <Text style={{ color: theme.text3, fontSize: 11 }}>
                          {promptText ? `${promptText.length} 字 · ${promptLines} 行` : ''}
                        </Text>
                      </View>
                      <View style={[styles.modeSeg, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                        {(['preview', 'edit'] as const).map(m => {
                          const active = promptMode === m;
                          return (
                            <Pressable
                              key={m}
                              onPress={() => {
                                Haptics.selectionAsync().catch(() => {});
                                setPromptMode(m);
                              }}
                              style={[
                                styles.modeSegBtn,
                                active && { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder },
                              ]}
                            >
                              <Text
                                style={{
                                  color: active ? theme.accent : theme.text2,
                                  fontSize: 11.5,
                                  fontWeight: active ? '700' : '500',
                                }}
                              >
                                {m === 'preview' ? '预览' : '编辑'}
                              </Text>
                            </Pressable>
                          );
                        })}
                      </View>
                    </View>

                    {promptMode === 'preview' ? (
                      <Pressable
                        onPress={() => {
                          if (!draft.prompt.trim()) setPromptMode('edit');
                        }}
                        style={[
                          styles.promptPreviewBox,
                          { backgroundColor: theme.sub, borderColor: theme.border },
                        ]}
                      >
                        {draft.prompt.trim() ? (
                          <MarkdownView theme={theme} content={draft.prompt} compact />
                        ) : (
                          <Text style={{ color: theme.text3, fontSize: 12.5 }}>
                            暂无提示词内容，点击进入编辑…
                          </Text>
                        )}
                      </Pressable>
                    ) : (
                      <>
                        <ScrollView horizontal showsHorizontalScrollIndicator={false}>
                          <View style={{ flexDirection: 'row', gap: 6, paddingBottom: 4 }}>
                            {AUTO_PROMPT_VARS.map(v => (
                              <Pressable
                                key={v.token}
                                onPress={() => {
                                  Haptics.selectionAsync().catch(() => {});
                                  const sep =
                                    draft.prompt && !draft.prompt.endsWith(' ') && !draft.prompt.endsWith('\n')
                                      ? ' '
                                      : '';
                                  updateDraft({ prompt: `${draft.prompt}${sep}${v.token}` });
                                }}
                                style={[
                                  styles.varChip,
                                  { backgroundColor: theme.sub, borderColor: theme.border },
                                ]}
                              >
                                <Text style={{ color: theme.accent, fontSize: 11, fontFamily: MONO }}>
                                  {v.token}
                                </Text>
                                <Text style={{ color: theme.text2, fontSize: 11 }}>{v.label}</Text>
                              </Pressable>
                            ))}
                          </View>
                        </ScrollView>

                        <TextInput
                          style={[
                            styles.promptInput,
                            { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 },
                          ]}
                          value={draft.prompt}
                          onChangeText={v => updateDraft({ prompt: v })}
                          multiline
                          scrollEnabled={false}
                          placeholder="写清楚自动化触发后要智能体执行什么任务、核对什么数据、输出什么格式…"
                          placeholderTextColor={theme.text3}
                        />
                      </>
                    )}
                  </View>
                </View>
              </GlassSurface>

              {/* Section 4: Callbacks */}
              <GlassSurface theme={theme} strong blur={false} radius={RADIUS.lg}>
                <View style={styles.cardInner}>
                  <View style={styles.rowBetween}>
                    <View style={styles.secHead}>
                      <Ionicons name="notifications-outline" size={15} color={theme.accent} />
                      <Text style={[styles.secTitle, { color: theme.text1 }]}>
                        执行完成回调{cbs.length > 0 ? ` (${cbs.length})` : ''}
                      </Text>
                    </View>
                    <Pressable
                      onPress={addCallback}
                      style={[
                        styles.addCbBtn,
                        { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder },
                      ]}
                    >
                      <Ionicons name="add" size={14} color={theme.accent} />
                      <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '700' }}>添加回调</Text>
                    </Pressable>
                  </View>

                  {cbs.length === 0 ? (
                    <Text style={{ color: theme.text3, fontSize: 12.5, lineHeight: 18 }}>
                      尚未添加回调。可配置 Webhook、钉钉群/单聊通知、桌面提醒或自动创建后续待办。
                    </Text>
                  ) : (
                    <View style={{ gap: 10 }}>
                      {cbs.map((cb, idx) => {
                        const testState = cbTestRes[cb.id];
                        return (
                          <View
                            key={cb.id || idx}
                            style={[
                              styles.cbCard,
                              { backgroundColor: theme.sub, borderColor: theme.border },
                            ]}
                          >
                            <View style={styles.rowBetween}>
                              <View style={{ flexDirection: 'row', alignItems: 'center', gap: 8 }}>
                                <GlassSwitch
                                  theme={theme}
                                  value={cb.enabled !== false}
                                  onValueChange={v => updateCallback(idx, { enabled: v })}
                                />
                                <Text style={{ color: theme.text2, fontSize: 12, fontWeight: '700' }}>
                                  回调 #{idx + 1}
                                </Text>
                              </View>
                              <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                                <Pressable
                                  disabled={!online || testingCbId === cb.id}
                                  onPress={() => void handleTestCb(cb)}
                                  style={[
                                    styles.cbMiniBtn,
                                    { backgroundColor: theme.card, borderColor: theme.border },
                                  ]}
                                >
                                  <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '600' }}>
                                    {testingCbId === cb.id ? '测试中…' : '测试'}
                                  </Text>
                                </Pressable>
                                <Pressable
                                  onPress={() => removeCallback(idx)}
                                  style={[
                                    styles.cbMiniBtn,
                                    { backgroundColor: theme.errSoft, borderColor: theme.errBorder },
                                  ]}
                                  hitSlop={4}
                                >
                                  <Ionicons name="trash-outline" size={13} color={theme.err} />
                                </Pressable>
                              </View>
                            </View>

                            {/* Callback Kind */}
                            <View style={styles.chipWrap}>
                              {CALLBACK_KIND_OPTIONS.map(k => {
                                const active = cb.kind === k.value;
                                return (
                                  <Pressable
                                    key={k.value}
                                    onPress={() => updateCallback(idx, { kind: k.value })}
                                    style={[
                                      styles.miniChip,
                                      {
                                        backgroundColor: active ? theme.accentSoft : theme.card,
                                        borderColor: active ? theme.accent : theme.border,
                                      },
                                    ]}
                                  >
                                    <Text
                                      style={{
                                        color: active ? theme.accent : theme.text2,
                                        fontSize: 11.5,
                                        fontWeight: active ? '700' : '500',
                                      }}
                                    >
                                      {k.label}
                                    </Text>
                                  </Pressable>
                                );
                              })}
                            </View>

                            {/* Callback Trigger Status */}
                            <View style={styles.chipWrap}>
                              {CALLBACK_STATUS_OPTIONS.map(st => {
                                const active = (cb.onStatus || 'all') === st.value;
                                return (
                                  <Pressable
                                    key={st.value}
                                    onPress={() => updateCallback(idx, { onStatus: st.value })}
                                    style={[
                                      styles.miniChip,
                                      {
                                        backgroundColor: active ? theme.accentSoft : theme.card,
                                        borderColor: active ? theme.accent : theme.border,
                                      },
                                    ]}
                                  >
                                    <Text
                                      style={{
                                        color: active ? theme.accent : theme.text3,
                                        fontSize: 11,
                                        fontWeight: active ? '700' : '500',
                                      }}
                                    >
                                      {st.label}
                                    </Text>
                                  </Pressable>
                                );
                              })}
                            </View>

                            {/* Kind-specific Inputs */}
                            {cb.kind === 'webhook' && (
                              <View style={{ gap: 7 }}>
                                <TextInput
                                  style={[
                                    styles.smInput,
                                    { backgroundColor: theme.card, borderColor: theme.border, color: theme.text1 },
                                  ]}
                                  value={cb.url || ''}
                                  onChangeText={v => updateCallback(idx, { url: v })}
                                  placeholder="Webhook URL (https://...)"
                                  placeholderTextColor={theme.text3}
                                  autoCapitalize="none"
                                />
                                <TextInput
                                  style={[
                                    styles.smInput,
                                    { backgroundColor: theme.card, borderColor: theme.border, color: theme.text1 },
                                  ]}
                                  value={cb.secret || ''}
                                  onChangeText={v => updateCallback(idx, { secret: v })}
                                  placeholder="可选：HMAC-SHA256 签名密钥"
                                  placeholderTextColor={theme.text3}
                                  autoCapitalize="none"
                                />
                              </View>
                            )}

                            {cb.kind === 'dingtalk' && (
                              <View style={{ gap: 7 }}>
                                <View style={styles.chipWrap}>
                                  {(
                                    [
                                      ['group', '发送到钉钉群聊'],
                                      ['dm', '单聊发送给个人'],
                                    ] as const
                                  ).map(([m, l]) => {
                                    const active = (cb.dingTalkMode || 'group') === m;
                                    return (
                                      <Pressable
                                        key={m}
                                        onPress={() => updateCallback(idx, { dingTalkMode: m })}
                                        style={[
                                          styles.miniChip,
                                          {
                                            backgroundColor: active ? theme.accentSoft : theme.card,
                                            borderColor: active ? theme.accent : theme.border,
                                          },
                                        ]}
                                      >
                                        <Text
                                          style={{
                                            color: active ? theme.accent : theme.text2,
                                            fontSize: 11.5,
                                            fontWeight: active ? '700' : '500',
                                          }}
                                        >
                                          {l}
                                        </Text>
                                      </Pressable>
                                    );
                                  })}
                                </View>
                                <TextInput
                                  style={[
                                    styles.smInput,
                                    { backgroundColor: theme.card, borderColor: theme.border, color: theme.text1 },
                                  ]}
                                  value={cb.dingTalkTarget || ''}
                                  onChangeText={v => updateCallback(idx, { dingTalkTarget: v })}
                                  placeholder="群名 / 成员姓名或目标标识"
                                  placeholderTextColor={theme.text3}
                                />
                                {dingTalkSuggestions.length > 0 && (
                                  <View style={styles.chipWrap}>
                                    {dingTalkSuggestions.slice(0, 8).map(g => (
                                      <Pressable
                                        key={g}
                                        onPress={() => updateCallback(idx, { dingTalkTarget: g })}
                                        style={[
                                          styles.miniChip,
                                          { backgroundColor: theme.card, borderColor: theme.border },
                                        ]}
                                      >
                                        <Text style={{ color: theme.text2, fontSize: 11 }}>{g}</Text>
                                      </Pressable>
                                    ))}
                                  </View>
                                )}
                              </View>
                            )}

                            {cb.kind === 'create_task' && (
                              <View style={{ gap: 7 }}>
                                <TextInput
                                  style={[
                                    styles.smInput,
                                    { backgroundColor: theme.card, borderColor: theme.border, color: theme.text1 },
                                  ]}
                                  value={cb.followUpTitle || ''}
                                  onChangeText={v => updateCallback(idx, { followUpTitle: v })}
                                  placeholder="后续待办标题（留空自动生成）"
                                  placeholderTextColor={theme.text3}
                                />
                                <TextInput
                                  style={[
                                    styles.smInput,
                                    { backgroundColor: theme.card, borderColor: theme.border, color: theme.text1 },
                                  ]}
                                  value={cb.followUpPrompt || ''}
                                  onChangeText={v => updateCallback(idx, { followUpPrompt: v })}
                                  placeholder="附加给后续待办的处理说明"
                                  placeholderTextColor={theme.text3}
                                />
                              </View>
                            )}

                            {cb.kind === 'notify' && (
                              <Text style={{ color: theme.text3, fontSize: 11.5 }}>
                                自动化执行结束时弹出桌面系统通知并播放提示音。
                              </Text>
                            )}

                            {testState && (
                              <View
                                style={[
                                  styles.testResultBar,
                                  {
                                    backgroundColor: testState.ok ? theme.okSoft : theme.errSoft,
                                    borderColor: testState.ok ? theme.okBorder : theme.errBorder,
                                  },
                                ]}
                              >
                                <Ionicons
                                  name={testState.ok ? 'checkmark-circle' : 'close-circle'}
                                  size={13}
                                  color={testState.ok ? theme.ok : theme.err}
                                />
                                <Text
                                  style={{
                                    color: testState.ok ? theme.ok : theme.err,
                                    fontSize: 11.5,
                                    flex: 1,
                                  }}
                                >
                                  {testState.detail}
                                </Text>
                              </View>
                            )}
                          </View>
                        );
                      })}
                    </View>
                  )}
                </View>
              </GlassSurface>
            </ScrollView>

            {/* Pinned Footer */}
            <View
              style={[
                styles.footer,
                {
                  borderTopColor: theme.glassBorder,
                  backgroundColor: theme.glassBgStrong,
                  paddingBottom: Math.max(insets.bottom, 14) + 8,
                  overflow: 'hidden',
                },
              ]}
            >
              <GlassBlurLayer theme={theme} strong />
              <GlassTopSheen theme={theme} inset={12} />
              <View style={styles.footerBtns}>
                {isEditingExisting && (
                  <>
                    <Pressable
                      disabled={!online || deleting}
                      onPress={handleDelete}
                      style={[
                        styles.footerIconBtn,
                        { backgroundColor: theme.errSoft, borderColor: theme.errBorder },
                      ]}
                      hitSlop={4}
                    >
                      <Ionicons name="trash-outline" size={16} color={theme.err} />
                    </Pressable>
                    <Pressable
                      onPress={handleDuplicate}
                      style={[
                        styles.footerIconBtn,
                        { backgroundColor: theme.sub, borderColor: theme.border },
                      ]}
                      hitSlop={4}
                    >
                      <Ionicons name="copy-outline" size={16} color={theme.text2} />
                    </Pressable>
                    <GlassButton
                      theme={theme}
                      variant="glass"
                      size="sm"
                      icon="play-outline"
                      label={running ? '启动中…' : '运行'}
                      disabled={!online || running || saving}
                      onPress={() => void handleRunNow()}
                    />
                  </>
                )}
                {aiRounds > 0 && (
                  <GlassButton
                    theme={theme}
                    variant="glass"
                    size="sm"
                    label="放弃"
                    disabled={saving || aiLoading}
                    onPress={handleDiscardAI}
                  />
                )}
                <GlassButton
                  theme={theme}
                  variant="primary"
                  size="sm"
                  icon="checkmark-outline"
                  label={saving ? '保存中…' : aiRounds > 0 ? '应用并保存' : '保存规则'}
                  disabled={!online || saving || deleting || aiLoading}
                  onPress={() => void handleSave()}
                  style={{ flex: 1 }}
                />
              </View>
            </View>
          </KeyboardAvoidingView>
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
  circleBtn: {
    width: 34,
    height: 34,
    borderRadius: 17,
    alignItems: 'center',
    justifyContent: 'center',
  },
  headerTitle: { fontSize: 16, fontWeight: '700', flexShrink: 1 },
  dirtyBadge: {
    paddingHorizontal: 6,
    paddingVertical: 2,
    borderRadius: RADIUS.pill,
  },
  aiHeaderPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 9,
    paddingVertical: 5,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  aiInput: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.md,
    paddingHorizontal: 11,
    paddingVertical: 9,
    minHeight: 64,
    maxHeight: 130,
    fontSize: 13,
    lineHeight: 19,
    textAlignVertical: 'top',
  },
  aiResultBox: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.md,
    padding: 10,
    gap: 6,
  },
  scrollBody: { paddingHorizontal: 14, paddingTop: 12, paddingBottom: 28, gap: 12 },
  cardInner: { padding: 14, gap: 11 },
  secHead: { flexDirection: 'row', alignItems: 'center', gap: 6 },
  secTitle: { fontSize: 14, fontWeight: '700' },
  rowBetween: { flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between', gap: 8 },
  field: { gap: 6 },
  lbl: { fontSize: 11.5, fontWeight: '600' },
  input: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.md,
    paddingHorizontal: 12,
    height: 42,
    fontSize: 13.5,
  },
  descInput: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.md,
    paddingHorizontal: 12,
    paddingVertical: 10,
    minHeight: 72,
    maxHeight: 132,
    fontSize: 13.5,
    lineHeight: 20,
    textAlignVertical: 'top',
  },
  smInput: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.sm,
    paddingHorizontal: 10,
    height: 38,
    fontSize: 12.5,
  },
  promptInput: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.md,
    paddingHorizontal: 12,
    paddingVertical: 10,
    minHeight: 140,
    fontSize: 13.5,
    lineHeight: 20,
    textAlignVertical: 'top',
  },
  modeSeg: {
    flexDirection: 'row',
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
    padding: 2,
    gap: 2,
  },
  modeSegBtn: {
    paddingHorizontal: 10,
    paddingVertical: 3.5,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
    borderColor: 'transparent',
  },
  promptPreviewBox: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.md,
    paddingHorizontal: 12,
    paddingVertical: 10,
    minHeight: 80,
  },
  swRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 8,
    paddingTop: 2,
  },
  chipWrap: { flexDirection: 'row', flexWrap: 'wrap', alignItems: 'center', gap: 6 },
  triggerGrid: {
    flexDirection: 'row',
    flexWrap: 'wrap',
    justifyContent: 'space-between',
    rowGap: 7,
  },
  triggerChip: {
    width: '31.6%',
    paddingVertical: 7.5,
    paddingHorizontal: 6,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
    alignItems: 'center',
    justifyContent: 'center',
  },
  chip: {
    paddingHorizontal: 11,
    paddingVertical: 6.5,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  hostChip: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    maxWidth: '100%',
  },
  hostDot: {
    width: 6,
    height: 6,
    borderRadius: 3,
  },
  miniChip: {
    paddingHorizontal: 9.5,
    paddingVertical: 5,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  varChip: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    paddingHorizontal: 9,
    paddingVertical: 5,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  previewBox: {
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    paddingHorizontal: 11,
    paddingVertical: 9,
    gap: 7,
  },
  nextRunsBlock: {
    gap: 5,
  },
  nextRunsCard: {
    borderRadius: RADIUS.sm,
    borderWidth: StyleSheet.hairlineWidth,
    overflow: 'hidden',
  },
  nextRunRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 9,
    paddingVertical: 5,
  },
  collapseRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 7,
    paddingHorizontal: 11,
    paddingVertical: 9,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
  },
  subPanel: {
    padding: 11,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    gap: 10,
  },
  addCbBtn: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 3,
    paddingHorizontal: 10,
    paddingVertical: 5,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  cbCard: {
    padding: 11,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    gap: 9,
  },
  cbMiniBtn: {
    paddingHorizontal: 9,
    paddingVertical: 5,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
    alignItems: 'center',
    justifyContent: 'center',
  },
  testResultBar: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 9,
    paddingVertical: 6,
    borderRadius: RADIUS.sm,
    borderWidth: StyleSheet.hairlineWidth,
  },
  footer: {
    paddingHorizontal: 14,
    paddingTop: 10,
    borderTopWidth: StyleSheet.hairlineWidth,
  },
  footerBtns: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
  },
  footerIconBtn: {
    width: 38,
    height: 38,
    borderRadius: 19,
    borderWidth: StyleSheet.hairlineWidth,
    alignItems: 'center',
    justifyContent: 'center',
  },
});
