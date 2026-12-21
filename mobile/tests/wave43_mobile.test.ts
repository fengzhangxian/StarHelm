import assert from 'node:assert/strict';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import path from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import { reconcileSpacePeers } from '../src/storage/spaceStore.ts';
import {
  SpaceRouter,
  isPeerConnectReachable,
  recommendDispatchHost,
} from '../src/transport/spaceRouter.ts';
import type {
  MobileSpacePeer,
  MobileSyncSpaceInfo,
  PairedHostRecord,
} from '../src/types.ts';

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
// W43-7: isPeerConnectReachable, recommendDispatchHost & SpaceRouter
// ---------------------------------------------------------------------------

describe('W43-7: isPeerConnectReachable & SpaceRouter connect-disabled peer filtering', () => {
  it('isPeerConnectReachable rejects offline, missing hostId, and connect/mobileConnect-disabled peers', () => {
    assert.equal(isPeerConnectReachable(null), false);
    assert.equal(isPeerConnectReachable(undefined), false);
    assert.equal(isPeerConnectReachable({ hostId: '', online: true }), false);
    assert.equal(isPeerConnectReachable({ hostId: 'pc-1', online: false }), false);
    assert.equal(
      isPeerConnectReachable({
        hostId: 'pc-sync-only',
        online: true,
        connectEnabled: true,
        mobileConnectEnabled: false,
      }),
      false,
    );
    assert.equal(
      isPeerConnectReachable({
        hostId: 'pc-connect-off',
        online: true,
        connectEnabled: false,
        mobileConnectEnabled: true,
      }),
      false,
    );
    assert.equal(
      isPeerConnectReachable({
        hostId: 'pc-connect-off-legacy',
        online: true,
        connectEnabled: false,
      }),
      false,
    );

    // Reachable: explicit true or legacy undefined flags
    assert.equal(
      isPeerConnectReachable({
        hostId: 'pc-full',
        online: true,
        connectEnabled: true,
        mobileConnectEnabled: true,
      }),
      true,
    );
    assert.equal(
      isPeerConnectReachable({
        hostId: 'pc-legacy',
        online: true,
      }),
      true,
    );
  });

  const makePeer = (overrides: Partial<MobileSpacePeer> & { hostId: string }): MobileSpacePeer => ({
    hostName: overrides.hostId,
    hostPubKey: `pub-${overrides.hostId}`,
    online: true,
    activeRuns: 0,
    routes: [{ kind: 'lan', baseUrl: `http://192.168.1.10:19876`, priority: 1 }],
    lastHeartbeat: '2026-12-21T01:00:00Z',
    ...overrides,
  });

  it('recommendDispatchHost skips idle mobileConnectEnabled=false and connectEnabled=false peers in favor of reachable peers', () => {
    const peers: MobileSpacePeer[] = [
      makePeer({
        hostId: 'pc-sync-only-idle',
        online: true,
        connectEnabled: true,
        mobileConnectEnabled: false,
        activeRuns: 0,
        routes: [{ kind: 'lan', baseUrl: 'http://192.168.1.2:19876', priority: 1 }],
      }),
      makePeer({
        hostId: 'pc-connect-off-idle',
        online: true,
        connectEnabled: false,
        activeRuns: 0,
        routes: [{ kind: 'lan', baseUrl: 'http://192.168.1.3:19876', priority: 1 }],
      }),
      makePeer({
        hostId: 'pc-reachable-busy',
        online: true,
        connectEnabled: true,
        mobileConnectEnabled: true,
        activeRuns: 3,
        routes: [{ kind: 'relay', baseUrl: 'https://relay.example.com/h/pc-reachable-busy', priority: 3 }],
      }),
    ];

    const rec = recommendDispatchHost(peers);
    assert.ok(rec);
    assert.equal(rec.hostId, 'pc-reachable-busy');

    // When only sync-only / connect-disabled peers are online, returns null
    const none = recommendDispatchHost(peers.slice(0, 2));
    assert.equal(none, null);
  });

  it('SpaceRouter.getOnlinePeers and routeAction return target_host_offline / owner_offline_fallback for connect-disabled peers', () => {
    const peers: MobileSpacePeer[] = [
      makePeer({
        hostId: 'pc-sync-only',
        online: true,
        connectEnabled: true,
        mobileConnectEnabled: false,
        activeRuns: 0,
      }),
      makePeer({
        hostId: 'pc-connect-off',
        online: true,
        connectEnabled: false,
        activeRuns: 0,
      }),
      makePeer({
        hostId: 'pc-reachable',
        online: true,
        connectEnabled: true,
        mobileConnectEnabled: true,
        activeRuns: 2,
        routes: [{ kind: 'relay', baseUrl: 'https://relay.example.com/h/pc-reachable', priority: 3 }],
      }),
    ];
    const spaceInfo: MobileSyncSpaceInfo = {
      spaceId: 'sp-w43-routing',
      groupEpoch: 4,
      mailboxKind: 'relay',
      peers,
    };

    const router = new SpaceRouter(spaceInfo, 'pc-reachable');

    // getOnlinePeers excludes both connect-disabled peers
    assert.deepEqual(
      router.getOnlinePeers().map(p => p.hostId),
      ['pc-reachable'],
    );

    // Explicit dispatch to mobileConnectEnabled=false peer -> target_host_offline
    const dispSyncOnly = router.routeAction('mobile.dispatchTask', { targetHostId: 'pc-sync-only' });
    assert.equal(dispSyncOnly.reason, 'target_host_offline');
    assert.equal(dispSyncOnly.host, null);
    assert.equal(dispSyncOnly.hostId, '');

    // Explicit dispatch to connectEnabled=false peer -> target_host_offline
    const dispConnectOff = router.routeAction('mobile.dispatchTask', { targetHostId: 'pc-connect-off' });
    assert.equal(dispConnectOff.reason, 'target_host_offline');
    assert.equal(dispConnectOff.host, null);

    // Auto dispatch selects reachable peer
    const dispAuto = router.routeAction('mobile.dispatchTask');
    assert.equal(dispAuto.reason, 'recommended_least_busy');
    assert.equal(dispAuto.hostId, 'pc-reachable');

    // Live control action targeting mobileConnectEnabled=false owner -> owner_offline_fallback
    const liveSyncOnly = router.routeAction('mobile.getTaskScreen', {
      task: { ownerHostId: 'pc-sync-only' },
    });
    assert.equal(liveSyncOnly.kind, 'live_control');
    assert.equal(liveSyncOnly.reason, 'owner_offline_fallback');
    assert.equal(liveSyncOnly.hostId, 'pc-reachable');
    assert.equal(liveSyncOnly.routedToOwner, false);
    assert.equal(liveSyncOnly.fallbackUsed, true);
    assert.equal(liveSyncOnly.handoffAvailable, true);

    // Live control action targeting connectEnabled=false owner -> owner_offline_fallback
    const liveConnectOff = router.routeAction('mobile.sendSteer', {
      task: { ownerHostId: 'pc-connect-off' },
    });
    assert.equal(liveConnectOff.reason, 'owner_offline_fallback');
    assert.equal(liveConnectOff.hostId, 'pc-reachable');
    assert.equal(liveConnectOff.handoffAvailable, true);

    // Ledger action with preferredHostId set to sync-only peer still routes to reachable peer
    const ledgerDec = router.routeAction('mobile.listTasks', { preferredHostId: 'pc-sync-only' });
    assert.equal(ledgerDec.kind, 'ledger');
    assert.equal(ledgerDec.hostId, 'pc-reachable');
    assert.equal(ledgerDec.fallbackUsed, true);
  });
});

