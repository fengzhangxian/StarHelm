import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import ts from 'typescript';
import { ed25519 } from '@noble/curves/ed25519';
import {
  bytesToUtf8,
  decodeB64Url,
  decryptAesGcm,
  encodeB64Url,
  encryptAesGcm,
  randomBytes,
  utf8ToBytes,
} from '../src/crypto/e2ee.ts';
import { ConnectClient, type ActiveSession } from '../src/transport/client.ts';
import type { MobileSyncSpaceInfo, PairedHostRecord, SyncExecMode } from '../src/types.ts';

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

function extractExportedFnSource(relPath: string, fnName: string): string {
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
  assert.ok(found, `Could not find exported function "${fnName}" in ${relPath}`);
  return found;
}

function compileFn<T>(fnSource: string, scope: Record<string, unknown>, filename: string): T {
  const transpiled = ts.transpileModule(`exports.fn = (${fnSource});`, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  });
  const mod: { exports: { fn?: T } } = { exports: {} };
  vm.runInNewContext(
    transpiled.outputText,
    { exports: mod.exports, module: mod, ...scope },
    { filename },
  );
  assert.ok(mod.exports.fn, `Failed to compile ${filename}`);
  return mod.exports.fn;
}

// ---------------------------------------------------------------------------
// 1. ConnectClient.setSyncExecPolicy E2EE RPC round-trip
// ---------------------------------------------------------------------------

