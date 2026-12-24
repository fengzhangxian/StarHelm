import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  ActivityIndicator,
  Alert,
  BackHandler,
  Clipboard,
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
import AsyncStorage from '@react-native-async-storage/async-storage';
import * as Haptics from 'expo-haptics';
import { Ionicons } from '@expo/vector-icons';
import { BottomSheet } from '../components/BottomSheet';
import { GlassButton, GlassSurface } from '../components/LiquidGlass';
import { InlineMarkdownText, MarkdownView } from '../components/MarkdownView';
import { DiffCodeView } from '../components/AgentOutputView';
import { usePreviewActions } from '../context/PreviewContext';
import { resolvePeerHostName } from '../utils/dispatchHelpers';
import { isLikelyLocalFilePath, parseLocalFileRef } from '../utils/fileRef';
import { RADIUS, type ThemePalette } from '../theme';
import type { CodeReviewFinding, CodeReviewItem, MobileSyncSpaceInfo, MobileTaskSummary, RepoEntry } from '../types';

const MONO_FONT = Platform.select({ ios: 'Menlo', android: 'monospace', default: 'monospace' });
const CR_REVIEWED_STORAGE_KEY = 'starhelm_cr_reviewed_files_v1';

interface DiffInlineFinding {
  index: number;
  severity: string;
  title: string;
  detail?: string;
  suggestion?: string;
  included?: boolean;
  line?: number;
}

type ExtendedCodeReviewItem = CodeReviewItem & {
  submittedAt?: string;
  submittedOpinion?: string;
  reviewRound?: number;
  draftCommentIds?: string[];
  publishedToYunxiao?: boolean;
  lastAction?: string;
  publishMessage?: string;
};

