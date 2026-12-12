import React, { useState } from 'react';
import {
  Alert,
  Pressable,
  ScrollView,
  StyleSheet,
  Switch,
  Text,
  TextInput,
  View,
} from 'react-native';
import * as Haptics from 'expo-haptics';
import { LinearGradient } from 'expo-linear-gradient';
import { Ionicons } from '@expo/vector-icons';
import { GlassButton, GlassSurface, StarHelmLogo } from '../components/LiquidGlass';
import { triggerLocalAlertNotification } from '../push/notifications';
import {
  DARK_THEME_LIST,
  LIGHT_THEME_LIST,
  RADIUS,
  type ThemePalette,
} from '../theme';
import type {
  ConnectionSnapshot,
  NotificationPrefs,
  PairedHostRecord,
  ThemePreference,
} from '../types';

interface SettingsScreenProps {
  theme: ThemePalette;
  themePref: ThemePreference;
  hosts: PairedHostRecord[];
  activeHost: PairedHostRecord | null;
  conn: ConnectionSnapshot;
  notifPrefs: NotificationPrefs;
  devicePubFingerprint: string;
  onChangeTheme: (v: ThemePreference) => void;
  onOpenHostSwitcher: () => void;
  onOpenPairScanner: () => void;
  onUpdateRelayUrl: (hostId: string, relayUrl: string) => void;
  onUpdateNotifPrefs: (p: NotificationPrefs) => void;
  onUnbindHost: (hostId: string) => void;
  onReconnect: () => void;
}

const ROUTE_LABEL: Record<string, string> = {
  lan: '局域网直连',
  tailscale: 'Tailscale 直连',
  relay: '托管中继（端到端加密）',
};

function ThemeSwatchCard({
  item,
  currentTheme,
  selected,
  onSelect,
}: {
  item: ThemePalette;
  currentTheme: ThemePalette;
  selected: boolean;
  onSelect: () => void;
}) {
  return (
    <Pressable
      onPress={() => {
        Haptics.selectionAsync().catch(() => {});
        onSelect();
      }}
      style={({ pressed }) => [
        styles.themeCard,
        {
          backgroundColor: currentTheme.sub,
          borderColor: selected ? item.accent : currentTheme.border,
          borderWidth: selected ? 1.5 : 1,
          opacity: pressed ? 0.88 : 1,
        },
      ]}
    >
      {/* Miniature live UI preview using the target theme's real palette & glass tokens */}
      <View style={[styles.themePreview, { backgroundColor: item.bg, borderColor: item.glassBorder }]}>
        <LinearGradient
          colors={item.bgGradient}
          start={{ x: 0, y: 0 }}
          end={{ x: 1, y: 1 }}
          style={StyleSheet.absoluteFill}
        />
        <LinearGradient
          colors={[item.orb1, 'transparent']}
          start={{ x: 0.1, y: 0 }}
          end={{ x: 0.9, y: 0.7 }}
          style={StyleSheet.absoluteFill}
        />
        {/* Tiny simulated glass card */}
        <View
          style={[
            styles.miniGlass,
            {
              backgroundColor: item.glassBgStrong,
              borderColor: item.glassBorder,
            },
          ]}
        >
          <View style={styles.miniTopRow}>
            <View style={[styles.miniTitleBar, { backgroundColor: item.text1 }]} />
            <View style={[styles.miniPill, { backgroundColor: item.accent }]} />
          </View>
          {/* Tiny code / terminal well */}
          <View
            style={[
              styles.miniCodeWell,
              { backgroundColor: item.codeBlockBg, borderColor: item.border },
            ]}
          >
            <View style={[styles.miniCodeLine, { backgroundColor: item.accent, width: '34%' }]} />
            <View style={[styles.miniCodeLine, { backgroundColor: item.codeBlockText, width: '68%', opacity: 0.72 }]} />
          </View>
          {/* Semantic status dots */}
          <View style={styles.miniDotsRow}>
            <View style={[styles.miniDot, { backgroundColor: item.accent }]} />
            <View style={[styles.miniDot, { backgroundColor: item.ok }]} />
            <View style={[styles.miniDot, { backgroundColor: item.warn }]} />
            <View style={[styles.miniDot, { backgroundColor: item.err }]} />
          </View>
        </View>
      </View>

      <View style={styles.themeMeta}>
        <View style={styles.themeNameRow}>
          <Text
            style={[
              styles.themeName,
              { color: selected ? currentTheme.text1 : currentTheme.text2 },
            ]}
            numberOfLines={1}
          >
            {item.name}
          </Text>
          {selected ? (
            <Ionicons name="checkmark-circle" size={15} color={item.accent} />
          ) : (
            <View style={[styles.themeAccentDot, { backgroundColor: item.accent }]} />
          )}
        </View>
        <Text style={[styles.themeTagline, { color: currentTheme.text3 }]} numberOfLines={1}>
          {item.tagline}
        </Text>
      </View>
    </Pressable>
  );
}