describe('Wave-50 Track 4: ConnectClient.setSyncExecPolicy', () => {
  function makeTestClient(
    onRpcRequest: (plain: { action: string; payload: Record<string, unknown> }) => {
      ok: boolean;
      data?: unknown;
      error?: string;
    },
  ) {
    const devPriv = ed25519.utils.randomPrivateKey();
    const devPub = ed25519.getPublicKey(devPriv);
    const hostPriv = ed25519.utils.randomPrivateKey();
    const hostPub = ed25519.getPublicKey(hostPriv);
    const c2sKey = randomBytes(32);
    const s2cKey = randomBytes(32);
    const sessionId = 'sess-w50-exec-policy';

    const host: PairedHostRecord = {
      hostId: 'host-desktop-a',
      hostName: 'Desktop-A',
      hostPubKey: encodeB64Url(hostPub),
      deviceId: 'dev-mobile-1',
      relayUrl: 'https://relay.example.test',
      lastRoutes: [{ kind: 'lan', baseUrl: 'http://192.168.1.20:9900', priority: 1 }],
    };

    const mockFetch: typeof fetch = async (input, init) => {
      const url = String(input);
      assert.equal(url, 'http://192.168.1.20:9900/api/rpc');
      const reqBody = JSON.parse(String(init?.body || '{}')) as {
        sessionId: string;
        tsMs: number;
        nonce: string;
        ciphertext: string;
      };
      assert.equal(reqBody.sessionId, sessionId);
      const reqAad = utf8ToBytes(`${reqBody.sessionId}|${reqBody.tsMs}`);
      const reqPlain = JSON.parse(
        bytesToUtf8(
          decryptAesGcm(c2sKey, decodeB64Url(reqBody.nonce), decodeB64Url(reqBody.ciphertext), reqAad),
        ),
      ) as { action: string; payload: Record<string, unknown> };

      const rpcResp = onRpcRequest(reqPlain);
      const respTs = Date.now();
      const respNonce = randomBytes(12);
      const respAad = utf8ToBytes(`${sessionId}|${respTs}|${reqBody.nonce}`);
      const respCt = encryptAesGcm(s2cKey, respNonce, utf8ToBytes(JSON.stringify(rpcResp)), respAad);

      return new Response(
        JSON.stringify({
          sessionId,
          tsMs: respTs,
          nonce: encodeB64Url(respNonce),
          ciphertext: encodeB64Url(respCt),
        }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      );
    };

    const client = new ConnectClient({
      host,
      devicePub: devPub,
      devicePriv: devPriv,
      devicePubB64: encodeB64Url(devPub),
      fetchImpl: mockFetch,
    });

    const activeSess: ActiveSession = {
      sessionId,
      token: 'tok-w50',
      c2sKey,
      s2cKey,
      expiresAtMs: Date.now() + 300_000,
      baseUrl: 'http://192.168.1.20:9900',
      routeKind: 'lan',
      bindReqNonce: true,
    };
    (client as unknown as { session: ActiveSession }).session = activeSess;
    return client;
  }

  it('sends action "setSyncExecPolicy" across all 5 SyncExecMode values with custom hostOrder', async () => {
    const allModes: SyncExecMode[] = ['auto', 'ordered', 'round_robin', 'random', 'least_busy'];
    const customOrder = ['host-desktop-b', 'host-desktop-c', 'host-desktop-a'];
    const seen: Array<{ action: string; payload: Record<string, unknown> }> = [];

    const client = makeTestClient(req => {
      seen.push(req);
      const mode = String(req.payload.mode || '');
      const hostOrder = Array.isArray(req.payload.hostOrder)
        ? (req.payload.hostOrder as string[])
        : [];
      const activeExecHostId = mode === 'ordered' || mode === 'round_robin' ? hostOrder[0] || '' : '';
      const syncSpace: MobileSyncSpaceInfo = {
        spaceId: 'sp-w50',
        groupEpoch: 5,
        mailboxKind: 'relay',
        peers: [
          {
            hostId: 'host-desktop-a',
            hostName: 'Desktop-A',
            hostPubKey: 'pk-a',
            online: true,
            activeRuns: 2,
            routes: [],
          },
          {
            hostId: 'host-desktop-b',
            hostName: 'Desktop-B',
            hostPubKey: 'pk-b',
            online: true,
            activeRuns: 0,
            routes: [],
          },
          {
            hostId: 'host-desktop-c',
            hostName: 'Desktop-C',
            hostPubKey: 'pk-c',
            online: false,
            activeRuns: 0,
            routes: [],
          },
        ],
        execMode: mode,
        execHostOrder: hostOrder,
        activeExecHostId,
        preferredExecHostId: mode === 'ordered' ? hostOrder[0] || '' : '',
        preferredExecHostOnline: mode === 'ordered',
      };
      return {
        ok: true,
        data: {
          ok: true,
          execMode: mode,
          execHostOrder: hostOrder,
          activeExecHostId,
          preferredExecHostId: syncSpace.preferredExecHostId,
          preferredExecHostOnline: syncSpace.preferredExecHostOnline,
          syncSpace,
        },
      };
    });

    for (const mode of allModes) {
      const res = await client.setSyncExecPolicy(mode, customOrder);
      assert.equal(res.ok, true);
      assert.equal(res.execMode, mode);
      assert.deepEqual(res.execHostOrder, customOrder);
      assert.equal(res.syncSpace?.execMode, mode);
      assert.deepEqual(res.syncSpace?.execHostOrder, customOrder);
      if (mode === 'ordered' || mode === 'round_robin') {
        assert.equal(res.activeExecHostId, 'host-desktop-b');
        assert.equal(res.syncSpace?.activeExecHostId, 'host-desktop-b');
      }
    }

    assert.equal(seen.length, 5);
    for (let i = 0; i < allModes.length; i++) {
      assert.equal(seen[i].action, 'setSyncExecPolicy');
      assert.deepEqual(seen[i].payload, { mode: allModes[i], hostOrder: customOrder });
    }
  });
});

// ---------------------------------------------------------------------------
// 2. Order-reordering pure logic & desktop-only filtering
// ---------------------------------------------------------------------------

describe('Wave-50 Track 4: Order-reordering & desktop-only filtering helpers', () => {
  const reorderDesktopHostIds = compileFn<
    (hostIds: readonly string[], hostId: string, direction: 'up' | 'down') => string[]
  >(
    extractExportedFnSource('src/screens/SettingsScreen.tsx', 'reorderDesktopHostIds'),
    {},
    'SettingsScreen.reorderDesktopHostIds.test.cjs',
  );

  const buildOrderedDesktopMembers = compileFn<
    (
      syncSpace: MobileSyncSpaceInfo | null | undefined,
      configuredOrder?: readonly string[] | null,
    ) => Array<{ hostId: string; hostName: string; online: boolean }>
  >(
    extractExportedFnSource('src/screens/SettingsScreen.tsx', 'buildOrderedDesktopMembers'),
    {},
    'SettingsScreen.buildOrderedDesktopMembers.test.cjs',
  );

  const normalizeSyncExecMode = compileFn<
    (raw?: string | null, preferredExecHostId?: string | null) => SyncExecMode
  >(
    extractExportedFnSource('src/screens/SettingsScreen.tsx', 'normalizeSyncExecMode'),
    {
      VALID_SYNC_EXEC_MODES: new Set(['auto', 'ordered', 'round_robin', 'random', 'least_busy']),
    },
    'SettingsScreen.normalizeSyncExecMode.test.cjs',
  );

  it('swaps adjacent elements on up/down without mutating input and handles boundaries', () => {
    const original = ['h1', 'h2', 'h3'];
    assert.deepEqual([...reorderDesktopHostIds(original, 'h2', 'up')], ['h2', 'h1', 'h3']);
    assert.deepEqual([...reorderDesktopHostIds(original, 'h2', 'down')], ['h1', 'h3', 'h2']);
    assert.deepEqual([...reorderDesktopHostIds(original, 'h1', 'up')], ['h1', 'h2', 'h3']);
    assert.deepEqual([...reorderDesktopHostIds(original, 'h3', 'down')], ['h1', 'h2', 'h3']);
    assert.deepEqual([...reorderDesktopHostIds(original, 'missing', 'up')], ['h1', 'h2', 'h3']);
    assert.deepEqual(original, ['h1', 'h2', 'h3'], 'input array must not be mutated');
  });

  it('filters out mobile_client entries and applies configured desktop order', () => {
    const syncSpace: MobileSyncSpaceInfo = {
      spaceId: 'sp-filter',
      groupEpoch: 2,
      mailboxKind: 'relay',
      peers: [
        {
          hostId: 'desk-1',
          hostName: 'Workstation-1',
          hostPubKey: 'pk1',
          online: true,
          activeRuns: 0,
          routes: [],
        },
        {
          hostId: 'phone-1',
          hostName: 'iPhone',
          role: 'mobile_client',
          hostPubKey: 'pkm1',
          online: true,
          activeRuns: 0,
          routes: [],
        },
        {
          hostId: 'desk-2',
          hostName: 'Workstation-2',
          hostPubKey: 'pk2',
          online: false,
          activeRuns: 0,
          routes: [],
        },
      ],
      members: [
        { hostId: 'phone-2', hostName: 'Android', role: 'mobile_client', online: true },
        { hostId: 'desk-3', hostName: 'MacBook', role: 'member', online: true },
      ],
      execHostOrder: ['desk-3', 'phone-1', 'ghost-host', 'desk-1'],
    };

    const ordered = buildOrderedDesktopMembers(syncSpace);
    assert.deepEqual(
      Array.from(ordered, m => m.hostId),
      ['desk-3', 'desk-1', 'desk-2'],
    );
    assert.equal(ordered[0].online, true);
    assert.equal(ordered[2].online, false);

    // Custom order override takes precedence and ignores mobile/unknown IDs
    const overridden = buildOrderedDesktopMembers(syncSpace, ['desk-2', 'phone-2', 'desk-3']);
    assert.deepEqual(
      Array.from(overridden, m => m.hostId),
      ['desk-2', 'desk-3', 'desk-1'],
    );
  });

  it('normalizes SyncExecMode values and falls back to ordered when legacy preferredExecHostId is set', () => {
    assert.equal(normalizeSyncExecMode('auto'), 'auto');
    assert.equal(normalizeSyncExecMode('ordered'), 'ordered');
    assert.equal(normalizeSyncExecMode('round_robin'), 'round_robin');
    assert.equal(normalizeSyncExecMode('random'), 'random');
    assert.equal(normalizeSyncExecMode('least_busy'), 'least_busy');
    assert.equal(normalizeSyncExecMode('auto', 'desk-1'), 'auto');
    assert.equal(normalizeSyncExecMode('', 'desk-1'), 'ordered');
    assert.equal(normalizeSyncExecMode(undefined, ''), 'auto');
  });
});

// ---------------------------------------------------------------------------
// 3. SettingsScreen handleUpdateSyncExecPolicy lock & rollback
// ---------------------------------------------------------------------------

describe('Wave-50 Track 4: SettingsScreen execPolicyLockRef single-flight & rollback', () => {
  function createExecPolicyHarness(opts: {
    initialMode?: SyncExecMode;
    initialOrder?: string[];
    initialActive?: string;
    onSetSyncExecPolicy: (
      mode: SyncExecMode,
      hostOrder: string[],
    ) => Promise<{
      ok?: boolean;
      execMode?: string;
      execHostOrder?: string[];
      activeExecHostId?: string;
      syncSpace?: MobileSyncSpaceInfo;
    } | void>;
  }) {
    const fnSrc = extractConstFnSource(
      'src/screens/SettingsScreen.tsx',
      'handleUpdateSyncExecPolicy',
    );
    const normalizeFnSrc = extractExportedFnSource(
      'src/screens/SettingsScreen.tsx',
      'normalizeSyncExecMode',
    );
    const source = `
      const VALID_SYNC_EXEC_MODES = new Set(['auto', 'ordered', 'round_robin', 'random', 'least_busy']);
      ${normalizeFnSrc}
      let execMode = ${JSON.stringify(opts.initialMode ?? 'auto')};
      let execHostOrder = ${JSON.stringify(opts.initialOrder ?? ['host-a', 'host-b'])};
      let activeExecHostId = ${JSON.stringify(opts.initialActive ?? '')};
      let savingExecPolicy = false;
      const setExecMode = (v) => { execMode = v; };
      const setExecHostOrder = (v) => { execHostOrder = v; };
      const setActiveExecHostId = (v) => { activeExecHostId = v; };
      const setSavingExecPolicy = (v) => { savingExecPolicy = v; };
      const handleUpdateSyncExecPolicy = ${fnSrc};
      exports.harness = {
        handleUpdateSyncExecPolicy,
        getState: () => ({ execMode, execHostOrder, activeExecHostId, savingExecPolicy }),
      };
    `;
    const transpiled = ts.transpileModule(source, {
      compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
    });
    const execPolicyLockRef = { current: false };
    const mountedRef = { current: true };
    const alerts: Array<{ title: string; message?: string }> = [];
    const syncDesktopMembers = [
      { hostId: 'host-a', hostName: 'Desktop-A', online: false },
      { hostId: 'host-b', hostName: 'Desktop-B', online: true },
    ];
    const orderedSyncDesktopMembers = (opts.initialOrder ?? ['host-a', 'host-b']).map(
      id => syncDesktopMembers.find(m => m.hostId === id) || { hostId: id, hostName: id, online: true },
    );
    const mod: {
      exports: {
        harness?: {
          handleUpdateSyncExecPolicy: (nextMode: SyncExecMode, rawNextOrder?: string[]) => Promise<void>;
          getState: () => {
            execMode: SyncExecMode;
            execHostOrder: string[];
            activeExecHostId: string;
            savingExecPolicy: boolean;
          };
        };
      };
    } = { exports: {} };

    vm.runInNewContext(
      transpiled.outputText,
      {
        exports: mod.exports,
        module: mod,
        conn: { state: 'connected' },
        onSetSyncExecPolicy: opts.onSetSyncExecPolicy,
        execPolicyLockRef,
        mountedRef,
        syncDesktopMembers,
        orderedSyncDesktopMembers,
        Haptics: { selectionAsync: async () => {} },
        Alert: {
          alert: (title: string, message?: string) => alerts.push({ title, message }),
        },
      },
      { filename: 'SettingsScreen.handleUpdateSyncExecPolicy.test.cjs' },
    );

    return {
      ...mod.exports.harness!,
      execPolicyLockRef,
      alerts,
    };
  }

  it('enforces execPolicyLockRef single-flight, applies optimistic state, and syncs response', async () => {
    const deferred = createDeferred<{
      ok: boolean;
      execMode: string;
      execHostOrder: string[];
      activeExecHostId: string;
    }>();
    const calls: Array<{ mode: SyncExecMode; order: string[] }> = [];

    const h = createExecPolicyHarness({
      initialMode: 'auto',
      initialOrder: ['host-a', 'host-b'],
      onSetSyncExecPolicy: async (mode, hostOrder) => {
        calls.push({ mode, order: hostOrder });
        return deferred.promise;
      },
    });

    const p1 = h.handleUpdateSyncExecPolicy('ordered', ['host-a', 'host-b']);
    assert.equal(h.execPolicyLockRef.current, true);
    assert.equal(h.getState().savingExecPolicy, true);
    assert.equal(h.getState().execMode, 'ordered');
    assert.equal(h.getState().activeExecHostId, 'host-b', 'optimistic failover picks first online desktop');

    // Concurrent tap must be dropped
    await h.handleUpdateSyncExecPolicy('random');
    assert.equal(calls.length, 1);

    deferred.resolve({
      ok: true,
      execMode: 'ordered',
      execHostOrder: ['host-a', 'host-b'],
      activeExecHostId: 'host-b',
    });
    await p1;

    assert.equal(h.execPolicyLockRef.current, false);
    assert.equal(h.getState().savingExecPolicy, false);
    assert.equal(h.getState().execMode, 'ordered');
    assert.equal(h.getState().activeExecHostId, 'host-b');
    assert.equal(h.alerts.length, 0);
  });

  it('rolls back optimistic policy and shows Alert("更新执行模式失败") on RPC error', async () => {
    const h = createExecPolicyHarness({
      initialMode: 'round_robin',
      initialOrder: ['host-a', 'host-b'],
      initialActive: 'host-b',
      onSetSyncExecPolicy: async () => {
        throw new Error('sync host offline');
      },
    });

    await h.handleUpdateSyncExecPolicy('least_busy');

    assert.equal(h.execPolicyLockRef.current, false);
    assert.equal(h.getState().savingExecPolicy, false);
    assert.equal(h.getState().execMode, 'round_robin');
    assert.deepEqual([...h.getState().execHostOrder], ['host-a', 'host-b']);
    assert.equal(h.getState().activeExecHostId, 'host-b');
    assert.equal(h.alerts.length, 1);
    assert.equal(h.alerts[0].title, '更新执行模式失败');
    assert.match(String(h.alerts[0].message), /sync host offline/);
  });
});

// ---------------------------------------------------------------------------
// 4. AutomationEditorModal Auto chip label formatting
// ---------------------------------------------------------------------------

describe('Wave-50 Track 4: AutomationEditorModal Auto chip label', () => {
  const formatAutoExecHostChipLabel = compileFn<
    (
      syncSpace: MobileSyncSpaceInfo | null | undefined,
      activeName: string,
      preferredExecHostName: string,
    ) => string
  >(
    extractExportedFnSource('src/components/AutomationEditorModal.tsx', 'formatAutoExecHostChipLabel'),
    {},
    'AutomationEditorModal.formatAutoExecHostChipLabel.test.cjs',
  );

  const baseSpace: MobileSyncSpaceInfo = {
    spaceId: 'sp-modal',
    groupEpoch: 1,
    mailboxKind: 'relay',
    peers: [],
  };

  it('formats all 5 execMode labels accurately', () => {
    assert.equal(
      formatAutoExecHostChipLabel({ ...baseSpace, execMode: 'ordered' }, '主力台式机', ''),
      '自动（顺序优先：主力台式机）',
    );
    assert.equal(
      formatAutoExecHostChipLabel({ ...baseSpace, execMode: 'ordered' }, '', ''),
      '自动（顺序优先）',
    );
    assert.equal(
      formatAutoExecHostChipLabel({ ...baseSpace, execMode: 'round_robin' }, '主力台式机', ''),
      '自动（轮换均衡）',
    );
    assert.equal(
      formatAutoExecHostChipLabel({ ...baseSpace, execMode: 'random' }, '', ''),
      '自动（随机分配）',
    );
    assert.equal(
      formatAutoExecHostChipLabel({ ...baseSpace, execMode: 'least_busy' }, '', ''),
      '自动（最闲优先）',
    );
    assert.equal(
      formatAutoExecHostChipLabel({ ...baseSpace, execMode: 'auto' }, '', ''),
      '自动（任意在线电脑）',
    );
  });
});

// ---------------------------------------------------------------------------
// 5. Source verification across types.ts, client.ts, SettingsScreen.tsx,
//    AutomationEditorModal.tsx, App.tsx
// ---------------------------------------------------------------------------

describe('Wave-50 Track 4: Source verification', () => {
  it('src/types.ts defines SyncExecMode and MobileSyncSpaceInfo execution policy fields', () => {
    const src = readMobileFile('src/types.ts');
    assert.match(
      src,
      /export type SyncExecMode = 'auto' \| 'ordered' \| 'round_robin' \| 'random' \| 'least_busy';/,
    );
    const blockMatch = src.match(/export interface MobileSyncSpaceInfo\s*\{[\s\S]*?\n\}/);
    assert.ok(blockMatch, 'MobileSyncSpaceInfo interface must exist');
    assert.match(blockMatch[0], /execMode\?:\s*SyncExecMode \| string;/);
    assert.match(blockMatch[0], /execHostOrder\?:\s*string\[\];/);
    assert.match(blockMatch[0], /activeExecHostId\?:\s*string;/);
  });

  it('src/transport/client.ts exposes setSyncExecPolicy calling action "setSyncExecPolicy"', () => {
    const src = readMobileFile('src/transport/client.ts');
    assert.match(src, /public async setSyncExecPolicy\(/);
    assert.match(src, /'setSyncExecPolicy',\s*\{\s*mode,\s*hostOrder\s*\}/);
  });

  it('src/screens/SettingsScreen.tsx renders 自动执行分配模式 card with 5 pills, order controls, lock, and search entry', () => {
    const src = readMobileFile('src/screens/SettingsScreen.tsx');
    assert.match(src, /const execPolicyLockRef = useRef\(false\)/);
    assert.match(src, /自动执行分配模式/);
    assert.match(src, /自动竞争/);
    assert.match(src, /顺序优先/);
    assert.match(src, /轮换均衡/);
    assert.match(src, /随机分配/);
    assert.match(src, /最闲优先/);
    assert.match(src, /当前执行/);
    assert.match(src, /当前接管/);
    assert.match(src, /更新执行模式失败/);
    assert.match(src, /#\{idx \+ 1\}/);
    assert.match(src, /↑/);
    assert.match(src, /↓/);
    const searchEntry = src.match(/id:\s*'conn-pref-exec-host'[\s\S]*?\},/);
    assert.ok(searchEntry, 'conn-pref-exec-host search entry must exist');
    for (const kw of ['自动执行', '优先执行主机', '轮换', '顺序', '随机', '最闲']) {
      assert.ok(
        searchEntry[0].includes(kw),
        `conn-pref-exec-host must match keyword "${kw}"`,
      );
    }
  });

  it('src/components/AutomationEditorModal.tsx formats Auto chip label using syncSpace?.execMode', () => {
    const src = readMobileFile('src/components/AutomationEditorModal.tsx');
    assert.match(src, /syncSpace\?\.execMode/);
    assert.match(src, /自动（顺序优先：\$\{activeName\}）/);
    assert.match(src, /自动（顺序优先）/);
    assert.match(src, /自动（轮换均衡）/);
    assert.match(src, /自动（随机分配）/);
    assert.match(src, /自动（最闲优先）/);
    assert.match(src, /自动（任意在线电脑）/);
  });

  it('App.tsx wires onSetSyncExecPolicy callback to SettingsScreen', () => {
    const src = readMobileFile('App.tsx');
    assert.match(src, /onSetSyncExecPolicy=\{async \(mode: SyncExecMode, hostOrder: string\[\]\) =>/);
    assert.match(src, /clientRef\.current\.setSyncExecPolicy\(mode, hostOrder\)/);
  });
});
