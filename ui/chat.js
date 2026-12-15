// StarHelm Freeform AI Chat Module (Commercial-Grade Studio + Slide-Over Drawer + Live Streaming + @Task/@MR Refs)
(() => {
  'use strict';

  const C = () => window.StarHelmCore;
  const esc = s => (C()?.esc ? C().esc(s) : String(s ?? '').replace(/[&<>"']/g, m => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[m])));

  const MAX_PENDING_ATTACHMENTS = 8;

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
    clip: '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M21.44 11.05l-9.19 9.19a6 6 0 0 1-8.49-8.49l9.19-9.19a4 4 0 0 1 5.66 5.66l-9.2 9.19a2 2 0 0 1-2.83-2.83l8.49-8.48"/></svg>',
    at: '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="4"/><path d="M16 8v5a3 3 0 0 0 6 0v-1a10 10 0 1 0-3.92 7.94"/></svg>',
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
    sessions: [],
    activeId: '',
    detail: null, // { session, messages, running, streamingText, streamingEngine }
    detailReqSeq: 0,
    search: '',
    drawerOpen: false,
    input: '',
    pendingRefs: [],
    pendingAttachments: [], // [{ name, mimeType, dataBase64, isImage, previewUrl }]
    sendingSessionId: '', // '' | '__draft__' | sessionId
    stopPending: false,
    refPopOpen: false,
    refQuery: '',
    refItems: [],
    refActiveIdx: 0,
    refSearchTimer: null,
    refReqSeq: 0,
    renamingId: '',
    editingMsgId: '',
    editingMsgText: '',
    copiedMsgId: '',
    copiedTimer: null,
    draftStationId: '',
    draftRepoPath: '',
    draftIncludeCtx: true,
    pendingScrollBottom: false,
    compactSidebarOpen: false,
    eventTimer: null,
    pendingEventSid: '',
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

  function resolveAutoEngineHint(hasRepo) {
    const ui = C()?.ui;
    const stations = (ui?.snap?.stations || []).filter(st => !st.isCustom && st.ready);
    const settings = ui?.snap?.settings || {};
    const byId = id => stations.find(s => s.id === id);
    if (hasRepo) {
      for (const id of ['antigravity', 'claude', 'codex', 'cursor']) {
        const hit = byId(id);
        if (hit) return hit.name;
      }
    }
    if (settings.cloudAiBaseUrl && settings.cloudAiModel) {
      return settings.cloudAiModel;
    }
    for (const id of ['antigravity', 'claude', 'codex', 'cursor']) {
      const hit = byId(id);
      if (hit) return hit.name;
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
      includeWorkspaceCtx: S.draftIncludeCtx,
      running: false,
    };
  }

  function isRunningForActive() {
    const activeKey = S.activeId || '__draft__';
    if (S.sendingSessionId && S.sendingSessionId === activeKey) return true;
    return Boolean(S.activeId && S.detail?.session?.id === S.activeId && S.detail.running);
  }

  function getActiveContextRefSuggestion() {
    const core = C();
    const ui = core?.ui;
    if (!ui) return null;
    if (ui.activePanel === 'tasks' && ui.selectedId) {
      const t = (ui.snap?.tasks || []).find(x => x.id === ui.selectedId);
      if (t) {
        const lbl = t.externalId ? `${t.externalId} ${t.title}` : t.title;
        return { kind: 'task', id: t.id, label: lbl.slice(0, 44), sub: t.sourceProject || t.st || '' };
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
    try {
      const list = await C().callBackend('listChatSessions', null);
      S.sessions = Array.isArray(list) ? list : [];
      S.loaded = true;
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
    } catch {}
  }

  async function loadSessionDetail(id, scrollBottom) {
    if (!id) {
      S.detail = null;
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
    } catch {}
  }

  async function selectSession(id) {
    if (!id) {
      startNewDraftSession();
      return;
    }
    if (id === S.activeId && S.detail?.session?.id === id) return;
    S.activeId = id;
    S.renamingId = '';
    S.editingMsgId = '';
    S.refPopOpen = false;
    S.pendingRefs = [];
    updateAllRegions();
    await loadSessionDetail(id, true);
  }

  function startNewDraftSession() {
    S.activeId = '';
    S.detail = null;
    S.pendingRefs = [];
    revokeAttachments(S.pendingAttachments);
    S.pendingAttachments = [];
    S.refPopOpen = false;
    S.renamingId = '';
    S.editingMsgId = '';
    syncTextareaValue('');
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
    const stations = (ui?.snap?.stations || []).filter(st => !st.isCustom && st.ready);
    const customAgents = (ui?.snap?.settings?.customAgents || []).filter(a => a.enabled);
    const repos = ui?.snap?.settings?.repos || [];
    const curStation = String(sess.stationId || '');
    const curRepo = String(sess.repoPath || '');
    const incCtx = sess.includeWorkspaceCtx !== false;
    const autoHint = resolveAutoEngineHint(Boolean(curRepo));

    const repoOpts = [
      `<option value="">无关联仓库</option>`,
      ...repos.map(r => `<option value="${esc(r.path)}"${curRepo === r.path ? ' selected' : ''}>只读 · ${esc(r.name)}</option>`),
      ...(curRepo && !repos.some(r => r.path === curRepo) ? [`<option value="${esc(curRepo)}" selected>只读 · ${esc(curRepo.split(/[\\/]/).pop() || curRepo)}</option>`] : []),
    ].join('');

    const stationOpts = [
      `<option value="">${autoHint ? `自动 · ${esc(autoHint)}` : '自动引擎'}</option>`,
      ...stations.map(st => `<option value="${esc(st.id)}"${curStation === st.id ? ' selected' : ''}>${esc(st.name)}</option>`),
      ...customAgents.map(a => `<option value="${esc('custom:' + a.id)}"${curStation === 'custom:' + a.id ? ' selected' : ''}>${esc(a.name)}</option>`),
    ].join('');

    return `
      <div class="chat-capsules">
        <button type="button" class="chat-capsule-btn${incCtx ? ' active' : ''}" data-chat-toggle-ctx="1" title="自动带入星舵实时任务、评审与自动化概览">
          ${ICONS.globe}<span>工作概览</span>
        </button>
        <select class="chat-capsule-sel${curRepo ? ' is-active' : ''}" data-chat-repo="1" title="可选只读关联一个本地代码仓库">
          ${repoOpts}
        </select>
        <select class="chat-capsule-sel${curStation ? ' is-active' : ''}" data-chat-station="1" title="指定对话使用的 AI 引擎/工位">
          ${stationOpts}
        </select>
      </div>`;
  }

  function buildHeaderInnerHTML(mode) {
    const sess = currentSessionMeta();
    const isDrawer = mode === 'drawer';
    if (isDrawer) {
      return `
        <div class="chat-main-hd-l">
          <select class="native-sel" data-chat-drawer-sess="1" style="height:26px;font-size:12px;max-width:190px">
            <option value="">✦ 新对话</option>
            ${S.sessions.map(s => `<option value="${esc(s.id)}"${s.id === S.activeId ? ' selected' : ''}>${s.pinned ? '★ ' : ''}${esc(s.title || '新对话')}</option>`).join('')}
          </select>
          <button type="button" class="sb-mini-act" data-chat-new="1">+ 新建</button>
        </div>
        <div style="display:flex;align-items:center;gap:6px;flex-shrink:0">
          <button type="button" class="sb-mini-act" data-chat-expand="1" title="切换到完整对话视图">展开全屏</button>
          <button type="button" class="sb-mini-act" data-chat-close-drawer="1" title="关闭 (Esc)">✕</button>
        </div>
        <div style="width:100%;padding-top:4px">${buildCapsulesHTML(sess)}</div>`;
    }
    return `
      <div class="chat-main-hd-l">
        <button type="button" class="chat-sidebar-toggle" data-chat-toggle-sidebar="1" title="展开/收起会话列表">${ICONS.panelLeft}</button>
        ${S.renamingId && S.renamingId === sess.id
          ? `<input class="native-input" data-chat-rename-input="${esc(sess.id)}" value="${esc(sess.title || '')}" style="height:26px;font-size:13px;max-width:280px" />`
          : `<span class="chat-title-txt" data-chat-start-rename="${esc(sess.id)}" title="${sess.id ? '点击重命名对话' : ''}">${esc(sess.title || '新对话')}</span>`}
      </div>
      ${buildCapsulesHTML(sess)}`;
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

  function buildMessagesInnerHTML() {
    const msgs = S.detail?.session?.id === S.activeId ? (S.detail.messages || []) : [];
    const isRunning = isRunningForActive();
    const streamingText = (S.detail?.session?.id === S.activeId && S.detail.streamingText) ? String(S.detail.streamingText) : '';
    const streamingEng = (S.detail?.session?.id === S.activeId && S.detail.streamingEngine) ? String(S.detail.streamingEngine) : '';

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
        const refsHtml = (m.refs || []).length ? `<div class="chat-msg-refs">${m.refs.map(r =>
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

        return `
          <div class="chat-msg is-user" data-chat-msg-id="${esc(m.id)}">
            ${refsHtml}${attsHtml}
            <div class="chat-bubble">${esc(m.content || '（已发送附件）')}</div>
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
      const bodyInner = m.error
        ? `<div class="chat-err-box"><span>${esc(m.error)}</span>${!isRunning ? `<button type="button" class="sb-mini-act" data-chat-regen="${esc(m.id)}">重试</button>` : ''}</div>`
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
                </div>
              </div>
            </div>
          </div>
        </div>`;
    }).join('');

    const runningHtml = isRunning ? `
      <div class="chat-msg is-assistant is-latest is-streaming" data-chat-stream-row="1">
        <div class="chat-ast-row">
          <div class="chat-ast-avatar is-pulsing" aria-hidden="true">${ICONS.spark}</div>
          <div class="chat-ast-col">
            <div class="chat-bubble is-streaming" data-chat-stream-bubble="1" style="${streamingText ? '' : 'display:none'}">${streamingText ? renderMdSafe(streamingText) : ''}</div>
            <div class="chat-thinking" data-chat-stream-status="1">
              <span class="chat-thinking-dots"><i></i><i></i><i></i></span>
              <span>${streamingText ? `${streamingEng ? esc(streamingEng) + ' · ' : ''}正在输出…` : `${streamingEng ? esc(streamingEng) + ' ' : ''}正在思考…`}</span>
            </div>
          </div>
        </div>
      </div>` : '';

    return listHtml + runningHtml;
  }

  function buildRefPopoverHTML() {
    if (!S.refPopOpen) return '';
    return `
      <div class="chat-ref-pop" data-chat-ref-pop="1">
        ${S.refItems.length ? S.refItems.map((it, idx) => `
          <button type="button" class="chat-ref-item${idx === S.refActiveIdx ? ' active' : ''}" data-chat-pick-ref="${idx}">
            <span class="chat-ref-item-l">
              <span class="chat-ref-kind">${it.kind === 'codereview' ? 'MR' : '任务'}</span>
              <span class="chat-ref-lbl">${esc(it.label)}</span>
            </span>
            ${it.sub ? `<span class="chat-ref-sub">${esc(it.sub)}</span>` : ''}
          </button>`).join('') : `<div style="padding:10px;font-size:12px;color:var(--text-3);text-align:center">未找到匹配的任务或代码评审</div>`}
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

  function buildSendButtonHTML() {
    if (isRunningForActive()) {
      return `<button type="button" class="chat-send-btn is-stop" data-chat-stop="1" title="停止生成">${ICONS.stop}<span>${S.stopPending ? '停止中' : '停止'}</span></button>`;
    }
    const canSend = Boolean(String(S.input || '').trim() || S.pendingAttachments.length > 0);
    return `<button type="button" class="chat-send-btn${canSend ? ' is-ready' : ''}" data-chat-send="1" ${canSend ? '' : 'disabled'} title="发送 (Enter)">${ICONS.send}</button>`;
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
        parts.push(`
          <div class="chat-sess-card${isAct ? ' active' : ''}" data-chat-select="${esc(s.id)}">
            <div class="chat-sess-top">
              <span class="chat-sess-title" title="${esc(s.title || '新对话')}">
                ${s.running ? '<i class="s-dot run pulse"></i>' : (s.pinned ? `<span class="chat-pin-ico">${ICONS.star}</span>` : '')}
                <span class="chat-sess-title-txt">${esc(s.title || '新对话')}</span>
              </span>
              <span class="chat-sess-acts">
                <button type="button" class="chat-sess-act" data-chat-pin="${esc(s.id)}" title="${s.pinned ? '取消置顶' : '置顶'}">${s.pinned ? '★' : '☆'}</button>
                <button type="button" class="chat-sess-act" data-chat-rename="${esc(s.id)}" title="重命名">✎</button>
                <button type="button" class="chat-sess-act is-danger" data-chat-del="${esc(s.id)}" title="删除">✕</button>
              </span>
            </div>
            ${plainPreview ? `<div class="chat-sess-preview">${esc(plainPreview)}</div>` : ''}
            <div class="chat-sess-foot">
              <span>${s.repoPath ? '只读 · ' + esc(s.repoPath.split(/[\\/]/).pop()) : (s.includeWorkspaceCtx ? '含工作概览' : '纯对话')}</span>
              <span>${esc(fmtRelTime(s.updatedAt))}</span>
            </div>
          </div>`);
      }
    }
    return parts.join('');
  }

  function buildThreadShellHTML(mode) {
    return `
      <div class="chat-main-col" data-chat-surface="${mode}">
        <div class="chat-main-hd" data-chat-hd-slot="1">
          ${buildHeaderInnerHTML(mode)}
        </div>
        <div class="chat-messages-wrap">
          <div class="chat-messages" data-chat-scroll="${mode}">
            ${buildMessagesInnerHTML()}
          </div>
          <button type="button" class="chat-scroll-bottom-btn" data-chat-scroll-bottom="${mode}" title="回到底部" aria-label="回到底部">${ICONS.down}</button>
        </div>
        <div class="chat-composer-wrap">
          <div data-chat-ref-slot="1">${buildRefPopoverHTML()}</div>
          <div class="chat-composer-inner">
            <div data-chat-pending-slot="1">${buildPendingStripHTML(mode)}</div>
            <div class="chat-input-box">
              <div class="chat-drop-hint">松开鼠标添加到当前对话</div>
              <textarea class="chat-textarea" data-chat-input="${mode}" rows="2" placeholder="输入问题、贴截图或 @ 引用…">${esc(S.input)}</textarea>
              <div class="chat-composer-bar">
                <div class="chat-composer-tools">
                  <button type="button" class="chat-tool-btn" data-chat-open-ref="1" title="引用任务或代码评审 (@)">${ICONS.at}<span>引用</span></button>
                  <button type="button" class="chat-tool-btn" data-chat-pick-file="1" title="添加图片或文件附件">${ICONS.clip}<span>附件</span></button>
                  <input type="file" data-chat-file-input="1" multiple style="display:none" />
                </div>
                <div class="chat-composer-right">
                  <span class="chat-shortcut-hint">Enter 发送 · Shift+Enter 换行</span>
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
    const studio = document.getElementById('chatStudio');
    if (studio) {
      const h3 = studio.querySelector('.chat-list-hd h3');
      if (h3) h3.textContent = `对话 (${S.sessions.length})`;
      const clr = studio.querySelector('[data-chat-clear-search]');
      if (clr) clr.style.display = S.search ? '' : 'none';
      const ls = studio.querySelector('.chat-session-list');
      if (ls) {
        const prevScroll = ls.scrollTop;
        ls.innerHTML = buildSessionListInnerHTML();
        if (prevScroll > 0) ls.scrollTop = prevScroll;
      }
    }
    if (S.drawerOpen) {
      const sel = document.querySelector('#chatDrawerLayer [data-chat-drawer-sess]');
      if (sel && document.activeElement !== sel) {
        sel.innerHTML = `<option value="">✦ 新对话</option>${S.sessions.map(s => `<option value="${esc(s.id)}"${s.id === S.activeId ? ' selected' : ''}>${s.pinned ? '★ ' : ''}${esc(s.title || '新对话')}</option>`).join('')}`;
      }
    }
  }

  function updateHeaderInPlace() {
    for (const { root, mode } of getVisibleSurfaces()) {
      const hd = root.querySelector('[data-chat-hd-slot]');
      if (!hd) continue;
      if (S.renamingId && document.activeElement && hd.contains(document.activeElement) && document.activeElement.matches('[data-chat-rename-input]')) {
        continue;
      }
      hd.innerHTML = buildHeaderInnerHTML(mode);
    }
  }

  function updateMessagesInPlace() {
    const html = buildMessagesInnerHTML();
    let consumedScroll = false;
    for (const { root, mode } of getVisibleSurfaces()) {
      const ms = root.querySelector(`[data-chat-scroll="${mode}"]`);
      if (!ms) continue;
      const prevScroll = ms.scrollTop;
      const wasNearBottom = (ms.scrollHeight - ms.scrollTop - ms.clientHeight) < 72;
      ms.innerHTML = html;
      if (S.pendingScrollBottom || wasNearBottom) {
        ms.scrollTop = ms.scrollHeight;
        consumedScroll = true;
      } else if (prevScroll > 0) {
        ms.scrollTop = prevScroll;
      }
      syncScrollBottomBtn(ms);
      C()?.hydrateInlineImages?.(ms);
    }
    if (consumedScroll) S.pendingScrollBottom = false;
  }

  function updateStreamBubbleInPlace(text, engine) {
    let anyUpdated = false;
    for (const { root, mode } of getVisibleSurfaces()) {
      const ms = root.querySelector(`[data-chat-scroll="${mode}"]`);
      if (!ms) continue;
      const row = ms.querySelector('[data-chat-stream-row]');
      if (!row) continue;
      const wasNearBottom = (ms.scrollHeight - ms.scrollTop - ms.clientHeight) < 88;
      const bubble = row.querySelector('[data-chat-stream-bubble]');
      const status = row.querySelector('[data-chat-stream-status] span:last-child');
      if (bubble && text) {
        bubble.style.display = '';
        bubble.classList.add('is-streaming');
        bubble.innerHTML = renderMdSafe(text);
      }
      if (status) {
        status.textContent = text
          ? `${engine ? engine + ' · ' : ''}正在输出…`
          : `${engine ? engine + ' ' : ''}正在思考…`;
      }
      if (wasNearBottom) ms.scrollTop = ms.scrollHeight;
      syncScrollBottomBtn(ms);
      anyUpdated = true;
    }
    return anyUpdated;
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
    const html = buildSendButtonHTML();
    for (const { root } of getVisibleSurfaces()) {
      const slot = root.querySelector('[data-chat-send-slot]');
      if (slot) slot.innerHTML = html;
      const hint = root.querySelector('.chat-shortcut-hint');
      if (hint) hint.textContent = running ? 'Esc 停止生成' : 'Enter 发送 · Shift+Enter 换行';
    }
  }

  function updateAllRegions() {
    updateSessionListInPlace();
    updateHeaderInPlace();
    updateMessagesInPlace();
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
      stage.innerHTML = `
        <div class="chat-studio" id="chatStudio">
          <aside class="chat-list-col">
            <div class="chat-list-hd">
              <h3>对话 (${S.sessions.length})</h3>
              <button type="button" class="btn primary" data-chat-new="1" style="height:26px;font-size:11.5px;padding:0 10px">+ 新建</button>
            </div>
            <div class="chat-search-wrap">
              <input type="text" class="native-input" data-chat-search="1" value="${esc(S.search)}" placeholder="搜索对话…" />
              <button type="button" class="chat-search-clear" data-chat-clear-search="1" title="清空搜索" style="${S.search ? '' : 'display:none'}">×</button>
            </div>
            <div class="chat-session-list">
              ${buildSessionListInnerHTML()}
            </div>
          </aside>
          ${buildThreadShellHTML('page')}
        </div>`;
      const ms = stage.querySelector('[data-chat-scroll="page"]');
      if (ms) {
        bindScrollListener(ms);
        ms.scrollTop = ms.scrollHeight;
        syncScrollBottomBtn(ms);
        C()?.hydrateInlineImages?.(ms);
      }
      return;
    }
    updateAllRegions();
  }

  function ensureDrawerMounted() {
    const layer = document.getElementById('chatDrawerLayer');
    if (!layer) return null;
    if (!layer.querySelector('.chat-drawer-panel')) {
      layer.innerHTML = `
        <div class="chat-drawer-scrim" data-chat-close-drawer="1"></div>
        <div class="chat-drawer-panel" role="dialog" aria-label="星舵助手侧边对话">
          ${buildThreadShellHTML('drawer')}
        </div>`;
      bindScrollListener(layer.querySelector('[data-chat-scroll="drawer"]'));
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
    S.drawerOpen = false;
    S.refPopOpen = false;
    syncDrawerTriggerState();
    const layer = document.getElementById('chatDrawerLayer');
    if (layer) {
      layer.classList.remove('open');
      layer.setAttribute('aria-hidden', 'true');
    }
    updateRefPopoverInPlace();
  }

  function toggleDrawer() {
    if (S.drawerOpen) closeDrawer();
    else void openDrawer();
  }

  async function updateActiveSessionPatch(patch) {
    if (!S.activeId) {
      if (patch.stationId !== undefined) S.draftStationId = patch.stationId;
      if (patch.repoPath !== undefined) S.draftRepoPath = patch.repoPath;
      if (patch.includeWorkspaceCtx !== undefined) S.draftIncludeCtx = Boolean(patch.includeWorkspaceCtx);
      updateHeaderInPlace();
      return;
    }
    try {
      const updated = await C().callBackend('updateChatSession', { id: S.activeId, ...patch });
      if (updated?.id) {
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

  async function sendCurrentMessage() {
    const text = String(S.input || '').trim();
    if (!text && S.pendingAttachments.length === 0) return;
    if (isRunningForActive()) return;

    const sess = currentSessionMeta();
    const targetSessionId = S.activeId || '';
    const targetKey = targetSessionId || '__draft__';
    const prevRefs = [...S.pendingRefs];
    const prevAtts = [...S.pendingAttachments];
    const attsPayload = prevAtts.map(a => ({ name: a.name, mimeType: a.mimeType, dataBase64: a.dataBase64 }));

    S.sendingSessionId = targetKey;
    S.stopPending = false;
    S.editingMsgId = '';
    S.pendingRefs = [];
    S.pendingAttachments = [];
    S.refPopOpen = false;
    S.pendingScrollBottom = true;
    syncTextareaValue('');
    updatePendingStripInPlace();
    updateRefPopoverInPlace();
    updateMessagesInPlace();
    updateSendButtonInPlace();

    try {
      const res = await C().callBackend('sendChatMessage', {
        sessionId: targetSessionId,
        content: text,
        attachments: attsPayload,
        refs: prevRefs,
        stationId: sess.stationId || '',
        repoPath: sess.repoPath || '',
        includeWorkspaceCtx: sess.includeWorkspaceCtx !== false,
      });
      revokeAttachments(prevAtts);
      const wantStop = S.stopPending;
      S.sendingSessionId = '';
      S.stopPending = false;

      if (res?.session?.id) {
        const newSess = { ...res.session, running: !wantStop };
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
            streamingText: '',
            streamingEngine: '',
          };
          S.pendingScrollBottom = true;
        }
        updateAllRegions();
        if (wantStop) {
          C().callBackend('stopChatTurn', { sessionId: newSess.id }).catch(() => {});
        }
      } else {
        updateAllRegions();
      }
    } catch (err) {
      S.sendingSessionId = '';
      S.stopPending = false;
      S.pendingRefs = prevRefs;
      S.pendingAttachments = prevAtts;
      syncTextareaValue(text);
      updatePendingStripInPlace();
      updateMessagesInPlace();
      updateSendButtonInPlace();
      C()?.toast?.('发送失败：' + (err?.message || err), 'warn');
    }
  }

  async function regenerateMessage(messageId) {
    if (!S.activeId || isRunningForActive()) return;
    S.editingMsgId = '';
    S.stopPending = false;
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
        S.detail = {
          session: { ...res.session, running: true },
          messages: msgs.slice(0, cutIdx),
          running: true,
          streamingText: '',
          streamingEngine: '',
        };
        S.sessions = sortSessions(S.sessions.map(s => (s.id === res.session.id ? { ...s, ...res.session, running: true } : s)));
        updateAllRegions();
      }
    } catch (err) {
      C()?.toast?.('重新生成失败：' + (err?.message || err), 'warn');
    }
  }

  async function submitEditMessage(messageId, nextText) {
    const clean = String(nextText || '').trim();
    if (!clean) {
      C()?.toast?.('内容不能为空', 'warn');
      return;
    }
    if (!S.activeId || isRunningForActive()) return;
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
        S.detail = {
          session: { ...res.session, running: true },
          messages: updatedUser ? [...kept, updatedUser] : kept,
          running: true,
          streamingText: '',
          streamingEngine: '',
        };
        S.sessions = sortSessions(S.sessions.map(s => (s.id === res.session.id ? { ...s, ...res.session, running: true } : s)));
        updateAllRegions();
      }
    } catch (err) {
      C()?.toast?.('重发失败：' + (err?.message || err), 'warn');
    }
  }

  async function stopCurrentTurn() {
    if (!S.activeId) {
      if (S.sendingSessionId === '__draft__') {
        S.stopPending = true;
        updateSendButtonInPlace();
      }
      return;
    }
    S.stopPending = true;
    updateSendButtonInPlace();
    try {
      await C().callBackend('stopChatTurn', { sessionId: S.activeId });
      S.sendingSessionId = '';
      S.stopPending = false;
      await loadSessionDetail(S.activeId, true);
      await loadSessions(false);
      C()?.toast?.('已停止生成');
    } catch (err) {
      S.stopPending = false;
      updateSendButtonInPlace();
      C()?.toast?.('停止失败：' + (err?.message || err), 'warn');
    }
  }

  function triggerRefSearch(query) {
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

  function pickRefItem(idx) {
    const it = S.refItems[idx];
    if (!it) return;
    if (!S.pendingRefs.some(r => r.kind === it.kind && r.id === it.id)) {
      S.pendingRefs.push({ kind: it.kind, id: it.id, label: it.label, sub: it.sub || '' });
    }
    const stripped = String(S.input || '').replace(/@[^\s@]*$/, '').trimEnd();
    S.refPopOpen = false;
    syncTextareaValue(stripped);
    updateRefPopoverInPlace();
    updatePendingStripInPlace();
    setTimeout(() => focusActiveTextarea(), 10);
  }

  function addFilesToPending(fileList) {
    if (!fileList || !fileList.length) return;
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
      if (file.size > 15 * 1024 * 1024) {
        C()?.toast?.(`文件「${file.name}」超过 15MB 上限`, 'warn');
        continue;
      }
      remaining--;
      const isImg = String(file.type || '').startsWith('image/');
      const previewUrl = isImg ? URL.createObjectURL(file) : '';
      const reader = new FileReader();
      reader.onload = () => {
        const dataUrl = String(reader.result || '');
        if (S.pendingAttachments.length >= MAX_PENDING_ATTACHMENTS) {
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

  function onStreamEvent(payload) {
    const sid = payload?.sessionId || '';
    if (!sid || sid !== S.activeId) return;
    if (C()?.ui?.activePanel !== 'chat' && !S.drawerOpen) return;
    const text = String(payload?.text || '');
    const engine = String(payload?.engine || '');
    if (S.detail && S.detail.session?.id === sid) {
      S.detail.running = true;
      if (text) S.detail.streamingText = text;
      if (engine) S.detail.streamingEngine = engine;
    }
    if (!updateStreamBubbleInPlace(S.detail?.streamingText || text, S.detail?.streamingEngine || engine)) {
      updateMessagesInPlace();
    }
    updateSendButtonInPlace();
  }

  function onBackendEvent(payload) {
    const sid = payload?.sessionId || '';
    if (!S.loaded && C()?.ui?.activePanel !== 'chat' && !S.drawerOpen) return;
    if (sid && sid === S.activeId) S.pendingEventSid = sid;
    if (S.eventTimer) return;
    S.eventTimer = setTimeout(async () => {
      S.eventTimer = null;
      const targetSid = S.pendingEventSid;
      S.pendingEventSid = '';
      await loadSessions(false);
      if (targetSid && targetSid === S.activeId) {
        await loadSessionDetail(targetSid, true);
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
        if (S.refPopOpen) {
          S.refPopOpen = false;
          updateRefPopoverInPlace();
        }
        return;
      }

      if (target.closest('[data-chat-close-drawer]')) {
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
          S.activeId = id;
          S.renamingId = id;
          await loadSessionDetail(id, false);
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
        const hit = S.sessions.find(s => s.id === id);
        if (hit && Number(hit.messageCount || 0) > 0) {
          if (!window.confirm(`确定删除对话「${hit.title || '新对话'}」及其全部消息记录吗？`)) return;
        }
        try {
          await C().callBackend('deleteChatSession', { id });
          if (S.activeId === id) {
            S.activeId = '';
            S.detail = null;
          }
          await loadSessions(true);
          C()?.toast?.('已删除对话');
        } catch (err) {
          C()?.toast?.('删除失败：' + (err?.message || err), 'warn');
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
      if (target.closest('[data-chat-stop]')) {
        await stopCurrentTurn();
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
          S.copiedMsgId = mid;
          if (S.copiedTimer) clearTimeout(S.copiedTimer);
          updateMessagesInPlace();
          S.copiedTimer = setTimeout(() => {
            S.copiedMsgId = '';
            updateMessagesInPlace();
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
    });

    document.addEventListener('change', async e => {
      const target = e.target;
      if (!target.closest?.('#chatStudio, #chatDrawerLayer')) return;
      if (target.matches('[data-chat-repo]')) {
        await updateActiveSessionPatch({ repoPath: target.value || '' });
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
      if (target.matches('[data-chat-input]')) {
        const hadText = Boolean(String(S.input || '').trim());
        S.input = target.value || '';
        const hasText = Boolean(String(S.input || '').trim());
        if (hadText !== hasText) updateSendButtonInPlace();
        target.style.height = 'auto';
        target.style.height = Math.min(180, Math.max(44, target.scrollHeight)) + 'px';
        const match = S.input.match(/(?:^|\s)@([^\s@]{0,24})$/);
        if (match) {
          triggerRefSearch(match[1]);
        } else if (S.refPopOpen) {
          S.refPopOpen = false;
          updateRefPopoverInPlace();
        }
      }
    });

    document.addEventListener('keydown', async e => {
      // Global Ctrl+/ shortcut toggles the Slide-Over AI Chat Drawer from anywhere
      if ((e.ctrlKey || e.metaKey) && e.key === '/') {
        e.preventDefault();
        toggleDrawer();
        return;
      }
      // Ctrl+N inside Chat Studio starts a fresh conversation
      if ((e.ctrlKey || e.metaKey) && (e.key === 'n' || e.key === 'N') && !e.shiftKey && !e.altKey) {
        if (C()?.ui?.activePanel === 'chat' || S.drawerOpen) {
          e.preventDefault();
          startNewDraftSession();
          return;
        }
      }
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
      if (e.key === 'Escape') {
        if (S.refPopOpen) {
          S.refPopOpen = false;
          updateRefPopoverInPlace();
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
          await sendCurrentMessage();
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
      if (files.length > 0) {
        e.preventDefault();
        addFilesToPending(files);
      }
    });

    document.addEventListener('dragover', e => {
      const wrap = e.target?.closest?.('#chatStudio, #chatDrawerLayer');
      if (!wrap) return;
      const types = [...(e.dataTransfer?.types || [])];
      if (!types.includes('Files')) return;
      e.preventDefault();
      if (e.dataTransfer) e.dataTransfer.dropEffect = 'copy';
      wrap.querySelector('.chat-input-box')?.classList.add('is-drop-active');
    });

    document.addEventListener('dragleave', e => {
      const wrap = e.target?.closest?.('#chatStudio, #chatDrawerLayer');
      if (!wrap) return;
      if (!wrap.contains(e.relatedTarget)) {
        wrap.querySelector('.chat-input-box')?.classList.remove('is-drop-active');
      }
    });

    document.addEventListener('drop', e => {
      const wrap = e.target?.closest?.('#chatStudio, #chatDrawerLayer');
      if (!wrap) return;
      wrap.querySelector('.chat-input-box')?.classList.remove('is-drop-active');
      const files = e.dataTransfer?.files;
      if (!files || !files.length) return;
      e.preventDefault();
      e.stopPropagation();
      addFilesToPending(files);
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
    renderPanel,
    onActivate: () => {
      closeDrawer();
      void loadSessions(true);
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
