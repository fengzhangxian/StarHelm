import React, { useEffect, useMemo, useRef, useState } from 'react';
import {
  Pressable,
  ScrollView,
  StyleSheet,
  Text,
  TextInput,
  View,
} from 'react-native';
import * as Haptics from 'expo-haptics';
import { Ionicons } from '@expo/vector-icons';
import { BottomSheet } from './BottomSheet';
import { GlassButton, GlassSwitch } from './LiquidGlass';
import { RADIUS, type ThemePalette } from '../theme';
import { recommendDispatchHost } from '../transport/spaceRouter';
import {
  formatPeerLoadLabel,
  pickValidStationIdForPeer,
  resolveEffectiveStationsForPeer,
  resolvePeerHostName,
  resolvePeerRepoEntries,
} from '../utils/dispatchHelpers';
import type { MobileBootstrapData, MobileSpacePeer, MobileTaskSummary } from '../types';

export interface DispatchPayload {
  taskIds: string[];
  syncKeys?: string[];
  stationId: string;
  strategy: 'single' | 'split';
  targetHostId?: string;
  subAgent?: string;
  model?: string;
  effort?: string;
  repoPath?: string;
  repoCanonicalId?: string;
  isCodeTask?: boolean;
  useWorktree?: boolean;
  extraNotes?: string;
}

interface DispatchSheetProps {
  visible: boolean;
  theme: ThemePalette;
  tasks: MobileTaskSummary[];
  initialStationId?: string;
  bootstrap: MobileBootstrapData | null;
  submitting: boolean;
  onClose: () => void;
  onSubmit: (payload: DispatchPayload) => void | Promise<unknown>;
}

const EFFORTS = [
  { id: '', label: '默认' },
  { id: 'low', label: '低' },
  { id: 'medium', label: '中' },
  { id: 'high', label: '高' },
];

export interface DispatchPeerFallbackResult {
  changed: boolean;
  nextHostId: string;
  nextPeer: MobileSpacePeer | null;
}

export function resolveDispatchPeerFallback(
  spacePeers: ReadonlyArray<MobileSpacePeer>,
  currentTargetHostId: string,
  activeHostId?: string,
): DispatchPeerFallbackResult {
  const peers = Array.isArray(spacePeers) ? [...spacePeers] : [];
  if (peers.length === 0) {
    return currentTargetHostId
      ? { changed: true, nextHostId: '', nextPeer: null }
      : { changed: false, nextHostId: '', nextPeer: null };
  }
  if (currentTargetHostId) {
    const existingOnline = peers.find(p => p.hostId === currentTargetHostId && p.online);
    if (existingOnline) {
      return { changed: false, nextHostId: existingOnline.hostId, nextPeer: existingOnline };
    }
  }
  const recommended = recommendDispatchHost(peers);
  const activeOnline = activeHostId
    ? peers.find(p => p.hostId === activeHostId && p.online)
    : undefined;
  const fallbackPeer = recommended || activeOnline || null;
  const nextHostId = fallbackPeer?.hostId || '';
  return {
    changed: nextHostId !== currentTargetHostId,
    nextHostId,
    nextPeer: fallbackPeer,
  };
}

