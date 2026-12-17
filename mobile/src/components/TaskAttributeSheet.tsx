import React, { useEffect, useMemo, useState } from 'react';
import {
  ActivityIndicator,
  Alert,
  Linking,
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
import { GlassButton } from './LiquidGlass';
import { MarkdownView } from './MarkdownView';
import { formatLocalYMD, parseDueMeta } from '../widget/widgetSync';
import { RADIUS, type ThemePalette } from '../theme';
import type {
  MobileTaskDetail,
  TaskEditPatch,
  TaskMemberOption,
  TaskRemoteMeta,
} from '../types';

import {
  buildFallbackStatuses,
  formatDuePresetDate,
  formatSourceStatus,
  priorityLabel,
} from '../utils/taskAttributes';

export { buildFallbackStatuses, formatDuePresetDate, formatSourceStatus, priorityLabel };

export type AttributeSheetMode =
  | 'assignee'
  | 'status'
  | 'priority'
  | 'due'
  | 'progress'
  | 'tags'
  | 'edit'
  | 'more';

const PRIORITY_OPTIONS = [
  { value: 5, label: '高优先级', short: '高', tone: 'err' as const },
  { value: 3, label: '中优先级', short: '中', tone: 'warn' as const },
  { value: 1, label: '低优先级', short: '低', tone: 'accent' as const },
  { value: 0, label: '无优先级', short: '无', tone: 'muted' as const },
];

const QUICK_TAG_SUGGESTIONS = ['紧急', '线上排查', '需求变更', '待联调', '阻塞', '性能优化'];
const DP_WEEKDAYS = ['一', '二', '三', '四', '五', '六', '日'];

function addDaysLocalDate(d: Date, delta: number): Date {
  const n = new Date(d.getFullYear(), d.getMonth(), d.getDate(), 0, 0, 0, 0);
  n.setDate(n.getDate() + delta);
  return n;
}

interface TaskAttributeSheetProps {
  mode: AttributeSheetMode | null;
  theme: ThemePalette;
  task: MobileTaskDetail;
  meta: TaskRemoteMeta | null;
  loadingMeta?: boolean;
  saving?: boolean;
  online: boolean;
  currentUserId?: string;
  currentUserName?: string;
  aiSplitEnabled?: boolean;
  onClose: () => void;
  onSavePatch: (patch: TaskEditPatch) => Promise<void>;
  onOpenDingTalkReply: () => void;
  onOpenSplit?: () => void;
  onCloseTask?: () => void;
  onTogglePin: () => Promise<void>;
  onToggleShelve: () => Promise<void>;
  onReopenTask: () => Promise<void>;
  onArchiveTask: () => Promise<void>;
  onRefreshMeta: () => Promise<void>;
  onSwitchMode: (next: AttributeSheetMode) => void;
}

export function TaskAttributeSheet({
  mode,
  theme,
  task,
  meta,
  loadingMeta = false,
  saving = false,
  online,
  currentUserId,
  currentUserName,
  aiSplitEnabled = false,
  onClose,
  onSavePatch,
  onOpenDingTalkReply,
  onOpenSplit,
  onCloseTask,
  onTogglePin,
  onToggleShelve,
  onReopenTask,
  onArchiveTask,
  onRefreshMeta,
  onSwitchMode,
}: TaskAttributeSheetProps) {
  const [search, setSearch] = useState('');
  const [dueDraft, setDueDraft] = useState('');
  const [dpYear, setDpYear] = useState(() => new Date().getFullYear());
  const [dpMonth, setDpMonth] = useState(() => new Date().getMonth());
  const [dpYmMode, setDpYmMode] = useState(false);
  const [dpTime, setDpTime] = useState('');
  const [progressDraft, setProgressDraft] = useState(0);
  const [tagsDraft, setTagsDraft] = useState<string[]>([]);
  const [tagInput, setTagInput] = useState('');
  const [editTitle, setEditTitle] = useState('');
  const [editDesc, setEditDesc] = useState('');
  const [editDescPreview, setEditDescPreview] = useState(false);
  const [editNotes, setEditNotes] = useState('');
  const [editStartAt, setEditStartAt] = useState('');

  useEffect(() => {
    if (!mode) return;
    if (mode === 'assignee') {
      setSearch('');
    } else if (mode === 'due') {
      const raw = (task.due || '').trim();
      setDpYmMode(false);
      const parsed = parseDueMeta(raw);
      if (parsed) {
        const hmMatch = raw.match(/(\d{1,2}):(\d{2})/);
        const timeStr = hmMatch ? `${String(Number(hmMatch[1])).padStart(2, '0')}:${hmMatch[2]}` : '';
        setDueDraft(timeStr ? `${parsed.ymd} ${timeStr}` : parsed.ymd);
        setDpYear(parsed.date.getFullYear());
        setDpMonth(parsed.date.getMonth());
        setDpTime(timeStr);
      } else {
        setDueDraft(raw);
        const now = new Date();
        setDpYear(now.getFullYear());
        setDpMonth(now.getMonth());
        setDpTime('');
      }
    } else if (mode === 'progress') {
      setProgressDraft(Math.max(0, Math.min(100, Number(task.progress) || 0)));
    } else if (mode === 'tags') {
      setTagsDraft(Array.isArray(task.tags) ? [...task.tags] : []);
      setTagInput('');
    } else if (mode === 'edit') {
      setEditTitle(task.title || '');
      setEditDesc(task.description || '');
      setEditDescPreview(false);
      setEditNotes(task.extraNotes || '');
      setEditStartAt(task.startAt || '');
    }
  }, [mode, task.id]);

  const dpCells = useMemo(() => {
    const first = new Date(dpYear, dpMonth, 1);
    const startWd = (first.getDay() + 6) % 7;
    const daysInMonth = new Date(dpYear, dpMonth + 1, 0).getDate();
    const total = startWd + daysInMonth > 35 ? 42 : 35;
    const gridStart = addDaysLocalDate(first, -startWd);
    return Array.from({ length: total }, (_, i) => {
      const d = addDaysLocalDate(gridStart, i);
      return { ymd: formatLocalYMD(d), day: d.getDate(), inMonth: d.getMonth() === dpMonth };
    });
  }, [dpYear, dpMonth]);

  const composeDue = (ymdRaw: string, timeRaw: string) => {
    const ymd = ymdRaw.trim().slice(0, 10);
    if (!ymd) return '';
    const tm = timeRaw.trim().match(/^(\d{1,2}):(\d{2})$/);
    if (tm && Number(tm[1]) <= 23 && Number(tm[2]) <= 59) {
      return `${ymd} ${String(Number(tm[1])).padStart(2, '0')}:${tm[2]}`;
    }
    return ymd;
  };

  const insertDescMd = (kind: 'h2' | 'bold' | 'code' | 'check') => {
    const snippet =
      kind === 'h2'
        ? '\n## 小节标题\n'
        : kind === 'bold'
          ? '**加粗文字**'
          : kind === 'code'
            ? '\n```\n代码内容\n```\n'
            : '\n- [ ] 待办事项';
    setEditDesc(prev => (prev ? `${prev}${snippet}` : snippet.trimStart()));
  };

  const myUID = (currentUserId || '').trim().toLowerCase();
  const myName = (currentUserName || '').trim().toLowerCase();

  const isSelfMember = (m: TaskMemberOption) =>
    Boolean(
      (myUID && m.id && m.id.toLowerCase() === myUID) ||
        (myName && m.name && m.name.toLowerCase() === myName),
    );

  const memberOptions = useMemo(() => {
    const raw = [...(meta?.members || [])];
    if (currentUserName && !raw.some(isSelfMember)) {
      raw.unshift({ id: currentUserId || '', name: currentUserName, role: '本人' });
    }
    raw.sort((a, b) => (isSelfMember(b) ? 1 : 0) - (isSelfMember(a) ? 1 : 0));
    const q = search.trim().toLowerCase();
    if (!q) return raw;
    return raw.filter(
      m =>
        m.name.toLowerCase().includes(q) ||
        (m.username || '').toLowerCase().includes(q) ||
        (m.role || '').toLowerCase().includes(q),
    );
  }, [meta?.members, currentUserId, currentUserName, search]);

  const statusOptions = useMemo(() => buildFallbackStatuses(task, meta), [task, meta]);

  const sheetTitle = useMemo(() => {
    switch (mode) {
      case 'assignee':
        return '切换处理人';
      case 'status':
        return '切换来源状态';
      case 'priority':
        return '设置优先级';
      case 'due':
        return '设置截止时间';
      case 'progress':
        return '调整进度';
      case 'tags':
        return '编辑标签';
      case 'edit':
        return '编辑任务';
      case 'more':
        return '更多操作';
      default:
        return '';
    }
  }, [mode]);

  const addTagsFromInput = () => {
    const parts = tagInput
      .split(/[,，\s]+/)
      .map(s => s.trim())
      .filter(Boolean);
    if (!parts.length) return;
    setTagsDraft(prev => {
      const next = [...prev];
      for (const p of parts) {
        if (!next.includes(p)) next.push(p);
      }
      return next;
    });
    setTagInput('');
  };

  const commitTags = async () => {
    const extra = tagInput
      .split(/[,，\s]+/)
      .map(s => s.trim())
      .filter(Boolean);
    const merged = [...tagsDraft];
    for (const p of extra) {
      if (!merged.includes(p)) merged.push(p);
    }
    await onSavePatch({ tags: merged });
    onClose();
  };

  if (!mode) return null;

  const currentStLabel = formatSourceStatus(task.sourceStatus, task);

  return (
    <BottomSheet visible={Boolean(mode)} title={sheetTitle} theme={theme} onClose={onClose}>
      <ScrollView
        keyboardShouldPersistTaps="handled"
        showsVerticalScrollIndicator={false}
        contentContainerStyle={styles.scrollBody}
      >
        {mode === 'assignee' && (
          <>
            <View style={[styles.searchBox, { backgroundColor: theme.sub, borderColor: theme.border }]}>
              <Ionicons name="search-outline" size={16} color={theme.text3} />
              <TextInput
                style={[styles.searchInput, { color: theme.text1 }]}
                value={search}
                onChangeText={setSearch}
                placeholder="搜索姓名或直接输入自定义处理人"
                placeholderTextColor={theme.text3}
                returnKeyType="done"
                onSubmitEditing={async () => {
                  const val = search.trim();
                  if (!val) return;
                  const hit = memberOptions.find(
                    m => m.name === val || m.username === val || m.id === val,
                  );
                  const pickSelf = Boolean(
                    hit ? isSelfMember(hit) : myName && val.toLowerCase() === myName,
                  );
                  await onSavePatch({
                    assignee: hit?.name || val,
                    assigneeId: hit?.id || (pickSelf ? currentUserId || '' : ''),
                    reclaimToSelf: pickSelf,
                  });
                  onClose();
                }}
              />
              {search ? (
                <Pressable onPress={() => setSearch('')} hitSlop={8}>
                  <Ionicons name="close-circle" size={16} color={theme.text3} />
                </Pressable>
              ) : null}
            </View>

            {loadingMeta && memberOptions.length === 0 ? (
              <View style={styles.loadingRow}>
                <ActivityIndicator size="small" color={theme.accent} />
                <Text style={{ color: theme.text3, fontSize: 13 }}>正在加载项目成员…</Text>
              </View>
            ) : null}

            <View style={{ gap: 6 }}>
              {memberOptions.slice(0, 40).map((m, idx) => {
                const active = Boolean(task.sourceAssignee && m.name === task.sourceAssignee);
                const self = isSelfMember(m);
                return (
                  <Pressable
                    key={`${m.id || m.name}_${idx}`}
                    disabled={!online || saving}
                    onPress={async () => {
                      Haptics.selectionAsync().catch(() => {});
                      await onSavePatch({
                        assignee: m.name,
                        assigneeId: m.id || '',
                        reclaimToSelf: self,
                      });
                      onClose();
                    }}
                    style={[
                      styles.optRow,
                      {
                        backgroundColor: active ? theme.accentSoft : theme.sub,
                        borderColor: active ? theme.accentBorder : theme.border,
                      },
                    ]}
                  >
                    <View style={[styles.avatarDot, { backgroundColor: self ? theme.accent : theme.card }]}>
                      <Text style={{ color: self ? theme.accentFg : theme.text2, fontSize: 12, fontWeight: '700' }}>
                        {m.name.slice(0, 1)}
                      </Text>
                    </View>
                    <View style={{ flex: 1 }}>
                      <Text style={{ color: active ? theme.accent : theme.text1, fontSize: 14, fontWeight: '600' }}>
                        {m.name}
                      </Text>
                      {(self || m.role || m.username) ? (
                        <Text style={{ color: theme.text3, fontSize: 11.5 }}>
                          {self ? '本人' : m.role || m.username}
                        </Text>
                      ) : null}
                    </View>
                    {active ? <Ionicons name="checkmark-circle" size={18} color={theme.accent} /> : null}
                  </Pressable>
                );
              })}

              {search.trim().length > 0 &&
                !memberOptions.some(m => m.name.toLowerCase() === search.trim().toLowerCase()) && (
                  <GlassButton
                    theme={theme}
                    variant="primary"
                    size="sm"
                    icon="person-add-outline"
                    label={`指定为「${search.trim()}」`}
                    disabled={!online || saving}
                    onPress={async () => {
                      const val = search.trim();
                      const pickSelf = Boolean(myName && val.toLowerCase() === myName);
                      await onSavePatch({
                        assignee: val,
                        assigneeId: pickSelf ? currentUserId || '' : '',
                        reclaimToSelf: pickSelf,
                      });
                      onClose();
                    }}
                  />
                )}
            </View>
          </>
        )}

        {mode === 'status' && (
          <View style={{ gap: 12 }}>
            {/* Quick StarHelm workflow state transitions right at the top */}
            <View style={{ gap: 7 }}>
              <Text style={[styles.fieldLbl, { color: theme.text3 }]}>快捷流转</Text>
              <View style={{ flexDirection: 'row', flexWrap: 'wrap', gap: 8 }}>
                {task.st !== 'done' && task.st !== 'running' && onCloseTask && (
                  <Pressable
                    disabled={!online || saving}
                    onPress={() => {
                      Haptics.selectionAsync().catch(() => {});
                      Alert.alert('确认标记完成', '将此任务移入「已完成」列表？', [
                        { text: '取消', style: 'cancel' },
                        {
                          text: '标记完成',
                          onPress: () => {
                            onClose();
                            onCloseTask();
                          },
                        },
                      ]);
                    }}
                    style={[
                      styles.presetChip,
                      {
                        flexDirection: 'row',
                        alignItems: 'center',
                        gap: 5,
                        backgroundColor: theme.okSoft,
                        borderColor: theme.okBorder,
                      },
                    ]}
                  >
                    <Ionicons name="checkmark-done" size={14} color={theme.ok} />
                    <Text style={{ color: theme.ok, fontSize: 13, fontWeight: '700' }}>标记完成</Text>
                  </Pressable>
                )}
                {(task.st === 'done' || task.st === 'cancelled') && (
                  <Pressable
                    disabled={!online || saving}
                    onPress={async () => {
                      Haptics.selectionAsync().catch(() => {});
                      await onReopenTask();
                      onClose();
                    }}
                    style={[
                      styles.presetChip,
                      {
                        flexDirection: 'row',
                        alignItems: 'center',
                        gap: 5,
                        backgroundColor: theme.accentSoft,
                        borderColor: theme.accentBorder,
                      },
                    ]}
                  >
                    <Ionicons name="refresh-circle-outline" size={14} color={theme.accent} />
                    <Text style={{ color: theme.accent, fontSize: 13, fontWeight: '700' }}>重新打开</Text>
                  </Pressable>
                )}
                {task.st !== 'running' && (
                  <Pressable
                    disabled={!online || saving}
                    onPress={async () => {
                      Haptics.selectionAsync().catch(() => {});
                      await onToggleShelve();
                      onClose();
                    }}
                    style={[
                      styles.presetChip,
                      {
                        flexDirection: 'row',
                        alignItems: 'center',
                        gap: 5,
                        backgroundColor: task.st === 'shelved' ? theme.accentSoft : theme.warnSoft,
                        borderColor: task.st === 'shelved' ? theme.accentBorder : theme.warnBorder,
                      },
                    ]}
                  >
                    <Ionicons
                      name={task.st === 'shelved' ? 'sunny-outline' : 'moon-outline'}
                      size={14}
                      color={task.st === 'shelved' ? theme.accent : theme.warn}
                    />
                    <Text
                      style={{
                        color: task.st === 'shelved' ? theme.accent : theme.warn,
                        fontSize: 13,
                        fontWeight: '700',
                      }}
                    >
                      {task.st === 'shelved' ? '恢复搁置' : '暂时搁置'}
                    </Text>
                  </Pressable>
                )}
                <Pressable
                  disabled={!online || saving}
                  onPress={async () => {
                    Haptics.selectionAsync().catch(() => {});
                    await onTogglePin();
                    onClose();
                  }}
                  style={[
                    styles.presetChip,
                    {
                      flexDirection: 'row',
                      alignItems: 'center',
                      gap: 5,
                      backgroundColor: theme.sub,
                      borderColor: theme.border,
                    },
                  ]}
                >
                  <Ionicons name={task.pinned ? 'pin' : 'pin-outline'} size={14} color={theme.text2} />
                  <Text style={{ color: theme.text1, fontSize: 13, fontWeight: '600' }}>
                    {task.pinned ? '取消置顶' : '置顶'}
                  </Text>
                </Pressable>
              </View>
            </View>

            {/* Remote / Source status workflow options */}
            <View style={{ gap: 7 }}>
              <Text style={[styles.fieldLbl, { color: theme.text3 }]}>来源状态</Text>
              {loadingMeta && statusOptions.length === 0 ? (
                <View style={styles.loadingRow}>
                  <ActivityIndicator size="small" color={theme.accent} />
                  <Text style={{ color: theme.text3, fontSize: 13 }}>正在加载工作流状态…</Text>
                </View>
              ) : statusOptions.length === 0 ? (
                <View style={styles.emptyBox}>
                  <Text style={{ color: theme.text3, fontSize: 13 }}>当前任务暂无可切换的来源状态</Text>
                  <GlassButton
                    theme={theme}
                    variant="glass"
                    size="sm"
                    icon="refresh-outline"
                    label="重新拉取状态"
                    disabled={!online || loadingMeta}
                    onPress={() => void onRefreshMeta()}
                  />
                </View>
              ) : (
                <View style={{ gap: 7 }}>
                  {statusOptions.map(opt => {
                    const active =
                      opt.id === task.sourceStatusId ||
                      opt.id === task.sourceStatus ||
                      opt.name === task.sourceStatus ||
                      opt.name === currentStLabel;
                    return (
                      <Pressable
                        key={opt.id}
                        disabled={!online || saving}
                        onPress={async () => {
                          Haptics.selectionAsync().catch(() => {});
                          await onSavePatch({ statusId: opt.id, statusName: opt.name });
                          onClose();
                        }}
                        style={[
                          styles.optRow,
                          {
                            backgroundColor: active ? theme.accentSoft : theme.sub,
                            borderColor: active ? theme.accentBorder : theme.border,
                          },
                        ]}
                      >
                        <Text
                          style={{
                            flex: 1,
                            color: active ? theme.accent : theme.text1,
                            fontSize: 14,
                            fontWeight: active ? '700' : '600',
                          }}
                        >
                          {opt.name}
                        </Text>
                        {active ? <Ionicons name="checkmark-circle" size={18} color={theme.accent} /> : null}
                      </Pressable>
                    );
                  })}
                </View>
              )}
            </View>
          </View>
        )}

        {mode === 'priority' && (
          <View style={{ gap: 8 }}>
            {PRIORITY_OPTIONS.map(opt => {
              const active = (Number(task.priority) || 0) === opt.value;
              const toneColor =
                opt.tone === 'err'
                  ? theme.err
                  : opt.tone === 'warn'
                    ? theme.warn
                    : opt.tone === 'accent'
                      ? theme.accent
                      : theme.text3;
              const toneSoft =
                opt.tone === 'err'
                  ? theme.errSoft
                  : opt.tone === 'warn'
                    ? theme.warnSoft
                    : opt.tone === 'accent'
                      ? theme.accentSoft
                      : theme.sub;
              return (
                <Pressable
                  key={opt.value}
                  disabled={!online || saving}
                  onPress={async () => {
                    Haptics.selectionAsync().catch(() => {});
                    await onSavePatch({ priority: opt.value });
                    onClose();
                  }}
                  style={[
                    styles.optRow,
                    {
                      backgroundColor: active ? toneSoft : theme.sub,
                      borderColor: active ? toneColor : theme.border,
                    },
                  ]}
                >
                  <View style={[styles.prioDot, { backgroundColor: toneColor }]} />
                  <Text
                    style={{
                      flex: 1,
                      color: active ? toneColor : theme.text1,
                      fontSize: 14,
                      fontWeight: active ? '700' : '600',
                    }}
                  >
                    {opt.label}
                  </Text>
                  {active ? <Ionicons name="checkmark-circle" size={18} color={toneColor} /> : null}
                </Pressable>
              );
            })}
          </View>
        )}

        {mode === 'due' && (
          <View style={{ gap: 12 }}>
            <View style={styles.chipGrid}>
              {(() => {
                const seen = new Set<string>();
                return [
                  { label: '今天', val: formatDuePresetDate(0) },
                  { label: '明天', val: formatDuePresetDate(1) },
                  { label: '后天', val: formatDuePresetDate(2) },
                  { label: '本周五', val: formatDuePresetDate(0, 5) },
                  { label: '下周一', val: formatDuePresetDate(0, 1) },
                ].filter(p => {
                  if (seen.has(p.val)) return false;
                  seen.add(p.val);
                  return true;
                });
              })().map(p => {
                const active = dueDraft.startsWith(p.val);
                return (
                  <Pressable
                    key={p.label}
                    onPress={() => {
                      setDueDraft(composeDue(p.val, dpTime));
                      const m = p.val.match(/^(\d{4})-(\d{2})/);
                      if (m) {
                        setDpYear(Number(m[1]));
                        setDpMonth(Number(m[2]) - 1);
                      }
                    }}
                    style={[
                      styles.presetChip,
                      {
                        backgroundColor: active ? theme.accentSoft : theme.sub,
                        borderColor: active ? theme.accentBorder : theme.border,
                      },
                    ]}
                  >
                    <Text style={{ color: active ? theme.accent : theme.text1, fontSize: 13, fontWeight: '600' }}>
                      {p.label}
                    </Text>
                    <Text style={{ color: theme.text3, fontSize: 11 }}>{p.val.slice(5)}</Text>
                  </Pressable>
                );
              })}
            </View>

            {/* Symmetric Desktop-Aligned Mini Calendar with Year/Month Quick Picker */}
            <View style={[styles.dpCard, { backgroundColor: theme.sub, borderColor: theme.border }]}>
              <View style={styles.dpHd}>
                <Pressable
                  style={{ flexDirection: 'row', alignItems: 'center', gap: 4 }}
                  onPress={() => setDpYmMode(v => !v)}
                >
                  <Text style={{ color: theme.text1, fontSize: 13.5, fontWeight: '700' }}>
                    {dpYmMode ? `${dpYear}年` : `${dpYear}年${dpMonth + 1}月`}
                  </Text>
                  <Ionicons name={dpYmMode ? 'chevron-up' : 'chevron-down'} size={13} color={theme.text3} />
                </Pressable>
                <View style={[styles.dpNavGroup, { backgroundColor: theme.bg, borderColor: theme.border }]}>
                  <Pressable
                    style={styles.dpNavBtn}
                    hitSlop={6}
                    onPress={() => {
                      if (dpYmMode) setDpYear(y => y - 1);
                      else if (dpMonth === 0) { setDpYear(y => y - 1); setDpMonth(11); }
                      else setDpMonth(m => m - 1);
                    }}
                  >
                    <Ionicons name="chevron-back" size={14} color={theme.text2} />
                  </Pressable>
                  <Pressable
                    style={styles.dpTodayBtn}
                    onPress={() => {
                      const now = new Date();
                      setDpYear(now.getFullYear());
                      setDpMonth(now.getMonth());
                      setDpYmMode(false);
                      setDueDraft(composeDue(formatLocalYMD(now), dpTime));
                    }}
                  >
                    <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '600' }}>今天</Text>
                  </Pressable>
                  <Pressable
                    style={styles.dpNavBtn}
                    hitSlop={6}
                    onPress={() => {
                      if (dpYmMode) setDpYear(y => y + 1);
                      else if (dpMonth === 11) { setDpYear(y => y + 1); setDpMonth(0); }
                      else setDpMonth(m => m + 1);
                    }}
                  >
                    <Ionicons name="chevron-forward" size={14} color={theme.text2} />
                  </Pressable>
                </View>
              </View>

              {dpYmMode ? (
                <View style={styles.dpMonthGrid}>
                  {Array.from({ length: 12 }, (_, m) => {
                    const active = m === dpMonth;
                    return (
                      <Pressable
                        key={m}
                        style={[styles.dpMonthCell, { backgroundColor: active ? theme.accent : theme.bg }]}
                        onPress={() => {
                          setDpMonth(m);
                          setDpYmMode(false);
                        }}
                      >
                        <Text style={{ color: active ? '#fff' : theme.text1, fontSize: 12, fontWeight: active ? '700' : '500' }}>
                          {m + 1}月
                        </Text>
                      </Pressable>
                    );
                  })}
                </View>
              ) : (
                <>
                  <View style={styles.dpWeekRow}>
                    {DP_WEEKDAYS.map(w => (
                      <Text key={w} style={[styles.dpWeekTxt, { color: theme.text3 }]}>
                        {w}
                      </Text>
                    ))}
                  </View>
                  <View style={styles.dpGrid}>
                    {dpCells.map(cell => {
                      const todayYmd = formatLocalYMD(new Date());
                      const isSel = dueDraft.startsWith(cell.ymd);
                      const isToday = cell.ymd === todayYmd;
                      return (
                        <Pressable
                          key={cell.ymd}
                          style={[
                            styles.dpCell,
                            isSel && { backgroundColor: theme.accent },
                            !isSel && isToday && { borderWidth: 1, borderColor: theme.accent },
                          ]}
                          onPress={() => {
                            Haptics.selectionAsync().catch(() => {});
                            setDueDraft(composeDue(cell.ymd, dpTime));
                          }}
                        >
                          <Text
                            style={{
                              color: isSel ? '#fff' : cell.inMonth ? (isToday ? theme.accent : theme.text1) : theme.text3,
                              opacity: cell.inMonth ? 1 : 0.42,
                              fontSize: 12,
                              fontWeight: isSel || isToday ? '700' : '400',
                            }}
                          >
                            {cell.day}
                          </Text>
                        </Pressable>
                      );
                    })}
                  </View>
                </>
              )}
            </View>

            <View style={{ flexDirection: 'row', gap: 8 }}>
              <View style={{ flex: 1.4, gap: 5 }}>
                <Text style={[styles.fieldLbl, { color: theme.text2 }]}>日期</Text>
                <TextInput
                  style={[styles.textInput, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
                  value={dueDraft}
                  onChangeText={setDueDraft}
                  placeholder="YYYY-MM-DD 或 YYYY-MM-DD HH:mm"
                  placeholderTextColor={theme.text3}
                />
              </View>
              <View style={{ flex: 0.8, gap: 5 }}>
                <Text style={[styles.fieldLbl, { color: theme.text2 }]}>时间</Text>
                <TextInput
                  style={[styles.textInput, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
                  value={dpTime}
                  onChangeText={t => {
                    setDpTime(t);
                    if (dueDraft) setDueDraft(composeDue(dueDraft, t));
                  }}
                  placeholder="HH:mm"
                  placeholderTextColor={theme.text3}
                  maxLength={5}
                />
              </View>
            </View>

            <View style={styles.btnRow}>
              <GlassButton
                theme={theme}
                variant="glass"
                size="sm"
                label="清除截止"
                disabled={!online || saving}
                onPress={async () => {
                  await onSavePatch({ due: '' });
                  onClose();
                }}
                style={{ flex: 1 }}
              />
              <GlassButton
                theme={theme}
                variant="primary"
                size="sm"
                label={saving ? '保存中…' : '保存'}
                disabled={!online || saving}
                onPress={async () => {
                  await onSavePatch({ due: dueDraft.trim() });
                  onClose();
                }}
                style={{ flex: 1 }}
              />
            </View>
          </View>
        )}

        {mode === 'progress' && (
          <View style={{ gap: 14 }}>
            <View style={styles.progressHead}>
              <Text style={{ color: theme.text2, fontSize: 13, fontWeight: '600' }}>当前进度</Text>
              <Text style={{ color: theme.accent, fontSize: 22, fontWeight: '800' }}>{progressDraft}%</Text>
            </View>

            <View style={[styles.progressTrack, { backgroundColor: theme.sub }]}>
              <View
                style={[
                  styles.progressFill,
                  { backgroundColor: theme.accent, width: `${Math.max(0, Math.min(100, progressDraft))}%` },
                ]}
              />
            </View>

            <View style={styles.chipGrid}>
              {[0, 20, 40, 50, 60, 80, 100].map(pct => {
                const active = progressDraft === pct;
                return (
                  <Pressable
                    key={pct}
                    onPress={() => {
                      Haptics.selectionAsync().catch(() => {});
                      setProgressDraft(pct);
                    }}
                    style={[
                      styles.presetChip,
                      {
                        backgroundColor: active ? theme.accentSoft : theme.sub,
                        borderColor: active ? theme.accentBorder : theme.border,
                      },
                    ]}
                  >
                    <Text style={{ color: active ? theme.accent : theme.text1, fontSize: 13, fontWeight: '700' }}>
                      {pct}%
                    </Text>
                  </Pressable>
                );
              })}
            </View>

            <View style={styles.btnRow}>
              <GlassButton
                theme={theme}
                variant="glass"
                size="sm"
                label="-10%"
                onPress={() => setProgressDraft(v => Math.max(0, v - 10))}
                style={{ flex: 1 }}
              />
              <GlassButton
                theme={theme}
                variant="glass"
                size="sm"
                label="+10%"
                onPress={() => setProgressDraft(v => Math.min(100, v + 10))}
                style={{ flex: 1 }}
              />
              <GlassButton
                theme={theme}
                variant="primary"
                size="sm"
                label={saving ? '保存中…' : '确定'}
                disabled={!online || saving}
                onPress={async () => {
                  await onSavePatch({ progress: progressDraft, hasProgress: true });
                  onClose();
                }}
                style={{ flex: 1.5 }}
              />
            </View>
          </View>
        )}

        {mode === 'tags' && (
          <View style={{ gap: 12 }}>
            <View style={styles.chipGrid}>
              {tagsDraft.length === 0 ? (
                <Text style={{ color: theme.text3, fontSize: 12.5 }}>暂无标签，可在下方添加</Text>
              ) : (
                tagsDraft.map(tag => (
                  <Pressable
                    key={tag}
                    onPress={() => setTagsDraft(prev => prev.filter(x => x !== tag))}
                    style={[
                      styles.tagChipRemovable,
                      { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder },
                    ]}
                  >
                    <Text style={{ color: theme.accent, fontSize: 12.5, fontWeight: '600' }}>#{tag}</Text>
                    <Ionicons name="close" size={13} color={theme.accent} />
                  </Pressable>
                ))
              )}
            </View>

            <View style={styles.tagInputRow}>
              <TextInput
                style={[
                  styles.textInput,
                  { flex: 1, backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 },
                ]}
                value={tagInput}
                onChangeText={setTagInput}
                placeholder="输入标签，逗号分隔"
                placeholderTextColor={theme.text3}
                returnKeyType="done"
                onSubmitEditing={addTagsFromInput}
              />
              <GlassButton
                theme={theme}
                variant="glass"
                size="sm"
                label="添加"
                disabled={!tagInput.trim()}
                onPress={addTagsFromInput}
              />
            </View>

            <View style={{ gap: 6 }}>
              <Text style={[styles.fieldLbl, { color: theme.text3 }]}>常用标签</Text>
              <View style={styles.chipGrid}>
                {QUICK_TAG_SUGGESTIONS.map(s => {
                  const selected = tagsDraft.includes(s);
                  return (
                    <Pressable
                      key={s}
                      onPress={() =>
                        setTagsDraft(prev => (prev.includes(s) ? prev.filter(x => x !== s) : [...prev, s]))
                      }
                      style={[
                        styles.presetChip,
                        {
                          backgroundColor: selected ? theme.accentSoft : theme.sub,
                          borderColor: selected ? theme.accentBorder : theme.border,
                        },
                      ]}
                    >
                      <Text style={{ color: selected ? theme.accent : theme.text2, fontSize: 12, fontWeight: '600' }}>
                        {selected ? '✓ ' : '+ '}
                        {s}
                      </Text>
                    </Pressable>
                  );
                })}
              </View>
            </View>

            <GlassButton
              theme={theme}
              variant="primary"
              size="sm"
              label={saving ? '保存中…' : '保存标签'}
              disabled={!online || saving}
              onPress={() => void commitTags()}
            />
          </View>
        )}

        {mode === 'edit' && (
          <View style={{ gap: 12 }}>
            <View style={{ gap: 5 }}>
              <Text style={[styles.fieldLbl, { color: theme.text2 }]}>标题</Text>
              <TextInput
                style={[styles.textInput, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
                value={editTitle}
                onChangeText={setEditTitle}
                placeholder="任务标题"
                placeholderTextColor={theme.text3}
              />
            </View>
            <View style={{ gap: 5 }}>
              <Text style={[styles.fieldLbl, { color: theme.text2 }]}>需求描述（支持 Markdown）</Text>
              <View style={[styles.mdEditorCard, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                <View style={[styles.mdToolbar, { borderBottomColor: theme.border }]}>
                  <View style={[styles.mdTabs, { backgroundColor: theme.bg, borderColor: theme.border }]}>
                    <Pressable
                      style={[styles.mdTab, !editDescPreview && { backgroundColor: theme.accentSoft }]}
                      onPress={() => setEditDescPreview(false)}
                    >
                      <Text style={{ color: !editDescPreview ? theme.accent : theme.text3, fontSize: 11.5, fontWeight: !editDescPreview ? '700' : '500' }}>
                        编辑
                      </Text>
                    </Pressable>
                    <Pressable
                      style={[styles.mdTab, editDescPreview && { backgroundColor: theme.accentSoft }]}
                      onPress={() => setEditDescPreview(true)}
                    >
                      <Text style={{ color: editDescPreview ? theme.accent : theme.text3, fontSize: 11.5, fontWeight: editDescPreview ? '700' : '500' }}>
                        预览
                      </Text>
                    </Pressable>
                  </View>
                  {!editDescPreview && (
                    <View style={styles.mdTools}>
                      <Pressable style={styles.mdToolBtn} onPress={() => insertDescMd('h2')}>
                        <Text style={{ color: theme.text2, fontSize: 12, fontWeight: '700' }}>H</Text>
                      </Pressable>
                      <Pressable style={styles.mdToolBtn} onPress={() => insertDescMd('bold')}>
                        <Text style={{ color: theme.text2, fontSize: 12, fontWeight: '800' }}>B</Text>
                      </Pressable>
                      <Pressable style={styles.mdToolBtn} onPress={() => insertDescMd('code')}>
                        <Text style={{ color: theme.text2, fontSize: 11, fontWeight: '600' }}>{'</>'}</Text>
                      </Pressable>
                      <Pressable style={styles.mdToolBtn} onPress={() => insertDescMd('check')}>
                        <Ionicons name="checkbox-outline" size={14} color={theme.text2} />
                      </Pressable>
                    </View>
                  )}
                </View>
                {editDescPreview ? (
                  <View style={styles.mdPreviewBox}>
                    {editDesc.trim() ? (
                      <MarkdownView theme={theme} content={editDesc} taskId={task.id} compact />
                    ) : (
                      <Text style={{ color: theme.text3, fontSize: 12.5 }}>暂无描述内容</Text>
                    )}
                  </View>
                ) : (
                  <TextInput
                    style={[styles.mdTextArea, { color: theme.text1 }]}
                    value={editDesc}
                    onChangeText={setEditDesc}
                    placeholder="支持 Markdown 语法（标题、加粗、清单、代码块…）"
                    placeholderTextColor={theme.text3}
                    multiline
                    textAlignVertical="top"
                  />
                )}
              </View>
            </View>
            <View style={{ gap: 5 }}>
              <Text style={[styles.fieldLbl, { color: theme.text2 }]}>补充备注（仅本地保留）</Text>
              <TextInput
                style={[
                  styles.textAreaSm,
                  { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 },
                ]}
                value={editNotes}
                onChangeText={setEditNotes}
                placeholder="给智能体或自己的补充说明"
                placeholderTextColor={theme.text3}
                multiline
                textAlignVertical="top"
              />
            </View>
            <View style={{ gap: 5 }}>
              <Text style={[styles.fieldLbl, { color: theme.text2 }]}>开始时间</Text>
              <TextInput
                style={[styles.textInput, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
                value={editStartAt}
                onChangeText={setEditStartAt}
                placeholder="YYYY-MM-DD（可选）"
                placeholderTextColor={theme.text3}
              />
            </View>
            <GlassButton
              theme={theme}
              variant="primary"
              size="sm"
              label={saving ? '保存中…' : '保存修改'}
              disabled={!online || saving || !editTitle.trim()}
              onPress={async () => {
                await onSavePatch({
                  title: editTitle.trim(),
                  description: editDesc,
                  extraNotes: editNotes,
                  startAt: editStartAt.trim(),
                });
                onClose();
              }}
            />
          </View>
        )}

        {mode === 'more' && (
          <View style={{ gap: 8 }}>
            <ActionRow
              theme={theme}
              icon="chatbox-ellipses-outline"
              label="钉钉回复"
              accent
              disabled={!online}
              onPress={() => {
                onClose();
                onOpenDingTalkReply();
              }}
            />
            {aiSplitEnabled && task.st !== 'running' && onOpenSplit && (
              <ActionRow
                theme={theme}
                icon="sparkles-outline"
                label="AI 智能拆单"
                disabled={!online}
                onPress={() => {
                  onClose();
                  onOpenSplit();
                }}
              />
            )}
            {task.st !== 'done' && task.st !== 'running' && onCloseTask && (
              <ActionRow
                theme={theme}
                icon="checkmark-done-outline"
                label="标记完成"
                disabled={!online || saving}
                onPress={() => {
                  Alert.alert('确认标记完成', '将此任务移入「已完成」列表？', [
                    { text: '取消', style: 'cancel' },
                    {
                      text: '标记完成',
                      onPress: () => {
                        onClose();
                        onCloseTask();
                      },
                    },
                  ]);
                }}
              />
            )}
            <ActionRow
              theme={theme}
              icon="create-outline"
              label="编辑标题与描述"
              disabled={!online}
              onPress={() => onSwitchMode('edit')}
            />
            <ActionRow
              theme={theme}
              icon={task.pinned ? 'pin' : 'pin-outline'}
              label={task.pinned ? '取消置顶' : '置顶任务'}
              disabled={!online || saving}
              onPress={async () => {
                await onTogglePin();
                onClose();
              }}
            />
            <ActionRow
              theme={theme}
              icon={task.st === 'shelved' ? 'sunny-outline' : 'moon-outline'}
              label={task.st === 'shelved' ? '恢复搁置' : '暂时搁置'}
              disabled={!online || saving}
              onPress={async () => {
                await onToggleShelve();
                onClose();
              }}
            />
            {(task.st === 'done' || task.st === 'cancelled') && (
              <ActionRow
                theme={theme}
                icon="refresh-circle-outline"
                label="重新打开任务"
                disabled={!online || saving}
                onPress={async () => {
                  await onReopenTask();
                  onClose();
                }}
              />
            )}
            {task.sourceUrl ? (
              <ActionRow
                theme={theme}
                icon="open-outline"
                label="在浏览器中打开原单"
                onPress={() => {
                  onClose();
                  void Linking.openURL(task.sourceUrl!).catch(() => {});
                }}
              />
            ) : null}
            <ActionRow
              theme={theme}
              icon="sync-outline"
              label="刷新来源状态与评论"
              disabled={!online || loadingMeta}
              onPress={async () => {
                await onRefreshMeta();
                onClose();
              }}
            />
            <ActionRow
              theme={theme}
              icon="archive-outline"
              label="归档任务"
              danger
              disabled={!online || saving}
              onPress={() => {
                Alert.alert('确认归档', '归档后该任务将从待办列表隐藏，确定继续吗？', [
                  { text: '取消', style: 'cancel' },
                  {
                    text: '归档',
                    style: 'destructive',
                    onPress: () => {
                      onClose();
                      void onArchiveTask();
                    },
                  },
                ]);
              }}
            />
          </View>
        )}
      </ScrollView>
    </BottomSheet>
  );
}

function ActionRow({
  theme,
  icon,
  label,
  accent,
  danger,
  disabled,
  onPress,
}: {
  theme: ThemePalette;
  icon: keyof typeof Ionicons.glyphMap;
  label: string;
  accent?: boolean;
  danger?: boolean;
  disabled?: boolean;
  onPress: () => void;
}) {
  const fg = danger ? theme.err : accent ? theme.accent : theme.text1;
  const bg = danger ? theme.errSoft : accent ? theme.accentSoft : theme.sub;
  const border = danger ? theme.errBorder : accent ? theme.accentBorder : theme.border;
  return (
    <Pressable
      disabled={disabled}
      onPress={onPress}
      style={[
        styles.optRow,
        {
          backgroundColor: bg,
          borderColor: border,
          opacity: disabled ? 0.5 : 1,
        },
      ]}
    >
      <Ionicons name={icon} size={18} color={fg} />
      <Text style={{ flex: 1, color: fg, fontSize: 14, fontWeight: '600' }}>{label}</Text>
      <Ionicons name="chevron-forward" size={16} color={theme.text3} />
    </Pressable>
  );
}

const styles = StyleSheet.create({
  scrollBody: { gap: 12, paddingBottom: 14 },
  searchBox: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    borderWidth: 1,
    borderRadius: RADIUS.md,
    paddingHorizontal: 11,
    height: 40,
  },
  searchInput: { flex: 1, fontSize: 13.5, paddingVertical: 0 },
  loadingRow: { flexDirection: 'row', alignItems: 'center', gap: 8, paddingVertical: 8 },
  emptyBox: { alignItems: 'center', gap: 10, paddingVertical: 14 },
  optRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 10,
    borderWidth: 1,
    borderRadius: RADIUS.md,
    paddingHorizontal: 12,
    paddingVertical: 11,
  },
  avatarDot: {
    width: 28,
    height: 28,
    borderRadius: 14,
    alignItems: 'center',
    justifyContent: 'center',
  },
  prioDot: { width: 9, height: 9, borderRadius: 4.5 },
  chipGrid: { flexDirection: 'row', flexWrap: 'wrap', gap: 8 },
  presetChip: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    borderWidth: 1,
    borderRadius: RADIUS.pill,
    paddingHorizontal: 12,
    paddingVertical: 7,
  },
  tagChipRemovable: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    borderWidth: 1,
    borderRadius: RADIUS.pill,
    paddingHorizontal: 11,
    paddingVertical: 6,
  },
  tagInputRow: { flexDirection: 'row', alignItems: 'center', gap: 8 },
  fieldLbl: { fontSize: 12.5, fontWeight: '600' },
  textInput: {
    borderWidth: 1,
    borderRadius: RADIUS.md,
    paddingHorizontal: 12,
    height: 40,
    fontSize: 13.5,
  },
  textArea: {
    borderWidth: 1,
    borderRadius: RADIUS.md,
    paddingHorizontal: 12,
    paddingVertical: 10,
    minHeight: 110,
    fontSize: 13.5,
  },
  textAreaSm: {
    borderWidth: 1,
    borderRadius: RADIUS.md,
    paddingHorizontal: 12,
    paddingVertical: 10,
    minHeight: 72,
    fontSize: 13.5,
  },
  btnRow: { flexDirection: 'row', gap: 8 },
  progressHead: { flexDirection: 'row', alignItems: 'baseline', justifyContent: 'space-between' },
  progressTrack: { height: 8, borderRadius: 4, overflow: 'hidden' },
  progressFill: { height: '100%', borderRadius: 4 },
  mdEditorCard: { borderWidth: 1, borderRadius: RADIUS.md, overflow: 'hidden' },
  mdToolbar: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    paddingHorizontal: 8,
    paddingVertical: 5,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  mdTabs: { flexDirection: 'row', borderWidth: 1, borderRadius: 7, padding: 2, gap: 2 },
  mdTab: { paddingHorizontal: 9, paddingVertical: 3, borderRadius: 5 },
  mdTools: { flexDirection: 'row', alignItems: 'center', gap: 2 },
  mdToolBtn: { minWidth: 26, height: 26, paddingHorizontal: 5, borderRadius: 6, alignItems: 'center', justifyContent: 'center' },
  mdTextArea: { paddingHorizontal: 12, paddingVertical: 10, minHeight: 140, maxHeight: 240, fontSize: 13.5, lineHeight: 20 },
  mdPreviewBox: { paddingHorizontal: 12, paddingVertical: 10, minHeight: 140 },
  dpCard: { borderWidth: 1, borderRadius: RADIUS.md, padding: 10 },
  dpHd: { flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between', marginBottom: 8 },
  dpNavGroup: { flexDirection: 'row', alignItems: 'center', borderRadius: 7, borderWidth: StyleSheet.hairlineWidth, padding: 2 },
  dpNavBtn: { paddingHorizontal: 5, paddingVertical: 2 },
  dpTodayBtn: { paddingHorizontal: 7, paddingVertical: 2 },
  dpWeekRow: { flexDirection: 'row', marginBottom: 4 },
  dpWeekTxt: { flex: 1, textAlign: 'center', fontSize: 11, fontWeight: '600' },
  dpGrid: { flexDirection: 'row', flexWrap: 'wrap' },
  dpCell: { width: '14.285%', height: 32, borderRadius: 7, alignItems: 'center', justifyContent: 'center' },
  dpMonthGrid: { flexDirection: 'row', flexWrap: 'wrap', gap: 6 },
  dpMonthCell: { width: '23%', height: 30, borderRadius: 7, alignItems: 'center', justifyContent: 'center' },
});
