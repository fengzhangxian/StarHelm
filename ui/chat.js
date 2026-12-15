// StarHelm Freeform AI Chat Module (Full-Page Studio + Global Slide-Over Drawer + @Task/@MR Refs)
(() => {
  'use strict';

  const C = () => window.StarHelmCore;
  const esc = s => (C()?.esc ? C().esc(s) : String(s ?? '').replace(/[&<>"']/g, m => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[m])));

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
    search: '',
    drawerOpen: false,
    input: '',
    pendingRefs: [],
    pendingAttachments: [], // [{ name, mimeType, dataBase64, isImage, previewUrl }]
    sending: false,
    refPopOpen: false,
    refQuery: '',
    refItems: [],
    refActiveIdx: 0,
    refSearchTimer: null,
    renamingId: '',
    draftStationId: '',
    draftRepoPath: '',
    draftIncludeCtx: true,
    pendingScrollBottom: false,
  };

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
        await loadSessionDetail(S.activeId);
        return;
      }
      rerenderVisible();
    } catch {}
  }

  async function loadSessionDetail(id, scrollBottom) {
    if (!id) {
      S.detail = null;
      rerenderVisible();
      return;
    }
    try {
      const det = await C().callBackend('getChatSession', { id });
      if (S.activeId !== id) return;
      S.detail = det || null;
      if (scrollBottom) S.pendingScrollBottom = true;
      rerenderVisible();
    } catch {}
  }

  function startNewDraftSession() {
    S.activeId = '';
    S.detail = null;
    S.input = '';
    S.pendingRefs = [];
    S.pendingAttachments = [];
    S.refPopOpen = false;
    S.renamingId = '';
    rerenderVisible();
    setTimeout(() => focusActiveTextarea(), 20);
  }

  function focusActiveTextarea() {
    if (S.drawerOpen) {
      document.querySelector('#chatDrawerLayer .chat-textarea')?.focus();
    } else {
      document.querySelector('#chatStudio .chat-textarea')?.focus();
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

  function buildThreadHTML(mode) {
    const sess = currentSessionMeta();
    const msgs = S.detail?.session?.id === S.activeId ? (S.detail.messages || []) : [];
    const isRunning = Boolean(S.detail?.session?.id === S.activeId && S.detail.running) || S.sending;
    const isDrawer = mode === 'drawer';

    const quickCtxRef = isDrawer ? getActiveContextRefSuggestion() : null;
    const showQuickRef = quickCtxRef && !S.pendingRefs.some(r => r.kind === quickCtxRef.kind && r.id === quickCtxRef.id);

    const headerHtml = isDrawer ? `
      <div class="chat-main-hd">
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
        <div style="width:100%;padding-top:4px">${buildCapsulesHTML(sess)}</div>
      </div>` : `
      <div class="chat-main-hd">
        <div class="chat-main-hd-l">
          ${S.renamingId && S.renamingId === sess.id
            ? `<input class="native-input" data-chat-rename-input="${esc(sess.id)}" value="${esc(sess.title || '')}" style="height:26px;font-size:13px;max-width:260px" />`
            : `<span class="chat-title-txt" data-chat-start-rename="${esc(sess.id)}" title="${sess.id ? '点击重命名对话' : ''}">${esc(sess.title || '新对话')}</span>`}
        </div>
        ${buildCapsulesHTML(sess)}
      </div>`;

    const messagesHtml = msgs.length === 0 && !isRunning ? `
      <div class="chat-empty-state">
        <div class="chat-empty-logo">✦</div>
        <div class="chat-empty-title">星舵助手</div>
        <div class="chat-starters">
          ${STARTER_PROMPTS.map((st, idx) => `<button type="button" class="chat-starter-chip" data-chat-starter="${idx}">${esc(st.label)}</button>`).join('')}
        </div>
      </div>` : `
      ${msgs.map(m => {
        const isUser = m.role === 'user';
        const refsHtml = (m.refs || []).length ? `<div class="chat-msg-refs">${m.refs.map(r =>
          `<span class="chat-ref-pill">${r.kind === 'codereview' ? 'MR' : '任务'} · ${esc(r.label)}</span>`).join('')}</div>` : '';
        const attsHtml = (m.attachments || []).length ? `<div class="chat-msg-atts">${m.attachments.map(a =>
          `<span class="chat-att-chip">${a.isImage ? '🖼' : '📎'} ${esc(a.name)}</span>`).join('')}</div>` : '';
        const bodyHtml = isUser
          ? `${refsHtml}${attsHtml}<div class="chat-bubble">${esc(m.content || '（已发送附件）')}</div>`
          : `<div class="chat-bubble">${m.error ? `<div class="chat-err-box">${esc(m.error)}</div>` : renderMdSafe(m.content)}</div>`;
        const footHtml = !isUser ? `
          <div class="chat-msg-foot">
            <span class="chat-msg-meta">${m.engine ? esc(m.engine) : ''}${m.createdAt ? ' · ' + esc(fmtRelTime(m.createdAt)) : ''}</span>
            ${m.content ? `
              <div class="chat-msg-acts">
                <button type="button" class="sb-mini-act" data-chat-copy="${esc(m.id)}">复制</button>
                <button type="button" class="sb-mini-act" data-chat-to-task="${esc(m.id)}">转为任务</button>
                <button type="button" class="sb-mini-act" data-chat-to-auto="${esc(m.id)}">转为自动化</button>
              </div>` : ''}
          </div>` : '';
        return `<div class="chat-msg ${isUser ? 'is-user' : 'is-assistant'}">${bodyHtml}${footHtml}</div>`;
      }).join('')}
      ${isRunning ? `
        <div class="chat-msg is-assistant">
          <div class="chat-thinking">
            <span class="chat-thinking-dot"></span>
            <span>正在思考并整理回复…</span>
          </div>
        </div>` : ''}`;

    const refPopHtml = S.refPopOpen ? `
      <div class="chat-ref-pop" data-chat-ref-pop="1">
        ${S.refItems.length ? S.refItems.map((it, idx) => `
          <button type="button" class="chat-ref-item${idx === S.refActiveIdx ? ' active' : ''}" data-chat-pick-ref="${idx}">
            <span class="chat-ref-item-l">
              <span class="chat-ref-kind">${it.kind === 'codereview' ? 'MR' : '任务'}</span>
              <span class="chat-ref-lbl">${esc(it.label)}</span>
            </span>
            ${it.sub ? `<span class="chat-ref-sub">${esc(it.sub)}</span>` : ''}
          </button>`).join('') : `<div style="padding:10px;font-size:12px;color:var(--text-3);text-align:center">未找到匹配的任务或代码评审</div>`}
      </div>` : '';

    const pendingStrip = (S.pendingRefs.length || S.pendingAttachments.length || showQuickRef) ? `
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
      </div>` : '';

    return `
      <div class="chat-main-col" data-chat-surface="${mode}">
        ${headerHtml}
        <div class="chat-messages" data-chat-scroll="${mode}">
          ${messagesHtml}
        </div>
        <div class="chat-composer-wrap">
          ${refPopHtml}
          <div class="chat-composer-inner">
            ${pendingStrip}
            <div class="chat-input-box">
              <textarea class="chat-textarea" data-chat-input="${mode}" rows="2" placeholder="输入问题、贴截图或输入 @ 引用任务/评审… (Enter 发送，Shift+Enter 换行)">${esc(S.input)}</textarea>
              <div class="chat-composer-bar">
                <div class="chat-composer-tools">
                  <button type="button" class="chat-tool-btn" data-chat-open-ref="1" title="引用任务或代码评审 (@)">@ 引用</button>
                  <button type="button" class="chat-tool-btn" data-chat-pick-file="1" title="添加图片或文件附件">📎 附件</button>
                  <input type="file" data-chat-file-input="1" multiple style="display:none" />
                </div>
                <div>
                  ${isRunning
                    ? `<button type="button" class="btn danger" data-chat-stop="1" style="height:28px;font-size:12px;padding:0 12px">停止生成</button>`
                    : `<button type="button" class="btn primary" data-chat-send="1" style="height:28px;font-size:12px;padding:0 14px">发送</button>`}
                </div>
              </div>
            </div>
          </div>
        </div>
      </div>`;
  }

  function renderPanel(stage) {
    if (!stage) return;
    if (!S.loaded) {
      loadSessions(true);
    }
    const q = S.search.trim().toLowerCase();
    const filtered = q
      ? S.sessions.filter(s => String(s.title || '').toLowerCase().includes(q) || String(s.lastPreview || '').toLowerCase().includes(q))
      : S.sessions;

    const prevListScroll = stage.querySelector('.chat-session-list')?.scrollTop || 0;
    const prevMsgScrollEl = stage.querySelector('[data-chat-scroll="page"]');
    const prevMsgScroll = prevMsgScrollEl?.scrollTop || 0;
    const wasNearBottom = !prevMsgScrollEl || (prevMsgScrollEl.scrollHeight - prevMsgScrollEl.scrollTop - prevMsgScrollEl.clientHeight < 60);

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
            ${filtered.length ? filtered.map(s => {
              const isAct = s.id === S.activeId;
              return `
                <div class="chat-sess-card${isAct ? ' active' : ''}" data-chat-select="${esc(s.id)}">
                  <div class="chat-sess-top">
                    <span class="chat-sess-title">
                      ${s.running ? '<i class="s-dot run pulse"></i>' : (s.pinned ? '<span style="color:var(--warn)">★</span>' : '')}
                      <span>${esc(s.title || '新对话')}</span>
                    </span>
                    <span class="chat-sess-acts">
                      <button type="button" class="chat-sess-act" data-chat-pin="${esc(s.id)}" title="${s.pinned ? '取消置顶' : '置顶'}">${s.pinned ? '★' : '☆'}</button>
                      <button type="button" class="chat-sess-act" data-chat-rename="${esc(s.id)}" title="重命名">✎</button>
                      <button type="button" class="chat-sess-act is-danger" data-chat-del="${esc(s.id)}" title="删除">✕</button>
                    </span>
                  </div>
                  ${s.lastPreview ? `<div class="chat-sess-preview">${esc(s.lastPreview)}</div>` : ''}
                  <div class="chat-sess-foot">
                    <span>${s.repoPath ? '只读 · ' + esc(s.repoPath.split(/[\\/]/).pop()) : (s.includeWorkspaceCtx ? '含工作概览' : '纯对话')}</span>
                    <span>${esc(fmtRelTime(s.updatedAt))}</span>
                  </div>
                </div>`;
            }).join('') : `<div class="smart-rec-empty" style="margin-top:24px">${q ? '没有匹配的对话' : '点击右上角「+ 新建」或在右侧直接提问'}</div>`}
          </div>
        </aside>
        ${buildThreadHTML('page')}
      </div>`;

    const ls = stage.querySelector('.chat-session-list');
    if (ls && prevListScroll > 0) ls.scrollTop = prevListScroll;
    const ms = stage.querySelector('[data-chat-scroll="page"]');
    if (ms) {
      if (S.pendingScrollBottom || wasNearBottom) {
        ms.scrollTop = ms.scrollHeight;
        S.pendingScrollBottom = false;
      } else if (prevMsgScroll > 0) {
        ms.scrollTop = prevMsgScroll;
      }
    }
    C()?.hydrateInlineImages?.(stage);
  }

  function renderDrawer() {
    const layer = document.getElementById('chatDrawerLayer');
    if (!layer) return;
    layer.classList.toggle('open', S.drawerOpen);
    layer.setAttribute('aria-hidden', S.drawerOpen ? 'false' : 'true');
    if (!S.drawerOpen) return;

    const prevScrollEl = layer.querySelector('[data-chat-scroll="drawer"]');
    const prevScroll = prevScrollEl?.scrollTop || 0;
    const wasNearBottom = !prevScrollEl || (prevScrollEl.scrollHeight - prevScrollEl.scrollTop - prevScrollEl.clientHeight < 60);

    layer.innerHTML = `
      <div class="chat-drawer-scrim" data-chat-close-drawer="1"></div>
      <div class="chat-drawer-panel" role="dialog" aria-label="星舵助手侧边对话">
        ${buildThreadHTML('drawer')}
      </div>`;

    const ms = layer.querySelector('[data-chat-scroll="drawer"]');
    if (ms) {
      if (S.pendingScrollBottom || wasNearBottom) {
        ms.scrollTop = ms.scrollHeight;
        S.pendingScrollBottom = false;
      } else if (prevScroll > 0) {
        ms.scrollTop = prevScroll;
      }
    }
    C()?.hydrateInlineImages?.(layer);
  }

  function rerenderVisible() {
    if (C()?.ui?.activePanel === 'chat') {
      const stage = document.getElementById('mainStage');
      if (stage) renderPanel(stage);
    }
    if (S.drawerOpen) {
      renderDrawer();
    }
  }

  async function openDrawer() {
    if (C()?.ui?.activePanel === 'chat') {
      focusActiveTextarea();
      return;
    }
    S.drawerOpen = true;
    renderDrawer();
    if (!S.loaded) {
      await loadSessions(true);
    } else if (S.activeId && (!S.detail || S.detail.session?.id !== S.activeId)) {
      await loadSessionDetail(S.activeId, true);
    }
    setTimeout(() => focusActiveTextarea(), 40);
  }

  function closeDrawer() {
    if (!S.drawerOpen) return;
    S.drawerOpen = false;
    S.refPopOpen = false;
    renderDrawer();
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
      rerenderVisible();
      return;
    }
    try {
      const updated = await C().callBackend('updateChatSession', { id: S.activeId, ...patch });
      if (updated?.id) {
        S.sessions = S.sessions.map(s => (s.id === updated.id ? { ...s, ...updated } : s));
        if (S.detail?.session?.id === updated.id) S.detail.session = { ...S.detail.session, ...updated };
      }
      rerenderVisible();
    } catch (err) {
      C()?.toast?.('更新会话配置失败：' + (err?.message || err), 'warn');
    }
  }

  async function sendCurrentMessage() {
    const text = String(S.input || '').trim();
    if (!text && S.pendingAttachments.length === 0) return;
    if (S.sending) return;
    const sess = currentSessionMeta();
    const refs = [...S.pendingRefs];
    const atts = S.pendingAttachments.map(a => ({ name: a.name, mimeType: a.mimeType, dataBase64: a.dataBase64 }));

    S.sending = true;
    S.input = '';
    S.pendingRefs = [];
    S.pendingAttachments = [];
    S.refPopOpen = false;
    S.pendingScrollBottom = true;
    rerenderVisible();

    try {
      const res = await C().callBackend('sendChatMessage', {
        sessionId: S.activeId || '',
        content: text,
        attachments: atts,
        refs,
        stationId: sess.stationId || '',
        repoPath: sess.repoPath || '',
        includeWorkspaceCtx: sess.includeWorkspaceCtx !== false,
      });
      S.sending = false;
      if (res?.session?.id) {
        S.activeId = res.session.id;
        await loadSessions(false);
        await loadSessionDetail(S.activeId, true);
      }
    } catch (err) {
      S.sending = false;
      S.input = text;
      rerenderVisible();
      C()?.toast?.('发送失败：' + (err?.message || err), 'warn');
    }
  }

  async function stopCurrentTurn() {
    if (!S.activeId) return;
    try {
      await C().callBackend('stopChatTurn', { sessionId: S.activeId });
      if (S.detail?.session?.id === S.activeId) {
        S.detail.running = false;
        S.detail.session.running = false;
      }
      S.sending = false;
      rerenderVisible();
      C()?.toast?.('已停止生成');
    } catch {}
  }

  function triggerRefSearch(query) {
    S.refQuery = query;
    S.refPopOpen = true;
    S.refActiveIdx = 0;
    if (S.refSearchTimer) clearTimeout(S.refSearchTimer);
    S.refSearchTimer = setTimeout(async () => {
      try {
        const items = await C().callBackend('searchChatRefs', { query, limit: 14 });
        S.refItems = Array.isArray(items) ? items : [];
        S.refActiveIdx = 0;
        rerenderVisible();
      } catch {}
    }, 80);
  }

  function pickRefItem(idx) {
    const it = S.refItems[idx];
    if (!it) return;
    if (!S.pendingRefs.some(r => r.kind === it.kind && r.id === it.id)) {
      S.pendingRefs.push({ kind: it.kind, id: it.id, label: it.label, sub: it.sub || '' });
    }
    // Strip trailing "@query" token from composer input if triggered by typing @
    S.input = String(S.input || '').replace(/@[^\s@]*$/, '').trimEnd();
    S.refPopOpen = false;
    rerenderVisible();
    setTimeout(() => focusActiveTextarea(), 10);
  }

  function addFilesToPending(fileList) {
    if (!fileList || !fileList.length) return;
    for (const file of [...fileList]) {
      if (file.size > 15 * 1024 * 1024) {
        C()?.toast?.(`文件「${file.name}」超过 15MB 上限`, 'warn');
        continue;
      }
      const reader = new FileReader();
      reader.onload = () => {
        const dataUrl = String(reader.result || '');
        const isImg = String(file.type || '').startsWith('image/');
        S.pendingAttachments.push({
          name: file.name || (isImg ? `screenshot-${Date.now()}.png` : 'attachment'),
          mimeType: file.type || 'application/octet-stream',
          dataBase64: dataUrl,
          isImage: isImg,
          previewUrl: isImg ? dataUrl : '',
        });
        rerenderVisible();
      };
      reader.readAsDataURL(file);
    }
  }

  async function onBackendEvent(payload) {
    const sid = payload?.sessionId;
    if (!S.loaded && C()?.ui?.activePanel !== 'chat' && !S.drawerOpen) return;
    await loadSessions(false);
    if (sid && sid === S.activeId) {
      await loadSessionDetail(sid, true);
    }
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
          rerenderVisible();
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
          await C().callBackend('updateChatSession', { id, pinned: !hit.pinned });
          await loadSessions(false);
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
          setTimeout(() => document.querySelector(`[data-chat-rename-input="${CSS.escape(id)}"]`)?.select(), 20);
        }
        return;
      }
      const startRen = target.closest('[data-chat-start-rename]');
      if (startRen && startRen.dataset.chatStartRename) {
        S.renamingId = startRen.dataset.chatStartRename;
        rerenderVisible();
        setTimeout(() => document.querySelector(`[data-chat-rename-input="${CSS.escape(S.renamingId)}"]`)?.select(), 20);
        return;
      }
      const delBtn = target.closest('[data-chat-del]');
      if (delBtn) {
        e.stopPropagation();
        const id = delBtn.dataset.chatDel;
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
          S.activeId = id;
          S.renamingId = '';
          S.pendingRefs = [];
          await loadSessionDetail(id, true);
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
          S.input = item.text;
          if (item.label === '盘点今日待办' || item.label === '总结本周进展') {
            await sendCurrentMessage();
          } else {
            rerenderVisible();
            setTimeout(() => focusActiveTextarea(), 15);
          }
        }
        return;
      }
      if (target.closest('[data-chat-add-ctx-ref]')) {
        const sug = getActiveContextRefSuggestion();
        if (sug && !S.pendingRefs.some(r => r.kind === sug.kind && r.id === sug.id)) {
          S.pendingRefs.push(sug);
          rerenderVisible();
        }
        return;
      }
      const rmRef = target.closest('[data-chat-rm-ref]');
      if (rmRef) {
        S.pendingRefs.splice(Number(rmRef.dataset.chatRmRef), 1);
        rerenderVisible();
        return;
      }
      const rmAtt = target.closest('[data-chat-rm-att]');
      if (rmAtt) {
        S.pendingAttachments.splice(Number(rmAtt.dataset.chatRmAtt), 1);
        rerenderVisible();
        return;
      }
      if (target.closest('[data-chat-open-ref]')) {
        if (S.refPopOpen) {
          S.refPopOpen = false;
          rerenderVisible();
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
        const mid = toTaskBtn.dataset.chatToTask;
        try {
          const res = await C().callBackend('convertChatToTask', { sessionId: S.activeId, messageId: mid, createTask: true });
          await C()?.refreshSnapshot?.();
          const tid = res?.task?.id;
          C()?.toast?.('已转为本地待办任务', tid ? {
            undoLabel: '查看任务',
            onUndo: () => { closeDrawer(); C()?.jumpToTask?.(tid); },
          } : undefined);
        } catch (err) {
          C()?.toast?.('转换失败：' + (err?.message || err), 'warn');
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
        const id = target.value || '';
        if (!id) {
          startNewDraftSession();
        } else {
          S.activeId = id;
          await loadSessionDetail(id, true);
        }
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
        rerenderVisible();
        setTimeout(() => {
          const el = document.querySelector('#chatStudio [data-chat-search]');
          if (el) { el.focus(); el.setSelectionRange(el.value.length, el.value.length); }
        }, 0);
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
          rerenderVisible();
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
      if (e.key === 'Escape') {
        if (S.refPopOpen) {
          S.refPopOpen = false;
          rerenderVisible();
          return;
        }
        if (S.drawerOpen) {
          closeDrawer();
          return;
        }
      }
      const target = e.target;
      if (target?.matches?.('[data-chat-rename-input]')) {
        if (e.key === 'Enter') {
          e.preventDefault();
          const id = target.dataset.chatRenameInput;
          const title = String(target.value || '').trim();
          S.renamingId = '';
          if (title) await updateActiveSessionPatch({ title });
          else rerenderVisible();
        } else if (e.key === 'Escape') {
          S.renamingId = '';
          rerenderVisible();
        }
        return;
      }
      if (target?.matches?.('[data-chat-input]')) {
        if (S.refPopOpen && S.refItems.length > 0) {
          if (e.key === 'ArrowDown') {
            e.preventDefault();
            S.refActiveIdx = (S.refActiveIdx + 1) % S.refItems.length;
            rerenderVisible();
            return;
          }
          if (e.key === 'ArrowUp') {
            e.preventDefault();
            S.refActiveIdx = (S.refActiveIdx - 1 + S.refItems.length) % S.refItems.length;
            rerenderVisible();
            return;
          }
          if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) {
            e.preventDefault();
            pickRefItem(S.refActiveIdx);
            return;
          }
        }
        if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) {
          e.preventDefault();
          await sendCurrentMessage();
        }
      }
    });

    document.addEventListener('blur', async e => {
      const target = e.target;
      if (target?.matches?.('[data-chat-rename-input]')) {
        const title = String(target.value || '').trim();
        S.renamingId = '';
        if (title) await updateActiveSessionPatch({ title });
        else rerenderVisible();
      }
    }, true);

    document.addEventListener('paste', e => {
      const target = e.target;
      if (!target?.matches?.('[data-chat-input]')) return;
      const items = [...(e.clipboardData?.items || [])];
      const files = items.filter(it => it.kind === 'file').map(it => it.getAsFile()).filter(Boolean);
      if (files.length > 0) {
        e.preventDefault();
        addFilesToPending(files);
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
    renderPanel,
    onActivate: () => loadSessions(true),
    onBackendEvent,
    openDrawer,
    closeDrawer,
    toggleDrawer,
    isDrawerOpen: () => S.drawerOpen,
  };
})();
