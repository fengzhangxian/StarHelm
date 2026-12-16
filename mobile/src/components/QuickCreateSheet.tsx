import React, { useState } from 'react';
import { Image, Pressable, StyleSheet, Text, TextInput, View } from 'react-native';
import { Ionicons } from '@expo/vector-icons';
import { BottomSheet } from './BottomSheet';
import { pickCompressedScreenshot, type PickedImageAttachment } from '../utils/media';
import { parseLocalQuickInput } from '../widget/widgetSync';
import type { ThemePalette } from '../theme';

export interface QuickCreatePayload {
  title: string;
  description: string;
  due: string;
  priority: number;
  image: PickedImageAttachment | null;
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

export function QuickCreateSheet({
  visible,
  theme,
  submitting,
  connected = true,
  canDispatch = false,
  onClose,
  onCreate,
  onAiParse,
}: QuickCreateSheetProps) {
  const [title, setTitle] = useState('');
  const [desc, setDesc] = useState('');
  const [duePreset, setDuePreset] = useState<'today' | 'tomorrow' | 'none'>('today');
  const [customDue, setCustomDue] = useState('');
  const [priority, setPriority] = useState<number>(0);
  const [prioManuallySet, setPrioManuallySet] = useState(false);
  const [image, setImage] = useState<PickedImageAttachment | null>(null);
  const [aiBusy, setAiBusy] = useState(false);
  const [aiNote, setAiNote] = useState('');
  const [err, setErr] = useState('');

  const handlePick = async () => {
    setErr('');
    try {
      const picked = await pickCompressedScreenshot();
      if (picked) setImage(picked);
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
        const res = await onAiParse(raw, Boolean(image));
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
      const local = parseLocalQuickInput(title || raw, duePreset, priority, {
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
    setDuePreset('today');
    setCustomDue('');
    setPriority(0);
    setPrioManuallySet(false);
    setImage(null);
    setAiNote('');
    setErr('');
    onClose();
  };

  const handleSave = async (dispatchAfter = false) => {
    if (!title.trim() || submitting) return;
    setErr('');
    try {
      const parsed = parseLocalQuickInput(title.trim(), duePreset, priority, {
        respectExplicitPriority: prioManuallySet,
      });
      await onCreate({
        title: parsed.title,
        description: desc.trim(),
        due: customDue || parsed.due,
        priority: parsed.priority,
        image: connected ? image : null,
        dispatchAfter,
      });
      resetAndClose();
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    }
  };

  const canSubmit = Boolean(title.trim()) && !submitting;

  return (
    <BottomSheet visible={visible} title="快录待办" theme={theme} onClose={onClose}>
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
          placeholder="准备做什么？（支持输入「明天 15:00」「!!」）"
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

      <TextInput
        style={[styles.ta, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
        value={desc}
        onChangeText={setDesc}
        placeholder="描述、背景或验收要点（可选）"
        placeholderTextColor={theme.text3}
        multiline
      />

      <View style={styles.metaBar}>
        <View style={styles.chipRow}>
          {([
            ['today', '今天'],
            ['tomorrow', '明天'],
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
                }}
              >
                <Text style={{ color: active ? theme.accent : theme.text2, fontSize: 12, fontWeight: active ? '600' : '400' }}>
                  {label}
                </Text>
              </Pressable>
            );
          })}
          {customDue ? (
            <Pressable
              style={[styles.chip, { backgroundColor: theme.accent + '22', borderColor: theme.accent + '66' }]}
              onPress={() => setCustomDue('')}
            >
              <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '600' }}>{customDue} ×</Text>
            </Pressable>
          ) : null}
        </View>

        <View style={styles.prioRow}>
          {PRIO_ITEMS.map(item => {
            const active = priority === item.val;
            return (
              <Pressable
                key={item.val}
                style={[
                  styles.prioSquare,
                  {
                    borderColor: item.color,
                    backgroundColor: active ? item.color : 'transparent',
                  },
                ]}
                onPress={() => {
                  setPriority(item.val);
                  setPrioManuallySet(true);
                }}
                hitSlop={8}
                accessibilityLabel={`优先级 ${item.label}`}
              />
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
              {image ? '更换截图' : '附带截图'}
            </Text>
          </Pressable>
          {image && (
            <View style={styles.thumbWrap}>
              <Image source={{ uri: image.uri }} style={styles.thumb} />
              <Pressable onPress={() => setImage(null)}>
                <Text style={{ color: theme.err, fontSize: 12 }}>移除</Text>
              </Pressable>
            </View>
          )}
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
  ta: {
    borderWidth: 1,
    borderRadius: 10,
    paddingHorizontal: 12,
    paddingVertical: 9,
    minHeight: 74,
    maxHeight: 140,
    fontSize: 13.5,
    lineHeight: 20,
    marginBottom: 10,
    textAlignVertical: 'top',
  },
  metaBar: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 8,
    marginBottom: 10,
  },
  chipRow: {
    flexDirection: 'row',
    alignItems: 'center',
    flexWrap: 'wrap',
    gap: 6,
    flex: 1,
  },
  chip: {
    paddingHorizontal: 10,
    paddingVertical: 5,
    borderRadius: 7,
    borderWidth: 1,
  },
  prioRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
  },
  prioSquare: {
    width: 18,
    height: 18,
    borderRadius: 5,
    borderWidth: 2,
  },
  mediaRow: { flexDirection: 'row', alignItems: 'center', gap: 10, marginBottom: 12 },
  imgBtn: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 11,
    paddingVertical: 7,
    borderRadius: 9,
    borderWidth: 1,
  },
  thumbWrap: { flexDirection: 'row', alignItems: 'center', gap: 8 },
  thumb: { width: 34, height: 34, borderRadius: 6 },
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
