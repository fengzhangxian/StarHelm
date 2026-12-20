import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { performance } from 'node:perf_hooks';
import { describe, it } from 'node:test';
import { createRequire } from 'node:module';
import {
  createHostCacheStore,
  KEY_CACHE_SLICE_PREFIX,
  type HostLocalCache,
} from '../src/storage/hostCacheStore.ts';
import {
  enqueuePendingOutboxToKV,
  loadPendingOutboxFromKV,
  removePendingOutboxFromKV,
  withStorageKeyLock,
  type SimpleKVStorage,
} from '../src/storage/spaceStore.ts';
import {
  computeTableColumnWidths,
  parseInlineTokens,
  parseMarkdownBlocks,
  segmentTerminalOutput,
  stripMarkdownPreview,
} from '../src/utils/markdownParser.ts';
import { getCalendarDayMeta } from '../src/utils/lunar.ts';
import {
  OfflineMailboxClient,
  compactSyncOps,
  deriveEpochSubkeys,
  encryptSyncObject,
  type MailboxSnapshotCursorCache,
  type MobileOfflineOpRecord,
  type OpChunkEnvelope,
} from '../src/transport/mailboxSync.ts';
import { encodeB64Url, generateEd25519Keypair, randomBytes, utf8ToBytes } from '../src/crypto/e2ee.ts';
import type { MobileBootstrapData, MobileTaskSummary, OfflineMailboxConfig } from '../src/types.ts';

function createDelayedKV(initial?: Record<string, string>, delayMs = 2): {
  kv: SimpleKVStorage;
  map: Map<string, string>;
  stats: { gets: number; sets: number };
} {
  const map = new Map<string, string>(Object.entries(initial || {}));
  const stats = { gets: 0, sets: 0 };
  const tick = () => new Promise<void>(resolve => setTimeout(resolve, delayMs));
  const kv: SimpleKVStorage = {
    async getItem(key: string) {
      stats.gets++;
      await tick();
      return map.has(key) ? map.get(key)! : null;
    },
    async setItem(key: string, value: string) {
      stats.sets++;
      await tick();
      map.set(key, value);
    },
    async removeItem(key: string) {
      await tick();
      map.delete(key);
    },
  };
  return { kv, map, stats };
}