// ---------------------------------------------------------------------------
// W43-7: reconcileSpacePeers alias/customName & connect flags preservation
// ---------------------------------------------------------------------------

describe('W43-7: reconcileSpacePeers preserves memberAliases, customName, connectEnabled, and mobileConnectEnabled', () => {
  it('resolves aliasName > customName > hostName > hostId and preserves connect flags for both existing and newly discovered peers', () => {
    const existingHosts: PairedHostRecord[] = [
      {
        hostId: 'host-existing',
        hostName: 'Old Local Name',
        hostPubKey: 'pub-existing',
        deviceId: 'dev-shared',
        relayUrl: 'https://relay.example.com',
        lastRoutes: [],
        spaceId: 'sp-w43',
      },
    ];

    const spaceInfo: MobileSyncSpaceInfo = {
      spaceId: 'sp-w43',
      groupEpoch: 5,
      mailboxKind: 'relay',
      relayUrl: 'https://relay.example.com',
      memberAliases: {
        'HOST-EXISTING': '  Existing Alias  ',
        'HOST-NEW-ALIAS': 'Office Mac Alias',
      },
      peers: [
        {
          hostId: 'host-existing',
          hostName: 'Host Raw Name',
          customName: 'Existing Custom Name',
          hostPubKey: 'pub-existing',
          online: true,
          connectEnabled: true,
          mobileConnectEnabled: false,
          activeRuns: 1,
          routes: [],
        },
        {
          hostId: 'host-new-alias',
          hostName: 'Raw Host B',
          customName: 'Custom B',
          hostPubKey: 'pub-new-alias',
          online: true,
          connectEnabled: true,
          mobileConnectEnabled: false,
          activeRuns: 0,
          routes: [],
        },
        {
          hostId: 'host-new-custom',
          hostName: 'Raw Host C',
          customName: 'Home Studio Custom',
          hostPubKey: 'pub-new-custom',
          online: true,
          connectEnabled: false,
          mobileConnectEnabled: false,
          activeRuns: 0,
          routes: [],
        },
        {
          hostId: 'host-new-full',
          hostName: 'Raw Host D',
          hostPubKey: 'pub-new-full',
          online: true,
          connectEnabled: true,
          mobileConnectEnabled: true,
          activeRuns: 2,
          routes: [],
        },
        {
          hostId: 'host-new-id-fallback',
          hostName: '   ',
          customName: '  ',
          hostPubKey: 'pub-new-fallback',
          online: false,
          activeRuns: 0,
          routes: [],
        },
      ],
    };

    const reconciled = reconcileSpacePeers(existingHosts, spaceInfo, 'host-existing');
    assert.equal(reconciled.length, 5);

    const existing = reconciled.find(h => h.hostId === 'host-existing')!;
    assert.equal(existing.hostName, 'Existing Alias');
    assert.equal(existing.connectEnabled, true);
    assert.equal(existing.mobileConnectEnabled, false);

    const newAlias = reconciled.find(h => h.hostId === 'host-new-alias')!;
    assert.equal(newAlias.hostName, 'Office Mac Alias');
    assert.equal(newAlias.connectEnabled, true);
    assert.equal(newAlias.mobileConnectEnabled, false);

    const newCustom = reconciled.find(h => h.hostId === 'host-new-custom')!;
    assert.equal(newCustom.hostName, 'Home Studio Custom');
    assert.equal(newCustom.connectEnabled, false);
    assert.equal(newCustom.mobileConnectEnabled, false);

    const newFull = reconciled.find(h => h.hostId === 'host-new-full')!;
    assert.equal(newFull.hostName, 'Raw Host D');
    assert.equal(newFull.connectEnabled, true);
    assert.equal(newFull.mobileConnectEnabled, true);

    const newFallback = reconciled.find(h => h.hostId === 'host-new-id-fallback')!;
    assert.equal(newFallback.hostName, 'host-new-id-fallback');
    assert.equal(newFallback.connectEnabled, undefined);
    assert.equal(newFallback.mobileConnectEnabled, undefined);
  });
});

