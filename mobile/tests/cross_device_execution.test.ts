import assert from 'node:assert/strict';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import os from 'node:os';
import path from 'node:path';
import { describe, it } from 'node:test';
import { encodeB64Url, generateEd25519Keypair, utf8ToBytes } from '../src/crypto/e2ee.ts';
import {
  compactSyncOps,
  deriveEpochSubkeys,
  encryptSyncObject,
  normalizeAutomationRule,
  normalizeAutomationRun,
  OfflineMailboxClient,
  parseSyncPeerProfile,
  replaySyncMemberAliases,
  replaySyncOpsToTasks,
} from '../src/transport/mailboxSync.ts';
import { drainPendingOutbox, recommendDispatchHost } from '../src/transport/spaceRouter.ts';
import type {
  MobileBootstrapData,
  MobileSpacePeer,
  MobileStationOption,
  MobileTaskSummary,
  PairedHostRecord,
  PendingOutboxItem,
} from '../src/types.ts';
import {
  cloneAutomationRule,
  createBlankAutomationRule,
  normalizeRuleForCompare,
} from '../src/utils/automationHelpers.ts';
import {
  applyRenameSyncMemberToBootstrap,
  applyRenameSyncMemberToHosts,
  formatPeerLoadLabel,
  pickValidStationIdForPeer,
  resolveEffectiveStationsForPeer,
  resolvePeerHostName,
  resolvePeerRepoEntries,
} from '../src/utils/dispatchHelpers.ts';
import {
  drainWidgetAndOfflineQueues,
  drainWidgetQueuesToOfflineMailbox,
  projectWidgetItems,
  resetWidgetSyncDedupCache,
  syncTasksToHomeWidget,
  type StarHelmWidgetBridgeAPI,
} from '../src/widget/widgetSync.ts';

describe('Cross-Device Execution: recommendDispatchHost load ratio', () => {
  it('ranks online desktop peers by load ratio activeRuns / (maxConcurrency || 4)', () => {
    const peers: MobileSpacePeer[] = [
      {
        hostId: 'pc-small',
        hostName: '轻薄本',
        hostPubKey: 'pk1',
        online: true,
        activeRuns: 1,
        maxConcurrency: 2, // load ratio = 0.50
        routes: [{ kind: 'lan', baseUrl: 'http://192.168.1.10:39081' }],
        lastHeartbeat: '2026-12-20T11:00:00Z',
      },
      {
        hostId: 'pc-workstation',
        hostName: '办公工作站',
        hostPubKey: 'pk2',
        online: true,
        activeRuns: 2,
        maxConcurrency: 8, // load ratio = 0.25
        routes: [{ kind: 'relay', baseUrl: 'https://relay.example.com/h/pc-workstation' }],
        lastHeartbeat: '2026-12-20T10:59:00Z',
      },
      {
        hostId: 'pc-offline',
        hostName: '家里台式机',
        hostPubKey: 'pk3',
        online: false,
        activeRuns: 0,
        maxConcurrency: 16,
        routes: [],
      },
    ];
    const rec = recommendDispatchHost(peers);
    assert.ok(rec);
    assert.equal(rec.hostId, 'pc-workstation');
  });

  it('defaults maxConcurrency to 4 and tie-breaks equal ratios by activeRuns then route quality', () => {
    const peers: MobileSpacePeer[] = [
      {
        hostId: 'pc-a',
        hostName: '主机A',
        hostPubKey: 'pka',
        online: true,
        activeRuns: 2,
        maxConcurrency: 8, // 0.25
        routes: [{ kind: 'lan', baseUrl: 'http://192.168.1.2:39081' }],
      },
      {
        hostId: 'pc-b',
        hostName: '主机B',
        hostPubKey: 'pkb',
        online: true,
        activeRuns: 1, // default cap 4 -> 0.25, fewer absolute runs
        routes: [{ kind: 'relay', baseUrl: 'https://relay.example.com/h/pc-b' }],
      },
    ];
    const rec = recommendDispatchHost(peers);
    assert.ok(rec);
    assert.equal(rec.hostId, 'pc-b');
  });
});