describe('Wave 3 P0 #1 & Perf #5: hostCache hydration & reference short-circuit', () => {
  it('merges pre-hydrated partial writes on top of disk slices instead of poisoning cache', async () => {
    const hostId = 'host_wave3_p01';
    const diskBootstrap: MobileBootstrapData = {
      hostId,
      hostName: 'Workstation',
      stations: [{ id: 'st1', name: 'Claude', ready: true }],
      repos: [],
      codeReviewEnabled: false,
      serverTimeMs: 1000,
    };
    const diskTasks: MobileTaskSummary[] = [
      { id: 't_old', title: 'Old Disk Task', status: 'inbox', source: 'local', priority: 0, updatedAt: '', createdAt: '' },
    ];
    const diskCodeReviews = [{ id: 'cr_1', title: 'PR #1', status: 'done' }];

    const { kv, stats } = createDelayedKV({
      [`${KEY_CACHE_SLICE_PREFIX}${hostId}_meta`]: JSON.stringify({ savedAt: 1000 }),
      [`${KEY_CACHE_SLICE_PREFIX}${hostId}_bootstrap`]: JSON.stringify(diskBootstrap),
      [`${KEY_CACHE_SLICE_PREFIX}${hostId}_tasks`]: JSON.stringify(diskTasks),
      [`${KEY_CACHE_SLICE_PREFIX}${hostId}_codeReviews`]: JSON.stringify(diskCodeReviews),
    });

    const store = createHostCacheStore(kv);

    // Partial write BEFORE loadHostCache runs (previously poisoned hostCacheMem!)
    const freshTasks: MobileTaskSummary[] = [
      { id: 't_new', title: 'Newer Partial Write Task', status: 'running', source: 'local', priority: 3, updatedAt: '', createdAt: '' },
    ];
    await store.saveHostCache(hostId, { tasks: freshTasks });

    // Now loadHostCache MUST still read disk slices, preserve bootstrap/codeReviews, AND keep newer tasks!
    const loaded = await store.loadHostCache(hostId);
    assert.ok(loaded, 'expected merged HostLocalCache');
    assert.equal(loaded.bootstrap?.hostName, 'Workstation', 'disk bootstrap slice must NOT be dropped');
    assert.equal(loaded.codeReviews?.length, 1, 'disk codeReviews slice must NOT be dropped');
    assert.equal(loaded.tasks?.[0]?.id, 't_new', 'newer in-memory tasks patch must win over stale disk slice');

    // Subsequent loadHostCache MUST short-circuit from hydrated memory (0 extra KV gets)
    const getsBefore = stats.gets;
    const loadedAgain = await store.loadHostCache(hostId);
    assert.equal(stats.gets, getsBefore, 'hydrated loadHostCache must hit memory with 0 disk reads');
    assert.equal(loadedAgain, loaded);

    // Perf #5: saving the exact same slice reference short-circuits before JSON.stringify / KV writes
    const setsBefore = stats.sets;
    await store.saveHostCache(hostId, { tasks: freshTasks });
    assert.equal(stats.sets, setsBefore, 'reference-equal slice must skip KV write');

    // clearHostCache resets hydration so next loadHostCache reads disk again
    store.clearHostCache(hostId);
    const getsAfterClear = stats.gets;
    const reloaded = await store.loadHostCache(hostId);
    assert.ok(stats.gets > getsAfterClear, 'clearHostCache must clear hydrated flag');
    assert.equal(reloaded?.bootstrap?.hostName, 'Workstation');
    assert.equal(reloaded?.tasks?.[0]?.id, 't_new');
  });
});

describe('Wave 3 P0 #3: withStorageKeyLock concurrency safety', () => {
  it('serializes 20 concurrent enqueuePendingOutboxToKV + interleaved removes with zero lost updates', async () => {
    const { kv } = createDelayedKV({}, 3);

    const enqueues = Array.from({ length: 20 }, (_, i) =>
      enqueuePendingOutboxToKV(kv, {
        clientRequestId: `req_${i}`,
        action: 'mobile.createTask',
        payload: { title: `Concurrent Task ${i}` },
      }),
    );
    await Promise.all(enqueues);

    const afterEnqueue = await loadPendingOutboxFromKV(kv);
    assert.equal(afterEnqueue.length, 20, 'all 20 concurrent enqueues must be persisted without lost updates');

    // Concurrently remove even-numbered entries while enqueuing 5 more
    await Promise.all([
      ...Array.from({ length: 10 }, (_, k) => removePendingOutboxFromKV(kv, `req_${k * 2}`)),
      ...Array.from({ length: 5 }, (_, k) =>
        enqueuePendingOutboxToKV(kv, {
          clientRequestId: `req_extra_${k}`,
          action: 'mobile.closeTask',
          payload: { taskId: `t_${k}` },
        }),
      ),
    ]);

    const finalList = await loadPendingOutboxFromKV(kv);
    assert.equal(finalList.length, 15, 'expected 10 odd + 5 extra = 15 items after concurrent RMW');
    const ids = new Set(finalList.map(x => x.clientRequestId));
    for (let i = 0; i < 20; i++) {
      if (i % 2 === 1) assert.ok(ids.has(`req_${i}`), `missing odd item req_${i}`);
      else assert.ok(!ids.has(`req_${i}`), `even item req_${i} should be removed`);
    }
    for (let k = 0; k < 5; k++) {
      assert.ok(ids.has(`req_extra_${k}`), `missing extra item req_extra_${k}`);
    }
  });

  it('recovers cleanly when a locked task throws so subsequent callers on the same key proceed', async () => {
    const order: string[] = [];
    const p1 = withStorageKeyLock('test_err_key', async () => {
      order.push('p1');
      throw new Error('boom');
    });
    const p2 = withStorageKeyLock('test_err_key', async () => {
      order.push('p2');
      return 42;
    });
    await assert.rejects(p1, /boom/);
    assert.equal(await p2, 42);
    assert.deepEqual(order, ['p1', 'p2']);
  });
});

