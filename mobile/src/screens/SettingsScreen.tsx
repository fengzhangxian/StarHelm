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
import { Ionicons } from '@expo/vector-icons';
import { GlassButton, GlassSurface, StarHelmLogo } from '../components/LiquidGlass';
import { RADIUS, type ThemePalette } from '../theme';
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
              <Text style={[styles.secTitle, { color: theme.text2 }]}>1. 连接与电脑管理</Text>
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
              <Text style={[styles.secTitle, { color: theme.text2 }]}>2. 推送通知与免打扰</Text>
            </View>

            <View style={styles.swRow}>
              <Text style={[styles.swLbl, { color: theme.text1 }]}>检查点待审批提醒</Text>
              <Switch
                value={notifPrefs.notifyCheckpoint}
                onValueChange={v => onUpdateNotifPrefs({ ...notifPrefs, notifyCheckpoint: v })}
                trackColor={{ false: theme.sub, true: theme.accent }}
                thumbColor={notifPrefs.notifyCheckpoint ? '#FFFFFF' : '#94A3B8'}
              />
            </View>

            <View style={styles.swRow}>
              <Text style={[styles.swLbl, { color: theme.text1 }]}>任务完成 / 失败提醒</Text>
              <Switch
                value={notifPrefs.notifyDone}
                onValueChange={v => onUpdateNotifPrefs({ ...notifPrefs, notifyDone: v })}
                trackColor={{ false: theme.sub, true: theme.accent }}
                thumbColor={notifPrefs.notifyDone ? '#FFFFFF' : '#94A3B8'}
              />
            </View>

            <View style={styles.swRow}>
              <Text style={[styles.swLbl, { color: theme.text1 }]}>代码评审待确认提醒</Text>
              <Switch
                value={notifPrefs.notifyCodeReview}
                onValueChange={v => onUpdateNotifPrefs({ ...notifPrefs, notifyCodeReview: v })}
                trackColor={{ false: theme.sub, true: theme.accent }}
                thumbColor={notifPrefs.notifyCodeReview ? '#FFFFFF' : '#94A3B8'}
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
            </View>
          </View>
        </GlassSurface>

        {/* 3. 外观 */}
        <GlassSurface theme={theme} radius={RADIUS.lg}>
          <View style={styles.cardInner}>
            <View style={styles.secHeader}>
              <Ionicons name="color-palette-outline" size={16} color={theme.accent} />
              <Text style={[styles.secTitle, { color: theme.text2 }]}>3. 外观</Text>
            </View>
            <View style={[styles.segTrack, { backgroundColor: theme.sub, borderColor: theme.border }]}>
              {(
                [
                  ['system', '跟随系统'],
                  ['dark', '深色'],
                  ['light', '浅色'],
                ] as Array<[ThemePreference, string]>
              ).map(([k, lbl]) => {
                const active = themePref === k;
                return (
                  <Pressable
                    key={k}
                    style={[
                      styles.segPill,
                      active && { backgroundColor: theme.accentSoft, borderColor: theme.accent, borderWidth: 1 },
                    ]}
                    onPress={() => {
                      Haptics.selectionAsync().catch(() => {});
                      onChangeTheme(k);
                    }}
                  >
                    <Text style={{ color: active ? theme.accent : theme.text2, fontSize: 13, fontWeight: '700' }}>
                      {lbl}
                    </Text>
                  </Pressable>
                );
              })}
            </View>
          </View>
        </GlassSurface>

        {/* 4. 设备与关于 */}
        <GlassSurface theme={theme} radius={RADIUS.lg}>
          <View style={styles.cardInner}>
            <View style={styles.secHeader}>
              <Ionicons name="shield-checkmark-outline" size={16} color={theme.accent} />
              <Text style={[styles.secTitle, { color: theme.text2 }]}>4. 设备与关于</Text>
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
