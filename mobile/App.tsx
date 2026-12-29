import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  Alert,
  Animated,
  AppState,
  Easing,
  InteractionManager,
  Keyboard,
  Linking,
  Platform,
  Pressable,
  StyleSheet,
  Text,
  useColorScheme,
  View,
} from 'react-native';
import { SafeAreaProvider, SafeAreaView, useSafeAreaInsets } from 'react-native-safe-area-context';
import { StatusBar } from 'expo-status-bar';
import { LinearGradient } from 'expo-linear-gradient';
import * as SystemUI from 'expo-system-ui';
import * as Haptics from 'expo-haptics';
import { Ionicons } from '@expo/vector-icons';
import { RADIUS, resolveTheme, type ThemePalette } from './src/theme';
import {
  DEFAULT_TYPOGRAPHY,
  installGlobalTypographyPatch,
  setGlobalTypography,
} from './src/typography';
import { checkMobileUpdate } from './src/utils/updater';
import { deriveHostId, parseQRPairingURI, pubKeyFingerprint } from './src/crypto/e2ee';
import { GlassSurface, LiquidBackdrop } from './src/components/LiquidGlass';
import { BootSplash } from './src/components/BootSplash';
import { UpdateModal } from './src/components/UpdateModal';
import { WelcomeScreen } from './src/screens/WelcomeScreen';
import {
  DEFAULT_FEATURE_PREFS,
  enqueuePendingOutbox,
  getOrCreateDeviceIdentity,
  loadActiveHostId,
  loadFeaturePrefs,
  loadHostCache,
  loadMailboxCursorCache,
  loadNotifPrefs,
  loadOfflineMailboxConfig,
  loadPairedHosts,
  loadPendingOutbox,
  loadThemePref,
  loadTypographyPrefs,
  loadUpdatePrefs,
  reconcileSpacePeers,
  removePairedHost,
  removePendingOutbox,
  saveActiveHostId,
  saveFeaturePrefs,
  saveHostCache,
  saveMailboxCursorCache,
  saveNotifPrefs,
  savePairedHosts,
  saveThemePref,
  saveTypographyPrefs,
  saveUpdatePrefs,
  upsertPairedHost,
  type DeviceIdentity,
} from './src/storage/store';
import { ConnectClient, pairWithDesktopQR } from './src/transport/client';
import {
  OfflineMailboxClient,
  hydrateTaskBlobsFromMailbox,
  type MobileOfflineOpInput,
} from './src/transport/mailboxSync';
import {
  SpaceFailoverCoordinator,
  SpaceRouter,
  TargetPeerUnreachableError,
  alignTaskDetailToLocalId,
  drainPendingOutbox,
  enrichSpaceRoutedPayload,
  executeOnlineQuickCreate,
  isLiveControlAction,
  isMatchingTaskDetail,
  type SpaceRouteContext,
} from './src/transport/spaceRouter';
import { buildAutomationRpcPayload } from './src/utils/automationHelpers';
import { computePostponedDue } from './src/utils/agentSteps';
import { enrichHostsConnectEnabled, resolveHostConnectStatus } from './src/utils/taskAttributes';
import {
  findTaskForDeepLink,
  registerPushTokenWithHost,
  resolvePushTargetHost,
  subscribeNotificationReceived,
  subscribePushDeepLinks,
  triggerLocalAlertNotification,
  type PushDeepLinkTarget,
} from './src/push/notifications';
import {
  createAlertDeduplicator,
  formatAlertBodyWithOriginHost,
} from './src/push/alertDedup';
import { TasksScreen } from './src/screens/TasksScreen';
import { TaskDetailScreen } from './src/screens/TaskDetailScreen';
import { SplitWorkbenchScreen } from './src/screens/SplitWorkbenchScreen';
import { AutomationsScreen } from './src/screens/AutomationsScreen';
import { CodeReviewScreen } from './src/screens/CodeReviewScreen';
import { CodeReviewDetailScreen } from './src/screens/CodeReviewDetailScreen';
import { SettingsScreen } from './src/screens/SettingsScreen';
import { PairScannerScreen } from './src/screens/PairScannerScreen';
import { HostSwitcherSheet } from './src/components/HostSwitcherSheet';
import { DispatchSheet, type DispatchPayload } from './src/components/DispatchSheet';
import { CheckpointSheet, type CheckpointReplyPayload } from './src/components/CheckpointSheet';
import { QuickCreateSheet, type QuickCreatePayload, type QuickCaptureAIResult } from './src/components/QuickCreateSheet';
import {
  drainWidgetAndOfflineQueues,
  syncTasksToHomeWidget,
} from './src/widget/widgetSync';
import { getDynamicStatutoryDays, setDynamicStatutoryDays } from './src/utils/lunar';
import { syncLocalDueReminders } from './src/widget/dueReminders';
import { TaskSplitModal } from './src/components/TaskSplitModal';
import { ChatModal } from './src/components/ChatModal';
import {
  cancelChatStreamFlush,
  cancelTaskScreenFlush,
  clearChatStream,
  clearTaskScreen,
  getTaskScreenSnapshot,
  pushChatStreamFrame,
  pushTaskScreenPacket,
  setTaskScreenFull,
  setTaskScreenIfEmpty,
} from './src/utils/liveStreamStore';
import { FilePreviewModal } from './src/components/FilePreviewModal';
import {
  checkLocalPhoneFileExists,
  PreviewProvider,
  usePreview,
} from './src/context/PreviewContext';
import { isProxyImageUrl } from './src/utils/fileRef';
import {
  applyRenameSyncMemberToBootstrap,
  applyRenameSyncMemberToHosts,
  pickValidStationIdForPeer,
  resolveEffectiveStationsForPeer,
  type RenameSyncMemberResponse,
} from './src/utils/dispatchHelpers';
import { OverlayPortalHost, OverlayPortalProvider } from './src/context/OverlayPortalContext';
import type { PickedImageAttachment } from './src/utils/media';
import type {
  AutomationCallback,
  AutomationCallbackResult,
  AutomationRule,
  AutomationRun,
  AutomationTemplate,
  BatchSplitStartResult,
  ChatMessage,
  ChatReference,
  ChatSession,
  ChatSessionDetail,
  CheckpointAdvice,
  CodeReviewFinding,
  CodeReviewItem,
  ConnectionSnapshot,
  DingTalkDirectory,
  DingTalkGroupOption,
  DingTalkPersonOption,
  DingTalkReplyContext,
  DingTalkReplyRequest,
  DingTalkReplyResult,
  DingTalkVoiceProfile,
  LinkedContextItem,
  MobileBootstrapData,
  MobileFeaturePrefs,
  MobileHandoffTaskResult,
  MobileSpacePeer,
  MobileStationOption,
  MobileTaskDetail,
  MobileTaskSummary,
  NotificationPrefs,
  OfflineMailboxConfig,
  PairedHostRecord,
  PolishReplyRequest,
  PolishReplyResult,
  QRPairingPayload,
  RepoEntry,
  SplitJobSummary,
  SyncExecMode,
  TaskCommentItem,
  TaskEditPatch,
  TaskRemoteMeta,
  TaskStep,
  ThemePreference,
  TypographyPrefs,
  UpdateCheckResult,
  UpdatePrefs,
} from './src/types';

class DetailErrorBoundary extends React.Component<
  { resetKey: string; theme: ThemePalette; onBack: () => void; children: React.ReactNode },
  { error: Error | null }
> {
  state: { error: Error | null } = { error: null };

  static getDerivedStateFromError(error: Error) {
    return { error };
  }

  componentDidUpdate(prevProps: { resetKey: string }) {
    if (prevProps.resetKey !== this.props.resetKey && this.state.error) {
      this.setState({ error: null });
    }
  }

  render() {
    if (this.state.error) {
      const { theme, onBack } = this.props;
      return (
        <View style={{ flex: 1, alignItems: 'center', justifyContent: 'center', padding: 24, gap: 14 }}>
          <Ionicons name="alert-circle-outline" size={36} color={theme.err} />
          <Text style={{ color: theme.text1, fontSize: 16, fontWeight: '700' }}>页面渲染出现异常</Text>
          <Text style={{ color: theme.text3, fontSize: 12.5, textAlign: 'center' }} numberOfLines={4} selectable>
            {this.state.error.message || String(this.state.error)}
          </Text>
          <Pressable
            onPress={() => {
              this.setState({ error: null });
              onBack();
            }}
            style={{
              paddingHorizontal: 18,
              paddingVertical: 10,
              borderRadius: RADIUS.pill,
              backgroundColor: theme.accentSoft,
              borderColor: theme.accentBorder,
              borderWidth: StyleSheet.hairlineWidth,
            }}
          >
            <Text style={{ color: theme.accent, fontSize: 13.5, fontWeight: '700' }}>返回列表</Text>
          </Pressable>
        </View>
      );
    }
    return this.props.children;
  }
}

installGlobalTypographyPatch();

const EMPTY_REPOS: RepoEntry[] = [];
const EMPTY_STATIONS: MobileStationOption[] = [];
const EMPTY_PEERS: MobileSpacePeer[] = [];

type RootTab = 'tasks' | 'split' | 'automations' | 'codereview' | 'settings';

function mergeSplitJobsMonotonic(
  prev: SplitJobSummary[],
  incoming: SplitJobSummary[],
): SplitJobSummary[] {
  const prevById = new Map(prev.map(j => [j.taskId, j]));
  return incoming.map(j => {
    const old = prevById.get(j.taskId);
    if (old && old.updatedAt && j.updatedAt && old.updatedAt > j.updatedAt) {
      return old;
    }
    return j;
  });
}

function hexToRgba(hex: string, alpha: number): string {
  const clean = hex.replace('#', '').trim();
  const full =
    clean.length === 3
      ? clean
          .split('')
          .map(c => c + c)
          .join('')
      : clean;
  if (full.length !== 6) {
    return `rgba(0, 0, 0, ${alpha})`;
  }
  const r = parseInt(full.slice(0, 2), 16);
  const g = parseInt(full.slice(2, 4), 16);
  const b = parseInt(full.slice(4, 6), 16);
  if (Number.isNaN(r) || Number.isNaN(g) || Number.isNaN(b)) {
    return `rgba(0, 0, 0, ${alpha})`;
  }
  return `rgba(${r}, ${g}, ${b}, ${alpha})`;
}

const FloatingTabDock = React.memo(function FloatingTabDock({
  theme,
  tab,
  showSplitTab,
  splitBadgeActive,
  showCodeReviewTab,
  codeReviewBadgeActive,
  hasUpdate,
  onSelectTab,
  onOpenChat,
}: {
  theme: ReturnType<typeof resolveTheme>;
  tab: RootTab;
  showSplitTab: boolean;
  splitBadgeActive: boolean;
  showCodeReviewTab: boolean;
  codeReviewBadgeActive: boolean;
  hasUpdate: boolean;
  onSelectTab: (next: RootTab) => void;
  onOpenChat?: () => void;
}) {
  // Root SafeAreaView already applies edges={['top', 'bottom']}, so avoid double-counting insets.bottom.
  const bottomOffset = 12;
  const fadeHeight = bottomOffset + 84;

  const tabEntries = [
    ['tasks', '任务', 'layers-outline', 'layers'],
    ...(showSplitTab
      ? ([['split', '拆单', 'sparkles-outline', 'sparkles']] as const)
      : []),
    ['automations', '自动化', 'flash-outline', 'flash'],
    ...(showCodeReviewTab
      ? ([['codereview', '评审', 'git-pull-request-outline', 'git-pull-request']] as const)
      : []),
    ['settings', '设置', 'settings-outline', 'settings'],
  ] as ReadonlyArray<
    readonly [RootTab, string, keyof typeof Ionicons.glyphMap, keyof typeof Ionicons.glyphMap]
  >;
  const isStacked = tabEntries.length >= 4;
  const chatBtnSize = isStacked ? 54 : 52;

  return (
    <>
      <LinearGradient
        colors={[
          hexToRgba(theme.bg, 0),
          hexToRgba(theme.bg, theme.mode === 'dark' ? 0.50 : 0.54),
          hexToRgba(theme.bg, theme.mode === 'dark' ? 0.86 : 0.90),
        ]}
        locations={[0, 0.52, 1]}
        pointerEvents="none"
        style={[styles.tabDockFade, { height: fadeHeight }]}
      />

      <View style={[styles.tabDockWrap, { bottom: bottomOffset }]} pointerEvents="box-none">
        <GlassSurface
          theme={theme}
          strong
          opaque
          blur={false}
          radius={RADIUS.xl}
          style={styles.tabDock}
        >
          <View style={styles.tabbar}>
            {tabEntries.map(([id, lbl, iconOff, iconOn]) => {
              const active = tab === id;
              return (
                <Pressable
                  key={id}
                  style={[
                    styles.tabItem,
                    isStacked && styles.tabItemStacked,
                    active && { backgroundColor: theme.accentSoft },
                  ]}
                  onPress={() => {
                    Haptics.selectionAsync().catch(() => {});
                    onSelectTab(id);
                  }}
                >
                  <View style={{ position: 'relative' }}>
                    <Ionicons
                      name={active ? iconOn : iconOff}
                      size={isStacked ? 18 : 17}
                      color={active ? theme.accent : theme.text3}
                    />
                    {id === 'split' && splitBadgeActive && (
                      <View
                        style={[
                          styles.updateTabDot,
                          { backgroundColor: theme.accent, borderColor: theme.bg },
                        ]}
                      />
                    )}
                    {id === 'codereview' && codeReviewBadgeActive && (
                      <View
                        style={[
                          styles.updateTabDot,
                          { backgroundColor: theme.warn, borderColor: theme.bg },
                        ]}
                      />
                    )}
                    {id === 'settings' && hasUpdate && (
                      <View
                        style={[
                          styles.updateTabDot,
                          { backgroundColor: theme.err, borderColor: theme.bg },
                        ]}
                      />
                    )}
                  </View>
                  <Text
                    style={{
                      color: active ? theme.accent : theme.text3,
                      fontSize: isStacked ? 10 : 11.5,
                      fontWeight: active ? '700' : '500',
                    }}
                    numberOfLines={1}
                  >
                    {lbl}
                  </Text>
                </Pressable>
              );
            })}
          </View>
        </GlassSurface>

        {onOpenChat && (
          <Pressable
            accessibilityLabel="打开 AI 对话"
            onPress={() => {
              Haptics.selectionAsync().catch(() => {});
              onOpenChat();
            }}
            style={({ pressed }) => [
              styles.dockChatBtn,
              {
                width: chatBtnSize,
                height: chatBtnSize,
                borderRadius: chatBtnSize / 2,
                backgroundColor: theme.accent,
                shadowColor: theme.accent,
                borderColor: theme.glassBorder,
                transform: [{ scale: pressed ? 0.92 : 1 }],
              },
            ]}
            hitSlop={4}
          >
            <Ionicons name="sparkles" size={20} color={theme.accentFg} />
          </Pressable>
        )}
      </View>
    </>
  );
});

/**
 * Keeps visited root tabs mounted with `display: 'none'` while freezing React re-renders
 * for inactive tabs so background WS/snapshot updates cost 0 work on hidden screens and
 * returning to any visited tab (or exiting a detail screen) takes a single frame.
 */
const TabKeepAliveSlot = React.memo(
  function TabKeepAliveSlot({
    active,
    children,
  }: {
    active: boolean;
    children: React.ReactNode;
  }) {
    return (
      <View
        style={active ? styles.tabSlotActive : styles.tabSlotHidden}
        pointerEvents={active ? 'auto' : 'none'}
        collapsable={false}
        importantForAccessibility={active ? 'auto' : 'no-hide-descendants'}
        accessibilityElementsHidden={!active}
      >
        {children}
      </View>
    );
  },
  (prev, next) => !prev.active && !next.active,
);

function mergeLeanCodeReviewIntoDetail(
  prev: CodeReviewItem,
  incoming: CodeReviewItem,
): CodeReviewItem {
  const incomingFindings = incoming.findings;
  const isSlimFindings =
    Array.isArray(incomingFindings) &&
    incomingFindings.length > 0 &&
    incomingFindings.every(f => !f.title && !f.detail);

  let mergedFindings = incomingFindings;
  if (isSlimFindings && Array.isArray(prev.findings) && prev.findings.length > 0) {
    const incomingById = new Map(incomingFindings.map(f => [f.id, f]));
    if (prev.findings.length === incomingFindings.length) {
      mergedFindings = prev.findings.map((pf, idx) => {
        const hit = (pf.id ? incomingById.get(pf.id) : undefined) || incomingFindings[idx];
        if (!hit) return pf;
        return {
          ...pf,
          severity: hit.severity || pf.severity,
          included: hit.included,
          published: hit.published,
          isDraft: hit.isDraft,
        };
      });
    } else {
      mergedFindings = prev.findings;
    }
  } else if (!incomingFindings?.length && prev.findings?.length && incoming.status === prev.status) {
    mergedFindings = prev.findings;
  }

  const preserveTruncatedSummary =
    Boolean(prev.summary) &&
    Boolean(incoming.summary) &&
    incoming.summary!.endsWith('…') &&
    prev.summary!.length > incoming.summary!.length;

  return {
    ...prev,
    ...incoming,
    files: incoming.files?.length ? incoming.files : prev.files,
    history: incoming.history?.length ? incoming.history : prev.history,
    description: incoming.description || prev.description,
    changeBrief: incoming.changeBrief || prev.changeBrief,
    diffPreview: incoming.diffPreview || prev.diffPreview,
    repoPath: incoming.repoPath || prev.repoPath,
    summary: preserveTruncatedSummary ? prev.summary : incoming.summary,
    findings: mergedFindings,
  };
}

function safeDecodeURIComponent(raw: string): string {
  try {
    return decodeURIComponent(raw);
  } catch {
    return raw;
  }
}