describe('Wave 3 Perf #1: Markdown & Terminal Parser sticky-regex parity + LRU benchmarks', () => {
  it('parseInlineTokens sticky-regex matches all token forms identically and caches repeated parses', () => {
    const complex =
      '检查 **粗体 `internal/app/service.go:42`**，__下划线粗体__，*斜体*，~~删除线~~，' +
      'https://example.com/docs/v2 ，D:\\mywork\\report.html ，/Users/dev/shot.png ，' +
      'src/storage/store.ts:120 ，[文件] spec.md fileId: fid_777 ，[图片] mediaId: mid_888 ，@alice';

    const t1 = parseInlineTokens(complex);
    const t2 = parseInlineTokens(complex);
    assert.strictEqual(t1, t2, 'repeated depth=0 parseInlineTokens must hit LRU cache');

    assert.ok(t1.some(t => t.type === 'bold'));
    assert.ok(t1.some(t => t.type === 'italic'));
    assert.ok(t1.some(t => t.type === 'strike'));
    assert.ok(t1.some(t => t.type === 'link' && t.href === 'https://example.com/docs/v2'));
    assert.ok(t1.some(t => t.type === 'file' && t.path === 'D:\\mywork\\report.html' && t.isHtml));
    assert.ok(t1.some(t => t.type === 'image' && t.target === '/Users/dev/shot.png'));
    assert.ok(t1.some(t => t.type === 'file' && t.path === 'src/storage/store.ts' && t.line === '120'));
    assert.ok(t1.some(t => t.type === 'file' && t.path === 'dingtalk-file://fileId:fid_777'));
    assert.ok(t1.some(t => t.type === 'image' && t.target === 'dingtalk-media://mid_888'));
    assert.ok(t1.some(t => t.type === 'mention' && t.text === '@alice'));

    // Benchmark repeated LRU calls (500x)
    const longInline = `${complex} `.repeat(25);
    parseInlineTokens(longInline); // warm cache
    const t0 = performance.now();
    for (let i = 0; i < 500; i++) {
      parseInlineTokens(longInline);
    }
    const inlineCachedMs = performance.now() - t0;

    const mdSample = [
      '# Sprint 42 Architecture Review',
      '',
      complex,
      '',
      '| Service | Status | Notes |',
      '| --- | --- | --- |',
      '| gateway | **OK** | `cmd/main.go:10` |',
      '',
      '```go',
      'func Run() error { return nil }',
      '```',
    ].join('\n');

    const blocks1 = parseMarkdownBlocks(mdSample);
    const blocks2 = parseMarkdownBlocks(mdSample);
    assert.strictEqual(blocks1, blocks2, 'parseMarkdownBlocks must hit LRU cache');

    const tbl = blocks1.find(b => b.type === 'table');
    assert.ok(tbl && tbl.type === 'table');
    const w1 = computeTableColumnWidths(tbl.headers, tbl.rows, 100);
    const w2 = computeTableColumnWidths(tbl.headers, tbl.rows, 100);
    assert.strictEqual(w1, w2, 'computeTableColumnWidths must return WeakMap-memoized widths');

    stripMarkdownPreview(mdSample); // warm cache
    const ts0 = performance.now();
    for (let i = 0; i < 5000; i++) {
      stripMarkdownPreview(mdSample);
    }
    const stripCachedMs = performance.now() - ts0;

    const termSample = Array.from({ length: 120 }, (_, i) =>
      i % 5 === 0 ? '● Read src/app.ts' : `Line ${i} output with **bold** text`,
    ).join('\n');
    const seg1 = segmentTerminalOutput(termSample);
    const seg2 = segmentTerminalOutput(termSample);
    assert.strictEqual(seg1, seg2, 'segmentTerminalOutput must hit LRU cache');

    console.log(
      `[Wave3Bench] parseInlineTokens(500x cached): ${inlineCachedMs.toFixed(2)}ms | stripMarkdownPreview(5000x cached): ${stripCachedMs.toFixed(2)}ms`,
    );
    assert.ok(inlineCachedMs < 20, `cached parseInlineTokens too slow: ${inlineCachedMs.toFixed(2)}ms`);
    assert.ok(stripCachedMs < 30, `cached stripMarkdownPreview too slow: ${stripCachedMs.toFixed(2)}ms`);
  });
});

