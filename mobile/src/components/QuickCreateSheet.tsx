import React, { useEffect, useMemo, useState } from 'react';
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
  const [title, setTitle] = useState('');
  const [desc, setDesc] = useState('');
  const [mdPreview, setMdPreview] = useState(false);
  const [duePreset, setDuePreset] = useState<'today' | 'tomorrow' | 'dayAfter' | 'none'>('today');
  const [customDue, setCustomDue] = useState('');
  const [datePickerOpen, setDatePickerOpen] = useState(false);
  const [dpYear, setDpYear] = useState(() => new Date().getFullYear());
  const [dpMonth, setDpMonth] = useState(() => new Date().getMonth());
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
    const gridStart = addDaysLocal(first, -startWd);
    return Array.from({ length: 42 }, (_, i) => {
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
    setDuePreset('today');
    setCustomDue('');
    setDatePickerOpen(false);
    setPriority(0);
    setPrioManuallySet(false);
    setImages([]);
    setAiNote('');
    setErr('');
    onClose();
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
      <ScrollView showsVerticalScrollIndicator={false} keyboardShouldPersistTaps="handled" style={{ maxHeight: 540 }}>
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

        {/* Markdown Write / Preview Switch */}
        <View style={styles.mdTabRow}>
          <Text style={{ color: theme.text3, fontSize: 11.5 }}>任务描述（支持 Markdown）</Text>
          <View style={[styles.mdTabs, { backgroundColor: theme.sub, borderColor: theme.border }]}>
            <Pressable
              style={[styles.mdTab, !mdPreview && { backgroundColor: theme.accent + '22' }]}
              onPress={() => setMdPreview(false)}
            >
              <Text style={{ color: !mdPreview ? theme.accent : theme.text3, fontSize: 11.5, fontWeight: !mdPreview ? '600' : '400' }}>
                编辑
              </Text>
            </Pressable>
            <Pressable
              style={[styles.mdTab, mdPreview && { backgroundColor: theme.accent + '22' }]}
              onPress={() => setMdPreview(true)}
            >
              <Text style={{ color: mdPreview ? theme.accent : theme.text3, fontSize: 11.5, fontWeight: mdPreview ? '600' : '400' }}>
                Markdown 预览
              </Text>
            </Pressable>
          </View>
        </View>

        {mdPreview ? (
          <View style={[styles.mdPreviewBox, { backgroundColor: theme.sub, borderColor: theme.border }]}>
            {desc.trim() ? (
              <MarkdownView content={desc} theme={theme} compact />
            ) : (
              <Text style={{ color: theme.text3, fontSize: 12.5 }}>暂无描述内容，切回「编辑」输入 Markdown</Text>
            )}
          </View>
        ) : (
          <TextInput
            style={[styles.ta, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
            value={desc}
            onChangeText={setDesc}
            placeholder="补充详细描述、排查背景、验收要点或 Markdown 列表/代码块（可选）"
            placeholderTextColor={theme.text3}
            multiline
          />
        )}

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
              const active = !customDue && duePreset === key;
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
              onPress={() => setDatePickerOpen(v => !v)}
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

        {/* Inline Mini Calendar Date Picker */}
        {datePickerOpen ? (
          <View style={[styles.dpCard, { backgroundColor: theme.sub, borderColor: theme.border }]}>
            <View style={styles.dpHd}>
              <Pressable
                onPress={() => {
                  if (dpMonth === 0) {
                    setDpYear(y => y - 1);
                    setDpMonth(11);
                  } else {
                    setDpMonth(m => m - 1);
                  }
                }}
                hitSlop={8}
              >
                <Ionicons name="chevron-back" size={16} color={theme.text2} />
              </Pressable>
              <Text style={{ color: theme.text1, fontSize: 13, fontWeight: '600' }}>
                {dpYear}年{dpMonth + 1}月
              </Text>
              <Pressable
                onPress={() => {
                  if (dpMonth === 11) {
                    setDpYear(y => y + 1);
                    setDpMonth(0);
                  } else {
                    setDpMonth(m => m + 1);
                  }
                }}
                hitSlop={8}
              >
                <Ionicons name="chevron-forward" size={16} color={theme.text2} />
              </Pressable>
            </View>
            <View style={styles.dpWeekRow}>
              {WEEKDAYS.map(w => (
                <Text key={w} style={[styles.dpWeekTxt, { color: theme.text3 }]}>
                  {w}
                </Text>
              ))}
            </View>
            <View style={styles.dpGrid}>
              {calendarDays.map(cell => {
                const isSel = customDue === cell.ymd;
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
                      setCustomDue(cell.ymd);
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

        <View style={styles.actionRow}>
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
      </ScrollView>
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
