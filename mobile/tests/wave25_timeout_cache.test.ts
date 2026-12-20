import assert from 'node:assert/strict';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import path from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import {
  encodeB64Url,
  generateEd25519Keypair,
} from '../src/crypto/e2ee.ts';
import {
  fetchWithTimeout as clientFetchWithTimeout,
} from '../src/transport/client.ts';
import {
  fetchWithTimeout as mailboxFetchWithTimeout,
  OfflineMailboxClient,
} from '../src/transport/mailboxSync.ts';

const require = createRequire(import.meta.url);
const ts = require('typescript') as typeof import('typescript');

const MOBILE_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');

interface PreviewCacheSweepFS {
  cacheDirectory: string | null | undefined;
  readDirectoryAsync: (dirUri: string) => Promise<string[]>;
  getInfoAsync: (
    fileUri: string,
    opts?: { size?: boolean },
  ) => Promise<{
    exists: boolean;
    isDirectory?: boolean;
    size?: number;
    modificationTime?: number;
  }>;
  deleteAsync: (fileUri: string, opts?: { idempotent?: boolean }) => Promise<void>;
}

interface SweepPreviewCacheResult {
  scanned: number;
  deleted: number;
  kept: number;
  freedBytes: number;
}

interface PreviewContextExports {
  sweepStalePreviewCacheFiles: (opts?: {
    fs?: PreviewCacheSweepFS;
    nowMs?: number;
    maxAgeMs?: number;
    maxFiles?: number;
    maxTotalBytes?: number;
  }) => Promise<SweepPreviewCacheResult>;
}

function loadPreviewContextModule(platformOS = 'android'): PreviewContextExports {
  const filePath = path.join(MOBILE_ROOT, 'src', 'context', 'PreviewContext.tsx');
  const src = fs.readFileSync(filePath, 'utf8');
  const transpiled = ts.transpileModule(src, {
    compilerOptions: {
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2022,
      jsx: ts.JsxEmit.React,
      esModuleInterop: true,
    },
  });

  const noopHook = () => {};
  const customRequire = (specifier: string): unknown => {
    if (specifier === 'react') {
      return {
        __esModule: true,
        default: { createElement: () => null },
        createContext: () => ({ Provider: () => null }),
        useCallback: (fn: unknown) => fn,
        useContext: () => null,
        useEffect: noopHook,
        useMemo: (fn: () => unknown) => fn(),
        useRef: (v: unknown) => ({ current: v }),
        useState: (v: unknown) => [v, noopHook],
      };
    }
    if (specifier === 'react-native') {
      return { Platform: { OS: platformOS }, Linking: { openURL: async () => {} } };
    }
    if (specifier === '../utils/fileRef') {
      return {
        isBareImageUrl: () => false,
        isProxyImageUrl: () => false,
        parseLocalFileRef: (s: string) => ({ filePart: s, baseName: s }),
        resolveRelativeToBaseDir: (s: string) => s,
      };
    }
    throw new Error(`Unexpected require in PreviewContext.tsx harness: ${specifier}`);
  };

  const mod: { exports: Record<string, unknown> } = { exports: {} };
  const fn = vm.runInThisContext(
    `(function(exports, require, module) {\n${transpiled.outputText}\n})`,
    { filename: 'PreviewContext.wave25.cjs' },
  ) as (
    exports: Record<string, unknown>,
    req: (s: string) => unknown,
    mod: { exports: Record<string, unknown> },
  ) => void;

  fn(mod.exports, customRequire, mod);
  return mod.exports as unknown as PreviewContextExports;
}

interface ExportFileExports {
  EXPORT_TEMP_PREFIX: string;
  savePreviewPayloadLocally: (payload: Record<string, unknown>, titleFallback: string) => Promise<string>;
  sharePreviewPayload: (payload: Record<string, unknown>, titleFallback: string) => Promise<void>;
}

