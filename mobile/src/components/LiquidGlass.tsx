import React, { useEffect, useRef } from 'react';
import {
  Animated,
  Easing,
  Image,
  Platform,
  Pressable,
  StyleSheet,
  Text,
  View,
  type StyleProp,
  type ViewStyle,
} from 'react-native';
import { BlurView } from 'expo-blur';
import { LinearGradient } from 'expo-linear-gradient';
import * as Haptics from 'expo-haptics';
import { Ionicons } from '@expo/vector-icons';
import { RADIUS, type ThemePalette } from '../theme';

const LOGO_ASSET = require('../../assets/splash-icon.png');

/**
 * Clean, Desktop-grade ambient canvas: crisp base gradient + a single restrained top-left
 * atmospheric whisper (zero stacked multi-orb smog so dark & light cards stay razor-sharp).
 */
export const LiquidBackdrop = React.memo(function LiquidBackdrop({
  theme,
  children,
}: {
  theme: ThemePalette;
  children: React.ReactNode;
}) {
  const orbColors = React.useMemo(
    () => [theme.orb1, 'transparent'] as [string, string],
    [theme.orb1],
  );
  return (
    <View style={[styles.backdropRoot, { backgroundColor: theme.bg }]}>
      <LinearGradient
        colors={theme.bgGradient}
        start={{ x: 0, y: 0 }}
        end={{ x: 1, y: 1 }}
        style={StyleSheet.absoluteFill}
      />
      {/* Single restrained top-left ambient tint matching Desktop StarHelm's ~8–10% glow */}
      <LinearGradient
        colors={orbColors}
        start={{ x: 0.06, y: 0 }}
        end={{ x: 0.70, y: 0.38 }}
        style={[StyleSheet.absoluteFill, { opacity: theme.mode === 'dark' ? 0.36 : 0.42 }]}
        pointerEvents="none"
      />
      {children}
    </View>
  );
});

/**
 * Calibrates frosted surface opacity for crisp, Desktop-grade legibility on Android
 * (avoiding muddy low-alpha grey-on-grey soup or 1/4-res blur haze while preserving
 * subtle atmospheric tinting).
 */
