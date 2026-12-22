import React from 'react';
import {
  Keyboard,
  KeyboardAvoidingView,
  Platform,
  Pressable,
  StyleSheet,
  Text,
  View,
} from 'react-native';
import { useSafeAreaInsets } from 'react-native-safe-area-context';
import { Ionicons } from '@expo/vector-icons';
import { OverlayPortal } from '../context/OverlayPortalContext';
import { GlassBlurLayer, GlassTopSheen, resolveAndroidOpaqueSurfaceBg } from './LiquidGlass';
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

  const sheetBg =
    Platform.OS === 'android'
      ? resolveAndroidOpaqueSurfaceBg(theme)
      : theme.glassBgStrong;

  const handleClose = () => {
    Keyboard.dismiss();
    onClose();
  };

  return (
    <OverlayPortal visible={visible} zIndex={zIndex} onRequestClose={handleClose}>
      <KeyboardAvoidingView
        behavior="padding"
        style={styles.wrap}
      >
        <Pressable
          style={[styles.backdrop, { backgroundColor: theme.backdropOverlay }]}
          onPress={handleClose}
        />
        <View
          style={[
            styles.sheet,
            {
              backgroundColor: sheetBg,
              borderTopColor: theme.glassBorder,
              paddingBottom: Math.max(insets.bottom, 14) + 8,
            },
            Platform.OS === 'android' && styles.sheetAndroid,
            webGlass as never,
          ]}
        >
          <GlassBlurLayer theme={theme} strong />
          <GlassTopSheen theme={theme} inset={20} />
          <View style={[styles.handle, { backgroundColor: theme.text3 }]} />
          <View style={[styles.hd, { borderBottomColor: theme.border }]}>
            <Text style={[styles.title, { color: theme.text1 }]}>{title}</Text>
            <Pressable
              onPress={handleClose}
              hitSlop={12}
              style={[styles.closeBtn, { backgroundColor: theme.sub }]}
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
    borderTopWidth: StyleSheet.hairlineWidth,
    borderLeftWidth: 0,
    borderRightWidth: 0,
    borderBottomWidth: 0,
    maxHeight: '86%',
    overflow: 'hidden',
  },
  sheetAndroid: {
    elevation: 16,
  },
  handle: {
    width: 38,
    height: 4,
    borderRadius: 2,
    opacity: 0.52,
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
    width: 32,
    height: 32,
    borderRadius: 16,
    alignItems: 'center',
    justifyContent: 'center',
  },
  body: { paddingHorizontal: 20, paddingTop: 16, flexShrink: 1 },
});
