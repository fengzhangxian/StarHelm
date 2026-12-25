// StarHelm Desktop Settings & Workspace Module: Distributed Multi-Device Sync
// Renders Settings -> 多端同步 tab, 2-step multi-PC handshake (Host B identity + Host A approval/pairing),
// Dry-Run merge preview, 24-word recovery phrase card, credential sync 2nd-confirm gate,
// machine clone dialog, mailbox migration, and remote-task handoff helpers.
(() => {
  'use strict';

  const C = () => window.StarHelmCore;
  const esc = s => (C()?.esc ? C().esc(s) : String(s ?? '').replace(/[&<>"']/g, m => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[m])));

  const DEFAULT_SYNC = {
    enabled: false,
    mailboxKind: 'relay',
    relayUrl: '',
    webdavUrl: '',
    webdavUsername: '',
    webdavPassword: '',
    preferIntakeHost: false,
    syncCredentials: false,
    autoDeltaOnPause: true,
    enableLanHotSync: true,
    attachmentMaxAgeDay: 30,
  };

  const S = {
    status: null,
    pairing: null,
    pairPanelOpen: false,
    pairCountdownTimer: null,
    joinIdentity: null,
    loadingJoinIdentity: false,
    joinIdentityError: '',
    recoveryPhrase: '',
    dryRun: null,
    pendingJoinInput: null,
    joinMode: 'create', // create | join | recover
    busy: false,
    busyAction: '', // create | preview | join | recover | sync | compact | scan | approve | pair | migrate | revoke | clone
    statusGen: 0,
    refreshReqSeq: 0,
    spaceUsage: null,
    spaceUsageLoading: false,
    spaceUsageLoadingGen: -1,
    spaceUsageReqSeq: 0,
    spaceUsageSpaceId: '',
    spaceUsageFetchedAt: 0,
    optionBusyByKey: Object.create(null),
    optionSeqByKey: Object.create(null),
    revokingHostId: '',
    renamingHostId: '',
    renamingDraft: '',
    renamingSaving: false,
    imeComposing: false,
    lastCompositionEndAt: 0,
    settingPreferredBusy: false,
    migrateOpen: false,
    draftMailboxKind: null,
    multiUpdate: null,
    multiUpdateChecking: false,
    multiUpdateTriggering: false,
    multiUpdateHostBusyId: '',
    multiUpdateHostFeedback: Object.create(null), // hostId -> { status, channel, message, error, at }
    multiUpdateConfirmOpen: false,
    multiUpdatePollTimer: null,
    multiUpdatePollTicks: 0,
    multiUpdatePollGen: 0,
    remoteScreenByTask: Object.create(null),
    remoteLastScreenText: Object.create(null),
    remoteLastSeqByTask: Object.create(null),
    remoteLastChangeAt: Object.create(null),
    remoteBurstUntil: Object.create(null),
    remoteInputNudgeAt: Object.create(null),
    remoteStreamActiveByTask: Object.create(null),
    remoteStreamLastAt: Object.create(null),
    remotePollTaskId: '',
    remotePollTimer: null,
    remotePollCurrentDelayMs: 0,
    remoteNudgeTimer: null,
    remotePollInFlight: false,
    remotePollInFlightGen: 0,
    remotePollGen: 0,
    drafts: {
      enabled: null,
      inviteToken: '',
      joinUri: '',
      approveReqCode: '',
      recoverPhrase: '',
      migKind: 'relay',
      migUrl: '',
      migInviteToken: '',
      migWebdavUser: '',
      migPass: '',
      relayUrl: null,
      webdavUrl: null,
      webdavUsername: null,
      webdavPassword: '',
    },
  };

  function getSyncView(cfg) {
    const raw = (cfg && cfg.sync && typeof cfg.sync === 'object') ? cfg.sync : {};
    const baseRelay = String(raw.relayUrl || cfg?.connect?.relayUrl || '').trim().replace(/\/+$/, '');
    const baseWebdav = String(raw.webdavUrl || '').trim().replace(/\/+$/, '');
    return {
      ...DEFAULT_SYNC,
      ...raw,
      enabled: S.drafts.enabled !== null ? Boolean(S.drafts.enabled) : Boolean(raw.enabled ?? DEFAULT_SYNC.enabled),
      mailboxKind: S.draftMailboxKind || raw.mailboxKind || DEFAULT_SYNC.mailboxKind,
      relayUrl: S.drafts.relayUrl !== null ? S.drafts.relayUrl : baseRelay,
      webdavUrl: S.drafts.webdavUrl !== null ? S.drafts.webdavUrl : baseWebdav,
      webdavUsername: S.drafts.webdavUsername !== null ? S.drafts.webdavUsername : String(raw.webdavUsername || ''),
      webdavPassword: S.drafts.webdavPassword || '',
    };
  }

  function ensureDraftSync(cfg) {
    if (!cfg.sync || typeof cfg.sync !== 'object') {
      cfg.sync = { ...DEFAULT_SYNC };
    }
    return cfg.sync;
  }

  function fmtBytes(n) {
    const v = Number(n) || 0;
    if (v < 1024) return `${v} B`;
    if (v < 1024 * 1024) return `${(v / 1024).toFixed(1)} KB`;
    if (v < 1024 * 1024 * 1024) return `${(v / (1024 * 1024)).toFixed(1)} MB`;
    return `${(v / (1024 * 1024 * 1024)).toFixed(2)} GB`;
  }

  function relTime(iso) {
    if (!iso) return '尚未同步';
    const t = Date.parse(iso);
    if (!Number.isFinite(t)) return '';
    const diff = Math.max(0, Math.floor((Date.now() - t) / 1000));
    if (diff < 60) return '刚刚';
    if (diff < 3600) return `${Math.floor(diff / 60)} 分钟前`;
    if (diff < 86400) return `${Math.floor(diff / 3600)} 小时前`;
    return `${Math.floor(diff / 86400)} 天前`;
  }

  function fmtRemaining(iso) {
    if (!iso) return '';
    const rem = Math.max(0, Math.floor((Date.parse(iso) - Date.now()) / 1000));
    if (rem <= 0) return '已过期';
    const m = Math.floor(rem / 60);
    const s = rem % 60;
    return `${m}:${String(s).padStart(2, '0')}`;
  }

  function stateMeta(st) {
    const state = st?.state || (st?.enabled ? 'idle' : 'disabled');
    const map = {
      disabled: { text: '未开启', navText: '未开启', dot: 'muted', cls: '' },
      idle: { text: st?.spaceId ? '已同步' : '已开启', navText: st?.spaceId ? '已同步' : '已开启', dot: 'ok', cls: 'is-ok' },
      syncing: { text: '同步中', navText: '同步中', dot: 'ok', cls: 'is-ok' },
      offline: { text: '离线暂存', navText: '离线暂存', dot: 'warn', cls: 'is-warn' },
      quota_exceeded: { text: '空间已满', navText: '空间已满', dot: 'warn', cls: 'is-warn' },
      frozen: { text: '已冻结', navText: '已冻结', dot: 'warn', cls: 'is-warn' },
      clone_conflict: { text: '检测到目录拷贝', navText: '目录冲突', dot: 'warn', cls: 'is-warn' },
      upgrade_required: { text: '需要升级版本', navText: '需升级', dot: 'warn', cls: 'is-warn' },
      error: { text: '异常', navText: '异常', dot: 'err', cls: 'is-err' },
    };
    return map[state] || map.disabled;
  }

  function renderNavBadge(st) {
    const cur = S.status || st || { enabled: false, state: 'disabled' };
    const m = stateMeta(cur);
    return `<span class="s-nav-badge ${m.cls}"><i class="s-dot ${m.dot}"></i>${esc(m.navText)}</span>`;
  }

  function renderStatusBar(st) {
    const btn = document.getElementById('sbSyncStatus');
    if (!btn) return;
    const cur = (st && typeof st === 'object') ? st : (S.status || C()?.ui?.snap?.syncStatus || null);
    const rawState = String(cur?.state || (cur?.enabled ? 'idle' : 'disabled'));
    const effectiveState = cur?.cloneNotice ? 'clone_conflict' : rawState;
    const alertStates = new Set(['error', 'frozen', 'clone_conflict', 'quota_exceeded', 'upgrade_required', 'offline', 'syncing']);
    const visible = Boolean(cur && (cur.enabled || alertStates.has(effectiveState)));

    if (!visible) {
      if (btn.dataset.sig !== 'hidden') {
        btn.dataset.sig = 'hidden';
        btn.style.display = 'none';
        btn.innerHTML = '';
        btn.removeAttribute('title');
      }
      return;
    }

    const members = Array.isArray(cur.members) ? cur.members : [];
    const peers = Array.isArray(cur.peers) ? cur.peers : [];
    const peerByID = new Map(peers.map(p => [p.hostId, p]));
    const onlineNames = [];
    const seenIds = new Set();
    const statusSnap = { syncStatus: cur };
    for (const m of members) {
      if (!m || !m.hostId) continue;
      seenIds.add(m.hostId);
      const peer = peerByID.get(m.hostId);
      const isSelf = Boolean(cur.hostId && m.hostId === cur.hostId);
      if (isSelf || Boolean(peer?.online)) {
        const name = resolveCustomHostName(m.hostId, statusSnap, m.hostName || peer?.hostName) || m.hostId;
        onlineNames.push(isSelf ? `${name}（本机）` : name);
      }
    }
    for (const p of peers) {
      if (!p || !p.hostId || seenIds.has(p.hostId)) continue;
      if (p.online || (cur.hostId && p.hostId === cur.hostId)) {
        seenIds.add(p.hostId);
        const isSelf = Boolean(cur.hostId && p.hostId === cur.hostId);
        const name = resolveCustomHostName(p.hostId, statusSnap, p.hostName) || p.hostId;
        onlineNames.push(isSelf ? `${name}（本机）` : name);
      }
    }
    const onlineCount = onlineNames.length;
    const pendingCount = Number(cur.pendingOps ?? cur.pendingCount ?? 0) || 0;

    let dot = 'ok';
    let tone = 'is-ok';
    let label = '多端同步 · 已同步';
    let statusDesc = '已同步';

    switch (effectiveState) {
      case 'syncing':
        dot = 'warn pulse';
        tone = 'is-syncing';
        label = pendingCount > 0 ? `多端同步 · 待传 ${pendingCount}` : '多端同步 · 同步中';
        statusDesc = '同步中';
        break;
      case 'idle':
        dot = 'ok';
        tone = 'is-ok';
        if (onlineCount >= 2) {
          label = `多端同步 · ${onlineCount} 台在线`;
          statusDesc = `已同步（${onlineCount} 台在线）`;
        } else if (cur.spaceId) {
          label = '多端同步 · 已同步';
          statusDesc = '已同步';
        } else {
          dot = 'muted';
          tone = 'is-muted';
          label = '多端同步 · 待配置';
          statusDesc = '已开启（待创建或加入空间）';
        }
        break;
      case 'frozen':
        dot = 'err';
        tone = 'is-err';
        label = '多端同步 · 已冻结';
        statusDesc = '空间已冻结';
        break;
      case 'quota_exceeded':
        dot = 'warn';
        tone = 'is-warn';
        label = '多端同步 · 空间已满';
        statusDesc = '同步空间容量已满';
        break;
      case 'clone_conflict':
        dot = 'err pulse';
        tone = 'is-err';
        label = '多端同步 · 克隆冲突';
        statusDesc = '检测到目录克隆冲突，需确认设备身份';
        break;
      case 'upgrade_required':
        dot = 'warn';
        tone = 'is-warn';
        label = '多端同步 · 需升级';
        statusDesc = '需要升级星舵客户端版本';
        break;
      case 'offline':
        dot = 'muted';
        tone = 'is-muted';
        label = pendingCount > 0 ? `多端同步 · 离线 (待传 ${pendingCount})` : '多端同步 · 离线';
        statusDesc = '离线暂存';
        break;
      case 'error':
      default:
        dot = 'err pulse';
        tone = 'is-err';
        label = '多端同步 · 异常';
        statusDesc = '同步异常';
        break;
    }

    const tipLines = [`多端同步 · ${statusDesc}`];
    if (cur.spaceId) {
      tipLines.push(`空间 ID：${cur.spaceId}${cur.groupEpoch ? ` · Epoch #${cur.groupEpoch}` : ''}`);
    } else if (cur.groupEpoch) {
      tipLines.push(`Epoch：#${cur.groupEpoch}`);
    }
    if (members.length > 0 || onlineCount > 0) {
      const countPart = members.length > 0 ? `${onlineCount}/${members.length} 台在线` : `${onlineCount} 台在线`;
      const namesPart = onlineNames.length > 0 ? `：${onlineNames.join('、')}` : '';
      tipLines.push(`在线成员（${countPart}）${namesPart}`);
    }
    tipLines.push(`待上传变更：${pendingCount}`);
    if (cur.lastSyncAt) {
      tipLines.push(`最近同步：${relTime(cur.lastSyncAt)}`);
    }
    if (cur.lastError) {
      tipLines.push(`最近错误：${cur.lastError}`);
    }
    tipLines.push('点击打开「多端同步」设置');
    const title = tipLines.join('\n');

    const sig = `${tone}|${dot}|${label}|${title}`;
    if (btn.dataset.sig === sig && btn.style.display !== 'none') return;
    btn.dataset.sig = sig;
    btn.className = `st-item st-sync-btn ${tone}`;
    btn.title = title;
    btn.setAttribute('aria-label', label);
    btn.innerHTML = `<i class="s-dot ${dot}" aria-hidden="true"></i><span>${esc(label)}</span>`;
    btn.style.display = 'inline-flex';
  }

  function isSettingsModalOpen() {
    return Boolean(document.getElementById('settingsModal')?.classList.contains('open'));
  }

  function isSettingsSyncTabOpen() {
    return isSettingsModalOpen() && C()?.ui?.settingsTab === 'sync';
  }

  function isEditingInSettingsPane() {
    const ae = document.activeElement;
    if (!ae || !(ae instanceof HTMLElement)) return false;
    if (!ae.closest('#settingsPane')) return false;
    const tag = ae.tagName;
    return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || ae.isContentEditable;
  }

  function updateStatusChromeInPlace(st) {
    const m = stateMeta(st);
    const paneBadge = document.getElementById('syncPaneStatusBadge');
    if (paneBadge) {
      paneBadge.className = `s-nav-badge ${m.cls}`.trim();
      paneBadge.innerHTML = `<i class="s-dot ${m.dot}"></i>${esc(m.text)}${st?.pendingOps > 0 ? ` · 待传 ${st.pendingOps}` : ''}`;
    }
    const navBtn = document.querySelector('#settingsNav [data-stab="sync"]');
    if (navBtn) {
      const oldBadge = navBtn.querySelector('.s-nav-badge');
      const tmp = document.createElement('div');
      tmp.innerHTML = renderNavBadge(st);
      const nextBadge = tmp.firstElementChild;
      if (nextBadge) {
        if (oldBadge) oldBadge.replaceWith(nextBadge);
        else navBtn.appendChild(nextBadge);
      }
    }
  }

  function rerender(skipCapture = false) {
    window.dispatchEvent(new CustomEvent('starhelm:rerender-settings', { detail: { skipCapture: Boolean(skipCapture) } }));
  }

  async function copyText(text, okMsg) {
    const core = C();
    const val = String(text || '');
    if (!val) return;
    try {
      if (core?.copyTextSafe) {
        await core.copyTextSafe(val);
      } else if (navigator.clipboard?.writeText) {
        await navigator.clipboard.writeText(val);
      } else {
        throw new Error('剪贴板不可用');
      }
      if (okMsg) core?.toast?.(okMsg, 'ok');
    } catch (err) {
      core?.toast?.('复制失败：' + (err?.message || err), 'warn');
    }
  }

  function clearPairCountdown() {
    if (S.pairCountdownTimer) {
      clearInterval(S.pairCountdownTimer);
      S.pairCountdownTimer = null;
    }
  }

  function stopMultiUpdatePolling() {
    S.multiUpdatePollGen += 1;
    if (S.multiUpdatePollTimer) {
      clearInterval(S.multiUpdatePollTimer);
      S.multiUpdatePollTimer = null;
    }
    S.multiUpdatePollTicks = 0;
    S.multiUpdatePollInFlight = false;
  }

  function hasActiveMultiUpdateProgress() {
    const activeStates = new Set(['downloading', 'installing', 'restarting', 'queued_mailbox']);
    const peers = Array.isArray(S.multiUpdate?.peers) ? S.multiUpdate.peers : [];
    for (const p of peers) {
      if (p && activeStates.has(String(p.updateState || '').toLowerCase())) return true;
    }
    const statusPeers = Array.isArray(S.status?.peers) ? S.status.peers : [];
    for (const p of statusPeers) {
      if (p && activeStates.has(String(p.updateState || '').toLowerCase())) return true;
    }
    for (const hid of Object.keys(S.multiUpdateHostFeedback)) {
      const fb = S.multiUpdateHostFeedback[hid];
      if (fb && activeStates.has(String(fb.status || '').toLowerCase()) && (Date.now() - Number(fb.at || 0)) < 4 * 60 * 1000) {
        return true;
      }
    }
    return false;
  }

  function canSelfAutoInstall(core) {
    const upd = (core || C())?.ui?.updateInfo;
    if (!upd) return true;
    return Boolean(upd.assetUrl) && upd.installKind !== 'browser_only';
  }

  function reconcileMultiUpdateFeedback(res) {
    const peers = Array.isArray(res?.peers) ? res.peers : [];
    const now = Date.now();
    const activeLiveStates = new Set(['downloading', 'installing', 'restarting']);
    for (const p of peers) {
      if (!p?.hostId) continue;
      const fb = S.multiUpdateHostFeedback[p.hostId];
      if (!fb) continue;
      const fbAt = Number(fb.at || 0);
      const fbStatus = String(fb.status || '').toLowerCase();
      const liveState = String(p.updateState || '').toLowerCase();
      const backendUpdatedMs = Date.parse(p.updateUpdatedAt || '') || 0;
      if (!p.needsUpdate || (fbAt > 0 && (now - fbAt) >= 5 * 60 * 1000)) {
        delete S.multiUpdateHostFeedback[p.hostId];
        continue;
      }
      if (activeLiveStates.has(liveState)) {
        delete S.multiUpdateHostFeedback[p.hostId];
        continue;
      }
      if (fbStatus === 'downloading' || fbStatus === 'queued_mailbox') {
        if (backendUpdatedMs > 0 && backendUpdatedMs > fbAt + 2000 && liveState && liveState !== 'idle') {
          delete S.multiUpdateHostFeedback[p.hostId];
        }
      } else if (fbStatus !== 'manual_install' && liveState && liveState !== 'idle') {
        delete S.multiUpdateHostFeedback[p.hostId];
      }
    }
  }

  function onUpdateProgress(payload) {
    if (!payload || typeof payload !== 'object') return;
    const selfHostId = String(S.status?.hostId || S.multiUpdate?.peers?.find(p => p.isSelf)?.hostId || '').trim();
    const stg = String(payload.stage || '').toLowerCase();
    const pct = Math.max(0, Math.min(100, Number(payload.percent) || 0));
    if (selfHostId) {
      if (stg === 'downloading') {
        S.multiUpdateHostFeedback[selfHostId] = {
          status: 'downloading',
          channel: 'local',
          progress: pct,
          message: String(payload.message || '正在下载本机更新…'),
          at: Date.now(),
        };
      } else if (stg === 'verifying' || stg === 'extracting' || stg === 'installing') {
        S.multiUpdateHostFeedback[selfHostId] = {
          status: 'installing',
          channel: 'local',
          progress: 100,
          message: String(payload.message || '正在安装本机更新…'),
          at: Date.now(),
        };
      } else if (stg === 'manual_install' || (stg === 'done' && payload.needExit === false)) {
        S.multiUpdateHostFeedback[selfHostId] = {
          status: 'manual_install',
          channel: 'local',
          progress: 100,
          message: String(payload.message || '已打开安装包，请按系统提示完成安装'),
          at: Date.now(),
        };
      } else if (stg === 'done') {
        S.multiUpdateHostFeedback[selfHostId] = {
          status: 'restarting',
          channel: 'local',
          progress: 100,
          message: String(payload.message || '安装重启中…'),
          at: Date.now(),
        };
      } else if (stg === 'error') {
        const msg = String(payload.message || '本机更新失败');
        S.multiUpdateHostFeedback[selfHostId] = {
          status: 'failed',
          channel: 'local',
          message: msg,
          error: msg,
          at: Date.now(),
        };
      }
    }
    if (isSettingsSyncTabOpen() && !isEditingInSettingsPane()) {
      const hasFill = Boolean(document.querySelector('#settingsPane [data-multi-self-prog-fill]'));
      const needsBar = stg === 'downloading' || stg === 'verifying' || stg === 'extracting' || stg === 'installing' || (stg === 'done' && payload.needExit !== false);
      if (needsBar !== hasFill || stg === 'manual_install' || stg === 'error' || stg === 'done') {
        rerender(true);
      }
    }
  }

  function startMultiUpdatePolling() {
    if (S.multiUpdatePollTimer) return;
    S.multiUpdatePollGen += 1;
    S.multiUpdatePollTicks = 0;
    S.multiUpdatePollInFlight = false;
    S.multiUpdatePollTimer = setInterval(async () => {
      const gen = S.multiUpdatePollGen;
      if (!isSettingsModalOpen() || !isSettingsSyncTabOpen()) {
        stopMultiUpdatePolling();
        return;
      }
      if (document.hidden || document.documentElement.dataset.winHidden === 'true') return;
      if (S.multiUpdatePollInFlight) return;
      S.multiUpdatePollTicks += 1;
      if (S.multiUpdatePollTicks > 200) {
        stopMultiUpdatePolling();
        return;
      }
      S.multiUpdatePollInFlight = true;
      try {
        const res = await C()?.callBackend?.('checkMultiHostUpdates', { pollOnly: true });
        if (gen !== S.multiUpdatePollGen || !isSettingsModalOpen() || !isSettingsSyncTabOpen()) {
          if (gen === S.multiUpdatePollGen) stopMultiUpdatePolling();
          return;
        }
        if (res && typeof res === 'object') {
          S.multiUpdate = res;
          syncMultiUpdateToApp(res);
          reconcileMultiUpdateFeedback(res);
          if (isSettingsSyncTabOpen() && !isEditingInSettingsPane()) rerender(true);
        }
      } catch (_) {
      } finally {
        if (gen === S.multiUpdatePollGen) S.multiUpdatePollInFlight = false;
      }
      if (gen !== S.multiUpdatePollGen || !isSettingsModalOpen() || !isSettingsSyncTabOpen()) {
        if (gen === S.multiUpdatePollGen) stopMultiUpdatePolling();
        return;
      }
      if (!hasActiveMultiUpdateProgress()) {
        stopMultiUpdatePolling();
      }
    }, 1500);
  }

  function syncMultiUpdateToApp(res) {
    const core = C();
    if (!core?.ui || !res) return;
    core.ui.multiUpdateInfo = res;
    const dot = document.getElementById('railUpdateDot');
    if (dot) {
      const show = Boolean(core.ui.updateInfo?.hasUpdate) || Number(res.remoteUpdatableCount || 0) > 0;
      dot.style.display = show ? 'block' : 'none';
    }
  }

  function setMultiUpdateInfo(res) {
    if (!res || typeof res !== 'object') return;
    S.multiUpdate = res;
    reconcileMultiUpdateFeedback(res);
    if (isSettingsSyncTabOpen() && !isEditingInSettingsPane()) {
      rerender(true);
    }
  }

  async function checkMultiHostUpdates(opts = {}) {
    const silent = Boolean(opts.silent);
    const pollOnly = Boolean(opts.pollOnly);
    const forceRefresh = Boolean(opts.forceRefresh);
    const core = C();
    if (!core?.callBackend || (S.multiUpdateChecking && !pollOnly)) return S.multiUpdate;
    if (!pollOnly) S.multiUpdateChecking = true;
    if (!silent && !pollOnly && isSettingsSyncTabOpen() && !isEditingInSettingsPane()) rerender(true);
    try {
      const res = await core.callBackend('checkMultiHostUpdates', { pollOnly, forceRefresh });
      if (res && typeof res === 'object') {
        S.multiUpdate = res;
        syncMultiUpdateToApp(res);
        reconcileMultiUpdateFeedback(res);
        if (!silent) {
          const cnt = Number(res.updatableCount || 0);
          if (res.checkWarning) {
            core.toast?.(res.checkWarning, 'warn');
          } else if (cnt > 0) {
            core.toast?.(`发现最新版本 v${res.latestVersion}，同步空间内有 ${cnt} 台电脑可升级`, 'ok');
          } else {
            core.toast?.(`所有在线电脑均已是最新版本 v${res.latestVersion || res.currentVersion || ''}`, 'ok');
          }
        }
        if (hasActiveMultiUpdateProgress()) startMultiUpdatePolling();
      }
      return res;
    } catch (err) {
      if (!silent) {
        core.toast?.('检查多端更新失败：' + (err?.message || err), 'warn');
      }
      return null;
    } finally {
      if (!pollOnly) S.multiUpdateChecking = false;
      if (isSettingsSyncTabOpen() && !isEditingInSettingsPane()) rerender(true);
    }
  }

  function fmtVersionTag(ver) {
    const v = String(ver || '').trim().replace(/^v/i, '');
    return v ? `v${v}` : '';
  }

  function resolveMemberUpdateView(member, peer, isSelf, multiInfo) {
    const hostId = String(member?.hostId || '').trim();
    const mPeer = Array.isArray(multiInfo?.peers)
      ? multiInfo.peers.find(p => String(p?.hostId || '').trim().toLowerCase() === hostId.toLowerCase())
      : null;
    const fb = S.multiUpdateHostFeedback[hostId] || null;
    const latestVer = String(multiInfo?.latestVersion || '').trim().replace(/^v/i, '');
    const rawAppVer = String(mPeer?.appVersion || peer?.appVersion || (isSelf ? (C()?.ui?.appInfo?.version || multiInfo?.currentVersion || '') : '')).trim();
    const appVer = fmtVersionTag(rawAppVer);
    const needsUpdate = Boolean(mPeer?.needsUpdate);
    const supportsRemoteUpdate = isSelf ? true : (mPeer?.supportsRemoteUpdate !== false);
    const remoteUpdateHint = String(mPeer?.remoteUpdateHint || '').trim();
    const activeRuns = Number(mPeer?.activeRuns ?? peer?.activeRuns ?? 0) || 0;

    // Prefer live peer/multiUpdate state, falling back to recent optimistic trigger feedback.
    const coreUi = C()?.ui;
    let state = String(mPeer?.updateState || peer?.updateState || '').trim().toLowerCase();
    let progress = Number(mPeer?.updateProgress ?? peer?.updateProgress ?? 0) || 0;
    let errMsg = String(mPeer?.updateError || peer?.updateError || '').trim();
    const fbAt = Number(fb?.at || 0);
    const fbFresh = Boolean(fb && fbAt > 0 && (Date.now() - fbAt) < 5 * 60 * 1000);
    const fbStatus = fbFresh ? String(fb?.status || '').toLowerCase() : '';
    const fbIsOptimistic = fbFresh && (fbStatus === 'downloading' || fbStatus === 'queued_mailbox');
    const backendUpdatedMs = Date.parse(mPeer?.updateUpdatedAt || peer?.updateUpdatedAt || '') || 0;
    const fbNewerThanBackend = !backendUpdatedMs || backendUpdatedMs <= fbAt + 2000;
    let feedbackMsg = fbFresh ? String(fb?.message || '').trim() : '';

    if (isSelf && (coreUi?.updateInstalling || coreUi?.updateProgress)) {
      const stg = String(coreUi?.updateProgress?.stage || '').toLowerCase();
      if (stg === 'downloading' || (coreUi?.updateInstalling && !stg)) {
        state = 'downloading';
        progress = Number(coreUi?.updateProgress?.percent || progress || 0) || 0;
      } else if (stg === 'verifying' || stg === 'extracting' || stg === 'installing') {
        state = 'installing';
        progress = 100;
      } else if (stg === 'manual_install' || (stg === 'done' && coreUi?.updateProgress?.needExit === false)) {
        state = 'manual_install';
        progress = 100;
        if (!feedbackMsg && coreUi?.updateProgress?.message) feedbackMsg = String(coreUi.updateProgress.message);
      } else if (stg === 'done') {
        state = needsUpdate ? 'restarting' : 'up_to_date';
        progress = 100;
      } else if (stg === 'error') {
        state = 'failed';
        if (!errMsg && coreUi?.updateProgress?.message) errMsg = String(coreUi.updateProgress.message);
      }
    }

    if ((!state || state === 'idle') && fbFresh) {
      state = fbStatus;
      if (!progress && Number(fb.progress || 0) > 0) progress = Number(fb.progress || 0);
      if (!errMsg && fb.error) errMsg = String(fb.error);
    } else if ((state === 'failed' || state === 'busy') && fbIsOptimistic && fbNewerThanBackend) {
      state = fbStatus;
      progress = Number(fb.progress || 0) || 0;
      errMsg = fb.error ? String(fb.error) : '';
    }
    if (!isSelf && !supportsRemoteUpdate && needsUpdate) {
      state = 'unsupported_version';
    } else if (!needsUpdate && latestVer && appVer && (!state || state === 'idle')) {
      state = 'up_to_date';
    }
    const isUpgrading = state === 'downloading' || state === 'installing' || state === 'restarting' || state === 'queued_mailbox';
    const isProgressing = state === 'downloading' || state === 'installing' || state === 'restarting';
    const selfCanAuto = !isSelf || canSelfAutoInstall(C());
    const canAutoInstall = isSelf ? selfCanAuto : supportsRemoteUpdate;
    const canAutoUpgrade = needsUpdate && canAutoInstall && !isUpgrading;
    return {
      hostId,
      isSelf,
      isDesktop: String(member?.role || '') !== 'mobile_client',
      appVer,
      latestVer,
      needsUpdate,
      supportsRemoteUpdate,
      canAutoInstall,
      canAutoUpgrade,
      remoteUpdateHint,
      activeRuns,
      state,
      progress: Math.max(0, Math.min(100, progress)),
      errMsg,
      feedbackMsg,
      online: isSelf || Boolean(mPeer?.online ?? peer?.online),
      isUpgrading,
      isProgressing,
    };
  }

  function renderMemberUpdatePill(u) {
    if (!u.isDesktop) return '';
    const selfAttr = u.isSelf ? ' data-multi-self-pill="1"' : '';
    switch (u.state) {
      case 'downloading':
        return `<span class="sync-upd-pill is-active"${selfAttr}>${u.progress > 0 ? `下载中 ${u.progress}%` : '准备下载…'}</span>`;
      case 'installing':
      case 'restarting':
        return `<span class="sync-upd-pill is-active"${selfAttr}>安装重启中…</span>`;
      case 'manual_install':
        return `<span class="sync-upd-pill is-ok"${selfAttr} title="${esc(u.feedbackMsg || '已打开安装包，请按系统提示完成安装')}">已打开安装包</span>`;
      case 'queued_mailbox':
        return `<span class="sync-upd-pill is-mailbox" title="${esc(u.feedbackMsg || '已通过加密同步信箱下发更新指令，对方上线后自动升级')}">已发信箱等待上线</span>`;
      case 'unsupported_version':
        return `<span class="sync-upd-pill is-warn" title="${esc(u.remoteUpdateHint || '当前版本暂不支持远程自动升级，请先在该电脑手动升级到 v0.1.223+')}">需手动升至 v0.1.223+</span>`;
      case 'busy':
        return `<span class="sync-upd-pill is-warn"${selfAttr} title="${esc(u.errMsg || u.feedbackMsg || '存在运行中任务，可强制更新')}">${u.activeRuns > 0 ? `运行中 ${u.activeRuns} 项` : '运行中待确认'}</span>`;
      case 'failed':
        return `<span class="sync-upd-pill is-err"${selfAttr} title="${esc(u.errMsg || '升级失败')}">失败</span>`;
      case 'up_to_date':
        return `<span class="sync-upd-pill is-ok"${selfAttr}>✓ 已最新</span>`;
      default:
        if (u.needsUpdate && u.latestVer) {
          return `<span class="sync-upd-pill is-avail"${selfAttr}>待更新</span>`;
        }
        return '';
    }
  }

  async function executeBatchUpdate(core, mode) {
    const multi = S.multiUpdate;
    if (!multi || S.multiUpdateTriggering) return;
    const force = mode === 'force';
    const peers = Array.isArray(multi.peers) ? multi.peers : [];
    const activeStates = new Set(['downloading', 'installing', 'restarting', 'queued_mailbox']);
    const targetRemote = peers.filter(p => {
      if (p.isSelf || !p.needsUpdate || p.supportsRemoteUpdate === false) return false;
      const liveSt = String(p.updateState || '').toLowerCase();
      const fbSt = String(S.multiUpdateHostFeedback[p.hostId]?.status || '').toLowerCase();
      if (activeStates.has(liveSt) || activeStates.has(fbSt)) return false;
      return force || Number(p.activeRuns || 0) === 0;
    });
    const selfPeer = peers.find(p => p.isSelf) || null;
    const selfHostId = String(selfPeer?.hostId || S.status?.hostId || '').trim();
    const selfLiveSt = String(selfPeer?.updateState || '').toLowerCase();
    const selfFbSt = String(S.multiUpdateHostFeedback[selfHostId]?.status || '').toLowerCase();
    const selfUpgrading = activeStates.has(selfLiveSt) || activeStates.has(selfFbSt) || Boolean(core?.ui?.updateInstalling);
    const selfActiveRuns = Number(selfPeer?.activeRuns || 0) || 0;
    const includeSelf = Boolean(multi.selfNeedsUpdate) && canSelfAutoInstall(core) && !selfUpgrading && (force || selfActiveRuns === 0);
    const targetVersion = String(multi.latestVersion || '').trim();

    if (targetRemote.length === 0 && !includeSelf) {
      core.toast?.('没有符合条件的待更新电脑', 'warn');
      S.multiUpdateConfirmOpen = false;
      rerender(true);
      return;
    }

    S.multiUpdateConfirmOpen = false;
    S.multiUpdateTriggering = true;
    rerender(true);
    const dispatchRemoteTargets = async () => {
      if (targetRemote.length === 0) return;
      const res = await core.callBackend('triggerMultiHostUpdate', {
        hostIds: targetRemote.map(p => p.hostId),
        includeSelf: false,
        targetVersion,
        force,
      });
      const list = Array.isArray(res?.results) ? res.results : [];
      for (const r of list) {
        if (!r?.hostId) continue;
        S.multiUpdateHostFeedback[r.hostId] = {
          status: r.status || (r.accepted ? 'downloading' : (r.busy ? 'busy' : 'failed')),
          channel: r.channel || '',
          message: r.message || '',
          error: r.error || '',
          at: Date.now(),
        };
      }
      const directCnt = Number(res?.acceptedCount || 0) - Number(res?.mailboxCount || 0);
      const mailCnt = Number(res?.mailboxCount || 0);
      const busyCnt = Number(res?.busyCount || 0);
      const failCnt = Number(res?.failedCount || 0);
      const summaryParts = [];
      if (directCnt > 0) summaryParts.push(`${directCnt} 台直连升级已启动`);
      if (mailCnt > 0) summaryParts.push(`${mailCnt} 台已发往加密信箱等待升级`);
      if (busyCnt > 0) summaryParts.push(`${busyCnt} 台因运行中任务跳过`);
      if (failCnt > 0) summaryParts.push(`${failCnt} 台失败`);
      startMultiUpdatePolling();
      if (summaryParts.length > 0) {
        core.toast?.(`远端更新已下发：${summaryParts.join('，')}`, 'ok');
      }
      rerender(true);
    };
    try {
      if (includeSelf) {
        const hasRemotesAfterSelf = targetRemote.length > 0;
        if (hasRemotesAfterSelf) {
          core.savePendingFleetUpdate?.({
            targetVersion,
            fromVersion: core?.ui?.appInfo?.version || multi.currentVersion || '',
            hostIds: targetRemote.map(p => p.hostId),
            force,
            createdAt: Date.now(),
          });
        } else {
          core.clearPendingFleetUpdate?.();
        }
        if (selfHostId) {
          S.multiUpdateHostFeedback[selfHostId] = {
            status: 'downloading',
            channel: 'local',
            progress: 0,
            message: hasRemotesAfterSelf ? `优先更新本机，重启后将自动升级其余 ${targetRemote.length} 台电脑…` : '正在下载并安装本机更新…',
            at: Date.now(),
          };
        }
        if (core?.ui) {
          core.ui.updateInstalling = true;
          core.ui.updateError = '';
          core.ui.updateProgress = {
            stage: 'downloading',
            percent: 0,
            message: hasRemotesAfterSelf
              ? `优先更新本机，重启后将自动弹出更新并升级其余 ${targetRemote.length} 台电脑...`
              : '正在下载本机更新...',
          };
        }
        startMultiUpdatePolling();
        rerender(true);
        core.toast?.(hasRemotesAfterSelf
          ? `优先更新本机，重启后将自动弹出系统更新并升级其余 ${targetRemote.length} 台电脑`
          : '已启动本机下载并安装更新…', 'ok');
        let selfAlreadyLatest = false;
        try {
          const selfRes = await core.callBackend('downloadAndInstallUpdate', targetVersion ? { targetVersion } : {});
          if (selfRes?.started === false) {
            selfAlreadyLatest = true;
            core.clearPendingFleetUpdate?.();
            const msg = selfRes?.message || '当前已是最新版本';
            if (core?.ui) core.ui.updateProgress = null;
            if (selfHostId) {
              S.multiUpdateHostFeedback[selfHostId] = {
                status: 'up_to_date',
                channel: 'local',
                progress: 0,
                message: msg,
                at: Date.now(),
              };
            }
            if (!hasRemotesAfterSelf) core.toast?.(msg, 'ok');
          } else if (selfRes?.started === true && selfRes?.needExit === false) {
            const msg = selfRes?.message || '已打开安装包，请按系统提示完成安装';
            if (core?.ui) core.ui.updateProgress = { stage: 'manual_install', percent: 100, needExit: false, message: msg };
            if (selfHostId) {
              S.multiUpdateHostFeedback[selfHostId] = {
                status: 'manual_install',
                channel: 'local',
                progress: 100,
                message: msg,
                at: Date.now(),
              };
            }
            core.toast?.(msg, 'ok');
          } else {
            const msg = selfRes?.message || '本机更新已启动';
            if (core?.ui) core.ui.updateProgress = { stage: 'done', percent: 100, needExit: true, message: msg };
            if (selfHostId) {
              S.multiUpdateHostFeedback[selfHostId] = {
                status: 'restarting',
                channel: 'local',
                progress: 100,
                message: msg,
                at: Date.now(),
              };
            }
            core.toast?.(hasRemotesAfterSelf ? '本机更新就绪，重启后将自动更新其他电脑' : msg, 'ok');
          }
        } catch (selfErr) {
          core.clearPendingFleetUpdate?.();
          const errMsg = String(selfErr?.message || selfErr || '下载更新失败');
          if (core?.ui) {
            core.ui.updateError = errMsg;
            core.ui.updateProgress = null;
          }
          if (selfHostId) {
            S.multiUpdateHostFeedback[selfHostId] = {
              status: 'failed',
              channel: 'local',
              message: errMsg,
              error: errMsg,
              at: Date.now(),
            };
          }
          core.toast?.('本机更新失败：' + errMsg, 'warn');
          rerender(true);
        } finally {
          if (core?.ui) core.ui.updateInstalling = false;
        }
        if (selfAlreadyLatest && hasRemotesAfterSelf) {
          await dispatchRemoteTargets();
        }
      } else if (targetRemote.length > 0) {
        await dispatchRemoteTargets();
      }
    } catch (err) {
      core.toast?.('多端一键更新失败：' + (err?.message || err), 'warn');
    } finally {
      S.multiUpdateTriggering = false;
      if (isSettingsSyncTabOpen() && !isEditingInSettingsPane()) rerender(true);
    }
  }

  function startPairCountdown() {
    clearPairCountdown();
    if (!S.pairing?.expiresAt) return;
    S.pairCountdownTimer = setInterval(() => {
      const el = document.getElementById('syncPairCountdown');
      if (!el || !S.pairing?.expiresAt) {
        clearPairCountdown();
        return;
      }
      const txt = fmtRemaining(S.pairing.expiresAt);
      if (txt === '已过期') {
        el.textContent = '配对码已过期，请重新生成';
        el.classList.add('is-expired');
        clearPairCountdown();
        return;
      }
      if (document.hidden || document.documentElement.dataset.winHidden === 'true') return;
      el.textContent = `有效期 ${txt}`;
      el.classList.remove('is-expired');
    }, 1000);
  }

  function normalizeSpaceUsage(raw, requireBreakdown = false) {
    if (!raw || typeof raw !== 'object') return null;
    const u = (raw.usage && typeof raw.usage === 'object') ? raw.usage
      : (raw.breakdown && typeof raw.breakdown === 'object') ? raw.breakdown
        : raw;
    const pickNum = (...keys) => {
      for (const k of keys) {
        if (u[k] !== undefined && u[k] !== null && Number.isFinite(Number(u[k]))) {
          return Math.max(0, Number(u[k]));
        }
      }
      return null;
    };
    const snapshotBytes = pickNum('snapshotBytes', 'snapshotsBytes', 'snapBytes');
    const opsBytes = pickNum('opsBytes', 'opBytes', 'deltaBytes', 'deltasBytes', 'logBytes', 'opChunkBytes');
    const blobBytes = pickNum('blobBytes', 'blobsBytes', 'attachmentBytes', 'attachmentsBytes', 'mediaBytes');
    const otherBytes = pickNum('otherBytes', 'metaBytes', 'miscBytes');
    const totalBytes = pickNum('totalBytes', 'usedBytes');
    const quotaBytes = pickNum('quotaBytes');
    const hasBreakdown = snapshotBytes !== null || opsBytes !== null || blobBytes !== null;
    if (requireBreakdown && !hasBreakdown) return null;
    if (!hasBreakdown && totalBytes === null) return null;
    return {
      snapshotBytes: snapshotBytes ?? 0,
      opsBytes: opsBytes ?? 0,
      blobBytes: blobBytes ?? 0,
      otherBytes: otherBytes ?? 0,
      totalBytes: totalBytes ?? ((snapshotBytes ?? 0) + (opsBytes ?? 0) + (blobBytes ?? 0) + (otherBytes ?? 0)),
      quotaBytes: quotaBytes ?? 0,
    };
  }

  function extractReclaimedBytes(res, prevUsedBytes, nextUsedBytes) {
    const r = (res?.result && typeof res.result === 'object') ? res.result : (res || {});
    for (const k of ['reclaimedBytes', 'freedBytes', 'savedBytes']) {
      if (r[k] !== undefined && r[k] !== null && Number.isFinite(Number(r[k]))) {
        return Math.max(0, Number(r[k]));
      }
    }
    const before = Number(r.beforeBytes ?? r.usedBeforeBytes ?? prevUsedBytes ?? 0);
    const after = Number(r.afterBytes ?? r.usedAfterBytes ?? nextUsedBytes ?? before);
    if (Number.isFinite(before) && Number.isFinite(after) && before > after) {
      return before - after;
    }
    return 0;
  }

  function renderSpaceUsageBreakdownInner() {
    if (S.spaceUsage) {
      const u = S.spaceUsage;
      const parts = [
        `快照 ${fmtBytes(u.snapshotBytes)}`,
        `增量日志 ${fmtBytes(u.opsBytes)}`,
        `附件与媒体 ${fmtBytes(u.blobBytes)}`,
      ];
      if (u.otherBytes >= 1024) {
        parts.push(`其他 ${fmtBytes(u.otherBytes)}`);
      }
      return esc(parts.join(' · '));
    }
    if (S.spaceUsageLoading) {
      return '正在统计空间组成…';
    }
    return '';
  }

  function setSyncStatus(nextStatus, isMutation = false) {
    if (!nextStatus || typeof nextStatus !== 'object') return;
    const prevSpaceId = String(S.status?.spaceId || '').trim();
    const nextSpaceId = String(nextStatus.spaceId || '').trim();
    const spaceChanged = prevSpaceId !== nextSpaceId;
    S.status = nextStatus;
    if (isMutation || spaceChanged) {
      S.statusGen += 1;
    }
    if (spaceChanged && (!nextSpaceId || (S.spaceUsageSpaceId && S.spaceUsageSpaceId !== nextSpaceId))) {
      S.spaceUsage = null;
      S.spaceUsageLoading = false;
      S.spaceUsageSpaceId = '';
      S.spaceUsageFetchedAt = 0;
      S.spaceUsageReqSeq += 1;
    }
  }

  async function fetchSpaceUsage(force = false, silentRerender = false) {
    const core = C();
    const st = S.status || core?.ui?.snap?.syncStatus || null;
    const spaceId = String(st?.spaceId || '').trim();
    if (!core?.callBackend || !spaceId) return null;
    const myGen = S.statusGen;
    const mySpaceId = spaceId;
    if (!force && S.spaceUsageLoading && S.spaceUsageSpaceId === mySpaceId && S.spaceUsageLoadingGen === myGen) {
      return S.spaceUsage;
    }
    if (!force && S.spaceUsageSpaceId === mySpaceId && (Date.now() - S.spaceUsageFetchedAt) < 60000) {
      return S.spaceUsage;
    }
    const myReqSeq = ++S.spaceUsageReqSeq;
    S.spaceUsageLoading = true;
    S.spaceUsageLoadingGen = myGen;
    S.spaceUsageSpaceId = mySpaceId;
    let stale = false;
    try {
      const res = await core.callBackend('getSyncSpaceUsage', {});
      const curSpaceId = String((S.status || core?.ui?.snap?.syncStatus)?.spaceId || '').trim();
      const resSpaceId = String(res?.status?.spaceId || '').trim();
      if (myReqSeq !== S.spaceUsageReqSeq || myGen !== S.statusGen || curSpaceId !== mySpaceId || (resSpaceId && resSpaceId !== mySpaceId)) {
        stale = true;
        return S.spaceUsage;
      }
      const usage = normalizeSpaceUsage(res, false);
      if (usage) {
        S.spaceUsage = usage;
      }
      if (res?.status) {
        S.status = res.status;
        if (core.ui?.snap) core.ui.snap.syncStatus = res.status;
        renderStatusBar(res.status);
      }
    } catch (_) {
      // Silent fallback when mailbox is offline or busy
      const curSpaceId = String((S.status || core?.ui?.snap?.syncStatus)?.spaceId || '').trim();
      if (myReqSeq !== S.spaceUsageReqSeq || myGen !== S.statusGen || curSpaceId !== mySpaceId) {
        stale = true;
      }
    } finally {
      if (myReqSeq === S.spaceUsageReqSeq) {
        S.spaceUsageLoading = false;
      }
      if (!stale) {
        const curSpaceId = String((S.status || core?.ui?.snap?.syncStatus)?.spaceId || '').trim();
        if (myReqSeq === S.spaceUsageReqSeq && myGen === S.statusGen && curSpaceId === mySpaceId) {
          S.spaceUsageFetchedAt = Date.now();
          if (!silentRerender && isSettingsSyncTabOpen()) {
            if (!isEditingInSettingsPane()) {
              rerender(true);
            } else {
              const el = document.getElementById('syncQuotaBreakdown');
              if (el) {
                const html = renderSpaceUsageBreakdownInner();
                el.innerHTML = html;
                el.classList.toggle('is-empty', !html);
              }
            }
          }
        }
      }
    }
    return S.spaceUsage;
  }

  async function refreshStatus() {
    const myReqSeq = ++S.refreshReqSeq;
    const myGen = S.statusGen;
    try {
      const res = await C()?.callBackend?.('getSyncStatus', {});
      if (myReqSeq !== S.refreshReqSeq || myGen !== S.statusGen) {
        return S.status;
      }
      if (res?.status) {
        setSyncStatus(res.status, false);
        if (C()?.ui?.snap) C().ui.snap.syncStatus = res.status;
        renderStatusBar(res.status);
      }
    } catch (_) {}
    return S.status;
  }

  async function fetchJoinIdentity(force = false) {
    if (S.loadingJoinIdentity) return;
    if (S.joinIdentity && !force) return;
    const core = C();
    if (!core?.callBackend) return;
    S.loadingJoinIdentity = true;
    S.joinIdentityError = '';
    if (isSettingsSyncTabOpen() && !isEditingInSettingsPane()) rerender();
    try {
      const res = await core.callBackend('getSyncJoinIdentity', {});
      const idObj = res?.identity || res;
      if (idObj && idObj.requestCode) {
        S.joinIdentity = idObj;
      } else {
        S.joinIdentityError = '未获取到本机入组身份码，请重试';
      }
    } catch (err) {
      S.joinIdentityError = String(err?.message || err || '获取身份码失败');
    } finally {
      S.loadingJoinIdentity = false;
      if (isSettingsSyncTabOpen()) {
        if (!isEditingInSettingsPane()) rerender();
        else {
          const reqInp = document.getElementById('syncSelfReqCode');
          if (reqInp && S.joinIdentity?.requestCode) reqInp.value = S.joinIdentity.requestCode;
        }
      }
    }
  }

  async function syncAfterMutation(core, opts = {}) {
    try {
      await core?.refreshSnapshot?.();
    } catch (_) {}
    const latestSync = core?.ui?.snap?.settings?.sync;
    if (latestSync && core?.ui?.settingsDraft) {
      core.ui.settingsDraft.sync = JSON.parse(JSON.stringify(latestSync));
      core.ui._settingsSnapRef = null;
    }
    if (core?.ui?.snap?.syncStatus) {
      setSyncStatus(core.ui.snap.syncStatus, true);
    } else {
      S.statusGen += 1;
    }
    renderStatusBar(S.status);
    if (opts.clearConfigDrafts) {
      S.draftMailboxKind = null;
      S.drafts.enabled = null;
      S.drafts.relayUrl = null;
      S.drafts.webdavUrl = null;
      S.drafts.webdavUsername = null;
      S.drafts.webdavPassword = '';
    }
  }

  function onSettingsModalOpen() {
    S.draftMailboxKind = null;
    S.drafts.enabled = null;
    S.drafts.relayUrl = null;
    S.drafts.webdavUrl = null;
    S.drafts.webdavUsername = null;
    S.drafts.webdavPassword = '';
    if (!S.renamingSaving) {
      S.renamingHostId = '';
      S.renamingDraft = '';
    }
    S.spaceUsageFetchedAt = 0;
  }

  function onStatusRefreshed() {
    if (!S.status) return;
    renderStatusBar(S.status);
    if (isSettingsSyncTabOpen() && hasActiveMultiUpdateProgress()) {
      startMultiUpdatePolling();
    }
    if (isSettingsSyncTabOpen() && !isEditingInSettingsPane()) {
      rerender();
    } else if (isSettingsModalOpen()) {
      updateStatusChromeInPlace(S.status);
    }
  }

  function renderSettingsTab(cfg, snap) {
    const sc = getSyncView(cfg);
    const st = S.status || snap?.syncStatus || { enabled: false, state: 'disabled' };
    const meta = stateMeta(st);
    const hasSpace = Boolean(st.spaceId);
    const members = Array.isArray(st.members) ? st.members : [];
    const peers = Array.isArray(st.peers) ? st.peers : [];
    const peerByID = new Map(peers.map(p => [p.hostId, p]));
    const mappings = Array.isArray(st.repoMappings) ? st.repoMappings : [];
    const effectiveQuota = st.quotaBytes > 0 ? st.quotaBytes : (S.spaceUsage?.quotaBytes || 0);
    const effectiveUsed = (st.usedBytes > 0 || !S.spaceUsage) ? (st.usedBytes || 0) : (S.spaceUsage.totalBytes || 0);
    const pct = effectiveQuota > 0 ? Math.min(100, Math.round(effectiveUsed * 100 / effectiveQuota)) : 0;
    const quotaCls = pct >= 95 ? 'is-err' : pct > 85 ? 'is-warn' : '';
    const pairRem = S.pairing?.expiresAt ? fmtRemaining(S.pairing.expiresAt) : '';
    const pairExpired = pairRem === '已过期';
    const breakdownInner = renderSpaceUsageBreakdownInner();

    if (hasSpace && !S.spaceUsageLoading && (S.spaceUsageSpaceId !== st.spaceId || (Date.now() - S.spaceUsageFetchedAt) > 60000)) {
      setTimeout(() => fetchSpaceUsage(false), 0);
    }
    if (!hasSpace && S.joinMode === 'join' && !S.joinIdentity && !S.loadingJoinIdentity && !S.joinIdentityError) {
      setTimeout(() => fetchJoinIdentity(false), 0);
    }
    if (hasSpace && S.pairPanelOpen && S.pairing?.expiresAt && !pairExpired) {
      setTimeout(() => startPairCountdown(), 0);
    } else {
      clearPairCountdown();
    }

    const migKind = S.drafts.migKind || 'relay';

    return `
      <div class="s-pane-hd">
        <div>
          <h4>多端同步</h4>
        </div>
        <span id="syncPaneStatusBadge" class="s-nav-badge ${meta.cls}">
          <i class="s-dot ${meta.dot}"></i>
          ${esc(meta.text)}${st.pendingOps > 0 ? ` · 待传 ${st.pendingOps}` : ''}
        </span>
      </div>

      ${st.cloneNotice ? `
        <div class="s-card s-card-warn">
          <div class="conn-confirm-hd">
            <div><strong>检测到数据目录运行于新机器</strong></div>
            <span class="cr-mono-chip">原 ID: ${esc(st.cloneNotice.oldHostId)}</span>
          </div>
          <div class="conn-hint-muted">为避免两台电脑共用同一主机身份引发冲突，请确认当前设备类型：</div>
          <div class="conn-confirm-acts">
            <button type="button" class="btn primary" data-sync-clone-resolve="new_host"${S.busy ? ' disabled' : ''}>${S.busyAction === 'clone' ? '处理中…' : '拷贝到新电脑（生成新 ID）'}</button>
            <button type="button" class="btn" data-sync-clone-resolve="reinstall"${S.busy ? ' disabled' : ''}>${S.busyAction === 'clone' ? '处理中…' : '原电脑重装系统（沿用原 ID）'}</button>
          </div>
        </div>` : ''}

      ${st.clockSkewWarning ? `<div class="s-card s-card-warn"><strong>时钟偏差提醒：</strong><span>${esc(st.clockSkewWarning)}</span></div>` : ''}
      ${st.mailboxMigratedTo ? `<div class="s-card s-card-accent"><strong>同步信箱已迁移：</strong><span>空间已切换至 <code class="inline-code">${esc(st.mailboxMigratedTo)}</code>，请点击「切换/迁移信箱」同步本机配置。</span></div>` : ''}
      ${st.lastError && st.state !== 'idle' && st.state !== 'disabled' ? `<div class="s-card s-card-warn"><strong>同步状态提示：</strong><span>${esc(st.lastError)}</span></div>` : ''}

      <div class="s-card">
        <div class="conn-master-row">
          <div class="conn-master-l">
            <input type="checkbox" id="setSyncEnabled"${sc.enabled ? ' checked' : ''} style="display:none" />
            <button type="button" class="sw ${sc.enabled ? 'on' : ''}" data-sync-toggle-enabled="1" role="switch" aria-checked="${sc.enabled ? 'true' : 'false'}" aria-label="开启多端同步"></button>
            <div class="conn-master-txt">
              <strong>开启分布式多端同步</strong>
              ${hasSpace ? `<span>上次同步：${esc(relTime(st.lastSyncAt))}</span>` : ''}
            </div>
          </div>
          <div class="sync-chip-group">
            ${st.spaceId ? `<button type="button" class="cr-mono-chip sync-copy-chip" data-sync-copy-text="${esc(st.spaceId)}" data-sync-copy-label="空间 ID" title="点击复制同步空间 ID">Space: ${esc(st.spaceId)}</button>` : ''}
            ${st.hostId ? `<button type="button" class="cr-mono-chip sync-copy-chip" data-sync-copy-text="${esc(st.hostId)}" data-sync-copy-label="本机 ID" title="点击复制本机主机 ID">Host: ${esc(st.hostId)}</button>` : ''}
          </div>
        </div>

        ${hasSpace && (effectiveQuota > 0 || S.spaceUsage || effectiveUsed > 0) ? `
          <div class="sync-quota-wrap">
            <div class="sync-quota-meta">
              <span>空间用量（Epoch #${st.groupEpoch || 1}）</span>
              <div class="sync-quota-right">
                <span>${effectiveQuota > 0 ? `${esc(fmtBytes(effectiveUsed))} / ${esc(fmtBytes(effectiveQuota))} (${pct}%)` : `已用 ${esc(fmtBytes(effectiveUsed))}`}</span>
                <button type="button" class="btn sync-compact-btn" data-sync-compact-now="1"${S.busy ? ' disabled' : ''} title="合并增量日志并清理历史过期快照与孤立附件">${S.busyAction === 'compact' ? '整理中…' : '整理空间'}</button>
              </div>
            </div>
            ${effectiveQuota > 0 ? `
              <div class="sync-quota-track">
                <div class="sync-quota-fill ${quotaCls}" style="width:${pct}%"></div>
              </div>` : ''}
            <div class="sync-quota-breakdown${breakdownInner ? '' : ' is-empty'}" id="syncQuotaBreakdown">${breakdownInner}</div>
          </div>` : ''}
      </div>

      <div class="s-card">
        <div class="conn-sec-hd">
          <span class="cr-section-lbl">同步信箱配置</span>
          <div class="sync-btn-row">
            ${hasSpace ? `<button type="button" class="btn" data-sync-now="1"${S.busy ? ' disabled' : ''}>${S.busyAction === 'sync' ? '同步中…' : '立即同步'}</button>` : ''}
            ${hasSpace ? `<button type="button" class="btn" data-sync-toggle-migrate="1"${S.busy ? ' disabled' : ''}>${S.migrateOpen ? '收起迁移面板' : '切换/迁移信箱'}</button>` : ''}
          </div>
        </div>
        <div class="s-grid-2">
          <div class="s-field">
            <label for="setSyncMailboxKind"><span>信箱类型</span></label>
            <select id="setSyncMailboxKind" class="native-sel" data-sync-field="mailboxKind">
              <option value="relay"${sc.mailboxKind === 'relay' ? ' selected' : ''}>StarHelm Relay 盲信箱（推荐）</option>
              <option value="webdav"${sc.mailboxKind === 'webdav' ? ' selected' : ''}>WebDAV（坚果云 / NAS / Alist）</option>
            </select>
          </div>
          ${sc.mailboxKind === 'relay' ? `
            <div class="s-field">
              <label for="setSyncRelayUrl"><span>Relay 地址</span></label>
              <input type="text" id="setSyncRelayUrl" class="native-input" data-sync-field="relayUrl" value="${esc(sc.relayUrl)}" placeholder="留空沿用移动连接中继，或填入自建 Relay 地址" />
            </div>` : `
            <div class="s-field">
              <label for="setSyncWebdavUrl"><span>WebDAV 地址</span></label>
              <input type="text" id="setSyncWebdavUrl" class="native-input" data-sync-field="webdavUrl" value="${esc(sc.webdavUrl)}" placeholder="例如：https://dav.jianguoyun.com/dav/StarHelm" />
            </div>`}
        </div>
        ${sc.mailboxKind === 'webdav' ? `
          <div class="s-grid-2">
            <div class="s-field">
              <label for="setSyncWebdavUser"><span>WebDAV 账号</span></label>
              <input type="text" id="setSyncWebdavUser" class="native-input" data-sync-field="webdavUsername" value="${esc(sc.webdavUsername)}" placeholder="输入 WebDAV 用户名" />
            </div>
            <div class="s-field">
              <label for="setSyncWebdavPass"><span>WebDAV 密码 / 应用密码</span></label>
              <input type="password" id="setSyncWebdavPass" class="native-input" data-sync-field="webdavPassword" value="${esc(sc.webdavPassword)}" placeholder="${sc.hasWebdavPassword ? '已保存（留空保持不变）' : '输入密码或应用专用密码'}" />
            </div>
          </div>` : ''}
      </div>

      ${!hasSpace ? `
        <div class="s-card">
          <div class="conn-sec-hd">
            <span class="cr-section-lbl">初始化同步空间</span>
            <div class="sync-btn-row">
              <button type="button" class="btn ${S.joinMode === 'create' ? 'primary' : ''}" data-sync-mode="create">创建新空间</button>
              <button type="button" class="btn ${S.joinMode === 'join' ? 'primary' : ''}" data-sync-mode="join">加入已有空间</button>
              <button type="button" class="btn ${S.joinMode === 'recover' ? 'primary' : ''}" data-sync-mode="recover">24 词口令恢复</button>
            </div>
          </div>

          ${S.joinMode === 'create' ? `
            ${sc.mailboxKind === 'relay' ? `
              <div class="s-field">
                <label for="syncInviteToken"><span>空间邀请码（可选）</span></label>
                <input type="text" id="syncInviteToken" class="native-input" value="${esc(S.drafts.inviteToken)}" placeholder="留空表示开放注册模式" />
              </div>` : ''}
            <div class="sync-act-foot">
              <button type="button" class="btn primary" data-sync-create-space="1"${S.busy ? ' disabled' : ''}>${S.busyAction === 'create' ? '创建中…' : '初始化并创建同步空间'}</button>
            </div>
          ` : S.joinMode === 'join' ? `
            <div class="sync-step-box">
              <div class="sync-step-hd">
                <span class="sync-step-num">1</span>
                <div class="sync-step-title">
                  <strong>步骤 1：将本机入组身份码发送给已有电脑批准</strong>
                </div>
                <button type="button" class="btn" data-sync-refresh-identity="1"${S.loadingJoinIdentity ? ' disabled' : ''}>${S.loadingJoinIdentity ? '获取中…' : '刷新'}</button>
              </div>
              ${S.loadingJoinIdentity && !S.joinIdentity ? `
                <div class="conn-hint-muted">正在生成本机端到端加密公钥与入组身份码…</div>
              ` : S.joinIdentityError && !S.joinIdentity ? `
                <div class="sync-inline-warn">${esc(S.joinIdentityError)}</div>
              ` : `
                <div class="sync-inline-input-row">
                  <input type="text" id="syncSelfReqCode" class="native-input sync-mono-input" readonly value="${esc(S.joinIdentity?.requestCode || '')}" placeholder="正在获取本机入组身份码…" onclick="this.select()" />
                  <button type="button" class="btn" data-sync-copy-req-code="1"${!S.joinIdentity?.requestCode ? ' disabled' : ''}>复制身份码</button>
                </div>
                ${S.joinIdentity?.hostId ? `<div class="conn-hint-muted">本机标识：${esc(S.joinIdentity.hostName || '本机')}（<code>${esc(S.joinIdentity.hostId)}</code>）</div>` : ''}
              `}
            </div>

            <div class="sync-step-box">
              <div class="sync-step-hd">
                <span class="sync-step-num">2</span>
                <div class="sync-step-title">
                  <strong>步骤 2：粘贴已有电脑生成的配对连接串</strong>
                </div>
              </div>
              <div class="s-field">
                <label for="syncJoinUri"><span>配对连接串</span></label>
                <textarea id="syncJoinUri" class="native-ta sync-mono-ta" rows="3" placeholder="starhelm://sync-join?d=...">${esc(S.drafts.joinUri)}</textarea>
              </div>
              <div class="sync-act-foot">
                <button type="button" class="btn primary" data-sync-preview-join="1"${S.busy ? ' disabled' : ''}>${S.busyAction === 'preview' ? '试算中…' : '试算合并预览并加入'}</button>
              </div>
            </div>
          ` : `
            <div class="s-field">
              <label for="syncRecoverPhrase"><span>24 词恢复口令（空格分隔）</span></label>
              <textarea id="syncRecoverPhrase" class="native-ta sync-mono-ta" rows="3" placeholder="输入创建空间时备份的 24 个英文恢复词（空格分隔）">${esc(S.drafts.recoverPhrase)}</textarea>
            </div>
            <div class="sync-act-foot">
              <button type="button" class="btn primary" data-sync-recover="1"${S.busy ? ' disabled' : ''}>${S.busyAction === 'recover' ? '恢复中…' : '验证口令并灾备恢复'}</button>
            </div>
          `}
        </div>` : `
        <div class="s-card">
          ${(() => {
            const policy = getExecPolicyInfo(st);
            const desktopMembers = members.filter(m => String(m.role || '') !== 'mobile_client');
            const mViews = desktopMembers.map(m => resolveMemberUpdateView(m, peerByID.get(m.hostId), m.hostId === st.hostId, S.multiUpdate));
            const upgradingCnt = mViews.filter(v => v.isUpgrading).length;
            const doneCnt = mViews.filter(v => v.state === 'up_to_date').length;
            const actionableCnt = mViews.filter(v => v.canAutoUpgrade).length;
            const allLatest = Boolean(S.multiUpdate) && mViews.length > 0 && mViews.every(v => v.state === 'up_to_date');
            let policyPillHtml = '';
            if (policy.mode === 'ordered') {
              policyPillHtml = (policy.activeOnline && policy.activeHostName)
                ? `<span class="sync-pref-pill">★ 顺序优先 · 当前 ${esc(policy.activeHostName)}</span>`
                : `<span class="sync-pref-pill is-offline">★ 顺序优先 · 离线待接管</span>`;
            } else if (policy.mode === 'round_robin') {
              policyPillHtml = `<span class="sync-pref-pill">↻ 轮换均衡</span>`;
            } else if (policy.mode === 'random') {
              policyPillHtml = `<span class="sync-pref-pill">⇄ 随机分配</span>`;
            } else if (policy.mode === 'least_busy') {
              policyPillHtml = `<span class="sync-pref-pill">◎ 最闲优先</span>`;
            }
            let updAllBtn = '';
            if (S.multiUpdateTriggering) {
              updAllBtn = `<button type="button" class="btn primary is-loading" disabled><span class="btn-spin" aria-hidden="true"></span><span>下发中…</span></button>`;
            } else if (upgradingCnt > 0 && actionableCnt === 0) {
              updAllBtn = `<button type="button" class="btn multi-btn-progress" disabled><span class="btn-spin" aria-hidden="true"></span><span>升级中 (${doneCnt}/${mViews.length})…</span></button>`;
            } else if (actionableCnt > 0) {
              updAllBtn = `<button type="button" class="btn primary" data-sync-update-all="1"${S.busy ? ' disabled' : ''}>一键更新全部 (${actionableCnt}台)</button>`;
            } else if (allLatest) {
              updAllBtn = `<span class="multi-all-done-badge">✓ 全部已最新</span>`;
            }
            return `
          <div class="conn-sec-hd">
            <div class="sync-members-hd-l">
              <span class="cr-section-lbl">空间成员（${members.length} 台）</span>
              ${policyPillHtml}
            </div>
            <div class="sync-btn-row">
              <button type="button" class="btn" data-sync-check-updates="1"${S.busy || S.multiUpdateChecking || S.multiUpdateTriggering ? ' disabled' : ''}>${S.multiUpdateChecking ? '检查中…' : '检查多端更新'}</button>
              ${updAllBtn}
              <button type="button" class="btn${actionableCnt > 0 ? '' : ' primary'}" data-sync-gen-pair="1"${S.busy ? ' disabled' : ''}>${S.busyAction === 'pair' ? '生成中…' : (S.pairPanelOpen ? '重新生成配对码' : '添加新电脑')}</button>
            </div>
          </div>`;
          })()}

          ${S.multiUpdateConfirmOpen ? (() => {
            const activeStates = new Set(['downloading', 'installing', 'restarting', 'queued_mailbox']);
            const selfCanAuto = canSelfAutoInstall(C());
            const eligiblePeers = (Array.isArray(S.multiUpdate?.peers) ? S.multiUpdate.peers : []).filter(p => {
              if (!p?.needsUpdate) return false;
              if (p.isSelf ? !selfCanAuto : p.supportsRemoteUpdate === false) return false;
              const liveSt = String(p.updateState || '').toLowerCase();
              const fbSt = String(S.multiUpdateHostFeedback[p.hostId]?.status || '').toLowerCase();
              return !activeStates.has(liveSt) && !activeStates.has(fbSt);
            });
            const busyPeers = eligiblePeers.filter(p => Number(p.activeRuns || 0) > 0);
            const idleCount = eligiblePeers.filter(p => Number(p.activeRuns || 0) === 0).length;
            return `
              <div class="sync-upd-confirm-bar">
                <div class="sync-upd-confirm-txt">
                  <strong>部分电脑正在执行任务</strong>
                  <span>${esc(busyPeers.map(p => `${resolveCustomHostName(p.hostId, { syncStatus: st }, p.hostName) || p.hostId}${p.isSelf ? '（本机）' : ''}（${p.activeRuns} 个运行中）`).join('、'))} 正在跑任务，重启会暂存可续接会话。请选择更新策略：</span>
                </div>
                <div class="sync-btn-row">
                  ${idleCount > 0 ? `<button type="button" class="btn primary" data-sync-update-all-confirm="idle"${S.multiUpdateTriggering ? ' disabled' : ''}>仅更新空闲电脑 (${idleCount}台)</button>` : ''}
                  <button type="button" class="btn danger" data-sync-update-all-confirm="force"${S.multiUpdateTriggering ? ' disabled' : ''}>强制全部更新</button>
                  <button type="button" class="btn" data-sync-update-all-cancel="1">取消</button>
                </div>
              </div>`;
          })() : ''}

          ${S.pairPanelOpen ? `
            <div class="sync-pair-panel">
              <div class="conn-sec-hd" style="margin-bottom:0">
                <span class="cr-section-lbl">添加新电脑 · 两步端到端授权</span>
                <button type="button" class="btn" data-sync-close-pair="1">收起</button>
              </div>

              <div class="sync-step-box">
                <div class="sync-step-hd">
                  <span class="sync-step-num">1</span>
                  <div class="sync-step-title">
                    <strong>步骤 1：批准新电脑身份码</strong>
                  </div>
                </div>
                <div class="s-field">
                  <label for="syncApproveReqCode"><span>新电脑入组身份码</span></label>
                  <div class="sync-inline-input-row">
                    <input type="text" id="syncApproveReqCode" class="native-input sync-mono-input" value="${esc(S.drafts.approveReqCode)}" placeholder="starhelm://sync-req?d=..." />
                    <button type="button" class="btn primary" data-sync-approve-member="1"${S.busy ? ' disabled' : ''}>${S.busyAction === 'approve' ? '批准中…' : '批准新电脑加入'}</button>
                  </div>
                </div>
              </div>

              <div class="sync-step-box">
                <div class="sync-step-hd">
                  <span class="sync-step-num">2</span>
                  <div class="sync-step-title">
                    <strong>步骤 2：向新电脑提供配对码</strong>
                  </div>
                  ${S.pairing?.expiresAt ? `<span id="syncPairCountdown" class="sync-pair-countdown${pairExpired ? ' is-expired' : ''}">${pairExpired ? '配对码已过期，请重新生成' : `有效期 ${esc(pairRem)}`}</span>` : ''}
                </div>
                ${S.busyAction === 'pair' && !S.pairing ? `
                  <div class="conn-hint-muted">正在生成一次性配对码与二维码…</div>
                ` : S.pairing ? `
                  <div class="sync-pair-qr-row">
                    ${S.pairing.qrDataUrl ? `<img src="${esc(S.pairing.qrDataUrl)}" alt="Sync QR" class="sync-pair-qr-img" />` : ''}
                    <div class="sync-pair-meta">
                      <div class="s-field">
                        <label><span>配对连接串</span></label>
                        <input type="text" class="native-input sync-mono-input" readonly value="${esc(S.pairing.pairUri || '')}" onclick="this.select()" />
                      </div>
                      <div class="sync-btn-row">
                        <button type="button" class="btn primary" data-sync-copy-uri="1">复制配对串</button>
                        <button type="button" class="btn" data-sync-regen-pair="1"${S.busy ? ' disabled' : ''}>${S.busyAction === 'pair' ? '生成中…' : '重新生成'}</button>
                      </div>
                    </div>
                  </div>
                ` : `
                  <div class="sync-btn-row">
                    <button type="button" class="btn primary" data-sync-regen-pair="1"${S.busy ? ' disabled' : ''}>生成配对码</button>
                  </div>
                `}
              </div>
            </div>` : ''}

          ${(() => {
            const policy = getExecPolicyInfo(st);
            return `
          <div class="sync-exec-policy-bar">
            <span class="sync-exec-policy-lbl">执行策略</span>
            <div class="sync-exec-mode-seg" role="radiogroup" aria-label="执行策略">
              ${EXEC_POLICY_MODES.map(opt => {
                const isAct = policy.mode === opt.id;
                return `<button type="button" class="sync-exec-mode-btn${isAct ? ' is-active' : ''}" role="radio" aria-checked="${isAct ? 'true' : 'false'}" data-sync-exec-mode="${opt.id}"${S.busy || S.settingPreferredBusy ? ' disabled' : ''}>${opt.label}</button>`;
              }).join('')}
            </div>
          </div>`;
          })()}

          <div class="sync-list">
            ${(() => {
              const policy = getExecPolicyInfo(st);
              const isOrderedView = policy.mode === 'ordered' || policy.mode === 'round_robin';
              const activeLower = String(policy.activeHostId || '').trim().toLowerCase();
              const rankByIdLower = new Map();
              policy.order.forEach((hid, idx) => {
                const low = String(hid || '').trim().toLowerCase();
                if (low && !rankByIdLower.has(low)) rankByIdLower.set(low, idx + 1);
              });
              const desktopList = [];
              const mobileList = [];
              for (const m of members) {
                const role = String(m?.role || '').trim().toLowerCase();
                if (role === 'mobile_client' || role === 'mobile') {
                  mobileList.push(m);
                } else {
                  desktopList.push(m);
                }
              }
              const orderedMembers = isOrderedView
                ? [
                    ...desktopList.slice().sort((a, b) => {
                      const ra = rankByIdLower.get(String(a?.hostId || '').trim().toLowerCase()) || 9999;
                      const rb = rankByIdLower.get(String(b?.hostId || '').trim().toLowerCase()) || 9999;
                      return ra - rb;
                    }),
                    ...mobileList,
                  ]
                : members;
              const desktopCount = desktopList.length;
              return orderedMembers.map(m => {
              const peer = peerByID.get(m.hostId);
              const isSelf = m.hostId === st.hostId;
              const roleLower = String(m.role || '').trim().toLowerCase();
              const isDesktop = roleLower !== 'mobile_client' && roleLower !== 'mobile';
              const hidLower = String(m.hostId || '').trim().toLowerCase();
              const online = isSelf || Boolean(peer?.online);
              const rank = isDesktop ? (rankByIdLower.get(hidLower) || 0) : 0;
              const isActiveExec = Boolean(isDesktop && online && activeLower && hidLower === activeLower);
              let statusChipHtml = '';
              if (policy.mode === 'ordered' && isActiveExec) {
                statusChipHtml = (policy.isFailover || rank > 1)
                  ? '<span class="sync-pref-chip is-failover">当前接管</span>'
                  : '<span class="sync-pref-chip">当前执行</span>';
              } else if (policy.mode === 'least_busy' && isActiveExec) {
                statusChipHtml = '<span class="sync-pref-chip">当前最闲</span>';
              }
              const isRevoking = S.busy && S.busyAction === 'revoke' && S.revokingHostId === m.hostId;
              const effectiveCustomName = String(m.customName || lookupAlias(st.memberAliases, hidLower) || '').trim();
              const displayName = String(effectiveCustomName || peer?.hostName || m.hostName || m.hostId).trim();
              const origHostName = String(m.hostName || '').trim();
              const origHint = (effectiveCustomName && origHostName && effectiveCustomName !== origHostName) ? `原名 ${origHostName} · ` : '';
              const isRenaming = Boolean(S.renamingHostId && String(S.renamingHostId).trim().toLowerCase() === hidLower);
              const uView = resolveMemberUpdateView(m, peer, isSelf, S.multiUpdate);
              const isHostTriggering = S.multiUpdateHostBusyId === m.hostId;
              const showUpdBtn = !isRenaming && uView.isDesktop && uView.canAutoInstall && !uView.isUpgrading && (uView.needsUpdate || uView.state === 'failed' || uView.state === 'busy');
              const forceMode = uView.state === 'busy' || (!isSelf && uView.activeRuns > 0);
              const updBtnLabel = isHostTriggering
                ? '下发中…'
                : (uView.state === 'failed' ? '重试' : (forceMode ? '强制更新' : '更新'));
              const verDiffChip = uView.needsUpdate && uView.latestVer && uView.appVer
                ? `<span class="cr-mono-chip">${esc(uView.appVer)} → v${esc(uView.latestVer)}</span>`
                : (uView.appVer ? `<span class="cr-mono-chip">${esc(uView.appVer)}</span>` : '');
              const isIndet = uView.state !== 'downloading' || uView.progress <= 0;
              const progWidth = uView.state === 'downloading' ? (uView.progress > 0 ? Math.max(4, Math.min(100, uView.progress)) : 100) : 100;
              return `
                <div class="sync-member-row${uView.isProgressing ? ' has-prog' : ''}${isRenaming ? ' is-renaming' : ''}">
                  <div class="sync-member-l">
                    ${isOrderedView && isDesktop && rank > 0 ? `<span class="sync-order-badge${isActiveExec ? ' is-active' : ''}">#${rank}</span>` : ''}
                    <i class="s-dot ${online ? 'ok' : 'muted'}"></i>
                    <div class="sync-member-info">
                      ${isRenaming ? `
                        <div class="sync-member-rename-row">
                          <input type="text" id="syncMemberRenameInput" class="native-input sync-member-rename-input" data-sync-rename-input="${esc(m.hostId)}" maxlength="32" value="${esc(S.renamingDraft)}" placeholder="输入自定义名称（留空恢复默认）"${S.renamingSaving ? ' disabled' : ''} />
                        </div>
                      ` : `
                        <div class="sync-member-name">
                          <strong title="${esc(displayName)}">${esc(displayName)}</strong>
                          ${isSelf ? '<span class="cr-mono-chip">本机</span>' : ''}
                          <span class="cr-mono-chip">${isDesktop ? '桌面端' : '移动端'}</span>
                          ${statusChipHtml}
                          ${verDiffChip}
                          ${peer?.activeRuns > 0 ? `<span class="cr-mono-chip">运行 ${peer.activeRuns}</span>` : ''}
                          ${renderMemberUpdatePill(uView)}
                        </div>
                      `}
                      <div class="sync-member-sub" title="${esc(origHint + m.hostId)}">${origHint ? `<span class="sync-member-orig">${esc(origHint)}</span>` : ''}${esc(m.hostId)}${peer?.lastHeartbeat ? ` · 活跃于 ${esc(relTime(peer.lastHeartbeat))}` : ''}${uView.state === 'unsupported_version' ? ` · ${esc(uView.remoteUpdateHint || '请先手动升至 v0.1.223+')}` : (uView.state === 'failed' && uView.errMsg ? ` · ${esc(uView.errMsg)}` : '')}</div>
                    </div>
                  </div>
                  <div class="sync-member-acts">
                    ${isRenaming ? `
                      <button type="button" class="btn primary" data-sync-rename-save="${esc(m.hostId)}"${S.renamingSaving ? ' disabled' : ''}>${S.renamingSaving ? '保存中…' : '保存'}</button>
                      <button type="button" class="btn" data-sync-rename-cancel="1"${S.renamingSaving ? ' disabled' : ''}>取消</button>
                    ` : `
                      ${isOrderedView && isDesktop ? `
                        <button type="button" class="btn sync-order-btn" data-sync-order-move="up" data-sync-order-host="${esc(m.hostId)}" title="上移" aria-label="上移 ${esc(displayName)}"${rank <= 1 || S.busy || S.renamingSaving || S.settingPreferredBusy ? ' disabled' : ''}>↑</button>
                        <button type="button" class="btn sync-order-btn" data-sync-order-move="down" data-sync-order-host="${esc(m.hostId)}" title="下移" aria-label="下移 ${esc(displayName)}"${rank <= 0 || rank >= desktopCount || S.busy || S.renamingSaving || S.settingPreferredBusy ? ' disabled' : ''}>↓</button>
                        ${rank > 1 ? `<button type="button" class="btn sync-order-btn is-top" data-sync-order-move="top" data-sync-order-host="${esc(m.hostId)}" aria-label="将 ${esc(displayName)} 置顶"${S.busy || S.renamingSaving || S.settingPreferredBusy ? ' disabled' : ''}>置顶</button>` : ''}
                      ` : ''}
                      <button type="button" class="btn" data-sync-rename="${esc(m.hostId)}" aria-label="改名 ${esc(displayName)}"${S.busy || S.renamingSaving ? ' disabled' : ''}>改名</button>
                      ${showUpdBtn ? `<button type="button" class="btn${forceMode ? ' danger' : ' primary'}" data-sync-update-host="${esc(m.hostId)}" data-sync-update-force="${forceMode ? '1' : '0'}" aria-label="更新 ${esc(displayName)}"${S.busy || S.multiUpdateTriggering || isHostTriggering ? ' disabled' : ''}>${esc(updBtnLabel)}</button>` : ''}
                      ${!isSelf ? `<button type="button" class="btn" data-sync-revoke="${esc(m.hostId)}" aria-label="吊销 ${esc(displayName)}"${S.busy ? ' disabled' : ''}>${isRevoking ? '吊销中…' : '吊销'}</button>` : ''}
                    `}
                  </div>
                  ${uView.isProgressing ? `<div class="multi-row-prog"><div class="multi-row-prog-fill${isIndet ? ' is-indeterminate' : ''}"${isSelf ? ' data-multi-self-prog-fill="1"' : ''} style="width:${progWidth}%"></div></div>` : ''}
                </div>`;
              }).join('');
            })()}
          </div>
        </div>`}

      ${S.recoveryPhrase ? `
        <div class="s-card s-card-accent">
          <div class="conn-sec-hd">
            <strong>24 词灾备恢复口令（请离线妥善抄录，关闭后不再展示）</strong>
            <div class="sync-btn-row">
              <button type="button" class="btn" data-sync-copy-phrase="1">复制口令</button>
              <button type="button" class="btn primary" data-sync-dismiss-phrase="1">我已妥善抄录，关闭提示</button>
            </div>
          </div>
          <code class="sync-phrase-box">${esc(S.recoveryPhrase)}</code>
        </div>` : ''}

      ${S.dryRun ? `
        <div class="s-card s-card-warn">
          <div class="conn-sec-hd" style="margin-bottom:0">
            <strong>首次合并试算预览（已自动生成本地安全备份）</strong>
            ${S.dryRun.spaceId ? `<span class="cr-mono-chip">Space: ${esc(S.dryRun.spaceId)}</span>` : ''}
          </div>
          <div class="sync-dryrun-grid">
            <div class="sync-dryrun-tile"><span>本机存量任务</span><strong>${Number(S.dryRun.localTaskCount || 0)}</strong></div>
            <div class="sync-dryrun-tile"><span>空间远端任务</span><strong>${Number(S.dryRun.remoteTaskCount || 0)}</strong></div>
            <div class="sync-dryrun-tile"><span>外部任务匹配去重</span><strong>${Number(S.dryRun.matchedExternalTasks || 0)}</strong></div>
            <div class="sync-dryrun-tile"><span>保留本机独有</span><strong>${Number(S.dryRun.localOnlyTasksKept || 0)}</strong></div>
            <div class="sync-dryrun-tile"><span>新增空间任务</span><strong>${Number(S.dryRun.remoteOnlyTasksAdded || 0)}</strong></div>
            <div class="sync-dryrun-tile"><span>状态差异（按最新时间）</span><strong>${Number(S.dryRun.statusConflicts || 0)}</strong></div>
            <div class="sync-dryrun-tile"><span>钉钉重复任务合并</span><strong>${Number(S.dryRun.dingTalkDupsMerged || 0)}</strong></div>
            <div class="sync-dryrun-tile"><span>回写幂等键合并</span><strong>${Number(S.dryRun.writebackKeysMerged || 0)}</strong></div>
            <div class="sync-dryrun-tile"><span>延迟按需拉取附件</span><strong>${Number(S.dryRun.attachmentsDeferred || 0)}</strong></div>
          </div>
          <div class="conn-confirm-acts">
            <button type="button" class="btn primary" data-sync-confirm-join="merge"${S.busy ? ' disabled' : ''}>${S.busyAction === 'join' ? '加入合并中…' : '智能合并两边数据（推荐）'}</button>
            <button type="button" class="btn danger" data-sync-confirm-join="reset"${S.busy ? ' disabled' : ''}>${S.busyAction === 'join' ? '覆盖中…' : '以空间为准覆盖本机'}</button>
            <button type="button" class="btn" data-sync-cancel-join="1"${S.busy ? ' disabled' : ''}>取消</button>
          </div>
        </div>` : ''}

      ${S.migrateOpen ? `
        <div class="s-card s-card-accent">
          <div class="conn-sec-hd">
            <span class="cr-section-lbl">平滑迁移至新信箱</span>
            <button type="button" class="btn" data-sync-toggle-migrate="1"${S.busy ? ' disabled' : ''}>关闭</button>
          </div>
          <div class="s-grid-2">
            <div class="s-field">
              <label for="syncMigKind"><span>目标信箱类型</span></label>
              <select id="syncMigKind" class="native-sel">
                <option value="relay"${migKind === 'relay' ? ' selected' : ''}>StarHelm Relay 盲信箱</option>
                <option value="webdav"${migKind === 'webdav' ? ' selected' : ''}>WebDAV（坚果云 / NAS / Alist）</option>
              </select>
            </div>
            <div class="s-field">
              <label for="syncMigUrl"><span>${migKind === 'webdav' ? '目标 WebDAV 地址' : '目标 Relay 地址'}</span></label>
              <input type="text" id="syncMigUrl" class="native-input" value="${esc(S.drafts.migUrl)}" placeholder="${migKind === 'webdav' ? '例如：https://dav.jianguoyun.com/dav/StarHelm' : '例如：https://relay.example.com/starhelm-relay'}" />
            </div>
          </div>
          ${migKind === 'relay' ? `
            <div class="s-field">
              <label for="syncMigInviteToken"><span>目标空间邀请码（可选）</span></label>
              <input type="text" id="syncMigInviteToken" class="native-input" value="${esc(S.drafts.migInviteToken)}" placeholder="留空表示开放注册模式" />
            </div>
          ` : `
            <div class="s-grid-2">
              <div class="s-field">
                <label for="syncMigUser"><span>目标 WebDAV 账号</span></label>
                <input type="text" id="syncMigUser" class="native-input" value="${esc(S.drafts.migWebdavUser)}" placeholder="输入 WebDAV 用户名" />
              </div>
              <div class="s-field">
                <label for="syncMigPass"><span>目标 WebDAV 密码 / 应用密码</span></label>
                <input type="password" id="syncMigPass" class="native-input" value="${esc(S.drafts.migPass)}" placeholder="输入密码或应用专用密码" />
              </div>
            </div>
          `}
          <div class="sync-act-foot">
            <button type="button" class="btn primary" data-sync-do-migrate="1"${S.busy ? ' disabled' : ''}>${S.busyAction === 'migrate' ? '迁移中…' : '确认并执行迁移'}</button>
          </div>
        </div>` : ''}

      <div class="s-card">
        <div class="conn-sec-hd">
          <span class="cr-section-lbl">本地仓库映射与交接策略</span>
          <button type="button" class="btn" data-sync-scan-repos="1"${S.busy ? ' disabled' : ''}>${S.busyAction === 'scan' ? '扫描中…' : '自动扫描本地仓库'}</button>
        </div>
        ${mappings.length === 0 ? `<div class="conn-hint-muted">暂无仓库映射</div>` : `
          <div class="sync-list">
            ${mappings.map(mp => `
              <div class="sync-repo-row">
                <div class="sync-repo-info">
                  <strong title="${esc(mp.repoName)}">${esc(mp.repoName)}</strong>
                  <div class="sync-repo-path" title="${esc(mp.localPath)}">${esc(mp.localPath)}</div>
                </div>
                <select class="native-sel sync-repo-sel" data-sync-wip-mode="${esc(mp.repoCanonicalId)}" data-prev-val="${esc(mp.wipBranchMode || 'off')}">
                  <option value="off"${mp.wipBranchMode === 'off' ? ' selected' : ''}>仅加密增量包</option>
                  <option value="manual_on_handoff"${mp.wipBranchMode === 'manual_on_handoff' ? ' selected' : ''}>接管时推 WIP 分支</option>
                  <option value="auto_on_pause"${mp.wipBranchMode === 'auto_on_pause' ? ' selected' : ''}>暂停自动推 WIP 分支</option>
                </select>
              </div>`).join('')}
          </div>`}
      </div>

      <div class="s-card">
        <div class="conn-sec-hd"><span class="cr-section-lbl">协同策略与安全边界</span></div>
        <div class="sync-opt-list">
          <label class="sync-opt-row">
            <span>优先作为钉钉 / 外部来源主拉取机</span>
            <input type="checkbox" data-sync-bool="preferIntakeHost"${sc.preferIntakeHost ? ' checked' : ''}${S.optionBusyByKey.preferIntakeHost ? ' disabled' : ''} />
          </label>
          <label class="sync-opt-row">
            <span>每轮结束自动上传加密工作区增量包</span>
            <input type="checkbox" data-sync-bool="autoDeltaOnPause"${sc.autoDeltaOnPause ? ' checked' : ''}${S.optionBusyByKey.autoDeltaOnPause ? ' disabled' : ''} />
          </label>
          <label class="sync-opt-row">
            <span>同局域网 / Tailscale 直连热同步</span>
            <input type="checkbox" data-sync-bool="enableLanHotSync"${sc.enableLanHotSync ? ' checked' : ''}${S.optionBusyByKey.enableLanHotSync ? ' disabled' : ''} />
          </label>
          <label class="sync-opt-row">
            <span>同步第三方平台凭据</span>
            <input type="checkbox" data-sync-creds-toggle="1"${sc.syncCredentials ? ' checked' : ''}${S.optionBusyByKey.syncCredentials ? ' disabled' : ''} />
          </label>
        </div>
      </div>
    `;
  }

  function captureSettingsTab(draftCfg) {
    if (!document.getElementById('setSyncEnabled')) return;
    const sc = ensureDraftSync(draftCfg);
    const en = document.getElementById('setSyncEnabled');
    if (en) sc.enabled = Boolean(en.checked);
    const kind = document.getElementById('setSyncMailboxKind');
    if (kind) {
      sc.mailboxKind = kind.value || 'relay';
      S.draftMailboxKind = sc.mailboxKind;
    }
    const rUrl = document.getElementById('setSyncRelayUrl');
    if (rUrl) sc.relayUrl = rUrl.value.trim().replace(/\/+$/, '');
    const wUrl = document.getElementById('setSyncWebdavUrl');
    if (wUrl) sc.webdavUrl = wUrl.value.trim().replace(/\/+$/, '');
    const wUser = document.getElementById('setSyncWebdavUser');
    if (wUser) sc.webdavUsername = wUser.value.trim();
    const wPass = document.getElementById('setSyncWebdavPass');
    if (wPass && wPass.value) sc.webdavPassword = wPass.value;

    const prefIntake = document.querySelector('[data-sync-bool="preferIntakeHost"]');
    if (prefIntake) sc.preferIntakeHost = Boolean(prefIntake.checked);
    const autoDelta = document.querySelector('[data-sync-bool="autoDeltaOnPause"]');
    if (autoDelta) sc.autoDeltaOnPause = Boolean(autoDelta.checked);
    const lanHot = document.querySelector('[data-sync-bool="enableLanHotSync"]');
    if (lanHot) sc.enableLanHotSync = Boolean(lanHot.checked);
    const creds = document.querySelector('[data-sync-creds-toggle]');
    if (creds) sc.syncCredentials = Boolean(creds.checked);
  }

  const REMOTE_HOST_MONITOR_SVG = '<svg class="rhb-ico" width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="2" y="3" width="20" height="14" rx="2"/><path d="M8 21h8M12 17v4"/></svg>';

  function normalizePathKey(p) {
    return String(p || '').trim().replace(/\\/g, '/').replace(/\/+$/, '').toLowerCase();
  }

  function getSyncStatusFrom(snap) {
    return snap?.syncStatus || S.status || C()?.ui?.snap?.syncStatus || null;
  }

  function getSelfHostIdFrom(snap) {
    const s = snap || C()?.ui?.snap;
    return String(s?.syncStatus?.hostId || s?.connectStatus?.hostId || S.status?.hostId || '').trim();
  }

  function getCanonicalIdForLocalRepo(repoPath, snap) {
    const target = normalizePathKey(repoPath);
    if (!target) return '';
    const ss = getSyncStatusFrom(snap);
    const mappings = Array.isArray(ss?.repoMappings) ? ss.repoMappings : [];
    const hit = mappings.find(mp => normalizePathKey(mp?.localPath) === target);
    return hit ? String(hit.repoCanonicalId || '').trim() : '';
  }

  function lookupAlias(aliases, hidLower) {
    if (!aliases || typeof aliases !== 'object' || !hidLower) return '';
    for (const [k, v] of Object.entries(aliases)) {
      if (String(k || '').trim().toLowerCase() === hidLower) {
        const clean = String(v || '').trim();
        if (clean) return clean;
      }
    }
    return '';
  }

  function resolveCustomHostName(hostId, snap, fallbackName = '') {
    const hid = String(hostId || '').trim();
    const fb = String(fallbackName || '').trim();
    if (!hid) return fb;
    const hidLower = hid.toLowerCase();
    const s = snap || C()?.ui?.snap;
    const ss = getSyncStatusFrom(s);

    // 1) ss.memberAliases[hostId]
    const alias = lookupAlias(ss?.memberAliases, hidLower);
    if (alias) return alias;

    // 2) member.customName in ss.members
    const members = Array.isArray(ss?.members) ? ss.members : [];
    const mem = members.find(m => String(m?.hostId || '').trim().toLowerCase() === hidLower) || null;
    const memCustom = String(mem?.customName || '').trim();
    if (memCustom) return memCustom;

    // 3) peer.hostName in ss.peers
    const peers = Array.isArray(ss?.peers) ? ss.peers : [];
    const peer = peers.find(p => String(p?.hostId || '').trim().toLowerCase() === hidLower) || null;
    const peerName = String(peer?.hostName || '').trim();
    if (peerName) return peerName;

    // 4) if hostId === ss.hostId, ss.hostName
    const selfHost = getSelfHostIdFrom(s);
    if (selfHost && hidLower === selfHost.toLowerCase()) {
      const selfName = String(ss?.hostName || s?.connectStatus?.hostName || '').trim();
      if (selfName) return selfName;
    }

    // 5) fallbackName (e.g. task.ownerHostName)
    if (fb) return fb;

    // 6) member.hostName
    const memName = String(mem?.hostName || '').trim();
    if (memName) return memName;

    // 7) hostId
    return hid;
  }

  function resolveHostNameById(hostId, snap) {
    const hid = String(hostId || '').trim();
    if (!hid) return '';
    const s = snap || C()?.ui?.snap;
    const selfHost = getSelfHostIdFrom(s);
    const fb = (selfHost && hid.toLowerCase() === selfHost.toLowerCase()) ? '本机' : '';
    return resolveCustomHostName(hid, s, fb);
  }

  const EXEC_POLICY_MODES = [
    { id: 'auto', label: '自动竞争' },
    { id: 'ordered', label: '顺序优先' },
    { id: 'round_robin', label: '轮换均衡' },
    { id: 'random', label: '随机分配' },
    { id: 'least_busy', label: '最闲优先' },
  ];
  const EXEC_POLICY_LABEL_MAP = Object.freeze({
    auto: '自动竞争',
    ordered: '顺序优先',
    round_robin: '轮换均衡',
    random: '随机分配',
    least_busy: '最闲优先',
  });

  function getExecPolicyInfo(syncStatus) {
    const ss = (syncStatus && typeof syncStatus === 'object' && syncStatus.syncStatus && typeof syncStatus.syncStatus === 'object')
      ? syncStatus.syncStatus
      : (syncStatus || S.status || C()?.ui?.snap?.syncStatus || null);
    const rawMode = String(ss?.execMode || '').trim().toLowerCase();
    const prefId = String(ss?.preferredExecHostId || '').trim();
    const prefLower = prefId.toLowerCase();
    const mode = Object.prototype.hasOwnProperty.call(EXEC_POLICY_LABEL_MAP, rawMode)
      ? rawMode
      : (prefId ? 'ordered' : 'auto');
    const modeLabel = EXEC_POLICY_LABEL_MAP[mode] || '自动竞争';

    const selfId = String(ss?.hostId || '').trim();
    const selfLower = selfId.toLowerCase();
    const members = Array.isArray(ss?.members) ? ss.members : [];
    const peers = Array.isArray(ss?.peers) ? ss.peers : [];
    const peerByIdLower = new Map();
    for (const p of peers) {
      const pid = String(p?.hostId || '').trim();
      if (pid) peerByIdLower.set(pid.toLowerCase(), p);
    }

    const desktopCanonicalByLower = new Map();
    const desktopIds = [];
    const mobileLowerSet = new Set();
    for (const m of members) {
      const hid = String(m?.hostId || '').trim();
      if (!hid) continue;
      const low = hid.toLowerCase();
      const role = String(m?.role || '').trim().toLowerCase();
      if (role === 'mobile_client' || role === 'mobile') {
        mobileLowerSet.add(low);
        continue;
      }
      if (!desktopCanonicalByLower.has(low)) {
        desktopCanonicalByLower.set(low, hid);
        desktopIds.push(hid);
      }
    }
    if (desktopIds.length === 0) {
      if (selfId && !desktopCanonicalByLower.has(selfLower)) {
        desktopCanonicalByLower.set(selfLower, selfId);
        desktopIds.push(selfId);
      }
      for (const p of peers) {
        const pid = String(p?.hostId || '').trim();
        if (!pid) continue;
        const low = pid.toLowerCase();
        const role = String(p?.role || '').trim().toLowerCase();
        if (role === 'mobile_client' || role === 'mobile') {
          mobileLowerSet.add(low);
          continue;
        }
        if (!desktopCanonicalByLower.has(low)) {
          desktopCanonicalByLower.set(low, pid);
          desktopIds.push(pid);
        }
      }
    }

    const rawInputOrder = Array.isArray(ss?.execHostOrder) && ss.execHostOrder.length > 0
      ? ss.execHostOrder
      : (prefId ? [prefId] : []);
    const seenOrder = new Set();
    const rawOrder = [];
    for (const entry of rawInputOrder) {
      const clean = String(entry || '').trim();
      if (!clean) continue;
      const low = clean.toLowerCase();
      if (mobileLowerSet.has(low) || seenOrder.has(low)) continue;
      if (members.length > 0 && !desktopCanonicalByLower.has(low)) continue;
      seenOrder.add(low);
      rawOrder.push(desktopCanonicalByLower.get(low) || clean);
    }
    const order = rawOrder.slice();
    for (const hid of desktopIds) {
      const low = hid.toLowerCase();
      if (!seenOrder.has(low)) {
        seenOrder.add(low);
        order.push(hid);
      }
    }

    const isHostOnline = hid => {
      const low = String(hid || '').trim().toLowerCase();
      if (!low) return false;
      if (selfLower && low === selfLower) return true;
      const peer = peerByIdLower.get(low);
      if (peer) return Boolean(peer.online);
      if (prefLower && low === prefLower && ss?.preferredExecHostOnline !== undefined) {
        return Boolean(ss.preferredExecHostOnline);
      }
      return false;
    };

    let activeHostId = '';
    let activeOnline = false;
    const backendActiveRaw = String(ss?.activeExecHostId || '').trim();
    if (backendActiveRaw) {
      const bLow = backendActiveRaw.toLowerCase();
      activeHostId = desktopCanonicalByLower.get(bLow) || backendActiveRaw;
      activeOnline = (peerByIdLower.has(bLow) || (selfLower && bLow === selfLower) || (prefLower && bLow === prefLower && ss?.preferredExecHostOnline !== undefined))
        ? isHostOnline(activeHostId)
        : true;
    } else if (mode === 'ordered') {
      const firstOnline = order.find(hid => isHostOnline(hid)) || '';
      if (firstOnline) {
        activeHostId = firstOnline;
        activeOnline = true;
      }
    }

    const activeLower = activeHostId.toLowerCase();
    const activeIsSelf = Boolean(selfLower && activeLower && activeLower === selfLower);
    const activeHostName = activeHostId
      ? (resolveCustomHostName(activeHostId, { syncStatus: ss }, activeIsSelf ? (ss?.hostName || '本机') : '') || activeHostId)
      : '';
    const isFailover = Boolean(
      mode === 'ordered' &&
      activeHostId &&
      activeOnline &&
      order.length > 0 &&
      order[0].toLowerCase() !== activeLower
    );

    let autoLabel = '自动（任意在线主机）';
    if (mode === 'ordered') {
      autoLabel = (activeOnline && activeHostName)
        ? `自动（顺序优先：${activeHostName}）`
        : '自动（顺序优先）';
    } else if (mode === 'round_robin') {
      autoLabel = '自动（轮换均衡）';
    } else if (mode === 'random') {
      autoLabel = '自动（随机分配）';
    } else if (mode === 'least_busy') {
      autoLabel = '自动（最闲优先）';
    }

    return {
      mode,
      modeLabel,
      autoLabel,
      order,
      rawOrder,
      activeHostId,
      activeHostName,
      activeOnline,
      isFailover,
    };
  }

  function getPreferredExecHostInfo(syncStatus) {
    const ss = (syncStatus && typeof syncStatus === 'object' && syncStatus.syncStatus && typeof syncStatus.syncStatus === 'object')
      ? syncStatus.syncStatus
      : (syncStatus || S.status || C()?.ui?.snap?.syncStatus || null);
    const policy = getExecPolicyInfo(ss);
    const prefId = String(ss?.preferredExecHostId || '').trim() || (policy.mode === 'ordered' ? (policy.activeHostId || policy.order[0] || '') : '');
    if (!prefId || (ss?.execMode && policy.mode !== 'ordered')) return null;
    const prefLower = prefId.toLowerCase();
    const selfId = String(ss?.hostId || '').trim();
    const isSelf = Boolean(selfId && prefLower === selfId.toLowerCase());
    const displayName = resolveCustomHostName(prefId, { syncStatus: ss }, isSelf ? (ss?.hostName || '本机') : '') || prefId;
    const online = ss?.preferredExecHostOnline !== undefined
      ? Boolean(ss.preferredExecHostOnline)
      : Boolean(policy.activeOnline && policy.activeHostId && policy.activeHostId.toLowerCase() === prefLower);
    return {
      hostId: prefId,
      displayName,
      online,
      isSelf,
    };
  }

  function getPolicyDefaultDispatchHost(snap) {
    const s = snap || C()?.ui?.snap;
    const hosts = getDispatchTargetHosts(s);
    if (hosts.length < 2) return null;
    const ss = getSyncStatusFrom(s);
    const policy = getExecPolicyInfo(ss);
    if (!policy || policy.mode === 'auto') return null;

    const isHostDispatchable = h => {
      if (!h) return false;
      if (h.isSelf) return true;
      if (!h.online || !h.reachable) return false;
      if (Array.isArray(h.readyStations) && h.readyStations.length > 0 && !h.readyStations.some(st => st && st.ready !== false)) {
        return false;
      }
      return true;
    };

    const byIdLower = new Map();
    for (const h of hosts) {
      const low = String(h?.hostId || '').trim().toLowerCase();
      if (low) byIdLower.set(low, h);
    }

    if (policy.mode === 'ordered') {
      const order = Array.isArray(policy.order) ? policy.order : [];
      for (const hid of order) {
        const h = byIdLower.get(String(hid || '').trim().toLowerCase());
        if (isHostDispatchable(h)) return h;
      }
    }

    const activeLower = String(policy.activeHostId || '').trim().toLowerCase();
    if (activeLower) {
      const h = byIdLower.get(activeLower);
      if (isHostDispatchable(h)) return h;
    }

    if (policy.mode === 'least_busy') {
      const orderLower = Array.isArray(policy.order) ? policy.order.map(id => String(id || '').trim().toLowerCase()) : [];
      const cands = hosts.filter(isHostDispatchable);
      cands.sort((a, b) => {
        const ra = Math.max(0, Number(a.activeRuns || 0));
        const rb = Math.max(0, Number(b.activeRuns || 0));
        if (ra !== rb) return ra - rb;
        const ia = orderLower.indexOf(String(a.hostId || '').trim().toLowerCase());
        const ib = orderLower.indexOf(String(b.hostId || '').trim().toLowerCase());
        return (ia === -1 ? 9999 : ia) - (ib === -1 ? 9999 : ib);
      });
      if (cands.length > 0) return cands[0];
    }

    return null;
  }

  function getDispatchTargetHosts(snap) {
    const s = snap || C()?.ui?.snap;
    const ss = getSyncStatusFrom(s);
    if (!ss || !ss.enabled) return [];
    const selfHostId = getSelfHostIdFrom(s);
    const selfHostName = resolveCustomHostName(selfHostId, s, ss.hostName || s?.connectStatus?.hostName || '本机') || '本机';
    const rawPeers = Array.isArray(ss.peers) ? ss.peers : [];
    const remoteDesktopPeers = rawPeers.filter(p => {
      if (!p || !p.hostId) return false;
      const pid = String(p.hostId).trim();
      if (!pid) return false;
      if (selfHostId && pid.toLowerCase() === selfHostId.toLowerCase()) return false;
      const role = String(p.role || '').trim().toLowerCase();
      if (role === 'mobile' || role === 'mobile_client') return false;
      return true;
    });
    if (remoteDesktopPeers.length === 0) return [];

    const tasks = Array.isArray(s?.tasks) ? s.tasks : [];
    let localRunningCount = 0;
    for (let i = 0; i < tasks.length; i++) {
      const t = tasks[i];
      if (!t || (t.st !== 'running' && t.st !== 'needs_me')) continue;
      const oid = String(t.ownerHostId || '').trim();
      if (!oid || (selfHostId && oid.toLowerCase() === selfHostId.toLowerCase())) {
        localRunningCount++;
      }
    }
    const localMaxConc = Math.max(1, Number(s?.settings?.maxConcurrency || 4));
    const localMappings = Array.isArray(ss.repoMappings) ? ss.repoMappings : [];
    const localRepos = Array.isArray(s?.settings?.repos) ? s.settings.repos : [];
    const mappedLocalRepos = localMappings
      .filter(mp => mp && mp.repoCanonicalId)
      .map(mp => {
        const matched = localRepos.find(r => normalizePathKey(r.path) === normalizePathKey(mp.localPath));
        return {
          canonicalId: String(mp.repoCanonicalId).trim(),
          name: String(mp.repoName || matched?.name || mp.repoCanonicalId).trim(),
          path: String(mp.localPath || matched?.path || '').trim(),
          isGit: matched ? Boolean(matched.isGit) : true,
        };
      });

    const selfEntry = {
      hostId: selfHostId,
      hostName: selfHostName,
      role: 'desktop_admin',
      isSelf: true,
      online: true,
      connectEnabled: true,
      reachable: true,
      activeRuns: localRunningCount,
      maxConcurrency: localMaxConc,
      loadText: localRunningCount > 0 ? `${localRunningCount}/${localMaxConc}` : '空闲',
      readyStations: Array.isArray(s?.stations) ? s.stations : [],
      repoEntries: mappedLocalRepos,
      mappedRepos: mappedLocalRepos.map(r => r.canonicalId),
    };

    const mappedRemotes = remoteDesktopPeers.map(p => {
      const online = Boolean(p.online);
      const connectEnabled = p.connectEnabled !== false;
      const reachable = Boolean(online && connectEnabled);
      const activeRuns = Math.max(0, Number(p.activeRuns || 0));
      const maxConcurrency = Math.max(0, Number(p.maxConcurrency || 0));
      const loadText = !online
        ? '离线'
        : (!connectEnabled
            ? '未开直连'
            : (activeRuns <= 0 ? '空闲' : (maxConcurrency > 0 ? `${activeRuns}/${maxConcurrency}` : `忙碌 ${activeRuns}`)));
      const loadRatio = maxConcurrency > 0 ? (activeRuns / maxConcurrency) : (activeRuns / 4);
      const rawRepoEntries = Array.isArray(p.repoEntries) ? p.repoEntries : [];
      const rawMappedIds = Array.isArray(p.mappedRepos) ? p.mappedRepos : [];
      const repoEntries = rawRepoEntries.length > 0
        ? rawRepoEntries.filter(r => r && r.canonicalId).map(r => ({
            canonicalId: String(r.canonicalId).trim(),
            name: String(r.name || r.canonicalId).trim(),
          }))
        : rawMappedIds.filter(Boolean).map(cid => {
            const cleanCid = String(cid).trim();
            const localMatch = localMappings.find(mp => String(mp?.repoCanonicalId || '').trim().toLowerCase() === cleanCid.toLowerCase());
            return {
              canonicalId: cleanCid,
              name: String(localMatch?.repoName || cleanCid.split('/').pop() || cleanCid).trim(),
            };
          });
      return {
        hostId: String(p.hostId).trim(),
        hostName: resolveCustomHostName(p.hostId, s, p.hostName) || String(p.hostName || p.hostId).trim(),
        role: String(p.role || 'desktop_admin').trim(),
        isSelf: false,
        online,
        connectEnabled,
        reachable,
        activeRuns,
        maxConcurrency,
        loadText,
        _loadRatio: loadRatio,
        readyStations: Array.isArray(p.readyStations) ? p.readyStations : [],
        repoEntries,
        mappedRepos: rawMappedIds,
      };
    });

    mappedRemotes.sort((a, b) => {
      if (a.reachable !== b.reachable) return a.reachable ? -1 : 1;
      if (a.reachable && b.reachable) {
        if (a._loadRatio !== b._loadRatio) return a._loadRatio - b._loadRatio;
        if (a.activeRuns !== b.activeRuns) return a.activeRuns - b.activeRuns;
      }
      if (a.online !== b.online) return a.online ? -1 : 1;
      return a.hostName.localeCompare(b.hostName);
    });

    return [selfEntry, ...mappedRemotes];
  }

  function getRemoteHostBadgeInfo(task, snap) {
    if (!task) return null;
    const s = snap || C()?.ui?.snap;
    const ss = getSyncStatusFrom(s);
    const selfHost = getSelfHostIdFrom(s);
    const peers = Array.isArray(ss?.peers) ? ss.peers : [];
    const findPeer = hid => peers.find(p => String(p?.hostId || '').trim().toLowerCase() === hid.toLowerCase()) || null;

    const ownerHostId = String(task.ownerHostId || '').trim();
    if (ownerHostId && (selfHost ? ownerHostId.toLowerCase() !== selfHost.toLowerCase() : Boolean(ss?.enabled))) {
      const peer = findPeer(ownerHostId);
      const hostName = resolveCustomHostName(ownerHostId, s, task.ownerHostName);
      const online = peer ? Boolean(peer.online) : true;
      const connectEnabled = peer ? (peer.connectEnabled !== false) : true;
      const reachable = Boolean(online && connectEnabled);
      const stateTip = !online ? '当前离线' : (!connectEnabled ? '在线·未开直连' : '在线');
      return {
        kind: 'owner',
        hostId: ownerHostId,
        hostName,
        online,
        connectEnabled,
        reachable,
        label: hostName,
        title: `由「${hostName}」执行（${stateTip}）`,
      };
    }

    const targetHostId = String(task.targetHostId || task.scheduledDispatch?.targetHostId || '').trim();
    if (targetHostId && task.st === 'inbox' && (selfHost ? targetHostId.toLowerCase() !== selfHost.toLowerCase() : Boolean(ss?.enabled))) {
      const peer = findPeer(targetHostId);
      const hostName = resolveCustomHostName(targetHostId, s, peer?.hostName);
      const online = peer ? Boolean(peer.online) : true;
      const connectEnabled = peer ? (peer.connectEnabled !== false) : true;
      const reachable = Boolean(online && connectEnabled);
      const stateTip = !online ? '（当前离线）' : (!connectEnabled ? '（未开直连）' : '');
      return {
        kind: 'target',
        hostId: targetHostId,
        hostName,
        online,
        connectEnabled,
        reachable,
        label: '→ ' + hostName,
        title: `计划在「${hostName}」执行${stateTip}`,
      };
    }

    return null;
  }

  function renderHostPillHTML({ label, title, online, reachable, kind = 'owner', compact = false, extraClass = '' }) {
    const toneCls = !online ? 'is-offline' : (reachable ? 'is-online' : 'is-amber');
    const kindCls = kind === 'target' ? 'is-target' : 'is-owner';
    const cls = ['remote-host-badge', toneCls, kindCls, compact ? 'is-compact' : '', extraClass].filter(Boolean).join(' ');
    return `<span class="${cls}" title="${esc(title || label)}"><i class="rhb-dot" aria-hidden="true"></i>${REMOTE_HOST_MONITOR_SVG}<span class="rhb-name">${esc(label)}</span>${!online ? '<span class="rhb-state">离线</span>' : ''}</span>`;
  }

  function renderRemoteHostBadge(task, snap, opts = {}) {
    const info = getRemoteHostBadgeInfo(task, snap);
    if (!info) return '';
    return renderHostPillHTML({
      label: info.label,
      title: info.title,
      online: info.online,
      reachable: info.reachable,
      kind: info.kind,
      compact: Boolean(opts.compact),
      extraClass: String(opts.extraClass || ''),
    });
  }

  function renderHostBadgeById(hostId, snap, opts = {}) {
    const hid = String(hostId || '').trim();
    if (!hid) return '';
    const s = snap || C()?.ui?.snap;
    const ss = getSyncStatusFrom(s);
    const selfHost = getSelfHostIdFrom(s);
    const isSelf = Boolean(selfHost && hid.toLowerCase() === selfHost.toLowerCase());
    if (isSelf && !opts.includeSelf) return '';
    const peers = Array.isArray(ss?.peers) ? ss.peers : [];
    const peer = isSelf ? null : (peers.find(p => String(p?.hostId || '').trim().toLowerCase() === hid.toLowerCase()) || null);
    const hostName = resolveCustomHostName(
      hid,
      s,
      isSelf ? (ss?.hostName || s?.connectStatus?.hostName || '本机') : peer?.hostName
    ) || (isSelf ? '本机' : hid);
    const online = isSelf ? true : (peer ? Boolean(peer.online) : true);
    const connectEnabled = isSelf ? true : (peer ? (peer.connectEnabled !== false) : true);
    const reachable = Boolean(online && connectEnabled);
    const prefix = String(opts.prefix || '');
    const displayLabel = isSelf && opts.selfLabel ? opts.selfLabel : (prefix ? `${prefix}${hostName}` : hostName);
    const stateTip = isSelf ? '本机' : (!online ? '当前离线' : (!connectEnabled ? '在线·未开直连' : '在线'));
    return renderHostPillHTML({
      label: displayLabel,
      title: opts.title || `执行主机：${hostName}（${stateTip}）`,
      online,
      reachable,
      kind: isSelf ? 'target' : 'owner',
      compact: opts.compact !== false,
      extraClass: String(opts.extraClass || ''),
    });
  }

  function getRemoteOwnerInfo(task, snap) {
    const s = snap || C()?.ui?.snap;
    const selfHost = String(s?.syncStatus?.hostId || s?.connectStatus?.hostId || S.status?.hostId || '').trim();
    const ownerHostId = String(task?.ownerHostId || '').trim();
    if (!ownerHostId) return null;
    if (selfHost && ownerHostId.toLowerCase() === selfHost.toLowerCase()) return null;
    if (!selfHost && !s?.syncStatus?.enabled && !S.status?.enabled) return null;
    const peers = Array.isArray(s?.syncStatus?.peers)
      ? s.syncStatus.peers
      : (Array.isArray(S.status?.peers) ? S.status.peers : []);
    const peer = peers.find(p => String(p?.hostId || '').trim().toLowerCase() === ownerHostId.toLowerCase()) || null;
    const hostName = resolveCustomHostName(ownerHostId, s, task?.ownerHostName);
    const peerOnline = peer ? Boolean(peer.online) : true;
    const connectEnabled = peer ? (peer.connectEnabled !== false) : true;
    return {
      hostId: ownerHostId,
      hostName,
      online: peerOnline,
      peerOnline,
      connectEnabled,
      peer,
    };
  }

  function getRemoteBannerState(task, snap) {
    const info = getRemoteOwnerInfo(task, snap);
    if (!info) return null;
    const probe = task?.id ? S.remoteScreenByTask[task.id] : null;
    const online = Boolean(info.online ?? info.peerOnline);
    const connectEnabled = info.connectEnabled !== false;
    const reachable = (probe && typeof probe.reachable === 'boolean')
      ? probe.reachable
      : Boolean(online && connectEnabled);
    const hostName = resolveCustomHostName(info.hostId, snap, probe?.hostName || info.hostName);
    const error = String(probe?.error || '').trim();
    const isActive = task.st === 'running' || task.st === 'queued' || task.st === 'needs_me' || task.st === 'paused' || task.st === 'review';
    return {
      ...info,
      hostName,
      online,
      connectEnabled,
      reachable,
      error,
      isActive,
    };
  }

  function renderOwnerBadge(task, snap, opts = {}) {
    return renderRemoteHostBadge(task, snap, opts);
  }

  function renderHandoffButton(task, snap) {
    const info = getRemoteOwnerInfo(task, snap);
    if (!info) return '';
    return `<button type="button" class="btn" data-sync-handoff-task="${esc(task.id)}">接管到本机</button>`;
  }

  function renderRemoteControlBannerInner(task, st) {
    if (st.reachable) {
      const headline = st.isActive
        ? `远程遥控 · 实际运行于「${esc(st.hostName)}」· 实时画面同步中`
        : `远程任务 · 实际执行于「${esc(st.hostName)}」`;
      return `
        <div class="sync-remote-banner-l">
          <span class="sync-remote-dot is-online" aria-hidden="true">●</span>
          <div class="sync-remote-banner-txt">
            <strong>${headline}</strong>
          </div>
        </div>
        <div class="sync-remote-banner-acts">
          <button type="button" class="btn sync-remote-refresh-btn" data-sync-refresh-remote-screen="${esc(task.id)}" title="立即从「${esc(st.hostName)}」刷新远程画面">刷新画面</button>
          <button type="button" class="btn" data-sync-handoff-task="${esc(task.id)}" title="将任务所有权与最新工作区增量包切换到本机执行">接管到本机</button>
        </div>`;
    }
    const errTitleAttr = st.error ? ` title="${esc(st.error)}"` : '';
    const dotHtml = st.online
      ? '<span class="sync-remote-dot is-warn" aria-hidden="true">●</span>'
      : '<span class="sync-remote-dot is-offline" aria-hidden="true">○</span>';
    const headline = st.online
      ? `「${esc(st.hostName)}」在线 · 未建立直连隧道（展示同步快照）`
      : `「${esc(st.hostName)}」当前离线 · 展示最近同步快照`;
    return `
      <div class="sync-remote-banner-l">
        ${dotHtml}
        <div class="sync-remote-banner-txt">
          <strong${errTitleAttr}>${headline}</strong>
        </div>
      </div>
      <div class="sync-remote-banner-acts">
        <button type="button" class="btn sync-remote-refresh-btn" data-sync-refresh-remote-screen="${esc(task.id)}" title="重新连接「${esc(st.hostName)}」并刷新画面">刷新画面</button>
        <button type="button" class="btn primary" data-sync-handoff-task="${esc(task.id)}" title="将任务所有权与最新工作区增量包切换到本机执行">接管到本机</button>
      </div>`;
  }

  function renderRemoteControlBanner(task, snap) {
    const st = getRemoteBannerState(task, snap);
    if (!st) return '';
    return `<div class="sync-remote-banner ${st.reachable ? 'is-online' : 'is-offline'}" id="syncRemoteBanner" data-remote-banner-task="${esc(task.id)}" role="status">${renderRemoteControlBannerInner(task, st)}</div>`;
  }

  function patchRemoteBannerInPlace(taskId) {
    const core = C();
    const snap = core?.ui?.snap;
    const task = (snap?.tasks || []).find(x => x.id === taskId);
    if (!task) return;
    const st = getRemoteBannerState(task, snap);
    if (!st) return;
    const el = document.getElementById('syncRemoteBanner');
    if (el && el.getAttribute('data-remote-banner-task') === taskId) {
      el.className = `sync-remote-banner ${st.reachable ? 'is-online' : 'is-offline'}`;
      el.innerHTML = renderRemoteControlBannerInner(task, st);
    }
    const termShell = document.getElementById('termShell');
    if (termShell && termShell.dataset.termTask === taskId) {
      const badge = termShell.querySelector('.term-live-badge');
      if (badge) {
        const isTerminalSt = task.st === 'done' || task.st === 'cancelled' || task.st === 'archived';
        if (!st.reachable) {
          badge.classList.add('is-idle');
          badge.textContent = st.online ? `○ 同步快照 (${st.hostName})` : `○ 离线快照 (${st.hostName})`;
        } else if (isTerminalSt) {
          badge.classList.add('is-idle');
          badge.textContent = `远程快照 (${st.hostName})`;
        } else if (task.st === 'running' || task.st === 'needs_me') {
          badge.classList.remove('is-idle');
          badge.textContent = `● 远程实时 (${st.hostName})`;
        } else {
          badge.classList.add('is-idle');
          badge.textContent = `🖥 远程可续接 (${st.hostName})`;
        }
      }
      const kbdTxt = termShell.querySelector('.term-kbd-badge span');
      if (kbdTxt) {
        kbdTxt.textContent = !st.reachable
          ? (st.online ? '未开直连' : '离线')
          : (task.st === 'running' ? '远程实时' : '远程可续接');
      }
      const termInput = termShell.querySelector('#termCmdInput');
      if (termInput && !st.reachable) {
        termInput.placeholder = st.online
          ? `「${st.hostName}」在线但未开启直连，升级至最新版或开启移动连接即可实时遥控，或点击上方「接管到本机」…`
          : `「${st.hostName}」当前离线，可点击上方「接管到本机」在当前电脑继续…`;
      } else if (termInput && st.reachable) {
        termInput.placeholder = `输入消息或 / 命令，将发送到「${st.hostName}」原地继续执行…`;
      }
      const termSendBtn = termShell.querySelector('#btnTermCmdSend');
      if (termSendBtn) {
        termSendBtn.title = !st.reachable
          ? (st.online
              ? `「${st.hostName}」在线但未建立直连，可开启直连或点击「接管到本机」`
              : `「${st.hostName}」当前离线，建议先点击「接管到本机」`)
          : `将发送到「${st.hostName}」原地继续执行`;
      }
    }
    const steerInput = document.getElementById('steerInput');
    if (steerInput && core?.ui?.selectedId === taskId) {
      if (!st.reachable) {
        steerInput.placeholder = st.online
          ? `「${st.hostName}」在线但未开启直连，升级至最新版或开启移动连接即可实时遥控，或点击上方「接管到本机」…`
          : `「${st.hostName}」当前离线，可点击上方「接管到本机」在当前电脑继续…`;
      } else {
        steerInput.placeholder = `输入补充指令，将发送到「${st.hostName}」原地继续执行…`;
      }
    }
    const steerBtn = document.getElementById('btnSteer');
    if (steerBtn && core?.ui?.selectedId === taskId) {
      steerBtn.title = !st.reachable
        ? (st.online
            ? `「${st.hostName}」在线但未建立直连，可开启直连或点击「接管到本机」`
            : `「${st.hostName}」当前离线，建议先点击「接管到本机」`)
        : `将发送到「${st.hostName}」原地继续执行`;
    }
  }

  function isWindowHiddenForRemotePoll() {
    return Boolean(document.hidden || document.documentElement.dataset.winHidden === 'true');
  }

  function isRemoteStreamHealthy(taskId) {
    if (!taskId) return false;
    if (!S.remoteStreamActiveByTask[taskId]) return false;
    const now = Date.now();
    const lastAt = Number(S.remoteStreamLastAt[taskId] || 0);
    // Right after sending terminal input, require a real accepted post-input WS frame before
    // trusting WS push alone so an idle/stale/dropped WS can never cause a 15-30s stall.
    const nudgeAt = Number(S.remoteInputNudgeAt[taskId] || 0);
    const inBurst = now < Number(S.remoteBurstUntil[taskId] || 0);
    if (inBurst && nudgeAt > 0 && lastAt <= nudgeAt) {
      return false;
    }
    return lastAt > 0 && (now - lastAt) < 20000;
  }

  function getRemotePollIntervalMs(task) {
    if (!task) return 0;
    const tid = task.id;
    const streaming = isRemoteStreamHealthy(tid);
    if (streaming) {
      if (task.st === 'running' || task.st === 'queued' || task.st === 'needs_me') return 8000;
      if (task.st === 'paused' || task.st === 'review') return 15000;
      return 0;
    }
    const now = Date.now();
    const inBurst = now < Number(S.remoteBurstUntil[tid] || 0);
    if (inBurst && task.st !== 'done' && task.st !== 'cancelled' && task.st !== 'archived' && task.st !== 'inbox') {
      return 300;
    }
    if (task.st === 'running') {
      const recentlyChanged = (now - Number(S.remoteLastChangeAt[tid] || 0)) < 8000;
      return recentlyChanged ? 500 : 1200;
    }
    if (task.st === 'queued') return 1500;
    if (task.st === 'needs_me') return 3500;
    if (task.st === 'paused' || task.st === 'review') return 6000;
    return 0;
  }

  function onRemoteStreamFrame(payload) {
    const taskId = String(payload?.taskId || '').trim();
    if (!taskId) return;
    const now = Date.now();
    S.remoteStreamActiveByTask[taskId] = true;
    S.remoteStreamLastAt[taskId] = now;
    S.remoteLastChangeAt[taskId] = now;
    const seq = Number(payload?.seq || 0);
    if (seq > 0) {
      S.remoteLastSeqByTask[taskId] = seq;
    }
    if (typeof payload?.screen === 'string' && payload.screen) {
      setBoundedRemoteEntry(S.remoteLastScreenText, taskId, payload.screen, 16);
    }
    const prevProbe = S.remoteScreenByTask[taskId];
    setBoundedRemoteEntry(S.remoteScreenByTask, taskId, {
      reachable: true,
      error: '',
      hostName: prevProbe?.hostName || '',
      live: true,
      streaming: true,
      updatedAt: now,
    }, 16);
    patchRemoteBannerInPlace(taskId);
    // Cancel any pending post-input HTTP nudge now that a genuine live WS frame arrived!
    if (S.remotePollTaskId === taskId && S.remoteNudgeTimer) {
      clearTimeout(S.remoteNudgeTimer);
      S.remoteNudgeTimer = null;
    }
    // Relax any tight fallback polling timer now that live WebSocket push is actively delivering frames.
    if (S.remotePollTaskId === taskId && S.remotePollTimer && S.remotePollCurrentDelayMs > 0 && S.remotePollCurrentDelayMs < 6000) {
      const curTask = (C()?.ui?.snap?.tasks || []).find(x => x.id === taskId);
      const nextMs = getRemotePollIntervalMs(curTask);
      if (nextMs >= 6000) {
        scheduleNextRemotePoll(taskId, nextMs, S.remotePollGen);
      }
    }
  }

  function stopRemoteScreenPolling() {
    if (S.remotePollTimer) {
      clearTimeout(S.remotePollTimer);
      S.remotePollTimer = null;
    }
    S.remotePollCurrentDelayMs = 0;
    if (S.remoteNudgeTimer) {
      clearTimeout(S.remoteNudgeTimer);
      S.remoteNudgeTimer = null;
    }
    S.remotePollGen += 1;
    S.remotePollTaskId = '';
    S.remotePollInFlight = false;
    S.remotePollInFlightGen = 0;
  }

  async function fetchRemoteScreen(taskId, opts = {}) {
    const core = C();
    if (!taskId || !core?.callBackend) return null;
    const manual = Boolean(opts.manual);
    if (!manual && S.remotePollInFlight) return null;
    const gen = S.remotePollGen;
    if (!manual) {
      S.remotePollInFlight = true;
      S.remotePollInFlightGen = gen;
    }
    try {
      const preTask = (core?.ui?.snap?.tasks || []).find(x => x.id === taskId);
      const hasDisplayed = Boolean(preTask && (preTask.liveScreen || (Array.isArray(preTask._rawScreenLines) && preTask._rawScreenLines.length > 0)));
      const nowPre = Date.now();
      const awaitingPostInputFrame = nowPre < Number(S.remoteBurstUntil[taskId] || 0)
        && Number(S.remoteInputNudgeAt[taskId] || 0) > 0
        && Number(S.remoteStreamLastAt[taskId] || 0) <= Number(S.remoteInputNudgeAt[taskId] || 0);
      const sinceSeq = (!manual && hasDisplayed && !awaitingPostInputFrame) ? Number(S.remoteLastSeqByTask[taskId] || 0) : 0;
      const reqPayload = sinceSeq > 0 ? { taskId, sinceSeq } : { taskId };
      const res = await core.callBackend('getTaskScreen', reqPayload);
      if (!manual && (S.remotePollGen !== gen || S.remotePollTaskId !== taskId)) {
        return null;
      }
      // Always re-verify the task is still remote-owned before mutating cache or UI
      // (guards against slow manual/auto responses landing right after handoffTaskToLocal!).
      const latestSnap = core?.ui?.snap;
      const curTask = (latestSnap?.tasks || []).find(x => x.id === taskId);
      if (!curTask || !getRemoteOwnerInfo(curTask, latestSnap)) {
        return null;
      }
      const now = Date.now();
      const reachable = res?.remoteReachable !== false;
      const errStr = String(res?.remoteError || '').trim();
      const hostName = String(res?.remoteHostName || '').trim();
      const screen = typeof res?.screen === 'string' ? res.screen : '';
      const dockScreen = typeof res?.dockScreen === 'string' ? res.dockScreen : '';
      const seq = Number(res?.seq || 0);
      const unchanged = Boolean(res?.unchanged);
      if (res?.remoteStreamActive === true) {
        S.remoteStreamActiveByTask[taskId] = true;
        // Do NOT fake remoteStreamLastAt here — only genuine accepted WS frames (onRemoteStreamFrame)
        // prove live push delivery. This guarantees a stalled/dropped WS never blinds fallback polling.
      } else if (res?.remoteStreamActive === false) {
        S.remoteStreamActiveByTask[taskId] = false;
      }
      if (seq > 0) {
        S.remoteLastSeqByTask[taskId] = seq;
      }
      setBoundedRemoteEntry(S.remoteScreenByTask, taskId, {
        reachable,
        error: errStr,
        hostName,
        live: Boolean(res?.live),
        streaming: isRemoteStreamHealthy(taskId),
        updatedAt: now,
      }, 16);
      patchRemoteBannerInPlace(taskId);
      if (!unchanged) {
        const prevScreen = S.remoteLastScreenText[taskId];
        const displayedScreen = String(curTask.liveScreen || '');
        if (screen && (screen !== prevScreen || screen !== displayedScreen || manual)) {
          if (screen !== prevScreen) {
            S.remoteLastChangeAt[taskId] = now;
            if (!isRemoteStreamHealthy(taskId)) {
              S.remoteBurstUntil[taskId] = Math.max(Number(S.remoteBurstUntil[taskId] || 0), now + 8000);
            }
          }
          setBoundedRemoteEntry(S.remoteLastScreenText, taskId, screen, 16);
          window.__starhelmEvent?.('task:screen', { taskId, screen, seq });
          if (dockScreen) {
            window.__starhelmEvent?.('task:screen', { taskId, dockOnly: true, dockScreen });
          }
        }
      }
      if (manual) {
        if (reachable) {
          core.toast?.('已刷新远端实时画面', 'ok');
        } else {
          core.toast?.(errStr || '远端主机暂不可达，当前展示最近同步快照', 'warn');
        }
      }
      return res;
    } catch (err) {
      if (manual) {
        core.toast?.('刷新远端画面失败：' + (err?.message || err), 'warn');
      }
      return null;
    } finally {
      if (!manual && S.remotePollInFlightGen === gen) {
        S.remotePollInFlight = false;
      }
    }
  }

  function scheduleNextRemotePoll(taskId, delayMs, gen) {
    if (S.remotePollTimer) {
      clearTimeout(S.remotePollTimer);
      S.remotePollTimer = null;
    }
    S.remotePollCurrentDelayMs = 0;
    if (!taskId || delayMs <= 0 || isWindowHiddenForRemotePoll()) return;
    S.remotePollCurrentDelayMs = delayMs;
    S.remotePollTimer = setTimeout(async () => {
      S.remotePollTimer = null;
      S.remotePollCurrentDelayMs = 0;
      if (S.remotePollGen !== gen || S.remotePollTaskId !== taskId || isWindowHiddenForRemotePoll()) return;
      const core = C();
      const ui = core?.ui;
      if (!ui || ui.canvasMode !== 'focus' || ui.activePanel !== 'tasks' || ui.selectedId !== taskId) {
        stopRemoteScreenPolling();
        return;
      }
      const latestTask = (ui.snap?.tasks || []).find(x => x.id === taskId);
      if (!latestTask || !getRemoteOwnerInfo(latestTask, ui.snap)) {
        stopRemoteScreenPolling();
        return;
      }
      await fetchRemoteScreen(taskId, { manual: false });
      if (S.remotePollGen !== gen || S.remotePollTaskId !== taskId || isWindowHiddenForRemotePoll()) return;
      const refreshedTask = (core.ui?.snap?.tasks || []).find(x => x.id === taskId);
      const nextMs = getRemotePollIntervalMs(refreshedTask);
      if (nextMs > 0) {
        scheduleNextRemotePoll(taskId, nextMs, gen);
      }
    }, delayMs);
  }

  function syncRemoteScreenPolling(task, snap) {
    const info = getRemoteOwnerInfo(task, snap);
    if (!task || !info || task.st === 'inbox') {
      stopRemoteScreenPolling();
      return;
    }
    const intervalMs = getRemotePollIntervalMs(task);
    if (isWindowHiddenForRemotePoll()) {
      if (S.remotePollTimer) {
        clearTimeout(S.remotePollTimer);
        S.remotePollTimer = null;
      }
      S.remotePollCurrentDelayMs = 0;
      S.remotePollTaskId = task.id;
      return;
    }
    if (S.remotePollTaskId !== task.id) {
      if (S.remotePollTimer) {
        clearTimeout(S.remotePollTimer);
        S.remotePollTimer = null;
      }
      S.remotePollCurrentDelayMs = 0;
      S.remotePollGen += 1;
      const gen = S.remotePollGen;
      S.remotePollTaskId = task.id;
      S.remotePollInFlight = false;
      fetchRemoteScreen(task.id, { manual: false }).then(() => {
        if (S.remotePollGen !== gen || S.remotePollTaskId !== task.id || isWindowHiddenForRemotePoll()) return;
        const curTask = (C()?.ui?.snap?.tasks || []).find(x => x.id === task.id) || task;
        const nextMs = getRemotePollIntervalMs(curTask);
        if (nextMs > 0) scheduleNextRemotePoll(task.id, nextMs, gen);
      });
      return;
    }
    if (intervalMs <= 0) {
      if (S.remotePollTimer) {
        clearTimeout(S.remotePollTimer);
        S.remotePollTimer = null;
      }
      S.remotePollCurrentDelayMs = 0;
      return;
    }
    if (S.remotePollTimer && S.remotePollCurrentDelayMs > intervalMs) {
      clearTimeout(S.remotePollTimer);
      S.remotePollTimer = null;
      S.remotePollCurrentDelayMs = 0;
      if (!S.remotePollInFlight) {
        S.remotePollGen += 1;
        const gen = S.remotePollGen;
        fetchRemoteScreen(task.id, { manual: false }).then(() => {
          if (S.remotePollGen !== gen || S.remotePollTaskId !== task.id || isWindowHiddenForRemotePoll()) return;
          const curTask = (C()?.ui?.snap?.tasks || []).find(x => x.id === task.id) || task;
          const nextMs = getRemotePollIntervalMs(curTask);
          if (nextMs > 0) scheduleNextRemotePoll(task.id, nextMs, gen);
        });
        return;
      }
    }
    if (!S.remotePollTimer && !S.remotePollInFlight) {
      scheduleNextRemotePoll(task.id, intervalMs, S.remotePollGen);
    }
  }

  function onWindowVisibilityChange(visible) {
    if (S.remotePollTimer) {
      clearTimeout(S.remotePollTimer);
      S.remotePollTimer = null;
    }
    S.remotePollCurrentDelayMs = 0;
    if (!visible || isWindowHiddenForRemotePoll()) {
      return;
    }
    const core = C();
    const ui = core?.ui;
    if (!ui || ui.canvasMode !== 'focus' || ui.activePanel !== 'tasks' || !ui.selectedId) {
      stopRemoteScreenPolling();
      return;
    }
    const task = (ui.snap?.tasks || []).find(x => x.id === ui.selectedId);
    if (!task || !getRemoteOwnerInfo(task, ui.snap) || task.st === 'inbox') {
      stopRemoteScreenPolling();
      return;
    }
    // If an auto-poll for this exact task is already in-flight, reuse it without bumping gen.
    if (S.remotePollTaskId === task.id && S.remotePollInFlight) {
      return;
    }
    S.remotePollGen += 1;
    const gen = S.remotePollGen;
    S.remotePollTaskId = task.id;
    fetchRemoteScreen(task.id, { manual: false }).then(() => {
      if (S.remotePollGen !== gen || S.remotePollTaskId !== task.id || isWindowHiddenForRemotePoll()) return;
      const curTask = (C()?.ui?.snap?.tasks || []).find(x => x.id === task.id) || task;
      const nextMs = getRemotePollIntervalMs(curTask);
      if (nextMs > 0) scheduleNextRemotePoll(task.id, nextMs, gen);
    });
  }

  function nudgeRemoteScreenRefresh(taskId, delayMs = 80) {
    if (!taskId) return;
    const core = C();
    const task = (core?.ui?.snap?.tasks || []).find(x => x.id === taskId);
    if (!task || !getRemoteOwnerInfo(task, core?.ui?.snap)) return;
    const now = Date.now();
    // Arm an 18s interactive burst window and mark this input timestamp so fallback polling
    // stays fast until a genuine post-input WS frame arrives and cancels the nudge automatically.
    const wasStreaming = Boolean(S.remoteStreamActiveByTask[taskId]);
    S.remoteInputNudgeAt[taskId] = now;
    S.remoteBurstUntil[taskId] = Math.max(Number(S.remoteBurstUntil[taskId] || 0), now + 18000);
    if (S.remotePollTimer) {
      clearTimeout(S.remotePollTimer);
      S.remotePollTimer = null;
      S.remotePollCurrentDelayMs = 0;
    }
    if (S.remoteNudgeTimer) {
      clearTimeout(S.remoteNudgeTimer);
      S.remoteNudgeTimer = null;
    }
    // Give healthy WS 220ms head-start to push directly (which cancels this timer in onRemoteStreamFrame);
    // otherwise fetch immediately so interactive latency always feels local even on WS hiccups.
    const effectiveDelay = wasStreaming ? Math.max(220, Number(delayMs) || 80) : Math.max(40, Number(delayMs) || 80);
    S.remoteNudgeTimer = setTimeout(() => {
      S.remoteNudgeTimer = null;
      if (isWindowHiddenForRemotePoll()) return;
      const ui = C()?.ui;
      if (!ui || ui.canvasMode !== 'focus' || ui.activePanel !== 'tasks' || ui.selectedId !== taskId) return;
      const latestTask = (ui.snap?.tasks || []).find(x => x.id === taskId);
      if (!latestTask || !getRemoteOwnerInfo(latestTask, ui.snap)) return;
      if (isRemoteStreamHealthy(taskId)) return;
      const gen = S.remotePollGen;
      fetchRemoteScreen(taskId, { manual: false }).then(() => {
        if (S.remotePollGen !== gen || S.remotePollTaskId !== taskId || isWindowHiddenForRemotePoll()) return;
        if (!S.remotePollTimer && !S.remotePollInFlight) {
          const curTask = (C()?.ui?.snap?.tasks || []).find(x => x.id === taskId);
          const nextMs = getRemotePollIntervalMs(curTask);
          if (nextMs > 0) scheduleNextRemotePoll(taskId, nextMs, gen);
        }
      });
    }, effectiveDelay);
  }

  function captureDraftInput(target) {
    if (!(target instanceof HTMLElement)) return;
    switch (target.id) {
      case 'setSyncEnabled': S.drafts.enabled = Boolean(target.checked); break;
      case 'syncInviteToken': S.drafts.inviteToken = target.value; break;
      case 'syncJoinUri': S.drafts.joinUri = target.value; break;
      case 'syncApproveReqCode': S.drafts.approveReqCode = target.value; break;
      case 'syncRecoverPhrase': S.drafts.recoverPhrase = target.value; break;
      case 'syncMigKind': S.drafts.migKind = target.value || 'relay'; break;
      case 'syncMigUrl': S.drafts.migUrl = target.value; break;
      case 'syncMigInviteToken': S.drafts.migInviteToken = target.value; break;
      case 'syncMigUser': S.drafts.migWebdavUser = target.value; break;
      case 'syncMigPass': S.drafts.migPass = target.value; break;
      case 'setSyncRelayUrl': S.drafts.relayUrl = target.value; break;
      case 'setSyncWebdavUrl': S.drafts.webdavUrl = target.value; break;
      case 'setSyncWebdavUser': S.drafts.webdavUsername = target.value; break;
      case 'setSyncWebdavPass': S.drafts.webdavPassword = target.value; break;
      case 'syncMemberRenameInput': S.renamingDraft = target.value; break;
      default: break;
    }
  }

  async function saveMemberRename(core, hostId) {
    const hid = String(hostId || S.renamingHostId || '').trim();
    if (!hid || !core?.callBackend || S.renamingSaving) return;
    const inp = document.getElementById('syncMemberRenameInput');
    const rawDraft = (inp && inp instanceof HTMLInputElement) ? inp.value : S.renamingDraft;
    const customName = String(rawDraft || '').trim().slice(0, 32);
    S.renamingSaving = true;
    rerender(true);
    try {
      const res = await core.callBackend('renameSyncMember', { hostId: hid, customName });
      const nextSyncStatus = res?.syncStatus || res?.status || res?.snapshot?.syncStatus || null;
      if (nextSyncStatus) {
        setSyncStatus(nextSyncStatus, true);
      } else {
        S.statusGen += 1;
      }
      if (res?.snapshot && core.setSnapshot) {
        core.setSnapshot(res.snapshot);
      } else if (nextSyncStatus && core.ui?.snap) {
        core.ui.snap.syncStatus = nextSyncStatus;
      }
      const nextAliasesRaw = (res?.snapshot?.settings && Object.prototype.hasOwnProperty.call(res.snapshot.settings, 'syncMemberAliases'))
        ? res.snapshot.settings.syncMemberAliases
        : nextSyncStatus?.memberAliases;
      const nextAliases = (nextAliasesRaw && typeof nextAliasesRaw === 'object') ? { ...nextAliasesRaw } : {};
      if (core.ui?.snap?.settings) {
        core.ui.snap.settings.syncMemberAliases = { ...nextAliases };
        core.ui._settingsSnapRef = null;
      }
      if (core.ui?.settingsDraft) {
        core.ui.settingsDraft.syncMemberAliases = { ...nextAliases };
      }
      S.renamingHostId = '';
      S.renamingDraft = '';
      renderStatusBar(S.status || core.ui?.snap?.syncStatus);
      if (core.ui) core.ui._lastSidebarSnapSeq = -1;
      core.renderAll?.(true);
      const dispModal = document.getElementById('dispatchModal');
      if (dispModal?.classList.contains('open')) {
        core.renderDispatchModal?.();
      }
      core.toast?.(customName ? '已更新成员名称' : '已恢复默认主机名', 'ok');
    } catch (err) {
      core.toast?.('修改成员名称失败：' + (err?.message || err), 'warn');
    } finally {
      S.renamingSaving = false;
      if (isSettingsSyncTabOpen()) rerender(true);
    }
  }

  async function setExecPolicy(core, mode, hostOrder, toastMsg = '') {
    if (!core?.callBackend || S.settingPreferredBusy) return;
    const rawMode = String(mode || '').trim().toLowerCase();
    const nextMode = Object.prototype.hasOwnProperty.call(EXEC_POLICY_LABEL_MAP, rawMode) ? rawMode : 'auto';
    const seen = new Set();
    const nextOrder = [];
    for (const id of (Array.isArray(hostOrder) ? hostOrder : [])) {
      const clean = String(id || '').trim();
      const low = clean.toLowerCase();
      if (!clean || seen.has(low)) continue;
      seen.add(low);
      nextOrder.push(clean);
    }
    S.settingPreferredBusy = true;
    rerender(true);
    try {
      const res = await core.callBackend('setSyncExecPolicy', { mode: nextMode, hostOrder: nextOrder });
      const nextSyncStatus = res?.status || res?.syncStatus || res?.snapshot?.syncStatus || null;
      if (nextSyncStatus) {
        setSyncStatus(nextSyncStatus, true);
      } else {
        S.statusGen += 1;
      }
      if (res?.snapshot && core.setSnapshot) {
        core.setSnapshot(res.snapshot);
      } else if (nextSyncStatus && core.ui?.snap) {
        core.ui.snap.syncStatus = nextSyncStatus;
      }
      try { sessionStorage.removeItem('starhelm_quick_host_id'); } catch {}
      renderStatusBar(S.status || core.ui?.snap?.syncStatus);
      if (core.ui) core.ui._lastSidebarSnapSeq = -1;
      core.renderAll?.(true);
      const dispModal = document.getElementById('dispatchModal');
      if (dispModal?.classList.contains('open')) {
        core.renderDispatchModal?.();
      }
      const msg = toastMsg || `已切换为「${EXEC_POLICY_LABEL_MAP[nextMode] || nextMode}」`;
      core.toast?.(msg, 'ok');
    } catch (err) {
      core.toast?.('更新执行策略失败：' + (err?.message || err), 'warn');
    } finally {
      S.settingPreferredBusy = false;
      if (isSettingsSyncTabOpen()) rerender(true);
    }
  }

  async function setPreferredExecHost(core, hostId) {
    const cleanHostId = String(hostId || '').trim();
    const st = S.status || core?.ui?.snap?.syncStatus || null;
    const curPolicy = getExecPolicyInfo(st);
    if (!cleanHostId) {
      await setExecPolicy(core, 'auto', curPolicy.order, '已切换为「自动竞争」');
      return;
    }
    const nextOrder = [cleanHostId, ...curPolicy.order.filter(id => id.toLowerCase() !== cleanHostId.toLowerCase())];
    const name = resolveCustomHostName(cleanHostId, st ? { syncStatus: st } : core?.ui?.snap) || cleanHostId;
    await setExecPolicy(core, 'ordered', nextOrder, `已切换为「顺序优先」（当前优先：${name}）`);
  }

  async function generatePairingCode(core) {
    if (S.busy) return;
    S.pairPanelOpen = true;
    S.busy = true;
    S.busyAction = 'pair';
    rerender();
    try {
      const res = await core.callBackend('startSyncPairing', {});
      S.pairing = res?.pairing || null;
      if (res?.status) setSyncStatus(res.status, true);
      startPairCountdown();
    } catch (err) {
      core.toast?.('生成配对码失败：' + (err?.message || err), 'warn');
    } finally {
      S.busy = false;
      S.busyAction = '';
      rerender();
    }
  }

  function bindGlobalHandlers() {
    document.addEventListener('compositionstart', () => {
      S.imeComposing = true;
    }, true);
    const clearSyncIme = e => {
      if (e?.type === 'compositionend') {
        S.lastCompositionEndAt = performance.now();
      }
      S.imeComposing = false;
    };
    document.addEventListener('compositionend', clearSyncIme, true);
    document.addEventListener('compositioncancel', clearSyncIme, true);
    window.addEventListener('blur', clearSyncIme);

    document.addEventListener('input', e => {
      captureDraftInput(e.target);
    });

    document.addEventListener('keydown', e => {
      const target = e.target;
      if (!(target instanceof HTMLElement)) return;
      if (!target.matches('[data-sync-rename-input]')) return;
      if (e.isComposing || S.imeComposing || e.keyCode === 229) return;
      if (e.key === 'Enter') {
        if ((performance.now() - (S.lastCompositionEndAt || 0)) < 60) return;
        e.preventDefault();
        e.stopPropagation();
        const hid = target.getAttribute('data-sync-rename-input') || S.renamingHostId;
        void saveMemberRename(C(), hid);
      } else if (e.key === 'Escape') {
        e.preventDefault();
        e.stopPropagation();
        if (S.renamingSaving) return;
        S.renamingHostId = '';
        S.renamingDraft = '';
        rerender(true);
      }
    }, true);

    document.addEventListener('click', async e => {
      const target = e.target;
      if (!(target instanceof HTMLElement)) return;
      const core = C();
      if (!core?.callBackend) return;

      const execModeBtn = target.closest('[data-sync-exec-mode]');
      if (execModeBtn) {
        if (S.busy || S.settingPreferredBusy) return;
        const nextMode = String(execModeBtn.getAttribute('data-sync-exec-mode') || '').trim().toLowerCase();
        const st = S.status || core.ui?.snap?.syncStatus || null;
        const curPolicy = getExecPolicyInfo(st);
        if (!nextMode || nextMode === curPolicy.mode) return;
        await setExecPolicy(core, nextMode, curPolicy.order);
        return;
      }

      const orderMoveBtn = target.closest('[data-sync-order-move]');
      if (orderMoveBtn) {
        if (S.busy || S.renamingSaving || S.settingPreferredBusy) return;
        const dir = String(orderMoveBtn.getAttribute('data-sync-order-move') || '').trim().toLowerCase();
        const hid = String(orderMoveBtn.getAttribute('data-sync-order-host') || '').trim();
        if (!dir || !hid) return;
        const st = S.status || core.ui?.snap?.syncStatus || null;
        const curPolicy = getExecPolicyInfo(st);
        const nextOrder = curPolicy.order.slice();
        const idx = nextOrder.findIndex(id => String(id || '').trim().toLowerCase() === hid.toLowerCase());
        if (idx < 0) return;
        if (dir === 'up') {
          if (idx <= 0) return;
          [nextOrder[idx - 1], nextOrder[idx]] = [nextOrder[idx], nextOrder[idx - 1]];
        } else if (dir === 'down') {
          if (idx >= nextOrder.length - 1) return;
          [nextOrder[idx], nextOrder[idx + 1]] = [nextOrder[idx + 1], nextOrder[idx]];
        } else if (dir === 'top') {
          if (idx <= 0) return;
          const [moved] = nextOrder.splice(idx, 1);
          nextOrder.unshift(moved);
        } else {
          return;
        }
        await setExecPolicy(core, curPolicy.mode, nextOrder, '已调整主机执行顺序');
        return;
      }

      const setPrefBtn = target.closest('[data-sync-set-preferred]');
      if (setPrefBtn) {
        const hid = String(setPrefBtn.getAttribute('data-sync-set-preferred') || '').trim();
        await setPreferredExecHost(core, hid);
        return;
      }

      const renameBtn = target.closest('[data-sync-rename]');
      if (renameBtn) {
        if (S.renamingSaving) return;
        const hid = String(renameBtn.getAttribute('data-sync-rename') || '').trim();
        if (!hid) return;
        const st = S.status || core.ui?.snap?.syncStatus || null;
        const members = Array.isArray(st?.members) ? st.members : [];
        const mem = members.find(m => String(m?.hostId || '').trim().toLowerCase() === hid.toLowerCase()) || null;
        const curCustom = String(mem?.customName || lookupAlias(st?.memberAliases, hid.toLowerCase()) || '').trim();
        S.renamingHostId = hid;
        S.renamingDraft = curCustom;
        rerender(true);
        setTimeout(() => {
          const inp = document.getElementById('syncMemberRenameInput');
          if (inp && inp instanceof HTMLInputElement) {
            inp.focus();
            inp.select();
          }
        }, 0);
        return;
      }

      const renameSaveBtn = target.closest('[data-sync-rename-save]');
      if (renameSaveBtn) {
        const hid = String(renameSaveBtn.getAttribute('data-sync-rename-save') || S.renamingHostId || '').trim();
        await saveMemberRename(core, hid);
        return;
      }

      if (target.closest('[data-sync-rename-cancel]')) {
        if (S.renamingSaving) return;
        S.renamingHostId = '';
        S.renamingDraft = '';
        rerender(true);
        return;
      }

      if (target.closest('[data-sync-toggle-enabled]')) {
        const box = document.getElementById('setSyncEnabled');
        const btn = target.closest('[data-sync-toggle-enabled]');
        if (box && btn) {
          box.checked = !box.checked;
          S.drafts.enabled = box.checked;
          btn.classList.toggle('on', box.checked);
          btn.setAttribute('aria-checked', box.checked ? 'true' : 'false');
          box.dispatchEvent(new Event('change', { bubbles: true }));
        }
        return;
      }

      const copyChip = target.closest('[data-sync-copy-text]');
      if (copyChip) {
        const txt = copyChip.getAttribute('data-sync-copy-text') || '';
        const lbl = copyChip.getAttribute('data-sync-copy-label') || '内容';
        await copyText(txt, `已复制${lbl}`);
        return;
      }

      const modeBtn = target.closest('[data-sync-mode]');
      if (modeBtn) {
        S.joinMode = modeBtn.getAttribute('data-sync-mode') || 'create';
        rerender();
        if (S.joinMode === 'join') {
          fetchJoinIdentity(false);
        }
        return;
      }

      if (target.closest('[data-sync-refresh-identity]')) {
        await fetchJoinIdentity(true);
        return;
      }

      if (target.closest('[data-sync-copy-req-code]') && S.joinIdentity?.requestCode) {
        await copyText(S.joinIdentity.requestCode, '已复制本机入组身份码');
        return;
      }

      if (target.closest('[data-sync-create-space]')) {
        if (S.busy) return;
        const inviteToken = (document.getElementById('syncInviteToken')?.value ?? S.drafts.inviteToken ?? '').trim();
        const mailboxKind = document.getElementById('setSyncMailboxKind')?.value || S.draftMailboxKind || 'relay';
        const relayUrl = (document.getElementById('setSyncRelayUrl')?.value ?? S.drafts.relayUrl ?? '').trim().replace(/\/+$/, '');
        const webdavUrl = (document.getElementById('setSyncWebdavUrl')?.value ?? S.drafts.webdavUrl ?? '').trim().replace(/\/+$/, '');
        const webdavUsername = (document.getElementById('setSyncWebdavUser')?.value ?? S.drafts.webdavUsername ?? '').trim();
        const webdavPassword = document.getElementById('setSyncWebdavPass')?.value ?? S.drafts.webdavPassword ?? '';
        S.drafts.inviteToken = inviteToken;
        S.busy = true;
        S.busyAction = 'create';
        rerender();
        let synced = false;
        try {
          const res = await core.callBackend('createSyncSpace', {
            mailboxKind, relayUrl, webdavUrl, webdavUsername, webdavPassword, inviteToken,
          });
          if (res?.status) setSyncStatus(res.status, true);
          if (res?.recoveryPhrase) S.recoveryPhrase = res.recoveryPhrase;
          S.drafts.inviteToken = '';
          await syncAfterMutation(core, { clearConfigDrafts: true });
          synced = true;
          core.toast?.('同步空间已创建，请抄录 24 词恢复口令', 'ok');
        } catch (err) {
          core.toast?.('创建同步空间失败：' + (err?.message || err), 'warn');
        } finally {
          S.busy = false;
          S.busyAction = '';
          rerender(synced && isSettingsSyncTabOpen());
        }
        return;
      }

      if (target.closest('[data-sync-preview-join]')) {
        if (S.busy) return;
        const pairUri = (document.getElementById('syncJoinUri')?.value ?? S.drafts.joinUri ?? '').trim();
        S.drafts.joinUri = pairUri;
        if (!pairUri) {
          core.toast?.('请先输入配对连接串', 'warn');
          return;
        }
        S.busy = true;
        S.busyAction = 'preview';
        rerender();
        try {
          const res = await core.callBackend('previewSyncJoin', { pairUri });
          S.dryRun = res?.preview || null;
          S.pendingJoinInput = { pairUri };
        } catch (err) {
          core.toast?.('试算预览失败：' + (err?.message || err), 'warn');
        } finally {
          S.busy = false;
          S.busyAction = '';
          rerender();
        }
        return;
      }

      const confirmJoin = target.closest('[data-sync-confirm-join]');
      if (confirmJoin && S.pendingJoinInput) {
        if (S.busy) return;
        const strategy = confirmJoin.getAttribute('data-sync-confirm-join') || 'merge';
        if (strategy === 'reset') {
          const ok = await core.openConfirmDialog({
            title: '以空间为准覆盖本机',
            body: '「以空间为准覆盖本机」将用远端同步空间数据覆盖本机存量任务记录（已自动生成本地备份）。确定继续覆盖？',
            confirmText: '继续覆盖',
            cancelText: '取消',
            danger: true,
          });
          if (!ok) return;
          if (S.busy || !S.pendingJoinInput) return;
        }
        const joinInput = S.pendingJoinInput;
        S.busy = true;
        S.busyAction = 'join';
        rerender();
        let synced = false;
        try {
          const res = await core.callBackend('joinSyncSpace', { ...joinInput, strategy });
          if (res?.status) setSyncStatus(res.status, true);
          S.dryRun = null;
          S.pendingJoinInput = null;
          S.drafts.joinUri = '';
          await syncAfterMutation(core, { clearConfigDrafts: true });
          synced = true;
          core.toast?.('已加入同步空间并完成合并', 'ok');
        } catch (err) {
          core.toast?.('加入同步空间失败：' + (err?.message || err), 'warn');
        } finally {
          S.busy = false;
          S.busyAction = '';
          rerender(synced && isSettingsSyncTabOpen());
        }
        return;
      }

      if (target.closest('[data-sync-cancel-join]')) {
        S.dryRun = null;
        S.pendingJoinInput = null;
        rerender();
        return;
      }

      if (target.closest('[data-sync-recover]')) {
        if (S.busy) return;
        const phrase = (document.getElementById('syncRecoverPhrase')?.value ?? S.drafts.recoverPhrase ?? '').trim();
        const mailboxKind = document.getElementById('setSyncMailboxKind')?.value || S.draftMailboxKind || 'relay';
        const relayUrl = (document.getElementById('setSyncRelayUrl')?.value ?? S.drafts.relayUrl ?? '').trim().replace(/\/+$/, '');
        const webdavUrl = (document.getElementById('setSyncWebdavUrl')?.value ?? S.drafts.webdavUrl ?? '').trim().replace(/\/+$/, '');
        const webdavUsername = (document.getElementById('setSyncWebdavUser')?.value ?? S.drafts.webdavUsername ?? '').trim();
        const webdavPassword = document.getElementById('setSyncWebdavPass')?.value ?? S.drafts.webdavPassword ?? '';
        S.drafts.recoverPhrase = phrase;
        if (!phrase) {
          core.toast?.('请输入 24 词恢复口令', 'warn');
          return;
        }
        S.busy = true;
        S.busyAction = 'recover';
        rerender();
        let synced = false;
        try {
          const res = await core.callBackend('recoverSyncSpace', {
            phrase, mailboxKind, relayUrl, webdavUrl, webdavUsername, webdavPassword,
          });
          if (res?.status) setSyncStatus(res.status, true);
          S.drafts.recoverPhrase = '';
          await syncAfterMutation(core, { clearConfigDrafts: true });
          synced = true;
          core.toast?.('24 词口令灾备恢复成功', 'ok');
        } catch (err) {
          core.toast?.('灾备恢复失败：' + (err?.message || err), 'warn');
        } finally {
          S.busy = false;
          S.busyAction = '';
          rerender(synced && isSettingsSyncTabOpen());
        }
        return;
      }

      if (target.closest('[data-sync-check-updates]')) {
        await checkMultiHostUpdates({ silent: false, forceRefresh: true });
        return;
      }

      if (target.closest('[data-sync-update-all]')) {
        if (S.multiUpdateTriggering || S.multiUpdateChecking) return;
        if (!S.multiUpdate) {
          await checkMultiHostUpdates({ silent: false, forceRefresh: false });
        }
        if (S.multiUpdateTriggering || S.multiUpdateChecking) return;
        const peers = Array.isArray(S.multiUpdate?.peers) ? S.multiUpdate.peers : [];
        const activeStates = new Set(['downloading', 'installing', 'restarting', 'queued_mailbox']);
        const selfCanAuto = canSelfAutoInstall(core);
        const hasBusy = peers.some(p => {
          if (!p?.needsUpdate) return false;
          if (p.isSelf ? !selfCanAuto : p.supportsRemoteUpdate === false) return false;
          const liveSt = String(p.updateState || '').toLowerCase();
          const fbSt = String(S.multiUpdateHostFeedback[p.hostId]?.status || '').toLowerCase();
          if (activeStates.has(liveSt) || activeStates.has(fbSt)) return false;
          return Number(p.activeRuns || 0) > 0;
        });
        if (hasBusy) {
          S.multiUpdateConfirmOpen = true;
          rerender(true);
          return;
        }
        await executeBatchUpdate(core, 'idle');
        return;
      }

      const confirmAllBtn = target.closest('[data-sync-update-all-confirm]');
      if (confirmAllBtn) {
        const mode = confirmAllBtn.getAttribute('data-sync-update-all-confirm') || 'idle';
        await executeBatchUpdate(core, mode);
        return;
      }

      if (target.closest('[data-sync-update-all-cancel]')) {
        S.multiUpdateConfirmOpen = false;
        rerender(true);
        return;
      }

      const updHostBtn = target.closest('[data-sync-update-host]');
      if (updHostBtn) {
        const hostId = updHostBtn.getAttribute('data-sync-update-host') || '';
        let force = updHostBtn.getAttribute('data-sync-update-force') === '1';
        if (!hostId || S.multiUpdateHostBusyId) return;
        const isSelf = S.status?.hostId && hostId.toLowerCase() === String(S.status.hostId).toLowerCase();
        const targetVersion = String(S.multiUpdate?.latestVersion || '').trim();
        S.multiUpdateHostBusyId = hostId;
        rerender(true);
        try {
          if (isSelf) {
            S.multiUpdateHostFeedback[hostId] = {
              status: 'downloading',
              channel: 'local',
              progress: 0,
              message: '正在下载并安装本机更新…',
              at: Date.now(),
            };
            if (core?.ui) {
              core.ui.updateInstalling = true;
              core.ui.updateError = '';
              core.ui.updateProgress = { stage: 'downloading', percent: 0, message: '正在下载本机更新...' };
            }
            startMultiUpdatePolling();
            rerender(true);
            core.toast?.('已启动本机下载并安装更新', 'ok');
            const res = await core.callBackend('downloadAndInstallUpdate', targetVersion ? { targetVersion } : {});
            if (res?.started === false) {
              const msg = res?.message || '当前已是最新版本';
              if (core?.ui) core.ui.updateProgress = null;
              S.multiUpdateHostFeedback[hostId] = {
                status: 'up_to_date',
                channel: 'local',
                progress: 0,
                message: msg,
                at: Date.now(),
              };
              core.toast?.(msg, 'ok');
            } else if (res?.started === true && res?.needExit === false) {
              const msg = res?.message || '已打开安装包，请按系统提示完成安装';
              if (core?.ui) core.ui.updateProgress = { stage: 'manual_install', percent: 100, needExit: false, message: msg };
              S.multiUpdateHostFeedback[hostId] = {
                status: 'manual_install',
                channel: 'local',
                progress: 100,
                message: msg,
                at: Date.now(),
              };
              core.toast?.(msg, 'ok');
            } else {
              const msg = res?.message || '本机更新已启动';
              if (core?.ui) core.ui.updateProgress = { stage: 'done', percent: 100, needExit: true, message: msg };
              S.multiUpdateHostFeedback[hostId] = {
                status: 'restarting',
                channel: 'local',
                progress: 100,
                message: msg,
                at: Date.now(),
              };
            }
          } else {
            const res = await core.callBackend('triggerRemotePeerUpdate', { hostId, targetVersion, force });
            S.multiUpdateHostFeedback[hostId] = {
              status: res?.status || (res?.accepted ? 'downloading' : (res?.busy ? 'busy' : 'failed')),
              channel: res?.channel || '',
              message: res?.message || '',
              error: res?.error || '',
              at: Date.now(),
            };
            if (res?.status === 'unsupported_version') {
              core.toast?.(res.message || '该电脑版本过旧，请先手动升级至 v0.1.223+', 'warn');
            } else if (res?.busy) {
              core.toast?.(res.message || '对方正在运行任务，请点击「强制更新」确认升级', 'warn');
            } else if (res?.accepted) {
              core.toast?.(res.message || '已下发远程更新指令', 'ok');
              startMultiUpdatePolling();
            } else {
              core.toast?.(res?.error || res?.message || '触发远端更新失败', 'warn');
            }
          }
        } catch (err) {
          const errMsg = String(err?.message || err);
          if (isSelf && core?.ui) {
            core.ui.updateError = errMsg;
            core.ui.updateProgress = null;
          }
          S.multiUpdateHostFeedback[hostId] = {
            status: 'failed',
            message: errMsg,
            error: errMsg,
            at: Date.now(),
          };
          core.toast?.('触发更新失败：' + errMsg, 'warn');
        } finally {
          if (isSelf && core?.ui) core.ui.updateInstalling = false;
          S.multiUpdateHostBusyId = '';
          if (isSettingsSyncTabOpen() && !isEditingInSettingsPane()) rerender(true);
        }
        return;
      }

      if (target.closest('[data-sync-gen-pair]') || target.closest('[data-sync-regen-pair]')) {
        if (S.busy) return;
        await generatePairingCode(core);
        return;
      }

      if (target.closest('[data-sync-close-pair]')) {
        S.pairPanelOpen = false;
        clearPairCountdown();
        rerender();
        return;
      }

      if (target.closest('[data-sync-approve-member]')) {
        if (S.busy) return;
        const requestCode = (document.getElementById('syncApproveReqCode')?.value ?? S.drafts.approveReqCode ?? '').trim();
        S.drafts.approveReqCode = requestCode;
        if (!requestCode) {
          core.toast?.('请先粘贴新电脑的入组身份码', 'warn');
          return;
        }
        S.busy = true;
        S.busyAction = 'approve';
        rerender();
        let synced = false;
        try {
          const res = await core.callBackend('approveSyncMember', { requestCode });
          if (res?.status) setSyncStatus(res.status, true);
          S.drafts.approveReqCode = '';
          await syncAfterMutation(core, { clearConfigDrafts: false });
          synced = true;
          core.toast?.('已批准新电脑加入，请将下方配对码提供给新电脑', 'ok');
        } catch (err) {
          core.toast?.('批准新电脑失败：' + (err?.message || err), 'warn');
        } finally {
          S.busy = false;
          S.busyAction = '';
          rerender(synced && isSettingsSyncTabOpen());
        }
        return;
      }

      if (target.closest('[data-sync-copy-uri]') && S.pairing?.pairUri) {
        await copyText(S.pairing.pairUri, '已复制配对串');
        return;
      }

      if (target.closest('[data-sync-copy-phrase]') && S.recoveryPhrase) {
        await copyText(S.recoveryPhrase, '已复制 24 词恢复口令');
        return;
      }

      if (target.closest('[data-sync-dismiss-phrase]')) {
        S.recoveryPhrase = '';
        rerender();
        return;
      }

      if (target.closest('[data-sync-now]')) {
        if (S.busy) return;
        S.busy = true;
        S.busyAction = 'sync';
        rerender();
        try {
          const res = await core.callBackend('triggerSyncNow', {});
          if (res?.status) setSyncStatus(res.status, true);
          else S.statusGen += 1;
          await core.refreshSnapshot?.();
          core.toast?.('同步完成', 'ok');
        } catch (err) {
          core.toast?.('同步失败：' + (err?.message || err), 'warn');
        } finally {
          S.busy = false;
          S.busyAction = '';
          rerender();
        }
        return;
      }

      if (target.closest('[data-sync-compact-now]')) {
        if (S.busy) return;
        const prevUsed = Number(S.status?.usedBytes || S.spaceUsage?.totalBytes || 0);
        S.busy = true;
        S.busyAction = 'compact';
        rerender(true);
        try {
          const res = await core.callBackend('compactSyncSpaceNow', {});
          if (res?.status) {
            setSyncStatus(res.status, true);
            if (core.ui?.snap) core.ui.snap.syncStatus = res.status;
            renderStatusBar(res.status);
          } else {
            S.statusGen += 1;
            await refreshStatus();
          }
          const inlineUsage = normalizeSpaceUsage(res?.usage || res?.breakdown || res, true);
          if (inlineUsage) {
            S.spaceUsage = inlineUsage;
            S.spaceUsageSpaceId = String(S.status?.spaceId || '');
            S.spaceUsageFetchedAt = Date.now();
          } else {
            await fetchSpaceUsage(true, true);
          }
          const nextUsed = Number(S.status?.usedBytes || S.spaceUsage?.totalBytes || 0);
          const reclaimed = extractReclaimedBytes(res, prevUsed, nextUsed);
          if (reclaimed > 0) {
            core.toast?.(`空间整理完成，已释放 ${fmtBytes(reclaimed)}`, 'ok');
          } else if (res?.message && typeof res.message === 'string') {
            core.toast?.(res.message, 'ok');
          } else {
            core.toast?.('空间已是最新精简状态', 'ok');
          }
        } catch (err) {
          core.toast?.('空间整理失败：' + (err?.message || err), 'warn');
        } finally {
          S.busy = false;
          S.busyAction = '';
          rerender(true);
        }
        return;
      }

      const revokeBtn = target.closest('[data-sync-revoke]');
      if (revokeBtn) {
        if (S.busy) return;
        const hostId = revokeBtn.getAttribute('data-sync-revoke') || '';
        if (!hostId) return;
        const ok = await core.openConfirmDialog({
          title: '吊销设备并轮换密钥',
          body: `确认吊销设备 ${hostId} 并轮换空间加密密钥？`,
          confirmText: '确认吊销',
          cancelText: '取消',
          danger: true,
        });
        if (!ok) return;
        if (S.busy) return;
        S.busy = true;
        S.busyAction = 'revoke';
        S.revokingHostId = hostId;
        rerender();
        let synced = false;
        try {
          const res = await core.callBackend('revokeSyncMember', { hostId });
          if (res?.status) setSyncStatus(res.status, true);
          await syncAfterMutation(core, { clearConfigDrafts: false });
          synced = true;
          core.toast?.('已吊销设备并完成密钥轮换', 'ok');
        } catch (err) {
          core.toast?.('吊销失败：' + (err?.message || err), 'warn');
        } finally {
          S.busy = false;
          S.busyAction = '';
          S.revokingHostId = '';
          rerender(synced && isSettingsSyncTabOpen());
        }
        return;
      }

      const cloneBtn = target.closest('[data-sync-clone-resolve]');
      if (cloneBtn) {
        if (S.busy) return;
        const mode = cloneBtn.getAttribute('data-sync-clone-resolve');
        S.busy = true;
        S.busyAction = 'clone';
        rerender();
        let synced = false;
        try {
          const res = await core.callBackend('resolveMachineClone', { mode });
          if (res?.status) setSyncStatus(res.status, true);
          await syncAfterMutation(core, { clearConfigDrafts: false });
          synced = true;
          core.toast?.(mode === 'reinstall' ? '已沿用原主机 ID 恢复同步' : '已生成独立主机 ID', 'ok');
        } catch (err) {
          core.toast?.('处理失败：' + (err?.message || err), 'warn');
        } finally {
          S.busy = false;
          S.busyAction = '';
          rerender(synced && isSettingsSyncTabOpen());
        }
        return;
      }

      if (target.closest('[data-sync-scan-repos]')) {
        if (S.busy) return;
        S.busy = true;
        S.busyAction = 'scan';
        rerender();
        try {
          const res = await core.callBackend('scanSyncRepoMappings', {});
          if (res?.status) setSyncStatus(res.status, true);
          core.toast?.(`已扫描并更新 ${res?.count ?? 0} 个仓库映射`, 'ok');
        } catch (err) {
          core.toast?.('扫描仓库失败：' + (err?.message || err), 'warn');
        } finally {
          S.busy = false;
          S.busyAction = '';
          rerender();
        }
        return;
      }

      if (target.closest('[data-sync-toggle-migrate]')) {
        S.migrateOpen = !S.migrateOpen;
        rerender();
        return;
      }

      if (target.closest('[data-sync-do-migrate]')) {
        if (S.busy) return;
        const kind = document.getElementById('syncMigKind')?.value || S.drafts.migKind || 'relay';
        const url = (document.getElementById('syncMigUrl')?.value ?? S.drafts.migUrl ?? '').trim().replace(/\/+$/, '');
        const inviteToken = kind === 'relay'
          ? (document.getElementById('syncMigInviteToken')?.value ?? S.drafts.migInviteToken ?? '').trim()
          : '';
        const webdavUsername = kind === 'webdav'
          ? (document.getElementById('syncMigUser')?.value ?? S.drafts.migWebdavUser ?? '').trim()
          : '';
        const pass = kind === 'webdav'
          ? (document.getElementById('syncMigPass')?.value ?? S.drafts.migPass ?? '')
          : '';
        S.drafts.migKind = kind;
        S.drafts.migUrl = url;
        if (kind === 'relay') {
          S.drafts.migInviteToken = inviteToken;
        } else {
          S.drafts.migWebdavUser = webdavUsername;
          S.drafts.migPass = pass;
        }
        if (!url) {
          core.toast?.('请填写目标信箱地址', 'warn');
          return;
        }
        const kindLabel = kind === 'webdav' ? 'WebDAV' : 'StarHelm Relay';
        const ok = await core.openConfirmDialog({
          title: '迁移同步信箱',
          body: `确认将整个同步空间平滑迁移至新的 ${kindLabel} 信箱（${url}）？迁移完成后其他已配对电脑将收到迁移提示。`,
          confirmText: '确认迁移',
          cancelText: '取消',
          danger: false,
        });
        if (!ok) {
          return;
        }
        if (S.busy) return;
        S.busy = true;
        S.busyAction = 'migrate';
        rerender();
        let synced = false;
        try {
          const res = await core.callBackend('migrateSyncMailbox', {
            mailboxKind: kind,
            relayUrl: kind === 'relay' ? url : '',
            webdavUrl: kind === 'webdav' ? url : '',
            inviteToken,
            webdavUsername,
            webdavPassword: pass,
          });
          if (res?.status) setSyncStatus(res.status, true);
          S.migrateOpen = false;
          S.drafts.migUrl = '';
          S.drafts.migInviteToken = '';
          S.drafts.migWebdavUser = '';
          S.drafts.migPass = '';
          await syncAfterMutation(core, { clearConfigDrafts: true });
          synced = true;
          core.toast?.('信箱迁移完成', 'ok');
        } catch (err) {
          core.toast?.('信箱迁移失败：' + (err?.message || err), 'warn');
        } finally {
          S.busy = false;
          S.busyAction = '';
          rerender(synced && isSettingsSyncTabOpen());
        }
        return;
      }

      const refreshRemoteBtn = target.closest('[data-sync-refresh-remote-screen]');
      if (refreshRemoteBtn) {
        const taskId = refreshRemoteBtn.getAttribute('data-sync-refresh-remote-screen') || '';
        if (!taskId || refreshRemoteBtn.disabled) return;
        const origHtml = refreshRemoteBtn.innerHTML;
        refreshRemoteBtn.disabled = true;
        refreshRemoteBtn.textContent = '刷新中…';
        try {
          await fetchRemoteScreen(taskId, { manual: true });
        } finally {
          if (refreshRemoteBtn.isConnected) {
            refreshRemoteBtn.disabled = false;
            refreshRemoteBtn.innerHTML = origHtml;
          }
        }
        return;
      }

      const handoffBtn = target.closest('[data-sync-handoff-task]');
      if (handoffBtn) {
        const taskId = handoffBtn.getAttribute('data-sync-handoff-task') || '';
        if (!taskId || handoffBtn.disabled) return;
        const origHtml = handoffBtn.innerHTML;
        handoffBtn.disabled = true;
        handoffBtn.textContent = '接管中…';
        try {
          await handoffTaskToLocal(taskId);
        } finally {
          if (handoffBtn.isConnected) {
            handoffBtn.disabled = false;
            handoffBtn.innerHTML = origHtml;
          }
        }
      }
    });

    document.addEventListener('change', async e => {
      const target = e.target;
      if (!(target instanceof HTMLElement)) return;
      captureDraftInput(target);
      const core = C();
      if (target.matches('[data-sync-creds-toggle]')) {
        const input = target;
        const k = 'syncCredentials';
        const nextVal = Boolean(input.checked);
        if (S.optionBusyByKey[k]) {
          input.checked = !nextVal;
          return;
        }
        const mySeq = (S.optionSeqByKey[k] || 0) + 1;
        S.optionSeqByKey[k] = mySeq;
        S.optionBusyByKey[k] = true;
        input.disabled = true;
        let shouldRerender = false;
        let revertChecked = false;
        try {
          if (nextVal) {
            const ok = await core?.openConfirmDialog?.({
              title: '开启第三方凭据同步',
              body: '开启后，云效/滴答/AI 等第三方 API 密钥将经空间主密钥端到端加密后随同步组流转。确认开启？',
              confirmText: '确认开启',
              cancelText: '取消',
              danger: false,
            });
            if (!ok) {
              revertChecked = true;
              if (S.optionSeqByKey[k] === mySeq) {
                input.checked = false;
              }
              return;
            }
          }
          const res = await core?.callBackend?.('setSyncOption', { key: k, value: nextVal });
          if (S.optionSeqByKey[k] !== mySeq) return;
          if (res?.status) setSyncStatus(res.status, true);
          await syncAfterMutation(core, { clearConfigDrafts: false });
          if (S.optionSeqByKey[k] !== mySeq) return;
          shouldRerender = true;
        } catch (err) {
          revertChecked = true;
          if (S.optionSeqByKey[k] === mySeq) {
            input.checked = !nextVal;
          }
          core?.toast?.('更新凭据同步选项失败：' + (err?.message || err), 'warn');
        } finally {
          if (S.optionSeqByKey[k] === mySeq) {
            S.optionBusyByKey[k] = false;
            input.disabled = false;
            if (!input.isConnected) {
              const live = document.querySelector('[data-sync-creds-toggle]');
              if (live && live instanceof HTMLInputElement) {
                live.disabled = false;
                if (revertChecked) live.checked = !nextVal;
              }
            }
            if (shouldRerender && isSettingsSyncTabOpen() && !isEditingInSettingsPane()) rerender(true);
          }
        }
        return;
      }
      if (target.matches('[data-sync-bool]')) {
        const input = target;
        const k = String(input.getAttribute('data-sync-bool') || '').trim();
        if (!k) return;
        const nextVal = Boolean(input.checked);
        if (S.optionBusyByKey[k]) {
          input.checked = !nextVal;
          return;
        }
        const mySeq = (S.optionSeqByKey[k] || 0) + 1;
        S.optionSeqByKey[k] = mySeq;
        S.optionBusyByKey[k] = true;
        input.disabled = true;
        let shouldRerender = false;
        let revertChecked = false;
        try {
          const res = await core?.callBackend?.('setSyncOption', { key: k, value: nextVal });
          if (S.optionSeqByKey[k] !== mySeq) return;
          if (res?.status) setSyncStatus(res.status, true);
          await syncAfterMutation(core, { clearConfigDrafts: false });
          if (S.optionSeqByKey[k] !== mySeq) return;
          shouldRerender = true;
        } catch (err) {
          revertChecked = true;
          if (S.optionSeqByKey[k] === mySeq) {
            input.checked = !nextVal;
          }
          core?.toast?.('更新同步策略失败：' + (err?.message || err), 'warn');
        } finally {
          if (S.optionSeqByKey[k] === mySeq) {
            S.optionBusyByKey[k] = false;
            input.disabled = false;
            if (!input.isConnected) {
              const live = document.querySelector(`[data-sync-bool="${k}"]`);
              if (live && live instanceof HTMLInputElement) {
                live.disabled = false;
                if (revertChecked) live.checked = !nextVal;
              }
            }
            if (shouldRerender && isSettingsSyncTabOpen() && !isEditingInSettingsPane()) rerender(true);
          }
        }
        return;
      }
      if (target.matches('[data-sync-wip-mode]')) {
        const repoId = target.getAttribute('data-sync-wip-mode');
        const prevVal = target.getAttribute('data-prev-val') || '';
        const nextVal = target.value;
        try {
          const res = await core?.callBackend?.('saveSyncRepoMapping', { repoCanonicalId: repoId, wipBranchMode: nextVal });
          if (res?.status) setSyncStatus(res.status, true);
          target.setAttribute('data-prev-val', nextVal);
          core?.toast?.('已更新仓库交接策略', 'ok');
        } catch (err) {
          if (prevVal) target.value = prevVal;
          core?.toast?.('保存失败：' + (err?.message || err), 'warn');
        }
        return;
      }
      if (target.id === 'setSyncMailboxKind') {
        S.draftMailboxKind = target.value || 'relay';
        rerender();
        return;
      }
      if (target.id === 'syncMigKind') {
        S.drafts.migKind = target.value || 'relay';
        rerender();
      }
    });
  }

  let initialized = false;
  function init() {
    if (initialized) return;
    initialized = true;
    bindGlobalHandlers();
    if (C()?.ui?.snap?.syncStatus) {
      setSyncStatus(C().ui.snap.syncStatus, false);
    }
    renderStatusBar(S.status || C()?.ui?.snap?.syncStatus);
  }

  function setBoundedRemoteEntry(map, key, value, maxEntries = 16) {
    if (!map || !key) return;
    if (Object.prototype.hasOwnProperty.call(map, key)) delete map[key];
    map[key] = value;
    const keys = Object.keys(map);
    while (keys.length > maxEntries) {
      const oldest = keys.shift();
      if (oldest && oldest !== S.remotePollTaskId) delete map[oldest];
      else if (keys.length >= maxEntries) {
        const nextOld = keys.shift();
        if (nextOld) delete map[nextOld];
      } else break;
    }
  }

  function pruneRemoteScreenCaches(snap) {
    const tasks = Array.isArray(snap?.tasks) ? snap.tasks : [];
    const aliveActive = new Set();
    for (let i = 0; i < tasks.length; i++) {
      const t = tasks[i];
      if (!t?.id) continue;
      if (t.st === 'done' || t.st === 'cancelled' || t.st === 'archived') continue;
      aliveActive.add(t.id);
    }
    for (const tid of Object.keys(S.remoteScreenByTask)) {
      if (!aliveActive.has(tid) && tid !== S.remotePollTaskId) delete S.remoteScreenByTask[tid];
    }
    for (const tid of Object.keys(S.remoteLastScreenText)) {
      if (!aliveActive.has(tid) && tid !== S.remotePollTaskId) delete S.remoteLastScreenText[tid];
    }
  }

  async function handoffTaskToLocal(taskId) {
    const core = C();
    if (!core || !taskId) return false;
    try {
      const res = await core.callBackend('handoffTaskToLocal', { taskId });
      if (res?.status) setSyncStatus(res.status, true);
      delete S.remoteScreenByTask[taskId];
      delete S.remoteLastScreenText[taskId];
      if (S.remotePollTaskId === taskId) stopRemoteScreenPolling();
      if (core.ui) core.ui.lastFocusSig = '';
      await core.refreshSnapshot?.();
      if (core.ui?.canvasMode === 'focus' && core.ui?.selectedId === taskId) {
        core.renderFocus?.();
      }
      const wtMsg = res?.worktreePath
        ? `已接管到本机独立 Worktree：${res.worktreePath}`
        : '已接管任务到本机';
      core.toast?.(wtMsg, 'ok');
      return true;
    } catch (err) {
      core.toast?.('接管失败：' + (err?.message || err), 'warn');
      return false;
    }
  }

  function onSnapshotUpdated(snap) {
    if (snap?.syncStatus && typeof snap.syncStatus === 'object') {
      setSyncStatus(snap.syncStatus, false);
    }
    pruneRemoteScreenCaches(snap);
    renderStatusBar(snap?.syncStatus || S.status);
    const ui = C()?.ui;
    if (ui && ui.canvasMode === 'focus' && ui.activePanel === 'tasks' && ui.selectedId && S.remotePollTaskId === ui.selectedId) {
      const curTask = (snap?.tasks || []).find(x => x.id === ui.selectedId) || null;
      syncRemoteScreenPolling(curTask, snap);
    }
  }

  function onBackendEvent(payload) {
    if (payload && typeof payload === 'object' && typeof payload.state === 'string') {
      setSyncStatus(payload, false);
      renderStatusBar(payload);
      if (isSettingsSyncTabOpen() && !isEditingInSettingsPane()) {
        rerender();
      } else if (isSettingsModalOpen()) {
        updateStatusChromeInPlace(payload);
      }
    }
  }

  window.StarHelmSync = {
    init,
    getStatus: () => S.status,
    renderNavBadge,
    renderStatusBar,
    refreshStatus,
    checkMultiHostUpdates,
    setMultiUpdateInfo,
    onUpdateProgress,
    onSettingsModalOpen,
    onSnapshotUpdated,
    onStatusRefreshed,
    renderSettingsTab,
    captureSettingsTab,
    getRemoteOwnerInfo,
    getRemoteBannerState,
    getDispatchTargetHosts,
    getPolicyDefaultDispatchHost,
    getRemoteHostBadgeInfo,
    renderRemoteHostBadge,
    resolveCustomHostName,
    resolveHostNameById,
    getExecPolicyInfo,
    getPreferredExecHostInfo,
    renderHostBadgeById,
    getCanonicalIdForLocalRepo,
    getCachedRemoteScreen: (taskId) => String(S.remoteLastScreenText[taskId] || ''),
    renderOwnerBadge,
    renderHandoffButton,
    renderRemoteControlBanner,
    syncRemoteScreenPolling,
    onWindowVisibilityChange,
    nudgeRemoteScreenRefresh,
    onRemoteStreamFrame,
    handoffTaskToLocal,
    onBackendEvent,
  };

  if (window.StarHelmCore) {
    window.StarHelmSync.init();
  }
})();
