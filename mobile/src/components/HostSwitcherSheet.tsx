import React, { useMemo } from 'react';
import { Pressable, ScrollView, StyleSheet, Text, View } from 'react-native';
import * as Haptics from 'expo-haptics';
import { Ionicons } from '@expo/vector-icons';
import { BottomSheet } from './BottomSheet';
import { GlassButton } from './LiquidGlass';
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
  const { spaceGroups, standaloneHosts } = useMemo(() => {
    const bySpace = new Map<string, PairedHostRecord[]>();
    const standalone: PairedHostRecord[] = [];
    for (const h of hosts) {
      const sid = (h.spaceId || '').trim();
      if (sid) {
        const list = bySpace.get(sid) || [];
        list.push(h);
        bySpace.set(sid, list);
      } else {
        standalone.push(h);
      }
    }
    return {
      spaceGroups: Array.from(bySpace.entries()).map(([spaceId, members]) => ({ spaceId, members })),
      standaloneHosts: standalone,
    };
  }, [hosts]);

  const isHostOnline = (h: PairedHostRecord): boolean => {
    const isCur = h.hostId === activeHostId;
    return isCur ? conn.state === 'connected' : Boolean(h.online);
  };

  const renderHostRow = (h: PairedHostRecord, inSpace: boolean) => {
    const isCur = h.hostId === activeHostId;
    const online = isHostOnline(h);
    const activeRuns = typeof h.activeRuns === 'number' ? h.activeRuns : 0;
    const runsBadge = activeRuns > 0 ? `${activeRuns} 运行中` : '空闲';

    let subText = `ID: ${h.hostId}`;
    if (isCur) {
      if (online) {
        const routeText = `${ROUTE_LABEL[conn.routeKind || 'relay'] || '已连接'}${conn.latencyMs ? ` · ${conn.latencyMs}ms` : ''}`;
        subText = inSpace ? `${routeText} · ${runsBadge}` : routeText;
      } else if (conn.state === 'connecting') {
        subText = '连接中…';
      } else {
        subText = '离线（仅展示缓存）';
      }
    } else if (inSpace) {
      subText = online ? `在线 · ${runsBadge}` : '离线';
    }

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
          <Text style={[styles.name, { color: theme.text1 }]} numberOfLines={1}>
            {h.hostName}
          </Text>
          <Text style={[styles.sub, { color: theme.text3 }]} numberOfLines={1}>
            {subText}
          </Text>
        </View>
        {isCur ? (
          <Text style={[styles.tag, { color: theme.accent }]}>当前</Text>
        ) : inSpace && online && activeRuns > 0 ? (
          <Text style={[styles.loadTag, { color: theme.text2 }]}>{activeRuns} 任务</Text>
        ) : null}
      </Pressable>
    );
  };

  return (
    <BottomSheet visible={visible} title="切换电脑" theme={theme} onClose={onClose}>
      {hosts.length === 0 ? (
        <View style={[styles.emptyBox, { backgroundColor: theme.sub, borderColor: theme.border }]}>
          <Ionicons name="desktop-outline" size={26} color={theme.text3} />
          <Text style={[styles.emptyTitle, { color: theme.text2 }]}>暂未配对任何电脑</Text>
          <Text style={[styles.emptySub, { color: theme.text3 }]}>
            点击下方按钮扫码连接你的桌面端星舵
          </Text>
        </View>
      ) : (
        <ScrollView
          style={styles.listScroll}
          contentContainerStyle={styles.list}
          showsVerticalScrollIndicator={false}
          nestedScrollEnabled
        >
          {spaceGroups.map((group, idx) => {
            const onlineCount = group.members.filter(isHostOnline).length;
            const label =
              spaceGroups.length > 1
                ? `我的空间 (${group.spaceId.slice(0, 6)}) · ${onlineCount}/${group.members.length} 台在线`
                : `我的空间 · ${onlineCount}/${group.members.length} 台在线`;
            return (
              <View key={group.spaceId} style={[styles.group, idx > 0 && styles.groupSpaced]}>
                <View style={styles.groupHeader}>
                  <View
                    style={[
                      styles.groupDot,
                      { backgroundColor: onlineCount > 0 ? theme.ok : theme.text3 },
                    ]}
                  />
                  <Text style={[styles.groupTitle, { color: theme.text2 }]} numberOfLines={1}>
                    {label}
                  </Text>
                </View>
                <View style={styles.list}>{group.members.map(h => renderHostRow(h, true))}</View>
              </View>
            );
          })}

          {standaloneHosts.length > 0 && (
            <View style={[styles.group, spaceGroups.length > 0 && styles.groupSpaced]}>
              {spaceGroups.length > 0 && (
                <View style={styles.groupHeader}>
                  <Text style={[styles.groupTitle, { color: theme.text3 }]}>独立电脑</Text>
                </View>
              )}
              <View style={styles.list}>{standaloneHosts.map(h => renderHostRow(h, false))}</View>
            </View>
          )}
        </ScrollView>
      )}

      <View style={styles.actions}>
        <GlassButton
          theme={theme}
          variant="primary"
          size="md"
          icon="qr-code-outline"
          label="扫码添加新电脑"
          onPress={() => {
            onClose();
            onAddHost();
          }}
        />
        <GlassButton
          theme={theme}
          variant="glass"
          size="md"
          icon="refresh-outline"
          label="重新探测连接"
          onPress={() => {
            onReconnect();
            onClose();
          }}
        />
      </View>
    </BottomSheet>
  );
}

const styles = StyleSheet.create({
  listScroll: { maxHeight: 340 },
  list: { gap: 8 },
  emptyBox: {
    alignItems: 'center',
    justifyContent: 'center',
    paddingVertical: 24,
    paddingHorizontal: 16,
    borderRadius: 12,
    borderWidth: 1,
    gap: 6,
  },
  emptyTitle: { fontSize: 14, fontWeight: '600' },
  emptySub: { fontSize: 12, textAlign: 'center' },
  group: { gap: 6 },
  groupSpaced: { marginTop: 6 },
  groupHeader: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 2,
  },
  groupDot: { width: 6, height: 6, borderRadius: 3 },
  groupTitle: { fontSize: 12, fontWeight: '600', flex: 1 },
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
  loadTag: { fontSize: 11.5, fontWeight: '600' },
  actions: { marginTop: 14, gap: 8 },
});
