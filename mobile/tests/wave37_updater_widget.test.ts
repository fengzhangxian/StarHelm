import assert from 'node:assert/strict';
import crypto from 'node:crypto';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { createRequire } from 'node:module';
import { describe, it } from 'node:test';
import {
  RELEASES_PAGE_URL,
  UPDATE_HASH_CHUNK_BYTES,
  computeFileSha256Hex,
  downloadAndInstallApk,
  resolveSafeUpdateReleaseUrl,
  validateUpdateDownloadUrl,
  type DownloadHandle,
  type UpdaterFileSystemLike,
} from '../src/utils/updater.ts';
import type { UpdateCheckResult, UpdateDownloadProgress } from '../src/types.ts';

function makeBaseUpdateInfo(overrides: Partial<UpdateCheckResult> = {}): UpdateCheckResult {
  return {
    currentVersion: '0.1.160',
    currentBuildCode: '1141',
    latestVersion: '0.1.161',
    hasUpdate: true,
    releaseName: 'v0.1.161',
    releaseNotes: 'Security hardening',
    publishedAt: '2026-12-20T00:00:00Z',
    releaseUrl: 'https://github.com/fengzhangxian/StarHelm/releases/tag/v0.1.161',
    assetName: 'StarHelm-v0.1.161-android.apk',
    assetUrl: 'https://github.com/fengzhangxian/StarHelm/releases/download/v0.1.161/StarHelm-v0.1.161-android.apk',
    assetSize: 2 * UPDATE_HASH_CHUNK_BYTES + 12345,
    checksumUrl: 'https://github.com/fengzhangxian/StarHelm/releases/download/v0.1.161/checksums.txt',
    ...overrides,
  };
}

function makeFakeFs(opts: {
  apkBytes: Buffer;
  downloadStatus?: number;
  downloadThrows?: Error;
  downloadReturnsNull?: boolean;
  reportedSize?: number;
  onDownloadStart?: () => void;
}) {
  const deletedUris: string[] = [];
  const startedDownloads: Array<{ uri: string; fileUri: string }> = [];
  const readChunks: Array<{ position: number; length: number }> = [];
  let cancelCalled = 0;

  const fileSystem: UpdaterFileSystemLike = {
    cacheDirectory: 'file:///cache/',
    EncodingType: { Base64: 'base64' },
    async readDirectoryAsync() {
      return [];
    },
    async deleteAsync(uri: string) {
      deletedUris.push(uri);
    },
    createDownloadResumable(uri: string, fileUri: string, _options, cb) {
      startedDownloads.push({ uri, fileUri });
      return {
        async downloadAsync() {
          opts.onDownloadStart?.();
          if (opts.downloadThrows) throw opts.downloadThrows;
          if (opts.downloadReturnsNull) return undefined;
          cb?.({
            totalBytesWritten: opts.apkBytes.byteLength,
            totalBytesExpectedToWrite: opts.apkBytes.byteLength,
          });
          return {
            uri: fileUri,
            status: opts.downloadStatus ?? 200,
          };
        },
        async cancelAsync() {
          cancelCalled++;
        },
      };
    },
    async getInfoAsync() {
      return {
        exists: true,
        size: opts.reportedSize ?? opts.apkBytes.byteLength,
      };
    },
    async readAsStringAsync(_uri: string, readOpts?: { position?: number; length?: number }) {
      const pos = readOpts?.position ?? 0;
      const len = readOpts?.length ?? opts.apkBytes.byteLength;
      readChunks.push({ position: pos, length: len });
      return opts.apkBytes.subarray(pos, pos + len).toString('base64');
    },
    async getContentUriAsync(uri: string) {
      return `content://dev.starhelm.mobile.fileprovider/${path.basename(uri)}`;
    },
  };

  return {
    fileSystem,
    deletedUris,
    startedDownloads,
    readChunks,
    getCancelCalled: () => cancelCalled,
  };
}