describe('Wave 3 Perf #5: Mailbox cursor cache skips redundant onCacheUpdate & double compaction', () => {
  it('skips onCacheUpdate when canReuseCache && opDownloads.length === 0 and short-circuits compactSyncOps', async () => {
    const kp = generateEd25519Keypair();
    const epochKey = randomBytes(32);
    const cfg: OfflineMailboxConfig = {
      enabled: true,
      spaceId: 'sp_wave3',
      epoch: 1,
      mailboxKind: 'relay',
      baseUrl: 'https://relay.example.com',
      epochKeyB64: encodeB64Url(epochKey),
      mobileDeviceId: 'mob_1',
    };
    const subkeys = deriveEpochSubkeys(epochKey, cfg.spaceId, cfg.epoch);
    const snapMs = Date.UTC(2026, 11, 20, 9, 0, 0);
    const hexMs = snapMs.toString(16).padStart(16, '0');
    const snapKey = `hosts/hostA/snapshots/snap_${hexMs}_000001.enc`;
    const env: OpChunkEnvelope = {
      protocolMajor: 1,
      protocolMinor: 0,
      kind: 'snapshot',
      spaceId: cfg.spaceId,
      epoch: cfg.epoch,
      hostId: 'hostA',
      createdAt: new Date(snapMs).toISOString(),
      ops: [
        {
          opId: 'op1',
          hlc: `${hexMs}-0001-hostA`,
          hostId: 'hostA',
          entityType: 'task',
          entityKey: 'local:t1',
          field: 'title',
          opKind: 'set',
          valueJson: JSON.stringify('Task 1'),
          createdAt: new Date(snapMs).toISOString(),
        },
        {
          opId: 'op2',
          hlc: `${(snapMs + 50).toString(16).padStart(16, '0')}-0001-hostA`,
          hostId: 'hostA',
          entityType: 'task',
          entityKey: 'local:t1',
          field: 'title',
          opKind: 'set',
          valueJson: JSON.stringify('Task 1 Updated'),
          createdAt: new Date(snapMs + 50).toISOString(),
        },
      ],
    };
    const enc = encryptSyncObject(subkeys.opsKey, cfg.spaceId, cfg.epoch, 'hostA', snapKey, utf8ToBytes(JSON.stringify(env)));

    const fakeFetch: typeof fetch = (async (input: string | URL | Request) => {
      const u = new URL(String(input));
      if (u.pathname.endsWith('/objects')) {
        return new Response(JSON.stringify({ objects: [{ key: snapKey, size: enc.byteLength }] }), { status: 200 });
      }
      return new Response(enc, { status: 200 });
    }) as typeof fetch;

    const client = new OfflineMailboxClient({ config: cfg, devicePriv: kp.priv, devicePub: kp.pub, fetchImpl: fakeFetch });
    let cacheUpdates = 0;
    let savedCache: MailboxSnapshotCursorCache | null = null;
    await client.fetchSnapshotTasks({
      onCacheUpdate: c => {
        cacheUpdates++;
        savedCache = c;
      },
    });
    assert.equal(cacheUpdates, 1);
    assert.ok(savedCache);

    // Second fetch with unchanged snapshot and 0 new ops must NOT invoke onCacheUpdate!
    await client.fetchSnapshotTasks({
      cache: savedCache,
      onCacheUpdate: () => {
        cacheUpdates++;
      },
    });
    assert.equal(cacheUpdates, 1, 'unchanged cursor cache must skip onCacheUpdate');

    // compactSyncOps WeakSet fast-path returns the exact same array reference on second call
    const compacted1 = compactSyncOps(env.ops);
    const compacted2 = compactSyncOps(compacted1);
    assert.strictEqual(compacted1, compacted2, 'already-compacted ops array must short-circuit in O(1)');
  });
});

