import React, { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { Image, Keyboard, Pressable, ScrollView, StyleSheet, Text, TextInput, View } from 'react-native';
import { Ionicons } from '@expo/vector-icons';
import { BottomSheet } from './BottomSheet';
import { GlassButton } from './LiquidGlass';
import { LunarDatePicker } from './LunarDatePicker';
import { MarkdownView } from './MarkdownView';
import { usePreviewActions } from '../context/PreviewContext';
import { pickCompressedScreenshot, type PickedImageAttachment } from '../utils/media';
import { formatLocalYMD, parseLocalQuickInput } from '../widget/widgetSync';
import { recommendDispatchHost } from '../transport/spaceRouter';
import { formatPeerLoadLabel, resolvePeerHostName } from '../utils/dispatchHelpers';
import type { MobileSpacePeer } from '../types';
import { RADIUS, type ThemePalette } from '../theme';

export interface QuickCreatePayload {
  title: string;
  description: string;
  startAt?: string;
  due: string;
  priority: number;
  image: PickedImageAttachment | null;
  images?: PickedImageAttachment[];
  dispatchAfter?: boolean;
  targetHostId?: string;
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
  spacePeers?: MobileSpacePeer[];
  memberAliases?: Record<string, string> | null;
  presetDue?: string;
  onClose: () => void;
  onCreate: (payload: QuickCreatePayload) => Promise<void>;
  onAiParse?: (rawText: string, hasImage: boolean) => Promise<QuickCaptureAIResult | null>;
}

const PRIO_ITEMS = [
  { val: 0, label: '无', tone: 'muted' as const },
  { val: 1, label: '低', tone: 'accent' as const },
  { val: 3, label: '中', tone: 'warn' as const },
  { val: 5, label: '高', tone: 'err' as const },
] as const;

const EMPTY_PEERS: MobileSpacePeer[] = [];

export interface QuickCreatePeerFallbackResult {
  changed: boolean;
  nextHostId: string;
}

export function resolveQuickCreatePeerFallback(
  spacePeers: ReadonlyArray<MobileSpacePeer>,
  currentTargetHostId: string,
): QuickCreatePeerFallbackResult {
  const peers = Array.isArray(spacePeers) ? [...spacePeers] : [];
  if (peers.length === 0) {
    return currentTargetHostId
      ? { changed: true, nextHostId: '' }
      : { changed: false, nextHostId: '' };
  }
  if (currentTargetHostId) {
    const existingOnline = peers.find(p => p.hostId === currentTargetHostId && p.online);
    if (existingOnline) {
      return { changed: false, nextHostId: existingOnline.hostId };
    }
  }
  const rec = recommendDispatchHost(peers);
  const nextHostId = rec?.hostId || '';
  return {
    changed: nextHostId !== currentTargetHostId,
    nextHostId,
  };
}

export function resolveQuickCreateDue(
  customDue: string,
  parsedDue: string,
  fallbackDue: string,
): string {
  return customDue.trim() || parsedDue.trim() || fallbackDue.trim();
}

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
  spacePeers = EMPTY_PEERS,
  memberAliases = null,
  presetDue = '',
  onClose,
  onCreate,
  onAiParse,
}: QuickCreateSheetProps) {
  const scrollRef = useRef<ScrollView | null>(null);
  const { openImagePreview } = usePreviewActions();
  const [title, setTitle] = useState('');
  const [desc, setDesc] = useState('');
  const [mdPreview, setMdPreview] = useState(false);
  const [expanded, setExpanded] = useState(false);
  const [duePreset, setDuePreset] = useState<'today' | 'tomorrow' | 'dayAfter' | 'none'>('today');
  const [customStartAt, setCustomStartAt] = useState('');
  const [customDue, setCustomDue] = useState('');
  const [dpTime, setDpTime] = useState('');
  const [datePickerOpen, setDatePickerOpen] = useState(false);
  const [priority, setPriority] = useState<number>(0);
  const [prioManuallySet, setPrioManuallySet] = useState(false);
  const [images, setImages] = useState<PickedImageAttachment[]>([]);
  const [targetHostId, setTargetHostId] = useState('');
  const [aiBusy, setAiBusy] = useState(false);
  const [aiNote, setAiNote] = useState('');
  const [err, setErr] = useState('');
  const [keyboardVisible, setKeyboardVisible] = useState(false);

  const mountedRef = useRef(true);
  const openSeqRef = useRef(0);
  const submittingRef = useRef(false);
  const aiBusyRef = useRef(false);
  const wasVisibleRef = useRef(false);
  const targetHostIdRef = useRef(targetHostId);
  targetHostIdRef.current = targetHostId;

  useLayoutEffect(() => {
    mountedRef.current = true;
    const showSub = Keyboard.addListener('keyboardDidShow', () => {
      if (mountedRef.current) setKeyboardVisible(true);
    });
    const hideSub = Keyboard.addListener('keyboardDidHide', () => {
      if (mountedRef.current) setKeyboardVisible(false);
    });
    return () => {
      mountedRef.current = false;
      openSeqRef.current += 1;
      aiBusyRef.current = false;
      showSub.remove();
      hideSub.remove();
    };
  }, []);

  useEffect(() => {
    if (!visible) {
      if (wasVisibleRef.current) {
        openSeqRef.current += 1;
        aiBusyRef.current = false;
        setAiBusy(false);
      }
      wasVisibleRef.current = false;
      return;
    }
    if (wasVisibleRef.current) return;
    wasVisibleRef.current = true;
    openSeqRef.current += 1;
    aiBusyRef.current = false;
    setAiBusy(false);

    const initHostId =
      spacePeers.length > 0 ? recommendDispatchHost(spacePeers)?.hostId || '' : '';
    targetHostIdRef.current = initHostId;
    setTargetHostId(initHostId);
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
      setCustomStartAt('');
      setDpTime('');
      setErr('');
      setAiNote('');
    }
  }, [visible, presetDue]);

  useEffect(() => {
    if (!visible) return;
    const fallback = resolveQuickCreatePeerFallback(spacePeers, targetHostIdRef.current);
    if (!fallback.changed) return;
    targetHostIdRef.current = fallback.nextHostId;
    setTargetHostId(fallback.nextHostId);
  }, [visible, spacePeers]);

  const effectiveDueYmd = useMemo(() => {
    if (customDue) return customDue.slice(0, 10);
    if (duePreset === 'today') return formatLocalYMD(new Date());
    if (duePreset === 'tomorrow') return formatLocalYMD(addDaysLocal(new Date(), 1));
    if (duePreset === 'dayAfter') return formatLocalYMD(addDaysLocal(new Date(), 2));
    return '';
  }, [customDue, duePreset]);

  const dateChipText = useMemo(() => {
    const start = customStartAt.trim().slice(0, 10);
    const dueStr = customDue.trim();
    const dueYmd = dueStr ? dueStr.slice(0, 10) : effectiveDueYmd;
    if (start && dueYmd && start < dueYmd) {
      return `${start.slice(5)} ~ ${dueYmd.slice(5)}`;
    }
    if (dueStr) return dueStr;
    if (start) return `起 ${start.slice(5)}`;
    return '选日期';
  }, [customStartAt, customDue, effectiveDueYmd]);

  const handlePick = async () => {
    const seq = openSeqRef.current;
    setErr('');
    try {
      const picked = await pickCompressedScreenshot();
      if (!mountedRef.current || openSeqRef.current !== seq) return;
      if (picked) {
        setImages(prev => [...prev.slice(0, 7), picked]);
      }
    } catch (e) {
      if (!mountedRef.current || openSeqRef.current !== seq) return;
      setErr(e instanceof Error ? e.message : String(e));
    }
  };

  const handleAiParse = async () => {
    const raw = [title.trim(), desc.trim()].filter(Boolean).join('\n');
    if (!raw || aiBusy || (typeof aiBusyRef !== 'undefined' && aiBusyRef.current)) return;
    const seq = openSeqRef.current;
    if (typeof aiBusyRef !== 'undefined') aiBusyRef.current = true;
    setErr('');
    setAiBusy(true);
    setAiNote('AI 正在分析标题、时间与优先级…');
    const preLocalDue = parseLocalQuickInput(raw, 'none', 0, { stripTokens: false }).due;
    try {
      if (connected && onAiParse) {
        const res = await onAiParse(raw, images.length > 0);
        if (!mountedRef.current || openSeqRef.current !== seq) return;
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
      if (!mountedRef.current || openSeqRef.current !== seq) return;
      const local = parseLocalQuickInput(title || raw, duePreset, priority, {
        respectExplicitPriority: prioManuallySet,
      });
      setTitle(local.title);
      setPriority(local.priority);
      if (local.due) setCustomDue(local.due);
      setAiNote(connected ? '已按本地语义整理时间与优先级' : '离线模式：已按本地语义整理时间与优先级');
    } catch (e) {
      if (!mountedRef.current || openSeqRef.current !== seq) return;
      setAiNote('');
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      if (openSeqRef.current === seq) {
        if (typeof aiBusyRef !== 'undefined') aiBusyRef.current = false;
        if (mountedRef.current) {
          setAiBusy(false);
        }
      }
    }
  };

  const resetAndClose = () => {
    openSeqRef.current += 1;
    if (typeof aiBusyRef !== 'undefined') aiBusyRef.current = false;
    setAiBusy(false);
    setTitle('');
    setDesc('');
    setMdPreview(false);
    setExpanded(false);
    setDuePreset('today');
    setCustomStartAt('');
    setCustomDue('');
    setDpTime('');
    setDatePickerOpen(false);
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
    if (!title.trim() || submittingRef.current || submitting) return;
    const seq = typeof openSeqRef !== 'undefined' ? openSeqRef.current : 0;
    submittingRef.current = true;
    setErr('');
    try {
      const fallbackDue = duePreset === 'dayAfter' ? formatLocalYMD(addDaysLocal(new Date(), 2)) : '';
      const parsed = parseLocalQuickInput(title.trim(), duePreset, priority, {
        respectExplicitPriority: prioManuallySet,
      });
      await onCreate({
        title: parsed.title,
        description: desc.trim(),
        startAt: customStartAt.trim() || undefined,
        due: resolveQuickCreateDue(customDue, parsed.due, fallbackDue),
        priority: parsed.priority,
        image: images.length > 0 ? images[0] : null,
        images,
        dispatchAfter,
        targetHostId: dispatchAfter && targetHostId ? targetHostId : undefined,
      });
      if (mountedRef.current && (typeof openSeqRef === 'undefined' || openSeqRef.current === seq)) {
        resetAndClose();
      }
    } catch (e) {
      if (mountedRef.current && (typeof openSeqRef === 'undefined' || openSeqRef.current === seq)) {
        setErr(e instanceof Error ? e.message : String(e));
      }
    } finally {
      submittingRef.current = false;
    }
  };

  const canSubmit = Boolean(title.trim()) && !submitting;
  const compactEditor = (keyboardVisible || datePickerOpen) && !expanded;

  const handleCloseSheet = () => {
    Keyboard.dismiss();
    onClose();
  };

  return (
    <BottomSheet visible={visible} title="新建待办" theme={theme} onClose={handleCloseSheet}>
      <ScrollView
        ref={scrollRef}
        showsVerticalScrollIndicator={false}
        keyboardShouldPersistTaps="handled"
        style={[
          styles.scrollBody,
          { maxHeight: expanded ? 560 : keyboardVisible ? 300 : 500 },
        ]}
        contentContainerStyle={styles.scrollContent}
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
                  <Pressable style={styles.mdToolBtn} hitSlop={6} onPress={() => insertMdSnippet('h2')}>
                    <Text style={{ color: theme.text2, fontSize: 12, fontWeight: '700' }}>H</Text>
                  </Pressable>
                  <Pressable style={styles.mdToolBtn} hitSlop={6} onPress={() => insertMdSnippet('bold')}>
                    <Text style={{ color: theme.text2, fontSize: 12, fontWeight: '800' }}>B</Text>
                  </Pressable>
                  <Pressable style={styles.mdToolBtn} hitSlop={6} onPress={() => insertMdSnippet('code')}>
                    <Text style={{ color: theme.text2, fontSize: 11, fontWeight: '600' }}>{'</>'}</Text>
                  </Pressable>
                  <Pressable style={styles.mdToolBtn} hitSlop={6} onPress={() => insertMdSnippet('check')}>
                    <Ionicons name="checkbox-outline" size={14} color={theme.text2} />
                  </Pressable>
                </>
              )}
              <Pressable
                style={styles.mdToolBtn}
                hitSlop={6}
                onPress={() => setExpanded(v => !v)}
                accessibilityLabel={expanded ? '收起编辑框' : '放大编辑框'}
              >
                <Ionicons name={expanded ? 'contract-outline' : 'expand-outline'} size={14} color={theme.text2} />
              </Pressable>
            </View>
          </View>

          {mdPreview ? (
            <View style={[styles.mdPreviewInner, compactEditor && { minHeight: 58 }, expanded && { minHeight: 190 }]}>
              {desc.trim() ? (
                <MarkdownView content={desc} theme={theme} compact />
              ) : (
                <Text style={{ color: theme.text3, fontSize: 12.5 }}>暂无内容</Text>
              )}
            </View>
          ) : (
            <TextInput
              style={[
                styles.taInner,
                { color: theme.text1 },
                compactEditor && { minHeight: 58, maxHeight: 92 },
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
              const active = !customDue && !customStartAt && !datePickerOpen && duePreset === key;
              return (
                <Pressable
                  key={key}
                  hitSlop={6}
                  style={[
                    styles.chip,
                    {
                      backgroundColor: active ? theme.accentSoft : theme.sub,
                      borderColor: active ? theme.accentBorder : theme.border,
                    },
                  ]}
                  onPress={() => {
                    setCustomStartAt('');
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
              hitSlop={6}
              style={[
                styles.chip,
                {
                  backgroundColor: datePickerOpen || customDue || customStartAt ? theme.accentSoft : theme.sub,
                  borderColor: datePickerOpen || customDue || customStartAt ? theme.accentBorder : theme.border,
                },
              ]}
              onPress={() => {
                setDatePickerOpen(v => {
                  const next = !v;
                  if (next) {
                    Keyboard.dismiss();
                    setTimeout(() => scrollRef.current?.scrollTo({ y: 150, animated: true }), 120);
                  }
                  return next;
                });
              }}
            >
              <Ionicons name="calendar-outline" size={12} color={datePickerOpen || customDue || customStartAt ? theme.accent : theme.text2} />
              <Text style={{ color: datePickerOpen || customDue || customStartAt ? theme.accent : theme.text2, fontSize: 12, fontWeight: customDue || customStartAt ? '600' : '400' }}>
                {dateChipText}
              </Text>
            </Pressable>
            {customDue || customStartAt ? (
              <Pressable
                onPress={() => {
                  setCustomStartAt('');
                  setCustomDue('');
                }}
                hitSlop={6}
              >
                <Ionicons name="close-circle" size={16} color={theme.text3} />
              </Pressable>
            ) : null}
          </View>
        </View>

        {/* Inline Lunar + Holiday + Multi-Day Range Date Picker */}
        {datePickerOpen ? (
          <View style={styles.dpWrap}>
            <LunarDatePicker
              theme={theme}
              startYmd={customStartAt}
              dueYmd={customDue || effectiveDueYmd}
              enableRange
              onChangeStartYmd={ymd => {
                setCustomStartAt(ymd);
                if (ymd && !customDue && effectiveDueYmd) {
                  setCustomDue(composeDueWithTime(effectiveDueYmd, dpTime));
                }
              }}
              onChangeDueYmd={ymd => {
                if (!ymd) {
                  setCustomDue('');
                  setDuePreset('none');
                } else {
                  setCustomDue(composeDueWithTime(ymd, dpTime));
                }
              }}
            />
            <View style={[styles.dpTimeRow, { backgroundColor: theme.sub, borderColor: theme.border }]}>
              <Ionicons name="time-outline" size={14} color={theme.text3} />
              <Text style={{ color: theme.text3, fontSize: 11.5 }}>截止时间</Text>
              <TextInput
                style={[styles.dpTimeInput, { backgroundColor: theme.bg, borderColor: theme.border, color: theme.text1 }]}
                value={dpTime}
                onChangeText={t => {
                  setDpTime(t);
                  const base = customDue || effectiveDueYmd;
                  if (base) setCustomDue(composeDueWithTime(base, t));
                }}
                placeholder="HH:mm 如 18:00"
                placeholderTextColor={theme.text3}
                maxLength={5}
              />
              <Pressable
                onPress={() => setDatePickerOpen(false)}
                style={[styles.dpDoneBtn, { backgroundColor: theme.accentSoft }]}
              >
                <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '700' }}>收起</Text>
              </Pressable>
            </View>
          </View>
        ) : null}

        {/* Labeled Priority Pills */}
        <View style={styles.fieldRow}>
          <Text style={[styles.fieldLbl, { color: theme.text3 }]}>优先级</Text>
          <View style={styles.chipRow}>
            {PRIO_ITEMS.map(item => {
              const active = priority === item.val;
              const toneColor =
                item.tone === 'err'
                  ? theme.err
                  : item.tone === 'warn'
                    ? theme.warn
                    : item.tone === 'accent'
                      ? theme.accent
                      : theme.text3;
              const toneSoft =
                item.tone === 'err'
                  ? theme.errSoft
                  : item.tone === 'warn'
                    ? theme.warnSoft
                    : item.tone === 'accent'
                      ? theme.accentSoft
                      : theme.mode === 'dark'
                        ? 'rgba(255, 255, 255, 0.11)'
                        : 'rgba(15, 23, 42, 0.08)';
              return (
                <Pressable
                  key={item.val}
                  hitSlop={6}
                  style={[
                    styles.prioPill,
                    {
                      backgroundColor: active ? toneSoft : theme.sub,
                      borderColor: active ? toneColor : theme.border,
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
                      { borderColor: toneColor, backgroundColor: active ? toneColor : 'transparent' },
                    ]}
                  />
                  <Text style={{ color: active ? toneColor : theme.text2, fontSize: 12, fontWeight: active ? '600' : '400' }}>
                    {item.label}
                  </Text>
                </Pressable>
              );
            })}
          </View>
        </View>

        {aiNote ? <Text style={{ color: theme.accent, fontSize: 12, marginBottom: 8 }}>{aiNote}</Text> : null}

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
              <Pressable
                accessibilityLabel={`预览截图 ${img.name}`}
                onPress={() => openImagePreview(img.uri, { title: img.name })}
              >
                <Image source={{ uri: img.uri }} style={styles.thumb} />
              </Pressable>
              <Pressable
                accessibilityLabel="移除截图"
                style={styles.thumbRm}
                onPress={() => setImages(prev => prev.filter((_, i) => i !== idx))}
                hitSlop={6}
              >
                <Ionicons name="close-circle" size={15} color={theme.err} />
              </Pressable>
            </View>
          ))}
        </View>

        {err ? <Text style={{ color: theme.err, fontSize: 12, marginBottom: 8 }}>{err}</Text> : null}
      </ScrollView>

      {/* Pinned Footer: Subtle top divider + Execution Host Picker + Sticky Action CTAs */}
      <View style={[styles.pinnedFooter, { borderTopColor: theme.border }]}>
        {canDispatch && spacePeers.length > 1 ? (
          <View style={styles.hostBar}>
            <Text style={[styles.hostBarLbl, { color: theme.text3 }]}>执行电脑</Text>
            <ScrollView
              horizontal
              showsHorizontalScrollIndicator={false}
              keyboardShouldPersistTaps="handled"
              contentContainerStyle={styles.hostChipsRow}
            >
              {spacePeers.map(peer => {
                const active = peer.online && peer.hostId === targetHostId;
                const loadTxt = formatPeerLoadLabel(peer);
                return (
                  <Pressable
                    key={peer.hostId}
                    disabled={!peer.online}
                    style={[
                      styles.hostChip,
                      {
                        backgroundColor: active ? theme.accentSoft : theme.sub,
                        borderColor: active ? theme.accentBorder : theme.border,
                        opacity: peer.online ? 1 : 0.55,
                      },
                    ]}
                    onPress={() => {
                      if (!peer.online) return;
                      targetHostIdRef.current = peer.hostId;
                      setTargetHostId(peer.hostId);
                    }}
                  >
                    <View
                      style={[
                        styles.hostDot,
                        { backgroundColor: peer.online ? theme.ok : theme.text3 },
                      ]}
                    />
                    <Text
                      style={{
                        color: active ? theme.accent : peer.online ? theme.text1 : theme.text3,
                        fontSize: 11.5,
                        fontWeight: active ? '700' : '500',
                        maxWidth: 110,
                      }}
                      numberOfLines={1}
                    >
                      {resolvePeerHostName(peer.hostId, spacePeers, peer.hostName, memberAliases)}
                    </Text>
                    <Text
                      style={{
                        color: active ? theme.accent : theme.text3,
                        fontSize: 10.5,
                      }}
                    >
                      {loadTxt}
                    </Text>
                  </Pressable>
                );
              })}
            </ScrollView>
          </View>
        ) : null}

        <View style={styles.actionRow}>
          {canDispatch ? (
            <GlassButton
              theme={theme}
              variant="glass"
              size="md"
              icon="flash-outline"
              label="保存并派给 AI"
              disabled={!canSubmit}
              onPress={() => void handleSave(true)}
              style={{ flex: 1 }}
            />
          ) : null}
          <GlassButton
            theme={theme}
            variant="primary"
            size="md"
            label={submitting ? '保存中…' : connected ? '保存待办' : '离线暂存'}
            disabled={!canSubmit}
            onPress={() => void handleSave(false)}
            style={{ flex: 1 }}
          />
        </View>
      </View>
    </BottomSheet>
  );
}

const styles = StyleSheet.create({
  scrollBody: { flexShrink: 1 },
  scrollContent: { paddingBottom: 20 },
  offlinePill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 10,
    paddingVertical: 7,
    borderRadius: 9,
    borderWidth: StyleSheet.hairlineWidth,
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
    borderWidth: StyleSheet.hairlineWidth,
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
    borderWidth: StyleSheet.hairlineWidth,
  },
  mdEditorCard: {
    borderWidth: StyleSheet.hairlineWidth,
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
  dpWrap: {
    gap: 6,
    marginBottom: 10,
  },
  dpTimeRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 10,
    paddingVertical: 7,
    borderRadius: 10,
    borderWidth: StyleSheet.hairlineWidth,
  },
  dpTimeInput: {
    flex: 1,
    height: 30,
    borderRadius: 7,
    borderWidth: StyleSheet.hairlineWidth,
    paddingHorizontal: 8,
    fontSize: 12,
    paddingVertical: 0,
  },
  dpDoneBtn: {
    paddingHorizontal: 10,
    paddingVertical: 5,
    borderRadius: 7,
  },
  mdTabs: {
    flexDirection: 'row',
    borderRadius: 8,
    borderWidth: StyleSheet.hairlineWidth,
    padding: 2,
    gap: 2,
  },
  mdTab: {
    paddingHorizontal: 8,
    paddingVertical: 3,
    borderRadius: 6,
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
    paddingHorizontal: 11,
    paddingVertical: 6,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  prioPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    paddingHorizontal: 11,
    paddingVertical: 6,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  prioDot: {
    width: 8,
    height: 8,
    borderRadius: 4,
    borderWidth: 1.8,
  },
  mediaRow: { flexDirection: 'row', alignItems: 'center', flexWrap: 'wrap', gap: 8, marginBottom: 12 },
  imgBtn: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 11,
    paddingVertical: 7,
    borderRadius: 9,
    borderWidth: StyleSheet.hairlineWidth,
  },
  thumbWrap: { position: 'relative' },
  thumb: { width: 38, height: 38, borderRadius: 6 },
  thumbRm: { position: 'absolute', top: -5, right: -5 },
  pinnedFooter: {
    borderTopWidth: StyleSheet.hairlineWidth,
    paddingTop: 10,
    marginTop: 4,
    gap: 8,
  },
  hostBar: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
  },
  hostBarLbl: {
    fontSize: 11.5,
    fontWeight: '600',
  },
  hostChipsRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingRight: 4,
  },
  hostChip: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    paddingHorizontal: 9,
    paddingVertical: 5,
    borderRadius: 999,
    borderWidth: StyleSheet.hairlineWidth,
  },
  hostDot: {
    width: 6,
    height: 6,
    borderRadius: 3,
  },
  actionRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    marginBottom: 4,
  },
});