function loadExportFileModule(opts: {
  platformOS: 'android' | 'ios' | 'web';
  fileSystem: Record<string, unknown>;
  sharing?: Record<string, unknown>;
  mediaLibrary?: Record<string, unknown>;
}): ExportFileExports {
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
    { filename: 'exportFile.wave25.cjs' },
  ) as (
    exports: Record<string, unknown>,
    req: (s: string) => unknown,
    mod: { exports: Record<string, unknown> },
  ) => void;

  fn(mod.exports, customRequire, mod);
  return mod.exports as unknown as ExportFileExports;
}

describe('Wave-25 P1 #6a: fetchWithTimeout stays armed through response body consumption', () => {
  it('mailboxSync.fetchWithTimeout aborts and rejects when headers return 200 OK immediately but arrayBuffer() stalls', async () => {
    let seenSignal: AbortSignal | undefined;
    let bodyCancelled = false;

    const hangingFetch: typeof fetch = async (_url, init) => {
      seenSignal = init?.signal ?? undefined;
      const fakeRes = {
        ok: true,
        status: 200,
        headers: new Headers({ etag: '"abc"' }),
        body: {
          cancel: async () => {
            bodyCancelled = true;
          },
        },
        arrayBuffer: () => new Promise<ArrayBuffer>(() => {}), // stalls forever mid-body
      };
      return fakeRes as unknown as Response;
    };

    const t0 = Date.now();
    await assert.rejects(
      () =>
        mailboxFetchWithTimeout(
          hangingFetch,
          'https://example.test/object.enc',
          { method: 'GET' },
          60,
          res => res.arrayBuffer(),
        ),
      /timeout after 60ms/,
    );
    const elapsed = Date.now() - t0;

    assert.ok(elapsed < 1000, `expected fast abort around 60ms, got ${elapsed}ms`);
    assert.equal(seenSignal?.aborted, true, 'AbortController signal must be aborted on mid-body stall');
    assert.equal(bodyCancelled, true, 'underlying response body stream should be cancelled on timeout');
  });

  it('client.fetchWithTimeout aborts when headers return 200 OK immediately but res.json().catch(() => ({})) stalls', async () => {
    let seenSignal: AbortSignal | undefined;
    let bodyCancelled = false;

    const hangingFetch: typeof fetch = async (_url, init) => {
      seenSignal = init?.signal ?? undefined;
      const fakeRes = {
        ok: true,
        status: 200,
        headers: new Headers(),
        body: {
          cancel: async () => {
            bodyCancelled = true;
          },
        },
        json: () =>
          new Promise<unknown>((_resolve, reject) => {
            seenSignal?.addEventListener('abort', () => {
              reject(new Error('Aborted'));
            });
          }),
      };
      return fakeRes as unknown as Response;
    };

    const t0 = Date.now();
    await assert.rejects(
      () =>
        clientFetchWithTimeout(
          hangingFetch,
          'https://example.test/api/rpc',
          { method: 'POST' },
          60,
          async res => {
            // Mirrors ConnectClient.call pattern: even with .catch(() => ({})), timeout must win!
            const data = await res.json().catch(() => ({}));
            return { status: res.status, data };
          },
        ),
      /请求超时/,
    );
    const elapsed = Date.now() - t0;

    assert.ok(elapsed < 1000, `expected fast abort around 60ms, got ${elapsed}ms`);
    assert.equal(seenSignal?.aborted, true, 'AbortController signal must stay armed until res.json() finishes');
    assert.equal(bodyCancelled, true, 'response body stream should be cancelled on mid-body timeout');
  });

  it('client.fetchWithTimeout and mailboxSync.fetchWithTimeout complete normally without aborting fast responses', async () => {
    let clientSig: AbortSignal | undefined;
    let mailboxSig: AbortSignal | undefined;

    const fastJsonFetch: typeof fetch = async (_url, init) => {
      clientSig = init?.signal ?? undefined;
      return new Response(JSON.stringify({ ok: true, value: 42 }), { status: 200 });
    };
    const fastBinFetch: typeof fetch = async (_url, init) => {
      mailboxSig = init?.signal ?? undefined;
      return new Response(new Uint8Array([1, 2, 3, 4]), { status: 200 });
    };

    const jsonOut = await clientFetchWithTimeout(
      fastJsonFetch,
      'https://example.test/ok',
      { method: 'GET' },
      1000,
      res => res.json() as Promise<{ ok: boolean; value: number }>,
    );
    const binOut = await mailboxFetchWithTimeout(
      fastBinFetch,
      'https://example.test/bin',
      { method: 'GET' },
      1000,
      async res => new Uint8Array(await res.arrayBuffer()),
    );

    assert.deepEqual(jsonOut, { ok: true, value: 42 });
    assert.deepEqual(Array.from(binOut), [1, 2, 3, 4]);
    assert.equal(clientSig?.aborted, false);
    assert.equal(mailboxSig?.aborted, false);
  });

  it('OfflineMailboxClient.getObject (relay + webdav) and listObjects abort cleanly on mid-body stall', async () => {
    const kp = generateEd25519Keypair();
    const epochKeyB64 = encodeB64Url(new Uint8Array(32).fill(7));

    let relayAborted = false;
    const stallingRelayFetch: typeof fetch = async (_url, init) => {
      init?.signal?.addEventListener('abort', () => {
        relayAborted = true;
      });
      return {
        ok: true,
        status: 200,
        headers: new Headers({ etag: '"e1"' }),
        clone() {
          return this;
        },
        arrayBuffer: () => new Promise<ArrayBuffer>(() => {}),
        json: () => new Promise<unknown>(() => {}),
      } as unknown as Response;
    };

    const relayClient = new OfflineMailboxClient({
      config: {
        enabled: true,
        spaceId: 'sp-test',
        epoch: 1,
        epochKeyB64,
        mailboxKind: 'relay',
        baseUrl: 'https://relay.example.test',
        mobileDeviceId: 'mob-1',
      },
      devicePriv: kp.priv,
      devicePub: kp.pub,
      fetchImpl: stallingRelayFetch,
      downloadTimeoutMs: 60,
      metadataTimeoutMs: 60,
    });

    await assert.rejects(() => relayClient.getObject('hosts/h1/ops/op1.enc'), /timeout after 60ms/);
    assert.equal(relayAborted, true);

    relayAborted = false;
    await assert.rejects(() => relayClient.listObjects('hosts/'), /timeout after 60ms/);
    assert.equal(relayAborted, true);

    let webdavAborted = false;
    const stallingWebdavFetch: typeof fetch = async (_url, init) => {
      init?.signal?.addEventListener('abort', () => {
        webdavAborted = true;
      });
      return {
        ok: true,
        status: 207,
        headers: new Headers(),
        text: () => new Promise<string>(() => {}),
        arrayBuffer: () => new Promise<ArrayBuffer>(() => {}),
      } as unknown as Response;
    };

    const webdavClient = new OfflineMailboxClient({
      config: {
        enabled: true,
        spaceId: 'sp-test',
        epoch: 1,
        epochKeyB64,
        mailboxKind: 'webdav',
        baseUrl: 'https://dav.example.test',
        mobileDeviceId: 'mob-1',
      },
      devicePriv: kp.priv,
      devicePub: kp.pub,
      fetchImpl: stallingWebdavFetch,
      downloadTimeoutMs: 60,
      metadataTimeoutMs: 60,
    });

    await assert.rejects(() => webdavClient.listObjects('hosts/'), /timeout after 60ms/);
    assert.equal(webdavAborted, true);
  });
});