interface CodeReviewDetailScreenProps {
  theme: ThemePalette;
  item: CodeReviewItem;
  tasks?: MobileTaskSummary[];
  repos?: RepoEntry[];
  activeHostId?: string;
  syncSpace?: MobileSyncSpaceInfo | null;
  memberAliases?: Record<string, string> | null;
  online: boolean;
  diffText: string | null;
  diffError?: string;
  loadingDiff: boolean;
  loadingDetail?: boolean;
  submitting: boolean;
  generatingBrief?: boolean;
  linkSaving?: boolean;
  onBack: () => void;
  onLoadDiff: () => void;
  onLoadFileDiff: (filePath: string) => Promise<string>;
  onSaveDraft: (itemId: string, summary: string, findings: CodeReviewFinding[]) => Promise<void>;
  onGenerateBrief?: (reviewId: string) => Promise<void>;
  onLinkTask?: (reviewId: string, taskId: string, workitemSerial: string) => Promise<CodeReviewItem | null>;
  onOpenLinkedTask?: (taskId: string) => void;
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

interface PublishInfo {
  isPublished: boolean;
  kind: 'passed' | 'rejected' | 'commented' | 'manual' | 'draft' | 'error' | 'none';
  bannerTitle: string;
  bannerSubtitle: string;
  badgeLabel: string;
  publishedFindingCount: number;
  inlineCount: number;
  timeLabel: string;
  consumesWritebackNote: boolean;
}

const HISTORY_ACTION_LABEL: Record<string, string> = {
  PASS: '已通过',
  NOT_PASS: '未通过',
  COMMENT_ONLY: '已发意见',
  DRAFT: '云效草稿',
};

const DETAIL_STATUS_META: Record<string, { label: string; tone: 'ok' | 'warn' | 'err' | 'accent' | 'neutral' }> = {
  queued: { label: '排队中', tone: 'accent' },
  reviewing: { label: '评审中', tone: 'accent' },
  awaiting_confirm: { label: '待确认', tone: 'warn' },
  draft_saved: { label: '云效草稿', tone: 'warn' },
  passed: { label: '已通过', tone: 'ok' },
  commented: { label: '已发意见', tone: 'ok' },
  submitted: { label: '已发意见', tone: 'ok' },
  rejected: { label: '未通过', tone: 'err' },
  manual_taken: { label: '已人工审', tone: 'ok' },
  skipped: { label: '已忽略', tone: 'neutral' },
  closed: { label: '已关闭', tone: 'neutral' },
  failed: { label: '评审失败', tone: 'err' },
};

function isFindingPublished(f: CodeReviewFinding): boolean {
  return Boolean(f.published) && !f.isDraft;
}

function getFindingKey(f: CodeReviewFinding, idx: number): string {
  return f.id || `idx_${idx}`;
}

function formatClockTime(iso?: string): string {
  if (!iso) return '';
  const t = Date.parse(iso);
  if (!Number.isFinite(t)) return '';
  const d = new Date(t);
  const now = new Date();
  const hh = String(d.getHours()).padStart(2, '0');
  const mm = String(d.getMinutes()).padStart(2, '0');
  const sameDay =
    d.getFullYear() === now.getFullYear() &&
    d.getMonth() === now.getMonth() &&
    d.getDate() === now.getDate();
  if (sameDay) return `${hh}:${mm}`;
  const mo = String(d.getMonth() + 1).padStart(2, '0');
  const dy = String(d.getDate()).padStart(2, '0');
  return `${mo}-${dy} ${hh}:${mm}`;
}

const LINKED_EMPTY_SECTION_LABEL_SRC =
  '(?:前置条件|复现步骤|预期结果|实际结果|问题描述|需求背景|背景|修改说明|改动说明|验收标准|影响范围|补充说明|备注)';
const LINKED_EMPTY_LINE_RE = new RegExp(
  `^\\s*#{0,6}\\s*(?:\\*{1,2}|_{1,2})?${LINKED_EMPTY_SECTION_LABEL_SRC}(?:\\*{1,2}|_{1,2})?\\s*[：:]?\\s*$`,
  'gm',
);
const LINKED_EMPTY_INLINE_RE = new RegExp(
  `(^|[\\s。；;，,、|])${LINKED_EMPTY_SECTION_LABEL_SRC}\\s*[：:]\\s*(?:[-—–·、，,；;]\\s*)*(?=(?:${LINKED_EMPTY_SECTION_LABEL_SRC}\\s*[：:]|$))`,
  'g',
);

function cleanDescriptionPreview(raw: string): string {
  const pre = String(raw || '').replace(LINKED_EMPTY_LINE_RE, '');
  let s = pre
    .replace(/```[\s\S]*?```/g, ' ')
    .replace(/!\[([^\]]*)\]\([^)]*\)/g, '$1')
    .replace(/\[([^\]]+)\]\([^)]*\)/g, '$1')
    .replace(/^#{1,6}\s+/gm, '')
    .replace(/^\s*[-*+]\s+/gm, '')
    .replace(/^\s*\d+\.\s+/gm, '')
    .replace(/[`*_~>|]/g, '')
    .replace(/\s+/g, ' ')
    .trim();
  if (!s) return '';
  for (let i = 0; i < 16; i++) {
    const next = s.replace(LINKED_EMPTY_INLINE_RE, '$1').replace(/\s+/g, ' ').trim();
    if (next === s) break;
    s = next;
  }
  s = s.replace(/^[\s\-—–·•:：;；,，、|]+|[\s\-—–·•:：;；,，、|]+$/g, '').trim();
  const realChars = s.replace(/[\s\-—–·•:：;；,，.。!！?？()（）[\]【】/\\|]+/g, '');
  if (realChars.length < 4) return '';
  return s;
}

function normalizeDiffPath(rawPath?: string): string {
  return String(rawPath || '')
    .trim()
    .replace(/\\/g, '/')
    .replace(/^\.\//, '')
    .replace(/^\/+/, '');
}

function extractLineNumberFromRef(rawRef: string): number {
  const clean = String(rawRef || '')
    .replace(/[\u200B\u2060]/g, '')
    .trim()
    .replace(/^['"`]|['"`]$/g, '');
  if (!clean) return 0;
  const ref = parseLocalFileRef(clean);
  if (ref.linePart) {
    const m = ref.linePart.match(/^(\d+)/);
    if (m) {
      const n = Number(m[1]);
      if (Number.isFinite(n) && n > 0) return n;
    }
  }
  const m2 = clean.match(/:(\d+)(?:-\d+)?$/);
  if (m2) {
    const n = Number(m2[1]);
    if (Number.isFinite(n) && n > 0) return n;
  }
  return 0;
}

function extractDiffNewLineNumbers(diffText: string): Set<number> {
  const lineSet = new Set<number>();
  if (!diffText) return lineSet;
  const rawLines = diffText.split('\n');
  let newLine = 0;
  for (const raw of rawLines) {
    const ln = raw.replace(/\r$/, '');
    const hunkM = ln.match(/^@@\s+-\d+(?:,\d+)?\s+\+(\d+)(?:,\d+)?\s+@@/);
    if (hunkM) {
      newLine = Number(hunkM[1]);
      continue;
    }
    const lnumM = ln.match(/^L(\d+):/);
    if (lnumM) {
      const n = Number(lnumM[1]);
      if (Number.isFinite(n) && n > 0) lineSet.add(n);
      continue;
    }
    if (
      ln.startsWith('diff --git') ||
      ln.startsWith('=== FILE:') ||
      ln.startsWith('+++ ') ||
      ln.startsWith('--- ') ||
      ln.startsWith('index ') ||
      ln.startsWith('new file ') ||
      ln.startsWith('deleted file ') ||
      ln.startsWith('rename ') ||
      ln.startsWith('Binary ') ||
      ln.startsWith('\\ No newline')
    ) {
      continue;
    }
    if (newLine > 0) {
      if (ln.startsWith('-')) {
        continue;
      }
      lineSet.add(newLine);
      newLine += 1;
    }
  }
  return lineSet;
}

function formatFileLocation(filePath: string, line?: number): {
  fileName: string;
  dirHint: string;
  lineLabel: string;
} {
  const normalized = (filePath || '').trim().replace(/\\/g, '/').replace(/^\.?\//, '');
  const parts = normalized.split('/').filter(Boolean);
  const fileName = parts.length > 0 ? parts[parts.length - 1] : normalized;
  let dirHint = '';
  if (parts.length === 2) {
    dirHint = parts[0];
  } else if (parts.length === 3) {
    dirHint = `${parts[0]}/${parts[1]}`;
  } else if (parts.length > 3) {
    dirHint = `${parts[0]}/…/${parts.slice(-3, -1).join('/')}`;
  }
  const lineLabel = line && line > 0 ? `L${line}` : '';
  return { fileName, dirHint, lineLabel };
}

function copyTextToClipboard(text: string): boolean {
  const value = String(text || '').trim();
  if (!value) return false;
  try {
    if (Platform.OS === 'web') {
      const nav = (globalThis as { navigator?: { clipboard?: { writeText?: (s: string) => Promise<void> } } }).navigator;
      if (nav?.clipboard?.writeText) {
        void nav.clipboard.writeText(value).catch(() => {});
        return true;
      }
    }
    Clipboard.setString(value);
    return true;
  } catch {
    return false;
  }
}

function insertWordJoinerInFileRef(raw: string): string {
  const withoutFileScheme = raw.replace(/^file:\/\//i, '');
  const ref = parseLocalFileRef(withoutFileScheme);
  const dotIdx = ref.filePart.lastIndexOf('.');
  if (dotIdx > 0 && dotIdx < ref.filePart.length - 1) {
    const guardedFilePart = `${ref.filePart.slice(0, dotIdx + 1)}\u2060${ref.filePart.slice(dotIdx + 1)}`;
    const suffix = withoutFileScheme.slice(ref.filePart.length);
    return `${guardedFilePart}${suffix}`;
  }
  return `${withoutFileScheme}\u2060`;
}

interface BriefFileChip {
  dedupeKey: string;
  label: string;
  path: string;
  isChangedFile: boolean;
  added?: number;
  deleted?: number;
}

interface PreparedChangeBrief {
  content: string;
  chips: BriefFileChip[];
  extractedPathMap: Map<string, string>;
}

const BRIEF_BARE_PATH_RE =
  /(^|[\s(>：:，,（"'])((?:\.\.?[\\/])?[A-Za-z0-9_\u4e00-\u9fa5.-]+(?:[\\/][A-Za-z0-9_\u4e00-\u9fa5.$@+-]+)+\.[A-Za-z0-9]{2,8}(?::\d+(?:-\d+)?)?)/g;

function prepareChangeBriefForDisplay(
  rawBrief: string,
  resolveChangedFileRef: (rawRef: string) => string | null,
  fileStatsByPath: Map<string, { added: number; deleted: number }>,
): PreparedChangeBrief {
  const src = String(rawBrief || '');
  const chips: BriefFileChip[] = [];
  const seenKeys = new Set<string>();
  const extractedPathMap = new Map<string, string>();
  if (!src.trim()) return { content: src, chips, extractedPathMap };

  const registerRef = (rawToken: string, explicitTarget?: string) => {
    const cleanToken = rawToken.replace(/[\u200B\u2060]/g, '').trim();
    const targetSrc = (explicitTarget || cleanToken).replace(/[\u200B\u2060]/g, '').trim();
    if (!targetSrc) return;
    const ref = parseLocalFileRef(targetSrc);
    if (ref.isImage) return;
    const matched = resolveChangedFileRef(targetSrc) || resolveChangedFileRef(cleanToken);
    const resolvedPath = matched || ref.filePart;
    const dedupeKey = (matched || ref.filePart).replace(/\\/g, '/').toLowerCase();
    extractedPathMap.set(cleanToken.toLowerCase(), resolvedPath);
    extractedPathMap.set(ref.filePart.toLowerCase(), resolvedPath);
    if (seenKeys.has(dedupeKey)) return;
    seenKeys.add(dedupeKey);
    const stats = matched ? fileStatsByPath.get(matched) : undefined;
    chips.push({
      dedupeKey,
      label: ref.baseName || resolvedPath.split(/[\\/]/).pop() || resolvedPath,
      path: resolvedPath,
      isChangedFile: Boolean(matched),
      added: stats?.added,
      deleted: stats?.deleted,
    });
  };

  const processProseSegment = (segment: string): string => {
    const placeholders: string[] = [];
    const stash = (rendered: string) => {
      const idx = placeholders.length;
      placeholders.push(rendered);
      return `\uE000BF${idx}\uE001`;
    };

    // 1. Preserve explicit image markdown untouched, convert local non-image markdown file links to guarded inline code
    let out = segment.replace(/(!)?\[([^\]]+)\]\(([^)\n]+)\)/g, (full, bang, label, rawTarget) => {
      if (bang) return stash(full);
      const target = String(rawTarget || '').trim();
      if (/^(?:https?|mailto|tel|javascript|data|dingtalk-|source-media|starhelm):/i.test(target)) {
        return stash(full);
      }
      if (!isLikelyLocalFilePath(target)) return full;
      const ref = parseLocalFileRef(target);
      if (ref.isImage) return stash(full);
      const cleanLabel = String(label || '').trim().replace(/^`|`$/g, '') || ref.baseName;
      registerRef(cleanLabel, target);
      return stash(`\`${insertWordJoinerInFileRef(cleanLabel)}\``);
    });

    // 2. Guard backticked local file paths so MarkdownView renders tappable inline code instead of stacked preview bars
    out = out.replace(/(`+)([^`\n]+?)\1/g, (full, ticks, inner) => {
      const trimmed = String(inner || '').trim();
      if (!trimmed) return stash(full);
      if (isLikelyLocalFilePath(trimmed)) {
        const ref = parseLocalFileRef(trimmed);
        if (ref.isImage) return stash(full);
        registerRef(trimmed);
        return stash(`${ticks}${insertWordJoinerInFileRef(trimmed)}${ticks}`);
      }
      const matched = resolveChangedFileRef(trimmed);
      if (matched) {
        registerRef(trimmed, matched);
      }
      return stash(full);
    });

    // 3. Convert bare relative/nested local file paths in prose into guarded tappable inline code
    out = out.replace(BRIEF_BARE_PATH_RE, (full, prefix, cand) => {
      const cleanCand = String(cand || '').replace(/[.,;。，；）)]+$/, '');
      const trailing = String(cand || '').slice(cleanCand.length);
      if (!isLikelyLocalFilePath(cleanCand)) return full;
      const ref = parseLocalFileRef(cleanCand);
      if (ref.isImage) return full;
      registerRef(cleanCand);
      return `${prefix}\`${insertWordJoinerInFileRef(cleanCand)}\`${trailing}`;
    });

    return out.replace(/\uE000BF(\d+)\uE001/g, (_, idx) => placeholders[Number(idx)] ?? '');
  };

  // Split by fenced code blocks line-by-line so code blocks stay 100% untouched
  const lines = src.replace(/\r\n/g, '\n').split('\n');
  const outLines: string[] = [];
  let inFence = false;
  let fenceChar = '';
  let fenceLen = 0;

  for (const ln of lines) {
    if (!inFence) {
      const openM = ln.match(/^\s*(`{3,}|~{3,})/);
      if (openM) {
        inFence = true;
        fenceChar = openM[1][0];
        fenceLen = openM[1].length;
        outLines.push(ln);
        continue;
      }
      outLines.push(processProseSegment(ln));
    } else {
      const closeM = ln.match(/^\s*(`{3,}|~{3,})\s*$/);
      if (closeM && closeM[1][0] === fenceChar && closeM[1].length >= fenceLen) {
        inFence = false;
      }
      outLines.push(ln);
    }
  }

  return {
    content: outLines.join('\n'),
    chips,
    extractedPathMap,
  };
}

function inspectPublishInfo(rawItem: CodeReviewItem, localFindings: CodeReviewFinding[]): PublishInfo {
  const it = rawItem as ExtendedCodeReviewItem;
  const publishedFindingCount = localFindings.filter(isFindingPublished).length;
  const draftFindingCount = localFindings.filter(f => Boolean(f.isDraft)).length;
  const note = (it.writebackNote || it.publishMessage || '').trim();
  const inlineMatch = note.match(/行内\s*(\d+)\s*条/);
  const inlineCount = inlineMatch ? Number(inlineMatch[1]) : 0;
  const op = (it.submittedOpinion || it.lastAction || '').toUpperCase();
  const timeLabel = formatClockTime(it.submittedAt || it.updatedAt);

  const noteIndicatesFailure = /失败/.test(note);
  const noteIndicatesDraft = /保存草稿|云效草稿/.test(note) && !noteIndicatesFailure;
  const noteIndicatesPublished =
    /已发布评审意见|已提交云效/.test(note) && !noteIndicatesFailure && !noteIndicatesDraft;

  const buildSub = (primary: string) => [primary, timeLabel].filter(Boolean).join(' · ');

  if (it.status === 'passed' || op === 'PASS') {
    const detail =
      inlineCount > 0
        ? `评审通过 (PASS) · 行内 ${inlineCount} 条`
        : publishedFindingCount > 0
          ? `评审通过 (PASS) · 已发 ${publishedFindingCount} 条`
          : '评审通过 (PASS) 已回写';
    return {
      isPublished: true,
      kind: 'passed',
      bannerTitle: '已审批通过并发布到云效',
      bannerSubtitle: buildSub(detail),
      badgeLabel: '已通过',
      publishedFindingCount,
      inlineCount,
      timeLabel,
      consumesWritebackNote: noteIndicatesPublished || /PASS|自动通过/.test(note),
    };
  }

  if (it.status === 'rejected' || op === 'NOT_PASS') {
    const detail =
      inlineCount > 0
        ? `不通过 (NOT_PASS) · 行内 ${inlineCount} 条`
        : publishedFindingCount > 0
          ? `不通过 (NOT_PASS) · 已发 ${publishedFindingCount} 条`
          : '已提交不通过 (NOT_PASS) 并阻塞合并';
    return {
      isPublished: true,
      kind: 'rejected',
      bannerTitle: '已提交不通过并发布到云效',
      bannerSubtitle: buildSub(detail),
      badgeLabel: '已发意见',
      publishedFindingCount,
      inlineCount,
      timeLabel,
      consumesWritebackNote: noteIndicatesPublished || /NOT_PASS/.test(note),
    };
  }

  if (
    it.status === 'commented' ||
    it.status === 'submitted' ||
    op === 'COMMENT_ONLY' ||
    Boolean(it.publishedToYunxiao) ||
    publishedFindingCount > 0 ||
    (Boolean(it.submittedAt) && it.status !== 'draft_saved') ||
    noteIndicatesPublished
  ) {
    const detail =
      inlineCount > 0
        ? `行内 ${inlineCount} 条`
        : publishedFindingCount > 0
          ? `已发 ${publishedFindingCount} 条意见`
          : '评审总结已回写';
    return {
      isPublished: true,
      kind: 'commented',
      bannerTitle: '已发布评审意见到云效',
      bannerSubtitle: buildSub(detail),
      badgeLabel: '已发意见',
      publishedFindingCount,
      inlineCount,
      timeLabel,
      consumesWritebackNote: noteIndicatesPublished,
    };
  }

  if (it.status === 'manual_taken') {
    return {
      isPublished: true,
      kind: 'manual',
      bannerTitle: '已在云效完成人工评审',
      bannerSubtitle: note || buildSub('已检测到云效人工结论'),
      badgeLabel: '已人工审',
      publishedFindingCount,
      inlineCount,
      timeLabel,
      consumesWritebackNote: true,
    };
  }

  if (it.status === 'draft_saved' || op === 'DRAFT' || draftFindingCount > 0 || noteIndicatesDraft) {
    const detail =
      inlineCount > 0
        ? `行内 ${inlineCount} 条草稿 · 确认后可一键发布`
        : draftFindingCount > 0
          ? `${draftFindingCount} 条草稿 · 确认后可一键发布`
          : '仅自己可见 · 确认后可一键发布';
    return {
      isPublished: false,
      kind: 'draft',
      bannerTitle: '已存为云效草稿',
      bannerSubtitle: buildSub(detail),
      badgeLabel: '云效草稿',
      publishedFindingCount,
      inlineCount,
      timeLabel,
      consumesWritebackNote: noteIndicatesDraft,
    };
  }

  if (noteIndicatesFailure && it.status !== 'failed') {
    return {
      isPublished: false,
      kind: 'error',
      bannerTitle: '回写云效失败',
      bannerSubtitle: note,
      badgeLabel: '',
      publishedFindingCount,
      inlineCount,
      timeLabel,
      consumesWritebackNote: true,
    };
  }

  return {
    isPublished: false,
    kind: 'none',
    bannerTitle: '',
    bannerSubtitle: '',
    badgeLabel: '',
    publishedFindingCount,
    inlineCount,
    timeLabel,
    consumesWritebackNote: false,
  };
}

export function CodeReviewDetailScreen({
  theme,
  item,
  tasks = [],
  repos,
  activeHostId,
  syncSpace,
  memberAliases,
  online,
  diffText,
  diffError = '',
  loadingDiff,
  loadingDetail = false,
  submitting,
  generatingBrief = false,
  linkSaving = false,
  onBack,
  onLoadDiff,
  onLoadFileDiff,
  onSaveDraft,
  onGenerateBrief,
  onLinkTask,
  onOpenLinkedTask,
  onRerun,
  onStop,
  onDismiss,
  onDelete,
  onSubmit,
}: CodeReviewDetailScreenProps) {
  const extItem = item as ExtendedCodeReviewItem;
  const reviewerHostLabel = useMemo(() => {
    const revId = String(item.reviewerHostId || '').trim();
    const localId = String(activeHostId || '').trim();
    if (!revId || (localId && revId.toLowerCase() === localId.toLowerCase())) return '';
    return resolvePeerHostName(
      revId,
      syncSpace?.peers,
      undefined,
      memberAliases || syncSpace?.memberAliases,
    );
  }, [item.reviewerHostId, activeHostId, syncSpace?.peers, syncSpace?.memberAliases, memberAliases]);
  const [tab, setTab] = useState<'brief' | 'review' | 'diff' | 'history'>('brief');
  const [summary, setSummary] = useState(item.summary || '');
  const [summaryMode, setSummaryMode] = useState<'edit' | 'preview'>('edit');
  const [summaryFocused, setSummaryFocused] = useState(false);
  const [commentFormat, setCommentFormat] = useState<'inline_and_summary' | 'global_only'>('inline_and_summary');
  const [findings, setFindings] = useState<CodeReviewFinding[]>(item.findings || []);
  const [republishIds, setRepublishIds] = useState<Record<string, boolean>>({});
  const [descExpanded, setDescExpanded] = useState(false);
  const [compactHeroExpanded, setCompactHeroExpanded] = useState(false);
  const [histBriefOpen, setHistBriefOpen] = useState<Record<string, boolean>>({});
  const [toastMsg, setToastMsg] = useState('');
  const toastTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  // Link Task / Requirement BottomSheet
  const [linkSheetOpen, setLinkSheetOpen] = useState(false);
  const [linkSerialDraft, setLinkSerialDraft] = useState('');
  const [linkTaskIdDraft, setLinkTaskIdDraft] = useState('');
  const [linkTaskQuery, setLinkTaskQuery] = useState('');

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
  const [highlightDiffLine, setHighlightDiffLine] = useState<{ file: string; line: number } | null>(null);
  const [diffFileFilter, setDiffFileFilter] = useState<'all' | 'unreviewed' | 'findings'>('all');
  const [diffFileSearch, setDiffFileSearch] = useState('');
  const [diffFileSearchOpen, setDiffFileSearchOpen] = useState(false);
  const [reviewedFilesByMr, setReviewedFilesByMr] = useState<Record<string, Record<string, boolean>>>({});

  // Dirty draft guard so background refreshes don't overwrite active edits
  const dirtyRef = useRef(false);
  const saveTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const draftSaveSeqRef = useRef(0);
  const submitInFlightRef = useRef(false);
  const lastItemIdRef = useRef(item.id);
  const insets = useSafeAreaInsets();
  const { openFilePreview } = usePreviewActions();
  const mountedRef = useRef(true);
  const fileDiffSeqRef = useRef(0);
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      if (toastTimerRef.current) {
        clearTimeout(toastTimerRef.current);
        toastTimerRef.current = null;
      }
    };
  }, []);

  const showToast = (msg: string) => {
    if (!mountedRef.current || !msg) return;
    setToastMsg(msg);
    if (toastTimerRef.current) clearTimeout(toastTimerRef.current);
    toastTimerRef.current = setTimeout(() => {
      toastTimerRef.current = null;
      if (!mountedRef.current) return;
      setToastMsg(cur => (cur === msg ? '' : cur));
    }, 1800);
  };

  const copyWithFeedback = (text: string, label: string) => {
    if (!copyTextToClipboard(text)) return;
    Haptics.selectionAsync().catch(() => {});
    showToast(label);
  };

  const mainScrollRef = useRef<ScrollView | null>(null);
  const diffWrapYRef = useRef(0);
  const diffCodeYRef = useRef(0);
  const lastScrolledJumpKeyRef = useRef('');

  const matchedRepoPath = useMemo(() => {
    const direct = String(item.repoPath || '').trim();
    const isLocalPath = /^[A-Za-z]:[\\/]|^\\\\|^\//.test(direct);
    if (direct && isLocalPath) return direct;
    if (!Array.isArray(repos) || repos.length === 0) return undefined;
    const candidates = [
      String(item.repoName || '').trim(),
      direct ? direct.replace(/[\\/]+$/, '').split(/[\\/]/).pop() || '' : '',
    ]
      .map(s => s.trim().toLowerCase())
      .filter(Boolean);
    for (const targetName of candidates) {
      const exact = repos.find(r => r?.path && String(r.name || '').trim().toLowerCase() === targetName);
      if (exact?.path) return exact.path;
      const shortName = targetName.split('/').pop() || targetName;
      const byShort = repos.find(r => {
        if (!r?.path) return false;
        const rn = String(r.name || '').trim().toLowerCase();
        const base = r.path.replace(/[\\/]+$/, '').split(/[\\/]/).pop()?.toLowerCase() || '';
        return rn === shortName || base === shortName;
      });
      if (byShort?.path) return byShort.path;
    }
    return undefined;
  }, [item.repoPath, item.repoName, repos]);

  useEffect(() => {
    if (lastItemIdRef.current !== item.id) {
      lastItemIdRef.current = item.id;
      if (saveTimerRef.current) {
        clearTimeout(saveTimerRef.current);
        saveTimerRef.current = null;
      }
      draftSaveSeqRef.current += 1;
      fileDiffSeqRef.current += 1;
      dirtyRef.current = false;
      submitInFlightRef.current = false;
      setSummary(item.summary || '');
      setFindings(item.findings || []);
      setRepublishIds({});
      setDescExpanded(false);
      setCompactHeroExpanded(false);
      setToastMsg('');
      if (toastTimerRef.current) {
        clearTimeout(toastTimerRef.current);
        toastTimerRef.current = null;
      }
      setSummaryMode('edit');
      setSelectedFile(item.files?.[0]?.path || '');
      setFileDiffCache({});
      setFileDiffErr('');
      setFileDiffLoading(false);
      setFindingEditor(null);
      setRerunSheetOpen(false);
      setMoreSheetOpen(false);
      setTab('brief');
      return;
    }
    if (!dirtyRef.current) {
      setSummary(item.summary || '');
      setFindings(item.findings || []);
    }
  }, [item.id, item.updatedAt, item.status, item.summary, item.findings]);

  // Auto-select the first changed file once full item details finish hydrating in the background.
  useEffect(() => {
    if (!selectedFile && item.files && item.files.length > 0 && item.files[0]?.path) {
      setSelectedFile(item.files[0].path);
    }
  }, [selectedFile, item.files]);

  useEffect(() => {
    setLinkSheetOpen(false);
    setHistBriefOpen({});
    setHighlightDiffLine(null);
    setDiffFileFilter('all');
    setDiffFileSearch('');
    setDiffFileSearchOpen(false);
  }, [item.id]);

  useEffect(() => {
    let cancelled = false;
    void AsyncStorage.getItem(CR_REVIEWED_STORAGE_KEY)
      .then(raw => {
        if (cancelled || !mountedRef.current || !raw) return;
        const parsed = JSON.parse(raw) as unknown;
        if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
          setReviewedFilesByMr(parsed as Record<string, Record<string, boolean>>);
        }
      })
      .catch(() => {});
    return () => {
      cancelled = true;
    };
  }, []);

  useEffect(() => {
    return () => {
      if (saveTimerRef.current) {
        clearTimeout(saveTimerRef.current);
        saveTimerRef.current = null;
      }
      draftSaveSeqRef.current += 1;
      fileDiffSeqRef.current += 1;
      submitInFlightRef.current = false;
    };
  }, []);

  useEffect(() => {
    const sub = BackHandler.addEventListener('hardwareBackPress', () => {
      if (linkSheetOpen) {
        setLinkSheetOpen(false);
        return true;
      }
      if (findingEditor) {
        setFindingEditor(null);
        return true;
      }
      if (rerunSheetOpen) {
        setRerunSheetOpen(false);
        return true;
      }
      if (moreSheetOpen) {
        setMoreSheetOpen(false);
        return true;
      }
      onBack();
      return true;
    });
    return () => sub.remove();
  }, [onBack, linkSheetOpen, findingEditor, rerunSheetOpen, moreSheetOpen]);

  const scheduleDraftSave = (nextSummary: string, nextFindings: CodeReviewFinding[]) => {
    const capturedId = item.id;
    const seq = ++draftSaveSeqRef.current;
    dirtyRef.current = true;
    if (saveTimerRef.current) {
      clearTimeout(saveTimerRef.current);
      saveTimerRef.current = null;
    }
    saveTimerRef.current = setTimeout(() => {
      saveTimerRef.current = null;
      if (!mountedRef.current || seq !== draftSaveSeqRef.current || lastItemIdRef.current !== capturedId) {
        return;
      }
      void onSaveDraft(capturedId, nextSummary, nextFindings)
        .then(() => {
          if (mountedRef.current && seq === draftSaveSeqRef.current && lastItemIdRef.current === capturedId) {
            dirtyRef.current = false;
          }
        })
        .catch(() => {});
    }, 800);
  };

  const publishInfo = useMemo(() => inspectPublishInfo(item, findings), [item, findings]);

  const {
    publishedCnt,
    unpublishedSelectedCnt,
    republishSelectedCnt,
    pendingPublishCnt,
    unresolvedBlockerCnt,
  } = useMemo(() => {
    let pub = 0;
    let unpubSel = 0;
    let repubSel = 0;
    let blockers = 0;
    findings.forEach((f, idx) => {
      const isPub = isFindingPublished(f);
      if (isPub) {
        pub++;
        const rep = Boolean(republishIds[getFindingKey(f, idx)]);
        if (rep) repubSel++;
        if (f.severity === 'blocker') blockers++;
      } else if (f.included !== false) {
        unpubSel++;
        if (f.severity === 'blocker') blockers++;
      }
    });
    return {
      publishedCnt: pub,
      unpublishedSelectedCnt: unpubSel,
      republishSelectedCnt: repubSel,
      pendingPublishCnt: unpubSel + repubSel,
      unresolvedBlockerCnt: blockers,
    };
  }, [findings, republishIds]);

  const isWorking = item.status === 'queued' || item.status === 'reviewing';
  const canEditOpinion = online && !isWorking && item.status !== 'closed';
  const canSubmit = canEditOpinion && item.status !== 'passed';
  const files = item.files || [];
  const historyList = useMemo(() => [...(item.history || [])].reverse(), [item.history]);
  const cleanedDescPreview = useMemo(
    () => (item.description ? cleanDescriptionPreview(item.description) : ''),
    [item.description],
  );
  const cleanedLinkedSummary = useMemo(
    () => (item.linkedWorkitemSummary ? cleanDescriptionPreview(item.linkedWorkitemSummary) : ''),
    [item.linkedWorkitemSummary],
  );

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
    const target = findings[idx];
    if (!target) return;
    Haptics.selectionAsync().catch(() => {});
    if (isFindingPublished(target)) {
      const key = getFindingKey(target, idx);
      setRepublishIds(prev => {
        const next = { ...prev };
        if (next[key]) delete next[key];
        else next[key] = true;
        return next;
      });
      return;
    }
    setFindings(prev => {
      const next = prev.map((f, i) => (i === idx ? { ...f, included: f.included === false } : f));
      scheduleDraftSave(summary, next);
      return next;
    });
  };

  const loadSingleFile = async (fp: string) => {
    if (!fp) return;
    setSelectedFile(fp);
    const reqSeq = ++fileDiffSeqRef.current;
    if (Object.prototype.hasOwnProperty.call(fileDiffCache, fp)) {
      setFileDiffErr('');
      setFileDiffLoading(false);
      return;
    }
    setFileDiffLoading(true);
    setFileDiffErr('');
    try {
      const diff = await onLoadFileDiff(fp);
      if (!mountedRef.current || fileDiffSeqRef.current !== reqSeq) return;
      setFileDiffCache(prev => ({ ...prev, [fp]: diff }));
    } catch (e) {
      if (!mountedRef.current || fileDiffSeqRef.current !== reqSeq) return;
      setFileDiffErr(e instanceof Error ? e.message : String(e));
    } finally {
      if (mountedRef.current && fileDiffSeqRef.current === reqSeq) {
        setFileDiffLoading(false);
      }
    }
  };

  const findingsByFile = useMemo(() => {
    const map = new Map<string, CodeReviewFinding[]>();
    if (files.length === 0 || findings.length === 0) return map;
    for (const f of files) {
      const matches = findings.filter(
        x =>
          x.filePath &&
          (x.filePath === f.path || f.path.endsWith('/' + x.filePath) || x.filePath.endsWith('/' + f.path)),
      );
      if (matches.length > 0) map.set(f.path, matches);
    }
    return map;
  }, [files, findings]);

  const openDiff = () => {
    Haptics.selectionAsync().catch(() => {});
    setCompactHeroExpanded(false);
    setTab('diff');
    if (files.length > 0) {
      const fp = selectedFile || files[0].path;
      void loadSingleFile(fp);
    } else if (diffText === null) {
      onLoadDiff();
    }
  };

  const fileStatsByPath = useMemo(() => {
    const map = new Map<string, { added: number; deleted: number }>();
    for (const f of files) {
      if (f?.path) {
        map.set(f.path, { added: f.added || 0, deleted: f.deletedLines || 0 });
      }
    }
    return map;
  }, [files]);

  const changedFileLookup = useMemo(() => {
    const byFull = new Map<string, string>();
    const byBase = new Map<string, string>();
    const byStem = new Map<string, string | null>();
    const normList: Array<{ low: string; path: string }> = [];
    const genericStems = new Set([
      'index', 'main', 'init', 'test', 'spec', 'util', 'utils', 'types',
      'style', 'styles', 'config', 'model', 'models', 'service', 'readme', 'application', 'package',
    ]);
    for (const f of files) {
      const p = String(f?.path || '').trim();
      if (!p) continue;
      const norm = p.replace(/\\/g, '/').replace(/^\/+/, '');
      const low = norm.toLowerCase();
      byFull.set(low, p);
      normList.push({ low, path: p });
      const base = low.split('/').pop() || '';
      if (base && !byBase.has(base)) byBase.set(base, p);
      if (base) {
        const dot = base.lastIndexOf('.');
        if (dot > 0) {
          const stem = base.slice(0, dot);
          if (stem.length >= 4 && !genericStems.has(stem)) {
            if (!byStem.has(stem)) byStem.set(stem, p);
            else if (byStem.get(stem) !== p) byStem.set(stem, null);
          }
        }
      }
    }
    return { byFull, byBase, byStem, normList };
  }, [files]);

  const resolveChangedFileRef = useMemo(() => {
    return (rawRef: string): string | null => {
      if (files.length === 0) return null;
      let clean = String(rawRef || '').replace(/[\u200B\u2060]/g, '').trim().replace(/^['"`]|['"`]$/g, '');
      clean = clean.replace(/:(\d+)(?:-\d+)?$/, '').replace(/\\/g, '/').replace(/^\.\//, '').replace(/^\/+/, '');
      if (!clean || clean.length > 260) return null;
      const low = clean.toLowerCase();
      const { byFull, byBase, byStem, normList } = changedFileLookup;
      const fullHit = byFull.get(low);
      if (fullHit) return fullHit;
      if (low.includes('/')) {
        const suffixHit = normList.find(x => x.low.endsWith('/' + low));
        if (suffixHit) return suffixHit.path;
      }
      const baseHit = byBase.get(low.split('/').pop() || '');
      if (baseHit) return baseHit;
      if (!clean.includes('/')) {
        const noCall = clean.replace(/\([^)]*\)$/, '');
        const symM = noCall.match(/^([A-Za-z_][A-Za-z0-9_]{3,})(?:[.#][A-Za-z0-9_$]+)?$/);
        if (symM) {
          const stemHit = byStem.get(symM[1].toLowerCase());
          if (stemHit) return stemHit;
        }
      }
      return null;
    };
  }, [files.length, changedFileLookup]);

  const resolveChangedFileRefWithLine = useMemo(() => {
    return (rawRef: string): string | null => {
      const matched = resolveChangedFileRef(rawRef);
      if (!matched) return null;
      const ln = extractLineNumberFromRef(rawRef);
      return ln > 0 ? `${matched}:${ln}` : matched;
    };
  }, [resolveChangedFileRef]);

  const preparedChangeBrief = useMemo(
    () => prepareChangeBriefForDisplay(item.changeBrief || '', resolveChangedFileRef, fileStatsByPath),
    [item.changeBrief, resolveChangedFileRef, fileStatsByPath],
  );

  const resolveBriefFileRef = useMemo(() => {
    return (rawRef: string): string | null => {
      const clean = String(rawRef || '').replace(/[\u200B\u2060]/g, '').trim();
      if (!clean) return null;
      const ln = extractLineNumberFromRef(clean);
      const changed = resolveChangedFileRef(clean);
      if (changed) return ln > 0 ? `${changed}:${ln}` : changed;
      const extracted = preparedChangeBrief.extractedPathMap.get(clean.toLowerCase()) || null;
      if (!extracted) return null;
      return ln > 0 && !/:\d+(?:-\d+)?$/.test(extracted) ? `${extracted}:${ln}` : extracted;
    };
  }, [resolveChangedFileRef, preparedChangeBrief.extractedPathMap]);

  const loadSingleFileRef = useRef<(path: string) => Promise<void>>(async () => {});
  loadSingleFileRef.current = loadSingleFile;
  const findingsRef = useRef(findings);
  findingsRef.current = findings;

  const handleMarkdownFilePress = useCallback(
    (fileRef: string): boolean => {
      const matched = resolveChangedFileRef(fileRef);
      if (!matched) return false;
      const targetLine = extractLineNumberFromRef(fileRef);
      Haptics.selectionAsync().catch(() => {});
      setCompactHeroExpanded(false);
      setDiffFileFilter('all');
      setDiffFileSearch('');
      setTab('diff');
      setHighlightDiffLine(targetLine > 0 ? { file: matched, line: targetLine } : null);
      void loadSingleFileRef.current(matched);
      return true;
    },
    [resolveChangedFileRef],
  );

  const handleBriefFilePress = useCallback(
    (fileRef: string): boolean => {
      const cleanRef = String(fileRef || '').replace(/[\u200B\u2060]/g, '').trim();
      if (!cleanRef) return false;
      if (handleMarkdownFilePress(cleanRef)) return true;
      Haptics.selectionAsync().catch(() => {});
      const ref = parseLocalFileRef(cleanRef);
      openFilePreview(ref.filePart || cleanRef, {
        baseDir: matchedRepoPath,
        title: ref.baseName || cleanRef.split(/[\\/]/).pop() || cleanRef,
      });
      return true;
    },
    [handleMarkdownFilePress, openFilePreview, matchedRepoPath],
  );

  const handleLinkedRequirementPress = async () => {
    Haptics.selectionAsync().catch(() => {});
    if (item.linkedTaskId && onOpenLinkedTask) {
      onOpenLinkedTask(item.linkedTaskId);
      return;
    }
    const url = String(item.linkedWorkitemUrl || '').trim();
    if (url) {
      void Linking.openURL(url).catch(() => Alert.alert('打开失败', '无法打开云效原单链接'));
      return;
    }
    if (item.linkedWorkitemSerial && onLinkTask && online && !linkSaving) {
      const updated = await onLinkTask(item.id, '', item.linkedWorkitemSerial);
      if (!updated) return;
      if (updated.linkedTaskId && onOpenLinkedTask) {
        onOpenLinkedTask(updated.linkedTaskId);
      } else if (updated.linkedWorkitemUrl) {
        void Linking.openURL(updated.linkedWorkitemUrl).catch(() => Alert.alert('打开失败', '无法打开云效原单链接'));
      } else {
        Alert.alert('未找到链接', `未在云效或本地任务中找到 ${item.linkedWorkitemSerial} 的链接`);
      }
    }
  };

  const openLinkEditor = () => {
    Haptics.selectionAsync().catch(() => {});
    setLinkSerialDraft(item.linkedWorkitemSerial || '');
    setLinkTaskIdDraft(item.linkedTaskId || '');
    setLinkTaskQuery('');
    setLinkSheetOpen(true);
  };

  const filteredLinkTasks = useMemo(() => {
    const q = linkTaskQuery.trim().toLowerCase();
    return [...tasks]
      .filter(t => t && t.status !== 'cancelled')
      .filter(t => {
        if (!q) return true;
        return (
          (t.title || '').toLowerCase().includes(q) ||
          (t.sourceLabel || '').toLowerCase().includes(q) ||
          (t.repoName || '').toLowerCase().includes(q)
        );
      })
      .sort((a, b) => {
        const rank = (st?: string) => (st === 'running' || st === 'review' || st === 'needs_me' || st === 'paused' ? 0 : st === 'inbox' ? 1 : 2);
        const ra = rank(a.status);
        const rb = rank(b.status);
        if (ra !== rb) return ra - rb;
        return Date.parse(b.updatedAt || '') - Date.parse(a.updatedAt || '');
      })
      .slice(0, 30);
  }, [tasks, linkTaskQuery]);

  const jumpToFindingFile = (filePath: string, line?: number) => {
    if (!filePath) return;
    Haptics.selectionAsync().catch(() => {});
    const targetLine = line && line > 0 ? line : extractLineNumberFromRef(filePath);
    const matched = resolveChangedFileRef(filePath);
    if (matched) {
      setCompactHeroExpanded(false);
      setDiffFileFilter('all');
      setDiffFileSearch('');
      setTab('diff');
      setHighlightDiffLine(targetLine > 0 ? { file: matched, line: targetLine } : null);
      void loadSingleFile(matched);
      return;
    }
    const fileName = filePath.split(/[\\/]/).pop() || filePath;
    openFilePreview(filePath, { baseDir: matchedRepoPath, title: fileName });
  };

  const openFindingEditor = useCallback((idx: number) => {
    const f = findingsRef.current[idx];
    if (!f) return;
    Haptics.selectionAsync().catch(() => {});
    setFindingEditor({
      index: idx,
      severity: f.severity === 'blocker' ? 'blocker' : 'suggestion',
      filePath: f.filePath || '',
      line: f.line ? String(f.line) : '',
      title: f.title || '',
      detail: f.detail || '',
      suggestion: f.suggestion || '',
    });
  }, []);

  const openNewFindingAtLine = useCallback((filePath: string, lineNo: number) => {
    Haptics.selectionAsync().catch(() => {});
    setFindingEditor({
      index: -1,
      severity: 'suggestion',
      filePath: filePath || '',
      line: lineNo > 0 ? String(lineNo) : '',
      title: '',
      detail: '',
      suggestion: '',
    });
  }, []);

  const buildSubmitFindings = (): CodeReviewFinding[] =>
    findings.map((f, idx) => {
      if (!isFindingPublished(f)) {
        return f;
      }
      const wantRepublish = Boolean(republishIds[getFindingKey(f, idx)]);
      if (wantRepublish) {
        return { ...f, included: true, published: false, isDraft: false };
      }
      return { ...f, included: false, published: true, isDraft: false };
    });

  const confirmAndSubmit = (op: 'PASS' | 'COMMENT_ONLY' | 'NOT_PASS', asDraft = false) => {
    if ((!canSubmit && !(canEditOpinion && op === 'COMMENT_ONLY')) || submitting || submitInFlightRef.current) {
      return;
    }
    submitInFlightRef.current = true;
    const capturedId = item.id;
    const submitFindings = buildSubmitFindings();

    let settled = false;
    const releaseOnCancel = () => {
      if (settled) return;
      settled = true;
      submitInFlightRef.current = false;
    };

    const executeSubmit = async (submitAsDraft: boolean) => {
      if (!mountedRef.current || lastItemIdRef.current !== capturedId) {
        releaseOnCancel();
        return;
      }
      try {
        if (saveTimerRef.current) {
          clearTimeout(saveTimerRef.current);
          saveTimerRef.current = null;
        }
        const submitSeq = ++draftSaveSeqRef.current;
        const ok = await onSubmit(op, summary.trim(), submitFindings, {
          commentFormat,
          asDraft: submitAsDraft,
        });
        if (ok && mountedRef.current && lastItemIdRef.current === capturedId) {
          if (draftSaveSeqRef.current === submitSeq) {
            dirtyRef.current = false;
          }
          setRepublishIds({});
          Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
        }
      } catch {
        // Caller handles user-facing error alerts
      } finally {
        submitInFlightRef.current = false;
      }
    };

    if (asDraft) {
      void executeSubmit(true);
      return;
    }

    let title = '确认提交';
    let msg = '';
    if (op === 'PASS') {
      const warns: string[] = [];
      if (unresolvedBlockerCnt > 0) warns.push(`仍有 ${unresolvedBlockerCnt} 条「需修改」意见`);
      else if (pendingPublishCnt > 0) warns.push(`已勾选 ${pendingPublishCnt} 条待发意见`);
      if (item.highRisk) warns.push('命中高风险护栏');
      title = '确认通过 (PASS)';
      msg = warns.length
        ? `${warns.join(' · ')}，仍要向云效提交评审通过吗？`
        : '确认向云效提交评审通过（PASS）？';
    } else if (op === 'NOT_PASS') {
      title = '确认提交不通过';
      msg = `将向云效提交「不通过 (NOT_PASS)」并阻塞合并${
        pendingPublishCnt > 0 ? `，附带 ${pendingPublishCnt} 条新勾选意见` : ''
      }。`;
    } else if (publishInfo.isPublished && pendingPublishCnt === 0) {
      title = '确认补充发布评审意见';
      msg = '该 MR 此前已发布过意见，确认将当前总评意见补充发布到云效吗？（已发布的问题条目不会重复发送）';
    } else if (publishInfo.isPublished && pendingPublishCnt > 0) {
      title = republishSelectedCnt > 0 && unpublishedSelectedCnt === 0 ? '确认再次发布意见' : '确认补充发布评审意见';
      const segs: string[] = [];
      if (unpublishedSelectedCnt > 0) segs.push(`${unpublishedSelectedCnt} 条新意见`);
      if (republishSelectedCnt > 0) segs.push(`${republishSelectedCnt} 条重新勾选的意见`);
      msg = `将向云效发布 ${segs.join('、')}与评审总结（其余已发条目不会重复发送）。`;
    } else {
      title = '确认发布评审意见';
      msg = `将向云效发布${pendingPublishCnt > 0 ? ` ${pendingPublishCnt} 条意见与` : ''}评审总结（不阻塞合并）。`;
    }

    Alert.alert(
      title,
      msg,
      [
        { text: '取消', style: 'cancel', onPress: releaseOnCancel },
        {
          text: op === 'NOT_PASS' ? '确认不通过' : '确认提交',
          style: op === 'NOT_PASS' ? 'destructive' : 'default',
          onPress: () => {
            if (!mountedRef.current || lastItemIdRef.current !== capturedId) {
              releaseOnCancel();
              return;
            }
            if (settled) return;
            settled = true;
            void executeSubmit(false);
          },
        },
      ],
      { cancelable: true, onDismiss: releaseOnCancel },
    );
  };

  const saveFindingEditor = () => {
    if (!findingEditor) return;
    const title = findingEditor.title.trim();
    if (!title) {
      Alert.alert('提示', '请输入问题标题');
      return;
    }
    const lineNum = Math.max(0, Number(findingEditor.line) || 0);
    const prevFinding = findingEditor.index >= 0 ? findings[findingEditor.index] : undefined;
    const cleanPath = findingEditor.filePath.trim();
    const cleanDetail = findingEditor.detail.trim() || title;
    const cleanSuggestion = findingEditor.suggestion.trim();

    const contentChanged =
      !prevFinding ||
      prevFinding.severity !== findingEditor.severity ||
      (prevFinding.filePath || '').trim() !== cleanPath ||
      (prevFinding.line || 0) !== lineNum ||
      (prevFinding.title || '').trim() !== title ||
      (prevFinding.detail || '').trim() !== cleanDetail ||
      (prevFinding.suggestion || '').trim() !== cleanSuggestion;

    const nextItem: CodeReviewFinding = {
      ...(prevFinding || {}),
      id: prevFinding?.id ? prevFinding.id : `crf_m_${Date.now().toString(36)}`,
      severity: findingEditor.severity,
      filePath: cleanPath,
      line: lineNum,
      title,
      detail: cleanDetail,
      suggestion: cleanSuggestion,
      included: prevFinding ? (contentChanged && isFindingPublished(prevFinding) ? true : prevFinding.included) : true,
      inlineValid: Boolean(cleanPath && lineNum > 0),
      published: prevFinding && !contentChanged ? prevFinding.published : false,
      isDraft: prevFinding && !contentChanged ? prevFinding.isDraft : false,
    };

    if (prevFinding && contentChanged) {
      const oldKey = getFindingKey(prevFinding, findingEditor.index);
      setRepublishIds(prev => {
        if (!prev[oldKey]) return prev;
        const copy = { ...prev };
        delete copy[oldKey];
        return copy;
      });
    }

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
    const removed = findings[idx];
    if (removed) {
      const key = getFindingKey(removed, idx);
      setRepublishIds(prev => {
        if (!prev[key]) return prev;
        const copy = { ...prev };
        delete copy[key];
        return copy;
      });
    }
    setFindings(prev => {
      const next = prev.filter((_, i) => i !== idx);
      scheduleDraftSave(summary, next);
      return next;
    });
    setFindingEditor(null);
  };

  // Status badge styling for MR overview header
  const statusMeta = DETAIL_STATUS_META[item.status] || { label: item.status, tone: 'neutral' as const };
  const toneColors = (tone: 'ok' | 'warn' | 'err' | 'accent' | 'neutral') => {
    if (tone === 'ok') return { bg: theme.okSoft, border: theme.okBorder, fg: theme.ok };
    if (tone === 'warn') return { bg: theme.warnSoft, border: theme.warnBorder, fg: theme.warn };
    if (tone === 'err') return { bg: theme.errSoft, border: theme.errBorder, fg: theme.err };
    if (tone === 'accent') return { bg: theme.accentSoft, border: theme.accentBorder, fg: theme.accent };
    return { bg: theme.sub, border: theme.border, fg: theme.text2 };
  };
  const statusStyle = toneColors(statusMeta.tone);
  const showPublishedOverviewBadge =
    publishInfo.isPublished &&
    item.status !== 'commented' &&
    item.status !== 'submitted' &&
    item.status !== 'passed' &&
    item.status !== 'manual_taken';

  const checkIconContrast = theme.mode === 'dark' ? '#062016' : '#FFFFFF';
  const draftIconContrast = theme.mode === 'dark' ? '#1A1208' : '#FFFFFF';
  const showResidualWritebackNote = Boolean(
    item.writebackNote && item.writebackNote.trim() && !publishInfo.consumesWritebackNote,
  );

  // Findings section header count label
  const findingsCountHint = useMemo(() => {
    if (findings.length === 0) return '';
    if (publishedCnt > 0 && unpublishedSelectedCnt === 0 && republishSelectedCnt === 0) {
      return `共 ${findings.length} 条 · 已发布 ${publishedCnt} 条`;
    }
    const segs: string[] = [];
    if (unpublishedSelectedCnt > 0) segs.push(`待发 ${unpublishedSelectedCnt} 条`);
    if (republishSelectedCnt > 0) segs.push(`重发 ${republishSelectedCnt} 条`);
    if (publishedCnt > 0) segs.push(`已发 ${publishedCnt} 条`);
    if (segs.length === 0) return `已选 0/${findings.length} 条`;
    return segs.join(' · ');
  }, [findings.length, publishedCnt, unpublishedSelectedCnt, republishSelectedCnt]);

  // Footer publish button state (prevents misleading "发布意见 (1)" when already published)
  const publishBtnState = useMemo(() => {
    if (submitting) {
      return {
        label: '提交中…',
        variant: 'glass' as const,
        icon: 'send-outline' as keyof typeof Ionicons.glyphMap,
        flex: 1.15,
      };
    }
    if (publishInfo.isPublished && pendingPublishCnt === 0) {
      return {
        label: '更新意见',
        variant: 'glass' as const,
        icon: 'create-outline' as keyof typeof Ionicons.glyphMap,
        flex: 1.15,
      };
    }
    if (publishInfo.isPublished && pendingPublishCnt > 0) {
      const onlyRepublish = republishSelectedCnt > 0 && unpublishedSelectedCnt === 0;
      return {
        label: onlyRepublish ? `重发 (${republishSelectedCnt})` : `补充 (${pendingPublishCnt})`,
        variant: 'primary' as const,
        icon: 'send-outline' as keyof typeof Ionicons.glyphMap,
        flex: 1.2,
      };
    }
    if (pendingPublishCnt > 0) {
      return {
        label: `发布 (${pendingPublishCnt})`,
        variant: 'primary' as const,
        icon: 'send-outline' as keyof typeof Ionicons.glyphMap,
        flex: 1.2,
      };
    }
    return {
      label: '发布意见',
      variant: 'glass' as const,
      icon: 'send-outline' as keyof typeof Ionicons.glyphMap,
      flex: 1.15,
    };
  }, [submitting, publishInfo.isPublished, pendingPublishCnt, republishSelectedCnt, unpublishedSelectedCnt]);

  const emphasizePassBtn = publishInfo.isPublished ? pendingPublishCnt === 0 : pendingPublishCnt === 0;
  const showDraftAction = publishInfo.isPublished ? unpublishedSelectedCnt > 0 : pendingPublishCnt > 0;
  const activeDiffFile = selectedFile || files[0]?.path || '';
  const currentMrReviewed = reviewedFilesByMr[item.id] || {};
  const reviewedFileCount = useMemo(
    () => files.reduce((acc, f) => acc + (currentMrReviewed[f.path] ? 1 : 0), 0),
    [files, currentMrReviewed],
  );
  const filesWithFindingsCount = useMemo(
    () => files.filter(f => (findingsByFile.get(f.path)?.length || 0) > 0).length,
    [files, findingsByFile],
  );
  const filteredDiffFiles = useMemo(() => {
    const q = diffFileSearch.trim().toLowerCase();
    return files.filter(f => {
      if (diffFileFilter === 'unreviewed' && currentMrReviewed[f.path]) return false;
      if (diffFileFilter === 'findings' && !(findingsByFile.get(f.path)?.length)) return false;
      if (q && !f.path.toLowerCase().includes(q)) return false;
      return true;
    });
  }, [files, diffFileFilter, diffFileSearch, currentMrReviewed, findingsByFile]);
  const activeFileReviewed = Boolean(activeDiffFile && currentMrReviewed[activeDiffFile]);

  const toggleFileReviewed = (filePath: string) => {
    if (!filePath) return;
    Haptics.selectionAsync().catch(() => {});
    const wasReviewed = Boolean(reviewedFilesByMr[item.id]?.[filePath]);
    setReviewedFilesByMr(prev => {
      const mrMap = { ...(prev[item.id] || {}) };
      if (mrMap[filePath]) {
        delete mrMap[filePath];
      } else {
        mrMap[filePath] = true;
      }
      const next = { ...prev, [item.id]: mrMap };
      const keys = Object.keys(next);
      const toSave =
        keys.length > 80
          ? Object.fromEntries(keys.slice(-80).map(k => [k, next[k]]))
          : next;
      void AsyncStorage.setItem(CR_REVIEWED_STORAGE_KEY, JSON.stringify(toSave)).catch(() => {});
      return next;
    });
    if (!wasReviewed && diffFileFilter === 'unreviewed') {
      const nextUnreviewed = files.find(f => f.path !== filePath && !currentMrReviewed[f.path]);
      if (nextUnreviewed) {
        void loadSingleFile(nextUnreviewed.path);
      }
    }
  };

  const { activeFileFindingsByLine, unanchoredActiveFileFindings } = useMemo(() => {
    const byLine: Record<number, DiffInlineFinding[]> = {};
    const unanchored: DiffInlineFinding[] = [];
    if (!activeDiffFile || findings.length === 0) {
      return { activeFileFindingsByLine: byLine, unanchoredActiveFileFindings: unanchored };
    }
    const normSel = normalizeDiffPath(activeDiffFile).toLowerCase();
    const diffLineSet = extractDiffNewLineNumbers(fileDiffCache[activeDiffFile] || '');
    findings.forEach((f, idx) => {
      const fn = normalizeDiffPath(f.filePath).toLowerCase();
      if (!fn || (fn !== normSel && !fn.endsWith('/' + normSel) && !normSel.endsWith('/' + fn))) {
        return;
      }
      const entry: DiffInlineFinding = {
        index: idx,
        severity: f.severity,
        title: f.title,
        detail: f.detail,
        suggestion: f.suggestion,
        included: f.included,
        line: f.line,
      };
      const ln = Number(f.line || 0);
      if (ln > 0 && (diffLineSet.size === 0 || diffLineSet.has(ln))) {
        if (!byLine[ln]) byLine[ln] = [];
        byLine[ln].push(entry);
      } else {
        unanchored.push(entry);
      }
    });
    return { activeFileFindingsByLine: byLine, unanchoredActiveFileFindings: unanchored };
  }, [activeDiffFile, findings, fileDiffCache]);

  const isCompactHeroTab = tab === 'review' || tab === 'diff';
  const showFullHero = !isCompactHeroTab || compactHeroExpanded;
  const branchFlowCopyText = item.sourceBranch && item.targetBranch
    ? `${item.sourceBranch} -> ${item.targetBranch}`
    : (item.sourceBranch || item.targetBranch || '');
  const rejectBtnBg = theme.mode === 'dark' ? 'rgba(244, 63, 94, 0.18)' : theme.errSoft;
  const rejectBtnBorder = theme.mode === 'dark' ? 'rgba(251, 113, 133, 0.42)' : theme.errBorder;
  const rejectBtnFg = theme.mode === 'dark' ? '#FDA4AF' : theme.err;

  return (
    <KeyboardAvoidingView
      style={styles.root}
      behavior="padding"
      keyboardVerticalOffset={Platform.OS === 'ios' ? insets.top : 0}
    >
      {/* Floating Liquid Glass Nav */}
      <View style={styles.nav}>
        <View style={styles.navLeft}>
          <Pressable onPress={onBack} hitSlop={10}>
            <GlassSurface theme={theme} strong blur={false} radius={RADIUS.pill}>
              <View style={styles.navPill}>
                <Ionicons name="chevron-back" size={16} color={theme.text1} />
                <Text style={{ color: theme.text1, fontSize: 13.5, fontWeight: '600' }}>返回</Text>
              </View>
            </GlassSurface>
          </Pressable>
        </View>

        <Pressable
          style={styles.navTitleWrap}
          hitSlop={6}
          onPress={() => copyWithFeedback(`${item.repoName} #${item.localId}`, '已复制编号')}
        >
          <Text
            style={[styles.navTitle, { color: theme.text1 }]}
            numberOfLines={1}
            ellipsizeMode="middle"
          >
            {item.repoName} #{item.localId}
          </Text>
        </Pressable>

        <View style={styles.navRight}>
          {isWorking ? (
            <Pressable disabled={!online || submitting} onPress={() => void onStop()} hitSlop={8}>
              <GlassSurface theme={theme} blur={false} radius={RADIUS.pill}>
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
              <GlassSurface theme={theme} blur={false} radius={RADIUS.pill}>
                <View style={styles.navPill}>
                  <Ionicons name="refresh-outline" size={14} color={online ? theme.accent : theme.text3} />
                  <Text style={{ color: online ? theme.accent : theme.text3, fontSize: 13, fontWeight: '600' }}>重评</Text>
                </View>
              </GlassSurface>
            </Pressable>
          )}
          <Pressable disabled={!online} onPress={() => setMoreSheetOpen(true)} hitSlop={8}>
            <GlassSurface theme={theme} blur={false} radius={RADIUS.pill}>
              <View style={[styles.navPill, { paddingHorizontal: 8.5 }]}>
                <Ionicons name="ellipsis-horizontal" size={15} color={theme.text2} />
              </View>
            </GlassSurface>
          </Pressable>
        </View>
      </View>

      {/* Glass Segmented Switcher */}
      <View style={styles.segWrap}>
        <GlassSurface theme={theme} blur={false} radius={RADIUS.pill}>
          <View style={styles.segRow}>
            <Pressable
              style={[
                styles.segBtn,
                tab === 'brief' && {
                  backgroundColor: theme.accentSoft,
                  borderColor: theme.accentBorder,
                  borderWidth: StyleSheet.hairlineWidth,
                },
              ]}
              onPress={() => {
                setCompactHeroExpanded(false);
                setTab('brief');
              }}
            >
              <Text style={{ color: tab === 'brief' ? theme.accent : theme.text2, fontWeight: '700', fontSize: 12 }}>
                改动解读
              </Text>
            </Pressable>
            <Pressable
              style={[
                styles.segBtn,
                tab === 'review' && {
                  backgroundColor: theme.accentSoft,
                  borderColor: theme.accentBorder,
                  borderWidth: StyleSheet.hairlineWidth,
                },
              ]}
              onPress={() => {
                setCompactHeroExpanded(false);
                setTab('review');
              }}
            >
              <Text style={{ color: tab === 'review' ? theme.accent : theme.text2, fontWeight: '700', fontSize: 12 }}>
                意见{findings.length ? ` (${findings.length})` : ''}
              </Text>
            </Pressable>
            <Pressable
              style={[
                styles.segBtn,
                tab === 'diff' && {
                  backgroundColor: theme.accentSoft,
                  borderColor: theme.accentBorder,
                  borderWidth: StyleSheet.hairlineWidth,
                },
              ]}
              onPress={openDiff}
            >
              <Text style={{ color: tab === 'diff' ? theme.accent : theme.text2, fontWeight: '700', fontSize: 12 }}>
                Diff{item.changedFiles ? ` (${item.changedFiles})` : ''}
              </Text>
            </Pressable>
            <Pressable
              style={[
                styles.segBtn,
                tab === 'history' && {
                  backgroundColor: theme.accentSoft,
                  borderColor: theme.accentBorder,
                  borderWidth: StyleSheet.hairlineWidth,
                },
              ]}
              onPress={() => {
                setCompactHeroExpanded(false);
                setTab('history');
              }}
            >
              <Text style={{ color: tab === 'history' ? theme.accent : theme.text2, fontWeight: '700', fontSize: 12 }}>
                历史{historyList.length ? ` (${historyList.length})` : ''}
              </Text>
            </Pressable>
          </View>
        </GlassSurface>
      </View>

      <ScrollView
        ref={mainScrollRef}
        contentContainerStyle={[styles.body, { paddingBottom: canEditOpinion ? 36 : 48 }]}
        keyboardShouldPersistTaps="handled"
        showsVerticalScrollIndicator={false}
      >
        {!showFullHero ? (
          <Pressable
            onPress={() => {
              Haptics.selectionAsync().catch(() => {});
              setCompactHeroExpanded(true);
            }}
            style={({ pressed }) => [
              styles.compactHeroBar,
              {
                backgroundColor: theme.card,
                borderColor: publishInfo.isPublished ? theme.okBorder : theme.glassBorder,
                opacity: pressed ? 0.84 : 1,
              },
            ]}
          >
            <View
              style={[
                styles.compactHeroStatus,
                {
                  backgroundColor: publishInfo.isPublished ? theme.okSoft : statusStyle.bg,
                  borderColor: publishInfo.isPublished ? theme.okBorder : statusStyle.border,
                },
              ]}
            >
              {item.status === 'reviewing' ? (
                <ActivityIndicator size={9} color={statusStyle.fg} />
              ) : (
                <View
                  style={[
                    styles.compactHeroDot,
                    { backgroundColor: publishInfo.isPublished ? theme.ok : statusStyle.fg },
                  ]}
                />
              )}
              <Text
                style={{
                  color: publishInfo.isPublished ? theme.ok : statusStyle.fg,
                  fontSize: 10.5,
                  fontWeight: '700',
                }}
              >
                {publishInfo.isPublished ? (publishInfo.badgeLabel || statusMeta.label) : statusMeta.label}
              </Text>
            </View>
            <Text
              style={[styles.compactHeroTitle, { color: theme.text1 }]}
              numberOfLines={1}
              ellipsizeMode="tail"
            >
              {item.title || item.displayTitle}
            </Text>
            <Ionicons name="chevron-down" size={14} color={theme.text3} />
          </Pressable>
        ) : (
          <>
            {/* Clean Unified MR Overview Card */}
            <GlassSurface theme={theme} blur={false} radius={RADIUS.lg}>
              <View style={styles.overviewInner}>
                {/* Row 1: Status badges + compact Yunxiao link */}
                <View style={styles.overviewTopRow}>
                  <View style={styles.overviewBadgeGroup}>
                    <View
                      style={[
                        styles.statusPill,
                        { backgroundColor: statusStyle.bg, borderColor: statusStyle.border },
                      ]}
                    >
                      {item.status === 'reviewing' ? (
                        <ActivityIndicator size={10} color={statusStyle.fg} />
                      ) : statusMeta.tone === 'ok' ? (
                        <Ionicons name="checkmark-circle" size={12} color={statusStyle.fg} />
                      ) : item.status === 'draft_saved' ? (
                        <Ionicons name="document-text-outline" size={11.5} color={statusStyle.fg} />
                      ) : null}
                      <Text style={{ color: statusStyle.fg, fontSize: 11.5, fontWeight: '700' }}>
                        {statusMeta.label}
                      </Text>
                    </View>

                    {showPublishedOverviewBadge && (
                      <View
                        style={[
                          styles.statusPill,
                          { backgroundColor: theme.okSoft, borderColor: theme.okBorder },
                        ]}
                      >
                        <Ionicons name="checkmark-circle" size={12} color={theme.ok} />
                        <Text style={{ color: theme.ok, fontSize: 11.5, fontWeight: '700' }}>已发意见</Text>
                      </View>
                    )}

                    {(extItem.reviewRound || 0) > 1 && (
                      <View style={[styles.statusPill, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                        <Text style={{ color: theme.text3, fontSize: 11, fontWeight: '600' }}>
                          第 {extItem.reviewRound} 轮
                        </Text>
                      </View>
                    )}

                    {reviewerHostLabel ? (
                      <View style={[styles.statusPill, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                        <Ionicons name="desktop-outline" size={11.5} color={theme.text2} />
                        <Text style={{ color: theme.text2, fontSize: 11, fontWeight: '600' }} numberOfLines={1}>
                          {reviewerHostLabel}
                        </Text>
                      </View>
                    ) : null}
                  </View>

                  <View style={styles.overviewRightActions}>
                    {item.url ? (
                      <Pressable
                        onPress={() => {
                          Haptics.selectionAsync().catch(() => {});
                          void Linking.openURL(item.url!).catch(() => {});
                        }}
                        hitSlop={8}
                        style={[
                          styles.yunxiaoLinkPill,
                          { borderColor: theme.accentBorder, backgroundColor: theme.accentSoft },
                        ]}
                      >
                        <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '700' }}>云效</Text>
                        <Ionicons name="open-outline" size={11.5} color={theme.accent} />
                      </Pressable>
                    ) : null}
                    {isCompactHeroTab && (
                      <Pressable
                        onPress={() => {
                          Haptics.selectionAsync().catch(() => {});
                          setCompactHeroExpanded(false);
                        }}
                        hitSlop={8}
                        style={[
                          styles.yunxiaoLinkPill,
                          { borderColor: theme.border, backgroundColor: theme.sub },
                        ]}
                      >
                        <Text style={{ color: theme.text2, fontSize: 11, fontWeight: '600' }}>收起</Text>
                        <Ionicons name="chevron-up" size={11.5} color={theme.text2} />
                      </Pressable>
                    )}
                  </View>
                </View>

                {/* Row 2: Full-width MR title (never squeezed by right-side buttons) */}
                <Text style={[styles.title, { color: theme.text1 }]} selectable>
                  {item.title || item.displayTitle}
                </Text>

                {/* Row 3: Author + Files + Monospace Diff Stats */}
                <View style={styles.overviewMetaRow}>
                  <View style={styles.metaAuthorGroup}>
                    {item.authorName ? (
                      <>
                        <Ionicons name="person-outline" size={12.5} color={theme.text3} />
                        <Text style={{ color: theme.text2, fontSize: 12, fontWeight: '600' }} numberOfLines={1}>
                          {item.authorName}
                        </Text>
                        <Text style={{ color: theme.text3, fontSize: 12 }}>·</Text>
                      </>
                    ) : null}
                    <Text style={{ color: theme.text3, fontSize: 12 }}>
                      {item.changedFiles || 0} 个文件
                    </Text>
                  </View>

                  <View style={styles.diffStatInline}>
                    <Text style={[styles.monoDiffStat, { color: theme.ok }]}>+{item.addedLines || 0}</Text>
                    <Text style={{ color: theme.text3, fontSize: 10.5 }}>/</Text>
                    <Text style={[styles.monoDiffStat, { color: theme.err }]}>-{item.deletedLines || 0}</Text>
                  </View>
                </View>

                {/* Row 4: Clean Tappable Branch Flow Row (tap to copy full branch name) */}
                {(item.sourceBranch || item.targetBranch) && (
                  <Pressable
                    onPress={() => copyWithFeedback(branchFlowCopyText, '已复制分支名')}
                    hitSlop={4}
                    style={({ pressed }) => [
                      styles.branchFlowPill,
                      {
                        backgroundColor: theme.sub,
                        borderColor: theme.border,
                        opacity: pressed ? 0.76 : 1,
                      },
                    ]}
                  >
                    <Ionicons name="git-branch-outline" size={12} color={theme.text3} />
                    <Text
                      style={[styles.branchFlowText, { color: theme.text2, flexShrink: 2 }]}
                      numberOfLines={1}
                      ellipsizeMode="middle"
                    >
                      {item.sourceBranch || '?'}
                    </Text>
                    <Ionicons name="arrow-forward" size={11} color={theme.text3} />
                    <Text
                      style={[styles.branchFlowText, { color: theme.text1, fontWeight: '600' }]}
                      numberOfLines={1}
                      ellipsizeMode="tail"
                    >
                      {item.targetBranch || '?'}
                    </Text>
                    <Ionicons name="copy-outline" size={11.5} color={theme.text3} style={{ marginLeft: 'auto' }} />
                  </Pressable>
                )}

                {/* Compact Amber Risk / Large-Diff Strip (integrated cleanly, not a heavy separate box) */}
                {item.highRisk && (item.riskFlags || []).length > 0 && (
                  <View
                    style={[
                      styles.riskStrip,
                      { backgroundColor: theme.warnSoft, borderColor: theme.warnBorder },
                    ]}
                  >
                    <Ionicons name="warning-outline" size={13.5} color={theme.warn} />
                    <Text style={[styles.riskStripText, { color: theme.warn }]} numberOfLines={2} selectable>
                      {(item.riskFlags || []).join(' · ')}
                    </Text>
                  </View>
                )}
              </View>
            </GlassSurface>

            {/* Prominent Emerald Published Status Banner (Above-the-fold Anchor) */}
            {publishInfo.isPublished && (
              <View
                style={[
                  styles.publishBanner,
                  { backgroundColor: theme.okSoft, borderColor: theme.okBorder },
                ]}
              >
                <View style={[styles.publishIconCircle, { backgroundColor: theme.ok }]}>
                  <Ionicons name="checkmark" size={15} color={checkIconContrast} />
                </View>
                <View style={{ flex: 1, gap: 2 }}>
                  <Text style={[styles.publishBannerTitle, { color: theme.ok }]} selectable>
                    {publishInfo.bannerTitle}
                  </Text>
                  {publishInfo.bannerSubtitle ? (
                    <Text style={[styles.publishBannerSub, { color: theme.text2 }]} selectable>
                      {publishInfo.bannerSubtitle}
                    </Text>
                  ) : null}
                </View>
              </View>
            )}

            {/* Draft Saved Amber Banner */}
            {publishInfo.kind === 'draft' && (
              <View
                style={[
                  styles.publishBanner,
                  { backgroundColor: theme.warnSoft, borderColor: theme.warnBorder },
                ]}
              >
                <View style={[styles.publishIconCircle, { backgroundColor: theme.warn }]}>
                  <Ionicons name="document-text-outline" size={14} color={draftIconContrast} />
                </View>
                <View style={{ flex: 1, gap: 2 }}>
                  <Text style={[styles.publishBannerTitle, { color: theme.warn }]} selectable>
                    {publishInfo.bannerTitle}
                  </Text>
                  {publishInfo.bannerSubtitle ? (
                    <Text style={[styles.publishBannerSub, { color: theme.text2 }]} selectable>
                      {publishInfo.bannerSubtitle}
                    </Text>
                  ) : null}
                </View>
              </View>
            )}

            {/* Writeback Failure Banner */}
            {publishInfo.kind === 'error' && (
              <View
                style={[
                  styles.publishBanner,
                  { backgroundColor: theme.errSoft, borderColor: theme.errBorder },
                ]}
              >
                <Ionicons name="alert-circle" size={19} color={theme.err} />
                <View style={{ flex: 1, gap: 2 }}>
                  <Text style={[styles.publishBannerTitle, { color: theme.err }]} selectable>
                    {publishInfo.bannerTitle}
                  </Text>
                  <Text style={[styles.publishBannerSub, { color: theme.text2 }]} selectable>
                    {publishInfo.bannerSubtitle}
                  </Text>
                </View>
              </View>
            )}
          </>
        )}

        {/* Live Reviewing Progress Banner */}
        {isWorking && (
          <GlassSurface theme={theme} blur={false} radius={RADIUS.md} style={{ borderColor: theme.accentBorder }}>
            <View style={styles.liveRow}>
              <ActivityIndicator size="small" color={theme.accent} />
              <View style={{ flex: 1, gap: 2 }}>
                <Text style={{ color: theme.text1, fontSize: 13, fontWeight: '600' }} selectable>
                  {item.progressText || item.stage || (item.status === 'reviewing' ? 'AI 正在只读分析代码改动…' : '排队等待评审槽位…')}
                </Text>
                {(item.totalBatches || 0) > 1 && (
                  <Text style={{ color: theme.text3, fontSize: 11.5 }} selectable>
                    批次进度：{Math.min(item.totalBatches || 1, (item.completedBatches || 0) + 1)} / {item.totalBatches}
                  </Text>
                )}
              </View>
              <GlassButton
                theme={theme}
                variant="danger"
                size="sm"
                label="停止"
                disabled={!online || submitting}
                onPress={() => {
                  if (!online || submitting) return;
                  void onStop();
                }}
              />
            </View>
          </GlassSurface>
        )}

        {/* Failed Banner */}
        {item.status === 'failed' && item.errorMsg ? (
          <GlassSurface theme={theme} blur={false} radius={RADIUS.md} style={{ borderColor: theme.errBorder }}>
            <View style={styles.liveRow}>
              <Ionicons name="alert-circle" size={18} color={theme.err} />
              <Text style={{ color: theme.err, fontSize: 12.5, flex: 1, lineHeight: 18 }} selectable>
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

        {tab === 'brief' ? (
          <>
            {/* Linked Requirement / Task Card */}
            <GlassSurface theme={theme} blur={false} radius={RADIUS.lg}>
              <View style={styles.cardInner}>
                {item.linkedWorkitemSerial || item.linkedWorkitemTitle || item.linkedTaskId ? (
                  <>
                    <View style={styles.linkedTopRow}>
                      <Text style={[styles.secLbl, { color: theme.text3 }]}>关联需求</Text>
                      {item.linkedWorkitemSerial ? (
                        <Pressable
                          onPress={() => void handleLinkedRequirementPress()}
                          disabled={linkSaving}
                          hitSlop={6}
                          style={[
                            styles.linkedSerialChip,
                            { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder },
                          ]}
                        >
                          <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '700', fontFamily: MONO_FONT }}>
                            {item.linkedWorkitemSerial}
                          </Text>
                          {linkSaving ? (
                            <ActivityIndicator size={10} color={theme.accent} />
                          ) : (
                            <Ionicons
                              name={item.linkedTaskId ? 'arrow-forward-outline' : 'open-outline'}
                              size={11}
                              color={theme.accent}
                            />
                          )}
                        </Pressable>
                      ) : null}
                      <View style={{ flex: 1 }} />
                      {online && onLinkTask && (
                        <Pressable onPress={openLinkEditor} hitSlop={8}>
                          <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '600' }}>更改</Text>
                        </Pressable>
                      )}
                    </View>
                    {item.linkedWorkitemTitle &&
                    item.linkedWorkitemTitle.trim().toUpperCase() !== (item.linkedWorkitemSerial || '').trim().toUpperCase() ? (
                      <Pressable onPress={() => void handleLinkedRequirementPress()} hitSlop={4}>
                        <Text style={[styles.linkedTitleText, { color: theme.text1 }]} selectable>
                          {item.linkedWorkitemTitle}
                        </Text>
                      </Pressable>
                    ) : null}
                    {cleanedLinkedSummary ? (
                      <Text style={{ color: theme.text3, fontSize: 12, lineHeight: 18 }} numberOfLines={3} selectable>
                        {cleanedLinkedSummary}
                      </Text>
                    ) : null}
                  </>
                ) : (
                  <View style={styles.linkedTopRow}>
                    <Text style={[styles.secLbl, { color: theme.text3 }]}>关联需求</Text>
                    <Text style={{ color: theme.text3, fontSize: 12, flex: 1 }}>未匹配到需求单号或任务</Text>
                    {online && onLinkTask && (
                      <Pressable
                        onPress={openLinkEditor}
                        hitSlop={8}
                        style={[styles.miniModePill, { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder }]}
                      >
                        <Ionicons name="link-outline" size={12} color={theme.accent} />
                        <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '700' }}>关联</Text>
                      </Pressable>
                    )}
                  </View>
                )}
              </View>
            </GlassSurface>

            {/* Change Brief Card */}
            <GlassSurface theme={theme} blur={false} radius={RADIUS.lg}>
              <View style={styles.cardInner}>
                <View style={styles.summaryHeader}>
                  <View style={{ flexDirection: 'row', alignItems: 'center', gap: 7 }}>
                    <Text style={[styles.secLbl, { color: theme.text2 }]}>改动解读</Text>
                    {(extItem.reviewRound || 0) > 0 && (
                      <View style={[styles.miniBadge, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                        <Text style={{ color: theme.text3, fontSize: 10.5, fontWeight: '600' }}>
                          第 {extItem.reviewRound} 轮
                        </Text>
                      </View>
                    )}
                    {generatingBrief && (
                      <View style={[styles.miniBadge, { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder }]}>
                        <ActivityIndicator size={9} color={theme.accent} />
                        <Text style={{ color: theme.accent, fontSize: 10.5, fontWeight: '700' }}>生成中</Text>
                      </View>
                    )}
                  </View>
                  {!isWorking && online && onGenerateBrief && Boolean((item.changeBrief || '').trim()) && (
                    <Pressable
                      disabled={generatingBrief}
                      onPress={() => {
                        Haptics.selectionAsync().catch(() => {});
                        void onGenerateBrief(item.id);
                      }}
                      hitSlop={6}
                      style={[
                        styles.miniModePill,
                        {
                          backgroundColor: theme.sub,
                          borderColor: theme.border,
                          opacity: generatingBrief ? 0.55 : 1,
                        },
                      ]}
                    >
                      <Ionicons name="sparkles-outline" size={12} color={theme.accent} />
                      <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '700' }}>
                        {generatingBrief ? '生成中…' : '重新生成'}
                      </Text>
                    </Pressable>
                  )}
                </View>

                {(isWorking || generatingBrief || loadingDetail) && !(item.changeBrief || '').trim() ? (
                  <View style={[styles.stateCard, { paddingVertical: 18 }]}>
                    <ActivityIndicator size="small" color={theme.accent} />
                    <Text style={{ color: theme.text3, fontSize: 12.5 }}>
                      {loadingDetail && !isWorking && !generatingBrief
                        ? '正在加载改动解读与明细…'
                        : '正在结合改动代码与关联需求生成改动解读…'}
                    </Text>
                  </View>
                ) : (item.changeBrief || '').trim() ? (
                  <>
                    <MarkdownView
                      theme={theme}
                      content={preparedChangeBrief.content}
                      baseDir={matchedRepoPath}
                      onFilePress={handleBriefFilePress}
                      resolveCodeFileRef={resolveBriefFileRef}
                    />
                    {preparedChangeBrief.chips.length > 0 && (
                      <View style={[styles.briefFilesWrap, { borderTopColor: theme.border }]}>
                        <View style={styles.briefFilesHeader}>
                          <Ionicons name="documents-outline" size={12} color={theme.text3} />
                          <Text style={{ color: theme.text3, fontSize: 11, fontWeight: '600' }}>
                            相关文件 ({preparedChangeBrief.chips.length})
                          </Text>
                        </View>
                        <ScrollView
                          horizontal
                          showsHorizontalScrollIndicator={false}
                          style={styles.briefFilesScroll}
                          contentContainerStyle={styles.briefFilesRow}
                        >
                          {preparedChangeBrief.chips.map(chip => (
                            <Pressable
                              key={chip.dedupeKey}
                              onPress={() => handleBriefFilePress(chip.path)}
                              style={({ pressed }) => [
                                styles.briefFileChip,
                                {
                                  backgroundColor: chip.isChangedFile ? theme.accentSoft : theme.sub,
                                  borderColor: chip.isChangedFile ? theme.accentBorder : theme.border,
                                  opacity: pressed ? 0.78 : 1,
                                },
                              ]}
                            >
                              <Ionicons
                                name="document-text-outline"
                                size={12}
                                color={chip.isChangedFile ? theme.accent : theme.text3}
                              />
                              <Text
                                style={[
                                  styles.briefFileChipName,
                                  { color: chip.isChangedFile ? theme.accent : theme.text2 },
                                ]}
                                numberOfLines={1}
                              >
                                {chip.label}
                              </Text>
                              {chip.isChangedFile && ((chip.added || 0) > 0 || (chip.deleted || 0) > 0) ? (
                                <View style={styles.briefFileChipStats}>
                                  {(chip.added || 0) > 0 && (
                                    <Text style={[styles.briefFileChipDiffNum, { color: theme.ok }]}>
                                      +{chip.added}
                                    </Text>
                                  )}
                                  {(chip.deleted || 0) > 0 && (
                                    <Text style={[styles.briefFileChipDiffNum, { color: theme.err }]}>
                                      -{chip.deleted}
                                    </Text>
                                  )}
                                </View>
                              ) : null}
                            </Pressable>
                          ))}
                        </ScrollView>
                      </View>
                    )}
                  </>
                ) : (
                  <View style={styles.briefEmptyRow}>
                    <Text style={{ color: theme.text3, fontSize: 12.5, flex: 1 }}>当前记录尚无改动解读</Text>
                    {!isWorking && online && onGenerateBrief && (
                      <GlassButton
                        theme={theme}
                        variant="primary"
                        size="sm"
                        icon="sparkles-outline"
                        label={generatingBrief ? '生成中…' : '生成改动解读'}
                        disabled={generatingBrief}
                        onPress={() => {
                          Haptics.selectionAsync().catch(() => {});
                          void onGenerateBrief(item.id);
                        }}
                      />
                    )}
                  </View>
                )}
              </View>
            </GlassSurface>

            {/* Collapsible Compact MR Description Accordion */}
            {item.description && item.description.trim() ? (
              <GlassSurface theme={theme} blur={false} radius={RADIUS.md}>
                <Pressable
                  onPress={() => {
                    Haptics.selectionAsync().catch(() => {});
                    setDescExpanded(v => !v);
                  }}
                  style={styles.descHeaderRow}
                >
                  <View style={[styles.descTag, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                    <Text style={{ color: theme.text3, fontSize: 11, fontWeight: '700' }}>MR 说明</Text>
                  </View>
                  {!descExpanded ? (
                    <Text
                      style={[styles.descPreviewText, { color: theme.text2 }]}
                      numberOfLines={1}
                      ellipsizeMode="tail"
                    >
                      {cleanedDescPreview || '查看完整说明'}
                    </Text>
                  ) : (
                    <View style={{ flex: 1 }} />
                  )}
                  <View style={styles.descToggle}>
                    <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '600' }}>
                      {descExpanded ? '收起' : '展开'}
                    </Text>
                    <Ionicons
                      name={descExpanded ? 'chevron-up' : 'chevron-down'}
                      size={13.5}
                      color={theme.accent}
                    />
                  </View>
                </Pressable>
                {descExpanded && (
                  <View style={[styles.descBody, { borderTopColor: theme.border }]}>
                    <MarkdownView
                      theme={theme}
                      content={item.description}
                      compact
                      baseDir={matchedRepoPath}
                      onFilePress={handleMarkdownFilePress}
                      resolveCodeFileRef={resolveChangedFileRefWithLine}
                    />
                  </View>
                )}
              </GlassSurface>
            ) : null}
          </>
        ) : tab === 'diff' ? (
          files.length > 0 ? (
            <View
              style={{ gap: 9 }}
              onLayout={e => {
                diffWrapYRef.current = e.nativeEvent.layout.y;
              }}
            >
              {files.length > 1 && (
                <View style={styles.diffToolbarWrap}>
                  <View style={styles.diffToolbarRow}>
                    <View
                      style={[
                        styles.diffProgressPill,
                        {
                          backgroundColor:
                            reviewedFileCount === files.length && files.length > 0
                              ? theme.okSoft
                              : theme.sub,
                          borderColor:
                            reviewedFileCount === files.length && files.length > 0
                              ? theme.okBorder
                              : theme.border,
                        },
                      ]}
                    >
                      <Ionicons
                        name={
                          reviewedFileCount === files.length && files.length > 0
                            ? 'checkmark-done'
                            : 'checkmark-circle-outline'
                        }
                        size={12}
                        color={
                          reviewedFileCount === files.length && files.length > 0
                            ? theme.ok
                            : theme.text3
                        }
                      />
                      <Text
                        style={{
                          color:
                            reviewedFileCount === files.length && files.length > 0
                              ? theme.ok
                              : theme.text2,
                          fontSize: 11,
                          fontWeight: '700',
                          fontFamily: MONO_FONT,
                        }}
                      >
                        已审 {reviewedFileCount}/{files.length}
                      </Text>
                    </View>

                    <View
                      style={[
                        styles.diffSegTrack,
                        { backgroundColor: theme.sub, borderColor: theme.border },
                      ]}
                    >
                      {(
                        [
                          ['all', '全部'],
                          ['unreviewed', '未审'],
                          ['findings', filesWithFindingsCount > 0 ? `有问题 ${filesWithFindingsCount}` : '有问题'],
                        ] as const
                      ).map(([fltKey, fltLbl]) => {
                        const active = diffFileFilter === fltKey;
                        return (
                          <Pressable
                            key={fltKey}
                            hitSlop={4}
                            onPress={() => {
                              Haptics.selectionAsync().catch(() => {});
                              setDiffFileFilter(fltKey);
                            }}
                            style={[
                              styles.diffSegBtn,
                              active && {
                                backgroundColor: theme.accentSoft,
                                borderColor: theme.accentBorder,
                                borderWidth: StyleSheet.hairlineWidth,
                              },
                            ]}
                          >
                            <Text
                              style={{
                                color: active ? theme.accent : theme.text3,
                                fontSize: 11,
                                fontWeight: active ? '700' : '600',
                              }}
                              numberOfLines={1}
                            >
                              {fltLbl}
                            </Text>
                          </Pressable>
                        );
                      })}
                    </View>

                    {files.length > 4 && (
                      <Pressable
                        hitSlop={6}
                        onPress={() => {
                          Haptics.selectionAsync().catch(() => {});
                          setDiffFileSearchOpen(prev => {
                            if (prev) setDiffFileSearch('');
                            return !prev;
                          });
                        }}
                        style={[
                          styles.diffSearchIconBtn,
                          {
                            backgroundColor:
                              diffFileSearchOpen || diffFileSearch.trim()
                                ? theme.accentSoft
                                : theme.sub,
                            borderColor:
                              diffFileSearchOpen || diffFileSearch.trim()
                                ? theme.accentBorder
                                : theme.border,
                          },
                        ]}
                      >
                        <Ionicons
                          name={diffFileSearchOpen ? 'close' : 'search-outline'}
                          size={13.5}
                          color={
                            diffFileSearchOpen || diffFileSearch.trim()
                              ? theme.accent
                              : theme.text2
                          }
                        />
                      </Pressable>
                    )}
                  </View>

                  {files.length > 4 && diffFileSearchOpen && (
                    <View
                      style={[
                        styles.diffSearchBar,
                        { backgroundColor: theme.sub, borderColor: theme.border },
                      ]}
                    >
                      <Ionicons name="search-outline" size={13.5} color={theme.text3} />
                      <TextInput
                        style={[styles.diffSearchInput, { color: theme.text1 }]}
                        value={diffFileSearch}
                        onChangeText={setDiffFileSearch}
                        placeholder="按文件名或路径筛选…"
                        placeholderTextColor={theme.text3}
                        autoCapitalize="none"
                        returnKeyType="search"
                      />
                      {diffFileSearch.length > 0 && (
                        <Pressable onPress={() => setDiffFileSearch('')} hitSlop={8}>
                          <Ionicons name="close-circle" size={14} color={theme.text3} />
                        </Pressable>
                      )}
                    </View>
                  )}
                </View>
              )}

              {filteredDiffFiles.length > 0 ? (
                <ScrollView
                  horizontal
                  showsHorizontalScrollIndicator={false}
                  contentContainerStyle={{ gap: 7, paddingVertical: 2 }}
                >
                  {filteredDiffFiles.map(f => {
                    const active = activeDiffFile === f.path;
                    const isReviewed = Boolean(currentMrReviewed[f.path]);
                    const base = f.path.split('/').pop() || f.path;
                    const fMatches = findingsByFile.get(f.path) || [];
                    const hasBlocker = fMatches.some(x => x.severity === 'blocker');
                    return (
                      <Pressable
                        key={f.path}
                        onPress={() => {
                          if (highlightDiffLine && highlightDiffLine.file !== f.path) {
                            setHighlightDiffLine(null);
                          }
                          void loadSingleFile(f.path);
                        }}
                        style={[
                          styles.fileChip,
                          {
                            backgroundColor: active ? theme.accentSoft : theme.sub,
                            borderColor: active
                              ? theme.accentBorder
                              : isReviewed
                                ? theme.okBorder
                                : theme.border,
                          },
                        ]}
                      >
                        {isReviewed && (
                          <Ionicons name="checkmark-circle" size={12.5} color={theme.ok} />
                        )}
                        <Text
                          style={{
                            color: active ? theme.accent : theme.text1,
                            fontSize: 12,
                            fontWeight: active ? '700' : '500',
                            fontFamily: MONO_FONT,
                          }}
                        >
                          {base}
                        </Text>
                        <Text style={{ color: theme.ok, fontSize: 10.5, fontWeight: '600', fontFamily: MONO_FONT }}>
                          +{f.added || 0}
                        </Text>
                        <Text style={{ color: theme.err, fontSize: 10.5, fontWeight: '600', fontFamily: MONO_FONT }}>
                          -{f.deletedLines || 0}
                        </Text>
                        {fMatches.length > 0 && (
                          <View
                            style={[
                              styles.fileBadge,
                              { backgroundColor: hasBlocker ? theme.errSoft : theme.warnSoft },
                            ]}
                          >
                            <Text
                              style={{
                                color: hasBlocker ? theme.err : theme.warn,
                                fontSize: 10,
                                fontWeight: '700',
                              }}
                            >
                              {fMatches.length}
                            </Text>
                          </View>
                        )}
                      </Pressable>
                    );
                  })}
                </ScrollView>
              ) : (
                <View
                  style={[
                    styles.diffEmptyFilterRow,
                    { backgroundColor: theme.sub, borderColor: theme.border },
                  ]}
                >
                  <Ionicons
                    name={diffFileFilter === 'unreviewed' && !diffFileSearch.trim() ? 'checkmark-done-circle-outline' : 'filter-outline'}
                    size={14}
                    color={diffFileFilter === 'unreviewed' && !diffFileSearch.trim() ? theme.ok : theme.text3}
                  />
                  <Text style={{ color: theme.text2, fontSize: 12, flex: 1 }}>
                    {diffFileFilter === 'unreviewed' && !diffFileSearch.trim()
                      ? '全部改动文件均已标记已审'
                      : '当前筛选条件下无匹配文件'}
                  </Text>
                  <Pressable
                    onPress={() => {
                      Haptics.selectionAsync().catch(() => {});
                      setDiffFileFilter('all');
                      setDiffFileSearch('');
                    }}
                    hitSlop={6}
                    style={[styles.miniPillBtn, { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder }]}
                  >
                    <Text style={{ color: theme.accent, fontSize: 11, fontWeight: '700' }}>全部</Text>
                  </Pressable>
                </View>
              )}

              {activeDiffFile ? (
                <View style={[styles.diffPathBar, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                  <Pressable
                    style={({ pressed }) => [styles.diffPathTouch, { opacity: pressed ? 0.72 : 1 }]}
                    hitSlop={4}
                    onPress={() => copyWithFeedback(activeDiffFile, '已复制路径')}
                  >
                    <Ionicons name="document-text-outline" size={13} color={theme.text3} />
                    <Text
                      style={[styles.diffPathText, { color: theme.text2 }]}
                      numberOfLines={1}
                      ellipsizeMode="head"
                    >
                      {activeDiffFile}
                    </Text>
                    <Ionicons name="copy-outline" size={12} color={theme.text3} />
                  </Pressable>
                  <Pressable
                    onPress={() => toggleFileReviewed(activeDiffFile)}
                    hitSlop={6}
                    style={[
                      styles.miniPillBtn,
                      {
                        backgroundColor: activeFileReviewed ? theme.okSoft : theme.card,
                        borderColor: activeFileReviewed ? theme.okBorder : theme.border,
                      },
                    ]}
                  >
                    <Text
                      style={{
                        color: activeFileReviewed ? theme.ok : theme.text2,
                        fontSize: 10.5,
                        fontWeight: '700',
                      }}
                    >
                      {activeFileReviewed ? '✓ 已审' : '标记已审'}
                    </Text>
                  </Pressable>
                  <Pressable
                    onPress={() => {
                      const fileName = activeDiffFile.split(/[\\/]/).pop() || activeDiffFile;
                      openFilePreview(activeDiffFile, { baseDir: matchedRepoPath, title: fileName });
                    }}
                    hitSlop={8}
                    style={[styles.miniPillBtn, { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder }]}
                  >
                    <Text style={{ color: theme.accent, fontSize: 10.5, fontWeight: '700' }}>全文</Text>
                  </Pressable>
                </View>
              ) : null}

              {fileDiffLoading ? (
                <GlassSurface theme={theme} strong blur={false} radius={RADIUS.lg}>
                  <View style={styles.stateCard}>
                    <ActivityIndicator size="small" color={theme.accent} />
                    <Text style={{ color: theme.text3, fontSize: 13 }}>正在加载该文件 Diff…</Text>
                  </View>
                </GlassSurface>
              ) : fileDiffErr ? (
                <GlassSurface theme={theme} strong blur={false} radius={RADIUS.lg}>
                  <View style={styles.stateCard}>
                    <Ionicons name="alert-circle-outline" size={20} color={theme.err} />
                    <Text style={{ color: theme.err, fontSize: 13, textAlign: 'center' }} selectable>
                      加载失败：{fileDiffErr}
                    </Text>
                    <GlassButton
                      theme={theme}
                      variant="glass"
                      size="sm"
                      label="重新加载"
                      onPress={() => {
                        const fp = activeDiffFile;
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
              ) : fileDiffCache[activeDiffFile] ? (
                <>
                  {unanchoredActiveFileFindings.length > 0 && (
                    <View
                      style={[
                        styles.unanchoredWrap,
                        { backgroundColor: theme.card, borderColor: theme.border },
                      ]}
                    >
                      <View style={styles.unanchoredHeader}>
                        <Ionicons name="chatbubble-ellipses-outline" size={12} color={theme.text3} />
                        <Text style={{ color: theme.text3, fontSize: 11, fontWeight: '600' }}>
                          文件级评审意见 ({unanchoredActiveFileFindings.length})
                        </Text>
                      </View>
                      {unanchoredActiveFileFindings.map(entry => {
                        const isBlocker = entry.severity === 'blocker';
                        return (
                          <Pressable
                            key={`unanchored_${entry.index}`}
                            disabled={!canEditOpinion}
                            onPress={() => canEditOpinion && openFindingEditor(entry.index)}
                            style={({ pressed }) => [
                              styles.unanchoredItem,
                              {
                                backgroundColor: isBlocker ? theme.errSoft : theme.warnSoft,
                                borderColor: isBlocker ? theme.errBorder : theme.warnBorder,
                                opacity: pressed ? 0.78 : entry.included === false ? 0.62 : 1,
                              },
                            ]}
                          >
                            <View
                              style={[
                                styles.unanchoredSevTag,
                                { backgroundColor: isBlocker ? theme.err : theme.warn },
                              ]}
                            >
                              <Text
                                style={{
                                  color: theme.mode === 'dark' ? '#0B1120' : '#FFFFFF',
                                  fontSize: 10,
                                  fontWeight: '700',
                                }}
                              >
                                {isBlocker ? '需修改' : '建议'}
                              </Text>
                            </View>
                            {entry.line && entry.line > 0 ? (
                              <Text
                                style={{
                                  color: theme.text3,
                                  fontSize: 10.5,
                                  fontWeight: '700',
                                  fontFamily: MONO_FONT,
                                }}
                              >
                                L{entry.line}
                              </Text>
                            ) : null}
                            <Text
                              style={{ color: theme.text1, fontSize: 12, fontWeight: '600', flex: 1 }}
                              numberOfLines={2}
                            >
                              {entry.title}
                            </Text>
                            {canEditOpinion && (
                              <Ionicons name="create-outline" size={12.5} color={theme.text3} />
                            )}
                          </Pressable>
                        );
                      })}
                    </View>
                  )}
                  <View
                    onLayout={e => {
                      diffCodeYRef.current = e.nativeEvent.layout.y;
                    }}
                  >
                    <DiffCodeView
                      theme={theme}
                      diff={fileDiffCache[activeDiffFile]}
                      maxLines={320}
                      filePath={activeDiffFile}
                      highlightLine={
                        highlightDiffLine && highlightDiffLine.file === activeDiffFile
                          ? highlightDiffLine.line
                          : undefined
                      }
                      findingsByLine={activeFileFindingsByLine}
                      onPressLine={
                        canEditOpinion
                          ? lineNo => openNewFindingAtLine(activeDiffFile, lineNo)
                          : undefined
                      }
                      onPressFinding={canEditOpinion ? openFindingEditor : undefined}
                      onHighlightLineLayout={lineY => {
                        if (!highlightDiffLine || highlightDiffLine.file !== activeDiffFile) return;
                        const jumpKey = `${item.id}|${activeDiffFile}|${highlightDiffLine.line}`;
                        if (lastScrolledJumpKeyRef.current === jumpKey) return;
                        lastScrolledJumpKeyRef.current = jumpKey;
                        const targetY = Math.max(0, diffWrapYRef.current + diffCodeYRef.current + lineY - 96);
                        requestAnimationFrame(() => {
                          mainScrollRef.current?.scrollTo({ y: targetY, animated: true });
                        });
                      }}
                    />
                  </View>
                </>
              ) : (
                <GlassSurface theme={theme} strong blur={false} radius={RADIUS.lg}>
                  <View style={styles.stateCard}>
                    <Ionicons name="code-slash-outline" size={20} color={theme.text3} />
                    <Text style={{ color: theme.text3, fontSize: 13 }}>该文件无文本 Diff 内容</Text>
                  </View>
                </GlassSurface>
              )}
            </View>
          ) : loadingDiff ? (
            <GlassSurface theme={theme} strong blur={false} radius={RADIUS.lg}>
              <View style={styles.stateCard}>
                <ActivityIndicator size="small" color={theme.accent} />
                <Text style={{ color: theme.text3, fontSize: 13 }}>正在按需加载 Diff…</Text>
              </View>
            </GlassSurface>
          ) : diffError ? (
            <GlassSurface theme={theme} strong blur={false} radius={RADIUS.lg}>
              <View style={styles.stateCard}>
                <Ionicons name="alert-circle-outline" size={20} color={theme.err} />
                <Text style={{ color: theme.err, fontSize: 13, textAlign: 'center' }} selectable>
                  加载 Diff 失败：{diffError}
                </Text>
                <GlassButton theme={theme} variant="glass" size="sm" label="重试" onPress={onLoadDiff} />
              </View>
            </GlassSurface>
          ) : diffText ? (
            <DiffCodeView
              theme={theme}
              diff={diffText}
              maxLines={260}
              filePath={undefined}
            />
          ) : (
            <GlassSurface theme={theme} strong blur={false} radius={RADIUS.lg}>
              <View style={styles.stateCard}>
                <Ionicons name="code-slash-outline" size={20} color={theme.text3} />
                <Text style={{ color: theme.text3, fontSize: 13 }}>暂无 Diff 内容</Text>
              </View>
            </GlassSurface>
          )
        ) : tab === 'history' ? (
          historyList.length === 0 ? (
            <GlassSurface theme={theme} blur={false} radius={RADIUS.lg}>
              <View style={styles.stateCard}>
                <View style={[styles.emptyCircle, { backgroundColor: theme.sub }]}>
                  <Ionicons name="time-outline" size={22} color={theme.text3} />
                </View>
                <Text style={{ color: theme.text2, fontSize: 14, fontWeight: '600' }}>尚无历史评审轮次</Text>
                <Text style={{ color: theme.text3, fontSize: 12.5, textAlign: 'center' }}>
                  当前为第 1 轮评审，后续增量推送或手动重评后会在此留存每轮记录
                </Text>
              </View>
            </GlassSurface>
          ) : (
            <View style={{ gap: 10 }}>
              {historyList.map(h => {
                const subKey = (h.submittedAs || '').toUpperCase();
                const subLbl = HISTORY_ACTION_LABEL[subKey] || h.submittedAs || '';
                const subIsOk = subKey === 'PASS' || subKey === 'COMMENT_ONLY';
                const subIsErr = subKey === 'NOT_PASS';
                const hTime = formatClockTime(h.reviewedAt);
                return (
                  <GlassSurface key={`${h.round}_${h.commitSha || ''}`} theme={theme} blur={false} radius={RADIUS.lg}>
                    <View style={styles.cardInner}>
                      <View style={styles.historyTopRow}>
                        <View style={[styles.miniBadge, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                          <Text style={{ color: theme.text1, fontSize: 12, fontWeight: '700' }}>
                            第 {h.round} 轮
                          </Text>
                        </View>
                        {h.commitSha ? (
                          <View style={[styles.miniBadge, { backgroundColor: theme.codeBg, borderColor: theme.border }]}>
                            <Text style={{ color: theme.codeText, fontSize: 11, fontFamily: MONO_FONT }} selectable>
                              {h.commitSha.slice(0, 7)}
                            </Text>
                          </View>
                        ) : null}
                        <View
                          style={[
                            styles.miniBadge,
                            {
                              backgroundColor: h.verdict === 'pass' ? theme.okSoft : theme.warnSoft,
                              borderColor: h.verdict === 'pass' ? theme.okBorder : theme.warnBorder,
                            },
                          ]}
                        >
                          <Text
                            style={{
                              color: h.verdict === 'pass' ? theme.ok : theme.warn,
                              fontSize: 11,
                              fontWeight: '700',
                            }}
                          >
                            {h.verdict === 'pass' ? '通过' : `${(h.findings || []).length} 处问题`}
                          </Text>
                        </View>
                        {subLbl ? (
                          <View
                            style={[
                              styles.miniBadge,
                              {
                                marginLeft: 'auto',
                                backgroundColor: subIsOk ? theme.okSoft : subIsErr ? theme.errSoft : theme.sub,
                                borderColor: subIsOk ? theme.okBorder : subIsErr ? theme.errBorder : theme.border,
                              },
                            ]}
                          >
                            <Text
                              style={{
                                color: subIsOk ? theme.ok : subIsErr ? theme.err : theme.text3,
                                fontSize: 10.5,
                                fontWeight: '700',
                              }}
                            >
                              {subLbl}
                            </Text>
                          </View>
                        ) : hTime ? (
                          <Text style={{ color: theme.text3, fontSize: 11, marginLeft: 'auto' }} selectable>{hTime}</Text>
                        ) : null}
                      </View>
                      {subLbl && hTime ? (
                        <Text style={{ color: theme.text3, fontSize: 11 }} selectable>{hTime}</Text>
                      ) : null}
                      {h.summary ? (
                        <MarkdownView
                          theme={theme}
                          content={h.summary}
                          compact
                          baseDir={matchedRepoPath}
                          onFilePress={handleMarkdownFilePress}
                          resolveCodeFileRef={resolveChangedFileRefWithLine}
                        />
                      ) : null}
                      {h.changeBrief ? (
                        <View style={{ gap: 8 }}>
                          <Pressable
                            onPress={() => {
                              const k = `${item.id}:${h.round}`;
                              setHistBriefOpen(prev => ({ ...prev, [k]: !prev[k] }));
                            }}
                            style={{ flexDirection: 'row', alignItems: 'center', gap: 4, alignSelf: 'flex-start' }}
                          >
                            <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '600' }}>
                              {histBriefOpen[`${item.id}:${h.round}`] ? '收起该轮改动解读' : '查看该轮改动解读'}
                            </Text>
                            <Ionicons
                              name={histBriefOpen[`${item.id}:${h.round}`] ? 'chevron-up' : 'chevron-down'}
                              size={13}
                              color={theme.accent}
                            />
                          </Pressable>
                          {histBriefOpen[`${item.id}:${h.round}`] && (() => {
                            const prepHist = prepareChangeBriefForDisplay(
                              h.changeBrief || '',
                              resolveChangedFileRef,
                              fileStatsByPath,
                            );
                            return (
                              <View style={[styles.histBriefBox, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                                <MarkdownView
                                  theme={theme}
                                  content={prepHist.content}
                                  compact
                                  baseDir={matchedRepoPath}
                                  onFilePress={handleBriefFilePress}
                                  resolveCodeFileRef={raw => {
                                    const clean = String(raw || '').replace(/[\u200B\u2060]/g, '').trim();
                                    if (!clean) return null;
                                    const ln = extractLineNumberFromRef(clean);
                                    const changed = resolveChangedFileRef(clean);
                                    if (changed) return ln > 0 ? `${changed}:${ln}` : changed;
                                    const extracted = prepHist.extractedPathMap.get(clean.toLowerCase()) || null;
                                    if (!extracted) return null;
                                    return ln > 0 && !/:\d+(?:-\d+)?$/.test(extracted) ? `${extracted}:${ln}` : extracted;
                                  }}
                                />
                              </View>
                            );
                          })()}
                        </View>
                      ) : null}
                    </View>
                  </GlassSurface>
                );
              })}
            </View>
          )
        ) : (
          <>
            {/* Collapsible Compact MR Description Accordion (Collapsed by default to save above-the-fold space) */}
            {item.description && item.description.trim() ? (
              <GlassSurface theme={theme} blur={false} radius={RADIUS.md}>
                <Pressable
                  onPress={() => {
                    Haptics.selectionAsync().catch(() => {});
                    setDescExpanded(v => !v);
                  }}
                  style={styles.descHeaderRow}
                >
                  <View style={[styles.descTag, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                    <Text style={{ color: theme.text3, fontSize: 11, fontWeight: '700' }}>MR 说明</Text>
                  </View>
                  {!descExpanded ? (
                    <Text
                      style={[styles.descPreviewText, { color: theme.text2 }]}
                      numberOfLines={1}
                      ellipsizeMode="tail"
                    >
                      {cleanedDescPreview || '查看完整说明'}
                    </Text>
                  ) : (
                    <View style={{ flex: 1 }} />
                  )}
                  <View style={styles.descToggle}>
                    <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '600' }}>
                      {descExpanded ? '收起' : '展开'}
                    </Text>
                    <Ionicons
                      name={descExpanded ? 'chevron-up' : 'chevron-down'}
                      size={13.5}
                      color={theme.accent}
                    />
                  </View>
                </Pressable>
                {descExpanded && (
                  <View style={[styles.descBody, { borderTopColor: theme.border }]}>
                    <MarkdownView
                      theme={theme}
                      content={item.description}
                      compact
                      baseDir={matchedRepoPath}
                      onFilePress={handleMarkdownFilePress}
                      resolveCodeFileRef={resolveChangedFileRefWithLine}
                    />
                  </View>
                )}
              </GlassSurface>
            ) : null}

            {/* Streamlined Overall Review Summary Card */}
            <GlassSurface theme={theme} blur={false} radius={RADIUS.lg}>
              <View style={styles.cardInner}>
                {/* Clean 2-side card header */}
                <View style={styles.summaryHeader}>
                  <View style={{ flexDirection: 'row', alignItems: 'center', gap: 7 }}>
                    <Text style={[styles.secLbl, { color: theme.text2 }]}>总评意见</Text>
                    {publishInfo.isPublished && (
                      <View
                        style={[
                          styles.miniBadge,
                          { backgroundColor: theme.okSoft, borderColor: theme.okBorder },
                        ]}
                      >
                        <Ionicons name="checkmark" size={10.5} color={theme.ok} />
                        <Text style={{ color: theme.ok, fontSize: 10.5, fontWeight: '700' }}>已发</Text>
                      </View>
                    )}
                  </View>
                  {canEditOpinion && (
                    <Pressable
                      onPress={() => {
                        Haptics.selectionAsync().catch(() => {});
                        setSummaryMode(m => (m === 'edit' ? 'preview' : 'edit'));
                      }}
                      hitSlop={6}
                      style={[styles.miniModePill, { backgroundColor: theme.sub, borderColor: theme.border }]}
                    >
                      <Ionicons
                        name={summaryMode === 'edit' ? 'eye-outline' : 'create-outline'}
                        size={12}
                        color={theme.accent}
                      />
                      <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '700' }}>
                        {summaryMode === 'edit' ? '预览' : '编辑'}
                      </Text>
                    </Pressable>
                  )}
                </View>

                {canEditOpinion && summaryMode === 'edit' ? (
                  <TextInput
                    style={[
                      styles.ta,
                      {
                        backgroundColor: theme.sub,
                        borderColor: summaryFocused ? theme.accentBorder : theme.border,
                        color: theme.text1,
                      },
                    ]}
                    value={summary}
                    onFocus={() => setSummaryFocused(true)}
                    onBlur={() => setSummaryFocused(false)}
                    onChangeText={txt => {
                      setSummary(txt);
                      scheduleDraftSave(txt, findings);
                    }}
                    multiline
                    placeholder="输入或修改将发布到云效的总评意见…"
                    placeholderTextColor={theme.text3}
                  />
                ) : summary.trim() ? (
                  <View style={[styles.summaryPreviewBox, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                    <MarkdownView
                      theme={theme}
                      content={summary}
                      baseDir={matchedRepoPath}
                      onFilePress={handleMarkdownFilePress}
                      resolveCodeFileRef={resolveChangedFileRefWithLine}
                    />
                  </View>
                ) : (
                  <Text style={{ color: theme.text3, fontSize: 13 }} selectable>
                    {isWorking ? '正在生成评审意见…' : '暂无评审意见，可直接编辑输入后发布'}
                  </Text>
                )}

                {/* Dedicated Uncrowded Publish Mode Row */}
                {canEditOpinion && (
                  <View style={[styles.formatBar, { borderTopColor: theme.border }]}>
                    <Text style={{ color: theme.text3, fontSize: 12, fontWeight: '600' }}>发布方式</Text>
                    <View style={[styles.miniSegTrack, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                      <Pressable
                        hitSlop={6}
                        onPress={() => {
                          Haptics.selectionAsync().catch(() => {});
                          setCommentFormat('inline_and_summary');
                        }}
                        style={[
                          styles.miniSegBtn,
                          commentFormat === 'inline_and_summary' && {
                            backgroundColor: theme.accentSoft,
                            borderColor: theme.accentBorder,
                            borderWidth: StyleSheet.hairlineWidth,
                          },
                        ]}
                      >
                        <Text
                          style={{
                            color: commentFormat === 'inline_and_summary' ? theme.accent : theme.text3,
                            fontSize: 11.5,
                            fontWeight: '700',
                          }}
                        >
                          行内 + 总结
                        </Text>
                      </Pressable>
                      <Pressable
                        hitSlop={6}
                        onPress={() => {
                          Haptics.selectionAsync().catch(() => {});
                          setCommentFormat('global_only');
                        }}
                        style={[
                          styles.miniSegBtn,
                          commentFormat === 'global_only' && {
                            backgroundColor: theme.accentSoft,
                            borderColor: theme.accentBorder,
                            borderWidth: StyleSheet.hairlineWidth,
                          },
                        ]}
                      >
                        <Text
                          style={{
                            color: commentFormat === 'global_only' ? theme.accent : theme.text3,
                            fontSize: 11.5,
                            fontWeight: '700',
                          }}
                        >
                          仅全局
                        </Text>
                      </Pressable>
                    </View>
                  </View>
                )}

                {showResidualWritebackNote ? (
                  <View style={[styles.infoNoteRow, { backgroundColor: theme.sub }]}>
                    <Ionicons name="information-circle-outline" size={14} color={theme.text3} />
                    <Text style={{ color: theme.text3, fontSize: 12, flex: 1, lineHeight: 17 }} selectable>
                      {item.writebackNote}
                    </Text>
                  </View>
                ) : null}
              </View>
            </GlassSurface>

            {/* Findings Section */}
            <View style={{ gap: 10 }}>
              <View style={styles.findingsHeader}>
                <View style={{ flex: 1, gap: 2 }}>
                  <Text style={[styles.secLbl, { color: theme.text1, fontSize: 13.5 }]}>问题明细</Text>
                  {findingsCountHint ? (
                    <Text style={{ color: theme.text3, fontSize: 11.5 }}>{findingsCountHint}</Text>
                  ) : null}
                </View>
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
                    style={[
                      styles.addFindingPill,
                      { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder },
                    ]}
                  >
                    <Ionicons name="add" size={14} color={theme.accent} />
                    <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '700' }}>添加意见</Text>
                  </Pressable>
                )}
              </View>

              {findings.length === 0 ? (
                !isWorking && item.status !== 'failed' && (item.verdict === 'pass' || item.status === 'passed') ? (
                  <GlassSurface theme={theme} blur={false} radius={RADIUS.lg} style={{ borderColor: theme.okBorder }}>
                    <View style={[styles.cardInner, { flexDirection: 'row', alignItems: 'center', gap: 8 }]}>
                      <Ionicons name="checkmark-circle" size={18} color={theme.ok} />
                      <Text style={{ color: theme.ok, fontSize: 14, fontWeight: '600' }}>
                        未发现阻塞或风险问题
                      </Text>
                    </View>
                  </GlassSurface>
                ) : !isWorking ? (
                  <GlassSurface theme={theme} blur={false} radius={RADIUS.lg}>
                    <View style={styles.cardInner}>
                      <Text style={{ color: theme.text3, fontSize: 13 }}>暂无具体问题条目</Text>
                    </View>
                  </GlassSurface>
                ) : null
              ) : (
                orderedFindings.map(({ f, idx }) => {
                  const fPublished = isFindingPublished(f);
                  const fKey = getFindingKey(f, idx);
                  const isRepublishChecked = fPublished && Boolean(republishIds[fKey]);
                  const isSelected = fPublished ? isRepublishChecked : f.included !== false;
                  const isBlocker = f.severity === 'blocker';
                  const sevColor = isBlocker ? theme.err : theme.warn;
                  const loc = f.filePath ? formatFileLocation(f.filePath, f.line) : null;

                  const isDeemphasized = !fPublished && !isSelected;
                  const cardBorderColor = fPublished
                    ? isRepublishChecked
                      ? theme.accentBorder
                      : theme.okBorder
                    : isDeemphasized
                      ? theme.border
                      : undefined;

                  return (
                    <View key={fKey}>
                      <GlassSurface
                        theme={theme}
                        blur={false}
                        radius={RADIUS.lg}
                        style={[
                          cardBorderColor ? { borderColor: cardBorderColor } : null,
                          isDeemphasized ? { backgroundColor: theme.sub } : null,
                        ]}
                      >
                        <View style={[styles.findingInner, isDeemphasized ? { opacity: 0.86 } : null]}>
                          {/* Layer 1: Checkbox + Severity + Publish Badge + Edit */}
                          <View style={styles.findingTopRow}>
                            <Pressable
                              onPress={() => canEditOpinion && toggleFinding(idx)}
                              hitSlop={6}
                              style={styles.findingTopLeft}
                            >
                              <Ionicons
                                name={isSelected ? 'checkbox' : 'square-outline'}
                                size={19}
                                color={
                                  isSelected
                                    ? theme.accent
                                    : fPublished
                                      ? theme.ok
                                      : theme.text3
                                }
                              />
                              <View
                                style={[
                                  styles.miniBadge,
                                  {
                                    backgroundColor: isBlocker ? theme.errSoft : theme.warnSoft,
                                    borderColor: isBlocker ? theme.errBorder : theme.warnBorder,
                                  },
                                ]}
                              >
                                <Text style={{ color: sevColor, fontSize: 11, fontWeight: '700' }}>
                                  {isBlocker ? '需修改' : '建议'}
                                </Text>
                              </View>

                              {fPublished ? (
                                <View
                                  style={[
                                    styles.miniBadge,
                                    { backgroundColor: theme.okSoft, borderColor: theme.okBorder },
                                  ]}
                                >
                                  <Ionicons name="checkmark-circle" size={11.5} color={theme.ok} />
                                  <Text style={{ color: theme.ok, fontSize: 11, fontWeight: '700' }}>
                                    已发布
                                  </Text>
                                </View>
                              ) : f.isDraft ? (
                                <View
                                  style={[
                                    styles.miniBadge,
                                    { backgroundColor: theme.warnSoft, borderColor: theme.warnBorder },
                                  ]}
                                >
                                  <Text style={{ color: theme.warn, fontSize: 11, fontWeight: '700' }}>
                                    草稿
                                  </Text>
                                </View>
                              ) : commentFormat === 'inline_and_summary' && f.inlineValid ? (
                                <View
                                  style={[
                                    styles.miniBadge,
                                    { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder },
                                  ]}
                                >
                                  <Text style={{ color: theme.accent, fontSize: 10.5, fontWeight: '700' }}>
                                    行内
                                  </Text>
                                </View>
                              ) : null}

                              {isRepublishChecked && (
                                <View
                                  style={[
                                    styles.miniBadge,
                                    { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder },
                                  ]}
                                >
                                  <Text style={{ color: theme.accent, fontSize: 10.5, fontWeight: '700' }}>
                                    再次发布
                                  </Text>
                                </View>
                              )}
                            </Pressable>

                            {canEditOpinion && (
                              <Pressable
                                hitSlop={8}
                                style={[
                                  styles.editBtnPill,
                                  { backgroundColor: theme.sub, borderColor: theme.border },
                                ]}
                                onPress={() => openFindingEditor(idx)}
                              >
                                <Ionicons name="create-outline" size={12.5} color={theme.text2} />
                                <Text style={{ color: theme.text2, fontSize: 11.5, fontWeight: '600' }}>编辑</Text>
                              </Pressable>
                            )}
                          </View>

                          {/* Layer 2: Clear High-Contrast Title */}
                          <InlineMarkdownText
                            theme={theme}
                            content={f.title}
                            style={{ ...styles.fTitle, color: theme.text1 }}
                            selectable
                          />

                          {/* Layer 3: Standalone Readable File Location Pill (Filename + Line prioritized!) */}
                          {loc ? (
                            <Pressable
                              onPress={() => {
                                jumpToFindingFile(f.filePath, f.line);
                              }}
                              onLongPress={() =>
                                copyWithFeedback(
                                  f.line && f.line > 0 ? `${f.filePath}:${f.line}` : f.filePath,
                                  '已复制路径',
                                )
                              }
                              style={({ pressed }) => [
                                styles.fileLocPill,
                                {
                                  backgroundColor: theme.codeBg,
                                  borderColor: theme.accentBorder,
                                  opacity: pressed ? 0.78 : 1,
                                },
                              ]}
                            >
                              <View style={styles.fileLocTop}>
                                <Ionicons name="document-text-outline" size={13.5} color={theme.accent} />
                                <Text
                                  style={[styles.fileLocName, { color: theme.accent }]}
                                  numberOfLines={1}
                                  ellipsizeMode="middle"
                                >
                                  {loc.fileName}
                                </Text>
                                {loc.lineLabel ? (
                                  <View
                                    style={[
                                      styles.lineNumChip,
                                      { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder },
                                    ]}
                                  >
                                    <Text style={[styles.lineNumText, { color: theme.codeText }]}>
                                      {loc.lineLabel}
                                    </Text>
                                  </View>
                                ) : null}
                                <Ionicons
                                  name="open-outline"
                                  size={12.5}
                                  color={theme.accent}
                                  style={{ marginLeft: 'auto' }}
                                />
                              </View>
                              {loc.dirHint ? (
                                <Text
                                  style={[styles.fileLocDir, { color: theme.text3 }]}
                                  numberOfLines={1}
                                  ellipsizeMode="head"
                                >
                                  {loc.dirHint}
                                </Text>
                              ) : null}
                            </Pressable>
                          ) : (
                            <View style={[styles.globalTagPill, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                              <Ionicons name="globe-outline" size={12} color={theme.text3} />
                              <Text style={{ color: theme.text3, fontSize: 11.5, fontWeight: '600' }}>全局意见</Text>
                            </View>
                          )}

                          {/* Layer 4: Description & Distinct Suggestion Callout */}
                          {f.detail && f.detail !== f.title ? (
                            <View style={{ paddingTop: 1 }}>
                              <MarkdownView
                                theme={theme}
                                content={f.detail}
                                compact
                                baseDir={matchedRepoPath}
                                onFilePress={handleMarkdownFilePress}
                                resolveCodeFileRef={resolveChangedFileRefWithLine}
                              />
                            </View>
                          ) : null}

                          {f.suggestion ? (
                            <View
                              style={[
                                styles.suggestionCallout,
                                {
                                  backgroundColor: theme.sub,
                                  borderLeftColor: theme.accent,
                                  borderColor: theme.border,
                                },
                              ]}
                            >
                              <View style={{ flexDirection: 'row', alignItems: 'center', gap: 4 }}>
                                <Ionicons name="bulb-outline" size={12.5} color={theme.accent} />
                                <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '700' }}>
                                  建议改法
                                </Text>
                              </View>
                              <MarkdownView
                                theme={theme}
                                content={f.suggestion}
                                compact
                                baseDir={matchedRepoPath}
                                onFilePress={handleMarkdownFilePress}
                                resolveCodeFileRef={resolveChangedFileRefWithLine}
                              />
                            </View>
                          ) : null}

                          {fPublished && canEditOpinion && (
                            <Pressable
                              onPress={() => toggleFinding(idx)}
                              style={[styles.publishedHintRow, { borderTopColor: theme.border }]}
                            >
                              <Ionicons
                                name={isRepublishChecked ? 'repeat-outline' : 'checkmark-done-outline'}
                                size={12.5}
                                color={isRepublishChecked ? theme.accent : theme.ok}
                              />
                              <Text
                                style={{
                                  color: isRepublishChecked ? theme.accent : theme.text3,
                                  fontSize: 11,
                                  fontWeight: isRepublishChecked ? '600' : '500',
                                }}
                              >
                                {isRepublishChecked
                                  ? '已勾选 · 提交时将再次发布此意见'
                                  : '已发至云效 · 勾选可再次发布'}
                              </Text>
                            </Pressable>
                          )}
                        </View>
                      </GlassSurface>
                    </View>
                  );
                })
              )}
            </View>
          </>
        )}
      </ScrollView>

      {/* Bottom Action Bar */}
      {canEditOpinion && (
        <View style={styles.footWrap}>
          <GlassSurface theme={theme} strong radius={RADIUS.xl}>
            {canSubmit ? (
              <View style={styles.footCol}>
                {publishInfo.isPublished && pendingPublishCnt === 0 && (
                  <View style={styles.footPublishedHint}>
                    <Ionicons name="checkmark-circle" size={11.5} color={theme.ok} />
                    <Text style={{ color: theme.ok, fontSize: 11, fontWeight: '600', lineHeight: 14 }} numberOfLines={1}>
                      意见已发布到云效 · 可直接决定通过/不通过
                    </Text>
                  </View>
                )}

                <View style={styles.foot}>
                  <GlassButton
                    theme={theme}
                    variant={publishBtnState.variant}
                    size="sm"
                    icon={publishBtnState.icon}
                    label={publishBtnState.label}
                    disabled={submitting || (!summary.trim() && pendingPublishCnt === 0)}
                    onPress={() => confirmAndSubmit('COMMENT_ONLY', false)}
                    style={{ flex: publishBtnState.flex }}
                  />
                  <Pressable
                    disabled={submitting}
                    onPress={() => {
                      if (submitting) return;
                      Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light).catch(() => {});
                      confirmAndSubmit('NOT_PASS', false);
                    }}
                    style={({ pressed }) => [
                      styles.rejectActionBtn,
                      {
                        backgroundColor: rejectBtnBg,
                        borderColor: rejectBtnBorder,
                        opacity: submitting ? 0.45 : pressed ? 0.8 : 1,
                        transform: [{ scale: pressed ? 0.97 : 1 }],
                      },
                    ]}
                  >
                    <Text style={[styles.rejectActionLabel, { color: rejectBtnFg }]} numberOfLines={1}>
                      不通过
                    </Text>
                  </Pressable>
                  <GlassButton
                    theme={theme}
                    variant={emphasizePassBtn ? 'success' : 'glass'}
                    size="sm"
                    icon="checkmark"
                    label="通过"
                    disabled={submitting}
                    onPress={() => confirmAndSubmit('PASS', false)}
                    style={{ flex: 0.95 }}
                  />
                </View>

                {showDraftAction && (
                  <Pressable
                    disabled={submitting}
                    onPress={() => confirmAndSubmit('COMMENT_ONLY', true)}
                    style={({ pressed }) => [
                      styles.draftLinkPill,
                      {
                        backgroundColor: theme.sub,
                        borderColor: theme.border,
                        opacity: submitting ? 0.45 : pressed ? 0.78 : 1,
                      },
                    ]}
                  >
                    <Ionicons name="document-outline" size={13} color={theme.text2} />
                    <Text style={{ color: theme.text2, fontSize: 12, fontWeight: '600' }}>
                      存为云效草稿（仅自己可见）
                    </Text>
                  </Pressable>
                )}
              </View>
            ) : (
              <View style={styles.footCol}>
                <View style={styles.footPublishedHint}>
                  <Ionicons name="checkmark-circle" size={11.5} color={theme.ok} />
                  <Text style={{ color: theme.ok, fontSize: 11, fontWeight: '600', lineHeight: 14 }} numberOfLines={1}>
                    已审批通过 · 可按需追加评审意见
                  </Text>
                </View>
                <View style={styles.foot}>
                  <GlassButton
                    theme={theme}
                    variant={pendingPublishCnt > 0 ? 'primary' : 'glass'}
                    size="sm"
                    icon="send-outline"
                    label={
                      submitting
                        ? '发布中…'
                        : pendingPublishCnt > 0
                          ? `追加发布意见 (${pendingPublishCnt})`
                          : '追加发布评审意见到云效'
                    }
                    disabled={submitting || (!summary.trim() && pendingPublishCnt === 0)}
                    onPress={() => confirmAndSubmit('COMMENT_ONLY', false)}
                    style={{ flex: 1 }}
                  />
                </View>
              </View>
            )}
          </GlassSurface>
        </View>
      )}

      {/* Link Task / Requirement BottomSheet */}
      <BottomSheet
        visible={linkSheetOpen}
        title="关联任务 / 需求"
        theme={theme}
        onClose={() => setLinkSheetOpen(false)}
      >
        <View style={{ gap: 10, paddingBottom: 10 }}>
          <TextInput
            style={[styles.sheetInput, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
            value={linkSerialDraft}
            onChangeText={setLinkSerialDraft}
            placeholder="输入云效单号（如 WTFP-2041）"
            placeholderTextColor={theme.text3}
            autoCapitalize="characters"
          />
          {tasks.length > 0 && (
            <>
              <TextInput
                style={[styles.sheetInput, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
                value={linkTaskQuery}
                onChangeText={setLinkTaskQuery}
                placeholder="搜索本地星舵任务（可选）"
                placeholderTextColor={theme.text3}
              />
              <ScrollView
                style={{ maxHeight: 200 }}
                keyboardShouldPersistTaps="handled"
                showsVerticalScrollIndicator={false}
                contentContainerStyle={{ gap: 6 }}
              >
                {filteredLinkTasks.map(tk => {
                  const selected = linkTaskIdDraft === tk.id;
                  return (
                    <Pressable
                      key={tk.id}
                      onPress={() => {
                        Haptics.selectionAsync().catch(() => {});
                        setLinkTaskIdDraft(selected ? '' : tk.id);
                      }}
                      style={[
                        styles.linkTaskOption,
                        {
                          backgroundColor: selected ? theme.accentSoft : theme.sub,
                          borderColor: selected ? theme.accentBorder : theme.border,
                        },
                      ]}
                    >
                      <Ionicons
                        name={selected ? 'checkmark-circle' : 'ellipse-outline'}
                        size={16}
                        color={selected ? theme.accent : theme.text3}
                      />
                      <Text
                        style={{ color: selected ? theme.accent : theme.text1, fontSize: 12.5, fontWeight: selected ? '700' : '500', flex: 1 }}
                        numberOfLines={1}
                      >
                        {tk.sourceLabel ? `[${tk.sourceLabel}] ` : ''}
                        {tk.title}
                      </Text>
                    </Pressable>
                  );
                })}
              </ScrollView>
            </>
          )}
          <View style={{ flexDirection: 'row', gap: 8, marginTop: 2 }}>
            {(item.linkedTaskId || item.linkedWorkitemSerial) && onLinkTask ? (
              <GlassButton
                theme={theme}
                variant="glass"
                size="md"
                label="取消关联"
                disabled={linkSaving}
                onPress={async () => {
                  const res = await onLinkTask(item.id, '', '');
                  if (res !== null) setLinkSheetOpen(false);
                }}
                style={{ flex: 0.8 }}
              />
            ) : null}
            <GlassButton
              theme={theme}
              variant="primary"
              size="md"
              label={linkSaving ? '保存中…' : '保存关联'}
              disabled={linkSaving || !onLinkTask}
              onPress={async () => {
                if (!onLinkTask) return;
                const res = await onLinkTask(item.id, linkTaskIdDraft.trim(), linkSerialDraft.trim());
                if (res !== null) setLinkSheetOpen(false);
              }}
              style={{ flex: 1 }}
            />
          </View>
        </View>
      </BottomSheet>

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
            disabled={!online || submitting}
            onPress={() => {
              if (!online || submitting) return;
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
            disabled={!online || submitting}
            onPress={() => {
              if (!online || submitting) return;
              setMoreSheetOpen(false);
              Alert.alert('确认忽略此 MR', '忽略后不再自动跟进，仍可手动重新评审。', [
                { text: '取消', style: 'cancel' },
                {
                  text: '确认忽略',
                  onPress: () => {
                    if (!online || submitting) return;
                    void onDismiss();
                  },
                },
              ]);
            }}
          />
          <GlassButton
            theme={theme}
            variant="danger"
            size="lg"
            icon="trash-outline"
            label="删除本地记录"
            disabled={!online || submitting}
            onPress={() => {
              if (!online || submitting) return;
              setMoreSheetOpen(false);
              Alert.alert('确认删除', '仅删除本地评审记录，不影响云效上的 MR 与评论。', [
                { text: '取消', style: 'cancel' },
                {
                  text: '确认删除',
                  style: 'destructive',
                  onPress: () => {
                    if (!online || submitting) return;
                    void onDelete();
                  },
                },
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
          <ScrollView
            keyboardShouldPersistTaps="handled"
            showsVerticalScrollIndicator={false}
            contentContainerStyle={{ gap: 10, paddingBottom: 12 }}
          >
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
          </ScrollView>
        )}
      </BottomSheet>
      {/* Floating Copy Feedback Toast */}
      {toastMsg ? (
        <View
          style={[styles.toastWrap, { bottom: canEditOpinion ? 94 : 34 }]}
          pointerEvents="none"
        >
          <View
            style={[
              styles.toastPill,
              {
                backgroundColor: theme.glassBgStrong,
                borderColor: theme.okBorder,
                shadowColor: theme.shadowColor,
              },
            ]}
          >
            <Ionicons name="checkmark-circle" size={14} color={theme.ok} />
            <Text style={{ color: theme.text1, fontSize: 12, fontWeight: '600' }}>{toastMsg}</Text>
          </View>
        </View>
      ) : null}
    </KeyboardAvoidingView>
  );
}

const styles = StyleSheet.create({
  root: { flex: 1 },
  nav: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    paddingHorizontal: 16,
    paddingTop: 10,
    paddingBottom: 10,
    gap: 8,
  },
  navLeft: {
    flexShrink: 0,
    alignItems: 'flex-start',
  },
  navRight: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'flex-end',
    flexShrink: 0,
    gap: 5,
  },
  navPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 10,
    paddingVertical: 7,
  },
  navTitleWrap: {
    flex: 1,
    minWidth: 0,
    alignItems: 'center',
    justifyContent: 'center',
  },
  navTitle: {
    textAlign: 'center',
    fontSize: 15,
    fontWeight: '700',
    letterSpacing: -0.2,
  },
  segWrap: { paddingHorizontal: 16, marginBottom: 8 },
  segRow: { flexDirection: 'row', padding: 4, gap: 4 },
  segBtn: {
    flex: 1,
    alignItems: 'center',
    justifyContent: 'center',
    paddingVertical: 8,
    borderRadius: RADIUS.pill,
  },
  body: { paddingHorizontal: 16, paddingTop: 2, gap: 11 },

  // Compact 1-Line Hero Summary Bar (used on 意见 & Diff tabs)
  compactHeroBar: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    minHeight: 34,
    paddingHorizontal: 10,
    paddingVertical: 5,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
  },
  compactHeroStatus: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 7,
    paddingVertical: 2,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
    flexShrink: 0,
  },
  compactHeroDot: {
    width: 6,
    height: 6,
    borderRadius: 3,
  },
  compactHeroTitle: {
    flex: 1,
    minWidth: 0,
    fontSize: 12.5,
    fontWeight: '600',
  },

  // MR Overview Card
  overviewInner: { padding: 14, gap: 10 },
  overviewTopRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 8,
  },
  overviewBadgeGroup: {
    flexDirection: 'row',
    alignItems: 'center',
    flexWrap: 'wrap',
    gap: 6,
    flex: 1,
  },
  overviewRightActions: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    flexShrink: 0,
  },
  statusPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 8.5,
    paddingVertical: 3.5,
    borderRadius: RADIUS.pill,
  },
  yunxiaoLinkPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 3,
    paddingHorizontal: 9,
    paddingVertical: 4,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  title: {
    fontSize: 16.5,
    fontWeight: '700',
    lineHeight: 23,
    letterSpacing: -0.25,
  },
  overviewMetaRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 8,
  },
  metaAuthorGroup: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    flex: 1,
  },
  diffStatInline: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 3,
  },
  monoDiffStat: {
    fontSize: 11.5,
    fontWeight: '700',
    fontFamily: MONO_FONT,
  },
  branchFlowPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 9,
    paddingVertical: 5.5,
    borderRadius: RADIUS.sm,
    borderWidth: StyleSheet.hairlineWidth,
  },
  branchFlowText: {
    fontSize: 11.5,
    fontFamily: MONO_FONT,
    flexShrink: 1,
  },
  riskStrip: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 10,
    paddingVertical: 6.5,
    borderRadius: RADIUS.sm,
  },
  riskStripText: {
    fontSize: 12,
    fontWeight: '600',
    lineHeight: 17,
    flex: 1,
  },

  // Prominent Published / Draft / Error Status Banner
  publishBanner: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 11,
    paddingHorizontal: 13,
    paddingVertical: 11,
    borderRadius: RADIUS.lg,
    borderWidth: StyleSheet.hairlineWidth,
  },
  publishIconCircle: {
    width: 26,
    height: 26,
    borderRadius: 13,
    alignItems: 'center',
    justifyContent: 'center',
  },
  publishBannerTitle: {
    fontSize: 13.5,
    fontWeight: '700',
    lineHeight: 18,
  },
  publishBannerSub: {
    fontSize: 12,
    lineHeight: 16.5,
  },

  // Collapsible MR Description Accordion
  descHeaderRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingHorizontal: 13,
    paddingVertical: 10,
  },
  descTag: {
    paddingHorizontal: 7,
    paddingVertical: 2.5,
    borderRadius: RADIUS.sm,
  },
  descPreviewText: {
    flex: 1,
    fontSize: 12.5,
    lineHeight: 17,
  },
  descToggle: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 2,
  },
  descBody: {
    paddingHorizontal: 13,
    paddingTop: 10,
    paddingBottom: 12,
    borderTopWidth: StyleSheet.hairlineWidth,
  },

  // Live / Error Banners
  liveRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 10,
    padding: 12,
  },

  // Summary Card
  cardInner: { padding: 14, gap: 10 },
  summaryHeader: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 8,
  },
  secLbl: { fontSize: 13, fontWeight: '700', letterSpacing: -0.1 },
  ta: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.md,
    paddingHorizontal: 12,
    paddingVertical: 10,
    minHeight: 84,
    fontSize: 14,
    lineHeight: 21,
    textAlignVertical: 'top',
  },
  summaryPreviewBox: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.md,
    padding: 11,
  },
  formatBar: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    paddingTop: 9,
    borderTopWidth: StyleSheet.hairlineWidth,
  },
  infoNoteRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 10,
    paddingVertical: 7,
    borderRadius: RADIUS.sm,
  },
  miniSegTrack: {
    flexDirection: 'row',
    alignItems: 'center',
    padding: 2.5,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
    gap: 2,
  },
  miniSegBtn: {
    paddingHorizontal: 10,
    paddingVertical: 4,
    borderRadius: RADIUS.pill,
  },
  miniModePill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 10,
    paddingVertical: 4.5,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },

  // Findings Section & Cards
  findingsHeader: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    paddingHorizontal: 2,
    marginTop: 2,
    gap: 8,
  },
  addFindingPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 3,
    paddingHorizontal: 10,
    paddingVertical: 5,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  findingInner: { padding: 14, gap: 10 },
  findingTopRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 8,
  },
  findingTopLeft: {
    flexDirection: 'row',
    alignItems: 'center',
    flexWrap: 'wrap',
    gap: 6,
    flex: 1,
  },
  editBtnPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 3.5,
    paddingHorizontal: 8.5,
    paddingVertical: 4,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  miniBadge: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 3.5,
    paddingHorizontal: 7.5,
    paddingVertical: 2.5,
    borderRadius: RADIUS.pill,
  },
  fTitle: {
    fontSize: 15,
    fontWeight: '700',
    lineHeight: 21.5,
    letterSpacing: -0.15,
  },
  fileLocPill: {
    paddingHorizontal: 10,
    paddingVertical: 7,
    borderRadius: RADIUS.sm,
    borderWidth: StyleSheet.hairlineWidth,
    gap: 3,
  },
  fileLocTop: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
  },
  fileLocName: {
    fontSize: 12.5,
    fontWeight: '700',
    fontFamily: MONO_FONT,
    flexShrink: 1,
  },
  lineNumChip: {
    paddingHorizontal: 6,
    paddingVertical: 1.5,
    borderRadius: 6,
  },
  lineNumText: {
    fontSize: 11,
    fontWeight: '700',
    fontFamily: MONO_FONT,
  },
  fileLocDir: {
    fontSize: 11,
    fontFamily: MONO_FONT,
    paddingLeft: 19,
  },
  globalTagPill: {
    flexDirection: 'row',
    alignItems: 'center',
    alignSelf: 'flex-start',
    gap: 5,
    paddingHorizontal: 9,
    paddingVertical: 4,
    borderRadius: RADIUS.sm,
  },
  suggestionCallout: {
    borderWidth: StyleSheet.hairlineWidth,
    borderLeftWidth: 3,
    borderRadius: RADIUS.sm,
    paddingHorizontal: 10,
    paddingVertical: 8,
    gap: 4,
  },
  publishedHintRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    paddingTop: 8,
    borderTopWidth: StyleSheet.hairlineWidth,
  },

  // Diff & History Tabs
  diffToolbarWrap: {
    gap: 6,
  },
  diffToolbarRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
  },
  diffProgressPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 8,
    paddingVertical: 4.5,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
    flexShrink: 0,
  },
  diffSegTrack: {
    flex: 1,
    flexDirection: 'row',
    alignItems: 'center',
    padding: 2,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
    gap: 2,
  },
  diffSegBtn: {
    flex: 1,
    alignItems: 'center',
    justifyContent: 'center',
    paddingHorizontal: 6,
    paddingVertical: 3.5,
    borderRadius: RADIUS.pill,
  },
  diffSearchIconBtn: {
    width: 28,
    height: 28,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
    alignItems: 'center',
    justifyContent: 'center',
    flexShrink: 0,
  },
  diffSearchBar: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 7,
    paddingHorizontal: 10,
    minHeight: 33,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
  },
  diffSearchInput: {
    flex: 1,
    fontSize: 12.5,
    lineHeight: 18,
    paddingVertical: 0,
    textAlignVertical: 'center',
    includeFontPadding: false,
  },
  diffEmptyFilterRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 7,
    paddingHorizontal: 10,
    paddingVertical: 7,
    borderRadius: RADIUS.sm,
    borderWidth: StyleSheet.hairlineWidth,
  },
  unanchoredWrap: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.md,
    padding: 9,
    gap: 6,
  },
  unanchoredHeader: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
  },
  unanchoredItem: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 8.5,
    paddingVertical: 6.5,
    borderRadius: RADIUS.sm,
    borderWidth: StyleSheet.hairlineWidth,
  },
  unanchoredSevTag: {
    paddingHorizontal: 5.5,
    paddingVertical: 1.5,
    borderRadius: 5,
    flexShrink: 0,
  },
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
    paddingHorizontal: 5.5,
    paddingVertical: 1,
    borderRadius: RADIUS.pill,
  },
  diffPathBar: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingHorizontal: 10,
    paddingVertical: 6.5,
    borderRadius: RADIUS.sm,
    borderWidth: StyleSheet.hairlineWidth,
  },
  diffPathTouch: {
    flex: 1,
    minWidth: 0,
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
  },
  diffPathText: {
    flex: 1,
    minWidth: 0,
    fontSize: 11.5,
    fontFamily: MONO_FONT,
  },
  briefFilesWrap: {
    paddingTop: 9,
    marginTop: 2,
    borderTopWidth: StyleSheet.hairlineWidth,
    gap: 6,
  },
  briefFilesHeader: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4.5,
  },
  briefFilesScroll: {
    flexGrow: 0,
  },
  briefFilesRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingVertical: 1,
  },
  briefFileChip: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4.5,
    height: 28,
    paddingHorizontal: 9,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  briefFileChipName: {
    fontSize: 11.5,
    fontWeight: '600',
    fontFamily: MONO_FONT,
    maxWidth: 200,
  },
  briefFileChipStats: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 3,
  },
  briefFileChipDiffNum: {
    fontSize: 10,
    fontWeight: '700',
    fontFamily: MONO_FONT,
  },
  miniPillBtn: {
    paddingHorizontal: 8,
    paddingVertical: 3,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  stateCard: {
    paddingVertical: 28,
    paddingHorizontal: 18,
    alignItems: 'center',
    justifyContent: 'center',
    gap: 10,
  },
  emptyCircle: {
    width: 44,
    height: 44,
    borderRadius: 22,
    alignItems: 'center',
    justifyContent: 'center',
  },
  historyTopRow: {
    flexDirection: 'row',
    alignItems: 'center',
    flexWrap: 'wrap',
    gap: 6,
  },

  // Bottom Action Bar
  footWrap: {
    paddingHorizontal: 14,
    paddingTop: 5,
    paddingBottom: 8,
  },
  footCol: { paddingHorizontal: 8, paddingVertical: 7, gap: 6 },
  footPublishedHint: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 4,
    paddingHorizontal: 4,
  },
  foot: { flexDirection: 'row', gap: 6 },
  rejectActionBtn: {
    flex: 0.85,
    height: 35,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
    alignItems: 'center',
    justifyContent: 'center',
    paddingHorizontal: 10,
  },
  rejectActionLabel: {
    fontSize: 12.5,
    fontWeight: '600',
    letterSpacing: 0.1,
  },
  draftLinkPill: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    alignSelf: 'center',
    gap: 5,
    paddingHorizontal: 12,
    minHeight: 29,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  toastWrap: {
    position: 'absolute',
    left: 20,
    right: 20,
    alignItems: 'center',
  },
  toastPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 13,
    paddingVertical: 7,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
    shadowRadius: 12,
    shadowOffset: { width: 0, height: 4 },
    shadowOpacity: 0.24,
    elevation: 4,
  },

  // BottomSheet Inputs
  sheetInput: {
    borderWidth: StyleSheet.hairlineWidth,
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
    borderWidth: StyleSheet.hairlineWidth,
  },
  linkedTopRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    flexWrap: 'wrap',
  },
  linkedSerialChip: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 8,
    paddingVertical: 3.5,
    borderRadius: RADIUS.sm,
    borderWidth: StyleSheet.hairlineWidth,
  },
  linkedTitleText: {
    fontSize: 13.5,
    fontWeight: '700',
    lineHeight: 19,
  },
  briefEmptyRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 10,
  },
  histBriefBox: {
    padding: 11,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
  },
  linkTaskOption: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingHorizontal: 10,
    paddingVertical: 9,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
  },
});
