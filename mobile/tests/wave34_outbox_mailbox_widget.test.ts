import assert from 'node:assert/strict';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import os from 'node:os';
import path from 'node:path';
import { describe, it } from 'node:test';
import { encodeB64Url, generateEd25519Keypair, randomBytes } from '../src/crypto/e2ee.ts';
import {
  enqueuePendingOutboxToKV,
  loadPendingOutboxFromKV,
  removePendingOutboxFromKV,
  type SimpleKVStorage,
} from '../src/storage/spaceStore.ts';
import { OfflineMailboxClient } from '../src/transport/mailboxSync.ts';
import { drainPendingOutbox, type OutboxRpcClient } from '../src/transport/spaceRouter.ts';
import type { OfflineMailboxConfig } from '../src/types.ts';

const require = createRequire(import.meta.url);

function createMemoryKV(): SimpleKVStorage {
  const map = new Map<string, string>();
  return {
    async getItem(k: string) {
      return map.has(k) ? map.get(k)! : null;
    },
    async setItem(k: string, v: string) {
      map.set(k, v);
    },
    async removeItem(k: string) {
      map.delete(k);
    },
  };
}

describe('W34-D1: Preserve offline outbox dispatchAfter when no default station is ready yet', () => {
  it('defers dispatchAfter createTask to retryable :dispatch follow-up, holds while station is empty, and dispatches once station arrives', async () => {
    const kv = createMemoryKV();
    await enqueuePendingOutboxToKV(kv, {
      clientRequestId: 'req-create-1',
      action: 'mobile.createTask',
      spaceId: 'space-w34',
      createdAt: 1000,
      payload: {
        title: 'Offline AI task',
        dispatchAfter: true,
        targetHostId: 'host-peer-a',
      },
    });
    // Add a dependent comment on the same offline syncKey to ensure ordering is preserved
    await enqueuePendingOutboxToKV(kv, {
      clientRequestId: 'req-comment-1',
      action: 'mobile.addComment',
      syncKey: 'local:mob_req-create-1',
      spaceId: 'space-w34',
      createdAt: 1001,
      payload: {
        syncKey: 'local:mob_req-create-1',
        content: 'follow-up note',
      },
    });

    const rpcCalls: Array<{ action: string; payload?: Record<string, unknown>; clientRequestId?: string }> = [];
    const client: OutboxRpcClient = {
      async call<T = unknown>(
        action: string,
        payload?: Record<string, unknown>,
        opts?: { idempotent?: boolean; clientRequestId?: string; timeoutMs?: number },
      ): Promise<T> {
        rpcCalls.push({ action, payload: payload ? { ...payload } : undefined, clientRequestId: opts?.clientRequestId });
        if (action === 'mobile.createTask') {
          return {
            task: { id: 'task-server-99', syncKey: 'local:mob_req-create-1' },
          } as T;
        }
        return {} as T;
      },
    };

    // Pass 1: defaultStationId is undefined -> createTask succeeds, :dispatch is enqueued, createTask removed,
    // dependent comment stays blocked in this pass.
    const r1 = await drainPendingOutbox(client, {
      spaceId: 'space-w34',
      defaultStationId: undefined,
      load: () => loadPendingOutboxFromKV(kv),
      remove: id => removePendingOutboxFromKV(kv, id),
      enqueue: item => enqueuePendingOutboxToKV(kv, item),
    });

    assert.equal(r1.drained, 0);
    assert.equal(r1.failed, 2); // deferred :dispatch + blocked dependent comment
    assert.equal(r1.remaining, 2);
    assert.equal(rpcCalls.length, 1, 'must only invoke mobile.createTask when no station is ready');
    assert.equal(rpcCalls[0].action, 'mobile.createTask');
    assert.equal('dispatchAfter' in (rpcCalls[0].payload || {}), false);
    assert.equal('stationId' in (rpcCalls[0].payload || {}), false);

    const afterPass1 = await loadPendingOutboxFromKV(kv);
    assert.equal(
      afterPass1.some(i => i.clientRequestId === 'req-create-1'),
      false,
      'completed createTask must be removed once :dispatch follow-up is persisted',
    );
    const queuedDispatch = afterPass1.find(i => i.clientRequestId === 'req-create-1:dispatch');
    assert.ok(queuedDispatch, 'retryable mobile.dispatchTask follow-up must be enqueued');
    assert.equal(queuedDispatch.action, 'mobile.dispatchTask');
    assert.equal(queuedDispatch.payload.taskId, 'task-server-99');
    assert.equal(queuedDispatch.payload.syncKey, 'local:mob_req-create-1');
    assert.equal(queuedDispatch.payload.targetHostId, 'host-peer-a');
    assert.equal('stationId' in queuedDispatch.payload, false, 'empty stationId must be omitted');

    // Pass 2: defaultStationId is STILL undefined -> :dispatch must NOT fire an invalid empty-station RPC
    rpcCalls.length = 0;
    const r2 = await drainPendingOutbox(client, {
      spaceId: 'space-w34',
      defaultStationId: undefined,
      load: () => loadPendingOutboxFromKV(kv),
      remove: id => removePendingOutboxFromKV(kv, id),
      enqueue: item => enqueuePendingOutboxToKV(kv, item),
    });

    assert.equal(r2.drained, 0);
    assert.equal(r2.failed, 2);
    assert.equal(r2.remaining, 2);
    assert.equal(rpcCalls.length, 0, 'must NOT fire any RPC while defaultStationId is still empty');

    // Pass 2b: whitespace-only defaultStationId must also defer cleanly without sending an invalid RPC
    const r2b = await drainPendingOutbox(client, {
      spaceId: 'space-w34',
      defaultStationId: '   ',
      load: () => loadPendingOutboxFromKV(kv),
      remove: id => removePendingOutboxFromKV(kv, id),
      enqueue: item => enqueuePendingOutboxToKV(kv, item),
    });
    assert.equal(r2b.drained, 0);
    assert.equal(r2b.remaining, 2);
    assert.equal(rpcCalls.length, 0, 'whitespace-only defaultStationId must not trigger RPC');

    // Pass 3: defaultStationId becomes 'claude' -> injects stationId, fires mobile.dispatchTask once, removes cleanly
    // Remove the extra comment first or verify both drain cleanly; here comment was queued before :dispatch (createdAt 1001 < Date.now()),
    // so both drain and mobile.dispatchTask receives stationId: 'claude'.
    const r3 = await drainPendingOutbox(client, {
      spaceId: 'space-w34',
      defaultStationId: 'claude',
      load: () => loadPendingOutboxFromKV(kv),
      remove: id => removePendingOutboxFromKV(kv, id),
      enqueue: item => enqueuePendingOutboxToKV(kv, item),
    });

    assert.equal(r3.drained, 2);
    assert.equal(r3.failed, 0);
    assert.equal(r3.remaining, 0);
    const dispatchCalls = rpcCalls.filter(c => c.action === 'mobile.dispatchTask');
    assert.equal(dispatchCalls.length, 1, 'mobile.dispatchTask must fire exactly once');
    assert.equal(dispatchCalls[0].clientRequestId, 'req-create-1:dispatch');
    assert.equal(dispatchCalls[0].payload?.taskId, 'task-server-99');
    assert.equal(dispatchCalls[0].payload?.syncKey, 'local:mob_req-create-1');
    assert.equal(dispatchCalls[0].payload?.stationId, 'claude');
    assert.equal(dispatchCalls[0].payload?.targetHostId, 'host-peer-a');
    assert.equal((await loadPendingOutboxFromKV(kv)).length, 0);
  });

  it('keeps createTask retryable instead of silently dropping dispatchAfter when opts.enqueue is absent', async () => {
    const kv = createMemoryKV();
    await enqueuePendingOutboxToKV(kv, {
      clientRequestId: 'req-create-no-enq',
      action: 'mobile.createTask',
      spaceId: 'space-w34-no-enq',
      createdAt: 2000,
      payload: {
        title: 'Need dispatch without enqueue hook',
        dispatchAfter: true,
      },
    });

    const client: OutboxRpcClient = {
      async call<T = unknown>(): Promise<T> {
        return { task: { id: 'task-no-enq', syncKey: 'local:mob_req-create-no-enq' } } as T;
      },
    };

    const res = await drainPendingOutbox(client, {
      spaceId: 'space-w34-no-enq',
      defaultStationId: undefined,
      load: () => loadPendingOutboxFromKV(kv),
      remove: id => removePendingOutboxFromKV(kv, id),
      // enqueue intentionally omitted
    });

    assert.equal(res.drained, 0);
    assert.equal(res.failed, 1);
    assert.equal(res.remaining, 1);
    const left = await loadPendingOutboxFromKV(kv);
    assert.equal(left.length, 1);
    assert.equal(left[0].clientRequestId, 'req-create-no-enq');
  });
});