describe('Wave-25 P1 #7: sweepStalePreviewCacheFiles disk cache hygiene', () => {
  const { sweepStalePreviewCacheFiles } = loadPreviewContextModule('android');

  it('deletes sh_img_* and sh_exp_* older than 24h while NEVER touching unrelated files', async () => {
    const nowMs = 1_750_000_000_000;
    const nowSec = Math.floor(nowMs / 1000);
    const cacheDir = 'file:///data/user/0/app/cache/';

    const files = new Map<string, { size: number; mtimeSec: number; isDirectory?: boolean }>([
      ['sh_img_old.png', { size: 100_000, mtimeSec: nowSec - 25 * 3600 }], // > 24h -> delete
      ['sh_exp_old.pdf', { size: 200_000, mtimeSec: nowSec - 48 * 3600 }], // > 24h -> delete
      ['sh_img_fresh.jpg', { size: 150_000, mtimeSec: nowSec - 2 * 3600 }], // fresh -> keep
      ['sh_exp_fresh.md', { size: 50_000, mtimeSec: nowSec - 1 * 3600 }], // fresh -> keep
      ['unrelated_old.png', { size: 5_000_000, mtimeSec: nowSec - 999 * 3600 }], // unrelated -> NEVER delete
      ['ImagePicker_123.jpg', { size: 4_000_000, mtimeSec: nowSec - 500 * 3600 }], // unrelated -> NEVER delete
      ['sh_img_subdir', { size: 0, mtimeSec: nowSec - 500 * 3600, isDirectory: true }], // dir -> NEVER delete
    ]);

    const deletedUris: string[] = [];
    const mockFs: PreviewCacheSweepFS = {
      cacheDirectory: cacheDir,
      async readDirectoryAsync() {
        return Array.from(files.keys());
      },
      async getInfoAsync(uri) {
        const name = uri.slice(cacheDir.length);
        const rec = files.get(name);
        if (!rec) return { exists: false };
        return {
          exists: true,
          isDirectory: Boolean(rec.isDirectory),
          size: rec.size,
          modificationTime: rec.mtimeSec,
        };
      },
      async deleteAsync(uri) {
        deletedUris.push(uri);
        files.delete(uri.slice(cacheDir.length));
      },
    };

    const res = await sweepStalePreviewCacheFiles({ fs: mockFs, nowMs });

    assert.equal(res.scanned, 4);
    assert.equal(res.deleted, 2);
    assert.equal(res.kept, 2);
    assert.equal(res.freedBytes, 300_000);
    assert.deepEqual(
      deletedUris.sort(),
      [`${cacheDir}sh_exp_old.pdf`, `${cacheDir}sh_img_old.png`],
    );
    assert.equal(files.has('sh_img_fresh.jpg'), true);
    assert.equal(files.has('sh_exp_fresh.md'), true);
    assert.equal(files.has('unrelated_old.png'), true);
    assert.equal(files.has('ImagePicker_123.jpg'), true);
    assert.equal(files.has('sh_img_subdir'), true);
  });

  it('trims count > 40 keeping the 40 newest sh_img_*/sh_exp_* files', async () => {
    const nowMs = 1_750_000_000_000;
    const nowSec = Math.floor(nowMs / 1000);
    const cacheDir = 'file:///cache/';
    const files = new Map<string, { size: number; mtimeSec: number }>();

    // Create 55 fresh files (age 1..55 minutes) + 2 unrelated files
    for (let i = 1; i <= 55; i++) {
      const prefix = i % 2 === 0 ? 'sh_img_' : 'sh_exp_';
      const name = `${prefix}${String(i).padStart(2, '0')}.png`;
      // Higher i = newer
      files.set(name, { size: 10_000, mtimeSec: nowSec - (60 - i) * 60 });
    }
    files.set('keep_me.db', { size: 999_999, mtimeSec: nowSec - 10_000 });

    const mockFs: PreviewCacheSweepFS = {
      cacheDirectory: cacheDir,
      async readDirectoryAsync() {
        return Array.from(files.keys());
      },
      async getInfoAsync(uri) {
        const rec = files.get(uri.slice(cacheDir.length));
        if (!rec) return { exists: false };
        return { exists: true, isDirectory: false, size: rec.size, modificationTime: rec.mtimeSec };
      },
      async deleteAsync(uri) {
        files.delete(uri.slice(cacheDir.length));
      },
    };

    const res = await sweepStalePreviewCacheFiles({ fs: mockFs, nowMs });

    assert.equal(res.scanned, 55);
    assert.equal(res.kept, 40);
    assert.equal(res.deleted, 15);
    assert.equal(files.has('keep_me.db'), true, 'unrelated file must remain untouched');

    // Files 16..55 (newest 40) must remain; files 01..15 (oldest 15) must be pruned
    for (let i = 1; i <= 15; i++) {
      const prefix = i % 2 === 0 ? 'sh_img_' : 'sh_exp_';
      assert.equal(files.has(`${prefix}${String(i).padStart(2, '0')}.png`), false);
    }
    for (let i = 16; i <= 55; i++) {
      const prefix = i % 2 === 0 ? 'sh_img_' : 'sh_exp_';
      assert.equal(files.has(`${prefix}${String(i).padStart(2, '0')}.png`), true);
    }
  });

  it('trims total size > 30 MB newest-first and ignores per-file FS errors gracefully', async () => {
    const nowMs = 1_750_000_000_000;
    const nowSec = Math.floor(nowMs / 1000);
    const cacheDir = 'file:///cache/';
    const MB = 1024 * 1024;

    // 5 fresh files of 10 MB each = 50 MB total -> newest 3 (30 MB) kept, oldest 2 (20 MB) deleted
    const files = new Map<string, { size: number; mtimeSec: number }>([
      ['sh_img_1_oldest.png', { size: 10 * MB, mtimeSec: nowSec - 500 }],
      ['sh_exp_2_older.png', { size: 10 * MB, mtimeSec: nowSec - 400 }],
      ['sh_img_3_mid.png', { size: 10 * MB, mtimeSec: nowSec - 300 }],
      ['sh_exp_4_newer.png', { size: 10 * MB, mtimeSec: nowSec - 200 }],
      ['sh_img_5_newest.png', { size: 10 * MB, mtimeSec: nowSec - 100 }],
      ['sh_img_stat_err.png', { size: 1 * MB, mtimeSec: nowSec - 600 }],
      ['other_big_file.bin', { size: 50 * MB, mtimeSec: nowSec - 999 }],
    ]);

    const mockFs: PreviewCacheSweepFS = {
      cacheDirectory: cacheDir,
      async readDirectoryAsync() {
        return Array.from(files.keys());
      },
      async getInfoAsync(uri) {
        if (uri.endsWith('sh_img_stat_err.png')) {
          throw new Error('EACCES simulated stat failure');
        }
        const rec = files.get(uri.slice(cacheDir.length));
        if (!rec) return { exists: false };
        return { exists: true, isDirectory: false, size: rec.size, modificationTime: rec.mtimeSec };
      },
      async deleteAsync(uri) {
        files.delete(uri.slice(cacheDir.length));
      },
    };

    const res = await sweepStalePreviewCacheFiles({ fs: mockFs, nowMs });

    assert.equal(res.kept, 3);
    assert.equal(res.deleted, 2);
    assert.equal(res.freedBytes, 20 * MB);
    assert.equal(files.has('sh_img_5_newest.png'), true);
    assert.equal(files.has('sh_exp_4_newer.png'), true);
    assert.equal(files.has('sh_img_3_mid.png'), true);
    assert.equal(files.has('sh_exp_2_older.png'), false);
    assert.equal(files.has('sh_img_1_oldest.png'), false);
    assert.equal(files.has('other_big_file.bin'), true, 'unrelated 50MB file must NEVER be touched');
  });
});

