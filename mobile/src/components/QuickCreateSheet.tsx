import React, { useEffect, useMemo, useRef, useState } from 'react';
import { Image, Pressable, ScrollView, StyleSheet, Text, TextInput, View } from 'react-native';
import { Ionicons } from '@expo/vector-icons';
import { BottomSheet } from './BottomSheet';
import { MarkdownView } from './MarkdownView';
import { pickCompressedScreenshot, type PickedImageAttachment } from '../utils/media';
import { formatLocalYMD, parseLocalQuickInput } from '../widget/widgetSync';
import type { ThemePalette } from '../theme';

export interface QuickCreatePayload {
  title: string;
  description: string;
  due: string;
  priority: number;
  image: PickedImageAttachment | null;
  images?: PickedImageAttachment[];
  dispatchAfter?: boolean;
}

export interface QuickCaptureAIResult {
  title?: string;
  description?: string;
  due?: string;
  priority?: number;
  engine?: string;
}

interface QuickCreateSheetProps {
  visible: boolean;
  theme: ThemePalette;
  submitting: boolean;
  connected?: boolean;
  canDispatch?: boolean;
  presetDue?: string;
  onClose: () => void;
  onCreate: (payload: QuickCreatePayload) => Promise<void>;
  onAiParse?: (rawText: string, hasImage: boolean) => Promise<QuickCaptureAIResult | null>;
}

const PRIO_ITEMS = [
  { val: 0, label: '无', color: '#8E95A4' },
  { val: 1, label: '低', color: '#4C8DFF' },
  { val: 3, label: '中', color: '#E3A018' },
  { val: 5, label: '高', color: '#E5534B' },
] as const;

const WEEKDAYS = ['一', '二', '三', '四', '五', '六', '日'];

function addDaysLocal(d: Date, delta: number): Date {
  const n = new Date(d.getFullYear(), d.getMonth(), d.getDate(), 0, 0, 0, 0);
  n.setDate(n.getDate() + delta);
  return n;
}

