import React from 'react';
import { Pressable, StyleSheet, Text, View } from 'react-native';
import * as Haptics from 'expo-haptics';
import { BottomSheet } from './BottomSheet';
import type { ThemePalette } from '../theme';
import type { ConnectionSnapshot, PairedHostRecord } from '../types';

interface HostSwitcherSheetProps {
  visible: boolean;
  theme: ThemePalette;
  hosts: PairedHostRecord[];
  activeHostId: string;
  conn: ConnectionSnapshot;
  onClose: () => void;
  onSelectHost: (hostId: string) => void;
  onAddHost: () => void;
  onReconnect: () => void;
}

const ROUTE_LABEL: Record<string, string> = {
  lan: '局域网直连',
  tailscale: 'Tailscale 直连',
  relay: '托管中继',
};

export function HostSwitcherSheet({
  visible,
  theme,
  hosts,
  activeHostId,
  conn,
  onClose,
  onSelectHost,
  onAddHost,
  onReconnect,
}: HostSwitcherSheetProps) {
  return (
    <BottomSheet visible={visible} title="切换电脑" theme={theme} onClose={onClose}>
      <View style={styles.list}>
        {hosts.map(h => {
          const isCur = h.hostId === activeHostId;
          const online = isCur && conn.state === 'connected';
          return (
            <Pressable
              key={h.hostId}
              style={[
                styles.row,
                {
                  backgroundColor: isCur ? theme.accentSoft : theme.sub,
                  borderColor: isCur ? theme.accent : theme.border,
                },
              ]}
              onPress={() => {
                Haptics.selectionAsync().catch(() => {});
                onSelectHost(h.hostId);
                onClose();
              }}
            >
              <View
                style={[
                  styles.dot,
                  { backgroundColor: online ? theme.ok : isCur ? theme.warn : theme.text3 },
                ]}
              />
              <View style={styles.info}>
                <Text style={[styles.name, { color: theme.text1 }]}>{h.hostName}</Text>
                <Text style={[styles.sub, { color: theme.text3 }]}>
                  {isCur
                    ? online
                      ? `${ROUTE_LABEL[conn.routeKind || 'relay'] || '已连接'}${conn.latencyMs ? ` · ${conn.latencyMs}ms` : ''}`
                      : conn.state === 'connecting'
                        ? '连接中…'
                        : '离线（仅展示缓存）'
                    : `ID: ${h.hostId}`}
                </Text>
              </View>
              {isCur && (
                <Text style={[styles.tag, { color: theme.accent }]}>当前</Text>
              )}
            </Pressable>
          );
        })}
      </View>

      <View style={styles.actions}>
        <Pressable
          style={[styles.btn, { backgroundColor: theme.accent }]}
          onPress={() => {
            onClose();
            onAddHost();
          }}
        >
          <Text style={[styles.btnTxt, { color: theme.accentFg }]}>+ 扫码添加新电脑</Text>
        </Pressable>
        <Pressable
          style={[styles.btn, { backgroundColor: theme.sub, borderColor: theme.border, borderWidth: 1 }]}
          onPress={() => {
            onReconnect();
            onClose();
          }}
        >
          <Text style={[styles.btnTxt, { color: theme.text1 }]}>重新探测连接</Text>
        </Pressable>
      </View>
    </BottomSheet>
  );
}

const styles = StyleSheet.create({
  list: { gap: 8 },
  row: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 10,
    padding: 12,
    borderRadius: 12,
    borderWidth: 1,
  },
  dot: { width: 8, height: 8, borderRadius: 4 },
  info: { flex: 1 },
  name: { fontSize: 15, fontWeight: '600' },
  sub: { fontSize: 12, marginTop: 2 },
  tag: { fontSize: 12, fontWeight: '600' },
  actions: { marginTop: 14, gap: 8 },
  btn: {
    height: 44,
    borderRadius: 11,
    alignItems: 'center',
    justifyContent: 'center',
  },
  btnTxt: { fontSize: 14, fontWeight: '600' },
});
