import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import {
  AlertDeduplicator,
  DEFAULT_ALERT_ID_TTL_MS,
  DEFAULT_FALLBACK_TTL_MS,
  buildFallbackAlertSignature,
  createAlertDeduplicator,
  formatAlertBodyWithOriginHost,
} from '../src/push/alertDedup.ts';
import {
  findTaskForDeepLink,
  resolvePushTargetHost,
} from '../src/push/routing.ts';
import type { PairedHostRecord } from '../src/types.ts';

describe('AlertDeduplicator (60s alertId sliding window, 10s fallback debounce & TTL/capacity pruning)', () => {
  it('suppresses duplicate alertId within 60s window and allows it again after TTL expires', () => {
    const dedup = createAlertDeduplicator();
    const t0 = 1_700_000_000_000;

    assert.equal(
      dedup.shouldNotify({ alertId: 'alert-001', event: 'task:done', taskId: 't1', syncKey: 'yunxiao:101' }, t0),
      true,
    );
    assert.equal(dedup.size, 1);

    // Same alertId arriving from relay/secondary path within 60s must be suppressed
    assert.equal(
      dedup.shouldNotify({ alertId: 'alert-001', event: 'task:done', taskId: 't-other', syncKey: 'yunxiao:101' }, t0 + 5_000),
      false,
    );
    assert.equal(
      dedup.shouldNotify({ alertId: 'alert-001', event: 'task:done' }, t0 + DEFAULT_ALERT_ID_TTL_MS - 1),
      false,
    );

    // Different alertId is allowed immediately
    assert.equal(
      dedup.shouldNotify({ alertId: 'alert-002', event: 'checkpoint:new' }, t0 + 10_000),
      true,
    );
    assert.equal(dedup.size, 2);

    // Once 60s elapses, alert-001 expires and is pruned automatically
    assert.equal(
      dedup.shouldNotify({ alertId: 'alert-001', event: 'task:done' }, t0 + DEFAULT_ALERT_ID_TTL_MS),
      true,
    );
  });

  it('automatically prunes expired entries and enforces maxEntries capacity cap', () => {
    const dedup = new AlertDeduplicator({ alertIdTtlMs: 60_000, maxEntries: 3 });
    const t0 = 1_000_000;

    assert.equal(dedup.shouldNotify({ alertId: 'a1' }, t0), true);
    assert.equal(dedup.shouldNotify({ alertId: 'a2' }, t0 + 1_000), true);
    assert.equal(dedup.shouldNotify({ alertId: 'a3' }, t0 + 2_000), true);
    assert.equal(dedup.size, 3);

    // Adding a4 at t0 + 3s evicts oldest (a1) to keep capacity <= 3
    assert.equal(dedup.shouldNotify({ alertId: 'a4' }, t0 + 3_000), true);
    assert.equal(dedup.size, 3);
    assert.equal(dedup.shouldNotify({ alertId: 'a2' }, t0 + 4_000), false);
    assert.equal(dedup.shouldNotify({ alertId: 'a1' }, t0 + 4_000), true);

    // Explicit prune after TTL clears everything expired
    const removed = dedup.prune(t0 + 70_000);
    assert.equal(removed, 3);
    assert.equal(dedup.size, 0);
  });

  it('falls back to event|syncKey|taskId|title 10s debounce when alertId is absent', () => {
    const dedup = createAlertDeduplicator();
    const t0 = 2_000_000;

    assert.equal(
      buildFallbackAlertSignature({
        event: 'checkpoint:new',
        syncKey: 'yunxiao:88',
        taskId: 'local-1',
        title: '修复登录鉴权',
      }),
      'checkpoint:new|yunxiao:88|local-1|修复登录鉴权',
    );

    const payload = {
      event: 'checkpoint:new',
      syncKey: 'yunxiao:88',
      taskId: 'local-1',
      title: '修复登录鉴权',
    };
    assert.equal(dedup.shouldNotify(payload, t0), true);
    assert.equal(dedup.shouldNotify(payload, t0 + DEFAULT_FALLBACK_TTL_MS - 1), false);
    assert.equal(dedup.shouldNotify(payload, t0 + DEFAULT_FALLBACK_TTL_MS), true);

    // Different event with same task should NOT be suppressed
    assert.equal(
      dedup.shouldNotify({ ...payload, event: 'task:done' }, t0 + DEFAULT_FALLBACK_TTL_MS + 100),
      true,
    );
  });
});

