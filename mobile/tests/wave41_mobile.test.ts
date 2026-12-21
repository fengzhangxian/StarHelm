import assert from 'node:assert/strict';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import path from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import {
  CHANNEL_ALERTS,
  CHANNEL_ALERTS_SOUND_ONLY,
  CHANNEL_ALERTS_VIBE_ONLY,
  CHANNEL_SILENT,
  selectAndroidAlertChannelId,
  type PushDeepLinkTarget,
} from '../src/push/notifications.ts';
import * as pushRouting from '../src/push/routing.ts';
import type { MobileTaskSummary, NotificationPrefs } from '../src/types.ts';

const require = createRequire(import.meta.url);
const ts = require('typescript') as typeof import('typescript');

const MOBILE_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');

function readMobileFile(relPath: string): string {
  return fs.readFileSync(path.join(MOBILE_ROOT, relPath), 'utf8');
}

function extractFunctionDeclSource(relPath: string, fnName: string): string {
  const src = readMobileFile(relPath);
  const sf = ts.createSourceFile(
    path.basename(relPath),
    src,
    ts.ScriptTarget.Latest,
    true,
    ts.ScriptKind.TSX,
  );
  let found: string | null = null;

  const visit = (node: import('typescript').Node) => {
    if (ts.isFunctionDeclaration(node) && node.name?.text === fnName) {
      found = src.slice(node.getStart(sf), node.getEnd());
    }
    if (!found) ts.forEachChild(node, visit);
  };

  visit(sf);
  assert.ok(found, `expected to find function ${fnName} in ${relPath}`);
  return found;
}

function extractConstFnSource(relPath: string, varName: string): string {
  const src = readMobileFile(relPath);
  const sf = ts.createSourceFile(
    path.basename(relPath),
    src,
    ts.ScriptTarget.Latest,
    true,
    ts.ScriptKind.TSX,
  );
  let found: string | null = null;

  const visit = (node: import('typescript').Node) => {
    if (
      ts.isVariableDeclaration(node) &&
      ts.isIdentifier(node.name) &&
      node.name.text === varName &&
      node.initializer
    ) {
      let expr = node.initializer;
      if (
        ts.isCallExpression(expr) &&
        ts.isIdentifier(expr.expression) &&
        expr.expression.text === 'useCallback' &&
        expr.arguments.length >= 1
      ) {
        expr = expr.arguments[0];
      }
      found = src.slice(expr.getStart(sf), expr.getEnd());
    }
    if (!found) ts.forEachChild(node, visit);
  };

  visit(sf);
  assert.ok(found, `expected to find const ${varName} in ${relPath}`);
  return found;
}

function compileTsxExpr<T>(
  code: string,
  bindings: Record<string, unknown>,
  filename: string,
): T {
  const transpiled = ts.transpileModule(code, {
    compilerOptions: {
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2022,
      jsx: ts.JsxEmit.React,
    },
    fileName: filename,
  });
  const argNames = ['exports', ...Object.keys(bindings)];
  const mod: { exports: { value?: unknown } } = { exports: {} };
  const runner = vm.runInThisContext(
    `(function(${argNames.join(', ')}) {\n${transpiled.outputText}\n})`,
    { filename },
  ) as (...args: unknown[]) => void;
  runner(mod.exports, ...Object.values(bindings));
  return mod.exports.value as T;
}