export function resolveAndroidBlurSurfaceBg(
  color: string,
  mode: 'dark' | 'light',
  strong = false,
  opaque = false,
): string {
  const targetAlpha = opaque
    ? 1
    : mode === 'dark'
      ? strong
        ? 0.985
        : 0.92
      : strong
        ? 0.99
        : 0.94;
  const m = color.match(/^rgba\(\s*(\d+)\s*,\s*(\d+)\s*,\s*(\d+)\s*,\s*([0-9.]+)\s*\)$/i);
  if (m) {
    if (opaque) {
      return `rgb(${m[1]}, ${m[2]}, ${m[3]})`;
    }
    const existingAlpha = Number(m[4]);
    const finalAlpha = Number.isFinite(existingAlpha)
      ? Math.max(existingAlpha, targetAlpha)
      : targetAlpha;
    return `rgba(${m[1]}, ${m[2]}, ${m[3]}, ${finalAlpha})`;
  }
  if (opaque) {
    if (/^#[0-9a-f]{6}$/i.test(color.trim())) return color.trim();
    return mode === 'dark' ? '#151925' : '#FFFFFF';
  }
  return mode === 'dark'
    ? `rgba(21, 25, 37, ${targetAlpha})`
    : `rgba(255, 255, 255, ${targetAlpha})`;
}

/**
 * Returns a 100% opaque elevated surface color derived from the theme for Android sheets,
 * modals, and floating docks so underlying content never ghosts through.
 */
export function resolveAndroidOpaqueSurfaceBg(theme: ThemePalette): string {
  if (theme.modalBg && /^#[0-9a-f]{6}$/i.test(theme.modalBg.trim())) {
    return theme.modalBg.trim();
  }
  return resolveAndroidBlurSurfaceBg(theme.glassBgStrong, theme.mode, true, true);
}

/**
 * Shared glass surface finish:
 * - iOS: genuine native hardware UIBlurEffect via BlurView.
 * - Android: crisp satin glass vertical sheen without 1/4-res dimezisBlurView milky haze,
 *   keeping typography and borders razor-sharp like Desktop StarHelm.
 */
export function GlassBlurLayer({
  theme,
  strong = false,
}: {
  theme: ThemePalette;
  strong?: boolean;
}) {
  if (Platform.OS === 'ios') {
    const intensity = strong
      ? Math.min(46, theme.blurIntensity + 10)
      : Math.min(34, theme.blurIntensity);
    return (
      <BlurView
        pointerEvents="none"
        intensity={intensity}
        tint={theme.blurTint}
        style={StyleSheet.absoluteFill}
      />
    );
  }
  if (Platform.OS === 'android') {
    const topGlaze =
      theme.mode === 'dark'
        ? strong
          ? 'rgba(255, 255, 255, 0.042)'
          : 'rgba(255, 255, 255, 0.032)'
        : strong
          ? 'rgba(255, 255, 255, 0.44)'
          : 'rgba(255, 255, 255, 0.34)';
    return (
      <LinearGradient
        pointerEvents="none"
        colors={[topGlaze, 'transparent']}
        start={{ x: 0.5, y: 0 }}
        end={{ x: 0.5, y: 0.55 }}
        style={StyleSheet.absoluteFill}
      />
    );
  }
  return null;
}

/**
 * Delicate 1px horizontal top-edge specular catchlight that fades gracefully toward the corners.
 */
export function GlassTopSheen({
  theme,
  inset = 14,
}: {
  theme: ThemePalette;
  inset?: number;
}) {
  return (
    <LinearGradient
      pointerEvents="none"
      colors={['transparent', theme.glassHighlight, theme.glassHighlight, 'transparent']}
      locations={[0, 0.18, 0.82, 1]}
      start={{ x: 0, y: 0 }}
      end={{ x: 1, y: 0 }}
      style={[styles.sheen, { left: inset, right: inset }]}
    />
  );
}

/**
 * Authentic Liquid Glass panel with real backdrop blur, frosted tint, outer hairline rim,
 * and delicate top-edge specular sheen.
 * Set `blur={false}` on high-count scrollable list rows to keep Android at 60fps while
 * retaining translucent frosted glass styling over the luminous backdrop.
 */
export function GlassSurface({
  theme,
  style,
  contentStyle,
  strong = false,
  opaque = false,
  blur = true,
  bordered = true,
  radius = RADIUS.lg,
  children,
}: {
  theme: ThemePalette;
  style?: StyleProp<ViewStyle>;
  contentStyle?: StyleProp<ViewStyle>;
  strong?: boolean;
  opaque?: boolean;
  blur?: boolean;
  bordered?: boolean;
  radius?: number;
  children: React.ReactNode;
}) {
  const webGlass =
    Platform.OS === 'web' && blur
      ? ({
          backdropFilter: 'blur(24px) saturate(165%)',
          WebkitBackdropFilter: 'blur(24px) saturate(165%)',
        } as unknown as ViewStyle)
      : null;

  const rawSurfaceBg = strong
    ? theme.glassBgStrong
    : blur
      ? theme.glassBg
      : theme.card;
  const surfaceBg =
    Platform.OS === 'android'
      ? opaque
        ? resolveAndroidOpaqueSurfaceBg(theme)
        : resolveAndroidBlurSurfaceBg(rawSurfaceBg, theme.mode, strong)
      : rawSurfaceBg;

  return (
    <View
      style={[
        styles.glassOuter,
        {
          borderRadius: radius,
          borderWidth: bordered ? StyleSheet.hairlineWidth : 0,
          borderColor: bordered ? theme.glassBorder : 'transparent',
          backgroundColor: surfaceBg,
          shadowColor: theme.shadowColor,
          shadowOpacity: theme.mode === 'dark' ? 0.32 : 0.11,
        },
        webGlass,
        style,
      ]}
    >
      {blur && !(opaque && Platform.OS === 'android') && (
        <GlassBlurLayer theme={theme} strong={strong} />
      )}
      {bordered &&
        (blur ? (
          <GlassTopSheen theme={theme} />
        ) : (
          <View
            pointerEvents="none"
            style={[
              styles.sheen,
              { left: 14, right: 14, backgroundColor: theme.glassHighlight, opacity: 0.42 },
            ]}
          />
        ))}
      <View style={contentStyle}>{children}</View>
    </View>
  );
}

/**
 * Tactile spring-animated Liquid Glass / Luminous Gradient button.
 */
export function GlassButton({
  theme,
  label,
  icon,
  variant = 'primary',
  size = 'md',
  disabled = false,
  onPress,
  style,
}: {
  theme: ThemePalette;
  label: string;
  icon?: keyof typeof Ionicons.glyphMap;
  variant?: 'primary' | 'glass' | 'ghost' | 'danger' | 'success' | 'warn';
  size?: 'sm' | 'md' | 'lg';
  disabled?: boolean;
  onPress: () => void;
  style?: StyleProp<ViewStyle>;
}) {
  const scale = useRef(new Animated.Value(1)).current;

  const animateTo = (toValue: number) => {
    Animated.spring(scale, {
      toValue,
      useNativeDriver: true,
      speed: 42,
      bounciness: 6,
    }).start();
  };

  const height = size === 'lg' ? 52 : size === 'sm' ? 35 : 42;
  const fontSize = size === 'lg' ? 15.5 : size === 'sm' ? 12.5 : 14;
  const iconSize = size === 'lg' ? 18 : size === 'sm' ? 14 : 16;
  const borderRadius = size === 'sm' ? RADIUS.pill : RADIUS.md;
  const padH = size === 'sm' ? 11 : 16;

  const handlePress = () => {
    if (disabled) return;
    Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light).catch(() => {});
    onPress();
  };

  const isQuiet = variant === 'glass' || variant === 'ghost';
  const isDisabledPrimary = variant === 'primary' && disabled;

  const textColor = isDisabledPrimary
    ? theme.text3
    : variant === 'primary'
      ? theme.accentFg
      : variant === 'danger'
        ? theme.err
        : variant === 'success'
          ? theme.ok
          : variant === 'warn'
            ? theme.warn
            : variant === 'ghost'
              ? theme.text2
              : theme.text1;

  const bgColor = isDisabledPrimary
    ? theme.sub
    : variant === 'danger'
      ? theme.errSoft
      : variant === 'success'
        ? theme.okSoft
        : variant === 'warn'
          ? theme.warnSoft
          : variant === 'ghost'
            ? 'transparent'
            : theme.mode === 'dark'
              ? 'rgba(255, 255, 255, 0.088)'
              : 'rgba(15, 23, 42, 0.062)';

  const borderColor = isDisabledPrimary
    ? theme.border
    : variant === 'danger'
      ? theme.errBorder
      : variant === 'success'
        ? theme.okBorder
        : variant === 'warn'
          ? theme.warnBorder
          : 'transparent';

  return (
    <Animated.View
      style={[
        { transform: [{ scale }], opacity: isDisabledPrimary ? 1 : disabled ? 0.45 : 1 },
        style,
      ]}
    >
      <Pressable
        disabled={disabled}
        onPressIn={() => animateTo(0.968)}
        onPressOut={() => animateTo(1)}
        onPress={handlePress}
        style={[
          styles.btnBase,
          { height, borderRadius, paddingHorizontal: padH },
          variant === 'primary' && !disabled
            ? {
                shadowColor: theme.accent,
                shadowOpacity: Platform.OS === 'ios' ? 0.34 : 0,
                shadowRadius: 14,
                shadowOffset: { width: 0, height: 6 },
                elevation: 0,
              }
            : isQuiet
              ? {
                  backgroundColor: bgColor,
                  borderWidth: 0,
                }
              : {
                  backgroundColor: bgColor,
                  borderWidth: StyleSheet.hairlineWidth,
                  borderColor,
                },
        ]}
      >
        {variant === 'primary' && !disabled && (
          <>
            <LinearGradient
              colors={[theme.accent, theme.accent2]}
              start={{ x: 0, y: 0 }}
              end={{ x: 1, y: 1 }}
              style={[StyleSheet.absoluteFill, { borderRadius }]}
            />
            <View
              pointerEvents="none"
              style={[
                styles.btnTopRim,
                { borderTopLeftRadius: borderRadius, borderTopRightRadius: borderRadius },
              ]}
            />
          </>
        )}
        <View style={styles.btnInner}>
          {icon && <Ionicons name={icon} size={iconSize} color={textColor} />}
          <Text style={[styles.btnLabel, { color: textColor, fontSize }]} numberOfLines={1}>
            {label}
          </Text>
        </View>
      </Pressable>
    </Animated.View>
  );
}

