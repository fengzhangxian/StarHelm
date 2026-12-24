import React, { useEffect, useMemo, useRef, useState } from 'react';
import {
  Alert,
  Animated,
  BackHandler,
  Easing,
  KeyboardAvoidingView,
  Linking,
  Platform,
  Pressable,
  ScrollView,
  StyleSheet,
  Text,
  TextInput,
  View,
} from 'react-native';
import * as Haptics from 'expo-haptics';
import { LinearGradient } from 'expo-linear-gradient';
import { Ionicons } from '@expo/vector-icons';
import { useSafeAreaInsets } from 'react-native-safe-area-context';
import { GlassButton, GlassSurface, GlassSwitch, StarHelmLogo } from '../components/LiquidGlass';
import { triggerLocalAlertNotification } from '../push/notifications';
import {
  DARK_THEME_LIST,
  LIGHT_THEME_LIST,
  RADIUS,
  type ThemePalette,
} from '../theme';
import {
  FONT_PRESET_LIST,
  FONT_SCALE_LIST,
  resolvePlatformFontFamily,
} from '../typography';
import { formatBytes, getInstalledAppVersion, RELEASES_PAGE_URL } from '../utils/updater';
import { resolvePeerHostName } from '../utils/dispatchHelpers';
import { loadOfflineMailboxConfig, saveOfflineMailboxConfig } from '../storage/store';
import { parseSyncJoinUriToOfflineConfig } from '../storage/spaceStore';
import { decodeB64Url } from '../crypto/e2ee';
import type {
  ConnectionSnapshot,
  MobileFeaturePrefs,
  MobileSyncSpaceInfo,
  NotificationPrefs,
  OfflineMailboxConfig,
  PairedHostRecord,
  SyncExecMode,
  ThemePreference,
  TypographyPrefs,
  UpdateCheckResult,
  UpdatePrefs,
} from '../types';

type SettingsSubpage = 'connection' | 'notifications' | 'features' | 'theme' | 'typography' | 'about';

export function isValidHttpUrl(raw: string): boolean {
  const trimmed = typeof raw === 'string' ? raw.trim() : '';
  if (!trimmed || /\s/.test(trimmed) || !/^https?:\/\/[^/\s]+/i.test(trimmed)) return false;
  try {
    const parsed = new URL(trimmed);
    return (parsed.protocol === 'http:' || parsed.protocol === 'https:') && Boolean(parsed.hostname);
  } catch {
    return false;
  }
}

export function isValidEpochKeyB64(raw: string): boolean {
  const trimmed = typeof raw === 'string' ? raw.trim() : '';
  if (!trimmed || !/^[A-Za-z0-9+/_-]+={0,2}$/.test(trimmed)) return false;
  if (trimmed.includes('=') && trimmed.length % 4 !== 0) return false;
  try {
    return decodeB64Url(trimmed).length === 32;
  } catch {
    return false;
  }
}

export function resolveSafeReleaseUrl(releaseUrl?: string | null): string {
  const trimmed = typeof releaseUrl === 'string' ? releaseUrl.trim() : '';
  return /^https?:\/\//i.test(trimmed) && isValidHttpUrl(trimmed) ? trimmed : RELEASES_PAGE_URL;
}

export function isValidDndTime(raw: string): boolean {
  const trimmed = typeof raw === 'string' ? raw.trim() : '';
  return /^([01]\d|2[0-3]):[0-5]\d$/.test(trimmed);
}

const VALID_SYNC_EXEC_MODES: ReadonlySet<SyncExecMode> = new Set([
  'auto',
  'ordered',
  'round_robin',
  'random',
  'least_busy',
]);

export function normalizeSyncExecMode(
  raw?: string | null,
  preferredExecHostId?: string | null,
): SyncExecMode {
  const normalized = typeof raw === 'string' ? raw.trim().toLowerCase() : '';
  if (VALID_SYNC_EXEC_MODES.has(normalized as SyncExecMode)) {
    return normalized as SyncExecMode;
  }
  return typeof preferredExecHostId === 'string' && preferredExecHostId.trim()
    ? 'ordered'
    : 'auto';
}

export interface SyncDesktopMemberEntry {
  hostId: string;
  hostName: string;
  online: boolean;
}

export function buildOrderedDesktopMembers(
  syncSpace: MobileSyncSpaceInfo | null | undefined,
  configuredOrder?: readonly string[] | null,
): SyncDesktopMemberEntry[] {
  if (!syncSpace) return [];
  const byId = new Map<string, SyncDesktopMemberEntry>();
  const baseOrder: string[] = [];
  for (const peer of syncSpace.peers || []) {
    const id = String(peer?.hostId || '').trim();
    if (!id || byId.has(id) || peer.role === 'mobile_client') continue;
    byId.set(id, {
      hostId: id,
      hostName: peer.hostName || id,
      online: Boolean(peer.online),
    });
    baseOrder.push(id);
  }
  for (const member of syncSpace.members || []) {
    const id = String(member?.hostId || '').trim();
    if (!id || byId.has(id) || member.role === 'mobile_client') continue;
    byId.set(id, {
      hostId: id,
      hostName: member.hostName || id,
      online: Boolean(member.online),
    });
    baseOrder.push(id);
  }
  const preferredOrder =
    Array.isArray(configuredOrder) && configuredOrder.length > 0
      ? configuredOrder
      : Array.isArray(syncSpace.execHostOrder) && syncSpace.execHostOrder.length > 0
        ? syncSpace.execHostOrder
        : syncSpace.preferredExecHostId
          ? [syncSpace.preferredExecHostId]
          : [];
  const seen = new Set<string>();
  const out: SyncDesktopMemberEntry[] = [];
  for (const rawId of preferredOrder) {
    const id = String(rawId || '').trim();
    if (!id || seen.has(id)) continue;
    const entry = byId.get(id);
    if (!entry) continue;
    seen.add(id);
    out.push(entry);
  }
  for (const id of baseOrder) {
    if (seen.has(id)) continue;
    const entry = byId.get(id);
    if (!entry) continue;
    seen.add(id);
    out.push(entry);
  }
  return out;
}

export function reorderDesktopHostIds(
  hostIds: readonly string[],
  hostId: string,
  direction: 'up' | 'down',
): string[] {
  const next = [...hostIds];
  const idx = next.indexOf(hostId);
  if (idx < 0) return next;
  const swapIdx = direction === 'up' ? idx - 1 : idx + 1;
  if (swapIdx < 0 || swapIdx >= next.length) return next;
  const tmp = next[swapIdx];
  next[swapIdx] = next[idx];
  next[idx] = tmp;
  return next;
}

const SYNC_EXEC_MODE_OPTIONS: ReadonlyArray<{
  mode: SyncExecMode;
  label: string;
  icon: keyof typeof Ionicons.glyphMap;
}> = [
  { mode: 'auto', label: '自动竞争', icon: 'sparkles-outline' },
  { mode: 'ordered', label: '顺序优先', icon: 'list-outline' },
  { mode: 'round_robin', label: '轮换均衡', icon: 'repeat-outline' },
  { mode: 'random', label: '随机分配', icon: 'shuffle-outline' },
  { mode: 'least_busy', label: '最闲优先', icon: 'speedometer-outline' },
];

interface SettingsScreenProps {
  theme: ThemePalette;
  themePref: ThemePreference;
  typography: TypographyPrefs;
  featurePrefs: MobileFeaturePrefs;
  hostCodeReviewAvailable?: boolean;
  splitMaxConcurrency?: number;
  onChangeSplitMaxConcurrency?: (n: number) => Promise<void> | void;
  splitAmbiguityPolicy?: 'draft_with_warning' | 'clarify_first';
  onChangeSplitAmbiguityPolicy?: (policy: 'draft_with_warning' | 'clarify_first') => Promise<void> | void;
  updatePrefs: UpdatePrefs;
  updateInfo: UpdateCheckResult | null;
  checkingUpdate: boolean;
  updateError: string;
  hosts: PairedHostRecord[];
  activeHost: PairedHostRecord | null;
  syncSpace?: MobileSyncSpaceInfo | null;
  memberAliases?: Record<string, string> | null;
  onSetSyncExecPolicy?: (
    mode: SyncExecMode,
    hostOrder: string[],
  ) => Promise<{
    ok?: boolean;
    execMode?: string;
    execHostOrder?: string[];
    activeExecHostId?: string;
    preferredExecHostId?: string;
    preferredExecHostOnline?: boolean;
    syncSpace?: MobileSyncSpaceInfo;
  } | void> | void;
  onSetPreferredExecHost?: (hostId: string) => Promise<{
    ok?: boolean;
    preferredExecHostId?: string;
    preferredExecHostOnline?: boolean;
    syncSpace?: MobileSyncSpaceInfo;
  } | void> | void;
  conn: ConnectionSnapshot;
  notifPrefs: NotificationPrefs;
  devicePubFingerprint: string;
  mobileDeviceId?: string;
  offlineMailboxMode?: boolean;
  onOfflineMailboxConfigChanged?: (cfg: OfflineMailboxConfig | null) => void;
  onChangeTheme: (v: ThemePreference) => void;
  onChangeTypography: (next: TypographyPrefs) => void;
  onChangeFeaturePrefs: (next: MobileFeaturePrefs) => void;
  onChangeUpdatePrefs: (next: UpdatePrefs) => void;
  onCheckUpdate: () => void;
  onOpenUpdateModal: () => void;
  onOpenHostSwitcher: () => void;
  onOpenPairScanner: () => void;
  onUpdateRelayUrl: (hostId: string, relayUrl: string) => void;
  onUpdateNotifPrefs: (p: NotificationPrefs) => void;
  onTestHostNotification?: () => Promise<void>;
  onUnbindHost: (hostId: string) => void;
  onReconnect: () => void;
  onSubpageChange?: (inSubpage: boolean) => void;
  active?: boolean;
}

interface SearchableSettingItem {
  id: string;
  subpage: SettingsSubpage;
  icon: keyof typeof Ionicons.glyphMap;
  title: string;
  groupLabel: string;
  keywords: string;
}

const SUBPAGE_META: Record<
  SettingsSubpage,
  { title: string; icon: keyof typeof Ionicons.glyphMap }
> = {
  connection: { title: '连接与电脑管理', icon: 'laptop-outline' },
  notifications: { title: '推送通知与免打扰', icon: 'notifications-outline' },
  features: { title: '功能入口', icon: 'apps-outline' },
  theme: { title: '主题与外观', icon: 'color-palette-outline' },
  typography: { title: '字体与排版', icon: 'text-outline' },
  about: { title: '软件更新与关于', icon: 'shield-checkmark-outline' },
};

const SEARCHABLE_SETTINGS: SearchableSettingItem[] = [
  {
    id: 'conn-host',
    subpage: 'connection',
    icon: 'laptop-outline',
    title: '配对电脑与连接状态',
    groupLabel: '连接与电脑管理',
    keywords: '连接 电脑 配对 扫码 切换 重连 局域网 tailscale 解绑 host pair',
  },
  {
    id: 'conn-relay',
    subpage: 'connection',
    icon: 'globe-outline',
    title: '自定义中继地址',
    groupLabel: '连接与电脑管理',
    keywords: '中继 地址 relay 服务器 域名 托管',
  },
  {
    id: 'conn-pref-exec-host',
    subpage: 'connection',
    icon: 'star-outline',
    title: '自动执行分配模式',
    groupLabel: '连接与电脑管理',
    keywords: '自动执行 优先执行主机 自动分配 自动竞争 顺序优先 顺序 轮换均衡 轮换 随机分配 随机 最闲优先 最闲 主机 多端 同步 接管 preferred host exec mode',
  },
  {
    id: 'conn-offline-mailbox',
    subpage: 'connection',
    icon: 'mail-unread-outline',
    title: '离线盲信箱直连',
    groupLabel: '连接与电脑管理',
    keywords: '离线 盲信箱 sync-join webdav relay 同步 配对串 全电脑离线',
  },
  {
    id: 'notif-events',
    subpage: 'notifications',
    icon: 'notifications-outline',
    title: '提醒类型（审批 / 完成 / 代码评审）',
    groupLabel: '推送通知与免打扰',
    keywords: '通知 推送 提醒 检查点 审批 完成 失败 代码评审',
  },
  {
    id: 'notif-sound',
    subpage: 'notifications',
    icon: 'volume-medium-outline',
    title: '提示音与震动提醒',
    groupLabel: '推送通知与免打扰',
    keywords: '声音 提示音 静音 震动 触觉 反馈 测试提醒',
  },
  {
    id: 'notif-dnd',
    subpage: 'notifications',
    icon: 'moon-outline',
    title: '夜间免打扰时段',
    groupLabel: '推送通知与免打扰',
    keywords: '免打扰 夜间 勿扰 时段 静音 dnd',
  },
  {
    id: 'feat-split',
    subpage: 'features',
    icon: 'sparkles-outline',
    title: 'AI 智能拆单入口与并发',
    groupLabel: '功能入口',
    keywords: '拆单 ai拆单 批量拆单 拆解 并发 并发数 入口 导航 开关 split concurrency',
  },
  {
    id: 'feat-codereview',
    subpage: 'features',
    icon: 'git-pull-request-outline',
    title: '代码评审入口',
    groupLabel: '功能入口',
    keywords: '评审 代码评审 cr mr 入口 导航 开关 codereview',
  },
  {
    id: 'theme-all',
    subpage: 'theme',
    icon: 'color-palette-outline',
    title: '主题配色与深浅外观',
    groupLabel: '主题与外观',
    keywords: '主题 外观 配色 深色 浅色 暗黑 日间 跟随系统 曜黑 琉璃 theme dark light',
  },
  {
    id: 'typo-font',
    subpage: 'typography',
    icon: 'text-outline',
    title: '全局字体与字号缩放',
    groupLabel: '字体与排版',
    keywords: '字体 字号 大小 排版 缩放 黑体 宋体 楷体 阅读 font scale',
  },
  {
    id: 'about-update',
    subpage: 'about',
    icon: 'download-outline',
    title: '检查更新与自动检测',
    groupLabel: '软件更新与关于',
    keywords: '更新 升级 版本 下载 安装 自动检测 apk release update',
  },
  {
    id: 'about-fp',
    subpage: 'about',
    icon: 'key-outline',
    title: '版本信息与设备公钥指纹',
    groupLabel: '软件更新与关于',
    keywords: '关于 版本 公钥 指纹 加密 设备 about',
  },
];

