// StarHelm Freeform AI Chat Module (Commercial-Grade Studio + Slide-Over Drawer + Live Streaming + @Task/@MR Refs)
(() => {
  'use strict';

  const C = () => window.StarHelmCore;
  const esc = s => (C()?.esc ? C().esc(s) : String(s ?? '').replace(/[&<>"']/g, m => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[m])));

  const MAX_PENDING_ATTACHMENTS = 20;
  const DRAWER_WIDTH_KEY = 'starhelm_pref_chat_drawer_w';
  const DRAWER_DEFAULT_WIDTH = 560;
  const DRAWER_MIN_WIDTH = 380;
  const DRAWER_MAX_WIDTH = 1120;
  let _drawerJustResizedAt = 0;

  const ICONS = {
    spark: '<svg width="14" height="14" viewBox="0 0 24 24" fill="currentColor"><path d="M12 2l2.4 7.2L22 12l-7.6 2.8L12 22l-2.4-7.2L2 12l7.6-2.8L12 2z"/></svg>',
    send: '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 19V5"/><path d="M5 12l7-7 7 7"/></svg>',
    stop: '<svg width="11" height="11" viewBox="0 0 24 24" fill="currentColor"><rect x="4" y="4" width="16" height="16" rx="3"/></svg>',
    copy: '<svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="9" y="9" width="13" height="13" rx="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/></svg>',
    check: '<svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round"><polyline points="20 6 9 17 4 12"/></svg>',
    refresh: '<svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M21 12a9 9 0 1 1-2.64-6.36L21 8"/><path d="M21 3v5h-5"/></svg>',
    edit: '<svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 20h9"/><path d="M16.5 3.5a2.12 2.12 0 0 1 3 3L7 19l-4 1 1-4L16.5 3.5z"/></svg>',
    task: '<svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M9 11l3 3L22 4"/><path d="M21 12v7a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h11"/></svg>',
    bolt: '<svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polygon points="13 2 3 14 12 14 11 22 21 10 12 10 13 2"/></svg>',
    dingtalk: '<svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z"/><path d="M8 10h8"/><path d="M8 14h5"/></svg>',
    clip: '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M21.44 11.05l-9.19 9.19a6 6 0 0 1-8.49-8.49l9.19-9.19a4 4 0 0 1 5.66 5.66l-9.2 9.19a2 2 0 0 1-2.83-2.83l8.49-8.48"/></svg>',
    at: '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="4"/><path d="M16 8v5a3 3 0 0 0 6 0v-1a10 10 0 1 0-3.92 7.94"/></svg>',
    slash: '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M16 4L8 20"/></svg>',
    down: '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 5v14"/><path d="M19 12l-7 7-7-7"/></svg>',
    globe: '<svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="10"/><path d="M2 12h20"/><path d="M12 2a15.3 15.3 0 0 1 4 10 15.3 15.3 0 0 1-4 10 15.3 15.3 0 0 1-4-10 15.3 15.3 0 0 1 4-10z"/></svg>',
    image: '<svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="3" width="18" height="18" rx="3"/><circle cx="8.5" cy="8.5" r="1.5"/><path d="M21 15l-5-5L5 21"/></svg>',
    star: '<svg width="11" height="11" viewBox="0 0 24 24" fill="currentColor"><path d="M12 2l3.09 6.26L22 9.27l-5 4.87 1.18 6.88L12 17.77l-6.18 3.25L7 14.14 2 9.27l6.91-1.01L12 2z"/></svg>',
    panelLeft: '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="3" width="18" height="18" rx="2.5"/><path d="M9 3v18"/></svg>',
    arrowUpRight: '<svg width="10" height="10" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"><path d="M7 17L17 7"/><path d="M7 7h10v10"/></svg>',
    stList: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M9 11l3 3L22 4"/><path d="M21 12v7a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h11"/></svg>',
    stSync: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M3 3v18h18"/><path d="M7 14l4-4 4 4 5-6"/></svg>',
    stDebug: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="11" cy="11" r="8"/><path d="M21 21l-4.35-4.35"/><path d="M11 8v3"/><path d="M11 14h.01"/></svg>',
    stMsg: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z"/><path d="M8 9h8"/><path d="M8 13h5"/></svg>',
  };

  function getStarterCards() {
    const tasks = C()?.ui?.snap?.tasks || [];
    let urgentCnt = 0;
    let reviewCnt = 0;
    for (const t of tasks) {
      if (t.manuallyArchived || t.st === 'archived' || String(t.id || '').startsWith('auto_tsk_')) continue;
      if (t.st === 'needs_me' || t.st === 'review') reviewCnt++;
      if (t.st === 'inbox' || t.st === 'running' || t.st === 'needs_me') {
        if (C()?.isTaskOverdue?.(t)) urgentCnt++;
      }
    }
    return [
      {
        icon: ICONS.stList,
        label: '盘点今日待办',
        sub: urgentCnt > 0 ? `${urgentCnt} 项待关注，按优先级排序` : '结合实时任务与待确认事项梳理清单',
        text: '结合星舵当前工作概览，帮我盘点今天最需要优先处理的任务和已逾期/待确认事项，按优先级列一个简洁清单。',
        autoSend: true,
      },
      {
        icon: ICONS.stSync,
        label: '整理进展同步',
        sub: reviewCnt > 0 ? `含 ${reviewCnt} 项待确认/验收，适合直接汇报` : '生成简洁清晰的工作同步，直接发群',
        text: '结合星舵当前任务与评审状态，帮我整理一份简洁清晰的工作进展同步，适合直接发给团队或负责人。',
        autoSend: true,
      },
      {
        icon: ICONS.stDebug,
        label: '分析报错或截图',
        sub: '直接粘贴日志、报错栈或界面截图',
        text: '请帮我分析下面这段报错或截图的可能原因，并给出排查步骤：\n\n',
        autoSend: false,
      },
      {
        icon: ICONS.stMsg,
        label: '润色协作回复',
        sub: '改写得更自然简洁、重点明确',
        text: '帮我把下面这段打算发到钉钉群里的沟通内容润色得更自然简洁、重点明确：\n\n',
        autoSend: false,
      },
    ];
  }

  function getGreetingText() {
    const h = new Date().getHours();
    if (h < 6) return '夜深了，有什么需要协助？';
    if (h < 12) return '早上好，想先聊点什么？';
    if (h < 18) return '下午好，有什么可以帮你？';
    return '晚上好，想先处理什么？';
  }

  const S = {
    loaded: false,
    dirty: false,
    loadPromise: null,
    lastLoadedAt: 0,
    sessions: [],
    sessionsReqSeq: 0,
    activeId: '',
    detail: null, // { session, messages, running, streamingText, streamingEngine }
    detailReqSeq: 0,
    search: '',
    drawerOpen: false,
    drawerWidth: 0,
    input: '',
    draftBySession: {}, // { [sessionId || '__draft__']: string }
    deletingSessionIds: new Set(),
    pendingRefs: [],
    pendingAttachments: [], // [{ name, mimeType, dataBase64, isImage, previewUrl }]
    sendingSessionId: '', // '' | '__draft__' | sessionId
    queueRpcBusy: false,
    stopPendingSessionId: '', // '' | '__draft__' | sessionId
    refPopOpen: false,
    refQuery: '',
    refItems: [],
    refActiveIdx: 0,
    refSearchTimer: null,
    refReqSeq: 0,
    slashPopOpen: false,
    slashQuery: '',
    slashItems: [],
    slashActiveIdx: 0,
    renamingId: '',
    editingMsgId: '',
    editingMsgText: '',
    editingQueuedId: '',
    editingQueuedText: '',
    qmDrag: null,
    copiedMsgId: '',
    copiedTimer: null,
    draftStationId: '',
    draftRepoPath: '',
    draftRepoCanonicalId: '',
    draftTargetHostId: '',
    draftIncludeCtx: true,
    pendingScrollBottom: false,
    compactSidebarOpen: false,
    eventTimer: null,
    pendingEventSid: '',
    pendingEventScroll: true,
    remotePollTimer: null,
    remotePollInFlight: false,
    remotePollSid: '',
  };

  function isImeBusy(e) {
    const ui = C()?.ui;
    return Boolean(
      e.isComposing ||
      ui?.imeComposing ||
      e.keyCode === 229 ||
      (performance.now() - (ui?.lastCompositionEndAt || 0) < 80)
    );
  }

  function revokeAttachments(list) {
    if (!Array.isArray(list)) return;
    for (const a of list) {
      if (a?.previewUrl && String(a.previewUrl).startsWith('blob:')) {
        try { URL.revokeObjectURL(a.previewUrl); } catch {}
      }
    }
  }

  function fmtRelTime(iso) {
    if (!iso) return '';
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return '';
    const diff = Math.floor((Date.now() - d.getTime()) / 1000);
    if (diff < 60) return '刚刚';
    if (diff < 3600) return Math.floor(diff / 60) + '分钟前';
    if (diff < 86400) return Math.floor(diff / 3600) + '小时前';
    const mm = String(d.getMonth() + 1).padStart(2, '0');
    const dd = String(d.getDate()).padStart(2, '0');
    return `${mm}-${dd}`;
  }

  function fmtDuration(ms) {
    const n = Number(ms || 0);
    if (n <= 0) return '';
    if (n < 1000) return `${n}ms`;
    if (n < 60000) return `${(n / 1000).toFixed(1)}s`;
    const m = Math.floor(n / 60000);
    const s = Math.round((n % 60000) / 1000);
    return `${m}分${s}秒`;
  }

  function getSessionTimeBucket(sess) {
    if (sess.pinned) return '置顶';
    const ts = Date.parse(sess.updatedAt || sess.createdAt || '');
    if (!ts) return '更早';
    const now = new Date();
    const startToday = new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime();
    if (ts >= startToday) return '今天';
    if (ts >= startToday - 86400000) return '昨天';
    if (ts >= startToday - 7 * 86400000) return '最近 7 天';
    return '更早';
  }

  function resolveAutoEngineHint() {
    const ui = C()?.ui;
    const stations = (ui?.snap?.stations || []).filter(st => !st.isCustom && st.ready);
    const settings = ui?.snap?.settings || {};
    const byId = id => stations.find(s => s.id === id);
    // Must mirror backend pickAutoChatEngine(): prefer ready full-capability local CLI stations first
    // (canonical StationIDs: "agy", "claude", "codex", "cursor"), then fall back to Cloud AI.
    for (const id of ['agy', 'claude', 'codex', 'cursor']) {
      const hit = byId(id);
      if (hit) return hit.name;
    }
    if ((settings.cloudAiBaseUrl || settings.polishBaseUrl) && (settings.cloudAiModel || settings.polishModel || settings.hasCloudAiApiKey || settings.hasPolishApiKey)) {
      return settings.cloudAiModel || settings.polishModel || '云端 AI';
    }
    return '';
  }

  function currentSessionMeta() {
    if (S.detail?.session && S.detail.session.id === S.activeId) return S.detail.session;
    const hit = S.sessions.find(s => s.id === S.activeId);
    if (hit) return hit;
    return {
      id: '',
      title: '新对话',
      stationId: S.draftStationId,
      repoPath: S.draftRepoPath,
      repoCanonicalId: S.draftRepoCanonicalId,
      targetHostId: S.draftTargetHostId,
      includeWorkspaceCtx: S.draftIncludeCtx,
      running: false,
    };
  }

  function getAvailableChatHosts() {
    const snap = C()?.ui?.snap;
    const list = window.StarHelmSync?.getDispatchTargetHosts?.(snap);
    return Array.isArray(list) ? list : [];
  }

  function resolveEffectiveTargetHost(sess) {
    const rawId = String(sess?.targetHostId || '').trim();
    const hosts = getAvailableChatHosts();
    const selfHost = hosts.find(h => h.isSelf) || null;
    if (!rawId || !isNonLocalHostId(rawId)) {
      return {
        isRemote: false,
        hostId: '',
        hostName: selfHost?.hostName || '本机',
        host: selfHost,
        online: true,
        reachable: true,
      };
    }
    const matched = hosts.find(h => !h.isSelf && String(h.hostId || '').toLowerCase() === rawId.toLowerCase()) || null;
    const fallbackName = window.StarHelmSync?.resolveCustomHostName?.(rawId, C()?.ui?.snap) || rawId;
    return {
      isRemote: true,
      hostId: matched?.hostId || rawId,
      hostName: matched?.hostName || fallbackName,
      host: matched,
      online: matched ? Boolean(matched.online) : false,
      reachable: matched ? Boolean(matched.reachable) : false,
    };
  }

  function resolveChatStationsForTarget(targetInfo) {
    const ui = C()?.ui;
    const localReady = (ui?.snap?.stations || []).filter(st => !st.isCustom && st.ready);
    const customAgents = (ui?.snap?.settings?.customAgents || []).filter(a => a.enabled);
    if (!targetInfo?.isRemote) {
      return {
        stations: localReady,
        customAgents,
        autoHint: resolveAutoEngineHint(),
      };
    }
    const remoteList = Array.isArray(targetInfo.host?.readyStations)
      ? targetInfo.host.readyStations.filter(s => s && s.id && s.ready !== false)
      : [];
    if (remoteList.length > 0) {
      const byId = id => remoteList.find(s => s.id === id);
      let autoHint = '';
      for (const id of ['agy', 'claude', 'codex', 'cursor', 'cloud_ai']) {
        const hit = byId(id);
        if (hit) { autoHint = hit.name || hit.id; break; }
      }
      if (!autoHint) autoHint = remoteList[0].name || remoteList[0].id || '';
      return {
        stations: remoteList.map(s => ({ id: s.id, name: s.name || s.id })),
        customAgents: [],
        autoHint,
      };
    }
    const fallbackStations = (ui?.snap?.stations || [])
      .filter(st => !st.isCustom)
      .map(st => ({ id: st.id, name: st.name || st.id }));
    return {
      stations: fallbackStations,
      customAgents: [],
      autoHint: '',
    };
  }

  function resolveLocalRepoMappingByPath(repoPath) {
    const clean = String(repoPath || '').trim().replace(/\\/g, '/').toLowerCase();
    if (!clean) return '';
    const mappings = C()?.ui?.snap?.syncStatus?.localRepoMappings || [];
    const hit = mappings.find(m => String(m?.localPath || '').trim().replace(/\\/g, '/').toLowerCase() === clean);
    return String(hit?.repoCanonicalId || '').trim();
  }

  function resolveLocalRepoPathByCanonicalId(cid) {
    const clean = String(cid || '').trim().toLowerCase();
    if (!clean) return '';
    const mappings = C()?.ui?.snap?.syncStatus?.localRepoMappings || [];
    const hit = mappings.find(m => String(m?.repoCanonicalId || '').trim().toLowerCase() === clean && String(m?.localPath || '').trim());
    return String(hit?.localPath || '').trim();
  }

  function getSelfHostId() {
    const snap = C()?.ui?.snap;
    return String(
      snap?.syncStatus?.hostId
      || snap?.connectStatus?.hostId
      || window.StarHelmSync?.getStatus?.()?.hostId
      || ''
    ).trim();
  }

  function isNonLocalHostId(hostId) {
    const hid = String(hostId || '').trim();
    if (!hid) return false;
    const selfHid = getSelfHostId();
    return !selfHid || hid.toLowerCase() !== selfHid.toLowerCase();
  }

  function getActiveRemoteRunInfo() {
    if (!S.activeId) return { remoteRunning: false, activeHostId: '' };
    const det = S.detail?.session?.id === S.activeId ? S.detail : null;
    const listHit = S.sessions.find(s => s.id === S.activeId) || null;
    const activeHostId = String(det?.activeHostId || det?.session?.activeHostId || listHit?.activeHostId || '').trim();
    const remoteRunning = Boolean(
      det?.remoteRunning
      || det?.session?.remoteRunning
      || listHit?.remoteRunning
      || (activeHostId && isNonLocalHostId(activeHostId))
    );
    return { remoteRunning, activeHostId };
  }

  function isRunningForActive() {
    const activeKey = S.activeId || '__draft__';
    if (S.sendingSessionId && S.sendingSessionId === activeKey) return true;
    if (!S.activeId) return false;
    if (S.detail?.session?.id === S.activeId && (S.detail.running || S.detail.remoteRunning || S.detail.session?.running || S.detail.session?.remoteRunning)) {
      return true;
    }
    return getActiveRemoteRunInfo().remoteRunning;
  }

  function isStopPendingForActive() {
    const activeKey = getDraftKey(S.activeId);
    return Boolean(S.stopPendingSessionId && S.stopPendingSessionId === activeKey);
  }

  function getActiveQueuedMessages() {
    if (!S.activeId || S.detail?.session?.id !== S.activeId) return [];
    const q = S.detail?.session?.queuedMessages;
    return Array.isArray(q) ? q : [];
  }

  function isReadableTicketKey(extId) {
    return /^[A-Z0-9]{2,10}-\d+$/.test(String(extId || '').trim());
  }

  function getActiveContextRefSuggestion() {
    const core = C();
    const ui = core?.ui;
    if (!ui) return null;
    if (ui.activePanel === 'tasks' && ui.selectedId) {
      const t = (ui.snap?.tasks || []).find(x => x.id === ui.selectedId);
      if (t) {
        const title = String(t.title || '').trim();
        const lbl = isReadableTicketKey(t.externalId) && !title.includes(t.externalId)
          ? `${t.externalId} ${title}`
          : title;
        const stMap = { inbox: '待派发', queued: '排队中', running: '执行中', needs_me: '待确认', review: '待验收', shelved: '已搁置', done: '已完成', failed: '执行异常', cancelled: '已取消' };
        return { kind: 'task', id: t.id, label: lbl.slice(0, 44), sub: t.sourceProject || stMap[t.st] || '' };
      }
    }
    if (ui.activePanel === 'codereview' && window.StarHelmCodeReview?.getSelectedItem) {
      const cr = window.StarHelmCodeReview.getSelectedItem();
      if (cr?.id) {
        return { kind: 'codereview', id: cr.id, label: `${cr.repoName} #${cr.localId} ${cr.title}`.slice(0, 44), sub: cr.authorName || '' };
      }
    }
    return null;
  }

  function getVisibleSurfaces() {
    const list = [];
    if (C()?.ui?.activePanel === 'chat') {
      const studio = document.getElementById('chatStudio');
      if (studio) list.push({ root: studio, mode: 'page' });
    }
    if (S.drawerOpen) {
      const layer = document.getElementById('chatDrawerLayer');
      if (layer?.querySelector('[data-chat-surface="drawer"]')) {
        list.push({ root: layer, mode: 'drawer' });
      }
    }
    return list;
  }

  function sortSessions(list) {
    return [...list].sort((a, b) => {
      if (Boolean(a.pinned) !== Boolean(b.pinned)) return a.pinned ? -1 : 1;
      const ta = Date.parse(a.updatedAt || '') || 0;
      const tb = Date.parse(b.updatedAt || '') || 0;
      return tb - ta;
    });
  }

  async function loadSessions(selectFirstIfEmpty) {
    const reqSeq = ++S.sessionsReqSeq;
    const p = (async () => {
      try {
        const list = await C().callBackend('listChatSessions', null);
        if (reqSeq !== S.sessionsReqSeq) return;
        S.sessions = Array.isArray(list) ? list : [];
        S.loaded = true;
        S.lastLoadedAt = Date.now();
        if (S.activeId && !S.sessions.some(s => s.id === S.activeId)) {
          S.activeId = '';
          S.detail = null;
        }
        if (selectFirstIfEmpty && !S.activeId && S.sessions.length > 0) {
          S.activeId = S.sessions[0].id;
          await loadSessionDetail(S.activeId, true);
          return;
        }
        updateAllRegions();
      } catch {} finally {
        if (reqSeq === S.sessionsReqSeq) {
          S.loadPromise = null;
        }
      }
    })();
    S.loadPromise = p;
    return p;
  }

  function stopRemoteChatPolling() {
    if (S.remotePollTimer) {
      clearInterval(S.remotePollTimer);
      S.remotePollTimer = null;
    }
    S.remotePollSid = '';
  }

  async function pollRemoteChatOnce() {
    if (S.remotePollInFlight) return;
    const sid = S.activeId;
    if (!sid || (C()?.ui?.activePanel !== 'chat' && !S.drawerOpen) || document.hidden) {
      stopRemoteChatPolling();
      return;
    }
    const remoteRun = getActiveRemoteRunInfo();
    if (!remoteRun.remoteRunning) {
      stopRemoteChatPolling();
      return;
    }
    S.remotePollInFlight = true;
    try {
      const det = await C().callBackend('getChatSession', { id: sid });
      if (sid !== S.activeId || !det) return;
      const prevMsgs = S.detail?.session?.id === sid ? (S.detail.messages || []) : [];
      const nextMsgs = Array.isArray(det.messages) ? det.messages : [];
      const prevQ = JSON.stringify(S.detail?.session?.queuedMessages || []);
      const nextQ = JSON.stringify(det.session?.queuedMessages || []);
      const stillRunning = Boolean(det.running || det.remoteRunning || det.session?.running || det.session?.remoteRunning);
      const msgsChanged = nextMsgs.length !== prevMsgs.length
        || (nextMsgs.length > 0 && (nextMsgs[nextMsgs.length - 1]?.id !== prevMsgs[prevMsgs.length - 1]?.id
          || nextMsgs[nextMsgs.length - 1]?.content !== prevMsgs[prevMsgs.length - 1]?.content));

      S.detail = det;
      if (det.session?.id) {
        S.sessions = sortSessions(S.sessions.map(s => (s.id === det.session.id ? { ...s, ...det.session, running: stillRunning, remoteRunning: Boolean(det.remoteRunning) } : s)));
      }
      if (!stillRunning) {
        stopRemoteChatPolling();
        S.pendingScrollBottom = true;
        updateAllRegions();
        void loadSessions(false);
        return;
      }
      if (msgsChanged) {
        S.pendingScrollBottom = true;
        updateAllRegions();
      } else {
        if (!updateStreamBubbleInPlace(det.streamingText || '', det.streamingEngine || '', det.streamingActivity || '')) {
          updateMessagesInPlace();
        }
        if (prevQ !== nextQ) updateQueueTrayInPlace(false);
        updateSendButtonInPlace();
      }
    } catch {} finally {
      S.remotePollInFlight = false;
    }
  }

  function syncRemoteChatPolling() {
    const visible = (C()?.ui?.activePanel === 'chat' || S.drawerOpen) && !document.hidden;
    const remoteRun = getActiveRemoteRunInfo();
    if (!visible || !S.activeId || !remoteRun.remoteRunning) {
      stopRemoteChatPolling();
      return;
    }
    if (S.remotePollTimer && S.remotePollSid === S.activeId) return;
    stopRemoteChatPolling();
    S.remotePollSid = S.activeId;
    S.remotePollTimer = setInterval(() => { void pollRemoteChatOnce(); }, 550);
  }

  async function loadSessionDetail(id, scrollBottom) {
    if (!id) {
      S.detail = null;
      stopRemoteChatPolling();
      updateAllRegions();
      return;
    }
    const seq = ++S.detailReqSeq;
    try {
      const det = await C().callBackend('getChatSession', { id });
      if (seq !== S.detailReqSeq || S.activeId !== id) return;
      S.detail = det || null;
      if (scrollBottom) S.pendingScrollBottom = true;
      updateAllRegions();
      syncRemoteChatPolling();
    } catch (err) {
      if (seq === S.detailReqSeq && S.activeId === id) {
        C()?.toast?.('加载对话失败：' + (err?.message || err), 'warn');
      }
    }
  }

  function getDraftKey(sessionId) {
    return sessionId || '__draft__';
  }

  function saveCurrentSessionDraft() {
    const key = getDraftKey(S.activeId);
    const val = String(S.input || '');
    if (val) S.draftBySession[key] = val;
    else delete S.draftBySession[key];
  }

  async function selectSession(id) {
    if (!id) {
      startNewDraftSession();
      return;
    }
    if (id === S.activeId && S.detail?.session?.id === id) return;
    saveCurrentSessionDraft();
    S.activeId = id;
    S.renamingId = '';
    S.editingMsgId = '';
    S.editingQueuedId = '';
    S.editingQueuedText = '';
    S.qmDrag = null;
    S.refPopOpen = false;
    S.slashPopOpen = false;
    S.pendingRefs = [];
    revokeAttachments(S.pendingAttachments);
    S.pendingAttachments = [];
    syncTextareaValue(S.draftBySession[getDraftKey(id)] || '');
    updateAllRegions();
    await loadSessionDetail(id, true);
  }

  function startNewDraftSession() {
    if (S.activeId) {
      saveCurrentSessionDraft();
    }
    S.activeId = '';
    S.detail = null;
    S.pendingRefs = [];
    revokeAttachments(S.pendingAttachments);
    S.pendingAttachments = [];
    S.refPopOpen = false;
    S.slashPopOpen = false;
    S.renamingId = '';
    S.editingMsgId = '';
    S.editingQueuedId = '';
    S.editingQueuedText = '';
    S.qmDrag = null;
    syncTextareaValue(S.draftBySession[getDraftKey('')] || '');
    updateAllRegions();
    setTimeout(() => focusActiveTextarea(), 20);
  }

  function focusActiveTextarea() {
    if (S.drawerOpen) {
      document.querySelector('#chatDrawerLayer .chat-textarea')?.focus();
    } else {
      document.querySelector('#chatStudio .chat-textarea')?.focus();
    }
  }

  function syncTextareaValue(nextVal) {
    S.input = String(nextVal ?? '');
    saveCurrentSessionDraft();
    for (const { root } of getVisibleSurfaces()) {
      const ta = root.querySelector('.chat-textarea');
      if (ta && ta.value !== S.input) {
        ta.value = S.input;
        ta.style.height = 'auto';
        ta.style.height = Math.min(180, Math.max(44, ta.scrollHeight)) + 'px';
      }
    }
    updateSendButtonInPlace();
  }

  function renderMdSafe(text) {
    if (C()?.renderMarkdown) return C().renderMarkdown(text || '', '');
    return `<div class="md-body" style="white-space:pre-wrap">${esc(text || '')}</div>`;
  }

  function buildCapsulesHTML(sess) {
    const ui = C()?.ui;
    const hosts = getAvailableChatHosts();
    const targetInfo = resolveEffectiveTargetHost(sess);
    const { stations, customAgents, autoHint } = resolveChatStationsForTarget(targetInfo);
    const curStation = String(sess.stationId || '');
    const incCtx = sess.includeWorkspaceCtx !== false;

    const showHostSel = hosts.length > 1 || targetInfo.isRemote;
    let hostSelHtml = '';
    if (showHostSel) {
      const hostOpts = hosts.map(h => {
        const val = h.isSelf ? '' : h.hostId;
        const isSel = h.isSelf ? !targetInfo.isRemote : (targetInfo.isRemote && targetInfo.hostId.toLowerCase() === String(h.hostId || '').toLowerCase());
        const lbl = h.isSelf
          ? `本机 · ${h.hostName}`
          : (h.reachable
            ? `${h.hostName} · ${h.loadText || '在线'}`
            : `${h.hostName} (${h.online ? '未开直连' : '离线'})`);
        return `<option value="${esc(val)}"${isSel ? ' selected' : ''}>${esc(lbl)}</option>`;
      });
      if (targetInfo.isRemote && !hosts.some(h => !h.isSelf && String(h.hostId || '').toLowerCase() === targetInfo.hostId.toLowerCase())) {
        hostOpts.push(`<option value="${esc(targetInfo.hostId)}" selected>${esc(targetInfo.hostName)} (离线)</option>`);
      }
      const hostCls = ['chat-capsule-sel', 'chat-host-sel', targetInfo.isRemote ? 'is-active is-remote' : '', targetInfo.isRemote && !targetInfo.reachable ? 'is-offline' : ''].filter(Boolean).join(' ');
      const hostTip = targetInfo.isRemote
        ? `执行主机：${targetInfo.hostName}${targetInfo.reachable ? '（在线直连）' : (targetInfo.online ? '（未开启直连）' : '（当前离线）')}`
        : `执行主机：本机（${targetInfo.hostName}）`;
      hostSelHtml = `
        <select class="${hostCls}" data-chat-host="1" title="${esc(hostTip)}">
          ${hostOpts.join('')}
        </select>`;
    }

    let repoOpts = '';
    let hasActiveRepo = false;
    if (targetInfo.isRemote) {
      const remoteRepos = Array.isArray(targetInfo.host?.repoEntries) ? targetInfo.host.repoEntries : [];
      const curCid = String(sess.repoCanonicalId || '').trim();
      hasActiveRepo = Boolean(curCid);
      repoOpts = [
        `<option value="">无关联仓库</option>`,
        ...remoteRepos.map(r => {
          const cid = String(r.canonicalId || '').trim();
          const isSel = curCid && curCid.toLowerCase() === cid.toLowerCase();
          return `<option value="${esc('cid:' + cid)}"${isSel ? ' selected' : ''}>${esc(r.name || cid)}</option>`;
        }),
        ...(curCid && !remoteRepos.some(r => String(r.canonicalId || '').trim().toLowerCase() === curCid.toLowerCase())
          ? [`<option value="${esc('cid:' + curCid)}" selected>${esc(curCid.split('/').pop() || curCid)}</option>`]
          : []),
      ].join('');
    } else {
      const repos = ui?.snap?.settings?.repos || [];
      const curRepo = String(sess.repoPath || '');
      hasActiveRepo = Boolean(curRepo);
      repoOpts = [
        `<option value="">无关联仓库</option>`,
        ...repos.map(r => `<option value="${esc(r.path)}"${curRepo === r.path ? ' selected' : ''}>${esc(r.name)}</option>`),
        ...(curRepo && !repos.some(r => r.path === curRepo) ? [`<option value="${esc(curRepo)}" selected>${esc(curRepo.split(/[\\/]/).pop() || curRepo)}</option>`] : []),
      ].join('');
    }

    const stationOpts = [
      `<option value="">${autoHint ? `自动 · ${esc(autoHint)}` : '自动引擎'}</option>`,
      ...stations.map(st => `<option value="${esc(st.id)}"${curStation === st.id ? ' selected' : ''}>${esc(st.name)}</option>`),
      ...customAgents.map(a => `<option value="${esc('custom:' + a.id)}"${curStation === 'custom:' + a.id ? ' selected' : ''}>${esc(a.name)}</option>`),
      ...(curStation && !stations.some(st => st.id === curStation) && !customAgents.some(a => 'custom:' + a.id === curStation)
        ? [`<option value="${esc(curStation)}" selected>${esc(curStation)}</option>`]
        : []),
    ].join('');

    return `
      <div class="chat-capsules">
        ${hostSelHtml}
        <button type="button" class="chat-capsule-btn${incCtx ? ' active' : ''}" data-chat-toggle-ctx="1" title="自动带入星舵实时任务、评审与自动化概览">
          ${ICONS.globe}<span>工作概览</span>
        </button>
        <select class="chat-capsule-sel${hasActiveRepo ? ' is-active' : ''}" data-chat-repo="1" title="${targetInfo.isRemote ? `可选关联「${esc(targetInfo.hostName)}」上的代码仓库` : '可选关联一个本地代码仓库'}">
          ${repoOpts}
        </select>
        <select class="chat-capsule-sel${curStation ? ' is-active' : ''}" data-chat-station="1" title="${targetInfo.isRemote ? `指定「${esc(targetInfo.hostName)}」上使用的 AI 引擎/工位` : '指定对话使用的 AI 引擎/工位'}">
          ${stationOpts}
        </select>
      </div>`;
  }

  function buildHeaderInnerHTML(mode) {
    const sess = currentSessionMeta();
    const remoteRun = getActiveRemoteRunInfo();
    const remoteBadge = remoteRun.remoteRunning && remoteRun.activeHostId
      ? (window.StarHelmSync?.renderHostBadgeById?.(remoteRun.activeHostId, C()?.ui?.snap, { compact: true, title: '当前对话正在远端主机执行' }) || '')
      : '';
    const isDrawer = mode === 'drawer';
    if (isDrawer) {
      return `
        <div class="chat-main-hd-l">
          <select class="native-sel chat-drawer-sess-sel" data-chat-drawer-sess="1" title="切换对话">
            <option value="">✦ 新对话</option>
            ${S.sessions.map(s => `<option value="${esc(s.id)}"${s.id === S.activeId ? ' selected' : ''}>${s.pinned ? '★ ' : ''}${esc(s.title || '新对话')}</option>`).join('')}
          </select>
          ${remoteBadge}
          <button type="button" class="sb-mini-act" data-chat-new="1">+ 新建</button>
        </div>
        <div class="chat-drawer-hd-r">
          <button type="button" class="sb-mini-act" data-chat-expand="1" title="切换到完整对话视图">展开全屏</button>
          <button type="button" class="sb-mini-act chat-drawer-close-btn" data-chat-close-drawer="1" title="关闭 (Esc)" aria-label="关闭">✕</button>
        </div>`;
    }
    return `
      <div class="chat-main-hd-l">
        <button type="button" class="chat-sidebar-toggle" data-chat-toggle-sidebar="1" title="展开/收起会话列表">${ICONS.panelLeft}</button>
        ${S.renamingId && S.renamingId === sess.id
          ? `<input class="native-input" data-chat-rename-input="${esc(sess.id)}" value="${esc(sess.title || '')}" style="height:26px;font-size:13px;max-width:320px" />`
          : `<span class="chat-title-txt" data-chat-start-rename="${esc(sess.id)}" title="${sess.id ? '点击重命名对话' : ''}">${esc(sess.title || '新对话')}</span>`}
        ${remoteBadge}
      </div>`;
  }

  function buildUserAttachmentsHTML(atts) {
    if (!Array.isArray(atts) || !atts.length) return '';
    const imgs = atts.filter(a => a.isImage && a.path);
    const others = atts.filter(a => !(a.isImage && a.path));
    const imgGrid = imgs.length ? `
      <div class="chat-msg-img-grid">
        ${imgs.map(a => `
          <button type="button" class="chat-msg-thumb" data-open-local-image="${esc(a.path)}" data-inline-local-path="${esc(a.path)}" data-inline-alt="${esc(a.name)}" title="点击放大查看：${esc(a.name)}">
            <span class="chat-msg-thumb-stage">
              <span class="chat-msg-thumb-ph md-img-loading">${ICONS.image}</span>
              <img data-inline-local-img="1" alt="" style="display:none" />
            </span>
            <span class="chat-msg-thumb-cap">${esc(a.name)}</span>
          </button>`).join('')}
      </div>` : '';
    const chips = others.length ? `
      <div class="chat-msg-atts">
        ${others.map(a => `<span class="chat-att-chip">${a.isImage ? '🖼' : '📎'} ${esc(a.name)}</span>`).join('')}
      </div>` : '';
    return imgGrid + chips;
  }

  const DT_FAST_HINT_RE = /钉钉|可直接发送|可直接复制|回复文案|发群/;
  const DT_HEADER_RE = /(?:钉钉.{0,12}(?:回复|文案|草稿|话术|发群|群发|通知文案|同步文案|沟通文案|反馈文案|消息文案|消息草稿|回复模板)|(?:发到|发往|发给|发送至|发在)钉钉|(?:回复|同步|反馈|沟通|发群|群内|群里).{0,8}(?:文案|草稿|话术|模板).{0,16}(?:可直接发送|可直接复制|直接发|复制发送|发群|发钉钉)|(?:可直接发送|可直接复制).{0,10}(?:回复|文案|草稿|话术|消息))/;
  const DT_USER_ASK_RE = /钉钉.{0,24}(?:回复|润色|发群|发给|发到|写一[段条份个]|起草|整理|改写|怎么回|帮我回|文案|草稿|话术|同步给)|(?:回复|润色|起草|写一[段条份个]|发群|发给|发到|怎么回|帮我回).{0,24}钉钉/;
  const DT_TEXT_FENCE_LANG_RE = /^(?:|text|txt|plain|md|markdown)$/i;

  function cleanSectionHeaderText(rawLine) {
    return String(rawLine || '')
      .trim()
      .replace(/^#{1,6}\s*/, '')
      .replace(/^(?:\*{1,2}|_{1,2})/, '')
      .replace(/(?:\*{1,2}|_{1,2})$/, '')
      .replace(/^(?:[-*•]\s*|\d+[.、)）]\s*|[一二三四五六七八九十]+[、.．)）]\s*)/, '')
      .replace(/^(?:\*{1,2}|_{1,2})/, '')
      .replace(/(?:\*{1,2}|_{1,2})$/, '')
      .replace(/[：:]\s*$/, '')
      .trim();
  }

  function extractBlockAfterHeader(lines, headerIdx, headerLevel) {
    let i = headerIdx + 1;
    while (i < lines.length && !lines[i].trim()) i++;
    if (i >= lines.length) return '';

    // 1. Blockquote (> ...)
    if (/^\s*>/.test(lines[i])) {
      const buf = [];
      while (i < lines.length) {
        if (/^\s*>/.test(lines[i])) {
          buf.push(lines[i].replace(/^\s*>\s?/, ''));
          i++;
        } else if (!lines[i].trim() && i + 1 < lines.length && /^\s*>/.test(lines[i + 1])) {
          buf.push('');
          i++;
        } else {
          break;
        }
      }
      return buf.join('\n').trim();
    }

    // 2. Fenced code block (``` or ~~~)
    const fenceOpen = lines[i].trim().match(/^(`{3,}|~{3,})([^\s`~]*)/);
    if (fenceOpen) {
      const mark = fenceOpen[1][0];
      const markLen = fenceOpen[1].length;
      const closeRe = new RegExp(`^\\s*${mark === '`' ? '`' : '~'}{${markLen},}\\s*$`);
      i++;
      const buf = [];
      while (i < lines.length && !closeRe.test(lines[i])) {
        buf.push(lines[i]);
        i++;
      }
      return buf.join('\n').trim();
    }

    // 3. Plain section until next heading of same/higher level, horizontal rule, or next major section
    const buf = [];
    let inFence = false;
    while (i < lines.length) {
      const tr = lines[i].trim();
      if (/^(`{3,}|~{3,})/.test(tr)) {
        inFence = !inFence;
        buf.push(lines[i]);
        i++;
        continue;
      }
      if (!inFence) {
        const hMatch = tr.match(/^(#{1,6})\s+/);
        if (hMatch && (headerLevel === 0 || hMatch[1].length <= headerLevel)) break;
        if (/^(?:---+|\*\*\*+|___+)\s*$/.test(tr)) break;
        if (/^(?:\*\*)?[一二三四五六七八九十]+[、.．]\s*/.test(tr) && tr.length <= 48 && buf.length > 0) break;
      }
      buf.push(lines[i]);
      i++;
    }
    return buf.join('\n').trim();
  }

  function extractChatDingTalkReply(content, prevUserContent) {
    const raw = String(content || '').replace(/\r\n/g, '\n').trim();
    if (raw.length < 6) return null;
    const prevRaw = String(prevUserContent || '').trim();
    if (!DT_FAST_HINT_RE.test(raw) && !DT_FAST_HINT_RE.test(prevRaw)) return null;

    const lines = raw.split('\n');
    let bestDraft = '';
    let inFence = false;
    for (let i = 0; i < lines.length; i++) {
      const tr = lines[i].trim();
      if (/^(`{3,}|~{3,})/.test(tr)) {
        inFence = !inFence;
        continue;
      }
      if (inFence || !tr || tr.startsWith('>')) continue;
      const hMatch = tr.match(/^(#{1,6})\s+/);
      const isLeadLine = Boolean(hMatch) ||
        (/^\*\*[^*]{2,60}\*\*[：:]?$/.test(tr)) ||
        (/^(?:[一二三四五六七八九十]+[、.．]|\d+[.、])\s*\S+/.test(tr) && tr.length <= 64) ||
        (/[：:]$/.test(tr) && tr.length <= 64);
      if (!isLeadLine) continue;
      const cleanHdr = cleanSectionHeaderText(tr);
      if (!cleanHdr || cleanHdr.length > 64 || !DT_HEADER_RE.test(cleanHdr)) continue;
      const body = extractBlockAfterHeader(lines, i, hMatch ? hMatch[1].length : 0);
      if (body.length >= 6) {
        bestDraft = body;
      }
    }
    if (bestDraft) return { draft: bestDraft, source: 'section' };

    // Fallback: user explicitly asked to draft/polish a DingTalk reply
    if (prevRaw && DT_USER_ASK_RE.test(prevRaw)) {
      let lastQuote = '';
      let lastTextFence = '';
      let curFenceLang = '';
      let curFenceBuf = null;
      let curFenceCloseRe = null;
      for (let i = 0; i < lines.length; i++) {
        const ln = lines[i];
        const tr = ln.trim();
        if (curFenceBuf !== null) {
          if (curFenceCloseRe.test(ln)) {
            if (DT_TEXT_FENCE_LANG_RE.test(curFenceLang)) {
              const joined = curFenceBuf.join('\n').trim();
              if (joined.length >= 10) lastTextFence = joined;
            }
            curFenceBuf = null;
            curFenceCloseRe = null;
            curFenceLang = '';
          } else {
            curFenceBuf.push(ln);
          }
          continue;
        }
        const fOpen = tr.match(/^(`{3,}|~{3,})([^\s`~]*)/);
        if (fOpen) {
          const mark = fOpen[1][0];
          curFenceCloseRe = new RegExp(`^\\s*${mark === '`' ? '`' : '~'}{${fOpen[1].length},}\\s*$`);
          curFenceLang = fOpen[2] || '';
          curFenceBuf = [];
          continue;
        }
        if (/^\s*>/.test(ln)) {
          const qBuf = [];
          while (i < lines.length && (/^\s*>/.test(lines[i]) || (!lines[i].trim() && i + 1 < lines.length && /^\s*>/.test(lines[i + 1])))) {
            qBuf.push(lines[i].replace(/^\s*>\s?/, ''));
            i++;
          }
          i--;
          const qText = qBuf.join('\n').trim();
          if (qText.length >= 10) lastQuote = qText;
        }
      }
      if (lastQuote) return { draft: lastQuote, source: 'user_ask_quote' };
      if (lastTextFence) return { draft: lastTextFence, source: 'user_ask_fence' };
      let fallbackBody = raw;
      const firstLine = lines[0]?.trim() || '';
      if (lines.length >= 2 && firstLine.length <= 42 && /[：:]$/.test(firstLine)) {
        fallbackBody = lines.slice(1).join('\n').trim();
      }
      if (fallbackBody.length >= 6) return { draft: fallbackBody, source: 'user_ask_body' };
    }
    return null;
  }

  function findLinkedDingTalkTaskId(msgs, fromIdx) {
    const tasks = C()?.ui?.snap?.tasks || [];
    if (!Array.isArray(msgs) || !tasks.length) return '';
    const taskMap = new Map(tasks.map(t => [t.id, t]));
    for (let i = Math.min(fromIdx, msgs.length - 1); i >= 0; i--) {
      const refs = msgs[i]?.refs;
      if (!Array.isArray(refs)) continue;
      for (const r of refs) {
        if (r?.kind !== 'task' || !r.id) continue;
        const t = taskMap.get(r.id);
        if (t && (t.source === 'dingtalk_dida' || t.dingTalkAnchor)) {
          return t.id;
        }
      }
    }
    return '';
  }

  function buildMessagesInnerHTML() {
    const msgs = S.detail?.session?.id === S.activeId ? (S.detail.messages || []) : [];
    const isRunning = isRunningForActive();
    const streamingText = (S.detail?.session?.id === S.activeId && S.detail.streamingText) ? String(S.detail.streamingText) : '';
    const streamingEng = (S.detail?.session?.id === S.activeId && S.detail.streamingEngine) ? String(S.detail.streamingEngine) : '';
    const streamingAct = (S.detail?.session?.id === S.activeId && S.detail.streamingActivity) ? String(S.detail.streamingActivity) : '';

    if (msgs.length === 0 && !isRunning) {
      const cards = getStarterCards();
      return `
        <div class="chat-empty-state">
          <div class="chat-empty-logo">${ICONS.spark}</div>
          <div class="chat-empty-title">${esc(getGreetingText())}</div>
          <div class="chat-starter-grid">
            ${cards.map((st, idx) => `
              <button type="button" class="chat-starter-card" data-chat-starter="${idx}">
                <span class="chat-starter-ico">${st.icon}</span>
                <span class="chat-starter-body">
                  <span class="chat-starter-lbl">${esc(st.label)}</span>
                  <span class="chat-starter-sub">${esc(st.sub)}</span>
                </span>
              </button>`).join('')}
          </div>
        </div>`;
    }

    const listHtml = msgs.map((m, idx) => {
      const isUser = m.role === 'user';
      const isLast = idx === msgs.length - 1;
      const isCopied = S.copiedMsgId === m.id;

      if (isUser) {
        const hasRefs = Array.isArray(m.refs) && m.refs.length > 0;
        const refsHtml = hasRefs ? `<div class="chat-msg-refs">${m.refs.map(r =>
          `<button type="button" class="chat-ref-pill is-clickable" data-chat-jump-ref="${esc(r.kind + ':' + r.id)}" title="点击跳转到该${r.kind === 'codereview' ? '代码评审' : '任务'}"><span>${r.kind === 'codereview' ? 'MR' : '任务'} · ${esc(r.label)}</span>${ICONS.arrowUpRight}</button>`).join('')}</div>` : '';
        const attsHtml = buildUserAttachmentsHTML(m.attachments);

        if (S.editingMsgId === m.id) {
          return `
            <div class="chat-msg is-user is-editing" data-chat-msg-id="${esc(m.id)}">
              ${refsHtml}${attsHtml}
              <div class="chat-edit-box">
                <textarea class="chat-edit-ta" data-chat-edit-ta="${esc(m.id)}" rows="1">${esc(S.editingMsgText)}</textarea>
                <div class="chat-edit-acts">
                  <button type="button" class="sb-mini-act" data-chat-edit-cancel="1">取消</button>
                  <button type="button" class="btn primary" data-chat-edit-submit="${esc(m.id)}" style="height:26px;font-size:11.5px;padding:0 12px">保存并重发</button>
                </div>
              </div>
            </div>`;
        }

        const bubbleInner = hasRefs
          ? `<div class="chat-bubble-refs">${m.refs.map(r =>
              `<button type="button" class="chat-bubble-ref-link" data-chat-jump-ref="${esc(r.kind + ':' + r.id)}" title="点击跳转到该${r.kind === 'codereview' ? '代码评审' : '任务'}"><span class="chat-bubble-ref-kind">${r.kind === 'codereview' ? 'MR' : '任务'}</span><span class="chat-bubble-ref-lbl">${esc(r.label)}</span>${ICONS.arrowUpRight}</button>`).join('')}</div><div class="chat-bubble-body">${esc(m.content || '（已发送附件）')}</div>`
          : esc(m.content || '（已发送附件）');

        return `
          <div class="chat-msg is-user" data-chat-msg-id="${esc(m.id)}">
            ${attsHtml}
            <div class="chat-bubble${hasRefs ? ' has-refs' : ''}">${bubbleInner}</div>
            <div class="chat-msg-foot is-user-foot">
              <div class="chat-msg-acts">
                ${m.content ? `<button type="button" class="chat-act-btn${isCopied ? ' is-copied' : ''}" data-chat-copy="${esc(m.id)}" title="复制内容">${isCopied ? ICONS.check : ICONS.copy}<span>${isCopied ? '已复制' : '复制'}</span></button>` : ''}
                ${m.content && !isRunning ? `<button type="button" class="chat-act-btn" data-chat-edit-start="${esc(m.id)}" title="编辑并重新生成后续回复">${ICONS.edit}<span>编辑</span></button>` : ''}
              </div>
            </div>
          </div>`;
      }

      const durTxt = fmtDuration(m.durationMs);
      const metaParts = [m.engine || '', durTxt, m.createdAt ? fmtRelTime(m.createdAt) : ''].filter(Boolean);
      const metaText = metaParts.join(' · ');
      const errText = m.error ? (C()?.humanizeErrorText ? C().humanizeErrorText(m.error) : m.error) : '';
      const prevUser = idx > 0 && msgs[idx - 1]?.role === 'user' ? msgs[idx - 1] : null;
      const hasDtReply = Boolean(!m.error && m.content && extractChatDingTalkReply(m.content, prevUser?.content || ''));
      const bodyInner = m.error
        ? `<div class="chat-err-box"><span>${esc(errText)}</span>${!isRunning ? `<button type="button" class="sb-mini-act" data-chat-regen="${esc(m.id)}">重试</button>` : ''}</div>`
        : renderMdSafe(m.content);

      return `
        <div class="chat-msg is-assistant${isLast ? ' is-latest' : ''}" data-chat-msg-id="${esc(m.id)}">
          <div class="chat-ast-row">
            <div class="chat-ast-avatar" aria-hidden="true">${ICONS.spark}</div>
            <div class="chat-ast-col">
              <div class="chat-bubble">${bodyInner}</div>
              <div class="chat-msg-foot">
                <span class="chat-msg-meta">
                  <span>${esc(metaText)}</span>
                  ${m.stopped ? '<span class="chat-stopped-tag">已停止</span>' : ''}
                </span>
                <div class="chat-msg-acts">
                  ${m.content ? `<button type="button" class="chat-act-btn${isCopied ? ' is-copied' : ''}" data-chat-copy="${esc(m.id)}" title="复制 Markdown 回复">${isCopied ? ICONS.check : ICONS.copy}<span>${isCopied ? '已复制' : '复制'}</span></button>` : ''}
                  ${!isRunning ? `<button type="button" class="chat-act-btn" data-chat-regen="${esc(m.id)}" title="基于当前引擎重新生成">${ICONS.refresh}<span>重新生成</span></button>` : ''}
                  ${m.content ? `<button type="button" class="chat-act-btn" data-chat-to-task="${esc(m.id)}" title="转为本地待办任务">${ICONS.task}<span>转为任务</span></button>` : ''}
                  ${m.content ? `<button type="button" class="chat-act-btn" data-chat-to-auto="${esc(m.id)}" title="转为自动化规则草稿">${ICONS.bolt}<span>转为自动化</span></button>` : ''}
                  ${hasDtReply ? `<button type="button" class="chat-act-btn is-dingtalk" data-chat-dt-reply="${esc(m.id)}" title="打开钉钉回复弹窗并填入已识别的回复文案">${ICONS.dingtalk}<span>钉钉回复</span></button>` : ''}
                </div>
              </div>
            </div>
          </div>
        </div>`;
    }).join('');

    const remoteRun = getActiveRemoteRunInfo();
    const remoteStatusBadge = remoteRun.remoteRunning && remoteRun.activeHostId
      ? (window.StarHelmSync?.renderHostBadgeById?.(remoteRun.activeHostId, C()?.ui?.snap, { compact: true, title: '正在远端主机执行' }) || '')
      : '';
    const runningHtml = isRunning ? `
      <div class="chat-msg is-assistant is-latest is-streaming" data-chat-stream-row="1">
        <div class="chat-ast-row">
          <div class="chat-ast-avatar is-pulsing" aria-hidden="true">${ICONS.spark}</div>
          <div class="chat-ast-col">
            <div class="chat-bubble is-streaming" data-chat-stream-bubble="1" style="${streamingText ? '' : 'display:none'}">${streamingText ? renderMdSafe(streamingText) : ''}</div>
            <div class="chat-thinking" data-chat-stream-status="1">
              <span class="chat-thinking-dots"><i></i><i></i><i></i></span>
              ${remoteStatusBadge}
              <span>${streamingAct ? `${streamingEng ? esc(streamingEng) + ' · ' : ''}${esc(streamingAct)}` : (streamingText ? `${streamingEng ? esc(streamingEng) + ' · ' : ''}正在输出…` : (remoteRun.remoteRunning ? '远端主机正在生成回复…' : `${streamingEng ? esc(streamingEng) + ' ' : ''}正在思考…`))}</span>
            </div>
          </div>
        </div>
      </div>` : '';

    return listHtml + runningHtml;
  }

  function getChatSlashCatalog() {
    const out = [];
    const seen = new Set();
    const push = it => {
      const key = `${it.kind}|${String(it.cmd || '').toLowerCase()}|${String(it.label || '').toLowerCase()}`;
      if (!it.cmd || seen.has(key)) return;
      seen.add(key);
      out.push(it);
    };
    const skills = Array.isArray(C()?.ui?.localSkills) ? C().ui.localSkills : [];
    for (const sk of skills) {
      const cmd = String(sk.cmd || '').trim();
      if (!cmd) continue;
      push({
        kind: 'skill',
        cmd,
        label: cmd,
        desc: String(sk.desc || '本地技能').trim(),
        sub: String(sk.source || '技能').trim(),
        insertText: '',
      });
    }
    const tpls = typeof C()?.getPromptTemplates === 'function' ? C().getPromptTemplates() : [];
    const orderedTpls = [...tpls].sort((a, b) => (b?.pinned ? 1 : 0) - (a?.pinned ? 1 : 0));
    for (const tpl of orderedTpls) {
      const lbl = String(tpl?.label || '').trim();
      const body = String(tpl?.text || '').trim();
      if (!lbl || !body) continue;
      const alias = String(tpl?.slash || '').trim().replace(/^\/+/, '');
      push({
        kind: 'template',
        cmd: '/' + (alias || lbl),
        label: lbl,
        desc: body.replace(/\s*\n+\s*/g, ' · ').slice(0, 72),
        sub: String(tpl?.category || '指令模板').trim(),
        insertText: body,
      });
    }
    return out;
  }

  function buildRefPopoverHTML() {
    if (S.slashPopOpen) {
      return `
        <div class="chat-ref-pop chat-slash-pop" data-chat-slash-pop="1">
          <div class="chat-pop-hd">
            <span>技能与指令模板</span>
          </div>
          ${S.slashItems.length ? S.slashItems.map((it, idx) => `
            <button type="button" class="chat-ref-item${idx === S.slashActiveIdx ? ' active' : ''}" data-chat-pick-slash="${idx}">
              <span class="chat-ref-item-l">
                <span class="chat-ref-kind${it.kind === 'skill' ? ' is-skill' : ' is-tpl'}">${it.kind === 'skill' ? '技能' : '模板'}</span>
                <span class="chat-slash-cmd">${esc(it.cmd)}</span>
                ${it.desc ? `<span class="chat-slash-desc">${esc(it.desc)}</span>` : ''}
              </span>
              ${it.sub ? `<span class="chat-ref-sub">${esc(it.sub)}</span>` : ''}
            </button>`).join('') : `<div style="padding:12px;font-size:12px;color:var(--text-3);text-align:center">未找到匹配的技能或指令模板</div>`}
        </div>`;
    }
    if (!S.refPopOpen) return '';
    return `
      <div class="chat-ref-pop" data-chat-ref-pop="1">
        <div class="chat-pop-hd">
          <span>引用任务或代码评审</span>
        </div>
        ${S.refItems.length ? S.refItems.map((it, idx) => `
          <button type="button" class="chat-ref-item${idx === S.refActiveIdx ? ' active' : ''}" data-chat-pick-ref="${idx}">
            <span class="chat-ref-item-l">
              <span class="chat-ref-kind">${it.kind === 'codereview' ? 'MR' : '任务'}</span>
              <span class="chat-ref-lbl">${esc(it.label)}</span>
            </span>
            ${it.sub ? `<span class="chat-ref-sub">${esc(it.sub)}</span>` : ''}
          </button>`).join('') : `<div style="padding:12px;font-size:12px;color:var(--text-3);text-align:center">未找到匹配的任务或代码评审</div>`}
      </div>`;
  }

  function buildPendingStripHTML(mode) {
    const isDrawer = mode === 'drawer';
    const quickCtxRef = isDrawer ? getActiveContextRefSuggestion() : null;
    const showQuickRef = quickCtxRef && !S.pendingRefs.some(r => r.kind === quickCtxRef.kind && r.id === quickCtxRef.id);
    if (!S.pendingRefs.length && !S.pendingAttachments.length && !showQuickRef) return '';
    return `
      <div class="chat-pending-strip">
        ${showQuickRef ? `<button type="button" class="chat-tool-btn is-ctx-quick" data-chat-add-ctx-ref="1">+ 引用当前${quickCtxRef.kind === 'codereview' ? '评审' : '任务'}：${esc(quickCtxRef.label.slice(0, 22))}</button>` : ''}
        ${S.pendingRefs.map((r, i) => `
          <span class="chat-ref-pill">
            <span>@${r.kind === 'codereview' ? 'MR' : '任务'} ${esc(r.label)}</span>
            <button type="button" data-chat-rm-ref="${i}" title="移除引用">×</button>
          </span>`).join('')}
        ${S.pendingAttachments.map((a, i) => `
          <span class="chat-att-chip">
            ${a.previewUrl ? `<img src="${esc(a.previewUrl)}" alt="" />` : '<span>📎</span>'}
            <span>${esc(a.name)}</span>
            <button type="button" data-chat-rm-att="${i}" title="移除附件">×</button>
          </span>`).join('')}
      </div>`;
  }

  function buildQueueTrayHTML() {
    const queue = getActiveQueuedMessages();
    if (!queue.length) return '';
    const running = isRunningForActive();
    const canDragAny = queue.length > 1;
    return `
      <div class="chat-queue-tray" data-chat-queue-tray="1">
        <div class="chat-qm-hd">
          <span class="chat-qm-hd-l">
            <strong>待发队列 (${queue.length})</strong>
            <span class="chat-qm-hd-sub">${running ? '完成后自动续发' : '按序待发'}${canDragAny ? ' · 拖拽调序' : ''} · 双击编辑</span>
          </span>
          <button type="button" class="chat-qm-clear" data-chat-qm-clear="1" title="清空全部排队消息">清空</button>
        </div>
        <div class="chat-qm-list">
          ${queue.map((qm, idx) => {
            const isEd = S.editingQueuedId === qm.id;
            const canDrag = canDragAny && !isEd;
            const refsCnt = Array.isArray(qm.refs) ? qm.refs.length : 0;
            const attsCnt = Array.isArray(qm.attachments) ? qm.attachments.length : 0;
            return `
              <div class="chat-qm-item${canDrag ? ' is-draggable' : ''}${isEd ? ' is-editing' : ''}" data-chat-qm-item="${esc(qm.id)}"${canDrag ? ' draggable="true"' : ''}>
                ${canDrag ? '<span class="chat-qm-drag" title="按住拖动调整顺序">⋮⋮</span>' : ''}
                <span class="chat-qm-idx">#${idx + 1}</span>
                ${isEd ? `
                  <textarea class="chat-qm-edit-inp" data-chat-qm-edit-inp="${esc(qm.id)}" rows="2" placeholder="输入排队消息内容…">${esc(S.editingQueuedText)}</textarea>
                  <span class="chat-qm-acts">
                    <button type="button" class="chat-qm-btn is-save" data-chat-qm-save="${esc(qm.id)}">保存</button>
                    <button type="button" class="chat-qm-btn is-cancel" data-chat-qm-cancel="1">取消</button>
                  </span>
                ` : `
                  <span class="chat-qm-txt" data-chat-qm-dbl="${esc(qm.id)}" title="双击编辑内容">
                    <span class="chat-qm-txt-body">${esc(qm.content || '（附件消息）')}</span>
                    ${refsCnt > 0 ? `<span class="chat-qm-meta-tag">@${refsCnt}引用</span>` : ''}
                    ${attsCnt > 0 ? `<span class="chat-qm-meta-tag">📎${attsCnt}</span>` : ''}
                  </span>
                  <span class="chat-qm-acts">
                    <button type="button" class="chat-qm-btn is-edit" data-chat-qm-edit="${esc(qm.id)}" title="修改内容">编辑</button>
                    <button type="button" class="chat-qm-btn is-send" data-chat-qm-now="${esc(qm.id)}" title="${running ? '中止当前回复并立即发送此条' : '立即发送此条'}">立即发送</button>
                    <button type="button" class="chat-qm-btn is-del" data-chat-qm-rm="${esc(qm.id)}" title="移除">×</button>
                  </span>
                `}
              </div>`;
          }).join('')}
        </div>
      </div>`;
  }

  function buildSendButtonHTML() {
    const running = isRunningForActive();
    const hasQueue = getActiveQueuedMessages().length > 0;
    const canSend = Boolean(String(S.input || '').trim() || S.pendingAttachments.length > 0);
    const busy = S.queueRpcBusy;
    const stopPending = isStopPendingForActive();
    if (running) {
      if (canSend) {
        return `
          <div class="chat-send-group">
            <button type="button" class="chat-send-btn is-queue" data-chat-queue-send="1" ${busy ? 'disabled' : ''} title="加入待发队列，本轮完成后自动发送 (Enter)">排队</button>
            <button type="button" class="chat-send-btn is-now" data-chat-send-now="1" ${busy ? 'disabled' : ''} title="中止当前回复并立即发送 (Ctrl+Enter)">立即发</button>
            <button type="button" class="chat-send-btn is-stop" data-chat-stop="1" title="停止生成 (Esc)">${ICONS.stop}<span>${stopPending ? '停止中' : '停止'}</span></button>
          </div>`;
      }
      return `<button type="button" class="chat-send-btn is-stop" data-chat-stop="1" title="停止生成 (Esc)">${ICONS.stop}<span>${stopPending ? '停止中' : '停止'}</span></button>`;
    }
    if (hasQueue && canSend) {
      return `
        <div class="chat-send-group">
          <button type="button" class="chat-send-btn is-queue" data-chat-queue-send="1" ${busy ? 'disabled' : ''} title="加入待发队列末尾 (Enter)">排队</button>
          <button type="button" class="chat-send-btn is-ready is-pill" data-chat-send-now="1" ${busy ? 'disabled' : ''} title="立即发送 (Ctrl+Enter)">${ICONS.send}<span>立即发</span></button>
        </div>`;
    }
    return `<button type="button" class="chat-send-btn${canSend && !busy ? ' is-ready' : ''}" data-chat-send="1" ${canSend && !busy ? '' : 'disabled'} title="发送 (Enter)">${ICONS.send}</button>`;
  }

  function buildSessionListInnerHTML() {
    const q = S.search.trim().toLowerCase();
    const filtered = q
      ? S.sessions.filter(s => String(s.title || '').toLowerCase().includes(q) || String(s.lastPreview || '').toLowerCase().includes(q))
      : S.sessions;
    if (!filtered.length) {
      return `<div class="chat-empty-list">${q ? '没有匹配的对话' : '暂无历史对话'}</div>`;
    }

    const bucketOrder = ['置顶', '今天', '昨天', '最近 7 天', '更早'];
    const groups = new Map();
    for (const s of filtered) {
      const b = getSessionTimeBucket(s);
      if (!groups.has(b)) groups.set(b, []);
      groups.get(b).push(s);
    }

    const parts = [];
    for (const bucket of bucketOrder) {
      const items = groups.get(bucket);
      if (!items || !items.length) continue;
      parts.push(`<div class="chat-sess-group-lbl">${esc(bucket)}</div>`);
      for (const s of items) {
        const isAct = s.id === S.activeId;
        const plainPreview = s.lastPreview ? (C()?.stripMdPlain ? C().stripMdPlain(s.lastPreview) : s.lastPreview) : '';
        const isRemoteSessRunning = Boolean(s.remoteRunning || (s.activeHostId && isNonLocalHostId(s.activeHostId)));
        const hasRemoteTarget = Boolean(s.targetHostId && isNonLocalHostId(s.targetHostId));
        const sessRemoteBadge = isRemoteSessRunning && s.activeHostId
          ? (window.StarHelmSync?.renderHostBadgeById?.(s.activeHostId, C()?.ui?.snap, { compact: true }) || '')
          : (hasRemoteTarget
            ? (window.StarHelmSync?.renderHostBadgeById?.(s.targetHostId, C()?.ui?.snap, { compact: true, prefix: '→ ', kind: 'target' }) || '')
            : '');
        const repoLabel = s.repoPath ? s.repoPath.split(/[\\/]/).pop() : '';
        const queueCnt = (s.queuedMessages || []).length;
        const subText = plainPreview || (repoLabel || (s.includeWorkspaceCtx ? '含工作概览' : '纯对话'));
        const metaChips = [
          repoLabel && plainPreview ? `<span class="chat-sess-tag">${esc(repoLabel)}</span>` : '',
          queueCnt ? `<span class="chat-sess-tag is-queue">队列 ${queueCnt}</span>` : '',
        ].filter(Boolean).join('');
        parts.push(`
          <div class="chat-sess-card${isAct ? ' active' : ''}" data-chat-select="${esc(s.id)}">
            <div class="chat-sess-top">
              <span class="chat-sess-title" title="${esc(s.title || '新对话')}">
                ${(s.running || isRemoteSessRunning) ? '<i class="s-dot run pulse"></i>' : (s.pinned ? `<span class="chat-pin-ico">${ICONS.star}</span>` : '')}
                <span class="chat-sess-title-txt">${esc(s.title || '新对话')}</span>
                ${sessRemoteBadge}
              </span>
              <span class="chat-sess-right">
                <span class="chat-sess-time">${esc(fmtRelTime(s.updatedAt))}</span>
                <span class="chat-sess-acts">
                  <button type="button" class="chat-sess-act" data-chat-pin="${esc(s.id)}" title="${s.pinned ? '取消置顶' : '置顶'}">${s.pinned ? '★' : '☆'}</button>
                  <button type="button" class="chat-sess-act" data-chat-rename="${esc(s.id)}" title="重命名">✎</button>
                  <button type="button" class="chat-sess-act is-danger" data-chat-del="${esc(s.id)}" title="删除">✕</button>
                </span>
              </span>
            </div>
            <div class="chat-sess-sub">
              <span class="chat-sess-preview">${esc(subText)}</span>
              ${metaChips}
            </div>
          </div>`);
      }
    }
    return parts.join('');
  }

  function buildThreadShellHTML(mode, prebuiltMsgsHtml) {
    const msgsHtml = typeof prebuiltMsgsHtml === 'string' ? prebuiltMsgsHtml : buildMessagesInnerHTML();
    return `
      <div class="chat-main-col" data-chat-surface="${mode}">
        <div class="chat-main-hd" data-chat-hd-slot="1">
          ${buildHeaderInnerHTML(mode)}
        </div>
        <div class="chat-messages-wrap">
          <div class="chat-messages" data-chat-scroll="${mode}">
            ${msgsHtml}
          </div>
          <button type="button" class="chat-scroll-bottom-btn" data-chat-scroll-bottom="${mode}" title="回到底部" aria-label="回到底部">${ICONS.down}</button>
        </div>
        <div class="chat-composer-wrap">
          <div class="chat-composer-inner">
            <div data-chat-ref-slot="1">${buildRefPopoverHTML()}</div>
            <div data-chat-queue-slot="1">${buildQueueTrayHTML()}</div>
            <div data-chat-pending-slot="1">${buildPendingStripHTML(mode)}</div>
            <div class="chat-input-box">
              <div class="chat-drop-hint">松开鼠标添加到当前对话</div>
              <textarea class="chat-textarea" data-chat-input="${mode}" rows="2" placeholder="输入问题、/ 选技能、@ 引用任务或粘贴截图…">${esc(S.input)}</textarea>
              <div class="chat-composer-bar">
                <div class="chat-composer-tools">
                  <button type="button" class="chat-tool-btn" data-chat-open-slash="1" title="插入本地技能或指令模板 (/)">${ICONS.slash}<span>技能</span></button>
                  <button type="button" class="chat-tool-btn" data-chat-open-ref="1" title="引用任务或代码评审 (@)">${ICONS.at}<span>引用</span></button>
                  <button type="button" class="chat-tool-btn" data-chat-pick-file="1" title="添加图片或文件附件">${ICONS.clip}<span>附件</span></button>
                  <input type="file" data-chat-file-input="1" multiple style="display:none" />
                </div>
                <div class="chat-composer-right">
                  <div class="chat-composer-ctx" data-chat-ctx-slot="1">
                    ${buildCapsulesHTML(currentSessionMeta())}
                  </div>
                  <span class="chat-composer-sep" aria-hidden="true"></span>
                  <span class="chat-shortcut-hint"${isRunningForActive() || getActiveQueuedMessages().length > 0 ? '' : ' hidden'}>${isRunningForActive() ? 'Enter 排队 · Esc 停止' : (getActiveQueuedMessages().length > 0 ? 'Enter 排队 · Ctrl+Enter 立即发' : '')}</span>
                  <div data-chat-send-slot="1">
                    ${buildSendButtonHTML()}
                  </div>
                </div>
              </div>
            </div>
          </div>
        </div>
      </div>`;
  }

  function syncScrollBottomBtn(ms) {
    if (!ms) return;
    const mode = ms.dataset.chatScroll;
    const btn = ms.parentElement?.querySelector(`[data-chat-scroll-bottom="${mode}"]`);
    if (!btn) return;
    const distFromBottom = ms.scrollHeight - ms.scrollTop - ms.clientHeight;
    btn.classList.toggle('visible', distFromBottom > 120);
  }

  function updateSessionListInPlace() {
    const studio = C()?.ui?.activePanel === 'chat' ? document.getElementById('chatStudio') : null;
    if (studio) {
      const h3 = studio.querySelector('.chat-list-hd h3');
      if (h3) h3.textContent = `对话 (${S.sessions.length})`;
      const clr = studio.querySelector('[data-chat-clear-search]');
      if (clr) clr.style.display = S.search ? '' : 'none';
      const ls = studio.querySelector('.chat-session-list');
      if (ls) {
        const html = buildSessionListInnerHTML();
        const sig = `${html.length}|${html}`;
        if (ls.dataset.chatListSig !== sig) {
          const prevScroll = ls.scrollTop;
          ls.innerHTML = html;
          ls.dataset.chatListSig = sig;
          if (prevScroll > 0) ls.scrollTop = prevScroll;
        }
      }
    }
    if (S.drawerOpen) {
      const sel = document.querySelector('#chatDrawerLayer [data-chat-drawer-sess]');
      if (sel && document.activeElement !== sel) {
        const optHtml = `<option value="">✦ 新对话</option>${S.sessions.map(s => `<option value="${esc(s.id)}"${s.id === S.activeId ? ' selected' : ''}>${s.pinned ? '★ ' : ''}${esc(s.title || '新对话')}</option>`).join('')}`;
        const optSig = `${S.activeId}|${optHtml.length}|${optHtml}`;
        if (sel.dataset.chatSelSig !== optSig) {
          sel.innerHTML = optHtml;
          sel.dataset.chatSelSig = optSig;
        }
      }
    }
  }

  function updateHeaderInPlace() {
    const sess = currentSessionMeta();
    const ctxHtml = buildCapsulesHTML(sess);
    const ctxSig = `${ctxHtml.length}|${ctxHtml}`;
    for (const { root, mode } of getVisibleSurfaces()) {
      const hd = root.querySelector('[data-chat-hd-slot]');
      if (hd) {
        const keepHd = document.activeElement && hd.contains(document.activeElement)
          && ((S.renamingId && document.activeElement.matches('[data-chat-rename-input]')) || document.activeElement.tagName === 'SELECT');
        if (!keepHd) {
          const hdHtml = buildHeaderInnerHTML(mode);
          const hdSig = `${hdHtml.length}|${hdHtml}`;
          if (hd.dataset.chatHdSig !== hdSig) {
            hd.innerHTML = hdHtml;
            hd.dataset.chatHdSig = hdSig;
          }
        }
      }
      const ctxSlot = root.querySelector('[data-chat-ctx-slot]');
      if (ctxSlot) {
        const keepCtx = document.activeElement && ctxSlot.contains(document.activeElement) && document.activeElement.tagName === 'SELECT';
        if (!keepCtx && ctxSlot.dataset.chatCtxSig !== ctxSig) {
          ctxSlot.innerHTML = ctxHtml;
          ctxSlot.dataset.chatCtxSig = ctxSig;
        }
      }
    }
  }

  function visualTextUnits(str) {
    let n = 0;
    const s = String(str || '').trim();
    for (let i = 0; i < s.length; i++) {
      n += s.charCodeAt(i) > 255 ? 2 : 1;
    }
    return n;
  }

  function fitChatTables(container) {
    if (!container) return;
    container.querySelectorAll('table.md-table').forEach(tbl => {
      const rows = Array.from(tbl.querySelectorAll('tr'));
      if (!rows.length) return;
      const colMax = [];
      for (const tr of rows) {
        const cells = Array.from(tr.children);
        cells.forEach((cell, ci) => {
          const u = visualTextUnits(cell.textContent || '');
          if (u > (colMax[ci] || 0)) colMax[ci] = u;
        });
      }
      const hasWideCol = colMax.some(u => u > 34);
      const wrap = tbl.closest('.md-table-wrap');
      if (!hasWideCol) {
        tbl.classList.add('is-compact-table');
        if (wrap) wrap.classList.add('is-compact-wrap');
        return;
      }
      tbl.classList.remove('is-compact-table');
      if (wrap) wrap.classList.remove('is-compact-wrap');
      for (const tr of rows) {
        const cells = Array.from(tr.children);
        cells.forEach((cell, ci) => {
          cell.classList.toggle('is-col-tight', (colMax[ci] || 0) <= 30);
        });
      }
    });
  }

  let _streamRaf = 0;
  let _streamTimer = 0;
  let _streamPending = null;
  let _lastStreamPaintAt = 0;

  function cancelPendingStreamPaint() {
    if (_streamRaf) { cancelAnimationFrame(_streamRaf); _streamRaf = 0; }
    if (_streamTimer) { clearTimeout(_streamTimer); _streamTimer = 0; }
    _streamPending = null;
  }

  function splitFinalizedMarkdownBlocks(src) {
    const text = String(src || '').replace(/\r\n/g, '\n');
    const lines = text.split('\n');
    const finalizedBlocks = [];
    let buf = [];
    let fenceChar = '';
    let fenceLen = 0;
    for (let i = 0; i < lines.length; i++) {
      const ln = lines[i];
      const tr = ln.trim();
      if (!fenceChar) {
        const fm = tr.match(/^(`{3,}|~{3,})/);
        if (fm) {
          fenceChar = fm[1][0];
          fenceLen = fm[1].length;
          buf.push(ln);
          continue;
        }
        if (tr === '') {
          if (buf.length > 0 && i < lines.length - 1) {
            finalizedBlocks.push(buf.join('\n'));
            buf = [];
          }
          continue;
        }
        buf.push(ln);
      } else {
        buf.push(ln);
        const closeRe = fenceChar === '`' ? new RegExp(`^\`{${fenceLen},}\\s*$`) : new RegExp(`^~{${fenceLen},}\\s*$`);
        if (closeRe.test(tr)) {
          fenceChar = '';
          fenceLen = 0;
        }
      }
    }
    return { finalizedBlocks, tail: buf.join('\n') };
  }

  function updateMessagesInPlace() {
    cancelPendingStreamPaint();
    const html = buildMessagesInnerHTML();
    const msgSig = `${html.length}|${html}`;
    let consumedScroll = false;
    for (const { root, mode } of getVisibleSurfaces()) {
      const ms = root.querySelector(`[data-chat-scroll="${mode}"]`);
      if (!ms) continue;
      if (ms.dataset.chatMsgsSig === msgSig) {
        if (S.pendingScrollBottom) {
          ms.scrollTop = ms.scrollHeight;
          syncScrollBottomBtn(ms);
          consumedScroll = true;
        }
        continue;
      }
      const prevScroll = ms.scrollTop;
      const wasNearBottom = (ms.scrollHeight - ms.scrollTop - ms.clientHeight) < 72;
      ms.innerHTML = html;
      ms.dataset.chatMsgsSig = msgSig;
      if (S.pendingScrollBottom || wasNearBottom) {
        ms.scrollTop = ms.scrollHeight;
        consumedScroll = true;
      } else if (prevScroll > 0) {
        ms.scrollTop = prevScroll;
      }
      syncScrollBottomBtn(ms);
      fitChatTables(ms);
      C()?.hydrateInlineImages?.(ms);
    }
    if (consumedScroll) S.pendingScrollBottom = false;
  }

  function updateStreamBubbleInPlace(text, engine, activity) {
    let anyUpdated = false;
    const raw = String(text || '');
    const act = String(activity || '');
    const split = raw ? splitFinalizedMarkdownBlocks(raw) : null;
    for (const { root, mode } of getVisibleSurfaces()) {
      const ms = root.querySelector(`[data-chat-scroll="${mode}"]`);
      if (!ms) continue;
      const row = ms.querySelector('[data-chat-stream-row]');
      if (!row) continue;
      const wasNearBottom = (ms.scrollHeight - ms.scrollTop - ms.clientHeight) < 88;
      const bubble = row.querySelector('[data-chat-stream-bubble]');
      const status = row.querySelector('[data-chat-stream-status] span:last-child');
      if (bubble && raw && split) {
        bubble.style.display = '';
        bubble.classList.add('is-streaming');
        const { finalizedBlocks, tail } = split;
        let prevBlocks = Array.isArray(bubble._streamBlocks) ? bubble._streamBlocks : null;
        let tailEl = bubble._streamTailEl && bubble.contains(bubble._streamTailEl) ? bubble._streamTailEl : null;
        let compatible = Boolean(prevBlocks && tailEl && finalizedBlocks.length >= prevBlocks.length);
        if (compatible) {
          for (let i = 0; i < prevBlocks.length; i++) {
            if (prevBlocks[i] !== finalizedBlocks[i]) { compatible = false; break; }
          }
        }
        if (!compatible) {
          bubble.innerHTML = '';
          prevBlocks = [];
          tailEl = document.createElement('div');
          tailEl.className = 'chat-md-tail';
          bubble.appendChild(tailEl);
          bubble._streamBlocks = prevBlocks;
          bubble._streamTailEl = tailEl;
        }
        if (finalizedBlocks.length > prevBlocks.length) {
          const frag = document.createDocumentFragment();
          for (let i = prevBlocks.length; i < finalizedBlocks.length; i++) {
            const blkDiv = document.createElement('div');
            blkDiv.className = 'chat-md-blk';
            blkDiv.innerHTML = renderMdSafe(finalizedBlocks[i]);
            frag.appendChild(blkDiv);
            prevBlocks.push(finalizedBlocks[i]);
          }
          bubble.insertBefore(frag, tailEl);
          fitChatTables(bubble);
        }
        if (tailEl._lastRaw !== tail) {
          tailEl._lastRaw = tail;
          tailEl.innerHTML = tail ? renderMdSafe(tail) : '';
          fitChatTables(tailEl);
        }
      }
      if (status) {
        const nextStatus = act
          ? `${engine ? engine + ' · ' : ''}${act}`
          : (raw
            ? `${engine ? engine + ' · ' : ''}正在输出…`
            : `${engine ? engine + ' ' : ''}正在思考…`);
        if (status.textContent !== nextStatus) status.textContent = nextStatus;
      }
      if (wasNearBottom) ms.scrollTop = ms.scrollHeight;
      syncScrollBottomBtn(ms);
      anyUpdated = true;
    }
    return anyUpdated;
  }

  function updateQueueTrayInPlace(force) {
    const html = buildQueueTrayHTML();
    for (const { root } of getVisibleSurfaces()) {
      const slot = root.querySelector('[data-chat-queue-slot]');
      if (!slot) continue;
      if (!force && S.editingQueuedId && document.activeElement && slot.contains(document.activeElement) && document.activeElement.matches('[data-chat-qm-edit-inp]')) {
        continue;
      }
      slot.innerHTML = html;
    }
  }

  function updatePendingStripInPlace() {
    for (const { root, mode } of getVisibleSurfaces()) {
      const slot = root.querySelector('[data-chat-pending-slot]');
      if (slot) slot.innerHTML = buildPendingStripHTML(mode);
    }
    updateSendButtonInPlace();
  }

  function updateRefPopoverInPlace() {
    const html = buildRefPopoverHTML();
    for (const { root } of getVisibleSurfaces()) {
      const slot = root.querySelector('[data-chat-ref-slot]');
      if (slot) {
        slot.innerHTML = html;
        const activeIt = slot.querySelector('.chat-ref-item.active');
        if (activeIt) activeIt.scrollIntoView({ block: 'nearest' });
      }
    }
  }

  function updateSendButtonInPlace() {
    const running = isRunningForActive();
    const hasQueue = getActiveQueuedMessages().length > 0;
    const canSend = Boolean(String(S.input || '').trim() || S.pendingAttachments.length > 0);
    const stopPending = isStopPendingForActive();
    const sig = `${running ? 1 : 0}|${hasQueue ? 1 : 0}|${canSend ? 1 : 0}|${S.queueRpcBusy ? 1 : 0}|${stopPending ? 1 : 0}`;
    let html = null;
    let hintText = null;
    for (const { root } of getVisibleSurfaces()) {
      const slot = root.querySelector('[data-chat-send-slot]');
      if (slot && slot.dataset.chatSendSig === sig) continue;
      if (html === null) {
        html = buildSendButtonHTML();
        hintText = running
          ? 'Enter 排队 · Esc 停止'
          : (hasQueue ? 'Enter 排队 · Ctrl+Enter 立即发' : '');
      }
      if (slot) {
        slot.innerHTML = html;
        slot.dataset.chatSendSig = sig;
      }
      const hint = root.querySelector('.chat-shortcut-hint');
      if (hint) {
        if (hint.textContent !== hintText) hint.textContent = hintText;
        hint.hidden = !hintText;
      }
    }
  }

  function updateAllRegions() {
    updateSessionListInPlace();
    updateHeaderInPlace();
    updateMessagesInPlace();
    updateQueueTrayInPlace(false);
    updatePendingStripInPlace();
    updateRefPopoverInPlace();
    updateSendButtonInPlace();
  }

  function bindScrollListener(ms) {
    if (!ms || ms.dataset.chatScrollBound) return;
    ms.dataset.chatScrollBound = '1';
    ms.addEventListener('scroll', () => syncScrollBottomBtn(ms), { passive: true });
  }

  function renderPanel(stage, isIncremental) {
    init();
    if (!stage) return;
    if (isIncremental && stage.querySelector('#chatStudio')) {
      return;
    }
    if (!S.loaded) {
      void loadSessions(true);
    }
    if (!stage.querySelector('#chatStudio')) {
      const listHtml = buildSessionListInnerHTML();
      const msgHtml = buildMessagesInnerHTML();
      stage.innerHTML = `
        <div class="chat-studio" id="chatStudio">
          <aside class="chat-list-col">
            <div class="chat-list-hd">
              <h3>对话 (${S.sessions.length})</h3>
              <button type="button" class="chat-new-btn" data-chat-new="1">+ 新建</button>
            </div>
            <div class="chat-search-wrap">
              <input type="text" class="native-input" data-chat-search="1" value="${esc(S.search)}" placeholder="搜索对话…" />
              <button type="button" class="chat-search-clear" data-chat-clear-search="1" title="清空搜索" style="${S.search ? '' : 'display:none'}">×</button>
            </div>
            <div class="chat-session-list">
              ${listHtml}
            </div>
          </aside>
          ${buildThreadShellHTML('page', msgHtml)}
        </div>`;
      const ls = stage.querySelector('.chat-session-list');
      if (ls) ls.dataset.chatListSig = `${listHtml.length}|${listHtml}`;
      const ms = stage.querySelector('[data-chat-scroll="page"]');
      if (ms) {
        ms.dataset.chatMsgsSig = `${msgHtml.length}|${msgHtml}`;
        bindScrollListener(ms);
        ms.scrollTop = ms.scrollHeight;
        syncScrollBottomBtn(ms);
        fitChatTables(ms);
        C()?.hydrateInlineImages?.(ms);
      }
      return;
    }
    syncTextareaValue(S.input);
    updateAllRegions();
  }

  function clampDrawerWidth(w) {
    const vw = window.innerWidth || 1280;
    const maxW = Math.max(DRAWER_MIN_WIDTH, Math.min(DRAWER_MAX_WIDTH, Math.floor(vw * 0.88)));
    const n = Number(w);
    if (!Number.isFinite(n) || n <= 0) return Math.min(DRAWER_DEFAULT_WIDTH, maxW);
    return Math.max(DRAWER_MIN_WIDTH, Math.min(maxW, Math.round(n)));
  }

  function loadSavedDrawerWidth() {
    try {
      const raw = localStorage.getItem(DRAWER_WIDTH_KEY);
      if (raw) {
        const n = Number(raw);
        if (Number.isFinite(n) && n >= DRAWER_MIN_WIDTH) return n;
      }
    } catch {}
    return DRAWER_DEFAULT_WIDTH;
  }

  function applyDrawerWidth(w, persist) {
    const clamped = clampDrawerWidth(w);
    S.drawerWidth = clamped;
    const panel = document.querySelector('#chatDrawerLayer .chat-drawer-panel');
    if (panel) panel.style.width = `${clamped}px`;
    if (persist) {
      try { localStorage.setItem(DRAWER_WIDTH_KEY, String(clamped)); } catch {}
    }
    return clamped;
  }

  function bindDrawerResizer(panel) {
    if (!panel || panel.dataset.chatResizeBound) return;
    const handle = panel.querySelector('[data-chat-drawer-resize]');
    if (!handle) return;
    panel.dataset.chatResizeBound = '1';

    handle.addEventListener('dblclick', e => {
      e.preventDefault();
      e.stopPropagation();
      applyDrawerWidth(DRAWER_DEFAULT_WIDTH, true);
    });

    handle.addEventListener('mousedown', e => {
      if (e.button !== 0) return;
      e.preventDefault();
      e.stopPropagation();
      const startX = e.clientX;
      const startW = panel.getBoundingClientRect().width || S.drawerWidth || DRAWER_DEFAULT_WIDTH;
      let latestW = startW;
      let rafId = 0;

      panel.classList.add('is-resizing');
      document.body.classList.add('chat-drawer-resizing');

      const paint = () => {
        rafId = 0;
        panel.style.width = `${latestW}px`;
      };

      const onMove = ev => {
        latestW = clampDrawerWidth(startW + (startX - ev.clientX));
        if (!rafId) rafId = requestAnimationFrame(paint);
      };

      const finish = () => {
        window.removeEventListener('mousemove', onMove);
        window.removeEventListener('mouseup', finish);
        window.removeEventListener('blur', finish);
        if (rafId) {
          cancelAnimationFrame(rafId);
          rafId = 0;
        }
        panel.classList.remove('is-resizing');
        document.body.classList.remove('chat-drawer-resizing');
        applyDrawerWidth(latestW, true);
        _drawerJustResizedAt = Date.now();
      };

      window.addEventListener('mousemove', onMove);
      window.addEventListener('mouseup', finish);
      window.addEventListener('blur', finish);
    });
  }

  function ensureDrawerMounted() {
    const layer = document.getElementById('chatDrawerLayer');
    if (!layer) return null;
    if (!layer.querySelector('.chat-drawer-panel')) {
      layer.innerHTML = `
        <div class="chat-drawer-scrim" data-chat-close-drawer="1"></div>
        <div class="chat-drawer-panel" role="dialog" aria-label="星舵助手侧边对话">
          <div class="chat-drawer-resizer" data-chat-drawer-resize="1" title="拖拽调整侧边栏宽度（双击恢复默认）"></div>
          ${buildThreadShellHTML('drawer')}
        </div>`;
      const panel = layer.querySelector('.chat-drawer-panel');
      bindScrollListener(layer.querySelector('[data-chat-scroll="drawer"]'));
      bindDrawerResizer(panel);
      applyDrawerWidth(S.drawerWidth || loadSavedDrawerWidth(), false);
    }
    return layer;
  }

  function syncDrawerTriggerState() {
    const btn = document.getElementById('btnChatDrawer');
    if (btn) btn.classList.toggle('active', S.drawerOpen);
  }

  async function openDrawer() {
    init();
    if (C()?.ui?.activePanel === 'chat') {
      focusActiveTextarea();
      return;
    }
    const layer = ensureDrawerMounted();
    if (!layer) return;
    applyDrawerWidth(S.drawerWidth || loadSavedDrawerWidth(), false);
    S.drawerOpen = true;
    syncDrawerTriggerState();
    layer.setAttribute('aria-hidden', 'false');
    S.pendingScrollBottom = true;
    updateAllRegions();
    syncTextareaValue(S.input);
    requestAnimationFrame(() => {
      if (S.drawerOpen) layer.classList.add('open');
    });
    if (!S.loaded) {
      await loadSessions(true);
    } else if (S.activeId && (!S.detail || S.detail.session?.id !== S.activeId)) {
      await loadSessionDetail(S.activeId, true);
    }
    setTimeout(() => focusActiveTextarea(), 60);
  }

  function closeDrawer() {
    if (!S.drawerOpen) return;
    S.refPopOpen = false;
    S.slashPopOpen = false;
    updateRefPopoverInPlace();
    S.drawerOpen = false;
    syncDrawerTriggerState();
    syncRemoteChatPolling();
    const layer = document.getElementById('chatDrawerLayer');
    if (layer) {
      layer.classList.remove('open');
      layer.setAttribute('aria-hidden', 'true');
    }
  }

  function toggleDrawer() {
    if (S.drawerOpen) closeDrawer();
    else void openDrawer();
  }

  async function updateActiveSessionPatch(patch) {
    if (!S.activeId) {
      if (patch.stationId !== undefined) S.draftStationId = patch.stationId;
      if (patch.repoPath !== undefined) S.draftRepoPath = patch.repoPath;
      if (patch.repoCanonicalId !== undefined) S.draftRepoCanonicalId = patch.repoCanonicalId;
      if (patch.targetHostId !== undefined) S.draftTargetHostId = patch.targetHostId;
      if (patch.includeWorkspaceCtx !== undefined) S.draftIncludeCtx = Boolean(patch.includeWorkspaceCtx);
      updateHeaderInPlace();
      return;
    }
    try {
      const updated = await C().callBackend('updateChatSession', { id: S.activeId, ...patch });
      if (updated?.id) {
        S.sessionsReqSeq++;
        S.sessions = sortSessions(S.sessions.map(s => (s.id === updated.id ? { ...s, ...updated } : s)));
        if (S.detail?.session?.id === updated.id) S.detail.session = { ...S.detail.session, ...updated };
      }
      updateHeaderInPlace();
      updateSessionListInPlace();
    } catch (err) {
      C()?.toast?.('更新会话配置失败：' + (err?.message || err), 'warn');
    }
  }

  async function commitRename(id, rawTitle) {
    if (!id || !S.renamingId || S.renamingId !== id) return;
    S.renamingId = '';
    const title = String(rawTitle || '').trim();
    if (!title) {
      updateHeaderInPlace();
      return;
    }
    try {
      const updated = await C().callBackend('updateChatSession', { id, title });
      if (updated?.id) {
        S.sessionsReqSeq++;
        S.sessions = sortSessions(S.sessions.map(s => (s.id === updated.id ? { ...s, ...updated } : s)));
        if (S.detail?.session?.id === updated.id) S.detail.session = { ...S.detail.session, ...updated };
      }
      updateHeaderInPlace();
      updateSessionListInPlace();
    } catch (err) {
      C()?.toast?.('重命名失败：' + (err?.message || err), 'warn');
      updateHeaderInPlace();
    }
  }

  async function sendCurrentMessage(queueMode) {
    const text = String(S.input || '').trim();
    if (!text && S.pendingAttachments.length === 0) return;
    if (S.queueRpcBusy) return;

    const running = isRunningForActive();
    const hasQueue = getActiveQueuedMessages().length > 0;
    const resolvedMode = queueMode === 'queue' || queueMode === 'now'
      ? queueMode
      : ((running || hasQueue) ? 'queue' : 'now');
    const isQueueIntent = resolvedMode === 'queue' && (running || hasQueue);

    const sess = currentSessionMeta();
    const targetInfo = resolveEffectiveTargetHost(sess);
    if (targetInfo.isRemote && !targetInfo.reachable) {
      C()?.toast?.(`主机「${targetInfo.hostName}」当前${targetInfo.online ? '未开启直连' : '离线'}，无法发送消息，请切换主机或待其上线`, 'warn');
      return;
    }
    const targetSessionId = S.activeId || '';
    const targetKey = targetSessionId || '__draft__';
    if (!isQueueIntent && S.sendingSessionId === targetKey) return;

    const prevRefs = [...S.pendingRefs];
    const prevAtts = [...S.pendingAttachments];
    const attsPayload = prevAtts.map(a => ({ name: a.name, mimeType: a.mimeType, dataBase64: a.dataBase64 }));

    S.queueRpcBusy = true;
    if (!isQueueIntent) {
      S.sendingSessionId = targetKey;
      if (S.stopPendingSessionId === targetKey) S.stopPendingSessionId = '';
      S.editingMsgId = '';
      S.pendingScrollBottom = true;
    }
    S.pendingRefs = [];
    S.pendingAttachments = [];
    S.refPopOpen = false;
    S.slashPopOpen = false;
    syncTextareaValue('');
    updatePendingStripInPlace();
    updateRefPopoverInPlace();
    if (!isQueueIntent) updateMessagesInPlace();
    updateSendButtonInPlace();

    try {
      const res = await C().callBackend('sendChatMessage', {
        sessionId: targetSessionId,
        content: text,
        attachments: attsPayload,
        refs: prevRefs,
        stationId: sess.stationId || '',
        repoPath: targetInfo.isRemote ? '' : (sess.repoPath || ''),
        repoCanonicalId: sess.repoCanonicalId || '',
        targetHostId: targetInfo.isRemote ? targetInfo.hostId : '',
        includeWorkspaceCtx: sess.includeWorkspaceCtx !== false,
        queueMode: resolvedMode,
      });
      revokeAttachments(prevAtts);
      const nextSid = res?.session?.id || '';
      const wantStop = Boolean(
        S.stopPendingSessionId
        && (S.stopPendingSessionId === targetKey || (nextSid && S.stopPendingSessionId === nextSid))
      );
      S.queueRpcBusy = false;
      if (!isQueueIntent) {
        if (S.sendingSessionId === targetKey || (nextSid && S.sendingSessionId === nextSid)) {
          S.sendingSessionId = '';
        }
        if (wantStop) {
          S.stopPendingSessionId = '';
        }
      }

      if (res?.queued && res?.session?.id) {
        const nextSess = res.session;
        S.sessionsReqSeq++;
        S.sessions = sortSessions(S.sessions.some(s => s.id === nextSess.id)
          ? S.sessions.map(s => (s.id === nextSess.id ? { ...s, ...nextSess } : s))
          : [nextSess, ...S.sessions]);
        if (S.activeId === nextSess.id && S.detail?.session?.id === nextSess.id) {
          S.detail.session = { ...S.detail.session, ...nextSess };
        }
        updateSessionListInPlace();
        updateQueueTrayInPlace(false);
        updateSendButtonInPlace();
        return;
      }

      if (res?.session?.id) {
        const isRemoteAct = Boolean(res.session.remoteRunning || (res.session.activeHostId && isNonLocalHostId(res.session.activeHostId)) || targetInfo.isRemote);
        const activeHostId = String(res.session.activeHostId || res.remoteHostId || (isRemoteAct ? targetInfo.hostId : '')).trim();
        const newSess = {
          ...res.session,
          running: !wantStop,
          remoteRunning: !wantStop && isRemoteAct,
          activeHostId: !wantStop ? activeHostId : '',
        };
        S.sessionsReqSeq++;
        const exists = S.sessions.some(s => s.id === newSess.id);
        S.sessions = sortSessions(exists
          ? S.sessions.map(s => (s.id === newSess.id ? { ...s, ...newSess } : s))
          : [newSess, ...S.sessions]);

        if ((S.activeId || '__draft__') === targetKey || S.activeId === newSess.id) {
          S.activeId = newSess.id;
          const prevMsgs = (S.detail?.session?.id === newSess.id && Array.isArray(S.detail.messages)) ? S.detail.messages : [];
          const nextMsgs = res.userMessage && !prevMsgs.some(m => m.id === res.userMessage.id)
            ? [...prevMsgs, res.userMessage]
            : prevMsgs;
          S.detail = {
            session: newSess,
            messages: nextMsgs,
            running: !wantStop,
            remoteRunning: !wantStop && isRemoteAct,
            activeHostId: !wantStop ? activeHostId : '',
            streamingText: '',
            streamingEngine: '',
          };
          S.pendingScrollBottom = true;
        }
        updateAllRegions();
        syncRemoteChatPolling();
        if (wantStop) {
          C().callBackend('stopChatTurn', { sessionId: newSess.id }).catch(() => {});
        }
      } else {
        updateAllRegions();
      }
    } catch (err) {
      S.queueRpcBusy = false;
      if (!isQueueIntent) {
        if (S.sendingSessionId === targetKey) S.sendingSessionId = '';
        if (S.stopPendingSessionId === targetKey) S.stopPendingSessionId = '';
      }
      if (text) S.draftBySession[targetKey] = text;
      if (getDraftKey(S.activeId) === targetKey) {
        S.pendingRefs = prevRefs;
        S.pendingAttachments = prevAtts;
        syncTextareaValue(text);
      } else {
        revokeAttachments(prevAtts);
      }
      updatePendingStripInPlace();
      if (!isQueueIntent) updateMessagesInPlace();
      updateSendButtonInPlace();
      C()?.toast?.((isQueueIntent ? '加入队列失败：' : '发送失败：') + (err?.message || err), 'warn');
    }
  }

  function applyUpdatedQueuedSession(updatedSess) {
    if (!updatedSess?.id) return;
    S.sessionsReqSeq++;
    S.sessions = sortSessions(S.sessions.map(s => (s.id === updatedSess.id ? { ...s, ...updatedSess } : s)));
    if (S.detail?.session?.id === updatedSess.id) {
      S.detail.session = { ...S.detail.session, ...updatedSess };
    }
    updateSessionListInPlace();
    updateQueueTrayInPlace(true);
    updateSendButtonInPlace();
  }

  function startEditQueuedMessage(qid) {
    const qm = getActiveQueuedMessages().find(m => m.id === qid);
    if (!qm) return;
    S.editingQueuedId = qid;
    S.editingQueuedText = qm.content || '';
    updateQueueTrayInPlace(true);
    setTimeout(() => {
      const ta = document.querySelector(`${S.drawerOpen ? '#chatDrawerLayer' : '#chatStudio'} [data-chat-qm-edit-inp="${CSS.escape(qid)}"]`);
      if (ta) {
        ta.focus();
        ta.setSelectionRange(ta.value.length, ta.value.length);
      }
    }, 15);
  }

  async function commitEditQueuedMessage(qid, nextText) {
    const clean = String(nextText || '').trim();
    if (!clean) {
      C()?.toast?.('排队内容不能为空', 'warn');
      return;
    }
    if (!S.activeId) return;
    S.editingQueuedId = '';
    S.editingQueuedText = '';
    try {
      const updated = await C().callBackend('updateChatQueuedMessage', {
        sessionId: S.activeId,
        queuedId: qid,
        content: clean,
      });
      applyUpdatedQueuedSession(updated);
    } catch (err) {
      C()?.toast?.('修改排队内容失败：' + (err?.message || err), 'warn');
      updateQueueTrayInPlace(true);
    }
  }

  async function removeQueuedMessage(qid) {
    if (!S.activeId || !qid) return;
    if (S.editingQueuedId === qid) {
      S.editingQueuedId = '';
      S.editingQueuedText = '';
    }
    try {
      const updated = await C().callBackend('removeChatQueuedMessage', {
        sessionId: S.activeId,
        queuedId: qid,
      });
      applyUpdatedQueuedSession(updated);
    } catch (err) {
      C()?.toast?.('移除排队消息失败：' + (err?.message || err), 'warn');
    }
  }

  async function clearQueuedMessages() {
    if (!S.activeId) return;
    S.editingQueuedId = '';
    S.editingQueuedText = '';
    try {
      const updated = await C().callBackend('clearChatQueuedMessages', { sessionId: S.activeId });
      applyUpdatedQueuedSession(updated);
    } catch (err) {
      C()?.toast?.('清空队列失败：' + (err?.message || err), 'warn');
    }
  }

  async function sendQueuedMessageNow(qid) {
    if (!S.activeId || !qid || S.queueRpcBusy) return;
    S.queueRpcBusy = true;
    updateSendButtonInPlace();
    if (S.editingQueuedId === qid) {
      S.editingQueuedId = '';
      S.editingQueuedText = '';
    }
    S.pendingScrollBottom = true;
    try {
      const res = await C().callBackend('sendChatQueuedMessageNow', {
        sessionId: S.activeId,
        queuedId: qid,
      });
      if (res?.session?.id && S.activeId === res.session.id) {
        const isRem = Boolean(res.session.remoteRunning || (res.session.activeHostId && isNonLocalHostId(res.session.activeHostId)));
        const nextSess = { ...res.session, running: true, remoteRunning: isRem };
        const prevMsgs = S.detail?.messages || [];
        const nextMsgs = res.userMessage && !prevMsgs.some(m => m.id === res.userMessage.id)
          ? [...prevMsgs, res.userMessage]
          : prevMsgs;
        S.detail = {
          session: nextSess,
          messages: nextMsgs,
          running: true,
          remoteRunning: isRem,
          activeHostId: nextSess.activeHostId || res.remoteHostId || '',
          streamingText: '',
          streamingEngine: '',
        };
        S.sessionsReqSeq++;
        S.sessions = sortSessions(S.sessions.map(s => (s.id === nextSess.id ? { ...s, ...nextSess } : s)));
        updateAllRegions();
        syncRemoteChatPolling();
      }
    } catch (err) {
      C()?.toast?.('立即发送失败：' + (err?.message || err), 'warn');
    } finally {
      S.queueRpcBusy = false;
      updateSendButtonInPlace();
    }
  }

  async function reorderQueuedMessages(orderedIds) {
    if (!S.activeId || !Array.isArray(orderedIds) || orderedIds.length < 2) return;
    // Optimistically update local order for snappy UX
    const cur = getActiveQueuedMessages();
    const byId = new Map(cur.map(m => [m.id, m]));
    const nextList = [];
    const seen = new Set();
    for (const id of orderedIds) {
      if (byId.has(id) && !seen.has(id)) {
        seen.add(id);
        nextList.push(byId.get(id));
      }
    }
    for (const m of cur) {
      if (!seen.has(m.id)) nextList.push(m);
    }
    if (S.detail?.session?.id === S.activeId) {
      S.detail.session = { ...S.detail.session, queuedMessages: nextList };
      updateQueueTrayInPlace(true);
    }
    try {
      const updated = await C().callBackend('reorderChatQueuedMessages', {
        sessionId: S.activeId,
        orderedIds: nextList.map(m => m.id),
      });
      applyUpdatedQueuedSession(updated);
    } catch (err) {
      C()?.toast?.('调整队列顺序失败：' + (err?.message || err), 'warn');
      await loadSessionDetail(S.activeId, false);
    }
  }

  function clearQmDropClasses() {
    document.querySelectorAll('.chat-qm-item.is-dragging, .chat-qm-item.is-drop-before, .chat-qm-item.is-drop-after').forEach(el => {
      el.classList.remove('is-dragging', 'is-drop-before', 'is-drop-after');
    });
  }

  async function regenerateMessage(messageId) {
    if (!S.activeId || isRunningForActive() || S.queueRpcBusy) return;
    const sid = S.activeId;
    S.queueRpcBusy = true;
    updateSendButtonInPlace();
    S.editingMsgId = '';
    if (S.stopPendingSessionId === sid) S.stopPendingSessionId = '';
    S.pendingScrollBottom = true;
    try {
      const res = await C().callBackend('regenerateChatMessage', { sessionId: S.activeId, messageId });
      if (res?.session?.id && S.activeId === res.session.id) {
        const msgs = S.detail?.messages || [];
        const targetIdx = msgs.findIndex(m => m.id === messageId);
        let cutIdx = targetIdx;
        if (cutIdx < 0) cutIdx = msgs.length;
        else {
          // Keep up through preceding user message
          let uIdx = cutIdx - 1;
          while (uIdx >= 0 && msgs[uIdx].role !== 'user') uIdx--;
          cutIdx = uIdx >= 0 ? uIdx + 1 : cutIdx;
        }
        const isRem = Boolean(res.session.remoteRunning || (res.session.activeHostId && isNonLocalHostId(res.session.activeHostId)));
        const nextSess = { ...res.session, running: true, remoteRunning: isRem };
        S.detail = {
          session: nextSess,
          messages: msgs.slice(0, cutIdx),
          running: true,
          remoteRunning: isRem,
          activeHostId: nextSess.activeHostId || res.remoteHostId || '',
          streamingText: '',
          streamingEngine: '',
        };
        S.sessionsReqSeq++;
        S.sessions = sortSessions(S.sessions.map(s => (s.id === res.session.id ? { ...s, ...nextSess } : s)));
        updateAllRegions();
        syncRemoteChatPolling();
      }
    } catch (err) {
      C()?.toast?.('重新生成失败：' + (err?.message || err), 'warn');
    } finally {
      S.queueRpcBusy = false;
      updateSendButtonInPlace();
    }
  }

  async function submitEditMessage(messageId, nextText) {
    const clean = String(nextText || '').trim();
    if (!clean) {
      C()?.toast?.('内容不能为空', 'warn');
      return;
    }
    if (!S.activeId || isRunningForActive() || S.queueRpcBusy) return;
    S.queueRpcBusy = true;
    updateSendButtonInPlace();
    S.editingMsgId = '';
    S.editingMsgText = '';
    S.pendingScrollBottom = true;
    try {
      const res = await C().callBackend('editAndResendChatMessage', {
        sessionId: S.activeId,
        messageId,
        content: clean,
      });
      if (res?.session?.id && S.activeId === res.session.id) {
        const msgs = S.detail?.messages || [];
        const idx = msgs.findIndex(m => m.id === messageId);
        const kept = idx >= 0 ? msgs.slice(0, idx) : msgs;
        const updatedUser = res.userMessage || (idx >= 0 ? { ...msgs[idx], content: clean } : null);
        const isRem = Boolean(res.session.remoteRunning || (res.session.activeHostId && isNonLocalHostId(res.session.activeHostId)));
        const nextSess = { ...res.session, running: true, remoteRunning: isRem };
        S.detail = {
          session: nextSess,
          messages: updatedUser ? [...kept, updatedUser] : kept,
          running: true,
          remoteRunning: isRem,
          activeHostId: nextSess.activeHostId || res.remoteHostId || '',
          streamingText: '',
          streamingEngine: '',
        };
        S.sessionsReqSeq++;
        S.sessions = sortSessions(S.sessions.map(s => (s.id === res.session.id ? { ...s, ...nextSess } : s)));
        updateAllRegions();
        syncRemoteChatPolling();
      }
    } catch (err) {
      C()?.toast?.('重发失败：' + (err?.message || err), 'warn');
    } finally {
      S.queueRpcBusy = false;
      updateSendButtonInPlace();
    }
  }

  async function stopCurrentTurn() {
    if (!S.activeId) {
      if (S.sendingSessionId === '__draft__') {
        S.stopPendingSessionId = '__draft__';
        updateSendButtonInPlace();
      }
      return;
    }
    const sid = S.activeId;
    S.stopPendingSessionId = sid;
    updateSendButtonInPlace();
    try {
      await C().callBackend('stopChatTurn', { sessionId: sid });
      if (S.sendingSessionId === sid) S.sendingSessionId = '';
      if (S.stopPendingSessionId === sid) S.stopPendingSessionId = '';
      if (S.activeId === sid) {
        await loadSessionDetail(sid, true);
      } else {
        updateSendButtonInPlace();
      }
      await loadSessions(false);
      C()?.toast?.('已停止生成');
    } catch (err) {
      if (S.stopPendingSessionId === sid) S.stopPendingSessionId = '';
      updateSendButtonInPlace();
      C()?.toast?.('停止失败：' + (err?.message || err), 'warn');
    }
  }

  function triggerRefSearch(query) {
    S.slashPopOpen = false;
    S.refQuery = query;
    S.refPopOpen = true;
    S.refActiveIdx = 0;
    if (S.refSearchTimer) clearTimeout(S.refSearchTimer);
    const reqSeq = ++S.refReqSeq;
    S.refSearchTimer = setTimeout(async () => {
      try {
        const items = await C().callBackend('searchChatRefs', { query, limit: 14 });
        if (reqSeq !== S.refReqSeq || !S.refPopOpen) return;
        S.refItems = Array.isArray(items) ? items : [];
        S.refActiveIdx = 0;
        updateRefPopoverInPlace();
      } catch {}
    }, 80);
  }

  async function triggerSlashSearch(query) {
    S.refPopOpen = false;
    S.slashQuery = String(query || '').toLowerCase();
    S.slashPopOpen = true;
    S.slashActiveIdx = 0;
    if ((!C()?.ui?.localSkills || C().ui.localSkills.length === 0) && typeof C()?.loadLocalSkills === 'function') {
      await C().loadLocalSkills().catch(() => {});
    }
    const all = getChatSlashCatalog();
    const q = S.slashQuery;
    S.slashItems = q
      ? all.filter(it => `${it.cmd} ${it.label} ${it.desc} ${it.sub}`.toLowerCase().includes(q)).slice(0, 18)
      : all.slice(0, 18);
    S.slashActiveIdx = 0;
    updateRefPopoverInPlace();
  }

  function pickSlashItem(idx) {
    const it = S.slashItems[idx];
    if (!it) return;
    const isTpl = it.kind === 'template' && Boolean(it.insertText);
    const insertVal = isTpl ? it.insertText : `${it.cmd} `;
    const activeTa = document.querySelector(S.drawerOpen ? '#chatDrawerLayer .chat-textarea' : '#chatStudio .chat-textarea');
    let nextInput = String(S.input || '');
    let nextCaret = nextInput.length;
    if (activeTa) {
      const val = String(activeTa.value || '');
      const caret = typeof activeTa.selectionStart === 'number' ? activeTa.selectionStart : val.length;
      const before = val.slice(0, caret);
      const after = val.slice(caret);
      const m = before.match(/(?:^|[\s\n])(\/[^\s\n/]*)$/);
      if (m) {
        const start = caret - m[1].length;
        nextInput = val.slice(0, start) + insertVal + after;
        nextCaret = start + insertVal.length;
      } else {
        const prefix = before && !/[\s\n]$/.test(before) ? before + ' ' : before;
        nextInput = prefix + insertVal + after;
        nextCaret = prefix.length + insertVal.length;
      }
    } else {
      nextInput = nextInput.replace(/(?:^|[\s\n])\/[^\s\n/]*$/, m => (m.startsWith('/') ? insertVal : m[0] + insertVal));
      nextCaret = nextInput.length;
    }
    S.slashPopOpen = false;
    syncTextareaValue(nextInput);
    updateRefPopoverInPlace();
    setTimeout(() => {
      const ta = document.querySelector(S.drawerOpen ? '#chatDrawerLayer .chat-textarea' : '#chatStudio .chat-textarea');
      if (ta) {
        ta.focus();
        try { ta.setSelectionRange(nextCaret, nextCaret); } catch {}
      }
    }, 10);
  }

  function pickRefItem(idx) {
    const it = S.refItems[idx];
    if (!it) return;
    if (!S.pendingRefs.some(r => r.kind === it.kind && r.id === it.id)) {
      S.pendingRefs.push({ kind: it.kind, id: it.id, label: it.label, sub: it.sub || '' });
    }
    const activeTa = document.querySelector(S.drawerOpen ? '#chatDrawerLayer .chat-textarea' : '#chatStudio .chat-textarea');
    let nextInput = String(S.input || '');
    let nextCaret = nextInput.length;
    if (activeTa) {
      const val = String(activeTa.value || '');
      const caret = typeof activeTa.selectionStart === 'number' ? activeTa.selectionStart : val.length;
      const before = val.slice(0, caret);
      const after = val.slice(caret);
      const m = before.match(/(?:^|[\s\n])(@[^\s@]*)$/);
      if (m) {
        const start = caret - m[1].length;
        const head = val.slice(0, start);
        nextInput = (head.endsWith(' ') && after.startsWith(' '))
          ? head + after.slice(1)
          : head + after;
        nextCaret = start;
      } else {
        nextInput = val;
        nextCaret = caret;
      }
    } else {
      nextInput = nextInput.replace(/(?:^|[\s\n])@[^\s@]*$/, '').trimEnd();
      nextCaret = nextInput.length;
    }
    S.refPopOpen = false;
    syncTextareaValue(nextInput);
    if (activeTa) {
      try { activeTa.setSelectionRange(nextCaret, nextCaret); } catch {}
    }
    updateRefPopoverInPlace();
    updatePendingStripInPlace();
    setTimeout(() => {
      const ta = document.querySelector(S.drawerOpen ? '#chatDrawerLayer .chat-textarea' : '#chatStudio .chat-textarea');
      if (ta) {
        ta.focus();
        try { ta.setSelectionRange(nextCaret, nextCaret); } catch {}
      }
    }, 10);
  }

  function addFilesToPending(fileList) {
    if (!fileList || !fileList.length) return;
    const originDraftKey = getDraftKey(S.activeId);
    let remaining = MAX_PENDING_ATTACHMENTS - S.pendingAttachments.length;
    if (remaining <= 0) {
      C()?.toast?.(`单条消息最多附加 ${MAX_PENDING_ATTACHMENTS} 个附件`, 'warn');
      return;
    }
    for (const file of [...fileList]) {
      if (remaining <= 0) {
        C()?.toast?.(`单条消息最多附加 ${MAX_PENDING_ATTACHMENTS} 个附件`, 'warn');
        break;
      }
      if (file.size > 50 * 1024 * 1024) {
        C()?.toast?.(`文件「${file.name}」超过 50MB 上限`, 'warn');
        continue;
      }
      remaining--;
      const isImg = String(file.type || '').startsWith('image/');
      const previewUrl = isImg ? URL.createObjectURL(file) : '';
      const reader = new FileReader();
      reader.onload = () => {
        const dataUrl = String(reader.result || '');
        if (getDraftKey(S.activeId) !== originDraftKey || S.pendingAttachments.length >= MAX_PENDING_ATTACHMENTS) {
          if (previewUrl) try { URL.revokeObjectURL(previewUrl); } catch {}
          return;
        }
        S.pendingAttachments.push({
          name: file.name || (isImg ? `screenshot-${Date.now()}.png` : 'attachment'),
          mimeType: file.type || 'application/octet-stream',
          dataBase64: dataUrl,
          isImage: isImg,
          previewUrl,
        });
        updatePendingStripInPlace();
      };
      reader.onerror = () => {
        if (previewUrl) try { URL.revokeObjectURL(previewUrl); } catch {}
      };
      reader.readAsDataURL(file);
    }
  }

  function flushStreamBubble() {
    _streamRaf = 0;
    const p = _streamPending;
    _streamPending = null;
    if (!p || p.sid !== S.activeId) return;
    _lastStreamPaintAt = typeof performance !== 'undefined' ? performance.now() : Date.now();
    if (!updateStreamBubbleInPlace(p.text, p.engine, p.activity)) {
      updateMessagesInPlace();
    }
    updateSendButtonInPlace();
  }

  function onStreamEvent(payload) {
    const sid = payload?.sessionId || '';
    if (!sid || sid !== S.activeId) return;
    if (C()?.ui?.activePanel !== 'chat' && !S.drawerOpen) return;
    const text = String(payload?.text || '');
    const engine = String(payload?.engine || '');
    const hasActivity = Object.prototype.hasOwnProperty.call(payload || {}, 'activity');
    const activity = hasActivity ? String(payload?.activity || '') : (S.detail?.streamingActivity || '');
    const isDone = Boolean(payload?.done || payload?.finished || payload?.ended);
    if (S.detail && S.detail.session?.id === sid) {
      S.detail.running = !isDone;
      if (text) S.detail.streamingText = text;
      if (engine) S.detail.streamingEngine = engine;
      if (hasActivity) S.detail.streamingActivity = activity;
    }
    _streamPending = {
      sid,
      text: S.detail?.streamingText || text,
      engine: S.detail?.streamingEngine || engine,
      activity: S.detail?.streamingActivity ?? activity,
    };
    if (isDone) {
      if (_streamTimer) { clearTimeout(_streamTimer); _streamTimer = 0; }
      if (_streamRaf) { cancelAnimationFrame(_streamRaf); _streamRaf = 0; }
      flushStreamBubble();
      return;
    }
    if (_streamRaf || _streamTimer) return;
    const now = typeof performance !== 'undefined' ? performance.now() : Date.now();
    const elapsed = now - _lastStreamPaintAt;
    if (elapsed >= 60) {
      _streamRaf = requestAnimationFrame(flushStreamBubble);
    } else {
      _streamTimer = setTimeout(() => {
        _streamTimer = 0;
        if (_streamPending && !_streamRaf) {
          _streamRaf = requestAnimationFrame(flushStreamBubble);
        }
      }, Math.max(8, 60 - elapsed));
    }
  }

  function onBackendEvent(payload) {
    const sid = payload?.sessionId || '';
    if (C()?.ui?.activePanel !== 'chat' && !S.drawerOpen) {
      S.dirty = true;
      return;
    }
    if (sid && sid === S.activeId) {
      S.pendingEventSid = sid;
      const isQueueOnly = payload?.kind === 'queued' || payload?.kind === 'queue_updated';
      if (!isQueueOnly) S.pendingEventScroll = true;
    } else if (!sid && S.activeId) {
      S.pendingEventSid = S.activeId;
    }
    if (S.eventTimer) return;
    S.eventTimer = setTimeout(async () => {
      S.eventTimer = null;
      const targetSid = S.pendingEventSid;
      const shouldScroll = S.pendingEventScroll;
      S.pendingEventSid = '';
      S.pendingEventScroll = false;
      await loadSessions(false);
      if (targetSid && targetSid === S.activeId) {
        await loadSessionDetail(targetSid, shouldScroll);
      }
    }, 80);
  }

  function bindEvents() {
    document.addEventListener('click', async e => {
      const target = e.target;
      if (target.closest?.('#btnChatDrawer')) {
        toggleDrawer();
        return;
      }
      const inChat = target.closest?.('#chatStudio, #chatDrawerLayer');
      if (!inChat) {
        if (S.refPopOpen || S.slashPopOpen) {
          S.refPopOpen = false;
          S.slashPopOpen = false;
          updateRefPopoverInPlace();
        }
        return;
      }

      if (target.closest('[data-chat-close-drawer]')) {
        if (Date.now() - _drawerJustResizedAt < 150) return;
        closeDrawer();
        return;
      }
      if (target.closest('[data-chat-expand]')) {
        closeDrawer();
        C()?.activatePanel?.('chat');
        return;
      }
      if (target.closest('[data-chat-new]')) {
        S.compactSidebarOpen = false;
        document.getElementById('chatStudio')?.classList.remove('is-sidebar-open');
        startNewDraftSession();
        return;
      }
      if (target.closest('[data-chat-toggle-sidebar]')) {
        S.compactSidebarOpen = !S.compactSidebarOpen;
        document.getElementById('chatStudio')?.classList.toggle('is-sidebar-open', S.compactSidebarOpen);
        return;
      }
      if (target.closest('[data-chat-clear-search]')) {
        S.search = '';
        const inp = document.querySelector('#chatStudio [data-chat-search]');
        if (inp) { inp.value = ''; inp.focus(); }
        updateSessionListInPlace();
        return;
      }
      const scrollBotBtn = target.closest('[data-chat-scroll-bottom]');
      if (scrollBotBtn) {
        const mode = scrollBotBtn.dataset.chatScrollBottom;
        const ms = inChat.querySelector(`[data-chat-scroll="${mode}"]`);
        if (ms) ms.scrollTo({ top: ms.scrollHeight, behavior: 'smooth' });
        return;
      }
      const jumpRefBtn = target.closest('[data-chat-jump-ref]');
      if (jumpRefBtn) {
        const raw = jumpRefBtn.dataset.chatJumpRef || '';
        const sep = raw.indexOf(':');
        if (sep > 0) {
          const kind = raw.slice(0, sep);
          const id = raw.slice(sep + 1);
          closeDrawer();
          if (kind === 'task') {
            C()?.jumpToTask?.(id);
          } else if (kind === 'codereview') {
            C()?.activatePanel?.('codereview');
            setTimeout(() => window.StarHelmCodeReview?.selectItem?.(id), 80);
          }
        }
        return;
      }
      const pinBtn = target.closest('[data-chat-pin]');
      if (pinBtn) {
        e.stopPropagation();
        const id = pinBtn.dataset.chatPin;
        const hit = S.sessions.find(s => s.id === id);
        if (hit) {
          try {
            await C().callBackend('updateChatSession', { id, pinned: !hit.pinned });
            await loadSessions(false);
          } catch (err) {
            C()?.toast?.('置顶操作失败：' + (err?.message || err), 'warn');
          }
        }
        return;
      }
      const renBtn = target.closest('[data-chat-rename]');
      if (renBtn) {
        e.stopPropagation();
        const id = renBtn.dataset.chatRename;
        const hit = S.sessions.find(s => s.id === id);
        if (hit) {
          const switching = Boolean(id && id !== S.activeId);
          if (switching) {
            saveCurrentSessionDraft();
            S.activeId = id;
            S.editingMsgId = '';
            S.editingQueuedId = '';
            S.editingQueuedText = '';
            S.qmDrag = null;
            S.refPopOpen = false;
            S.slashPopOpen = false;
            S.pendingRefs = [];
            revokeAttachments(S.pendingAttachments);
            S.pendingAttachments = [];
            syncTextareaValue(S.draftBySession[getDraftKey(id)] || '');
          }
          S.renamingId = id;
          if (switching) {
            updateAllRegions();
            await loadSessionDetail(id, false);
          } else if (S.detail?.session?.id !== id) {
            await loadSessionDetail(id, false);
          }
          updateHeaderInPlace();
          setTimeout(() => document.querySelector(`[data-chat-rename-input="${CSS.escape(id)}"]`)?.select(), 20);
        }
        return;
      }
      const startRen = target.closest('[data-chat-start-rename]');
      if (startRen && startRen.dataset.chatStartRename) {
        S.renamingId = startRen.dataset.chatStartRename;
        updateHeaderInPlace();
        setTimeout(() => document.querySelector(`[data-chat-rename-input="${CSS.escape(S.renamingId)}"]`)?.select(), 20);
        return;
      }
      const delBtn = target.closest('[data-chat-del]');
      if (delBtn) {
        e.stopPropagation();
        const id = delBtn.dataset.chatDel;
        if (!id || S.deletingSessionIds.has(id) || delBtn.disabled) return;
        const hit = S.sessions.find(s => s.id === id);
        if (hit && Number(hit.messageCount || 0) > 0) {
          const ok = await C()?.openConfirmDialog?.({
            title: '删除对话',
            body: `确定删除对话「${hit.title || '新对话'}」及其全部消息记录吗？此操作无法撤销。`,
            confirmText: '确认删除',
            cancelText: '取消',
            danger: true,
          });
          if (!ok) return;
        }
        if (S.deletingSessionIds.has(id)) return;
        S.deletingSessionIds.add(id);
        const delBtns = [...document.querySelectorAll(`[data-chat-del="${CSS.escape(id)}"]`)];
        delBtns.forEach(btn => { btn.disabled = true; });
        try {
          await C().callBackend('deleteChatSession', { id });
          S.sessionsReqSeq++;
          S.sessions = S.sessions.filter(s => s.id !== id);
          delete S.draftBySession[id];
          if (S.activeId === id) {
            S.activeId = '';
            S.detail = null;
            syncTextareaValue(S.draftBySession[getDraftKey('')] || '');
          }
          await loadSessions(true);
          C()?.toast?.('已删除对话');
        } catch (err) {
          C()?.toast?.('删除失败：' + (err?.message || err), 'warn');
        } finally {
          S.deletingSessionIds.delete(id);
          delBtns.forEach(btn => { if (btn.isConnected) btn.disabled = false; });
        }
        return;
      }
      const selCard = target.closest('[data-chat-select]');
      if (selCard) {
        const id = selCard.dataset.chatSelect;
        S.compactSidebarOpen = false;
        document.getElementById('chatStudio')?.classList.remove('is-sidebar-open');
        if (id && id !== S.activeId) {
          await selectSession(id);
        }
        return;
      }
      if (target.closest('[data-chat-toggle-ctx]')) {
        const cur = currentSessionMeta().includeWorkspaceCtx !== false;
        await updateActiveSessionPatch({ includeWorkspaceCtx: !cur });
        return;
      }
      const starterBtn = target.closest('[data-chat-starter]');
      if (starterBtn) {
        const cards = getStarterCards();
        const item = cards[Number(starterBtn.dataset.chatStarter)];
        if (item) {
          syncTextareaValue(item.text);
          if (item.autoSend) {
            await sendCurrentMessage();
          } else {
            setTimeout(() => focusActiveTextarea(), 15);
          }
        }
        return;
      }
      if (target.closest('[data-chat-add-ctx-ref]')) {
        const sug = getActiveContextRefSuggestion();
        if (sug && !S.pendingRefs.some(r => r.kind === sug.kind && r.id === sug.id)) {
          S.pendingRefs.push(sug);
          updatePendingStripInPlace();
        }
        return;
      }
      const rmRef = target.closest('[data-chat-rm-ref]');
      if (rmRef) {
        S.pendingRefs.splice(Number(rmRef.dataset.chatRmRef), 1);
        updatePendingStripInPlace();
        return;
      }
      const rmAtt = target.closest('[data-chat-rm-att]');
      if (rmAtt) {
        const idx = Number(rmAtt.dataset.chatRmAtt);
        const [removed] = S.pendingAttachments.splice(idx, 1);
        if (removed) revokeAttachments([removed]);
        updatePendingStripInPlace();
        return;
      }
      if (target.closest('[data-chat-open-slash]')) {
        if (S.slashPopOpen) {
          S.slashPopOpen = false;
          updateRefPopoverInPlace();
        } else {
          void triggerSlashSearch('');
        }
        return;
      }
      const pickSlash = target.closest('[data-chat-pick-slash]');
      if (pickSlash) {
        pickSlashItem(Number(pickSlash.dataset.chatPickSlash));
        return;
      }
      if (target.closest('[data-chat-open-ref]')) {
        if (S.refPopOpen) {
          S.refPopOpen = false;
          updateRefPopoverInPlace();
        } else {
          triggerRefSearch('');
        }
        return;
      }
      const pickRef = target.closest('[data-chat-pick-ref]');
      if (pickRef) {
        pickRefItem(Number(pickRef.dataset.chatPickRef));
        return;
      }
      if (target.closest('[data-chat-pick-file]')) {
        inChat.querySelector('[data-chat-file-input]')?.click();
        return;
      }
      if (target.closest('[data-chat-send]')) {
        await sendCurrentMessage();
        return;
      }
      if (target.closest('[data-chat-queue-send]')) {
        await sendCurrentMessage('queue');
        return;
      }
      if (target.closest('[data-chat-send-now]')) {
        await sendCurrentMessage('now');
        return;
      }
      if (target.closest('[data-chat-stop]')) {
        await stopCurrentTurn();
        return;
      }
      if (target.closest('[data-chat-qm-clear]')) {
        await clearQueuedMessages();
        return;
      }
      const qmEditBtn = target.closest('[data-chat-qm-edit]');
      if (qmEditBtn) {
        startEditQueuedMessage(qmEditBtn.dataset.chatQmEdit);
        return;
      }
      if (target.closest('[data-chat-qm-cancel]')) {
        S.editingQueuedId = '';
        S.editingQueuedText = '';
        updateQueueTrayInPlace(true);
        return;
      }
      const qmSaveBtn = target.closest('[data-chat-qm-save]');
      if (qmSaveBtn) {
        const qid = qmSaveBtn.dataset.chatQmSave;
        const ta = inChat.querySelector(`[data-chat-qm-edit-inp="${CSS.escape(qid)}"]`);
        await commitEditQueuedMessage(qid, ta ? ta.value : S.editingQueuedText);
        return;
      }
      const qmNowBtn = target.closest('[data-chat-qm-now]');
      if (qmNowBtn) {
        await sendQueuedMessageNow(qmNowBtn.dataset.chatQmNow);
        return;
      }
      const qmRmBtn = target.closest('[data-chat-qm-rm]');
      if (qmRmBtn) {
        await removeQueuedMessage(qmRmBtn.dataset.chatQmRm);
        return;
      }
      const editStartBtn = target.closest('[data-chat-edit-start]');
      if (editStartBtn) {
        const mid = editStartBtn.dataset.chatEditStart;
        const msg = (S.detail?.messages || []).find(m => m.id === mid);
        if (msg) {
          S.editingMsgId = mid;
          S.editingMsgText = msg.content || '';
          updateMessagesInPlace();
          setTimeout(() => {
            const ta = inChat.querySelector(`[data-chat-edit-ta="${CSS.escape(mid)}"]`);
            if (ta) {
              ta.style.height = 'auto';
              ta.style.height = Math.min(220, Math.max(40, ta.scrollHeight)) + 'px';
              ta.focus();
              ta.setSelectionRange(ta.value.length, ta.value.length);
            }
          }, 15);
        }
        return;
      }
      if (target.closest('[data-chat-edit-cancel]')) {
        S.editingMsgId = '';
        S.editingMsgText = '';
        updateMessagesInPlace();
        return;
      }
      const editSubmitBtn = target.closest('[data-chat-edit-submit]');
      if (editSubmitBtn) {
        const mid = editSubmitBtn.dataset.chatEditSubmit;
        const ta = inChat.querySelector(`[data-chat-edit-ta="${CSS.escape(mid)}"]`);
        await submitEditMessage(mid, ta ? ta.value : S.editingMsgText);
        return;
      }
      const regenBtn = target.closest('[data-chat-regen]');
      if (regenBtn) {
        await regenerateMessage(regenBtn.dataset.chatRegen);
        return;
      }
      const copyBtn = target.closest('[data-chat-copy]');
      if (copyBtn) {
        const mid = copyBtn.dataset.chatCopy;
        const msg = (S.detail?.messages || []).find(m => m.id === mid);
        if (msg?.content) {
          await C()?.copyTextSafe?.(msg.content);
          const prevMid = S.copiedMsgId;
          if (prevMid && prevMid !== mid) {
            for (const { root } of getVisibleSurfaces()) {
              const prevBtn = root.querySelector(`[data-chat-copy="${CSS.escape(prevMid)}"]`);
              if (prevBtn) {
                prevBtn.classList.remove('is-copied');
                prevBtn.innerHTML = `${ICONS.copy}<span>复制</span>`;
              }
            }
          }
          S.copiedMsgId = mid;
          if (S.copiedTimer) clearTimeout(S.copiedTimer);
          copyBtn.classList.add('is-copied');
          copyBtn.innerHTML = `${ICONS.check}<span>已复制</span>`;
          S.copiedTimer = setTimeout(() => {
            if (S.copiedMsgId === mid) S.copiedMsgId = '';
            const resetBtn = btn => {
              if (!btn) return;
              btn.classList.remove('is-copied');
              btn.innerHTML = `${ICONS.copy}<span>复制</span>`;
            };
            if (copyBtn.isConnected) {
              resetBtn(copyBtn);
            } else {
              for (const { root } of getVisibleSurfaces()) {
                resetBtn(root.querySelector(`[data-chat-copy="${CSS.escape(mid)}"]`));
              }
            }
          }, 1500);
        }
        return;
      }
      const toTaskBtn = target.closest('[data-chat-to-task]');
      if (toTaskBtn) {
        if (toTaskBtn.disabled) return;
        const mid = toTaskBtn.dataset.chatToTask;
        const stopLoading = C()?.beginButtonLoading?.(toTaskBtn, '转换中…');
        try {
          const res = await C().callBackend('convertChatToTask', { sessionId: S.activeId, messageId: mid, createTask: true });
          await C()?.refreshSnapshot?.();
          const tid = res?.task?.id;
          C()?.toast?.('已转为本地待办任务', tid ? {
            actionLabel: '查看任务',
            onAction: () => { closeDrawer(); C()?.jumpToTask?.(tid); },
          } : undefined);
        } catch (err) {
          C()?.toast?.('转换失败：' + (err?.message || err), 'warn');
        } finally {
          stopLoading?.();
        }
        return;
      }
      const toAutoBtn = target.closest('[data-chat-to-auto]');
      if (toAutoBtn) {
        const mid = toAutoBtn.dataset.chatToAuto;
        const msgs = S.detail?.messages || [];
        const idx = msgs.findIndex(m => m.id === mid);
        const msg = idx >= 0 ? msgs[idx] : null;
        const prevUser = idx > 0 && msgs[idx - 1]?.role === 'user' ? msgs[idx - 1] : null;
        const seedText = [prevUser?.content, msg?.content].filter(Boolean).join('\n\n').slice(0, 1500);
        closeDrawer();
        C()?.openAutomationAIWithPrompt?.(seedText);
        return;
      }
      const dtReplyBtn = target.closest('[data-chat-dt-reply]');
      if (dtReplyBtn) {
        const mid = dtReplyBtn.dataset.chatDtReply;
        const msgs = S.detail?.messages || [];
        const idx = msgs.findIndex(m => m.id === mid);
        const msg = idx >= 0 ? msgs[idx] : null;
        if (!msg?.content) return;
        const prevUser = idx > 0 && msgs[idx - 1]?.role === 'user' ? msgs[idx - 1] : null;
        const extracted = extractChatDingTalkReply(msg.content, prevUser?.content || '');
        const draft = String(extracted?.draft || msg.content || '').trim();
        const linkedTaskId = findLinkedDingTalkTaskId(msgs, idx);
        const sessTitle = String(currentSessionMeta()?.title || '').trim();
        closeDrawer();
        C()?.openDingTalkReplyModal?.(linkedTaskId, {
          initialDraft: draft,
          lockDraft: true,
          subtitle: sessTitle ? `对话 · ${sessTitle}` : '来自 AI 对话',
        });
        return;
      }
    });

    document.addEventListener('change', async e => {
      const target = e.target;
      if (!target.closest?.('#chatStudio, #chatDrawerLayer')) return;
      if (target.matches('[data-chat-host]')) {
        const nextHostId = String(target.value || '').trim();
        const sess = currentSessionMeta();
        const curCid = String(sess.repoCanonicalId || resolveLocalRepoMappingByPath(sess.repoPath) || '').trim();
        let nextRepoPath = '';
        let nextRepoCid = '';
        if (nextHostId) {
          const hosts = getAvailableChatHosts();
          const h = hosts.find(x => !x.isSelf && String(x.hostId || '').toLowerCase() === nextHostId.toLowerCase());
          const remoteRepos = Array.isArray(h?.repoEntries) ? h.repoEntries : [];
          if (curCid && remoteRepos.some(r => String(r.canonicalId || '').trim().toLowerCase() === curCid.toLowerCase())) {
            nextRepoCid = curCid;
          }
        } else if (curCid) {
          const lp = resolveLocalRepoPathByCanonicalId(curCid);
          if (lp) {
            nextRepoPath = lp;
            nextRepoCid = curCid;
          }
        }
        await updateActiveSessionPatch({
          targetHostId: nextHostId,
          repoPath: nextRepoPath,
          repoCanonicalId: nextRepoCid,
        });
        return;
      }
      if (target.matches('[data-chat-repo]')) {
        const raw = String(target.value || '').trim();
        if (raw.startsWith('cid:')) {
          const cid = raw.slice(4).trim();
          await updateActiveSessionPatch({ repoPath: '', repoCanonicalId: cid });
        } else {
          const cid = raw ? resolveLocalRepoMappingByPath(raw) : '';
          await updateActiveSessionPatch({ repoPath: raw, repoCanonicalId: cid });
        }
        return;
      }
      if (target.matches('[data-chat-station]')) {
        await updateActiveSessionPatch({ stationId: target.value || '' });
        return;
      }
      if (target.matches('[data-chat-drawer-sess]')) {
        await selectSession(target.value || '');
        return;
      }
      if (target.matches('[data-chat-file-input]')) {
        addFilesToPending(target.files);
        target.value = '';
        return;
      }
    });

    document.addEventListener('input', e => {
      const target = e.target;
      if (!target.closest?.('#chatStudio, #chatDrawerLayer')) return;
      if (target.matches('[data-chat-search]')) {
        if (isImeBusy(e)) return;
        S.search = target.value || '';
        updateSessionListInPlace();
        return;
      }
      if (target.matches('[data-chat-edit-ta]')) {
        S.editingMsgText = target.value || '';
        target.style.height = 'auto';
        target.style.height = Math.min(220, Math.max(40, target.scrollHeight)) + 'px';
        return;
      }
      if (target.matches('[data-chat-qm-edit-inp]')) {
        S.editingQueuedText = target.value || '';
        target.style.height = 'auto';
        target.style.height = Math.min(110, Math.max(36, target.scrollHeight)) + 'px';
        return;
      }
      if (target.matches('[data-chat-input]')) {
        const hadText = Boolean(String(S.input || '').trim());
        S.input = target.value || '';
        saveCurrentSessionDraft();
        const hasText = Boolean(String(S.input || '').trim());
        if (hadText !== hasText) updateSendButtonInPlace();
        target.style.height = 'auto';
        target.style.height = Math.min(180, Math.max(44, target.scrollHeight)) + 'px';
        const caret = typeof target.selectionStart === 'number' ? target.selectionStart : S.input.length;
        const beforeCaret = S.input.slice(0, caret);
        const refMatch = beforeCaret.match(/(?:^|[\s\n])@([^\s@]{0,24})$/);
        const slashMatch = !refMatch ? beforeCaret.match(/(?:^|[\s\n])\/([^\s\n/]{0,32})$/) : null;
        if (refMatch) {
          triggerRefSearch(refMatch[1]);
        } else if (slashMatch) {
          void triggerSlashSearch(slashMatch[1]);
        } else if (S.refPopOpen || S.slashPopOpen) {
          S.refPopOpen = false;
          S.slashPopOpen = false;
          updateRefPopoverInPlace();
        }
      }
    });

    document.addEventListener('compositionend', e => {
      const target = e.target;
      if (!target?.closest?.('#chatStudio, #chatDrawerLayer')) return;
      if (target.matches('[data-chat-search]')) {
        S.search = target.value || '';
        updateSessionListInPlace();
      }
    });

    document.addEventListener('keydown', async e => {
      // Ctrl+/ (or custom openChat shortcut) is dispatched centrally by ui/app.js when StarHelmCore is active.
      if (!C()?.matchShortcutEvent && (e.ctrlKey || e.metaKey) && e.key === '/') {
        if (isImeBusy(e) || Boolean(C()?.getTopOpenModal?.())) return;
        e.preventDefault();
        toggleDrawer();
        return;
      }
      // Ctrl+N inside Chat Studio starts a fresh conversation
      if ((e.ctrlKey || e.metaKey) && (e.key === 'n' || e.key === 'N') && !e.shiftKey && !e.altKey) {
        if (isImeBusy(e) || Boolean(C()?.getTopOpenModal?.())) return;
        if (C()?.ui?.activePanel === 'chat' || S.drawerOpen) {
          e.preventDefault();
          startNewDraftSession();
          return;
        }
      }
      if (e.key === 'Escape' && (isImeBusy(e) || Boolean(C()?.getTopOpenModal?.()))) return;
      const target = e.target;
      if (target?.matches?.('[data-chat-rename-input]')) {
        if (e.key === 'Enter' && !isImeBusy(e)) {
          e.preventDefault();
          await commitRename(target.dataset.chatRenameInput, target.value);
        } else if (e.key === 'Escape') {
          e.preventDefault();
          S.renamingId = '';
          updateHeaderInPlace();
        }
        return;
      }
      if (target?.matches?.('[data-chat-edit-ta]')) {
        if (e.key === 'Escape') {
          e.preventDefault();
          S.editingMsgId = '';
          S.editingMsgText = '';
          updateMessagesInPlace();
        } else if (e.key === 'Enter' && (e.ctrlKey || e.metaKey) && !isImeBusy(e)) {
          e.preventDefault();
          await submitEditMessage(target.dataset.chatEditTa, target.value);
        }
        return;
      }
      if (target?.matches?.('[data-chat-qm-edit-inp]')) {
        if (e.key === 'Escape') {
          e.preventDefault();
          S.editingQueuedId = '';
          S.editingQueuedText = '';
          updateQueueTrayInPlace(true);
        } else if (e.key === 'Enter' && !e.shiftKey && !isImeBusy(e)) {
          e.preventDefault();
          await commitEditQueuedMessage(target.dataset.chatQmEditInp, target.value);
        }
        return;
      }
      if (e.key === 'Escape') {
        if (S.refPopOpen || S.slashPopOpen) {
          S.refPopOpen = false;
          S.slashPopOpen = false;
          updateRefPopoverInPlace();
          return;
        }
        if (S.editingQueuedId) {
          S.editingQueuedId = '';
          S.editingQueuedText = '';
          updateQueueTrayInPlace(true);
          return;
        }
        if (S.editingMsgId) {
          S.editingMsgId = '';
          S.editingMsgText = '';
          updateMessagesInPlace();
          return;
        }
        if (isRunningForActive() && target?.closest?.('#chatStudio, #chatDrawerLayer')) {
          await stopCurrentTurn();
          return;
        }
        if (S.drawerOpen) {
          closeDrawer();
          return;
        }
      }
      if (target?.matches?.('[data-chat-input]')) {
        if (S.slashPopOpen && S.slashItems.length > 0) {
          if (e.key === 'ArrowDown') {
            e.preventDefault();
            S.slashActiveIdx = (S.slashActiveIdx + 1) % S.slashItems.length;
            updateRefPopoverInPlace();
            return;
          }
          if (e.key === 'ArrowUp') {
            e.preventDefault();
            S.slashActiveIdx = (S.slashActiveIdx - 1 + S.slashItems.length) % S.slashItems.length;
            updateRefPopoverInPlace();
            return;
          }
          if ((e.key === 'Enter' || e.key === 'Tab') && !e.shiftKey && !isImeBusy(e)) {
            e.preventDefault();
            pickSlashItem(S.slashActiveIdx);
            return;
          }
        }
        if (S.refPopOpen && S.refItems.length > 0) {
          if (e.key === 'ArrowDown') {
            e.preventDefault();
            S.refActiveIdx = (S.refActiveIdx + 1) % S.refItems.length;
            updateRefPopoverInPlace();
            return;
          }
          if (e.key === 'ArrowUp') {
            e.preventDefault();
            S.refActiveIdx = (S.refActiveIdx - 1 + S.refItems.length) % S.refItems.length;
            updateRefPopoverInPlace();
            return;
          }
          if (e.key === 'Enter' && !e.shiftKey && !isImeBusy(e)) {
            e.preventDefault();
            pickRefItem(S.refActiveIdx);
            return;
          }
        }
        if (e.key === 'Enter' && !e.shiftKey && !isImeBusy(e)) {
          e.preventDefault();
          if (e.ctrlKey || e.metaKey) {
            await sendCurrentMessage('now');
          } else {
            await sendCurrentMessage();
          }
        }
      }
    });

    document.addEventListener('blur', async e => {
      const target = e.target;
      if (target?.matches?.('[data-chat-rename-input]')) {
        const id = target.dataset.chatRenameInput;
        if (!S.renamingId || S.renamingId !== id) return;
        await commitRename(id, target.value);
      }
    }, true);

    document.addEventListener('paste', e => {
      const target = e.target;
      if (!target?.closest?.('#chatStudio, #chatDrawerLayer')) return;
      const items = [...(e.clipboardData?.items || [])];
      const files = items.filter(it => it.kind === 'file').map(it => it.getAsFile()).filter(Boolean);
      if (!files.length) return;
      const pastePlain = String(e.clipboardData?.getData('text/plain') || '');
      const isEditablePasteEl = el => {
        if (!el || el.nodeType !== 1) return false;
        if (el.isContentEditable) return true;
        if (el.tagName === 'TEXTAREA') return !el.readOnly && !el.disabled;
        if (el.tagName === 'INPUT') {
          const tp = String(el.type || 'text').toLowerCase();
          return !el.readOnly && !el.disabled && !['file', 'checkbox', 'radio', 'button', 'submit', 'reset', 'range', 'color', 'hidden', 'image'].includes(tp);
        }
        return false;
      };
      if (pastePlain.trim() && (isEditablePasteEl(target) || isEditablePasteEl(document.activeElement)) && files.every(f => !f?.type || String(f.type).startsWith('image/'))) {
        return;
      }
      e.preventDefault();
      addFilesToPending(files);
    });

    document.addEventListener('dblclick', e => {
      const dbl = e.target?.closest?.('#chatStudio [data-chat-qm-dbl], #chatDrawerLayer [data-chat-qm-dbl]');
      if (!dbl) return;
      startEditQueuedMessage(dbl.dataset.chatQmDbl);
    });

    document.addEventListener('dragstart', e => {
      const item = e.target?.closest?.('.chat-qm-item.is-draggable');
      if (!item || !item.closest('#chatStudio, #chatDrawerLayer')) return;
      if (e.target?.closest?.('button, textarea, input')) {
        e.preventDefault();
        return;
      }
      const qid = item.dataset.chatQmItem;
      if (!qid || !S.activeId) return;
      S.qmDrag = { sessionId: S.activeId, queuedId: qid, targetId: '', position: '' };
      item.classList.add('is-dragging');
      if (e.dataTransfer) {
        e.dataTransfer.effectAllowed = 'move';
        try { e.dataTransfer.setData('text/plain', qid); } catch {}
      }
    });

    document.addEventListener('dragend', () => {
      if (!S.qmDrag) return;
      S.qmDrag = null;
      clearQmDropClasses();
    });

    document.addEventListener('dragover', e => {
      if (S.qmDrag) {
        const item = e.target?.closest?.('.chat-qm-item.is-draggable');
        if (!item || !item.closest('#chatStudio, #chatDrawerLayer')) return;
        const targetId = item.dataset.chatQmItem;
        if (!targetId || targetId === S.qmDrag.queuedId) return;
        e.preventDefault();
        if (e.dataTransfer) e.dataTransfer.dropEffect = 'move';
        const rect = item.getBoundingClientRect();
        const pos = e.clientY < rect.top + rect.height / 2 ? 'before' : 'after';
        if (S.qmDrag.targetId !== targetId || S.qmDrag.position !== pos) {
          document.querySelectorAll('.chat-qm-item.is-drop-before, .chat-qm-item.is-drop-after').forEach(el => {
            el.classList.remove('is-drop-before', 'is-drop-after');
          });
          S.qmDrag.targetId = targetId;
          S.qmDrag.position = pos;
          item.classList.add(pos === 'before' ? 'is-drop-before' : 'is-drop-after');
        }
        return;
      }
      const wrap = e.target?.closest?.('#chatStudio, #chatDrawerLayer');
      if (!wrap) return;
      const types = [...(e.dataTransfer?.types || [])];
      if (!types.includes('Files')) return;
      e.preventDefault();
      if (e.dataTransfer) e.dataTransfer.dropEffect = 'copy';
      wrap.querySelector('.chat-input-box')?.classList.add('is-drop-active');
    });

    document.addEventListener('dragleave', e => {
      if (S.qmDrag) return;
      const wrap = e.target?.closest?.('#chatStudio, #chatDrawerLayer');
      if (!wrap) return;
      if (!wrap.contains(e.relatedTarget)) {
        wrap.querySelector('.chat-input-box')?.classList.remove('is-drop-active');
      }
    });

    document.addEventListener('drop', e => {
      if (S.qmDrag) {
        const drag = S.qmDrag;
        S.qmDrag = null;
        clearQmDropClasses();
        const item = e.target?.closest?.('.chat-qm-item.is-draggable');
        const targetId = item?.dataset?.chatQmItem || drag.targetId;
        const pos = drag.position || 'before';
        if (targetId && targetId !== drag.queuedId && drag.sessionId === S.activeId) {
          e.preventDefault();
          e.stopPropagation();
          const ids = getActiveQueuedMessages().map(m => m.id).filter(id => id !== drag.queuedId);
          const idx = ids.indexOf(targetId);
          if (idx >= 0) {
            ids.splice(pos === 'after' ? idx + 1 : idx, 0, drag.queuedId);
            void reorderQueuedMessages(ids);
          }
        }
        return;
      }
      const wrap = e.target?.closest?.('#chatStudio, #chatDrawerLayer');
      if (!wrap) return;
      wrap.querySelector('.chat-input-box')?.classList.remove('is-drop-active');
      const files = e.dataTransfer?.files;
      if (!files || !files.length) return;
      e.preventDefault();
      e.stopPropagation();
      addFilesToPending(files);
    });

    // Dedicated right-click context menu for Chat session cards & Chat sidebar (overrides global task menu)
    let chatCtxEl = null;
    let chatCtxSessionId = '';
    const ensureChatCtxMenu = () => {
      if (chatCtxEl && document.body.contains(chatCtxEl)) return chatCtxEl;
      chatCtxEl = document.getElementById('chatCtxMenu');
      if (!chatCtxEl) {
        chatCtxEl = document.createElement('div');
        chatCtxEl.id = 'chatCtxMenu';
        chatCtxEl.className = 'ctx-menu';
        chatCtxEl.setAttribute('role', 'menu');
        chatCtxEl.setAttribute('aria-hidden', 'true');
        document.body.appendChild(chatCtxEl);
      }
      return chatCtxEl;
    };
    const closeChatCtxMenu = () => {
      if (!chatCtxEl) return;
      chatCtxEl.classList.remove('open');
      chatCtxEl.setAttribute('aria-hidden', 'true');
      chatCtxSessionId = '';
    };
    const openChatCtxMenu = (itemsHtml, x, y, sid) => {
      const m = ensureChatCtxMenu();
      const globalM = document.getElementById('globalCtxMenu');
      if (globalM) { globalM.classList.remove('open'); globalM.setAttribute('aria-hidden', 'true'); }
      chatCtxSessionId = sid || '';
      m.innerHTML = itemsHtml;
      m.classList.add('open');
      m.setAttribute('aria-hidden', 'false');
      const mw = m.offsetWidth || 200;
      const mh = m.offsetHeight || 220;
      m.style.left = Math.max(8, Math.min(window.innerWidth - mw - 8, x)) + 'px';
      m.style.top = Math.max(8, Math.min(window.innerHeight - mh - 8, y)) + 'px';
    };

    document.addEventListener('contextmenu', e => {
      const card = e.target?.closest?.('.chat-sess-card[data-chat-select]');
      if (card) {
        const sid = card.dataset.chatSelect || '';
        const sess = S.sessions.find(s => s.id === sid);
        if (!sess) return;
        e.preventDefault();
        e.stopPropagation();
        const items = [];
        if (sid !== S.activeId) {
          items.push(`<button type="button" class="ctx-item" data-chat-ctx="open"><span>打开对话</span></button>`);
        }
        items.push(`<button type="button" class="ctx-item" data-chat-ctx="pin"><span>${sess.pinned ? '取消置顶' : '置顶对话'}</span></button>`);
        items.push(`<button type="button" class="ctx-item" data-chat-ctx="rename"><span>重命名</span></button>`);
        if (Number(sess.messageCount || 0) > 0) {
          items.push(`<button type="button" class="ctx-item" data-chat-ctx="ai_title"><span>AI 重新生成标题</span></button>`);
        }
        items.push(`<button type="button" class="ctx-item" data-chat-ctx="copy_title"><span>复制标题</span></button>`);
        items.push(`<div class="ctx-sep"></div>`);
        items.push(`<button type="button" class="ctx-item" data-chat-ctx="new"><span>新建对话</span></button>`);
        items.push(`<button type="button" class="ctx-item danger" data-chat-ctx="delete"><span>删除对话</span></button>`);
        openChatCtxMenu(items.join(''), e.clientX, e.clientY, sid);
        return;
      }
      const inSidebar = e.target?.closest?.('.chat-list-col');
      if (inSidebar && !e.target?.closest?.('input, textarea')) {
        e.preventDefault();
        e.stopPropagation();
        const items = [
          `<button type="button" class="ctx-item" data-chat-ctx="new"><span>新建对话</span></button>`,
          `<button type="button" class="ctx-item" data-chat-ctx="refresh"><span>刷新对话列表</span></button>`,
        ];
        openChatCtxMenu(items.join(''), e.clientX, e.clientY, '');
      }
    }, true);

    document.addEventListener('pointerdown', e => {
      if (chatCtxEl?.classList.contains('open') && !e.target?.closest?.('#chatCtxMenu')) {
        closeChatCtxMenu();
      }
    }, true);
    document.addEventListener('keydown', e => {
      if (e.key === 'Escape' && chatCtxEl?.classList.contains('open')) {
        e.preventDefault();
        e.stopImmediatePropagation();
        closeChatCtxMenu();
      }
    }, true);
    window.addEventListener('blur', closeChatCtxMenu);
    window.addEventListener('resize', () => {
      if (S.drawerWidth > 0 && document.querySelector('#chatDrawerLayer .chat-drawer-panel')) {
        applyDrawerWidth(S.drawerWidth, false);
      }
    });
    document.addEventListener('visibilitychange', () => {
      syncRemoteChatPolling();
    });

    document.addEventListener('click', async e => {
      const btn = e.target?.closest?.('#chatCtxMenu [data-chat-ctx]');
      if (!btn) return;
      e.stopPropagation();
      const act = btn.dataset.chatCtx;
      const sid = chatCtxSessionId;
      closeChatCtxMenu();

      if (act === 'new') {
        document.querySelector('[data-chat-new]')?.click();
        return;
      }
      if (act === 'refresh') {
        await loadSessions(true);
        return;
      }
      if (!sid) return;
      const sess = S.sessions.find(s => s.id === sid);
      if (act === 'open') {
        document.querySelector(`.chat-sess-card[data-chat-select="${CSS.escape(sid)}"]`)?.click();
        return;
      }
      if (act === 'pin') {
        document.querySelector(`[data-chat-pin="${CSS.escape(sid)}"]`)?.click();
        return;
      }
      if (act === 'rename') {
        document.querySelector(`[data-chat-rename="${CSS.escape(sid)}"]`)?.click();
        return;
      }
      if (act === 'delete') {
        document.querySelector(`[data-chat-del="${CSS.escape(sid)}"]`)?.click();
        return;
      }
      if (act === 'copy_title' && sess) {
        const txt = String(sess.title || '新对话');
        try { await C().callBackend('copyText', { text: txt }); }
        catch { await navigator.clipboard?.writeText(txt).catch(() => {}); }
        C()?.toast?.('已复制对话标题');
        return;
      }
      if (act === 'ai_title') {
        C()?.toast?.('正在生成对话标题…');
        try {
          const updated = await C().callBackend('generateChatTitle', { id: sid });
          await loadSessions(false);
          if (sid === S.activeId) {
            if (S.detail?.session && updated?.title) S.detail.session.title = updated.title;
            updateHeaderInPlace();
          }
          if (updated?.title) C()?.toast?.(`标题已更新：${updated.title}`);
        } catch (err) {
          C()?.toast?.('生成标题失败：' + (err?.message || err), 'warn');
        }
      }
    });
  }

  let initialized = false;
  function init() {
    if (initialized) return;
    initialized = true;
    bindEvents();
  }

  window.StarHelmChat = {
    init,
    preload: () => {
      if (S.loaded) return Promise.resolve();
      if (S.loadPromise) return S.loadPromise;
      return loadSessions(true);
    },
    renderPanel,
    onActivate: () => {
      closeDrawer();
      const wasDirty = Boolean(S.dirty);
      S.dirty = false;
      if (!S.loaded || wasDirty || Date.now() - (S.lastLoadedAt || 0) > 15000) {
        void loadSessions(true);
      } else {
        updateHeaderInPlace();
        updateSessionListInPlace();
        syncRemoteChatPolling();
      }
    },
    onSyncStatusChanged: () => {
      if (getVisibleSurfaces().length > 0) {
        updateHeaderInPlace();
        updateSessionListInPlace();
      }
      syncRemoteChatPolling();
    },
    onBackendEvent,
    onStreamEvent,
    openDrawer,
    closeDrawer,
    toggleDrawer,
    isDrawerOpen: () => S.drawerOpen,
  };

  if (window.StarHelmCore) {
    window.StarHelmChat.init();
  }
})();