describe('W34-D2: OfflineMailboxClient.appendMobileOps monotonic op-chunk keys', () => {
  it('produces strictly increasing 16-digit lexicographical chunk keys under identical and regressed nowMsOverride', async () => {
    const kp = generateEd25519Keypair();
    const cfg: OfflineMailboxConfig = {
      enabled: true,
      mailboxKind: 'relay',
      spaceId: 'space-mono',
      epoch: 1,
      epochKeyB64: encodeB64Url(randomBytes(32)),
      baseUrl: 'https://relay.example.com',
      mobileDeviceId: 'mob-dev-1',
    };

    const uploadedKeys: string[] = [];
    const fakeFetch: typeof fetch = (async (input: string | URL | Request) => {
      const url = new URL(String(input));
      uploadedKeys.push(url.pathname);
      return new Response(JSON.stringify({ etag: `"etag-${uploadedKeys.length}"` }), {
        status: 200,
        headers: { ETag: `"etag-${uploadedKeys.length}"` },
      });
    }) as typeof fetch;

    const mailbox = new OfflineMailboxClient({
      config: cfg,
      devicePriv: kp.priv,
      devicePub: kp.pub,
      fetchImpl: fakeFetch,
    });

    const baseTs = 1_780_000_000_000;
    const r1 = await mailbox.appendMobileOps(
      [{ entityKey: 'local:mob_t1', field: 'title', value: 'v1' }],
      baseTs,
    );
    const r2 = await mailbox.appendMobileOps(
      [{ entityKey: 'local:mob_t1', field: 'title', value: 'v2' }],
      baseTs, // identical millisecond
    );
    const r3 = await mailbox.appendMobileOps(
      [{ entityKey: 'local:mob_t1', field: 'title', value: 'v3' }],
      baseTs - 60_000, // regressed clock (negative offset)
    );

    const keyRe = /^hosts\/mob-dev-1\/ops\/(\d{16})_[A-Za-z0-9_-]+\.enc$/;
    const m1 = keyRe.exec(r1.objectKey);
    const m2 = keyRe.exec(r2.objectKey);
    const m3 = keyRe.exec(r3.objectKey);
    assert.ok(m1, `unexpected key1 format: ${r1.objectKey}`);
    assert.ok(m2, `unexpected key2 format: ${r2.objectKey}`);
    assert.ok(m3, `unexpected key3 format: ${r3.objectKey}`);

    assert.equal(Number(m1[1]), baseTs);
    assert.equal(Number(m2[1]), baseTs + 1);
    assert.equal(Number(m3[1]), baseTs + 2);
    assert.ok(r1.objectKey < r2.objectKey, `expected ${r1.objectKey} < ${r2.objectKey}`);
    assert.ok(r2.objectKey < r3.objectKey, `expected ${r2.objectKey} < ${r3.objectKey}`);
  });
});

