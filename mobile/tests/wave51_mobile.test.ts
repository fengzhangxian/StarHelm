import assert from 'node:assert/strict';
import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import ts from 'typescript';
import {
  UPDATE_HASH_CHUNK_BYTES,
  downloadAndInstallApk,
  type DownloadHandle,
  type UpdaterFileSystemLike,
} from '../src/utils/updater.ts';
import type {
  AutomationRule,
  AutomationRun,
  ConnectionSnapshot,
  MobileSyncSpaceInfo,
  PairedHostRecord,
  UpdateCheckResult,
  UpdateDownloadProgress,
} from '../src/types.ts';

const MOBILE_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');

function readMobileFile(relPath: string): string {
  return fs.readFileSync(path.join(MOBILE_ROOT, relPath), 'utf8');
}

function createDeferred<T>() {
  let resolve!: (v: T | PromiseLike<T>) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

async function flushMicrotasks(rounds = 8): Promise<void> {
  for (let i = 0; i < rounds; i++) {
    await Promise.resolve();
  }
}

interface VNode {
  type: unknown;
  props: Record<string, unknown> | null;
  children: unknown[];
}

function makeFakeReact() {
  const createElement = (
    type: unknown,
    props: Record<string, unknown> | null,
    ...children: unknown[]
  ): VNode => ({
    type,
    props,
    children: children.flat(Infinity),
  });
  const Fragment = Symbol('Fragment');
  return {
    createElement,
    Fragment,
    memo: <T,>(fn: T): T => fn,
  };
}

function findNodes(root: unknown, pred: (n: VNode) => boolean, acc: VNode[] = []): VNode[] {
  if (!root || typeof root !== 'object') return acc;
  if (Array.isArray(root)) {
    for (const item of root) findNodes(item, pred, acc);
    return acc;
  }
  const node = root as VNode;
  if ('type' in node && 'children' in node) {
    if (pred(node)) acc.push(node);
    if (Array.isArray(node.children)) {
      for (const ch of node.children) findNodes(ch, pred, acc);
    }
  }
  return acc;
}

function extractFunctionDeclSource(relPath: string, fnName: string): string {
  const src = readMobileFile(relPath);
  const sf = ts.createSourceFile(relPath, src, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
  let found: string | null = null;
  const visit = (node: ts.Node) => {
    if (found) return;
    if (ts.isFunctionDeclaration(node) && node.name?.text === fnName) {
      found = src.slice(node.getStart(sf), node.getEnd()).replace(/^export\s+/, '');
      return;
    }
    ts.forEachChild(node, visit);
  };
  visit(sf);
  assert.ok(found, `Could not find function "${fnName}" in ${relPath}`);
  return found;
}

function extractMemoInnerFnSource(relPath: string, constName: string): string {
  const src = readMobileFile(relPath);
  const sf = ts.createSourceFile(relPath, src, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
  let found: string | null = null;
  const visit = (node: ts.Node) => {
    if (found) return;
    if (
      ts.isVariableDeclaration(node) &&
      ts.isIdentifier(node.name) &&
      node.name.text === constName &&
      node.initializer &&
      ts.isCallExpression(node.initializer) &&
      node.initializer.arguments.length >= 1
    ) {
      const arg = node.initializer.arguments[0];
      found = src.slice(arg.getStart(sf), arg.getEnd());
      return;
    }
    ts.forEachChild(node, visit);
  };
  visit(sf);
  assert.ok(found, `Could not find React.memo const "${constName}" in ${relPath}`);
  return found;
}

function extractConstFnSource(relPath: string, varName: string): string {
  const src = readMobileFile(relPath);
  const sf = ts.createSourceFile(relPath, src, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
  let found: string | null = null;
  const visit = (node: ts.Node) => {
    if (found) return;
    if (
      ts.isVariableDeclaration(node) &&
      ts.isIdentifier(node.name) &&
      node.name.text === varName &&
      node.initializer
    ) {
      found = src.slice(node.initializer.getStart(sf), node.initializer.getEnd());
      return;
    }
    ts.forEachChild(node, visit);
  };
  visit(sf);
  assert.ok(found, `Could not find const "${varName}" in ${relPath}`);
  return found;
}

function extractUseEffectWithDeps(
  relPath: string,
  predicate: (bodyText: string, depsText: string) => boolean,
): { callbackSrc: string; depsSrc: string } {
  const src = readMobileFile(relPath);
  const sf = ts.createSourceFile(relPath, src, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
  let found: { callbackSrc: string; depsSrc: string } | null = null;
  const visit = (node: ts.Node) => {
    if (found) return;
    if (
      ts.isCallExpression(node) &&
      ts.isIdentifier(node.expression) &&
      node.expression.text === 'useEffect' &&
      node.arguments.length >= 2
    ) {
      const cbText = src.slice(node.arguments[0].getStart(sf), node.arguments[0].getEnd());
      const depsText = src.slice(node.arguments[1].getStart(sf), node.arguments[1].getEnd());
      if (predicate(cbText, depsText)) {
        found = { callbackSrc: cbText, depsSrc: depsText };
        return;
      }
    }
    ts.forEachChild(node, visit);
  };
  visit(sf);
  assert.ok(found, `Could not find matching useEffect in ${relPath}`);
  return found;
}

function compileTsx<T>(code: string, scope: Record<string, unknown>, filename: string): T {
  const transpiled = ts.transpileModule(code, {
    compilerOptions: {
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2022,
      jsx: ts.JsxEmit.React,
    },
  });
  const mod: { exports: { value?: T } } = { exports: {} };
  vm.runInNewContext(
    transpiled.outputText,
    {
      exports: mod.exports,
      module: mod,
      setTimeout,
      clearTimeout,
      Promise,
      Date,
      Math,
      Map,
      Set,
      Array,
      Object,
      Error,
      String,
      Number,
      Boolean,
      ...scope,
    },
    { filename },
  );
  assert.ok(mod.exports.value !== undefined, `Failed to compile ${filename}`);
  return mod.exports.value;
}

function createHooksRuntime() {
  const stateSlots: unknown[] = [];
  const refSlots: Array<{ current: unknown }> = [];
  const effectSlots: Array<{ deps?: unknown[]; cleanup?: (() => void) | void }> = [];
  const stateSettersLog: Array<{ slot: number; value: unknown }> = [];
  let stateIdx = 0;
  let refIdx = 0;
  let effectIdx = 0;
  let pendingEffects: Array<{ idx: number; fn: () => (() => void) | void; deps?: unknown[] }> = [];

  const depsChanged = (prev?: unknown[], next?: unknown[]) => {
    if (!prev || !next || prev.length !== next.length) return true;
    for (let i = 0; i < prev.length; i++) {
      if (!Object.is(prev[i], next[i])) return true;
    }
    return false;
  };

  const hooks = {
    useState: <T,>(init: T | (() => T)): [T, (next: T | ((prev: T) => T)) => void] => {
      const idx = stateIdx++;
      if (!(idx in stateSlots)) {
        stateSlots[idx] = typeof init === 'function' ? (init as () => T)() : init;
      }
      const setter = (next: T | ((prev: T) => T)) => {
        const val = typeof next === 'function' ? (next as (prev: T) => T)(stateSlots[idx] as T) : next;
        stateSlots[idx] = val;
        stateSettersLog.push({ slot: idx, value: val });
      };
      return [stateSlots[idx] as T, setter];
    },
    useRef: <T,>(init: T): { current: T } => {
      const idx = refIdx++;
      if (!refSlots[idx]) refSlots[idx] = { current: init };
      return refSlots[idx] as { current: T };
    },
    useEffect: (fn: () => (() => void) | void, deps?: unknown[]) => {
      const idx = effectIdx++;
      pendingEffects.push({ idx, fn, deps });
    },
    useMemo: <T,>(fn: () => T): T => fn(),
    useCallback: <T,>(fn: T): T => fn,
  };

  const beginRender = () => {
    stateIdx = 0;
    refIdx = 0;
    effectIdx = 0;
    pendingEffects = [];
  };

  const flushEffects = () => {
    const batch = pendingEffects;
    pendingEffects = [];
    for (const eff of batch) {
      const prev = effectSlots[eff.idx];
      if (!prev || depsChanged(prev.deps, eff.deps)) {
        if (typeof prev?.cleanup === 'function') prev.cleanup();
        const cleanup = eff.fn();
        effectSlots[eff.idx] = { deps: eff.deps, cleanup };
      }
    }
  };

  const unmount = () => {
    for (const slot of effectSlots) {
      if (typeof slot?.cleanup === 'function') slot.cleanup();
    }
  };

  return { hooks, stateSlots, refSlots, stateSettersLog, beginRender, flushEffects, unmount };
}

const MOCK_THEME: Record<string, string> = {
  bg: '#000',
  sub: '#111',
  card: '#181818',
  border: '#333',
  text1: '#fff',
  text2: '#ccc',
  text3: '#888',
  accent: '#0af',
  accentFg: '#fff',
  accentSoft: '#024',
  accentBorder: '#08c',
  ok: '#0c6',
  okSoft: '#032',
  err: '#f44',
  errSoft: '#411',
  errBorder: '#822',
  warn: '#fa0',
  warnSoft: '#430',
  warnBorder: '#860',
  codeBlockText: '#eee',
  glassBgStrong: '#222',
};

// ---------------------------------------------------------------------------
// T4-1: updater.ts — normCacheDir, cancelled progress callback & install-phase cancel races
// ---------------------------------------------------------------------------

describe('Wave-51 T4-1: updater.ts normCacheDir & cancel race hardening', () => {
  function makeUpdateInfo(apkSize: number): UpdateCheckResult {
    return {
      currentVersion: '0.1.160',
      currentBuildCode: '1141',
      latestVersion: '0.1.161',
      hasUpdate: true,
      releaseName: 'v0.1.161',
      releaseNotes: 'Wave 51 updater hardening',
      publishedAt: '2026-12-21T00:00:00Z',
      releaseUrl: 'https://github.com/fengzhangxian/StarHelm/releases/tag/v0.1.161',
      assetName: 'StarHelm-v0.1.161-android.apk',
      assetUrl:
        'https://github.com/fengzhangxian/StarHelm/releases/download/v0.1.161/StarHelm-v0.1.161-android.apk',
      assetSize: apkSize,
      checksumUrl:
        'https://github.com/fengzhangxian/StarHelm/releases/download/v0.1.161/checksums.txt',
    };
  }

  function makeApkPayload() {
    const apkBytes = Buffer.alloc(UPDATE_HASH_CHUNK_BYTES + 2048, 0x5a);
    const sha256 = crypto.createHash('sha256').update(apkBytes).digest('hex');
    const checksumsTxt = `${sha256}  StarHelm-v0.1.161-android.apk\n`;
    return { apkBytes, sha256, checksumsTxt };
  }

  it('normalizes cacheDirectory without trailing slash for stale APK cleanup and localUri (and avoids double slash when trailing slash exists)', async () => {
    const { apkBytes, checksumsTxt } = makeApkPayload();
    for (const rawCacheDir of ['file:///data/user/0/dev.starhelm/cache', 'file:///data/user/0/dev.starhelm/cache/']) {
      const readDirs: string[] = [];
      const deletedUris: string[] = [];
      const downloadTargets: string[] = [];
      const contentUriArgs: string[] = [];
      const launched: Array<{ action: string; data: string }> = [];

      const fsMock: UpdaterFileSystemLike = {
        cacheDirectory: rawCacheDir,
        EncodingType: { Base64: 'base64' },
        async readDirectoryAsync(dir) {
          readDirs.push(dir);
          return ['starhelm-update-0.1.159.apk', 'unrelated.txt'];
        },
        async deleteAsync(uri) {
          deletedUris.push(uri);
        },
        createDownloadResumable(_uri, fileUri, _opts, cb) {
          downloadTargets.push(fileUri);
          return {
            async downloadAsync() {
              cb?.({ totalBytesWritten: apkBytes.byteLength, totalBytesExpectedToWrite: apkBytes.byteLength });
              return { uri: fileUri, status: 200 };
            },
            async cancelAsync() {},
          };
        },
        async getInfoAsync() {
          return { exists: true, size: apkBytes.byteLength };
        },
        async readAsStringAsync(_uri, opts) {
          const pos = opts?.position ?? 0;
          const len = opts?.length ?? apkBytes.byteLength;
          return apkBytes.subarray(pos, pos + len).toString('base64');
        },
        async getContentUriAsync(uri) {
          contentUriArgs.push(uri);
          return `content://provider/${path.basename(uri)}`;
        },
      };

      const fetchFn: typeof fetch = async () => new Response(checksumsTxt, { status: 200 });
      await downloadAndInstallApk(
        makeUpdateInfo(apkBytes.byteLength),
        () => {},
        undefined,
        {
          platformOS: 'android',
          fileSystem: fsMock,
          fetchFn,
          minApkBytes: 1024,
          intentLauncher: {
            async startActivityAsync(action, params) {
              launched.push({ action, data: String(params.data || '') });
            },
          },
        },
      );

      const expectedPrefix = 'file:///data/user/0/dev.starhelm/cache/';
      assert.deepEqual(readDirs, [expectedPrefix]);
      assert.deepEqual(deletedUris, [`${expectedPrefix}starhelm-update-0.1.159.apk`]);
      assert.deepEqual(downloadTargets, [`${expectedPrefix}starhelm-update-0.1.161.apk`]);
      assert.deepEqual(contentUriArgs, [`${expectedPrefix}starhelm-update-0.1.161.apk`]);
      assert.equal(launched.length, 1);
    }
  });

  it('drops trailing createDownloadResumable progress callbacks after cancel() is invoked', async () => {
    const { apkBytes, checksumsTxt } = makeApkPayload();
    const downloadDeferred = createDeferred<{ uri: string; status: number } | undefined>();
    const cbRegistered = createDeferred<void>();
    const handleDelivered = createDeferred<void>();
    let capturedProgressCb:
      | ((ev: { totalBytesWritten: number; totalBytesExpectedToWrite: number }) => void)
      | undefined;
    let handle: DownloadHandle | undefined;
    const progressEvents: UpdateDownloadProgress[] = [];

    const fsMock: UpdaterFileSystemLike = {
      cacheDirectory: 'file:///cache',
      EncodingType: { Base64: 'base64' },
      async readDirectoryAsync() {
        return [];
      },
      async deleteAsync() {},
      createDownloadResumable(_uri, _fileUri, _opts, cb) {
        capturedProgressCb = cb;
        cbRegistered.resolve();
        return {
          downloadAsync: () => downloadDeferred.promise,
          async cancelAsync() {},
        };
      },
      async getInfoAsync() {
        return { exists: true, size: apkBytes.byteLength };
      },
      async readAsStringAsync() {
        return '';
      },
      async getContentUriAsync(uri) {
        return uri;
      },
    };

    const runPromise = downloadAndInstallApk(
      makeUpdateInfo(apkBytes.byteLength),
      p => progressEvents.push(p),
      h => {
        handle = h;
        handleDelivered.resolve();
      },
      {
        platformOS: 'android',
        fileSystem: fsMock,
        fetchFn: async () => new Response(checksumsTxt, { status: 200 }),
        minApkBytes: 1024,
      },
    );

    await Promise.all([cbRegistered.promise, handleDelivered.promise]);
    assert.ok(capturedProgressCb, 'download progress callback must be registered');
    assert.ok(handle, 'DownloadHandle must be delivered');

    capturedProgressCb({ totalBytesWritten: 1000, totalBytesExpectedToWrite: apkBytes.byteLength });
    const countBeforeCancel = progressEvents.length;
    assert.ok(countBeforeCancel >= 1);

    await (handle.cancelAsync ? handle.cancelAsync() : handle.cancel());

    // Simulate trailing native progress ticks firing after user cancelled
    capturedProgressCb({ totalBytesWritten: 2000, totalBytesExpectedToWrite: apkBytes.byteLength });
    capturedProgressCb({ totalBytesWritten: apkBytes.byteLength, totalBytesExpectedToWrite: apkBytes.byteLength });

    assert.equal(
      progressEvents.length,
      countBeforeCancel,
      'trailing progress callbacks after cancel must not invoke onProgress',
    );

    downloadDeferred.resolve(undefined);
    await assert.rejects(runPromise, /取消/);
  });

  it('aborts and cleans up APK when cancelled right before getContentUriAsync', async () => {
    const { apkBytes, checksumsTxt } = makeApkPayload();
    const deletedUris: string[] = [];
    let getContentUriCalls = 0;
    let startActivityCalls = 0;
    let handle: DownloadHandle | undefined;

    const fsMock: UpdaterFileSystemLike = {
      cacheDirectory: 'file:///cache',
      EncodingType: { Base64: 'base64' },
      async readDirectoryAsync() {
        return [];
      },
      async deleteAsync(uri) {
        deletedUris.push(uri);
      },
      createDownloadResumable(_uri, fileUri) {
        return {
          async downloadAsync() {
            return { uri: fileUri, status: 200 };
          },
          async cancelAsync() {},
        };
      },
      async getInfoAsync() {
        return { exists: true, size: apkBytes.byteLength };
      },
      async readAsStringAsync(_uri, opts) {
        const pos = opts?.position ?? 0;
        const len = opts?.length ?? apkBytes.byteLength;
        return apkBytes.subarray(pos, pos + len).toString('base64');
      },
      async getContentUriAsync(uri) {
        getContentUriCalls++;
        return `content://provider/${path.basename(uri)}`;
      },
    };

    await assert.rejects(
      downloadAndInstallApk(
        makeUpdateInfo(apkBytes.byteLength),
        p => {
          if (p.stage === 'installing') {
            // Cancel synchronously when entering installing stage, right before getContentUriAsync
            void handle?.cancel();
          }
        },
        h => {
          handle = h;
        },
        {
          platformOS: 'android',
          fileSystem: fsMock,
          fetchFn: async () => new Response(checksumsTxt, { status: 200 }),
          minApkBytes: 1024,
          intentLauncher: {
            async startActivityAsync() {
              startActivityCalls++;
            },
          },
        },
      ),
      /安装包下载已取消/,
    );

    assert.equal(getContentUriCalls, 0, 'getContentUriAsync must not be called if cancelled beforehand');
    assert.equal(startActivityCalls, 0, 'IntentLauncher.startActivityAsync must not be called');
    assert.ok(
      deletedUris.includes('file:///cache/starhelm-update-0.1.161.apk'),
      'local APK must be cleaned up on pre-getContentUriAsync cancel',
    );
  });

  it('aborts and cleans up APK when cancelled while awaiting getContentUriAsync (before IntentLauncher.startActivityAsync)', async () => {
    const { apkBytes, checksumsTxt } = makeApkPayload();
    const deletedUris: string[] = [];
    const contentUriDeferred = createDeferred<string>();
    const contentUriEntered = createDeferred<void>();
    let startActivityCalls = 0;
    let handle: DownloadHandle | undefined;
    const stages: string[] = [];

    const fsMock: UpdaterFileSystemLike = {
      cacheDirectory: 'file:///cache/',
      EncodingType: { Base64: 'base64' },
      async readDirectoryAsync() {
        return [];
      },
      async deleteAsync(uri) {
        deletedUris.push(uri);
      },
      createDownloadResumable(_uri, fileUri) {
        return {
          async downloadAsync() {
            return { uri: fileUri, status: 200 };
          },
          async cancelAsync() {},
        };
      },
      async getInfoAsync() {
        return { exists: true, size: apkBytes.byteLength };
      },
      async readAsStringAsync(_uri, opts) {
        const pos = opts?.position ?? 0;
        const len = opts?.length ?? apkBytes.byteLength;
        return apkBytes.subarray(pos, pos + len).toString('base64');
      },
      getContentUriAsync() {
        contentUriEntered.resolve();
        return contentUriDeferred.promise;
      },
    };

    const runPromise = downloadAndInstallApk(
      makeUpdateInfo(apkBytes.byteLength),
      p => stages.push(p.stage),
      h => {
        handle = h;
      },
      {
        platformOS: 'android',
        fileSystem: fsMock,
        fetchFn: async () => new Response(checksumsTxt, { status: 200 }),
        minApkBytes: 1024,
        intentLauncher: {
          async startActivityAsync() {
            startActivityCalls++;
          },
        },
      },
    );

    await contentUriEntered.promise;
    assert.ok(stages.includes('installing'));
    assert.ok(handle);

    // User cancels while getContentUriAsync is still pending
    await (handle.cancelAsync ? handle.cancelAsync() : handle.cancel());
    contentUriDeferred.resolve('content://provider/starhelm-update-0.1.161.apk');

    await assert.rejects(runPromise, /安装包下载已取消/);
    assert.equal(startActivityCalls, 0, 'IntentLauncher.startActivityAsync must never launch after cancel');
    assert.equal(stages.includes('done'), false, 'done stage must not be emitted after cancel');
    assert.ok(deletedUris.includes('file:///cache/starhelm-update-0.1.161.apk'));
  });
});

// ---------------------------------------------------------------------------
// T4-2: FilePreviewModal — token-scoped exportSeqRef & activeExportIdRef
// ---------------------------------------------------------------------------

describe('Wave-51 T4-2: FilePreviewModal token-scoped export lock (exportSeqRef & activeExportIdRef)', () => {
  function createFilePreviewHarness() {
    const React = makeFakeReact();
    const rt = createHooksRuntime();
    const fnSrc = extractFunctionDeclSource('src/components/FilePreviewModal.tsx', 'FilePreviewModal');

    let activePreview: Record<string, unknown> | null = null;
    let saveImpl: (payload: unknown, title: string) => Promise<string> = async () => '已保存';
    let shareImpl: (payload: unknown, title: string) => Promise<void> = async () => {};
    const saveCalls: Array<{ payload: unknown; title: string }> = [];
    const shareCalls: Array<{ payload: unknown; title: string }> = [];
    const alerts: Array<[string, string]> = [];

    const FilePreviewModal = compileTsx<(props: { theme: Record<string, string> }) => VNode | null>(
      `${fnSrc}\nexports.value = FilePreviewModal;`,
      {
        React,
        ...rt.hooks,
        View: 'View',
        Text: 'Text',
        Pressable: 'Pressable',
        ScrollView: 'ScrollView',
        FlatList: 'FlatList',
        Image: 'Image',
        ActivityIndicator: 'ActivityIndicator',
        Dimensions: { get: () => ({ width: 390, height: 844 }) },
        Platform: { OS: 'android' },
        Alert: { alert: (t: string, m: string) => alerts.push([t, m]) },
        SafeAreaView: 'SafeAreaView',
        useSafeAreaInsets: () => ({ top: 0, bottom: 0, left: 0, right: 0 }),
        Ionicons: 'Ionicons',
        Haptics: {
          impactAsync: async () => {},
          notificationAsync: async () => {},
          ImpactFeedbackStyle: { Light: 'light' },
          NotificationFeedbackType: { Success: 'success' },
        },
        OverlayPortal: 'OverlayPortal',
        GlassSpinner: 'GlassSpinner',
        GlassSurface: 'GlassSurface',
        GlassButton: 'GlassButton',
        MarkdownView: 'MarkdownView',
        InteractiveImageCanvas: 'InteractiveImageCanvas',
        ZoomableImageCanvas: 'ZoomableImageCanvas',
        RADIUS: { sm: 8, md: 12, lg: 16, pill: 999 },
        NativeWebView: null,
        buildHtmlWebViewSource: () => ({ html: '' }),
        buildSvgWebViewHtml: () => '',
        formatFileSize: (n: number) => `${n}B`,
        savePreviewPayloadLocally: (payload: unknown, title: string) => {
          saveCalls.push({ payload, title });
          return saveImpl(payload, title);
        },
        sharePreviewPayload: (payload: unknown, title: string) => {
          shareCalls.push({ payload, title });
          return shareImpl(payload, title);
        },
        usePreview: () => ({
          activePreview,
          closePreview: () => {},
          retryActivePreview: () => {},
          retryActiveImageWithProxy: () => {},
        }),
        styles: new Proxy({}, { get: () => ({}) }),
      },
      'FilePreviewModal.wave51.tsx',
    );

    const render = (nextPreview: Record<string, unknown> | null) => {
      activePreview = nextPreview;
      rt.beginRender();
      const tree = FilePreviewModal({ theme: MOCK_THEME });
      rt.flushEffects();
      return tree;
    };

    const getExportButtons = (tree: VNode | null) => {
      const pressables = findNodes(tree, n => n.type === 'Pressable');
      const hasText = (p: VNode, kw: string) =>
        findNodes(p, t => t.type === 'Text' && t.children.some(c => String(c).includes(kw))).length > 0;
      const saveBtn = pressables.find(p => hasText(p, '保存'));
      const shareBtn = pressables.find(p => hasText(p, '分享'));
      return { saveBtn, shareBtn };
    };

    return {
      render,
      unmount: rt.unmount,
      getExportButtons,
      getExportBusy: () => Boolean(rt.stateSlots[6]),
      getToastMsg: () => String(rt.stateSlots[7] || ''),
      setSaveImpl: (fn: typeof saveImpl) => {
        saveImpl = fn;
      },
      setShareImpl: (fn: typeof shareImpl) => {
        shareImpl = fn;
      },
      saveCalls,
      shareCalls,
      alerts,
    };
  }

  it('replaces boolean exportBusyRef with exportSeqRef & activeExportIdRef so switching preview unlocks immediately and stale finally cannot clear the new export lock', async () => {
    const src = readMobileFile('src/components/FilePreviewModal.tsx');
    assert.doesNotMatch(src, /\bexportBusyRef\b/);
    assert.match(src, /\bexportSeqRef\b/);
    assert.match(src, /\bactiveExportIdRef\b/);

    const h = createFilePreviewHarness();
    const saveADef = createDeferred<string>();
    const shareBDef = createDeferred<void>();

    const previewA = {
      title: 'A.txt',
      subtitle: 'src/A.txt',
      sourceTarget: 'src/A.txt',
      loading: false,
      payload: { kind: 'text', name: 'A.txt', content: 'hello A' },
    };
    const previewB = {
      title: 'B.txt',
      subtitle: 'src/B.txt',
      sourceTarget: 'src/B.txt',
      loading: false,
      payload: { kind: 'text', name: 'B.txt', content: 'hello B' },
    };

    // 1. Start slow Save on Preview A (opId = 1)
    h.setSaveImpl(() => saveADef.promise);
    const treeA = h.render(previewA);
    const { saveBtn: saveBtnA } = h.getExportButtons(treeA);
    assert.ok(saveBtnA);
    void (saveBtnA.props!.onPress as () => Promise<void>)();
    assert.equal(h.saveCalls.length, 1);
    assert.equal(h.getExportBusy(), true);

    // 2. Switch to Preview B BEFORE Save A settles — activeExportIdRef resets to 0 immediately!
    const treeB = h.render(previewB);
    assert.equal(h.getExportBusy(), false);

    // 3. Immediately start Share on Preview B (opId = 2) while Save A is STILL pending!
    h.setShareImpl(() => shareBDef.promise);
    const { shareBtn: shareBtnB, saveBtn: saveBtnB } = h.getExportButtons(treeB);
    assert.ok(shareBtnB && saveBtnB);
    void (shareBtnB.props!.onPress as () => Promise<void>)();
    assert.equal(h.shareCalls.length, 1, 'Preview B must NOT be blocked by stale Preview A export');
    assert.equal(h.getExportBusy(), true);

    // 4. Stale Save A now resolves (opId = 1 !== activeExportIdRef = 2)
    saveADef.resolve('已保存 A');
    await flushMicrotasks();

    // Save A must NOT toast, must NOT clear exportBusy, and must NOT clear activeExportIdRef!
    assert.equal(h.getToastMsg(), '');
    assert.equal(h.getExportBusy(), true, 'stale Save A finally must not reset Preview B exportBusy');

    // Double-tap Save/Share on Preview B MUST STILL BE BLOCKED because opId 2 still owns activeExportIdRef!
    void (saveBtnB.props!.onPress as () => Promise<void>)();
    void (shareBtnB.props!.onPress as () => Promise<void>)();
    assert.equal(h.saveCalls.length, 1, 'Preview B must remain locked after stale Save A finished');
    assert.equal(h.shareCalls.length, 1, 'Preview B share double-tap must remain locked');

    // 5. Now Preview B's own Share settles -> releases opId 2 cleanly
    shareBDef.resolve();
    await flushMicrotasks();
    assert.equal(h.getExportBusy(), false);

    // Next export on Preview B now succeeds
    h.setSaveImpl(async () => '已保存 B');
    (saveBtnB.props!.onPress as () => void)();
    await flushMicrotasks();
    assert.equal(h.saveCalls.length, 2);
    assert.equal(h.getToastMsg(), '已保存 B');
    assert.equal(h.alerts.length, 0);

    h.unmount();
  });

  it('stale Save A rejection also preserves active Preview B lock and suppresses stale Alert', async () => {
    const h = createFilePreviewHarness();
    const saveADef = createDeferred<string>();
    const saveBDef = createDeferred<string>();

    const treeA = h.render({
      title: 'A.png',
      sourceTarget: 'A.png',
      loading: false,
      payload: { kind: 'image', name: 'A.png', dataUrl: 'data:image/png;base64,AA==' },
    });
    h.setSaveImpl(() => saveADef.promise);
    void (h.getExportButtons(treeA).saveBtn!.props!.onPress as () => Promise<void>)();

    const treeB = h.render({
      title: 'B.png',
      sourceTarget: 'B.png',
      loading: false,
      payload: { kind: 'image', name: 'B.png', dataUrl: 'data:image/png;base64,BB==' },
    });
    h.setSaveImpl(() => saveBDef.promise);
    const { saveBtn: saveBtnB } = h.getExportButtons(treeB);
    void (saveBtnB!.props!.onPress as () => Promise<void>)();
    assert.equal(h.saveCalls.length, 2);

    // Reject stale A
    saveADef.reject(new Error('磁盘已满'));
    await flushMicrotasks();
    assert.equal(h.alerts.length, 0, 'stale rejection must not alert');
    assert.equal(h.getExportBusy(), true);

    // B still locked
    void (saveBtnB!.props!.onPress as () => Promise<void>)();
    assert.equal(h.saveCalls.length, 2);

    // Resolve B
    saveBDef.resolve('已保存 B');
    await flushMicrotasks();
    assert.equal(h.getExportBusy(), false);
    assert.equal(h.getToastMsg(), '已保存 B');
    h.unmount();
  });
});

// ---------------------------------------------------------------------------
// T4-3: HostSwitcherSheet — mountedRef, renameSavingRef & renameGenRef guard
// ---------------------------------------------------------------------------

describe('Wave-51 T4-3: HostSwitcherSheet sync rename lock & stale close/unmount guards', () => {
  function createHostSwitcherHarness() {
    const React = makeFakeReact();
    const rt = createHooksRuntime();
    const fnSrc = extractFunctionDeclSource('src/components/HostSwitcherSheet.tsx', 'HostSwitcherSheet');

    const alerts: Array<[string, string]> = [];
    const renameCalls: Array<{ hostId: string; customName: string }> = [];
    let renameImpl: (hostId: string, customName: string) => Promise<void> = async () => {};

    const HostSwitcherSheet = compileTsx<
      (props: {
        visible: boolean;
        theme: Record<string, string>;
        hosts: PairedHostRecord[];
        activeHostId: string;
        syncSpace?: MobileSyncSpaceInfo | null;
        conn: ConnectionSnapshot;
        onClose: () => void;
        onSelectHost: (hostId: string) => void;
        onAddHost: () => void;
        onReconnect: () => void;
        onRenameMember?: (hostId: string, customName: string) => Promise<void>;
      }) => VNode
    >(
      `const ROUTE_LABEL = { lan: '局域网直连', tailscale: 'Tailscale 直连', relay: '托管中继' };\n${fnSrc}\nexports.value = HostSwitcherSheet;`,
      {
        React,
        ...rt.hooks,
        View: 'View',
        Text: 'Text',
        TextInput: 'TextInput',
        Pressable: 'Pressable',
        ScrollView: 'ScrollView',
        StyleSheet: { hairlineWidth: 0.5 },
        Alert: { alert: (t: string, m: string) => alerts.push([t, m]) },
        Ionicons: 'Ionicons',
        BottomSheet: 'BottomSheet',
        GlassButton: 'GlassButton',
        Haptics: {
          selectionAsync: async () => {},
          notificationAsync: async () => {},
          NotificationFeedbackType: { Warning: 'warning' },
        },
        resolvePeerHostName: (_id: string, _peers: unknown, fallback: string) => fallback,
        resolveHostConnectStatus: () => ({
          connectReachable: true,
          syncOnline: true,
          syncOnlyOnline: false,
          shouldBlockSwitch: false,
          mobileConnectEnabled: true,
        }),
        styles: new Proxy({}, { get: () => ({}) }),
      },
      'HostSwitcherSheet.wave51.tsx',
    );

    const hosts: PairedHostRecord[] = [
      {
        hostId: 'host-a',
        hostName: 'Work-PC',
        hostPubKey: 'pk-a',
        deviceId: 'dev-1',
        relayUrl: 'https://relay.test',
        spaceId: 'space-1',
        lastRoutes: [],
      },
    ];
    const conn: ConnectionSnapshot = { state: 'connected', routeKind: 'lan', latencyMs: 12 };

    const render = (visible = true) => {
      rt.beginRender();
      const tree = HostSwitcherSheet({
        visible,
        theme: MOCK_THEME,
        hosts,
        activeHostId: 'host-a',
        syncSpace: {
          spaceId: 'space-1',
          groupEpoch: 1,
          mailboxKind: 'relay',
          peers: [],
          members: [{ hostId: 'host-a', hostName: 'Work-PC', customName: 'OldName', online: true }],
        },
        conn,
        onClose: () => {},
        onSelectHost: () => {},
        onAddHost: () => {},
        onReconnect: () => {},
        onRenameMember: (hostId, customName) => {
          renameCalls.push({ hostId, customName });
          return renameImpl(hostId, customName);
        },
      });
      rt.flushEffects();
      return tree;
    };

    const openRenameEditor = () => {
      const tree = render(true);
      const trigger = findNodes(
        tree,
        n => n.type === 'Pressable' && n.props?.accessibilityLabel === '改名',
      )[0];
      assert.ok(trigger, 'expected rename trigger button');
      (trigger.props!.onPress as (e: { stopPropagation?: () => void }) => void)({});
      return render(true);
    };

    const getRenameControls = (tree: VNode) => {
      const input = findNodes(tree, n => n.type === 'TextInput')[0];
      const pressables = findNodes(tree, n => n.type === 'Pressable');
      const saveBtn = pressables.find(p =>
        findNodes(p, t => t.type === 'Text' && t.children.some(c => String(c).includes('保存'))).length > 0,
      );
      return { input, saveBtn };
    };

    return {
      render,
      unmount: rt.unmount,
      openRenameEditor,
      getRenameControls,
      setRenameImpl: (fn: typeof renameImpl) => {
        renameImpl = fn;
      },
      getRenamingHostId: () => String(rt.stateSlots[0] || ''),
      getRenameDraft: () => String(rt.stateSlots[1] || ''),
      getRenameSaving: () => Boolean(rt.stateSlots[2]),
      stateSettersLog: rt.stateSettersLog,
      renameCalls,
      alerts,
    };
  }

  it('synchronously suppresses double-tap / onSubmitEditing + Save race before React re-renders', async () => {
    const h = createHostSwitcherHarness();
    const def = createDeferred<void>();
    h.setRenameImpl(() => def.promise);

    const editTree = h.openRenameEditor();
    const { input, saveBtn } = h.getRenameControls(editTree);
    assert.ok(input && saveBtn);
    (input.props!.onChangeText as (v: string) => void)('  NewName  ');
    const updatedTree = h.render(true);
    const { input: input2, saveBtn: saveBtn2 } = h.getRenameControls(updatedTree);

    // Fire both onSubmitEditing and Save button onPress in the same tick before re-render
    (input2!.props!.onSubmitEditing as () => void)();
    (saveBtn2!.props!.onPress as () => void)();

    assert.equal(h.renameCalls.length, 1, 'onRenameMember must be called strictly once on synchronous double submit');
    assert.deepEqual(h.renameCalls[0], { hostId: 'host-a', customName: 'NewName' });
    assert.equal(h.getRenameSaving(), true);

    def.resolve();
    await flushMicrotasks();
    assert.equal(h.getRenameSaving(), false);
    assert.equal(h.getRenamingHostId(), '');
    assert.equal(h.getRenameDraft(), '');
    h.unmount();
  });

  it('suppresses stale Alert/state mutations after sheet closes and does not clobber a new rename started on reopen', async () => {
    const h = createHostSwitcherHarness();
    const firstDef = createDeferred<void>();
    const secondDef = createDeferred<void>();

    // Start rename #1
    h.setRenameImpl(() => firstDef.promise);
    let tree = h.openRenameEditor();
    (h.getRenameControls(tree).input!.props!.onChangeText as (v: string) => void)('First');
    tree = h.render(true);
    (h.getRenameControls(tree).saveBtn!.props!.onPress as () => void)();
    assert.equal(h.renameCalls.length, 1);

    // Close sheet while rename #1 is still in flight
    h.render(false);
    assert.equal(h.getRenamingHostId(), '');
    assert.equal(h.getRenameSaving(), false);

    // Reopen sheet and start rename #2
    h.setRenameImpl(() => secondDef.promise);
    tree = h.openRenameEditor();
    (h.getRenameControls(tree).input!.props!.onChangeText as (v: string) => void)('Second');
    tree = h.render(true);
    const { saveBtn: saveBtn2 } = h.getRenameControls(tree);
    (saveBtn2!.props!.onPress as () => void)();
    assert.equal(h.renameCalls.length, 2);
    assert.equal(h.getRenameSaving(), true);

    // Stale rename #1 rejects -> must NOT alert, must NOT clear rename #2's saving lock or draft
    firstDef.reject(new Error('旧请求超时'));
    await flushMicrotasks();
    assert.equal(h.alerts.length, 0, 'stale rejection after sheet close must not invoke Alert.alert');
    assert.equal(h.getRenameSaving(), true, 'stale finally must not clear active rename #2 saving state');
    assert.equal(h.getRenamingHostId(), 'host-a');

    // Double-tap while rename #2 is still running must STILL be blocked
    (saveBtn2!.props!.onPress as () => void)();
    assert.equal(h.renameCalls.length, 2, 'renameSavingRef must remain locked for rename #2');

    // Resolve rename #2 cleanly
    secondDef.resolve();
    await flushMicrotasks();
    assert.equal(h.getRenameSaving(), false);
    assert.equal(h.getRenamingHostId(), '');
    h.unmount();
  });

  it('suppresses all state mutations and Alert.alert if unmounted while rename is pending', async () => {
    const h = createHostSwitcherHarness();
    const def = createDeferred<void>();
    h.setRenameImpl(() => def.promise);

    const tree = h.openRenameEditor();
    (h.getRenameControls(tree).saveBtn!.props!.onPress as () => void)();
    assert.equal(h.renameCalls.length, 1);

    h.unmount();
    const logLenAfterUnmount = h.stateSettersLog.length;

    def.reject(new Error('网络断开'));
    await flushMicrotasks();

    assert.equal(h.alerts.length, 0, 'unmounted sheet must not call Alert.alert');
    assert.equal(
      h.stateSettersLog.length,
      logLenAfterUnmount,
      'unmounted sheet must not call any state setters',
    );
  });
});

// ---------------------------------------------------------------------------
// T4-4a: LunarDatePicker — enableRange=false target forcing, activeYmd-only month sync, a11y
// ---------------------------------------------------------------------------

describe('Wave-51 T4-4a: LunarDatePicker range target forcing, activeYmd month sync & accessibility', () => {
  function createLunarPickerHarness() {
    const React = makeFakeReact();
    const rt = createHooksRuntime();
    const innerSrc = extractMemoInnerFnSource('src/components/LunarDatePicker.tsx', 'LunarDatePicker');
    const fullSrc = readMobileFile('src/components/LunarDatePicker.tsx');

    // Also include extractYmd / parseYmdDate / WEEKDAYS helpers from the file
    const extractYmdSrc = extractFunctionDeclSource('src/components/LunarDatePicker.tsx', 'extractYmd');
    const parseYmdDateSrc = extractFunctionDeclSource('src/components/LunarDatePicker.tsx', 'parseYmdDate');

    const LunarDatePicker = compileTsx<
      (props: {
        theme: Record<string, string>;
        startYmd: string;
        dueYmd: string;
        enableRange?: boolean;
        initialTarget?: 'start' | 'due';
        onChangeStartYmd?: (ymd: string) => void;
        onChangeDueYmd: (ymd: string) => void;
        onSelectComplete?: (target: 'start' | 'due', ymd: string) => void;
      }) => VNode
    >(
      `const WEEKDAYS = ['一', '二', '三', '四', '五', '六', '日'];
${extractYmdSrc}
${parseYmdDateSrc}
const LunarDatePicker = ${innerSrc};
exports.value = LunarDatePicker;`,
      {
        React,
        ...rt.hooks,
        View: 'View',
        Text: 'Text',
        Pressable: 'Pressable',
        StyleSheet: { hairlineWidth: 0.5 },
        Ionicons: 'Ionicons',
        Haptics: { selectionAsync: async () => {} },
        getCalendarDayMeta: () => ({ kind: 'normal', label: '初一', lunarFull: '初一' }),
        addDaysLocalDate: (d: Date, days: number) =>
          new Date(d.getFullYear(), d.getMonth(), d.getDate() + days, 12, 0, 0, 0),
        formatYmdLocal: (d: Date) =>
          `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`,
        styles: new Proxy({}, { get: () => ({}) }),
      },
      'LunarDatePicker.wave51.tsx',
    );

    const render = (props: Parameters<typeof LunarDatePicker>[0]) => {
      rt.beginRender();
      const tree = LunarDatePicker(props);
      rt.flushEffects();
      return tree;
    };

    return {
      render,
      unmount: rt.unmount,
      // State slots: 0: rawActiveTarget, 1: dpYmMode, 2: dpYear, 3: dpMonth
      getDpYear: () => Number(rt.stateSlots[2]),
      getDpMonth: () => Number(rt.stateSlots[3]),
      src: fullSrc,
    };
  }

  it('depends month-sync useEffect strictly on [activeYmd] so clearing/changing inactive date never yanks browsed month', () => {
    const eff = extractUseEffectWithDeps(
      'src/components/LunarDatePicker.tsx',
      cb => cb.includes('setDpYear') && cb.includes('setDpMonth'),
    );
    assert.equal(eff.depsSrc.replace(/\s+/g, ''), '[activeYmd]');

    const h = createLunarPickerHarness();
    const startChanges: string[] = [];
    const dueChanges: string[] = [];

    // Initial render: activeTarget='due', start='2026-03-10', due='2026-03-20' -> browsing March 2026
    let tree = h.render({
      theme: MOCK_THEME,
      startYmd: '2026-03-10',
      dueYmd: '2026-03-20',
      enableRange: true,
      initialTarget: 'due',
      onChangeStartYmd: v => startChanges.push(v),
      onChangeDueYmd: v => dueChanges.push(v),
    });
    assert.equal(h.getDpYear(), 2026);
    assert.equal(h.getDpMonth(), 2); // March (0-indexed)

    // User clicks "下个月" twice to browse May 2026
    const nextBtn = findNodes(
      tree,
      n => n.type === 'Pressable' && n.props?.accessibilityLabel === '下个月',
    )[0];
    assert.ok(nextBtn, 'next month button must exist with accessibilityLabel="下个月"');
    (nextBtn.props!.onPress as () => void)();
    tree = h.render({
      theme: MOCK_THEME,
      startYmd: '2026-03-10',
      dueYmd: '2026-03-20',
      enableRange: true,
      initialTarget: 'due',
      onChangeStartYmd: v => startChanges.push(v),
      onChangeDueYmd: v => dueChanges.push(v),
    });
    const nextBtn2 = findNodes(
      tree,
      n => n.type === 'Pressable' && n.props?.accessibilityLabel === '下个月',
    )[0];
    (nextBtn2.props!.onPress as () => void)();
    h.render({
      theme: MOCK_THEME,
      startYmd: '2026-03-10',
      dueYmd: '2026-03-20',
      enableRange: true,
      initialTarget: 'due',
      onChangeStartYmd: v => startChanges.push(v),
      onChangeDueYmd: v => dueChanges.push(v),
    });
    assert.equal(h.getDpMonth(), 4, 'user browsed to May (month index 4)');

    // Now clear the INACTIVE startYmd (startYmd -> '') while activeTarget is 'due'
    h.render({
      theme: MOCK_THEME,
      startYmd: '',
      dueYmd: '2026-03-20',
      enableRange: true,
      initialTarget: 'due',
      onChangeStartYmd: v => startChanges.push(v),
      onChangeDueYmd: v => dueChanges.push(v),
    });
    assert.equal(
      h.getDpMonth(),
      4,
      'clearing inactive startYmd must NOT yank the browsed month back to March',
    );

    // Changing inactive startYmd to another month also must NOT yank browsed month
    h.render({
      theme: MOCK_THEME,
      startYmd: '2026-01-05',
      dueYmd: '2026-03-20',
      enableRange: true,
      initialTarget: 'due',
      onChangeStartYmd: v => startChanges.push(v),
      onChangeDueYmd: v => dueChanges.push(v),
    });
    assert.equal(h.getDpMonth(), 4);

    // Changing the ACTIVE dueYmd externally DOES sync displayed month
    h.render({
      theme: MOCK_THEME,
      startYmd: '2026-01-05',
      dueYmd: '2026-09-15',
      enableRange: true,
      initialTarget: 'due',
      onChangeStartYmd: v => startChanges.push(v),
      onChangeDueYmd: v => dueChanges.push(v),
    });
    assert.equal(h.getDpYear(), 2026);
    assert.equal(h.getDpMonth(), 8, 'changing active dueYmd should sync month to September');
    h.unmount();
  });

  it('forces activeTarget to "due" whenever enableRange flips to false and adds accessibilityRole/Label on nav/clear/header buttons', () => {
    const h = createLunarPickerHarness();
    const startChanges: string[] = [];
    const dueChanges: string[] = [];

    // Start with enableRange=true and initialTarget='start'
    const treeRange = h.render({
      theme: MOCK_THEME,
      startYmd: '2026-04-02',
      dueYmd: '2026-04-20',
      enableRange: true,
      initialTarget: 'start',
      onChangeStartYmd: v => startChanges.push(v),
      onChangeDueYmd: v => dueChanges.push(v),
    });

    // Check accessibilityRole="button" & accessibilityLabel on clear, month-header, prev, next buttons
    const buttons = findNodes(treeRange, n => n.type === 'Pressable' && n.props?.accessibilityRole === 'button');
    const labels = new Set(buttons.map(b => String(b.props?.accessibilityLabel || '')));
    assert.ok(labels.has('清除开始日期'), 'missing clear start date a11y button');
    assert.ok(labels.has('清除截止日期'), 'missing clear due date a11y button');
    assert.ok(labels.has('切换年月选择'), 'missing month header a11y button');
    assert.ok(labels.has('上个月'), 'missing prev month a11y button');
    assert.ok(labels.has('下个月'), 'missing next month a11y button');

    // Now flip enableRange to false while startYmd & dueYmd differ
    const treeSingle = h.render({
      theme: MOCK_THEME,
      startYmd: '2026-04-02',
      dueYmd: '2026-07-10',
      enableRange: false,
      initialTarget: 'start',
      onChangeStartYmd: v => startChanges.push(v),
      onChangeDueYmd: v => dueChanges.push(v),
    });

    // Month must sync to dueYmd (July = 6), NOT startYmd (April = 3)
    assert.equal(h.getDpMonth(), 6, 'when !enableRange, activeTarget must be forced to "due"');

    // Tapping "今天" must call onChangeDueYmd, never onChangeStartYmd
    const todayBtn = findNodes(
      treeSingle,
      n => n.type === 'Pressable' && n.props?.accessibilityLabel === '回到今天',
    )[0];
    assert.ok(todayBtn);
    (todayBtn.props!.onPress as () => void)();
    assert.equal(dueChanges.length, 1);
    assert.equal(startChanges.length, 0);
    h.unmount();
  });
});

// ---------------------------------------------------------------------------
// T4-4b: AutomationsScreen — runsRuleFilter auto-reset & per-run deletingRunIdsRef + mountedRef
// ---------------------------------------------------------------------------

describe('Wave-51 T4-4b: AutomationsScreen runsRuleFilter reset & per-run deletion guard', () => {
  it('resets runsRuleFilter to "all" only when the filtered rule is present in neither rules nor runs', () => {
    const eff = extractUseEffectWithDeps(
      'src/screens/AutomationsScreen.tsx',
      cb => cb.includes('setRunsRuleFilter') && cb.includes('existsInRules'),
    );

    const runFilterEffect = (
      runsRuleFilter: string,
      rules: Array<Pick<AutomationRule, 'id'>>,
      runs: Array<Pick<AutomationRun, 'automationId'>>,
    ) => {
      const updates: string[] = [];
      const fn = compileTsx<() => void>(
        `exports.value = (${eff.callbackSrc});`,
        {
          runsRuleFilter,
          rules,
          runs,
          setRunsRuleFilter: (v: string) => updates.push(v),
        },
        'AutomationsScreen.runsRuleFilter.test.cjs',
      );
      fn();
      return updates;
    };

    // Already 'all' -> no-op
    assert.deepEqual(runFilterEffect('all', [], []), []);

    // Rule exists in rules (even with 0 runs) -> keep filter
    assert.deepEqual(runFilterEffect('rule-1', [{ id: 'rule-1' }], []), []);

    // Rule deleted from rules, but still has historical runs -> keep filter
    assert.deepEqual(runFilterEffect('rule-1', [], [{ automationId: 'rule-1' }]), []);

    // Rule absent from both rules and runs -> reset to 'all'
    assert.deepEqual(
      runFilterEffect('rule-deleted', [{ id: 'rule-2' }], [{ automationId: 'rule-2' }]),
      ['all'],
    );
  });

  it('guards run deletion per-run with deletingRunIdsRef (prevents double-tap, allows distinct runs) and suppresses unmounted Alert', async () => {
    const confirmSrc = extractConstFnSource('src/screens/AutomationsScreen.tsx', 'handleConfirmDeleteRun');
    const requestSrc = extractConstFnSource('src/screens/AutomationsScreen.tsx', 'handleRequestDeleteRun');

    const deletingRunIdsRef = { current: new Set<string>() };
    const mountedRef = { current: true };
    const alerts: Array<{ title: string; msg: string; buttons?: Array<{ text: string; onPress?: () => void }> }> = [];
    const deleteCalls: string[] = [];
    const deferredByRun = new Map<string, ReturnType<typeof createDeferred<void>>>();

    const onDeleteRun = (runId: string) => {
      deleteCalls.push(runId);
      const d = deferredByRun.get(runId);
      return d ? d.promise : Promise.resolve();
    };

    const handleConfirmDeleteRun = compileTsx<(runId: string) => void>(
      `exports.value = (${confirmSrc});`,
      {
        useCallback: <T,>(fn: T): T => fn,
        onDeleteRun,
        deletingRunIdsRef,
        mountedRef,
        Alert: {
          alert: (title: string, msg: string, buttons?: Array<{ text: string; onPress?: () => void }>) =>
            alerts.push({ title, msg, buttons }),
        },
      },
      'AutomationsScreen.handleConfirmDeleteRun.test.cjs',
    );

    const handleRequestDeleteRun = compileTsx<(runId: string) => void>(
      `exports.value = (${requestSrc});`,
      {
        useCallback: <T,>(fn: T): T => fn,
        onDeleteRun,
        deletingRunIdsRef,
        handleConfirmDeleteRun,
        Haptics: { selectionAsync: async () => {} },
        Alert: {
          alert: (title: string, msg: string, buttons?: Array<{ text: string; onPress?: () => void }>) =>
            alerts.push({ title, msg, buttons }),
        },
      },
      'AutomationsScreen.handleRequestDeleteRun.test.cjs',
    );

    // 1. Double-tap confirm on same run-1 calls onDeleteRun strictly once
    const run1Def = createDeferred<void>();
    const run2Def = createDeferred<void>();
    deferredByRun.set('run-1', run1Def);
    deferredByRun.set('run-2', run2Def);

    handleRequestDeleteRun('run-1');
    assert.equal(alerts.length, 1);
    const confirmBtn = alerts[0].buttons?.find(b => b.text === '删除');
    assert.ok(confirmBtn?.onPress);

    confirmBtn.onPress!();
    confirmBtn.onPress!(); // synchronous double-tap
    assert.deepEqual(deleteCalls, ['run-1'], 'same runId must not trigger duplicate deletion');

    // Tapping trash on run-1 while already deleting must not open a second confirm dialog
    handleRequestDeleteRun('run-1');
    assert.equal(alerts.length, 1, 'must not open confirm dialog while run-1 is already deleting');

    // 2. Deleting a DIFFERENT run-2 concurrently IS allowed (per-run Set)
    handleRequestDeleteRun('run-2');
    assert.equal(alerts.length, 2);
    alerts[1].buttons?.find(b => b.text === '删除')?.onPress?.();
    assert.deepEqual(deleteCalls, ['run-1', 'run-2'], 'distinct runId should delete concurrently');

    // 3. Reject run-1 while mounted -> alerts error and releases run-1 lock for retry
    run1Def.reject(new Error('权限不足'));
    await flushMicrotasks();
    assert.equal(alerts.length, 3);
    assert.equal(alerts[2].title, '删除失败');
    assert.equal(alerts[2].msg, '权限不足');
    assert.equal(deletingRunIdsRef.current.has('run-1'), false, 'run-1 lock must release in finally');
    assert.equal(deletingRunIdsRef.current.has('run-2'), true, 'run-2 lock must remain intact');

    // Retry run-1 succeeds after unlock
    const run1RetryDef = createDeferred<void>();
    deferredByRun.set('run-1', run1RetryDef);
    handleConfirmDeleteRun('run-1');
    assert.deepEqual(deleteCalls, ['run-1', 'run-2', 'run-1']);
    run1RetryDef.resolve();
    await flushMicrotasks();
    assert.equal(deletingRunIdsRef.current.has('run-1'), false);

    // 4. Unmount while run-2 is in flight, then reject run-2 -> NO alert, lock still cleaned up
    mountedRef.current = false;
    const alertCountBeforeUnmountReject = alerts.length;
    run2Def.reject(new Error('连接中断'));
    await flushMicrotasks();
    assert.equal(alerts.length, alertCountBeforeUnmountReject, 'unmounted error must not fire Alert.alert');
    assert.equal(deletingRunIdsRef.current.has('run-2'), false);
  });

  it('AutomationRunRowItem no longer contains an unguarded Alert.alert inside onDeleteRun catch', () => {
    const src = readMobileFile('src/screens/AutomationsScreen.tsx');
    assert.doesNotMatch(
      src,
      /void\s+onDeleteRun\(run\.id\)\.catch\(/,
      'AutomationRunRowItem must delegate delete to guarded parent handler instead of unguarded catch',
    );
  });
});
