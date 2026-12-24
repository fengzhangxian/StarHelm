import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  Alert,
  FlatList,
  Pressable,
  RefreshControl,
  ScrollView,
  StyleSheet,
  Text,
  View,
} from 'react-native';
import * as Haptics from 'expo-haptics';
import { LinearGradient } from 'expo-linear-gradient';
import { Ionicons } from '@expo/vector-icons';
import { BottomSheet } from '../components/BottomSheet';
import { AutomationEditorModal } from '../components/AutomationEditorModal';
import { GlassButton, GlassSpinner, GlassSurface, GlassSwitch } from '../components/LiquidGlass';
import { MarkdownView } from '../components/MarkdownView';
import {
  CALLBACK_KIND_LABEL,
  TRIGGER_REASON_LABEL,
  formatAutoTime,
  formatAutoTriggerSummary,
  formatStationLabel,
} from '../utils/automationHelpers';
import { RADIUS, type ThemePalette } from '../theme';
import type {
  AutomationCallback,
  AutomationCallbackResult,
  AutomationDraftRequest,
  AutomationDraftResult,
  AutomationRule,
  AutomationRun,
  AutomationTemplate,
  MobileSpacePeer,
  MobileStationOption,
  RepoEntry,
} from '../types';
import { resolvePeerHostName } from '../utils/dispatchHelpers';

export interface AutomationsScreenProps {
  theme: ThemePalette;
  rules: AutomationRule[];
  runs: AutomationRun[];
  templates: AutomationTemplate[];
  stations: MobileStationOption[];
  repos: RepoEntry[];
  spacePeers?: MobileSpacePeer[];
  memberAliases?: Record<string, string> | null;
  dingTalkSuggestions: string[];
  online: boolean;
  refreshing: boolean;
  unsupportedByHost?: boolean;
  onRefresh: () => void;
  onSaveRule: (rule: AutomationRule) => Promise<AutomationRule>;
  onDeleteRule: (id: string) => Promise<void>;
  onToggleRule: (id: string, enabled: boolean) => Promise<void>;
  onRunRuleNow: (id: string) => Promise<void>;
  onDeleteRun?: (id: string) => Promise<void>;
  onClearRuns?: (automationId: string) => Promise<number>;
  onTestCallback: (cb: AutomationCallback) => Promise<AutomationCallbackResult>;
  onGenerateDraft?: (req: AutomationDraftRequest) => Promise<AutomationDraftResult>;
  onCancelGenerateDraft?: (requestId: string) => Promise<void>;
  pendingAISeed?: string;
  onConsumeAISeed?: () => void;
  onJumpToTask: (taskId: string) => void;
}

type AutoTab = 'rules' | 'runs';

