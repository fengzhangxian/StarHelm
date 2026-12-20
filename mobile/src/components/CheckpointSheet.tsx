import React, { useEffect, useState } from 'react';
import {
  ActivityIndicator,
  Image,
  Platform,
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
import { InlineMarkdownText, MarkdownView } from './MarkdownView';
import { pickCompressedScreenshot, type PickedImageAttachment } from '../utils/media';
import { RADIUS, type ThemePalette } from '../theme';
import type { CheckpointAdvice, TaskCheckpoint } from '../types';

export interface CheckpointReplyPayload {
  checkpointId: string;
  options: string[];
  answer: string;
  attachments?: PickedImageAttachment[];
}

interface CheckpointSheetProps {
  visible: boolean;
  theme: ThemePalette;
  checkpoint: TaskCheckpoint | null;
  submitting: boolean;
  onClose: () => void;
  onRequestAdvice?: () => Promise<CheckpointAdvice | null>;
  onReply: (payload: CheckpointReplyPayload) => void;
}

const KIND_META: Record<string, { label: string; icon: keyof typeof Ionicons.glyphMap }> = {
  question: { label: '智能体询问', icon: 'help-circle-outline' },
  permission: { label: '权限确认', icon: 'shield-checkmark-outline' },
  high_risk: { label: '高风险操作', icon: 'warning-outline' },
  failure: { label: '异常待决策', icon: 'alert-circle-outline' },
};

export function CheckpointSheet({
  visible,
  theme,
  checkpoint,
  submitting,
  onClose,
  onRequestAdvice,
  onReply,
}: CheckpointSheetProps) {
  const [selectedOpts, setSelectedOpts] = useState<string[]>([]);
  const [customText, setCustomText] = useState('');
  const [pickedImg, setPickedImg] = useState<PickedImageAttachment | null>(null);
  const [advice, setAdvice] = useState<CheckpointAdvice | null>(null);
  const [loadingAdvice, setLoadingAdvice] = useState(false);
  const [adviceErr, setAdviceErr] = useState('');

  useEffect(() => {
    setSelectedOpts([]);
    setCustomText('');
    setPickedImg(null);
    setAdvice(null);
    setAdviceErr('');
  }, [checkpoint?.id, visible]);

  if (!checkpoint) return null;

  const isMulti = Boolean(checkpoint.multiSelect);
  const hasOptions = Array.isArray(checkpoint.options) && checkpoint.options.length > 0;
  const km = KIND_META[checkpoint.kind] || KIND_META.question;
  const isHighRisk = Boolean(checkpoint.highRisk || checkpoint.kind === 'high_risk');

  const toggleOption = (opt: string) => {
    Haptics.selectionAsync().catch(() => {});
    if (isMulti) {
      setSelectedOpts(prev => (prev.includes(opt) ? prev.filter(x => x !== opt) : [...prev, opt]));
    } else {
      // Single-select: tap to select (or tap again to deselect) so user can optionally add text/image or confirm directly
      setSelectedOpts(prev => (prev.includes(opt) ? [] : [opt]));
    }
  };

  const submitReply = (opts: string[], answer: string, approved: boolean) => {
    if (submitting) return;
    Haptics.notificationAsync(
      approved ? Haptics.NotificationFeedbackType.Success : Haptics.NotificationFeedbackType.Warning,
    ).catch(() => {});
    onReply({
      checkpointId: checkpoint.id,
      options: opts,
      answer: answer.trim(),
      attachments: pickedImg ? [pickedImg] : undefined,
    });
  };

  const askAdvisor = async () => {
    if (!onRequestAdvice || loadingAdvice) return;
    setLoadingAdvice(true);
    setAdviceErr('');
    try {
      const res = await onRequestAdvice();
      if (res) {
        setAdvice(res);
      } else {
        setAdviceErr('暂未获取到参谋建议');
      }
    } catch (e) {
      setAdviceErr(e instanceof Error ? e.message : String(e));
    } finally {
      setLoadingAdvice(false);
    }
  };

  const riskColor =
    advice?.riskLevel === 'high'
      ? theme.err
      : advice?.riskLevel === 'medium'
        ? theme.warn
        : theme.ok;
  const riskBg =
    advice?.riskLevel === 'high'
      ? theme.errSoft
      : advice?.riskLevel === 'medium'
        ? theme.warnSoft
        : theme.okSoft;
  const riskLabel =
    advice?.riskLevel === 'high'
      ? '高风险'
      : advice?.riskLevel === 'medium'
        ? '中风险'
        : '低风险';

  return (
    <BottomSheet
      visible={visible}
      title={checkpoint.title || km.label}
      theme={theme}
      onClose={onClose}
    >
      <ScrollView style={styles.scrollBody} showsVerticalScrollIndicator={false} keyboardShouldPersistTaps="handled">
        {/* Kind & Risk Strip + AI Advisor trigger */}
        <View style={styles.topStrip}>
          <View
            style={[
              styles.kindPill,
              {
                backgroundColor: isHighRisk ? theme.errSoft : theme.warnSoft,
                borderColor: isHighRisk ? theme.errBorder : theme.warnBorder,
              },
            ]}
          >
            <Ionicons name={km.icon} size={13} color={isHighRisk ? theme.err : theme.warn} />
            <Text style={{ color: isHighRisk ? theme.err : theme.warn, fontSize: 11.5, fontWeight: '700' }}>
              {isHighRisk ? '高风险 · ' : ''}
              {km.label}
              {isMulti ? '（可多选）' : ''}
            </Text>
          </View>

          {onRequestAdvice && (
            <Pressable
              disabled={loadingAdvice}
              onPress={() => void askAdvisor()}
              hitSlop={8}
              style={[
                styles.adviseBtn,
                { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder },
              ]}
            >
              {loadingAdvice ? (
                <ActivityIndicator size="small" color={theme.accent} style={{ transform: [{ scale: 0.7 }] }} />
              ) : (
                <Ionicons name="sparkles-outline" size={13} color={theme.accent} />
              )}
              <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '700' }}>
                {loadingAdvice ? '分析中…' : 'AI 参谋'}
              </Text>
            </Pressable>
          )}
        </View>

        {/* AI Advisor Result Card */}
        {advice ? (
          <View style={[styles.adviceCard, { backgroundColor: riskBg, borderColor: theme.border }]}>
            <View style={styles.adviceHead}>
              <Text style={{ color: riskColor, fontSize: 11.5, fontWeight: '700' }}>
                AI 参谋 · {riskLabel}
              </Text>
              {advice.recommendedOption ? (
                <Pressable
                  hitSlop={8}
                  onPress={() => {
                    Haptics.selectionAsync().catch(() => {});
                    const rec = advice.recommendedOption!;
                    if (hasOptions && checkpoint.options!.includes(rec)) {
                      setSelectedOpts([rec]);
                    } else {
                      setCustomText(rec);
                    }
                  }}
                  style={[styles.adoptBtn, { backgroundColor: theme.card, borderColor: theme.accentBorder }]}
                >
                  <Text style={{ color: theme.accent, fontSize: 11, fontWeight: '700' }}>采纳建议</Text>
                </Pressable>
              ) : null}
            </View>
            <Text style={{ color: theme.text1, fontSize: 12.5, lineHeight: 18 }}>{advice.summary}</Text>
            {advice.consequence ? (
              <Text style={{ color: theme.text2, fontSize: 11.5, lineHeight: 16 }}>
                影响：{advice.consequence}
              </Text>
            ) : null}
            {advice.recommendedOption ? (
              <Text style={{ color: theme.accent, fontSize: 12, fontWeight: '600' }}>
                推荐回复：{advice.recommendedOption}
              </Text>
            ) : null}
          </View>
        ) : adviceErr ? (
          <Text style={{ color: theme.err, fontSize: 11.5, marginBottom: 8 }}>{adviceErr}</Text>
        ) : null}

        {/* Agent Question Prompt */}
        <View style={{ marginBottom: 12 }}>
          <MarkdownView theme={theme} content={checkpoint.prompt} taskId={checkpoint.taskId} />
        </View>

        {checkpoint.context ? (
          <View style={{ marginBottom: 12 }}>
            <MarkdownView theme={theme} content={checkpoint.context} compact taskId={checkpoint.taskId} />
          </View>
        ) : null}

        {checkpoint.command ? (
          <View style={[styles.cmdBox, { backgroundColor: theme.codeBlockBg, borderColor: theme.border }]}>
            <Text style={[styles.cmdTxt, { color: theme.codeBlockText }]} selectable>
              {checkpoint.command}
            </Text>
          </View>
        ) : null}

        {/* Selectable Options (Single-Select or Multi-Select) */}
        {hasOptions && (
          <View style={styles.optWrap}>
            {checkpoint.options!.map(opt => {
              const active = selectedOpts.includes(opt);
              return (
                <Pressable
                  key={opt}
                  style={[
                    styles.optBtn,
                    {
                      backgroundColor: active ? theme.accentSoft : theme.sub,
                      borderColor: active ? theme.accent : theme.border,
                    },
                  ]}
                  disabled={submitting}
                  onPress={() => toggleOption(opt)}
                >
                  <Ionicons
                    name={
                      isMulti
                        ? active
                          ? 'checkbox'
                          : 'square-outline'
                        : active
                          ? 'radio-button-on'
                          : 'radio-button-off'
                    }
                    size={16}
                    color={active ? theme.accent : theme.text3}
                    style={{ marginTop: 1 }}
                  />
                  <View style={{ flex: 1 }}>
                    <InlineMarkdownText
                      theme={theme}
                      content={opt}
                      taskId={checkpoint.taskId}
                      style={{
                        color: active ? theme.accent : theme.text1,
                        fontWeight: active ? '700' : '500',
                        fontSize: 13.5,
                      }}
                    />
                  </View>
                </Pressable>
              );
            })}
          </View>
        )}
      </ScrollView>

      {/* Optional Attachment Preview */}
      {pickedImg && (
        <View style={styles.imgRow}>
          <Image source={{ uri: pickedImg.uri }} style={styles.thumb} />
          <Text style={{ flex: 1, color: theme.text2, fontSize: 12 }} numberOfLines={1}>
            {pickedImg.name}
          </Text>
          <Pressable onPress={() => setPickedImg(null)} hitSlop={8}>
            <Ionicons name="close-circle" size={18} color={theme.text3} />
          </Pressable>
        </View>
      )}

      {/* Custom Input + Image Picker */}
      <View style={styles.inputRow}>
        <Pressable
          onPress={async () => {
            const img = await pickCompressedScreenshot();
            if (img) setPickedImg(img);
          }}
          style={[styles.imgBtn, { backgroundColor: theme.sub, borderColor: theme.border }]}
          hitSlop={6}
        >
          <Ionicons name="image-outline" size={18} color={theme.text2} />
        </Pressable>
        <TextInput
          style={[
            styles.input,
            { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 },
          ]}
          value={customText}
          onChangeText={setCustomText}
          placeholder={hasOptions ? '补充说明或直接输入其他回答（可选）' : '输入回复给智能体…'}
          placeholderTextColor={theme.text3}
        />
      </View>

      {/* Action Buttons */}
      <View style={styles.row}>
        <GlassButton
          theme={theme}
          variant="danger"
          size="md"
          label="拒绝"
          disabled={submitting}
          onPress={() => submitReply([], customText.trim() || '拒绝', false)}
          style={{ flex: 1 }}
        />
        <GlassButton
          theme={theme}
          variant="primary"
          size="md"
          label={
            submitting
              ? '提交中…'
              : selectedOpts.length > 0
                ? isMulti
                  ? `提交选择 (${selectedOpts.length})`
                  : '确认此选项'
                : customText.trim()
                  ? '发送回复'
                  : '批准继续'
          }
          disabled={submitting}
          onPress={() =>
            submitReply(
              selectedOpts,
              customText.trim() || (selectedOpts.length > 0 ? '' : '批准继续'),
              true,
            )
          }
          style={{ flex: 1.6 }}
        />
      </View>
    </BottomSheet>
  );
}

