import React, { useState } from 'react';
import { ScrollView, Pressable, StyleSheet, Text, TextInput, View } from 'react-native';
import * as Haptics from 'expo-haptics';
import { BottomSheet } from './BottomSheet';
import { GlassButton } from './LiquidGlass';
import { InlineMarkdownText, MarkdownView } from './MarkdownView';
import { RADIUS, type ThemePalette } from '../theme';
import type { TaskCheckpoint } from '../types';

interface CheckpointSheetProps {
  visible: boolean;
  theme: ThemePalette;
  checkpoint: TaskCheckpoint | null;
  submitting: boolean;
  onClose: () => void;
  onReply: (checkpointId: string, answer: string, approved: boolean) => void;
}

export function CheckpointSheet({
  visible,
  theme,
  checkpoint,
  submitting,
  onClose,
  onReply,
}: CheckpointSheetProps) {
  const [customText, setCustomText] = useState('');

  if (!checkpoint) return null;

  const send = (answer: string, approved: boolean) => {
    if (submitting) return;
    Haptics.notificationAsync(
      approved ? Haptics.NotificationFeedbackType.Success : Haptics.NotificationFeedbackType.Warning,
    ).catch(() => {});
    onReply(checkpoint.id, answer, approved);
    setCustomText('');
  };

  return (
    <BottomSheet visible={visible} title={checkpoint.title || '任务待审批'} theme={theme} onClose={onClose}>
      <ScrollView style={{ maxHeight: 360 }} showsVerticalScrollIndicator={false}>
        <View style={{ marginBottom: 12 }}>
          <MarkdownView theme={theme} content={checkpoint.prompt} taskId={checkpoint.taskId} />
        </View>
        {checkpoint.context ? (
          <View style={{ marginBottom: 12 }}>
            <MarkdownView theme={theme} content={checkpoint.context} compact taskId={checkpoint.taskId} />
          </View>
        ) : null}
        {checkpoint.command ? (
          <View style={[styles.cmdBox, { backgroundColor: 'rgba(6, 9, 18, 0.78)', borderColor: theme.border }]}>
            <Text style={[styles.cmdTxt, { color: '#DCE6FA' }]} selectable>{checkpoint.command}</Text>
          </View>
        ) : null}

        {Array.isArray(checkpoint.options) && checkpoint.options.length > 0 && (
          <View style={styles.optWrap}>
            {checkpoint.options.map(opt => (
              <Pressable
                key={opt}
                style={[styles.optBtn, { backgroundColor: theme.accentSoft, borderColor: theme.accent }]}
                disabled={submitting}
                onPress={() => send(opt, true)}
              >
                <InlineMarkdownText
                  theme={theme}
                  content={opt}
                  taskId={checkpoint.taskId}
                  style={{ color: theme.accent, fontWeight: '600', fontSize: 13.5 }}
                />
              </Pressable>
            ))}
          </View>
        )}
      </ScrollView>

      <TextInput
        style={[styles.input, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
        value={customText}
        onChangeText={setCustomText}
        placeholder="补充说明或直接回复（可选）"
        placeholderTextColor={theme.text3}
      />

      <View style={styles.row}>
        <GlassButton
          theme={theme}
          variant="danger"
          size="md"
          label="拒绝"
          disabled={submitting}
          onPress={() => send(customText.trim() || '拒绝', false)}
          style={{ flex: 1 }}
        />
        <GlassButton
          theme={theme}
          variant="primary"
          size="md"
          label={submitting ? '提交中…' : '批准继续'}
          disabled={submitting}
          onPress={() => send(customText.trim() || '批准继续', true)}
          style={{ flex: 1.5 }}
        />
      </View>
    </BottomSheet>
  );
}

const styles = StyleSheet.create({
  prompt: { fontSize: 14, lineHeight: 21, marginBottom: 10 },
  cmdBox: { padding: 10, borderRadius: 8, borderWidth: 1, marginBottom: 12 },
  cmdTxt: { fontSize: 12, fontFamily: 'monospace' },
  optWrap: { gap: 8, marginBottom: 12 },
  optBtn: { paddingVertical: 10, paddingHorizontal: 12, borderRadius: 10, borderWidth: 1 },
  input: {
    borderWidth: 1,
    borderRadius: 10,
    paddingHorizontal: 12,
    height: 42,
    fontSize: 13.5,
    marginBottom: 12,
  },
  row: { flexDirection: 'row', gap: 10, marginBottom: 8 },
  btn: { flex: 1, height: 44, borderRadius: 11, alignItems: 'center', justifyContent: 'center' },
});