describe('Cross-Device Execution: profile.enc, AutomationRule, and scheduledDispatchAt sync', () => {
  it('parseSyncPeerProfile preserves maxConcurrency, readyStations, repoEntries, and mappedRepos', () => {
    const peer = parseSyncPeerProfile({
      hostId: 'host-studio',
      hostName: 'Mac Studio',
      hostPubKey: 'pub-studio',
      online: true,
      connectEnabled: true,
      activeRuns: 1,
      maxConcurrency: 6,
      readyStations: [
        { id: 'claude', name: 'Claude Code', ready: true, defaultModel: 'claude-sonnet-4-6', subAgents: ['main', 'fast'] },
        { id: 'codex', name: 'Codex', ready: false },
      ],
      repoEntries: [
        { canonicalId: 'github.com/org/starhelm', name: 'StarHelm' },
        { canonicalId: 'github.com/org/envdock', name: 'EnvDock' },
      ],
      mappedRepos: ['github.com/org/starhelm'],
      connectRoutes: ['http://192.168.1.50:39081'],
      lastHeartbeat: '2026-12-20T11:10:00Z',
    });
    assert.ok(peer);
    assert.equal(peer.hostId, 'host-studio');
    assert.equal(peer.maxConcurrency, 6);
    assert.equal(peer.readyStations?.length, 2);
    assert.equal(peer.readyStations?.[0].defaultModel, 'claude-sonnet-4-6');
    assert.deepEqual(peer.readyStations?.[0].subAgents, ['main', 'fast']);
    assert.equal(peer.readyStations?.[1].ready, false);
    assert.deepEqual(peer.repoEntries, [
      { canonicalId: 'github.com/org/starhelm', name: 'StarHelm' },
      { canonicalId: 'github.com/org/envdock', name: 'EnvDock' },
    ]);
    assert.deepEqual(peer.mappedRepos, ['github.com/org/starhelm']);
    assert.deepEqual(peer.routes, ['http://192.168.1.50:39081']);
  });

  it('OfflineMailboxClient.fetchPeerProfiles decrypts profile.enc and preserves capabilities', async () => {
    const id = generateEd25519Keypair();
    const epochKey = new Uint8Array(32).fill(7);
    const spaceId = 'sp-cross-exec';
    const epoch = 2;
    const subkeys = deriveEpochSubkeys(epochKey, spaceId, epoch);
    const key = 'hosts/host-office/profile.enc';
    const plain = utf8ToBytes(
      JSON.stringify({
        hostId: 'host-office',
        hostName: '办公主台式',
        online: true,
        activeRuns: 2,
        maxConcurrency: 8,
        readyStations: [{ id: 'orca', name: 'Orca', ready: true, defaultModel: 'opus' }],
        repoEntries: [{ canonicalId: 'git:starhelm', name: 'StarHelm' }],
        connectRoutes: ['http://10.0.0.9:39081'],
      }),
    );
    const enc = encryptSyncObject(subkeys.opsKey, spaceId, epoch, 'host-office', key, plain);

    const fetchImpl: typeof fetch = async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes('/objects?prefix=') || url.endsWith('/objects')) {
        return new Response(
          JSON.stringify({ objects: [{ key, size: enc.byteLength, etag: 'e1' }] }),
          { status: 200, headers: { 'content-type': 'application/json' } },
        );
      }
      if (url.includes('/objects/')) {
        return new Response(enc, { status: 200, headers: { etag: 'e1' } });
      }
      return new Response('not found', { status: 404 });
    };

    const client = new OfflineMailboxClient({
      config: {
        enabled: true,
        spaceId,
        epoch,
        mailboxKind: 'relay',
        baseUrl: 'https://relay.test',
        epochKeyB64: encodeB64Url(epochKey),
        mobileDeviceId: 'mob-1',
      },
      devicePriv: id.priv,
      devicePub: id.pub,
      devicePubB64: encodeB64Url(id.pub),
      fetchImpl,
    });

    const peers = await client.fetchPeerProfiles();
    assert.equal(peers.length, 1);
    assert.equal(peers[0].hostName, '办公主台式');
    assert.equal(peers[0].maxConcurrency, 8);
    assert.equal(peers[0].readyStations?.[0].id, 'orca');
    assert.equal(peers[0].repoEntries?.[0].canonicalId, 'git:starhelm');
  });

  it('preserves runOnHostId on AutomationRule, hostId on AutomationRun, and scheduledDispatchAt on tasks', () => {
    const rule = normalizeAutomationRule({
      id: 'auto-1',
      name: '每日构建巡检',
      enabled: true,
      runOnHostId: 'host-office',
      repoCanonicalId: 'github.com/org/starhelm',
      trigger: { kind: 'daily', timeOfDay: '09:00' },
      prompt: '检查流水线',
      stationId: 'claude',
      isCodeTask: false,
    });
    assert.ok(rule);
    assert.equal(rule.runOnHostId, 'host-office');
    assert.equal(rule.repoCanonicalId, 'github.com/org/starhelm');

    const run = normalizeAutomationRun({
      id: 'run-1',
      automationId: 'auto-1',
      automationName: '每日构建巡检',
      hostId: 'host-office',
      triggerReason: 'daily',
      status: 'completed',
      startedAt: '2026-12-20T01:00:00Z',
    });
    assert.ok(run);
    assert.equal(run.hostId, 'host-office');

    const blank = createBlankAutomationRule('claude');
    assert.equal(blank.runOnHostId, '');
    const sig1 = normalizeRuleForCompare(blank);
    const sig2 = normalizeRuleForCompare({ ...blank, runOnHostId: 'host-office' });
    assert.notEqual(sig1, sig2, 'changing runOnHostId must mark automation draft dirty');
    const cloned = cloneAutomationRule({ ...blank, name: '规则A', runOnHostId: 'host-office' });
    assert.equal(cloned.runOnHostId, 'host-office');

    const tasks = replaySyncOpsToTasks([
      {
        opId: 'op1',
        hlc: '0000001766220000000-0001-h1',
        hostId: 'h1',
        entityType: 'task',
        entityKey: 'local:t1',
        field: 'title',
        opKind: 'set',
        valueJson: JSON.stringify('定时发版'),
        createdAt: '2026-12-20T11:00:00Z',
      },
      {
        opId: 'op2',
        hlc: '0000001766220000001-0001-h1',
        hostId: 'h1',
        entityType: 'task',
        entityKey: 'local:t1',
        field: 'target_host_id',
        opKind: 'set',
        valueJson: JSON.stringify('host-office'),
        createdAt: '2026-12-20T11:00:01Z',
      },
      {
        opId: 'op3',
        hlc: '0000001766220000002-0001-h1',
        hostId: 'h1',
        entityType: 'task',
        entityKey: 'local:t1',
        field: 'scheduled_dispatch_at',
        opKind: 'set',
        valueJson: JSON.stringify('2026-12-21T02:00:00Z'),
        createdAt: '2026-12-20T11:00:02Z',
      },
    ]);
    assert.equal(tasks.length, 1);
    assert.equal(tasks[0].targetHostId, 'host-office');
    assert.equal(tasks[0].scheduledDispatchAt, '2026-12-21T02:00:00Z');
  });
});