export function DispatchSheet({
  visible,
  theme,
  tasks,
  initialStationId,
  bootstrap,
  submitting,
  onClose,
  onSubmit,
}: DispatchSheetProps) {
  const stations = bootstrap?.stations || [];
  const repos = bootstrap?.repos || [];
  const spacePeers = useMemo(
    () => bootstrap?.syncSpace?.peers || [],
    [bootstrap?.syncSpace?.peers],
  );
  const memberAliases = bootstrap?.syncSpace?.memberAliases || bootstrap?.memberAliases || null;
  const primaryTask = tasks[0] || null;
  const isBatch = tasks.length > 1;
  const taskKey = tasks.map(t => t.id).join(',');

  const [targetHostId, setTargetHostId] = useState('');
  const [stationId, setStationId] = useState('');
  const [strategy, setStrategy] = useState<'single' | 'split'>('single');
  const [subAgent, setSubAgent] = useState('');
  const [model, setModel] = useState('');
  const [effort, setEffort] = useState('');
  const [repoPath, setRepoPath] = useState('');
  const [repoCanonicalId, setRepoCanonicalId] = useState('');
  const [useWorktree, setUseWorktree] = useState(true);
  const [extraNotes, setExtraNotes] = useState('');
  const [showAdvanced, setShowAdvanced] = useState(false);
  const [showUnavailableStations, setShowUnavailableStations] = useState(false);

  const initKeyRef = useRef('');
  const targetHostIdRef = useRef(targetHostId);
  targetHostIdRef.current = targetHostId;
  const stationIdRef = useRef(stationId);
  stationIdRef.current = stationId;
  const repoCanonicalIdRef = useRef(repoCanonicalId);
  repoCanonicalIdRef.current = repoCanonicalId;
  const stationsRef = useRef(stations);
  stationsRef.current = stations;
  const bootstrapHostIdRef = useRef(bootstrap?.hostId);
  bootstrapHostIdRef.current = bootstrap?.hostId;
  const submittingRef = useRef(false);
  const prevSubmittingRef = useRef(submitting);
  if (!visible || (prevSubmittingRef.current && !submitting)) {
    submittingRef.current = false;
  }
  prevSubmittingRef.current = submitting;

  const applyPeerSelection = (peer: MobileSpacePeer | null, currentStationId: string) => {
    const nextStations = resolveEffectiveStationsForPeer(stationsRef.current, peer);
    const nextStId = pickValidStationIdForPeer(currentStationId, nextStations);
    if (nextStId !== currentStationId) {
      const stObj = nextStations.find(s => s.id === nextStId) || nextStations[0];
      const resolvedStId = stObj?.id || '';
      stationIdRef.current = resolvedStId;
      setStationId(resolvedStId);
      const defSub = stObj?.subAgents?.find(a => a.default);
      setSubAgent(defSub?.id || '');
      setModel(defSub?.defaultModel || stObj?.defaultModel || '');
    }
    const nextPeerRepos = resolvePeerRepoEntries(peer);
    const curRepoCanonicalId = repoCanonicalIdRef.current;
    if (curRepoCanonicalId && !nextPeerRepos.some(r => r.canonicalId === curRepoCanonicalId)) {
      repoCanonicalIdRef.current = '';
      setRepoCanonicalId('');
    }
  };

  useEffect(() => {
    if (!visible) {
      initKeyRef.current = '';
      submittingRef.current = false;
      setShowUnavailableStations(false);
      return;
    }
    if (tasks.length === 0) return;
    const nextInitKey = `${visible ? taskKey : ''}|${initialStationId || ''}|${bootstrap?.hostId || ''}`;
    if (initKeyRef.current === nextInitKey) return;
    initKeyRef.current = nextInitKey;

    let initHostId = '';
    if (spacePeers.length > 0) {
      const recommended = recommendDispatchHost(spacePeers);
      const taskTargetOnline = primaryTask?.targetHostId
        ? spacePeers.find(p => p.hostId === primaryTask.targetHostId && p.online)
        : undefined;
      const activeOnline = bootstrap?.hostId
        ? spacePeers.find(p => p.hostId === bootstrap.hostId && p.online)
        : undefined;
      initHostId =
        taskTargetOnline?.hostId ||
        recommended?.hostId ||
        activeOnline?.hostId ||
        '';
    }
    targetHostIdRef.current = initHostId;
    setTargetHostId(initHostId);
    const initPeer = initHostId ? spacePeers.find(p => p.hostId === initHostId) || null : null;
    const initStations = resolveEffectiveStationsForPeer(stations, initPeer);
    const preferredSt = initialStationId || primaryTask?.stationId || initStations[0]?.id || '';
    const validStId = pickValidStationIdForPeer(preferredSt, initStations);
    const stObj = initStations.find(s => s.id === validStId) || initStations[0];
    const resolvedStId = stObj?.id || '';
    stationIdRef.current = resolvedStId;
    setStationId(resolvedStId);
    setStrategy('single');
    const defSub = stObj?.subAgents?.find(a => a.default);
    setSubAgent(defSub?.id || '');
    setModel(defSub?.defaultModel || primaryTask?.model || stObj?.defaultModel || '');
    setEffort('');
    const initRepoPath = primaryTask?.repoPath || bootstrap?.defaultWorkspace || repos[0]?.path || '';
    setRepoPath(initRepoPath);
    repoCanonicalIdRef.current = '';
    setRepoCanonicalId('');
    const initRepoEntry = repos.find(r => r.path === initRepoPath);
    const initIsGit = Boolean(initRepoPath && initRepoEntry?.isGit);
    const isDesktopManagedSt = resolvedStId === 'orca' || resolvedStId === 't3code';
    setUseWorktree(initIsGit && !isDesktopManagedSt);
    setExtraNotes('');
    setShowAdvanced(false);
    setShowUnavailableStations(false);
  }, [visible, taskKey, initialStationId, bootstrap?.hostId]);

  useEffect(() => {
    if (!visible) return;
    const fallback = resolveDispatchPeerFallback(
      spacePeers,
      targetHostIdRef.current,
      bootstrapHostIdRef.current,
    );
    if (!fallback.changed) return;
    targetHostIdRef.current = fallback.nextHostId;
    setTargetHostId(fallback.nextHostId);
    applyPeerSelection(fallback.nextPeer, stationIdRef.current);
  }, [visible, spacePeers]);

  const hasOnlineSpacePeer = spacePeers.some(p => p.online);
  const selectedPeer = useMemo(
    () => (targetHostId ? spacePeers.find(p => p.hostId === targetHostId) || null : null),
    [spacePeers, targetHostId],
  );
  const isCrossHost = Boolean(
    targetHostId && bootstrap?.hostId && targetHostId !== bootstrap.hostId,
  );
  const effectiveStations = useMemo(
    () => resolveEffectiveStationsForPeer(stations, selectedPeer),
    [stations, selectedPeer],
  );
  const { readyStations, unavailableStations } = useMemo(() => {
    const ready: typeof effectiveStations = [];
    const unavailable: typeof effectiveStations = [];
    for (const st of effectiveStations) {
      if (st.peerReady) ready.push(st);
      else unavailable.push(st);
    }
    return { readyStations: ready, unavailableStations: unavailable };
  }, [effectiveStations]);
  const hasAnyPeerReadyStation = readyStations.length > 0;
  const peerRepos = useMemo(
    () => resolvePeerRepoEntries(selectedPeer),
    [selectedPeer],
  );
  const selectedPeerRepo = useMemo(
    () => peerRepos.find(r => r.canonicalId === repoCanonicalId) || null,
    [peerRepos, repoCanonicalId],
  );
  const selectedLocalRepo = useMemo(
    () => repos.find(r => r.path === repoPath) || null,
    [repos, repoPath],
  );
  const isGitWorkspace = isCrossHost
    ? Boolean(selectedPeerRepo)
    : Boolean(repoPath && selectedLocalRepo?.isGit);
  const curStation = effectiveStations.find(s => s.id === stationId);
  const subAgents = curStation?.subAgents || [];
  const curSub = subAgents.find(a => a.id === subAgent) || subAgents.find(a => a.default);
  const models = curSub?.availableModels?.length
    ? curSub.availableModels
    : curStation?.availableModels || [];

  const handleDispatch = () => {
    if (tasks.length === 0 || !stationId || submittingRef.current || submitting) return;
    if (spacePeers.length > 0 && !targetHostId) return;
    submittingRef.current = true;
    Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Medium).catch(() => {});
    try {
      const effectiveUseWorktree = isGitWorkspace ? useWorktree : false;
      const res = onSubmit({
        taskIds: tasks.map(t => t.id),
        syncKeys: tasks.map(t => t.syncKey || ''),
        stationId,
        strategy: isBatch ? strategy : 'single',
        targetHostId: targetHostId || undefined,
        subAgent: subAgent || undefined,
        model: model || undefined,
        effort: effort || undefined,
        repoPath: isCrossHost ? '' : repoPath || undefined,
        repoCanonicalId: isCrossHost && repoCanonicalId ? repoCanonicalId : undefined,
        isCodeTask: isCrossHost && !selectedPeerRepo ? undefined : isGitWorkspace,
        useWorktree: effectiveUseWorktree,
        extraNotes: extraNotes.trim() || undefined,
      }) as unknown;
      if (res && typeof (res as PromiseLike<unknown>).then === 'function') {
        void Promise.resolve(res).then(
          () => {
            submittingRef.current = false;
          },
          () => {
            submittingRef.current = false;
          },
        );
      }
    } catch {
      submittingRef.current = false;
    }
  };

  return (
    <BottomSheet
      visible={visible}
      title={isBatch ? `批量派发 ${tasks.length} 个任务` : '派发任务'}
      theme={theme}
      onClose={onClose}
    >
      <ScrollView
        style={styles.scrollBody}
        contentContainerStyle={styles.scrollContent}
        showsVerticalScrollIndicator={false}
        keyboardShouldPersistTaps="handled"
      >
        {isBatch ? (
          <View style={[styles.batchBox, { backgroundColor: theme.sub, borderColor: theme.border }]}>
            {tasks.slice(0, 6).map((t, i) => (
              <View key={t.id} style={styles.batchRow}>
                <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '700', width: 18 }}>
                  {i + 1}.
                </Text>
                <Text style={{ color: theme.text1, fontSize: 13, flex: 1 }} numberOfLines={1}>
                  {t.title}
                </Text>
              </View>
            ))}
            {tasks.length > 6 && (
              <Text style={{ color: theme.text3, fontSize: 11.5, paddingLeft: 18 }}>
                另有 {tasks.length - 6} 个任务…
              </Text>
            )}
          </View>
        ) : primaryTask ? (
          <Text style={[styles.taskTitle, { color: theme.text1 }]} numberOfLines={2}>
            {primaryTask.title}
          </Text>
        ) : null}

        {isBatch && (
          <>
            <Text style={[styles.lbl, { color: theme.text3 }]}>执行方式</Text>
            <View style={[styles.segRow, { backgroundColor: theme.sub, borderColor: theme.border }]}>
              <Pressable
                style={[styles.segBtn, strategy === 'single' && { backgroundColor: theme.accentSoft }]}
                onPress={() => setStrategy('single')}
              >
                <Ionicons
                  name="layers-outline"
                  size={14}
                  color={strategy === 'single' ? theme.accent : theme.text3}
                />
                <Text
                  style={{
                    color: strategy === 'single' ? theme.accent : theme.text2,
                    fontSize: 12.5,
                    fontWeight: '700',
                  }}
                >
                  合并同会话
                </Text>
              </Pressable>
              <Pressable
                style={[styles.segBtn, strategy === 'split' && { backgroundColor: theme.accentSoft }]}
                onPress={() => setStrategy('split')}
              >
                <Ionicons
                  name="git-branch-outline"
                  size={14}
                  color={strategy === 'split' ? theme.accent : theme.text3}
                />
                <Text
                  style={{
                    color: strategy === 'split' ? theme.accent : theme.text2,
                    fontSize: 12.5,
                    fontWeight: '700',
                  }}
                >
                  逐条独立执行
                </Text>
              </Pressable>
            </View>
          </>
        )}

        {spacePeers.length > 0 && (
          <>
            <Text style={[styles.lbl, { color: theme.text3 }]}>执行电脑</Text>
            <View style={styles.chipWrap}>
              {spacePeers.map(peer => {
                const active = peer.online && peer.hostId === targetHostId;
                const statusText = formatPeerLoadLabel(peer);
                return (
                  <Pressable
                    key={peer.hostId}
                    disabled={!peer.online}
                    style={[
                      styles.chip,
                      styles.hostChip,
                      {
                        backgroundColor: active ? theme.accentSoft : theme.sub,
                        borderColor: active ? theme.accent : theme.border,
                        opacity: peer.online ? 1 : 0.45,
                      },
                    ]}
                    onPress={() => {
                      if (!peer.online) return;
                      Haptics.selectionAsync().catch(() => {});
                      targetHostIdRef.current = peer.hostId;
                      setTargetHostId(peer.hostId);
                      applyPeerSelection(peer, stationIdRef.current);
                    }}
                  >
                    <View
                      style={[
                        styles.hostDot,
                        { backgroundColor: peer.online ? theme.ok : theme.text3 },
                      ]}
                    />
                    <Text
                      style={[
                        styles.hostPeerName,
                        { color: active ? theme.accent : peer.online ? theme.text1 : theme.text3 },
                      ]}
                      numberOfLines={1}
                    >
                      {resolvePeerHostName(peer.hostId, spacePeers, peer.hostName, memberAliases)}
                    </Text>
                    <Text
                      style={{
                        color: active ? theme.accent : theme.text3,
                        fontSize: 11,
                        fontWeight: peer.online ? '400' : '600',
                      }}
                    >
                      {statusText}
                    </Text>
                  </Pressable>
                );
              })}
            </View>
            {isCrossHost && selectedPeerRepo && (
              <View style={[styles.crossHostHint, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                <Ionicons name="git-network-outline" size={13} color={theme.accent} />
                <Text style={{ color: theme.text2, fontSize: 11.5, flex: 1 }}>
                  {`目标项目：${selectedPeerRepo.name}`}
                </Text>
              </View>
            )}
            {!hasOnlineSpacePeer && (
              <Text style={{ color: theme.warn, fontSize: 12, marginBottom: 8 }}>
                当前空间暂无在线电脑，请先上线任意桌面端
              </Text>
            )}
          </>
        )}

        <Text style={[styles.lbl, { color: theme.text3 }]}>执行工位</Text>
        <View style={styles.chipWrap}>
          {(readyStations.length > 0 ? readyStations : unavailableStations).map(st => {
            const active = st.id === stationId;
            const disabledSt = !st.peerReady && hasAnyPeerReadyStation;
            return (
              <Pressable
                key={st.id}
                disabled={disabledSt}
                style={[
                  styles.chip,
                  styles.stationChip,
                  {
                    backgroundColor: active ? theme.accentSoft : theme.sub,
                    borderColor: active ? theme.accent : theme.border,
                  },
                ]}
                onPress={() => {
                  if (disabledSt) return;
                  Haptics.selectionAsync().catch(() => {});
                  stationIdRef.current = st.id;
                  setStationId(st.id);
                  const defSub = st.subAgents?.find(a => a.default);
                  setSubAgent(defSub?.id || '');
                  setModel(defSub?.defaultModel || st.defaultModel || '');
                }}
              >
                <Text
                  style={{
                    color: active ? theme.accent : st.peerReady ? theme.text1 : theme.text3,
                    fontSize: 13,
                    fontWeight: '600',
                  }}
                >
                  {st.name}
                </Text>
                {!st.peerReady && (
                  <Text style={{ color: theme.text3, fontSize: 11, fontWeight: '500' }}>未就绪</Text>
                )}
              </Pressable>
            );
          })}
          {effectiveStations.length === 0 && (
            <Text style={{ color: theme.warn, fontSize: 13 }}>桌面端暂无就绪工位</Text>
          )}
        </View>
        {readyStations.length > 0 && unavailableStations.length > 0 && (
          <View style={styles.unavailWrap}>
            <Pressable
              style={styles.unavailToggle}
              onPress={() => setShowUnavailableStations(v => !v)}
              hitSlop={6}
            >
              <Text style={{ color: theme.text3, fontSize: 12, fontWeight: '500' }}>
                {showUnavailableStations
                  ? `收起不可用工位 (${unavailableStations.length})`
                  : `展开不可用工位 (${unavailableStations.length})`}
              </Text>
              <Ionicons
                name={showUnavailableStations ? 'chevron-up' : 'chevron-down'}
                size={13}
                color={theme.text3}
              />
            </Pressable>
            {showUnavailableStations && (
              <View style={styles.unavailChipWrap}>
                {unavailableStations.map(st => (
                  <View
                    key={st.id}
                    style={[
                      styles.chip,
                      styles.stationChip,
                      {
                        backgroundColor: theme.sub,
                        borderColor: theme.border,
                      },
                    ]}
                  >
                    <Text style={{ color: theme.text3, fontSize: 12.5, fontWeight: '600' }}>
                      {st.name}
                    </Text>
                    <Text style={{ color: theme.text3, fontSize: 11, fontWeight: '500' }}>未就绪</Text>
                  </View>
                ))}
              </View>
            )}
          </View>
        )}

        <TextInput
          style={[
            styles.input,
            { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 },
          ]}
          value={extraNotes}
          onChangeText={setExtraNotes}
          placeholder="补充一句指令（可选，如：先跑单测确认范围）"
          placeholderTextColor={theme.text3}
          multiline
        />

        <Pressable style={styles.advToggle} onPress={() => setShowAdvanced(v => !v)} hitSlop={6}>
          <Text
            style={{ color: theme.accent, fontSize: 12.5, fontWeight: '600', flexShrink: 1 }}
            numberOfLines={1}
          >
            {showAdvanced ? '收起更多选项' : '切换子体 / 模型 / 项目 / Worktree'}
          </Text>
          {!showAdvanced && (
            <View
              style={[
                styles.advBadge,
                { backgroundColor: useWorktree ? theme.accentSoft : theme.sub },
              ]}
            >
              <Text
                style={{
                  color: useWorktree ? theme.accent : theme.text3,
                  fontSize: 10.5,
                  fontWeight: '600',
                }}
                numberOfLines={1}
              >
                Worktree {useWorktree ? '开' : '关'}
              </Text>
            </View>
          )}
          <Ionicons
            name={showAdvanced ? 'chevron-up' : 'chevron-down'}
            size={14}
            color={theme.accent}
            style={{ flexShrink: 0 }}
          />
        </Pressable>

        {showAdvanced && (
          <View style={styles.advBox}>
            {subAgents.length > 0 && (
              <>
                <Text style={[styles.lbl, { color: theme.text3 }]}>宿主子体</Text>
                <View style={styles.chipWrap}>
                  {subAgents.map(sa => {
                    const active = sa.id === subAgent;
                    return (
                      <Pressable
                        key={sa.id}
                        style={[
                          styles.chip,
                          {
                            backgroundColor: active ? theme.accentSoft : theme.sub,
                            borderColor: active ? theme.accent : theme.border,
                          },
                        ]}
                        onPress={() => {
                          setSubAgent(sa.id);
                          if (sa.defaultModel) setModel(sa.defaultModel);
                        }}
                      >
                        <Text style={{ color: active ? theme.accent : theme.text2, fontSize: 12 }}>
                          {sa.name}
                        </Text>
                      </Pressable>
                    );
                  })}
                </View>
              </>
            )}

            {models.length > 0 && (
              <>
                <Text style={[styles.lbl, { color: theme.text3 }]}>模型</Text>
                <View style={styles.chipWrap}>
                  <Pressable
                    style={[
                      styles.chip,
                      {
                        backgroundColor: !model ? theme.accentSoft : theme.sub,
                        borderColor: !model ? theme.accent : theme.border,
                      },
                    ]}
                    onPress={() => setModel('')}
                  >
                    <Text style={{ color: !model ? theme.accent : theme.text2, fontSize: 12 }}>默认</Text>
                  </Pressable>
                  {models.slice(0, 8).map(m => {
                    const active = m === model;
                    return (
                      <Pressable
                        key={m}
                        style={[
                          styles.chip,
                          {
                            backgroundColor: active ? theme.accentSoft : theme.sub,
                            borderColor: active ? theme.accent : theme.border,
                          },
                        ]}
                        onPress={() => setModel(m)}
                      >
                        <Text style={{ color: active ? theme.accent : theme.text2, fontSize: 12 }}>{m}</Text>
                      </Pressable>
                    );
                  })}
                </View>
              </>
            )}

            <Text style={[styles.lbl, { color: theme.text3 }]}>思考深度</Text>
            <View style={styles.chipWrap}>
              {EFFORTS.map(ef => {
                const active = ef.id === effort;
                return (
                  <Pressable
                    key={ef.id || 'def'}
                    style={[
                      styles.chip,
                      {
                        backgroundColor: active ? theme.accentSoft : theme.sub,
                        borderColor: active ? theme.accent : theme.border,
                      },
                    ]}
                    onPress={() => setEffort(ef.id)}
                  >
                    <Text style={{ color: active ? theme.accent : theme.text2, fontSize: 12 }}>{ef.label}</Text>
                  </Pressable>
                );
              })}
            </View>

            {((!isCrossHost && repos.length > 0) || (isCrossHost && peerRepos.length > 0)) && (
              <>
                <Text style={[styles.lbl, { color: theme.text3 }]}>
                  {isCrossHost ? '目标主机项目' : '目标项目'}
                </Text>
                {isCrossHost ? (
                  <View style={styles.chipWrap}>
                    <Pressable
                      style={[
                        styles.chip,
                        {
                          backgroundColor: !repoCanonicalId ? theme.accentSoft : theme.sub,
                          borderColor: !repoCanonicalId ? theme.accent : theme.border,
                        },
                      ]}
                      onPress={() => {
                        Haptics.selectionAsync().catch(() => {});
                        repoCanonicalIdRef.current = '';
                        setRepoCanonicalId('');
                      }}
                    >
                      <Text style={{ color: !repoCanonicalId ? theme.accent : theme.text2, fontSize: 12 }}>
                        自动匹配 / 非代码任务
                      </Text>
                    </Pressable>
                    {peerRepos.slice(0, 12).map(r => {
                      const active = r.canonicalId === repoCanonicalId;
                      return (
                        <Pressable
                          key={r.canonicalId}
                          style={[
                            styles.chip,
                            {
                              backgroundColor: active ? theme.accentSoft : theme.sub,
                              borderColor: active ? theme.accent : theme.border,
                            },
                          ]}
                          onPress={() => {
                            Haptics.selectionAsync().catch(() => {});
                            repoCanonicalIdRef.current = r.canonicalId;
                            setRepoCanonicalId(r.canonicalId);
                          }}
                        >
                          <Text style={{ color: active ? theme.accent : theme.text2, fontSize: 12 }}>
                            {r.name}
                          </Text>
                        </Pressable>
                      );
                    })}
                  </View>
                ) : (
                  <View style={styles.chipWrap}>
                    {repos.slice(0, 10).map(r => {
                      const active = r.path === repoPath;
                      return (
                        <Pressable
                          key={r.path}
                          style={[
                            styles.chip,
                            {
                              backgroundColor: active ? theme.accentSoft : theme.sub,
                              borderColor: active ? theme.accent : theme.border,
                            },
                          ]}
                          onPress={() => {
                            setRepoPath(r.path);
                            if (!r.isGit) {
                              setUseWorktree(false);
                            }
                          }}
                        >
                          <Text style={{ color: active ? theme.accent : theme.text2, fontSize: 12 }}>
                            {r.name}{r.isGit === false ? ' · 目录' : ''}
                          </Text>
                        </Pressable>
                      );
                    })}
                  </View>
                )}
              </>
            )}

            <View style={styles.swRow}>
              <View style={{ flex: 1, paddingRight: 10 }}>
                <Text style={{ color: isGitWorkspace ? theme.text1 : theme.text3, fontSize: 13 }}>
                  启用独立 Worktree 隔离
                </Text>
                {!isGitWorkspace && (
                  <Text style={{ color: theme.text3, fontSize: 11, marginTop: 2 }}>
                    {isCrossHost && !selectedPeerRepo
                      ? '未指定远端 Git 仓库，将按目标电脑默认目录直接执行'
                      : '当前所选为非 Git 目录，将直接在该目录执行'}
                  </Text>
                )}
              </View>
              <GlassSwitch
                theme={theme}
                value={isGitWorkspace ? useWorktree : false}
                disabled={!isGitWorkspace}
                onValueChange={v => {
                  if (isGitWorkspace) setUseWorktree(v);
                }}
              />
            </View>
          </View>
        )}
      </ScrollView>

      <View style={[styles.footer, { borderTopColor: theme.border }]}>
        <GlassButton
          theme={theme}
          variant="primary"
          size="md"
          icon="paper-plane-outline"
          label={
            submitting
              ? '派发中…'
              : isBatch
                ? `派发 ${tasks.length} 个任务到 ${curStation?.name || '工位'}`
                : `派发到 ${curStation?.name || '工位'}`
          }
          disabled={!stationId || submitting || (spacePeers.length > 0 && !targetHostId)}
          onPress={handleDispatch}
        />
      </View>
    </BottomSheet>
  );
}