describe('Wave 3 Perf #6: O(1) Lunar prefix-sum + daysFromCivil parity & benchmark', () => {
  it('matches 2025-2028 Chinese New Year & Eve dates exactly and runs fast across 3650 days', () => {
    // 2025 CNY: 2025-01-29 (Eve: 2025-01-28, 2024 腊月廿九)
    assert.equal(getCalendarDayMeta(new Date(2025, 0, 28), '2025-01-28').label, '除夕');
    assert.equal(getCalendarDayMeta(new Date(2025, 0, 29), '2025-01-29').label, '春节');

    // 2026 CNY: 2026-02-17 (Eve: 2026-02-16)
    assert.equal(getCalendarDayMeta(new Date(2026, 1, 16), '2026-02-16').label, '除夕');
    assert.equal(getCalendarDayMeta(new Date(2026, 1, 17), '2026-02-17').label, '春节');

    // 2027 CNY: 2027-02-06 (Eve: 2027-02-05)
    assert.equal(getCalendarDayMeta(new Date(2027, 1, 5), '2027-02-05').label, '除夕');
    assert.equal(getCalendarDayMeta(new Date(2027, 1, 6), '2027-02-06').label, '春节');

    // 2028 CNY: 2028-01-26 (Eve: 2028-01-25)
    assert.equal(getCalendarDayMeta(new Date(2028, 0, 25), '2028-01-25').label, '除夕');
    assert.equal(getCalendarDayMeta(new Date(2028, 0, 26), '2028-01-26').label, '春节');

    // Sweep 3650 distinct days (10 years) to exercise O(1) prefix-sum & true LRU eviction
    const dates: Date[] = [];
    const start = new Date(2020, 0, 1, 12, 0, 0);
    for (let i = 0; i < 3650; i++) {
      dates.push(new Date(start.getTime() + i * 86400000));
    }
    const t0 = performance.now();
    for (let i = 0; i < dates.length; i++) {
      const m = getCalendarDayMeta(dates[i]);
      assert.ok(m.lunarFull.length > 0);
    }
    const sweepMs = performance.now() - t0;

    // Hot month repeated access (42 calendar cells x 200 renders) stays cached in LRU
    const monthCells = dates.slice(3650 - 42);
    const tHot0 = performance.now();
    for (let r = 0; r < 200; r++) {
      for (let i = 0; i < monthCells.length; i++) {
        getCalendarDayMeta(monthCells[i]);
      }
    }
    const hotMs = performance.now() - tHot0;

    console.log(
      `[Wave3Bench] getCalendarDayMeta(3650 uncached days): ${sweepMs.toFixed(2)}ms | 200x42 hot calendar grid: ${hotMs.toFixed(2)}ms`,
    );
    assert.ok(sweepMs < 150, `lunar 10-year sweep too slow: ${sweepMs.toFixed(2)}ms`);
    assert.ok(hotMs < 30, `lunar hot grid too slow: ${hotMs.toFixed(2)}ms`);
  });
});

