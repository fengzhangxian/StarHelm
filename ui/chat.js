// StarHelm Freeform AI Chat Module (Full-Page Studio + Global Slide-Over Drawer + @Task/@MR Refs)
(() => {
  'use strict';

  const C = () => window.StarHelmCore;
  const esc = s => (C()?.esc ? C().esc(s) : String(s ?? '').replace(/[&<>"']/g, m => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[m])));

  const MAX_PENDING_ATTACHMENTS = 8;

  const STARTER_PROMPTS = [
    { label: '盘点今日待办', text: '结合星舵当前工作概览，帮我盘点今天最需要优先处理的任务和已逾期/待确认事项，按优先级列一个简洁清单。' },
    { label: '总结本周进展', text: '结合星舵当前任务与评审状态，帮我整理一份简洁清晰的工作进展同步，适合直接发给团队或负责人。' },
    { label: '分析报错或截图', text: '我准备贴一段报错日志或截图，请帮我分析可能原因并给出排查步骤。' },
    { label: '润色钉钉回复', text: '帮我把下面这段打算发到钉钉群里的沟通内容润色得更自然简洁、重点明确：\n\n' },
  ];

  const S = {
    loaded: false,
    sessions: [],
    activeId: '',
    detail: null, // { session, messages, running, streamingText }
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
    draftStationId: '',
    draftRepoPath: '',
    draftIncludeCtx: true,
    pendingScrollBottom: false,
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

    const repoOpts = [
      `<option value="">无关联仓库</option>`,
      ...repos.map(r => `<option value="${esc(r.path)}"${curRepo === r.path ? ' selected' : ''}>只读 · ${esc(r.name)}</option>`),
      ...(curRepo && !repos.some(r => r.path === curRepo) ? [`<option value="${esc(curRepo)}" selected>只读 · ${esc(curRepo.split(/[\\/]/).pop() || curRepo)}</option>`] : []),
    ].join('');

    const stationOpts = [
      `<option value="">自动引擎</option>`,
      ...stations.map(st => `<option value="${esc(st.id)}"${curStation === st.id ? ' selected' : ''}>${esc(st.name)}</option>`),
      ...customAgents.map(a => `<option value="${esc('custom:' + a.id)}"${curStation === 'custom:' + a.id ? ' selected' : ''}>${esc(a.name)}</option>`),
    ].join('');

    return `
      <div class="chat-capsules">
        <button type="button" class="chat-capsule-btn${incCtx ? ' active' : ''}" data-chat-toggle-ctx="1" title="自动带入星舵实时任务、评审与自动化概览">
          <span>工作概览</span>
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
            <option value="">✨ 新对话</option>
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
        ${S.renamingId && S.renamingId === sess.id
          ? `<input class="native-input" data-chat-rename-input="${esc(sess.id)}" value="${esc(sess.title || '')}" style="height:26px;font-size:13px;max-width:260px" />`
          : `<span class="chat-title-txt" data-chat-start-rename="${esc(sess.id)}" title="${sess.id ? '点击重命名对话' : ''}">${esc(sess.title || '新对话')}</span>`}
      </div>
      ${buildCapsulesHTML(sess)}`;
  }

  function buildMessagesInnerHTML() {
    const msgs = S.detail?.session?.id === S.activeId ? (S.detail.messages || []) : [];
    const isRunning = isRunningForActive();
    const streamingText = (S.detail?.session?.id === S.activeId && S.detail.streamingText) ? String(S.detail.streamingText) : '';

    if (msgs.length === 0 && !isRunning) {
      return `
        <div class="chat-empty-state">
          <div class="chat-empty-logo">✦</div>
          <div class="chat-empty-title">星舵助手</div>
          <div class="chat-starters">
            ${STARTER_PROMPTS.map((st, idx) => `<button type="button" class="chat-starter-chip" data-chat-starter="${idx}">${esc(st.label)}</button>`).join('')}
          </div>
        </div>`;
    }

    const listHtml = msgs.map(m => {
      const isUser = m.role === 'user';
      const refsHtml = (m.refs || []).length ? `<div class="chat-msg-refs">${m.refs.map(r =>
        `<span class="chat-ref-pill">${r.kind === 'codereview' ? 'MR' : '任务'} · ${esc(r.label)}</span>`).join('')}</div>` : '';
      const attsHtml = (m.attachments || []).length ? `<div class="chat-msg-atts">${m.attachments.map(a =>
        `<span class="chat-att-chip">${a.isImage ? '🖼' : '📎'} ${esc(a.name)}</span>`).join('')}</div>` : '';
      const bodyHtml = isUser
        ? `${refsHtml}${attsHtml}<div class="chat-bubble">${esc(m.content || '（已发送附件）')}</div>`
        : `<div class="chat-bubble">${m.error ? `<div class="chat-err-box">${esc(m.error)}</div>` : renderMdSafe(m.content)}</div>`;
      const metaText = [m.engine || '', m.createdAt ? fmtRelTime(m.createdAt) : ''].filter(Boolean).join(' · ');
      const footHtml = !isUser ? `
        <div class="chat-msg-foot">
          <span class="chat-msg-meta">${esc(metaText)}</span>
          ${m.content ? `
            <div class="chat-msg-acts">
              <button type="button" class="sb-mini-act" data-chat-copy="${esc(m.id)}">复制</button>
              <button type="button" class="sb-mini-act" data-chat-to-task="${esc(m.id)}">转为任务</button>
              <button type="button" class="sb-mini-act" data-chat-to-auto="${esc(m.id)}">转为自动化</button>
            </div>` : ''}
        </div>` : '';
      return `<div class="chat-msg ${isUser ? 'is-user' : 'is-assistant'}">${bodyHtml}${footHtml}</div>`;
    }).join('');

    const runningHtml = isRunning ? `
      <div class="chat-msg is-assistant">
        ${streamingText ? `<div class="chat-bubble">${renderMdSafe(streamingText)}</div>` : ''}
        <div class="chat-thinking">
          <span class="chat-thinking-dot"></span>
          <span>${streamingText ? '正在继续生成…' : '正在思考并整理回复…'}</span>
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
        ${showQuickRef ? `<button type="button" class="chat-tool-btn" data-chat-add-ctx-ref="1">+ 引用当前${quickCtxRef.kind === 'codereview' ? '评审' : '任务'}：${esc(quickCtxRef.label.slice(0, 22))}</button>` : ''}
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
      return `<button type="button" class="btn danger" data-chat-stop="1" style="height:28px;font-size:12px;padding:0 12px">${S.stopPending ? '停止中…' : '停止生成'}</button>`;
    }
    return `<button type="button" class="btn primary" data-chat-send="1" style="height:28px;font-size:12px;padding:0 14px">发送</button>`;
  }

  function buildSessionListInnerHTML() {
    const q = S.search.trim().toLowerCase();
    const filtered = q
      ? S.sessions.filter(s => String(s.title || '').toLowerCase().includes(q) || String(s.lastPreview || '').toLowerCase().includes(q))
      : S.sessions;
    if (!filtered.length) {
      return `<div class="smart-rec-empty" style="margin-top:24px">${q ? '没有匹配的对话' : '暂无历史对话'}</div>`;
    }
    return filtered.map(s => {
      const isAct = s.id === S.activeId;
      const plainPreview = s.lastPreview ? (C()?.stripMdPlain ? C().stripMdPlain(s.lastPreview) : s.lastPreview) : '';
      return `
        <div class="chat-sess-card${isAct ? ' active' : ''}" data-chat-select="${esc(s.id)}">
          <div class="chat-sess-top">
            <span class="chat-sess-title" title="${esc(s.title || '新对话')}">
              ${s.running ? '<i class="s-dot run pulse"></i>' : (s.pinned ? '<span style="color:var(--warn);flex-shrink:0">★</span>' : '')}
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
        </div>`;
    }).join('');
  }

  function buildThreadShellHTML(mode) {
    return `
      <div class="chat-main-col" data-chat-surface="${mode}">
        <div class="chat-main-hd" data-chat-hd-slot="1">
          ${buildHeaderInnerHTML(mode)}
        </div>
        <div class="chat-messages" data-chat-scroll="${mode}">
          ${buildMessagesInnerHTML()}
        </div>
        <div class="chat-composer-wrap">
          <div data-chat-ref-slot="1">${buildRefPopoverHTML()}</div>
          <div class="chat-composer-inner">
            <div data-chat-pending-slot="1">${buildPendingStripHTML(mode)}</div>
            <div class="chat-input-box">
              <textarea class="chat-textarea" data-chat-input="${mode}" rows="2" placeholder="输入问题、贴截图或 @ 引用…">${esc(S.input)}</textarea>
              <div class="chat-composer-bar">
                <div class="chat-composer-tools">
                  <button type="button" class="chat-tool-btn" data-chat-open-ref="1" title="引用任务或代码评审 (@)">@ 引用</button>
                  <button type="button" class="chat-tool-btn" data-chat-pick-file="1" title="添加图片或文件附件">📎 附件</button>
                  <input type="file" data-chat-file-input="1" multiple style="display:none" />
                </div>
                <div data-chat-send-slot="1">
                  ${buildSendButtonHTML()}
                </div>
              </div>
            </div>
          </div>
        </div>
      </div>`;
  }

  function updateSessionListInPlace() {
    const studio = document.getElementById('chatStudio');
    if (studio) {
      const h3 = studio.querySelector('.chat-list-hd h3');
      if (h3) h3.textContent = `对话 (${S.sessions.length})`;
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
        sel.innerHTML = `<option value="">✨ 新对话</option>${S.sessions.map(s => `<option value="${esc(s.id)}"${s.id === S.activeId ? ' selected' : ''}>${s.pinned ? '★ ' : ''}${esc(s.title || '新对话')}</option>`).join('')}`;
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
      const wasNearBottom = (ms.scrollHeight - ms.scrollTop - ms.clientHeight) < 64;
      ms.innerHTML = html;
      if (S.pendingScrollBottom || wasNearBottom) {
        ms.scrollTop = ms.scrollHeight;
        consumedScroll = true;
      } else if (prevScroll > 0) {
        ms.scrollTop = prevScroll;
      }
      C()?.hydrateInlineImages?.(ms);
    }
    if (consumedScroll) S.pendingScrollBottom = false;
  }

  function updatePendingStripInPlace() {
    for (const { root, mode } of getVisibleSurfaces()) {
      const slot = root.querySelector('[data-chat-pending-slot]');
      if (slot) slot.innerHTML = buildPendingStripHTML(mode);
    }
  }

  function updateRefPopoverInPlace() {
    const html = buildRefPopoverHTML();
    for (const { root } of getVisibleSurfaces()) {
      const slot = root.querySelector('[data-chat-ref-slot]');
      if (slot) slot.innerHTML = html;
    }
  }

  function updateSendButtonInPlace() {
    const html = buildSendButtonHTML();
    for (const { root } of getVisibleSurfaces()) {
      const slot = root.querySelector('[data-chat-send-slot]');
      if (slot) slot.innerHTML = html;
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
            </div>
            <div class="chat-session-list">
              ${buildSessionListInnerHTML()}
            </div>
          </aside>
          ${buildThreadShellHTML('page')}
        </div>`;
      const ms = stage.querySelector('[data-chat-scroll="page"]');
      if (ms) {
        ms.scrollTop = ms.scrollHeight;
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
      if (S.detail?.session?.id === S.activeId) {
        S.detail.running = false;
        S.detail.session.running = false;
      }
      S.sendingSessionId = '';
      S.stopPending = false;
      updateMessagesInPlace();
      updateSendButtonInPlace();
      updateSessionListInPlace();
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
        startNewDraftSession();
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
        const item = STARTER_PROMPTS[Number(starterBtn.dataset.chatStarter)];
        if (item) {
          syncTextareaValue(item.text);
          if (item.label === '盘点今日待办' || item.label === '总结本周进展') {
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
      const copyBtn = target.closest('[data-chat-copy]');
      if (copyBtn) {
        const mid = copyBtn.dataset.chatCopy;
        const msg = (S.detail?.messages || []).find(m => m.id === mid);
        if (msg?.content) {
          await C()?.copyTextSafe?.(msg.content);
          C()?.toast?.('已复制回复内容');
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
      if (target.matches('[data-chat-input]')) {
        S.input = target.value || '';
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
      if (e.key === 'Escape') {
        if (S.refPopOpen) {
          S.refPopOpen = false;
          updateRefPopoverInPlace();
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
    openDrawer,
    closeDrawer,
    toggleDrawer,
    isDrawerOpen: () => S.drawerOpen,
  };

  if (window.StarHelmCore) {
    window.StarHelmChat.init();
  }
})();
