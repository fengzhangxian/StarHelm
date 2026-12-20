import React, { useEffect, useRef, useState } from 'react';
import { Animated, Easing, Platform, StyleSheet, Text, View } from 'react-native';
import { LinearGradient } from 'expo-linear-gradient';
import { LiquidBackdrop } from './LiquidGlass';
import { RADIUS, type ThemePalette } from '../theme';

interface BootSplashProps {
  theme: ThemePalette;
  ready: boolean;
  statusText: string;
  onFinish: () => void;
}

const STARS: Array<{ left: `${number}%`; top: `${number}%`; size: number; accent?: boolean }> = [
  { left: '14%', top: '22%', size: 2.5 },
  { left: '28%', top: '71%', size: 2, accent: true },
  { left: '78%', top: '18%', size: 3 },
  { left: '84%', top: '67%', size: 2.2, accent: true },
  { left: '62%', top: '81%', size: 2 },
  { left: '38%', top: '15%', size: 2.4 },
  { left: '90%', top: '42%', size: 2 },
  { left: '10%', top: '55%', size: 2.2 },
];

const CARDINAL_TICKS = [0, 45, 90, 135, 180, 225, 270, 315];

/**
 * Bespoke Theme-Adaptive StarHelm Astrolabe Boot Splash (matching Desktop's iconic boot stage):
 * Dual expanding ripples, counter-rotating compass & orbital rings, pulsing North Star core,
 * gliding progress bar, and zero-flicker zoom/fade dismissal once hydration & initial sync finish.
 */
