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
import type { MobileSyncSpaceInfo, PairedHostRecord } from '../src/types.ts';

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

// ---------------------------------------------------------------------------
// 1. ConnectClient.setSyncPreferredExecHost E2EE RPC round-trip
// ---------------------------------------------------------------------------

describe('Wave-48 Track 4: ConnectClient.setSyncPreferredExecHost', () => {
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
    const sessionId = 'sess-w48-pref-host';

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
      token: 'tok-w48',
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

  it('sends action "setSyncPreferredExecHost" with { hostId } and parses response with syncSpace', async () => {
    const seen: Array<{ action: string; payload: Record<string, unknown> }> = [];
    const expectedSpace: MobileSyncSpaceInfo = {
      spaceId: 'sp-w48',
      groupEpoch: 3,
      mailboxKind: 'relay',
      peers: [
        {
          hostId: 'host-desktop-a',
          hostName: 'Desktop-A',
          hostPubKey: 'pk-a',
          online: true,
          activeRuns: 0,
          routes: [],
        },
        {
          hostId: 'host-desktop-b',
          hostName: 'Desktop-B',
          customName: '主力台式机',
          hostPubKey: 'pk-b',
          online: true,
          activeRuns: 1,
          routes: [],
        },
      ],
      preferredExecHostId: 'host-desktop-b',
      preferredExecHostOnline: true,
    };

    const client = makeTestClient(req => {
      seen.push(req);
      return {
        ok: true,
        data: {
          ok: true,
          preferredExecHostId: 'host-desktop-b',
          preferredExecHostOnline: true,
          syncSpace: expectedSpace,
        },
      };
    });

    const res = await client.setSyncPreferredExecHost('host-desktop-b');

    assert.equal(seen.length, 1);
    assert.equal(seen[0].action, 'setSyncPreferredExecHost');
    assert.deepEqual(seen[0].payload, { hostId: 'host-desktop-b' });
    assert.equal(res.ok, true);
    assert.equal(res.preferredExecHostId, 'host-desktop-b');
    assert.equal(res.preferredExecHostOnline, true);
    assert.equal(res.syncSpace?.spaceId, 'sp-w48');
    assert.equal(res.syncSpace?.preferredExecHostId, 'host-desktop-b');
    assert.equal(res.syncSpace?.preferredExecHostOnline, true);
  });

  it('supports clearing preferred host by sending empty hostId ""', async () => {
    const seen: Array<{ action: string; payload: Record<string, unknown> }> = [];
    const client = makeTestClient(req => {
      seen.push(req);
      return {
        ok: true,
        data: {
          ok: true,
          preferredExecHostId: '',
          preferredExecHostOnline: false,
        },
      };
    });

    const res = await client.setSyncPreferredExecHost('');
    assert.equal(seen.length, 1);
    assert.equal(seen[0].action, 'setSyncPreferredExecHost');
    assert.deepEqual(seen[0].payload, { hostId: '' });
    assert.equal(res.preferredExecHostId, '');
  });
});

// ---------------------------------------------------------------------------
// 2. SettingsScreen.tsx handleSelectPreferredExecHost runtime lock & rollback
// ---------------------------------------------------------------------------

