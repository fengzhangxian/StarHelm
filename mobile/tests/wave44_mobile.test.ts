import assert from 'node:assert/strict';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import path from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import type { MobileTaskSummary } from '../src/types.ts';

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

interface ExportFileModule {
  EXPORT_TEMP_PREFIX: string;
  sanitizeFileName: (raw: string, fallback?: string) => string;
  validateSafeRemoteExportUrl: (rawUrl: string) => string;
  sharePreviewPayload: (payload: Record<string, unknown>, titleFallback: string) => Promise<void>;
  savePreviewPayloadLocally: (payload: Record<string, unknown>, titleFallback: string) => Promise<string>;
}

function loadExportFileModule(opts: {
  platformOS: 'ios' | 'android' | 'web';
  fileSystem: Record<string, unknown>;
  sharing?: Record<string, unknown>;
  mediaLibrary?: Record<string, unknown>;
}): ExportFileModule {
  const filePath = path.join(MOBILE_ROOT, 'src', 'utils', 'exportFile.ts');
  const src = fs.readFileSync(filePath, 'utf8');
  const transpiled = ts.transpileModule(src, {
    compilerOptions: {
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2022,
      esModuleInterop: true,
    },
  });

  const customRequire = (specifier: string): unknown => {
    if (specifier === 'react-native') {
      return { Platform: { OS: opts.platformOS } };
    }
    if (specifier === 'expo-file-system') {
      return opts.fileSystem;
    }
    if (specifier === 'expo-sharing') {
      return opts.sharing ?? { isAvailableAsync: async () => true, shareAsync: async () => {} };
    }
    if (specifier === 'expo-media-library') {
      return (
        opts.mediaLibrary ?? {
          requestPermissionsAsync: async () => ({ granted: true }),
          saveToLibraryAsync: async () => {},
        }
      );
    }
    throw new Error(`Unexpected require in exportFile.ts harness: ${specifier}`);
  };

  const mod: { exports: Record<string, unknown> } = { exports: {} };
  const fn = vm.runInThisContext(
    `(function(exports, require, module) {\n${transpiled.outputText}\n})`,
    { filename: 'exportFile.wave44.cjs' },
  ) as (
    exports: Record<string, unknown>,
    req: (s: string) => unknown,
    mod: { exports: Record<string, unknown> },
  ) => void;

  fn(mod.exports, customRequire, mod);
  return mod.exports as unknown as ExportFileModule;
}

// ---------------------------------------------------------------------------
// W44-D1: TerminalActivityGroup Shrink Visibility Fix & Task-Scoped Key
// ---------------------------------------------------------------------------

interface FakeNode {
  type: unknown;
  props: Record<string, unknown>;
  children: unknown[];
}

function collectNodes(root: unknown, predicate: (n: FakeNode) => boolean, out: FakeNode[] = []): FakeNode[] {
  if (!root || typeof root !== 'object') return out;
  if (Array.isArray(root)) {
    for (const item of root) collectNodes(item, predicate, out);
    return out;
  }
  const node = root as FakeNode;
  if (predicate(node)) out.push(node);
  if (Array.isArray(node.children)) {
    for (const c of node.children) collectNodes(c, predicate, out);
  }
  return out;
}

