import React, { useEffect, useMemo, useRef, useState } from 'react';
import {
  ActivityIndicator,
  Alert,
  Image,
  Pressable,
  ScrollView,
  Share,
  StyleSheet,
  Text,
  TextInput,
  View,
} from 'react-native';
import AsyncStorage from '@react-native-async-storage/async-storage';
import * as Haptics from 'expo-haptics';
import { Ionicons } from '@expo/vector-icons';
import { BottomSheet } from './BottomSheet';
import { GlassButton } from './LiquidGlass';
import { MarkdownView } from './MarkdownView';
import { pickCompressedScreenshot, type PickedImageAttachment } from '../utils/media';
import { RADIUS, type ThemePalette } from '../theme';
import type {
  DingTalkDirectory,
  DingTalkGroupOption,
  DingTalkMention,
  DingTalkPersonOption,
  DingTalkReplyContext,
  DingTalkReplyRequest,
  DingTalkReplyResult,
  DingTalkVoiceProfile,
  MobileTaskDetail,
  PolishReplyRequest,
  PolishReplyResult,
} from '../types';

const KEY_DT_REPLY_STYLE = 'starhelm_dt_reply_style_v1';

const POLISH_STYLES = [
  { id: 'my_voice', label: '我的口吻' },
  { id: 'professional', label: '专业简洁' },
  { id: 'sync_progress', label: '同步进度' },
  { id: 'tech_report', label: '技术汇报' },
  { id: 'schedule', label: '排期确认' },
  { id: 'one_liner', label: '一句话' },
  { id: 'custom', label: '自定义' },
] as const;