describe('Cross-Device Execution: DispatchSheet peer capability helpers', () => {
  const bootstrapStations: MobileStationOption[] = [
    {
      id: 'claude',
      name: 'Claude',
      ready: true,
      defaultModel: 'claude-sonnet',
      availableModels: ['claude-sonnet', 'claude-opus'],
      subAgents: [{ id: 'code', name: 'Code Agent', default: true, defaultModel: 'claude-sonnet' }],
    },
    {
      id: 'codex',
      name: 'Codex',
      ready: true,
      defaultModel: 'gpt-5',
    },
  ];

  it('formats peer load labels accurately', () => {
    assert.equal(formatPeerLoadLabel({ online: false, activeRuns: 0, maxConcurrency: 4 }), '离线');
    assert.equal(formatPeerLoadLabel({ online: true, activeRuns: 0, maxConcurrency: 4 }), '空闲');
    assert.equal(formatPeerLoadLabel({ online: true, activeRuns: 2, maxConcurrency: 6 }), '2/6');
    assert.equal(formatPeerLoadLabel({ online: true, activeRuns: 3 }), '3');
  });

  it('annotates stations from peer readyStations, auto-switches invalid station, and falls back for legacy peers', () => {
    const peerOnlyCodex: MobileSpacePeer = {
      hostId: 'pc-b',
      hostName: '电脑B',
      hostPubKey: 'pkb',
      online: true,
      activeRuns: 0,
      routes: [],
      readyStations: [
        { id: 'codex', name: 'Codex CLI', ready: true, defaultModel: 'gpt-5.3' },
        { id: 'gemini', name: 'Gemini', ready: true },
      ],
    };
    const eff = resolveEffectiveStationsForPeer(bootstrapStations, peerOnlyCodex);
    assert.deepEqual(
      eff.map(s => ({ id: s.id, peerReady: s.peerReady })),
      [
        { id: 'codex', peerReady: true },
        { id: 'gemini', peerReady: true },
        { id: 'claude', peerReady: false },
      ],
    );
    assert.equal(eff[0].defaultModel, 'gpt-5.3');
    // Currently selected 'claude' is NOT ready on pc-b -> auto-switch to 'codex'
    assert.equal(pickValidStationIdForPeer('claude', eff), 'codex');
    // Selecting 'gemini' stays valid
    assert.equal(pickValidStationIdForPeer('gemini', eff), 'gemini');

    // Legacy peer without readyStations falls back cleanly to bootstrapStations
    const legacyPeer: MobileSpacePeer = {
      hostId: 'pc-old',
      hostName: '旧主机',
      hostPubKey: 'pko',
      online: true,
      activeRuns: 1,
      routes: [],
    };
    const fallback = resolveEffectiveStationsForPeer(bootstrapStations, legacyPeer);
    assert.deepEqual(
      fallback.map(s => ({ id: s.id, peerReady: s.peerReady })),
      [
        { id: 'claude', peerReady: true },
        { id: 'codex', peerReady: true },
      ],
    );
  });

  it('resolves cross-host repo entries from repoEntries or legacy mappedRepos and resolves host names', () => {
    const peerWithEntries: MobileSpacePeer = {
      hostId: 'pc-b',
      hostName: '办公主机',
      hostPubKey: 'pkb',
      online: true,
      activeRuns: 0,
      routes: [],
      repoEntries: [{ canonicalId: 'github.com/team/starhelm', name: 'StarHelm' }],
      mappedRepos: ['github.com/team/ignored-fallback'],
    };
    assert.deepEqual(resolvePeerRepoEntries(peerWithEntries), [
      { canonicalId: 'github.com/team/starhelm', name: 'StarHelm' },
    ]);

    const peerLegacyRepos: MobileSpacePeer = {
      hostId: 'pc-c',
      hostName: '笔记本',
      hostPubKey: 'pkc',
      online: true,
      activeRuns: 0,
      routes: [],
      mappedRepos: ['github.com/team/my-service.git'],
    };
    assert.deepEqual(resolvePeerRepoEntries(peerLegacyRepos), [
      { canonicalId: 'github.com/team/my-service.git', name: 'my-service' },
    ]);

    assert.equal(resolvePeerHostName('pc-b', [peerWithEntries, peerLegacyRepos]), '办公主机');
    assert.equal(resolvePeerHostName('pc-unknown', [peerWithEntries]), 'pc-unknown');
  });
});