export function QuickCreateSheet({
  visible,
  theme,
  submitting,
  connected = true,
  canDispatch = false,
  presetDue = '',
  onClose,
  onCreate,
  onAiParse,
}: QuickCreateSheetProps) {
  const scrollRef = useRef<ScrollView | null>(null);
  const [title, setTitle] = useState('');
  const [desc, setDesc] = useState('');
  const [mdPreview, setMdPreview] = useState(false);
  const [expanded, setExpanded] = useState(false);
  const [duePreset, setDuePreset] = useState<'today' | 'tomorrow' | 'dayAfter' | 'none'>('today');
  const [customDue, setCustomDue] = useState('');
  const [dpTime, setDpTime] = useState('');
  const [datePickerOpen, setDatePickerOpen] = useState(false);
  const [dpYear, setDpYear] = useState(() => new Date().getFullYear());
  const [dpMonth, setDpMonth] = useState(() => new Date().getMonth());
  const [dpYmMode, setDpYmMode] = useState(false);
  const [priority, setPriority] = useState<number>(0);
  const [prioManuallySet, setPrioManuallySet] = useState(false);
  const [images, setImages] = useState<PickedImageAttachment[]>([]);
  const [aiBusy, setAiBusy] = useState(false);
  const [aiNote, setAiNote] = useState('');
  const [err, setErr] = useState('');

  useEffect(() => {
    if (!visible) return;
    if (presetDue) {
      const todayYmd = formatLocalYMD(new Date());
      const tomYmd = formatLocalYMD(addDaysLocal(new Date(), 1));
      const afterYmd = formatLocalYMD(addDaysLocal(new Date(), 2));
      if (presetDue === todayYmd) {
        setDuePreset('today');
        setCustomDue('');
      } else if (presetDue === tomYmd) {
        setDuePreset('tomorrow');
        setCustomDue('');
      } else if (presetDue === afterYmd) {
        setDuePreset('dayAfter');
        setCustomDue('');
      } else {
        setCustomDue(presetDue);
      }
      const m = presetDue.match(/^(\d{4})-(\d{2})-(\d{2})/);
      if (m) {
        setDpYear(Number(m[1]));
        setDpMonth(Number(m[2]) - 1);
      }
    }
  }, [visible, presetDue]);

  const calendarDays = useMemo(() => {
    const first = new Date(dpYear, dpMonth, 1);
    const startWd = (first.getDay() + 6) % 7;
    const daysInMonth = new Date(dpYear, dpMonth + 1, 0).getDate();
    const total = startWd + daysInMonth > 35 ? 42 : 35;
    const gridStart = addDaysLocal(first, -startWd);
    return Array.from({ length: total }, (_, i) => {
      const d = addDaysLocal(gridStart, i);
      return {
        ymd: formatLocalYMD(d),
        day: d.getDate(),
        inMonth: d.getMonth() === dpMonth,
      };
    });
  }, [dpYear, dpMonth]);

  const todayYmd = formatLocalYMD(new Date());

  const handlePick = async () => {
    setErr('');
    try {
      const picked = await pickCompressedScreenshot();
      if (picked) {
        setImages(prev => [...prev.slice(0, 7), picked]);
      }
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    }
  };

  const handleAiParse = async () => {
    const raw = [title.trim(), desc.trim()].filter(Boolean).join('\n');
    if (!raw || aiBusy) return;
    setErr('');
    setAiBusy(true);
    setAiNote('AI 正在分析标题、时间与优先级…');
    const preLocalDue = parseLocalQuickInput(raw, 'none', 0, { stripTokens: false }).due;
    try {
      if (connected && onAiParse) {
        const res = await onAiParse(raw, images.length > 0);
        if (res) {
          if (res.title) setTitle(res.title);
          if (res.description) setDesc(res.description);
          if (typeof res.priority === 'number' && res.priority > 0) {
            setPriority(res.priority);
            setPrioManuallySet(true);
          }
          const resolvedDue = (res.due || '').trim() || preLocalDue;
          if (resolvedDue) setCustomDue(resolvedDue);
          setAiNote(
            resolvedDue
              ? `AI 已补全 · 截止 ${resolvedDue}${res.engine ? ` · ${res.engine}` : ''}`
              : `AI 已整理结构化内容${res.engine ? ` · ${res.engine}` : ''}`,
          );
          return;
        }
      }
      const mappedPreset = duePreset === 'dayAfter' ? 'none' : duePreset;
      const local = parseLocalQuickInput(title || raw, mappedPreset, priority, {
        respectExplicitPriority: prioManuallySet,
      });
      setTitle(local.title);
      setPriority(local.priority);
      if (local.due) setCustomDue(local.due);
      setAiNote(connected ? '已按本地语义整理时间与优先级' : '离线模式：已按本地语义整理时间与优先级');
    } catch (e) {
      setAiNote('');
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      setAiBusy(false);
    }
  };

  const resetAndClose = () => {
    setTitle('');
    setDesc('');
    setMdPreview(false);
    setExpanded(false);
    setDuePreset('today');
    setCustomDue('');
    setDpTime('');
    setDatePickerOpen(false);
    setDpYmMode(false);
    setPriority(0);
    setPrioManuallySet(false);
    setImages([]);
    setAiNote('');
    setErr('');
    onClose();
  };

  const insertMdSnippet = (kind: 'h2' | 'bold' | 'code' | 'check') => {
    const snippet =
      kind === 'h2'
        ? '\n## 小节标题\n'
        : kind === 'bold'
          ? '**加粗文字**'
          : kind === 'code'
            ? '\n```\n代码内容\n```\n'
            : '\n- [ ] 待办事项';
    setDesc(prev => (prev ? `${prev}${snippet}` : snippet.trimStart()));
  };

  const composeDueWithTime = (baseYmd: string, rawTime: string): string => {
    const ymd = baseYmd.trim().slice(0, 10);
    if (!ymd) return '';
    const m = rawTime.trim().match(/^(\d{1,2}):(\d{2})$/);
    if (m && Number(m[1]) <= 23 && Number(m[2]) <= 59) {
      return `${ymd} ${String(Number(m[1])).padStart(2, '0')}:${m[2]}`;
    }
    return ymd;
  };

  const handleSave = async (dispatchAfter = false) => {
    if (!title.trim() || submitting) return;
    setErr('');
    try {
      const fallbackDue = duePreset === 'dayAfter' ? formatLocalYMD(addDaysLocal(new Date(), 2)) : '';
      const mappedPreset = duePreset === 'dayAfter' ? 'none' : duePreset;
      const parsed = parseLocalQuickInput(title.trim(), mappedPreset, priority, {
        respectExplicitPriority: prioManuallySet,
      });
      await onCreate({
        title: parsed.title,
        description: desc.trim(),
        due: customDue || fallbackDue || parsed.due,
        priority: parsed.priority,
        image: connected && images.length > 0 ? images[0] : null,
        images: connected ? images : [],
        dispatchAfter,
      });
      resetAndClose();
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    }
  };

  const canSubmit = Boolean(title.trim()) && !submitting;

  return (
    <BottomSheet visible={visible} title="新建待办" theme={theme} onClose={onClose}>
      <ScrollView
        ref={scrollRef}
        showsVerticalScrollIndicator={false}
        keyboardShouldPersistTaps="handled"
        style={{ maxHeight: expanded ? 580 : 500 }}
      >
        {!connected ? (
          <View style={[styles.offlinePill, { backgroundColor: theme.warn + '20', borderColor: theme.warn + '44' }]}>
            <Ionicons name="cloud-offline-outline" size={14} color={theme.warn} />
            <Text style={{ color: theme.warn, fontSize: 12, flex: 1 }}>
              离线模式：将先暂存到本机，连回电脑后自动同步
            </Text>
          </View>
        ) : null}

        <View style={styles.titleRow}>
          <TextInput
            style={[styles.input, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
            value={title}
            onChangeText={t => {
              setTitle(t);
              if (aiNote) setAiNote('');
            }}
            placeholder="准备做什么？（支持「明天 15:00」「!!」）"
            placeholderTextColor={theme.text3}
            autoFocus={visible}
          />
          <Pressable
            style={[
              styles.aiBtn,
              {
                backgroundColor: theme.accent + '1E',
                borderColor: theme.accent + '48',
                opacity: title.trim() && !aiBusy ? 1 : 0.45,
              },
            ]}
            disabled={!title.trim() || aiBusy}
            onPress={handleAiParse}
          >
            <Ionicons name="sparkles-outline" size={14} color={theme.accent} />
            <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '600' }}>
              {aiBusy ? '分析中' : 'AI 补全'}
            </Text>
          </Pressable>
        </View>

        {/* Desktop-Aligned Single-Row Markdown Editor Card */}
        <View style={[styles.mdEditorCard, { backgroundColor: theme.sub, borderColor: theme.border }]}>
          <View style={[styles.mdToolbar, { borderBottomColor: theme.border }]}>
            <View style={[styles.mdTabs, { backgroundColor: theme.bg, borderColor: theme.border }]}>
              <Pressable
                style={[styles.mdTab, !mdPreview && { backgroundColor: theme.accent + '26' }]}
                onPress={() => setMdPreview(false)}
              >
                <Text style={{ color: !mdPreview ? theme.accent : theme.text3, fontSize: 11.5, fontWeight: !mdPreview ? '700' : '500' }}>
                  编辑
                </Text>
              </Pressable>
              <Pressable
                style={[styles.mdTab, mdPreview && { backgroundColor: theme.accent + '26' }]}
                onPress={() => setMdPreview(true)}
              >
                <Text style={{ color: mdPreview ? theme.accent : theme.text3, fontSize: 11.5, fontWeight: mdPreview ? '700' : '500' }}>
                  预览
                </Text>
              </Pressable>
            </View>
            <View style={styles.mdToolsRight}>
              {!mdPreview && (
                <>
                  <Pressable style={styles.mdToolBtn} onPress={() => insertMdSnippet('h2')}>
                    <Text style={{ color: theme.text2, fontSize: 12, fontWeight: '700' }}>H</Text>
                  </Pressable>
                  <Pressable style={styles.mdToolBtn} onPress={() => insertMdSnippet('bold')}>
                    <Text style={{ color: theme.text2, fontSize: 12, fontWeight: '800' }}>B</Text>
                  </Pressable>
                  <Pressable style={styles.mdToolBtn} onPress={() => insertMdSnippet('code')}>
                    <Text style={{ color: theme.text2, fontSize: 11, fontWeight: '600' }}>{'</>'}</Text>
                  </Pressable>
                  <Pressable style={styles.mdToolBtn} onPress={() => insertMdSnippet('check')}>
                    <Ionicons name="checkbox-outline" size={14} color={theme.text2} />
                  </Pressable>
                </>
              )}
              <Pressable
                style={styles.mdToolBtn}
                onPress={() => setExpanded(v => !v)}
                accessibilityLabel={expanded ? '收起编辑框' : '放大编辑框'}
              >
                <Ionicons name={expanded ? 'contract-outline' : 'expand-outline'} size={14} color={theme.text2} />
              </Pressable>
            </View>
          </View>

          {mdPreview ? (
            <View style={[styles.mdPreviewInner, datePickerOpen && { minHeight: 62 }, expanded && { minHeight: 190 }]}>
              {desc.trim() ? (
                <MarkdownView content={desc} theme={theme} compact />
              ) : (
                <Text style={{ color: theme.text3, fontSize: 12.5 }}>暂无描述内容，切回「编辑」输入 Markdown</Text>
              )}
            </View>
          ) : (
            <TextInput
              style={[
                styles.taInner,
                { color: theme.text1 },
                datePickerOpen && { minHeight: 62, maxHeight: 78 },
                expanded && { minHeight: 190, maxHeight: 280 },
              ]}
              value={desc}
              onChangeText={setDesc}
              placeholder="支持 Markdown 语法（标题、加粗、清单、代码块…）"
              placeholderTextColor={theme.text3}
              multiline
            />
          )}
        </View>

        {/* Date Row */}
        <View style={styles.fieldRow}>
          <Text style={[styles.fieldLbl, { color: theme.text3 }]}>日期</Text>
          <View style={styles.chipRow}>
            {([
              ['today', '今天'],
              ['tomorrow', '明天'],
              ['dayAfter', '后天'],
              ['none', '无日期'],
            ] as const).map(([key, label]) => {
              const active = !customDue && !datePickerOpen && duePreset === key;
              return (
                <Pressable
                  key={key}
                  style={[
                    styles.chip,
                    {
                      backgroundColor: active ? theme.accent + '22' : theme.sub,
                      borderColor: active ? theme.accent + '66' : theme.border,
                    },
                  ]}
                  onPress={() => {
                    setCustomDue('');
                    setDuePreset(key);
                    setDatePickerOpen(false);
                  }}
                >
                  <Text style={{ color: active ? theme.accent : theme.text2, fontSize: 12, fontWeight: active ? '600' : '400' }}>
                    {label}
                  </Text>
                </Pressable>
              );
            })}
            <Pressable
              style={[
                styles.chip,
                {
                  backgroundColor: datePickerOpen || customDue ? theme.accent + '22' : theme.sub,
                  borderColor: datePickerOpen || customDue ? theme.accent + '66' : theme.border,
                },
              ]}
              onPress={() => {
                setDatePickerOpen(v => {
                  const next = !v;
                  if (next) {
                    setTimeout(() => scrollRef.current?.scrollTo({ y: 90, animated: true }), 80);
                  }
                  return next;
                });
              }}
            >
              <Ionicons name="calendar-outline" size={12} color={datePickerOpen || customDue ? theme.accent : theme.text2} />
              <Text style={{ color: datePickerOpen || customDue ? theme.accent : theme.text2, fontSize: 12, fontWeight: customDue ? '600' : '400' }}>
                {customDue || '选日期'}
              </Text>
            </Pressable>
            {customDue ? (
              <Pressable onPress={() => setCustomDue('')} hitSlop={6}>
                <Ionicons name="close-circle" size={16} color={theme.text3} />
              </Pressable>
            ) : null}
          </View>
        </View>

        {/* Inline Mini Calendar Date & Time Picker with Symmetric Desktop-Aligned Header */}
        {datePickerOpen ? (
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
                  onPress={() => {
                    if (dpYmMode) {
                      setDpYear(y => y - 1);
                    } else if (dpMonth === 0) {
                      setDpYear(y => y - 1);
                      setDpMonth(11);
                    } else {
                      setDpMonth(m => m - 1);
                    }
                  }}
                  hitSlop={6}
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
                    setCustomDue(composeDueWithTime(formatLocalYMD(now), dpTime));
                  }}
                >
                  <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '600' }}>今天</Text>
                </Pressable>
                <Pressable
                  style={styles.dpNavBtn}
                  onPress={() => {
                    if (dpYmMode) {
                      setDpYear(y => y + 1);
                    } else if (dpMonth === 11) {
                      setDpYear(y => y + 1);
                      setDpMonth(0);
                    } else {
                      setDpMonth(m => m + 1);
                    }
                  }}
                  hitSlop={6}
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
                      style={[
                        styles.dpMonthCell,
                        { backgroundColor: active ? theme.accent : theme.bg },
                      ]}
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
                  {WEEKDAYS.map(w => (
                    <Text key={w} style={[styles.dpWeekTxt, { color: theme.text3 }]}>
                      {w}
                    </Text>
                  ))}
                </View>
                <View style={styles.dpGrid}>
                  {calendarDays.map(cell => {
                    const isSel = customDue.startsWith(cell.ymd);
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
                          setCustomDue(composeDueWithTime(cell.ymd, dpTime));
                          setDatePickerOpen(false);
                        }}
                      >
                        <Text
                          style={{
                            color: isSel ? '#fff' : cell.inMonth ? (isToday ? theme.accent : theme.text1) : theme.text3,
                            opacity: cell.inMonth ? 1 : 0.45,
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
            <View style={[styles.dpTimeRow, { borderTopColor: theme.border }]}>
              <Ionicons name="time-outline" size={14} color={theme.text3} />
              <Text style={{ color: theme.text3, fontSize: 11.5 }}>时间（可选）</Text>
              <TextInput
                style={[styles.dpTimeInput, { backgroundColor: theme.bg, borderColor: theme.border, color: theme.text1 }]}
                value={dpTime}
                onChangeText={t => {
                  setDpTime(t);
                  if (customDue) setCustomDue(composeDueWithTime(customDue, t));
                }}
                placeholder="HH:mm 如 18:00"
                placeholderTextColor={theme.text3}
                maxLength={5}
              />
            </View>
          </View>
        ) : null}

        {/* Labeled Priority Pills */}
        <View style={styles.fieldRow}>
          <Text style={[styles.fieldLbl, { color: theme.text3 }]}>优先级</Text>
          <View style={styles.chipRow}>
            {PRIO_ITEMS.map(item => {
              const active = priority === item.val;
              return (
                <Pressable
                  key={item.val}
                  style={[
                    styles.prioPill,
                    {
                      backgroundColor: active ? item.color + '24' : theme.sub,
                      borderColor: active ? item.color : theme.border,
                    },
                  ]}
                  onPress={() => {
                    setPriority(item.val);
                    setPrioManuallySet(true);
                  }}
                >
                  <View
                    style={[
                      styles.prioDot,
                      { borderColor: item.color, backgroundColor: active ? item.color : 'transparent' },
                    ]}
                  />
                  <Text style={{ color: active ? item.color : theme.text2, fontSize: 12, fontWeight: active ? '600' : '400' }}>
                    {item.label}
                  </Text>
                </Pressable>
              );
            })}
          </View>
        </View>

        {aiNote ? <Text style={{ color: theme.accent, fontSize: 12, marginBottom: 8 }}>{aiNote}</Text> : null}

        {connected ? (
          <View style={styles.mediaRow}>
            <Pressable
              style={[styles.imgBtn, { backgroundColor: theme.sub, borderColor: theme.border }]}
              onPress={handlePick}
            >
              <Ionicons name="image-outline" size={14} color={theme.text2} />
              <Text style={{ color: theme.text2, fontSize: 12.5, fontWeight: '500' }}>
                {images.length > 0 ? `继续添加截图 (${images.length})` : '附带截图/图片'}
              </Text>
            </Pressable>
            {images.map((img, idx) => (
              <View key={`${img.name}_${idx}`} style={styles.thumbWrap}>
                <Image source={{ uri: img.uri }} style={styles.thumb} />
                <Pressable
                  style={styles.thumbRm}
                  onPress={() => setImages(prev => prev.filter((_, i) => i !== idx))}
                  hitSlop={6}
                >
                  <Ionicons name="close-circle" size={15} color={theme.err} />
                </Pressable>
              </View>
            ))}
          </View>
        ) : null}

        {err ? <Text style={{ color: theme.err, fontSize: 12, marginBottom: 8 }}>{err}</Text> : null}
      </ScrollView>

      {/* Sticky Footer CTAs — ALWAYS visible even when inline datepicker is expanded */}
      <View style={[styles.actionRow, { borderTopColor: theme.border, borderTopWidth: StyleSheet.hairlineWidth, paddingTop: 10, marginTop: 4 }]}>
        {canDispatch ? (
          <Pressable
            style={[
              styles.dispatchBtn,
              {
                backgroundColor: canSubmit ? theme.accent + '1E' : theme.sub,
                borderColor: canSubmit ? theme.accent + '55' : theme.border,
              },
            ]}
            disabled={!canSubmit}
            onPress={() => void handleSave(true)}
          >
            <Ionicons name="flash-outline" size={15} color={canSubmit ? theme.accent : theme.text3} />
            <Text style={{ color: canSubmit ? theme.accent : theme.text3, fontSize: 14, fontWeight: '600' }}>
              保存并派给 AI
            </Text>
          </Pressable>
        ) : null}
        <Pressable
          style={[
            styles.submitBtn,
            {
              backgroundColor: canSubmit ? theme.accent : theme.sub,
              borderColor: canSubmit ? 'transparent' : theme.border,
            },
          ]}
          disabled={!canSubmit}
          onPress={() => void handleSave(false)}
        >
          <Text style={{ color: canSubmit ? theme.accentFg : theme.text3, fontSize: 14.5, fontWeight: '600' }}>
            {submitting ? '保存中…' : connected ? '保存待办' : '离线暂存'}
          </Text>
        </Pressable>
      </View>
    </BottomSheet>
  );
}