function formatDraftForDingTalk(raw: string): string {
  const rawStr = String(raw || '');
  if (/(?:当前会话已交由星舵纳管|已交由星舵纳管|已挂载当前\s*Orca|支持在星舵桌面端\/手机端直接查看)/.test(rawStr)) {
    return '';
  }
  const cleanBase = (s: string) =>
    String(s || '')
      .replace(/\r\n/g, '\n')
      .replace(/\n*How's the CLI experience so far\?[\s\S]*$/i, '')
      .replace(/```mermaid[\s\S]*?```/gi, '')
      .replace(/【任务回写约束[^】]*】[^\n]*/g, '')
      .replace(/^[^\n]*按硬禁写约束[^\n]*$/gm, '')
      .replace(/^#{0,6}\s*建议评论草稿[^\n]*$/gm, '')
      .replace(/\[([^\]]+)\]\((?:<file:\/\/\/[^>\n]+>|file:\/\/\/[^)\s]+)\)/gi, '$1')
      .replace(/[（(]\s*(?:同步副本|已同步至|笔记镜像|笔记同步副本)[：:\s][^）)\n]{1,120}[）)]/g, '')
      .replace(/[（(]\s*(?:与正式文档\s*)?(?:SHA-256|双端\s*SHA-256|无乱码|UTF-8\s*无乱码)[^）)\n]{0,80}[）)]/g, '')
      .replace(/^\s*(?:[-*•]\s+)?(?:\*\*)?(?:笔记镜像|笔记同步副本|镜像副本|本地镜像|同步副本|正式文档|主文档|汇报\s*PPT|演讲稿|文档路径|本地文件|文件同步)(?:\*\*)?[：:].*(?:\.(?:md|html|docx?|xlsx?|pdf|txt)\b|完全一致|校验一致).*$/gm, '')
      .replace(/^\s*(?:[-*•]\s+)?(?:\*\*)?(?:笔记镜像|笔记同步副本|镜像副本|本地镜像|同步副本)(?:\*\*)?[：:].*$/gm, '')
      .replace(/^\s{4,}[•*-]\s+(?:正式文档|主文档|笔记镜像|镜像副本|汇报\s*PPT|演讲稿)[：:].*$/gm, '')
      .replace(/<br\s*\/?>/gi, ' ')
      .replace(/^[─━═┄┅┈┉╌╍╭╮╰╯├┤┬┴┼]{4,}\s*$/gm, '')
      .replace(/^[>❯›]\s*$/gm, '')
      .replace(/^.*[].*$/gm, '')
      .replace(/^\?\s*for shortcuts.*$/gim, '')
      .replace(/^press esc again.*$/gim, '')
      .replace(/\n{3,}/g, '\n\n')
      .trim();

  const src = cleanBase(raw);
  if (!src) return '';
  const lines = src.split('\n');
  const headerKw = /(?:可直接(?:复制)?(?:发群|发钉钉|发给|发送|回复)|建议(?:钉钉)?回复|钉钉回复(?:草稿|正文)?|群内回复|群里回复|私聊回复|单聊回复|沟通草稿|复测通知|群通知|直接发给)/;
  const inlineRe = /^(?:[-*•]\s+)?(?:\*\*)?(?:可直接(?:复制)?(?:发群里?|发钉钉|发给[^\n：:]{1,24}|发送|回复)|建议(?:钉钉)?回复|钉钉回复(?:草稿|正文)?|群内回复|私聊回复|单聊回复|沟通草稿)(?:\*\*)?[：:]\s*(\S.*)$/;
  const isQuote = (ln: string) => {
    const tr = ln.trim();
    if (tr === '>' || tr === '│') return { ok: true, inner: '' };
    if (tr.startsWith('>')) return { ok: true, inner: tr.slice(1).replace(/^ /, '') };
    if (tr.startsWith('│') && !tr.slice(1).includes('│')) return { ok: true, inner: tr.slice(1).replace(/^[ \t]+/, '') };
    return { ok: false, inner: '' };
  };
  const nonReplyHeadRe = /(?:收到.*回复|拍板标准|下一步|后续(?:安排|建议|计划)|风险|回滚|验证结果|变更说明|改动清单|排查过程)/;
  const isSectionStop = (tr: string) =>
    /^#{1,6}\s+/.test(tr) ||
    /^[-*_─━═]{3,}$/.test(tr) ||
    (/^\*\*[^*\n]{2,64}\*\*[：:]?$/.test(tr) && (nonReplyHeadRe.test(tr) || !/[：:]$/.test(tr.replace(/\*+$/g, '').trim())));

  let best = '';
  let inFence = false;
  for (let i = 0; i < lines.length; i++) {
    const tr = lines[i].trim();
    if (/^\s*```/.test(tr)) { inFence = !inFence; continue; }
    if (inFence || !tr) continue;
    const mIn = tr.match(inlineRe);
    if (mIn) {
      const buf = [mIn[1].trim()];
      let endIdx = i;
      for (let j = i + 1; j < lines.length; j++) {
        const tj = lines[j].trim();
        if (!tj || isSectionStop(tj)) break;
        buf.push(lines[j].trimEnd());
        endIdx = j;
      }
      const cand = cleanBase(buf.join('\n'));
      if (cand.length >= 8) { best = cand; i = endIdx; }
      continue;
    }
    const isPlainHdr = tr.length <= 48 && !/^[>│\-•*]/.test(tr) && !/^\d+[.、)）]\s*/.test(tr) && !/[，。？！；;]/.test(tr);
    const isHdr =
      (/^#{1,6}\s+/.test(tr) || /^\*\*[^*\n]{2,64}\*\*[：:]?$/.test(tr) || isPlainHdr) &&
      headerKw.test(tr);
    if (!isHdr) continue;
    let j = i + 1;
    while (j < lines.length && !lines[j].trim()) j++;
    if (j >= lines.length) continue;
    let extracted = '';
    let endIdx = j;
    if (isQuote(lines[j]).ok) {
      const qBuf: string[] = [];
      for (let k = j; k < lines.length; k++) {
        const q = isQuote(lines[k]);
        if (q.ok) { qBuf.push(q.inner); endIdx = k; continue; }
        if (!lines[k].trim() && k + 1 < lines.length && isQuote(lines[k + 1]).ok) { qBuf.push(''); endIdx = k; continue; }
        break;
      }
      extracted = cleanBase(qBuf.join('\n'));
    } else if (/^\s*```/.test(lines[j].trim())) {
      const cBuf: string[] = [];
      for (let k = j + 1; k < lines.length; k++) {
        endIdx = k;
        if (/^\s*```/.test(lines[k].trim())) break;
        cBuf.push(lines[k].trimEnd());
      }
      extracted = cleanBase(cBuf.join('\n'));
    } else {
      const pBuf: string[] = [];
      for (let k = j; k < lines.length; k++) {
        const tk = lines[k].trim();
        if (k > j && isSectionStop(tk)) break;
        pBuf.push(lines[k].trimEnd());
        endIdx = k;
      }
      extracted = cleanBase(pBuf.join('\n'));
    }
    if (extracted.length >= 8) { best = extracted; i = endIdx; }
  }
  return best || src;
}

function matchExactTargetId(
  mode: 'group' | 'dm',
  rawName: string,
  dir: DingTalkDirectory,
  members: DingTalkPersonOption[],
  extraGroups: DingTalkGroupOption[] = [],
): string {
  const q = rawName.trim().toLowerCase();
  if (!q) return '';
  if (mode === 'group') {
    const g = [...dir.groups, ...extraGroups].find(x => x.name.trim().toLowerCase() === q);
    return g?.id || '';
  }
  const pool = [...members, ...dir.people];
  const p = pool.find(
    x =>
      x.openDingTalkId &&
      [x.name, x.nick, x.displayName].some(v => String(v || '').trim().toLowerCase() === q),
  );
  return p?.openDingTalkId || '';
}

interface DingTalkReplySheetProps {
  visible: boolean;
  theme: ThemePalette;
  task: MobileTaskDetail;
  online: boolean;
  dwsReady?: boolean;
  onClose: () => void;
  onLoadContext: (taskId: string) => Promise<DingTalkReplyContext | null>;
  onLoadDirectory: (refresh: boolean) => Promise<DingTalkDirectory | null>;
  onSearchGroups: (query: string) => Promise<DingTalkGroupOption[]>;
  onLoadGroupMembers: (groupId: string, groupName: string) => Promise<DingTalkPersonOption[]>;
  onPolish: (req: PolishReplyRequest) => Promise<PolishReplyResult>;
  onLoadVoiceProfile?: () => Promise<DingTalkVoiceProfile | null>;
  onLearnVoice?: () => Promise<DingTalkVoiceProfile>;
  onSend: (req: DingTalkReplyRequest) => Promise<DingTalkReplyResult>;
  onSentSuccess?: (res: DingTalkReplyResult) => void;
}

export function DingTalkReplySheet({
  visible,
  theme,
  task,
  online,
  dwsReady = false,
  onClose,
  onLoadContext,
  onLoadDirectory,
  onSearchGroups,
  onLoadGroupMembers,
  onPolish,
  onLoadVoiceProfile,
  onLearnVoice,
  onSend,
  onSentSuccess,
}: DingTalkReplySheetProps) {
  const [targetMode, setTargetMode] = useState<'group' | 'dm'>('group');
  const [targetName, setTargetName] = useState('');
  const [targetId, setTargetId] = useState('');
  const [replyText, setReplyText] = useState('');
  const [originalText, setOriginalText] = useState('');
  const [polishedText, setPolishedText] = useState('');
  const [polishBadge, setPolishBadge] = useState('');
  const [activeVer, setActiveVer] = useState<'orig' | 'polished'>('orig');
  const [style, setStyle] = useState<string>('professional');
  const [customPrompt, setCustomPrompt] = useState('');
  const [quote, setQuote] = useState(true);
  const [aiTag, setAiTag] = useState(false);
  const [atAll, setAtAll] = useState(false);
  const [mentions, setMentions] = useState<DingTalkMention[]>([]);

  const [ctx, setCtx] = useState<DingTalkReplyContext | null>(null);
  const [directory, setDirectory] = useState<DingTalkDirectory>({ groups: [], people: [] });
  const [searchedGroups, setSearchedGroups] = useState<DingTalkGroupOption[]>([]);
  const [groupMembers, setGroupMembers] = useState<DingTalkPersonOption[]>([]);
  const [targetPickerOpen, setTargetPickerOpen] = useState(false);
  const [mentionPickerOpen, setMentionPickerOpen] = useState(false);
  const [mentionSearch, setMentionSearch] = useState('');

  const [loadingCtx, setLoadingCtx] = useState(false);
  const [polishing, setPolishing] = useState(false);
  const [sending, setSending] = useState(false);
  const [fallbackResult, setFallbackResult] = useState<DingTalkReplyResult | null>(null);
  const [voiceProfile, setVoiceProfile] = useState<DingTalkVoiceProfile | null>(null);
  const [learningVoice, setLearningVoice] = useState(false);
  const [bodyMode, setBodyMode] = useState<'preview' | 'edit'>('edit');
  const [attachments, setAttachments] = useState<PickedImageAttachment[]>([]);
  const [pickingAtt, setPickingAtt] = useState(false);

  const userTouchedTargetRef = useRef(false);
  const userTouchedMentionsRef = useRef(false);
  const userEditedTextRef = useRef(false);
  const openSeqRef = useRef(0);
  const memberSeqRef = useRef(0);
  const loadedOnlineSeqRef = useRef(-1);
  const mountedRef = useRef(true);
  const visibleRef = useRef(visible);
  visibleRef.current = visible;

  useEffect(() => {
    mountedRef.current = true;
    AsyncStorage.getItem(KEY_DT_REPLY_STYLE)
      .then(saved => {
        if (mountedRef.current && saved && POLISH_STYLES.some(s => s.id === saved)) {
          setStyle(saved);
        }
      })
      .catch(() => {});
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const loadRemoteContext = (seq: number, initMode: 'group' | 'dm', initTarget: string) => {
    loadedOnlineSeqRef.current = seq;
    setLoadingCtx(true);
    Promise.all([
      onLoadContext(task.id).catch(() => null),
      onLoadDirectory(false).catch(() => null),
      onLoadVoiceProfile ? onLoadVoiceProfile().catch(() => null) : Promise.resolve(null),
    ])
      .then(([resolvedCtx, dir, vp]) => {
        if (!mountedRef.current || openSeqRef.current !== seq) return;
        if (vp) setVoiceProfile(vp);
        const safeDir: DingTalkDirectory = dir
          ? {
              groups: Array.isArray(dir.groups) ? dir.groups : [],
              people: Array.isArray(dir.people) ? dir.people : [],
            }
          : directory;
        if (dir) {
          setDirectory(safeDir);
        }
        if (resolvedCtx) {
          setCtx(resolvedCtx);
          const hasResolvedTarget = Boolean(
            resolvedCtx.sourceMode === 'group' ||
              resolvedCtx.sourceMode === 'dm' ||
              resolvedCtx.targetName ||
              resolvedCtx.targetId,
          );
          const nextMode: 'group' | 'dm' =
            (resolvedCtx.targetMode || resolvedCtx.sourceMode) === 'dm' ? 'dm' : 'group';
          if (!userTouchedTargetRef.current && hasResolvedTarget) {
            const resolvedName = resolvedCtx.targetName || (nextMode === initMode ? initTarget : '');
            const resolvedId =
              resolvedCtx.targetId ||
              matchExactTargetId(nextMode, resolvedName, safeDir, resolvedCtx.groupMembers || [], searchedGroups);
            setTargetMode(nextMode);
            setTargetName(resolvedName);
            setTargetId(resolvedId);
            setQuote(Boolean(resolvedCtx.canQuote || resolvedCtx.refMsgId));
          } else if (!userTouchedTargetRef.current && dir) {
            const backfilled = matchExactTargetId(initMode, initTarget, safeDir, resolvedCtx.groupMembers || [], searchedGroups);
            if (backfilled) setTargetId(backfilled);
          }
          if (!userTouchedTargetRef.current && Array.isArray(resolvedCtx.groupMembers) && resolvedCtx.groupMembers.length > 0) {
            setGroupMembers(resolvedCtx.groupMembers);
          }
          if (!userTouchedTargetRef.current && !userTouchedMentionsRef.current && nextMode === 'group') {
            const list =
              Array.isArray(resolvedCtx.defaultMentions) && resolvedCtx.defaultMentions.length > 0
                ? resolvedCtx.defaultMentions.filter(m => m?.openDingTalkId)
                : resolvedCtx.defaultMention?.openDingTalkId
                  ? [resolvedCtx.defaultMention]
                  : [];
            if (list.length > 0) {
              setMentions(list.map(m => ({ ...m })));
            }
          }
          // Prefer backend's freshest latest-turn / reply-block draft over raw summary
          if (!userEditedTextRef.current && resolvedCtx.suggestedDraft?.trim()) {
            const fresh = resolvedCtx.suggestedDraft.trim();
            setReplyText(fresh);
            setOriginalText(fresh);
            setPolishedText('');
            setPolishBadge('');
            setActiveVer('orig');
            setBodyMode('preview');
            if (resolvedCtx.suggestAutoPolish && online) {
              void handlePolish({ auto: true, seedDraft: fresh, seedTarget: resolvedCtx.targetName || initTarget });
            }
          }
        } else if (!userTouchedTargetRef.current && dir && initTarget) {
          const backfilled = matchExactTargetId(initMode, initTarget, safeDir, [], searchedGroups);
          if (backfilled) setTargetId(backfilled);
        }
      })
      .finally(() => {
        if (mountedRef.current && openSeqRef.current === seq) setLoadingCtx(false);
      });
  };

  useEffect(() => {
    const seq = ++openSeqRef.current;
    memberSeqRef.current++;
    setLoadingCtx(false);
    setPolishing(false);
    setSending(false);
    if (!visible) return;
    userTouchedTargetRef.current = false;
    userTouchedMentionsRef.current = false;
    userEditedTextRef.current = false;
    setFallbackResult(null);
    setTargetPickerOpen(false);
    setMentionPickerOpen(false);
    setMentionSearch('');
    setCustomPrompt('');
    setAiTag(false);

    const isDtSource = Boolean(task.source === 'dingtalk_dida' || task.dingTalkAnchor);
    const looksDm = Boolean(
      task.dingTalkConvType === 'dm' ||
        (isDtSource &&
          (!task.sourceChannel ||
            task.sourceChannel === '单聊' ||
            (task.sourceRequester && task.sourceChannel === task.sourceRequester))),
    );
    const initMode: 'group' | 'dm' = isDtSource && looksDm ? 'dm' : 'group';
    const initTarget = isDtSource
      ? initMode === 'dm'
        ? task.sourceRequester || task.sourceChannel || ''
        : task.sourceChannel || ''
      : '';
    const initDraft = formatDraftForDingTalk(task.summary || task.wb || '');

    setTargetMode(initMode);
    setTargetName(initTarget);
    setTargetId('');
    setReplyText(initDraft);
    setOriginalText(initDraft);
    setPolishedText('');
    setPolishBadge('');
    setActiveVer('orig');
    setBodyMode(initDraft.trim() ? 'preview' : 'edit');
    setAttachments([]);
    setQuote(true);
    setAtAll(false);
    setMentions([]);
    setCtx(null);
    setGroupMembers([]);

    if (!online) return;
    loadRemoteContext(seq, initMode, initTarget);
  }, [visible, task.id]);

  // If the sheet opened while offline and connectivity returns, load context/directory without wiping user edits.
  useEffect(() => {
    if (!visible || !online) return;
    const seq = openSeqRef.current;
    if (loadedOnlineSeqRef.current === seq) return;
    loadRemoteContext(seq, targetMode, targetName);
  }, [visible, online]);

  // Poll desktop voice profile while detached background learning is active so the sheet never stays stuck on "学习中…"
  useEffect(() => {
    if (!visible || !online || learningVoice || !voiceProfile?.learning || !onLoadVoiceProfile) return;
    let cancelled = false;
    let ticks = 0;
    const timer = setInterval(() => {
      ticks++;
      if (cancelled || ticks > 32) {
        clearInterval(timer);
        return;
      }
      onLoadVoiceProfile()
        .then(vp => {
          if (cancelled || !mountedRef.current || !vp) return;
          setVoiceProfile(vp);
          if (!vp.learning) clearInterval(timer);
        })
        .catch(() => {});
    }, 3000);
    return () => {
      cancelled = true;
      clearInterval(timer);
    };
  }, [visible, online, learningVoice, voiceProfile?.learning, onLoadVoiceProfile]);

  // Debounced remote group search when typing a group query
  useEffect(() => {
    if (!visible || !online || targetMode !== 'group' || !targetPickerOpen) return;
    const q = targetName.trim();
    if (!q) {
      setSearchedGroups([]);
      return;
    }
    let cancelled = false;
    const timer = setTimeout(() => {
      void onSearchGroups(q)
        .then(res => {
          if (!cancelled) setSearchedGroups(Array.isArray(res) ? res : []);
        })
        .catch(() => {});
    }, 260);
    return () => {
      cancelled = true;
      clearTimeout(timer);
    };
  }, [visible, online, targetMode, targetName, targetPickerOpen, onSearchGroups]);

  const canQuoteNow = useMemo(() => {
    if (!ctx?.refMsgId || (ctx.sourceMode !== 'group' && ctx.sourceMode !== 'dm')) return false;
    if (ctx.sourceMode !== targetMode) return false;
    const trimmed = targetName.trim();
    if (!trimmed && !targetId) return false;
    if (targetMode === 'group') {
      if (targetId && ctx.refConvId) return targetId === ctx.refConvId;
      const ctxIsOrigGrp = ctx.targetMode === 'group' && Boolean(ctx.canQuote || (ctx.targetId && ctx.refConvId && ctx.targetId === ctx.refConvId));
      const origGrp = (ctxIsOrigGrp ? ctx.targetName : '') || task.sourceChannel || '';
      if (trimmed && origGrp) return trimmed === origGrp.trim();
      return Boolean(targetId && targetId === ctx.refConvId);
    }
    if (targetId && ctx.refSenderId) return targetId === ctx.refSenderId;
    const ctxIsOrigDm = ctx.targetMode === 'dm' && Boolean(ctx.canQuote || (ctx.targetId && ctx.refSenderId && ctx.targetId === ctx.refSenderId));
    const origDm = ctx.refSenderName || (ctxIsOrigDm ? ctx.targetName : '') || task.sourceRequester || '';
    if (trimmed && origDm) return trimmed === origDm.trim();
    return Boolean(targetId && targetId === ctx.refSenderId);
  }, [ctx, targetMode, targetId, targetName, task.sourceChannel, task.sourceRequester]);

  const filteredGroups = useMemo(() => {
    const q = targetName.trim().toLowerCase();
    const seen = new Set<string>();
    const out: DingTalkGroupOption[] = [];
    for (const g of [...directory.groups, ...searchedGroups]) {
      const key = g.id || g.name;
      if (!key || seen.has(key)) continue;
      if (!q || g.name.toLowerCase().includes(q)) {
        seen.add(key);
        out.push(g);
      }
    }
    return out.slice(0, 20);
  }, [directory.groups, searchedGroups, targetName]);

  const filteredPeople = useMemo(() => {
    const q = targetName.trim().toLowerCase();
    return directory.people
      .filter(p => {
        if (!q) return true;
        return (
          p.name.toLowerCase().includes(q) ||
          (p.displayName || '').toLowerCase().includes(q) ||
          (p.nick || '').toLowerCase().includes(q)
        );
      })
      .slice(0, 24);
  }, [directory.people, targetName]);

  const mentionCandidates = useMemo(() => {
    const pool = groupMembers.length > 0 ? groupMembers : directory.people;
    const q = mentionSearch.trim().toLowerCase();
    return pool
      .filter(p => {
        if (!p.openDingTalkId) return false;
        if (!q) return true;
        return (
          p.name.toLowerCase().includes(q) ||
          (p.displayName || '').toLowerCase().includes(q) ||
          (p.nick || '').toLowerCase().includes(q)
        );
      })
      .slice(0, 24);
  }, [groupMembers, directory.people, mentionSearch]);

  const handlePickGroup = (g: DingTalkGroupOption) => {
    userTouchedTargetRef.current = true;
    const changed = Boolean(g.id && g.id !== targetId) || g.name !== targetName;
    setTargetName(g.name);
    setTargetId(g.id);
    setTargetPickerOpen(false);
    const seq = openSeqRef.current;
    const mSeq = ++memberSeqRef.current;
    if (changed) {
      setMentions([]);
      setAtAll(false);
      setGroupMembers([]);
    }
    if (online && g.id) {
      void onLoadGroupMembers(g.id, g.name)
        .then(list => {
          if (!mountedRef.current || openSeqRef.current !== seq || memberSeqRef.current !== mSeq) return;
          if (Array.isArray(list)) setGroupMembers(list);
        })
        .catch(() => {});
    }
  };

  const handlePickPerson = (p: DingTalkPersonOption) => {
    userTouchedTargetRef.current = true;
    setTargetName(p.name || p.displayName || '');
    setTargetId(p.openDingTalkId || '');
    setTargetPickerOpen(false);
  };

  const toggleMention = (p: DingTalkPersonOption) => {
    userTouchedMentionsRef.current = true;
    setAtAll(false);
    setMentions(prev => {
      const exists = prev.some(x => x.openDingTalkId === p.openDingTalkId);
      if (exists) return prev.filter(x => x.openDingTalkId !== p.openDingTalkId);
      return [...prev, { openDingTalkId: p.openDingTalkId, name: p.name || p.displayName || p.openDingTalkId }];
    });
  };

  const handleSelectStyle = (nextStyle: string) => {
    setStyle(nextStyle);
    AsyncStorage.setItem(KEY_DT_REPLY_STYLE, nextStyle).catch(() => {});
  };

  const handleLearnVoice = async () => {
    if (!online || learningVoice || Boolean(voiceProfile?.learning) || !onLearnVoice) return;
    setLearningVoice(true);
    try {
      const prof = await onLearnVoice();
      if (!mountedRef.current) return;
      if (prof) setVoiceProfile(prof);
      if (visibleRef.current) {
        Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
      }
    } catch (e) {
      if (mountedRef.current && visibleRef.current) {
        Alert.alert('学习失败', e instanceof Error ? e.message : String(e));
      }
      if (mountedRef.current && onLoadVoiceProfile) {
        onLoadVoiceProfile()
          .then(vp => {
            if (mountedRef.current && vp) setVoiceProfile(vp);
          })
          .catch(() => {});
      }
    } finally {
      if (mountedRef.current) setLearningVoice(false);
    }
  };

  const handlePolish = async (opts?: { auto?: boolean; seedDraft?: string; seedTarget?: string }) => {
    if (!online || polishing) return;
    const isAuto = Boolean(opts?.auto);
    const seq = openSeqRef.current;
    const reqStyle = style;
    const curVal = (opts?.seedDraft ?? replyText).trim();
    const sourceDraft =
      !isAuto && polishedText && curVal === polishedText.trim() && originalText ? originalText : curVal;
    if (!originalText && curVal) {
      setOriginalText(curVal);
    }
    if (!isAuto) {
      userEditedTextRef.current = true;
    }
    setPolishing(true);
    try {
      const res = await onPolish({
        taskId: task.id,
        draft: sourceDraft,
        style: reqStyle,
        customPrompt: reqStyle === 'custom' ? customPrompt.trim() : '',
        target: (opts?.seedTarget ?? targetName).trim(),
      });
      if (!mountedRef.current || openSeqRef.current !== seq) return;
      if (isAuto && userEditedTextRef.current) return;
      if (reqStyle === 'my_voice' && onLoadVoiceProfile) {
        onLoadVoiceProfile()
          .then(vp => {
            if (mountedRef.current && vp) setVoiceProfile(vp);
          })
          .catch(() => {});
      }
      if (res?.fallback) {
        if (!isAuto && !curVal && res.reply) {
          setReplyText(res.reply);
        }
        if (!isAuto) {
          Alert.alert('润色提示', res.errorDetail || 'AI 润色暂不可用，已保留当前正文');
        }
        return;
      }
      if (res?.reply) {
        if (!originalText) setOriginalText(sourceDraft);
        if (!isAuto) userEditedTextRef.current = true;
        setPolishedText(res.reply);
        setReplyText(res.reply);
        setActiveVer('polished');
        setPolishBadge(res.engine ? `${isAuto ? '自动提炼 · ' : ''}${res.engine}${res.styleLabel ? ` · ${res.styleLabel}` : ''}` : (isAuto ? '自动提炼' : '已润色'));
        if (!isAuto) {
          Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
        }
      }
    } catch (e) {
      if (!mountedRef.current || openSeqRef.current !== seq) return;
      if (!isAuto) {
        Alert.alert('润色失败', e instanceof Error ? e.message : String(e));
      }
    } finally {
      if (mountedRef.current && openSeqRef.current === seq) setPolishing(false);
    }
  };

  const handlePickImage = async () => {
    if (pickingAtt || sending) return;
    if (attachments.length >= 5) {
      Alert.alert('已达上限', '移动端单次最多附发 5 张图片');
      return;
    }
    setPickingAtt(true);
    try {
      const picked = await pickCompressedScreenshot();
      if (!mountedRef.current || !picked) return;
      setAttachments(prev => [...prev, picked]);
      Haptics.selectionAsync().catch(() => {});
    } catch (e) {
      if (mountedRef.current) {
        Alert.alert('添加图片失败', e instanceof Error ? e.message : String(e));
      }
    } finally {
      if (mountedRef.current) setPickingAtt(false);
    }
  };

  const handleSend = async () => {
    const content = replyText.trim();
    const target = targetName.trim();
    if (!content && attachments.length === 0) {
      Alert.alert('内容为空', '请先输入回复正文，或添加图片');
      return;
    }
    const quoteOn = Boolean(canQuoteNow && quote);
    if (!target && !targetId && !quoteOn) {
      Alert.alert('缺少目标', targetMode === 'dm' ? '请选择或输入单聊对象' : '请选择或输入目标群聊');
      return;
    }
    const seq = openSeqRef.current;
    setSending(true);
    setFallbackResult(null);
    try {
      const res = await onSend({
        taskId: task.id,
        targetMode,
        target,
        targetId,
        content,
        attachments: attachments.map(a => ({
          name: a.name,
          mimeType: a.mimeType,
          isImage: true,
          dataBase64: a.dataBase64,
        })),
        aiTag,
        quote: quoteOn,
        refMsgId: quoteOn ? ctx?.refMsgId || '' : '',
        refConvId: quoteOn ? ctx?.refConvId || '' : '',
        refSenderId: quoteOn ? ctx?.refSenderId || '' : '',
        mentions: targetMode === 'group' ? mentions : [],
        atAll: targetMode === 'group' && atAll,
      });
      if (!mountedRef.current || openSeqRef.current !== seq) return;
      if (res?.sent) {
        Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
        setAttachments([]);
        onSentSuccess?.(res);
        onClose();
        const okMsg = res.message || '已发送到钉钉';
        setTimeout(() => {
          if (mountedRef.current) Alert.alert('发送成功', okMsg);
        }, 120);
      } else {
        setFallbackResult(res);
      }
    } catch (e) {
      if (!mountedRef.current || openSeqRef.current !== seq) return;
      Alert.alert('发送失败', e instanceof Error ? e.message : String(e));
    } finally {
      if (mountedRef.current && openSeqRef.current === seq) setSending(false);
    }
  };

  return (
    <BottomSheet visible={visible} title="钉钉回复" theme={theme} onClose={onClose}>
      <ScrollView
        keyboardShouldPersistTaps="handled"
        showsVerticalScrollIndicator={false}
        contentContainerStyle={styles.body}
      >
        {/* Mode switcher + target input */}
        <View style={styles.modeRow}>
          {(['group', 'dm'] as const).map(m => {
            const active = targetMode === m;
            return (
              <Pressable
                key={m}
                onPress={() => {
                  if (m === targetMode) {
                    setTargetPickerOpen(true);
                    return;
                  }
                  userTouchedTargetRef.current = true;
                  memberSeqRef.current++;
                  setTargetMode(m);
                  if (m === 'dm') {
                    setMentions([]);
                    setAtAll(false);
                    setGroupMembers([]);
                    let dmName = '';
                    let dmId = '';
                    if (ctx?.targetMode === 'dm' && (ctx.targetName || ctx.targetId)) {
                      dmName = ctx.targetName || '';
                      dmId = ctx.targetId || matchExactTargetId('dm', dmName, directory, groupMembers);
                    } else if (ctx?.sourceMode === 'dm') {
                      dmName = ctx.refSenderName || task.sourceRequester || '';
                      dmId = ctx.refSenderId || matchExactTargetId('dm', dmName, directory, groupMembers);
                    } else {
                      const firstMention = (ctx?.defaultMentions && ctx.defaultMentions[0]) || ctx?.defaultMention || null;
                      dmName = firstMention?.name || ctx?.refSenderName || task.sourceRequester || '';
                      dmId = firstMention?.openDingTalkId || ctx?.refSenderId || matchExactTargetId('dm', dmName, directory, groupMembers);
                    }
                    setTargetName(dmName);
                    setTargetId(dmId);
                  } else {
                    let grpName = '';
                    let grpId = '';
                    if (ctx?.targetMode === 'group' && (ctx.targetName || ctx.targetId)) {
                      grpName = ctx.targetName || '';
                      grpId = ctx.targetId || matchExactTargetId('group', grpName, directory, [], searchedGroups);
                    } else if (ctx?.sourceMode === 'group') {
                      const grpById = ctx.refConvId
                        ? [...directory.groups, ...searchedGroups].find(g => g.id === ctx.refConvId)
                        : undefined;
                      grpName = grpById?.name || task.sourceChannel || '';
                      grpId = ctx.refConvId || matchExactTargetId('group', grpName, directory, [], searchedGroups);
                    }
                    setTargetName(grpName);
                    setTargetId(grpId);
                    if (!grpId) {
                      setMentions([]);
                      setAtAll(false);
                      setGroupMembers([]);
                    } else if (ctx?.groupMembers?.length) {
                      setGroupMembers(ctx.groupMembers);
                    }
                  }
                  setTargetPickerOpen(true);
                }}
                style={[
                  styles.modePill,
                  {
                    backgroundColor: active ? theme.accentSoft : theme.sub,
                    borderColor: active ? theme.accentBorder : theme.border,
                  },
                ]}
              >
                <Ionicons
                  name={m === 'group' ? 'people-outline' : 'person-outline'}
                  size={14}
                  color={active ? theme.accent : theme.text2}
                />
                <Text style={{ color: active ? theme.accent : theme.text2, fontSize: 13, fontWeight: '700' }}>
                  {m === 'group' ? '群聊' : '单聊'}
                </Text>
              </Pressable>
            );
          })}
          {loadingCtx ? <ActivityIndicator size="small" color={theme.accent} style={{ marginLeft: 4 }} /> : null}
        </View>

        <View style={styles.targetRow}>
          <TextInput
            style={[
              styles.input,
              { flex: 1, backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 },
            ]}
            value={targetName}
            onFocus={() => setTargetPickerOpen(true)}
            onChangeText={v => {
              userTouchedTargetRef.current = true;
              const nextId = matchExactTargetId(targetMode, v, directory, groupMembers, searchedGroups);
              if (targetMode === 'group' && nextId !== targetId) {
                memberSeqRef.current++;
                setMentions([]);
                setAtAll(false);
                setGroupMembers([]);
                if (online && nextId) {
                  const seq = openSeqRef.current;
                  const mSeq = memberSeqRef.current;
                  void onLoadGroupMembers(nextId, v.trim())
                    .then(list => {
                      if (!mountedRef.current || openSeqRef.current !== seq || memberSeqRef.current !== mSeq) return;
                      if (Array.isArray(list)) setGroupMembers(list);
                    })
                    .catch(() => {});
                }
              }
              setTargetName(v);
              setTargetId(nextId);
              setTargetPickerOpen(true);
            }}
            placeholder={targetMode === 'group' ? '搜索或选择目标群聊' : '搜索或选择同事姓名'}
            placeholderTextColor={theme.text3}
          />
          <Pressable
            onPress={() => setTargetPickerOpen(v => !v)}
            style={[styles.iconBtn, { backgroundColor: theme.sub, borderColor: theme.border }]}
          >
            <Ionicons
              name={targetPickerOpen ? 'chevron-up' : 'chevron-down'}
              size={17}
              color={theme.text2}
            />
          </Pressable>
        </View>

        {!targetName.trim() && Array.isArray(ctx?.suggestedTargets) && ctx.suggestedTargets.length > 0 ? (
          <View style={styles.sugRow}>
            <Text style={{ color: theme.text3, fontSize: 11.5 }}>推荐：</Text>
            {ctx.suggestedTargets.map((sug, idx) => (
              <Pressable
                key={`${sug.mode}_${sug.id || sug.name}_${idx}`}
                onPress={() => {
                  const sMode: 'group' | 'dm' = sug.mode === 'dm' ? 'dm' : 'group';
                  userTouchedTargetRef.current = true;
                  memberSeqRef.current++;
                  setTargetMode(sMode);
                  setTargetName(sug.name);
                  const resolvedId =
                    sug.id || matchExactTargetId(sMode, sug.name, directory, groupMembers, searchedGroups);
                  setTargetId(resolvedId);
                  setTargetPickerOpen(false);
                  setMentions([]);
                  setAtAll(false);
                  setGroupMembers([]);
                  if (sMode === 'group' && online && resolvedId) {
                    const seq = openSeqRef.current;
                    const mSeq = memberSeqRef.current;
                    void onLoadGroupMembers(resolvedId, sug.name)
                      .then(list => {
                        if (!mountedRef.current || openSeqRef.current !== seq || memberSeqRef.current !== mSeq) return;
                        if (Array.isArray(list)) setGroupMembers(list);
                      })
                      .catch(() => {});
                  }
                  Haptics.selectionAsync().catch(() => {});
                }}
                style={[styles.sugChip, { backgroundColor: theme.sub, borderColor: theme.border }]}
              >
                <Text style={{ color: theme.text3, fontSize: 10.5 }}>{sug.mode === 'dm' ? '单聊' : '群'}</Text>
                <Text style={{ color: theme.text1, fontSize: 11.5, fontWeight: '600' }} numberOfLines={1}>
                  {sug.name}
                </Text>
              </Pressable>
            ))}
          </View>
        ) : null}

        {targetPickerOpen && (
          <View style={[styles.pickerBox, { backgroundColor: theme.sub, borderColor: theme.border }]}>
            {targetMode === 'group' ? (
              filteredGroups.length === 0 ? (
                <Text style={{ color: theme.text3, fontSize: 12.5, padding: 10 }}>
                  暂无匹配群聊，可直接输入群名
                </Text>
              ) : (
                filteredGroups.map(g => (
                  <Pressable
                    key={g.id || g.name}
                    onPress={() => handlePickGroup(g)}
                    style={[styles.pickerItem, { borderBottomColor: theme.border }]}
                  >
                    <Text style={{ color: theme.text1, fontSize: 13.5, fontWeight: '600', flex: 1 }} numberOfLines={1}>
                      {g.name}
                    </Text>
                    {g.memberCount ? (
                      <Text style={{ color: theme.text3, fontSize: 11.5 }}>{g.memberCount} 人</Text>
                    ) : null}
                  </Pressable>
                ))
              )
            ) : filteredPeople.length === 0 ? (
              <Text style={{ color: theme.text3, fontSize: 12.5, padding: 10 }}>
                暂无匹配同事，可直接输入姓名
              </Text>
            ) : (
              filteredPeople.map(p => (
                <Pressable
                  key={p.openDingTalkId || p.name}
                  onPress={() => handlePickPerson(p)}
                  style={[styles.pickerItem, { borderBottomColor: theme.border }]}
                >
                  <Text style={{ color: theme.text1, fontSize: 13.5, fontWeight: '600', flex: 1 }} numberOfLines={1}>
                    {p.name || p.displayName}
                  </Text>
                  {p.groupName ? (
                    <Text style={{ color: theme.text3, fontSize: 11.5 }} numberOfLines={1}>
                      {p.groupName}
                    </Text>
                  ) : null}
                </Pressable>
              ))
            )}
          </View>
        )}

        {ctx?.targetReason || ctx?.draftSourceNote ? (
          <View style={[styles.smartBanner, { backgroundColor: theme.sub, borderColor: theme.border }]}>
            <Ionicons name="sparkles" size={12} color={theme.accent} style={{ marginTop: 1 }} />
            <Text style={{ color: theme.text2, fontSize: 11.5, flex: 1, lineHeight: 16 }} numberOfLines={2}>
              {[ctx?.targetReason, ctx?.draftSourceNote].filter(Boolean).join(' · ')}
            </Text>
            {ctx?.suggestedDraft?.trim() && replyText.trim() !== ctx.suggestedDraft.trim() ? (
              <Pressable
                onPress={() => {
                  const fresh = ctx.suggestedDraft!.trim();
                  userEditedTextRef.current = false;
                  setReplyText(fresh);
                  setOriginalText(fresh);
                  setPolishedText('');
                  setPolishBadge('');
                  setActiveVer('orig');
                  Haptics.selectionAsync().catch(() => {});
                }}
                style={[styles.verChip, { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder }]}
              >
                <Text style={{ color: theme.accent, fontSize: 11, fontWeight: '600' }}>重取最新</Text>
              </Pressable>
            ) : null}
          </View>
        ) : null}

        {/* Quote & @mentions bar */}
        <View style={styles.chipRow}>
          {canQuoteNow && (
            <Pressable
              onPress={() => setQuote(v => !v)}
              style={[
                styles.miniChip,
                {
                  backgroundColor: quote ? theme.accentSoft : theme.sub,
                  borderColor: quote ? theme.accentBorder : theme.border,
                },
              ]}
            >
              <Ionicons
                name={quote ? 'checkbox' : 'square-outline'}
                size={14}
                color={quote ? theme.accent : theme.text3}
              />
              <Text style={{ color: quote ? theme.accent : theme.text2, fontSize: 12, fontWeight: '600' }}>
                引用原消息
              </Text>
            </Pressable>
          )}
          {targetMode === 'group' && (
            <>
              <Pressable
                onPress={() => {
                  userTouchedMentionsRef.current = true;
                  setAtAll(v => !v);
                  if (!atAll) setMentions([]);
                }}
                style={[
                  styles.miniChip,
                  {
                    backgroundColor: atAll ? theme.warnSoft : theme.sub,
                    borderColor: atAll ? theme.warnBorder : theme.border,
                  },
                ]}
              >
                <Text style={{ color: atAll ? theme.warn : theme.text2, fontSize: 12, fontWeight: '600' }}>
                  @所有人
                </Text>
              </Pressable>
              <Pressable
                onPress={() => setMentionPickerOpen(v => !v)}
                style={[styles.miniChip, { backgroundColor: theme.sub, borderColor: theme.border }]}
              >
                <Ionicons name="at-outline" size={13} color={theme.text2} />
                <Text style={{ color: theme.text2, fontSize: 12, fontWeight: '600' }}>成员</Text>
              </Pressable>
              {mentions.map(m => (
                <Pressable
                  key={m.openDingTalkId}
                  onPress={() => {
                    userTouchedMentionsRef.current = true;
                    setMentions(prev => prev.filter(x => x.openDingTalkId !== m.openDingTalkId));
                  }}
                  style={[
                    styles.miniChip,
                    { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder },
                  ]}
                >
                  <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '600' }}>@{m.name}</Text>
                  <Ionicons name="close" size={12} color={theme.accent} />
                </Pressable>
              ))}
            </>
          )}
        </View>

        {canQuoteNow && quote && ctx?.refText ? (
          <View style={[styles.quotePreview, { backgroundColor: theme.sub, borderLeftColor: theme.accent }]}>
            <Text style={{ color: theme.text3, fontSize: 11.5 }} numberOfLines={2}>
              {ctx.refSenderName ? `${ctx.refSenderName}：` : ''}
              {ctx.refText}
            </Text>
          </View>
        ) : null}

        {mentionPickerOpen && targetMode === 'group' && (
          <View style={[styles.pickerBox, { backgroundColor: theme.sub, borderColor: theme.border }]}>
            <TextInput
              style={[styles.mentionSearch, { borderBottomColor: theme.border, color: theme.text1 }]}
              value={mentionSearch}
              onChangeText={setMentionSearch}
              placeholder="搜索群成员…"
              placeholderTextColor={theme.text3}
            />
            {mentionCandidates.length === 0 ? (
              <Text style={{ color: theme.text3, fontSize: 12, padding: 10 }}>暂无可 @ 的成员</Text>
            ) : (
              mentionCandidates.map(p => {
                const picked = mentions.some(x => x.openDingTalkId === p.openDingTalkId);
                return (
                  <Pressable
                    key={p.openDingTalkId}
                    onPress={() => toggleMention(p)}
                    style={[styles.pickerItem, { borderBottomColor: theme.border }]}
                  >
                    <Text
                      style={{
                        color: picked ? theme.accent : theme.text1,
                        fontSize: 13,
                        fontWeight: picked ? '700' : '500',
                        flex: 1,
                      }}
                    >
                      {p.name || p.displayName}
                    </Text>
                    {picked ? <Ionicons name="checkmark" size={16} color={theme.accent} /> : null}
                  </Pressable>
                );
              })
            )}
          </View>
        )}

        {/* Body mode toggle (Markdown Preview / Edit) + Image Attachment picker */}
        <View style={styles.bodyBar}>
          <View style={[styles.modeSeg, { backgroundColor: theme.sub, borderColor: theme.border }]}>
            {(['preview', 'edit'] as const).map(m => {
              const on = bodyMode === m;
              return (
                <Pressable
                  key={m}
                  onPress={() => setBodyMode(m)}
                  style={[
                    styles.modeSegBtn,
                    on && { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder },
                  ]}
                >
                  <Text style={{ color: on ? theme.accent : theme.text2, fontSize: 12, fontWeight: on ? '700' : '500' }}>
                    {m === 'preview' ? '预览' : '编辑'}
                  </Text>
                </Pressable>
              );
            })}
          </View>
          <Pressable
            disabled={pickingAtt || sending}
            onPress={() => void handlePickImage()}
            style={[
              styles.miniChip,
              {
                backgroundColor: attachments.length ? theme.accentSoft : theme.sub,
                borderColor: attachments.length ? theme.accentBorder : theme.border,
                opacity: pickingAtt || sending ? 0.5 : 1,
              },
            ]}
          >
            <Ionicons name="image-outline" size={14} color={attachments.length ? theme.accent : theme.text2} />
            <Text style={{ color: attachments.length ? theme.accent : theme.text2, fontSize: 12, fontWeight: '600' }}>
              {pickingAtt ? '读取中…' : attachments.length ? `图片 (${attachments.length})` : '+ 图片'}
            </Text>
          </Pressable>
          <Text style={{ color: theme.text3, fontSize: 11, fontVariant: ['tabular-nums'], marginLeft: 'auto' }}>
            {replyText.trim().length} 字
          </Text>
        </View>

        {/* Reply Markdown Preview or Textarea */}
        {bodyMode === 'preview' ? (
          <Pressable
            onPress={() => {
              if (!replyText.trim()) setBodyMode('edit');
            }}
            style={[styles.replyPreviewBox, { backgroundColor: theme.sub, borderColor: theme.border }]}
          >
            {targetMode === 'group' && (atAll || mentions.length > 0) ? (
              <View style={styles.previewAtRow}>
                {atAll ? (
                  <Text style={{ color: theme.warn, fontSize: 12, fontWeight: '600' }}>@所有人</Text>
                ) : null}
                {mentions.map(m => (
                  <Text key={m.openDingTalkId} style={{ color: theme.accent, fontSize: 12, fontWeight: '600' }}>
                    @{m.name}
                  </Text>
                ))}
              </View>
            ) : null}
            {replyText.trim() ? (
              <MarkdownView theme={theme} content={replyText} compact taskId={task.id} />
            ) : (
              <Text style={{ color: theme.text3, fontSize: 13 }}>暂无回复内容，点右上角「编辑」或此处输入…</Text>
            )}
          </Pressable>
        ) : (
          <TextInput
            style={[
              styles.replyInput,
              { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 },
            ]}
            value={replyText}
            onChangeText={v => {
              userEditedTextRef.current = true;
              setReplyText(v);
              if (!polishedText) {
                setOriginalText(v);
                setActiveVer('orig');
              } else if (v === polishedText) {
                setActiveVer('polished');
              } else if (v === originalText) {
                setActiveVer('orig');
              }
            }}
            placeholder="输入回复内容（支持 Markdown），或直接点击下方 AI 润色生成…"
            placeholderTextColor={theme.text3}
            multiline
            textAlignVertical="top"
          />
        )}

        {/* Attached image thumbnails */}
        {attachments.length > 0 ? (
          <ScrollView horizontal showsHorizontalScrollIndicator={false} contentContainerStyle={styles.attRow}>
            {attachments.map((att, idx) => (
              <View key={`${att.uri}_${idx}`} style={[styles.attCard, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                <Image source={{ uri: att.uri }} style={styles.attThumb} resizeMode="cover" />
                <Text style={{ color: theme.text2, fontSize: 11, maxWidth: 88 }} numberOfLines={1}>
                  {att.name}
                </Text>
                <Pressable
                  onPress={() => setAttachments(prev => prev.filter((_, i) => i !== idx))}
                  hitSlop={6}
                  style={styles.attRmBtn}
                >
                  <Ionicons name="close-circle" size={16} color={theme.text3} />
                </Pressable>
              </View>
            ))}
          </ScrollView>
        ) : null}

        {/* Version switcher when AI polished */}
        {polishedText ? (
          <View style={styles.verRow}>
            <View style={{ flexDirection: 'row', gap: 6 }}>
              <Pressable
                onPress={() => {
                  setActiveVer('orig');
                  setReplyText(originalText);
                }}
                style={[
                  styles.verChip,
                  {
                    backgroundColor: activeVer === 'orig' ? theme.accentSoft : theme.sub,
                    borderColor: activeVer === 'orig' ? theme.accentBorder : theme.border,
                  },
                ]}
              >
                <Text style={{ color: activeVer === 'orig' ? theme.accent : theme.text2, fontSize: 11.5, fontWeight: '600' }}>
                  原文
                </Text>
              </Pressable>
              <Pressable
                onPress={() => {
                  setActiveVer('polished');
                  setReplyText(polishedText);
                }}
                style={[
                  styles.verChip,
                  {
                    backgroundColor: activeVer === 'polished' ? theme.accentSoft : theme.sub,
                    borderColor: activeVer === 'polished' ? theme.accentBorder : theme.border,
                  },
                ]}
              >
                <Text
                  style={{
                    color: activeVer === 'polished' ? theme.accent : theme.text2,
                    fontSize: 11.5,
                    fontWeight: '600',
                  }}
                >
                  润色版
                </Text>
              </Pressable>
            </View>
            {polishBadge ? (
              <Text style={{ color: theme.text3, fontSize: 11 }} numberOfLines={1}>
                {polishBadge}
              </Text>
            ) : null}
          </View>
        ) : null}

        {/* AI Polish style pills */}
        <View style={styles.chipRow}>
          {POLISH_STYLES.map(st => {
            const active = style === st.id;
            return (
              <Pressable
                key={st.id}
                onPress={() => handleSelectStyle(st.id)}
                style={[
                  styles.miniChip,
                  {
                    backgroundColor: active ? theme.accentSoft : theme.sub,
                    borderColor: active ? theme.accentBorder : theme.border,
                  },
                ]}
              >
                <Text style={{ color: active ? theme.accent : theme.text2, fontSize: 12, fontWeight: '600' }}>
                  {st.label}
                </Text>
              </Pressable>
            );
          })}
        </View>

        {style === 'my_voice' && (() => {
          const isVoiceBusy = learningVoice || Boolean(voiceProfile?.learning);
          return (
          <View style={[styles.voiceBox, { backgroundColor: theme.sub, borderColor: theme.border }]}>
            <View style={styles.voiceTop}>
              <Text style={{ color: theme.text2, fontSize: 12, flex: 1 }} numberOfLines={2}>
                {isVoiceBusy
                  ? '正在从近期钉钉聊天记录学习你的口吻…'
                  : voiceProfile?.ready
                    ? `已学习 ${voiceProfile.learnedSampleCount || voiceProfile.sampleCount} 条发言${voiceProfile.traits?.length ? ` · ${voiceProfile.traits.slice(0, 3).join(' / ')}` : ''}`
                    : voiceProfile && voiceProfile.sampleCount > 0
                      ? `已收录 ${voiceProfile.sampleCount} 条发言，润色时将自动提炼`
                      : '尚未学习样本，可点右侧立即学习或直接润色'}
              </Text>
              {onLearnVoice && (
                <Pressable
                  disabled={!online || isVoiceBusy}
                  onPress={() => void handleLearnVoice()}
                  style={[
                    styles.verChip,
                    {
                      backgroundColor: theme.accentSoft,
                      borderColor: theme.accentBorder,
                      opacity: !online || isVoiceBusy ? 0.5 : 1,
                    },
                  ]}
                >
                  <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '600' }}>
                    {isVoiceBusy ? '学习中…' : voiceProfile?.ready ? '重学' : '立即学习'}
                  </Text>
                </Pressable>
              )}
            </View>
            {voiceProfile?.lastError ? (
              <Text style={{ color: theme.warn, fontSize: 11, marginTop: 4 }} numberOfLines={2}>
                {voiceProfile.lastError}
              </Text>
            ) : null}
          </View>
          );
        })()}

        {style === 'custom' && (
          <TextInput
            style={[styles.input, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
            value={customPrompt}
            onChangeText={setCustomPrompt}
            placeholder="输入润色要求，例如：语气更委婉、突出上线时间"
            placeholderTextColor={theme.text3}
          />
        )}

        {/* AI tag & action buttons */}
        <View style={styles.footerTop}>
          <Pressable
            onPress={() => setAiTag(v => !v)}
            style={[
              styles.miniChip,
              {
                backgroundColor: aiTag ? theme.accentSoft : theme.sub,
                borderColor: aiTag ? theme.accentBorder : theme.border,
              },
            ]}
          >
            <Ionicons
              name={aiTag ? 'checkbox' : 'square-outline'}
              size={14}
              color={aiTag ? theme.accent : theme.text3}
            />
            <Text style={{ color: aiTag ? theme.accent : theme.text2, fontSize: 12, fontWeight: '600' }}>
              附带 AI 标识
            </Text>
          </Pressable>
        </View>

        {fallbackResult ? (
          <View style={[styles.fallbackBox, { backgroundColor: theme.warnSoft, borderColor: theme.warnBorder }]}>
            <Text style={{ color: theme.warn, fontSize: 12.5, fontWeight: '600' }}>
              {fallbackResult.message || '钉钉直发暂不可用，请手动转发下方内容'}
            </Text>
            <Text selectable style={{ color: theme.text1, fontSize: 13, lineHeight: 19 }}>
              {fallbackResult.clipboardText || replyText.trim()}
            </Text>
            <GlassButton
              theme={theme}
              variant="warn"
              size="sm"
              icon="share-outline"
              label="分享 / 发送到钉钉"
              onPress={() => {
                void Share.share({ message: fallbackResult.clipboardText || replyText.trim() }).catch(() => {});
              }}
            />
          </View>
        ) : null}

        <View style={styles.btnRow}>
          <GlassButton
            theme={theme}
            variant="glass"
            size="sm"
            icon="sparkles-outline"
            label={polishing ? '润色中…' : 'AI 润色'}
            disabled={!online || polishing || sending}
            onPress={() => void handlePolish()}
            style={{ flex: 1 }}
          />
          <GlassButton
            theme={theme}
            variant="primary"
            size="sm"
            icon="send-outline"
            label={
              sending
                ? '发送中…'
                : dwsReady
                  ? attachments.length
                    ? replyText.trim()
                      ? `发送（含 ${attachments.length} 图）`
                      : `发送 ${attachments.length} 张图片`
                    : '发送到钉钉'
                  : '发送 / 生成回复'
            }
            disabled={!online || sending || (!replyText.trim() && attachments.length === 0)}
            onPress={() => void handleSend()}
            style={{ flex: 1.4 }}
          />
        </View>
      </ScrollView>
    </BottomSheet>
  );
}

const styles = StyleSheet.create({
  body: { gap: 11, paddingBottom: 16 },
  modeRow: { flexDirection: 'row', alignItems: 'center', gap: 8 },
  modePill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.pill,
    paddingHorizontal: 13,
    paddingVertical: 7,
  },
  targetRow: { flexDirection: 'row', alignItems: 'center', gap: 8 },
  sugRow: { flexDirection: 'row', flexWrap: 'wrap', alignItems: 'center', gap: 6 },
  sugChip: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.pill,
    paddingHorizontal: 9,
    paddingVertical: 4,
    maxWidth: 210,
  },
  input: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.md,
    paddingHorizontal: 12,
    height: 40,
    fontSize: 13.5,
  },
  iconBtn: {
    width: 40,
    height: 40,
    borderRadius: RADIUS.md,
    alignItems: 'center',
    justifyContent: 'center',
  },
  pickerBox: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.md,
    maxHeight: 170,
    overflow: 'hidden',
  },
  pickerItem: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingHorizontal: 12,
    paddingVertical: 9,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  mentionSearch: {
    paddingHorizontal: 12,
    height: 36,
    fontSize: 13,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  chipRow: { flexDirection: 'row', flexWrap: 'wrap', gap: 7 },
  miniChip: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.pill,
    paddingHorizontal: 10,
    paddingVertical: 5.5,
  },
  quotePreview: {
    borderLeftWidth: 3,
    borderRadius: 6,
    paddingHorizontal: 10,
    paddingVertical: 6,
  },
  replyInput: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.md,
    paddingHorizontal: 12,
    paddingVertical: 10,
    minHeight: 112,
    fontSize: 14,
    lineHeight: 20,
  },
  bodyBar: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
  },
  smartBanner: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.md,
    paddingHorizontal: 10,
    paddingVertical: 7,
  },
  previewAtRow: {
    flexDirection: 'row',
    flexWrap: 'wrap',
    gap: 6,
    marginBottom: 6,
  },
  modeSeg: {
    flexDirection: 'row',
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.pill,
    padding: 2,
    gap: 2,
  },
  modeSegBtn: {
    borderRadius: RADIUS.pill,
    paddingHorizontal: 12,
    paddingVertical: 4,
    borderWidth: StyleSheet.hairlineWidth,
    borderColor: 'transparent',
  },
  replyPreviewBox: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.md,
    paddingHorizontal: 12,
    paddingVertical: 10,
    minHeight: 112,
  },
  attRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingVertical: 2,
  },
  attCard: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.md,
    padding: 4,
    paddingRight: 6,
  },
  attThumb: {
    width: 34,
    height: 34,
    borderRadius: 6,
  },
  attRmBtn: {
    padding: 2,
  },
  verRow: { flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between', gap: 8 },
  verChip: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.pill,
    paddingHorizontal: 10,
    paddingVertical: 4,
  },
  footerTop: { flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between' },
  voiceBox: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.md,
    paddingHorizontal: 10,
    paddingVertical: 8,
  },
  voiceTop: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 8,
  },
  fallbackBox: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.md,
    padding: 11,
    gap: 8,
  },
  btnRow: { flexDirection: 'row', gap: 8, marginTop: 2 },
});
