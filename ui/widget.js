(() => {
  'use strict';

  const $ = sel => document.querySelector(sel);
  const VIEW_DEFS = [
    { id: 'today',   label: '今天' },
    { id: 'overdue', label: '已逾期' },
    { id: 'inbox',   label: '待派发' },
    { id: 'review',  label: '待验收' },
    { id: 'all',     label: '全部待办' },
  ];

  const state = {
    config: {
      enabled: true,
      pinMode: 'desktop',
      locked: false,
      opacity: 90,
      view: 'today',
      showCompleted: false,
      dueReminderEnabled: true,
    },
    colorMode: 'dark',
    tasks: [],
    defaultStationId: '',
    collapsed: { overdue: false, active: false, done: true },
    quickDuePreset: 'today',
    quickCustomDue: '',
    quickPriority: 0,
    aiParsing: false,
    saving: false,
    toastTimer: null,
    undoTaskId: '',
    refreshTimer: null,
  };

  function callBackend(action, payload) {
    if (typeof window.starhelmCall === 'function') {
      return window.starhelmCall(action, payload);
    }
    return Promise.reject(new Error('bridge unavailable'));
  }

  function esc(str) {
    return String(str ?? '')
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;');
  }

  function pad2(n) { return String(n).padStart(2, '0'); }

  function formatDateYMD(d) {
    return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}`;
  }

  function parseDueInfo(raw) {
    const s = String(raw || '').trim();
    if (!s) return null;
    let d = null;
    let hasTime = false;
    const mFull = s.match(/^(\d{4})[-/](\d{1,2})[-/](\d{1,2})(?:[T\s](\d{1,2}):(\d{2}))?/);
    if (mFull) {
      hasTime = mFull[4] !== undefined;
      d = new Date(Number(mFull[1]), Number(mFull[2]) - 1, Number(mFull[3]), hasTime ? Number(mFull[4]) : 23, hasTime ? Number(mFull[5]) : 59, 0, 0);
    } else {
      const parsed = new Date(s);
      if (!Number.isNaN(parsed.getTime())) {
        d = parsed;
        hasTime = /T\d{2}:\d{2}|\s\d{2}:\d{2}/.test(s);
      }
    }
    if (!d || Number.isNaN(d.getTime())) return null;
    const now = new Date();
    const startToday = new Date(now.getFullYear(), now.getMonth(), now.getDate(), 0, 0, 0, 0);
    const endToday = new Date(now.getFullYear(), now.getMonth(), now.getDate(), 23, 59, 59, 999);
    const startTomorrow = new Date(startToday.getTime() + 86400000);
    const endTomorrow = new Date(endToday.getTime() + 86400000);
    const isToday = d >= startToday && d <= endToday;
    const isTomorrow = d >= startTomorrow && d <= endTomorrow;
    const isOverdue = hasTime ? d.getTime() < now.getTime() : d.getTime() < startToday.getTime();
    let label = '';
    if (isToday) {
      label = hasTime ? `${pad2(d.getHours())}:${pad2(d.getMinutes())}` : '今天';
    } else if (isTomorrow) {
      label = hasTime ? `明天 ${pad2(d.getHours())}:${pad2(d.getMinutes())}` : '明天';
    } else {
      const md = `${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}`;
      label = hasTime ? `${md} ${pad2(d.getHours())}:${pad2(d.getMinutes())}` : md;
    }
    return { date: d, hasTime, isToday, isTomorrow, isOverdue, label };
  }

  function isActiveTask(t) {
    return t && t.st !== 'done' && t.st !== 'cancelled' && t.st !== 'archived' && t.st !== 'shelved';
  }

  function isDoneTask(t) {
    return t && t.st === 'done';
  }

  function sortTasks(list) {
    return [...list].sort((a, b) => {
      const pa = Number(a.priority || 0);
      const pb = Number(b.priority || 0);
      if (pb !== pa) return pb - pa;
      const da = parseDueInfo(a.due);
      const db = parseDueInfo(b.due);
      if (da && db && da.date.getTime() !== db.date.getTime()) {
        return da.date.getTime() - db.date.getTime();
      }
      if (da && !db) return -1;
      if (!da && db) return 1;
      return String(b.updatedAt || '').localeCompare(String(a.updatedAt || ''));
    });
  }

  function getViewBuckets(viewId) {
    const active = state.tasks.filter(isActiveTask);
    const overdue = [];
    const primary = [];
    for (const t of active) {
      const info = parseDueInfo(t.due);
      if (viewId === 'overdue') {
        if (info?.isOverdue) overdue.push(t);
      } else if (viewId === 'inbox') {
        if (t.st === 'inbox') primary.push(t);
      } else if (viewId === 'review') {
        if (t.st === 'review' || t.st === 'needs_me') primary.push(t);
      } else if (viewId === 'all') {
        if (info?.isOverdue) overdue.push(t);
        else primary.push(t);
      } else {
        // today: overdue + due today + active running/needs_me/review + no-due high/inbox items due today
        if (info?.isOverdue) overdue.push(t);
        else if (info?.isToday || !info || t.st === 'running' || t.st === 'needs_me' || t.st === 'review') primary.push(t);
      }
    }
    const todayPrefix = formatDateYMD(new Date());
    const done = state.tasks
      .filter(t => isDoneTask(t) && (viewId !== 'today' || String(t.completedAt || t.updatedAt || '').startsWith(todayPrefix) || true))
      .sort((a, b) => String(b.completedAt || b.updatedAt || '').localeCompare(String(a.completedAt || a.updatedAt || '')))
      .slice(0, 30);
    return { overdue: sortTasks(overdue), primary: sortTasks(primary), done };
  }

  function getViewCount(viewId) {
    const b = getViewBuckets(viewId);
    return b.overdue.length + b.primary.length;
  }

  function applyConfigUI() {
    const cfg = state.config || {};
    const mode = state.colorMode === 'light' ? 'light' : (state.colorMode === 'system' && window.matchMedia?.('(prefers-color-scheme: light)').matches ? 'light' : 'dark');
    document.documentElement.dataset.mode = mode;
    const opacity = Math.max(55, Math.min(100, Number(cfg.opacity) || 90));
    document.documentElement.style.setProperty('--w-opacity', (opacity / 100).toFixed(2));
    $('#widgetShell')?.classList.toggle('is-locked', Boolean(cfg.locked));
    const lockBtn = $('#wLockBtn');
    if (lockBtn) {
      lockBtn.classList.toggle('is-active', Boolean(cfg.locked));
      lockBtn.title = cfg.locked ? '已锁定位置（点击解锁拖动）' : '未锁定（点击锁定位置与大小）';
      const svg = $('#wLockSvg');
      if (svg) {
        svg.innerHTML = cfg.locked
          ? '<rect x="3" y="11" width="18" height="11" rx="2"/><path d="M7 11V7a5 5 0 0 1 10 0v4"/>'
          : '<rect x="3" y="11" width="18" height="11" rx="2"/><path d="M7 11V7a5 5 0 0 1 9.9-1"/>';
      }
    }
    const opRange = $('#wOpacityRange');
    if (opRange) opRange.value = String(opacity);
    const opVal = $('#wOpacityVal');
    if (opVal) opVal.textContent = `${opacity}%`;
    document.querySelectorAll('#wPinSeg button').forEach(btn => {
      btn.classList.toggle('active', btn.dataset.pin === (cfg.pinMode || 'desktop'));
    });
    const showDoneCheck = $('#wShowDoneCheck');
    if (showDoneCheck) showDoneCheck.textContent = cfg.showCompleted ? '✓' : '';
  }

  function renderViewMenu() {
    const menu = $('#wViewMenu');
    if (!menu) return;
    const cur = state.config.view || 'today';
    menu.innerHTML = VIEW_DEFS.map(v => `
      <button type="button" class="w-menu-item ${v.id === cur ? 'active' : ''}" data-view="${v.id}">
        <span>${esc(v.label)}</span>
        <span class="w-menu-cnt">${getViewCount(v.id)}</span>
      </button>
    `).join('');
  }

  function prioClass(p) {
    const n = Number(p || 0);
    if (n >= 5) return 'p5';
    if (n >= 3) return 'p3';
    if (n >= 1) return 'p1';
    return 'p0';
  }

  function aiStatusTag(t) {
    if (t.st === 'running') return '<span class="w-ai-tag st-running">执行中</span>';
    if (t.st === 'review') return '<span class="w-ai-tag st-review">待验收</span>';
    if (t.st === 'needs_me') return '<span class="w-ai-tag st-needs_me">待拍板</span>';
    return '';
  }

  function renderRow(t, done) {
    const info = parseDueInfo(t.due);
    const dueCls = info ? (info.isOverdue && !done ? 'is-overdue' : (done ? 'is-muted' : '')) : 'is-muted';
    const dueHtml = info
      ? `<span class="w-due ${dueCls}">
          <svg width="11.5" height="11.5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="9"/><path d="M12 7v5l3 2"/></svg>
          <span>${esc(info.label)}</span>
        </span>`
      : '';
    const canDispatch = !done && t.st === 'inbox' && state.defaultStationId;
    const dispatchBtn = canDispatch
      ? `<button type="button" class="w-row-dispatch" data-dispatch-id="${esc(t.id)}" title="交给 AI 立即执行">派给 AI</button>`
      : '';
    return `
      <div class="w-row ${done ? 'is-done' : ''}" data-task-id="${esc(t.id)}" role="listitem">
        <button type="button" class="w-cb ${prioClass(t.priority)} ${done ? 'is-checked' : ''}" data-toggle-id="${esc(t.id)}" data-done="${done ? '1' : '0'}" aria-label="${done ? '恢复待办' : '完成待办'}">
          ${done ? '<svg width="10" height="10" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="3" stroke-linecap="round" stroke-linejoin="round"><path d="M20 6 9 17l-5-5"/></svg>' : ''}
        </button>
        <div class="w-row-main">
          <span class="w-row-title" title="${esc(t.title)}">${esc(t.title)}</span>
          ${!done ? aiStatusTag(t) : ''}
        </div>
        <div class="w-row-right">
          ${dispatchBtn}
          ${dueHtml}
        </div>
      </div>`;
  }

  function renderList() {
    const viewId = state.config.view || 'today';
    const viewDef = VIEW_DEFS.find(v => v.id === viewId) || VIEW_DEFS[0];
    $('#wViewTitle').textContent = viewDef.label;

    const { overdue, primary, done } = getViewBuckets(viewId);
    const totalActive = overdue.length + primary.length;
    $('#wFooter').textContent = `${viewDef.label} (${totalActive})`;

    const chevSvg = '<svg class="w-sec-chev" width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"><path d="m6 9 6 6 6-6"/></svg>';
    const parts = [];

    if (overdue.length > 0) {
      parts.push(`
        <section class="w-sec ${state.collapsed.overdue ? 'is-collapsed' : ''}" data-sec="overdue">
          <div class="w-sec-hd">
            <button type="button" class="w-sec-toggle is-overdue" data-sec-toggle="overdue">${chevSvg}<span>已逾期</span></button>
            <button type="button" class="w-postpone-btn" id="wPostponeBtn" title="将所有已逾期任务顺延到今天">顺延</button>
          </div>
          ${state.collapsed.overdue ? '' : overdue.map(t => renderRow(t, false)).join('')}
        </section>
      `);
    }

    if (primary.length > 0) {
      const secLabel = viewId === 'today' ? '今天' : viewDef.label;
      parts.push(`
        <section class="w-sec ${state.collapsed.active ? 'is-collapsed' : ''}" data-sec="active">
          <div class="w-sec-hd">
            <button type="button" class="w-sec-toggle" data-sec-toggle="active">${chevSvg}<span>${esc(secLabel)}</span></button>
          </div>
          ${state.collapsed.active ? '' : primary.map(t => renderRow(t, false)).join('')}
        </section>
      `);
    }

    if (totalActive === 0) {
      parts.push(`<div class="w-empty">${viewId === 'overdue' ? '没有已逾期的任务' : '当前视图暂无待办，可在上方快速添加'}</div>`);
    }

    if (done.length > 0 && (state.config.showCompleted || viewId === 'today')) {
      const isCol = !state.config.showCompleted && state.collapsed.done;
      parts.push(`
        <section class="w-sec ${isCol ? 'is-collapsed' : ''}" data-sec="done">
          <div class="w-sec-hd">
            <button type="button" class="w-sec-toggle is-done" data-sec-toggle="done">${chevSvg}<span>已完成</span></button>
          </div>
          ${isCol ? '' : done.map(t => renderRow(t, true)).join('')}
        </section>
      `);
    }

    $('#wList').innerHTML = parts.join('');
    renderViewMenu();
  }

  function showToast(msg, undoTaskId = '') {
    clearTimeout(state.toastTimer);
    state.undoTaskId = undoTaskId;
    $('#wToastMsg').textContent = msg;
    const undoBtn = $('#wToastUndo');
    undoBtn.hidden = !undoTaskId;
    $('#wToast').hidden = false;
    state.toastTimer = setTimeout(() => {
      $('#wToast').hidden = true;
      state.undoTaskId = '';
    }, undoTaskId ? 4000 : 2400);
  }

  async function refreshState(spin = false) {
    const syncBtn = $('#wSyncBtn');
    if (spin && syncBtn) syncBtn.classList.add('is-spinning');
    try {
      const res = await callBackend('getDesktopWidgetState');
      if (res) {
        if (res.config) state.config = { ...state.config, ...res.config };
        if (res.colorMode) state.colorMode = res.colorMode;
        if (Array.isArray(res.tasks)) state.tasks = res.tasks;
        state.defaultStationId = String(res.defaultStationId || '');
      }
      applyConfigUI();
      renderList();
    } catch (_) {
    } finally {
      if (spin && syncBtn) setTimeout(() => syncBtn.classList.remove('is-spinning'), 320);
    }
  }

  function scheduleRefresh() {
    clearTimeout(state.refreshTimer);
    state.refreshTimer = setTimeout(() => refreshState(false), 160);
  }

  function closePopovers() {
    $('#wViewMenu').hidden = true;
    $('#wMoreMenu').hidden = true;
    $('#wViewBtn')?.setAttribute('aria-expanded', 'false');
  }

  function setQuickExpanded(open) {
    $('#wQuickWrap')?.classList.toggle('is-expanded', open);
    $('#wQuickExpand').hidden = !open;
    if (!open) {
      $('#wQuickStatus').hidden = true;
      $('#wQuickStatus').textContent = '';
    }
  }

  function resolveQuickDue(rawTitle) {
    if (state.quickCustomDue) return state.quickCustomDue;
    const now = new Date();
    if (/明天/.test(rawTitle)) {
      const tm = new Date(now.getTime() + 86400000);
      return `${formatDateYMD(tm)} 23:59`;
    }
    if (state.quickDuePreset === 'tomorrow') {
      const tm = new Date(now.getTime() + 86400000);
      return `${formatDateYMD(tm)} 23:59`;
    }
    if (state.quickDuePreset === 'none') return '';
    return `${formatDateYMD(now)} 23:59`;
  }

  function localSmartParse(rawTitle) {
    let title = String(rawTitle || '').trim();
    let prio = state.quickPriority;
    let due = resolveQuickDue(title);
    if (/!!|！{2}|紧急|高优/.test(title)) {
      prio = Math.max(prio, 5);
      title = title.replace(/!!|！{2}/g, '').trim();
    } else if (/^!/.test(title)) {
      prio = Math.max(prio, 3);
      title = title.replace(/^!+/, '').trim();
    }
    const timeMatch = title.match(/(今天|明天)?\s*(\d{1,2}):(\d{2})/);
    if (timeMatch) {
      const base = timeMatch[1] === '明天' ? new Date(Date.now() + 86400000) : new Date();
      due = `${formatDateYMD(base)} ${pad2(Number(timeMatch[2]))}:${timeMatch[3]}`;
    }
    return { title: title || rawTitle.trim(), prio, due };
  }

  async function runAiParse() {
    const titleEl = $('#wQuickTitle');
    const descEl = $('#wQuickDesc');
    const raw = [titleEl.value.trim(), descEl.value.trim()].filter(Boolean).join('\n');
    if (!raw || state.aiParsing) {
      titleEl.focus();
      return;
    }
    setQuickExpanded(true);
    state.aiParsing = true;
    const btn = $('#wAiParseBtn');
    btn.disabled = true;
    const statusEl = $('#wQuickStatus');
    statusEl.hidden = false;
    statusEl.textContent = 'AI 正在分析标题、时间与优先级…';
    try {
      const draft = await callBackend('parseQuickCapture', { rawText: raw, hasImage: false });
      if (draft) {
        if (draft.title) titleEl.value = draft.title;
        if (draft.description) descEl.value = draft.description;
        if (Number(draft.priority) > 0) {
          state.quickPriority = Number(draft.priority);
          syncQuickPrioUI();
        }
        if (draft.due) {
          state.quickCustomDue = draft.due;
          statusEl.textContent = `AI 已补全 · 截止 ${draft.due}${draft.engine ? ' · ' + draft.engine : ''}`;
        } else {
          statusEl.textContent = `AI 已整理结构化描述${draft.engine ? ' · ' + draft.engine : ''}`;
        }
      }
    } catch (err) {
      statusEl.textContent = 'AI 分析不可用，已保留原文';
    } finally {
      state.aiParsing = false;
      btn.disabled = false;
    }
  }

  function syncQuickPrioUI() {
    document.querySelectorAll('#wPrioGroup .w-prio-dot').forEach(b => {
      b.classList.toggle('active', Number(b.dataset.prio) === Number(state.quickPriority));
    });
  }

  function syncQuickDueUI() {
    document.querySelectorAll('#wDueChips .w-chip').forEach(b => {
      b.classList.toggle('active', b.dataset.due === state.quickDuePreset);
    });
  }

  async function submitQuickAdd(dispatchAfter = false) {
    const titleEl = $('#wQuickTitle');
    const descEl = $('#wQuickDesc');
    const raw = titleEl.value.trim();
    if (!raw || state.saving) return;
    state.saving = true;
    $('#wQuickSave').disabled = true;
    $('#wQuickSaveDispatch').disabled = true;
    try {
      const parsed = localSmartParse(raw);
      const res = await callBackend('createLocalTask', {
        title: parsed.title,
        description: descEl.value.trim(),
        due: parsed.due,
        priority: parsed.prio,
        targetSource: 'local',
      });
      const createdTask = res?.task || (Array.isArray(res?.snapshot?.tasks) ? res.snapshot.tasks.find(x => x.title === parsed.title) : null);
      titleEl.value = '';
      descEl.value = '';
      state.quickCustomDue = '';
      state.quickPriority = 0;
      state.quickDuePreset = 'today';
      syncQuickPrioUI();
      syncQuickDueUI();
      setQuickExpanded(false);

      if (dispatchAfter && createdTask?.id && state.defaultStationId) {
        await callBackend('dispatch', {
          taskId: createdTask.id,
          stationId: state.defaultStationId,
          permissionMode: 'editable',
        });
        showToast(`已创建并派给 AI：「${parsed.title}」`);
      } else {
        showToast(`已添加：「${parsed.title}」`);
      }
      await refreshState(false);
    } catch (err) {
      showToast('创建失败：' + (err?.message || err));
    } finally {
      state.saving = false;
      $('#wQuickSave').disabled = false;
      $('#wQuickSaveDispatch').disabled = false;
    }
  }

  async function updateConfig(patch) {
    state.config = { ...state.config, ...patch };
    applyConfigUI();
    renderList();
    try {
      const res = await callBackend('updateDesktopWidgetConfig', patch);
      if (res?.config) {
        state.config = { ...state.config, ...res.config };
        applyConfigUI();
      }
    } catch (_) {}
  }

  // Event wiring
  $('#wViewBtn').addEventListener('click', e => {
    e.stopPropagation();
    const menu = $('#wViewMenu');
    const willOpen = menu.hidden;
    closePopovers();
    if (willOpen) {
      renderViewMenu();
      menu.hidden = false;
      $('#wViewBtn').setAttribute('aria-expanded', 'true');
    }
  });

  $('#wMoreBtn').addEventListener('click', e => {
    e.stopPropagation();
    const menu = $('#wMoreMenu');
    const willOpen = menu.hidden;
    closePopovers();
    if (willOpen) menu.hidden = false;
  });

  $('#wViewMenu').addEventListener('click', e => {
    const btn = e.target.closest('[data-view]');
    if (!btn) return;
    closePopovers();
    updateConfig({ view: btn.dataset.view });
  });

  $('#wPinSeg').addEventListener('click', e => {
    const btn = e.target.closest('[data-pin]');
    if (!btn) return;
    updateConfig({ pinMode: btn.dataset.pin });
  });

  $('#wOpacityRange').addEventListener('input', e => {
    const val = Math.max(55, Math.min(100, Number(e.target.value) || 90));
    state.config.opacity = val;
    applyConfigUI();
  });

  $('#wOpacityRange').addEventListener('change', e => {
    const val = Math.max(55, Math.min(100, Number(e.target.value) || 90));
    updateConfig({ opacity: val });
  });

  $('#wToggleDoneItem').addEventListener('click', () => {
    closePopovers();
    const next = !state.config.showCompleted;
    state.collapsed.done = !next;
    updateConfig({ showCompleted: next });
  });

  $('#wOpenMainItem').addEventListener('click', () => {
    closePopovers();
    callBackend('focusMainTask', {}).catch(() => {});
  });

  $('#wCloseWidgetItem').addEventListener('click', () => {
    closePopovers();
    callBackend('updateDesktopWidgetConfig', { enabled: false }).catch(() => {});
  });

  $('#wLockBtn').addEventListener('click', () => {
    updateConfig({ locked: !state.config.locked });
    showToast(state.config.locked ? '已锁定桌面小组件位置' : '已解锁，可拖动移动与缩放');
  });

  $('#wSyncBtn').addEventListener('click', () => refreshState(true));

  // Quick Add events
  $('#wQuickTitle').addEventListener('focus', () => setQuickExpanded(true));
  $('#wQuickTitle').addEventListener('keydown', e => {
    if (e.key === 'Enter' && !e.shiftKey) {
      e.preventDefault();
      submitQuickAdd(e.ctrlKey || e.metaKey);
    } else if (e.key === 'Escape') {
      setQuickExpanded(false);
      $('#wQuickTitle').blur();
    }
  });
  $('#wQuickDesc').addEventListener('keydown', e => {
    if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) {
      e.preventDefault();
      submitQuickAdd(false);
    } else if (e.key === 'Escape') {
      setQuickExpanded(false);
    }
  });
  $('#wAiParseBtn').addEventListener('click', () => runAiParse());
  $('#wQuickCancel').addEventListener('click', () => {
    $('#wQuickTitle').value = '';
    $('#wQuickDesc').value = '';
    state.quickCustomDue = '';
    setQuickExpanded(false);
  });
  $('#wQuickSave').addEventListener('click', () => submitQuickAdd(false));
  $('#wQuickSaveDispatch').addEventListener('click', () => submitQuickAdd(true));

  $('#wDueChips').addEventListener('click', e => {
    const btn = e.target.closest('[data-due]');
    if (!btn) return;
    state.quickDuePreset = btn.dataset.due;
    state.quickCustomDue = '';
    syncQuickDueUI();
  });

  $('#wPrioGroup').addEventListener('click', e => {
    const btn = e.target.closest('[data-prio]');
    if (!btn) return;
    state.quickPriority = Number(btn.dataset.prio || 0);
    syncQuickPrioUI();
  });

  // Task list events
  $('#wList').addEventListener('click', async e => {
    const secToggle = e.target.closest('[data-sec-toggle]');
    if (secToggle) {
      const k = secToggle.dataset.secToggle;
      if (k === 'done') {
        state.config.showCompleted = !state.config.showCompleted;
        state.collapsed.done = !state.config.showCompleted;
        renderList();
      } else {
        state.collapsed[k] = !state.collapsed[k];
        renderList();
      }
      return;
    }

    if (e.target.closest('#wPostponeBtn')) {
      try {
        const res = await callBackend('postponeOverdueTasks');
        const cnt = Number(res?.count || 0);
        showToast(cnt > 0 ? `已将 ${cnt} 条逾期任务顺延到今天` : '没有需要顺延的任务');
        await refreshState(false);
      } catch (err) {
        showToast('顺延失败：' + (err?.message || err));
      }
      return;
    }

    const cb = e.target.closest('[data-toggle-id]');
    if (cb) {
      e.stopPropagation();
      const taskId = cb.dataset.toggleId;
      const isDone = cb.dataset.done === '1';
      const task = state.tasks.find(t => t.id === taskId);
      try {
        if (isDone) {
          await callBackend('reopenTask', { taskId });
          showToast(`已恢复：「${task?.title || '待办'}」`);
        } else {
          await callBackend('closeTask', { taskId, syncRemote: true });
          showToast(`已完成：「${task?.title || '待办'}」`, taskId);
        }
        await refreshState(false);
      } catch (err) {
        showToast('操作失败：' + (err?.message || err));
      }
      return;
    }

    const dispBtn = e.target.closest('[data-dispatch-id]');
    if (dispBtn) {
      e.stopPropagation();
      const taskId = dispBtn.dataset.dispatchId;
      if (!state.defaultStationId) {
        callBackend('focusMainTask', { taskId }).catch(() => {});
        return;
      }
      try {
        await callBackend('dispatch', { taskId, stationId: state.defaultStationId, permissionMode: 'editable' });
        showToast('已派发给 AI 执行');
        await refreshState(false);
      } catch (err) {
        showToast('派发失败：' + (err?.message || err));
      }
      return;
    }

    const row = e.target.closest('.w-row[data-task-id]');
    if (row) {
      callBackend('focusMainTask', { taskId: row.dataset.taskId }).catch(() => {});
    }
  });

  $('#wToastUndo').addEventListener('click', async () => {
    const tid = state.undoTaskId;
    if (!tid) return;
    $('#wToast').hidden = true;
    state.undoTaskId = '';
    try {
      await callBackend('reopenTask', { taskId: tid });
      await refreshState(false);
    } catch (_) {}
  });

  document.addEventListener('click', e => {
    if (!e.target.closest('.w-popover') && !e.target.closest('#wViewBtn') && !e.target.closest('#wMoreBtn')) {
      closePopovers();
    }
  });

  // Real-time backend events
  window.__starhelmEvent = (event, payload) => {
    if (event === 'widget:config' && payload) {
      state.config = { ...state.config, ...payload };
      applyConfigUI();
      renderList();
      return;
    }
    if (event === 'state:changed' || event === 'tasks:incoming' || event === 'task:due-reminder') {
      scheduleRefresh();
    }
  };

  // Boot
  if (Array.isArray(window.__starhelmEventBacklog)) {
    window.__starhelmEventBacklog.splice(0);
  }
  refreshState(false);
})();
