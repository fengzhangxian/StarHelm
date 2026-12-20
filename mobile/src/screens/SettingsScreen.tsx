import React, { useEffect, useMemo, useRef, useState } from 'react';
import {
  Alert,
  Animated,
  BackHandler,
  Easing,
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
import type {
  ConnectionSnapshot,
  MobileFeaturePrefs,
  MobileSyncSpaceInfo,
  NotificationPrefs,
  OfflineMailboxConfig,
  PairedHostRecord,
  ThemePreference,
  TypographyPrefs,
  UpdateCheckResult,
  UpdatePrefs,
} from '../types';

type SettingsSubpage = 'connection' | 'notifications' | 'features' | 'theme' | 'typography' | 'about';
type ThemeFilterMode = 'muted' | 'dark' | 'light' | 'all';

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
    id: 'conn-offline-mailbox',
    subpage: 'connection',
    icon: 'mail-unread-outline',
    title: '离线盲信箱直连（全电脑离线可用）',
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
          {item.muted ? (
            <View
              style={[
                styles.mutedPill,
                {
                  backgroundColor: currentTheme.sub,
                  borderColor: currentTheme.border,
                },
              ]}
            >
              <Text style={[styles.mutedPillTxt, { color: currentTheme.text3 }]}>低饱和</Text>
            </View>
          ) : null}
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

export function SettingsScreen({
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
  const [activeSubpage, setActiveSubpage] = useState<SettingsSubpage | null>(null);
  const [themeFilter, setThemeFilter] = useState<ThemeFilterMode>('all');
  const [searchQuery, setSearchQuery] = useState('');
  const [relayDraft, setRelayDraft] = useState(activeHost?.relayUrl || '');
  const subAnim = useRef(new Animated.Value(0)).current;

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
    if (mbSaving) return;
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
      setMbSaving(false);
    }
  };

  const handleSaveManualMailbox = async () => {
    if (mbSaving) return;
    const spaceId = mbSpaceId.trim();
    const baseUrl = mbBaseUrl.trim().replace(/\/+$/, '');
    const epochKeyB64 = mbEpochKey.trim();
    const epochNum = Math.max(1, Math.floor(Number(mbEpoch) || 1));
    if (!spaceId || !baseUrl || !epochKeyB64) {
      setMbFeedback({ tone: 'err', text: '请完整填写空间 ID、服务地址与空间密钥' });
      return;
    }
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
      setMbSaving(false);
    }
  };

  const handleClearMailbox = async () => {
    if (mbSaving) return;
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
      setMbSaving(false);
    }
  };

  const installed = getInstalledAppVersion();
  const monoSampleFont = Platform.select({ ios: 'Menlo', android: 'monospace', default: 'monospace' });

  useEffect(() => {
    setRelayDraft(activeHost?.relayUrl || '');
  }, [activeHost?.hostId, activeHost?.relayUrl]);

  // Sync subpage visibility to root tab dock & smoothly slide in
  useEffect(() => {
    onSubpageChange?.(activeSubpage !== null);
    if (!activeSubpage) return;
    subAnim.setValue(0);
    Animated.timing(subAnim, {
      toValue: 1,
      duration: 175,
      easing: Easing.out(Easing.cubic),
      useNativeDriver: true,
    }).start();
  }, [activeSubpage, subAnim, onSubpageChange]);

  useEffect(() => {
    return () => onSubpageChange?.(false);
  }, [onSubpageChange]);

  // Android hardware back returns to Settings home first instead of leaving the app
  useEffect(() => {
    if (!activeSubpage) return undefined;
    const sub = BackHandler.addEventListener('hardwareBackPress', () => {
      setActiveSubpage(null);
      return true;
    });
    return () => sub.remove();
  }, [activeSubpage]);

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

  const mutedDarkThemes = useMemo(() => DARK_THEME_LIST.filter(t => t.muted), []);
  const mutedLightThemes = useMemo(() => LIGHT_THEME_LIST.filter(t => t.muted), []);
  const mutedThemeCount = mutedDarkThemes.length + mutedLightThemes.length;
  const totalThemeCount = DARK_THEME_LIST.length + LIGHT_THEME_LIST.length;

  const visibleDarkThemes =
    themeFilter === 'light'
      ? []
      : themeFilter === 'muted'
        ? mutedDarkThemes
        : DARK_THEME_LIST;
  const visibleLightThemes =
    themeFilter === 'dark'
      ? []
      : themeFilter === 'muted'
        ? mutedLightThemes
        : LIGHT_THEME_LIST;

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
              <View style={[styles.curThemeBadge, { backgroundColor: theme.accentSoft, borderColor: theme.accentBorder }]}>
                <Text style={{ color: theme.accent, fontSize: 11, fontWeight: '700' }} numberOfLines={1}>
                  {theme.name}
                </Text>
              </View>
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

        <ScrollView
          contentContainerStyle={[styles.body, { paddingBottom: 32 + insets.bottom }]}
          showsVerticalScrollIndicator={false}
        >
          {activeSubpage === 'connection' && (
            <>
              <GlassSurface theme={theme} blur={false} radius={RADIUS.lg}>
                <View style={styles.cardInner}>
                  {activeHost ? (
                    <>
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

                      <View style={[styles.dividerLine, { backgroundColor: theme.border }]} />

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
                </View>
              </GlassSurface>

              <Text style={[styles.groupLabel, { color: theme.text3 }]}>
                离线盲信箱直连（全电脑离线可用）
              </Text>
              <GlassSurface theme={theme} blur={false} radius={RADIUS.lg}>
                <View style={styles.cardInner}>
                  <View style={styles.row}>
                    <View style={{ flex: 1 }}>
                      <Text style={[styles.itemTitle, { color: theme.text1 }]}>
                        离线盲信箱直连
                      </Text>
                      <Text style={{ color: theme.text3, fontSize: 12, marginTop: 3 }}>
                        所有桌面电脑离线时，手机仍可从端到端加密信箱读取任务快照并离线新建任务。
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
                    方式一：粘贴桌面端同步配对串（starhelm://sync-join?d=...）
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
                      {showManualMailbox ? '收起手动配置' : '方式二：手动配置 Relay / WebDAV 参数'}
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

                  <View style={[styles.dividerLine, { backgroundColor: theme.border }]} />

                  <GlassButton
                    theme={theme}
                    variant="glass"
                    size="md"
                    icon="notifications-outline"
                    label="发送本机测试提醒"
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
                  {onTestHostNotification && (
                    <GlassButton
                      theme={theme}
                      variant="primary"
                      size="md"
                      icon="paper-plane-outline"
                      label="测试电脑→手机通知"
                      disabled={conn.state !== 'connected'}
                      onPress={() => void onTestHostNotification()}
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
                    <Text style={{ color: theme.text3, fontSize: 12, marginTop: 2 }}>
                      开启后在底栏和任务详情显示拆单入口
                    </Text>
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
                      <Text style={{ color: theme.text3, fontSize: 12, marginTop: 2 }}>
                        {conn.state === 'connected' ? '范围 1~12，修改后立即同步到电脑端' : '连接电脑端后可调整'}
                      </Text>
                    </View>
                    <View style={{ flexDirection: 'row', alignItems: 'center', gap: 8 }}>
                      <Pressable
                        hitSlop={8}
                        disabled={conn.state !== 'connected' || splitMaxConcurrency <= 1}
                        onPress={() => {
                          Haptics.selectionAsync().catch(() => {});
                          void onChangeSplitMaxConcurrency(Math.max(1, splitMaxConcurrency - 1));
                        }}
                        style={{
                          width: 32,
                          height: 32,
                          borderRadius: 10,
                          alignItems: 'center',
                          justifyContent: 'center',
                          backgroundColor: theme.sub,
                          borderWidth: StyleSheet.hairlineWidth,
                          borderColor: theme.border,
                          opacity: conn.state !== 'connected' || splitMaxConcurrency <= 1 ? 0.4 : 1,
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
                        disabled={conn.state !== 'connected' || splitMaxConcurrency >= 12}
                        onPress={() => {
                          Haptics.selectionAsync().catch(() => {});
                          void onChangeSplitMaxConcurrency(Math.min(12, splitMaxConcurrency + 1));
                        }}
                        style={{
                          width: 32,
                          height: 32,
                          borderRadius: 10,
                          alignItems: 'center',
                          justifyContent: 'center',
                          backgroundColor: theme.sub,
                          borderWidth: StyleSheet.hairlineWidth,
                          borderColor: theme.border,
                          opacity: conn.state !== 'connected' || splitMaxConcurrency >= 12 ? 0.4 : 1,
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
                      <Text style={{ color: theme.text3, fontSize: 12, marginTop: 2 }}>
                        {conn.state === 'connected' ? '遇到需求不明确时的默认处理方式' : '连接电脑端后可调整'}
                      </Text>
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
                            disabled={conn.state !== 'connected'}
                            onPress={() => {
                              Haptics.selectionAsync().catch(() => {});
                              void onChangeSplitAmbiguityPolicy(val);
                            }}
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
                              opacity: conn.state !== 'connected' ? 0.45 : 1,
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
                    <Text style={{ color: theme.text3, fontSize: 12, marginTop: 2 }}>
                      {hostCodeReviewAvailable
                        ? '开启后在底栏显示「评审」入口'
                        : '开启后在底栏显示「评审」入口（需桌面端同步启用）'}
                    </Text>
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
                  <Text style={{ color: theme.text3, fontSize: 11.5 }}>星曜曜黑 / 晨雾琉璃</Text>
                  <Ionicons
                    name={themePref === 'system' ? 'checkmark-circle' : 'ellipse-outline'}
                    size={17}
                    color={themePref === 'system' ? theme.accent : theme.text3}
                  />
                </Pressable>

                <View
                  style={[
                    styles.segTrack,
                    { backgroundColor: theme.sub, borderColor: theme.border },
                  ]}
                >
                  {(
                    [
                      ['muted', `低饱和 (${mutedThemeCount})`],
                      ['dark', `深色 (${DARK_THEME_LIST.length})`],
                      ['light', `浅色 (${LIGHT_THEME_LIST.length})`],
                      ['all', `全部 (${totalThemeCount})`],
                    ] as const
                  ).map(([modeKey, label]) => {
                    const active = themeFilter === modeKey;
                    return (
                      <Pressable
                        key={modeKey}
                        onPress={() => {
                          Haptics.selectionAsync().catch(() => {});
                          setThemeFilter(modeKey);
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
                          style={{
                            color: active ? theme.accent : theme.text2,
                            fontSize: 11.5,
                            fontWeight: active ? '700' : '500',
                          }}
                          numberOfLines={1}
                          adjustsFontSizeToFit
                          minimumFontScale={0.8}
                        >
                          {label}
                        </Text>
                      </Pressable>
                    );
                  })}
                </View>

                {visibleDarkThemes.length > 0 && (
                  <View style={styles.themeGroup}>
                    <View style={styles.themeGroupHead}>
                      <Ionicons name="moon-outline" size={12.5} color={theme.text3} />
                      <Text style={[styles.themeGroupLbl, { color: theme.text3 }]}>
                        深色主题（{visibleDarkThemes.length}）
                      </Text>
                    </View>
                    <View style={styles.themeGrid}>
                      {visibleDarkThemes.map(item => {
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
                )}

                {visibleLightThemes.length > 0 && (
                  <View style={styles.themeGroup}>
                    <View style={styles.themeGroupHead}>
                      <Ionicons name="sunny-outline" size={13} color={theme.text3} />
                      <Text style={[styles.themeGroupLbl, { color: theme.text3 }]}>
                        浅色主题（{visibleLightThemes.length}）
                      </Text>
                    </View>
                    <View style={styles.themeGrid}>
                      {visibleLightThemes.map(item => {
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
                )}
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
                        void Linking.openURL(updateInfo?.releaseUrl || RELEASES_PAGE_URL);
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
              placeholder="搜索设置（连接、通知、主题、字体、更新…）"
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
        contentContainerStyle={[styles.body, { paddingBottom: 136 + insets.bottom }]}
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
}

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
});
