import React, { useEffect, useRef, useState } from 'react';
import {
  Linking,
  Platform,
  Pressable,
  ScrollView,
  StyleSheet,
  Text,
  View,
} from 'react-native';
import * as Haptics from 'expo-haptics';
import { Ionicons } from '@expo/vector-icons';
import { OverlayPortal } from '../context/OverlayPortalContext';
import { GlassButton, GlassSurface, StarHelmLogo } from './LiquidGlass';
import { MarkdownView } from './MarkdownView';
import { RADIUS, type ThemePalette } from '../theme';
import {
  downloadAndInstallApk,
  formatBytes,
  resolveSafeUpdateReleaseUrl,
  type DownloadHandle,
} from '../utils/updater';
import type { UpdateCheckResult, UpdateDownloadProgress } from '../types';

interface UpdateModalProps {
  visible: boolean;
  theme: ThemePalette;
  info: UpdateCheckResult | null;
  onClose: () => void;
  onIgnoreVersion: (ver: string) => void;
}

export function UpdateModal({
  visible,
  theme,
  info,
  onClose,
  onIgnoreVersion,
}: UpdateModalProps) {
  const [progress, setProgress] = useState<UpdateDownloadProgress | null>(null);
  const [errorMsg, setErrorMsg] = useState('');
  const handleRef = useRef<DownloadHandle | null>(null);
  const cancelledRef = useRef(false);
  const mountedRef = useRef(true);
  const installingRef = useRef(false);
  const installRunSeqRef = useRef(0);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      installRunSeqRef.current += 1;
      cancelledRef.current = true;
      installingRef.current = false;
      const activeHandle = handleRef.current;
      handleRef.current = null;
      if (activeHandle) {
        const cancelTask = activeHandle.cancelAsync
          ? activeHandle.cancelAsync()
          : activeHandle.cancel();
        void Promise.resolve(cancelTask).catch(() => {});
      }
    };
  }, []);

  useEffect(() => {
    if (!visible) {
      installRunSeqRef.current += 1;
      if (handleRef.current) {
        cancelledRef.current = true;
        const activeHandle = handleRef.current;
        handleRef.current = null;
        const cancelTask = activeHandle.cancelAsync
          ? activeHandle.cancelAsync()
          : activeHandle.cancel();
        void Promise.resolve(cancelTask).catch(() => {});
      }
      installingRef.current = false;
      setProgress(null);
      setErrorMsg('');
    } else if (!installingRef.current) {
      cancelledRef.current = false;
    }
  }, [visible, info?.latestVersion]);

  if (!visible || !info) return null;

  const isBusy =
    progress?.stage === 'downloading' ||
    progress?.stage === 'verifying' ||
    progress?.stage === 'installing';

  const startInstall = async () => {
    if (installingRef.current || isBusy) return;
    const runSeq = ++installRunSeqRef.current;
    installingRef.current = true;
    setErrorMsg('');
    cancelledRef.current = false;
    Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Medium).catch(() => {});
    try {
      await downloadAndInstallApk(
        info,
        p => {
          if (runSeq !== installRunSeqRef.current) return;
          if (mountedRef.current && !cancelledRef.current) setProgress(p);
        },
        h => {
          if (!mountedRef.current || cancelledRef.current || runSeq !== installRunSeqRef.current) {
            const cancelTask = h.cancelAsync ? h.cancelAsync() : h.cancel();
            void Promise.resolve(cancelTask).catch(() => {});
            return;
          }
          handleRef.current = h;
        },
      );
      if (mountedRef.current && !cancelledRef.current && runSeq === installRunSeqRef.current) {
        Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {});
      }
    } catch (err) {
      if (!mountedRef.current) return;
      if (runSeq !== installRunSeqRef.current) return;
      if (cancelledRef.current) {
        setProgress(null);
        return;
      }
      setProgress(null);
      setErrorMsg(err instanceof Error ? err.message : String(err));
      Haptics.notificationAsync(Haptics.NotificationFeedbackType.Error).catch(() => {});
    } finally {
      if (runSeq === installRunSeqRef.current) {
        handleRef.current = null;
        installingRef.current = false;
      }
    }
  };

  const cancelDownload = async () => {
    const cancelSeq = ++installRunSeqRef.current;
    cancelledRef.current = true;
    const activeHandle = handleRef.current;
    handleRef.current = null;
    installingRef.current = false;
    if (mountedRef.current) {
      setProgress(null);
    }
    try {
      if (activeHandle) {
        await (activeHandle.cancelAsync ? activeHandle.cancelAsync() : activeHandle.cancel());
      }
    } catch {}
    if (mountedRef.current && cancelSeq === installRunSeqRef.current) {
      setProgress(null);
    }
  };

  const dateShort = info.publishedAt ? info.publishedAt.slice(0, 10) : '';

  return (
    <OverlayPortal
      visible={visible}
      zIndex={400}
      onRequestClose={() => {
        if (!isBusy) onClose();
      }}
    >
      <View style={[styles.backdrop, { backgroundColor: theme.backdropOverlay }]}>
        <View
          style={[
            styles.cardBacking,
            {
              borderRadius: RADIUS.xl,
              shadowColor: theme.shadowColor,
              shadowOpacity: Platform.OS === 'ios' ? (theme.mode === 'dark' ? 0.34 : 0.14) : 0,
            },
          ]}
        >
          <GlassSurface theme={theme} strong opaque radius={RADIUS.xl} style={{ borderColor: theme.accentBorder }}>
            <View style={styles.inner}>
              {/* Header */}
              <View style={styles.headRow}>
                <StarHelmLogo theme={theme} size={42} />
                <View style={{ flex: 1 }}>
                  <View style={styles.titleRow}>
                    <Text style={[styles.title, { color: theme.text1 }]}>发现新版本</Text>
                    <View style={[styles.verPill, { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder }]}>
                      <Text style={{ color: theme.accent, fontSize: 11.5, fontWeight: '700' }}>
                        v{info.latestVersion}
                      </Text>
                    </View>
                  </View>
                  <Text style={{ color: theme.text3, fontSize: 12, marginTop: 2 }}>
                    {`当前 v${info.currentVersion}`}
                    {info.assetSize ? ` · ${formatBytes(info.assetSize)}` : ''}
                    {dateShort ? ` · ${dateShort}` : ''}
                  </Text>
                </View>
                {!isBusy && (
                  <Pressable
                    onPress={onClose}
                    hitSlop={8}
                    accessibilityLabel="关闭"
                    style={({ pressed }) => [
                      styles.closePill,
                      {
                        backgroundColor: theme.sub,
                        borderColor: theme.border,
                        opacity: pressed ? 0.72 : 1,
                      },
                    ]}
                  >
                    <Ionicons name="close" size={17} color={theme.text2} />
                  </Pressable>
                )}
              </View>

              {/* Release Notes */}
              <View style={[styles.notesBox, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                <ScrollView
                  style={styles.notesScroll}
                  showsVerticalScrollIndicator={false}
                  nestedScrollEnabled
                >
                  {info.releaseNotes ? (
                    <MarkdownView content={info.releaseNotes} theme={theme} compact />
                  ) : (
                    <Text style={{ color: theme.text2, fontSize: 13, lineHeight: 20 }}>
                      包含最新的体验优化与问题修复，建议升级到 v{info.latestVersion}。
                    </Text>
                  )}
                </ScrollView>
              </View>

              {/* Download / Install Progress */}
              {progress && (
                <View style={styles.progressBox}>
                  <View style={[styles.progressTrack, { backgroundColor: theme.sub }]}>
                    <View
                      style={[
                        styles.progressFill,
                        {
                          backgroundColor: progress.stage === 'done' ? theme.ok : theme.accent,
                          width: `${Math.max(4, Math.min(100, progress.percent))}%`,
                        },
                      ]}
                    />
                  </View>
                  <Text
                    style={{
                      color: progress.stage === 'done' ? theme.ok : theme.text2,
                      fontSize: 12,
                      fontWeight: '600',
                    }}
                  >
                    {progress.message}
                  </Text>
                </View>
              )}

              {/* Error banner */}
              {!!errorMsg && (
                <View style={[styles.errBox, { backgroundColor: theme.errSoft, borderColor: theme.errBorder }]}>
                  <Ionicons name="alert-circle-outline" size={15} color={theme.err} />
                  <Text style={{ color: theme.err, fontSize: 12, flex: 1, lineHeight: 17 }}>
                    {errorMsg}
                  </Text>
                </View>
              )}

              {/* Actions */}
              <View style={styles.actCol}>
                {isBusy ? (
                  <GlassButton
                    theme={theme}
                    variant="glass"
                    size="lg"
                    icon="close-circle-outline"
                    label="取消下载"
                    onPress={cancelDownload}
                  />
                ) : (
                  <GlassButton
                    theme={theme}
                    variant="primary"
                    size="lg"
                    icon={Platform.OS === 'android' ? 'download-outline' : 'open-outline'}
                    label={
                      progress?.stage === 'done'
                        ? '重新唤起安装'
                        : Platform.OS === 'android'
                          ? '立即下载并安装'
                          : '前往发布页下载 iOS 版'
                    }
                    onPress={startInstall}
                  />
                )}

                {!isBusy && (
                  <View style={styles.subActRow}>
                    <Pressable
                      onPress={() => {
                        onIgnoreVersion(info.latestVersion);
                        onClose();
                      }}
                      hitSlop={8}
                      style={styles.subActBtn}
                    >
                      <Text style={{ color: theme.text3, fontSize: 12.5 }}>忽略此版本</Text>
                    </Pressable>
                    <Pressable
                      onPress={() => {
                        void Linking.openURL(resolveSafeUpdateReleaseUrl(info.releaseUrl)).catch(() => {});
                      }}
                      hitSlop={8}
                      style={styles.subActBtn}
                    >
                      <Text style={{ color: theme.accent, fontSize: 12.5, fontWeight: '600' }}>
                        浏览器打开
                      </Text>
                    </Pressable>
                    <Pressable onPress={onClose} hitSlop={8} style={styles.subActBtn}>
                      <Text style={{ color: theme.text2, fontSize: 12.5, fontWeight: '600' }}>
                        稍后提醒
                      </Text>
                    </Pressable>
                  </View>
                )}
              </View>
            </View>
          </GlassSurface>
        </View>
      </View>
    </OverlayPortal>
  );
}

const styles = StyleSheet.create({
  backdrop: {
    flex: 1,
    justifyContent: 'center',
    paddingHorizontal: 20,
  },
  cardBacking: {
    shadowOffset: { width: 0, height: 12 },
    shadowRadius: 24,
    elevation: 0,
  },
  closePill: {
    width: 32,
    height: 32,
    borderRadius: 16,
    borderWidth: StyleSheet.hairlineWidth,
    alignItems: 'center',
    justifyContent: 'center',
  },
  inner: {
    padding: 18,
    gap: 14,
  },
  headRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 12,
  },
  titleRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
  },
  title: {
    fontSize: 17,
    fontWeight: '700',
  },
  verPill: {
    paddingHorizontal: 8,
    paddingVertical: 2,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  notesBox: {
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    paddingHorizontal: 12,
    paddingVertical: 10,
    maxHeight: 230,
  },
  notesScroll: {
    maxHeight: 208,
  },
  progressBox: {
    gap: 6,
  },
  progressTrack: {
    height: 6,
    borderRadius: 3,
    overflow: 'hidden',
  },
  progressFill: {
    height: '100%',
    borderRadius: 3,
  },
  errBox: {
    flexDirection: 'row',
    alignItems: 'flex-start',
    gap: 8,
    paddingHorizontal: 10,
    paddingVertical: 8,
    borderRadius: RADIUS.sm,
    borderWidth: StyleSheet.hairlineWidth,
  },
  actCol: {
    gap: 10,
  },
  subActRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    paddingHorizontal: 6,
    paddingTop: 2,
  },
  subActBtn: {
    paddingVertical: 8,
    paddingHorizontal: 4,
  },
});