describe('formatAlertBodyWithOriginHost (cross-host origin labeling)', () => {
  it('prefixes body with originHostName when originHostId differs from activeHostId', () => {
    assert.equal(
      formatAlertBodyWithOriginHost('已完成，点击查看结果并验收', {
        activeHostId: 'host-mac',
        originHostId: 'host-win',
        originHostName: 'DESKTOP-LPJMSF1',
      }),
      '来自 DESKTOP-LPJMSF1 · 已完成，点击查看结果并验收',
    );
  });

  it('keeps original clean body when event originates from the active host or lacks origin info', () => {
    assert.equal(
      formatAlertBodyWithOriginHost('任务已执行完成，点击查看结果并验收', {
        activeHostId: 'host-win',
        originHostId: 'host-win',
        originHostName: 'DESKTOP-LPJMSF1',
      }),
      '任务已执行完成，点击查看结果并验收',
    );
    assert.equal(
      formatAlertBodyWithOriginHost('需要你确认后继续执行', {
        activeHostId: 'host-mac',
      }),
      '需要你确认后继续执行',
    );
    assert.equal(
      formatAlertBodyWithOriginHost('需要你确认后继续执行', {
        activeHostId: 'host-mac',
        originHostId: 'host-win',
        originHostName: '',
      }),
      '需要你确认后继续执行',
    );
  });

  it('avoids double prefixing if body already begins with origin host label', () => {
    assert.equal(
      formatAlertBodyWithOriginHost('来自 DESKTOP-LPJMSF1 · 等待审批', {
        activeHostId: 'host-mac',
        originHostId: 'host-win',
        originHostName: 'DESKTOP-LPJMSF1',
      }),
      '来自 DESKTOP-LPJMSF1 · 等待审批',
    );
  });
});

describe('findTaskForDeepLink & resolvePushTargetHost (cross-host syncKey fallback & in-place same-space routing)', () => {
  const localTasks = [
    { id: 'hostB-task-1', syncKey: 'yunxiao:org1:1001', title: '跨电脑同步任务 A' },
    { id: 'hostB-task-2', syncKey: 'dida365:proj:2002', title: '跨电脑同步任务 B' },
    { id: 'hostB-local-only', title: '仅本地任务' },
  ];

  it('matches by targetId first when present on the active host', () => {
    const hit = findTaskForDeepLink(localTasks, {
      targetId: 'hostB-task-1',
      syncKey: 'dida365:proj:2002',
    });
    assert.equal(hit?.id, 'hostB-task-1');
  });

  it('immediately falls back to syncKey when targetId is from another computer', () => {
    const hit = findTaskForDeepLink(localTasks, {
      targetId: 'hostA-different-local-id',
      syncKey: 'yunxiao:org1:1001',
    });
    assert.equal(hit?.id, 'hostB-task-1');
    assert.equal(hit?.title, '跨电脑同步任务 A');
  });

  it('matches by syncKey even when targetId is omitted and returns undefined if not yet synced', () => {
    const hit = findTaskForDeepLink(localTasks, {
      syncKey: 'dida365:proj:2002',
    });
    assert.equal(hit?.id, 'hostB-task-2');

    const miss = findTaskForDeepLink(localTasks, {
      targetId: 'hostA-new-task',
      syncKey: 'yunxiao:org1:9999',
    });
    assert.equal(miss, undefined);
  });

  it('stays on the currently active online same-Space host for task deep links without forced host switching', () => {
    const hosts: PairedHostRecord[] = [
      {
        hostId: 'host-a',
        hostName: 'DESKTOP-LPJMSF1',
        hostPubKey: 'pub-a',
        deviceId: 'dev-1',
        relayUrl: '',
        lastRoutes: [],
        spaceId: 'space-1',
        activeRuns: 1,
      },
      {
        hostId: 'host-b',
        hostName: 'MacBook-Pro',
        hostPubKey: 'pub-b',
        deviceId: 'dev-1',
        relayUrl: '',
        lastRoutes: [],
        spaceId: 'space-1',
        activeRuns: 0,
      },
      {
        hostId: 'host-other-space',
        hostName: 'Other-PC',
        hostPubKey: 'pub-c',
        deviceId: 'dev-2',
        relayUrl: '',
        lastRoutes: [],
        spaceId: 'space-2',
        activeRuns: 0,
      },
    ];

    // Phone is actively connected to host-b (space-1); host-a (space-1) triggers a task alert
    const sameSpace = resolvePushTargetHost(
      {
        hostId: 'host-a',
        spaceId: 'space-1',
        syncKey: 'yunxiao:org1:1001',
        targetType: 'task',
        targetId: 'hostA-task-1',
      },
      hosts,
      ['host-a', 'host-b'],
      'host-b',
    );
    assert.equal(sameSpace.hostId, 'host-b');
    assert.equal(sameSpace.fallbackUsed, true);

    // Phone is connected to host-other-space (space-2); notification is from space-1 -> must switch to host-a!
    const crossSpace = resolvePushTargetHost(
      {
        hostId: 'host-a',
        spaceId: 'space-1',
        syncKey: 'yunxiao:org1:1001',
        targetType: 'task',
        targetId: 'hostA-task-1',
      },
      hosts,
      ['host-a', 'host-b', 'host-other-space'],
      'host-other-space',
    );
    assert.equal(crossSpace.hostId, 'host-a');
    assert.equal(crossSpace.fallbackUsed, false);

    // If active host-b is offline, switches to online target host-a
    const activeOffline = resolvePushTargetHost(
      {
        hostId: 'host-a',
        spaceId: 'space-1',
        syncKey: 'yunxiao:org1:1001',
        targetType: 'task',
        targetId: 'hostA-task-1',
      },
      hosts,
      ['host-a'],
      'host-b',
    );
    assert.equal(activeOffline.hostId, 'host-a');
    assert.equal(activeOffline.fallbackUsed, false);
  });
});
