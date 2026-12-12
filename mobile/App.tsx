import React, { useCallback, useEffect, useRef, useState } from 'react';
import {
  Alert,
  AppState,
  Linking,
  Platform,
  Pressable,
  StyleSheet,
  Text,
  useColorScheme,
  View,
} from 'react-native';
import { SafeAreaProvider, SafeAreaView } from 'react-native-safe-area-context';
import { StatusBar } from 'expo-status-bar';
import * as Haptics from 'expo-haptics';
import { Ionicons } from '@expo/vector-icons';
import { DARK_THEME, LIGHT_THEME, RADIUS } from './src/theme';
import { parseQRPairingURI, pubKeyFingerprint } from './src/crypto/e2ee';
import { GlassSurface, LiquidBackdrop } from './src/components/LiquidGlass';
import { WelcomeScreen } from './src/screens/WelcomeScreen';
import {
  getOrCreateDeviceIdentity,
  loadActiveHostId,
  loadHostCache,
  loadNotifPrefs,
  loadPairedHosts,
  loadThemePref,
  removePairedHost,
  saveActiveHostId,
  saveHostCache,
  saveNotifPrefs,
  saveThemePref,
  upsertPairedHost,
  type DeviceIdentity,
} from './src/storage/store';
import { ConnectClient, pairWithDesktopQR } from './src/transport/client';
import { registerPushTokenWithHost, subscribePushDeepLinks } from './src/push/notifications';
import { TasksScreen } from './src/screens/TasksScreen';
import { TaskDetailScreen } from './src/screens/TaskDetailScreen';
import { CodeReviewScreen } from './src/screens/CodeReviewScreen';
import { CodeReviewDetailScreen } from './src/screens/CodeReviewDetailScreen';
import { SettingsScreen } from './src/screens/SettingsScreen';
import { PairScannerScreen } from './src/screens/PairScannerScreen';
import { HostSwitcherSheet } from './src/components/HostSwitcherSheet';
import { DispatchSheet, type DispatchPayload } from './src/components/DispatchSheet';
import { CheckpointSheet } from './src/components/CheckpointSheet';
import { QuickCreateSheet } from './src/components/QuickCreateSheet';
import { FilePreviewModal } from './src/components/FilePreviewModal';
import { PreviewProvider } from './src/context/PreviewContext';
import type { PickedImageAttachment } from './src/utils/media';
import type {
  CodeReviewFinding,
  CodeReviewItem,
  ConnectionSnapshot,
  MobileBootstrapData,
  MobileTaskDetail,
  MobileTaskSummary,
  NotificationPrefs,
  PairedHostRecord,
  QRPairingPayload,
  ThemePreference,
} from './src/types';

type RootTab = 'tasks' | 'codereview' | 'settings';