describe('Wave-25 P1 #6b & #7: exportFile.ts bounded download, status check & temp file cleanup', () => {
  it('satisfies structural invariants: sh_exp_ prefix, createDownloadResumable, HTTP 2xx check, finally cleanup', () => {
    const src = fs.readFileSync(path.join(MOBILE_ROOT, 'src', 'utils', 'exportFile.ts'), 'utf8');
    assert.match(src, /sh_exp_/, 'must prefix newly materialized export temp files with sh_exp_');
    assert.match(src, /createDownloadResumable/, 'must use FileSystem.createDownloadResumable instead of raw downloadAsync');
    assert.doesNotMatch(src, /FileSystem\.downloadAsync\(/, 'must not call unbounded FileSystem.downloadAsync');
    assert.match(src, /cancelAsync\(\)/, 'must cancel resumable download on timeout');
    assert.match(src, /status\s*<\s*200\s*\|\|\s*dl\.status\s*>=\s*300/, 'must validate HTTP 2xx status');
    assert.match(src, /deleteAsync\(/, 'must delete partial/temp files');
  });

  it('rejects non-2xx remote image downloads and deletes the partial sh_exp_* temp file', async () => {
    const deleted: string[] = [];
    let createdUri = '';

    const mockFs = {
      cacheDirectory: 'file:///cache/',
      EncodingType: { Base64: 'base64', UTF8: 'utf8' },
      createDownloadResumable(_url: string, fileUri: string) {
        createdUri = fileUri;
        return {
          downloadAsync: async () => ({ uri: fileUri, status: 404, headers: {}, mimeType: 'text/html' }),
          cancelAsync: async () => {},
        };
      },
      deleteAsync: async (uri: string) => {
        deleted.push(uri);
      },
    };

    const { savePreviewPayloadLocally } = loadExportFileModule({
      platformOS: 'android',
      fileSystem: mockFs,
    });

    await assert.rejects(
      () =>
        savePreviewPayloadLocally(
          { kind: 'image', name: 'shot.png', dataUrl: 'https://example.test/missing.png' },
          'shot',
        ),
      /HTTP 404/,
    );

    assert.ok(createdUri.includes('/sh_exp_'), `temp file must have sh_exp_ prefix, got ${createdUri}`);
    assert.deepEqual(deleted, [createdUri], 'failed download must delete partial/error temp file');
  });

  it('deletes fresh sh_exp_* temp file in finally after MediaLibrary save, but preserves file:// preview images & share sheet files', async () => {
    const deleted: string[] = [];
    const written: string[] = [];

    const mockFs = {
      cacheDirectory: 'file:///cache/',
      EncodingType: { Base64: 'base64', UTF8: 'utf8' },
      writeAsStringAsync: async (uri: string) => {
        written.push(uri);
      },
      getInfoAsync: async () => ({ exists: true }),
      deleteAsync: async (uri: string) => {
        deleted.push(uri);
      },
    };

    // 1) Fresh base64 image saved to MediaLibrary -> temp sh_exp_* file MUST be deleted in finally
    const androidExport = loadExportFileModule({
      platformOS: 'android',
      fileSystem: mockFs,
    });
    const msg1 = await androidExport.savePreviewPayloadLocally(
      { kind: 'image', name: 'demo.png', dataUrl: 'data:image/png;base64,iVBORw0KGgo=' },
      'demo',
    );
    assert.match(msg1, /已保存到手机相册/);
    assert.equal(written.length, 1);
    assert.ok(written[0].includes('/sh_exp_'));
    assert.deepEqual(deleted, [written[0]], 'fresh sh_exp_* temp file must be deleted after MediaLibrary save');

    // 2) Existing file:// sh_img_* preview image saved to MediaLibrary -> must NOT delete preview cache file
    deleted.length = 0;
    await androidExport.savePreviewPayloadLocally(
      { kind: 'image', name: 'cached.png', dataUrl: 'file:///cache/sh_img_abc123.png' },
      'cached',
    );
    assert.deepEqual(deleted, [], 'pre-existing file:// cache image must NOT be deleted');

    // 3) iOS Share Sheet ("Save to Files") -> keep sh_exp_* temp file alive for receiving app
    deleted.length = 0;
    written.length = 0;
    const iosExport = loadExportFileModule({
      platformOS: 'ios',
      fileSystem: mockFs,
    });
    const msg3 = await iosExport.savePreviewPayloadLocally(
      { kind: 'markdown', name: 'notes.md', content: '# hello' },
      'notes',
    );
    assert.match(msg3, /存储到文件/);
    assert.equal(written.length, 1);
    assert.ok(written[0].includes('/sh_exp_'));
    assert.deepEqual(deleted, [], 'share-sheet temp file must stay alive during Sharing.shareAsync');
  });
});
