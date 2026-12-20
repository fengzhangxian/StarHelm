import React, { useEffect, useRef, useState } from 'react';
import {
  ActivityIndicator,
  Animated,
  BackHandler,
  KeyboardAvoidingView,
  Platform,
  Pressable,
  StyleSheet,
  Text,
  TextInput,
  View,
} from 'react-native';
import { CameraView, useCameraPermissions } from 'expo-camera';
import { StatusBar } from 'expo-status-bar';
import * as Haptics from 'expo-haptics';
import { Ionicons } from '@expo/vector-icons';
import { useSafeAreaInsets } from 'react-native-safe-area-context';
import { confirmCode6, decodeB64Url, parseQRPairingURI } from '../crypto/e2ee';
import { GlassButton, GlassSurface } from '../components/LiquidGlass';
import { RADIUS, type ThemePalette } from '../theme';
import type { QRPairingPayload } from '../types';

interface PairScannerScreenProps {
  theme: ThemePalette;
  devicePub: Uint8Array;
  initialMode?: 'scan' | 'paste';
  onCancel: () => void;
  onPair: (qr: QRPairingPayload) => Promise<void>;
}

const FRAME_SIZE = 256;

export function PairScannerScreen({
  theme,
  devicePub,
  initialMode = 'scan',
  onCancel,
  onPair,
}: PairScannerScreenProps) {
  const insets = useSafeAreaInsets();
  const [perm, requestPerm] = useCameraPermissions();
  const [pasteMode, setPasteMode] = useState(Platform.OS === 'web' || initialMode === 'paste');
  const [torch, setTorch] = useState(false);
  const [zoom, setZoom] = useState(0);
  const [rawUri, setRawUri] = useState('');
  const [busy, setBusy] = useState(false);
  const [statusText, setStatusText] = useState('');
  const [code6, setCode6] = useState('');
  const [err, setErr] = useState('');

  const scanLockRef = useRef(false);
  const abortCancelRef = useRef(false);
  const pairGenRef = useRef(0);
  const scanLineAnim = useRef(new Animated.Value(0)).current;

  useEffect(() => {
    return () => {
      pairGenRef.current += 1;
      abortCancelRef.current = true;
    };
  }, []);

  // Always allow Android hardware Back button to exit scanner cleanly
  useEffect(() => {
    const sub = BackHandler.addEventListener('hardwareBackPress', () => {
      pairGenRef.current += 1;
      abortCancelRef.current = true;
      onCancel();
      return true;
    });
    return () => sub.remove();
  }, [onCancel]);

  // Smooth animated scanning laser beam inside viewfinder
  useEffect(() => {
    if (pasteMode || busy || code6) return;
    const loop = Animated.loop(
      Animated.sequence([
        Animated.timing(scanLineAnim, { toValue: 1, duration: 1900, useNativeDriver: true }),
        Animated.timing(scanLineAnim, { toValue: 0, duration: 1900, useNativeDriver: true }),
      ]),
    );
    loop.start();
    return () => loop.stop();
  }, [pasteMode, busy, code6, scanLineAnim]);

  const resetScanner = () => {
    pairGenRef.current += 1;
    abortCancelRef.current = false;
    scanLockRef.current = false;
    setBusy(false);
    setCode6('');
    setStatusText('');
    setErr('');
  };

  const handlePayload = async (text: string, fromCamera = false) => {
    if (scanLockRef.current || busy) return;
    const trimmed = String(text || '').trim();
    if (!trimmed) return;

    const myGen = ++pairGenRef.current;
    scanLockRef.current = true;
    abortCancelRef.current = false;
    setErr('');

    let qr: QRPairingPayload;
    try {
      qr = parseQRPairingURI(trimmed);
    } catch (e) {
      Haptics.notificationAsync(Haptics.NotificationFeedbackType.Error).catch(() => {});
      setErr(
        fromCamera
          ? '未识别为星舵配对码，请对准电脑「设置 → 移动连接」中的二维码'
          : e instanceof Error
            ? e.message
            : '配对链接格式无效',
      );
      setTimeout(() => {
        if (pairGenRef.current === myGen) {
          scanLockRef.current = false;
        }
      }, 1500);
      return;
    }

    Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Medium).catch(() => {});
    setBusy(true);
    setStatusText(`已识别「${qr.hostName || '星舵电脑'}」· 正在加密配对…`);

    try {
      if (qr.requireCode6) {
        setCode6(confirmCode6(decodeB64Url(qr.hostPubKey), devicePub, qr.pairCode));
      }
      await onPair(qr);
      if (pairGenRef.current !== myGen || abortCancelRef.current) return;
      Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
    } catch (e) {
      if (pairGenRef.current !== myGen || abortCancelRef.current) return;
      Haptics.notificationAsync(Haptics.NotificationFeedbackType.Error).catch(() => {});
      setCode6('');
      setStatusText('');
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      if (pairGenRef.current === myGen) {
        setBusy(false);
        setTimeout(() => {
          if (pairGenRef.current === myGen) {
            scanLockRef.current = false;
          }
        }, 800);
      }
    }
  };

  const scanTranslateY = scanLineAnim.interpolate({
    inputRange: [0, 1],
    outputRange: [12, FRAME_SIZE - 14],
  });

  const isCameraActive = !pasteMode && !code6 && Boolean(perm?.granted);
  const hudTheme: ThemePalette = isCameraActive
    ? {
        ...theme,
        mode: 'dark',
        blurTint: 'dark',
        glassBg: 'rgba(12, 16, 24, 0.56)',
        glassBgStrong: 'rgba(12, 16, 24, 0.70)',
        glassBorder: 'rgba(255, 255, 255, 0.16)',
        glassHighlight: 'rgba(255, 255, 255, 0.20)',
        border: 'rgba(255, 255, 255, 0.14)',
        text1: '#F8FAFC',
        text2: '#CBD5E1',
        text3: '#94A3B8',
        accentSoft: 'rgba(255, 255, 255, 0.16)',
      }
    : theme;
  const hudAccent = isCameraActive && theme.mode === 'light' ? '#93C5FD' : theme.accent;

  return (
    <KeyboardAvoidingView
      style={styles.root}
      behavior={Platform.OS === 'ios' ? 'padding' : undefined}
    >
      <StatusBar style={isCameraActive || theme.mode === 'dark' ? 'light' : 'dark'} />
      {/* Full-bleed camera background when scanning */}
      {isCameraActive && (
        <View style={StyleSheet.absoluteFill}>
          <CameraView
            style={StyleSheet.absoluteFill}
            facing="back"
            // In expo-camera v16, autofocus="off" enables continuous automatic focus ("on" locks focus once at launch!)
            autofocus="off"
            zoom={zoom}
            enableTorch={torch}
            barcodeScannerSettings={{ barcodeTypes: ['qr'] }}
            onBarcodeScanned={({ data }) => {
              if (data && !scanLockRef.current && !busy) {
                void handlePayload(data, true);
              }
            }}
          />
          {/* Atmospheric dark scrim framing the viewfinder */}
          <View style={styles.maskOverlay} pointerEvents="none">
            <View style={styles.maskTop} />
            <View style={styles.maskMiddleRow}>
              <View style={styles.maskSide} />
              <View style={styles.frameBox}>
                <View style={[styles.corner, styles.cTL, { borderColor: theme.accent }]} />
                <View style={[styles.corner, styles.cTR, { borderColor: theme.accent }]} />
                <View style={[styles.corner, styles.cBL, { borderColor: theme.accent }]} />
                <View style={[styles.corner, styles.cBR, { borderColor: theme.accent }]} />
                {!busy && (
                  <Animated.View
                    style={[
                      styles.scanLine,
                      {
                        backgroundColor: theme.accent,
                        shadowColor: theme.accent,
                        transform: [{ translateY: scanTranslateY }],
                      },
                    ]}
                  />
                )}
              </View>
              <View style={styles.maskSide} />
            </View>
            <View style={styles.maskBottom} />
          </View>
        </View>
      )}

      {/* Always-accessible floating Liquid Glass top navigation */}
      <View style={[styles.topNav, { paddingTop: Math.max(insets.top, 12) + 6 }]}>
        <Pressable
          onPress={() => {
            pairGenRef.current += 1;
            abortCancelRef.current = true;
            onCancel();
          }}
          hitSlop={12}
        >
          <GlassSurface theme={hudTheme} strong radius={RADIUS.pill} style={styles.navPill}>
            <View style={styles.navPillInner}>
              <Ionicons name="chevron-back" size={17} color={hudTheme.text1} />
              <Text style={[styles.navPillTxt, { color: hudTheme.text1 }]}>返回</Text>
            </View>
          </GlassSurface>
        </Pressable>

        <Text
          style={[
            styles.navTitle,
            { color: isCameraActive ? '#F8FAFC' : theme.text1 },
          ]}
        >
          配对星舵电脑
        </Text>

        <Pressable
          onPress={() => {
            resetScanner();
            setPasteMode(v => !v);
          }}
          hitSlop={12}
        >
          <GlassSurface theme={hudTheme} strong radius={RADIUS.pill} style={styles.navPill}>
            <View style={styles.navPillInner}>
              <Ionicons
                name={pasteMode ? 'qr-code-outline' : 'link-outline'}
                size={15}
                color={hudAccent}
              />
              <Text style={[styles.navPillTxt, { color: hudAccent }]}>
                {pasteMode ? '扫码' : '粘贴'}
              </Text>
            </View>
          </GlassSurface>
        </Pressable>
      </View>

      {/* Main body */}
      <View style={styles.body} pointerEvents="box-none">
        {code6 ? (
          <GlassSurface theme={theme} strong radius={RADIUS.xl} style={styles.centerCard}>
            <View style={styles.codeBox}>
              <View style={[styles.iconBadge, { backgroundColor: theme.accentSoft }]}>
                <Ionicons name="shield-checkmark" size={26} color={theme.accent} />
              </View>
              <Text style={[styles.cardTitle, { color: theme.text1 }]}>核对 6 位安全确认码</Text>
              <Text style={[styles.codeTxt, { color: theme.accent }]}>{code6}</Text>
              <View style={styles.statusRow}>
                <ActivityIndicator size="small" color={theme.accent} />
                <Text style={{ color: theme.text2, fontSize: 13 }}>请在电脑端点击「允许配对」…</Text>
              </View>
              <GlassButton
                theme={theme}
                variant="glass"
                size="sm"
                label="取消配对"
                onPress={resetScanner}
                style={{ marginTop: 8 }}
              />
            </View>
          </GlassSurface>
        ) : pasteMode ? (
          <GlassSurface theme={theme} strong radius={RADIUS.xl} style={styles.centerCard}>
            <View style={styles.pasteCard}>
              <Text style={[styles.cardTitle, { color: theme.text1 }]}>粘贴桌面端配对链接</Text>
              <TextInput
                style={[
                  styles.input,
                  {
                    backgroundColor: theme.sub,
                    borderColor: theme.border,
                    color: theme.text1,
                  },
                ]}
                value={rawUri}
                onChangeText={setRawUri}
                placeholder="starhelm://pair?v=1&d=..."
                placeholderTextColor={theme.text3}
                autoCapitalize="none"
                autoCorrect={false}
                multiline
              />
              <GlassButton
                theme={theme}
                variant="primary"
                size="lg"
                icon="checkmark-circle-outline"
                label={busy ? '加密配对中…' : '确认配对'}
                disabled={!rawUri.trim() || busy}
                onPress={() => void handlePayload(rawUri, false)}
              />
            </View>
          </GlassSurface>
        ) : !perm?.granted ? (
          <GlassSurface theme={theme} strong radius={RADIUS.xl} style={styles.centerCard}>
            <View style={styles.permCard}>
              <View style={[styles.iconBadge, { backgroundColor: theme.accentSoft }]}>
                <Ionicons name="camera-outline" size={28} color={theme.accent} />
              </View>
              <Text style={[styles.cardTitle, { color: theme.text1 }]}>需要相机权限以扫码</Text>
              <Text style={[styles.permSub, { color: theme.text2 }]}>
                用于扫描电脑端配对二维码
              </Text>
              <GlassButton
                theme={theme}
                variant="primary"
                size="lg"
                icon="camera"
                label="授权相机并扫码"
                onPress={() => void requestPerm()}
                style={{ width: '100%' }}
              />
              <GlassButton
                theme={theme}
                variant="glass"
                size="md"
                icon="link-outline"
                label="改用粘贴配对链接"
                onPress={() => setPasteMode(true)}
                style={{ width: '100%' }}
              />
            </View>
          </GlassSurface>
        ) : (
          /* Camera active HUD overlays */
          <View style={styles.cameraHud} pointerEvents="box-none">
            {busy && (
              <GlassSurface theme={hudTheme} strong radius={RADIUS.lg} style={styles.busyBanner}>
                <View style={styles.busyInner}>
                  <ActivityIndicator size="small" color={hudAccent} />
                  <Text style={[styles.busyText, { color: hudTheme.text1 }]} numberOfLines={2}>
                    {statusText || '正在加密配对…'}
                  </Text>
                </View>
              </GlassSurface>
            )}

            <View
              style={[
                styles.camBottomDock,
                { paddingBottom: Math.max(insets.bottom, 16) + 12 },
              ]}
            >
              <Text style={styles.camHint}>对准电脑端「设置 → 移动连接」二维码</Text>
              <GlassSurface theme={hudTheme} strong radius={RADIUS.pill} style={styles.camToolBar}>
                <View style={styles.camToolInner}>
                  <Pressable
                    style={[styles.camToolBtn, torch && { backgroundColor: hudTheme.accentSoft }]}
                    onPress={() => {
                      Haptics.selectionAsync().catch(() => {});
                      setTorch(v => !v);
                    }}
                  >
                    <Ionicons
                      name={torch ? 'flashlight' : 'flashlight-outline'}
                      size={18}
                      color={torch ? hudAccent : hudTheme.text1}
                    />
                    <Text style={[styles.camToolTxt, { color: torch ? hudAccent : hudTheme.text1 }]}>
                      {torch ? '关闭手电' : '手电筒'}
                    </Text>
                  </Pressable>
                  <View style={[styles.camToolDiv, { backgroundColor: hudTheme.border }]} />
                  <Pressable
                    style={[styles.camToolBtn, zoom > 0 && { backgroundColor: hudTheme.accentSoft }]}
                    onPress={() => {
                      Haptics.selectionAsync().catch(() => {});
                      setZoom(v => (v > 0 ? 0 : 0.2));
                    }}
                  >
                    <Ionicons
                      name="search-outline"
                      size={17}
                      color={zoom > 0 ? hudAccent : hudTheme.text1}
                    />
                    <Text style={[styles.camToolTxt, { color: zoom > 0 ? hudAccent : hudTheme.text1 }]}>
                      {zoom > 0 ? '1.5×' : '1×'}
                    </Text>
                  </Pressable>
                  <View style={[styles.camToolDiv, { backgroundColor: hudTheme.border }]} />
                  <Pressable
                    style={styles.camToolBtn}
                    onPress={() => {
                      resetScanner();
                      setPasteMode(true);
                    }}
                  >
                    <Ionicons name="clipboard-outline" size={18} color={hudTheme.text1} />
                    <Text style={[styles.camToolTxt, { color: hudTheme.text1 }]}>粘贴链接</Text>
                  </Pressable>
                </View>
              </GlassSurface>
            </View>
          </View>
        )}

        {err ? (
          <GlassSurface
            theme={hudTheme}
            strong
            radius={RADIUS.md}
            style={[styles.errBox, { borderColor: theme.errBorder }]}
          >
            <View style={styles.errInner}>
              <Ionicons name="alert-circle" size={18} color={theme.err} />
              <Text style={[styles.errTxt, { color: theme.err }]}>{err}</Text>
              <Pressable onPress={resetScanner} hitSlop={8}>
                <Text style={{ color: hudTheme.text1, fontSize: 12.5, fontWeight: '600' }}>重试</Text>
              </Pressable>
            </View>
          </GlassSurface>
        ) : null}
      </View>
    </KeyboardAvoidingView>
  );
}

