import React, { useEffect, useMemo, useRef, useState } from 'react';
import {
  ActivityIndicator,
  Alert,
  KeyboardAvoidingView,
  Modal,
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
import { GlassButton, GlassSpinner, GlassSurface, GlassSwitch, LiquidBackdrop } from './LiquidGlass';
import { BottomSheet } from './BottomSheet';
import { MarkdownView } from './MarkdownView';
import { pickCompressedScreenshot } from '../utils/media';
import {
  SPLIT_ROLE_OPTIONS,
  buildDefaultYunxiaoSubtaskDesc,
  collectSplitRepoCandidates,
  computeSplitFooterStats,
  formatSplitDepOptionLabel,
  getEffectiveYunxiaoSubtaskDesc,
  getSplitModelsForStation,
  getSplitSubAgentsForStation,
  isSplitHostStation,
  normalizeApplySplitItems,
  normalizeProposalItems,
  splitRoleMeta,
  splitStationSupportsEffort,
} from '../utils/splitHelpers';
import { RADIUS, type ThemePalette } from '../theme';
import type {
  ApplyTaskSplitResult,
  MobileStationOption,
  MobileTaskDetail,
  RepoEntry,
  SplitRefFile,
  SubtaskSplitItem,
  SubtaskSplitProposal,
  TaskMemberOption,
} from '../types';

interface SplitRoundSnapshot {
  round: number;
  prompt: string;
  proposal: SubtaskSplitProposal;
  items: SubtaskSplitItem[];
}

interface TaskSplitDraft {
  mode: 'requirement' | 'steps';
  proposal: SubtaskSplitProposal | null;
  items: SubtaskSplitItem[];
  extraPrompt: string;
  lockedRoles: string[];
  inspectCode: boolean;
  codeInspectMode: '' | 'auto' | 'repos';
  repoPaths: string[];
  station: string;
  subAgent: string;
  model: string;
  effort: string;
  history: SplitRoundSnapshot[];
  files: SplitRefFile[];
  removedFilePaths: string[];
  projectRuleKey: string;
  projectRulesDraft: string;
}

// Per-task in-memory draft cache (mirrors desktop S.splitDrafts)
const SPLIT_DRAFTS = new Map<string, TaskSplitDraft>();

export interface TaskSplitModalProps {
  visible: boolean;
  theme: ThemePalette;
  task: MobileTaskDetail | null;
  stations: MobileStationOption[];
  repos: RepoEntry[];
  callRpc: <T = unknown>(
    action: string,
    payload?: Record<string, unknown>,
    opts?: { idempotent?: boolean; timeoutMs?: number },
  ) => Promise<T>;
  onClose: () => void;
  onApplied: (res: ApplyTaskSplitResult) => void;
  onReviewedChanged: () => void;
}

type PickerState =
  | null
  | { kind: 'role'; idx: number }
  | { kind: 'assignee'; idx: number }
  | { kind: 'dep'; idx: number };

export function TaskSplitModal({
  visible,
  theme,
  task,
  stations,
  repos,
  callRpc,
  onClose,
  onApplied,
  onReviewedChanged,
}: TaskSplitModalProps) {
  const [mode, setMode] = useState<'requirement' | 'steps'>('requirement');
  const [proposal, setProposal] = useState<SubtaskSplitProposal | null>(null);
  const insets = useSafeAreaInsets();
  const [items, setItems] = useState<SubtaskSplitItem[]>([]);
  const [extraPrompt, setExtraPrompt] = useState('');
  const [lockedRoles, setLockedRoles] = useState<string[]>([]);
  const [inspectCode, setInspectCode] = useState(false);
  const [codeInspectMode, setCodeInspectMode] = useState<'' | 'auto' | 'repos'>('');
  const [repoPaths, setRepoPaths] = useState<string[]>([]);
  const [repoPickerOpen, setRepoPickerOpen] = useState(false);
  const [repoSearch, setRepoSearch] = useState('');
  const [station, setStation] = useState('');
  const [subAgent, setSubAgent] = useState('');
  const [model, setModel] = useState('');
  const [effort, setEffort] = useState('');
  const [engineOpen, setEngineOpen] = useState(false);
  const [rulesOpen, setRulesOpen] = useState(false);
  const [composerExpanded, setComposerExpanded] = useState(true);
  const [projectRuleKey, setProjectRuleKey] = useState('');
  const [projectRulesDraft, setProjectRulesDraft] = useState('');
  const [files, setFiles] = useState<SplitRefFile[]>([]);
  const [removedFilePaths, setRemovedFilePaths] = useState<string[]>([]);
  const [history, setHistory] = useState<SplitRoundSnapshot[]>([]);

  const [preparing, setPreparing] = useState(false);
  const [loading, setLoading] = useState(false);
  const [applying, setApplying] = useState(false);
  const [savingRules, setSavingRules] = useState(false);
  const [uploadingImg, setUploadingImg] = useState(false);
  const [bannerMsg, setBannerMsg] = useState('');

  // Per-item Yunxiao preview panel open/tab state
  const [yxPreviewState, setYxPreviewState] = useState<Record<number, { open: boolean; tab: 'preview' | 'edit' }>>({});
  const [picker, setPicker] = useState<PickerState>(null);
  const [memberSearch, setMemberSearch] = useState('');

  const seqRef = useRef(0);
  const readyStations = useMemo(() => (stations || []).filter(s => s && s.ready), [stations]);

  const repoCandidates = useMemo(
    () => (task ? collectSplitRepoCandidates(task, repos || [], repoPaths) : []),
    [task, repos, repoPaths],
  );
  const hasRepos = repoCandidates.length > 0;
  const subAgents = useMemo(
    () => getSplitSubAgentsForStation(readyStations, station),
    [readyStations, station],
  );
  const modelOptions = useMemo(
    () => getSplitModelsForStation(readyStations, station, subAgent),
    [readyStations, station, subAgent],
  );
  const showEffort = useMemo(
    () => splitStationSupportsEffort(station, subAgent),
    [station, subAgent],
  );

  // Hydrate draft & run prepareTaskSplit on modal open
  useEffect(() => {
    if (!visible || !task) return;
    const seq = ++seqRef.current;
    setBannerMsg('');
    setPicker(null);
    setRepoPickerOpen(false);

    const saved = SPLIT_DRAFTS.get(task.id);
    if (saved) {
      setMode(saved.mode);
      setProposal(saved.proposal);
      setItems(saved.items);
      setExtraPrompt(saved.extraPrompt);
      setLockedRoles(saved.lockedRoles);
      setInspectCode(saved.inspectCode);
      setCodeInspectMode(saved.codeInspectMode);
      setRepoPaths(saved.repoPaths);
      setStation(saved.station);
      setSubAgent(saved.subAgent);
      setModel(saved.model);
      setEffort(saved.effort);
      setHistory(saved.history);
      setFiles(saved.files);
      setRemovedFilePaths(saved.removedFilePaths);
      setProjectRuleKey(saved.projectRuleKey);
      setProjectRulesDraft(saved.projectRulesDraft);
      setComposerExpanded(saved.items.length === 0);
    } else {
      const defMode: 'requirement' | 'steps' =
        task.source === 'yunxiao' ? 'requirement' : 'requirement';
      setMode(defMode);
      setProposal(null);
      setItems([]);
      setExtraPrompt('');
      setLockedRoles([]);
      setInspectCode(false);
      setCodeInspectMode('');
      setRepoPaths(task.repoPath ? [task.repoPath] : []);
      setStation('');
      setSubAgent('');
      setModel('');
      setEffort('');
      setHistory([]);
      setFiles([]);
      setRemovedFilePaths([]);
      setProjectRuleKey('');
      setProjectRulesDraft('');
      setYxPreviewState({});
      setComposerExpanded(true);
    }

    setPreparing(true);
    void callRpc<SubtaskSplitProposal>(
      'mobile.prepareTaskSplit',
      { taskId: task.id, mode: saved?.mode || '' },
      { timeoutMs: 30_000 },
    )
      .then(prep => {
        if (seqRef.current !== seq || !prep) return;
        setProposal(prev =>
          prev
            ? {
                ...prev,
                ...prep,
                items: prev.items,
                rationale: prev.rationale,
                warnings: prev.warnings,
                engine: prev.engine,
                codeInspected: prev.codeInspected,
              }
            : prep,
        );
        if (!saved && (prep.mode === 'requirement' || prep.mode === 'steps')) {
          setMode(prep.mode);
        }
        if (prep.projectRuleKey) setProjectRuleKey(prep.projectRuleKey);
        if (!saved?.projectRulesDraft && prep.projectSplitRules) {
          setProjectRulesDraft(prep.projectSplitRules);
        }
        if (Array.isArray(prep.autoRefFiles) && prep.autoRefFiles.length > 0) {
          setFiles(cur => {
            const seen = new Set(cur.map(f => f.storedPath.toLowerCase()));
            const rem = new Set((saved?.removedFilePaths || []).map(p => p.toLowerCase()));
            const next = [...cur];
            for (const af of prep.autoRefFiles || []) {
              const k = String(af.storedPath || '').toLowerCase();
              if (!k || seen.has(k) || rem.has(k) || next.length >= 12) continue;
              seen.add(k);
              next.push({
                id: af.id || '',
                name: af.name || '附件',
                storedPath: af.storedPath,
                isImage: Boolean(af.isImage),
                source: af.source,
              });
            }
            return next;
          });
        }
      })
      .catch(e => {
        if (seqRef.current === seq) {
          setBannerMsg(`拆单上下文拉取失败：${e instanceof Error ? e.message : String(e)}`);
        }
      })
      .finally(() => {
        if (seqRef.current === seq) setPreparing(false);
      });
  }, [visible, task?.id]);

  // Persist draft in memory whenever modal closes
  const handleClose = () => {
    if (task) {
      SPLIT_DRAFTS.set(task.id, {
        mode,
        proposal,
        items,
        extraPrompt,
        lockedRoles,
        inspectCode,
        codeInspectMode,
        repoPaths,
        station,
        subAgent,
        model,
        effort,
        history,
        files,
        removedFilePaths,
        projectRuleKey,
        projectRulesDraft,
      });
    }
    seqRef.current++;
    setLoading(false);
    setPreparing(false);
    onClose();
  };

  if (!task) return null;

  const isReqMode = mode === 'requirement';
  const canYX = Boolean(proposal?.canCreateYunxiao);
  const members: TaskMemberOption[] = Array.isArray(proposal?.members) ? proposal!.members : [];
  const existingChildren = Array.isArray(task.splitChildren) ? task.splitChildren : [];
  const savedDefaults = proposal?.savedRoleAssignees
    ? Object.entries(proposal.savedRoleAssignees).filter(([, v]) => v && (v.name || v.id))
    : [];
  const stats = computeSplitFooterStats(items, canYX);
  const hasResults = items.length > 0;
  const lockedItemCount = items.filter(it => it.locked).length;
  const isSelfOnlyProposal =
    isReqMode && hasResults && items.every(it => (it.ownerScope || splitRoleMeta(it.role).owner) === 'self');

  const codeInspectReady =
    codeInspectMode === 'auto' || (codeInspectMode === 'repos' && repoPaths.length > 0);
  const selectedRepoNames = repoPaths.map(p => {
    const found = repoCandidates.find(c => c.path.toLowerCase() === p.toLowerCase());
    return found?.label || p.replace(/\\/g, '/').split('/').pop() || p;
  });

  const engineSummary = (() => {
    const parts: string[] = [];
    if (station) {
      const stObj = readyStations.find(s => s.id === station);
      parts.push(stObj?.name || station);
      if (isSplitHostStation(station) && subAgent) {
        const subObj = subAgents.find(a => a.id === subAgent);
        parts.push(subObj?.name || subAgent);
      }
    } else {
      parts.push('自动工位');
    }
    if (model.trim()) parts.push(model.trim());
    if (showEffort && effort) {
      parts.push(effort === 'high' ? '高思考' : effort === 'medium' ? '中思考' : '低思考');
    }
    return parts.join(' · ');
  })();

  const handleAttachPhoto = async () => {
    if (files.length >= 12) {
      Alert.alert('数量上限', '拆单最多附加 12 个参考文件或截图');
      return;
    }
    setUploadingImg(true);
    try {
      const img = await pickCompressedScreenshot();
      if (!img) return;
      const res = await callRpc<{ attachment?: { id?: string; name?: string; storedPath?: string } }>(
        'mobile.attachImage',
        {
          taskId: task.id,
          name: img.name,
          mimeType: img.mimeType,
          dataBase64: img.dataBase64,
          deliverNow: false,
        },
        { timeoutMs: 30_000 },
      );
      const att = res?.attachment;
      if (att?.storedPath) {
        setFiles(prev => [
          ...prev,
          {
            id: att.id || '',
            name: att.name || img.name,
            storedPath: att.storedPath!,
            isImage: true,
          },
        ]);
        Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
      }
    } catch (e) {
      Alert.alert('上传截图失败', e instanceof Error ? e.message : String(e));
    } finally {
      setUploadingImg(false);
    }
  };

  const handleRemoveFile = (idx: number) => {
    setFiles(prev => {
      const target = prev[idx];
      if (target?.storedPath) {
        setRemovedFilePaths(r => [...r, target.storedPath]);
      }
      return prev.filter((_, i) => i !== idx);
    });
  };

  const handleSaveRules = async () => {
    setSavingRules(true);
    try {
      const key = projectRuleKey || proposal?.yunxiaoProjectName || task.sourceProject || 'default';
      await callRpc(
        'mobile.saveSplitProjectRules',
        { projectKey: key, rules: projectRulesDraft },
        { idempotent: true },
      );
      Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
      setBannerMsg('项目分工规则已保存');
      setRulesOpen(false);
    } catch (e) {
      Alert.alert('保存规则失败', e instanceof Error ? e.message : String(e));
    } finally {
      setSavingRules(false);
    }
  };

  const handleClearDefaultAssignee = async (roleKey: string) => {
    try {
      const res = await callRpc<{ savedRoleAssignees?: Record<string, { id: string; name: string }> }>(
        'mobile.clearSplitRoleAssignee',
        { role: roleKey },
      );
      setProposal(prev =>
        prev ? { ...prev, savedRoleAssignees: res?.savedRoleAssignees || {} } : prev,
      );
    } catch (e) {
      Alert.alert('清除失败', e instanceof Error ? e.message : String(e));
    }
  };

  const runSplit = async (useAi: boolean, freshReset = false) => {
    if (useAi && inspectCode && hasRepos && !codeInspectReady) {
      setRepoPickerOpen(true);
      Alert.alert('请选择查证仓库', '开启「读代码查证」时，请选择「AI 自动识别」或至少勾选 1 个本地代码仓库。');
      return;
    }
    const seq = ++seqRef.current;
    setLoading(true);
    setBannerMsg('');
    setRepoPickerOpen(false);
    Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light).catch(() => {});

    const usedPrompt = extraPrompt.trim();
    const revisionHistory = !freshReset
      ? history.slice(-6).map(h => ({
          round: h.round,
          prompt: h.prompt || '',
          rationale: h.proposal?.rationale || '',
          itemSummaries: (h.items || [])
            .slice(0, 6)
            .map(it => `[${it.roleLabel || splitRoleMeta(it.role).label}] ${it.title || ''}`),
        }))
      : [];

    try {
      const prop = await callRpc<SubtaskSplitProposal>(
        'mobile.splitTaskProposal',
        {
          taskId: task.id,
          useAi,
          mode,
          extraPrompt: usedPrompt,
          lockedRoles: mode === 'steps' ? [] : lockedRoles,
          inspectCode,
          codeInspectMode: inspectCode ? codeInspectMode : '',
          repoPath: inspectCode && codeInspectMode === 'repos' && repoPaths.length ? repoPaths[0] : '',
          repoPaths: inspectCode && codeInspectMode === 'repos' ? repoPaths : [],
          filePaths: files.map(f => f.storedPath).filter(Boolean),
          filePathsExplicit: true,
          draftItems: !freshReset && items.length > 0 ? items : [],
          draftRationale: !freshReset && items.length > 0 ? proposal?.rationale || '' : '',
          revisionHistory,
          freshReset,
          projectRules: projectRulesDraft,
          station,
          subAgent: isSplitHostStation(station) ? subAgent : '',
          model: model.trim(),
          effort: showEffort ? effort : '',
        },
        { timeoutMs: 180_000 },
      );
      if (seqRef.current !== seq || !prop) return;

      const nextItems = normalizeProposalItems(prop);
      const isAiFallback =
        useAi &&
        Array.isArray(prop.warnings) &&
        prop.warnings.some(w => /已自动回退为内置规则/.test(String(w || '')));

      if (isAiFallback && !freshReset && items.length > 0) {
        setProposal(prev => (prev ? { ...prev, warnings: prop.warnings } : prop));
        setBannerMsg(prop.warnings?.[0] || 'AI 调整未成功，已保留上一轮拆单结果');
      } else {
        setProposal(prop);
        setItems(nextItems);
        setYxPreviewState({});
        if (nextItems.length > 0) setComposerExpanded(false);
        if (prop.projectRuleKey) setProjectRuleKey(prop.projectRuleKey);
        if (!isAiFallback) {
          setHistory(prev => {
            const base = freshReset ? [] : prev;
            const nextRound: SplitRoundSnapshot = {
              round: base.length + 1,
              prompt: usedPrompt,
              proposal: { ...prop },
              items: nextItems.map(x => ({ ...x })),
            };
            const merged = [...base, nextRound];
            return merged.length > 10 ? merged.slice(-10) : merged;
          });
          setExtraPrompt('');
        }
        Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
      }
    } catch (e) {
      if (seqRef.current === seq) {
        Alert.alert('拆解方案生成失败', e instanceof Error ? e.message : String(e));
      }
    } finally {
      if (seqRef.current === seq) setLoading(false);
    }
  };

  const handleMarkReviewed = async (reviewed: boolean, note = '') => {
    setApplying(true);
    try {
      await callRpc(
        'mobile.setTaskSplitReviewed',
        { taskId: task.id, reviewed, note },
        { idempotent: true },
      );
      Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
      onReviewedChanged();
      handleClose();
    } catch (e) {
      Alert.alert('操作失败', e instanceof Error ? e.message : String(e));
    } finally {
      setApplying(false);
    }
  };

  const handleApplySplit = async () => {
    const validItems = normalizeApplySplitItems(items, proposal);
    if (validItems.length === 0) {
      Alert.alert('无法提交', '请至少填写一个子任务标题');
      return;
    }
    setApplying(true);
    try {
      const res = await callRpc<ApplyTaskSplitResult>(
        'mobile.applyTaskSplit',
        { taskId: task.id, items: validItems },
        { idempotent: true, timeoutMs: 90_000 },
      );
      SPLIT_DRAFTS.delete(task.id);
      setItems([]);
      setHistory([]);
      Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
      const yxOk = Number(res?.yunxiaoCreated || 0);
      const yxFail = Number(res?.yunxiaoFailed || 0);
      const locCnt = Array.isArray(res?.created) ? res!.created!.length : 0;
      const parts: string[] = [];
      if (yxOk > 0) parts.push(`已建 ${yxOk} 条云效子单`);
      if (locCnt > 0) parts.push(`${locCnt} 条进我的待办`);
      if (yxFail > 0) parts.push(`${yxFail} 条建单失败（可在原需求下重试）`);
      Alert.alert('拆单完成', parts.join('，') || `已拆分为 ${validItems.length} 个子任务`);
      onApplied(res);
      onClose();
    } catch (e) {
      Alert.alert('拆单建单失败', e instanceof Error ? e.message : String(e));
    } finally {
      setApplying(false);
    }
  };

  const updateItem = (idx: number, patch: Partial<SubtaskSplitItem>) => {
    setItems(prev => prev.map((it, i) => (i === idx ? { ...it, ...patch } : it)));
  };

  const moveItem = (idx: number, dir: -1 | 1) => {
    const target = idx + dir;
    if (target < 0 || target >= items.length) return;
    setItems(prev => {
      const next = [...prev];
      const [moved] = next.splice(idx, 1);
      next.splice(target, 0, moved);
      return next.map(it => {
        if (it.dependsOnIndex === idx) return { ...it, dependsOnIndex: target };
        if (it.dependsOnIndex === target) return { ...it, dependsOnIndex: idx };
        return it;
      });
    });
  };

  const deleteItem = (idx: number) => {
    setItems(prev => {
      const next = prev.filter((_, i) => i !== idx);
      return next.map(it => {
        if (it.dependsOnIndex === idx) return { ...it, dependsOnIndex: -1 };
        if (it.dependsOnIndex > idx) return { ...it, dependsOnIndex: it.dependsOnIndex - 1 };
        return it;
      });
    });
  };

  const addEmptyItem = () => {
    const defSelf = !isReqMode;
    setItems(prev => [
      ...prev,
      {
        title: '',
        description: '',
        acceptance: '',
        yunxiaoDescription: '',
        dependsOnIndex: -1,
        role: 'backend_self',
        roleLabel: '后端（自己）',
        ownerScope: 'self',
        assigneeId: proposal?.currentUserId || '',
        assigneeName: proposal?.currentUserName || '',
        createYunxiao: isReqMode && canYX,
        createLocalTask: true,
        workitemCategory: 'Task',
      },
    ]);
    if (defSelf) Haptics.selectionAsync().catch(() => {});
  };

  const filteredRepos = repoSearch.trim()
    ? repoCandidates.filter(
        c =>
          c.label.toLowerCase().includes(repoSearch.trim().toLowerCase()) ||
          c.path.toLowerCase().includes(repoSearch.trim().toLowerCase()),
      )
    : repoCandidates;

  const filteredMembers = memberSearch.trim()
    ? members.filter(m => m.name.toLowerCase().includes(memberSearch.trim().toLowerCase()))
    : members;

  return (
    <Modal
      visible={visible}
      statusBarTranslucent
      navigationBarTranslucent
      animationType="slide"
      onRequestClose={handleClose}
    >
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
                onPress={handleClose}
                style={[styles.backBtn, { backgroundColor: theme.sub, borderColor: theme.border }]}
                hitSlop={8}
              >
                <Ionicons name="close" size={18} color={theme.text1} />
              </Pressable>
              <View style={{ flex: 1 }}>
                <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                  <Ionicons name="sparkles" size={14} color={theme.accent} />
                  <Text style={[styles.headerTitle, { color: theme.text1 }]}>AI 智能拆单</Text>
                </View>
                <Text style={{ color: theme.text3, fontSize: 11.5 }} numberOfLines={1}>
                  {task.title}
                </Text>
              </View>
            </View>

            {/* Mode Switcher */}
            <View style={[styles.modeBarWrap, { borderBottomColor: theme.border }]}>
              <View style={[styles.modeTrack, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                {(
                  [
                    ['requirement', '需求协作拆解'],
                    ['steps', '本地步骤拆解'],
                  ] as Array<['requirement' | 'steps', string]>
                ).map(([k, lbl]) => {
                  const active = mode === k;
                  return (
                    <Pressable
                      key={k}
                      disabled={loading}
                      onPress={() => {
                        Haptics.selectionAsync().catch(() => {});
                        setMode(k);
                      }}
                      style={[
                        styles.modeBtn,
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
                      >
                        {lbl}
                      </Text>
                    </Pressable>
                  );
                })}
              </View>
            </View>

            <ScrollView
              contentContainerStyle={styles.scrollBody}
              keyboardShouldPersistTaps="handled"
              showsVerticalScrollIndicator={false}
            >
              {/* Context & Yunxiao Connection Status */}
              {isReqMode && (
                <View
                  style={[
                    styles.infoStrip,
                    {
                      backgroundColor: canYX ? theme.okSoft : theme.sub,
                      borderColor: canYX ? theme.okBorder : theme.border,
                    },
                  ]}
                >
                  <Ionicons
                    name={canYX ? 'cloud-done-outline' : preparing ? 'sync-outline' : 'laptop-outline'}
                    size={14}
                    color={canYX ? theme.ok : theme.text3}
                  />
                  <Text style={{ flex: 1, color: canYX ? theme.text1 : theme.text2, fontSize: 12 }}>
                    {canYX
                      ? `云效直连 · ${proposal?.yunxiaoProjectName || task.sourceProject || '默认项目'} · 成员 ${members.length} 人${
                          proposal?.syncedCommentCount ? ` · ${proposal.syncedCommentCount} 条评论` : ''
                        }${proposal?.historyMatchCount ? ` · 参考 ${proposal.historyMatchCount} 条历史` : ''}`
                      : preparing
                        ? '正在同步云效成员、最新评论与附件…'
                        : '本地拆解模式（当前未连接云效）'}
                  </Text>
                </View>
              )}

              {bannerMsg ? (
                <View style={[styles.infoStrip, { backgroundColor: theme.warnSoft, borderColor: theme.warnBorder }]}>
                  <Ionicons name="information-circle-outline" size={14} color={theme.warn} />
                  <Text style={{ flex: 1, color: theme.warn, fontSize: 12 }}>{bannerMsg}</Text>
                </View>
              ) : null}

              {existingChildren.length > 0 && (
                <View style={[styles.infoStrip, { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder }]}>
                  <Ionicons name="git-branch-outline" size={14} color={theme.accent} />
                  <Text style={{ flex: 1, color: theme.text2, fontSize: 12 }}>
                    已拆过 {existingChildren.length} 条子单（
                    {existingChildren
                      .slice(0, 2)
                      .map(c => c.yunxiaoSerial || c.title)
                      .join('、')}
                    {existingChildren.length > 2 ? ' 等' : ''}），本次新增将自动避重。
                  </Text>
                </View>
              )}

              {isReqMode && savedDefaults.length > 0 && (
                <View style={styles.chipWrap}>
                  <Text style={{ color: theme.text3, fontSize: 11.5, alignSelf: 'center' }}>默认负责人：</Text>
                  {savedDefaults.map(([rKey, a]) => (
                    <View
                      key={rKey}
                      style={[styles.miniTag, { backgroundColor: theme.sub, borderColor: theme.border }]}
                    >
                      <Text style={{ color: theme.text2, fontSize: 11 }}>
                        {splitRoleMeta(rKey).label} → {a.name || a.id}
                      </Text>
                      <Pressable onPress={() => void handleClearDefaultAssignee(rKey)} hitSlop={6}>
                        <Ionicons name="close" size={12} color={theme.text3} />
                      </Pressable>
                    </View>
                  ))}
                </View>
              )}

              {/* Composer Card (auto-collapses once results arrive so subtasks fill viewport) */}
              {hasResults && !composerExpanded && !loading ? (
                <Pressable
                  onPress={() => {
                    Haptics.selectionAsync().catch(() => {});
                    setComposerExpanded(true);
                  }}
                  style={[styles.collapsedComposerBar, { backgroundColor: theme.sub, borderColor: theme.border }]}
                >
                  <Ionicons name="sparkles-outline" size={14} color={theme.accent} />
                  <Text style={{ flex: 1, color: theme.text1, fontSize: 12.5, fontWeight: '600' }} numberOfLines={1}>
                    {history.length > 0 ? `第 ${history.length} 轮` : '已生成方案'} · 追问调整 / 重拆设置
                  </Text>
                  <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '600' }}>展开</Text>
                  <Ionicons name="chevron-down" size={14} color={theme.accent} />
                </Pressable>
              ) : (
              <GlassSurface theme={theme} strong radius={RADIUS.lg}>
                <View style={styles.cardInner}>
                  {hasResults && (
                    <View style={styles.rowBetween}>
                      <Text style={[styles.lbl, { color: theme.text2 }]}>
                        {history.length > 0 ? `第 ${history.length} 轮调整设置` : '调整与重拆设置'}
                      </Text>
                      <View style={{ flexDirection: 'row', alignItems: 'center', gap: 12 }}>
                        <Pressable
                          disabled={loading}
                          onPress={() => {
                            setItems([]);
                            setHistory([]);
                            setProposal(prev => (prev ? { ...prev, items: [], rationale: '' } : prev));
                            setComposerExpanded(true);
                          }}
                          hitSlop={6}
                        >
                          <Text style={{ color: theme.text3, fontSize: 11.5 }}>清空结果</Text>
                        </Pressable>
                        <Pressable
                          onPress={() => setComposerExpanded(false)}
                          hitSlop={6}
                          style={{ flexDirection: 'row', alignItems: 'center', gap: 2 }}
                        >
                          <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '600' }}>收起</Text>
                          <Ionicons name="chevron-up" size={13} color={theme.accent} />
                        </Pressable>
                      </View>
                    </View>
                  )}
                  {/* Role Locks */}
                  {isReqMode && (
                    <View style={{ gap: 6 }}>
                      <View style={styles.rowBetween}>
                        <Text style={[styles.lbl, { color: theme.text3 }]}>锁定涉及端（不选由 AI 判断）</Text>
                        {lockedRoles.length > 0 && (
                          <Pressable onPress={() => setLockedRoles([])} hitSlop={6}>
                            <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '600' }}>自动判断</Text>
                          </Pressable>
                        )}
                      </View>
                      <View style={styles.chipWrap}>
                        {SPLIT_ROLE_OPTIONS.map(r => {
                          const active = lockedRoles.includes(r.value);
                          return (
                            <Pressable
                              key={r.value}
                              disabled={loading}
                              onPress={() => {
                                Haptics.selectionAsync().catch(() => {});
                                setLockedRoles(prev =>
                                  prev.includes(r.value)
                                    ? prev.filter(x => x !== r.value)
                                    : [...prev, r.value],
                                );
                              }}
                              style={[
                                styles.selChip,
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
                                {r.label}
                              </Text>
                            </Pressable>
                          );
                        })}
                      </View>
                    </View>
                  )}

                  {/* Engine / Station / Model Collapsible Strip */}
                  <Pressable
                    onPress={() => setEngineOpen(v => !v)}
                    style={[styles.collapseRow, { backgroundColor: theme.sub, borderColor: theme.border }]}
                  >
                    <Ionicons name="hardware-chip-outline" size={14} color={theme.accent} />
                    <Text style={{ flex: 1, color: theme.text2, fontSize: 12 }} numberOfLines={1}>
                      {engineSummary}
                    </Text>
                    <Ionicons name={engineOpen ? 'chevron-up' : 'chevron-down'} size={14} color={theme.text3} />
                  </Pressable>

                  {engineOpen && (
                    <View style={[styles.subPanel, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                      <Text style={[styles.lbl, { color: theme.text3 }]}>智能体工位</Text>
                      <View style={styles.chipWrap}>
                        <Pressable
                          onPress={() => {
                            setStation('');
                            setSubAgent('');
                            setModel('');
                          }}
                          style={[
                            styles.selChip,
                            {
                              backgroundColor: !station ? theme.accentSoft : theme.card,
                              borderColor: !station ? theme.accent : theme.border,
                            },
                          ]}
                        >
                          <Text style={{ color: !station ? theme.accent : theme.text2, fontSize: 12, fontWeight: '600' }}>
                            自动默认
                          </Text>
                        </Pressable>
                        {readyStations.map(st => {
                          const active = station === st.id;
                          return (
                            <Pressable
                              key={st.id}
                              onPress={() => {
                                setStation(st.id);
                                setSubAgent('');
                                setModel(st.defaultModel || '');
                              }}
                              style={[
                                styles.selChip,
                                {
                                  backgroundColor: active ? theme.accentSoft : theme.card,
                                  borderColor: active ? theme.accent : theme.border,
                                },
                              ]}
                            >
                              <Text style={{ color: active ? theme.accent : theme.text2, fontSize: 12, fontWeight: '600' }}>
                                {st.name || st.id}
                              </Text>
                            </Pressable>
                          );
                        })}
                      </View>

                      {subAgents.length > 0 && (
                        <>
                          <Text style={[styles.lbl, { color: theme.text3, marginTop: 4 }]}>子智能体</Text>
                          <View style={styles.chipWrap}>
                            {subAgents.map(sa => {
                              const active = subAgent === sa.id;
                              return (
                                <Pressable
                                  key={sa.id}
                                  onPress={() => {
                                    setSubAgent(sa.id);
                                    if (sa.defaultModel) setModel(sa.defaultModel);
                                  }}
                                  style={[
                                    styles.selChip,
                                    {
                                      backgroundColor: active ? theme.accentSoft : theme.card,
                                      borderColor: active ? theme.accent : theme.border,
                                    },
                                  ]}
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

                      <Text style={[styles.lbl, { color: theme.text3, marginTop: 4 }]}>模型（留空跟工位默认）</Text>
                      {modelOptions.length > 0 && (
                        <ScrollView horizontal showsHorizontalScrollIndicator={false}>
                          <View style={{ flexDirection: 'row', gap: 6, paddingVertical: 2 }}>
                            {modelOptions.slice(0, 10).map(m => {
                              const active = model === m;
                              return (
                                <Pressable
                                  key={m}
                                  onPress={() => setModel(active ? '' : m)}
                                  style={[
                                    styles.selChip,
                                    {
                                      backgroundColor: active ? theme.accentSoft : theme.card,
                                      borderColor: active ? theme.accent : theme.border,
                                    },
                                  ]}
                                >
                                  <Text style={{ color: active ? theme.accent : theme.text2, fontSize: 11.5 }}>{m}</Text>
                                </Pressable>
                              );
                            })}
                          </View>
                        </ScrollView>
                      )}
                      <TextInput
                        style={[styles.smInput, { backgroundColor: theme.card, borderColor: theme.border, color: theme.text1 }]}
                        value={model}
                        onChangeText={setModel}
                        placeholder={modelOptions[0] || '输入模型名（可选）'}
                        placeholderTextColor={theme.text3}
                        autoCapitalize="none"
                      />

                      {showEffort && (
                        <>
                          <Text style={[styles.lbl, { color: theme.text3, marginTop: 4 }]}>思考深度</Text>
                          <View style={styles.chipWrap}>
                            {(
                              [
                                ['', '默认'],
                                ['low', '低'],
                                ['medium', '中'],
                                ['high', '高'],
                              ] as Array<[string, string]>
                            ).map(([v, l]) => {
                              const active = effort === v;
                              return (
                                <Pressable
                                  key={v || 'def'}
                                  onPress={() => setEffort(v)}
                                  style={[
                                    styles.selChip,
                                    {
                                      backgroundColor: active ? theme.accentSoft : theme.card,
                                      borderColor: active ? theme.accent : theme.border,
                                    },
                                  ]}
                                >
                                  <Text style={{ color: active ? theme.accent : theme.text2, fontSize: 12 }}>{l}</Text>
                                </Pressable>
                              );
                            })}
                          </View>
                        </>
                      )}
                    </View>
                  )}

                  {/* Read-only Code Inspection Toggle + Mandatory Repo Picker */}
                  {hasRepos && (
                    <View style={{ gap: 6 }}>
                      <View style={styles.rowBetween}>
                        <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                          <Ionicons name="code-slash-outline" size={14} color={theme.accent} />
                          <Text style={{ color: theme.text1, fontSize: 13, fontWeight: '600' }}>读代码查证</Text>
                        </View>
                        <GlassSwitch
                          theme={theme}
                          value={inspectCode}
                          disabled={loading}
                          onValueChange={v => {
                            setInspectCode(v);
                            if (v && !codeInspectReady) setRepoPickerOpen(true);
                          }}
                        />
                      </View>

                      {inspectCode && (
                        <Pressable
                          onPress={() => setRepoPickerOpen(v => !v)}
                          style={[
                            styles.collapseRow,
                            {
                              backgroundColor: codeInspectReady ? theme.accentSoft : theme.warnSoft,
                              borderColor: codeInspectReady ? theme.accentBorder : theme.warnBorder,
                            },
                          ]}
                        >
                          <Text
                            style={{
                              flex: 1,
                              color: codeInspectReady ? theme.accent : theme.warn,
                              fontSize: 12,
                              fontWeight: '600',
                            }}
                            numberOfLines={1}
                          >
                            {codeInspectMode === 'auto'
                              ? '✦ AI 自动识别仓库'
                              : selectedRepoNames.length > 0
                                ? `已选 ${selectedRepoNames.length} 仓：${selectedRepoNames.slice(0, 2).join('、')}${
                                    selectedRepoNames.length > 2 ? ' 等' : ''
                                  }`
                                : '选择查证仓库或「AI 自动识别」（必选）'}
                          </Text>
                          <Ionicons
                            name={repoPickerOpen ? 'chevron-up' : 'chevron-down'}
                            size={14}
                            color={codeInspectReady ? theme.accent : theme.warn}
                          />
                        </Pressable>
                      )}

                      {inspectCode && repoPickerOpen && (
                        <View style={[styles.subPanel, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                          <View style={{ flexDirection: 'row', gap: 6, alignItems: 'center' }}>
                            <Pressable
                              onPress={() => {
                                setCodeInspectMode('auto');
                                setRepoPickerOpen(false);
                              }}
                              style={[
                                styles.selChip,
                                {
                                  backgroundColor: codeInspectMode === 'auto' ? theme.accent : theme.card,
                                  borderColor: codeInspectMode === 'auto' ? theme.accent : theme.border,
                                },
                              ]}
                            >
                              <Text
                                style={{
                                  color: codeInspectMode === 'auto' ? theme.accentFg : theme.text1,
                                  fontSize: 12,
                                  fontWeight: '700',
                                }}
                              >
                                ✦ AI 自动识别
                              </Text>
                            </Pressable>
                            <TextInput
                              style={[
                                styles.smInput,
                                { flex: 1, backgroundColor: theme.card, borderColor: theme.border, color: theme.text1 },
                              ]}
                              value={repoSearch}
                              onChangeText={setRepoSearch}
                              placeholder="筛选仓库（可多选）"
                              placeholderTextColor={theme.text3}
                            />
                          </View>
                          <View style={styles.chipWrap}>
                            {filteredRepos.map(c => {
                              const active =
                                codeInspectMode === 'repos' &&
                                repoPaths.some(p => p.toLowerCase() === c.path.toLowerCase());
                              return (
                                <Pressable
                                  key={c.path}
                                  onPress={() => {
                                    setCodeInspectMode('repos');
                                    setRepoPaths(prev =>
                                      prev.some(p => p.toLowerCase() === c.path.toLowerCase())
                                        ? prev.filter(p => p.toLowerCase() !== c.path.toLowerCase())
                                        : [...prev, c.path],
                                    );
                                  }}
                                  style={[
                                    styles.selChip,
                                    {
                                      backgroundColor: active ? theme.accentSoft : theme.card,
                                      borderColor: active ? theme.accent : theme.border,
                                    },
                                  ]}
                                >
                                  <Text style={{ color: active ? theme.accent : theme.text2, fontSize: 12 }}>
                                    {active ? '✓ ' : ''}
                                    {c.label}
                                  </Text>
                                </Pressable>
                              );
                            })}
                          </View>
                        </View>
                      )}
                    </View>
                  )}

                  {/* Multi-turn Round History Strip (only meaningful when >1 rounds exist) */}
                  {hasResults && history.length > 1 && (
                    <View style={{ gap: 6 }}>
                      <Text style={[styles.lbl, { color: theme.text3 }]}>调整轮次（点按回退）</Text>
                      <ScrollView horizontal showsHorizontalScrollIndicator={false}>
                        <View style={{ flexDirection: 'row', gap: 6 }}>
                          {history.map((h, hIdx) => {
                            const isLatest = hIdx === history.length - 1;
                            return (
                              <Pressable
                                key={h.round}
                                disabled={loading}
                                onPress={() => {
                                  Haptics.selectionAsync().catch(() => {});
                                  setProposal(h.proposal);
                                  setItems(h.items.map(x => ({ ...x })));
                                }}
                                style={[
                                  styles.selChip,
                                  {
                                    backgroundColor: isLatest ? theme.accentSoft : theme.sub,
                                    borderColor: isLatest ? theme.accent : theme.border,
                                  },
                                ]}
                              >
                                <Text style={{ color: isLatest ? theme.accent : theme.text2, fontSize: 11.5, fontWeight: '600' }}>
                                  第 {h.round} 轮{h.prompt ? ` · ${h.prompt.slice(0, 10)}${h.prompt.length > 10 ? '…' : ''}` : ''}
                                </Text>
                              </Pressable>
                            );
                          })}
                        </View>
                      </ScrollView>
                    </View>
                  )}

                  {/* Prompt / Follow-up TextInput */}
                  <TextInput
                    style={[
                      styles.promptInput,
                      { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 },
                    ]}
                    value={extraPrompt}
                    onChangeText={setExtraPrompt}
                    multiline
                    editable={!loading}
                    placeholder={
                      hasResults
                        ? isReqMode
                          ? '输入追问或调整意见，基于当前结果继续修改（如：去掉 APP、合并第 1 和 2 条）'
                          : '输入调整意见，基于当前步骤继续细化（如：拆细验证步骤、合并第 1 和 2 步）'
                        : isReqMode
                          ? '补充拆单要求、接口约定或范围边界（选填）'
                          : '补充执行约束、排查重点或验收目标（选填）'
                    }
                    placeholderTextColor={theme.text3}
                  />

                  {/* Attached Reference Files / Screenshots */}
                  {files.length > 0 && (
                    <View style={styles.chipWrap}>
                      {files.map((f, fIdx) => (
                        <View
                          key={`${f.storedPath}_${fIdx}`}
                          style={[styles.miniTag, { backgroundColor: theme.sub, borderColor: theme.border }]}
                        >
                          <Ionicons
                            name={f.isImage ? 'image-outline' : 'document-attach-outline'}
                            size={12}
                            color={theme.accent}
                          />
                          <Text style={{ color: theme.text2, fontSize: 11.5, maxWidth: 150 }} numberOfLines={1}>
                            {f.name}
                          </Text>
                          <Pressable onPress={() => handleRemoveFile(fIdx)} hitSlop={6}>
                            <Ionicons name="close" size={12} color={theme.text3} />
                          </Pressable>
                        </View>
                      ))}
                    </View>
                  )}

                  {/* Project Rules Editor Drawer */}
                  {rulesOpen && (
                    <View style={[styles.subPanel, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                      <View style={styles.rowBetween}>
                        <Text style={[styles.lbl, { color: theme.text2 }]}>
                          项目分工规则（{proposal?.yunxiaoProjectName || task.sourceProject || '全局'}）
                        </Text>
                        <Pressable
                          disabled={savingRules}
                          onPress={() => void handleSaveRules()}
                          style={[styles.smallAction, { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder }]}
                        >
                          <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '700' }}>
                            {savingRules ? '保存中…' : '保存规则'}
                          </Text>
                        </Pressable>
                      </View>
                      <TextInput
                        style={[
                          styles.promptInput,
                          { minHeight: 68, backgroundColor: theme.card, borderColor: theme.border, color: theme.text1 },
                        ]}
                        value={projectRulesDraft}
                        onChangeText={setProjectRulesDraft}
                        multiline
                        placeholder="例：纯服务端透传不拆 APP；bffoona 归自己"
                        placeholderTextColor={theme.text3}
                      />
                    </View>
                  )}

                  {/* Utility Tools Row */}
                  <View style={styles.rowBetween}>
                    <View style={{ flexDirection: 'row', gap: 6 }}>
                      <Pressable
                        disabled={loading || uploadingImg}
                        onPress={() => void handleAttachPhoto()}
                        style={[styles.smallAction, { backgroundColor: theme.sub, borderColor: theme.border }]}
                      >
                        <Ionicons name="image-outline" size={13} color={theme.text2} />
                        <Text style={{ color: theme.text2, fontSize: 11.5, fontWeight: '600' }}>
                          {uploadingImg ? '上传中…' : '附图'}
                        </Text>
                      </Pressable>
                      <Pressable
                        disabled={loading}
                        onPress={() => setRulesOpen(v => !v)}
                        style={[
                          styles.smallAction,
                          {
                            backgroundColor: rulesOpen ? theme.accentSoft : theme.sub,
                            borderColor: rulesOpen ? theme.accentBorder : theme.border,
                          },
                        ]}
                      >
                        {Boolean(projectRulesDraft.trim()) && (
                          <View style={{ width: 6, height: 6, borderRadius: 3, backgroundColor: theme.ok }} />
                        )}
                        <Ionicons
                          name="book-outline"
                          size={12.5}
                          color={rulesOpen ? theme.accent : theme.text2}
                        />
                        <Text style={{ color: rulesOpen ? theme.accent : theme.text2, fontSize: 11.5, fontWeight: '600' }}>
                          分工规则
                        </Text>
                      </Pressable>
                    </View>

                    <View style={{ flexDirection: 'row', gap: 6 }}>
                      <Pressable
                        disabled={loading}
                        onPress={() => void runSplit(false, false)}
                        style={[styles.smallAction, { backgroundColor: theme.sub, borderColor: theme.border }]}
                      >
                        <Ionicons name="flash-outline" size={13} color={theme.text2} />
                        <Text style={{ color: theme.text2, fontSize: 11.5, fontWeight: '600' }}>规则拆</Text>
                      </Pressable>
                      {hasResults && (
                        <Pressable
                          disabled={loading}
                          onPress={() => void runSplit(true, true)}
                          style={[styles.smallAction, { backgroundColor: theme.sub, borderColor: theme.border }]}
                        >
                          <Ionicons name="refresh-outline" size={13} color={theme.text2} />
                          <Text style={{ color: theme.text2, fontSize: 11.5, fontWeight: '600' }}>放弃重拆</Text>
                        </Pressable>
                      )}
                    </View>
                  </View>

                  {/* Primary AI Trigger (demotes to glass accent once results exist so bottom Apply CTA stays sole primary) */}
                  <GlassButton
                    theme={theme}
                    variant={hasResults ? 'glass' : 'primary'}
                    size="md"
                    icon="sparkles"
                    disabled={loading || (hasResults && !extraPrompt.trim())}
                    label={
                      loading
                        ? inspectCode
                          ? '正在查证代码并拆单…'
                          : 'AI 正在拆解方案…'
                        : hasResults
                          ? lockedItemCount > 0
                            ? `追问调整（保留 ${lockedItemCount} 条锁定）`
                            : '追问调整'
                          : isReqMode
                            ? '开始 AI 拆单'
                            : '开始 AI 拆解步骤'
                    }
                    onPress={() => void runSplit(true, false)}
                  />
                </View>
              </GlassSurface>
              )}

              {/* Loading / Empty / Proposal Results */}
              {loading ? (
                <GlassSurface theme={theme} radius={RADIUS.lg}>
                  <View style={styles.loadingBox}>
                    <GlassSpinner theme={theme} size={30} />
                    <Text style={{ color: theme.text2, fontSize: 13, marginTop: 12 }}>
                      {inspectCode
                        ? '正在只读核查本地代码与附件并生成拆单方案…'
                        : isReqMode
                          ? '正在分析需求涉及的端、边界与验收要点…'
                          : '正在拆解执行步骤与验收要点…'}
                    </Text>
                  </View>
                </GlassSurface>
              ) : !hasResults ? (
                <View style={[styles.emptyBox, { borderColor: theme.border }]}>
                  <Text style={{ color: theme.text3, fontSize: 12.5, textAlign: 'center', lineHeight: 19 }}>
                    {isReqMode
                      ? '补充说明、附图或锁定涉及端后点「开始 AI 拆单」生成方案，也可点底部「+ 子任务」手动填写。'
                      : '补充执行要求或附图后点「开始 AI 拆解步骤」生成可执行子步骤，也可点底部「+ 子任务」手动填写。'}
                  </Text>
                </View>
              ) : (
                <>
                  {/* Rationale Card */}
                  {proposal?.rationale ? (
                    <View style={[styles.infoStrip, { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder }]}>
                      <View style={{ flex: 1, gap: 4 }}>
                        <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '700' }}>
                          拆解思路 · {proposal.engine || 'AI'}
                          {proposal.codeInspected
                            ? ` · 已查代码${proposal.inspectedRepos?.length ? ` (${proposal.inspectedRepos.join('、')})` : ''}`
                            : ''}
                        </Text>
                        <Text style={{ color: theme.text1, fontSize: 12.5, lineHeight: 19 }}>
                          {proposal.rationale}
                        </Text>
                      </View>
                    </View>
                  ) : null}

                  {/* Warnings */}
                  {Array.isArray(proposal?.warnings) && proposal!.warnings!.length > 0 && (
                    <View style={[styles.infoStrip, { backgroundColor: theme.warnSoft, borderColor: theme.warnBorder }]}>
                      <View style={{ flex: 1, gap: 3 }}>
                        {proposal!.warnings!.map((w, i) => (
                          <Text key={i} style={{ color: theme.warn, fontSize: 12, lineHeight: 17 }}>
                            ⚠ {w}
                          </Text>
                        ))}
                      </View>
                    </View>
                  )}

                  {/* Self-only recommendation */}
                  {isSelfOnlyProposal && existingChildren.length === 0 && (
                    <View style={[styles.infoStrip, { backgroundColor: theme.okSoft, borderColor: theme.okBorder }]}>
                      <View style={{ flex: 1, gap: 2 }}>
                        <Text style={{ color: theme.ok, fontSize: 12.5, fontWeight: '700' }}>
                          仅本人开发，推荐直接用原需求单
                        </Text>
                        <Text style={{ color: theme.text2, fontSize: 11.5 }}>
                          不涉及其他协作角色，可直接标为「不拆」推进。
                        </Text>
                      </View>
                      <GlassButton
                        theme={theme}
                        variant="success"
                        size="sm"
                        label="标为不拆"
                        disabled={applying}
                        onPress={() => void handleMarkReviewed(true, 'AI分析仅本人开发，直接用原需求单')}
                      />
                    </View>
                  )}

                  {/* Proposed Subtask Cards */}
                  {items.map((it, idx) => {
                    const rm = splitRoleMeta(it.role);
                    const showCollab = isReqMode || canYX;
                    const warnCycle = stats.cycleSet.has(idx);
                    const warnUnassigned = Boolean(
                      it.createYunxiao && canYX && it.ownerScope === 'other' && !String(it.assigneeId || '').trim(),
                    );
                    const assigneeObj = members.find(m => m.id === it.assigneeId);
                    const assigneeLbl =
                      assigneeObj?.name ||
                      it.assigneeName ||
                      (it.ownerScope === 'self' ? proposal?.currentUserName || '自己（我）' : '选择负责人…');
                    const depLbl =
                      it.dependsOnIndex >= 0 && it.dependsOnIndex < items.length
                        ? formatSplitDepOptionLabel(items[it.dependsOnIndex], it.dependsOnIndex, isReqMode)
                        : '可并行';
                    const yxPrev = yxPreviewState[idx] || { open: false, tab: 'preview' as const };
                    const isCustomYx = Boolean(String(it.yunxiaoDescription || '').trim());
                    const effectiveYxMd = getEffectiveYunxiaoSubtaskDesc(task, it);

                    return (
                      <GlassSurface
                        key={idx}
                        theme={theme}
                        strong
                        radius={RADIUS.lg}
                        style={it.locked ? { borderColor: theme.accent } : undefined}
                      >
                        <View style={styles.cardInner}>
                          {/* Item Top Bar */}
                          <View style={styles.rowBetween}>
                            <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6, flex: 1 }}>
                              <View style={[styles.idxBadge, { backgroundColor: theme.accentSoft }]}>
                                <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '700' }}>
                                  #{idx + 1}
                                </Text>
                              </View>
                              {isReqMode && (
                                <Pressable
                                  onPress={() => setPicker({ kind: 'role', idx })}
                                  style={[styles.selChip, { backgroundColor: theme.sub, borderColor: theme.border }]}
                                >
                                  <Text style={{ color: theme.text1, fontSize: 11.5, fontWeight: '600' }}>
                                    {rm.label} ▾
                                  </Text>
                                </Pressable>
                              )}
                            </View>
                            <View style={{ flexDirection: 'row', alignItems: 'center', gap: 4 }}>
                              <Pressable
                                onPress={() => updateItem(idx, { locked: !it.locked })}
                                style={[
                                  styles.iconPill,
                                  {
                                    backgroundColor: it.locked ? theme.accentSoft : theme.sub,
                                    borderColor: it.locked ? theme.accent : theme.border,
                                  },
                                ]}
                                hitSlop={4}
                              >
                                <Ionicons
                                  name={it.locked ? 'lock-closed' : 'lock-open-outline'}
                                  size={13}
                                  color={it.locked ? theme.accent : theme.text3}
                                />
                              </Pressable>
                              {items.length > 1 && (
                                <>
                                  <Pressable
                                    disabled={idx === 0}
                                    onPress={() => moveItem(idx, -1)}
                                    style={[styles.iconPill, { backgroundColor: theme.sub, borderColor: theme.border, opacity: idx === 0 ? 0.35 : 1 }]}
                                    hitSlop={4}
                                  >
                                    <Ionicons name="arrow-up" size={13} color={theme.text2} />
                                  </Pressable>
                                  <Pressable
                                    disabled={idx === items.length - 1}
                                    onPress={() => moveItem(idx, 1)}
                                    style={[styles.iconPill, { backgroundColor: theme.sub, borderColor: theme.border, opacity: idx === items.length - 1 ? 0.35 : 1 }]}
                                    hitSlop={4}
                                  >
                                    <Ionicons name="arrow-down" size={13} color={theme.text2} />
                                  </Pressable>
                                </>
                              )}
                              <Pressable
                                onPress={() => deleteItem(idx)}
                                style={[styles.iconPill, { backgroundColor: theme.errSoft, borderColor: theme.errBorder }]}
                                hitSlop={4}
                              >
                                <Ionicons name="trash-outline" size={13} color={theme.err} />
                              </Pressable>
                            </View>
                          </View>

                          {/* Editable Title */}
                          <TextInput
                            style={[styles.titleInput, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
                            value={it.title}
                            onChangeText={v => updateItem(idx, { title: v })}
                            placeholder="子任务标题"
                            placeholderTextColor={theme.text3}
                          />

                          {/* Collab Controls: Assignee, Category, Dependency, Toggles */}
                          {showCollab && (
                            <View style={{ gap: 7 }}>
                              <View style={styles.chipWrap}>
                                <Pressable
                                  onPress={() => {
                                    setMemberSearch('');
                                    setPicker({ kind: 'assignee', idx });
                                  }}
                                  style={[
                                    styles.selChip,
                                    {
                                      backgroundColor: warnUnassigned ? theme.warnSoft : theme.sub,
                                      borderColor: warnUnassigned ? theme.warn : theme.border,
                                    },
                                  ]}
                                >
                                  <Ionicons
                                    name="person-outline"
                                    size={12}
                                    color={warnUnassigned ? theme.warn : theme.accent}
                                  />
                                  <Text
                                    style={{
                                      color: warnUnassigned ? theme.warn : theme.text1,
                                      fontSize: 12,
                                      fontWeight: '600',
                                    }}
                                  >
                                    {assigneeLbl}  ▾
                                  </Text>
                                </Pressable>

                                {canYX && it.createYunxiao && (
                                  <Pressable
                                    onPress={() =>
                                      updateItem(idx, {
                                        workitemCategory: it.workitemCategory === 'Req' ? 'Task' : 'Req',
                                        workitemTypeId: '',
                                        workitemTypeName: '',
                                      })
                                    }
                                    style={[styles.selChip, { backgroundColor: theme.sub, borderColor: theme.border }]}
                                  >
                                    <Text style={{ color: theme.text2, fontSize: 12 }}>
                                      {(it.workitemCategory || 'Task') === 'Req' ? '子需求 (Req)' : '任务 (Task)'}
                                    </Text>
                                  </Pressable>
                                )}

                                <Pressable
                                  onPress={() => setPicker({ kind: 'dep', idx })}
                                  style={[
                                    styles.selChip,
                                    {
                                      backgroundColor: warnCycle ? theme.errSoft : theme.sub,
                                      borderColor: warnCycle ? theme.err : theme.border,
                                    },
                                  ]}
                                >
                                  <Ionicons name="link-outline" size={12} color={warnCycle ? theme.err : theme.text3} />
                                  <Text
                                    style={{ color: warnCycle ? theme.err : theme.text2, fontSize: 12 }}
                                    numberOfLines={1}
                                  >
                                    {depLbl}
                                  </Text>
                                </Pressable>
                              </View>

                              <View style={{ flexDirection: 'row', gap: 10 }}>
                                {canYX && (
                                  <Pressable
                                    onPress={() => updateItem(idx, { createYunxiao: !it.createYunxiao })}
                                    style={styles.checkRow}
                                  >
                                    <Ionicons
                                      name={it.createYunxiao ? 'checkbox' : 'square-outline'}
                                      size={16}
                                      color={it.createYunxiao ? theme.accent : theme.text3}
                                    />
                                    <Text style={{ color: theme.text2, fontSize: 12 }}>建云效子单</Text>
                                  </Pressable>
                                )}
                                <Pressable
                                  onPress={() => updateItem(idx, { createLocalTask: !it.createLocalTask })}
                                  style={styles.checkRow}
                                >
                                  <Ionicons
                                    name={it.createLocalTask ? 'checkbox' : 'square-outline'}
                                    size={16}
                                    color={it.createLocalTask ? theme.accent : theme.text3}
                                  />
                                  <Text style={{ color: theme.text2, fontSize: 12 }}>进我的待办</Text>
                                </Pressable>
                              </View>
                            </View>
                          )}

                          {it.rationale ? (
                            <Text style={{ color: theme.text3, fontSize: 11.5, lineHeight: 16 }}>
                              依据：{it.rationale}
                            </Text>
                          ) : null}
                          {it.warning ? (
                            <Text style={{ color: theme.warn, fontSize: 11.5 }}>⚠ {it.warning}</Text>
                          ) : null}
                          {warnCycle && (
                            <Text style={{ color: theme.err, fontSize: 11.5 }}>
                              ⚠ 检测到循环依赖，提交时会自动断开环路
                            </Text>
                          )}

                          {/* Editable Description & Acceptance */}
                          <View style={{ gap: 4 }}>
                            <Text style={[styles.lbl, { color: theme.text3 }]}>具体内容</Text>
                            <TextInput
                              style={[
                                styles.descInput,
                                { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 },
                              ]}
                              value={it.description}
                              onChangeText={v => updateItem(idx, { description: v })}
                              multiline
                              placeholder="简明写清楚要做什么、需要对齐的接口或数据点"
                              placeholderTextColor={theme.text3}
                            />
                          </View>

                          <View style={{ gap: 4 }}>
                            <Text style={[styles.lbl, { color: theme.text3 }]}>验收要点（可选）</Text>
                            <TextInput
                              style={[
                                styles.accInput,
                                { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 },
                              ]}
                              value={it.acceptance || ''}
                              onChangeText={v => updateItem(idx, { acceptance: v })}
                              multiline
                              placeholder="完成后怎么核对"
                              placeholderTextColor={theme.text3}
                            />
                          </View>

                          {/* Preview / Edit Final Yunxiao Description */}
                          {canYX && it.createYunxiao && (
                            <View style={{ gap: 7, marginTop: 2 }}>
                              <View style={styles.rowBetween}>
                                <Pressable
                                  onPress={() =>
                                    setYxPreviewState(prev => ({
                                      ...prev,
                                      [idx]: { open: !yxPrev.open, tab: yxPrev.tab },
                                    }))
                                  }
                                  style={{ flexDirection: 'row', alignItems: 'center', gap: 5 }}
                                >
                                  <Ionicons
                                    name={yxPrev.open ? 'chevron-down' : 'chevron-forward'}
                                    size={13}
                                    color={theme.accent}
                                  />
                                  <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '600' }}>
                                    {yxPrev.open ? '收起云效最终描述' : '预览 / 修改云效最终描述'}
                                  </Text>
                                </Pressable>
                                {isCustomYx && (
                                  <View style={{ flexDirection: 'row', alignItems: 'center', gap: 8 }}>
                                    <Text style={{ color: theme.accent, fontSize: 11, fontWeight: '700' }}>已自定义</Text>
                                    <Pressable onPress={() => updateItem(idx, { yunxiaoDescription: '' })} hitSlop={6}>
                                      <Text style={{ color: theme.text3, fontSize: 11.5 }}>恢复同步</Text>
                                    </Pressable>
                                  </View>
                                )}
                              </View>

                              {yxPrev.open && (
                                <View
                                  style={[
                                    styles.yxPanel,
                                    { backgroundColor: theme.codeBlockBg, borderColor: theme.border },
                                  ]}
                                >
                                  <View style={[styles.yxHead, { borderBottomColor: theme.border }]}>
                                    <Text style={{ color: theme.text3, fontSize: 11, flex: 1 }} numberOfLines={1}>
                                      负责人：{assigneeLbl}
                                    </Text>
                                    <View style={[styles.yxTabTrack, { backgroundColor: theme.sub }]}>
                                      <Pressable
                                        onPress={() =>
                                          setYxPreviewState(prev => ({
                                            ...prev,
                                            [idx]: { open: true, tab: 'preview' },
                                          }))
                                        }
                                        style={[
                                          styles.yxTabBtn,
                                          yxPrev.tab === 'preview' && { backgroundColor: theme.accentSoft },
                                        ]}
                                      >
                                        <Text
                                          style={{
                                            color: yxPrev.tab === 'preview' ? theme.accent : theme.text3,
                                            fontSize: 11,
                                            fontWeight: '700',
                                          }}
                                        >
                                          渲染预览
                                        </Text>
                                      </Pressable>
                                      <Pressable
                                        onPress={() =>
                                          setYxPreviewState(prev => ({
                                            ...prev,
                                            [idx]: { open: true, tab: 'edit' },
                                          }))
                                        }
                                        style={[
                                          styles.yxTabBtn,
                                          yxPrev.tab === 'edit' && { backgroundColor: theme.accentSoft },
                                        ]}
                                      >
                                        <Text
                                          style={{
                                            color: yxPrev.tab === 'edit' ? theme.accent : theme.text3,
                                            fontSize: 11,
                                            fontWeight: '700',
                                          }}
                                        >
                                          编辑原文
                                        </Text>
                                      </Pressable>
                                    </View>
                                  </View>

                                  {yxPrev.tab === 'edit' ? (
                                    <TextInput
                                      style={[
                                        styles.yxEditor,
                                        { color: theme.codeBlockText },
                                      ]}
                                      value={effectiveYxMd}
                                      onChangeText={val => {
                                        const defMd = buildDefaultYunxiaoSubtaskDesc(task, it);
                                        updateItem(idx, {
                                          yunxiaoDescription: val.trim() === defMd.trim() ? '' : val,
                                        });
                                      }}
                                      multiline
                                      placeholder="直接编辑同步到云效任务单的 Markdown 正文"
                                      placeholderTextColor={theme.text3}
                                    />
                                  ) : (
                                    <View style={{ padding: 10 }}>
                                      <MarkdownView theme={theme} content={effectiveYxMd} compact taskId={task.id} />
                                    </View>
                                  )}
                                </View>
                              )}
                            </View>
                          )}
                        </View>
                      </GlassSurface>
                    );
                  })}
                </>
              )}
            </ScrollView>

            {/* Pinned Footer Bar (solid surface prevents scrolled cards bleeding underneath) */}
            <View
              style={[
                styles.footer,
                {
                  borderTopColor: theme.border,
                  backgroundColor: theme.bg,
                  paddingBottom: Math.max(insets.bottom, 16) + 8,
                },
              ]}
            >
              {stats.summaryHint ? (
                <Text
                  style={{
                    color: stats.unassignedOtherCount > 0 || stats.hasCycle ? theme.warn : theme.text3,
                    fontSize: 11.5,
                    marginBottom: 8,
                  }}
                  numberOfLines={1}
                >
                  {stats.summaryHint}
                </Text>
              ) : null}
              <View style={styles.footerBtns}>
                <GlassButton
                  theme={theme}
                  variant="glass"
                  size="sm"
                  icon="add"
                  label="子任务"
                  disabled={loading || applying}
                  onPress={addEmptyItem}
                />
                {existingChildren.length === 0 && (
                  <GlassButton
                    theme={theme}
                    variant="glass"
                    size="sm"
                    label={task.splitReviewed ? '取消不拆' : '不拆'}
                    disabled={loading || applying}
                    onPress={() =>
                      void handleMarkReviewed(
                        !task.splitReviewed,
                        task.splitReviewed ? '' : '评估后无需拆子单，直接用原需求单',
                      )
                    }
                  />
                )}
                <GlassButton
                  theme={theme}
                  variant="primary"
                  size="sm"
                  icon="checkmark-done-outline"
                  label={
                    applying
                      ? '建单中…'
                      : stats.yxPlanCount > 0
                        ? `拆分建单 (${stats.validCount})`
                        : `确认拆分 (${stats.validCount})`
                  }
                  disabled={loading || applying || stats.validCount === 0}
                  onPress={() => void handleApplySplit()}
                  style={{ flex: 1 }}
                />
              </View>
            </View>
          </KeyboardAvoidingView>

          {/* Picker BottomSheet for Role / Assignee / Dependency */}
          <BottomSheet
            visible={picker !== null}
            title={
              picker?.kind === 'role'
                ? '选择职能角色'
                : picker?.kind === 'assignee'
                  ? '选择负责人'
                  : '选择前置依赖'
            }
            theme={theme}
            onClose={() => setPicker(null)}
          >
            {picker?.kind === 'role' && (
              <ScrollView style={{ maxHeight: 340 }}>
                <View style={{ gap: 8, paddingBottom: 12 }}>
                  {SPLIT_ROLE_OPTIONS.map(r => {
                    const active = items[picker.idx]?.role === r.value;
                    return (
                      <Pressable
                        key={r.value}
                        onPress={() => {
                          const savedA = proposal?.savedRoleAssignees?.[r.value];
                          const nextOwner = r.owner;
                          updateItem(picker.idx, {
                            role: r.value,
                            roleLabel: r.label,
                            ownerScope: nextOwner,
                            assigneeId:
                              nextOwner === 'self'
                                ? proposal?.currentUserId || ''
                                : savedA?.id || '',
                            assigneeName:
                              nextOwner === 'self'
                                ? proposal?.currentUserName || ''
                                : savedA?.name || '',
                            createLocalTask: nextOwner === 'self',
                          });
                          setPicker(null);
                        }}
                        style={[
                          styles.pickRow,
                          {
                            backgroundColor: active ? theme.accentSoft : theme.sub,
                            borderColor: active ? theme.accent : theme.border,
                          },
                        ]}
                      >
                        <Text style={{ color: active ? theme.accent : theme.text1, fontSize: 14, fontWeight: '600' }}>
                          {r.label}
                        </Text>
                        {active && <Ionicons name="checkmark" size={16} color={theme.accent} />}
                      </Pressable>
                    );
                  })}
                </View>
              </ScrollView>
            )}

            {picker?.kind === 'assignee' && (
              <View style={{ gap: 10 }}>
                <TextInput
                  style={[styles.smInput, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
                  value={memberSearch}
                  onChangeText={setMemberSearch}
                  placeholder="搜索云效项目成员姓名…"
                  placeholderTextColor={theme.text3}
                />
                <ScrollView style={{ maxHeight: 320 }} keyboardShouldPersistTaps="handled">
                  <View style={{ gap: 7, paddingBottom: 12 }}>
                    <Pressable
                      onPress={() => {
                        updateItem(picker.idx, {
                          assigneeId: proposal?.currentUserId || '',
                          assigneeName: proposal?.currentUserName || '',
                          ownerScope: 'self',
                          createLocalTask: true,
                        });
                        setPicker(null);
                      }}
                      style={[styles.pickRow, { backgroundColor: theme.sub, borderColor: theme.border }]}
                    >
                      <Text style={{ color: theme.text1, fontSize: 14, fontWeight: '600' }}>
                        {proposal?.currentUserName ? `${proposal.currentUserName}（我）` : '默认自己'}
                      </Text>
                    </Pressable>
                    {filteredMembers.map(m => {
                      const active = items[picker.idx]?.assigneeId === m.id;
                      const isMe = m.id === proposal?.currentUserId || m.role === '我';
                      return (
                        <Pressable
                          key={m.id}
                          onPress={() => {
                            updateItem(picker.idx, {
                              assigneeId: m.id,
                              assigneeName: m.name,
                              ownerScope: isMe ? 'self' : 'other',
                              createLocalTask: isMe,
                            });
                            setPicker(null);
                          }}
                          style={[
                            styles.pickRow,
                            {
                              backgroundColor: active ? theme.accentSoft : theme.sub,
                              borderColor: active ? theme.accent : theme.border,
                            },
                          ]}
                        >
                          <Text style={{ color: active ? theme.accent : theme.text1, fontSize: 14, fontWeight: '600' }}>
                            {m.name}
                            {isMe ? '（我）' : ''}
                          </Text>
                          {active && <Ionicons name="checkmark" size={16} color={theme.accent} />}
                        </Pressable>
                      );
                    })}
                  </View>
                </ScrollView>
              </View>
            )}

            {picker?.kind === 'dep' && (
              <ScrollView style={{ maxHeight: 340 }}>
                <View style={{ gap: 7, paddingBottom: 12 }}>
                  <Pressable
                    onPress={() => {
                      updateItem(picker.idx, { dependsOnIndex: -1 });
                      setPicker(null);
                    }}
                    style={[
                      styles.pickRow,
                      {
                        backgroundColor: items[picker.idx]?.dependsOnIndex < 0 ? theme.accentSoft : theme.sub,
                        borderColor: items[picker.idx]?.dependsOnIndex < 0 ? theme.accent : theme.border,
                      },
                    ]}
                  >
                    <Text style={{ color: theme.text1, fontSize: 13.5, fontWeight: '600' }}>可并行（无前置依赖）</Text>
                  </Pressable>
                  {items.map((otherIt, j) => {
                    if (j === picker.idx) return null;
                    const active = items[picker.idx]?.dependsOnIndex === j;
                    return (
                      <Pressable
                        key={j}
                        onPress={() => {
                          updateItem(picker.idx, { dependsOnIndex: j });
                          setPicker(null);
                        }}
                        style={[
                          styles.pickRow,
                          {
                            backgroundColor: active ? theme.accentSoft : theme.sub,
                            borderColor: active ? theme.accent : theme.border,
                          },
                        ]}
                      >
                        <Text style={{ color: active ? theme.accent : theme.text1, fontSize: 13.5, flex: 1 }}>
                          {formatSplitDepOptionLabel(otherIt, j, isReqMode)}
                        </Text>
                        {active && <Ionicons name="checkmark" size={16} color={theme.accent} />}
                      </Pressable>
                    );
                  })}
                </View>
              </ScrollView>
            )}
          </BottomSheet>
        </SafeAreaView>
      </LiquidBackdrop>
    </Modal>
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
  backBtn: {
    width: 34,
    height: 34,
    borderRadius: 17,
    borderWidth: StyleSheet.hairlineWidth,
    alignItems: 'center',
    justifyContent: 'center',
  },
  headerTitle: { fontSize: 16, fontWeight: '700' },
  modeBarWrap: {
    paddingHorizontal: 14,
    paddingTop: 10,
    paddingBottom: 9,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  modeTrack: {
    flexDirection: 'row',
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
    padding: 3,
    gap: 3,
  },
  modeBtn: {
    flex: 1,
    paddingVertical: 7,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
    alignItems: 'center',
    justifyContent: 'center',
  },
  scrollBody: { paddingHorizontal: 14, paddingTop: 8, paddingBottom: 24, gap: 11 },
  infoStrip: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingHorizontal: 11,
    paddingVertical: 8,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
  },
  cardInner: { padding: 13, gap: 10 },
  rowBetween: { flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between', gap: 8 },
  lbl: { fontSize: 11.5, fontWeight: '600' },
  chipWrap: { flexDirection: 'row', flexWrap: 'wrap', gap: 6 },
  selChip: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 10,
    paddingVertical: 5.5,
    borderRadius: RADIUS.pill,
    borderWidth: 1,
  },
  miniTag: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    paddingHorizontal: 8,
    paddingVertical: 4,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  collapseRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 7,
    paddingHorizontal: 11,
    paddingVertical: 8,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
  },
  collapsedComposerBar: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 7,
    paddingHorizontal: 12,
    paddingVertical: 10,
    borderRadius: RADIUS.lg,
    borderWidth: StyleSheet.hairlineWidth,
  },
  subPanel: {
    padding: 10,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    gap: 8,
  },
  smInput: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.sm,
    paddingHorizontal: 10,
    height: 36,
    fontSize: 12.5,
  },
  promptInput: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.md,
    paddingHorizontal: 11,
    paddingVertical: 9,
    minHeight: 58,
    maxHeight: 130,
    fontSize: 13,
    textAlignVertical: 'top',
  },
  smallAction: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 9,
    paddingVertical: 6,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  loadingBox: { padding: 24, alignItems: 'center', justifyContent: 'center' },
  emptyBox: {
    padding: 18,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    borderStyle: 'dashed',
  },
  idxBadge: {
    paddingHorizontal: 7,
    paddingVertical: 3,
    borderRadius: RADIUS.pill,
  },
  iconPill: {
    width: 28,
    height: 28,
    borderRadius: 14,
    borderWidth: StyleSheet.hairlineWidth,
    alignItems: 'center',
    justifyContent: 'center',
  },
  titleInput: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.sm,
    paddingHorizontal: 10,
    paddingVertical: 8.5,
    fontSize: 14.5,
    fontWeight: '700',
  },
  checkRow: { flexDirection: 'row', alignItems: 'center', gap: 5 },
  descInput: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.sm,
    paddingHorizontal: 10,
    paddingVertical: 8,
    minHeight: 64,
    maxHeight: 160,
    fontSize: 13,
    lineHeight: 19,
    textAlignVertical: 'top',
  },
  accInput: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.sm,
    paddingHorizontal: 10,
    paddingVertical: 7,
    minHeight: 42,
    maxHeight: 110,
    fontSize: 12.5,
    lineHeight: 18,
    textAlignVertical: 'top',
  },
  yxPanel: {
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    overflow: 'hidden',
  },
  yxHead: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 8,
    paddingHorizontal: 10,
    paddingVertical: 6,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  yxTabTrack: {
    flexDirection: 'row',
    borderRadius: RADIUS.pill,
    padding: 2,
    gap: 2,
  },
  yxTabBtn: {
    paddingHorizontal: 8,
    paddingVertical: 3,
    borderRadius: RADIUS.pill,
  },
  yxEditor: {
    padding: 10,
    minHeight: 110,
    maxHeight: 240,
    fontSize: 12.5,
    lineHeight: 18.5,
    textAlignVertical: 'top',
    fontFamily: Platform.select({ ios: 'Menlo', android: 'monospace', default: 'monospace' }),
  },
  footer: {
    paddingHorizontal: 14,
    paddingTop: 9,
    paddingBottom: Platform.OS === 'ios' ? 14 : 10,
    borderTopWidth: StyleSheet.hairlineWidth,
  },
  footerBtns: { flexDirection: 'row', alignItems: 'center', gap: 8 },
  pickRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    paddingHorizontal: 13,
    paddingVertical: 11,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
  },
});