const ROUTE_LABEL: Record<string, string> = {
  lan: '局域网直连',
  tailscale: 'Tailscale 直连',
  relay: '托管中继（端到端加密）',
};

const ROUTE_SHORT: Record<string, string> = {
  lan: '局域网',
  tailscale: 'Tailscale',
  relay: '中继',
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
          borderColor: selected ? currentTheme.accent : currentTheme.border,
          borderWidth: selected ? 1.2 : StyleSheet.hairlineWidth,
          opacity: pressed ? 0.88 : 1,
        },
      ]}
    >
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
          <View
            style={[
              styles.miniCodeWell,
              { backgroundColor: item.codeBlockBg, borderColor: item.border },
            ]}
          >
            <View style={[styles.miniCodeLine, { backgroundColor: item.accent, width: '34%' }]} />
            <View style={[styles.miniCodeLine, { backgroundColor: item.codeBlockText, width: '68%', opacity: 0.72 }]} />
          </View>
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
        <View style={styles.themeTaglineRow}>
          <Text style={[styles.themeTagline, { color: currentTheme.text3 }]} numberOfLines={1}>
            {item.tagline}
          </Text>
        </View>
      </View>
    </Pressable>
  );
}

function MenuRow({
  theme,
  icon,
  iconBg,
  iconColor,
  title,
  value,
  swatchColor,
  badgeText,
  showDivider,
  onPress,
}: {
  theme: ThemePalette;
  icon: keyof typeof Ionicons.glyphMap;
  iconBg: string;
  iconColor: string;
  title: string;
  value?: string;
  swatchColor?: string;
  badgeText?: string;
  showDivider?: boolean;
  onPress: () => void;
}) {
  return (
    <Pressable
      onPress={() => {
        Haptics.selectionAsync().catch(() => {});
        onPress();
      }}
      style={({ pressed }) => [
        styles.menuRow,
        showDivider && { borderBottomWidth: StyleSheet.hairlineWidth, borderBottomColor: theme.border },
        pressed && { backgroundColor: theme.sub },
      ]}
    >
      <View style={[styles.menuIconBox, { backgroundColor: iconBg }]}>
        <Ionicons name={icon} size={16} color={iconColor} />
      </View>
      <Text style={[styles.menuTitle, { color: theme.text1 }]} numberOfLines={1}>
        {title}
      </Text>
      <View style={styles.menuRight}>
        {badgeText ? (
          <View
            style={[
              styles.menuBadge,
              { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder },
            ]}
          >
            <Text style={{ color: theme.accent, fontSize: 11, fontWeight: '700' }} numberOfLines={1}>
              {badgeText}
            </Text>
          </View>
        ) : (
          <>
            {swatchColor ? <View style={[styles.menuSwatchDot, { backgroundColor: swatchColor }]} /> : null}
            {value ? (
              <Text style={[styles.menuValue, { color: theme.text3 }]} numberOfLines={1}>
                {value}
              </Text>
            ) : null}
          </>
        )}
        <Ionicons name="chevron-forward" size={15} color={theme.text3} />
      </View>
    </Pressable>
  );
}

