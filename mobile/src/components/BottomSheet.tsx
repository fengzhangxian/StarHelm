import React from 'react';
import {
  KeyboardAvoidingView,
  Platform,
  Pressable,
  StyleSheet,
  Text,
  View,
} from 'react-native';
import { useSafeAreaInsets } from 'react-native-safe-area-context';
import { BlurView } from 'expo-blur';
import { Ionicons } from '@expo/vector-icons';
import { OverlayPortal } from '../context/OverlayPortalContext';
import { RADIUS, type ThemePalette } from '../theme';

interface BottomSheetProps {
  visible: boolean;
  title: string;
  theme: ThemePalette;
  onClose: () => void;
  zIndex?: number;
  children: React.ReactNode;
}

export function BottomSheet({ visible, title, theme, onClose, zIndex = 100, children }: BottomSheetProps) {
  const insets = useSafeAreaInsets();
  if (!visible) return null;
  const webGlass =
    Platform.OS === 'web'
      ? ({
          backdropFilter: 'blur(28px) saturate(170%)',
          WebkitBackdropFilter: 'blur(28px) saturate(170%)',
        } as unknown as Record<string, string>)
      : null;

  return (
    <OverlayPortal visible={visible} zIndex={zIndex} onRequestClose={onClose}>
      <KeyboardAvoidingView
        behavior="padding"
        style={styles.wrap}
      >
        <Pressable
          style={[styles.backdrop, { backgroundColor: theme.backdropOverlay }]}
          onPress={onClose}
        />
        <View
          style={[
            styles.sheet,
            {
              backgroundColor: Platform.OS === 'ios' ? theme.glassBgStrong : theme.bg,
              borderColor: theme.glassBorder,
              paddingBottom: Math.max(insets.bottom, 14) + 8,
            },
            webGlass as never,
          ]}
        >
          {Platform.OS === 'ios' && (
            <BlurView
              intensity={theme.blurIntensity + 14}
              tint={theme.blurTint}
              style={StyleSheet.absoluteFill}
            />
          )}
          <View
            pointerEvents="none"
            style={[styles.topSheen, { backgroundColor: theme.glassHighlight }]}
          />
          <View style={[styles.handle, { backgroundColor: theme.text3 }]} />
          <View style={[styles.hd, { borderBottomColor: theme.border }]}>
            <Text style={[styles.title, { color: theme.text1 }]}>{title}</Text>
            <Pressable
              onPress={onClose}
              hitSlop={12}
              style={[styles.closeBtn, { backgroundColor: theme.sub, borderColor: theme.border }]}
            >
              <Ionicons name="close" size={16} color={theme.text2} />
            </Pressable>
          </View>
          <View style={styles.body}>{children}</View>
        </View>
      </KeyboardAvoidingView>
    </OverlayPortal>
  );
}

const styles = StyleSheet.create({
  wrap: { flex: 1, justifyContent: 'flex-end' },
  backdrop: { ...StyleSheet.absoluteFillObject },
  sheet: {
    borderTopLeftRadius: RADIUS.xl,
    borderTopRightRadius: RADIUS.xl,
    borderTopWidth: 1,
    borderLeftWidth: 0,
    borderRightWidth: 0,
    borderBottomWidth: 0,
    maxHeight: '86%',
    overflow: 'hidden',
  },
  topSheen: {
    position: 'absolute',
    top: 0,
    left: 20,
    right: 20,
    height: 1,
    opacity: 0.5,
  },
  handle: {
    width: 38,
    height: 4,
    borderRadius: 2,
    opacity: 0.42,
    alignSelf: 'center',
    marginTop: 10,
  },
  hd: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    paddingHorizontal: 20,
    paddingVertical: 14,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  title: { fontSize: 17, fontWeight: '700', letterSpacing: -0.2 },
  closeBtn: {
    width: 30,
    height: 30,
    borderRadius: 15,
    borderWidth: StyleSheet.hairlineWidth,
    alignItems: 'center',
    justifyContent: 'center',
  },
  body: { paddingHorizontal: 20, paddingTop: 16, flexShrink: 1 },
});