export function SettingsScreen({
  theme,
  themePref,
  hosts,
  activeHost,
  conn,
  notifPrefs,
  devicePubFingerprint,
  onChangeTheme,
  onOpenHostSwitcher,
  onOpenPairScanner,
  onUpdateRelayUrl,
  onUpdateNotifPrefs,
  onUnbindHost,
  onReconnect,
}: SettingsScreenProps) {
  const [relayDraft, setRelayDraft] = useState(activeHost?.relayUrl || '');

  const confirmUnbind = () => {
    if (!activeHost) return;
    Alert.alert('解绑电脑', `确定解除与「${activeHost.hostName}」的绑定吗？解除后需重新扫码配对。`, [
      { text: '取消', style: 'cancel' },
      { text: '解绑', style: 'destructive', onPress: () => onUnbindHost(activeHost.hostId) },
    ]);
  };

  return (
    <View style={styles.root}>
      <View style={styles.header}>
        <Text style={[styles.title, { color: theme.text1 }]}>设置</Text>
      </View>

      <ScrollView contentContainerStyle={styles.body} showsVerticalScrollIndicator={false}>
        {/* 1. 连接与电脑管理 */}
        <GlassSurface theme={theme} radius={RADIUS.lg}>
          <View style={styles.cardInner}>
            <View style={styles.secHeader}>
              <Ionicons name="laptop-outline" size={16} color={theme.accent} />
              <Text style={[styles.secTitle, { color: theme.text2 }]}>连接与电脑管理</Text>
            </View>

            {activeHost ? (
              <>
                <View style={styles.row}>
                  <View style={{ flex: 1 }}>
                    <Text style={[styles.itemTitle, { color: theme.text1 }]}>{activeHost.hostName}</Text>
                    <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6, marginTop: 3 }}>
                      <View
                        style={[
                          styles.statusDot,
                          {
                            backgroundColor:
                              conn.state === 'connected'
                                ? theme.ok
                                : conn.state === 'connecting'
                                  ? theme.warn
                                  : theme.text3,
                          },
                        ]}
                      />
                      <Text style={{ color: theme.text3, fontSize: 12.5 }}>
                        {conn.state === 'connected'
                          ? `${ROUTE_LABEL[conn.routeKind || 'relay']}${conn.latencyMs ? ` · ${conn.latencyMs}ms` : ''}`
                          : conn.state === 'connecting'
                            ? '正在连接…'
                            : '当前离线'}
                      </Text>
                    </View>
                  </View>
                  <GlassButton theme={theme} variant="glass" size="sm" label="重连" onPress={onReconnect} />
                </View>

                <Text style={[styles.fieldLbl, { color: theme.text3 }]}>自定义中继地址（留空用默认托管中继）</Text>
                <View style={styles.relayRow}>
                  <TextInput
                    style={[styles.input, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
                    value={relayDraft}
                    onChangeText={setRelayDraft}
                    placeholder="https://www.fengzx.net/starhelm-relay"
                    placeholderTextColor={theme.text3}
                    autoCapitalize="none"
                  />
                  <GlassButton
                    theme={theme}
                    variant="primary"
                    size="sm"
                    label="应用"
                    onPress={() => onUpdateRelayUrl(activeHost.hostId, relayDraft.trim())}
                  />
                </View>
              </>
            ) : (
              <Text style={{ color: theme.text3, fontSize: 13.5 }}>尚未配对任何电脑</Text>
            )}

            <View style={styles.btnRow}>
              <GlassButton
                theme={theme}
                variant="primary"
                size="md"
                icon="qr-code-outline"
                label="扫码配对电脑"
                onPress={onOpenPairScanner}
                style={{ flex: 1 }}
              />
              {hosts.length > 1 && (
                <GlassButton
                  theme={theme}
                  variant="glass"
                  size="md"
                  label={`切换电脑 (${hosts.length})`}
                  onPress={onOpenHostSwitcher}
                  style={{ flex: 1 }}
                />
              )}
            </View>

            {activeHost && (
              <Pressable style={styles.unbindBtn} onPress={confirmUnbind}>
                <Text style={{ color: theme.err, fontSize: 13, fontWeight: '600' }}>解绑当前电脑</Text>
              </Pressable>
            )}
          </View>
        </GlassSurface>

        {/* 2. 推送通知与免打扰 */}
        <GlassSurface theme={theme} radius={RADIUS.lg}>
          <View style={styles.cardInner}>
            <View style={styles.secHeader}>
              <Ionicons name="notifications-outline" size={16} color={theme.accent} />
              <Text style={[styles.secTitle, { color: theme.text2 }]}>推送通知与免打扰</Text>
            </View>

            <View style={styles.swRow}>
              <Text style={[styles.swLbl, { color: theme.text1 }]}>检查点待审批提醒</Text>
              <Switch
                value={notifPrefs.notifyCheckpoint}
                onValueChange={v => onUpdateNotifPrefs({ ...notifPrefs, notifyCheckpoint: v })}
                trackColor={{ false: theme.sub, true: theme.accent }}
                thumbColor={notifPrefs.notifyCheckpoint ? theme.accentFg : theme.text3}
              />
            </View>

            <View style={styles.swRow}>
              <Text style={[styles.swLbl, { color: theme.text1 }]}>任务完成 / 失败提醒</Text>
              <Switch
                value={notifPrefs.notifyDone}
                onValueChange={v => onUpdateNotifPrefs({ ...notifPrefs, notifyDone: v })}
                trackColor={{ false: theme.sub, true: theme.accent }}
                thumbColor={notifPrefs.notifyDone ? theme.accentFg : theme.text3}
              />
            </View>

            <View style={styles.swRow}>
              <Text style={[styles.swLbl, { color: theme.text1 }]}>代码评审待确认提醒</Text>
              <Switch
                value={notifPrefs.notifyCodeReview}
                onValueChange={v => onUpdateNotifPrefs({ ...notifPrefs, notifyCodeReview: v })}
                trackColor={{ false: theme.sub, true: theme.accent }}
                thumbColor={notifPrefs.notifyCodeReview ? theme.accentFg : theme.text3}
              />
            </View>

            <View style={styles.swRow}>
              <Text style={[styles.swLbl, { color: theme.text1 }]}>通知提示音</Text>
              <Switch
                value={notifPrefs.soundEnabled !== false}
                onValueChange={v => onUpdateNotifPrefs({ ...notifPrefs, soundEnabled: v })}
                trackColor={{ false: theme.sub, true: theme.accent }}
                thumbColor={notifPrefs.soundEnabled !== false ? theme.accentFg : theme.text3}
              />
            </View>

            <View style={styles.swRow}>
              <Text style={[styles.swLbl, { color: theme.text1 }]}>震动与触觉提醒</Text>
              <Switch
                value={notifPrefs.vibrateEnabled !== false}
                onValueChange={v => onUpdateNotifPrefs({ ...notifPrefs, vibrateEnabled: v })}
                trackColor={{ false: theme.sub, true: theme.accent }}
                thumbColor={notifPrefs.vibrateEnabled !== false ? theme.accentFg : theme.text3}
              />
            </View>

            <Text style={[styles.fieldLbl, { color: theme.text3 }]}>夜间免打扰时段（HH:MM，留空关闭）</Text>
            <View style={styles.dndRow}>
              <TextInput
                style={[styles.dndInput, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
                value={notifPrefs.dndStart}
                onChangeText={v => onUpdateNotifPrefs({ ...notifPrefs, dndStart: v })}
                placeholder="23:00"
                placeholderTextColor={theme.text3}
              />
              <Text style={{ color: theme.text3 }}>至</Text>
              <TextInput
                style={[styles.dndInput, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
                value={notifPrefs.dndEnd}
                onChangeText={v => onUpdateNotifPrefs({ ...notifPrefs, dndEnd: v })}
                placeholder="08:00"
                placeholderTextColor={theme.text3}
              />
              <GlassButton
                theme={theme}
                variant="glass"
                size="sm"
                icon="notifications-outline"
                label="测试提醒"
                onPress={async () => {
                  const ok = await triggerLocalAlertNotification({
                    title: '星舵测试提醒',
                    body: '通知横幅、提示音与震动已正常工作',
                    prefs: notifPrefs,
                    ignoreDnd: true,
                  });
                  if (!ok) {
                    Alert.alert('未获得通知权限', '请在系统设置中允许星舵发送通知与提示音。');
                  }
                }}
              />
            </View>
          </View>
        </GlassSurface>

        {/* 3. 主题与外观 */}
        <GlassSurface theme={theme} radius={RADIUS.lg}>
          <View style={styles.cardInner}>
            <View style={styles.secHeaderBetween}>
              <View style={styles.secHeader}>
                <Ionicons name="color-palette-outline" size={16} color={theme.accent} />
                <Text style={[styles.secTitle, { color: theme.text2 }]}>主题与外观</Text>
              </View>
              <View style={[styles.curThemeBadge, { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder }]}>
                <Text style={{ color: theme.accent, fontSize: 11, fontWeight: '700' }}>
                  {themePref === 'system' ? `系统 · ${theme.name}` : theme.name}
                </Text>
              </View>
            </View>

            {/* 跟随系统快捷项 */}
            <Pressable
              onPress={() => {
                Haptics.selectionAsync().catch(() => {});
                onChangeTheme('system');
              }}
              style={[
                styles.sysRow,
                {
                  backgroundColor: themePref === 'system' ? theme.accentSoft : theme.sub,
                  borderColor: themePref === 'system' ? theme.accent : theme.border,
                },
              ]}
            >
              <Ionicons
                name="phone-portrait-outline"
                size={15}
                color={themePref === 'system' ? theme.accent : theme.text2}
              />
              <Text
                style={{
                  flex: 1,
                  color: themePref === 'system' ? theme.accent : theme.text1,
                  fontSize: 13.5,
                  fontWeight: '600',
                }}
              >
                跟随系统自动切换
              </Text>
              <Text style={{ color: theme.text3, fontSize: 11.5 }}>星曜曜黑 / 晨雾琉璃</Text>
              {themePref === 'system' && (
                <Ionicons name="checkmark-circle" size={16} color={theme.accent} />
              )}
            </Pressable>

            {/* 深色主题画廊 */}
            <View style={styles.themeGroup}>
              <View style={styles.themeGroupHead}>
                <Ionicons name="moon-outline" size={12.5} color={theme.text3} />
                <Text style={[styles.themeGroupLbl, { color: theme.text3 }]}>
                  深色主题（{DARK_THEME_LIST.length}）
                </Text>
              </View>
              <View style={styles.themeGrid}>
                {DARK_THEME_LIST.map(item => {
                  const selected =
                    themePref === item.id || (themePref === 'dark' && item.id === 'obsidian');
                  return (
                    <ThemeSwatchCard
                      key={item.id}
                      item={item}
                      currentTheme={theme}
                      selected={selected}
                      onSelect={() => onChangeTheme(item.id)}
                    />
                  );
                })}
              </View>
            </View>

            {/* 浅色主题画廊 */}
            <View style={styles.themeGroup}>
              <View style={styles.themeGroupHead}>
                <Ionicons name="sunny-outline" size={13} color={theme.text3} />
                <Text style={[styles.themeGroupLbl, { color: theme.text3 }]}>
                  浅色主题（{LIGHT_THEME_LIST.length}）
                </Text>
              </View>
              <View style={styles.themeGrid}>
                {LIGHT_THEME_LIST.map(item => {
                  const selected =
                    themePref === item.id || (themePref === 'light' && item.id === 'frost_glass');
                  return (
                    <ThemeSwatchCard
                      key={item.id}
                      item={item}
                      currentTheme={theme}
                      selected={selected}
                      onSelect={() => onChangeTheme(item.id)}
                    />
                  );
                })}
              </View>
            </View>
          </View>
        </GlassSurface>

        {/* 4. 设备与关于 */}
        <GlassSurface theme={theme} radius={RADIUS.lg}>
          <View style={styles.cardInner}>
            <View style={styles.secHeader}>
              <Ionicons name="shield-checkmark-outline" size={16} color={theme.accent} />
              <Text style={[styles.secTitle, { color: theme.text2 }]}>设备与关于</Text>
            </View>

            <View style={styles.aboutHero}>
              <StarHelmLogo theme={theme} size={46} />
              <View style={{ flex: 1 }}>
                <Text style={{ color: theme.text1, fontSize: 15, fontWeight: '700' }}>星舵 StarHelm Mobile</Text>
                <Text style={{ color: theme.text3, fontSize: 12.5, marginTop: 2 }}>v1.0.0 · 端到端加密</Text>
              </View>
            </View>

            <View style={[styles.kvRow, { borderTopColor: theme.border }]}>
              <Text style={{ color: theme.text3, fontSize: 12.5 }}>设备公钥指纹</Text>
              <Text style={{ color: theme.text2, fontSize: 12, fontFamily: 'monospace' }} selectable>
                {devicePubFingerprint.slice(0, 16)}…{devicePubFingerprint.slice(-8)}
              </Text>
            </View>
          </View>
        </GlassSurface>
      </ScrollView>
    </View>
  );
}

const styles = StyleSheet.create({
  root: { flex: 1 },
  header: {
    paddingHorizontal: 18,
    paddingTop: 12,
    paddingBottom: 10,
  },
  title: { fontSize: 22, fontWeight: '700', letterSpacing: -0.4 },
  body: { paddingHorizontal: 18, paddingTop: 2, paddingBottom: 104, gap: 14 },
  cardInner: { padding: 16, gap: 12 },
  secHeader: { flexDirection: 'row', alignItems: 'center', gap: 7 },
  secHeaderBetween: { flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between', gap: 8 },
  curThemeBadge: {
    paddingHorizontal: 9,
    paddingVertical: 3,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  sysRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingHorizontal: 12,
    paddingVertical: 10,
    borderRadius: RADIUS.md,
    borderWidth: 1,
  },
  themeGroup: { gap: 8, marginTop: 2 },
  themeGroupHead: { flexDirection: 'row', alignItems: 'center', gap: 5 },
  themeGroupLbl: { fontSize: 12, fontWeight: '600' },
  themeGrid: {
    flexDirection: 'row',
    flexWrap: 'wrap',
    justifyContent: 'space-between',
    rowGap: 10,
  },
  themeCard: {
    width: '48.3%',
    borderRadius: RADIUS.md,
    padding: 8,
    gap: 7,
  },
  themePreview: {
    height: 66,
    borderRadius: RADIUS.sm,
    borderWidth: StyleSheet.hairlineWidth,
    overflow: 'hidden',
    padding: 7,
    justifyContent: 'center',
  },
  miniGlass: {
    flex: 1,
    borderRadius: 7,
    borderWidth: StyleSheet.hairlineWidth,
    padding: 6,
    justifyContent: 'space-between',
  },
  miniTopRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 6,
  },
  miniTitleBar: {
    height: 4,
    width: '54%',
    borderRadius: 2,
    opacity: 0.88,
  },
  miniPill: {
    height: 6,
    width: 16,
    borderRadius: 3,
  },
  miniCodeWell: {
    borderRadius: 4,
    borderWidth: StyleSheet.hairlineWidth,
    paddingHorizontal: 5,
    paddingVertical: 4,
    gap: 3,
  },
  miniCodeLine: {
    height: 2.5,
    borderRadius: 1.5,
  },
  miniDotsRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
  },
  miniDot: {
    width: 4.5,
    height: 4.5,
    borderRadius: 2.5,
  },
  themeMeta: { gap: 2, paddingHorizontal: 2 },
  themeNameRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 4,
  },
  themeName: { fontSize: 13, fontWeight: '700', flex: 1 },
  themeAccentDot: { width: 8, height: 8, borderRadius: 4 },
  themeTagline: { fontSize: 10.5 },
  secTitle: { fontSize: 13, fontWeight: '700' },
  row: { flexDirection: 'row', alignItems: 'center', gap: 10 },
  statusDot: { width: 7, height: 7, borderRadius: 4 },
  itemTitle: { fontSize: 15.5, fontWeight: '700' },
  fieldLbl: { fontSize: 12, marginTop: 2 },
  relayRow: { flexDirection: 'row', gap: 8, alignItems: 'center' },
  input: {
    flex: 1,
    borderWidth: 1,
    borderRadius: RADIUS.md,
    paddingHorizontal: 12,
    height: 38,
    fontSize: 13,
  },
  btnRow: { flexDirection: 'row', gap: 10, marginTop: 4 },
  unbindBtn: { alignItems: 'center', paddingVertical: 6 },
  swRow: { flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between' },
  swLbl: { fontSize: 14, fontWeight: '500' },
  dndRow: { flexDirection: 'row', alignItems: 'center', gap: 10 },
  dndInput: {
    width: 88,
    borderWidth: 1,
    borderRadius: RADIUS.md,
    paddingHorizontal: 10,
    height: 36,
    fontSize: 13,
    textAlign: 'center',
  },
  segTrack: {
    flexDirection: 'row',
    borderRadius: RADIUS.pill,
    borderWidth: 1,
    padding: 4,
    gap: 4,
  },
  segPill: {
    flex: 1,
    height: 36,
    borderRadius: RADIUS.pill,
    alignItems: 'center',
    justifyContent: 'center',
  },
  aboutHero: { flexDirection: 'row', alignItems: 'center', gap: 12 },
  kvRow: {
    flexDirection: 'row',
    justifyContent: 'space-between',
    alignItems: 'center',
    paddingTop: 10,
    borderTopWidth: StyleSheet.hairlineWidth,
  },
});