describe('W37-7: Mobile APK updater URL allowlist, release URL guard & chunked SHA-256', () => {
  it('validateUpdateDownloadUrl allows trusted GitHub HTTPS hosts and rejects all others', () => {
    const allowed = [
      'https://github.com/fengzhangxian/StarHelm/releases/download/v0.1.161/app.apk',
      '  https://objects.githubusercontent.com/github-production-release-asset-2e65be/123?sig=abc  ',
      'https://release-assets.githubusercontent.com/github-production-release-asset/456',
      'https://api.github.com/repos/fengzhangxian/StarHelm/releases/assets/1',
      'https://githubusercontent.com/test.apk',
    ];
    for (const url of allowed) {
      assert.equal(validateUpdateDownloadUrl(url), url.trim());
    }

    const rejected = [
      '',
      '   ',
      null,
      undefined,
      'not-a-url',
      'http://github.com/fengzhangxian/StarHelm/releases/download/v1/app.apk',
      'http://objects.githubusercontent.com/app.apk',
      'https://evilgithub.com/app.apk',
      'https://github.com.evil.com/app.apk',
      'https://evilgithubusercontent.com/app.apk',
      'https://githubusercontent.com.attacker.tld/app.apk',
      'https://example.com/StarHelm.apk',
      'https://user:pass@github.com/fengzhangxian/StarHelm/releases/download/v1/app.apk',
      'javascript:alert(1)',
      'file:///data/local/tmp/evil.apk',
      'data:application/vnd.android.package-archive;base64,AAAA',
    ];
    for (const bad of rejected) {
      assert.throws(() => validateUpdateDownloadUrl(bad), /更新下载地址/);
    }
  });

  it('resolveSafeUpdateReleaseUrl permits http(s) URLs and falls back to RELEASES_PAGE_URL on unsafe/empty inputs', () => {
    assert.equal(
      resolveSafeUpdateReleaseUrl('  https://github.com/fengzhangxian/StarHelm/releases/tag/v0.1.161  '),
      'https://github.com/fengzhangxian/StarHelm/releases/tag/v0.1.161',
    );
    assert.equal(
      resolveSafeUpdateReleaseUrl('http://example.com/release'),
      'http://example.com/release',
    );
    for (const bad of [
      '',
      '   ',
      null,
      undefined,
      'javascript:alert(1)',
      'file:///etc/passwd',
      'intent://scan/#Intent;end',
      'ftp://github.com/rel',
      'https://',
    ]) {
      assert.equal(resolveSafeUpdateReleaseUrl(bad), RELEASES_PAGE_URL);
    }
  });

  it('computeFileSha256Hex hashes >512 KiB buffers incrementally in 512 KiB chunks matching Node crypto SHA-256', async () => {
    assert.equal(UPDATE_HASH_CHUNK_BYTES, 512 * 1024);
    const totalLen = 2 * UPDATE_HASH_CHUNK_BYTES + 12345; // 1,060,921 bytes -> 3 chunks
    const buf = Buffer.alloc(totalLen);
    for (let i = 0; i < totalLen; i++) {
      buf[i] = (i * 31 + 17) & 0xff;
    }
    const expected = crypto.createHash('sha256').update(buf).digest('hex');

    const calls: Array<{ position: number; length: number }> = [];
    const actual = await computeFileSha256Hex('file:///cache/test.apk', totalLen, async (_uri, pos, len) => {
      calls.push({ position: pos, length: len });
      return buf.subarray(pos, pos + len).toString('base64');
    });

    assert.equal(actual, expected);
    assert.equal(actual.length, 64);
    assert.deepEqual(calls, [
      { position: 0, length: UPDATE_HASH_CHUNK_BYTES },
      { position: UPDATE_HASH_CHUNK_BYTES, length: UPDATE_HASH_CHUNK_BYTES },
      { position: 2 * UPDATE_HASH_CHUNK_BYTES, length: 12345 },
    ]);

    // Empty file matches SHA-256 of empty bytes
    const emptyExpected = crypto.createHash('sha256').update(Buffer.alloc(0)).digest('hex');
    assert.equal(await computeFileSha256Hex('file:///cache/empty.apk', 0, async () => ''), emptyExpected);

    // Truncated EOF throws cleanly
    await assert.rejects(
      () => computeFileSha256Hex('file:///cache/trunc.apk', 1024, async () => ''),
      /提前结束/,
    );
  });

  it('downloadAndInstallApk fails closed on missing checksumUrl, untrusted URL, missing checksum entry, HTTP error, size mismatch, SHA-256 mismatch & cleans up localUri', async () => {
    const apkBytes = Buffer.alloc(UPDATE_HASH_CHUNK_BYTES + 2048, 0x5a);
    const validSha = crypto.createHash('sha256').update(apkBytes).digest('hex');
    const badSha = 'f'.repeat(64);

    // 1. Missing checksumUrl -> fails closed BEFORE download
    {
      const fake = makeFakeFs({ apkBytes });
      const info = makeBaseUpdateInfo({ checksumUrl: undefined, assetSize: apkBytes.byteLength });
      await assert.rejects(
        () =>
          downloadAndInstallApk(info, () => {}, undefined, {
            platformOS: 'android',
            fileSystem: fake.fileSystem,
            minApkBytes: 1024,
          }),
        /checksums\.txt/,
      );
      assert.equal(fake.startedDownloads.length, 0);
    }

    // 2. Non-GitHub assetUrl -> fails closed BEFORE download
    {
      const fake = makeFakeFs({ apkBytes });
      const info = makeBaseUpdateInfo({
        assetUrl: 'https://evil.example.com/StarHelm.apk',
        assetSize: apkBytes.byteLength,
      });
      await assert.rejects(
        () =>
          downloadAndInstallApk(info, () => {}, undefined, {
            platformOS: 'android',
            fileSystem: fake.fileSystem,
            minApkBytes: 1024,
          }),
        /信任白名单/,
      );
      assert.equal(fake.startedDownloads.length, 0);
    }

    // 3. checksums.txt missing matching assetName -> fails closed BEFORE APK download
    {
      const fake = makeFakeFs({ apkBytes });
      const info = makeBaseUpdateInfo({ assetSize: apkBytes.byteLength });
      const fetchFn = (async () =>
        new Response(`${validSha}  StarHelm-v0.1.161-windows.exe\n`, { status: 200 })) as typeof fetch;
      await assert.rejects(
        () =>
          downloadAndInstallApk(info, () => {}, undefined, {
            platformOS: 'android',
            fileSystem: fake.fileSystem,
            fetchFn,
            minApkBytes: 1024,
          }),
        /缺少.*SHA-256/,
      );
      assert.equal(fake.startedDownloads.length, 0);
      assert.ok(fake.deletedUris.includes('file:///cache/starhelm-update-0.1.161.apk'));
    }

    // 4. HTTP 500 during APK download -> fails closed AND deletes localUri
    {
      const fake = makeFakeFs({ apkBytes, downloadStatus: 500 });
      const info = makeBaseUpdateInfo({ assetSize: apkBytes.byteLength });
      const fetchFn = (async () =>
        new Response(`${validSha} *${info.assetName}\n`, { status: 200 })) as typeof fetch;
      await assert.rejects(
        () =>
          downloadAndInstallApk(info, () => {}, undefined, {
            platformOS: 'android',
            fileSystem: fake.fileSystem,
            fetchFn,
            minApkBytes: 1024,
          }),
        /状态码 500/,
      );
      assert.ok(fake.deletedUris.includes('file:///cache/starhelm-update-0.1.161.apk'));
    }

    // 4b. Size mismatch -> fails closed AND deletes localUri
    {
      const fake = makeFakeFs({ apkBytes, reportedSize: apkBytes.byteLength + 16384 });
      const info = makeBaseUpdateInfo({ assetSize: apkBytes.byteLength });
      const fetchFn = (async () =>
        new Response(`${validSha}  ${info.assetName}\n`, { status: 200 })) as typeof fetch;
      await assert.rejects(
        () =>
          downloadAndInstallApk(info, () => {}, undefined, {
            platformOS: 'android',
            fileSystem: fake.fileSystem,
            fetchFn,
            minApkBytes: 1024,
          }),
        /大小校验不匹配/,
      );
      assert.ok(fake.deletedUris.includes('file:///cache/starhelm-update-0.1.161.apk'));
    }

    // 5. SHA-256 mismatch -> fails closed, deletes localUri, NEVER launches installer
    {
      const fake = makeFakeFs({ apkBytes });
      let launched = 0;
      const info = makeBaseUpdateInfo({ assetSize: apkBytes.byteLength });
      const fetchFn = (async () =>
        new Response(`${badSha}  ${info.assetName}\n`, { status: 200 })) as typeof fetch;
      await assert.rejects(
        () =>
          downloadAndInstallApk(info, () => {}, undefined, {
            platformOS: 'android',
            fileSystem: fake.fileSystem,
            intentLauncher: {
              async startActivityAsync() {
                launched++;
              },
            },
            fetchFn,
            minApkBytes: 1024,
          }),
        /SHA-256 校验失败/,
      );
      assert.equal(launched, 0);
      assert.ok(fake.deletedUris.includes('file:///cache/starhelm-update-0.1.161.apk'));
      assert.equal(fake.readChunks.length, 2, 'must hash incrementally in 512 KiB chunks');
    }

    // 6. Cancel via handle -> cleans up localUri and aborts
    {
      let handle: DownloadHandle | null = null;
      const fake = makeFakeFs({
        apkBytes,
        onDownloadStart: () => {
          void handle?.cancelAsync?.();
        },
      });
      const info = makeBaseUpdateInfo({ assetSize: apkBytes.byteLength });
      const fetchFn = (async () =>
        new Response(`${validSha}  ${info.assetName}\n`, { status: 200 })) as typeof fetch;
      await assert.rejects(
        () =>
          downloadAndInstallApk(
            info,
            () => {},
            h => {
              handle = h;
            },
            {
              platformOS: 'android',
              fileSystem: fake.fileSystem,
              fetchFn,
              minApkBytes: 1024,
            },
          ),
        /已取消/,
      );
      assert.ok(fake.deletedUris.includes('file:///cache/starhelm-update-0.1.161.apk'));
    }

    // 7. Happy path -> verifies chunked SHA-256 and launches Android package installer
    {
      const fake = makeFakeFs({ apkBytes });
      const stages: UpdateDownloadProgress['stage'][] = [];
      const launchedIntents: Array<{ action: string; params: Record<string, unknown> }> = [];
      const info = makeBaseUpdateInfo({ assetSize: apkBytes.byteLength });
      const fetchFn = (async () =>
        new Response(`${validSha.toUpperCase()}  ${info.assetName}\n`, { status: 200 })) as typeof fetch;

      await downloadAndInstallApk(
        info,
        p => stages.push(p.stage),
        undefined,
        {
          platformOS: 'android',
          fileSystem: fake.fileSystem,
          intentLauncher: {
            async startActivityAsync(action, params) {
              launchedIntents.push({ action, params });
            },
          },
          fetchFn,
          minApkBytes: 1024,
        },
      );
      assert.equal(launchedIntents.length, 1);
      assert.equal(launchedIntents[0].action, 'android.intent.action.VIEW');
      assert.equal(launchedIntents[0].params.type, 'application/vnd.android.package-archive');
      assert.equal(stages[stages.length - 1], 'done');
      assert.equal(fake.deletedUris.length, 0);
    }

    // 8. Non-Android platform sanitizes releaseUrl via resolveSafeUpdateReleaseUrl
    {
      const opened: string[] = [];
      const info = makeBaseUpdateInfo({ releaseUrl: 'javascript:alert(1)' });
      await downloadAndInstallApk(info, () => {}, undefined, {
        platformOS: 'ios',
        openURL: async url => {
          opened.push(url);
        },
      });
      assert.deepEqual(opened, [RELEASES_PAGE_URL]);
    }
  });

  it('UpdateModal.tsx enforces mountedRef unmount cancel, synchronous installingRef double-tap guard, and resolveSafeUpdateReleaseUrl', () => {
    const modalSrc = fs.readFileSync(
      path.resolve(import.meta.dirname, '../src/components/UpdateModal.tsx'),
      'utf8',
    );
    assert.ok(modalSrc.includes('const mountedRef = useRef(true);'), 'missing mountedRef');
    assert.ok(modalSrc.includes('const installingRef = useRef(false);'), 'missing installingRef');
    assert.ok(modalSrc.includes('if (installingRef.current || isBusy) return;'), 'startInstall must guard synchronously with installingRef');
    assert.ok(modalSrc.includes('mountedRef.current = false;'), 'unmount cleanup must flip mountedRef');
    assert.ok(modalSrc.includes('cancelAsync'), 'unmount cleanup must support cancelAsync');
    assert.ok(modalSrc.includes('if (mountedRef.current && !cancelledRef.current) setProgress(p);'), 'setProgress must check mountedRef');
    assert.ok(modalSrc.includes('if (!mountedRef.current) return;'), 'error path must check mountedRef');
    assert.ok(
      modalSrc.includes('Linking.openURL(resolveSafeUpdateReleaseUrl(info.releaseUrl)).catch(() => {})'),
      'Linking.openURL must use resolveSafeUpdateReleaseUrl with .catch()',
    );
  });
});

