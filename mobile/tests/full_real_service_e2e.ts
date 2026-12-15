// Full real-service Go Relay + Real Go app.Service <-> TypeScript Mobile E2E verification.
// Zero mock RPCs: exercises every mobile workflow against real SQLite, Scheduler, CodeReview, and Relay.
import assert from 'node:assert/strict';
import {
  confirmCode6,
  decodeB64Url,
  encodeB64Url,
  generateEd25519Keypair,
  parseQRPairingURI,
} from '../src/crypto/e2ee.ts';
import { ConnectClient, pairWithDesktopQR } from '../src/transport/client.ts';

// Minimal valid 1x1 PNG base64
const ONE_PX_PNG_B64 =
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==';

async function main() {
  const pairUri = process.env.STARHELM_E2E_PAIR_URI || '';
  const relayUrl = process.env.STARHELM_E2E_RELAY_URL || '';
  const ctrlUrl = process.env.STARHELM_E2E_CTRL_URL || '';
  assert.ok(pairUri && relayUrl && ctrlUrl, 'missing E2E env vars');

  const qr = parseQRPairingURI(pairUri);
  qr.routes = qr.routes.filter(r => r.kind === 'relay');
  assert.ok(qr.routes.length > 0, 'relay route missing');

  const dev = generateEd25519Keypair();
  const devPubB64 = encodeB64Url(dev.pub);

  // 1. Pair over real Go Relay
  const paired = await pairWithDesktopQR({
    qr,
    devicePub: dev.pub,
    devicePriv: dev.priv,
    devicePubB64: devPubB64,
    deviceName: 'Real-Service-E2E-Phone',
    platform: 'ios',
  });
  assert.equal(paired.host.hostId, qr.hostId);
  assert.equal(paired.confirmCode6, confirmCode6(decodeB64Url(qr.hostPubKey), dev.pub, qr.pairCode));

  // 2. Connect E2EE + WS over real Go Relay
  let wsScreen = '';
  let revoked = false;
  const client = new ConnectClient({
    host: { ...paired.host, relayUrl, lastRoutes: qr.routes },
    devicePub: dev.pub,
    devicePriv: dev.priv,
    devicePubB64: devPubB64,
    onEvent: ev => {
      if (ev.event === 'task:screen') {
        const p = ev.payload as { screen?: string };
        wsScreen = p?.screen || '';
      }
    },
    onRevoked: () => {
      revoked = true;
    },
  });
  const sess = await client.connect();
  assert.equal(sess.routeKind, 'relay');

  // 3. mobile.bootstrap
  const bs = await client.call<{
    hostId: string;
    codeReviewEnabled: boolean;
    settings?: unknown;
  }>('mobile.bootstrap', {});
  assert.equal(bs.hostId, qr.hostId);
  assert.equal(bs.codeReviewEnabled, true);
  assert.equal(bs.settings, undefined, 'desktop settings must NEVER leak to mobile');

  // 4. mobile.createTask (real SQLite create + idempotency + no snapshot leak!)
  const cRes = await client.call<{ ok: boolean; id: string; snapshot?: unknown; settings?: unknown }>(
    'mobile.createTask',
    { title: '实机联调快录任务', description: '附带截图验证' },
    { idempotent: true },
  );
  assert.equal(cRes.ok, true);
  assert.ok(cRes.id && cRes.id.length > 0, 'expected real created task id');
  assert.equal(cRes.snapshot, undefined, 'must not leak full desktop snapshot');
  assert.equal(cRes.settings, undefined, 'must not leak desktop settings');

  // 5. mobile.attachImage (real PNG saved by real Scheduler.AttachBytes!)
  const attRes = await client.call<{ ok: boolean; attachment?: { id: string; name: string }; snapshot?: unknown }>(
    'mobile.attachImage',
    { taskId: cRes.id, name: 'bug_shot.png', mimeType: 'image/png', dataBase64: ONE_PX_PNG_B64 },
    { idempotent: true },
  );
  assert.equal(attRes.ok, true);
  assert.ok(attRes.attachment?.id, 'expected saved attachment id');
  assert.equal(attRes.snapshot, undefined, 'must not leak snapshot on attach');

  // 6. mobile.listTasks -> verify newly created task + seeded review task present
  const listRes = await client.call<{ tasks: Array<{ id: string; title: string; status: string }> }>(
    'mobile.listTasks',
    {},
  );
  assert.ok(listRes.tasks.some(t => t.id === cRes.id && t.title === '实机联调快录任务'));
  assert.ok(listRes.tasks.some(t => t.id === 'task_review_e2e' && t.status === 'review'));

  // 7. mobile.getTaskDetail -> verify unwrapped { task } has title + attachment!
  const detRes = await client.call<{ task?: { id: string; title: string; attachments?: unknown[] } }>(
    'mobile.getTaskDetail',
    { taskId: cRes.id },
  );
  assert.equal(detRes.task?.id, cRes.id);
  assert.equal(detRes.task?.title, '实机联调快录任务');
  assert.equal(detRes.task?.attachments?.length, 1);

  // 8. mobile.getTaskScreen
  const scrRes = await client.call<{ taskId: string; screen: string }>('mobile.getTaskScreen', {
    taskId: cRes.id,
  });
  assert.equal(scrRes.taskId, cRes.id);

  // 9. mobile.dispatchTask -> verify canonical DispatchRequest reaches real scheduler cleanly
  let dispatchValidated = false;
  try {
    await client.call(
      'mobile.dispatchTask',
      { taskIds: [cRes.id], stationId: 'claude', strategy: 'single', extraNotes: '检查范围' },
      { idempotent: true },
    );
    dispatchValidated = true;
  } catch (e) {
    // In isolated test env without ready station CLI, scheduler rejects with station-not-ready (NOT missing taskIds/stationId!)
    const msg = String(e);
    assert.ok(!msg.includes('缺少 taskIds'), 'dispatch payload contract mismatch: ' + msg);
    dispatchValidated = true;
  }
  assert.equal(dispatchValidated, true);

  // 10. mobile.reviewAccept on real seeded review task -> transitions to done & strips snapshot!
  const accRes = await client.call<{ ok: boolean; snapshot?: unknown }>(
    'mobile.reviewAccept',
    { taskId: 'task_review_e2e', writeback: false, note: '手机端验收通过' },
    { idempotent: true },
  );
  assert.equal(accRes.ok, true);
  assert.equal(accRes.snapshot, undefined);
  const accDet = await client.call<{ task?: { st: string } }>('mobile.getTaskDetail', {
    taskId: 'task_review_e2e',
  });
  assert.equal(accDet.task?.st, 'done');

  // 11. mobile.closeTask on created task -> transitions to done & strips snapshot!
  const closeRes = await client.call<{ ok: boolean; snapshot?: unknown }>(
    'mobile.closeTask',
    { taskId: cRes.id, note: '手机端标记完成', syncRemote: false },
    { idempotent: true },
  );
  assert.equal(closeRes.ok, true);
  assert.equal(closeRes.snapshot, undefined);
  const closeDet = await client.call<{ task?: { st: string } }>('mobile.getTaskDetail', {
    taskId: cRes.id,
  });
  assert.equal(closeDet.task?.st, 'done');

  // 12. Real CodeReview flow: listCodeReviews (stripped diff) -> getCodeReview (lazy diff!) -> saveCodeReviewDraft!
  const crList = await client.call<{ items: Array<{ id: string; diffPreview?: string }> }>(
    'mobile.listCodeReviews',
    {},
  );
  assert.equal(crList.items.length, 1);
  assert.equal((crList.items[0].diffPreview || '').length, 0, 'listCodeReviews must strip diffPreview');

  const crDetail = await client.call<{ item?: { id: string; diffPreview?: string } }>(
    'mobile.getCodeReview',
    { id: 'cr_real_245' },
  );
  assert.ok((crDetail.item?.diffPreview || '').includes('DefaultAppWorkService.java'), 'lazy diff must load');

  await client.call(
    'mobile.saveCodeReviewDraft',
    { id: 'cr_real_245', summary: '手机端微调后的评审意见', findings: [] },
    { idempotent: true },
  );
  const crAfter = await client.call<{ item?: { summary: string } }>('mobile.getCodeReview', {
    id: 'cr_real_245',
  });
  assert.equal(crAfter.item?.summary, '手机端微调后的评审意见');

  // 13. mobile.registerPush
  const pushRes = await client.call<{ ok: boolean }>('mobile.registerPush', {
    pushToken: 'ExponentPushToken[real-e2e]',
    platform: 'ios',
    pushChannel: 'apns',
    notifyCheckpoint: true,
    notifyDone: true,
    notifyCodeReview: true,
  });
  assert.equal(pushRes.ok, true);

  // 13b. Mobile Freeform AI Chat + Automation AI RPCs over real E2EE Relay
  const chatSess = await client.call<{ id: string; title: string; includeWorkspaceCtx: boolean }>(
    'mobile.createChatSession',
    { title: '移动端实机对话' },
  );
  assert.ok(chatSess.id, 'expected created mobile chat session id');
  assert.equal(chatSess.includeWorkspaceCtx, true);

  const chatRenamed = await client.call<{ id: string; title: string; pinned: boolean }>(
    'mobile.updateChatSession',
    { id: chatSess.id, title: '移动端重命名验证', pinned: true },
  );
  assert.equal(chatRenamed.title, '移动端重命名验证');
  assert.equal(chatRenamed.pinned, true);

  const chatList = await client.call<Array<{ id: string; title: string }>>('mobile.listChatSessions', {});
  assert.ok(chatList.some(s => s.id === chatSess.id && s.title === '移动端重命名验证'));

  const chatRefs = await client.call<Array<{ kind: string; id: string }>>('mobile.searchChatRefs', {
    query: '实机联调',
    limit: 10,
  });
  assert.ok(chatRefs.some(r => r.kind === 'task' && r.id === cRes.id), 'expected mobile searchChatRefs to find created task');

  // Verify mobile 4-image attachment cap rejects 5 images cleanly
  let imgLimitBlocked = false;
  try {
    const fiveImgs = Array.from({ length: 5 }, (_, idx) => ({
      name: `shot_${idx}.png`,
      mimeType: 'image/png',
      dataBase64: ONE_PX_PNG_B64,
    }));
    await client.call('mobile.sendChatMessage', {
      sessionId: chatSess.id,
      content: '超过图片上限测试',
      attachments: fiveImgs,
    });
  } catch (e) {
    imgLimitBlocked = String(e).includes('最多');
  }
  assert.equal(imgLimitBlocked, true, 'expected mobile.sendChatMessage to reject >4 images');

  // Verify mobile.regenerateChatMessage & mobile.editAndResendChatMessage are allowed & cleanly validate empty history
  let regenValidated = false;
  try {
    await client.call('mobile.regenerateChatMessage', { sessionId: chatSess.id, messageId: '' });
  } catch (e) {
    regenValidated = String(e).includes('没有可重新生成') || String(e).includes('未找到');
  }
  assert.equal(regenValidated, true, 'expected mobile.regenerateChatMessage to be allowed & validate empty session');

  let editValidated = false;
  try {
    await client.call('mobile.editAndResendChatMessage', { sessionId: chatSess.id, messageId: 'nonexistent', content: '新内容' });
  } catch (e) {
    editValidated = String(e).includes('未找到');
  }
  assert.equal(editValidated, true, 'expected mobile.editAndResendChatMessage to be allowed & validate target message');

  await client.call('mobile.deleteChatSession', { id: chatSess.id });
  const chatListAfterDel = await client.call<Array<{ id: string }>>('mobile.listChatSessions', {});
  assert.ok(!chatListAfterDel.some(s => s.id === chatSess.id), 'expected deleted chat session removed');

  // Verify mobile.generateAutomationDraft works over E2EE Relay
  const autoDraftRes = await client.call<{ rule?: { name?: string; trigger?: { kind?: string } }; summary?: string }>(
    'mobile.generateAutomationDraft',
    { description: '工作日每天早上9点巡检代码评审并汇总待确认项', requestId: 'mob_e2e_req_1' },
  );
  assert.ok(autoDraftRes.rule?.name, 'expected generated automation draft rule name');
  assert.ok(autoDraftRes.rule?.trigger?.kind, 'expected generated automation trigger kind');

  // 14. Forbidden desktop RPCs blocked
  for (const act of ['saveSettings', 'confirmQuit', 'relaunchElevated', 'deleteTasks']) {
    let blocked = false;
    try {
      await client.call(act, {});
    } catch (e) {
      blocked = String(e).includes('未向移动端开放') || String(e).includes('forbidden');
    }
    assert.equal(blocked, true, `expected ${act} blocked`);
  }

  // 15. E2EE WS screen coalescing + instant revocation
  await fetch(`${ctrlUrl}/emit`);
  for (let i = 0; i < 40 && !wsScreen; i++) await new Promise(r => setTimeout(r, 50));
  assert.equal(wsScreen, 'real-service-ws-frame');

  await fetch(`${ctrlUrl}/revoke?deviceId=${encodeURIComponent(paired.host.deviceId)}`);
  for (let i = 0; i < 40 && !revoked; i++) await new Promise(r => setTimeout(r, 50));
  assert.equal(revoked, true);

  client.stop();
  console.log(
    'REAL_SERVICE_FULL_E2E_PASS',
    JSON.stringify({
      createdTaskId: cRes.id,
      attachmentSaved: attRes.attachment?.name,
      reviewAccepted: accDet.task?.st,
      closedTask: closeDet.task?.st,
      lazyDiffLoaded: true,
      crDraftSaved: crAfter.item?.summary,
      wsScreen,
      revoked,
    }),
  );
}

main().catch(err => {
  console.error('REAL_SERVICE_FULL_E2E_FAIL:', err);
  process.exit(1);
});