describe('Wave 3 P0 #5 / P1 #12 / P2 #14 #16 / Perf #6 #7: Android Widget Kotlin template invariants', () => {
  it('generates hardened & optimized Kotlin widget classes passing all Wave 3 invariants', () => {
    const req = createRequire(import.meta.url);
    const withStarHelmWidget = req('../plugins/withStarHelmWidget.js');
    const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'starhelm-widget-w3-'));
    try {
      const cfg: Record<string, unknown> = {
        name: 'StarHelm',
        slug: 'starhelm',
        mods: {
          android: {
            dangerous: async (c: Record<string, unknown>) => c,
            manifest: async (c: Record<string, unknown>) => c,
            appBuildGradle: async (c: Record<string, unknown>) => c,
            strings: async (c: Record<string, unknown>) => c,
          },
        },
      };
      const modified = withStarHelmWidget(cfg) as {
        mods: { android: { dangerous: (c: Record<string, unknown>) => Promise<Record<string, unknown>> } };
      };
      const androidRoot = path.join(tmp, 'android');
      fs.mkdirSync(path.join(androidRoot, 'app', 'src', 'main', 'res', 'values'), { recursive: true });
      modified.mods.android.dangerous({
        modRequest: { platformProjectRoot: androidRoot },
        modResults: {},
      });

      const ktDir = path.join(androidRoot, 'app', 'src', 'main', 'java', 'dev', 'starhelm', 'mobile', 'widget');
      const mdKt = fs.readFileSync(path.join(ktDir, 'StarHelmMarkdownRenderer.kt'), 'utf8');
      const imgViewerKt = fs.readFileSync(path.join(ktDir, 'StarHelmWidgetImageViewerActivity.kt'), 'utf8');
      const detailKt = fs.readFileSync(path.join(ktDir, 'StarHelmWidgetTaskDetailActivity.kt'), 'utf8');
      const workerKt = fs.readFileSync(path.join(ktDir, 'StarHelmWidgetSyncWorker.kt'), 'utf8');
      const storeKt = fs.readFileSync(path.join(ktDir, 'StarHelmWidgetStore.kt'), 'utf8');
      const lunarKt = fs.readFileSync(path.join(ktDir, 'StarHelmLunar.kt'), 'utf8');
      const calProvKt = fs.readFileSync(path.join(ktDir, 'StarHelmCalendarWidgetProvider.kt'), 'utf8');
      const actionKt = fs.readFileSync(path.join(ktDir, 'StarHelmWidgetActionActivity.kt'), 'utf8');
      const calPopupKt = fs.readFileSync(path.join(ktDir, 'StarHelmWidgetCalendarPopupActivity.kt'), 'utf8');
      const searchKt = fs.readFileSync(path.join(ktDir, 'StarHelmWidgetSearchActivity.kt'), 'utf8');

      // P0 #5: LruCache byte-weighted + bounded 12MB network read
      assert.ok(mdKt.includes('LruCache<String, Bitmap>(16 * 1024)'), 'expected 16MB LruCache');
      assert.ok(mdKt.includes('value.allocationByteCount / 1024'), 'expected KB-weighted sizeOf');
      assert.ok(mdKt.includes('readStreamBounded(stream, MAX_IMAGE_DOWNLOAD_BYTES)'), 'expected bounded stream read');
      assert.ok(!mdKt.includes('stream.readBytes()'), 'unbounded stream.readBytes() must be removed');

      // P1 #12: async bitmap UI guards & velocityTracker cleanup
      assert.ok(mdKt.includes('hostActivity.isFinishing || hostActivity.isDestroyed'), 'expected activity guard in markdown image callback');
      assert.ok(mdKt.includes('iv.isAttachedToWindow'), 'expected attachment guard in markdown image callback');
      assert.ok(imgViewerKt.includes('if (isFinishing || isDestroyed) return@loadBitmapAsync'), 'expected lifecycle guard in ImageViewer');
      assert.ok(
        detailKt.includes('override fun onDestroy() {\n        velocityTracker?.recycle()\n        velocityTracker = null'),
        'expected velocityTracker.recycle() in onDestroy',
      );

      // Perf #7: detail panels toggle in-place without calling bindCurrentTask()
      assert.ok(detailKt.includes('prioCardRef?.visibility'), 'priority card must toggle in place');
      assert.ok(detailKt.includes('stationPickerRef?.visibility'), 'station picker must toggle in place');
      assert.ok(detailKt.includes('schedScrollRef?.visibility'), 'schedule bar must toggle in place');

      // P1 #12: SyncWorker listener cleanup in finally & requireNetwork preserved
      assert.ok(workerKt.includes('listenerCleanupRef.getAndSet(null)'), 'ReactInstanceEventListener must be removed in finally');
      assert.ok(
        workerKt.includes('internal fun enqueueFollowup(context: Context, reason: String, requireNetwork: Boolean = true)'),
        'enqueueFollowup must preserve requireNetwork',
      );
      assert.ok(
        workerKt.includes('if (requireNetwork) NetworkType.CONNECTED else NetworkType.NOT_REQUIRED'),
        'enqueueFollowup must apply requireNetwork constraint',
      );

      // P1 #12 & P2 #14 & Perf #7: Store midnight rollover + sk: pendingDone + .apply() + cfg parameter
      assert.ok(storeKt.includes('existing.snapshotTodayYmd == todayYmd'), 'cachedSnapshot must invalidate on midnight rollover');
      assert.ok(storeKt.includes('recomputeDateFlags'), 'date flags must recompute dynamically after midnight');
      assert.ok(storeKt.includes('pendingDone.contains("sk:$sk")'), 'pendingDone must check sk:$sk');
      assert.ok(!storeKt.includes('KEY_RECENT_COMPLETED, pruned.toString()).commit()'), 'sync .commit() must be replaced with .apply()');
      assert.ok(storeKt.includes('cfg: WidgetAppearanceConfig = getConfig(context)'), 'RemoteViews builders must accept preloaded WidgetAppearanceConfig');

      // Perf #6: Kotlin StarHelmLunar O(1) prefix-sum + daysFromCivil (zero Calendar.getInstance in readLunarParts/getDayInfo)
      assert.ok(lunarKt.includes('private fun daysFromCivil(y: Int, m: Int, d: Int): Int'), 'expected daysFromCivil');
      assert.ok(lunarKt.includes('LUNAR_YEAR_CUMULATIVE'), 'expected 202-entry prefix sum');
      assert.ok(lunarKt.includes('dayOffset / 365.2422'), 'expected O(1) lunar year estimate');
      const lunarCoreSection = lunarKt.slice(lunarKt.indexOf('private fun daysFromCivil'));
      assert.ok(!lunarCoreSection.includes('Calendar.getInstance('), 'Calendar allocation must be removed from lunar date conversion & getDayInfo');

      // P1 #12: Calendar provider notifies adapter on < Android S
      assert.ok(
        calProvKt.includes('appWidgetManager.notifyAppWidgetViewDataChanged(appWidgetIds, R.id.cal_agenda_list)'),
        'Calendar onUpdate must notify agenda adapter on < Android S',
      );

      // Perf #7: ActionActivity offloads offline write + widget update to background executor after finish()
      assert.ok(actionKt.includes('Executors.newSingleThreadExecutor()'), 'expected single-thread executor in ActionActivity');
      assert.ok(actionKt.includes('actionExecutor.execute'), 'expected background execution in ActionActivity');

      // P2 #16 & Perf #7: CalendarPopup avoids duplicate launch render, pre-buckets tasks, updates selected day in place
      assert.ok(calPopupKt.includes('skipNextOnResumeRender'), 'expected duplicate launch render guard');
      assert.ok(calPopupKt.includes('val tasksByDate = HashMap<String, MutableList<WidgetTaskItem>>()'), 'expected pre-bucketed calendar tasks');
      assert.ok(calPopupKt.includes('updateSelectedDayInPlace'), 'expected in-place selected-day update');

      // Perf #7: SearchActivity precomputes lowercase haystacks
      assert.ok(searchKt.includes('cachedSearchHaystacks'), 'expected precomputed lowercase search haystacks');
    } finally {
      fs.rmSync(tmp, { recursive: true, force: true });
    }
  });
});
