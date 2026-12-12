import React, { useEffect, useRef } from 'react';
import { Animated, Easing, StyleSheet, Text, View } from 'react-native';
import { Ionicons } from '@expo/vector-icons';
import { GlassButton, GlassSurface, StarHelmLogo } from '../components/LiquidGlass';
import { RADIUS, type ThemePalette } from '../theme';

interface WelcomeScreenProps {
  theme: ThemePalette;
  onStartScan: () => void;
  onStartPaste: () => void;
}

const HIGHLIGHTS: Array<{ icon: keyof typeof Ionicons.glyphMap; label: string }> = [
  { icon: 'wifi-outline', label: '局域网直连' },
  { icon: 'cloud-done-outline', label: '中继自动穿透' },
  { icon: 'shield-checkmark-outline', label: '端到端加密' },
];

export function WelcomeScreen({ theme, onStartScan, onStartPaste }: WelcomeScreenProps) {
  const heroAnim = useRef(new Animated.Value(0)).current;
  const dockAnim = useRef(new Animated.Value(0)).current;

  useEffect(() => {
    Animated.stagger(110, [
      Animated.timing(heroAnim, {
        toValue: 1,
        duration: 420,
        easing: Easing.out(Easing.cubic),
        useNativeDriver: true,
      }),
      Animated.timing(dockAnim, {
        toValue: 1,
        duration: 420,
        easing: Easing.out(Easing.cubic),
        useNativeDriver: true,
      }),
    ]).start();
  }, [heroAnim, dockAnim]);

  return (
    <View style={styles.root}>
      {/* Upper hero zone */}
      <Animated.View
        style={[
          styles.hero,
          {
            opacity: heroAnim,
            transform: [
              {
                translateY: heroAnim.interpolate({ inputRange: [0, 1], outputRange: [14, 0] }),
              },
            ],
          },
        ]}
      >
        <StarHelmLogo theme={theme} size={96} />

        <View style={styles.brandBlock}>
          <Text style={[styles.brandName, { color: theme.text1 }]}>星舵 StarHelm</Text>
          <Text style={[styles.tagline, { color: theme.text2 }]}>
            随时掌控电脑上的 AI 研发任务
          </Text>
        </View>

        {/* Compact 3-chip Liquid Glass capability strip */}
        <View style={styles.chips}>
          {HIGHLIGHTS.map(h => (
            <GlassSurface key={h.label} theme={theme} radius={RADIUS.pill} style={styles.chipWrap}>
              <View style={styles.chipInner}>
                <Ionicons name={h.icon} size={14} color={theme.accent} />
                <Text style={[styles.chipText, { color: theme.text2 }]}>{h.label}</Text>
              </View>
            </GlassSurface>
          ))}
        </View>
      </Animated.View>

      {/* Bottom Liquid Glass action card */}
      <Animated.View
        style={{
          opacity: dockAnim,
          transform: [
            {
              translateY: dockAnim.interpolate({ inputRange: [0, 1], outputRange: [18, 0] }),
            },
          ],
        }}
      >
        <GlassSurface theme={theme} strong radius={RADIUS.xl} style={styles.dockCard}>
          <View style={styles.dockInner}>
            <GlassButton
              theme={theme}
              variant="primary"
              size="lg"
              icon="qr-code-outline"
              label="扫码连接电脑"
              onPress={onStartScan}
            />

            <GlassButton
              theme={theme}
              variant="glass"
              size="lg"
              icon="link-outline"
              label="粘贴配对链接"
              onPress={onStartPaste}
            />
          </View>
        </GlassSurface>
      </Animated.View>
    </View>
  );
}

const styles = StyleSheet.create({
  root: {
    flex: 1,
    paddingHorizontal: 22,
    paddingTop: 48,
    paddingBottom: 28,
    justifyContent: 'space-between',
  },
  hero: {
    flex: 1,
    alignItems: 'center',
    justifyContent: 'center',
    gap: 24,
  },
  brandBlock: {
    alignItems: 'center',
    gap: 8,
  },
  brandName: {
    fontSize: 30,
    fontWeight: '700',
    letterSpacing: -0.6,
  },
  tagline: {
    fontSize: 15,
    fontWeight: '400',
    letterSpacing: 0.1,
    textAlign: 'center',
  },
  chips: {
    flexDirection: 'row',
    flexWrap: 'wrap',
    justifyContent: 'center',
    gap: 8,
    marginTop: 4,
  },
  chipWrap: {},
  chipInner: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 12,
    paddingVertical: 7,
  },
  chipText: {
    fontSize: 12.5,
    fontWeight: '500',
  },
  dockCard: {
    width: '100%',
  },
  dockInner: {
    padding: 20,
    gap: 12,
  },
  stepRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 10,
    marginBottom: 4,
  },
  stepDot: {
    width: 30,
    height: 30,
    borderRadius: 15,
    alignItems: 'center',
    justifyContent: 'center',
  },
  stepText: {
    flex: 1,
    fontSize: 13,
    lineHeight: 19,
  },
});
