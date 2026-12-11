import React, { useRef } from 'react';
import {
  Animated,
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
const AMBIENT_DARK = require('../../assets/ambient-dark.png');
const AMBIENT_LIGHT = require('../../assets/ambient-light.png');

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
      <Image
        source={theme.mode === 'dark' ? AMBIENT_DARK : AMBIENT_LIGHT}
        style={StyleSheet.absoluteFill}
        resizeMode="cover"
      />
      {children}
    </View>
  );
}

/**
 * Authentic Liquid Glass panel with real backdrop blur, frosted tint, outer hairline rim,
 * and delicate top-edge specular sheen.
 */
export function GlassSurface({
  theme,
  style,
  contentStyle,
  strong = false,
  radius = RADIUS.lg,
  children,
}: {
  theme: ThemePalette;
  style?: StyleProp<ViewStyle>;
  contentStyle?: StyleProp<ViewStyle>;
  strong?: boolean;
  radius?: number;
  children: React.ReactNode;
}) {
  const webGlass =
    Platform.OS === 'web'
      ? ({
          backdropFilter: 'blur(24px) saturate(165%)',
          WebkitBackdropFilter: 'blur(24px) saturate(165%)',
        } as unknown as ViewStyle)
      : null;

  return (
    <View
      style={[
        styles.glassOuter,
        {
          borderRadius: radius,
          borderColor: theme.glassBorder,
          backgroundColor: strong ? theme.glassBgStrong : theme.glassBg,
          shadowColor: theme.mode === 'dark' ? '#000000' : '#476499',
          shadowOpacity: theme.mode === 'dark' ? 0.34 : 0.12,
        },
        webGlass,
        style,
      ]}
    >
      {Platform.OS === 'ios' && (
        <BlurView
          intensity={strong ? theme.blurIntensity + 12 : theme.blurIntensity}
          tint={theme.blurTint}
          style={StyleSheet.absoluteFill}
        />
      )}
      {/* Razor-crisp 1px top specular catchlight */}
      <View
        pointerEvents="none"
        style={[
          styles.sheen,
          {
            backgroundColor: theme.glassHighlight,
          },
        ]}
      />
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

  const height = size === 'lg' ? 54 : size === 'sm' ? 36 : 44;
  const fontSize = size === 'lg' ? 16 : size === 'sm' ? 13 : 14.5;
  const iconSize = size === 'lg' ? 19 : size === 'sm' ? 15 : 17;
  const borderRadius = size === 'sm' ? RADIUS.pill : RADIUS.md;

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
      ? 'rgba(251, 113, 133, 0.28)'
      : variant === 'success'
        ? 'rgba(52, 211, 153, 0.28)'
        : variant === 'warn'
          ? 'rgba(251, 191, 36, 0.28)'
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
          { height, borderRadius },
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
 * Branded StarHelm Logo emblem framed in a luminous Liquid Glass pedestal.
 */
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
    left: 16,
    right: 16,
    height: 1,
    opacity: 0.55,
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
    gap: 8,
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
});
