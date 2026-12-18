(() => {
  'use strict';

  const $ = sel => document.querySelector(sel);
  const PANE_MODE = new URLSearchParams(window.location.search).get('pane') || 'main';
  const IS_DETAIL_WINDOW = PANE_MODE === 'detail';
  const IS_CREATE_WINDOW = PANE_MODE === 'create';
  const IS_LIGHTBOX_WINDOW = PANE_MODE === 'lightbox';

  // Dimension 1: Pure Time Scope
  const TIME_VIEWS = [
    { id: 'today',    label: '今天' },
    { id: 'tomorrow', label: '明天' },
    { id: 'week',     label: '最近 7 天' },
    { id: 'all',      label: '所有' },
  ];

  // Dimension 2: Clean Orthogonal Task Statuses + "其他"
  const OTHER_STATUS_SET = new Set(['queued', 'needs_me', 'paused', 'failed']);
  const SECONDARY_AUTO_HIDE_STATUSES = new Set(['shelved', 'other']);
  const STATUS_FILTERS = [
    { id: 'all',     label: '待办' },
    { id: 'inbox',   label: '待派发' },
    { id: 'running', label: '执行中' },
    { id: 'review',  label: '待验收' },
    { id: 'shelved', label: '已搁置' },
    { id: 'done',    label: '已完成' },
    { id: 'other',   label: '其他' },
  ];

  const STATUS_LABELS = {
    inbox: '待派发',
    queued: '排队中',
    running: '执行中',
    needs_me: '待拍板',
    paused: '已暂停',
    review: '待验收',
    failed: '失败',
    shelved: '已搁置',
    done: '已完成',
  };

  const WEEKDAYS_CN = ['周日', '周一', '周二', '周三', '周四', '周五', '周六'];
  const nowInit = new Date();

  const state = {
    config: {
      enabled: true,
      pinMode: 'desktop',
      locked: false,
      opacity: 90,
      view: 'today',
      statusFilter: 'all',
      mode: 'list',
      drawerWidth: 400,
      fontSize: 'md',
      themeMode: 'auto',
      showCompleted: false,
      dueReminderEnabled: true,
    },
    colorMode: 'dark',
    didaEnabled: false,
    tasks: [],
    defaultStationId: '',
    searchOpen: false,
    searchQuery: '',
    lastSyncAt: null,
    collapsed: { overdue: false, active: false, undated: false, done: true },
    // Floating / Independent Create Modal state
    createOpen: false,
    createExpanded: false,
    createMdMode: 'edit',
    quickDuePreset: 'today',
    quickCustomDue: '',
    quickStartPreset: '',
    quickCustomStart: '',
    quickPriority: 0,
    stagedAttachments: [],
    aiParsing: false,
    saving: false,
    toastTimer: null,
    undoTaskId: '',
    refreshTimer: null,
    ctxTaskId: '',
    ctxDeleteArmedId: '',
    ctxMeta: null,
    ctxClickX: 0,
    ctxClickY: 0,
    calJustDroppedTaskId: '',
    calDragSuppressClickUntil: 0,
    calDragging: false,
    pendingRefreshAfterDrag: false,
    pendingToggleIds: new Set(),
    opacitySyncTimer: null,
    lastDetailRenderKey: '',
    // Task Detail state (used in detail window & highlight in main window)
    selectedTaskId: '',
    detailTask: null,
    detailLoading: false,
    detailEditingDesc: false,
    detailEditPreview: false,
    detailDraftDesc: '',
    detailHiddenAnchors: '',
    detailSide: 'right',
    // Media preview caches (inline DingTalk/Markdown images & task attachments & sourceMedia)
    inlineImgCache: {},    // key ("taskId:url") -> { dataUrl, localPath, error }
    inlineImgPending: new Set(),
    sourceMediaCache: {},  // key ("taskId:mediaId") -> { dataUrl, localPath, error }
    sourceMediaPending: new Set(),
    attPreviewCache: {},   // key ("taskId:attId") -> dataUrl
    attPreviewPending: new Set(),
    // Lightbox state (supports dedicated full-size viewer window with zoom/rotate/pan/gallery)
    lbMeta: null, // { title, src, taskId, mediaId, localPath, url }
    lbImages: [],
    lbIndex: 0,
    lbScale: 1,
    lbRot: 0,
    lbTx: 0,
    lbTy: 0,
    lbActual: false,
    lbDragging: false,
    lbDragStartX: 0,
    lbDragStartY: 0,
    lbDragBaseX: 0,
    lbDragBaseY: 0,
    lbDragMoved: false,
    lbMaximized: false,
    // Calendar state
    calYear: nowInit.getFullYear(),
    calMonth: nowInit.getMonth(),
    calSelectedYMD: formatDateYMD(nowInit),
    calCollapsedWeek: false,
    calWheelLastAt: 0,
    ymViewMode: 'month',
    ymYear: nowInit.getFullYear(),
    // Custom Date Picker Popover
    dpTarget: null,
    dpYear: nowInit.getFullYear(),
    dpMonth: nowInit.getMonth(),
    dpSelectedYMD: formatDateYMD(nowInit),
    dpTime: '',
    dpCtxTaskId: '',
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

  function safeImgSrc(src) {
    const s = String(src || '').trim();
    if (!s) return '';
    if (/^(data:image\/|https?:\/\/|blob:)/i.test(s)) return s;
    return '';
  }

  function pad2(n) { return String(n).padStart(2, '0'); }
  function formatDateYMD(d) { return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}`; }

  function formatBytes(n) {
    const b = Number(n || 0);
    if (!b) return '';
    if (b < 1024) return `${b} B`;
    if (b < 1024 * 1024) return `${(b / 1024).toFixed(1)} KB`;
    return `${(b / (1024 * 1024)).toFixed(1)} MB`;
  }

  function startOfLocalDay(d) { return new Date(d.getFullYear(), d.getMonth(), d.getDate(), 0, 0, 0, 0); }
  function addDays(base, delta) {
    const d = new Date(base.getFullYear(), base.getMonth(), base.getDate(), 0, 0, 0, 0);
    d.setDate(d.getDate() + delta);
    return d;
  }

  function parseYMD(ymd) {
    const m = String(ymd || '').match(/^(\d{4})-(\d{2})-(\d{2})$/);
    if (!m) return null;
    return new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3]), 0, 0, 0, 0);
  }

  function inferYearNear(ref, month1, day) {
    const yr = ref.getFullYear();
    const cand = new Date(yr, month1 - 1, day, 12, 0, 0, 0);
    const diffDays = (cand.getTime() - ref.getTime()) / 86400000;
    if (diffDays > 180) return yr - 1;
    if (diffDays < -180) return yr + 1;
    return yr;
  }

  function isLocalTodayIso(isoStr) {
    if (!isoStr) return false;
    const d = new Date(isoStr);
    if (Number.isNaN(d.getTime())) return false;
    return formatDateYMD(d) === formatDateYMD(new Date());
  }

  function normalizeTimeView(raw) {
    const v = String(raw || '').toLowerCase().trim();
    if (v === 'today' || v === 'tomorrow' || v === 'week' || v === 'all') return v;
    return 'today';
  }

  function normalizeStatusFilter(raw) {
    const v = String(raw || '').toLowerCase().trim();
    if (OTHER_STATUS_SET.has(v)) return 'other';
    if (STATUS_FILTERS.some(x => x.id === v)) return v;
    return 'all';
  }

  function normalizeMode(raw) {
    return String(raw || '').toLowerCase().trim() === 'calendar' ? 'calendar' : 'list';
  }

  function normalizeFontSize(raw) {
    const v = String(raw || '').toLowerCase().trim();
    if (v === 'sm' || v === 'md' || v === 'lg' || v === 'xl') return v;
    return 'md';
  }

  function normalizeThemeMode(raw) {
    const v = String(raw || '').toLowerCase().trim();
    if (v === 'dark' || v === 'light' || v === 'auto') return v;
    return 'auto';
  }

  function clampDrawerWidth(w) {
    const n = Math.round(Number(w) || 400);
    return Math.max(300, Math.min(720, n));
  }

  function parseDueInfo(raw) {
    const s = String(raw || '').replace(/截止$/g, '').trim();
    if (!s) return null;
    const now = new Date();
    const todayStart = startOfLocalDay(now);
    let d = null;
    let hasTime = false;

    const mRel = s.match(/^(今日|今天|明日|明天|昨日|昨天|后天)(?:\s+(\d{1,2}):(\d{2}))?/);
    if (mRel) {
      let delta = 0;
      if (mRel[1] === '明日' || mRel[1] === '明天') delta = 1;
      else if (mRel[1] === '后天') delta = 2;
      else if (mRel[1] === '昨日' || mRel[1] === '昨天') delta = -1;
      const base = addDays(todayStart, delta);
      const hh = mRel[2] !== undefined ? Number(mRel[2]) : 23;
      const mm = mRel[3] !== undefined ? Number(mRel[3]) : 59;
      hasTime = mRel[2] !== undefined && !(hh === 0 && mm === 0) && !(hh === 23 && mm === 59);
      d = new Date(base.getFullYear(), base.getMonth(), base.getDate(), hh, mm, 0, 0);
    } else if (/(?:Z|[+-]\d{2}:?\d{2})$/i.test(s)) {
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
        const mShort = s.match(/^(\d{1,2})[-/月](\d{1,2})日?(?:[T\s](\d{1,2}):(\d{2}))?/);
        if (mShort) {
          const mo = Number(mShort[1]);
          const da = Number(mShort[2]);
          const yr = inferYearNear(now, mo, da);
          const hh = mShort[3] !== undefined ? Number(mShort[3]) : 23;
          const mm = mShort[4] !== undefined ? Number(mShort[4]) : 59;
          hasTime = mShort[3] !== undefined && !(hh === 0 && mm === 0) && !(hh === 23 && mm === 59);
          d = new Date(yr, mo - 1, da, hh, mm, 0, 0);
        } else {
          const parsed = new Date(s);
          if (!Number.isNaN(parsed.getTime())) {
            d = parsed;
            hasTime = /T\d{2}:\d{2}|\s\d{2}:\d{2}/.test(s);
          }
        }
      }
    }

    if (!d || Number.isNaN(d.getTime())) return null;
    const dueDayStart = startOfLocalDay(d);
    const dayOffset = Math.round((dueDayStart.getTime() - todayStart.getTime()) / 86400000);
    const isToday = dayOffset === 0;
    const isTomorrow = dayOffset === 1;
    const isOverdue = dayOffset < 0 || (isToday && hasTime && d.getTime() < now.getTime());
    const ymd = formatDateYMD(d);

    let label = '';
    if (isToday) {
      label = hasTime ? `${pad2(d.getHours())}:${pad2(d.getMinutes())}` : '今天';
    } else if (isTomorrow) {
      label = hasTime ? `明天 ${pad2(d.getHours())}:${pad2(d.getMinutes())}` : '明天';
    } else if (d.getFullYear() !== now.getFullYear()) {
      label = hasTime ? `${ymd} ${pad2(d.getHours())}:${pad2(d.getMinutes())}` : ymd;
    } else {
      const md = `${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}`;
      label = hasTime ? `${md} ${pad2(d.getHours())}:${pad2(d.getMinutes())}` : md;
    }
    return { date: d, ymd, dayOffset, hasTime, isToday, isTomorrow, isOverdue, label };
  }

  function isActiveTask(t) { return t && t.st !== 'done' && t.st !== 'cancelled' && t.st !== 'archived' && t.st !== 'shelved'; }
  function isDoneTask(t) { return t && t.st === 'done'; }

  function shortMDLabel(ymd) {
    const m = String(ymd || '').match(/^(\d{4})-(\d{2})-(\d{2})$/);
    if (!m) return String(ymd || '');
    return `${m[2]}-${m[3]}`;
  }

  function getTaskDateSpan(t) {
    if (!t) return null;
    const startInfo = parseDueInfo(t.start || t.startAt);
    const dueInfo = parseDueInfo(t.due);
    if (!startInfo && !dueInfo) return null;
    if (startInfo && dueInfo && startInfo.ymd < dueInfo.ymd) {
      return {
        startYmd: startInfo.ymd,
        endYmd: dueInfo.ymd,
        isMultiDay: true,
        startInfo,
        dueInfo,
        spanLabel: `${shortMDLabel(startInfo.ymd)}~${shortMDLabel(dueInfo.ymd)}`,
      };
    }
    const single = dueInfo || startInfo;
    return {
      startYmd: single.ymd,
      endYmd: single.ymd,
      isMultiDay: false,
      startInfo: startInfo || null,
      dueInfo: single,
      spanLabel: '',
    };
  }

  function matchesSearchQuery(t) {
    const q = String(state.searchQuery || '').trim().toLowerCase();
    if (!q) return true;
    if (!t) return false;
    if (String(t.title || '').toLowerCase().includes(q)) return true;
    if (String(sourceLabelText(t)).toLowerCase().includes(q)) return true;
    if (Array.isArray(t.tags) && t.tags.some(tag => String(tag || '').toLowerCase().includes(q))) return true;
    return false;
  }

  function matchesStatusFilter(t, statusId) {
    if (!t) return false;
    if (!statusId || statusId === 'all') return isActiveTask(t);
    if (statusId === 'other') return OTHER_STATUS_SET.has(t.st);
    return t.st === statusId;
  }

  function matchesTimeScope(t, viewId) {
    if (viewId === 'all') return true;
    const span = getTaskDateSpan(t);
    const info = span?.dueInfo || null;
    if (!info) {
      if (t.st === 'done' && viewId === 'today' && isLocalTodayIso(t.completedAt || t.updatedAt)) return true;
      return false;
    }
    const todayYMD = formatDateYMD(new Date());
    const tomYMD = formatDateYMD(addDays(new Date(), 1));
    const weekEndYMD = formatDateYMD(addDays(new Date(), 6));
    if (viewId === 'today') {
      return info.isOverdue || info.isToday || (span.isMultiDay && span.startYmd <= todayYMD && span.endYmd >= todayYMD);
    }
    if (viewId === 'tomorrow') {
      return info.isTomorrow || (span.isMultiDay && span.startYmd <= tomYMD && span.endYmd >= tomYMD);
    }
    if (viewId === 'week') {
      return info.isOverdue || (info.dayOffset >= 0 && info.dayOffset <= 6) || (span.isMultiDay && span.startYmd <= weekEndYMD && span.endYmd >= todayYMD);
    }
    return true;
  }

  function sortTasks(list) {
    return [...list].sort((a, b) => {
      if (Boolean(b.pinned) !== Boolean(a.pinned)) return b.pinned ? 1 : -1;
      const pa = Number(a.priority || 0);
      const pb = Number(b.priority || 0);
      if (pb !== pa) return pb - pa;
      const da = parseDueInfo(a.due);
      const db = parseDueInfo(b.due);
      if (da && db && da.date.getTime() !== db.date.getTime()) return da.date.getTime() - db.date.getTime();
      if (da && !db) return -1;
      if (!da && db) return 1;
      return String(b.updatedAt || '').localeCompare(String(a.updatedAt || ''));
    });
  }

  function getTimeBuckets(viewId, statusId) {
    const matched = state.tasks.filter(t => matchesTimeScope(t, viewId) && matchesStatusFilter(t, statusId) && matchesSearchQuery(t));
    const overdue = [];
    const primary = [];
    const undated = [];
    for (const t of matched) {
      const info = parseDueInfo(t.due);
      if (!info) undated.push(t);
      else if (info.isOverdue && !isDoneTask(t) && t.st !== 'shelved') overdue.push(t);
      else primary.push(t);
    }
    const done = statusId === 'done'
      ? []
      : state.tasks
          .filter(t => isDoneTask(t) && matchesSearchQuery(t) && (viewId !== 'today' || isLocalTodayIso(t.completedAt || t.updatedAt)))
          .sort((a, b) => String(b.completedAt || b.updatedAt || '').localeCompare(String(a.completedAt || a.updatedAt || '')))
          .slice(0, 40);
    return { overdue: sortTasks(overdue), primary: sortTasks(primary), undated: sortTasks(undated), done };
  }

  function getViewCount(viewId, statusId) {
    const b = getTimeBuckets(viewId, statusId);
    return b.overdue.length + b.primary.length + b.undated.length;
  }

  function getStatusCountsForCurrentContext() {
    const mode = normalizeMode(state.config.mode);
    let scoped;
    if (mode === 'calendar') {
      const monthStart = `${state.calYear}-${pad2(state.calMonth + 1)}-01`;
      const lastDay = new Date(state.calYear, state.calMonth + 1, 0).getDate();
      const monthEnd = `${state.calYear}-${pad2(state.calMonth + 1)}-${pad2(lastDay)}`;
      scoped = state.tasks.filter(t => {
        if (!matchesSearchQuery(t)) return false;
        const span = getTaskDateSpan(t);
        return span && span.startYmd <= monthEnd && span.endYmd >= monthStart;
      });
    } else {
      const viewId = normalizeTimeView(state.config.view);
      scoped = state.tasks.filter(t => matchesTimeScope(t, viewId) && matchesSearchQuery(t));
    }
    const counts = { all: 0, inbox: 0, running: 0, review: 0, shelved: 0, done: 0, other: 0 };
    for (const t of scoped) {
      if (isActiveTask(t)) counts.all++;
      if (OTHER_STATUS_SET.has(t.st)) counts.other++;
      else if (counts[t.st] !== undefined) counts[t.st]++;
    }
    return counts;
  }

  function resolveEffectiveColorMode() {
    const tm = normalizeThemeMode(state.config?.themeMode);
    if (tm === 'light') return 'light';
    if (tm === 'dark') return 'dark';
    if (state.colorMode === 'light') return 'light';
    if (state.colorMode === 'system' && window.matchMedia?.('(prefers-color-scheme: light)').matches) return 'light';
    return 'dark';
  }

  function syncQuickTriggerLabel() {
    const txtEl = document.querySelector('#wQuickTrigger .w-quick-trigger-txt');
    if (!txtEl) return;
    if (normalizeMode(state.config.mode) === 'calendar') {
      const sel = parseYMD(state.calSelectedYMD);
      if (sel) {
        txtEl.textContent = `添加任务到 ${sel.getMonth() + 1}月${sel.getDate()}日…`;
        return;
      }
    }
    txtEl.textContent = '新建任务…';
  }

  function setBoundedCache(obj, key, val, maxEntries = 60) {
    if (Object.prototype.hasOwnProperty.call(obj, key)) delete obj[key];
    obj[key] = val;
    const keys = Object.keys(obj);
    if (keys.length > maxEntries) {
      for (let i = 0; i < keys.length - maxEntries; i++) delete obj[keys[i]];
    }
  }

  async function patchTaskSafely(taskId, patch) {
    const detail = await callBackend('getTaskDetail', { taskId });
    const full = detail?.task;
    if (!full || !full.id) {
      throw new Error('无法读取完整任务数据，已取消保存以防丢失内容');
    }
    const req = {
      taskId: full.id,
      title: patch.title !== undefined ? patch.title : full.title,
      description: patch.description !== undefined ? patch.description : (full.description || ''),
      extraNotes: patch.extraNotes !== undefined ? patch.extraNotes : (full.extraNotes || ''),
      startAt: patch.startAt !== undefined ? patch.startAt : (full.startAt || full.start || ''),
      due: patch.due !== undefined ? patch.due : (full.due || ''),
      priority: patch.priority !== undefined ? patch.priority : Number(full.priority || 0),
      tags: patch.tags !== undefined ? patch.tags : full.tags,
      lean: true,
    };
    return callBackend('editTask', req);
  }

  function applyConfigUI() {
    const cfg = state.config || {};
    document.documentElement.dataset.mode = resolveEffectiveColorMode();
    document.documentElement.dataset.fs = normalizeFontSize(cfg.fontSize);

    const opacity = Math.max(55, Math.min(100, Number(cfg.opacity) || 90));
    document.documentElement.style.setProperty('--w-opacity', (opacity / 100).toFixed(2));
    $('#widgetShell')?.classList.toggle('is-locked', Boolean(cfg.locked));

    if (IS_DETAIL_WINDOW || IS_CREATE_WINDOW || IS_LIGHTBOX_WINDOW) return;

    const lockBtn = $('#wLockBtn');
    if (lockBtn) {
      const lockedStr = cfg.locked ? '1' : '0';
      lockBtn.classList.toggle('is-active', Boolean(cfg.locked));
      lockBtn.title = cfg.locked ? '已锁定位置（点击解锁拖动）' : '未锁定（点击锁定位置与大小）';
      const svg = $('#wLockSvg');
      if (svg && svg.dataset.locked !== lockedStr) {
        svg.dataset.locked = lockedStr;
        svg.innerHTML = cfg.locked
          ? '<rect x="3" y="11" width="18" height="11" rx="2"/><path d="M7 11V7a5 5 0 0 1 10 0v4"/>'
          : '<rect x="3" y="11" width="18" height="11" rx="2"/><path d="M7 11V7a5 5 0 0 1 9.9-1"/>';
      }
    }

    $('#wSearchBtn')?.classList.toggle('is-active', Boolean(state.searchOpen));

    const opRange = $('#wOpacityRange');
    if (opRange) opRange.value = String(opacity);
    const opVal = $('#wOpacityVal');
    if (opVal) opVal.textContent = `${opacity}%`;

    document.querySelectorAll('#wPinSeg button').forEach(btn => {
      btn.classList.toggle('active', btn.dataset.pin === (cfg.pinMode || 'desktop'));
    });
    document.querySelectorAll('#wFontSeg button').forEach(btn => {
      btn.classList.toggle('active', btn.dataset.font === normalizeFontSize(cfg.fontSize));
    });
    document.querySelectorAll('#wThemeSeg button').forEach(btn => {
      btn.classList.toggle('active', btn.dataset.theme === normalizeThemeMode(cfg.themeMode));
    });

    const wMode = normalizeMode(cfg.mode);
    document.querySelectorAll('#wModeSwitch .w-mode-btn, #wModeSeg button').forEach(btn => {
      btn.classList.toggle('active', btn.dataset.mode === wMode);
    });
    $('#wViewBtn').hidden = wMode === 'calendar';
    $('#wCalNav').hidden = wMode !== 'calendar';
    $('#wList').hidden = wMode === 'calendar';
    $('#wCalWrap').hidden = wMode !== 'calendar';
    syncQuickTriggerLabel();

    const showDoneCheck = $('#wShowDoneCheck');
    if (showDoneCheck) showDoneCheck.classList.toggle('is-on', Boolean(cfg.showCompleted));
  }

  function triggerSmoothViewFade(mode) {
    const target = mode === 'calendar' ? $('#wCalWrap') : $('#wList');
    if (!target) return;
    target.classList.remove('is-switching');
    void target.offsetWidth;
    target.classList.add('is-switching');
  }

  function renderStatusBar() {
    const bar = $('#wStatusBar');
    if (!bar) return;
    const cur = normalizeStatusFilter(state.config.statusFilter);
    const counts = getStatusCountsForCurrentContext();
    const visibleFilters = STATUS_FILTERS.filter(st => {
      if (st.id === 'all' || st.id === cur) return true;
      return (counts[st.id] || 0) > 0;
    });
    bar.innerHTML = visibleFilters.map(st => `
      <button type="button" class="w-st-pill st-${st.id} ${st.id === cur ? 'active' : ''}" data-status="${st.id}" role="tab" aria-selected="${st.id === cur}">
        <span>${esc(st.label)}</span>
        <span class="w-st-cnt">${counts[st.id] ?? 0}</span>
      </button>
    `).join('');
  }

  function renderViewMenu() {
    const menu = $('#wViewMenu');
    if (!menu) return;
    const cur = normalizeTimeView(state.config.view);
    const stId = normalizeStatusFilter(state.config.statusFilter);
    menu.innerHTML = TIME_VIEWS.map(v => `
      <button type="button" class="w-menu-item ${v.id === cur ? 'active' : ''}" data-view="${v.id}">
        <span>${esc(v.label)}</span>
        <span class="w-menu-cnt">${getViewCount(v.id, stId)}</span>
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

  function statusBadgeHtml(st, showInbox = false) {
    if (!st) return '';
    if (st === 'inbox' && !showInbox) return '';
    const lbl = STATUS_LABELS[st];
    if (!lbl) return '';
    return `<span class="w-ai-tag st-${esc(st)}">${esc(lbl)}</span>`;
  }

  function sourceLabelText(task) {
    if (task.srcLbl) {
      const raw = String(task.srcLbl);
      return state.didaEnabled ? raw : raw.replace(/钉钉→滴答/g, '钉钉');
    }
    const s = String(task.source || '').toLowerCase();
    if (s === 'dida365') return state.didaEnabled ? '滴答清单' : '本地任务';
    if (s === 'yunxiao') return '云效';
    if (s === 'dingtalk' || s === 'dingtalk_dida') return '钉钉';
    return '本地任务';
  }

  function renderRow(t, done, opts = {}) {
    const span = getTaskDateSpan(t);
    const info = span?.dueInfo || parseDueInfo(t.due);
    let dueHtml = '';
    if (span?.isMultiDay) {
      dueHtml = `<span class="w-due is-span-badge" title="跨多天任务：${esc(span.startYmd)} 至 ${esc(span.endYmd)}">
          <svg width="11.5" height="11.5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="4" width="18" height="18" rx="2"/><line x1="16" y1="2" x2="16" y2="6"/><line x1="8" y1="2" x2="8" y2="6"/><line x1="3" y1="10" x2="21" y2="10"/></svg>
          <span>${esc(span.spanLabel)}</span>
        </span>`;
    } else if (opts.hideDueYMD && info && info.ymd === opts.hideDueYMD && !info.hasTime) {
      const src = sourceLabelText(t);
      dueHtml = src ? `<span class="w-due is-src-quiet">${esc(src)}</span>` : '';
    } else if (info) {
      const dueCls = info.isOverdue && !done && t.st !== 'shelved' ? 'is-overdue' : (done ? 'is-muted' : '');
      dueHtml = `<span class="w-due ${dueCls}">
          <svg width="11.5" height="11.5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="9"/><path d="M12 7v5l3 2"/></svg>
          <span>${esc(info.label)}</span>
        </span>`;
    }
    const canDispatch = !done && t.st === 'inbox' && state.defaultStationId;
    const dispatchBtn = canDispatch
      ? `<button type="button" class="w-row-dispatch" data-dispatch-id="${esc(t.id)}" title="交给 AI 立即执行">派给 AI</button>`
      : '';
    const jumpBtn = `<button type="button" class="w-row-jump-btn" data-open-main-id="${esc(t.id)}" title="在星舵主窗口定位此任务" aria-label="跳转主窗口">
      <svg width="12.5" height="12.5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.1" stroke-linecap="round" stroke-linejoin="round"><path d="M18 13v6a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h6"/><polyline points="15 3 21 3 21 9"/><line x1="10" y1="14" x2="21" y2="3"/></svg>
    </button>`;
    const isSel = state.selectedTaskId === t.id;
    return `
      <div class="w-row ${done ? 'is-done' : ''} ${isSel ? 'is-selected' : ''}" data-task-id="${esc(t.id)}" role="listitem">
        <button type="button" class="w-cb ${prioClass(t.priority)} ${done ? 'is-checked' : ''}" data-toggle-id="${esc(t.id)}" data-done="${done ? '1' : '0'}" aria-label="${done ? '恢复待办' : '完成待办'}">
          ${done ? '<svg width="10" height="10" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="3" stroke-linecap="round" stroke-linejoin="round"><path d="M20 6 9 17l-5-5"/></svg>' : ''}
        </button>
        <div class="w-row-main">
          ${t.pinned ? '<span class="w-pin-ic" title="已置顶">★</span>' : ''}
          <span class="w-row-title" title="${esc(t.title)}">${esc(t.title)}</span>
          ${!done ? statusBadgeHtml(t.st, false) : ''}
        </div>
        <div class="w-row-right">
          <div class="w-row-hover-acts">
            ${dispatchBtn}
            ${jumpBtn}
          </div>
          ${dueHtml}
        </div>
      </div>`;
  }

  function renderFooterStatus(countText) {
    const leftEl = $('#wFooterLeft');
    if (!leftEl) return;
    const syncTime = state.lastSyncAt
      ? `${pad2(state.lastSyncAt.getHours())}:${pad2(state.lastSyncAt.getMinutes())}`
      : '';
    const q = String(state.searchQuery || '').trim();
    leftEl.textContent = q
      ? `搜索「${q}」· ${countText}`
      : `${syncTime ? `已同步 ${syncTime} · ` : ''}${countText}`;
  }

  function renderMainContent() {
    if (IS_DETAIL_WINDOW) {
      renderDetailPane();
      return;
    }
    if (IS_CREATE_WINDOW || IS_LIGHTBOX_WINDOW) return;
    renderStatusBar();
    if (!$('#wViewMenu')?.hidden) renderViewMenu();
    syncQuickTriggerLabel();
    const wMode = normalizeMode(state.config.mode);
    if (wMode === 'calendar') renderCalendar();
    else renderList();
  }

  function renderList() {
    const viewId = normalizeTimeView(state.config.view);
    const statusId = normalizeStatusFilter(state.config.statusFilter);
    const viewDef = TIME_VIEWS.find(v => v.id === viewId) || TIME_VIEWS[0];
    const stDef = STATUS_FILTERS.find(s => s.id === statusId) || STATUS_FILTERS[0];
    $('#wViewTitle').textContent = viewDef.label;

    const { overdue, primary, undated, done } = getTimeBuckets(viewId, statusId);
    const totalCount = overdue.length + primary.length + undated.length;
    const cntBadge = $('#wSearchCount');
    if (cntBadge) {
      const hasQ = Boolean(String(state.searchQuery || '').trim());
      cntBadge.hidden = !hasQ;
      if (hasQ) cntBadge.textContent = `${totalCount} 项`;
    }
    renderFooterStatus(`共 ${totalCount} 项`);

    const chevSvg = '<svg class="w-sec-chev" width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"><path d="m6 9 6 6 6-6"/></svg>';
    const parts = [];

    if (overdue.length > 0) {
      parts.push(`
        <section class="w-sec ${state.collapsed.overdue ? 'is-collapsed' : ''}" data-sec="overdue">
          <div class="w-sec-hd">
            <button type="button" class="w-sec-toggle is-overdue" data-sec-toggle="overdue">${chevSvg}<span>已逾期</span><span class="w-sec-cnt">${overdue.length}</span></button>
            <button type="button" class="w-postpone-btn" id="wPostponeBtn" title="将所有已逾期任务顺延到今天">顺延</button>
          </div>
          ${state.collapsed.overdue ? '' : overdue.map(t => renderRow(t, false)).join('')}
        </section>
      `);
    }

    if (viewId === 'week' && primary.length > 0) {
      const byDay = new Map();
      for (const t of primary) {
        const info = parseDueInfo(t.due);
        const key = info ? info.ymd : 'other';
        if (!byDay.has(key)) byDay.set(key, []);
        byDay.get(key).push(t);
      }
      const sortedDays = [...byDay.keys()].sort();
      const todayYMD = formatDateYMD(new Date());
      const tomYMD = formatDateYMD(addDays(new Date(), 1));
      for (const ymd of sortedDays) {
        const dayTasks = byDay.get(ymd);
        const dObj = parseYMD(ymd);
        let dayTitle = ymd;
        if (ymd === todayYMD) dayTitle = '今天';
        else if (ymd === tomYMD) dayTitle = '明天';
        else if (dObj) dayTitle = `${pad2(dObj.getMonth() + 1)}-${pad2(dObj.getDate())} ${WEEKDAYS_CN[dObj.getDay()]}`;
        const secKey = `day_${ymd}`;
        const isCol = Boolean(state.collapsed[secKey]);
        parts.push(`
          <section class="w-sec ${isCol ? 'is-collapsed' : ''}" data-sec="${esc(secKey)}">
            <div class="w-sec-hd">
              <button type="button" class="w-sec-toggle" data-sec-toggle="${esc(secKey)}">${chevSvg}<span>${esc(dayTitle)}</span><span class="w-sec-cnt">${dayTasks.length}</span></button>
            </div>
            ${isCol ? '' : dayTasks.map(t => renderRow(t, isDoneTask(t))).join('')}
          </section>
        `);
      }
    } else if (primary.length > 0) {
      const secLabel = statusId === 'done' ? '已完成' : (viewId === 'all' ? '已排期' : viewDef.label);
      parts.push(`
        <section class="w-sec ${state.collapsed.active ? 'is-collapsed' : ''}" data-sec="active">
          <div class="w-sec-hd">
            <button type="button" class="w-sec-toggle" data-sec-toggle="active">${chevSvg}<span>${esc(secLabel)}</span><span class="w-sec-cnt">${primary.length}</span></button>
          </div>
          ${state.collapsed.active ? '' : primary.map(t => renderRow(t, isDoneTask(t))).join('')}
        </section>
      `);
    }

    if (undated.length > 0) {
      parts.push(`
        <section class="w-sec ${state.collapsed.undated ? 'is-collapsed' : ''}" data-sec="undated">
          <div class="w-sec-hd">
            <button type="button" class="w-sec-toggle" data-sec-toggle="undated">${chevSvg}<span>未设日期</span><span class="w-sec-cnt">${undated.length}</span></button>
          </div>
          ${state.collapsed.undated ? '' : undated.map(t => renderRow(t, isDoneTask(t))).join('')}
        </section>
      `);
    }

    if (totalCount === 0) {
      const hint = statusId === 'all'
        ? `「${viewDef.label}」暂无待办，点击上方「+ 新建任务…」快速添加`
        : `「${viewDef.label} · ${stDef.label}」暂无匹配任务`;
      parts.push(`<div class="w-empty">${esc(hint)}</div>`);
    }

    if (done.length > 0 && statusId !== 'done' && state.config.showCompleted) {
      const isCol = state.collapsed.done;
      parts.push(`
        <section class="w-sec ${isCol ? 'is-collapsed' : ''}" data-sec="done">
          <div class="w-sec-hd">
            <button type="button" class="w-sec-toggle is-done" data-sec-toggle="done">${chevSvg}<span>已完成</span><span class="w-sec-cnt">${done.length}</span></button>
          </div>
          ${isCol ? '' : done.map(t => renderRow(t, true)).join('')}
        </section>
      `);
    }

    $('#wList').innerHTML = parts.join('');
  }

  function renderCalendar() {
    const year = state.calYear;
    const month = state.calMonth;
    const statusId = normalizeStatusFilter(state.config.statusFilter);
    $('#wCalMonthTitle').textContent = `${year}年${month + 1}月`;

    const firstOfMonth = new Date(year, month, 1);
    const startWeekday = (firstOfMonth.getDay() + 6) % 7;
    const daysInMonth = new Date(year, month + 1, 0).getDate();
    const totalWeeks = startWeekday + daysInMonth > 35 ? 6 : 5;
    const gridStart = addDays(firstOfMonth, -startWeekday);
    const gridEnd = addDays(gridStart, totalWeeks * 7 - 1);
    const gridStartYMD = formatDateYMD(gridStart);
    const gridEndYMD = formatDateYMD(gridEnd);
    const monthStartYMD = `${year}-${pad2(month + 1)}-01`;
    const monthEndYMD = `${year}-${pad2(month + 1)}-${pad2(daysInMonth)}`;
    const todayYMD = formatDateYMD(new Date());

    const byDate = new Map();
    const calEntries = [];
    let monthCount = 0;

    for (const t of state.tasks) {
      if (!matchesSearchQuery(t)) continue;
      const matched = statusId === 'all'
        ? (isActiveTask(t) || (isDoneTask(t) && state.config.showCompleted))
        : matchesStatusFilter(t, statusId);
      if (!matched) continue;
      const span = getTaskDateSpan(t);
      if (!span) continue;

      if (span.startYmd <= monthEndYMD && span.endYmd >= monthStartYMD && (statusId === 'done' || isActiveTask(t) || statusId === 'shelved')) {
        monthCount++;
      }

      if (span.startYmd <= gridEndYMD && span.endYmd >= gridStartYMD) {
        calEntries.push({ task: t, span });
        const clampedStart = span.startYmd < gridStartYMD ? gridStart : (parseYMD(span.startYmd) || gridStart);
        const clampedEnd = span.endYmd > gridEndYMD ? gridEnd : (parseYMD(span.endYmd) || gridEnd);
        for (let cur = new Date(clampedStart.getTime()); cur <= clampedEnd; cur = addDays(cur, 1)) {
          const ymd = formatDateYMD(cur);
          if (!byDate.has(ymd)) byDate.set(ymd, []);
          byDate.get(ymd).push(t);
        }
      } else if (state.calSelectedYMD >= span.startYmd && state.calSelectedYMD <= span.endYmd) {
        if (!byDate.has(state.calSelectedYMD)) byDate.set(state.calSelectedYMD, []);
        byDate.get(state.calSelectedYMD).push(t);
      }
    }

    for (const [k, arr] of byDate.entries()) {
      const spansFirst = arr.filter(x => !isDoneTask(x) && getTaskDateSpan(x)?.isMultiDay);
      const singles = arr.filter(x => !isDoneTask(x) && !getTaskDateSpan(x)?.isMultiDay);
      const dones = arr.filter(isDoneTask);
      byDate.set(k, [...sortTasks(spansFirst), ...sortTasks(singles), ...dones]);
    }

    // Build week rows (either full month 5-6 weeks OR 1-week collapsed strip containing selected day)
    let allWeeks = [];
    for (let w = 0; w < totalWeeks; w++) {
      const days = [];
      for (let c = 0; c < 7; c++) days.push(addDays(gridStart, w * 7 + c));
      allWeeks.push({
        days,
        ymds: days.map(formatDateYMD),
        startYmd: formatDateYMD(days[0]),
        endYmd: formatDateYMD(days[6]),
      });
    }

    let visibleWeeks = allWeeks;
    if (state.calCollapsedWeek) {
      const targetWeek = allWeeks.find(wk => wk.ymds.includes(state.calSelectedYMD))
        || allWeeks.find(wk => wk.ymds.includes(todayYMD))
        || allWeeks[0];
      visibleWeeks = targetWeek ? [targetWeek] : allWeeks.slice(0, 1);
    }

    const maxLanes = state.calCollapsedWeek ? 4 : 3;
    const gridEl = $('#wCalGrid');
    gridEl.classList.toggle('is-collapsed-week', Boolean(state.calCollapsedWeek));
    const colBtn = $('#wCalCollapseBtn');
    const colLbl = $('#wCalCollapseLbl');
    if (colBtn) colBtn.classList.toggle('is-collapsed', Boolean(state.calCollapsedWeek));
    if (colLbl) colLbl.textContent = state.calCollapsedWeek ? '展开月历' : '收起月历';

    const weeksHtml = visibleWeeks.map(wk => {
      // Collect entries overlapping this week
      const weekSegs = [];
      for (const entry of calEntries) {
        const { task, span } = entry;
        if (span.endYmd < wk.startYmd || span.startYmd > wk.endYmd) continue;
        const cStart = span.startYmd <= wk.startYmd ? 0 : wk.ymds.indexOf(span.startYmd);
        const cEnd = span.endYmd >= wk.endYmd ? 6 : wk.ymds.indexOf(span.endYmd);
        if (cStart < 0 || cEnd < 0 || cEnd < cStart) continue;
        weekSegs.push({
          task,
          span,
          cStart,
          cEnd,
          colSpan: cEnd - cStart + 1,
          startsBefore: span.startYmd < wk.startYmd,
          endsAfter: span.endYmd > wk.endYmd,
        });
      }

      // Sort: multi-day spans first (earlier start, longer span, higher priority), then single-day matching agenda order!
      weekSegs.sort((a, b) => {
        if (a.span.isMultiDay !== b.span.isMultiDay) return a.span.isMultiDay ? -1 : 1;
        if (isDoneTask(a.task) !== isDoneTask(b.task)) return isDoneTask(a.task) ? 1 : -1;
        if (a.span.isMultiDay) {
          if (a.cStart !== b.cStart) return a.cStart - b.cStart;
          if (b.colSpan !== a.colSpan) return b.colSpan - a.colSpan;
        }
        if (Boolean(b.task.pinned) !== Boolean(a.task.pinned)) return b.task.pinned ? 1 : -1;
        const pa = Number(a.task.priority || 0);
        const pb = Number(b.task.priority || 0);
        if (pb !== pa) return pb - pa;
        const da = parseDueInfo(a.task.due);
        const db = parseDueInfo(b.task.due);
        if (da && db && da.date.getTime() !== db.date.getTime()) return da.date.getTime() - db.date.getTime();
        return String(b.task.updatedAt || '').localeCompare(String(a.task.updatedAt || ''));
      });

      const lanes = Array.from({ length: maxLanes }, () => Array(7).fill(false));
      const placed = [];
      const overflowByCol = Array(7).fill(0);

      for (const seg of weekSegs) {
        let laneIdx = -1;
        for (let l = 0; l < maxLanes; l++) {
          let free = true;
          for (let c = seg.cStart; c <= seg.cEnd; c++) {
            if (lanes[l][c]) { free = false; break; }
          }
          if (free) { laneIdx = l; break; }
        }
        if (laneIdx >= 0) {
          for (let c = seg.cStart; c <= seg.cEnd; c++) lanes[laneIdx][c] = true;
          placed.push({ ...seg, laneIdx });
        } else {
          for (let c = seg.cStart; c <= seg.cEnd; c++) overflowByCol[c]++;
        }
      }

      const cellsHtml = wk.days.map((d, colIdx) => {
        const ymd = wk.ymds[colIdx];
        const isOther = d.getMonth() !== month;
        const isToday = ymd === todayYMD;
        const isSelected = ymd === state.calSelectedYMD;
        const isWknd = colIdx >= 5;
        const dayTasks = byDate.get(ymd) || [];
        const overflow = overflowByCol[colIdx];
        const dotsHtml = dayTasks.slice(0, 3).map(t => `<span class="w-cal-dot ${prioClass(t.priority)}"></span>`).join('');
        return `
          <div class="w-cal-cell ${isOther ? 'is-other-month' : ''} ${isToday ? 'is-today' : ''} ${isSelected ? 'is-selected' : ''} ${isWknd ? 'is-weekend' : ''}" data-cal-ymd="${ymd}">
            <div class="w-cal-cell-top">
              <span class="w-cal-num">${d.getDate()}</span>
              ${overflow > 0 ? `<span class="w-cal-more">+${overflow}</span>` : ''}
            </div>
            ${dayTasks.length > 0 ? `<div class="w-cal-dots">${dotsHtml}</div>` : ''}
          </div>
        `;
      }).join('');

      const barsHtml = placed.map(seg => {
        const t = seg.task;
        const done = isDoneTask(t);
        const justDropped = state.calJustDroppedTaskId && state.calJustDroppedTaskId === t.id;
        const cls = [
          'w-cal-bar',
          prioClass(t.priority),
          seg.span.isMultiDay ? 'is-span' : '',
          seg.startsBefore ? 'cont-left' : '',
          seg.endsAfter ? 'cont-right' : '',
          done ? 'is-done' : '',
          justDropped ? 'is-just-dropped' : '',
        ].filter(Boolean).join(' ');
        const tip = seg.span.isMultiDay
          ? `${t.title}（${seg.span.startYmd} ~ ${seg.span.endYmd}，拖动可平移日期，拖左右边可调跨度）`
          : `${t.title}（拖动可换日期，拖左右边可拉成跨多天）`;
        const leftHandle = !seg.startsBefore ? '<span class="w-cal-bar-handle is-left" data-cal-resize="start" title="拖动调整开始日期"></span>' : '';
        const rightHandle = !seg.endsAfter ? '<span class="w-cal-bar-handle is-right" data-cal-resize="end" title="拖动调整结束日期"></span>' : '';
        return `<button type="button" class="${cls}" style="grid-column:${seg.cStart + 1} / span ${seg.colSpan};grid-row:${seg.laneIdx + 1}" data-cal-task-id="${esc(t.id)}" data-cal-bar-ymd="${wk.ymds[seg.cStart]}" data-cal-start="${seg.span.startYmd}" data-cal-end="${seg.span.endYmd}" data-cal-multi="${seg.span.isMultiDay ? '1' : '0'}" title="${esc(tip)}">${leftHandle}${seg.startsBefore ? '<span class="w-cal-bar-cont">‹</span>' : ''}<span class="w-cal-bar-txt">${esc(t.title)}</span>${seg.endsAfter ? '<span class="w-cal-bar-cont">›</span>' : ''}${rightHandle}</button>`;
      }).join('');

      const usedLanes = placed.reduce((acc, s) => Math.max(acc, s.laneIdx + 1), 0);
      const laneH = Math.round(18 * (document.documentElement.dataset.fs === 'xl' ? 1.2 : (document.documentElement.dataset.fs === 'lg' ? 1.1 : 1))) + 2;
      const minH = Math.max(state.calCollapsedWeek ? 86 : 70, 29 + usedLanes * laneH + 9);
      return `
        <div class="w-cal-week" style="min-height:${minH}px">
          <div class="w-cal-week-bg">${cellsHtml}</div>
          <div class="w-cal-week-bars">${barsHtml}</div>
        </div>
      `;
    }).join('');

    gridEl.innerHTML = weeksHtml;

    const selDate = parseYMD(state.calSelectedYMD) || new Date();
    const selTasks = byDate.get(state.calSelectedYMD) || [];
    const isSelToday = state.calSelectedYMD === todayYMD;
    const isSelTom = state.calSelectedYMD === formatDateYMD(addDays(new Date(), 1));
    const relTag = isSelToday ? ' · 今天' : (isSelTom ? ' · 明天' : '');
    $('#wCalAgendaTitle').textContent = `${selDate.getMonth() + 1}月${selDate.getDate()}日 ${WEEKDAYS_CN[selDate.getDay()]}${relTag} (${selTasks.length})`;

    const agendaEl = $('#wCalAgendaList');
    if (selTasks.length === 0) {
      agendaEl.innerHTML = `<div class="w-empty" style="padding:20px 12px">当日暂无匹配任务，点击上方输入框或双击日期快速创建</div>`;
    } else {
      agendaEl.innerHTML = selTasks.map(t => renderRow(t, isDoneTask(t), { hideDueYMD: state.calSelectedYMD })).join('');
    }

    const cntBadge = $('#wSearchCount');
    if (cntBadge) {
      const hasQ = Boolean(String(state.searchQuery || '').trim());
      cntBadge.hidden = !hasQ;
      if (hasQ) cntBadge.textContent = `${monthCount} 项`;
    }
    renderFooterStatus(`${year}年${month + 1}月 · 共 ${monthCount} 项`);
  }

  function renderYmPopover() {
    const pop = $('#wYmPopover');
    if (!pop) return;
    const now = new Date();
    if (state.ymViewMode === 'year') {
      const startYr = Math.floor(state.ymYear / 12) * 12;
      const years = Array.from({ length: 12 }, (_, idx) => startYr + idx);
      pop.innerHTML = `
        <div class="w-dp-hd">
          <button type="button" class="w-dp-nav" data-ym-shift="-12" aria-label="上一组年份">‹</button>
          <button type="button" class="w-dp-title-btn" data-ym-toggle="1">${startYr} - ${startYr + 11}</button>
          <button type="button" class="w-dp-nav" data-ym-shift="12" aria-label="下一组年份">›</button>
        </div>
        <div class="w-ym-grid">
          ${years.map(y => `
            <button type="button" class="w-ym-cell ${y === state.calYear ? 'active' : ''} ${y === now.getFullYear() ? 'is-cur' : ''}" data-ym-pick-year="${y}">${y}年</button>
          `).join('')}
        </div>
      `;
    } else {
      pop.innerHTML = `
        <div class="w-dp-hd">
          <button type="button" class="w-dp-nav" data-ym-shift="-1" aria-label="上一年">‹</button>
          <button type="button" class="w-dp-title-btn" data-ym-toggle="1" title="点击快速选择年份">${state.ymYear}年 ▾</button>
          <button type="button" class="w-dp-nav" data-ym-shift="1" aria-label="下一年">›</button>
        </div>
        <div class="w-ym-grid">
          ${Array.from({ length: 12 }, (_, m) => `
            <button type="button" class="w-ym-cell ${state.ymYear === state.calYear && m === state.calMonth ? 'active' : ''} ${state.ymYear === now.getFullYear() && m === now.getMonth() ? 'is-cur' : ''}" data-ym-pick-month="${m}">${m + 1}月</button>
          `).join('')}
        </div>
        <div class="w-dp-foot">
          <button type="button" class="w-btn-ghost w-btn-sm" data-ym-today="1">回到本月</button>
        </div>
      `;
    }
  }

  function openDatePickerPopover(anchorEl, target, currentDue, ctxTaskId = '') {
    // Capture anchor coordinates BEFORE closePopovers() hides #wCtxMenu!
    const rawRect = anchorEl?.getBoundingClientRect?.();
    const rect = (rawRect && (rawRect.width > 0 || rawRect.height > 0))
      ? { left: rawRect.left, top: rawRect.top, bottom: rawRect.bottom, right: rawRect.right }
      : { left: Math.max(24, state.ctxClickX || 40), top: Math.max(48, state.ctxClickY || 100), bottom: Math.max(64, (state.ctxClickY || 100) + 16), right: Math.max(60, (state.ctxClickX || 40) + 40) };
    closePopovers();
    state.dpTarget = target;
    state.dpCtxTaskId = ctxTaskId;
    const info = parseDueInfo(currentDue);
    const ref = info ? info.date : new Date();
    state.dpYear = ref.getFullYear();
    state.dpMonth = ref.getMonth();
    state.dpSelectedYMD = info ? info.ymd : formatDateYMD(new Date());
    state.dpTime = info && info.hasTime ? `${pad2(ref.getHours())}:${pad2(ref.getMinutes())}` : '';
    renderDatePopover();

    const pop = $('#wDatePopover');
    pop.hidden = false;
    const pw = 266;
    const ph = pop.offsetHeight || 310;
    let left = Math.min(Math.max(10, rect.left), Math.max(10, window.innerWidth - pw - 10));
    let top = rect.bottom + 6;
    if (top + ph > window.innerHeight - 10) top = Math.max(10, rect.top - ph - 6);
    pop.style.left = `${Math.round(left)}px`;
    pop.style.top = `${Math.round(top)}px`;
  }

  function renderDatePopover() {
    const pop = $('#wDatePopover');
    if (!pop) return;
    const y = state.dpYear;
    const m = state.dpMonth;
    const first = new Date(y, m, 1);
    const startWd = (first.getDay() + 6) % 7;
    const gridStart = addDays(first, -startWd);
    const todayYMD = formatDateYMD(new Date());
    const daysHtml = [];
    for (let i = 0; i < 42; i++) {
      const d = addDays(gridStart, i);
      const ymd = formatDateYMD(d);
      const cls = [
        'w-dp-day',
        d.getMonth() !== m ? 'is-other' : '',
        ymd === todayYMD ? 'is-today' : '',
        ymd === state.dpSelectedYMD ? 'active' : '',
      ].filter(Boolean).join(' ');
      daysHtml.push(`<button type="button" class="${cls}" data-dp-ymd="${ymd}">${d.getDate()}</button>`);
    }
    pop.innerHTML = `
      <div class="w-dp-hd">
        <button type="button" class="w-dp-nav" data-dp-month="-1" aria-label="上个月">‹</button>
        <span style="font-size:13px;font-weight:600">${y}年${m + 1}月</span>
        <button type="button" class="w-dp-nav" data-dp-month="1" aria-label="下个月">›</button>
      </div>
      <div class="w-dp-weekdays"><span>一</span><span>二</span><span>三</span><span>四</span><span>五</span><span>六</span><span>日</span></div>
      <div class="w-dp-days">${daysHtml.join('')}</div>
      <div class="w-dp-time-row">
        <span class="w-dp-time-lbl">时间(可选)</span>
        <input type="text" class="w-dp-time-input" id="wDpTimeInput" placeholder="如 18:00，留空全天" value="${esc(state.dpTime)}" maxlength="5" />
      </div>
      <div class="w-dp-foot">
        <button type="button" class="w-btn-ghost w-btn-sm" data-dp-clear="1">清除</button>
        <div style="display:flex;gap:6px">
          <button type="button" class="w-btn-ghost w-btn-sm" data-dp-today="1">今天</button>
          <button type="button" class="w-btn-primary w-btn-sm" data-dp-ok="1">确定</button>
        </div>
      </div>
    `;
  }

  async function applyDatePickerValue(val) {
    const target = state.dpTarget;
    const ctxId = state.dpCtxTaskId;
    $('#wDatePopover').hidden = true;
    state.dpTarget = null;
    if (target === 'create') {
      state.quickCustomDue = val;
      if (!val) state.quickDuePreset = 'none';
      syncQuickDueUI();
    } else if (target === 'create-start') {
      state.quickCustomStart = val;
      state.quickStartPreset = val ? 'custom' : '';
      syncQuickStartUI();
    } else if (target === 'detail') {
      try {
        await saveDetailEdit({ due: val });
        showToast(val ? `已调整截止日期至 ${val}` : '已清除截止日期');
      } catch (err) {
        showToast('修改日期失败：' + (err?.message || err));
      }
    } else if (target === 'detail-start') {
      try {
        await saveDetailEdit({ startAt: val });
        showToast(val ? `已设置开始日期为 ${val}` : '已清除开始日期');
      } catch (err) {
        showToast('修改开始日期失败：' + (err?.message || err));
      }
    } else if (target === 'ctx' && ctxId) {
      try {
        await patchTaskSafely(ctxId, { due: val });
        showToast(val ? `已调整截止时间至 ${val}` : '已清除截止时间');
        await refreshState(false);
      } catch (err) {
        showToast('修改日期失败：' + (err?.message || err));
      }
    } else if (target === 'ctx-start' && ctxId) {
      try {
        const cleanStart = String(val || '').slice(0, 10);
        await patchTaskSafely(ctxId, { startAt: cleanStart });
        showToast(cleanStart ? `已设置开始日期为 ${cleanStart}` : '已恢复为单天任务');
        await refreshState(false);
      } catch (err) {
        showToast('修改开始日期失败：' + (err?.message || err));
      }
    }
  }

  // Lazy-fetch inline images (DingTalk mediaId & Markdown remote https:// images)
  function hydrateInlineImages(container, taskId) {
    if (!container || !taskId) return;
    container.querySelectorAll('[data-inline-img-url]').forEach(card => {
      const url = card.dataset.inlineImgUrl;
      if (!url) return;
      const key = `${taskId}:${url}`;
      const cached = state.inlineImgCache[key];
      if (cached) {
        applyInlineImgCardState(card, cached);
        return;
      }
      if (state.inlineImgPending.has(key)) return;
      state.inlineImgPending.add(key);
      callBackend('previewInlineImage', { taskId, url, thumb: true })
        .then(res => {
          const entry = {
            dataUrl: safeImgSrc(res?.dataUrl || ''),
            localPath: String(res?.localPath || ''),
            name: String(res?.name || ''),
            error: res?.dataUrl ? '' : '图片加载失败',
          };
          setBoundedCache(state.inlineImgCache, key, entry);
          document.querySelectorAll(`[data-inline-img-url="${CSS.escape(url)}"]`).forEach(el => applyInlineImgCardState(el, entry));
        })
        .catch(() => {
          const entry = { dataUrl: '', localPath: '', error: '无法预览，点击尝试系统打开' };
          setBoundedCache(state.inlineImgCache, key, entry);
          document.querySelectorAll(`[data-inline-img-url="${CSS.escape(url)}"]`).forEach(el => applyInlineImgCardState(el, entry));
        })
        .finally(() => {
          state.inlineImgPending.delete(key);
        });
    });
  }

  function applyInlineImgCardState(card, entry) {
    const img = card.querySelector('img.w-inline-img');
    const loading = card.querySelector('.w-inline-img-loading');
    if (entry.dataUrl && img) {
      img.src = entry.dataUrl;
      img.style.display = 'block';
      if (loading) loading.style.display = 'none';
    } else if (loading) {
      loading.textContent = entry.error || '无法加载图片';
    }
  }

  // Rich GFM Markdown Renderer with Embedded Images (DingTalk mediaId + ![alt](url)), Real Browser Links, & Openable Files!
  function buildInlineImgCardHtml(url, alt, taskId) {
    const key = `${taskId}:${url}`;
    const cached = state.inlineImgCache[key];
    const src = safeImgSrc(cached?.dataUrl || '');
    const errText = cached?.error || '正在提取图片…';
    const mediaIdAttr = url.startsWith('dingtalk-media://') ? url.slice('dingtalk-media://'.length) : '';
    return `<span class="w-inline-img-card" data-inline-img-url="${esc(url)}" data-img-alt="${esc(alt || '图片')}" data-img-task="${esc(taskId)}" data-img-media="${esc(mediaIdAttr)}" title="点击放大查看原图">
      <img class="w-inline-img" src="${esc(src)}" alt="${esc(alt || '图片')}" style="${src ? '' : 'display:none'}" />
      <span class="w-inline-img-loading" style="${src ? 'display:none' : ''}">${esc(errText)}</span>
      <span class="w-inline-img-cap"><span>${esc(alt || '图片')}</span><span>点击放大 ↗</span></span>
    </span>`;
  }

  function renderInlineMd(text, taskId = '') {
    const placeholders = [];
    const stash = html => {
      const idx = placeholders.length;
      placeholders.push(html);
      return `\u0000P${idx}\u0000`;
    };
    let s = String(text ?? '');

    // 1. Inline code first
    s = s.replace(/`([^`]+)`/g, (_, c) => stash(`<code>${esc(c)}</code>`));

    // 2. Standard Markdown embedded images ![alt](url)
    s = s.replace(/!\[([^\]]*)\]\((https?:\/\/[^\s)]+)\)/g, (_, alt, url) =>
      stash(buildInlineImgCardHtml(url, alt || '图片', taskId)),
    );

    // 3. DingTalk inline resource tokens: [图片消息](mediaId=@...) / [文件消息](fileId=...) / [视频消息](mediaId=...)
    s = s.replace(/\[([^\]]*)\]\(\s*(mediaId|fileId)\s*=\s*([^)\s]+)\s*\)/g, (_, rawLbl, idType, rawResId) => {
      const lbl = String(rawLbl || '').trim();
      const resId = String(rawResId || '').trim();
      if (!resId) return esc(lbl || '[附件]');
      const low = lbl.toLowerCase();
      const isImg = idType === 'mediaId' && (lbl.includes('图片') || low.includes('image') || /\.(png|jpe?g|gif|webp|bmp|svg|heic|avif)$/i.test(low));
      if (isImg) {
        return stash(buildInlineImgCardHtml(`dingtalk-media://${resId}`, lbl && lbl !== '图片消息' ? lbl : '钉钉图片', taskId));
      }
      const isVideo = lbl.includes('视频') || low.includes('video') || /\.(mp4|mov|mkv|avi|webm)$/i.test(low);
      const cleanLbl = (lbl && !/^\[(图片|视频|文件|语音)消息\]$/.test(lbl) && !/^(图片|视频|文件|语音)消息$/.test(lbl))
        ? lbl
        : (isVideo ? '钉钉视频 · 点击打开' : '钉钉文件 · 点击打开');
      const mediaRef = `dingtalk-file://${idType}:${resId}`;
      return stash(`<button type="button" class="w-md-file-pill" data-open-source-media="${esc(mediaRef)}" data-sm-task="${esc(taskId)}" title="下载并用系统默认应用打开">📎 <span>${esc(cleanLbl)}</span></button>`);
    });

    // 4. Plain DingTalk `[文件] name fileId: xxx` and `[图片|视频|语音] ... mediaId: xxx`
    s = s.replace(/\[(?:文件|附件)\][ \t]+([^\r\n\s](?:[^\r\n]{0,180}?[^\r\n\s])?)[ \t]+fileId[:：=][ \t]*([A-Za-z0-9@$_=+/\-.]+)/g, (_, fname, fid) => {
      const id = String(fid).replace(/[.,;。，；)\]]+$/, '');
      return stash(`<button type="button" class="w-md-file-pill" data-open-source-media="dingtalk-file://fileId:${esc(id)}" data-sm-task="${esc(taskId)}" title="用系统默认应用打开">📎 <span>${esc(fname)}</span></button>`);
    });
    s = s.replace(/\[(图片|视频|语音)(?:消息)?\][ \t]*(?:([^\r\n\s](?:[^\r\n]{0,120}?[^\r\n\s])?)[ \t]+)?mediaId[:：=][ \t]*([A-Za-z0-9@$_=+/\-.]+)/g, (_, kind, extra, midRaw) => {
      const mid = String(midRaw).replace(/[.,;。，；)\]]+$/, '');
      if (kind === '图片') {
        return stash(buildInlineImgCardHtml(`dingtalk-media://${mid}`, extra || '钉钉图片', taskId));
      }
      return stash(`<button type="button" class="w-md-file-pill" data-open-source-media="dingtalk-file://mediaId:${esc(mid)}" data-sm-task="${esc(taskId)}" title="用系统默认应用打开">📎 <span>${esc(extra || `钉钉${kind} · 点击打开`)}</span></button>`);
    });

    // 5. Local file Markdown links [label](file:///...)
    s = s.replace(/\[([^\]]{1,240})\]\((file:\/\/\/[^\s)]+)\)/g, (_, lbl, href) => {
      const localPath = decodeURIComponent(href.replace(/^file:\/\/\//i, '')).replace(/\//g, '\\');
      return stash(`<button type="button" class="w-md-file-pill" data-open-local-file="${esc(localPath)}" data-lf-task="${esc(taskId)}" title="打开本地文件：${esc(localPath)}">📄 <span>${esc(lbl)}</span></button>`);
    });

    // 6. External Markdown links [label](https://...) -> opens in real browser!
    s = s.replace(/\[([^\]]+)\]\((https?:\/\/[^\s)]+)\)/g, (_, lbl, url) =>
      stash(`<a class="w-md-link" data-open-url="${esc(url)}" title="在浏览器打开：${esc(url)}">${esc(lbl)}</a>`),
    );

    s = esc(s);

    // 7. Auto-link bare URLs -> opens in real browser!
    s = s.replace(/(https?:\/\/[^\s<>"'`)\]]+)/g, url =>
      `<a class="w-md-link" data-open-url="${url}" title="在浏览器打开">${url}</a>`,
    );

    s = s.replace(/~~([^~]+)~~/g, '<del>$1</del>');
    s = s.replace(/\*\*([^*]+)\*\*/g, '<strong>$1</strong>');
    s = s.replace(/__([^_]+)__/g, '<strong>$1</strong>');
    s = s.replace(/\*([^*\n]+)\*/g, '<em>$1</em>');
    return s.replace(/\u0000P(\d+)\u0000/g, (_, idx) => placeholders[Number(idx)] || '');
  }

  function isMdTableSep(line) {
    return /^\s*\|?(\s*:?-{3,}:?\s*\|)+\s*:?-{3,}:?\s*\|?\s*$/.test(line || '');
  }

  function splitMdTableRow(line) {
    return line.trim().replace(/^\|/, '').replace(/\|$/, '').split('|').map(c => c.trim());
  }

  const INTERNAL_DT_ANCHOR_LINE_RE = /^[ \t]*dingtalk:[A-Za-z0-9+/=_-]+(?::[A-Za-z0-9+/=_-]+)+[ \t]*$/gm;

  function extractInternalDingTalkAnchors(text) {
    const matches = String(text || '').replace(/\r\n/g, '\n').match(INTERNAL_DT_ANCHOR_LINE_RE);
    return matches ? matches.map(s => s.trim()).join('\n') : '';
  }

  function stripInternalDingTalkAnchors(text) {
    return String(text || '')
      .replace(/\r\n/g, '\n')
      .replace(INTERNAL_DT_ANCHOR_LINE_RE, '')
      .replace(/\n{3,}/g, '\n\n')
      .trim();
  }

  function renderMarkdownRich(md, taskId = '') {
    // Strip internal DingTalk anchor tokens (kept in DB only) & normalize multi-line [图片消息]\n(mediaId=...)
    const raw = stripInternalDingTalkAnchors(md)
      .replace(/\[([^\]]*)\]\s*\n\s*\(\s*((?:mediaId|fileId)\s*=\s*[^)\s]+)\s*\)/g, '[$1]($2)')
      .trim();
    if (!raw) return '';
    const lines = raw.split('\n');
    const out = [];
    let i = 0;

    while (i < lines.length) {
      const ln = lines[i];
      const trim = ln.trim();
      if (!trim) { i++; continue; }

      const fence = trim.match(/^(`{3,})(.*)$/);
      if (fence) {
        const lang = fence[2].trim();
        const closeRe = new RegExp(`^\`{${fence[1].length},}\\s*$`);
        const buf = [];
        i++;
        while (i < lines.length && !closeRe.test(lines[i].trim())) { buf.push(lines[i]); i++; }
        if (i < lines.length) i++;
        const codeTxt = buf.join('\n');
        out.push(`<div class="w-md-code-wrap"><div class="w-md-code-hd"><span>${esc(lang || 'code')}</span><button type="button" class="w-md-copy-btn" data-copy-code="${esc(codeTxt)}">复制</button></div><pre><code>${esc(codeTxt)}</code></pre></div>`);
        continue;
      }

      if (/^([-*_])\1{2,}$/.test(trim)) { out.push('<hr />'); i++; continue; }

      const hm = trim.match(/^(#{1,6})\s+(.+)$/);
      if (hm) {
        const lvl = hm[1].length;
        out.push(`<h${lvl}>${renderInlineMd(hm[2], taskId)}</h${lvl}>`);
        i++;
        continue;
      }

      if (trim.startsWith('>')) {
        const bq = [];
        while (i < lines.length && lines[i].trim().startsWith('>')) {
          bq.push(lines[i].trim().replace(/^>\s?/, ''));
          i++;
        }
        out.push(`<blockquote>${bq.map(x => renderInlineMd(x, taskId)).join('<br />')}</blockquote>`);
        continue;
      }

      if (trim.includes('|') && i + 1 < lines.length && isMdTableSep(lines[i + 1])) {
        const headers = splitMdTableRow(ln);
        i += 2;
        const rows = [];
        while (i < lines.length && lines[i].trim().includes('|') && lines[i].trim() !== '') {
          rows.push(splitMdTableRow(lines[i]));
          i++;
        }
        out.push(`<div class="w-md-table-wrap"><table class="w-md-table"><thead><tr>${headers.map(h => `<th>${renderInlineMd(h, taskId)}</th>`).join('')}</tr></thead><tbody>${rows.map(r => `<tr>${headers.map((_, ci) => `<td>${renderInlineMd(r[ci] || '', taskId)}</td>`).join('')}</tr>`).join('')}</tbody></table></div>`);
        continue;
      }

      if (/^[-*+•]\s+/.test(trim)) {
        const items = [];
        let hasCheck = false;
        while (i < lines.length && /^[-*+•]\s+/.test(lines[i].trim())) {
          const m = lines[i].trim().match(/^[-*+•]\s+(?:\[([ xX])\]\s+)?(.+)$/);
          if (m) {
            if (m[1] !== undefined) hasCheck = true;
            const prefix = m[1] !== undefined ? (m[1].toLowerCase() === 'x' ? '☑ ' : '☐ ') : '';
            items.push(`<li>${prefix}${renderInlineMd(m[2], taskId)}</li>`);
          }
          i++;
        }
        out.push(`<ul class="${hasCheck ? 'w-md-checklist' : ''}">${items.join('')}</ul>`);
        continue;
      }

      if (/^\d+\.\s+/.test(trim)) {
        const items = [];
        while (i < lines.length && /^\d+\.\s+/.test(lines[i].trim())) {
          items.push(`<li>${renderInlineMd(lines[i].trim().replace(/^\d+\.\s+/, ''), taskId)}</li>`);
          i++;
        }
        out.push(`<ol>${items.join('')}</ol>`);
        continue;
      }

      const para = [trim];
      i++;
      while (i < lines.length) {
        const nt = lines[i].trim();
        if (!nt || /^(#{1,6}\s|>|```|[-*+•]\s|\d+\.\s|([-*_])\2{2,}$)/.test(nt) || (nt.includes('|') && i + 1 < lines.length && isMdTableSep(lines[i + 1]))) break;
        para.push(nt);
        i++;
      }
      out.push(`<p>${para.map(x => renderInlineMd(x, taskId)).join('<br />')}</p>`);
    }
    return `<div class="w-md">${out.join('')}</div>`;
  }

  // Main Window: open/toggle task in the independent Companion Detail Window (ZERO jitter on widgetWin!)
  async function openTaskInCompanion(taskId) {
    if (!taskId) return;
    if (state.selectedTaskId === taskId) {
      state.selectedTaskId = '';
      renderMainContent();
      await callBackend('closeDesktopWidgetDetail').catch(() => {});
      return;
    }
    state.selectedTaskId = taskId;
    renderMainContent();
    await callBackend('openDesktopWidgetDetail', {
      taskId,
      drawerWidth: clampDrawerWidth(state.config.drawerWidth),
    }).catch(() => {});
  }

  // Detail Window: load full task + prefetch attachment & sourceMedia previews
  async function loadDetailTask(taskId, side = 'right', animate = true) {
    if (!taskId) return;
    const isSwitch = state.selectedTaskId === taskId;
    state.selectedTaskId = taskId;
    state.detailSide = side === 'left' ? 'left' : 'right';
    const isSilentReload = !animate && isSwitch && state.detailTask?.id === taskId;
    if (!isSilentReload) {
      state.detailEditingDesc = false;
      state.detailEditPreview = false;
      state.detailLoading = true;
    }
    const pane = $('#wDetailPane');

    if (animate && !isSwitch && pane) {
      const enterCls = state.detailSide === 'left' ? 'is-entering-left' : 'is-entering-right';
      pane.classList.add(enterCls);
      requestAnimationFrame(() => {
        requestAnimationFrame(() => pane.classList.remove(enterCls));
      });
    }

    if (!isSilentReload) renderDetailPane();
    try {
      const res = await callBackend('getTaskDetail', { taskId });
      if (state.selectedTaskId !== taskId) return;
      if (res?.task) {
        state.detailTask = res.task;
        prefetchDetailMedia(res.task);
      }
    } catch (_) {
      // Keep existing state
    } finally {
      if (state.selectedTaskId === taskId) {
        state.detailLoading = false;
        renderDetailPane();
      }
    }
  }

  function prefetchDetailMedia(task) {
    if (!task?.id) return;
    const taskId = task.id;
    const atts = Array.isArray(task.attachments) ? task.attachments : [];
    for (const att of atts) {
      if (att?.id && /^image\//i.test(att.mimeType || '')) {
        const key = `${taskId}:${att.id}`;
        if (!state.attPreviewCache[key] && !state.attPreviewPending.has(key)) {
          state.attPreviewPending.add(key);
          callBackend('readAttachmentPreview', { taskId, attachmentId: att.id })
            .then(pr => {
              if (pr?.dataUrl) {
                setBoundedCache(state.attPreviewCache, key, pr.dataUrl, 10);
                if (state.selectedTaskId === taskId) renderDetailPane();
              }
            })
            .catch(() => {})
            .finally(() => state.attPreviewPending.delete(key));
        }
      }
    }
    const sms = Array.isArray(task.sourceMedia) ? task.sourceMedia : [];
    for (const sm of sms) {
      if (!sm?.id) continue;
      const isImg = sm.kind === 'image' || /^image\//i.test(sm.mimeType || '') || /\.(png|jpe?g|gif|webp|bmp|svg|heic|avif)$/i.test(sm.name || '');
      if (!isImg) continue;
      const key = `${taskId}:${sm.id}`;
      if (!state.sourceMediaCache[key] && !state.sourceMediaPending.has(key)) {
        state.sourceMediaPending.add(key);
        callBackend('previewSourceMedia', { taskId, mediaId: sm.id, thumb: true })
          .then(res => {
            setBoundedCache(state.sourceMediaCache, key, {
              dataUrl: safeImgSrc(res?.dataUrl || ''),
              localPath: String(res?.localPath || sm.localPath || ''),
              error: res?.dataUrl ? '' : '预览不可用',
            });
            if (state.selectedTaskId === taskId) renderDetailPane();
          })
          .catch(() => {
            setBoundedCache(state.sourceMediaCache, key, { dataUrl: '', localPath: sm.localPath || '', error: '点击系统打开' });
          })
          .finally(() => state.sourceMediaPending.delete(key));
      }
    }
  }

  function renderDetailPane() {
    if (!IS_DETAIL_WINDOW) return;
    const pane = $('#wDetailPane');
    if (pane) pane.hidden = false;
    const t = state.detailTask;
    if (!t) {
      $('#wDetailBadges').innerHTML = '';
      $('#wDetailBody').innerHTML = `<div class="w-empty">${state.detailLoading ? '正在加载任务详情…' : '选择一条任务查看详情'}</div>`;
      $('#wDetailFoot').innerHTML = '';
      return;
    }

    const done = isDoneTask(t);
    const info = parseDueInfo(t.due);
    const startInfo = parseDueInfo(t.startAt || t.start);
    const todayYMD = formatDateYMD(new Date());
    const tomYMD = formatDateYMD(addDays(new Date(), 1));
    const currentDueYMD = info ? info.ymd : '';
    const currentStartYMD = startInfo ? startInfo.ymd : '';

    $('#wDetailBadges').innerHTML = `
      ${statusBadgeHtml(t.st, true)}
      <span class="w-src-badge">${esc(sourceLabelText(t))}</span>
    `;

    const tags = Array.isArray(t.tags) ? t.tags.filter(Boolean) : [];
    const descRaw = stripInternalDingTalkAnchors(t.description || '');
    const summaryRaw = stripInternalDingTalkAnchors(t.summary || t.latestProgress || '');
    const atts = Array.isArray(t.attachments) ? t.attachments : [];
    const sourceMedia = Array.isArray(t.sourceMedia) ? t.sourceMedia : [];

    let descBlock = '';
    if (state.detailEditingDesc) {
      descBlock = `
        <div class="w-detail-editor-card" id="wDetailEditorCard">
          <div class="w-de-toolbar">
            <div class="w-md-tabs">
              <button type="button" class="w-md-tab ${!state.detailEditPreview ? 'active' : ''}" data-de-tab="edit">编辑</button>
              <button type="button" class="w-md-tab ${state.detailEditPreview ? 'active' : ''}" data-de-tab="preview">预览</button>
            </div>
            <div class="w-de-tools"${state.detailEditPreview ? ' hidden' : ''}>
              <button type="button" class="w-de-tool-btn" data-md-ins="h2" title="插入二级标题">H</button>
              <button type="button" class="w-de-tool-btn" data-md-ins="bold" title="加粗"><b>B</b></button>
              <button type="button" class="w-de-tool-btn" data-md-ins="code" title="代码块">&lt;/&gt;</button>
              <button type="button" class="w-de-tool-btn" data-md-ins="check" title="待办清单">☑</button>
              <button type="button" class="w-de-tool-btn" id="wDetailAddAttachBtn" title="附加图片或本地文件">📎</button>
            </div>
          </div>
          ${state.detailEditPreview
            ? `<div class="w-detail-edit-preview" id="wDetailEditPreview">${state.detailDraftDesc.trim() ? renderMarkdownRich(state.detailDraftDesc, t.id) : '<span class="w-detail-desc-empty">暂无预览内容</span>'}</div>`
            : `<textarea class="w-detail-desc-editor" id="wDetailDescInput" spellcheck="false" placeholder="支持 Markdown 语法，可直接 Ctrl+V 粘贴截图/文件，Ctrl+Enter 保存…">${esc(state.detailDraftDesc)}</textarea>`}
          <div class="w-de-foot">
            <span class="w-de-hint" title="支持 Ctrl+V 粘贴图片或文件，Ctrl+Enter 快捷保存">Ctrl+V 贴图 · Ctrl+Enter 保存</span>
            <div class="w-detail-edit-acts">
              <button type="button" class="w-btn-ghost w-btn-sm" id="wDetailDescCancel">取消</button>
              <button type="button" class="w-btn-primary w-btn-sm" id="wDetailDescSave">保存</button>
            </div>
          </div>
        </div>
      `;
    } else if (state.detailLoading && !descRaw) {
      descBlock = `<div class="w-detail-desc-box"><span class="w-detail-desc-empty">正在加载任务描述…</span></div>`;
    } else if (descRaw) {
      descBlock = `<div class="w-detail-desc-box" id="wDetailDescRendered">${renderMarkdownRich(descRaw, t.id)}</div>`;
    } else {
      descBlock = `<div class="w-detail-desc-box"><span class="w-detail-desc-empty">暂无任务描述，点击右上角「编辑」可补充 Markdown 说明与图片</span></div>`;
    }

    // Attachments & SourceMedia section (all clickable to zoom image or open file!)
    const mediaCards = [];
    for (const sm of sourceMedia) {
      if (!sm?.id) continue;
      const isImg = sm.kind === 'image' || /^image\//i.test(sm.mimeType || '') || /\.(png|jpe?g|gif|webp|bmp|svg|heic|avif)$/i.test(sm.name || '');
      const cached = state.sourceMediaCache[`${t.id}:${sm.id}`];
      if (isImg && cached?.dataUrl) {
        mediaCards.push(`
          <div class="w-detail-att-img-wrap" data-lb-src="${esc(cached.dataUrl)}" data-lb-title="${esc(sm.name || '图片')}" data-lb-task="${esc(t.id)}" data-lb-media="${esc(sm.id)}" data-lb-path="${esc(cached.localPath || '')}" title="点击放大查看">
            <img class="w-detail-att-img" src="${esc(cached.dataUrl)}" alt="${esc(sm.name || '图片')}" />
          </div>
        `);
      } else {
        mediaCards.push(`
          <button type="button" class="w-attach-chip" data-open-source-media="${esc(sm.id)}" data-sm-task="${esc(t.id)}" title="点击用系统默认应用打开">
            <span>${isImg ? '🖼' : '📎'}</span>
            <div class="w-attach-meta">
              <span class="w-attach-name">${esc(sm.name || (isImg ? '远端图片' : '远端附件'))}</span>
              <span class="w-attach-size">${esc(formatBytes(sm.size) || '点击打开')}</span>
            </div>
          </button>
        `);
      }
    }
    for (const att of atts) {
      if (!att?.id) continue;
      const isImg = /^image\//i.test(att.mimeType || '');
      const imgUrl = state.attPreviewCache[`${t.id}:${att.id}`];
      if (isImg && imgUrl) {
        mediaCards.push(`
          <div class="w-detail-att-img-wrap" data-lb-src="${esc(imgUrl)}" data-lb-title="${esc(att.name || '图片')}" data-lb-task="${esc(t.id)}" data-lb-path="${esc(att.storedPath || '')}" title="点击放大查看">
            <img class="w-detail-att-img" src="${esc(imgUrl)}" alt="${esc(att.name || '图片')}" />
          </div>
        `);
      } else {
        mediaCards.push(`
          <button type="button" class="w-attach-chip" data-open-local-file="${esc(att.storedPath || '')}" data-lf-task="${esc(t.id)}" title="点击直接打开文件">
            <span>📄</span>
            <div class="w-attach-meta">
              <span class="w-attach-name">${esc(att.name || '本地附件')}</span>
              <span class="w-attach-size">${esc(formatBytes(att.size) || '点击打开')}</span>
            </div>
          </button>
        `);
      }
    }

    const mediaSectionHtml = mediaCards.length > 0 ? `
      <div>
        <div class="w-detail-sec-hd">
          <span class="w-detail-sec-lbl">图片与文件附件 (${mediaCards.length})</span>
          <button type="button" class="w-detail-edit-btn" id="wDetailQuickAttachBtn">+ 添加</button>
        </div>
        <div class="w-detail-atts">${mediaCards.join('')}</div>
      </div>
    ` : '';

    $('#wDetailBody').innerHTML = `
      <div class="w-detail-title ${done ? 'is-done' : ''}">${esc(t.title)}</div>

      <div class="w-detail-meta-card">
        <div class="w-detail-meta-row">
          <span class="w-detail-meta-lbl">截止</span>
          <div class="w-chip-group">
            <button type="button" class="w-chip ${currentDueYMD === todayYMD ? 'active' : ''}" data-detail-due="${todayYMD}">今天</button>
            <button type="button" class="w-chip ${currentDueYMD === tomYMD ? 'active' : ''}" data-detail-due="${tomYMD}">明天</button>
            <button type="button" class="w-chip ${currentDueYMD && currentDueYMD !== todayYMD && currentDueYMD !== tomYMD ? 'active' : ''}" id="wDetailDatePickBtn">
              ${currentDueYMD && currentDueYMD !== todayYMD && currentDueYMD !== tomYMD ? esc(info.label) : '选日期'}
            </button>
            ${t.due ? '<button type="button" class="w-chip" data-detail-due="">清除</button>' : ''}
          </div>
        </div>
        <div class="w-detail-meta-row">
          <span class="w-detail-meta-lbl">开始</span>
          <div class="w-chip-group">
            <button type="button" class="w-chip ${!currentStartYMD ? 'active' : ''}" data-detail-start="">单天</button>
            <button type="button" class="w-chip ${currentStartYMD === todayYMD ? 'active' : ''}" data-detail-start="${todayYMD}">今天</button>
            <button type="button" class="w-chip ${currentStartYMD && currentStartYMD !== todayYMD ? 'active' : ''}" id="wDetailStartPickBtn">
              ${currentStartYMD && currentStartYMD !== todayYMD ? esc(startInfo.label) : '选开始日'}
            </button>
          </div>
        </div>
        <div class="w-detail-meta-row">
          <span class="w-detail-meta-lbl">优先级</span>
          <div class="w-prio-pills">
            ${[
              { p: 0, lbl: '无' },
              { p: 1, lbl: '低' },
              { p: 3, lbl: '中' },
              { p: 5, lbl: '高' },
            ].map(item => `
              <button type="button" class="w-prio-pill p${item.p} ${Number(t.priority || 0) === item.p ? 'active' : ''}" data-detail-prio="${item.p}">
                <i class="w-pdot"></i><span>${item.lbl}</span>
              </button>
            `).join('')}
          </div>
        </div>
        ${tags.length > 0 ? `
          <div class="w-detail-meta-row">
            <span class="w-detail-meta-lbl">标签</span>
            <div class="w-detail-tags">${tags.map(tag => `<span class="w-tag-chip">${esc(tag)}</span>`).join('')}</div>
          </div>
        ` : ''}
        ${t.sourceUrl ? `
          <div class="w-detail-meta-row">
            <span class="w-detail-meta-lbl">链接</span>
            <button type="button" class="w-source-link-btn" data-open-url="${esc(t.sourceUrl)}" title="${esc(t.sourceUrl)}">
              <span>在浏览器打开原链接 ↗</span>
            </button>
          </div>
        ` : ''}
      </div>

      <div>
        <div class="w-detail-sec-hd">
          <span class="w-detail-sec-lbl">任务描述</span>
          ${!state.detailEditingDesc ? '<button type="button" class="w-detail-edit-btn" id="wDetailEditDescBtn">编辑</button>' : ''}
        </div>
        ${descBlock}
      </div>

      ${mediaSectionHtml}

      ${summaryRaw ? `
        <div>
          <div class="w-detail-sec-hd"><span class="w-detail-sec-lbl">AI 进展摘要</span></div>
          <div class="w-detail-summary-card">${renderMarkdownRich(summaryRaw, t.id)}</div>
        </div>
      ` : ''}
    `;

    const canDispatch = !done && t.st === 'inbox' && state.defaultStationId;
    $('#wDetailFoot').innerHTML = `
      <button type="button" class="w-btn-ghost" id="wDetailToggleDone">${done ? '恢复未完成' : '标记已完成'}</button>
      <div class="w-detail-foot-r">
        ${canDispatch ? '<button type="button" class="w-btn-ai" id="wDetailDispatch">派给 AI</button>' : ''}
        <button type="button" class="w-btn-primary" id="wDetailJumpBtn">主窗口打开 ↗</button>
      </div>
    `;

    // Hydrate embedded DingTalk / Markdown images cleanly!
    hydrateInlineImages($('#wDetailBody'), t.id);

    const renderKey = `${t.id}:${state.detailEditingDesc ? 1 : 0}:${state.detailEditPreview ? 1 : 0}`;
    if (renderKey !== state.lastDetailRenderKey) {
      state.lastDetailRenderKey = renderKey;
      const bodyEl = $('#wDetailBody');
      if (bodyEl) {
        bodyEl.classList.remove('is-switching');
        void bodyEl.offsetWidth;
        bodyEl.classList.add('is-switching');
      }
    }
  }

  function applyLbTransform() {
    const img = $('#wLbImg');
    if (!img) return;
    img.classList.toggle('is-actual', Boolean(state.lbActual));
    img.style.transform = `translate3d(${state.lbTx.toFixed(1)}px, ${state.lbTy.toFixed(1)}px, 0) scale(${state.lbScale.toFixed(3)}) rotate(${state.lbRot}deg)`;
    const pctEl = $('#wLbZoomPct');
    if (pctEl) pctEl.textContent = `${Math.round(state.lbScale * 100)}%`;
    $('#wLbFit')?.classList.toggle('active', !state.lbActual && Math.abs(state.lbScale - 1) < 0.02);
    $('#wLbActual')?.classList.toggle('active', Boolean(state.lbActual));
  }

  function lbResetView() {
    state.lbScale = 1;
    state.lbRot = 0;
    state.lbTx = 0;
    state.lbTy = 0;
    state.lbActual = false;
    applyLbTransform();
  }

  function lbZoomBy(factor) {
    state.lbScale = Math.max(0.25, Math.min(5, state.lbScale * factor));
    applyLbTransform();
  }

  function lbRotateBy(deg) {
    state.lbRot += deg;
    applyLbTransform();
  }

  function showLightboxAt(idx) {
    const list = state.lbImages;
    if (!list.length) return;
    const safeIdx = ((idx % list.length) + list.length) % list.length;
    state.lbIndex = safeIdx;
    const meta = list[safeIdx];
    state.lbMeta = meta;

    $('#wLbTitle').textContent = meta.title || '图片预览';
    const dimsEl = $('#wLbDims');
    if (dimsEl) { dimsEl.textContent = ''; dimsEl.hidden = true; }
    const cntEl = $('#wLbCounter');
    if (cntEl) {
      cntEl.textContent = `${safeIdx + 1} / ${list.length}`;
      cntEl.hidden = list.length <= 1;
    }
    const prevBtn = $('#wLbPrev');
    const nextBtn = $('#wLbNext');
    if (prevBtn) prevBtn.hidden = list.length <= 1;
    if (nextBtn) nextBtn.hidden = list.length <= 1;

    const sysBtn = $('#wLbOpenSys');
    if (sysBtn) sysBtn.hidden = !(meta.localPath || (meta.taskId && meta.mediaId));

    const img = $('#wLbImg');
    img.onload = () => {
      if (dimsEl && img.naturalWidth > 0) {
        dimsEl.textContent = `${img.naturalWidth} × ${img.naturalHeight} px`;
        dimsEl.hidden = false;
      }
    };
    img.src = safeImgSrc(meta.src) || '';
    lbResetView();
    $('#wLightbox').hidden = false;

    // Auto-upgrade to full-resolution image in background if this is a DingTalk/inline/sourceMedia preview
    const hdBadge = $('#wLbHdLoading');
    const reqToken = `${safeIdx}:${meta.url || meta.mediaId || meta.src}`;
    img.dataset.hdToken = reqToken;
    if (meta.taskId && meta.url) {
      if (hdBadge) hdBadge.hidden = false;
      callBackend('previewInlineImage', { taskId: meta.taskId, url: meta.url, thumb: false })
        .then(res => {
          if (hdBadge) hdBadge.hidden = true;
          if (res?.dataUrl && img.dataset.hdToken === reqToken) {
            const safe = safeImgSrc(res.dataUrl);
            if (safe) {
              img.src = safe;
              meta.src = safe;
            }
            if (res.localPath) {
              meta.localPath = res.localPath;
              if (sysBtn) sysBtn.hidden = false;
            }
          }
        })
        .catch(() => { if (hdBadge) hdBadge.hidden = true; });
    } else if (meta.taskId && meta.mediaId && !meta.localPath) {
      if (hdBadge) hdBadge.hidden = false;
      callBackend('previewSourceMedia', { taskId: meta.taskId, mediaId: meta.mediaId, thumb: false })
        .then(res => {
          if (hdBadge) hdBadge.hidden = true;
          if (res?.dataUrl && img.dataset.hdToken === reqToken) {
            const safe = safeImgSrc(res.dataUrl);
            if (safe) {
              img.src = safe;
              meta.src = safe;
            }
            if (res.localPath) {
              meta.localPath = res.localPath;
              if (sysBtn) sysBtn.hidden = false;
            }
          }
        })
        .catch(() => { if (hdBadge) hdBadge.hidden = true; });
    } else if (hdBadge) {
      hdBadge.hidden = true;
    }
  }

  function collectDetailGalleryImages(clickedEl) {
    const body = $('#wDetailBody');
    if (!body) return { images: [], index: 0 };
    const nodes = [...body.querySelectorAll('[data-inline-img-url], [data-lb-src]')];
    const images = [];
    let activeIdx = 0;
    for (const el of nodes) {
      let item = null;
      if (el.hasAttribute('data-inline-img-url')) {
        const url = el.dataset.inlineImgUrl;
        const taskId = el.dataset.imgTask || state.selectedTaskId;
        const mediaId = el.dataset.imgMedia || '';
        const alt = el.dataset.imgAlt || '图片';
        const cached = state.inlineImgCache[`${taskId}:${url}`];
        if (cached?.dataUrl) {
          item = {
            title: alt,
            src: cached.dataUrl,
            url,
            taskId,
            mediaId: mediaId ? `dingtalk-file://mediaId:${mediaId}` : '',
            localPath: cached.localPath || '',
          };
        }
      } else if (el.hasAttribute('data-lb-src')) {
        const src = el.dataset.lbSrc;
        if (src) {
          item = {
            title: el.dataset.lbTitle || '图片预览',
            src,
            taskId: el.dataset.lbTask || state.selectedTaskId,
            mediaId: el.dataset.lbMedia || '',
            localPath: el.dataset.lbPath || '',
          };
        }
      }
      if (item) {
        if (el === clickedEl) activeIdx = images.length;
        images.push(item);
      }
    }
    return { images, index: activeIdx };
  }

  function openLightbox(meta, galleryImages, galleryIndex) {
    const images = Array.isArray(galleryImages) && galleryImages.length > 0 ? galleryImages : (meta?.src ? [meta] : []);
    const index = Number.isFinite(galleryIndex) ? galleryIndex : 0;
    if (!images.length) return;
    if (!IS_LIGHTBOX_WINDOW) {
      // Open in dedicated generous full-size viewer window (星舵图片预览)!
      callBackend('openDesktopWidgetLightbox', {
        images,
        index,
        colorMode: document.documentElement.dataset.mode || 'dark',
      }).catch(() => {
        // Fallback: open inline inside current window if backend unavailable
        state.lbImages = images;
        showLightboxAt(index);
      });
      return;
    }
    state.lbImages = images;
    showLightboxAt(index);
  }

  function clearLightboxMediaState() {
    state.lbMeta = null;
    state.lbImages = [];
    state.lbIndex = 0;
    const img = $('#wLbImg');
    if (img) {
      delete img.dataset.hdToken;
      img.onload = null;
      img.removeAttribute('src');
    }
    if ($('#wLbHdLoading')) $('#wLbHdLoading').hidden = true;
    $('#wLightbox').hidden = true;
  }

  function closeLightbox() {
    clearLightboxMediaState();
    if (IS_LIGHTBOX_WINDOW) {
      callBackend('closeDesktopWidgetLightbox').catch(() => {});
    }
  }

  async function saveDetailEdit(patch) {
    const t = state.detailTask;
    if (!t) return;
    const req = {
      taskId: t.id,
      title: patch.title !== undefined ? patch.title : t.title,
      description: patch.description !== undefined ? patch.description : (t.description || ''),
      extraNotes: patch.extraNotes !== undefined ? patch.extraNotes : (t.extraNotes || ''),
      startAt: patch.startAt !== undefined ? patch.startAt : (t.startAt || t.start || ''),
      due: patch.due !== undefined ? patch.due : (t.due || ''),
      priority: patch.priority !== undefined ? patch.priority : Number(t.priority || 0),
      tags: Array.isArray(t.tags) ? t.tags : undefined,
      lean: true,
    };
    const res = await callBackend('editTask', req);
    if (res?.task) state.detailTask = res.task;
    else state.detailTask = { ...t, ...req };
    renderDetailPane();
  }

  async function attachFilesToDetailTask(fileList) {
    const t = state.detailTask;
    if (!t?.id) return;
    const files = Array.from(fileList || []);
    if (!files.length) return;
    let added = 0;
    for (const file of files) {
      if (file.size > 20 * 1024 * 1024) {
        showToast(`文件超过 20MB：${file.name}`);
        continue;
      }
      const dataUrl = await new Promise((resolve, reject) => {
        const fr = new FileReader();
        fr.onload = () => resolve(String(fr.result || ''));
        fr.onerror = () => reject(new Error('读取失败'));
        fr.readAsDataURL(file);
      }).catch(() => '');
      if (!dataUrl) continue;
      const comma = dataUrl.indexOf(',');
      const dataBase64 = comma >= 0 ? dataUrl.slice(comma + 1) : dataUrl;
      const mimeType = file.type || 'application/octet-stream';
      const isImg = /^image\//i.test(mimeType);
      const ext = isImg ? (mimeType.split('/')[1] || 'png').replace(/[^a-z0-9]/gi, '') : '';
      const name = file.name && file.name !== 'image.png' ? file.name : `paste_${Date.now()}.${ext || 'png'}`;
      try {
        await callBackend('attachBytes', {
          taskId: t.id,
          name,
          mimeType,
          dataBase64,
          deliverNow: false,
        });
        added++;
      } catch (err) {
        showToast('上传附件失败：' + (err?.message || err));
      }
    }
    if (added > 0) {
      showToast(`已附加 ${added} 个文件`);
      await loadDetailTask(t.id, state.detailSide, false);
    }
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
    if (IS_DETAIL_WINDOW && !spin && state.lastSyncAt) {
      const ttlMs = state.defaultStationId ? 30000 : 10000;
      if (Date.now() - state.lastSyncAt.getTime() < ttlMs) {
        if (state.selectedTaskId && !state.detailEditingDesc) {
          await loadDetailTask(state.selectedTaskId, state.detailSide, false);
        }
        return;
      }
    }
    const syncBtn = $('#wSyncBtn');
    if (spin && syncBtn) syncBtn.classList.add('is-spinning');
    try {
      const res = await callBackend('getDesktopWidgetState');
      if (res) {
        if (res.config) {
          state.config = {
            ...state.config,
            ...res.config,
            view: normalizeTimeView(res.config.view),
            statusFilter: normalizeStatusFilter(res.config.statusFilter),
            mode: normalizeMode(res.config.mode),
            fontSize: normalizeFontSize(res.config.fontSize || state.config.fontSize),
            themeMode: normalizeThemeMode(res.config.themeMode || state.config.themeMode),
            drawerWidth: clampDrawerWidth(res.config.drawerWidth || state.config.drawerWidth),
          };
        }
        if (res.colorMode) state.colorMode = res.colorMode;
        if (typeof res.didaEnabled === 'boolean') state.didaEnabled = res.didaEnabled;
        if (!IS_DETAIL_WINDOW && Array.isArray(res.tasks)) state.tasks = res.tasks;
        state.defaultStationId = String(res.defaultStationId || '');
        state.lastSyncAt = new Date();
      }
      applyConfigUI();
      if (IS_DETAIL_WINDOW) {
        if (state.selectedTaskId && !state.detailEditingDesc) {
          await loadDetailTask(state.selectedTaskId, state.detailSide, false);
        }
      } else if (!IS_CREATE_WINDOW && !IS_LIGHTBOX_WINDOW) {
        if (state.calDragging) {
          state.pendingRefreshAfterDrag = true;
        } else {
          renderMainContent();
        }
      }
    } catch (err) {
      if (spin) showToast('刷新失败：' + (err?.message || err));
    } finally {
      if (spin && syncBtn) setTimeout(() => syncBtn.classList.remove('is-spinning'), 320);
    }
  }

  function scheduleRefresh() {
    clearTimeout(state.refreshTimer);
    state.refreshTimer = setTimeout(() => refreshState(false), 180);
  }

  function closePopovers() {
    $('#wViewMenu').hidden = true;
    $('#wMoreMenu').hidden = true;
    $('#wCtxMenu').hidden = true;
    $('#wYmPopover').hidden = true;
    $('#wDatePopover').hidden = true;
    state.ctxTaskId = '';
    state.ctxDeleteArmedId = '';
    state.ctxMeta = null;
    state.dpTarget = null;
    $('#wViewBtn')?.setAttribute('aria-expanded', 'false');
    $('#wCalMonthBtn')?.setAttribute('aria-expanded', 'false');
  }

  // Floating Create Task Modal
  function renderCreateMdMode() {
    const mode = state.createMdMode;
    document.querySelectorAll('#wCreateMdTabs .w-md-tab').forEach(btn => {
      btn.classList.toggle('active', btn.dataset.mdMode === mode);
    });
    const editPane = $('#wCreateEditPane');
    const prevPane = $('#wCreatePreviewPane');
    editPane.hidden = mode === 'preview';
    prevPane.hidden = mode === 'edit';
    if (mode !== 'edit') {
      const md = $('#wQuickDesc').value;
      prevPane.innerHTML = md.trim()
        ? renderMarkdownRich(md, '')
        : '<span class="w-detail-desc-empty">Markdown 预览区（输入标题、列表、代码块或表格实时渲染）</span>';
    }
  }

  function renderCreateAttachments() {
    const list = $('#wCreateAttachList');
    if (!list) return;
    if (state.stagedAttachments.length === 0) {
      list.hidden = true;
      list.innerHTML = '';
      return;
    }
    list.hidden = false;
    list.innerHTML = state.stagedAttachments.map(att => `
      <div class="w-attach-chip">
        ${att.previewUrl ? `<img class="w-attach-thumb" src="${att.previewUrl}" alt="" />` : ''}
        <div class="w-attach-meta">
          <span class="w-attach-name" title="${esc(att.name)}">${esc(att.name)}</span>
          <span class="w-attach-size">${esc(formatBytes(att.size))}</span>
        </div>
        <button type="button" class="w-attach-rm" data-rm-attach="${esc(att.id)}" title="移除">×</button>
      </div>
    `).join('');
  }

  async function addFilesToCreateModal(fileList) {
    const files = Array.from(fileList || []);
    if (!files.length) return;
    let added = 0;
    for (const file of files) {
      if (state.stagedAttachments.length >= 20) {
        showToast('单次最多附加 20 个图片或文件');
        break;
      }
      if (file.size > 20 * 1024 * 1024) {
        showToast(`文件过大（超过 20MB）：${file.name}`);
        continue;
      }
      const dataUrl = await new Promise((resolve, reject) => {
        const fr = new FileReader();
        fr.onload = () => resolve(String(fr.result || ''));
        fr.onerror = () => reject(new Error('读取失败'));
        fr.readAsDataURL(file);
      }).catch(() => '');
      if (!dataUrl) continue;
      const comma = dataUrl.indexOf(',');
      const dataBase64 = comma >= 0 ? dataUrl.slice(comma + 1) : dataUrl;
      const mimeType = file.type || 'application/octet-stream';
      const isImg = /^image\//i.test(mimeType);
      const ext = isImg ? (mimeType.split('/')[1] || 'png').replace(/[^a-z0-9]/gi, '') : '';
      const name = file.name && file.name !== 'image.png'
        ? file.name
        : `paste_${Date.now()}_${state.stagedAttachments.length + 1}.${ext || 'png'}`;
      state.stagedAttachments.push({
        id: `att_${Date.now()}_${Math.random().toString(36).slice(2, 7)}`,
        name,
        mimeType,
        size: file.size || 0,
        dataBase64,
        previewUrl: isImg ? dataUrl : '',
      });
      added++;
    }
    if (added > 0) {
      renderCreateAttachments();
      showToast(`已附加 ${added} 个文件`);
    }
  }

  function applyCreateFormPresets(presetDateYMD = '', presetStartYMD = '') {
    const todayYMD = formatDateYMD(new Date());
    const tomYMD = formatDateYMD(addDays(new Date(), 1));
    const afterYMD = formatDateYMD(addDays(new Date(), 2));
    if (presetDateYMD) {
      if (presetDateYMD === todayYMD) { state.quickDuePreset = 'today'; state.quickCustomDue = ''; }
      else if (presetDateYMD === tomYMD) { state.quickDuePreset = 'tomorrow'; state.quickCustomDue = ''; }
      else if (presetDateYMD === afterYMD) { state.quickDuePreset = 'dayAfter'; state.quickCustomDue = ''; }
      else { state.quickCustomDue = presetDateYMD; }
    }
    if (presetStartYMD) {
      if (presetStartYMD === todayYMD) { state.quickStartPreset = 'today'; state.quickCustomStart = ''; }
      else if (presetStartYMD === tomYMD) { state.quickStartPreset = 'tomorrow'; state.quickCustomStart = ''; }
      else { state.quickStartPreset = 'custom'; state.quickCustomStart = presetStartYMD; }
    }
    syncQuickDueUI();
    syncQuickStartUI();
    syncQuickPrioUI();
    renderCreateMdMode();
    renderCreateAttachments();
  }

  function resetCreateForm() {
    if ($('#wQuickTitle')) $('#wQuickTitle').value = '';
    if ($('#wQuickDesc')) $('#wQuickDesc').value = '';
    if ($('#wQuickStatus')) {
      $('#wQuickStatus').hidden = true;
      $('#wQuickStatus').textContent = '';
    }
    state.quickCustomDue = '';
    state.quickDuePreset = 'today';
    state.quickStartPreset = '';
    state.quickCustomStart = '';
    state.quickPriority = 0;
    state.stagedAttachments = [];
    renderCreateAttachments();
    syncQuickDueUI();
    syncQuickStartUI();
    syncQuickPrioUI();
    renderCreateMdMode();
  }

  function openCreateModal(presetDateYMD = '', presetStartYMD = '') {
    closePopovers();
    if (!IS_CREATE_WINDOW) {
      // Open centered, draggable, 8-edge resizable dedicated window (星舵新建任务)!
      callBackend('openDesktopWidgetCreate', {
        presetDue: presetDateYMD || '',
        presetStart: presetStartYMD || '',
        colorMode: resolveEffectiveColorMode(),
        fontSize: normalizeFontSize(state.config.fontSize),
        themeMode: normalizeThemeMode(state.config.themeMode),
        opacity: Math.max(55, Math.min(100, Number(state.config.opacity) || 90)),
      }).catch(() => {
        // Fallback: open inline modal if native create window unavailable
        state.createOpen = true;
        state.createExpanded = false;
        state.createMdMode = 'edit';
        $('#wCreateModal').classList.remove('is-expanded');
        $('#wCreateBackdrop').hidden = false;
        applyCreateFormPresets(presetDateYMD, presetStartYMD);
        setTimeout(() => $('#wQuickTitle')?.focus(), 20);
      });
      return;
    }
    state.createOpen = true;
    state.createMdMode = 'edit';
    $('#wCreateBackdrop').hidden = false;
    applyCreateFormPresets(presetDateYMD, presetStartYMD);
    setTimeout(() => $('#wQuickTitle')?.focus(), 25);
  }

  async function closeCreateModal(clearDraft = false) {
    $('#wDatePopover').hidden = true;
    if (clearDraft) resetCreateForm();
    if (IS_CREATE_WINDOW) {
      state.createOpen = false;
      await callBackend('closeDesktopWidgetCreate').catch(() => {});
      return;
    }
    if (!state.createOpen) return;
    const wasExpanded = state.createExpanded;
    state.createOpen = false;
    state.createExpanded = false;
    $('#wCreateModal').classList.remove('is-expanded');
    $('#wCreateBackdrop').hidden = true;
    if (wasExpanded) {
      await callBackend('setDesktopWidgetLayout', { modalExpanded: false }).catch(() => {});
    }
  }

  async function toggleCreateModalExpanded() {
    if (IS_CREATE_WINDOW) {
      try {
        const res = await callBackend('toggleDesktopWidgetCreateMax');
        state.createExpanded = Boolean(res?.maximized);
      } catch (_) {
        state.createExpanded = !state.createExpanded;
      }
      if (state.createExpanded && state.createMdMode === 'edit') {
        state.createMdMode = 'split';
        renderCreateMdMode();
      } else if (!state.createExpanded && state.createMdMode === 'split') {
        state.createMdMode = 'edit';
        renderCreateMdMode();
      }
      const svg = $('#wCreateExpandSvg');
      if (svg) {
        svg.innerHTML = state.createExpanded
          ? '<polyline points="4 14 10 14 10 20"/><polyline points="20 10 14 10 14 4"/><line x1="14" y1="10" x2="21" y2="3"/><line x1="3" y1="21" x2="10" y2="14"/>'
          : '<polyline points="15 3 21 3 21 9"/><polyline points="9 21 3 21 3 15"/><line x1="21" y1="3" x2="14" y2="10"/><line x1="3" y1="21" x2="10" y2="14"/>';
      }
      return;
    }
    state.createExpanded = !state.createExpanded;
    $('#wCreateModal').classList.toggle('is-expanded', state.createExpanded);
    if (state.createExpanded && state.createMdMode === 'edit') {
      state.createMdMode = 'split';
      renderCreateMdMode();
    } else if (!state.createExpanded && state.createMdMode === 'split') {
      state.createMdMode = 'edit';
      renderCreateMdMode();
    }
    const svg = $('#wCreateExpandSvg');
    if (svg) {
      svg.innerHTML = state.createExpanded
        ? '<polyline points="4 14 10 14 10 20"/><polyline points="20 10 14 10 14 4"/><line x1="14" y1="10" x2="21" y2="3"/><line x1="3" y1="21" x2="10" y2="14"/>'
        : '<polyline points="15 3 21 3 21 9"/><polyline points="9 21 3 21 3 15"/><line x1="21" y1="3" x2="14" y2="10"/><line x1="3" y1="21" x2="10" y2="14"/>';
    }
    await callBackend('setDesktopWidgetLayout', { modalExpanded: state.createExpanded }).catch(() => {});
  }

  function resolveBaseDue(rawTitle, preset) {
    const now = new Date();
    if (/后天/.test(rawTitle) || preset === 'dayAfter') return formatDateYMD(addDays(now, 2));
    if (/明天|明日/.test(rawTitle) || preset === 'tomorrow') return formatDateYMD(addDays(now, 1));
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
      const timeMatch = title.match(/(今天|今日|明天|明日|后天)?\s*(\d{1,2}):(\d{2})/);
      if (timeMatch) {
        const hh = Number(timeMatch[2]);
        const mm = Number(timeMatch[3]);
        if (hh >= 0 && hh <= 23 && mm >= 0 && mm <= 59) {
          let baseDay = formatDateYMD(new Date());
          if (timeMatch[1]) {
            if (/后/.test(timeMatch[1])) baseDay = formatDateYMD(addDays(new Date(), 2));
            else if (/明/.test(timeMatch[1])) baseDay = formatDateYMD(addDays(new Date(), 1));
          } else if (state.quickDuePreset === 'tomorrow') baseDay = formatDateYMD(addDays(new Date(), 1));
          else if (state.quickDuePreset === 'dayAfter') baseDay = formatDateYMD(addDays(new Date(), 2));
          due = `${baseDay} ${pad2(hh)}:${pad2(mm)}`;
          if (stripTokens) title = title.replace(timeMatch[0], ' ').replace(/\s+/g, ' ').trim();
        }
      } else {
        due = resolveBaseDue(title, state.quickDuePreset);
        if (stripTokens && /^(今天|今日|明天|明日|后天)\s+/.test(title)) {
          title = title.replace(/^(今天|今日|明天|明日|后天)\s+/, '').trim();
        }
      }
    }
    return { title: title || rawTitle.trim(), prio, due };
  }

  function syncQuickPrioUI() {
    document.querySelectorAll('#wPrioGroup [data-prio]').forEach(b => {
      b.classList.toggle('active', Number(b.dataset.prio) === Number(state.quickPriority));
    });
  }

  function formatCompactDueChip(raw) {
    const text = String(raw || '').trim();
    if (!text) return '';
    const thisYearPrefix = `${new Date().getFullYear()}-`;
    return text.startsWith(thisYearPrefix) ? text.slice(thisYearPrefix.length) : text;
  }

  function resolveQuickStartValue() {
    if (state.quickCustomStart) return state.quickCustomStart;
    if (state.quickStartPreset === 'today') return formatDateYMD(new Date());
    if (state.quickStartPreset === 'tomorrow') return formatDateYMD(addDays(new Date(), 1));
    return '';
  }

  function syncQuickStartUI() {
    const hasCustom = Boolean(state.quickCustomStart);
    document.querySelectorAll('#wStartChips .w-chip[data-start]').forEach(b => {
      b.classList.toggle('active', !hasCustom && b.dataset.start === state.quickStartPreset);
    });
    const chip = $('#wCustomStartChip');
    if (chip) {
      chip.hidden = !hasCustom;
      chip.textContent = hasCustom ? `${formatCompactDueChip(state.quickCustomStart)} ×` : '';
      chip.title = hasCustom ? `自定义开始：${state.quickCustomStart}（点击清除）` : '';
    }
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
    if (!raw || state.aiParsing) { titleEl.focus(); return; }
    const preParsed = localSmartParse(titleEl.value.trim(), { stripTokens: false });
    const hadExplicitDateInRaw = /(今天|今日|明天|明日|后天|\d{4}[-/]\d{1,2}[-/]\d{1,2}|\d{1,2}:\d{2})/.test(raw);
    state.aiParsing = true;
    const btn = $('#wAiParseBtn');
    btn.disabled = true;
    const statusEl = $('#wQuickStatus');
    statusEl.hidden = false;
    statusEl.textContent = 'AI 正在分析标题、时间与优先级…';
    try {
      const draft = await callBackend('parseQuickCapture', {
        rawText: raw,
        hasImage: state.stagedAttachments.some(a => Boolean(a.previewUrl)),
      });
      if (draft) {
        if (draft.title) titleEl.value = draft.title;
        if (draft.description) { descEl.value = draft.description; renderCreateMdMode(); }
        if (Number(draft.priority) > 0) { state.quickPriority = Number(draft.priority); syncQuickPrioUI(); }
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
    if ((!raw && state.stagedAttachments.length === 0) || state.saving) return;
    state.saving = true;
    $('#wQuickSave').disabled = true;
    $('#wQuickSaveDispatch').disabled = true;
    const prevIds = new Set(state.tasks.map(t => t.id));
    try {
      const parsed = localSmartParse(raw);
      const startAt = resolveQuickStartValue();
      const attachments = state.stagedAttachments.map(a => ({ name: a.name, mimeType: a.mimeType, dataBase64: a.dataBase64 }));
      const res = await callBackend('createLocalTask', {
        title: parsed.title,
        description: descEl.value.trim(),
        startAt,
        due: parsed.due,
        priority: parsed.prio,
        targetSource: 'local',
        attachments,
      });
      const allReturned = Array.isArray(res?.tasks) ? res.tasks : (Array.isArray(res?.snapshot?.tasks) ? res.snapshot.tasks : []);
      const createdTask = res?.task
        || allReturned.find(x => !prevIds.has(x.id) && x.title === parsed.title)
        || allReturned.find(x => !prevIds.has(x.id))
        || null;

      await closeCreateModal(true);

      const finalTitle = parsed.title || createdTask?.title || '附件任务';
      if (dispatchAfter) {
        if (!state.defaultStationId) showToast(`已添加「${finalTitle}」，但暂无在线 AI 工位可派发`);
        else if (createdTask?.id) {
          await dispatchTaskToDefault(createdTask.id);
          showToast(`已创建并派给 AI：「${finalTitle}」`);
        } else showToast(`已添加「${finalTitle}」，请在主界面派发`);
      } else {
        showToast(`已添加：「${finalTitle}」`);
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

  async function updateConfig(patch, skipRender = false) {
    const prevMode = normalizeMode(state.config.mode);
    state.config = { ...state.config, ...patch };
    applyConfigUI();
    const nextMode = normalizeMode(state.config.mode);
    if (!skipRender) {
      renderMainContent();
      if (nextMode !== prevMode) triggerSmoothViewFade(nextMode);
    }
    try {
      const res = await callBackend('updateDesktopWidgetConfig', patch);
      if (res?.config) {
        state.config = {
          ...state.config,
          ...res.config,
          view: normalizeTimeView(res.config.view),
          statusFilter: normalizeStatusFilter(res.config.statusFilter),
          mode: normalizeMode(res.config.mode),
          drawerWidth: clampDrawerWidth(res.config.drawerWidth || state.config.drawerWidth),
        };
        applyConfigUI();
      }
    } catch (err) {
      showToast('保存设置失败：' + (err?.message || err));
    }
  }

  // ── StarHelm-Matched Confetti & Emerald Completion Celebration ──
  let _activeWidgetConfettiCleanup = null;
  function spawnWidgetConfetti(cx, cy) {
    if (window.matchMedia?.('(prefers-reduced-motion: reduce)')?.matches) return;
    if (typeof _activeWidgetConfettiCleanup === 'function') {
      try { _activeWidgetConfettiCleanup(); } catch {}
      _activeWidgetConfettiCleanup = null;
    }
    const vw = window.innerWidth || 440;
    const vh = window.innerHeight || 660;
    const ox = Number.isFinite(cx) ? cx : vw * 0.5;
    const oy = Number.isFinite(cy) ? cy : vh * 0.45;
    const dpr = Math.min(1.5, window.devicePixelRatio || 1);
    const canvas = document.createElement('canvas');
    canvas.className = 'w-confetti-canvas';
    canvas.setAttribute('aria-hidden', 'true');
    canvas.width = Math.round(vw * dpr);
    canvas.height = Math.round(vh * dpr);
    canvas.style.width = `${vw}px`;
    canvas.style.height = `${vh}px`;
    document.body.appendChild(canvas);
    const ctx = canvas.getContext('2d');
    if (!ctx) { canvas.remove(); return; }
    ctx.scale(dpr, dpr);

    const palette = ['#34d399', '#60a5fa', '#fbbf24', '#f472b6', '#a78bfa', '#f8fafc', '#2dd4bf'];
    const parts = [];
    const count = 56;
    for (let i = 0; i < count; i++) {
      const spread = (Math.PI * 1.45) * (Math.random() - 0.5) - Math.PI / 2;
      const speed = 220 + Math.random() * 380;
      const kind = i % 5 === 0 ? 'star' : (i % 3 === 0 ? 'dot' : 'ribbon');
      parts.push({
        x: ox + (Math.random() - 0.5) * 32,
        y: oy + (Math.random() - 0.5) * 14,
        vx: Math.cos(spread) * speed,
        vy: Math.sin(spread) * speed - (50 + Math.random() * 120),
        size: kind === 'dot' ? (2.8 + Math.random() * 2.2) : (5 + Math.random() * 4),
        ratio: 0.45 + Math.random() * 0.4,
        color: palette[i % palette.length],
        rot: Math.random() * Math.PI * 2,
        vrot: (Math.random() - 0.5) * 11,
        tilt: Math.random() * Math.PI * 2,
        vtilt: 5 + Math.random() * 7,
        drag: 0.98 + Math.random() * 0.01,
        grav: 620 + Math.random() * 240,
        life: 0,
        maxLife: 0.95 + Math.random() * 0.45,
        kind,
      });
    }

    let lastTs = performance.now();
    let rafId = 0;
    let guardTimer = 0;
    const onHiddenAbort = () => cleanup();
    const cleanup = () => {
      if (rafId) cancelAnimationFrame(rafId);
      if (guardTimer) clearTimeout(guardTimer);
      rafId = 0;
      guardTimer = 0;
      window.removeEventListener('blur', onHiddenAbort);
      document.removeEventListener('visibilitychange', onHiddenAbort);
      canvas.width = 0;
      canvas.height = 0;
      if (canvas.isConnected) canvas.remove();
      if (_activeWidgetConfettiCleanup === cleanup) _activeWidgetConfettiCleanup = null;
    };
    _activeWidgetConfettiCleanup = cleanup;
    window.addEventListener('blur', onHiddenAbort, { once: true });
    document.addEventListener('visibilitychange', onHiddenAbort, { once: true });

    const step = now => {
      if (document.hidden) { cleanup(); return; }
      const dt = Math.min(0.04, Math.max(0.008, (now - lastTs) / 1000));
      lastTs = now;
      ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
      ctx.clearRect(0, 0, vw, vh);
      let alive = 0;
      for (let i = 0; i < parts.length; i++) {
        const p = parts[i];
        p.life += dt;
        if (p.life >= p.maxLife) continue;
        alive++;
        const dragStep = Math.pow(p.drag, dt * 60);
        p.vx *= dragStep;
        p.vy = p.vy * dragStep + p.grav * dt;
        p.x += p.vx * dt + Math.sin(p.tilt) * 24 * dt;
        p.y += p.vy * dt;
        p.rot += p.vrot * dt;
        p.tilt += p.vtilt * dt;

        const prog = p.life / p.maxLife;
        const alpha = prog < 0.12 ? (prog / 0.12) : Math.max(0, 1 - Math.pow((prog - 0.55) / 0.45, 2));
        ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
        ctx.globalAlpha = Math.min(1, alpha);
        ctx.translate(p.x, p.y);
        ctx.rotate(p.rot);
        ctx.fillStyle = p.color;
        if (p.kind === 'dot') {
          ctx.beginPath();
          ctx.arc(0, 0, p.size * 0.55, 0, Math.PI * 2);
          ctx.fill();
        } else if (p.kind === 'star') {
          const r = p.size * 0.65;
          ctx.beginPath();
          ctx.moveTo(0, -r);
          ctx.quadraticCurveTo(0, 0, r, 0);
          ctx.quadraticCurveTo(0, 0, 0, r);
          ctx.quadraticCurveTo(0, 0, -r, 0);
          ctx.quadraticCurveTo(0, 0, 0, -r);
          ctx.fill();
        } else {
          const w = p.size;
          const h = Math.max(2, p.size * p.ratio * Math.abs(Math.cos(p.tilt)));
          ctx.fillRect(-w / 2, -h / 2, w, h);
        }
      }
      ctx.globalAlpha = 1;
      if (alive > 0 && canvas.isConnected) rafId = requestAnimationFrame(step);
      else cleanup();
    };
    rafId = requestAnimationFrame(step);
    guardTimer = setTimeout(cleanup, 1700);
  }

  let _activeWidgetRippleCleanup = null;
  function triggerWidgetCompletionRipple(cx, cy) {
    if (window.matchMedia?.('(prefers-reduced-motion: reduce)')?.matches) return;
    if (typeof _activeWidgetRippleCleanup === 'function') {
      try { _activeWidgetRippleCleanup(); } catch {}
      _activeWidgetRippleCleanup = null;
    }
    const x = Number.isFinite(cx) ? cx : (window.innerWidth || 440) * 0.5;
    const y = Number.isFinite(cy) ? cy : (window.innerHeight || 660) * 0.45;
    const layer = document.createElement('div');
    layer.className = 'w-done-ripple-layer';
    layer.setAttribute('aria-hidden', 'true');
    layer.innerHTML = `
      <span class="w-done-ripple-flash" style="left:${x}px;top:${y}px"></span>
      <span class="w-done-ripple-ring r1" style="left:${x}px;top:${y}px;--ripple-scale:3.6"></span>
      <span class="w-done-ripple-ring r2" style="left:${x}px;top:${y}px;--ripple-scale:4.4"></span>
    `;
    document.body.appendChild(layer);
    const tmr = setTimeout(cleanupRipple, 820);
    function cleanupRipple() {
      clearTimeout(tmr);
      if (layer.isConnected) layer.remove();
      if (_activeWidgetRippleCleanup === cleanupRipple) _activeWidgetRippleCleanup = null;
    }
    _activeWidgetRippleCleanup = cleanupRipple;
  }

  function playWidgetCompletionCelebration(originX, originY, cbEl) {
    if (cbEl) {
      const r = cbEl.getBoundingClientRect();
      if (!Number.isFinite(originX)) originX = r.left + r.width / 2;
      if (!Number.isFinite(originY)) originY = r.top + r.height / 2;
      cbEl.classList.add('is-popping');
      cbEl.innerHTML = '<svg width="10" height="10" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="3" stroke-linecap="round" stroke-linejoin="round"><path d="M20 6 9 17l-5-5"/></svg>';
      cbEl.closest('.w-row')?.classList.add('is-completing');
    }
    triggerWidgetCompletionRipple(originX, originY);
    spawnWidgetConfetti(originX, originY);
  }

  function showContextMenuAt(html, clientX, clientY, meta = {}) {
    closePopovers();
    state.ctxMeta = meta;
    state.ctxTaskId = meta.taskId || '';
    state.ctxDeleteArmedId = '';
    state.ctxClickX = clientX;
    state.ctxClickY = clientY;
    const menu = $('#wCtxMenu');
    menu.innerHTML = html;
    menu.hidden = false;
    const mw = Math.max(204, menu.offsetWidth || 204);
    const mh = menu.offsetHeight || 260;
    const x = Math.min(Math.max(8, clientX), Math.max(8, window.innerWidth - mw - 8));
    const y = Math.min(Math.max(8, clientY), Math.max(8, window.innerHeight - mh - 8));
    menu.style.left = `${x}px`;
    menu.style.top = `${y}px`;
  }

  function openTaskContextMenu(task, clientX, clientY) {
    const isDone = isDoneTask(task);
    const isShelved = task.st === 'shelved';
    const span = getTaskDateSpan(task);
    const todayYMD = formatDateYMD(new Date());
    const tomYMD = formatDateYMD(addDays(new Date(), 1));
    const nextWeekYMD = formatDateYMD(addDays(new Date(), 7));
    const html = `
      <div class="w-ctx-hd" title="${esc(task.title)}">${esc(task.title)}</div>
      <div class="w-ctx-prio-row">
        <span class="w-menu-lbl" style="margin:0">优先级</span>
        <div class="w-ctx-prio-dots">
          ${[0, 1, 3, 5].map(p => `<button type="button" class="w-prio-dot p${p} ${Number(task.priority || 0) === p ? 'active' : ''}" data-ctx-prio="${p}" title="优先级 ${p}"></button>`).join('')}
        </div>
      </div>
      <div class="w-menu-div"></div>
      <div class="w-ctx-date-bar">
        <button type="button" class="w-ctx-date-chip" data-ctx-due="${todayYMD}" title="设为今天">今天</button>
        <button type="button" class="w-ctx-date-chip" data-ctx-due="${tomYMD}" title="顺延到明天">明天</button>
        <button type="button" class="w-ctx-date-chip" data-ctx-due="${nextWeekYMD}" title="顺延到下周">下周</button>
        <button type="button" class="w-ctx-date-chip" data-ctx-act="pick-date" title="指定截止日期">选日</button>
        ${task.due ? '<button type="button" class="w-ctx-date-chip is-clear" data-ctx-due="" title="清除截止时间">×</button>' : ''}
      </div>
      <button type="button" class="w-menu-item" data-ctx-act="pick-start"><span>${span?.isMultiDay ? '调整跨天开始日…' : '设为跨多天（选开始日）…'}</span></button>
      ${span?.isMultiDay ? '<button type="button" class="w-menu-item" data-ctx-start=""><span>恢复为单天任务</span></button>' : ''}
      <div class="w-menu-div"></div>
      <button type="button" class="w-menu-item" data-ctx-act="detail"><span>展开详情描述</span></button>
      <button type="button" class="w-menu-item" data-ctx-act="pin"><span>${task.pinned ? '取消置顶' : '置顶任务'}</span></button>
      ${!isDone && task.st === 'inbox' && state.defaultStationId ? '<button type="button" class="w-menu-item" data-ctx-act="dispatch"><span>派给 AI 执行</span></button>' : ''}
      <button type="button" class="w-menu-item" data-ctx-act="toggle"><span>${isDone ? '恢复为未完成' : '标记已完成'}</span></button>
      <button type="button" class="w-menu-item" data-ctx-act="shelve"><span>${isShelved ? '取消搁置' : '搁置任务'}</span></button>
      <button type="button" class="w-menu-item" data-ctx-act="archive"><span>归档任务</span></button>
      <div class="w-menu-div"></div>
      <button type="button" class="w-menu-item" data-ctx-act="copy-title"><span>复制任务标题</span></button>
      <button type="button" class="w-menu-item" data-ctx-act="open"><span>在星舵主界面打开</span></button>
      <div class="w-menu-div"></div>
      <button type="button" class="w-menu-item is-danger" data-ctx-act="delete"><span>删除任务</span></button>
    `;
    showContextMenuAt(html, clientX, clientY, { kind: 'task', taskId: task.id });
  }

  function openCalendarCellContextMenu(ymd, clientX, clientY) {
    const d = parseYMD(ymd) || new Date();
    const todayYMD = formatDateYMD(new Date());
    const dateLbl = `${d.getMonth() + 1}月${d.getDate()}日 ${WEEKDAYS_CN[d.getDay()]}${ymd === todayYMD ? ' · 今天' : ''}`;
    const html = `
      <div class="w-ctx-hd">${esc(dateLbl)}</div>
      <button type="button" class="w-menu-item" data-ctx-act="cal-new"><span>新建任务到 ${d.getMonth() + 1}月${d.getDate()}日</span></button>
      <button type="button" class="w-menu-item" data-ctx-act="cal-select"><span>查看当日任务</span></button>
      ${ymd !== todayYMD ? '<button type="button" class="w-menu-item" data-ctx-act="cal-today"><span>回到今天</span></button>' : ''}
      <div class="w-menu-div"></div>
      <button type="button" class="w-menu-item" data-ctx-act="cal-toggle-collapse"><span>${state.calCollapsedWeek ? '展开完整月历' : '收起为单周条'}</span></button>
      <button type="button" class="w-menu-item" data-ctx-act="switch-mode" data-next-mode="list"><span>切换到清单视图</span></button>
      <button type="button" class="w-menu-item" data-ctx-act="sync-now"><span>立即同步刷新</span></button>
    `;
    showContextMenuAt(html, clientX, clientY, { kind: 'cal-cell', ymd });
  }

  function openSurfaceContextMenu(clientX, clientY) {
    const isCal = normalizeMode(state.config.mode) === 'calendar';
    const html = `
      <div class="w-ctx-hd">星舵桌面待办</div>
      <button type="button" class="w-menu-item" data-ctx-act="new-task"><span>新建任务</span><span class="w-menu-kbd">Ctrl+N</span></button>
      <button type="button" class="w-menu-item" data-ctx-act="toggle-search"><span>${state.searchOpen ? '关闭搜索' : '搜索任务'}</span><span class="w-menu-kbd">Ctrl+F</span></button>
      <div class="w-menu-div"></div>
      <button type="button" class="w-menu-item" data-ctx-act="switch-mode" data-next-mode="${isCal ? 'list' : 'calendar'}"><span>${isCal ? '切换到清单视图' : '切换到日历视图'}</span></button>
      <button type="button" class="w-menu-item" data-ctx-act="toggle-done-group"><span>${state.config.showCompleted ? '隐藏已完成分组' : '显示已完成分组'}</span></button>
      <button type="button" class="w-menu-item" data-ctx-act="toggle-lock"><span>${state.config.locked ? '解锁窗口位置' : '锁定窗口位置'}</span></button>
      <div class="w-menu-div"></div>
      <button type="button" class="w-menu-item" data-ctx-act="sync-now"><span>立即同步刷新</span></button>
      <button type="button" class="w-menu-item" data-ctx-act="open-main-home"><span>打开星舵主界面</span></button>
    `;
    showContextMenuAt(html, clientX, clientY, { kind: 'surface' });
  }

  function openDetailContextMenu(e) {
    const t = state.detailTask;
    const selText = String(window.getSelection?.()?.toString() || '').trim();
    const linkEl = e.target.closest('a.w-md-link, [data-open-url]');
    const linkUrl = linkEl ? (linkEl.getAttribute('href') || linkEl.dataset.openUrl || '') : '';
    const imgEl = e.target.closest('[data-inline-img-url], [data-lb-src]');
    const isDone = t ? isDoneTask(t) : false;
    const canDispatch = t && !isDone && t.st === 'inbox' && state.defaultStationId;
    const extra = [];
    if (selText) extra.push(`<button type="button" class="w-menu-item" data-ctx-act="copy-selection"><span>复制选中文本</span></button>`);
    if (linkUrl) {
      extra.push(`<button type="button" class="w-menu-item" data-ctx-act="open-link"><span>在浏览器打开链接</span></button>`);
      extra.push(`<button type="button" class="w-menu-item" data-ctx-act="copy-link"><span>复制链接地址</span></button>`);
    }
    if (imgEl) extra.push(`<button type="button" class="w-menu-item" data-ctx-act="detail-view-img"><span>查看大图</span></button>`);
    const html = `
      <div class="w-ctx-hd">${esc(t ? t.title : '任务详情')}</div>
      ${extra.length ? extra.join('') + '<div class="w-menu-div"></div>' : ''}
      ${t ? `
        <button type="button" class="w-menu-item" data-ctx-act="detail-edit"><span>${state.detailEditingDesc ? '退出描述编辑' : '编辑任务描述'}</span></button>
        <button type="button" class="w-menu-item" data-ctx-act="detail-attach"><span>添加图片/文件附件…</span></button>
        <div class="w-menu-div"></div>
        <button type="button" class="w-menu-item" data-ctx-act="detail-toggle"><span>${isDone ? '恢复为未完成' : '标记已完成'}</span></button>
        ${canDispatch ? '<button type="button" class="w-menu-item" data-ctx-act="detail-dispatch"><span>派给 AI 执行</span></button>' : ''}
        <button type="button" class="w-menu-item" data-ctx-act="copy-title"><span>复制任务标题</span></button>
        <button type="button" class="w-menu-item" data-ctx-act="copy-desc"><span>复制任务描述</span></button>
        <button type="button" class="w-menu-item" data-ctx-act="open"><span>在星舵主界面打开</span></button>
        <div class="w-menu-div"></div>
        <button type="button" class="w-menu-item is-danger" data-ctx-act="delete"><span>删除任务</span></button>
      ` : ''}
      <button type="button" class="w-menu-item" data-ctx-act="detail-close"><span>关闭详情窗口</span><span class="w-menu-kbd">Esc</span></button>
    `;
    showContextMenuAt(html, e.clientX, e.clientY, { kind: 'detail', taskId: t?.id || '', selectedText: selText, linkUrl, imgEl });
  }

  function openCreateContextMenu(clientX, clientY) {
    const html = `
      <div class="w-ctx-hd">新建任务</div>
      <button type="button" class="w-menu-item" data-ctx-act="create-ai"><span>AI 智能补全</span></button>
      <div class="w-menu-div"></div>
      <button type="button" class="w-menu-item ${state.createMdMode === 'edit' ? 'active' : ''}" data-ctx-act="create-md" data-md="edit"><span>纯编辑模式</span></button>
      <button type="button" class="w-menu-item ${state.createMdMode === 'preview' ? 'active' : ''}" data-ctx-act="create-md" data-md="preview"><span>Markdown 预览</span></button>
      <button type="button" class="w-menu-item ${state.createMdMode === 'split' ? 'active' : ''}" data-ctx-act="create-md" data-md="split"><span>左右分栏模式</span></button>
      <div class="w-menu-div"></div>
      <button type="button" class="w-menu-item" data-ctx-act="create-attach"><span>添加图片/文件…</span></button>
      <button type="button" class="w-menu-item" data-ctx-act="create-clear"><span>清空表单内容</span></button>
      <button type="button" class="w-menu-item" data-ctx-act="create-close"><span>关闭窗口</span><span class="w-menu-kbd">Esc</span></button>
    `;
    showContextMenuAt(html, clientX, clientY, { kind: 'create' });
  }

  function openLightboxContextMenu(clientX, clientY) {
    const html = `
      <div class="w-ctx-hd">图片预览</div>
      <button type="button" class="w-menu-item" data-ctx-act="lb-in"><span>放大</span><span class="w-menu-kbd">+</span></button>
      <button type="button" class="w-menu-item" data-ctx-act="lb-out"><span>缩小</span><span class="w-menu-kbd">-</span></button>
      <button type="button" class="w-menu-item" data-ctx-act="lb-fit"><span>适应窗口</span><span class="w-menu-kbd">0</span></button>
      <button type="button" class="w-menu-item" data-ctx-act="lb-rot"><span>顺时针旋转 90°</span><span class="w-menu-kbd">R</span></button>
      <div class="w-menu-div"></div>
      <button type="button" class="w-menu-item" data-ctx-act="lb-close"><span>关闭预览</span><span class="w-menu-kbd">Esc</span></button>
    `;
    showContextMenuAt(html, clientX, clientY, { kind: 'lightbox' });
  }

  function diffDaysYMD(aYmd, bYmd) {
    const da = parseYMD(aYmd);
    const db = parseYMD(bYmd);
    if (!da || !db) return 0;
    const ua = Date.UTC(da.getFullYear(), da.getMonth(), da.getDate());
    const ub = Date.UTC(db.getFullYear(), db.getMonth(), db.getDate());
    return Math.round((ub - ua) / 86400000);
  }

  function preserveDueTime(origDue, newYmd) {
    const info = parseDueInfo(origDue);
    if (info && info.hasTime) {
      return `${newYmd} ${pad2(info.date.getHours())}:${pad2(info.date.getMinutes())}`;
    }
    return newYmd;
  }

  function formatShortMD(ymd) {
    const d = parseYMD(ymd);
    return d ? `${d.getMonth() + 1}月${d.getDate()}日` : ymd;
  }

  async function commitCalendarTaskDates(taskId, origStartYmd, origEndYmd, nextStartYmd, nextEndYmd, modeLabel) {
    const task = state.tasks.find(t => t.id === taskId);
    if (!task || !nextEndYmd) return;
    if (nextStartYmd === origStartYmd && nextEndYmd === origEndYmd) return;

    const cleanStart = (nextStartYmd && nextStartYmd < nextEndYmd) ? nextStartYmd : '';
    const nextDue = preserveDueTime(task.due, nextEndYmd);
    const prevStart = task.start;
    const prevStartAt = task.startAt;
    const prevDue = task.due || '';

    // Optimistic update on BOTH `start` and `startAt` (getTaskDateSpan reads `t.start || t.startAt`!)
    task.start = cleanStart;
    task.startAt = cleanStart;
    task.due = nextDue;
    state.calSelectedYMD = nextEndYmd;
    state.calJustDroppedTaskId = task.id;
    renderMainContent();
    setTimeout(() => {
      if (state.calJustDroppedTaskId === task.id) state.calJustDroppedTaskId = '';
    }, 520);

    try {
      await patchTaskSafely(task.id, { startAt: cleanStart, due: nextDue });
      const daysCount = cleanStart ? (diffDaysYMD(cleanStart, nextEndYmd) + 1) : 1;
      const rangeText = cleanStart
        ? `${formatShortMD(cleanStart)} ~ ${formatShortMD(nextEndYmd)}（共 ${daysCount} 天）`
        : formatShortMD(nextEndYmd);
      showToast(`${modeLabel}：${rangeText}`);
      await refreshState(false);
    } catch (err) {
      task.start = prevStart;
      task.startAt = prevStartAt;
      task.due = prevDue;
      renderMainContent();
      showToast('调整日期失败：' + (err?.message || err));
    }
  }

  async function handleTaskContainerClick(e) {
    if (Date.now() < state.calDragSuppressClickUntil) return;
    const secToggle = e.target.closest('[data-sec-toggle]');
    if (secToggle) {
      const k = secToggle.dataset.secToggle;
      state.collapsed[k] = !state.collapsed[k];
      renderMainContent();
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
      if (state.pendingToggleIds.has(taskId)) return;
      state.pendingToggleIds.add(taskId);
      const isDone = cb.dataset.done === '1';
      const task = state.tasks.find(t => t.id === taskId);
      try {
        if (isDone) {
          await callBackend('reopenTask', { taskId });
          showToast(`已恢复：「${task?.title || '待办'}」`);
        } else {
          playWidgetCompletionCelebration(undefined, undefined, cb);
          await Promise.all([
            callBackend('closeTask', { taskId, syncRemote: true }),
            new Promise(r => setTimeout(r, 170)),
          ]);
          showToast(`已完成：「${task?.title || '待办'}」`, taskId);
        }
        await refreshState(false);
      } catch (err) {
        renderMainContent();
        showToast('操作失败：' + (err?.message || err));
      } finally {
        state.pendingToggleIds.delete(taskId);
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

    const jumpBtn = e.target.closest('[data-open-main-id]');
    if (jumpBtn) {
      e.stopPropagation();
      callBackend('focusMainTask', { taskId: jumpBtn.dataset.openMainId }).catch(() => {});
      return;
    }

    const row = e.target.closest('.w-row[data-task-id]');
    if (row) openTaskInCompanion(row.dataset.taskId);
  }

  // Global Interactive Handlers (Links -> Browser, Files -> Default App, Images -> Lightbox, Code -> Copy)
  document.addEventListener('click', async e => {
    const copyCode = e.target.closest('[data-copy-code]');
    if (copyCode) {
      e.stopPropagation();
      navigator.clipboard?.writeText(copyCode.dataset.copyCode || '').then(() => showToast('已复制代码')).catch(() => {});
      return;
    }

    const openUrl = e.target.closest('[data-open-url]');
    if (openUrl) {
      e.preventDefault();
      e.stopPropagation();
      const url = openUrl.dataset.openUrl;
      if (url) {
        callBackend('openExternalURL', { url }).catch(err => showToast('打开链接失败：' + (err?.message || err)));
      }
      return;
    }

    const openSM = e.target.closest('[data-open-source-media]');
    if (openSM) {
      e.stopPropagation();
      const mediaId = openSM.dataset.openSourceMedia;
      const taskId = openSM.dataset.smTask || state.selectedTaskId;
      showToast('正在打开附件…');
      callBackend('openSourceMedia', { taskId, mediaId }).catch(err => showToast('打开附件失败：' + (err?.message || err)));
      return;
    }

    const openLF = e.target.closest('[data-open-local-file]');
    if (openLF) {
      e.stopPropagation();
      const path = openLF.dataset.openLocalFile;
      const taskId = openLF.dataset.lfTask || state.selectedTaskId;
      if (!path) { showToast('附件路径不可用'); return; }
      callBackend('openLocalFile', { path, taskId }).catch(err => showToast('打开文件失败：' + (err?.message || err)));
      return;
    }

    const inlineImgCard = e.target.closest('[data-inline-img-url]');
    if (inlineImgCard) {
      e.stopPropagation();
      const url = inlineImgCard.dataset.inlineImgUrl;
      const taskId = inlineImgCard.dataset.imgTask || state.selectedTaskId;
      const mediaId = inlineImgCard.dataset.imgMedia || '';
      const alt = inlineImgCard.dataset.imgAlt || '图片';
      const cached = state.inlineImgCache[`${taskId}:${url}`];
      if (cached?.dataUrl) {
        const gal = collectDetailGalleryImages(inlineImgCard);
        openLightbox(
          { title: alt, src: cached.dataUrl, url, taskId, mediaId: mediaId ? `dingtalk-file://mediaId:${mediaId}` : '', localPath: cached.localPath || '' },
          gal.images,
          gal.index,
        );
      } else if (mediaId) {
        showToast('正在提取原图…');
        callBackend('openSourceMedia', { taskId, mediaId: `dingtalk-file://mediaId:${mediaId}` })
          .catch(err => showToast('打开图片失败：' + (err?.message || err)));
      }
      return;
    }

    const lbCard = e.target.closest('[data-lb-src]');
    if (lbCard) {
      e.stopPropagation();
      const gal = collectDetailGalleryImages(lbCard);
      openLightbox(
        {
          title: lbCard.dataset.lbTitle || '图片预览',
          src: lbCard.dataset.lbSrc,
          taskId: lbCard.dataset.lbTask || state.selectedTaskId,
          mediaId: lbCard.dataset.lbMedia || '',
          localPath: lbCard.dataset.lbPath || '',
        },
        gal.images,
        gal.index,
      );
    }
  });

  // Commercial-Grade Lightbox Interactions (Zoom, Rotate, Fit, 1:1, Wheel, Drag-Pan, Double-Click, Gallery, Maximize)
  $('#wLbClose')?.addEventListener('click', () => closeLightbox());
  $('#wLbZoomIn')?.addEventListener('click', () => lbZoomBy(1.22));
  $('#wLbZoomOut')?.addEventListener('click', () => lbZoomBy(1 / 1.22));
  $('#wLbFit')?.addEventListener('click', () => lbResetView());
  $('#wLbActual')?.addEventListener('click', () => {
    state.lbActual = !state.lbActual;
    state.lbScale = 1;
    state.lbTx = 0;
    state.lbTy = 0;
    applyLbTransform();
  });
  $('#wLbRotL')?.addEventListener('click', () => lbRotateBy(-90));
  $('#wLbRotR')?.addEventListener('click', () => lbRotateBy(90));
  $('#wLbPrev')?.addEventListener('click', e => { e.stopPropagation(); showLightboxAt(state.lbIndex - 1); });
  $('#wLbNext')?.addEventListener('click', e => { e.stopPropagation(); showLightboxAt(state.lbIndex + 1); });
  $('#wLbMaxBtn')?.addEventListener('click', () => {
    callBackend('toggleDesktopWidgetLightboxMax').then(res => {
      state.lbMaximized = Boolean(res?.maximized);
    }).catch(() => {});
  });
  $('#wLbOpenSys')?.addEventListener('click', () => {
    const m = state.lbMeta;
    if (!m) return;
    if (m.localPath) {
      callBackend('openLocalFile', { path: m.localPath, taskId: m.taskId || '' }).catch(err => showToast('打开失败：' + (err?.message || err)));
    } else if (m.taskId && m.mediaId) {
      callBackend('openSourceMedia', { taskId: m.taskId, mediaId: m.mediaId }).catch(err => showToast('打开失败：' + (err?.message || err)));
    }
  });
  (function initWidgetLightboxStage() {
    const stage = $('#wLbStage');
    if (!stage) return;
    stage.addEventListener('wheel', e => {
      if ($('#wLightbox').hidden) return;
      e.preventDefault();
      lbZoomBy(e.deltaY < 0 ? 1.15 : 1 / 1.15);
    }, { passive: false });
    stage.addEventListener('dblclick', e => {
      if (e.target.closest('.w-lb-nav')) return;
      if (Math.abs(state.lbScale - 1) < 0.04 && !state.lbActual) {
        state.lbScale = 2;
        applyLbTransform();
      } else {
        lbResetView();
      }
    });
    stage.addEventListener('pointerdown', e => {
      if (e.button !== 0 || e.target.closest('.w-lb-nav')) return;
      state.lbDragging = true;
      state.lbDragMoved = false;
      state.lbDragStartX = e.clientX;
      state.lbDragStartY = e.clientY;
      state.lbDragBaseX = state.lbTx;
      state.lbDragBaseY = state.lbTy;
      stage.classList.add('is-panning');
      stage.setPointerCapture?.(e.pointerId);
      e.preventDefault();
    });
    stage.addEventListener('pointermove', e => {
      if (!state.lbDragging) return;
      const dx = e.clientX - state.lbDragStartX;
      const dy = e.clientY - state.lbDragStartY;
      if (Math.hypot(dx, dy) > 4) state.lbDragMoved = true;
      state.lbTx = state.lbDragBaseX + dx;
      state.lbTy = state.lbDragBaseY + dy;
      applyLbTransform();
    });
    const endPan = e => {
      if (!state.lbDragging) return;
      state.lbDragging = false;
      stage.classList.remove('is-panning');
      // Click directly on empty dark stage backdrop (without dragging) closes viewer cleanly
      if (!state.lbDragMoved && e && e.target === stage) {
        closeLightbox();
      }
    };
    stage.addEventListener('pointerup', endPan);
    stage.addEventListener('pointercancel', endPan);
  })();

  // Date Picker Popover Events (shared by both windows)
  $('#wDatePopover').addEventListener('click', e => {
    e.stopPropagation();
    const moBtn = e.target.closest('[data-dp-month]');
    if (moBtn) {
      state.dpTime = $('#wDpTimeInput')?.value?.trim() || state.dpTime;
      state.dpMonth += Number(moBtn.dataset.dpMonth);
      if (state.dpMonth < 0) { state.dpMonth = 11; state.dpYear -= 1; }
      if (state.dpMonth > 11) { state.dpMonth = 0; state.dpYear += 1; }
      renderDatePopover();
      return;
    }
    const dayBtn = e.target.closest('[data-dp-ymd]');
    if (dayBtn) {
      state.dpTime = $('#wDpTimeInput')?.value?.trim() || state.dpTime;
      state.dpSelectedYMD = dayBtn.dataset.dpYmd;
      const d = parseYMD(state.dpSelectedYMD);
      if (d) { state.dpYear = d.getFullYear(); state.dpMonth = d.getMonth(); }
      renderDatePopover();
      return;
    }
    if (e.target.closest('[data-dp-clear]')) { applyDatePickerValue(''); return; }
    if (e.target.closest('[data-dp-today]')) {
      const now = new Date();
      state.dpYear = now.getFullYear();
      state.dpMonth = now.getMonth();
      state.dpSelectedYMD = formatDateYMD(now);
      renderDatePopover();
      return;
    }
    if (e.target.closest('[data-dp-ok]')) {
      const rawTime = ($('#wDpTimeInput')?.value || '').trim();
      let cleanTime = '';
      const tm = rawTime.match(/^(\d{1,2}):(\d{2})$/);
      if (tm && Number(tm[1]) <= 23 && Number(tm[2]) <= 59) {
        cleanTime = `${pad2(Number(tm[1]))}:${pad2(Number(tm[2]))}`;
      }
      applyDatePickerValue(cleanTime ? `${state.dpSelectedYMD} ${cleanTime}` : state.dpSelectedYMD);
    }
  });

  function wireCreateModalEvents() {
    $('#wCreateBackdrop').addEventListener('pointerdown', e => {
      if (!IS_CREATE_WINDOW && e.target === $('#wCreateBackdrop')) closeCreateModal(false);
    });
    $('#wCreateCloseBtn').addEventListener('click', () => closeCreateModal(false));
    $('#wCreateExpandBtn').addEventListener('click', () => toggleCreateModalExpanded());
    $('#wQuickCancel').addEventListener('click', () => closeCreateModal(true));
    $('#wQuickSave').addEventListener('click', () => submitQuickAdd(false));
    $('#wQuickSaveDispatch').addEventListener('click', () => submitQuickAdd(true));
    $('#wAiParseBtn').addEventListener('click', () => runAiParse());

    $('#wCreateMdTabs').addEventListener('click', e => {
      const btn = e.target.closest('[data-md-mode]');
      if (!btn) return;
      state.createMdMode = btn.dataset.mdMode;
      renderCreateMdMode();
    });

    $('#wQuickDesc').addEventListener('input', () => {
      if (state.createMdMode === 'split') renderCreateMdMode();
    });

    $('#wQuickTitle').addEventListener('keydown', e => {
      if (e.isComposing || e.keyCode === 229) return;
      if (e.key === 'Enter' && !e.shiftKey) {
        e.preventDefault();
        submitQuickAdd(e.ctrlKey || e.metaKey);
      }
    });

    $('#wQuickDesc').addEventListener('keydown', e => {
      if (e.isComposing || e.keyCode === 229) return;
      if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) {
        e.preventDefault();
        submitQuickAdd(false);
      }
    });

    $('#wCreateModal').addEventListener('paste', e => {
      const cd = e.clipboardData;
      if (!cd) return;
      const files = [];
      if (cd.files && cd.files.length > 0) for (const f of cd.files) files.push(f);
      else if (cd.items) {
        for (const item of cd.items) {
          if (item.kind === 'file') { const f = item.getAsFile(); if (f) files.push(f); }
        }
      }
      if (files.length > 0) {
        e.preventDefault();
        addFilesToCreateModal(files);
      }
    });

    $('#wCreateModal').addEventListener('dragover', e => { e.preventDefault(); $('#wCreateModal').classList.add('is-dragover'); });
    $('#wCreateModal').addEventListener('dragleave', e => { if (!e.currentTarget.contains(e.relatedTarget)) $('#wCreateModal').classList.remove('is-dragover'); });
    $('#wCreateModal').addEventListener('drop', e => {
      e.preventDefault();
      $('#wCreateModal').classList.remove('is-dragover');
      if (e.dataTransfer?.files?.length) addFilesToCreateModal(e.dataTransfer.files);
    });

    $('#wAttachPickBtn').addEventListener('click', () => $('#wAttachFileInput')?.click());
    $('#wAttachFileInput').addEventListener('change', e => {
      if (e.target.files?.length) { addFilesToCreateModal(e.target.files); e.target.value = ''; }
    });
    $('#wCreateAttachList').addEventListener('click', e => {
      const rm = e.target.closest('[data-rm-attach]');
      if (!rm) return;
      state.stagedAttachments = state.stagedAttachments.filter(a => a.id !== rm.dataset.rmAttach);
      renderCreateAttachments();
    });

    $('#wDueChips').addEventListener('click', e => {
      if (e.target.closest('#wQuickDatePickBtn')) {
        e.stopPropagation();
        openDatePickerPopover(e.target.closest('#wQuickDatePickBtn'), 'create', state.quickCustomDue);
        return;
      }
      if (e.target.closest('#wCustomDueChip')) { state.quickCustomDue = ''; syncQuickDueUI(); return; }
      const btn = e.target.closest('[data-due]');
      if (!btn) return;
      state.quickDuePreset = btn.dataset.due;
      state.quickCustomDue = '';
      syncQuickDueUI();
    });

    $('#wStartChips').addEventListener('click', e => {
      if (e.target.closest('#wQuickStartPickBtn')) {
        e.stopPropagation();
        openDatePickerPopover(e.target.closest('#wQuickStartPickBtn'), 'create-start', resolveQuickStartValue());
        return;
      }
      if (e.target.closest('#wCustomStartChip')) {
        state.quickCustomStart = '';
        state.quickStartPreset = '';
        syncQuickStartUI();
        return;
      }
      const btn = e.target.closest('[data-start]');
      if (!btn) return;
      state.quickStartPreset = btn.dataset.start;
      state.quickCustomStart = '';
      syncQuickStartUI();
    });

    $('#wPrioGroup').addEventListener('click', e => {
      const btn = e.target.closest('[data-prio]');
      if (!btn) return;
      state.quickPriority = Number(btn.dataset.prio || 0);
      syncQuickPrioUI();
    });
  }

  // Wire Lightbox Window OR Create Window OR Detail Window OR Main Window Controls cleanly
  if (IS_LIGHTBOX_WINDOW) {
    document.title = '星舵图片预览';
    document.body.classList.add('is-lightbox-window');
    $('#wBodySplit').hidden = true;
    $('#wPrimaryPane').hidden = true;
    $('#wDetailPane').hidden = true;
    $('#wLightbox').hidden = false;
  } else if (IS_CREATE_WINDOW) {
    document.title = '星舵新建任务';
    document.body.classList.add('is-create-window');
    $('#wBodySplit').hidden = true;
    $('#wPrimaryPane').hidden = true;
    $('#wDetailPane').hidden = true;
    $('#wLightbox').hidden = true;
    $('#wCreateBackdrop').hidden = false;
    state.createOpen = true;
    wireCreateModalEvents();
    applyCreateFormPresets('', '');
  } else if (IS_DETAIL_WINDOW) {
    document.title = '星舵任务详情';
    document.body.classList.add('is-detail-window');
    $('#wPrimaryPane').hidden = true;
    $('#wDetailPane').hidden = false;

    $('#wDetailClose').addEventListener('click', () => {
      callBackend('closeDesktopWidgetDetail').catch(() => {});
    });
    $('#wDetailOpenMain').addEventListener('click', () => {
      if (state.selectedTaskId) callBackend('focusMainTask', { taskId: state.selectedTaskId }).catch(() => {});
    });

    $('#wDetailAttachInput').addEventListener('change', e => {
      if (e.target.files?.length) {
        attachFilesToDetailTask(e.target.files);
        e.target.value = '';
      }
    });

    $('#wDetailBody').addEventListener('input', e => {
      if (e.target.id === 'wDetailDescInput') {
        state.detailDraftDesc = e.target.value;
      }
    });

    $('#wDetailBody').addEventListener('keydown', e => {
      if (e.target.id === 'wDetailDescInput' && !e.isComposing && e.keyCode !== 229) {
        if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) {
          e.preventDefault();
          const cleanVal = String(e.target.value || '').trim();
          const finalDesc = state.detailHiddenAnchors
            ? (cleanVal ? `${cleanVal}\n\n${state.detailHiddenAnchors}` : state.detailHiddenAnchors)
            : cleanVal;
          state.detailEditingDesc = false;
          saveDetailEdit({ description: finalDesc }).then(() => showToast('已保存任务描述')).catch(err => showToast('保存失败：' + (err?.message || err)));
        }
      }
    });

    $('#wDetailBody').addEventListener('paste', e => {
      if (!state.selectedTaskId) return;
      const cd = e.clipboardData;
      if (!cd) return;
      const files = [];
      if (cd.files && cd.files.length > 0) for (const f of cd.files) files.push(f);
      else if (cd.items) {
        for (const item of cd.items) {
          if (item.kind === 'file') { const f = item.getAsFile(); if (f) files.push(f); }
        }
      }
      if (files.length > 0) {
        e.preventDefault();
        attachFilesToDetailTask(files);
      }
    });

    $('#wDetailBody').addEventListener('click', async e => {
      if (e.target.closest('#wDetailDatePickBtn')) {
        e.stopPropagation();
        openDatePickerPopover(e.target.closest('#wDetailDatePickBtn'), 'detail', state.detailTask?.due || '');
        return;
      }
      if (e.target.closest('#wDetailStartPickBtn')) {
        e.stopPropagation();
        openDatePickerPopover(e.target.closest('#wDetailStartPickBtn'), 'detail-start', state.detailTask?.startAt || state.detailTask?.start || '');
        return;
      }
      const startBtn = e.target.closest('[data-detail-start]');
      if (startBtn) {
        try {
          await saveDetailEdit({ startAt: startBtn.dataset.detailStart });
          showToast(startBtn.dataset.detailStart ? `已设置开始日期为 ${startBtn.dataset.detailStart}` : '已恢复单天任务');
        } catch (err) { showToast('修改开始日期失败：' + (err?.message || err)); }
        return;
      }
      const dueBtn = e.target.closest('[data-detail-due]');
      if (dueBtn) {
        try {
          await saveDetailEdit({ due: dueBtn.dataset.detailDue });
          showToast(dueBtn.dataset.detailDue ? `已调整日期至 ${dueBtn.dataset.detailDue}` : '已清除截止日期');
        } catch (err) { showToast('修改日期失败：' + (err?.message || err)); }
        return;
      }
      const prioBtn = e.target.closest('[data-detail-prio]');
      if (prioBtn) {
        try { await saveDetailEdit({ priority: Number(prioBtn.dataset.detailPrio || 0) }); }
        catch (err) { showToast('修改优先级失败：' + (err?.message || err)); }
        return;
      }
      if (e.target.closest('#wDetailEditDescBtn')) {
        state.detailEditingDesc = true;
        state.detailEditPreview = false;
        state.detailHiddenAnchors = extractInternalDingTalkAnchors(state.detailTask?.description || '');
        state.detailDraftDesc = stripInternalDingTalkAnchors(state.detailTask?.description || '');
        renderDetailPane();
        $('#wDetailDescInput')?.focus();
        return;
      }
      const deTab = e.target.closest('[data-de-tab]');
      if (deTab) {
        state.detailEditPreview = deTab.dataset.deTab === 'preview';
        renderDetailPane();
        return;
      }
      const mdIns = e.target.closest('[data-md-ins]');
      if (mdIns) {
        const ta = $('#wDetailDescInput');
        if (!ta) return;
        const start = ta.selectionStart || 0;
        const end = ta.selectionEnd || 0;
        const sel = ta.value.slice(start, end);
        let insert = '';
        const kind = mdIns.dataset.mdIns;
        if (kind === 'h2') insert = `\n## ${sel || '小节标题'}\n`;
        else if (kind === 'bold') insert = `**${sel || '加粗文字'}**`;
        else if (kind === 'code') insert = `\n\`\`\`\n${sel || '代码内容'}\n\`\`\`\n`;
        else if (kind === 'check') insert = `\n- [ ] ${sel || '待办事项'}`;
        ta.value = ta.value.slice(0, start) + insert + ta.value.slice(end);
        state.detailDraftDesc = ta.value;
        ta.focus();
        return;
      }
      if (e.target.closest('#wDetailAddAttachBtn') || e.target.closest('#wDetailQuickAttachBtn')) {
        $('#wDetailAttachInput')?.click();
        return;
      }
      if (e.target.closest('#wDetailDescCancel')) {
        state.detailEditingDesc = false;
        state.detailEditPreview = false;
        renderDetailPane();
        return;
      }
      if (e.target.closest('#wDetailDescSave')) {
        const cleanVal = String($('#wDetailDescInput')?.value ?? state.detailDraftDesc).trim();
        const finalDesc = state.detailHiddenAnchors
          ? (cleanVal ? `${cleanVal}\n\n${state.detailHiddenAnchors}` : state.detailHiddenAnchors)
          : cleanVal;
        try {
          state.detailEditingDesc = false;
          state.detailEditPreview = false;
          await saveDetailEdit({ description: finalDesc });
          showToast('已更新任务描述');
        } catch (err) { showToast('保存描述失败：' + (err?.message || err)); }
      }
    });

    $('#wDetailFoot').addEventListener('click', async e => {
      const t = state.detailTask;
      if (!t) return;
      if (e.target.closest('#wDetailJumpBtn')) {
        callBackend('focusMainTask', { taskId: t.id }).catch(() => {});
        return;
      }
      if (e.target.closest('#wDetailDispatch')) {
        try {
          if (await dispatchTaskToDefault(t.id)) {
            showToast('已派发给 AI 执行');
            await loadDetailTask(t.id, state.detailSide, false);
          }
        } catch (err) { showToast('派发失败：' + (err?.message || err)); }
        return;
      }
      if (e.target.closest('#wDetailToggleDone')) {
        if (state.pendingToggleIds.has(t.id)) return;
        state.pendingToggleIds.add(t.id);
        const btnRect = e.target.closest('#wDetailToggleDone').getBoundingClientRect();
        try {
          if (isDoneTask(t)) {
            await callBackend('reopenTask', { taskId: t.id });
            showToast(`已恢复：「${t.title}」`);
          } else {
            playWidgetCompletionCelebration(btnRect.left + btnRect.width * 0.5, btnRect.top + btnRect.height * 0.5);
            await callBackend('closeTask', { taskId: t.id, syncRemote: true });
            showToast(`已完成：「${t.title}」`, t.id);
          }
          await loadDetailTask(t.id, state.detailSide, false);
        } catch (err) { showToast('操作失败：' + (err?.message || err)); }
        finally { state.pendingToggleIds.delete(t.id); }
      }
    });
  } else {
    // MAIN WIDGET WINDOW EVENTS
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

    $('#wCalMonthBtn').addEventListener('click', e => {
      e.stopPropagation();
      const pop = $('#wYmPopover');
      const willOpen = pop.hidden;
      closePopovers();
      if (willOpen) {
        state.ymViewMode = 'month';
        state.ymYear = state.calYear;
        renderYmPopover();
        pop.hidden = false;
        $('#wCalMonthBtn').setAttribute('aria-expanded', 'true');
      }
    });

    $('#wYmPopover').addEventListener('click', e => {
      e.stopPropagation();
      const shiftBtn = e.target.closest('[data-ym-shift]');
      if (shiftBtn) { state.ymYear += Number(shiftBtn.dataset.ymShift || 0); renderYmPopover(); return; }
      if (e.target.closest('[data-ym-toggle]')) { state.ymViewMode = state.ymViewMode === 'month' ? 'year' : 'month'; renderYmPopover(); return; }
      const pickYr = e.target.closest('[data-ym-pick-year]');
      if (pickYr) { state.ymYear = Number(pickYr.dataset.ymPickYear); state.ymViewMode = 'month'; renderYmPopover(); return; }
      const pickMo = e.target.closest('[data-ym-pick-month]');
      if (pickMo) { state.calYear = state.ymYear; state.calMonth = Number(pickMo.dataset.ymPickMonth); closePopovers(); renderMainContent(); return; }
      if (e.target.closest('[data-ym-today]')) {
        const now = new Date();
        state.calYear = now.getFullYear();
        state.calMonth = now.getMonth();
        state.calSelectedYMD = formatDateYMD(now);
        closePopovers();
        renderMainContent();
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

    $('#wStatusBar').addEventListener('click', e => {
      const btn = e.target.closest('[data-status]');
      if (!btn) return;
      updateConfig({ statusFilter: btn.dataset.status });
    });

    $('#wStatusBar').addEventListener('wheel', e => {
      if (Math.abs(e.deltaY) > Math.abs(e.deltaX)) {
        e.preventDefault();
        $('#wStatusBar').scrollLeft += e.deltaY;
      }
    }, { passive: false });

    $('#wModeSwitch').addEventListener('click', e => {
      const btn = e.target.closest('[data-mode]');
      if (!btn) return;
      closePopovers();
      updateConfig({ mode: btn.dataset.mode });
    });

    $('#wModeSeg').addEventListener('click', e => {
      const btn = e.target.closest('[data-mode]');
      if (!btn) return;
      closePopovers();
      updateConfig({ mode: btn.dataset.mode });
    });

    function stepCalendarMonth(delta) {
      state.calMonth += delta;
      if (state.calMonth < 0) { state.calMonth = 11; state.calYear -= 1; }
      if (state.calMonth > 11) { state.calMonth = 0; state.calYear += 1; }
      renderMainContent();
      const grid = $('#wCalGrid');
      if (grid) {
        grid.classList.remove('is-slide-left', 'is-slide-right', 'is-collapse-anim');
        void grid.offsetWidth;
        grid.classList.add(delta > 0 ? 'is-slide-left' : 'is-slide-right');
      }
    }

    $('#wCalPrevBtn').addEventListener('click', () => stepCalendarMonth(-1));
    $('#wCalNextBtn').addEventListener('click', () => stepCalendarMonth(1));
    $('#wCalTodayBtn').addEventListener('click', () => {
      const now = new Date();
      state.calYear = now.getFullYear();
      state.calMonth = now.getMonth();
      state.calSelectedYMD = formatDateYMD(now);
      renderMainContent();
    });

    const handleCalWheel = e => {
      if (state.calDragging) { e.preventDefault(); return; }
      if (Math.abs(e.deltaY) < 4) return;
      e.preventDefault();
      const nowMs = Date.now();
      if (nowMs - state.calWheelLastAt < 180) return;
      state.calWheelLastAt = nowMs;
      stepCalendarMonth(e.deltaY > 0 ? 1 : -1);
    };
    $('#wCalGrid').addEventListener('wheel', handleCalWheel, { passive: false });
    $('#wCalWeekdays').addEventListener('wheel', handleCalWheel, { passive: false });

    $('#wCalGrid').addEventListener('click', e => {
      if (Date.now() < state.calDragSuppressClickUntil) return;
      const pill = e.target.closest('[data-cal-task-id]');
      if (pill) {
        e.stopPropagation();
        const barYmd = pill.dataset.calBarYmd;
        const cell = pill.closest('[data-cal-ymd]');
        if (barYmd) state.calSelectedYMD = barYmd;
        else if (cell) state.calSelectedYMD = cell.dataset.calYmd;
        openTaskInCompanion(pill.dataset.calTaskId);
        return;
      }
      const cell = e.target.closest('[data-cal-ymd]');
      if (!cell) return;
      const ymd = cell.dataset.calYmd;
      state.calSelectedYMD = ymd;
      const d = parseYMD(ymd);
      if (d && (d.getFullYear() !== state.calYear || d.getMonth() !== state.calMonth)) {
        state.calYear = d.getFullYear();
        state.calMonth = d.getMonth();
      }
      renderMainContent();
    });

    // Zero-Reflow 120fps Interactive Calendar Drag-to-Move & Left/Right Edge Resize Engine
    (function initCalendarDragEngine() {
      let drag = null;
      let moveRaf = 0;
      let pendingX = 0;
      let pendingY = 0;

      function hitTestCellYmd(cells, x, y) {
        for (let i = 0; i < cells.length; i++) {
          const c = cells[i];
          if (x >= c.left && x <= c.right && y >= c.top && y <= c.bottom) return c.ymd;
        }
        return '';
      }

      function clearHighlightedCells(cur) {
        if (!cur || !cur.highlightedCells.length) return;
        for (let i = 0; i < cur.highlightedCells.length; i++) {
          cur.highlightedCells[i].classList.remove('is-drop-range', 'is-drop-start', 'is-drop-end');
        }
        cur.highlightedCells.length = 0;
      }

      function applyDragFrame(clientX, clientY) {
        if (!drag || !drag.active) return;
        const hoverYmd = hitTestCellYmd(drag.cells, clientX, clientY);
        if (hoverYmd !== drag.lastHoverYmd) {
          drag.lastHoverYmd = hoverYmd;
          clearHighlightedCells(drag);
          if (hoverYmd) {
            drag.overGrid = true;
            let nextStart = drag.origStart;
            let nextEnd = drag.origEnd;
            if (drag.mode === 'move') {
              const delta = diffDaysYMD(drag.anchorYmd, hoverYmd);
              nextStart = formatDateYMD(addDays(drag.origStartDate, delta));
              nextEnd = formatDateYMD(addDays(drag.origEndDate, delta));
            } else if (drag.mode === 'resize-start') {
              nextStart = hoverYmd <= drag.origEnd ? hoverYmd : drag.origEnd;
              nextEnd = drag.origEnd;
            } else if (drag.mode === 'resize-end') {
              nextStart = drag.origStart;
              nextEnd = hoverYmd >= drag.origStart ? hoverYmd : drag.origStart;
            }
            drag.previewStart = nextStart;
            drag.previewEnd = nextEnd;

            for (let i = 0; i < drag.cells.length; i++) {
              const c = drag.cells[i];
              if (c.ymd >= nextStart && c.ymd <= nextEnd) {
                c.el.classList.add('is-drop-range');
                if (c.ymd === nextStart) c.el.classList.add('is-drop-start');
                if (c.ymd === nextEnd) c.el.classList.add('is-drop-end');
                drag.highlightedCells.push(c.el);
              }
            }
            const days = diffDaysYMD(nextStart, nextEnd) + 1;
            const rangeStr = days > 1
              ? `${formatShortMD(nextStart)} ~ ${formatShortMD(nextEnd)} · 共 ${days} 天`
              : formatShortMD(nextEnd);
            drag.ghostTxt.textContent = rangeStr;
          } else {
            drag.overGrid = false;
            drag.previewStart = '';
            drag.previewEnd = '';
            drag.ghostTxt.textContent = '拖到日历格松手以调整日期';
          }
          // Measure ghost size ONLY when text changes (crossing a day boundary — zero per-pixel reflow!)
          drag.ghostW = drag.ghost.offsetWidth || 210;
          drag.ghostH = drag.ghost.offsetHeight || 30;
        }
        const gx = (clientX + 14 + drag.ghostW > drag.vw - 10)
          ? Math.max(8, clientX - drag.ghostW - 14)
          : Math.max(8, clientX + 14);
        const gy = (clientY + 14 + drag.ghostH > drag.vh - 10)
          ? Math.max(8, clientY - drag.ghostH - 12)
          : Math.max(8, clientY + 14);
        drag.ghost.style.transform = `translate3d(${Math.round(gx)}px, ${Math.round(gy)}px, 0)`;
      }

      function finishDrag(commit, ev) {
        if (!drag) {
          if (moveRaf) { cancelAnimationFrame(moveRaf); moveRaf = 0; }
          return;
        }
        // Flush final pointerup coordinates before cancelling rAF so fast <16ms flicks never drop stale/empty!
        if (commit && drag.active && ev && Number.isFinite(ev.clientX) && Number.isFinite(ev.clientY)) {
          applyDragFrame(ev.clientX, ev.clientY);
        } else if (commit && drag.active && moveRaf) {
          applyDragFrame(pendingX, pendingY);
        }
        if (moveRaf) { cancelAnimationFrame(moveRaf); moveRaf = 0; }
        const cur = drag;
        drag = null;
        state.calDragging = false;
        document.body.classList.remove('is-cal-dragging', 'is-cal-dragging-move', 'is-cal-dragging-resize');
        clearHighlightedCells(cur);
        for (let i = 0; i < cur.originBars.length; i++) {
          cur.originBars[i].classList.remove('is-dragging-origin');
        }
        if (cur.ghost && cur.ghost.isConnected) cur.ghost.remove();
        const hadPendingRefresh = state.pendingRefreshAfterDrag;
        state.pendingRefreshAfterDrag = false;
        let committed = false;
        if (cur.active) {
          state.calDragSuppressClickUntil = Date.now() + 280;
          if (commit && cur.overGrid && cur.previewStart && cur.previewEnd && (cur.previewStart !== cur.origStart || cur.previewEnd !== cur.origEnd)) {
            committed = true;
            const modeLabel = cur.mode === 'move' ? '已移动日期' : (cur.mode === 'resize-start' ? '已调整开始日期' : '已调整结束日期');
            commitCalendarTaskDates(cur.taskId, cur.origStart, cur.origEnd, cur.previewStart, cur.previewEnd, modeLabel);
          }
        }
        if (!committed && hadPendingRefresh) {
          renderMainContent();
        }
      }

      function snapshotCells() {
        const nodes = $('#wCalGrid')?.querySelectorAll('.w-cal-cell[data-cal-ymd]') || [];
        const out = [];
        for (let i = 0; i < nodes.length; i++) {
          const el = nodes[i];
          const r = el.getBoundingClientRect();
          out.push({ el, ymd: el.dataset.calYmd, left: r.left, right: r.right, top: r.top, bottom: r.bottom });
        }
        return out;
      }

      function beginDragFromElement(e, task, mode, origStart, origEnd, anchorYmd) {
        if (drag) finishDrag(false);
        if (!task || !origStart || !origEnd) return;
        const origStartDate = parseYMD(origStart);
        const origEndDate = parseYMD(origEnd);
        if (!origStartDate || !origEndDate) return;
        drag = {
          taskId: task.id,
          mode,
          origStart,
          origEnd,
          origStartDate,
          origEndDate,
          anchorYmd: anchorYmd || origStart,
          previewStart: '',
          previewEnd: '',
          overGrid: false,
          lastHoverYmd: '__init__',
          startX: e.clientX,
          startY: e.clientY,
          active: false,
          cells: [],
          highlightedCells: [],
          originBars: [],
          ghost: null,
          ghostTxt: null,
          ghostW: 210,
          ghostH: 30,
          vw: window.innerWidth || 640,
          vh: window.innerHeight || 720,
        };
      }

      $('#wCalGrid').addEventListener('pointerdown', e => {
        if (e.button !== 0) return;
        const bar = e.target.closest('.w-cal-bar[data-cal-task-id]');
        if (!bar) return;
        const task = state.tasks.find(t => t.id === bar.dataset.calTaskId);
        if (!task) return;
        const resizeHandle = e.target.closest('[data-cal-resize]');
        const mode = resizeHandle
          ? (resizeHandle.dataset.calResize === 'start' ? 'resize-start' : 'resize-end')
          : 'move';
        const anchorYmd = bar.dataset.calBarYmd || bar.dataset.calStart;
        beginDragFromElement(e, task, mode, bar.dataset.calStart, bar.dataset.calEnd, anchorYmd);
      });

      // Also allow dragging an agenda task row directly onto any calendar day cell to reschedule!
      $('#wCalAgendaList').addEventListener('pointerdown', e => {
        if (e.button !== 0 || e.target.closest('button, input')) return;
        const row = e.target.closest('.w-row[data-task-id]');
        if (!row) return;
        const task = state.tasks.find(t => t.id === row.dataset.taskId);
        if (!task) return;
        const span = getTaskDateSpan(task);
        const startY = span ? span.startYmd : state.calSelectedYMD;
        const endY = span ? span.endYmd : state.calSelectedYMD;
        beginDragFromElement(e, task, 'move', startY, endY, state.calSelectedYMD);
      });

      window.addEventListener('pointermove', e => {
        if (!drag) return;
        if (!drag.active) {
          if (Math.hypot(e.clientX - drag.startX, e.clientY - drag.startY) < 5) return;
          drag.active = true;
          state.calDragging = true;
          closePopovers();
          drag.cells = snapshotCells();
          if (drag.mode === 'move') {
            const exactAnchor = hitTestCellYmd(drag.cells, drag.startX, drag.startY);
            if (exactAnchor) drag.anchorYmd = exactAnchor;
          }
          drag.vw = window.innerWidth || 640;
          drag.vh = window.innerHeight || 720;
          $('#wCalGrid')?.querySelectorAll('.w-cal-bar.is-hovered').forEach(el => el.classList.remove('is-hovered'));
          drag.originBars = Array.from($('#wCalGrid')?.querySelectorAll(`.w-cal-bar[data-cal-task-id="${CSS.escape(drag.taskId)}"]`) || []);
          for (let i = 0; i < drag.originBars.length; i++) drag.originBars[i].classList.add('is-dragging-origin');
          document.body.classList.add('is-cal-dragging', drag.mode === 'move' ? 'is-cal-dragging-move' : 'is-cal-dragging-resize');

          const ghost = document.createElement('div');
          ghost.className = 'w-cal-drag-ghost';
          const tagEl = document.createElement('span');
          tagEl.className = 'w-cal-drag-ghost-tag';
          tagEl.textContent = drag.mode === 'move' ? '移动' : (drag.mode === 'resize-start' ? '开始日' : '结束日');
          const txtEl = document.createElement('span');
          txtEl.textContent = '拖到日历格松手以调整日期';
          ghost.appendChild(tagEl);
          ghost.appendChild(txtEl);
          document.body.appendChild(ghost);
          drag.ghost = ghost;
          drag.ghostTxt = txtEl;
          drag.ghostW = ghost.offsetWidth || 210;
          drag.ghostH = ghost.offsetHeight || 30;
        }
        e.preventDefault();
        pendingX = e.clientX;
        pendingY = e.clientY;
        if (!moveRaf) {
          moveRaf = requestAnimationFrame(() => {
            moveRaf = 0;
            applyDragFrame(pendingX, pendingY);
          });
        }
      });

      window.addEventListener('pointerup', e => finishDrag(true, e));
      window.addEventListener('pointercancel', () => finishDrag(false));
      window.addEventListener('blur', () => finishDrag(false));
      window.addEventListener('keydown', e => {
        if (e.key === 'Escape' && drag) {
          e.preventDefault();
          finishDrag(false);
        }
      });
    })();

    // Synchronized hover highlight across all week segments of a multi-day spanning task
    let lastHoverBarTaskId = '';
    $('#wCalGrid').addEventListener('mouseover', e => {
      if (state.calDragging) return;
      const bar = e.target.closest('.w-cal-bar[data-cal-task-id]');
      const tid = bar?.dataset?.calTaskId || '';
      if (tid === lastHoverBarTaskId) return;
      if (lastHoverBarTaskId) {
        $('#wCalGrid').querySelectorAll(`.w-cal-bar.is-hovered`).forEach(el => el.classList.remove('is-hovered'));
      }
      lastHoverBarTaskId = tid;
      if (tid) {
        $('#wCalGrid').querySelectorAll(`.w-cal-bar[data-cal-task-id="${CSS.escape(tid)}"]`).forEach(el => el.classList.add('is-hovered'));
      }
    });
    $('#wCalGrid').addEventListener('mouseleave', () => {
      if (lastHoverBarTaskId) {
        $('#wCalGrid').querySelectorAll('.w-cal-bar.is-hovered').forEach(el => el.classList.remove('is-hovered'));
        lastHoverBarTaskId = '';
      }
    });

    $('#wCalGrid').addEventListener('dblclick', e => {
      const cell = e.target.closest('[data-cal-ymd]');
      if (!cell) return;
      state.calSelectedYMD = cell.dataset.calYmd;
      renderMainContent();
      openCreateModal(cell.dataset.calYmd);
    });

    $('#wCalCollapseBtn')?.addEventListener('click', () => {
      state.calCollapsedWeek = !state.calCollapsedWeek;
      renderCalendar();
      const grid = $('#wCalGrid');
      if (grid) {
        grid.classList.remove('is-slide-left', 'is-slide-right', 'is-collapse-anim');
        void grid.offsetWidth;
        grid.classList.add('is-collapse-anim');
      }
    });

    $('#wPinSeg').addEventListener('click', e => {
      const btn = e.target.closest('[data-pin]');
      if (!btn) return;
      updateConfig({ pinMode: btn.dataset.pin }, true);
    });

    $('#wFontSeg')?.addEventListener('click', e => {
      const btn = e.target.closest('[data-font]');
      if (!btn) return;
      updateConfig({ fontSize: btn.dataset.font }, false);
    });

    $('#wThemeSeg')?.addEventListener('click', e => {
      const btn = e.target.closest('[data-theme]');
      if (!btn) return;
      updateConfig({ themeMode: btn.dataset.theme }, false);
    });

    function toggleSearchBar(forceOpen) {
      const next = forceOpen !== undefined ? Boolean(forceOpen) : !state.searchOpen;
      state.searchOpen = next;
      const wrap = $('#wSearchWrap');
      if (wrap) wrap.hidden = !next;
      $('#wSearchBtn')?.classList.toggle('is-active', next);
      if (next) {
        setTimeout(() => $('#wSearchInput')?.focus(), 15);
      } else if (state.searchQuery) {
        state.searchQuery = '';
        if ($('#wSearchInput')) $('#wSearchInput').value = '';
        renderMainContent();
      }
    }

    $('#wSearchBtn')?.addEventListener('click', () => toggleSearchBar());
    $('#wSearchInput')?.addEventListener('input', e => {
      state.searchQuery = e.target.value || '';
      renderMainContent();
    });
    $('#wSearchClearBtn')?.addEventListener('click', () => toggleSearchBar(false));

    $('#wOpacityRange').addEventListener('input', e => {
      const val = Math.max(55, Math.min(100, Number(e.target.value) || 90));
      state.config.opacity = val;
      document.documentElement.style.setProperty('--w-opacity', (val / 100).toFixed(2));
      const opVal = $('#wOpacityVal');
      if (opVal) opVal.textContent = `${val}%`;
      clearTimeout(state.opacitySyncTimer);
      state.opacitySyncTimer = setTimeout(() => {
        callBackend('previewDesktopWidgetOpacity', { opacity: val }).catch(() => {});
      }, 45);
    });

    $('#wOpacityRange').addEventListener('change', e => {
      clearTimeout(state.opacitySyncTimer);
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

    // Create Modal Wiring (fallback + trigger)
    $('#wQuickTrigger').addEventListener('click', () => {
      openCreateModal(normalizeMode(state.config.mode) === 'calendar' ? state.calSelectedYMD : '');
    });
    wireCreateModalEvents();

    $('#wList').addEventListener('click', handleTaskContainerClick);
    $('#wCalAgendaList').addEventListener('click', handleTaskContainerClick);
  }

  // ── Universal Scenario-Aware Context Menu (Suppresses Native WebView2 Browser Menu Everywhere) ──
  document.addEventListener('contextmenu', e => {
    const editable = e.target.closest('input:not([type="range"]):not([type="checkbox"]):not([type="radio"]):not([type="button"]):not([type="submit"]), textarea, [contenteditable="true"]');
    if (editable) return; // preserve native Copy/Cut/Paste inside text editors
    e.preventDefault();
    e.stopPropagation();

    // Right-clicking inside an already-open popover/menu shouldn't hijack or replace it
    if (e.target.closest('.w-popover')) return;

    if (IS_LIGHTBOX_WINDOW || !$('#wLightbox').hidden) {
      openLightboxContextMenu(e.clientX, e.clientY);
      return;
    }
    if (IS_CREATE_WINDOW || state.createOpen) {
      openCreateContextMenu(e.clientX, e.clientY);
      return;
    }
    if (IS_DETAIL_WINDOW) {
      openDetailContextMenu(e);
      return;
    }

    // Main Widget Window: adapt precisely to what the user right-clicked!
    const calBar = e.target.closest('.w-cal-bar[data-cal-task-id]');
    if (calBar) {
      const task = state.tasks.find(t => t.id === calBar.dataset.calTaskId);
      if (task) { openTaskContextMenu(task, e.clientX, e.clientY); return; }
    }
    const row = e.target.closest('.w-row[data-task-id]');
    if (row) {
      const task = state.tasks.find(t => t.id === row.dataset.taskId);
      if (task) { openTaskContextMenu(task, e.clientX, e.clientY); return; }
    }
    const calCell = e.target.closest('.w-cal-cell[data-cal-ymd]');
    if (calCell) {
      openCalendarCellContextMenu(calCell.dataset.calYmd, e.clientX, e.clientY);
      return;
    }
    openSurfaceContextMenu(e.clientX, e.clientY);
  }, true);

  $('#wCtxMenu').addEventListener('click', async e => {
    const meta = state.ctxMeta || {};
    const tid = state.ctxTaskId || meta.taskId || '';
    const task = (IS_DETAIL_WINDOW ? state.detailTask : state.tasks.find(t => t.id === tid)) || state.tasks.find(t => t.id === tid);

    const prioBtn = e.target.closest('[data-ctx-prio]');
    if (prioBtn && task) {
      const nextPrio = Number(prioBtn.dataset.ctxPrio || 0);
      closePopovers();
      try {
        await patchTaskSafely(task.id, { priority: nextPrio });
        await refreshState(false);
      } catch (err) { showToast('修改优先级失败：' + (err?.message || err)); }
      return;
    }

    const dueBtn = e.target.closest('[data-ctx-due]');
    if (dueBtn && task) {
      const nextDue = dueBtn.dataset.ctxDue;
      closePopovers();
      try {
        await patchTaskSafely(task.id, { due: nextDue });
        showToast(nextDue ? `已调整截止时间至 ${nextDue}` : '已清除截止时间');
        await refreshState(false);
      } catch (err) { showToast('修改日期失败：' + (err?.message || err)); }
      return;
    }

    const startBtn = e.target.closest('[data-ctx-start]');
    if (startBtn && task) {
      const nextStart = startBtn.dataset.ctxStart;
      closePopovers();
      try {
        await patchTaskSafely(task.id, { startAt: nextStart });
        showToast(nextStart ? `已设置开始日期为 ${nextStart}` : '已恢复为单天任务');
        await refreshState(false);
      } catch (err) { showToast('修改开始日期失败：' + (err?.message || err)); }
      return;
    }

    const actBtn = e.target.closest('[data-ctx-act]');
    if (!actBtn) return;
    const act = actBtn.dataset.ctxAct;

    if (act === 'delete' && task) {
      if (state.ctxDeleteArmedId !== task.id) {
        state.ctxDeleteArmedId = task.id;
        actBtn.classList.add('is-confirm-danger');
        actBtn.innerHTML = '<span>确认删除？（再次点击）</span>';
        return;
      }
      closePopovers();
      try {
        await callBackend('deleteTask', { taskId: task.id, syncRemote: true });
        if (IS_DETAIL_WINDOW || state.selectedTaskId === task.id) {
          state.selectedTaskId = '';
          callBackend('closeDesktopWidgetDetail').catch(() => {});
        }
        showToast(`已删除：「${task.title}」`);
        await refreshState(false);
      } catch (err) { showToast('删除失败：' + (err?.message || err)); }
      return;
    }

    if (act === 'pick-date' && task) {
      openDatePickerPopover(actBtn, 'ctx', task.due || '', task.id);
      return;
    }
    if (act === 'pick-start' && task) {
      openDatePickerPopover(actBtn, 'ctx-start', task.startAt || task.start || '', task.id);
      return;
    }

    const cx = state.ctxClickX;
    const cy = state.ctxClickY;
    closePopovers();

    try {
      // Calendar Cell & Main Surface Actions
      if (act === 'cal-new' && meta.ymd) {
        state.calSelectedYMD = meta.ymd;
        renderMainContent();
        openCreateModal(meta.ymd);
      } else if (act === 'cal-select' && meta.ymd) {
        state.calSelectedYMD = meta.ymd;
        const d = parseYMD(meta.ymd);
        if (d && (d.getFullYear() !== state.calYear || d.getMonth() !== state.calMonth)) {
          state.calYear = d.getFullYear();
          state.calMonth = d.getMonth();
        }
        renderMainContent();
      } else if (act === 'cal-today') {
        const now = new Date();
        state.calYear = now.getFullYear();
        state.calMonth = now.getMonth();
        state.calSelectedYMD = formatDateYMD(now);
        renderMainContent();
      } else if (act === 'cal-toggle-collapse') {
        state.calCollapsedWeek = !state.calCollapsedWeek;
        renderCalendar();
      } else if (act === 'new-task') {
        openCreateModal(normalizeMode(state.config.mode) === 'calendar' ? state.calSelectedYMD : '');
      } else if (act === 'toggle-search') {
        const next = !state.searchOpen;
        state.searchOpen = next;
        if ($('#wSearchWrap')) $('#wSearchWrap').hidden = !next;
        $('#wSearchBtn')?.classList.toggle('is-active', next);
        if (next) setTimeout(() => $('#wSearchInput')?.focus(), 15);
        else { state.searchQuery = ''; if ($('#wSearchInput')) $('#wSearchInput').value = ''; renderMainContent(); }
      } else if (act === 'switch-mode') {
        updateConfig({ mode: actBtn.dataset.nextMode || 'list' });
      } else if (act === 'toggle-done-group') {
        const next = !state.config.showCompleted;
        state.collapsed.done = !next;
        updateConfig({ showCompleted: next });
      } else if (act === 'toggle-lock') {
        updateConfig({ locked: !state.config.locked }, true);
        showToast(state.config.locked ? '已锁定桌面小组件位置' : '已解锁，可拖动移动与缩放');
      } else if (act === 'sync-now') {
        refreshState(true);
      } else if (act === 'open-main-home') {
        callBackend('focusMainTask', {}).catch(() => {});
      }
      // Detail Window Actions
      else if (act === 'copy-selection' && meta.selectedText) {
        await navigator.clipboard?.writeText(meta.selectedText);
        showToast('已复制选中文本');
      } else if (act === 'open-link' && meta.linkUrl) {
        callBackend('openExternalURL', { url: meta.linkUrl }).catch(() => {});
      } else if (act === 'copy-link' && meta.linkUrl) {
        await navigator.clipboard?.writeText(meta.linkUrl);
        showToast('已复制链接地址');
      } else if (act === 'detail-view-img' && meta.imgEl) {
        meta.imgEl.click();
      } else if (act === 'detail-edit' && task) {
        if (state.detailEditingDesc) {
          state.detailEditingDesc = false;
          state.detailEditPreview = false;
          renderDetailPane();
        } else {
          state.detailEditingDesc = true;
          state.detailEditPreview = false;
          state.detailHiddenAnchors = extractInternalDingTalkAnchors(task.description || '');
          state.detailDraftDesc = stripInternalDingTalkAnchors(task.description || '');
          renderDetailPane();
          $('#wDetailDescInput')?.focus();
        }
      } else if (act === 'detail-attach') {
        $('#wDetailAttachInput')?.click();
      } else if (act === 'detail-toggle' && task) {
        if (state.pendingToggleIds.has(task.id)) return;
        state.pendingToggleIds.add(task.id);
        try {
          if (isDoneTask(task)) {
            await callBackend('reopenTask', { taskId: task.id });
            showToast(`已恢复：「${task.title}」`);
          } else {
            playWidgetCompletionCelebration(cx, cy);
            await callBackend('closeTask', { taskId: task.id, syncRemote: true });
            showToast(`已完成：「${task.title}」`, task.id);
          }
          await loadDetailTask(task.id, state.detailSide, false);
        } finally { state.pendingToggleIds.delete(task.id); }
      } else if (act === 'detail-dispatch' && task) {
        if (await dispatchTaskToDefault(task.id)) {
          showToast('已派发给 AI 执行');
          await loadDetailTask(task.id, state.detailSide, false);
        }
      } else if (act === 'copy-desc' && task) {
        await navigator.clipboard?.writeText(stripInternalDingTalkAnchors(task.description || ''));
        showToast('已复制任务描述');
      } else if (act === 'detail-close') {
        callBackend('closeDesktopWidgetDetail').catch(() => {});
      }
      // Create Window Actions
      else if (act === 'create-ai') {
        runAiParse();
      } else if (act === 'create-md') {
        state.createMdMode = actBtn.dataset.md || 'edit';
        renderCreateMdMode();
      } else if (act === 'create-attach') {
        $('#wAttachFileInput')?.click();
      } else if (act === 'create-clear') {
        resetCreateForm();
        $('#wQuickTitle')?.focus();
        showToast('已清空表单内容');
      } else if (act === 'create-close') {
        closeCreateModal(false);
      }
      // Lightbox Window Actions
      else if (act === 'lb-in') { lbZoomBy(1.22); }
      else if (act === 'lb-out') { lbZoomBy(1 / 1.22); }
      else if (act === 'lb-fit') { lbResetView(); }
      else if (act === 'lb-rot') { lbRotateBy(90); }
      else if (act === 'lb-close') { closeLightbox(); }
      // Task Actions (Main Widget List / Agenda / Calendar Bar)
      else if (task) {
        if (act === 'detail') openTaskInCompanion(task.id);
        else if (act === 'pin') {
          await callBackend('togglePinTask', { taskId: task.id, pinned: !task.pinned, lean: true });
          showToast(task.pinned ? '已取消置顶' : '已置顶任务');
          await refreshState(false);
        } else if (act === 'shelve') {
          if (task.st === 'shelved') {
            await callBackend('unshelveTask', { taskId: task.id, lean: true });
            showToast(`已取消搁置：「${task.title}」`);
          } else {
            await callBackend('shelveTask', { taskId: task.id, lean: true });
            showToast(`已搁置：「${task.title}」`);
          }
          await refreshState(false);
        } else if (act === 'archive') {
          await callBackend('archiveTask', { taskId: task.id });
          if (state.selectedTaskId === task.id) {
            state.selectedTaskId = '';
            callBackend('closeDesktopWidgetDetail').catch(() => {});
          }
          showToast(`已归档：「${task.title}」`);
          await refreshState(false);
        } else if (act === 'copy-title') {
          await navigator.clipboard?.writeText(task.title || '');
          showToast('已复制任务标题');
        } else if (act === 'open') {
          await callBackend('focusMainTask', { taskId: task.id });
        } else if (act === 'dispatch') {
          if (await dispatchTaskToDefault(task.id)) {
            showToast('已派发给 AI 执行');
            await refreshState(false);
          }
        } else if (act === 'toggle') {
          if (state.pendingToggleIds.has(task.id)) return;
          state.pendingToggleIds.add(task.id);
          try {
            if (isDoneTask(task)) {
              await callBackend('reopenTask', { taskId: task.id });
              showToast(`已恢复：「${task.title}」`);
            } else {
              playWidgetCompletionCelebration(cx, cy);
              await Promise.all([
                callBackend('closeTask', { taskId: task.id, syncRemote: true }),
                new Promise(r => setTimeout(r, 170)),
              ]);
              showToast(`已完成：「${task.title}」`, task.id);
            }
            await refreshState(false);
          } finally {
            state.pendingToggleIds.delete(task.id);
          }
        }
      }
    } catch (err) { showToast('操作失败：' + (err?.message || err)); }
  });

  $('#wToastUndo').addEventListener('click', async () => {
    const tid = state.undoTaskId;
    if (!tid) return;
    $('#wToast').hidden = true;
    state.undoTaskId = '';
    try {
      await callBackend('reopenTask', { taskId: tid });
      await refreshState(false);
    } catch (err) { showToast('撤销失败：' + (err?.message || err)); }
  });

  document.addEventListener('pointerdown', e => {
    const insidePopover = e.target.closest('.w-popover');
    const insideTrigger = e.target.closest('#wViewBtn, #wMoreBtn, #wCalMonthBtn, #wQuickDatePickBtn, #wQuickStartPickBtn, #wDetailDatePickBtn, #wDetailStartPickBtn');
    if (!insidePopover && !insideTrigger) closePopovers();
  }, true);

  window.addEventListener('blur', () => closePopovers());

  document.addEventListener('keydown', e => {
    if (!$('#wLightbox').hidden || IS_LIGHTBOX_WINDOW) {
      if (e.key === 'Escape') { closeLightbox(); return; }
      if (!e.ctrlKey && !e.metaKey && !e.altKey) {
        if (e.key === '+' || e.key === '=') { e.preventDefault(); lbZoomBy(1.22); return; }
        if (e.key === '-' || e.key === '_') { e.preventDefault(); lbZoomBy(1 / 1.22); return; }
        if (e.key === '0') { e.preventDefault(); lbResetView(); return; }
        if (e.key.toLowerCase() === 'r') { e.preventDefault(); lbRotateBy(90); return; }
        if (e.key.toLowerCase() === 'l') { e.preventDefault(); lbRotateBy(-90); return; }
        if (e.key === 'ArrowLeft' && state.lbImages.length > 1) { e.preventDefault(); showLightboxAt(state.lbIndex - 1); return; }
        if (e.key === 'ArrowRight' && state.lbImages.length > 1) { e.preventDefault(); showLightboxAt(state.lbIndex + 1); return; }
      }
      if (IS_LIGHTBOX_WINDOW) return;
    }
    if (e.key === 'Escape') {
      if (!$('#wDatePopover').hidden || !$('#wYmPopover').hidden || !$('#wViewMenu').hidden || !$('#wMoreMenu').hidden || !$('#wCtxMenu').hidden) {
        closePopovers();
        return;
      }
      if (IS_CREATE_WINDOW) {
        closeCreateModal(false);
        return;
      }
      if (IS_DETAIL_WINDOW) {
        if (state.detailEditingDesc) {
          state.detailEditingDesc = false;
          state.detailEditPreview = false;
          renderDetailPane();
        } else {
          callBackend('closeDesktopWidgetDetail').catch(() => {});
        }
        return;
      }
      if (state.searchOpen) {
        state.searchOpen = false;
        state.searchQuery = '';
        if ($('#wSearchWrap')) $('#wSearchWrap').hidden = true;
        if ($('#wSearchInput')) $('#wSearchInput').value = '';
        $('#wSearchBtn')?.classList.remove('is-active');
        renderMainContent();
        return;
      }
      if (state.createOpen) { closeCreateModal(false); return; }
      if (state.selectedTaskId) {
        state.selectedTaskId = '';
        renderMainContent();
        callBackend('closeDesktopWidgetDetail').catch(() => {});
      }
      return;
    }
    if (!IS_DETAIL_WINDOW && !IS_CREATE_WINDOW && (e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'n') {
      e.preventDefault();
      openCreateModal(normalizeMode(state.config.mode) === 'calendar' ? state.calSelectedYMD : '');
    }
    if (!IS_DETAIL_WINDOW && !IS_CREATE_WINDOW && (e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'f') {
      e.preventDefault();
      state.searchOpen = true;
      if ($('#wSearchWrap')) $('#wSearchWrap').hidden = false;
      $('#wSearchBtn')?.classList.add('is-active');
      setTimeout(() => {
        const inp = $('#wSearchInput');
        inp?.focus();
        inp?.select?.();
      }, 15);
    }
  });

  // Real-time Backend Events
  window.__starhelmEvent = (event, payload) => {
    if (event === 'widget:opacity' && payload && payload.opacity != null) {
      const op = Math.max(55, Math.min(100, Number(payload.opacity) || 90));
      state.config.opacity = op;
      document.documentElement.style.setProperty('--w-opacity', (op / 100).toFixed(2));
      return;
    }
    if (event === 'widget:config' && payload) {
      const prev = state.config || {};
      const next = {
        ...prev,
        ...payload,
        view: normalizeTimeView(payload.view ?? prev.view),
        statusFilter: normalizeStatusFilter(payload.statusFilter ?? prev.statusFilter),
        mode: normalizeMode(payload.mode ?? prev.mode),
        fontSize: normalizeFontSize(payload.fontSize ?? prev.fontSize),
        themeMode: normalizeThemeMode(payload.themeMode ?? prev.themeMode),
        drawerWidth: clampDrawerWidth(payload.drawerWidth ?? prev.drawerWidth),
      };
      const layoutChanged = next.view !== prev.view
        || next.statusFilter !== prev.statusFilter
        || next.mode !== prev.mode
        || Boolean(next.showCompleted) !== Boolean(prev.showCompleted)
        || next.fontSize !== prev.fontSize;
      state.config = next;
      if (payload.colorMode) state.colorMode = payload.colorMode;
      applyConfigUI();
      if (!IS_DETAIL_WINDOW && !IS_CREATE_WINDOW && !IS_LIGHTBOX_WINDOW && layoutChanged) {
        if (state.calDragging) state.pendingRefreshAfterDrag = true;
        else renderMainContent();
      }
      return;
    }
    if (event === 'widget:create-open' && IS_CREATE_WINDOW) {
      const p = payload || {};
      if (p.fontSize) state.config.fontSize = normalizeFontSize(p.fontSize);
      if (p.themeMode) state.config.themeMode = normalizeThemeMode(p.themeMode);
      if (p.colorMode) state.colorMode = p.colorMode;
      if (p.opacity != null) state.config.opacity = Math.max(55, Math.min(100, Number(p.opacity) || 90));
      applyConfigUI();
      openCreateModal(String(p.presetDue || ''), String(p.presetStart || ''));
      return;
    }
    if (event === 'widget:lightbox-open' && IS_LIGHTBOX_WINDOW && payload) {
      if (payload.colorMode) document.documentElement.dataset.mode = payload.colorMode;
      const imgs = Array.isArray(payload.images) ? payload.images : [];
      if (imgs.length) {
        state.lbImages = imgs;
        showLightboxAt(Number(payload.index || 0));
      }
      return;
    }
    if (event === 'widget:lightbox-closed' && IS_LIGHTBOX_WINDOW) {
      clearLightboxMediaState();
      return;
    }
    if (event === 'widget:detail-open' && IS_DETAIL_WINDOW && payload?.taskId) {
      loadDetailTask(payload.taskId, payload.side || 'right', true);
      return;
    }
    if (event === 'widget:detail-closed') {
      if (IS_DETAIL_WINDOW) {
        clearTimeout(state.refreshTimer);
        state.refreshTimer = null;
        closePopovers();
        state.selectedTaskId = '';
        state.detailTask = null;
        state.detailEditingDesc = false;
        state.detailEditPreview = false;
        state.detailDraftDesc = '';
        state.detailHiddenAnchors = '';
        state.lastDetailRenderKey = '';
        state.attPreviewCache = {};
        if ($('#wDetailBody')) $('#wDetailBody').innerHTML = '';
        if ($('#wDetailBadges')) $('#wDetailBadges').innerHTML = '';
        if ($('#wDetailFoot')) $('#wDetailFoot').innerHTML = '';
      } else if (state.selectedTaskId) {
        state.selectedTaskId = '';
        renderMainContent();
      }
      return;
    }
    if (event === 'state:changed' || event === 'tasks:incoming' || event === 'task:due-reminder') {
      scheduleRefresh();
    }
  };

  if (Array.isArray(window.__starhelmEventBacklog)) {
    const backlog = window.__starhelmEventBacklog.splice(0);
    for (const item of backlog) {
      if (item?.event) window.__starhelmEvent(item.event, item.payload);
    }
  }
  if (!IS_LIGHTBOX_WINDOW) {
    refreshState(false);
  }
})();