describe('W34-D3: Android widget StarHelmMarkdownRenderer Base64 OOM cap & SSRF protection', () => {
  it('emits pre-decode Base64 cap, decoded byte cap, and isSafeRemoteImageUrl HTTPS + private/CGNAT/ULA/v4-mapped IP check on initial and redirect hops (22 .kt files unchanged)', () => {
    const plugin = require('../plugins/withStarHelmWidget.js') as {
      writeAndroidWidgetFiles: (root: string) => void;
    };
    const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'sh-wave34-widget-'));
    try {
      plugin.writeAndroidWidgetFiles(tmp);
      const ktDir = path.join(tmp, 'app', 'src', 'main', 'java', 'dev', 'starhelm', 'mobile', 'widget');
      const files = fs.readdirSync(ktDir).filter(f => f.endsWith('.kt')).sort();
      assert.equal(files.length, 22, 'generated .kt file count must stay 22');

      const mdKt = fs.readFileSync(path.join(ktDir, 'StarHelmMarkdownRenderer.kt'), 'utf8');

      // Required imports
      assert.ok(mdKt.includes('import java.net.InetAddress'));
      assert.ok(mdKt.includes('import java.net.Inet4Address'));
      assert.ok(mdKt.includes('import java.net.Inet6Address'));

      // Pre-decode Base64 size cap BEFORE Base64.decode + decoded bytes size cap AFTER Base64.decode
      const preDecodeCapIdx = mdKt.indexOf('b64.length > MAX_IMAGE_DOWNLOAD_BYTES * 4 / 3 + 128');
      const base64DecodeIdx = mdKt.indexOf('Base64.decode(b64, Base64.DEFAULT)');
      const postDecodeCapIdx = mdKt.indexOf('bytes.size > MAX_IMAGE_DOWNLOAD_BYTES');
      assert.ok(preDecodeCapIdx > 0, 'must guard b64.length before Base64.decode');
      assert.ok(base64DecodeIdx > preDecodeCapIdx, 'pre-decode Base64 cap must execute BEFORE Base64.decode');
      assert.ok(postDecodeCapIdx > base64DecodeIdx, 'decoded byte size cap must execute AFTER Base64.decode');

      // isSafeRemoteImageUrl helper checks HTTPS, non-blank host, InetAddress.getAllByName, private/CGNAT/0.0.0.0/8/ULA/v4-mapped
      assert.ok(mdKt.includes('private fun isSafeRemoteImageUrl(rawUrl: String): Boolean'));
      assert.ok(mdKt.includes('url.protocol.equals("https", ignoreCase = true)'));
      assert.ok(mdKt.includes('InetAddress.getAllByName(host)'));
      assert.ok(mdKt.includes('addr.isAnyLocalAddress'));
      assert.ok(mdKt.includes('addr.isLoopbackAddress'));
      assert.ok(mdKt.includes('addr.isLinkLocalAddress'));
      assert.ok(mdKt.includes('addr.isSiteLocalAddress'));
      assert.ok(mdKt.includes('addr.isMulticastAddress'));
      assert.ok(mdKt.includes('b0 == 100 && (b1 and 0xC0) == 64'), 'must block IPv4 CGNAT 100.64.0.0/10');
      assert.ok(mdKt.includes('b0 == 0'), 'must block IPv4 0.0.0.0/8');
      assert.ok(mdKt.includes('(b0 and 0xFE) == 0xFC'), 'must block IPv6 ULA fc00::/7');
      assert.ok(mdKt.includes('isV4Mapped'), 'must inspect IPv4-mapped IPv6 ::ffff:... addresses');

      // Called on BOTH initial src URL (clean) and every redirect location (candidate)
      assert.ok(
        mdKt.includes('if (!isSafeRemoteImageUrl(clean)) return null'),
        'must validate initial remote URL with isSafeRemoteImageUrl before opening connection',
      );
      assert.ok(
        mdKt.includes('if (!isSafeRemoteImageUrl(candidate)) return null'),
        'must validate every redirect location with isSafeRemoteImageUrl',
      );
    } finally {
      fs.rmSync(tmp, { recursive: true, force: true });
    }
  });
});