/**
 * Custom smooth pill toggle switch with spring thumb animation and crisp dark/light contrast,
 * replacing the oversized unstyled Android native Switch.
 */
export function GlassSwitch({
  theme,
  value,
  onValueChange,
  disabled = false,
}: {
  theme: ThemePalette;
  value: boolean;
  onValueChange: (next: boolean) => void;
  disabled?: boolean;
}) {
  const anim = useRef(new Animated.Value(value ? 1 : 0)).current;

  useEffect(() => {
    Animated.spring(anim, {
      toValue: value ? 1 : 0,
      useNativeDriver: true,
      speed: 32,
      bounciness: 5,
    }).start();
  }, [value, anim]);

  const thumbTranslate = anim.interpolate({
    inputRange: [0, 1],
    outputRange: [2, 22],
  });

  return (
    <Pressable
      accessibilityRole="switch"
      accessibilityState={{ checked: value, disabled }}
      disabled={disabled}
      hitSlop={8}
      onPress={() => {
        if (disabled) return;
        Haptics.selectionAsync().catch(() => {});
        onValueChange(!value);
      }}
      style={[
        styles.switchTrack,
        {
          backgroundColor: value ? theme.accent : theme.sub,
          borderColor: value ? theme.accent : theme.glassBorder,
          opacity: disabled ? 0.45 : 1,
        },
      ]}
    >
      <Animated.View
        style={[
          styles.switchThumb,
          {
            backgroundColor: value
              ? theme.accentFg
              : theme.mode === 'light'
                ? '#FFFFFF'
                : theme.text2,
            shadowOpacity: theme.mode === 'light' ? 0.18 : 0.25,
            transform: [{ translateX: thumbTranslate }],
          },
        ]}
      />
    </Pressable>
  );
}