function createDeferred<T>() {
  let resolve!: (value: T | PromiseLike<T>) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function flushMicrotasks(ticks = 6): Promise<void> {
  return new Promise(resolve => {
    let left = ticks;
    const step = () => {
      left--;
      if (left <= 0) resolve();
      else setImmediate(step);
    };
    setImmediate(step);
  });
}

// ---------------------------------------------------------------------------
// W41-9: TaskDragGrip.onPanResponderTerminate cancels drag (never dispatches)
// ---------------------------------------------------------------------------

describe('W41-9: TaskDragGrip.onPanResponderTerminate cancels drag instead of dispatching', () => {
  interface CapturedPanCallbacks {
    onPanResponderGrant?: (e: { nativeEvent: { pageX: number; pageY: number } }) => void;
    onPanResponderMove?: (e: { nativeEvent: { pageX: number; pageY: number } }) => void;
    onPanResponderRelease?: (e: { nativeEvent: { pageX: number; pageY: number } }) => void;
    onPanResponderTerminate?: (e: { nativeEvent: { pageX: number; pageY: number } }) => void;
  }

  function mountRealTaskDragGrip(props: {
    disabled?: boolean;
    onDragStart: (x: number, y: number) => void;
    onDragMove: (x: number, y: number) => void;
    onDragEnd: (x: number, y: number) => void;
    onDragCancel: () => void;
  }) {
    const fnSrc = extractFunctionDeclSource('src/screens/TasksScreen.tsx', 'TaskDragGrip');
    let capturedCallbacks: CapturedPanCallbacks | null = null;
    const effectCleanups: Array<() => void> = [];

    const React = {
      createElement: (type: unknown, elProps: unknown, ...children: unknown[]) => ({
        type,
        props: elProps,
        children,
      }),
    };

    const TaskDragGrip = compileTsxExpr<(p: Record<string, unknown>) => unknown>(
      `${fnSrc}\nexports.value = TaskDragGrip;`,
      {
        React,
        useRef: <V,>(initial: V) => ({ current: initial }),
        useEffect: (effect: () => void | (() => void)) => {
          const cleanup = effect();
          if (typeof cleanup === 'function') effectCleanups.push(cleanup);
        },
        PanResponder: {
          create: (cbs: CapturedPanCallbacks) => {
            capturedCallbacks = cbs;
            return { panHandlers: {} };
          },
        },
        Haptics: {
          ImpactFeedbackStyle: { Medium: 'medium' },
          impactAsync: async () => {},
        },
        View: 'View',
        Text: 'Text',
        Ionicons: 'Ionicons',
        styles: { dragGrip: {}, dragGripSubtle: {} },
      },
      'TaskDragGrip.wave41.tsx',
    );

    TaskDragGrip({
      theme: { sub: '#111', text2: '#222', text3: '#333' },
      ...props,
    });

    assert.ok(capturedCallbacks, 'PanResponder.create must be invoked by TaskDragGrip');
    return {
      callbacks: capturedCallbacks as CapturedPanCallbacks,
      unmount: () => {
        for (const fn of effectCleanups) fn();
      },
    };
  }

  it('calls onDragCancel and NEVER calls onDragEnd or onDispatchTasks when OS terminates an active drag over a hovered station', () => {
    const task: MobileTaskSummary = {
      id: 'task-w41-9',
      title: 'Fix payment retry',
      status: 'inbox',
      priority: 1,
      source: 'local',
      createdAt: '2026-12-21T00:00:00Z',
      updatedAt: '2026-12-21T00:00:00Z',
    };

    const dragTasksHistory: Array<MobileTaskSummary[] | null> = [];
    const hoverHistory: Array<string | null> = [];
    const hoverStationRef: { current: string | null } = { current: null };
    const dispatchedCalls: Array<{ tasks: MobileTaskSummary[]; stationId: string }> = [];
    let exitSelectModeCount = 0;

    const cancelDragSrc = extractConstFnSource('src/screens/TasksScreen.tsx', 'cancelDrag');
    const endDragSrc = extractConstFnSource('src/screens/TasksScreen.tsx', 'endDrag');

    const cancelDrag = compileTsxExpr<() => void>(
      `exports.value = (${cancelDragSrc});`,
      {
        setDragTasks: (v: MobileTaskSummary[] | null) => dragTasksHistory.push(v),
        setHoverStationId: (v: string | null) => hoverHistory.push(v),
        hoverStationRef,
      },
      'cancelDrag.wave41.ts',
    );

    const endDrag = compileTsxExpr<(x: number, y: number, payload: MobileTaskSummary[]) => void>(
      `exports.value = (${endDragSrc});`,
      {
        hitTestStation: () => 'station-prod-1',
        hoverStationRef,
        setDragTasks: (v: MobileTaskSummary[] | null) => dragTasksHistory.push(v),
        setHoverStationId: (v: string | null) => hoverHistory.push(v),
        Haptics: {
          NotificationFeedbackType: { Success: 'success' },
          notificationAsync: async () => {},
        },
        onDispatchTasks: (tasks: MobileTaskSummary[], stationId: string) => {
          dispatchedCalls.push({ tasks, stationId });
        },
        exitSelectMode: () => {
          exitSelectModeCount++;
        },
      },
      'endDrag.wave41.ts',
    );

    let dragStartCount = 0;
    let dragMoveCount = 0;
    let dragEndCount = 0;
    let dragCancelCount = 0;

    const { callbacks } = mountRealTaskDragGrip({
      onDragStart: () => {
        dragStartCount++;
        dragTasksHistory.push([task]);
      },
      onDragMove: () => {
        dragMoveCount++;
        // User is actively hovering over an AI station when OS interrupts the gesture
        hoverStationRef.current = 'station-prod-1';
        hoverHistory.push('station-prod-1');
      },
      onDragEnd: (x, y) => {
        dragEndCount++;
        endDrag(x, y, [task]);
      },
      onDragCancel: () => {
        dragCancelCount++;
        cancelDrag();
      },
    });

    callbacks.onPanResponderGrant?.({ nativeEvent: { pageX: 120, pageY: 200 } });
    callbacks.onPanResponderMove?.({ nativeEvent: { pageX: 140, pageY: 560 } });
    assert.equal(hoverStationRef.current, 'station-prod-1');

    // OS steals responder (incoming call / notification shade / edge-back gesture)
    callbacks.onPanResponderTerminate?.({ nativeEvent: { pageX: 140, pageY: 560 } });

    assert.equal(dragStartCount, 1);
    assert.equal(dragMoveCount, 1);
    assert.equal(dragCancelCount, 1, 'onPanResponderTerminate must invoke onDragCancel()');
    assert.equal(dragEndCount, 0, 'onPanResponderTerminate must NEVER invoke onDragEnd()');
    assert.equal(
      dispatchedCalls.length,
      0,
      'OS gesture termination must NEVER trigger onDispatchTasks even over a hovered station',
    );
    assert.equal(exitSelectModeCount, 0);
    assert.equal(hoverStationRef.current, null, 'cancelDrag must clear hoverStationRef');
    assert.equal(dragTasksHistory.at(-1), null, 'cancelDrag must clear dragTasks');

    // A stale release or duplicate terminate after cancel must remain a no-op
    callbacks.onPanResponderRelease?.({ nativeEvent: { pageX: 140, pageY: 560 } });
    callbacks.onPanResponderTerminate?.({ nativeEvent: { pageX: 140, pageY: 560 } });
    assert.equal(dragCancelCount, 1);
    assert.equal(dragEndCount, 0);
    assert.equal(dispatchedCalls.length, 0);

    // Normal drag + release still works and dispatches cleanly
    callbacks.onPanResponderGrant?.({ nativeEvent: { pageX: 100, pageY: 200 } });
    callbacks.onPanResponderMove?.({ nativeEvent: { pageX: 140, pageY: 560 } });
    callbacks.onPanResponderRelease?.({ nativeEvent: { pageX: 140, pageY: 560 } });
    assert.equal(dragEndCount, 1, 'normal release must still invoke onDragEnd()');
    assert.equal(dispatchedCalls.length, 1);
    assert.equal(dispatchedCalls[0].stationId, 'station-prod-1');
    assert.equal(exitSelectModeCount, 1);
  });
});

// ---------------------------------------------------------------------------
// W41-10: Android Notification Channel Matrix & subscribePushDeepLinks Guard
// ---------------------------------------------------------------------------

interface ChannelRegistration {
  id: string;
  config: Record<string, unknown>;
}

interface ScheduledCall {
  content: Record<string, unknown>;
  trigger: unknown;
}

interface NotificationResponseLike {
  notification: {
    request: {
      identifier: string;
      content: {
        data?: Record<string, unknown>;
      };
    };
  };
}

interface NotificationsHarness {
  mod: {
    CHANNEL_ALERTS: string;
    CHANNEL_ALERTS_SOUND_ONLY: string;
    CHANNEL_ALERTS_VIBE_ONLY: string;
    CHANNEL_SILENT: string;
    selectAndroidAlertChannelId: (playSound: boolean, playVibe: boolean) => string;
    ensureNotificationChannels: () => Promise<void>;
    triggerLocalAlertNotification: (params: {
      title: string;
      body: string;
      prefs: NotificationPrefs;
      data?: PushDeepLinkTarget;
      urgent?: boolean;
      ignoreDnd?: boolean;
    }) => Promise<boolean>;
    subscribePushDeepLinks: (onTarget: (target: PushDeepLinkTarget) => void) => () => void;
  };
  channels: ChannelRegistration[];
  scheduled: ScheduledCall[];
  vibrateCalls: Array<number | number[]>;
  hapticCalls: string[];
  clearLastRespCount: () => number;
  removedSubsCount: () => number;
  responseListeners: Array<(resp: NotificationResponseLike) => void>;
}

function loadNotificationsModuleWithMocks(opts: {
  platformOS: 'android' | 'ios' | 'web';
  permissionStatus?: 'granted' | 'denied';
  requestStatus?: 'granted' | 'denied';
  scheduleError?: Error;
  getLastNotificationResponseAsync?: () => Promise<NotificationResponseLike | null>;
}): NotificationsHarness {
  const notifPath = path.join(MOBILE_ROOT, 'src', 'push', 'notifications.ts');
  const src = fs.readFileSync(notifPath, 'utf8');
  const transpiled = ts.transpileModule(src, {
    compilerOptions: {
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2022,
      esModuleInterop: true,
    },
    fileName: 'notifications.wave41.ts',
  });

  const channels: ChannelRegistration[] = [];
  const scheduled: ScheduledCall[] = [];
  const vibrateCalls: Array<number | number[]> = [];
  const hapticCalls: string[] = [];
  const responseListeners: Array<(resp: NotificationResponseLike) => void> = [];
  let clearLastRespCalls = 0;
  let removedSubs = 0;

  const mockExpoNotifications = {
    AndroidImportance: { MAX: 5, HIGH: 4, DEFAULT: 3 },
    AndroidNotificationVisibility: { PUBLIC: 1 },
    AndroidNotificationPriority: { MAX: 'max', HIGH: 'high' },
    setNotificationHandler: () => {},
    setNotificationChannelAsync: async (id: string, config: Record<string, unknown>) => {
      channels.push({ id, config });
    },
    getPermissionsAsync: async () => ({ status: opts.permissionStatus ?? 'granted' }),
    requestPermissionsAsync: async () => ({ status: opts.requestStatus ?? opts.permissionStatus ?? 'granted' }),
    scheduleNotificationAsync: async (req: ScheduledCall) => {
      if (opts.scheduleError) throw opts.scheduleError;
      scheduled.push(req);
      return 'notif-id';
    },
    getLastNotificationResponseAsync:
      opts.getLastNotificationResponseAsync ?? (async () => null),
    clearLastNotificationResponseAsync: async () => {
      clearLastRespCalls++;
    },
    addNotificationResponseReceivedListener: (cb: (resp: NotificationResponseLike) => void) => {
      responseListeners.push(cb);
      return {
        remove: () => {
          removedSubs++;
        },
      };
    },
  };

  const mockExpoHaptics = {
    NotificationFeedbackType: { Warning: 'warning', Success: 'success' },
    notificationAsync: async (type: string) => {
      hapticCalls.push(type);
    },
  };

  const customRequire = (specifier: string): unknown => {
    if (specifier === 'react-native') {
      return {
        Platform: { OS: opts.platformOS },
        Vibration: {
          vibrate: (pattern: number | number[]) => {
            vibrateCalls.push(pattern);
          },
        },
      };
    }
    if (specifier === 'expo-notifications') {
      return mockExpoNotifications;
    }
    if (specifier === 'expo-haptics') {
      return mockExpoHaptics;
    }
    if (specifier === './routing.ts' || specifier === './routing') {
      return pushRouting;
    }
    throw new Error(`Unexpected require in notifications.ts harness: ${specifier}`);
  };

  const mod: { exports: Record<string, unknown> } = { exports: {} };
  const fn = vm.runInThisContext(
    `(function(exports, require, module) {\n${transpiled.outputText}\n})`,
    { filename: 'notifications.wave41.cjs' },
  ) as (
    exports: Record<string, unknown>,
    req: (s: string) => unknown,
    m: { exports: Record<string, unknown> },
  ) => void;

  fn(mod.exports, customRequire, mod);

  return {
    mod: mod.exports as unknown as NotificationsHarness['mod'],
    channels,
    scheduled,
    vibrateCalls,
    hapticCalls,
    clearLastRespCount: () => clearLastRespCalls,
    removedSubsCount: () => removedSubs,
    responseListeners,
  };
}

const BASE_PREFS: NotificationPrefs = {
  notifyCheckpoint: true,
  notifyDone: true,
  notifyCodeReview: true,
  dndStart: '',
  dndEnd: '',
};

describe('W41-10: Android Notification Channel Preference Matrix & Vibration Deduplication', () => {
  it('selectAndroidAlertChannelId maps all 4 (playSound, playVibe) combinations deterministically', () => {
    assert.equal(selectAndroidAlertChannelId(true, true), CHANNEL_ALERTS);
    assert.equal(selectAndroidAlertChannelId(true, false), CHANNEL_ALERTS_SOUND_ONLY);
    assert.equal(selectAndroidAlertChannelId(false, true), CHANNEL_ALERTS_VIBE_ONLY);
    assert.equal(selectAndroidAlertChannelId(false, false), CHANNEL_SILENT);

    const uniqueIds = new Set([
      CHANNEL_ALERTS,
      CHANNEL_ALERTS_SOUND_ONLY,
      CHANNEL_ALERTS_VIBE_ONLY,
      CHANNEL_SILENT,
    ]);
    assert.equal(uniqueIds.size, 4, 'all 4 Android channel IDs must be distinct');
  });

  it('registers all 4 Android channels and dispatches each (soundEnabled, vibrateEnabled) pair without unwanted or triple vibration', async () => {
    const h = loadNotificationsModuleWithMocks({ platformOS: 'android' });

    const cases: Array<{
      name: string;
      soundEnabled: boolean;
      vibrateEnabled: boolean;
      expectedChannelId: string;
      expectedSound: 'default' | false;
    }> = [
      {
        name: 'sound + vibe',
        soundEnabled: true,
        vibrateEnabled: true,
        expectedChannelId: CHANNEL_ALERTS,
        expectedSound: 'default',
      },
      {
        name: 'sound only (vibrate disabled)',
        soundEnabled: true,
        vibrateEnabled: false,
        expectedChannelId: CHANNEL_ALERTS_SOUND_ONLY,
        expectedSound: 'default',
      },
      {
        name: 'vibe only (sound disabled, MAX heads-up)',
        soundEnabled: false,
        vibrateEnabled: true,
        expectedChannelId: CHANNEL_ALERTS_VIBE_ONLY,
        expectedSound: false,
      },
      {
        name: 'silent (sound & vibe both disabled)',
        soundEnabled: false,
        vibrateEnabled: false,
        expectedChannelId: CHANNEL_SILENT,
        expectedSound: false,
      },
    ];

    for (const tc of cases) {
      h.scheduled.length = 0;
      h.vibrateCalls.length = 0;
      h.hapticCalls.length = 0;

      const ok = await h.mod.triggerLocalAlertNotification({
        title: `Test ${tc.name}`,
        body: 'Body',
        prefs: {
          ...BASE_PREFS,
          soundEnabled: tc.soundEnabled,
          vibrateEnabled: tc.vibrateEnabled,
        },
        urgent: true,
      });

      assert.equal(ok, true, `${tc.name}: expected notification scheduling to succeed`);
      assert.equal(h.scheduled.length, 1, `${tc.name}: expected 1 scheduled notification`);
      assert.deepEqual(
        h.scheduled[0].trigger,
        { channelId: tc.expectedChannelId },
        `${tc.name}: wrong Android channelId`,
      );
      assert.equal(
        h.scheduled[0].content.sound,
        tc.expectedSound,
        `${tc.name}: wrong notification content.sound`,
      );
      assert.equal(
        h.vibrateCalls.length,
        0,
        `${tc.name}: Android must not fire manual Vibration.vibrate alongside channel delivery`,
      );
      assert.equal(
        h.hapticCalls.length,
        0,
        `${tc.name}: Android must not fire redundant Haptics.notificationAsync on successful channel delivery`,
      );
    }

    // Verify all 4 channels were registered once with exact Android channel properties
    assert.equal(h.channels.length, 4, 'ensureNotificationChannels must register all 4 channels');
    const byId = new Map(h.channels.map(c => [c.id, c.config]));

    assert.equal(byId.get(CHANNEL_ALERTS)?.importance, 5);
    assert.equal(byId.get(CHANNEL_ALERTS)?.sound, 'default');
    assert.equal(byId.get(CHANNEL_ALERTS)?.enableVibrate, true);
    assert.deepEqual(byId.get(CHANNEL_ALERTS)?.vibrationPattern, [0, 180, 90, 220]);

    assert.equal(byId.get(CHANNEL_ALERTS_SOUND_ONLY)?.importance, 5);
    assert.equal(byId.get(CHANNEL_ALERTS_SOUND_ONLY)?.sound, 'default');
    assert.equal(byId.get(CHANNEL_ALERTS_SOUND_ONLY)?.enableVibrate, false);

    assert.equal(byId.get(CHANNEL_ALERTS_VIBE_ONLY)?.importance, 5);
    assert.equal(byId.get(CHANNEL_ALERTS_VIBE_ONLY)?.sound, null);
    assert.equal(byId.get(CHANNEL_ALERTS_VIBE_ONLY)?.enableVibrate, true);
    assert.deepEqual(byId.get(CHANNEL_ALERTS_VIBE_ONLY)?.vibrationPattern, [0, 180, 90, 220]);

    assert.equal(byId.get(CHANNEL_SILENT)?.importance, 3);
    assert.equal(byId.get(CHANNEL_SILENT)?.sound, null);
    assert.equal(byId.get(CHANNEL_SILENT)?.enableVibrate, false);
  });

  it('keeps Haptics fallback on Android permission denial / iOS when vibrateEnabled is true, and NEVER vibrates when vibrateEnabled is false', async () => {
    // Android permission denied: vibrateEnabled: true -> single Haptics fallback, no Vibration.vibrate
    const androidDenied = loadNotificationsModuleWithMocks({
      platformOS: 'android',
      permissionStatus: 'denied',
      requestStatus: 'denied',
    });
    const deniedOkVibe = await androidDenied.mod.triggerLocalAlertNotification({
      title: 'Alert',
      body: 'Permission denied',
      prefs: { ...BASE_PREFS, soundEnabled: true, vibrateEnabled: true },
      urgent: true,
    });
    assert.equal(deniedOkVibe, false);
    assert.deepEqual(androidDenied.hapticCalls, ['warning']);
    assert.equal(androidDenied.vibrateCalls.length, 0);

    // Android permission denied: vibrateEnabled: false -> NEVER vibrates
    androidDenied.hapticCalls.length = 0;
    const deniedOkNoVibe = await androidDenied.mod.triggerLocalAlertNotification({
      title: 'Alert',
      body: 'Permission denied silent',
      prefs: { ...BASE_PREFS, soundEnabled: true, vibrateEnabled: false },
      urgent: true,
    });
    assert.equal(deniedOkNoVibe, false);
    assert.equal(androidDenied.hapticCalls.length, 0);
    assert.equal(androidDenied.vibrateCalls.length, 0);

    // iOS: keeps Haptics when vibrateEnabled is true, respects false
    const ios = loadNotificationsModuleWithMocks({ platformOS: 'ios' });
    const iosVibeOk = await ios.mod.triggerLocalAlertNotification({
      title: 'iOS Alert',
      body: 'With haptics',
      prefs: { ...BASE_PREFS, soundEnabled: true, vibrateEnabled: true },
      urgent: false,
    });
    assert.equal(iosVibeOk, true);
    assert.equal(ios.scheduled[0].trigger, null);
    assert.deepEqual(ios.hapticCalls, ['success']);
    assert.equal(ios.vibrateCalls.length, 0);

    ios.hapticCalls.length = 0;
    const iosNoVibeOk = await ios.mod.triggerLocalAlertNotification({
      title: 'iOS Alert',
      body: 'No haptics',
      prefs: { ...BASE_PREFS, soundEnabled: true, vibrateEnabled: false },
      urgent: true,
    });
    assert.equal(iosNoVibeOk, true);
    assert.equal(ios.hapticCalls.length, 0);
    assert.equal(ios.vibrateCalls.length, 0);
  });
});

describe('W41-10: subscribePushDeepLinks disposed guard prevents stale callback & dedup poisoning', () => {
  it('ignores cold-start getLastNotificationResponseAsync resolved after unsubscribe without poisoning lastHandledNotificationId', async () => {
    const firstColdStart = createDeferred<NotificationResponseLike | null>();
    const secondColdStart = createDeferred<NotificationResponseLike | null>();
    let callIdx = 0;

    const coldStartResponse: NotificationResponseLike = {
      notification: {
        request: {
          identifier: 'cold-start-notif-41',
          content: {
            data: {
              hostId: 'host-alpha',
              targetType: 'task',
              targetId: 'task-41',
              spaceId: 'space-1',
              syncKey: 'local:task-41',
            },
          },
        },
      },
    };

    const h = loadNotificationsModuleWithMocks({
      platformOS: 'android',
      getLastNotificationResponseAsync: () => {
        callIdx++;
        return callIdx === 1 ? firstColdStart.promise : secondColdStart.promise;
      },
    });

    const staleTargets: PushDeepLinkTarget[] = [];
    const activeTargets: PushDeepLinkTarget[] = [];

    // 1. Mount first subscription and immediately unsubscribe before cold-start promise settles
    const unsubFirst = h.mod.subscribePushDeepLinks(target => {
      staleTargets.push(target);
    });
    unsubFirst();
    assert.equal(h.removedSubsCount(), 1, 'unsubscribe must call sub.remove()');

    // 2. Stale cold-start promise resolves AFTER unsubscribe
    firstColdStart.resolve(coldStartResponse);
    await flushMicrotasks();

    assert.equal(
      staleTargets.length,
      0,
      'disposed subscription must NOT invoke stale onTarget callback',
    );
    assert.equal(
      h.clearLastRespCount(),
      0,
      'disposed subscription must NOT clear last notification response before active subscriber consumes it',
    );

    // Even a late event routed to the disposed listener must be ignored
    h.responseListeners[0]?.(coldStartResponse);
    assert.equal(staleTargets.length, 0);

    // 3. Subsequent active subscription must still receive the cold-start deep link
    const unsubSecond = h.mod.subscribePushDeepLinks(target => {
      activeTargets.push(target);
    });
    secondColdStart.resolve(coldStartResponse);
    await flushMicrotasks();

    assert.equal(
      activeTargets.length,
      1,
      'active subscription must receive cold-start deep link (lastHandledNotificationId must not be poisoned)',
    );
    assert.deepEqual(activeTargets[0], {
      hostId: 'host-alpha',
      targetType: 'task',
      targetId: 'task-41',
      spaceId: 'space-1',
      syncKey: 'local:task-41',
    });
    assert.equal(h.clearLastRespCount(), 1);

    // 4. Duplicate delivery of the already-handled ID to the active subscription is still deduped
    h.responseListeners[1]?.(coldStartResponse);
    assert.equal(activeTargets.length, 1);

    unsubSecond();
    assert.equal(h.removedSubsCount(), 2);
  });
});