describe('Cross-Device Execution: Widget bridge sync & targetHostId forwarding', () => {
  it('projects ownerHostName/targetHostName, pushes peers_json, and forwards targetHostId on offline drain', async () => {
    resetWidgetSyncDedupCache();
    const peers: MobileSpacePeer[] = [
      { hostId: 'pc-a', hostName: '办公主机', hostPubKey: 'pka', online: true, activeRuns: 1, maxConcurrency: 4, routes: [] },
      { hostId: 'pc-b', hostName: 'MacBook', hostPubKey: 'pkb', online: true, activeRuns: 0, maxConcurrency: 4, routes: [] },
    ];
    const tasks: MobileTaskSummary[] = [
      {
        id: 't1',
        title: '远端执行中任务',
        status: 'running',
        source: 'local',
        priority: 3,
        ownerHostId: 'pc-a',
        ownerHostName: '办公主机',
        updatedAt: '2026-12-20T10:00:00Z',
        createdAt: '2026-12-20T09:00:00Z',
      },
      {
        id: 't2',
        title: '定时派发任务',
        status: 'inbox',
        source: 'local',
        priority: 1,
        targetHostId: 'pc-b',
        scheduledDispatchAt: '2026-12-21T02:00:00Z',
        updatedAt: '2026-12-20T10:00:00Z',
        createdAt: '2026-12-20T09:00:00Z',
      },
    ];

    const projected = projectWidgetItems(tasks, new Date('2026-12-20T11:00:00Z'), peers);
    assert.equal(projected.find(t => t.id === 't1')?.ownerHostName, '办公主机');
    assert.equal(projected.find(t => t.id === 't2')?.targetHostName, 'MacBook');

    let pushedPeersJson = '';
    const bridge: StarHelmWidgetBridgeAPI = {
      updateTasks: async () => true,
      updateStations: async () => true,
      updatePeers: async json => {
        pushedPeersJson = json;
        return true;
      },
      getPendingActions: async () =>
        JSON.stringify([
          {
            id: 'act-disp-1',
            taskId: 't2',
            syncKey: 'local:t2',
            action: 'dispatch',
            stationId: 'claude',
            targetHostId: 'pc-b',
            at: Date.now(),
          },
        ]),
      removePendingActions: async () => true,
      clearPendingActions: async () => true,
      getPendingCreates: async () =>
        JSON.stringify([
          {
            id: 'widget_123',
            syncKey: 'local:mob_widget_123',
            title: '小组件新建并派发',
            description: '',
            priority: 3,
            dispatchAfter: true,
            stationId: 'codex',
            targetHostId: 'pc-b',
            createdAt: Date.now(),
          },
        ]),
      removePendingCreates: async () => true,
    };

    await syncTasksToHomeWidget(tasks, [{ id: 'claude', name: 'Claude', ready: true }], {
      peers,
      force: true,
      bridgeOverride: bridge,
    });
    const parsedPeers = JSON.parse(pushedPeersJson) as Array<{ hostId: string; hostName: string; online: boolean; activeRuns: number }>;
    assert.equal(parsedPeers.length, 2);
    assert.equal(parsedPeers[1].hostId, 'pc-b');
    assert.equal(parsedPeers[1].hostName, 'MacBook');

    const rpcCalls: Array<{ action: string; payload: Record<string, unknown> }> = [];
    const fakeClient = {
      call: async (action: string, payload: Record<string, unknown> = {}) => {
        rpcCalls.push({ action, payload });
        if (action === 'mobile.createTask') {
          return { task: { id: 'tsk_created_1', syncKey: payload.syncKey } };
        }
        return { ok: true };
      },
    };

    await drainWidgetAndOfflineQueues(fakeClient as never, 'claude', bridge, {
      load: async () => [],
      save: async () => {},
    });
    const dispCalls = rpcCalls.filter(c => c.action === 'mobile.dispatchTask');
    assert.equal(dispCalls.length, 2);
    assert.equal(dispCalls[0].payload.targetHostId, 'pc-b');
    assert.equal(dispCalls[1].payload.targetHostId, 'pc-b');
    assert.equal(dispCalls[1].payload.stationId, 'codex');

    // Offline mailbox followup also forwards targetHostId
    const followups: Array<{ syncKey: string; stationId?: string; targetHostId?: string }> = [];
    const dummyEnv = {
      protocolMajor: 1,
      protocolMinor: 0,
      kind: 'ops' as const,
      spaceId: 'sp1',
      epoch: 1,
      hostId: 'mob-1',
      createdAt: '2026-12-20T11:00:00Z',
      ops: [],
    };
    await drainWidgetQueuesToOfflineMailbox(
      {
        quickCreateTaskOffline: async () => ({
          entityKey: 'local:mob_widget_123',
          objectKey: 'ops/1',
          opIds: ['op1'],
          hlc: 'h',
          etag: 'e',
          envelope: dummyEnv,
        }),
        appendMobileOps: async () => ({
          objectKey: 'ops/2',
          opIds: [],
          hlc: 'h',
          etag: 'e',
          envelope: dummyEnv,
        }),
      },
      {
        bridgeOverride: bridge,
        cachedTasks: [{ id: 't2', syncKey: 'local:t2', pinned: false }],
        defaultStationId: 'claude',
        onDispatchFollowup: async params => {
          followups.push(params);
        },
      },
    );
    assert.equal(followups.length, 2);
    assert.equal(followups[0].targetHostId, 'pc-b');
    assert.equal(followups[1].targetHostId, 'pc-b');

    // drainPendingOutbox forwards targetHostId from createTask(dispatchAfter) to follow-up dispatchTask
    const outboxRpcCalls: Array<{ action: string; payload: Record<string, unknown> }> = [];
    const outboxItems: PendingOutboxItem[] = [
      {
        id: 'ob1',
        clientRequestId: 'req-1',
        action: 'mobile.createTask',
        payload: { title: '离线快建', dispatchAfter: true, targetHostId: 'pc-b' },
        createdAt: Date.now(),
      },
    ];
    await drainPendingOutbox(
      {
        call: async (action, payload = {}) => {
          outboxRpcCalls.push({ action, payload });
          if (action === 'mobile.createTask') {
            return { task: { id: 'tsk_ob1', syncKey: 'local:mob_req-1' } } as never;
          }
          return { ok: true } as never;
        },
      },
      {
        load: async () => [...outboxItems],
        remove: async id => {
          const i = outboxItems.findIndex(x => x.clientRequestId === id);
          if (i >= 0) outboxItems.splice(i, 1);
        },
        defaultStationId: 'claude',
      },
    );
    assert.equal(outboxRpcCalls.length, 2);
    assert.equal(outboxRpcCalls[0].payload.targetHostId, undefined);
    assert.equal(outboxRpcCalls[1].action, 'mobile.dispatchTask');
    assert.equal(outboxRpcCalls[1].payload.targetHostId, 'pc-b');
  });
});