const styles = StyleSheet.create({
  scrollBody: { flexShrink: 1 },
  scrollContent: { paddingBottom: 8 },
  footer: {
    paddingTop: 10,
    paddingBottom: 4,
    borderTopWidth: StyleSheet.hairlineWidth,
  },
  taskTitle: { fontSize: 14, fontWeight: '600', marginBottom: 10, lineHeight: 20 },
  batchBox: {
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    padding: 10,
    gap: 5,
    marginBottom: 10,
  },
  batchRow: { flexDirection: 'row', alignItems: 'center' },
  segRow: {
    flexDirection: 'row',
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
    padding: 3,
    gap: 4,
    marginBottom: 8,
  },
  segBtn: {
    flex: 1,
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 5,
    paddingVertical: 7,
    borderRadius: RADIUS.pill,
  },
  lbl: { fontSize: 12, fontWeight: '600', marginBottom: 6, marginTop: 6 },
  chipWrap: { flexDirection: 'row', flexWrap: 'wrap', gap: 7, marginBottom: 10 },
  unavailWrap: { marginTop: -4, marginBottom: 10 },
  unavailToggle: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingVertical: 4,
    alignSelf: 'flex-start',
  },
  unavailChipWrap: {
    flexDirection: 'row',
    flexWrap: 'wrap',
    gap: 7,
    marginTop: 6,
  },
  chip: { paddingHorizontal: 11, paddingVertical: 7.5, borderRadius: RADIUS.pill, borderWidth: StyleSheet.hairlineWidth },
  stationChip: { flexDirection: 'row', alignItems: 'center', gap: 5 },
  hostChip: { flexDirection: 'row', alignItems: 'center', gap: 5, maxWidth: '100%' },
  hostDot: { width: 6, height: 6, borderRadius: 3 },
  hostPeerName: { fontSize: 12.5, fontWeight: '600', maxWidth: 140 },
  crossHostHint: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 10,
    paddingVertical: 7,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    marginBottom: 10,
  },
  input: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.md,
    paddingHorizontal: 12,
    paddingVertical: 10,
    minHeight: 54,
    fontSize: 13.5,
    marginTop: 4,
    textAlignVertical: 'top',
  },
  advToggle: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingVertical: 10,
    alignSelf: 'flex-start',
    maxWidth: '100%',
  },
  advBadge: {
    paddingHorizontal: 7,
    paddingVertical: 2,
    borderRadius: RADIUS.pill,
    flexShrink: 0,
  },
  advBox: { paddingBottom: 8 },
  swRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    marginTop: 8,
    marginBottom: 6,
  },
});
