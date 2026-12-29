import React, { useEffect, useMemo, useRef, useState } from 'react';
import {
  ActivityIndicator,
  Alert,
  Keyboard,
  KeyboardAvoidingView,
  Linking,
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
import { GlassBlurLayer, GlassButton, GlassSpinner, GlassSurface, GlassSwitch, GlassTopSheen, LiquidBackdrop } from './LiquidGlass';
import { BottomSheet } from './BottomSheet';
import { ElapsedText } from './ElapsedText';
import { MarkdownView } from './MarkdownView';
import { SplitRolesSheet } from './SplitRolesSheet';
import { SplitMembersSheet } from './SplitMembersSheet';
import { OverlayPortal } from '../context/OverlayPortalContext';
import { usePreviewActions } from '../context/PreviewContext';
import { pickCompressedScreenshot } from '../utils/media';
import {
  SPLIT_ROLE_OPTIONS,
  buildDefaultYunxiaoSubtaskDesc,
  collectSplitRepoCandidates,
  computeSplitFooterStats,
  formatSplitDepOptionLabel,
  fuzzyMatchMemberScore,
  getEffectiveYunxiaoSubtaskDesc,
  getSplitModelsForStation,
  getSplitSubAgentsForStation,
  getSplitTypesForCat,
  hasSplitSubConstraint,
  isSplitHostStation,
  isSplitTypeSubCompatible,
  normalizeApplySplitItems,
  normalizeProposalItems,
  normalizeSplitRoleOptions,
  resolveSplitTypeForCat,
  splitRoleMeta,
  splitRoleToneColor,
  splitStationSupportsEffort,
} from '../utils/splitHelpers';
import { RADIUS, type ThemePalette } from '../theme';
import type {
  ApplyTaskSplitResult,
  MobileStationOption,
  MobileTaskDetail,
  RepoEntry,
  SplitClarificationItem,
  SplitClarificationReport,
  SplitJob,
  SplitJobSummary,
  SplitMemberProfile,
  SplitRefFile,
  SplitRoleConfig,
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
  yunxiaoProjectId: string;
  defaultSprintId: string;
  mergedTaskIds: string[];
  jobUpdatedAt?: string;
}

// Per-task in-memory draft cache (mirrors desktop S.splitDrafts), bounded to 30 entries (LRU)
const MAX_SPLIT_DRAFTS = 30;
const SPLIT_DRAFTS = new Map<string, TaskSplitDraft>();

function putSplitDraft(taskId: string, draft: TaskSplitDraft): void {
  if (SPLIT_DRAFTS.has(taskId)) {
    SPLIT_DRAFTS.delete(taskId);
  } else if (SPLIT_DRAFTS.size >= MAX_SPLIT_DRAFTS) {
    const oldest = SPLIT_DRAFTS.keys().next().value;
    if (oldest !== undefined) SPLIT_DRAFTS.delete(oldest);
  }
  SPLIT_DRAFTS.set(taskId, draft);
}

function mergeJobProposal(
  prev: SubtaskSplitProposal | null,
  jobProp: SubtaskSplitProposal,
): SubtaskSplitProposal {
  if (!prev) return jobProp;
  return {
    ...prev,
    ...jobProp,
    // Always replace per-run fields so omitted omitempty fields never leak from previous rounds.
    rationale: jobProp.rationale || '',
    warnings: Array.isArray(jobProp.warnings) ? jobProp.warnings : [],
    clarification: jobProp.clarification ?? null,
    codeInspected: Boolean(jobProp.codeInspected),
    inspectedRepos: Array.isArray(jobProp.inspectedRepos) ? jobProp.inspectedRepos : [],
    members: jobProp.members?.length ? jobProp.members : prev.members,
    yunxiaoProjects: jobProp.yunxiaoProjects?.length ? jobProp.yunxiaoProjects : prev.yunxiaoProjects,
    workitemTypes: jobProp.workitemTypes?.length ? jobProp.workitemTypes : prev.workitemTypes,
    sprints: jobProp.sprints?.length ? jobProp.sprints : prev.sprints,
    defaultSprintId: jobProp.defaultSprintId || prev.defaultSprintId,
    versions: jobProp.versions?.length ? jobProp.versions : prev.versions,
    splitRoles: prev.splitRoles?.length ? prev.splitRoles : jobProp.splitRoles,
    splitMemberProfiles: Array.isArray(prev.splitMemberProfiles)
      ? prev.splitMemberProfiles
      : jobProp.splitMemberProfiles,
    savedRoleAssignees:
      jobProp.savedRoleAssignees && Object.keys(jobProp.savedRoleAssignees).length > 0
        ? jobProp.savedRoleAssignees
        : prev.savedRoleAssignees,
    autoRefFiles: jobProp.autoRefFiles?.length ? jobProp.autoRefFiles : prev.autoRefFiles,
    yunxiaoProjectId: jobProp.yunxiaoProjectId || prev.yunxiaoProjectId,
    yunxiaoProjectName: jobProp.yunxiaoProjectName || prev.yunxiaoProjectName,
    canCreateYunxiao: jobProp.canCreateYunxiao ?? prev.canCreateYunxiao,
  };
}

export interface TaskSplitModalProps {
  visible: boolean;
  theme: ThemePalette;
  task: MobileTaskDetail | null;
  stations: MobileStationOption[];
  repos: RepoEntry[];
  splitRoles?: SplitRoleConfig[];
  onSplitRolesUpdated?: (roles: SplitRoleConfig[]) => void;
  splitMemberProfiles?: SplitMemberProfile[];
  onSplitMemberProfilesUpdated?: (profiles: SplitMemberProfile[]) => void;
  activeJob?: SplitJobSummary | null;
  onJobsUpdated?: (jobs: SplitJobSummary[]) => void;
  onNextTask?: () => void;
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
  | { kind: 'dep'; idx: number }
  | { kind: 'category'; idx: number }
  | { kind: 'workitemType'; idx: number }
  | { kind: 'sprint'; idx: number }
  | { kind: 'extra'; idx: number }
  | { kind: 'sprint_all' }
  | { kind: 'project' }
  | { kind: 'manage_roles' }
  | { kind: 'manage_members' }
  | { kind: 'handoff' }
  | { kind: 'more_actions' };

function formatSprintBadge(status?: string): string {
  const s = String(status || '').toUpperCase();
  if (s === 'DOING') return '进行中';
  if (s === 'TODO') return '未开始';
  if (s === 'DONE' || s === 'ARCHIVED') return '已结束';
  return '';
}

export function TaskSplitModal(props: TaskSplitModalProps) {
  if (!props.visible || !props.task) return null;
  return <TaskSplitModalInner key={props.task.id} {...props} task={props.task} />;
}

function TaskSplitModalInner({
  visible,
  theme,
  task,
  stations,
  repos,
  splitRoles: propSplitRoles,
  onSplitRolesUpdated,
  splitMemberProfiles: propMemberProfiles,
  onSplitMemberProfilesUpdated,
  activeJob = null,
  onJobsUpdated,
  onNextTask,
  callRpc,
  onClose,
  onApplied,
  onReviewedChanged,
}: Omit<TaskSplitModalProps, 'task'> & { task: MobileTaskDetail }) {
  const [mode, setMode] = useState<'requirement' | 'steps'>('requirement');
  const [proposal, setProposal] = useState<SubtaskSplitProposal | null>(null);
  const insets = useSafeAreaInsets();
  const { openImagePreview, openFilePreview } = usePreviewActions();
  const [items, setItems] = useState<SubtaskSplitItem[]>([]);
  const [extraPrompt, setExtraPrompt] = useState('');
  const [lockedRoles, setLockedRoles] = useState<string[]>([]);
  const propSplitRolesRef = useRef(propSplitRoles);
  propSplitRolesRef.current = propSplitRoles;
  const [inspectCode, setInspectCode] = useState(false);
  const [codeInspectMode, setCodeInspectMode] = useState<'' | 'auto' | 'repos'>('');
  const [repoPaths, setRepoPaths] = useState<string[]>([]);
  const [repoPickerOpen, setRepoPickerOpen] = useState(false);
  const [repoSearch, setRepoSearch] = useState('');
  const [station, setStation] = useState('');
  const [subAgent, setSubAgent] = useState('');
  const [model, setModel] = useState('');
  const [effort, setEffort] = useState('');
  const [configOpen, setConfigOpen] = useState(false);
  const [engineOpen, setEngineOpen] = useState(false);
  const [rulesOpen, setRulesOpen] = useState(false);
  const [composerExpanded, setComposerExpanded] = useState(true);
  const [clarifyCollapsed, setClarifyCollapsed] = useState(false);
  const [clarifySyncOpen, setClarifySyncOpen] = useState(false);
  const [clarifySyncTarget, setClarifySyncTarget] = useState<'yunxiao' | 'dingtalk'>('yunxiao');
  const [clarifySyncMode, setClarifySyncMode] = useState<'ask' | 'confirm'>('ask');
  const [clarifySyncDraft, setClarifySyncDraft] = useState('');
  const [clarifySyncSending, setClarifySyncSending] = useState(false);
  const [projectRuleKey, setProjectRuleKey] = useState('');
  const [projectRulesDraft, setProjectRulesDraft] = useState('');
  const [yunxiaoProjectId, setYunxiaoProjectId] = useState('');
  const [defaultSprintId, setDefaultSprintId] = useState('');
  const [mergedTaskIds, setMergedTaskIds] = useState<string[]>([]);
  const [cancelling, setCancelling] = useState(false);
  const jobUpdatedAtRef = useRef('');
  const [origDescOpen, setOrigDescOpen] = useState(false);
  const [files, setFiles] = useState<SplitRefFile[]>([]);
  const [removedFilePaths, setRemovedFilePaths] = useState<string[]>([]);
  const [history, setHistory] = useState<SplitRoundSnapshot[]>([]);

  const [preparing, setPreparing] = useState(false);
  const [loading, setLoading] = useState(false);
  const [applying, setApplying] = useState(false);
  const [syncingYunxiao, setSyncingYunxiao] = useState(false);
  const [savingRules, setSavingRules] = useState(false);
  const [uploadingImg, setUploadingImg] = useState(false);
  const [uploadingItemAttIdx, setUploadingItemAttIdx] = useState<number | null>(null);
  const [bannerMsg, setBannerMsg] = useState('');

  // Per-item Yunxiao preview panel open/tab state (with optional live draft text so clearing never snaps back)
  const [yxPreviewState, setYxPreviewState] = useState<Record<number, { open: boolean; tab: 'preview' | 'edit'; draftText?: string }>>({});
  // Per-item Markdown preview/edit toggle for description & acceptance (defaults to preview when non-empty)
  const [fieldMdMode, setFieldMdMode] = useState<Record<string, 'preview' | 'edit'>>({});
  const draftSyncTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const scrollTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const scrollViewRef = useRef<ScrollView | null>(null);
  const [keyboardVisible, setKeyboardVisible] = useState(false);
  const [picker, setPicker] = useState<PickerState>(null);
  const [handoffAssigneeId, setHandoffAssigneeId] = useState('');
  const [handoffAssigneeName, setHandoffAssigneeName] = useState('');
  const [handoffSearch, setHandoffSearch] = useState('');
  const [handoffNote, setHandoffNote] = useState('');
  const [handoffSourceKeys, setHandoffSourceKeys] = useState<string[]>([]);
  const [handoffPreview, setHandoffPreview] = useState(false);
  const [memberSearch, setMemberSearch] = useState('');

  const seqRef = useRef(0);
  const prevJobStatusRef = useRef<{ taskId: string; status: string }>({ taskId: '', status: '' });
  const cancelPendingDraftSync = () => {
    if (draftSyncTimerRef.current) {
      clearTimeout(draftSyncTimerRef.current);
      draftSyncTimerRef.current = null;
    }
  };
  useEffect(() => {
    return () => {
      if (draftSyncTimerRef.current) {
        clearTimeout(draftSyncTimerRef.current);
        draftSyncTimerRef.current = null;
      }
      if (scrollTimerRef.current) {
        clearTimeout(scrollTimerRef.current);
        scrollTimerRef.current = null;
      }
    };
  }, []);
  useEffect(() => {
    const showEv = Platform.OS === 'ios' ? 'keyboardWillShow' : 'keyboardDidShow';
    const hideEv = Platform.OS === 'ios' ? 'keyboardWillHide' : 'keyboardDidHide';
    const sub1 = Keyboard.addListener(showEv, () => setKeyboardVisible(true));
    const sub2 = Keyboard.addListener(hideEv, () => setKeyboardVisible(false));
    return () => {
      sub1.remove();
      sub2.remove();
      cancelPendingDraftSync();
    };
  }, []);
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
    if (!visible || !task) {
      prevJobStatusRef.current = { taskId: '', status: '' };
      return;
    }
    const seq = ++seqRef.current;
    setBannerMsg('');
    setPicker(null);
    setRepoPickerOpen(false);
    setOrigDescOpen(false);
    setConfigOpen(false);
    setEngineOpen(false);
    setRulesOpen(false);
    setRepoSearch('');
    setMemberSearch('');
    setLoading(false);
    setYxPreviewState({});
    setFieldMdMode({});
    cancelPendingDraftSync();
    requestAnimationFrame(() => scrollViewRef.current?.scrollTo({ y: 0, animated: false }));

    const saved = SPLIT_DRAFTS.get(task.id);
    if (saved) {
      setMode(saved.mode);
      setProposal(saved.proposal);
      setItems(saved.items);
      setExtraPrompt(saved.extraPrompt);
      const curValidIds = new Set(
        normalizeSplitRoleOptions(
          propSplitRolesRef.current?.length ? propSplitRolesRef.current : saved.proposal?.splitRoles,
        ).map(r => r.value),
      );
      setLockedRoles(saved.lockedRoles.filter(id => curValidIds.has(String(id).toLowerCase())));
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
      setYunxiaoProjectId(saved.yunxiaoProjectId || '');
      setDefaultSprintId(saved.defaultSprintId || '');
      setMergedTaskIds(Array.isArray(saved.mergedTaskIds) ? saved.mergedTaskIds : []);
      jobUpdatedAtRef.current = saved.jobUpdatedAt || '';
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
      setCodeInspectMode(task.repoPath ? 'repos' : '');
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
      setYunxiaoProjectId('');
      setDefaultSprintId('');
      setMergedTaskIds([]);
      jobUpdatedAtRef.current = '';
      setComposerExpanded(true);
    }

    // Hydrate from backend split job if one exists for this task
    void callRpc<{ job?: SplitJob | null }>('mobile.getSplitJob', { taskId: task.id })
      .then(res => {
        if (seqRef.current !== seq || !res?.job) return;
        const job = res.job;
        if (job.proposal) {
          setProposal(prev => mergeJobProposal(prev, job.proposal!));
          if (job.proposal.yunxiaoProjectId) setYunxiaoProjectId(job.proposal.yunxiaoProjectId);
          if (job.proposal.defaultSprintId && !saved?.defaultSprintId) {
            setDefaultSprintId(job.proposal.defaultSprintId);
          }
        }
        const savedRound = saved?.history?.length || 0;
        const jobRound = job.round || job.history?.length || 0;
        const jobUpdatedChanged = Boolean(job.updatedAt && job.updatedAt !== (saved?.jobUpdatedAt || ''));
        const shouldHydrateItems = !saved || saved.items.length === 0 || jobRound > savedRound || jobUpdatedChanged;
        if (job.updatedAt) jobUpdatedAtRef.current = job.updatedAt;
        const optMerged = Array.isArray((job.options as { mergedTaskIds?: unknown } | undefined)?.mergedTaskIds)
          ? ((job.options as { mergedTaskIds?: unknown[] }).mergedTaskIds || []).map(x => String(x || '')).filter(id => id && id !== task.id)
          : [];
        const sumMerged = Array.isArray(job.mergedTasks)
          ? job.mergedTasks.map(m => m.id).filter(id => id && id !== task.id)
          : (Array.isArray(job.proposal?.mergedTasks) ? job.proposal!.mergedTasks!.map(m => m.id).filter(id => id && id !== task.id) : []);
        const nextMerged = optMerged.length > 0 ? optMerged : sumMerged;
        if (shouldHydrateItems || (!saved?.mergedTaskIds?.length && nextMerged.length > 0)) {
          setMergedTaskIds(nextMerged);
        }
        const jobRoleOpts = normalizeSplitRoleOptions(
          propSplitRolesRef.current?.length ? propSplitRolesRef.current : job.proposal?.splitRoles,
        );
        if (shouldHydrateItems && Array.isArray(job.draftItems) && job.draftItems.length > 0) {
          const norm = normalizeProposalItems(
            {
              ...(job.proposal || { taskId: task.id, items: [] }),
              items: job.draftItems,
            },
            jobRoleOpts,
          );
          setItems(norm);
          setYxPreviewState({});
          setFieldMdMode({});
          setComposerExpanded(false);
        } else if (shouldHydrateItems && job.proposal?.clarification?.draftHeld) {
          setItems([]);
          setComposerExpanded(false);
        }
        if (shouldHydrateItems && Array.isArray(job.history) && job.history.length > 0) {
          setHistory(
            job.history.map(h => ({
              round: h.round,
              prompt: h.prompt || '',
              proposal: (h.proposal || job.proposal || { taskId: task.id, items: [] }) as SubtaskSplitProposal,
              items: normalizeProposalItems(
                {
                  ...(h.proposal || job.proposal || { taskId: task.id, items: [] }),
                  items: h.items || [],
                },
                jobRoleOpts,
              ),
            })),
          );
        }
        if (job.error) setBannerMsg(job.error);
        else if (job.notice) setBannerMsg(job.notice);
      })
      .catch(() => {});

    setPreparing(true);
    void callRpc<SubtaskSplitProposal>(
      'mobile.prepareTaskSplit',
      { taskId: task.id, mode: saved?.mode || '', yunxiaoProjectId: saved?.yunxiaoProjectId || '' },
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
                inspectedRepos: prev.inspectedRepos,
              }
            : prep,
        );
        if (prep.yunxiaoProjectId) setYunxiaoProjectId(prep.yunxiaoProjectId);
        if (prep.defaultSprintId && !saved?.defaultSprintId) {
          setDefaultSprintId(prep.defaultSprintId);
        }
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

  const saveCurrentDraft = () => {
    if (!task) return;
    putSplitDraft(task.id, {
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
      yunxiaoProjectId,
      defaultSprintId,
      mergedTaskIds,
      jobUpdatedAt: jobUpdatedAtRef.current || undefined,
    });
  };

  // Persist draft in memory whenever modal closes
  const handleClose = (skipDraftSave = false) => {
    cancelPendingDraftSync();
    if (!skipDraftSave) {
      saveCurrentDraft();
    }
    seqRef.current++;
    setLoading(false);
    setPreparing(false);
    onClose();
  };

  const isJobRunning = Boolean(
    activeJob &&
      (activeJob.status === 'queued' ||
        activeJob.status === 'preparing' ||
        activeJob.status === 'analyzing' ||
        activeJob.status === 'applying'),
  );
  const effectiveLoading = loading || isJobRunning;

  // Sync live updates ONLY when backend split job transitions from running -> terminal
  useEffect(() => {
    if (!visible || !task) return;
    const prev = prevJobStatusRef.current;
    const curStatus = activeJob?.status || '';
    const sameTask = prev.taskId === task.id;
    const wasRunning =
      sameTask &&
      (prev.status === 'queued' ||
        prev.status === 'preparing' ||
        prev.status === 'analyzing' ||
        prev.status === 'applying');
    prevJobStatusRef.current = { taskId: task.id, status: curStatus };

    const isTerminal =
      curStatus === 'ready' ||
      curStatus === 'failed' ||
      curStatus === 'cancelled' ||
      curStatus === 'done';
    if (!wasRunning || !isTerminal) return;

    let cancelled = false;
    const targetTaskId = task.id;
    void callRpc<{ job?: SplitJob | null }>('mobile.getSplitJob', { taskId: targetTaskId })
      .then(res => {
        if (cancelled) return;
        const job = res?.job;
        if (!job || job.taskId !== targetTaskId) return;
        if (job.updatedAt) jobUpdatedAtRef.current = job.updatedAt;
        const optMerged = Array.isArray((job.options as { mergedTaskIds?: unknown } | undefined)?.mergedTaskIds)
          ? ((job.options as { mergedTaskIds?: unknown[] }).mergedTaskIds || []).map(x => String(x || '')).filter(id => id && id !== targetTaskId)
          : [];
        const sumMerged = Array.isArray(job.mergedTasks)
          ? job.mergedTasks.map(m => m.id).filter(id => id && id !== targetTaskId)
          : (Array.isArray(job.proposal?.mergedTasks) ? job.proposal!.mergedTasks!.map(m => m.id).filter(id => id && id !== targetTaskId) : []);
        setMergedTaskIds(optMerged.length > 0 ? optMerged : sumMerged);
        if (job.proposal) {
          setProposal(prevProp => mergeJobProposal(prevProp, job.proposal!));
          if (job.proposal.yunxiaoProjectId) setYunxiaoProjectId(job.proposal.yunxiaoProjectId);
          if (job.proposal.defaultSprintId) setDefaultSprintId(cur => cur || job.proposal!.defaultSprintId || '');
        }
        const jobRoleOpts = normalizeSplitRoleOptions(
          propSplitRolesRef.current?.length ? propSplitRolesRef.current : job.proposal?.splitRoles,
        );
        if (Array.isArray(job.draftItems) && job.draftItems.length > 0) {
          const norm = normalizeProposalItems(
            {
              ...(job.proposal || { taskId: targetTaskId, items: [] }),
              items: job.draftItems,
            },
            jobRoleOpts,
          );
          setItems(norm);
          setYxPreviewState({});
          setFieldMdMode({});
          setComposerExpanded(false);
        } else if (job.proposal?.clarification?.draftHeld) {
          setItems([]);
          setComposerExpanded(false);
        }
        if (Array.isArray(job.history) && job.history.length > 0) {
          setHistory(
            job.history.map(h => ({
              round: h.round,
              prompt: h.prompt || '',
              proposal: (h.proposal || job.proposal || { taskId: targetTaskId, items: [] }) as SubtaskSplitProposal,
              items: normalizeProposalItems(
                {
                  ...(h.proposal || job.proposal || { taskId: targetTaskId, items: [] }),
                  items: h.items || [],
                },
                jobRoleOpts,
              ),
            })),
          );
        }
        if (job.error) setBannerMsg(job.error);
        else if (job.notice) setBannerMsg(job.notice);
        else setBannerMsg('');
        setLoading(false);
      })
      .catch(() => {
        if (!cancelled) setLoading(false);
      });

    return () => {
      cancelled = true;
    };
  }, [visible, task?.id, activeJob?.status, activeJob?.updatedAt]);

  const handleSelectYunxiaoProject = async (nextProjectId: string) => {
    if (!task) return;
    const seq = ++seqRef.current;
    setYunxiaoProjectId(nextProjectId);
    setPicker(null);
    setPreparing(true);
    try {
      const prep = await callRpc<SubtaskSplitProposal>(
        'mobile.prepareTaskSplit',
        { taskId: task.id, mode, yunxiaoProjectId: nextProjectId },
        { timeoutMs: 30_000 },
      );
      if (seqRef.current !== seq) return;
      if (prep) {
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
                inspectedRepos: prev.inspectedRepos,
              }
            : prep,
        );
        if (prep.projectRuleKey) setProjectRuleKey(prep.projectRuleKey);
        if (typeof prep.projectSplitRules === 'string') {
          setProjectRulesDraft(prep.projectSplitRules);
        }
        const nextSpId = prep.defaultSprintId || '';
        const nextSpObj = (prep.sprints || []).find(s => s.id === nextSpId);
        setDefaultSprintId(nextSpId);
        setItems(prev => {
          const next = prev.map(it => {
            const cat = it.workitemCategory === 'Req' ? 'Req' : it.workitemCategory === 'Bug' ? 'Bug' : 'Task';
            const wt = resolveSplitTypeForCat(prep, cat);
            return {
              ...it,
              yunxiaoProjectId: prep.yunxiaoProjectId || nextProjectId,
              workitemTypeId: wt.id,
              workitemTypeName: wt.name,
              sprintId: nextSpId,
              sprintName: nextSpObj?.name || '',
              versionIds: [],
            };
          });
          scheduleMobileDraftSync(next);
          return next;
        });
      }
    } catch (e) {
      if (seqRef.current === seq) {
        setBannerMsg(`切换云效项目失败：${e instanceof Error ? e.message : String(e)}`);
      }
    } finally {
      if (seqRef.current === seq) setPreparing(false);
    }
  };

  const isReqMode = mode === 'requirement';
  const canYX = Boolean(proposal?.canCreateYunxiao);
  const members: TaskMemberOption[] = Array.isArray(proposal?.members) ? proposal!.members : [];
  const sprints = Array.isArray(proposal?.sprints) ? proposal!.sprints : [];
  const versions = Array.isArray(proposal?.versions) ? proposal!.versions : [];
  const effectiveDefaultSprintId = defaultSprintId || proposal?.defaultSprintId || '';
  const defaultSprintObj = sprints.find(s => s.id === effectiveDefaultSprintId);
  const activeRoleOptions = useMemo(
    () =>
      normalizeSplitRoleOptions(
        propSplitRoles && propSplitRoles.length > 0 ? propSplitRoles : proposal?.splitRoles,
      ),
    [propSplitRoles, proposal?.splitRoles],
  );
  const activeMemberProfiles = useMemo(
    () =>
      (Array.isArray(propMemberProfiles)
        ? propMemberProfiles
        : proposal?.splitMemberProfiles || []
      ).filter(p => p && (p.name || p.id)),
    [propMemberProfiles, proposal?.splitMemberProfiles],
  );
  const existingChildren = Array.isArray(task?.splitChildren) ? task!.splitChildren! : [];
  const isSplitChild = Boolean(
    task?.isSplitChild ||
      (Array.isArray(task?.fields) &&
        task.fields.some(
          f => (f?.k === '父需求' || f?.k === '拆分自') && String(f?.v || '').trim().length > 0,
        )),
  );
  const isNonYxTask = task.source !== 'yunxiao';

  // Keep lockedRoles & cached drafts pruned whenever activeRoleOptions changes (e.g., deleted on Desktop)
  useEffect(() => {
    const validIds = new Set(activeRoleOptions.map(r => r.value));
    setLockedRoles(prev => {
      const next = prev.filter(id => validIds.has(String(id).toLowerCase()));
      return next.length === prev.length ? prev : next;
    });
    SPLIT_DRAFTS.forEach(d => {
      if (d && Array.isArray(d.lockedRoles)) {
        d.lockedRoles = d.lockedRoles.filter(id => validIds.has(String(id).toLowerCase()));
      }
    });
  }, [activeRoleOptions]);

  const savedDefaults = useMemo(
    () =>
      proposal?.savedRoleAssignees
        ? Object.entries(proposal.savedRoleAssignees)
            .filter(([, v]) => v && (v.name || v.id))
            .sort(([a], [b]) => {
              const ia = activeRoleOptions.findIndex(r => r.value === a);
              const ib = activeRoleOptions.findIndex(r => r.value === b);
              return (ia < 0 ? 99 : ia) - (ib < 0 ? 99 : ib);
            })
        : [],
    [proposal?.savedRoleAssignees, activeRoleOptions],
  );
  const stats = useMemo(() => computeSplitFooterStats(items, canYX), [items, canYX]);
  const hasResults = items.length > 0;
  const lockedItemCount = items.filter(it => it.locked).length;
  const isSelfOnlyProposal =
    isReqMode &&
    hasResults &&
    items.every(it => (it.ownerScope || splitRoleMeta(it.role, activeRoleOptions).owner) === 'self');
  const isSingleColleagueProposal =
    isReqMode &&
    task.source === 'yunxiao' &&
    items.length === 1 &&
    (items[0].ownerScope || splitRoleMeta(items[0].role, activeRoleOptions).owner) === 'other' &&
    Boolean(String(items[0].assigneeName || items[0].assigneeId || '').trim());
  const singleColleagueId = isSingleColleagueProposal ? String(items[0].assigneeId || '') : '';
  const singleColleagueName = isSingleColleagueProposal
    ? String(items[0].assigneeName || items[0].assigneeId || '')
    : '';

  const handoffCandidates = useMemo(() => {
    const curUID = String(proposal?.currentUserId || '').trim().toLowerCase();
    const curUName = String(proposal?.currentUserName || '').trim().toLowerCase();
    const yxById = new Map<string, { id: string; name: string; role?: string }>();
    const yxByName = new Map<string, { id: string; name: string; role?: string }>();
    for (const m of members) {
      const mid = String(m?.id || '').trim();
      const mnm = String(m?.name || '').trim();
      if (mid) yxById.set(mid.toLowerCase(), m);
      if (mnm && !yxByName.has(mnm.toLowerCase())) yxByName.set(mnm.toLowerCase(), m);
    }
    const profiles = Array.isArray(propMemberProfiles) && propMemberProfiles.length > 0
      ? propMemberProfiles
      : Array.isArray(proposal?.splitMemberProfiles)
        ? proposal!.splitMemberProfiles!
        : [];
    const out: { id: string; name: string; hint: string; scope: 'profile' | 'project' | 'org'; isProfile: boolean }[] = [];
    const seen = new Set<string>();
    const add = (id: string, name: string, hint: string, scope: 'profile' | 'project' | 'org') => {
      const cid = id.trim();
      const cnm = name.trim();
      if (!cid && !cnm) return;
      if ((curUID && cid.toLowerCase() === curUID) || (curUName && cnm.toLowerCase() === curUName)) return;
      const key = (cid || `name:${cnm}`).toLowerCase();
      const nameKey = cnm ? `name:${cnm.toLowerCase()}` : '';
      if (seen.has(key) || (nameKey && seen.has(nameKey))) return;
      seen.add(key);
      if (nameKey) seen.add(nameKey);
      const cleanHint = hint.trim();
      out.push({
        id: cid,
        name: cnm || cid,
        hint: cleanHint === '本项目成员' || cleanHint === '组织成员' ? '' : cleanHint,
        scope,
        isProfile: scope === 'profile',
      });
    };
    for (const mp of profiles) {
      const mid = String(mp?.id || '').trim();
      const mnm = String(mp?.name || '').trim();
      const yxMatch = (mid ? yxById.get(mid.toLowerCase()) : undefined) || (mnm ? yxByName.get(mnm.toLowerCase()) : undefined);
      add(yxMatch?.id || mid, yxMatch?.name || mnm, String(mp?.responsibility || ''), 'profile');
    }
    for (const m of members) {
      const role = String(m?.role || '').trim();
      add(String(m?.id || ''), String(m?.name || ''), role, role === '组织成员' ? 'org' : 'project');
    }
    return out;
  }, [members, proposal, propMemberProfiles]);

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

  const configNeedsRepoWarn = Boolean(hasRepos && inspectCode && !codeInspectReady);
  const configSummary = (() => {
    const parts: string[] = [];
    if (isReqMode) {
      if (lockedRoles.length > 0) {
        const names = lockedRoles
          .slice(0, 2)
          .map(rk => splitRoleMeta(rk, activeRoleOptions).label);
        parts.push(
          `锁定 ${names.join('、')}${lockedRoles.length > 2 ? ` +${lockedRoles.length - 2}` : ''}`,
        );
      } else {
        parts.push(`${activeRoleOptions.length} 端`);
      }
    }
    parts.push(engineSummary);
    if (hasRepos && inspectCode) {
      parts.push(
        codeInspectMode === 'auto'
          ? '查代码·自动'
          : selectedRepoNames.length > 0
            ? `查代码 ${selectedRepoNames.length} 仓`
            : '查代码·待选仓',
      );
    }
    if (isReqMode && activeMemberProfiles.length > 0) {
      parts.push(`成员 ${activeMemberProfiles.length}`);
    }
    if (projectRulesDraft.trim()) {
      parts.push('含规则');
    }
    if (isReqMode && savedDefaults.length > 0) {
      parts.push(`默认负责 ${savedDefaults.length}`);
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

  const origAttachCandidates = useMemo<SplitRefFile[]>(() => {
    const out: SplitRefFile[] = [];
    const seen = new Set<string>();
    const add = (item: Partial<SplitRefFile> & { storedPath?: string }) => {
      const p = String(item.storedPath || '').trim();
      if (!p) return;
      const key = p.replace(/\\/g, '/').toLowerCase();
      if (seen.has(key)) return;
      seen.add(key);
      const name = String(item.name || '').trim() || p.replace(/\\/g, '/').split('/').pop() || '附件';
      const isImg =
        typeof item.isImage === 'boolean'
          ? item.isImage
          : /\.(?:png|jpe?g|webp|gif|bmp)$/i.test(name) || /\.(?:png|jpe?g|webp|gif|bmp)$/i.test(p);
      out.push({
        id: item.id || '',
        name,
        storedPath: p,
        isImage: isImg,
        source: item.source || 'orig',
      });
    };
    for (const af of proposal?.autoRefFiles || []) add(af);
    for (const f of files || []) add(f);
    for (const a of task?.attachments || []) {
      add({
        id: a.id,
        name: a.name,
        storedPath: a.storedPath || a.path || '',
        isImage:
          /^image\//i.test(a.mimeType || '') ||
          /\.(?:png|jpe?g|webp|gif|bmp)$/i.test(a.name || a.storedPath || a.path || ''),
        source: 'attachment',
      });
    }
    for (const m of task?.sourceMedia || []) {
      add({
        id: m.id,
        name: m.name,
        storedPath: m.localPath || '',
        isImage:
          m.kind === 'image' ||
          /^image\//i.test(m.mimeType || '') ||
          /\.(?:png|jpe?g|webp|gif|bmp)$/i.test(m.name || m.localPath || ''),
        source: 'remote',
      });
    }
    return out;
  }, [proposal?.autoRefFiles, files, task?.attachments, task?.sourceMedia]);

  const appendItemAttachments = (idx: number, incoming: SplitRefFile[]) => {
    if (!incoming.length) return;
    setItems(prev => {
      const next = prev.map((it, i) => {
        if (i !== idx) return it;
        const cur = Array.isArray(it.attachments) ? [...it.attachments] : [];
        const seen = new Set(cur.map(a => String(a.storedPath || '').replace(/\\/g, '/').toLowerCase()));
        for (const a of incoming) {
          if (cur.length >= 12) break;
          const p = String(a.storedPath || '').trim();
          if (!p) continue;
          const k = p.replace(/\\/g, '/').toLowerCase();
          if (seen.has(k)) continue;
          seen.add(k);
          cur.push({
            id: a.id || '',
            name: a.name || p.replace(/\\/g, '/').split('/').pop() || '附件',
            storedPath: p,
            isImage: Boolean(a.isImage),
            source: a.source || 'orig',
          });
        }
        return { ...it, attachments: cur };
      });
      scheduleMobileDraftSync(next);
      return next;
    });
  };

  const removeItemAttachment = (idx: number, attIdx: number) => {
    setItems(prev => {
      const next = prev.map((it, i) => {
        if (i !== idx) return it;
        const cur = Array.isArray(it.attachments) ? it.attachments : [];
        return { ...it, attachments: cur.filter((_, j) => j !== attIdx) };
      });
      scheduleMobileDraftSync(next);
      return next;
    });
  };

  const handleAttachItemPhoto = async (idx: number) => {
    const curCount = Array.isArray(items[idx]?.attachments) ? items[idx].attachments!.length : 0;
    if (curCount >= 12) {
      Alert.alert('数量上限', '单条子单最多附加 12 个图片或文件');
      return;
    }
    setUploadingItemAttIdx(idx);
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
        appendItemAttachments(idx, [
          {
            id: att.id || '',
            name: att.name || img.name,
            storedPath: att.storedPath,
            isImage: true,
            source: 'upload',
          },
        ]);
        Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
      }
    } catch (e) {
      Alert.alert('上传图片失败', e instanceof Error ? e.message : String(e));
    } finally {
      setUploadingItemAttIdx(null);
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

  const handleOpenManageRoles = () => {
    setPicker({ kind: 'manage_roles' });
  };

  const handleSaveSplitRoles = async (cleaned: SplitRoleConfig[]) => {
    try {
      const res = await callRpc<{ splitRoles?: SplitRoleConfig[] }>('mobile.saveSplitRoles', {
        roles: cleaned,
      });
      const saved = Array.isArray(res?.splitRoles) && res.splitRoles.length > 0 ? res.splitRoles : cleaned;
      const validIds = new Set(saved.map(r => String(r.id || '').toLowerCase()));
      setProposal(prev => (prev ? { ...prev, splitRoles: saved } : prev));
      onSplitRolesUpdated?.(saved);
      // Mirror backend pruning locally so member profiles stay immediately consistent
      const prunedProfiles = activeMemberProfiles
        .map(p => ({
          ...p,
          roles: (p.roles || []).filter(rk => validIds.has(String(rk).toLowerCase())),
        }))
        .filter(p => (p.name || p.id) && (p.responsibility || p.roles.length > 0));
      setProposal(prev => (prev ? { ...prev, splitMemberProfiles: prunedProfiles } : prev));
      onSplitMemberProfilesUpdated?.(prunedProfiles);
      setLockedRoles(prev => prev.filter(id => validIds.has(String(id).toLowerCase())));
      SPLIT_DRAFTS.forEach(d => {
        if (d && Array.isArray(d.lockedRoles)) {
          d.lockedRoles = d.lockedRoles.filter(id => validIds.has(String(id).toLowerCase()));
        }
      });
      setPicker(null);
      Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
    } catch (err) {
      Alert.alert('保存失败', err instanceof Error ? err.message : String(err));
    }
  };

  const handleOpenManageMembers = () => {
    setPicker({ kind: 'manage_members' });
  };

  const handleSaveMemberProfiles = async (cleaned: SplitMemberProfile[]) => {
    try {
      const res = await callRpc<{ splitMemberProfiles?: SplitMemberProfile[] }>(
        'mobile.saveSplitMemberProfiles',
        { profiles: cleaned },
      );
      const saved = Array.isArray(res?.splitMemberProfiles) ? res.splitMemberProfiles : cleaned;
      setProposal(prev => (prev ? { ...prev, splitMemberProfiles: saved } : prev));
      onSplitMemberProfilesUpdated?.(saved);
      setPicker(null);
      Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
    } catch (err) {
      Alert.alert('保存失败', err instanceof Error ? err.message : String(err));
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

  const buildClarificationText = (clar: SplitClarificationReport | null | undefined, syncMode: 'ask' | 'confirm') => {
    const cItems = Array.isArray(clar?.items) ? clar.items : [];
    const lines: string[] = [];
    if (syncMode === 'confirm') {
      const activeCItems = cItems.filter(it => it && !it.ignored);
      const resolved = activeCItems.filter(it => it.resolved || String(it.answer || '').trim());
      const pick = resolved.length ? resolved : activeCItems;
      lines.push('需求关键口径已确认，同步记录如下，后续按此拆解推进：', '');
      pick.forEach((it, idx) => {
        const ans = String(it.answer || '').trim() || String(it.defaultAssumption || '').trim() || '按默认方案推进';
        lines.push(`${idx + 1}. **${String(it.question || '').trim()}** → ${ans}`);
      });
      return lines.join('\n');
    }
    const activeCItems = cItems.filter(it => it && !it.ignored);
    const open = activeCItems.filter(it => !it.resolved && !String(it.answer || '').trim());
    const pick = open.length ? open : activeCItems;
    lines.push('看了一下这个需求，拆解开工前有几处口径需要先确认下：', '');
    pick.forEach((it, idx) => {
      const extras: string[] = [];
      if (String(it.impact || '').trim()) extras.push(`影响：${String(it.impact).trim()}`);
      if (String(it.defaultAssumption || '').trim()) extras.push(`默认方案：${String(it.defaultAssumption).trim()}`);
      lines.push(`${idx + 1}. **${String(it.question || '').trim()}**${extras.length ? `（${extras.join('；')}）` : ''}`);
    });
    lines.push('', '方便确认下预期吗？如果按默认方案推进，我这边就直接按这个口径拆解开工。');
    return lines.join('\n');
  };

  const updateClarificationItem = (idx: number, patch: Partial<SplitClarificationItem>) => {
    setProposal(prev => {
      if (!prev?.clarification?.items || !prev.clarification.items[idx]) return prev;
      const nextItems = prev.clarification.items.map((it, i) => (i === idx ? { ...it, ...patch } : it));
      const nextClar: SplitClarificationReport = { ...prev.clarification, items: nextItems };
      scheduleMobileDraftSync(items, nextClar);
      return { ...prev, clarification: nextClar };
    });
  };

  const handleSendClarificationSync = async () => {
    if (!task) return;
    const content = clarifySyncDraft.trim();
    if (!content) {
      Alert.alert('提示', '请先填写要同步的澄清内容');
      return;
    }
    const itemIds = (proposal?.clarification?.items || [])
      .filter(it => it && !it.ignored && (clarifySyncMode === 'confirm' || (!it.resolved && !String(it.answer || '').trim())))
      .map(it => it.id)
      .filter(Boolean);
    setClarifySyncSending(true);
    try {
      const res = await callRpc<{ clarification?: SplitClarificationReport; job?: SplitJob }>('mobile.syncSplitClarification', {
        taskId: task.id,
        target: clarifySyncTarget,
        mode: clarifySyncMode,
        content,
        itemIds,
      });
      const nextClar = res?.clarification || res?.job?.proposal?.clarification || null;
      if (nextClar) {
        setProposal(prev => (prev ? { ...prev, clarification: nextClar } : prev));
      }
      setClarifySyncOpen(false);
      Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
      Alert.alert('已同步', clarifySyncTarget === 'dingtalk' ? '已发送需求澄清到钉钉' : '已发布需求澄清评论到云效');
    } catch (e) {
      Alert.alert('同步失败', e instanceof Error ? e.message : String(e));
    } finally {
      setClarifySyncSending(false);
    }
  };

  const runSplit = async (
    useAi: boolean,
    freshReset = false,
    extraOpts?: {
      analyzeOnly?: boolean;
      ignoreAmbiguityBlock?: boolean;
      clarifications?: SplitClarificationItem[];
    },
  ) => {
    if (useAi && inspectCode && hasRepos && !codeInspectReady) {
      setConfigOpen(true);
      setRepoPickerOpen(true);
      Alert.alert('请选择查证仓库', '开启「读代码查证」时，请选择「AI 自动识别」或至少勾选 1 个本地代码仓库。');
      return;
    }
    const analyzeOnly = Boolean(extraOpts?.analyzeOnly);
    const ignoreAmbiguityBlock = Boolean(extraOpts?.ignoreAmbiguityBlock);
    const clarifications = Array.isArray(extraOpts?.clarifications)
      ? extraOpts.clarifications
      : !freshReset && Array.isArray(proposal?.clarification?.items)
        ? proposal!.clarification!.items!
        : [];
    setClarifySyncOpen(false);
    const seq = ++seqRef.current;
    setLoading(true);
    setBannerMsg('');
    setRepoPickerOpen(false);
    prevJobStatusRef.current = { taskId: task.id, status: 'queued' };
    if (freshReset) {
      SPLIT_DRAFTS.delete(task.id);
      jobUpdatedAtRef.current = '';
      setItems([]);
      setHistory([]);
      setProposal(prev => (prev ? { ...prev, items: [], rationale: '', warnings: [], clarification: null } : prev));
    }
    Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light).catch(() => {});

    const usedPrompt = extraPrompt.trim();
    const revisionHistory = !freshReset
      ? history.slice(-6).map(h => ({
          round: h.round,
          prompt: h.prompt || '',
          rationale: h.proposal?.rationale || '',
          itemSummaries: (h.items || [])
            .slice(0, 6)
            .map(it => `[${it.roleLabel || splitRoleMeta(it.role, activeRoleOptions).label}] ${it.title || ''}`),
        }))
      : [];

    try {
      const res = await callRpc<{ job?: SplitJob; jobs?: SplitJobSummary[] }>(
        'mobile.startSplitJob',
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
          yunxiaoProjectId: yunxiaoProjectId || proposal?.yunxiaoProjectId || '',
          mergedTaskIds: mergedTaskIds.filter(id => id && id !== task.id),
          mergedTaskIdsExplicit: true,
          analyzeOnly,
          ignoreAmbiguityBlock,
          clarifications,
        },
        { timeoutMs: 30_000 },
      );
      if (res && 'jobs' in res && onJobsUpdated) {
        onJobsUpdated(Array.isArray(res.jobs) ? res.jobs : []);
      }
      if (seqRef.current === seq) {
        if (res?.job && (res.job.status === 'ready' || res.job.status === 'failed')) {
          const job = res.job;
          if (job.proposal) setProposal(prev => mergeJobProposal(prev, job.proposal!));
          if (Array.isArray(job.draftItems) && job.draftItems.length > 0) {
            setItems(
              normalizeProposalItems(
                {
                  ...(job.proposal || { taskId: task.id, items: [] }),
                  items: job.draftItems,
                },
                activeRoleOptions,
              ),
            );
            setYxPreviewState({});
            setFieldMdMode({});
            setComposerExpanded(false);
          } else if (job.proposal?.clarification?.draftHeld) {
            setItems([]);
            setComposerExpanded(false);
          }
          if (Array.isArray(job.history) && job.history.length > 0) {
            setHistory(
              job.history.map(h => ({
                round: h.round,
                prompt: h.prompt || '',
                proposal: h.proposal || job.proposal || { taskId: task.id, items: [] },
                items: normalizeProposalItems(
                  {
                    ...(h.proposal || job.proposal || { taskId: task.id, items: [] }),
                    items: h.items || [],
                  },
                  activeRoleOptions,
                ),
              })),
            );
          }
          if (job.error) setBannerMsg(job.error);
          else if (job.notice) setBannerMsg(job.notice);
          if (job.status === 'ready') {
            setExtraPrompt('');
          }
        }
        setLoading(false);
      }
    } catch (e) {
      if (seqRef.current === seq) {
        setLoading(false);
        Alert.alert('启动拆单失败', e instanceof Error ? e.message : String(e));
      }
    }
  };

  const handleCancelJob = async () => {
    if (!task || cancelling) return;
    seqRef.current++;
    setCancelling(true);
    try {
      const res = await callRpc<{ job?: SplitJob; jobs?: SplitJobSummary[] }>('mobile.cancelSplitJob', { taskId: task.id });
      if (res && 'jobs' in res && onJobsUpdated) {
        onJobsUpdated(Array.isArray(res.jobs) ? res.jobs : []);
      }
      if (res?.job) {
        const job = res.job;
        if (job.updatedAt) jobUpdatedAtRef.current = job.updatedAt;
        if (job.proposal) setProposal(prev => mergeJobProposal(prev, job.proposal!));
        if (Array.isArray(job.draftItems) && job.draftItems.length > 0) {
          setItems(
            normalizeProposalItems(
              { ...(job.proposal || { taskId: task.id, items: [] }), items: job.draftItems },
              activeRoleOptions,
            ),
          );
        }
        if (job.notice) setBannerMsg(job.notice);
        else if (job.error) setBannerMsg(job.error);
      }
      setLoading(false);
    } catch (e) {
      Alert.alert('停止失败', e instanceof Error ? e.message : String(e));
    } finally {
      setCancelling(false);
    }
  };

  const handleMarkReviewed = async (reviewed: boolean, note = '') => {
    cancelPendingDraftSync();
    setApplying(true);
    try {
      await callRpc(
        'mobile.setTaskSplitReviewed',
        { taskId: task.id, reviewed, note },
        { idempotent: true },
      );
      Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
      onReviewedChanged();
      if (reviewed) {
        SPLIT_DRAFTS.delete(task.id);
        if (onNextTask) {
          seqRef.current++;
          setLoading(false);
          setPreparing(false);
          onNextTask();
        } else {
          handleClose(true);
        }
      } else {
        handleClose();
      }
    } catch (e) {
      Alert.alert('操作失败', e instanceof Error ? e.message : String(e));
    } finally {
      setApplying(false);
    }
  };

  const getHandoffCommentSources = () => {
    const sources: Array<{ key: string; label: string; text: string; defaultOn: boolean }> = [];
    const list = items.filter(
      it => it && (String(it.title || '').trim() || String(it.description || '').trim() || String(it.yunxiaoDescription || '').trim()),
    );
    const stripSelfRefLines = (txt: string) =>
      String(txt || '')
        .replace(/^\s*[-*]\s*\*{0,2}关联原单\*{0,2}[：:].*$/gim, '')
        .replace(/^\s*[-*]\s*\*{0,2}指派依据.*$/gim, '')
        .replace(/\n{3,}/g, '\n\n')
        .trim();

    if (list.length === 1) {
      const it = list[0];
      const yxDesc = stripSelfRefLines(it.yunxiaoDescription || '');
      let text = '';
      if (yxDesc) {
        text = yxDesc;
      } else {
        const parts: string[] = [];
        const desc = String(it.description || '').trim();
        const acc = String(it.acceptance || '').trim();
        if (desc) parts.push(`### 任务说明\n${desc}`);
        if (acc) parts.push(`### 验收标准\n${acc}`);
        text = parts.join('\n\n');
      }
      if (text) {
        sources.push({ key: 'task_desc', label: '任务说明与验收', text, defaultOn: true });
      }
    } else if (list.length > 1) {
      const lines = list.map((it, i) => {
        const title = String(it.title || '').trim() || `要点 ${i + 1}`;
        const desc = String(it.description || '').trim();
        const acc = String(it.acceptance || '').trim();
        const parts = [`${i + 1}. **${title}**`];
        if (desc) parts.push(`   ${desc.replace(/\n+/g, '\n   ')}`);
        if (acc) parts.push(`   验收：${acc.replace(/\n+/g, '；')}`);
        return parts.join('\n');
      });
      sources.push({ key: 'task_desc', label: `任务要点 (${list.length})`, text: `### 任务要点\n${lines.join('\n')}`, defaultOn: true });
    }

    const clar = proposal?.clarification;
    const clarItems = Array.isArray(clar?.items) ? clar.items.filter(x => x && !x.ignored) : [];
    const resolvedClar = clarItems.filter(x => x.resolved || String(x.answer || '').trim());
    const pendingClar = clarItems.filter(x => !x.resolved && !String(x.answer || '').trim());
    if (resolvedClar.length > 0) {
      sources.push({
        key: 'clar_resolved',
        label: `已确认口径 (${resolvedClar.length})`,
        text: `### 已确认口径\n${resolvedClar
          .map(x => {
            const q = String(x.question || '').trim();
            const a = String(x.answer || x.defaultAssumption || '').trim();
            return a ? `- **${q}**：${a}` : `- ${q}`;
          })
          .join('\n')}`,
        defaultOn: true,
      });
    }
    const hasPrimary = sources.length > 0;
    if (pendingClar.length > 0) {
      sources.push({
        key: 'clar_pending',
        label: `待确认事项 (${pendingClar.length})`,
        text: `### 待确认事项\n${pendingClar
          .map(x => {
            const q = String(x.question || '').trim();
            const defA = String(x.defaultAssumption || '').trim();
            return defA ? `- ${q}（默认参考：${defA}）` : `- ${q}`;
          })
          .join('\n')}`,
        defaultOn: !hasPrimary,
      });
    }
    const clarSum = String(clar?.summary || '').trim();
    const rat = String(proposal?.rationale || '').trim();
    const analysisTxt = clarSum ? `### 需求预审结论\n${clarSum}` : (rat ? `### 需求分析\n${rat}` : '');
    if (analysisTxt) {
      sources.push({
        key: 'rationale',
        label: clarSum ? '预审结论' : '需求分析',
        text: analysisTxt,
        defaultOn: sources.every(s => !s.defaultOn),
      });
    }
    return sources;
  };

  const composeHandoffCommentFromKeys = (keys: string[]) => {
    const keySet = new Set(keys);
    return getHandoffCommentSources()
      .filter(s => keySet.has(s.key))
      .map(s => s.text)
      .join('\n\n')
      .trim();
  };

  const openHandoffSheet = () => {
    setHandoffSearch('');
    const sources = getHandoffCommentSources();
    const defKeys = sources.filter(s => s.defaultOn).map(s => s.key);
    setHandoffSourceKeys(defKeys);
    setHandoffPreview(false);
    setHandoffNote(sources.filter(s => s.defaultOn).map(s => s.text).join('\n\n').trim());
    if (isSingleColleagueProposal) {
      setHandoffAssigneeId(singleColleagueId);
      setHandoffAssigneeName(singleColleagueName);
    } else {
      setHandoffAssigneeId('');
      setHandoffAssigneeName('');
    }
    setPicker({ kind: 'handoff' });
  };

  const handleHandoffWithoutSplit = async (assigneeId: string, assigneeName: string, note = '') => {
    const asgId = assigneeId.trim();
    const asgName = assigneeName.trim();
    if (!asgId && !asgName) {
      Alert.alert('请选择成员', '请先选择要转派的负责人');
      return;
    }
    cancelPendingDraftSync();
    setApplying(true);
    try {
      const res = await callRpc<{ warning?: string }>(
        'mobile.handoffTaskWithoutSplit',
        { taskId: task.id, assigneeId: asgId, assigneeName: asgName, note: note.trim() },
        { idempotent: true, timeoutMs: 25_000 },
      );
      setPicker(null);
      setHandoffNote('');
      Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
      onReviewedChanged();
      SPLIT_DRAFTS.delete(task.id);
      if (res?.warning) {
        Alert.alert('已转派', res.warning);
      } else {
        setBannerMsg(
          note.trim()
            ? `已转派给 ${asgName || asgId} 并同步发布云效评论`
            : `已转派给 ${asgName || asgId}`,
        );
      }
      if (onNextTask) {
        seqRef.current++;
        setLoading(false);
        setPreparing(false);
        onNextTask();
      } else {
        handleClose(true);
      }
    } catch (e) {
      Alert.alert('不拆并转派失败', e instanceof Error ? e.message : String(e));
    } finally {
      setApplying(false);
    }
  };

  const handleApplySplit = async () => {
    const validItems = normalizeApplySplitItems(items, proposal, yunxiaoProjectId);
    if (validItems.length === 0) {
      Alert.alert('无法提交', '请至少填写一个子任务标题');
      return;
    }
    cancelPendingDraftSync();
    setApplying(true);
    try {
      const cleanMergedIds = mergedTaskIds.filter(id => id && id !== task.id);
      const res = await callRpc<{ job?: SplitJob; jobs?: SplitJobSummary[] }>(
        'mobile.applySplitJob',
        { taskId: task.id, items: validItems, mergedTaskIds: cleanMergedIds },
        { idempotent: true, timeoutMs: 30_000 },
      );
      if (res && 'jobs' in res && onJobsUpdated) {
        onJobsUpdated(Array.isArray(res.jobs) ? res.jobs : []);
      }
      SPLIT_DRAFTS.delete(task.id);
      Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
      onApplied({ created: [], splitChildren: [], yunxiaoCreated: 0, yunxiaoFailed: 0 });
      seqRef.current++;
      if (onNextTask) {
        onNextTask();
      } else {
        setItems([]);
        setHistory([]);
        onClose();
      }
    } catch (e) {
      Alert.alert('提交建单失败', e instanceof Error ? e.message : String(e));
    } finally {
      setApplying(false);
    }
  };

  const scheduleMobileDraftSync = (
    nextItems: SubtaskSplitItem[],
    nextClarification?: SplitClarificationReport | null,
  ) => {
    if (!task || activeJob?.status !== 'ready') return;
    if (draftSyncTimerRef.current) clearTimeout(draftSyncTimerRef.current);
    const tid = task.id;
    const clarPayload = nextClarification !== undefined ? nextClarification : proposal?.clarification || null;
    draftSyncTimerRef.current = setTimeout(() => {
      draftSyncTimerRef.current = null;
      void callRpc<{ jobs?: SplitJobSummary[] }>('mobile.updateSplitJobDraft', {
        taskId: tid,
        patch: {
          mode,
          draftItems: nextItems,
          hasDraftItems: true,
          projectRuleKey,
          projectRulesDraft,
          ...(clarPayload ? { clarification: clarPayload, hasClarification: true } : nextItems.length === 0 ? { clarification: null, hasClarification: true } : {}),
        },
      })
        .then(r => {
          if (Array.isArray(r?.jobs)) onJobsUpdated?.(r.jobs);
        })
        .catch(() => {});
    }, 650);
  };

  const updateItem = (idx: number, patch: Partial<SubtaskSplitItem>) => {
    setItems(prev => {
      const next = prev.map((it, i) => (i === idx ? { ...it, ...patch } : it));
      scheduleMobileDraftSync(next);
      return next;
    });
  };

  const moveItem = (idx: number, dir: -1 | 1) => {
    const target = idx + dir;
    if (target < 0 || target >= items.length) return;
    setItems(prev => {
      const next = [...prev];
      const [moved] = next.splice(idx, 1);
      next.splice(target, 0, moved);
      const remapped = next.map(it => {
        if (it.dependsOnIndex === idx) return { ...it, dependsOnIndex: target };
        if (it.dependsOnIndex === target) return { ...it, dependsOnIndex: idx };
        return it;
      });
      scheduleMobileDraftSync(remapped);
      return remapped;
    });
    setYxPreviewState(prev => {
      const next = { ...prev };
      const a = prev[idx];
      const b = prev[target];
      if (b) next[idx] = b;
      else delete next[idx];
      if (a) next[target] = a;
      else delete next[target];
      return next;
    });
    setFieldMdMode(prev => {
      const next = { ...prev };
      for (const f of ['description', 'acceptance'] as const) {
        const ka = `${idx}:${f}`;
        const kb = `${target}:${f}`;
        const a = prev[ka];
        const b = prev[kb];
        if (b) next[ka] = b;
        else delete next[ka];
        if (a) next[kb] = a;
        else delete next[kb];
      }
      return next;
    });
  };

  const performDeleteItem = (idx: number) => {
    setItems(prev => {
      const next = prev.filter((_, i) => i !== idx);
      const remapped = next.map(it => {
        if (it.dependsOnIndex === idx) return { ...it, dependsOnIndex: -1 };
        if (it.dependsOnIndex > idx) return { ...it, dependsOnIndex: it.dependsOnIndex - 1 };
        return it;
      });
      scheduleMobileDraftSync(remapped);
      return remapped;
    });
    setYxPreviewState(prev => {
      const next: Record<number, { open: boolean; tab: 'preview' | 'edit'; draftText?: string }> = {};
      Object.entries(prev).forEach(([k, v]) => {
        const ki = Number(k);
        if (ki < idx) next[ki] = v;
        else if (ki > idx) next[ki - 1] = v;
      });
      return next;
    });
    setFieldMdMode(prev => {
      const next: Record<string, 'preview' | 'edit'> = {};
      Object.entries(prev).forEach(([k, v]) => {
        const sep = k.indexOf(':');
        if (sep < 0) return;
        const ki = Number(k.slice(0, sep));
        const suffix = k.slice(sep);
        if (ki < idx) next[`${ki}${suffix}`] = v;
        else if (ki > idx) next[`${ki - 1}${suffix}`] = v;
      });
      return next;
    });
  };

  const deleteItem = (idx: number) => {
    const target = items[idx];
    if (target && (String(target.title || '').trim() || String(target.description || '').trim())) {
      Alert.alert(
        '删除子任务',
        `确定删除「${String(target.title || `#${idx + 1}`).slice(0, 32)}」？`,
        [
          { text: '取消', style: 'cancel' },
          { text: '删除', style: 'destructive', onPress: () => performDeleteItem(idx) },
        ],
      );
      return;
    }
    performDeleteItem(idx);
  };

  const addEmptyItem = () => {
    const defSelf = !isReqMode;
    const wt = resolveSplitTypeForCat(proposal, 'Task');
    const defRole =
      activeRoleOptions.find(r => r.owner === 'self') ||
      activeRoleOptions[0] ||
      SPLIT_ROLE_OPTIONS[2];
    const isSelfRole = defRole.owner === 'self';
    const createYx = Boolean(isReqMode && canYX);
    setItems(prev => {
      const next = [
        ...prev,
        {
          title: '',
          description: '',
          acceptance: '',
          yunxiaoDescription: '',
          dependsOnIndex: -1,
          role: defRole.value,
          roleLabel: defRole.label,
          ownerScope: defRole.owner,
          assigneeId: isSelfRole ? proposal?.currentUserId || '' : '',
          assigneeName: isSelfRole ? proposal?.currentUserName || '' : '',
          createYunxiao: createYx,
          createLocalTask: isSelfRole || !createYx,
          workitemCategory: 'Task' as const,
          workitemTypeId: wt.id,
          workitemTypeName: wt.name,
          sprintId: effectiveDefaultSprintId,
          sprintName: defaultSprintObj?.name || '',
          versionIds: [],
          participantIds: [],
          trackerIds: [],
          verifierId: '',
          yunxiaoProjectId: yunxiaoProjectId || proposal?.yunxiaoProjectId || '',
          attachments:
            task?.source !== 'yunxiao' && Array.isArray(proposal?.autoRefFiles)
              ? proposal.autoRefFiles.map(a => ({ ...a }))
              : [],
        },
      ];
      scheduleMobileDraftSync(next);
      return next;
    });
    if (defSelf) Haptics.selectionAsync().catch(() => {});
    if (scrollTimerRef.current) clearTimeout(scrollTimerRef.current);
    scrollTimerRef.current = setTimeout(() => {
      scrollTimerRef.current = null;
      scrollViewRef.current?.scrollToEnd({ animated: true });
    }, 80);
  };

  const repoQ = repoSearch.trim().toLowerCase();
  const selectedRepoLower = new Set(repoPaths.map(p => String(p || '').toLowerCase()));
  const filteredRepos = repoCandidates.filter(c => {
    if (c.excludeFromSplit && !selectedRepoLower.has(c.path.toLowerCase()) && !repoQ) return false;
    if (!repoQ) return true;
    return (
      c.label.toLowerCase().includes(repoQ) ||
      c.path.toLowerCase().includes(repoQ) ||
      (c.description || '').toLowerCase().includes(repoQ)
    );
  });

  const filteredMembers = useMemo(() => {
    const q = memberSearch.trim();
    if (!q) return members;
    const respByKey = new Map<string, string>();
    activeMemberProfiles.forEach(mp => {
      if (mp.id) respByKey.set(mp.id.trim().toLowerCase(), mp.responsibility || '');
      if (mp.name) respByKey.set(mp.name.trim().toLowerCase(), mp.responsibility || '');
    });
    return members
      .map(m => ({
        m,
        score: fuzzyMatchMemberScore(
          q,
          m.name,
          respByKey.get(m.id.trim().toLowerCase()) || respByKey.get(m.name.trim().toLowerCase()) || '',
          m.id,
        ),
      }))
      .filter(x => x.score > 0)
      .sort((a, b) => b.score - a.score)
      .map(x => x.m);
  }, [members, memberSearch, activeMemberProfiles]);

  return (
    <OverlayPortal
      visible={visible}
      zIndex={200}
      onRequestClose={() => handleClose()}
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
                onPress={() => handleClose()}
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
              <Pressable
                onPress={() => {
                  Haptics.selectionAsync().catch(() => {});
                  setOrigDescOpen(v => !v);
                }}
                style={[
                  styles.selChip,
                  {
                    backgroundColor: origDescOpen ? theme.accentSoft : theme.sub,
                    borderColor: origDescOpen ? theme.accentBorder : theme.border,
                  },
                ]}
              >
                <Ionicons
                  name="document-text-outline"
                  size={13}
                  color={origDescOpen ? theme.accent : theme.text2}
                />
                <Text
                  style={{
                    color: origDescOpen ? theme.accent : theme.text2,
                    fontSize: 11.5,
                    fontWeight: '600',
                  }}
                >
                  {origDescOpen ? '收起原文' : '原需求'}
                </Text>
              </Pressable>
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
                      disabled={effectiveLoading}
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
              ref={scrollViewRef}
              contentContainerStyle={styles.scrollBody}
              keyboardShouldPersistTaps="handled"
              keyboardDismissMode="on-drag"
              showsVerticalScrollIndicator={false}
            >
              {/* Collapsible Original Requirement Description Card */}
              {origDescOpen && (
                <GlassSurface theme={theme} blur={false} radius={RADIUS.lg}>
                  <View style={styles.cardInner}>
                    <View style={styles.rowBetween}>
                      <Text style={{ color: theme.text1, fontSize: 13, fontWeight: '700', flex: 1 }}>
                        {task.title}
                      </Text>
                      <Pressable onPress={() => setOrigDescOpen(false)} hitSlop={8}>
                        <Ionicons name="chevron-up" size={16} color={theme.text3} />
                      </Pressable>
                    </View>
                    {task.description ? (
                      <MarkdownView theme={theme} content={task.description} taskId={task.id} />
                    ) : (
                      <Text style={{ color: theme.text3, fontSize: 12.5 }}>暂无详细需求描述</Text>
                    )}
                    {(() => {
                      const rawAtts = [
                        ...(Array.isArray(task.attachments)
                          ? task.attachments.map(a => ({
                              key: `att_${a.id || a.storedPath || a.name}`,
                              name: a.name || '附件',
                              path: a.storedPath || a.path || '',
                              url: '',
                              isImage:
                                /\.(?:png|jpe?g|webp|gif|bmp|svg)$/i.test(a.name || a.storedPath || '') ||
                                /^image\//i.test(a.mimeType || ''),
                            }))
                          : []),
                        ...(Array.isArray(task.sourceMedia)
                          ? task.sourceMedia.map(m => ({
                              key: `sm_${m.id}`,
                              name: m.name || '远端附件',
                              path: m.localPath || '',
                              url: m.previewUrl || m.remoteUrl || '',
                              isImage:
                                m.kind === 'image' ||
                                /\.(?:png|jpe?g|webp|gif|bmp|svg)$/i.test(m.name || m.localPath || m.remoteUrl || '') ||
                                /^image\//i.test(m.mimeType || ''),
                            }))
                          : []),
                      ];
                      if (rawAtts.length === 0) return null;
                      return (
                        <View style={{ borderTopWidth: StyleSheet.hairlineWidth, borderTopColor: theme.border, paddingTop: 8, gap: 6 }}>
                          <Text style={{ color: theme.text3, fontSize: 11.5, fontWeight: '600' }}>
                            原始附件 ({rawAtts.length}) · 点击预览
                          </Text>
                          <View style={styles.chipWrap}>
                            {rawAtts.map(a => (
                              <Pressable
                                key={a.key}
                                onPress={() => {
                                  const target = a.path || a.url;
                                  if (!target) return;
                                  Haptics.selectionAsync().catch(() => {});
                                  if (a.isImage) {
                                    openImagePreview(target, { title: a.name, taskId: task.id });
                                  } else if (a.path) {
                                    openFilePreview(a.path, { title: a.name, taskId: task.id });
                                  } else if (a.url) {
                                    void Linking.openURL(a.url).catch(() => {});
                                  }
                                }}
                                style={[
                                  styles.miniTag,
                                  { backgroundColor: theme.sub, borderColor: theme.accentBorder },
                                ]}
                              >
                                <Ionicons
                                  name={a.isImage ? 'image-outline' : 'document-attach-outline'}
                                  size={13}
                                  color={theme.accent}
                                />
                                <Text style={{ color: theme.text1, fontSize: 11.5, maxWidth: 180 }} numberOfLines={1}>
                                  {a.name}
                                </Text>
                              </Pressable>
                            ))}
                          </View>
                        </View>
                      );
                    })()}
                    {Array.isArray(task.comments) && task.comments.length > 0 && (
                      <View style={{ borderTopWidth: StyleSheet.hairlineWidth, borderTopColor: theme.border, paddingTop: 8, gap: 6 }}>
                        <Text style={{ color: theme.text3, fontSize: 11.5, fontWeight: '600' }}>
                          最近评论 ({task.comments.length})
                        </Text>
                        {task.comments.slice(-3).map((c, ci) => (
                          <View key={c.id || ci} style={{ backgroundColor: theme.sub, borderRadius: RADIUS.sm, padding: 8, gap: 2 }}>
                            <Text style={{ color: theme.text2, fontSize: 11, fontWeight: '600' }}>
                              {c.author || '评论'}
                            </Text>
                            <Text style={{ color: theme.text1, fontSize: 12, lineHeight: 17 }}>
                              {c.content}
                            </Text>
                          </View>
                        ))}
                      </View>
                    )}
                  </View>
                </GlassSurface>
              )}

              {/* Context & Yunxiao Connection Status (enabled for ALL tasks incl. non-Yunxiao!) */}
              <View
                style={[
                  styles.infoStrip,
                  {
                    backgroundColor: canYX ? theme.okSoft : theme.sub,
                    borderColor: canYX ? theme.okBorder : theme.border,
                    flexDirection: 'column',
                    alignItems: 'stretch',
                    gap: 6,
                  },
                ]}
              >
                <View style={{ flexDirection: 'row', alignItems: 'center', gap: 8 }}>
                  <Ionicons
                    name={canYX ? 'cloud-done-outline' : preparing ? 'sync-outline' : 'laptop-outline'}
                    size={14}
                    color={canYX ? theme.ok : theme.text3}
                  />
                  <Text style={{ flex: 1, color: canYX ? theme.text1 : theme.text2, fontSize: 12 }}>
                    {canYX
                      ? `${task.source !== 'yunxiao' ? '可建云效单' : '云效直连'} · ${
                          proposal?.yunxiaoProjectName || task.sourceProject || '默认项目'
                        } · 项目 ${
                          members.filter(m => m?.role !== '组织成员').length || members.length
                        } 人${
                          proposal?.syncedCommentCount ? ` · ${proposal.syncedCommentCount} 条评论` : ''
                        }`
                      : preparing
                        ? '正在同步云效项目、成员与评论…'
                        : '本地拆解模式（当前未连接云效）'}
                  </Text>
                </View>
                {canYX &&
                  ((Array.isArray(proposal?.yunxiaoProjects) && proposal!.yunxiaoProjects!.length > 1) ||
                    sprints.length > 0) && (
                    <View style={styles.chipWrap}>
                      {Array.isArray(proposal?.yunxiaoProjects) && proposal!.yunxiaoProjects!.length > 1 && (
                        <Pressable
                          disabled={preparing || effectiveLoading}
                          onPress={() => setPicker({ kind: 'project' })}
                          style={[
                            styles.selChip,
                            {
                              backgroundColor: theme.bg,
                              borderColor: theme.border,
                              paddingVertical: 4,
                              paddingHorizontal: 9,
                              gap: 3,
                              opacity: preparing || effectiveLoading ? 0.45 : 1,
                            },
                          ]}
                        >
                          <Ionicons name="folder-outline" size={12} color={theme.accent} />
                          <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '700' }}>
                            切换项目
                          </Text>
                          <Ionicons name="chevron-down" size={12} color={theme.accent} />
                        </Pressable>
                      )}
                      {sprints.length > 0 && (
                        <Pressable
                          disabled={preparing || effectiveLoading}
                          onPress={() => setPicker({ kind: 'sprint_all' })}
                          style={[
                            styles.selChip,
                            {
                              backgroundColor: defaultSprintObj ? theme.accentSoft : theme.bg,
                              borderColor: defaultSprintObj ? theme.accentBorder : theme.border,
                              paddingVertical: 4,
                              paddingHorizontal: 9,
                              gap: 3,
                              opacity: preparing || effectiveLoading ? 0.45 : 1,
                            },
                          ]}
                        >
                          <Ionicons name="repeat-outline" size={12} color={theme.accent} />
                          <Text
                            style={{ color: theme.accent, fontSize: 11.5, fontWeight: '700', maxWidth: 160 }}
                            numberOfLines={1}
                          >
                            {defaultSprintObj ? `默认迭代：${defaultSprintObj.name}` : '统一设置迭代'}
                          </Text>
                          <Ionicons name="chevron-down" size={12} color={theme.accent} />
                        </Pressable>
                      )}
                    </View>
                  )}
              </View>

              {bannerMsg ? (
                <View style={[styles.infoStrip, { backgroundColor: theme.warnSoft, borderColor: theme.warnBorder }]}>
                  <Ionicons name="information-circle-outline" size={14} color={theme.warn} />
                  <Text style={{ flex: 1, color: theme.warn, fontSize: 12 }}>{bannerMsg}</Text>
                  <Pressable onPress={() => setBannerMsg('')} hitSlop={8}>
                    <Ionicons name="close" size={14} color={theme.warn} />
                  </Pressable>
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

              {/* Related split tasks duplicate warning (shown BEFORE running AI split too!) */}
              {Array.isArray(proposal?.relatedSplitTasks) &&
                proposal!.relatedSplitTasks!.filter(rt => rt && rt.taskId && !mergedTaskIds.includes(rt.taskId)).length > 0 && (
                <View style={[styles.infoStrip, { backgroundColor: theme.warnSoft, borderColor: theme.warnBorder }]}>
                  <View style={{ flex: 1, gap: 4 }}>
                    <Text style={{ color: theme.warn, fontSize: 12, fontWeight: '700' }}>
                      ⚠ 检测到关联单据，请注意避免重复拆单
                    </Text>
                    {proposal!.relatedSplitTasks!
                      .filter(rt => rt && rt.taskId && !mergedTaskIds.includes(rt.taskId))
                      .map(rt => {
                        const relLbl = rt.relation === 'parent' ? '上游原需求' : rt.relation === 'child' ? '关联子单' : '同源关联单';
                        const stLbl =
                          (rt.splitChildrenCount || 0) > 0
                            ? `已拆 ${rt.splitChildrenCount} 条`
                            : rt.splitJobStatus === 'ready'
                              ? '已有待审方案'
                              : rt.splitReviewed
                                ? '已标不拆'
                                : '未拆';
                        return (
                          <Text key={rt.taskId} style={{ color: theme.text2, fontSize: 11.5 }} numberOfLines={2}>
                            • [{relLbl} · {stLbl}] {rt.serial ? `${rt.serial} ` : ''}{rt.title}
                          </Text>
                        );
                      })}
                  </View>
                </View>
              )}

              {/* Merged secondary tasks banner (visible before, during, and after AI split) */}
              {mergedTaskIds.length > 0 && (
                <View style={[styles.infoStrip, { backgroundColor: theme.accentSoft, borderColor: theme.accent }]}>
                  <View style={{ flex: 1, gap: 6 }}>
                    <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '700' }}>
                      合并拆单 · 已合并 {mergedTaskIds.length} 条关联任务
                    </Text>
                    <View style={{ flexDirection: 'row', flexWrap: 'wrap', gap: 6 }}>
                      {mergedTaskIds.map(mid => {
                        const mList = proposal?.mergedTasks?.length ? proposal.mergedTasks : (activeJob?.mergedTasks || []);
                        const mInfo = mList.find(m => m.id === mid);
                        const mTitle = mInfo?.title || mid;
                        return (
                          <View
                            key={mid}
                            style={{
                              flexDirection: 'row',
                              alignItems: 'center',
                              gap: 4,
                              paddingHorizontal: 8,
                              paddingVertical: 3,
                              borderRadius: 999,
                              backgroundColor: theme.sub,
                              maxWidth: '100%',
                            }}
                          >
                            <Text style={{ color: theme.text2, fontSize: 11.5, flexShrink: 1 }} numberOfLines={1}>
                              {mTitle}
                            </Text>
                            {!effectiveLoading && (
                              <Pressable
                                hitSlop={6}
                                onPress={() => {
                                  const nextIds = mergedTaskIds.filter(id => id !== mid);
                                  setMergedTaskIds(nextIds);
                                  setProposal(prev =>
                                    prev?.mergedTasks
                                      ? { ...prev, mergedTasks: prev.mergedTasks.filter(m => m.id !== mid) }
                                      : prev,
                                  );
                                  if (activeJob?.status === 'ready') {
                                    void callRpc('mobile.updateSplitJobDraft', {
                                      taskId: task.id,
                                      patch: { mergedTaskIds: nextIds, hasMergedTaskIds: true },
                                    }).catch(() => {});
                                  }
                                }}
                              >
                                <Text style={{ color: theme.text3, fontSize: 13, fontWeight: '700' }}>×</Text>
                              </Pressable>
                            )}
                          </View>
                        );
                      })}
                    </View>
                  </View>
                </View>
              )}

              {/* Composer Card (collapses once results arrive OR while actively loading so Stop button stays above the fold) */}
              {(hasResults || effectiveLoading) && !composerExpanded ? (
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
              <GlassSurface theme={theme} strong blur={false} radius={RADIUS.lg}>
                <View style={styles.cardInner}>
                  {hasResults && (
                    <View style={styles.rowBetween}>
                      <Text style={[styles.lbl, { color: theme.text2 }]}>
                        {history.length > 0 ? `第 ${history.length} 轮调整设置` : '调整与重拆设置'}
                      </Text>
                      <View style={{ flexDirection: 'row', alignItems: 'center', gap: 12 }}>
                        <Pressable
                          disabled={effectiveLoading}
                          onPress={() => {
                            cancelPendingDraftSync();
                            setItems([]);
                            setHistory([]);
                            setYxPreviewState({});
                            setFieldMdMode({});
                            setProposal(prev => (prev ? { ...prev, items: [], rationale: '', warnings: [], clarification: null, codeInspected: false, inspectedRepos: [] } : prev));
                            if (task) {
                              SPLIT_DRAFTS.delete(task.id);
                              if (activeJob?.status === 'ready') {
                                void callRpc<{ jobs?: SplitJobSummary[] }>('mobile.dismissSplitJob', {
                                  taskId: task.id,
                                })
                                  .then(r => {
                                    if (Array.isArray(r?.jobs)) onJobsUpdated?.(r.jobs);
                                  })
                                  .catch(() => {});
                              }
                            }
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

                  {/* Collapsible 1-line Split Config Summary Bar */}
                  <Pressable
                    disabled={effectiveLoading}
                    onPress={() => {
                      Haptics.selectionAsync().catch(() => {});
                      setConfigOpen(v => !v);
                    }}
                    style={({ pressed }) => [
                      styles.collapseRow,
                      {
                        backgroundColor: configNeedsRepoWarn
                          ? theme.warnSoft
                          : configOpen
                            ? theme.accentSoft
                            : theme.sub,
                        borderColor: configNeedsRepoWarn
                          ? theme.warnBorder
                          : configOpen
                            ? theme.accentBorder
                            : theme.border,
                        opacity: effectiveLoading ? 0.55 : pressed ? 0.85 : 1,
                      },
                    ]}
                  >
                    <Ionicons
                      name="options-outline"
                      size={14}
                      color={configNeedsRepoWarn ? theme.warn : theme.accent}
                    />
                    <Text
                      style={{
                        flex: 1,
                        color: configNeedsRepoWarn ? theme.warn : theme.text2,
                        fontSize: 12,
                        fontWeight: configOpen || configNeedsRepoWarn ? '600' : '500',
                      }}
                      numberOfLines={1}
                    >
                      拆单配置 · {configSummary}
                    </Text>
                    <Text
                      style={{
                        color: configNeedsRepoWarn ? theme.warn : configOpen ? theme.accent : theme.text3,
                        fontSize: 11.5,
                        fontWeight: '600',
                      }}
                    >
                      {configOpen ? '收起' : '展开'}
                    </Text>
                    <Ionicons
                      name={configOpen ? 'chevron-up' : 'chevron-down'}
                      size={13.5}
                      color={configNeedsRepoWarn ? theme.warn : configOpen ? theme.accent : theme.text3}
                    />
                  </Pressable>

                  {/* Expanded Secondary Split Configuration Drawer */}
                  {configOpen && (
                    <View
                      style={[
                        styles.configDrawer,
                        { backgroundColor: theme.sub, borderColor: theme.border },
                      ]}
                    >
                      {/* Role Locks */}
                      {isReqMode && (
                        <View style={{ gap: 6 }}>
                          <View style={styles.rowBetween}>
                            <Text style={[styles.lbl, { color: theme.text3 }]}>锁定端</Text>
                            <View style={{ flexDirection: 'row', alignItems: 'center', gap: 10 }}>
                              {lockedRoles.length > 0 && (
                                <Pressable disabled={effectiveLoading} onPress={() => setLockedRoles([])} hitSlop={6}>
                                  <Text style={{ color: theme.text3, fontSize: 11.5 }}>自动判断</Text>
                                </Pressable>
                              )}
                              <Pressable
                                disabled={effectiveLoading}
                                onPress={handleOpenManageRoles}
                                hitSlop={6}
                                style={{ flexDirection: 'row', alignItems: 'center', gap: 3 }}
                              >
                                <Ionicons name="options-outline" size={13} color={theme.accent} />
                                <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '600' }}>管理</Text>
                              </Pressable>
                            </View>
                          </View>
                          <View style={styles.chipWrap}>
                            {activeRoleOptions.map(r => {
                              const active = lockedRoles.includes(r.value);
                              const dotColor = splitRoleToneColor(r.tone, theme.mode);
                              return (
                                <Pressable
                                  key={r.value}
                                  disabled={effectiveLoading}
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
                                      flexDirection: 'row',
                                      alignItems: 'center',
                                      gap: 5,
                                      backgroundColor: active ? `${dotColor}22` : theme.card,
                                      borderColor: active ? dotColor : theme.border,
                                      opacity: effectiveLoading ? 0.45 : 1,
                                    },
                                  ]}
                                >
                                  <View
                                    style={{
                                      width: 6,
                                      height: 6,
                                      borderRadius: 3,
                                      backgroundColor: dotColor,
                                    }}
                                  />
                                  <Text
                                    style={{
                                      color: active ? dotColor : theme.text2,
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

                      {/* Saved Default Assignees */}
                      {isReqMode && savedDefaults.length > 0 && (
                        <View style={{ gap: 6 }}>
                          <Text style={[styles.lbl, { color: theme.text3 }]}>默认负责人</Text>
                          <View style={styles.chipWrap}>
                            {savedDefaults.map(([rKey, a]) => (
                              <View
                                key={rKey}
                                style={[
                                  styles.miniTag,
                                  {
                                    backgroundColor: theme.card,
                                    borderWidth: StyleSheet.hairlineWidth,
                                    borderColor: theme.border,
                                  },
                                ]}
                              >
                                <Text style={{ color: theme.text2, fontSize: 11.5 }}>
                                  {splitRoleMeta(rKey, activeRoleOptions).label}
                                </Text>
                                <Ionicons name="arrow-forward" size={11} color={theme.text3} />
                                <Text style={{ color: theme.text1, fontSize: 11.5, fontWeight: '600' }}>
                                  {a.name || a.id}
                                </Text>
                                <Pressable onPress={() => void handleClearDefaultAssignee(rKey)} hitSlop={6}>
                                  <Ionicons name="close" size={12} color={theme.text3} />
                                </Pressable>
                              </View>
                            ))}
                          </View>
                        </View>
                      )}

                      {/* Engine / Station / Model Collapsible Strip */}
                      <View style={{ gap: 6 }}>
                        <Pressable
                          onPress={() => setEngineOpen(v => !v)}
                          style={[styles.collapseRow, { backgroundColor: theme.card, borderColor: theme.border }]}
                        >
                          <Ionicons name="hardware-chip-outline" size={14} color={theme.accent} />
                          <Text style={{ flex: 1, color: theme.text2, fontSize: 12 }} numberOfLines={1}>
                            工位 · {engineSummary}
                          </Text>
                          <Ionicons name={engineOpen ? 'chevron-up' : 'chevron-down'} size={14} color={theme.text3} />
                        </Pressable>

                        {engineOpen && (
                          <View style={[styles.subPanel, { backgroundColor: theme.card, borderColor: theme.border }]}>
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
                                    backgroundColor: !station ? theme.accentSoft : theme.sub,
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
                                        backgroundColor: active ? theme.accentSoft : theme.sub,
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
                                            backgroundColor: active ? theme.accentSoft : theme.sub,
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
                                            backgroundColor: active ? theme.accentSoft : theme.sub,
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
                              style={[styles.smInput, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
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
                                            backgroundColor: active ? theme.accentSoft : theme.sub,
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
                      </View>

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
                              disabled={effectiveLoading}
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
                            <View style={[styles.subPanel, { backgroundColor: theme.card, borderColor: theme.border }]}>
                              <View style={{ flexDirection: 'row', gap: 6, alignItems: 'center' }}>
                                <Pressable
                                  onPress={() => {
                                    setCodeInspectMode('auto');
                                    setRepoPickerOpen(false);
                                  }}
                                  style={[
                                    styles.selChip,
                                    {
                                      backgroundColor: codeInspectMode === 'auto' ? theme.accent : theme.sub,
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
                                    { flex: 1, backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 },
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
                                        const wasRepos = codeInspectMode === 'repos';
                                        setCodeInspectMode('repos');
                                        setRepoPaths(prev => {
                                          const exists = prev.some(p => p.toLowerCase() === c.path.toLowerCase());
                                          if (!wasRepos) {
                                            return exists ? prev : [...prev, c.path];
                                          }
                                          return exists
                                            ? prev.filter(p => p.toLowerCase() !== c.path.toLowerCase())
                                            : [...prev, c.path];
                                        });
                                      }}
                                      style={[
                                        styles.selChip,
                                        {
                                          backgroundColor: active ? theme.accentSoft : theme.sub,
                                          borderColor: active ? theme.accent : theme.border,
                                        },
                                      ]}
                                    >
                                      <Text style={{ color: active ? theme.accent : theme.text2, fontSize: 12 }}>
                                        {active ? '✓ ' : ''}
                                        {c.label}
                                        {c.excludeFromSplit ? '（已排除）' : ''}
                                      </Text>
                                    </Pressable>
                                  );
                                })}
                              </View>
                            </View>
                          )}
                        </View>
                      )}

                      {/* Project Rules & Member Profiles Tools */}
                      <View style={{ gap: 8 }}>
                        <View style={styles.chipWrap}>
                          <Pressable
                            disabled={effectiveLoading}
                            onPress={() => setRulesOpen(v => !v)}
                            style={[
                              styles.smallAction,
                              {
                                backgroundColor: rulesOpen ? theme.accentSoft : theme.card,
                                borderColor: rulesOpen ? theme.accentBorder : theme.border,
                                opacity: effectiveLoading ? 0.45 : 1,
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
                          <Pressable
                            disabled={effectiveLoading}
                            onPress={handleOpenManageMembers}
                            style={[
                              styles.smallAction,
                              {
                                backgroundColor: activeMemberProfiles.length > 0 ? theme.accentSoft : theme.card,
                                borderColor: activeMemberProfiles.length > 0 ? theme.accentBorder : theme.border,
                                opacity: effectiveLoading ? 0.45 : 1,
                              },
                            ]}
                          >
                            {activeMemberProfiles.length > 0 && (
                              <View style={{ width: 6, height: 6, borderRadius: 3, backgroundColor: theme.ok }} />
                            )}
                            <Ionicons
                              name="people-outline"
                              size={12.5}
                              color={activeMemberProfiles.length > 0 ? theme.accent : theme.text2}
                            />
                            <Text
                              style={{
                                color: activeMemberProfiles.length > 0 ? theme.accent : theme.text2,
                                fontSize: 11.5,
                                fontWeight: '600',
                              }}
                            >
                              成员分工{activeMemberProfiles.length > 0 ? ` ${activeMemberProfiles.length}` : ''}
                            </Text>
                          </Pressable>
                        </View>

                        {/* Project Rules Editor Drawer */}
                        {rulesOpen && (
                          <View style={[styles.subPanel, { backgroundColor: theme.card, borderColor: theme.border }]}>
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
                                { minHeight: 68, backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 },
                              ]}
                              value={projectRulesDraft}
                              onChangeText={setProjectRulesDraft}
                              multiline
                              placeholder="例：纯服务端透传不拆 APP；bffoona 归自己"
                              placeholderTextColor={theme.text3}
                            />
                          </View>
                        )}
                      </View>
                    </View>
                  )}

                  {/* Multi-turn Round History Strip (only meaningful when >1 rounds exist) */}
                  {hasResults && history.length > 1 && (
                    <View style={{ gap: 6 }}>
                      <Text style={[styles.lbl, { color: theme.text3 }]}>调整轮次</Text>
                      <ScrollView horizontal showsHorizontalScrollIndicator={false}>
                        <View style={{ flexDirection: 'row', gap: 6 }}>
                          {history.map((h, hIdx) => {
                            const isLatest = hIdx === history.length - 1;
                            return (
                              <Pressable
                                key={h.round}
                                disabled={effectiveLoading}
                                onPress={() => {
                                  Haptics.selectionAsync().catch(() => {});
                                  setProposal(prev => mergeJobProposal(prev, h.proposal));
                                  const restored = h.items.map(x => ({ ...x }));
                                  setItems(restored);
                                  setHistory(prev => prev.slice(0, hIdx + 1));
                                  scheduleMobileDraftSync(restored);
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
                    editable={!effectiveLoading}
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

                  {/* Attached Reference Files / Screenshots (tap to preview, × to remove) */}
                  {files.length > 0 && (
                    <View style={styles.chipWrap}>
                      {files.map((f, fIdx) => (
                        <View
                          key={`${f.storedPath}_${fIdx}`}
                          style={[styles.miniTag, { backgroundColor: theme.sub, borderColor: theme.border }]}
                        >
                          <Pressable
                            onPress={() => {
                              if (!f.storedPath) return;
                              Haptics.selectionAsync().catch(() => {});
                              if (f.isImage) {
                                openImagePreview(f.storedPath, { title: f.name, taskId: task.id });
                              } else {
                                openFilePreview(f.storedPath, { title: f.name, taskId: task.id });
                              }
                            }}
                            style={{ flexDirection: 'row', alignItems: 'center', gap: 5 }}
                            hitSlop={4}
                          >
                            <Ionicons
                              name={f.isImage ? 'image-outline' : 'document-attach-outline'}
                              size={13}
                              color={theme.accent}
                            />
                            <Text style={{ color: theme.text1, fontSize: 11.5, maxWidth: 150 }} numberOfLines={1}>
                              {f.name}
                            </Text>
                          </Pressable>
                          <Pressable onPress={() => handleRemoveFile(fIdx)} hitSlop={6}>
                            <Ionicons name="close" size={12} color={theme.text3} />
                          </Pressable>
                        </View>
                      ))}
                    </View>
                  )}

                  {/* Slim Core Utility Row: Attach Image + More Actions */}
                  <View style={styles.rowBetween}>
                    <Pressable
                      disabled={effectiveLoading || uploadingImg}
                      onPress={() => void handleAttachPhoto()}
                      style={[
                        styles.smallAction,
                        {
                          backgroundColor: theme.sub,
                          borderColor: theme.border,
                          opacity: effectiveLoading || uploadingImg ? 0.45 : 1,
                        },
                      ]}
                    >
                      <Ionicons name="image-outline" size={13} color={theme.text2} />
                      <Text style={{ color: theme.text2, fontSize: 11.5, fontWeight: '600' }}>
                        {uploadingImg ? '上传中…' : files.length > 0 ? `附图 (${files.length})` : '附图'}
                      </Text>
                    </Pressable>

                    <Pressable
                      disabled={effectiveLoading}
                      onPress={() => setPicker({ kind: 'more_actions' })}
                      hitSlop={6}
                      style={[
                        styles.smallAction,
                        {
                          backgroundColor: theme.sub,
                          borderColor: theme.border,
                          opacity: effectiveLoading ? 0.45 : 1,
                        },
                      ]}
                    >
                      <Ionicons name="ellipsis-horizontal" size={14} color={theme.text2} />
                    </Pressable>
                  </View>

                  {/* Primary AI Trigger + standalone Pre-check button (requirement mode only) */}
                  <View style={{ flexDirection: 'row', gap: 8, alignItems: 'center' }}>
                    {isReqMode && (
                      <GlassButton
                        theme={theme}
                        variant="glass"
                        size="md"
                        disabled={effectiveLoading}
                        label="需求预审"
                        onPress={() => void runSplit(true, false, { analyzeOnly: true })}
                      />
                    )}
                    <View style={{ flex: 1 }}>
                      <GlassButton
                        theme={theme}
                        variant={hasResults ? 'glass' : 'primary'}
                        size="md"
                        icon="sparkles"
                        disabled={effectiveLoading}
                        label={
                          effectiveLoading
                            ? inspectCode
                              ? '正在查证代码并拆单…'
                              : 'AI 正在拆解方案…'
                            : hasResults
                              ? extraPrompt.trim()
                                ? lockedItemCount > 0
                                  ? `追问调整（保 ${lockedItemCount} 条）`
                                  : '追问调整'
                                : lockedItemCount > 0
                                  ? `重新 AI 拆单（保 ${lockedItemCount} 条）`
                                  : '重新 AI 拆单'
                              : isReqMode
                                ? '开始 AI 拆单'
                                : '开始 AI 拆解步骤'
                        }
                        onPress={() => void runSplit(true, false)}
                      />
                    </View>
                  </View>
                </View>
              </GlassSurface>
              )}

              {/* Loading / Empty / Proposal Results */}
              {effectiveLoading ? (
                <GlassSurface theme={theme} blur={false} radius={RADIUS.lg}>
                  <View style={styles.loadingBox}>
                    <GlassSpinner theme={theme} size={30} />
                    <Text style={{ color: theme.text1, fontSize: 13.5, fontWeight: '700', marginTop: 12 }}>
                      {activeJob?.stage ||
                        (inspectCode
                          ? '正在只读核查本地代码并生成方案…'
                          : isReqMode
                            ? '正在分析需求与协作边界…'
                            : '正在拆解执行步骤…')}
                    </Text>
                    {activeJob?.startedAt || activeJob?.createdAt ? (
                      <ElapsedText
                        startedAt={activeJob.startedAt || activeJob.createdAt}
                        prefix="后台并行运行中 · 已耗时 "
                        style={{ color: theme.text3, fontSize: 12, marginTop: 4 }}
                      />
                    ) : (
                      <Text style={{ color: theme.text3, fontSize: 12, marginTop: 4 }}>
                        后台并行运行中
                      </Text>
                    )}
                    <View style={{ flexDirection: 'row', gap: 10, marginTop: 14 }}>
                      {activeJob?.status !== 'applying' && (
                        <GlassButton
                          theme={theme}
                          variant="glass"
                          size="sm"
                          disabled={cancelling}
                          label={cancelling ? '停止中…' : '停止本轮'}
                          onPress={() => void handleCancelJob()}
                        />
                      )}
                      <GlassButton
                        theme={theme}
                        variant="primary"
                        size="sm"
                        icon={onNextTask ? 'arrow-forward' : undefined}
                        label={onNextTask ? '继续拆下一条' : '返回继续其他任务'}
                        onPress={() => {
                          if (onNextTask) {
                            saveCurrentDraft();
                            seqRef.current++;
                            setLoading(false);
                            setPreparing(false);
                            onNextTask();
                          } else {
                            handleClose();
                          }
                        }}
                      />
                    </View>
                  </View>
                </GlassSurface>
              ) : !hasResults && !proposal?.clarification ? (
                <View style={{ paddingVertical: 14, alignItems: 'center' }}>
                  <Text style={{ color: theme.text3, fontSize: 12, textAlign: 'center' }}>
                    暂无子任务，点上方开始拆单或底部「+ 子任务」
                  </Text>
                </View>
              ) : (
                <>
                  {/* Requirements Clarification Card */}
                  {(() => {
                    const clar = proposal?.clarification;
                    if (!clar) return null;
                    const cItems = Array.isArray(clar.items) ? clar.items : [];
                    const activeCItems = cItems.filter(it => it && !it.ignored);
                    if (activeCItems.length === 0) {
                      if (!clar.draftHeld && clar.clarity !== 'clear' && !clar.summary) return null;
                      return (
                        <View style={[styles.infoStrip, { backgroundColor: theme.okSoft, borderColor: theme.okBorder, flexDirection: 'column', alignItems: 'stretch', gap: 8 }]}>
                          <View style={{ flex: 1, gap: 2 }}>
                            <Text style={{ color: theme.ok, fontSize: 11.5, fontWeight: '700' }}>
                              {cItems.length > 0 ? '✓ 已全部忽略' : '✓ 需求清晰'}
                            </Text>
                            <Text style={{ color: theme.text1, fontSize: 12, lineHeight: 18 }}>
                              {clar.summary || '核心范围与验收口径明确，可直接拆解推进。'}
                            </Text>
                          </View>
                          {clar.draftHeld && !hasResults && (
                            <View style={{ flexDirection: 'row', alignItems: 'center', gap: 8 }}>
                              <GlassButton
                                theme={theme}
                                variant="primary"
                                size="sm"
                                label="开始 AI 拆单"
                                disabled={effectiveLoading}
                                onPress={() => void runSplit(true, false, { ignoreAmbiguityBlock: true, clarifications: cItems })}
                                style={{ flex: 1 }}
                              />
                              <GlassButton
                                theme={theme}
                                variant="glass"
                                size="sm"
                                label="放弃预审"
                                disabled={effectiveLoading}
                                onPress={() => {
                                  cancelPendingDraftSync();
                                  setProposal(prev => (prev ? { ...prev, clarification: null, rationale: '', warnings: [] } : prev));
                                  SPLIT_DRAFTS.delete(task.id);
                                  if (activeJob?.status === 'ready') {
                                    void callRpc<{ jobs?: SplitJobSummary[] }>('mobile.dismissSplitJob', { taskId: task.id })
                                      .then(r => { if (Array.isArray(r?.jobs)) onJobsUpdated?.(r.jobs); })
                                      .catch(() => {});
                                  }
                                  setComposerExpanded(true);
                                }}
                              />
                            </View>
                          )}
                        </View>
                      );
                    }
                    const unresolvedBlocking = activeCItems.filter(
                      it => !it.resolved && !String(it.answer || '').trim() && String(it.severity || '').toLowerCase() === 'blocking',
                    ).length;
                    const resolvedCnt = activeCItems.filter(it => it.resolved || String(it.answer || '').trim()).length;
                    const allResolved = activeCItems.length > 0 && resolvedCnt === activeCItems.length;
                    const toneBg = allResolved ? theme.okSoft : unresolvedBlocking > 0 || clar.draftHeld ? theme.warnSoft : theme.accentSoft;
                    const toneBd = allResolved ? theme.okBorder : unresolvedBlocking > 0 || clar.draftHeld ? theme.warnBorder : theme.accentBorder;
                    const toneColor = allResolved ? theme.ok : unresolvedBlocking > 0 || clar.draftHeld ? theme.warn : theme.accent;
                    const canSyncYx = task.source === 'yunxiao';
                    const canSyncDt = task.source === 'dingtalk' || task.source === 'dingtalk_dida';
                    return (
                      <View
                        style={{
                          borderRadius: RADIUS.lg,
                          borderWidth: StyleSheet.hairlineWidth,
                          borderColor: toneBd,
                          backgroundColor: toneBg,
                          padding: 12,
                          gap: 10,
                        }}
                      >
                        <View style={{ flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between', gap: 8 }}>
                          <View style={{ flexDirection: 'row', alignItems: 'center', gap: 8, flex: 1 }}>
                            <Text style={{ color: toneColor, fontSize: 12.5, fontWeight: '700' }}>
                              {allResolved
                                ? '✓ 待澄清点已全部确认'
                                : unresolvedBlocking > 0
                                  ? `需先澄清 · ${unresolvedBlocking} 项阻塞`
                                  : `局部待补 · ${cItems.length - resolvedCnt} 项建议`}
                            </Text>
                            <Text style={{ color: theme.text3, fontSize: 11.5 }}>
                              {resolvedCnt}/{cItems.length}
                            </Text>
                          </View>
                          <Pressable onPress={() => setClarifyCollapsed(v => !v)} hitSlop={8}>
                            <Text style={{ color: theme.text2, fontSize: 12, fontWeight: '600' }}>
                              {clarifyCollapsed ? '展开 ▾' : '收起 ▴'}
                            </Text>
                          </Pressable>
                        </View>
                        {clar.summary ? (
                          <Text style={{ color: theme.text1, fontSize: 12.5, lineHeight: 18 }}>{clar.summary}</Text>
                        ) : null}
                        {!clarifyCollapsed && (
                          <>
                            <View style={{ gap: 8 }}>
                              {cItems.map((ci, cIdx) => {
                                if (ci.ignored) {
                                  return (
                                    <View
                                      key={ci.id || `clar_${cIdx}`}
                                      style={{
                                        borderRadius: 10,
                                        backgroundColor: theme.card,
                                        borderWidth: StyleSheet.hairlineWidth,
                                        borderColor: theme.border,
                                        padding: 10,
                                        flexDirection: 'row',
                                        alignItems: 'center',
                                        gap: 8,
                                        opacity: 0.72,
                                      }}
                                    >
                                      <Text style={{ color: theme.text3, fontSize: 11, fontWeight: '600' }}>已忽略</Text>
                                      <Text style={{ flex: 1, color: theme.text3, fontSize: 12.5, textDecorationLine: 'line-through' }} numberOfLines={2}>
                                        {ci.question}
                                      </Text>
                                      <Pressable onPress={() => updateClarificationItem(cIdx, { ignored: false })} hitSlop={6}>
                                        <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '600' }}>恢复</Text>
                                      </Pressable>
                                    </View>
                                  );
                                }
                                const isBlk = String(ci.severity || '').toLowerCase() === 'blocking';
                                const isDone = Boolean(ci.resolved || String(ci.answer || '').trim());
                                const defAssump = String(ci.defaultAssumption || '').trim();
                                return (
                                  <View
                                    key={ci.id || `clar_${cIdx}`}
                                    style={{
                                      borderRadius: 10,
                                      backgroundColor: theme.card,
                                      borderWidth: StyleSheet.hairlineWidth,
                                      borderColor: isDone ? theme.okBorder : theme.border,
                                      padding: 10,
                                      gap: 6,
                                    }}
                                  >
                                    <View style={{ flexDirection: 'row', alignItems: 'flex-start', gap: 6 }}>
                                      <View
                                        style={{
                                          paddingHorizontal: 6,
                                          paddingVertical: 2,
                                          borderRadius: 5,
                                          backgroundColor: isDone ? theme.okSoft : isBlk ? theme.warnSoft : theme.accentSoft,
                                        }}
                                      >
                                        <Text
                                          style={{
                                            fontSize: 10.5,
                                            fontWeight: '700',
                                            color: isDone ? theme.ok : isBlk ? theme.warn : theme.accent,
                                          }}
                                        >
                                          {isDone ? '已确认' : isBlk ? '需确认' : '建议确认'}
                                        </Text>
                                      </View>
                                      <Text style={{ flex: 1, color: theme.text1, fontSize: 13, fontWeight: '600', lineHeight: 18 }}>
                                        {ci.question}
                                      </Text>
                                    </View>
                                    {ci.impact ? (
                                      <Text style={{ color: theme.text2, fontSize: 11.5, lineHeight: 16 }}>
                                        影响：{ci.impact}
                                      </Text>
                                    ) : null}
                                    {defAssump ? (
                                      <Text style={{ color: theme.text3, fontSize: 11.5, lineHeight: 16 }}>
                                        默认假设：{defAssump}
                                      </Text>
                                    ) : null}
                                    <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                                      <TextInput
                                        value={ci.answer || ''}
                                        onChangeText={val =>
                                          updateClarificationItem(cIdx, { answer: val, resolved: val.trim().length > 0 })
                                        }
                                        placeholder="输入确认结论或补充说明…"
                                        placeholderTextColor={theme.text3}
                                        style={{
                                          flex: 1,
                                          minHeight: 36,
                                          borderRadius: 8,
                                          paddingHorizontal: 10,
                                          paddingVertical: 6,
                                          fontSize: 12.5,
                                          color: theme.text1,
                                          backgroundColor: theme.sub,
                                          borderWidth: StyleSheet.hairlineWidth,
                                          borderColor: theme.border,
                                          textAlignVertical: 'center',
                                          includeFontPadding: false,
                                        }}
                                      />
                                      {defAssump ? (
                                        <Pressable
                                          onPress={() =>
                                            updateClarificationItem(cIdx, { answer: defAssump, resolved: true })
                                          }
                                          style={{
                                            height: 36,
                                            paddingHorizontal: 10,
                                            borderRadius: 8,
                                            alignItems: 'center',
                                            justifyContent: 'center',
                                            backgroundColor: theme.sub,
                                            borderWidth: StyleSheet.hairlineWidth,
                                            borderColor: theme.border,
                                          }}
                                        >
                                          <Text style={{ color: theme.text1, fontSize: 11.5, fontWeight: '600' }}>采用默认</Text>
                                        </Pressable>
                                      ) : null}
                                      {!isDone && (
                                        <Pressable
                                          onPress={() => updateClarificationItem(cIdx, { ignored: true })}
                                          style={{
                                            height: 36,
                                            paddingHorizontal: 9,
                                            borderRadius: 8,
                                            alignItems: 'center',
                                            justifyContent: 'center',
                                            backgroundColor: theme.sub,
                                            borderWidth: StyleSheet.hairlineWidth,
                                            borderColor: theme.border,
                                          }}
                                        >
                                          <Text style={{ color: theme.text3, fontSize: 11.5, fontWeight: '600' }}>忽略</Text>
                                        </Pressable>
                                      )}
                                    </View>
                                  </View>
                                );
                              })}
                            </View>

                            <View style={{ flexDirection: 'row', flexWrap: 'wrap', gap: 8 }}>
                              {clar.draftHeld && (
                                <GlassButton
                                  theme={theme}
                                  variant="glass"
                                  size="sm"
                                  label="放弃预审"
                                  onPress={() => {
                                    cancelPendingDraftSync();
                                    setClarifySyncOpen(false);
                                    setProposal(prev => (prev ? { ...prev, clarification: null, rationale: '', warnings: [] } : prev));
                                    SPLIT_DRAFTS.delete(task.id);
                                    if (activeJob?.status === 'ready') {
                                      void callRpc<{ jobs?: SplitJobSummary[] }>('mobile.dismissSplitJob', { taskId: task.id })
                                        .then(r => { if (Array.isArray(r?.jobs)) onJobsUpdated?.(r.jobs); })
                                        .catch(() => {});
                                    }
                                    setComposerExpanded(true);
                                  }}
                                />
                              )}
                              {canSyncYx && (
                                <GlassButton
                                  theme={theme}
                                  variant="glass"
                                  size="sm"
                                  label="同步云效"
                                  onPress={() => {
                                    const nextMode = allResolved ? 'confirm' : 'ask';
                                    setClarifySyncTarget('yunxiao');
                                    setClarifySyncMode(nextMode);
                                    setClarifySyncDraft(buildClarificationText(clar, nextMode));
                                    setClarifySyncOpen(v => !v);
                                  }}
                                />
                              )}
                              {canSyncDt && (
                                <GlassButton
                                  theme={theme}
                                  variant="glass"
                                  size="sm"
                                  label="发到钉钉"
                                  onPress={() => {
                                    const nextMode = allResolved ? 'confirm' : 'ask';
                                    setClarifySyncTarget('dingtalk');
                                    setClarifySyncMode(nextMode);
                                    setClarifySyncDraft(buildClarificationText(clar, nextMode));
                                    setClarifySyncOpen(v => !v);
                                  }}
                                />
                              )}
                              <GlassButton
                                theme={theme}
                                variant="glass"
                                size="sm"
                                label="分享清单"
                                onPress={() => {
                                  const txt = buildClarificationText(clar, allResolved ? 'confirm' : 'ask');
                                  void Share.share({ message: txt }).catch(() => {});
                                }}
                              />
                              {clar.draftHeld && (
                                <GlassButton
                                  theme={theme}
                                  variant={resolvedCnt === 0 ? 'primary' : 'glass'}
                                  size="sm"
                                  label="按默认继续出草稿"
                                  onPress={() =>
                                    void runSplit(true, false, {
                                      ignoreAmbiguityBlock: true,
                                      clarifications: cItems,
                                    })
                                  }
                                />
                              )}
                              {(!clar.draftHeld || resolvedCnt > 0) && (
                                <GlassButton
                                  theme={theme}
                                  variant="primary"
                                  size="sm"
                                  icon="sparkles"
                                  label={clar.draftHeld ? `带结论出草稿 (${resolvedCnt})` : '带结论重拆'}
                                  onPress={() =>
                                    void runSplit(true, false, {
                                      ignoreAmbiguityBlock: true,
                                      clarifications: cItems,
                                    })
                                  }
                                />
                              )}
                            </View>

                            {clarifySyncOpen && (
                              <View
                                style={{
                                  borderRadius: 10,
                                  backgroundColor: theme.card,
                                  borderWidth: StyleSheet.hairlineWidth,
                                  borderColor: theme.accentBorder,
                                  padding: 10,
                                  gap: 8,
                                }}
                              >
                                <View style={{ flexDirection: 'row', gap: 6 }}>
                                  {(
                                    [
                                      ['ask', '提问澄清'],
                                      ['confirm', '同步已确认结论'],
                                    ] as const
                                  ).map(([mKey, mLbl]) => (
                                    <Pressable
                                      key={mKey}
                                      onPress={() => {
                                        setClarifySyncMode(mKey);
                                        setClarifySyncDraft(buildClarificationText(clar, mKey));
                                      }}
                                      style={{
                                        paddingHorizontal: 10,
                                        paddingVertical: 5,
                                        borderRadius: 7,
                                        backgroundColor: clarifySyncMode === mKey ? theme.accentSoft : theme.sub,
                                      }}
                                    >
                                      <Text
                                        style={{
                                          fontSize: 11.5,
                                          fontWeight: '600',
                                          color: clarifySyncMode === mKey ? theme.accent : theme.text2,
                                        }}
                                      >
                                        {mLbl}
                                      </Text>
                                    </Pressable>
                                  ))}
                                </View>
                                <TextInput
                                  multiline
                                  value={clarifySyncDraft}
                                  onChangeText={setClarifySyncDraft}
                                  style={{
                                    minHeight: 88,
                                    borderRadius: 8,
                                    padding: 10,
                                    fontSize: 12.5,
                                    lineHeight: 18,
                                    color: theme.text1,
                                    backgroundColor: theme.sub,
                                    borderWidth: StyleSheet.hairlineWidth,
                                    borderColor: theme.border,
                                    textAlignVertical: 'top',
                                  }}
                                />
                                <View style={{ flexDirection: 'row', justifyContent: 'flex-end', gap: 8 }}>
                                  <GlassButton
                                    theme={theme}
                                    variant="glass"
                                    size="sm"
                                    disabled={clarifySyncSending}
                                    label="取消"
                                    onPress={() => setClarifySyncOpen(false)}
                                  />
                                  <GlassButton
                                    theme={theme}
                                    variant="primary"
                                    size="sm"
                                    disabled={clarifySyncSending}
                                    label={clarifySyncSending ? '发送中…' : clarifySyncTarget === 'dingtalk' ? '发送到钉钉' : '发布云效评论'}
                                    onPress={() => void handleSendClarificationSync()}
                                  />
                                </View>
                              </View>
                            )}
                          </>
                        )}
                      </View>
                    );
                  })()}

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

                  {/* Self-only or single-colleague direct handoff recommendation */}
                  {isSelfOnlyProposal && existingChildren.length === 0 && !isSplitChild && (
                    <View style={[styles.infoStrip, { backgroundColor: theme.okSoft, borderColor: theme.okBorder }]}>
                      <View style={{ flex: 1 }}>
                        <Text style={{ color: theme.ok, fontSize: 12.5, fontWeight: '700' }}>
                          仅本人开发，推荐直接用{isNonYxTask ? '原任务' : '原需求单'}
                        </Text>
                      </View>
                      <GlassButton
                        theme={theme}
                        variant="success"
                        size="sm"
                        label="标为不拆"
                        disabled={effectiveLoading || applying}
                        onPress={() => void handleMarkReviewed(true, `AI分析仅本人开发，直接用${isNonYxTask ? '原任务' : '原需求单'}`)}
                      />
                    </View>
                  )}
                  {!isSelfOnlyProposal && isSingleColleagueProposal && existingChildren.length === 0 && !isSplitChild && (
                    <View style={[styles.infoStrip, { backgroundColor: theme.okSoft, borderColor: theme.okBorder }]}>
                      <View style={{ flex: 1 }}>
                        <Text style={{ color: theme.ok, fontSize: 12.5, fontWeight: '700' }}>
                          仅需 {singleColleagueName} 独立负责，可直接转派原单
                        </Text>
                      </View>
                      <GlassButton
                        theme={theme}
                        variant="success"
                        size="sm"
                        label="不拆并转派"
                        disabled={effectiveLoading || applying}
                        onPress={openHandoffSheet}
                      />
                    </View>
                  )}

                  {/* Proposed Subtask Cards */}
                  {items.map((it, idx) => {
                    const rm = splitRoleMeta(it.role, activeRoleOptions);
                    const roleColor = splitRoleToneColor(rm.tone, theme.mode);
                    const showCollab = isReqMode;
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
                        ? formatSplitDepOptionLabel(items[it.dependsOnIndex], it.dependsOnIndex, isReqMode, activeRoleOptions)
                        : '可并行';
                    const yxPrev = yxPreviewState[idx] || { open: false, tab: 'preview' as const };
                    const isCustomYx = Boolean(String(it.yunxiaoDescription || '').trim());
                    const effectiveYxMd = yxPrev.open ? getEffectiveYunxiaoSubtaskDesc(task, it) : '';

                    return (
                      <GlassSurface
                        key={idx}
                        theme={theme}
                        strong
                        blur={false}
                        radius={RADIUS.lg}
                        style={[
                          it.locked ? { borderColor: theme.accent } : undefined,
                          { borderLeftWidth: 3, borderLeftColor: roleColor },
                        ]}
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
                                  style={[
                                    styles.selChip,
                                    {
                                      flexDirection: 'row',
                                      alignItems: 'center',
                                      gap: 5,
                                      backgroundColor: `${roleColor}18`,
                                      borderColor: `${roleColor}55`,
                                    },
                                  ]}
                                >
                                  <View style={{ width: 6, height: 6, borderRadius: 3, backgroundColor: roleColor }} />
                                  <Text style={{ color: theme.text1, fontSize: 11.5, fontWeight: '600' }}>
                                    {rm.label} ▾
                                  </Text>
                                </Pressable>
                              )}
                            </View>
                            <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                              <Pressable
                                onPress={() => updateItem(idx, { locked: !it.locked })}
                                style={[
                                  styles.iconPill,
                                  {
                                    backgroundColor: it.locked ? theme.accentSoft : theme.sub,
                                    borderColor: it.locked ? theme.accent : theme.border,
                                  },
                                ]}
                              >
                                <Ionicons
                                  name={it.locked ? 'lock-closed' : 'lock-open-outline'}
                                  size={14}
                                  color={it.locked ? theme.accent : theme.text3}
                                />
                              </Pressable>
                              {items.length > 1 && (
                                <>
                                  <Pressable
                                    disabled={idx === 0}
                                    onPress={() => moveItem(idx, -1)}
                                    style={[styles.iconPill, { backgroundColor: theme.sub, borderColor: theme.border, opacity: idx === 0 ? 0.35 : 1 }]}
                                  >
                                    <Ionicons name="arrow-up" size={14} color={theme.text2} />
                                  </Pressable>
                                  <Pressable
                                    disabled={idx === items.length - 1}
                                    onPress={() => moveItem(idx, 1)}
                                    style={[styles.iconPill, { backgroundColor: theme.sub, borderColor: theme.border, opacity: idx === items.length - 1 ? 0.35 : 1 }]}
                                  >
                                    <Ionicons name="arrow-down" size={14} color={theme.text2} />
                                  </Pressable>
                                </>
                              )}
                              <Pressable
                                onPress={() => deleteItem(idx)}
                                style={[styles.iconPill, { backgroundColor: theme.errSoft, borderColor: theme.errBorder }]}
                              >
                                <Ionicons name="trash-outline" size={14} color={theme.err} />
                              </Pressable>
                            </View>
                          </View>

                          {/* Editable Title */}
                          <TextInput
                            style={[styles.titleInput, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
                            value={it.title}
                            onChangeText={v => updateItem(idx, { title: v })}
                            multiline
                            scrollEnabled={false}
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

                                {canYX && it.createYunxiao && (() => {
                                  const curCat =
                                    it.workitemCategory === 'Req'
                                      ? 'Req'
                                      : it.workitemCategory === 'Bug'
                                        ? 'Bug'
                                        : 'Task';
                                  const catTypes = getSplitTypesForCat(proposal, curCat);
                                  const resolvedWt = resolveSplitTypeForCat(
                                    proposal,
                                    curCat,
                                    it.workitemTypeId || '',
                                  );
                                  const wtName = it.workitemTypeName || resolvedWt.name;
                                  const subConstrained = !isNonYxTask && hasSplitSubConstraint(proposal);
                                  const typeSubCompatible =
                                    !subConstrained ||
                                    isSplitTypeSubCompatible(proposal, curCat, it.workitemTypeId || '');
                                  const curSprintObj = sprints.find(s => s.id === it.sprintId);
                                  const curSprintLbl = curSprintObj?.name || it.sprintName || '';
                                  const extraCnt =
                                    (it.versionIds?.length || 0) +
                                    (it.participantIds?.length || 0) +
                                    (it.trackerIds?.length || 0) +
                                    (it.verifierId ? 1 : 0);
                                  return (
                                    <>
                                      <Pressable
                                        onPress={() => setPicker({ kind: 'category', idx })}
                                        style={[
                                          styles.selChip,
                                          {
                                            backgroundColor:
                                              catTypes.length === 0 && !typeSubCompatible
                                                ? theme.warnSoft
                                                : theme.sub,
                                            borderColor:
                                              catTypes.length === 0 && !typeSubCompatible
                                                ? theme.warnBorder
                                                : theme.border,
                                          },
                                        ]}
                                      >
                                        <Text
                                          style={{
                                            color:
                                              catTypes.length === 0 && !typeSubCompatible
                                                ? theme.warn
                                                : theme.text2,
                                            fontSize: 12,
                                            fontWeight: '600',
                                          }}
                                        >
                                          {curCat === 'Req'
                                            ? '需求'
                                            : curCat === 'Bug'
                                              ? '缺陷'
                                              : '任务'}
                                          {catTypes.length === 0 && !typeSubCompatible
                                            ? '（仅关联）'
                                            : ''}{' '}
                                          ▾
                                        </Text>
                                      </Pressable>

                                      {catTypes.length > 0 && (
                                        <Pressable
                                          onPress={() => setPicker({ kind: 'workitemType', idx })}
                                          style={[
                                            styles.selChip,
                                            {
                                              backgroundColor: typeSubCompatible
                                                ? theme.accentSoft
                                                : theme.warnSoft,
                                              borderColor: typeSubCompatible
                                                ? theme.accentBorder
                                                : theme.warnBorder,
                                            },
                                          ]}
                                        >
                                          <Text
                                            style={{
                                              color: typeSubCompatible ? theme.accent : theme.warn,
                                              fontSize: 12,
                                              fontWeight: '600',
                                              maxWidth: 160,
                                            }}
                                            numberOfLines={1}
                                          >
                                            {typeSubCompatible ? wtName : `${wtName}（仅关联）`} ▾
                                          </Text>
                                        </Pressable>
                                      )}

                                      {sprints.length > 0 && (
                                        <Pressable
                                          onPress={() => setPicker({ kind: 'sprint', idx })}
                                          style={[
                                            styles.selChip,
                                            {
                                              backgroundColor: curSprintLbl ? theme.accentSoft : theme.sub,
                                              borderColor: curSprintLbl ? theme.accentBorder : theme.border,
                                            },
                                          ]}
                                        >
                                          <Ionicons
                                            name="repeat-outline"
                                            size={12}
                                            color={curSprintLbl ? theme.accent : theme.text3}
                                          />
                                          <Text
                                            style={{
                                              color: curSprintLbl ? theme.accent : theme.text2,
                                              fontSize: 12,
                                              fontWeight: curSprintLbl ? '600' : '500',
                                              maxWidth: 130,
                                            }}
                                            numberOfLines={1}
                                          >
                                            {curSprintLbl || '迭代'} ▾
                                          </Text>
                                        </Pressable>
                                      )}

                                      <Pressable
                                        onPress={() => {
                                          setMemberSearch('');
                                          setPicker({ kind: 'extra', idx });
                                        }}
                                        style={[
                                          styles.selChip,
                                          {
                                            backgroundColor: extraCnt > 0 ? theme.accentSoft : theme.sub,
                                            borderColor: extraCnt > 0 ? theme.accentBorder : theme.border,
                                          },
                                        ]}
                                      >
                                        <Ionicons
                                          name="options-outline"
                                          size={12}
                                          color={extraCnt > 0 ? theme.accent : theme.text3}
                                        />
                                        <Text
                                          style={{
                                            color: extraCnt > 0 ? theme.accent : theme.text2,
                                            fontSize: 12,
                                            fontWeight: extraCnt > 0 ? '600' : '500',
                                          }}
                                        >
                                          {extraCnt > 0 ? `更多 (${extraCnt})` : '更多参数'}
                                        </Text>
                                      </Pressable>
                                    </>
                                  );
                                })()}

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

                              {canYX &&
                                it.createYunxiao &&
                                !isNonYxTask &&
                                hasSplitSubConstraint(proposal) &&
                                !isSplitTypeSubCompatible(
                                  proposal,
                                  it.workitemCategory === 'Req'
                                    ? 'Req'
                                    : it.workitemCategory === 'Bug'
                                      ? 'Bug'
                                      : 'Task',
                                  it.workitemTypeId || '',
                                ) && (
                                  <View
                                    style={{
                                      flexDirection: 'row',
                                      alignItems: 'center',
                                      gap: 5,
                                      paddingHorizontal: 8,
                                      paddingVertical: 5,
                                      borderRadius: RADIUS.sm,
                                      backgroundColor: theme.warnSoft,
                                      borderWidth: StyleSheet.hairlineWidth,
                                      borderColor: theme.warnBorder,
                                    }}
                                  >
                                    <Ionicons name="information-circle-outline" size={13} color={theme.warn} />
                                    <Text style={{ color: theme.warn, fontSize: 11.5, flex: 1 }}>
                                      当前父单不支持挂为子项，将建为关联项
                                    </Text>
                                  </View>
                                )}

                              <View style={{ flexDirection: 'row', gap: 10 }}>
                                {canYX && (
                                  <Pressable
                                    onPress={() => {
                                      const nextYx = !it.createYunxiao;
                                      const patch: Partial<SubtaskSplitItem> = { createYunxiao: nextYx };
                                      if (!nextYx && !it.createLocalTask) patch.createLocalTask = true;
                                      updateItem(idx, patch);
                                    }}
                                    style={styles.checkRow}
                                  >
                                    <Ionicons
                                      name={it.createYunxiao ? 'checkbox' : 'square-outline'}
                                      size={16}
                                      color={it.createYunxiao ? theme.accent : theme.text3}
                                    />
                                    <Text style={{ color: theme.text2, fontSize: 12 }}>
                                      {isNonYxTask ? '建云效单' : '建云效子单'}
                                    </Text>
                                  </Pressable>
                                )}
                                <Pressable
                                  onPress={() => {
                                    const nextLocal = !it.createLocalTask;
                                    const patch: Partial<SubtaskSplitItem> = { createLocalTask: nextLocal };
                                    if (!nextLocal && !(it.createYunxiao && canYX)) {
                                      if (canYX) patch.createYunxiao = true;
                                      else patch.createLocalTask = true;
                                    }
                                    updateItem(idx, patch);
                                  }}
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

                          {it.assigneeReason ? (
                            <View
                              style={{
                                flexDirection: 'row',
                                flexWrap: 'wrap',
                                alignItems: 'center',
                                gap: 6,
                                paddingHorizontal: 8,
                                paddingVertical: 5,
                                borderRadius: 7,
                                backgroundColor: theme.okSoft,
                                borderLeftWidth: 2,
                                borderLeftColor: theme.ok,
                              }}
                            >
                              <View
                                style={{
                                  paddingHorizontal: 5,
                                  paddingVertical: 1.5,
                                  borderRadius: 999,
                                  backgroundColor: theme.okBorder,
                                }}
                              >
                                <Text style={{ color: theme.ok, fontSize: 10, fontWeight: '600' }}>
                                  指派依据 · 仅本地
                                </Text>
                              </View>
                              <Text style={{ color: theme.text2, fontSize: 11.5, lineHeight: 16, flexShrink: 1 }}>
                                {it.assigneeReason}
                              </Text>
                            </View>
                          ) : null}
                          {it.rationale ? (
                            <Text style={{ color: theme.text3, fontSize: 11.5, lineHeight: 16 }}>
                              拆分依据：{it.rationale}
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

                          {/* Editable Description & Acceptance (Markdown preview by default when non-empty) */}
                          {(() => {
                            const descKey = `${idx}:description`;
                            const descMode: 'preview' | 'edit' =
                              fieldMdMode[descKey] ?? (String(it.description || '').trim() ? 'preview' : 'edit');
                            const accKey = `${idx}:acceptance`;
                            const accMode: 'preview' | 'edit' =
                              fieldMdMode[accKey] ?? (String(it.acceptance || '').trim() ? 'preview' : 'edit');
                            return (
                              <>
                                <View style={{ gap: 5 }}>
                                  <View style={styles.rowBetween}>
                                    <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6, flex: 1 }}>
                                      <Text style={[styles.lbl, { color: theme.text3 }]}>具体内容</Text>
                                      {isCustomYx && (
                                        <Text style={{ color: theme.warn, fontSize: 10.5 }} numberOfLines={1}>
                                          已自定义云效描述
                                        </Text>
                                      )}
                                    </View>
                                    <View style={[styles.yxTabTrack, { backgroundColor: theme.sub }]}>
                                      <Pressable
                                        onPress={() => setFieldMdMode(prev => ({ ...prev, [descKey]: 'preview' }))}
                                        style={[
                                          styles.yxTabBtn,
                                          descMode === 'preview' && { backgroundColor: theme.accentSoft },
                                        ]}
                                      >
                                        <Text
                                          style={{
                                            color: descMode === 'preview' ? theme.accent : theme.text3,
                                            fontSize: 11,
                                            fontWeight: '700',
                                          }}
                                        >
                                          预览
                                        </Text>
                                      </Pressable>
                                      <Pressable
                                        onPress={() => setFieldMdMode(prev => ({ ...prev, [descKey]: 'edit' }))}
                                        style={[
                                          styles.yxTabBtn,
                                          descMode === 'edit' && { backgroundColor: theme.accentSoft },
                                        ]}
                                      >
                                        <Text
                                          style={{
                                            color: descMode === 'edit' ? theme.accent : theme.text3,
                                            fontSize: 11,
                                            fontWeight: '700',
                                          }}
                                        >
                                          编辑
                                        </Text>
                                      </Pressable>
                                    </View>
                                  </View>
                                  {descMode === 'edit' ? (
                                    <TextInput
                                      style={[
                                        styles.descInput,
                                        { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 },
                                      ]}
                                      value={it.description}
                                      onChangeText={v => updateItem(idx, { description: v })}
                                      multiline
                                      scrollEnabled={false}
                                      placeholder="简明写清楚要做什么、需要对齐的接口或数据点（支持 Markdown）"
                                      placeholderTextColor={theme.text3}
                                    />
                                  ) : (
                                    <View
                                      style={[
                                        styles.descInput,
                                        { backgroundColor: theme.sub, borderColor: theme.border },
                                      ]}
                                    >
                                      {String(it.description || '').trim() ? (
                                        <MarkdownView theme={theme} content={it.description} compact taskId={task.id} />
                                      ) : (
                                        <Pressable onPress={() => setFieldMdMode(prev => ({ ...prev, [descKey]: 'edit' }))}>
                                          <Text style={{ color: theme.text3, fontSize: 12 }}>
                                            暂无具体内容，点「编辑」输入
                                          </Text>
                                        </Pressable>
                                      )}
                                    </View>
                                  )}
                                </View>

                                <View style={{ gap: 5 }}>
                                  <View style={styles.rowBetween}>
                                    <Text style={[styles.lbl, { color: theme.text3 }]}>验收要点（可选）</Text>
                                    <View style={[styles.yxTabTrack, { backgroundColor: theme.sub }]}>
                                      <Pressable
                                        onPress={() => setFieldMdMode(prev => ({ ...prev, [accKey]: 'preview' }))}
                                        style={[
                                          styles.yxTabBtn,
                                          accMode === 'preview' && { backgroundColor: theme.accentSoft },
                                        ]}
                                      >
                                        <Text
                                          style={{
                                            color: accMode === 'preview' ? theme.accent : theme.text3,
                                            fontSize: 11,
                                            fontWeight: '700',
                                          }}
                                        >
                                          预览
                                        </Text>
                                      </Pressable>
                                      <Pressable
                                        onPress={() => setFieldMdMode(prev => ({ ...prev, [accKey]: 'edit' }))}
                                        style={[
                                          styles.yxTabBtn,
                                          accMode === 'edit' && { backgroundColor: theme.accentSoft },
                                        ]}
                                      >
                                        <Text
                                          style={{
                                            color: accMode === 'edit' ? theme.accent : theme.text3,
                                            fontSize: 11,
                                            fontWeight: '700',
                                          }}
                                        >
                                          编辑
                                        </Text>
                                      </Pressable>
                                    </View>
                                  </View>
                                  {accMode === 'edit' ? (
                                    <TextInput
                                      style={[
                                        styles.accInput,
                                        { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 },
                                      ]}
                                      value={it.acceptance || ''}
                                      onChangeText={v => updateItem(idx, { acceptance: v })}
                                      multiline
                                      scrollEnabled={false}
                                      placeholder="完成后怎么核对（支持 Markdown）"
                                      placeholderTextColor={theme.text3}
                                    />
                                  ) : (
                                    <View
                                      style={[
                                        styles.accInput,
                                        { backgroundColor: theme.sub, borderColor: theme.border },
                                      ]}
                                    >
                                      {String(it.acceptance || '').trim() ? (
                                        <MarkdownView theme={theme} content={it.acceptance || ''} compact taskId={task.id} />
                                      ) : (
                                        <Pressable onPress={() => setFieldMdMode(prev => ({ ...prev, [accKey]: 'edit' }))}>
                                          <Text style={{ color: theme.text3, fontSize: 12 }}>
                                            暂无验收要点，点「编辑」输入
                                          </Text>
                                        </Pressable>
                                      )}
                                    </View>
                                  )}
                                </View>
                              </>
                            );
                          })()}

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
                                    {Array.isArray(it.attachments) && it.attachments.length > 0
                                      ? ` · ${it.attachments.length} 附件`
                                      : ''}
                                  </Text>
                                </Pressable>
                                {isCustomYx && (
                                  <View style={{ flexDirection: 'row', alignItems: 'center', gap: 8 }}>
                                    <Text style={{ color: theme.accent, fontSize: 11, fontWeight: '700' }}>已自定义</Text>
                                    <Pressable
                                      onPress={() => {
                                        updateItem(idx, { yunxiaoDescription: '' });
                                        setYxPreviewState(prev => ({
                                          ...prev,
                                          [idx]: { ...(prev[idx] || { open: true, tab: 'preview' }), draftText: undefined },
                                        }));
                                      }}
                                      hitSlop={6}
                                    >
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
                                      value={typeof yxPrev.draftText === 'string' ? yxPrev.draftText : effectiveYxMd}
                                      onChangeText={val => {
                                        const defMd = buildDefaultYunxiaoSubtaskDesc(task, it);
                                        setYxPreviewState(prev => ({
                                          ...prev,
                                          [idx]: { open: true, tab: 'edit', draftText: val },
                                        }));
                                        updateItem(idx, {
                                          yunxiaoDescription: val.trim() === defMd.trim() ? '' : val,
                                        });
                                      }}
                                      multiline
                                      scrollEnabled={false}
                                      placeholder="直接编辑同步到云效任务单的 Markdown 正文"
                                      placeholderTextColor={theme.text3}
                                    />
                                  ) : (
                                    <View style={{ padding: 10 }}>
                                      <MarkdownView theme={theme} content={effectiveYxMd} compact taskId={task.id} />
                                    </View>
                                  )}

                                  {/* Subtask Yunxiao Attachments (upload photo or pick original attachments) */}
                                  {(() => {
                                    const itemAtts = Array.isArray(it.attachments) ? it.attachments : [];
                                    const itemAttKeys = new Set(
                                      itemAtts.map(a => String(a.storedPath || '').replace(/\\/g, '/').toLowerCase()),
                                    );
                                    const availOrig = origAttachCandidates.filter(
                                      a => !itemAttKeys.has(String(a.storedPath || '').replace(/\\/g, '/').toLowerCase()),
                                    );
                                    return (
                                      <View
                                        style={{
                                          borderTopWidth: StyleSheet.hairlineWidth,
                                          borderTopColor: theme.border,
                                          paddingHorizontal: 10,
                                          paddingVertical: 8,
                                          gap: 6,
                                        }}
                                      >
                                        <View style={styles.rowBetween}>
                                          <Text style={{ color: theme.text3, fontSize: 11, fontWeight: '600' }}>
                                            同步附件{itemAtts.length > 0 ? ` (${itemAtts.length})` : ''}
                                          </Text>
                                          <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                                            {availOrig.length >= 2 && (
                                              <Pressable
                                                onPress={() => {
                                                  appendItemAttachments(idx, availOrig);
                                                  Haptics.selectionAsync().catch(() => {});
                                                }}
                                                style={[
                                                  styles.smallAction,
                                                  {
                                                    borderColor: theme.accentBorder,
                                                    backgroundColor: theme.accentSoft,
                                                    paddingVertical: 3.5,
                                                  },
                                                ]}
                                              >
                                                <Text style={{ color: theme.accent, fontSize: 11, fontWeight: '600' }}>
                                                  + 全部带入({availOrig.length})
                                                </Text>
                                              </Pressable>
                                            )}
                                            <Pressable
                                              onPress={() => void handleAttachItemPhoto(idx)}
                                              disabled={uploadingItemAttIdx !== null}
                                              style={[
                                                styles.smallAction,
                                                {
                                                  borderColor: theme.border,
                                                  backgroundColor: theme.sub,
                                                  paddingVertical: 3.5,
                                                },
                                              ]}
                                            >
                                              {uploadingItemAttIdx === idx ? (
                                                <ActivityIndicator size="small" color={theme.accent} />
                                              ) : (
                                                <Ionicons name="image-outline" size={12} color={theme.accent} />
                                              )}
                                              <Text style={{ color: theme.text2, fontSize: 11, fontWeight: '600' }}>
                                                上传图片
                                              </Text>
                                            </Pressable>
                                          </View>
                                        </View>

                                        {itemAtts.length > 0 && (
                                          <View style={styles.chipWrap}>
                                            {itemAtts.map((a, aIdx) => (
                                              <View
                                                key={`${a.storedPath}_${aIdx}`}
                                                style={[
                                                  styles.miniTag,
                                                  { backgroundColor: theme.sub, borderColor: theme.accentBorder },
                                                ]}
                                              >
                                                <Pressable
                                                  onPress={() => {
                                                    if (!a.storedPath) return;
                                                    Haptics.selectionAsync().catch(() => {});
                                                    if (a.isImage) {
                                                      openImagePreview(a.storedPath, { title: a.name, taskId: task.id });
                                                    } else {
                                                      openFilePreview(a.storedPath, { title: a.name, taskId: task.id });
                                                    }
                                                  }}
                                                  style={{ flexDirection: 'row', alignItems: 'center', gap: 4, maxWidth: 165 }}
                                                >
                                                  <Ionicons
                                                    name={a.isImage ? 'image-outline' : 'document-attach-outline'}
                                                    size={12}
                                                    color={theme.accent}
                                                  />
                                                  <Text style={{ color: theme.text1, fontSize: 11 }} numberOfLines={1}>
                                                    {a.name}
                                                  </Text>
                                                </Pressable>
                                                <Pressable onPress={() => removeItemAttachment(idx, aIdx)} hitSlop={6}>
                                                  <Ionicons name="close-circle" size={14} color={theme.text3} />
                                                </Pressable>
                                              </View>
                                            ))}
                                          </View>
                                        )}

                                        {availOrig.length > 0 && (
                                          <View style={styles.chipWrap}>
                                            {availOrig.map((a, oIdx) => (
                                              <Pressable
                                                key={`orig_${a.storedPath}_${oIdx}`}
                                                onPress={() => {
                                                  appendItemAttachments(idx, [a]);
                                                  Haptics.selectionAsync().catch(() => {});
                                                }}
                                                style={[
                                                  styles.miniTag,
                                                  {
                                                    backgroundColor: 'transparent',
                                                    borderColor: theme.border,
                                                    borderStyle: 'dashed',
                                                  },
                                                ]}
                                              >
                                                <Ionicons name="add" size={12} color={theme.text3} />
                                                <Text style={{ color: theme.text2, fontSize: 11, maxWidth: 155 }} numberOfLines={1}>
                                                  {a.name}
                                                </Text>
                                              </Pressable>
                                            ))}
                                          </View>
                                        )}
                                      </View>
                                    );
                                  })()}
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

            {/* Pinned Frosted Glass Footer Bar */}
            <View
              style={[
                styles.footer,
                {
                  borderTopColor: theme.glassBorder,
                  backgroundColor: theme.glassBgStrong,
                  paddingBottom: keyboardVisible ? 8 : Math.max(insets.bottom, 14),
                  overflow: 'hidden',
                },
              ]}
            >
              <GlassBlurLayer theme={theme} strong />
              <GlassTopSheen theme={theme} inset={12} />
              {stats.summaryHint ? (
                <Text
                  style={{
                    color: stats.unassignedOtherCount > 0 || stats.hasCycle ? theme.warn : theme.text3,
                    fontSize: 11.5,
                    marginBottom: 8,
                  }}
                  numberOfLines={2}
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
                  disabled={effectiveLoading || applying || syncingYunxiao}
                  onPress={addEmptyItem}
                />
                {!isSplitChild && task.source === 'yunxiao' && Boolean(task.externalId) && (
                  <GlassButton
                    theme={theme}
                    variant="glass"
                    size="sm"
                    icon="sync-outline"
                    label={syncingYunxiao ? '同步中' : '同步云效子单'}
                    disabled={effectiveLoading || applying || syncingYunxiao}
                    onPress={async () => {
                      if (syncingYunxiao) return;
                      setSyncingYunxiao(true);
                      try {
                        const res = await callRpc<{
                          addedCount?: number;
                          updatedCount?: number;
                          totalCount?: number;
                        }>(
                          'mobile.syncSplitChildrenFromYunxiao',
                          { taskId: task.id },
                          { idempotent: true, timeoutMs: 40_000 },
                        );
                        const added = Number(res?.addedCount || 0);
                        const updated = Number(res?.updatedCount || 0);
                        if (added > 0 && updated > 0) {
                          setBannerMsg(`已同步关联 ${added} 条云效子单，并刷新 ${updated} 条已有子单`);
                        } else if (added > 0) {
                          setBannerMsg(`已从云效同步关联 ${added} 条已有子单`);
                        } else if (updated > 0) {
                          setBannerMsg(`云效子单均已关联，已刷新 ${updated} 条状态`);
                        } else {
                          setBannerMsg('云效该需求下暂无关联 SUB 子单');
                        }
                        onReviewedChanged?.();
                      } catch (e) {
                        setBannerMsg(`同步云效子单失败：${e instanceof Error ? e.message : String(e)}`);
                      } finally {
                        setSyncingYunxiao(false);
                      }
                    }}
                  />
                )}
                {existingChildren.length === 0 && !isSplitChild && task.source === 'yunxiao' && (
                  <GlassButton
                    theme={theme}
                    variant="glass"
                    size="sm"
                    label="转派"
                    disabled={effectiveLoading || applying}
                    onPress={openHandoffSheet}
                  />
                )}
                {existingChildren.length === 0 && !isSplitChild && (
                  <GlassButton
                    theme={theme}
                    variant="glass"
                    size="sm"
                    label={task.splitReviewed ? '取消不拆' : '不拆'}
                    disabled={effectiveLoading || applying}
                    onPress={() =>
                      void handleMarkReviewed(
                        !task.splitReviewed,
                        task.splitReviewed ? '' : `评估后无需拆子单，直接用${isNonYxTask ? '原任务' : '原需求单'}`,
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
                  disabled={effectiveLoading || applying || stats.validCount === 0}
                  onPress={() => void handleApplySplit()}
                  style={{ flex: 1 }}
                />
              </View>
            </View>
          </KeyboardAvoidingView>

          {/* Picker BottomSheet (rendered via OverlayPortal zIndex 250 — zero nested Android Dialogs) */}
          <BottomSheet
            visible={picker !== null}
            zIndex={250}
            title={
              picker?.kind === 'role'
                ? '选择职能角色'
                : picker?.kind === 'assignee'
                  ? '选择负责人'
                  : picker?.kind === 'category'
                    ? '选择云效大类'
                    : picker?.kind === 'workitemType'
                      ? '选择工作项类型'
                      : picker?.kind === 'sprint'
                        ? '选择所属迭代'
                        : picker?.kind === 'sprint_all'
                          ? '统一设置全部子单迭代'
                          : picker?.kind === 'extra'
                            ? '更多云效参数'
                            : picker?.kind === 'project'
                              ? '选择目标云效项目'
                              : picker?.kind === 'manage_roles'
                                ? '自定义拆单端'
                                : picker?.kind === 'manage_members'
                                  ? '成员分工'
                                  : picker?.kind === 'handoff'
                                    ? '不拆并转派原单'
                                    : picker?.kind === 'more_actions'
                                    ? '更多操作'
                                    : '选择前置依赖'
            }
            theme={theme}
            onClose={() => setPicker(null)}
          >
            {picker?.kind === 'category' && (() => {
              const subConstrained = !isNonYxTask && hasSplitSubConstraint(proposal);
              const curIt = items[picker.idx];
              const curCat =
                curIt?.workitemCategory === 'Req'
                  ? 'Req'
                  : curIt?.workitemCategory === 'Bug'
                    ? 'Bug'
                    : 'Task';
              const curCompatible =
                !subConstrained ||
                isSplitTypeSubCompatible(proposal, curCat, curIt?.workitemTypeId || '');
              return (
                <View style={{ gap: 8, paddingBottom: 12 }}>
                  {(
                    [
                      ['Task', '任务 (Task)'],
                      ['Req', '需求 (Req)'],
                      ['Bug', '缺陷 (Bug)'],
                    ] as const
                  ).map(([catVal, catLbl]) => {
                    const active = (curIt?.workitemCategory || 'Task') === catVal;
                    const catSubCompatible =
                      !subConstrained || isSplitTypeSubCompatible(proposal, catVal);
                    const displayLbl = catSubCompatible ? catLbl : `${catLbl}（仅关联）`;
                    return (
                      <Pressable
                        key={catVal}
                        onPress={() => {
                          const wt = resolveSplitTypeForCat(proposal, catVal);
                          updateItem(picker.idx, {
                            workitemCategory: catVal,
                            workitemTypeId: wt.id,
                            workitemTypeName: wt.name,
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
                          {displayLbl}
                        </Text>
                        {active && <Ionicons name="checkmark" size={16} color={theme.accent} />}
                      </Pressable>
                    );
                  })}
                  {!curCompatible && (
                    <View
                      style={{
                        flexDirection: 'row',
                        alignItems: 'center',
                        gap: 6,
                        paddingHorizontal: 10,
                        paddingVertical: 7,
                        borderRadius: RADIUS.sm,
                        backgroundColor: theme.warnSoft,
                        borderWidth: StyleSheet.hairlineWidth,
                        borderColor: theme.warnBorder,
                      }}
                    >
                      <Ionicons name="information-circle-outline" size={14} color={theme.warn} />
                      <Text style={{ color: theme.warn, fontSize: 12, flex: 1 }}>
                        当前父单不支持挂为子项，将建为关联项
                      </Text>
                    </View>
                  )}
                </View>
              );
            })()}

            {picker?.kind === 'workitemType' && (() => {
              const curIt = items[picker.idx];
              const curCat =
                curIt?.workitemCategory === 'Req'
                  ? 'Req'
                  : curIt?.workitemCategory === 'Bug'
                    ? 'Bug'
                    : 'Task';
              const catTypes = getSplitTypesForCat(proposal, curCat);
              const resolvedWt = resolveSplitTypeForCat(proposal, curCat, curIt?.workitemTypeId || '');
              const activeId = curIt?.workitemTypeId || resolvedWt.id;
              const subConstrained = !isNonYxTask && hasSplitSubConstraint(proposal);
              const curCompatible =
                !subConstrained || isSplitTypeSubCompatible(proposal, curCat, activeId);
              return (
                <ScrollView style={{ maxHeight: 340 }}>
                  <View style={{ gap: 8, paddingBottom: 12 }}>
                    {catTypes.length === 0 ? (
                      <Text style={{ color: theme.text3, fontSize: 13, paddingVertical: 12 }}>
                        当前项目该分类下暂无可选子类型
                      </Text>
                    ) : (
                      catTypes.map(t => {
                        const active = activeId === t.id;
                        const tSubCompatible = !subConstrained || t.subCompatible === true;
                        const displayName = tSubCompatible ? t.name : `${t.name}（仅关联）`;
                        return (
                          <Pressable
                            key={t.id}
                            onPress={() => {
                              updateItem(picker.idx, {
                                workitemTypeId: t.id,
                                workitemTypeName: t.name,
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
                              {displayName}
                            </Text>
                            {active && <Ionicons name="checkmark" size={16} color={theme.accent} />}
                          </Pressable>
                        );
                      })
                    )}
                    {!curCompatible && (
                      <View
                        style={{
                          flexDirection: 'row',
                          alignItems: 'center',
                          gap: 6,
                          paddingHorizontal: 10,
                          paddingVertical: 7,
                          borderRadius: RADIUS.sm,
                          backgroundColor: theme.warnSoft,
                          borderWidth: StyleSheet.hairlineWidth,
                          borderColor: theme.warnBorder,
                        }}
                      >
                        <Ionicons name="information-circle-outline" size={14} color={theme.warn} />
                        <Text style={{ color: theme.warn, fontSize: 12, flex: 1 }}>
                          当前父单不支持挂为子项，将建为关联项
                        </Text>
                      </View>
                    )}
                  </View>
                </ScrollView>
              );
            })()}

            {(picker?.kind === 'sprint' || picker?.kind === 'sprint_all') && (() => {
              const isAll = picker.kind === 'sprint_all';
              const activeId = isAll ? effectiveDefaultSprintId : items[picker.idx]?.sprintId || '';
              const applyPick = (spId: string, spName: string) => {
                if (isAll) {
                  setDefaultSprintId(spId);
                  setItems(prev => {
                    const next = prev.map(it => ({ ...it, sprintId: spId, sprintName: spName }));
                    scheduleMobileDraftSync(next);
                    return next;
                  });
                } else {
                  updateItem(picker.idx, { sprintId: spId, sprintName: spName });
                }
                setPicker(null);
              };
              return (
                <ScrollView style={{ maxHeight: 360 }}>
                  <View style={{ gap: 8, paddingBottom: 12 }}>
                    <Pressable
                      onPress={() => applyPick('', '')}
                      style={[
                        styles.pickRow,
                        {
                          backgroundColor: !activeId ? theme.accentSoft : theme.sub,
                          borderColor: !activeId ? theme.accent : theme.border,
                        },
                      ]}
                    >
                      <Text style={{ color: !activeId ? theme.accent : theme.text1, fontSize: 14, fontWeight: '600' }}>
                        不指定迭代
                      </Text>
                      {!activeId && <Ionicons name="checkmark" size={16} color={theme.accent} />}
                    </Pressable>
                    {sprints.map(sp => {
                      const active = activeId === sp.id;
                      const stBadge = formatSprintBadge(sp.status);
                      return (
                        <Pressable
                          key={sp.id}
                          onPress={() => applyPick(sp.id, sp.name)}
                          style={[
                            styles.pickRow,
                            {
                              backgroundColor: active ? theme.accentSoft : theme.sub,
                              borderColor: active ? theme.accent : theme.border,
                            },
                          ]}
                        >
                          <View style={{ flex: 1, gap: 2 }}>
                            <Text style={{ color: active ? theme.accent : theme.text1, fontSize: 14, fontWeight: '600' }}>
                              {sp.name}
                            </Text>
                            {stBadge ? (
                              <Text style={{ color: sp.status === 'DOING' ? theme.ok : theme.text3, fontSize: 11.5 }}>
                                {stBadge}
                              </Text>
                            ) : null}
                          </View>
                          {active && <Ionicons name="checkmark" size={16} color={theme.accent} />}
                        </Pressable>
                      );
                    })}
                  </View>
                </ScrollView>
              );
            })()}

            {picker?.kind === 'extra' && (() => {
              const curIt = items[picker.idx];
              if (!curIt) return null;
              const vIds = Array.isArray(curIt.versionIds) ? curIt.versionIds : [];
              const pIds = Array.isArray(curIt.participantIds) ? curIt.participantIds : [];
              const tIds = Array.isArray(curIt.trackerIds) ? curIt.trackerIds : [];
              const verId = curIt.verifierId || '';
              const toggleInList = (
                field: 'versionIds' | 'participantIds' | 'trackerIds',
                id: string,
              ) => {
                const base = Array.isArray(curIt[field]) ? curIt[field]! : [];
                const next = base.includes(id) ? base.filter(x => x !== id) : [...base, id];
                updateItem(picker.idx, { [field]: next });
              };
              return (
                <View style={{ gap: 10, flexShrink: 1 }}>
                  {members.length > 8 && (
                    <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                      <TextInput
                        style={[styles.smInput, { flex: 1, backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
                        value={memberSearch}
                        onChangeText={setMemberSearch}
                        placeholder="筛选成员姓名…"
                        placeholderTextColor={theme.text3}
                      />
                      {memberSearch ? (
                        <Pressable onPress={() => setMemberSearch('')} hitSlop={8}>
                          <Ionicons name="close-circle" size={16} color={theme.text3} />
                        </Pressable>
                      ) : null}
                    </View>
                  )}
                  <ScrollView style={{ maxHeight: 340, flexShrink: 1 }} keyboardShouldPersistTaps="handled" keyboardDismissMode="on-drag">
                    <View style={{ gap: 14, paddingBottom: 14 }}>
                      {versions.length > 0 && (
                        <View style={{ gap: 6 }}>
                          <Text style={[styles.lbl, { color: theme.text2 }]}>
                            规划版本{vIds.length > 0 ? `（已选 ${vIds.length}）` : ''}
                          </Text>
                          <View style={styles.chipWrap}>
                            {versions.map(v => {
                              const active = vIds.includes(v.id);
                              return (
                                <Pressable
                                  key={v.id}
                                  onPress={() => toggleInList('versionIds', v.id)}
                                  style={[
                                    styles.selChip,
                                    {
                                      backgroundColor: active ? theme.accentSoft : theme.sub,
                                      borderColor: active ? theme.accent : theme.border,
                                    },
                                  ]}
                                >
                                  <Text style={{ color: active ? theme.accent : theme.text1, fontSize: 12, fontWeight: active ? '700' : '500' }}>
                                    {active ? '✓ ' : ''}
                                    {v.name}
                                  </Text>
                                </Pressable>
                              );
                            })}
                          </View>
                        </View>
                      )}

                      <View style={{ gap: 6 }}>
                        <Text style={[styles.lbl, { color: theme.text2 }]}>验证人（单选）</Text>
                        <View style={styles.chipWrap}>
                          <Pressable
                            onPress={() => updateItem(picker.idx, { verifierId: '' })}
                            style={[
                              styles.selChip,
                              {
                                backgroundColor: !verId ? theme.accentSoft : theme.sub,
                                borderColor: !verId ? theme.accent : theme.border,
                              },
                            ]}
                          >
                            <Text style={{ color: !verId ? theme.accent : theme.text2, fontSize: 12, fontWeight: '600' }}>
                              不指定
                            </Text>
                          </Pressable>
                          {filteredMembers.map(m => {
                            const active = verId === m.id;
                            return (
                              <Pressable
                                key={`v_${m.id}`}
                                onPress={() => updateItem(picker.idx, { verifierId: active ? '' : m.id })}
                                style={[
                                  styles.selChip,
                                  {
                                    backgroundColor: active ? theme.accentSoft : theme.sub,
                                    borderColor: active ? theme.accent : theme.border,
                                  },
                                ]}
                              >
                                <Text style={{ color: active ? theme.accent : theme.text1, fontSize: 12, fontWeight: active ? '700' : '500' }}>
                                  {active ? '✓ ' : ''}
                                  {m.name}
                                </Text>
                              </Pressable>
                            );
                          })}
                        </View>
                      </View>

                      <View style={{ gap: 6 }}>
                        <Text style={[styles.lbl, { color: theme.text2 }]}>
                          参与人（多选{pIds.length > 0 ? ` · 已选 ${pIds.length}` : ''}）
                        </Text>
                        <View style={styles.chipWrap}>
                          {filteredMembers.map(m => {
                            const active = pIds.includes(m.id);
                            return (
                              <Pressable
                                key={`p_${m.id}`}
                                onPress={() => toggleInList('participantIds', m.id)}
                                style={[
                                  styles.selChip,
                                  {
                                    backgroundColor: active ? theme.accentSoft : theme.sub,
                                    borderColor: active ? theme.accent : theme.border,
                                  },
                                ]}
                              >
                                <Text style={{ color: active ? theme.accent : theme.text1, fontSize: 12, fontWeight: active ? '700' : '500' }}>
                                  {active ? '✓ ' : ''}
                                  {m.name}
                                </Text>
                              </Pressable>
                            );
                          })}
                        </View>
                      </View>

                      <View style={{ gap: 6 }}>
                        <Text style={[styles.lbl, { color: theme.text2 }]}>
                          抄送（多选{tIds.length > 0 ? ` · 已选 ${tIds.length}` : ''}）
                        </Text>
                        <View style={styles.chipWrap}>
                          {filteredMembers.map(m => {
                            const active = tIds.includes(m.id);
                            return (
                              <Pressable
                                key={`t_${m.id}`}
                                onPress={() => toggleInList('trackerIds', m.id)}
                                style={[
                                  styles.selChip,
                                  {
                                    backgroundColor: active ? theme.accentSoft : theme.sub,
                                    borderColor: active ? theme.accent : theme.border,
                                  },
                                ]}
                              >
                                <Text style={{ color: active ? theme.accent : theme.text1, fontSize: 12, fontWeight: active ? '700' : '500' }}>
                                  {active ? '✓ ' : ''}
                                  {m.name}
                                </Text>
                              </Pressable>
                            );
                          })}
                        </View>
                      </View>
                    </View>
                  </ScrollView>
                  <GlassButton
                    theme={theme}
                    variant="primary"
                    size="sm"
                    label="完成"
                    onPress={() => setPicker(null)}
                  />
                </View>
              );
            })()}

            {picker?.kind === 'project' && (
              <ScrollView style={{ maxHeight: 340 }}>
                <View style={{ gap: 8, paddingBottom: 12 }}>
                  {(proposal?.yunxiaoProjects || []).map(p => {
                    const active = (yunxiaoProjectId || proposal?.yunxiaoProjectId || '') === p.id;
                    return (
                      <Pressable
                        key={p.id}
                        onPress={() => void handleSelectYunxiaoProject(p.id)}
                        style={[
                          styles.pickRow,
                          {
                            backgroundColor: active ? theme.accentSoft : theme.sub,
                            borderColor: active ? theme.accent : theme.border,
                          },
                        ]}
                      >
                        <Text style={{ color: active ? theme.accent : theme.text1, fontSize: 14, fontWeight: '600' }}>
                          {p.name}
                        </Text>
                        {active && <Ionicons name="checkmark" size={16} color={theme.accent} />}
                      </Pressable>
                    );
                  })}
                </View>
              </ScrollView>
            )}
            {picker?.kind === 'handoff' && (() => {
              const q = handoffSearch.trim();
              const filtered = q
                ? handoffCandidates
                    .map(c => ({ c, score: fuzzyMatchMemberScore(q, c.name, c.hint, c.id) }))
                    .filter(x => x.score > 0)
                    .sort((a, b) => b.score - a.score)
                    .map(x => x.c)
                : handoffCandidates;
              const selIdLow = handoffAssigneeId.trim().toLowerCase();
              const selNameLow = handoffAssigneeName.trim().toLowerCase();
              const canConfirm = Boolean(handoffAssigneeId.trim() || handoffAssigneeName.trim());
              return (
                <View style={{ gap: 10, paddingBottom: 14, flexShrink: 1 }}>
                  {handoffCandidates.length > 5 && (
                    <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                      <TextInput
                        value={handoffSearch}
                        onChangeText={setHandoffSearch}
                        placeholder="搜索成员姓名或分工…"
                        placeholderTextColor={theme.text3}
                        style={[
                          styles.smInput,
                          { flex: 1, color: theme.text1, backgroundColor: theme.sub, borderColor: theme.border },
                        ]}
                      />
                      {handoffSearch ? (
                        <Pressable onPress={() => setHandoffSearch('')} hitSlop={8}>
                          <Ionicons name="close-circle" size={16} color={theme.text3} />
                        </Pressable>
                      ) : null}
                    </View>
                  )}
                  <ScrollView style={{ maxHeight: 220, flexShrink: 1 }} keyboardShouldPersistTaps="handled" keyboardDismissMode="on-drag">
                    <View style={{ gap: 6 }}>
                      {filtered.length === 0 ? (
                        <Text style={{ color: theme.text3, fontSize: 12.5, textAlign: 'center', paddingVertical: 14 }}>
                          {handoffCandidates.length > 0 ? '无匹配成员' : '暂无可选云效成员'}
                        </Text>
                      ) : (() => {
                        const profs = filtered.filter(c => c.scope === 'profile');
                        const projs = filtered.filter(c => c.scope === 'project');
                        const orgs = filtered.filter(c => c.scope === 'org');
                        const renderCand = (c: (typeof filtered)[number]) => {
                          const selected =
                            (selIdLow && c.id && c.id.toLowerCase() === selIdLow) ||
                            (!selIdLow && selNameLow && c.name.toLowerCase() === selNameLow);
                          return (
                            <Pressable
                              key={c.id || c.name}
                              onPress={() => {
                                setHandoffAssigneeId(c.id);
                                setHandoffAssigneeName(c.name);
                              }}
                              style={[
                                styles.pickRow,
                                {
                                  backgroundColor: selected ? theme.accentSoft : theme.sub,
                                  borderColor: selected ? theme.accentBorder : theme.border,
                                  flexDirection: 'column',
                                  alignItems: 'flex-start',
                                  gap: 3,
                                },
                              ]}
                            >
                              <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                                <Text style={{ color: theme.text1, fontSize: 14, fontWeight: '700' }}>
                                  {c.name}
                                </Text>
                                {c.isProfile ? (
                                  <Text
                                    style={{
                                      color: theme.ok,
                                      fontSize: 10.5,
                                      fontWeight: '600',
                                      backgroundColor: theme.okSoft,
                                      paddingHorizontal: 6,
                                      paddingVertical: 1,
                                      borderRadius: 4,
                                    }}
                                  >
                                    分工成员
                                  </Text>
                                ) : null}
                              </View>
                              {c.hint ? (
                                <Text style={{ color: theme.text3, fontSize: 11.5 }} numberOfLines={1}>
                                  {c.hint}
                                </Text>
                              ) : null}
                            </Pressable>
                          );
                        };
                        return (
                          <>
                            {profs.length > 0 && (
                              <>
                                <Text style={{ color: theme.text3, fontSize: 11.5, fontWeight: '700', marginTop: 2 }}>
                                  已配置分工 · {profs.length}
                                </Text>
                                {profs.map(renderCand)}
                              </>
                            )}
                            {projs.length > 0 && (
                              <>
                                <Text style={{ color: theme.text3, fontSize: 11.5, fontWeight: '700', marginTop: 4 }}>
                                  本项目成员 · {projs.length}
                                </Text>
                                {projs.map(renderCand)}
                              </>
                            )}
                            {orgs.length > 0 && (
                              <>
                                <Text style={{ color: theme.text3, fontSize: 11.5, fontWeight: '700', marginTop: 4 }}>
                                  其他组织成员 · {orgs.length}
                                </Text>
                                {orgs.map(renderCand)}
                              </>
                            )}
                          </>
                        );
                      })()}
                    </View>
                  </ScrollView>
                  {(() => {
                    const handoffSources = getHandoffCommentSources();
                    const activeKeySet = new Set(handoffSourceKeys);
                    const allSelected = handoffSources.length > 0 && handoffSources.every(s => activeKeySet.has(s.key));
                    return (
                      <View style={{ gap: 6 }}>
                        <View style={{ flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between', gap: 8 }}>
                          <Text style={{ color: theme.text2, fontSize: 12, fontWeight: '600' }}>
                            同步云效评论{handoffNote.trim() ? `（${handoffNote.trim().length} 字）` : ''}
                          </Text>
                          <View style={{ flexDirection: 'row', alignItems: 'center', gap: 10 }}>
                            {handoffSources.length > 1 && !allSelected && (
                              <Pressable
                                hitSlop={6}
                                onPress={() => {
                                  const allKeys = handoffSources.map(s => s.key);
                                  setHandoffSourceKeys(allKeys);
                                  setHandoffNote(composeHandoffCommentFromKeys(allKeys));
                                }}
                              >
                                <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '600' }}>全选</Text>
                              </Pressable>
                            )}
                            {Boolean(handoffNote.trim()) && (
                              <Pressable hitSlop={6} onPress={() => setHandoffPreview(v => !v)}>
                                <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '600' }}>
                                  {handoffPreview ? '编辑' : '预览'}
                                </Text>
                              </Pressable>
                            )}
                            {Boolean(handoffNote.trim()) && (
                              <Pressable
                                hitSlop={6}
                                onPress={() => {
                                  setHandoffSourceKeys([]);
                                  setHandoffNote('');
                                  setHandoffPreview(false);
                                }}
                              >
                                <Text style={{ color: theme.text3, fontSize: 11.5 }}>清空</Text>
                              </Pressable>
                            )}
                          </View>
                        </View>
                        {handoffSources.length > 0 && (
                          <View style={{ flexDirection: 'row', flexWrap: 'wrap', gap: 6 }}>
                            {handoffSources.map(src => {
                              const on = activeKeySet.has(src.key);
                              return (
                                <Pressable
                                  key={src.key}
                                  onPress={() => {
                                    const nextSet = new Set(handoffSourceKeys);
                                    if (nextSet.has(src.key)) nextSet.delete(src.key);
                                    else nextSet.add(src.key);
                                    const nextKeys = [...nextSet];
                                    setHandoffSourceKeys(nextKeys);
                                    setHandoffNote(composeHandoffCommentFromKeys(nextKeys));
                                  }}
                                  style={{
                                    paddingHorizontal: 8,
                                    paddingVertical: 4,
                                    borderRadius: 6,
                                    borderWidth: StyleSheet.hairlineWidth,
                                    borderColor: on ? theme.accentBorder : theme.border,
                                    backgroundColor: on ? theme.accentSoft : theme.sub,
                                  }}
                                >
                                  <Text style={{ color: on ? theme.accent : theme.text2, fontSize: 11.5, fontWeight: on ? '600' : '400' }}>
                                    {on ? '☑ ' : '☐ '}
                                    {src.label}
                                  </Text>
                                </Pressable>
                              );
                            })}
                          </View>
                        )}
                        {handoffPreview && handoffNote.trim() ? (
                          <ScrollView
                            style={{
                              maxHeight: 190,
                              minHeight: 100,
                              paddingHorizontal: 10,
                              paddingVertical: 8,
                              borderRadius: RADIUS.sm,
                              borderWidth: StyleSheet.hairlineWidth,
                              borderColor: theme.border,
                              backgroundColor: theme.sub,
                            }}
                          >
                            <MarkdownView theme={theme} content={handoffNote} compact taskId={task.id} />
                          </ScrollView>
                        ) : (
                          <TextInput
                            value={handoffNote}
                            onChangeText={setHandoffNote}
                            multiline
                            numberOfLines={5}
                            textAlignVertical="top"
                            placeholder="可选：勾选上方分析模块或手动输入，转派时同步发布为云效评论（支持 Markdown）"
                            placeholderTextColor={theme.text3}
                            style={[
                              styles.smInput,
                              {
                                color: theme.text1,
                                backgroundColor: theme.sub,
                                borderColor: theme.border,
                                minHeight: 100,
                                maxHeight: 190,
                                paddingTop: 8,
                                paddingBottom: 8,
                              },
                            ]}
                          />
                        )}
                      </View>
                    );
                  })()}
                  <View style={{ flexDirection: 'row', gap: 8 }}>
                    <GlassButton
                      theme={theme}
                      variant="glass"
                      size="sm"
                      label="取消"
                      onPress={() => setPicker(null)}
                    />
                    <GlassButton
                      theme={theme}
                      variant="primary"
                      size="sm"
                      label={
                        applying
                          ? '转派中…'
                          : canConfirm
                            ? (handoffNote.trim()
                                ? `转派并评论给 ${handoffAssigneeName || handoffAssigneeId}`
                                : `确认转派给 ${handoffAssigneeName || handoffAssigneeId}`)
                            : '请选择负责人'
                      }
                      disabled={!canConfirm || applying}
                      onPress={() => void handleHandoffWithoutSplit(handoffAssigneeId, handoffAssigneeName, handoffNote)}
                      style={{ flex: 1 }}
                    />
                  </View>
                </View>
              );
            })()}
            {picker?.kind === 'more_actions' && (
              <View style={{ gap: 8, paddingBottom: 12 }}>
                {isReqMode && (
                  <Pressable
                    onPress={() => {
                      setPicker(null);
                      void runSplit(true, false, { analyzeOnly: true });
                    }}
                    style={[styles.pickRow, { backgroundColor: theme.sub, borderColor: theme.border }]}
                  >
                    <View style={{ flexDirection: 'row', alignItems: 'center', gap: 8 }}>
                      <Ionicons name="help-circle-outline" size={16} color={theme.text2} />
                      <Text style={{ color: theme.text1, fontSize: 14, fontWeight: '600' }}>仅做需求预审（识别待澄清点）</Text>
                    </View>
                  </Pressable>
                )}
                <Pressable
                  onPress={() => {
                    setPicker(null);
                    void runSplit(false, false);
                  }}
                  style={[styles.pickRow, { backgroundColor: theme.sub, borderColor: theme.border }]}
                >
                  <View style={{ flexDirection: 'row', alignItems: 'center', gap: 8 }}>
                    <Ionicons name="flash-outline" size={16} color={theme.text2} />
                    <Text style={{ color: theme.text1, fontSize: 14, fontWeight: '600' }}>按规则快速拆单</Text>
                  </View>
                </Pressable>
                {hasResults && (
                  <Pressable
                    onPress={() => {
                      setPicker(null);
                      void runSplit(true, true);
                    }}
                    style={[styles.pickRow, { backgroundColor: theme.sub, borderColor: theme.border }]}
                  >
                    <View style={{ flexDirection: 'row', alignItems: 'center', gap: 8 }}>
                      <Ionicons name="refresh-outline" size={16} color={theme.text2} />
                      <Text style={{ color: theme.text1, fontSize: 14, fontWeight: '600' }}>放弃当前结果重拆</Text>
                    </View>
                  </Pressable>
                )}
                {hasResults && (
                  <Pressable
                    onPress={() => {
                      cancelPendingDraftSync();
                      setPicker(null);
                      setItems([]);
                      setHistory([]);
                      setYxPreviewState({});
    setFieldMdMode({});
                      setProposal(prev =>
                        prev
                          ? {
                              ...prev,
                              items: [],
                              rationale: '',
                              warnings: [],
                              clarification: null,
                              codeInspected: false,
                              inspectedRepos: [],
                            }
                          : prev,
                      );
                      SPLIT_DRAFTS.delete(task.id);
                      if (activeJob?.status === 'ready') {
                        void callRpc<{ jobs?: SplitJobSummary[] }>('mobile.dismissSplitJob', {
                          taskId: task.id,
                        })
                          .then(r => {
                            if (Array.isArray(r?.jobs)) onJobsUpdated?.(r.jobs);
                          })
                          .catch(() => {});
                      }
                      setComposerExpanded(true);
                    }}
                    style={[styles.pickRow, { backgroundColor: theme.sub, borderColor: theme.border }]}
                  >
                    <View style={{ flexDirection: 'row', alignItems: 'center', gap: 8 }}>
                      <Ionicons name="trash-outline" size={16} color={theme.err} />
                      <Text style={{ color: theme.err, fontSize: 14, fontWeight: '600' }}>清空当前方案</Text>
                    </View>
                  </Pressable>
                )}
              </View>
            )}

            {picker?.kind === 'manage_members' && (
              <SplitMembersSheet
                theme={theme}
                initialProfiles={activeMemberProfiles}
                roleOptions={activeRoleOptions}
                projectMembers={members}
                onSave={handleSaveMemberProfiles}
              />
            )}

            {picker?.kind === 'manage_roles' && (
              <SplitRolesSheet
                theme={theme}
                initialRoles={activeRoleOptions}
                onSave={handleSaveSplitRoles}
              />
            )}

            {picker?.kind === 'role' && (
              <ScrollView style={{ maxHeight: 340 }} keyboardShouldPersistTaps="handled">
                <View style={{ gap: 8, paddingBottom: 12 }}>
                  {activeRoleOptions.map(r => {
                    const active = items[picker.idx]?.role === r.value;
                    const dotColor = splitRoleToneColor(r.tone, theme.mode);
                    return (
                      <Pressable
                        key={r.value}
                        onPress={() => {
                          const savedA = proposal?.savedRoleAssignees?.[r.value];
                          const nextOwner = r.owner;
                          const curIt = items[picker.idx];
                          updateItem(picker.idx, {
                            role: r.value,
                            roleLabel: r.label,
                            ownerScope: nextOwner,
                            assigneeReason: '',
                            assigneeId:
                              nextOwner === 'self'
                                ? proposal?.currentUserId || ''
                                : savedA?.id || '',
                            assigneeName:
                              nextOwner === 'self'
                                ? proposal?.currentUserName || ''
                                : savedA?.name || '',
                            createLocalTask: nextOwner === 'self' || !(canYX && Boolean(curIt?.createYunxiao)),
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
                        <View style={{ flexDirection: 'row', alignItems: 'center', gap: 8 }}>
                          <View style={{ width: 7, height: 7, borderRadius: 3.5, backgroundColor: dotColor }} />
                          <Text style={{ color: active ? theme.accent : theme.text1, fontSize: 14, fontWeight: '600' }}>
                            {r.label}
                          </Text>
                        </View>
                        {active && <Ionicons name="checkmark" size={16} color={theme.accent} />}
                      </Pressable>
                    );
                  })}
                </View>
              </ScrollView>
            )}

            {picker?.kind === 'assignee' && (() => {
              const curIt = items[picker.idx];
              const curRole = String(curIt?.role || '').toLowerCase();
              const curRoleMeta = splitRoleMeta(curRole, activeRoleOptions);
              const roleDotColor = splitRoleToneColor(curRoleMeta.tone, theme.mode);
              const roleMatchedMembers: Array<{ m: TaskMemberOption; resp: string }> = [];
              const roleMemberIds = new Set<string>();
              if (curRole) {
                activeMemberProfiles
                  .filter(mp => (mp.roles || []).some(rk => String(rk).toLowerCase() === curRole))
                  .forEach(mp => {
                    const hit =
                      (mp.id && filteredMembers.find(m => m.id === mp.id)) ||
                      (mp.name &&
                        filteredMembers.find(
                          m => String(m.name || '').trim().toLowerCase() === String(mp.name).trim().toLowerCase(),
                        ));
                    if (hit && !roleMemberIds.has(hit.id)) {
                      roleMemberIds.add(hit.id);
                      roleMatchedMembers.push({ m: hit, resp: mp.responsibility || '' });
                    }
                  });
              }
              const restMembers = filteredMembers.filter(m => !roleMemberIds.has(m.id));
              const selectMember = (m: TaskMemberOption) => {
                const isMe = m.id === proposal?.currentUserId || m.role === '我';
                updateItem(picker.idx, {
                  assigneeId: m.id,
                  assigneeName: m.name,
                  assigneeReason: '',
                  ownerScope: isMe ? 'self' : 'other',
                  createLocalTask: isMe || !(canYX && Boolean(curIt?.createYunxiao)),
                });
                setPicker(null);
              };
              return (
                <View style={{ gap: 10, flexShrink: 1 }}>
                  <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                    <TextInput
                      style={[styles.smInput, { flex: 1, backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
                      value={memberSearch}
                      onChangeText={setMemberSearch}
                      placeholder="搜索云效项目成员姓名…"
                      placeholderTextColor={theme.text3}
                    />
                    {memberSearch ? (
                      <Pressable onPress={() => setMemberSearch('')} hitSlop={8}>
                        <Ionicons name="close-circle" size={16} color={theme.text3} />
                      </Pressable>
                    ) : null}
                  </View>
                  <ScrollView style={{ maxHeight: 320, flexShrink: 1 }} keyboardShouldPersistTaps="handled" keyboardDismissMode="on-drag">
                    <View style={{ gap: 7, paddingBottom: 12 }}>
                      {(() => {
                        const isSelfSelected =
                          curIt?.ownerScope === 'self' &&
                          (!curIt?.assigneeId || curIt.assigneeId === proposal?.currentUserId);
                        return (
                          <Pressable
                            onPress={() => {
                              updateItem(picker.idx, {
                                assigneeId: proposal?.currentUserId || '',
                                assigneeName: proposal?.currentUserName || '',
                                assigneeReason: '',
                                ownerScope: 'self',
                                createLocalTask: true,
                              });
                              setPicker(null);
                            }}
                            style={[
                              styles.pickRow,
                              {
                                backgroundColor: isSelfSelected ? theme.accentSoft : theme.sub,
                                borderColor: isSelfSelected ? theme.accent : theme.border,
                              },
                            ]}
                          >
                            <Text style={{ color: isSelfSelected ? theme.accent : theme.text1, fontSize: 14, fontWeight: '600' }}>
                              {proposal?.currentUserName ? `${proposal.currentUserName}（我）` : '默认自己'}
                            </Text>
                            {isSelfSelected && <Ionicons name="checkmark" size={16} color={theme.accent} />}
                          </Pressable>
                        );
                      })()}

                      {roleMatchedMembers.length === 0 && restMembers.length === 0 && memberSearch.trim() !== '' && (
                        <Text style={{ color: theme.text3, fontSize: 12.5, textAlign: 'center', paddingVertical: 14 }}>
                          无匹配成员
                        </Text>
                      )}

                      {roleMatchedMembers.length > 0 && (
                        <>
                          <View style={{ flexDirection: 'row', alignItems: 'center', gap: 5, marginTop: 4 }}>
                            <View style={{ width: 6, height: 6, borderRadius: 3, backgroundColor: roleDotColor }} />
                            <Text style={{ color: theme.text3, fontSize: 11.5, fontWeight: '700' }}>
                              本端分工 · {curRoleMeta.label}
                            </Text>
                          </View>
                          {roleMatchedMembers.map(({ m, resp }) => {
                            const active = curIt?.assigneeId === m.id;
                            const isMe = m.id === proposal?.currentUserId || m.role === '我';
                            return (
                              <Pressable
                                key={`rm_${m.id}`}
                                onPress={() => selectMember(m)}
                                style={[
                                  styles.pickRow,
                                  {
                                    backgroundColor: active ? theme.accentSoft : theme.sub,
                                    borderColor: active ? theme.accent : `${roleDotColor}55`,
                                  },
                                ]}
                              >
                                <View style={{ flex: 1, gap: 2 }}>
                                  <Text style={{ color: active ? theme.accent : theme.text1, fontSize: 14, fontWeight: '600' }}>
                                    {m.name}
                                    {isMe ? '（我）' : ''}
                                  </Text>
                                  {resp ? (
                                    <Text style={{ color: theme.text3, fontSize: 11.5 }} numberOfLines={1}>
                                      {resp}
                                    </Text>
                                  ) : null}
                                </View>
                                {active && <Ionicons name="checkmark" size={16} color={theme.accent} />}
                              </Pressable>
                            );
                          })}
                        </>
                      )}

                      {(() => {
                        const restProj = restMembers.filter(m => m?.role !== '组织成员');
                        const restOrg = restMembers.filter(m => m?.role === '组织成员');
                        const renderMemberRow = (m: TaskMemberOption) => {
                          const active = curIt?.assigneeId === m.id;
                          const isMe = m.id === proposal?.currentUserId || m.role === '我';
                          return (
                            <Pressable
                              key={m.id}
                              onPress={() => selectMember(m)}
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
                        };
                        return (
                          <>
                            {restProj.length > 0 && (
                              <>
                                {(roleMatchedMembers.length > 0 || restOrg.length > 0) && (
                                  <Text style={{ color: theme.text3, fontSize: 11.5, fontWeight: '700', marginTop: 4 }}>
                                    本项目成员 · {restProj.length}
                                  </Text>
                                )}
                                {restProj.map(renderMemberRow)}
                              </>
                            )}
                            {restOrg.length > 0 && (
                              <>
                                <Text style={{ color: theme.text3, fontSize: 11.5, fontWeight: '700', marginTop: 4 }}>
                                  其他组织成员 · {restOrg.length}
                                </Text>
                                {restOrg.map(renderMemberRow)}
                              </>
                            )}
                          </>
                        );
                      })()}
                    </View>
                  </ScrollView>
                </View>
              );
            })()}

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
                          {formatSplitDepOptionLabel(otherIt, j, isReqMode, activeRoleOptions)}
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
    borderWidth: StyleSheet.hairlineWidth,
  },
  miniTag: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    paddingHorizontal: 8,
    paddingVertical: 4,
    borderRadius: RADIUS.pill,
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
  configDrawer: {
    padding: 11,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    gap: 11,
  },
  smInput: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.sm,
    paddingHorizontal: 10,
    paddingVertical: 0,
    minHeight: 38,
    fontSize: 13,
    lineHeight: 18,
    textAlignVertical: 'center',
    includeFontPadding: false,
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
    width: 34,
    height: 34,
    borderRadius: 17,
    alignItems: 'center',
    justifyContent: 'center',
  },
  titleInput: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.sm,
    paddingHorizontal: 10,
    paddingVertical: 8.5,
    fontSize: 14.5,
    lineHeight: 20,
    fontWeight: '700',
    textAlignVertical: 'top',
  },
  checkRow: { flexDirection: 'row', alignItems: 'center', gap: 5 },
  descInput: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.sm,
    paddingHorizontal: 10,
    paddingVertical: 8,
    minHeight: 64,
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
    fontSize: 12.5,
    lineHeight: 18.5,
    textAlignVertical: 'top',
    fontFamily: Platform.select({ ios: 'Menlo', android: 'monospace', default: 'monospace' }),
  },
  footer: {
    paddingHorizontal: 14,
    paddingTop: 10,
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
