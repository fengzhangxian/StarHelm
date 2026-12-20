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
 * Ambient luminous canvas using smooth radial-diffused light mesh so Liquid Glass surfaces
 * refract genuine atmospheric depth with zero hard geometric edges.
 */
export function LiquidBackdrop({
  theme,
  children,
}: {
  theme: ThemePalette;
  children: React.ReactNode;
}) {
  return (
    <View style={[styles.backdropRoot, { backgroundColor: theme.bg }]}>
      <LinearGradient
        colors={theme.bgGradient}
        start={{ x: 0, y: 0 }}
        end={{ x: 1, y: 1 }}
        style={StyleSheet.absoluteFill}
      />
      {/* Theme-native directional atmospheric refraction (adapts to emerald, amber, violet, warm paper, celadon...) */}
      <LinearGradient
        colors={[theme.orb1, 'transparent']}
        start={{ x: 0.05, y: 0 }}
        end={{ x: 0.82, y: 0.52 }}
        style={StyleSheet.absoluteFill}
        pointerEvents="none"
      />
      <LinearGradient
        colors={['transparent', theme.orb2]}
        start={{ x: 0.18, y: 0.42 }}
        end={{ x: 1, y: 0.96 }}
        style={StyleSheet.absoluteFill}
        pointerEvents="none"
      />
      <LinearGradient
        colors={[theme.orb3, 'transparent']}
        start={{ x: 0, y: 0.95 }}
        end={{ x: 0.72, y: 0.42 }}
        style={StyleSheet.absoluteFill}
        pointerEvents="none"
      />
      {children}
    </View>
  );
}

/**
 * On Android with `dimezisBlurView` active, `BlurView` already composites a ~30% tint overlay.
 * Lowering the container surface alpha avoids double-tinting so frosted glass stays crystal-clear
 * and translucent rather than washed-out opaque.
 */
export function resolveAndroidBlurSurfaceBg(
  color: string,
  mode: 'dark' | 'light',
  strong = false,
): string {
  const targetAlpha = mode === 'dark' ? (strong ? 0.42 : 0.34) : strong ? 0.56 : 0.50;
  const m = color.match(/^rgba\(\s*(\d+)\s*,\s*(\d+)\s*,\s*(\d+)\s*,\s*([0-9.]+)\s*\)$/i);
  if (m) {
    const existingAlpha = Number(m[4]);
    const finalAlpha = Number.isFinite(existingAlpha)
      ? Math.min(existingAlpha, targetAlpha)
      : targetAlpha;
    return `rgba(${m[1]}, ${m[2]}, ${m[3]}, ${finalAlpha})`;
  }
  return mode === 'dark'
    ? `rgba(18, 22, 34, ${targetAlpha})`
    : `rgba(255, 255, 255, ${targetAlpha})`;
}

/**
 * Shared real backdrop blur layer for both iOS (UIBlurEffect) and Android (dimezisBlurView).
 * Keep inside an `overflow: 'hidden'` container so native blur clips strictly to borderRadius.
 */
export function GlassBlurLayer({
  theme,
  strong = false,
}: {
  theme: ThemePalette;
  strong?: boolean;
}) {
  if (Platform.OS !== 'ios' && Platform.OS !== 'android') return null;
  const intensity =
    Platform.OS === 'android'
      ? strong
        ? Math.min(48, theme.blurIntensity + 14)
        : theme.blurIntensity
      : strong
        ? Math.min(54, theme.blurIntensity + 14)
        : theme.blurIntensity;

  return (
    <BlurView
      pointerEvents="none"
      intensity={intensity}
      tint={theme.blurTint}
      experimentalBlurMethod={Platform.OS === 'android' ? 'dimezisBlurView' : undefined}
      blurReductionFactor={Platform.OS === 'android' ? 4 : undefined}
      style={StyleSheet.absoluteFill}
    />
  );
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
  blur = true,
  radius = RADIUS.lg,
  children,
}: {
  theme: ThemePalette;
  style?: StyleProp<ViewStyle>;
  contentStyle?: StyleProp<ViewStyle>;
  strong?: boolean;
  blur?: boolean;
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
    Platform.OS === 'android' && blur
      ? resolveAndroidBlurSurfaceBg(rawSurfaceBg, theme.mode, strong)
      : rawSurfaceBg;

  return (
    <View
      style={[
        styles.glassOuter,
        {
          borderRadius: radius,
          borderColor: theme.glassBorder,
          backgroundColor: surfaceBg,
          shadowColor: theme.shadowColor,
          shadowOpacity: theme.mode === 'dark' ? 0.32 : 0.11,
        },
        webGlass,
        style,
      ]}
    >
      {blur && <GlassBlurLayer theme={theme} strong={strong} />}
      <GlassTopSheen theme={theme} />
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
  variant?: 'primary' | 'glass' | 'danger' | 'success' | 'warn';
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

  const textColor =
    variant === 'primary'
      ? theme.accentFg
      : variant === 'danger'
        ? theme.err
        : variant === 'success'
          ? theme.ok
          : variant === 'warn'
            ? theme.warn
            : theme.text1;

  const bgColor =
    variant === 'danger'
      ? theme.errSoft
      : variant === 'success'
        ? theme.okSoft
        : variant === 'warn'
          ? theme.warnSoft
          : theme.glassBg;

  const borderColor =
    variant === 'danger'
      ? theme.errBorder
      : variant === 'success'
        ? theme.okBorder
        : variant === 'warn'
          ? theme.warnBorder
          : theme.glassBorder;

  return (
    <Animated.View style={[{ transform: [{ scale }], opacity: disabled ? 0.45 : 1 }, style]}>
      <Pressable
        disabled={disabled}
        onPressIn={() => animateTo(0.968)}
        onPressOut={() => animateTo(1)}
        onPress={handlePress}
        style={[
          styles.btnBase,
          { height, borderRadius, paddingHorizontal: padH },
          variant === 'primary'
            ? {
                shadowColor: theme.accent,
                shadowOpacity: Platform.OS === 'ios' ? 0.34 : 0,
                shadowRadius: 14,
                shadowOffset: { width: 0, height: 6 },
                elevation: 0,
              }
            : {
                backgroundColor: bgColor,
                borderWidth: 1,
                borderColor,
              },
        ]}
      >
        {variant === 'primary' && (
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
            backgroundColor: value ? theme.accentFg : theme.text2,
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
  orbTopLeft: {
    position: 'absolute',
    top: -110,
    left: -80,
    width: 310,
    height: 310,
    borderRadius: 155,
  },
  orbMidRight: {
    position: 'absolute',
    top: '30%',
    right: -110,
    width: 280,
    height: 280,
    borderRadius: 140,
  },
  orbBottomLeft: {
    position: 'absolute',
    bottom: -90,
    left: -60,
    width: 260,
    height: 260,
    borderRadius: 130,
  },
  glassOuter: {
    borderWidth: 1,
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
    height: 1,
    opacity: 0.85,
  },
  btnTopRim: {
    position: 'absolute',
    top: 0,
    left: 12,
    right: 12,
    height: 1,
    backgroundColor: 'rgba(255, 255, 255, 0.36)',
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
  logoWrap: {
    alignItems: 'center',
    justifyContent: 'center',
  },
  logoHalo: {
    position: 'absolute',
    opacity: 0.35,
  },
  switchTrack: {
    width: 46,
    height: 26,
    borderRadius: 13,
    borderWidth: 1,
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