export const SettingsScreen = React.memo(function SettingsScreen({
  active = true,
  theme,
  themePref,
  typography,
  featurePrefs,
  hostCodeReviewAvailable = false,
  splitMaxConcurrency = 3,
  onChangeSplitMaxConcurrency,
  splitAmbiguityPolicy = 'draft_with_warning',
  onChangeSplitAmbiguityPolicy,
  updatePrefs,
  updateInfo,
  checkingUpdate,
  updateError,
  hosts,
  activeHost,
  syncSpace,
  memberAliases,
  onSetSyncExecPolicy,
  onSetPreferredExecHost,
  conn,
  notifPrefs,
  devicePubFingerprint,
  mobileDeviceId,
  offlineMailboxMode = false,
  onOfflineMailboxConfigChanged,
  onChangeTheme,
  onChangeTypography,
  onChangeFeaturePrefs,
  onChangeUpdatePrefs,
  onCheckUpdate,
  onOpenUpdateModal,
  onOpenHostSwitcher,
  onOpenPairScanner,
  onUpdateRelayUrl,
  onUpdateNotifPrefs,
  onTestHostNotification,
  onUnbindHost,
  onReconnect,
  onSubpageChange,
}: SettingsScreenProps) {
  const insets = useSafeAreaInsets();
  const mountedRef = useRef(true);
  const [activeSubpage, setActiveSubpage] = useState<SettingsSubpage | null>(null);
  const [searchQuery, setSearchQuery] = useState('');
  const [relayDraft, setRelayDraft] = useState(activeHost?.relayUrl || '');
  const [dndStartDraft, setDndStartDraft] = useState(notifPrefs.dndStart || '');
  const [dndEndDraft, setDndEndDraft] = useState(notifPrefs.dndEnd || '');
  const [dndHint, setDndHint] = useState('');
  const dndStartDraftRef = useRef(notifPrefs.dndStart || '');
  const dndEndDraftRef = useRef(notifPrefs.dndEnd || '');
  const lastCommittedDndRef = useRef({
    dndStart: (notifPrefs.dndStart || '').trim(),
    dndEnd: (notifPrefs.dndEnd || '').trim(),
  });
  const testingHostNotifRef = useRef(false);
  const [testingHostNotif, setTestingHostNotif] = useState(false);
  const testingLocalNotifRef = useRef(false);
  const [testingLocalNotif, setTestingLocalNotif] = useState(false);
  const savingSplitPrefRef = useRef(false);
  const [savingSplitPref, setSavingSplitPref] = useState(false);
  const prefHostLockRef = useRef(false);
  const [savingPrefHost, setSavingPrefHost] = useState(false);
  const [preferredExecHostId, setPreferredExecHostId] = useState(
    (syncSpace?.preferredExecHostId || '').trim(),
  );
  const [preferredExecHostOnline, setPreferredExecHostOnline] = useState<boolean | undefined>(
    syncSpace?.preferredExecHostOnline,
  );
  const execPolicyLockRef = useRef(false);
  const [savingExecPolicy, setSavingExecPolicy] = useState(false);
  const [execMode, setExecMode] = useState<SyncExecMode>(() =>
    normalizeSyncExecMode(syncSpace?.execMode, syncSpace?.preferredExecHostId),
  );
  const [execHostOrder, setExecHostOrder] = useState<string[]>(() =>
    Array.isArray(syncSpace?.execHostOrder)
      ? [...syncSpace.execHostOrder]
      : syncSpace?.preferredExecHostId
        ? [syncSpace.preferredExecHostId]
        : [],
  );
  const [activeExecHostId, setActiveExecHostId] = useState<string>(
    (syncSpace?.activeExecHostId || '').trim(),
  );
  const subAnim = useRef(new Animated.Value(0)).current;

  useEffect(() => {
    if (prefHostLockRef.current) return;
    setPreferredExecHostId((syncSpace?.preferredExecHostId || '').trim());
    setPreferredExecHostOnline(syncSpace?.preferredExecHostOnline);
  }, [syncSpace?.preferredExecHostId, syncSpace?.preferredExecHostOnline]);

  useEffect(() => {
    if (execPolicyLockRef.current) return;
    setExecMode(normalizeSyncExecMode(syncSpace?.execMode, syncSpace?.preferredExecHostId));
    setExecHostOrder(
      Array.isArray(syncSpace?.execHostOrder)
        ? [...syncSpace.execHostOrder]
        : syncSpace?.preferredExecHostId
          ? [syncSpace.preferredExecHostId]
          : [],
    );
    setActiveExecHostId((syncSpace?.activeExecHostId || '').trim());
  }, [
    syncSpace?.execMode,
    syncSpace?.execHostOrder,
    syncSpace?.activeExecHostId,
    syncSpace?.preferredExecHostId,
  ]);

  const syncDesktopMembers = useMemo(() => {
    if (!syncSpace) return [];
    const seen = new Set<string>();
    const out: Array<{ hostId: string; hostName: string; online: boolean }> = [];
    for (const peer of syncSpace.peers || []) {
      const id = String(peer?.hostId || '').trim();
      if (!id || seen.has(id) || peer.role === 'mobile_client') continue;
      seen.add(id);
      out.push({
        hostId: id,
        hostName: peer.hostName || id,
        online: Boolean(peer.online),
      });
    }
    for (const member of syncSpace.members || []) {
      const id = String(member?.hostId || '').trim();
      if (!id || seen.has(id) || member.role === 'mobile_client') continue;
      seen.add(id);
      out.push({
        hostId: id,
        hostName: member.hostName || id,
        online: Boolean(member.online),
      });
    }
    return out;
  }, [syncSpace]);

  const orderedSyncDesktopMembers = useMemo(
    () => buildOrderedDesktopMembers(syncSpace, execHostOrder),
    [syncSpace, execHostOrder],
  );

  const handleUpdateSyncExecPolicy = async (
    nextMode: SyncExecMode,
    rawNextOrder?: string[],
  ) => {
    if (!onSetSyncExecPolicy || conn.state !== 'connected') return;
    if (execPolicyLockRef.current) return;
    const currentOrderedIds = orderedSyncDesktopMembers.map(m => m.hostId);
    const nextOrder = (rawNextOrder ?? currentOrderedIds)
      .map(id => String(id || '').trim())
      .filter(Boolean);
    const sameMode = nextMode === execMode;
    const sameOrder =
      nextOrder.length === currentOrderedIds.length &&
      nextOrder.every((id, idx) => id === currentOrderedIds[idx]);
    if (sameMode && sameOrder) return;

    const prevMode = execMode;
    const prevOrder = execHostOrder;
    const prevActive = activeExecHostId;

    const onlineById = new Map(syncDesktopMembers.map(m => [m.hostId, m.online]));
    const optimisticActive =
      nextMode === 'ordered'
        ? nextOrder.find(id => onlineById.get(id)) || ''
        : nextMode === 'round_robin'
          ? prevActive && onlineById.get(prevActive)
            ? prevActive
            : nextOrder.find(id => onlineById.get(id)) || ''
          : '';

    execPolicyLockRef.current = true;
    setSavingExecPolicy(true);
    setExecMode(nextMode);
    setExecHostOrder(nextOrder);
    setActiveExecHostId(optimisticActive);
    Haptics.selectionAsync().catch(() => {});

    try {
      const res = await onSetSyncExecPolicy(nextMode, nextOrder);
      if (mountedRef.current && res && typeof res === 'object') {
        const syncedSpace = res.syncSpace;
        const syncedMode = normalizeSyncExecMode(
          syncedSpace?.execMode ?? res.execMode ?? nextMode,
          syncedSpace?.preferredExecHostId ?? res.preferredExecHostId,
        );
        const syncedOrder = Array.isArray(syncedSpace?.execHostOrder)
          ? [...syncedSpace.execHostOrder]
          : Array.isArray(res.execHostOrder)
            ? [...res.execHostOrder]
            : nextOrder;
        const rawActive = syncedSpace?.activeExecHostId ?? res.activeExecHostId;
        const syncedActive =
          rawActive !== undefined ? String(rawActive || '').trim() : optimisticActive;
        setExecMode(syncedMode);
        setExecHostOrder(syncedOrder);
        setActiveExecHostId(syncedActive);
      }
    } catch (e) {
      if (mountedRef.current) {
        setExecMode(prevMode);
        setExecHostOrder(prevOrder);
        setActiveExecHostId(prevActive);
        Alert.alert('更新执行模式失败', e instanceof Error ? e.message : String(e));
      }
    } finally {
      execPolicyLockRef.current = false;
      if (mountedRef.current) {
        setSavingExecPolicy(false);
      }
    }
  };

  const handleMoveExecHost = (hostId: string, direction: 'up' | 'down') => {
    const currentIds = orderedSyncDesktopMembers.map(m => m.hostId);
    const nextOrder = reorderDesktopHostIds(currentIds, hostId, direction);
    if (nextOrder.every((id, idx) => id === currentIds[idx])) return;
    void handleUpdateSyncExecPolicy(execMode, nextOrder);
  };

  const handleSelectPreferredExecHost = async (rawHostId: string) => {
    if (!onSetPreferredExecHost || conn.state !== 'connected') return;
    if (prefHostLockRef.current) return;
    const nextHostId = String(rawHostId || '').trim();
    if (nextHostId === preferredExecHostId) return;
    const prevHostId = preferredExecHostId;
    const prevOnline = preferredExecHostOnline;
    const targetMember = nextHostId
      ? syncDesktopMembers.find(m => m.hostId === nextHostId)
      : undefined;
    prefHostLockRef.current = true;
    setSavingPrefHost(true);
    setPreferredExecHostId(nextHostId);
    setPreferredExecHostOnline(nextHostId ? Boolean(targetMember?.online) : undefined);
    Haptics.selectionAsync().catch(() => {});
    try {
      const res = await onSetPreferredExecHost(nextHostId);
      if (mountedRef.current) {
        const syncedId =
          res && typeof res === 'object'
            ? String(
                res.syncSpace?.preferredExecHostId ??
                  res.preferredExecHostId ??
                  nextHostId,
              ).trim()
            : nextHostId;
        const syncedOnline =
          res && typeof res === 'object'
            ? (res.syncSpace?.preferredExecHostOnline ??
              res.preferredExecHostOnline ??
              (syncedId
                ? Boolean(syncDesktopMembers.find(m => m.hostId === syncedId)?.online)
                : undefined))
            : syncedId
              ? Boolean(targetMember?.online)
              : undefined;
        setPreferredExecHostId(syncedId);
        setPreferredExecHostOnline(syncedOnline);
      }
    } catch (e) {
      if (mountedRef.current) {
        setPreferredExecHostId(prevHostId);
        setPreferredExecHostOnline(prevOnline);
        Alert.alert('设置优先执行主机失败', e instanceof Error ? e.message : String(e));
      }
    } finally {
      prefHostLockRef.current = false;
      if (mountedRef.current) {
        setSavingPrefHost(false);
      }
    }
  };

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  useEffect(() => {
    const nextStart = notifPrefs.dndStart || '';
    const nextEnd = notifPrefs.dndEnd || '';
    dndStartDraftRef.current = nextStart;
    dndEndDraftRef.current = nextEnd;
    lastCommittedDndRef.current = {
      dndStart: nextStart.trim(),
      dndEnd: nextEnd.trim(),
    };
    setDndStartDraft(nextStart);
    setDndEndDraft(nextEnd);
    setDndHint('');
  }, [notifPrefs.dndStart, notifPrefs.dndEnd]);

  // Opt-in Offline Blind Mailbox configuration state
  const [mailboxCfg, setMailboxCfg] = useState<OfflineMailboxConfig | null>(null);
  const [pairUriDraft, setPairUriDraft] = useState('');
  const [showManualMailbox, setShowManualMailbox] = useState(false);
  const [mbKind, setMbKind] = useState<'relay' | 'webdav'>('relay');
  const [mbSpaceId, setMbSpaceId] = useState('');
  const [mbBaseUrl, setMbBaseUrl] = useState('');
  const [mbEpoch, setMbEpoch] = useState('1');
  const [mbEpochKey, setMbEpochKey] = useState('');
  const [mbWebdavUser, setMbWebdavUser] = useState('');
  const [mbWebdavPass, setMbWebdavPass] = useState('');
  const [mbSaving, setMbSaving] = useState(false);
  const mbSavingRef = useRef(false);
  const [mbFeedback, setMbFeedback] = useState<{ tone: 'ok' | 'err'; text: string } | null>(null);

  const resolvedMobileDeviceId =
    (mobileDeviceId || activeHost?.deviceId || '').trim() || 'mobile_client';

  const hydrateMailboxFields = (cfg: OfflineMailboxConfig | null) => {
    setMailboxCfg(cfg);
    if (cfg && cfg.enabled) {
      setMbKind(cfg.mailboxKind === 'webdav' ? 'webdav' : 'relay');
      setMbSpaceId(cfg.spaceId);
      setMbBaseUrl(cfg.baseUrl);
      setMbEpoch(String(cfg.epoch || 1));
      setMbEpochKey(cfg.epochKeyB64);
      setMbWebdavUser(cfg.webdavUsername || '');
      setMbWebdavPass(cfg.webdavPassword || '');
    } else {
      setMbKind('relay');
      setMbSpaceId(activeHost?.spaceId || '');
      setMbBaseUrl(activeHost?.relayUrl || '');
      setMbEpoch('1');
      setMbEpochKey('');
      setMbWebdavUser('');
      setMbWebdavPass('');
    }
  };

  useEffect(() => {
    let alive = true;
    void loadOfflineMailboxConfig()
      .then(cfg => {
        if (!alive) return;
        hydrateMailboxFields(cfg);
      })
      .catch(() => {});
    return () => {
      alive = false;
    };
  }, [activeSubpage === 'connection']);

  const handleSavePairUri = async () => {
    if (mbSavingRef.current || mbSaving) return;
    mbSavingRef.current = true;
    setMbSaving(true);
    setMbFeedback(null);
    try {
      const parsed = parseSyncJoinUriToOfflineConfig(pairUriDraft, resolvedMobileDeviceId);
      await saveOfflineMailboxConfig(parsed);
      hydrateMailboxFields(parsed);
      setPairUriDraft('');
      setMbFeedback({
        tone: 'ok',
        text: `已保存离线信箱配置（${parsed.mailboxKind === 'webdav' ? 'WebDAV' : 'Relay'} · 空间 ${parsed.spaceId.slice(0, 8)}）`,
      });
      onOfflineMailboxConfigChanged?.(parsed);
    } catch (err) {
      setMbFeedback({
        tone: 'err',
        text: err instanceof Error ? err.message : String(err),
      });
    } finally {
      mbSavingRef.current = false;
      setMbSaving(false);
    }
  };

  const handleSaveManualMailbox = async () => {
    if (mbSavingRef.current || mbSaving) return;
    const spaceId = mbSpaceId.trim();
    const baseUrl = mbBaseUrl.trim().replace(/\/+$/, '');
    const epochKeyB64 = mbEpochKey.trim();
    const epochNum = Math.max(1, Math.floor(Number(mbEpoch) || 1));
    if (!spaceId || !baseUrl || !epochKeyB64) {
      const msg = '请完整填写空间 ID、服务地址与空间密钥';
      setMbFeedback({ tone: 'err', text: msg });
      Alert.alert('配置不完整', msg);
      return;
    }
    if (!isValidHttpUrl(baseUrl)) {
      const msg = '服务地址格式无效，请输入以 http:// 或 https:// 开头的完整地址';
      setMbFeedback({ tone: 'err', text: msg });
      Alert.alert('服务地址无效', msg);
      return;
    }
    if (!isValidEpochKeyB64(epochKeyB64)) {
      const msg = '空间加密密钥无效，必须是 32 字节的 Base64/Base64Url 密钥';
      setMbFeedback({ tone: 'err', text: msg });
      Alert.alert('空间密钥无效', msg);
      return;
    }
    mbSavingRef.current = true;
    setMbSaving(true);
    setMbFeedback(null);
    try {
      const nextCfg: OfflineMailboxConfig = {
        enabled: true,
        spaceId,
        epoch: epochNum,
        mailboxKind: mbKind,
        baseUrl,
        epochKeyB64,
        mobileDeviceId: resolvedMobileDeviceId,
        ...(mbKind === 'webdav' && mbWebdavUser.trim() ? { webdavUsername: mbWebdavUser.trim() } : {}),
        ...(mbKind === 'webdav' && mbWebdavPass ? { webdavPassword: mbWebdavPass } : {}),
      };
      await saveOfflineMailboxConfig(nextCfg);
      hydrateMailboxFields(nextCfg);
      setMbFeedback({ tone: 'ok', text: '已保存离线盲信箱配置' });
      onOfflineMailboxConfigChanged?.(nextCfg);
    } catch (err) {
      setMbFeedback({
        tone: 'err',
        text: err instanceof Error ? err.message : String(err),
      });
    } finally {
      mbSavingRef.current = false;
      setMbSaving(false);
    }
  };

  const handleClearMailbox = async () => {
    if (mbSavingRef.current || mbSaving) return;
    mbSavingRef.current = true;
    setMbSaving(true);
    setMbFeedback(null);
    try {
      await saveOfflineMailboxConfig(null);
      hydrateMailboxFields(null);
      setPairUriDraft('');
      setMbFeedback({ tone: 'ok', text: '已清除离线信箱配置' });
      onOfflineMailboxConfigChanged?.(null);
    } catch (err) {
      setMbFeedback({
        tone: 'err',
        text: err instanceof Error ? err.message : String(err),
      });
    } finally {
      mbSavingRef.current = false;
      setMbSaving(false);
    }
  };

  const handleApplyRelayUrl = () => {
    if (!activeHost) return;
    const cleaned = relayDraft.trim();
    if (cleaned && !isValidHttpUrl(cleaned)) {
      Alert.alert('中继地址无效', '请输入以 http:// 或 https:// 开头的完整中继地址，或留空清除自定义中继。');
      return;
    }
    onUpdateRelayUrl(activeHost.hostId, cleaned);
  };

  const handleChangeDndDraft = (field: 'dndStart' | 'dndEnd', value: string) => {
    if (field === 'dndStart') {
      dndStartDraftRef.current = value;
      setDndStartDraft(value);
    } else {
      dndEndDraftRef.current = value;
      setDndEndDraft(value);
    }
    setDndHint('');
  };

  const commitDndDraft = (field: 'dndStart' | 'dndEnd', explicitValue?: string) => {
    const draftRef = field === 'dndStart' ? dndStartDraftRef : dndEndDraftRef;
    const setDraft = field === 'dndStart' ? setDndStartDraft : setDndEndDraft;
    const raw = typeof explicitValue === 'string' ? explicitValue : draftRef.current;
    const trimmed = raw.trim();
    const currentSaved = lastCommittedDndRef.current[field];
    if (trimmed === currentSaved) {
      if (raw !== currentSaved) {
        draftRef.current = currentSaved;
        setDraft(currentSaved);
      }
      return;
    }
    if (trimmed === '' || isValidDndTime(trimmed)) {
      draftRef.current = trimmed;
      lastCommittedDndRef.current = {
        ...lastCommittedDndRef.current,
        [field]: trimmed,
      };
      setDraft(trimmed);
      setDndHint('');
      onUpdateNotifPrefs({ ...notifPrefs, [field]: trimmed });
      return;
    }
    draftRef.current = currentSaved;
    setDraft(currentSaved);
    const msg = '请输入 24 小时制 HH:MM 格式（如 23:00、08:00），或留空关闭免打扰。';
    setDndHint(msg);
    Alert.alert('免打扰时间格式无效', msg);
  };

  const handleTestHostNotification = async () => {
    if (!onTestHostNotification || conn.state !== 'connected') return;
    if (testingHostNotifRef.current) return;
    testingHostNotifRef.current = true;
    setTestingHostNotif(true);
    try {
      await onTestHostNotification();
    } catch (e) {
      if (mountedRef.current) {
        Alert.alert('电脑测试通知失败', e instanceof Error ? e.message : String(e));
      }
    } finally {
      testingHostNotifRef.current = false;
      if (mountedRef.current) {
        setTestingHostNotif(false);
      }
    }
  };

  const handleChangeSplitMaxConcurrency = async (nextValue: number) => {
    if (!onChangeSplitMaxConcurrency || conn.state !== 'connected') return;
    if (savingSplitPrefRef.current) return;
    const clamped = Math.max(1, Math.min(12, nextValue));
    if (clamped === splitMaxConcurrency) return;
    savingSplitPrefRef.current = true;
    setSavingSplitPref(true);
    Haptics.selectionAsync().catch(() => {});
    try {
      await onChangeSplitMaxConcurrency(clamped);
    } catch (e) {
      if (mountedRef.current) {
        Alert.alert('保存拆单并发数失败', e instanceof Error ? e.message : String(e));
      }
    } finally {
      savingSplitPrefRef.current = false;
      if (mountedRef.current) {
        setSavingSplitPref(false);
      }
    }
  };

  const handleChangeSplitAmbiguityPolicy = async (
    nextPolicy: 'draft_with_warning' | 'clarify_first',
  ) => {
    if (!onChangeSplitAmbiguityPolicy || conn.state !== 'connected') return;
    if (savingSplitPrefRef.current) return;
    if (nextPolicy === splitAmbiguityPolicy) return;
    savingSplitPrefRef.current = true;
    setSavingSplitPref(true);
    Haptics.selectionAsync().catch(() => {});
    try {
      await onChangeSplitAmbiguityPolicy(nextPolicy);
    } catch (e) {
      if (mountedRef.current) {
        Alert.alert('保存需求歧义策略失败', e instanceof Error ? e.message : String(e));
      }
    } finally {
      savingSplitPrefRef.current = false;
      if (mountedRef.current) {
        setSavingSplitPref(false);
      }
    }
  };

  const installed = getInstalledAppVersion();
  const monoSampleFont = Platform.select({ ios: 'Menlo', android: 'monospace', default: 'monospace' });

  useEffect(() => {
    setRelayDraft(activeHost?.relayUrl || '');
  }, [activeHost?.hostId, activeHost?.relayUrl]);

  // Sync subpage visibility to root tab dock & smoothly slide in
  useEffect(() => {
    if (active) {
      onSubpageChange?.(activeSubpage !== null);
    }
    if (!activeSubpage) return;
    subAnim.setValue(0);
    Animated.timing(subAnim, {
      toValue: 1,
      duration: 175,
      easing: Easing.out(Easing.cubic),
      useNativeDriver: true,
    }).start();
  }, [active, activeSubpage, subAnim, onSubpageChange]);

  useEffect(() => {
    return () => onSubpageChange?.(false);
  }, [onSubpageChange]);

  // Android hardware back returns to Settings home first instead of leaving the app
  useEffect(() => {
    if (!active || !activeSubpage) return undefined;
    const sub = BackHandler.addEventListener('hardwareBackPress', () => {
      setActiveSubpage(null);
      return true;
    });
    return () => sub.remove();
  }, [active, activeSubpage]);

  const openSubpage = (page: SettingsSubpage) => {
    setActiveSubpage(page);
  };

  const activeHostDisplayName = useMemo(() => {
    if (!activeHost) return '';
    return (
      resolvePeerHostName(
        activeHost.hostId,
        syncSpace?.peers,
        activeHost.hostName,
        memberAliases || syncSpace?.memberAliases,
      ) || activeHost.hostName
    );
  }, [activeHost, syncSpace?.peers, syncSpace?.memberAliases, memberAliases]);

  const confirmUnbind = () => {
    if (!activeHost) return;
    Alert.alert('解绑电脑', `确定解除与「${activeHostDisplayName}」的绑定吗？解除后需重新扫码配对。`, [
      { text: '取消', style: 'cancel' },
      { text: '解绑', style: 'destructive', onPress: () => onUnbindHost(activeHost.hostId) },
    ]);
  };

  const fontLabel =
    FONT_PRESET_LIST.find(f => f.id === typography.fontPreset)?.label || '系统黑体';

  const notifSummary = useMemo(() => {
    const parts: string[] = [];
    parts.push(notifPrefs.soundEnabled !== false ? '声音开' : '静音');
    if (notifPrefs.dndStart?.trim() && notifPrefs.dndEnd?.trim()) {
      parts.push(`免打扰 ${notifPrefs.dndStart.trim()}`);
    } else {
      parts.push(notifPrefs.vibrateEnabled !== false ? '震动开' : '震动关');
    }
    return parts.join(' · ');
  }, [notifPrefs]);

  const themeSummary = themePref === 'system' ? `跟随系统 · ${theme.name}` : theme.name;

  const searchResults = useMemo(() => {
    const q = searchQuery.trim().toLowerCase();
    if (!q) return [];
    return SEARCHABLE_SETTINGS.filter(
      item =>
        item.title.toLowerCase().includes(q) ||
        item.groupLabel.toLowerCase().includes(q) ||
        item.keywords.toLowerCase().includes(q),
    );
  }, [searchQuery]);

  const statusDotColor =
    conn.state === 'connected' ? theme.ok : conn.state === 'connecting' ? theme.warn : theme.text3;

  // ── Subpage View ──────────────────────────────────────────────────────────
  if (activeSubpage) {
    const meta = SUBPAGE_META[activeSubpage];
    return (
      <Animated.View
        style={[
          styles.root,
          {
            opacity: subAnim,
            transform: [
              {
                translateX: subAnim.interpolate({
                  inputRange: [0, 1],
                  outputRange: [20, 0],
                }),
              },
            ],
          },
        ]}
      >
        {/* Subpage Top Navigation Bar */}
        <View style={styles.subHeader}>
          <Pressable
            hitSlop={8}
            onPress={() => {
              Haptics.selectionAsync().catch(() => {});
              setActiveSubpage(null);
            }}
          >
            <GlassSurface theme={theme} radius={RADIUS.pill}>
              <View style={styles.backPill}>
                <Ionicons name="chevron-back" size={16} color={theme.text1} />
                <Text style={[styles.backTxt, { color: theme.text1 }]}>设置</Text>
              </View>
            </GlassSurface>
          </Pressable>
          <Text style={[styles.subTitle, { color: theme.text1 }]} numberOfLines={1}>
            {meta.title}
          </Text>
          <View style={styles.subHeaderRight}>
            {activeSubpage === 'theme' ? (
              <Text style={[styles.subHeaderMeta, { color: theme.text3 }]} numberOfLines={1}>
                {theme.name}
              </Text>
            ) : activeSubpage === 'typography' ? (
              <View style={[styles.curThemeBadge, { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder }]}>
                <Text style={{ color: theme.accent, fontSize: 11, fontWeight: '700' }} numberOfLines={1}>
                  {typography.fontScale}%
                </Text>
              </View>
            ) : activeSubpage === 'about' && updateInfo?.hasUpdate ? (
              <View style={[styles.curThemeBadge, { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder }]}>
                <Text style={{ color: theme.accent, fontSize: 11, fontWeight: '700' }}>
                  v{updateInfo.latestVersion}
                </Text>
              </View>
            ) : activeSubpage === 'about' && updateInfo ? (
              <View style={[styles.curThemeBadge, { backgroundColor: theme.okSoft, borderColor: theme.okBorder }]}>
                <Text style={{ color: theme.ok, fontSize: 11, fontWeight: '700' }}>已是最新</Text>
              </View>
            ) : null}
          </View>
        </View>

        <KeyboardAvoidingView
          style={{ flex: 1 }}
          behavior={Platform.OS === 'ios' ? 'padding' : undefined}
          keyboardVerticalOffset={Platform.OS === 'ios' ? insets.top : 0}
        >
          <ScrollView
            contentContainerStyle={[styles.body, { paddingBottom: 24 }]}
            keyboardShouldPersistTaps="handled"
            showsVerticalScrollIndicator={false}
          >
          {activeSubpage === 'connection' && (
            <>
              <GlassSurface theme={theme} blur={false} radius={RADIUS.lg}>
                <View style={styles.cardInner}>
                  {activeHost ? (
                    <View style={styles.row}>
                      <View style={{ flex: 1 }}>
                        <Text style={[styles.itemTitle, { color: theme.text1 }]}>{activeHostDisplayName}</Text>
                        <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6, marginTop: 4 }}>
                          <View style={[styles.statusDot, { backgroundColor: statusDotColor }]} />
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
                </View>
              </GlassSurface>

              {activeHost && (
                <>
                  <Text style={[styles.groupLabel, { color: theme.text3 }]}>自定义中继地址</Text>
                  <GlassSurface theme={theme} blur={false} radius={RADIUS.lg}>
                    <View style={styles.cardInner}>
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
                          onPress={handleApplyRelayUrl}
                        />
                      </View>
                    </View>
                  </GlassSurface>
                </>
              )}

              {syncSpace && syncDesktopMembers.length > 0 && (
                onSetSyncExecPolicy ? (
                  <>
                    <Text style={[styles.groupLabel, { color: theme.text3 }]}>
                      自动执行分配模式
                    </Text>
                    <GlassSurface theme={theme} blur={false} radius={RADIUS.lg}>
                      <View style={styles.cardInner}>
                        <View style={styles.prefHostChipWrap}>
                          {SYNC_EXEC_MODE_OPTIONS.map(opt => {
                            const selected = execMode === opt.mode;
                            const disabled =
                              savingExecPolicy ||
                              conn.state !== 'connected' ||
                              !onSetSyncExecPolicy;
                            return (
                              <Pressable
                                key={opt.mode}
                                disabled={disabled}
                                onPress={() => void handleUpdateSyncExecPolicy(opt.mode)}
                                style={[
                                  styles.prefHostChip,
                                  {
                                    backgroundColor: selected ? theme.accentSoft : theme.sub,
                                    borderColor: selected ? theme.accent : theme.border,
                                    opacity: disabled ? 0.6 : 1,
                                  },
                                ]}
                              >
                                <Ionicons
                                  name={opt.icon}
                                  size={12}
                                  color={selected ? theme.accent : theme.text3}
                                />
                                <Text
                                  style={{
                                    color: selected ? theme.accent : theme.text1,
                                    fontSize: 12.5,
                                    fontWeight: selected ? '700' : '500',
                                  }}
                                >
                                  {opt.label}
                                </Text>
                              </Pressable>
                            );
                          })}
                        </View>

                        {(execMode === 'ordered' || execMode === 'round_robin') && (
                          <View style={styles.execOrderList}>
                            {orderedSyncDesktopMembers.map((member, idx) => {
                              const effectiveActiveId =
                                activeExecHostId ||
                                (execMode === 'ordered'
                                  ? orderedSyncDesktopMembers.find(m => m.online)?.hostId || ''
                                  : '');
                              const isActive =
                                Boolean(effectiveActiveId) &&
                                effectiveActiveId === member.hostId;
                              const isTakeover =
                                execMode === 'ordered' && isActive && idx > 0;
                              const isFirstOffline =
                                execMode === 'ordered' && idx === 0 && !member.online;
                              const displayName =
                                resolvePeerHostName(
                                  member.hostId,
                                  syncSpace.peers,
                                  member.hostName,
                                  memberAliases || syncSpace.memberAliases,
                                ) ||
                                member.hostName ||
                                member.hostId;
                              const canMoveUp =
                                idx > 0 &&
                                !savingExecPolicy &&
                                conn.state === 'connected';
                              const canMoveDown =
                                idx < orderedSyncDesktopMembers.length - 1 &&
                                !savingExecPolicy &&
                                conn.state === 'connected';
                              return (
                                <View
                                  key={member.hostId}
                                  style={[
                                    styles.execOrderRow,
                                    {
                                      backgroundColor: isActive ? theme.accentSoft : theme.sub,
                                      borderColor: isActive
                                        ? isTakeover
                                          ? theme.warnBorder
                                          : theme.accentBorder
                                        : isFirstOffline
                                          ? theme.warnBorder
                                          : theme.border,
                                      opacity: member.online || isActive ? 1 : 0.72,
                                    },
                                  ]}
                                >
                                  <View
                                    style={[
                                      styles.execRankBadge,
                                      {
                                        backgroundColor:
                                          idx === 0 || isActive
                                            ? theme.accentSoft
                                            : theme.card,
                                        borderColor:
                                          idx === 0 || isActive
                                            ? theme.accentBorder
                                            : theme.border,
                                      },
                                    ]}
                                  >
                                    <Text
                                      style={{
                                        color:
                                          idx === 0 || isActive
                                            ? theme.accent
                                            : theme.text2,
                                        fontSize: 11,
                                        fontWeight: '700',
                                      }}
                                    >
                                      #{idx + 1}
                                    </Text>
                                  </View>
                                  <View
                                    style={[
                                      styles.statusDot,
                                      {
                                        backgroundColor: member.online
                                          ? theme.ok
                                          : theme.text3,
                                      },
                                    ]}
                                  />
                                  <Text
                                    style={{
                                      flex: 1,
                                      color: isActive ? theme.accent : theme.text1,
                                      fontSize: 13,
                                      fontWeight: isActive || idx === 0 ? '700' : '500',
                                    }}
                                    numberOfLines={1}
                                  >
                                    {displayName}
                                  </Text>
                                  {isActive && (
                                    <View
                                      style={[
                                        styles.prefHostTag,
                                        {
                                          backgroundColor: isTakeover
                                            ? theme.warnSoft
                                            : theme.okSoft,
                                          borderColor: isTakeover
                                            ? theme.warnBorder
                                            : theme.okBorder,
                                        },
                                      ]}
                                    >
                                      <Text
                                        style={{
                                          color: isTakeover ? theme.warn : theme.ok,
                                          fontSize: 10.5,
                                          fontWeight: '700',
                                        }}
                                      >
                                        {isTakeover ? '当前接管' : '当前执行'}
                                      </Text>
                                    </View>
                                  )}
                                  {!isActive && isFirstOffline && (
                                    <View
                                      style={[
                                        styles.prefHostTag,
                                        {
                                          backgroundColor: theme.warnSoft,
                                          borderColor: theme.warnBorder,
                                        },
                                      ]}
                                    >
                                      <Text
                                        style={{
                                          color: theme.warn,
                                          fontSize: 10.5,
                                          fontWeight: '700',
                                        }}
                                      >
                                        离线·自动接管
                                      </Text>
                                    </View>
                                  )}
                                  {orderedSyncDesktopMembers.length > 1 && (
                                    <View style={styles.execOrderBtnGroup}>
                                      <Pressable
                                        accessibilityLabel="上移"
                                        disabled={!canMoveUp}
                                        onPress={() =>
                                          handleMoveExecHost(member.hostId, 'up')
                                        }
                                        style={[
                                          styles.execOrderBtn,
                                          {
                                            backgroundColor: theme.card,
                                            borderColor: theme.border,
                                            opacity: canMoveUp ? 1 : 0.35,
                                          },
                                        ]}
                                      >
                                        <Text
                                          style={{
                                            color: theme.text1,
                                            fontSize: 12.5,
                                            fontWeight: '700',
                                          }}
                                        >
                                          ↑
                                        </Text>
                                      </Pressable>
                                      <Pressable
                                        accessibilityLabel="下移"
                                        disabled={!canMoveDown}
                                        onPress={() =>
                                          handleMoveExecHost(member.hostId, 'down')
                                        }
                                        style={[
                                          styles.execOrderBtn,
                                          {
                                            backgroundColor: theme.card,
                                            borderColor: theme.border,
                                            opacity: canMoveDown ? 1 : 0.35,
                                          },
                                        ]}
                                      >
                                        <Text
                                          style={{
                                            color: theme.text1,
                                            fontSize: 12.5,
                                            fontWeight: '700',
                                          }}
                                        >
                                          ↓
                                        </Text>
                                      </Pressable>
                                    </View>
                                  )}
                                </View>
                              );
                            })}
                          </View>
                        )}
                      </View>
                    </GlassSurface>
                  </>
                ) : onSetPreferredExecHost ? (
                  <>
                    <Text style={[styles.groupLabel, { color: theme.text3 }]}>
                      优先执行主机
                    </Text>
                    <GlassSurface theme={theme} blur={false} radius={RADIUS.lg}>
                      <View style={styles.cardInner}>
                        <View style={styles.prefHostChipWrap}>
                          <Pressable
                            disabled={
                              savingPrefHost || conn.state !== 'connected' || !onSetPreferredExecHost
                            }
                            onPress={() => void handleSelectPreferredExecHost('')}
                            style={[
                              styles.prefHostChip,
                              {
                                backgroundColor: !preferredExecHostId ? theme.accentSoft : theme.sub,
                                borderColor: !preferredExecHostId ? theme.accent : theme.border,
                                opacity:
                                  savingPrefHost || conn.state !== 'connected' || !onSetPreferredExecHost
                                    ? 0.6
                                    : 1,
                              },
                            ]}
                          >
                            <Ionicons
                              name="sparkles-outline"
                              size={12}
                              color={!preferredExecHostId ? theme.accent : theme.text3}
                            />
                            <Text
                              style={{
                                color: !preferredExecHostId ? theme.accent : theme.text1,
                                fontSize: 12.5,
                                fontWeight: !preferredExecHostId ? '700' : '500',
                              }}
                            >
                              自动分配
                            </Text>
                          </Pressable>

                          {syncDesktopMembers.map(member => {
                            const selected = preferredExecHostId === member.hostId;
                            const offlineFailover =
                              selected && (!member.online || preferredExecHostOnline === false);
                            const displayName =
                              resolvePeerHostName(
                                member.hostId,
                                syncSpace.peers,
                                member.hostName,
                                memberAliases || syncSpace.memberAliases,
                              ) ||
                              member.hostName ||
                              member.hostId;
                            return (
                              <Pressable
                                key={member.hostId}
                                disabled={
                                  savingPrefHost ||
                                  conn.state !== 'connected' ||
                                  !onSetPreferredExecHost
                                }
                                onPress={() => void handleSelectPreferredExecHost(member.hostId)}
                                style={[
                                  styles.prefHostChip,
                                  {
                                    backgroundColor: selected ? theme.accentSoft : theme.sub,
                                    borderColor: selected
                                      ? offlineFailover
                                        ? theme.warn
                                        : theme.accent
                                      : theme.border,
                                    opacity:
                                      savingPrefHost ||
                                      conn.state !== 'connected' ||
                                      !onSetPreferredExecHost
                                        ? 0.6
                                        : member.online || selected
                                          ? 1
                                          : 0.72,
                                  },
                                ]}
                              >
                                <View
                                  style={[
                                    styles.statusDot,
                                    { backgroundColor: member.online ? theme.ok : theme.text3 },
                                  ]}
                                />
                                <Text
                                  style={{
                                    color: selected ? theme.accent : theme.text1,
                                    fontSize: 12.5,
                                    fontWeight: selected ? '700' : '500',
                                    maxWidth: 136,
                                  }}
                                  numberOfLines={1}
                                >
                                  {displayName}
                                </Text>
                                {selected && (
                                  <View
                                    style={[
                                      styles.prefHostTag,
                                      {
                                        backgroundColor: theme.accentSoft,
                                        borderColor: theme.accentBorder,
                                      },
                                    ]}
                                  >
                                    <Text
                                      style={{
                                        color: theme.accent,
                                        fontSize: 10.5,
                                        fontWeight: '700',
                                      }}
                                    >
                                      ★ 优先
                                    </Text>
                                  </View>
                                )}
                                {offlineFailover && (
                                  <View
                                    style={[
                                      styles.prefHostTag,
                                      {
                                        backgroundColor: theme.warnSoft,
                                        borderColor: theme.warnBorder,
                                      },
                                    ]}
                                  >
                                    <Text
                                      style={{
                                        color: theme.warn,
                                        fontSize: 10.5,
                                        fontWeight: '700',
                                      }}
                                    >
                                      离线·自动接管
                                    </Text>
                                  </View>
                                )}
                              </Pressable>
                            );
                          })}
                        </View>
                      </View>
                    </GlassSurface>
                  </>
                ) : null
              )}

              <Text style={[styles.groupLabel, { color: theme.text3 }]}>
                离线盲信箱
              </Text>
              <GlassSurface theme={theme} blur={false} radius={RADIUS.lg}>
                <View style={styles.cardInner}>
                  <View style={styles.row}>
                    <View style={{ flex: 1 }}>
                      <Text style={[styles.itemTitle, { color: theme.text1 }]}>
                        离线盲信箱直连
                      </Text>
                      <Text style={{ color: theme.text3, fontSize: 12, marginTop: 3 }}>
                        桌面全部离线时读写加密信箱
                      </Text>
                    </View>
                    <View
                      style={[
                        styles.curThemeBadge,
                        mailboxCfg?.enabled
                          ? { backgroundColor: theme.okSoft, borderColor: theme.okBorder }
                          : { backgroundColor: theme.sub, borderColor: theme.border },
                      ]}
                    >
                      <Text
                        style={{
                          color: mailboxCfg?.enabled ? theme.ok : theme.text3,
                          fontSize: 11,
                          fontWeight: '700',
                        }}
                      >
                        {mailboxCfg?.enabled
                          ? offlineMailboxMode
                            ? '离线直连中'
                            : `已配置 · ${mailboxCfg.mailboxKind === 'webdav' ? 'WebDAV' : 'Relay'}`
                          : '未启用'}
                      </Text>
                    </View>
                  </View>

                  {mailboxCfg?.enabled && (
                    <View
                      style={[
                        styles.mailboxSummaryBox,
                        { backgroundColor: theme.sub, borderColor: theme.border },
                      ]}
                    >
                      <Text style={{ color: theme.text2, fontSize: 12 }} numberOfLines={1}>
                        空间：{mailboxCfg.spaceId} · Epoch {mailboxCfg.epoch}
                      </Text>
                      <Text style={{ color: theme.text3, fontSize: 11.5 }} numberOfLines={1}>
                        地址：{mailboxCfg.baseUrl}
                      </Text>
                    </View>
                  )}

                  <View style={[styles.dividerLine, { backgroundColor: theme.border }]} />

                  <Text style={[styles.fieldLbl, { color: theme.text3 }]}>
                    粘贴同步配对串
                  </Text>
                  <TextInput
                    style={[
                      styles.mailboxInput,
                      { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 },
                    ]}
                    value={pairUriDraft}
                    onChangeText={setPairUriDraft}
                    placeholder="粘贴 starhelm://sync-join?d=..."
                    placeholderTextColor={theme.text3}
                    autoCapitalize="none"
                    autoCorrect={false}
                    multiline
                  />
                  <GlassButton
                    theme={theme}
                    variant="primary"
                    size="sm"
                    icon="key-outline"
                    label={mbSaving ? '保存中…' : '解析并保存配对串'}
                    disabled={mbSaving || !pairUriDraft.trim()}
                    onPress={() => void handleSavePairUri()}
                  />

                  <Pressable
                    style={styles.manualToggleRow}
                    onPress={() => setShowManualMailbox(v => !v)}
                  >
                    <Text style={{ color: theme.accent, fontSize: 12.5, fontWeight: '600' }}>
                      {showManualMailbox ? '收起手动配置' : '手动配置参数'}
                    </Text>
                    <Ionicons
                      name={showManualMailbox ? 'chevron-up' : 'chevron-down'}
                      size={14}
                      color={theme.accent}
                    />
                  </Pressable>

                  {showManualMailbox && (
                    <View style={styles.manualMailboxBox}>
                      <View
                        style={[
                          styles.segTrack,
                          { backgroundColor: theme.sub, borderColor: theme.border },
                        ]}
                      >
                        {(['relay', 'webdav'] as const).map(k => {
                          const active = mbKind === k;
                          return (
                            <Pressable
                              key={k}
                              style={[
                                styles.segPill,
                                {
                                  backgroundColor: active ? theme.accentSoft : 'transparent',
                                  borderColor: active ? theme.accentBorder : 'transparent',
                                },
                              ]}
                              onPress={() => setMbKind(k)}
                            >
                              <Text
                                style={{
                                  color: active ? theme.accent : theme.text2,
                                  fontSize: 12.5,
                                  fontWeight: '700',
                                }}
                              >
                                {k === 'relay' ? '托管中继 (Relay)' : '自建 WebDAV'}
                              </Text>
                            </Pressable>
                          );
                        })}
                      </View>

                      <Text style={[styles.fieldLbl, { color: theme.text3 }]}>空间 ID</Text>
                      <TextInput
                        style={[
                          styles.input,
                          { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 },
                        ]}
                        value={mbSpaceId}
                        onChangeText={setMbSpaceId}
                        placeholder="sp..."
                        placeholderTextColor={theme.text3}
                        autoCapitalize="none"
                        autoCorrect={false}
                      />

                      <Text style={[styles.fieldLbl, { color: theme.text3 }]}>
                        {mbKind === 'webdav' ? 'WebDAV 目录地址' : 'Relay 服务地址'}
                      </Text>
                      <TextInput
                        style={[
                          styles.input,
                          { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 },
                        ]}
                        value={mbBaseUrl}
                        onChangeText={setMbBaseUrl}
                        placeholder={
                          mbKind === 'webdav'
                            ? 'https://dav.example.com/starhelm-sync'
                            : 'https://www.fengzx.net/starhelm-relay'
                        }
                        placeholderTextColor={theme.text3}
                        autoCapitalize="none"
                        autoCorrect={false}
                      />

                      <View style={styles.relayRow}>
                        <View style={{ width: 88, gap: 4 }}>
                          <Text style={[styles.fieldLbl, { color: theme.text3 }]}>Epoch</Text>
                          <TextInput
                            style={[
                              styles.input,
                              { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 },
                            ]}
                            value={mbEpoch}
                            onChangeText={setMbEpoch}
                            keyboardType="number-pad"
                            placeholder="1"
                            placeholderTextColor={theme.text3}
                          />
                        </View>
                        <View style={{ flex: 1, gap: 4 }}>
                          <Text style={[styles.fieldLbl, { color: theme.text3 }]}>空间加密密钥 (Base64Url)</Text>
                          <TextInput
                            style={[
                              styles.input,
                              { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 },
                            ]}
                            value={mbEpochKey}
                            onChangeText={setMbEpochKey}
                            placeholder="Epoch Key"
                            placeholderTextColor={theme.text3}
                            autoCapitalize="none"
                            autoCorrect={false}
                            secureTextEntry
                          />
                        </View>
                      </View>

                      {mbKind === 'webdav' && (
                        <View style={styles.relayRow}>
                          <TextInput
                            style={[
                              styles.input,
                              { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 },
                            ]}
                            value={mbWebdavUser}
                            onChangeText={setMbWebdavUser}
                            placeholder="WebDAV 用户名"
                            placeholderTextColor={theme.text3}
                            autoCapitalize="none"
                            autoCorrect={false}
                          />
                          <TextInput
                            style={[
                              styles.input,
                              { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 },
                            ]}
                            value={mbWebdavPass}
                            onChangeText={setMbWebdavPass}
                            placeholder="WebDAV 密码"
                            placeholderTextColor={theme.text3}
                            autoCapitalize="none"
                            autoCorrect={false}
                            secureTextEntry
                          />
                        </View>
                      )}

                      <GlassButton
                        theme={theme}
                        variant="glass"
                        size="sm"
                        icon="save-outline"
                        label={mbSaving ? '保存中…' : '保存手动配置'}
                        disabled={mbSaving}
                        onPress={() => void handleSaveManualMailbox()}
                      />
                    </View>
                  )}

                  {mbFeedback && (
                    <View
                      style={[
                        styles.updateHintBar,
                        {
                          backgroundColor:
                            mbFeedback.tone === 'ok' ? theme.okSoft : theme.errSoft,
                          borderColor:
                            mbFeedback.tone === 'ok' ? theme.okBorder : theme.errBorder,
                        },
                      ]}
                    >
                      <Ionicons
                        name={
                          mbFeedback.tone === 'ok'
                            ? 'checkmark-circle-outline'
                            : 'alert-circle-outline'
                        }
                        size={15}
                        color={mbFeedback.tone === 'ok' ? theme.ok : theme.err}
                      />
                      <Text
                        style={{
                          color: mbFeedback.tone === 'ok' ? theme.ok : theme.err,
                          fontSize: 12,
                          flex: 1,
                        }}
                      >
                        {mbFeedback.text}
                      </Text>
                    </View>
                  )}

                  {mailboxCfg?.enabled && (
                    <GlassButton
                      theme={theme}
                      variant="danger"
                      size="sm"
                      icon="trash-outline"
                      label="清除离线信箱配置"
                      disabled={mbSaving}
                      onPress={() => void handleClearMailbox()}
                    />
                  )}
                </View>
              </GlassSurface>

              {activeHost && (
                <GlassSurface theme={theme} blur={false} radius={RADIUS.lg}>
                  <Pressable style={styles.dangerRow} onPress={confirmUnbind}>
                    <Ionicons name="unlink-outline" size={16} color={theme.err} />
                    <Text style={{ color: theme.err, fontSize: 14, fontWeight: '600' }}>解绑当前电脑</Text>
                  </Pressable>
                </GlassSurface>
              )}
            </>
          )}

          {activeSubpage === 'notifications' && (
            <>
              <Text style={[styles.groupLabel, { color: theme.text3 }]}>提醒范围</Text>
              <GlassSurface theme={theme} blur={false} radius={RADIUS.lg}>
                <View style={styles.cardInnerCompact}>
                  <View style={[styles.swRowItem, { borderBottomColor: theme.border }]}>
                    <Text style={[styles.swLbl, { color: theme.text1 }]}>检查点待审批提醒</Text>
                    <GlassSwitch
                      theme={theme}
                      value={notifPrefs.notifyCheckpoint}
                      onValueChange={v => onUpdateNotifPrefs({ ...notifPrefs, notifyCheckpoint: v })}
                    />
                  </View>

                  <View style={[styles.swRowItem, { borderBottomColor: theme.border }]}>
                    <Text style={[styles.swLbl, { color: theme.text1 }]}>任务完成 / 失败提醒</Text>
                    <GlassSwitch
                      theme={theme}
                      value={notifPrefs.notifyDone}
                      onValueChange={v => onUpdateNotifPrefs({ ...notifPrefs, notifyDone: v })}
                    />
                  </View>

                  <View style={styles.swRowItemLast}>
                    <Text style={[styles.swLbl, { color: theme.text1 }]}>代码评审待确认提醒</Text>
                    <GlassSwitch
                      theme={theme}
                      value={notifPrefs.notifyCodeReview}
                      onValueChange={v => onUpdateNotifPrefs({ ...notifPrefs, notifyCodeReview: v })}
                    />
                  </View>
                </View>
              </GlassSurface>

              <Text style={[styles.groupLabel, { color: theme.text3 }]}>提示方式与免打扰</Text>
              <GlassSurface theme={theme} blur={false} radius={RADIUS.lg}>
                <View style={styles.cardInner}>
                  <View style={styles.swRow}>
                    <Text style={[styles.swLbl, { color: theme.text1 }]}>通知提示音</Text>
                    <GlassSwitch
                      theme={theme}
                      value={notifPrefs.soundEnabled !== false}
                      onValueChange={v => onUpdateNotifPrefs({ ...notifPrefs, soundEnabled: v })}
                    />
                  </View>

                  <View style={styles.swRow}>
                    <Text style={[styles.swLbl, { color: theme.text1 }]}>震动与触觉提醒</Text>
                    <GlassSwitch
                      theme={theme}
                      value={notifPrefs.vibrateEnabled !== false}
                      onValueChange={v => onUpdateNotifPrefs({ ...notifPrefs, vibrateEnabled: v })}
                    />
                  </View>

                  <View style={[styles.dividerLine, { backgroundColor: theme.border }]} />

                  <Text style={[styles.fieldLbl, { color: theme.text3 }]}>夜间免打扰</Text>
                  <View style={styles.dndRow}>
                    <TextInput
                      style={[styles.dndInput, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
                      value={dndStartDraft}
                      onChangeText={v => handleChangeDndDraft('dndStart', v)}
                      onEndEditing={() => commitDndDraft('dndStart')}
                      onBlur={() => commitDndDraft('dndStart')}
                      placeholder="23:00"
                      placeholderTextColor={theme.text3}
                    />
                    <Text style={{ color: theme.text3 }}>至</Text>
                    <TextInput
                      style={[styles.dndInput, { backgroundColor: theme.sub, borderColor: theme.border, color: theme.text1 }]}
                      value={dndEndDraft}
                      onChangeText={v => handleChangeDndDraft('dndEnd', v)}
                      onEndEditing={() => commitDndDraft('dndEnd')}
                      onBlur={() => commitDndDraft('dndEnd')}
                      placeholder="08:00"
                      placeholderTextColor={theme.text3}
                    />
                  </View>
                  {dndHint ? (
                    <Text style={{ color: theme.err, fontSize: 11.5, marginTop: 4 }}>
                      {dndHint}
                    </Text>
                  ) : null}

                  <View style={[styles.dividerLine, { backgroundColor: theme.border }]} />

                  <GlassButton
                    theme={theme}
                    variant="glass"
                    size="md"
                    icon="notifications-outline"
                    label="发送本机测试提醒"
                    disabled={testingLocalNotif}
                    onPress={async () => {
                      const lockRef = typeof testingLocalNotifRef !== 'undefined' ? testingLocalNotifRef : null;
                      if (lockRef?.current) return;
                      if (lockRef) lockRef.current = true;
                      if (typeof setTestingLocalNotif === 'function') setTestingLocalNotif(true);
                      try {
                        const ok = await triggerLocalAlertNotification({
                          title: '星舵测试提醒',
                          body: '通知横幅、提示音与震动已正常工作',
                          prefs: notifPrefs,
                          ignoreDnd: true,
                        });
                        if (!ok && (typeof mountedRef === 'undefined' || mountedRef.current)) {
                          Alert.alert('未获得通知权限', '请在系统设置中允许星舵发送通知与提示音。');
                        }
                      } catch (e) {
                        if (typeof mountedRef === 'undefined' || mountedRef.current) {
                          Alert.alert('测试提醒失败', e instanceof Error ? e.message : String(e));
                        }
                      } finally {
                        if (lockRef) lockRef.current = false;
                        if (
                          typeof setTestingLocalNotif === 'function' &&
                          (typeof mountedRef === 'undefined' || mountedRef.current)
                        ) {
                          setTestingLocalNotif(false);
                        }
                      }
                    }}
                  />
                  {onTestHostNotification && (
                    <GlassButton
                      theme={theme}
                      variant="primary"
                      size="md"
                      icon="paper-plane-outline"
                      label={testingHostNotif ? '发送测试通知中...' : '测试电脑→手机通知'}
                      disabled={conn.state !== 'connected' || testingHostNotif}
                      onPress={() => void handleTestHostNotification()}
                    />
                  )}
                </View>
              </GlassSurface>
            </>
          )}

          {activeSubpage === 'features' && (
            <GlassSurface theme={theme} blur={false} radius={RADIUS.lg}>
              <View style={styles.cardInner}>
                <View style={styles.swRow}>
                  <View style={{ flex: 1, paddingRight: 12 }}>
                    <Text style={[styles.swLbl, { color: theme.text1 }]}>AI 智能拆单</Text>
                  </View>
                  <GlassSwitch
                    theme={theme}
                    value={featurePrefs.aiSplitEnabled}
                    onValueChange={v => onChangeFeaturePrefs({ ...featurePrefs, aiSplitEnabled: v })}
                  />
                </View>

                {featurePrefs.aiSplitEnabled && onChangeSplitMaxConcurrency && (
                  <View
                    style={[
                      styles.swRow,
                      { borderTopWidth: StyleSheet.hairlineWidth, borderTopColor: theme.border, paddingTop: 12 },
                    ]}
                  >
                    <View style={{ flex: 1, paddingRight: 12 }}>
                      <Text style={[styles.swLbl, { color: theme.text1 }]}>AI 拆单最大并发数</Text>
                      {conn.state !== 'connected' && (
                        <Text style={{ color: theme.text3, fontSize: 12, marginTop: 2 }}>
                          离线不可调整
                        </Text>
                      )}
                    </View>
                    <View style={{ flexDirection: 'row', alignItems: 'center', gap: 8 }}>
                      <Pressable
                        hitSlop={8}
                        disabled={conn.state !== 'connected' || savingSplitPref || splitMaxConcurrency <= 1}
                        onPress={() => void handleChangeSplitMaxConcurrency(splitMaxConcurrency - 1)}
                        style={{
                          width: 32,
                          height: 32,
                          borderRadius: 10,
                          alignItems: 'center',
                          justifyContent: 'center',
                          backgroundColor: theme.sub,
                          borderWidth: StyleSheet.hairlineWidth,
                          borderColor: theme.border,
                          opacity: conn.state !== 'connected' || savingSplitPref || splitMaxConcurrency <= 1 ? 0.4 : 1,
                        }}
                      >
                        <Ionicons name="remove" size={16} color={theme.text1} />
                      </Pressable>
                      <Text
                        style={{
                          minWidth: 24,
                          textAlign: 'center',
                          fontSize: 15,
                          fontWeight: '700',
                          color: theme.text1,
                        }}
                      >
                        {splitMaxConcurrency}
                      </Text>
                      <Pressable
                        hitSlop={8}
                        disabled={conn.state !== 'connected' || savingSplitPref || splitMaxConcurrency >= 12}
                        onPress={() => void handleChangeSplitMaxConcurrency(splitMaxConcurrency + 1)}
                        style={{
                          width: 32,
                          height: 32,
                          borderRadius: 10,
                          alignItems: 'center',
                          justifyContent: 'center',
                          backgroundColor: theme.sub,
                          borderWidth: StyleSheet.hairlineWidth,
                          borderColor: theme.border,
                          opacity: conn.state !== 'connected' || savingSplitPref || splitMaxConcurrency >= 12 ? 0.4 : 1,
                        }}
                      >
                        <Ionicons name="add" size={16} color={theme.text1} />
                      </Pressable>
                    </View>
                  </View>
                )}

                {featurePrefs.aiSplitEnabled && onChangeSplitAmbiguityPolicy && (
                  <View
                    style={[
                      styles.swRow,
                      {
                        borderTopWidth: StyleSheet.hairlineWidth,
                        borderTopColor: theme.border,
                        paddingTop: 12,
                        flexDirection: 'column',
                        alignItems: 'stretch',
                        gap: 8,
                      },
                    ]}
                  >
                    <View>
                      <Text style={[styles.swLbl, { color: theme.text1 }]}>AI 拆单需求歧义策略</Text>
                      {conn.state !== 'connected' && (
                        <Text style={{ color: theme.text3, fontSize: 12, marginTop: 2 }}>
                          离线不可调整
                        </Text>
                      )}
                    </View>
                    <View style={{ flexDirection: 'row', gap: 8 }}>
                      {(
                        [
                          ['draft_with_warning', '先出草稿+提醒'],
                          ['clarify_first', '先澄清再拆'],
                        ] as const
                      ).map(([val, lbl]) => {
                        const active = splitAmbiguityPolicy === val;
                        return (
                          <Pressable
                            key={val}
                            disabled={conn.state !== 'connected' || savingSplitPref}
                            onPress={() => void handleChangeSplitAmbiguityPolicy(val)}
                            style={{
                              flex: 1,
                              minHeight: 34,
                              borderRadius: 10,
                              alignItems: 'center',
                              justifyContent: 'center',
                              paddingHorizontal: 10,
                              backgroundColor: active ? theme.accentSoft : theme.sub,
                              borderWidth: StyleSheet.hairlineWidth,
                              borderColor: active ? theme.accentBorder : theme.border,
                              opacity: conn.state !== 'connected' || savingSplitPref ? 0.45 : 1,
                            }}
                          >
                            <Text
                              style={{
                                fontSize: 12.5,
                                fontWeight: active ? '700' : '500',
                                color: active ? theme.accent : theme.text2,
                              }}
                            >
                              {lbl}
                            </Text>
                          </Pressable>
                        );
                      })}
                    </View>
                  </View>
                )}

                <View style={[styles.swRow, { borderTopWidth: StyleSheet.hairlineWidth, borderTopColor: theme.border, paddingTop: 12 }]}>
                  <View style={{ flex: 1, paddingRight: 12 }}>
                    <View style={{ flexDirection: 'row', alignItems: 'center', gap: 6 }}>
                      <Text style={[styles.swLbl, { color: theme.text1 }]}>代码评审</Text>
                      {featurePrefs.codeReviewEnabled && !hostCodeReviewAvailable && (
                        <View style={{ paddingHorizontal: 6, paddingVertical: 1.5, borderRadius: 999, backgroundColor: theme.warnSoft }}>
                          <Text style={{ color: theme.warn, fontSize: 10.5, fontWeight: '600' }}>桌面端未启用</Text>
                        </View>
                      )}
                    </View>
                  </View>
                  <GlassSwitch
                    theme={theme}
                    value={featurePrefs.codeReviewEnabled}
                    onValueChange={v => onChangeFeaturePrefs({ ...featurePrefs, codeReviewEnabled: v })}
                  />
                </View>
              </View>
            </GlassSurface>
          )}

          {activeSubpage === 'theme' && (
            <GlassSurface theme={theme} blur={false} radius={RADIUS.lg}>
              <View style={styles.cardInner}>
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
                  <Ionicons
                    name={themePref === 'system' ? 'checkmark-circle' : 'ellipse-outline'}
                    size={17}
                    color={themePref === 'system' ? theme.accent : theme.text3}
                  />
                </Pressable>

                <View style={styles.themeGroup}>
                  <View style={styles.themeGroupHead}>
                    <Ionicons name="moon-outline" size={12.5} color={theme.text3} />
                    <Text style={[styles.themeGroupLbl, { color: theme.text3 }]}>
                      深色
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

                <View style={styles.themeGroup}>
                  <View style={styles.themeGroupHead}>
                    <Ionicons name="sunny-outline" size={13} color={theme.text3} />
                    <Text style={[styles.themeGroupLbl, { color: theme.text3 }]}>
                      浅色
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
          )}

          {activeSubpage === 'typography' && (
            <GlassSurface theme={theme} blur={false} radius={RADIUS.lg}>
              <View style={styles.cardInner}>
                <Text style={[styles.fieldLbl, { color: theme.text3, marginTop: 0 }]}>全局字体</Text>
                <View style={styles.fontGrid}>
                  {FONT_PRESET_LIST.map(fp => {
                    const active = typography.fontPreset === fp.id;
                    const specimenFamily = resolvePlatformFontFamily(fp.id, Platform.OS);
                    return (
                      <Pressable
                        key={fp.id}
                        onPress={() => {
                          Haptics.selectionAsync().catch(() => {});
                          onChangeTypography({ ...typography, fontPreset: fp.id });
                        }}
                        style={({ pressed }) => [
                          styles.fontCard,
                          {
                            backgroundColor: active ? theme.accentSoft : theme.sub,
                            borderColor: active ? theme.accent : theme.border,
                            borderWidth: active ? 1.2 : StyleSheet.hairlineWidth,
                            opacity: pressed ? 0.88 : 1,
                          },
                        ]}
                      >
                        <View style={styles.fontCardTop}>
                          <Text
                            {...({ __skipTypography: true } as object)}
                            style={{
                              color: active ? theme.accent : theme.text1,
                              fontSize: 13.5,
                              fontWeight: '700',
                              fontFamily: specimenFamily,
                            }}
                            numberOfLines={1}
                          >
                            {fp.label}
                          </Text>
                          {active && <Ionicons name="checkmark-circle" size={14} color={theme.accent} />}
                        </View>
                        <Text
                          {...({ __skipTypography: true } as object)}
                          style={{
                            color: theme.text2,
                            fontSize: 12,
                            fontFamily: specimenFamily,
                            marginTop: 2,
                          }}
                          numberOfLines={1}
                        >
                          {fp.sample}
                        </Text>
                        <Text style={{ color: theme.text3, fontSize: 10.5 }} numberOfLines={1}>
                          {fp.tagline}
                        </Text>
                      </Pressable>
                    );
                  })}
                </View>

                <Text style={[styles.fieldLbl, { color: theme.text3 }]}>字号缩放</Text>
                <View style={[styles.segTrack, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                  {FONT_SCALE_LIST.map(sc => {
                    const active = typography.fontScale === sc.value;
                    return (
                      <Pressable
                        key={sc.value}
                        onPress={() => {
                          Haptics.selectionAsync().catch(() => {});
                          onChangeTypography({ ...typography, fontScale: sc.value });
                        }}
                        style={[
                          styles.segPill,
                          {
                            backgroundColor: active ? theme.accentSoft : 'transparent',
                            borderColor: active ? theme.accentBorder : 'transparent',
                          },
                        ]}
                      >
                        <Text
                          {...({ __skipTypography: true } as object)}
                          style={{
                            color: active ? theme.accent : theme.text2,
                            fontSize: 12,
                            fontWeight: active ? '700' : '500',
                          }}
                          numberOfLines={1}
                          adjustsFontSizeToFit
                          minimumFontScale={0.85}
                        >
                          {sc.label}
                        </Text>
                      </Pressable>
                    );
                  })}
                </View>

                <View style={[styles.typoPreviewBox, { backgroundColor: theme.sub, borderColor: theme.border }]}>
                  <Text style={{ color: theme.text1, fontSize: 14, fontWeight: '700', lineHeight: 20 }}>
                    排查生产环境接口超时并验证修复
                  </Text>
                  <Text style={{ color: theme.text2, fontSize: 12.5, lineHeight: 19, marginTop: 3 }}>
                    中文、English 与{' '}
                    <Text
                      style={{
                        fontFamily: monoSampleFont,
                        backgroundColor: theme.codeBg,
                        color: theme.codeText,
                        fontSize: 12,
                      }}
                    >
                      recommendFeed()
                    </Text>{' '}
                    实时联动缩放。
                  </Text>
                </View>
              </View>
            </GlassSurface>
          )}

          {activeSubpage === 'about' && (
            <GlassSurface theme={theme} blur={false} radius={RADIUS.lg}>
              <View style={styles.cardInner}>
                <View style={styles.aboutHero}>
                  <StarHelmLogo theme={theme} size={46} />
                  <View style={{ flex: 1 }}>
                    <Text style={{ color: theme.text1, fontSize: 15, fontWeight: '700' }}>星舵 StarHelm Mobile</Text>
                    <Text style={{ color: theme.text3, fontSize: 12.5, marginTop: 2 }}>
                      {`v${installed.version} (build ${installed.buildCode}) · 端到端加密`}
                    </Text>
                  </View>
                </View>

                <View style={styles.swRow}>
                  <Text style={[styles.swLbl, { color: theme.text1 }]}>启动时自动检测更新</Text>
                  <GlassSwitch
                    theme={theme}
                    value={updatePrefs.autoCheck}
                    onValueChange={v => onChangeUpdatePrefs({ ...updatePrefs, autoCheck: v })}
                  />
                </View>

                {updateInfo?.hasUpdate && (
                  <View style={[styles.updateHintBar, { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder }]}>
                    <Ionicons name="sparkles-outline" size={15} color={theme.accent} />
                    <Text style={{ color: theme.text1, fontSize: 12.5, flex: 1, fontWeight: '600' }}>
                      {Platform.OS === 'android'
                        ? `检测到 v${updateInfo.latestVersion}${updateInfo.assetSize ? `（${formatBytes(updateInfo.assetSize)}）` : ''}，可一键下载覆盖安装`
                        : `检测到 v${updateInfo.latestVersion}${updateInfo.assetSize ? `（${formatBytes(updateInfo.assetSize)}）` : ''}，可前往发布页获取最新安装包`}
                    </Text>
                  </View>
                )}

                {!!updateError && (
                  <Text style={{ color: theme.err, fontSize: 12, lineHeight: 17 }}>{updateError}</Text>
                )}

                <View style={styles.btnRow}>
                  {updateInfo?.hasUpdate ? (
                    <GlassButton
                      theme={theme}
                      variant="primary"
                      size="md"
                      icon={Platform.OS === 'android' ? 'download-outline' : 'open-outline'}
                      label={
                        Platform.OS === 'android'
                          ? `一键更新 v${updateInfo.latestVersion}`
                          : `获取 v${updateInfo.latestVersion}`
                      }
                      onPress={onOpenUpdateModal}
                      style={{ flex: 1 }}
                    />
                  ) : (
                    <GlassButton
                      theme={theme}
                      variant="primary"
                      size="md"
                      icon="refresh-outline"
                      label={checkingUpdate ? '正在检查…' : '检查更新'}
                      disabled={checkingUpdate}
                      onPress={onCheckUpdate}
                      style={{ flex: 1 }}
                    />
                  )}
                  <GlassButton
                    theme={theme}
                    variant="glass"
                    size="md"
                    icon="open-outline"
                    label={updateInfo?.hasUpdate ? '重查' : '发布页'}
                    disabled={checkingUpdate}
                    onPress={() => {
                      if (updateInfo?.hasUpdate) {
                        onCheckUpdate();
                      } else {
                        void Linking.openURL(resolveSafeReleaseUrl(updateInfo?.releaseUrl)).catch(() => {});
                      }
                    }}
                  />
                </View>

                <View style={[styles.kvRow, { borderTopColor: theme.border }]}>
                  <Text style={{ color: theme.text3, fontSize: 12.5 }}>设备公钥指纹</Text>
                  <Text style={{ color: theme.text2, fontSize: 12, fontFamily: monoSampleFont }} selectable>
                    {devicePubFingerprint.slice(0, 16)}…{devicePubFingerprint.slice(-8)}
                  </Text>
                </View>
              </View>
            </GlassSurface>
          )}
          </ScrollView>
        </KeyboardAvoidingView>
      </Animated.View>
    );
  }

  // ── Home View (Compact 1-screen grouped menu + instant search) ────────────
  return (
    <View style={styles.root}>
      <View style={styles.header}>
        <Text style={[styles.title, { color: theme.text1 }]}>设置</Text>
      </View>

      {/* Instant Settings Search */}
      <View style={styles.searchWrap}>
        <GlassSurface theme={theme} radius={RADIUS.md}>
          <View style={styles.searchRow}>
            <Ionicons name="search-outline" size={15} color={theme.text3} />
            <TextInput
              style={[styles.searchInput, { color: theme.text1 }]}
              value={searchQuery}
              onChangeText={setSearchQuery}
              placeholder="搜索设置…"
              placeholderTextColor={theme.text3}
              returnKeyType="search"
            />
            {searchQuery ? (
              <Pressable onPress={() => setSearchQuery('')} hitSlop={8}>
                <Ionicons name="close-circle" size={15} color={theme.text3} />
              </Pressable>
            ) : null}
          </View>
        </GlassSurface>
      </View>

      <ScrollView
        contentContainerStyle={[styles.body, { paddingBottom: 96 }]}
        keyboardShouldPersistTaps="handled"
        showsVerticalScrollIndicator={false}
      >
        {searchQuery.trim().length > 0 ? (
          searchResults.length > 0 ? (
            <GlassSurface theme={theme} blur={false} radius={RADIUS.lg}>
              <View style={styles.menuGroupInner}>
                {searchResults.map((item, idx) => (
                  <Pressable
                    key={item.id}
                    onPress={() => {
                      Haptics.selectionAsync().catch(() => {});
                      openSubpage(item.subpage);
                    }}
                    style={({ pressed }) => [
                      styles.searchHitRow,
                      idx < searchResults.length - 1 && {
                        borderBottomWidth: StyleSheet.hairlineWidth,
                        borderBottomColor: theme.border,
                      },
                      pressed && { backgroundColor: theme.sub },
                    ]}
                  >
                    <View style={[styles.menuIconBox, { backgroundColor: theme.accentSoft }]}>
                      <Ionicons name={item.icon} size={15} color={theme.accent} />
                    </View>
                    <View style={{ flex: 1, minWidth: 0 }}>
                      <Text style={[styles.menuTitle, { color: theme.text1 }]} numberOfLines={1}>
                        {item.title}
                      </Text>
                      <Text style={{ color: theme.text3, fontSize: 11.5, marginTop: 1 }} numberOfLines={1}>
                        {item.groupLabel}
                      </Text>
                    </View>
                    <Ionicons name="chevron-forward" size={15} color={theme.text3} />
                  </Pressable>
                ))}
              </View>
            </GlassSurface>
          ) : (
            <GlassSurface theme={theme} radius={RADIUS.lg}>
              <View style={styles.emptySearch}>
                <Ionicons name="search-outline" size={22} color={theme.text3} />
                <Text style={{ color: theme.text3, fontSize: 13.5 }}>未找到匹配的设置项</Text>
              </View>
            </GlassSurface>
          )
        ) : (
          <>
            {/* Compact Live Host Status Card */}
            <GlassSurface theme={theme} strong radius={RADIUS.lg}>
              <View style={styles.hostHeroRow}>
                <Pressable
                  style={styles.hostHeroMain}
                  onPress={() => {
                    Haptics.selectionAsync().catch(() => {});
                    openSubpage('connection');
                  }}
                >
                  <View style={[styles.hostHeroIcon, { backgroundColor: theme.accentSoft }]}>
                    <Ionicons name="desktop-outline" size={18} color={theme.accent} />
                  </View>
                  <View style={{ flex: 1, minWidth: 0 }}>
                    <Text style={[styles.hostHeroName, { color: theme.text1 }]} numberOfLines={1}>
                      {activeHostDisplayName || '尚未配对电脑'}
                    </Text>
                    <View style={styles.hostHeroSubRow}>
                      <View style={[styles.statusDot, { backgroundColor: statusDotColor }]} />
                      <Text style={{ color: theme.text3, fontSize: 12 }} numberOfLines={1}>
                        {activeHost
                          ? conn.state === 'connected'
                            ? `${ROUTE_SHORT[conn.routeKind || 'relay']}${conn.latencyMs ? ` · ${conn.latencyMs}ms` : ''}`
                            : conn.state === 'connecting'
                              ? '正在连接…'
                              : '当前离线'
                          : '点击扫码连接桌面端'}
                      </Text>
                    </View>
                  </View>
                </Pressable>
                {activeHost ? (
                  <GlassButton
                    theme={theme}
                    variant="glass"
                    size="sm"
                    label="重连"
                    onPress={onReconnect}
                  />
                ) : (
                  <GlassButton
                    theme={theme}
                    variant="primary"
                    size="sm"
                    icon="qr-code-outline"
                    label="配对"
                    onPress={onOpenPairScanner}
                  />
                )}
              </View>
            </GlassSurface>

            {/* Group 1: 连接与提醒 */}
            <View style={styles.groupBlock}>
              <Text style={[styles.groupLabel, { color: theme.text3 }]}>连接与提醒</Text>
              <GlassSurface theme={theme} blur={false} radius={RADIUS.lg}>
                <View style={styles.menuGroupInner}>
                  <MenuRow
                    theme={theme}
                    icon="laptop-outline"
                    iconBg={theme.accentSoft}
                    iconColor={theme.accent}
                    title="连接与电脑管理"
                    value={hosts.length > 0 ? `已配对 ${hosts.length} 台` : '未配对'}
                    showDivider
                    onPress={() => openSubpage('connection')}
                  />
                  <MenuRow
                    theme={theme}
                    icon="notifications-outline"
                    iconBg={theme.warnSoft}
                    iconColor={theme.warn}
                    title="推送通知与免打扰"
                    value={notifSummary}
                    showDivider
                    onPress={() => openSubpage('notifications')}
                  />
                  <MenuRow
                    theme={theme}
                    icon="apps-outline"
                    iconBg={theme.accentSoft}
                    iconColor={theme.accent}
                    title="功能入口"
                    value={
                      [
                        featurePrefs.aiSplitEnabled ? '拆单' : '',
                        featurePrefs.codeReviewEnabled ? '评审' : '',
                      ]
                        .filter(Boolean)
                        .join(' · ') || '默认精简'
                    }
                    onPress={() => openSubpage('features')}
                  />
                </View>
              </GlassSurface>
            </View>

            {/* Group 2: 外观与阅读 */}
            <View style={styles.groupBlock}>
              <Text style={[styles.groupLabel, { color: theme.text3 }]}>外观与阅读</Text>
              <GlassSurface theme={theme} blur={false} radius={RADIUS.lg}>
                <View style={styles.menuGroupInner}>
                  <MenuRow
                    theme={theme}
                    icon="color-palette-outline"
                    iconBg={theme.accentSoft}
                    iconColor={theme.accent}
                    title="主题与外观"
                    value={themeSummary}
                    swatchColor={theme.accent}
                    showDivider
                    onPress={() => openSubpage('theme')}
                  />
                  <MenuRow
                    theme={theme}
                    icon="text-outline"
                    iconBg={theme.okSoft}
                    iconColor={theme.ok}
                    title="字体与排版"
                    value={`${fontLabel} · ${typography.fontScale}%`}
                    onPress={() => openSubpage('typography')}
                  />
                </View>
              </GlassSurface>
            </View>

            {/* Group 3: 系统与更新 */}
            <View style={styles.groupBlock}>
              <Text style={[styles.groupLabel, { color: theme.text3 }]}>系统与更新</Text>
              <GlassSurface theme={theme} blur={false} radius={RADIUS.lg}>
                <View style={styles.menuGroupInner}>
                  <MenuRow
                    theme={theme}
                    icon="shield-checkmark-outline"
                    iconBg={updateInfo?.hasUpdate ? theme.accentSoft : theme.okSoft}
                    iconColor={updateInfo?.hasUpdate ? theme.accent : theme.ok}
                    title="软件更新与关于"
                    value={`v${installed.version}`}
                    badgeText={updateInfo?.hasUpdate ? `新版本 v${updateInfo.latestVersion}` : undefined}
                    onPress={() => openSubpage('about')}
                  />
                </View>
              </GlassSurface>
            </View>
          </>
        )}
      </ScrollView>
    </View>
  );
});

const styles = StyleSheet.create({
  root: { flex: 1 },
  header: {
    flexDirection: 'row',
    alignItems: 'center',
    paddingHorizontal: 16,
    paddingTop: 12,
    paddingBottom: 10,
    minHeight: 56,
  },
  title: { fontSize: 22, fontWeight: '700', letterSpacing: -0.4 },
  searchWrap: {
    paddingHorizontal: 16,
    marginBottom: 12,
  },
  searchRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingHorizontal: 13,
    height: 40,
  },
  searchInput: { flex: 1, fontSize: 13.5, paddingVertical: 0 },
  subHeader: {
    flexDirection: 'row',
    alignItems: 'center',
    paddingHorizontal: 16,
    paddingTop: 10,
    paddingBottom: 12,
    gap: 10,
  },
  backPill: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 2,
    paddingLeft: 8,
    paddingRight: 11,
    paddingVertical: 7,
  },
  backTxt: { fontSize: 13, fontWeight: '600' },
  subTitle: {
    flex: 1,
    fontSize: 16.5,
    fontWeight: '700',
    letterSpacing: -0.2,
  },
  subHeaderRight: {
    flexShrink: 0,
  },
  subHeaderMeta: {
    fontSize: 12.5,
    fontWeight: '500',
  },
  body: { paddingHorizontal: 16, paddingTop: 2, paddingBottom: 132, gap: 14 },
  hostHeroRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 10,
    paddingHorizontal: 14,
    paddingVertical: 13,
  },
  hostHeroMain: {
    flex: 1,
    flexDirection: 'row',
    alignItems: 'center',
    gap: 11,
    minWidth: 0,
  },
  hostHeroIcon: {
    width: 38,
    height: 38,
    borderRadius: 12,
    alignItems: 'center',
    justifyContent: 'center',
  },
  hostHeroName: {
    fontSize: 15,
    fontWeight: '700',
    letterSpacing: -0.2,
  },
  hostHeroSubRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    marginTop: 3,
  },
  groupBlock: { gap: 7 },
  groupLabel: {
    fontSize: 12,
    fontWeight: '600',
    paddingHorizontal: 6,
    letterSpacing: 0.2,
  },
  menuGroupInner: {
    overflow: 'hidden',
    borderRadius: RADIUS.lg,
  },
  menuRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 11,
    paddingHorizontal: 14,
    paddingVertical: 13,
  },
  searchHitRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 11,
    paddingHorizontal: 14,
    paddingVertical: 12,
  },
  menuIconBox: {
    width: 30,
    height: 30,
    borderRadius: 9,
    alignItems: 'center',
    justifyContent: 'center',
  },
  menuTitle: {
    flex: 1,
    fontSize: 14.5,
    fontWeight: '600',
  },
  menuRight: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    maxWidth: '46%',
  },
  menuSwatchDot: {
    width: 9,
    height: 9,
    borderRadius: 5,
  },
  menuValue: {
    fontSize: 12.5,
    flexShrink: 1,
  },
  menuBadge: {
    paddingHorizontal: 8,
    paddingVertical: 3,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  emptySearch: {
    paddingVertical: 32,
    alignItems: 'center',
    gap: 8,
  },
  cardInner: { padding: 16, gap: 12 },
  cardInnerCompact: { paddingHorizontal: 16, paddingVertical: 4 },
  dividerLine: {
    height: StyleSheet.hairlineWidth,
    marginVertical: 2,
  },
  dangerRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 7,
    paddingVertical: 14,
  },
  curThemeBadge: {
    paddingHorizontal: 10,
    paddingVertical: 5,
    borderRadius: RADIUS.pill,
  },
  sysRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingHorizontal: 12,
    paddingVertical: 10,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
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
  themeTaglineRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 4,
  },
  themeTagline: { fontSize: 10.5, flex: 1 },
  mutedPill: {
    paddingHorizontal: 5,
    paddingVertical: 1,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
    flexShrink: 0,
  },
  mutedPillTxt: { fontSize: 9, fontWeight: '600' },
  row: { flexDirection: 'row', alignItems: 'center', gap: 10 },
  statusDot: { width: 7, height: 7, borderRadius: 4 },
  itemTitle: { fontSize: 15.5, fontWeight: '700' },
  fieldLbl: { fontSize: 12, marginTop: 2 },
  relayRow: { flexDirection: 'row', gap: 8, alignItems: 'center' },
  input: {
    flex: 1,
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.md,
    paddingHorizontal: 12,
    height: 38,
    fontSize: 13,
  },
  btnRow: { flexDirection: 'row', gap: 10, marginTop: 4 },
  swRow: { flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between' },
  swRowItem: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    paddingVertical: 11,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  swRowItemLast: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    paddingVertical: 11,
  },
  swLbl: { fontSize: 14, fontWeight: '500' },
  dndRow: { flexDirection: 'row', alignItems: 'center', gap: 10 },
  dndInput: {
    flex: 1,
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.md,
    paddingHorizontal: 10,
    height: 38,
    fontSize: 13.5,
    textAlign: 'center',
  },
  segTrack: {
    flexDirection: 'row',
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
    padding: 4,
    gap: 4,
  },
  segPill: {
    flex: 1,
    height: 36,
    paddingHorizontal: 2,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
    alignItems: 'center',
    justifyContent: 'center',
  },
  aboutHero: { flexDirection: 'row', alignItems: 'center', gap: 12 },
  fontGrid: {
    flexDirection: 'row',
    flexWrap: 'wrap',
    justifyContent: 'space-between',
    rowGap: 9,
  },
  fontCard: {
    width: '48.3%',
    borderRadius: RADIUS.md,
    paddingHorizontal: 11,
    paddingVertical: 10,
    gap: 3,
  },
  fontCardTop: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 4,
  },
  typoPreviewBox: {
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    paddingHorizontal: 12,
    paddingVertical: 10,
  },
  updateHintBar: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingHorizontal: 11,
    paddingVertical: 9,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
  },
  kvRow: {
    flexDirection: 'row',
    justifyContent: 'space-between',
    alignItems: 'center',
    paddingTop: 10,
    borderTopWidth: StyleSheet.hairlineWidth,
  },
  mailboxSummaryBox: {
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
    paddingHorizontal: 11,
    paddingVertical: 8,
    gap: 3,
  },
  mailboxInput: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: RADIUS.md,
    paddingHorizontal: 12,
    paddingVertical: 9,
    minHeight: 54,
    fontSize: 12.5,
    textAlignVertical: 'top',
  },
  manualToggleRow: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    paddingVertical: 4,
  },
  manualMailboxBox: {
    gap: 8,
  },
  prefHostChipWrap: {
    flexDirection: 'row',
    flexWrap: 'wrap',
    gap: 8,
  },
  prefHostChip: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 11,
    paddingVertical: 7,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
    maxWidth: '100%',
  },
  prefHostTag: {
    paddingHorizontal: 6,
    paddingVertical: 1.5,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
  },
  execOrderList: {
    marginTop: 10,
    gap: 7,
  },
  execOrderRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingHorizontal: 10,
    paddingVertical: 8,
    borderRadius: RADIUS.md,
    borderWidth: StyleSheet.hairlineWidth,
  },
  execRankBadge: {
    minWidth: 26,
    paddingHorizontal: 5,
    paddingVertical: 2,
    borderRadius: RADIUS.pill,
    borderWidth: StyleSheet.hairlineWidth,
    alignItems: 'center',
    justifyContent: 'center',
  },
  execOrderBtnGroup: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
  },
  execOrderBtn: {
    width: 26,
    height: 26,
    borderRadius: RADIUS.sm,
    borderWidth: StyleSheet.hairlineWidth,
    alignItems: 'center',
    justifyContent: 'center',
  },
});