function PreviewDeepLinkRelay({
  signal,
  onConsumed,
}: {
  signal: { seq: number; kind: 'image' | 'file'; target: string; title?: string; taskId?: string } | null;
  onConsumed: () => void;
}) {
  const {
    online,
    activePreview,
    openFilePreview,
    openImagePreview,
    openPendingConnectionPreview,
    failPendingConnectionPreview,
  } = usePreview();
  const waitingSeqRef = useRef<number>(0);
  const sawModalOpenRef = useRef(false);
  const timerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  const clearWaitTimer = useCallback(() => {
    if (timerRef.current) {
      clearTimeout(timerRef.current);
      timerRef.current = null;
    }
  }, []);

  useEffect(() => {
    return () => clearWaitTimer();
  }, [clearWaitTimer]);

  // If user manually closes the modal while waiting for desktop reconnect, cancel the pending deep link.
  useEffect(() => {
    if (!signal || waitingSeqRef.current !== signal.seq) return;
    if (activePreview && activePreview.sourceTarget === signal.target) {
      sawModalOpenRef.current = true;
      return;
    }
    if (sawModalOpenRef.current && !activePreview) {
      clearWaitTimer();
      waitingSeqRef.current = 0;
      sawModalOpenRef.current = false;
      onConsumed();
    }
  }, [activePreview, signal, clearWaitTimer, onConsumed]);

  useEffect(() => {
    if (!signal?.target) return;
    const target = signal.target.trim();
    if (!target) {
      onConsumed();
      return;
    }

    const fireNow = () => {
      clearWaitTimer();
      waitingSeqRef.current = 0;
      sawModalOpenRef.current = false;
      if (signal.kind === 'image') {
        openImagePreview(target, { title: signal.title, taskId: signal.taskId });
      } else {
        openFilePreview(target, { title: signal.title, taskId: signal.taskId });
      }
      onConsumed();
    };

    const isDirectNoRpc =
      /^data:image\//i.test(target) ||
      (/^https?:\/\//i.test(target) && !isProxyImageUrl(target));

    if (isDirectNoRpc || online) {
      fireNow();
      return;
    }

    let cancelled = false;
    const startWaiting = () => {
      if (cancelled || waitingSeqRef.current === signal.seq) return;
      waitingSeqRef.current = signal.seq;
      sawModalOpenRef.current = false;
      openPendingConnectionPreview({
        target,
        mode: signal.kind,
        title: signal.title,
        taskId: signal.taskId,
        loadingText: '正在连接桌面端…',
      });
      clearWaitTimer();
      timerRef.current = setTimeout(() => {
        timerRef.current = null;
        if (waitingSeqRef.current === signal.seq) {
          waitingSeqRef.current = 0;
          sawModalOpenRef.current = false;
          failPendingConnectionPreview(target, '连接桌面端超时，请确认电脑端已开启后点击重试');
          onConsumed();
        }
      }, 12_000);
    };

    if (/^file:\/\//i.test(target)) {
      void checkLocalPhoneFileExists(target).then(exists => {
        if (cancelled) return;
        if (exists) {
          fireNow();
        } else {
          startWaiting();
        }
      });
      return () => {
        cancelled = true;
      };
    }

    startWaiting();
    return () => {
      cancelled = true;
    };
  }, [
    signal,
    online,
    openFilePreview,
    openImagePreview,
    openPendingConnectionPreview,
    failPendingConnectionPreview,
    clearWaitTimer,
    onConsumed,
  ]);
  return null;
}

const ConnectedChatModal = React.memo(function ConnectedChatModal(
  props: React.ComponentProps<typeof ChatModal>,
) {
  return <ChatModal {...props} />;
});

export default function App() {
  const sysScheme = useColorScheme();
  const [themePref, setThemePref] = useState<ThemePreference>('system');
  const [typography, setTypography] = useState<TypographyPrefs>({ ...DEFAULT_TYPOGRAPHY });
  const [featurePrefs, setFeaturePrefs] = useState<MobileFeaturePrefs>({ ...DEFAULT_FEATURE_PREFS });
  const [splitJobs, setSplitJobs] = useState<SplitJobSummary[]>([]);
  const applySplitJobs = useCallback((jobs: SplitJobSummary[]) => {
    setSplitJobs(prev => mergeSplitJobsMonotonic(prev, Array.isArray(jobs) ? jobs : []));
  }, []);
  const [splitTargetTask, setSplitTargetTask] = useState<MobileTaskDetail | null>(null);
  const [openingSplitTaskId, setOpeningSplitTaskId] = useState<string | null>(null);
  const [updatePrefs, setUpdatePrefs] = useState<UpdatePrefs>({ autoCheck: true, ignoredVersion: '' });
  const [updateInfo, setUpdateInfo] = useState<UpdateCheckResult | null>(null);
  const [checkingUpdate, setCheckingUpdate] = useState(false);
  const [updateError, setUpdateError] = useState('');
  const [updateModalOpen, setUpdateModalOpen] = useState(false);
  const autoCheckedRef = useRef(false);

  // Sync global typography before JSX renders so every Text/TextInput immediately reflects changes
  setGlobalTypography(typography);
  const baseTheme = resolveTheme(themePref, sysScheme);
  const theme = useMemo(
    () => ({ ...baseTheme }),
    [baseTheme, typography.fontPreset, typography.fontScale],
  );
  const resolvedDark = theme.mode === 'dark';

  useEffect(() => {
    void SystemUI.setBackgroundColorAsync(theme.bg).catch(() => {});
  }, [theme.bg]);

  const [identity, setIdentity] = useState<DeviceIdentity | null>(null);
  const [hosts, setHosts] = useState<PairedHostRecord[]>([]);
  const hostsRef = useRef<PairedHostRecord[]>(hosts);
  hostsRef.current = hosts;
  const [activeHostId, setActiveHostId] = useState('');
  const activeHostIdRef = useRef(activeHostId);
  activeHostIdRef.current = activeHostId;
  const pushDeepLinkedHostRef = useRef<string>('');
  const spaceRouterRef = useRef<SpaceRouter>(new SpaceRouter());
  const peerClientsRef = useRef<Map<string, ConnectClient>>(new Map());
  const peerClientIdleTimersRef = useRef<Map<string, ReturnType<typeof setTimeout>>>(new Map());
  const offlineMailboxInFlightRef = useRef<Promise<boolean> | null>(null);
  const coldStartHydratedHostRef = useRef<string>('');
  const [notifPrefs, setNotifPrefs] = useState<NotificationPrefs>({
    notifyCheckpoint: true,
    notifyDone: true,
    notifyCodeReview: true,
    soundEnabled: true,
    vibrateEnabled: true,
    dndStart: '',
    dndEnd: '',
  });
  const notifPrefsRef = useRef(notifPrefs);
  notifPrefsRef.current = notifPrefs;
  const featurePrefsRef = useRef(featurePrefs);
  featurePrefsRef.current = featurePrefs;

  const [tab, setTab] = useState<RootTab>('tasks');
  const [dockTab, setDockTab] = useState<RootTab>('tasks');
  const [mountedTabs, setMountedTabs] = useState<Partial<Record<RootTab, boolean>>>({ tasks: true });
  const tabRef = useRef<RootTab>('tasks');
  tabRef.current = tab;
  const mountedTabsRef = useRef(mountedTabs);
  mountedTabsRef.current = mountedTabs;
  const [settingsInSubpage, setSettingsInSubpage] = useState(false);

  useEffect(() => {
    setDockTab(tab);
    setMountedTabs(prev => (prev[tab] ? prev : { ...prev, [tab]: true }));
  }, [tab]);

  const handleSelectRootTab = useCallback((next: RootTab) => {
    if (next !== 'settings') setSettingsInSubpage(false);
    if (next === tabRef.current) {
      setDockTab(next);
      return;
    }
    setDockTab(next);
    if (mountedTabsRef.current[next]) {
      setTab(next);
    } else {
      React.startTransition(() => {
        setMountedTabs(prev => (prev[next] ? prev : { ...prev, [next]: true }));
        setTab(next);
      });
    }
  }, []);

  const handleOpenChat = useCallback(() => setChatOpen(true), []);
  const [pairOpen, setPairOpen] = useState(false);
  const [pairMode, setPairMode] = useState<'scan' | 'paste'>('scan');
  const [hostSheetOpen, setHostSheetOpen] = useState(false);
  const [quickCreateOpen, setQuickCreateOpen] = useState(false);
  const [quickCreatePresetDue, setQuickCreatePresetDue] = useState('');
  const [previewLinkSignal, setPreviewLinkSignal] = useState<{
    seq: number;
    kind: 'image' | 'file';
    target: string;
    title?: string;
    taskId?: string;
  } | null>(null);
  const [tasksNavSignal, setTasksNavSignal] = useState<{
    seq: number;
    mode?: 'calendar' | 'list';
    date?: string;
    scope?: 'today' | 'tomorrow' | 'week' | 'all';
  }>({ seq: 0 });
  const [chatOpen, setChatOpen] = useState(false);
  const chatOpenRef = useRef(chatOpen);
  chatOpenRef.current = chatOpen;
  const [chatEventTick, setChatEventTick] = useState(0);
  const [autoSeedPrompt, setAutoSeedPrompt] = useState('');

  const [conn, setConn] = useState<ConnectionSnapshot>({ state: 'disconnected' });
  const [bootstrap, setBootstrap] = useState<MobileBootstrapData | null>(null);
  const bootstrapRef = useRef(bootstrap);
  bootstrapRef.current = bootstrap;
  const [tasks, setTasks] = useState<MobileTaskSummary[]>([]);
  const [codeReviews, setCodeReviews] = useState<CodeReviewItem[]>([]);
  const [automations, setAutomations] = useState<AutomationRule[]>([]);
  const [automationRuns, setAutomationRuns] = useState<AutomationRun[]>([]);
  const [automationTemplates, setAutomationTemplates] = useState<AutomationTemplate[]>([]);
  const [automationsUnsupported, setAutomationsUnsupported] = useState(false);
  const [cachedAt, setCachedAt] = useState<number | undefined>(undefined);
  const [offlineMailboxConfig, setOfflineMailboxConfig] = useState<OfflineMailboxConfig | null>(null);
  const offlineMailboxConfigRef = useRef<OfflineMailboxConfig | null>(null);
  offlineMailboxConfigRef.current = offlineMailboxConfig;
  const [offlineMailboxMode, setOfflineMailboxMode] = useState(false);
  const [pendingOutboxCount, setPendingOutboxCount] = useState(0);
  const [refreshing, setRefreshing] = useState(false);
  const [syncingSources, setSyncingSources] = useState(false);
  const [busy, setBusy] = useState(false);

  const [selectedTask, setSelectedTask] = useState<MobileTaskDetail | null>(null);
  const [loadingTaskDetail, setLoadingTaskDetail] = useState(false);
  const taskDetailCacheRef = useRef<Map<string, MobileTaskDetail>>(new Map());
  const rememberTaskDetail = useCallback((det: MobileTaskDetail | null | undefined) => {
    if (!det?.id) return;
    const cache = taskDetailCacheRef.current;
    if (cache.has(det.id)) cache.delete(det.id);
    cache.set(det.id, det);
    while (cache.size > 24) {
      const oldest = cache.keys().next().value;
      if (oldest === undefined) break;
      cache.delete(oldest);
    }
  }, []);
  const [taskMetaCache, setTaskMetaCache] = useState<Record<string, TaskRemoteMeta>>({});
  const taskMetaCacheRef = useRef<Record<string, TaskRemoteMeta>>({});
  taskMetaCacheRef.current = taskMetaCache;
  const [loadingTaskMeta, setLoadingTaskMeta] = useState(false);
  const [taskScreenRemoteNotice, setTaskScreenRemoteNotice] = useState<{
    remoteReachable: boolean;
    remoteError?: string;
    remoteHostName?: string;
  } | null>(null);
  const taskScreenRemoteNoticeRef = useRef(taskScreenRemoteNotice);
  taskScreenRemoteNoticeRef.current = taskScreenRemoteNotice;
  const [loadingScreen, setLoadingScreen] = useState(false);
  useEffect(() => {
    setLoadingScreen(false);
  }, [selectedTask?.id]);
  const [dispatchTargets, setDispatchTargets] = useState<MobileTaskSummary[]>([]);
  const [dispatchStationId, setDispatchStationId] = useState<string | undefined>(undefined);
  const [cpSheetOpen, setCpSheetOpen] = useState(false);
  const [splitModalOpen, setSplitModalOpen] = useState(false);
  const [refreshingSplit, setRefreshingSplit] = useState(false);
  const [syncingSplit, setSyncingSplit] = useState(false);

  const selectedTaskRef = useRef<MobileTaskDetail | null>(null);
  selectedTaskRef.current = selectedTask;
  const selectedTaskIdRef = useRef('');
  const prevRenderedSelectedTaskIdRef = useRef(selectedTask?.id || '');
  const curRenderedSelectedTaskId = selectedTask?.id || '';
  if (prevRenderedSelectedTaskIdRef.current !== curRenderedSelectedTaskId) {
    prevRenderedSelectedTaskIdRef.current = curRenderedSelectedTaskId;
    selectedTaskIdRef.current = curRenderedSelectedTaskId;
  }
  const selectedTaskOwnerHostIdRef = useRef('');
  selectedTaskOwnerHostIdRef.current = selectedTask?.ownerHostId || '';
  const lastWsScreenAtRef = useRef(0);
  const lastWsScreenContentAtRef = useRef(0);
  const detailRefreshTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const refreshInFlightRef = useRef<Promise<void> | null>(null);
  const refreshPendingRef = useRef(false);
  const refreshDebounceTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const tasksRefreshInFlightRef = useRef<Promise<void> | null>(null);
  const tasksRefreshPendingRef = useRef(false);
  const tasksRefreshTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const crRefreshInFlightRef = useRef<Promise<void> | null>(null);
  const crRefreshPendingRef = useRef(false);
  const crRefreshTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const autoRefreshInFlightRef = useRef<Promise<void> | null>(null);
  const autoRefreshPendingRef = useRef(false);
  const autoRefreshTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const cacheSaveTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const cacheSavePendingMapRef = useRef<Map<string, Parameters<typeof saveHostCache>[1]>>(new Map());
  const detailReqSeqRef = useRef(0);
  const previewSignalSeqRef = useRef(1);
  const openingSplitTaskRef = useRef(false);
  const activeModalOpenRef = useRef(false);
  activeModalOpenRef.current = Boolean(
    dispatchTargets.length > 0 ||
      cpSheetOpen ||
      splitModalOpen ||
      hostSheetOpen ||
      quickCreateOpen ||
      chatOpen ||
      pairOpen,
  );

  const [selectedCR, setSelectedCR] = useState<CodeReviewItem | null>(null);
  const selectedCRRef = useRef<CodeReviewItem | null>(null);
  selectedCRRef.current = selectedCR;
  const [loadingCRDetail, setLoadingCRDetail] = useState(false);
  const selectedCRIdRef = useRef<string | null>(null);
  const crDetailCacheRef = useRef<Map<string, CodeReviewItem>>(new Map());
  const crDetailReqSeqRef = useRef(0);
  const crDiffReqIdRef = useRef(0);
  const crActionInFlightRef = useRef(false);
  const [crDiffText, setCrDiffText] = useState<string | null>(null);
  const [crDiffError, setCrDiffError] = useState('');
  const [loadingCRDiff, setLoadingCRDiff] = useState(false);
  const [crBriefGeneratingIds, setCrBriefGeneratingIds] = useState<Record<string, boolean>>({});
  const [crLinkSavingIds, setCrLinkSavingIds] = useState<Record<string, boolean>>({});

  const rememberCRDetail = useCallback((det: CodeReviewItem | null | undefined) => {
    if (!det?.id) return;
    const cache = crDetailCacheRef.current;
    if (cache.has(det.id)) cache.delete(det.id);
    cache.set(det.id, det);
    while (cache.size > 16) {
      const oldest = cache.keys().next().value;
      if (oldest === undefined) break;
      cache.delete(oldest);
    }
  }, []);

  const hydrateSelectedCRDetail = useCallback(
    async (reviewId: string, opts?: { showLoading?: boolean }) => {
      const cli = clientRef.current;
      if (!cli || !reviewId) return;
      const seq = ++crDetailReqSeqRef.current;
      if (opts?.showLoading) setLoadingCRDetail(true);
      try {
        const res = await cli.call<{ item?: CodeReviewItem; repoPath?: string }>(
          'mobile.getCodeReview',
          { id: reviewId },
        );
        if (crDetailReqSeqRef.current !== seq || selectedCRIdRef.current !== reviewId) return;
        if (res?.item?.id) {
          const fullItem =
            res.repoPath && !res.item.repoPath ? { ...res.item, repoPath: res.repoPath } : res.item;
          rememberCRDetail(fullItem);
          setSelectedCR(prev => (prev && prev.id === reviewId ? { ...prev, ...fullItem } : fullItem));
          if (fullItem.diffPreview) {
            setCrDiffText(prev => (prev === null ? fullItem.diffPreview || '' : prev));
          }
        }
      } catch {
        // Keep lean preview visible when offline or transient RPC error
      } finally {
        if (crDetailReqSeqRef.current === seq) setLoadingCRDetail(false);
      }
    },
    [rememberCRDetail],
  );

  useEffect(() => {
    selectedCRIdRef.current = selectedCR?.id || null;
  }, [selectedCR?.id]);

  // Keep selectedCR live-synced whenever host pushes fresh lean code review list updates
  // without clobbering hydrated detail fields (files/history/description/changeBrief/findings).
  useEffect(() => {
    const cid = selectedCRIdRef.current;
    const prev = selectedCRRef.current;
    if (!cid || !prev || prev.id !== cid) return;
    const hit = codeReviews.find(x => x.id === cid);
    if (!hit) return;
    const prevFindingsLen = Array.isArray(prev.findings) ? prev.findings.length : 0;
    const hitFindingsLen = Array.isArray(hit.findings) ? hit.findings.length : 0;
    const changed =
      hit.updatedAt !== prev.updatedAt ||
      hit.status !== prev.status ||
      hit.lastReviewedAt !== prev.lastReviewedAt ||
      hit.stage !== prev.stage ||
      hit.progressText !== prev.progressText ||
      hitFindingsLen !== prevFindingsLen;
    if (!changed) return;
    const shouldHydrateFull =
      hit.updatedAt !== prev.updatedAt ||
      hit.status !== prev.status ||
      hit.lastReviewedAt !== prev.lastReviewedAt;
    setSelectedCR(cur => (cur && cur.id === cid ? mergeLeanCodeReviewIntoDetail(cur, hit) : cur));
    if (shouldHydrateFull && connStateRef.current === 'connected') {
      void hydrateSelectedCRDetail(cid);
    }
  }, [codeReviews, hydrateSelectedCRDetail]);

  // Astrolabe Cold-Start Boot Splash state: stays up until local hydration + initial host sync finish
  const [bootVisible, setBootVisible] = useState(true);
  const [bootReady, setBootReady] = useState(false);
  const [bootStatus, setBootStatus] = useState('正在唤醒安全密钥与主题…');
  const bootDoneRef = useRef(false);
  const finishBoot = useCallback((msg: string) => {
    if (bootDoneRef.current) return;
    bootDoneRef.current = true;
    setBootStatus(msg);
    setBootReady(true);
  }, []);

  // Subtle slide-in transition for detail views only (root tab switches are instant 1-frame flips)
  const screenFade = useRef(new Animated.Value(1)).current;
  const screenShift = useRef(new Animated.Value(0)).current;
  useEffect(() => {
    if (!selectedTask && !selectedCR) {
      screenFade.setValue(1);
      screenShift.setValue(0);
      return;
    }
    screenFade.setValue(0.9);
    screenShift.setValue(12);
    Animated.parallel([
      Animated.timing(screenFade, {
        toValue: 1,
        duration: 165,
        easing: Easing.out(Easing.cubic),
        useNativeDriver: true,
      }),
      Animated.spring(screenShift, {
        toValue: 0,
        useNativeDriver: true,
        speed: 38,
        bounciness: 2,
      }),
    ]).start();
  }, [selectedTask?.id, selectedCR?.id]);

  const clientRef = useRef<ConnectClient | null>(null);
  const alertDedupRef = useRef(createAlertDeduplicator());
  const activeHost = hosts.find(h => h.hostId === activeHostId) || hosts[0] || null;
  const resolvedActiveHostId = activeHost?.hostId || '';
  const activeSpaceId = activeHost?.spaceId || '';
  const bootstrapHostId = bootstrap?.hostId || '';
  const bootstrapCodeReviewEnabled = bootstrap ? Boolean(bootstrap.codeReviewEnabled) : null;
  const showSplitTab = featurePrefs.aiSplitEnabled;
  const showCodeReviewTab = Boolean(featurePrefs.codeReviewEnabled && bootstrap?.codeReviewEnabled);
  const splitBadgeActive = useMemo(
    () =>
      splitJobs.some(
        j =>
          j.status === 'queued' ||
          j.status === 'preparing' ||
          j.status === 'analyzing' ||
          j.status === 'applying' ||
          j.status === 'ready',
      ),
    [splitJobs],
  );
  const codeReviewBadgeActive = useMemo(
    () =>
      codeReviews.some(
        x =>
          x.status === 'awaiting_confirm' ||
          x.status === 'draft_saved' ||
          x.status === 'failed',
      ),
    [codeReviews],
  );
  const automationDingTalkSuggestions = useMemo(
    () =>
      Array.from(
        new Set(
          [
            ...(bootstrap?.dingTalkWatchGroups || []),
            ...automations.flatMap(r =>
              (r.callbacks || [])
                .filter(c => c.kind === 'dingtalk' && c.dingTalkTarget)
                .map(c => c.dingTalkTarget!.trim()),
            ),
          ].filter(Boolean),
        ),
      ),
    [bootstrap?.dingTalkWatchGroups, automations],
  );

  useEffect(() => {
    if (!showSplitTab && tab === 'split') {
      setTab('tasks');
    }
  }, [showSplitTab, tab]);

  useEffect(() => {
    if (!showCodeReviewTab && tab === 'codereview') {
      setTab('tasks');
    }
  }, [showCodeReviewTab, tab]);

  // Initial local hydration for instant cold start
  useEffect(() => {
    (async () => {
      try {
        const [id, list, lastId, tp, np, typo, up, fp, mbCfg, outbox] = await Promise.all([
          getOrCreateDeviceIdentity(),
          loadPairedHosts(),
          loadActiveHostId(),
          loadThemePref(),
          loadNotifPrefs(),
          loadTypographyPrefs(),
          loadUpdatePrefs(),
          loadFeaturePrefs(),
          loadOfflineMailboxConfig().catch(() => null),
          loadPendingOutbox().catch(() => []),
        ]);
        setIdentity(id);
        setHosts(list);
        setThemePref(tp);
        setNotifPrefs(np);
        setGlobalTypography(typo);
        setTypography(typo);
        setUpdatePrefs(up);
        setFeaturePrefs(fp);
        setOfflineMailboxConfig(mbCfg);
        setPendingOutboxCount(outbox.length);
        const deepLinkedHost = pushDeepLinkedHostRef.current;
        const chosen =
          (deepLinkedHost && list.find(h => h.hostId === deepLinkedHost)?.hostId) ||
          deepLinkedHost ||
          list.find(h => h.hostId === lastId)?.hostId ||
          list[0]?.hostId ||
          '';
        if (!pushDeepLinkedHostRef.current) {
          setActiveHostId(prev => prev || chosen);
        }
        if (chosen) {
          const cache = await loadHostCache(chosen).catch(() => null);
          if (pushDeepLinkedHostRef.current && pushDeepLinkedHostRef.current !== chosen) {
            return;
          }
          coldStartHydratedHostRef.current = chosen;
          if (cache) {
            if (cache.bootstrap) {
              setBootstrap(cache.bootstrap);
              if (cache.bootstrap.calendarHolidays) {
                setDynamicStatutoryDays(cache.bootstrap.calendarHolidays);
              }
            }
            if (cache.tasks) {
        if (cache.tasks.length > 0) tasksHydratedRef.current = true;
        setTasks(cache.tasks);
      }
            if (cache.codeReviews) setCodeReviews(cache.codeReviews);
            if (cache.automations) setAutomations(cache.automations);
            if (cache.automationRuns) setAutomationRuns(cache.automationRuns);
            setCachedAt(cache.savedAt);
          }
          setBootStatus('正在寻路连接电脑…');
        } else {
          finishBoot('星舵已就绪');
        }
      } catch {
        finishBoot('星舵已就绪');
      }
    })();
  }, [finishBoot]);

  const runUpdateCheck = useCallback(
    async (silent: boolean, ignoredVer?: string) => {
      setCheckingUpdate(true);
      if (!silent) setUpdateError('');
      try {
        const res = await checkMobileUpdate();
        setUpdateInfo(res);
        setUpdateError('');
        if (res.hasUpdate) {
          const ign = ignoredVer ?? updatePrefs.ignoredVersion;
          if (!silent || (ign !== res.latestVersion && !activeModalOpenRef.current)) {
            setUpdateModalOpen(true);
          }
        } else if (!silent) {
          Alert.alert('已是最新版本', `当前已安装最新版 v${res.currentVersion}。`);
        }
      } catch (err) {
        const msg = err instanceof Error ? err.message : String(err);
        if (!silent) {
          setUpdateError(msg);
        }
      } finally {
        setCheckingUpdate(false);
      }
    },
    [updatePrefs.ignoredVersion],
  );

  // Automatic silent update check once boot splash settles (never slows cold start)
  useEffect(() => {
    if (!bootReady || autoCheckedRef.current || !updatePrefs.autoCheck) return;
    autoCheckedRef.current = true;
    const t = setTimeout(() => {
      void runUpdateCheck(true, updatePrefs.ignoredVersion);
    }, 2200);
    return () => clearTimeout(t);
  }, [bootReady, updatePrefs.autoCheck, updatePrefs.ignoredVersion, runUpdateCheck]);

  const refreshAutomationsFromHost = useCallback(
    async (client: ConnectClient, filterRule?: Pick<AutomationRule, 'id' | 'syncKey'> | null) => {
      try {
        const [rulesRes, runsRes, tplsRes] = await Promise.all([
          client.call<AutomationRule[]>('mobile.listAutomations', {}),
          client.call<AutomationRun[]>(
            'mobile.listAutomationRuns',
            buildAutomationRpcPayload(
              'mobile.listAutomationRuns',
              { limit: 80, ...(filterRule?.id ? { automationId: filterRule.id } : {}) },
              filterRule,
            ),
          ),
          client
            .call<AutomationTemplate[]>('mobile.listAutomationTemplates', {})
            .catch(() => [] as AutomationTemplate[]),
        ]);
        const nextRules = Array.isArray(rulesRes) ? rulesRes : [];
        const nextRuns = Array.isArray(runsRes) ? runsRes : [];
        const nextTpls = Array.isArray(tplsRes) ? tplsRes : [];
        setAutomations(nextRules);
        setAutomationRuns(nextRuns);
        if (nextTpls.length > 0) setAutomationTemplates(nextTpls);
        setAutomationsUnsupported(false);
        return { rules: nextRules, runs: nextRuns };
      } catch (err) {
        const msg = err instanceof Error ? err.message : String(err);
        if (/forbidden_rpc|未向移动端开放|未授权/i.test(msg)) {
          setAutomationsUnsupported(true);
        }
        return null;
      }
    },
    [],
  );

  const touchPeerClientIdleTimer = useCallback((hostId: string) => {
    const prev = peerClientIdleTimersRef.current.get(hostId);
    if (prev) clearTimeout(prev);
    const timer = setTimeout(() => {
      peerClientIdleTimersRef.current.delete(hostId);
      const client = peerClientsRef.current.get(hostId);
      if (client) {
        peerClientsRef.current.delete(hostId);
        try {
          client.stop();
        } catch {}
      }
    }, 45_000);
    peerClientIdleTimersRef.current.set(hostId, timer);
  }, []);

  const getOrConnectPeerClient = useCallback(
    async (targetHostId: string): Promise<ConnectClient | null> => {
      const cleanId = String(targetHostId || '').trim();
      if (!cleanId) return clientRef.current;
      if (cleanId.toLowerCase() === String(activeHostId || '').trim().toLowerCase() && clientRef.current) {
        return clientRef.current;
      }
      if (!identity) return null;
      const peerHost = hostsRef.current.find(
        h => String(h.hostId || '').trim().toLowerCase() === cleanId.toLowerCase(),
      );
      if (!peerHost) return null;
      const peerKey = peerHost.hostId;

      let peerClient = peerClientsRef.current.get(peerKey);
      if (!peerClient) {
        peerClient = new ConnectClient({
          host: peerHost,
          devicePub: identity.pub,
          devicePriv: identity.priv,
          devicePubB64: identity.pubB64,
        });
        peerClientsRef.current.set(peerKey, peerClient);
      } else {
        peerClient.updateHost(peerHost);
      }
      try {
        await peerClient.connect({ silent: true });
        touchPeerClientIdleTimer(peerKey);
        return peerClient;
      } catch {
        try {
          peerClient.stop();
        } catch {}
        peerClientsRef.current.delete(peerKey);
        const t = peerClientIdleTimersRef.current.get(peerKey);
        if (t) {
          clearTimeout(t);
          peerClientIdleTimersRef.current.delete(peerKey);
        }
        return null;
      }
    },
    [activeHostId, identity, touchPeerClientIdleTimer],
  );

  const refreshPendingOutboxCount = useCallback(async () => {
    try {
      const items = await loadPendingOutbox();
      setPendingOutboxCount(items.length);
    } catch {}
  }, []);

  const applyTaskScreenResponse = useCallback(
    (
      tid: string,
      res:
        | {
            screen?: string;
            remoteReachable?: boolean;
            remoteError?: string;
            remoteHostName?: string;
          }
        | null
        | undefined,
      options?: { allowEmptyScreen?: boolean; reqStartedAt?: number },
    ) => {
      if (!tid || selectedTaskIdRef.current !== tid || !res) return;
      const snap = typeof getTaskScreenSnapshot === 'function' ? getTaskScreenSnapshot() : null;
      const staleAgainstWs =
        Boolean(options?.reqStartedAt) &&
        typeof lastWsScreenContentAtRef !== 'undefined' &&
        lastWsScreenContentAtRef.current > (options?.reqStartedAt || 0) &&
        snap?.taskId === tid &&
        (snap?.text?.length || 0) > 0;
      if (
        !staleAgainstWs &&
        typeof res.screen === 'string' &&
        (options?.allowEmptyScreen || res.screen.length > 0)
      ) {
        setTaskScreenFull(tid, res.screen, Date.now());
      }
      if (res.remoteReachable === false || Boolean(res.remoteError)) {
        const nextErr = res.remoteError || '';
        const nextHost = res.remoteHostName || selectedTaskRef.current?.ownerHostName || '';
        const cur = taskScreenRemoteNoticeRef.current;
        if (!cur || cur.remoteReachable !== false || cur.remoteError !== nextErr || cur.remoteHostName !== nextHost) {
          setTaskScreenRemoteNotice({
            remoteReachable: false,
            remoteError: nextErr,
            remoteHostName: nextHost,
          });
        }
      } else if (res.remoteReachable === true || typeof res.screen === 'string') {
        if (taskScreenRemoteNoticeRef.current !== null) {
          setTaskScreenRemoteNotice(null);
        }
      }
    },
    [],
  );

  const callSpaceRouted = useCallback(
    async <T = unknown>(
      action: string,
      payload: Record<string, unknown>,
      ctx?: SpaceRouteContext,
      opts?: { idempotent?: boolean; clientRequestId?: string; timeoutMs?: number },
    ): Promise<T> => {
      const enrichedPayload = enrichSpaceRoutedPayload(action, payload, ctx, {
        selectedTask: selectedTaskRef.current,
        tasks: tasksRef.current,
      });
      const decision = spaceRouterRef.current.routeAction(action, ctx);
      const explicitTargetId = String(ctx?.targetHostId || ctx?.task?.targetHostId || '').trim();
      if (action === 'mobile.dispatchTask' && explicitTargetId) {
        if (decision.reason === 'target_host_offline') {
          throw new Error('目标电脑当前离线，请选择其他在线电脑');
        }
        if (decision.hostId && decision.hostId !== activeHostId) {
          const peerClient = await getOrConnectPeerClient(decision.hostId);
          if (!peerClient) {
            throw new Error('目标电脑当前离线，请选择其他在线电脑');
          }
          return peerClient.call<T>(action, enrichedPayload, opts);
        }
      }
      if (
        decision.hostId &&
        decision.hostId !== activeHostId &&
        (decision.routedToOwner || decision.fallbackUsed || decision.kind === 'dispatch')
      ) {
        const peerClient = await getOrConnectPeerClient(decision.hostId);
        if (peerClient) {
          touchPeerClientIdleTimer(decision.hostId);
          return peerClient.call<T>(action, enrichedPayload, opts);
        }
      }
      if (!clientRef.current) {
        throw new Error('尚未连接到桌面端');
      }
      return clientRef.current.call<T>(action, enrichedPayload, opts);
    },
    [activeHostId, getOrConnectPeerClient, touchPeerClientIdleTimer],
  );
  const callSpaceRoutedRef = useRef(callSpaceRouted);
  callSpaceRoutedRef.current = callSpaceRouted;
  const getOrConnectPeerClientRef = useRef(getOrConnectPeerClient);
  getOrConnectPeerClientRef.current = getOrConnectPeerClient;
  const failoverCoordRef = useRef(new SpaceFailoverCoordinator({ cooldownMs: 12_000 }));

  const probeDesktopPeerForFailover = useCallback(
    async (peerHost: PairedHostRecord): Promise<boolean> => {
      if (!identity) return false;
      const probe = new ConnectClient({
        host: peerHost,
        devicePub: identity.pub,
        devicePriv: identity.priv,
        devicePubB64: identity.pubB64,
      });
      let timer: ReturnType<typeof setTimeout> | null = null;
      try {
        await Promise.race([
          probe.connect({ silent: true }),
          new Promise<never>((_, reject) => {
            timer = setTimeout(() => reject(new Error('failover probe timeout')), 5000);
          }),
        ]);
        return true;
      } catch {
        return false;
      } finally {
        if (timer) clearTimeout(timer);
        try {
          probe.stop();
        } catch {}
      }
    },
    [identity],
  );
  const probeDesktopPeerForFailoverRef = useRef(probeDesktopPeerForFailover);
  probeDesktopPeerForFailoverRef.current = probeDesktopPeerForFailover;

  useEffect(() => {
    return () => {
      for (const timer of peerClientIdleTimersRef.current.values()) {
        clearTimeout(timer);
      }
      peerClientIdleTimersRef.current.clear();
      for (const c of peerClientsRef.current.values()) {
        try {
          c.stop();
        } catch {}
      }
      peerClientsRef.current.clear();
    };
  }, [identity]);

  const flushPendingHostCaches = useCallback(() => {
    if (cacheSaveTimerRef.current) {
      clearTimeout(cacheSaveTimerRef.current);
      cacheSaveTimerRef.current = null;
    }
    if (cacheSavePendingMapRef.current.size === 0) return;
    const entries = Array.from(cacheSavePendingMapRef.current.entries());
    cacheSavePendingMapRef.current.clear();
    for (const [hid, patch] of entries) {
      void saveHostCache(hid, patch).catch(() => {});
    }
  }, []);

  const scheduleSaveHostCache = useCallback(
    (hostId: string, data: Parameters<typeof saveHostCache>[1]) => {
      if (!hostId) return;
      const prevPatch = cacheSavePendingMapRef.current.get(hostId);
      cacheSavePendingMapRef.current.set(hostId, prevPatch ? { ...prevPatch, ...data } : { ...data });
      if (cacheSaveTimerRef.current) clearTimeout(cacheSaveTimerRef.current);
      cacheSaveTimerRef.current = setTimeout(() => {
        cacheSaveTimerRef.current = null;
        InteractionManager.runAfterInteractions(() => {
          flushPendingHostCaches();
        });
      }, 1500);
    },
    [flushPendingHostCaches],
  );

  const refreshTasksFromOfflineMailbox = useCallback(
    async (cfgOverride?: OfflineMailboxConfig | null): Promise<boolean> => {
      if (!identity) return false;
      if (cfgOverride === undefined && offlineMailboxInFlightRef.current) {
        return offlineMailboxInFlightRef.current;
      }

      const run = (async (): Promise<boolean> => {
        const mbCfg =
          cfgOverride !== undefined
            ? cfgOverride
            : offlineMailboxConfigRef.current || (await loadOfflineMailboxConfig().catch(() => null));
        const curActiveHost = hostsRef.current.find(h => h.hostId === activeHostId);
        if (
          !mbCfg?.enabled ||
          !mbCfg.epochKeyB64 ||
          (curActiveHost?.spaceId && mbCfg.spaceId && mbCfg.spaceId !== curActiveHost.spaceId)
        ) {
          setOfflineMailboxMode(false);
          return false;
        }
        if (mbCfg !== offlineMailboxConfigRef.current) {
          setOfflineMailboxConfig(mbCfg);
        }
        try {
          const effectiveCfg: OfflineMailboxConfig = {
            ...mbCfg,
            mobileDeviceId: identity ? deriveHostId(identity.pub) : mbCfg.mobileDeviceId,
          };
          const mailbox = new OfflineMailboxClient({
            config: effectiveCfg,
            devicePriv: identity.priv,
            devicePub: identity.pub,
            devicePubB64: identity.pubB64,
          });
          const cursorKey = `${effectiveCfg.spaceId || curActiveHost?.spaceId || activeHostId || 'default'}:${effectiveCfg.epoch}:${effectiveCfg.mailboxKind}`;
          const cursorCache = await loadMailboxCursorCache(cursorKey).catch(() => null);
          const snap = await mailbox.fetchSnapshotTasks({
            cache: cursorCache,
            onCacheUpdate: async nextCache => {
              await saveMailboxCursorCache(cursorKey, nextCache).catch(() => {});
            },
          });
          setOfflineMailboxMode(true);
          if (snap.memberAliases !== undefined) {
            const nextAliases = snap.memberAliases;
            setBootstrap(prev => {
              if (!prev) return prev;
              return {
                ...prev,
                memberAliases: nextAliases,
                ...(prev.syncSpace
                  ? {
                      syncSpace: {
                        ...prev.syncSpace,
                        memberAliases: nextAliases,
                      },
                    }
                  : {}),
              };
            });
          }
          if (snap.tasks.length > 0 || !tasksHydratedRef.current) {
            tasksHydratedRef.current = true;
            setTasks(snap.tasks);
          }
          setCachedAt(Date.now());
          if (activeHostId && snap.tasks.length > 0) {
            scheduleSaveHostCache(activeHostId, { tasks: snap.tasks });
          }
          return true;
        } catch {
          return false;
        }
      })();

      if (cfgOverride === undefined) {
        offlineMailboxInFlightRef.current = run;
        run.finally(() => {
          if (offlineMailboxInFlightRef.current === run) {
            offlineMailboxInFlightRef.current = null;
          }
        });
      }
      return run;
    },
    [identity, activeHostId, scheduleSaveHostCache],
  );

  const refreshAllFromHost = useCallback(
    async (client: ConnectClient, hostId: string) => {
      if (refreshInFlightRef.current) {
        refreshPendingRef.current = true;
        return refreshInFlightRef.current;
      }
      const run = (async () => {
        try {
          const [bs, taskRes] = await Promise.all([
            client.call<MobileBootstrapData>('mobile.bootstrap', {}),
            client.call<{ tasks: MobileTaskSummary[] }>('mobile.listTasks', {}),
          ]);
          setBootstrap(bs);
          if (bs.calendarHolidays) {
            setDynamicStatutoryDays(bs.calendarHolidays);
          }
          if (bs.syncSpace) {
            spaceRouterRef.current.updateSpace(bs.syncSpace, hostId);
            const reconciled = enrichHostsConnectEnabled(
              reconcileSpacePeers(hostsRef.current, bs.syncSpace, hostId),
              bs.syncSpace,
              hostId,
            );
            if (JSON.stringify(reconciled) !== JSON.stringify(hostsRef.current)) {
              hostsRef.current = reconciled;
              setHosts(reconciled);
              void savePairedHosts(reconciled).catch(() => {});
            }
          } else {
            spaceRouterRef.current.updateSpace(null, hostId);
          }
          tasksHydratedRef.current = true;
          setTasks(taskRes.tasks || []);
          let crList: CodeReviewItem[] = [];
          if (bs.codeReviewEnabled) {
            const crRes = await client.call<{ items: CodeReviewItem[] }>('mobile.listCodeReviews', { lean: true });
            crList = crRes.items || [];
            setCodeReviews(crList);
          }
          const [splitRes, autoRes] = await Promise.allSettled([
            client.call<{ jobs?: SplitJobSummary[] | null }>('mobile.listSplitJobs', {}, { timeoutMs: 8_000 }),
            refreshAutomationsFromHost(client),
          ]);
          if (splitRes.status === 'fulfilled' && splitRes.value && 'jobs' in splitRes.value) {
            applySplitJobs(Array.isArray(splitRes.value.jobs) ? splitRes.value.jobs : []);
          }
          const autoData = autoRes.status === 'fulfilled' ? autoRes.value : null;
          setCachedAt(Date.now());
          scheduleSaveHostCache(hostId, {
            bootstrap: bs,
            tasks: taskRes.tasks || [],
            codeReviews: crList,
            ...(autoData ? { automations: autoData.rules, automationRuns: autoData.runs } : {}),
          });
        } catch {
          // Keep cached read-only snapshot visible if host is offline
        } finally {
          refreshInFlightRef.current = null;
          if (refreshPendingRef.current) {
            refreshPendingRef.current = false;
            if (clientRef.current === client) {
              if (refreshDebounceTimerRef.current) clearTimeout(refreshDebounceTimerRef.current);
              refreshDebounceTimerRef.current = setTimeout(() => {
                refreshDebounceTimerRef.current = null;
                if (clientRef.current === client) {
                  void refreshAllFromHost(client, hostId);
                }
              }, 500);
            }
          }
        }
      })();
      refreshInFlightRef.current = run;
      return run;
    },
    [refreshAutomationsFromHost, applySplitJobs, scheduleSaveHostCache],
  );

  const scheduleRefreshAllFromHost = useCallback(
    (client: ConnectClient, hostId: string, delayMs = 650) => {
      if (refreshInFlightRef.current) {
        refreshPendingRef.current = true;
        return;
      }
      if (refreshDebounceTimerRef.current) clearTimeout(refreshDebounceTimerRef.current);
      refreshDebounceTimerRef.current = setTimeout(() => {
        refreshDebounceTimerRef.current = null;
        if (clientRef.current === client) {
          void refreshAllFromHost(client, hostId);
        }
      }, delayMs);
    },
    [refreshAllFromHost],
  );

  // Scoped lightweight WS refreshers (reserve full mobile.bootstrap for connect / reconnect / resync)
  const refreshTasksFromHost = useCallback(
    async (client: ConnectClient, hostId: string) => {
      if (tasksRefreshInFlightRef.current) {
        tasksRefreshPendingRef.current = true;
        return tasksRefreshInFlightRef.current;
      }
      const run = (async () => {
        try {
          const taskRes = await client.call<{ tasks: MobileTaskSummary[] }>('mobile.listTasks', {});
          const nextTasks = taskRes.tasks || [];
          tasksHydratedRef.current = true;
          setTasks(nextTasks);
          setCachedAt(Date.now());
          scheduleSaveHostCache(hostId, { tasks: nextTasks });
          if (featurePrefsRef.current.aiSplitEnabled) {
            void client
              .call<{ jobs?: SplitJobSummary[] | null }>('mobile.listSplitJobs', {})
              .then(res => {
                if (res && 'jobs' in res) applySplitJobs(Array.isArray(res.jobs) ? res.jobs : []);
              })
              .catch(() => {});
          }
        } catch {
          // Keep current state intact on transient RPC error
        } finally {
          tasksRefreshInFlightRef.current = null;
          if (tasksRefreshPendingRef.current) {
            tasksRefreshPendingRef.current = false;
            if (clientRef.current === client) {
              if (tasksRefreshTimerRef.current) clearTimeout(tasksRefreshTimerRef.current);
              tasksRefreshTimerRef.current = setTimeout(() => {
                tasksRefreshTimerRef.current = null;
                if (clientRef.current === client) {
                  void refreshTasksFromHost(client, hostId);
                }
              }, 400);
            }
          }
        }
      })();
      tasksRefreshInFlightRef.current = run;
      return run;
    },
    [applySplitJobs, scheduleSaveHostCache],
  );

  const scheduleRefreshTasksFromHost = useCallback(
    (client: ConnectClient, hostId: string, delayMs = 450) => {
      if (tasksRefreshInFlightRef.current) {
        tasksRefreshPendingRef.current = true;
        return;
      }
      if (tasksRefreshTimerRef.current) clearTimeout(tasksRefreshTimerRef.current);
      tasksRefreshTimerRef.current = setTimeout(() => {
        tasksRefreshTimerRef.current = null;
        if (clientRef.current === client) {
          void refreshTasksFromHost(client, hostId);
        }
      }, delayMs);
    },
    [refreshTasksFromHost],
  );

  const refreshCodeReviewsFromHost = useCallback(
    async (client: ConnectClient, hostId: string) => {
      if (crRefreshInFlightRef.current) {
        crRefreshPendingRef.current = true;
        return crRefreshInFlightRef.current;
      }
      if (bootstrapRef.current?.codeReviewEnabled === false) return;
      const run = (async () => {
        try {
          const crRes = await client.call<{ items: CodeReviewItem[] }>('mobile.listCodeReviews', { lean: true });
          if (clientRef.current !== client) return;
          const crList = crRes.items || [];
          setCodeReviews(crList);
          scheduleSaveHostCache(hostId, { codeReviews: crList });
        } catch {
          // Keep current list intact on transient error
        } finally {
          crRefreshInFlightRef.current = null;
          if (crRefreshPendingRef.current) {
            crRefreshPendingRef.current = false;
            if (clientRef.current === client) {
              if (crRefreshTimerRef.current) clearTimeout(crRefreshTimerRef.current);
              crRefreshTimerRef.current = setTimeout(() => {
                crRefreshTimerRef.current = null;
                if (clientRef.current === client) {
                  void refreshCodeReviewsFromHost(client, hostId);
                }
              }, 700);
            }
          }
        }
      })();
      crRefreshInFlightRef.current = run;
      return run;
    },
    [scheduleSaveHostCache],
  );

  const scheduleRefreshCodeReviewsFromHost = useCallback(
    (client: ConnectClient, hostId: string, delayMs = 900) => {
      if (crRefreshInFlightRef.current) {
        crRefreshPendingRef.current = true;
        return;
      }
      if (crRefreshTimerRef.current) clearTimeout(crRefreshTimerRef.current);
      crRefreshTimerRef.current = setTimeout(() => {
        crRefreshTimerRef.current = null;
        if (clientRef.current !== client) return;
        void refreshCodeReviewsFromHost(client, hostId);
      }, delayMs);
    },
    [refreshCodeReviewsFromHost],
  );

  const refreshAutomationsListFromHost = useCallback(
    async (client: ConnectClient, hostId: string) => {
      if (autoRefreshInFlightRef.current) {
        autoRefreshPendingRef.current = true;
        return autoRefreshInFlightRef.current;
      }
      const run = (async () => {
        try {
          const [rulesRes, runsRes] = await Promise.all([
            client.call<AutomationRule[]>('mobile.listAutomations', {}),
            client.call<AutomationRun[]>(
              'mobile.listAutomationRuns',
              buildAutomationRpcPayload('mobile.listAutomationRuns', { limit: 80 }),
            ),
          ]);
          if (clientRef.current !== client) return;
          const nextRules = Array.isArray(rulesRes) ? rulesRes : [];
          const nextRuns = Array.isArray(runsRes) ? runsRes : [];
          setAutomations(nextRules);
          setAutomationRuns(nextRuns);
          setAutomationsUnsupported(false);
          scheduleSaveHostCache(hostId, { automations: nextRules, automationRuns: nextRuns });
        } catch (err) {
          const msg = err instanceof Error ? err.message : String(err);
          if (/forbidden_rpc|未向移动端开放|未授权/i.test(msg)) {
            setAutomationsUnsupported(true);
          }
        } finally {
          autoRefreshInFlightRef.current = null;
          if (autoRefreshPendingRef.current) {
            autoRefreshPendingRef.current = false;
            if (clientRef.current === client) {
              if (autoRefreshTimerRef.current) clearTimeout(autoRefreshTimerRef.current);
              autoRefreshTimerRef.current = setTimeout(() => {
                autoRefreshTimerRef.current = null;
                if (clientRef.current === client) {
                  void refreshAutomationsListFromHost(client, hostId);
                }
              }, 600);
            }
          }
        }
      })();
      autoRefreshInFlightRef.current = run;
      return run;
    },
    [scheduleSaveHostCache],
  );

  const scheduleRefreshAutomationsFromHost = useCallback(
    (client: ConnectClient, hostId: string, delayMs = 650) => {
      if (autoRefreshInFlightRef.current) {
        autoRefreshPendingRef.current = true;
        return;
      }
      if (autoRefreshTimerRef.current) clearTimeout(autoRefreshTimerRef.current);
      autoRefreshTimerRef.current = setTimeout(() => {
        autoRefreshTimerRef.current = null;
        if (clientRef.current !== client) return;
        void refreshAutomationsListFromHost(client, hostId);
      }, delayMs);
    },
    [refreshAutomationsListFromHost],
  );

  // Connect / reconnect when activeHost or identity changes
  useEffect(() => {
    if (!identity || !activeHost) {
      clientRef.current?.stop();
      clientRef.current = null;
      return;
    }

    let cancelled = false;
    setAutomationsUnsupported(false);
    crDetailCacheRef.current.clear();
    if (coldStartHydratedHostRef.current === activeHost.hostId) {
      coldStartHydratedHostRef.current = '';
    } else {
      loadHostCache(activeHost.hostId).then(cache => {
        if (cancelled || !cache) return;
        if (cache.bootstrap) {
          setBootstrap(cache.bootstrap);
          if (cache.bootstrap.calendarHolidays) {
            setDynamicStatutoryDays(cache.bootstrap.calendarHolidays);
          }
        }
        if (cache.tasks) {
          if (cache.tasks.length > 0) tasksHydratedRef.current = true;
          setTasks(cache.tasks);
        }
        if (cache.codeReviews) setCodeReviews(cache.codeReviews);
        if (cache.automations) setAutomations(cache.automations);
        if (cache.automationRuns) setAutomationRuns(cache.automationRuns);
        setCachedAt(cache.savedAt);
      });
    }

    const client = new ConnectClient({
      host: activeHost,
      devicePub: identity.pub,
      devicePriv: identity.priv,
      devicePubB64: identity.pubB64,
      onStatusChange: s => {
        if (!cancelled) setConn(s);
      },
      onRoutesUpdated: routes => {
        const latestHost = hostsRef.current.find(h => h.hostId === activeHost.hostId) || activeHost;
        void upsertPairedHost({ ...latestHost, lastRoutes: routes, lastConnectedAt: Date.now() }).then(setHosts);
      },
      onRevoked: () => {
        if (cancelled) return;
        Alert.alert('设备授权已吊销', `电脑「${activeHost.hostName}」已移除本机授权，请重新扫码配对。`);
        void removePairedHost(activeHost.hostId).then(next => {
          const nextId = next[0]?.hostId || '';
          setHosts(next);
          setActiveHostId(nextId);
          void saveActiveHostId(nextId);
        });
      },
      onEvent: ev => {
        if (cancelled) return;
        const scheduleDetailRefresh = (tid: string) => {
          if (!tid || detailRefreshTimerRef.current) return;
          detailRefreshTimerRef.current = setTimeout(() => {
            detailRefreshTimerRef.current = null;
            if (cancelled || selectedTaskIdRef.current !== tid) return;
            const curSel = selectedTaskRef.current;
            const ownerHostId = selectedTaskOwnerHostIdRef.current || curSel?.ownerHostId || undefined;
            void callSpaceRoutedRef
              .current<{ task?: MobileTaskDetail } | MobileTaskDetail>(
                'mobile.getTaskDetail',
                {
                  taskId: tid,
                  ...(curSel?.syncKey ? { syncKey: curSel.syncKey } : {}),
                },
                {
                  task: curSel,
                  ownerHostId,
                },
              )
              .then(res => {
                if (cancelled || selectedTaskIdRef.current !== tid) return;
                const det = (res as { task?: MobileTaskDetail })?.task || (res as MobileTaskDetail);
                const latestSel = selectedTaskRef.current;
                if (isMatchingTaskDetail(det, { id: tid, syncKey: latestSel?.syncKey })) {
                  setSelectedTask(alignTaskDetailToLocalId(det, tid, latestSel?.syncKey));
                }
              })
              .catch(() => {});
          }, 550);
        };

        if (ev.event === 'split:changed') {
          const sp = ev.payload as { jobs?: SplitJobSummary[] | null } | undefined;
          if (sp && 'jobs' in sp) {
            applySplitJobs(Array.isArray(sp.jobs) ? sp.jobs : []);
          } else {
            void client
              .call<{ jobs?: SplitJobSummary[] | null }>('mobile.listSplitJobs', {})
              .then(res => {
                if (!cancelled && res && 'jobs' in res) {
                  applySplitJobs(Array.isArray(res.jobs) ? res.jobs : []);
                }
              })
              .catch(() => {});
          }
          return;
        }

        if (ev.event === 'connect:test_notify') {
          const p = (ev.payload || {}) as { title?: string; message?: string };
          void triggerLocalAlertNotification({
            title: p.title || '星舵 · 测试通知',
            body: p.message || '电脑端到手机端通知弹窗已连通',
            prefs: notifPrefsRef.current,
            urgent: true,
            ignoreDnd: true,
          });
          return;
        }

        if (ev.event === 'chat:changed') {
          clearChatStream();
          if (chatOpenRef.current) {
            setChatEventTick(t => t + 1);
          }
          return;
        }
        if (ev.event === 'chat:stream') {
          const p = (ev.payload || {}) as { sessionId?: string; text?: string; engine?: string };
          if (p.sessionId) {
            pushChatStreamFrame({
              sessionId: p.sessionId,
              text: String(p.text || ''),
              engine: p.engine,
            });
          }
          return;
        }

        if (ev.event === 'sync:status') {
          scheduleRefreshAllFromHost(client, activeHost.hostId, 250);
          return;
        }

        if (
          ev.type === 'resync_required' ||
          ev.event === 'state:changed' ||
          ev.event === 'codereview:changed' ||
          ev.event === 'automation:changed' ||
          ev.event === 'checkpoint:new' ||
          ev.event === 'task:done' ||
          ev.event === 'task:failed' ||
          ev.event === 'tasks:incoming'
        ) {
          if (ev.type === 'resync_required') {
            scheduleRefreshAllFromHost(client, activeHost.hostId, 200);
            if (selectedTaskIdRef.current) {
              scheduleDetailRefresh(selectedTaskIdRef.current);
            }
          } else if (ev.event === 'codereview:changed') {
            scheduleRefreshCodeReviewsFromHost(
              client,
              activeHost.hostId,
              selectedCRIdRef.current || tabRef.current === 'codereview' ? 500 : 1200,
            );
          } else if (ev.event === 'automation:changed') {
            scheduleRefreshAutomationsFromHost(client, activeHost.hostId, 650);
          } else {
            scheduleRefreshTasksFromHost(client, activeHost.hostId, 450);
            if (selectedTaskIdRef.current) {
              scheduleDetailRefresh(selectedTaskIdRef.current);
            }
          }
          // Fire immediate native local notification with rich scenario title & body (respects user prefs & DND)
          const np = notifPrefsRef.current;
          const trimSnippet = (s?: string, max = 90) => {
            const clean = String(s || '')
              .replace(/```[\s\S]*?```/g, ' ')
              .replace(/[#*_`>]+/g, ' ')
              .replace(/\s+/g, ' ')
              .trim();
            if (!clean) return '';
            return clean.length > max ? `${clean.slice(0, max)}…` : clean;
          };
          const p = (ev.payload || {}) as {
            alertId?: string;
            syncKey?: string;
            spaceId?: string;
            originHostId?: string;
            originHostName?: string;
            taskId?: string;
            id?: string;
            title?: string;
            message?: string;
            station?: string;
            highRisk?: boolean;
            tasks?: Array<{
              id?: string;
              syncKey?: string;
              title?: string;
              source?: string;
              sourceRequester?: string;
              sourceChannel?: string;
              sourceProject?: string;
            }>;
          };
          const tid = String(p.taskId || p.id || '').trim();
          const payloadSyncKey = String(p.syncKey || '').trim();
          const payloadSpaceId = String(p.spaceId || activeHost.spaceId || '').trim();
          const alertId = String(p.alertId || '').trim();
          const originHostId = String(p.originHostId || '').trim();
          const originHostName = String(p.originHostName || '').trim();
          const originOpts = {
            activeHostId: activeHost.hostId,
            originHostId,
            originHostName,
          };
          const targetHostId =
            originHostId && hostsRef.current.some(h => h.hostId === originHostId)
              ? originHostId
              : activeHost.hostId;
          const buildAlertData = (
            targetType: 'task' | 'codereview',
            targetId?: string,
            syncKey?: string,
          ): PushDeepLinkTarget | undefined => {
            const cleanId = String(targetId || '').trim();
            const cleanSyncKey = String(syncKey || '').trim();
            if (!cleanId && !cleanSyncKey) return undefined;
            return {
              hostId: targetHostId,
              targetType,
              targetId: cleanId,
              ...(payloadSpaceId ? { spaceId: payloadSpaceId } : {}),
              ...(cleanSyncKey ? { syncKey: cleanSyncKey } : {}),
            };
          };
          const shortTitle = trimSnippet(p.title, 26);
          const detailMsg = trimSnippet(p.message, 96);
          const stationTag = (p.station || '').trim();
          if (ev.event === 'checkpoint:new' && np.notifyCheckpoint) {
            if (
              alertDedupRef.current.shouldNotify({
                alertId,
                event: ev.event,
                syncKey: payloadSyncKey,
                taskId: tid,
                title: p.title,
              })
            ) {
              const pfx = p.highRisk ? '高风险审批' : '等待回复';
              const bodyTxt = detailMsg
                ? (stationTag ? `${stationTag}：${detailMsg}` : detailMsg)
                : (stationTag ? `${stationTag} 需要你确认后继续执行` : '需要你确认后继续执行，点击查看');
              void triggerLocalAlertNotification({
                title: shortTitle ? `${pfx} · ${shortTitle}` : `星舵 · ${pfx}`,
                body: formatAlertBodyWithOriginHost(bodyTxt, originOpts),
                prefs: np,
                urgent: true,
                data: buildAlertData('task', tid, payloadSyncKey),
              });
            }
          } else if (ev.event === 'task:done' && np.notifyDone) {
            if (
              alertDedupRef.current.shouldNotify({
                alertId,
                event: ev.event,
                syncKey: payloadSyncKey,
                taskId: tid,
                title: p.title,
              })
            ) {
              const bodyTxt = detailMsg && detailMsg !== '任务已完成' && detailMsg !== '已完成'
                ? (stationTag ? `${stationTag} 已完成：${detailMsg}` : detailMsg)
                : (stationTag ? `${stationTag} 已完成，点击查看结果并验收` : '任务已执行完成，点击查看结果并验收');
              void triggerLocalAlertNotification({
                title: shortTitle ? `待验收 · ${shortTitle}` : '星舵 · 任务待验收',
                body: formatAlertBodyWithOriginHost(bodyTxt, originOpts),
                prefs: np,
                data: buildAlertData('task', tid, payloadSyncKey),
              });
            }
          } else if (ev.event === 'task:failed' && np.notifyDone) {
            if (
              alertDedupRef.current.shouldNotify({
                alertId,
                event: ev.event,
                syncKey: payloadSyncKey,
                taskId: tid,
                title: p.title,
              })
            ) {
              const bodyTxt = detailMsg
                ? (stationTag ? `${stationTag} 异常中断：${detailMsg}` : `异常中断：${detailMsg}`)
                : (stationTag ? `${stationTag} 执行异常中断，点击查看原因` : '任务执行异常中断，点击查看原因');
              void triggerLocalAlertNotification({
                title: shortTitle ? `执行异常 · ${shortTitle}` : '星舵 · 任务执行异常',
                body: formatAlertBodyWithOriginHost(bodyTxt, originOpts),
                prefs: np,
                urgent: true,
                data: buildAlertData('task', tid, payloadSyncKey),
              });
            }
          } else if (ev.event === 'tasks:incoming' && np.notifyDone && Array.isArray(p.tasks) && p.tasks.length > 0) {
            const incTasks = p.tasks;
            if (incTasks.length === 1) {
              const t0 = incTasks[0];
              const t0Id = String(t0.id || tid || '').trim();
              const t0SyncKey = String(t0.syncKey || payloadSyncKey || '').trim();
              if (
                alertDedupRef.current.shouldNotify({
                  alertId,
                  event: ev.event,
                  syncKey: t0SyncKey,
                  taskId: t0Id,
                  title: t0.title || p.title,
                })
              ) {
                const srcLbl =
                  t0.source === 'dingtalk_dida' ? '钉钉新待办'
                    : t0.source === 'yunxiao' ? '云效新任务'
                      : t0.source === 'dida365' ? '滴答新待办' : '新待办';
                const tName = trimSnippet(t0.title, 24);
                const metaParts = [t0.sourceRequester, t0.sourceChannel || t0.sourceProject].filter(Boolean);
                const bodyTxt = metaParts.length
                  ? `${metaParts.join(' · ')} 发来新待办，点击查看`
                  : '收到一条新待办，点击查看详情';
                void triggerLocalAlertNotification({
                  title: tName ? `${srcLbl} · ${tName}` : srcLbl,
                  body: formatAlertBodyWithOriginHost(bodyTxt, originOpts),
                  prefs: np,
                  data: buildAlertData('task', t0Id, t0SyncKey),
                });
              }
            } else {
              const names = incTasks.slice(0, 3).map(t => `「${trimSnippet(t.title, 18) || '未命名'}」`).join('、');
              const firstTask = incTasks[0];
              const firstId = String(firstTask?.id || tid || '').trim();
              const firstSyncKey = String(firstTask?.syncKey || payloadSyncKey || '').trim();
              if (
                alertDedupRef.current.shouldNotify({
                  alertId,
                  event: ev.event,
                  syncKey: firstSyncKey,
                  taskId: firstId,
                  title: names,
                })
              ) {
                const bodyTxt = incTasks.length > 3 ? `${names} 等 ${incTasks.length} 条` : names;
                void triggerLocalAlertNotification({
                  title: `收到 ${incTasks.length} 条新待办`,
                  body: formatAlertBodyWithOriginHost(bodyTxt, originOpts),
                  prefs: np,
                  data: buildAlertData('task', firstId, firstSyncKey),
                });
              }
            }
          } else if (
            ev.event === 'codereview:changed' &&
            np.notifyCodeReview &&
            featurePrefsRef.current.codeReviewEnabled &&
            bootstrapRef.current?.codeReviewEnabled &&
            p.title
          ) {
            if (
              alertDedupRef.current.shouldNotify({
                alertId,
                event: ev.event,
                syncKey: payloadSyncKey,
                taskId: tid,
                title: p.title,
              })
            ) {
              const bodyTxt = detailMsg || '云效 MR 评审已完成，点击查看意见';
              void triggerLocalAlertNotification({
                title: shortTitle ? `代码评审 · ${shortTitle}` : '代码评审待确认',
                body: formatAlertBodyWithOriginHost(bodyTxt, originOpts),
                prefs: np,
                data: buildAlertData('codereview', tid, payloadSyncKey),
              });
            }
          }
        }

        if (ev.event === 'task:step') {
          const p = ev.payload as
            | {
                taskId?: string;
                id?: number;
                ts?: string;
                kind?: string;
                title?: string;
                diff?: string;
                raw?: string;
              }
            | undefined;
          const curTid = selectedTaskIdRef.current;
          if (curTid && (!p?.taskId || p.taskId === curTid)) {
            if (p && (p.title || p.raw || p.diff)) {
              const incoming: TaskStep = {
                id: typeof p.id === 'number' ? p.id : undefined,
                ts: typeof p.ts === 'string' && p.ts ? p.ts : undefined,
                kind: String(p.kind || 'STEP'),
                title: String(p.title || ''),
                diff: typeof p.diff === 'string' ? p.diff : undefined,
                raw: typeof p.raw === 'string' ? p.raw : undefined,
              };
              setSelectedTask(prev => {
                if (!prev || prev.id !== curTid) return prev;
                const curSteps = Array.isArray(prev.steps) ? prev.steps : [];
                if (incoming.id && incoming.id > 0 && curSteps.some(s => s.id === incoming.id)) {
                  return prev;
                }
                // Replace matching optimistic USER bubble if present
                const isUserIncoming = incoming.kind.toLowerCase() === 'user';
                if (isUserIncoming) {
                  const optIdx = curSteps.findIndex(
                    s =>
                      typeof s.id === 'number' &&
                      s.id < 0 &&
                      String(s.kind || '').toLowerCase() === 'user' &&
                      String(s.title || '').trim() === incoming.title.trim(),
                  );
                  if (optIdx >= 0) {
                    const nextSteps = [...curSteps];
                    nextSteps[optIdx] = incoming;
                    return { ...prev, steps: nextSteps };
                  }
                }
                return { ...prev, steps: [...curSteps, incoming] };
              });
            } else {
              scheduleDetailRefresh(curTid);
            }
          }
        }

        if (ev.event === 'task:screen') {
          const p = ev.payload as
            | {
                taskId?: string;
                screen?: string;
                delta?: boolean;
                keepLines?: number;
                tail?: string;
                dockOnly?: boolean;
                dockScreen?: string;
              }
            | undefined;
          const curTid = selectedTaskIdRef.current;
          if (!curTid || p?.taskId !== curTid) return;

          const now = Date.now();
          const accepted = pushTaskScreenPacket(curTid, p, { now });
          if (accepted) {
            const snap = getTaskScreenSnapshot();
            const hasContentForTask = snap.taskId === curTid && snap.text.length > 0;
            if (!p?.dockOnly) {
              lastWsScreenAtRef.current = now;
              lastWsScreenContentAtRef.current = now;
              if (taskScreenRemoteNoticeRef.current !== null) {
                setTaskScreenRemoteNotice(null);
              }
            } else if (hasContentForTask) {
              // Only let dockOnly heartbeats defer the 2.5s fallback when we already have
              // non-empty screen text for this task; never silence fallback on an empty screen.
              lastWsScreenAtRef.current = now;
            }
          }
        }
      },
    });
    clientRef.current = client;

    // Safety timeout so offline desktop never blocks cold-start splash indefinitely
    const bootGuardTimer = !bootDoneRef.current
      ? setTimeout(() => {
          finishBoot('电脑暂未在线，已加载本地缓存');
        }, 3800)
      : null;

    client
      .connect()
      .then(async () => {
        if (cancelled) return;
        // Mark this host/space connected-drain key before draining so the `[conn.state]` effect
        // does not trigger a duplicate back-to-back drain + 7-RPC full refresh storm on cold start.
        lastConnectedDrainKeyRef.current = `${activeHost.hostId}|${activeHost.spaceId || ''}`;
        setOfflineMailboxMode(false);
        if (!bootDoneRef.current) setBootStatus('正在同步工位与最新任务…');
        // Drain any offline widget completions / quick-adds & pendingOutbox BEFORE fetching fresh tasks so state never reverts.
        const defSt = bootstrapRef.current?.stations?.find(s => s.ready)?.id;
        await Promise.all([
          drainWidgetAndOfflineQueues(client, defSt, undefined, undefined, {
            activeHostId: activeHost.hostId,
            getOrConnectPeerClient: getOrConnectPeerClientRef.current,
            onDispatchError: async ({ taskId, syncKey, stationId, targetHostId, clientRequestId }) => {
              await enqueuePendingOutbox({
                clientRequestId,
                action: 'mobile.dispatchTask',
                syncKey: syncKey || undefined,
                payload: {
                  ...(taskId ? { taskId } : {}),
                  ...(syncKey ? { syncKey } : {}),
                  stationId,
                  ...(targetHostId ? { targetHostId } : {}),
                },
                spaceId: activeHost.spaceId,
                createdAt: Date.now(),
              });
            },
          }).catch(() => {}),
          drainPendingOutbox(client, {
            load: loadPendingOutbox,
            remove: removePendingOutbox,
            enqueue: enqueuePendingOutbox,
            spaceId: activeHost.spaceId,
            defaultStationId: defSt,
            activeHostId: activeHost.hostId,
            getOrConnectPeerClient: getOrConnectPeerClientRef.current,
          }).catch(() => {}),
        ]);
        void refreshPendingOutboxCount();
        await refreshAllFromHost(client, activeHost.hostId);
        finishBoot('星舵已就绪');
        await registerPushTokenWithHost(client, notifPrefsRef.current).catch(() => {});
      })
      .catch(async () => {
        if (!cancelled) {
          let mailboxOk = false;
          const failoverRes = await failoverCoordRef.current
            .handleOffline({
              hosts: hostsRef.current,
              activeHostId: activeHost.hostId,
              probeHost: probeDesktopPeerForFailoverRef.current,
              onSwitchHost: switchedHostId => {
                setActiveHostId(switchedHostId);
                void saveActiveHostId(switchedHostId);
              },
              onAllOffline: async () => {
                mailboxOk = await refreshTasksFromOfflineMailbox().catch(() => false);
              },
              isCancelled: () => cancelled,
            })
            .catch(() => null);
          if (!cancelled && !failoverRes?.switchedToHostId) {
            finishBoot(
              mailboxOk
                ? '已切入离线盲信箱只读快照'
                : '电脑暂未在线，已加载本地缓存',
            );
          }
        }
      });

    return () => {
      cancelled = true;
      if (bootGuardTimer) clearTimeout(bootGuardTimer);
      if (detailRefreshTimerRef.current) {
        clearTimeout(detailRefreshTimerRef.current);
        detailRefreshTimerRef.current = null;
      }
      if (refreshDebounceTimerRef.current) {
        clearTimeout(refreshDebounceTimerRef.current);
        refreshDebounceTimerRef.current = null;
      }
      if (tasksRefreshTimerRef.current) {
        clearTimeout(tasksRefreshTimerRef.current);
        tasksRefreshTimerRef.current = null;
      }
      if (crRefreshTimerRef.current) {
        clearTimeout(crRefreshTimerRef.current);
        crRefreshTimerRef.current = null;
      }
      if (autoRefreshTimerRef.current) {
        clearTimeout(autoRefreshTimerRef.current);
        autoRefreshTimerRef.current = null;
      }
      cancelTaskScreenFlush();
      cancelChatStreamFlush();
      flushPendingHostCaches();
      client.stop();
    };
  }, [identity, activeHost?.hostId, activeHost?.relayUrl, flushPendingHostCaches]);

  // Foreground resume -> verify live probe/reconnect before flushing Android widget & offline queues
  useEffect(() => {
    let resumeGen = 0;
    const sub = AppState.addEventListener('change', state => {
      if (state === 'background' || state === 'inactive') {
        flushPendingHostCaches();
        return;
      }
      if (state === 'active') {
        const cli = clientRef.current;
        if (!cli) return;
        const myGen = ++resumeGen;
        const guardMs = 6_000;
        let guardTimer: ReturnType<typeof setTimeout> | null = null;
        const guardPromise = new Promise<boolean>(resolve => {
          guardTimer = setTimeout(() => resolve(false), guardMs);
        });
        void Promise.race([
          cli.onForegroundResume().catch(() => false),
          guardPromise,
        ])
          .finally(() => {
            if (guardTimer) clearTimeout(guardTimer);
          })
          .then(live => {
            if (
              !live ||
              myGen !== resumeGen ||
              clientRef.current !== cli ||
              cli.getStatus().state !== 'connected'
            ) {
              return;
            }
            const curHostId = activeHostIdRef.current || resolvedActiveHostId;
            const latestHost =
              hostsRef.current.find(h => h.hostId === curHostId) || hostsRef.current[0] || null;
            const hostId = latestHost?.hostId || resolvedActiveHostId || undefined;
            const spaceId = latestHost?.spaceId || activeSpaceId || undefined;
            const defStation = bootstrapRef.current?.stations?.find(s => s.ready)?.id;
            return Promise.all([
              drainWidgetAndOfflineQueues(cli, defStation, undefined, undefined, {
                activeHostId: hostId,
                getOrConnectPeerClient: getOrConnectPeerClientRef.current,
                onDispatchError: async ({ taskId, syncKey, stationId, targetHostId, clientRequestId }) => {
                  await enqueuePendingOutbox({
                    clientRequestId,
                    action: 'mobile.dispatchTask',
                    syncKey: syncKey || undefined,
                    payload: {
                      ...(taskId ? { taskId } : {}),
                      ...(syncKey ? { syncKey } : {}),
                      stationId,
                      ...(targetHostId ? { targetHostId } : {}),
                    },
                    spaceId,
                    createdAt: Date.now(),
                  });
                },
              }),
              drainPendingOutbox(cli, {
                load: loadPendingOutbox,
                remove: removePendingOutbox,
                enqueue: enqueuePendingOutbox,
                spaceId,
                defaultStationId: defStation,
                activeHostId: hostId,
                getOrConnectPeerClient: getOrConnectPeerClientRef.current,
              }),
            ]).then(([res, outboxRes]) => {
              if (myGen !== resumeGen || clientRef.current !== cli) return;
              setPendingOutboxCount(outboxRes.remaining);
              if (
                (res.syncedCompletions > 0 || res.syncedCreates > 0 || res.syncedActions > 0 || outboxRes.drained > 0) &&
                hostId &&
                clientRef.current === cli
              ) {
                scheduleRefreshAllFromHost(cli, hostId, 120);
              }
            });
          })
          .catch(() => {});
      }
    });
    return () => {
      resumeGen++;
      sub.remove();
    };
  }, [resolvedActiveHostId, activeSpaceId, scheduleRefreshAllFromHost, flushPendingHostCaches]);

  const tasksRef = useRef<MobileTaskSummary[]>([]);
  tasksRef.current = tasks;
  const connStateRef = useRef(conn.state);
  const prevConnStateForSyncRef = useRef<ConnectionSnapshot['state']>(conn.state);
  const lastConnectedDrainKeyRef = useRef<string>('');
  connStateRef.current = conn.state;
  const openTaskDetailRef = useRef<(task: MobileTaskSummary) => Promise<void>>(async () => {});
  const initialUrlHandledRef = useRef(false);
  const pendingDeepLinkTaskIdRef = useRef<string>('');
  const pendingDeepLinkSyncKeyRef = useRef<string>('');
  const pendingDeepLinkCRIdRef = useRef<string | null>(null);
  const pendingDeepLinkCRHostIdRef = useRef<string>('');
  const tasksHydratedRef = useRef(false);

  const handleManualReconnect = useCallback(() => {
    const cli = clientRef.current;
    const hostId = activeHost?.hostId;
    if (!cli) return;
    void cli
      .connect({ force: true })
      .then(() => {
        if (hostId && clientRef.current === cli) {
          scheduleRefreshAllFromHost(cli, hostId, 120);
        }
      })
      .catch(() => {});
  }, [activeHost?.hostId, scheduleRefreshAllFromHost]);

  const resolveTaskById = useCallback((taskId?: unknown) => {
    const tid = typeof taskId === 'string' ? taskId.trim() : '';
    if (!tid) return null;
    if (selectedTaskRef.current?.id === tid) return selectedTaskRef.current;
    return tasksRef.current.find(t => t.id === tid) || null;
  }, []);

  const callPreviewRpc = useCallback(
    async <T = unknown,>(
      action: string,
      payload: Record<string, unknown> = {},
      opts?: { idempotent?: boolean; timeoutMs?: number },
    ): Promise<T> => {
      const matchedTask = resolveTaskById(payload?.taskId);
      return callSpaceRouted<T>(action, payload, matchedTask ? { task: matchedTask } : undefined, opts);
    },
    [callSpaceRouted, resolveTaskById],
  );

  // Keep Android home screen widget synchronized (debounced & deferred after UI interactions)
  useEffect(() => {
    if (!tasksHydratedRef.current && tasks.length === 0) return;
    let cancelled = false;
    let interactionHandle: ReturnType<typeof InteractionManager.runAfterInteractions> | null = null;
    const t = setTimeout(() => {
      interactionHandle = InteractionManager.runAfterInteractions(() => {
        if (cancelled) return;
        void syncTasksToHomeWidget(tasks, bootstrap?.stations, {
          online: conn.state === 'connected',
          callPreviewRpc,
          holidays: bootstrap?.calendarHolidays || getDynamicStatutoryDays(),
          peers: bootstrap?.syncSpace?.peers,
          memberAliases: bootstrap?.syncSpace?.memberAliases || bootstrap?.memberAliases,
        });
      });
    }, 650);
    return () => {
      cancelled = true;
      clearTimeout(t);
      interactionHandle?.cancel?.();
    };
  }, [
    tasks,
    bootstrap?.stations,
    bootstrap?.calendarHolidays,
    bootstrap?.syncSpace?.peers,
    bootstrap?.syncSpace?.memberAliases,
    bootstrap?.memberAliases,
    conn.state,
    callPreviewRpc,
  ]);

  // Keep local due-date reminders synchronized (debounced 1000ms) and immediately resolve pending deep links
  useEffect(() => {
    if (!tasksHydratedRef.current && tasks.length === 0) return;
    // Resolve cold-start or deferred push deep link (targetId first, then cross-host syncKey)
    const pendingId = pendingDeepLinkTaskIdRef.current;
    const pendingSyncKey = pendingDeepLinkSyncKeyRef.current;
    if (pendingId || pendingSyncKey) {
      const hit = findTaskForDeepLink(tasks, { targetId: pendingId, syncKey: pendingSyncKey });
      if (hit) {
        pendingDeepLinkTaskIdRef.current = '';
        pendingDeepLinkSyncKeyRef.current = '';
        void openTaskDetailRef.current(hit);
      }
    }
    const t = setTimeout(() => {
      void syncLocalDueReminders(tasks, activeHostId);
    }, 1000);
    return () => clearTimeout(t);
  }, [tasks, activeHostId]);

  // Drain offline widget completions & offline quick-adds whenever desktop host connects
  useEffect(() => {
    const prevState = prevConnStateForSyncRef.current;
    prevConnStateForSyncRef.current = conn.state;
    if (conn.state !== 'connected') {
      lastConnectedDrainKeyRef.current = '';
      return;
    }
    const client = clientRef.current;
    const latestHost =
      hostsRef.current.find(h => h.hostId === (resolvedActiveHostId || activeHostIdRef.current)) ||
      hostsRef.current[0] ||
      null;
    const hostId = latestHost?.hostId || resolvedActiveHostId;
    if (!client || !hostId) return;
    if (typeof client.getStatus === 'function' && client.getStatus().state !== 'connected') {
      lastConnectedDrainKeyRef.current = '';
      return;
    }
    const spaceId = latestHost?.spaceId || activeSpaceId || undefined;
    const drainKey = `${hostId}|${spaceId || ''}`;
    if (lastConnectedDrainKeyRef.current === drainKey) return;
    lastConnectedDrainKeyRef.current = drainKey;

    setOfflineMailboxMode(false);
    const defStation = bootstrapRef.current?.stations?.find(s => s.ready)?.id;
    let cancelled = false;
    void Promise.all([
      drainWidgetAndOfflineQueues(client, defStation, undefined, undefined, {
        activeHostId: hostId,
        getOrConnectPeerClient: getOrConnectPeerClientRef.current,
        onDispatchError: async ({ taskId, syncKey, stationId, targetHostId, clientRequestId }) => {
          await enqueuePendingOutbox({
            clientRequestId,
            action: 'mobile.dispatchTask',
            syncKey: syncKey || undefined,
            payload: {
              ...(taskId ? { taskId } : {}),
              ...(syncKey ? { syncKey } : {}),
              stationId,
              ...(targetHostId ? { targetHostId } : {}),
            },
            spaceId,
            createdAt: Date.now(),
          });
        },
      }),
      drainPendingOutbox(client, {
        load: loadPendingOutbox,
        remove: removePendingOutbox,
        enqueue: enqueuePendingOutbox,
        spaceId,
        defaultStationId: defStation,
        activeHostId: hostId,
        getOrConnectPeerClient: getOrConnectPeerClientRef.current,
      }),
    ]).then(([res, outboxRes]) => {
      if (cancelled) return;
      setPendingOutboxCount(outboxRes.remaining);
      if (
        res.syncedCompletions > 0 ||
        res.syncedCreates > 0 ||
        res.syncedActions > 0 ||
        outboxRes.drained > 0 ||
        prevState !== 'connected'
      ) {
        scheduleRefreshAllFromHost(client, hostId, 150);
      }
    });
    const pendingId = pendingDeepLinkTaskIdRef.current;
    const pendingSyncKey = pendingDeepLinkSyncKeyRef.current;
    if (pendingId || pendingSyncKey) {
      const hit = findTaskForDeepLink(tasksRef.current, { targetId: pendingId, syncKey: pendingSyncKey });
      if (hit) {
        pendingDeepLinkTaskIdRef.current = '';
        pendingDeepLinkSyncKeyRef.current = '';
        void openTaskDetailRef.current(hit);
      } else if (pendingId) {
        void client
          .call<{ task?: MobileTaskDetail } | MobileTaskDetail>('mobile.getTaskDetail', { taskId: pendingId })
          .then(res => {
            if (cancelled) return;
            const det = (res as { task?: MobileTaskDetail })?.task || (res as MobileTaskDetail);
            if (det?.id && (!pendingSyncKey || !det.syncKey || det.syncKey === pendingSyncKey)) {
              pendingDeepLinkTaskIdRef.current = '';
              pendingDeepLinkSyncKeyRef.current = '';
              openFetchedRemoteTaskDetailRef.current(det);
            }
          })
          .catch(() => {});
      }
    }
    return () => {
      cancelled = true;
    };
  }, [conn.state, resolvedActiveHostId, activeSpaceId, scheduleRefreshAllFromHost]);

  // Resolve deferred CodeReview push deep-links once target host is connected & bootstrap hydrated
  useEffect(() => {
    const pendingCRId = pendingDeepLinkCRIdRef.current;
    if (!pendingCRId) return;
    if (conn.state !== 'connected' || !clientRef.current) return;
    const client = clientRef.current;
    if (typeof client.getStatus === 'function' && client.getStatus().state !== 'connected') return;
    const expectedHostId = pendingDeepLinkCRHostIdRef.current;
    if (expectedHostId && expectedHostId !== resolvedActiveHostId) return;
    if (bootstrapCodeReviewEnabled === null) return;
    if (bootstrapHostId && resolvedActiveHostId && bootstrapHostId !== resolvedActiveHostId) return;

    pendingDeepLinkCRIdRef.current = null;
    pendingDeepLinkCRHostIdRef.current = '';

    if (!bootstrapCodeReviewEnabled || !featurePrefs.codeReviewEnabled) {
      return;
    }

    setSelectedTask(null);
    setTab('codereview');
    let cancelled = false;
    void client
      .call<{ item?: CodeReviewItem; repoPath?: string }>('mobile.getCodeReview', { id: pendingCRId })
      .then(res => {
        if (cancelled || clientRef.current !== client) return;
        if (res?.item?.id) {
          setCrDiffText(res.item.diffPreview || null);
          setCrDiffError('');
          setSelectedCR(
            res.repoPath && !res.item.repoPath ? { ...res.item, repoPath: res.repoPath } : res.item,
          );
        }
      })
      .catch(() => {});
    return () => {
      cancelled = true;
    };
  }, [
    conn.state,
    resolvedActiveHostId,
    bootstrapHostId,
    bootstrapCodeReviewEnabled,
    featurePrefs.codeReviewEnabled,
  ]);

  // When activeHost goes offline in a multi-host Sync Space, auto-failover to another reachable
  // same-space desktop peer (in `buildSpaceFailoverOrder` order, cooldown-guarded). If ALL desktop
  // hosts fail to connect (or none are reachable), ALWAYS allow OfflineMailboxClient fallback
  // regardless of stale cached `bootstrap.syncSpace.peers`.
  useEffect(() => {
    if (conn.state === 'connected') {
      setOfflineMailboxMode(false);
      failoverCoordRef.current.reset();
      return;
    }
    if (conn.state !== 'offline' && conn.state !== 'disconnected') return;
    if (!identity) return;
    if (conn.state === 'disconnected' && !bootDoneRef.current) return;

    let cancelled = false;
    if (conn.state === 'offline' && activeHostId) {
      void failoverCoordRef.current.handleOffline({
        hosts: hostsRef.current,
        activeHostId,
        probeHost: probeDesktopPeerForFailover,
        onSwitchHost: switchedHostId => {
          if (cancelled) return;
          setActiveHostId(switchedHostId);
          void saveActiveHostId(switchedHostId);
        },
        onAllOffline: async () => {
          if (cancelled) return;
          const mbCfg = offlineMailboxConfigRef.current || offlineMailboxConfig;
          if (mbCfg?.enabled) {
            await refreshTasksFromOfflineMailbox(mbCfg);
          }
        },
        isCancelled: () => cancelled,
      });
    } else if (offlineMailboxConfig?.enabled) {
      void refreshTasksFromOfflineMailbox(offlineMailboxConfig);
    }
    return () => {
      cancelled = true;
    };
  }, [
    conn.state,
    offlineMailboxConfig,
    identity,
    activeHostId,
    probeDesktopPeerForFailover,
    refreshTasksFromOfflineMailbox,
  ]);

  // Resilient live-sync fallback for active tasks (running / needs_me / queued):
  // When WS pushes task:screen cleanly, this timer stays completely silent; if desktop is on an
  // older build or WS momentarily stalls, it pulls fresh terminal & task detail every 2.5s.
  useEffect(() => {
    const tid = selectedTask?.id || '';
    const st = selectedTask?.st || '';
    const isLive = st === 'running' || st === 'needs_me' || st === 'queued';
    if (!tid || !isLive || conn.state !== 'connected') return;

    let alive = true;
    let tick = 0;
    const timer = setInterval(() => {
      const cli = clientRef.current;
      if (!alive || !cli || selectedTaskIdRef.current !== tid) return;
      tick++;
      const sinceWs = Date.now() - lastWsScreenAtRef.current;
      if (sinceWs > 2200) {
        const curSel = selectedTaskRef.current;
        const reqStartedAt = Date.now();
        void callSpaceRouted<{
          screen?: string;
          remoteReachable?: boolean;
          remoteError?: string;
          remoteHostName?: string;
        }>(
          'mobile.getTaskScreen',
          { taskId: tid },
          {
            task: curSel,
            ownerHostId: selectedTaskOwnerHostIdRef.current || curSel?.ownerHostId || undefined,
          },
          { timeoutMs: 8000 },
        )
          .then(res => {
            if (!alive || selectedTaskIdRef.current !== tid) return;
            applyTaskScreenResponse(tid, res, { allowEmptyScreen: true, reqStartedAt });
          })
          .catch(() => {});
      }
      if (tick % 2 === 0 && sinceWs > 8000) {
        const curSel = selectedTaskRef.current;
        void callSpaceRouted<{ task?: MobileTaskDetail } | MobileTaskDetail>(
          'mobile.getTaskDetail',
          { taskId: tid },
          {
            task: curSel,
            ownerHostId: selectedTaskOwnerHostIdRef.current || curSel?.ownerHostId || undefined,
          },
          { timeoutMs: 8000 },
        )
          .then(res => {
            if (!alive || selectedTaskIdRef.current !== tid) return;
            const det = (res as { task?: MobileTaskDetail })?.task || (res as MobileTaskDetail);
            const latestSel = selectedTaskRef.current;
            if (isMatchingTaskDetail(det, { id: tid, syncKey: latestSel?.syncKey })) {
              setSelectedTask(alignTaskDetailToLocalId(det, tid, latestSel?.syncKey));
            }
          })
          .catch(() => {});
      }
    }, 2500);

    return () => {
      alive = false;
      clearInterval(timer);
    };
  }, [selectedTask?.id, selectedTask?.st, conn.state, callSpaceRouted, applyTaskScreenResponse]);

  // Instant widget & task list refresh on incoming silent `widget_sync` or alert push notifications
  useEffect(() => {
    return subscribeNotificationReceived((data, silent) => {
      const eventType = typeof data?.eventType === 'string' ? data.eventType.trim() : '';
      if (!silent && !eventType && !data?.hostId && !data?.syncKey) return;
      if (clientRef.current && connStateRef.current === 'connected' && activeHostId) {
        if (eventType === 'code_review') {
          scheduleRefreshCodeReviewsFromHost(clientRef.current, activeHostId, 120);
        } else {
          scheduleRefreshTasksFromHost(clientRef.current, activeHostId, 120);
        }
      } else {
        void refreshTasksFromOfflineMailbox();
      }
    });
  }, [
    activeHostId,
    scheduleRefreshTasksFromHost,
    scheduleRefreshCodeReviewsFromHost,
    refreshTasksFromOfflineMailbox,
  ]);

  // Multi-host & Sync Space push notification deep-link routing (with offline peer fallback)
  useEffect(() => {
    return subscribePushDeepLinks(target => {
      const curActiveHostId = activeHostIdRef.current;
      const onlineIds = new Set<string>();
      if (curActiveHostId && connStateRef.current === 'connected') {
        onlineIds.add(curActiveHostId);
      }
      for (const peer of bootstrapRef.current?.syncSpace?.peers || []) {
        if (peer.online && peer.connectEnabled !== false && peer.hostId) onlineIds.add(peer.hostId);
      }
      for (const h of hostsRef.current) {
        if (h.online && h.connectEnabled !== false && h.hostId && h.hostId !== curActiveHostId) {
          onlineIds.add(h.hostId);
        }
      }

      const resolved = resolvePushTargetHost(target, hostsRef.current, onlineIds, curActiveHostId);
      const nextHostId = resolved.hostId || target.hostId;
      const switchingHost = Boolean(nextHostId && nextHostId !== curActiveHostId);
      if (nextHostId) {
        pushDeepLinkedHostRef.current = nextHostId;
      }
      if (switchingHost) {
        activeHostIdRef.current = nextHostId;
        setActiveHostId(nextHostId);
        void saveActiveHostId(nextHostId);
      }
      if (target.targetType === 'codereview') {
        setSelectedTask(null);
        pendingDeepLinkTaskIdRef.current = '';
        pendingDeepLinkSyncKeyRef.current = '';
        const targetCRId = String(target.targetId || '').trim();
        const curBootstrap = bootstrapRef.current;
        const staleBootstrap = Boolean(
          curBootstrap?.hostId && curActiveHostId && curBootstrap.hostId !== curActiveHostId,
        );
        if (
          targetCRId &&
          (switchingHost ||
            !curBootstrap ||
            staleBootstrap ||
            connStateRef.current !== 'connected' ||
            !clientRef.current)
        ) {
          pendingDeepLinkCRIdRef.current = targetCRId;
          pendingDeepLinkCRHostIdRef.current = nextHostId || '';
          return;
        }
        pendingDeepLinkCRIdRef.current = null;
        pendingDeepLinkCRHostIdRef.current = '';
        if (featurePrefsRef.current.codeReviewEnabled && curBootstrap?.codeReviewEnabled) {
          setTab('codereview');
          if (targetCRId && !switchingHost && clientRef.current) {
            const client = clientRef.current;
            client
              .call<{ item?: CodeReviewItem; repoPath?: string }>('mobile.getCodeReview', { id: targetCRId })
              .then(res => {
                if (clientRef.current !== client) return;
                if (res?.item?.id) {
                  setCrDiffText(res.item.diffPreview || null);
                  setCrDiffError('');
                  setSelectedCR(
                    res.repoPath && !res.item.repoPath ? { ...res.item, repoPath: res.repoPath } : res.item,
                  );
                }
              })
              .catch(() => {});
          }
        } else {
          setTab('tasks');
        }
      } else {
        pendingDeepLinkCRIdRef.current = null;
        pendingDeepLinkCRHostIdRef.current = '';
        setTab('tasks');
        const targetId = String(target.targetId || '').trim();
        const syncKey = String(target.syncKey || '').trim();
        if (switchingHost) {
          pendingDeepLinkTaskIdRef.current = targetId;
          pendingDeepLinkSyncKeyRef.current = syncKey;
          return;
        }
        const matchedTask = findTaskForDeepLink(tasksRef.current, { targetId, syncKey });
        if (matchedTask) {
          pendingDeepLinkTaskIdRef.current = '';
          pendingDeepLinkSyncKeyRef.current = '';
          void openTaskDetailRef.current(matchedTask);
          return;
        }
        pendingDeepLinkTaskIdRef.current = targetId;
        pendingDeepLinkSyncKeyRef.current = syncKey;
        if (clientRef.current && connStateRef.current === 'connected') {
          if (curActiveHostId) {
            scheduleRefreshAllFromHost(clientRef.current, curActiveHostId, 100);
          }
          if (targetId) {
            clientRef.current
              .call<{ task?: MobileTaskDetail } | MobileTaskDetail>('mobile.getTaskDetail', { taskId: targetId })
              .then(res => {
                const det = (res as { task?: MobileTaskDetail })?.task || (res as MobileTaskDetail);
                if (det?.id && (!syncKey || !det.syncKey || det.syncKey === syncKey)) {
                  pendingDeepLinkTaskIdRef.current = '';
                  pendingDeepLinkSyncKeyRef.current = '';
                  openFetchedRemoteTaskDetailRef.current(det);
                }
              })
              .catch(() => {});
          }
        }
      }
    });
  }, [scheduleRefreshAllFromHost]);

  const handlePair = useCallback(async (qr: QRPairingPayload) => {
    if (!identity) return;
    const res = await pairWithDesktopQR({
      qr,
      devicePub: identity.pub,
      devicePriv: identity.priv,
      devicePubB64: identity.pubB64,
      deviceName: Platform.OS === 'ios' ? 'iPhone' : Platform.OS === 'android' ? 'Android 手机' : 'Web',
      platform: Platform.OS === 'ios' ? 'ios' : Platform.OS === 'android' ? 'android' : 'web',
    });
    const next = await upsertPairedHost(res.host);
    setHosts(next);
    setActiveHostId(res.host.hostId);
    await saveActiveHostId(res.host.hostId);
    setPairOpen(false);
  }, [identity]);

  // Handle starhelm://pair, starhelm://quick-add, and starhelm://task/<id> deep links (e.g. from Android home screen widget)
  useEffect(() => {
    if (!identity) return;
    const onUrl = (url?: string | null) => {
      if (!url) return;
      if (url.startsWith('starhelm://pair')) {
        try {
          const qr = parseQRPairingURI(url);
          void handlePair(qr).catch(e => {
            Alert.alert('配对失败', e instanceof Error ? e.message : String(e));
          });
        } catch {}
        return;
      }
      if (url.startsWith('starhelm://quick-add')) {
        const qIdx = url.indexOf('?');
        let dueParam = '';
        if (qIdx >= 0) {
          const qs = url.slice(qIdx + 1);
          const m = qs.match(/(?:^|&)due=([^&]+)/);
          if (m) dueParam = safeDecodeURIComponent(m[1]);
        }
        setQuickCreatePresetDue(dueParam);
        setSelectedTask(null);
        setSplitModalOpen(false);
        setTab('tasks');
        setQuickCreateOpen(true);
        return;
      }
      if (url.startsWith('starhelm://preview-file')) {
        const qIdx = url.indexOf('?');
        if (qIdx >= 0) {
          const qs = url.slice(qIdx + 1);
          const pick = (k: string) => {
            const m = qs.match(new RegExp(`(?:^|&)${k}=([^&]+)`));
            return m ? safeDecodeURIComponent(m[1]) : '';
          };
          const target = pick('target');
          const taskId = pick('taskId') || undefined;
          const title = pick('title') || undefined;
          const kind = pick('kind') === 'image' ? 'image' : 'file';
          if (target) {
            Keyboard.dismiss();
            setPreviewLinkSignal({ seq: previewSignalSeqRef.current++, kind, target, title, taskId });
          }
        }
        return;
      }
      if (url.startsWith('starhelm://task/')) {
        const rawId = safeDecodeURIComponent(url.slice('starhelm://task/'.length).split('?')[0] || '');
        if (rawId) {
          Keyboard.dismiss();
          setQuickCreateOpen(false);
          setSplitModalOpen(false);
          setTab('tasks');
          const found = tasksRef.current.find(t => t.id === rawId);
          if (found) {
            void openTaskDetailRef.current(found);
          } else if (clientRef.current && connStateRef.current === 'connected') {
            void clientRef.current
              .call<{ task?: MobileTaskDetail } | MobileTaskDetail>('mobile.getTaskDetail', { taskId: rawId })
              .then(res => {
                const det = (res as { task?: MobileTaskDetail })?.task || (res as MobileTaskDetail);
                if (det?.id) {
                  pendingDeepLinkTaskIdRef.current = '';
                  pendingDeepLinkSyncKeyRef.current = '';
                  openFetchedRemoteTaskDetailRef.current(det);
                } else {
                  pendingDeepLinkTaskIdRef.current = rawId;
                  pendingDeepLinkSyncKeyRef.current = '';
                }
              })
              .catch(() => {
                pendingDeepLinkTaskIdRef.current = rawId;
                pendingDeepLinkSyncKeyRef.current = '';
              });
          } else {
            pendingDeepLinkTaskIdRef.current = rawId;
            pendingDeepLinkSyncKeyRef.current = '';
          }
        }
        return;
      }
      if (url.startsWith('starhelm://tasks')) {
        Keyboard.dismiss();
        setQuickCreateOpen(false);
        setSplitModalOpen(false);
        setSelectedTask(null);
        setTab('tasks');
        const qIdx = url.indexOf('?');
        if (qIdx >= 0) {
          const qs = url.slice(qIdx + 1);
          const modeM = qs.match(/(?:^|&)mode=(calendar|list)/);
          const dateM = qs.match(/(?:^|&)date=(\d{4}-\d{2}-\d{2})/);
          const viewM = qs.match(/(?:^|&)view=(today|tomorrow|week|all)/);
          setTasksNavSignal(prev => ({
            seq: prev.seq + 1,
            mode: (modeM?.[1] as 'calendar' | 'list' | undefined) || undefined,
            date: dateM?.[1] || undefined,
            scope: (viewM?.[1] as 'today' | 'tomorrow' | 'week' | 'all' | undefined) || undefined,
          }));
        }
      }
    };
    if (!initialUrlHandledRef.current) {
      initialUrlHandledRef.current = true;
      void Linking.getInitialURL().then(onUrl).catch(() => {});
    }
    const sub = Linking.addEventListener('url', ev => onUrl(ev.url));
    return () => sub.remove();
  }, [identity, handlePair]);

  const openFetchedRemoteTaskDetail = useCallback(
    (det: MobileTaskDetail) => {
      if (!det?.id) return;
      const reqSeq = ++detailReqSeqRef.current;
      const reqTaskId = det.id;
      selectedTaskIdRef.current = reqTaskId;
      rememberTaskDetail(det);
      setLoadingTaskDetail(false);
      setSelectedTask(det);
      if (det.liveScreen) {
        setTaskScreenFull(reqTaskId, det.liveScreen, Date.now());
      } else {
        clearTaskScreen();
      }
      if (taskScreenRemoteNoticeRef.current !== null) setTaskScreenRemoteNotice(null);
      lastWsScreenAtRef.current = 0;
      lastWsScreenContentAtRef.current = 0;
      if (det.st === 'running' || det.st === 'needs_me' || det.st === 'queued') {
        const reqStartedAt = Date.now();
        void callSpaceRouted<{
          screen?: string;
          remoteReachable?: boolean;
          remoteError?: string;
          remoteHostName?: string;
        }>(
          'mobile.getTaskScreen',
          { taskId: reqTaskId },
          { task: det },
          { timeoutMs: 8000 },
        )
          .then(sr => {
            if (detailReqSeqRef.current !== reqSeq || selectedTaskIdRef.current !== reqTaskId) return;
            applyTaskScreenResponse(reqTaskId, sr, { reqStartedAt });
          })
          .catch(() => {});
      }
    },
    [callSpaceRouted, applyTaskScreenResponse],
  );
  const openFetchedRemoteTaskDetailRef = useRef(openFetchedRemoteTaskDetail);
  openFetchedRemoteTaskDetailRef.current = openFetchedRemoteTaskDetail;

  const openTaskDetail = useCallback(
    async (task: MobileTaskSummary) => {
      pendingDeepLinkTaskIdRef.current = '';
      pendingDeepLinkSyncKeyRef.current = '';
      const reqSeq = ++detailReqSeqRef.current;
      const reqTaskId = task.id;
      selectedTaskIdRef.current = reqTaskId;
      const initialAttachments: NonNullable<MobileTaskDetail['attachments']> = [];
      const initialSourceMedia: NonNullable<MobileTaskDetail['sourceMedia']> = [];
      for (let idx = 0; idx < (task.attachments?.length || 0); idx++) {
        const a = task.attachments![idx];
        if (!a) continue;
        const target = String(a.target || '').trim();
        const previewUrl = String(a.previewUrl || '').trim();
        const isRemoteTarget = /^(?:source-media:|https?:\/\/|dingtalk-media:\/\/|dingtalk-file:\/\/)/i.test(target);
        if (isRemoteTarget || previewUrl) {
          const smId = target.startsWith('source-media:')
            ? target.slice('source-media:'.length)
            : a.id || `sm_${idx}`;
          initialSourceMedia.push({
            id: smId,
            name: a.name,
            kind: a.kind,
            mimeType: a.mimeType,
            sizeBytes: a.sizeBytes,
            localPath: target && !isRemoteTarget ? target : undefined,
            remoteUrl: /^(?:https?:\/\/|dingtalk-media:\/\/|dingtalk-file:\/\/)/i.test(target) ? target : undefined,
            previewUrl: previewUrl || undefined,
            inline: false,
          });
        } else if (target) {
          initialAttachments.push({
            id: a.id,
            name: a.name,
            storedPath: target,
            path: target,
            sizeBytes: a.sizeBytes,
            mimeType: a.mimeType,
          });
        }
      }
      const cachedDetail = taskDetailCacheRef.current.get(reqTaskId);
      const canUseCached = Boolean(
        cachedDetail &&
          (!task.syncKey || !cachedDetail.syncKey || cachedDetail.syncKey === task.syncKey),
      );
      const isOnlineConnected = Boolean(clientRef.current && connStateRef.current === 'connected');
      const needsOfflineHydration = Boolean(
        !isOnlineConnected && (task.screenBlobSha256 || task.stepsBlobSha256) && identity,
      );
      if (canUseCached && cachedDetail) {
        setLoadingTaskDetail(false);
        setSelectedTask({
          ...cachedDetail,
          syncKey: task.syncKey || cachedDetail.syncKey,
          ownerHostId: task.ownerHostId || cachedDetail.ownerHostId,
          ownerHostName: task.ownerHostName || cachedDetail.ownerHostName,
          targetHostId: task.targetHostId ?? cachedDetail.targetHostId,
          scheduledDispatchAt: task.scheduledDispatchAt ?? cachedDetail.scheduledDispatchAt,
          title: task.title || cachedDetail.title,
          st: task.status || cachedDetail.st,
          sourceStatus: task.sourceStatus ?? cachedDetail.sourceStatus,
          sourceAssignee: task.sourceAssignee ?? cachedDetail.sourceAssignee,
          tags: task.tags ?? cachedDetail.tags,
          startAt: task.startAt ?? cachedDetail.startAt,
          due: task.dueAt ?? cachedDetail.due,
          priority: task.priority ?? cachedDetail.priority,
          pinned: task.pinned ?? cachedDetail.pinned,
          starred: task.starred ?? cachedDetail.starred,
        });
      } else {
        setLoadingTaskDetail(isOnlineConnected || needsOfflineHydration);
        setSelectedTask({
          id: task.id,
          syncKey: task.syncKey,
          ownerHostId: task.ownerHostId,
          ownerHostName: task.ownerHostName,
          targetHostId: task.targetHostId,
          scheduledDispatchAt: task.scheduledDispatchAt,
          screenBlobSha256: task.screenBlobSha256,
          stepsBlobSha256: task.stepsBlobSha256,
          title: task.title,
          description: task.description || '',
          st: task.status,
          source: task.source,
          srcLbl: task.sourceLabel,
          sourceStatus: task.sourceStatus,
          sourceAssignee: task.sourceAssignee,
          tags: task.tags,
          startAt: task.startAt,
          due: task.dueAt,
          priority: task.priority,
          pinned: task.pinned,
          starred: task.starred,
          repo: task.repoName,
          repoPath: task.repoPath,
          bay: task.stationId,
          model: task.model,
          summary: task.latestSummary,
          ...(initialAttachments.length > 0 ? { attachments: initialAttachments } : {}),
          ...(initialSourceMedia.length > 0 ? { sourceMedia: initialSourceMedia } : {}),
        });
      }
      clearTaskScreen();
      if (canUseCached && cachedDetail?.liveScreen) {
        setTaskScreenFull(reqTaskId, cachedDetail.liveScreen, Date.now());
      }
      if (taskScreenRemoteNoticeRef.current !== null) setTaskScreenRemoteNotice(null);
      lastWsScreenAtRef.current = 0;
      lastWsScreenContentAtRef.current = 0;
      if (!isOnlineConnected) {
        if (needsOfflineHydration && identity) {
          try {
            const mbCfg =
              offlineMailboxConfigRef.current || (await loadOfflineMailboxConfig().catch(() => null));
            if (mbCfg?.enabled && mbCfg.epochKeyB64) {
              const effectiveCfg: OfflineMailboxConfig = {
                ...mbCfg,
                mobileDeviceId: deriveHostId(identity.pub),
              };
              const mailbox = new OfflineMailboxClient({
                config: effectiveCfg,
                devicePriv: identity.priv,
                devicePub: identity.pub,
                devicePubB64: identity.pubB64,
              });
              const hydrated = await hydrateTaskBlobsFromMailbox(mailbox, {
                screenBlobSha256: task.screenBlobSha256,
                stepsBlobSha256: task.stepsBlobSha256,
              });
              if (detailReqSeqRef.current !== reqSeq || selectedTaskIdRef.current !== reqTaskId) return;
              if (hydrated.liveScreen) {
                setTaskScreenIfEmpty(reqTaskId, hydrated.liveScreen, Date.now());
              }
              if (hydrated.liveScreen || (hydrated.steps && hydrated.steps.length > 0)) {
                setSelectedTask(prev => {
                  if (!prev || prev.id !== reqTaskId) return prev;
                  const nextLiveScreen = prev.liveScreen || hydrated.liveScreen;
                  const nextSteps =
                    Array.isArray(prev.steps) && prev.steps.length > 0 ? prev.steps : hydrated.steps;
                  const nextDet = {
                    ...prev,
                    ...(nextLiveScreen ? { liveScreen: nextLiveScreen } : {}),
                    ...(nextSteps && nextSteps.length > 0 ? { steps: nextSteps } : {}),
                  };
                  rememberTaskDetail(nextDet);
                  return nextDet;
                });
              }
            }
          } catch {} finally {
            if (detailReqSeqRef.current === reqSeq && selectedTaskIdRef.current === reqTaskId) {
              setLoadingTaskDetail(false);
            }
          }
        }
        return;
      }
      try {
        const detailReqStartedAt = Date.now();
        const res = await callSpaceRouted<{ task?: MobileTaskDetail } | MobileTaskDetail>(
          'mobile.getTaskDetail',
          { taskId: reqTaskId },
          { task },
        );
        if (detailReqSeqRef.current !== reqSeq || selectedTaskIdRef.current !== reqTaskId) return;
        const det = (res as { task?: MobileTaskDetail })?.task || (res as MobileTaskDetail);
        if (isMatchingTaskDetail(det, { id: reqTaskId, syncKey: task.syncKey })) {
          const aligned = alignTaskDetailToLocalId(det, reqTaskId, task.syncKey);
          rememberTaskDetail(aligned);
          setSelectedTask(aligned);
          if (aligned.liveScreen) {
            const snap = getTaskScreenSnapshot();
            const wsFresher =
              lastWsScreenContentAtRef.current > detailReqStartedAt &&
              snap.taskId === aligned.id &&
              snap.text.length > 0;
            if (!wsFresher) {
              setTaskScreenFull(aligned.id, aligned.liveScreen, Date.now());
            }
          }
          if (aligned.st === 'running' || aligned.st === 'needs_me' || aligned.st === 'queued') {
            const reqStartedAt = Date.now();
            void callSpaceRouted<{
              screen?: string;
              remoteReachable?: boolean;
              remoteError?: string;
              remoteHostName?: string;
            }>(
              'mobile.getTaskScreen',
              { taskId: aligned.id },
              { task: aligned },
              { timeoutMs: 8000 },
            )
              .then(sr => {
                if (detailReqSeqRef.current !== reqSeq || selectedTaskIdRef.current !== reqTaskId) return;
                applyTaskScreenResponse(aligned.id, sr, { reqStartedAt });
              })
              .catch(() => {});
          }
        }
      } catch {} finally {
        if (detailReqSeqRef.current === reqSeq && selectedTaskIdRef.current === reqTaskId) {
          setLoadingTaskDetail(false);
        }
      }
    },
    [callSpaceRouted, applyTaskScreenResponse, identity, rememberTaskDetail],
  );
  openTaskDetailRef.current = openTaskDetail;

  const handleDispatchSubmit = async (p: DispatchPayload) => {
    if (!clientRef.current) return;
    setBusy(true);
    try {
      const dispatchSyncKeys =
        Array.isArray(p.syncKeys) && p.syncKeys.length === p.taskIds.length
          ? p.syncKeys
          : p.taskIds.map(id => {
              if (selectedTaskRef.current?.id === id && selectedTaskRef.current.syncKey) {
                return selectedTaskRef.current.syncKey;
              }
              return tasksRef.current.find(t => t.id === id)?.syncKey || '';
            });
      await callSpaceRouted(
        'mobile.dispatchTask',
        {
          ...(p as unknown as Record<string, unknown>),
          syncKeys: dispatchSyncKeys,
        },
        { targetHostId: p.targetHostId },
        { idempotent: true },
      );
      setDispatchTargets([]);
      setDispatchStationId(undefined);
    } catch (e) {
      Alert.alert('派发失败', e instanceof Error ? e.message : String(e));
      return;
    } finally {
      setBusy(false);
    }
    if (activeHost && clientRef.current) scheduleRefreshAllFromHost(clientRef.current, activeHost.hostId, 150);
    if (selectedTask && p.taskIds.includes(selectedTask.id) && clientRef.current) {
      const tid = selectedTask.id;
      const syncKey = selectedTask.syncKey;
      void callSpaceRouted<{ task?: MobileTaskDetail } | MobileTaskDetail>(
        'mobile.getTaskDetail',
        { taskId: tid },
        { task: selectedTask, ownerHostId: p.targetHostId || selectedTask.ownerHostId },
      )
        .then(res => {
          const det = (res as { task?: MobileTaskDetail })?.task || (res as MobileTaskDetail);
          if (selectedTaskIdRef.current === tid && isMatchingTaskDetail(det, { id: tid, syncKey })) {
            setSelectedTask(alignTaskDetailToLocalId(det, tid, syncKey));
          }
        })
        .catch(() => {});
    }
  };

  const handleQuickCreate = async (payload: QuickCreatePayload) => {
    const { title, description, startAt, due, priority, image, images, dispatchAfter, targetHostId } = payload;
    const uploadImages = Array.isArray(images) && images.length > 0 ? images : image ? [image] : [];
    const cleanTargetHostId = String(targetHostId || '').trim();
    const selectedPeer = cleanTargetHostId
      ? bootstrap?.syncSpace?.peers?.find(
          p => String(p.hostId || '').trim().toLowerCase() === cleanTargetHostId.toLowerCase(),
        ) || null
      : null;
    const effStations = resolveEffectiveStationsForPeer(bootstrap?.stations || EMPTY_STATIONS, selectedPeer);
    const defaultStationId =
      pickValidStationIdForPeer('', effStations) || bootstrap?.stations?.find(s => s.ready)?.id;
    // Offline-first creation: when all desktops are offline, prefer configured OfflineMailboxClient
    // direct blind-mailbox write, falling back to local pendingOutbox queue with clientRequestId.
    if (!clientRef.current || conn.state !== 'connected') {
      const mbCfg =
        offlineMailboxConfigRef.current || (await loadOfflineMailboxConfig().catch(() => null));
      if (
        mbCfg?.enabled &&
        mbCfg.epochKeyB64 &&
        identity &&
        (!activeHost?.spaceId || !mbCfg.spaceId || mbCfg.spaceId === activeHost.spaceId)
      ) {
        setBusy(true);
        try {
          const effectiveCfg: OfflineMailboxConfig = {
            ...mbCfg,
            mobileDeviceId: identity ? deriveHostId(identity.pub) : mbCfg.mobileDeviceId,
          };
          const mailbox = new OfflineMailboxClient({
            config: effectiveCfg,
            devicePriv: identity.priv,
            devicePub: identity.pub,
            devicePubB64: identity.pubB64,
          });
          const res = await mailbox.quickCreateTaskOffline({
            title,
            description,
            startAt: startAt || undefined,
            dueAt: due || undefined,
            priority,
            sourceLabel: '离线信箱',
          });
          const baseFollowupTs = Date.now();
          let queuedFollowups = false;
          for (let idx = 0; idx < uploadImages.length; idx++) {
            const img = uploadImages[idx];
            await enqueuePendingOutbox({
              clientRequestId: `${res.entityKey}:img:${idx}`,
              action: 'mobile.attachImage',
              syncKey: res.entityKey,
              payload: {
                taskId: res.entityKey,
                syncKey: res.entityKey,
                name: img.name,
                mimeType: img.mimeType,
                dataBase64: img.dataBase64,
              },
              spaceId: activeHost?.spaceId,
              createdAt: baseFollowupTs + idx,
            });
            queuedFollowups = true;
          }
          if (dispatchAfter) {
            await enqueuePendingOutbox({
              clientRequestId: `${res.entityKey}:dispatch`,
              action: 'mobile.dispatchTask',
              syncKey: res.entityKey,
              payload: {
                taskId: res.entityKey,
                syncKey: res.entityKey,
                ...(defaultStationId ? { stationId: defaultStationId } : {}),
                ...(targetHostId ? { targetHostId } : {}),
              },
              spaceId: activeHost?.spaceId,
              createdAt: baseFollowupTs + uploadImages.length + 1,
            });
            queuedFollowups = true;
          }
          if (queuedFollowups) {
            void refreshPendingOutboxCount();
          }
          setOfflineMailboxMode(true);
          const nowIso = new Date().toISOString();
          const optimistic: MobileTaskSummary = {
            id: res.entityKey,
            syncKey: res.entityKey,
            title,
            description: description || undefined,
            status: 'inbox',
            source: 'local',
            sourceLabel: '离线信箱',
            startAt: startAt || undefined,
            dueAt: due || undefined,
            priority,
            updatedAt: nowIso,
            createdAt: nowIso,
          };
          applyOptimisticTaskUpdate(prev => [optimistic, ...prev]);
          return;
        } catch {
          // Network or mailbox write failed — fall back to local outbox queue
        } finally {
          setBusy(false);
        }
      }
      const baseTs = Date.now();
      const queued = await enqueuePendingOutbox({
        action: 'mobile.createTask',
        payload: {
          title,
          description,
          startAt: startAt || '',
          due: due || '',
          priority,
          ...(dispatchAfter && uploadImages.length === 0
            ? { dispatchAfter: true, ...(targetHostId ? { targetHostId } : {}) }
            : {}),
        },
        spaceId: activeHost?.spaceId,
        createdAt: baseTs,
      });
      const queuedSyncKey = queued.syncKey || `local:mob_${queued.clientRequestId}`;
      for (let idx = 0; idx < uploadImages.length; idx++) {
        const img = uploadImages[idx];
        await enqueuePendingOutbox({
          clientRequestId: `${queued.clientRequestId}:img:${idx}`,
          action: 'mobile.attachImage',
          syncKey: queuedSyncKey,
          payload: {
            taskId: queuedSyncKey,
            syncKey: queuedSyncKey,
            name: img.name,
            mimeType: img.mimeType,
            dataBase64: img.dataBase64,
          },
          spaceId: activeHost?.spaceId,
          createdAt: baseTs + 1 + idx,
        });
      }
      if (dispatchAfter && uploadImages.length > 0) {
        await enqueuePendingOutbox({
          clientRequestId: `${queued.clientRequestId}:dispatch`,
          action: 'mobile.dispatchTask',
          syncKey: queuedSyncKey,
          payload: {
            taskId: queuedSyncKey,
            syncKey: queuedSyncKey,
            ...(defaultStationId ? { stationId: defaultStationId } : {}),
            ...(targetHostId ? { targetHostId } : {}),
          },
          spaceId: activeHost?.spaceId,
          createdAt: baseTs + 1 + uploadImages.length,
        });
      }
      void refreshPendingOutboxCount();
      const optimistic: MobileTaskSummary = {
        id: queued.id,
        syncKey: queuedSyncKey,
        title,
        status: 'inbox',
        source: 'local',
        sourceLabel: '离线暂存',
        startAt: startAt || undefined,
        dueAt: due || undefined,
        priority,
        updatedAt: new Date(queued.createdAt).toISOString(),
        createdAt: new Date(queued.createdAt).toISOString(),
      };
      applyOptimisticTaskUpdate(prev => [optimistic, ...prev]);
      return;
    }
    setBusy(true);
    let quickCreateResult: Awaited<ReturnType<typeof executeOnlineQuickCreate>> | null = null;
    try {
      quickCreateResult = await executeOnlineQuickCreate(
        {
          title,
          description,
          startAt: startAt || '',
          due,
          priority,
          images: uploadImages,
          dispatchAfter,
          targetHostId: cleanTargetHostId || undefined,
          defaultStationId,
        },
        {
          activeHostId: activeHostId || activeHost?.hostId || '',
          activeClient: clientRef.current,
          getOrConnectPeerClient,
          callSpaceRoutedDispatch: (dispatchPayload, ctx, opts) =>
            callSpaceRouted('mobile.dispatchTask', dispatchPayload, ctx, opts),
          peerDisplayName: id =>
            selectedPeer?.hostName ||
            hostsRef.current.find(h => String(h.hostId || '').trim().toLowerCase() === id.toLowerCase())?.hostName ||
            id,
        },
      );
    } catch (e) {
      if (e instanceof TargetPeerUnreachableError) {
        Alert.alert('无法连接目标电脑', e.message);
      }
      throw e;
    } finally {
      setBusy(false);
    }
    if (quickCreateResult?.routedToTargetPeer && quickCreateResult.taskId) {
      const nowIso = new Date().toISOString();
      const optimisticTask: MobileTaskSummary = {
        id: quickCreateResult.taskId,
        syncKey: quickCreateResult.syncKey || undefined,
        title,
        description: description || undefined,
        status: quickCreateResult.dispatched ? 'running' : 'inbox',
        source: 'local',
        startAt: startAt || undefined,
        dueAt: due || undefined,
        priority,
        ownerHostId: selectedPeer?.hostId || quickCreateResult.targetHostId,
        ownerHostName: selectedPeer?.hostName || undefined,
        updatedAt: nowIso,
        createdAt: nowIso,
      };
      applyOptimisticTaskUpdate(prev => {
        const exists = prev.some(
          t =>
            t.id === optimisticTask.id ||
            Boolean(optimisticTask.syncKey && t.syncKey && t.syncKey === optimisticTask.syncKey),
        );
        return exists ? prev : [optimisticTask, ...prev];
      });
    }
    if (activeHost && clientRef.current) scheduleRefreshAllFromHost(clientRef.current, activeHost.hostId, 150);
  };

  const handleQuickAiParse = async (rawText: string, hasImage = false): Promise<QuickCaptureAIResult | null> => {
    if (!clientRef.current || conn.state !== 'connected') return null;
    try {
      const res = await clientRef.current.call<QuickCaptureAIResult>(
        'mobile.parseQuickCapture',
        { rawText, hasImage },
        { timeoutMs: 25000 },
      );
      return res || null;
    } catch {
      return null;
    }
  };

  const handleSendTaskMessage = async (text: string, mode: 'steer' | 'queue', image: PickedImageAttachment | null) => {
    if (!clientRef.current || !selectedTask) return;
    const tid = selectedTask.id;
    const optId = -Date.now();
    const optLabel = text || (image ? `[图片] ${image.name}` : '');
    const optStep: TaskStep | null = optLabel
      ? {
          id: optId,
          ts: mode === 'queue' ? '排队发送中…' : '发送中…',
          kind: 'USER',
          title: optLabel,
        }
      : null;

    if (optStep) {
      setSelectedTask(prev => {
        if (!prev || prev.id !== tid) return prev;
        return { ...prev, steps: [...(prev.steps || []), optStep] };
      });
    }

    setBusy(true);
    try {
      if (image) {
        await callSpaceRouted(
          'mobile.attachImage',
          { taskId: tid, name: image.name, mimeType: image.mimeType, dataBase64: image.dataBase64 },
          { task: selectedTask },
          { idempotent: true },
        );
      }
      let returnedDet: MobileTaskDetail | null = null;
      if (text) {
        const act = mode === 'queue' ? 'mobile.enqueueMessage' : 'mobile.sendSteer';
        const res = await callSpaceRouted<{ task?: MobileTaskDetail } | MobileTaskDetail>(
          act,
          { taskId: tid, text, immediate: mode === 'steer', returnDetail: true },
          { task: selectedTask },
          { idempotent: true },
        );
        const det = (res as { task?: MobileTaskDetail })?.task || ((res as MobileTaskDetail)?.id ? (res as MobileTaskDetail) : null);
        if (isMatchingTaskDetail(det, { id: tid, syncKey: selectedTask.syncKey })) {
          returnedDet = alignTaskDetailToLocalId(det!, tid, selectedTask.syncKey);
        }
      }
      if (!returnedDet && clientRef.current) {
        const res = await callSpaceRouted<{ task?: MobileTaskDetail } | MobileTaskDetail>(
          'mobile.getTaskDetail',
          { taskId: tid },
          { task: selectedTask },
        );
        const det = (res as { task?: MobileTaskDetail })?.task || (res as MobileTaskDetail);
        if (isMatchingTaskDetail(det, { id: tid, syncKey: selectedTask.syncKey })) {
          returnedDet = alignTaskDetailToLocalId(det, tid, selectedTask.syncKey);
        }
      }
      if (returnedDet && selectedTaskIdRef.current === tid) {
        setSelectedTask(prev => {
          // For queued messages that haven't drained into steps yet, preserve the confirmed bubble with "已排队" tag
          if (mode === 'queue' && optStep && prev?.id === tid) {
            const hasInSteps = (returnedDet!.steps || []).some(
              s => String(s.kind || '').toLowerCase() === 'user' && String(s.title || '').trim() === text.trim(),
            );
            if (!hasInSteps) {
              return {
                ...returnedDet!,
                steps: [...(returnedDet!.steps || []), { ...optStep, ts: '已加入待发队列' }],
              };
            }
          }
          return returnedDet!;
        });
      }
      return true;
    } catch (e) {
      if (optStep) {
        setSelectedTask(prev => {
          if (!prev || prev.id !== tid) return prev;
          return { ...prev, steps: (prev.steps || []).filter(s => s.id !== optId) };
        });
      }
      Alert.alert('发送失败', e instanceof Error ? e.message : String(e));
      return false;
    } finally {
      setBusy(false);
    }
  };

  const applyOptimisticTaskUpdate = useCallback(
    (
      updater: (list: MobileTaskSummary[]) => MobileTaskSummary[],
      detailUpdater?: (prev: MobileTaskDetail | null) => MobileTaskDetail | null,
    ) => {
      const nextTasks = updater(tasksRef.current);
      tasksHydratedRef.current = true;
      setTasks(nextTasks);
      if (detailUpdater) {
        setSelectedTask(prev => detailUpdater(prev));
      }
      if (activeHostId) {
        scheduleSaveHostCache(activeHostId, { tasks: nextTasks });
      }
    },
    [activeHostId, scheduleSaveHostCache],
  );

  const submitOfflineLedgerMutation = useCallback(
    async (params: {
      action: string;
      payload: Record<string, unknown>;
      syncKey?: string;
      ops?: MobileOfflineOpInput[];
      outboxItems?: Array<{ action: string; payload: Record<string, unknown>; syncKey?: string }>;
      forceOutboxFollowup?: boolean;
      optimisticTasks?: (list: MobileTaskSummary[]) => MobileTaskSummary[];
      optimisticDetail?: (prev: MobileTaskDetail | null) => MobileTaskDetail | null;
    }): Promise<'mailbox' | 'outbox'> => {
      if (params.optimisticTasks) {
        applyOptimisticTaskUpdate(params.optimisticTasks, params.optimisticDetail);
      } else if (params.optimisticDetail) {
        setSelectedTask(prev => params.optimisticDetail!(prev));
      }

      const mbCfg =
        offlineMailboxConfigRef.current || (await loadOfflineMailboxConfig().catch(() => null));
      let mailboxSucceeded = false;
      if (
        params.ops &&
        params.ops.length > 0 &&
        mbCfg?.enabled &&
        mbCfg.epochKeyB64 &&
        identity &&
        (!activeHost?.spaceId || !mbCfg.spaceId || mbCfg.spaceId === activeHost.spaceId)
      ) {
        try {
          const effectiveCfg: OfflineMailboxConfig = {
            ...mbCfg,
            mobileDeviceId: deriveHostId(identity.pub),
          };
          const mailbox = new OfflineMailboxClient({
            config: effectiveCfg,
            devicePriv: identity.priv,
            devicePub: identity.pub,
            devicePubB64: identity.pubB64,
          });
          await mailbox.appendMobileOps(params.ops);
          setOfflineMailboxMode(true);
          mailboxSucceeded = true;
          if (!params.forceOutboxFollowup) {
            return 'mailbox';
          }
        } catch {
          // Network or mailbox write failed — fall back to local pendingOutbox queue
        }
      }

      const itemsToEnqueue =
        Array.isArray(params.outboxItems) && params.outboxItems.length > 0
          ? params.outboxItems
          : [{ action: params.action, payload: params.payload, syncKey: params.syncKey }];
      const baseTs = Date.now();
      for (let i = 0; i < itemsToEnqueue.length; i++) {
        const item = itemsToEnqueue[i];
        await enqueuePendingOutbox({
          action: item.action,
          syncKey: item.syncKey,
          payload: {
            ...item.payload,
            ...(item.syncKey && !item.payload.syncKey ? { syncKey: item.syncKey } : {}),
          },
          spaceId: activeHost?.spaceId,
          createdAt: baseTs + i,
        });
      }
      void refreshPendingOutboxCount();
      return mailboxSucceeded ? 'mailbox' : 'outbox';
    },
    [activeHost?.spaceId, applyOptimisticTaskUpdate, identity, refreshPendingOutboxCount],
  );

  const handleTaskAction = async (action: string, payload: Record<string, unknown>) => {
    if (!selectedTask) return;
    const tid = selectedTask.id;
    const syncKey = String(selectedTask.syncKey || '').trim();
    const taskSnapshot = selectedTask;

    const offlineLedgerActions = new Set([
      'mobile.closeTask',
      'mobile.reopenTask',
      'mobile.shelveTask',
      'mobile.unshelveTask',
      'mobile.togglePinTask',
      'mobile.toggleStarTask',
      'mobile.archiveTask',
    ]);

    if (!clientRef.current || conn.state !== 'connected') {
      if (!offlineLedgerActions.has(action)) {
        Alert.alert('当前离线', '实时执行控制需要电脑端在线，请稍后重试。');
        return;
      }
      const nowMs = Date.now();
      const nowIso = new Date(nowMs).toISOString();
      const ops: MobileOfflineOpInput[] = [];
      let nextStatus: MobileTaskSummary['status'] | undefined;
      let nextPinned: boolean | undefined;
      let nextStarred: boolean | undefined;
      const isArchive = action === 'mobile.archiveTask';
      const keepArchivedInList = isArchive && Boolean(taskSnapshot.starred);

      if (action === 'mobile.closeTask') {
        nextStatus = 'done';
        if (syncKey) {
          ops.push({ entityType: 'task', entityKey: syncKey, field: 'lifecycle_bundle', opKind: 'set', value: { st: 'done' }, nowMs });
        }
      } else if (action === 'mobile.reopenTask' || action === 'mobile.unshelveTask') {
        nextStatus = 'inbox';
        if (syncKey) {
          ops.push({ entityType: 'task', entityKey: syncKey, field: 'lifecycle_bundle', opKind: 'set', value: { st: 'inbox' }, nowMs });
        }
      } else if (action === 'mobile.shelveTask') {
        nextStatus = 'shelved';
        if (syncKey) {
          ops.push({
            entityType: 'task',
            entityKey: syncKey,
            field: 'lifecycle_bundle',
            opKind: 'set',
            value: { st: 'shelved', shelveReason: String(payload.reason || '') },
            nowMs,
          });
        }
      } else if (action === 'mobile.togglePinTask') {
        nextPinned = !Boolean(taskSnapshot.pinned);
        if (syncKey) {
          ops.push({ entityType: 'task', entityKey: syncKey, field: 'pinned', opKind: 'set', value: nextPinned, nowMs });
        }
      } else if (action === 'mobile.toggleStarTask') {
        nextStarred = typeof payload.starred === 'boolean' ? payload.starred : !Boolean(taskSnapshot.starred);
        if (syncKey) {
          ops.push({ entityType: 'task', entityKey: syncKey, field: 'starred', opKind: 'set', value: nextStarred, nowMs });
        }
      } else if (isArchive) {
        if (keepArchivedInList) {
          nextStatus = 'archived';
        }
        if (syncKey) {
          ops.push({
            entityType: 'task',
            entityKey: syncKey,
            field: 'lifecycle_bundle',
            opKind: 'set',
            value: { st: 'archived', manuallyArchived: true },
            nowMs,
          });
        }
      }

      setBusy(true);
      try {
        await submitOfflineLedgerMutation({
          action,
          payload: { ...payload, taskId: tid, ...(syncKey ? { syncKey } : {}) },
          syncKey: syncKey || undefined,
          ops,
          optimisticTasks: list =>
            isArchive && !keepArchivedInList
              ? list.filter(t => t.id !== tid)
              : list.map(t =>
                  t.id === tid
                    ? {
                        ...t,
                        ...(nextStatus !== undefined ? { status: nextStatus } : {}),
                        ...(nextPinned !== undefined ? { pinned: nextPinned } : {}),
                        ...(nextStarred !== undefined ? { starred: nextStarred } : {}),
                        updatedAt: nowIso,
                      }
                    : t,
                ),
          optimisticDetail: prev =>
            isArchive && !keepArchivedInList
              ? prev && prev.id === tid
                ? null
                : prev
              : prev && prev.id === tid
                ? {
                    ...prev,
                    ...(nextStatus !== undefined ? { st: nextStatus } : {}),
                    ...(nextPinned !== undefined ? { pinned: nextPinned } : {}),
                    ...(nextStarred !== undefined ? { starred: nextStarred } : {}),
                  }
                : prev,
        });
      } catch (e) {
        Alert.alert('离线保存失败', e instanceof Error ? e.message : String(e));
      } finally {
        setBusy(false);
      }
      return;
    }

    setBusy(true);
    try {
      await callSpaceRouted(action, payload, { task: taskSnapshot }, { idempotent: true });
    } catch (e) {
      Alert.alert('操作失败', e instanceof Error ? e.message : String(e));
      return;
    } finally {
      setBusy(false);
    }
    if (activeHost && clientRef.current) scheduleRefreshTasksFromHost(clientRef.current, activeHost.hostId, 150);
    if (clientRef.current) {
      void callSpaceRouted<{ task?: MobileTaskDetail } | MobileTaskDetail>(
        'mobile.getTaskDetail',
        { taskId: tid },
        { task: taskSnapshot },
      )
        .then(res => {
          const det = (res as { task?: MobileTaskDetail })?.task || (res as MobileTaskDetail);
          if (selectedTaskIdRef.current === tid && isMatchingTaskDetail(det, { id: tid, syncKey })) {
            setSelectedTask(alignTaskDetailToLocalId(det, tid, syncKey));
          }
        })
        .catch(() => {});
    }
  };

  const handleFetchTaskMeta = useCallback(
    async (taskId: string, force = false): Promise<TaskRemoteMeta | null> => {
      if (!clientRef.current || conn.state !== 'connected' || !taskId) return null;
      if (!force && taskMetaCacheRef.current[taskId]) return taskMetaCacheRef.current[taskId];
      setLoadingTaskMeta(true);
      try {
        const matched = resolveTaskById(taskId);
        const meta = await callSpaceRouted<TaskRemoteMeta>(
          'mobile.fetchTaskMeta',
          { taskId, force },
          matched ? { task: matched } : undefined,
          { timeoutMs: 25_000 },
        );
        if (meta && meta.taskId) {
          setTaskMetaCache(prev => ({ ...prev, [taskId]: meta }));
          if (selectedTaskIdRef.current === taskId) {
            setSelectedTask(prev => {
              if (!prev || prev.id !== taskId) return prev;
              const next: MobileTaskDetail = { ...prev };
              if (Array.isArray(meta.comments) && prev.source !== 'local') {
                next.comments = meta.comments;
              }
              if (meta.description && !prev.description) {
                next.description = meta.description;
              }
              if (Array.isArray(meta.sourceMedia) && meta.sourceMedia.length > 0 && (!prev.sourceMedia || prev.sourceMedia.length === 0)) {
                next.sourceMedia = meta.sourceMedia;
              }
              return next;
            });
          }
          return meta;
        }
        return null;
      } catch {
        return null;
      } finally {
        setLoadingTaskMeta(false);
      }
    },
    [conn.state, callSpaceRouted, resolveTaskById],
  );

  const handleEditTask = useCallback(
    async (patch: TaskEditPatch) => {
      if (!selectedTask) return;
      const cur = selectedTask;
      const syncKey = String(cur.syncKey || '').trim();
      const nextTitle = patch.title !== undefined ? patch.title : cur.title || '';
      const nextDesc = patch.description !== undefined ? patch.description : cur.description || '';
      const nextExtraNotes = patch.extraNotes !== undefined ? patch.extraNotes : cur.extraNotes || '';
      const nextStartAt = patch.startAt !== undefined ? patch.startAt : cur.startAt || '';
      const nextDue = patch.due !== undefined ? patch.due : cur.due || '';
      const nextPriority = patch.priority !== undefined ? patch.priority : cur.priority || 0;
      const nextTags = patch.tags !== undefined ? patch.tags : cur.tags || [];
      const req = {
        taskId: cur.id,
        ...(syncKey ? { syncKey } : {}),
        title: nextTitle,
        description: nextDesc,
        extraNotes: nextExtraNotes,
        startAt: nextStartAt,
        due: nextDue,
        priority: nextPriority,
        tags: nextTags,
        assignee: patch.assignee !== undefined ? patch.assignee : cur.sourceAssignee || '',
        assigneeId: patch.assigneeId !== undefined ? patch.assigneeId : cur.sourceAssigneeId || '',
        reclaimToSelf: Boolean(patch.reclaimToSelf),
        statusId: patch.statusId !== undefined ? patch.statusId : '',
        statusName: patch.statusName !== undefined ? patch.statusName : '',
        progress: patch.progress !== undefined ? patch.progress : cur.progress || 0,
        hasProgress: Boolean(patch.hasProgress),
      };

      if (!clientRef.current || conn.state !== 'connected') {
        const nowMs = Date.now();
        const nowIso = new Date(nowMs).toISOString();
        const ops: MobileOfflineOpInput[] = [];
        if (syncKey) {
          if (patch.title !== undefined) ops.push({ entityType: 'task', entityKey: syncKey, field: 'title', opKind: 'set', value: nextTitle, nowMs });
          if (patch.description !== undefined) ops.push({ entityType: 'task', entityKey: syncKey, field: 'description', opKind: 'set', value: nextDesc, nowMs });
          if (patch.extraNotes !== undefined) ops.push({ entityType: 'task', entityKey: syncKey, field: 'extra_notes', opKind: 'set', value: nextExtraNotes, nowMs });
          if (patch.startAt !== undefined) ops.push({ entityType: 'task', entityKey: syncKey, field: 'start_at', opKind: 'set', value: nextStartAt, nowMs });
          if (patch.due !== undefined) ops.push({ entityType: 'task', entityKey: syncKey, field: 'due_at', opKind: 'set', value: nextDue, nowMs });
          if (patch.priority !== undefined) ops.push({ entityType: 'task', entityKey: syncKey, field: 'priority', opKind: 'set', value: nextPriority, nowMs });
          if (patch.assignee !== undefined) ops.push({ entityType: 'task', entityKey: syncKey, field: 'source_assignee', opKind: 'set', value: req.assignee, nowMs });
          if (patch.hasProgress || patch.progress !== undefined) {
            ops.push({ entityType: 'task', entityKey: syncKey, field: 'progress', opKind: 'set', value: req.progress, nowMs });
          }
          if (patch.tags !== undefined) {
            const oldSet = new Set(cur.tags || []);
            const newSet = new Set(nextTags);
            for (const tag of newSet) {
              if (tag && !oldSet.has(tag)) {
                ops.push({ entityType: 'task', entityKey: syncKey, field: `tags:item:${tag}`, opKind: 'add', value: tag, nowMs });
              }
            }
            for (const tag of oldSet) {
              if (tag && !newSet.has(tag)) {
                ops.push({ entityType: 'task', entityKey: syncKey, field: `tags:item:${tag}`, opKind: 'remove', value: tag, nowMs });
              }
            }
          }
        }
        const hasNonOpFields = Boolean(
          patch.assigneeId !== undefined ||
            patch.reclaimToSelf ||
            patch.statusId ||
            patch.statusName ||
            patch.extraNotes !== undefined ||
            patch.hasProgress,
        );
        try {
          await submitOfflineLedgerMutation({
            action: 'mobile.editTask',
            payload: req,
            syncKey: syncKey || undefined,
            ops,
            forceOutboxFollowup: hasNonOpFields,
            optimisticTasks: list =>
              list.map(t =>
                t.id === cur.id
                  ? {
                      ...t,
                      title: nextTitle,
                      description: nextDesc || undefined,
                      startAt: nextStartAt || undefined,
                      dueAt: nextDue || undefined,
                      priority: nextPriority,
                      tags: nextTags,
                      sourceAssignee: req.assignee || t.sourceAssignee,
                      updatedAt: nowIso,
                    }
                  : t,
              ),
            optimisticDetail: prev =>
              prev && prev.id === cur.id
                ? {
                    ...prev,
                    title: nextTitle,
                    description: nextDesc,
                    extraNotes: nextExtraNotes,
                    startAt: nextStartAt,
                    due: nextDue,
                    priority: nextPriority,
                    tags: nextTags,
                    sourceAssignee: req.assignee,
                    progress: req.progress,
                  }
                : prev,
          });
        } catch (e) {
          Alert.alert('离线保存失败', e instanceof Error ? e.message : String(e));
        }
        return;
      }

      try {
        const res = await callSpaceRouted<{ task?: MobileTaskDetail; syncError?: string }>(
          'mobile.editTask',
          req,
          { task: cur },
          { idempotent: true, timeoutMs: 25_000 },
        );
        if (res?.task?.id) {
          setSelectedTask(alignTaskDetailToLocalId(res.task, cur.id, syncKey));
        } else {
          const detRes = await callSpaceRouted<{ task?: MobileTaskDetail } | MobileTaskDetail>(
            'mobile.getTaskDetail',
            { taskId: cur.id },
            { task: cur },
          );
          const det = (detRes as { task?: MobileTaskDetail })?.task || (detRes as MobileTaskDetail);
          if (det?.id) setSelectedTask(alignTaskDetailToLocalId(det, cur.id, syncKey));
        }
        if (activeHost && clientRef.current) {
          void refreshTasksFromHost(clientRef.current, activeHost.hostId);
        }
        if (res?.syncError) {
          Alert.alert('本地已保存', `远端同步提示：${res.syncError}`);
        }
      } catch (e) {
        Alert.alert('保存失败', e instanceof Error ? e.message : String(e));
      }
    },
    [selectedTask, activeHost, conn.state, callSpaceRouted, refreshTasksFromHost, submitOfflineLedgerMutation],
  );

  const handlePostponeTasks = useCallback(
    async (taskIds: string[], _scopeLabel?: string) => {
      const cleanIds = [...new Set(taskIds.filter(Boolean))];
      if (cleanIds.length === 0) return;
      const idSet = new Set(cleanIds);
      const syncKeys = cleanIds.map(id => resolveTaskById(id)?.syncKey || '');
      const nowMs = Date.now();
      const nowIso = new Date(nowMs).toISOString();

      if (!clientRef.current || conn.state !== 'connected') {
        const ops: MobileOfflineOpInput[] = [];
        for (let i = 0; i < cleanIds.length; i++) {
          const tid = cleanIds[i];
          const sk = syncKeys[i];
          const t = resolveTaskById(tid);
          const curDue = t ? ('dueAt' in t ? t.dueAt : 'due' in t ? t.due : undefined) : undefined;
          const nextDue = computePostponedDue(curDue, nowMs);
          if (sk) {
            ops.push({ entityType: 'task', entityKey: sk, field: 'due_at', opKind: 'set', value: nextDue, nowMs });
          }
        }
        try {
          await submitOfflineLedgerMutation({
            action: 'mobile.postponeTasks',
            payload: { taskIds: cleanIds, syncKeys },
            syncKey: syncKeys.find(Boolean) || undefined,
            ops,
            optimisticTasks: list =>
              list.map(t => (idSet.has(t.id) ? { ...t, dueAt: computePostponedDue(t.dueAt, nowMs), updatedAt: nowIso } : t)),
            optimisticDetail: prev =>
              prev && idSet.has(prev.id) ? { ...prev, due: computePostponedDue(prev.due, nowMs) } : prev,
          });
        } catch (e) {
          Alert.alert('离线顺延失败', e instanceof Error ? e.message : String(e));
        }
        return;
      }

      const prevDueById = new Map<string, string | undefined>();
      for (const t of tasksRef.current) {
        if (idSet.has(t.id)) prevDueById.set(t.id, t.dueAt);
      }
      const prevSelDue = selectedTask && idSet.has(selectedTask.id) ? selectedTask.due : undefined;
      const prevSelId = selectedTask?.id;

      setTasks(prev =>
        prev.map(t => (idSet.has(t.id) ? { ...t, dueAt: computePostponedDue(t.dueAt, nowMs) } : t)),
      );
      if (prevSelId && idSet.has(prevSelId)) {
        setSelectedTask(prev =>
          prev && prev.id === prevSelId ? { ...prev, due: computePostponedDue(prev.due, nowMs) } : prev,
        );
      }

      try {
        await callSpaceRouted<{ count?: number }>(
          'mobile.postponeTasks',
          { taskIds: cleanIds, syncKeys },
          undefined,
          { idempotent: true, timeoutMs: 20_000 },
        );
        if (activeHost && clientRef.current) {
          void refreshTasksFromHost(clientRef.current, activeHost.hostId);
        }
      } catch (e) {
        setTasks(cur => cur.map(t => (prevDueById.has(t.id) ? { ...t, dueAt: prevDueById.get(t.id) } : t)));
        if (prevSelId && idSet.has(prevSelId)) {
          setSelectedTask(cur => (cur && cur.id === prevSelId ? { ...cur, due: prevSelDue } : cur));
        }
        Alert.alert('顺延失败', e instanceof Error ? e.message : String(e));
      }
    },
    [selectedTask, activeHost, conn.state, callSpaceRouted, refreshTasksFromHost, resolveTaskById, submitOfflineLedgerMutation],
  );

  const handleBatchSetDue = useCallback(
    async (taskIds: string[], targetDate: string) => {
      const cleanIds = [...new Set(taskIds.filter(Boolean))];
      if (cleanIds.length === 0 || !targetDate) return;
      const idSet = new Set(cleanIds);
      const syncKeys = cleanIds.map(id => resolveTaskById(id)?.syncKey || '');
      const nowMs = Date.now();
      const nowIso = new Date(nowMs).toISOString();

      if (!clientRef.current || conn.state !== 'connected') {
        const ops: MobileOfflineOpInput[] = [];
        for (let i = 0; i < cleanIds.length; i++) {
          const tid = cleanIds[i];
          const sk = syncKeys[i];
          const t = resolveTaskById(tid);
          const curDue = t ? ('dueAt' in t ? t.dueAt : 'due' in t ? t.due : undefined) : undefined;
          const nextDue = computePostponedDue(curDue, nowMs, targetDate);
          if (sk) {
            ops.push({ entityType: 'task', entityKey: sk, field: 'due_at', opKind: 'set', value: nextDue, nowMs });
          }
        }
        try {
          await submitOfflineLedgerMutation({
            action: 'mobile.postponeTasks',
            payload: { taskIds: cleanIds, syncKeys, targetDate },
            syncKey: syncKeys.find(Boolean) || undefined,
            ops,
            optimisticTasks: list =>
              list.map(t => (idSet.has(t.id) ? { ...t, dueAt: computePostponedDue(t.dueAt, nowMs, targetDate), updatedAt: nowIso } : t)),
          });
        } catch (e) {
          Alert.alert('批量修改日期失败', e instanceof Error ? e.message : String(e));
        }
        return;
      }

      const prevDueById = new Map<string, string | undefined>();
      for (const t of tasksRef.current) {
        if (idSet.has(t.id)) prevDueById.set(t.id, t.dueAt);
      }
      setTasks(prev =>
        prev.map(t => (idSet.has(t.id) ? { ...t, dueAt: computePostponedDue(t.dueAt, nowMs, targetDate) } : t)),
      );
      try {
        await callSpaceRouted<{ count?: number }>(
          'mobile.postponeTasks',
          { taskIds: cleanIds, syncKeys, targetDate },
          undefined,
          { idempotent: true, timeoutMs: 25_000 },
        );
        if (activeHost && clientRef.current) {
          scheduleRefreshTasksFromHost(clientRef.current, activeHost.hostId, 120);
        }
      } catch (e) {
        setTasks(cur => cur.map(t => (prevDueById.has(t.id) ? { ...t, dueAt: prevDueById.get(t.id) } : t)));
        Alert.alert('批量修改日期失败', e instanceof Error ? e.message : String(e));
      }
    },
    [activeHost, conn.state, callSpaceRouted, resolveTaskById, scheduleRefreshTasksFromHost, submitOfflineLedgerMutation],
  );

  const handleBatchSetPriority = useCallback(
    async (taskIds: string[], priority: number) => {
      const cleanIds = [...new Set(taskIds.filter(Boolean))];
      if (cleanIds.length === 0) return;
      const idSet = new Set(cleanIds);
      if (!clientRef.current || conn.state !== 'connected') {
        const nowMs = Date.now();
        const nowIso = new Date(nowMs).toISOString();
        const ops: MobileOfflineOpInput[] = [];
        const outboxItems: Array<{ action: string; payload: Record<string, unknown>; syncKey?: string }> = [];
        for (const tid of cleanIds) {
          const matched = resolveTaskById(tid);
          const sk = String(matched?.syncKey || '').trim() || undefined;
          if (sk) {
            ops.push({ entityType: 'task', entityKey: sk, field: 'priority', opKind: 'set', value: priority, nowMs });
          }
          const matchedDue = matched ? ('dueAt' in matched ? matched.dueAt : 'due' in matched ? matched.due : '') : '';
          outboxItems.push({
            action: 'mobile.editTask',
            syncKey: sk,
            payload: {
              taskId: tid,
              ...(sk ? { syncKey: sk } : {}),
              title: matched?.title || '',
              description: matched?.description || '',
              extraNotes: matched && 'extraNotes' in matched ? matched.extraNotes || '' : '',
              startAt: matched?.startAt || '',
              due: matchedDue || '',
              priority,
              tags: matched?.tags || [],
              assignee: matched?.sourceAssignee || '',
              assigneeId: matched && 'sourceAssigneeId' in matched ? matched.sourceAssigneeId || '' : '',
              progress: matched && 'progress' in matched ? matched.progress || 0 : 0,
              lean: true,
            },
          });
        }
        await submitOfflineLedgerMutation({
          action: 'mobile.editTask',
          payload: outboxItems[0].payload,
          syncKey: outboxItems[0].syncKey,
          ops,
          outboxItems,
          optimisticTasks: list =>
            list.map(t => (idSet.has(t.id) ? { ...t, priority, updatedAt: nowIso } : t)),
          optimisticDetail: prev => (prev && idSet.has(prev.id) ? { ...prev, priority } : prev),
        }).catch(() => {});
        return;
      }
      const prevPrioById = new Map<string, number>();
      for (const t of tasksRef.current) {
        if (idSet.has(t.id)) prevPrioById.set(t.id, t.priority);
      }
      setTasks(prev => prev.map(t => (idSet.has(t.id) ? { ...t, priority } : t)));
      const failures: string[] = [];
      const failedIds = new Set<string>();
      const CONCURRENCY = 4;
      for (let i = 0; i < cleanIds.length; i += CONCURRENCY) {
        const chunk = cleanIds.slice(i, i + CONCURRENCY);
        const results = await Promise.allSettled(
          chunk.map(async tid => {
            const matched = resolveTaskById(tid);
            const detRes = await callSpaceRouted<{ task?: MobileTaskDetail } | MobileTaskDetail>(
              'mobile.getTaskDetail',
              { taskId: tid },
              matched ? { task: matched } : undefined,
            );
            const full = (detRes as { task?: MobileTaskDetail })?.task || (detRes as MobileTaskDetail);
            if (!full?.id) throw new Error('无法读取任务详情');
            const editSyncKey = String(full.syncKey || matched?.syncKey || '').trim();
            await callSpaceRouted(
              'mobile.editTask',
              {
                taskId: full.id,
                ...(editSyncKey ? { syncKey: editSyncKey } : {}),
                title: full.title || '',
                description: full.description || '',
                extraNotes: full.extraNotes || '',
                startAt: full.startAt || '',
                due: full.due || '',
                priority,
                tags: full.tags || [],
                assignee: full.sourceAssignee || '',
                assigneeId: full.sourceAssigneeId || '',
                progress: full.progress || 0,
                lean: true,
              },
              { task: full },
              { idempotent: true, timeoutMs: 25_000 },
            );
          }),
        );
        results.forEach((r, idx) => {
          if (r.status === 'rejected') {
            failedIds.add(chunk[idx]);
            failures.push(r.reason instanceof Error ? r.reason.message : String(r.reason));
          }
        });
      }
      if (failedIds.size > 0) {
        setTasks(cur =>
          cur.map(t => (failedIds.has(t.id) && prevPrioById.has(t.id) ? { ...t, priority: prevPrioById.get(t.id)! } : t)),
        );
      }
      if (activeHost && clientRef.current) {
        scheduleRefreshTasksFromHost(clientRef.current, activeHost.hostId, 120);
      }
      if (failures.length > 0) {
        Alert.alert(
          '部分任务优先级修改失败',
          `失败 ${failures.length}/${cleanIds.length} 项：${failures[0]}`,
        );
      }
    },
    [activeHost, conn.state, callSpaceRouted, resolveTaskById, scheduleRefreshTasksFromHost, submitOfflineLedgerMutation],
  );

  const handleBatchCompleteTasks = useCallback(
    async (taskIds: string[]) => {
      const cleanIds = [...new Set(taskIds.filter(Boolean))];
      if (cleanIds.length === 0) return;
      if (!clientRef.current || conn.state !== 'connected') {
        const idSet = new Set(cleanIds);
        const nowMs = Date.now();
        const nowIso = new Date(nowMs).toISOString();
        const ops: MobileOfflineOpInput[] = [];
        const outboxItems: Array<{ action: string; payload: Record<string, unknown>; syncKey?: string }> = [];
        for (const tid of cleanIds) {
          const sk = String(resolveTaskById(tid)?.syncKey || '').trim() || undefined;
          if (sk) {
            ops.push({ entityType: 'task', entityKey: sk, field: 'lifecycle_bundle', opKind: 'set', value: { st: 'done' }, nowMs });
          }
          outboxItems.push({
            action: 'mobile.closeTask',
            syncKey: sk,
            payload: { taskId: tid, ...(sk ? { syncKey: sk } : {}) },
          });
        }
        await submitOfflineLedgerMutation({
          action: 'mobile.closeTask',
          payload: outboxItems[0].payload,
          syncKey: outboxItems[0].syncKey,
          ops,
          outboxItems,
          optimisticTasks: list =>
            list.map(t => (idSet.has(t.id) ? { ...t, status: 'done' as const, updatedAt: nowIso } : t)),
        }).catch(() => {});
        return;
      }
      const failures: string[] = [];
      const CONCURRENCY = 4;
      for (let i = 0; i < cleanIds.length; i += CONCURRENCY) {
        const chunk = cleanIds.slice(i, i + CONCURRENCY);
        const results = await Promise.allSettled(
          chunk.map(tid => {
            const matched = resolveTaskById(tid);
            return callSpaceRouted(
              'mobile.closeTask',
              { taskId: tid },
              matched ? { task: matched } : undefined,
              { idempotent: true, timeoutMs: 20_000 },
            );
          }),
        );
        for (const r of results) {
          if (r.status === 'rejected') {
            failures.push(r.reason instanceof Error ? r.reason.message : String(r.reason));
          }
        }
      }
      if (activeHost && clientRef.current) {
        scheduleRefreshTasksFromHost(clientRef.current, activeHost.hostId, 120);
      }
      if (failures.length > 0) {
        Alert.alert(
          '部分任务标记完成失败',
          `失败 ${failures.length}/${cleanIds.length} 项：${failures[0]}`,
        );
      }
    },
    [activeHost, conn.state, callSpaceRouted, resolveTaskById, scheduleRefreshTasksFromHost, submitOfflineLedgerMutation],
  );

  const handleAddTaskComment = useCallback(
    async (content: string, replyTo?: { id?: string; author?: string; snippet?: string }) => {
      if (!clientRef.current || !selectedTask) return;
      const cur = selectedTask;
      try {
        const res = await callSpaceRouted<{ comment?: TaskCommentItem }>(
          'mobile.addTaskComment',
          {
            taskId: cur.id,
            content,
            replyToId: replyTo?.id || '',
            replyToAuthor: replyTo?.author || '',
            replyToSnippet: replyTo?.snippet || '',
          },
          { task: cur },
          { idempotent: true, timeoutMs: 25_000 },
        );
        const detRes = await callSpaceRouted<{ task?: MobileTaskDetail } | MobileTaskDetail>(
          'mobile.getTaskDetail',
          { taskId: cur.id },
          { task: cur },
        );
        const det = (detRes as { task?: MobileTaskDetail })?.task || (detRes as MobileTaskDetail);
        if (det?.id) {
          setSelectedTask(alignTaskDetailToLocalId(det, cur.id, cur.syncKey));
        } else if (res?.comment) {
          setSelectedTask(prev =>
            prev ? { ...prev, comments: [...(prev.comments || []), res.comment!] } : prev,
          );
        }
      } catch (e) {
        Alert.alert('发布评论失败', e instanceof Error ? e.message : String(e));
        throw e;
      }
    },
    [selectedTask, callSpaceRouted],
  );

  const handleEditTaskComment = useCallback(
    async (commentId: string, content: string) => {
      if (!clientRef.current || !selectedTask) return;
      const cur = selectedTask;
      try {
        const res = await callSpaceRouted<{ comment?: TaskCommentItem; notice?: string }>(
          'mobile.editTaskComment',
          { taskId: cur.id, commentId, content },
          { task: cur },
          { idempotent: true, timeoutMs: 25_000 },
        );
        const detRes = await callSpaceRouted<{ task?: MobileTaskDetail } | MobileTaskDetail>(
          'mobile.getTaskDetail',
          { taskId: cur.id },
          { task: cur },
        );
        const det = (detRes as { task?: MobileTaskDetail })?.task || (detRes as MobileTaskDetail);
        if (det?.id) setSelectedTask(alignTaskDetailToLocalId(det, cur.id, cur.syncKey));
        if (res?.notice) Alert.alert('提示', res.notice);
      } catch (e) {
        Alert.alert('修改评论失败', e instanceof Error ? e.message : String(e));
        throw e;
      }
    },
    [selectedTask, callSpaceRouted],
  );

  const handleDeleteTaskComment = useCallback(
    async (commentId: string) => {
      if (!clientRef.current || !selectedTask) return;
      const cur = selectedTask;
      try {
        const res = await callSpaceRouted<{ notice?: string }>(
          'mobile.deleteTaskComment',
          { taskId: cur.id, commentId },
          { task: cur },
          { idempotent: true, timeoutMs: 25_000 },
        );
        const detRes = await callSpaceRouted<{ task?: MobileTaskDetail } | MobileTaskDetail>(
          'mobile.getTaskDetail',
          { taskId: cur.id },
          { task: cur },
        );
        const det = (detRes as { task?: MobileTaskDetail })?.task || (detRes as MobileTaskDetail);
        if (det?.id) setSelectedTask(alignTaskDetailToLocalId(det, cur.id, cur.syncKey));
        if (res?.notice) Alert.alert('提示', res.notice);
      } catch (e) {
        Alert.alert('删除评论失败', e instanceof Error ? e.message : String(e));
      }
    },
    [selectedTask, callSpaceRouted],
  );

  const handleLoadDingTalkContext = useCallback(async (taskId: string) => {
    if (!clientRef.current) return null;
    return clientRef.current.call<DingTalkReplyContext>(
      'mobile.getDingTalkReplyContext',
      { taskId },
      { timeoutMs: 20_000 },
    );
  }, []);

  const handleLoadDingTalkDirectory = useCallback(async (refresh: boolean) => {
    if (!clientRef.current) return null;
    return clientRef.current.call<DingTalkDirectory>(
      'mobile.listDingTalkDirectory',
      { refresh },
      { timeoutMs: 20_000 },
    );
  }, []);

  const handleSearchDingTalkGroups = useCallback(async (query: string) => {
    if (!clientRef.current) return [];
    const res = await clientRef.current.call<DingTalkGroupOption[]>(
      'mobile.searchDingTalkGroups',
      { query },
      { timeoutMs: 15_000 },
    );
    return Array.isArray(res) ? res : [];
  }, []);

  const handleLoadDingTalkGroupMembers = useCallback(async (groupId: string, groupName: string) => {
    if (!clientRef.current) return [];
    const res = await clientRef.current.call<DingTalkPersonOption[]>(
      'mobile.listDingTalkGroupMembers',
      { groupId, groupName },
      { timeoutMs: 20_000 },
    );
    return Array.isArray(res) ? res : [];
  }, []);

  const handlePolishDingTalkReply = useCallback(async (req: PolishReplyRequest) => {
    if (!clientRef.current) throw new Error('未连接到桌面端');
    return clientRef.current.call<PolishReplyResult>(
      'mobile.polishDingTalkReply',
      req as unknown as Record<string, unknown>,
      { timeoutMs: 65_000 },
    );
  }, []);

  const handleLoadDingTalkVoiceProfile = useCallback(async () => {
    if (!clientRef.current) return null;
    try {
      return await clientRef.current.call<DingTalkVoiceProfile>('mobile.getDingTalkVoiceProfile', {}, { timeoutMs: 12_000 });
    } catch {
      return null;
    }
  }, []);

  const handleLearnDingTalkVoice = useCallback(async () => {
    if (!clientRef.current) throw new Error('未连接到桌面端');
    return clientRef.current.call<DingTalkVoiceProfile>('mobile.learnDingTalkVoice', { force: true }, { timeoutMs: 95_000 });
  }, []);

  const handleSendDingTalkReply = useCallback(async (req: DingTalkReplyRequest) => {
    if (!clientRef.current) throw new Error('未连接到桌面端');
    return clientRef.current.call<DingTalkReplyResult>(
      'mobile.sendDingTalkReply',
      req as unknown as Record<string, unknown>,
      { idempotent: true, timeoutMs: 35_000 },
    );
  }, []);

  const handleSubmitCR = async (
    opinion: 'PASS' | 'COMMENT_ONLY' | 'NOT_PASS',
    summary: string,
    findings: CodeReviewFinding[],
    opts?: { commentFormat?: 'inline_and_summary' | 'global_only'; asDraft?: boolean },
  ): Promise<boolean> => {
    if (!clientRef.current || !selectedCR) return false;
    setBusy(true);
    try {
      const res = await clientRef.current.call<{ items?: CodeReviewItem[]; item?: CodeReviewItem }>(
        'mobile.submitCodeReview',
        {
          id: selectedCR.id,
          opinion,
          summary,
          findings,
          commentFormat: opts?.commentFormat || 'inline_and_summary',
          asDraft: Boolean(opts?.asDraft),
          lean: true,
        },
        { idempotent: true },
      );
      if (res?.items) setCodeReviews(res.items);
      if (res?.item) {
        rememberCRDetail(res.item);
        setSelectedCR(res.item);
      }
      return true;
    } catch (e) {
      Alert.alert('提交评审失败', e instanceof Error ? e.message : String(e));
      return false;
    } finally {
      setBusy(false);
    }
  };

  const handleOpenHostSwitcher = useCallback(() => setHostSheetOpen(true), []);

  const handleOpenQuickCreate = useCallback((presetDue?: string) => {
    setQuickCreatePresetDue(presetDue || '');
    setQuickCreateOpen(true);
  }, []);

  const handleRefreshTasksScreen = useCallback(async () => {
    setRefreshing(true);
    try {
      const hostId = activeHost?.hostId || '';
      if (clientRef.current && hostId && connStateRef.current === 'connected') {
        await refreshAllFromHost(clientRef.current, hostId);
      } else {
        await refreshTasksFromOfflineMailbox();
      }
    } finally {
      setRefreshing(false);
    }
  }, [activeHost?.hostId, refreshAllFromHost, refreshTasksFromOfflineMailbox]);

  const handleSyncSourcesScreen = useCallback(async () => {
    const hostId = activeHost?.hostId || '';
    if (!clientRef.current || !hostId || connStateRef.current !== 'connected') return;
    setSyncingSources(true);
    try {
      await clientRef.current.call('mobile.syncSources', {});
      await refreshAllFromHost(clientRef.current, hostId);
    } catch (e) {
      Alert.alert('同步来源失败', e instanceof Error ? e.message : String(e));
    } finally {
      setSyncingSources(false);
    }
  }, [activeHost?.hostId, refreshAllFromHost]);

  const handleDispatchTasksFromList = useCallback((list: MobileTaskSummary[], stId?: string) => {
    setDispatchStationId(stId);
    setDispatchTargets(list);
  }, []);

  const handleQuickCloseTask = useCallback(
    async (taskItem: MobileTaskSummary) => {
      const sk = String(taskItem.syncKey || '').trim();
      if (!clientRef.current || connStateRef.current !== 'connected') {
        const nowMs = Date.now();
        const nowIso = new Date(nowMs).toISOString();
        try {
          await submitOfflineLedgerMutation({
            action: 'mobile.closeTask',
            payload: { taskId: taskItem.id, ...(sk ? { syncKey: sk } : {}) },
            syncKey: sk || undefined,
            ops: sk
              ? [{ entityType: 'task', entityKey: sk, field: 'lifecycle_bundle', opKind: 'set', value: { st: 'done' }, nowMs }]
              : undefined,
            optimisticTasks: list =>
              list.map(t => (t.id === taskItem.id ? { ...t, status: 'done' as const, updatedAt: nowIso } : t)),
          });
        } catch (e) {
          Alert.alert('离线标记完成失败', e instanceof Error ? e.message : String(e));
        }
        return;
      }
      try {
        await callSpaceRouted('mobile.closeTask', { taskId: taskItem.id }, { task: taskItem }, { idempotent: true });
        if (activeHost?.hostId && clientRef.current) scheduleRefreshTasksFromHost(clientRef.current, activeHost.hostId, 120);
      } catch (e) {
        Alert.alert('标记完成失败', e instanceof Error ? e.message : String(e));
      }
    },
    [activeHost?.hostId, callSpaceRouted, scheduleRefreshTasksFromHost, submitOfflineLedgerMutation],
  );

  const handleQuickToggleShelve = useCallback(
    async (taskItem: MobileTaskSummary) => {
      const sk = String(taskItem.syncKey || '').trim();
      const isShelved = taskItem.status === 'shelved';
      const act = isShelved ? 'mobile.unshelveTask' : 'mobile.shelveTask';
      if (!clientRef.current || connStateRef.current !== 'connected') {
        const nowMs = Date.now();
        const nowIso = new Date(nowMs).toISOString();
        const nextSt = isShelved ? 'inbox' : 'shelved';
        try {
          await submitOfflineLedgerMutation({
            action: act,
            payload: { taskId: taskItem.id, ...(sk ? { syncKey: sk } : {}) },
            syncKey: sk || undefined,
            ops: sk
              ? [{ entityType: 'task', entityKey: sk, field: 'lifecycle_bundle', opKind: 'set', value: { st: nextSt }, nowMs }]
              : undefined,
            optimisticTasks: list =>
              list.map(t => (t.id === taskItem.id ? { ...t, status: nextSt, updatedAt: nowIso } : t)),
          });
        } catch (e) {
          Alert.alert('离线操作失败', e instanceof Error ? e.message : String(e));
        }
        return;
      }
      try {
        await callSpaceRouted(act, { taskId: taskItem.id }, { task: taskItem }, { idempotent: true });
        if (activeHost?.hostId && clientRef.current) scheduleRefreshTasksFromHost(clientRef.current, activeHost.hostId, 120);
      } catch (e) {
        Alert.alert('操作失败', e instanceof Error ? e.message : String(e));
      }
    },
    [activeHost?.hostId, callSpaceRouted, scheduleRefreshTasksFromHost, submitOfflineLedgerMutation],
  );

  const handleQuickTogglePin = useCallback(
    async (taskItem: MobileTaskSummary) => {
      const sk = String(taskItem.syncKey || '').trim();
      if (!clientRef.current || connStateRef.current !== 'connected') {
        const nowMs = Date.now();
        const nowIso = new Date(nowMs).toISOString();
        const nextPinned = !Boolean(taskItem.pinned);
        try {
          await submitOfflineLedgerMutation({
            action: 'mobile.togglePinTask',
            payload: { taskId: taskItem.id, ...(sk ? { syncKey: sk } : {}) },
            syncKey: sk || undefined,
            ops: sk
              ? [{ entityType: 'task', entityKey: sk, field: 'pinned', opKind: 'set', value: nextPinned, nowMs }]
              : undefined,
            optimisticTasks: list =>
              list.map(t => (t.id === taskItem.id ? { ...t, pinned: nextPinned, updatedAt: nowIso } : t)),
          });
        } catch (e) {
          Alert.alert('离线置顶失败', e instanceof Error ? e.message : String(e));
        }
        return;
      }
      try {
        await callSpaceRouted('mobile.togglePinTask', { taskId: taskItem.id }, { task: taskItem }, { idempotent: true });
        if (activeHost?.hostId && clientRef.current) scheduleRefreshTasksFromHost(clientRef.current, activeHost.hostId, 120);
      } catch (e) {
        Alert.alert('置顶失败', e instanceof Error ? e.message : String(e));
      }
    },
    [activeHost?.hostId, callSpaceRouted, scheduleRefreshTasksFromHost, submitOfflineLedgerMutation],
  );

  const handleQuickToggleStar = useCallback(
    async (taskItem: MobileTaskSummary) => {
      const sk = String(taskItem.syncKey || '').trim();
      const prevStarred = Boolean(taskItem.starred);
      const nextStarred = !prevStarred;
      if (!clientRef.current || connStateRef.current !== 'connected') {
        const nowMs = Date.now();
        const nowIso = new Date(nowMs).toISOString();
        try {
          await submitOfflineLedgerMutation({
            action: 'mobile.toggleStarTask',
            payload: { taskId: taskItem.id, starred: nextStarred, ...(sk ? { syncKey: sk } : {}) },
            syncKey: sk || undefined,
            ops: sk
              ? [{ entityType: 'task', entityKey: sk, field: 'starred', opKind: 'set', value: nextStarred, nowMs }]
              : undefined,
            optimisticTasks: list =>
              list.map(t => (t.id === taskItem.id ? { ...t, starred: nextStarred, updatedAt: nowIso } : t)),
            optimisticDetail: prev =>
              prev && prev.id === taskItem.id ? { ...prev, starred: nextStarred } : prev,
          });
        } catch (e) {
          Alert.alert('离线收藏失败', e instanceof Error ? e.message : String(e));
        }
        return;
      }
      applyOptimisticTaskUpdate(
        list => list.map(t => (t.id === taskItem.id ? { ...t, starred: nextStarred } : t)),
        prev => (prev && prev.id === taskItem.id ? { ...prev, starred: nextStarred } : prev),
      );
      try {
        await callSpaceRouted(
          'mobile.toggleStarTask',
          { taskId: taskItem.id, starred: nextStarred, lean: true },
          { task: taskItem },
          { idempotent: true },
        );
        if (activeHost?.hostId && clientRef.current) scheduleRefreshTasksFromHost(clientRef.current, activeHost.hostId, 120);
      } catch (e) {
        applyOptimisticTaskUpdate(
          list => list.map(t => (t.id === taskItem.id ? { ...t, starred: prevStarred } : t)),
          prev => (prev && prev.id === taskItem.id ? { ...prev, starred: prevStarred } : prev),
        );
        Alert.alert('收藏失败', e instanceof Error ? e.message : String(e));
      }
    },
    [activeHost?.hostId, applyOptimisticTaskUpdate, callSpaceRouted, scheduleRefreshTasksFromHost, submitOfflineLedgerMutation],
  );

  const handleQuickReopenTask = useCallback(
    async (taskItem: MobileTaskSummary) => {
      const sk = String(taskItem.syncKey || '').trim();
      if (!clientRef.current || connStateRef.current !== 'connected') {
        const nowMs = Date.now();
        const nowIso = new Date(nowMs).toISOString();
        try {
          await submitOfflineLedgerMutation({
            action: 'mobile.reopenTask',
            payload: { taskId: taskItem.id, ...(sk ? { syncKey: sk } : {}) },
            syncKey: sk || undefined,
            ops: sk
              ? [{ entityType: 'task', entityKey: sk, field: 'lifecycle_bundle', opKind: 'set', value: { st: 'inbox' }, nowMs }]
              : undefined,
            optimisticTasks: list =>
              list.map(t => (t.id === taskItem.id ? { ...t, status: 'inbox' as const, updatedAt: nowIso } : t)),
          });
        } catch (e) {
          Alert.alert('离线重新打开失败', e instanceof Error ? e.message : String(e));
        }
        return;
      }
      try {
        await callSpaceRouted('mobile.reopenTask', { taskId: taskItem.id }, { task: taskItem }, { idempotent: true });
        if (activeHost?.hostId && clientRef.current) scheduleRefreshTasksFromHost(clientRef.current, activeHost.hostId, 120);
      } catch (e) {
        Alert.alert('重新打开失败', e instanceof Error ? e.message : String(e));
      }
    },
    [activeHost?.hostId, callSpaceRouted, scheduleRefreshTasksFromHost, submitOfflineLedgerMutation],
  );

  const devicePubFp = identity ? pubKeyFingerprint(identity.pub) : '';
  const showWelcome = Boolean(identity) && !pairOpen && hosts.length === 0;
  const showScanner = Boolean(identity) && pairOpen;

  const openTaskById = useCallback(
    async (taskId: string, fallbackTitle?: string) => {
      if (!taskId) return;
      const hit = tasksRef.current.find(x => x.id === taskId);
      if (hit) {
        await openTaskDetail(hit);
        return;
      }
      if (!clientRef.current || connStateRef.current !== 'connected') {
        Alert.alert('暂无法打开任务', '桌面端未在线，无法拉取该任务详情。');
        return;
      }
      const reqSeq = ++detailReqSeqRef.current;
      const reqTaskId = taskId;
      selectedTaskIdRef.current = reqTaskId;
      setSelectedTask({
        id: taskId,
        title: fallbackTitle || '正在加载任务详情…',
        st: 'running',
      });
      clearTaskScreen();
      if (taskScreenRemoteNoticeRef.current !== null) setTaskScreenRemoteNotice(null);
      lastWsScreenAtRef.current = 0;
      lastWsScreenContentAtRef.current = 0;
      try {
        const detailReqStartedAt = Date.now();
        const res = await clientRef.current.call<{ task?: MobileTaskDetail } | MobileTaskDetail>(
          'mobile.getTaskDetail',
          { taskId },
        );
        if (detailReqSeqRef.current !== reqSeq || selectedTaskIdRef.current !== reqTaskId) return;
        const det = (res as { task?: MobileTaskDetail })?.task || (res as MobileTaskDetail);
        if (det?.id) {
          setSelectedTask(det);
          if (det.liveScreen) {
            const snap = getTaskScreenSnapshot();
            const wsFresher =
              lastWsScreenContentAtRef.current > detailReqStartedAt &&
              snap.taskId === det.id &&
              snap.text.length > 0;
            if (!wsFresher) {
              setTaskScreenFull(det.id, det.liveScreen, Date.now());
            }
          }
          if (det.st === 'running' || det.st === 'needs_me' || det.st === 'queued') {
            const reqStartedAt = Date.now();
            void callSpaceRouted<{
              screen?: string;
              remoteReachable?: boolean;
              remoteError?: string;
              remoteHostName?: string;
            }>(
              'mobile.getTaskScreen',
              { taskId: det.id },
              { task: det },
              { timeoutMs: 8000 },
            )
              .then(sr => {
                if (detailReqSeqRef.current !== reqSeq || selectedTaskIdRef.current !== reqTaskId) return;
                applyTaskScreenResponse(det.id, sr, { reqStartedAt });
              })
              .catch(() => {});
          }
        } else {
          setSelectedTask(null);
          Alert.alert('未找到关联任务', '该执行记录对应的任务可能已被删除或归档。');
        }
      } catch (err) {
        if (detailReqSeqRef.current !== reqSeq || selectedTaskIdRef.current !== reqTaskId) return;
        setSelectedTask(null);
        Alert.alert('打开任务失败', err instanceof Error ? err.message : String(err));
      }
    },
    [openTaskDetail, callSpaceRouted, applyTaskScreenResponse],
  );

  const reloadSelectedTaskDetail = useCallback(
    async (taskId: string, opts?: { navigate?: boolean }) => {
      if (!clientRef.current || !taskId) return;
      const isNavigate = Boolean(opts?.navigate);
      if (!isNavigate && selectedTaskIdRef.current !== taskId) return;
      const reqSeq = ++detailReqSeqRef.current;
      const detailReqStartedAt = Date.now();
      if (isNavigate) {
        selectedTaskIdRef.current = taskId;
      }
      try {
        const curSel = selectedTaskRef.current;
        const syncKey =
          (curSel?.id === taskId ? curSel.syncKey : undefined) ||
          tasksRef.current.find(t => t.id === taskId)?.syncKey;
        const res = await clientRef.current.call<{ task?: MobileTaskDetail } | MobileTaskDetail>(
          'mobile.getTaskDetail',
          { taskId, ...(syncKey ? { syncKey } : {}) },
        );
        if (detailReqSeqRef.current !== reqSeq || selectedTaskIdRef.current !== taskId) return;
        const det = (res as { task?: MobileTaskDetail })?.task || (res as MobileTaskDetail);
        if (det?.id) {
          const aligned = isMatchingTaskDetail(det, { id: taskId, syncKey })
            ? alignTaskDetailToLocalId(det, taskId, syncKey)
            : det;
          selectedTaskIdRef.current = aligned.id;
          setSelectedTask(aligned);
          if (isNavigate) {
            const snap = typeof getTaskScreenSnapshot === 'function' ? getTaskScreenSnapshot() : null;
            const wsFresher =
              typeof lastWsScreenContentAtRef !== 'undefined' &&
              lastWsScreenContentAtRef.current > detailReqStartedAt &&
              snap?.taskId === aligned.id &&
              (snap?.text?.length || 0) > 0;
            if (!wsFresher) {
              if (aligned.liveScreen) {
                setTaskScreenFull(aligned.id, aligned.liveScreen, Date.now());
              } else if (!snap || snap.taskId !== aligned.id) {
                clearTaskScreen();
              }
              lastWsScreenAtRef.current = 0;
              if (typeof lastWsScreenContentAtRef !== 'undefined') {
                lastWsScreenContentAtRef.current = 0;
              }
            }
            if (taskScreenRemoteNoticeRef.current !== null) setTaskScreenRemoteNotice(null);
            if (
              (aligned.st === 'running' || aligned.st === 'needs_me' || aligned.st === 'queued') &&
              typeof callSpaceRouted === 'function' &&
              typeof applyTaskScreenResponse === 'function'
            ) {
              const reqStartedAt = Date.now();
              void callSpaceRouted<{
                screen?: string;
                remoteReachable?: boolean;
                remoteError?: string;
                remoteHostName?: string;
              }>(
                'mobile.getTaskScreen',
                { taskId: aligned.id },
                { task: aligned },
                { timeoutMs: 8000 },
              )
                .then(sr => {
                  if (detailReqSeqRef.current !== reqSeq || selectedTaskIdRef.current !== aligned.id) return;
                  applyTaskScreenResponse(aligned.id, sr, { reqStartedAt });
                })
                .catch(() => {});
            }
          }
        } else if (isNavigate) {
          selectedTaskIdRef.current = selectedTaskRef.current?.id || '';
        }
      } catch {
        if (isNavigate && detailReqSeqRef.current === reqSeq && selectedTaskIdRef.current === taskId) {
          selectedTaskIdRef.current = selectedTaskRef.current?.id || '';
        }
      }
    },
    [callSpaceRouted, applyTaskScreenResponse],
  );

  // Derive handoffAvailable reactively from bootstrap.syncSpace + selectedTask state
  // (never reads spaceRouterRef.current during render).
  const handoffAvailable = useMemo(() => {
    const ownerId = (selectedTask?.ownerHostId || '').trim();
    if (!ownerId) return false;
    const peers = bootstrap?.syncSpace?.peers || [];
    if (peers.length === 0) return false;
    const ownerPeer = peers.find(p => p.hostId === ownerId);
    const ownerOnline =
      ownerId === activeHostId ? conn.state === 'connected' : Boolean(ownerPeer?.online);
    if (ownerOnline) return false;
    return peers.some(p => {
      if (!p.hostId || p.hostId === ownerId) return false;
      return p.hostId === activeHostId
        ? conn.state === 'connected'
        : Boolean(p.online) && p.connectEnabled !== false;
    });
  }, [selectedTask?.ownerHostId, bootstrap?.syncSpace, activeHostId, conn.state]);

  const handleHandoffTask = useCallback(async (): Promise<MobileHandoffTaskResult | null> => {
    if (!selectedTask) return null;
    const ownerId = (selectedTask.ownerHostId || '').trim();
    const peers = bootstrapRef.current?.syncSpace?.peers || [];
    const activeIsOnline =
      connStateRef.current === 'connected' && Boolean(activeHostId) && Boolean(clientRef.current);
    const activePeer = activeIsOnline
      ? peers.find(p => p.hostId === activeHostId) || {
          hostId: activeHostId,
          hostName: activeHost?.hostName || activeHostId,
          online: true,
        }
      : null;
    const targetPeer =
      activePeer && activePeer.hostId !== ownerId
        ? activePeer
        : peers.find(p => p.online && p.connectEnabled !== false && p.hostId !== ownerId) ||
          (activePeer ? activePeer : peers.find(p => p.online && p.connectEnabled !== false));

    if (!targetPeer) {
      Alert.alert('无法接管', '当前没有可用的在线电脑，请先确保至少一台电脑在线。');
      return null;
    }

    setBusy(true);
    try {
      const payload: Record<string, unknown> = {
        taskId: selectedTask.id,
        ...(selectedTask.syncKey ? { syncKey: selectedTask.syncKey } : {}),
      };
      const isTargetActiveHost =
        targetPeer.hostId === activeHostId && Boolean(clientRef.current) && connStateRef.current === 'connected';
      let res: MobileHandoffTaskResult;
      let peerClient: ConnectClient | null = null;
      if (isTargetActiveHost && clientRef.current) {
        res = await clientRef.current.call<MobileHandoffTaskResult>('mobile.handoffTask', payload, {
          idempotent: true,
          timeoutMs: 30_000,
        });
      } else {
        peerClient = await getOrConnectPeerClient(targetPeer.hostId);
        if (!peerClient) {
          throw new Error(`无法连接到目标在线电脑（${targetPeer.hostName || targetPeer.hostId}）`);
        }
        res = await peerClient.call<MobileHandoffTaskResult>('mobile.handoffTask', payload, {
          idempotent: true,
          timeoutMs: 30_000,
        });
      }

      const nextTaskId = res?.taskId || selectedTask.id;
      const nextOwnerHostId = res?.ownerHostId || targetPeer.hostId;
      const nextOwnerHostName = res?.ownerHostName || targetPeer.hostName || selectedTask.ownerHostName;
      if (selectedTaskIdRef.current === selectedTask.id) {
        selectedTaskIdRef.current = nextTaskId;
      }
      setSelectedTask(prev =>
        prev && prev.id === selectedTask.id
          ? {
              ...prev,
              id: nextTaskId,
              ownerHostId: nextOwnerHostId,
              ownerHostName: nextOwnerHostName,
              workspacePath: res?.worktreePath || prev.workspacePath,
            }
          : prev,
      );

      if (isTargetActiveHost) {
        const refreshOps: Promise<unknown>[] = [reloadSelectedTaskDetail(nextTaskId)];
        if (activeHost && clientRef.current && connStateRef.current === 'connected') {
          refreshOps.push(refreshAllFromHost(clientRef.current, activeHost.hostId));
        }
        await Promise.all(refreshOps);
      } else {
        const refreshOps: Promise<unknown>[] = [];
        if (peerClient && nextTaskId) {
          refreshOps.push(
            peerClient
              .call<{ task?: MobileTaskDetail } | MobileTaskDetail>('mobile.getTaskDetail', {
                taskId: nextTaskId,
              })
              .then(detailRes => {
                const det =
                  (detailRes as { task?: MobileTaskDetail })?.task || (detailRes as MobileTaskDetail);
                if (det?.id) {
                  setSelectedTask(prev =>
                    prev && (prev.id === nextTaskId || prev.id === selectedTask.id)
                      ? {
                          ...det,
                          ownerHostId: det.ownerHostId || nextOwnerHostId,
                          ownerHostName: det.ownerHostName || nextOwnerHostName,
                          workspacePath: det.workspacePath || res?.worktreePath || prev.workspacePath,
                        }
                      : prev,
                  );
                }
              })
              .catch(() => {}),
          );
        }
        if (activeHost && clientRef.current && connStateRef.current === 'connected') {
          refreshOps.push(refreshAllFromHost(clientRef.current, activeHost.hostId));
        }
        if (refreshOps.length > 0) {
          await Promise.all(refreshOps);
        }
      }

      return {
        ok: res?.ok !== false,
        taskId: nextTaskId,
        worktreePath: res?.worktreePath,
        handoffContext: res?.handoffContext,
        ownerHostId: nextOwnerHostId,
        ownerHostName: nextOwnerHostName,
      };
    } catch (err) {
      Alert.alert('接管失败', err instanceof Error ? err.message : String(err));
      return null;
    } finally {
      setBusy(false);
    }
  }, [
    selectedTask,
    activeHostId,
    activeHost,
    getOrConnectPeerClient,
    reloadSelectedTaskDetail,
    refreshAllFromHost,
  ]);

  const handleCloseTaskDetail = useCallback(() => {
    detailReqSeqRef.current++;
    selectedTaskIdRef.current = '';
    clearTaskScreen();
    setLoadingTaskDetail(false);
    if (taskScreenRemoteNoticeRef.current !== null) setTaskScreenRemoteNotice(null);
    setSelectedTask(null);
  }, []);

  const chatContextRefSuggestion = useMemo(() => {
    if (selectedTask) {
      return {
        kind: 'task' as const,
        id: selectedTask.id,
        label:
          selectedTask.externalId &&
          /^[A-Z0-9]{2,10}-\d+$/.test(selectedTask.externalId.trim()) &&
          !selectedTask.title.includes(selectedTask.externalId)
            ? `${selectedTask.externalId} ${selectedTask.title}`.slice(0, 44)
            : selectedTask.title.slice(0, 44),
        sub: selectedTask.sourceProject || selectedTask.st || '',
      };
    }
    if (selectedCR) {
      return {
        kind: 'codereview' as const,
        id: selectedCR.id,
        label: `${selectedCR.repoName} #${selectedCR.localId} ${selectedCR.title}`.slice(0, 44),
        sub: selectedCR.authorName || '',
      };
    }
    return null;
  }, [
    selectedTask?.id,
    selectedTask?.externalId,
    selectedTask?.title,
    selectedTask?.sourceProject,
    selectedTask?.st,
    selectedCR?.id,
    selectedCR?.repoName,
    selectedCR?.localId,
    selectedCR?.title,
    selectedCR?.authorName,
  ]);

  const handleCloseCRDetail = useCallback(() => {
    crDetailReqSeqRef.current += 1;
    crDiffReqIdRef.current += 1;
    selectedCRIdRef.current = null;
    setSelectedCR(null);
    setLoadingCRDetail(false);
    setCrDiffText(null);
    setCrDiffError('');
    setLoadingCRDiff(false);
  }, []);

  const handleSelectCR = useCallback(
    (it: CodeReviewItem) => {
      crDiffReqIdRef.current += 1;
      selectedCRIdRef.current = it.id;
      const cached = crDetailCacheRef.current.get(it.id);
      const initial = cached ? mergeLeanCodeReviewIntoDetail(cached, it) : it;
      const needsHydrate = Boolean(
        connStateRef.current === 'connected' &&
          (!cached ||
            cached.updatedAt !== it.updatedAt ||
            cached.status !== it.status ||
            (!initial.files?.length && (initial.changedFiles || 0) > 0) ||
            !initial.changeBrief),
      );
      setCrDiffText(initial.diffPreview || null);
      setCrDiffError('');
      setLoadingCRDiff(false);
      setSelectedCR(initial);
      if (needsHydrate) {
        void hydrateSelectedCRDetail(it.id, { showLoading: !cached });
      } else {
        setLoadingCRDetail(false);
      }
    },
    [hydrateSelectedCRDetail],
  );

  const hasDetailOverlay = Boolean(selectedTask || selectedCR);

  return (
    <SafeAreaProvider>
      <OverlayPortalProvider>
      <PreviewProvider
        callRpc={callPreviewRpc}
        online={conn.state === 'connected'}
        defaultTaskId={selectedTask?.id || ''}
      >
        <LiquidBackdrop theme={theme}>
          <StatusBar style={resolvedDark ? 'light' : 'dark'} />
          {showScanner && identity ? (
            <PairScannerScreen
              theme={theme}
              devicePub={identity.pub}
              initialMode={pairMode}
              onCancel={() => setPairOpen(false)}
              onPair={handlePair}
            />
          ) : (
          <SafeAreaView style={styles.safe} edges={['top', 'bottom']}>

          {showWelcome ? (
            <WelcomeScreen
              theme={theme}
              onStartScan={() => {
                setPairMode('scan');
                setPairOpen(true);
              }}
              onStartPaste={() => {
                setPairMode('paste');
                setPairOpen(true);
              }}
            />
          ) : (
            <>
              {selectedTask && (
                <Animated.View
                  style={[
                    styles.content,
                    { opacity: screenFade, transform: [{ translateX: screenShift }] },
                  ]}
                >
                <DetailErrorBoundary resetKey={`task:${selectedTask.id}`} theme={theme} onBack={handleCloseTaskDetail}>
                <TaskDetailScreen
            key={selectedTask.id}
            theme={theme}
            task={selectedTask}
            loadingDetail={loadingTaskDetail}
            online={conn.state === 'connected'}
            offlineMailboxMode={offlineMailboxMode}
            canOfflineMutate={Boolean(activeHost)}
            screenText=""
            loadingScreen={loadingScreen}
            lastScreenUpdatedAt={undefined}
            remoteScreenOffline={taskScreenRemoteNotice?.remoteReachable === false}
            remoteScreenError={taskScreenRemoteNotice?.remoteError}
            busy={busy}
            onBack={handleCloseTaskDetail}
            onOpenChat={() => setChatOpen(true)}
            onLoadScreen={async () => {
              const taskId = selectedTask.id;
              if (!clientRef.current || connStateRef.current !== 'connected') {
                if (selectedTaskIdRef.current === taskId) {
                  setLoadingScreen(false);
                  applyTaskScreenResponse(taskId, {
                    remoteReachable: false,
                    remoteError: '当前处于离线状态，恢复连接后可查看实时终端',
                  });
                }
                return;
              }
              setLoadingScreen(true);
              try {
                const reqStartedAt = Date.now();
                const res = await callSpaceRouted<{
                  screen?: string;
                  remoteReachable?: boolean;
                  remoteError?: string;
                  remoteHostName?: string;
                }>(
                  'mobile.getTaskScreen',
                  { taskId },
                  { task: selectedTask },
                );
                if (selectedTaskIdRef.current !== taskId) return;
                applyTaskScreenResponse(taskId, res, { allowEmptyScreen: true, reqStartedAt });
              } catch (e) {
                if (selectedTaskIdRef.current === taskId) {
                  applyTaskScreenResponse(taskId, {
                    remoteReachable: false,
                    remoteError: e instanceof Error ? e.message : String(e),
                  });
                }
              } finally {
                if (selectedTaskIdRef.current === taskId) {
                  setLoadingScreen(false);
                }
              }
            }}
            handoffAvailable={handoffAvailable}
            spacePeers={bootstrap?.syncSpace?.peers || EMPTY_PEERS}
            memberAliases={bootstrap?.syncSpace?.memberAliases || bootstrap?.memberAliases || null}
            onHandoffTask={handleHandoffTask}
            onOpenDispatch={() => {
              setDispatchStationId(undefined);
              setDispatchTargets([
                {
                  id: selectedTask.id,
                  title: selectedTask.title,
                  status: selectedTask.st,
                  source: selectedTask.source || 'local',
                  priority: selectedTask.priority ?? 0,
                  repoPath: selectedTask.repoPath,
                  stationId: selectedTask.bay,
                  model: selectedTask.model,
                  syncKey: selectedTask.syncKey,
                  ownerHostId: selectedTask.ownerHostId,
                  ownerHostName: selectedTask.ownerHostName,
                  targetHostId: selectedTask.targetHostId,
                  updatedAt: '',
                  createdAt: '',
                },
              ]);
            }}
            onOpenSplit={() => {
              setSplitTargetTask(null);
              setSplitModalOpen(true);
            }}
            aiSplitEnabled={featurePrefs.aiSplitEnabled}
            splitRoles={bootstrap?.splitRoles}
            refreshingSplit={refreshingSplit}
            syncingSplit={syncingSplit}
            onSyncSplitChildren={async () => {
              if (!clientRef.current || !selectedTask) return;
              setSyncingSplit(true);
              try {
                const res = await clientRef.current.call<{
                  addedCount?: number;
                  updatedCount?: number;
                  totalCount?: number;
                }>(
                  'mobile.syncSplitChildrenFromYunxiao',
                  { taskId: selectedTask.id },
                  { idempotent: true, timeoutMs: 40_000 },
                );
                await reloadSelectedTaskDetail(selectedTask.id);
                if (activeHost) {
                  void refreshAllFromHost(clientRef.current, activeHost.hostId);
                }
                const added = Number(res?.addedCount || 0);
                const updated = Number(res?.updatedCount || 0);
                if (added === 0 && updated === 0) {
                  Alert.alert('同步完成', '云效该需求下暂无关联 SUB 子单');
                }
              } catch (e) {
                Alert.alert('同步云效子单失败', e instanceof Error ? e.message : String(e));
              } finally {
                setSyncingSplit(false);
              }
            }}
            onRefreshSplitChildren={async () => {
              if (!clientRef.current || !selectedTask) return;
              setRefreshingSplit(true);
              try {
                await clientRef.current.call('mobile.refreshSplitChildren', { taskId: selectedTask.id });
                await reloadSelectedTaskDetail(selectedTask.id);
              } catch (e) {
                Alert.alert('刷新进度失败', e instanceof Error ? e.message : String(e));
              } finally {
                setRefreshingSplit(false);
              }
            }}
            onRetrySplitChild={async childId => {
              if (!clientRef.current || !selectedTask) return;
              setBusy(true);
              try {
                await clientRef.current.call(
                  'mobile.retrySplitChildYunxiao',
                  { taskId: selectedTask.id, childId },
                  { idempotent: true, timeoutMs: 45_000 },
                );
                await reloadSelectedTaskDetail(selectedTask.id);
              } catch (e) {
                Alert.alert('重试建单失败', e instanceof Error ? e.message : String(e));
              } finally {
                setBusy(false);
              }
            }}
            onRemoveSplitChild={async childId => {
              if (!clientRef.current || !selectedTask) return;
              setBusy(true);
              try {
                await clientRef.current.call('mobile.removeSplitChild', { taskId: selectedTask.id, childId });
                await reloadSelectedTaskDetail(selectedTask.id);
              } catch (e) {
                Alert.alert('移除记录失败', e instanceof Error ? e.message : String(e));
              } finally {
                setBusy(false);
              }
            }}
            onJumpToTask={targetTaskId => {
              const hit = tasks.find(x => x.id === targetTaskId);
              if (hit) {
                void openTaskDetail(hit);
              } else {
                void reloadSelectedTaskDetail(targetTaskId, { navigate: true });
              }
            }}
            onOpenCheckpoint={() => setCpSheetOpen(true)}
            onQuickReplyCheckpointOption={opt => {
              if (!selectedTask) return;
              void handleTaskAction('mobile.replyCheckpoint', {
                taskId: selectedTask.id,
                options: [opt],
                answer: '',
              });
            }}
            onReviewAccept={() => void handleTaskAction('mobile.reviewAccept', { taskId: selectedTask.id })}
            onReviewRework={reason =>
              void handleTaskAction('mobile.reviewRework', { taskId: selectedTask.id, feedback: reason })
            }
            onCancelTurn={() => void handleTaskAction('mobile.cancelCurrentTurn', { taskId: selectedTask.id })}
            onAbortTask={() => void handleTaskAction('mobile.abortTask', { taskId: selectedTask.id })}
            onWithdrawQueued={() => void handleTaskAction('mobile.withdrawQueued', { taskId: selectedTask.id })}
            onCloseTask={() => void handleTaskAction('mobile.closeTask', { taskId: selectedTask.id })}
            onSendMessage={handleSendTaskMessage}
            taskMeta={taskMetaCache[selectedTask.id] || null}
            loadingMeta={loadingTaskMeta}
            currentUserId={bootstrap?.yunxiaoUserId}
            currentUserName={bootstrap?.yunxiaoUserName}
            dwsReady={bootstrap?.dwsReady}
            onFetchTaskMeta={handleFetchTaskMeta}
            onEditTask={handleEditTask}
            onPostponeTask={() => handlePostponeTasks([selectedTask.id])}
            onTogglePin={async () => {
              await handleTaskAction('mobile.togglePinTask', {
                taskId: selectedTask.id,
                pinned: !selectedTask.pinned,
              });
            }}
            onToggleStar={async () => {
              await handleTaskAction('mobile.toggleStarTask', {
                taskId: selectedTask.id,
                starred: !selectedTask.starred,
                lean: true,
              });
            }}
            onToggleShelve={async () => {
              if (selectedTask.st === 'shelved') {
                await handleTaskAction('mobile.unshelveTask', { taskId: selectedTask.id });
              } else {
                await handleTaskAction('mobile.shelveTask', { taskId: selectedTask.id });
              }
            }}
            onReopenTask={async () => {
              await handleTaskAction('mobile.reopenTask', { taskId: selectedTask.id });
            }}
            onArchiveTask={async () => {
              if (!selectedTask) return;
              if (!clientRef.current || conn.state !== 'connected') {
                await handleTaskAction('mobile.archiveTask', { taskId: selectedTask.id });
                return;
              }
              const tid = selectedTask.id;
              setBusy(true);
              try {
                await clientRef.current.call('mobile.archiveTask', { taskId: tid }, { idempotent: true });
                setSelectedTask(null);
              } catch (e) {
                Alert.alert('归档失败', e instanceof Error ? e.message : String(e));
                return;
              } finally {
                setBusy(false);
              }
              if (activeHost && clientRef.current) scheduleRefreshAllFromHost(clientRef.current, activeHost.hostId, 150);
            }}
            onAddComment={handleAddTaskComment}
            onEditComment={handleEditTaskComment}
            onDeleteComment={handleDeleteTaskComment}
            onSearchLinkableContexts={async (query, kind) => {
              if (!selectedTask || !clientRef.current) return [];
              const res = await callSpaceRouted<{ items?: import('./src/types').LinkedContextItem[] }>(
                'mobile.searchLinkableContexts',
                { taskId: selectedTask.id, query, kind },
                { task: selectedTask },
              );
              return Array.isArray(res?.items) ? res.items : [];
            }}
            onLinkContext={async ctxItem => {
              if (!selectedTask || !clientRef.current) return;
              try {
                const res = await callSpaceRouted<{ task?: MobileTaskDetail }>(
                  'mobile.linkContextToTask',
                  { taskId: selectedTask.id, context: ctxItem, lean: true },
                  { task: selectedTask },
                );
                if (res?.task) setSelectedTask(prev => (prev && prev.id === selectedTask.id ? { ...prev, ...res.task } : prev));
                if (activeHost && clientRef.current) scheduleRefreshTasksFromHost(clientRef.current, activeHost.hostId, 150);
              } catch (e) {
                Alert.alert('关联失败', e instanceof Error ? e.message : String(e));
              }
            }}
            onGetLinkedContextDetail={async contextId => {
              if (!selectedTask || !clientRef.current) return null;
              return callSpaceRouted<{
                context?: LinkedContextItem;
                mediaPreviews?: Array<{ id: string; name: string; kind: string; mimeType?: string; localPath?: string; dataUrl?: string; error?: string }>;
              }>(
                'mobile.getLinkedContextDetail',
                { taskId: selectedTask.id, contextId },
                { task: selectedTask },
                { timeoutMs: 25_000 },
              );
            }}
            onResolveLinkedContext={async (contextId, action) => {
              if (!selectedTask || !clientRef.current) return;
              try {
                const res = await callSpaceRouted<{ task?: MobileTaskDetail }>(
                  'mobile.resolveLinkedContext',
                  { taskId: selectedTask.id, contextId, action, lean: true },
                  { task: selectedTask },
                );
                if (res?.task) setSelectedTask(prev => (prev && prev.id === selectedTask.id ? { ...prev, ...res.task } : prev));
                if (activeHost && clientRef.current) scheduleRefreshTasksFromHost(clientRef.current, activeHost.hostId, 150);
              } catch (e) {
                Alert.alert('操作失败', e instanceof Error ? e.message : String(e));
              }
            }}
            onFeedLinkedContext={async contextId => {
              if (!selectedTask || !clientRef.current) return;
              try {
                const res = await callSpaceRouted<{ mode?: string; task?: MobileTaskDetail }>(
                  'mobile.feedLinkedContextToAgent',
                  { taskId: selectedTask.id, contextId: contextId || '', lean: true },
                  { task: selectedTask },
                );
                if (res?.task) setSelectedTask(prev => (prev && prev.id === selectedTask.id ? { ...prev, ...res.task } : prev));
                if (activeHost && clientRef.current) scheduleRefreshTasksFromHost(clientRef.current, activeHost.hostId, 150);
                const m = res?.mode;
                Alert.alert(
                  '已同步给智能体',
                  m === 'queued' ? '已排队，将在本轮结束后自动发给智能体。' : m === 'sent' ? '已发送给智能体继续处理。' : '已写入任务补充说明。',
                );
              } catch (e) {
                Alert.alert('发送失败', e instanceof Error ? e.message : String(e));
              }
            }}
            onLoadDingTalkContext={handleLoadDingTalkContext}
            onLoadDingTalkDirectory={handleLoadDingTalkDirectory}
            onSearchDingTalkGroups={handleSearchDingTalkGroups}
            onLoadDingTalkGroupMembers={handleLoadDingTalkGroupMembers}
            onPolishDingTalkReply={handlePolishDingTalkReply}
            onLoadDingTalkVoiceProfile={handleLoadDingTalkVoiceProfile}
            onLearnDingTalkVoice={handleLearnDingTalkVoice}
            onSendDingTalkReply={handleSendDingTalkReply}
            onDingTalkSent={() => {
              if (selectedTask) void reloadSelectedTaskDetail(selectedTask.id);
            }}
          />
          </DetailErrorBoundary>
          </Animated.View>
              )}

              {!selectedTask && selectedCR && (
          <Animated.View
            style={[
              styles.content,
              { opacity: screenFade, transform: [{ translateX: screenShift }] },
            ]}
          >
          <DetailErrorBoundary resetKey={`cr:${selectedCR.id}`} theme={theme} onBack={handleCloseCRDetail}>
          <CodeReviewDetailScreen
            theme={theme}
            item={selectedCR}
            tasks={tasks}
            repos={bootstrap?.repos || EMPTY_REPOS}
            activeHostId={activeHost?.hostId || ''}
            syncSpace={bootstrap?.syncSpace || null}
            memberAliases={bootstrap?.syncSpace?.memberAliases || bootstrap?.memberAliases || null}
            online={conn.state === 'connected'}
            diffText={crDiffText}
            diffError={crDiffError}
            loadingDiff={loadingCRDiff}
            loadingDetail={loadingCRDetail}
            submitting={busy}
            generatingBrief={Boolean(crBriefGeneratingIds[selectedCR.id])}
            linkSaving={Boolean(crLinkSavingIds[selectedCR.id])}
            onBack={handleCloseCRDetail}
            onOpenLinkedTask={taskId => {
              const target = tasks.find(t => t.id === taskId);
              if (target) {
                handleCloseCRDetail();
                void openTaskDetail(target);
              } else {
                Alert.alert('提示', '当前主机任务列表中未找到该任务');
              }
            }}
            onLinkTask={async (reviewId, taskId, workitemSerial) => {
              if (!clientRef.current || !reviewId || crLinkSavingIds[reviewId]) return null;
              setCrLinkSavingIds(prev => ({ ...prev, [reviewId]: true }));
              try {
                const res = await clientRef.current.call<{ item?: CodeReviewItem; items?: CodeReviewItem[] }>(
                  'mobile.linkCodeReviewTask',
                  { id: reviewId, taskId, workitemSerial, lean: true },
                  { timeoutMs: 25_000 },
                );
                if (Array.isArray(res?.items)) setCodeReviews(res.items);
                const next = res?.item || res?.items?.find(x => x.id === reviewId) || null;
                if (res?.item) rememberCRDetail(res.item);
                if (next && selectedCRIdRef.current === reviewId) {
                  setSelectedCR(prev =>
                    prev && prev.id === reviewId
                      ? res?.item
                        ? { ...prev, ...res.item }
                        : mergeLeanCodeReviewIntoDetail(prev, next)
                      : prev,
                  );
                }
                return next;
              } catch (e) {
                Alert.alert('关联需求失败', e instanceof Error ? e.message : String(e));
                return null;
              } finally {
                setCrLinkSavingIds(prev => {
                  if (!prev[reviewId]) return prev;
                  const copy = { ...prev };
                  delete copy[reviewId];
                  return copy;
                });
              }
            }}
            onGenerateBrief={async reviewId => {
              if (!clientRef.current || !reviewId || crBriefGeneratingIds[reviewId]) return;
              setCrBriefGeneratingIds(prev => ({ ...prev, [reviewId]: true }));
              try {
                const res = await clientRef.current.call<{ item?: CodeReviewItem; items?: CodeReviewItem[] }>(
                  'mobile.generateCodeReviewBrief',
                  { id: reviewId, lean: true },
                  { timeoutMs: 135_000 },
                );
                if (Array.isArray(res?.items)) setCodeReviews(res.items);
                const next = res?.item || res?.items?.find(x => x.id === reviewId);
                if (res?.item) rememberCRDetail(res.item);
                if (next && selectedCRIdRef.current === reviewId) {
                  setSelectedCR(prev =>
                    prev && prev.id === reviewId
                      ? res?.item
                        ? { ...prev, ...res.item }
                        : mergeLeanCodeReviewIntoDetail(prev, next)
                      : prev,
                  );
                }
              } catch (e) {
                Alert.alert('生成改动解读失败', e instanceof Error ? e.message : String(e));
              } finally {
                setCrBriefGeneratingIds(prev => {
                  if (!prev[reviewId]) return prev;
                  const copy = { ...prev };
                  delete copy[reviewId];
                  return copy;
                });
              }
            }}
            onLoadDiff={async () => {
              if (!clientRef.current || !selectedCR) return;
              const targetId = selectedCR.id;
              const reqId = ++crDiffReqIdRef.current;
              setLoadingCRDiff(true);
              setCrDiffError('');
              try {
                const res = await clientRef.current.call<{ item?: CodeReviewItem; repoPath?: string }>(
                  'mobile.getCodeReview',
                  {
                    id: targetId,
                  },
                );
                if (crDiffReqIdRef.current !== reqId || selectedCRIdRef.current !== targetId) return;
                if (res?.item) {
                  const nextItem =
                    res.repoPath && !res.item.repoPath ? { ...res.item, repoPath: res.repoPath } : res.item;
                  rememberCRDetail(nextItem);
                  setSelectedCR(prev => (prev && prev.id === targetId ? { ...prev, ...nextItem } : prev));
                }
                setCrDiffText(res?.item?.diffPreview || '');
              } catch (e) {
                if (crDiffReqIdRef.current !== reqId || selectedCRIdRef.current !== targetId) return;
                setCrDiffError(e instanceof Error ? e.message : String(e));
              } finally {
                if (crDiffReqIdRef.current === reqId) setLoadingCRDiff(false);
              }
            }}
            onLoadFileDiff={async filePath => {
              if (!clientRef.current || !selectedCR) throw new Error('未连接到桌面端');
              const res = await clientRef.current.call<{ file?: { diff?: string } }>(
                'mobile.getCodeReviewFileDiff',
                { id: selectedCR.id, filePath },
              );
              return res?.file?.diff || '';
            }}
            onSaveDraft={async (itemId, summary, findings) => {
              if (!clientRef.current || !itemId) return;
              await clientRef.current.call('mobile.saveCodeReviewDraft', {
                id: itemId,
                summary,
                findings,
              });
            }}
            onRerun={async extraInstruction => {
              if (!clientRef.current || !selectedCR || busy || crActionInFlightRef.current) return;
              const targetId = selectedCR.id;
              crActionInFlightRef.current = true;
              setBusy(true);
              try {
                const res = await clientRef.current.call<{ items?: CodeReviewItem[]; item?: CodeReviewItem }>(
                  'mobile.rerunCodeReview',
                  { id: targetId, extraInstruction: (extraInstruction || '').trim(), lean: true },
                  { idempotent: true },
                );
                if (res?.items) setCodeReviews(res.items);
                const next = res?.item || res?.items?.find(x => x.id === targetId);
                if (next && selectedCRIdRef.current === targetId) setSelectedCR(next);
              } catch (e) {
                Alert.alert('重新评审失败', e instanceof Error ? e.message : String(e));
              } finally {
                crActionInFlightRef.current = false;
                setBusy(false);
              }
            }}
            onStop={async () => {
              if (!clientRef.current || !selectedCR || busy || crActionInFlightRef.current) return;
              const targetId = selectedCR.id;
              crActionInFlightRef.current = true;
              setBusy(true);
              try {
                const res = await clientRef.current.call<{ items?: CodeReviewItem[]; item?: CodeReviewItem }>(
                  'mobile.stopCodeReview',
                  { id: targetId, lean: true },
                  { idempotent: true },
                );
                if (res?.items) setCodeReviews(res.items);
                const next = res?.item || res?.items?.find(x => x.id === targetId);
                if (next && selectedCRIdRef.current === targetId) setSelectedCR(next);
              } catch (e) {
                Alert.alert('停止评审失败', e instanceof Error ? e.message : String(e));
              } finally {
                crActionInFlightRef.current = false;
                setBusy(false);
              }
            }}
            onDismiss={async () => {
              if (!clientRef.current || !selectedCR || busy || crActionInFlightRef.current) return;
              const targetId = selectedCR.id;
              crActionInFlightRef.current = true;
              setBusy(true);
              try {
                const res = await clientRef.current.call<{ items?: CodeReviewItem[] }>(
                  'mobile.dismissCodeReview',
                  { id: targetId, lean: true },
                  { idempotent: true },
                );
                if (res?.items) setCodeReviews(res.items);
                if (selectedCRIdRef.current === targetId) handleCloseCRDetail();
              } catch (e) {
                Alert.alert('忽略失败', e instanceof Error ? e.message : String(e));
              } finally {
                crActionInFlightRef.current = false;
                setBusy(false);
              }
            }}
            onDelete={async () => {
              if (!clientRef.current || !selectedCR || busy || crActionInFlightRef.current) return;
              const targetId = selectedCR.id;
              crActionInFlightRef.current = true;
              setBusy(true);
              try {
                const res = await clientRef.current.call<{ items?: CodeReviewItem[] }>(
                  'mobile.deleteCodeReview',
                  { id: targetId, lean: true },
                  { idempotent: true },
                );
                if (res?.items) setCodeReviews(res.items);
                if (selectedCRIdRef.current === targetId) handleCloseCRDetail();
              } catch (e) {
                Alert.alert('删除失败', e instanceof Error ? e.message : String(e));
              } finally {
                crActionInFlightRef.current = false;
                setBusy(false);
              }
            }}
            onSubmit={handleSubmitCR}
          />
          </DetailErrorBoundary>
          </Animated.View>
              )}

              <TabKeepAliveSlot active={!hasDetailOverlay}>
                <View style={styles.content}>
                  {(mountedTabs.tasks || tab === 'tasks') && (
                    <TabKeepAliveSlot active={!hasDetailOverlay && tab === 'tasks'}>
                      <TasksScreen
                        active={!hasDetailOverlay && tab === 'tasks'}
                        theme={theme}
                  host={activeHost}
                  spaceHosts={hosts}
                  syncSpace={bootstrap?.syncSpace || null}
                  conn={conn}
                  tasks={tasks}
                  stations={bootstrap?.stations || EMPTY_STATIONS}
                  cachedAt={cachedAt}
                  pendingOutboxCount={pendingOutboxCount}
                  offlineMailboxMode={offlineMailboxMode}
                  refreshing={refreshing}
                  syncingSources={syncingSources}
                  onOpenHostSwitcher={handleOpenHostSwitcher}
                  navSignal={tasksNavSignal}
                  onOpenQuickCreate={handleOpenQuickCreate}
                  onRefresh={handleRefreshTasksScreen}
                  onSyncSources={handleSyncSourcesScreen}
                  onSelectTask={openTaskDetail}
                  onDispatchTasks={handleDispatchTasksFromList}
                  onPostponeTasks={handlePostponeTasks}
                  onBatchSetDue={handleBatchSetDue}
                  onBatchSetPriority={handleBatchSetPriority}
                  onBatchCompleteTasks={handleBatchCompleteTasks}
                  onQuickCloseTask={handleQuickCloseTask}
                  onQuickToggleShelve={handleQuickToggleShelve}
                  onQuickTogglePin={handleQuickTogglePin}
                  onQuickToggleStar={handleQuickToggleStar}
                  onQuickReopenTask={handleQuickReopenTask}
                  onReconnect={handleManualReconnect}
                      />
                    </TabKeepAliveSlot>
                  )}

                  {showSplitTab && (mountedTabs.split || tab === 'split') && (
                    <TabKeepAliveSlot active={!hasDetailOverlay && tab === 'split'}>
                      <SplitWorkbenchScreen
                        active={!hasDetailOverlay && tab === 'split'}
                  theme={theme}
                  tasks={tasks}
                  splitJobs={splitJobs}
                  activeHostId={activeHost?.hostId || ''}
                  syncSpace={bootstrap?.syncSpace || null}
                  memberAliases={bootstrap?.syncSpace?.memberAliases || bootstrap?.memberAliases || null}
                  online={conn.state === 'connected'}
                  refreshing={refreshing}
                  hasRepos={Boolean((bootstrap?.repos || EMPTY_REPOS).length > 0 || bootstrap?.defaultWorkspace)}
                  openingTaskId={openingSplitTaskId}
                  onRefresh={async () => {
                    if (!clientRef.current || !activeHost || connStateRef.current !== 'connected') return;
                    setRefreshing(true);
                    try {
                      await refreshAllFromHost(clientRef.current, activeHost.hostId);
                    } finally {
                      setRefreshing(false);
                    }
                  }}
                  onOpenTaskSplit={async taskId => {
                    if (!clientRef.current || openingSplitTaskRef.current) return;
                    openingSplitTaskRef.current = true;
                    setOpeningSplitTaskId(taskId);
                    try {
                      const res = await clientRef.current.call<{ task?: MobileTaskDetail } | MobileTaskDetail>(
                        'mobile.getTaskDetail',
                        { taskId },
                      );
                      const det = (res as { task?: MobileTaskDetail })?.task || (res as MobileTaskDetail);
                      if (det?.id) {
                        setSplitTargetTask(det);
                        setSplitModalOpen(true);
                      }
                    } catch (e) {
                      Alert.alert('打开拆单失败', e instanceof Error ? e.message : String(e));
                    } finally {
                      openingSplitTaskRef.current = false;
                      setOpeningSplitTaskId(null);
                    }
                  }}
                  onMergeStart={async (primaryTaskId, mergedTaskIds, opts) => {
                    if (!clientRef.current) throw new Error('尚未连接到桌面端');
                    const res = await clientRef.current.call<{ job?: any; jobs?: SplitJobSummary[] | null }>(
                      'mobile.startSplitJob',
                      {
                        taskId: primaryTaskId,
                        mergedTaskIds,
                        useAi: true,
                        mode: 'requirement',
                        freshReset: true,
                        inspectCode: opts.inspectCode,
                        codeInspectMode: opts.inspectCode ? 'auto' : '',
                      },
                      { timeoutMs: 30_000 },
                    );
                    if (res && 'jobs' in res) {
                      applySplitJobs(Array.isArray(res.jobs) ? res.jobs : []);
                    }
                  }}
                  onBatchStart={async (taskIds, opts) => {
                    if (!clientRef.current) throw new Error('尚未连接到桌面端');
                    const res = await clientRef.current.call<BatchSplitStartResult>(
                      'mobile.batchStartSplitJobs',
                      {
                        taskIds,
                        useAi: true,
                        mode: 'requirement',
                        inspectCode: opts.inspectCode,
                        codeInspectMode: opts.inspectCode ? 'auto' : '',
                      },
                      { idempotent: true, timeoutMs: 30_000 },
                    );
                    if (res && 'jobs' in res) {
                      applySplitJobs(Array.isArray(res.jobs) ? res.jobs : []);
                    }
                    return res;
                  }}
                  onCancelJob={async taskId => {
                    if (!clientRef.current) return;
                    const res = await clientRef.current.call<{ jobs?: SplitJobSummary[] | null }>(
                      'mobile.cancelSplitJob',
                      { taskId },
                    );
                    if (res && 'jobs' in res) applySplitJobs(Array.isArray(res.jobs) ? res.jobs : []);
                  }}
                  onRetryJob={async taskId => {
                    if (!clientRef.current) return;
                    const res = await clientRef.current.call<{ jobs?: SplitJobSummary[] | null }>(
                      'mobile.retrySplitJob',
                      { taskId },
                    );
                    if (res && 'jobs' in res) applySplitJobs(Array.isArray(res.jobs) ? res.jobs : []);
                  }}
                  onDismissJob={async taskId => {
                    if (!clientRef.current) return;
                    const res = await clientRef.current.call<{ jobs?: SplitJobSummary[] | null }>(
                      'mobile.dismissSplitJob',
                      { taskId },
                    );
                    if (res && 'jobs' in res) applySplitJobs(Array.isArray(res.jobs) ? res.jobs : []);
                  }}
                  onClearFinished={async () => {
                    if (!clientRef.current) return;
                    const res = await clientRef.current.call<{ jobs?: SplitJobSummary[] | null }>(
                      'mobile.clearFinishedSplitJobs',
                      {},
                    );
                    if (res && 'jobs' in res) applySplitJobs(Array.isArray(res.jobs) ? res.jobs : []);
                  }}
                      />
                    </TabKeepAliveSlot>
                  )}

                  {(mountedTabs.automations || tab === 'automations') && (
                    <TabKeepAliveSlot active={!hasDetailOverlay && tab === 'automations'}>
                      <AutomationsScreen
                        theme={theme}
                        rules={automations}
                        runs={automationRuns}
                        templates={automationTemplates}
                        stations={bootstrap?.stations || EMPTY_STATIONS}
                        repos={bootstrap?.repos || EMPTY_REPOS}
                        spacePeers={bootstrap?.syncSpace?.peers || EMPTY_PEERS}
                        memberAliases={bootstrap?.syncSpace?.memberAliases || bootstrap?.memberAliases || null}
                        dingTalkSuggestions={automationDingTalkSuggestions}
                  online={conn.state === 'connected'}
                  refreshing={refreshing}
                  unsupportedByHost={automationsUnsupported}
                  onRefresh={async () => {
                    if (!clientRef.current || connStateRef.current !== 'connected') return;
                    setRefreshing(true);
                    try {
                      await refreshAutomationsFromHost(clientRef.current);
                    } finally {
                      setRefreshing(false);
                    }
                  }}
                  onSaveRule={async rule => {
                    if (!clientRef.current) throw new Error('尚未连接到桌面端');
                    const saved = await clientRef.current.call<AutomationRule>(
                      'mobile.saveAutomation',
                      buildAutomationRpcPayload(
                        'mobile.saveAutomation',
                        rule as unknown as Record<string, unknown>,
                        rule,
                        automations,
                      ),
                      { idempotent: true },
                    );
                    await refreshAutomationsFromHost(clientRef.current);
                    return saved;
                  }}
                  onDeleteRule={async id => {
                    if (!clientRef.current) throw new Error('尚未连接到桌面端');
                    const rule = automations.find(r => r.id === id);
                    await clientRef.current.call(
                      'mobile.deleteAutomation',
                      buildAutomationRpcPayload('mobile.deleteAutomation', { id }, rule, automations),
                    );
                    await refreshAutomationsFromHost(clientRef.current);
                  }}
                  onToggleRule={async (id, enabled) => {
                    if (!clientRef.current) throw new Error('尚未连接到桌面端');
                    const rule = automations.find(r => r.id === id);
                    await clientRef.current.call(
                      'mobile.toggleAutomation',
                      buildAutomationRpcPayload('mobile.toggleAutomation', { id, enabled }, rule, automations),
                    );
                    await refreshAutomationsFromHost(clientRef.current);
                  }}
                  onRunRuleNow={async id => {
                    if (!clientRef.current) throw new Error('尚未连接到桌面端');
                    const rule = automations.find(r => r.id === id);
                    await clientRef.current.call(
                      'mobile.runAutomationNow',
                      buildAutomationRpcPayload('mobile.runAutomationNow', { id }, rule, automations),
                      { idempotent: true },
                    );
                    await refreshAutomationsFromHost(clientRef.current);
                    if (activeHost) {
                      void refreshAllFromHost(clientRef.current, activeHost.hostId);
                    }
                  }}
                  onDeleteRun={async runId => {
                    if (!clientRef.current) throw new Error('尚未连接到桌面端');
                    await clientRef.current.call('mobile.deleteAutomationRun', { id: runId });
                    await refreshAutomationsFromHost(clientRef.current);
                  }}
                  onClearRuns={async automationId => {
                    if (!clientRef.current) throw new Error('尚未连接到桌面端');
                    const rule = automationId ? automations.find(r => r.id === automationId) : undefined;
                    const res = await clientRef.current.call<{ deleted?: number }>(
                      'mobile.clearAutomationRuns',
                      buildAutomationRpcPayload(
                        'mobile.clearAutomationRuns',
                        { automationId },
                        rule,
                        automations,
                      ),
                    );
                    await refreshAutomationsFromHost(clientRef.current);
                    return Number(res?.deleted || 0);
                  }}
                  onTestCallback={async (cb: AutomationCallback) => {
                    if (!clientRef.current) throw new Error('尚未连接到桌面端');
                    return clientRef.current.call<AutomationCallbackResult>(
                      'mobile.testAutomationCallback',
                      cb as unknown as Record<string, unknown>,
                      { timeoutMs: 20_000 },
                    );
                  }}
                  onGenerateDraft={async req => {
                    if (!clientRef.current) throw new Error('尚未连接到桌面端');
                    return clientRef.current.call(
                      'mobile.generateAutomationDraft',
                      req as unknown as Record<string, unknown>,
                      { timeoutMs: 1_800_000 },
                    );
                  }}
                  onCancelGenerateDraft={async requestId => {
                    if (!clientRef.current || !requestId) return;
                    await clientRef.current
                      .call('mobile.cancelAutomationDraft', { requestId }, { timeoutMs: 5_000 })
                      .catch(() => {});
                  }}
                  pendingAISeed={autoSeedPrompt}
                  onConsumeAISeed={() => setAutoSeedPrompt('')}
                  onJumpToTask={targetTaskId => {
                    void openTaskById(targetTaskId);
                  }}
                      />
                    </TabKeepAliveSlot>
                  )}

                  {showCodeReviewTab && (mountedTabs.codereview || tab === 'codereview') && (
                    <TabKeepAliveSlot active={!hasDetailOverlay && tab === 'codereview'}>
                      <CodeReviewScreen
                        theme={theme}
                        items={codeReviews}
                        repos={bootstrap?.repos || EMPTY_REPOS}
                        activeHostId={activeHost?.hostId || ''}
                        syncSpace={bootstrap?.syncSpace || null}
                        memberAliases={bootstrap?.syncSpace?.memberAliases || bootstrap?.memberAliases || null}
                        online={conn.state === 'connected'}
                        refreshing={refreshing}
                        onSync={async () => {
                          if (!clientRef.current || connStateRef.current !== 'connected') return;
                          setRefreshing(true);
                          try {
                            const res = await clientRef.current.call<{ items?: CodeReviewItem[] }>(
                              'mobile.syncCodeReviews',
                              { lean: true },
                            );
                            if (res?.items) setCodeReviews(res.items);
                          } catch (e) {
                            Alert.alert('同步 MR 失败', e instanceof Error ? e.message : String(e));
                          } finally {
                            setRefreshing(false);
                          }
                        }}
                        onTriggerManual={async input => {
                          if (!clientRef.current) throw new Error('未连接到桌面端');
                          const res = await clientRef.current.call<{ items?: CodeReviewItem[]; item?: CodeReviewItem }>(
                            'mobile.triggerCodeReview',
                            { input, lean: true },
                            { idempotent: true },
                          );
                          if (res?.items) setCodeReviews(res.items);
                          if (res?.item) {
                            rememberCRDetail(res.item);
                            selectedCRIdRef.current = res.item.id;
                            setCrDiffText(res.item.diffPreview || null);
                            setCrDiffError('');
                            setLoadingCRDetail(false);
                            setSelectedCR(res.item);
                          }
                        }}
                        onSelect={handleSelectCR}
                      />
                    </TabKeepAliveSlot>
                  )}

                  {(mountedTabs.settings || tab === 'settings') && (
                    <TabKeepAliveSlot active={!hasDetailOverlay && tab === 'settings'}>
                      <SettingsScreen
                        active={!hasDetailOverlay && tab === 'settings'}
                        theme={theme}
                  themePref={themePref}
                  typography={typography}
                  featurePrefs={featurePrefs}
                  hostCodeReviewAvailable={Boolean(bootstrap?.codeReviewEnabled)}
                  splitMaxConcurrency={bootstrap?.splitMaxConcurrency || 3}
                  onChangeSplitMaxConcurrency={async n => {
                    const clamped = Math.max(1, Math.min(12, Math.round(n)));
                    const prev = bootstrap?.splitMaxConcurrency || 3;
                    setBootstrap(cur => (cur ? { ...cur, splitMaxConcurrency: clamped } : cur));
                    try {
                      const res = await clientRef.current?.call<{ splitMaxConcurrency?: number }>(
                        'mobile.saveSplitMaxConcurrency',
                        { splitMaxConcurrency: clamped },
                      );
                      const saved = Number(res?.splitMaxConcurrency) || clamped;
                      setBootstrap(cur => (cur ? { ...cur, splitMaxConcurrency: saved } : cur));
                    } catch (err: any) {
                      setBootstrap(cur => (cur ? { ...cur, splitMaxConcurrency: prev } : cur));
                      Alert.alert('保存失败', err?.message || '无法更新 AI 拆单并发数');
                    }
                  }}
                  splitAmbiguityPolicy={bootstrap?.splitAmbiguityPolicy || 'draft_with_warning'}
                  onChangeSplitAmbiguityPolicy={async policy => {
                    const prev = bootstrap?.splitAmbiguityPolicy || 'draft_with_warning';
                    setBootstrap(cur => (cur ? { ...cur, splitAmbiguityPolicy: policy } : cur));
                    try {
                      const res = await clientRef.current?.call<{ policy?: 'draft_with_warning' | 'clarify_first' }>(
                        'mobile.saveSplitAmbiguityPolicy',
                        { policy },
                      );
                      const saved = res?.policy === 'clarify_first' ? 'clarify_first' : 'draft_with_warning';
                      setBootstrap(cur => (cur ? { ...cur, splitAmbiguityPolicy: saved } : cur));
                    } catch (err: any) {
                      setBootstrap(cur => (cur ? { ...cur, splitAmbiguityPolicy: prev } : cur));
                      Alert.alert('保存失败', err?.message || '无法更新需求歧义策略');
                    }
                  }}
                  updatePrefs={updatePrefs}
                  updateInfo={updateInfo}
                  checkingUpdate={checkingUpdate}
                  updateError={updateError}
                  hosts={hosts}
                  activeHost={activeHost}
                  syncSpace={bootstrap?.syncSpace || null}
                  memberAliases={bootstrap?.syncSpace?.memberAliases || bootstrap?.memberAliases || null}
                  onSetSyncExecPolicy={async (mode: SyncExecMode, hostOrder: string[]) => {
                    if (!clientRef.current) throw new Error('尚未连接到桌面端');
                    const res = await clientRef.current.setSyncExecPolicy(mode, hostOrder);
                    setBootstrap(cur => {
                      if (!cur) return cur;
                      const nextSyncSpace = res?.syncSpace
                        ? res.syncSpace
                        : cur.syncSpace
                          ? {
                              ...cur.syncSpace,
                              execMode: res?.execMode !== undefined ? res.execMode : mode,
                              execHostOrder: Array.isArray(res?.execHostOrder)
                                ? res.execHostOrder
                                : hostOrder,
                              activeExecHostId:
                                res?.activeExecHostId !== undefined
                                  ? res.activeExecHostId
                                  : cur.syncSpace.activeExecHostId,
                              preferredExecHostId:
                                res?.preferredExecHostId !== undefined
                                  ? res.preferredExecHostId
                                  : cur.syncSpace.preferredExecHostId,
                              preferredExecHostOnline:
                                res?.preferredExecHostOnline !== undefined
                                  ? res.preferredExecHostOnline
                                  : cur.syncSpace.preferredExecHostOnline,
                            }
                          : cur.syncSpace;
                      return { ...cur, syncSpace: nextSyncSpace };
                    });
                    return res;
                  }}
                  onSetPreferredExecHost={async hostId => {
                    if (!clientRef.current) throw new Error('尚未连接到桌面端');
                    const res = await clientRef.current.setSyncPreferredExecHost(hostId);
                    setBootstrap(cur => {
                      if (!cur) return cur;
                      const nextSyncSpace = res?.syncSpace
                        ? res.syncSpace
                        : cur.syncSpace
                          ? {
                              ...cur.syncSpace,
                              preferredExecHostId:
                                res?.preferredExecHostId !== undefined
                                  ? res.preferredExecHostId
                                  : hostId,
                              preferredExecHostOnline: res?.preferredExecHostOnline,
                            }
                          : cur.syncSpace;
                      return { ...cur, syncSpace: nextSyncSpace };
                    });
                    return res;
                  }}
                  conn={conn}
                  notifPrefs={notifPrefs}
                  devicePubFingerprint={devicePubFp}
                  mobileDeviceId={
                    identity ? deriveHostId(identity.pub) : activeHost?.deviceId || ''
                  }
                  offlineMailboxMode={offlineMailboxMode}
                  onOfflineMailboxConfigChanged={cfg => {
                    setOfflineMailboxConfig(cfg);
                    if (!cfg?.enabled) {
                      setOfflineMailboxMode(false);
                    } else if (connStateRef.current !== 'connected') {
                      void refreshTasksFromOfflineMailbox(cfg);
                    }
                  }}
                  onChangeTheme={v => {
                    setThemePref(v);
                    void saveThemePref(v);
                  }}
                  onChangeTypography={next => {
                    setGlobalTypography(next);
                    setTypography(next);
                    void saveTypographyPrefs(next);
                  }}
                  onChangeFeaturePrefs={next => {
                    setFeaturePrefs(next);
                    void saveFeaturePrefs(next);
                  }}
                  onChangeUpdatePrefs={next => {
                    setUpdatePrefs(next);
                    void saveUpdatePrefs(next);
                  }}
                  onCheckUpdate={() => void runUpdateCheck(false)}
                  onOpenUpdateModal={() => setUpdateModalOpen(true)}
                  onOpenHostSwitcher={() => setHostSheetOpen(true)}
                  onOpenPairScanner={() => {
                    setPairMode('scan');
                    setPairOpen(true);
                  }}
                  onUpdateRelayUrl={async (hostId, relayUrl) => {
                    const target = hosts.find(h => h.hostId === hostId);
                    if (!target) return;
                    const cleaned = relayUrl.trim().replace(/\/+$/, '');
                    const nonRelayRoutes = (target.lastRoutes || []).filter(r => r.kind !== 'relay');
                    const next = await upsertPairedHost({
                      ...target,
                      relayUrl: cleaned,
                      lastRoutes: nonRelayRoutes,
                    });
                    setHosts(next);
                  }}
                  onUpdateNotifPrefs={p => {
                    setNotifPrefs(p);
                    void saveNotifPrefs(p);
                    if (clientRef.current && conn.state === 'connected') {
                      void registerPushTokenWithHost(clientRef.current, p).catch(() => {});
                    }
                  }}
                  onTestHostNotification={async () => {
                    if (!clientRef.current || conn.state !== 'connected') {
                      Alert.alert('未连接到电脑', '请先确保与电脑处于连接状态再测试端到端推送。');
                      return;
                    }
                    try {
                      const res = await clientRef.current.call<{ ok?: boolean; message?: string }>(
                        'mobile.testNotification',
                        {},
                      );
                      if (res && !res.ok && res.message) {
                        Alert.alert('推送提示', res.message);
                      }
                    } catch (e) {
                      Alert.alert('测试失败', e instanceof Error ? e.message : String(e));
                    }
                  }}
                  onUnbindHost={async hostId => {
                    const next = await removePairedHost(hostId);
                    setHosts(next);
                    const nextId = next[0]?.hostId || '';
                    setActiveHostId(nextId);
                    await saveActiveHostId(nextId);
                  }}
                  onReconnect={handleManualReconnect}
                  onSubpageChange={setSettingsInSubpage}
                      />
                    </TabKeepAliveSlot>
                  )}
                </View>

                {/* Safe-area-aware bottom fade scrim & floating Liquid Glass tab capsule + inline AI Chat button */}
                {!(dockTab === 'settings' && settingsInSubpage) && (
                  <FloatingTabDock
                    theme={theme}
                    tab={dockTab}
                    showSplitTab={showSplitTab}
                    splitBadgeActive={splitBadgeActive}
                    showCodeReviewTab={showCodeReviewTab}
                    codeReviewBadgeActive={codeReviewBadgeActive}
                    hasUpdate={Boolean(updateInfo?.hasUpdate)}
                    onSelectTab={handleSelectRootTab}
                    onOpenChat={handleOpenChat}
                  />
                )}
              </TabKeepAliveSlot>
            </>
          )}

        {hostSheetOpen && (
        <HostSwitcherSheet
          visible={hostSheetOpen}
          theme={theme}
          hosts={hosts}
          activeHostId={activeHost?.hostId || ''}
          syncSpace={bootstrap?.syncSpace || null}
          conn={conn}
          onClose={() => setHostSheetOpen(false)}
          onSelectHost={id => {
            const targetHost = hosts.find(h => h.hostId === id);
            const peer = bootstrap?.syncSpace?.peers?.find(p => p.hostId === id) || null;
            if (targetHost) {
              const st = resolveHostConnectStatus({
                host: targetHost,
                peer,
                isActive: id === (activeHost?.hostId || ''),
                connState: conn.state,
              });
              if (st.shouldBlockSwitch) {
                Alert.alert(
                  '该电脑未开启移动直连',
                  `「${targetHost.hostName}」当前仅通过多端同步在线，尚未开启星舵移动直连（StarHelm Connect）。\n\n请先在该电脑的星舵设置中开启「移动端连接」，再切换直连控制。`,
                  [{ text: '知道了' }],
                );
                return;
              }
            }
            setActiveHostId(id);
            void saveActiveHostId(id);
          }}
          onAddHost={() => {
            setPairMode('scan');
            setPairOpen(true);
          }}
          onReconnect={handleManualReconnect}
          onRenameMember={async (hostId, customName) => {
            if (!clientRef.current) throw new Error('尚未连接到桌面端');
            const res = await clientRef.current.call<RenameSyncMemberResponse>(
              'mobile.renameSyncMember',
              { hostId, customName },
              { idempotent: true },
            );
            const prevSyncSpace = bootstrap?.syncSpace ?? null;
            setBootstrap(prev => applyRenameSyncMemberToBootstrap(prev, hostId, customName, res));
            const nextHosts = applyRenameSyncMemberToHosts(
              hostsRef.current,
              hostId,
              customName,
              res,
              prevSyncSpace,
            );
            hostsRef.current = nextHosts;
            setHosts(nextHosts);
            void savePairedHosts(nextHosts).catch(() => {});
            if (activeHost?.hostId && clientRef.current) {
              scheduleRefreshAllFromHost(clientRef.current, activeHost.hostId, 150);
            }
          }}
        />
        )}

        {dispatchTargets.length > 0 && (
        <DispatchSheet
          visible
          theme={theme}
          tasks={dispatchTargets}
          initialStationId={dispatchStationId}
          bootstrap={bootstrap}
          submitting={busy}
          onClose={() => {
            setDispatchTargets([]);
            setDispatchStationId(undefined);
          }}
          onSubmit={handleDispatchSubmit}
        />
        )}

        {cpSheetOpen && (
        <CheckpointSheet
          visible
          theme={theme}
          checkpoint={selectedTask?.activeCheckpoint || null}
          submitting={busy}
          onClose={() => setCpSheetOpen(false)}
          onRequestAdvice={async () => {
            if (!clientRef.current || !selectedTask) return null;
            return callSpaceRouted<CheckpointAdvice>(
              'mobile.adviseCheckpoint',
              { taskId: selectedTask.id, useAi: true },
              { task: selectedTask },
              { timeoutMs: 45_000 },
            );
          }}
          onReply={(payload: CheckpointReplyPayload) => {
            setCpSheetOpen(false);
            if (!selectedTask) return;
            void handleTaskAction('mobile.replyCheckpoint', {
              taskId: selectedTask.id,
              checkpointId: payload.checkpointId,
              options: payload.options,
              answer: payload.answer,
              attachments: payload.attachments?.map(a => ({
                name: a.name,
                mimeType: a.mimeType,
                dataBase64: a.dataBase64,
              })),
            });
          }}
        />
        )}

          {quickCreateOpen && (
          <QuickCreateSheet
            visible
            theme={theme}
            submitting={busy}
            connected={conn.state === 'connected'}
            canDispatch={Boolean(bootstrap?.stations?.some(s => s.ready))}
            spacePeers={bootstrap?.syncSpace?.peers || EMPTY_PEERS}
            memberAliases={bootstrap?.syncSpace?.memberAliases || bootstrap?.memberAliases || null}
            presetDue={quickCreatePresetDue}
            onClose={() => {
              setQuickCreateOpen(false);
              setQuickCreatePresetDue('');
            }}
            onCreate={handleQuickCreate}
            onAiParse={handleQuickAiParse}
          />
          )}
          {splitModalOpen && (splitTargetTask || selectedTask) !== null && (
          <TaskSplitModal
            visible
            theme={theme}
            task={splitTargetTask || selectedTask}
            stations={bootstrap?.stations || EMPTY_STATIONS}
            repos={bootstrap?.repos || EMPTY_REPOS}
            splitRoles={bootstrap?.splitRoles}
            onSplitRolesUpdated={roles =>
              setBootstrap(prev => (prev ? { ...prev, splitRoles: roles } : prev))
            }
            splitMemberProfiles={bootstrap?.splitMemberProfiles}
            onSplitMemberProfilesUpdated={profiles =>
              setBootstrap(prev => (prev ? { ...prev, splitMemberProfiles: profiles } : prev))
            }
            activeJob={
              splitJobs.find(j => j.taskId === (splitTargetTask || selectedTask)?.id) || null
            }
            onJobsUpdated={jobs => applySplitJobs(Array.isArray(jobs) ? jobs : [])}
            onNextTask={
              tab === 'split'
                ? () => {
                    const curId = (splitTargetTask || selectedTask)?.id || '';
                    const excludedIds = new Set<string>();
                    for (const j of splitJobs) {
                      if (
                        j.status === 'queued' ||
                        j.status === 'preparing' ||
                        j.status === 'analyzing' ||
                        j.status === 'applying' ||
                        j.status === 'done'
                      ) {
                        excludedIds.add(j.taskId);
                      }
                      if (j.status !== 'cancelled' && j.status !== 'failed') {
                        for (const mt of j.mergedTasks || []) {
                          if (mt?.id) excludedIds.add(mt.id);
                        }
                      }
                    }
                    const pickCircular = (ids: string[]) => {
                      if (!ids.length) return '';
                      const idx = ids.indexOf(curId);
                      if (idx >= 0) {
                        for (let s = 1; s < ids.length; s++) {
                          const cid = ids[(idx + s) % ids.length];
                          if (cid !== curId) return cid;
                        }
                        return '';
                      }
                      return ids.find(id => id !== curId) || '';
                    };
                    const readyIds = splitJobs.filter(j => j.status === 'ready').map(j => j.taskId);
                    const unsplitIds = tasks
                      .filter(
                        t =>
                          !excludedIds.has(t.id) &&
                          !t.isSplitChild &&
                          String(t.status) !== 'archived' &&
                          t.status !== 'done' &&
                          t.status !== 'failed' &&
                          t.status !== 'cancelled' &&
                          t.status !== 'shelved' &&
                          !(t.splitCount && t.splitCount > 0) &&
                          !t.splitReviewed,
                      )
                      .map(t => t.id);
                    const nextId = pickCircular(readyIds) || pickCircular(unsplitIds);
                    if (!nextId || !clientRef.current) {
                      setSplitModalOpen(false);
                      setSplitTargetTask(null);
                      return;
                    }
                    void clientRef.current
                      .call<{ task?: MobileTaskDetail } | MobileTaskDetail>('mobile.getTaskDetail', {
                        taskId: nextId,
                      })
                      .then(res => {
                        const det = (res as { task?: MobileTaskDetail })?.task || (res as MobileTaskDetail);
                        if (det?.id) setSplitTargetTask(det);
                        else {
                          setSplitModalOpen(false);
                          setSplitTargetTask(null);
                        }
                      })
                      .catch(() => {
                        setSplitModalOpen(false);
                        setSplitTargetTask(null);
                      });
                  }
                : undefined
            }
            callRpc={callPreviewRpc}
            onClose={() => {
              setSplitModalOpen(false);
              setSplitTargetTask(null);
            }}
            onApplied={() => {
              if (clientRef.current && activeHost) {
                void refreshAllFromHost(clientRef.current, activeHost.hostId);
              }
              if (selectedTask) void reloadSelectedTaskDetail(selectedTask.id);
              if (splitTargetTask) {
                void callPreviewRpc<MobileTaskDetail>(
                  'mobile.getTaskDetail',
                  { taskId: splitTargetTask.id },
                  { idempotent: true, timeoutMs: 12_000 },
                )
                  .then(fresh => {
                    if (fresh?.id === splitTargetTask.id) setSplitTargetTask(fresh);
                  })
                  .catch(() => {});
              }
            }}
            onReviewedChanged={() => {
              if (clientRef.current && activeHost) {
                void refreshAllFromHost(clientRef.current, activeHost.hostId);
              }
              if (selectedTask) void reloadSelectedTaskDetail(selectedTask.id);
              if (splitTargetTask) {
                void callPreviewRpc<MobileTaskDetail>(
                  'mobile.getTaskDetail',
                  { taskId: splitTargetTask.id },
                  { idempotent: true, timeoutMs: 12_000 },
                )
                  .then(fresh => {
                    if (fresh?.id === splitTargetTask.id) setSplitTargetTask(fresh);
                  })
                  .catch(() => {});
              }
            }}
          />
          )}
          {chatOpen && (
          <ConnectedChatModal
            key={activeHost?.hostId || 'none'}
            visible
            theme={theme}
            online={conn.state === 'connected'}
            stations={bootstrap?.stations || EMPTY_STATIONS}
            repos={bootstrap?.repos || EMPTY_REPOS}
            syncSpace={bootstrap?.syncSpace || null}
            memberAliases={bootstrap?.syncSpace?.memberAliases || bootstrap?.memberAliases || null}
            contextRefSuggestion={chatContextRefSuggestion}
            eventTick={chatEventTick}
            onClose={() => setChatOpen(false)}
            onListSessions={async () => {
              if (!clientRef.current) return [];
              const res = await clientRef.current.call<ChatSession[]>('mobile.listChatSessions', {});
              return Array.isArray(res) ? res : [];
            }}
            onGetSession={async id => {
              if (!clientRef.current) throw new Error('尚未连接到桌面端');
              return clientRef.current.call<ChatSessionDetail>('mobile.getChatSession', { id });
            }}
            onUpdateSession={async patch => {
              if (!clientRef.current) throw new Error('尚未连接到桌面端');
              return clientRef.current.call<ChatSession>('mobile.updateChatSession', patch);
            }}
            onDeleteSession={async id => {
              if (!clientRef.current) throw new Error('尚未连接到桌面端');
              await clientRef.current.call('mobile.deleteChatSession', { id });
            }}
            onSendMessage={async req => {
              if (!clientRef.current) throw new Error('尚未连接到桌面端');
              return clientRef.current.call<{ session?: ChatSession; userMessage?: ChatMessage }>(
                'mobile.sendChatMessage',
                req,
                { timeoutMs: 30_000 },
              );
            }}
            onStopTurn={async sessionId => {
              if (!clientRef.current) return;
              await clientRef.current.call('mobile.stopChatTurn', { sessionId }).catch(() => {});
            }}
            onRegenerateMessage={async (sessionId, messageId) => {
              if (!clientRef.current) throw new Error('尚未连接到桌面端');
              await clientRef.current.call('mobile.regenerateChatMessage', { sessionId, messageId });
            }}
            onUpdateQueuedMessage={async (sessionId, queuedId, content) => {
              if (!clientRef.current) throw new Error('尚未连接到桌面端');
              return clientRef.current.call<ChatSession>('mobile.updateChatQueuedMessage', { sessionId, queuedId, content });
            }}
            onRemoveQueuedMessage={async (sessionId, queuedId) => {
              if (!clientRef.current) throw new Error('尚未连接到桌面端');
              return clientRef.current.call<ChatSession>('mobile.removeChatQueuedMessage', { sessionId, queuedId });
            }}
            onReorderQueuedMessages={async (sessionId, orderedIds) => {
              if (!clientRef.current) throw new Error('尚未连接到桌面端');
              return clientRef.current.call<ChatSession>('mobile.reorderChatQueuedMessages', { sessionId, orderedIds });
            }}
            onClearQueuedMessages={async sessionId => {
              if (!clientRef.current) throw new Error('尚未连接到桌面端');
              return clientRef.current.call<ChatSession>('mobile.clearChatQueuedMessages', { sessionId });
            }}
            onSendQueuedNow={async (sessionId, queuedId) => {
              if (!clientRef.current) throw new Error('尚未连接到桌面端');
              return clientRef.current.call<{ session?: ChatSession; userMessage?: ChatMessage }>(
                'mobile.sendChatQueuedMessageNow',
                { sessionId, queuedId },
              );
            }}
            onSearchRefs={async query => {
              if (!clientRef.current) return [];
              const res = await clientRef.current.call<ChatReference[]>('mobile.searchChatRefs', { query, limit: 14 });
              return Array.isArray(res) ? res : [];
            }}
            onConvertToTask={async (sessionId, messageId) => {
              if (!clientRef.current) throw new Error('尚未连接到桌面端');
              const res = await clientRef.current.call<{ task?: { id: string } }>('mobile.convertChatToTask', {
                sessionId,
                messageId,
                createTask: true,
              });
              if (activeHost && clientRef.current) {
                scheduleRefreshAllFromHost(clientRef.current, activeHost.hostId, 120);
              }
              return res || {};
            }}
            onConvertToAutomation={seed => {
              setSelectedTask(null);
              setSelectedCR(null);
              setTab('automations');
              setAutoSeedPrompt(seed);
            }}
            onJumpToTask={tid => {
              void openTaskById(tid);
            }}
          />
          )}
          <PreviewDeepLinkRelay
            signal={previewLinkSignal}
            onConsumed={() => setPreviewLinkSignal(null)}
          />
          <FilePreviewModal theme={theme} />
          {updateModalOpen && (
          <UpdateModal
            visible
            theme={theme}
            info={updateInfo}
            onClose={() => setUpdateModalOpen(false)}
            onIgnoreVersion={ver => {
              const next = { ...updatePrefs, ignoredVersion: ver };
              setUpdatePrefs(next);
              void saveUpdatePrefs(next);
            }}
          />
          )}
          </SafeAreaView>
          )}
          <OverlayPortalHost />
          {bootVisible && (
            <BootSplash
              theme={theme}
              ready={bootReady}
              statusText={bootStatus}
              onFinish={() => setBootVisible(false)}
            />
          )}
        </LiquidBackdrop>
      </PreviewProvider>
      </OverlayPortalProvider>
    </SafeAreaProvider>
  );
}

const styles = StyleSheet.create({
  safe: { flex: 1 },
  content: { flex: 1 },
  tabSlotActive: { flex: 1 },
  tabSlotHidden: { flex: 1, display: 'none' },
  tabDockFade: {
    position: 'absolute',
    left: 0,
    right: 0,
    bottom: 0,
    height: Platform.OS === 'ios' ? 96 : 106,
  },
  tabDockWrap: {
    position: 'absolute',
    left: 12,
    right: 12,
    bottom: Platform.OS === 'ios' ? 24 : 34,
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
  },
  tabDock: {
    flex: 1,
    minWidth: 0,
  },
  tabbar: {
    flexDirection: 'row',
    padding: 4,
    gap: 2,
  },
  tabItem: {
    flex: 1,
    height: 44,
    borderRadius: 20,
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    paddingHorizontal: 4,
    gap: 4,
  },
  tabItemStacked: {
    height: 46,
    borderRadius: 19,
    flexDirection: 'column',
    gap: 2,
    paddingHorizontal: 2,
  },
  dockChatBtn: {
    flexShrink: 0,
    alignItems: 'center',
    justifyContent: 'center',
    borderWidth: StyleSheet.hairlineWidth,
    shadowOpacity: Platform.OS === 'ios' ? 0.32 : 0,
    shadowRadius: 10,
    shadowOffset: { width: 0, height: 4 },
    elevation: 0,
  },
  updateTabDot: {
    position: 'absolute',
    top: -2,
    right: -4,
    width: 8,
    height: 8,
    borderRadius: 4,
    borderWidth: 1.5,
  },
});