export function BootSplash({ theme, ready, statusText, onFinish }: BootSplashProps) {
  const outerSpin = useRef(new Animated.Value(0)).current;
  const midSpin = useRef(new Animated.Value(0)).current;
  const ripple1 = useRef(new Animated.Value(0)).current;
  const ripple2 = useRef(new Animated.Value(0)).current;
  const coreBeat = useRef(new Animated.Value(0)).current;
  const progGlide = useRef(new Animated.Value(0)).current;
  const progFill = useRef(new Animated.Value(0)).current;
  const riseIn = useRef(new Animated.Value(0)).current;
  const exitAnim = useRef(new Animated.Value(0)).current;

  const mountedAtRef = useRef(Date.now());
  const dismissedRef = useRef(false);
  const [exiting, setExiting] = useState(false);
  const onFinishRef = useRef(onFinish);
  onFinishRef.current = onFinish;

  // Continuous ambient GPU-accelerated orbital & pulse animations
  useEffect(() => {
    const aOuter = Animated.loop(
      Animated.timing(outerSpin, {
        toValue: 1,
        duration: 22000,
        easing: Easing.linear,
        useNativeDriver: true,
      }),
    );
    const aMid = Animated.loop(
      Animated.timing(midSpin, {
        toValue: 1,
        duration: 8000,
        easing: Easing.linear,
        useNativeDriver: true,
      }),
    );
    const aBeat = Animated.loop(
      Animated.sequence([
        Animated.timing(coreBeat, {
          toValue: 1,
          duration: 1100,
          easing: Easing.inOut(Easing.ease),
          useNativeDriver: true,
        }),
        Animated.timing(coreBeat, {
          toValue: 0,
          duration: 1100,
          easing: Easing.inOut(Easing.ease),
          useNativeDriver: true,
        }),
      ]),
    );
    const aRip1 = Animated.loop(
      Animated.timing(ripple1, {
        toValue: 1,
        duration: 2800,
        easing: Easing.out(Easing.cubic),
        useNativeDriver: true,
      }),
    );
    const aRip2 = Animated.sequence([
      Animated.delay(1400),
      Animated.loop(
        Animated.timing(ripple2, {
          toValue: 1,
          duration: 2800,
          easing: Easing.out(Easing.cubic),
          useNativeDriver: true,
        }),
      ),
    ]);
    const aGlide = Animated.loop(
      Animated.timing(progGlide, {
        toValue: 1,
        duration: 1350,
        easing: Easing.inOut(Easing.cubic),
        useNativeDriver: true,
      }),
    );
    const aRise = Animated.timing(riseIn, {
      toValue: 1,
      duration: 520,
      easing: Easing.out(Easing.cubic),
      useNativeDriver: true,
    });

    aOuter.start();
    aMid.start();
    aBeat.start();
    aRip1.start();
    aRip2.start();
    aGlide.start();
    aRise.start();

    return () => {
      aOuter.stop();
      aMid.stop();
      aBeat.stop();
      aRip1.stop();
      aRip2.stop();
      aGlide.stop();
      aRise.stop();
    };
  }, []);

  // Graceful minimum display time (~850ms) + 100% progress snap + silky scale-fade reveal
  useEffect(() => {
    if (!ready || dismissedRef.current) return;
    dismissedRef.current = true;
    const elapsed = Date.now() - mountedAtRef.current;
    const minWait = Math.max(0, 820 - elapsed);

    let done = false;
    const finishOnce = () => {
      if (done) return;
      done = true;
      onFinishRef.current();
    };
    const fallbackTimer = setTimeout(finishOnce, minWait + 950);

    const t1 = setTimeout(() => {
      Animated.timing(progFill, {
        toValue: 1,
        duration: 210,
        easing: Easing.out(Easing.cubic),
        useNativeDriver: true,
      }).start(() => {
        setExiting(true);
        Animated.timing(exitAnim, {
          toValue: 1,
          duration: 360,
          easing: Easing.out(Easing.cubic),
          useNativeDriver: true,
        }).start(() => {
          finishOnce();
        });
      });
    }, minWait);

    return () => {
      clearTimeout(t1);
      clearTimeout(fallbackTimer);
    };
  }, [ready]);

  const outerDeg = outerSpin.interpolate({ inputRange: [0, 1], outputRange: ['0deg', '360deg'] });
  const midDeg = midSpin.interpolate({ inputRange: [0, 1], outputRange: ['360deg', '0deg'] });
  const rip1Scale = ripple1.interpolate({ inputRange: [0, 1], outputRange: [0.56, 1.48] });
  const rip1Op = ripple1.interpolate({ inputRange: [0, 0.15, 1], outputRange: [0, 0.55, 0] });
  const rip2Scale = ripple2.interpolate({ inputRange: [0, 1], outputRange: [0.56, 1.48] });
  const rip2Op = ripple2.interpolate({ inputRange: [0, 0.15, 1], outputRange: [0, 0.55, 0] });
  const haloScale = coreBeat.interpolate({ inputRange: [0, 1], outputRange: [0.92, 1.1] });
  const haloOp = coreBeat.interpolate({ inputRange: [0, 1], outputRange: [0.55, 0.95] });
  const diamondScale = coreBeat.interpolate({ inputRange: [0, 1], outputRange: [1, 1.07] });
  const glideX = progGlide.interpolate({ inputRange: [0, 1], outputRange: [-40, 224] });
  const riseY = riseIn.interpolate({ inputRange: [0, 1], outputRange: [10, 0] });

  const rootOpacity = exitAnim.interpolate({ inputRange: [0, 1], outputRange: [1, 0] });
  const rootScale = exitAnim.interpolate({ inputRange: [0, 1], outputRange: [1, 1.045] });

  const monoFont = Platform.select({ ios: 'Menlo', android: 'monospace', default: 'monospace' });
  const cometTip = theme.mode === 'dark' ? '#FFFFFF' : theme.accent;

  return (
    <Animated.View
      pointerEvents={exiting ? 'none' : 'auto'}
      style={[
        styles.overlay,
        {
          opacity: rootOpacity,
          transform: [{ scale: rootScale }],
        },
      ]}
    >
      <LiquidBackdrop theme={theme}>
        {/* Ambient starfield */}
        <View style={StyleSheet.absoluteFill} pointerEvents="none">
          {STARS.map((s, idx) => (
            <View
              key={idx}
              style={{
                position: 'absolute',
                left: s.left,
                top: s.top,
                width: s.size,
                height: s.size,
                borderRadius: s.size / 2,
                backgroundColor: s.accent ? theme.accent : theme.text2,
                opacity: theme.mode === 'dark' ? 0.45 : 0.24,
              }}
            />
          ))}
        </View>

        <View style={styles.stage}>
          {/* 180x180 Astrolabe Emblem */}
          <View style={styles.astrolabe}>
            {/* Expanding radar ripples */}
            <Animated.View
              style={[
                styles.ripple,
                {
                  borderColor: theme.accent,
                  opacity: rip1Op,
                  transform: [{ scale: rip1Scale }],
                },
              ]}
            />
            <Animated.View
              style={[
                styles.ripple,
                {
                  borderColor: theme.accent,
                  opacity: rip2Op,
                  transform: [{ scale: rip2Scale }],
                },
              ]}
            />

            {/* Breathing core radial halo */}
            <Animated.View
              style={[
                styles.coreHalo,
                {
                  backgroundColor: theme.accentSoft,
                  opacity: haloOp,
                  transform: [{ scale: haloScale }],
                },
              ]}
            />

            {/* Outer clockwise rotating compass degree ring */}
            <Animated.View style={[styles.ringOuterWrap, { transform: [{ rotate: outerDeg }] }]}>
              <View style={[styles.ringOuterDashed, { borderColor: theme.accentBorder }]} />
              <View style={[styles.ringOuterInner, { borderColor: theme.border }]} />
              {CARDINAL_TICKS.map(deg => (
                <View
                  key={deg}
                  style={[styles.tickHolder, { transform: [{ rotate: `${deg}deg` }] }]}
                >
                  <View style={[styles.tickMark, { backgroundColor: theme.accent }]} />
                </View>
              ))}
            </Animated.View>

            {/* Mid counter-rotating orbital track with satellite beacon */}
            <Animated.View style={[styles.ringMidWrap, { transform: [{ rotate: midDeg }] }]}>
              <View style={[styles.ringMidCircle, { borderColor: theme.accentBorder }]} />
              <View style={[styles.satBeaconHalo, { backgroundColor: theme.accentSoft }]}>
                <View style={[styles.satBeacon, { backgroundColor: theme.accent }]} />
              </View>
              <View style={[styles.satSubDot, { backgroundColor: theme.text2 }]} />
            </Animated.View>

            {/* Iconic 4-point cardinal helm spokes + inner ring + North Star diamond core */}
            <View style={styles.emblemCore}>
              <View style={[styles.spokeVTop, { backgroundColor: theme.accent }]} />
              <View style={[styles.spokeVBot, { backgroundColor: theme.accent }]} />
              <View style={[styles.spokeHLeft, { backgroundColor: theme.accent }]} />
              <View style={[styles.spokeHRight, { backgroundColor: theme.accent }]} />
              <View style={[styles.helmCircle, { borderColor: theme.text2 }]} />
              <Animated.View
                style={[
                  styles.diamond,
                  {
                    backgroundColor: theme.accent,
                    shadowColor: theme.accent,
                    transform: [{ rotate: '45deg' }, { scale: diamondScale }],
                  },
                ]}
              >
                <View style={[styles.diamondCenterDot, { backgroundColor: theme.accentFg }]} />
              </Animated.View>
            </View>
          </View>

          {/* Brand Lockup */}
          <Animated.View
            style={[
              styles.brandWrap,
              { opacity: riseIn, transform: [{ translateY: riseY }] },
            ]}
          >
            <View style={styles.brandRow}>
              <Text style={[styles.title, { color: theme.text1 }]}>星舵</Text>
              <Text style={[styles.subEn, { color: theme.accent, fontFamily: monoFont }]}>
                STARHELM
              </Text>
            </View>
            <Text style={[styles.tagline, { color: theme.text2 }]}>
              多智能体研发与任务调度驾驶舱
            </Text>
          </Animated.View>

          {/* Gliding Progress Track -> snaps full on ready */}
          <View style={[styles.progTrack, { backgroundColor: theme.border }]}>
            {!ready ? (
              <Animated.View style={[styles.progBarGlide, { transform: [{ translateX: glideX }] }]}>
                <LinearGradient
                  colors={[theme.accentSoft, theme.accent, cometTip]}
                  start={{ x: 0, y: 0.5 }}
                  end={{ x: 1, y: 0.5 }}
                  style={StyleSheet.absoluteFill}
                />
              </Animated.View>
            ) : (
              <Animated.View
                style={[
                  styles.progBarFull,
                  {
                    backgroundColor: theme.accent,
                    transform: [{ scaleX: progFill }],
                  },
                ]}
              />
            )}
          </View>

          {/* Live Stage Status Readout */}
          <Text style={[styles.statusTxt, { color: theme.text3 }]} numberOfLines={1}>
            {statusText}
          </Text>
        </View>
      </LiquidBackdrop>
    </Animated.View>
  );
}

