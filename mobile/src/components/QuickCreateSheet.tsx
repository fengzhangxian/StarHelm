import React, { useState } from 'react';
import { Image, Pressable, StyleSheet, Text, TextInput, View } from 'react-native';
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
      <TextInput
        style={[styles.input, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
        value={title}
        onChangeText={setTitle}
        placeholder="一句话描述任务标题"
        placeholderTextColor={theme.text3}
      />
      <TextInput
        style={[styles.ta, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
        value={desc}
        onChangeText={setDesc}
        placeholder="补充背景或验收要点（可选）"
        placeholderTextColor={theme.text3}
        multiline
      />
      <View style={styles.mediaRow}>
        <Pressable
          style={[styles.imgBtn, { backgroundColor: theme.sub, borderColor: theme.border }]}
          onPress={handlePick}
        >
          <Text style={{ color: theme.text2, fontSize: 13 }}>
            {image ? '更换截图' : '+ 附带手机截图'}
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
          { backgroundColor: title.trim() && !submitting ? theme.accent : theme.sub },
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
  input: {
    borderWidth: 1,
    borderRadius: 10,
    paddingHorizontal: 12,
    height: 44,
    fontSize: 14,
    marginBottom: 10,
  },
  ta: {
    borderWidth: 1,
    borderRadius: 10,
    paddingHorizontal: 12,
    paddingVertical: 10,
    minHeight: 74,
    fontSize: 13.5,
    marginBottom: 10,
  },
  mediaRow: { flexDirection: 'row', alignItems: 'center', gap: 10, marginBottom: 10 },
  imgBtn: { paddingHorizontal: 12, paddingVertical: 8, borderRadius: 9, borderWidth: 1 },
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