/**
 * Branded StarHelm Logo emblem framed in a luminous Liquid Glass pedestal.
 */
export function GlassSpinner({
  theme,
  size = 28,
}: {
  theme: ThemePalette;
  size?: number;
}) {
  const spin = useRef(new Animated.Value(0)).current;
  useEffect(() => {
    const loop = Animated.loop(
      Animated.timing(spin, {
        toValue: 1,
        duration: 850,
        easing: Easing.linear,
        useNativeDriver: true,
      }),
    );
    loop.start();
    return () => loop.stop();
  }, [spin]);

  const rotate = spin.interpolate({
    inputRange: [0, 1],
    outputRange: ['0deg', '360deg'],
  });
  const stroke = Math.max(2.5, Math.round(size * 0.11));
  const dotSize = Math.max(5, stroke + 2);

  return (
    <View style={{ width: size, height: size, alignItems: 'center', justifyContent: 'center' }}>
      <View
        style={{
          position: 'absolute',
          width: size,
          height: size,
          borderRadius: size / 2,
          borderWidth: stroke,
          borderColor: theme.accentSoft,
        }}
      />
      <Animated.View
        style={{
          width: size,
          height: size,
          borderRadius: size / 2,
          borderWidth: stroke,
          borderTopColor: theme.accent,
          borderRightColor: theme.accent,
          borderBottomColor: 'transparent',
          borderLeftColor: 'transparent',
          transform: [{ rotate }],
        }}
      >
        <View
          style={{
            position: 'absolute',
            top: -stroke + (stroke - dotSize) / 2,
            left: (size - stroke * 2 - dotSize) / 2,
            width: dotSize,
            height: dotSize,
            borderRadius: dotSize / 2,
            backgroundColor: theme.accent,
          }}
        />
      </Animated.View>
    </View>
  );
}

export function StarHelmLogo({
  size = 84,
}: {
  theme: ThemePalette;
  size?: number;
}) {
  return (
    <Image
      source={LOGO_ASSET}
      style={{ width: size, height: size, borderRadius: Math.round(size * 0.24) }}
      resizeMode="contain"
    />
  );
}

const styles = StyleSheet.create({
  backdropRoot: {
    flex: 1,
    overflow: 'hidden',
  },
  glassOuter: {
    borderWidth: StyleSheet.hairlineWidth,
    overflow: 'hidden',
    shadowRadius: 18,
    shadowOffset: { width: 0, height: 8 },
    elevation: 0,
  },
  sheen: {
    position: 'absolute',
    top: 0,
    left: 14,
    right: 14,
    height: StyleSheet.hairlineWidth,
    opacity: 0.72,
  },
  btnTopRim: {
    position: 'absolute',
    top: 0,
    left: 12,
    right: 12,
    height: StyleSheet.hairlineWidth,
    backgroundColor: 'rgba(255, 255, 255, 0.26)',
  },
  btnBase: {
    overflow: 'hidden',
    justifyContent: 'center',
    alignItems: 'center',
    paddingHorizontal: 18,
  },
  btnInner: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 5,
  },
  btnLabel: {
    fontWeight: '600',
    letterSpacing: 0.1,
  },
  switchTrack: {
    width: 46,
    height: 26,
    borderRadius: 13,
    borderWidth: StyleSheet.hairlineWidth,
    justifyContent: 'center',
  },
  switchThumb: {
    width: 20,
    height: 20,
    borderRadius: 10,
    shadowColor: '#000000',
    shadowOpacity: 0.25,
    shadowRadius: 3,
    shadowOffset: { width: 0, height: 1 },
    elevation: 2,
  },
});