const styles = StyleSheet.create({
  scrollBody: {
    flexShrink: 1,
  },
  topStrip: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 8,
    marginBottom: 10,
  },
  kindPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    paddingHorizontal: 9,
    paddingVertical: 4,
    borderRadius: RADIUS.pill,
  },
  adviseBtn: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 10,
    paddingVertical: 4.5,
    borderRadius: RADIUS.pill,
  },
  adviceCard: {
    padding: 10,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    gap: 5,
    marginBottom: 11,
  },
  adviceHead: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 8,
  },
  adoptBtn: {
    paddingHorizontal: 8,
    paddingVertical: 3,
    borderRadius: RADIUS.pill,
  },
  cmdBox: { padding: 10, borderRadius: 8, borderWidth: StyleSheet.hairlineWidth, marginBottom: 12 },
  cmdTxt: {
    fontSize: 12,
    fontFamily: Platform.select({ ios: 'Menlo', android: 'monospace', default: 'monospace' }),
  },
  optWrap: { gap: 8, marginBottom: 12 },
  optBtn: {
    flexDirection: 'row',
    alignItems: 'flex-start',
    gap: 9,
    paddingVertical: 10,
    paddingHorizontal: 12,
    borderRadius: 11,
    borderWidth: StyleSheet.hairlineWidth,
  },
  imgRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    marginBottom: 8,
  },
  thumb: { width: 34, height: 34, borderRadius: 6 },
  inputRow: { flexDirection: 'row', alignItems: 'center', gap: 8, marginBottom: 12 },
  imgBtn: {
    width: 42,
    height: 42,
    borderRadius: 10,
    alignItems: 'center',
    justifyContent: 'center',
  },
  input: {
    flex: 1,
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 10,
    paddingHorizontal: 12,
    height: 42,
    fontSize: 13.5,
  },
  row: { flexDirection: 'row', gap: 10, marginBottom: 8 },
});