describe('Cross-Device Execution: Android Native Widget Kotlin codegen invariants', () => {
  it('generates valid Kotlin with peer host picker, remote-host badges, and zero unresolved identifier typos', () => {
    const req = createRequire(import.meta.url);
    const withStarHelmWidget = req('../plugins/withStarHelmWidget.js');
    const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'starhelm-widget-x2-'));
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
      const storeKt = fs.readFileSync(path.join(ktDir, 'StarHelmWidgetStore.kt'), 'utf8');
      const bridgeKt = fs.readFileSync(path.join(ktDir, 'StarHelmWidgetBridgeModule.kt'), 'utf8');
      const quickAddKt = fs.readFileSync(path.join(ktDir, 'StarHelmWidgetQuickAddActivity.kt'), 'utf8');
      const calPopupKt = fs.readFileSync(path.join(ktDir, 'StarHelmWidgetCalendarPopupActivity.kt'), 'utf8');
      const detailKt = fs.readFileSync(path.join(ktDir, 'StarHelmWidgetTaskDetailActivity.kt'), 'utf8');

      // 1. Store defines WidgetPeerItem, KEY_PEERS, ownerHostName/targetHostName, and targetHostId dispatch/quick-add
      assert.ok(storeKt.includes('data class WidgetPeerItem('), 'WidgetPeerItem missing from StarHelmWidgetStore.kt');
      assert.ok(storeKt.includes('private const val KEY_PEERS = "peers_json"'), 'KEY_PEERS missing');
      assert.ok(storeKt.includes('fun savePeersJson(context: Context, json: String)'), 'savePeersJson missing');
      assert.ok(storeKt.includes('fun loadPeers(context: Context): List<WidgetPeerItem>'), 'loadPeers missing');
      assert.ok(storeKt.includes('val ownerHostName: String = ""'), 'ownerHostName missing from WidgetTaskItem');
      assert.ok(storeKt.includes('val targetHostName: String = ""'), 'targetHostName missing from WidgetTaskItem');
      assert.ok(storeKt.includes('targetHostId: String = ""'), 'targetHostId parameter missing from Store methods');
      assert.ok(storeKt.includes('if (targetHostId.isNotBlank()) act.put("targetHostId", targetHostId)'), 'dispatch pending action missing targetHostId');
      assert.ok(storeKt.includes('if (targetHostId.isNotBlank()) put("targetHostId", targetHostId)'), 'quick-add pending create missing targetHostId');

      // 2. Bridge exposes updatePeers
      assert.ok(bridgeKt.includes('fun updatePeers(peersJson: String, promise: Promise)'), 'updatePeers missing from BridgeModule');
      assert.ok(bridgeKt.includes('StarHelmWidgetStore.savePeersJson(reactCtx, peersJson)'), 'BridgeModule must delegate to savePeersJson');

      // 3. QuickAdd activity loads peers, shows host chip when >1 online peers, and passes targetHostId
      assert.ok(quickAddKt.includes('private var onlinePeers: List<WidgetPeerItem> = emptyList()'), 'QuickAdd missing onlinePeers');
      assert.ok(quickAddKt.includes('StarHelmWidgetStore.loadPeers(this).filter { it.online }'), 'QuickAdd must load online peers');
      assert.ok(quickAddKt.includes('if (onlinePeers.size > 1)'), 'QuickAdd must gate host chip on >1 online peers');
      assert.ok(quickAddKt.includes('targetHostId,'), 'QuickAdd must pass targetHostId to addTaskOffline');

      // 4. Calendar popup shows remote host badge on agenda rows
      assert.ok(calPopupKt.includes('item.ownerHostName.isNotBlank()'), 'CalendarPopup missing ownerHostName badge');
      assert.ok(calPopupKt.includes('item.targetHostName.isNotBlank()'), 'CalendarPopup missing targetHostName badge');

      // 5. Detail activity renders header host badge & multi-host inline dispatch picker
      assert.ok(detailKt.includes('item.ownerHostName.isNotBlank()'), 'Detail missing ownerHostName header badge');
      assert.ok(detailKt.includes('StarHelmWidgetStore.loadPeers(this).filter { it.online }'), 'Detail must load online peers');
      assert.ok(detailKt.includes('StarHelmWidgetStore.dispatchTaskOffline(this, item.id, stationId, targetHostId)'), 'Detail must forward targetHostId');
      assert.ok(detailKt.includes('text = "选电脑"'), 'Detail inline dispatch picker missing host selector label');

      // 6. Verify ZERO unresolved Kotlin identifier typos & balanced braces across all generated .kt files
      const ktFiles = fs.readdirSync(ktDir).filter(f => f.endsWith('.kt'));
      for (const file of ktFiles) {
        const src = fs.readFileSync(path.join(ktDir, file), 'utf8');
        assert.ok(!/\bWidgetConfig\b/.test(src), `${file} contains typo WidgetConfig instead of WidgetAppearanceConfig`);
        assert.ok(!/\bWidgetPeer\b(?!Item)/.test(src), `${file} contains typo WidgetPeer instead of WidgetPeerItem`);
        assert.ok(!/\bundefined\b/.test(src), `${file} contains leaked JS undefined`);
        // Brace balance sanity check (ignoring string literals)
        const stripped = src.replace(/"(?:\\.|[^"\\])*"/g, '""');
        const opens = (stripped.match(/\{/g) || []).length;
        const closes = (stripped.match(/\}/g) || []).length;
        assert.equal(opens, closes, `${file} has unbalanced curly braces ({=${opens}, }=${closes})`);
      }
    } finally {
      fs.rmSync(tmp, { recursive: true, force: true });
    }
  });
});