function hexWithAlpha0(color: string): string {
  const m = color.trim().match(/^#([0-9a-f]{6})$/i);
  if (m) return `#${m[1]}00`;
  return 'transparent';
}

const automationRuleKeyExtractor = (r: AutomationRule) => r.id;
const automationRunKeyExtractor = (r: AutomationRun) => r.id;

interface AutomationRuleRowItemProps {
  rule: AutomationRule;
  theme: ThemePalette;
  stationNameMap: Map<string, string>;
  spacePeers: MobileSpacePeer[];
  memberAliases: Record<string, string> | null;
  online: boolean;
  unsupportedByHost: boolean;
  isBusy: boolean;
  onEdit: (rule: AutomationRule) => void;
  onToggle: (rule: AutomationRule, nextEnabled: boolean) => void;
  onRunNow: (rule: AutomationRule) => void;
}

const AutomationRuleRowItem = React.memo(function AutomationRuleRowItem({
  rule,
  theme,
  stationNameMap,
  spacePeers,
  memberAliases,
  online,
  unsupportedByHost,
  isBusy,
  onEdit,
  onToggle,
  onRunNow,
}: AutomationRuleRowItemProps) {
  const isRunning = rule.lastStatus === 'running';
  const isFailed = rule.lastStatus === 'failed';
  const dotColor = isRunning
    ? theme.accent
    : isFailed
      ? theme.err
      : rule.enabled
        ? theme.ok
        : theme.text3;
  const stLabel = formatStationLabel(rule.stationId, stationNameMap);
  const runHostLabel = rule.runOnHostId
    ? resolvePeerHostName(rule.runOnHostId, spacePeers, undefined, memberAliases)
    : '';
  const cbCount = (rule.callbacks || []).filter(c => c.enabled !== false).length;

  return (
    <Pressable
      onPress={() => onEdit(rule)}
      style={({ pressed }) => [{ opacity: pressed ? 0.88 : 1 }]}
    >
      <GlassSurface theme={theme} blur={false} radius={RADIUS.lg}>
        <View style={styles.cardInner}>
          {/* Row 1: Status dot + Name + GlassSwitch */}
          <View style={styles.cardTop}>
            <View style={[styles.statusDot, { backgroundColor: dotColor }]} />
            <Text style={[styles.cardTitle, { color: theme.text1 }]} numberOfLines={1}>
              {rule.name}
            </Text>
            <GlassSwitch
              theme={theme}
              value={Boolean(rule.enabled)}
              disabled={!online || isBusy || unsupportedByHost}
              onValueChange={next => onToggle(rule, next)}
            />
          </View>

          {/* Row 2: Trigger & Station Metadata Chips */}
          <View style={styles.chipRow}>
            <View style={[styles.metaChip, { backgroundColor: theme.accentSoft }]}>
              <Ionicons name="time-outline" size={11.5} color={theme.accent} />
              <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '600' }}>
                {formatAutoTriggerSummary(rule.trigger)}
              </Text>
            </View>
            <View style={[styles.metaChip, { backgroundColor: theme.sub }]}>
              <Ionicons name="hardware-chip-outline" size={11.5} color={theme.text3} />
              <Text style={{ color: theme.text2, fontSize: 11.5, fontWeight: '500' }} numberOfLines={1}>
                {stLabel}
                {rule.model ? ` · ${rule.model}` : ''}
              </Text>
            </View>
            {runHostLabel ? (
              <View style={[styles.metaChip, { backgroundColor: theme.sub }]}>
                <Ionicons name="desktop-outline" size={11} color={theme.text3} />
                <Text
                  style={{ color: theme.text2, fontSize: 11, fontWeight: '500', maxWidth: 110 }}
                  numberOfLines={1}
                >
                  {runHostLabel}
                </Text>
              </View>
            ) : null}
            {cbCount > 0 && (
              <View style={[styles.metaChip, { backgroundColor: theme.sub }]}>
                <Ionicons name="notifications-outline" size={11} color={theme.text3} />
                <Text style={{ color: theme.text3, fontSize: 11 }}>{cbCount} 回调</Text>
              </View>
            )}
          </View>

          {/* Row 3: Description or plain Prompt excerpt */}
          {(rule.description || rule.prompt) ? (
            <Text style={[styles.excerpt, { color: theme.text2 }]} numberOfLines={2}>
              {rule.description ||
                rule.prompt
                  .replace(/^#+\s*/gm, '')
                  .replace(/[*_`~]/g, '')
                  .replace(/\s+/g, ' ')
                  .trim()}
            </Text>
          ) : null}

          {/* Row 4: Next schedule / Run stats + 1-tap Run Now */}
          <View style={[styles.cardFoot, { borderTopColor: theme.border }]}>
            <Text style={{ color: theme.text3, fontSize: 11.5, flex: 1 }} numberOfLines={1}>
              {isRunning
                ? '正在执行中…'
                : rule.nextRunAt
                  ? `下次：${formatAutoTime(rule.nextRunAt)}`
                  : rule.runCount
                    ? `已运行 ${rule.runCount} 次`
                    : '等待手动或事件触发'}
            </Text>

            <Pressable
              disabled={!online || isBusy || unsupportedByHost}
              onPress={e => {
                e.stopPropagation();
                onRunNow(rule);
              }}
              style={[
                styles.runPill,
                {
                  backgroundColor: theme.accentSoft,
                  borderColor: theme.accentBorder,
                  opacity: online && !isBusy ? 1 : 0.45,
                },
              ]}
              hitSlop={6}
            >
              {isBusy ? (
                <GlassSpinner theme={theme} size={13} />
              ) : (
                <Ionicons name="play" size={11.5} color={theme.accent} />
              )}
              <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '700' }}>
                {isBusy ? '启动中' : '立即运行'}
              </Text>
            </Pressable>
          </View>
        </View>
      </GlassSurface>
    </Pressable>
  );
});

interface AutomationRunRowItemProps {
  run: AutomationRun;
  theme: ThemePalette;
  spacePeers: MobileSpacePeer[];
  memberAliases: Record<string, string> | null;
  online: boolean;
  onDeleteRun?: (id: string) => void;
  onJumpToTask: (taskId: string) => void;
}

const AutomationRunRowItem = React.memo(function AutomationRunRowItem({
  run,
  theme,
  spacePeers,
  memberAliases,
  online,
  onDeleteRun,
  onJumpToTask,
}: AutomationRunRowItemProps) {
  const isOk = run.status === 'completed';
  const isErr = run.status === 'failed';
  const isRun = run.status === 'running';
  const stBg = isOk ? theme.okSoft : isErr ? theme.errSoft : theme.accentSoft;
  const stFg = isOk ? theme.ok : isErr ? theme.err : theme.accent;
  const stLbl = isOk ? '已完成' : isErr ? '失败' : '执行中';
  const runHostLabel = run.hostId
    ? resolvePeerHostName(run.hostId, spacePeers, undefined, memberAliases)
    : '';
  const cbs = run.callbackResults || [];

  return (
    <GlassSurface theme={theme} blur={false} radius={RADIUS.lg}>
      <View style={styles.cardInner}>
        <View style={styles.cardTop}>
          <View style={[styles.badge, { backgroundColor: stBg }]}>
            {isRun && <GlassSpinner theme={theme} size={11} />}
            <Text style={{ color: stFg, fontSize: 11.5, fontWeight: '700' }}>{stLbl}</Text>
          </View>
          <Text style={[styles.cardTitle, { color: theme.text1 }]} numberOfLines={1}>
            {run.automationName || run.automationId}
          </Text>
          {online && onDeleteRun && !isRun && (
            <Pressable
              accessibilityRole="button"
              accessibilityLabel="删除记录"
              hitSlop={8}
              onPress={() => onDeleteRun(run.id)}
            >
              <Ionicons name="trash-outline" size={16} color={theme.text3} />
            </Pressable>
          )}
        </View>

        <View style={styles.chipRow}>
          <View style={[styles.metaChip, { backgroundColor: theme.sub }]}>
            <Text style={{ color: theme.text2, fontSize: 11 }}>
              {TRIGGER_REASON_LABEL[run.triggerReason] || run.triggerReason || '手动触发'}
            </Text>
          </View>
          {runHostLabel ? (
            <View style={[styles.metaChip, { backgroundColor: theme.sub }]}>
              <Ionicons name="desktop-outline" size={10.5} color={theme.text3} />
              <Text
                style={{ color: theme.text2, fontSize: 11, maxWidth: 110 }}
                numberOfLines={1}
              >
                {runHostLabel}
              </Text>
            </View>
          ) : null}
          <Text style={{ color: theme.text3, fontSize: 11.5 }}>
            {formatAutoTime(run.startedAt)}
            {run.durationSec ? ` · 耗时 ${run.durationSec}s` : ''}
          </Text>
        </View>

        {run.summary ? (
          <View style={[styles.runSummaryBox, { borderTopColor: theme.border }]}>
            <MarkdownView theme={theme} content={run.summary} compact taskId={run.taskId} />
          </View>
        ) : null}

        {run.error ? (
          <View style={[styles.errBox, { backgroundColor: theme.errSoft, borderColor: theme.errBorder }]}>
            <Text style={{ color: theme.err, fontSize: 12, lineHeight: 17 }}>
              错误：{run.error}
            </Text>
          </View>
        ) : null}

        {cbs.length > 0 && (
          <View style={styles.chipRow}>
            {cbs.map((cr, idx) => (
              <View
                key={`${cr.callbackId}_${idx}`}
                style={[
                  styles.metaChip,
                  {
                    backgroundColor: cr.success ? theme.okSoft : theme.errSoft,
                  },
                ]}
              >
                <Text
                  style={{
                    color: cr.success ? theme.ok : theme.err,
                    fontSize: 11,
                    fontWeight: '600',
                  }}
                  numberOfLines={1}
                >
                  {cr.success ? '✓' : '✗'} {CALLBACK_KIND_LABEL[cr.kind] || cr.kind}
                  {cr.statusCode ? ` ${cr.statusCode}` : ''}
                  {cr.detail ? ` · ${cr.detail.slice(0, 28)}` : ''}
                </Text>
              </View>
            ))}
          </View>
        )}

        {run.taskId ? (
          <View style={[styles.cardFoot, { borderTopColor: theme.border }]}>
            <Text style={{ color: theme.text3, fontSize: 11.5, flex: 1 }}>
              关联任务：{run.taskId}
            </Text>
            <Pressable
              accessibilityRole="button"
              hitSlop={8}
              onPress={() => {
                Haptics.selectionAsync().catch(() => {});
                onJumpToTask(run.taskId!);
              }}
              style={({ pressed }) => [
                styles.runPill,
                {
                  backgroundColor: theme.sub,
                  borderColor: theme.border,
                  opacity: pressed ? 0.72 : 1,
                },
              ]}
            >
              <Ionicons name="terminal-outline" size={12.5} color={theme.accent} />
              <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '700' }}>
                查看任务终端
              </Text>
            </Pressable>
          </View>
        ) : null}
      </View>
    </GlassSurface>
  );
});

export const AutomationsScreen = React.memo(function AutomationsScreen({
  theme,
  rules,
  runs,
  templates,
  stations,
  repos,
  spacePeers = [],
  memberAliases = null,
  dingTalkSuggestions,
  online,
  refreshing,
  unsupportedByHost = false,
  onRefresh,
  onSaveRule,
  onDeleteRule,
  onToggleRule,
  onRunRuleNow,
  onDeleteRun,
  onClearRuns,
  onTestCallback,
  onGenerateDraft,
  onCancelGenerateDraft,
  pendingAISeed,
  onConsumeAISeed,
  onJumpToTask,
}: AutomationsScreenProps) {
  const [subTab, setSubTab] = useState<AutoTab>('rules');
  const [runsRuleFilter, setRunsRuleFilter] = useState<string>('all');
  const [editorOpen, setEditorOpen] = useState(false);
  const [editingRule, setEditingRule] = useState<AutomationRule | null>(null);
  const [templatesOpen, setTemplatesOpen] = useState(false);
  const [busyRuleId, setBusyRuleId] = useState<string | null>(null);
  const [enablingTplId, setEnablingTplId] = useState<string | null>(null);
  const [editorAISeed, setEditorAISeed] = useState('');
  const [initialLoading, setInitialLoading] = useState(
    () => online && !unsupportedByHost && rules.length === 0 && runs.length === 0 && templates.length === 0,
  );
  const wasRefreshingRef = useRef(refreshing);

  useEffect(() => {
    if (!initialLoading) return;
    if (
      !online ||
      unsupportedByHost ||
      rules.length > 0 ||
      runs.length > 0 ||
      templates.length > 0 ||
      (wasRefreshingRef.current && !refreshing)
    ) {
      setInitialLoading(false);
      return;
    }
    const timer = setTimeout(() => setInitialLoading(false), 1200);
    return () => clearTimeout(timer);
  }, [initialLoading, online, unsupportedByHost, rules.length, runs.length, templates.length, refreshing]);

  useEffect(() => {
    wasRefreshingRef.current = refreshing;
  }, [refreshing]);

  const isLoadingRules = (refreshing || initialLoading) && rules.length === 0 && online && !unsupportedByHost;
  const isLoadingRuns = (refreshing || initialLoading) && runs.length === 0 && online && !unsupportedByHost;

  useEffect(() => {
    if (!unsupportedByHost && pendingAISeed && pendingAISeed.trim()) {
      setEditingRule(null);
      setEditorAISeed(pendingAISeed.trim());
      setEditorOpen(true);
      onConsumeAISeed?.();
    }
  }, [unsupportedByHost, pendingAISeed, onConsumeAISeed]);

  const rulesListRef = useRef<FlatList<AutomationRule> | null>(null);
  const runsListRef = useRef<FlatList<AutomationRun> | null>(null);

  const enabledCount = useMemo(() => rules.filter(r => r.enabled).length, [rules]);
  const runningCount = useMemo(
    () => runs.filter(r => r.status === 'running').length,
    [runs],
  );

  useEffect(() => {
    if (runsRuleFilter === 'all') return;
    const existsInRules = rules.some(r => r.id === runsRuleFilter);
    const existsInRuns = runs.some(r => r.automationId === runsRuleFilter);
    if (!existsInRules && !existsInRuns) {
      setRunsRuleFilter('all');
    }
  }, [runsRuleFilter, rules, runs]);

  const filteredRuns = useMemo(() => {
    if (runsRuleFilter === 'all') return runs;
    return runs.filter(r => r.automationId === runsRuleFilter);
  }, [runs, runsRuleFilter]);

  const stationNameMap = useMemo(() => {
    const m = new Map<string, string>();
    for (const s of stations) m.set(s.id, s.name);
    return m;
  }, [stations]);

  const handleOpenNew = () => {
    Haptics.selectionAsync().catch(() => {});
    setEditingRule(null);
    setEditorAISeed('');
    setEditorOpen(true);
  };

  const mountedRef = useRef(true);
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const busyRuleIdRef = useRef<string | null>(null);
  const enablingTplRef = useRef<string | null>(null);
  const clearingRunsRef = useRef(false);
  const deletingRunIdsRef = useRef<Set<string>>(new Set());

  const handleOpenEdit = useCallback((rule: AutomationRule) => {
    Haptics.selectionAsync().catch(() => {});
    setEditingRule(rule);
    setEditorAISeed('');
    setEditorOpen(true);
  }, []);

  const handleToggle = useCallback(
    (rule: AutomationRule, nextEnabled: boolean) => {
      if (!online || busyRuleIdRef.current) return;
      busyRuleIdRef.current = rule.id;
      setBusyRuleId(rule.id);
      void onToggleRule(rule.id, nextEnabled)
        .catch(e => {
          if (typeof mountedRef !== 'undefined' && !mountedRef.current) return;
          Alert.alert('切换状态失败', e instanceof Error ? e.message : String(e));
        })
        .finally(() => {
          busyRuleIdRef.current = null;
          if (typeof mountedRef !== 'undefined' && !mountedRef.current) return;
          setBusyRuleId(null);
        });
    },
    [online, onToggleRule],
  );

  const handleRunNow = useCallback(
    (rule: AutomationRule) => {
      if (!online || busyRuleIdRef.current) return;
      busyRuleIdRef.current = rule.id;
      Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Medium).catch(() => {});
      setBusyRuleId(rule.id);
      void onRunRuleNow(rule.id)
        .then(() => {
          if (typeof mountedRef !== 'undefined' && !mountedRef.current) return;
          setRunsRuleFilter(rule.id);
          setSubTab('runs');
        })
        .catch(e => {
          if (typeof mountedRef !== 'undefined' && !mountedRef.current) return;
          Alert.alert('立即运行失败', e instanceof Error ? e.message : String(e));
        })
        .finally(() => {
          busyRuleIdRef.current = null;
          if (typeof mountedRef !== 'undefined' && !mountedRef.current) return;
          setBusyRuleId(null);
        });
    },
    [online, onRunRuleNow],
  );

  const handleConfirmClearRuns = useCallback(
    (targetId: string) => {
      if (!onClearRuns || clearingRunsRef.current) return;
      clearingRunsRef.current = true;
      void onClearRuns(targetId)
        .catch(e => {
          if (typeof mountedRef !== 'undefined' && !mountedRef.current) return;
          Alert.alert('清空失败', e instanceof Error ? e.message : String(e));
        })
        .finally(() => {
          clearingRunsRef.current = false;
        });
    },
    [onClearRuns],
  );

  const handleConfirmDeleteRun = useCallback(
    (runId: string) => {
      if (!onDeleteRun || deletingRunIdsRef.current.has(runId)) return;
      deletingRunIdsRef.current.add(runId);
      void onDeleteRun(runId)
        .catch(e => {
          if (!mountedRef.current) return;
          Alert.alert('删除失败', e instanceof Error ? e.message : String(e));
        })
        .finally(() => {
          deletingRunIdsRef.current.delete(runId);
        });
    },
    [onDeleteRun],
  );

  const handleRequestDeleteRun = useCallback(
    (runId: string) => {
      if (!onDeleteRun || deletingRunIdsRef.current.has(runId)) return;
      Haptics.selectionAsync().catch(() => {});
      Alert.alert('删除执行记录', '确定删除这条自动化执行记录吗？', [
        { text: '取消', style: 'cancel' },
        {
          text: '删除',
          style: 'destructive',
          onPress: () => handleConfirmDeleteRun(runId),
        },
      ]);
    },
    [onDeleteRun, handleConfirmDeleteRun],
  );

  const renderRuleItem = useCallback(
    ({ item: rule }: { item: AutomationRule }) => (
      <AutomationRuleRowItem
        rule={rule}
        theme={theme}
        stationNameMap={stationNameMap}
        spacePeers={spacePeers}
        memberAliases={memberAliases}
        online={online}
        unsupportedByHost={unsupportedByHost}
        isBusy={busyRuleId === rule.id}
        onEdit={handleOpenEdit}
        onToggle={handleToggle}
        onRunNow={handleRunNow}
      />
    ),
    [
      theme,
      stationNameMap,
      spacePeers,
      memberAliases,
      online,
      unsupportedByHost,
      busyRuleId,
      handleOpenEdit,
      handleToggle,
      handleRunNow,
    ],
  );

  const renderRunItem = useCallback(
    ({ item: run }: { item: AutomationRun }) => (
      <AutomationRunRowItem
        run={run}
        theme={theme}
        spacePeers={spacePeers}
        memberAliases={memberAliases}
        online={online}
        onDeleteRun={onDeleteRun ? handleRequestDeleteRun : undefined}
        onJumpToTask={onJumpToTask}
      />
    ),
    [theme, spacePeers, memberAliases, online, onDeleteRun, handleRequestDeleteRun, onJumpToTask],
  );

  const handleEnableTemplate = async (tpl: AutomationTemplate) => {
    if (!online || enablingTplRef.current) return;
    enablingTplRef.current = tpl.id;
    setEnablingTplId(tpl.id);
    try {
      const rule: AutomationRule = {
        ...tpl.rule,
        id: '',
        enabled: true,
      };
      await onSaveRule(rule);
      if (typeof mountedRef !== 'undefined' && !mountedRef.current) return;
      Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
      setTemplatesOpen(false);
    } catch (e) {
      if (typeof mountedRef !== 'undefined' && !mountedRef.current) return;
      Alert.alert('启用模板失败', e instanceof Error ? e.message : String(e));
    } finally {
      enablingTplRef.current = null;
      if (typeof mountedRef === 'undefined' || mountedRef.current) {
        setEnablingTplId(null);
      }
    }
  };

  const handleLoadTemplateToEditor = (tpl: AutomationTemplate) => {
    Haptics.selectionAsync().catch(() => {});
    setTemplatesOpen(false);
    setEditingRule({
      ...tpl.rule,
      id: '',
    });
    setEditorOpen(true);
  };

  return (
    <View style={styles.root}>
      {/* Top Header (aligned with CodeReviewScreen & SettingsScreen) */}
      <View style={styles.header}>
        <View style={{ flexDirection: 'row', alignItems: 'center', gap: 8, flex: 1 }}>
          <Text style={[styles.title, { color: theme.text1 }]}>自动化</Text>
          {rules.length > 0 && (
            <View style={[styles.countPill, { backgroundColor: theme.sub, borderColor: theme.border }]}>
              <Text style={{ color: theme.text2, fontSize: 11.5, fontWeight: '600' }}>
                {enabledCount}/{rules.length} 启用
              </Text>
            </View>
          )}
        </View>

        <View style={styles.acts}>
          <GlassButton
            theme={theme}
            variant="glass"
            size="sm"
            icon="sparkles-outline"
            label="模板"
            disabled={!online || unsupportedByHost}
            onPress={() => setTemplatesOpen(true)}
          />

          <GlassButton
            theme={theme}
            variant="primary"
            size="sm"
            icon="add"
            label="新建"
            disabled={!online || unsupportedByHost}
            onPress={handleOpenNew}
          />
        </View>
      </View>

      {/* Graceful notice when connected desktop host predates mobile automation RPCs */}
      {unsupportedByHost && (
        <View style={{ paddingHorizontal: 16, marginBottom: 10 }}>
          <GlassSurface theme={theme} radius={RADIUS.lg} style={{ borderColor: theme.warnBorder }}>
            <View style={styles.warnBanner}>
              <Ionicons name="information-circle-outline" size={18} color={theme.warn} />
              <Text style={{ flex: 1, color: theme.text2, fontSize: 12.5, lineHeight: 18 }}>
                当前连接的桌面端版本暂未开放移动端自动化接口，更新桌面端后即可同步、编辑并触发自动化规则。
              </Text>
            </View>
          </GlassSurface>
        </View>
      )}

      {/* Segmented Switcher: Rules | Execution Runs (Android Fabric corner-safe) */}
      <View style={styles.segWrap}>
        <View style={[styles.segTrack, { backgroundColor: theme.sub, borderColor: theme.border }]}>
          {(
            [
              ['rules', `规则列表 (${rules.length})`],
              ['runs', `执行记录 (${runs.length})${runningCount > 0 ? ' · 运行中' : ''}`],
            ] as Array<[AutoTab, string]>
          ).map(([k, lbl]) => {
            const active = subTab === k;
            return (
              <Pressable
                key={k}
                onPress={() => {
                  Haptics.selectionAsync().catch(() => {});
                  setSubTab(k);
                  if (k === 'rules') rulesListRef.current?.scrollToOffset({ offset: 0, animated: false });
                  else runsListRef.current?.scrollToOffset({ offset: 0, animated: false });
                }}
                style={[
                  styles.segBtn,
                  {
                    backgroundColor: active ? theme.accentSoft : 'transparent',
                    borderColor: active ? theme.accentBorder : 'transparent',
                  },
                ]}
              >
                <Text
                  style={{
                    color: active ? theme.accent : theme.text3,
                    fontSize: 12.5,
                    fontWeight: active ? '700' : '600',
                  }}
                  numberOfLines={1}
                >
                  {lbl}
                </Text>
              </Pressable>
            );
          })}
        </View>
      </View>

      {/* TAB 1: Rules List */}
      {subTab === 'rules' ? (
        <FlatList
          ref={rulesListRef}
          data={rules}
          keyExtractor={automationRuleKeyExtractor}
          contentContainerStyle={styles.list}
          showsVerticalScrollIndicator={false}
          initialNumToRender={10}
          maxToRenderPerBatch={10}
          windowSize={7}
          updateCellsBatchingPeriod={40}
          refreshControl={
            <RefreshControl
              refreshing={refreshing}
              onRefresh={onRefresh}
              tintColor={theme.accent}
              colors={[theme.accent]}
              progressBackgroundColor={theme.glassBgStrong}
            />
          }
          ListEmptyComponent={
            <GlassSurface theme={theme} radius={RADIUS.lg} style={styles.emptyCard}>
              <View style={styles.emptyInner}>
                {isLoadingRules ? (
                  <>
                    <GlassSpinner theme={theme} size={22} />
                    <Text style={{ color: theme.text2, fontSize: 13.5, fontWeight: '600' }}>
                      正在加载自动化规则…
                    </Text>
                  </>
                ) : !online ? (
                  <>
                    <View style={[styles.emptyIcon, { backgroundColor: theme.sub }]}>
                      <Ionicons name="cloud-offline-outline" size={24} color={theme.text3} />
                    </View>
                    <Text style={{ color: theme.text1, fontSize: 15, fontWeight: '700' }}>
                      当前离线，暂无法加载自动化规则
                    </Text>
                    <Text style={{ color: theme.text3, fontSize: 12.5, textAlign: 'center', lineHeight: 18 }}>
                      连接到桌面端后将自动同步规则，并支持新建或手动运行
                    </Text>
                  </>
                ) : (
                  <>
                    <View style={[styles.emptyIcon, { backgroundColor: theme.sub }]}>
                      <Ionicons name="flash-outline" size={24} color={theme.accent} />
                    </View>
                    <Text style={{ color: theme.text1, fontSize: 15, fontWeight: '700' }}>
                      还没有自动化规则
                    </Text>
                    {!unsupportedByHost && (
                      <View style={styles.emptyBtns}>
                        <GlassButton
                          theme={theme}
                          variant="glass"
                          size="sm"
                          icon="sparkles-outline"
                          label="从预设模板启用"
                          disabled={!online}
                          onPress={() => setTemplatesOpen(true)}
                        />
                        <GlassButton
                          theme={theme}
                          variant="primary"
                          size="sm"
                          icon="add"
                          label="新建规则"
                          disabled={!online}
                          onPress={handleOpenNew}
                        />
                      </View>
                    )}
                  </>
                )}
              </View>
            </GlassSurface>
          }
          renderItem={renderRuleItem}
        />
      ) : (
        /* TAB 2: Execution Runs */
        <View style={styles.flex1}>
          {(() => {
            const clearableRuns = filteredRuns.filter(r => r.status !== 'running');
            if (rules.length === 0 && clearableRuns.length === 0) return null;
            const hasClearBtn = Boolean(online && onClearRuns && clearableRuns.length > 0);
            return (
              <View style={[styles.filterBar, { flexDirection: 'row', alignItems: 'center', gap: 6, paddingRight: 16 }]}>
                <View style={styles.filterScrollWrap}>
                  <ScrollView
                    horizontal
                    showsHorizontalScrollIndicator={false}
                    contentContainerStyle={[
                      styles.filterScroll,
                      hasClearBtn && { paddingRight: 26 },
                    ]}
                    style={{ flex: 1 }}
                  >
                    <Pressable
                      hitSlop={6}
                      onPress={() => {
                        Haptics.selectionAsync().catch(() => {});
                        setRunsRuleFilter('all');
                      }}
                      style={[
                        styles.filterChip,
                        {
                          backgroundColor: runsRuleFilter === 'all' ? theme.accentSoft : theme.sub,
                          borderColor: runsRuleFilter === 'all' ? theme.accent : theme.border,
                        },
                      ]}
                    >
                      <Text
                        style={{
                          color: runsRuleFilter === 'all' ? theme.accent : theme.text2,
                          fontSize: 12,
                          fontWeight: runsRuleFilter === 'all' ? '700' : '500',
                        }}
                      >
                        全部记录 ({runs.length})
                      </Text>
                    </Pressable>
                    {rules.map(r => {
                      const active = runsRuleFilter === r.id;
                      return (
                        <Pressable
                          key={r.id}
                          hitSlop={6}
                          onPress={() => {
                            Haptics.selectionAsync().catch(() => {});
                            setRunsRuleFilter(r.id);
                          }}
                          style={[
                            styles.filterChip,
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
                            numberOfLines={1}
                          >
                            {r.name}
                          </Text>
                        </Pressable>
                      );
                    })}
                  </ScrollView>
                  <LinearGradient
                    pointerEvents="none"
                    colors={[hexWithAlpha0(theme.bg), theme.bg]}
                    start={{ x: 0, y: 0.5 }}
                    end={{ x: 1, y: 0.5 }}
                    style={styles.filterFadeMask}
                  />
                </View>
                {hasClearBtn && (
                  <Pressable
                    hitSlop={6}
                    onPress={() => {
                      if (clearingRunsRef.current) return;
                      Haptics.selectionAsync().catch(() => {});
                      const targetId = runsRuleFilter === 'all' ? '' : runsRuleFilter;
                      const ruleName = targetId ? (rules.find(x => x.id === targetId)?.name || targetId) : '';
                      Alert.alert(
                        '清空执行记录',
                        targetId
                          ? `确定清空「${ruleName}」的 ${clearableRuns.length} 条已结束记录吗？（运行中的记录会保留）`
                          : `确定清空全部 ${clearableRuns.length} 条已结束的执行记录吗？（运行中的记录会保留）`,
                        [
                          { text: '取消', style: 'cancel' },
                          {
                            text: '清空',
                            style: 'destructive',
                            onPress: () => handleConfirmClearRuns(targetId),
                          },
                        ],
                      );
                    }}
                    style={[
                      styles.filterChip,
                      {
                        backgroundColor: theme.errSoft,
                        borderColor: theme.errBorder,
                      },
                    ]}
                  >
                    <Text style={{ color: theme.err, fontSize: 12, fontWeight: '700' }}>清空</Text>
                  </Pressable>
                )}
              </View>
            );
          })()}

          <FlatList
            ref={runsListRef}
            data={filteredRuns}
            keyExtractor={automationRunKeyExtractor}
            contentContainerStyle={styles.list}
            showsVerticalScrollIndicator={false}
            initialNumToRender={10}
            maxToRenderPerBatch={10}
            windowSize={7}
            refreshControl={
              <RefreshControl
                refreshing={refreshing}
                onRefresh={onRefresh}
                tintColor={theme.accent}
                colors={[theme.accent]}
                progressBackgroundColor={theme.glassBgStrong}
              />
            }
            ListEmptyComponent={
              <GlassSurface theme={theme} radius={RADIUS.lg} style={styles.emptyCard}>
                <View style={styles.emptyInner}>
                  {isLoadingRuns ? (
                    <>
                      <GlassSpinner theme={theme} size={22} />
                      <Text style={{ color: theme.text2, fontSize: 13.5, fontWeight: '600' }}>
                        正在加载执行记录…
                      </Text>
                    </>
                  ) : !online && runs.length === 0 ? (
                    <>
                      <View style={[styles.emptyIcon, { backgroundColor: theme.sub }]}>
                        <Ionicons name="cloud-offline-outline" size={24} color={theme.text3} />
                      </View>
                      <Text style={{ color: theme.text2, fontSize: 14, fontWeight: '600' }}>
                        当前离线，暂无本地执行记录
                      </Text>
                      <Text style={{ color: theme.text3, fontSize: 12.5, textAlign: 'center', lineHeight: 18 }}>
                        连接到桌面端后将自动同步执行记录
                      </Text>
                    </>
                  ) : runsRuleFilter !== 'all' ? (
                    <>
                      <View style={[styles.emptyIcon, { backgroundColor: theme.sub }]}>
                        <Ionicons name="receipt-outline" size={24} color={theme.text3} />
                      </View>
                      <Text style={{ color: theme.text2, fontSize: 14, fontWeight: '600' }}>
                        当前规则暂无执行记录
                      </Text>
                      <GlassButton
                        theme={theme}
                        variant="glass"
                        size="sm"
                        label="查看全部记录"
                        onPress={() => {
                          Haptics.selectionAsync().catch(() => {});
                          setRunsRuleFilter('all');
                        }}
                      />
                    </>
                  ) : (
                    <>
                      <View style={[styles.emptyIcon, { backgroundColor: theme.sub }]}>
                        <Ionicons name="receipt-outline" size={24} color={theme.text3} />
                      </View>
                      <Text style={{ color: theme.text2, fontSize: 14, fontWeight: '600' }}>暂无执行记录</Text>
                    </>
                  )}
                </View>
              </GlassSurface>
            }
            renderItem={renderRunItem}
          />
        </View>
      )}

      {/* Preset Templates BottomSheet */}
      <BottomSheet
        visible={templatesOpen}
        title="快捷预设模板"
        theme={theme}
        onClose={() => setTemplatesOpen(false)}
      >
        <ScrollView
          style={{ flexShrink: 1 }}
          contentContainerStyle={{ gap: 10, paddingBottom: 12 }}
          showsVerticalScrollIndicator={false}
        >
          {templates.length === 0 ? (
            <View style={{ paddingVertical: 24, alignItems: 'center', gap: 6 }}>
              <Text style={{ color: theme.text2, fontSize: 13.5, fontWeight: '600' }}>
                暂无可用预设模板
              </Text>
            </View>
          ) : (
            templates.map(tpl => {
              const busy = enablingTplId === tpl.id;
              return (
                <View
                  key={tpl.id}
                  style={[styles.tplCard, { backgroundColor: theme.sub, borderColor: theme.border }]}
                >
                  <View style={styles.tplTop}>
                    <Text style={{ color: theme.text1, fontSize: 14, fontWeight: '700', flex: 1 }}>
                      {tpl.name}
                    </Text>
                    {tpl.category ? (
                      <View style={[styles.badge, { backgroundColor: theme.accentSoft }]}>
                        <Text style={{ color: theme.accent, fontSize: 10.5, fontWeight: '700' }}>
                          {tpl.category}
                        </Text>
                      </View>
                    ) : null}
                  </View>
                  <Text style={{ color: theme.text2, fontSize: 12.5, lineHeight: 18 }}>
                    {tpl.description}
                  </Text>
                  <View style={styles.chipRow}>
                    <View style={[styles.metaChip, { backgroundColor: theme.card }]}>
                      <Ionicons name="time-outline" size={11} color={theme.accent} />
                      <Text style={{ color: theme.text2, fontSize: 11 }}>
                        {formatAutoTriggerSummary(tpl.rule?.trigger)}
                      </Text>
                    </View>
                    {tpl.callbackHint ? (
                      <View style={[styles.metaChip, { backgroundColor: theme.card }]}>
                        <Text style={{ color: theme.text3, fontSize: 11 }} numberOfLines={1}>
                          {tpl.callbackHint}
                        </Text>
                      </View>
                    ) : null}
                  </View>
                  <View style={styles.tplActs}>
                    <GlassButton
                      theme={theme}
                      variant="glass"
                      size="sm"
                      label="载入编辑"
                      disabled={Boolean(enablingTplId)}
                      onPress={() => handleLoadTemplateToEditor(tpl)}
                      style={{ flex: 1 }}
                    />
                    <GlassButton
                      theme={theme}
                      variant="primary"
                      size="sm"
                      icon="flash-outline"
                      label={busy ? '启用中…' : '一键启用'}
                      disabled={!online || Boolean(enablingTplId)}
                      onPress={() => void handleEnableTemplate(tpl)}
                      style={{ flex: 1 }}
                    />
                  </View>
                </View>
              );
            })
          )}
        </ScrollView>
      </BottomSheet>

      {/* Full-Screen Rule Editor Modal */}
      <AutomationEditorModal
        visible={editorOpen}
        theme={theme}
        initialRule={editingRule}
        stations={stations}
        repos={repos}
        spacePeers={spacePeers}
        memberAliases={memberAliases}
        dingTalkSuggestions={dingTalkSuggestions}
        online={online}
        onClose={() => {
          setEditorOpen(false);
          setEditorAISeed('');
        }}
        initialAISeed={editorAISeed}
        onSave={onSaveRule}
        onDelete={onDeleteRule}
        onRunNow={async id => {
          await onRunRuleNow(id);
          setRunsRuleFilter(id);
          setSubTab('runs');
        }}
        onTestCallback={onTestCallback}
        onGenerateDraft={onGenerateDraft}
        onCancelGenerateDraft={onCancelGenerateDraft}
      />
    </View>
  );
});

const styles = StyleSheet.create({
  root: { flex: 1 },
  flex1: { flex: 1 },
  header: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    paddingHorizontal: 16,
    paddingTop: 12,
    paddingBottom: 10,
    gap: 8,
  },
  title: { fontSize: 22, fontWeight: '700', letterSpacing: -0.4 },
  countPill: {
    paddingHorizontal: 8,
    paddingVertical: 3,
    borderRadius: RADIUS.pill,
  },
  acts: { flexDirection: 'row', alignItems: 'center', gap: 8 },
  warnBanner: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 9,
    paddingHorizontal: 13,
    paddingVertical: 11,
  },
  segWrap: { paddingHorizontal: 16, paddingBottom: 10 },
  segTrack: {
    flexDirection: 'row',
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
    padding: 3,
    gap: 3,
  },
  segBtn: {
    flex: 1,
    alignItems: 'center',
    justifyContent: 'center',
    paddingVertical: 7.5,
    paddingHorizontal: 8,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  filterBar: { paddingBottom: 8 },
  filterScrollWrap: {
    flex: 1,
    position: 'relative',
    justifyContent: 'center',
  },
  filterScroll: { paddingLeft: 16, paddingRight: 16, gap: 6 },
  filterFadeMask: {
    position: 'absolute',
    top: 0,
    bottom: 0,
    right: 0,
    width: 28,
  },
  filterChip: {
    paddingHorizontal: 11,
    paddingVertical: 6,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
    maxWidth: 180,
  },
  list: { paddingHorizontal: 16, paddingBottom: 136, gap: 11 },
  cardInner: { padding: 14, gap: 9 },
  cardTop: { flexDirection: 'row', alignItems: 'center', gap: 8 },
  statusDot: { width: 8, height: 8, borderRadius: 4 },
  cardTitle: { flex: 1, fontSize: 15, fontWeight: '700', letterSpacing: -0.15 },
  chipRow: { flexDirection: 'row', alignItems: 'center', flexWrap: 'wrap', gap: 6 },
  metaChip: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 8,
    paddingVertical: 3.5,
    borderRadius: RADIUS.pill,
    maxWidth: '100%',
  },
  badge: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 8.5,
    paddingVertical: 3.5,
    borderRadius: RADIUS.pill,
  },
  excerpt: { fontSize: 12.5, lineHeight: 18 },
  cardFoot: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 8,
    paddingTop: 9,
    borderTopWidth: StyleSheet.hairlineWidth,
  },
  runPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    paddingHorizontal: 10,
    paddingVertical: 5.5,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  runSummaryBox: {
    paddingTop: 8,
    borderTopWidth: StyleSheet.hairlineWidth,
  },
  errBox: {
    paddingHorizontal: 10,
    paddingVertical: 7,
    borderRadius: RADIUS.sm,
    borderWidth: StyleSheet.hairlineWidth,
  },
  emptyCard: { marginTop: 18 },
  emptyInner: { padding: 26, alignItems: 'center', gap: 10 },
  emptyIcon: {
    width: 52,
    height: 52,
    borderRadius: 26,
    alignItems: 'center',
    justifyContent: 'center',
  },
  emptyBtns: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 10,
    marginTop: 6,
  },
  tplCard: {
    padding: 13,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    gap: 8,
  },
  tplTop: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
  },
  tplActs: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    marginTop: 2,
  },
});
