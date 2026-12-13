import React, { useState } from 'react';
import { Image, Pressable, StyleSheet, Text, TextInput, View } from 'react-native';
import { Ionicons } from '@expo/vector-icons';
import { BottomSheet } from './BottomSheet';
import { pickCompressedScreenshot, type PickedImageAttachment } from '../utils/media';
import type { ThemePalette } from '../theme';

interface QuickCreateSheetProps {
  visible: boolean;
  theme: ThemePalette;
  submitting: boolean;
  onClose: () => void;
  onCreate: (title: string, description: string, image: PickedImageAttachment | null) => Promise<void>;
}

export function QuickCreateSheet({
  visible,
  theme,
  submitting,
  onClose,
  onCreate,
}: QuickCreateSheetProps) {
  const [title, setTitle] = useState('');
  const [desc, setDesc] = useState('');
  const [image, setImage] = useState<PickedImageAttachment | null>(null);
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

  const handleSave = async () => {
    if (!title.trim() || submitting) return;
    setErr('');
    try {
      await onCreate(title.trim(), desc.trim(), image);
      setTitle('');
      setDesc('');
      setImage(null);
      onClose();
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    }
  };

  return (
    <BottomSheet visible={visible} title="快录本地任务" theme={theme} onClose={onClose}>
      <Text style={[styles.fieldLbl, { color: theme.text3 }]}>任务标题</Text>
      <TextInput
        style={[styles.input, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
        value={title}
        onChangeText={setTitle}
        placeholder="一句话描述任务标题"
        placeholderTextColor={theme.text3}
      />
      <Text style={[styles.fieldLbl, { color: theme.text3 }]}>补充背景或验收要点（可选）</Text>
      <TextInput
        style={[styles.ta, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
        value={desc}
        onChangeText={setDesc}
        placeholder="写清楚范围、约束或期望输出…"
        placeholderTextColor={theme.text3}
        multiline
      />
      <View style={styles.mediaRow}>
        <Pressable
          style={[styles.imgBtn, { backgroundColor: theme.sub, borderColor: theme.border }]}
          onPress={handlePick}
        >
          <Ionicons name="image-outline" size={14} color={theme.text2} />
          <Text style={{ color: theme.text2, fontSize: 13, fontWeight: '500' }}>
            {image ? '更换截图' : '附带手机截图'}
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
      {err ? <Text style={{ color: theme.err, fontSize: 12, marginBottom: 8 }}>{err}</Text> : null}
      <Pressable
        style={[
          styles.submitBtn,
          {
            backgroundColor: title.trim() && !submitting ? theme.accent : theme.sub,
            borderWidth: 1,
            borderColor: title.trim() && !submitting ? 'transparent' : theme.border,
          },
        ]}
        disabled={!title.trim() || submitting}
        onPress={handleSave}
      >
        <Text style={{ color: title.trim() && !submitting ? theme.accentFg : theme.text3, fontSize: 15, fontWeight: '600' }}>
          {submitting ? '创建中…' : '创建任务'}
        </Text>
      </Pressable>
    </BottomSheet>
  );
}

const styles = StyleSheet.create({
  fieldLbl: {
    fontSize: 11.5,
    fontWeight: '600',
    marginBottom: 5,
  },
  input: {
    borderWidth: 1,
    borderRadius: 10,
    paddingHorizontal: 12,
    height: 44,
    fontSize: 14,
    marginBottom: 11,
  },
  ta: {
    borderWidth: 1,
    borderRadius: 10,
    paddingHorizontal: 12,
    paddingVertical: 10,
    minHeight: 96,
    maxHeight: 160,
    fontSize: 13.5,
    lineHeight: 20,
    marginBottom: 10,
    textAlignVertical: 'top',
  },
  mediaRow: { flexDirection: 'row', alignItems: 'center', gap: 10, marginBottom: 10 },
  imgBtn: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 12,
    paddingVertical: 8,
    borderRadius: 10,
    borderWidth: 1,
  },
  thumbWrap: { flexDirection: 'row', alignItems: 'center', gap: 8 },
  thumb: { width: 38, height: 38, borderRadius: 6 },
  submitBtn: {
    height: 46,
    borderRadius: 12,
    alignItems: 'center',
    justifyContent: 'center',
    marginBottom: 8,
  },
});
