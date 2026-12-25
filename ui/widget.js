(() => {
  'use strict';

  const $ = sel => document.querySelector(sel);
  const PANE_MODE = new URLSearchParams(window.location.search).get('pane') || 'main';
  const IS_DETAIL_WINDOW = PANE_MODE === 'detail';
  const IS_CREATE_WINDOW = PANE_MODE === 'create';
  const IS_LIGHTBOX_WINDOW = PANE_MODE === 'lightbox';
  const IS_DISPATCH_WINDOW = PANE_MODE === 'dispatch';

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
    syncStatus: null,
    selfHostId: '',
    selfHostName: '',
    peers: [],
    detailTargetHostId: '',
    tasks: [],
    stateVersion: 0,
    holidaysVersion: 0,
    peerSig: '',
    lastRenderedClockKey: '',
    lastStatusBarSig: '',
    lastListSig: '',
    lastCalSig: '',
    lastDetailSig: '',
    inlineImgCacheRev: 0,
    holidaysSig: '',
    defaultStationId: '',
    selectedTaskIds: new Set(),
    dispatchState: { taskIds: [], titles: [], stations: [], mode: 'drag', hoveredStationId: '', busy: false },
    preflightState: null,
    preflightExpanded: false,
    dispatchSeq: 0,
    configPatchSeq: 0,
    configPatchInFlight: 0,
    configQueuedPatch: null,
    createFromFileDrop: false,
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
    refreshReqSeq: 0,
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
    pendingDispatchIds: new Set(),
    opacitySyncTimer: null,
    lastDetailRenderKey: '',
    // Task Detail state (used in detail window & highlight in main window)
    selectedTaskId: '',
    detailTask: null,
    detailReqSeq: 0,
    detailLoading: false,
    detailRenderDeferred: false,
    detailEditingDesc: false,
    detailSavingDesc: false,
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
    imeComposing: false,
    lastCompositionEndAt: 0,
  };

  document.addEventListener('compositionstart', () => {
    state.imeComposing = true;
  }, true);
  const clearWidgetImeState = e => {
    if (e?.type === 'compositionend') {
      state.lastCompositionEndAt = performance.now();
    }
    state.imeComposing = false;
  };
  document.addEventListener('compositionend', clearWidgetImeState, true);
  document.addEventListener('compositioncancel', clearWidgetImeState, true);
  window.addEventListener('blur', clearWidgetImeState);

  function isWidgetImeBlocked(e) {
    if (!e) return false;
    if (e.isComposing || state.imeComposing || e.keyCode === 229) return true;
    if (e.key === 'Enter' && (performance.now() - (state.lastCompositionEndAt || 0)) < 60) return true;
    return false;
  }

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
    if (v === 'sm' || v === 'small') return 'sm';
    if (v === 'lg' || v === 'large') return 'lg';
    if (v === 'xl' || v === 'xlarge') return 'xl';
    return 'md';
  }

  function normalizeThemeMode(raw) {
    const v = String(raw || '').toLowerCase().trim();
    if (v === 'dark' || v === 'light') return v;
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

  let _todayCtxCache = null;
  let _todayCtxCacheAt = 0;
  function getTodayDateCtx() {
    const nowMs = Date.now();
    if (_todayCtxCache && nowMs - _todayCtxCacheAt < 15000) return _todayCtxCache;
    const now = new Date(nowMs);
    const todayYMD = formatDateYMD(now);
    const tomYMD = formatDateYMD(addDays(now, 1));
    const weekEndYMD = formatDateYMD(addDays(now, 6));
    _todayCtxCache = { todayYMD, tomYMD, weekEndYMD };
    _todayCtxCacheAt = nowMs;
    return _todayCtxCache;
  }

  function computeTaskDateSpan(t) {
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

  function ensureWidgetTaskTiming(t, todayYMD) {
    if (!t) return null;
    const dayKey = todayYMD || getTodayDateCtx().todayYMD;
    const key = `${t.start || t.startAt || ''}\x00${t.due || ''}\x00${dayKey}`;
    if (t._spanKey === key) return t._span;
    const span = computeTaskDateSpan(t);
    const dueInfo = span?.dueInfo || parseDueInfo(t.due);
    t._span = span;
    t._dueInfo = dueInfo;
    t._dueMs = dueInfo ? dueInfo.date.getTime() : 0;
    t._spanKey = key;
    return span;
  }

  function hydrateWidgetTasks(tasks) {
    if (!Array.isArray(tasks)) return [];
    const { todayYMD } = getTodayDateCtx();
    for (let i = 0; i < tasks.length; i++) {
      ensureWidgetTaskTiming(tasks[i], todayYMD);
    }
    return tasks;
  }

  function getTaskDateSpan(t) {
    if (!t) return null;
    return ensureWidgetTaskTiming(t, getTodayDateCtx().todayYMD);
  }

  function getTaskDueMs(t) {
    if (!t) return 0;
    ensureWidgetTaskTiming(t, getTodayDateCtx().todayYMD);
    return t._dueMs || 0;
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

  function matchesTimeScope(t, viewId, dateCtx) {
    if (viewId === 'all') return true;
    const ctx = dateCtx || getTodayDateCtx();
    const span = ensureWidgetTaskTiming(t, ctx.todayYMD);
    const info = span?.dueInfo || null;
    if (!info) {
      if (t.st === 'done' && viewId === 'today' && isLocalTodayIso(t.completedAt || t.updatedAt)) return true;
      return false;
    }
    const { todayYMD, tomYMD, weekEndYMD } = ctx;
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
      const da = getTaskDueMs(a);
      const db = getTaskDueMs(b);
      if (da && db && da !== db) return da - db;
      if (da && !db) return -1;
      if (!da && db) return 1;
      return String(b.updatedAt || '').localeCompare(String(a.updatedAt || ''));
    });
  }

  function getTimeBuckets(viewId, statusId) {
    const dateCtx = getTodayDateCtx();
    const matched = state.tasks.filter(t => matchesTimeScope(t, viewId, dateCtx) && matchesStatusFilter(t, statusId) && matchesSearchQuery(t));
    const overdue = [];
    const primary = [];
    const undated = [];
    for (const t of matched) {
      ensureWidgetTaskTiming(t, dateCtx.todayYMD);
      const info = t._dueInfo || null;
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
    const dateCtx = getTodayDateCtx();
    let scoped;
    if (mode === 'calendar') {
      const monthStart = `${state.calYear}-${pad2(state.calMonth + 1)}-01`;
      const lastDay = new Date(state.calYear, state.calMonth + 1, 0).getDate();
      const monthEnd = `${state.calYear}-${pad2(state.calMonth + 1)}-${pad2(lastDay)}`;
      scoped = state.tasks.filter(t => {
        if (!matchesSearchQuery(t)) return false;
        const span = ensureWidgetTaskTiming(t, dateCtx.todayYMD);
        return span && span.startYmd <= monthEnd && span.endYmd >= monthStart;
      });
    } else {
      const viewId = normalizeTimeView(state.config.view);
      scoped = state.tasks.filter(t => matchesTimeScope(t, viewId, dateCtx) && matchesSearchQuery(t));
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
    const res = await callBackend('editTask', req);
    if (!res?.task && res?.syncError) {
      throw new Error(res.syncError);
    }
    if (res?.task) {
      const idx = Array.isArray(state.tasks) ? state.tasks.findIndex(t => t && t.id === res.task.id) : -1;
      if (idx >= 0) {
        const prev = state.tasks[idx];
        const nextTask = {
          ...prev,
          title: res.task.title !== undefined ? res.task.title : prev.title,
          start: res.task.startAt !== undefined ? (res.task.startAt || '') : prev.start,
          startAt: res.task.startAt !== undefined ? (res.task.startAt || '') : prev.startAt,
          due: res.task.due !== undefined ? (res.task.due || '') : prev.due,
          priority: res.task.priority !== undefined ? Number(res.task.priority || 0) : prev.priority,
          tags: Array.isArray(res.task.tags) ? res.task.tags : prev.tags,
          updatedAt: res.task.updatedAt || prev.updatedAt,
        };
        delete nextTask._spanKey;
        state.tasks[idx] = nextTask;
      }
      if (state.detailTask && state.detailTask.id === res.task.id) {
        state.detailTask = res.task;
      }
      if (res?.syncError) {
        showToast(`本地已保存，远端同步失败：${res.syncError}`);
      }
    }
    return res;
  }

  function applyConfigUI() {
    const cfg = state.config || {};
    document.documentElement.dataset.mode = resolveEffectiveColorMode();
    document.documentElement.dataset.fs = normalizeFontSize(cfg.fontSize);

    const opacity = Math.max(55, Math.min(100, Number(cfg.opacity) || 90));
    document.documentElement.style.setProperty('--w-opacity', (opacity / 100).toFixed(2));
    $('#widgetShell')?.classList.toggle('is-locked', Boolean(cfg.locked));

    if (IS_DETAIL_WINDOW || IS_CREATE_WINDOW || IS_LIGHTBOX_WINDOW || IS_DISPATCH_WINDOW) return;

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
      const isActive = btn.dataset.mode === wMode;
      btn.classList.toggle('active', isActive);
      if (btn.getAttribute('role') === 'tab') {
        btn.setAttribute('aria-selected', isActive ? 'true' : 'false');
      }
    });
    $('#wViewBtn').hidden = wMode === 'calendar';
    $('#wCalNav').hidden = wMode !== 'calendar';
    $('#wList').hidden = wMode === 'calendar';
    $('#wCalWrap').hidden = wMode !== 'calendar';
    syncQuickTriggerLabel();

    const showDoneCheck = $('#wShowDoneCheck');
    if (showDoneCheck) showDoneCheck.classList.toggle('is-on', Boolean(cfg.showCompleted));
    syncMultiSelectUI();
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
    const sig = `${cur}|${visibleFilters.map(st => `${st.id}:${counts[st.id] ?? 0}`).join(',')}`;
    if (sig === state.lastStatusBarSig && bar.childElementCount > 0) return;
    state.lastStatusBarSig = sig;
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

  const W_MONITOR_SVG = '<svg class="w-rhb-ico" width="10.5" height="10.5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="2" y="3" width="20" height="14" rx="2"/><path d="M8 21h8M12 17v4"/></svg>';

  function getWidgetPeersList(overridePeers) {
    if (Array.isArray(overridePeers)) return overridePeers;
    if (Array.isArray(state.peers) && state.peers.length) return state.peers;
    if (Array.isArray(state.syncStatus?.peers)) return state.syncStatus.peers;
    return [];
  }

  function getWidgetSelfHostId(overrideSelfId) {
    return String(overrideSelfId || state.selfHostId || state.syncStatus?.hostId || '').trim();
  }

  function resolveWidgetHostName(hostId, fallbackName = '') {
    const hid = String(hostId || '').trim();
    const fb = String(fallbackName || '').trim();
    if (!hid) return fb;
    const hidLower = hid.toLowerCase();
    const ss = state.syncStatus;

    // 1) state.syncStatus?.memberAliases
    const aliases = ss?.memberAliases;
    if (aliases && typeof aliases === 'object') {
      for (const [k, v] of Object.entries(aliases)) {
        if (String(k || '').trim().toLowerCase() === hidLower) {
          const clean = String(v || '').trim();
          if (clean) return clean;
        }
      }
    }

    // 2) state.syncStatus?.members (customName)
    const members = Array.isArray(ss?.members) ? ss.members : [];
    const mem = members.find(m => String(m?.hostId || '').trim().toLowerCase() === hidLower) || null;
    const memCustom = String(mem?.customName || '').trim();
    if (memCustom) return memCustom;

    // 3) state.peers / state.syncStatus?.peers (hostName)
    const peers = getWidgetPeersList();
    const peer = peers.find(p => String(p?.hostId || '').trim().toLowerCase() === hidLower) || null;
    const peerName = String(peer?.hostName || '').trim();
    if (peerName) return peerName;

    // 4) self hostName
    const selfId = getWidgetSelfHostId('');
    if (selfId && hidLower === selfId.toLowerCase()) {
      const selfName = String(ss?.hostName || state.selfHostName || '').trim();
      if (selfName) return selfName;
    }

    // 5) fallbackName (e.g. t.ownerHostName)
    if (fb) return fb;

    // 6) member.hostName
    const memName = String(mem?.hostName || '').trim();
    if (memName) return memName;

    return hid;
  }

  function getWidgetSelfHostName(overrideSelfName, overrideSelfId) {
    const selfId = getWidgetSelfHostId(overrideSelfId);
    const fb = String(overrideSelfName || state.selfHostName || state.syncStatus?.hostName || '本机').trim() || '本机';
    return (selfId ? resolveWidgetHostName(selfId, fb) : fb) || '本机';
  }

  function getWidgetDispatchHosts(overridePeers, overrideSelfId, overrideSelfName) {
    const selfId = getWidgetSelfHostId(overrideSelfId);
    const selfName = getWidgetSelfHostName(overrideSelfName, selfId);
    const rawPeers = getWidgetPeersList(overridePeers);
    const remoteDesktop = rawPeers.filter(p => {
      if (!p || !p.hostId) return false;
      const pid = String(p.hostId).trim();
      if (!pid) return false;
      if (selfId && pid.toLowerCase() === selfId.toLowerCase()) return false;
      const role = String(p.role || '').trim().toLowerCase();
      if (role === 'mobile' || role === 'mobile_client') return false;
      return true;
    });
    if (!remoteDesktop.length) return [];
    let localActiveRuns = 0;
    const localStations = Array.isArray(state.preflightState?.stations) ? state.preflightState.stations : [];
    if (Array.isArray(state.tasks) && state.tasks.length > 0) {
      for (const tk of state.tasks) {
        if (!tk || (tk.st !== 'running' && tk.st !== 'needs_me')) continue;
        const oid = String(tk.ownerHostId || '').trim();
        if (!oid || (selfId && oid.toLowerCase() === selfId.toLowerCase())) {
          localActiveRuns++;
        }
      }
    } else if (localStations.length > 0) {
      for (const st of localStations) {
        localActiveRuns += Math.max(0, Number(st?.runningCount || 0));
      }
    }
    const localMaxConc = Math.max(1, Number(state.syncStatus?.maxConcurrency || 4));
    const localLoadText = localActiveRuns > 0 ? `${localActiveRuns}/${localMaxConc}` : '空闲';
    const selfItem = {
      hostId: selfId,
      hostName: selfName,
      isSelf: true,
      online: true,
      connectEnabled: true,
      reachable: true,
      activeRuns: localActiveRuns,
      maxConcurrency: localMaxConc,
      loadText: localLoadText,
      readyStations: [],
      repoEntries: [],
    };
    const remotes = remoteDesktop.map(p => {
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
      const rawEntries = Array.isArray(p.repoEntries) ? p.repoEntries : [];
      const rawMapped = Array.isArray(p.mappedRepos) ? p.mappedRepos : [];
      const repoEntries = rawEntries.length
        ? rawEntries.filter(r => r && r.canonicalId).map(r => ({ canonicalId: String(r.canonicalId).trim(), name: String(r.name || r.canonicalId).trim() }))
        : rawMapped.filter(Boolean).map(cid => ({ canonicalId: String(cid).trim(), name: String(cid).split('/').pop() || String(cid) }));
      return {
        hostId: String(p.hostId).trim(),
        hostName: resolveWidgetHostName(p.hostId, p.hostName) || String(p.hostName || p.hostId).trim(),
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
      };
    });
    remotes.sort((a, b) => {
      if (a.reachable !== b.reachable) return a.reachable ? -1 : 1;
      if (a.reachable && b.reachable && a._loadRatio !== b._loadRatio) return a._loadRatio - b._loadRatio;
      if (a.online !== b.online) return a.online ? -1 : 1;
      return a.hostName.localeCompare(b.hostName);
    });
    return [selfItem, ...remotes];
  }

  function isRemoteHostDispatchReady(host) {
    return !Array.isArray(host?.readyStations)
      || host.readyStations.length === 0
      || host.readyStations.some(s => s && s.ready !== false);
  }

  function canDispatchTask(task, opts = {}) {
    if (!task || isDoneTask(task) || task.st !== 'inbox') return false;
    const hosts = Array.isArray(opts.hosts) ? opts.hosts : getWidgetDispatchHosts();
    const onlineRemoteHosts = hosts.filter(h => !h.isSelf && h.reachable);
    const targetHostId = String(opts.targetHostId || '').trim();
    const curRemoteHostObj = targetHostId
      ? onlineRemoteHosts.find(h => h.hostId === targetHostId)
      : null;
    return Boolean(
      curRemoteHostObj
        ? isRemoteHostDispatchReady(curRemoteHostObj)
        : (state.defaultStationId || onlineRemoteHosts.some(isRemoteHostDispatchReady))
    );
  }

  function getWidgetRemoteHostBadgeInfo(t) {
    if (!t) return null;
    const selfId = getWidgetSelfHostId('');
    const peers = getWidgetPeersList();
    const findPeer = hid => peers.find(p => String(p?.hostId || '').trim().toLowerCase() === hid.toLowerCase()) || null;

    const ownerId = String(t.ownerHostId || '').trim();
    if (ownerId && (!selfId || ownerId.toLowerCase() !== selfId.toLowerCase())) {
      const peer = findPeer(ownerId);
      const hostName = resolveWidgetHostName(ownerId, t.ownerHostName);
      const online = peer ? Boolean(peer.online) : true;
      const connectEnabled = peer ? (peer.connectEnabled !== false) : true;
      const reachable = Boolean(online && connectEnabled);
      return {
        kind: 'owner',
        hostId: ownerId,
        hostName,
        online,
        reachable,
        label: hostName,
        title: `由「${hostName}」执行（${!online ? '当前离线' : (reachable ? '在线' : '未开直连')}）`,
      };
    }

    const targetId = String(t.targetHostId || t.scheduledDispatch?.targetHostId || '').trim();
    if (targetId && t.st === 'inbox' && (!selfId || targetId.toLowerCase() !== selfId.toLowerCase())) {
      const peer = findPeer(targetId);
      const hostName = resolveWidgetHostName(targetId, peer?.hostName);
      const online = peer ? Boolean(peer.online) : true;
      const connectEnabled = peer ? (peer.connectEnabled !== false) : true;
      const reachable = Boolean(online && connectEnabled);
      return {
        kind: 'target',
        hostId: targetId,
        hostName,
        online,
        reachable,
        label: '→ ' + hostName,
        title: `计划在「${hostName}」执行${!online ? '（当前离线）' : (!reachable ? '（未开直连）' : '')}`,
      };
    }
    return null;
  }

  function renderWidgetRemoteHostBadge(t, compact = true) {
    const info = getWidgetRemoteHostBadgeInfo(t);
    if (!info) return '';
    const toneCls = !info.online ? 'is-offline' : (info.reachable ? 'is-online' : 'is-amber');
    const kindCls = info.kind === 'target' ? 'is-target' : 'is-owner';
    return `<span class="w-remote-host-badge ${toneCls} ${kindCls}${compact ? ' is-compact' : ''}" title="${esc(info.title)}"><i class="w-rhb-dot" aria-hidden="true"></i>${W_MONITOR_SVG}<span class="w-rhb-name">${esc(info.label)}</span>${!info.online ? '<span class="w-rhb-state">离线</span>' : ''}</span>`;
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
    const isMultiSel = state.selectedTaskIds.has(t.id);
    return `
      <div class="w-row ${done ? 'is-done' : ''} ${isSel ? 'is-selected' : ''} ${isMultiSel ? 'is-multi-selected' : ''}" data-task-id="${esc(t.id)}" role="listitem">
        <button type="button" class="w-cb ${prioClass(t.priority)} ${done ? 'is-checked' : ''}" data-toggle-id="${esc(t.id)}" data-done="${done ? '1' : '0'}" aria-label="${done ? '恢复待办' : '完成待办'}">
          ${done ? '<svg width="10" height="10" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="3" stroke-linecap="round" stroke-linejoin="round"><path d="M20 6 9 17l-5-5"/></svg>' : ''}
        </button>
        <div class="w-row-main">
          ${t.pinned ? '<span class="w-pin-ic" title="已置顶">★</span>' : ''}
          <span class="w-row-title" title="${esc(t.title)}">${esc(t.title)}</span>
          ${!done ? statusBadgeHtml(t.st, false) : ''}
          ${renderWidgetRemoteHostBadge(t, true)}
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
    if (IS_CREATE_WINDOW || IS_LIGHTBOX_WINDOW || IS_DISPATCH_WINDOW) return;
    renderStatusBar();
    if (!$('#wViewMenu')?.hidden) renderViewMenu();
    syncQuickTriggerLabel();
    const wMode = normalizeMode(state.config.mode);
    if (wMode === 'calendar') renderCalendar();
    else renderList();
  }

  function widgetTaskRenderSig(t) {
    const rh = getWidgetRemoteHostBadgeInfo(t);
    const rhSig = rh ? `${rh.kind}:${rh.hostId}:${rh.hostName}:${rh.online ? 1 : 0}:${rh.reachable ? 1 : 0}` : '';
    return `${t.id}:${t.st}:${t.title || ''}:${t.priority || 0}:${t.pinned ? 1 : 0}:${t.due || ''}:${t.start || t.startAt || ''}:${t.srcLbl || ''}:${t.source || ''}:${t.updatedAt || ''}:${rhSig}`;
  }

  function renderList() {
    const viewId = normalizeTimeView(state.config.view);
    const statusId = normalizeStatusFilter(state.config.statusFilter);
    const viewDef = TIME_VIEWS.find(v => v.id === viewId) || TIME_VIEWS[0];
    const stDef = STATUS_FILTERS.find(s => s.id === statusId) || STATUS_FILTERS[0];
    const titleEl = $('#wViewTitle');
    if (titleEl && titleEl.textContent !== viewDef.label) titleEl.textContent = viewDef.label;

    const { overdue, primary, undated, done } = getTimeBuckets(viewId, statusId);
    const totalCount = overdue.length + primary.length + undated.length;
    const cntBadge = $('#wSearchCount');
    if (cntBadge) {
      const hasQ = Boolean(String(state.searchQuery || '').trim());
      cntBadge.hidden = !hasQ;
      if (hasQ) cntBadge.textContent = `${totalCount} 项`;
    }
    renderFooterStatus(`共 ${totalCount} 项`);

    const listEl = $('#wList');
    const dateCtx = getTodayDateCtx();
    const collapsedSig = Object.keys(state.collapsed).filter(k => state.collapsed[k]).sort().join(',');
    const multiSelSig = state.selectedTaskIds.size > 0 ? [...state.selectedTaskIds].sort().join(',') : '';
    const listSig = [
      viewId, statusId, dateCtx.todayYMD, state.searchQuery || '', collapsedSig,
      state.selectedTaskId || '', multiSelSig, state.defaultStationId || '',
      state.config.showCompleted ? 1 : 0, state.didaEnabled ? 1 : 0,
      overdue.map(widgetTaskRenderSig).join(','),
      primary.map(widgetTaskRenderSig).join(','),
      undated.map(widgetTaskRenderSig).join(','),
      (statusId !== 'done' && state.config.showCompleted) ? done.map(widgetTaskRenderSig).join(',') : '',
    ].join('\u001f');
    if (listSig === state.lastListSig && listEl && listEl.childElementCount > 0) return;
    state.lastListSig = listSig;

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
        ? '暂无待办'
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

  // ── Chinese Lunar Calendar, 24 Solar Terms & Statutory Holiday Engine (Zero-Dep, Cached) ──
  const SOLAR_TERM_NAMES = [
    '小寒', '大寒', '立春', '雨水', '惊蛰', '春分',
    '清明', '谷雨', '立夏', '小满', '芒种', '夏至',
    '小暑', '大暑', '立秋', '处暑', '白露', '秋分',
    '寒露', '霜降', '立冬', '小雪', '大雪', '冬至',
  ];
  const SOLAR_TERM_OFFSETS = [
    0, 21208, 42467, 63836, 85337, 107014,
    128867, 150921, 173149, 195551, 218072, 240693,
    263343, 285989, 308563, 331033, 353350, 375494,
    397447, 419210, 440795, 462224, 483532, 504758,
  ];
  const LUNAR_DAY_CN = [
    '', '初一', '初二', '初三', '初四', '初五', '初六', '初七', '初八', '初九', '初十',
    '十一', '十二', '十三', '十四', '十五', '十六', '十七', '十八', '十九', '二十',
    '廿一', '廿二', '廿三', '廿四', '廿五', '廿六', '廿七', '廿八', '廿九', '三十',
  ];
  const SOLAR_HOLIDAYS_MAJOR = {
    '01-01': '元旦',
    '05-01': '劳动节',
    '10-01': '国庆节',
  };
  const SOLAR_FESTIVALS = {
    '02-14': '情人节',
    '03-08': '妇女节',
    '04-01': '愚人节',
    '05-04': '青年节',
    '06-01': '儿童节',
    '07-01': '建党节',
    '08-01': '建军节',
    '09-10': '教师节',
    '12-24': '平安夜',
    '12-25': '圣诞节',
  };
  const LUNAR_HOLIDAYS_MAJOR = {
    '正月-1': '春节',
    '五月-5': '端午',
    '八月-15': '中秋',
  };
  const LUNAR_FESTIVALS = {
    '正月-15': '元宵',
    '二月-2': '龙抬头',
    '七月-7': '七夕',
    '七月-15': '中元',
    '九月-9': '重阳',
    '腊月-8': '腊八',
    '腊月-23': '小年',
  };
  // China State Council statutory holidays ('off') & makeup workdays ('work') for 2025-2027
  const CN_STATUTORY_DAYS = (() => {
    const m = Object.create(null);
    const mark = (arr, kind) => { for (const d of arr) m[d] = kind; };
    const range = (y, mo, d1, d2, kind) => {
      for (let d = d1; d <= d2; d++) m[`${y}-${pad2(mo)}-${pad2(d)}`] = kind;
    };
    // 2025
    mark(['2025-01-01'], 'off');
    range(2025, 1, 28, 31, 'off'); range(2025, 2, 1, 4, 'off');
    mark(['2025-01-26', '2025-02-08'], 'work');
    range(2025, 4, 4, 6, 'off');
    range(2025, 5, 1, 5, 'off'); mark(['2025-04-27'], 'work');
    mark(['2025-05-31', '2025-06-01', '2025-06-02'], 'off');
    range(2025, 10, 1, 8, 'off'); mark(['2025-09-28', '2025-10-11'], 'work');
    // 2026 official State Council schedule
    range(2026, 1, 1, 3, 'off'); mark(['2026-01-04'], 'work');
    range(2026, 2, 15, 23, 'off'); mark(['2026-02-14', '2026-02-28'], 'work');
    range(2026, 4, 4, 6, 'off');
    range(2026, 5, 1, 5, 'off'); mark(['2026-05-09'], 'work');
    range(2026, 6, 19, 21, 'off');
    range(2026, 9, 25, 27, 'off');
    range(2026, 10, 1, 7, 'off'); mark(['2026-09-20', '2026-10-10'], 'work');
    return m;
  })();

  // Astronomical midnight-CST corrections for solar terms near 23:45-00:15 Beijing Time
  const SOLAR_TERM_OVERRIDES = {
    '2026': { '06-05': '芒种', '06-06': '' },
  };

  let _lunarFmt = null;
  try {
    _lunarFmt = new Intl.DateTimeFormat('zh-CN-u-ca-chinese', { month: 'long', day: 'numeric' });
  } catch {
    _lunarFmt = null;
  }
  const _solarTermYearCache = new Map();
  const _calDayMetaCache = new Map();

  function applyDynamicHolidays(daysMap) {
    if (!daysMap || typeof daysMap !== 'object') return false;
    let changed = false;
    for (const [ymd, rawKind] of Object.entries(daysMap)) {
      if (!/^\d{4}-\d{2}-\d{2}$/.test(ymd)) continue;
      const k = rawKind === 'rest' ? 'off' : rawKind;
      if (k !== 'off' && k !== 'work') continue;
      if (CN_STATUTORY_DAYS[ymd] !== k) {
        CN_STATUTORY_DAYS[ymd] = k;
        changed = true;
      }
    }
    if (changed) _calDayMetaCache.clear();
    return changed;
  }

  function getSolarTermForDay(year, month1, day) {
    let yearMap = _solarTermYearCache.get(year);
    if (!yearMap) {
      yearMap = Object.create(null);
      for (let i = 0; i < 24; i++) {
        const ms = 31556925974.7 * (year - 1900) + SOLAR_TERM_OFFSETS[i] * 60000 + Date.UTC(1900, 0, 6, 2, 5);
        const dt = new Date(ms);
        const m1 = Math.floor(i / 2) + 1;
        yearMap[`${pad2(m1)}-${pad2(dt.getUTCDate())}`] = SOLAR_TERM_NAMES[i];
      }
      const ov = SOLAR_TERM_OVERRIDES[String(year)];
      if (ov) {
        for (const [k, v] of Object.entries(ov)) {
          if (v) yearMap[k] = v;
          else delete yearMap[k];
        }
      }
      if (_solarTermYearCache.size > 16) _solarTermYearCache.clear();
      _solarTermYearCache.set(year, yearMap);
    }
    return yearMap[`${pad2(month1)}-${pad2(day)}`] || '';
  }

  function getRawLunarParts(dateObj) {
    if (!_lunarFmt) return null;
    try {
      const noon = new Date(dateObj.getFullYear(), dateObj.getMonth(), dateObj.getDate(), 12, 0, 0);
      const parts = _lunarFmt.formatToParts(noon);
      let month = '';
      let dayNum = 0;
      for (let i = 0; i < parts.length; i++) {
        if (parts[i].type === 'month') month = parts[i].value;
        else if (parts[i].type === 'day') dayNum = parseInt(parts[i].value, 10) || 0;
      }
      if (!month || !dayNum) return null;
      return { month, dayNum };
    } catch {
      return null;
    }
  }

  function getCalendarDayMeta(dateObj, ymd) {
    const key = ymd || formatDateYMD(dateObj);
    const cached = _calDayMetaCache.get(key);
    if (cached) return cached;

    const y = dateObj.getFullYear();
    const m1 = dateObj.getMonth() + 1;
    const d = dateObj.getDate();
    const md = `${pad2(m1)}-${pad2(d)}`;
    const restType = CN_STATUTORY_DAYS[key] || ''; // 'off' | 'work' | ''
    const solarTerm = getSolarTermForDay(y, m1, d);
    const lunar = getRawLunarParts(dateObj);

    let lunarMonth = '';
    let lunarDay = '';
    let lunarFull = '';
    let isEve = false;
    let lunarKey = '';
    if (lunar) {
      lunarMonth = lunar.month === '十一月' ? '冬月' : lunar.month;
      lunarDay = LUNAR_DAY_CN[lunar.dayNum] || String(lunar.dayNum);
      lunarFull = `${lunar.month}${lunarDay}`;
      lunarKey = `${lunar.month}-${lunar.dayNum}`;
      if (lunar.month === '腊月' && lunar.dayNum >= 29) {
        const tom = getRawLunarParts(addDays(dateObj, 1));
        if (tom && tom.month === '正月' && tom.dayNum === 1) isEve = true;
      }
    }

    let label = '';
    let kind = 'lunar'; // 'holiday' | 'festival' | 'term' | 'lunar-month' | 'lunar'
    if (isEve) {
      label = '除夕';
      kind = 'holiday';
    } else if (LUNAR_HOLIDAYS_MAJOR[lunarKey]) {
      label = LUNAR_HOLIDAYS_MAJOR[lunarKey];
      kind = 'holiday';
    } else if (SOLAR_HOLIDAYS_MAJOR[md]) {
      label = SOLAR_HOLIDAYS_MAJOR[md];
      kind = 'holiday';
    } else if (solarTerm === '清明') {
      label = '清明';
      kind = 'holiday';
    } else if (LUNAR_FESTIVALS[lunarKey]) {
      label = LUNAR_FESTIVALS[lunarKey];
      kind = 'festival';
    } else if (SOLAR_FESTIVALS[md]) {
      label = SOLAR_FESTIVALS[md];
      kind = 'festival';
    } else if (solarTerm) {
      label = solarTerm;
      kind = 'term';
    } else if (lunar && lunar.dayNum === 1) {
      label = lunarMonth;
      kind = 'lunar-month';
    } else if (lunarDay) {
      label = lunarDay;
      kind = 'lunar';
    }

    const meta = { label, kind, restType, lunarFull, solarTerm };
    if (_calDayMetaCache.size > 400) _calDayMetaCache.clear();
    _calDayMetaCache.set(key, meta);
    return meta;
  }

  function renderCalendarAgenda(byDateMap) {
    const byDate = byDateMap || state.calLastByDate || new Map();
    const todayYMD = formatDateYMD(new Date());
    const selDate = parseYMD(state.calSelectedYMD) || new Date();
    const selTasks = byDate.get(state.calSelectedYMD) || [];
    const isSelToday = state.calSelectedYMD === todayYMD;
    const isSelTom = state.calSelectedYMD === formatDateYMD(addDays(new Date(), 1));
    const relTag = isSelToday ? ' · 今天' : (isSelTom ? ' · 明天' : '');
    const meta = getCalendarDayMeta(selDate, state.calSelectedYMD);
    const festivalTag = (meta.kind === 'holiday' || meta.kind === 'festival' || meta.kind === 'term') ? ` · ${meta.label}` : '';
    const lunarTag = meta.lunarFull ? ` · ${meta.lunarFull}` : '';
    const restTag = meta.restType === 'off' ? ' · 休' : (meta.restType === 'work' ? ' · 班' : '');
    $('#wCalAgendaTitle').textContent = `${selDate.getMonth() + 1}月${selDate.getDate()}日 ${WEEKDAYS_CN[selDate.getDay()]}${relTag}${festivalTag}${lunarTag}${restTag} (${selTasks.length})`;

    const agendaEl = $('#wCalAgendaList');
    if (selTasks.length === 0) {
      agendaEl.innerHTML = `<div class="w-empty" style="padding:20px 12px">当日暂无任务</div>`;
    } else {
      agendaEl.innerHTML = selTasks.map(t => renderRow(t, isDoneTask(t), { hideDueYMD: state.calSelectedYMD })).join('');
    }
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
    const spanByTaskId = new Map();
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
      spanByTaskId.set(t.id, span);

      if (span.startYmd <= monthEndYMD && span.endYmd >= monthStartYMD && (statusId === 'done' || isActiveTask(t) || statusId === 'shelved')) {
        monthCount++;
      }

      if (span.startYmd <= gridEndYMD && span.endYmd >= gridStartYMD) {
        const parsedDue = parseDueInfo(t.due);
        calEntries.push({
          task: t,
          span,
          dueMs: parsedDue ? parsedDue.date.getTime() : NaN,
          isDone: isDoneTask(t),
          pinned: Boolean(t.pinned),
          prio: Number(t.priority || 0),
          updatedKey: String(t.updatedAt || ''),
        });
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
      const spansFirst = [];
      const singles = [];
      const dones = [];
      for (let i = 0; i < arr.length; i++) {
        const x = arr[i];
        if (isDoneTask(x)) {
          dones.push(x);
        } else if (spanByTaskId.get(x.id)?.isMultiDay) {
          spansFirst.push(x);
        } else {
          singles.push(x);
        }
      }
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
    const multiSelSig = state.selectedTaskIds.size > 0 ? [...state.selectedTaskIds].sort().join(',') : '';
    const calSig = [
      year, month, statusId, todayYMD, state.calSelectedYMD || '', state.calCollapsedWeek ? 1 : 0,
      state.config.showCompleted ? 1 : 0, state.searchQuery || '', state.selectedTaskId || '', multiSelSig,
      state.didaEnabled ? 1 : 0, state.defaultStationId || '', document.documentElement.dataset.fs || '',
      state.calJustDroppedTaskId || '', state.holidaysSig || '',
      calEntries.map(e => widgetTaskRenderSig(e.task)).join(','),
      (byDate.get(state.calSelectedYMD) || []).map(widgetTaskRenderSig).join(','),
    ].join('\u001f');
    if (calSig === state.lastCalSig && gridEl && gridEl.childElementCount > 0) {
      state.calLastByDate = byDate;
      const cntBadge = $('#wSearchCount');
      if (cntBadge) {
        const hasQ = Boolean(String(state.searchQuery || '').trim());
        cntBadge.hidden = !hasQ;
        if (hasQ) cntBadge.textContent = `${monthCount} 项`;
      }
      renderFooterStatus(`${year}年${month + 1}月 · 共 ${monthCount} 项`);
      return;
    }
    state.lastCalSig = calSig;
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
          dueMs: entry.dueMs,
          isDone: entry.isDone,
          pinned: entry.pinned,
          prio: entry.prio,
          updatedKey: entry.updatedKey,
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
        if (a.isDone !== b.isDone) return a.isDone ? 1 : -1;
        if (a.span.isMultiDay) {
          if (a.cStart !== b.cStart) return a.cStart - b.cStart;
          if (b.colSpan !== a.colSpan) return b.colSpan - a.colSpan;
        }
        if (b.pinned !== a.pinned) return b.pinned ? 1 : -1;
        if (b.prio !== a.prio) return b.prio - a.prio;
        if (Number.isFinite(a.dueMs) && Number.isFinite(b.dueMs) && a.dueMs !== b.dueMs) return a.dueMs - b.dueMs;
        return b.updatedKey.localeCompare(a.updatedKey);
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
        const meta = getCalendarDayMeta(d, ymd);
        const lunarCls = meta.kind === 'holiday'
          ? 'is-holiday'
          : (meta.kind === 'festival' ? 'is-festival' : (meta.kind === 'term' ? 'is-term' : (meta.kind === 'lunar-month' ? 'is-lunar-month' : '')));
        const restHtml = meta.restType === 'off'
          ? '<span class="w-cal-rest is-off">休</span>'
          : (meta.restType === 'work' ? '<span class="w-cal-rest is-work">班</span>' : '');
        const dotsHtml = dayTasks.slice(0, 3).map(t => `<span class="w-cal-dot ${prioClass(t.priority)}"></span>`).join('');
        const cellTitle = [ymd, meta.lunarFull, (meta.kind !== 'lunar' && meta.kind !== 'lunar-month') ? meta.label : '', meta.restType === 'off' ? '法定节假日' : (meta.restType === 'work' ? '调休上班' : ''), '双击空白处新建任务'].filter(Boolean).join(' · ');
        return `
          <div class="w-cal-cell ${isOther ? 'is-other-month' : ''} ${isToday ? 'is-today' : ''} ${isSelected ? 'is-selected' : ''} ${isWknd ? 'is-weekend' : ''} ${meta.restType === 'off' ? 'is-holiday-off' : ''}" data-cal-ymd="${ymd}" title="${esc(cellTitle)}">
            <div class="w-cal-cell-top">
              <div class="w-cal-day-head">
                <span class="w-cal-num">${d.getDate()}</span>
                ${meta.label ? `<span class="w-cal-lunar ${lunarCls}">${esc(meta.label)}</span>` : ''}
              </div>
              ${(restHtml || overflow > 0) ? `<div class="w-cal-cell-badges">${restHtml}${overflow > 0 ? `<span class="w-cal-more">+${overflow}</span>` : ''}</div>` : ''}
            </div>
            ${dayTasks.length > 0 ? `<div class="w-cal-dots">${dotsHtml}</div>` : ''}
          </div>
        `;
      }).join('');

      const barsHtml = placed.map(seg => {
        const t = seg.task;
        const done = isDoneTask(t);
        const justDropped = state.calJustDroppedTaskId && state.calJustDroppedTaskId === t.id;
        const isMultiSel = state.selectedTaskIds.has(t.id);
        const rh = getWidgetRemoteHostBadgeInfo(t);
        const cls = [
          'w-cal-bar',
          prioClass(t.priority),
          seg.span.isMultiDay ? 'is-span' : '',
          seg.startsBefore ? 'cont-left' : '',
          seg.endsAfter ? 'cont-right' : '',
          done ? 'is-done' : '',
          justDropped ? 'is-just-dropped' : '',
          isMultiSel ? 'is-multi-selected' : '',
          rh ? 'is-remote-host' : '',
        ].filter(Boolean).join(' ');
        const rhTip = rh ? ` · ${rh.title}` : '';
        const tip = seg.span.isMultiDay
          ? `${t.title}${rhTip}（${seg.span.startYmd} ~ ${seg.span.endYmd}，拖动可平移日期，拖左右边可调跨度）`
          : `${t.title}${rhTip}（拖动可换日期，拖左右边可拉成跨多天）`;
        const rhDotCls = rh ? (!rh.online ? 'is-offline' : (rh.reachable ? 'is-online' : 'is-amber')) : '';
        const rhHtml = rh ? `<span class="w-cal-bar-host ${rhDotCls}" aria-hidden="true">${W_MONITOR_SVG}</span>` : '';
        const leftHandle = !seg.startsBefore ? '<span class="w-cal-bar-handle is-left" data-cal-resize="start" title="拖动调整开始日期"></span>' : '';
        const rightHandle = !seg.endsAfter ? '<span class="w-cal-bar-handle is-right" data-cal-resize="end" title="拖动调整结束日期"></span>' : '';
        return `<button type="button" class="${cls}" style="grid-column:${seg.cStart + 1} / span ${seg.colSpan};grid-row:${seg.laneIdx + 1}" data-cal-task-id="${esc(t.id)}" data-cal-bar-ymd="${wk.ymds[seg.cStart]}" data-cal-start="${seg.span.startYmd}" data-cal-end="${seg.span.endYmd}" data-cal-multi="${seg.span.isMultiDay ? '1' : '0'}" data-cal-lane="${seg.laneIdx}" data-cal-wk="${wk.startYmd}" title="${esc(tip)}">${leftHandle}${seg.startsBefore ? '<span class="w-cal-bar-cont">‹</span>' : ''}${rhHtml}<span class="w-cal-bar-txt">${esc(t.title)}</span>${seg.endsAfter ? '<span class="w-cal-bar-cont">›</span>' : ''}${rightHandle}</button>`;
      }).join('');

      const usedLanes = placed.reduce((acc, s) => Math.max(acc, s.laneIdx + 1), 0);
      const fs = document.documentElement.dataset.fs;
      const laneH = Math.round(18 * (fs === 'xl' ? 1.2 : (fs === 'lg' ? 1.1 : (fs === 'sm' ? 0.9 : 1)))) + 2;
      const minH = Math.max(state.calCollapsedWeek ? 86 : 70, 29 + usedLanes * laneH + 9);
      return `
        <div class="w-cal-week" data-wk-start="${wk.startYmd}" data-wk-end="${wk.endYmd}" data-wk-ymds="${wk.ymds.join(',')}" style="min-height:${minH}px">
          <div class="w-cal-week-bg">${cellsHtml}</div>
          <div class="w-cal-week-bars">${barsHtml}</div>
        </div>
      `;
    }).join('');

    gridEl.innerHTML = weeksHtml;
    state.calLastByDate = byDate;
    renderCalendarAgenda(byDate);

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
    if (info && info.hasTime) {
      state.dpTime = `${pad2(ref.getHours())}:${pad2(ref.getMinutes())}`;
    } else if (target === 'pf-sched') {
      const defDt = new Date(Date.now() + 30 * 60 * 1000);
      state.dpTime = `${pad2(defDt.getHours())}:${pad2(defDt.getMinutes())}`;
    } else {
      state.dpTime = '';
    }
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
        <span class="w-dp-time-lbl">${state.dpTarget === 'pf-sched' ? '预约时间' : '时间(可选)'}</span>
        <input type="text" class="w-dp-time-input" id="wDpTimeInput" placeholder="${state.dpTarget === 'pf-sched' ? '如 18:30 (24h)' : '如 18:00，留空全天'}" value="${esc(state.dpTime)}" maxlength="5" />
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

  function setPfSchedCustomValue(rawVal) {
    const clean = String(rawVal || '').trim().replace('T', ' ').slice(0, 16);
    const btn = $('#wPfSchedCustom');
    const txt = $('#wPfSchedCustomText');
    if (btn) {
      btn.dataset.val = clean;
      btn.classList.toggle('is-placeholder', !clean);
    }
    if (txt) txt.textContent = clean || '选择日期时间';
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
        const res = await saveDetailEdit({ due: val });
        if (!res?.syncError) showToast(val ? `已调整截止日期至 ${val}` : '已清除截止日期');
      } catch (err) {
        showToast('修改日期失败：' + (err?.message || err));
      }
    } else if (target === 'detail-start') {
      try {
        const res = await saveDetailEdit({ startAt: val });
        if (!res?.syncError) showToast(val ? `已设置开始日期为 ${val}` : '已清除开始日期');
      } catch (err) {
        showToast('修改开始日期失败：' + (err?.message || err));
      }
    } else if (target === 'ctx' && ctxId) {
      try {
        const res = await patchTaskSafely(ctxId, { due: val });
        if (!res?.syncError) showToast(val ? `已调整截止时间至 ${val}` : '已清除截止时间');
        await refreshState(false);
      } catch (err) {
        showToast('修改日期失败：' + (err?.message || err));
      }
    } else if (target === 'pf-sched') {
      if (!val) {
        setPfSchedCustomValue('');
      } else if (/^\d{4}-\d{2}-\d{2}$/.test(val)) {
        const todayYMD = formatDateYMD(new Date());
        const defDt = new Date(Date.now() + 30 * 60 * 1000);
        const fallbackTime = val === todayYMD ? `${pad2(defDt.getHours())}:${pad2(defDt.getMinutes())}` : '09:00';
        setPfSchedCustomValue(`${val} ${fallbackTime}`);
      } else {
        setPfSchedCustomValue(val);
      }
    } else if (target === 'ctx-start' && ctxId) {
      try {
        const cleanStart = String(val || '').slice(0, 10);
        const res = await patchTaskSafely(ctxId, { startAt: cleanStart });
        if (!res?.syncError) showToast(cleanStart ? `已设置开始日期为 ${cleanStart}` : '已恢复为单天任务');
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
          state.inlineImgCacheRev++;
          document.querySelectorAll(`[data-inline-img-url="${CSS.escape(url)}"]`).forEach(el => applyInlineImgCardState(el, entry));
        })
        .catch(() => {
          const entry = { dataUrl: '', localPath: '', error: '无法预览，点击尝试系统打开' };
          setBoundedCache(state.inlineImgCache, key, entry);
          state.inlineImgCacheRev++;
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
      if (!resId) return lbl || '[附件]';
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
      const stripped = href.replace(/^file:\/\/\//i, '');
      let decoded = stripped;
      try {
        decoded = decodeURIComponent(stripped);
      } catch (_) {}
      const localPath = decoded.replace(/\//g, '\\');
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

  const _mdRichCache = new Map();
  const MD_RICH_CACHE_MAX = 128;

  const W_DOC_WRAP_CODE_LANGS = new Set(['markdown', 'md', 'mdx', 'rmd', 'text', 'txt', 'plain', 'plaintext']);

  function parseWidgetFenceOpen(ln) {
    const m = String(ln || '').match(/^(\s*)(`{3,}|~{3,})([A-Za-z0-9_.+#-]*)(?:\s+[^\r\n`~]*)?\s*$/);
    if (!m) return null;
    let indent = 0;
    for (let k = 0; k < m[1].length; k++) indent += m[1].charCodeAt(k) === 9 ? 4 : 1;
    return { indent, ch: m[2][0], len: m[2].length, lang: (m[3] || '').trim() };
  }

  function parseWidgetFenceClose(ln) {
    const m = String(ln || '').match(/^([ \t]*)(`{3,}|~{3,})[ \t]*$/);
    if (!m) return null;
    let indent = 0;
    for (let k = 0; k < m[1].length; k++) indent += m[1].charCodeAt(k) === 9 ? 4 : 1;
    return { indent, ch: m[2][0], len: m[2].length };
  }

  function hasWidgetNetFenceClosers(lines, startIdx, ch, minLen, need) {
    if (need <= 0) return true;
    let bal = 0;
    for (let k = startIdx; k < lines.length; k++) {
      const cm = parseWidgetFenceClose(lines[k]);
      if (cm) {
        if (cm.ch === ch && cm.len >= minLen) {
          bal++;
          if (bal >= need) return true;
        }
        continue;
      }
      const om = parseWidgetFenceOpen(lines[k]);
      if (om && om.lang && om.ch === ch && om.len >= minLen) bal--;
    }
    return false;
  }

  function renderMarkdownRich(md, taskId = '', nestDepth = 0) {
    // Strip internal DingTalk anchor tokens (kept in DB only) & normalize multi-line [图片消息]\n(mediaId=...)
    const raw = stripInternalDingTalkAnchors(md)
      .replace(/\[([^\]]*)\]\s*\n\s*\(\s*((?:mediaId|fileId)\s*=\s*[^)\s]+)\s*\)/g, '[$1]($2)')
      .trim();
    if (!raw) return '';
    const hasInlineMedia = raw.includes('![') || raw.includes('mediaId');
    const cacheKey = hasInlineMedia
      ? `${taskId}\x00${nestDepth}\x00${state.inlineImgCacheRev}\x00${raw}`
      : `${taskId}\x00${nestDepth}\x00${raw}`;
    if (_mdRichCache.has(cacheKey)) {
      const hit = _mdRichCache.get(cacheKey);
      _mdRichCache.delete(cacheKey);
      _mdRichCache.set(cacheKey, hit);
      return hit;
    }
    const lines = raw.split('\n');
    const out = [];
    let i = 0;

    while (i < lines.length) {
      const ln = lines[i];
      const trim = ln.trim();
      if (!trim) { i++; continue; }

      const fence = parseWidgetFenceOpen(ln);
      if (fence) {
        const lang = fence.lang;
        const isDoc = W_DOC_WRAP_CODE_LANGS.has(lang.toLowerCase());
        const nested = [];
        const buf = [];
        i++;
        while (i < lines.length) {
          const curLn = lines[i];
          const cm = parseWidgetFenceClose(curLn);
          if (cm && cm.ch === fence.ch && cm.len >= fence.len) {
            if (nested.length > 0) {
              const top = nested[nested.length - 1];
              if (cm.ch === top.ch && cm.len >= top.len && hasWidgetNetFenceClosers(lines, i + 1, fence.ch, fence.len, nested.length)) {
                nested.pop();
                buf.push(curLn);
                i++;
                continue;
              }
              i++;
              break;
            }
            if (cm.indent > fence.indent && hasWidgetNetFenceClosers(lines, i + 1, fence.ch, fence.len, 2)) {
              nested.push({ ch: cm.ch, len: cm.len, indent: cm.indent });
              buf.push(curLn);
              i++;
              continue;
            }
            i++;
            break;
          }
          const om = parseWidgetFenceOpen(curLn);
          if (om && om.lang && om.ch === fence.ch && om.len >= fence.len && (isDoc || om.indent > fence.indent)) {
            if (hasWidgetNetFenceClosers(lines, i + 1, fence.ch, fence.len, nested.length + 2)) {
              nested.push({ ch: om.ch, len: om.len, indent: om.indent });
            }
          }
          buf.push(curLn);
          i++;
        }
        let minInd = Infinity;
        for (const bl of buf) {
          if (!bl.trim()) continue;
          const lead = (bl.match(/^(\s*)/)?.[1] || '').length;
          if (lead < minInd) minInd = lead;
        }
        const dedentedBuf = (minInd > 0 && minInd < Infinity)
          ? buf.map(bl => (bl.trim() ? bl.slice(minInd) : ''))
          : buf;
        const codeTxt = dedentedBuf.join('\n');
        const wrapCls = isDoc ? ' class="is-wrap"' : '';
        if (/^(?:markdown|md)$/i.test(lang) && nestDepth < 1 && codeTxt.trim()) {
          const previewHtml = renderMarkdownRich(codeTxt, taskId, nestDepth + 1);
          out.push(`<div class="w-md-code-wrap w-md-preview-card"><div class="w-md-code-hd"><span>${esc(lang)}</span><span class="w-md-code-acts"><button type="button" class="w-md-copy-btn" data-toggle-w-md-src="1">源码</button><button type="button" class="w-md-copy-btn" data-copy-code="${esc(codeTxt)}">复制原文</button></span></div><div class="w-md-preview-body">${previewHtml}</div><pre class="is-wrap w-md-preview-src"><code>${esc(codeTxt)}</code></pre></div>`);
        } else {
          out.push(`<div class="w-md-code-wrap"><div class="w-md-code-hd"><span>${esc(lang || 'code')}</span><button type="button" class="w-md-copy-btn" data-copy-code="${esc(codeTxt)}">复制</button></div><pre${wrapCls}><code>${esc(codeTxt)}</code></pre></div>`);
        }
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
    const html = `<div class="w-md">${out.join('')}</div>`;
    if (_mdRichCache.size >= MD_RICH_CACHE_MAX) {
      const oldestKey = _mdRichCache.keys().next().value;
      if (oldestKey !== undefined) _mdRichCache.delete(oldestKey);
    }
    _mdRichCache.set(cacheKey, html);
    return html;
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
    const reqSeq = ++state.detailReqSeq;
    const isSwitch = state.selectedTaskId === taskId;
    state.selectedTaskId = taskId;
    state.detailSide = side === 'left' ? 'left' : 'right';
    if (!isSwitch) {
      state.detailTargetHostId = '';
    }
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
      if (reqSeq !== state.detailReqSeq || state.selectedTaskId !== taskId) return;
      if (res?.task) {
        state.detailTask = res.task;
        if (!isSwitch) {
          const selfId = getWidgetSelfHostId('').toLowerCase();
          const candHostId = String(res.task.targetHostId || res.task.scheduledDispatch?.targetHostId || '').trim();
          const reachableRemote = candHostId && (!selfId || candHostId.toLowerCase() !== selfId)
            ? getWidgetDispatchHosts().find(h => !h.isSelf && h.hostId.toLowerCase() === candHostId.toLowerCase() && h.reachable)
            : null;
          state.detailTargetHostId = reachableRemote ? reachableRemote.hostId : '';
        }
        prefetchDetailMedia(res.task);
      }
    } catch (_) {
      // Keep existing state
    } finally {
      if (reqSeq === state.detailReqSeq && state.selectedTaskId === taskId) {
        state.detailLoading = false;
        renderDetailPane();
      }
    }
  }

  function buildWidgetSourceMediaPayload(taskId, mediaOrId, extra = {}) {
    let media = (mediaOrId && typeof mediaOrId === 'object') ? mediaOrId : null;
    const mediaId = media ? String(media.id || '') : String(mediaOrId || '');
    if (!media && taskId && mediaId) {
      const detailSms = (state.detailTask?.id === taskId && Array.isArray(state.detailTask.sourceMedia)) ? state.detailTask.sourceMedia : [];
      media = detailSms.find(m => m && m.id === mediaId) || null;
      if (!media) {
        const listTask = (Array.isArray(state.tasks) ? state.tasks : []).find(t => t && t.id === taskId);
        const listSms = Array.isArray(listTask?.sourceMedia) ? listTask.sourceMedia : [];
        media = listSms.find(m => m && m.id === mediaId) || null;
      }
    }
    return {
      taskId,
      mediaId,
      remoteId: String(media?.remoteId || ''),
      remoteUrl: String(media?.remoteUrl || ''),
      name: String(media?.name || ''),
      blobSha256: String(media?.blobSha256 || ''),
      ...extra,
    };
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
        callBackend('previewSourceMedia', buildWidgetSourceMediaPayload(taskId, sm, { thumb: true }))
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
      state.detailRenderDeferred = false;
      const emptySig = `empty:${state.detailLoading ? 1 : 0}`;
      if (emptySig === state.lastDetailSig && $('#wDetailBody')?.childElementCount > 0) return;
      state.lastDetailSig = emptySig;
      $('#wDetailBadges').innerHTML = '';
      $('#wDetailBody').innerHTML = `<div class="w-empty">${state.detailLoading ? '正在加载任务详情…' : '选择一条任务查看详情'}</div>`;
      $('#wDetailFoot').innerHTML = '';
      return;
    }

    const done = isDoneTask(t);
    const info = parseDueInfo(t.due);
    const startInfo = parseDueInfo(t.startAt || t.start);
    const { todayYMD, tomYMD } = getTodayDateCtx();
    const currentDueYMD = info ? info.ymd : '';
    const currentStartYMD = startInfo ? startInfo.ymd : '';

    const tags = Array.isArray(t.tags) ? t.tags.filter(Boolean) : [];
    const descRaw = stripInternalDingTalkAnchors(t.description || '');
    const summaryRaw = stripInternalDingTalkAnchors(t.summary || t.latestProgress || '');
    const atts = Array.isArray(t.attachments) ? t.attachments : [];
    const sourceMedia = Array.isArray(t.sourceMedia) ? t.sourceMedia : [];

    const attReadySig = atts.map(a => `${a.id}:${Boolean(state.attPreviewCache[`${t.id}:${a.id}`]) ? 1 : 0}`).join(',');
    const smReadySig = sourceMedia.map(m => `${m.id}:${state.sourceMediaCache[`${t.id}:${m.id}`]?.dataUrl ? 1 : 0}`).join(',');
    const detailRh = getWidgetRemoteHostBadgeInfo(t);
    const detailRhSig = detailRh ? `${detailRh.kind}:${detailRh.hostId}:${detailRh.hostName}:${detailRh.online ? 1 : 0}:${detailRh.reachable ? 1 : 0}` : '';
    const detailHosts = getWidgetDispatchHosts();
    const detailHostsSig = detailHosts.map(h => `${h.hostId}:${h.hostName}:${h.reachable ? 1 : 0}:${h.loadText}`).join(',');
    const detailSig = [
      t.id, t.st, t.title || '', descRaw, summaryRaw, t.due || '', t.startAt || t.start || '',
      t.priority || 0, t.pinned ? 1 : 0, t.source || '', t.srcLbl || '', tags.join(','), t.updatedAt || '',
      state.detailLoading ? 1 : 0, state.detailEditingDesc ? 1 : 0, state.detailEditPreview ? 1 : 0,
      state.detailEditingDesc ? (state.detailDraftDesc || '') : '',
      state.defaultStationId || '', state.didaEnabled ? 1 : 0, todayYMD,
      attReadySig, smReadySig, state.inlineImgCacheRev, detailRhSig, detailHostsSig, state.detailTargetHostId || '',
    ].join('\u001f');
    if (!state.detailRenderDeferred && detailSig === state.lastDetailSig && $('#wDetailBody')?.childElementCount > 0) return;

    const badgesHtml = `
      ${statusBadgeHtml(t.st, true)}
      <span class="w-src-badge">${esc(sourceLabelText(t))}</span>
      ${renderWidgetRemoteHostBadge(t, false)}
    `;
    if (state.detailEditingDesc && !state.detailEditPreview && document.activeElement?.id === 'wDetailDescInput') {
      state.detailRenderDeferred = true;
      const badgesEl = $('#wDetailBadges');
      if (badgesEl && badgesEl.innerHTML !== badgesHtml) badgesEl.innerHTML = badgesHtml;
      return;
    }
    state.detailRenderDeferred = false;
    state.lastDetailSig = detailSig;

    $('#wDetailBadges').innerHTML = badgesHtml;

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
              <button type="button" class="w-btn-primary w-btn-sm" id="wDetailDescSave"${state.detailSavingDesc ? ' disabled' : ''}>${state.detailSavingDesc ? '保存中…' : '保存'}</button>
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

    const onlineRemoteHosts = detailHosts.filter(h => !h.isSelf && h.reachable);
    let curDetailHostId = String(state.detailTargetHostId || '').trim();
    if (curDetailHostId && !onlineRemoteHosts.some(h => h.hostId === curDetailHostId)) {
      curDetailHostId = '';
      state.detailTargetHostId = '';
    }
    if (!curDetailHostId && !state.defaultStationId) {
      const firstReadyRemote = onlineRemoteHosts.find(isRemoteHostDispatchReady);
      if (firstReadyRemote) {
        curDetailHostId = firstReadyRemote.hostId;
        state.detailTargetHostId = firstReadyRemote.hostId;
      }
    }
    const canDispatch = canDispatchTask(t, { hosts: detailHosts, targetHostId: curDetailHostId });
    const detailHostSelHtml = (canDispatch && onlineRemoteHosts.length > 0) ? `
      <select id="wDetailHostSel" class="w-detail-host-sel" title="选择派发执行主机" aria-label="选择执行主机">
        ${detailHosts.map(h => {
          const val = h.isSelf ? '' : h.hostId;
          const isSel = h.isSelf ? !curDetailHostId : (curDetailHostId === h.hostId);
          const lbl = h.isSelf ? (h.hostName && h.hostName !== '本机' ? `本机 (${h.hostName})` : '本机') : `${h.hostName} (${h.loadText})`;
          return `<option value="${esc(val)}"${isSel ? ' selected' : ''}${!h.reachable ? ' disabled' : ''}>${esc(lbl)}</option>`;
        }).join('')}
      </select>` : '';
    $('#wDetailFoot').innerHTML = `
      <button type="button" class="w-btn-ghost" id="wDetailToggleDone">${done ? '恢复未完成' : '标记已完成'}</button>
      <div class="w-detail-foot-r">
        ${detailHostSelHtml}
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

    // Auto-upgrade to full-resolution image in background for inline, sourceMedia (DingTalk/Yunxiao), or local attachment previews
    const hdBadge = $('#wLbHdLoading');
    const reqToken = `${safeIdx}:${meta.url || meta.mediaId || meta.localPath || meta.src}`;
    img.dataset.hdToken = reqToken;
    if (meta.hdLoaded) {
      if (hdBadge) hdBadge.hidden = true;
    } else if (meta.taskId && meta.url) {
      if (hdBadge) hdBadge.hidden = false;
      callBackend('previewInlineImage', { taskId: meta.taskId, url: meta.url, thumb: false })
        .then(res => {
          if (hdBadge) hdBadge.hidden = true;
          if (res?.dataUrl && img.dataset.hdToken === reqToken) {
            const safe = safeImgSrc(res.dataUrl);
            if (safe) {
              img.src = safe;
              meta.src = safe;
              meta.hdLoaded = true;
            }
            if (res.localPath) {
              meta.localPath = res.localPath;
              if (sysBtn) sysBtn.hidden = false;
            }
          }
        })
        .catch(() => { if (hdBadge) hdBadge.hidden = true; });
    } else if (meta.taskId && meta.mediaId) {
      if (hdBadge) hdBadge.hidden = false;
      callBackend('previewSourceMedia', buildWidgetSourceMediaPayload(meta.taskId, meta.mediaId, { thumb: false }))
        .then(res => {
          if (hdBadge) hdBadge.hidden = true;
          if (res?.dataUrl && img.dataset.hdToken === reqToken) {
            const safe = safeImgSrc(res.dataUrl);
            if (safe) {
              img.src = safe;
              meta.src = safe;
              meta.hdLoaded = true;
            }
            if (res.localPath) {
              meta.localPath = res.localPath;
              if (sysBtn) sysBtn.hidden = false;
            }
          }
        })
        .catch(() => { if (hdBadge) hdBadge.hidden = true; });
    } else if (meta.localPath) {
      if (hdBadge) hdBadge.hidden = false;
      callBackend('previewLocalImage', { path: meta.localPath, taskId: meta.taskId || '', thumb: false })
        .then(res => {
          if (hdBadge) hdBadge.hidden = true;
          if (res?.dataUrl && img.dataset.hdToken === reqToken) {
            const safe = safeImgSrc(res.dataUrl);
            if (safe) {
              img.src = safe;
              meta.src = safe;
              meta.hdLoaded = true;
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

  async function saveDetailEdit(patch, opts = null) {
    const t = state.detailTask;
    if (!t) return null;
    const targetId = t.id;
    const req = {
      taskId: targetId,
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
    if (!res?.task && res?.syncError) {
      throw new Error(res.syncError);
    }
    if (state.selectedTaskId !== targetId) {
      return res;
    }
    if (res?.task) state.detailTask = res.task;
    else state.detailTask = { ...t, ...req };
    if (!opts?.skipRender) renderDetailPane();
    if (res?.task && res?.syncError) {
      showToast(`本地已保存，远端同步失败：${res.syncError}`);
    }
    return res;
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
          lean: true,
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

  function humanizeWidgetError(err) {
    const raw = String(err?.message || err || '').trim();
    if (!raw) return '未知错误，请稍后重试';
    const firstLine = raw.split(/\r?\n/)[0].trim().replace(/^(?:Error|TypeError|rpc error)\s*:\s*/i, '');
    if (/failed to fetch|networkerror|load failed|network request failed/i.test(firstLine)) {
      return '网络连接中断，请检查服务状态';
    }
    if (/\bunexpected eof\b|\beof\b|econnrefused|econnreset|connection reset|broken pipe|socket hang up/i.test(firstLine)) {
      return '服务连接已断开，请稍后重试';
    }
    if (/timeout|timed out|deadline exceeded|etimedout/i.test(firstLine)) {
      return '请求超时，请稍后重试';
    }
    return firstLine.length > 140 ? firstLine.slice(0, 140) + '…' : firstLine;
  }

  function showToast(msg, undoTaskId = '') {
    clearTimeout(state.toastTimer);
    state.undoTaskId = undoTaskId;
    let displayMsg = String(msg || '');
    const sepIdx = displayMsg.indexOf('：');
    if (sepIdx > 0 && /失败$/.test(displayMsg.slice(0, sepIdx))) {
      displayMsg = displayMsg.slice(0, sepIdx + 1) + humanizeWidgetError(displayMsg.slice(sepIdx + 1));
    } else if (/\n\s*at\s|failed to fetch|unexpected eof|rpc error:/i.test(displayMsg)) {
      displayMsg = humanizeWidgetError(displayMsg);
    }
    $('#wToastMsg').textContent = displayMsg;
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
    const reqSeq = ++state.refreshReqSeq;
    const syncBtn = $('#wSyncBtn');
    if (spin && syncBtn) syncBtn.classList.add('is-spinning');
    const patchSeqAtStart = state.configPatchSeq;
    try {
      const reqPayload = (!spin && !IS_DETAIL_WINDOW && state.stateVersion > 0)
        ? { sinceVersion: state.stateVersion, sinceHolidaysVersion: state.holidaysVersion || 0, sincePeerSig: state.peerSig || '' }
        : { sinceVersion: 0, sinceHolidaysVersion: 0, sincePeerSig: '' };
      const res = await callBackend('getDesktopWidgetState', reqPayload);
      if (reqSeq !== state.refreshReqSeq) return;
      if (res && res.unchanged) {
        if (typeof res.stateVersion === 'number' && res.stateVersion > 0) {
          state.stateVersion = res.stateVersion;
        }
        if (typeof res.holidaysVersion === 'number' && res.holidaysVersion > 0) {
          state.holidaysVersion = res.holidaysVersion;
        }
        if (typeof res.peerSig === 'string') {
          state.peerSig = res.peerSig;
        }
        if (!IS_DETAIL_WINDOW && !IS_CREATE_WINDOW && !IS_LIGHTBOX_WINDOW && !IS_DISPATCH_WINDOW && !state.calDragging) {
          const nowClock = `${getTodayDateCtx().todayYMD}|${Math.floor(Date.now() / 60000)}`;
          if (nowClock !== state.lastRenderedClockKey) {
            state.lastRenderedClockKey = nowClock;
            renderMainContent();
          }
        }
        return;
      }
      if (res) {
        if (typeof res.stateVersion === 'number') state.stateVersion = res.stateVersion;
        if (typeof res.holidaysVersion === 'number') state.holidaysVersion = res.holidaysVersion;
        if (typeof res.peerSig === 'string') state.peerSig = res.peerSig;
        if (res.config && state.configPatchInFlight === 0 && state.configPatchSeq === patchSeqAtStart) {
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
        if (res.syncStatus && typeof res.syncStatus === 'object') {
          state.syncStatus = res.syncStatus;
          if (res.syncStatus.hostId) state.selfHostId = String(res.syncStatus.hostId).trim();
          if (res.syncStatus.hostName) state.selfHostName = String(res.syncStatus.hostName).trim();
          if (Array.isArray(res.syncStatus.peers)) state.peers = res.syncStatus.peers;
        } else if (res.syncStatus === null) {
          state.syncStatus = null;
        }
        if (res.selfHostId) state.selfHostId = String(res.selfHostId).trim();
        if (res.selfHostName) state.selfHostName = String(res.selfHostName).trim();
        if (Array.isArray(res.peers)) state.peers = res.peers;
        if (res.calendarHolidays) {
          applyDynamicHolidays(res.calendarHolidays);
          state.holidaysSig = `${state.holidaysVersion}:${JSON.stringify(res.calendarHolidays)}`;
        }
        if (!IS_DETAIL_WINDOW && Array.isArray(res.tasks)) state.tasks = hydrateWidgetTasks(res.tasks);
        state.defaultStationId = String(res.defaultStationId || '');
        if (state.selectedTaskIds.size > 0) {
          const validIds = new Set(state.tasks.map(t => t.id));
          for (const id of Array.from(state.selectedTaskIds)) {
            if (!validIds.has(id)) state.selectedTaskIds.delete(id);
          }
          syncMultiSelectUI();
        }
        state.lastSyncAt = new Date();
      }
      applyConfigUI();
      if (IS_DETAIL_WINDOW) {
        if (state.selectedTaskId && !state.detailEditingDesc) {
          await loadDetailTask(state.selectedTaskId, state.detailSide, false);
        }
      } else if (!IS_CREATE_WINDOW && !IS_LIGHTBOX_WINDOW && !IS_DISPATCH_WINDOW) {
        if (state.calDragging) {
          state.pendingRefreshAfterDrag = true;
        } else {
          state.lastRenderedClockKey = `${getTodayDateCtx().todayYMD}|${Math.floor(Date.now() / 60000)}`;
          renderMainContent();
        }
      }
    } catch (err) {
      if (spin && reqSeq === state.refreshReqSeq) showToast('刷新失败：' + (err?.message || err));
    } finally {
      if (spin && syncBtn && reqSeq === state.refreshReqSeq) {
        setTimeout(() => {
          if (reqSeq === state.refreshReqSeq) syncBtn.classList.remove('is-spinning');
        }, 320);
      }
    }
  }

  function scheduleRefresh() {
    if (IS_LIGHTBOX_WINDOW || IS_DISPATCH_WINDOW || IS_CREATE_WINDOW || (IS_DETAIL_WINDOW && !state.selectedTaskId)) return;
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

  async function readFilesToStagedAttachments(fileList, maxBytes = 20 * 1024 * 1024, maxTotalBytes = 28 * 1024 * 1024, opts = {}) {
    const files = Array.from(fileList || []);
    const staged = [];
    const maxCount = Number(opts.maxCount) > 0 ? Number(opts.maxCount) : 20;
    const existingCount = Math.max(0, Number(opts.existingCount) || 0);
    const includePreview = opts.includePreview !== false;
    let totalBytes = Math.max(0, Number(opts.existingBytes) || 0);
    let skippedZero = 0;
    let skippedUnreadable = 0;
    for (const file of files) {
      if (existingCount + staged.length >= maxCount) {
        showToast(`单次最多附加 ${maxCount} 个图片或文件`);
        break;
      }
      if (file.size <= 0) {
        skippedZero++;
        continue;
      }
      if (file.size > maxBytes) {
        showToast(`文件过大（超过 ${Math.round(maxBytes / (1024 * 1024))}MB）：${file.name}`);
        continue;
      }
      if (totalBytes + file.size > maxTotalBytes) {
        showToast(`总附件体积超过 ${Math.round(maxTotalBytes / (1024 * 1024))}MB 上限，已跳过剩余文件`);
        break;
      }
      const dataUrl = await new Promise((resolve, reject) => {
        const fr = new FileReader();
        fr.onload = () => resolve(String(fr.result || ''));
        fr.onerror = () => reject(new Error('读取失败'));
        fr.readAsDataURL(file);
      }).catch(() => '');
      if (!dataUrl) {
        skippedUnreadable++;
        continue;
      }
      const comma = dataUrl.indexOf(',');
      const dataBase64 = comma >= 0 ? dataUrl.slice(comma + 1) : dataUrl;
      if (!dataBase64) {
        skippedZero++;
        continue;
      }
      const mimeType = file.type || 'application/octet-stream';
      const isImg = /^image\//i.test(mimeType);
      const ext = isImg ? (mimeType.split('/')[1] || 'png').replace(/[^a-z0-9]/gi, '') : '';
      const name = file.name && file.name !== 'image.png'
        ? file.name
        : `paste_${Date.now()}_${staged.length + 1}.${ext || 'png'}`;
      totalBytes += file.size || 0;
      let previewUrl = '';
      let isBlobPreview = false;
      if (includePreview && isImg) {
        if (opts.useObjectUrl && typeof URL !== 'undefined' && typeof URL.createObjectURL === 'function') {
          try {
            previewUrl = URL.createObjectURL(file);
            isBlobPreview = true;
          } catch { previewUrl = ''; }
        } else {
          previewUrl = dataUrl;
        }
      }
      staged.push({
        id: `att_${Date.now()}_${Math.random().toString(36).slice(2, 7)}`,
        name,
        mimeType,
        size: file.size || 0,
        dataBase64,
        previewUrl,
        isBlobPreview,
      });
    }
    if (staged.length === 0) {
      if (skippedUnreadable > 0) showToast('暂不支持直接拖入文件夹或不可读文件');
      else if (skippedZero > 0) showToast('跳过空文件（0 字节），请拖入有效文件或图片');
    }
    return staged;
  }

  async function addFilesToCreateModal(fileList) {
    const files = Array.from(fileList || []);
    if (!files.length) return;
    const avail = Math.max(0, 20 - state.stagedAttachments.length);
    if (avail === 0) {
      showToast('单次最多附加 20 个图片或文件');
      return;
    }
    const items = await readFilesToStagedAttachments(files.slice(0, avail), 20 * 1024 * 1024);
    if (items.length > 0) {
      state.stagedAttachments.push(...items);
      renderCreateAttachments();
      showToast(`已附加 ${items.length} 个文件`);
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

  function openCreateModal(presetDateYMD = '', presetStartYMD = '', extraOpts = {}) {
    closePopovers();
    const presetAttachments = Array.isArray(extraOpts?.presetAttachments) ? extraOpts.presetAttachments : [];
    const presetTitle = String(extraOpts?.presetTitle || '');
    const applyExtraPresets = () => {
      if (presetAttachments.length > 0 || presetTitle) {
        const curTitle = String($('#wQuickTitle')?.value || '').trim();
        const curDesc = String($('#wQuickDesc')?.value || '').trim();
        const hasUnsavedUserDraft = !state.createFromFileDrop && Boolean(curTitle || curDesc || state.stagedAttachments.length > 0);
        if (!hasUnsavedUserDraft) {
          resetCreateForm();
        }
        if (presetAttachments.length > 0) {
          const normalized = presetAttachments.slice(0, Math.max(0, 20 - state.stagedAttachments.length)).map((att, idx) => {
            const mimeType = String(att.mimeType || 'application/octet-stream');
            const dataBase64 = String(att.dataBase64 || '');
            const previewUrl = att.previewUrl
              ? String(att.previewUrl)
              : (/^image\//i.test(mimeType) && dataBase64 ? `data:${mimeType};base64,${dataBase64}` : '');
            return {
              id: att.id || `att_${Date.now()}_${idx}`,
              name: String(att.name || `文件_${idx + 1}`),
              mimeType,
              size: Number(att.size || 0),
              dataBase64,
              previewUrl,
            };
          });
          state.stagedAttachments.push(...normalized);
        }
        state.createFromFileDrop = !hasUnsavedUserDraft;
        applyCreateFormPresets(presetDateYMD, presetStartYMD);
        if (presetTitle && $('#wQuickTitle') && !hasUnsavedUserDraft) {
          $('#wQuickTitle').value = presetTitle;
          setTimeout(() => { $('#wQuickTitle')?.focus(); $('#wQuickTitle')?.select(); }, 30);
          return;
        }
      } else {
        if (state.createFromFileDrop) {
          resetCreateForm();
          state.createFromFileDrop = false;
        }
        applyCreateFormPresets(presetDateYMD, presetStartYMD);
      }
      setTimeout(() => $('#wQuickTitle')?.focus(), 25);
    };
    if (!IS_CREATE_WINDOW) {
      // Strip previewUrl before IPC (reconstructed from mimeType + dataBase64 in IS_CREATE_WINDOW -> 50% less IPC RAM!)
      const ipcAttachments = presetAttachments.map(att => ({
        id: att.id,
        name: att.name,
        mimeType: att.mimeType,
        size: att.size,
        dataBase64: att.dataBase64,
      }));
      // Open centered, draggable, 8-edge resizable dedicated window (星舵新建任务)!
      callBackend('openDesktopWidgetCreate', {
        presetDue: presetDateYMD || '',
        presetStart: presetStartYMD || '',
        presetTitle,
        presetAttachments: ipcAttachments,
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
        applyExtraPresets();
      });
      return;
    }
    state.createOpen = true;
    state.createMdMode = 'edit';
    $('#wCreateBackdrop').hidden = false;
    applyExtraPresets();
  }

  async function closeCreateModal(clearDraft = false) {
    $('#wDatePopover').hidden = true;
    if (clearDraft || state.createFromFileDrop) {
      resetCreateForm();
      state.createFromFileDrop = false;
    }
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

  function resolveWidgetPolicyDefaultHost(hostsOverride) {
    const hosts = Array.isArray(hostsOverride) ? hostsOverride : getWidgetDispatchHosts();
    if (hosts.length < 2) return null;
    const ss = state.syncStatus;
    if (!ss || !ss.enabled) return null;
    const rawMode = String(ss.execMode || '').trim().toLowerCase();
    const prefId = String(ss.preferredExecHostId || '').trim();
    const mode = rawMode || (prefId ? 'ordered' : 'auto');
    if (!mode || mode === 'auto') return null;

    const isDispatchable = h => {
      if (!h) return false;
      if (h.isSelf) return true;
      if (!h.online || !h.reachable) return false;
      return isRemoteHostDispatchReady(h);
    };
    const byIdLower = new Map();
    for (const h of hosts) {
      const low = String(h?.hostId || '').trim().toLowerCase();
      if (low) byIdLower.set(low, h);
    }
    if (mode === 'ordered') {
      const order = Array.isArray(ss.execHostOrder) && ss.execHostOrder.length > 0
        ? ss.execHostOrder
        : (prefId ? [prefId] : []);
      for (const hid of order) {
        const h = byIdLower.get(String(hid || '').trim().toLowerCase());
        if (isDispatchable(h)) return h;
      }
    }
    const activeLower = String(ss.activeExecHostId || '').trim().toLowerCase();
    if (activeLower) {
      const h = byIdLower.get(activeLower);
      if (isDispatchable(h)) return h;
    }
    return null;
  }

  async function dispatchTaskToDefault(taskId, targetHostId = '') {
    if (!taskId || state.pendingDispatchIds.has(taskId)) return null;
    state.pendingDispatchIds.add(taskId);
    try {
      const hosts = getWidgetDispatchHosts();
      let cleanHost = String(targetHostId || '').trim();
      let stationId = state.defaultStationId;
      if (!cleanHost) {
        const policyHost = resolveWidgetPolicyDefaultHost(hosts);
        if (policyHost && !policyHost.isSelf && policyHost.reachable) {
          cleanHost = policyHost.hostId;
        }
      }
      if (!cleanHost && !stationId) {
        const firstReadyRemote = hosts
          .filter(h => !h.isSelf && h.reachable)
          .find(isRemoteHostDispatchReady);
        if (firstReadyRemote) cleanHost = firstReadyRemote.hostId;
      }
      if (cleanHost) {
        const targetHost = hosts.find(h => !h.isSelf && h.hostId === cleanHost && h.reachable) || null;
        const rStations = Array.isArray(targetHost?.readyStations)
          ? targetHost.readyStations.filter(s => s && s.id && s.ready !== false)
          : [];
        if (!targetHost || rStations.length === 0) {
          showToast('目标主机当前离线或没有可用 AI 工位');
          return null;
        }
        const matched = stationId ? rStations.find(s => s.id === stationId) : null;
        stationId = matched ? matched.id : rStations[0].id;
      }
      if (!stationId) {
        showToast('当前没有在线的 AI 工位，请在星舵主界面配置');
        return null;
      }
      const res = await callBackend('dispatch', {
        taskIds: [taskId],
        stationId,
        strategy: 'single',
        mode: 'editable',
        ...(cleanHost ? { targetHostId: cleanHost } : (hosts.length >= 2 ? { forceLocal: true } : {})),
      });
      return res || true;
    } finally {
      state.pendingDispatchIds.delete(taskId);
    }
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
    const beforeMs = Date.now();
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
      const explicitId = String(res?.createdTaskId || res?.task?.id || '').trim();
      const parseCreatedMs = t => {
        if (!t) return 0;
        if (Number(t.createdAtMs) > 0) return Number(t.createdAtMs);
        const ms = Date.parse(t.createdAt || '');
        return Number.isFinite(ms) ? ms : 0;
      };
      const expectedTitle = parsed.title || (attachments[0]?.name ? `附件任务 · ${attachments[0].name}` : '');
      let createdTask = res?.task || (explicitId ? allReturned.find(x => x.id === explicitId) : null) || null;
      if (!createdTask && allReturned.length) {
        const freshCandidates = allReturned
          .filter(x => {
            const cMs = parseCreatedMs(x);
            return cMs >= beforeMs - 5000 && (!x.source || x.source === 'local');
          })
          .sort((a, b) => parseCreatedMs(b) - parseCreatedMs(a));
        createdTask = freshCandidates.find(x => !prevIds.has(x.id) && expectedTitle && x.title === expectedTitle)
          || freshCandidates.find(x => expectedTitle && x.title === expectedTitle)
          || (!IS_CREATE_WINDOW ? freshCandidates.find(x => !prevIds.has(x.id)) : null)
          || freshCandidates[0]
          || null;
      }

      const finalTitle = parsed.title || createdTask?.title || '附件任务';
      let toastMsg = `已添加：「${finalTitle}」`;
      if (dispatchAfter) {
        if (createdTask?.id) {
          try {
            const dispatched = await dispatchTaskToDefault(createdTask.id);
            toastMsg = dispatched
              ? `已创建并派给 AI：「${finalTitle}」`
              : `已添加「${finalTitle}」，但暂无在线 AI 工位可派发`;
          } catch (dispatchErr) {
            toastMsg = `已添加「${finalTitle}」，但自动派发失败：${dispatchErr?.message || dispatchErr}`;
          }
        } else {
          toastMsg = `已添加「${finalTitle}」，请在主界面派发`;
        }
      }

      if (IS_CREATE_WINDOW) {
        showToast(toastMsg);
        await new Promise(resolve => setTimeout(resolve, 650));
        await closeCreateModal(true);
      } else {
        await closeCreateModal(true);
        showToast(toastMsg);
        await refreshState(false).catch(() => {});
      }
    } catch (err) {
      showToast('创建失败：' + (err?.message || err));
    } finally {
      state.saving = false;
      $('#wQuickSave').disabled = false;
      $('#wQuickSaveDispatch').disabled = false;
    }
  }

  async function updateConfig(patch, skipRender = false) {
    ++state.configPatchSeq;
    const prevMode = normalizeMode(state.config.mode);
    state.config = { ...state.config, ...patch };
    applyConfigUI();
    const nextMode = normalizeMode(state.config.mode);
    if (!skipRender) {
      renderMainContent();
      if (nextMode !== prevMode) triggerSmoothViewFade(nextMode);
    }
    state.configQueuedPatch = { ...(state.configQueuedPatch || {}), ...patch };
    if (state.configPatchInFlight > 0) return;
    state.configPatchInFlight++;
    try {
      while (state.configQueuedPatch) {
        const nextPatch = state.configQueuedPatch;
        state.configQueuedPatch = null;
        const sentSeq = state.configPatchSeq;
        const res = await callBackend('updateDesktopWidgetConfig', nextPatch);
        if (state.configQueuedPatch || sentSeq !== state.configPatchSeq) continue;
        if (res?.config) {
          const prev = state.config;
          const merged = {
            ...prev,
            ...res.config,
            view: normalizeTimeView(res.config.view),
            statusFilter: normalizeStatusFilter(res.config.statusFilter),
            mode: normalizeMode(res.config.mode),
            fontSize: normalizeFontSize(res.config.fontSize ?? prev.fontSize),
            themeMode: normalizeThemeMode(res.config.themeMode ?? prev.themeMode),
            drawerWidth: clampDrawerWidth(res.config.drawerWidth || prev.drawerWidth),
          };
          const changed = merged.view !== prev.view
            || merged.statusFilter !== prev.statusFilter
            || merged.mode !== prev.mode
            || merged.fontSize !== prev.fontSize
            || merged.themeMode !== prev.themeMode
            || merged.pinMode !== prev.pinMode
            || Boolean(merged.locked) !== Boolean(prev.locked)
            || Boolean(merged.showCompleted) !== Boolean(prev.showCompleted)
            || Number(merged.opacity) !== Number(prev.opacity);
          state.config = merged;
          if (changed) applyConfigUI();
        }
      }
    } catch (err) {
      state.configQueuedPatch = null;
      showToast('保存设置失败：' + (err?.message || err));
    } finally {
      state.configPatchInFlight = Math.max(0, state.configPatchInFlight - 1);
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

  // ── Ctrl+Click Multi-Selection & Centered Floating Station Dispatch Helpers ──
  function syncMultiSelectUI() {
    if (IS_DETAIL_WINDOW || IS_CREATE_WINDOW || IS_LIGHTBOX_WINDOW || IS_DISPATCH_WINDOW) return;
    const ids = state.selectedTaskIds;
    document.querySelectorAll('.w-cal-bar[data-cal-task-id]').forEach(el => {
      el.classList.toggle('is-multi-selected', ids.has(el.dataset.calTaskId));
    });
    document.querySelectorAll('.w-row[data-task-id]').forEach(el => {
      el.classList.toggle('is-multi-selected', ids.has(el.dataset.taskId));
    });
    const bar = $('#wBatchBar');
    if (!bar) return;
    if (ids.size > 0) {
      bar.hidden = false;
      const cnt = $('#wBatchCount');
      if (cnt) cnt.textContent = `已选 ${ids.size} 项`;
      const tip = bar.querySelector('.w-batch-tip');
      if (tip) {
        tip.textContent = normalizeMode(state.config.mode) === 'calendar'
          ? '可拖拽调期 / 拖出派发'
          : '可拖出派发或点右侧批量操作';
      }
    } else {
      bar.hidden = true;
    }
  }

  function toggleMultiSelectTask(taskId) {
    if (!taskId) return;
    if (state.selectedTaskIds.has(taskId)) state.selectedTaskIds.delete(taskId);
    else state.selectedTaskIds.add(taskId);
    syncMultiSelectUI();
  }

  function clearMultiSelection() {
    if (state.selectedTaskIds.size === 0) return;
    state.selectedTaskIds.clear();
    syncMultiSelectUI();
  }

  function openBatchDispatchDock(taskIds, opts = {}) {
    const cleanIds = Array.from(new Set((taskIds || []).filter(Boolean)));
    if (!cleanIds.length) return Promise.resolve();
    const titles = cleanIds.map(id => state.tasks.find(t => t.id === id)?.title || '待办任务');
    const seq = ++state.dispatchSeq;
    return callBackend('openDesktopWidgetDispatch', {
      seq,
      taskIds: cleanIds,
      titles,
      mode: opts.mode || 'pick',
      noActivate: Boolean(opts.noActivate),
      colorMode: resolveEffectiveColorMode(),
      fontSize: normalizeFontSize(state.config.fontSize),
      themeMode: normalizeThemeMode(state.config.themeMode),
      opacity: Math.max(55, Math.min(100, Number(state.config.opacity) || 90)),
    });
  }

  async function runWithConcurrency(items, limit, worker) {
    let idx = 0;
    const workers = Array.from({ length: Math.min(limit, items.length) }, async () => {
      while (idx < items.length) {
        const cur = idx++;
        await worker(items[cur]);
      }
    });
    await Promise.all(workers);
  }

  function openBatchContextMenu(clientX, clientY) {
    const n = state.selectedTaskIds.size;
    const html = `
      <div class="w-ctx-hd">已多选 ${n} 项任务</div>
      <button type="button" class="w-menu-item" data-ctx-act="batch-dispatch"><span>派给 AI（选择工位）…</span></button>
      <div class="w-menu-div"></div>
      <button type="button" class="w-menu-item" data-ctx-act="batch-today"><span>批量移到今天</span></button>
      <button type="button" class="w-menu-item" data-ctx-act="batch-tomorrow"><span>批量移到明天</span></button>
      <button type="button" class="w-menu-item" data-ctx-act="batch-done"><span>批量标记已完成</span></button>
      <div class="w-menu-div"></div>
      <button type="button" class="w-menu-item" data-ctx-act="batch-clear"><span>取消多选</span><span class="w-menu-kbd">Esc</span></button>
    `;
    showContextMenuAt(html, clientX, clientY, { kind: 'batch' });
  }

  function openTaskContextMenu(task, clientX, clientY) {
    if (state.selectedTaskIds.size > 1 && state.selectedTaskIds.has(task.id)) {
      openBatchContextMenu(clientX, clientY);
      return;
    }
    if (state.selectedTaskIds.size > 0 && !state.selectedTaskIds.has(task.id)) {
      clearMultiSelection();
    }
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
      ${canDispatchTask(task) ? '<button type="button" class="w-menu-item" data-ctx-act="dispatch"><span>派给 AI 执行</span></button>' : ''}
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
    const canDispatch = canDispatchTask(t, { targetHostId: state.detailTargetHostId });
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
      const res = await patchTaskSafely(task.id, { startAt: cleanStart, due: nextDue });
      const daysCount = cleanStart ? (diffDaysYMD(cleanStart, nextEndYmd) + 1) : 1;
      const rangeText = cleanStart
        ? `${formatShortMD(cleanStart)} ~ ${formatShortMD(nextEndYmd)}（共 ${daysCount} 天）`
        : formatShortMD(nextEndYmd);
      if (!res?.syncError) showToast(`${modeLabel}：${rangeText}`);
      await refreshState(false);
    } catch (err) {
      const cur = state.tasks.find(t => t.id === taskId);
      if (cur) {
        cur.start = prevStart;
        cur.startAt = prevStartAt;
        cur.due = prevDue;
        renderMainContent();
      } else {
        refreshState(false).catch(() => {});
      }
      showToast('调整日期失败：' + (err?.message || err));
    }
  }

  async function commitBatchCalendarDates(taskIds, deltaDays, fallbackYmd) {
    const uniqueIds = Array.from(new Set((taskIds || []).filter(Boolean)));
    if (!uniqueIds.length) return;
    const snapshots = [];
    for (const id of uniqueIds) {
      const task = state.tasks.find(t => t.id === id);
      if (!task) continue;
      const span = getTaskDateSpan(task);
      let nextStart = '';
      let nextEnd = '';
      if (span) {
        const sDate = parseYMD(span.startYmd);
        const eDate = parseYMD(span.endYmd);
        if (!sDate || !eDate) continue;
        nextStart = formatDateYMD(addDays(sDate, deltaDays));
        nextEnd = formatDateYMD(addDays(eDate, deltaDays));
      } else if (fallbackYmd) {
        nextStart = fallbackYmd;
        nextEnd = fallbackYmd;
      } else {
        continue;
      }
      const cleanStart = (nextStart && nextStart < nextEnd) ? nextStart : '';
      const nextDue = preserveDueTime(task.due, nextEnd);
      snapshots.push({
        task,
        prevStart: task.start,
        prevStartAt: task.startAt,
        prevDue: task.due || '',
        cleanStart,
        nextDue,
        nextEnd,
      });
      task.start = cleanStart;
      task.startAt = cleanStart;
      task.due = nextDue;
    }
    if (!snapshots.length) return;
    if (fallbackYmd) state.calSelectedYMD = fallbackYmd;
    renderMainContent();

    let okCount = 0;
    let failCount = 0;
    let syncWarnCount = 0;
    let lastSyncErr = '';
    await runWithConcurrency(snapshots, 3, async item => {
      try {
        const res = await patchTaskSafely(item.task.id, { startAt: item.cleanStart, due: item.nextDue });
        okCount++;
        if (res?.syncError) {
          syncWarnCount++;
          lastSyncErr = res.syncError;
        }
      } catch {
        item.task.start = item.prevStart;
        item.task.startAt = item.prevStartAt;
        item.task.due = item.prevDue;
        failCount++;
      }
    });

    if (failCount > 0) renderMainContent();
    const deltaLabel = deltaDays > 0 ? `+${deltaDays}天` : (deltaDays < 0 ? `${deltaDays}天` : formatShortMD(fallbackYmd));
    if (failCount > 0 && syncWarnCount > 0) {
      showToast(`已调整 ${okCount} 项（${syncWarnCount} 项远端同步失败），${failCount} 项失败`);
    } else if (failCount > 0) {
      showToast(`已调整 ${okCount} 项，${failCount} 项失败`);
    } else if (syncWarnCount > 0) {
      showToast(syncWarnCount === 1
        ? `本地已保存，远端同步失败：${lastSyncErr}`
        : `本地已保存 ${okCount} 项，其中 ${syncWarnCount} 项远端同步失败：${lastSyncErr}`);
    } else {
      showToast(`已批量调整 ${okCount} 项任务日期（${deltaLabel}）`);
    }
    await refreshState(false);
  }

  async function commitBatchSetDate(taskIds, targetYmd, label) {
    const uniqueIds = Array.from(new Set((taskIds || []).filter(Boolean)));
    if (!uniqueIds.length || !targetYmd) return;
    const snapshots = [];
    for (const id of uniqueIds) {
      const task = state.tasks.find(t => t.id === id);
      if (!task) continue;
      const span = getTaskDateSpan(task);
      let cleanStart = '';
      if (span?.isMultiDay) {
        const spanDays = diffDaysYMD(span.startYmd, span.endYmd);
        const targetD = parseYMD(targetYmd);
        if (targetD && spanDays > 0) {
          cleanStart = formatDateYMD(addDays(targetD, -spanDays));
        }
      }
      const nextDue = preserveDueTime(task.due, targetYmd);
      snapshots.push({
        task,
        prevStart: task.start,
        prevStartAt: task.startAt,
        prevDue: task.due || '',
        cleanStart,
        nextDue,
      });
      task.start = cleanStart;
      task.startAt = cleanStart;
      task.due = nextDue;
    }
    if (!snapshots.length) return;
    renderMainContent();
    let okCount = 0;
    let failCount = 0;
    let syncWarnCount = 0;
    let lastSyncErr = '';
    await runWithConcurrency(snapshots, 3, async item => {
      try {
        const res = await patchTaskSafely(item.task.id, { startAt: item.cleanStart, due: item.nextDue });
        okCount++;
        if (res?.syncError) {
          syncWarnCount++;
          lastSyncErr = res.syncError;
        }
      } catch {
        item.task.start = item.prevStart;
        item.task.startAt = item.prevStartAt;
        item.task.due = item.prevDue;
        failCount++;
      }
    });
    if (failCount > 0) renderMainContent();
    if (failCount > 0 && syncWarnCount > 0) {
      showToast(`已更新 ${okCount} 项（${syncWarnCount} 项远端同步失败），${failCount} 项失败`);
    } else if (failCount > 0) {
      showToast(`已更新 ${okCount} 项，${failCount} 项失败`);
    } else if (syncWarnCount > 0) {
      showToast(syncWarnCount === 1
        ? `本地已保存，远端同步失败：${lastSyncErr}`
        : `本地已保存 ${okCount} 项，其中 ${syncWarnCount} 项远端同步失败：${lastSyncErr}`);
    } else {
      showToast(`已将 ${okCount} 项任务移到${label || formatShortMD(targetYmd)}`);
    }
    await refreshState(false);
  }

  async function commitBatchComplete(taskIds, cx, cy) {
    const todoIds = Array.from(new Set((taskIds || []).filter(id => {
      if (state.pendingToggleIds.has(id)) return false;
      const t = state.tasks.find(x => x.id === id);
      return t && !isDoneTask(t);
    })));
    if (!todoIds.length) {
      showToast('所选任务均已完成或正在处理');
      return;
    }
    for (const id of todoIds) state.pendingToggleIds.add(id);
    let okCount = 0;
    let failCount = 0;
    try {
      await runWithConcurrency(todoIds, 3, async id => {
        try {
          await callBackend('closeTask', { taskId: id, syncRemote: true, lean: true });
          okCount++;
        } catch {
          failCount++;
        }
      });
    } finally {
      for (const id of todoIds) state.pendingToggleIds.delete(id);
    }
    if (okCount > 0) {
      playWidgetCompletionCelebration(cx, cy);
      clearMultiSelection();
      showToast(failCount > 0
        ? `已批量完成 ${okCount} 项，${failCount} 项失败`
        : `已批量完成 ${okCount} 项任务`);
      await refreshState(false);
    } else {
      showToast('批量完成失败，请重试');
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

    const postponeBtn = e.target.closest('#wPostponeBtn');
    if (postponeBtn) {
      if (state.postponingOverdue) return;
      state.postponingOverdue = true;
      postponeBtn.disabled = true;
      try {
        const res = await callBackend('postponeOverdueTasks');
        const cnt = Number(res?.count || 0);
        showToast(cnt > 0 ? `已将 ${cnt} 条逾期任务顺延到今天` : '没有需要顺延的任务');
        await refreshState(false);
      } catch (err) {
        showToast('顺延失败：' + humanizeWidgetError(err));
      } finally {
        state.postponingOverdue = false;
        if (postponeBtn.isConnected) postponeBtn.disabled = false;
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
          await callBackend('reopenTask', { taskId, lean: true });
          showToast(`已恢复：「${task?.title || '待办'}」`);
        } else {
          playWidgetCompletionCelebration(undefined, undefined, cb);
          await Promise.all([
            callBackend('closeTask', { taskId, syncRemote: true, lean: true }),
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
    if (row) {
      if (e.ctrlKey || e.metaKey) {
        e.preventDefault();
        e.stopPropagation();
        toggleMultiSelectTask(row.dataset.taskId);
        return;
      }
      if (state.selectedTaskIds.size > 0) clearMultiSelection();
      openTaskInCompanion(row.dataset.taskId);
    }
  }

  // Global Interactive Handlers (Links -> Browser, Files -> Default App, Images -> Lightbox, Code -> Copy)
  document.addEventListener('click', async e => {
    const toggleWMdSrc = e.target.closest('[data-toggle-w-md-src]');
    if (toggleWMdSrc) {
      e.stopPropagation();
      const wrap = toggleWMdSrc.closest('.w-md-preview-card');
      if (wrap) {
        const showSrc = wrap.classList.toggle('is-src');
        toggleWMdSrc.textContent = showSrc ? '预览' : '源码';
      }
      return;
    }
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
      callBackend('openSourceMedia', buildWidgetSourceMediaPayload(taskId, mediaId)).catch(err => showToast('打开附件失败：' + (err?.message || err)));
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
      callBackend('openSourceMedia', buildWidgetSourceMediaPayload(m.taskId, m.mediaId)).catch(err => showToast('打开失败：' + (err?.message || err)));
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
  function syncDpTimeInput() {
    const inp = $('#wDpTimeInput');
    if (inp) state.dpTime = inp.value.trim();
  }
  $('#wDatePopover').addEventListener('click', e => {
    e.stopPropagation();
    const moBtn = e.target.closest('[data-dp-month]');
    if (moBtn) {
      syncDpTimeInput();
      state.dpMonth += Number(moBtn.dataset.dpMonth);
      if (state.dpMonth < 0) { state.dpMonth = 11; state.dpYear -= 1; }
      if (state.dpMonth > 11) { state.dpMonth = 0; state.dpYear += 1; }
      renderDatePopover();
      return;
    }
    const dayBtn = e.target.closest('[data-dp-ymd]');
    if (dayBtn) {
      syncDpTimeInput();
      state.dpSelectedYMD = dayBtn.dataset.dpYmd;
      const d = parseYMD(state.dpSelectedYMD);
      if (d) { state.dpYear = d.getFullYear(); state.dpMonth = d.getMonth(); }
      renderDatePopover();
      return;
    }
    if (e.target.closest('[data-dp-clear]')) { applyDatePickerValue(''); return; }
    if (e.target.closest('[data-dp-today]')) {
      syncDpTimeInput();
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
      if (rawTime) {
        const tm = rawTime.match(/^(\d{1,2}):(\d{2})$/);
        if (!tm || Number(tm[1]) > 23 || Number(tm[2]) > 59) {
          showToast('时间格式应为 HH:MM，例如 18:30');
          $('#wDpTimeInput')?.focus();
          return;
        }
        cleanTime = `${pad2(Number(tm[1]))}:${pad2(Number(tm[2]))}`;
      }
      applyDatePickerValue(cleanTime ? `${state.dpSelectedYMD} ${cleanTime}` : state.dpSelectedYMD);
    }
  });

  function hasDragFiles(e) {
    const types = e?.dataTransfer?.types;
    if (!types) return false;
    for (let i = 0; i < types.length; i++) {
      if (types[i] === 'Files') return true;
    }
    return false;
  }

  function isEditablePasteEl(el) {
    if (!el || el.nodeType !== 1) return false;
    if (el.id === 'wDetailDescInput' || el.isContentEditable) return true;
    if (el.tagName === 'TEXTAREA') return !el.readOnly && !el.disabled;
    if (el.tagName === 'INPUT') {
      const tp = String(el.type || 'text').toLowerCase();
      return !el.readOnly && !el.disabled && !['file', 'checkbox', 'radio', 'button', 'submit', 'reset', 'range', 'color', 'hidden', 'image'].includes(tp);
    }
    return false;
  }

  function shouldPreferTextPaste(e, cd, files) {
    const pastePlain = String(cd?.getData?.('text/plain') || '');
    return Boolean(
      pastePlain.trim()
      && (isEditablePasteEl(e.target) || isEditablePasteEl(document.activeElement))
      && files.every(f => !f?.type || String(f.type).startsWith('image/'))
    );
  }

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
      if (isWidgetImeBlocked(e)) return;
      if (e.key === 'Enter' && !e.shiftKey) {
        e.preventDefault();
        submitQuickAdd(e.ctrlKey || e.metaKey);
      }
    });

    $('#wQuickDesc').addEventListener('keydown', e => {
      if (isWidgetImeBlocked(e)) return;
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
      if (!files.length) return;
      if (shouldPreferTextPaste(e, cd, files)) return;
      e.preventDefault();
      addFilesToCreateModal(files);
    });

    $('#wCreateModal').addEventListener('dragover', e => {
      if (!hasDragFiles(e)) return;
      e.preventDefault();
      $('#wCreateModal').classList.add('is-dragover');
    });
    $('#wCreateModal').addEventListener('dragleave', e => { if (!e.currentTarget.contains(e.relatedTarget)) $('#wCreateModal').classList.remove('is-dragover'); });
    $('#wCreateModal').addEventListener('drop', e => {
      if (!hasDragFiles(e)) return;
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

  // ── Centered Floating AI Station Dispatch Dock Controller (pane=dispatch) ──
  function reportDispatchCardRects() {
    if (!IS_DISPATCH_WINDOW || state.preflightState || !state.dispatchState.stations.length) return;
    const vw = window.innerWidth || 1;
    const vh = window.innerHeight || 1;
    const cardEl = $('#wDispatchCard');
    const cr = cardEl ? cardEl.getBoundingClientRect() : { left: 0, top: 0, right: vw, bottom: vh };
    const dockBox = { u0: cr.left / vw, v0: cr.top / vh, u1: cr.right / vw, v1: cr.bottom / vh };
    const cards = [];
    document.querySelectorAll('#wDispatchGrid .w-station-card[data-station-id]').forEach(el => {
      const r = el.getBoundingClientRect();
      cards.push({
        stationId: el.dataset.stationId || '',
        stationName: el.dataset.stationName || '',
        ready: el.dataset.stationReady === '1',
        u0: r.left / vw,
        v0: r.top / vh,
        u1: r.right / vw,
        v1: r.bottom / vh,
      });
    });
    callBackend('setDesktopWidgetDispatchCards', { cards, dockBox }).catch(() => {});
  }

  function renderDispatchDock(payload) {
    const p = payload || {};
    const taskIds = Array.isArray(p.taskIds) ? p.taskIds.filter(Boolean) : [];
    const titles = Array.isArray(p.titles) ? p.titles : [];
    const stations = Array.isArray(p.stations) ? p.stations : [];
    const mode = p.mode === 'pick' ? 'pick' : 'drag';
    closePfSlashMenu();
    if (state.preflightState?.stagedAttachments) revokeStagedPreviews(state.preflightState.stagedAttachments);
    state.dispatchState = { taskIds, titles, stations, mode, hoveredStationId: '', busy: false };
    state.preflightState = null;
    state.preflightExpanded = false;
    syncPreflightMaxIcon();

    if ($('#wDispatchCard')) $('#wDispatchCard').hidden = false;
    if ($('#wDispatchPreflight')) $('#wDispatchPreflight').hidden = true;
    document.body.classList.toggle('is-drag-overlay', mode === 'drag');

    const overlay = $('#wDispatchResultOverlay');
    if (overlay) overlay.hidden = true;

    const cursorGhost = $('#wDispatchCursorGhost');
    if (cursorGhost) {
      cursorGhost.hidden = true;
      cursorGhost.classList.toggle('is-batch-drag', taskIds.length > 1);
      const gt = $('#wDispatchGhostTitle');
      const gc = $('#wDispatchGhostCount');
      const gp = $('#wDispatchGhostPill');
      if (gt) gt.textContent = titles[0] || '待办任务';
      if (gc) {
        gc.hidden = taskIds.length <= 1;
        if (taskIds.length > 1) gc.textContent = `共 ${taskIds.length} 项`;
      }
      if (gp) gp.textContent = taskIds.length > 1 ? `松手派发 ${taskIds.length} 项` : '拖到工位松手派发';
    }

    const titleEl = $('#wDispatchTitle');
    const subEl = $('#wDispatchSub');
    const closeBtn = $('#wDispatchCloseBtn');
    const footEl = $('#wDispatchFoot');
    const gridEl = $('#wDispatchGrid');
    if (!gridEl) return;

    if (closeBtn) closeBtn.hidden = mode !== 'pick';
    if (taskIds.length > 1) {
      if (titleEl) titleEl.textContent = `批量派发 · 共 ${taskIds.length} 项任务`;
      const previewTitles = titles.slice(0, 2).join('、') + (titles.length > 2 ? ` 等 ${titles.length} 项` : '');
      if (subEl) {
        subEl.textContent = previewTitles || '';
        subEl.hidden = !subEl.textContent;
      }
    } else {
      if (titleEl) titleEl.textContent = titles[0] ? `派发：${titles[0]}` : '派发到 AI 工位';
      if (subEl) {
        subEl.textContent = '';
        subEl.hidden = true;
      }
    }
    if (footEl) {
      footEl.textContent = '';
      footEl.hidden = true;
    }

    if (stations.length === 0) {
      gridEl.innerHTML = `<div class="w-dispatch-empty">当前没有已配置的 AI 工位</div>`;
    } else {
      const ctaText = mode === 'pick' ? '点击立即派发 ↗' : '松手立即派发 ✦';
      gridEl.innerHTML = stations.map(st => {
        const ready = Boolean(st.ready);
        const name = String(st.name || st.id || 'AI 工位');
        const initial = name.trim().slice(0, 1).toUpperCase() || 'A';
        const running = Number(st.runningCount || 0);
        const metaTxt = ready
          ? (running > 0 ? `在线就绪 · ${running} 运行中` : (st.role || '在线就绪 · 空闲'))
          : (st.reason ? `未就绪 · ${st.reason}` : '未就绪');
        return `
          <button type="button" class="w-station-card ${ready ? '' : 'is-offline'}" data-station-id="${esc(st.id)}" data-station-name="${esc(name)}" data-station-ready="${ready ? '1' : '0'}" ${ready ? '' : 'disabled'}>
            <div class="w-station-card-top">
              <span class="w-station-avatar">${esc(initial)}</span>
              <span class="w-station-dot" title="${ready ? '在线就绪' : '未就绪'}"></span>
            </div>
            <div class="w-station-name" title="${esc(name)}">${esc(name)}</div>
            <div class="w-station-meta" title="${esc(metaTxt)}">${esc(metaTxt)}</div>
            <div class="w-station-drop-cta">${ready ? ctaText : '暂不可用'}</div>
          </button>
        `;
      }).join('');
    }
    requestAnimationFrame(() => reportDispatchCardRects());
  }

  function applyDispatchDockHover(hoverPayload) {
    if (!IS_DISPATCH_WINDOW || state.preflightState) return;
    const hp = (hoverPayload && typeof hoverPayload === 'object') ? hoverPayload : { inside: Boolean(hoverPayload), stationId: String(hoverPayload || '') };
    const stId = hp.inside ? String(hp.stationId || '') : '';

    // Move the real lifted task bar smoothly under the live OS cursor across the entire monitor!
    const cursorGhost = $('#wDispatchCursorGhost');
    if (cursorGhost && state.dispatchState.mode === 'drag') {
      if (hp.inside && typeof hp.u === 'number' && typeof hp.v === 'number') {
        const vw = window.innerWidth || 1;
        const vh = window.innerHeight || 1;
        const px = Math.round(hp.u * vw) - 56;
        const py = Math.round(hp.v * vh) - 14;
        cursorGhost.hidden = false;
        cursorGhost.style.transform = `translate3d(${px}px, ${py}px, 0) scale(1.03)`;
      } else {
        cursorGhost.hidden = true;
      }
    }

    if (state.dispatchState.hoveredStationId === stId) return;
    state.dispatchState.hoveredStationId = stId;
    let hoveredName = '';
    let hoveredReady = false;
    document.querySelectorAll('#wDispatchGrid .w-station-card[data-station-id]').forEach(el => {
      const hit = Boolean(stId) && el.dataset.stationId === stId;
      el.classList.toggle('is-drop-hover', hit);
      if (hit) {
        hoveredName = el.dataset.stationName || stId;
        hoveredReady = el.dataset.stationReady === '1';
      }
    });
    const gp = $('#wDispatchGhostPill');
    if (gp) {
      if (hoveredName && hoveredReady) gp.textContent = `松手派给 ${hoveredName}`;
      else if (hoveredName && !hoveredReady) gp.textContent = '工位未就绪';
      else gp.textContent = state.dispatchState.taskIds.length > 1 ? `松手派发 ${state.dispatchState.taskIds.length} 项` : '拖到工位松手派发';
    }
    const footEl = $('#wDispatchFoot');
    if (footEl) {
      if (hoveredName && hoveredReady) {
        const cnt = state.dispatchState.taskIds.length;
        footEl.textContent = cnt > 1
          ? `松手立即将 ${cnt} 项任务派发给「${hoveredName}」`
          : `松手立即派发给「${hoveredName}」`;
        footEl.hidden = false;
      } else if (hoveredName && !hoveredReady) {
        footEl.textContent = `「${hoveredName}」当前未就绪，请拖到其他在线工位`;
        footEl.hidden = false;
      } else {
        footEl.textContent = '';
        footEl.hidden = true;
      }
    }
  }

  // ── StarHelm-Matched Dispatch Preflight Confirmation Controller (inside pane=dispatch, never opens main window!) ──
  const WIDGET_SLASH_COMMANDS = [
    { cmd: '/help',        desc: '查看所有可用命令与快捷键说明' },
    { cmd: '/skills',      desc: '浏览和管理 Agent 技能（Skills）' },
    { cmd: '/compact',     desc: '压缩当前会话上下文，释放 Token 空间' },
    { cmd: '/clear',       desc: '清空当前对话上下文并开始新话题' },
    { cmd: '/model',       desc: '切换当前会话模型与推理强度' },
    { cmd: '/cs',          desc: '在代码库中快速搜索符号、类与文件' },
    { cmd: '/plan',        desc: '进入分步规划模式，先出方案再动手' },
    { cmd: '/review',      desc: '对当前代码改动执行严格代码审查' },
    { cmd: '/status',      desc: '查看当前会话状态、上下文占比与配额' },
    { cmd: '/mcp',         desc: '查看与管理当前挂载的 MCP 工具服务' },
    { cmd: '/resume',      desc: '列出并恢复历史会话记录' },
    { cmd: '/cost',        desc: '统计本次会话的 Token 与费用消耗' },
    { cmd: '/init',        desc: '初始化或生成项目级规则说明文件' },
    { cmd: '/permissions', desc: '查看或调整终端与工具审批权限策略' },
    { cmd: '/doctor',      desc: '诊断当前 CLI 运行环境与配置问题' },
    { cmd: '/goal',        desc: '设定持续推进直至彻底达成的长期目标' },
    { cmd: '/learn',       desc: '把本次排错经验或规范沉淀为持久规则' },
  ];

  const DEFAULT_WIDGET_TEMPLATES = [
    { label: '先查根因再改', slash: 'rootcause', category: '排障', pinned: true, text: '先输出根因分析与改动方案，确认后再改代码。' },
    { label: '改完跑单测', slash: 'test', category: '研发', pinned: true, text: '改完跑通相关单元测试并附结果。' },
    { label: '仅排查不改码', slash: 'readonly', category: '排障', pinned: true, text: '仅做排查定位，不要修改任何代码。' },
  ];

  function normalizeTemplateSlash(raw) {
    return String(raw || '').trim().replace(/^[/\\]+/, '').replace(/\s+/g, '').slice(0, 24);
  }

  function isHostSubAgentStation(stationId) {
    return stationId === 'orca' || stationId === 't3code';
  }

  function pfModelPlaceholderFor(st, subAgentId) {
    if (!st) return '例如：opus / sonnet / gpt-5.4';
    const effId = isHostSubAgentStation(st.id) && subAgentId ? subAgentId : st.id;
    if (effId === 'codex') return '留空跟随 Codex 默认（如 gpt-5.4 / o3）';
    if (effId === 'cursor') return '留空跟随 Cursor 默认（如 auto / claude-4-sonnet）';
    if (effId === 'deepseek_harness') return '留空跟随 dsh 配置（如 deepseek-chat）';
    if (st.isCustom) return `默认：${(st.availableModels || [])[0] || '自定义模型'}`;
    return '例如：opus / sonnet / gpt-5.4';
  }

  function pfGetTemplates(pf) {
    const list = pf?.promptTemplates;
    return (Array.isArray(list) && list.length) ? list : DEFAULT_WIDGET_TEMPLATES;
  }

  function pfExtractSlashToken(inp) {
    if (!inp) return null;
    const val = String(inp.value || '');
    const caret = typeof inp.selectionStart === 'number' ? inp.selectionStart : val.length;
    const before = val.slice(0, caret);
    const m = before.match(/(?:^|[\s\n])(\/[^\s\n/]*)$/);
    if (!m) return null;
    const token = m[1];
    return { query: token.slice(1).toLowerCase(), start: caret - token.length, end: caret };
  }

  function revokeStagedPreviews(list) {
    if (!Array.isArray(list)) return;
    for (const a of list) {
      if (a?.isBlobPreview && a.previewUrl) {
        try { URL.revokeObjectURL(a.previewUrl); } catch {}
        a.previewUrl = '';
      }
    }
  }

  function pfBuildSlashCatalog(pf) {
    if (pf && Array.isArray(pf._slashCatalog)) return pf._slashCatalog;
    const seen = new Set();
    const out = [];
    const pushItem = (it, kind) => {
      const k = String(it.cmd || '').toLowerCase() + '|' + kind + '|' + String(it.label || '').toLowerCase();
      if (!it.cmd || seen.has(k)) return;
      seen.add(k);
      out.push({
        cmd: it.cmd,
        label: it.label || '',
        slash: it.slash || '',
        category: it.category || '',
        pinned: Boolean(it.pinned),
        desc: it.desc || '',
        kind: it.kind || kind,
        source: it.source || '',
        insertText: it.insertText !== undefined ? it.insertText : '',
      });
    };
    const tpls = [...pfGetTemplates(pf)].sort((a, b) => (b?.pinned ? 1 : 0) - (a?.pinned ? 1 : 0));
    for (const tpl of tpls) {
      const lbl = String(tpl?.label || '').trim();
      const body = String(tpl?.text || '').trim();
      if (!lbl || !body) continue;
      const alias = normalizeTemplateSlash(tpl?.slash || '');
      pushItem({
        cmd: '/' + (alias || lbl),
        label: lbl,
        slash: alias,
        category: String(tpl?.category || '').trim(),
        pinned: Boolean(tpl?.pinned),
        desc: body.replace(/\s*\n+\s*/g, ' · '),
        kind: 'template',
        insertText: body,
      }, 'template');
    }
    for (const s of (pf?.skills || [])) {
      pushItem({ cmd: s.cmd || ('/' + s.name), label: s.name || '', desc: s.desc || '', source: s.source || '', kind: 'skill' }, 'skill');
    }
    for (const c of WIDGET_SLASH_COMMANDS) {
      pushItem(c, 'cmd');
    }
    if (pf) pf._slashCatalog = out;
    return out;
  }

  let pfSlashItems = [];
  let pfSlashActiveIdx = 0;

  function closePfSlashMenu() {
    const menu = $('#wPfSlashMenu');
    if (menu) { menu.hidden = true; menu.innerHTML = ''; }
    pfSlashItems = [];
    pfSlashActiveIdx = 0;
  }

  function positionPfSlashMenu() {
    const inp = $('#wPfNote');
    const menu = $('#wPfSlashMenu');
    if (!inp || !menu || menu.hidden) return;
    const r = inp.getBoundingClientRect();
    const vh = window.innerHeight || 630;
    const vw = window.innerWidth || 880;
    const spaceAbove = Math.max(0, r.top - 14);
    const spaceBelow = Math.max(0, vh - r.bottom - 14);
    const width = Math.min(vw - 24, Math.max(320, Math.round(r.width)));
    const left = Math.max(12, Math.min(vw - width - 12, Math.round(r.left)));
    menu.style.left = `${left}px`;
    menu.style.width = `${width}px`;
    if (spaceAbove >= 165 || spaceAbove >= spaceBelow) {
      menu.style.top = '';
      menu.style.bottom = `${Math.max(12, Math.round(vh - r.top + 6))}px`;
      menu.style.maxHeight = `${Math.min(238, Math.max(128, Math.round(spaceAbove - 6)))}px`;
    } else {
      menu.style.bottom = '';
      menu.style.top = `${Math.round(r.bottom + 6)}px`;
      menu.style.maxHeight = `${Math.min(238, Math.max(128, Math.round(spaceBelow - 6)))}px`;
    }
  }

  function updatePfSlashMenu() {
    const pf = state.preflightState;
    const inp = $('#wPfNote');
    const menu = $('#wPfSlashMenu');
    if (!pf || !inp || !menu) { closePfSlashMenu(); return; }
    const tok = pfExtractSlashToken(inp);
    if (!tok) { closePfSlashMenu(); return; }
    const q = tok.query;
    const catalog = pfBuildSlashCatalog(pf);
    const tplBoost = q === '模板' || q === 'tpl' || q === 'template' || q === 'mb';
    const scored = [];
    for (const item of catalog) {
      let score = -1;
      const cmdL = item.cmd.toLowerCase();
      const slL = (item.slash || '').toLowerCase();
      const lblL = (item.label || '').toLowerCase();
      const catL = (item.category || '').toLowerCase();
      const descL = (item.desc || '').toLowerCase();
      if (!q) {
        score = item.kind === 'template' ? (item.pinned ? 2 : 1) : 0;
      } else if (tplBoost && item.kind === 'template') {
        score = item.pinned ? 5 : 4;
      } else if (cmdL.startsWith('/' + q) || (slL && slL.startsWith(q))) {
        score = 4;
      } else if (lblL && lblL.startsWith(q)) {
        score = 3.5;
      } else if (cmdL.includes(q) || lblL.includes(q)) {
        score = 2.5;
      } else if (catL && catL.includes(q)) {
        score = 2;
      } else if (descL.includes(q) || (item.source || '').toLowerCase().includes(q)) {
        score = 1;
      }
      if (score >= 0) scored.push({ item, score });
    }
    if (!scored.length) { closePfSlashMenu(); return; }
    scored.sort((a, b) => b.score - a.score);
    pfSlashItems = scored.slice(0, 16).map(x => x.item);
    pfSlashActiveIdx = 0;
    menu.innerHTML = `
      <div class="w-pf-slash-hd">
        <span>匹配 ${pfSlashItems.length} 项（模板 / 本地技能 / 命令）</span>
        <span>↑↓ 选择 · Tab/Enter 插入 · Esc 关闭</span>
      </div>
      <div class="w-pf-slash-list">
        ${pfSlashItems.map((it, idx) => {
          const tagCls = it.kind === 'template' ? 'is-tpl' : (it.kind === 'skill' ? 'is-skill' : '');
          const tagTxt = it.kind === 'template'
            ? (it.category ? `模板·${it.category}` : '模板')
            : (it.kind === 'skill' ? (it.source ? `技能·${it.source}` : '技能') : '命令');
          const primaryDesc = it.kind === 'template' && it.label && it.cmd !== '/' + it.label
            ? `${it.label} · ${it.desc}`
            : it.desc;
          return `<button type="button" class="w-pf-slash-item ${idx === 0 ? 'active' : ''}" data-pf-slash-idx="${idx}">
            <span class="w-pf-slash-cmd">${esc(it.cmd)}</span>
            <span class="w-pf-slash-tag ${tagCls}">${esc(tagTxt)}</span>
            <span class="w-pf-slash-desc">${esc(primaryDesc)}</span>
          </button>`;
        }).join('')}
      </div>
    `;
    menu.hidden = false;
    positionPfSlashMenu();
  }

  function movePfSlashActive(delta) {
    if (!pfSlashItems.length) return;
    pfSlashActiveIdx = (pfSlashActiveIdx + delta + pfSlashItems.length) % pfSlashItems.length;
    const nodes = document.querySelectorAll('#wPfSlashMenu .w-pf-slash-item');
    nodes.forEach((n, i) => {
      n.classList.toggle('active', i === pfSlashActiveIdx);
      if (i === pfSlashActiveIdx) n.scrollIntoView({ block: 'nearest' });
    });
  }

  function applyPfSlashPick(idx) {
    const item = pfSlashItems[idx];
    const inp = $('#wPfNote');
    if (!item || !inp) return;
    const isTpl = item.kind === 'template' && Boolean(item.insertText);
    const textToInsert = isTpl ? String(item.insertText) : String(item.cmd);
    const tok = pfExtractSlashToken(inp);
    const val = String(inp.value || '');
    if (tok) {
      const before = val.slice(0, tok.start);
      const after = val.slice(tok.end);
      const needSpace = !isTpl && !after.startsWith(' ');
      const ins = textToInsert + (needSpace ? ' ' : '');
      inp.value = before + ins + after;
      const pos = before.length + ins.length;
      try { inp.setSelectionRange(pos, pos); } catch {}
    } else {
      inp.value = textToInsert + (isTpl ? '' : ' ');
    }
    closePfSlashMenu();
    inp.focus();
  }

  function syncPfWorktreeAndRepoButtons(pf) {
    const repoSel = $('#wPfRepo');
    const repoVal = repoSel ? repoSel.value : '__noncode__';
    const selOpt = repoSel && repoSel.selectedIndex >= 0 ? repoSel.options[repoSel.selectedIndex] : null;
    const isGitRepo = repoVal !== '__noncode__' && selOpt?.dataset?.git === '1';
    const defBtn = $('#wPfSetDefaultRepo');
    if (defBtn && pf) {
      const samePath = (a, b) => a && b && String(a).replace(/\\/g, '/').toLowerCase() === String(b).replace(/\\/g, '/').toLowerCase();
      const isCurDef = repoVal === '__noncode__'
        ? pf.defaultWorkspace === '__noncode__'
        : samePath(repoVal, pf.defaultWorkspace);
      defBtn.disabled = isCurDef;
      defBtn.textContent = isCurDef ? '当前默认' : '设为默认';
    }
    const wtWrap = $('#wPfWorktreeWrap');
    const wtChk = $('#wPfUseWorktree');
    if (wtWrap && wtChk && pf) {
      const canWt = Boolean(pf.gitWorkbench) && isGitRepo;
      wtWrap.classList.toggle('is-disabled', !canWt);
      wtChk.disabled = !canWt;
      if (!canWt) wtChk.checked = false;
      else wtChk.checked = Boolean(pf.useWorktree);
    }
  }

  function renderPfAttachments(pf) {
    const host = $('#wPfAttachList');
    if (!host || !pf) return;
    const existingAtts = [];
    for (const t of pf.tasks) {
      for (const a of (t.attachments || [])) {
        existingAtts.push({ id: a.id, taskId: t.id, name: a.name, existing: true });
      }
    }
    const stagedAtts = (pf.stagedAttachments || []).map((a, idx) => ({ name: a.name, previewUrl: a.previewUrl || '', existing: false, idx }));
    host.innerHTML = [
      ...existingAtts.map(a => `<span class="w-pf-att-pill" title="任务已有附件：${esc(a.name)}"><span>📎 ${esc(a.name)}</span><button type="button" data-pf-rm-existing="${esc(a.id)}" data-pf-rm-task="${esc(a.taskId)}" title="移除该附件">×</button></span>`),
      ...stagedAtts.map(a => `<span class="w-pf-att-pill" title="本次新增参考附件：${esc(a.name)}">${a.previewUrl ? `<img class="w-pf-att-thumb" src="${a.previewUrl}" alt="" />` : ''}<span>${a.previewUrl ? '' : '📎 '}${esc(a.name)}</span><button type="button" data-pf-rm-att="${a.idx}" title="移除">×</button></span>`),
    ].join('');
  }

  function renderPfSubAgentModels(pf, st) {
    let availModels = st?.availableModels || [];
    if (isHostSubAgentStation(st?.id) && Array.isArray(st?.subAgents)) {
      const activeSub = st.subAgents.find(s => s.id === pf.subAgent);
      if (activeSub && Array.isArray(activeSub.availableModels) && activeSub.availableModels.length) {
        availModels = activeSub.availableModels;
      }
    }
    const dl = $('#wPfModelList');
    if (dl) dl.innerHTML = availModels.map(m => `<option value="${esc(m)}"></option>`).join('');
    const modelInp = $('#wPfModel');
    if (modelInp) {
      upgradeDatalistInput(modelInp);
      if (ddState.comboEl === modelInp) closeComboPop(false);
      modelInp.value = pf.model || '';
      modelInp.placeholder = pfModelPlaceholderFor(st, pf.subAgent);
    }
  }

  function applyPreflightStationDefaults(pf, stationObj, firstTask) {
    if (!pf || !stationObj) return;
    const matchTask = firstTask && firstTask.bay === stationObj.id ? firstTask : null;
    pf.model = String(matchTask?.model || stationObj.defaultModel || '').trim();
    pf.effort = String(matchTask?.effort || stationObj.defaultEffort || '').trim();
    pf.mode = String(matchTask?.mode || stationObj.defaultMode || 'autonomous_local').trim() || 'autonomous_local';
    pf.sandbox = String(matchTask?.sandbox || stationObj.defaultSandbox || '').trim();
    if (isHostSubAgentStation(stationObj.id)) {
      const subs = Array.isArray(stationObj.subAgents) ? stationObj.subAgents : [];
      const defaultSub = subs.find(s => s.default)?.id || subs[0]?.id || '';
      pf.subAgent = String(matchTask?.subAgent || stationObj.defaultSubAgent || defaultSub || '').trim();
    } else {
      pf.subAgent = '';
    }
  }

  function renderDispatchPreflight() {
    const pf = state.preflightState;
    if (!IS_DISPATCH_WINDOW || !pf) return;

    document.body.classList.remove('is-drag-overlay');
    if ($('#wDispatchCard')) $('#wDispatchCard').hidden = true;
    if ($('#wDispatchCursorGhost')) $('#wDispatchCursorGhost').hidden = true;
    if ($('#wDispatchPreflight')) $('#wDispatchPreflight').hidden = false;
    if ($('#wPfResultOverlay')) $('#wPfResultOverlay').hidden = true;

    const hosts = getWidgetDispatchHosts(pf.peers, pf.selfHostId, pf.selfHostName);
    let selectedHost = pf.targetHostId
      ? (hosts.find(h => !h.isSelf && h.hostId === pf.targetHostId && h.reachable) || null)
      : null;
    if (pf.targetHostId && !selectedHost) pf.targetHostId = '';
    const isRemoteHost = Boolean(selectedHost && !selectedHost.isSelf);

    const hostRowEl = $('#wPfHostRow');
    if (hostRowEl) {
      if (hosts.length >= 2) {
        hostRowEl.hidden = false;
        hostRowEl.innerHTML = `<span class="w-pf-host-lbl">执行主机</span><div class="w-pf-host-pills">${hosts.map(h => {
          const isAct = h.isSelf ? !isRemoteHost : (selectedHost?.hostId === h.hostId);
          const dotCls = h.isSelf ? 'is-ok' : (!h.online ? 'is-offline' : (h.reachable ? 'is-ok' : 'is-amber'));
          const tip = h.isSelf ? `本机执行（${h.hostName} · ${h.loadText || '空闲'}）` : (!h.online ? `「${h.hostName}」离线` : (!h.reachable ? `「${h.hostName}」未开直连` : `远程派发到「${h.hostName}」（${h.loadText}）`));
          const loadHtml = (h.loadText && !(h.isSelf && h.loadText === '本机')) ? `<em class="w-pf-host-load">${esc(h.loadText)}</em>` : '';
          return `<button type="button" class="w-pf-host-pill${isAct ? ' active' : ''}" data-pf-host="${esc(h.isSelf ? '' : h.hostId)}"${!h.reachable ? ' disabled' : ''} title="${esc(tip)}"><i class="w-pf-host-dot ${dotCls}"></i><span>${h.isSelf ? `本机 (${esc(h.hostName)})` : esc(h.hostName)}</span>${loadHtml}</button>`;
        }).join('')}</div>`;
      } else {
        hostRowEl.hidden = true;
        hostRowEl.innerHTML = '';
      }
    }

    const localStations = pf.stations || [];
    let stations = localStations;
    let remoteAdvertised = false;
    if (isRemoteHost) {
      const rList = Array.isArray(selectedHost.readyStations) ? selectedHost.readyStations : [];
      if (rList.length > 0) {
        remoteAdvertised = true;
        const rMap = new Map(rList.filter(s => s && s.id).map(s => [String(s.id), s]));
        const seen = new Set();
        stations = localStations.map(ls => {
          seen.add(ls.id);
          const rs = rMap.get(ls.id);
          return rs
            ? { ...ls, name: rs.name || ls.name, ready: rs.ready !== false, reason: rs.ready === false ? `「${selectedHost.hostName}」上未就绪` : '', defaultModel: rs.defaultModel || ls.defaultModel || '', subAgents: (Array.isArray(rs.subAgents) && rs.subAgents.length) ? rs.subAgents : ls.subAgents }
            : { ...ls, ready: false, reason: `「${selectedHost.hostName}」上未就绪` };
        });
        for (const rs of rList) {
          if (!rs || !rs.id || seen.has(rs.id)) continue;
          stations.push({ id: rs.id, name: rs.name || rs.id, ready: rs.ready !== false, reason: '', defaultModel: rs.defaultModel || '', subAgents: Array.isArray(rs.subAgents) ? rs.subAgents : [] });
        }
      } else {
        stations = localStations.map(s => ({ ...s, ready: true }));
      }
    }
    pf._effectiveStations = stations;

    const remoteStripEl = $('#wPfRemoteStrip');
    if (remoteStripEl) {
      if (isRemoteHost) {
        remoteStripEl.hidden = false;
        remoteStripEl.textContent = `将在「${selectedHost.hostName}」执行，实时终端与结果将自动同步回本机${!remoteAdvertised ? '（目标主机未上报工位状态）' : ''}`;
      } else {
        remoteStripEl.hidden = true;
        remoteStripEl.textContent = '';
      }
    }

    const readyStations = stations.filter(s => s.ready);
    const visibleStations = readyStations.length ? readyStations : stations;
    const hiddenUnreadyStations = isRemoteHost && remoteAdvertised && readyStations.length > 0
      ? stations.filter(s => !s.ready)
      : [];
    let st = visibleStations.find(s => s.id === pf.stationId && s.ready)
      || visibleStations.find(s => s.ready)
      || visibleStations.find(s => s.id === pf.stationId)
      || visibleStations[0]
      || { id: pf.stationId || 'claude', name: 'AI 工位', ready: false };
    if (st.id && (st.id !== pf.stationId || pf._reapplyDefaultsOnHostSwitch)) {
      pf.stationId = st.id;
      pf._reapplyDefaultsOnHostSwitch = false;
      applyPreflightStationDefaults(pf, st, null);
    }

    const isMulti = pf.tasks.length >= 2;
    const isDesktopBay = isHostSubAgentStation(st.id);
    const isCloudStation = st.id === 'cloud_ai';
    const showCodeEnv = Boolean(pf.codeWorkspace) && !isCloudStation;

    $('#wPfTitle').textContent = isMulti
      ? `批量派发 ${pf.tasks.length} 项任务 → ${st.name}`
      : `派发前补充信息 → ${st.name}`;

    const hiddenUnreadyNoteHTML = hiddenUnreadyStations.length > 0
      ? `<span class="w-pf-bay-unready-note" style="font-size:11px;color:var(--w-text-3);padding:0 4px;white-space:nowrap;" title="${esc(hiddenUnreadyStations.map(s => `${s.name}${s.reason ? `（${s.reason}）` : ''}`).join('、'))}">+${hiddenUnreadyStations.length} 个工位未就绪</span>`
      : '';
    $('#wPfStationPills').innerHTML = visibleStations.map(s => `
      <button type="button" class="w-pf-bay ${s.id === st.id ? 'active' : ''}" data-pf-bay="${esc(s.id)}" ${s.ready ? '' : `disabled title="${esc(s.reason || '未就绪')}"`}>
        <span class="w-pf-bay-dot"></span>
        <span>${esc(s.name)}</span>
      </button>
    `).join('') + hiddenUnreadyNoteHTML;

    const skipEl = $('#wPfSkipBanner');
    if (skipEl) {
      if (pf.skippedNames && pf.skippedNames.length > 0) {
        skipEl.hidden = false;
        skipEl.textContent = `已自动跳过 ${pf.skippedNames.length} 项不可派发任务（已完成或执行中）：${pf.skippedNames.slice(0, 2).join('、')}${pf.skippedNames.length > 2 ? ' 等' : ''}`;
      } else {
        skipEl.hidden = true;
      }
    }

    // Single vs Multi task display
    if (isMulti) {
      $('#wPfSingleHost').hidden = true;
      $('#wPfMultiHost').hidden = false;
      $('#wPfStratRow').querySelectorAll('[data-pf-strat]').forEach(btn => {
        btn.classList.toggle('active', btn.dataset.pfStrat === pf.strategy);
      });
      $('#wPfTaskList').innerHTML = pf.tasks.map((t, idx) => `
        <div class="w-pf-task-item">
          <span class="w-pf-task-name" title="${esc(t.title)}">${idx + 1}. ${esc(t.title)}</span>
          <div class="w-pf-task-acts">
            <button type="button" data-pf-up="${idx}" ${idx === 0 ? 'disabled' : ''} title="上移">↑</button>
            <button type="button" data-pf-down="${idx}" ${idx === pf.tasks.length - 1 ? 'disabled' : ''} title="下移">↓</button>
            <button type="button" data-pf-rm="${idx}" title="移出本次派发">×</button>
          </div>
        </div>
      `).join('');
    } else {
      $('#wPfMultiHost').hidden = true;
      $('#wPfSingleHost').hidden = false;
      const t = pf.tasks[0];
      const rawSrc = String(t?.srcLbl || '待办任务');
      const srcLbl = pf.didaEnabled ? rawSrc : rawSrc.replace(/钉钉→滴答/g, '钉钉');
      const metaParts = [];
      if (t?.sourceProject && !srcLbl.includes(t.sourceProject)) metaParts.push(t.sourceProject);
      if (t?.sourceRequester) metaParts.push(`提出人：${t.sourceRequester}`);
      if (t?.sourceAssignee) metaParts.push(`处理人：${t.sourceAssignee}`);
      const rawDesc = stripInternalDingTalkAnchors(t?.description || '')
        || (Array.isArray(t?.fields) ? t.fields.map(f => `**${f.k}**：${f.v}`).join('\n') : '');
      $('#wPfSingleHost').innerHTML = t ? `
        <div class="w-pf-single-top">
          <span>${esc(srcLbl)}${metaParts.length ? ' · ' + esc(metaParts.join(' · ')) : ''}</span>
          <span>${esc(t.due || '')}</span>
        </div>
        <div class="w-pf-single-title">${esc(t.title)}</div>
        ${rawDesc ? `<div class="w-pf-single-desc">${renderMarkdownRich(rawDesc, t.id)}</div>` : ''}
      ` : '';
    }

    // Full Prompt Templates (sorted by pinned desc) + inline "+ 存为模板" & "管理"
    const tpls = pfGetTemplates(pf)
      .map((tpl, idx) => ({ tpl, idx }))
      .sort((a, b) => (b.tpl?.pinned ? 1 : 0) - (a.tpl?.pinned ? 1 : 0) || a.idx - b.idx)
      .map(x => x.tpl);
    pf._renderedTpls = tpls;
    $('#wPfTemplates').innerHTML = [
      ...tpls.map((tpl, idx) => {
        const alias = normalizeTemplateSlash(tpl.slash || '');
        const tip = (alias ? `/${alias} · ` : '') + (tpl.text || '');
        return `<button type="button" class="w-pf-tpl-chip" data-pf-tpl="${idx}" title="${esc(tip)}">+ ${esc(tpl.label)}</button>`;
      }),
      `<button type="button" class="w-pf-tpl-chip is-add" id="wPfOpenSaveTpl" title="将常用指令保存为模板">+ 存为模板</button>`,
      `<button type="button" class="w-pf-tpl-chip is-manage" id="wPfManageTpls" title="在星舵设置中管理全部指令模板">管理</button>`,
    ].join('');

    // Attachments list (existing on tasks with remove button + newly staged in preflight with image thumb)
    renderPfAttachments(pf);

    // Right-column runtime parameters
    if ($('#wPfRepoField')) $('#wPfRepoField').hidden = !showCodeEnv;
    if ($('#wPfModeField')) $('#wPfModeField').hidden = !showCodeEnv;
    if ($('#wPfEffortField')) $('#wPfEffortField').hidden = isCloudStation;
    if ($('#wPfSandboxField')) $('#wPfSandboxField').hidden = !showCodeEnv;
    if ($('#wPfGuards')) $('#wPfGuards').hidden = !showCodeEnv;

    const repoSel = $('#wPfRepo');
    if ($('#wPfSetDefaultRepo')) $('#wPfSetDefaultRepo').hidden = isRemoteHost;
    if ($('#wPfAddRepo')) $('#wPfAddRepo').hidden = isRemoteHost;
    if (repoSel && showCodeEnv) {
      if (isRemoteHost) {
        const remoteRepos = Array.isArray(selectedHost.repoEntries) ? selectedHost.repoEntries : [];
        const firstTask = pf.tasks[0];
        const prevRemoteVal = repoSel.dataset.repoScope === `remote:${selectedHost.hostId}` ? repoSel.value : (pf.repoCanonicalId || '');
        repoSel.dataset.repoScope = `remote:${selectedHost.hostId}`;
        repoSel.innerHTML = [
          `<option value="" data-git="1">自动匹配「${esc(selectedHost.hostName)}」对应仓库</option>`,
          ...remoteRepos.map(r => `<option value="${esc(r.canonicalId)}" data-git="1">${esc(r.name)} (${esc(r.canonicalId)})</option>`),
          `<option value="__noncode__" data-git="0">非代码任务 · 目标主机独立目录</option>`,
        ].join('');
        if (prevRemoteVal && [...repoSel.options].some(o => o.value === prevRemoteVal)) {
          repoSel.value = prevRemoteVal;
        } else if (firstTask && !firstTask.isCodeTask && firstTask.source !== 'yunxiao') {
          repoSel.value = '__noncode__';
        } else {
          repoSel.value = '';
        }
        pf.repoCanonicalId = repoSel.value === '__noncode__' ? '' : repoSel.value;
      } else {
        const defWs = String(pf.defaultWorkspace || '').trim();
        const samePath = (a, b) => a && b && String(a).replace(/\\/g, '/').toLowerCase() === String(b).replace(/\\/g, '/').toLowerCase();
        const firstTask = pf.tasks[0];
        const hintStr = ((firstTask?.sourceProject || '') + ' ' + (firstTask?.title || '')).toLowerCase();
        const rawRepos = [...(pf.repos || [])];
        if (defWs && defWs !== '__noncode__' && !rawRepos.some(r => samePath(r.path, defWs))) {
          rawRepos.unshift({ name: defWs.split(/[\\/]/).filter(Boolean).pop() || defWs, path: defWs, isGit: false });
        }
        const taskRepo = String(firstTask?.repoPath || '').trim();
        if (taskRepo && taskRepo !== '__noncode__' && !rawRepos.some(r => samePath(r.path, taskRepo))) {
          rawRepos.unshift({ name: taskRepo.split(/[\\/]/).filter(Boolean).pop() || taskRepo, path: taskRepo, isGit: Boolean(firstTask?.isCodeTask) });
        }
        rawRepos.sort((a, b) => {
          const aDef = samePath(a.path, defWs) ? 1 : 0;
          const bDef = samePath(b.path, defWs) ? 1 : 0;
          if (aDef !== bDef) return bDef - aDef;
          const aMatch = hintStr && (hintStr.includes(String(a.name || '').toLowerCase()) || String(a.name || '').toLowerCase().includes(hintStr.trim())) ? 1 : 0;
          const bMatch = hintStr && (hintStr.includes(String(b.name || '').toLowerCase()) || String(b.name || '').toLowerCase().includes(hintStr.trim())) ? 1 : 0;
          return bMatch - aMatch;
        });
        repoSel.dataset.repoScope = 'local';
        repoSel.innerHTML = [
          ...rawRepos.map(r => {
            const isDef = samePath(r.path, defWs);
            const tag = r.isGit ? ' · Git' : '';
            return `<option value="${esc(r.path)}" data-git="${r.isGit ? '1' : '0'}">${isDef ? '★ 默认 · ' : ''}${esc(r.name)} (${esc(r.path)})${tag}</option>`;
          }),
          `<option value="__noncode__" data-git="0">${defWs === '__noncode__' ? '★ 默认 · ' : ''}非代码任务 · 独立工作目录</option>`,
        ].join('');
        const opts = [...repoSel.options];
        const matchPf = pf.repoPath ? opts.find(o => samePath(o.value, pf.repoPath)) : null;
        const matchDef = defWs ? opts.find(o => samePath(o.value, defWs)) : null;
        if (matchPf) {
          repoSel.value = matchPf.value;
        } else if (pf.repoPath === '__noncode__') {
          repoSel.value = '__noncode__';
        } else if (matchDef) {
          repoSel.value = matchDef.value;
        } else if (firstTask && !firstTask.isCodeTask && firstTask.source !== 'yunxiao') {
          repoSel.value = '__noncode__';
        } else if (rawRepos.length > 0) {
          repoSel.value = rawRepos[0].path;
        } else {
          repoSel.value = '__noncode__';
        }
        pf.repoPath = repoSel.value;
      }
    }

    const modeSel = $('#wPfMode');
    if (modeSel) {
      modeSel.disabled = isDesktopBay;
      modeSel.value = pf.mode || 'autonomous_local';
    }
    const sandboxSel = $('#wPfSandbox');
    if (sandboxSel) {
      sandboxSel.disabled = isDesktopBay;
      sandboxSel.value = pf.sandbox || '';
    }
    const subWrap = $('#wPfSubAgentWrap');
    const subSel = $('#wPfSubAgent');
    if (subWrap && subSel) {
      if (isDesktopBay && Array.isArray(st.subAgents) && st.subAgents.length > 0) {
        subWrap.hidden = false;
        $('#wPfSubAgentLabel').textContent = st.id === 't3code' ? 'T3 Code 内部智能体' : 'Orca 内部智能体';
        subSel.innerHTML = st.subAgents.map(sa =>
          `<option value="${esc(sa.id)}">${esc(sa.name || sa.id)}${sa.default ? '（默认）' : ''}</option>`
        ).join('');
        const validSub = st.subAgents.some(s => s.id === pf.subAgent) ? pf.subAgent : '';
        subSel.value = validSub || st.subAgents.find(s => s.default)?.id || st.subAgents[0]?.id || '';
        pf.subAgent = subSel.value;
      } else {
        subWrap.hidden = true;
      }
    }
    renderPfSubAgentModels(pf, st);
    const effSel = $('#wPfEffort');
    if (effSel) effSel.value = pf.effort || '';

    const crChk = $('#wPfAutoCrossReview');
    if (crChk) crChk.checked = Boolean(pf.autoCrossReview);
    syncPfWorktreeAndRepoButtons(pf);

    const isShelvedSingle = !isMulti && pf.tasks[0]?.st === 'shelved';
    const submitSplit = $('#wPfSubmitSplit');
    if (submitSplit) submitSplit.classList.toggle('is-single-only', isMulti || !st.ready || isShelvedSingle);
    const schedBtn = $('#wPfSchedBtn');
    if (schedBtn) schedBtn.disabled = !st.ready || pf.submitting || isMulti || isShelvedSingle;

    const submitBtn = $('#wPfSubmitBtn');
    if (submitBtn) {
      submitBtn.disabled = !st.ready || pf.submitting;
      const hostSuffix = isRemoteHost ? `到「${selectedHost.hostName}」` : '';
      submitBtn.textContent = pf.submitting
        ? '派发启动中…'
        : (!st.ready ? `${st.name} 未就绪` : (isMulti
            ? (pf.strategy === 'merge' ? `合并启动${hostSuffix} ${st.name}（占 1 槽）→` : `拆成 ${pf.tasks.length} 项启动${hostSuffix} →`)
            : (isRemoteHost ? `派发到「${selectedHost.hostName}」· ${st.name} →` : `确认并启动 ${st.name} →`)));
    }
  }

  function syncPreflightMaxIcon() {
    const svg = $('#wPfMaxSvg');
    if (svg) {
      svg.innerHTML = state.preflightExpanded
        ? '<polyline points="4 14 10 14 10 20"/><polyline points="20 10 14 10 14 4"/><line x1="14" y1="10" x2="21" y2="3"/><line x1="3" y1="21" x2="10" y2="14"/>'
        : '<polyline points="15 3 21 3 21 9"/><polyline points="9 21 3 21 3 15"/><line x1="21" y1="3" x2="14" y2="10"/><line x1="3" y1="21" x2="10" y2="14"/>';
    }
    const btn = $('#wPfMaxBtn');
    if (btn) {
      const lbl = state.preflightExpanded ? '还原窗口' : '最大化窗口';
      btn.title = `${lbl}（双击标题栏也可切换）`;
      btn.setAttribute('aria-label', lbl);
    }
    $('#wDispatchPreflight')?.classList.toggle('is-maximized', Boolean(state.preflightExpanded));
  }

  async function toggleDispatchPreflightMax() {
    try {
      const res = await callBackend('toggleDesktopWidgetDispatchMax');
      state.preflightExpanded = Boolean(res?.maximized);
    } catch (_) {
      state.preflightExpanded = !state.preflightExpanded;
    }
    syncPreflightMaxIcon();
  }

  function openDispatchPreflightView(payload) {
    const p = payload || {};
    const tasks = Array.isArray(p.tasks) ? p.tasks : [];
    if (!tasks.length) {
      callBackend('closeDesktopWidgetDispatch', { seq: 0 }).catch(() => {});
      return;
    }
    state.preflightExpanded = false;
    syncPreflightMaxIcon();
    closePfSlashMenu();
    if (state.preflightState?.stagedAttachments) revokeStagedPreviews(state.preflightState.stagedAttachments);
    if ($('#wPfAddTplRow')) $('#wPfAddTplRow').hidden = true;
    if ($('#wPfTextAttachRow')) $('#wPfTextAttachRow').hidden = true;
    if ($('#wPfSchedMenu')) $('#wPfSchedMenu').hidden = true;
    state.dispatchState = { taskIds: [], titles: [], stations: [], mode: 'pick', hoveredStationId: '', busy: false };
    if ($('#wDispatchCursorGhost')) $('#wDispatchCursorGhost').hidden = true;
    const stations = Array.isArray(p.stations) ? p.stations : [];
    const st = stations.find(s => s.id === p.stationId) || stations.find(s => s.ready) || stations[0];
    const firstTask = tasks[0];
    const canPrefillNotes = tasks.length === 1 && Boolean(firstTask) && !String(firstTask.sessionId || '').trim();
    const initNote = canPrefillNotes ? String(firstTask.extraNotes || '').trim() : '';
    const hasBatchTask = tasks.some(t => Boolean(t.hasSubtasks));
    const initialRepo = String(firstTask?.repoPath || '').trim()
      || (String(p.defaultWorkspace || '').trim())
      || (firstTask?.isCodeTask === false && firstTask?.source !== 'yunxiao' ? '__noncode__' : '');

    if (p.syncStatus && typeof p.syncStatus === 'object') {
      state.syncStatus = p.syncStatus;
      if (p.syncStatus.hostId) state.selfHostId = String(p.syncStatus.hostId).trim();
      if (p.syncStatus.hostName) state.selfHostName = String(p.syncStatus.hostName).trim();
      if (Array.isArray(p.syncStatus.peers)) state.peers = p.syncStatus.peers;
    }
    if (p.selfHostId) state.selfHostId = String(p.selfHostId).trim();
    if (p.selfHostName) state.selfHostName = String(p.selfHostName).trim();
    if (Array.isArray(p.peers)) state.peers = p.peers;

    const pfSelfHostId = String(p.selfHostId || state.selfHostId || '').trim();
    const pfSelfHostName = String(p.selfHostName || state.selfHostName || '本机').trim() || '本机';
    const pfPeers = Array.isArray(p.peers) ? p.peers : (state.peers || []);
    const pfHosts = getWidgetDispatchHosts(pfPeers, pfSelfHostId, pfSelfHostName);
    let initTargetHostId = '';
    if (pfHosts.length >= 2 && tasks.length > 0) {
      const cands = tasks.map(tk => {
        const oid = String(tk.ownerHostId || '').trim();
        if (oid && (!pfSelfHostId || oid.toLowerCase() !== pfSelfHostId.toLowerCase())) return oid;
        const tid = String(tk.targetHostId || tk.scheduledDispatch?.targetHostId || '').trim();
        if (tid && (!pfSelfHostId || tid.toLowerCase() !== pfSelfHostId.toLowerCase())) return tid;
        return '';
      });
      if (cands[0] && cands.every(c => c.toLowerCase() === cands[0].toLowerCase())) {
        const hit = pfHosts.find(h => !h.isSelf && h.hostId.toLowerCase() === cands[0].toLowerCase() && h.reachable);
        if (hit) initTargetHostId = hit.hostId;
      }
      if (!initTargetHostId) {
        const policyHost = resolveWidgetPolicyDefaultHost(pfHosts);
        if (policyHost && !policyHost.isSelf && policyHost.reachable) {
          initTargetHostId = policyHost.hostId;
        }
      }
    }

    const pf = {
      stationId: st?.id || String(p.stationId || 'claude'),
      tasks: tasks.slice(),
      skippedNames: Array.isArray(p.skippedNames) ? p.skippedNames : [],
      stations,
      repos: Array.isArray(p.repos) ? p.repos : [],
      selfHostId: pfSelfHostId,
      selfHostName: pfSelfHostName,
      peers: pfPeers,
      targetHostId: initTargetHostId,
      repoCanonicalId: String(firstTask?.repoCanonicalId || '').trim(),
      defaultWorkspace: String(p.defaultWorkspace || ''),
      promptTemplates: Array.isArray(p.promptTemplates) ? p.promptTemplates : [],
      skills: Array.isArray(p.skills) ? p.skills : [],
      codeWorkspace: p.codeWorkspace !== false,
      gitWorkbench: p.gitWorkbench !== false,
      didaEnabled: Boolean(p.didaEnabled),
      useWorktree: false,
      autoCrossReview: Boolean(p.autoCrossReviewDefault),
      strategy: tasks.length >= 2 ? (hasBatchTask ? 'split' : 'merge') : 'single',
      repoPath: initialRepo,
      model: '',
      effort: '',
      mode: 'autonomous_local',
      sandbox: '',
      subAgent: '',
      prefilledExtraNotes: canPrefillNotes && initNote !== '',
      stagedAttachments: [],
      submitting: false,
    };
    applyPreflightStationDefaults(pf, st, firstTask);
    state.preflightState = pf;
    const noteEl = $('#wPfNote');
    if (noteEl) noteEl.value = initNote;
    renderDispatchPreflight();
    setTimeout(() => $('#wPfNote')?.focus(), 40);
  }

  async function submitDispatchPreflight(scheduleRunAt = '') {
    const pf = state.preflightState;
    if (!pf || pf.submitting || !pf.tasks.length) return;
    const effStations = Array.isArray(pf._effectiveStations) && pf._effectiveStations.length ? pf._effectiveStations : (pf.stations || []);
    const st = effStations.find(s => s.id === pf.stationId);
    if (!st || !st.ready) {
      showToast('所选工位当前未就绪，无法派发');
      return;
    }
    const isRemote = Boolean(pf.targetHostId);
    closePfSlashMenu();
    if ($('#wPfSchedMenu')) $('#wPfSchedMenu').hidden = true;
    if ($('#wPfAddTplRow')) $('#wPfAddTplRow').hidden = true;
    if ($('#wPfTextAttachRow')) $('#wPfTextAttachRow').hidden = true;
    pf.submitting = true;
    renderDispatchPreflight();
    try {
      const repoSel = $('#wPfRepo');
      const repoVal = (repoSel && !$('#wPfRepoField')?.hidden) ? repoSel.value : '__noncode__';
      const selOpt = repoSel && repoSel.selectedIndex >= 0 ? repoSel.options[repoSel.selectedIndex] : null;
      const isCodeTask = repoVal !== '__noncode__' && selOpt?.dataset?.git !== '0';
      const repoCanonicalId = isRemote && repoVal && repoVal !== '__noncode__' ? repoVal : '';
      const attachments = (pf.stagedAttachments || []).map(a => ({
        name: a.name,
        mimeType: a.mimeType,
        dataBase64: a.dataBase64,
      }));
      await callBackend('submitDesktopWidgetPreflight', {
        taskIds: pf.tasks.map(t => t.id),
        stationId: pf.stationId,
        stationName: st.name || pf.stationId,
        strategy: pf.tasks.length >= 2 ? pf.strategy : 'single',
        repoPath: isRemote ? '' : (repoVal === '__noncode__' ? '' : repoVal),
        ...(isRemote ? { targetHostId: pf.targetHostId, ...(repoCanonicalId ? { repoCanonicalId } : {}) } : (getWidgetDispatchHosts(pf.peers, pf.selfHostId, pf.selfHostName).length >= 2 ? { forceLocal: true } : {})),
        isCodeTask,
        mode: $('#wPfMode')?.value || pf.mode || 'autonomous_local',
        model: String($('#wPfModel')?.value || '').trim(),
        effort: String($('#wPfEffort')?.value || '').trim(),
        sandbox: String($('#wPfSandbox')?.value || '').trim(),
        subAgent: isHostSubAgentStation(pf.stationId) ? String($('#wPfSubAgent')?.value || '').trim() : '',
        extraNotes: String($('#wPfNote')?.value || '').trim(),
        replaceExtraNotes: pf.tasks.length === 1 && Boolean(pf.prefilledExtraNotes),
        useWorktree: Boolean($('#wPfUseWorktree')?.checked && !$('#wPfUseWorktree')?.disabled),
        autoCrossReview: Boolean($('#wPfAutoCrossReview')?.checked),
        scheduleRunAt: String(scheduleRunAt || '').trim(),
        attachments,
      });
    } catch (err) {
      pf.submitting = false;
      renderDispatchPreflight();
      showToast('派发失败：' + (err?.message || err));
    }
  }

  // Wire Dispatch Dock OR Lightbox Window OR Create Window OR Detail Window OR Main Window Controls cleanly
  if (IS_DISPATCH_WINDOW) {
    document.title = '星舵工位派发';
    document.body.classList.add('is-dispatch-window');
    $('#wBodySplit').hidden = true;
    $('#wPrimaryPane').hidden = true;
    $('#wDetailPane').hidden = true;
    $('#wLightbox').hidden = true;
    $('#wCreateBackdrop').hidden = true;
    $('#wDispatchDock').hidden = false;

    $('#wDispatchCloseBtn')?.addEventListener('click', () => {
      callBackend('closeDesktopWidgetDispatch', { seq: 0 }).catch(() => {});
    });
    $('#wDispatchGrid')?.addEventListener('click', async e => {
      if (state.dispatchState.busy) return;
      const card = e.target.closest('.w-station-card[data-station-id]');
      if (!card || card.dataset.stationReady !== '1') return;
      const stationId = card.dataset.stationId;
      const stationName = card.dataset.stationName || stationId;
      const taskIds = state.dispatchState.taskIds || [];
      if (!taskIds.length) return;
      state.dispatchState.busy = true;
      try {
        const res = await callBackend('dispatchWidgetTasksToStation', { taskIds, stationId, stationName });
        if (!res?.ok) {
          state.dispatchState.busy = false;
          showToast(res?.error ? `打开派发确认失败：${res.error}` : '没有可派发的待办任务');
        }
      } catch (err) {
        state.dispatchState.busy = false;
        showToast('操作失败：' + (err?.message || err));
      }
    });

    // Wire Preflight Confirmation Dialog Controls
    $('#wPfMaxBtn')?.addEventListener('click', () => toggleDispatchPreflightMax());
    $('#wDispatchPreflight .w-pf-hd')?.addEventListener('dblclick', e => {
      if (e.target.closest('button, a, input, select, textarea, [role="button"]')) return;
      toggleDispatchPreflightMax();
    });
    $('#wPfCloseBtn')?.addEventListener('click', () => callBackend('closeDesktopWidgetDispatch', { seq: 0 }).catch(() => {}));
    $('#wPfCancelBtn')?.addEventListener('click', () => callBackend('closeDesktopWidgetDispatch', { seq: 0 }).catch(() => {}));
    $('#wPfSubmitBtn')?.addEventListener('click', () => submitDispatchPreflight());
    $('#wPfHostRow')?.addEventListener('click', e => {
      const btn = e.target.closest('[data-pf-host]');
      if (!btn || btn.disabled || !state.preflightState) return;
      const pf = state.preflightState;
      const nextHostId = btn.dataset.pfHost || '';
      if (pf.targetHostId === nextHostId) return;
      pf.targetHostId = nextHostId;
      pf.model = '';
      pf.subAgent = '';
      pf.effort = '';
      pf.sandbox = '';
      pf._reapplyDefaultsOnHostSwitch = true;
      renderDispatchPreflight();
    });
    $('#wPfStationPills')?.addEventListener('click', e => {
      const btn = e.target.closest('[data-pf-bay]');
      if (!btn || btn.disabled || !state.preflightState) return;
      const nextId = btn.dataset.pfBay;
      const eff = state.preflightState._effectiveStations || state.preflightState.stations || [];
      const st = eff.find(s => s.id === nextId);
      if (!st || !st.ready) return;
      closePfSlashMenu();
      state.preflightState.stationId = nextId;
      applyPreflightStationDefaults(state.preflightState, st, state.preflightState.tasks[0] || null);
      renderDispatchPreflight();
    });
    $('#wPfStratRow')?.addEventListener('click', e => {
      const btn = e.target.closest('[data-pf-strat]');
      if (!btn || !state.preflightState) return;
      state.preflightState.strategy = btn.dataset.pfStrat === 'split' ? 'split' : 'merge';
      renderDispatchPreflight();
    });
    $('#wPfTaskList')?.addEventListener('click', e => {
      const pf = state.preflightState;
      if (!pf) return;
      const up = e.target.closest('[data-pf-up]');
      if (up) {
        const i = Number(up.dataset.pfUp);
        if (i > 0) { [pf.tasks[i - 1], pf.tasks[i]] = [pf.tasks[i], pf.tasks[i - 1]]; renderDispatchPreflight(); }
        return;
      }
      const dn = e.target.closest('[data-pf-down]');
      if (dn) {
        const i = Number(dn.dataset.pfDown);
        if (i >= 0 && i < pf.tasks.length - 1) { [pf.tasks[i + 1], pf.tasks[i]] = [pf.tasks[i], pf.tasks[i + 1]]; renderDispatchPreflight(); }
        return;
      }
      const rm = e.target.closest('[data-pf-rm]');
      if (rm) {
        const i = Number(rm.dataset.pfRm);
        pf.tasks.splice(i, 1);
        if (pf.tasks.length === 0) {
          callBackend('closeDesktopWidgetDispatch', { seq: 0 }).catch(() => {});
        } else {
          if (pf.tasks.length < 2) pf.strategy = 'single';
          renderDispatchPreflight();
        }
      }
    });
    $('#wPfTemplates')?.addEventListener('click', e => {
      const pf = state.preflightState;
      if (!pf) return;
      if (e.target.closest('#wPfOpenSaveTpl')) {
        const row = $('#wPfAddTplRow');
        if (row) {
          row.hidden = !row.hidden;
          if (!row.hidden) {
            if ($('#wPfTplText')) $('#wPfTplText').value = String($('#wPfNote')?.value || '').trim();
            if ($('#wPfTplLabel')) $('#wPfTplLabel').value = '';
            if ($('#wPfTplSlash')) $('#wPfTplSlash').value = '';
            $('#wPfTplLabel')?.focus();
          }
        }
        return;
      }
      if (e.target.closest('#wPfManageTpls')) {
        callBackend('openMainSettingsTab', { tab: 'templates' }).catch(() => {});
        return;
      }
      const chip = e.target.closest('[data-pf-tpl]');
      if (!chip || !pf._renderedTpls) return;
      const tpl = pf._renderedTpls[Number(chip.dataset.pfTpl)];
      const noteEl = $('#wPfNote');
      if (!tpl || !noteEl) return;
      closePfSlashMenu();
      const cur = noteEl.value.trim();
      noteEl.value = cur ? `${cur}\n${tpl.text}` : tpl.text;
      noteEl.focus();
    });
    $('#wPfCancelSaveTpl')?.addEventListener('click', () => { if ($('#wPfAddTplRow')) $('#wPfAddTplRow').hidden = true; });
    $('#wPfConfirmSaveTpl')?.addEventListener('click', async () => {
      const pf = state.preflightState;
      if (!pf) return;
      const txt = String($('#wPfTplText')?.value || '').trim();
      if (!txt) { showToast('请输入指令模板正文'); return; }
      const lbl = String($('#wPfTplLabel')?.value || '').trim() || txt.split('\n')[0].slice(0, 14);
      const slash = normalizeTemplateSlash($('#wPfTplSlash')?.value || '');
      const nextList = [...pfGetTemplates(pf), { label: lbl, slash, category: '常用', pinned: true, text: txt }];
      try {
        const snap = await callBackend('savePromptTemplates', { templates: nextList });
        if (state.preflightState !== pf) return;
        pf.promptTemplates = Array.isArray(snap?.settings?.promptTemplates) ? snap.settings.promptTemplates : nextList;
        pf._slashCatalog = null;
        if ($('#wPfAddTplRow')) $('#wPfAddTplRow').hidden = true;
        renderDispatchPreflight();
        showToast('已保存指令模板');
      } catch (err) {
        showToast('保存模板失败：' + (err?.message || err));
      }
    });

    // Slash "/" Autocomplete Menu in #wPfNote (Templates -> Local Skills -> Built-in Commands)
    $('#wPfNote')?.addEventListener('input', () => updatePfSlashMenu());
    $('#wPfNote')?.addEventListener('compositionend', () => updatePfSlashMenu());
    $('#wPfNote')?.addEventListener('keyup', e => {
      if (!$('#wPfSlashMenu')?.hidden && ['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(e.key)) {
        updatePfSlashMenu();
      }
    });
    $('#wPfNote')?.addEventListener('keydown', e => {
      if (isWidgetImeBlocked(e)) return;
      const menu = $('#wPfSlashMenu');
      if (menu && !menu.hidden && pfSlashItems.length) {
        if (e.key === 'ArrowDown') { e.preventDefault(); movePfSlashActive(1); return; }
        if (e.key === 'ArrowUp') { e.preventDefault(); movePfSlashActive(-1); return; }
        if (e.key === 'Tab' || (e.key === 'Enter' && !e.ctrlKey && !e.metaKey)) {
          e.preventDefault();
          applyPfSlashPick(pfSlashActiveIdx);
          return;
        }
        if (e.key === 'Escape') { e.preventDefault(); e.stopPropagation(); closePfSlashMenu(); return; }
      }
    });
    $('#wPfNote')?.addEventListener('blur', () => {
      setTimeout(() => {
        if (!document.activeElement?.closest?.('#wPfSlashMenu')) closePfSlashMenu();
      }, 130);
    });
    $('#wPfSlashMenu')?.addEventListener('mousedown', e => {
      e.preventDefault();
      const btn = e.target.closest('[data-pf-slash-idx]');
      if (!btn) return;
      applyPfSlashPick(Number(btn.dataset.pfSlashIdx));
    });

    // Helper: merge authoritative cfg.Repos with remaining fromHistory entries cleanly
    const mergePreflightRepos = (pf, settingsRepos) => {
      const normP = p => String(p || '').replace(/\\/g, '/').toLowerCase();
      const merged = [];
      const seen = new Set();
      for (const r of (settingsRepos || [])) {
        const k = normP(r.path);
        if (!k || seen.has(k)) continue;
        seen.add(k);
        merged.push({ name: r.name, path: r.path, isGit: Boolean(r.isGit), fromHistory: false });
      }
      for (const r of (pf.repos || [])) {
        if (!r.fromHistory) continue;
        const k = normP(r.path);
        if (!k || seen.has(k)) continue;
        seen.add(k);
        merged.push(r);
      }
      return merged;
    };

    // Add Repo & Set Default Repo directly from Widget Preflight (native picker parents to Preflight window!)
    $('#wPfAddRepo')?.addEventListener('click', async () => {
      const pf = state.preflightState;
      if (!pf) return;
      try {
        const prevConfigured = new Set((pf.repos || []).filter(r => !r.fromHistory).map(r => String(r.path || '').replace(/\\/g, '/').toLowerCase()));
        const snap = await callBackend('addRepo', {});
        if (state.preflightState !== pf) return;
        const nextRepos = Array.isArray(snap?.settings?.repos) ? snap.settings.repos : null;
        if (nextRepos) {
          const added = nextRepos.find(r => !prevConfigured.has(String(r.path || '').replace(/\\/g, '/').toLowerCase()));
          if (!added) return; // User cancelled folder picker — leave current selection & history repos untouched!
          pf.repos = mergePreflightRepos(pf, nextRepos);
          pf.repoPath = added.path;
          renderDispatchPreflight();
          callBackend('listLocalSkills', {}).then(sk => {
            const list = Array.isArray(sk) ? sk : sk?.skills;
            if (state.preflightState === pf && Array.isArray(list)) {
              pf.skills = list;
              pf._slashCatalog = null;
            }
          }).catch(() => {});
          showToast(`已添加目录：${added.name || added.path}`);
        }
      } catch (err) {
        showToast('添加目录失败：' + (err?.message || err));
      }
    });
    $('#wPfSetDefaultRepo')?.addEventListener('click', async () => {
      const pf = state.preflightState;
      const repoSel = $('#wPfRepo');
      if (!pf || !repoSel) return;
      const pathVal = repoSel.value || '__noncode__';
      try {
        const snap = await callBackend('setDefaultWorkspace', { path: pathVal });
        if (state.preflightState !== pf) return;
        pf.defaultWorkspace = String(snap?.settings?.defaultWorkspace || pathVal);
        if (Array.isArray(snap?.settings?.repos)) {
          pf.repos = mergePreflightRepos(pf, snap.settings.repos);
        }
        renderDispatchPreflight();
        showToast(pathVal === '__noncode__' ? '已设「非代码任务」为默认工作模式' : '已设为默认工作目录');
      } catch (err) {
        showToast('设置默认目录失败：' + (err?.message || err));
      }
    });

    // Inline Paste Text/Link Attachment
    $('#wPfAttachTextBtn')?.addEventListener('click', () => {
      const row = $('#wPfTextAttachRow');
      if (!row) return;
      row.hidden = !row.hidden;
      if (!row.hidden) {
        if ($('#wPfTextAttachName')) $('#wPfTextAttachName').value = '';
        if ($('#wPfTextAttachBody')) $('#wPfTextAttachBody').value = '';
        $('#wPfTextAttachBody')?.focus();
      }
    });
    $('#wPfCancelTextAttach')?.addEventListener('click', () => { if ($('#wPfTextAttachRow')) $('#wPfTextAttachRow').hidden = true; });
    $('#wPfConfirmTextAttach')?.addEventListener('click', () => {
      const pf = state.preflightState;
      if (!pf) return;
      const body = String($('#wPfTextAttachBody')?.value || '').trim();
      if (!body) { showToast('请输入或粘贴参考内容'); return; }
      let name = String($('#wPfTextAttachName')?.value || '').trim() || `参考说明_${Date.now().toString().slice(-4)}.txt`;
      if (!/\.[a-z0-9]{1,8}$/i.test(name)) name += '.txt';
      const bytes = new TextEncoder().encode(body);
      if (bytes.length > 15 * 1024 * 1024) {
        showToast('文本附件超过 15MB 单文件上限');
        return;
      }
      const existingBytes = (pf.stagedAttachments || []).reduce((sum, a) => sum + (Number(a.size) || 0), 0);
      if (pf.stagedAttachments.length >= 20 || existingBytes + bytes.length > 25 * 1024 * 1024) {
        showToast('已达到附件数量（20 个）或 25MB 体积上限');
        return;
      }
      const chunks = [];
      for (let i = 0; i < bytes.length; i += 0x8000) {
        chunks.push(String.fromCharCode.apply(null, bytes.subarray(i, i + 0x8000)));
      }
      pf.stagedAttachments.push({
        id: `txt_${Date.now()}_${Math.random().toString(36).slice(2, 6)}`,
        name,
        mimeType: 'text/plain; charset=utf-8',
        size: bytes.length,
        dataBase64: btoa(chunks.join('')),
        previewUrl: '',
        isBlobPreview: false,
      });
      if ($('#wPfTextAttachName')) $('#wPfTextAttachName').value = '';
      if ($('#wPfTextAttachBody')) $('#wPfTextAttachBody').value = '';
      if ($('#wPfTextAttachRow')) $('#wPfTextAttachRow').hidden = true;
      renderPfAttachments(pf);
    });

    // Drag & Drop files/images directly onto #wDispatchPreflight!
    const pfCardEl = $('#wDispatchPreflight');
    state.resetPfDragDrop = () => {
      if (pfCardEl) pfCardEl.classList.remove('is-drop-over');
    };
    if (pfCardEl) {
      let pfDragDepth = 0;
      state.resetPfDragDrop = () => {
        pfDragDepth = 0;
        pfCardEl.classList.remove('is-drop-over');
      };
      pfCardEl.addEventListener('dragenter', e => {
        if (!state.preflightState || !Array.from(e.dataTransfer?.types || []).includes('Files')) return;
        e.preventDefault();
        pfDragDepth++;
        pfCardEl.classList.add('is-drop-over');
      });
      pfCardEl.addEventListener('dragover', e => {
        if (!state.preflightState || !Array.from(e.dataTransfer?.types || []).includes('Files')) return;
        e.preventDefault();
        e.dataTransfer.dropEffect = 'copy';
      });
      pfCardEl.addEventListener('dragleave', () => {
        pfDragDepth = Math.max(0, pfDragDepth - 1);
        if (pfDragDepth === 0) pfCardEl.classList.remove('is-drop-over');
      });
      pfCardEl.addEventListener('drop', async e => {
        pfDragDepth = 0;
        pfCardEl.classList.remove('is-drop-over');
        const pf = state.preflightState;
        if (!pf) return;
        const files = Array.from(e.dataTransfer?.files || []);
        if (!files.length) return;
        e.preventDefault();
        const existingBytes = (pf.stagedAttachments || []).reduce((sum, a) => sum + (Number(a.size) || 0), 0);
        const items = await readFilesToStagedAttachments(files, 15 * 1024 * 1024, 25 * 1024 * 1024, {
          existingCount: pf.stagedAttachments.length,
          existingBytes,
          maxCount: 20,
          includePreview: true,
          useObjectUrl: true,
        });
        if (state.preflightState !== pf) { revokeStagedPreviews(items); return; }
        if (items.length) {
          pf.stagedAttachments.push(...items);
          renderPfAttachments(pf);
          showToast(`已附加 ${items.length} 个参考文件`);
        }
      });
    }

    // Scheduled Dispatch popover for single-task preflight
    $('#wPfSchedBtn')?.addEventListener('click', e => {
      e.stopPropagation();
      const menu = $('#wPfSchedMenu');
      if (!menu) return;
      menu.hidden = !menu.hidden;
      if (!menu.hidden) {
        const dt = new Date(Date.now() + 30 * 60 * 1000);
        setPfSchedCustomValue(`${dt.getFullYear()}-${pad2(dt.getMonth() + 1)}-${pad2(dt.getDate())} ${pad2(dt.getHours())}:${pad2(dt.getMinutes())}`);
      } else if (state.dpTarget === 'pf-sched') {
        $('#wDatePopover').hidden = true;
        state.dpTarget = null;
      }
    });
    $('#wPfSchedCustom')?.addEventListener('click', e => {
      e.stopPropagation();
      const pop = $('#wDatePopover');
      if (pop && !pop.hidden && state.dpTarget === 'pf-sched') {
        pop.hidden = true;
        state.dpTarget = null;
        return;
      }
      const btn = e.currentTarget;
      openDatePickerPopover(btn, 'pf-sched', String(btn?.dataset.val || '').trim());
    });
    $('#wPfSchedMenu')?.addEventListener('click', e => {
      e.stopPropagation();
      const btn = e.target.closest('[data-pf-sched]');
      if (!btn) return;
      const preset = btn.dataset.pfSched;
      let target = null;
      const now = new Date();
      if (preset === '+15m') target = new Date(now.getTime() + 15 * 60 * 1000);
      else if (preset === '+30m') target = new Date(now.getTime() + 30 * 60 * 1000);
      else if (preset === '+1h') target = new Date(now.getTime() + 60 * 60 * 1000);
      else if (preset === 'tonight20') {
        target = new Date(now.getFullYear(), now.getMonth(), now.getDate(), 20, 0, 0);
        if (target.getTime() <= now.getTime() + 60 * 1000) target.setDate(target.getDate() + 1);
      } else if (preset === 'tomorrow09') {
        target = new Date(now.getFullYear(), now.getMonth(), now.getDate() + 1, 9, 0, 0);
      }
      if (target) submitDispatchPreflight(target.toISOString());
    });
    $('#wPfSchedCustomGo')?.addEventListener('click', e => {
      e.stopPropagation();
      const raw = String($('#wPfSchedCustom')?.dataset.val || '').trim();
      if (!raw) { showToast('请先选择预约时间'); return; }
      const d = new Date(raw.replace(' ', 'T'));
      if (Number.isNaN(d.getTime()) || d.getTime() <= Date.now()) {
        showToast('预约时间必须晚于当前时间');
        return;
      }
      const sm = $('#wPfSchedMenu');
      if (sm) sm.hidden = true;
      if (state.dpTarget === 'pf-sched') {
        $('#wDatePopover').hidden = true;
        state.dpTarget = null;
      }
      submitDispatchPreflight(d.toISOString());
    });
    document.addEventListener('click', e => {
      const sm = $('#wPfSchedMenu');
      if (sm && !sm.hidden && !e.target.closest('#wPfSubmitSplit, #wDatePopover')) sm.hidden = true;
    });

    $('#wPfAttachBtn')?.addEventListener('click', () => $('#wPfAttachInput')?.click());
    $('#wPfAttachInput')?.addEventListener('change', async e => {
      const pf = state.preflightState;
      if (!pf || !e.target.files?.length) return;
      const existingBytes = (pf.stagedAttachments || []).reduce((sum, a) => sum + (Number(a.size) || 0), 0);
      const items = await readFilesToStagedAttachments(e.target.files, 15 * 1024 * 1024, 25 * 1024 * 1024, {
        existingCount: pf.stagedAttachments.length,
        existingBytes,
        maxCount: 20,
        includePreview: true,
        useObjectUrl: true,
      });
      e.target.value = '';
      if (state.preflightState !== pf) { revokeStagedPreviews(items); return; }
      if (items.length) {
        pf.stagedAttachments.push(...items);
        renderPfAttachments(pf);
      }
    });
    $('#wPfAttachList')?.addEventListener('click', async e => {
      const pf = state.preflightState;
      if (!pf) return;
      const rmEx = e.target.closest('[data-pf-rm-existing]');
      if (rmEx) {
        const attId = rmEx.dataset.pfRmExisting;
        const tid = rmEx.dataset.pfRmTask;
        try {
          await callBackend('removeAttachment', { taskId: tid, attachmentId: attId, lean: true });
          if (state.preflightState !== pf) return;
          const tk = pf.tasks.find(t => t.id === tid);
          if (tk && Array.isArray(tk.attachments)) tk.attachments = tk.attachments.filter(a => a.id !== attId);
          renderPfAttachments(pf);
        } catch (err) {
          showToast('移除附件失败：' + (err?.message || err));
        }
        return;
      }
      const rm = e.target.closest('[data-pf-rm-att]');
      if (!rm) return;
      const removed = pf.stagedAttachments.splice(Number(rm.dataset.pfRmAtt), 1);
      revokeStagedPreviews(removed);
      renderPfAttachments(pf);
    });
    $('#wPfNote')?.addEventListener('paste', async e => {
      const pf = state.preflightState;
      if (!pf) return;
      const cd = e.clipboardData;
      if (!cd) return;
      let files = Array.from(cd.files || []);
      if (!files.length && cd.items) {
        files = Array.from(cd.items)
          .filter(it => it.kind === 'file')
          .map(it => it.getAsFile())
          .filter(Boolean);
      }
      if (!files.length) return;
      if (shouldPreferTextPaste(e, cd, files)) return;
      e.preventDefault();
      const existingBytes = (pf.stagedAttachments || []).reduce((sum, a) => sum + (Number(a.size) || 0), 0);
      const items = await readFilesToStagedAttachments(files, 15 * 1024 * 1024, 25 * 1024 * 1024, {
        existingCount: pf.stagedAttachments.length,
        existingBytes,
        maxCount: 20,
        includePreview: true,
        useObjectUrl: true,
      });
      if (state.preflightState !== pf) { revokeStagedPreviews(items); return; }
      if (items.length) {
        pf.stagedAttachments.push(...items);
        renderPfAttachments(pf);
      }
    });
    $('#wPfRepo')?.addEventListener('change', e => {
      if (state.preflightState) {
        state.preflightState.repoPath = e.target.value;
        syncPfWorktreeAndRepoButtons(state.preflightState);
      }
    });
    $('#wPfMode')?.addEventListener('change', e => { if (state.preflightState) state.preflightState.mode = e.target.value; });
    $('#wPfSubAgent')?.addEventListener('change', e => {
      const pf = state.preflightState;
      if (!pf) return;
      pf.subAgent = e.target.value;
      pf.model = '';
      const st = (pf.stations || []).find(s => s.id === pf.stationId);
      renderPfSubAgentModels(pf, st);
    });
    $('#wPfModel')?.addEventListener('input', e => { if (state.preflightState) state.preflightState.model = e.target.value; });
    $('#wPfEffort')?.addEventListener('change', e => { if (state.preflightState) state.preflightState.effort = e.target.value; });
    $('#wPfSandbox')?.addEventListener('change', e => { if (state.preflightState) state.preflightState.sandbox = e.target.value; });
    $('#wPfUseWorktree')?.addEventListener('change', e => { if (state.preflightState) state.preflightState.useWorktree = Boolean(e.target.checked); });
    $('#wPfAutoCrossReview')?.addEventListener('change', e => { if (state.preflightState) state.preflightState.autoCrossReview = Boolean(e.target.checked); });
    window.addEventListener('keydown', e => {
      if (isWidgetImeBlocked(e)) return;
      if (state.preflightState && (e.ctrlKey || e.metaKey) && e.key === 'Enter') {
        e.preventDefault();
        if (document.activeElement?.closest?.('#wPfAddTplRow')) {
          $('#wPfConfirmSaveTpl')?.click();
          return;
        }
        if (document.activeElement?.closest?.('#wPfTextAttachRow')) {
          $('#wPfConfirmTextAttach')?.click();
          return;
        }
        submitDispatchPreflight();
      }
    });
    let dispatchResizeRaf = 0;
    window.addEventListener('resize', () => {
      if (state.preflightState) {
        if ($('#wPfSlashMenu') && !$('#wPfSlashMenu').hidden) positionPfSlashMenu();
        return;
      }
      if (dispatchResizeRaf) return;
      dispatchResizeRaf = requestAnimationFrame(() => {
        dispatchResizeRaf = 0;
        reportDispatchCardRects();
      });
    });
    $('.w-pf-col-main')?.addEventListener('scroll', () => {
      if ($('#wPfSlashMenu') && !$('#wPfSlashMenu').hidden) positionPfSlashMenu();
    }, { passive: true });
  } else if (IS_LIGHTBOX_WINDOW) {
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

    async function commitDetailDescSave(saveBtn) {
      if (state.detailSavingDesc) return;
      const btn = saveBtn || $('#wDetailDescSave');
      const rawDraft = String($('#wDetailDescInput')?.value ?? state.detailDraftDesc);
      state.detailDraftDesc = rawDraft;
      const cleanVal = rawDraft.trim();
      const finalDesc = state.detailHiddenAnchors
        ? (cleanVal ? `${cleanVal}\n\n${state.detailHiddenAnchors}` : state.detailHiddenAnchors)
        : cleanVal;
      state.detailSavingDesc = true;
      const prevTxt = (btn && btn.textContent && btn.textContent !== '保存中…') ? btn.textContent : '保存';
      if (btn) {
        btn.disabled = true;
        btn.textContent = '保存中…';
      }
      const targetTaskId = state.detailTask?.id || '';
      try {
        const res = await saveDetailEdit({ description: finalDesc }, { skipRender: true });
        if (!targetTaskId || state.selectedTaskId === targetTaskId) {
          state.detailEditingDesc = false;
          state.detailEditPreview = false;
          renderDetailPane();
        }
        if (!res?.syncError) showToast('已更新任务描述');
      } catch (err) {
        showToast('保存描述失败：' + humanizeWidgetError(err));
      } finally {
        state.detailSavingDesc = false;
        const activeBtn = btn?.isConnected ? btn : $('#wDetailDescSave');
        if (activeBtn && activeBtn.isConnected) {
          activeBtn.disabled = false;
          activeBtn.textContent = prevTxt;
        }
      }
    }

    $('#wDetailBody').addEventListener('keydown', e => {
      if (e.target.id === 'wDetailDescInput' && !isWidgetImeBlocked(e)) {
        if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) {
          e.preventDefault();
          commitDetailDescSave($('#wDetailDescSave'));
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
      if (!files.length) return;
      if (shouldPreferTextPaste(e, cd, files)) return;
      e.preventDefault();
      attachFilesToDetailTask(files);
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
          const res = await saveDetailEdit({ startAt: startBtn.dataset.detailStart });
          if (!res?.syncError) showToast(startBtn.dataset.detailStart ? `已设置开始日期为 ${startBtn.dataset.detailStart}` : '已恢复单天任务');
        } catch (err) { showToast('修改开始日期失败：' + (err?.message || err)); }
        return;
      }
      const dueBtn = e.target.closest('[data-detail-due]');
      if (dueBtn) {
        try {
          const res = await saveDetailEdit({ due: dueBtn.dataset.detailDue });
          if (!res?.syncError) showToast(dueBtn.dataset.detailDue ? `已调整日期至 ${dueBtn.dataset.detailDue}` : '已清除截止日期');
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
      const saveDescBtn = e.target.closest('#wDetailDescSave');
      if (saveDescBtn) {
        await commitDetailDescSave(saveDescBtn);
      }
    });

    $('#wDetailFoot').addEventListener('change', e => {
      if (e.target.id === 'wDetailHostSel') {
        state.detailTargetHostId = String(e.target.value || '').trim();
      }
    });

    $('#wDetailFoot').addEventListener('click', async e => {
      const t = state.detailTask;
      if (!t) return;
      if (e.target.closest('#wDetailJumpBtn')) {
        callBackend('focusMainTask', { taskId: t.id }).catch(() => {});
        return;
      }
      const dispatchBtn = e.target.closest('#wDetailDispatch');
      if (dispatchBtn) {
        if (state.detailDispatching) return;
        state.detailDispatching = true;
        dispatchBtn.disabled = true;
        const prevTxt = dispatchBtn.textContent;
        dispatchBtn.textContent = '派发中…';
        try {
          const pickedHostId = String($('#wDetailHostSel')?.value || state.detailTargetHostId || '').trim();
          const res = await dispatchTaskToDefault(t.id, pickedHostId);
          if (res) {
            showToast(res?.remoteHostName ? `已派发到「${res.remoteHostName}」执行` : '已派发给 AI 执行');
            await loadDetailTask(t.id, state.detailSide, false);
          }
        } catch (err) { showToast('派发失败：' + humanizeWidgetError(err)); }
        finally {
          state.detailDispatching = false;
          if (dispatchBtn.isConnected) {
            dispatchBtn.disabled = false;
            dispatchBtn.textContent = prevTxt;
          }
        }
        return;
      }
      if (e.target.closest('#wDetailToggleDone')) {
        if (state.pendingToggleIds.has(t.id)) return;
        state.pendingToggleIds.add(t.id);
        const btnRect = e.target.closest('#wDetailToggleDone').getBoundingClientRect();
        try {
          if (isDoneTask(t)) {
            await callBackend('reopenTask', { taskId: t.id, lean: true });
            showToast(`已恢复：「${t.title}」`);
          } else {
            playWidgetCompletionCelebration(btnRect.left + btnRect.width * 0.5, btnRect.top + btnRect.height * 0.5);
            await callBackend('closeTask', { taskId: t.id, syncRemote: true, lean: true });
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

    let lastCalCellClick = { ymd: '', ts: 0 };
    let lastCalDblCreateTs = 0;
    let pendingMonthSwitchTmr = null;

    function triggerCalCellCreate(ymd) {
      if (!ymd) return;
      if (pendingMonthSwitchTmr) {
        clearTimeout(pendingMonthSwitchTmr);
        pendingMonthSwitchTmr = null;
      }
      const now = Date.now();
      if (now < state.calDragSuppressClickUntil || now - lastCalDblCreateTs < 450) return;
      lastCalDblCreateTs = now;
      state.calSelectedYMD = ymd;
      syncQuickTriggerLabel();
      openCreateModal(ymd);
    }

    $('#wCalGrid').addEventListener('click', e => {
      if (Date.now() < state.calDragSuppressClickUntil) return;
      const pill = e.target.closest('[data-cal-task-id]');
      if (pill) {
        e.stopPropagation();
        lastCalCellClick = { ymd: '', ts: 0 };
        if (e.ctrlKey || e.metaKey) {
          e.preventDefault();
          toggleMultiSelectTask(pill.dataset.calTaskId);
          return;
        }
        if (state.selectedTaskIds.size > 0) clearMultiSelection();
        const barYmd = pill.dataset.calBarYmd;
        const cell = pill.closest('[data-cal-ymd]');
        if (barYmd) state.calSelectedYMD = barYmd;
        else if (cell) state.calSelectedYMD = cell.dataset.calYmd;
        openTaskInCompanion(pill.dataset.calTaskId);
        return;
      }
      const cell = e.target.closest('[data-cal-ymd]');
      if (!cell) return;
      if (e.ctrlKey || e.metaKey) return;
      if (state.selectedTaskIds.size > 0) {
        clearMultiSelection();
      }
      const ymd = cell.dataset.calYmd;
      const now = Date.now();
      const isRapidSecondClick = lastCalCellClick.ymd === ymd && (now - lastCalCellClick.ts) < 380;
      lastCalCellClick = { ymd, ts: now };

      state.calSelectedYMD = ymd;
      const d = parseYMD(ymd);
      const monthChanged = Boolean(d && (d.getFullYear() !== state.calYear || d.getMonth() !== state.calMonth));
      // Update selection in-place without tearing down #wCalGrid DOM so native dblclick ALWAYS fires!
      $('#wCalGrid')?.querySelectorAll('.w-cal-cell.is-selected').forEach(el => {
        if (el !== cell) el.classList.remove('is-selected');
      });
      cell.classList.add('is-selected');
      syncQuickTriggerLabel();
      renderCalendarAgenda();
      if (pendingMonthSwitchTmr) {
        clearTimeout(pendingMonthSwitchTmr);
        pendingMonthSwitchTmr = null;
      }
      if (isRapidSecondClick) {
        triggerCalCellCreate(ymd);
      } else if (monthChanged && d) {
        // Defer adjacent-month switch past double-click window so double-clicking an adjacent-month cell creates a task!
        const targetYear = d.getFullYear();
        const targetMonth = d.getMonth();
        pendingMonthSwitchTmr = setTimeout(() => {
          pendingMonthSwitchTmr = null;
          state.calYear = targetYear;
          state.calMonth = targetMonth;
          renderMainContent();
        }, 240);
      }
    });

    // Zero-Reflow 120fps Interactive Calendar Drag-to-Move & Left/Right Edge Resize Engine
    (function initCalendarDragEngine() {
      let drag = null;
      let moveRaf = 0;
      let pendingX = 0;
      let pendingY = 0;

      function hitTestCellYmd(cells, x, y, gridRect) {
        for (let i = 0; i < cells.length; i++) {
          const c = cells[i];
          if (x >= c.left && x <= c.right && y >= c.top && y <= c.bottom) return c.ymd;
        }
        // Zero-flicker gutter snapping: if pointer is inside the calendar grid's 3px gaps, pick nearest cell!
        if (gridRect && x >= gridRect.left && x <= gridRect.right && y >= gridRect.top && y <= gridRect.bottom) {
          let bestYmd = '';
          let bestDist = Infinity;
          for (let i = 0; i < cells.length; i++) {
            const c = cells[i];
            const dx = x < c.left ? (c.left - x) : (x > c.right ? (x - c.right) : 0);
            const dy = y < c.top ? (c.top - y) : (y > c.bottom ? (y - c.bottom) : 0);
            const dist = dx * dx + dy * dy;
            if (dist < bestDist) {
              bestDist = dist;
              bestYmd = c.ymd;
            }
          }
          if (bestYmd) return bestYmd;
        }
        return '';
      }

      function clearHighlightedCells(cur) {
        if (!cur) return;
        if (cur.highlightedCells.length) {
          for (let i = 0; i < cur.highlightedCells.length; i++) {
            cur.highlightedCells[i].classList.remove('is-drop-range', 'is-drop-start', 'is-drop-end');
          }
          cur.highlightedCells.length = 0;
        }
      }

      function hideAllPreviewSlots(cur, destroyLayer = false) {
        if (!cur) return;
        if (destroyLayer) {
          if (cur.layer && cur.layer.parentNode) cur.layer.parentNode.removeChild(cur.layer);
          cur.layer = null;
          cur.slotPool.length = 0;
          cur.lastSlotScreenRect = null;
          return;
        }
        for (let i = 0; i < cur.slotPool.length; i++) {
          const item = cur.slotPool[i];
          if (item.visible) {
            item.visible = false;
            item.el.style.opacity = '0';
          }
        }
        cur.lastSlotScreenRect = null;
      }

      function ensurePoolSlot(cur, idx) {
        if (cur.slotPool[idx]) return cur.slotPool[idx];
        const pCls = prioClass(cur.taskPriority);
        const bar = document.createElement('div');
        bar.className = `w-cal-bar is-drag-preview ${pCls}${cur.mode === 'move' ? ' is-landing-slot' : ''}`;
        bar.style.opacity = '0';

        const cL = document.createElement('span');
        cL.className = 'w-cal-bar-cont';
        cL.textContent = '‹';
        cL.hidden = true;
        bar.appendChild(cL);

        const txt = document.createElement('span');
        txt.className = 'w-cal-bar-txt';
        txt.textContent = cur.taskTitle;
        bar.appendChild(txt);

        const dur = document.createElement('span');
        dur.className = 'w-cal-bar-dur';
        dur.hidden = true;
        bar.appendChild(dur);

        const cR = document.createElement('span');
        cR.className = 'w-cal-bar-cont';
        cR.textContent = '›';
        cR.hidden = true;
        bar.appendChild(cR);

        cur.layer.appendChild(bar);
        const slot = { el: bar, refs: { cL, txt, dur, cR }, visible: false };
        cur.slotPool[idx] = slot;
        return slot;
      }

      function updateLivePreviewBars(cur, nextStart, nextEnd, clientX, pointerYmd) {
        if (!cur || !cur.layer || !cur.weeks.length || !nextStart || !nextEnd) {
          hideAllPreviewSlots(cur, false);
          return;
        }
        const days = diffDaysYMD(nextStart, nextEnd) + 1;
        const isResize = cur.mode === 'resize-start' || cur.mode === 'resize-end';
        const segments = [];

        for (let i = 0; i < cur.weeks.length; i++) {
          const wk = cur.weeks[i];
          if (nextEnd < wk.startYmd || nextStart > wk.endYmd) continue;
          const cStart = nextStart <= wk.startYmd ? 0 : wk.ymds.indexOf(nextStart);
          const cEnd = nextEnd >= wk.endYmd ? 6 : wk.ymds.indexOf(nextEnd);
          if (cStart < 0 || cEnd < 0 || cEnd < cStart) continue;

          const startsBefore = nextStart < wk.startYmd;
          const endsAfter = nextEnd > wk.endYmd;
          const gap = 3;
          const colW = (wk.width - gap * 6) / 7;
          const segLeft = startsBefore ? 0 : (cStart * (colW + gap) + 3);
          const segRight = endsAfter ? wk.width : ((cEnd + 1) * colW + cEnd * gap - 3);
          const widthPx = Math.max(22, segRight - segLeft);
          const laneIdx = (wk.startYmd === cur.origWeekStart && cur.origLane >= 0) ? cur.origLane : 0;
          const gridX = wk.relLeft + segLeft;
          const gridY = wk.relTop + laneIdx * cur.laneStep;
          segments.push({
            gridX,
            gridY,
            screenX: wk.left + segLeft,
            screenY: wk.top + laneIdx * cur.laneStep,
            widthPx,
            startsBefore,
            endsAfter,
          });
        }

        // Reuse the same persistent pool nodes inside the SINGLE unified .w-cal-drag-layer
        // so moving or resizing between ANY two cells (same week OR across week rows) glides smoothly in 2D!
        for (let idx = 0; idx < segments.length; idx++) {
          const seg = segments[idx];
          const slot = ensurePoolSlot(cur, idx);
          const bar = slot.el;
          const refs = slot.refs;

          bar.classList.toggle('is-span', days > 1);
          bar.classList.toggle('cont-left', seg.startsBefore);
          bar.classList.toggle('cont-right', seg.endsAfter);

          refs.cL.hidden = !seg.startsBefore;
          refs.cR.hidden = !seg.endsAfter;
          if (days > 1 && !seg.endsAfter) {
            refs.dur.textContent = `${days}天`;
            refs.dur.hidden = false;
          } else {
            refs.dur.hidden = true;
          }

          if (!slot.visible) {
            // For primary slot on first appearance, seed from origin bar position so even the 1st move glides!
            const seedFromOrigin = idx === 0 && cur.origBarRect && cur.gridRect && !cur.seededPrimary;
            bar.style.transition = 'none';
            if (seedFromOrigin) {
              cur.seededPrimary = true;
              const ox = cur.origBarRect.left - cur.gridRect.left;
              const oy = cur.origBarRect.top - cur.gridRect.top;
              bar.style.transform = `translate3d(${ox.toFixed(1)}px, ${oy.toFixed(1)}px, 0)`;
              bar.style.width = `${Math.max(22, cur.origBarRect.width).toFixed(1)}px`;
            } else {
              bar.style.transform = `translate3d(${seg.gridX.toFixed(1)}px, ${seg.gridY.toFixed(1)}px, 0)`;
              bar.style.width = `${seg.widthPx.toFixed(1)}px`;
            }
            void bar.offsetWidth; // isolated inside .w-cal-drag-layer (contain: layout style)
            bar.style.transition = '';
            bar.style.opacity = '';
            if (seedFromOrigin) {
              bar.style.transform = `translate3d(${seg.gridX.toFixed(1)}px, ${seg.gridY.toFixed(1)}px, 0)`;
              bar.style.width = `${seg.widthPx.toFixed(1)}px`;
            }
            slot.visible = true;
          } else {
            bar.style.transform = `translate3d(${seg.gridX.toFixed(1)}px, ${seg.gridY.toFixed(1)}px, 0)`;
            bar.style.width = `${seg.widthPx.toFixed(1)}px`;
          }
        }

        // Gently fade out any surplus pool slots (e.g. when a 2-week wrap returns to 1 week)
        for (let idx = segments.length; idx < cur.slotPool.length; idx++) {
          const slot = cur.slotPool[idx];
          if (slot.visible) {
            slot.visible = false;
            slot.el.style.opacity = '0';
          }
        }

        cur.lastSlotScreenRect = segments.length > 0
          ? { left: segments[0].screenX, top: segments[0].screenY, width: segments[0].widthPx }
          : null;
      }

      function applyDragFrame(clientX, clientY) {
        if (!drag || !drag.active) return;
        const isMove = drag.mode === 'move';
        // While pointer is hovering the centered Station Dock card (which may overlap widgetWin), suppress calendar cell highlights!
        const hoverYmd = (drag.dispatchDockOpen && drag.inDispatchBox)
          ? ''
          : hitTestCellYmd(drag.cells, clientX, clientY, drag.gridRect);
        const dayChanged = hoverYmd !== drag.lastHoverYmd;

        if (dayChanged) {
          drag.lastHoverYmd = hoverYmd;
          clearHighlightedCells(drag);
          if (hoverYmd) {
            drag.overGrid = true;
            let nextStart = drag.origStart;
            let nextEnd = drag.origEnd;
            if (isMove) {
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
            const deltaDays = isMove ? diffDaysYMD(drag.origStart, nextStart) : 0;
            const deltaTag = (isMove && drag.batchTaskIds.length > 1 && deltaDays !== 0)
              ? ` (${deltaDays > 0 ? '+' : ''}${deltaDays}天)`
              : '';
            let rangeStr = '';
            if (isMove) {
              const sd = parseYMD(nextStart);
              const ed = parseYMD(nextEnd);
              if (sd && ed) {
                if (days > 1) {
                  const sameMonth = sd.getFullYear() === ed.getFullYear() && sd.getMonth() === ed.getMonth();
                  rangeStr = sameMonth
                    ? `${sd.getMonth() + 1}/${sd.getDate()}–${ed.getDate()} · ${days}天${deltaTag}`
                    : `${sd.getMonth() + 1}/${sd.getDate()}–${ed.getMonth() + 1}/${ed.getDate()} · ${days}天${deltaTag}`;
                } else {
                  rangeStr = `${ed.getMonth() + 1}/${ed.getDate()}${deltaTag}`;
                }
              } else {
                rangeStr = formatShortMD(nextEnd) + deltaTag;
              }
            } else {
              rangeStr = days > 1
                ? `${formatShortMD(nextStart)} ~ ${formatShortMD(nextEnd)} · 共 ${days} 天`
                : formatShortMD(nextEnd);
            }
            drag.ghostTxt.textContent = rangeStr;
            if (isMove && drag.ghostOutsideMode) {
              drag.ghostOutsideMode = false;
              drag.ghost.classList.remove('is-outside-grid');
              drag.ghostW = drag.batchTaskIds.length > 1 ? Math.max(176, drag.liftedW) : drag.liftedW;
            }
          } else {
            drag.overGrid = false;
            drag.previewStart = '';
            drag.previewEnd = '';
            drag.ghostTxt.textContent = '拖到日历格松手以调整日期';
            if (isMove && !drag.ghostOutsideMode) {
              drag.ghostOutsideMode = true;
              drag.ghost.classList.add('is-outside-grid');
            }
            hideAllPreviewSlots(drag, false);
          }
          // Avoid forced sync layout on cell-to-cell move drags where inline width/height are fixed!
          if (!isMove || drag.ghostOutsideMode) {
            drag.ghostW = drag.ghost.offsetWidth || (isMove ? drag.liftedW : 210);
            drag.ghostH = drag.ghost.offsetHeight || (isMove ? 24 : 30);
          }
        }

        // Update live preview task bars on day boundary changes inside the unified full-grid layer
        // (smooth 2D GPU glide across columns & week rows for both move and edge-to-edge resize!)
        if (drag.overGrid && dayChanged) {
          updateLivePreviewBars(drag, drag.previewStart, drag.previewEnd, clientX, hoverYmd);
        }

        // Leave-Calendar / Leave-List -> Trigger Full-Screen Click-Through Floating AI Station Dock (without opening StarHelm main window!)
        if (isMove) {
          const gr = drag.gridRect;
          let outsideCal = false;
          if (drag.fromCalendar && gr) {
            outsideCal = clientX < gr.left - 14 || clientX > gr.right + 14 || clientY < gr.top - 14 || clientY > gr.bottom + 14;
          } else {
            // Agenda rows and List rows open the centered Station Dock as soon as pointer leaves the widget edge (and cancel cleanly when dragged back inside!)
            outsideCal = clientX < 8 || clientX > drag.vw - 8 || clientY < 8 || clientY > drag.vh - 8;
          }
          const wantsDispatch = outsideCal || (drag.dispatchDockOpen && drag.inDispatchBox);
          if (wantsDispatch && !drag.dispatchDockOpen) {
            const curDrag = drag;
            curDrag.dispatchDockOpen = true;
            curDrag.ghost.classList.add('is-dispatch-mode');
            curDrag.ghost.style.opacity = '0';
            curDrag.ghostTxt.textContent = curDrag.batchTaskIds.length > 1
              ? `拖到屏幕中央工位派发 ${curDrag.batchTaskIds.length} 项`
              : '拖到屏幕中央工位松手派发';
            openBatchDispatchDock(curDrag.batchTaskIds, { mode: 'drag', noActivate: true }).catch(() => {
              if (drag === curDrag) {
                curDrag.dispatchDockOpen = false;
                curDrag.inDispatchBox = false;
                curDrag.ghost.classList.remove('is-dispatch-mode');
                curDrag.ghost.style.opacity = '';
              }
            });
          } else if (!wantsDispatch && drag.dispatchDockOpen) {
            drag.dispatchDockOpen = false;
            drag.inDispatchBox = false;
            drag.ghost.classList.remove('is-dispatch-mode');
            drag.ghost.style.opacity = '';
            if (drag.overGrid) {
              drag.lastHoverYmd = '__reenter__';
            } else {
              drag.ghostTxt.textContent = drag.fromList ? '拖出窗口到中央工位派发' : '拖到日历格松手以调整日期';
            }
            const closeSeq = ++state.dispatchSeq;
            callBackend('closeDesktopWidgetDispatch', { seq: closeSeq }).catch(() => {});
          }
          if (drag.dispatchDockOpen) {
            // Keep local widget ghost hidden while the full-workarea overlay's #wDispatchCursorGhost renders cleanly (zero double ghost!)
            drag.ghost.style.opacity = '0';
            const now = Date.now();
            if (!drag.hoverPingInFlight && now - drag.lastHoverPing >= 36) {
              drag.lastHoverPing = now;
              drag.hoverPingInFlight = true;
              const curDrag = drag;
              callBackend('updateDesktopWidgetDispatchHover').then(res => {
                if (drag === curDrag && res) {
                  curDrag.inDispatchBox = Boolean(res.inDockBox || res.inside);
                }
              }).catch(() => {}).finally(() => {
                curDrag.hoverPingInFlight = false;
              });
            }
          }
        }

        if (isMove) {
          // Lifted real task bar glides 1:1 directly beneath the pointer with subtle natural tilt!
          const dx = clientX - drag.lastClientX;
          drag.lastClientX = clientX;
          const targetTilt = Math.max(-2.2, Math.min(2.2, dx * 0.11));
          drag.tiltDeg = drag.tiltDeg * 0.72 + targetTilt * 0.28;
          // When dispatch overlay is open, do NOT clamp against the widget window edge!
          const gx = drag.dispatchDockOpen
            ? (clientX - drag.grabOffX)
            : Math.max(6, Math.min(drag.vw - drag.ghostW - 6, clientX - drag.grabOffX));
          const gy = drag.dispatchDockOpen
            ? (clientY - drag.grabOffY)
            : Math.max(6, Math.min(drag.vh - drag.ghostH - 6, clientY - drag.grabOffY));
          drag.ghost.style.transform = `translate3d(${gx.toFixed(1)}px, ${gy.toFixed(1)}px, 0) scale(1.03) rotate(${drag.tiltDeg.toFixed(2)}deg)`;
        } else {
          const gx = (clientX + 14 + drag.ghostW > drag.vw - 10)
            ? Math.max(8, clientX - drag.ghostW - 14)
            : Math.max(8, clientX + 14);
          const gy = (clientY + 14 + drag.ghostH > drag.vh - 10)
            ? Math.max(8, clientY - drag.ghostH - 12)
            : Math.max(8, clientY + 14);
          drag.ghost.style.transform = `translate3d(${Math.round(gx)}px, ${Math.round(gy)}px, 0)`;
        }
      }

      function animateGhostSettle(ghost, targetRect) {
        if (!ghost || !ghost.isConnected || !targetRect) {
          if (ghost && ghost.isConnected) ghost.remove();
          return;
        }
        ghost.classList.remove('is-outside-grid');
        ghost.classList.add('is-settling');
        requestAnimationFrame(() => {
          if (!ghost.isConnected) return;
          if (targetRect.width) ghost.style.width = `${Math.round(targetRect.width)}px`;
          ghost.style.transform = `translate3d(${targetRect.left.toFixed(1)}px, ${targetRect.top.toFixed(1)}px, 0) scale(1)`;
          ghost.style.opacity = '0';
        });
        setTimeout(() => {
          if (ghost.isConnected) ghost.remove();
        }, 175);
      }

      function finishDrag(commit, ev, fromNative = false) {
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
        try {
          if (cur.captureEl && cur.pointerId != null) cur.captureEl.releasePointerCapture(cur.pointerId);
        } catch {}
        document.body.classList.remove('is-cal-dragging', 'is-cal-dragging-move', 'is-cal-dragging-resize');
        clearHighlightedCells(cur);
        const landingRect = cur.lastSlotScreenRect;
        hideAllPreviewSlots(cur, true);
        for (let i = 0; i < cur.originBars.length; i++) {
          cur.originBars[i].classList.remove('is-dragging-origin');
        }
        const hadPendingRefresh = state.pendingRefreshAfterDrag;
        state.pendingRefreshAfterDrag = false;
        let committed = false;
        let dispatchedOut = fromNative;
        if (cur.active) {
          state.calDragSuppressClickUntil = Date.now() + 280;
          if (cur.dispatchDockOpen) {
            dispatchedOut = true;
            if (commit) {
              const idsToDispatch = cur.batchTaskIds.slice();
              callBackend('commitDesktopWidgetDispatchDrop', { taskIds: idsToDispatch }).catch(err => {
                showToast('派发失败：' + (err?.message || err));
                const closeSeq = ++state.dispatchSeq;
                callBackend('closeDesktopWidgetDispatch', { seq: closeSeq }).catch(() => {});
              });
            } else {
              const closeSeq = ++state.dispatchSeq;
              callBackend('closeDesktopWidgetDispatch', { seq: closeSeq }).catch(() => {});
            }
          } else if (commit && cur.overGrid && cur.previewStart && cur.previewEnd && (cur.previewStart !== cur.origStart || cur.previewEnd !== cur.origEnd)) {
            committed = true;
            if (cur.mode === 'move' && cur.batchTaskIds.length > 1) {
              const delta = diffDaysYMD(cur.origStart, cur.previewStart);
              commitBatchCalendarDates(cur.batchTaskIds, delta, cur.previewEnd);
            } else {
              const modeLabel = cur.mode === 'move' ? '已移动日期' : (cur.mode === 'resize-start' ? '已调整开始日期' : '已调整结束日期');
              commitCalendarTaskDates(cur.taskId, cur.origStart, cur.origEnd, cur.previewStart, cur.previewEnd, modeLabel);
            }
          }
        }
        // Magnetic fly-into-slot settle on drop (or gentle spring-back to origin on cancel)!
        if (cur.ghost && cur.ghost.isConnected) {
          if (dispatchedOut) {
            cur.ghost.remove();
          } else if (cur.mode === 'move' && committed && landingRect) {
            animateGhostSettle(cur.ghost, landingRect);
          } else if (cur.mode === 'move' && !committed && cur.origBarRect) {
            animateGhostSettle(cur.ghost, { left: cur.origBarRect.left, top: cur.origBarRect.top, width: cur.origBarRect.width });
          } else {
            cur.ghost.remove();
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

      function snapshotWeeks(gridRect) {
        const nodes = $('#wCalGrid')?.querySelectorAll('.w-cal-week[data-wk-start]') || [];
        const out = [];
        for (let i = 0; i < nodes.length; i++) {
          const el = nodes[i];
          const barsEl = el.querySelector('.w-cal-week-bars');
          const br = barsEl ? barsEl.getBoundingClientRect() : el.getBoundingClientRect();
          out.push({
            startYmd: el.dataset.wkStart || '',
            endYmd: el.dataset.wkEnd || '',
            ymds: (el.dataset.wkYmds || '').split(','),
            left: br.left,
            top: br.top,
            relLeft: gridRect ? (br.left - gridRect.left) : 0,
            relTop: gridRect ? (br.top - gridRect.top) : 0,
            width: br.width,
          });
        }
        return out;
      }

      function beginDragFromElement(e, task, mode, origStart, origEnd, anchorYmd, origLane = -1, origWeekStart = '', origBarRect = null, fromCalendar = true, captureEl = null, fromList = false) {
        if (drag) finishDrag(false);
        // Clean up any lingering settling ghost from a rapid previous drop
        document.querySelectorAll('.w-cal-drag-ghost.is-settling').forEach(el => el.remove());
        if (!task) return;
        const todayFallback = formatDateYMD(new Date());
        const effStart = origStart || todayFallback;
        const effEnd = origEnd || effStart;
        const origStartDate = parseYMD(effStart);
        const origEndDate = parseYMD(effEnd);
        if (!origStartDate || !origEndDate) return;
        const fs = document.documentElement.dataset.fs;
        const fsScale = fs === 'xl' ? 1.2 : (fs === 'lg' ? 1.1 : (fs === 'sm' ? 0.9 : 1));
        const liftedW = origBarRect
          ? Math.max(128, Math.min(248, Math.round(origBarRect.width)))
          : 196;
        let grabOffX = 48;
        let grabOffY = 11;
        if (origBarRect && origBarRect.width > 0) {
          const ratioX = Math.max(0.12, Math.min(0.88, (e.clientX - origBarRect.left) / origBarRect.width));
          grabOffX = Math.round(ratioX * liftedW);
          grabOffY = Math.max(5, Math.min(18, Math.round(e.clientY - origBarRect.top)));
        }
        const batchTaskIds = (mode === 'move' && state.selectedTaskIds.size > 1 && state.selectedTaskIds.has(task.id))
          ? [task.id, ...Array.from(state.selectedTaskIds).filter(id => id !== task.id)]
          : [task.id];
        drag = {
          taskId: task.id,
          batchTaskIds,
          taskTitle: task.title || '待办任务',
          taskPriority: Number(task.priority || 0),
          mode,
          fromCalendar,
          fromList,
          pointerId: e.pointerId,
          captureEl,
          dispatchDockOpen: false,
          inDispatchBox: false,
          hoverPingInFlight: false,
          ghostOutsideMode: false,
          lastHoverPing: 0,
          origStart: effStart,
          origEnd: effEnd,
          origStartDate,
          origEndDate,
          origLane,
          origWeekStart,
          origBarRect,
          liftedW,
          grabOffX,
          grabOffY,
          lastClientX: e.clientX,
          tiltDeg: 0,
          laneStep: Math.round(18 * fsScale) + 2,
          anchorYmd: anchorYmd || effStart,
          previewStart: '',
          previewEnd: '',
          overGrid: false,
          lastHoverYmd: '__init__',
          startX: e.clientX,
          startY: e.clientY,
          active: false,
          cells: [],
          weeks: [],
          gridRect: null,
          layer: null,
          slotPool: [],
          seededPrimary: false,
          lastSlotScreenRect: null,
          highlightedCells: [],
          originBars: [],
          ghost: null,
          ghostTxt: null,
          ghostW: liftedW,
          ghostH: 24,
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
        const origLane = Number.isFinite(Number(bar.dataset.calLane)) ? Number(bar.dataset.calLane) : 0;
        const origWk = bar.dataset.calWk || '';
        const origBarRect = bar.getBoundingClientRect();
        beginDragFromElement(e, task, mode, bar.dataset.calStart, bar.dataset.calEnd, anchorYmd, origLane, origWk, origBarRect, true, $('#wCalGrid'), false);
      });

      // Allow dragging an agenda task row (single or Ctrl-selected batch!) onto any calendar cell OR out to Station Dock!
      $('#wCalAgendaList').addEventListener('pointerdown', e => {
        if (e.button !== 0 || e.target.closest('button, input')) return;
        const row = e.target.closest('.w-row[data-task-id]');
        if (!row) return;
        const task = state.tasks.find(t => t.id === row.dataset.taskId);
        if (!task) return;
        const span = getTaskDateSpan(task);
        const startY = span ? span.startYmd : state.calSelectedYMD;
        const endY = span ? span.endYmd : state.calSelectedYMD;
        beginDragFromElement(e, task, 'move', startY, endY, state.calSelectedYMD, -1, '', null, false, $('#wCalAgendaList'), false);
      });

      // Allow dragging a List View task row (single or Ctrl-selected batch!) directly out to the centered Station Dock!
      $('#wList')?.addEventListener('pointerdown', e => {
        if (e.button !== 0 || e.target.closest('button, input')) return;
        const row = e.target.closest('.w-row[data-task-id]');
        if (!row) return;
        const task = state.tasks.find(t => t.id === row.dataset.taskId);
        if (!task) return;
        const span = getTaskDateSpan(task);
        const startY = span ? span.startYmd : formatDateYMD(new Date());
        const endY = span ? span.endYmd : startY;
        beginDragFromElement(e, task, 'move', startY, endY, startY, -1, '', null, false, $('#wList'), true);
      });

      window.addEventListener('pointermove', e => {
        if (!drag) return;
        if (!drag.active) {
          const minMove = (e.ctrlKey || e.metaKey) ? 9 : 5;
          if (Math.hypot(e.clientX - drag.startX, e.clientY - drag.startY) < minMove) return;
          drag.active = true;
          state.calDragging = true;
          try {
            if (drag.captureEl && drag.pointerId != null) drag.captureEl.setPointerCapture(drag.pointerId);
          } catch {}
          closePopovers();
          const gEl = drag.fromList ? null : $('#wCalGrid');
          drag.gridRect = gEl ? gEl.getBoundingClientRect() : null;
          drag.cells = gEl ? snapshotCells() : [];
          drag.weeks = gEl ? snapshotWeeks(drag.gridRect) : [];
          if (gEl) {
            const layer = document.createElement('div');
            layer.className = 'w-cal-drag-layer';
            layer.setAttribute('aria-hidden', 'true');
            gEl.appendChild(layer);
            drag.layer = layer;
          }
          if (drag.mode === 'move') {
            const exactAnchor = hitTestCellYmd(drag.cells, drag.startX, drag.startY, drag.gridRect);
            if (exactAnchor) drag.anchorYmd = exactAnchor;
          }
          drag.vw = window.innerWidth || 640;
          drag.vh = window.innerHeight || 720;
          $('#wCalGrid')?.querySelectorAll('.w-cal-bar.is-hovered').forEach(el => el.classList.remove('is-hovered'));
          const originSet = [];
          for (const tid of drag.batchTaskIds) {
            const bars = $('#wCalGrid')?.querySelectorAll(`.w-cal-bar[data-cal-task-id="${CSS.escape(tid)}"]`) || [];
            for (let i = 0; i < bars.length; i++) originSet.push(bars[i]);
          }
          drag.originBars = originSet;
          for (let i = 0; i < drag.originBars.length; i++) drag.originBars[i].classList.add('is-dragging-origin');
          document.body.classList.add('is-cal-dragging', drag.mode === 'move' ? 'is-cal-dragging-move' : 'is-cal-dragging-resize');

          const ghost = document.createElement('div');
          const isMove = drag.mode === 'move';
          if (isMove) {
            const isBatch = drag.batchTaskIds.length > 1;
            ghost.className = `w-cal-drag-ghost is-lifted-bar ${prioClass(drag.taskPriority)}${isBatch ? ' is-batch-drag' : ''}`;
            ghost.style.width = `${isBatch ? Math.max(176, drag.liftedW) : drag.liftedW}px`;
            const titleEl = document.createElement('span');
            titleEl.className = 'w-cal-drag-ghost-title';
            titleEl.textContent = drag.taskTitle;
            ghost.appendChild(titleEl);
            if (isBatch) {
              const cntEl = document.createElement('span');
              cntEl.className = 'w-cal-drag-ghost-count';
              cntEl.textContent = `共 ${drag.batchTaskIds.length} 项`;
              ghost.appendChild(cntEl);
            }
            const pillEl = document.createElement('span');
            pillEl.className = 'w-cal-drag-ghost-pill';
            pillEl.textContent = drag.fromList ? '拖出窗口到中央工位派发' : '拖到日历格松手以调整日期';
            ghost.appendChild(pillEl);
            drag.ghostTxt = pillEl;
          } else {
            ghost.className = 'w-cal-drag-ghost';
            const tagEl = document.createElement('span');
            tagEl.className = 'w-cal-drag-ghost-tag';
            tagEl.textContent = drag.mode === 'resize-start' ? '开始日' : '结束日';
            ghost.appendChild(tagEl);
            const txtEl = document.createElement('span');
            txtEl.textContent = '拖到日历格松手以调整日期';
            ghost.appendChild(txtEl);
            drag.ghostTxt = txtEl;
          }
          document.body.appendChild(ghost);
          drag.ghost = ghost;
          drag.ghostW = ghost.offsetWidth || (isMove ? drag.liftedW : 210);
          drag.ghostH = ghost.offsetHeight || (isMove ? 24 : 30);
          // Position immediately on activation so there is zero 1-frame (0,0) flash!
          applyDragFrame(e.clientX, e.clientY);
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
      window.addEventListener('blur', () => {
        // When native Win32 drag-tracker is active on the floating dispatch overlay, let the tracker handle drop cleanly!
        if (drag && drag.dispatchDockOpen) return;
        finishDrag(false);
      });

      state.cancelCalDrag = () => {
        if (!drag) return false;
        finishDrag(false);
        return true;
      };

      // Expose clean teardown when Go's native 60fps Win32 drag tracker completes a cross-window drop!
      state.finishCalDragFromNative = () => {
        if (!drag) return;
        drag.dispatchDockOpen = false;
        finishDrag(false, null, true);
      };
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
      if (Date.now() < state.calDragSuppressClickUntil) return;
      if (e.ctrlKey || e.metaKey) return;
      // Only trigger when double-clicking empty calendar cell area (never on a task bar!)
      if (e.target.closest('[data-cal-task-id]')) return;
      const cell = e.target.closest('[data-cal-ymd]');
      if (!cell) return;
      triggerCalCellCreate(cell.dataset.calYmd);
    });

    // OS File & Image Drag-Drop directly onto any Calendar Cell -> auto-open Create Task window with date + staged files!
    (function wireCalendarFileDrop() {
      let activeFileDropCell = null;
      const findNearestCalCell = (clientX, clientY) => {
        const direct = document.elementsFromPoint(clientX, clientY).find(el => el.classList?.contains('w-cal-cell') && el.dataset?.calYmd);
        if (direct) return direct;
        const nodes = $('#wCalGrid')?.querySelectorAll('.w-cal-cell[data-cal-ymd]') || [];
        let best = null;
        let bestDist = Infinity;
        for (let i = 0; i < nodes.length; i++) {
          const r = nodes[i].getBoundingClientRect();
          const dx = clientX < r.left ? (r.left - clientX) : (clientX > r.right ? (clientX - r.right) : 0);
          const dy = clientY < r.top ? (r.top - clientY) : (clientY > r.bottom ? (clientY - r.bottom) : 0);
          const dist = dx * dx + dy * dy;
          if (dist < bestDist) {
            bestDist = dist;
            best = nodes[i];
          }
        }
        return bestDist <= 400 ? best : null;
      };
      const clearFileDropState = () => {
        if (activeFileDropCell) {
          activeFileDropCell.classList.remove('is-file-drop-target');
          activeFileDropCell = null;
        }
        const badge = $('#wCalFileDropBadge');
        if (badge) badge.hidden = true;
      };
      const calGrid = $('#wCalGrid');
      if (!calGrid) return;

      // Prevent WebView2 from navigating away when user drops OS files anywhere on the primary widget
      window.addEventListener('dragover', e => {
        if (!hasDragFiles(e)) return;
        if (e.target.closest('#wCreateModal')) return;
        e.preventDefault();
      });
      window.addEventListener('drop', e => {
        if (!hasDragFiles(e)) return;
        if (e.target.closest('#wCreateModal') || e.target.closest('#wCalGrid')) return;
        e.preventDefault();
        clearFileDropState();
      });

      calGrid.addEventListener('dragover', e => {
        if (state.calDragging || !hasDragFiles(e)) return;
        e.preventDefault();
        e.dataTransfer.dropEffect = 'copy';
        const cell = e.target.closest('.w-cal-cell[data-cal-ymd]') || findNearestCalCell(e.clientX, e.clientY);
        if (cell !== activeFileDropCell) {
          if (activeFileDropCell) activeFileDropCell.classList.remove('is-file-drop-target');
          activeFileDropCell = cell || null;
          if (activeFileDropCell) {
            activeFileDropCell.classList.add('is-file-drop-target');
            const badge = $('#wCalFileDropBadge');
            if (badge) {
              badge.textContent = `松手以在 ${formatShortMD(activeFileDropCell.dataset.calYmd)} 创建带附件任务`;
              badge.hidden = false;
            }
          } else {
            const badge = $('#wCalFileDropBadge');
            if (badge) badge.hidden = true;
          }
        }
      });

      calGrid.addEventListener('dragleave', e => {
        if (!calGrid.contains(e.relatedTarget)) {
          clearFileDropState();
        }
      });

      calGrid.addEventListener('drop', async e => {
        if (state.calDragging || !hasDragFiles(e)) return;
        e.preventDefault();
        e.stopPropagation();
        const cell = activeFileDropCell
          || e.target.closest('.w-cal-cell[data-cal-ymd]')
          || findNearestCalCell(e.clientX, e.clientY);
        const ymd = cell?.dataset?.calYmd || state.calSelectedYMD;
        clearFileDropState();

        // Filter out directories with clear user feedback
        const dtItems = Array.from(e.dataTransfer?.items || []);
        const hasDirectory = dtItems.some(it => it.webkitGetAsEntry?.()?.isDirectory);
        const files = Array.from(e.dataTransfer?.files || []).filter((f, idx) => {
          const entry = dtItems[idx]?.webkitGetAsEntry?.();
          return !entry || !entry.isDirectory;
        });
        if (!files.length) {
          if (hasDirectory) showToast('暂不支持直接拖入文件夹，请拖入具体文件或图片');
          return;
        }
        const staged = await readFilesToStagedAttachments(files, 15 * 1024 * 1024, 25 * 1024 * 1024, { includePreview: false });
        if (!staged.length) return;
        const firstStem = String(staged[0].name || '').replace(/\.[^.]+$/, '').trim() || '附件任务';
        const presetTitle = staged.length > 1 ? `${firstStem} 等 ${staged.length} 个文件` : firstStem;
        state.calSelectedYMD = ymd;
        syncQuickTriggerLabel();
        openCreateModal(ymd, '', { presetAttachments: staged, presetTitle });
      });
    })();

    // Wire Floating Multi-Select Batch Action Bar
    $('#wBatchDispatchBtn')?.addEventListener('click', () => {
      const ids = Array.from(state.selectedTaskIds);
      if (!ids.length) return;
      openBatchDispatchDock(ids, { mode: 'pick', noActivate: false }).catch(err => showToast('打开工位失败：' + (err?.message || err)));
    });
    $('#wBatchTodayBtn')?.addEventListener('click', () => {
      commitBatchSetDate(Array.from(state.selectedTaskIds), formatDateYMD(new Date()), '今天');
    });
    $('#wBatchTomorrowBtn')?.addEventListener('click', () => {
      commitBatchSetDate(Array.from(state.selectedTaskIds), formatDateYMD(addDays(new Date(), 1)), '明天');
    });
    $('#wBatchDoneBtn')?.addEventListener('click', e => {
      const r = e.currentTarget.getBoundingClientRect();
      commitBatchComplete(Array.from(state.selectedTaskIds), r.left + r.width / 2, r.top);
    });
    $('#wBatchClearBtn')?.addEventListener('click', () => clearMultiSelection());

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
      if (!btn || btn.dataset.pin === (state.config.pinMode || 'desktop')) return;
      updateConfig({ pinMode: btn.dataset.pin }, true);
    });

    $('#wFontSeg')?.addEventListener('click', e => {
      const btn = e.target.closest('[data-font]');
      if (!btn) return;
      const nextFs = normalizeFontSize(btn.dataset.font);
      if (nextFs === normalizeFontSize(state.config.fontSize)) return;
      updateConfig({ fontSize: nextFs }, normalizeMode(state.config.mode) !== 'calendar');
    });

    $('#wThemeSeg')?.addEventListener('click', e => {
      const btn = e.target.closest('[data-theme]');
      if (!btn) return;
      const nextTm = normalizeThemeMode(btn.dataset.theme);
      if (nextTm === normalizeThemeMode(state.config.themeMode)) return;
      updateConfig({ themeMode: nextTm }, true);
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

    if (IS_DISPATCH_WINDOW) {
      return;
    }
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
        const res = await patchTaskSafely(task.id, { due: nextDue });
        if (!res?.syncError) showToast(nextDue ? `已调整截止时间至 ${nextDue}` : '已清除截止时间');
        await refreshState(false);
      } catch (err) { showToast('修改日期失败：' + (err?.message || err)); }
      return;
    }

    const startBtn = e.target.closest('[data-ctx-start]');
    if (startBtn && task) {
      const nextStart = startBtn.dataset.ctxStart;
      closePopovers();
      try {
        const res = await patchTaskSafely(task.id, { startAt: nextStart });
        if (!res?.syncError) showToast(nextStart ? `已设置开始日期为 ${nextStart}` : '已恢复为单天任务');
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
        await callBackend('deleteTask', { taskId: task.id, syncRemote: true, lean: true });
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
            await callBackend('reopenTask', { taskId: task.id, lean: true });
            showToast(`已恢复：「${task.title}」`);
          } else {
            playWidgetCompletionCelebration(cx, cy);
            await callBackend('closeTask', { taskId: task.id, syncRemote: true, lean: true });
            showToast(`已完成：「${task.title}」`, task.id);
          }
          await loadDetailTask(task.id, state.detailSide, false);
        } finally { state.pendingToggleIds.delete(task.id); }
      } else if (act === 'detail-dispatch' && task) {
        const pickedHostId = String($('#wDetailHostSel')?.value || state.detailTargetHostId || '').trim();
        const res = await dispatchTaskToDefault(task.id, pickedHostId);
        if (res) {
          showToast(res?.remoteHostName ? `已派发到「${res.remoteHostName}」执行` : '已派发给 AI 执行');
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
      // Batch Multi-Select Context Menu Actions
      else if (act === 'batch-dispatch') {
        openBatchDispatchDock(Array.from(state.selectedTaskIds), { mode: 'pick', noActivate: false }).catch(err => showToast('打开工位失败：' + (err?.message || err)));
      } else if (act === 'batch-today') {
        await commitBatchSetDate(Array.from(state.selectedTaskIds), formatDateYMD(new Date()), '今天');
      } else if (act === 'batch-tomorrow') {
        await commitBatchSetDate(Array.from(state.selectedTaskIds), formatDateYMD(addDays(new Date(), 1)), '明天');
      } else if (act === 'batch-done') {
        await commitBatchComplete(Array.from(state.selectedTaskIds), cx, cy);
      } else if (act === 'batch-clear') {
        clearMultiSelection();
      }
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
          await callBackend('archiveTask', { taskId: task.id, lean: true });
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
          const res = await dispatchTaskToDefault(task.id);
          if (res) {
            showToast(res?.remoteHostName ? `已派发到「${res.remoteHostName}」执行` : '已派发给 AI 执行');
            await refreshState(false);
          }
        } else if (act === 'toggle') {
          if (state.pendingToggleIds.has(task.id)) return;
          state.pendingToggleIds.add(task.id);
          try {
            if (isDoneTask(task)) {
              await callBackend('reopenTask', { taskId: task.id, lean: true });
              showToast(`已恢复：「${task.title}」`);
            } else {
              playWidgetCompletionCelebration(cx, cy);
              await Promise.all([
                callBackend('closeTask', { taskId: task.id, syncRemote: true, lean: true }),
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
    if (!tid || state.pendingToggleIds.has(tid)) return;
    $('#wToast').hidden = true;
    state.undoTaskId = '';
    state.pendingToggleIds.add(tid);
    try {
      await callBackend('reopenTask', { taskId: tid, lean: true });
      await refreshState(false);
    } catch (err) {
      showToast('撤销失败：' + (err?.message || err));
    } finally {
      state.pendingToggleIds.delete(tid);
    }
  });

  // =========================================================================
  // Custom Frosted-Glass Dropdown Portals (#wSelectPop & #wComboPop)
  // Replaces ALL native WebView2 <select> and <input list="..."> popups
  // =========================================================================
  const DD_CHECK_SVG = '<svg class="w-dd-check" width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polyline points="20 6 9 17 4 12"/></svg>';
  const DD_SEARCH_SVG = '<svg class="w-dd-search-ico" width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.1" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="11" cy="11" r="7"/><path d="m20 20-3.5-3.5"/></svg>';

  const ddState = {
    selectEl: null,
    selectPop: null,
    selectSearchWrap: null,
    selectSearchEl: null,
    selectListEl: null,
    selectItems: [],
    selectActiveIdx: -1,
    selectQuery: '',
    selectHasSearch: false,

    comboEl: null,
    comboPop: null,
    comboListEl: null,
    comboItems: [],
    comboActiveIdx: -1,
    comboFilterActive: false,
    comboSuppressFocusOpen: false,
    comboPointerDownInside: false,
  };

  function isElementVisible(el) {
    if (!el || !el.isConnected || el.hidden) return false;
    const rect = el.getBoundingClientRect();
    return rect.width > 0 && rect.height > 0;
  }

  function isCustomDropdownOpen() {
    return Boolean(
      (ddState.selectPop && !ddState.selectPop.hidden)
      || (ddState.comboPop && !ddState.comboPop.hidden)
    );
  }

  function ddFuzzyScore(query, text) {
    const q = String(query || '').trim().toLowerCase();
    if (!q) return 1;
    const t = String(text || '').toLowerCase();
    if (!t) return 0;
    if (t === q) return 100;
    if (t.startsWith(q)) return 80;
    if (t.includes(q)) return 60;
    const parts = q.split(/\s+/).filter(Boolean);
    if (parts.length > 1 && parts.every(p => t.includes(p))) return 45;
    let qi = 0;
    for (let i = 0; i < t.length && qi < q.length; i++) {
      if (t[i] === q[qi]) qi++;
    }
    return qi === q.length ? 20 : 0;
  }

  function positionDropdownPortal(popEl, listEl, triggerEl, maxListHeight, hasSearch, keepDirection) {
    if (!popEl || !listEl || !triggerEl || !isElementVisible(triggerEl)) return false;
    const rect = triggerEl.getBoundingClientRect();
    const vw = window.innerWidth;
    const vh = window.innerHeight;
    if (rect.bottom < 0 || rect.top > vh || rect.right < 0 || rect.left > vw) return false;

    const pad = 8;
    const gap = 5;
    const trigW = Math.round(rect.width);
    const maxW = Math.min(Math.max(trigW, 240), vw - pad * 2);
    popEl.style.minWidth = `${Math.min(trigW, vw - pad * 2)}px`;
    popEl.style.width = trigW >= 150 ? `${Math.min(trigW, vw - pad * 2)}px` : 'max-content';
    popEl.style.maxWidth = `${maxW}px`;
    listEl.style.maxHeight = `${maxListHeight}px`;

    const wasHidden = popEl.hidden;
    if (wasHidden) {
      popEl.style.visibility = 'hidden';
      popEl.hidden = false;
    }

    const searchH = hasSearch && ddState.selectSearchWrap && !ddState.selectSearchWrap.hidden
      ? (ddState.selectSearchWrap.offsetHeight || 39)
      : 0;
    const naturalH = popEl.offsetHeight;
    const spaceBelow = vh - rect.bottom - gap - pad;
    const spaceAbove = rect.top - gap - pad;

    let placeAbove;
    if (keepDirection) {
      placeAbove = popEl.classList.contains('is-above');
    } else {
      placeAbove = (spaceBelow < naturalH) && (spaceAbove > spaceBelow);
    }

    const avail = Math.max(72, placeAbove ? spaceAbove : spaceBelow);
    const clampedListMax = Math.max(56, Math.min(maxListHeight, avail - searchH - 12));
    listEl.style.maxHeight = `${clampedListMax}px`;

    const actualW = popEl.offsetWidth;
    const actualH = popEl.offsetHeight;
    const left = Math.max(pad, Math.min(Math.round(rect.left), vw - actualW - pad));
    const top = placeAbove
      ? Math.max(pad, Math.round(rect.top - gap - actualH))
      : Math.min(vh - pad - actualH, Math.round(rect.bottom + gap));

    popEl.style.left = `${left}px`;
    popEl.style.top = `${top}px`;
    popEl.classList.toggle('is-above', placeAbove);
    if (wasHidden) popEl.style.visibility = '';
    return true;
  }

  // ---- Custom <select> Portal (#wSelectPop) ----
  function ensureSelectPop() {
    if (ddState.selectPop && ddState.selectPop.isConnected) return ddState.selectPop;
    const pop = document.createElement('div');
    pop.id = 'wSelectPop';
    pop.className = 'w-dd-pop w-sel-pop';
    pop.setAttribute('role', 'listbox');
    pop.hidden = true;
    pop.innerHTML = `
      <div class="w-dd-search-wrap" hidden>
        ${DD_SEARCH_SVG}
        <input type="text" class="w-dd-search" placeholder="筛选选项…" autocomplete="off" spellcheck="false" aria-label="筛选选项" />
      </div>
      <div class="w-dd-list"></div>
    `;
    document.body.appendChild(pop);
    ddState.selectPop = pop;
    ddState.selectSearchWrap = pop.querySelector('.w-dd-search-wrap');
    ddState.selectSearchEl = pop.querySelector('.w-dd-search');
    ddState.selectListEl = pop.querySelector('.w-dd-list');

    ddState.selectSearchEl.addEventListener('input', e => {
      ddState.selectQuery = String(e.target.value || '');
      renderSelectPopList();
      if (ddState.selectEl) {
        positionDropdownPortal(ddState.selectPop, ddState.selectListEl, ddState.selectEl, 220, ddState.selectHasSearch, true);
      }
    });

    ddState.selectListEl.addEventListener('mousedown', e => {
      const btn = e.target.closest('.w-dd-opt');
      if (!btn || btn.classList.contains('is-disabled')) return;
      e.preventDefault();
      const idx = Number(btn.dataset.optIdx);
      if (Number.isInteger(idx)) commitSelectOption(idx);
    });

    ddState.selectListEl.addEventListener('mousemove', e => {
      const btn = e.target.closest('.w-dd-opt');
      if (!btn || btn.classList.contains('is-disabled')) return;
      const itemIdx = ddState.selectItems.findIndex(it => it.el === btn);
      if (itemIdx >= 0 && itemIdx !== ddState.selectActiveIdx) {
        setSelectActive(itemIdx, false);
      }
    });

    return pop;
  }

  function setSelectActive(idx, scrollIntoView) {
    const items = ddState.selectItems;
    if (!items.length) {
      ddState.selectActiveIdx = -1;
      return;
    }
    const clamped = ((idx % items.length) + items.length) % items.length;
    if (ddState.selectActiveIdx >= 0 && items[ddState.selectActiveIdx]?.el) {
      items[ddState.selectActiveIdx].el.classList.remove('is-active');
    }
    ddState.selectActiveIdx = clamped;
    const cur = items[clamped];
    if (cur?.el) {
      cur.el.classList.add('is-active');
      if (scrollIntoView) cur.el.scrollIntoView({ block: 'nearest' });
    }
  }

  function moveSelectActive(delta) {
    if (!ddState.selectItems.length) return;
    if (ddState.selectActiveIdx < 0) {
      setSelectActive(delta > 0 ? 0 : ddState.selectItems.length - 1, true);
    } else {
      setSelectActive(ddState.selectActiveIdx + delta, true);
    }
  }

  function renderSelectPopList() {
    const sel = ddState.selectEl;
    const listEl = ddState.selectListEl;
    if (!sel || !listEl) return;

    const q = ddState.selectQuery.trim();
    const selIdx = sel.selectedIndex;
    const htmlParts = [];
    const entries = [];

    const pushOption = (opt, groupDisabled, groupLabel) => {
      const label = String(opt.textContent || opt.label || opt.value || '').trim();
      const val = String(opt.value || '');
      if (q) {
        const hay = groupLabel ? `${groupLabel} ${label} ${val}` : `${label} ${val}`;
        if (ddFuzzyScore(q, hay) <= 0) return false;
      }
      const disabled = Boolean(opt.disabled || groupDisabled);
      const selected = opt.index === selIdx;
      const entryIdx = entries.length;
      if (!disabled) entries.push({ optIndex: opt.index, selected, el: null });
      htmlParts.push(
        `<button type="button" class="w-dd-opt${selected ? ' is-selected' : ''}${disabled ? ' is-disabled' : ''}" role="option" aria-selected="${selected ? 'true' : 'false'}" aria-disabled="${disabled ? 'true' : 'false'}" data-opt-idx="${opt.index}" data-entry-idx="${disabled ? -1 : entryIdx}" title="${esc(label)}">` +
          `<span class="w-dd-opt-lbl">${esc(label)}</span>` +
          `${selected ? DD_CHECK_SVG : ''}` +
        `</button>`
      );
      return true;
    };

    for (const child of sel.children) {
      if (child.tagName === 'OPTGROUP') {
        const groupLabel = String(child.label || '').trim();
        const groupDisabled = Boolean(child.disabled);
        const startLen = htmlParts.length;
        const headerIdx = startLen;
        htmlParts.push('');
        let added = 0;
        for (const opt of child.children) {
          if (opt.tagName === 'OPTION' && pushOption(opt, groupDisabled, groupLabel)) added++;
        }
        if (added > 0) {
          htmlParts[headerIdx] = `<div class="w-dd-group" title="${esc(groupLabel)}">${esc(groupLabel)}</div>`;
        } else {
          htmlParts.splice(headerIdx, 1);
        }
      } else if (child.tagName === 'OPTION') {
        pushOption(child, false, '');
      }
    }

    if (htmlParts.length === 0) {
      listEl.innerHTML = '<div class="w-dd-empty">无匹配选项</div>';
      ddState.selectItems = [];
      ddState.selectActiveIdx = -1;
      return;
    }

    listEl.innerHTML = htmlParts.join('');
    listEl.querySelectorAll('.w-dd-opt[data-entry-idx]').forEach(btn => {
      const ei = Number(btn.dataset.entryIdx);
      if (ei >= 0 && entries[ei]) entries[ei].el = btn;
    });
    ddState.selectItems = entries;
    ddState.selectActiveIdx = -1;

    const selEntryIdx = entries.findIndex(it => it.selected);
    if (selEntryIdx >= 0) setSelectActive(selEntryIdx, false);
    else if (entries.length > 0) setSelectActive(0, false);
  }

  function openSelectPop(sel) {
    if (!sel || sel.tagName !== 'SELECT' || sel.disabled || sel.multiple || (sel.size && sel.size > 1)) return;
    if (!isElementVisible(sel)) return;

    closeComboPop(false);
    if (ddState.selectEl && ddState.selectEl !== sel) {
      ddState.selectEl.classList.remove('is-w-pop-open');
      ddState.selectEl.setAttribute('aria-expanded', 'false');
    }

    const pop = ensureSelectPop();
    ddState.selectEl = sel;
    ddState.selectQuery = '';
    ddState.selectHasSearch = sel.options.length >= 8;

    sel.classList.add('is-w-pop-open');
    sel.setAttribute('aria-expanded', 'true');

    const isMono = /mono|consolas|courier/i.test(getComputedStyle(sel).fontFamily || '');
    pop.classList.toggle('is-mono', isMono);
    ddState.selectSearchWrap.hidden = !ddState.selectHasSearch;
    ddState.selectSearchEl.value = '';

    renderSelectPopList();
    if (!positionDropdownPortal(pop, ddState.selectListEl, sel, 220, ddState.selectHasSearch, false)) {
      closeSelectPop(false);
      return;
    }

    if (ddState.selectActiveIdx >= 0 && ddState.selectItems[ddState.selectActiveIdx]?.el) {
      ddState.selectItems[ddState.selectActiveIdx].el.scrollIntoView({ block: 'nearest' });
    }

    if (ddState.selectHasSearch) {
      ddState.selectSearchEl.focus({ preventScroll: true });
    } else {
      sel.focus({ preventScroll: true });
    }
  }

  function closeSelectPop(restoreFocus) {
    const sel = ddState.selectEl;
    if (ddState.selectPop) {
      ddState.selectPop.hidden = true;
      ddState.selectPop.classList.remove('is-above');
    }
    if (sel) {
      sel.classList.remove('is-w-pop-open');
      sel.setAttribute('aria-expanded', 'false');
    }
    ddState.selectEl = null;
    ddState.selectItems = [];
    ddState.selectActiveIdx = -1;
    ddState.selectQuery = '';
    ddState.selectHasSearch = false;
    if (restoreFocus && sel && sel.isConnected && !sel.disabled) {
      sel.focus({ preventScroll: true });
    }
  }

  function commitSelectOption(optIndex) {
    const sel = ddState.selectEl;
    if (!sel) return;
    const opt = sel.options[optIndex];
    if (!opt || opt.disabled || opt.parentElement?.disabled) return;
    sel.selectedIndex = optIndex;
    sel.value = opt.value;
    closeSelectPop(true);
    sel.dispatchEvent(new Event('change', { bubbles: true }));
  }

  // ---- Custom <input list="..."> Combobox Portal (#wComboPop) ----
  function upgradeDatalistInput(inp) {
    if (!inp || inp.tagName !== 'INPUT') return null;
    const rawList = inp.getAttribute('list');
    if (rawList) {
      inp.setAttribute('data-w-list', rawList);
      inp.removeAttribute('list');
    }
    const listId = inp.getAttribute('data-w-list');
    if (!listId) return null;
    if (!inp.classList.contains('w-combo-inp')) {
      inp.classList.add('w-combo-inp');
      inp.setAttribute('autocomplete', 'off');
      inp.setAttribute('role', 'combobox');
      inp.setAttribute('aria-autocomplete', 'list');
      inp.setAttribute('aria-expanded', 'false');
    }
    return listId;
  }

  function upgradeDatalistInputs(root) {
    (root || document).querySelectorAll('input[list], input[data-w-list]').forEach(upgradeDatalistInput);
  }

  function ensureComboPop() {
    if (ddState.comboPop && ddState.comboPop.isConnected) return ddState.comboPop;
    const pop = document.createElement('div');
    pop.id = 'wComboPop';
    pop.className = 'w-dd-pop w-combo-pop';
    pop.setAttribute('role', 'listbox');
    pop.hidden = true;
    pop.innerHTML = '<div class="w-dd-list"></div>';
    document.body.appendChild(pop);
    ddState.comboPop = pop;
    ddState.comboListEl = pop.querySelector('.w-dd-list');

    pop.addEventListener('mousedown', e => {
      ddState.comboPointerDownInside = true;
      const btn = e.target.closest('.w-dd-opt');
      if (!btn || btn.classList.contains('is-disabled')) return;
      e.preventDefault();
      const idx = Number(btn.dataset.comboIdx);
      if (Number.isInteger(idx) && ddState.comboItems[idx]) {
        commitComboOption(ddState.comboItems[idx].value);
      }
    });

    ddState.comboListEl.addEventListener('mousemove', e => {
      const btn = e.target.closest('.w-dd-opt');
      if (!btn || btn.classList.contains('is-disabled')) return;
      const idx = Number(btn.dataset.comboIdx);
      if (Number.isInteger(idx) && idx !== ddState.comboActiveIdx) {
        setComboActive(idx, false);
      }
    });

    return pop;
  }

  function readDatalistOptions(inp) {
    const listId = upgradeDatalistInput(inp);
    if (!listId) return [];
    const dl = document.getElementById(listId);
    if (!dl) return [];
    const seen = new Set();
    const opts = [];
    dl.querySelectorAll('option').forEach((opt, idx) => {
      const value = String(opt.value || '').trim();
      if (!value || seen.has(value)) return;
      seen.add(value);
      const rawLabel = String(opt.getAttribute('label') || opt.textContent || '').trim();
      const subLabel = rawLabel && rawLabel !== value ? rawLabel : '';
      opts.push({
        value,
        subLabel,
        disabled: Boolean(opt.disabled),
        order: idx,
      });
    });
    return opts;
  }

  function setComboActive(idx, scrollIntoView) {
    const items = ddState.comboItems;
    if (!items.length) {
      ddState.comboActiveIdx = -1;
      return;
    }
    const clamped = ((idx % items.length) + items.length) % items.length;
    if (ddState.comboActiveIdx >= 0 && items[ddState.comboActiveIdx]?.el) {
      items[ddState.comboActiveIdx].el.classList.remove('is-active');
    }
    ddState.comboActiveIdx = clamped;
    const cur = items[clamped];
    if (cur?.el) {
      cur.el.classList.add('is-active');
      if (scrollIntoView) cur.el.scrollIntoView({ block: 'nearest' });
    }
  }

  function moveComboActive(delta) {
    if (!ddState.comboItems.length) return;
    if (ddState.comboActiveIdx < 0) {
      setComboActive(delta > 0 ? 0 : ddState.comboItems.length - 1, true);
    } else {
      setComboActive(ddState.comboActiveIdx + delta, true);
    }
  }

  function openComboPop(inp, filterActive) {
    if (!inp || inp.tagName !== 'INPUT' || inp.disabled || inp.readOnly) return;
    const listId = upgradeDatalistInput(inp);
    if (!listId || !isElementVisible(inp)) return;

    const allOpts = readDatalistOptions(inp);
    if (!allOpts.length) {
      closeComboPop(false);
      return;
    }

    closeSelectPop(false);
    if (ddState.comboEl && ddState.comboEl !== inp) {
      ddState.comboEl.classList.remove('is-w-pop-open');
      ddState.comboEl.setAttribute('aria-expanded', 'false');
    }

    const curVal = String(inp.value || '').trim();
    const curLower = curVal.toLowerCase();
    const exactMatch = curVal !== '' && allOpts.some(o => o.value.toLowerCase() === curLower);

    let matched = allOpts;
    if (filterActive && curVal && !exactMatch) {
      matched = allOpts
        .map(o => ({
          ...o,
          score: Math.max(ddFuzzyScore(curVal, o.value), o.subLabel ? ddFuzzyScore(curVal, o.subLabel) : 0),
        }))
        .filter(o => o.score > 0)
        .sort((a, b) => (b.score - a.score) || (a.order - b.order));
    } else if (filterActive && curVal && exactMatch) {
      // Exact match while typing: still filter to matching options (includes exact match + any longer variants)
      matched = allOpts
        .map(o => ({
          ...o,
          score: Math.max(ddFuzzyScore(curVal, o.value), o.subLabel ? ddFuzzyScore(curVal, o.subLabel) : 0),
        }))
        .filter(o => o.score > 0)
        .sort((a, b) => (b.score - a.score) || (a.order - b.order));
    }

    if (!matched.length) {
      closeComboPop(false);
      return;
    }

    const pop = ensureComboPop();
    const listEl = ddState.comboListEl;
    ddState.comboEl = inp;
    ddState.comboFilterActive = Boolean(filterActive);

    inp.classList.add('is-w-pop-open');
    inp.setAttribute('aria-expanded', 'true');

    const isMono = inp.id === 'wPfModel' || /mono|consolas|courier/i.test(getComputedStyle(inp).fontFamily || '');
    pop.classList.toggle('is-mono', isMono);

    const enabledEntries = [];
    const htmlParts = matched.map(o => {
      const selected = curLower !== '' && o.value.toLowerCase() === curLower;
      const entryIdx = enabledEntries.length;
      if (!o.disabled) enabledEntries.push({ value: o.value, selected, el: null });
      const titleText = o.subLabel ? `${o.value} — ${o.subLabel}` : o.value;
      return (
        `<button type="button" class="w-dd-opt${selected ? ' is-selected' : ''}${o.disabled ? ' is-disabled' : ''}" role="option" aria-selected="${selected ? 'true' : 'false'}" aria-disabled="${o.disabled ? 'true' : 'false'}" data-combo-idx="${o.disabled ? -1 : entryIdx}" title="${esc(titleText)}">` +
          `<span class="w-dd-opt-lbl">${esc(o.value)}</span>` +
          `${o.subLabel ? `<span class="w-dd-opt-sub">${esc(o.subLabel)}</span>` : ''}` +
          `${selected ? DD_CHECK_SVG : ''}` +
        `</button>`
      );
    });

    listEl.innerHTML = htmlParts.join('');
    listEl.querySelectorAll('.w-dd-opt[data-combo-idx]').forEach(btn => {
      const ci = Number(btn.dataset.comboIdx);
      if (ci >= 0 && enabledEntries[ci]) enabledEntries[ci].el = btn;
    });
    ddState.comboItems = enabledEntries;
    ddState.comboActiveIdx = -1;

    const selIdx = enabledEntries.findIndex(it => it.selected);
    if (selIdx >= 0) setComboActive(selIdx, false);
    else if (filterActive && curVal && enabledEntries.length > 0) setComboActive(0, false);

    if (!positionDropdownPortal(pop, listEl, inp, 220, false, false)) {
      closeComboPop(false);
      return;
    }

    if (ddState.comboActiveIdx >= 0 && ddState.comboItems[ddState.comboActiveIdx]?.el) {
      ddState.comboItems[ddState.comboActiveIdx].el.scrollIntoView({ block: 'nearest' });
    }
  }

  function closeComboPop(restoreFocus) {
    const inp = ddState.comboEl;
    if (ddState.comboPop) {
      ddState.comboPop.hidden = true;
      ddState.comboPop.classList.remove('is-above');
    }
    if (inp) {
      inp.classList.remove('is-w-pop-open');
      inp.setAttribute('aria-expanded', 'false');
    }
    ddState.comboEl = null;
    ddState.comboItems = [];
    ddState.comboActiveIdx = -1;
    ddState.comboFilterActive = false;
    if (restoreFocus && inp && inp.isConnected && !inp.disabled) {
      ddState.comboSuppressFocusOpen = true;
      inp.focus({ preventScroll: true });
      setTimeout(() => { ddState.comboSuppressFocusOpen = false; }, 0);
    }
  }

  function commitComboOption(val) {
    const inp = ddState.comboEl;
    if (!inp) return;
    inp.value = val;
    closeComboPop(false);
    inp.dispatchEvent(new Event('input', { bubbles: true }));
    inp.dispatchEvent(new Event('change', { bubbles: true }));
    if (inp.isConnected && !inp.disabled) {
      ddState.comboSuppressFocusOpen = true;
      inp.focus({ preventScroll: true });
      try { inp.setSelectionRange(val.length, val.length); } catch {}
      setTimeout(() => { ddState.comboSuppressFocusOpen = false; }, 0);
    }
  }

  function closeCustomDropdowns(opts) {
    const restore = Boolean(opts?.restoreFocus);
    if (ddState.selectPop && !ddState.selectPop.hidden) closeSelectPop(restore);
    if (ddState.comboPop && !ddState.comboPop.hidden) closeComboPop(restore);
  }

  // Upgrade any existing <input list="..."> on boot so native datalist popup/caret never appears
  upgradeDatalistInputs(document);

  // Capture-phase mousedown: intercept <select>, handle <input list>, and close on outside clicks
  document.addEventListener('mousedown', e => {
    const target = e.target;
    if (!target || target.nodeType !== 1) {
      closeCustomDropdowns();
      return;
    }

    // Clicking inside #wSelectPop or #wComboPop stays open
    if (ddState.selectPop && !ddState.selectPop.hidden && ddState.selectPop.contains(target)) {
      return;
    }
    if (ddState.comboPop && !ddState.comboPop.hidden && ddState.comboPop.contains(target)) {
      return;
    }

    // Intercept <select> triggers
    const sel = target.closest('select');
    if (sel && !sel.disabled && !sel.multiple && !(sel.size > 1) && isElementVisible(sel)) {
      if (e.button === 0) {
        e.preventDefault();
        if (ddState.selectEl === sel && ddState.selectPop && !ddState.selectPop.hidden) {
          closeSelectPop(true);
        } else {
          openSelectPop(sel);
        }
      }
      return;
    }

    // Intercept <input list="..."> / <input data-w-list="..."> triggers
    const comboInp = target.closest('input[list], input[data-w-list]');
    if (comboInp && !comboInp.disabled && !comboInp.readOnly && isElementVisible(comboInp)) {
      upgradeDatalistInput(comboInp);
      if (e.button === 0) {
        const isAlreadyOpen = ddState.comboEl === comboInp && ddState.comboPop && !ddState.comboPop.hidden;
        if (isAlreadyOpen) {
          const rect = comboInp.getBoundingClientRect();
          if (rect.right - e.clientX <= 26) {
            e.preventDefault();
            closeComboPop(false);
          }
        } else {
          openComboPop(comboInp, false);
        }
      }
      return;
    }

    // Outside click closes whichever custom portal is open
    closeCustomDropdowns();
  }, true);

  window.addEventListener('mouseup', () => {
    if (ddState.comboPointerDownInside) {
      setTimeout(() => { ddState.comboPointerDownInside = false; }, 0);
    }
  });

  // Focusin / focusout / input for <input list="..."> comboboxes
  document.addEventListener('focusin', e => {
    const target = e.target;
    if (!target || target.tagName !== 'INPUT') return;
    if (!target.hasAttribute('list') && !target.hasAttribute('data-w-list')) return;
    upgradeDatalistInput(target);
    if (ddState.comboSuppressFocusOpen) return;
    if (ddState.comboEl === target && ddState.comboPop && !ddState.comboPop.hidden) return;
    openComboPop(target, false);
  });

  document.addEventListener('focusout', e => {
    if (!ddState.comboEl || e.target !== ddState.comboEl) return;
    if (ddState.comboPointerDownInside) return;
    const next = e.relatedTarget;
    if (next && ddState.comboPop && ddState.comboPop.contains(next)) return;
    closeComboPop(false);
  });

  document.addEventListener('input', e => {
    const target = e.target;
    if (!target || target.tagName !== 'INPUT') return;
    if (!target.hasAttribute('list') && !target.hasAttribute('data-w-list')) return;
    upgradeDatalistInput(target);
    if (document.activeElement !== target) return;
    openComboPop(target, true);
  });

  // Capture-phase keydown: guarantees Escape ONLY closes dropdown and never closes #wDispatchPreflight
  document.addEventListener('keydown', e => {
    if (isWidgetImeBlocked(e)) return;

    // 1) Active #wSelectPop keyboard navigation
    if (ddState.selectPop && !ddState.selectPop.hidden) {
      const inSearch = document.activeElement === ddState.selectSearchEl;
      if (e.key === 'Escape') {
        e.preventDefault();
        e.stopPropagation();
        e.stopImmediatePropagation();
        closeSelectPop(true);
        return;
      }
      if (e.key === 'ArrowDown') {
        e.preventDefault();
        e.stopPropagation();
        moveSelectActive(1);
        return;
      }
      if (e.key === 'ArrowUp') {
        e.preventDefault();
        e.stopPropagation();
        moveSelectActive(-1);
        return;
      }
      if (!inSearch && e.key === 'Home') {
        e.preventDefault();
        e.stopPropagation();
        setSelectActive(0, true);
        return;
      }
      if (!inSearch && e.key === 'End') {
        e.preventDefault();
        e.stopPropagation();
        setSelectActive(ddState.selectItems.length - 1, true);
        return;
      }
      if (!e.ctrlKey && !e.metaKey && !e.altKey && (e.key === 'Enter' || (!inSearch && e.key === ' '))) {
        e.preventDefault();
        e.stopPropagation();
        const active = ddState.selectItems[ddState.selectActiveIdx];
        if (active) commitSelectOption(active.optIndex);
        else closeSelectPop(true);
        return;
      }
      if (e.key === 'Tab') {
        closeSelectPop(inSearch);
        return;
      }
      return;
    }

    // 2) Active #wComboPop keyboard navigation
    if (ddState.comboPop && !ddState.comboPop.hidden) {
      if (e.key === 'Escape') {
        e.preventDefault();
        e.stopPropagation();
        e.stopImmediatePropagation();
        closeComboPop(false);
        return;
      }
      if (e.key === 'ArrowDown') {
        e.preventDefault();
        e.stopPropagation();
        moveComboActive(1);
        return;
      }
      if (e.key === 'ArrowUp') {
        e.preventDefault();
        e.stopPropagation();
        moveComboActive(-1);
        return;
      }
      if (!e.ctrlKey && !e.metaKey && !e.altKey && e.key === 'Enter') {
        const active = ddState.comboItems[ddState.comboActiveIdx];
        if (active) {
          e.preventDefault();
          e.stopPropagation();
          commitComboOption(active.value);
        } else {
          closeComboPop(false);
        }
        return;
      }
      if (e.key === 'Tab') {
        closeComboPop(false);
        return;
      }
      return;
    }

    // 3) Closed <select> keyboard open trigger (Space / Enter / ArrowDown / ArrowUp)
    const target = e.target;
    if (target && target.tagName === 'SELECT' && !target.disabled && !target.multiple && !(target.size > 1) && isElementVisible(target)) {
      if (!e.ctrlKey && !e.metaKey && (e.key === ' ' || e.key === 'Enter' || e.key === 'ArrowDown' || e.key === 'ArrowUp')) {
        if (!e.altKey || e.key === 'ArrowDown' || e.key === 'ArrowUp') {
          e.preventDefault();
          e.stopPropagation();
          openSelectPop(target);
        }
      }
      return;
    }

    // 4) Closed <input list="..."> / <input data-w-list="..."> ArrowDown / ArrowUp open trigger
    if (target && target.tagName === 'INPUT' && (target.hasAttribute('list') || target.hasAttribute('data-w-list')) && !target.disabled && !target.readOnly) {
      upgradeDatalistInput(target);
      if (!e.ctrlKey && !e.metaKey && (e.key === 'ArrowDown' || e.key === 'ArrowUp')) {
        e.preventDefault();
        e.stopPropagation();
        openComboPop(target, false);
        if (ddState.comboItems.length && ddState.comboActiveIdx < 0) {
          setComboActive(e.key === 'ArrowDown' ? 0 : ddState.comboItems.length - 1, true);
        }
      }
    }
  }, true);

  window.addEventListener('resize', () => closeCustomDropdowns());
  document.addEventListener('scroll', e => {
    if (!isCustomDropdownOpen()) return;
    if (ddState.selectPop && !ddState.selectPop.hidden) {
      if (e.target && (e.target === ddState.selectPop || ddState.selectPop.contains(e.target))) return;
      if (!positionDropdownPortal(ddState.selectPop, ddState.selectListEl, ddState.selectEl, 220, ddState.selectHasSearch, false)) {
        closeSelectPop(false);
      }
    }
    if (ddState.comboPop && !ddState.comboPop.hidden) {
      if (e.target && (e.target === ddState.comboPop || ddState.comboPop.contains(e.target))) return;
      if (!positionDropdownPortal(ddState.comboPop, ddState.comboListEl, ddState.comboEl, 220, false, false)) {
        closeComboPop(false);
      }
    }
  }, true);

  document.addEventListener('pointerdown', e => {
    const insidePopover = e.target.closest('.w-popover');
    const insideTrigger = e.target.closest('#wViewBtn, #wMoreBtn, #wCalMonthBtn, #wQuickDatePickBtn, #wQuickStartPickBtn, #wDetailDatePickBtn, #wDetailStartPickBtn, #wPfSchedCustom');
    if (!insidePopover && !insideTrigger) closePopovers();
  }, true);

  window.addEventListener('blur', () => {
    closePopovers();
    closeCustomDropdowns();
  });

  document.addEventListener('keydown', e => {
    if (isWidgetImeBlocked(e)) return;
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
      if (state.calDragging && state.cancelCalDrag?.()) {
        e.preventDefault();
        return;
      }
      if (isCustomDropdownOpen()) {
        closeCustomDropdowns({ restoreFocus: Boolean(ddState.selectPop && !ddState.selectPop.hidden) });
        return;
      }
      if (!$('#wDatePopover').hidden || !$('#wYmPopover').hidden || !$('#wViewMenu').hidden || !$('#wMoreMenu').hidden || !$('#wCtxMenu').hidden) {
        closePopovers();
        return;
      }
      if (IS_DISPATCH_WINDOW) {
        if ($('#wPfSlashMenu') && !$('#wPfSlashMenu').hidden) { closePfSlashMenu(); return; }
        if ($('#wPfSchedMenu') && !$('#wPfSchedMenu').hidden) { $('#wPfSchedMenu').hidden = true; return; }
        if ($('#wPfAddTplRow') && !$('#wPfAddTplRow').hidden) { $('#wPfAddTplRow').hidden = true; return; }
        if ($('#wPfTextAttachRow') && !$('#wPfTextAttachRow').hidden) { $('#wPfTextAttachRow').hidden = true; return; }
        callBackend('closeDesktopWidgetDispatch', { seq: 0 }).catch(() => {});
        return;
      }
      if (IS_CREATE_WINDOW) {
        closeCreateModal(false);
        return;
      }
      if (state.selectedTaskIds.size > 0 && !IS_DETAIL_WINDOW) {
        clearMultiSelection();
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
    if (!IS_DETAIL_WINDOW && !IS_CREATE_WINDOW && !IS_DISPATCH_WINDOW && (e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'n') {
      e.preventDefault();
      openCreateModal(normalizeMode(state.config.mode) === 'calendar' ? state.calSelectedYMD : '');
    }
    if (!IS_DETAIL_WINDOW && !IS_CREATE_WINDOW && !IS_DISPATCH_WINDOW && (e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'f') {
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
      const colorChanged = Boolean(payload.colorMode && payload.colorMode !== state.colorMode);
      if (payload.colorMode) state.colorMode = payload.colorMode;
      if (state.configPatchInFlight > 0 && !IS_DETAIL_WINDOW && !IS_CREATE_WINDOW && !IS_LIGHTBOX_WINDOW && !IS_DISPATCH_WINDOW) {
        if (colorChanged) applyConfigUI();
        return;
      }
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
      if (!IS_DETAIL_WINDOW && !IS_CREATE_WINDOW && !IS_LIGHTBOX_WINDOW && !IS_DISPATCH_WINDOW && layoutChanged) {
        if (state.calDragging) state.pendingRefreshAfterDrag = true;
        else renderMainContent();
      }
      return;
    }
    if (event === 'widget:dispatch-open' && IS_DISPATCH_WINDOW) {
      const p = payload || {};
      if (p.fontSize) state.config.fontSize = normalizeFontSize(p.fontSize);
      if (p.themeMode) state.config.themeMode = normalizeThemeMode(p.themeMode);
      if (p.colorMode) state.colorMode = p.colorMode;
      if (p.opacity != null) state.config.opacity = Math.max(55, Math.min(100, Number(p.opacity) || 90));
      applyConfigUI();
      renderDispatchDock(p);
      return;
    }
    if (event === 'widget:dispatch-hover' && IS_DISPATCH_WINDOW) {
      applyDispatchDockHover(payload);
      return;
    }
    if (event === 'widget:dispatch-preflight' && IS_DISPATCH_WINDOW) {
      const p = payload || {};
      if (p.fontSize) state.config.fontSize = normalizeFontSize(p.fontSize);
      if (p.themeMode) state.config.themeMode = normalizeThemeMode(p.themeMode);
      if (p.colorMode) state.colorMode = p.colorMode;
      if (p.opacity != null) state.config.opacity = Math.max(55, Math.min(100, Number(p.opacity) || 90));
      applyConfigUI();
      openDispatchPreflightView(p);
      return;
    }
    if (event === 'widget:dispatch-result' && IS_DISPATCH_WINDOW) {
      const cursorGhost = $('#wDispatchCursorGhost');
      if (cursorGhost) cursorGhost.hidden = true;
      const inPreflight = Boolean(state.preflightState);
      const overlay = inPreflight ? $('#wPfResultOverlay') : $('#wDispatchResultOverlay');
      const txt = inPreflight ? $('#wPfResultText') : $('#wDispatchResultText');
      if (overlay && txt) {
        const cnt = Number(payload?.dispatched || 1);
        const skipped = Number(payload?.skipped || 0);
        const stName = String(payload?.stationName || payload?.stationId || 'AI 工位');
        const rHost = resolveWidgetHostName(payload?.remoteHostId, payload?.remoteHostName);
        const hostPrefix = rHost ? `「${rHost}」· ` : '';
        const skipTxt = skipped > 0 ? `（跳过 ${skipped} 项）` : '';
        if (payload?.scheduled) {
          txt.textContent = `✓ 已预约于 ${payload.scheduledAt || '指定时间'} 交给${hostPrefix}「${stName}」`;
        } else {
          txt.textContent = cnt > 1 ? `✓ 已批量派发 ${cnt} 项到${hostPrefix}「${stName}」${skipTxt}` : `✓ 已派发到${hostPrefix}「${stName}」${skipTxt}`;
        }
        overlay.hidden = false;
      }
      return;
    }
    if (event === 'widget:dispatch-closed' && IS_DISPATCH_WINDOW) {
      closeCustomDropdowns();
      closePfSlashMenu();
      if (state.preflightState?.stagedAttachments) revokeStagedPreviews(state.preflightState.stagedAttachments);
      state.resetPfDragDrop?.();
      state.dispatchState = { taskIds: [], titles: [], stations: [], mode: 'drag', hoveredStationId: '', busy: false };
      state.preflightState = null;
      state.preflightExpanded = false;
      syncPreflightMaxIcon();
      document.body.classList.remove('is-drag-overlay');
      if ($('#wDispatchResultOverlay')) $('#wDispatchResultOverlay').hidden = true;
      if ($('#wPfResultOverlay')) $('#wPfResultOverlay').hidden = true;
      if ($('#wDispatchCursorGhost')) $('#wDispatchCursorGhost').hidden = true;
      if ($('#wDispatchPreflight')) $('#wDispatchPreflight').hidden = true;
      if ($('#wPfAddTplRow')) $('#wPfAddTplRow').hidden = true;
      if ($('#wPfTextAttachRow')) $('#wPfTextAttachRow').hidden = true;
      if ($('#wPfSchedMenu')) $('#wPfSchedMenu').hidden = true;
      if ($('#wDispatchCard')) $('#wDispatchCard').hidden = false;
      if ($('#wDispatchGrid')) $('#wDispatchGrid').innerHTML = '';
      if ($('#wPfSingleHost')) $('#wPfSingleHost').innerHTML = '';
      if ($('#wPfTaskList')) $('#wPfTaskList').innerHTML = '';
      if ($('#wPfAttachList')) $('#wPfAttachList').innerHTML = '';
      if ($('#wPfTemplates')) $('#wPfTemplates').innerHTML = '';
      if ($('#wPfHostRow')) { $('#wPfHostRow').innerHTML = ''; $('#wPfHostRow').hidden = true; }
      if ($('#wPfRemoteStrip')) { $('#wPfRemoteStrip').textContent = ''; $('#wPfRemoteStrip').hidden = true; }
      if ($('#wPfStationPills')) $('#wPfStationPills').innerHTML = '';
      if ($('#wPfRepo')) { $('#wPfRepo').innerHTML = ''; delete $('#wPfRepo').dataset.repoScope; }
      if ($('#wPfModelList')) $('#wPfModelList').innerHTML = '';
      if ($('#wPfNote')) $('#wPfNote').value = '';
      if ($('#wPfTplText')) $('#wPfTplText').value = '';
      if ($('#wPfTextAttachBody')) $('#wPfTextAttachBody').value = '';
      return;
    }
    if (event === 'widget:dispatch-drag-ended' && !IS_DISPATCH_WINDOW && !IS_DETAIL_WINDOW && !IS_CREATE_WINDOW && !IS_LIGHTBOX_WINDOW) {
      if (typeof state.finishCalDragFromNative === 'function') {
        state.finishCalDragFromNative();
      }
      return;
    }
    if (event === 'widget:dispatch-done' && !IS_DISPATCH_WINDOW && !IS_DETAIL_WINDOW && !IS_CREATE_WINDOW && !IS_LIGHTBOX_WINDOW) {
      if (typeof state.finishCalDragFromNative === 'function') {
        state.finishCalDragFromNative();
      }
      const p = payload || {};
      if (p.dropped && Number(p.dispatched || 0) > 0) {
        const stLabel = p.stationName || p.stationId || 'AI 工位';
        const rHost = resolveWidgetHostName(p.remoteHostId, p.remoteHostName);
        const hostPrefix = rHost ? `「${rHost}」· ` : '';
        const skippedNote = Number(p.skipped || 0) > 0 ? `（跳过 ${p.skipped} 项）` : '';
        if (p.scheduled) {
          showToast(`已预约于 ${p.scheduledAt || '指定时间'} 启动${hostPrefix}「${stLabel}」`);
        } else {
          showToast(Number(p.dispatched) > 1
            ? `已批量派发 ${p.dispatched} 项到${hostPrefix}「${stLabel}」${skippedNote}`
            : `已派发到${hostPrefix}「${stLabel}」${skippedNote}`);
        }
        clearMultiSelection();
        refreshState(false);
      } else if (p.dropped && p.error) {
        showToast(`派发失败：${p.error}`);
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
      openCreateModal(String(p.presetDue || ''), String(p.presetStart || ''), {
        presetTitle: String(p.presetTitle || ''),
        presetAttachments: Array.isArray(p.presetAttachments) ? p.presetAttachments : [],
      });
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
        state.detailReqSeq += 1;
        clearTimeout(state.refreshTimer);
        state.refreshTimer = null;
        closePopovers();
        closeCustomDropdowns();
        state.selectedTaskId = '';
        state.detailTask = null;
        state.detailLoading = false;
        state.detailRenderDeferred = false;
        state.detailTargetHostId = '';
        state.detailEditingDesc = false;
        state.detailEditPreview = false;
        state.detailDraftDesc = '';
        state.detailHiddenAnchors = '';
        state.lastDetailRenderKey = '';
        state.lastDetailSig = '';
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
    if (event === 'sync:status') {
      if (payload && typeof payload === 'object') {
        state.syncStatus = payload;
        if (payload.hostId) state.selfHostId = String(payload.hostId).trim();
        if (payload.hostName) state.selfHostName = String(payload.hostName).trim();
        if (Array.isArray(payload.peers)) state.peers = payload.peers;
      }
      if (IS_DETAIL_WINDOW) {
        if (state.selectedTaskId && state.detailTask && !isCustomDropdownOpen()) {
          renderDetailPane();
        }
      } else if (IS_DISPATCH_WINDOW) {
        if (state.preflightState && payload && typeof payload === 'object') {
          if (Array.isArray(payload.peers)) state.preflightState.peers = payload.peers;
          if (payload.hostId) state.preflightState.selfHostId = String(payload.hostId).trim();
          if (payload.hostName) state.preflightState.selfHostName = String(payload.hostName).trim();
          const ae = document.activeElement;
          const isEditingPf = isCustomDropdownOpen() || Boolean(ae && (ae.tagName === 'INPUT' || ae.tagName === 'TEXTAREA' || ae.tagName === 'SELECT'));
          if (!isEditingPf) renderDispatchPreflight();
        }
      } else if (!IS_CREATE_WINDOW && !IS_LIGHTBOX_WINDOW) {
        if (!state.calDragging) {
          renderMainContent();
        } else {
          state.pendingRefreshAfterDrag = true;
        }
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
  if (!IS_LIGHTBOX_WINDOW && !IS_DISPATCH_WINDOW) {
    refreshState(false);
  }
})();