describe('W44-D1: TerminalActivityGroup never hides items when shrinking to <= 3', () => {
  it('shows all items when items.length shrinks to <= 3 even with stale expanded=false, and collapses when > 3 && !expanded', () => {
    const fnSrc = extractFunctionDeclSource('src/components/AgentOutputView.tsx', 'TerminalActivityGroup');

    // Stateful single-component React hook mock to simulate re-renders of the same mounted instance
    let stateInitialized = false;
    let stateValue = false;
    const useStateMock = <T,>(initial: T): [T, (next: T | ((prev: T) => T)) => void] => {
      if (!stateInitialized) {
        stateInitialized = true;
        stateValue = Boolean(initial);
      }
      const setState = (next: T | ((prev: T) => T)) => {
        stateValue =
          typeof next === 'function'
            ? Boolean((next as (prev: T) => T)(stateValue as unknown as T))
            : Boolean(next);
      };
      return [stateValue as unknown as T, setState];
    };

    const FakeLine = Symbol('TerminalActivityLine');
    const FakePressable = Symbol('Pressable');

    const ReactMock = {
      createElement: (type: unknown, props: Record<string, unknown> | null, ...children: unknown[]): FakeNode => ({
        type,
        props: props ?? {},
        children: children.flat(),
      }),
    };

    const TerminalActivityGroup = compileTsxExpr<
      (props: { theme: Record<string, string>; items: Array<{ kind: string; text: string }>; taskId?: string }) => FakeNode
    >(
      `${fnSrc}\nexports.value = TerminalActivityGroup;`,
      {
        React: ReactMock,
        useState: useStateMock,
        View: Symbol('View'),
        Text: Symbol('Text'),
        Pressable: FakePressable,
        Ionicons: Symbol('Ionicons'),
        StyleSheet: { hairlineWidth: 1 },
        Haptics: { selectionAsync: async () => {} },
        styles: {
          termActGroup: {},
          termActGroupHead: {},
          termActGroupBody: {},
        },
        TerminalActivityLine: FakeLine,
      },
      'TerminalActivityGroup.wave44.tsx',
    );

    const theme = {
      sub: '#111',
      border: '#222',
      text2: '#ccc',
      text3: '#888',
      accent: '#09f',
    };

    const makeItems = (n: number) =>
      Array.from({ length: n }, (_, i) => ({ kind: 'tool', text: `step-${i + 1}` }));

    // 1) Mount with 5 items -> initializes expanded=false, collapses to last item + toggle button
    const tree5 = TerminalActivityGroup({ theme, items: makeItems(5), taskId: 'task-A' });
    assert.equal(stateValue, false, 'initial expanded state should be false for > 3 items');
    const lines5 = collectNodes(tree5, n => n.type === FakeLine);
    const pressables5 = collectNodes(tree5, n => n.type === FakePressable);
    assert.equal(lines5.length, 1, 'with 5 items and expanded=false, only the last non-error item should be shown');
    assert.equal((lines5[0].props.seg as { text: string }).text, 'step-5');
    assert.equal(pressables5.length, 1, 'collapse/expand toggle header must render when items.length > 3');

    // 2) Shrink SAME mounted instance to 3 items while stale expanded is STILL false
    const tree3 = TerminalActivityGroup({ theme, items: makeItems(3), taskId: 'task-A' });
    assert.equal(stateValue, false, 'sanity: underlying state is still false');
    const lines3 = collectNodes(tree3, n => n.type === FakeLine);
    const pressables3 = collectNodes(tree3, n => n.type === FakePressable);
    assert.equal(lines3.length, 3, 'all 3 items MUST be visible when items.length <= 3 even if expanded === false');
    assert.deepEqual(
      lines3.map(n => (n.props.seg as { text: string }).text),
      ['step-1', 'step-2', 'step-3'],
    );
    assert.equal(pressables3.length, 0, 'toggle header should be hidden when items.length <= 3');

    // 3) Shrink further to 2 items -> still shows all 2 items
    const tree2 = TerminalActivityGroup({ theme, items: makeItems(2), taskId: 'task-A' });
    const lines2 = collectNodes(tree2, n => n.type === FakeLine);
    assert.equal(lines2.length, 2, 'all 2 items MUST be visible when items.length <= 3');

    // 4) Grow back to 4 items while expanded=false -> collapses again, and clicking toggle expands all 4
    const tree4Collapsed = TerminalActivityGroup({ theme, items: makeItems(4), taskId: 'task-A' });
    const lines4Collapsed = collectNodes(tree4Collapsed, n => n.type === FakeLine);
    const pressables4 = collectNodes(tree4Collapsed, n => n.type === FakePressable);
    assert.equal(lines4Collapsed.length, 1, 'should collapse again when items.length > 3 && !expanded');
    assert.equal(pressables4.length, 1);

    (pressables4[0].props.onPress as () => void)();
    const tree4Expanded = TerminalActivityGroup({ theme, items: makeItems(4), taskId: 'task-A' });
    const lines4Expanded = collectNodes(tree4Expanded, n => n.type === FakeLine);
    assert.equal(lines4Expanded.length, 4, 'clicking expand toggle should reveal all 4 items');
  });

  it('keys MemoTerminalActivityGroup by taskId and stable segment key so switching tasks resets expansion state', () => {
    const src = readMobileFile('src/components/AgentOutputView.tsx');
    assert.match(
      src,
      /<MemoTerminalActivityGroup\s+key=\{\`\$\{taskId \|\| ''\}_\$\{segKey\}\`\}/,
      'MemoTerminalActivityGroup must be keyed with `${taskId || \'\'}_${segKey}`',
    );
  });
});

// ---------------------------------------------------------------------------
// W44-D2: TasksScreen Mid-Drag Disconnect Cleanup & Online Guard
// ---------------------------------------------------------------------------

describe('W44-D2: TasksScreen mid-drag disconnect cleanup & online guard', () => {
  it('clears stationRectsRef when !showStationDock and cancels drag when online flips false', () => {
    const src = readMobileFile('src/screens/TasksScreen.tsx');

    assert.match(
      src,
      /if\s*\(!showStationDock\)\s*\{\s*stationRectsRef\.current\s*=\s*\{\};[\s\S]*?railAnim\.setValue\(0\);\s*return;\s*\}/,
      'showStationDock effect must clear stationRectsRef.current = {} whenever !showStationDock',
    );

    assert.match(
      src,
      /useEffect\(\(\)\s*=>\s*\{\s*if\s*\(!online\s*&&\s*dragTasks\)\s*\{\s*cancelDrag\(\);\s*\}\s*\},\s*\[online,\s*dragTasks,\s*cancelDrag\]\)/,
      'TasksScreen must cancel active drag via useEffect when online becomes false',
    );
  });

  it('endDrag blocks onDispatchTasks when online is false even with stale hover/hit rects, and dispatches when online is true', () => {
    const endDragSrc = extractConstFnSource('src/screens/TasksScreen.tsx', 'endDrag');

    const sampleTask: MobileTaskSummary = {
      id: 'task-w44-drag',
      title: 'Verify disconnect drag guard',
      status: 'inbox',
      priority: 1,
      source: 'local',
      createdAt: '2026-12-21T00:00:00Z',
      updatedAt: '2026-12-21T00:00:00Z',
    };

    const runEndDrag = (online: boolean) => {
      const dragTasksCalls: Array<MobileTaskSummary[] | null> = [];
      const hoverStateCalls: Array<string | null> = [];
      const hoverStationRef: { current: string | null } = { current: 'station-stale-1' };
      const dispatched: Array<{ tasks: MobileTaskSummary[]; stationId: string }> = [];
      let exitSelectCount = 0;

      const endDrag = compileTsxExpr<(x: number, y: number, payload: MobileTaskSummary[]) => void>(
        `exports.value = (${endDragSrc});`,
        {
          online,
          hitTestStation: () => 'station-stale-1',
          hoverStationRef,
          setDragTasks: (v: MobileTaskSummary[] | null) => dragTasksCalls.push(v),
          setHoverStationId: (v: string | null) => hoverStateCalls.push(v),
          Haptics: {
            NotificationFeedbackType: { Success: 'success' },
            notificationAsync: async () => {},
          },
          onDispatchTasks: (tasks: MobileTaskSummary[], stationId: string) => {
            dispatched.push({ tasks, stationId });
          },
          exitSelectMode: () => {
            exitSelectCount++;
          },
        },
        `endDrag.wave44.${online ? 'online' : 'offline'}.ts`,
      );

      endDrag(120, 400, [sampleTask]);
      return { dragTasksCalls, hoverStateCalls, hoverStationRef, dispatched, exitSelectCount };
    };

    // Offline release -> must clean drag state and NEVER dispatch
    const offlineRes = runEndDrag(false);
    assert.deepEqual(offlineRes.dragTasksCalls, [null], 'offline endDrag must still clear dragTasks');
    assert.deepEqual(offlineRes.hoverStateCalls, [null], 'offline endDrag must still clear hoverStationId');
    assert.equal(offlineRes.hoverStationRef.current, null, 'offline endDrag must still clear hoverStationRef');
    assert.equal(offlineRes.dispatched.length, 0, 'offline endDrag must NEVER call onDispatchTasks');
    assert.equal(offlineRes.exitSelectCount, 0, 'offline endDrag must NOT exit select mode');

    // Online release -> dispatches normally
    const onlineRes = runEndDrag(true);
    assert.equal(onlineRes.dispatched.length, 1, 'online endDrag must dispatch to hit station');
    assert.equal(onlineRes.dispatched[0].stationId, 'station-stale-1');
    assert.equal(onlineRes.exitSelectCount, 1);
  });
});

// ---------------------------------------------------------------------------
// W44-D3: exportFile.ts SSRF Guard, Filename Length Cap & Share Error Cleanup
// ---------------------------------------------------------------------------

describe('W44-D3: exportFile.ts SSRF guard, sanitizeFileName cap & share error temp cleanup', () => {
  it('validateSafeRemoteExportUrl blocks insecure protocols, credentials, localhost, private/metadata IPs, and accepts public HTTPS', () => {
    const mod = loadExportFileModule({
      platformOS: 'android',
      fileSystem: { cacheDirectory: 'file:///cache/', EncodingType: { Base64: 'base64', UTF8: 'utf8' } },
    });

    const blockedUrls = [
      '',
      'not-a-url',
      'http://cdn.example.com/img.png',
      'file:///etc/passwd',
      'javascript:alert(1)',
      'ftp://cdn.example.com/img.png',
      'https://user:pass@cdn.example.com/img.png',
      'https://localhost/a.png',
      'https://localhost./a.png',
      'https://api.localhost/a.png',
      'https://printer.local/a.png',
      'https://metadata.google.internal/computeMetadata/v1/',
      'https://127.0.0.1/a.png',
      'https://127.42.0.1/a.png',
      'https://0.0.0.0/a.png',
      'https://10.0.0.1/a.png',
      'https://172.16.0.1/a.png',
      'https://172.31.255.254/a.png',
      'https://192.168.1.2/a.png',
      'https://169.254.169.254/x',
      'https://100.64.0.1/a.png',
      'https://224.0.0.1/a.png',
      'https://[::1]/a.png',
      'https://[::]/a.png',
      'https://[fe80::1]/a.png',
      'https://[fc00::1]/a.png',
      'https://[fd12:3456:789a::1]/a.png',
      'https://[ff02::1]/a.png',
      'https://[::ffff:127.0.0.1]/a.png',
      'https://[::ffff:169.254.169.254]/x',
      'https://[::ffff:192.168.1.2]/a.png',
    ];

    for (const bad of blockedUrls) {
      assert.throws(
        () => mod.validateSafeRemoteExportUrl(bad),
        Error,
        `expected SSRF guard to reject: ${bad}`,
      );
    }

    assert.equal(
      mod.validateSafeRemoteExportUrl('https://cdn.example.com/img.png'),
      'https://cdn.example.com/img.png',
    );
    assert.equal(
      mod.validateSafeRemoteExportUrl('https://93.184.216.34/assets/pic.png'),
      'https://93.184.216.34/assets/pic.png',
    );
    assert.equal(
      mod.validateSafeRemoteExportUrl('https://[2606:4700:4700::1111]/img.png'),
      'https://[2606:4700:4700::1111]/img.png',
    );
  });

  it('blocks SSRF URLs inside materializePayloadToCache before calling createDownloadResumable', async () => {
    let downloadCalled = 0;
    const mod = loadExportFileModule({
      platformOS: 'android',
      fileSystem: {
        cacheDirectory: 'file:///cache/',
        EncodingType: { Base64: 'base64', UTF8: 'utf8' },
        createDownloadResumable() {
          downloadCalled++;
          return {
            downloadAsync: async () => ({ uri: 'file:///cache/should-not-run.png', status: 200 }),
            cancelAsync: async () => {},
          };
        },
        deleteAsync: async () => {},
      },
    });

    await assert.rejects(
      () =>
        mod.savePreviewPayloadLocally(
          { kind: 'image', name: 'meta.png', dataUrl: 'https://169.254.169.254/latest/meta-data/' },
          'meta',
        ),
      /禁止导出/,
    );
    await assert.rejects(
      () =>
        mod.savePreviewPayloadLocally(
          { kind: 'image', name: 'plain.png', dataUrl: 'http://cdn.example.com/img.png' },
          'plain',
        ),
      /HTTPS/,
    );
    assert.equal(downloadCalled, 0, 'blocked URL must never initiate FileSystem.createDownloadResumable');
  });

  it('sanitizeFileName rejects dot-only names and caps long names to 80 chars while preserving extensions', () => {
    const mod = loadExportFileModule({
      platformOS: 'android',
      fileSystem: { cacheDirectory: 'file:///cache/', EncodingType: { Base64: 'base64', UTF8: 'utf8' } },
    });

    assert.equal(mod.sanitizeFileName('.'), 'starhelm-file');
    assert.equal(mod.sanitizeFileName('..'), 'starhelm-file');
    assert.equal(mod.sanitizeFileName('...'), 'starhelm-file');
    assert.equal(mod.sanitizeFileName('  ..  ', 'custom-fallback'), 'custom-fallback');
    assert.equal(mod.sanitizeFileName('', 'fallback-name'), 'fallback-name');

    const longPng = `${'a'.repeat(300)}.png`;
    const safePng = mod.sanitizeFileName(longPng);
    assert.ok(safePng.length <= 80, `expected <= 80 chars, got ${safePng.length}`);
    assert.equal(safePng.length, 80);
    assert.ok(safePng.endsWith('.png'), `expected .png extension preserved, got ${safePng}`);

    const longMd = `${'文档标题'.repeat(60)}.md`;
    const safeMd = mod.sanitizeFileName(longMd);
    assert.ok(safeMd.length <= 80, `expected <= 80 chars, got ${safeMd.length}`);
    assert.ok(safeMd.endsWith('.md'), `expected .md extension preserved, got ${safeMd}`);

    const longNoExt = 'x'.repeat(300);
    const safeNoExt = mod.sanitizeFileName(longNoExt);
    assert.equal(safeNoExt.length, 80);

    assert.equal(mod.sanitizeFileName('report/2026:final?.md'), 'report_2026_final_.md');
  });

  it('sharePreviewPayload deletes temp file when Sharing.shareAsync throws, but preserves non-temp file:// cache and successful shares', async () => {
    const written: string[] = [];
    const deleted: string[] = [];
    let shouldThrow = true;

    const mod = loadExportFileModule({
      platformOS: 'ios',
      fileSystem: {
        cacheDirectory: 'file:///cache/',
        EncodingType: { Base64: 'base64', UTF8: 'utf8' },
        writeAsStringAsync: async (uri: string) => {
          written.push(uri);
        },
        getInfoAsync: async () => ({ exists: true }),
        deleteAsync: async (uri: string) => {
          deleted.push(uri);
        },
      },
      sharing: {
        isAvailableAsync: async () => true,
        shareAsync: async () => {
          if (shouldThrow) throw new Error('share sheet failed');
        },
      },
    });

    // 1) Temp file materialized from markdown + shareAsync throws -> temp file MUST be deleted
    await assert.rejects(
      () => mod.sharePreviewPayload({ kind: 'markdown', name: 'notes.md', content: '# hi' }, 'notes'),
      /share sheet failed/,
    );
    assert.equal(written.length, 1);
    assert.deepEqual(deleted, [written[0]], 'temp file must be deleted when shareAsync rejects');

    // 2) Pre-existing file:// preview cache + shareAsync throws -> must NOT delete non-temp cache file
    deleted.length = 0;
    await assert.rejects(
      () =>
        mod.sharePreviewPayload(
          { kind: 'image', name: 'cached.png', dataUrl: 'file:///cache/sh_img_keep.png' },
          'cached',
        ),
      /share sheet failed/,
    );
    assert.deepEqual(deleted, [], 'non-temp file:// preview cache must NOT be deleted on share error');

    // 3) Temp file + shareAsync succeeds -> temp file stays alive for OS share target
    shouldThrow = false;
    deleted.length = 0;
    written.length = 0;
    await mod.sharePreviewPayload({ kind: 'markdown', name: 'ok.md', content: '# ok' }, 'ok');
    assert.equal(written.length, 1);
    assert.deepEqual(deleted, [], 'successful share should keep temp file alive for receiving app');
  });
});