// ---------------------------------------------------------------------------
// W43-8: FilePreviewModal export single-flight + stale guards & FlatList fix
// ---------------------------------------------------------------------------

describe('W43-8: FilePreviewModal export guards & accurate wrapping code FlatList', () => {
  interface VNode {
    type: unknown;
    props: Record<string, unknown> | null;
    children: unknown[];
  }

  function findElements(node: unknown, predicate: (v: VNode) => boolean): VNode[] {
    const out: VNode[] = [];
    const walk = (cur: unknown) => {
      if (!cur) return;
      if (Array.isArray(cur)) {
        for (const item of cur) walk(item);
        return;
      }
      if (typeof cur === 'object' && 'type' in cur && 'children' in cur) {
        const vn = cur as VNode;
        if (predicate(vn)) out.push(vn);
        walk(vn.children);
      }
    };
    walk(node);
    return out;
  }

  function createFilePreviewModalHarness() {
    const fnSrc = extractFunctionDeclSource('src/components/FilePreviewModal.tsx', 'FilePreviewModal');

    let currentPreview: Record<string, unknown> | null = null;
    const stateSlots: unknown[] = [];
    const stateSettersLog: Array<{ slot: number; value: unknown }> = [];
    const refSlots: Array<{ current: unknown }> = [];
    const effectSlots: Array<{ deps?: unknown[]; cleanup?: () => void }> = [];
    let stateIdx = 0;
    let refIdx = 0;
    let effectIdx = 0;

    const saveCalls: Array<{ payload: unknown; title: string }> = [];
    const shareCalls: Array<{ payload: unknown; title: string }> = [];
    const alertCalls: Array<{ title: string; msg: string }> = [];
    const hapticNotificationCalls: string[] = [];

    let saveImpl: (payload: unknown, title: string) => Promise<string> = async () => '已保存';
    let shareImpl: (payload: unknown, title: string) => Promise<void> = async () => {};

    const React = {
      createElement: (type: unknown, props: Record<string, unknown> | null, ...children: unknown[]): VNode => ({
        type,
        props,
        children,
      }),
    };

    const useState = <T,>(initial: T | (() => T)): [T, (next: T | ((prev: T) => T)) => void] => {
      const idx = stateIdx++;
      if (!(idx in stateSlots)) {
        stateSlots[idx] = typeof initial === 'function' ? (initial as () => T)() : initial;
      }
      const setter = (next: T | ((prev: T) => T)) => {
        const val = typeof next === 'function' ? (next as (prev: T) => T)(stateSlots[idx] as T) : next;
        stateSlots[idx] = val;
        stateSettersLog.push({ slot: idx, value: val });
      };
      return [stateSlots[idx] as T, setter];
    };

    const useRef = <T,>(initial: T): { current: T } => {
      const idx = refIdx++;
      if (!(idx in refSlots)) {
        refSlots[idx] = { current: initial };
      }
      return refSlots[idx] as { current: T };
    };

    const useEffect = (effect: () => void | (() => void), deps?: unknown[]) => {
      const idx = effectIdx++;
      const prev = effectSlots[idx];
      const changed =
        !prev ||
        !deps ||
        !prev.deps ||
        deps.length !== prev.deps.length ||
        deps.some((d, i) => !Object.is(d, prev.deps![i]));
      if (changed) {
        if (prev?.cleanup) prev.cleanup();
        const cleanup = effect();
        effectSlots[idx] = { deps, cleanup: typeof cleanup === 'function' ? cleanup : undefined };
      }
    };

    const useMemo = <T,>(factory: () => T): T => factory();
    const useCallback = <T,>(fn: T): T => fn;

    const FilePreviewModal = compileTsxExpr<(props: { theme: Record<string, unknown> }) => VNode | null>(
      `${fnSrc}\nexports.value = FilePreviewModal;`,
      {
        React,
        useState,
        useRef,
        useEffect,
        useMemo,
        useCallback,
        usePreview: () => ({
          activePreview: currentPreview,
          closePreview: () => {},
          retryActivePreview: () => {},
          retryActiveImageWithProxy: () => {},
        }),
        useSafeAreaInsets: () => ({ top: 0, bottom: 0, left: 0, right: 0 }),
        Platform: { OS: 'ios' },
        NativeWebView: null,
        IOS_BUNDLE_DIR: '',
        Haptics: {
          ImpactFeedbackStyle: { Light: 'light' },
          NotificationFeedbackType: { Success: 'success' },
          impactAsync: async () => {},
          notificationAsync: async (t: string) => {
            hapticNotificationCalls.push(t);
          },
          selectionAsync: async () => {},
        },
        Alert: {
          alert: (title: string, msg: string) => {
            alertCalls.push({ title, msg });
          },
        },
        savePreviewPayloadLocally: (payload: unknown, title: string) => {
          saveCalls.push({ payload, title });
          return saveImpl(payload, title);
        },
        sharePreviewPayload: (payload: unknown, title: string) => {
          shareCalls.push({ payload, title });
          return shareImpl(payload, title);
        },
        formatFileSize: (n: number) => `${n} B`,
        getParentDir: () => '',
        injectResponsiveViewport: (s: string) => s,
        buildSvgPreviewHtml: (s: string) => s,
        OverlayPortal: 'OverlayPortal',
        SafeAreaView: 'SafeAreaView',
        View: 'View',
        Text: 'Text',
        Pressable: 'Pressable',
        ScrollView: 'ScrollView',
        FlatList: 'FlatList',
        ActivityIndicator: 'ActivityIndicator',
        Ionicons: 'Ionicons',
        GlassSurface: 'GlassSurface',
        MarkdownView: 'MarkdownView',
        MermaidBlock: 'MermaidBlock',
        DiffCodeView: 'DiffCodeView',
        ZoomableImageCanvas: 'ZoomableImageCanvas',
        RADIUS: { pill: 999 },
        styles: new Proxy({}, { get: () => ({}) }),
      },
      'FilePreviewModal.wave43.tsx',
    );

    const theme = {
      bg: '#fff',
      border: '#ddd',
      sub: '#eee',
      text1: '#111',
      text2: '#222',
      text3: '#333',
      accent: '#07f',
      accentSoft: '#def',
      ok: '#0a0',
      warn: '#fa0',
      warnSoft: '#fec',
      err: '#f00',
      errSoft: '#fee',
      codeBlockBg: '#111',
      codeBlockText: '#eee',
      glassBgStrong: '#fff',
      mermaid: { bg: '#fff' },
    };

    const render = (preview: Record<string, unknown> | null): VNode | null => {
      currentPreview = preview;
      stateIdx = 0;
      refIdx = 0;
      effectIdx = 0;
      return FilePreviewModal({ theme });
    };

    const unmount = () => {
      for (const slot of effectSlots) {
        if (slot?.cleanup) slot.cleanup();
      }
    };

    const getExportButtons = (tree: VNode | null) => {
      const pressables = findElements(tree, v => v.type === 'Pressable' && typeof v.props?.onPress === 'function');
      const hasText = (node: VNode, needle: string) =>
        findElements(node, v => v.type === 'Text').some(t =>
          t.children.some(c => typeof c === 'string' && c.includes(needle)),
        );
      const saveBtn = pressables.find(p => hasText(p, '保存'));
      const shareBtn = pressables.find(p => hasText(p, '分享'));
      return { saveBtn, shareBtn };
    };

    // State slots in FilePreviewModal:
    // 0: viewMode, 1: rotationDeg, 2: resetSignal, 3: zoomAction, 4: imgScale, 5: imgDirty, 6: exportBusy, 7: toastMsg
    const getExportBusy = () => stateSlots[6] as boolean;
    const getToastMsg = () => stateSlots[7] as string;

    return {
      render,
      unmount,
      getExportButtons,
      getExportBusy,
      getToastMsg,
      stateSettersLog,
      saveCalls,
      shareCalls,
      alertCalls,
      hapticNotificationCalls,
      setSaveImpl: (fn: typeof saveImpl) => {
        saveImpl = fn;
      },
      setShareImpl: (fn: typeof shareImpl) => {
        shareImpl = fn;
      },
    };
  }

  it('synchronously suppresses double-tap on handleSave / handleShare before React re-renders and resets in finally', async () => {
    const h = createFilePreviewModalHarness();
    const saveDef = createDeferred<string>();
    const shareDef = createDeferred<void>();
    h.setSaveImpl(() => saveDef.promise);
    h.setShareImpl(() => shareDef.promise);

    const preview = {
      title: 'report.txt',
      sourceTarget: '/tmp/report.txt',
      loading: false,
      payload: { kind: 'code', name: 'report.txt', content: 'hello world' },
    };
    const tree = h.render(preview);
    const { saveBtn, shareBtn } = h.getExportButtons(tree);
    assert.ok(saveBtn && shareBtn, 'expected Save and Share buttons');

    // Double-tap Save + cross-tap Share synchronously in the same tick (no re-render in between)
    (saveBtn.props!.onPress as () => void)();
    (saveBtn.props!.onPress as () => void)();
    (shareBtn.props!.onPress as () => void)();

    assert.equal(h.saveCalls.length, 1, 'second synchronous Save tap must be suppressed');
    assert.equal(h.shareCalls.length, 0, 'concurrent Share tap while Save is busy must be suppressed');
    assert.equal(h.getExportBusy(), true);

    saveDef.resolve('已保存到本地');
    await flushMicrotasks();

    assert.equal(h.getToastMsg(), '已保存到本地');
    assert.equal(h.getExportBusy(), false);
    assert.equal(h.hapticNotificationCalls.length, 1);

    // After Save completes, Share double-tap is also single-flight guarded
    (shareBtn.props!.onPress as () => void)();
    (shareBtn.props!.onPress as () => void)();
    assert.equal(h.shareCalls.length, 1, 'second synchronous Share tap must be suppressed');
    assert.equal(h.getExportBusy(), true);

    shareDef.resolve();
    await flushMicrotasks();
    assert.equal(h.getExportBusy(), false);

    h.unmount();
  });

  it('suppresses stale showToast, Alert.alert, and setExportBusy updates when activePreview changes or modal closes mid-export', async () => {
    const h = createFilePreviewModalHarness();
    const saveDef = createDeferred<string>();
    h.setSaveImpl(() => saveDef.promise);

    const previewA = {
      title: 'fileA.txt',
      sourceTarget: '/tmp/fileA.txt',
      loading: false,
      payload: { kind: 'code', name: 'fileA.txt', content: 'AAA' },
    };
    const treeA = h.render(previewA);
    const { saveBtn: saveBtnA } = h.getExportButtons(treeA);
    assert.ok(saveBtnA);

    // Start Save on Preview A
    (saveBtnA.props!.onPress as () => void)();
    assert.equal(h.saveCalls.length, 1);

    // Switch to Preview B while Save A is still pending
    const previewB = {
      title: 'fileB.txt',
      sourceTarget: '/tmp/fileB.txt',
      loading: false,
      payload: { kind: 'code', name: 'fileB.txt', content: 'BBB' },
    };
    const treeB = h.render(previewB);
    const setterCountAfterSwitch = h.stateSettersLog.length;

    // Resolve stale Save A
    saveDef.resolve('已保存 fileA');
    await flushMicrotasks();

    assert.equal(h.getToastMsg(), '', 'stale Save A must not show toast over Preview B');
    assert.equal(h.hapticNotificationCalls.length, 0, 'stale Save A must not trigger success haptic');
    assert.equal(
      h.stateSettersLog.length,
      setterCountAfterSwitch,
      'stale Save A must not call setToastMsg or setExportBusy after preview switched',
    );

    // exportBusyRef must have been cleared in finally so Preview B can export cleanly
    const shareDefB = createDeferred<void>();
    h.setShareImpl(() => shareDefB.promise);
    const { shareBtn: shareBtnB } = h.getExportButtons(treeB);
    assert.ok(shareBtnB);
    (shareBtnB.props!.onPress as () => void)();
    assert.equal(h.shareCalls.length, 1, 'Preview B Share must work after stale Save A released exportBusyRef');

    // Close modal (activePreview = null) while Share B is pending, then reject Share B
    h.render(null);
    const setterCountAfterClose = h.stateSettersLog.length;
    shareDefB.reject(new Error('分享组件错误'));
    await flushMicrotasks();

    assert.equal(h.alertCalls.length, 0, 'stale Share B error must not trigger Alert.alert after modal closed');
    assert.equal(
      h.stateSettersLog.length,
      setterCountAfterClose,
      'stale Share B finally must not call setExportBusy after modal closed',
    );

    // Also verify unmount suppresses stale Save error Alert.alert
    const saveDefC = createDeferred<string>();
    h.setSaveImpl(() => saveDefC.promise);
    const treeC = h.render(previewA);
    const { saveBtn: saveBtnC } = h.getExportButtons(treeC);
    assert.ok(saveBtnC);
    (saveBtnC.props!.onPress as () => void)();
    h.unmount();
    const setterCountAfterUnmount = h.stateSettersLog.length;
    saveDefC.reject(new Error('磁盘已满'));
    await flushMicrotasks();

    assert.equal(h.alertCalls.length, 0, 'unmounted modal must not trigger Alert.alert');
    assert.equal(
      h.stateSettersLog.length,
      setterCountAfterUnmount,
      'unmounted modal must not call setExportBusy in finally',
    );
  });

  it('omits inaccurate hardcoded getItemLayout on the wrapping code FlatList', () => {
    const src = readMobileFile('src/components/FilePreviewModal.tsx');
    assert.equal(
      /getItemLayout\s*=/.test(src),
      false,
      'FilePreviewModal must not pass hardcoded getItemLayout to the wrapping code FlatList',
    );

    // Also verify at runtime by rendering >80 lines of code and inspecting the rendered FlatList props
    const h = createFilePreviewModalHarness();
    const longCode = Array.from({ length: 100 }, (_, i) => `const line${i} = "${'x'.repeat(120)}";`).join('\n');
    const tree = h.render({
      title: 'long.ts',
      sourceTarget: '/tmp/long.ts',
      loading: false,
      payload: { kind: 'code', name: 'long.ts', content: longCode },
    });
    const flatLists = findElements(tree, v => v.type === 'FlatList');
    assert.equal(flatLists.length, 1, 'expected code preview >80 lines to render FlatList');
    assert.equal(
      flatLists[0].props?.getItemLayout,
      undefined,
      'wrapping code FlatList must not define hardcoded getItemLayout',
    );
    h.unmount();
  });
});