const styles = StyleSheet.create({
  offlinePill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 10,
    paddingVertical: 7,
    borderRadius: 9,
    borderWidth: 1,
    marginBottom: 10,
  },
  titleRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    marginBottom: 10,
  },
  input: {
    flex: 1,
    borderWidth: 1,
    borderRadius: 10,
    paddingHorizontal: 12,
    height: 44,
    fontSize: 14,
  },
  aiBtn: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    height: 44,
    paddingHorizontal: 11,
    borderRadius: 10,
    borderWidth: 1,
  },
  mdEditorCard: {
    borderWidth: 1,
    borderRadius: 10,
    overflow: 'hidden',
    marginBottom: 10,
  },
  mdToolbar: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    paddingHorizontal: 8,
    paddingVertical: 5,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  mdToolsRight: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 2,
  },
  mdToolBtn: {
    minWidth: 26,
    height: 26,
    paddingHorizontal: 5,
    borderRadius: 6,
    alignItems: 'center',
    justifyContent: 'center',
  },
  taInner: {
    paddingHorizontal: 12,
    paddingVertical: 9,
    minHeight: 104,
    maxHeight: 180,
    fontSize: 13.5,
    lineHeight: 20,
    textAlignVertical: 'top',
  },
  mdPreviewInner: {
    paddingHorizontal: 12,
    paddingVertical: 10,
    minHeight: 104,
  },
  dpMonthGrid: {
    flexDirection: 'row',
    flexWrap: 'wrap',
    gap: 6,
    marginBottom: 4,
  },
  dpMonthCell: {
    width: '23%',
    height: 30,
    borderRadius: 7,
    alignItems: 'center',
    justifyContent: 'center',
  },
  dpTimeRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    marginTop: 8,
    paddingTop: 8,
    borderTopWidth: StyleSheet.hairlineWidth,
  },
  dpTimeInput: {
    flex: 1,
    height: 30,
    borderRadius: 7,
    borderWidth: 1,
    paddingHorizontal: 8,
    fontSize: 12,
    paddingVertical: 0,
  },
  mdTabRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    marginBottom: 6,
  },
  mdTabs: {
    flexDirection: 'row',
    borderRadius: 8,
    borderWidth: 1,
    padding: 2,
    gap: 2,
  },
  mdTab: {
    paddingHorizontal: 8,
    paddingVertical: 3,
    borderRadius: 6,
  },
  ta: {
    borderWidth: 1,
    borderRadius: 10,
    paddingHorizontal: 12,
    paddingVertical: 9,
    minHeight: 96,
    maxHeight: 170,
    fontSize: 13.5,
    lineHeight: 20,
    marginBottom: 10,
    textAlignVertical: 'top',
  },
  mdPreviewBox: {
    borderWidth: 1,
    borderRadius: 10,
    paddingHorizontal: 12,
    paddingVertical: 10,
    minHeight: 96,
    marginBottom: 10,
  },
  fieldRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    marginBottom: 10,
  },
  fieldLbl: {
    width: 38,
    fontSize: 12,
  },
  chipRow: {
    flexDirection: 'row',
    alignItems: 'center',
    flexWrap: 'wrap',
    gap: 6,
    flex: 1,
  },
  chip: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 10,
    paddingVertical: 5,
    borderRadius: 7,
    borderWidth: 1,
  },
  prioPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    paddingHorizontal: 10,
    paddingVertical: 5,
    borderRadius: 7,
    borderWidth: 1,
  },
  prioDot: {
    width: 8,
    height: 8,
    borderRadius: 2.5,
    borderWidth: 1.8,
  },
  dpCard: {
    borderWidth: 1,
    borderRadius: 10,
    padding: 10,
    marginBottom: 10,
  },
  dpHd: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    marginBottom: 8,
  },
  dpNavGroup: {
    flexDirection: 'row',
    alignItems: 'center',
    borderRadius: 7,
    borderWidth: StyleSheet.hairlineWidth,
    padding: 2,
  },
  dpNavBtn: {
    paddingHorizontal: 5,
    paddingVertical: 2,
  },
  dpTodayBtn: {
    paddingHorizontal: 7,
    paddingVertical: 2,
  },
  dpWeekRow: {
    flexDirection: 'row',
    marginBottom: 4,
  },
  dpWeekTxt: {
    flex: 1,
    textAlign: 'center',
    fontSize: 11,
  },
  dpGrid: {
    flexDirection: 'row',
    flexWrap: 'wrap',
  },
  dpCell: {
    width: '14.285%',
    height: 32,
    borderRadius: 7,
    alignItems: 'center',
    justifyContent: 'center',
  },
  mediaRow: { flexDirection: 'row', alignItems: 'center', flexWrap: 'wrap', gap: 8, marginBottom: 12 },
  imgBtn: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 11,
    paddingVertical: 7,
    borderRadius: 9,
    borderWidth: 1,
  },
  thumbWrap: { position: 'relative' },
  thumb: { width: 38, height: 38, borderRadius: 6 },
  thumbRm: { position: 'absolute', top: -5, right: -5 },
  actionRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    marginBottom: 8,
  },
  dispatchBtn: {
    flex: 1,
    height: 45,
    borderRadius: 12,
    borderWidth: 1,
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 5,
  },
  submitBtn: {
    flex: 1,
    height: 45,
    borderRadius: 12,
    borderWidth: 1,
    alignItems: 'center',
    justifyContent: 'center',
  },
});