describe('W37-8 & W37-9: Android Widget Local Immediate Chain, QuickAdd Double-Tap Guard & 22-file invariant', () => {
  it('generates exactly 22 Kotlin files with dedicated IMMEDIATE_LOCAL_WORK_NAME chain and QuickAdd isSaving guard', () => {
    const req = createRequire(import.meta.url);
    const plugin = req('../plugins/withStarHelmWidget.js') as {
      writeAndroidWidgetFiles: (root: string) => void;
    };
    const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'sh-w37-widget-'));
    try {
      plugin.writeAndroidWidgetFiles(tmp);
      const ktDir = path.join(tmp, 'app', 'src', 'main', 'java', 'dev', 'starhelm', 'mobile', 'widget');
      const files = fs.readdirSync(ktDir).filter(f => f.endsWith('.kt')).sort();
      assert.equal(files.length, 22, 'generated .kt file count must remain exactly 22');

      const workerKt = fs.readFileSync(path.join(ktDir, 'StarHelmWidgetSyncWorker.kt'), 'utf8');
      assert.ok(
        workerKt.includes('private const val IMMEDIATE_LOCAL_WORK_NAME = "starhelm_widget_sync_now_local"'),
        'missing IMMEDIATE_LOCAL_WORK_NAME constant',
      );
      assert.ok(workerKt.includes('internal val workerExecLock = Any()'), 'workerExecLock must remain for mutual exclusion');

      // Both triggerImmediate and enqueueFollowup must route !requireNetwork to IMMEDIATE_LOCAL_WORK_NAME
      const triggerIdx = workerKt.indexOf('fun triggerImmediate(');
      const followupIdx = workerKt.indexOf('internal fun enqueueFollowup(');
      const workerClassIdx = workerKt.indexOf('class StarHelmWidgetSyncWorker(');
      assert.ok(triggerIdx > 0 && followupIdx > triggerIdx && workerClassIdx > followupIdx);

      const triggerBody = workerKt.slice(triggerIdx, followupIdx);
      const followupBody = workerKt.slice(followupIdx, workerClassIdx);

      assert.ok(
        triggerBody.includes('val workName = if (requireNetwork) IMMEDIATE_WORK_NAME else IMMEDIATE_LOCAL_WORK_NAME'),
        'triggerImmediate must route !requireNetwork to IMMEDIATE_LOCAL_WORK_NAME',
      );
      assert.ok(
        triggerBody.includes('enqueueUniqueWork(\n                workName,') ||
          triggerBody.includes('enqueueUniqueWork(\r\n                workName,'),
        'triggerImmediate must enqueue onto workName',
      );
      assert.ok(
        followupBody.includes('val workName = if (requireNetwork) IMMEDIATE_WORK_NAME else IMMEDIATE_LOCAL_WORK_NAME'),
        'enqueueFollowup must route !requireNetwork to IMMEDIATE_LOCAL_WORK_NAME',
      );
      assert.ok(
        followupBody.includes('enqueueUniqueWork(\n                workName,') ||
          followupBody.includes('enqueueUniqueWork(\r\n                workName,'),
        'enqueueFollowup must enqueue onto workName',
      );
      assert.ok(
        followupBody.includes('isWorkerRunning.get()') && followupBody.includes('ExistingWorkPolicy.KEEP'),
        'enqueueFollowup must use ExistingWorkPolicy.KEEP when worker is already running for local refresh',
      );

      // W37-9: QuickAdd double-tap guard
      const quickAddKt = fs.readFileSync(path.join(ktDir, 'StarHelmWidgetQuickAddActivity.kt'), 'utf8');
      assert.ok(quickAddKt.includes('private var isSaving = false'), 'QuickAdd missing isSaving field');
      const doSaveIdx = quickAddKt.indexOf('fun doSaveTask(dispatchAfter: Boolean)');
      assert.ok(doSaveIdx > 0, 'QuickAdd missing doSaveTask');
      const doSaveBody = quickAddKt.slice(doSaveIdx, doSaveIdx + 1600);
      const guardIdx = doSaveBody.indexOf('if (isSaving) return');
      const setSavingIdx = doSaveBody.indexOf('isSaving = true');
      const disableSaveIdx = doSaveBody.indexOf('saveBtn.isEnabled = false');
      const disableDispatchIdx = doSaveBody.indexOf('dispatchBtn?.isEnabled = false');
      const addOfflineIdx = doSaveBody.indexOf('StarHelmWidgetStore.addTaskOffline(');

      assert.ok(guardIdx > 0, 'doSaveTask must start with if (isSaving) return');
      assert.ok(setSavingIdx > guardIdx, 'isSaving = true must follow guard');
      assert.ok(disableSaveIdx > setSavingIdx, 'saveBtn.isEnabled = false must be set before saving');
      assert.ok(disableDispatchIdx > setSavingIdx, 'dispatchBtn?.isEnabled = false must be set before saving');
      assert.ok(
        addOfflineIdx > disableSaveIdx && addOfflineIdx > disableDispatchIdx,
        'isSaving + button disabling must happen BEFORE StarHelmWidgetStore.addTaskOffline',
      );
    } finally {
      fs.rmSync(tmp, { recursive: true, force: true });
    }
  });
});