describe('Custom Space Member Names: alias priority & mailbox replay', () => {
  it('resolvePeerHostName prioritizes memberAliases > peer.customName/hostName > stale fallback > hostId', () => {
    const peers: MobileSpacePeer[] = [
      {
        hostId: 'PC-Office',
        hostName: 'DESKTOP-RAW01',
        hostPubKey: 'pk1',
        online: true,
        activeRuns: 0,
        routes: [],
      },
      {
        hostId: 'pc-mac',
        hostName: 'MacBook-Pro.local',
        customName: '出差主力机',
        hostPubKey: 'pk2',
        online: true,
        activeRuns: 0,
        routes: [],
      },
    ];
    const aliases = { 'pc-office': '公司主力台式' };

    // 1) Live memberAliases (case-insensitive) beats peer.hostName AND stale task.ownerHostName
    assert.equal(resolvePeerHostName('PC-Office', peers, 'OLD-STALE-NAME', aliases), '公司主力台式');
    // 2) peer.customName beats peer.hostName AND stale task.ownerHostName
    assert.equal(resolvePeerHostName('pc-mac', peers, 'OLD-MAC-NAME', aliases), '出差主力机');
    // 3) peer.hostName beats stale task.ownerHostName when no alias/customName is set
    assert.equal(resolvePeerHostName('PC-Office', peers, 'OLD-STALE-NAME', {}), 'DESKTOP-RAW01');
    // 4) Unknown peer falls back to task.ownerHostName string before raw hostId
    assert.equal(resolvePeerHostName('pc-retired', peers, '旧电脑快照名', aliases), '旧电脑快照名');
    assert.equal(resolvePeerHostName('pc-retired', peers, '', aliases), 'pc-retired');
    // 5) Missing hostId falls back to non-empty fallbackName string
    assert.equal(resolvePeerHostName(undefined, peers, '仅名称任务', aliases), '仅名称任务');
  });

  it('replaySyncMemberAliases and compactSyncOps handle set, LWW overwrite, and clear via sync_member_alias:* ops', () => {
    const ops = [
      {
        opId: 'op-1',
        hlc: '2026-12-20T10:00:00.000Z#0001#pc-a',
        hostId: 'pc-a',
        entityType: 'settings',
        entityKey: 'global',
        field: 'sync_member_alias:pc-a',
        opKind: 'set',
        valueJson: JSON.stringify('初版名称'),
        createdAt: '2026-12-20T10:00:00Z',
      },
      {
        opId: 'op-2',
        hlc: '2026-12-20T10:05:00.000Z#0001#pc-b',
        hostId: 'pc-b',
        entityType: 'settings',
        entityKey: 'global',
        field: 'sync_member_alias:pc-a',
        opKind: 'set',
        valueJson: JSON.stringify('主力开发机'),
        createdAt: '2026-12-20T10:05:00Z',
      },
      {
        opId: 'op-3',
        hlc: '2026-12-20T10:01:00.000Z#0001#pc-b',
        hostId: 'pc-b',
        entityType: 'settings',
        entityKey: 'global',
        field: 'sync_member_alias:pc-b',
        opKind: 'set',
        valueJson: JSON.stringify('临时名称'),
        createdAt: '2026-12-20T10:01:00Z',
      },
      {
        opId: 'op-4',
        hlc: '2026-12-20T10:06:00.000Z#0001#pc-b',
        hostId: 'pc-b',
        entityType: 'settings',
        entityKey: 'global',
        field: 'sync_member_alias:pc-b',
        opKind: 'set',
        valueJson: JSON.stringify(''),
        createdAt: '2026-12-20T10:06:00Z',
      },
    ];

    const compacted = compactSyncOps(ops);
    const aliases = replaySyncMemberAliases(compacted, { 'pc-c': '家中台式' });
    assert.deepEqual(aliases, {
      'pc-c': '家中台式',
      'pc-a': '主力开发机',
    });
  });

  it('OfflineMailboxClient replays sync_member_alias:* ops and applies aliases onto fetchPeerProfiles() & projectWidgetItems()', async () => {
    const id = generateEd25519Keypair();
    const epochKey = new Uint8Array(32).fill(9);
    const spaceId = 'sp-alias-test';
    const epoch = 1;
    const subkeys = deriveEpochSubkeys(epochKey, spaceId, epoch);

    const profileKey = 'hosts/host-win/profile.enc';
    const profileEnc = encryptSyncObject(
      subkeys.opsKey,
      spaceId,
      epoch,
      'host-win',
      profileKey,
      utf8ToBytes(
        JSON.stringify({
          hostId: 'host-win',
          hostName: 'WIN-DESKTOP-9X8K',
          online: true,
          activeRuns: 1,
          maxConcurrency: 4,
          routes: [],
        }),
      ),
    );

    const opKey = 'hosts/host-win/ops/op_20261220_120000_0001.enc';
    const opEnc = encryptSyncObject(
      subkeys.opsKey,
      spaceId,
      epoch,
      'host-win',
      opKey,
      utf8ToBytes(
        JSON.stringify({
          protocolMajor: 1,
          protocolMinor: 0,
          kind: 'ops',
          spaceId,
          epoch,
          hostId: 'host-win',
          createdAt: '2026-12-20T12:00:00Z',
          ops: [
            {
              opId: 'op-alias-1',
              hlc: '2026-12-20T12:00:00.000Z#0001#host-win',
              hostId: 'host-win',
              entityType: 'settings',
              entityKey: 'global',
              field: 'sync_member_alias:host-win',
              opKind: 'set',
              valueJson: JSON.stringify('办公室主机'),
              createdAt: '2026-12-20T12:00:00Z',
            },
          ],
        }),
      ),
    );

    const objects: Record<string, Uint8Array> = {
      [profileKey]: profileEnc,
      [opKey]: opEnc,
    };

    const fetchImpl: typeof fetch = async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes('/objects?prefix=') || url.endsWith('/objects')) {
        return new Response(
          JSON.stringify({
            objects: Object.entries(objects).map(([k, v]) => ({ key: k, size: v.byteLength, etag: k })),
          }),
          { status: 200, headers: { 'content-type': 'application/json' } },
        );
      }
      for (const [k, v] of Object.entries(objects)) {
        if (url.endsWith(`/objects/${k}`) || url.includes(encodeURIComponent(k))) {
          return new Response(v, { status: 200, headers: { etag: k } });
        }
      }
      return new Response('not found', { status: 404 });
    };

    const client = new OfflineMailboxClient({
      config: {
        enabled: true,
        spaceId,
        epoch,
        mailboxKind: 'relay',
        baseUrl: 'https://relay.test',
        epochKeyB64: encodeB64Url(epochKey),
        mobileDeviceId: 'mob-alias',
      },
      devicePriv: id.priv,
      devicePub: id.pub,
      devicePubB64: encodeB64Url(id.pub),
      fetchImpl,
    });

    const snap = await client.fetchSnapshotTasks();
    assert.deepEqual(snap.memberAliases, { 'host-win': '办公室主机' });

    const peers = await client.fetchPeerProfiles();
    assert.equal(peers.length, 1);
    assert.equal(peers[0].hostName, '办公室主机');
    assert.equal(peers[0].customName, '办公室主机');

    // Stale task.ownerHostName on Android widget must be overridden by live peer / memberAliases
    const projected = projectWidgetItems(
      [
        {
          id: 't-stale',
          title: '检查自定义名',
          status: 'running',
          source: 'local',
          priority: 2,
          ownerHostId: 'host-win',
          ownerHostName: 'WIN-DESKTOP-9X8K',
          updatedAt: '2026-12-20T12:01:00Z',
          createdAt: '2026-12-20T12:00:00Z',
        },
      ],
      new Date('2026-12-20T12:05:00Z'),
      peers,
      snap.memberAliases,
    );
    assert.equal(projected[0]?.ownerHostName, '办公室主机');
  });

  it('onRenameMember fallback preserves self host, routes, hostPubKey, readyStations, repoEntries and reverts hostName on alias clear', () => {
    const baseBootstrap: MobileBootstrapData = {
      hostId: 'host-self',
      hostName: 'WIN-SELF-OS',
      codeReviewEnabled: true,
      repos: [],
      stations: [],
      serverTimeMs: 1700000000000,
      memberAliases: { 'host-remote': '旧别名' },
      syncSpace: {
        spaceId: 'sp-1',
        groupEpoch: 3,
        mailboxKind: 'relay',
        relayUrl: 'https://relay.example.com',
        memberAliases: { 'host-remote': '旧别名' },
        members: [
          { hostId: 'host-self', hostName: 'WIN-SELF-OS', role: 'owner', online: true },
          { hostId: 'host-remote', hostName: 'MAC-MINI-OS', customName: '旧别名', role: 'member', online: true },
        ],
        peers: [
          {
            hostId: 'host-self',
            hostName: 'WIN-SELF-OS',
            hostPubKey: 'pub-self',
            online: true,
            activeRuns: 1,
            maxConcurrency: 4,
            readyStations: [{ id: 'claude', name: 'Claude', ready: true }],
            repoEntries: [{ canonicalId: 'git:starhelm', name: 'StarHelm' }],
            routes: [{ kind: 'lan', baseUrl: 'http://192.168.1.10:39081' }],
          },
          {
            hostId: 'host-remote',
            hostName: '旧别名',
            customName: '旧别名',
            hostPubKey: 'pub-remote',
            online: true,
            activeRuns: 2,
            maxConcurrency: 8,
            readyStations: [{ id: 'codex', name: 'Codex', ready: true }],
            repoEntries: [{ canonicalId: 'git:envdock', name: 'EnvDock' }],
            routes: [{ kind: 'relay', baseUrl: 'https://relay.example.com/h/host-remote' }],
          },
        ],
      },
    };

    // 1) Legacy desktop response with syncStatus.peers (stripped schema, missing self host/routes/hostPubKey/readyStations/repoEntries)
    const renamed = applyRenameSyncMemberToBootstrap(baseBootstrap, 'host-remote', '客厅工作站', {
      ok: true,
      syncStatus: {
        hostId: 'host-self',
        hostName: 'WIN-SELF-OS',
        memberAliases: { 'host-remote': '客厅工作站' },
        peers: [{ hostId: 'host-remote', hostName: 'MAC-MINI-OS', online: true }],
        members: [
          { hostId: 'host-self', hostName: 'WIN-SELF-OS', role: 'owner', online: true },
          { hostId: 'host-remote', hostName: 'MAC-MINI-OS', customName: '客厅工作站', role: 'member', online: true },
        ],
      },
    });
    assert.ok(renamed?.syncSpace);
    assert.equal(renamed.syncSpace.peers.length, 2, 'must preserve self host peer');
    const selfPeer = renamed.syncSpace.peers.find(p => p.hostId === 'host-self');
    const remotePeer = renamed.syncSpace.peers.find(p => p.hostId === 'host-remote');
    assert.ok(selfPeer && remotePeer);
    assert.equal(selfPeer.hostPubKey, 'pub-self');
    assert.deepEqual(selfPeer.routes, [{ kind: 'lan', baseUrl: 'http://192.168.1.10:39081' }]);
    assert.equal(remotePeer.hostName, '客厅工作站');
    assert.equal(remotePeer.customName, '客厅工作站');
    assert.equal(remotePeer.hostPubKey, 'pub-remote');
    assert.deepEqual(remotePeer.routes, [{ kind: 'relay', baseUrl: 'https://relay.example.com/h/host-remote' }]);
    assert.deepEqual(remotePeer.readyStations, [{ id: 'codex', name: 'Codex', ready: true }]);
    assert.deepEqual(remotePeer.repoEntries, [{ canonicalId: 'git:envdock', name: 'EnvDock' }]);

    // 2) Clearing alias (`customName === ''`) with Go omitempty omitting memberAliases reverts peer.hostName to member.hostName
    const cleared = applyRenameSyncMemberToBootstrap(renamed, 'host-remote', '', {
      ok: true,
      syncStatus: {
        hostId: 'host-self',
        hostName: 'WIN-SELF-OS',
        peers: [{ hostId: 'host-remote', hostName: 'MAC-MINI-OS', online: true }],
        members: [
          { hostId: 'host-self', hostName: 'WIN-SELF-OS', role: 'owner', online: true },
          { hostId: 'host-remote', hostName: 'MAC-MINI-OS', role: 'member', online: true },
        ],
      },
    });
    assert.ok(cleared?.syncSpace);
    assert.deepEqual(cleared.memberAliases, {});
    assert.deepEqual(cleared.syncSpace.memberAliases, {});
    const clearedRemote = cleared.syncSpace.peers.find(p => p.hostId === 'host-remote');
    assert.ok(clearedRemote);
    assert.equal(clearedRemote.hostName, 'MAC-MINI-OS');
    assert.equal(clearedRemote.customName, undefined);
    assert.equal(clearedRemote.hostPubKey, 'pub-remote');
    assert.deepEqual(clearedRemote.routes, [{ kind: 'relay', baseUrl: 'https://relay.example.com/h/host-remote' }]);
    assert.deepEqual(clearedRemote.readyStations, [{ id: 'codex', name: 'Codex', ready: true }]);
    assert.deepEqual(clearedRemote.repoEntries, [{ canonicalId: 'git:envdock', name: 'EnvDock' }]);

    // PairedHostRecord also reverts cleanly to member.hostName when alias is cleared
    const hosts: PairedHostRecord[] = [
      {
        hostId: 'host-remote',
        hostName: '客厅工作站',
        hostPubKey: 'pub-remote',
        deviceId: 'dev-1',
        relayUrl: 'https://relay.example.com',
        lastRoutes: [],
      },
    ];
    const revertedHosts = applyRenameSyncMemberToHosts(hosts, 'host-remote', '', { ok: true }, renamed.syncSpace);
    assert.equal(revertedHosts[0].hostName, 'MAC-MINI-OS');

    // 3) Modern desktop returning typed `res.syncSpace` updates `prev.syncSpace` directly
    const modern = applyRenameSyncMemberToBootstrap(baseBootstrap, 'host-self', '主力开发机', {
      ok: true,
      syncSpace: {
        ...baseBootstrap.syncSpace!,
        memberAliases: { 'host-self': '主力开发机', 'host-remote': '旧别名' },
        peers: baseBootstrap.syncSpace!.peers.map(p =>
          p.hostId === 'host-self' ? { ...p, hostName: '主力开发机', customName: '主力开发机' } : p,
        ),
      },
    });
    assert.equal(modern?.hostName, '主力开发机');
    assert.equal(modern?.syncSpace?.peers.find(p => p.hostId === 'host-self')?.hostName, '主力开发机');
    assert.equal(modern?.syncSpace?.peers.find(p => p.hostId === 'host-self')?.hostPubKey, 'pub-self');
  });
});