export default function App() {
  const sysScheme = useColorScheme();
  const [themePref, setThemePref] = useState<ThemePreference>('system');
  const resolvedDark = themePref === 'dark' || (themePref === 'system' && sysScheme !== 'light');
  const theme = resolvedDark ? DARK_THEME : LIGHT_THEME;

  const [identity, setIdentity] = useState<DeviceIdentity | null>(null);
  const [hosts, setHosts] = useState<PairedHostRecord[]>([]);
  const [activeHostId, setActiveHostId] = useState('');
  const [notifPrefs, setNotifPrefs] = useState<NotificationPrefs>({
    notifyCheckpoint: true,
    notifyDone: true,
    notifyCodeReview: true,
    dndStart: '',
    dndEnd: '',
  });

  const [tab, setTab] = useState<RootTab>('tasks');
  const [pairOpen, setPairOpen] = useState(false);
  const [pairMode, setPairMode] = useState<'scan' | 'paste'>('scan');
  const [hostSheetOpen, setHostSheetOpen] = useState(false);
  const [quickCreateOpen, setQuickCreateOpen] = useState(false);

  const [conn, setConn] = useState<ConnectionSnapshot>({ state: 'disconnected' });
  const [bootstrap, setBootstrap] = useState<MobileBootstrapData | null>(null);
  const [tasks, setTasks] = useState<MobileTaskSummary[]>([]);
  const [codeReviews, setCodeReviews] = useState<CodeReviewItem[]>([]);
  const [cachedAt, setCachedAt] = useState<number | undefined>(undefined);
  const [refreshing, setRefreshing] = useState(false);
  const [syncingSources, setSyncingSources] = useState(false);
  const [busy, setBusy] = useState(false);

  const [selectedTask, setSelectedTask] = useState<MobileTaskDetail | null>(null);
  const [taskScreenText, setTaskScreenText] = useState('');
  const [loadingScreen, setLoadingScreen] = useState(false);
  const [dispatchTarget, setDispatchTarget] = useState<MobileTaskSummary | null>(null);
  const [cpSheetOpen, setCpSheetOpen] = useState(false);

  const [selectedCR, setSelectedCR] = useState<CodeReviewItem | null>(null);
  const [crDiffText, setCrDiffText] = useState<string | null>(null);
  const [loadingCRDiff, setLoadingCRDiff] = useState(false);

  const clientRef = useRef<ConnectClient | null>(null);
  const activeHost = hosts.find(h => h.hostId === activeHostId) || hosts[0] || null;
  const showCodeReviewTab = Boolean(bootstrap?.codeReviewEnabled);

  useEffect(() => {
    if (!showCodeReviewTab && tab === 'codereview') {
      setTab('tasks');
    }
  }, [showCodeReviewTab, tab]);

  // Initial local hydration for instant cold start
  useEffect(() => {
    (async () => {
      const [id, list, lastId, tp, np] = await Promise.all([
        getOrCreateDeviceIdentity(),
        loadPairedHosts(),
        loadActiveHostId(),
        loadThemePref(),
        loadNotifPrefs(),
      ]);
      setIdentity(id);
      setHosts(list);
      setThemePref(tp);
      setNotifPrefs(np);
      const chosen = list.find(h => h.hostId === lastId)?.hostId || list[0]?.hostId || '';
      setActiveHostId(chosen);
      if (chosen) {
        const cache = await loadHostCache(chosen);
        if (cache) {
          if (cache.bootstrap) setBootstrap(cache.bootstrap);
          if (cache.tasks) setTasks(cache.tasks);
          if (cache.codeReviews) setCodeReviews(cache.codeReviews);
          setCachedAt(cache.savedAt);
        }
      }
    })();
  }, []);

  const refreshAllFromHost = useCallback(async (client: ConnectClient, hostId: string) => {
    try {
      const [bs, taskRes] = await Promise.all([
        client.call<MobileBootstrapData>('mobile.bootstrap', {}),
        client.call<{ tasks: MobileTaskSummary[] }>('mobile.listTasks', {}),
      ]);
      setBootstrap(bs);
      setTasks(taskRes.tasks || []);
      let crList: CodeReviewItem[] = [];
      if (bs.codeReviewEnabled) {
        const crRes = await client.call<{ items: CodeReviewItem[] }>('mobile.listCodeReviews', {});
        crList = crRes.items || [];
        setCodeReviews(crList);
      }
      setCachedAt(Date.now());
      await saveHostCache(hostId, { bootstrap: bs, tasks: taskRes.tasks || [], codeReviews: crList });
    } catch {
      // Keep cached read-only snapshot visible if host is offline
    }
  }, []);

  // Connect / reconnect when activeHost or identity changes
  useEffect(() => {
    if (!identity || !activeHost) {
      clientRef.current?.stop();
      clientRef.current = null;
      return;
    }

    let cancelled = false;
    loadHostCache(activeHost.hostId).then(cache => {
      if (cancelled || !cache) return;
      if (cache.bootstrap) setBootstrap(cache.bootstrap);
      if (cache.tasks) setTasks(cache.tasks);
      if (cache.codeReviews) setCodeReviews(cache.codeReviews);
      setCachedAt(cache.savedAt);
    });

    const client = new ConnectClient({
      host: activeHost,
      devicePub: identity.pub,
      devicePriv: identity.priv,
      devicePubB64: identity.pubB64,
      onStatusChange: s => {
        if (!cancelled) setConn(s);
      },
      onRoutesUpdated: routes => {
        void upsertPairedHost({ ...activeHost, lastRoutes: routes, lastConnectedAt: Date.now() }).then(setHosts);
      },
      onRevoked: () => {
        if (cancelled) return;
        Alert.alert('设备授权已吊销', `电脑「${activeHost.hostName}」已移除本机授权，请重新扫码配对。`);
        void removePairedHost(activeHost.hostId).then(next => {
          setHosts(next);
          setActiveHostId(next[0]?.hostId || '');
        });
      },
      onEvent: ev => {
        if (cancelled) return;
        if (ev.type === 'resync_required' || ev.event === 'state:changed' || ev.event === 'codereview:changed') {
          void refreshAllFromHost(client, activeHost.hostId);
        }
        if (ev.event === 'task:screen') {
          const p = ev.payload as { taskId?: string; screen?: string } | undefined;
          setSelectedTask(cur => {
            if (cur && p?.taskId === cur.id && typeof p.screen === 'string') {
              setTaskScreenText(p.screen);
            }
            return cur;
          });
        }
      },
    });
    clientRef.current = client;

    client
      .connect()
      .then(async () => {
        if (cancelled) return;
        await refreshAllFromHost(client, activeHost.hostId);
        await registerPushTokenWithHost(client, notifPrefs).catch(() => {});
      })
      .catch(() => {});

    return () => {
      cancelled = true;
      client.stop();
    };
  }, [identity, activeHost?.hostId, activeHost?.relayUrl]);

  // Foreground resume -> instant 1.5s probe
  useEffect(() => {
    const sub = AppState.addEventListener('change', state => {
      if (state === 'active') {
        clientRef.current?.onForegroundResume();
      }
    });
    return () => sub.remove();
  }, []);

  // Multi-host push notification deep-link routing
  useEffect(() => {
    return subscribePushDeepLinks(target => {
      if (target.hostId && target.hostId !== activeHostId) {
        setActiveHostId(target.hostId);
        void saveActiveHostId(target.hostId);
      }
      if (target.targetType === 'codereview') {
        setTab('codereview');
      } else {
        setTab('tasks');
        if (target.targetId && clientRef.current) {
          clientRef.current
            .call<{ task?: MobileTaskDetail } | MobileTaskDetail>('mobile.getTaskDetail', { taskId: target.targetId })
            .then(res => {
              const det = (res as { task?: MobileTaskDetail })?.task || (res as MobileTaskDetail);
              if (det?.id) setSelectedTask(det);
            })
            .catch(() => {});
        }
      }
    });
  }, [activeHostId]);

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

  // Handle starhelm://pair?v=1&d=... deep links directly
  useEffect(() => {
    if (!identity) return;
    const onUrl = (url?: string | null) => {
      if (!url || !url.startsWith('starhelm://pair')) return;
      try {
        const qr = parseQRPairingURI(url);
        void handlePair(qr).catch(e => {
          Alert.alert('配对失败', e instanceof Error ? e.message : String(e));
        });
      } catch {}
    };
    void Linking.getInitialURL().then(onUrl).catch(() => {});
    const sub = Linking.addEventListener('url', ev => onUrl(ev.url));
    return () => sub.remove();
  }, [identity, handlePair]);

  const openTaskDetail = async (task: MobileTaskSummary) => {
    setSelectedTask({
      id: task.id,
      title: task.title,
      st: task.status,
      repo: task.repoName,
      repoPath: task.repoPath,
      bay: task.stationId,
      model: task.model,
      summary: task.latestSummary,
    });
    setTaskScreenText('');
    if (!clientRef.current || conn.state !== 'connected') return;
    try {
      const res = await clientRef.current.call<{ task?: MobileTaskDetail } | MobileTaskDetail>('mobile.getTaskDetail', { taskId: task.id });
      const det = (res as { task?: MobileTaskDetail })?.task || (res as MobileTaskDetail);
      if (det?.id) setSelectedTask(det);
    } catch {}
  };

  const handleDispatchSubmit = async (p: DispatchPayload) => {
    if (!clientRef.current) return;
    setBusy(true);
    try {
      await clientRef.current.call('mobile.dispatchTask', p as unknown as Record<string, unknown>, { idempotent: true });
      setDispatchTarget(null);
      if (activeHost) await refreshAllFromHost(clientRef.current, activeHost.hostId);
      if (selectedTask && p.taskIds.includes(selectedTask.id)) {
        const res = await clientRef.current.call<{ task?: MobileTaskDetail } | MobileTaskDetail>('mobile.getTaskDetail', { taskId: selectedTask.id });
        const det = (res as { task?: MobileTaskDetail })?.task || (res as MobileTaskDetail);
        if (det?.id) setSelectedTask(det);
      }
    } catch (e) {
      Alert.alert('派发失败', e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  };

  const handleQuickCreate = async (title: string, description: string, image: PickedImageAttachment | null) => {
    if (!clientRef.current) throw new Error('未连接到桌面端');
    setBusy(true);
    try {
      const created = await clientRef.current.call<{ task?: { id: string }; id?: string }>(
        'mobile.createTask',
        { title, description },
        { idempotent: true },
      );
      const tid = created?.task?.id || created?.id;
      if (tid && image) {
        await clientRef.current.call(
          'mobile.attachImage',
          { taskId: tid, name: image.name, mimeType: image.mimeType, dataBase64: image.dataBase64 },
          { idempotent: true },
        );
      }
      if (activeHost) await refreshAllFromHost(clientRef.current, activeHost.hostId);
    } finally {
      setBusy(false);
    }
  };

  const handleSendTaskMessage = async (text: string, mode: 'steer' | 'queue', image: PickedImageAttachment | null) => {
    if (!clientRef.current || !selectedTask) return;
    setBusy(true);
    try {
      if (image) {
        await clientRef.current.call(
          'mobile.attachImage',
          { taskId: selectedTask.id, name: image.name, mimeType: image.mimeType, dataBase64: image.dataBase64 },
          { idempotent: true },
        );
      }
      if (text) {
        const act = mode === 'queue' ? 'mobile.enqueueMessage' : 'mobile.sendSteer';
        await clientRef.current.call(
          act,
          { taskId: selectedTask.id, text, immediate: mode === 'steer' },
          { idempotent: true },
        );
      }
      const res = await clientRef.current.call<{ task?: MobileTaskDetail } | MobileTaskDetail>('mobile.getTaskDetail', { taskId: selectedTask.id });
      const det = (res as { task?: MobileTaskDetail })?.task || (res as MobileTaskDetail);
      if (det?.id) setSelectedTask(det);
    } catch (e) {
      Alert.alert('发送失败', e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  };

  const handleTaskAction = async (action: string, payload: Record<string, unknown>) => {
    if (!clientRef.current || !selectedTask) return;
    setBusy(true);
    try {
      await clientRef.current.call(action, payload, { idempotent: true });
      if (activeHost) await refreshAllFromHost(clientRef.current, activeHost.hostId);
      const res = await clientRef.current.call<{ task?: MobileTaskDetail } | MobileTaskDetail>('mobile.getTaskDetail', { taskId: selectedTask.id });
      const det = (res as { task?: MobileTaskDetail })?.task || (res as MobileTaskDetail);
      if (det?.id) setSelectedTask(det);
    } catch (e) {
      Alert.alert('操作失败', e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  };

  const handleSubmitCR = async (
    opinion: 'PASS' | 'COMMENT_ONLY' | 'NOT_PASS',
    summary: string,
    findings: CodeReviewFinding[],
  ) => {
    if (!clientRef.current || !selectedCR) return;
    setBusy(true);
    try {
      const res = await clientRef.current.call<{ items?: CodeReviewItem[]; item?: CodeReviewItem }>(
        'mobile.submitCodeReview',
        { id: selectedCR.id, opinion, summary, findings },
        { idempotent: true },
      );
      if (res?.items) setCodeReviews(res.items);
      if (res?.item) setSelectedCR(res.item);
    } catch (e) {
      Alert.alert('提交评审失败', e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  };

  const devicePubFp = identity ? pubKeyFingerprint(identity.pub) : '';
  const showWelcome = Boolean(identity) && !pairOpen && hosts.length === 0;
  const showScanner = Boolean(identity) && pairOpen;

  const callPreviewRpc = useCallback(
    async <T = unknown,>(action: string, payload: Record<string, unknown> = {}): Promise<T> => {
      if (!clientRef.current) throw new Error('未连接到桌面端');
      return clientRef.current.call<T>(action, payload);
    },
    [],
  );

  return (
    <SafeAreaProvider>
      <PreviewProvider
        callRpc={callPreviewRpc}
        online={conn.state === 'connected'}
        defaultTaskId={selectedTask?.id || ''}
      >
        <LiquidBackdrop theme={theme}>
          <SafeAreaView style={styles.safe} edges={['top', 'bottom']}>
          <StatusBar style={resolvedDark ? 'light' : 'dark'} translucent backgroundColor="transparent" />

          {showScanner && identity ? (
            <PairScannerScreen
              theme={theme}
              devicePub={identity.pub}
              initialMode={pairMode}
              onCancel={() => setPairOpen(false)}
              onPair={handlePair}
            />
          ) : showWelcome ? (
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
          ) : selectedTask ? (
          <TaskDetailScreen
            theme={theme}
            task={selectedTask}
            online={conn.state === 'connected'}
            screenText={taskScreenText}
            loadingScreen={loadingScreen}
            busy={busy}
            onBack={() => setSelectedTask(null)}
            onLoadScreen={async () => {
              if (!clientRef.current) return;
              setLoadingScreen(true);
              try {
                const res = await clientRef.current.call<{ screen?: string }>('mobile.getTaskScreen', {
                  taskId: selectedTask.id,
                });
                setTaskScreenText(res?.screen || '');
              } finally {
                setLoadingScreen(false);
              }
            }}
            onOpenDispatch={() =>
              setDispatchTarget({
                id: selectedTask.id,
                title: selectedTask.title,
                status: selectedTask.st,
                source: selectedTask.source || 'local',
                priority: 0,
                repoPath: selectedTask.repoPath,
                stationId: selectedTask.bay,
                model: selectedTask.model,
                updatedAt: '',
                createdAt: '',
              })
            }
            onOpenCheckpoint={() => setCpSheetOpen(true)}
            onReviewAccept={() => void handleTaskAction('mobile.reviewAccept', { taskId: selectedTask.id })}
            onReviewRework={reason =>
              void handleTaskAction('mobile.reviewRework', { taskId: selectedTask.id, feedback: reason })
            }
            onCancelTurn={() => void handleTaskAction('mobile.cancelCurrentTurn', { taskId: selectedTask.id })}
            onAbortTask={() => void handleTaskAction('mobile.abortTask', { taskId: selectedTask.id })}
            onWithdrawQueued={() => void handleTaskAction('mobile.withdrawQueued', { taskId: selectedTask.id })}
            onCloseTask={() => void handleTaskAction('mobile.closeTask', { taskId: selectedTask.id })}
            onSendMessage={handleSendTaskMessage}
          />
        ) : selectedCR ? (
          <CodeReviewDetailScreen
            theme={theme}
            item={selectedCR}
            online={conn.state === 'connected'}
            diffText={crDiffText}
            loadingDiff={loadingCRDiff}
            submitting={busy}
            onBack={() => {
              setSelectedCR(null);
              setCrDiffText(null);
            }}
            onLoadDiff={async () => {
              if (!clientRef.current) return;
              setLoadingCRDiff(true);
              try {
                const res = await clientRef.current.call<{ item?: CodeReviewItem }>('mobile.getCodeReview', {
                  id: selectedCR.id,
                });
                setCrDiffText(res?.item?.diffPreview || '');
              } finally {
                setLoadingCRDiff(false);
              }
            }}
            onRerun={async () => {
              if (!clientRef.current) return;
              const res = await clientRef.current.call<{ items?: CodeReviewItem[] }>(
                'mobile.rerunCodeReview',
                { id: selectedCR.id },
                { idempotent: true },
              );
              if (res?.items) setCodeReviews(res.items);
              setSelectedCR(null);
            }}
            onSubmit={handleSubmitCR}
          />
        ) : (
          <>
            <View style={styles.content}>
              {tab === 'tasks' && (
                <TasksScreen
                  theme={theme}
                  host={activeHost}
                  conn={conn}
                  tasks={tasks}
                  cachedAt={cachedAt}
                  refreshing={refreshing}
                  syncingSources={syncingSources}
                  onOpenHostSwitcher={() => setHostSheetOpen(true)}
                  onOpenQuickCreate={() => setQuickCreateOpen(true)}
                  onRefresh={async () => {
                    if (!clientRef.current || !activeHost) return;
                    setRefreshing(true);
                    await refreshAllFromHost(clientRef.current, activeHost.hostId);
                    setRefreshing(false);
                  }}
                  onSyncSources={async () => {
                    if (!clientRef.current || !activeHost) return;
                    setSyncingSources(true);
                    try {
                      await clientRef.current.call('mobile.syncSources', {});
                      await refreshAllFromHost(clientRef.current, activeHost.hostId);
                    } finally {
                      setSyncingSources(false);
                    }
                  }}
                  onSelectTask={openTaskDetail}
                  onQuickDispatch={t => setDispatchTarget(t)}
                  onReconnect={() => void clientRef.current?.connect().catch(() => {})}
                />
              )}

              {tab === 'codereview' && showCodeReviewTab && (
                <CodeReviewScreen
                  theme={theme}
                  items={codeReviews}
                  online={conn.state === 'connected'}
                  refreshing={refreshing}
                  onSync={async () => {
                    if (!clientRef.current) return;
                    setRefreshing(true);
                    try {
                      const res = await clientRef.current.call<{ items?: CodeReviewItem[] }>('mobile.syncCodeReviews', {});
                      if (res?.items) setCodeReviews(res.items);
                    } finally {
                      setRefreshing(false);
                    }
                  }}
                  onTriggerManual={async input => {
                    if (!clientRef.current) return;
                    const res = await clientRef.current.call<{ items?: CodeReviewItem[] }>(
                      'mobile.triggerCodeReview',
                      { input },
                      { idempotent: true },
                    );
                    if (res?.items) setCodeReviews(res.items);
                  }}
                  onSelect={it => {
                    setCrDiffText(null);
                    setSelectedCR(it);
                  }}
                />
              )}

              {tab === 'settings' && (
                <SettingsScreen
                  theme={theme}
                  themePref={themePref}
                  hosts={hosts}
                  activeHost={activeHost}
                  conn={conn}
                  notifPrefs={notifPrefs}
                  devicePubFingerprint={devicePubFp}
                  onChangeTheme={v => {
                    setThemePref(v);
                    void saveThemePref(v);
                  }}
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
                  onUnbindHost={async hostId => {
                    const next = await removePairedHost(hostId);
                    setHosts(next);
                    const nextId = next[0]?.hostId || '';
                    setActiveHostId(nextId);
                    await saveActiveHostId(nextId);
                  }}
                  onReconnect={() => void clientRef.current?.connect().catch(() => {})}
                />
              )}
            </View>

            {/* Floating Liquid Glass Capsule Tab Bar: strictly 2 tabs (or 3 when Desktop Code Review plugin is enabled) */}
            <View style={styles.tabDockWrap} pointerEvents="box-none">
              <GlassSurface theme={theme} strong radius={RADIUS.xl} style={styles.tabDock}>
                <View style={styles.tabbar}>
                  {(
                    [
                      ['tasks', '任务', 'layers-outline', 'layers'],
                      ...(showCodeReviewTab
                        ? ([['codereview', '评审', 'git-pull-request-outline', 'git-pull-request']] as const)
                        : []),
                      ['settings', '设置', 'settings-outline', 'settings'],
                    ] as ReadonlyArray<
                      readonly [RootTab, string, keyof typeof Ionicons.glyphMap, keyof typeof Ionicons.glyphMap]
                    >
                  ).map(([id, lbl, iconOff, iconOn]) => {
                    const active = tab === id;
                    return (
                      <Pressable
                        key={id}
                        style={[
                          styles.tabItem,
                          active && { backgroundColor: theme.accentSoft },
                        ]}
                        onPress={() => {
                          Haptics.selectionAsync().catch(() => {});
                          setTab(id);
                        }}
                      >
                        <Ionicons
                          name={active ? iconOn : iconOff}
                          size={19}
                          color={active ? theme.accent : theme.text3}
                        />
                        <Text
                          style={{
                            color: active ? theme.accent : theme.text3,
                            fontSize: 11.5,
                            fontWeight: active ? '700' : '500',
                          }}
                        >
                          {lbl}
                        </Text>
                      </Pressable>
                    );
                  })}
                </View>
              </GlassSurface>
            </View>
          </>
        )}

        <HostSwitcherSheet
          visible={hostSheetOpen}
          theme={theme}
          hosts={hosts}
          activeHostId={activeHost?.hostId || ''}
          conn={conn}
          onClose={() => setHostSheetOpen(false)}
          onSelectHost={id => {
            setActiveHostId(id);
            void saveActiveHostId(id);
          }}
          onAddHost={() => {
            setPairMode('scan');
            setPairOpen(true);
          }}
          onReconnect={() => void clientRef.current?.connect().catch(() => {})}
        />

        <DispatchSheet
          visible={Boolean(dispatchTarget)}
          theme={theme}
          task={dispatchTarget}
          bootstrap={bootstrap}
          submitting={busy}
          onClose={() => setDispatchTarget(null)}
          onSubmit={handleDispatchSubmit}
        />

        <CheckpointSheet
          visible={cpSheetOpen}
          theme={theme}
          checkpoint={selectedTask?.activeCheckpoint || null}
          submitting={busy}
          onClose={() => setCpSheetOpen(false)}
          onReply={(cpId, answer, approved) => {
            setCpSheetOpen(false);
            if (!selectedTask) return;
            void handleTaskAction('mobile.replyCheckpoint', {
              taskId: selectedTask.id,
              checkpointId: cpId,
              answer,
              approved,
            });
          }}
        />

          <QuickCreateSheet
            visible={quickCreateOpen}
            theme={theme}
            submitting={busy}
            onClose={() => setQuickCreateOpen(false)}
            onCreate={handleQuickCreate}
          />
          <FilePreviewModal theme={theme} />
          </SafeAreaView>
        </LiquidBackdrop>
      </PreviewProvider>
    </SafeAreaProvider>
  );
}

const styles = StyleSheet.create({
  safe: { flex: 1 },
  content: { flex: 1 },
  tabDockWrap: {
    position: 'absolute',
    left: 20,
    right: 20,
    bottom: Platform.OS === 'ios' ? 18 : 14,
  },
  tabDock: {
    width: '100%',
  },
  tabbar: {
    flexDirection: 'row',
    padding: 6,
    gap: 6,
  },
  tabItem: {
    flex: 1,
    height: 48,
    borderRadius: 22,
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 6,
  },
});