const styles = StyleSheet.create({
  root: { flex: 1 },
  topNav: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    paddingHorizontal: 18,
    paddingTop: 12,
    paddingBottom: 10,
    zIndex: 10,
  },
  navPill: {},
  navPillInner: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 12,
    paddingVertical: 8,
  },
  navPillTxt: {
    fontSize: 13.5,
    fontWeight: '600',
  },
  navTitle: {
    fontSize: 16.5,
    fontWeight: '700',
    letterSpacing: -0.2,
  },
  body: {
    flex: 1,
    paddingHorizontal: 20,
    paddingBottom: 24,
    justifyContent: 'center',
  },
  centerCard: {
    width: '100%',
  },
  pasteCard: {
    padding: 20,
    gap: 14,
  },
  permCard: {
    padding: 24,
    alignItems: 'center',
    gap: 12,
  },
  iconBadge: {
    width: 54,
    height: 54,
    borderRadius: 18,
    alignItems: 'center',
    justifyContent: 'center',
    marginBottom: 2,
  },
  cardTitle: {
    fontSize: 17,
    fontWeight: '700',
    letterSpacing: -0.2,
  },
  permSub: {
    fontSize: 13.5,
    lineHeight: 20,
    textAlign: 'center',
    marginBottom: 4,
  },
  input: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.md,
    padding: 14,
    minHeight: 104,
    fontSize: 12.5,
    fontFamily: Platform.select({ ios: 'Menlo', android: 'monospace', default: 'monospace' }),
    textAlignVertical: 'top',
  },
  codeBox: {
    padding: 26,
    alignItems: 'center',
    gap: 12,
  },
  codeTxt: {
    fontSize: 36,
    fontWeight: '700',
    letterSpacing: 7,
    fontVariant: ['tabular-nums'],
    fontFamily: Platform.select({ ios: 'Menlo', android: 'monospace', default: 'monospace' }),
    marginVertical: 4,
  },
  statusRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
  },
  maskOverlay: {
    ...StyleSheet.absoluteFillObject,
  },
  maskTop: {
    flex: 1,
    backgroundColor: 'rgba(6, 9, 18, 0.58)',
  },
  maskMiddleRow: {
    flexDirection: 'row',
    height: FRAME_SIZE,
  },
  maskSide: {
    flex: 1,
    backgroundColor: 'rgba(6, 9, 18, 0.58)',
  },
  maskBottom: {
    flex: 1.2,
    backgroundColor: 'rgba(6, 9, 18, 0.64)',
  },
  frameBox: {
    width: FRAME_SIZE,
    height: FRAME_SIZE,
    borderRadius: 20,
    borderWidth: StyleSheet.hairlineWidth,
    borderColor: 'rgba(255, 255, 255, 0.16)',
    overflow: 'hidden',
  },
  corner: {
    position: 'absolute',
    width: 28,
    height: 28,
    borderWidth: 3.5,
  },
  cTL: { top: 0, left: 0, borderRightWidth: 0, borderBottomWidth: 0, borderTopLeftRadius: 20 },
  cTR: { top: 0, right: 0, borderLeftWidth: 0, borderBottomWidth: 0, borderTopRightRadius: 20 },
  cBL: { bottom: 0, left: 0, borderRightWidth: 0, borderTopWidth: 0, borderBottomLeftRadius: 20 },
  cBR: { bottom: 0, right: 0, borderLeftWidth: 0, borderTopWidth: 0, borderBottomRightRadius: 20 },
  scanLine: {
    height: 2.5,
    marginHorizontal: 14,
    borderRadius: 2,
    shadowOpacity: 0.9,
    shadowRadius: 8,
    shadowOffset: { width: 0, height: 0 },
    elevation: 4,
  },
  cameraHud: {
    flex: 1,
    justifyContent: 'flex-end',
    alignItems: 'center',
  },
  busyBanner: {
    marginBottom: 16,
    width: '100%',
  },
  busyInner: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 12,
    paddingHorizontal: 18,
    paddingVertical: 14,
  },
  busyText: {
    flex: 1,
    fontSize: 13.5,
    fontWeight: '600',
  },
  camBottomDock: {
    width: '100%',
    alignItems: 'center',
    gap: 14,
    paddingBottom: 6,
  },
  camHint: {
    color: 'rgba(241, 245, 249, 0.9)',
    fontSize: 13.5,
    fontWeight: '500',
    textShadowColor: 'rgba(0,0,0,0.65)',
    textShadowRadius: 6,
  },
  camToolBar: {
    alignSelf: 'center',
  },
  camToolInner: {
    flexDirection: 'row',
    alignItems: 'center',
    padding: 6,
    gap: 6,
  },
  camToolBtn: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 12,
    paddingVertical: 10,
    borderRadius: RADIUS.pill,
  },
  camToolTxt: {
    fontSize: 13.5,
    fontWeight: '600',
  },
  camToolDiv: {
    width: 1,
    height: 20,
  },
  errBox: {
    marginTop: 14,
    width: '100%',
  },
  errInner: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 10,
    paddingHorizontal: 14,
    paddingVertical: 12,
  },
  errTxt: {
    flex: 1,
    fontSize: 13,
    lineHeight: 18,
    fontWeight: '500',
  },
});
