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
    ctxTaskId: '',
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

  function isLocalTodayIso(isoStr) {
    if (!isoStr) return false;
    const d = new Date(isoStr);
    if (Number.isNaN(d.getTime())) return false;
    return formatDateYMD(d) === formatDateYMD(new Date());
  }

  function parseDueInfo(raw) {
    const s = String(raw || '').trim();
    if (!s) return null;
    let d = null;
    let hasTime = false;
    if (/(?:Z|[+-]\d{2}:?\d{2})$/i.test(s)) {
      const parsed = new Date(s);
      if (!Number.isNaN(parsed.getTime())) {
        d = parsed;
        hasTime = !(d.getHours() === 0 && d.getMinutes() === 0 && d.getSeconds() === 0) &&
                  !(d.getHours() === 23 && d.getMinutes() === 59);
      }
    } else {
      const mFull = s.match(/^(\d{4})[-/](\d{1,2})[-/](\d{1,2})(?:[T\s](\d{1,2}):(\d{2}))?/);
      if (mFull) {
        const hh = mFull[4] !== undefined ? Number(mFull[4]) : 23;
        const mm = mFull[5] !== undefined ? Number(mFull[5]) : 59;
        hasTime = mFull[4] !== undefined && !(hh === 0 && mm === 0) && !(hh === 23 && mm === 59);
        d = new Date(Number(mFull[1]), Number(mFull[2]) - 1, Number(mFull[3]), hh, mm, 0, 0);
      } else {
        const parsed = new Date(s);
        if (!Number.isNaN(parsed.getTime())) {
          d = parsed;
          hasTime = /T\d{2}:\d{2}|\s\d{2}:\d{2}/.test(s);
        }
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
        if (info?.isOverdue) overdue.push(t);
        else if (info?.isToday || !info || t.st === 'running' || t.st === 'needs_me' || t.st === 'review') primary.push(t);
      }
    }
    const done = state.tasks
      .filter(t => isDoneTask(t) && (viewId !== 'today' || isLocalTodayIso(t.completedAt || t.updatedAt)))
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
      const isCol = state.collapsed.done;
      parts.push(`
        <section class="w-sec ${isCol ? 'is-collapsed' : ''}" data-sec="done">
          <div class="w-sec-hd">
            <button type="button" class="w-sec-toggle is-done" data-sec-toggle="done">${chevSvg}<span>已完成 (${done.length})</span></button>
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
    }, undoTaskId ? 4000 : 2600);
  }

  async function refreshState(spin = false) {
    const syncBtn = $('#wSyncBtn');
    if (spin && syncBtn) syncBtn.classList.add('is-spinning');
    try {
      const res = await callBackend('getDesktopWidgetState');
      if (res) {
        if (res.config) {
          state.config = { ...state.config, ...res.config };
        }
        if (res.colorMode) state.colorMode = res.colorMode;
        if (Array.isArray(res.tasks)) state.tasks = res.tasks;
        state.defaultStationId = String(res.defaultStationId || '');
      }
      applyConfigUI();
      renderList();
    } catch (err) {
      if (spin) showToast('刷新失败：' + (err?.message || err));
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
    $('#wCtxMenu').hidden = true;
    state.ctxTaskId = '';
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

  function resetQuickComposer() {
    $('#wQuickTitle').value = '';
    $('#wQuickDesc').value = '';
    state.quickCustomDue = '';
    state.quickPriority = 0;
    state.quickDuePreset = 'today';
    syncQuickPrioUI();
    syncQuickDueUI();
    setQuickExpanded(false);
  }

  function resolveBaseDue(rawTitle, preset) {
    const now = new Date();
    if (/明天|明日/.test(rawTitle) || preset === 'tomorrow') {
      return formatDateYMD(new Date(now.getTime() + 86400000));
    }
    if (preset === 'none') return '';
    return formatDateYMD(now);
  }

  function localSmartParse(rawTitle, opts = {}) {
    const stripTokens = opts.stripTokens !== false;
    let title = String(rawTitle || '').trim();
    let prio = Number(state.quickPriority || 0);
    let due = state.quickCustomDue || '';

    if (/!!|！{2}|紧急|高优/.test(title)) {
      prio = Math.max(prio, 5);
      if (stripTokens) title = title.replace(/!!|！{2}/g, '').trim();
    } else if (/^!/.test(title)) {
      prio = Math.max(prio, 3);
      if (stripTokens) title = title.replace(/^!+/, '').trim();
    }

    if (!due) {
      const timeMatch = title.match(/(今天|今日|明天|明日)?\s*(\d{1,2}):(\d{2})/);
      if (timeMatch) {
        const hh = Number(timeMatch[2]);
        const mm = Number(timeMatch[3]);
        if (hh >= 0 && hh <= 23 && mm >= 0 && mm <= 59) {
          const baseDay = timeMatch[1]
            ? (/明/.test(timeMatch[1]) ? formatDateYMD(new Date(Date.now() + 86400000)) : formatDateYMD(new Date()))
            : (state.quickDuePreset === 'tomorrow' ? formatDateYMD(new Date(Date.now() + 86400000)) : formatDateYMD(new Date()));
          due = `${baseDay} ${pad2(hh)}:${pad2(mm)}`;
          if (stripTokens) {
            title = title.replace(timeMatch[0], ' ').replace(/\s+/g, ' ').trim();
          }
        }
      } else {
        due = resolveBaseDue(title, state.quickDuePreset);
        if (stripTokens && /^(今天|今日|明天|明日)\s+/.test(title)) {
          title = title.replace(/^(今天|今日|明天|明日)\s+/, '').trim();
        }
      }
    }
    return { title: title || rawTitle.trim(), prio, due };
  }

  function syncQuickPrioUI() {
    document.querySelectorAll('#wPrioGroup .w-prio-dot').forEach(b => {
      b.classList.toggle('active', Number(b.dataset.prio) === Number(state.quickPriority));
    });
  }

  function formatCompactDueChip(raw) {
    const text = String(raw || '').trim();
    if (!text) return '';
    const thisYearPrefix = `${new Date().getFullYear()}-`;
    return text.startsWith(thisYearPrefix) ? text.slice(thisYearPrefix.length) : text;
  }

  function syncQuickDueUI() {
    const hasCustom = Boolean(state.quickCustomDue);
    document.querySelectorAll('#wDueChips .w-chip[data-due]').forEach(b => {
      b.classList.toggle('active', !hasCustom && b.dataset.due === state.quickDuePreset);
    });
    const chip = $('#wCustomDueChip');
    if (chip) {
      chip.hidden = !hasCustom;
      chip.textContent = hasCustom ? `${formatCompactDueChip(state.quickCustomDue)} ×` : '';
      chip.title = hasCustom ? `自定义截止：${state.quickCustomDue}（点击清除）` : '';
    }
  }

  async function runAiParse() {
    const titleEl = $('#wQuickTitle');
    const descEl = $('#wQuickDesc');
    const raw = [titleEl.value.trim(), descEl.value.trim()].filter(Boolean).join('\n');
    if (!raw || state.aiParsing) {
      titleEl.focus();
      return;
    }
    // Capture any explicit deadline from raw text BEFORE AI cleans the title.
    const preParsed = localSmartParse(titleEl.value.trim(), { stripTokens: false });
    const hadExplicitDateInRaw = /(今天|今日|明天|明日|后天|\d{4}[-/]\d{1,2}[-/]\d{1,2}|\d{1,2}:\d{2})/.test(raw);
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
        const resolvedDue = String(draft.due || '').trim() || (hadExplicitDateInRaw ? preParsed.due : '');
        if (resolvedDue) {
          state.quickCustomDue = resolvedDue;
          syncQuickDueUI();
          statusEl.textContent = `AI 已补全 · 截止 ${resolvedDue}${draft.engine ? ' · ' + draft.engine : ''}`;
        } else {
          statusEl.textContent = `AI 已整理结构化描述${draft.engine ? ' · ' + draft.engine : ''}`;
        }
      }
    } catch (_) {
      statusEl.textContent = 'AI 分析不可用，已保留原文';
    } finally {
      state.aiParsing = false;
      btn.disabled = false;
    }
  }

  async function dispatchTaskToDefault(taskId) {
    if (!state.defaultStationId) {
      showToast('当前没有在线的 AI 工位，请在星舵主界面配置');
      return false;
    }
    await callBackend('dispatch', {
      taskIds: [taskId],
      stationId: state.defaultStationId,
      strategy: 'single',
      mode: 'editable',
    });
    return true;
  }

  async function submitQuickAdd(dispatchAfter = false) {
    const titleEl = $('#wQuickTitle');
    const descEl = $('#wQuickDesc');
    const raw = titleEl.value.trim();
    if (!raw || state.saving) return;
    state.saving = true;
    $('#wQuickSave').disabled = true;
    $('#wQuickSaveDispatch').disabled = true;
    const prevIds = new Set(state.tasks.map(t => t.id));
    try {
      const parsed = localSmartParse(raw);
      const res = await callBackend('createLocalTask', {
        title: parsed.title,
        description: descEl.value.trim(),
        due: parsed.due,
        priority: parsed.prio,
        targetSource: 'local',
      });
      // createLocalTask returns domain.Snapshot ({ tasks: [...] }) directly
      const allReturned = Array.isArray(res?.tasks) ? res.tasks : (Array.isArray(res?.snapshot?.tasks) ? res.snapshot.tasks : []);
      const createdTask = res?.task
        || allReturned.find(x => !prevIds.has(x.id) && x.title === parsed.title)
        || allReturned.find(x => !prevIds.has(x.id))
        || null;

      resetQuickComposer();

      if (dispatchAfter) {
        if (!state.defaultStationId) {
          showToast(`已添加「${parsed.title}」，但暂无在线 AI 工位可派发`);
        } else if (createdTask?.id) {
          await dispatchTaskToDefault(createdTask.id);
          showToast(`已创建并派给 AI：「${parsed.title}」`);
        } else {
          showToast(`已添加「${parsed.title}」，请在主界面派发`);
        }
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

  async function updateConfig(patch, skipListRender = false) {
    state.config = { ...state.config, ...patch };
    applyConfigUI();
    if (!skipListRender) renderList();
    try {
      const res = await callBackend('updateDesktopWidgetConfig', patch);
      if (res?.config) {
        state.config = { ...state.config, ...res.config };
        applyConfigUI();
      }
    } catch (err) {
      showToast('保存设置失败：' + (err?.message || err));
    }
  }

  function openTaskContextMenu(task, clientX, clientY) {
    closePopovers();
    state.ctxTaskId = task.id;
    const menu = $('#wCtxMenu');
    const isDone = isDoneTask(task);
    const todayYMD = formatDateYMD(new Date());
    const tomYMD = formatDateYMD(new Date(Date.now() + 86400000));
    menu.innerHTML = `
      <div class="w-ctx-prio-row">
        <span class="w-menu-lbl" style="margin:0">优先级</span>
        <div class="w-ctx-prio-dots">
          ${[0, 1, 3, 5].map(p => `<button type="button" class="w-prio-dot p${p} ${Number(task.priority || 0) === p ? 'active' : ''}" data-ctx-prio="${p}" title="优先级 ${p}"></button>`).join('')}
        </div>
      </div>
      <div class="w-menu-div"></div>
      <button type="button" class="w-menu-item" data-ctx-due="${todayYMD}"><span>设为今天</span></button>
      <button type="button" class="w-menu-item" data-ctx-due="${tomYMD}"><span>顺延到明天</span></button>
      <button type="button" class="w-menu-item" data-ctx-due=""><span>清除截止时间</span></button>
      <div class="w-menu-div"></div>
      ${!isDone && task.st === 'inbox' && state.defaultStationId ? '<button type="button" class="w-menu-item" data-ctx-act="dispatch"><span>派给 AI 执行</span></button>' : ''}
      <button type="button" class="w-menu-item" data-ctx-act="open"><span>在星舵主界面打开</span></button>
      <button type="button" class="w-menu-item" data-ctx-act="toggle"><span>${isDone ? '恢复为未完成' : '标记已完成'}</span></button>
    `;
    menu.hidden = false;
    const mw = 196;
    const mh = menu.offsetHeight || 220;
    const x = Math.min(Math.max(8, clientX), Math.max(8, window.innerWidth - mw - 8));
    const y = Math.min(Math.max(8, clientY), Math.max(8, window.innerHeight - mh - 8));
    menu.style.left = `${x}px`;
    menu.style.top = `${y}px`;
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
    updateConfig({ pinMode: btn.dataset.pin }, true);
  });

  $('#wOpacityRange').addEventListener('input', e => {
    const val = Math.max(55, Math.min(100, Number(e.target.value) || 90));
    state.config.opacity = val;
    applyConfigUI();
  });

  $('#wOpacityRange').addEventListener('change', e => {
    const val = Math.max(55, Math.min(100, Number(e.target.value) || 90));
    updateConfig({ opacity: val }, true);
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
    updateConfig({ locked: !state.config.locked }, true);
    showToast(state.config.locked ? '已锁定桌面小组件位置' : '已解锁，可拖动移动与缩放');
  });

  $('#wSyncBtn').addEventListener('click', () => refreshState(true));

  // Quick Add events (with IME composition guard for Chinese input)
  $('#wQuickTitle').addEventListener('focus', () => setQuickExpanded(true));
  $('#wQuickTitle').addEventListener('keydown', e => {
    if (e.isComposing || e.keyCode === 229) return;
    if (e.key === 'Enter' && !e.shiftKey) {
      e.preventDefault();
      submitQuickAdd(e.ctrlKey || e.metaKey);
    } else if (e.key === 'Escape') {
      setQuickExpanded(false);
      $('#wQuickTitle').blur();
    }
  });
  $('#wQuickDesc').addEventListener('keydown', e => {
    if (e.isComposing || e.keyCode === 229) return;
    if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) {
      e.preventDefault();
      submitQuickAdd(false);
    } else if (e.key === 'Escape') {
      setQuickExpanded(false);
      $('#wQuickDesc').blur();
    }
  });
  $('#wAiParseBtn').addEventListener('click', () => runAiParse());
  $('#wQuickCancel').addEventListener('click', () => resetQuickComposer());
  $('#wQuickSave').addEventListener('click', () => submitQuickAdd(false));
  $('#wQuickSaveDispatch').addEventListener('click', () => submitQuickAdd(true));

  $('#wDueChips').addEventListener('click', e => {
    if (e.target.closest('#wCustomDueChip')) {
      state.quickCustomDue = '';
      syncQuickDueUI();
      return;
    }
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
  $('#wList').addEventListener('contextmenu', e => {
    const row = e.target.closest('.w-row[data-task-id]');
    if (!row) return;
    e.preventDefault();
    const task = state.tasks.find(t => t.id === row.dataset.taskId);
    if (task) openTaskContextMenu(task, e.clientX, e.clientY);
  });

  $('#wCtxMenu').addEventListener('click', async e => {
    const tid = state.ctxTaskId;
    const task = state.tasks.find(t => t.id === tid);
    if (!task) { closePopovers(); return; }

    const prioBtn = e.target.closest('[data-ctx-prio]');
    if (prioBtn) {
      const nextPrio = Number(prioBtn.dataset.ctxPrio || 0);
      closePopovers();
      try {
        await callBackend('editTask', { taskId: task.id, title: task.title, due: task.due || '', priority: nextPrio, lean: true });
        await refreshState(false);
      } catch (err) {
        showToast('修改优先级失败：' + (err?.message || err));
      }
      return;
    }

    const dueBtn = e.target.closest('[data-ctx-due]');
    if (dueBtn) {
      const nextDue = dueBtn.dataset.ctxDue;
      closePopovers();
      try {
        await callBackend('editTask', { taskId: task.id, title: task.title, due: nextDue, priority: Number(task.priority || 0), lean: true });
        showToast(nextDue ? `已调整截止时间至 ${nextDue}` : '已清除截止时间');
        await refreshState(false);
      } catch (err) {
        showToast('修改日期失败：' + (err?.message || err));
      }
      return;
    }

    const actBtn = e.target.closest('[data-ctx-act]');
    if (actBtn) {
      const act = actBtn.dataset.ctxAct;
      closePopovers();
      try {
        if (act === 'open') {
          await callBackend('focusMainTask', { taskId: task.id });
        } else if (act === 'dispatch') {
          if (await dispatchTaskToDefault(task.id)) {
            showToast('已派发给 AI 执行');
            await refreshState(false);
          }
        } else if (act === 'toggle') {
          if (isDoneTask(task)) {
            await callBackend('reopenTask', { taskId: task.id });
            showToast(`已恢复：「${task.title}」`);
          } else {
            await callBackend('closeTask', { taskId: task.id, syncRemote: true });
            showToast(`已完成：「${task.title}」`, task.id);
          }
          await refreshState(false);
        }
      } catch (err) {
        showToast('操作失败：' + (err?.message || err));
      }
    }
  });

  $('#wList').addEventListener('click', async e => {
    const secToggle = e.target.closest('[data-sec-toggle]');
    if (secToggle) {
      const k = secToggle.dataset.secToggle;
      state.collapsed[k] = !state.collapsed[k];
      renderList();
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
      try {
        if (await dispatchTaskToDefault(taskId)) {
          showToast('已派发给 AI 执行');
          await refreshState(false);
        }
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
    } catch (err) {
      showToast('撤销失败：' + (err?.message || err));
    }
  });

  document.addEventListener('click', e => {
    if (!e.target.closest('.w-popover') && !e.target.closest('#wViewBtn') && !e.target.closest('#wMoreBtn')) {
      closePopovers();
    }
  });

  document.addEventListener('keydown', e => {
    if (e.key === 'Escape') {
      closePopovers();
      return;
    }
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'n') {
      e.preventDefault();
      setQuickExpanded(true);
      $('#wQuickTitle')?.focus();
    }
  });

  // Real-time backend events
  window.__starhelmEvent = (event, payload) => {
    if (event === 'widget:config' && payload) {
      state.config = { ...state.config, ...payload };
      if (payload.colorMode) state.colorMode = payload.colorMode;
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