describe('Wave-48 Track 4: SettingsScreen preferred host single-flight lock & rollback', () => {
  function createPrefHostHarness(opts: {
    initialPreferredId?: string;
    initialPreferredOnline?: boolean;
    connState?: 'connected' | 'offline';
    onSetPreferredExecHost: (hostId: string) => Promise<{
      ok?: boolean;
      preferredExecHostId?: string;
      preferredExecHostOnline?: boolean;
      syncSpace?: MobileSyncSpaceInfo;
    } | void>;
  }) {
    const fnSrc = extractConstFnSource(
      'src/screens/SettingsScreen.tsx',
      'handleSelectPreferredExecHost',
    );
    const source = `
      let preferredExecHostId = ${JSON.stringify(opts.initialPreferredId ?? '')};
      let preferredExecHostOnline = ${opts.initialPreferredOnline === undefined ? 'undefined' : JSON.stringify(opts.initialPreferredOnline)};
      let savingPrefHost = false;
      const setPreferredExecHostId = (v) => { preferredExecHostId = v; };
      const setPreferredExecHostOnline = (v) => { preferredExecHostOnline = v; };
      const setSavingPrefHost = (v) => { savingPrefHost = v; };
      const handleSelectPreferredExecHost = ${fnSrc};
      exports.harness = {
        handleSelectPreferredExecHost,
        getState: () => ({ preferredExecHostId, preferredExecHostOnline, savingPrefHost }),
      };
    `;
    const transpiled = ts.transpileModule(source, {
      compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
    });
    const prefHostLockRef = { current: false };
    const mountedRef = { current: true };
    const alerts: Array<{ title: string; message?: string }> = [];
    const syncDesktopMembers = [
      { hostId: 'host-a', hostName: 'Desktop-A', online: true },
      { hostId: 'host-b', hostName: 'Desktop-B', online: false },
    ];
    const mod: {
      exports: {
        harness?: {
          handleSelectPreferredExecHost: (rawHostId: string) => Promise<void>;
          getState: () => {
            preferredExecHostId: string;
            preferredExecHostOnline: boolean | undefined;
            savingPrefHost: boolean;
          };
        };
      };
    } = { exports: {} };

    vm.runInNewContext(
      transpiled.outputText,
      {
        exports: mod.exports,
        module: mod,
        conn: { state: opts.connState ?? 'connected' },
        onSetPreferredExecHost: opts.onSetPreferredExecHost,
        prefHostLockRef,
        mountedRef,
        syncDesktopMembers,
        Haptics: { selectionAsync: async () => {} },
        Alert: {
          alert: (title: string, message?: string) => alerts.push({ title, message }),
        },
      },
      { filename: 'SettingsScreen.handleSelectPreferredExecHost.test.cjs' },
    );

    return {
      ...mod.exports.harness!,
      prefHostLockRef,
      alerts,
    };
  }

  it('enforces single-flight prefHostLockRef and applies optimistic + synced updates', async () => {
    const deferred = createDeferred<{
      ok: boolean;
      preferredExecHostId: string;
      preferredExecHostOnline: boolean;
    }>();
    const calls: string[] = [];

    const h = createPrefHostHarness({
      initialPreferredId: '',
      onSetPreferredExecHost: async hostId => {
        calls.push(hostId);
        return deferred.promise;
      },
    });

    const p1 = h.handleSelectPreferredExecHost('host-b');
    assert.equal(h.prefHostLockRef.current, true, 'lock must be held while RPC is in flight');
    assert.equal(h.getState().savingPrefHost, true);
    assert.equal(h.getState().preferredExecHostId, 'host-b', 'optimistic update should reflect clicked host');
    assert.equal(h.getState().preferredExecHostOnline, false, 'optimistic online flag should match offline peer');

    // Concurrent second tap must be dropped by prefHostLockRef
    await h.handleSelectPreferredExecHost('host-a');
    assert.deepEqual(calls, ['host-b']);

    deferred.resolve({ ok: true, preferredExecHostId: 'host-b', preferredExecHostOnline: false });
    await p1;

    assert.equal(h.prefHostLockRef.current, false, 'lock must release after completion');
    assert.equal(h.getState().savingPrefHost, false);
    assert.equal(h.getState().preferredExecHostId, 'host-b');
    assert.equal(h.getState().preferredExecHostOnline, false);
    assert.equal(h.alerts.length, 0);
  });

  it('rolls back optimistic state and shows Alert on RPC failure', async () => {
    const h = createPrefHostHarness({
      initialPreferredId: 'host-a',
      initialPreferredOnline: true,
      onSetPreferredExecHost: async () => {
        throw new Error('network timeout');
      },
    });

    await h.handleSelectPreferredExecHost('host-b');

    assert.equal(h.prefHostLockRef.current, false);
    assert.equal(h.getState().savingPrefHost, false);
    assert.equal(h.getState().preferredExecHostId, 'host-a');
    assert.equal(h.getState().preferredExecHostOnline, true);
    assert.equal(h.alerts.length, 1);
    assert.equal(h.alerts[0].title, '设置优先执行主机失败');
    assert.match(String(h.alerts[0].message), /network timeout/);
  });
});

// ---------------------------------------------------------------------------
// 3. Source checks across types.ts, client.ts, SettingsScreen.tsx, AutomationEditorModal.tsx, App.tsx
// ---------------------------------------------------------------------------

describe('Wave-48 Track 4: Source verification', () => {
  it('src/types.ts defines preferredExecHostId and preferredExecHostOnline on MobileSyncSpaceInfo', () => {
    const src = readMobileFile('src/types.ts');
    const blockMatch = src.match(/export interface MobileSyncSpaceInfo\s*\{[\s\S]*?\n\}/);
    assert.ok(blockMatch, 'MobileSyncSpaceInfo interface must exist');
    assert.match(blockMatch[0], /preferredExecHostId\?:\s*string;/);
    assert.match(blockMatch[0], /preferredExecHostOnline\?:\s*boolean;/);
  });

  it('src/transport/client.ts exposes setSyncPreferredExecHost calling action "setSyncPreferredExecHost"', () => {
    const src = readMobileFile('src/transport/client.ts');
    assert.match(src, /public async setSyncPreferredExecHost\(\s*hostId:\s*string\s*\)/);
    assert.match(src, /'setSyncPreferredExecHost',\s*\{\s*hostId\s*\}/);
  });

  it('src/screens/SettingsScreen.tsx renders compact 优先执行主机 card with lock, aliases, and failover indicator', () => {
    const src = readMobileFile('src/screens/SettingsScreen.tsx');
    assert.match(src, /const prefHostLockRef = useRef\(false\)/);
    assert.match(src, /优先执行主机/);
    assert.match(src, /自动分配/);
    assert.match(src, /★ 优先/);
    assert.match(src, /离线·自动接管/);
    assert.match(src, /role === 'mobile_client'/);
    assert.match(src, /resolvePeerHostName\(/);
  });

  it('src/components/AutomationEditorModal.tsx reads preferredExecHostId and displays auto/chip indicators', () => {
    const src = readMobileFile('src/components/AutomationEditorModal.tsx');
    assert.match(src, /syncSpace\?:\s*MobileSyncSpaceInfo\s*\|\s*null;/);
    assert.match(src, /preferredExecHostId\?:\s*string;/);
    assert.match(src, /syncSpace\?\.preferredExecHostId/);
    assert.match(src, /自动（优先：\$\{preferredExecHostName\}）/);
    assert.match(src, /★ 优先/);
  });

  it('App.tsx wires onSetPreferredExecHost callback to SettingsScreen', () => {
    const src = readMobileFile('App.tsx');
    assert.match(src, /onSetPreferredExecHost=\{async hostId =>/);
    assert.match(src, /clientRef\.current\.setSyncPreferredExecHost\(hostId\)/);
  });
});