const styles = StyleSheet.create({
  overlay: {
    ...StyleSheet.absoluteFillObject,
    zIndex: 999,
  },
  stage: {
    flex: 1,
    alignItems: 'center',
    justifyContent: 'center',
    paddingHorizontal: 28,
    gap: 10,
  },
  astrolabe: {
    width: 180,
    height: 180,
    alignItems: 'center',
    justifyContent: 'center',
    marginBottom: 8,
  },
  ripple: {
    position: 'absolute',
    width: 124,
    height: 124,
    borderRadius: 62,
    borderWidth: 1,
  },
  coreHalo: {
    position: 'absolute',
    width: 128,
    height: 128,
    borderRadius: 64,
  },
  ringOuterWrap: {
    position: 'absolute',
    width: 172,
    height: 172,
    alignItems: 'center',
    justifyContent: 'center',
  },
  ringOuterDashed: {
    position: 'absolute',
    width: 158,
    height: 158,
    borderRadius: 79,
    borderWidth: 1.2,
    borderStyle: 'dashed',
  },
  ringOuterInner: {
    position: 'absolute',
    width: 140,
    height: 140,
    borderRadius: 70,
    borderWidth: 1,
  },
  tickHolder: {
    position: 'absolute',
    width: 172,
    height: 172,
    alignItems: 'center',
  },
  tickMark: {
    width: 2,
    height: 8,
    borderRadius: 1,
    opacity: 0.9,
  },
  ringMidWrap: {
    position: 'absolute',
    width: 112,
    height: 112,
    alignItems: 'center',
    justifyContent: 'center',
  },
  ringMidCircle: {
    position: 'absolute',
    width: 108,
    height: 108,
    borderRadius: 54,
    borderWidth: 1.4,
    borderStyle: 'dashed',
  },
  satBeaconHalo: {
    position: 'absolute',
    right: -6,
    width: 15,
    height: 15,
    borderRadius: 7.5,
    alignItems: 'center',
    justifyContent: 'center',
  },
  satBeacon: {
    width: 7,
    height: 7,
    borderRadius: 3.5,
  },
  satSubDot: {
    position: 'absolute',
    left: -1.5,
    width: 4.5,
    height: 4.5,
    borderRadius: 2.25,
    opacity: 0.7,
  },
  emblemCore: {
    width: 110,
    height: 110,
    alignItems: 'center',
    justifyContent: 'center',
  },
  helmCircle: {
    position: 'absolute',
    width: 72,
    height: 72,
    borderRadius: 36,
    borderWidth: 3,
    opacity: 0.5,
  },
  spokeVTop: {
    position: 'absolute',
    top: 2,
    width: 6,
    height: 25,
    borderRadius: 3,
  },
  spokeVBot: {
    position: 'absolute',
    bottom: 2,
    width: 6,
    height: 25,
    borderRadius: 3,
  },
  spokeHLeft: {
    position: 'absolute',
    left: 2,
    width: 25,
    height: 6,
    borderRadius: 3,
  },
  spokeHRight: {
    position: 'absolute',
    right: 2,
    width: 25,
    height: 6,
    borderRadius: 3,
  },
  diamond: {
    width: 32,
    height: 32,
    borderRadius: 4,
    alignItems: 'center',
    justifyContent: 'center',
    shadowOpacity: 0.45,
    shadowRadius: 12,
    shadowOffset: { width: 0, height: 0 },
  },
  diamondCenterDot: {
    width: 9,
    height: 9,
    borderRadius: 4.5,
  },
  brandWrap: {
    alignItems: 'center',
    gap: 6,
  },
  brandRow: {
    flexDirection: 'row',
    alignItems: 'baseline',
    gap: 9,
  },
  title: {
    fontSize: 26,
    fontWeight: '800',
    letterSpacing: 2,
  },
  subEn: {
    fontSize: 12.5,
    fontWeight: '700',
    letterSpacing: 3.6,
  },
  tagline: {
    fontSize: 12.5,
    letterSpacing: 0.4,
  },
  progTrack: {
    width: 224,
    height: 3,
    borderRadius: RADIUS.pill,
    overflow: 'hidden',
    marginTop: 10,
  },
  progBarGlide: {
    width: 108,
    height: '100%',
    borderRadius: RADIUS.pill,
    overflow: 'hidden',
  },
  progBarFull: {
    width: '100%',
    height: '100%',
    borderRadius: RADIUS.pill,
  },
  statusTxt: {
    fontSize: 11.5,
    minHeight: 16,
    fontVariant: ['tabular-nums'],
  },
});
