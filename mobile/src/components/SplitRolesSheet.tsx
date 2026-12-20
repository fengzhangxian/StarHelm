import React, { useMemo, useRef, useState } from 'react';
import {
  Alert,
  Pressable,
  ScrollView,
  StyleSheet,
  Text,
  TextInput,
  View,
  useWindowDimensions,
} from 'react-native';
import * as Haptics from 'expo-haptics';
import { Ionicons } from '@expo/vector-icons';
import { GlassButton } from './LiquidGlass';
import {
  SPLIT_ROLE_OPTIONS,
  SPLIT_ROLE_TONES,
  splitRoleToneColor,
  type SplitRoleOption,
} from '../utils/splitHelpers';
import { RADIUS, type ThemePalette } from '../theme';
import type { SplitRoleConfig } from '../types';

type RoleDraftEntry = SplitRoleConfig & { _key: string };

export interface SplitRolesSheetProps {
  theme: ThemePalette;
  initialRoles: SplitRoleOption[];
  onSave: (roles: SplitRoleConfig[]) => Promise<void>;
}

export const SplitRolesSheet = React.memo(function SplitRolesSheet({
  theme,
  initialRoles,
  onSave,
}: SplitRolesSheetProps) {
  const { height: winHeight } = useWindowDimensions();
  const listMaxH = Math.max(220, Math.min(420, Math.round(winHeight * 0.44)));
  const scrollRef = useRef<ScrollView | null>(null);
  const keySeqRef = useRef(0);
  const nextKey = () => `role_${++keySeqRef.current}`;

  const [draft, setDraft] = useState<RoleDraftEntry[]>(() =>
    initialRoles.map(r => ({
      _key: nextKey(),
      id: r.value,
      label: r.label,
      ownerScope: r.owner,
      tone: r.tone,
    })),
  );
  const [toneOpenKey, setToneOpenKey] = useState<string | null>(null);
  const [autoFocusKey, setAutoFocusKey] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);

  const isDefault = useMemo(() => {
    if (draft.length !== SPLIT_ROLE_OPTIONS.length) return false;
    return draft.every((d, i) => {
      const def = SPLIT_ROLE_OPTIONS[i];
      return d.id === def.value && d.label === def.label && d.ownerScope === def.owner && d.tone === def.tone;
    });
  }, [draft]);

  const handleReset = () => {
    const doReset = () => {
      Haptics.selectionAsync().catch(() => {});
      setToneOpenKey(null);
      setAutoFocusKey(null);
      setDraft(
        SPLIT_ROLE_OPTIONS.map(r => ({
          _key: nextKey(),
          id: r.value,
          label: r.label,
          ownerScope: r.owner,
          tone: r.tone,
        })),
      );
    };
    if (isDefault) {
      doReset();
      return;
    }
    Alert.alert('恢复默认', '将覆盖当前列表，恢复为内置 6 个默认拆单端？', [
      { text: '取消', style: 'cancel' },
      { text: '恢复默认', style: 'destructive', onPress: doReset },
    ]);
  };

  const handleAdd = () => {
    if (draft.length >= 24) {
      Alert.alert('提示', '最多支持 24 个拆单端');
      return;
    }
    Haptics.selectionAsync().catch(() => {});
    const k = nextKey();
    const nextTone = SPLIT_ROLE_TONES[draft.length % SPLIT_ROLE_TONES.length];
    setToneOpenKey(null);
    setAutoFocusKey(k);
    setDraft(prev => [...prev, { _key: k, id: '', label: '', ownerScope: 'other', tone: nextTone }]);
    setTimeout(() => scrollRef.current?.scrollToEnd({ animated: true }), 80);
  };

  const handleSave = async () => {
    const cleaned = draft
      .map(r => ({
        id: String(r.id || '').trim(),
        label: String(r.label || '').trim(),
        ownerScope: (r.ownerScope === 'self' ? 'self' : 'other') as 'self' | 'other',
        tone: String(r.tone || 'other').trim(),
      }))
      .filter(r => r.label.length > 0);
    if (cleaned.length === 0) {
      Alert.alert('提示', '请至少保留一个有效拆单端');
      return;
    }
    setSaving(true);
    try {
      await onSave(cleaned);
    } finally {
      setSaving(false);
    }
  };

  return (
    <View style={{ gap: 10, paddingBottom: 12, flexShrink: 1 }}>
      <View style={styles.rowBetween}>
        <Pressable onPress={handleReset} hitSlop={6}>
          <Text style={{ color: theme.text3, fontSize: 12.5 }}>恢复默认</Text>
        </Pressable>
        <Pressable onPress={handleAdd} hitSlop={6} style={styles.addBtn}>
          <Ionicons name="add-circle-outline" size={16} color={theme.accent} />
          <Text style={{ color: theme.accent, fontSize: 13, fontWeight: '700' }}>新增端</Text>
        </Pressable>
      </View>

      <ScrollView
        ref={scrollRef}
        style={{ maxHeight: listMaxH, flexShrink: 1 }}
        nestedScrollEnabled
        keyboardShouldPersistTaps="handled"
      >
        <View style={{ gap: 8, paddingBottom: 8 }}>
          {draft.map((dr, rIdx) => {
            const dotColor = splitRoleToneColor(dr.tone, theme.mode);
            const paletteOpen = toneOpenKey === dr._key;
            return (
              <View
                key={dr._key}
                style={[styles.card, { borderColor: theme.border, backgroundColor: theme.sub }]}
              >
                <View style={styles.topRow}>
                  <Pressable
                    onPress={() => {
                      Haptics.selectionAsync().catch(() => {});
                      setToneOpenKey(prev => (prev === dr._key ? null : dr._key));
                    }}
                    hitSlop={6}
                    style={[
                      styles.colorTrigger,
                      {
                        borderColor: paletteOpen ? theme.accent : theme.border,
                        backgroundColor: theme.card,
                      },
                    ]}
                  >
                    <View style={{ width: 10, height: 10, borderRadius: 5, backgroundColor: dotColor }} />
                  </Pressable>
                  <TextInput
                    style={[
                      styles.labelInput,
                      { backgroundColor: theme.card, borderColor: theme.border, color: theme.text1 },
                    ]}
                    value={dr.label}
                    autoFocus={autoFocusKey === dr._key}
                    onChangeText={v =>
                      setDraft(prev => prev.map((x, i) => (i === rIdx ? { ...x, label: v } : x)))
                    }
                    placeholder="端名称，如：运维部署"
                    placeholderTextColor={theme.text3}
                    maxLength={24}
                  />
                  <Pressable
                    onPress={() => {
                      Haptics.selectionAsync().catch(() => {});
                      setDraft(prev =>
                        prev.map((x, i) =>
                          i === rIdx
                            ? { ...x, ownerScope: x.ownerScope === 'self' ? 'other' : 'self' }
                            : x,
                        ),
                      );
                    }}
                    style={[
                      styles.ownerChip,
                      {
                        borderColor: dr.ownerScope === 'self' ? theme.okBorder : theme.border,
                        backgroundColor: dr.ownerScope === 'self' ? theme.okSoft : theme.card,
                      },
                    ]}
                  >
                    <Text
                      style={{
                        fontSize: 11,
                        fontWeight: '600',
                        color: dr.ownerScope === 'self' ? theme.ok : theme.text2,
                      }}
                    >
                      {dr.ownerScope === 'self' ? '自己' : '协作'}
                    </Text>
                  </Pressable>
                  <Pressable
                    disabled={rIdx === 0}
                    onPress={() =>
                      setDraft(prev => {
                        if (rIdx <= 0) return prev;
                        const next = [...prev];
                        [next[rIdx - 1], next[rIdx]] = [next[rIdx], next[rIdx - 1]];
                        return next;
                      })
                    }
                    hitSlop={6}
                    style={{ opacity: rIdx === 0 ? 0.28 : 1, padding: 2 }}
                  >
                    <Ionicons name="arrow-up" size={14} color={theme.text2} />
                  </Pressable>
                  <Pressable
                    disabled={rIdx === draft.length - 1}
                    onPress={() =>
                      setDraft(prev => {
                        if (rIdx >= prev.length - 1) return prev;
                        const next = [...prev];
                        [next[rIdx + 1], next[rIdx]] = [next[rIdx], next[rIdx + 1]];
                        return next;
                      })
                    }
                    hitSlop={6}
                    style={{ opacity: rIdx === draft.length - 1 ? 0.28 : 1, padding: 2 }}
                  >
                    <Ionicons name="arrow-down" size={14} color={theme.text2} />
                  </Pressable>
                  <Pressable
                    disabled={draft.length <= 1}
                    onPress={() =>
                      setDraft(prev => (prev.length <= 1 ? prev : prev.filter((_, i) => i !== rIdx)))
                    }
                    hitSlop={6}
                    style={{ opacity: draft.length <= 1 ? 0.28 : 1, padding: 2 }}
                  >
                    <Ionicons name="trash-outline" size={14} color={theme.err} />
                  </Pressable>
                </View>

                {paletteOpen && (
                  <View style={styles.paletteRow}>
                    {SPLIT_ROLE_TONES.map(tn => {
                      const c = splitRoleToneColor(tn, theme.mode);
                      const active = (dr.tone || 'other') === tn;
                      return (
                        <Pressable
                          key={tn}
                          onPress={() => {
                            Haptics.selectionAsync().catch(() => {});
                            setDraft(prev =>
                              prev.map((x, i) => (i === rIdx ? { ...x, tone: tn } : x)),
                            );
                            setToneOpenKey(null);
                          }}
                          hitSlop={5}
                          style={{
                            width: 22,
                            height: 22,
                            borderRadius: 11,
                            backgroundColor: c,
                            borderWidth: active ? 2.5 : 0,
                            borderColor: theme.text1,
                            opacity: active ? 1 : 0.72,
                          }}
                        />
                      );
                    })}
                  </View>
                )}
              </View>
            );
          })}
        </View>
      </ScrollView>

      <GlassButton
        theme={theme}
        variant="primary"
        size="sm"
        label={saving ? '保存中…' : '保存'}
        disabled={saving}
        onPress={() => void handleSave()}
      />
    </View>
  );
});

const styles = StyleSheet.create({
  rowBetween: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 8,
  },
  addBtn: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
  },
  card: {
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    padding: 8,
    gap: 8,
  },
  topRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
  },
  colorTrigger: {
    width: 26,
    height: 26,
    borderRadius: 7,
    borderWidth: StyleSheet.hairlineWidth,
    alignItems: 'center',
    justifyContent: 'center',
  },
  labelInput: {
    flex: 1,
    minHeight: 38,
    borderRadius: RADIUS.sm,
    borderWidth: StyleSheet.hairlineWidth,
    paddingHorizontal: 10,
    paddingVertical: 0,
    fontSize: 13.5,
    lineHeight: 19,
    textAlignVertical: 'center',
    includeFontPadding: false,
  },
  ownerChip: {
    paddingHorizontal: 7,
    paddingVertical: 5,
    borderRadius: RADIUS.sm,
    borderWidth: StyleSheet.hairlineWidth,
  },
  paletteRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 10,
    paddingLeft: 4,
    paddingTop: 2,
  },
});
