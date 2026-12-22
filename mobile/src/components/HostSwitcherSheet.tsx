import React, { useEffect, useMemo, useRef, useState } from 'react';
import { Alert, Pressable, ScrollView, StyleSheet, Text, TextInput, View } from 'react-native';
import * as Haptics from 'expo-haptics';
import { Ionicons } from '@expo/vector-icons';
import { BottomSheet } from './BottomSheet';
import { GlassButton } from './LiquidGlass';
import { resolvePeerHostName } from '../utils/dispatchHelpers';
import { resolveHostConnectStatus } from '../utils/taskAttributes';
import { RADIUS, type ThemePalette } from '../theme';
import type {
  ConnectionSnapshot,
  MobileSpaceMember,
  MobileSpacePeer,
  MobileSyncSpaceInfo,
  PairedHostRecord,
} from '../types';

interface HostSwitcherSheetProps {
  visible: boolean;
  theme: ThemePalette;
  hosts: PairedHostRecord[];
  activeHostId: string;
  syncSpace?: MobileSyncSpaceInfo | null;
  conn: ConnectionSnapshot;
  onClose: () => void;
  onSelectHost: (hostId: string) => void;
  onAddHost: () => void;
  onReconnect: () => void;
  onRenameMember?: (hostId: string, customName: string) => Promise<void>;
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
  syncSpace,
  conn,
  onClose,
  onSelectHost,
  onAddHost,
  onReconnect,
  onRenameMember,
}: HostSwitcherSheetProps) {
  const [renamingHostId, setRenamingHostId] = useState('');
  const [renameDraft, setRenameDraft] = useState('');
  const [renameSaving, setRenameSaving] = useState(false);
  const mountedRef = useRef(true);
  const renameSavingRef = useRef(false);
  const renameGenRef = useRef(0);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      renameGenRef.current += 1;
      renameSavingRef.current = false;
    };
  }, []);

  useEffect(() => {
    if (!visible) {
      renameGenRef.current += 1;
      renameSavingRef.current = false;
      setRenamingHostId('');
      setRenameDraft('');
      setRenameSaving(false);
    }
  }, [visible]);

  const peerById = useMemo(() => {
    const map = new Map<string, MobileSpacePeer>();
    for (const p of syncSpace?.peers || []) {
      if (p?.hostId) map.set(p.hostId, p);
    }
    return map;
  }, [syncSpace]);

  const memberById = useMemo(() => {
    const map = new Map<string, MobileSpaceMember>();
    for (const m of syncSpace?.members || []) {
      if (m?.hostId) map.set(m.hostId.toLowerCase(), m);
    }
    return map;
  }, [syncSpace]);

  const lookupAlias = (hostId: string): string => {
    const aliases = syncSpace?.memberAliases;
    if (!aliases || !hostId) return '';
    const low = hostId.toLowerCase();
    for (const [k, v] of Object.entries(aliases)) {
      if (k.toLowerCase() === low && v.trim()) return v.trim();
    }
    return '';
  };

  const handleSaveRename = async (hostId: string) => {
    if (!onRenameMember || renameSavingRef.current) return;
    const nextName = renameDraft.trim().slice(0, 32);
    const gen = ++renameGenRef.current;
    renameSavingRef.current = true;
    setRenameSaving(true);
    try {
      await onRenameMember(hostId, nextName);
      if (!mountedRef.current || renameGenRef.current !== gen) return;
      setRenamingHostId('');
      setRenameDraft('');
    } catch (err) {
      if (!mountedRef.current || renameGenRef.current !== gen) return;
      const msg = err instanceof Error ? err.message : String(err || '请稍后重试');
      Alert.alert('修改名称失败', msg);
    } finally {
      if (renameGenRef.current === gen) {
        renameSavingRef.current = false;
        if (mountedRef.current) {
          setRenameSaving(false);
        }
      }
    }
  };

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

  const getHostStatus = (h: PairedHostRecord) =>
    resolveHostConnectStatus({
      host: h,
      peer: peerById.get(h.hostId) || null,
      isActive: h.hostId === activeHostId,
      connState: conn.state,
    });

  const renderHostRow = (h: PairedHostRecord, inSpace: boolean) => {
    const isCur = h.hostId === activeHostId;
    const status = getHostStatus(h);
    const activeRuns = typeof h.activeRuns === 'number' ? h.activeRuns : 0;
    const runsBadge = activeRuns > 0 ? `${activeRuns} 运行中` : '空闲';
    const member = memberById.get(h.hostId.toLowerCase());
    const customAlias = member?.customName?.trim() || lookupAlias(h.hostId);
    const displayName =
      resolvePeerHostName(h.hostId, syncSpace?.peers, h.hostName, syncSpace?.memberAliases) || h.hostName;
    const origHostName = member?.hostName?.trim() || '';
    const origLabel =
      customAlias && origHostName && customAlias !== origHostName ? `原名 ${origHostName}` : '';
    const isRenaming = renamingHostId === h.hostId;
    const canRename = Boolean(inSpace && onRenameMember && conn.state === 'connected');

    let subText = `ID: ${h.hostId}`;
    if (isCur) {
      if (status.connectReachable) {
        const routeText = `${ROUTE_LABEL[conn.routeKind || 'relay'] || '已连接'}${conn.latencyMs ? ` · ${conn.latencyMs}ms` : ''}`;
        subText = inSpace ? `${routeText} · ${runsBadge}` : routeText;
      } else if (conn.state === 'connecting') {
        subText = '连接中…';
      } else {
        subText = '离线（仅展示缓存）';
      }
    } else if (inSpace) {
      if (status.syncOnlyOnline) {
        subText = '同步在线 · 未开手机互联';
      } else if (status.connectReachable) {
        subText = `在线 · ${runsBadge}`;
      } else {
        subText = status.mobileConnectEnabled === false ? '离线 · 未开手机互联' : '离线';
      }
    }

    const dotBg = status.connectReachable
      ? theme.ok
      : status.syncOnlyOnline || isCur
        ? theme.warn
        : theme.text3;

    if (isRenaming) {
      return (
        <View
          key={h.hostId}
          style={[
            styles.renameCard,
            {
              backgroundColor: theme.sub,
              borderColor: theme.accent,
            },
          ]}
        >
          <TextInput
            style={[
              styles.renameInput,
              {
                backgroundColor: theme.card,
                borderColor: theme.border,
                color: theme.text1,
              },
            ]}
            value={renameDraft}
            onChangeText={setRenameDraft}
            maxLength={32}
            placeholder="输入自定义名称（留空恢复默认）"
            placeholderTextColor={theme.text3}
            editable={!renameSaving}
            autoFocus
            returnKeyType="done"
            onSubmitEditing={() => void handleSaveRename(h.hostId)}
          />
          <View style={styles.renameActs}>
            <Pressable
              disabled={renameSaving}
              onPress={() => {
                setRenamingHostId('');
                setRenameDraft('');
              }}
              style={[styles.renameBtn, { borderColor: theme.border, backgroundColor: theme.card }]}
            >
              <Text style={{ color: theme.text2, fontSize: 12, fontWeight: '600' }}>取消</Text>
            </Pressable>
            <Pressable
              disabled={renameSaving}
              onPress={() => void handleSaveRename(h.hostId)}
              style={[
                styles.renameBtn,
                { borderColor: theme.accent, backgroundColor: theme.accent, opacity: renameSaving ? 0.6 : 1 },
              ]}
            >
              <Text style={{ color: theme.accentFg, fontSize: 12, fontWeight: '600' }}>
                {renameSaving ? '保存中…' : '保存'}
              </Text>
            </Pressable>
          </View>
        </View>
      );
    }

    return (
      <Pressable
        key={h.hostId}
        style={[
          styles.row,
          {
            backgroundColor: isCur ? theme.accentSoft : theme.sub,
            borderColor: isCur
              ? theme.accent
              : status.syncOnlyOnline
                ? theme.warnBorder
                : theme.border,
          },
        ]}
        onPress={() => {
          if (status.shouldBlockSwitch) {
            Haptics.notificationAsync(Haptics.NotificationFeedbackType.Warning).catch(() => {});
            Alert.alert(
              '该电脑未开启移动直连',
              `「${displayName}」当前仅通过多端同步在线，尚未开启星舵移动直连（StarHelm Connect）。\n\n请先在该电脑的星舵设置中开启「移动端连接」，再切换直连控制。`,
              [{ text: '知道了' }],
            );
            return;
          }
          Haptics.selectionAsync().catch(() => {});
          onSelectHost(h.hostId);
          onClose();
        }}
      >
        <View style={[styles.dot, { backgroundColor: dotBg }]} />
        <View style={styles.info}>
          <Text style={[styles.name, { color: theme.text1 }]} numberOfLines={1}>
            {displayName}
          </Text>
          {origLabel ? (
            <Text style={[styles.origSub, { color: theme.text3 }]} numberOfLines={1}>
              {origLabel}
            </Text>
          ) : null}
          <Text
            style={[styles.sub, { color: status.syncOnlyOnline ? theme.warn : theme.text2 }]}
            numberOfLines={1}
          >
            {subText}
          </Text>
        </View>
        <View style={styles.rightCluster}>
          {canRename ? (
            <Pressable
              hitSlop={8}
              accessibilityLabel="改名"
              onPress={e => {
                e.stopPropagation?.();
                Haptics.selectionAsync().catch(() => {});
                setRenamingHostId(h.hostId);
                setRenameDraft(customAlias);
              }}
              style={[
                styles.renameTrigger,
                { backgroundColor: theme.card, borderColor: theme.border },
              ]}
            >
              <Text style={{ color: theme.text2, fontSize: 11, fontWeight: '600' }}>改名</Text>
            </Pressable>
          ) : null}
          {isCur ? (
            <View
              style={[
                styles.statusBadge,
                { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder },
              ]}
            >
              <Text style={[styles.statusBadgeText, { color: theme.accent }]}>当前</Text>
            </View>
          ) : status.syncOnlyOnline ? (
            <View
              style={[
                styles.statusBadge,
                { backgroundColor: theme.warnSoft, borderColor: theme.warnBorder },
              ]}
            >
              <Text style={[styles.statusBadgeText, { color: theme.warn }]}>仅同步</Text>
            </View>
          ) : inSpace && status.connectReachable && activeRuns > 0 ? (
            <View
              style={[
                styles.statusBadge,
                { backgroundColor: theme.card, borderColor: theme.border },
              ]}
            >
              <Text style={[styles.statusBadgeText, { color: theme.text2 }]}>{activeRuns} 任务</Text>
            </View>
          ) : null}
        </View>
      </Pressable>
    );
  };

  return (
    <BottomSheet visible={visible} title="切换电脑" theme={theme} onClose={onClose}>
      {hosts.length === 0 ? (
        <View style={[styles.emptyBox, { backgroundColor: theme.sub, borderColor: theme.border }]}>
          <Ionicons name="desktop-outline" size={26} color={theme.text3} />
          <Text style={[styles.emptyTitle, { color: theme.text2 }]}>暂未配对任何电脑</Text>
        </View>
      ) : (
        <ScrollView
          style={styles.listScroll}
          contentContainerStyle={styles.list}
          showsVerticalScrollIndicator={false}
          nestedScrollEnabled
        >
          {spaceGroups.map((group, idx) => {
            const statuses = group.members.map(getHostStatus);
            const syncOnlineCount = statuses.filter(s => s.syncOnline).length;
            const connectOnlineCount = statuses.filter(s => s.connectReachable).length;
            const prefix =
              spaceGroups.length > 1
                ? `我的空间 (${group.spaceId.slice(0, 6)})`
                : '我的空间';
            const label =
              syncOnlineCount > connectOnlineCount
                ? `${prefix} · ${connectOnlineCount}/${group.members.length} 可直连 · ${syncOnlineCount} 台在线`
                : `${prefix} · ${syncOnlineCount}/${group.members.length} 台在线`;
            return (
              <View key={group.spaceId} style={[styles.group, idx > 0 && styles.groupSpaced]}>
                <View style={styles.groupHeader}>
                  <View
                    style={[
                      styles.groupDot,
                      {
                        backgroundColor:
                          connectOnlineCount > 0
                            ? theme.ok
                            : syncOnlineCount > 0
                              ? theme.warn
                              : theme.text3,
                      },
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
    borderWidth: StyleSheet.hairlineWidth,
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
    borderWidth: StyleSheet.hairlineWidth,
  },
  dot: { width: 8, height: 8, borderRadius: 4 },
  info: { flex: 1, minWidth: 0 },
  name: { fontSize: 15, fontWeight: '600' },
  origSub: { fontSize: 11, marginTop: 1 },
  sub: { fontSize: 12, marginTop: 2 },
  rightCluster: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    flexShrink: 0,
  },
  statusBadge: {
    minWidth: 48,
    paddingHorizontal: 9,
    paddingVertical: 4,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
    alignItems: 'center',
    justifyContent: 'center',
    flexShrink: 0,
  },
  statusBadgeText: { fontSize: 11, fontWeight: '700' },
  renameTrigger: {
    paddingHorizontal: 9,
    paddingVertical: 4,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
    flexShrink: 0,
  },
  renameCard: {
    padding: 10,
    borderRadius: 12,
    borderWidth: StyleSheet.hairlineWidth,
    gap: 8,
  },
  renameInput: {
    height: 36,
    borderRadius: 8,
    borderWidth: StyleSheet.hairlineWidth,
    paddingHorizontal: 10,
    fontSize: 13.5,
  },
  renameActs: {
    flexDirection: 'row',
    justifyContent: 'flex-end',
    gap: 8,
  },
  renameBtn: {
    minHeight: 34,
    paddingHorizontal: 14,
    paddingVertical: 6,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
    alignItems: 'center',
    justifyContent: 'center',
  },
  actions: { marginTop: 14, gap: 8 },
});
