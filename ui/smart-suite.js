(() => {
  'use strict';

  const C = () => window.StarHelmCore || null;
  const $ = (sel, root = document) => (C()?.$ && root === document ? C().$(sel) : root.querySelector(sel));
  const $$ = (sel, root = document) => (C()?.$$ && root === document ? C().$$(sel) : [...root.querySelectorAll(sel)]);
  const esc = s => {
    if (C()?.esc) return C().esc(s);
    return String(s ?? '').replace(/[&<>"']/g, m => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[m]));
  };
  const toast = (msg, opts) => { if (C()?.toast) C().toast(msg, opts); };
  const callBackend = (action, payload) => {
    const core = C();
    if (!core?.callBackend) return Promise.reject(new Error('StarHelmCore 未就绪'));
    return core.callBackend(action, payload);
  };
  const applyLeanRes = (res, opts) => {
    if (!res) return false;
    const core = C();
    if (typeof core?.applyLeanOrSnapshot === 'function') return core.applyLeanOrSnapshot(res, opts);
    if (res.snapshot && typeof core?.setSnapshot === 'function') { core.setSnapshot(res.snapshot); return true; }
    if (Array.isArray(res.tasks) && typeof core?.setSnapshot === 'function') { core.setSnapshot(res); return true; }
    if (res.task && typeof core?.applyTaskDelta === 'function') return core.applyTaskDelta(res.task, res.stateVersion, opts);
    return false;
  };
  const errMsg = err => (C()?.humanizeErrorText ? C().humanizeErrorText(err) : String(err?.message || err || '未知错误'));
  const getTasks = () => (C()?.ui?.snap?.tasks || []);
  const getTaskById = id => (C()?.ui?.taskByIdMap instanceof Map ? C().ui.taskByIdMap.get(id) : null) || getTasks().find(t => t.id === id) || null;
  const getTaskFileCount = t => (Array.isArray(t?.files) && t.files.length) ? t.files.length : (Number(t?.fileCount) || 0);
  const openModal = el => { if (!el) return; if (C()?.openModalLayer) C().openModalLayer(el); else el.classList.add('open'); };
  const closeModal = el => { if (!el) return; if (C()?.closeModalLayer) C().closeModalLayer(el); else el.classList.remove('open'); };
  function closeSmartModal(idOrEl) {
    const id = typeof idOrEl === 'string' ? idOrEl : (idOrEl?.id || '');
    const el = typeof idOrEl === 'string' ? $('#' + id) : idOrEl;
    if (id === 'taskSplitModal') {
      closeTaskSplitModal();
      return;
    }
    if (id === 'splitMembersModal') {
      closeSplitMembersModal();
      renderTaskSplitModal();
      return;
    }
    if (id === 'splitHandoffModal') {
      closeSplitHandoffModal();
      return;
    }
    if (id === 'quickCaptureModal') {
      S.qcSeq++;
      S.qcParsing = false;
    } else if (id === 'cmdModal') {
      clearTimeout(S.cmdTimer);
      S.cmdTimer = 0;
      S.cmdSeq++;
      S.cmdLoading = false;
    } else if (id === 'reviewWorkbenchModal') {
      S.wbModalTaskId = '';
      stopWorkbenchLiveTicker();
    }
    closeModal(el || (id ? $('#' + id) : null));
  }
  const safeHttpUrl = url => {
    const s = String(url || '').trim();
    return /^https?:\/\//i.test(s) ? s : '';
  };
  const mdBlock = (text, taskId = '') => {
    const s = String(text ?? '');
    if (!s) return '';
    return C()?.renderMarkdown ? C().renderMarkdown(s, taskId) : esc(s);
  };
  const mdInline = (text, taskId = '', opts) => {
    const s = String(text ?? '');
    if (!s) return '';
    return C()?.renderMdInline ? C().renderMdInline(s, taskId, opts) : esc(s);
  };
  const mdPlain = text => {
    const s = String(text ?? '');
    if (!s) return '';
    return C()?.stripMdPlain ? C().stripMdPlain(s) : s;
  };
  const localLocks = new Set();
  const SM_ICONS = {
    bell:      '<svg class="sm-ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M18 8A6 6 0 0 0 6 8c0 7-3 9-3 9h18s-3-2-3-9"/><path d="M13.73 21a2 2 0 0 1-3.46 0"/></svg>',
    zap:       '<svg class="sm-ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polygon points="13 2 3 14 12 14 11 22 21 10 12 10 13 2"/></svg>',
    clock:     '<svg class="sm-ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="9"/><polyline points="12 7 12 12 15 14"/></svg>',
    edit:      '<svg class="sm-ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 20h9"/><path d="M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4Z"/></svg>',
    link:      '<svg class="sm-ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M10 13a5 5 0 0 0 7.54.54l3-3a5 5 0 0 0-7.07-7.07l-1.72 1.71"/><path d="M14 11a5 5 0 0 0-7.54-.54l-3 3a5 5 0 0 0 7.07 7.07l1.71-1.71"/></svg>',
    clean:     '<svg class="sm-ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M3 6h18"/><path d="M8 6V4a2 2 0 0 1 2-2h4a2 2 0 0 1 2 2v2"/><path d="M19 6l-1 14a2 2 0 0 1-2 2H8a2 2 0 0 1-2-2L5 6"/></svg>',
    msg:       '<svg class="sm-ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z"/></svg>',
    search:    '<svg class="sm-ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="11" cy="11" r="7"/><line x1="21" y1="21" x2="16.65" y2="16.65"/></svg>',
    warn:      '<svg class="sm-ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m21.73 18-8-14a2 2 0 0 0-3.48 0l-8 14A2 2 0 0 0 4 21h16a2 2 0 0 0 1.73-3Z"/><line x1="12" y1="9" x2="12" y2="13"/><line x1="12" y1="17" x2="12.01" y2="17"/></svg>',
    shield:    '<svg class="sm-ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z"/></svg>',
    book:      '<svg class="sm-ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M4 19.5A2.5 2.5 0 0 1 6.5 17H20"/><path d="M6.5 2H20v20H6.5A2.5 2.5 0 0 1 4 19.5v-15A2.5 2.5 0 0 1 6.5 2z"/></svg>',
    pipeline:  '<svg class="sm-ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><line x1="6" y1="3" x2="6" y2="15"/><circle cx="18" cy="6" r="3"/><circle cx="6" cy="18" r="3"/><path d="M18 9a9 9 0 0 1-9 9"/></svg>',
    wrench:    '<svg class="sm-ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M14.7 6.3a1 1 0 0 0 0 1.4l1.6 1.6a1 1 0 0 0 1.4 0l3.77-3.77a6 6 0 0 1-7.94 7.94l-6.91 6.91a2.12 2.12 0 0 1-3-3l6.91-6.91a6 6 0 0 1 7.94-7.94l-3.76 3.76z"/></svg>',
    checklist: '<svg class="sm-ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z"/><polyline points="14 2 14 8 20 8"/><path d="m9 15 2 2 4-4"/></svg>',
    diff:      '<svg class="sm-ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3" y="3" width="18" height="18" rx="2"/><line x1="9" y1="9" x2="15" y2="9"/><line x1="12" y1="6" x2="12" y2="12"/><line x1="9" y1="16" x2="15" y2="16"/></svg>',
    radar:     '<svg class="sm-ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polyline points="22 12 18 12 15 21 9 3 6 12 2 12"/></svg>',
    chart:     '<svg class="sm-ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><line x1="18" y1="20" x2="18" y2="10"/><line x1="12" y1="20" x2="12" y2="4"/><line x1="6" y1="20" x2="6" y2="14"/></svg>',
    lock:      '<svg class="sm-ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3" y="11" width="18" height="11" rx="2"/><path d="M7 11V7a5 5 0 0 1 10 0v4"/></svg>',
    spark:     '<svg class="sm-ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m12 3-1.9 5.8a2 2 0 0 1-1.3 1.3L3 12l5.8 1.9a2 2 0 0 1 1.3 1.3L12 21l1.9-5.8a2 2 0 0 1 1.3-1.3L21 12l-5.8-1.9a2 2 0 0 1-1.3-1.3Z"/></svg>',
    undo:      '<svg class="sm-ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M3 7v6h6"/><path d="M21 17a9 9 0 0 0-9-9 9 9 0 0 0-6 2.3L3 13"/></svg>',
    refresh:   '<svg class="sm-ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M21 12a9 9 0 1 1-2.64-6.36"/><polyline points="21 3 21 9 15 9"/></svg>',
    check:     '<svg class="sm-ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polyline points="20 6 9 17 4 12"/></svg>',
    close:     '<svg class="sm-ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M18 6 6 18M6 6l12 12"/></svg>',
  };
  function beginBtnLoad(btn, opts) {
    if (C()?.beginButtonLoading) return C().beginButtonLoading(btn, opts);
    if (!btn) return () => {};
    const label = typeof opts === 'string' ? opts : (opts?.label || '');
    const prevHTML = btn.innerHTML;
    btn.disabled = true;
    btn.classList.add('is-loading');
    if (label) btn.innerHTML = `<span class="btn-spin" aria-hidden="true"></span><span>${esc(label)}</span>`;
    return () => {
      if (!btn.isConnected) return;
      btn.disabled = false;
      btn.classList.remove('is-loading');
      btn.innerHTML = prevHTML;
    };
  }
  async function runGuarded(key, btn, fn, loadingLabel) {
    if (C()?.runGuardedAction) return C().runGuardedAction(key, btn, fn, loadingLabel);
    if (localLocks.has(key)) return;
    localLocks.add(key);
    const stopLoading = beginBtnLoad(btn, loadingLabel ? { label: loadingLabel, delayMs: 0 } : { delayMs: 120 });
    try { return await fn(); }
    finally {
      localLocks.delete(key);
      stopLoading();
    }
  }

  let _smLastCompEndAt = 0;
  let _smImeComposing = false;

  const S = {
    initialized: false,
    actTab: (() => { try { const v = localStorage.getItem('starhelm_pref_act_tab'); return ['all', 'checkpoint', 'source', 'automation', 'dismissed'].includes(v) ? v : 'all'; } catch { return 'all'; } })(),
    actOpen: false,
    actSelected: new Set(),
    actExpanded: new Set(),
    actDelAllArmedUntil: 0,
    actDelAllArmTimer: null,
    actResizedAt: 0,

    cmdTab: 'all',
    cmdQuery: '',
    cmdHits: [],
    cmdLoading: false,
    cmdSeq: 0,
    cmdTimer: null,
    cmdActiveIdx: 0,
    cmdItems: [],

    qcAttachments: [],
    wbModalTaskId: '',
    qcParsing: false,
    qcSeq: 0,

    swimSearch: '',
    swimSource: (() => { try { const v = localStorage.getItem('starhelm_pref_swim_src'); return ['all', 'yunxiao', 'dida365', 'dingtalk', 'local'].includes(v) ? v : 'all'; } catch { return 'all'; } })(),
    swimDragId: '',
    swimDeferredRender: false,

    relTab: (() => { try { return localStorage.getItem('starhelm_pref_rel_tab') === 'released' ? 'released' : 'pending'; } catch { return 'pending'; } })(),
    relView: (() => {
      try {
        const v = localStorage.getItem('starhelm_pref_rel_view');
        return ['repo', 'version', 'list', 'branch', 'category'].includes(v) ? v : 'repo';
      } catch { return 'repo'; }
    })(),
    relSearch: '',
    relBatch: 'all',
    relFilter: 'all',
    relExpanded: new Set(),
    relCollapsedGroups: new Set(),
    relSelected: new Set(),
    relData: null,
    relLoading: false,
    relRefreshingGit: false,
    relSeq: 0,
    relGitSeq: 0,
    relGitInFlight: 0,
    relInFlight: 0,
    relSnapshotDirtyDuringGit: false,
    relAnalysis: null,
    relAnalysisTab: 'tech',
    relEditTaskId: '',
    relAiEngine: (() => {
      try { return localStorage.getItem('starhelm_pref_rel_ai_engine') || 'auto'; } catch { return 'auto'; }
    })(),
    relForceAi: (() => {
      try {
        const v = localStorage.getItem('starhelm_pref_rel_force_ai');
        return v === null ? true : v === '1';
      } catch { return true; }
    })(),
    relExtractTargetId: '',
    relCollabData: null,
    relCollabLoading: false,
    relCollabOpen: false,
    relCollabColleagueOnly: true,
    relCollabIncludeAllRepos: true,
    relCollabDismissed: (() => {
      try {
        const raw = JSON.parse(localStorage.getItem('starhelm_rel_collab_dismissed') || '[]');
        return new Set(Array.isArray(raw) ? raw : []);
      } catch { return new Set(); }
    })(),
    relMarkIds: [],
    relRenderSig: '',
    relSnapSig: '',
    relReloadTimer: 0,

    pfCache: Object.create(null),
    pfSeq: 0,
    pfTaskId: '',
    pfRepoPath: '',
    pfLoading: false,
    pfState: {
      dependsOnTaskId: '',
      autoDispatchOnDep: true,
      autoCrossReview: false,
      referenceTaskIds: [],
      useWorktree: false,
    },

    inboxPfByTask: Object.create(null),
    inboxPfLoading: Object.create(null),
    depPickerTaskId: '',

    splitTaskId: '',
    splitMode: 'requirement',
    splitProposal: null,
    splitItems: [],
    splitLoading: false,
    splitPreparing: false,
    splitSeq: 0,
    splitExtraPrompt: '',
    splitLockedRoles: [],
    splitInspectCode: true,
    splitCodeInspectMode: '',
    splitRepoPath: '',
    splitRepoPaths: [],
    splitRepoPickerOpen: false,
    splitRepoSearch: '',
    splitStation: '',
    splitSubAgent: '',
    splitModel: '',
    splitEffort: '',
    splitHistory: [],
    splitFiles: [],
    splitRemovedFilePaths: [],
    splitRulesOpen: false,
    splitRolesManageOpen: false,
    splitRoleTonePopIdx: -1,
    splitMembersOpen: false,
    splitMembersSearch: '',
    splitMembersRoleFilter: 'all',
    splitMembersIncompleteIdx: -1,
    splitMembersRolesOpenIdx: -1,
    splitRefineChipsOpen: false,
    splitAdvConfigOpen: false,
    splitWbCompactOrigOpen: false,
    splitHandoffOpen: false,
    splitHandoffCloseAfter: false,
    splitHandoffAssigneeId: '',
    splitHandoffAssigneeName: '',
    splitClarifySyncOpen: false,
    splitClarifySyncTarget: 'yunxiao',
    splitClarifySyncMode: 'ask',
    splitClarifySyncDraft: '',
    splitClarifySyncSending: false,
    splitClarifySyncSelectedIds: null,
    splitClarifyCollapsed: false,
    splitClarifyAskPrompt: '',
    splitClarifyAskTargets: [],
    splitClarifyAskOpen: false,
    splitClarifyDismissedOpen: false,
    _splitClarifyResetArmedTaskId: '',
    _splitClarifyResetArmTimer: 0,
    splitHandoffSearch: '',
    splitHandoffNote: '',
    splitHandoffSourceMode: false,
    splitHandoffSourceKeys: [],
    splitPendingRemoteRefresh: false,
    splitProjectRuleKey: '',
    splitProjectRulesDraft: '',
    splitYunxiaoProjectId: '',
    splitDefaultSprintId: '',
    splitMergedTaskIds: [],
    splitDrafts: Object.create(null),
    splitRefreshing: Object.create(null),
    splitJobsById: Object.create(null),
    splitFullJobsById: Object.create(null),
    splitWbTab: 'unsplit', // 'unsplit' | 'queue' | 'done'
    splitWbSearch: '',
    splitWbProject: 'all',
    splitWbSelected: new Set(),
    splitWbShowOriginal: (() => { try { return localStorage.getItem('starhelm_pref_split_show_orig') !== '0'; } catch (_) { return true; } })(),
    splitWbLeftW: (() => { try { const n = Number(localStorage.getItem('starhelm_pref_swb_left_w') || 0); return n >= 220 && n <= 560 ? n : 0; } catch (_) { return 0; } })(),
    splitWbMidW: (() => { try { const n = Number(localStorage.getItem('starhelm_pref_swb_mid_w') || 0); return n >= 240 && n <= 820 ? n : 0; } catch (_) { return 0; } })(),
    splitWbCollapsedGroups: (() => {
      try {
        const raw = JSON.parse(localStorage.getItem('starhelm_pref_swb_collapsed') || '[]');
        return new Set(Array.isArray(raw) ? raw : []);
      } catch (_) { return new Set(); }
    })(),
    splitWbOrigTab: 'desc', // 'desc' | 'comments' | 'children'
    splitWbBatchInspectCode: true,
    splitWbBatchYxProjectId: '',
    splitTickTimer: 0,
    splitDraftSyncTimers: Object.create(null),
    splitJobsLoaded: false,
    splitDetailFetching: Object.create(null),
    _splitStartingIds: new Set(),

    cpAdviceCache: Object.create(null),
    cpAdviceLoading: Object.create(null),
    cpAdviceSeq: 0,

    termErrCursor: Object.create(null),

    checklistByTask: Object.create(null),
    checklistLoading: Object.create(null),
    devopsLoading: Object.create(null),
    filesLoading: Object.create(null),
    filesRefreshedAt: Object.create(null),
    devopsRefreshedAt: Object.create(null),
    wbLiveTimer: 0,
    crossReviewLoading: Object.create(null),
    crossReviewSelected: Object.create(null),
    workbenchCollapsed: Object.create(null),
    workbenchAutoProbed: Object.create(null),

    diffTaskId: '',
    diffFilePath: '',
    diffData: null,
    diffLoading: false,
    diffError: '',
    diffSeq: 0,
    diffOpenRowIdx: -1,
    diffTargetLine: 0,
    diffParsedText: '',
    diffParsedRows: [],

    rollbackTaskId: '',
    rollbackData: null,
    rollbackLoading: false,
    rollbackError: '',
    rollbackSeq: 0,

    batchCloseRows: Object.create(null),
    batchCloseOrder: [],

    radarData: null,
    radarDays: (() => { try { const n = Number(localStorage.getItem('starhelm_pref_radar_days')); return [7, 30, 90].includes(n) ? n : 30; } catch { return 30; } })(),
    radarFetchedAt: 0,
    radarUserPickedDays: (() => { try { return localStorage.getItem('starhelm_pref_radar_days') !== null; } catch { return false; } })(),
    radarLoading: false,
    radarError: '',
    radarSeq: 0,
    radarAddingLesson: false,

    wtCandidates: [],
    wtLoading: false,
    wtError: '',
    wtSeq: 0,
    wtOlderDays: (() => { try { const raw = localStorage.getItem('starhelm_pref_wt_days'); if (raw === null) return 7; const n = Number(raw); return [0, 3, 7, 14, 30].includes(n) ? n : 7; } catch { return 7; } })(),
    wtSelected: new Set(),

    autoTemplates: null,
    autoTemplatesLoading: false,
    autoTemplatesSeq: 0,

    obStep: 1,
    obRole: 'ops',
    obApplyTemplates: true,
    obCloudProto: 'openai',
    obCloudBase: '',
    obCloudKey: '',
    obCloudModel: '',
    obCloudTestRes: null,
    obCloudTesting: false,
    obSaving: false,
    obCanClose: false,
    obReturnOnSettingsClose: false,
  };

  /* ========================================================================
     Formatting & DOM Helpers
     ======================================================================== */

  function setBoundedCache(obj, key, val, cap = 30) {
    if (!obj || !key) return;
    if (Object.prototype.hasOwnProperty.call(obj, key)) {
      delete obj[key];
    }
    obj[key] = val;
    const keys = Object.keys(obj);
    while (keys.length > cap) {
      const oldest = keys.shift();
      if (oldest !== undefined) delete obj[oldest];
    }
  }

  function pruneTaskKeyedMaps(snap, threshold = 300) {
    const maps = [S.filesRefreshedAt, S.devopsRefreshedAt, S.workbenchAutoProbed, S.workbenchCollapsed];
    let needsPrune = false;
    for (let i = 0; i < maps.length; i++) {
      const m = maps[i];
      if (m && Object.keys(m).length > threshold) {
        needsPrune = true;
        break;
      }
    }
    if (!needsPrune) return;
    const tasks = Array.isArray(snap?.tasks)
      ? snap.tasks
      : (Array.isArray(C()?.ui?.snap?.tasks) ? C().ui.snap.tasks : null);
    if (!tasks) return;
    const activeIds = new Set();
    for (let i = 0; i < tasks.length; i++) {
      const id = tasks[i]?.id;
      if (id) activeIds.add(id);
    }
    for (let i = 0; i < maps.length; i++) {
      const m = maps[i];
      if (!m) continue;
      const keys = Object.keys(m);
      if (keys.length <= threshold) continue;
      for (let j = 0; j < keys.length; j++) {
        const k = keys[j];
        if (!activeIds.has(k)) delete m[k];
      }
      const remaining = Object.keys(m);
      if (remaining.length > threshold) {
        const dropCount = remaining.length - threshold;
        for (let j = 0; j < dropCount; j++) delete m[remaining[j]];
      }
    }
  }

  function stripAnsi(str) {
    return String(str || '').replace(/\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07]*\x07/g, '');
  }

  function fmtDur(sec) {
    const n = Math.max(0, Math.round(Number(sec || 0)));
    if (n < 60) return `${n}s`;
    const m = Math.floor(n / 60);
    const s = n % 60;
    if (m < 60) return s ? `${m}m${s}s` : `${m}m`;
    const h = Math.floor(m / 60);
    const rm = m % 60;
    return rm ? `${h}h${rm}m` : `${h}h`;
  }

  function fmtBytes(bytes) {
    const n = Math.max(0, Number(bytes || 0));
    if (n < 1024) return `${n} B`;
    if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
    if (n < 1024 * 1024 * 1024) return `${(n / (1024 * 1024)).toFixed(1)} MB`;
    return `${(n / (1024 * 1024 * 1024)).toFixed(2)} GB`;
  }

  function fmtShortTime(iso) {
    if (!iso) return '';
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return String(iso).slice(0, 16);
    const now = Date.now();
    const diff = Math.max(0, Math.floor((now - d.getTime()) / 1000));
    if (diff < 60) return '刚刚';
    if (diff < 3600) return `${Math.floor(diff / 60)} 分钟前`;
    if (diff < 86400) return `${Math.floor(diff / 3600)} 小时前`;
    const mm = String(d.getMonth() + 1).padStart(2, '0');
    const dd = String(d.getDate()).padStart(2, '0');
    const hh = String(d.getHours()).padStart(2, '0');
    const mi = String(d.getMinutes()).padStart(2, '0');
    return `${mm}-${dd} ${hh}:${mi}`;
  }

  function statusLabel(st) {
    const map = {
      inbox: '待派发',
      queued: '排队中',
      running: '执行中',
      needs_me: '待拍板',
      paused: '已暂停',
      review: '待验收',
      done: '已闭环',
      shelved: '已搁置',
      failed: '执行失败',
      cancelled: '已取消',
      archived: '已归档',
    };
    return map[st] || st || '未知';
  }

  function statusDotClass(st) {
    if (st === 'running') return 'run pulse';
    if (st === 'needs_me' || st === 'paused') return 'warn pulse';
    if (st === 'review') return 'review';
    if (st === 'done') return 'ok';
    if (st === 'failed') return 'err';
    if (st === 'shelved') return 'shelved';
    return 'muted';
  }

  function priorityLabel(p) {
    const n = Number(p || 0);
    if (n >= 5) return '高优';
    if (n >= 3) return '中优';
    if (n >= 1) return '低优';
    return '普通';
  }

  function highlightEsc(text, query) {
    const raw = String(text || '');
    const q = String(query || '').trim();
    if (!q) return esc(raw);
    const terms = q.split(/\s+/).filter(Boolean).slice(0, 5);
    if (!terms.length) return esc(raw);
    const escapedTerms = terms.map(t => t.replace(/[.*+?^${}()|[\]\\]/g, '\\$&'));
    const re = new RegExp(`(${escapedTerms.join('|')})`, 'gi');
    let out = '';
    let last = 0;
    let m;
    while ((m = re.exec(raw)) !== null) {
      if (m.index > last) out += esc(raw.slice(last, m.index));
      out += `<mark class="cmd-mark">${esc(m[0])}</mark>`;
      last = m.index + m[0].length;
      if (m[0].length === 0) break;
    }
    if (last < raw.length) out += esc(raw.slice(last));
    return out;
  }

  function ensureModalBox(modalEl, extraClass) {
    if (!modalEl) return null;
    let box = modalEl.querySelector(':scope > .modal-box');
    if (!box) {
      box = document.createElement('div');
      box.className = 'modal-box';
      modalEl.innerHTML = '';
      modalEl.appendChild(box);
    }
    if (extraClass) {
      extraClass.split(/\s+/).filter(Boolean).forEach(cls => box.classList.add(cls));
    }
    C()?.syncModalGeometry?.(modalEl);
    return box;
  }

  function jumpToTask(taskId) {
    const core = C();
    if (!core || !taskId) return;
    if (typeof core.jumpToTask === 'function') {
      core.jumpToTask(taskId);
      return;
    }
    core.ui.selectedId = taskId;
    core.activatePanel('tasks');
  }

  function isDidaPluginEnabled() {
    if (typeof C()?.canFeature === 'function') return Boolean(C().canFeature('dida365'));
    return Boolean(getSnap()?.settings?.features?.dida365);
  }

  function isYunxiaoPluginEnabled() {
    if (typeof C()?.canFeature === 'function') return Boolean(C().canFeature('yunxiaoSource'));
    return getSnap()?.settings?.features?.yunxiaoSource !== false;
  }

  function hasRemoteCloseSupport(t) {
    if (!t) return false;
    if (t.source === 'yunxiao'
      || (isDidaPluginEnabled() && (t.source === 'dida365' || (t.source === 'dingtalk_dida' && Boolean(t.sourceProjectId))))) {
      return true;
    }
    return Array.isArray(t.subtasks) && t.subtasks.some(sub =>
      sub?.source === 'yunxiao'
      || (isDidaPluginEnabled() && (sub?.source === 'dida365' || sub?.source === 'dingtalk_dida'))
    );
  }

  // Styles live in ui/smart-suite.css (single source of truth for Dark & Light modes).

  /* ========================================================================
     #6 Global Activity Center (Bell Badge + Popover)
     ======================================================================== */

  function collectActivityData() {
    const tasks = getTasks();
    const checkpoints = tasks.filter(t => (t.st === 'needs_me' || t.st === 'paused') && t.activeCheckpoint);
    const activeSources = [];
    const dismissed = [];

    for (const t of tasks) {
      const evs = Array.isArray(t.sourceEvents) ? t.sourceEvents : [];
      if (t.sourceChanged && t.st !== 'archived') {
        const latestUndismissed = [...evs].reverse().find(ev => !ev.dismissed) || null;
        activeSources.push({
          task: t,
          event: latestUndismissed,
          message: t.sourceUpdateMsg || latestUndismissed?.message || '远端来源状态有新变化',
          kind: latestUndismissed?.kind || 'updated',
          createdAt: latestUndismissed?.createdAt || t.updatedAt,
        });
      }
      for (const ev of evs) {
        if (ev.dismissed) {
          dismissed.push({ task: t, event: ev });
        }
      }
    }
    dismissed.sort((a, b) => new Date(b.event.createdAt || 0) - new Date(a.event.createdAt || 0));
    const autoRuns = [...(C()?.ui?.automationRuns || [])]
      .sort((a, b) => new Date(b.startedAt || b.createdAt || 0) - new Date(a.startedAt || a.createdAt || 0))
      .slice(0, 50);

    return { checkpoints, activeSources, dismissed, autoRuns };
  }

  function isAutoRunActive(r) {
    const st = String(r?.status || '').trim().toLowerCase();
    return st === 'running' || st === 'queued' || st === 'pending';
  }

  function actKeyForSource(taskId) {
    return `src:${taskId}`;
  }

  function actKeyForDismissed(taskId, eventId) {
    return `dis:${taskId}::${eventId || ''}`;
  }

  function actKeyForAuto(runId) {
    return `auto:${runId}`;
  }

  function getActivityDeletableKeys(data, tab) {
    if (tab === 'source') {
      return data.activeSources.map(it => actKeyForSource(it.task.id));
    }
    if (tab === 'dismissed') {
      return data.dismissed.map(it => actKeyForDismissed(it.task.id, it.event.id));
    }
    if (tab === 'automation') {
      return data.autoRuns.filter(r => !isAutoRunActive(r)).map(r => actKeyForAuto(r.id));
    }
    if (tab === 'all') {
      return [
        ...data.activeSources.map(it => actKeyForSource(it.task.id)),
        ...data.autoRuns.filter(r => !isAutoRunActive(r)).map(r => actKeyForAuto(r.id)),
      ];
    }
    return [];
  }

  function clearActDelAllArm() {
    S.actDelAllArmedUntil = 0;
    if (S.actDelAllArmTimer) {
      clearTimeout(S.actDelAllArmTimer);
      S.actDelAllArmTimer = null;
    }
  }

  function getSavedActPopSize() {
    try {
      const raw = localStorage.getItem('starhelm_pref_act_size');
      if (!raw) return null;
      const parsed = JSON.parse(raw);
      const w = Number(parsed?.w);
      const h = Number(parsed?.h);
      if (Number.isFinite(w) && Number.isFinite(h) && w >= 360 && h >= 260) {
        return { w, h };
      }
    } catch {}
    return null;
  }

  function positionAndSizeActPopover(pop) {
    if (!pop) return;
    const bell = $('#btnActivityBell');
    let topPx = 46;
    let rightPx = 16;
    if (bell) {
      const rect = bell.getBoundingClientRect();
      topPx = Math.min(window.innerHeight - 160, Math.max(40, Math.round(rect.bottom + 8)));
      rightPx = Math.max(12, Math.round(window.innerWidth - rect.right));
    }
    pop.style.top = `${topPx}px`;
    if (!pop.dataset.actCustomRight) {
      pop.style.right = `${rightPx}px`;
    } else {
      const curRight = Math.max(8, Math.min(window.innerWidth - 380, Number(pop.dataset.actCustomRight) || rightPx));
      pop.style.right = `${curRight}px`;
    }
    const curRightNum = Math.max(8, parseFloat(pop.style.right) || rightPx);
    const maxW = Math.max(380, window.innerWidth - curRightNum - 12);
    const maxH = Math.max(280, window.innerHeight - topPx - 12);
    const saved = getSavedActPopSize();
    if (saved) {
      const w = Math.max(380, Math.min(maxW, Math.round(saved.w)));
      const h = Math.max(280, Math.min(maxH, Math.round(saved.h)));
      pop.style.width = `${w}px`;
      pop.style.height = `${h}px`;
      pop.style.maxHeight = 'none';
    } else {
      pop.style.width = '';
      pop.style.height = '';
      pop.style.maxHeight = `${Math.min(Math.round(window.innerHeight * 0.78), 660, maxH)}px`;
    }
  }

  function bindActPopoverResize() {
    const pop = $('#activityPop');
    if (!pop || pop.dataset.smActResizeBound === '1') return;
    pop.dataset.smActResizeBound = '1';

    pop.addEventListener('dblclick', e => {
      const handle = e.target?.closest?.('[data-sm-act-resize]');
      if (!handle) return;
      e.preventDefault();
      e.stopPropagation();
      try { localStorage.removeItem('starhelm_pref_act_size'); } catch {}
      delete pop.dataset.actCustomRight;
      positionAndSizeActPopover(pop);
      toast('已恢复全局动态中心默认尺寸');
    });

    pop.addEventListener('mousedown', e => {
      if (e.button !== 0) return;
      const handle = e.target?.closest?.('[data-sm-act-resize]');
      if (!handle) return;
      e.preventDefault();
      e.stopPropagation();

      const dir = handle.dataset.smActResize || '';
      const rect = pop.getBoundingClientRect();
      const startX = e.clientX;
      const startY = e.clientY;
      const startW = rect.width;
      const startH = rect.height;
      const startRight = Math.max(8, window.innerWidth - rect.right);
      const topPx = rect.top;

      pop.style.width = `${Math.round(startW)}px`;
      pop.style.height = `${Math.round(startH)}px`;
      pop.style.maxHeight = 'none';
      pop.classList.add('is-resizing');

      const cursorMap = { l: 'ew-resize', r: 'ew-resize', b: 'ns-resize', bl: 'nesw-resize', br: 'nwse-resize' };
      const prevCursor = document.body.style.cursor;
      const prevSelect = document.body.style.userSelect;
      document.body.style.cursor = cursorMap[dir] || 'default';
      document.body.style.userSelect = 'none';

      let lastW = startW;
      let lastH = startH;

      const onMove = ev => {
        const dx = ev.clientX - startX;
        const dy = ev.clientY - startY;
        if (dir.includes('l')) {
          const maxW = Math.max(380, window.innerWidth - startRight - 12);
          lastW = Math.max(380, Math.min(maxW, startW - dx));
          pop.style.width = `${Math.round(lastW)}px`;
        } else if (dir.includes('r')) {
          const maxGrowRight = Math.max(0, startRight - 8);
          const appliedDx = Math.max(380 - startW, Math.min(maxGrowRight, dx));
          lastW = startW + appliedDx;
          const nextRight = Math.max(8, startRight - appliedDx);
          pop.style.width = `${Math.round(lastW)}px`;
          pop.style.right = `${Math.round(nextRight)}px`;
          pop.dataset.actCustomRight = String(Math.round(nextRight));
        }
        if (dir.includes('b')) {
          const maxH = Math.max(280, window.innerHeight - topPx - 12);
          lastH = Math.max(280, Math.min(maxH, startH + dy));
          pop.style.height = `${Math.round(lastH)}px`;
        }
      };

      const onUp = () => {
        window.removeEventListener('mousemove', onMove);
        window.removeEventListener('mouseup', onUp);
        pop.classList.remove('is-resizing');
        document.body.style.cursor = prevCursor;
        document.body.style.userSelect = prevSelect;
        S.actResizedAt = performance.now();
        try {
          localStorage.setItem('starhelm_pref_act_size', JSON.stringify({
            w: Math.round(lastW),
            h: Math.round(lastH),
          }));
        } catch {}
      };

      window.addEventListener('mousemove', onMove);
      window.addEventListener('mouseup', onUp);
    });

    window.addEventListener('resize', () => {
      if (S.actOpen || pop.classList.contains('open')) {
        positionAndSizeActPopover(pop);
      }
    });
  }

  function updateActivityBellBadge() {
    const badge = $('#activityBellBadge');
    const data = collectActivityData();
    const count = data.checkpoints.length + data.activeSources.length;
    if (badge) {
      badge.textContent = count > 99 ? '99+' : String(count);
      badge.style.display = count > 0 ? '' : 'none';
      badge.classList.toggle('is-empty', count === 0);
      badge.classList.toggle('has-badge', count > 0);
    }
    const pop = $('#activityPop');
    if (pop && (S.actOpen || pop.classList.contains('open'))) {
      renderActivityPopover();
    }
  }

  function toggleActivityPopover(force) {
    const pop = $('#activityPop');
    if (!pop) return;
    const next = typeof force === 'boolean' ? force : !pop.classList.contains('open');
    S.actOpen = next;
    pop.classList.toggle('open', next);
    pop.setAttribute('aria-hidden', next ? 'false' : 'true');
    pop.style.display = '';
    const bell = $('#btnActivityBell');
    if (bell) bell.setAttribute('aria-expanded', next ? 'true' : 'false');
    if (next) {
      bindActPopoverResize();
      delete pop.dataset.actCustomRight;
      positionAndSizeActPopover(pop);
      renderActivityPopover();
    } else {
      clearActDelAllArm();
    }
  }

  function renderActMdMessage(cardKey, rawText, taskId = '') {
    const text = String(rawText ?? '').trim();
    if (!text) return '';
    const isLong = text.length > 300 || text.split('\n').length > 8;
    const expanded = !isLong || S.actExpanded.has(cardKey);
    return `
      <div class="sm-act-msg sm-md-compact md-prose${isLong && !expanded ? ' is-collapsed' : ''}">${mdBlock(text, taskId)}</div>
      ${isLong ? `<button type="button" class="sm-act-expand-btn" data-sm-act-expand="${esc(cardKey)}">${expanded ? '收起内容 ▴' : '展开全文 ▾'}</button>` : ''}`;
  }

  async function executeActivityDeleteKeys(keys, btn) {
    const core = C();
    const activeTaskIds = [];
    const dismissed = [];
    const autoRunIds = [];
    for (const k of keys) {
      if (k.startsWith('src:')) {
        const tid = k.slice(4);
        if (tid) activeTaskIds.push(tid);
      } else if (k.startsWith('dis:')) {
        const rest = k.slice(4);
        const sep = rest.indexOf('::');
        if (sep > 0) {
          dismissed.push({ taskId: rest.slice(0, sep), eventId: rest.slice(sep + 2) });
        }
      } else if (k.startsWith('auto:')) {
        const rid = k.slice(5);
        if (rid) autoRunIds.push(rid);
      }
    }
    if (!activeTaskIds.length && !dismissed.length && !autoRunIds.length) return;
    await runGuarded('sm:actDel:' + keys.length, btn, async () => {
      try {
        let totalDeleted = 0;
        const tasks = [];
        if (activeTaskIds.length || dismissed.length) {
          tasks.push(
            callBackend('deleteSourceNotices', { activeTaskIds, dismissed }).then(res => {
              totalDeleted += Number(res?.deleted || 0);
              if (res?.snapshot) core.setSnapshot(res.snapshot);
            })
          );
        }
        if (autoRunIds.length) {
          tasks.push(
            callBackend('deleteAutomationRuns', { ids: autoRunIds }).then(async res => {
              totalDeleted += Number(res?.deleted || 0);
              if (core?.loadAutomationsData) await core.loadAutomationsData(false);
            })
          );
        }
        await Promise.all(tasks);
        keys.forEach(k => S.actSelected.delete(k));
        clearActDelAllArm();
        updateActivityBellBadge();
        renderActivityPopover();
        toast(totalDeleted > 0 ? `已删除 ${totalDeleted} 条动态记录` : '没有可删除的记录（运行中的自动化任务不可删除）');
      } catch (err) {
        toast('删除失败：' + errMsg(err), 'warn');
      }
    }, '删除中…');
  }

  function renderActivityPopover() {
    const pop = $('#activityPop');
    if (!pop) return;
    const prevScroll = pop.querySelector('.sm-act-body')?.scrollTop || 0;
    const data = collectActivityData();
    const taskIdSet = new Set(getTasks().map(t => t.id));

    const validKeys = new Set([
      ...getActivityDeletableKeys(data, 'source'),
      ...getActivityDeletableKeys(data, 'dismissed'),
      ...getActivityDeletableKeys(data, 'automation'),
    ]);
    for (const k of [...S.actSelected]) {
      if (!validKeys.has(k)) S.actSelected.delete(k);
    }

    const tabDeletableKeys = getActivityDeletableKeys(data, S.actTab);
    const tabSelectedKeys = tabDeletableKeys.filter(k => S.actSelected.has(k));
    const selInTab = tabSelectedKeys.length;
    const allInTabSelected = tabDeletableKeys.length > 0 && selInTab === tabDeletableKeys.length;
    const someInTabSelected = selInTab > 0 && selInTab < tabDeletableKeys.length;
    const isDelAllArmed = Boolean(S.actDelAllArmedUntil && Date.now() < S.actDelAllArmedUntil);

    const totalActive = data.checkpoints.length + data.activeSources.length;
    const tabs = [
      { id: 'all', label: '全部', cnt: totalActive + data.autoRuns.length },
      { id: 'checkpoint', label: '待拍板', cnt: data.checkpoints.length },
      { id: 'source', label: '来源动态', cnt: data.activeSources.length },
      { id: 'dismissed', label: '已忽略', cnt: data.dismissed.length },
      { id: 'automation', label: '自动化', cnt: data.autoRuns.length },
    ];

    const renderCpCard = t => `
      <div class="sm-act-item">
        <div class="sm-act-item-top">
          <span class="sm-badge-pill warn"><i class="s-dot warn pulse"></i>待拍板</span>
          <span class="sm-act-title" data-sm-jump-task="${esc(t.id)}" title="${esc(t.title)}">${esc(t.title)}</span>
          <span class="sm-muted">${esc(fmtShortTime(t.needsMeSince || t.updatedAt))}</span>
        </div>
        ${renderActMdMessage(`cp:${t.id}`, t.activeCheckpoint?.title || t.activeCheckpoint?.prompt || '智能体正在等待你的决策', t.id)}
        <div class="sm-act-acts">
          <button type="button" class="btn primary sm-mini-btn" data-sm-act-cp="${esc(t.id)}">前往拍板</button>
          <button type="button" class="btn sm-mini-btn" data-sm-jump-task="${esc(t.id)}">查看任务</button>
        </div>
      </div>`;

    const renderSourceCard = it => {
      const key = actKeyForSource(it.task.id);
      const checked = S.actSelected.has(key);
      return `
      <div class="sm-act-item${checked ? ' is-selected' : ''}">
        <div class="sm-act-item-top">
          <input type="checkbox" class="sm-act-chk" data-sm-act-check="${esc(key)}" ${checked ? 'checked' : ''} title="勾选以批量操作" />
          <span class="sm-badge-pill accent">${esc(it.task.srcLbl || it.kind || '来源动态')}</span>
          <span class="sm-act-title" data-sm-jump-task="${esc(it.task.id)}" title="${esc(it.task.title)}">${esc(it.task.title)}</span>
          <span class="sm-muted">${esc(fmtShortTime(it.createdAt))}</span>
        </div>
        ${renderActMdMessage(key, it.message, it.task.id)}
        <div class="sm-act-acts">
          <button type="button" class="btn sm-mini-btn" data-sm-jump-task="${esc(it.task.id)}">定位任务</button>
          <button type="button" class="btn sm-mini-btn" data-sm-act-close="${esc(it.task.id)}">本地完结</button>
          <button type="button" class="btn sm-mini-btn" data-sm-act-dismiss="${esc(it.task.id)}">忽略</button>
          <button type="button" class="btn sm-mini-btn sm-act-del-btn" data-sm-act-del-key="${esc(key)}">删除</button>
        </div>
      </div>`;
    };

    const renderDismissedCard = it => {
      const key = actKeyForDismissed(it.task.id, it.event.id);
      const checked = S.actSelected.has(key);
      return `
      <div class="sm-act-item${checked ? ' is-selected' : ''}">
        <div class="sm-act-item-top">
          <input type="checkbox" class="sm-act-chk" data-sm-act-check="${esc(key)}" ${checked ? 'checked' : ''} title="勾选以批量删除" />
          <span class="sm-badge-pill">${esc(it.task.srcLbl || '已忽略')}</span>
          <span class="sm-act-title" data-sm-jump-task="${esc(it.task.id)}" title="${esc(it.task.title)}">${esc(it.task.title)}</span>
          <span class="sm-muted">${esc(fmtShortTime(it.event.createdAt))}</span>
        </div>
        ${renderActMdMessage(key, it.event.message || '远端动态通知', it.task.id)}
        <div class="sm-act-acts">
          <button type="button" class="btn primary sm-mini-btn" data-sm-act-restore="${esc(it.task.id)}" data-sm-event-id="${esc(it.event.id)}">恢复提醒</button>
          <button type="button" class="btn sm-mini-btn" data-sm-act-close="${esc(it.task.id)}">本地完结</button>
          <button type="button" class="btn sm-mini-btn" data-sm-jump-task="${esc(it.task.id)}">查看</button>
          <button type="button" class="btn sm-mini-btn sm-act-del-btn" data-sm-act-del-key="${esc(key)}">删除</button>
        </div>
      </div>`;
    };

    const renderAutoCard = r => {
      const statusKey = String(r.status || '').trim().toLowerCase();
      const ok = ['completed', 'succeeded', 'done', 'ok'].includes(statusKey);
      const bad = statusKey === 'failed' || statusKey === 'error';
      const active = isAutoRunActive(r);
      const cls = ok ? 'ok' : (bad ? 'danger' : 'accent');
      const statusLabelMap = {
        completed: '已完成',
        succeeded: '已完成',
        done: '已完成',
        ok: '已完成',
        failed: '失败',
        error: '失败',
        running: '运行中',
        queued: '排队中',
        pending: '排队中',
        cancelled: '已中止',
        canceled: '已中止',
      };
      const statusLabel = statusLabelMap[statusKey] || (r.status ? String(r.status) : '运行中');
      const key = actKeyForAuto(r.id);
      const checked = !active && S.actSelected.has(key);
      const hasLinkedTask = Boolean(r.taskId && taskIdSet.has(r.taskId));
      return `
      <div class="sm-act-item${checked ? ' is-selected' : ''}">
        <div class="sm-act-item-top">
          ${!active ? `<input type="checkbox" class="sm-act-chk" data-sm-act-check="${esc(key)}" ${checked ? 'checked' : ''} title="勾选以批量删除" />` : ''}
          <span class="sm-badge-pill ${cls}">${esc(statusLabel)}</span>
          <span class="sm-act-title" ${hasLinkedTask ? `data-sm-jump-task="${esc(r.taskId)}"` : 'data-sm-act-auto="1"'} title="${esc(r.automationName || r.ruleName || r.automationId || '自动化任务')}">${esc(r.automationName || r.ruleName || r.automationId || '自动化任务')}</span>
          <span class="sm-muted">${esc(fmtShortTime(r.finishedAt || r.startedAt || r.createdAt))}</span>
        </div>
        ${r.error ? `<div class="sm-act-msg sm-act-err">${esc(r.error)}</div>` : (r.summary ? renderActMdMessage(key, r.summary, r.taskId || '') : '')}
        <div class="sm-act-acts">
          ${hasLinkedTask ? `<button type="button" class="btn sm-mini-btn" data-sm-jump-task="${esc(r.taskId)}">查看任务</button>` : ''}
          <button type="button" class="btn sm-mini-btn" data-sm-act-auto="1">查看自动化</button>
          ${!active ? `<button type="button" class="btn sm-mini-btn sm-act-del-btn" data-sm-act-del-key="${esc(key)}">删除</button>` : ''}
        </div>
      </div>`;
    };

    const selSrcInTab = tabSelectedKeys.filter(k => k.startsWith('src:')).length;
    const showBatchBar = tabDeletableKeys.length > 0;
    const batchBarHtml = showBatchBar ? `
      <div class="sm-act-batch-bar">
        <label class="sm-act-selall">
          <input type="checkbox" data-sm-act-select-all="1" ${allInTabSelected ? 'checked' : ''} />
          <span>${selInTab > 0 ? `已选 ${selInTab}/${tabDeletableKeys.length} 条` : `全选 (${tabDeletableKeys.length})`}</span>
        </label>
        <div class="sm-act-batch-acts">
          ${selSrcInTab > 0 && S.actTab === 'source' ? `<button type="button" class="btn sm-mini-btn" data-sm-act-dismiss-batch="selected">忽略所选 (${selSrcInTab})</button>` : ''}
          ${selInTab > 0 ? `<button type="button" class="btn danger sm-mini-btn" data-sm-act-del-batch="selected">删除所选 (${selInTab})</button>` : ''}
          <button type="button" class="btn${isDelAllArmed ? ' danger' : ' sm-act-del-btn'} sm-mini-btn" data-sm-act-del-batch="all" title="一键删除当前列表中全部可删除动态">${isDelAllArmed ? `确认全选删除 (${tabDeletableKeys.length})` : `全选删除 (${tabDeletableKeys.length})`}</button>
        </div>
      </div>` : '';

    let bodyHtml = '';
    if (S.actTab === 'checkpoint') {
      bodyHtml = data.checkpoints.length ? data.checkpoints.map(renderCpCard).join('') : '<div class="sm-empty">当前没有待拍板任务</div>';
    } else if (S.actTab === 'source') {
      bodyHtml = data.activeSources.length ? data.activeSources.map(renderSourceCard).join('') : '<div class="sm-empty">当前没有未处理的来源动态</div>';
    } else if (S.actTab === 'dismissed') {
      bodyHtml = data.dismissed.length ? data.dismissed.map(renderDismissedCard).join('') : '<div class="sm-empty">暂无已忽略的来源通知记录</div>';
    } else if (S.actTab === 'automation') {
      bodyHtml = data.autoRuns.length ? data.autoRuns.map(renderAutoCard).join('') : '<div class="sm-empty">近期暂无自动化运行记录</div>';
    } else {
      const parts = [];
      if (data.checkpoints.length) parts.push(...data.checkpoints.map(renderCpCard));
      if (data.activeSources.length) parts.push(...data.activeSources.map(renderSourceCard));
      if (data.autoRuns.length) parts.push(...data.autoRuns.map(renderAutoCard));
      bodyHtml = parts.length ? parts.join('') : '<div class="sm-empty">全局动态清空，节奏非常顺畅</div>';
    }

    pop.innerHTML = `
      <div class="sm-act-hd">
        <span class="sm-sec-title">${SM_ICONS.bell}<span>全局动态中心</span></span>
        <div style="display:flex;gap:6px;align-items:center">
          <button type="button" class="btn sm-mini-btn" data-sm-open-batch-close="1">批量验收</button>
          <button type="button" class="icon-btn" data-sm-act-close-pop="1" title="关闭" aria-label="关闭">${SM_ICONS.close}</button>
        </div>
      </div>
      <div class="sm-act-tabs">
        ${tabs.map(tb => `<button type="button" class="chip-toggle${S.actTab === tb.id ? ' active' : ''}" data-sm-act-tab="${tb.id}">${esc(tb.label)}${tb.cnt ? ` (${tb.cnt})` : ''}</button>`).join('')}
      </div>
      ${batchBarHtml}
      <div class="sm-act-body">${bodyHtml}</div>
      <div class="sm-act-rz sm-act-rz-l" data-sm-act-resize="l" title="拖拽调整宽度（双击恢复默认）"></div>
      <div class="sm-act-rz sm-act-rz-r" data-sm-act-resize="r" title="拖拽调整宽度（双击恢复默认）"></div>
      <div class="sm-act-rz sm-act-rz-b" data-sm-act-resize="b" title="拖拽调整高度（双击恢复默认）"></div>
      <div class="sm-act-rz sm-act-rz-bl" data-sm-act-resize="bl" title="拖拽左下角调整尺寸（双击恢复默认）"></div>
      <div class="sm-act-rz sm-act-rz-br" data-sm-act-resize="br" title="拖拽右下角调整尺寸（双击恢复默认）"></div>`;

    const selAllChk = pop.querySelector('[data-sm-act-select-all]');
    if (selAllChk) selAllChk.indeterminate = someInTabSelected;
    C()?.hydrateInlineImages?.(pop);
    const nextBody = pop.querySelector('.sm-act-body');
    if (nextBody && prevScroll > 0) nextBody.scrollTop = prevScroll;
  }

  /* ========================================================================
     #6 + #24 Enhanced Ctrl+K Command Palette + Full-Text Search
     ======================================================================== */

  function buildLocalCommands() {
    const core = C();
    const can = k => (core?.canFeature ? core.canFeature(k) : true);
    const stCount = (core?.ui?.snap?.stations || []).length || 4;
    return [
      { kind: 'cmd', badge: '模式', lbl: '切换岗位模式 / 打开 3 步新手引导', kw: 'role profile mode onboarding 岗位 模式 引导 分享', run: () => openOnboardingWizard(true) },
      ...(can('swimlaneView') ? [{ kind: 'cmd', badge: '视图', lbl: '打开泳道视图（看板总览）', kw: 'swimlane kanban 看板 泳道', run: () => core?.activatePanel('swimlane') }] : []),
      { kind: 'cmd', badge: '动态', lbl: '打开全局动态中心', kw: 'activity bell 通知 动态 拍板 来源', run: () => toggleActivityPopover(true) },
      { kind: 'cmd', badge: '捕获', lbl: '打开极速捕获（随手记 / 贴图入单）', kw: 'quick capture 捕获 新建 临时 截图', run: () => openQuickCapture() },
      ...(can('gitWorkbench') ? [{ kind: 'cmd', badge: '清理', lbl: '工作区大扫除（清理过期 Worktree）', kw: 'worktree clean 清理 磁盘 大扫除', run: () => openWorktreeCleanModal() }] : []),
      { kind: 'cmd', badge: '验收', lbl: '批量验收待确认任务', kw: 'batch close 批量 验收 完结', run: () => openBatchCloseModal() },
      {
        kind: 'cmd', badge: '质量', lbl: '打开质量雷达与避坑规范库', kw: 'radar quality 质量 雷达 返工 教训',
        run: () => {
          core?.activatePanel('dashboard');
          setTimeout(() => $('#smQualityRadar')?.scrollIntoView({ behavior: 'smooth', block: 'start' }), 120);
        }
      },
      { kind: 'cmd', badge: '同步', lbl: '立即同步已接入的外部来源任务', kw: 'sync 同步 外部 来源 云效 滴答', run: () => $('#btnSyncNow')?.click() },
      {
        kind: 'cmd', badge: '探测', lbl: `重新探测 ${stCount} 个${core?.tLbl?.('stationNoun') || '智能体工位'}`, kw: 'probe 探测 工位',
        run: () => runGuarded('refreshProbes', null, async () => {
          toast('正在重新探测环境与来源...');
          try { core.setSnapshot(await callBackend('refreshProbes')); toast('环境探测已刷新'); }
          catch (err) { toast('环境探测失败：' + errMsg(err), 'warn'); }
        })
      },
      { kind: 'cmd', badge: '视图', lbl: '切换：任务聚焦', kw: 'focus tasks 任务 聚焦', run: () => core?.activatePanel('tasks') },
      ...(can('matrixView') ? [{ kind: 'cmd', badge: '视图', lbl: '切换：多屏盯盘', kw: 'matrix 盯盘 多屏', run: () => core?.activatePanel('matrix') }] : []),
      { kind: 'cmd', badge: '视图', lbl: '切换：数据看板', kw: 'dashboard 看板 统计', run: () => core?.activatePanel('dashboard') },
      { kind: 'cmd', badge: '自动', lbl: '切换：自动化工作流', kw: 'automations 定时 自动化', run: () => core?.activatePanel('automations') },
      { kind: 'cmd', badge: '外观', lbl: '切换：深色 / 浅色模式', kw: 'theme dark light 主题 深色 浅色', run: () => $('#btnToggleMode')?.click() },
    ];
  }

  function renderEnhancedCmdList() {
    const listEl = $('#cmdList');
    if (!listEl) return;
    const q = S.cmdQuery.trim();
    const ql = q.toLowerCase();
    const items = [];

    if (S.cmdTab === 'all' || S.cmdTab === 'cmd') {
      const cmds = buildLocalCommands().filter(c => !ql || c.lbl.toLowerCase().includes(ql) || c.kw.toLowerCase().includes(ql));
      cmds.forEach(c => items.push({
        type: 'cmd',
        badge: c.badge,
        badgeCls: 'accent',
        titleHtml: highlightEsc(c.lbl, q),
        snippetHtml: '',
        run: c.run,
      }));
    }

    if (S.cmdTab === 'all' || S.cmdTab === 'task') {
      const snap = C()?.ui?.snap;
      const tasks = getTasks().filter(t => t.st !== 'archived').filter(t => {
        if (!ql) return true;
        const remoteHost = window.StarHelmSync?.getRemoteHostBadgeInfo?.(t, snap)?.hostName || '';
        const resolvedOwnerHost = t.ownerHostId
          ? (window.StarHelmSync?.resolveCustomHostName?.(t.ownerHostId, snap, t.ownerHostName) || t.ownerHostName || '')
          : (t.ownerHostName || '');
        const hay = `${t.title || ''} ${t.sourceProject || ''} ${t.srcLbl || ''} ${t.externalId || ''} ${t.ownerHostName || ''} ${resolvedOwnerHost} ${remoteHost} ${(t.tags || []).join(' ')}`.toLowerCase();
        return hay.includes(ql);
      }).slice(0, S.cmdTab === 'task' ? 40 : 12);
      tasks.forEach(t => {
        const srcLbl = String(t.srcLbl || '').trim();
        const srcProj = String(t.sourceProject || '').trim();
        const extId = String(t.externalId || '').trim();
        const subParts = [];
        if (srcLbl) subParts.push(srcLbl);
        if (srcProj && !srcLbl.includes(srcProj)) subParts.push(srcProj);
        if (extId && !/^dingtalk:|^[a-f0-9]{20,}$/i.test(extId) && !subParts.some(p => p.includes(extId))) {
          subParts.push(extId);
        }
        items.push({
          type: 'task',
          _tid: t.id,
          badge: statusLabel(t.st),
          badgeCls: t.st === 'needs_me' ? 'warn' : (t.st === 'done' ? 'ok' : (t.st === 'shelved' ? 'shelved' : '')),
          remoteBadgeHtml: window.StarHelmSync?.renderRemoteHostBadge?.(t, snap, { compact: true }) || '',
          titleHtml: highlightEsc(t.title, q),
          snippetHtml: esc(subParts.join(' · ')),
          run: () => jumpToTask(t.id),
        });
      });
    }

    if ((S.cmdTab === 'all' || S.cmdTab === 'fulltext') && q.length >= 1) {
      const existingTaskIds = new Set(S.cmdTab === 'all' ? items.filter(i => i.type === 'task').map(i => i._tid) : []);
      (S.cmdHits || []).forEach(h => {
        if (S.cmdTab === 'all' && h.matchField === '标题' && existingTaskIds.has(h.taskId)) return;
        items.push({
          type: 'fulltext',
          badge: h.matchField || '全文',
          badgeCls: 'warn',
          titleHtml: `${highlightEsc(h.title, q)} <span class="sm-muted">· ${esc(h.srcLbl || statusLabel(h.st))}</span>`,
          snippetHtml: h.snippet ? highlightEsc(mdPlain(h.snippet), q) : '',
          run: () => jumpToTask(h.taskId),
        });
      });
    }

    S.cmdItems = items;
    if (S.cmdActiveIdx >= items.length) S.cmdActiveIdx = Math.max(0, items.length - 1);

    // Update tab bar active states & loading hint
    const tabBar = $('#smCmdTabs');
    if (tabBar) {
      tabBar.querySelectorAll('[data-sm-cmd-tab]').forEach(btn => {
        btn.classList.toggle('active', btn.dataset.smCmdTab === S.cmdTab);
      });
      const hint = $('#smCmdHint');
      if (hint) {
        hint.textContent = S.cmdLoading
          ? '检索中…'
          : (q ? `命中 ${items.length} 项` : `${items.length} 项`);
      }
    }

    if (!items.length) {
      listEl.innerHTML = `<div class="sm-empty">${S.cmdLoading ? '正在穿透检索历史记录、评论、改动文件与终端日志…' : (S.cmdTab === 'fulltext' && !q ? '输入关键词即可穿透搜索标题、描述、评论、来源通知、改动文件与终端日志' : '没有匹配的命令或任务')}</div>`;
      return;
    }

    listEl.innerHTML = items.map((it, idx) => `
      <button type="button" class="sm-cmd-item${idx === S.cmdActiveIdx ? ' active' : ''}" data-sm-cmd-idx="${idx}">
        <div class="sm-cmd-row-top">
          <span class="sm-badge-pill ${it.badgeCls || ''}">${esc(it.badge)}</span>
          ${it.remoteBadgeHtml || ''}
          <span class="sm-cmd-lbl">${it.titleHtml}</span>
          ${idx === S.cmdActiveIdx ? '<span class="sm-cmd-enter">↵</span>' : ''}
        </div>
        ${it.snippetHtml ? `<div class="sm-cmd-snip">${it.snippetHtml}</div>` : ''}
      </button>`).join('');
    listEl.querySelector('.sm-cmd-item.active')?.scrollIntoView({ block: 'nearest' });
  }

  function scheduleGlobalSearch() {
    clearTimeout(S.cmdTimer);
    S.cmdTimer = 0;
    const q = S.cmdQuery.trim();
    if (!q || (q.length < 2 && !/[\u4e00-\u9fa5]/.test(q))) {
      S.cmdSeq++;
      S.cmdHits = [];
      S.cmdLoading = false;
      renderEnhancedCmdList();
      return;
    }
    const seq = ++S.cmdSeq;
    S.cmdLoading = true;
    renderEnhancedCmdList();
    S.cmdTimer = setTimeout(async () => {
      S.cmdTimer = 0;
      try {
        const hits = await callBackend('globalSearch', { query: q, limit: 25 });
        if (S.cmdSeq !== seq) return;
        S.cmdHits = Array.isArray(hits) ? hits : [];
      } catch {
        if (S.cmdSeq !== seq) return;
        S.cmdHits = [];
      } finally {
        if (S.cmdSeq === seq) {
          S.cmdLoading = false;
          renderEnhancedCmdList();
        }
      }
    }, 180);
  }

  function openEnhancedCommandPalette() {
    const modal = $('#cmdModal');
    const inp = $('#cmdInput');
    const listEl = $('#cmdList');
    if (!modal || !inp || !listEl) return;

    // Ensure tabs bar exists above #cmdList
    const box = modal.querySelector('.modal-box') || listEl.parentElement;
    if (box && !$('#smCmdTabs', box)) {
      const bar = document.createElement('div');
      bar.id = 'smCmdTabs';
      bar.className = 'sm-cmd-tabs';
      bar.innerHTML = `
        <button type="button" class="chip-toggle active" data-sm-cmd-tab="all">全部</button>
        <button type="button" class="chip-toggle" data-sm-cmd-tab="cmd">命令</button>
        <button type="button" class="chip-toggle" data-sm-cmd-tab="task">任务</button>
        <button type="button" class="chip-toggle" data-sm-cmd-tab="fulltext">全文穿透</button>
        <span id="smCmdHint" class="sm-muted" style="margin-left:auto"></span>`;
      box.insertBefore(bar, listEl);
    }

    clearTimeout(S.cmdTimer);
    S.cmdTimer = 0;
    S.cmdSeq++;
    S.cmdTab = 'all';
    S.cmdQuery = '';
    S.cmdHits = [];
    S.cmdLoading = false;
    S.cmdActiveIdx = 0;
    listEl.dataset.smartEnhanced = '1';
    listEl._acts = [];

    inp.value = '';
    inp.placeholder = '输入命令、任务标题，或任意报错/文件名/评论关键词…';
    inp.oninput = (e) => {
      if (e.isComposing || S.imeComposing) return;
      S.cmdQuery = inp.value;
      S.cmdActiveIdx = 0;
      renderEnhancedCmdList();
      scheduleGlobalSearch();
    };
    inp.oncompositionend = () => {
      S.imeComposing = false;
      S.cmdQuery = inp.value;
      S.cmdActiveIdx = 0;
      renderEnhancedCmdList();
      scheduleGlobalSearch();
    };

    openModal(modal);
    renderEnhancedCmdList();
    setTimeout(() => inp.focus(), 25);
  }

  /* ========================================================================
     #18 Quick Capture Floating Overlay
     ======================================================================== */

  function renderQuickCaptureModal() {
    const modal = $('#quickCaptureModal');
    const box = ensureModalBox(modal, 'sm-qc-modal-box');
    if (!box) return;
    box.dataset.dropScope = 'quickcapture';
    if (!box.classList.contains('is-modal-positioned')) {
      box.style.width = 'min(580px, 92vw)';
    }
    box.innerHTML = `
      <div class="modal-hd">
        <div style="display:flex;align-items:center;gap:8px">
          <strong class="sm-modal-title" style="font-size:13.5px">${SM_ICONS.zap}<span>极速捕获</span></strong>
        </div>
        <button type="button" class="icon-btn" data-sm-close-modal="quickCaptureModal" title="关闭 (Esc)" aria-label="关闭">${SM_ICONS.close}</button>
      </div>
      <div class="modal-body" style="display:flex;flex-direction:column;gap:10px">
        <textarea id="smQcRaw" class="native-ta" style="min-height:110px" placeholder="输入临时需求、粘贴聊天记录或报错日志…"></textarea>
        <div class="cp-drop-zone nl-att-zone" id="smQcDropZone" data-drop-scope="quickcapture">
          <div class="cp-drop-hint">
            <span>截图 / 文件 · 支持 Ctrl+V 粘贴或拖入</span>
            <button type="button" class="btn nl-pick-btn" id="btnSmQcPickFiles" data-sm-qc-pick="1">+ 选择文件</button>
          </div>
          <input type="file" id="smQcFilePicker" multiple style="display:none" />
          <div id="smQcImgSlot"></div>
        </div>
        <div style="display:flex;align-items:center;justify-content:space-between;gap:8px;flex-wrap:wrap">
          <button type="button" class="btn sm-mini-btn" id="smQcAiBtn" data-sm-qc-parse="1">✦ AI 智能提炼</button>
          <span id="smQcEngineLbl" class="sm-muted"></span>
        </div>
        <div class="sm-qc-meta">
          <div style="display:flex;flex-direction:column;gap:4px">
            <label class="sm-muted">任务标题</label>
            <input id="smQcTitle" class="native-input" placeholder="简明任务标题" />
          </div>
          <div style="display:grid;grid-template-columns:120px 1fr 1fr;gap:8px">
            <div style="display:flex;flex-direction:column;gap:4px">
              <label class="sm-muted">优先级</label>
              <select id="smQcPriority" class="native-sel">
                <option value="0">普通</option>
                <option value="1">低优</option>
                <option value="3" selected>中优</option>
                <option value="5">高优</option>
              </select>
            </div>
            <div style="display:flex;flex-direction:column;gap:4px">
              <label class="sm-muted">所属项目</label>
              <input id="smQcProject" class="native-input" placeholder="如：移动端 / 后端服务" />
            </div>
            <div style="display:flex;flex-direction:column;gap:4px">
              <label class="sm-muted">标签</label>
              <input id="smQcTags" class="native-input" placeholder="bug, 紧急" />
            </div>
          </div>
          ${C()?.canFeature?.('codeWorkspace') !== false ? `
          <label style="display:inline-flex;align-items:center;gap:6px;font-size:12px;color:var(--text-2);cursor:pointer">
            <input type="checkbox" id="smQcIsCode" checked />
            <span>代码任务（绑定 Git 仓库）</span>
          </label>` : '<input type="checkbox" id="smQcIsCode" style="display:none" />'}
        </div>
      </div>
      <div class="modal-ft" style="border-top:1px solid var(--line)">
        <span class="sm-muted" style="display:inline-flex;align-items:center;gap:4px"><kbd style="padding:1px 5px;border-radius:4px;border:1px solid var(--line-hi);background:var(--surf-sub);font-size:10.5px;font-family:var(--font-mono)">Ctrl</kbd>+<kbd style="padding:1px 5px;border-radius:4px;border:1px solid var(--line-hi);background:var(--surf-sub);font-size:10.5px;font-family:var(--font-mono)">Enter</kbd> 提交</span>
        <div style="display:flex;gap:7px">
          <button type="button" class="btn" data-sm-close-modal="quickCaptureModal">取消</button>
          <button type="button" class="btn primary" id="smQcSubmitBtn" data-sm-qc-submit="1" disabled>立即入待派发</button>
        </div>
      </div>`;
    const syncQcActionState = () => {
      const hasContent = Boolean(($('#smQcRaw')?.value || '').trim() || ($('#smQcTitle')?.value || '').trim() || (Array.isArray(S.qcAttachments) && S.qcAttachments.length > 0));
      const aiBtn = $('#smQcAiBtn');
      const subBtn = $('#smQcSubmitBtn');
      if (aiBtn && !aiBtn.dataset.loading) aiBtn.disabled = !hasContent;
      if (subBtn && !subBtn.dataset.loading) subBtn.disabled = !hasContent || S.qcParsing;
    };
    $('#smQcRaw')?.addEventListener('input', syncQcActionState);
    $('#smQcTitle')?.addEventListener('input', syncQcActionState);
    $('#smQcFilePicker')?.addEventListener('change', async e => {
      const files = [...(e.target.files || [])];
      e.target.value = '';
      if (files.length) await addQuickCaptureFiles(files);
      syncQcActionState();
    });
    renderQuickCaptureImageSlot();
    syncQcActionState();
  }

  function isQcImageName(pathOrName, mimeType) {
    if (String(mimeType || '').toLowerCase().startsWith('image/')) return true;
    return /\.(?:png|jpe?g|webp|gif|bmp|svg|ico|avif)$/i.test(String(pathOrName || '').trim());
  }

  function readQcFileAsStaged(file) {
    return new Promise((resolve, reject) => {
      if (file.size > 50 * 1024 * 1024) { reject(new Error(`${file.name || '文件'} 超过 50MB 上限`)); return; }
      const reader = new FileReader();
      reader.onload = () => {
        const dataUrl = String(reader.result || '');
        const commaIdx = dataUrl.indexOf(',');
        if (commaIdx < 0) { reject(new Error('读取文件失败')); return; }
        const mime = file.type || (dataUrl.match(/^data:([^;]+);/)?.[1] || 'application/octet-stream');
        const isImg = isQcImageName(file.name, mime);
        const ext = (mime.split('/')[1] || 'png').replace(/[^a-z0-9]/gi, '') || 'png';
        const name = (file.name && file.name !== 'image.png') ? file.name : `screenshot-${new Date().toTimeString().slice(0, 8).replace(/:/g, '')}.${ext}`;
        resolve({
          name,
          mimeType: mime,
          dataBase64: dataUrl.slice(commaIdx + 1),
          dataUrl: isImg ? dataUrl : '',
          isImage: isImg,
        });
      };
      reader.onerror = () => reject(new Error('读取文件失败'));
      reader.readAsDataURL(file);
    });
  }

  async function addQuickCaptureFiles(fileList) {
    const files = [...(fileList || [])].filter(Boolean);
    if (!files.length) return;
    if (!Array.isArray(S.qcAttachments)) S.qcAttachments = [];
    let added = 0;
    for (const f of files) {
      if (S.qcAttachments.length >= 20) {
        toast('单次最多附加 20 个文件或截图', 'warn');
        break;
      }
      try {
        S.qcAttachments.push(await readQcFileAsStaged(f));
        added++;
      } catch (err) {
        toast(errMsg(err), 'warn');
      }
    }
    if (added > 0) {
      renderQuickCaptureImageSlot();
      toast(`已添加 ${added} 个截图/文件`);
    }
  }

  function addQuickCaptureFilePaths(paths) {
    const clean = (paths || []).map(p => String(p || '').trim()).filter(Boolean);
    if (!clean.length) return;
    if (!Array.isArray(S.qcAttachments)) S.qcAttachments = [];
    const existing = new Set(S.qcAttachments.map(it => (it.localPath || '').toLowerCase()).filter(Boolean));
    let added = 0;
    for (const fp of clean) {
      if (S.qcAttachments.length >= 20) {
        toast('单次最多附加 20 个文件或截图', 'warn');
        break;
      }
      if (existing.has(fp.toLowerCase())) continue;
      existing.add(fp.toLowerCase());
      const name = fp.replace(/\\/g, '/').split('/').pop() || 'file';
      const isImg = isQcImageName(fp, '');
      S.qcAttachments.push({
        name,
        mimeType: isImg ? 'image/*' : 'application/octet-stream',
        localPath: fp,
        isImage: isImg,
      });
      added++;
    }
    if (added > 0) {
      renderQuickCaptureImageSlot();
      toast(`已添加 ${added} 个截图/文件`);
    }
  }

  function renderQuickCaptureImageSlot() {
    const slot = $('#smQcImgSlot');
    if (!slot) return;
    const list = Array.isArray(S.qcAttachments) ? S.qcAttachments : [];
    const btn = $('#smQcSubmitBtn');
    if (btn && !btn.disabled) {
      btn.textContent = list.length ? `立即入待派发（含 ${list.length} 附件）` : '立即入待派发';
    }
    if (!list.length) {
      slot.innerHTML = '';
      return;
    }
    slot.innerHTML = `<div class="staged-strip">${list.map((it, idx) => {
      const safeName = esc(it.name || '未命名文件');
      if (it.dataUrl) {
        const safeUrl = esc(it.dataUrl);
        return `
          <div class="staged-chip is-img" title="${safeName}（点击缩略图放大预览）">
            <div class="staged-thumb-wrap" data-lb-src="${safeUrl}" data-lb-title="${safeName}">
              <img class="staged-thumb" src="${safeUrl}" alt="${safeName}" draggable="false" />
              <span class="staged-thumb-zoom">放大</span>
            </div>
            <div class="staged-meta">
              <span class="staged-name">${safeName}</span>
              <span class="staged-hint">点击放大预览</span>
            </div>
            <button type="button" class="staged-rm" data-sm-qc-rm-att="${idx}" title="移除">✕</button>
          </div>`;
      }
      if (it.localPath && it.isImage) {
        const safePath = esc(it.localPath);
        return `
          <div class="staged-chip is-img" title="${safeName}（点击缩略图放大预览）">
            <div class="staged-thumb-wrap" data-open-local-image="${safePath}" data-inline-local-path="${safePath}" data-inline-alt="${safeName}">
              <img class="staged-thumb" data-inline-local-img="${safePath}" alt="${safeName}" style="display:none" draggable="false" />
              <span class="staged-thumb-zoom">放大</span>
            </div>
            <div class="staged-meta">
              <span class="staged-name">${safeName}</span>
              <span class="staged-hint">点击放大预览</span>
            </div>
            <button type="button" class="staged-rm" data-sm-qc-rm-att="${idx}" title="移除">✕</button>
          </div>`;
      }
      return `
        <div class="staged-chip" title="${safeName}">
          <span class="staged-name">${safeName}</span>
          <button type="button" class="staged-rm" data-sm-qc-rm-att="${idx}" title="移除">✕</button>
        </div>`;
    }).join('')}</div>`;
    C()?.hydrateInlineImages?.(slot);
  }

  function openQuickCapture() {
    S.qcAttachments = [];
    S.qcParsing = false;
    S.qcSeq++;
    renderQuickCaptureModal();
    openModal($('#quickCaptureModal'));
    setTimeout(() => $('#smQcRaw')?.focus(), 30);
  }

  async function runQuickCaptureParse(btn) {
    const rawText = ($('#smQcRaw')?.value || '').trim();
    const hasImg = (S.qcAttachments || []).some(it => it?.isImage);
    if (!rawText && !(S.qcAttachments || []).length) {
      toast('请先输入内容、粘贴截图或拖入文件', 'warn');
      return;
    }
    const seq = ++S.qcSeq;
    S.qcParsing = true;
    const subBtn = $('#smQcSubmitBtn');
    const prevSubDisabled = subBtn ? subBtn.disabled : false;
    if (subBtn) subBtn.disabled = true;
    if ($('#smQcEngineLbl')) $('#smQcEngineLbl').textContent = '正在用 AI 提炼标题、项目、优先级与标签…';
    const stopLoading = beginBtnLoad(btn, 'AI 提炼中…');
    try {
      const draft = await callBackend('parseQuickCapture', { rawText, hasImage: hasImg });
      if (S.qcSeq !== seq) return;
      if (draft?.title && $('#smQcTitle')) $('#smQcTitle').value = draft.title;
      if (draft?.description && $('#smQcRaw') && !rawText) $('#smQcRaw').value = draft.description;
      if (draft?.description && $('#smQcRaw')) $('#smQcRaw').dataset.aiDesc = draft.description;
      if (draft?.priority !== undefined && $('#smQcPriority')) $('#smQcPriority').value = String(draft.priority);
      if (draft?.project && $('#smQcProject')) $('#smQcProject').value = draft.project;
      if (Array.isArray(draft?.tags) && $('#smQcTags')) $('#smQcTags').value = draft.tags.join(', ');
      if ($('#smQcEngineLbl')) $('#smQcEngineLbl').textContent = `已完成提炼（${draft?.engine || '规则/AI'}）`;
      const isFallbackRule = String(draft?.engine || '').includes('本地规则');
      toast(isFallbackRule ? 'AI 引擎暂未响应，已使用本地规则预填，可补充或重试' : '已完成结构化提炼，可直接确认入单', isFallbackRule ? 'warn' : undefined);
    } catch (err) {
      if (S.qcSeq === seq) {
        if ($('#smQcEngineLbl')) $('#smQcEngineLbl').textContent = '提炼未完成，可手动补充标题后入单';
        toast('AI 提炼失败：' + errMsg(err), 'warn');
      }
    } finally {
      if (S.qcSeq === seq) {
        S.qcParsing = false;
        if (subBtn) {
          const hasInput = Boolean(($('#smQcRaw')?.value || '').trim() || ($('#smQcTitle')?.value || '').trim() || (S.qcAttachments || []).length);
          subBtn.disabled = !hasInput && prevSubDisabled;
        }
      }
      stopLoading();
    }
  }

  async function submitQuickCapture(btn) {
    const raw = ($('#smQcRaw')?.value || '').trim();
    const aiDesc = ($('#smQcRaw')?.dataset?.aiDesc || '').trim();
    const titleInput = ($('#smQcTitle')?.value || '').trim();
    const firstLine = raw.split(/\r?\n/).map(s => s.trim()).find(Boolean) || '';
    const stagedList = Array.isArray(S.qcAttachments) ? [...S.qcAttachments] : [];
    const firstAtt = stagedList[0] || null;
    const title = titleInput || firstLine.slice(0, 64) || (firstAtt ? `附件待办 (${firstAtt.name})` : '');
    if (!title) {
      toast('请先输入待办内容、标题或添加附件', 'warn');
      $('#smQcRaw')?.focus();
      return;
    }
    const project = ($('#smQcProject')?.value || '').trim();
    const tags = ($('#smQcTags')?.value || '').split(/[,，\s]+/).map(s => s.trim()).filter(Boolean);
    if (project && !tags.includes(project)) tags.unshift(project);
    const priority = Number($('#smQcPriority')?.value || 0);
    const isCodeTask = Boolean($('#smQcIsCode')?.checked);
    const description = raw || aiDesc || title;
    const prevIds = new Set(getTasks().map(t => t.id));
    const attachments = stagedList
      .filter(it => it && it.dataBase64)
      .map(it => ({ name: it.name, mimeType: it.mimeType, dataBase64: it.dataBase64 }));
    const filePaths = stagedList
      .filter(it => it && it.localPath && !it.dataBase64)
      .map(it => it.localPath);

    const core = C();
    const run = async () => {
      try {
        const snap = await callBackend('createLocalTask', {
          title,
          description,
          due: '',
          priority,
          isCodeTask,
          targetSource: 'local',
          projectId: '',
          tags,
          attachments,
          filePaths,
        });
        if (snap) core?.setSnapshot(snap);
        const allTasks = snap?.tasks || getTasks();
        const created = allTasks.find(t => !prevIds.has(t.id))
          || allTasks.filter(t => t.source === 'local' && t.title === title).sort((a, b) => new Date(b.createdAt || 0) - new Date(a.createdAt || 0))[0];

        S.qcAttachments = [];
        closeSmartModal('quickCaptureModal');
        if (created && core) {
          core.ui.selectedId = created.id;
          core.renderAll();
        }
        toast(`已极速入待派发：${title}${stagedList.length ? `（含 ${stagedList.length} 个附件）` : ''}`);
      } catch (err) {
        toast('创建失败：' + errMsg(err), 'warn');
      }
    };

    if (core?.runGuardedAction) {
      await core.runGuardedAction('sm:quickCapture', btn, run, '创建中…');
    } else {
      await run();
    }
  }

  /* ========================================================================
     #26 Swimlane Kanban Board
     ======================================================================== */

  function swimlaneColForTask(t) {
    if (!t || t.st === 'archived') return '';
    if (t.st === 'inbox' || t.st === 'cancelled') return 'inbox';
    if (t.st === 'queued' || t.st === 'running') return 'active';
    if (t.st === 'needs_me' || t.st === 'paused' || t.st === 'failed') return 'gate';
    if (t.st === 'review') return 'review';
    if (t.st === 'done') return 'done';
    return '';
  }

  function buildSwimlaneBoardState(activeTasks) {
    const tasks = activeTasks || getTasks().filter(t => t.st !== 'archived');
    const q = S.swimSearch.trim().toLowerCase();
    const src = S.swimSource;
    const byId = new Map(tasks.map(t => [t.id, t]));

    const filtered = tasks.filter(t => {
      if (src !== 'all') {
        if (src === 'dingtalk' && t.source !== 'dingtalk_dida') return false;
        if (src !== 'dingtalk' && t.source !== src) return false;
      }
      if (q) {
        const hay = `${t.title || ''} ${t.sourceProject || ''} ${t.srcLbl || ''} ${t.repo || ''} ${(t.tags || []).join(' ')}`.toLowerCase();
        if (!hay.includes(q)) return false;
      }
      return true;
    });

    const cols = [
      { id: 'inbox', title: '待派发', dot: 'muted' },
      { id: 'active', title: '排队 / 执行中', dot: 'run' },
      { id: 'gate', title: '待拍板', dot: 'warn' },
      { id: 'review', title: '待验收', dot: 'review' },
      { id: 'done', title: '已闭环', dot: 'ok' },
    ];

    const grouped = { inbox: [], active: [], gate: [], review: [], done: [] };
    for (let i = 0; i < filtered.length; i++) {
      const t = filtered[i];
      const rawTs = t.updatedAt || t.endedAt || t.completedAt || t.createdAt || '';
      if (t._swimTsSrc !== rawTs) {
        t._swimTsSrc = rawTs;
        t._sortUpdatedMs = rawTs ? (Date.parse(rawTs) || 0) : 0;
      }
      const c = swimlaneColForTask(t);
      if (c && grouped[c]) grouped[c].push(t);
    }
    const cmpByUpdatedDesc = (a, b) => {
      const pinDiff = (b.pinned ? 1 : 0) - (a.pinned ? 1 : 0);
      if (pinDiff !== 0) return pinDiff;
      const ua = a._sortUpdatedMs || 0;
      const ub = b._sortUpdatedMs || 0;
      if (ua !== ub) return ub - ua;
      return String(b.id || '').localeCompare(String(a.id || ''));
    };
    for (const k of Object.keys(grouped)) grouped[k].sort(cmpByUpdatedDesc);

    const renderedByCol = {};
    const renderedTasks = [];
    for (let i = 0; i < cols.length; i++) {
      const cid = cols[i].id;
      const list = cid === 'done' ? grouped[cid].slice(0, 30) : grouped[cid];
      renderedByCol[cid] = list;
      for (let j = 0; j < list.length; j++) renderedTasks.push(list[j]);
    }
    return { q, src, byId, filtered, cols, grouped, renderedByCol, renderedTasks };
  }

  function renderSwimlaneBoardInner(state) {
    const { q, src, byId, filtered, cols, grouped, renderedByCol } = state || buildSwimlaneBoardState();

    if (!filtered.length && (src !== 'all' || q)) {
      const srcNameMap = { all: '全部来源', dingtalk: '钉钉', dida365: '滴答', yunxiao: '云效', local: '本地' };
      const filterDesc = [src !== 'all' ? `来源「${srcNameMap[src] || src}」` : '', q ? `关键词「${q}」` : ''].filter(Boolean).join(' + ');
      return `
        <div class="sm-swim-empty-state">
          <div class="sm-swim-empty-title">当前筛选（${esc(filterDesc)}）下暂无任务</div>
          <div class="sm-muted">可重置筛选查看全部任务，或点击下方「极速捕获」快速创建一条本地任务。</div>
          <div style="display:flex;gap:8px;margin-top:4px">
            <button type="button" class="btn primary sm-mini-btn" data-sm-swim-reset="1">重置为全部来源</button>
            <button type="button" class="btn sm-mini-btn" data-sm-open-qc="1">${SM_ICONS.zap}<span>极速捕获</span></button>
          </div>
        </div>`;
    }

    const nowD = new Date();
    const todayStart = new Date(nowD.getFullYear(), nowD.getMonth(), nowD.getDate()).getTime();
    const todayEnd = todayStart + 86400000;
    const yrPrefix = `${nowD.getFullYear()}-`;
    const compactDue = raw => String(raw || '').trim().replace(yrPrefix, '').replace(/\s+(?:23:59|00:00)(?::00)?$/, '');

    return cols.map(col => {
      const list = renderedByCol[col.id];
      const total = grouped[col.id].length;
      const cardsHtml = list.length ? list.map(t => {
        const dep = t.dependsOnTaskId ? byId.get(t.dependsOnTaskId) : null;
        const fileCnt = getTaskFileCount(t);
        const dueMs = t.due ? Date.parse(String(t.due).replace(' ', 'T')) : NaN;
        const isOd = col.id !== 'done' && Number.isFinite(dueMs) && dueMs < todayStart;
        const isTd = col.id !== 'done' && !isOd && (String(t.due || '').includes('今日') || (Number.isFinite(dueMs) && dueMs >= todayStart && dueMs < todayEnd));
        const dueChip = (t.due && col.id !== 'done')
          ? `<span class="sm-badge-pill ${isOd ? 'danger' : isTd ? 'warn' : ''}" title="截止：${esc(t.due)}">${isOd ? '逾期 ' : ''}${esc(compactDue(t.due))}</span>`
          : '';
        const reqStr = String(t.sourceRequester || '').trim();
        const rawProj = String(t.sourceProject || t.srcLbl || '本地').trim();
        const projStr = isDidaPluginEnabled() ? rawProj : rawProj.replace(/钉钉→滴答/g, '钉钉');
        const showReq = reqStr && reqStr !== projStr;
        const spProg = (Array.isArray(t.splitChildren) && t.splitChildren.length && typeof C()?.getTaskSplitProgress === 'function')
          ? C().getTaskSplitProgress(t)
          : null;
        return `
          <div class="sm-swim-card" draggable="true" data-sm-swim-card="${esc(t.id)}" data-sm-swim-col="${col.id}">
            <div style="display:flex;align-items:flex-start;gap:6px">
              <i class="s-dot ${t.st === 'review' ? 'review' : statusDotClass(t.st)}" style="margin-top:5px;flex-shrink:0"></i>
              <div class="sm-swim-card-title" title="${esc(t.title)}">${esc(t.title)}</div>
            </div>
            <div class="sm-swim-card-meta">
              <span class="sm-badge-pill">${esc(projStr)}</span>
              ${t.bayName && col.id !== 'inbox' ? `<span class="sm-badge-pill accent">${esc(t.bayName)}</span>` : ''}
              ${window.StarHelmSync?.renderRemoteHostBadge?.(t, C()?.ui?.snap, { compact: true }) || ''}
              ${spProg ? `<span class="sm-badge-pill ok">已拆 ${spProg.done}/${spProg.total}</span>` : ''}
              ${t.st === 'failed' ? '<span class="sm-badge-pill danger">执行失败</span>' : ''}
              ${showReq ? `<span class="sm-swim-req" title="提出人：${esc(reqStr)}">${esc(reqStr)}</span>` : ''}
              ${dueChip}
              ${(t.sec > 0 || t.st === 'running') ? `<span data-sm-swim-sec="${esc(t.id)}" style="display:${t.sec > 0 ? 'inline-flex' : 'none'};align-items:center;gap:3px">${SM_ICONS.clock}<span data-sm-swim-sec-val="${esc(t.id)}">${t.sec > 0 ? esc(fmtDur(t.sec)) : ''}</span></span>` : ''}
              ${fileCnt > 0 ? `<span style="display:inline-flex;align-items:center;gap:3px">${SM_ICONS.edit}${fileCnt} 文件</span>` : ''}
              ${t.dependsOnTaskId ? `<span class="sm-badge-pill warn" title="依赖：${esc(dep?.title || t.dependsOnTaskId)}">${SM_ICONS.link}依赖前置</span>` : ''}
              ${t.reworkCount > 0 ? `<span class="sm-badge-pill warn">↺ 返工 ${t.reworkCount}</span>` : ''}
              ${t.sourceChanged ? `<span class="sm-badge-pill warn">● 来源更新</span>` : ''}
              ${t.crossReviewStatus === 'issues' ? `<span class="sm-badge-pill danger">复审待修</span>` : ''}
              ${t.crossReviewStatus === 'passed' ? `<span class="sm-badge-pill ok">复审 ✓</span>` : ''}
            </div>
            ${t.st === 'failed' && t.lastError ? `<div class="sm-swim-err" title="${esc(t.lastError)}">${esc(String(t.lastError).replace(/\s+/g, ' ').slice(0, 88))}</div>` : ''}
          </div>`;
      }).join('') : `<div class="sm-empty">拖拽至此列</div>`;

      return `
        <div class="sm-swim-col${total === 0 ? ' is-empty' : ''}" data-sm-swim-drop="${col.id}">
          <div class="sm-swim-col-hd">
            <span style="display:inline-flex;align-items:center;gap:6px;white-space:nowrap"><i class="s-dot ${col.dot}${total > 0 && (col.id === 'active' || col.id === 'gate') ? ' pulse' : ''}"></i>${esc(col.title)}</span>
            <span class="sm-badge-pill">${total}</span>
          </div>
          <div class="sm-swim-col-body">${cardsHtml}</div>
        </div>`;
    }).join('');
  }

  function renderSwimlanePanel(stage) {
    const target = stage || $('#mainStage');
    if (!target) return;
    window.StarHelmPTY?.unmountAll?.();
    const activeTasks = getTasks().filter(t => t.st !== 'archived');
    const reviewCnt = activeTasks.filter(t => t.st === 'review').length;
    const srcCounts = {
      all: activeTasks.length,
      dingtalk: activeTasks.filter(t => t.source === 'dingtalk_dida').length,
      dida365: activeTasks.filter(t => t.source === 'dida365').length,
      yunxiao: activeTasks.filter(t => t.source === 'yunxiao').length,
      local: activeTasks.filter(t => t.source === 'local').length,
    };
    const didaOn = isDidaPluginEnabled();
    const yxOn = isYunxiaoPluginEnabled();
    if (!didaOn && S.swimSource === 'dida365') S.swimSource = 'all';
    if (!yxOn && S.swimSource === 'yunxiao') S.swimSource = 'all';
    const sources = [
      { id: 'all', lbl: '全部来源' },
      { id: 'dingtalk', lbl: '钉钉' },
      ...(didaOn ? [{ id: 'dida365', lbl: '滴答' }] : []),
      ...(yxOn ? [{ id: 'yunxiao', lbl: '云效' }] : []),
      { id: 'local', lbl: '本地' },
    ];
    const boardState = buildSwimlaneBoardState(activeTasks);
    const boardSig = `${S.swimSource}|${boardState.q}|${didaOn ? 1 : 0}|${reviewCnt}|${boardState.grouped.done.length}|${boardState.renderedTasks.map(t => {
      const rh = window.StarHelmSync?.getRemoteHostBadgeInfo?.(t, C()?.ui?.snap);
      const rhSig = rh ? `${rh.kind}:${rh.hostId}:${rh.hostName}:${rh.online ? 1 : 0}:${rh.reachable ? 1 : 0}` : '';
      return `${t.id}:${t.st}:${t.pinned ? 1 : 0}:${t.title || ''}:${t.due || ''}:${t.bayName || ''}:${t.updatedAt || ''}:${t.reworkCount || 0}:${t.sourceChanged ? 1 : 0}:${t.crossReviewStatus || ''}:${getTaskFileCount(t)}:${(t.splitChildren || []).length}:${t.dependsOnTaskId || ''}:${rhSig}`;
    }).join(',')}`;
    const existingBoard = $('#smSwimBoard', target);
    if (existingBoard && target.querySelector('#smSwimWrap')) {
      if (existingBoard.dataset.smSwimSig !== boardSig) {
        if (S.swimDragId) {
          S.swimDeferredRender = true;
          return;
        }
        const savedScrollTops = new Map();
        existingBoard.querySelectorAll('.sm-swim-col[data-sm-swim-drop]').forEach(col => {
          const body = col.querySelector('.sm-swim-col-body');
          if (body && body.scrollTop > 0) savedScrollTops.set(col.dataset.smSwimDrop, body.scrollTop);
        });
        existingBoard.dataset.smSwimSig = boardSig;
        existingBoard.innerHTML = renderSwimlaneBoardInner(boardState);
        if (savedScrollTops.size) {
          existingBoard.querySelectorAll('.sm-swim-col[data-sm-swim-drop]').forEach(col => {
            const top = savedScrollTops.get(col.dataset.smSwimDrop);
            if (top) {
              const body = col.querySelector('.sm-swim-col-body');
              if (body) body.scrollTop = top;
            }
          });
        }
      } else {
        for (let i = 0; i < activeTasks.length; i++) {
          const t = activeTasks[i];
          if (!(t.sec > 0 || t.st === 'running')) continue;
          const secEl = existingBoard.querySelector(`[data-sm-swim-sec="${CSS.escape(t.id)}"]`);
          if (!secEl) continue;
          if (t.sec > 0) {
            if (secEl.style.display === 'none') secEl.style.display = 'inline-flex';
            const valEl = secEl.querySelector('[data-sm-swim-sec-val]');
            const nextTxt = fmtDur(t.sec);
            if (valEl && valEl.textContent !== nextTxt) valEl.textContent = nextTxt;
          }
        }
      }
      $$('[data-sm-swim-src]', target).forEach(b => {
        const sid = b.dataset.smSwimSrc;
        const meta = sources.find(x => x.id === sid);
        if (meta) b.textContent = `${meta.lbl} ${srcCounts[sid] ?? 0}`;
        b.classList.toggle('active', S.swimSource === sid);
      });
      const batchBtn = $('#smSwimBatchBtn', target);
      if (batchBtn) {
        batchBtn.innerHTML = `${SM_ICONS.check}<span>批量验收${reviewCnt ? ` (${reviewCnt})` : ''}</span>`;
        batchBtn.disabled = reviewCnt === 0;
      }
      return;
    }

    target.innerHTML = `
      <div class="sm-swim-wrap" id="smSwimWrap">
        <div class="sm-swim-bar">
          <div class="sm-swim-filters">
            <input id="smSwimSearch" class="native-input" style="width:210px;height:28px" value="${esc(S.swimSearch)}" placeholder="筛选任务标题、项目、标签…" data-sm-swim-search="1" />
            ${sources.map(s => `<button type="button" class="chip-toggle${S.swimSource === s.id ? ' active' : ''}" data-sm-swim-src="${s.id}">${s.lbl} ${srcCounts[s.id] ?? 0}</button>`).join('')}
          </div>
          <div class="sm-swim-filters">
            <button type="button" class="btn sm-mini-btn" data-sm-open-qc="1">${SM_ICONS.zap}<span>极速捕获</span></button>
            <button type="button" class="btn sm-mini-btn" id="smSwimBatchBtn" data-sm-open-batch-close="1"${reviewCnt === 0 ? ' disabled' : ''}>${SM_ICONS.check}<span>批量验收${reviewCnt ? ` (${reviewCnt})` : ''}</span></button>
            <button type="button" class="btn sm-mini-btn" data-sm-open-wt-clean="1">${SM_ICONS.clean}<span>工作区大扫除</span></button>
          </div>
        </div>
        <div class="sm-swim-board" id="smSwimBoard" data-sm-swim-sig="${esc(boardSig)}">${renderSwimlaneBoardInner(boardState)}</div>
      </div>`;
  }

  async function handleSwimlaneDrop(taskId, targetCol) {
    const core = C();
    const t = getTaskById(taskId);
    if (!t || !core) return;
    const fromCol = swimlaneColForTask(t);
    if (fromCol === targetCol) return;

    if (targetCol === 'active') {
      if (fromCol === 'inbox') {
        core.openDispatchModal([t.id]);
      } else {
        toast('该任务当前无法直接拖入执行中，请先回到待派发或继续当前会话', 'warn');
      }
      return;
    }
    if (targetCol === 'done') {
      core.openCloseTaskModal(t, { mode: fromCol === 'review' ? 'accept' : 'close' });
      return;
    }
    if (targetCol === 'inbox') {
      await core.runGuardedAction('sm:swimReset:' + t.id, null, async () => {
        try {
          const action = t.st === 'archived' ? 'unarchiveTask' : 'resetTaskToInbox';
          const payload = action === 'unarchiveTask' ? { taskId: t.id, targetStatus: 'inbox', lean: true } : { taskId: t.id, lean: true };
          const res = await callBackend(action, payload);
          if (res) applyLeanRes(res);
          toast(`已将「${t.title}」移回待派发`);
        } catch (err) {
          toast('移回待派发失败：' + errMsg(err), 'warn');
        }
      });
      return;
    }
    if (targetCol === 'gate') {
      toast('「待拍板」由智能体运行时触发，无需手动拖入', 'warn');
      return;
    }
    if (targetCol === 'review') {
      toast('请先派发智能体执行完成后进入「待验收」', 'warn');
    }
  }

  /* ========================================================================
     #1/#13/#15/#22 Inbox Smart Strip
     ======================================================================== */

  function renderInboxSmartStrip(t) {
    if (!t) return '';
    const depTask = t.dependsOnTaskId ? getTaskById(t.dependsOnTaskId) : null;
    const pf = S.inboxPfByTask[t.id] || null;
    const pfLoading = Boolean(S.inboxPfLoading[t.id]);
    const showDepPicker = S.depPickerTaskId === t.id;
    const candidates = getTasks().filter(x => x.id !== t.id && x.st !== 'archived' && x.st !== 'done');

    let depPickerHtml = '';
    if (showDepPicker) {
      depPickerHtml = `
        <div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap;padding-top:4px;border-top:1px dashed var(--line)">
          <select id="smInboxDepSel" class="native-sel" style="height:26px;font-size:11.5px;max-width:260px">
            <option value="">无前置依赖</option>
            ${candidates.map(c => `<option value="${esc(c.id)}"${c.id === t.dependsOnTaskId ? ' selected' : ''}>[${esc(statusLabel(c.st))}] ${esc(c.title.slice(0, 38))}</option>`).join('')}
          </select>
          <label style="display:inline-flex;align-items:center;gap:4px;font-size:11.5px;color:var(--text-2);cursor:pointer">
            <input type="checkbox" id="smInboxDepAuto"${t.autoDispatchOnDep !== false ? ' checked' : ''} />
            <span>前置完结后自动派发</span>
          </label>
          <button type="button" class="btn primary sm-mini-btn" data-sm-save-dep="${esc(t.id)}">保存依赖</button>
          <button type="button" class="btn sm-mini-btn" data-sm-toggle-dep="">取消</button>
        </div>`;
    }

    let pfHtml = '';
    if (pf) {
      const cls = pf.clarityLevel === 'good' ? 'ok' : (pf.clarityLevel === 'warn' ? 'warn' : 'danger');
      pfHtml = `
        <div style="display:flex;flex-direction:column;gap:5px;padding-top:6px;border-top:1px dashed var(--line)">
          <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap">
            <span class="sm-badge-pill ${cls}">需求清晰度 ${Number(pf.clarityScore || 0)}/100</span>
            ${pf.suggestedRepo ? `<span class="sm-muted">推荐仓库：${esc(pf.suggestedRepo)}</span>` : ''}
            ${pf.followUpDraft ? `<button type="button" class="btn sm-mini-btn" data-sm-followup-dt="${esc(t.id)}" data-sm-followup-src="inbox">${SM_ICONS.msg}<span>生成钉钉追问</span></button>` : ''}
            <button type="button" class="btn sm-mini-btn" style="margin-left:auto" data-sm-inbox-pf-close="${esc(t.id)}">收起</button>
          </div>
          ${(pf.issues || []).length ? `<ul style="margin:0;padding-left:16px;font-size:11.5px;color:var(--text-2);line-height:1.5">${pf.issues.map(x => `<li>${mdInline(x, t.id, { plain: true })}</li>`).join('')}</ul>` : '<div class="sm-muted">需求描述关键信息完整，可直接派发。</div>'}
        </div>`;
    }

    const splitOrigin = C()?.isOwnTaskSplitChild?.(t) ? (C()?.getTaskSplitOrigin?.(t) || null) : null;
    const splitChildCnt = C()?.getTaskSplitChildCount ? C().getTaskSplitChildCount(t) : (Array.isArray(t.splitChildren) ? t.splitChildren.length : 0);
    const isSplitReviewed = Boolean(t.splitReviewed && splitChildCnt === 0 && !splitOrigin);
    const originChipHtml = splitOrigin
      ? (splitOrigin.parentTaskId
        ? `<button type="button" class="sm-split-origin-chip is-link" data-sm-jump-task="${esc(splitOrigin.parentTaskId)}" title="${esc(`该任务由原需求拆分而来${splitOrigin.parentTitle ? `：${splitOrigin.parentTitle}` : ''} · 点击跳回原需求`)}">↳ ${splitOrigin.parentSerial ? `拆自 ${esc(splitOrigin.parentSerial)}` : '来自拆单'}</button>`
        : splitOrigin.parentUrl
          ? `<button type="button" class="sm-split-origin-chip is-link" data-open-url="${esc(splitOrigin.parentUrl)}" title="${esc(`该任务由原需求拆分而来${splitOrigin.parentTitle ? `：${splitOrigin.parentTitle}` : ''} · 点击打开原需求`)}">↳ ${splitOrigin.parentSerial ? `拆自 ${esc(splitOrigin.parentSerial)}` : '来自拆单'} ↗</button>`
          : `<span class="sm-split-origin-chip" title="${esc(`该任务由原需求拆分而来${splitOrigin.parentTitle ? `：${splitOrigin.parentTitle}` : ''}`)}">↳ ${splitOrigin.parentSerial ? `拆自 ${esc(splitOrigin.parentSerial)}` : '来自拆单'}</span>`)
      : '';
    const splitReviewedHtml = isSplitReviewed
      ? `<span class="sm-split-skip-chip" title="${esc(t.splitReviewNote || '已标记不拆，直接使用原需求单开发')}">✓ 不拆<button type="button" data-sm-split-reviewed="${esc(t.id)}" data-sm-reviewed="0" title="撤销「不拆」标记，恢复为未拆分">×</button></span>`
      : (!splitOrigin && splitChildCnt === 0
          ? `<button type="button" class="btn sm-mini-btn" data-sm-split-reviewed="${esc(t.id)}" data-sm-reviewed="1" data-sm-reviewed-note="仅本人开发，直接用原需求单" title="无需拆子单（如仅需本人开发）时直接标记「不拆」，用原需求单开发，可随时撤销">${SM_ICONS.check}<span>不拆</span></button>`
          : '');
    const splitBtnLabel = splitOrigin
      ? (splitChildCnt > 0 ? `细拆 (${splitChildCnt})` : '细拆')
      : (splitChildCnt > 0 ? `继续拆 (${splitChildCnt})` : '拆单');
    const splitBtnTitle = splitOrigin
      ? '该任务已由原需求拆分而来，通常无需重复拆单；如确需进一步细拆仍可点击'
      : (splitChildCnt > 0 ? `已拆出 ${splitChildCnt} 条子单，点击可补充拆解` : (isSplitReviewed ? '已标记不拆，如需要仍可打开 AI 智能拆单' : 'AI 智能拆单：识别 APP / 算法 / 后端职能并拆分云效子单'));

    return `
      <div class="sm-inbox-strip" data-sm-inbox-strip="${esc(t.id)}">
        <div class="sm-inbox-strip-row">
          <span class="sm-muted" style="font-weight:600">智能预检</span>
          ${originChipHtml}
          <button type="button" class="btn sm-mini-btn${(splitOrigin || isSplitReviewed) ? ' is-split-secondary' : ''}" data-sm-open-split="${esc(t.id)}" title="${esc(splitBtnTitle)}">${SM_ICONS.spark}<span>${esc(splitBtnLabel)}</span></button>
          ${t.source === 'yunxiao' && t.externalId && !splitOrigin && splitChildCnt === 0 ? `<button type="button" class="btn sm-mini-btn" data-sm-split-sync-yx="${esc(t.id)}" title="从云效同步该需求下已有的 SUB 子单（不重复建单）"${S.splitRefreshing[t.id] ? ' disabled' : ''}>${SM_ICONS.refresh}<span>${S.splitRefreshing[t.id] ? '同步中…' : '同步云效子单'}</span></button>` : ''}
          ${splitReviewedHtml}
          <button type="button" class="btn sm-mini-btn" data-sm-inbox-preflight="${esc(t.id)}" title="AI 需求体检：检查清晰度与缺失信息"${pfLoading ? ' disabled' : ''}>${pfLoading ? '体检中…' : `${SM_ICONS.search}<span>体检</span>`}</button>
          <button type="button" class="btn sm-mini-btn" data-sm-toggle-dep="${esc(t.id)}" title="设置前置依赖任务与自动接力">${SM_ICONS.link}<span>依赖</span></button>
          ${t.dependsOnTaskId ? `
            <span class="sm-badge-pill accent" title="${esc(depTask?.title || t.dependsOnTaskId)}">
              前置：${esc((depTask?.title || t.dependsOnTaskId).slice(0, 22))}${t.autoDispatchOnDep ? ' · 自动接力' : ''}
              <button type="button" style="border:none;background:none;color:inherit;cursor:pointer;padding:0 2px" data-sm-clear-dep="${esc(t.id)}" title="清除依赖">✕</button>
            </span>` : ''}
        </div>
        ${depPickerHtml}
        ${pfHtml}
      </div>`;
  }

  /* ========================================================================
     #1/#3/#13/#15/#20/#22 Dispatch Preflight Smart Slot
     ======================================================================== */

  function renderPreflightSlotHTML(taskId, report, loading) {
    const t = getTaskById(taskId);
    const otherTasks = getTasks().filter(x => x.id !== taskId && x.st !== 'archived' && x.st !== 'done');
    const st = S.pfState;

    let reportHtml = '';
    if (loading && !report) {
      reportHtml = `<div class="sm-muted">正在执行派发前体检（需求清晰度、冲突雷达、历史经验与避坑规范）…</div>`;
    } else if (report) {
      const score = Number(report.clarityScore || 0);
      const lvl = report.clarityLevel || (score >= 75 ? 'good' : score >= 45 ? 'warn' : 'sparse');
      const badgeCls = lvl === 'good' ? 'ok' : (lvl === 'warn' ? 'warn' : 'danger');
      const curRepo = normalizePreflightRepo($('#pfRepo')?.value || '');
      const showRepoSuggest = report.suggestedRepo && report.suggestedRepo !== curRepo;

      const issuesHtml = (report.issues || []).length
        ? `<div style="display:flex;flex-direction:column;gap:4px">
            <ul style="margin:0;padding-left:16px;font-size:11.5px;color:var(--text-2);line-height:1.48">
              ${report.issues.map(i => `<li>${mdInline(i, taskId, { plain: true })}</li>`).join('')}
            </ul>
            ${report.followUpDraft ? `<div><button type="button" class="btn sm-mini-btn" data-sm-followup-dt="${esc(taskId)}" data-sm-followup-src="pf">${SM_ICONS.msg}<span>生成钉钉追问</span></button></div>` : ''}
          </div>`
        : '';

      const conflictsHtml = (report.conflicts || []).length
        ? `<div style="display:flex;flex-direction:column;gap:6px">
            <div class="sm-sec-title" style="color:var(--danger)">${SM_ICONS.warn}<span>工作区冲突雷达（${report.conflicts.length}）</span></div>
            ${report.conflicts.map(c => `
              <div class="sm-conflict-card ${c.severity === 'medium' ? 'medium' : 'high'}">
                <div style="display:flex;align-items:center;justify-content:space-between;gap:6px;flex-wrap:wrap">
                  <strong style="font-size:11.5px;color:var(--text-1)">与「${esc(c.otherTaskTitle || c.otherTaskId)}」存在冲突</strong>
                  <span class="sm-badge-pill ${c.severity === 'medium' ? 'warn' : 'danger'}">${c.severity === 'medium' ? '中风险' : '高风险'}</span>
                </div>
                <div class="sm-muted" style="color:var(--text-2)">${mdInline(c.message, taskId, { plain: true })}</div>
                ${(c.overlapFiles || []).length ? `<div class="sm-muted">重叠文件：${esc(c.overlapFiles.slice(0, 4).join(', '))}</div>` : ''}
                <div style="display:flex;gap:6px;flex-wrap:wrap">
                  <button type="button" class="btn sm-mini-btn${st.useWorktree ? ' primary' : ''}" data-sm-pf-action-wt="1">切独立 Worktree</button>
                  <button type="button" class="btn sm-mini-btn${st.dependsOnTaskId === c.otherTaskId ? ' primary' : ''}" data-sm-pf-action-dep="${esc(c.otherTaskId)}">设为后置依赖</button>
                </div>
              </div>`).join('')}
          </div>`
        : '';

      const lessonsHtml = (report.lessons || []).length
        ? `<div style="display:flex;flex-direction:column;gap:4px">
            <div class="sm-sec-title">${SM_ICONS.shield}<span>自动注入质量避坑规范（${report.lessons.length}）</span></div>
            ${report.lessons.slice(0, 4).map(l => `<div class="sm-muted" style="color:var(--text-2)">• <strong>${mdInline(l.title, '', { plain: true })}</strong>：${mdInline(l.rule, '', { plain: true })}</div>`).join('')}
          </div>`
        : '';

      const simHtml = (report.similarTasks || []).length
        ? `<div style="display:flex;flex-direction:column;gap:5px">
            <div class="sm-sec-title">${SM_ICONS.book}<span>相似历史交付参考（勾选注入上下文）</span></div>
            ${report.similarTasks.slice(0, 4).map(m => {
              const checked = st.referenceTaskIds.includes(m.taskId);
              const pct = m.score <= 1 ? Math.round(m.score * 100) : Math.round(m.score);
              return `
                <label style="display:flex;align-items:flex-start;gap:7px;font-size:11.5px;color:var(--text-2);cursor:pointer;padding:4px 6px;border-radius:6px;background:var(--surf-card);border:1px solid var(--line)">
                  <input type="checkbox" data-sm-pf-ref="${esc(m.taskId)}"${checked ? ' checked' : ''} style="margin-top:2px" />
                  <span style="flex:1;min-width:0">
                    <span style="display:flex;align-items:center;gap:6px;min-width:0">
                      <strong style="color:var(--text-1);min-width:0;flex:1;overflow:hidden;text-overflow:ellipsis;white-space:nowrap" title="${esc(m.title)}">${esc(m.title)}</strong>
                      <span class="sm-badge-pill" style="flex-shrink:0">匹配 ${pct}%</span>
                    </span>
                    ${m.summary ? `<div class="sm-muted" style="margin-top:2px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap">${esc(mdPlain(m.summary).slice(0, 90))}</div>` : ''}
                  </span>
                </label>`;
            }).join('')}
          </div>`
        : '';

      reportHtml = `
        <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap">
          <span class="sm-badge-pill ${badgeCls}">需求清晰度 ${score}/100</span>
          <div class="sm-clarity-track"><div class="sm-clarity-fill ${lvl}" style="width:${Math.max(4, Math.min(100, score))}%"></div></div>
          ${showRepoSuggest ? `<button type="button" class="btn sm-mini-btn" data-sm-pf-apply-repo="${esc(report.suggestedRepo)}">采用推荐仓库</button>` : ''}
          <button type="button" class="btn sm-mini-btn" data-sm-open-split="${esc(taskId)}">${SM_ICONS.spark}<span>AI 拆解子任务</span></button>
        </div>
        ${issuesHtml}
        ${conflictsHtml}
        ${lessonsHtml}
        ${simHtml}`;
    } else {
      reportHtml = `<div class="sm-muted">暂无预检数据 ${t ? `<button type="button" class="btn sm-mini-btn" data-sm-open-split="${esc(taskId)}">${SM_ICONS.spark}<span>AI 拆解子任务</span></button>` : ''}</div>`;
    }

    return `
      <div class="sm-pf-box" data-sm-pf-task="${esc(taskId)}">
        <div class="sm-sec-hd">
          <span class="sm-sec-title">${SM_ICONS.search}<span>智能派发体检</span></span>
          <span class="sm-muted">${report?.engine ? esc(report.engine) : ''}</span>
        </div>
        ${reportHtml}
        <div style="display:flex;align-items:center;gap:10px;flex-wrap:wrap;padding-top:6px;border-top:1px solid var(--line)">
          <div style="display:inline-flex;align-items:center;gap:5px">
            <span class="sm-muted">前置依赖</span>
            <select id="smPfDepSel" class="native-sel" style="height:26px;font-size:11.5px;max-width:210px">
              <option value="">无前置依赖</option>
              ${otherTasks.map(o => `<option value="${esc(o.id)}"${st.dependsOnTaskId === o.id ? ' selected' : ''}>[${esc(statusLabel(o.st))}] ${esc(o.title.slice(0, 28))}</option>`).join('')}
            </select>
          </div>
          <label style="display:inline-flex;align-items:center;gap:5px;font-size:11.5px;color:var(--text-2);cursor:${st.dependsOnTaskId ? 'pointer' : 'not-allowed'};opacity:${st.dependsOnTaskId ? '1' : '0.48'}" title="${st.dependsOnTaskId ? '前置依赖任务完成后自动触发派发' : '请先在左侧选择前置依赖任务'}">
            <input type="checkbox" id="smPfDepAuto"${st.autoDispatchOnDep ? ' checked' : ''}${st.dependsOnTaskId ? '' : ' disabled'} />
            <span>前置完结后自动派发</span>
          </label>
          ${(C()?.canFeature ? C().canFeature('gitWorkbench') : true) ? (() => {
            const pfRepoEl = $('#pfRepo');
            const pfSelOpt = pfRepoEl && pfRepoEl.selectedIndex >= 0 ? pfRepoEl.options[pfRepoEl.selectedIndex] : null;
            const hasPfRepo = pfRepoEl
              ? (Boolean(normalizePreflightRepo(pfRepoEl.value)) && pfSelOpt?.dataset?.git === '1')
              : Boolean(normalizePreflightRepo(t?.repoPath ?? '') && t?.isCodeTask);
            return `
          <label style="display:inline-flex;align-items:center;gap:5px;font-size:11.5px;color:var(--text-2);cursor:${hasPfRepo ? 'pointer' : 'not-allowed'};opacity:${hasPfRepo ? '1' : '0.48'}" title="${hasPfRepo ? '为本次任务创建独立 Git Worktree 隔离改动' : '仅选择代码仓库时支持独立 Worktree'}">
            <input type="checkbox" id="smPfUseWorktree"${hasPfRepo && st.useWorktree ? ' checked' : ''}${hasPfRepo ? '' : ' disabled'} />
            <span>切独立 Worktree</span>
          </label>
          <label style="display:inline-flex;align-items:center;gap:5px;font-size:11.5px;color:var(--text-2);cursor:pointer">
            <input type="checkbox" id="smPfAutoCrossReview"${st.autoCrossReview ? ' checked' : ''} />
            <span>交付前自动双视角复审</span>
          </label>`;
          })() : ''}
        </div>
      </div>`;
  }

  function normalizePreflightRepo(repoPath) {
    return repoPath === '__noncode__' ? '' : String(repoPath || '').trim();
  }

  function renderPreflightSmartSlot(taskIds) {
    const slot = $('#pfSmartSlot');
    if (!slot) return;
    const primaryId = Array.isArray(taskIds) && taskIds.length ? taskIds[0] : (C()?.ui?.pfOrder?.[0] || '');
    if (!primaryId) {
      slot.innerHTML = '';
      return;
    }
    const t = getTaskById(primaryId);
    if (S.pfTaskId !== primaryId) {
      S.pfTaskId = primaryId;
      S.pfRepoPath = '';
      S.pfLoading = false;
      S.pfState = {
        dependsOnTaskId: t?.dependsOnTaskId || '',
        autoDispatchOnDep: t ? t.autoDispatchOnDep !== false : true,
        autoCrossReview: Boolean(t?.autoCrossReview ?? C()?.ui?.snap?.settings?.autoCrossReviewDefault),
        referenceTaskIds: [],
        useWorktree: false,
      };
    }
    const rawRepo = $('#pfRepo')?.value ?? t?.repoPath ?? '';
    const rp = normalizePreflightRepo(rawRepo);
    const cached = S.pfCache[`${primaryId}|${rp}`] || null;
    slot.innerHTML = renderPreflightSlotHTML(primaryId, cached, !cached);
    loadPreflightReport(primaryId, rp, false);
  }

  async function loadPreflightReport(taskId, repoPath, force = false) {
    const slot = $('#pfSmartSlot');
    if (!taskId) return null;
    const rawRepo = repoPath !== undefined ? repoPath : ($('#pfRepo')?.value || '');
    const rp = normalizePreflightRepo(rawRepo);
    const key = `${taskId}|${rp}`;
    if (!force && S.pfTaskId === taskId && S.pfRepoPath === rp && (S.pfLoading || S.pfCache[key])) {
      return S.pfCache[key] || null;
    }
    if (!force && S.pfCache[key]) {
      setBoundedCache(S.pfCache, key, S.pfCache[key], 30);
      S.pfTaskId = taskId;
      S.pfRepoPath = rp;
      S.pfLoading = false;
      if (slot && $('#dispatchModal')?.classList.contains('open')) {
        slot.innerHTML = renderPreflightSlotHTML(taskId, S.pfCache[key], false);
      }
      return S.pfCache[key];
    }
    const seq = ++S.pfSeq;
    S.pfTaskId = taskId;
    S.pfRepoPath = rp;
    S.pfLoading = true;
    try {
      const report = await callBackend('analyzeTaskPreflight', { taskId, repoPath: rp });
      if (S.pfSeq !== seq) return null;
      setBoundedCache(S.pfCache, key, report, 30);
      S.pfLoading = false;
      if (slot && $('#dispatchModal')?.classList.contains('open') && S.pfTaskId === taskId) {
        slot.innerHTML = renderPreflightSlotHTML(taskId, report, false);
      }
      return report;
    } catch (err) {
      if (S.pfSeq === seq) {
        S.pfLoading = false;
        if (slot && $('#dispatchModal')?.classList.contains('open') && S.pfTaskId === taskId) {
          slot.innerHTML = renderPreflightSlotHTML(taskId, null, false);
        }
      }
      return null;
    }
  }

  function collectPreflightExtras() {
    const depSel = $('#smPfDepSel');
    const depAuto = $('#smPfDepAuto');
    const crossCb = $('#smPfAutoCrossReview');
    const wtCb = $('#smPfUseWorktree');
    if (depSel) S.pfState.dependsOnTaskId = depSel.value || '';
    if (depAuto) S.pfState.autoDispatchOnDep = Boolean(depAuto.checked);
    if (crossCb) S.pfState.autoCrossReview = Boolean(crossCb.checked);
    if (wtCb) S.pfState.useWorktree = Boolean(wtCb.checked && !wtCb.disabled);
    const refCbs = $$('[data-sm-pf-ref]');
    if (refCbs.length) {
      S.pfState.referenceTaskIds = refCbs.filter(cb => cb.checked).map(cb => cb.dataset.smPfRef);
    }
    return {
      dependsOnTaskId: S.pfState.dependsOnTaskId || '',
      autoDispatchOnDep: Boolean(S.pfState.autoDispatchOnDep),
      autoCrossReview: Boolean(S.pfState.autoCrossReview),
      referenceTaskIds: [...(S.pfState.referenceTaskIds || [])],
      useWorktree: Boolean(S.pfState.useWorktree),
    };
  }

  /* ========================================================================
     #22 AI Task Split Modal
     ======================================================================== */

  const DEFAULT_SPLIT_ROLE_OPTIONS = [
    { value: 'app', label: 'APP 开发', owner: 'other', tone: 'app' },
    { value: 'algorithm', label: '算法支持', owner: 'other', tone: 'algo' },
    { value: 'backend_self', label: '后端（自己）', owner: 'self', tone: 'self' },
    { value: 'backend_other', label: '后端（其他服务）', owner: 'other', tone: 'other' },
    { value: 'frontend', label: '前端 / Web', owner: 'other', tone: 'fe' },
    { value: 'qa', label: '测试验收', owner: 'other', tone: 'qa' },
  ];
  const SPLIT_ROLE_TONES = ['app', 'algo', 'self', 'other', 'fe', 'qa', 'ops', 'data'];

  function getSplitRoleOptions() {
    const snapSettings = C()?.ui?.snap?.settings;
    const raw = (snapSettings && Array.isArray(snapSettings.splitRoles) && snapSettings.splitRoles.length)
      ? snapSettings.splitRoles
      : (Array.isArray(S.splitProposal?.splitRoles) && S.splitProposal.splitRoles.length ? S.splitProposal.splitRoles : null);
    if (!raw) return DEFAULT_SPLIT_ROLE_OPTIONS;
    const out = [];
    const seen = new Set();
    for (const r of raw) {
      if (!r) continue;
      const val = String(r.id || r.value || '').trim().toLowerCase();
      const lbl = String(r.label || '').trim();
      if (!val || !lbl || seen.has(val)) continue;
      seen.add(val);
      const owner = (r.ownerScope || r.owner) === 'self' ? 'self' : 'other';
      const tone = SPLIT_ROLE_TONES.includes(String(r.tone || '').toLowerCase())
        ? String(r.tone).toLowerCase()
        : SPLIT_ROLE_TONES[out.length % SPLIT_ROLE_TONES.length];
      out.push({ value: val, label: lbl, owner, tone });
    }
    return out.length ? out : DEFAULT_SPLIT_ROLE_OPTIONS;
  }

  function splitRoleMeta(role) {
    const k = String(role || '').toLowerCase();
    const list = getSplitRoleOptions();
    const hit = list.find(r => r.value === k) || DEFAULT_SPLIT_ROLE_OPTIONS.find(r => r.value === k);
    if (hit) return hit;
    return { value: k || 'backend_self', label: k ? role : '后端（自己）', owner: 'other', tone: 'other' };
  }

  function getSplitMemberProfiles() {
    const snapSettings = C()?.ui?.snap?.settings;
    // Authoritative when snapshot settings are loaded so clearing all profiles to [] never resurrects stale proposal copies.
    const raw = snapSettings
      ? (Array.isArray(snapSettings.splitMemberProfiles) ? snapSettings.splitMemberProfiles : [])
      : (Array.isArray(S.splitProposal?.splitMemberProfiles) ? S.splitProposal.splitMemberProfiles : []);
    return raw.filter(p => p && (p.name || p.id));
  }

  function hasSubConstraint(prop) {
    const types = Array.isArray(prop?.workitemTypes) ? prop.workitemTypes : [];
    return types.some(x => x && x.subCompatible === true);
  }

  function getSplitTypesForCat(prop, cat) {
    const types = Array.isArray(prop?.workitemTypes) ? prop.workitemTypes : [];
    const want = cat === 'Req' ? 'Req' : (cat === 'Bug' ? 'Bug' : 'Task');
    const list = types.filter(x => x && x.id && x.category === want);
    if (!hasSubConstraint(prop)) return list;
    return [...list].sort((a, b) => Number(Boolean(b.subCompatible)) - Number(Boolean(a.subCompatible)));
  }

  function resolveSplitTypeForCat(prop, cat, preferredId) {
    const types = Array.isArray(prop?.workitemTypes) ? prop.workitemTypes : [];
    const want = cat === 'Req' ? 'Req' : (cat === 'Bug' ? 'Bug' : 'Task');
    if (preferredId) {
      const exact = types.find(x => x && x.id === preferredId && x.category === want);
      if (exact) return { id: exact.id, name: exact.name || want };
    }
    const defId = want === 'Req' ? prop?.defaultReqTypeId : (want === 'Bug' ? prop?.defaultBugTypeId : prop?.defaultTaskTypeId);
    const defName = want === 'Req' ? '需求' : (want === 'Bug' ? '缺陷' : '任务');
    if (hasSubConstraint(prop)) {
      if (defId) {
        const dm = types.find(x => x && x.id === defId && x.category === want && x.subCompatible === true);
        if (dm) return { id: dm.id, name: dm.name || defName };
      }
      const subFirst = types.find(x => x && x.category === want && x.subCompatible === true);
      if (subFirst) return { id: subFirst.id, name: subFirst.name || defName };
    }
    if (defId) {
      const m = types.find(x => x && x.id === defId);
      return { id: defId, name: m?.name || defName };
    }
    const found = types.find(x => x && x.category === want);
    return found ? { id: found.id, name: found.name } : { id: '', name: defName };
  }

  function isSplitTypeSubCompatible(prop, cat, wtId) {
    if (!hasSubConstraint(prop)) return true;
    const types = Array.isArray(prop?.workitemTypes) ? prop.workitemTypes : [];
    const resolved = resolveSplitTypeForCat(prop, cat, wtId);
    if (!resolved?.id) return false;
    const hit = types.find(x => x && x.id === resolved.id);
    return Boolean(hit && hit.subCompatible === true);
  }

  function formatSprintOptionLabel(sp) {
    if (!sp) return '';
    const st = String(sp.status || '').toUpperCase();
    const tag = st === 'DOING' ? '进行中' : (st === 'TODO' ? '未开始' : '');
    return tag ? `${sp.name}（${tag}）` : sp.name;
  }

  const SPLIT_LOCAL_ST_LBL = {
    inbox: '待派发', queued: '排队中', running: '执行中', needs_me: '待决策',
    paused: '已暂停', review: '待验收', done: '已完成', shelved: '已搁置',
    failed: '异常', cancelled: '已取消', archived: '已归档',
  };

  function renderSplitChildrenSection(t, opts = {}) {
    const directList = Array.isArray(t?.splitChildren) ? t.splitChildren : [];
    const inferredList = (t && typeof C()?.getInferredSplitChildren === 'function')
      ? C().getInferredSplitChildren(t)
      : [];
    const totalCount = directList.length + inferredList.length;
    const compact = Boolean(opts.compact);
    const canSyncYx = Boolean(t && t.source === 'yunxiao' && t.externalId);
    const isSplitChild = Boolean(t && C()?.getTaskSplitOrigin?.(t));
    const refreshing = Boolean(t && S.splitRefreshing[t.id]);
    if (!t || totalCount === 0) {
      if (!t || !canSyncYx || isSplitChild) return '';
      if (compact) {
        return `
          <div class="insp-sec sm-spc-sec">
            <div class="insp-hd">
              <span>已拆子单（0）</span>
              <div style="display:flex;gap:4px">
                <button type="button" class="sb-mini-act" data-sm-split-sync-yx="${esc(t.id)}" title="从云效拉取该需求已有的 SUB 子单"${refreshing ? ' disabled' : ''}>${refreshing ? '同步中…' : '同步云效子单'}</button>
                <button type="button" class="sb-mini-act" data-sm-open-split="${esc(t.id)}" title="打开 AI 智能拆单">+ 拆单</button>
              </div>
            </div>
          </div>`;
      }
      return `
        <div class="sheet-sec sm-spc-sec">
          <div class="sm-spc-hd">
            <h4><span>拆分子单</span></h4>
            <div style="display:flex;gap:6px;align-items:center">
              <button type="button" class="btn sm-mini-btn" data-sm-split-sync-yx="${esc(t.id)}" title="从云效同步该需求下已有的 SUB 子单（不重复建单）"${refreshing ? ' disabled' : ''}>${SM_ICONS.refresh}<span>${refreshing ? '同步中…' : '同步云效子单'}</span></button>
              <button type="button" class="btn sm-mini-btn" data-sm-open-split="${esc(t.id)}" title="AI 智能拆单">${SM_ICONS.spark}<span>AI 拆单</span></button>
            </div>
          </div>
        </div>`;
    }
    const yxCount = directList.filter(c => c.yunxiaoId).length;
    const directRowsHtml = directList.map((ch, idx) => {
      const rm = splitRoleMeta(ch.role);
      const isLocalStep = !ch.yunxiaoId && (!ch.role || ch.role === 'backend_self');
      const roleTagText = isLocalStep ? `步骤 #${idx + 1}` : (ch.roleLabel || rm.label);
      const linkedLocal = ch.localTaskId ? getTaskById(ch.localTaskId) : null;
      const localStLabel = ch.localTaskId
        ? (linkedLocal ? (SPLIT_LOCAL_ST_LBL[linkedLocal.st] || linkedLocal.st || '本地待办') : '本地已移除')
        : '';
      const stTxt = ch.yunxiaoStatus || localStLabel || (ch.syncError ? '建单失败' : '已记录');
      const stLow = stTxt.toLowerCase();
      const stCls = /完成|已关闭|已修复|done|closed/.test(stLow)
        ? 'ok'
        : (ch.syncError ? 'danger' : (/^(开发中|进行中|处理中|测试中|执行中|待验收|in.?progress)/.test(stLow) ? 'accent' : ''));
      const catTag = ch.workitemCategory === 'Req' ? '子需求' : '子任务';
      const relTag = ch.relationType === 'PARENT_CHILD' ? '父子关联' : (ch.relationType === 'ASSOCIATED' ? '关联工作项' : '');
      const deps = Array.isArray(ch.dependsOnLabels)
        ? ch.dependsOnLabels.filter(Boolean).map(d => (isLocalStep ? String(d).replace(/^\[后端（自己）\]\s*/, '') : d))
        : [];
      const canDismiss = Boolean(ch.syncError || !ch.yunxiaoId);
      return `
        <div class="sm-spc-row${compact ? ' is-compact' : ''}">
          <div class="sm-spc-top">
            <span class="sm-role-pill is-${rm.tone}">${esc(roleTagText)}</span>
            <strong class="sm-spc-title" title="${esc(ch.title)}">${esc(ch.title)}</strong>
            ${linkedLocal ? (window.StarHelmSync?.renderRemoteHostBadge?.(linkedLocal, C()?.ui?.snap, { compact: true }) || '') : ''}
            <span class="sm-badge-pill ${stCls}">${esc(stTxt)}</span>
            ${canDismiss ? `<button type="button" class="sm-spc-rm" data-sm-split-remove="${esc(ch.id)}" data-sm-split-parent="${esc(t.id)}" title="移除该条追踪记录">×</button>` : ''}
          </div>
          <div class="sm-spc-meta">
            <span>负责人：<strong>${esc(ch.assigneeName || (ch.ownerScope === 'self' ? '我自己' : '未指定'))}</strong></span>
            ${ch.yunxiaoId ? (() => {
              const serMatch = !ch.yunxiaoSerial && linkedLocal?.srcLbl ? String(linkedLocal.srcLbl).match(/\b([A-Za-z][A-Za-z0-9_-]{1,15}-\d+)\b/) : null;
              const linkLbl = ch.yunxiaoSerial || (serMatch ? serMatch[1] : '') || '云效单';
              const childUrl = ch.yunxiaoUrl
                || (linkedLocal ? (C()?.resolveTaskSourceUrl?.(linkedLocal) || linkedLocal.sourceUrl || '') : '')
                || (ch.yunxiaoProjectId ? `https://devops.aliyun.com/projex/project/${encodeURIComponent(ch.yunxiaoProjectId)}/workitem/${encodeURIComponent(ch.yunxiaoId)}` : '');
              return childUrl
                ? `<button type="button" class="sm-spc-link" data-open-url="${esc(childUrl)}" title="在云效打开该${catTag}">${esc(linkLbl)} ↗</button>`
                : `<span class="sm-spc-tag">${esc(linkLbl)}</span>`;
            })() : ''}
            ${relTag ? `<span class="sm-spc-tag">${esc(catTag)} · ${esc(relTag)}</span>` : ''}
            ${ch.sprintName ? `<span class="sm-spc-tag">${esc(ch.sprintName)}</span>` : ''}
            ${ch.localTaskId ? (linkedLocal ? `<button type="button" class="sm-spc-jump" data-jump-task="${esc(ch.localTaskId)}" title="跳转到星舵本地任务（${esc(localStLabel)}）">我的待办 →</button>` : `<span class="sm-spc-tag">本地任务已移除</span>`) : `<span class="sm-spc-tag is-collab">协作追踪</span>`}
          </div>
          ${ch.assigneeReason ? `<div class="sm-spc-assignee-reason"><span class="sm-split-local-only-tag">指派依据 · 仅本地</span><span>${esc(ch.assigneeReason)}</span></div>` : ''}
          ${deps.length ? `<div class="sm-spc-dep">前置依赖：${esc(deps.join('；'))}</div>` : ''}
          ${ch.syncError ? `<div class="sm-spc-err"><span>云效建单失败：${esc(ch.syncError)}</span><button type="button" class="btn sm-mini-btn" data-sm-split-retry="${esc(ch.id)}" data-sm-split-parent="${esc(t.id)}">重试</button></div>` : ''}
        </div>`;
    }).join('');
    const inferredRowsHtml = inferredList.map(tk => {
      const localStLabel = SPLIT_LOCAL_ST_LBL[tk.st] || tk.st || '本地待办';
      const stTxt = tk.sourceStatus || localStLabel;
      const stLow = String(stTxt).toLowerCase();
      const stCls = /完成|已关闭|已修复|done|closed/.test(stLow)
        ? 'ok'
        : (/^(开发中|进行中|处理中|测试中|执行中|待验收|in.?progress)/.test(stLow) ? 'accent' : '');
      const serMatch = tk.srcLbl ? String(tk.srcLbl).match(/\b([A-Za-z][A-Za-z0-9_-]{1,15}-\d+)\b/) : null;
      const ser = serMatch ? serMatch[1] : '';
      return `
        <div class="sm-spc-row is-inferred${compact ? ' is-compact' : ''}">
          <div class="sm-spc-top">
            <span class="sm-role-pill is-accent">关联子单</span>
            <strong class="sm-spc-title" title="${esc(tk.title)}">${esc(tk.title)}</strong>
            ${window.StarHelmSync?.renderRemoteHostBadge?.(tk, C()?.ui?.snap, { compact: true }) || ''}
            <span class="sm-badge-pill ${stCls}">${esc(stTxt)}</span>
          </div>
          <div class="sm-spc-meta">
            ${(tk.sourceAssignee || tk.assignee) ? `<span>负责人：<strong>${esc(tk.sourceAssignee || tk.assignee)}</strong></span>` : ''}
            ${(() => {
              const infUrl = C()?.resolveTaskSourceUrl?.(tk) || tk.sourceUrl || '';
              return infUrl
                ? `<button type="button" class="sm-spc-link" data-open-url="${esc(infUrl)}" title="在云效打开该关联子单">${esc(ser || '云效单')} ↗</button>`
                : (ser ? `<span class="sm-spc-tag">${esc(ser)}</span>` : '');
            })()}
            <span class="sm-spc-tag">跨端识别</span>
            <button type="button" class="sm-spc-jump" data-jump-task="${esc(tk.id)}" title="跳转到星舵本地任务（${esc(localStLabel)}）">我的待办 →</button>
          </div>
        </div>`;
    }).join('');
    const rowsHtml = directRowsHtml + inferredRowsHtml;
    const prog = (typeof C()?.getTaskSplitProgress === 'function')
      ? C().getTaskSplitProgress(t)
      : { total: totalCount, done: 0, remaining: totalCount, allDone: false };
    const pct = prog.total > 0 ? Math.round((prog.done / prog.total) * 100) : 0;
    const isOpenParent = t.st !== 'done' && t.st !== 'cancelled' && t.st !== 'archived';
    const progPillHtml = `<span class="sm-spc-prog-pill${prog.allDone ? ' is-ready' : ''}">${prog.allDone ? `✓ 全部 ${prog.total}/${prog.total} 已完成` : `已完成 ${prog.done}/${prog.total}`}</span>`;
    const progTrackHtml = `<div class="sm-spc-prog-track" aria-hidden="true"><div class="sm-spc-prog-fill${prog.allDone ? ' is-ready' : ''}" style="width:${pct}%"></div></div>`;
    const readyBarHtml = (!compact && prog.allDone && isOpenParent)
      ? `<div class="sm-spc-ready-bar" data-split-ready-bar="${esc(t.id)}">
          <span><strong>✓ 全部 ${prog.total} 条拆分子单已完成</strong>，核对联调结果后可直接完结父需求</span>
          <button type="button" class="btn primary is-cta-ok sm-mini-btn" data-open-close-task="${esc(t.id)}">${t.source === 'yunxiao' ? '✓ 验收并流转完结' : '✓ 验收并完结'}</button>
        </div>`
      : '';

    if (compact) {
      return `
        <div class="insp-sec sm-spc-sec">
          <div class="insp-hd">
            <span>已拆子单（${prog.done}/${prog.total}）</span>
            <div style="display:flex;gap:4px">
              ${(yxCount > 0 || canSyncYx) ? `<button type="button" class="sb-mini-act" data-sm-split-refresh="${esc(t.id)}" title="刷新云效子单状态并同步新增 SUB 子单"${refreshing ? ' disabled' : ''}>${refreshing ? '刷新中…' : '刷新'}</button>` : ''}
              <button type="button" class="sb-mini-act" data-sm-open-split="${esc(t.id)}" title="补充拆解更多子单">+ 拆单</button>
            </div>
          </div>
          ${progTrackHtml}
          <div class="sm-spc-list">${rowsHtml}</div>
        </div>`;
    }
    return `
      <div class="sheet-sec sm-spc-sec">
        <div class="sm-spc-hd">
          <h4><span>已拆分子单 · 协作追踪（${totalCount}）</span>${progPillHtml}</h4>
          <div style="display:flex;gap:6px;align-items:center">
            ${canSyncYx ? `<button type="button" class="btn sm-mini-btn" data-sm-split-sync-yx="${esc(t.id)}" title="从云效同步并关联已有 SUB 子单"${refreshing ? ' disabled' : ''}>${SM_ICONS.refresh}<span>${refreshing ? '同步中…' : '同步云效子单'}</span></button>` : ''}
            ${yxCount > 0 ? `<button type="button" class="btn sm-mini-btn" data-sm-split-refresh="${esc(t.id)}" title="拉取云效子单最新状态与负责人"${refreshing ? ' disabled' : ''}>${SM_ICONS.refresh}<span>${refreshing ? '刷新中…' : '刷新进度'}</span></button>` : ''}
            <button type="button" class="btn sm-mini-btn" data-sm-open-split="${esc(t.id)}" title="继续拆解补充子单">${SM_ICONS.spark}<span>继续拆</span></button>
          </div>
        </div>
        ${progTrackHtml}
        ${readyBarHtml}
        <div class="sm-spc-list">${rowsHtml}</div>
      </div>`;
  }

  function detectSplitDepCycles(items) {
    const inCycle = new Set();
    const list = Array.isArray(items) ? items : [];
    for (let i = 0; i < list.length; i++) {
      const seen = new Map();
      let cur = i;
      let step = 0;
      while (cur >= 0 && cur < list.length) {
        if (seen.has(cur)) {
          for (const [k, sIdx] of seen.entries()) {
            if (sIdx >= seen.get(cur)) inCycle.add(k);
          }
          break;
        }
        seen.set(cur, step++);
        const nxt = Number(list[cur]?.dependsOnIndex);
        if (!Number.isInteger(nxt) || nxt < 0 || nxt >= list.length || nxt === cur) break;
        cur = nxt;
      }
    }
    return inCycle;
  }

  function formatSplitDepOptionLabel(it, j, isReqMode) {
    const rawTitle = String(it?.title || '').trim();
    const shortTitle = rawTitle.length > 14 ? (rawTitle.slice(0, 14) + '…') : rawTitle;
    if (isReqMode) {
      const rm = splitRoleMeta(it?.role);
      const roleShort = rm.label.replace(/（.*?）/g, '');
      return shortTitle ? `#${j + 1} [${roleShort}] ${shortTitle}` : `#${j + 1} [${roleShort}]`;
    }
    return shortTitle ? `#${j + 1} ${shortTitle}` : `依赖子任务 #${j + 1}`;
  }

  function getSplitRoot() {
    return $('#smSplitWbRoot') || $('#taskSplitModal');
  }

  function syncSplitDepOptionLabels() {
    const root = getSplitRoot();
    if (!root) return;
    if (root.id === 'taskSplitModal' && !root.classList.contains('open')) return;
    const isReqMode = (S.splitMode || S.splitProposal?.mode || 'requirement') === 'requirement';
    root.querySelectorAll('select[data-sm-split-field="dependsOnIndex"]').forEach(sel => {
      const selfIdx = Number(sel.dataset.smSplitIdx);
      for (const opt of sel.options) {
        const j = Number(opt.value);
        if (Number.isInteger(j) && j >= 0 && j < S.splitItems.length && j !== selfIdx) {
          opt.textContent = formatSplitDepOptionLabel(S.splitItems[j], j, isReqMode);
        }
      }
    });
  }

  const SPLIT_AI_PREFS_KEY = 'starhelm.splitAiPrefs.v1';

  function loadSplitAiPrefs() {
    try {
      const raw = localStorage.getItem(SPLIT_AI_PREFS_KEY);
      if (!raw) return { station: '', subAgent: '', model: '', effort: '' };
      const p = JSON.parse(raw);
      return {
        station: typeof p?.station === 'string' ? p.station : '',
        subAgent: typeof p?.subAgent === 'string' ? p.subAgent : '',
        model: typeof p?.model === 'string' ? p.model : '',
        effort: typeof p?.effort === 'string' ? p.effort : '',
      };
    } catch {
      return { station: '', subAgent: '', model: '', effort: '' };
    }
  }

  let splitAiPrefsSaveTimer = 0;

  function saveSplitAiPrefs() {
    clearTimeout(splitAiPrefsSaveTimer);
    splitAiPrefsSaveTimer = setTimeout(() => {
      splitAiPrefsSaveTimer = 0;
      try {
        localStorage.setItem(SPLIT_AI_PREFS_KEY, JSON.stringify({
          station: S.splitStation || '',
          subAgent: S.splitSubAgent || '',
          model: S.splitModel || '',
          effort: S.splitEffort || '',
        }));
      } catch {}
    }, 220);
  }

  function isSplitHostStation(stationId) {
    return stationId === 'orca' || stationId === 't3code';
  }

  function getSplitHelperStations() {
    const snap = C()?.ui?.snap;
    const all = Array.isArray(snap?.stations) ? snap.stations : [];
    const list = [];
    const seen = new Set();
    for (const st of all) {
      if (!st || !st.id || !st.ready) continue;
      const id = String(st.id);
      if (seen.has(id)) continue;
      seen.add(id);
      list.push(st);
    }
    return list;
  }

  function getSplitSubAgentsForStation(stationId) {
    if (!isSplitHostStation(stationId)) return [];
    const snap = C()?.ui?.snap;
    const stations = Array.isArray(snap?.stations) ? snap.stations : [];
    const hostSt = stations.find(s => s && String(s.id) === String(stationId));
    if (Array.isArray(hostSt?.subAgents) && hostSt.subAgents.length) {
      return hostSt.subAgents.map(a => ({
        id: String(a.id || '').trim(),
        name: String(a.name || a.id || '').trim(),
        driver: String(a.driver || '').trim(),
        default: Boolean(a.default),
        defaultModel: String(a.defaultModel || '').trim(),
        availableModels: Array.isArray(a.availableModels) ? a.availableModels : [],
      })).filter(a => a.id);
    }
    const byId = Object.fromEntries(stations.map(s => [s.id, s]));
    if (stationId === 't3code') {
      return [
        { id: 'claudeAgent', name: 'Claude Code', availableModels: byId.claude?.availableModels || ['opus', 'sonnet', 'haiku'] },
        { id: 'antigravity', name: 'Antigravity', availableModels: byId.agy?.availableModels || ['gemini-4-neon', 'gemini-4-neon-high'] },
        { id: 'codex', name: 'Codex', availableModels: byId.codex?.availableModels || ['gpt-5.4', 'o3'] },
      ];
    }
    return [
      { id: 'claude', name: 'Claude Code', availableModels: byId.claude?.availableModels || ['sonnet', 'opus', 'haiku'] },
      { id: 'antigravity', name: 'Antigravity', availableModels: byId.agy?.availableModels || ['gemini-4-neon-high', 'gemini-4-neon'] },
      { id: 'codex', name: 'Codex', availableModels: byId.codex?.availableModels || ['gpt-5.4', 'o3'] },
      { id: 'cursor', name: 'Cursor', availableModels: byId.cursor?.availableModels || ['auto', 'claude-4-sonnet'] },
    ];
  }

  function getSplitModelsForStation(stationId, subAgentId) {
    const snap = C()?.ui?.snap;
    const stations = Array.isArray(snap?.stations) ? snap.stations : [];
    const ov = snap?.settings?.stationOverrides?.[stationId];
    const st = stations.find(s => s && String(s.id) === String(stationId));
    const models = [];
    const seen = new Set();
    const pushM = m => {
      const s = String(m || '').trim();
      if (!s || seen.has(s.toLowerCase())) return;
      seen.add(s.toLowerCase());
      models.push(s);
    };
    if (isSplitHostStation(stationId)) {
      const subs = getSplitSubAgentsForStation(stationId);
      const target = String(subAgentId || ov?.defaultSubAgent || '').trim().toLowerCase();
      const hit = (target && subs.find(a => a.id.toLowerCase() === target)) || subs.find(a => a.default) || subs[0];
      if (hit) {
        // Prefer the direct probed station's live availableModels first (avoids stale model slugs like gemini-3.8-flash-high).
        const driverLow = String(hit.driver || hit.id || '').toLowerCase();
        const directId = (driverLow === 'antigravity' || driverLow === 'agy')
          ? 'agy'
          : ((driverLow === 'claude' || driverLow === 'claudeagent') ? 'claude' : driverLow);
        const directSt = stations.find(s => s && String(s.id) === directId);
        if (Array.isArray(directSt?.availableModels) && directSt.availableModels.length) {
          directSt.availableModels.forEach(pushM);
        }
        if (hit.defaultModel) pushM(hit.defaultModel);
        (hit.availableModels || []).forEach(pushM);
      }
      return models;
    }
    if (ov?.defaultModel) pushM(ov.defaultModel);
    if (Array.isArray(st?.availableModels)) st.availableModels.forEach(pushM);
    if (String(stationId || '').startsWith('custom:')) {
      const cid = String(stationId).slice('custom:'.length);
      const ca = (snap?.settings?.customAgents || []).find(a => a && a.id === cid);
      if (ca?.model) pushM(ca.model);
    }
    if (stationId === 'cloud_ai' && snap?.settings?.cloudAiModel) {
      pushM(snap.settings.cloudAiModel);
    }
    return models;
  }

  function splitStationSupportsEffort(stationId, subAgentId) {
    const id = String(stationId || '');
    if (id === '' || id === 'claude' || id === 'codex' || id === 'agy') return true;
    if (isSplitHostStation(id)) {
      const sub = String(subAgentId || '').toLowerCase();
      return sub !== 'cursor';
    }
    return false;
  }

  function collectSplitRepoCandidates(task) {
    const cfgRepos = Array.isArray(C()?.ui?.snap?.settings?.repos) ? C().ui.snap.settings.repos.filter(r => r && r.path) : [];
    const cfgByPath = new Map();
    cfgRepos.forEach(r => {
      const k = String(r.path || '').trim().toLowerCase();
      if (k && !cfgByPath.has(k)) cfgByPath.set(k, r);
    });
    const seen = new Set();
    const list = [];
    const add = (p, label, isCurrent, desc, excl) => {
      const clean = String(p || '').trim();
      if (!clean) return;
      const key = clean.toLowerCase();
      if (seen.has(key)) return;
      seen.add(key);
      const meta = cfgByPath.get(key);
      const effLabel = String(label || meta?.name || '').trim() || clean.replace(/\\/g, '/').split('/').pop() || clean;
      const effDesc = String(desc || meta?.description || '').trim();
      const effExcl = Boolean(excl || meta?.excludeFromSplit);
      list.push({ path: clean, label: effLabel, isCurrent: Boolean(isCurrent), description: effDesc, excludeFromSplit: effExcl });
    };
    if (task?.workspacePath) add(task.workspacePath, task.repoLabel || '', true, '', false);
    if (task?.repoPath) add(task.repoPath, task.repoLabel || '', true, '', false);
    cfgRepos.forEach(r => add(r.path, r.name || '', false, r.description || '', Boolean(r.excludeFromSplit)));
    (S.splitRepoPaths || []).forEach(p => add(p, '', false, '', false));
    return list;
  }

  function renderSplitRepoChipsInner(task) {
    const candidates = collectSplitRepoCandidates(task);
    const q = String(S.splitRepoSearch || '').trim().toLowerCase();
    const selectedSet = new Set((S.splitRepoPaths || []).map(p => String(p || '').toLowerCase()));
    const filtered = candidates.filter(c => {
      if (c.excludeFromSplit && !selectedSet.has(c.path.toLowerCase()) && !q) return false;
      if (!q) return true;
      return c.label.toLowerCase().includes(q) || c.path.toLowerCase().includes(q) || (c.description || '').toLowerCase().includes(q);
    });
    if (!filtered.length) {
      return '<div class="sm-muted" style="font-size:11px;padding:6px 4px">没有匹配的本地仓库</div>';
    }
    return filtered.map(c => {
      const active = S.splitCodeInspectMode === 'repos' && selectedSet.has(c.path.toLowerCase());
      const tip = c.description ? `${c.path}\n用途：${c.description}` : c.path;
      return `<button type="button" class="sm-split-repo-chip${active ? ' active' : ''}" data-sm-split-toggle-repo="${esc(c.path)}" title="${esc(tip)}"${S.splitLoading ? ' disabled' : ''}${c.excludeFromSplit ? ' style="opacity:.65"' : ''}>${active ? '<span class="sm-split-repo-chk">✓</span>' : ''}<span>${esc(c.label)}</span>${c.isCurrent ? '<span class="sm-split-repo-cur">当前</span>' : ''}${c.excludeFromSplit ? '<span class="sm-split-repo-cur" style="opacity:.8">已排除</span>' : ''}</button>`;
    }).join('');
  }

  function rerenderSplitRepoGrid() {
    const root = getSplitRoot();
    const grid = root?.querySelector('.sm-split-repos-grid');
    if (!grid) return;
    grid.innerHTML = renderSplitRepoChipsInner(getTaskById(S.splitTaskId));
  }

  function cloneSplitItemsSnapshot(items) {
    return (Array.isArray(items) ? items : []).map(it => ({
      ...it,
      attachments: Array.isArray(it.attachments) ? it.attachments.map(f => ({ ...f })) : [],
    }));
  }

  function isSplitJobActiveStatus(st) {
    return st === 'queued' || st === 'preparing' || st === 'analyzing' || st === 'applying';
  }

  function getSplitJobForTask(taskId) {
    if (!taskId) return null;
    if (S.splitJobsLoaded) return S.splitJobsById[taskId] || null;
    if (S.splitJobsById[taskId]) return S.splitJobsById[taskId];
    const snapJobs = C()?.ui?.snap?.splitJobs;
    if (Array.isArray(snapJobs)) {
      return snapJobs.find(j => j.taskId === taskId) || null;
    }
    return null;
  }

  function getSplitJobList() {
    if (S.splitJobsLoaded) {
      const vals = Object.values(S.splitJobsById || {});
      const rank = st => ({ analyzing: 0, preparing: 0, applying: 1, queued: 2, ready: 3, failed: 4, cancelled: 5, done: 6 }[st] ?? 7);
      return vals.sort((a, b) => {
        const ra = rank(a.status), rb = rank(b.status);
        if (ra !== rb) return ra - rb;
        const ca = new Date(a.createdAt || 0).getTime();
        const cb = new Date(b.createdAt || 0).getTime();
        if (ca !== cb) return cb - ca;
        return String(a.taskId || '').localeCompare(String(b.taskId || ''));
      });
    }
    const snapJobs = C()?.ui?.snap?.splitJobs;
    return Array.isArray(snapJobs) ? snapJobs : [];
  }

  function applySplitJobsSummaryList(rawJobs) {
    const list = Array.isArray(rawJobs) ? rawJobs : [];
    const prevMap = S.splitJobsById || Object.create(null);
    const nextMap = Object.create(null);
    const activeIds = new Set();
    for (const j of list) {
      if (j?.taskId) {
        const old = prevMap[j.taskId];
        if (old && old.updatedAt && j.updatedAt && old.updatedAt > j.updatedAt) {
          nextMap[j.taskId] = old;
        } else {
          nextMap[j.taskId] = j;
        }
        activeIds.add(j.taskId);
      }
    }
    S.splitJobsById = nextMap;
    S.splitJobsLoaded = true;
    for (const k of Object.keys(S.splitFullJobsById || {})) {
      if (!activeIds.has(k)) delete S.splitFullJobsById[k];
    }
    if (C()?.ui?.snap) C().ui.snap.splitJobs = list;
    ensureSplitTickTimer();
    return list;
  }

  function fmtSplitElapsed(startedAt) {
    if (!startedAt) return '00:00';
    const sec = Math.max(0, Math.floor((Date.now() - new Date(startedAt).getTime()) / 1000));
    const m = String(Math.floor(sec / 60)).padStart(2, '0');
    const s = String(sec % 60).padStart(2, '0');
    return `${m}:${s}`;
  }

  function ensureSplitTickTimer() {
    const hasActive = getSplitJobList().some(j => isSplitJobActiveStatus(j.status));
    if (hasActive && !S.splitTickTimer) {
      S.splitTickTimer = setInterval(() => {
        if (document.hidden || document.documentElement.dataset.winHidden === 'true') return;
        const activeNow = getSplitJobList().some(j => isSplitJobActiveStatus(j.status));
        if (!activeNow) {
          clearInterval(S.splitTickTimer);
          S.splitTickTimer = 0;
          return;
        }
        document.querySelectorAll('[data-sm-split-elapsed]').forEach(el => {
          const ts = el.dataset.smSplitElapsed;
          if (ts) el.textContent = fmtSplitElapsed(ts);
        });
      }, 1000);
    } else if (!hasActive && S.splitTickTimer) {
      clearInterval(S.splitTickTimer);
      S.splitTickTimer = 0;
    }
  }

  function normalizeProposalItemsFromBackend(prop, items) {
    const canYX = Boolean(prop?.canCreateYunxiao);
    const projId = prop?.yunxiaoProjectId || S.splitYunxiaoProjectId || '';
    return (Array.isArray(items) ? items : []).map(it => {
      const rm = splitRoleMeta(it.role);
      const ownerScope = it.ownerScope || rm.owner;
      const createYunxiao = Boolean(it.createYunxiao && canYX);
      const createLocalTask = typeof it.createLocalTask === 'boolean'
        ? it.createLocalTask
        : !(createYunxiao && ownerScope === 'other');
      const cat = it.workitemCategory === 'Req' ? 'Req' : (it.workitemCategory === 'Bug' ? 'Bug' : 'Task');
      const wt = resolveSplitTypeForCat(prop, cat, it.workitemTypeId);
      const spId = it.sprintId || prop?.defaultSprintId || '';
      const spObj = (Array.isArray(prop?.sprints) ? prop.sprints : []).find(s => s.id === spId);
      return {
        title: it.title || '',
        description: it.description || '',
        acceptance: it.acceptance || '',
        yunxiaoDescription: it.yunxiaoDescription || '',
        rationale: it.rationale || '',
        warning: it.warning || '',
        locked: Boolean(it.locked),
        dependsOnIndex: typeof it.dependsOnIndex === 'number' ? it.dependsOnIndex : -1,
        role: rm.value,
        roleLabel: it.roleLabel || rm.label,
        serviceName: it.serviceName || '',
        ownerScope,
        assigneeId: it.assigneeId || '',
        assigneeName: it.assigneeName || '',
        assigneeReason: it.assigneeReason || '',
        createYunxiao,
        createLocalTask,
        workitemCategory: cat,
        workitemTypeId: it.workitemTypeId || wt.id || '',
        workitemTypeName: it.workitemTypeName || wt.name || '',
        sprintId: spId,
        sprintName: it.sprintName || spObj?.name || '',
        versionIds: Array.isArray(it.versionIds) ? [...it.versionIds] : [],
        participantIds: Array.isArray(it.participantIds) ? [...it.participantIds] : [],
        trackerIds: Array.isArray(it.trackerIds) ? [...it.trackerIds] : [],
        verifierId: it.verifierId || '',
        attachments: Array.isArray(it.attachments) ? it.attachments.map(f => ({ ...f })) : [],
        yunxiaoProjectId: it.yunxiaoProjectId || projId,
      };
    });
  }

  const SPLIT_DRAFTS_MAX = 20;

  function pruneSplitDrafts(pinTaskId = S.splitTaskId) {
    const drafts = S.splitDrafts;
    if (!drafts) return;
    const keys = Object.keys(drafts);
    if (keys.length <= SPLIT_DRAFTS_MAX) return;
    const evictable = keys
      .filter(k => k !== pinTaskId)
      .sort((a, b) => (drafts[a]?._touchedAt || 0) - (drafts[b]?._touchedAt || 0));
    let excess = keys.length - SPLIT_DRAFTS_MAX;
    for (let i = 0; i < evictable.length && excess > 0; i++) {
      const k = evictable[i];
      delete drafts[k];
      if (S.splitDraftSyncTimers?.[k]) {
        clearTimeout(S.splitDraftSyncTimers[k]);
        delete S.splitDraftSyncTimers[k];
      }
      excess--;
    }
  }

  function saveSplitDraftForCurrentTask(syncRemote = false) {
    if (!S.splitTaskId) return;
    S.splitDrafts[S.splitTaskId] = {
      _touchedAt: Date.now(),
      mode: S.splitMode,
      proposal: S.splitProposal,
      items: S.splitItems,
      extraPrompt: S.splitExtraPrompt,
      lockedRoles: [...(S.splitLockedRoles || [])],
      inspectCode: Boolean(S.splitInspectCode),
      codeInspectMode: S.splitCodeInspectMode || '',
      repoPath: S.splitRepoPath || '',
      repoPaths: [...(S.splitRepoPaths || [])],
      station: S.splitStation || '',
      subAgent: S.splitSubAgent || '',
      model: S.splitModel || '',
      effort: S.splitEffort || '',
      history: (S.splitHistory || []).map(h => ({ ...h })),
      files: [...(S.splitFiles || [])],
      removedFilePaths: [...(S.splitRemovedFilePaths || [])],
      projectRuleKey: S.splitProjectRuleKey || '',
      projectRulesDraft: S.splitProjectRulesDraft || '',
      yunxiaoProjectId: S.splitYunxiaoProjectId || '',
      defaultSprintId: S.splitDefaultSprintId || '',
      mergedTaskIds: [...(S.splitMergedTaskIds || [])],
      jobUpdatedAt: S.splitFullJobsById[S.splitTaskId]?.updatedAt || S.splitDrafts[S.splitTaskId]?.jobUpdatedAt || '',
    };
    pruneSplitDrafts(S.splitTaskId);
    if (syncRemote && S.splitJobsById[S.splitTaskId]?.status === 'ready') {
      const tid = S.splitTaskId;
      clearTimeout(S.splitDraftSyncTimers[tid]);
      S.splitDraftSyncTimers[tid] = setTimeout(() => {
        delete S.splitDraftSyncTimers[tid];
        const d = S.splitDrafts[tid];
        const j = S.splitJobsById[tid];
        if (!d || !j || j.status !== 'ready') return;
        const cleanItems = (d.items || []).map(({ _yxPreviewOpen, _yxPreviewTab, _yxExtraOpen, _descMode, _accMode, ...rest }) => rest);
        callBackend('updateSplitJobDraft', {
          taskId: tid,
          patch: {
            mode: d.mode || '',
            draftItems: cleanItems,
            hasDraftItems: true,
            history: Array.isArray(d.history) ? d.history : [],
            hasHistory: true,
            projectRuleKey: d.projectRuleKey || '',
            projectRulesDraft: d.projectRulesDraft || '',
            clarification: d.proposal?.clarification || null,
            hasClarification: Boolean(d.proposal && 'clarification' in d.proposal),
          },
        }).then(r => {
          if (Array.isArray(r?.jobs)) {
            applySplitJobsSummaryList(r.jobs);
            if (C()?.ui?.activePanel === 'split') renderSplitWorkbenchPanel($('#mainStage'), { panes: 'left' });
          }
        }).catch(() => {});
      }, 650);
    }
  }

  function closeTaskSplitModal() {
    saveSplitDraftForCurrentTask();
    S.splitPreparing = false;
    closeModal($('#taskSplitModal'));
  }

  function computeSplitFooterStats() {
    const canYX = Boolean(S.splitProposal?.canCreateYunxiao);
    const valid = S.splitItems.filter(it => (it.title || '').trim().length > 0);
    const yxPlanCount = valid.filter(it => it.createYunxiao && canYX).length;
    const localPlanCount = valid.filter(it => it.createLocalTask).length;
    const collabOnlyCount = valid.filter(it => it.createYunxiao && canYX && !it.createLocalTask).length;
    const unassignedOtherCount = valid.filter(it => it.createYunxiao && canYX && it.ownerScope === 'other' && !String(it.assigneeId || '').trim()).length;
    const cycleSet = detectSplitDepCycles(S.splitItems);
    const hasCycle = cycleSet.size > 0;
    const curTaskForLbl = getTaskById(S.splitTaskId);
    const yxUnitLbl = curTaskForLbl?.source === 'yunxiao' ? '云效子单' : '云效单';
    const compactParts = [];
    const fullParts = [];
    if (yxPlanCount > 0) {
      compactParts.push(`云效 ${yxPlanCount}`);
      fullParts.push(`${yxPlanCount} 条${yxUnitLbl}`);
    }
    if (localPlanCount > 0) {
      compactParts.push(`待办 ${localPlanCount}`);
      fullParts.push(`${localPlanCount} 条进待办`);
    }
    if (collabOnlyCount > 0) {
      compactParts.push(yxPlanCount === collabOnlyCount ? '仅协作' : `协作 ${collabOnlyCount}`);
      fullParts.push(yxPlanCount === collabOnlyCount ? '仅协作追踪' : `${collabOnlyCount} 条协作追踪`);
    }
    if (unassignedOtherCount > 0) {
      compactParts.push(`待指派 ${unassignedOtherCount}`);
      fullParts.push(`${unassignedOtherCount} 条待指定负责人`);
    }
    if (hasCycle) {
      compactParts.push('循环依赖');
      fullParts.push('存在循环依赖');
    }
    return {
      validCount: valid.length,
      yxPlanCount,
      localPlanCount,
      collabOnlyCount,
      unassignedOtherCount,
      hasCycle,
      cycleSet,
      summaryHint: compactParts.join(' · '),
      summaryTitle: fullParts.join(' · '),
    };
  }

  function syncSplitClarificationJobBadge() {
    const tid = S.splitTaskId;
    if (!tid) return;
    const clar = S.splitProposal?.clarification;
    const items = Array.isArray(clar?.items) ? clar.items : [];
    let uTotal = 0;
    let uBlk = 0;
    for (const it of items) {
      if (it && !it.ignored && !(it.resolved || String(it.answer || '').trim())) {
        uTotal++;
        if (String(it.severity || '').toLowerCase() === 'blocking') uBlk++;
      }
    }
    const updateJob = j => {
      if (!j || j.taskId !== tid) return;
      j.clarificationCount = uTotal;
      j.blockingClarificationCount = uBlk;
      j.draftHeld = Boolean(clar?.draftHeld);
      j.itemCount = Array.isArray(S.splitItems) ? S.splitItems.length : Number(j.itemCount || 0);
    };
    const snapJobs = C()?.ui?.snap?.splitJobs;
    if (Array.isArray(snapJobs)) snapJobs.forEach(updateJob);
    const curJob = getSplitJobForTask(tid);
    if (curJob) {
      updateJob(curJob);
      const nextHtml = renderSplitJobBadgeHtml(curJob);
      const hdBadge = document.querySelector('.sm-swb-right-hd-l .sm-swb-badge');
      if (hdBadge) {
        if (nextHtml) hdBadge.outerHTML = nextHtml;
        else hdBadge.remove();
      }
      document.querySelectorAll('.sm-swb-row[data-sm-swb-select]').forEach(el => {
        if (el.dataset.smSwbSelect === tid) {
          const lb = el.querySelector('.sm-swb-badge');
          if (lb) {
            if (nextHtml) lb.outerHTML = nextHtml;
            else lb.remove();
          }
        }
      });
    }
  }

  function syncSplitModalFooter() {
    const sumEl = $('#smSplitSummaryHint');
    const btnEl = $('#smSplitApplyBtn');
    const st = computeSplitFooterStats();
    const curJob = getSplitJobForTask(S.splitTaskId);
    const isBusy = Boolean(S.splitLoading || (curJob && isSplitJobActiveStatus(curJob.status)));
    if (sumEl) {
      sumEl.textContent = st.summaryHint;
      sumEl.title = st.summaryTitle || st.summaryHint || '';
      sumEl.style.display = st.summaryHint ? '' : 'none';
      sumEl.classList.toggle('is-warn', st.unassignedOtherCount > 0 || st.hasCycle);
    }
    if (btnEl) {
      btnEl.disabled = isBusy || st.validCount === 0;
      btnEl.title = isBusy
        ? '拆单或建单执行中'
        : (st.validCount === 0
          ? (S.splitProposal?.clarification?.draftHeld ? '当前处于需求澄清态，确认口径或按默认假设出草稿后再建单' : '暂无可提交的有效子任务')
          : '');
      btnEl.textContent = curJob?.status === 'applying'
        ? '建单中…'
        : (st.yxPlanCount > 0 ? `拆分建单 (${st.validCount})` : `确认拆分 (${st.validCount})`);
    }
  }

  function collectSplitOrigAttachments(task) {
    const out = [];
    const seen = new Set();
    const pushFile = f => {
      const p = String(f?.storedPath || f?.localPath || '').trim();
      if (!p) return;
      const key = p.toLowerCase();
      if (seen.has(key)) return;
      seen.add(key);
      const name = String(f?.name || '').trim() || p.replace(/\\/g, '/').split('/').pop() || '附件';
      const ext = name.includes('.') ? ('.' + name.split('.').pop().toLowerCase()) : '';
      const isImg = Boolean(
        f?.isImage ||
        f?.kind === 'image' ||
        String(f?.mimeType || '').toLowerCase().startsWith('image/') ||
        ['.png', '.jpg', '.jpeg', '.webp', '.gif', '.bmp'].includes(ext),
      );
      out.push({
        id: String(f?.id || ''),
        name,
        storedPath: p,
        isImage: isImg,
        source: String(f?.source || ''),
        previewUrl: String(f?.previewUrl || ''),
      });
    };
    (Array.isArray(S.splitProposal?.autoRefFiles) ? S.splitProposal.autoRefFiles : []).forEach(pushFile);
    (Array.isArray(S.splitFiles) ? S.splitFiles : []).forEach(pushFile);
    (Array.isArray(task?.attachments) ? task.attachments : []).forEach(pushFile);
    (Array.isArray(task?.sourceMedia) ? task.sourceMedia : []).forEach(pushFile);
    return out;
  }

  function formatSplitMarkdownBlock(raw, listStyle = 'bullet') {
    const text = String(raw || '').replace(/\r\n/g, '\n').trim();
    if (!text) return '';
    const isOrdered = listStyle === 'ordered';
    const boldLeadLabel = line => {
      const m = line.match(/^(\d{1,2}\.\s+|[-*]\s+)([^：:\n*`\[\]]{2,20})([：:])(.*)$/);
      if (!m) return line;
      const [, prefix, rawLbl, colon, rest] = m;
      const label = rawLbl.trim();
      if (!label || /[，。；;,！？/\\]/.test(label) || /https?:|www\./i.test(label)) return line;
      if (colon === ':' && (!rest || (rest[0] !== ' ' && rest.charCodeAt(0) < 128))) return line;
      return `${prefix}**${label}**${colon}${rest}`;
    };
    const splitInlineSeq = line => {
      const re = /(?:^|[。；;！？!?\s])(?:(\d{1,2})[)）、.]|[\(（](\d{1,2})[\)）])\s*/g;
      const hits = [];
      let m;
      while ((m = re.exec(line)) !== null) {
        const num = Number(m[1] || m[2]);
        if (!Number.isFinite(num) || num < 1 || num > 20) continue;
        const end = m.index + m[0].length;
        if (end < line.length && line[end] >= '0' && line[end] <= '9') continue;
        let markerBeg = m.index;
        if (m.index > 0 || /[。；;！？!?\s]/.test(line[m.index])) {
          const inner = line.slice(m.index, end);
          const off = inner.search(/[\d(（]/);
          if (off > 0) markerBeg = m.index + off;
        }
        hits.push({ num, markerBeg, contentAt: end });
      }
      const chain = [];
      let want = 1;
      for (const h of hits) {
        if (h.num === want) { chain.push(h); want++; }
      }
      if (chain.length < 2) return null;
      const parts = [];
      const lead = line.slice(0, chain[0].markerBeg).trim();
      if (lead) parts.push(lead, '');
      for (let i = 0; i < chain.length; i++) {
        const h = chain[i];
        const segEnd = i + 1 < chain.length ? chain[i + 1].markerBeg : line.length;
        const seg = line.slice(h.contentAt, segEnd).trim();
        if (seg) parts.push(boldLeadLabel(isOrdered ? `${h.num}. ${seg}` : `- ${seg}`));
      }
      return parts.length >= 2 ? parts : null;
    };
    const out = [];
    let inFence = false;
    let ordSeq = 1;
    for (const rawLine of text.split('\n')) {
      const trimmed = rawLine.trim();
      if (trimmed.startsWith('```')) { inFence = !inFence; out.push(rawLine); continue; }
      if (inFence || !trimmed) { out.push(rawLine); continue; }
      if (trimmed.startsWith('#')) { ordSeq = 1; out.push(trimmed); continue; }
      const expanded = splitInlineSeq(trimmed);
      if (expanded) { out.push(...expanded); ordSeq += expanded.length; continue; }
      if (isOrdered) {
        const lm = trimmed.match(/^(?:\((\d{1,2})\)|（(\d{1,2})）|(\d{1,2})[)）、.]|[-*•·])\s+(.+)$/)
          || trimmed.match(/^(?:\((\d{1,2})\)|（(\d{1,2})）|(\d{1,2})[)）、])\s*(.+)$/);
        if (lm) {
          out.push(boldLeadLabel(`${ordSeq}. ${lm[4].trim()}`));
          ordSeq++;
          continue;
        }
        out.push(`${ordSeq}. ${trimmed}`);
        ordSeq++;
        continue;
      }
      const nm = trimmed.match(/^(?:\((\d{1,2})\)|（(\d{1,2})）|(\d{1,2})[)）、])\s*(.+)$/);
      if (nm) {
        out.push(boldLeadLabel(`- ${nm[4].trim()}`));
        continue;
      }
      if (/^(?:\d{1,2}\.\s+|[-*]\s+)/.test(trimmed)) {
        out.push(boldLeadLabel(trimmed));
        continue;
      }
      out.push(rawLine);
    }
    return out.join('\n').replace(/\n{3,}/g, '\n\n').trim();
  }

  function getYunxiaoStyleHeadings(cat) {
    const low = String(cat || '').trim().toLowerCase();
    if (low === 'req' || low === '需求' || low === '子需求') {
      return { bgHeading: '### 需求背景与目标', bodyHeading: '### 功能要求', svcLabel: '涉及范围' };
    }
    if (low === 'bug' || low === '缺陷' || low === '故障') {
      return { bgHeading: '### 问题现象与范围', bodyHeading: '### 排查与修复要求', svcLabel: '涉及服务' };
    }
    return { bgHeading: '### 背景与范围', bodyHeading: '### 任务要求', svcLabel: '涉及服务' };
  }

  function buildDefaultYunxiaoSubtaskDesc(task, item) {
    const st = getYunxiaoStyleHeadings(item?.workitemCategory);
    const desc = formatSplitMarkdownBlock(item?.description || '', 'bullet');
    const acc = formatSplitMarkdownBlock(item?.acceptance || '', 'ordered');
    const metaBullets = [];
    if (task?.source === 'yunxiao') {
      let parentRef = String(task?.title || '').trim();
      let lbl = String(task?.srcLbl || task?.sourceLabel || '').trim();
      if (lbl.startsWith('云效 · ')) lbl = lbl.slice('云效 · '.length).trim();
      if (lbl) parentRef = parentRef ? `${lbl} · ${parentRef}` : lbl;
      const url = String(task?.sourceUrl || '').trim();
      if (url && parentRef) metaBullets.push(`- **关联原需求**：[${parentRef}](${url})`);
      else if (parentRef) metaBullets.push(`- **关联原需求**：${parentRef}`);
    }
    const svc = String(item?.serviceName || '').trim();
    if (svc && !desc.includes(`**${st.svcLabel}**`)) {
      metaBullets.push(`- **${st.svcLabel}**：${svc}`);
    }
    const sections = [];
    const hasCustomBg = desc.startsWith('### 背景') || desc.startsWith('### 需求背景') || desc.startsWith('### 问题现象');
    if (metaBullets.length && !hasCustomBg) {
      sections.push(`${st.bgHeading}\n\n${metaBullets.join('\n')}`);
    }
    if (desc) {
      sections.push(desc.startsWith('### ') ? desc : `${st.bodyHeading}\n\n${desc}`);
    }
    if (acc && !desc.includes('### 验收标准')) {
      sections.push(`### 验收标准\n\n${acc}`);
    }
    return sections.join('\n\n').trim();
  }

  function getEffectiveYunxiaoSubtaskDesc(task, item) {
    const custom = String(item?.yunxiaoDescription || '').trim();
    return custom || buildDefaultYunxiaoSubtaskDesc(task, item);
  }

  const splitYxPreviewTimers = Object.create(null);

  function syncSplitYunxiaoPreviewDom(idx) {
    clearTimeout(splitYxPreviewTimers[idx]);
    splitYxPreviewTimers[idx] = setTimeout(() => {
      delete splitYxPreviewTimers[idx];
      const it = S.splitItems[idx];
      if (!it || !it._yxPreviewOpen) return;
      const modal = getSplitRoot();
      if (!modal) return;
      const task = getTaskById(S.splitTaskId);
      const md = getEffectiveYunxiaoSubtaskDesc(task, it);
      const titleEl = modal.querySelector(`[data-sm-split-yx-title="${idx}"]`);
      if (titleEl) titleEl.textContent = String(it.title || '').trim() || '未命名子任务';
      const renderedEl = modal.querySelector(`[data-sm-split-yx-rendered="${idx}"]`);
      if (renderedEl) renderedEl.innerHTML = md ? mdBlock(md, S.splitTaskId) : '<span class="sm-muted">（暂无描述内容）</span>';
      const isCustom = Boolean(String(it.yunxiaoDescription || '').trim());
      const yxTa = modal.querySelector(`textarea[data-sm-split-field="yunxiaoDescription"][data-sm-split-idx="${idx}"]`);
      if (yxTa && !isCustom && document.activeElement !== yxTa) {
        yxTa.value = md;
        autoSizeSplitTextarea(yxTa);
      }
      const customBadge = modal.querySelector(`[data-sm-split-yx-badge="${idx}"]`);
      const resetBtn = modal.querySelector(`[data-sm-split-yx-reset="${idx}"]`);
      if (customBadge) customBadge.style.display = isCustom ? '' : 'none';
      if (resetBtn) resetBtn.style.display = isCustom ? '' : 'none';
    }, 220);
  }

  function splitMembersByScope(members) {
    const project = [];
    const orgOnly = [];
    for (const m of (Array.isArray(members) ? members : [])) {
      if (!m) continue;
      if (String(m.role || '').trim() === '组织成员') orgOnly.push(m);
      else project.push(m);
    }
    return { project, orgOnly };
  }

  function renderSplitMemberOptionsHtml(list, selectedId, opts = {}) {
    const showSelfTag = opts.showSelfTag !== false;
    const { project, orgOnly } = splitMembersByScope(list);
    const fmt = m => `<option value="${esc(m.id)}"${selectedId && selectedId === m.id ? ' selected' : ''}>${esc(m.name)}${showSelfTag && m.role === '我' ? '（我）' : ''}</option>`;
    if (project.length > 0 && orgOnly.length > 0) {
      return `<optgroup label="本项目成员 (${project.length})">${project.map(fmt).join('')}</optgroup><optgroup label="其他组织成员 (${orgOnly.length})">${orgOnly.map(fmt).join('')}</optgroup>`;
    }
    return (Array.isArray(list) ? list : []).map(fmt).join('');
  }

  function buildSplitHandoffCandidates() {
    const prop = S.splitProposal || {};
    const snapMembers = Array.isArray(prop.members) ? prop.members : [];
    const profiles = getSplitMemberProfiles();
    const curUID = String(prop.currentUserId || '').trim().toLowerCase();
    const curUName = String(prop.currentUserName || '').trim().toLowerCase();
    const yxById = new Map();
    const yxByName = new Map();
    for (const m of snapMembers) {
      const mid = String(m?.id || '').trim();
      const mnm = String(m?.name || '').trim();
      if (mid) yxById.set(mid.toLowerCase(), m);
      if (mnm && !yxByName.has(mnm.toLowerCase())) yxByName.set(mnm.toLowerCase(), m);
    }
    const out = [];
    const seen = new Set();
    const addCandidate = (id, name, hint, scope) => {
      const cid = String(id || '').trim();
      const cnm = String(name || '').trim();
      if (!cid && !cnm) return;
      if ((curUID && cid.toLowerCase() === curUID) || (curUName && cnm.toLowerCase() === curUName)) return;
      const key = (cid || ('name:' + cnm)).toLowerCase();
      const nameKey = cnm ? ('name:' + cnm.toLowerCase()) : '';
      if (seen.has(key) || (nameKey && seen.has(nameKey))) return;
      seen.add(key);
      if (nameKey) seen.add(nameKey);
      out.push({
        id: cid,
        name: cnm || cid,
        hint: String(hint || '').trim(),
        scope,
        isProfile: scope === 'profile',
      });
    };
    for (const mp of profiles) {
      const mid = String(mp?.id || '').trim();
      const mnm = String(mp?.name || '').trim();
      const yxMatch = (mid && yxById.get(mid.toLowerCase())) || (mnm && yxByName.get(mnm.toLowerCase()));
      addCandidate(yxMatch?.id || mid, yxMatch?.name || mnm, mp?.responsibility || '', 'profile');
    }
    for (const m of snapMembers) {
      const role = String(m?.role || '').trim();
      addCandidate(m?.id, m?.name, role, role === '组织成员' ? 'org' : 'project');
    }
    return out;
  }

  function renderSplitHandoffListInnerHtml() {
    const cands = buildSplitHandoffCandidates();
    const q = String(S.splitHandoffSearch || '').trim().toLowerCase();
    const filtered = q ? cands.filter(c => `${c.name} ${c.hint}`.toLowerCase().includes(q)) : cands;
    if (!filtered.length) {
      return `<div class="sm-muted" style="font-size:11.5px;padding:10px 6px;text-align:center">${cands.length ? '无匹配成员' : '暂无可选云效成员，请先同步云效项目成员'}</div>`;
    }
    const selId = String(S.splitHandoffAssigneeId || '').trim().toLowerCase();
    const selName = String(S.splitHandoffAssigneeName || '').trim().toLowerCase();
    const profileCands = filtered.filter(c => c.scope === 'profile');
    const projCands = filtered.filter(c => c.scope === 'project');
    const orgCands = filtered.filter(c => c.scope === 'org');
    const renderItem = c => {
      const isSel = (selId && c.id && c.id.toLowerCase() === selId) || (!selId && selName && c.name.toLowerCase() === selName);
      return `<button type="button" class="sm-split-handoff-item${isSel ? ' is-selected' : ''}" data-sm-split-handoff-pick="1" data-sm-handoff-id="${esc(c.id)}" data-sm-handoff-name="${esc(c.name)}">
        <span class="sm-split-handoff-item-top">
          <strong>${esc(c.name)}</strong>
        </span>
        ${c.hint && c.hint !== '本项目成员' && c.hint !== '组织成员' ? `<span class="sm-split-handoff-hint">${esc(c.hint)}</span>` : ''}
      </button>`;
    };
    const chunks = [];
    if (profileCands.length > 0) {
      chunks.push(`<div class="sm-split-handoff-sec-lbl">已配置分工 · ${profileCands.length}</div>`);
      chunks.push(profileCands.map(renderItem).join(''));
    }
    if (projCands.length > 0) {
      chunks.push(`<div class="sm-split-handoff-sec-lbl">本项目成员 · ${projCands.length}</div>`);
      chunks.push(projCands.map(renderItem).join(''));
    }
    if (orgCands.length > 0) {
      chunks.push(`<div class="sm-split-handoff-sec-lbl">其他组织成员 · ${orgCands.length}</div>`);
      chunks.push(orgCands.map(renderItem).join(''));
    }
    return chunks.join('');
  }

  function getSplitHandoffCommentSources(prop, items) {
    const sources = [];
    const list = Array.isArray(items)
      ? items.filter(it => it && (String(it.title || '').trim() || String(it.description || '').trim() || String(it.yunxiaoDescription || '').trim()))
      : [];

    const stripSelfRefLines = txt => String(txt || '')
      .replace(/^\s*[-*]\s*\*{0,2}关联原单\*{0,2}[：:].*$/gim, '')
      .replace(/^\s*[-*]\s*\*{0,2}指派依据.*$/gim, '')
      .replace(/\n{3,}/g, '\n\n')
      .trim();

    if (list.length === 1) {
      const it = list[0];
      const yxDesc = stripSelfRefLines(it.yunxiaoDescription || '');
      let text = '';
      if (yxDesc) {
        text = yxDesc;
      } else {
        const parts = [];
        const desc = String(it.description || '').trim();
        const acc = String(it.acceptance || '').trim();
        if (desc) parts.push(`### 任务说明\n${desc}`);
        if (acc) parts.push(`### 验收标准\n${acc}`);
        text = parts.join('\n\n');
      }
      if (text) {
        sources.push({ key: 'task_desc', label: '任务说明与验收', text, defaultOn: true });
      }
    } else if (list.length > 1) {
      const lines = list.map((it, i) => {
        const title = String(it.title || '').trim() || `要点 ${i + 1}`;
        const desc = String(it.description || '').trim();
        const acc = String(it.acceptance || '').trim();
        const parts = [`${i + 1}. **${title}**`];
        if (desc) parts.push(`   ${desc.replace(/\n+/g, '\n   ')}`);
        if (acc) parts.push(`   验收：${acc.replace(/\n+/g, '；')}`);
        return parts.join('\n');
      });
      sources.push({ key: 'task_desc', label: `任务要点 (${list.length})`, text: `### 任务要点\n${lines.join('\n')}`, defaultOn: true });
    }

    const clar = prop?.clarification;
    const clarItems = Array.isArray(clar?.items) ? clar.items.filter(x => x && !x.ignored) : [];
    const resolvedClar = clarItems.filter(x => x.resolved || String(x.answer || '').trim());
    const pendingClar = clarItems.filter(x => !x.resolved && !String(x.answer || '').trim());

    if (resolvedClar.length > 0) {
      const lines = resolvedClar.map(x => {
        const q = String(x.question || '').trim();
        const a = String(x.answer || x.defaultAssumption || '').trim();
        return a ? `- **${q}**：${a}` : `- ${q}`;
      });
      sources.push({ key: 'clar_resolved', label: `已确认口径 (${resolvedClar.length})`, text: `### 已确认口径\n${lines.join('\n')}`, defaultOn: true });
    }

    const hasPrimary = sources.length > 0;
    if (pendingClar.length > 0) {
      const lines = pendingClar.map(x => {
        const q = String(x.question || '').trim();
        const defA = String(x.defaultAssumption || '').trim();
        return defA ? `- ${q}（默认参考：${defA}）` : `- ${q}`;
      });
      sources.push({ key: 'clar_pending', label: `待确认事项 (${pendingClar.length})`, text: `### 待确认事项\n${lines.join('\n')}`, defaultOn: !hasPrimary });
    }

    const clarSum = String(clar?.summary || '').trim();
    const rat = String(prop?.rationale || '').trim();
    const analysisTxt = clarSum ? `### 需求预审结论\n${clarSum}` : (rat ? `### 需求分析\n${rat}` : '');
    if (analysisTxt) {
      sources.push({
        key: 'rationale',
        label: clarSum ? '预审结论' : '需求分析',
        text: analysisTxt,
        defaultOn: sources.every(s => !s.defaultOn),
      });
    }
    return sources;
  }

  function composeSplitHandoffComment(prop, items, selectedKeys) {
    const sources = getSplitHandoffCommentSources(prop, items);
    if (!sources.length) return '';
    const keySet = Array.isArray(selectedKeys)
      ? new Set(selectedKeys)
      : new Set(sources.filter(s => s.defaultOn).map(s => s.key));
    return sources
      .filter(s => keySet.has(s.key))
      .map(s => s.text)
      .join('\n\n')
      .trim();
  }

  function getSplitHandoffLiveMarkdown() {
    if (!S.splitHandoffSourceMode) {
      const wEl = $('#splitHandoffWysiwyg');
      if (wEl && typeof C()?.htmlToMarkdown === 'function') {
        return String(C().htmlToMarkdown(wEl) || '');
      }
    } else {
      const ta = $('#splitHandoffNoteSrc');
      if (ta) return String(ta.value || '');
    }
    return String(S.splitHandoffNote || '');
  }

  function syncSplitHandoffNoteMetaUI(mdText) {
    const trimmedLen = String(mdText || '').trim().length;
    const lbl = $('#smSplitHandoffNoteLbl');
    if (lbl) lbl.textContent = trimmedLen > 0 ? `同步云效评论（${trimmedLen} 字）` : '同步云效评论';
    const modal = $('#splitHandoffModal');
    if (modal) {
      const cl = modal.querySelector('[data-sm-split-handoff-clear]');
      if (cl) cl.style.display = trimmedLen > 0 ? '' : 'none';
    }
    const confirmBtn = $('#smSplitHandoffConfirmBtn');
    const selLbl = String(S.splitHandoffAssigneeName || S.splitHandoffAssigneeId || '').trim();
    if (confirmBtn && selLbl) {
      confirmBtn.textContent = trimmedLen > 0 ? `转派并评论给 ${selLbl}` : `转派给 ${selLbl}`;
    }
  }

  function onSplitHandoffMdChanged(md) {
    S.splitHandoffNote = String(md || '');
    syncSplitHandoffNoteMetaUI(S.splitHandoffNote);
  }

  function toggleSplitHandoffSourceMode() {
    S.splitHandoffNote = getSplitHandoffLiveMarkdown();
    S.splitHandoffSourceMode = !S.splitHandoffSourceMode;
    renderSplitHandoffModal();
    setTimeout(() => {
      const targetEl = S.splitHandoffSourceMode ? $('#splitHandoffNoteSrc') : $('#splitHandoffWysiwyg');
      targetEl?.focus();
    }, 20);
  }

  function isSplitHandoffSourceMode() {
    return Boolean(S.splitHandoffSourceMode);
  }

  function initSplitHandoffCommentDefaults(prop, items) {
    const sources = getSplitHandoffCommentSources(prop, items);
    const defaultKeys = sources.filter(s => s.defaultOn).map(s => s.key);
    S.splitHandoffSourceKeys = defaultKeys;
    S.splitHandoffNote = composeSplitHandoffComment(prop, items, defaultKeys);
    S.splitHandoffSourceMode = false;
  }

  function closeSplitHandoffModal() {
    S.splitHandoffOpen = false;
    S.splitHandoffSourceMode = false;
    closeModal($('#splitHandoffModal'));
    document.querySelectorAll('[data-sm-split-handoff-toggle].active').forEach(el => el.classList.remove('active'));
  }

  function renderSplitHandoffModal() {
    const modal = $('#splitHandoffModal');
    if (!modal) return;
    if (!S.splitHandoffOpen) {
      closeModal(modal);
      return;
    }
    if (!modal.classList.contains('open')) openModal(modal);
    const box = ensureModalBox(modal, 'sm-split-handoff-modal-box');
    if (!box) return;
    const prevListScroll = box.querySelector('#smSplitHandoffList')?.scrollTop || 0;
    if (!box.classList.contains('is-modal-positioned')) {
      box.style.width = 'min(880px, 92vw)';
      box.style.height = 'min(640px, 86vh)';
    }

    const closeAfter = Boolean(S.splitHandoffCloseAfter);
    const selName = String(S.splitHandoffAssigneeName || '').trim();
    const selId = String(S.splitHandoffAssigneeId || '').trim();
    const canConfirm = Boolean(selId || selName);
    const sources = getSplitHandoffCommentSources(S.splitProposal, S.splitItems);
    const activeKeySet = new Set(Array.isArray(S.splitHandoffSourceKeys) ? S.splitHandoffSourceKeys : []);
    const noteText = String(S.splitHandoffNote || '');
    const hasNote = Boolean(noteText.trim());
    const isSrc = Boolean(S.splitHandoffSourceMode);
    const allSourcesSelected = sources.length > 0 && sources.every(s => activeKeySet.has(s.key));
    const confirmLbl = canConfirm
      ? (hasNote ? `转派并评论给 ${selName || selId}` : `转派给 ${selName || selId}`)
      : '请选择成员';
    const renderedWysiwyg = hasNote
      ? (C()?.renderMarkdown ? C().renderMarkdown(noteText, S.splitTaskId, { plain: true, keepLinks: true }) : esc(noteText))
      : '';

    box.innerHTML = `
      <div class="modal-hd">
        <div style="display:flex;align-items:center;gap:8px;min-width:0;flex:1">
          <h3>不拆并转派原单</h3>
        </div>
        <button type="button" class="icon-btn" data-sm-split-handoff-close="1" aria-label="关闭">${SM_ICONS.close}</button>
      </div>
      <div class="modal-body sm-split-handoff-body">
        <div class="sm-split-handoff-grid">
          <div class="sm-split-handoff-col-left">
            <input type="text" class="native-input sm-split-handoff-search" data-sm-split-handoff-search="1" value="${esc(S.splitHandoffSearch || '')}" placeholder="搜索成员姓名或分工…（↑↓ 选择）" />
            <div class="sm-split-handoff-list" id="smSplitHandoffList">${renderSplitHandoffListInnerHtml()}</div>
          </div>
          <div class="sm-split-handoff-col-right">
            <div class="sm-split-handoff-note-hd">
              <span id="smSplitHandoffNoteLbl">同步云效评论${hasNote ? `（${noteText.trim().length} 字）` : ''}</span>
              <div class="sm-split-handoff-note-acts">
                ${sources.length > 1 && !allSourcesSelected ? `<button type="button" class="sb-mini-act" data-sm-split-handoff-fill-all="1" title="勾选全部可用分析模块并填入">全选</button>` : ''}
                <button type="button" class="sb-mini-act" data-sm-split-handoff-clear="1"${hasNote ? '' : ' style="display:none"'}>清空</button>
              </div>
            </div>
            ${sources.length > 0 ? `
            <div class="sm-split-handoff-picks" role="group" aria-label="选择要填入的评论内容">
              ${sources.map(src => {
                const on = activeKeySet.has(src.key);
                return `<button type="button" class="sm-split-handoff-pick${on ? ' active' : ''}" data-sm-split-handoff-src="${esc(src.key)}" aria-pressed="${on ? 'true' : 'false'}">${on ? '☑' : '☐'} ${esc(src.label)}</button>`;
              }).join('')}
            </div>` : ''}
            <div class="sm-handoff-md-shell">
              <div class="md-toolbar" data-md-scope="split-handoff">
                <div class="md-tb-grp">
                  <button class="md-tb-btn" type="button" data-md-act="bold" data-md-scope="split-handoff" title="加粗 (Ctrl+B)">B</button>
                  <button class="md-tb-btn is-italic" type="button" data-md-act="italic" data-md-scope="split-handoff" title="斜体 (Ctrl+I)">I</button>
                  <button class="md-tb-btn is-strike" type="button" data-md-act="strike" data-md-scope="split-handoff" title="删除线">S</button>
                  <span class="md-tb-sep"></span>
                  <button class="md-tb-btn" type="button" data-md-act="h3" data-md-scope="split-handoff" title="标题">H</button>
                  <button class="md-tb-btn" type="button" data-md-act="ul" data-md-scope="split-handoff" title="无序列表">• 列表</button>
                  <button class="md-tb-btn" type="button" data-md-act="ol" data-md-scope="split-handoff" title="有序列表">1. 序号</button>
                  <button class="md-tb-btn" type="button" data-md-act="quote" data-md-scope="split-handoff" title="引用块">&gt; 引用</button>
                  <span class="md-tb-sep"></span>
                  <button class="md-tb-btn is-mono" type="button" data-md-act="code" data-md-scope="split-handoff" title="行内代码">&lt;/&gt;</button>
                  <button class="md-tb-btn is-mono" type="button" data-md-act="codeblock" data-md-scope="split-handoff" title="代码块">{ }</button>
                  <button class="md-tb-btn" type="button" data-md-act="link" data-md-scope="split-handoff" title="插入超链接">链接</button>
                </div>
                <button class="md-tb-btn${isSrc ? ' active' : ''}" type="button" data-md-mode-toggle="split-handoff" title="${isSrc ? '切换回 Markdown 所见即所得预览编辑模式' : '切换到 Markdown 源码模式'}">${isSrc ? '所见即所得' : '源码'}</button>
              </div>
              ${isSrc
                ? `<textarea class="native-ta sm-split-handoff-note" id="splitHandoffNoteSrc" rows="8" data-sm-split-handoff-note="1" placeholder="可选：输入 Markdown 评论内容（Ctrl+Enter 确认）">${esc(noteText)}</textarea>`
                : `<div class="md-wysiwyg is-split-handoff${hasNote ? '' : ' is-empty'}" id="splitHandoffWysiwyg" contenteditable="true" data-placeholder="可选：勾选上方分析模块或直接编辑，转派时同步发布为云效评论（Ctrl+Enter 确认）">${renderedWysiwyg}</div>`}
            </div>
          </div>
        </div>
      </div>
      <div class="modal-ft">
        <span class="sm-split-handoff-picked-bar" id="smSplitHandoffPickedBar">${canConfirm ? `转派目标：<strong>${esc(selName || selId)}</strong>` : '<span class="sm-muted">请在左侧选择转派成员</span>'}</span>
        <div style="display:flex;align-items:center;gap:8px;flex-shrink:0">
          <button type="button" class="btn" data-sm-split-handoff-close="1">取消</button>
          <button type="button" class="btn primary" id="smSplitHandoffConfirmBtn" data-sm-split-handoff-confirm="1"${closeAfter ? ' data-sm-close-after="1"' : ''}${canConfirm ? '' : ' disabled'}>${esc(confirmLbl)}</button>
        </div>
      </div>`;

    const listEl = box.querySelector('#smSplitHandoffList');
    if (listEl && prevListScroll > 0) listEl.scrollTop = prevListScroll;
  }

  const autoSizePendingEls = new Set();
  let autoSizeRafId = 0;

  function flushAutoSizeSplitTextareas() {
    autoSizeRafId = 0;
    const els = [...autoSizePendingEls].filter(el => el && el.isConnected && el.tagName === 'TEXTAREA');
    autoSizePendingEls.clear();
    if (!els.length) return;
    const specs = els.map(el => {
      const isPrompt = el.matches('[data-sm-split-extra-prompt]');
      const isClarifyAsk = el.matches('[data-sm-clarify-ask-input]');
      const isMemberResp = el.matches('[data-sm-split-member-resp]');
      const isAcc = el.dataset.smSplitField === 'acceptance';
      const isYxDesc = el.dataset.smSplitField === 'yunxiaoDescription';
      const isInlinePrompt = isPrompt && Boolean(el.closest('.sm-split-composer.is-inline'));
      const isCompactPrompt = isPrompt && Boolean(el.closest('.sm-split-composer.is-compact'));
      const minH = isMemberResp ? 76 : (isClarifyAsk ? 52 : (isPrompt ? (isInlinePrompt ? 32 : (isCompactPrompt ? 44 : 62)) : (isAcc ? 46 : (isYxDesc ? 120 : 76))));
      const maxH = isMemberResp ? 260 : (isClarifyAsk ? 140 : (isPrompt ? (isInlinePrompt ? 140 : 220) : (isAcc ? 160 : (isYxDesc ? 360 : 240))));
      return { el, minH, maxH };
    });
    for (const s of specs) s.el.style.height = 'auto';
    for (const s of specs) s.sh = s.el.scrollHeight || s.minH;
    for (const s of specs) {
      const nextH = Math.max(s.minH, Math.min(s.sh + 2, s.maxH));
      s.el.style.height = nextH + 'px';
      s.el.style.overflowY = s.sh > s.maxH ? 'auto' : 'hidden';
    }
  }

  function autoSizeSplitTextarea(el) {
    if (!el || el.tagName !== 'TEXTAREA') return;
    autoSizePendingEls.add(el);
    if (!autoSizeRafId) {
      autoSizeRafId = requestAnimationFrame(flushAutoSizeSplitTextareas);
    }
  }

  function autoSizeAllSplitTextareas(root) {
    if (!root) return;
    root.querySelectorAll('textarea.sm-split-ta, textarea.sm-split-prompt-ta, textarea.sm-clarify-followup-ta, textarea.sm-split-member-resp-ta').forEach(autoSizeSplitTextarea);
  }

  function calcSplitMemberNameWidth(name) {
    return Math.min(180, Math.max(96, String(name || '').length * 15 + 28));
  }

  function renderSplitMembersBodyInnerHtml(members, activeRoleOptions) {
    const draftList = Array.isArray(S.splitMembersDraft) ? S.splitMembersDraft : [];
    const q = String(S.splitMembersSearch || '').trim();
    const qLow = q.toLowerCase();
    const roleFilter = S.splitMembersRoleFilter || 'all';
    const usedKeys = new Set();
    for (const d of draftList) {
      const did = String(d?.id || '').trim().toLowerCase();
      const dnm = String(d?.name || '').trim().toLowerCase();
      if (did) usedKeys.add(did);
      if (dnm) usedKeys.add(dnm);
    }
    const serviceAccountRe = /^(dns|oss|bot|admin|system|noreply|test|yinta-website-|ci-|cd-|deploy)/i;
    const availMembers = (members || []).filter(m => {
      if (!m || (!m.id && !m.name)) return false;
      const mid = String(m.id || '').trim().toLowerCase();
      const mnm = String(m.name || '').trim().toLowerCase();
      if ((mid && usedKeys.has(mid)) || (mnm && usedKeys.has(mnm))) return false;
      if (!qLow) {
        if (serviceAccountRe.test(mnm)) return false;
        return true;
      }
      return mnm.includes(qLow) || mid.includes(qLow);
    });
    const shownQuick = qLow ? availMembers.slice(0, 12) : [];
    const exactAvailHit = qLow && availMembers.some(m => String(m.name || '').trim().toLowerCase() === qLow);
    const alreadyInDraft = qLow && usedKeys.has(qLow);
    const roleCounts = new Map();
    draftList.forEach(d => {
      (d.roles || []).forEach(rk => {
        const k = String(rk || '').toLowerCase();
        roleCounts.set(k, (roleCounts.get(k) || 0) + 1);
      });
    });
    const visibleIndexed = draftList
      .map((mp, mIdx) => ({ mp, mIdx }))
      .filter(({ mp }) => {
        if (roleFilter !== 'all' && !(mp.roles || []).some(rk => String(rk).toLowerCase() === roleFilter)) {
          return false;
        }
        if (!qLow) return true;
        const hay = `${mp.name || ''} ${mp.responsibility || ''}`.toLowerCase();
        return hay.includes(qLow);
      });
    const yxByName = new Map();
    (members || []).forEach(m => {
      const nm = String(m?.name || '').trim().toLowerCase();
      if (nm && m.id && !yxByName.has(nm)) yxByName.set(nm, m);
    });
    return `
      ${(shownQuick.length > 0 || (q && !exactAvailHit && !alreadyInDraft)) ? `
      <div class="sm-split-member-quick-bar">
        <span class="sm-muted" style="font-size:11px;flex-shrink:0">快速添加：</span>
        ${shownQuick.map(m => `<button type="button" class="sm-split-member-quick-chip" data-sm-split-member-quick="${esc(m.id || '')}" data-sm-split-member-qname="${esc(m.name || m.id || '')}">+ ${esc(m.name || m.id)}</button>`).join('')}
        ${q && !exactAvailHit && !alreadyInDraft ? `<button type="button" class="sm-split-member-quick-chip" data-sm-split-member-quick="" data-sm-split-member-qname="${esc(q)}">+ 手动添加「${esc(q)}」</button>` : ''}
      </div>` : ''}
      ${draftList.length >= 4 ? `
      <div class="sm-split-member-filter-bar">
        <button type="button" class="sm-split-role-chip is-compact${roleFilter === 'all' ? ' active' : ''}" data-sm-split-member-filter="all">全部 (${draftList.length})</button>
        ${activeRoleOptions.filter(r => roleCounts.get(r.value) > 0).map(r => `<button type="button" class="sm-split-role-chip is-compact is-tone-${esc(r.tone)}${roleFilter === r.value ? ' active' : ''}" data-sm-split-member-filter="${esc(r.value)}"><i class="sm-split-role-dot is-tone-${esc(r.tone)}"></i><span>${esc(r.label)} (${roleCounts.get(r.value)})</span></button>`).join('')}
      </div>` : ''}
      <div class="sm-split-members-mgr-list is-modal-grid">
        ${visibleIndexed.length === 0
          ? `<div class="sm-muted sm-split-members-empty">${draftList.length === 0 ? '暂无成员分工，在上方搜索框输入姓名快速添加，或点击右上角「+ 手动添加」' : '无匹配成员'}</div>`
          : visibleIndexed.map(({ mp, mIdx }) => {
              const roleSet = new Set((mp.roles || []).map(x => String(x).toLowerCase()));
              const isBound = Boolean(String(mp.id || '').trim());
              const matchYx = !isBound && mp.name ? yxByName.get(String(mp.name).trim().toLowerCase()) : null;
              const incomplete = S.splitMembersIncompleteIdx === mIdx;
              const rolesExpanded = S.splitMembersRolesOpenIdx === mIdx || roleSet.size === 0;
              const visibleRoles = rolesExpanded
                ? activeRoleOptions
                : activeRoleOptions.filter(r => roleSet.has(r.value));
              return `
            <div class="sm-split-member-card${incomplete ? ' is-incomplete' : ''}" data-sm-split-member-card="${mIdx}">
              <div class="sm-split-member-card-hd">
                <div class="sm-split-member-name-wrap">
                  <input type="text" class="native-input sm-split-member-name-inp" style="width:${calcSplitMemberNameWidth(mp.name)}px" data-sm-split-member-name="${mIdx}" value="${esc(mp.name || '')}" placeholder="成员姓名" maxlength="32" />
                  ${isBound
                    ? `<span class="sm-split-mem-badge is-bound" title="已关联云效账号">云效</span>`
                    : (matchYx
                        ? `<button type="button" class="sm-split-mem-badge is-bind-act" data-sm-split-member-bind="${mIdx}:${esc(matchYx.id)}" title="关联到云效成员 ${esc(matchYx.name)}">关联云效</button>`
                        : `<span class="sm-split-mem-badge is-unbound" title="纯文本成员，未绑定云效账号">未关联</span>`)}
                </div>
                <button type="button" class="icon-btn sm-split-member-del-btn" data-sm-split-member-del="${mIdx}" title="移除">✕</button>
              </div>
              <div class="sm-split-member-role-tags">
                ${visibleRoles.map(r => `<button type="button" class="sm-split-role-chip is-compact is-tone-${esc(r.tone)}${roleSet.has(r.value) ? ' active' : ''}" data-sm-split-member-role="${mIdx}:${esc(r.value)}"><i class="sm-split-role-dot is-tone-${esc(r.tone)}"></i><span>${esc(r.label)}</span></button>`).join('')}
                ${roleSet.size > 0 ? `<button type="button" class="sm-split-member-role-add-btn${rolesExpanded ? ' active' : ''}" data-sm-split-member-roles-expand="${mIdx}" title="${rolesExpanded ? '收起未选端' : '调整所属端'}">${rolesExpanded ? '完成' : '+ 端'}</button>` : ''}
              </div>
              <textarea class="native-ta sm-split-member-resp-ta" rows="3" data-sm-split-member-resp="${mIdx}" placeholder="负责的模块、服务或接口范围（如：OONA 社区内容、模板发布、相似款推荐接口）" maxlength="400">${esc(mp.responsibility || '')}</textarea>
            </div>`;
            }).join('')}
      </div>`;
  }

  function closeSplitMembersModal() {
    S.splitMembersOpen = false;
    S.splitMembersIncompleteIdx = -1;
    S.splitMembersRolesOpenIdx = -1;
    closeModal($('#splitMembersModal'));
  }

  function renderSplitMembersModal(opts = {}) {
    const modal = $('#splitMembersModal');
    if (!modal) return;
    if (!S.splitMembersOpen) {
      closeModal(modal);
      return;
    }
    if (!modal.classList.contains('open')) openModal(modal);
    const box = ensureModalBox(modal, 'sm-split-members-modal-box');
    if (!box) return;
    const prevScroll = box.querySelector('.sm-split-members-modal-body')?.scrollTop || 0;
    if (!box.classList.contains('is-modal-positioned')) {
      box.style.width = 'min(960px, 92vw)';
      box.style.maxHeight = '86vh';
    }
    const members = Array.isArray(S.splitProposal?.members) ? S.splitProposal.members : [];
    const activeRoleOptions = getSplitRoleOptions();
    const draftList = Array.isArray(S.splitMembersDraft) ? S.splitMembersDraft : [];
    const yxByName = new Map();
    members.forEach(m => {
      const nm = String(m?.name || '').trim().toLowerCase();
      if (nm && m.id && !yxByName.has(nm)) yxByName.set(nm, m);
    });
    let boundCount = 0;
    let bindableCount = 0;
    draftList.forEach(d => {
      if (String(d?.id || '').trim()) {
        boundCount++;
      } else if (d?.name && yxByName.has(String(d.name).trim().toLowerCase())) {
        bindableCount++;
      }
    });

    box.innerHTML = `
      <div class="modal-hd">
        <div style="display:flex;align-items:center;gap:8px;min-width:0;flex:1">
          <strong style="font-size:14px">成员分工</strong>
          <span class="sm-badge-pill">${draftList.length} 人</span>
        </div>
        <div style="display:flex;align-items:center;gap:7px;flex-shrink:0">
          ${bindableCount > 0 ? `<button type="button" class="btn sm-mini-btn" data-sm-split-members-bind-all="1" title="按姓名批量关联已加载的云效成员账号">一键关联云效 (${bindableCount})</button>` : ''}
          <button type="button" class="btn sm-mini-btn" data-sm-split-member-add="1">+ 手动添加</button>
          <button type="button" class="icon-btn" data-sm-split-members-close="1" aria-label="关闭">${SM_ICONS.close}</button>
        </div>
      </div>
      <div class="sm-split-members-modal-top">
        ${(() => {
          const { project: pm, orgOnly: om } = splitMembersByScope(members);
          const ph = members.length
            ? (om.length > 0 ? `搜索本项目 ${pm.length} 人（含组织共 ${members.length} 人）添加，或筛选已有分工…` : `搜索 ${members.length} 位云效成员添加，或筛选已有分工…`)
            : '输入姓名筛选或快速添加…';
          return `<input type="text" class="native-input sm-split-member-search-inp" data-sm-split-member-search="1" value="${esc(S.splitMembersSearch || '')}" placeholder="${esc(ph)}" />`;
        })()}
      </div>
      <div class="modal-body sm-split-members-modal-body" id="smSplitMembersBody">
        ${renderSplitMembersBodyInnerHtml(members, activeRoleOptions)}
      </div>
      <div class="modal-ft">
        <span class="sm-muted" style="font-size:12px">已配置 ${draftList.length} 人${members.length ? ` · ${boundCount} 人已关联云效账号` : ''}</span>
        <div style="display:flex;align-items:center;gap:8px">
          <button type="button" class="btn" data-sm-split-members-close="1">取消</button>
          <button type="button" class="btn primary" data-sm-split-members-save="1">保存分工</button>
        </div>
      </div>`;

    const bodyEl = box.querySelector('.sm-split-members-modal-body');
    if (bodyEl) {
      autoSizeAllSplitTextareas(bodyEl);
      if (opts.scrollToBottom) bodyEl.scrollTop = bodyEl.scrollHeight;
      else if (prevScroll > 0) bodyEl.scrollTop = prevScroll;
    }
  }

  function renderSplitEditorBodyHtml(t) {
    const prop = S.splitProposal;
    const mode = S.splitMode || prop?.mode || 'requirement';
    const isReqMode = mode === 'requirement';
    const canYX = Boolean(prop?.canCreateYunxiao);
    const members = Array.isArray(prop?.members) ? prop.members : [];
    const yxProjects = Array.isArray(prop?.yunxiaoProjects) ? prop.yunxiaoProjects : [];
    const yxSprints = Array.isArray(prop?.sprints) ? prop.sprints : [];
    const yxVersions = Array.isArray(prop?.versions) ? prop.versions : [];
    const activeYxProjId = S.splitYunxiaoProjectId || prop?.yunxiaoProjectId || '';
    const existingChildren = Array.isArray(t?.splitChildren) ? t.splitChildren : [];
    const totalSplitCnt = C()?.getTaskSplitChildCount ? C().getTaskSplitChildCount(t) : existingChildren.length;
    const isSplitChild = Boolean(C()?.isOwnTaskSplitChild ? C().isOwnTaskSplitChild(t) : C()?.getTaskSplitOrigin?.(t));
    const activeRoleOptions = getSplitRoleOptions();
    const savedDefaults = prop?.savedRoleAssignees && typeof prop.savedRoleAssignees === 'object'
      ? Object.entries(prop.savedRoleAssignees)
          .filter(([, v]) => v && (v.name || v.id))
          .sort(([a], [b]) => {
            const ia = activeRoleOptions.findIndex(r => r.value === a);
            const ib = activeRoleOptions.findIndex(r => r.value === b);
            return (ia < 0 ? 99 : ia) - (ib < 0 ? 99 : ib);
          })
      : [];
    const stats = computeSplitFooterStats();
    const repoCandidates = collectSplitRepoCandidates(t);
    const hasRepos = repoCandidates.length > 0;
    const lockedSet = new Set(S.splitLockedRoles || []);
    const hasResults = S.splitItems.length > 0;
    const clarReport = prop?.clarification || null;
    const isDraftHeld = Boolean(clarReport?.draftHeld && !hasResults);
    const curJob = getSplitJobForTask(S.splitTaskId);
    const isJobBusy = Boolean(S.splitLoading || (curJob && isSplitJobActiveStatus(curJob.status)));
    const helperStations = getSplitHelperStations();
    const curStationObj = helperStations.find(st => String(st.id) === String(S.splitStation || ''));
    const curSubAgents = getSplitSubAgentsForStation(S.splitStation || '');
    const curModels = getSplitModelsForStation(S.splitStation || '', S.splitSubAgent || '');
    const showEffort = splitStationSupportsEffort(S.splitStation || '', S.splitSubAgent || '');

    const { project: projMembersList, orgOnly: orgOnlyMembersList } = splitMembersByScope(members);
    const projMemberCount = projMembersList.length > 0 ? projMembersList.length : members.length;
    const memberCountTitle = orgOnlyMembersList.length > 0
      ? `当前项目 ${projMemberCount} 人（选人时另含组织内 ${orgOnlyMembersList.length} 人可搜索）`
      : `当前项目 ${projMemberCount} 人`;
    const syncMetaParts = [`项目 ${projMemberCount}人`];
    if (prop?.syncedCommentCount > 0) syncMetaParts.push(`${prop.syncedCommentCount}评论`);
    if (prop?.historyMatchCount > 0) syncMetaParts.push(`参考 ${prop.historyMatchCount} 条历史`);
    const isNonYxTask = t?.source !== 'yunxiao';
    const showYxProjSelect = canYX && yxProjects.length > 0 && (isNonYxTask || yxProjects.length > 1);
    const yxProjCtrlHtml = showYxProjSelect
      ? `<select class="native-sel sm-split-yx-proj-sel" data-sm-split-yx-project="1"${isJobBusy || S.splitPreparing ? ' disabled' : ''} title="选择新建云效需求/缺陷/任务的目标项目">
          ${yxProjects.map(p => `<option value="${esc(p.id)}"${p.id === activeYxProjId ? ' selected' : ''}>${esc(p.name)}</option>`).join('')}
        </select>`
      : `<strong>${esc(prop?.yunxiaoProjectName || t?.sourceProject || '默认项目')}</strong>`;
    const yxSprintBulkHtml = canYX && yxSprints.length > 0
      ? `<span class="sm-split-yx-proj-grp">迭代：<select class="native-sel sm-split-yx-proj-sel" style="min-width:136px;max-width:240px" data-sm-split-yx-sprint-all="1"${isJobBusy || S.splitPreparing ? ' disabled' : ''} title="批量设置所有子单的默认迭代">
          <option value="">不指定</option>
          ${yxSprints.map(sp => `<option value="${esc(sp.id)}"${(S.splitDefaultSprintId || prop?.defaultSprintId || '') === sp.id ? ' selected' : ''}>${esc(formatSprintOptionLabel(sp))}</option>`).join('')}
        </select></span>`
      : '';
    const mergedIds = (Array.isArray(S.splitMergedTaskIds) && S.splitMergedTaskIds.length)
      ? S.splitMergedTaskIds
      : (Array.isArray(prop?.mergedTasks) ? prop.mergedTasks.map(m => m.id).filter(Boolean) : []);
    const mergedTasksHtml = mergedIds.length > 0
      ? `<div class="sm-split-merged-bar" title="合并拆单：确认拆分时将自动为关联任务归档标记">
          <span class="sm-badge-pill accent">合并拆单</span>
          <span class="sm-muted sm-split-merged-lbl">已合并 ${mergedIds.length} 条</span>
          <div class="sm-split-merged-chips">
            ${mergedIds.map(mid => {
              const mtk = getTaskById(mid) || (prop?.mergedTasks || []).find(x => x.id === mid);
              const mTitle = mtk?.title || mid;
              return `<span class="sm-split-merged-chip" title="${esc(mTitle)}"><span class="sm-split-merged-chip-lbl">${esc(mTitle)}</span>${!isJobBusy ? `<button type="button" class="sm-split-merged-rm" data-sm-split-unmerge="${esc(mid)}" title="移出合并">×</button>` : ''}</span>`;
            }).join('')}
          </div>
        </div>`
      : '';
    const yxBanner = (canYX
      ? `<div class="sm-split-yx-bar">
          <span class="sm-badge-pill ok">${isNonYxTask ? '可建云效单' : '云效直连'}</span>
          ${S.splitPreparing ? '<span class="sm-badge-pill">同步中…</span>' : ''}
          <div class="sm-split-yx-meta">
            <span class="sm-split-yx-proj-grp">项目：${yxProjCtrlHtml}</span>
            ${yxSprintBulkHtml}
            <span class="sm-split-yx-stats" style="padding-left:6px" title="${esc(memberCountTitle)}">${esc(syncMetaParts.join(' · '))}</span>
          </div>
        </div>`
      : (S.splitPreparing
        ? `<div class="sm-split-yx-bar is-muted"><span class="sm-badge-pill">同步中</span><span>正在拉取云效项目、成员、评论与附件…</span></div>`
        : `<div class="sm-split-yx-bar is-muted">
            <span class="sm-badge-pill">本地拆解</span>
            <span>当前未连接云效，子任务将创建在星舵本地。</span>
          </div>`)) + mergedTasksHtml;

    const defaultsBar = isReqMode && savedDefaults.length
      ? `<div class="sm-split-defaults-bar is-in-adv">
          <span class="sm-muted sm-split-def-lbl">默认负责人</span>
          <div class="sm-split-def-chips">
            ${savedDefaults.map(([rKey, a]) => {
              const rm = splitRoleMeta(rKey);
              return `<span class="sm-split-def-chip">${esc(rm.label)} → <strong>${esc(a.name || a.id)}</strong><button type="button" data-sm-split-clear-def="${esc(rKey)}" title="清除该角色的默认负责人记忆">×</button></span>`;
            }).join('')}
          </div>
        </div>`
      : '';

    const existingHint = existingChildren.length
      ? `<div class="sm-split-existing">当前原需求已拆过 <strong>${existingChildren.length}</strong> 条子单（${existingChildren.slice(0, 3).map(c => esc((c.roleLabel ? `[${c.roleLabel}] ` : '') + (c.yunxiaoSerial || c.title))).join('、')}${existingChildren.length > 3 ? ' 等' : ''}），本次新增将自动避重。</div>`
      : '';
    const mergedIdSet = new Set(mergedIds);
    const relatedHints = (Array.isArray(prop?.relatedSplitTasks) ? prop.relatedSplitTasks : [])
      .filter(rt => rt && rt.taskId && !mergedIdSet.has(rt.taskId));
    const relatedTasksHtml = relatedHints.length > 0
      ? `<div class="sm-split-existing" style="display:flex;flex-direction:column;gap:5px;border-color:rgba(245,158,11,.42);background:rgba(245,158,11,.08)">
          <div style="font-weight:600;color:var(--warn,#f59e0b)">⚠ 检测到关联单据（请注意避免重复拆单）：</div>
          ${relatedHints.map(rt => {
            const relLbl = rt.relation === 'parent' ? '上游原需求' : (rt.relation === 'child' ? '关联子单' : '同源关联单');
            const stLbl = rt.splitChildrenCount > 0
              ? `已拆 ${rt.splitChildrenCount} 条`
              : (rt.splitJobStatus === 'ready' ? '已有待审方案' : (rt.splitJobStatus === 'analyzing' || rt.splitJobStatus === 'queued' ? '拆单中' : (rt.splitReviewed ? '已标不拆' : '未拆')));
            const titleTxt = (rt.serial ? `${rt.serial} · ` : '') + (rt.title || rt.taskId);
            return `<div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap;font-size:11.5px">
              <span class="sm-badge-pill" style="flex-shrink:0">${esc(relLbl)} · ${esc(stLbl)}</span>
              <span style="flex:1;min-width:120px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap" title="${esc(titleTxt)}">${esc(titleTxt)}</span>
              <button type="button" class="btn sm-mini-btn" data-sm-swb-select="${esc(rt.taskId)}">查看</button>
              <button type="button" class="btn sm-mini-btn" data-sm-split-add-merge="${esc(rt.taskId)}"${isJobBusy ? ' disabled' : ''}>加入合并</button>
              ${rt.splitChildrenCount > 0 ? `<button type="button" class="btn sm-mini-btn" data-sm-split-reviewed="${esc(S.splitTaskId)}" data-sm-reviewed="1" data-sm-reviewed-note="关联单据 ${esc(rt.serial || rt.title || rt.taskId)} 已拆单，本单无需重复拆分" data-sm-close-after="1">标为不拆</button>` : ''}
            </div>`;
          }).join('')}
        </div>`
      : '';

    const repoNameByPath = new Map(repoCandidates.map(c => [c.path.toLowerCase(), c.label]));
    const selectedRepoNames = (S.splitRepoPaths || []).map(p => repoNameByPath.get(String(p || '').toLowerCase()) || String(p || '').replace(/\\/g, '/').split('/').pop() || p);
    const codeInspectReady = S.splitCodeInspectMode === 'auto' || (S.splitCodeInspectMode === 'repos' && selectedRepoNames.length > 0);
    const repoTriggerLabel = S.splitCodeInspectMode === 'auto'
      ? '✦ AI 自动识别'
      : (selectedRepoNames.length > 0
        ? (selectedRepoNames.length <= 2
          ? `已选 ${selectedRepoNames.length} 仓：${selectedRepoNames.join('、')}`
          : `已选 ${selectedRepoNames.length} 仓：${selectedRepoNames.slice(0, 2).join('、')} 等`)
        : '选择查证仓库 / 自动识别（必选）');

    const repoPickerHtml = hasRepos && S.splitInspectCode && S.splitRepoPickerOpen
      ? `<div class="sm-split-repos-box">
          <div class="sm-split-repos-hd">
            <button type="button" class="sm-split-auto-chip${S.splitCodeInspectMode === 'auto' ? ' active' : ''}" data-sm-split-code-mode="auto"${isJobBusy ? ' disabled' : ''}>✦ AI 自动识别</button>
            <input type="text" class="native-input sm-split-repo-search" data-sm-split-repo-search="1" value="${esc(S.splitRepoSearch || '')}" placeholder="搜索仓库（可多选）…" />
            ${selectedRepoNames.length > 0 ? `<button type="button" class="sm-split-role-clear" data-sm-split-clear-repos="1"${isJobBusy ? ' disabled' : ''}>清空 (${selectedRepoNames.length})</button>` : ''}
            <button type="button" class="sm-split-role-clear" data-open-stab="projects" title="编辑仓库用途说明或排除老旧仓库">管理仓库</button>
            <button type="button" class="btn sm-mini-btn" data-sm-split-toggle-repos="1">完成</button>
          </div>
          <div class="sm-split-repos-grid">${renderSplitRepoChipsInner(t)}</div>
        </div>`
      : '';

    const activeRoundIdx = (typeof S.splitHistoryIdx === 'number' && S.splitHistoryIdx >= 0 && S.splitHistoryIdx < (S.splitHistory || []).length)
      ? S.splitHistoryIdx
      : ((S.splitHistory || []).length - 1);
    const turnsBarHtml = (hasResults || Boolean(clarReport)) && (S.splitHistory || []).length > 1
      ? `<div class="sm-split-turns-bar">
          <div class="sm-split-turns-list">
            <span class="sm-split-ctrl-lbl">调整轮次</span>
            ${S.splitHistory.map((h, hIdx) => {
              const isActive = hIdx === activeRoundIdx;
              const isPreflightTurn = !Array.isArray(h.items) || h.items.length === 0;
              const baseLabel = h.prompt
                ? (h.prompt.length > 12 ? h.prompt.slice(0, 12) + '…' : h.prompt)
                : (isPreflightTurn ? '需求预审' : '');
              const tip = h.prompt ? `第 ${h.round} 轮：${h.prompt}` : (isPreflightTurn ? `第 ${h.round} 轮：需求预审` : `第 ${h.round} 轮：初始拆单`);
              return `<button type="button" class="sm-split-turn-pill${isActive ? ' active' : ''}" data-sm-split-restore-round="${hIdx}" title="${esc(tip)}"${isJobBusy ? ' disabled' : ''}>第 ${h.round} 轮${baseLabel ? ` · ${esc(baseLabel)}` : ''}</button>`;
            }).join('')}
          </div>
          <button type="button" class="sm-split-role-clear" data-sm-split-clear-results="1" title="放弃当前拆解与预审结果（支持撤销）"${isJobBusy ? ' disabled' : ''}>放弃结果</button>
        </div>`
      : '';

    const filesHtml = (S.splitFiles || []).length
      ? `<div class="sm-split-files-strip">
          ${S.splitFiles.map((f, fIdx) => {
            const safePath = String(f.storedPath || '').trim();
            const safePrev = String(f.previewUrl || '').trim();
            const hasLocalImg = Boolean(f.isImage && safePath);
            const hasInlineData = Boolean(f.isImage && safePrev);
            const previewAttrs = hasLocalImg
              ? `data-inline-local-path="${esc(safePath)}" data-open-local-image="${esc(safePath)}" data-file-task="${esc(S.splitTaskId || '')}" data-inline-alt="${esc(f.name)}"`
              : (hasInlineData
                  ? `data-lb-src="${esc(safePrev)}" data-lb-title="${esc(f.name)}"`
                  : (safePath ? `data-open-local-file="${esc(safePath)}" data-file-task="${esc(S.splitTaskId || '')}"` : ''));
            const thumbHtml = f.isImage
              ? `<span class="sm-split-file-thumb-box"><img class="sm-split-file-thumb" ${hasLocalImg ? 'data-inline-local-img="1"' : ''} ${safePrev ? `src="${esc(safePrev)}" data-hydrated="1"` : ''} alt="" /></span>`
              : '<span class="sm-split-file-ico">📎</span>';
            return `
            <span class="sm-split-file-chip${f.isImage ? ' is-img' : ''}">
              <button type="button" class="sm-split-file-preview" ${previewAttrs} title="${f.isImage ? '点击放大预览：' : '点击打开：'}${esc(f.name)}">
                ${thumbHtml}
                <span class="sm-split-file-name">${esc(f.name)}</span>
              </button>
              <button type="button" class="sm-split-file-rm" data-sm-split-rm-file="${fIdx}" title="移除">×</button>
            </span>`;
          }).join('')}
        </div>`
      : '';

    const savedRulesTrim = String(prop?.projectSplitRules || '').trim();
    const draftRulesTrim = String(S.splitProjectRulesDraft || '').trim();
    const hasRulesSaved = Boolean(savedRulesTrim);
    const hasRulesDirty = draftRulesTrim !== savedRulesTrim;
    const rulesDrawerHtml = S.splitRulesOpen
      ? `<div class="sm-split-rules-box">
          <div class="sm-split-rules-hd">
            <span>项目端与服务分工规则（${esc(prop?.yunxiaoProjectName || t?.sourceProject || '全局')}）</span>
            <button type="button" class="btn sm-mini-btn" data-sm-split-save-rules="1">保存规则</button>
          </div>
          <textarea class="native-ta sm-split-rules-ta" rows="3" data-sm-split-rules-input="1" placeholder="例：\n- 仅新增页面/UI交互或不兼容入参时拆 APP；纯服务端透传不拆 APP\n- bffoona / appmng 归自己；算法推荐策略归欧阳文">${esc(S.splitProjectRulesDraft || '')}</textarea>
        </div>`
      : '';

    const rolesDrawerHtml = S.splitRolesManageOpen
      ? (() => {
          const draftRoles = Array.isArray(S.splitRolesDraft) ? S.splitRolesDraft : [];
          return `<div class="sm-split-rules-box sm-split-roles-mgr">
            <div class="sm-split-rules-hd">
              <span>自定义拆单端</span>
              <div style="display:flex;align-items:center;gap:6px">
                <button type="button" class="sm-split-role-clear" data-sm-split-roles-reset="1">恢复默认</button>
                <button type="button" class="btn sm-mini-btn" data-sm-split-roles-add="1">+ 新增</button>
                <button type="button" class="btn primary sm-mini-btn" data-sm-split-roles-save="1">保存</button>
                <button type="button" class="sm-split-role-clear" data-sm-split-roles-close="1" title="关闭">✕</button>
              </div>
            </div>
            <div class="sm-split-roles-mgr-list">
              ${draftRoles.map((dr, rIdx) => {
                const popOpen = S.splitRoleTonePopIdx === rIdx;
                return `
                <div class="sm-split-roles-mgr-row">
                  <div class="sm-split-tone-wrap">
                    <button type="button" class="sm-split-tone-trigger${popOpen ? ' open' : ''}" data-sm-split-role-swatch="${rIdx}" title="切换色标">
                      <span class="sm-split-tone-swatch is-tone-${esc(dr.tone || 'other')}"></span>
                    </button>
                  </div>
                  <input type="text" class="native-input sm-split-role-lbl-inp" data-sm-split-role-draft-lbl="${rIdx}" value="${esc(dr.label || '')}" placeholder="端名称，如：运维部署" maxlength="24" />
                  <select class="native-sel sm-split-role-own-sel" data-sm-split-role-draft-own="${rIdx}" title="默认归属">
                    <option value="other"${dr.ownerScope !== 'self' ? ' selected' : ''}>他人协作</option>
                    <option value="self"${dr.ownerScope === 'self' ? ' selected' : ''}>自己负责</option>
                  </select>
                  <button type="button" class="sm-split-move-btn" data-sm-split-role-move="up:${rIdx}" title="上移"${rIdx === 0 ? ' disabled' : ''}>↑</button>
                  <button type="button" class="sm-split-move-btn" data-sm-split-role-move="down:${rIdx}" title="下移"${rIdx === draftRoles.length - 1 ? ' disabled' : ''}>↓</button>
                  <button type="button" class="icon-btn" data-sm-split-role-del="${rIdx}" title="删除"${draftRoles.length <= 1 ? ' disabled' : ''}>✕</button>
                </div>
                ${popOpen ? `<div class="sm-split-tone-bar" role="listbox">${SPLIT_ROLE_TONES.map(tn => `<button type="button" class="sm-split-tone-swatch is-tone-${tn}${dr.tone === tn ? ' active' : ''}" data-sm-split-role-tone="${rIdx}:${tn}" aria-label="${tn}"></button>`).join('')}</div>` : ''}`;
              }).join('')}
            </div>
          </div>`;
        })()
      : '';

    const activeMemberProfiles = getSplitMemberProfiles();
    const membersDrawerHtml = '';

    const lockedItemCount = S.splitItems.filter(it => it.locked).length;
    const hasAnyResult = hasResults || isDraftHeld;
    const useInlineRefineBar = hasResults && !isJobBusy && !S.splitConfigExpanded && !S.splitRulesOpen && !(S.splitFiles || []).length;
    const hideTopConfig = hasAnyResult && !S.splitConfigExpanded;
    const quickRefineChipsHtml = hasResults && !isJobBusy ? `
        <div class="sm-split-refine-chips${useInlineRefineBar && !S.splitRefineChipsOpen ? ' is-collapsible' : ''}" aria-label="快捷微调">
          ${[
            { lbl: '拆更细', text: '把粒度再拆细一些，拆清各子模块改动与验收边界' },
            { lbl: '合并精简', text: '把同一人负责的耦合项合并精简，减少冗余子单' },
            { lbl: '补验收要点', text: '为每条子任务补全可量化核验的验收标准与边界回归项' },
            { lbl: '明确接口契约', text: '明确前后端/服务间的接口路径、出入参与兼容约束' },
            { lbl: '重配负责人', text: '严格对照团队成员分工重新核对并调整每条子任务的负责人' },
          ].map(ch => `<button type="button" class="sm-split-refine-chip" data-sm-split-quick-refine="${esc(ch.text)}">${esc(ch.lbl)}</button>`).join('')}
        </div>` : '';
    const composerHtml = useInlineRefineBar ? `
      <div class="sm-split-composer is-compact is-inline${S.splitRefineChipsOpen ? ' is-chips-open' : ''}" data-sm-split-dropzone="1">
        <input type="file" id="smSplitFilePicker" multiple style="display:none" />
        <input type="file" id="smSplitItemFilePicker" multiple style="display:none" />
        ${turnsBarHtml}
        <div class="sm-split-refine-inline">
          <textarea id="smSplitExtraPrompt" class="native-ta sm-split-prompt-ta" rows="1" data-sm-split-extra-prompt="1" placeholder="输入追问或微调（Ctrl+Enter）…">${esc(S.splitExtraPrompt || '')}</textarea>
          <button type="button" class="btn sm-mini-btn${S.splitRefineChipsOpen ? ' active' : ''}" data-sm-split-toggle-chips="1" title="展开或收起快捷微调指令">快捷 ▾</button>
          <button type="button" class="btn sm-mini-btn${S.splitMembersOpen ? ' active' : ''}" data-sm-split-toggle-members="1" title="配置具体成员负责的模块与职责">${activeMemberProfiles.length ? `<i class="s-dot ok" style="margin-right:3px"></i>` : ''}成员${activeMemberProfiles.length ? `(${activeMemberProfiles.length})` : ''}</button>
          <button type="button" class="btn sm-mini-btn${S._splitResetArmedTaskId === S.splitTaskId ? ' danger' : ''}" data-sm-split-reset-ai="1" title="放弃当前拆单结果和追问记录，从头重新 AI 拆单">${SM_ICONS.undo}<span>${S._splitResetArmedTaskId === S.splitTaskId ? '再点确认重拆' : '放弃重拆'}</span></button>
          <button type="button" class="btn sm-tpl-enable-btn sm-mini-btn" data-sm-split-regen="ai">${SM_ICONS.spark}<span>${lockedItemCount > 0 ? `追问 (保${lockedItemCount})` : '追问调整'}</span></button>
          <button type="button" class="btn sm-mini-btn" data-sm-split-toggle-cfg="1" title="展开附件、规则、模型、重拆等高级参数">更多 ▾</button>
        </div>
        ${quickRefineChipsHtml}
      </div>` : `
      <div class="sm-split-composer${hasResults ? ' is-compact' : ''}" data-sm-split-dropzone="1">
        ${hideTopConfig ? `
        <div class="sm-split-compact-cfg">
          <span class="sm-muted">拆单配置：${esc(curStationObj?.name || '自动工位')}${S.splitModel ? ` · ${esc(S.splitModel)}` : ''}${lockedSet.size ? ` · 锁定 ${lockedSet.size} 端` : ''}</span>
          <div style="display:flex;align-items:center;gap:8px;flex-shrink:0">
            ${(S.splitHistory || []).length <= 1 ? `<button type="button" class="sm-split-role-clear" data-sm-split-clear-results="1"${isJobBusy ? ' disabled' : ''}>放弃结果</button>` : ''}
            <button type="button" class="sb-mini-act" data-sm-split-toggle-cfg="1">展开参数 ▾</button>
          </div>
        </div>` : `
        ${isReqMode ? `
        <div class="sm-split-roles-row is-stacked">
          <div class="sm-split-roles-hd">
            <span class="sm-split-ctrl-lbl">锁定端</span>
            <div style="display:flex;align-items:center;gap:6px">
              ${lockedSet.size > 0 ? `<button type="button" class="sm-split-role-clear" data-sm-split-lock-clear="1"${isJobBusy ? ' disabled' : ''}>自动判断</button>` : ''}
              <button type="button" class="sm-split-role-chip is-manage${S.splitRolesManageOpen ? ' active' : ''}" data-sm-split-manage-roles="1" title="自定义或排序拆单端"${isJobBusy ? ' disabled' : ''}>⚙ 管理端</button>
            </div>
          </div>
          <div class="sm-split-role-chips">
            ${activeRoleOptions.map(r => `
              <button type="button" class="sm-split-role-chip is-tone-${esc(r.tone)}${lockedSet.has(r.value) ? ' active' : ''}" data-sm-split-lock-role="${esc(r.value)}"${isJobBusy ? ' disabled' : ''}><i class="sm-split-role-dot is-tone-${esc(r.tone)}"></i><span>${esc(r.label)}</span></button>`).join('')}
          </div>
        </div>
        ${rolesDrawerHtml}` : ''}
        ${(() => {
          const advParts = [curStationObj?.name || S.splitStation || '自动'];
          if (S.splitModel) advParts.push(S.splitModel);
          if (showEffort && S.splitEffort) {
            advParts.push({ low: '低思考', medium: '中思考', high: '高思考' }[S.splitEffort] || S.splitEffort);
          }
          if (hasRepos) {
            if (!S.splitInspectCode) advParts.push('不查代码');
            else if (S.splitCodeInspectMode === 'repos' && selectedRepoNames.length > 0) advParts.push(`${selectedRepoNames.length}仓查证`);
            else if (!codeInspectReady) advParts.push('待选仓库');
          }
          if (isReqMode && savedDefaults.length > 0) advParts.push(`${savedDefaults.length}项预设`);
          const advTitle = isReqMode ? '引擎与默认负责人' : '引擎与代码查证';
          const advNeedsAttn = Boolean(hasRepos && S.splitInspectCode && !codeInspectReady);
          return `
        <div class="sm-split-adv-wrap${S.splitAdvConfigOpen ? ' is-open' : ''}">
          <div class="sm-split-adv-bar">
            <button type="button" class="sm-split-adv-toggle${S.splitAdvConfigOpen ? ' is-open' : ''}${advNeedsAttn ? ' is-warn' : ''}" data-sm-split-toggle-adv="1" aria-expanded="${S.splitAdvConfigOpen ? 'true' : 'false'}" title="展开或收起执行工位、模型、思考强度、代码查证与默认负责人预设">
              <span class="sm-split-adv-label">${advTitle}</span>
              <span class="sm-split-adv-sep">·</span>
              <span class="sm-split-adv-summary">${esc(advParts.join(' · '))}</span>
              <span class="sm-split-adv-arrow" aria-hidden="true">${S.splitAdvConfigOpen ? '▾' : '▸'}</span>
            </button>
            ${hasResults ? `<button type="button" class="sb-mini-act" data-sm-split-toggle-cfg="1" style="margin-left:auto">收起 ▴</button>` : ''}
          </div>
          ${S.splitAdvConfigOpen ? `
          <div class="sm-split-adv-panel">
            <div class="sm-split-engine-row">
              <label class="sm-split-ctrl">
                <span>工位</span>
                <select class="native-sel sm-split-station-sel" data-sm-split-station="1"${isJobBusy ? ' disabled' : ''}>
                  <option value=""${!S.splitStation ? ' selected' : ''}>自动（跟随默认）</option>
                  ${helperStations.map(st => `<option value="${esc(st.id)}"${String(S.splitStation || '') === String(st.id) ? ' selected' : ''}>${esc(st.name || st.id)}</option>`).join('')}
                  ${S.splitStation && !curStationObj ? `<option value="${esc(S.splitStation)}" selected>${esc(S.splitStation)}</option>` : ''}
                </select>
              </label>
              ${curSubAgents.length ? `
              <label class="sm-split-ctrl">
                <span>子体</span>
                <select class="native-sel sm-split-subagent-sel" data-sm-split-sub-agent="1"${isJobBusy ? ' disabled' : ''}>
                  <option value=""${!S.splitSubAgent ? ' selected' : ''}>跟随默认</option>
                  ${curSubAgents.map(a => `<option value="${esc(a.id)}"${String(S.splitSubAgent || '').toLowerCase() === a.id.toLowerCase() ? ' selected' : ''}>${esc(a.name)}</option>`).join('')}
                </select>
              </label>` : ''}
              <label class="sm-split-ctrl">
                <span>模型</span>
                <input type="text" class="native-input sm-split-model-inp" list="smSplitModelList" data-sm-split-model="1" value="${esc(S.splitModel || '')}" placeholder="${curModels.length ? esc(curModels[0]) : '工位默认'}"${isJobBusy ? ' disabled' : ''} />
                <datalist id="smSplitModelList">${curModels.map(m => `<option value="${esc(m)}"></option>`).join('')}</datalist>
              </label>
              ${showEffort ? `
              <label class="sm-split-ctrl">
                <span>思考</span>
                <select class="native-sel sm-split-effort-sel" data-sm-split-effort="1"${isJobBusy ? ' disabled' : ''}>
                  <option value=""${!S.splitEffort ? ' selected' : ''}>默认</option>
                  <option value="low"${S.splitEffort === 'low' ? ' selected' : ''}>低</option>
                  <option value="medium"${S.splitEffort === 'medium' ? ' selected' : ''}>中</option>
                  <option value="high"${S.splitEffort === 'high' ? ' selected' : ''}>高</option>
                </select>
              </label>` : ''}
              ${hasRepos ? `
              <div class="sm-split-code-grp">
                <label class="sm-split-chk" title="拆单前只读核查本地代码与调用链，不修改代码">
                  <input type="checkbox" data-sm-split-inspect-code="1"${S.splitInspectCode ? ' checked' : ''}${isJobBusy ? ' disabled' : ''} />
                  <span>读代码查证</span>
                </label>
                ${S.splitInspectCode ? `<button type="button" class="sm-split-repo-trigger${codeInspectReady ? ' is-ready' : ' is-required'}${S.splitRepoPickerOpen ? ' is-open' : ''}" data-sm-split-toggle-repos="1"${isJobBusy ? ' disabled' : ''}><span>${esc(repoTriggerLabel)}</span><span class="sm-split-caret">▾</span></button>` : ''}
              </div>` : ''}
            </div>
            ${repoPickerHtml}
            ${defaultsBar}
          </div>` : ''}
        </div>`;
        })()}`}
        ${turnsBarHtml}
        <textarea id="smSplitExtraPrompt" class="native-ta sm-split-prompt-ta" rows="${hasResults ? '2' : '3'}" data-sm-split-extra-prompt="1" placeholder="${hasResults ? '输入追问或微调意见（Ctrl+Enter 执行）…' : '补充拆单要求、接口约定或范围边界（Ctrl+Enter 执行）…'}"${isJobBusy ? ' disabled' : ''}>${esc(S.splitExtraPrompt || '')}</textarea>
        ${quickRefineChipsHtml}
        ${filesHtml}
        ${rulesDrawerHtml}
        ${membersDrawerHtml}
        <div class="sm-split-composer-bar">
          <div class="sm-split-composer-left">
            <input type="file" id="smSplitFilePicker" multiple style="display:none" />
            <input type="file" id="smSplitItemFilePicker" multiple style="display:none" />
            <button type="button" class="btn sm-mini-btn" data-sm-split-pick-file="1"${isJobBusy ? ' disabled' : ''}>📎 文件 / 截图</button>
            <button type="button" class="btn sm-mini-btn${S.splitRulesOpen ? ' active' : ''}" data-sm-split-toggle-rules="1" title="${hasRulesDirty ? '分工规则有未保存修改' : '配置当前项目的团队分工与拆单红线'}"${isJobBusy ? ' disabled' : ''}>${hasRulesDirty ? '<i class="s-dot warn" style="margin-right:4px"></i>' : (hasRulesSaved ? '<i class="s-dot ok" style="margin-right:4px"></i>' : '')}分工规则${hasRulesDirty ? ' · 未保存' : ''}</button>
            <button type="button" class="btn sm-mini-btn${S.splitMembersOpen ? ' active' : ''}" data-sm-split-toggle-members="1" title="配置具体成员负责的模块与职责，供 AI 拆单精准指派"${isJobBusy ? ' disabled' : ''}>${activeMemberProfiles.length ? `<i class="s-dot ok" style="margin-right:4px"></i>` : ''}成员分工${activeMemberProfiles.length ? ` (${activeMemberProfiles.length})` : ''}</button>
          </div>
          <div class="sm-split-composer-right">
            <button type="button" class="btn sm-mini-btn" data-sm-split-regen="rule" title="按规则快速拆解"${isJobBusy ? ' disabled' : ''}>${SM_ICONS.zap}<span>规则拆</span></button>
            ${isReqMode ? (isDraftHeld
              ? `<button type="button" class="btn sm-mini-btn${S._splitClarifyResetArmedTaskId === S.splitTaskId ? ' danger' : ''}" data-sm-clarify-reset="1" title="放弃当前需求预审结果和追问记录，从头重新预审"${isJobBusy ? ' disabled' : ''}>${SM_ICONS.undo}<span>${S._splitClarifyResetArmedTaskId === S.splitTaskId ? '再点确认重审' : '放弃重审'}</span></button>`
              : `<button type="button" class="btn sm-mini-btn" data-sm-split-analyze-only="1" title="先分析需求完整度与待确认点，不立即生成子单草稿"${isJobBusy ? ' disabled' : ''}><span>需求预审</span></button>`) : ''}
            ${hasResults ? `<button type="button" class="btn sm-mini-btn${S._splitResetArmedTaskId === S.splitTaskId ? ' danger' : ''}" data-sm-split-reset-ai="1" title="放弃当前拆单结果和追问记录，从头重新 AI 拆单"${isJobBusy ? ' disabled' : ''}>${SM_ICONS.undo}<span>${S._splitResetArmedTaskId === S.splitTaskId ? '再点确认重拆' : '放弃重拆'}</span></button>` : ''}
            <button type="button" class="btn ${hasResults ? 'sm-tpl-enable-btn' : 'primary'} sm-mini-btn" data-sm-split-regen="ai"${isJobBusy ? ' disabled' : ''}>${SM_ICONS.spark}<span>${isJobBusy ? (curJob?.status === 'queued' ? '排队中…' : (curJob?.status === 'applying' ? '建单中…' : '拆解中…')) : (hasResults ? (lockedItemCount > 0 ? `追问调整 (保 ${lockedItemCount} 条)` : '追问调整') : '开始 AI 拆单')}</span></button>
          </div>
        </div>
      </div>`;

    let resultsHtml = '';
    const errText = S.splitError || (curJob?.status === 'failed' ? curJob.error : '');
    const splitErrBanner = errText
      ? `<div class="sm-split-error-banner"><strong>⚠ 拆解未成功</strong><span>${esc(errText)}</span>${curJob?.status === 'failed' ? `<div style="margin-left:auto;display:flex;gap:6px;flex-shrink:0"><button type="button" class="btn sm-mini-btn" data-sm-swb-retry="${esc(S.splitTaskId)}">重试</button><button type="button" class="btn sm-mini-btn" data-sm-swb-dismiss="${esc(S.splitTaskId)}" title="清除失败记录">清除</button></div>` : ''}</div>`
      : '';
    const clarificationCardHtml = !isJobBusy ? renderSplitClarificationCard(t, prop, isJobBusy) : '';
    if (isJobBusy) {
      const stageTxt = curJob?.stage || (S.splitInspectCode && hasRepos ? '正在只读核查代码与附件并生成拆解方案…' : (isReqMode ? '正在分析需求涉及的端与协作边界…' : '正在拆解可执行步骤…'));
      const elapsedIso = curJob?.startedAt || curJob?.createdAt || new Date().toISOString();
      const nextCand = findNextSplitCandidate(S.splitTaskId);
      resultsHtml = `
        <div class="sm-swb-progress-card">
          <div class="sm-swb-progress-top">
            <span class="sm-swb-spinner"></span>
            <div class="sm-swb-progress-info">
              <strong>${esc(stageTxt)}</strong>
              <span class="sm-muted">后台并行运行中 · 已耗时 <b data-sm-split-elapsed="${esc(elapsedIso)}">${fmtSplitElapsed(elapsedIso)}</b></span>
            </div>
            <div class="sm-swb-progress-acts">
              ${curJob?.status !== 'applying' ? `<button type="button" class="btn sm-mini-btn" data-sm-swb-cancel="${esc(S.splitTaskId)}"${S._splitCancelling?.[S.splitTaskId] ? ' disabled' : ''}>${S._splitCancelling?.[S.splitTaskId] ? '停止中…' : '停止本轮'}</button>` : ''}
              ${nextCand ? `<button type="button" class="btn primary sm-mini-btn" data-sm-swb-select="${esc(nextCand.id)}">${nextCand.ready ? '去审下一条已出方案 →' : '继续拆下一条 →'}</button>` : ''}
            </div>
          </div>
        </div>`;
    } else if (!S.splitItems.length) {
      if (clarificationCardHtml) {
        resultsHtml = `${splitErrBanner}${clarificationCardHtml}<div class="sm-clarify-empty-foot"><span class="sm-muted">${clarReport?.policyApplied === 'analyze_only' ? '已完成需求预审，尚未生成子任务草稿' : '当前处于需求澄清阶段，确认口径或按默认假设继续后生成子任务'}</span><button type="button" class="sm-split-role-clear" data-sm-split-add="1" style="color:var(--accent-hi,var(--accent))">+ 手动添加子单</button></div>`;
      } else {
        const emptyHint = isReqMode
          ? '点击下方一键生成多端协作子单，或手动添加子任务'
          : '点击下方一键生成本地可执行步骤，或手动添加子任务';
        const emptySvg = '<svg width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.65" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="6" cy="6" r="2.5"/><circle cx="18" cy="6" r="2.5"/><circle cx="18" cy="18" r="2.5"/><path d="M8.5 6h7"/><path d="M6 8.5V14a4 4 0 0 0 4 4h5.5"/></svg>';
        resultsHtml = `${splitErrBanner}
        <div class="sm-swb-empty-wrap">
          <div class="sm-swb-empty-card">
            <div class="sm-swb-empty-ico" aria-hidden="true">${emptySvg}</div>
            <div class="sm-swb-empty-title">准备拆解当前需求</div>
            <div class="sm-swb-empty-hint">${esc(emptyHint)}</div>
            <div class="sm-swb-empty-actions">
              <button type="button" class="btn sm-swb-empty-btn sm-swb-empty-accent" data-sm-split-regen="ai">${SM_ICONS.spark}<span>开始 AI 拆单</span></button>
              <button type="button" class="btn sm-swb-empty-btn" data-sm-split-regen="rule">${SM_ICONS.zap}<span>规则快拆</span></button>
              <button type="button" class="btn sm-swb-empty-btn" data-sm-split-add="1"><span>+ 手动添加子任务</span></button>
            </div>
          </div>
        </div>`;
      }
    } else {
      const isSelfOnlyProposal = isReqMode && S.splitItems.length > 0 && S.splitItems.every(it => it.ownerScope === 'self');
      const isSingleColleagueProposal = isReqMode && t?.source === 'yunxiao' && S.splitItems.length === 1 && S.splitItems[0].ownerScope === 'other' && Boolean(String(S.splitItems[0].assigneeName || S.splitItems[0].assigneeId || '').trim());
      const singleColleagueId = isSingleColleagueProposal ? String(S.splitItems[0].assigneeId || '') : '';
      const singleColleagueName = isSingleColleagueProposal ? String(S.splitItems[0].assigneeName || S.splitItems[0].assigneeId || '') : '';
      const origItemLbl = isNonYxTask ? '原任务' : '原需求单';
      const selfOnlyBanner = !isSplitChild && totalSplitCnt === 0 && isSelfOnlyProposal
        ? `<div class="sm-split-selfonly-bar">
            <div class="sm-split-selfonly-txt">
              <strong>✦ 仅本人开发，推荐直接用${origItemLbl}推进</strong>
            </div>
            <button type="button" class="btn sm-mini-btn sm-tpl-enable-btn" data-sm-split-reviewed="${esc(S.splitTaskId)}" data-sm-reviewed="1" data-sm-reviewed-note="AI分析仅本人开发，直接用${origItemLbl}" data-sm-close-after="1">${SM_ICONS.check}<span>标为不拆</span></button>
          </div>`
        : (!isSplitChild && totalSplitCnt === 0 && isSingleColleagueProposal
          ? `<div class="sm-split-selfonly-bar is-handoff">
              <div class="sm-split-selfonly-txt">
                <strong>✦ 仅需 ${esc(singleColleagueName)} 独立负责，可直接转派原单</strong>
              </div>
              <button type="button" class="btn sm-mini-btn sm-tpl-enable-btn" data-sm-split-handoff-direct="1" data-sm-handoff-id="${esc(singleColleagueId)}" data-sm-handoff-name="${esc(singleColleagueName)}" data-sm-close-after="1">${SM_ICONS.check}<span>不拆并转派给 ${esc(singleColleagueName)}</span></button>
            </div>`
          : '');

      const auditWarningsHtml = Array.isArray(prop?.warnings) && prop.warnings.length
        ? `<div class="sm-split-audit-strip">${prop.warnings.map(w => `<div>⚠ ${esc(w)}</div>`).join('')}</div>`
        : '';

      const inspectedTag = prop?.codeInspected
        ? (Array.isArray(prop.inspectedRepos) && prop.inspectedRepos.length
          ? ` · 已查代码: ${prop.inspectedRepos.join('、')}`
          : ' · 已查代码')
        : '';
      resultsHtml = `
        ${splitErrBanner}
        ${clarificationCardHtml}
        ${prop?.rationale ? `<div class="sm-split-rationale-card"><strong>拆解思路：</strong>${mdInline(prop.rationale, S.splitTaskId, { plain: true })} <span class="sm-muted sm-split-rationale-eng">(${esc(String(prop.engine || 'AI').replace(/^AI\s*助手\s*\((?:云端\s*·\s*)?([^)]+)\)$/, '$1') + inspectedTag)})</span></div>` : ''}
        ${auditWarningsHtml}
        ${selfOnlyBanner}
        <div class="sm-split-list">
          ${S.splitItems.map((it, idx) => {
            const rm = splitRoleMeta(it.role);
            const curAssigneeId = String(it.assigneeId || '');
            const curAssigneeName = String(it.assigneeName || '');
            const hasCurInList = curAssigneeId && members.some(m => m.id === curAssigneeId);
            const showCollabRow = isReqMode;
            const warnUnassigned = Boolean(it.createYunxiao && canYX && it.ownerScope === 'other' && !curAssigneeId);
            const warnCycle = stats.cycleSet.has(idx);
            const totalRows = S.splitItems.length;
            const curCat = it.workitemCategory === 'Req' ? 'Req' : (it.workitemCategory === 'Bug' ? 'Bug' : 'Task');
            const catTypes = getSplitTypesForCat(prop, curCat);
            const resolvedWt = resolveSplitTypeForCat(prop, curCat, it.workitemTypeId);
            const curWtId = it.workitemTypeId || resolvedWt.id || '';
            const subConstrained = Boolean(canYX && it.createYunxiao && !isNonYxTask && hasSubConstraint(prop));
            const subCompat = !subConstrained || isSplitTypeSubCompatible(prop, curCat, curWtId);
            const catHasSub = subConstrained
              ? {
                  Task: getSplitTypesForCat(prop, 'Task').some(x => x.subCompatible === true),
                  Req: getSplitTypesForCat(prop, 'Req').some(x => x.subCompatible === true),
                  Bug: getSplitTypesForCat(prop, 'Bug').some(x => x.subCompatible === true),
                }
              : { Task: true, Req: true, Bug: true };
            const curSprintId = it.sprintId || '';
            const curVersionId = Array.isArray(it.versionIds) && it.versionIds.length ? it.versionIds[0] : '';
            const curParticipantIds = Array.isArray(it.participantIds) ? it.participantIds : [];
            const curTrackerIds = Array.isArray(it.trackerIds) ? it.trackerIds : [];
            const curVerifierId = it.verifierId || '';
            const extraParamCount = (curVersionId ? 1 : 0) + (curParticipantIds.length ? 1 : 0) + (curTrackerIds.length ? 1 : 0) + (curVerifierId ? 1 : 0);
            const showExtraDrawer = Boolean(it._yxExtraOpen);
            const curSprintObj = yxSprints.find(sp => sp.id === curSprintId);
            const yxCatShort = curCat === 'Req' ? '需求' : (curCat === 'Bug' ? '缺陷' : '任务');
            const yxTypeShort = resolvedWt?.name && resolvedWt.name !== yxCatShort ? resolvedWt.name : yxCatShort;
            const yxSummaryParts = [yxTypeShort];
            if (curSprintObj?.name) yxSummaryParts.push(curSprintObj.name);
            if (extraParamCount > 0) yxSummaryParts.push(`+${extraParamCount}`);
            return `
            <div class="sm-split-item is-role-${rm.tone}${it.locked ? ' is-locked' : ''}" data-sm-split-row="${idx}">
              <div class="sm-split-card-meta">
                <span class="sm-badge-pill accent">#${idx + 1}</span>
                ${isReqMode ? `
                <select class="native-sel sm-split-role-sel" data-sm-split-field="role" data-sm-split-idx="${idx}" title="选择职能角色">
                  ${activeRoleOptions.map(r => `<option value="${esc(r.value)}"${rm.value === r.value ? ' selected' : ''}>${esc(r.label)}</option>`).join('')}
                  ${!activeRoleOptions.some(r => r.value === rm.value) ? `<option value="${esc(rm.value)}" selected>${esc(it.roleLabel || rm.label)}</option>` : ''}
                </select>` : ''}
                ${!showCollabRow ? `
                <select class="native-sel sm-split-dep-sel${warnCycle ? ' is-warn' : ''}" style="height:25px;max-width:210px;font-size:11.5px" data-sm-split-field="dependsOnIndex" data-sm-split-idx="${idx}">
                  <option value="-1"${Number(it.dependsOnIndex) < 0 ? ' selected' : ''}>无前置依赖</option>
                  ${S.splitItems.map((otherIt, j) => j === idx ? '' : `<option value="${j}"${Number(it.dependsOnIndex) === j ? ' selected' : ''}>${esc(formatSplitDepOptionLabel(otherIt, j, false))}</option>`).join('')}
                </select>` : ''}
                <div class="sm-split-card-acts">
                  <button type="button" class="sm-split-lock-btn${it.locked ? ' is-locked' : ''}" data-sm-split-lock-item="${idx}" title="${it.locked ? '已锁定：重拆时原样保留（点击解锁）' : '锁定此条：重拆时原样保留不改写'}">${SM_ICONS.lock}</button>
                  <button type="button" class="icon-btn sm-split-dup-btn" data-sm-split-dup="${idx}" title="复制一条子任务">⧉</button>
                  ${totalRows > 1 ? `
                  <button type="button" class="sm-split-move-btn" data-sm-split-move="up" data-sm-split-idx="${idx}" title="上移"${idx === 0 ? ' disabled' : ''}>↑</button>
                  <button type="button" class="sm-split-move-btn" data-sm-split-move="down" data-sm-split-idx="${idx}" title="下移"${idx === totalRows - 1 ? ' disabled' : ''}>↓</button>` : ''}
                  <button type="button" class="icon-btn sm-split-del-btn" data-sm-split-del="${idx}" title="删除该子任务（可撤销）">✕</button>
                </div>
              </div>
              <div class="sm-split-card-title-row">
                <input class="native-input sm-split-title-inp" data-sm-split-field="title" data-sm-split-idx="${idx}" value="${esc(it.title || '')}" placeholder="子任务标题" />
              </div>
              ${showCollabRow ? `
              <div class="sm-split-collab-row">
                <label class="sm-split-ctrl">
                  <span>负责人</span>
                  <select class="native-sel${warnUnassigned ? ' is-warn' : ''}" style="height:25px;min-width:92px;max-width:140px;text-overflow:ellipsis;font-size:11.5px" data-searchable="1" data-search-placeholder="搜索负责人姓名…" data-sm-split-field="assigneeId" data-sm-split-idx="${idx}">
                    <option value="">${it.ownerScope === 'self' ? (prop?.currentUserName ? `${esc(prop.currentUserName)}（我）` : '默认自己') : '选择负责人'}</option>
                    ${!hasCurInList && curAssigneeId ? `<option value="${esc(curAssigneeId)}" selected>${esc(curAssigneeName || curAssigneeId)}</option>` : ''}
                    ${(() => {
                      const roleMatched = activeMemberProfiles.filter(mp => (mp.roles || []).some(rk => String(rk).toLowerCase() === rm.value));
                      const roleMemberIds = new Set();
                      const roleOptsHtml = [];
                      roleMatched.forEach(mp => {
                        const hitM = (mp.id && members.find(m => m.id === mp.id)) ||
                          (mp.name && members.find(m => String(m.name || '').trim().toLowerCase() === String(mp.name).trim().toLowerCase()));
                        if (!hitM || roleMemberIds.has(hitM.id)) return;
                        roleMemberIds.add(hitM.id);
                        const respShort = mp.responsibility ? ` · ${mp.responsibility.slice(0, 14)}${mp.responsibility.length > 14 ? '…' : ''}` : '';
                        roleOptsHtml.push(`<option value="${esc(hitM.id)}"${curAssigneeId === hitM.id ? ' selected' : ''}>${esc(hitM.name)}${hitM.role === '我' ? '（我）' : ''}${esc(respShort)}</option>`);
                      });
                      const otherMembers = members.filter(m => !roleMemberIds.has(m.id));
                      const { project: otherProjMembers, orgOnly: otherOrgMembers } = splitMembersByScope(otherMembers);
                      const fmtOpt = m => `<option value="${esc(m.id)}"${curAssigneeId === m.id ? ' selected' : ''}>${esc(m.name)}${m.role === '我' ? '（我）' : ''}</option>`;
                      const groups = [];
                      if (roleOptsHtml.length > 0) groups.push(`<optgroup label="本端分工 (${roleOptsHtml.length})">${roleOptsHtml.join('')}</optgroup>`);
                      if (otherProjMembers.length > 0) groups.push(`<optgroup label="本项目成员 (${otherProjMembers.length})">${otherProjMembers.map(fmtOpt).join('')}</optgroup>`);
                      if (otherOrgMembers.length > 0) groups.push(`<optgroup label="其他组织成员 (${otherOrgMembers.length})">${otherOrgMembers.map(fmtOpt).join('')}</optgroup>`);
                      if (groups.length > 0) return groups.join('');
                      return members.map(fmtOpt).join('');
                    })()}
                  </select>
                </label>
                <label class="sm-split-ctrl">
                  <span>依赖</span>
                  <select class="native-sel sm-split-dep-sel${warnCycle ? ' is-warn' : ''}" style="height:25px;min-width:86px;max-width:132px;font-size:11.5px" data-sm-split-field="dependsOnIndex" data-sm-split-idx="${idx}">
                    <option value="-1"${Number(it.dependsOnIndex) < 0 ? ' selected' : ''}>可并行</option>
                    ${S.splitItems.map((otherIt, j) => j === idx ? '' : `<option value="${j}"${Number(it.dependsOnIndex) === j ? ' selected' : ''}>${esc(formatSplitDepOptionLabel(otherIt, j, true))}</option>`).join('')}
                  </select>
                </label>
                ${canYX && it.createYunxiao ? `
                <button type="button" class="sm-split-extra-toggle${showExtraDrawer || extraParamCount > 0 || curCat !== 'Task' || !subCompat ? ' is-on' : ''}" data-sm-split-yx-extra="${idx}" title="调整云效大类、工作项类型、迭代、版本、验证人、参与人等字段">
                  <span>${esc(yxSummaryParts.join(' · '))}</span><span>${showExtraDrawer ? '▴' : '▾'}</span>
                </button>${!subCompat && !showExtraDrawer ? `<span class="sm-split-sub-warn" title="当前云效父单不支持将该类型挂为「子项」，建单时将自动建立「关联项」">仅关联·非子项</span>` : ''}` : ''}
                <div class="sm-split-checks">
                  <label class="sm-split-chk${!canYX ? ' is-disabled' : ''}" title="${canYX ? (isNonYxTask ? '在所选云效项目中创建需求/缺陷/任务' : '在云效同项目创建子单并关联原需求') : '尚未连接云效'}">
                    <input type="checkbox" data-sm-split-toggle="createYunxiao" data-sm-split-idx="${idx}"${it.createYunxiao && canYX ? ' checked' : ''}${!canYX ? ' disabled' : ''} />
                    <span>${isNonYxTask ? '建云效单' : '建云效子单'}</span>
                  </label>
                  <label class="sm-split-chk" title="勾选则同步加入你自己的星舵待派发列表；指派给他人时默认不勾选">
                    <input type="checkbox" data-sm-split-toggle="createLocalTask" data-sm-split-idx="${idx}"${it.createLocalTask ? ' checked' : ''} />
                    <span>进我的待办</span>
                  </label>
                </div>
              </div>
              ${canYX && it.createYunxiao && showExtraDrawer ? `
              <div class="sm-split-yx-extra-drawer">
                <label class="sm-split-ctrl">
                  <span>云效大类</span>
                  <select class="native-sel" style="height:25px;min-width:80px;width:auto;font-size:11.5px" data-sm-split-field="workitemCategory" data-sm-split-idx="${idx}">
                    <option value="Task"${curCat === 'Task' ? ' selected' : ''}>任务${subConstrained && !catHasSub.Task ? '（仅关联）' : ''}</option>
                    <option value="Req"${curCat === 'Req' ? ' selected' : ''}>需求${subConstrained && !catHasSub.Req ? '（仅关联）' : ''}</option>
                    <option value="Bug"${curCat === 'Bug' ? ' selected' : ''}>缺陷${subConstrained && !catHasSub.Bug ? '（仅关联）' : ''}</option>
                  </select>
                </label>
                ${catTypes.length > 0 ? `
                <label class="sm-split-ctrl">
                  <span>工作项类型</span>
                  <select class="native-sel" style="height:25px;min-width:104px;width:auto;font-size:11.5px" data-sm-split-field="workitemTypeId" data-sm-split-idx="${idx}">
                    ${catTypes.map(wt => `<option value="${esc(wt.id)}"${curWtId === wt.id ? ' selected' : ''}>${esc(wt.name)}${subConstrained && wt.subCompatible !== true ? '（仅关联）' : ''}</option>`).join('')}
                  </select>
                </label>` : ''}
                ${!subCompat ? `<span class="sm-split-sub-warn" title="当前云效父单不支持将该类型挂为「子项」，建单时将自动建立「关联项」">仅关联·非子项</span>` : ''}
                ${yxSprints.length > 0 ? `
                <label class="sm-split-ctrl">
                  <span>迭代</span>
                  <select class="native-sel" style="height:25px;min-width:112px;max-width:180px;width:auto;font-size:11.5px" data-sm-split-field="sprintId" data-sm-split-idx="${idx}">
                    <option value="">不指定迭代</option>
                    ${yxSprints.map(sp => `<option value="${esc(sp.id)}"${curSprintId === sp.id ? ' selected' : ''}>${esc(formatSprintOptionLabel(sp))}</option>`).join('')}
                  </select>
                </label>` : ''}
                ${yxVersions.length > 0 ? `
                <label class="sm-split-ctrl">
                  <span>版本</span>
                  <select class="native-sel" style="height:25px;min-width:116px;font-size:11.5px" data-sm-split-field="versionId" data-sm-split-idx="${idx}">
                    <option value="">不指定版本</option>
                    ${yxVersions.map(v => `<option value="${esc(v.id)}"${curVersionId === v.id ? ' selected' : ''}>${esc(v.name)}</option>`).join('')}
                  </select>
                </label>` : ''}
                <label class="sm-split-ctrl">
                  <span>验证人</span>
                  <select class="native-sel" style="height:25px;min-width:110px;font-size:11.5px" data-searchable="1" data-search-placeholder="搜索验证人姓名…" data-sm-split-field="verifierId" data-sm-split-idx="${idx}">
                    <option value="">不指定</option>
                    ${renderSplitMemberOptionsHtml(members, curVerifierId, { showSelfTag: false })}
                  </select>
                </label>
                <label class="sm-split-ctrl">
                  <span>参与人</span>
                  <select class="native-sel" style="height:25px;min-width:110px;font-size:11.5px" data-searchable="1" data-search-placeholder="搜索参与人姓名…" data-sm-split-add-member="participantIds" data-sm-split-idx="${idx}">
                    <option value="">+ 添加参与人</option>
                    ${renderSplitMemberOptionsHtml(members.filter(m => !curParticipantIds.includes(m.id)), '', { showSelfTag: false })}
                  </select>
                </label>
                ${curParticipantIds.map(pid => {
                  const mn = members.find(m => m.id === pid)?.name || pid;
                  return `<span class="sm-split-member-tag">参与:${esc(mn)}<button type="button" data-sm-split-rm-member="participantIds" data-sm-split-idx="${idx}" data-sm-member-id="${esc(pid)}">×</button></span>`;
                }).join('')}
                <label class="sm-split-ctrl">
                  <span>抄送</span>
                  <select class="native-sel" style="height:25px;min-width:110px;font-size:11.5px" data-searchable="1" data-search-placeholder="搜索抄送人姓名…" data-sm-split-add-member="trackerIds" data-sm-split-idx="${idx}">
                    <option value="">+ 添加抄送</option>
                    ${renderSplitMemberOptionsHtml(members.filter(m => !curTrackerIds.includes(m.id)), '', { showSelfTag: false })}
                  </select>
                </label>
                ${curTrackerIds.map(tid => {
                  const mn = members.find(m => m.id === tid)?.name || tid;
                  return `<span class="sm-split-member-tag">抄送:${esc(mn)}<button type="button" data-sm-split-rm-member="trackerIds" data-sm-split-idx="${idx}" data-sm-member-id="${esc(tid)}">×</button></span>`;
                }).join('')}
              </div>` : ''}` : ''}
              ${it.assigneeReason ? `<div class="sm-split-item-assignee-reason"><span class="sm-split-local-only-tag">指派依据 · 仅本地</span><span>${mdInline(it.assigneeReason, S.splitTaskId, { plain: true })}</span></div>` : ''}
              ${it.rationale ? `<div class="sm-split-item-evidence">拆分依据：${mdInline(it.rationale, S.splitTaskId, { plain: true })}</div>` : ''}
              ${it.warning ? `<div class="sm-split-warn-pill">⚠ ${esc(it.warning)}</div>` : ''}
              ${warnCycle ? `<div class="sm-split-warn-pill">检测到循环依赖：提交时会自动断开环路，建议先调整前置依赖</div>` : ''}
              ${warnUnassigned ? `<div class="sm-split-warn-pill">尚未选择该协作角色的负责人，若直接提交将暂指派给当前账号</div>` : ''}
              ${(() => {
                const descVal = String(it.description || '');
                const descMode = it._descMode === 'edit' || it._descMode === 'preview'
                  ? it._descMode
                  : (descVal.trim() ? 'preview' : 'edit');
                const accVal = String(it.acceptance || '');
                const accMode = it._accMode === 'edit' || it._accMode === 'preview'
                  ? it._accMode
                  : (accVal.trim() ? 'preview' : 'edit');
                return `
              <div class="sm-split-field-grp">
                <div class="sm-split-field-hd">
                  <label class="sm-split-field-lbl">具体内容</label>
                  <div class="sm-split-yx-tabs is-field" role="tablist">
                    <button type="button" class="${descMode === 'preview' ? 'active' : ''}" data-sm-split-md-mode="preview" data-sm-split-md-field="description" data-sm-split-idx="${idx}">预览</button>
                    <button type="button" class="${descMode === 'edit' ? 'active' : ''}" data-sm-split-md-mode="edit" data-sm-split-md-field="description" data-sm-split-idx="${idx}">编辑</button>
                  </div>
                </div>
                ${descMode === 'edit'
                  ? `<textarea class="native-ta sm-split-ta is-desc" rows="3" data-sm-split-field="description" data-sm-split-idx="${idx}" placeholder="简明写清楚要做什么、需要对齐的接口或数据点（支持 Markdown）">${esc(descVal)}</textarea>`
                  : `<div class="sm-split-md-preview md-prose${descVal.trim() ? '' : ' is-empty'}" data-sm-split-md-dbl="description" data-sm-split-idx="${idx}" title="双击切换到编辑">${descVal.trim() ? mdBlock(descVal, S.splitTaskId) : '<span class="sm-muted">暂无具体内容，点击「编辑」或双击输入</span>'}</div>`}
              </div>
              <div class="sm-split-field-grp">
                <div class="sm-split-field-hd">
                  <label class="sm-split-field-lbl">验收要点（可选）</label>
                  <div class="sm-split-yx-tabs is-field" role="tablist">
                    <button type="button" class="${accMode === 'preview' ? 'active' : ''}" data-sm-split-md-mode="preview" data-sm-split-md-field="acceptance" data-sm-split-idx="${idx}">预览</button>
                    <button type="button" class="${accMode === 'edit' ? 'active' : ''}" data-sm-split-md-mode="edit" data-sm-split-md-field="acceptance" data-sm-split-idx="${idx}">编辑</button>
                  </div>
                </div>
                ${accMode === 'edit'
                  ? `<textarea class="native-ta sm-split-ta is-acc" rows="2" data-sm-split-field="acceptance" data-sm-split-idx="${idx}" placeholder="完成后怎么核对（可选，支持 Markdown）">${esc(accVal)}</textarea>`
                  : `<div class="sm-split-md-preview is-acc md-prose${accVal.trim() ? '' : ' is-empty'}" data-sm-split-md-dbl="acceptance" data-sm-split-idx="${idx}" title="双击切换到编辑">${accVal.trim() ? mdBlock(accVal, S.splitTaskId) : '<span class="sm-muted">暂无验收要点，点击「编辑」或双击输入</span>'}</div>`}
              </div>`;
              })()}
              ${canYX && it.createYunxiao ? (() => {
                const isCustomYx = Boolean(String(it.yunxiaoDescription || '').trim());
                const yxOpen = Boolean(it._yxPreviewOpen);
                const yxTab = it._yxPreviewTab === 'edit' ? 'edit' : 'preview';
                const effectiveYxMd = getEffectiveYunxiaoSubtaskDesc(t, it);
                const assigneeObj = members.find(m => m.id === curAssigneeId);
                const yxAssigneeLbl = assigneeObj?.name || curAssigneeName || (it.ownerScope === 'self' ? (prop?.currentUserName || '当前账号') : '暂指派当前账号');
                const yxCatLbl = curCat === 'Req' ? '需求' : (curCat === 'Bug' ? '缺陷' : '任务');
                const itemAtts = Array.isArray(it.attachments) ? it.attachments : [];
                const itemAttKeys = new Set(itemAtts.map(a => String(a?.storedPath || '').trim().toLowerCase()).filter(Boolean));
                const origCandidates = collectSplitOrigAttachments(t).filter(f => !itemAttKeys.has(f.storedPath.toLowerCase()));
                return `
                <div class="sm-split-yx-preview-bar">
                  <button type="button" class="sm-split-yx-toggle${yxOpen ? ' active' : ''}" data-sm-split-yx-toggle="${idx}">
                    <span>${yxOpen ? '▾ 收起云效描述预览' : '▸ 预览 / 修改云效最终描述'}${itemAtts.length ? ` · ${itemAtts.length} 个附件` : ''}</span>
                  </button>
                  <span class="sm-badge-pill accent" data-sm-split-yx-badge="${idx}" style="${isCustomYx ? '' : 'display:none'}">已自定义</span>
                  <button type="button" class="sm-split-role-clear" data-sm-split-yx-reset="${idx}" style="${isCustomYx ? '' : 'display:none'}" title="清除手动修改，恢复随具体内容与验收要点自动生成">恢复同步</button>
                </div>
                ${yxOpen ? `
                <div class="sm-split-yx-preview-panel">
                  <div class="sm-split-yx-preview-hd">
                    <div class="sm-split-yx-preview-meta">
                      <span class="sm-badge-pill">${esc(yxCatLbl)}</span>
                      <strong class="sm-split-yx-preview-title" data-sm-split-yx-title="${idx}">${esc((it.title || '').trim() || '未命名子任务')}</strong>
                      <span class="sm-muted">· 负责人：${esc(yxAssigneeLbl)}</span>
                    </div>
                    <div class="sm-split-yx-tabs" role="tablist">
                      <button type="button" class="${yxTab === 'preview' ? 'active' : ''}" data-sm-split-yx-tab="preview" data-sm-split-idx="${idx}">渲染预览</button>
                      <button type="button" class="${yxTab === 'edit' ? 'active' : ''}" data-sm-split-yx-tab="edit" data-sm-split-idx="${idx}">编辑原文</button>
                    </div>
                  </div>
                  ${yxTab === 'edit'
                    ? `<textarea class="native-ta sm-split-ta is-yx-desc" rows="6" data-sm-split-field="yunxiaoDescription" data-sm-split-idx="${idx}" placeholder="直接编辑将同步到云效任务单的 Markdown 正文（支持 Ctrl+V 粘贴截图）">${esc(effectiveYxMd)}</textarea>`
                    : `<div class="sm-split-yx-preview-body md-prose" data-sm-split-yx-rendered="${idx}">${effectiveYxMd ? mdBlock(effectiveYxMd, S.splitTaskId) : '<span class="sm-muted">（暂无描述内容）</span>'}</div>`}
                  <div class="sm-split-yx-att-section">
                    <div class="sm-split-yx-att-hd">
                      <span class="sm-split-ctrl-lbl">工单附件${itemAtts.length ? ` (${itemAtts.length})` : ''}</span>
                      <div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap">
                        <button type="button" class="btn sm-mini-btn" data-sm-split-yx-pick-att="${idx}">📎 上传图片 / 文件</button>
                        ${origCandidates.length >= 2 ? `<button type="button" class="btn sm-mini-btn" data-sm-split-yx-add-all-orig="${idx}">+ 全部带入原需求附件 (${origCandidates.length})</button>` : ''}
                      </div>
                    </div>
                    ${itemAtts.length > 0 ? `
                    <div class="sm-split-files-strip">
                      ${itemAtts.map((f, aIdx) => {
                        const safePath = String(f.storedPath || '').trim();
                        const safePrev = String(f.previewUrl || '').trim();
                        const hasLocalImg = Boolean(f.isImage && safePath);
                        const hasInlineData = Boolean(f.isImage && safePrev);
                        const previewAttrs = hasLocalImg
                          ? `data-inline-local-path="${esc(safePath)}" data-open-local-image="${esc(safePath)}" data-file-task="${esc(S.splitTaskId || '')}" data-inline-alt="${esc(f.name)}"`
                          : (hasInlineData
                              ? `data-lb-src="${esc(safePrev)}" data-lb-title="${esc(f.name)}"`
                              : (safePath ? `data-open-local-file="${esc(safePath)}" data-file-task="${esc(S.splitTaskId || '')}"` : ''));
                        const thumbHtml = f.isImage
                          ? `<span class="sm-split-file-thumb-box"><img class="sm-split-file-thumb" ${hasLocalImg ? 'data-inline-local-img="1"' : ''} ${safePrev ? `src="${esc(safePrev)}" data-hydrated="1"` : ''} alt="" /></span>`
                          : `<span class="sm-split-file-ico">📎</span>`;
                        return `<div class="sm-split-file-chip${f.isImage ? ' is-img' : ''}">
                          <button type="button" class="sm-split-file-preview" ${previewAttrs} title="点击预览 ${esc(f.name)}">${thumbHtml}<span class="sm-split-file-name">${esc(f.name)}</span></button>
                          <button type="button" class="sm-split-file-rm" data-sm-split-yx-rm-att="${idx}:${aIdx}" title="移除附件">✕</button>
                        </div>`;
                      }).join('')}
                    </div>` : ''}
                    ${origCandidates.length > 0 ? `
                    <div class="sm-split-yx-att-orig">
                      <span class="sm-muted" style="font-size:11px">原需求附件：</span>
                      ${origCandidates.map(f => `<button type="button" class="sm-split-member-quick-chip" data-sm-split-yx-add-orig="${idx}" data-sm-att-path="${esc(f.storedPath)}" data-sm-att-name="${esc(f.name)}" data-sm-att-img="${f.isImage ? '1' : '0'}" data-sm-att-src="${esc(f.source || '')}" title="添加到此云效单">+ ${f.isImage ? '🖼 ' : ''}${esc(f.name)}</button>`).join('')}
                    </div>` : ''}
                  </div>
                </div>` : ''}`;
              })() : ''}
            </div>`;
          }).join('')}
        </div>`;
    }

    return {
      bodyHtml: `${yxBanner}${existingHint}${relatedTasksHtml}${composerHtml}${resultsHtml}`,
      stats,
      isReqMode,
      isJobBusy,
      totalSplitCnt,
      isSplitChild,
      curJob,
    };
  }

  function renderTaskSplitModal(opts = {}) {
    if (C()?.ui?.activePanel === 'split') {
      renderSplitWorkbenchPanel($('#mainStage'), { ...opts, panes: opts.panes || 'right' });
      return;
    }
    const modal = $('#taskSplitModal');
    if (!modal || !modal.classList.contains('open')) return;
    const box = ensureModalBox(modal, 'sm-split-modal-box');
    if (!box) return;
    const prevBodyScroll = box.querySelector('.modal-body')?.scrollTop || 0;
    const prevRolesScroll = box.querySelector('.sm-split-roles-mgr-list')?.scrollTop || 0;
    const prevMembersScroll = box.querySelector('.sm-split-members-mgr-list')?.scrollTop || 0;
    if (!box.classList.contains('is-modal-positioned')) {
      box.style.width = 'min(980px, 94vw)';
      box.style.maxHeight = '90vh';
    }
    const t = getTaskById(S.splitTaskId);
    const { bodyHtml, stats, isReqMode, isJobBusy, totalSplitCnt, isSplitChild } = renderSplitEditorBodyHtml(t);

    box.innerHTML = `
      <div class="modal-hd">
        <div style="min-width:0;flex:1">
          <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap">
            <strong style="font-size:13.5px">✦ AI 智能拆单</strong>
            <div class="sm-split-mode-seg" role="tablist">
              <button type="button" class="${isReqMode ? 'active' : ''}" data-sm-split-mode="requirement"${isJobBusy ? ' disabled' : ''}>需求协作拆解</button>
              <button type="button" class="${!isReqMode ? 'active' : ''}" data-sm-split-mode="steps"${isJobBusy ? ' disabled' : ''}>本地步骤拆解</button>
            </div>
          </div>
          <div class="sm-muted" style="margin-top:2px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap">原需求：${esc(t?.title || S.splitTaskId)}</div>
        </div>
        <div style="display:flex;gap:6px;align-items:center">
          <button type="button" class="icon-btn" data-sm-close-modal="taskSplitModal" aria-label="关闭">${SM_ICONS.close}</button>
        </div>
      </div>
      <div class="modal-body sm-split-modal-body">${bodyHtml}</div>
      <div class="modal-ft" style="position:relative">
        <div style="display:flex;align-items:center;gap:8px;min-width:0;flex:1">
          <button type="button" class="btn sm-mini-btn" data-sm-split-add="1" title="手动新增一条子任务"${isJobBusy ? ' disabled' : ''}>+ 子任务</button>
          <span id="smSplitSummaryHint" class="sm-muted${(stats.unassignedOtherCount > 0 || stats.hasCycle) ? ' is-warn' : ''}" title="${esc(stats.summaryTitle || stats.summaryHint || '')}" style="font-size:11.5px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;${stats.summaryHint ? '' : 'display:none'}">${esc(stats.summaryHint)}</span>
        </div>
        <div style="display:flex;gap:7px;flex-shrink:0">
          ${t?.source === 'yunxiao' && t?.externalId && !isSplitChild ? `<button type="button" class="btn sm-mini-btn" data-sm-split-sync-yx="${esc(S.splitTaskId)}"${(isJobBusy || S.splitRefreshing[S.splitTaskId]) ? ' disabled' : ''} title="从云效同步该需求下已有的 SUB 子单（不重复建单）">${SM_ICONS.refresh}<span>${S.splitRefreshing[S.splitTaskId] ? '同步中…' : '同步云效子单'}</span></button>` : ''}
          ${totalSplitCnt === 0 && !isSplitChild
            ? `${t?.source === 'yunxiao' ? `<button type="button" class="btn${S.splitHandoffOpen ? ' active' : ''}" data-sm-split-handoff-toggle="1"${isJobBusy ? ' disabled' : ''} title="不创建子任务，将原云效单直接转派给指定同事并移入已转交"><span>转派原单 ▾</span></button>` : ''}${t?.splitReviewed
                ? `<button type="button" class="btn" data-sm-split-reviewed="${esc(S.splitTaskId)}" data-sm-reviewed="0" data-sm-close-after="1"${isJobBusy ? ' disabled' : ''} title="撤销「不拆」标记，恢复为未拆分">${SM_ICONS.undo}<span>取消不拆</span></button>`
                : `<button type="button" class="btn" data-sm-split-reviewed="${esc(S.splitTaskId)}" data-sm-reviewed="1" data-sm-reviewed-note="评估后无需拆子单，直接用原需求单" data-sm-close-after="1"${isJobBusy ? ' disabled' : ''} title="不创建子任务，保留在自己名下用原单推进（可随时撤销）">${SM_ICONS.check}<span>不拆·自研</span></button>`}`
            : ''}
          <button type="button" class="btn" data-sm-close-modal="taskSplitModal">取消</button>
          ${(S.splitItems.length > 0 || isJobBusy) ? `<button type="button" class="btn primary" id="smSplitApplyBtn" data-sm-split-apply="1"${isJobBusy || !stats.validCount ? ' disabled' : ''}>${stats.yxPlanCount > 0 ? `拆分建单 (${stats.validCount})` : `确认拆分 (${stats.validCount})`}</button>` : ''}
        </div>
      </div>`;

    const bodyEl = box.querySelector('.modal-body');
    autoSizeAllSplitTextareas(bodyEl);
    if (!S.splitHandoffOpen && $('#splitHandoffModal')?.classList.contains('open')) closeModal($('#splitHandoffModal'));
    box.querySelector('#smSplitFilePicker')?.addEventListener('change', async e => {
      const files = [...(e.target.files || [])];
      e.target.value = '';
      if (files.length) await addSplitFiles(files);
    });
    if (bodyEl) hydrateSplitMedia(bodyEl);
    if (bodyEl) {
      if (opts.scrollToBottom) {
        bodyEl.scrollTop = bodyEl.scrollHeight;
      } else if (prevBodyScroll > 0) {
        bodyEl.scrollTop = prevBodyScroll;
      }
      const rolesListEl = bodyEl.querySelector('.sm-split-roles-mgr-list');
      if (rolesListEl && prevRolesScroll > 0) rolesListEl.scrollTop = prevRolesScroll;
      const membersListEl = bodyEl.querySelector('.sm-split-members-mgr-list');
      if (membersListEl && prevMembersScroll > 0) membersListEl.scrollTop = prevMembersScroll;
    }
    if (typeof opts.focusIdx === 'number') {
      const targetInput = box.querySelector(`[data-sm-split-field="title"][data-sm-split-idx="${opts.focusIdx}"]`);
      targetInput?.focus();
    }
  }

  /* ========================================================================
     3-Pane Continuous & Batch AI Split Workbench Panel
     ======================================================================== */

  function classifySplitWorkbenchTasks() {
    const core = C();
    const all = getTasks();
    const unsplit = [];
    const done = [];
    for (const t of all) {
      if (!t || t.st === 'archived' || t.parentBatchId) continue;
      if (String(t.id || '').startsWith('auto_tsk_') || String(t.sourceLabel || '').trim() === '自动化') continue;
      const isChild = Boolean(core?.isOwnTaskSplitChild ? core.isOwnTaskSplitChild(t) : core?.getTaskSplitOrigin?.(t));
      const childCnt = core?.getTaskSplitChildCount ? core.getTaskSplitChildCount(t) : (Array.isArray(t.splitChildren) ? t.splitChildren.length : 0);
      if (childCnt > 0 || t.splitReviewed) {
        done.push(t);
      } else if (!isChild && t.st !== 'done' && t.st !== 'failed' && t.st !== 'cancelled' && t.st !== 'shelved') {
        unsplit.push(t);
      }
    }
    const sortByUpdatedDesc = (a, b) => {
      const pinDiff = (b.pinned ? 1 : 0) - (a.pinned ? 1 : 0);
      if (pinDiff !== 0) return pinDiff;
      const ua = Date.parse(a.updatedAt || a.endedAt || a.completedAt || a.createdAt || '') || 0;
      const ub = Date.parse(b.updatedAt || b.endedAt || b.completedAt || b.createdAt || '') || 0;
      if (ua !== ub) return ub - ua;
      return String(b.id || '').localeCompare(String(a.id || ''));
    };
    unsplit.sort(sortByUpdatedDesc);
    done.sort(sortByUpdatedDesc);
    return { unsplit, done };
  }

  function findNextSplitCandidate(excludeTaskId) {
    const q = String(S.splitWbSearch || '').trim().toLowerCase();
    const projFilter = S.splitWbProject || 'all';
    const matchesWbFilter = (tk, job) => {
      const proj = tk?.sourceProject || job?.sourceProject || '';
      if (projFilter !== 'all' && proj !== projFilter) return false;
      if (!q) return true;
      return `${tk?.title || job?.taskTitle || ''} ${tk?.sourceLabel || job?.sourceLabel || ''} ${proj} ${tk?.sourceCreator || ''}`.toLowerCase().includes(q);
    };
    const pickCircular = (ids) => {
      if (!ids.length) return '';
      if (!excludeTaskId) return ids[0];
      const curIdx = ids.indexOf(excludeTaskId);
      if (curIdx >= 0) {
        for (let step = 1; step < ids.length; step++) {
          const cid = ids[(curIdx + step) % ids.length];
          if (cid !== excludeTaskId) return cid;
        }
        return '';
      }
      return ids.find(id => id !== excludeTaskId) || '';
    };

    const jobs = getSplitJobList();
    const readyAll = jobs.filter(j => j.status === 'ready' && getTaskById(j.taskId));
    const readyFiltered = readyAll.filter(j => matchesWbFilter(getTaskById(j.taskId), j));
    const readyPick = pickCircular(readyFiltered.map(j => j.taskId)) || pickCircular(readyAll.map(j => j.taskId));
    if (readyPick) return { id: readyPick, ready: true };

    const { unsplit } = classifySplitWorkbenchTasks();
    const idleAll = unsplit.filter(t => {
      const j = getSplitJobForTask(t.id);
      return !j || (!isSplitJobActiveStatus(j.status) && j.status !== 'done');
    });
    const idleFiltered = idleAll.filter(t => matchesWbFilter(t, getSplitJobForTask(t.id)));
    const idlePick = pickCircular(idleFiltered.map(t => t.id)) || pickCircular(idleAll.map(t => t.id));
    if (idlePick) return { id: idlePick, ready: false };

    const anyFiltered = unsplit.filter(t => matchesWbFilter(t, getSplitJobForTask(t.id)));
    const anyPick = pickCircular(anyFiltered.map(t => t.id)) || pickCircular(unsplit.map(t => t.id));
    if (anyPick) return { id: anyPick, ready: false };
    return null;
  }

  function advanceToNextSplitTask(fromTaskId) {
    const next = findNextSplitCandidate(fromTaskId);
    if (next?.id) {
      selectSplitWorkbenchTask(next.id, { skipSavePrev: true });
    } else {
      renderSplitWorkbenchPanel($('#mainStage'));
    }
  }

  function ensureSplitTaskDetailHydrated(t) {
    if (!t || !t.id || S.splitDetailFetching[t.id]) return;
    if (t._detailHydrated || t._splitDetailHydrated) return;
    const core = window.StarHelmCore;
    if (typeof core?.ensureTaskDetailHydrated === 'function') {
      if (typeof core.taskNeedsLazyDetail === 'function' && !core.taskNeedsLazyDetail(t)) return;
      S.splitDetailFetching[t.id] = true;
      core.ensureTaskDetailHydrated(t.id).then(hydrated => {
        const cur = hydrated || getTaskById(t.id);
        if (cur) cur._splitDetailHydrated = true;
      }).catch(() => {}).finally(() => {
        delete S.splitDetailFetching[t.id];
        if (C()?.ui?.activePanel === 'split' && S.splitTaskId === t.id) {
          renderSplitWorkbenchPanel($('#mainStage'), { panes: 'mid' });
        }
      });
      return;
    }
    if (t.description && t.st !== 'archived') return;
    S.splitDetailFetching[t.id] = true;
    callBackend('getTaskDetail', { taskId: t.id }).then(res => {
      const full = res?.task;
      if (full) {
        const cur = getTaskById(t.id);
        if (cur) {
          if (full.description) cur.description = full.description;
          if (Array.isArray(full.comments)) cur.comments = full.comments;
          if (Array.isArray(full.attachments)) cur.attachments = full.attachments;
          if (Array.isArray(full.sourceMedia)) cur.sourceMedia = full.sourceMedia;
          if (Array.isArray(full.splitChildren)) cur.splitChildren = full.splitChildren;
          cur._splitDetailHydrated = true;
        }
      }
    }).catch(() => {}).finally(() => {
      delete S.splitDetailFetching[t.id];
      if (C()?.ui?.activePanel === 'split' && S.splitTaskId === t.id) {
        renderSplitWorkbenchPanel($('#mainStage'), { panes: 'mid' });
      }
    });
  }

  function hydrateSplitStateFromFullJob(job) {
    if (!job || !job.taskId) return;
    setBoundedCache(S.splitFullJobsById, job.taskId, job, 40);
    if (S.splitTaskId !== job.taskId) return;
    if (job.mode) S.splitMode = job.mode;
    if (job.proposal) {
      S.splitProposal = job.proposal;
      if (job.proposal.yunxiaoProjectId && !S.splitYunxiaoProjectId) {
        S.splitYunxiaoProjectId = job.proposal.yunxiaoProjectId;
      }
      if (job.proposal.projectRuleKey) S.splitProjectRuleKey = job.proposal.projectRuleKey;
    }
    if (Array.isArray(job.draftItems) && job.draftItems.length > 0) {
      S.splitItems = normalizeProposalItemsFromBackend(job.proposal || S.splitProposal, job.draftItems);
      S.splitConfigExpanded = false;
    } else if (job.status === 'done' || job.proposal?.clarification?.draftHeld) {
      S.splitItems = [];
    }
    if (Array.isArray(job.history) && job.history.length > 0) {
      S.splitHistory = job.history.map(h => ({
        round: h.round,
        prompt: h.prompt || '',
        proposal: h.proposal ? { ...h.proposal } : null,
        items: normalizeProposalItemsFromBackend(h.proposal || S.splitProposal, h.items || []),
      }));
      S.splitHistoryIdx = S.splitHistory.length - 1;
    }
    if (job.options) {
      if (!document.activeElement?.matches?.('[data-sm-split-extra-prompt]')) {
        if (job.status === 'failed' || job.status === 'cancelled') {
          if (typeof job.options.extraPrompt === 'string') S.splitExtraPrompt = job.options.extraPrompt;
        } else if (job.status === 'ready' || job.status === 'done') {
          S.splitExtraPrompt = '';
        }
      }
      if (Array.isArray(job.options.lockedRoles)) {
        const validIds = new Set(getSplitRoleOptions().map(r => r.value));
        S.splitLockedRoles = job.options.lockedRoles.filter(id => validIds.has(String(id).toLowerCase()));
      }
      if (typeof job.options.inspectCode === 'boolean') S.splitInspectCode = job.options.inspectCode;
      if (job.options.codeInspectMode) S.splitCodeInspectMode = job.options.codeInspectMode;
      if (Array.isArray(job.options.repoPaths)) S.splitRepoPaths = [...job.options.repoPaths];
      if (job.options.yunxiaoProjectId) S.splitYunxiaoProjectId = job.options.yunxiaoProjectId;
      if (Array.isArray(job.options.mergedTaskIds)) {
        S.splitMergedTaskIds = job.options.mergedTaskIds.filter(id => id && id !== job.taskId);
      }
    }
    if (Array.isArray(job.mergedTasks) && job.mergedTasks.length && !S.splitMergedTaskIds.length) {
      S.splitMergedTaskIds = job.mergedTasks.map(m => m.id).filter(id => id && id !== job.taskId);
    }
    if (job.projectRulesDraft && !S.splitProjectRulesDraft) S.splitProjectRulesDraft = job.projectRulesDraft;
    S.splitError = job.error || '';
    S.splitLoading = isSplitJobActiveStatus(job.status);
    saveSplitDraftForCurrentTask(false);
  }

  async function loadSplitJobsFromBackend() {
    try {
      const res = await callBackend('listSplitJobs', {});
      const fullList = Array.isArray(res?.fullJobs) ? res.fullJobs : [];
      applySplitJobsSummaryList(res?.jobs);
      for (const fj of fullList) {
        if (fj?.taskId) setBoundedCache(S.splitFullJobsById, fj.taskId, fj, 40);
      }
      if (S.splitTaskId && S.splitFullJobsById[S.splitTaskId] && !S.splitDrafts[S.splitTaskId]?.items?.length) {
        hydrateSplitStateFromFullJob(S.splitFullJobsById[S.splitTaskId]);
      }
      if (C()?.ui?.activePanel === 'split') {
        renderSplitWorkbenchPanel($('#mainStage'), { panes: 'left' });
      }
    } catch {}
  }

  function isEditingSplitRightPane() {
    if ($('#shSelectPop')?.classList.contains('open')) return true;
    if (S.splitHandoffOpen && $('#splitHandoffModal')?.classList.contains('open')) return true;
    if ($('#splitMembersModal')?.classList.contains('open')) return true;
    const ae = document.activeElement;
    if (!ae) return false;
    if (ae.closest?.('#shSelectPop, #splitHandoffModal, #splitMembersModal')) return true;
    return Boolean((ae.tagName === 'INPUT' || ae.tagName === 'TEXTAREA' || ae.tagName === 'SELECT') && ae.closest?.('.sm-swb-right, #taskSplitModal'));
  }

  function onSplitJobsEvent(payload) {
    const prevMap = { ...(S.splitJobsById || Object.create(null)) };
    const list = applySplitJobsSummaryList(payload?.jobs);
    for (const j of list) {
      if (!j?.taskId) continue;
      const prev = prevMap[j.taskId];
      if (j.taskId !== S.splitTaskId && prev && isSplitJobActiveStatus(prev.status) && j.status === 'ready') {
        toast(`拆单方案已就绪：「${j.taskTitle || j.taskId}」`, {
          undoLabel: '去审阅',
          onUndo: () => { openTaskSplitModal(j.taskId); },
        });
      }
      if (j.taskId !== S.splitTaskId && prev && prev.status === 'applying' && j.status === 'done') {
        toast(`建单完成：「${j.taskTitle || j.taskId}」${j.stage ? ' · ' + j.stage : ''}`);
      }
    }

    const changedTid = payload?.taskId || '';
    const isSelfDraftEcho = payload?.reason === 'draft' && changedTid && changedTid === S.splitTaskId;
    if (isSelfDraftEcho) {
      return;
    }

    const activeJob = S.splitTaskId ? S.splitJobsById[S.splitTaskId] : null;
    const prevActive = S.splitTaskId ? prevMap[S.splitTaskId] : null;
    if (S.splitTaskId && changedTid && changedTid === S.splitTaskId) {
      S.splitLoading = Boolean(activeJob && isSplitJobActiveStatus(activeJob.status));
      const transitionedFromBusy = Boolean(prevActive && isSplitJobActiveStatus(prevActive.status));
      const terminalNow = Boolean(activeJob && (activeJob.status === 'ready' || activeJob.status === 'failed' || activeJob.status === 'cancelled' || activeJob.status === 'done'));
      if (terminalNow && (transitionedFromBusy || activeJob.status === 'done' || (activeJob.status === 'ready' && (activeJob.draftHeld || (!S.splitItems.length && !S.splitDrafts[S.splitTaskId]))))) {
        callBackend('getSplitJob', { taskId: S.splitTaskId }).then(r => {
          if (r?.job && r.job.taskId === S.splitTaskId) {
            if (isEditingSplitRightPane()) {
              if (!S.splitDeferredJobByTask) S.splitDeferredJobByTask = Object.create(null);
              S.splitDeferredJobByTask[r.job.taskId] = r.job;
              S.splitPendingRemoteRefresh = true;
              return;
            }
            hydrateSplitStateFromFullJob(r.job);
            if (C()?.ui?.activePanel === 'split') {
              renderSplitWorkbenchPanel($('#mainStage'), { panes: 'right' });
            }
          }
        }).catch(() => {});
      }
      if (C()?.ui?.activePanel === 'split') {
        const typingRight = isEditingSplitRightPane();
        if (typingRight) S.splitPendingRemoteRefresh = true;
        renderSplitWorkbenchPanel($('#mainStage'), { panes: typingRight ? 'left' : 'left-right' });
      }
    } else if (C()?.ui?.activePanel === 'split') {
      renderSplitWorkbenchPanel($('#mainStage'), { panes: 'left' });
    }
  }

  function selectSplitWorkbenchTask(taskId, opts = {}) {
    if (!taskId) return;
    S._splitResetArmedTaskId = '';
    S._splitClarifyResetArmedTaskId = '';
    S.splitClarifySyncOpen = false;
    S.splitClarifySyncSelectedIds = null;
    S.splitClarifyCollapsed = false;
    S.splitClarifyAskPrompt = '';
    S.splitClarifyAskTargets = [];
    S.splitClarifyAskOpen = false;
    S.splitClarifyDismissedOpen = false;
    S.splitPendingRemoteRefresh = false;
    closeSplitHandoffModal();
    if (!opts.skipSavePrev && S.splitTaskId && S.splitTaskId !== taskId) {
      saveSplitDraftForCurrentTask(false);
    }
    S.splitTaskId = taskId;
    S.splitWbOrigTab = 'desc';
    S.splitPreparing = false;
    const t = getTaskById(taskId);
    const fullJob = S.splitFullJobsById[taskId];
    const sumJob = getSplitJobForTask(taskId);
    const draft = S.splitDrafts[taskId];
    const aiPrefs = loadSplitAiPrefs();

    if (draft) {
      draft._touchedAt = Date.now();
      S.splitMode = draft.mode || 'requirement';
      S.splitProposal = draft.proposal || null;
      S.splitItems = Array.isArray(draft.items) ? draft.items : [];
      S.splitExtraPrompt = draft.extraPrompt || '';
      const validIds = new Set(getSplitRoleOptions().map(r => r.value));
      S.splitLockedRoles = Array.isArray(draft.lockedRoles)
        ? draft.lockedRoles.filter(id => validIds.has(String(id).toLowerCase()))
        : [];
      S.splitInspectCode = draft.inspectCode !== false;
      S.splitCodeInspectMode = draft.codeInspectMode || '';
      S.splitRepoPath = draft.repoPath || '';
      S.splitRepoPaths = Array.isArray(draft.repoPaths) ? [...draft.repoPaths] : [];
      S.splitRepoPickerOpen = false;
      S.splitRepoSearch = '';
      S.splitStation = typeof draft.station === 'string' ? draft.station : aiPrefs.station;
      S.splitSubAgent = typeof draft.subAgent === 'string' ? draft.subAgent : aiPrefs.subAgent;
      S.splitModel = typeof draft.model === 'string' ? draft.model : aiPrefs.model;
      S.splitEffort = typeof draft.effort === 'string' ? draft.effort : aiPrefs.effort;
      S.splitHistory = Array.isArray(draft.history) ? draft.history.map(h => ({ ...h })) : [];
      S.splitFiles = Array.isArray(draft.files) ? [...draft.files] : [];
      S.splitRemovedFilePaths = Array.isArray(draft.removedFilePaths) ? [...draft.removedFilePaths] : [];
      S.splitProjectRuleKey = draft.projectRuleKey || '';
      S.splitProjectRulesDraft = draft.projectRulesDraft || '';
      S.splitYunxiaoProjectId = draft.yunxiaoProjectId || (t?.source === 'yunxiao' ? (t?.sourceProjectId || '') : '');
      S.splitDefaultSprintId = draft.defaultSprintId || '';
      S.splitMergedTaskIds = Array.isArray(draft.mergedTaskIds) ? [...draft.mergedTaskIds] : [];
      S.splitRulesOpen = false;
      S.splitRolesManageOpen = false;
      closeSplitMembersModal();
      S.splitHandoffOpen = false;
      S.splitError = fullJob?.error || sumJob?.error || '';
    } else {
      S.splitMode = 'requirement';
      S.splitProposal = null;
      S.splitItems = [];
      S.splitExtraPrompt = '';
      S.splitLockedRoles = [];
      const canInspectCode = collectSplitRepoCandidates(t).length > 0;
      S.splitInspectCode = canInspectCode;
      S.splitCodeInspectMode = canInspectCode ? 'auto' : '';
      S.splitError = '';
      S.splitRepoPath = '';
      S.splitRepoPaths = [];
      S.splitRepoPickerOpen = false;
      S.splitRepoSearch = '';
      S.splitStation = aiPrefs.station;
      S.splitSubAgent = aiPrefs.subAgent;
      S.splitModel = aiPrefs.model;
      S.splitEffort = aiPrefs.effort;
      S.splitHistory = [];
      S.splitRemovedFilePaths = [];
      S.splitProjectRuleKey = '';
      S.splitProjectRulesDraft = '';
      // Never forward non-Yunxiao sourceProjectId (e.g., Dida365 list ID) as a Yunxiao project ID!
      S.splitYunxiaoProjectId = t?.source === 'yunxiao' ? (t?.sourceProjectId || '') : '';
      S.splitDefaultSprintId = '';
      S.splitMergedTaskIds = [];
      S.splitRulesOpen = false;
      S.splitRolesManageOpen = false;
      closeSplitMembersModal();
      S.splitHandoffOpen = false;
      S.splitFiles = (Array.isArray(t?.attachments) ? t.attachments : [])
        .filter(a => a && a.storedPath)
        .slice(0, 12)
        .map(a => ({
          id: a.id || '',
          name: a.name || '附件',
          storedPath: a.storedPath,
          isImage: isQcImageName(a.name || a.storedPath, a.mimeType),
          previewUrl: '',
        }));
    }

    S.splitHistoryIdx = (S.splitHistory || []).length - 1;
    const draftJobUpdatedAt = draft?.jobUpdatedAt || '';
    const fullJobNewer = Boolean(fullJob?.updatedAt && fullJob.updatedAt !== draftJobUpdatedAt);
    const shouldHydrateFromJob = Boolean(
      !opts.skipJobFetch &&
      fullJob &&
      (!draft || !draft.items?.length || (fullJob.round || 0) > (draft.history?.length || 0) || fullJobNewer || fullJob.status === 'done' || fullJob.status === 'failed'),
    );
    if (shouldHydrateFromJob) {
      hydrateSplitStateFromFullJob(fullJob);
    }
    S.splitLoading = Boolean(sumJob && isSplitJobActiveStatus(sumJob.status));
    S.splitConfigExpanded = false;

    const sumJobNewer = Boolean(sumJob?.updatedAt && sumJob.updatedAt !== draftJobUpdatedAt);
    if (!opts.skipJobFetch && sumJob && (!fullJob || fullJob.updatedAt !== sumJob.updatedAt) && (!draft || !draft.items?.length || (sumJob.round || 0) > (draft.history?.length || 0) || sumJobNewer || sumJob.error || sumJob.notice)) {
      callBackend('getSplitJob', { taskId }).then(r => {
        if (r?.job && r.job.taskId === S.splitTaskId) {
          if (isEditingSplitRightPane()) {
            if (!S.splitDeferredJobByTask) S.splitDeferredJobByTask = Object.create(null);
            S.splitDeferredJobByTask[r.job.taskId] = r.job;
            setBoundedCache(S.splitFullJobsById, r.job.taskId, r.job, 40);
            S.splitPendingRemoteRefresh = true;
            return;
          }
          hydrateSplitStateFromFullJob(r.job);
          if (C()?.ui?.activePanel === 'split') renderSplitWorkbenchPanel($('#mainStage'), { panes: 'right' });
        }
      }).catch(() => {});
    }
    ensureSplitTaskDetailHydrated(t);
    if (!S.splitLoading) {
      prepareSplitContext(taskId, S.splitMode, S.splitYunxiaoProjectId);
    }
    if (C()?.ui?.activePanel === 'split') {
      renderSplitWorkbenchPanel($('#mainStage'), { panes: 'all' });
    }
  }

  function preloadSplit() {
    return loadSplitJobsFromBackend();
  }

  function onSplitPanelActivate() {
    loadSplitJobsFromBackend();
    if (!S.splitTaskId || !getTaskById(S.splitTaskId)) {
      const next = findNextSplitCandidate('');
      if (next?.id) {
        selectSplitWorkbenchTask(next.id);
      } else {
        const all = getTasks().filter(t => t && t.st !== 'archived');
        if (all.length) selectSplitWorkbenchTask(all[0].id);
      }
    } else {
      ensureSplitTaskDetailHydrated(getTaskById(S.splitTaskId));
      if (!S.splitProposal && !S.splitPreparing && !S.splitLoading) {
        prepareSplitContext(S.splitTaskId, S.splitMode, S.splitYunxiaoProjectId);
      }
    }
    ensureSplitTickTimer();
  }

  function getSplitAmbiguityPolicy() {
    return C()?.ui?.snap?.settings?.splitAmbiguityPolicy === 'clarify_first' ? 'clarify_first' : 'draft_with_warning';
  }

  function defaultClarifySyncSelectedIds(clar) {
    const items = Array.isArray(clar?.items) ? clar.items : [];
    const open = items.filter(it => it && !it.ignored && !it.resolved && !String(it.answer || '').trim());
    const confident = open.filter(it => String(it.confidence || '').toLowerCase() !== 'low');
    const pick = confident.length ? confident : open;
    return pick.map(it => it.id).filter(Boolean);
  }

  function buildSplitClarificationMessage(task, clar, mode = 'ask', selectedIds = null) {
    const items = (Array.isArray(clar?.items) ? clar.items : []).filter(it => it && !it.ignored);
    const lines = [];
    if (mode === 'confirm') {
      const resolved = items.filter(it => it.resolved || String(it.answer || '').trim());
      const pick = resolved.length ? resolved : items;
      lines.push('需求关键口径已确认，同步记录如下，后续按此拆解推进：');
      lines.push('');
      pick.forEach((it, idx) => {
        const ans = String(it.answer || '').trim() || String(it.defaultAssumption || '').trim() || '按默认方案推进';
        lines.push(`${idx + 1}. **${String(it.question || '').trim()}** → ${ans}`);
      });
      return lines.join('\n');
    }
    const open = items.filter(it => !it.resolved && !String(it.answer || '').trim());
    let pick = open.length ? open : items;
    if (Array.isArray(selectedIds)) {
      const selSet = new Set(selectedIds);
      pick = pick.filter(it => selSet.has(it.id));
    }
    if (!pick.length) return '';
    lines.push('看了一下这个需求，拆解开工前有几处口径需要先确认下：');
    lines.push('');
    pick.forEach((it, idx) => {
      const extras = [];
      if (String(it.impact || '').trim()) extras.push(`影响：${String(it.impact).trim()}`);
      if (String(it.defaultAssumption || '').trim()) extras.push(`默认方案：${String(it.defaultAssumption).trim()}`);
      lines.push(`${idx + 1}. **${String(it.question || '').trim()}**${extras.length ? `（${extras.join('；')}）` : ''}`);
    });
    lines.push('');
    lines.push('方便确认下预期吗？如果按默认方案推进，我这边就直接按这个口径拆解开工。');
    return lines.join('\n');
  }

  function renderSplitClarificationCard(t, prop, isJobBusy) {
    const clar = prop?.clarification;
    if (!clar) return '';
    const items = Array.isArray(clar.items) ? clar.items : [];
    const dismissedItems = Array.isArray(clar.dismissedItems) ? clar.dismissedItems : [];
    const reviewRound = Number(clar.reviewRound || 0);
    const policy = getSplitAmbiguityPolicy();
    const policyLabel = policy === 'clarify_first' ? '策略：先澄清再拆' : '策略：先出草稿+提醒';
    const policyTitle = policy === 'clarify_first'
      ? '当前：遇到阻塞级歧义先停在澄清态（点击切换为先出草稿+提醒）'
      : '当前：遇到阻塞级歧义仍先按默认假设出草稿并提醒（点击切换为先澄清再拆）';

    const cov = clar.coverage || null;
    const coverageHtml = cov
      ? (() => {
          const chips = [];
          chips.push(cov.descTruncated
            ? `<span class="sm-clarify-cov-chip is-warn" title="需求正文共 ${Number(cov.descCharsTotal || 0)} 字，超出长度部分未纳入">⚠ 正文已截断</span>`
            : `<span class="sm-clarify-cov-chip">原文完整</span>`);
          if (Number(cov.commentCount || 0) > 0) {
            chips.push(`<span class="sm-clarify-cov-chip">${Number(cov.commentCount)} 条评论</span>`);
          }
          if (Number(cov.attachmentCount || 0) > 0) {
            chips.push(`<span class="sm-clarify-cov-chip">${Number(cov.attachmentCount)} 个附件</span>`);
          }
          const checkedFiles = Array.isArray(cov.checkedFiles) ? cov.checkedFiles.filter(Boolean) : [];
          if (cov.codeInspected) {
            const repos = Array.isArray(cov.inspectedRepos) && cov.inspectedRepos.length ? cov.inspectedRepos.join('、') : '本地仓库';
            const filesTail = checkedFiles.length ? ` · ${checkedFiles.length} 文件` : '';
            const filesTip = checkedFiles.length ? `已查文件：${checkedFiles.join(', ')}` : `已查证代码仓库：${repos}`;
            chips.push(`<span class="sm-clarify-cov-chip is-ok" title="${esc(filesTip)}">✓ 已查代码：${esc(repos + filesTail)}</span>`);
          } else {
            chips.push(`<span class="sm-clarify-cov-chip is-warn">未查代码</span>`);
          }
          const checkedStrip = checkedFiles.length > 0
            ? `<div class="sm-clarify-checked-files"><span>核查文件：</span>${checkedFiles.slice(0, 6).map(cf => `<code>${esc(cf)}</code>`).join('')}${checkedFiles.length > 6 ? `<span class="sm-muted"> +${checkedFiles.length - 6}</span>` : ''}</div>`
            : '';
          const blindSpots = Array.isArray(cov.blindSpots) ? cov.blindSpots.filter(Boolean) : [];
          const blindHtml = blindSpots.length > 0
            ? `<div class="sm-clarify-blindspot">⚠ 查证盲区：${esc(blindSpots.join('；'))}</div>`
            : '';
          return `<div class="sm-clarify-coverage"><div class="sm-clarify-cov-chips">${chips.join('')}</div>${checkedStrip}${blindHtml}</div>`;
        })()
      : '';

    const dismissedBlockHtml = dismissedItems.length > 0
      ? `<div class="sm-clarify-dismissed-wrap">
          <button type="button" class="sm-clarify-dismissed-toggle" data-sm-clarify-toggle-dismissed="1">
            <span>✓ 已核实消除 ${dismissedItems.length} 项无需澄清</span>
            <span>${S.splitClarifyDismissedOpen ? '▴' : '▾'}</span>
          </button>
          ${S.splitClarifyDismissedOpen ? `
          <div class="sm-clarify-dismissed-list">
            ${dismissedItems.map(di => `
              <div class="sm-clarify-dismissed-row">
                <div class="sm-clarify-dismissed-q">${esc(di?.question || '')}${di?.round ? `<span class="sm-clarify-dismissed-rnd">第 ${Number(di.round)} 轮</span>` : ''}</div>
                ${di?.reason ? `<div class="sm-clarify-dismissed-reason">${esc(di.reason)}</div>` : ''}
              </div>`).join('')}
          </div>` : ''}
        </div>`
      : '';

    if (items.length === 0) {
      if (!clar.draftHeld && clar.clarity !== 'clear' && !clar.summary && dismissedItems.length === 0) return '';
      return `
        <div class="sm-clarify-card is-clear" data-sm-clarify-card="1">
          <div class="sm-clarify-hd">
            <span class="sm-clarify-pill is-clear">✓ 需求清晰</span>
            <span class="sm-clarify-summary">${esc(clar.summary || '核心范围与验收口径明确，可直接拆解推进。')}</span>
            <div class="sm-clarify-hd-acts">
              ${reviewRound > 1 ? `<span class="sm-clarify-meta">第 ${reviewRound} 轮预审</span>` : ''}
              <button type="button" class="sm-clarify-policy-btn" data-sm-clarify-toggle-policy="1" title="${esc(policyTitle)}"${isJobBusy ? ' disabled' : ''}>${esc(policyLabel)}</button>
              ${clar.draftHeld ? `<button type="button" class="sm-split-role-clear" data-sm-split-clear-results="1" title="放弃当前需求预审结果（支持撤销）"${isJobBusy ? ' disabled' : ''}>放弃结果</button>` : ''}
              ${clar.draftHeld ? `<button type="button" class="btn sm-mini-btn${S._splitClarifyResetArmedTaskId === S.splitTaskId ? ' danger' : ''}" data-sm-clarify-reset="1" title="放弃本次预审结果并从头重新预审"${isJobBusy ? ' disabled' : ''}>${S._splitClarifyResetArmedTaskId === S.splitTaskId ? '确认重审' : '放弃重审'}</button>` : ''}
              ${clar.draftHeld ? `<button type="button" class="btn primary sm-mini-btn" data-sm-clarify-proceed-default="1"${isJobBusy ? ' disabled' : ''}>${SM_ICONS.spark}<span>开始 AI 拆单</span></button>` : ''}
            </div>
          </div>
          ${coverageHtml}
          ${dismissedBlockHtml}
        </div>`;
    }

    let unresolvedBlocking = 0;
    let unresolvedAdvisory = 0;
    let resolvedCount = 0;
    let ignoredCount = 0;
    items.forEach(it => {
      if (it?.ignored) {
        ignoredCount++;
        return;
      }
      const done = Boolean(it?.resolved || String(it?.answer || '').trim());
      if (done) {
        resolvedCount++;
      } else if (String(it?.severity || '').toLowerCase() === 'blocking') {
        unresolvedBlocking++;
      } else {
        unresolvedAdvisory++;
      }
    });
    const activeTotal = Math.max(0, items.length - ignoredCount);
    const allResolved = items.length > 0 && (resolvedCount + ignoredCount) === items.length;
    const toneCls = allResolved ? 'is-clear' : (unresolvedBlocking > 0 || clar.draftHeld ? 'is-blocking' : 'is-advisory');
    const pillText = allResolved
      ? (activeTotal === 0 ? '✓ 已全部忽略' : '✓ 已全部确认')
      : (unresolvedBlocking > 0 ? `需先澄清 · ${unresolvedBlocking} 项阻塞` : `局部待补 · ${unresolvedAdvisory} 项建议`);
    const roundMeta = reviewRound > 1 ? ` · 第 ${reviewRound} 轮` : '';
    const ignMeta = ignoredCount > 0 ? ` · 已忽略 ${ignoredCount}` : '';
    const countMeta = (activeTotal > 0 ? `已确认 ${resolvedCount}/${activeTotal}` : '预审完成') + ignMeta + roundMeta;
    const syncedChannels = Array.isArray(clar.lastSyncedTo)
      ? clar.lastSyncedTo.map(ch => (String(ch).toLowerCase() === 'dingtalk' ? '钉钉' : '云效')).filter(Boolean)
      : (typeof clar.lastSyncedTo === 'string' && clar.lastSyncedTo.trim()
        ? [clar.lastSyncedTo.trim().toLowerCase() === 'dingtalk' ? '钉钉' : '云效']
        : []);
    const syncedLabel = syncedChannels.length ? ` · 已同步${[...new Set(syncedChannels)].join('/')}` : '';
    const canSyncYunxiao = t?.source === 'yunxiao';
    const canSyncDingTalk = t?.source === 'dingtalk' || t?.source === 'dingtalk_dida';
    const requesterName = String(t?.sourceRequester || t?.sourceCreator || '').trim();
    const mentionCandidates = [];
    const seenMentions = new Set();
    const pushMention = nm => {
      const clean = String(nm || '').trim().replace(/^@+/, '');
      if (!clean || clean.length > 16 || /[/、，,\s]/.test(clean) || /^(产品|后端|前端|测试|需求提出人|开发|算法)$/.test(clean)) return;
      const k = clean.toLowerCase();
      if (seenMentions.has(k) || mentionCandidates.length >= 4) return;
      seenMentions.add(k);
      mentionCandidates.push(clean);
    };
    pushMention(requesterName);
    items.forEach(it => pushMention(it?.suggestedOwner));
    (getSplitMemberProfiles() || []).forEach(mp => pushMention(mp?.name));
    (Array.isArray(prop?.members) ? prop.members : []).slice(0, 6).forEach(m => {
      if (m?.role !== '我') pushMention(m?.name);
    });
    const syncOpen = Boolean(S.splitClarifySyncOpen);
    const syncTarget = S.splitClarifySyncTarget === 'dingtalk' && canSyncDingTalk ? 'dingtalk' : (canSyncYunxiao ? 'yunxiao' : 'dingtalk');
    const syncMode = S.splitClarifySyncMode === 'confirm' ? 'confirm' : 'ask';
    const askTargets = Array.isArray(S.splitClarifyAskTargets)
      ? S.splitClarifyAskTargets.filter(idx => Number.isInteger(idx) && idx >= 0 && idx < items.length)
      : [];
    const askTargetSet = new Set(askTargets);
    const showFollowUpBox = !allResolved && (Boolean(clar.draftHeld) || Boolean(S.splitClarifyAskOpen) || askTargets.length > 0);

    return `
      <div class="sm-clarify-card ${toneCls}${clar.draftHeld ? ' is-held' : ''}" data-sm-clarify-card="1">
        <div class="sm-clarify-hd">
          <span class="sm-clarify-pill ${toneCls}" data-sm-clarify-pill="1">${esc(pillText)}</span>
          <span class="sm-clarify-meta" data-sm-clarify-meta="1">${esc(countMeta + syncedLabel)}</span>
          <div class="sm-clarify-hd-acts">
            <button type="button" class="sm-clarify-policy-btn" data-sm-clarify-toggle-policy="1" title="${esc(policyTitle)}"${isJobBusy ? ' disabled' : ''}>${esc(policyLabel)}</button>
            ${clar.draftHeld ? `<button type="button" class="sm-clarify-policy-btn" data-sm-split-clear-results="1" title="放弃当前需求预审结果（支持撤销）"${isJobBusy ? ' disabled' : ''}>放弃结果</button>` : ''}
            ${clar.draftHeld ? `<button type="button" class="sm-clarify-policy-btn${S._splitClarifyResetArmedTaskId === S.splitTaskId ? ' is-danger' : ''}" data-sm-clarify-reset="1" title="放弃当前需求预审结果与追问记录，从头重新预审"${isJobBusy ? ' disabled' : ''}>${S._splitClarifyResetArmedTaskId === S.splitTaskId ? '再点确认重审' : '放弃重审'}</button>` : ''}
            <button type="button" class="sb-mini-act" data-sm-clarify-collapse="1">${S.splitClarifyCollapsed ? '展开 ▾' : '收起 ▴'}</button>
          </div>
        </div>
        ${clar.summary ? `<div class="sm-clarify-summary-row">${esc(clar.summary)}</div>` : ''}
        ${!S.splitClarifyCollapsed ? `
        ${coverageHtml}
        ${items.length > 0 ? `
        <div class="sm-clarify-list">
          ${items.map((it, idx) => {
            if (it?.ignored) {
              return `
              <div class="sm-clarify-item is-ignored" data-sm-clarify-row="${idx}">
                <div class="sm-clarify-item-top">
                  <span class="sm-clarify-sev is-ignored">已忽略</span>
                  <span class="sm-clarify-q">${esc(it?.question || '')}</span>
                  <button type="button" class="sb-mini-act" data-sm-clarify-ignore="${idx}" title="恢复为待澄清项"${isJobBusy ? ' disabled' : ''}>恢复</button>
                </div>
              </div>`;
            }
            const isBlocking = String(it?.severity || '').toLowerCase() === 'blocking';
            const isDone = Boolean(it?.resolved || String(it?.answer || '').trim());
            const isTargeted = askTargetSet.has(idx);
            const conf = String(it?.confidence || '').toLowerCase();
            const confBadgeHtml = conf === 'high'
              ? `<span class="sm-clarify-conf is-high" title="已对照原文/代码核实确有缺口">已核实</span>`
              : (conf === 'low'
                ? `<span class="sm-clarify-conf is-low" title="存在外链/未查代码等盲区，发前请先自核">待自核</span>`
                : '');
            const syncedList = Array.isArray(it?.syncedTo) ? it.syncedTo : [];
            const defAssump = String(it?.defaultAssumption || '').trim();
            const evTxt = String(it?.evidence || '').trim();
            return `
            <div class="sm-clarify-item${isBlocking ? ' is-blocking' : ' is-advisory'}${isDone ? ' is-resolved' : ''}${isTargeted ? ' is-targeted' : ''}" data-sm-clarify-row="${idx}">
              <div class="sm-clarify-item-top">
                <label class="sm-clarify-chk" title="${isDone ? '取消确认状态' : '标记为已确认'}">
                  <input type="checkbox" data-sm-clarify-toggle="${idx}"${isDone ? ' checked' : ''}${isJobBusy ? ' disabled' : ''} />
                </label>
                <span class="sm-clarify-sev ${isBlocking ? 'is-blocking' : 'is-advisory'}">${isBlocking ? '需确认' : '建议确认'}</span>
                ${confBadgeHtml}
                <span class="sm-clarify-q">${esc(it?.question || '')}</span>
                ${it?.suggestedOwner ? `<span class="sm-clarify-owner">${esc(it.suggestedOwner)}</span>` : ''}
                ${syncedList.includes('yunxiao') ? `<span class="sm-clarify-synced">已同步云效</span>` : ''}
                ${syncedList.includes('dingtalk') ? `<span class="sm-clarify-synced">已同步钉钉</span>` : ''}
              </div>
              ${evTxt ? `<div class="sm-clarify-evidence"><b>依据：</b>${mdInline(evTxt, S.splitTaskId, { plain: true })}</div>` : ''}
              ${(it?.impact || defAssump) ? `
              <div class="sm-clarify-item-meta">
                ${it?.impact ? `<span><b>影响：</b>${esc(it.impact)}</span>` : ''}
                ${defAssump ? `<span><b>默认假设：</b>${esc(defAssump)}</span>` : ''}
              </div>` : ''}
              <div class="sm-clarify-ans-row">
                <input type="text" class="native-input sm-clarify-ans-inp" data-sm-clarify-ans="${idx}" value="${esc(it?.answer || '')}" placeholder="输入已确认结论或补充说明…"${isJobBusy ? ' disabled' : ''} />
                ${!isDone ? `<button type="button" class="btn sm-mini-btn sm-clarify-ask-btn${isTargeted ? ' active' : ''}" data-sm-clarify-ask-item="${idx}" title="追问 AI 重新核实该条，确认无需澄清则自动消除"${isJobBusy ? ' disabled' : ''}>追问</button>` : ''}
                ${defAssump ? `<button type="button" class="btn sm-mini-btn sm-clarify-adopt-btn" data-sm-clarify-adopt="${idx}" title="直接采纳默认假设作为确认结论"${isJobBusy ? ' disabled' : ''}>采用默认</button>` : ''}
                ${!isDone ? `<button type="button" class="btn sm-mini-btn sm-clarify-ignore-btn" data-sm-clarify-ignore="${idx}" title="认为误判或无需确认，忽略此条且不外发"${isJobBusy ? ' disabled' : ''}>忽略</button>` : ''}
              </div>
            </div>`;
          }).join('')}
        </div>` : ''}
        ${dismissedBlockHtml}
        ${showFollowUpBox ? `
        <div class="sm-clarify-followup-box" data-sm-clarify-followup-box="1">
          ${askTargets.length > 0 ? `
          <div class="sm-clarify-followup-targets">
            ${askTargets.map(ti => {
              const qTxt = String(items[ti]?.question || '').trim();
              const shortQ = qTxt.length > 26 ? qTxt.slice(0, 26) + '…' : qTxt;
              return `<span class="sm-clarify-target-chip">针对 #${ti + 1}：${esc(shortQ)}<button type="button" data-sm-clarify-rm-target="${ti}" title="移除">×</button></span>`;
            }).join('')}
          </div>` : ''}
          <div class="sm-clarify-followup-row">
            <textarea id="smClarifyAskInput" class="native-ta sm-clarify-followup-ta" rows="2" data-sm-clarify-ask-input="1" placeholder="追问 AI 重新核实待澄清项（如：某条已有现成实现/口径已明确，核实后自动消除 · Ctrl+Enter）"${isJobBusy ? ' disabled' : ''}>${esc(S.splitClarifyAskPrompt || '')}</textarea>
            <button type="button" class="btn sm-tpl-enable-btn sm-mini-btn" data-sm-clarify-followup-run="1"${isJobBusy ? ' disabled' : ''}>${SM_ICONS.spark}<span>追问复核</span></button>
          </div>
        </div>` : ''}
        <div class="sm-clarify-actions">
          <div class="sm-clarify-actions-l">
            ${!clar.draftHeld && !allResolved ? `<button type="button" class="btn sm-mini-btn${showFollowUpBox ? ' active' : ''}" data-sm-clarify-toggle-ask="1"${isJobBusy ? ' disabled' : ''}>追问复核</button>` : ''}
            ${canSyncYunxiao ? `<button type="button" class="btn sm-mini-btn${syncOpen && syncTarget === 'yunxiao' ? ' active' : ''}" data-sm-clarify-open-sync="yunxiao"${isJobBusy ? ' disabled' : ''}>同步到云效</button>` : ''}
            ${canSyncDingTalk ? `<button type="button" class="btn sm-mini-btn${syncOpen && syncTarget === 'dingtalk' ? ' active' : ''}" data-sm-clarify-open-sync="dingtalk"${isJobBusy ? ' disabled' : ''}>发到钉钉</button>` : ''}
            <button type="button" class="btn sm-mini-btn" data-sm-clarify-copy="1"${isJobBusy ? ' disabled' : ''}>复制清单</button>
          </div>
          <div class="sm-clarify-actions-r">
            ${clar.draftHeld ? `<button type="button" class="btn ${resolvedCount === 0 ? 'primary ' : ''}sm-mini-btn" data-sm-clarify-proceed-default="1"${isJobBusy ? ' disabled' : ''}>${activeTotal === 0 ? '开始 AI 拆单' : '按默认假设继续出草稿'}</button>` : ''}
            ${(!clar.draftHeld || resolvedCount > 0) ? `<button type="button" class="btn primary sm-mini-btn" data-sm-clarify-resplit="1"${isJobBusy ? ' disabled' : ''}>${SM_ICONS.spark}<span>${clar.draftHeld ? `带确认结论出草稿 (${resolvedCount})` : '带确认结论重拆'}</span></button>` : ''}
          </div>
        </div>
        ${syncOpen ? `
        <div class="sm-clarify-sync-box" data-sm-clarify-sync-box="1">
          <div class="sm-clarify-sync-bar">
            <div class="sm-clarify-sync-tabs">
              <button type="button" class="sm-clarify-sync-tab${syncMode === 'ask' ? ' active' : ''}" data-sm-clarify-sync-mode="ask">提问澄清</button>
              <button type="button" class="sm-clarify-sync-tab${syncMode === 'confirm' ? ' active' : ''}" data-sm-clarify-sync-mode="confirm">同步已确认结论</button>
            </div>
            <div class="sm-clarify-mentions">
              ${mentionCandidates.map(nm => `<button type="button" class="sm-clarify-mention-chip" data-sm-clarify-mention="${esc(nm)}">@${esc(nm)}</button>`).join('')}
            </div>
          </div>
          ${syncMode === 'ask' ? (() => {
            const pickable = items.filter(it => it && !it.ignored && !it.resolved && !String(it.answer || '').trim());
            if (!pickable.length) return '';
            const selSet = new Set(Array.isArray(S.splitClarifySyncSelectedIds) ? S.splitClarifySyncSelectedIds : defaultClarifySyncSelectedIds(clar));
            return `<div class="sm-clarify-sync-picks">
              <span class="sm-muted">外发条目：</span>
              ${pickable.map((it, pIdx) => {
                const checked = selSet.has(it.id);
                const qShort = String(it.question || '').trim();
                const lbl = qShort.length > 20 ? qShort.slice(0, 20) + '…' : qShort;
                const lowTag = String(it.confidence || '').toLowerCase() === 'low' ? ' · 待自核' : '';
                return `<button type="button" class="sm-clarify-sync-pick${checked ? ' active' : ''}" data-sm-clarify-sync-pick="${esc(it.id)}" title="${esc(qShort)}">${checked ? '☑' : '☐'} #${pIdx + 1} ${esc(lbl + lowTag)}</button>`;
              }).join('')}
            </div>`;
          })() : ''}
          <textarea class="native-ta sm-clarify-sync-ta" rows="4" data-sm-clarify-sync-draft="1">${esc(S.splitClarifySyncDraft || '')}</textarea>
          <div class="sm-clarify-sync-foot">
            <span class="sm-muted">${syncTarget === 'dingtalk' ? '将直接发送到当前钉钉会话' : '将发布为原云效工作项评论'}</span>
            <div style="display:flex;align-items:center;gap:6px">
              <button type="button" class="btn sm-mini-btn" data-sm-clarify-close-sync="1"${S.splitClarifySyncSending ? ' disabled' : ''}>取消</button>
              <button type="button" class="btn primary sm-mini-btn" data-sm-clarify-send-sync="1"${S.splitClarifySyncSending ? ' disabled' : ''}>${S.splitClarifySyncSending ? '发送中…' : (syncTarget === 'dingtalk' ? '发送到钉钉' : '发布云效评论')}</button>
            </div>
          </div>
        </div>` : ''}
        ` : ''}
      </div>`;
  }

  function renderSplitJobBadgeHtml(j) {
    if (!j) return '';
    const st = j.status;
    if (st === 'queued') {
      return `<span class="sm-swb-badge is-queued"><i class="s-dot muted"></i>排队中</span>`;
    }
    if (st === 'preparing' || st === 'analyzing') {
      const ts = j.startedAt || j.createdAt || '';
      return `<span class="sm-swb-badge is-running"><span class="sm-swb-mini-spin"></span><span>${esc(j.stage || '拆解中')}</span>${ts ? `<b data-sm-split-elapsed="${esc(ts)}">${fmtSplitElapsed(ts)}</b>` : ''}</span>`;
    }
    if (st === 'applying') {
      return `<span class="sm-swb-badge is-running"><span class="sm-swb-mini-spin"></span><span>${esc(j.stage || '建单中')}</span></span>`;
    }
    if (st === 'ready') {
      if (j.error) {
        return `<span class="sm-swb-badge is-failed" title="${esc(j.error)}">⚠ ${esc(j.stage || '建单失败')}</span>`;
      }
      if (j.draftHeld) {
        const cnt = Number(j.blockingClarificationCount || j.clarificationCount || 0);
        return cnt > 0
          ? `<span class="sm-swb-badge is-warn">⚠ 待澄清 · ${cnt} 项</span>`
          : `<span class="sm-swb-badge is-ready">✓ 预审清晰</span>`;
      }
      const clarCnt = Number(j.clarificationCount || 0);
      if (Number(j.itemCount || 0) === 0 && clarCnt === 0) return '';
      return `<span class="sm-swb-badge is-ready">✦ 待审 · ${Number(j.itemCount || 0)} 条${clarCnt > 0 ? ` · ${clarCnt} 待澄清` : ''}</span>`;
    }
    if (st === 'failed') {
      return `<span class="sm-swb-badge is-failed">⚠ 失败</span>`;
    }
    if (st === 'cancelled') {
      return `<span class="sm-swb-badge is-muted">已取消</span>`;
    }
    if (st === 'done') {
      return `<span class="sm-swb-badge is-done">✓ ${esc(j.stage || '已完成')}</span>`;
    }
    return '';
  }

  function splitSourceBadge(tk, job) {
    const src = String(tk?.source || job?.source || '').toLowerCase();
    const rawLbl = String(tk?.sourceLabel || tk?.srcLbl || job?.sourceLabel || '').trim();
    const proj = String(tk?.sourceProject || job?.sourceProject || '').trim();
    const ch = String(tk?.sourceChannel || tk?.dingTalkCat || '').trim();
    const req = String(tk?.sourceRequester || tk?.sourceCreator || '').trim();
    if (src === 'dingtalk_dida' || src === 'dingtalk') {
      const sub = (req && ch && req === ch) ? `单聊 · ${req}` : ([ch || proj, req].filter(Boolean).join(' · ') || rawLbl || '钉钉待办');
      return { cls: 's-dt', tag: '钉', full: '钉钉', sub };
    }
    if (src === 'yunxiao') {
      const sub = proj || ch || rawLbl.replace(/^云效\s*[·・]?\s*/, '') || '云效';
      return { cls: 's-yx', tag: '云', full: '云效', sub };
    }
    if (src === 'dida365' || src === 'dida') {
      const sub = proj || ch || rawLbl.replace(/^滴答清单\s*[·・]?\s*/, '') || '滴答清单';
      return { cls: 's-dd', tag: '滴', full: '滴答', sub };
    }
    const sub = proj || (tk?.sourceAssignee ? `本地 · ${tk.sourceAssignee}` : (rawLbl && rawLbl !== '本地' ? rawLbl : '本地任务'));
    return { cls: 's-loc', tag: '本', full: '本地', sub };
  }

  function splitDueTone(rawDue) {
    const s = String(rawDue || '').trim();
    if (!s) return null;
    const now = new Date();
    const today = new Date(now.getFullYear(), now.getMonth(), now.getDate());
    const hmM = s.match(/(?:^|\D)(\d{1,2}):(\d{2})(?:$|\D)/);
    const hasClock = Boolean(hmM) && (() => {
      const hh = Number(hmM[1]), mm = Number(hmM[2]);
      return hh >= 0 && hh <= 23 && mm >= 0 && mm <= 59 && !((hh === 0 && mm === 0) || (hh === 23 && mm === 59));
    })();
    const hmStr = hasClock ? `${String(Number(hmM[1])).padStart(2, '0')}:${hmM[2]}` : '';
    if (s.includes('今日') || s.includes('今天')) {
      if (hasClock) {
        const dueMs = new Date(now.getFullYear(), now.getMonth(), now.getDate(), Number(hmM[1]), Number(hmM[2]), 59).getTime();
        if (dueMs < now.getTime()) {
          return { cls: 'is-overdue', short: hmStr, full: s };
        }
        return { cls: 'is-today', short: `今日 ${hmStr}`, full: s };
      }
      return { cls: 'is-today', short: '今日', full: s };
    }
    const m = s.match(/^(\d{4})[-/](\d{1,2})[-/](\d{1,2})/);
    if (m) {
      const dt = new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3]));
      const diffDays = Math.round((dt.getTime() - today.getTime()) / 86400000);
      if (diffDays < 0) return { cls: 'is-overdue', short: `${String(Number(m[2])).padStart(2, '0')}-${String(Number(m[3])).padStart(2, '0')}`, full: s };
      if (diffDays === 0) {
        if (hasClock) {
          const dueMs = new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3]), Number(hmM[1]), Number(hmM[2]), 59).getTime();
          if (dueMs < now.getTime()) {
            return { cls: 'is-overdue', short: hmStr, full: s };
          }
          return { cls: 'is-today', short: `今日 ${hmStr}`, full: s };
        }
        return { cls: 'is-today', short: '今日', full: s };
      }
      return { cls: '', short: `${String(Number(m[2])).padStart(2, '0')}-${String(Number(m[3])).padStart(2, '0')}`, full: s };
    }
    return { cls: '', short: s.length > 10 ? s.slice(0, 10) : s, full: s };
  }

  function splitPriorityChip(priority) {
    const p = Number(priority) || 0;
    if (p >= 5) return { dot: 'p-hi', cls: 'is-hi', label: `P${p} 高优` };
    if (p >= 3) return { dot: 'p-md', cls: 'is-md', label: `P${p} 中优` };
    if (p >= 1) return { dot: 'p-lo', cls: 'is-lo', label: `P${p} 低优` };
    return null;
  }

  function hydrateSplitMedia(root) {
    if (!root) return;
    if (C()?.hydrateInlineImages) C().hydrateInlineImages(root);
    const cache = S.splitSmThumbCache || (S.splitSmThumbCache = Object.create(null));
    const pending = S.splitSmThumbPending || (S.splitSmThumbPending = new Set());
    root.querySelectorAll('img[data-sm-thumb]').forEach(img => {
      if (img.dataset.hydrated === '1' && img.getAttribute('src')) return;
      const key = img.dataset.smThumb || '';
      const sep = key.indexOf(':');
      if (sep <= 0) return;
      const tid = key.slice(0, sep);
      const mid = key.slice(sep + 1);
      const applySmThumb = (el, url) => {
        el.src = url;
        el.style.display = 'block';
        el.dataset.hydrated = '1';
        const card = el.closest('.sm-swb-att-img-card');
        if (card) {
          card.classList.add('is-loaded', 'is-thumb-loaded');
          const ph = card.querySelector('.md-img-loading');
          if (ph) ph.style.display = 'none';
        }
      };
      if (cache[key]) {
        const hit = cache[key];
        setBoundedCache(cache, key, hit, 32);
        applySmThumb(img, hit);
        return;
      }
      if (pending.has(key)) return;
      pending.add(key);
      const tObj = getTaskById(tid);
      const mediaObj = Array.isArray(tObj?.sourceMedia) ? tObj.sourceMedia.find(m => m && m.id === mid) : null;
      callBackend('previewSourceMedia', {
        taskId: tid,
        mediaId: mid,
        remoteId: String(mediaObj?.remoteId || ''),
        remoteUrl: String(mediaObj?.remoteUrl || ''),
        name: String(mediaObj?.name || ''),
        blobSha256: String(mediaObj?.blobSha256 || ''),
        thumb: true,
      })
        .then(res => {
          pending.delete(key);
          const url = String(res?.dataUrl || '').trim();
          if (!url) return;
          setBoundedCache(cache, key, url, 32);
          document.querySelectorAll(`img[data-sm-thumb="${CSS.escape(key)}"]`).forEach(el => applySmThumb(el, url));
        })
        .catch(() => {
          pending.delete(key);
        });
    });

    const attCache = S.splitAttThumbCache || (S.splitAttThumbCache = Object.create(null));
    const attPending = S.splitAttThumbPending || (S.splitAttThumbPending = new Set());
    const coreAttCache = C()?.ui?.attThumbCache;
    root.querySelectorAll('img[data-att-thumb]').forEach(img => {
      if (img.dataset.hydrated === '1' && img.getAttribute('src')) return;
      const key = img.dataset.attThumb || '';
      const sep = key.indexOf(':');
      if (sep <= 0) return;
      const tid = key.slice(0, sep);
      const attId = key.slice(sep + 1);
      const applyAttThumb = (el, url) => {
        el.src = url;
        el.style.display = 'block';
        el.dataset.hydrated = '1';
        const card = el.closest('.sm-swb-att-img-card');
        if (card) {
          card.classList.add('is-loaded', 'is-thumb-loaded');
          const ph = card.querySelector('.md-img-loading');
          if (ph) ph.style.display = 'none';
        }
      };
      const hit = attCache[key] || coreAttCache?.[attId] || '';
      if (hit) {
        setBoundedCache(attCache, key, hit, 40);
        applyAttThumb(img, hit);
        return;
      }
      if (attPending.has(key)) return;
      attPending.add(key);
      callBackend('readAttachmentPreview', { taskId: tid, attachmentId: attId })
        .then(res => {
          attPending.delete(key);
          const url = String(res?.dataUrl || '').trim();
          if (!url) return;
          setBoundedCache(attCache, key, url, 40);
          if (coreAttCache) coreAttCache[attId] = url;
          document.querySelectorAll(`img[data-att-thumb="${CSS.escape(key)}"]`).forEach(el => applyAttThumb(el, url));
        })
        .catch(() => {
          attPending.delete(key);
        });
    });
  }

  function renderSplitOriginalPaneHtml(t) {
    if (!t) {
      return `<div class="sm-swb-mid-empty"><div class="sm-empty">请从左侧选择一条需求查看原始描述</div></div>`;
    }
    const core = C();
    const sb = splitSourceBadge(t, null);
    const catTxt = String(t.sourceCategory || '').trim();
    const catCls = /缺陷|bug/i.test(catTxt) ? 'is-bug' : (/需求|req/i.test(catTxt) ? 'is-req' : '');
    const projOrChan = (() => {
      const p = String(t.sourceProject || '').trim();
      const c = String(t.sourceChannel || '').trim();
      const catLow = catTxt.toLowerCase();
      if (p && (!catLow || p.toLowerCase() !== catLow)) return p;
      if (c && (!catLow || c.toLowerCase() !== catLow)) return c;
      return '';
    })();
    const comments = Array.isArray(t.comments) ? t.comments : [];
    const attachments = Array.isArray(t.attachments) ? t.attachments : [];
    const media = Array.isArray(t.sourceMedia) ? t.sourceMedia : [];
    const childCnt = core?.getTaskSplitChildCount ? core.getTaskSplitChildCount(t) : (Array.isArray(t.splitChildren) ? t.splitChildren.length : 0);
    const origTab = S.splitWbOrigTab || 'desc';
    const prio = splitPriorityChip(t.priority);
    const dueInfo = splitDueTone(t.due);
    const creator = String(t.sourceRequester || t.sourceCreator || '').trim();
    const canPostponeOrig = Boolean(dueInfo && dueInfo.cls === 'is-overdue' && t.st !== 'done' && t.st !== 'cancelled' && t.st !== 'archived');
    const metaChips = [
      projOrChan ? `<span class="sm-swb-meta-chip">${esc(projOrChan)}</span>` : '',
      creator ? `<span class="sm-swb-meta-chip">提出：${esc(creator)}</span>` : '',
      dueInfo ? `<span class="sm-swb-meta-chip ${dueInfo.cls}">截止：${esc(dueInfo.full)}</span>` : '',
      canPostponeOrig ? `<button type="button" class="ri-postpone-btn" data-sm-swb-postpone="${esc(t.id)}" title="一键顺延至今日">顺延至今日</button>` : '',
      prio ? `<span class="sm-swb-meta-chip sm-swb-prio-chip ${prio.cls}"><i class="ri-prio-dot ${prio.dot}"></i>${esc(prio.label)}</span>` : '',
    ].filter(Boolean);

    let tabBody = '';
    if (origTab === 'comments') {
      tabBody = comments.length
        ? `<div class="sm-swb-orig-comments">${comments.map(c => `
            <div class="sm-swb-cmt-card">
              <div class="sm-swb-cmt-hd">
                <strong>${esc(c.author || c.creator || '评论')}</strong>
                <span class="sm-muted">${esc(fmtShortTime(c.createdAt || c.time || ''))}</span>
              </div>
              <div class="sm-swb-cmt-body md-prose">${mdBlock(c.content || c.body || '', t.id)}</div>
            </div>`).join('')}</div>`
        : `<div class="sm-empty">暂无评论记录</div>`;
    } else if (origTab === 'children') {
      tabBody = (childCnt > 0 || (t.source === 'yunxiao' && t.externalId))
        ? (renderSplitChildrenSection(t, { compact: true }) || `<div class="sm-empty">尚未拆分子单</div>`)
        : `<div class="sm-empty">尚未拆分子单</div>`;
    } else {
      const descMd = String(t.description || '')
        .replace(/^\s*dingtalk:cid\S+\s*$/gim, '')
        .trim();
      const attItems = [
        ...attachments.map(a => ({
          kind: 'att',
          id: a.id || '',
          name: a.name || '附件',
          path: a.storedPath || a.localPath || a.path || '',
          url: a.url || '',
          isImg: isQcImageName(a.name || a.storedPath || a.localPath || a.path, a.mimeType),
        })),
        ...media.map(m => ({
          kind: 'media',
          id: m.id || '',
          name: m.name || '远端附件',
          path: m.localPath || m.storedPath || '',
          url: m.url || m.remoteUrl || '',
          isImg: Boolean(m.isImage || m.kind === 'image' || isQcImageName(m.name || m.url || m.remoteUrl || m.localPath, m.mimeType)),
        })),
      ];
      const imgAtts = attItems.filter(a => a.isImg);
      const fileAtts = attItems.filter(a => !a.isImg);
      const attImgPhSvg = '<svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3" y="4" width="18" height="16" rx="2"/><circle cx="8.5" cy="9.5" r="1.5"/><path d="m21 15-5-5L5 20"/></svg>';
      const imgGalleryHtml = imgAtts.length
        ? `<div class="sm-swb-att-gallery">
            ${imgAtts.map(a => {
              if (a.path) {
                return `<button type="button" class="sm-swb-att-img-card" data-inline-local-path="${esc(a.path)}" data-open-local-image="${esc(a.path)}" data-file-task="${esc(t.id)}" data-inline-alt="${esc(a.name)}" title="点击放大预览：${esc(a.name)}">
                  <span class="sm-swb-att-img-stage">
                    <span class="sm-swb-att-img-ph md-img-loading" aria-hidden="true">${attImgPhSvg}</span>
                    <img data-inline-local-img="${esc(a.path)}" alt="${esc(a.name)}" style="display:none" />
                    <span class="sm-swb-att-img-zoom">预览</span>
                  </span>
                  <span class="sm-swb-att-img-cap">${esc(a.name)}</span>
                </button>`;
              }
              if (a.kind === 'media' && a.id) {
                return `<button type="button" class="sm-swb-att-img-card" data-open-sm-img="${esc(a.id)}" data-sm-task="${esc(t.id)}" data-inline-alt="${esc(a.name)}" title="点击放大预览：${esc(a.name)}">
                  <span class="sm-swb-att-img-stage">
                    <span class="sm-swb-att-img-ph md-img-loading" aria-hidden="true">${attImgPhSvg}</span>
                    <img data-sm-thumb="${esc(t.id + ':' + a.id)}" alt="${esc(a.name)}" style="display:none" />
                    <span class="sm-swb-att-img-zoom">预览</span>
                  </span>
                  <span class="sm-swb-att-img-cap">${esc(a.name)}</span>
                </button>`;
              }
              if (a.kind === 'att' && a.id) {
                return `<button type="button" class="sm-swb-att-img-card" data-preview-att="${esc(a.id)}" data-preview-task="${esc(t.id)}" data-preview-name="${esc(a.name)}" data-preview-path="${esc(a.path)}" title="点击放大预览：${esc(a.name)}">
                  <span class="sm-swb-att-img-stage">
                    <span class="sm-swb-att-img-ph md-img-loading" aria-hidden="true">${attImgPhSvg}</span>
                    <img data-att-thumb="${esc(t.id + ':' + a.id)}" alt="${esc(a.name)}" style="display:none" />
                    <span class="sm-swb-att-img-zoom">预览</span>
                  </span>
                  <span class="sm-swb-att-img-cap">${esc(a.name)}</span>
                </button>`;
              }
              return a.url
                ? `<button type="button" class="sm-swb-att-chip" data-open-url="${esc(a.url)}" title="${esc(a.name)}">🖼 ${esc(a.name)}</button>`
                : `<span class="sm-swb-att-chip" title="${esc(a.name)}">🖼 ${esc(a.name)}</span>`;
            }).join('')}
          </div>`
        : '';
      const fileListHtml = fileAtts.length
        ? `<div class="sm-swb-orig-atts-list">
            ${fileAtts.map(a => {
              if (a.path) {
                return `<button type="button" class="sm-swb-att-chip" data-open-local-file="${esc(a.path)}" data-file-task="${esc(t.id)}" title="打开本地文件：${esc(a.name)}">📎 ${esc(a.name)}</button>`;
              }
              if (a.kind === 'media' && a.id) {
                return `<button type="button" class="sm-swb-att-chip" data-open-source-media="${esc(a.id)}" data-sm-task="${esc(t.id)}" title="打开附件：${esc(a.name)}">📎 ${esc(a.name)}</button>`;
              }
              return a.url
                ? `<button type="button" class="sm-swb-att-chip" data-open-url="${esc(a.url)}" title="${esc(a.name)}">📎 ${esc(a.name)} ↗</button>`
                : `<span class="sm-swb-att-chip" title="${esc(a.name)}">📎 ${esc(a.name)}</span>`;
            }).join('')}
          </div>`
        : '';
      tabBody = `
        <div class="sm-swb-orig-desc md-prose">${descMd ? mdBlock(descMd, t.id) : '<div class="sm-muted" style="padding:12px 0">暂无详细需求描述</div>'}</div>
        ${attItems.length ? `
        <div class="sm-swb-orig-atts">
          <div class="sm-swb-orig-atts-hd">原始附件 (${attItems.length}) · 点击预览</div>
          ${imgGalleryHtml}
          ${fileListHtml}
        </div>` : ''}`;
    }

    return `
      <div class="sm-swb-mid-hd">
        <div class="sm-swb-mid-hd-top">
          <span class="sm-swb-src-tag ${sb.cls}"><span class="ri-src-pill ${sb.cls}">${sb.tag}</span><span>${esc(sb.full)}</span></span>
          ${catTxt ? `<span class="sm-swb-cat-tag ${catCls}">${esc(catTxt)}</span>` : ''}
          ${window.StarHelmSync?.renderRemoteHostBadge?.(t, C()?.ui?.snap, { compact: true }) || ''}
          ${t.sourceUrl ? `<button type="button" class="sb-mini-act" data-open-url="${esc(t.sourceUrl)}" title="在浏览器中打开原单">原单 ↗</button>` : ''}
          <button type="button" class="sb-mini-act" data-sm-jump-task="${esc(t.id)}" title="跳到任务详情页">详情</button>
          <button type="button" class="sb-mini-act" data-sm-swb-toggle-orig="1" style="margin-left:auto" title="收起原始需求栏，扩大右侧拆单审核区">收起</button>
        </div>
        <h3 class="sm-swb-orig-title">${esc(t.title || t.id)}</h3>
        ${metaChips.length ? `<div class="sm-swb-orig-meta">${metaChips.join('')}</div>` : ''}
        <div class="sm-swb-orig-tabs" role="tablist">
          <button type="button" class="${origTab === 'desc' ? 'active' : ''}" data-sm-swb-orig-tab="desc">需求描述</button>
          <button type="button" class="${origTab === 'comments' ? 'active' : ''}" data-sm-swb-orig-tab="comments">评论${comments.length ? ` <em class="sm-swb-tab-cnt">${comments.length}</em>` : ''}</button>
          ${(childCnt > 0 || (t.source === 'yunxiao' && t.externalId)) ? `<button type="button" class="${origTab === 'children' ? 'active' : ''}" data-sm-swb-orig-tab="children">已拆子单${childCnt > 0 ? ` <em class="sm-swb-tab-cnt">${childCnt}</em>` : ''}</button>` : ''}
        </div>
      </div>
      <div class="sm-swb-mid-body">${tabBody}</div>`;
  }

  function renderSplitWorkbenchPanel(stage, opts = {}) {
    if (!stage) return;
    const existingRoot = stage.querySelector('#smSplitWbRoot');
    const panes = existingRoot ? (opts.panes || 'all') : 'all';

    // Ensure valid selection cleanly via selectSplitWorkbenchTask (never leaking previous task's proposal/items!)
    if (!S.splitTaskId || !getTaskById(S.splitTaskId)) {
      const next = findNextSplitCandidate('');
      if (next?.id && next.id !== S.splitTaskId) {
        selectSplitWorkbenchTask(next.id);
        return;
      }
    }

    const prevLeftScroll = stage.querySelector('.sm-swb-left-list')?.scrollTop || 0;
    const prevMidScroll = stage.querySelector('.sm-swb-mid-body')?.scrollTop || 0;
    const prevRightScroll = stage.querySelector('.sm-swb-right-body')?.scrollTop || 0;
    const prevReposScroll = stage.querySelector('.sm-split-repos-grid')?.scrollTop || 0;
    const prevRolesScroll = stage.querySelector('.sm-split-roles-mgr-list')?.scrollTop || 0;
    const prevMembersScroll = stage.querySelector('.sm-split-members-mgr-list')?.scrollTop || 0;

    // Fast pane-scoped render for mid-only updates
    if (panes === 'mid' && existingRoot) {
      const midSec = existingRoot.querySelector('.sm-swb-mid');
      if (midSec) {
        midSec.innerHTML = renderSplitOriginalPaneHtml(getTaskById(S.splitTaskId));
        const midEl = midSec.querySelector('.sm-swb-mid-body');
        if (midEl) hydrateSplitMedia(midEl);
        C()?.hydrateInlineImages?.(stage);
        if (midEl && prevMidScroll > 0) midEl.scrollTop = prevMidScroll;
      }
      return;
    }

    const computeRightPaneSig = html => {
      const norm = String(html || '').replace(/(data-sm-split-elapsed="[^"]*">)[^<]*(<\/b>)/g, '$1$2');
      return `${norm.length}|${norm}`;
    };

    const buildRightPaneData = () => {
      const curTask = getTaskById(S.splitTaskId);
      const nextCand = findNextSplitCandidate(S.splitTaskId);
      let rightPaneHtml = '';
      if (!curTask) {
        rightPaneHtml = `<div class="sm-swb-right-empty"><div class="sm-empty">选择左侧需求开始拆单</div></div>`;
      } else {
        const { bodyHtml, stats, isReqMode, isJobBusy, totalSplitCnt, isSplitChild, curJob } = renderSplitEditorBodyHtml(curTask);
        const hasDraftItems = S.splitItems.length > 0;
        const isEmptyIdleFooter = !hasDraftItems && !isJobBusy;
        const syncYxActHtml = (curTask?.source === 'yunxiao' && curTask?.externalId && !isSplitChild)
          ? `<button type="button" class="btn sm-mini-btn" data-sm-split-sync-yx="${esc(S.splitTaskId)}"${(isJobBusy || S.splitRefreshing[S.splitTaskId]) ? ' disabled' : ''} title="从云效拉取该需求下已有的 SUB 子单（不重复建单）">${SM_ICONS.refresh}<span>${S.splitRefreshing[S.splitTaskId] ? '同步中…' : '同步云效子单'}</span></button>`
          : '';
        const noSplitActsHtml = syncYxActHtml + (totalSplitCnt === 0 && !isSplitChild
          ? `${curTask?.source === 'yunxiao' ? `<button type="button" class="btn sm-mini-btn${S.splitHandoffOpen ? ' active' : ''}" data-sm-split-handoff-toggle="1"${isJobBusy ? ' disabled' : ''} title="不创建子任务，将原云效单直接转派给指定同事并移入已转交"><span>转派原单 ▾</span></button>` : ''}${curTask?.splitReviewed
              ? `<button type="button" class="btn sm-mini-btn" data-sm-split-reviewed="${esc(S.splitTaskId)}" data-sm-reviewed="0"${isJobBusy ? ' disabled' : ''}>${SM_ICONS.undo}<span>取消不拆</span></button>`
              : `<button type="button" class="btn sm-mini-btn" data-sm-split-reviewed="${esc(S.splitTaskId)}" data-sm-reviewed="1" data-sm-reviewed-note="评估后无需拆子单，直接用原需求单"${isJobBusy ? ' disabled' : ''} title="不创建子任务，保留在自己名下用原单推进">${SM_ICONS.check}<span>不拆·自研</span></button>`}`
          : '');
        rightPaneHtml = `
        <div class="sm-swb-right-hd">
          <div class="sm-swb-right-hd-l">
            ${!S.splitWbShowOriginal ? `<button type="button" class="btn sm-mini-btn sm-swb-expand-btn" data-sm-swb-toggle-orig="1" title="展开原始需求描述栏">◧ 展开原需求</button>` : `<button type="button" class="btn sm-mini-btn sm-swb-compact-orig-btn${S.splitWbCompactOrigOpen ? ' active' : ''}" data-sm-swb-compact-orig="1" title="查看原需求详情与评论">◧ 原单详情</button>`}
            <div class="sm-split-mode-seg" role="tablist">
              <button type="button" class="${isReqMode ? 'active' : ''}" data-sm-split-mode="requirement"${isJobBusy ? ' disabled' : ''}>需求协作拆解</button>
              <button type="button" class="${!isReqMode ? 'active' : ''}" data-sm-split-mode="steps"${isJobBusy ? ' disabled' : ''}>本地步骤拆解</button>
            </div>
            ${!S.splitWbShowOriginal ? `<span class="sm-swb-right-ctx" title="${esc(curTask.title || curTask.id)}">${esc(curTask.title || curTask.id)}</span>` : ''}
            ${window.StarHelmSync?.renderRemoteHostBadge?.(curTask, C()?.ui?.snap, { compact: true }) || ''}
            ${curJob ? renderSplitJobBadgeHtml(curJob) : ''}
          </div>
          <div class="sm-swb-right-hd-r">
            ${nextCand ? `<button type="button" class="btn sm-mini-btn" data-sm-swb-select="${esc(nextCand.id)}">${nextCand.ready ? '下一条待审 →' : '下一条未拆 →'}</button>` : ''}
          </div>
        </div>
        <div class="sm-swb-right-body">${bodyHtml}</div>
        ${(!isEmptyIdleFooter || noSplitActsHtml) ? `
        <div class="sm-swb-right-ft${isEmptyIdleFooter ? ' is-slim' : ''}" style="position:relative">
          <div style="display:flex;align-items:center;gap:8px;min-width:0;flex:1">
            ${!isEmptyIdleFooter ? `<button type="button" class="btn sm-mini-btn" data-sm-split-add="1" title="手动新增一条子任务"${isJobBusy ? ' disabled' : ''}>+ 子任务</button>` : ''}
            <span id="smSplitSummaryHint" class="sm-muted${(stats.unassignedOtherCount > 0 || stats.hasCycle) ? ' is-warn' : ''}" title="${esc(stats.summaryTitle || stats.summaryHint || '')}" style="font-size:11.5px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;${stats.summaryHint && !isEmptyIdleFooter ? '' : 'display:none'}">${esc(stats.summaryHint)}</span>
          </div>
          <div style="display:flex;gap:7px;flex-shrink:0">
            ${noSplitActsHtml}
            ${!isEmptyIdleFooter ? `<button type="button" class="btn primary" id="smSplitApplyBtn" data-sm-split-apply="1"${isJobBusy || !stats.validCount ? ' disabled' : ''}>${curJob?.status === 'applying' ? '建单中…' : (stats.yxPlanCount > 0 ? `拆分建单 (${stats.validCount})` : `确认拆分 (${stats.validCount})`)}</button>` : ''}
          </div>
        </div>` : ''}`;
      }
      return { curTask, rightPaneHtml, nextRightSig: computeRightPaneSig(rightPaneHtml) };
    };

    const syncRightPane = (rightSec, rightPaneHtml, nextRightSig, allowHandoffPos = false) => {
      if (!rightSec) return;
      const changed = rightSec.dataset.swbRightSig !== nextRightSig;
      if (changed) {
        rightSec.innerHTML = rightPaneHtml;
        rightSec.dataset.swbRightSig = nextRightSig;
        const rightEl = rightSec.querySelector('.sm-swb-right-body');
        autoSizeAllSplitTextareas(rightEl);
        rightSec.querySelector('#smSplitFilePicker')?.addEventListener('change', async e => {
          const files = [...(e.target.files || [])];
          e.target.value = '';
          if (files.length) await addSplitFiles(files);
        });
        if (rightEl) hydrateSplitMedia(rightEl);
        if (rightEl) {
          if (opts.scrollToBottom) rightEl.scrollTop = rightEl.scrollHeight;
          else if (prevRightScroll > 0) rightEl.scrollTop = prevRightScroll;
          const reposGridEl = rightEl.querySelector('.sm-split-repos-grid');
          if (reposGridEl && prevReposScroll > 0) reposGridEl.scrollTop = prevReposScroll;
          const rolesListEl = rightEl.querySelector('.sm-split-roles-mgr-list');
          if (rolesListEl && prevRolesScroll > 0) rolesListEl.scrollTop = prevRolesScroll;
          const membersListEl = rightEl.querySelector('.sm-split-members-mgr-list');
          if (membersListEl && prevMembersScroll > 0) membersListEl.scrollTop = prevMembersScroll;
        }
      } else if (opts.scrollToBottom) {
        const rightEl = rightSec.querySelector('.sm-swb-right-body');
        if (rightEl) rightEl.scrollTop = rightEl.scrollHeight;
      }
      if (typeof opts.focusIdx === 'number') {
        const targetInput = rightSec.querySelector(`[data-sm-split-field="title"][data-sm-split-idx="${opts.focusIdx}"]`);
        targetInput?.focus();
      }
      if (!S.splitHandoffOpen && $('#splitHandoffModal')?.classList.contains('open')) closeModal($('#splitHandoffModal'));
    };

    // Fast pane-scoped render for right-only updates (skips left-pane grouping/HTML entirely)
    if (panes === 'right' && existingRoot) {
      const rightSec = existingRoot.querySelector('.sm-swb-right');
      if (rightSec) {
        const { rightPaneHtml, nextRightSig } = buildRightPaneData();
        syncRightPane(rightSec, rightPaneHtml, nextRightSig, true);
      }
      ensureSplitTickTimer();
      return;
    }

    const { unsplit, done } = classifySplitWorkbenchTasks();
    const jobs = getSplitJobList();
    const activeJobCnt = jobs.filter(j => isSplitJobActiveStatus(j.status)).length;
    const readyJobCnt = jobs.filter(j => j.status === 'ready').length;
    const failedJobCnt = jobs.filter(j => j.status === 'failed').length;
    const finishedJobCnt = jobs.filter(j => j.status === 'done' || j.status === 'failed' || j.status === 'cancelled').length;

    const projSet = new Set();
    for (const t of [...unsplit, ...done]) {
      if (t.sourceProject) projSet.add(t.sourceProject);
    }
    const projects = [...projSet].sort();

    const q = String(S.splitWbSearch || '').trim().toLowerCase();
    const projFilter = S.splitWbProject || 'all';
    const matchTask = t => {
      if (!t) return false;
      if (projFilter !== 'all' && (t.sourceProject || '') !== projFilter) return false;
      if (!q) return true;
      return `${t.title || ''} ${t.sourceLabel || ''} ${t.sourceProject || ''} ${t.sourceCreator || ''}`.toLowerCase().includes(q);
    };

    const tab = S.splitWbTab || 'unsplit';
    let listItems = [];
    if (tab === 'queue') {
      listItems = jobs
        .filter(j => {
          const tk = getTaskById(j.taskId);
          if (projFilter !== 'all' && (j.sourceProject || tk?.sourceProject || '') !== projFilter) return false;
          if (!q) return true;
          return `${j.taskTitle || tk?.title || ''} ${j.sourceLabel || ''} ${j.stage || ''}`.toLowerCase().includes(q);
        })
        .map(j => ({ id: j.taskId, task: getTaskById(j.taskId), job: j }));
    } else if (tab === 'done') {
      listItems = done.filter(matchTask).map(t => ({ id: t.id, task: t, job: getSplitJobForTask(t.id) }));
    } else {
      listItems = unsplit.filter(matchTask).map(t => ({ id: t.id, task: t, job: getSplitJobForTask(t.id) }));
    }

    const unsplitIds = new Set(unsplit.map(t => t.id));
    for (const sid of [...S.splitWbSelected]) {
      if (!unsplitIds.has(sid)) S.splitWbSelected.delete(sid);
    }
    const visibleCheckableIds = tab === 'unsplit'
      ? listItems.filter(x => !x.job || !isSplitJobActiveStatus(x.job.status)).map(x => x.id)
      : [];
    const visibleSelectedIds = visibleCheckableIds.filter(id => S.splitWbSelected.has(id));
    S._swbVisibleSelectedIds = visibleSelectedIds;
    const visibleSelCount = visibleSelectedIds.length;
    const hiddenSelCount = Math.max(0, S.splitWbSelected.size - visibleSelCount);
    const allVisibleSelected = visibleCheckableIds.length > 0 && visibleSelCount === visibleCheckableIds.length;
    const someVisibleSelected = visibleSelCount > 0 && !allVisibleSelected;
    const selCount = visibleSelCount;

    const swbChevSvg = '<svg class="sb-chev" width="12" height="12" viewBox="0 0 12 12" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M4.25 2.75 7.5 6 4.25 9.25"/></svg>';
    const renderSwbRowHtml = ({ id, task: tk, job }) => {
      const isCur = id === S.splitTaskId;
      const isBusy = Boolean(job && isSplitJobActiveStatus(job.status));
      const checked = S.splitWbSelected.has(id);
      const sb = splitSourceBadge(tk, job);
      const prio = splitPriorityChip(tk?.priority);
      const dueInfo = splitDueTone(tk?.due);
      const splitCnt = tk && C()?.getTaskSplitChildCount ? C().getTaskSplitChildCount(tk) : 0;
      const badgeHtml = job
        ? renderSplitJobBadgeHtml(job)
        : (splitCnt > 0
          ? `<span class="sm-swb-badge is-done">已拆 ${splitCnt} 条</span>`
          : (tk?.splitReviewed ? `<span class="sm-swb-badge is-muted">已标不拆</span>` : ''));
      const rowTitle = tk?.title || job?.taskTitle || id;
      const dotCls = isBusy
        ? 'run pulse'
        : job?.status === 'ready'
          ? 'review'
          : job?.status === 'failed'
            ? 'err'
            : tk?.st === 'needs_me'
              ? 'warn pulse'
              : tk?.st === 'paused'
                ? 'warn'
                : tk?.st === 'review'
                  ? 'review'
                  : tk?.st === 'shelved'
                    ? 'shelved'
                    : tk?.st === 'running'
                      ? 'run pulse'
                      : tk?.st === 'failed'
                        ? 'err'
                        : 'muted';
      const canQuickEdit = Boolean(tk && tk.st !== 'archived');
      const prioBtnHtml = canQuickEdit
        ? `<button type="button" class="ri-prio-btn${prio ? '' : ' is-empty'}" data-sm-swb-stop="1" data-quick-prio-btn="${esc(id)}" title="${esc(prio ? prio.label : '无优先级')}（点击快捷修改优先级）"><i class="ri-prio-dot ${prio ? prio.dot : 'p-none'}"></i></button>`
        : (prio ? `<i class="ri-prio-dot ${prio.dot}" title="${esc(prio.label)}"></i>` : '');
      const calSvg = '<svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="4" width="18" height="18" rx="2"/><line x1="16" y1="2" x2="16" y2="6"/><line x1="8" y1="2" x2="8" y2="6"/><line x1="3" y1="10" x2="21" y2="10"/></svg>';
      const hoverActsHtml = canQuickEdit ? `
        <span class="ri-hover-acts" data-sm-swb-stop="1">
          <button type="button" class="ri-hov-btn is-due" data-quick-due-btn="${esc(id)}" title="${tk.due ? '快捷修改截止时间（当前：' + esc(tk.due) + '）' : '快捷设置截止时间'}">${calSvg}</button>
          <button type="button" class="ri-hov-btn${tk.pinned ? ' is-on' : ''}" data-pin-task="${esc(id)}" title="${tk.pinned ? '取消置顶' : '置顶到最前'}">★</button>
        </span>` : '';
      const dueRightHtml = dueInfo
        ? (dueInfo.cls === 'is-overdue' && tk && tk.st !== 'done' && tk.st !== 'cancelled' && tk.st !== 'archived'
            ? `<span class="ri-due-wrap" data-sm-swb-stop="1"><button type="button" class="ri-time is-quick-due is-overdue" data-quick-due-btn="${esc(id)}" title="已逾期：${esc(dueInfo.full)}（点击快捷修改）">逾期 ${esc(dueInfo.short)}</button><button type="button" class="ri-postpone-btn" data-sm-swb-postpone="${esc(id)}" title="一键顺延至今日">顺延</button></span>`
            : (canQuickEdit
                ? `<button type="button" class="ri-time is-quick-due ${dueInfo.cls}" data-sm-swb-stop="1" data-quick-due-btn="${esc(id)}" title="截止：${esc(dueInfo.full)}（点击快捷修改）">${esc(dueInfo.short)}</button>`
                : `<span class="ri-time ${dueInfo.cls}" title="截止：${esc(dueInfo.full)}">${esc(dueInfo.short)}</span>`))
        : (canQuickEdit
            ? `<button type="button" class="ri-time is-quick-due is-empty-due" data-sm-swb-stop="1" data-quick-due-btn="${esc(id)}" title="点击快捷设置截止时间">设截止</button>`
            : '');
      return `
        <div class="sm-swb-row${isCur ? ' active' : ''}${tk?.pinned ? ' is-pinned' : ''}${checked ? ' is-checked' : ''}${job?.status === 'ready' ? ' is-ready' : ''}${isBusy ? ' is-running' : ''}" role="button" tabindex="0" aria-label="${esc(rowTitle)}" data-sm-swb-select="${esc(id)}">
          <div class="sm-swb-row-top">
            ${tab === 'unsplit' ? `
            <label class="sm-swb-chk-wrap" data-sm-swb-stop="1">
              <input type="checkbox" aria-label="选择 ${esc(rowTitle)}" data-sm-swb-check="${esc(id)}"${checked ? ' checked' : ''}${isBusy ? ' disabled' : ''} />
            </label>` : `<i class="s-dot ${dotCls} sm-swb-sdot"></i>`}
            <div class="sm-swb-row-title" title="${esc(rowTitle)}">${tk?.pinned ? '<span class="ri-pin-ico" title="已置顶">★ </span>' : ''}${esc(rowTitle)}</div>
          </div>
          ${hoverActsHtml}
          <div class="sm-swb-row-meta">
            <span class="sm-swb-row-meta-l">
              ${prioBtnHtml}
              <span class="ri-src-pill ${sb.cls}">${sb.tag}</span>
              ${tk ? (window.StarHelmSync?.renderRemoteHostBadge?.(tk, C()?.ui?.snap, { compact: true }) || '') : ''}
              <span class="sm-swb-row-sub">${esc(sb.sub)}</span>
            </span>
            ${dueRightHtml}
          </div>
          ${badgeHtml ? `<div class="sm-swb-row-foot">${badgeHtml}
            <span class="sm-swb-row-acts" data-sm-swb-stop="1">
              ${isBusy && job?.status !== 'applying' ? `<button type="button" class="sm-swb-icon-act" data-sm-swb-cancel="${esc(id)}" title="停止本轮拆单"${S._splitCancelling?.[id] ? ' disabled' : ''}>${S._splitCancelling?.[id] ? '停止中…' : '停止'}</button>` : ''}
              ${job && (job.status === 'failed' || job.status === 'cancelled') ? `<button type="button" class="sm-swb-icon-act" data-sm-swb-retry="${esc(id)}" title="重新拆单">重试</button>` : ''}
              ${tab === 'queue' && job && !isBusy ? `<button type="button" class="sm-swb-icon-act" data-sm-swb-dismiss="${esc(id)}" title="从进度列表移出">×</button>` : ''}
            </span>
          </div>` : ''}
        </div>`;
    };

    const buildSwbGroups = () => {
      if (tab === 'queue') {
        const defs = [
          { key: 'queue:running', title: '进行中与排队', tone: 'active', items: [] },
          { key: 'queue:ready', title: '待确认方案', tone: 'attn', items: [] },
          { key: 'queue:failed', title: '拆单失败', tone: 'err', items: [] },
          { key: 'queue:done', title: '已完成与取消', tone: 'split', items: [] },
        ];
        for (const it of listItems) {
          const st = it.job?.status || '';
          if (isSplitJobActiveStatus(st)) defs[0].items.push(it);
          else if (st === 'ready') defs[1].items.push(it);
          else if (st === 'failed') defs[2].items.push(it);
          else defs[3].items.push(it);
        }
        return defs.filter(g => g.items.length > 0);
      }
      if (tab === 'done') {
        const defs = [
          { key: 'done:split', title: '拆分追踪', tone: 'split', items: [] },
          { key: 'done:skip', title: '已标不拆', tone: 'inbox', items: [] },
          { key: 'done:shelved', title: '搁置', tone: 'shelved', items: [] },
          { key: 'done:history', title: '已完成', tone: 'history', items: [] },
        ];
        for (const it of listItems) {
          const tk = it.task;
          const st = tk?.st || '';
          const childCnt = tk && C()?.getTaskSplitChildCount ? C().getTaskSplitChildCount(tk) : (Array.isArray(tk?.splitChildren) ? tk.splitChildren.length : 0);
          if (st === 'done' || st === 'failed' || st === 'cancelled') defs[3].items.push(it);
          else if (st === 'shelved') defs[2].items.push(it);
          else if (childCnt > 0) defs[0].items.push(it);
          else defs[1].items.push(it);
        }
        return defs.filter(g => g.items.length > 0);
      }
      const defs = [
        { key: 'unsplit:attn', title: '需要你确认', tone: 'attn', items: [] },
        { key: 'unsplit:active', title: '执行与排队', tone: 'active', items: [] },
        { key: 'unsplit:inbox', title: '待派发', tone: 'inbox', items: [] },
      ];
      for (const it of listItems) {
        const st = it.task?.st || '';
        if (st === 'needs_me' || st === 'review' || st === 'paused') defs[0].items.push(it);
        else if (st === 'running' || st === 'queued') defs[1].items.push(it);
        else defs[2].items.push(it);
      }
      return defs.filter(g => g.items.length > 0);
    };

    const swbGroups = buildSwbGroups().map(grp => {
      grp.items.sort((a, b) => {
        const pinDiff = (b.task?.pinned ? 1 : 0) - (a.task?.pinned ? 1 : 0);
        if (pinDiff !== 0) return pinDiff;
        let ua = 0;
        let ub = 0;
        if (tab === 'queue') {
          if (grp.key === 'queue:running') {
            // Active queue items keep stable start order instead of jumping on streaming progress ticks.
            ua = Date.parse(a.job?.startedAt || a.job?.createdAt || '') || 0;
            ub = Date.parse(b.job?.startedAt || b.job?.createdAt || '') || 0;
          } else {
            ua = Date.parse(a.job?.finishedAt || a.job?.createdAt || '') || 0;
            ub = Date.parse(b.job?.finishedAt || b.job?.createdAt || '') || 0;
          }
        } else {
          // Keep unsplit/done workbench lists anchored to task timestamps so running split jobs
          // or editing drafts never cause rows to leapfrog each other while browsing.
          ua = Date.parse(a.task?.updatedAt || a.task?.endedAt || a.task?.completedAt || a.task?.createdAt || '') || 0;
          ub = Date.parse(b.task?.updatedAt || b.task?.endedAt || b.task?.completedAt || b.task?.createdAt || '') || 0;
        }
        if (ua !== ub) return ub - ua;
        return String(b.id || '').localeCompare(String(a.id || ''));
      });
      return grp;
    });

    // Compute lightweight structural signatures BEFORE building leftRowsHtml / leftPaneInnerHtml
    S._swbGroupCheckIds = Object.create(null);
    S._swbGroupOverdueMap = Object.create(null);
    const getSplitChildCnt = C()?.getTaskSplitChildCount;
    const rowSigParts = [tab, q, projFilter, S.splitTaskId || ''];
    for (const grp of swbGroups) {
      const expanded = !S.splitWbCollapsedGroups.has(grp.key);
      const overdueIds = [];
      const checkable = [];
      const itemSigs = [];
      for (const x of grp.items) {
        const tk = x.task;
        const j = x.job;
        const d = splitDueTone(tk?.due);
        if (tk && tk.st !== 'done' && tk.st !== 'cancelled' && tk.st !== 'archived' && d && d.cls === 'is-overdue') {
          overdueIds.push(x.id);
        }
        if (tab === 'unsplit' && (!j || !isSplitJobActiveStatus(j.status))) {
          checkable.push(x.id);
        }
        if (expanded) {
          const splitCnt = tk && getSplitChildCnt ? getSplitChildCnt(tk) : 0;
          const jSig = j
            ? `${j.status || ''}:${j.stage || ''}:${j.startedAt || j.createdAt || ''}:${j.error || ''}:${j.draftHeld ? 1 : 0}:${j.blockingClarificationCount || 0}:${j.clarificationCount || 0}:${j.itemCount || 0}:${j.taskTitle || ''}:${j.source || ''}:${j.sourceLabel || ''}:${j.sourceProject || ''}`
            : '';
          itemSigs.push(
            `${x.id}\x1e${tk?.st || ''}\x1e${tk?.title || ''}\x1e${tk?.priority || ''}\x1e${tk?.due || ''}:${d ? d.cls + ':' + d.short : ''}\x1e${tk?.pinned ? 1 : 0}\x1e${tk?.splitReviewed ? 1 : 0}\x1e${splitCnt}\x1e${S.splitWbSelected.has(x.id) ? 1 : 0}\x1e${S._splitCancelling?.[x.id] ? 1 : 0}\x1e${tk?.source || ''}:${tk?.sourceLabel || tk?.srcLbl || ''}:${tk?.sourceProject || ''}:${tk?.sourceChannel || tk?.dingTalkCat || ''}:${tk?.sourceRequester || tk?.sourceCreator || ''}:${tk?.hostId || tk?.remoteHostId || tk?.ownerHostId || ''}\x1e${jSig}`
          );
        }
      }
      S._swbGroupOverdueMap[grp.key] = { ids: overdueIds, title: grp.title };
      if (tab === 'unsplit') S._swbGroupCheckIds[grp.key] = checkable;
      const allGrpSel = tab === 'unsplit' && checkable.length > 1 && checkable.every(id => S.splitWbSelected.has(id));
      rowSigParts.push(`${grp.key}:${expanded ? 1 : 0}:${grp.items.length}:${overdueIds.length}:${checkable.length}:${allGrpSel ? 1 : 0}:${itemSigs.join('\x1d')}`);
    }
    const nextRowsSig = rowSigParts.join('\x1c');

    const yxProjectsGlobal = Array.isArray(S.splitProposal?.yunxiaoProjects) ? S.splitProposal.yunxiaoProjects : [];
    const nextLeftSig = [
      nextRowsSig,
      S.splitWbSearch || '',
      unsplit.length, jobs.length, done.length,
      activeJobCnt, readyJobCnt, failedJobCnt, finishedJobCnt,
      projects.join('\x1f'),
      visibleCheckableIds.length, visibleSelCount, hiddenSelCount,
      allVisibleSelected ? 1 : 0, someVisibleSelected ? 1 : 0,
      S.splitWbBatchInspectCode ? 1 : 0,
      S.splitWbBatchYxProjectId || '',
      yxProjectsGlobal.map(p => `${p.id}:${p.name}`).join(','),
    ].join('\x1b');

    let _cachedLeftRowsHtml = null;
    const getLeftRowsHtml = () => {
      if (_cachedLeftRowsHtml !== null) return _cachedLeftRowsHtml;
      _cachedLeftRowsHtml = swbGroups.length
        ? swbGroups.map(grp => {
            const expanded = !S.splitWbCollapsedGroups.has(grp.key);
            const overdueIds = S._swbGroupOverdueMap[grp.key]?.ids || [];
            let rightActHtml = overdueIds.length > 0
              ? `<button type="button" class="sb-mini-act is-postpone" data-sm-swb-postpone-grp="${esc(grp.key)}" title="将「${esc(grp.title)}」中 ${overdueIds.length} 项逾期任务一键顺延至今日">顺延${overdueIds.length > 1 ? ` (${overdueIds.length})` : ''}</button>`
              : '';
            if (tab === 'unsplit') {
              const checkable = S._swbGroupCheckIds[grp.key] || [];
              if (checkable.length > 1) {
                const allGrpSel = checkable.every(id => S.splitWbSelected.has(id));
                rightActHtml += `<button type="button" class="sb-mini-act" data-sm-swb-grp-sel="${esc(grp.key)}" title="${allGrpSel ? '取消本组多选' : '全选本组任务'}">${allGrpSel ? '取消' : '全选'}</button>`;
              }
            }
            return `
            <div class="sb-group sm-swb-group" data-sm-swb-group="${esc(grp.key)}">
              <div class="sb-group-hd${expanded ? ' is-open' : ' is-collapsed'}">
                <button type="button" class="sb-group-toggle" data-sm-swb-toggle-grp="${esc(grp.key)}" aria-expanded="${expanded ? 'true' : 'false'}">
                  ${swbChevSvg}
                  <i class="sb-grp-dot is-${grp.tone || 'muted'}" aria-hidden="true"></i>
                  <span class="sb-group-title">${esc(grp.title)}</span>
                  <span class="sb-cnt">${grp.items.length}</span>
                </button>
                ${rightActHtml ? `<div class="sb-group-acts">${rightActHtml}</div>` : ''}
              </div>
              ${expanded ? `<div class="sm-swb-group-rows">${grp.items.map(renderSwbRowHtml).join('')}</div>` : ''}
            </div>`;
          }).join('')
        : `<div class="sm-empty" style="padding:28px 14px">${tab === 'queue' ? '暂无拆单进度任务' : (tab === 'done' ? '暂无已拆/不拆任务' : '暂无未拆分需求')}</div>`;
      return _cachedLeftRowsHtml;
    };

    const getLeftPaneInnerHtml = () => {
      const batchBarHtml = tab === 'unsplit' && (selCount > 0 || hiddenSelCount > 0)
        ? `<div class="sm-swb-batch-bar">
          <div class="sm-swb-batch-top">
            <strong>当前已选 ${selCount} 条${hiddenSelCount > 0 ? ` <span class="sm-muted" style="font-weight:400">(另有 ${hiddenSelCount} 条被筛选隐藏)</span>` : ''}</strong>
            <label class="sm-split-chk" title="批量拆单时自动只读查证本地仓库">
              <input type="checkbox" data-sm-swb-batch-inspect="1"${S.splitWbBatchInspectCode ? ' checked' : ''} />
              <span>AI 自动查代码</span>
            </label>
            <button type="button" class="sm-split-role-clear" data-sm-swb-clear-sel="1" style="margin-left:auto">清空</button>
          </div>
          ${yxProjectsGlobal.length > 1 ? `
          <div class="sm-swb-batch-proj">
            <span class="sm-muted">目标云效项目</span>
            <select class="native-sel sm-split-yx-proj-sel" data-sm-swb-batch-yx-proj="1">
              <option value="">自动匹配</option>
              ${yxProjectsGlobal.map(p => `<option value="${esc(p.id)}"${S.splitWbBatchYxProjectId === p.id ? ' selected' : ''}>${esc(p.name)}</option>`).join('')}
            </select>
          </div>` : ''}
          ${selCount > 0 ? `<div class="sm-swb-batch-btns">
            ${selCount >= 2 ? `<button type="button" class="btn sm-mini-btn sm-swb-merge-go" data-sm-swb-merge-start="1" title="将当前可见已选 ${selCount} 条关联需求视为同一件事，综合上下文统一拆解去重"><span>⇄ 合并拆单 (${selCount})</span></button>` : ''}
            <button type="button" class="btn primary sm-mini-btn sm-swb-batch-go" data-sm-swb-batch-start="1">${SM_ICONS.spark}<span>${selCount >= 2 ? `分别拆 (${selCount})` : `批量 AI 拆单 (${selCount})`}</span></button>
          </div>` : ''}
        </div>`
        : '';

      const queueToolbarHtml = tab === 'queue'
        ? `<div class="sm-swb-queue-bar">
          <div class="sm-swb-queue-stats">
            ${activeJobCnt ? `<span class="sm-badge-pill accent">进行中 ${activeJobCnt}</span>` : ''}
            ${readyJobCnt ? `<span class="sm-badge-pill ok">待确认 ${readyJobCnt}</span>` : ''}
            ${failedJobCnt ? `<span class="sm-badge-pill danger">失败 ${failedJobCnt}</span>` : ''}
            ${!activeJobCnt && !readyJobCnt && !failedJobCnt ? `<span class="sm-muted">共 ${jobs.length} 条记录</span>` : ''}
          </div>
          ${finishedJobCnt > 0 ? `<button type="button" class="sb-mini-act" data-sm-swb-clear-done="1">清理已完成</button>` : ''}
        </div>`
        : (tab === 'unsplit'
          ? `<div class="sm-swb-sel-bar">
            <label class="sm-split-chk sm-swb-util-chk">
              <input type="checkbox" data-sm-swb-select-all="1"${allVisibleSelected ? ' checked' : ''}${visibleCheckableIds.length === 0 ? ' disabled' : ''} />
              <span>全选当前 (${visibleCheckableIds.length})</span>
            </label>
            ${jobs.length > 0 ? `<button type="button" class="sm-swb-util-link" data-sm-swb-tab="queue" style="margin-left:auto">${activeJobCnt ? `拆单中 ${activeJobCnt}` : (readyJobCnt ? `待审 ${readyJobCnt}` : `进度 ${jobs.length}`)} →</button>` : ''}
          </div>`
          : '');

      return `
          <div class="sm-swb-left-hd">
            <div class="sm-swb-tabs" role="tablist">
              <button type="button" class="${tab === 'unsplit' ? 'active' : ''}" data-sm-swb-tab="unsplit">未拆 <span>${unsplit.length}</span></button>
              <button type="button" class="${tab === 'queue' ? 'active' : ''}${activeJobCnt || readyJobCnt ? ' has-live' : ''}" data-sm-swb-tab="queue">进度 <span>${jobs.length}</span></button>
              <button type="button" class="${tab === 'done' ? 'active' : ''}" data-sm-swb-tab="done">已拆 <span>${done.length}</span></button>
            </div>
            <div class="sm-swb-filter-row">
              <input type="text" class="native-input sm-swb-search" data-sm-swb-search="1" value="${esc(S.splitWbSearch || '')}" placeholder="搜索标题、项目…" />
              ${projects.length > 1 ? `
              <select class="native-sel sm-swb-proj-sel" data-sm-swb-proj="1" aria-label="按项目筛选">
                <option value="all"${projFilter === 'all' ? ' selected' : ''}>全部项目</option>
                ${projects.map(p => `<option value="${esc(p)}"${projFilter === p ? ' selected' : ''}>${esc(p)}</option>`).join('')}
              </select>` : ''}
            </div>
            ${queueToolbarHtml}
            ${batchBarHtml}
          </div>
          <div class="sm-swb-left-list">${getLeftRowsHtml()}</div>`;
    };

    const patchLeftChromeInPlace = leftAside => {
      if (!leftAside) return;
      const tabBtns = leftAside.querySelectorAll('.sm-swb-tabs [data-sm-swb-tab]');
      tabBtns.forEach(btn => {
        const k = btn.dataset.smSwbTab;
        const sp = btn.querySelector('span');
        if (k === 'unsplit' && sp) sp.textContent = String(unsplit.length);
        if (k === 'queue') {
          if (sp) sp.textContent = String(jobs.length);
          btn.classList.toggle('has-live', Boolean(activeJobCnt || readyJobCnt));
        }
        if (k === 'done' && sp) sp.textContent = String(done.length);
      });
      const selBar = leftAside.querySelector('.sm-swb-sel-bar');
      if (selBar && tab === 'unsplit') {
        const cb = selBar.querySelector('[data-sm-swb-select-all]');
        if (cb) {
          cb.checked = allVisibleSelected;
          cb.disabled = visibleCheckableIds.length === 0;
          cb.indeterminate = someVisibleSelected;
          const lblSpan = cb.closest('label')?.querySelector('span');
          if (lblSpan) lblSpan.textContent = `全选当前 (${visibleCheckableIds.length})`;
        }
      }
    };

    const isLeftInteractiveProtected = leftAside => {
      if (document.activeElement?.matches?.('[data-sm-swb-search]')) return true;
      if ($('#shSelectPop')?.classList.contains('open') && leftAside?.querySelector?.('select.sh-sel-open, select:focus')) return true;
      return false;
    };

    const syncLeftPane = leftAside => {
      if (!leftAside) return;
      if (leftAside.dataset.swbLeftSig === nextLeftSig) return;
      if (isLeftInteractiveProtected(leftAside)) {
        patchLeftChromeInPlace(leftAside);
        const listEl = leftAside.querySelector('.sm-swb-left-list');
        if (listEl && listEl.dataset.swbRowsSig !== nextRowsSig) {
          listEl.innerHTML = getLeftRowsHtml();
          listEl.dataset.swbRowsSig = nextRowsSig;
          if (prevLeftScroll > 0) listEl.scrollTop = prevLeftScroll;
          syncSwbStickyHeaders(listEl);
        }
      } else {
        leftAside.innerHTML = getLeftPaneInnerHtml();
        leftAside.dataset.swbLeftSig = nextLeftSig;
        const selAllCb = leftAside.querySelector('[data-sm-swb-select-all]');
        if (selAllCb) selAllCb.indeterminate = someVisibleSelected;
        const nextLeftEl = leftAside.querySelector('.sm-swb-left-list');
        if (nextLeftEl) {
          nextLeftEl.dataset.swbRowsSig = nextRowsSig;
          if (prevLeftScroll > 0) nextLeftEl.scrollTop = prevLeftScroll;
          syncSwbStickyHeaders(nextLeftEl);
        }
      }
    };

    if (panes === 'left-list' && existingRoot) {
      const leftAside = existingRoot.querySelector('.sm-swb-left');
      patchLeftChromeInPlace(leftAside);
      const listEl = existingRoot.querySelector('.sm-swb-left-list');
      if (listEl && listEl.dataset.swbRowsSig !== nextRowsSig) {
        listEl.innerHTML = getLeftRowsHtml();
        listEl.dataset.swbRowsSig = nextRowsSig;
        listEl.scrollTop = 0;
        syncSwbStickyHeaders(listEl);
      }
      ensureSplitTickTimer();
      return;
    }

    if (panes === 'left' && existingRoot) {
      syncLeftPane(existingRoot.querySelector('.sm-swb-left'));
      ensureSplitTickTimer();
      return;
    }

    const { curTask, rightPaneHtml, nextRightSig } = buildRightPaneData();

    if (panes === 'left-right' && existingRoot) {
      syncLeftPane(existingRoot.querySelector('.sm-swb-left'));
      syncRightPane(existingRoot.querySelector('.sm-swb-right'), rightPaneHtml, nextRightSig, false);
      ensureSplitTickTimer();
      return;
    }

    const rootStyleParts = [];
    if (S.splitWbLeftW > 0) rootStyleParts.push(`--swb-left-w:${S.splitWbLeftW}px`);
    if (S.splitWbMidW > 0) rootStyleParts.push(`--swb-mid-w:${S.splitWbMidW}px`);
    stage.innerHTML = `
      <div class="sm-swb-root${S.splitWbShowOriginal ? '' : ' is-orig-collapsed'}" id="smSplitWbRoot"${rootStyleParts.length ? ` style="${rootStyleParts.join(';')}"` : ''}>
        <aside class="sm-swb-left">${getLeftPaneInnerHtml()}</aside>
        <div class="sm-swb-resizer" data-sm-swb-resize="left" title="拖拽调整列表宽度（双击恢复默认）" role="separator" aria-orientation="vertical"></div>
        ${S.splitWbShowOriginal ? `<section class="sm-swb-mid">${renderSplitOriginalPaneHtml(curTask)}</section><div class="sm-swb-resizer" data-sm-swb-resize="mid" title="拖拽调整原需求与拆单区宽度（双击恢复默认）" role="separator" aria-orientation="vertical"></div>` : ''}
        <section class="sm-swb-right">${rightPaneHtml}</section>
      </div>`;

    const leftAsideFull = stage.querySelector('.sm-swb-left');
    if (leftAsideFull) leftAsideFull.dataset.swbLeftSig = nextLeftSig;
    const leftEl = stage.querySelector('.sm-swb-left-list');
    if (leftEl) leftEl.dataset.swbRowsSig = nextRowsSig;
    const rightSecFull = stage.querySelector('.sm-swb-right');
    if (rightSecFull) rightSecFull.dataset.swbRightSig = nextRightSig;
    const selAllCbFull = stage.querySelector('[data-sm-swb-select-all]');
    if (selAllCbFull) selAllCbFull.indeterminate = someVisibleSelected;
    const midEl = stage.querySelector('.sm-swb-mid-body');
    const rightEl = stage.querySelector('.sm-swb-right-body');
    const wbRoot = stage.querySelector('#smSplitWbRoot');
    bindSplitWorkbenchResizers(wbRoot);
    wbRoot?.addEventListener('keydown', e => {
      const row = e.target?.closest?.('[data-sm-swb-select]');
      if (!row || e.target.closest('input,button,select,textarea,a')) return;
      if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
        const rows = [...wbRoot.querySelectorAll('.sm-swb-left-list .sm-swb-row[data-sm-swb-select]')];
        const idx = rows.indexOf(row);
        if (idx >= 0) {
          const nextRow = rows[e.key === 'ArrowDown' ? Math.min(rows.length - 1, idx + 1) : Math.max(0, idx - 1)];
          if (nextRow && nextRow !== row) {
            e.preventDefault();
            nextRow.focus();
            nextRow.scrollIntoView({ block: 'nearest' });
          }
        }
        return;
      }
      if (e.key !== 'Enter' && e.key !== ' ') return;
      e.preventDefault();
      const tid = row.dataset.smSwbSelect;
      if (tid) {
        selectSplitWorkbenchTask(tid);
        setTimeout(() => {
          document.querySelector(`.sm-swb-left-list .sm-swb-row[data-sm-swb-select="${CSS.escape(tid)}"]`)?.focus({ preventScroll: true });
        }, 0);
      }
    });
    autoSizeAllSplitTextareas(rightEl);
    stage.querySelector('#smSplitFilePicker')?.addEventListener('change', async e => {
      const files = [...(e.target.files || [])];
      e.target.value = '';
      if (files.length) await addSplitFiles(files);
    });
    if (midEl) hydrateSplitMedia(midEl);
    if (rightEl) hydrateSplitMedia(rightEl);
    C()?.hydrateInlineImages?.(stage);
    if (leftEl && prevLeftScroll > 0) leftEl.scrollTop = prevLeftScroll;
    syncSwbStickyHeaders(leftEl);
    if (midEl && prevMidScroll > 0) midEl.scrollTop = prevMidScroll;
    if (rightEl) {
      if (opts.scrollToBottom) rightEl.scrollTop = rightEl.scrollHeight;
      else if (prevRightScroll > 0) rightEl.scrollTop = prevRightScroll;
    }
    if (typeof opts.focusIdx === 'number') {
      const targetInput = stage.querySelector(`[data-sm-split-field="title"][data-sm-split-idx="${opts.focusIdx}"]`);
      targetInput?.focus();
    }
    ensureSplitTickTimer();
  }

  function bindSplitWorkbenchResizers(wbRoot) {
    if (!wbRoot) return;
    wbRoot.querySelectorAll('[data-sm-swb-resize]').forEach(handle => {
      const which = handle.dataset.smSwbResize;
      handle.addEventListener('dblclick', () => {
        if (which === 'left') {
          S.splitWbLeftW = 0;
          wbRoot.style.removeProperty('--swb-left-w');
          try { localStorage.removeItem('starhelm_pref_swb_left_w'); } catch {}
        } else if (which === 'mid') {
          S.splitWbMidW = 0;
          wbRoot.style.removeProperty('--swb-mid-w');
          try { localStorage.removeItem('starhelm_pref_swb_mid_w'); } catch {}
        }
      });
      handle.addEventListener('pointerdown', e => {
        if (e.button !== 0) return;
        e.preventDefault();
        const rootW = wbRoot.getBoundingClientRect().width;
        const leftBox = wbRoot.querySelector('.sm-swb-left');
        const midBox = wbRoot.querySelector('.sm-swb-mid');
        const startX = e.clientX;
        const startLeftW = leftBox ? leftBox.getBoundingClientRect().width : 296;
        const startMidW = midBox ? midBox.getBoundingClientRect().width : 0;
        const hasMid = Boolean(midBox);
        let latestW = which === 'left' ? startLeftW : startMidW;

        wbRoot.classList.add('is-resizing');
        handle.classList.add('is-dragging');
        handle.setPointerCapture?.(e.pointerId);

        let moveRaf = 0;
        let pendingClientX = startX;
        const applyResize = () => {
          moveRaf = 0;
          const dx = pendingClientX - startX;
          if (which === 'left') {
            const maxLeft = Math.max(240, Math.min(540, rootW - (hasMid ? Math.max(240, startMidW) + 380 : 420)));
            latestW = Math.round(Math.max(220, Math.min(maxLeft, startLeftW + dx)));
            wbRoot.style.setProperty('--swb-left-w', `${latestW}px`);
          } else if (which === 'mid') {
            const maxMid = Math.max(260, Math.min(780, rootW - startLeftW - 380));
            latestW = Math.round(Math.max(240, Math.min(maxMid, startMidW + dx)));
            wbRoot.style.setProperty('--swb-mid-w', `${latestW}px`);
          }
        };
        const onMove = ev => {
          pendingClientX = ev.clientX;
          if (!moveRaf) moveRaf = requestAnimationFrame(applyResize);
        };
        const onEnd = () => {
          if (moveRaf) {
            cancelAnimationFrame(moveRaf);
            applyResize();
          }
          handle.removeEventListener('pointermove', onMove);
          handle.removeEventListener('pointerup', onEnd);
          handle.removeEventListener('pointercancel', onEnd);
          wbRoot.classList.remove('is-resizing');
          handle.classList.remove('is-dragging');
          if (which === 'left') {
            S.splitWbLeftW = latestW;
            try { localStorage.setItem('starhelm_pref_swb_left_w', String(latestW)); } catch {}
          } else if (which === 'mid') {
            S.splitWbMidW = latestW;
            try { localStorage.setItem('starhelm_pref_swb_mid_w', String(latestW)); } catch {}
          }
        };
        handle.addEventListener('pointermove', onMove);
        handle.addEventListener('pointerup', onEnd);
        handle.addEventListener('pointercancel', onEnd);
      });
    });
  }

  async function addSplitFiles(fileList) {
    const files = [...(fileList || [])].filter(Boolean);
    if (!files.length || !S.splitTaskId) return;
    if (!Array.isArray(S.splitFiles)) S.splitFiles = [];
    let added = 0;
    const core = C();
    for (const f of files) {
      if (S.splitFiles.length >= 12) {
        toast('拆单最多附加 12 个参考文件或截图', 'warn');
        break;
      }
      try {
        const st = await readQcFileAsStaged(f);
        const res = await callBackend('attachBytes', {
          taskId: S.splitTaskId,
          name: st.name,
          mimeType: st.mimeType,
          dataBase64: st.dataBase64,
          deliverNow: false,
          lean: true,
        });
        applyLeanRes(res);
        const att = res?.attachment;
        if (att?.storedPath) {
          S.splitFiles.push({
            id: att.id || '',
            name: att.name || st.name,
            storedPath: att.storedPath,
            isImage: st.isImage,
            previewUrl: st.dataUrl || '',
          });
          added++;
        }
      } catch (err) {
        toast('添加文件失败：' + errMsg(err), 'warn');
      }
    }
    if (added > 0) {
      saveSplitDraftForCurrentTask();
      renderTaskSplitModal();
      toast(`已附加 ${added} 个参考文件/截图`);
    }
  }

  async function addSplitItemFiles(idx, fileList) {
    const files = [...(fileList || [])].filter(Boolean);
    const it = S.splitItems?.[idx];
    if (!files.length || !S.splitTaskId || !it) return;
    if (!Array.isArray(it.attachments)) it.attachments = [];
    const seen = new Set(it.attachments.map(x => String(x?.storedPath || '').trim().toLowerCase()).filter(Boolean));
    let added = 0;
    const core = C();
    for (const f of files) {
      if (it.attachments.length >= 12) {
        toast('单条云效工单最多附加 12 个图片/文件', 'warn');
        break;
      }
      try {
        const st = await readQcFileAsStaged(f);
        const res = await callBackend('attachBytes', {
          taskId: S.splitTaskId,
          name: st.name,
          mimeType: st.mimeType,
          dataBase64: st.dataBase64,
          deliverNow: false,
          lean: true,
        });
        applyLeanRes(res);
        const att = res?.attachment;
        const p = String(att?.storedPath || '').trim();
        if (p && !seen.has(p.toLowerCase())) {
          seen.add(p.toLowerCase());
          it.attachments.push({
            id: att.id || '',
            name: att.name || st.name,
            storedPath: p,
            isImage: st.isImage,
            source: 'attachment',
            previewUrl: st.dataUrl || '',
          });
          added++;
        }
      } catch (err) {
        toast('上传工单附件失败：' + errMsg(err), 'warn');
      }
    }
    if (added > 0) {
      it._yxPreviewOpen = true;
      saveSplitDraftForCurrentTask(true);
      renderTaskSplitModal();
      toast(`已为子单追加 ${added} 个附件`);
    }
  }

  async function addSplitFilePaths(paths) {
    const clean = (paths || []).map(p => String(p || '').trim()).filter(Boolean);
    if (!clean.length || !S.splitTaskId) return;
    if (!Array.isArray(S.splitFiles)) S.splitFiles = [];
    const core = C();
    try {
      const res = await callBackend('attachFilePaths', { taskId: S.splitTaskId, paths: clean.slice(0, 12), deliverNow: false });
      if (res?.snapshot && core?.setSnapshot) core.setSnapshot(res.snapshot);
      const addedList = Array.isArray(res?.attachments) ? res.attachments : [];
      const seen = new Set(S.splitFiles.map(x => String(x.storedPath || '').toLowerCase()));
      let added = 0;
      for (const att of addedList) {
        if (!att?.storedPath || seen.has(att.storedPath.toLowerCase())) continue;
        seen.add(att.storedPath.toLowerCase());
        S.splitFiles.push({
          id: att.id || '',
          name: att.name || '附件',
          storedPath: att.storedPath,
          isImage: isQcImageName(att.name || att.storedPath, att.mimeType),
          previewUrl: '',
        });
        added++;
      }
      if (added > 0) {
        saveSplitDraftForCurrentTask();
        renderTaskSplitModal();
        toast(`已拖入 ${added} 个参考文件/截图`);
      }
    } catch (err) {
      toast('拖入文件失败：' + errMsg(err), 'warn');
    }
  }

  async function prepareSplitContext(taskId, mode, yunxiaoProjectId = '') {
    const seq = ++S.splitSeq;
    S.splitPreparing = true;
    renderTaskSplitModal();
    try {
      const prep = await callBackend('prepareTaskSplit', {
        taskId,
        mode: mode || '',
        yunxiaoProjectId: yunxiaoProjectId || S.splitYunxiaoProjectId || '',
      });
      if (S.splitSeq !== seq || S.splitTaskId !== taskId) return;
      S.splitProposal = S.splitProposal
        ? {
            ...S.splitProposal,
            ...prep,
            items: S.splitProposal.items,
            rationale: S.splitProposal.rationale,
            warnings: S.splitProposal.warnings,
            clarification: S.splitProposal.clarification,
            engine: S.splitProposal.engine,
            codeInspected: S.splitProposal.codeInspected,
            inspectedRepos: S.splitProposal.inspectedRepos,
          }
        : prep;
      const prevRuleKey = S.splitProjectRuleKey || '';
      if (!S.splitMode && prep?.mode) S.splitMode = prep.mode;
      if (!S.splitRepoPath && prep?.repoPath) S.splitRepoPath = prep.repoPath;
      if (prep?.yunxiaoProjectId) S.splitYunxiaoProjectId = prep.yunxiaoProjectId;
      if (prep?.projectRuleKey) S.splitProjectRuleKey = prep.projectRuleKey;
      if (yunxiaoProjectId || (prep?.projectRuleKey && prevRuleKey && prep.projectRuleKey !== prevRuleKey)) {
        S.splitProjectRulesDraft = prep?.projectSplitRules || '';
      } else if (!S.splitProjectRulesDraft && prep?.projectSplitRules) {
        S.splitProjectRulesDraft = prep.projectSplitRules;
      }
      // Always update default sprint when switching projects (even when S.splitItems is currently empty).
      if (yunxiaoProjectId) {
        const nextDefSprint = prep?.defaultSprintId || '';
        const nextDefSpObj = (Array.isArray(prep?.sprints) ? prep.sprints : []).find(s => s.id === nextDefSprint);
        S.splitDefaultSprintId = nextDefSprint;
        if (Array.isArray(S.splitItems) && S.splitItems.length) {
          for (const it of S.splitItems) {
            const wt = resolveSplitTypeForCat(S.splitProposal, it.workitemCategory || 'Task');
            it.workitemTypeId = wt.id;
            it.workitemTypeName = wt.name;
            it.sprintId = nextDefSprint;
            it.sprintName = nextDefSpObj?.name || '';
            it.versionIds = [];
            it.yunxiaoProjectId = prep?.yunxiaoProjectId || yunxiaoProjectId;
          }
        }
      }
      // Merge newly auto-hydrated Yunxiao/remote attachments unless user explicitly removed them.
      if (Array.isArray(prep?.autoRefFiles) && prep.autoRefFiles.length) {
        const existingPaths = new Set((S.splitFiles || []).map(f => String(f.storedPath || '').toLowerCase()));
        const removedPaths = new Set((S.splitRemovedFilePaths || []).map(p => String(p || '').toLowerCase()));
        for (const af of prep.autoRefFiles) {
          const k = String(af.storedPath || '').toLowerCase();
          if (!k || existingPaths.has(k) || removedPaths.has(k) || S.splitFiles.length >= 12) continue;
          existingPaths.add(k);
          S.splitFiles.push({
            id: af.id || '',
            name: af.name || '附件',
            storedPath: af.storedPath,
            isImage: Boolean(af.isImage),
            previewUrl: '',
          });
        }
      }
      saveSplitDraftForCurrentTask(false);
    } catch (err) {
      if (S.splitSeq === seq && S.splitTaskId === taskId) {
        toast('拉取拆单上下文失败：' + errMsg(err), 'warn');
      }
    } finally {
      if (S.splitSeq === seq && S.splitTaskId === taskId) {
        S.splitPreparing = false;
        const membersHasFocus = Boolean(document.activeElement?.closest?.('#splitMembersModal'));
        if (S.splitMembersOpen && !membersHasFocus) {
          renderSplitMembersModal();
        }
        if (S.splitHandoffOpen) {
          const hList = $('#smSplitHandoffList');
          if (hList) {
            const hScroll = hList.scrollTop;
            hList.innerHTML = renderSplitHandoffListInnerHtml();
            if (hScroll > 0) hList.scrollTop = hScroll;
          }
        }
        if (isEditingSplitRightPane()) {
          S.splitPendingRemoteRefresh = true;
          // Patch the Yunxiao status strip in-place so it never stays stuck on "同步中…" while typing in prompt.
          const yxBar = getSplitRoot()?.querySelector('.sm-split-yx-bar');
          if (yxBar && S.splitProposal?.canCreateYunxiao) {
            yxBar.querySelectorAll('.sm-badge-pill').forEach(b => { if (b.textContent.trim() === '同步中…') b.remove(); });
            yxBar.querySelectorAll('select[disabled]').forEach(sel => { sel.disabled = false; });
            const statsEl = yxBar.querySelector('.sm-split-yx-stats');
            if (statsEl) {
              const ms = Array.isArray(S.splitProposal.members) ? S.splitProposal.members : [];
              const { project: pm, orgOnly: om } = splitMembersByScope(ms);
              const cnt = pm.length > 0 ? pm.length : ms.length;
              const parts = [`项目 ${cnt}人`];
              if (S.splitProposal.syncedCommentCount > 0) parts.push(`${S.splitProposal.syncedCommentCount}评论`);
              if (S.splitProposal.historyMatchCount > 0) parts.push(`参考 ${S.splitProposal.historyMatchCount} 条历史`);
              statsEl.textContent = parts.join(' · ');
              statsEl.title = om.length > 0 ? `当前项目 ${cnt} 人（选人时另含组织内 ${om.length} 人可搜索）` : `当前项目 ${cnt} 人`;
            }
          }
        } else {
          renderTaskSplitModal();
        }
      }
    }
  }

  async function runClarificationFollowUp() {
    if (!S.splitTaskId) return;
    const rawPrompt = String(S.splitClarifyAskPrompt || '').trim();
    const items = Array.isArray(S.splitProposal?.clarification?.items) ? S.splitProposal.clarification.items : [];
    const targets = Array.isArray(S.splitClarifyAskTargets)
      ? S.splitClarifyAskTargets.filter(idx => Number.isInteger(idx) && idx >= 0 && idx < items.length)
      : [];
    if (!rawPrompt && targets.length === 0) {
      toast('请输入追问或纠偏内容，或先点击某条待澄清项的「追问」', 'warn');
      setTimeout(() => $('#smClarifyAskInput')?.focus(), 20);
      return;
    }
    const parts = [];
    if (targets.length > 0) {
      parts.push('重点复核以下待澄清项，确认是否误判或无需澄清（无需澄清请直接从 items 消除并写明理由）：');
      targets.forEach(idx => {
        const q = String(items[idx]?.question || '').trim();
        if (q) parts.push(`- #${idx + 1}: ${q}`);
      });
    }
    if (rawPrompt) {
      parts.push(rawPrompt);
    } else {
      parts.push('请结合原需求、评论与现有代码重新核实上述待澄清项，如已有明确口径或现成实现请直接消除。');
    }
    const composedPrompt = parts.join('\n');
    S.splitClarifyAskPrompt = '';
    S.splitClarifyAskTargets = [];
    await fetchSplitProposal(S.splitTaskId, true, S.splitMode || 'requirement', {
      analyzeOnly: true,
      clarifyFollowUp: true,
      preserveDraftItems: S.splitItems.length > 0,
      extraPromptOverride: composedPrompt,
      clarifications: items,
    });
  }

  async function fetchSplitProposal(taskId, useAi, mode, opts = {}) {
    if (!(S._splitStartingIds instanceof Set)) S._splitStartingIds = new Set();
    if (S._splitStartingIds.has(taskId)) return;
    const freshReset = Boolean(opts.freshReset);
    const analyzeOnly = Boolean(opts.analyzeOnly);
    const clarifyFollowUp = Boolean(opts.clarifyFollowUp);
    const preserveDraftItems = Boolean(opts.preserveDraftItems);
    const ignoreAmbiguityBlock = Boolean(opts.ignoreAmbiguityBlock);
    const clarifications = Array.isArray(opts.clarifications)
      ? opts.clarifications
      : (!freshReset && Array.isArray(S.splitProposal?.clarification?.items) ? S.splitProposal.clarification.items : []);
    S.splitClarifySyncOpen = false;
    if (freshReset) {
      S.splitClarifyAskPrompt = '';
      S.splitClarifyAskTargets = [];
      S.splitClarifyAskOpen = false;
      S.splitClarifyDismissedOpen = false;
    }
    const task = getTaskById(taskId);
    const hasRepos = collectSplitRepoCandidates(task).length > 0;
    if (useAi && S.splitInspectCode && hasRepos) {
      const hasValidChoice = S.splitCodeInspectMode === 'auto' || (S.splitCodeInspectMode === 'repos' && (S.splitRepoPaths || []).length > 0);
      if (!hasValidChoice) {
        S.splitRepoPickerOpen = true;
        renderTaskSplitModal();
        toast('开启读代码查证时，请选择「AI 自动识别」或至少勾选 1 个本地代码仓库', 'warn');
        return;
      }
    }
    S._splitStartingIds.add(taskId);
    try {
      S.splitError = '';
      S.splitRepoPickerOpen = false;
      S.splitRolesManageOpen = false;
      closeSplitMembersModal();
      if (mode) S.splitMode = mode;
      const effectiveMode = S.splitMode || mode || 'requirement';
      const effectiveInspectCode = Boolean(S.splitInspectCode && hasRepos);
      const effectiveInspectMode = effectiveInspectCode ? (S.splitCodeInspectMode || 'auto') : '';
      const filePaths = (S.splitFiles || []).map(f => f.storedPath).filter(Boolean);
      const usedPrompt = typeof opts.extraPromptOverride === 'string'
        ? String(opts.extraPromptOverride).trim()
        : String(S.splitExtraPrompt || '').trim();
      const revisionHistory = (!freshReset && Array.isArray(S.splitHistory))
        ? S.splitHistory.slice(-6).map(h => {
            let itemSummaries = (h.items || []).slice(0, 6).map(it => `[${it.roleLabel || splitRoleMeta(it.role).label}] ${it.title || ''}`);
            let rationale = h.proposal?.rationale || '';
            if (!itemSummaries.length && h.proposal?.clarification) {
              const hc = h.proposal.clarification;
              if (!rationale) rationale = hc.summary || '';
              itemSummaries = [
                ...(hc.items || []).slice(0, 6).map(ci => `[待澄清/${ci.severity || 'advisory'}] ${ci.question || ''}`),
                ...(hc.dismissedItems || []).slice(0, 4).map(di => `[已消除] ${di.question || ''}`),
              ];
            }
            return {
              round: h.round,
              prompt: h.prompt || '',
              rationale,
              itemSummaries,
            };
          })
        : [];
      const cleanDraftItems = (!freshReset && S.splitItems.length)
        ? S.splitItems.map(({ _yxPreviewOpen, _yxPreviewTab, _yxExtraOpen, _descMode, _accMode, ...rest }) => rest)
        : [];
      if (freshReset) {
        S.splitItems = [];
        S.splitHistory = [];
        if (S.splitProposal) S.splitProposal = { ...S.splitProposal, items: [], rationale: '', clarification: null };
        delete S.splitDrafts[taskId];
      } else {
        saveSplitDraftForCurrentTask(false);
      }
      S.splitLoading = true;
      renderTaskSplitModal();
      const res = await callBackend('startSplitJob', {
        taskId,
        useAi,
        mode: effectiveMode,
        extraPrompt: usedPrompt,
        lockedRoles: effectiveMode === 'steps' ? [] : (S.splitLockedRoles || []),
        inspectCode: effectiveInspectCode,
        codeInspectMode: effectiveInspectMode,
        repoPath: (effectiveInspectCode && effectiveInspectMode === 'repos' && S.splitRepoPaths?.length) ? S.splitRepoPaths[0] : '',
        repoPaths: (effectiveInspectCode && effectiveInspectMode === 'repos') ? (S.splitRepoPaths || []) : [],
        filePaths,
        filePathsExplicit: true,
        draftItems: cleanDraftItems,
        draftRationale: (!freshReset && S.splitItems.length) ? (S.splitProposal?.rationale || '') : '',
        revisionHistory,
        freshReset,
        projectRules: S.splitProjectRulesDraft || '',
        station: S.splitStation || '',
        subAgent: isSplitHostStation(S.splitStation || '') ? (S.splitSubAgent || '') : '',
        model: S.splitModel || '',
        effort: S.splitEffort || '',
        yunxiaoProjectId: S.splitYunxiaoProjectId || S.splitProposal?.yunxiaoProjectId || '',
        mergedTaskIds: Array.isArray(S.splitMergedTaskIds) ? S.splitMergedTaskIds.filter(id => id && id !== taskId) : [],
        mergedTaskIdsExplicit: true,
        analyzeOnly,
        clarifyFollowUp,
        preserveDraftItems,
        ignoreAmbiguityBlock,
        clarifications,
      });
      if ('jobs' in (res || {})) {
        applySplitJobsSummaryList(res.jobs);
      }
      if (res?.job) {
        setBoundedCache(S.splitFullJobsById, taskId, res.job, 40);
        if (S.splitTaskId === taskId) {
          S.splitLoading = isSplitJobActiveStatus(res.job.status);
        }
      }
      ensureSplitTickTimer();
      C()?.renderAll?.(true);
      if (S.splitTaskId === taskId) {
        renderTaskSplitModal();
      } else if (C()?.ui?.activePanel === 'split') {
        renderSplitWorkbenchPanel($('#mainStage'), { panes: 'left' });
      }
    } catch (err) {
      if (S.splitTaskId === taskId) {
        S.splitLoading = false;
        const cleanMsg = String(errMsg(err) || '未知错误').replace(/^CallError:\s*/i, '').trim();
        S.splitError = cleanMsg;
        renderTaskSplitModal();
        toast('启动拆单失败：' + cleanMsg, 'warn');
      }
    } finally {
      S._splitStartingIds.delete(taskId);
    }
  }

  async function runBatchSplitLaunch(btn) {
    const visibleSel = Array.isArray(S._swbVisibleSelectedIds) ? S._swbVisibleSelectedIds : [...S.splitWbSelected];
    const taskIds = visibleSel.filter(id => S.splitWbSelected.has(id) && Boolean(getTaskById(id)));
    if (!taskIds.length) {
      toast('请先勾选至少一条当前列表中的未拆分需求', 'warn');
      return;
    }
    const aiPrefs = loadSplitAiPrefs();
    const hasGlobalRepos = (C()?.ui?.snap?.settings?.repos || []).length > 0;
    const inspectCode = Boolean(S.splitWbBatchInspectCode && hasGlobalRepos);
    await runGuarded('sm:batchSplit', btn, async () => {
      try {
        const res = await callBackend('batchStartSplitJobs', {
          taskIds,
          useAi: true,
          mode: 'requirement',
          inspectCode,
          codeInspectMode: inspectCode ? 'auto' : '',
          station: S.splitStation || aiPrefs.station || '',
          subAgent: isSplitHostStation(S.splitStation || aiPrefs.station || '') ? (S.splitSubAgent || aiPrefs.subAgent || '') : '',
          model: S.splitModel || aiPrefs.model || '',
          effort: S.splitEffort || aiPrefs.effort || '',
          yunxiaoProjectId: S.splitWbBatchYxProjectId || '',
        });
        if ('jobs' in (res || {})) {
          applySplitJobsSummaryList(res.jobs);
        }
        S.splitWbSelected.clear();
        S.splitWbTab = 'queue';
        const startedCnt = Array.isArray(res?.started) ? res.started.length : 0;
        const skippedCnt = Array.isArray(res?.skipped) ? res.skipped.length : 0;
        const errCnt = res?.errors ? Object.keys(res.errors).length : 0;
        if (startedCnt > 0 && !S.splitTaskId && res.started[0]?.taskId) {
          selectSplitWorkbenchTask(res.started[0].taskId);
        }
        ensureSplitTickTimer();
        C()?.renderAll?.(true);
        renderSplitWorkbenchPanel($('#mainStage'));
        const parts = [];
        if (startedCnt > 0) parts.push(`已并行启动 ${startedCnt} 条 AI 拆单`);
        if (skippedCnt > 0) parts.push(`跳过 ${skippedCnt} 条进行中`);
        if (errCnt > 0) parts.push(`${errCnt} 条启动失败`);
        toast(parts.join('，') || '已提交批量拆单', errCnt > 0 ? 'warn' : undefined);
      } catch (err) {
        toast('批量拆单启动失败：' + errMsg(err), 'warn');
      }
    }, '启动中…');
  }

  function openTaskSplitModal(taskId) {
    if (!taskId) return;
    closeModal($('#dispatchModal'));
    closeModal($('#taskSplitModal'));
    selectSplitWorkbenchTask(taskId);
    const core = C();
    if (core?.activatePanel) {
      if (core.ui?.activePanel !== 'split') {
        core.activatePanel('split');
      } else {
        renderSplitWorkbenchPanel($('#mainStage'));
      }
    }
  }

  /* ========================================================================
     #2 Checkpoint AI Copilot
     ======================================================================== */

  function resolveCanonicalCheckpointOption(options, recommended) {
    const rec = String(recommended || '').trim();
    if (!rec) return '';
    const opts = Array.isArray(options) ? options.map(o => String(o || '').trim()).filter(Boolean) : [];
    if (!opts.length) return rec;
    const exact = opts.find(o => o === rec);
    if (exact) return exact;
    const norm = s => s.replace(/\s*\((?:recommended|推荐)\)\s*/ig, '').replace(/\s*（推荐）\s*/g, '').replace(/\s+/g, ' ').trim().toLowerCase();
    const recNorm = norm(rec);
    const byNorm = opts.find(o => norm(o) === recNorm);
    if (byNorm) return byNorm;
    const byPrefix = opts.find(o => norm(o).startsWith(recNorm) || recNorm.startsWith(norm(o)));
    if (byPrefix) return byPrefix;
    const mCode = rec.match(/^(?:方案|option)\s*([A-Za-z0-9])/i);
    if (mCode) {
      const tag = mCode[1].toLowerCase();
      const byCode = opts.find(o => {
        const mo = o.match(/^(?:方案|option)\s*([A-Za-z0-9])/i);
        return mo && mo[1].toLowerCase() === tag;
      });
      if (byCode) return byCode;
    }
    return rec;
  }

  function renderCheckpointAdvisorBody(t, advice, loading) {
    const cpId = t?.activeCheckpoint?.id || '';
    if (loading && !advice) {
      return `<div class="sm-cp-adv-hd"><div class="sm-cp-adv-hd-l"><span class="sm-badge-pill accent">✦ AI 参谋</span><span class="sm-muted">正在分析当前卡点风险与最优选择…</span></div></div>`;
    }
    if (!advice) {
      return `<div class="sm-cp-adv-hd"><div class="sm-cp-adv-hd-l"><span class="sm-badge-pill accent">✦ AI 决策参谋</span><span class="sm-muted">点击获取当前卡点的风险评估与推荐方案</span></div><button type="button" class="btn sm-mini-btn" data-sm-cp-advise="${esc(t.id)}">生成建议</button></div>`;
    }
    const riskMap = { low: ['低风险', 'ok'], medium: ['中风险', 'warn'], high: ['高风险', 'danger'] };
    const [rLbl, rCls] = riskMap[advice.riskLevel] || ['中风险', 'warn'];
    const canonicalRec = resolveCanonicalCheckpointOption(t?.activeCheckpoint?.options, advice.recommendedOption);
    const canFastApprove = Boolean(advice.autoApproveSafe && canonicalRec);
    const recDisplay = mdPlain(advice.recommendedOption || canonicalRec || '')
      .replace(/\s*\((?:recommended|推荐)\)\s*$/i, '')
      .replace(/\s*（推荐）\s*$/, '');

    return `
      <div class="sm-cp-adv-hd">
        <div class="sm-cp-adv-hd-l">
          <span class="sm-badge-pill accent">✦ AI 参谋</span>
          <span class="sm-badge-pill ${rCls}">${rLbl}</span>
        </div>
        <button type="button" class="btn sm-mini-btn" data-sm-cp-advise="${esc(t.id)}" title="重新分析" aria-label="重新分析">${SM_ICONS.refresh}</button>
      </div>
      <div class="sm-cp-advisor-line">
        <span><strong>纠结点：</strong>${mdInline(advice.summary || '请确认是否继续', t.id, { plain: true })}</span>
      </div>
      ${recDisplay ? `<div class="sm-cp-adv-rec"><strong>推荐：</strong>${esc(recDisplay)}</div>` : ''}
      <div class="sm-cp-adv-ft">
        <span><strong>${advice.riskLevel === 'low' ? '影响说明：' : '选错后果：'}</strong>${mdInline(advice.consequence || '可能偏离预期或增加返工成本', t.id, { plain: true })}</span>
        ${canFastApprove ? `<button type="button" class="btn sm-mini-btn is-fast-approve" style="flex-shrink:0" data-sm-cp-fast="${esc(t.id)}" data-sm-cp-opt="${esc(canonicalRec)}" data-sm-cp-id="${esc(cpId)}">${SM_ICONS.zap}<span>按推荐快速放行</span></button>` : ''}
      </div>`;
  }

  function checkpointAdviceKey(t) {
    const cp = t?.activeCheckpoint;
    if (!t || !cp) return '';
    const opts = Array.isArray(cp.options) ? cp.options.join('\u001f') : '';
    const raw = [cp.id || '', cp.kind || '', cp.title || '', cp.prompt || '', cp.command || '', opts].join('\u001e');
    let h = 2166136261;
    for (let i = 0; i < raw.length; i++) {
      h ^= raw.charCodeAt(i);
      h = Math.imul(h, 16777619);
    }
    return `${t.id}|${cp.id || ''}|${(h >>> 0).toString(36)}`;
  }

  function renderCheckpointAdvisorSlot(t) {
    if (!t || !t.activeCheckpoint) return '';
    const key = checkpointAdviceKey(t);
    const cached = S.cpAdviceCache[key] || null;
    const loading = Boolean(S.cpAdviceLoading[key]);
    return `<div class="sm-cp-advisor" id="smCpAdvisor" data-sm-cp-task="${esc(t.id)}" data-sm-cp-key="${esc(key)}">${renderCheckpointAdvisorBody(t, cached, loading)}</div>`;
  }

  async function loadCheckpointAdvice(taskId, force = false) {
    const t = getTaskById(taskId);
    if (!t || !t.activeCheckpoint) return null;
    const key = checkpointAdviceKey(t);
    const expectedPrompt = String(t.activeCheckpoint.prompt || '').trim();
    if (!force && (S.cpAdviceLoading[key] || S.cpAdviceCache[key])) {
      if (S.cpAdviceCache[key]) {
        const slot = $('#smCpAdvisor');
        if (slot && slot.dataset.smCpKey === key) slot.innerHTML = renderCheckpointAdvisorBody(t, S.cpAdviceCache[key], false);
      }
      return S.cpAdviceCache[key] || null;
    }
    const seq = ++S.cpAdviceSeq;
    S.cpAdviceLoading[key] = true;
    const slotNow = $('#smCpAdvisor');
    if (slotNow && slotNow.dataset.smCpKey === key) {
      slotNow.innerHTML = renderCheckpointAdvisorBody(t, force ? null : (S.cpAdviceCache[key] || null), true);
    }
    try {
      const advice = await callBackend('adviseCheckpoint', { taskId: t.id, useAi: true });
      delete S.cpAdviceLoading[key];
      const retPrompt = String(advice?.questionPrompt || '').trim();
      const liveTask = getTaskById(taskId);
      const liveKey = checkpointAdviceKey(liveTask);
      const livePrompt = String(liveTask?.activeCheckpoint?.prompt || '').trim();
      // Guard against multi-question race (Question 1/3 -> 2/3): only cache & render if the returned advice matches the displayed question!
      let targetKey = key;
      if (retPrompt && retPrompt !== expectedPrompt) {
        if (liveTask && retPrompt === livePrompt && liveKey) {
          targetKey = liveKey;
        } else {
          return null;
        }
      }
      const cacheKeys = Object.keys(S.cpAdviceCache);
      if (cacheKeys.length > 40) delete S.cpAdviceCache[cacheKeys[0]];
      S.cpAdviceCache[targetKey] = advice;
      const slot = $('#smCpAdvisor');
      if (slot && slot.dataset.smCpKey === targetKey) {
        slot.innerHTML = renderCheckpointAdvisorBody(liveTask || t, advice, false);
      }
      return advice;
    } catch {
      delete S.cpAdviceLoading[key];
      if (S.cpAdviceSeq === seq) {
        const slot = $('#smCpAdvisor');
        if (slot && slot.dataset.smCpKey === key) {
          slot.innerHTML = renderCheckpointAdvisorBody(t, null, false);
        }
      }
      return null;
    }
  }

  /* ========================================================================
     #12/#14/#20/#21 Review & Active Workbench Card
     ======================================================================== */

  function parseWbTimeMs(v) {
    if (!v) return 0;
    if (typeof v === 'number') return Number.isFinite(v) ? v : 0;
    const ms = Date.parse(String(v));
    return Number.isFinite(ms) && ms > 946684800000 ? ms : 0;
  }

  function fmtWbRefreshBadge(ms) {
    if (!ms || ms <= 0) return '';
    const d = new Date(ms);
    if (Number.isNaN(d.getTime())) return '';
    const pad = n => String(n).padStart(2, '0');
    const now = new Date();
    const sameDay = d.getFullYear() === now.getFullYear() && d.getMonth() === now.getMonth() && d.getDate() === now.getDate();
    const shortStr = sameDay
      ? `${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
      : `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
    const fullStr = `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
    return `<span class="sm-wb-ts" title="最近刷新时间：${esc(fullStr)}">更新于 ${esc(shortStr)}</span>`;
  }

  function applyWorkbenchDelta(res) {
    const core = C();
    if (res?.task && !res?.snapshot && core?.applyTaskDelta) {
      core.applyTaskDelta(res.task, res.stateVersion, { metaOnly: true });
      return;
    }
    if (res?.snapshot) core?.setSnapshot(res.snapshot);
  }

  async function probeWorkbenchGitFiles(tid, opts = {}) {
    if (!tid || S.filesLoading[tid]) return false;
    const { forceRefresh = false, silent = true } = opts;
    S.filesLoading[tid] = true;
    refreshReviewWorkbenchModal();
    try {
      const res = await callBackend('refreshTaskGitChanges', { taskId: tid, forceRefresh, lean: true });
      S.filesRefreshedAt[tid] = Date.now();
      applyWorkbenchDelta(res);
      if (!silent) toast('已重新扫描本地 Git 仓库与代码改动');
      return true;
    } catch (err) {
      if (!silent) toast('刷新改动失败：' + errMsg(err), 'warn');
      return false;
    } finally {
      delete S.filesLoading[tid];
      refreshReviewWorkbenchModal();
    }
  }

  async function probeWorkbenchDevOps(tid, opts = {}) {
    if (!tid || S.devopsLoading[tid]) return false;
    const { forceRefresh = false, silent = true } = opts;
    S.devopsLoading[tid] = true;
    refreshReviewWorkbenchModal();
    try {
      const res = await callBackend('getTaskDevOpsStatus', { taskId: tid, forceRefresh, lean: true });
      S.devopsRefreshedAt[tid] = parseWbTimeMs(res?.devOps?.checkedAt) || Date.now();
      applyWorkbenchDelta(res);
      if (!silent) toast('已刷新云效 MR 与流水线状态');
      return true;
    } catch (err) {
      if (!silent) toast('刷新流水线失败：' + errMsg(err), 'warn');
      return false;
    } finally {
      delete S.devopsLoading[tid];
      refreshReviewWorkbenchModal();
    }
  }

  function stopWorkbenchLiveTicker() {
    if (S.wbLiveTimer) {
      clearInterval(S.wbLiveTimer);
      S.wbLiveTimer = 0;
    }
  }

  function syncWorkbenchLiveTicker() {
    const modal = $('#reviewWorkbenchModal');
    const isOpen = Boolean(modal && modal.classList.contains('open') && S.wbModalTaskId);
    if (!isOpen) {
      stopWorkbenchLiveTicker();
      return;
    }
    const t = getTaskById(S.wbModalTaskId);
    const m = t ? buildReviewWorkbenchModel(t) : null;
    const needGitLive = Boolean(t && m && m.canGit && m.hasWorkspace && t.st === 'running');
    const needPipeLive = Boolean(t && m && m.showDevops && m.hasYunxiaoCfg && m.devOps?.pipelineStatus === 'running');
    if (!needGitLive && !needPipeLive) {
      stopWorkbenchLiveTicker();
      return;
    }
    if (S.wbLiveTimer) return;
    S.wbLiveTimer = setInterval(() => {
      const curModal = $('#reviewWorkbenchModal');
      if (!curModal || !curModal.classList.contains('open') || !S.wbModalTaskId) {
        stopWorkbenchLiveTicker();
        return;
      }
      if (document.hidden || document.documentElement.dataset.winHidden === 'true') return;
      const curT = getTaskById(S.wbModalTaskId);
      const curM = curT ? buildReviewWorkbenchModel(curT) : null;
      if (!curT || !curM) { stopWorkbenchLiveTicker(); return; }
      const now = Date.now();
      const wantGit = curM.canGit && curM.hasWorkspace && curT.st === 'running';
      const wantPipe = curM.showDevops && curM.hasYunxiaoCfg && curM.devOps?.pipelineStatus === 'running';
      if (!wantGit && !wantPipe) { stopWorkbenchLiveTicker(); return; }
      if (wantGit && !S.filesLoading[curT.id] && (now - (S.filesRefreshedAt[curT.id] || 0) >= 12000)) {
        probeWorkbenchGitFiles(curT.id, { forceRefresh: false, silent: true });
      }
      if (wantPipe && !S.devopsLoading[curT.id] && (now - (S.devopsRefreshedAt[curT.id] || 0) >= 15000)) {
        probeWorkbenchDevOps(curT.id, { forceRefresh: true, silent: true });
      }
    }, 3000);
  }

  function autoProbeGitFiles(tid) { return probeWorkbenchGitFiles(tid, { forceRefresh: false, silent: true }); }
  function autoProbeWorkbench(tid) { return probeWorkbenchDevOps(tid, { forceRefresh: false, silent: true }); }

  function hasYunxiaoDevOpsConfigured() {
    const cfg = C()?.ui?.snap?.settings || {};
    return Boolean((cfg.yunxiaoEndpoint || '').trim() || cfg.hasYunxiaoToken || (cfg.yunxiaoToken || '').trim());
  }

  function buildReviewWorkbenchModel(t) {
    if (!t) return null;
    const core = C();
    const canGit = core?.canFeature ? core.canFeature('gitWorkbench') : true;
    const canDevops = core?.canFeature ? core.canFeature('devopsPipeline') : true;
    const hasYunxiaoCfg = hasYunxiaoDevOpsConfigured();
    if (!canGit && !(canDevops && hasYunxiaoCfg)) return null;

    const eligibleSt = t.st === 'review' || t.st === 'running' || t.st === 'needs_me' || t.st === 'paused' || t.st === 'shelved' || t.st === 'done';
    const hasWorkspace = Boolean(t.workspacePath || t.repoPath) && t.bay !== 'cloud_ai';
    const hasRelevantData = t.isCodeTask || t.source === 'yunxiao' || (t.files || []).length > 0 || (Number(t.fileCount) || 0) > 0 || Boolean(t.devOps) || (t.reviewFindings || []).length > 0 || Boolean(t.baseline) || Boolean(t.branchName) || (canGit && hasWorkspace);
    if (!eligibleSt || !hasRelevantData) return null;

    if (t.st === 'running') {
      delete S.workbenchAutoProbed[t.id];
      delete S.checklistByTask[t.id];
    }

    const files = t.files || [];
    const devOps = t.devOps || null;
    const findings = t.reviewFindings || [];
    const crStatus = t.crossReviewStatus || '';
    const crLoading = Boolean(S.crossReviewLoading[t.id]);
    const devopsLoading = Boolean(S.devopsLoading[t.id]);
    const filesLoading = Boolean(S.filesLoading[t.id]);
    const clLoading = Boolean(S.checklistLoading[t.id]);
    const checklist = S.checklistByTask[t.id] || null;

    const sentCount = findings.filter(f => Boolean(f?.sentAt)).length;
    const pendingCount = findings.length - sentCount;
    const crBadge = (() => {
      if (crLoading || crStatus === 'running') return '<span class="sm-badge-pill accent">复审中…</span>';
      if (crStatus === 'passed') return '<span class="sm-badge-pill ok">复审通过 ✓</span>';
      if (findings.length > 0 && pendingCount === 0) return `<span class="sm-badge-pill accent">已发修复 (${sentCount})</span>`;
      if (findings.length > 0 && sentCount > 0) return `<span class="sm-badge-pill warn">${pendingCount} 项待处理</span><span class="sm-badge-pill accent">${sentCount} 项已发修复</span>`;
      if (crStatus === 'issues' || findings.length > 0) return `<span class="sm-badge-pill warn">发现 ${findings.length || 1} 项待关注</span>`;
      return '<span class="sm-badge-pill">待复审</span>';
    })();

    const isTerminal = t.st === 'done' || t.st === 'archived' || t.st === 'cancelled';
    const isGenericBranch = /^(?:main|master|dev|develop|development|test|staging|release|head)$/i.test(String(t.branchName || '').trim());
    // Decoupled optional Yunxiao DevOps plugin: only display when Yunxiao is actually configured
    // OR when this task already has genuine synced MR/pipeline data (never show empty Yunxiao scaffolding without Yunxiao!).
    const hasRealDevOpsData = Boolean(
      devOps && (
        devOps.mrUrl || devOps.pipelineUrl ||
        (devOps.mrStatus && devOps.mrStatus !== 'none') ||
        (devOps.pipelineStatus && devOps.pipelineStatus !== 'none')
      )
    );
    const showDevops = canDevops && (
      (hasYunxiaoCfg && (t.source === 'yunxiao' || Boolean(devOps) || (Boolean(t.branchName) && !isGenericBranch))) ||
      hasRealDevOpsData
    );
    if (!showDevops && !canGit) return null;

    const devopsHtml = showDevops ? (() => {
      const mrSt = devOps?.mrStatus || 'none';
      const mrCls = mrSt === 'merged' ? 'ok' : (mrSt === 'opened' ? 'accent' : '');
      const pipeSt = devOps?.pipelineStatus || 'none';
      const pipeCls = pipeSt === 'success' ? 'ok' : (pipeSt === 'fail' ? 'danger' : (pipeSt === 'running' ? 'accent' : ''));
      const mrPrefix = devOps?.mrId ? `MR #${devOps.mrId} ` : '';
      const mrLbl = { opened: `${mrPrefix}评审中`, merged: `${mrPrefix}已合入`, closed: `${mrPrefix}已关闭`, none: '暂无 MR' }[mrSt] || mrSt;
      const pipeBaseLbl = { running: '流水线运行中', success: '流水线通过 ✓', fail: '流水线失败 ✕', canceled: '已取消', none: '无流水线' }[pipeSt] || pipeSt;
      const pipeLbl = (pipeSt !== 'none' && devOps?.pipelineName) ? `${pipeBaseLbl} · ${devOps.pipelineName}` : pipeBaseLbl;
      const tailLines = (devOps?.failureLogTail || '').split(/\r?\n/).slice(-30).join('\n').trim();

      const devopsTsMs = S.devopsRefreshedAt[t.id] || parseWbTimeMs(devOps?.checkedAt);
      const devopsTsHtml = fmtWbRefreshBadge(devopsTsMs);
      const pipeLiveHtml = (pipeSt === 'running' && hasYunxiaoCfg)
        ? `<span class="sm-wb-live-pill"><i class="s-dot run pulse"></i>实时跟踪</span>`
        : '';
      const spinIco = SM_ICONS.refresh.replace('class="sm-ico"', 'class="sm-ico is-spin"');

      return `
        <div class="sm-wb-sec">
          <div class="sm-sec-hd">
            <div style="display:flex;align-items:center;gap:7px;flex-wrap:wrap;min-width:0">
              <span class="sm-sec-title">${SM_ICONS.pipeline}<span>云效 DevOps &amp; 流水线</span></span>
              ${pipeLiveHtml}
              ${devopsTsHtml}
            </div>
            <button type="button" class="btn sm-mini-btn" data-sm-devops-refresh="${esc(t.id)}"${devopsLoading ? ' disabled' : ''}>${devopsLoading ? `${spinIco}<span>刷新中…</span>` : `${SM_ICONS.refresh}<span>刷新流水线</span>`}</button>
          </div>
          ${devopsLoading ? `<div class="sm-wb-load-bar" aria-label="正在加载云效流水线状态"></div>` : ''}
          ${(devopsLoading && !devOps) ? `
            <div class="sm-wb-skel-row">
              <span class="sm-wb-skel" style="width:110px"></span>
              <span class="sm-wb-skel" style="width:160px"></span>
              <span class="sm-wb-skel" style="width:130px"></span>
            </div>
            <div class="sm-muted">正在查询云效 MR 与流水线最新状态…</div>` : `
            <div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap">
              ${devOps?.repoName ? `<span class="sm-badge-pill">仓库：${esc(devOps.repoName)}</span>` : ''}
              <span class="sm-badge-pill">分支：${esc(devOps?.branch || t.branchName || '未关联')}</span>
              ${safeHttpUrl(devOps?.mrUrl) ? `<a class="sm-badge-pill ${mrCls}" href="${esc(safeHttpUrl(devOps.mrUrl))}" target="_blank" rel="noreferrer" title="${esc(devOps?.mrTitle || '')}">${esc(mrLbl)}</a>` : `<span class="sm-badge-pill ${mrCls}" title="${esc(devOps?.mrTitle || '')}">${esc(mrLbl)}</span>`}
              ${safeHttpUrl(devOps?.pipelineUrl) ? `<a class="sm-badge-pill ${pipeCls}" href="${esc(safeHttpUrl(devOps.pipelineUrl))}" target="_blank" rel="noreferrer" title="${esc(devOps?.pipelineName || '')}">${esc(pipeLbl)}</a>` : `<span class="sm-badge-pill ${pipeCls}" title="${esc(devOps?.pipelineName || '')}">${esc(pipeLbl)}</span>`}
              ${devOps?.deployEnv ? `<span class="sm-badge-pill accent">部署：${esc(devOps.deployEnv)}</span>` : ''}
              ${devOps?.error ? `<span class="sm-muted" style="color:var(--warn)">${esc(devOps.error)}</span>` : ''}
            </div>`}
          ${(pipeSt === 'fail' || tailLines) ? `
            <details style="margin-top:2px">
              <summary style="cursor:pointer;font-size:11.5px;color:var(--danger)">查看构建报错日志（末 30 行）</summary>
              <pre style="margin:6px 0 0;padding:8px;border-radius:7px;background:var(--surf-sub);border:1px solid var(--line);font-family:var(--font-mono);font-size:11px;max-height:180px;overflow:auto;white-space:pre-wrap;color:var(--text-2)">${esc(tailLines || '未拉取到详细日志')}</pre>
            </details>
            ${!isTerminal ? `<div><button type="button" class="btn sm-mini-btn" style="color:var(--danger);border-color:rgba(var(--danger-rgb,255,156,165),.4)" data-sm-devops-fix="${esc(t.id)}">${SM_ICONS.wrench}<span>发给智能体修构建报错</span></button></div>` : ''}` : ''}
        </div>`;
    })() : '';

    const getCrSelectedSet = () => {
      const raw = S.crossReviewSelected[t.id];
      const valid = new Set();
      if (raw instanceof Set) {
        for (const idx of raw) {
          if (Number.isInteger(idx) && idx >= 0 && idx < findings.length) valid.add(idx);
        }
      }
      if (valid.size > 0) S.crossReviewSelected[t.id] = valid;
      else delete S.crossReviewSelected[t.id];
      return valid;
    };
    const crSelSet = getCrSelectedSet();
    const crCanBatch = !isTerminal && findings.length >= 2;
    const crSelCount = crSelSet.size;
    const crSelectAllPool = pendingCount > 0
      ? findings.map((f, idx) => (f?.sentAt ? -1 : idx)).filter(idx => idx >= 0)
      : findings.map((_, idx) => idx);
    const crAllSelected = crCanBatch && crSelectAllPool.length > 0 && crSelectAllPool.every(idx => crSelSet.has(idx));
    const crSelectAllLabel = pendingCount > 0 && sentCount > 0
      ? `全选待处理（已选 ${crSelCount} / ${pendingCount}）`
      : `全选（已选 ${crSelCount} / ${findings.length}）`;

    const crossReviewHtml = `
      <div class="sm-wb-sec">
        <div class="sm-sec-hd">
          <div style="display:flex;align-items:center;gap:7px;flex-wrap:wrap">
            <span class="sm-sec-title">${SM_ICONS.shield}<span>独立双视角复审</span></span>
            ${crBadge}
          </div>
          <button type="button" class="btn sm-mini-btn${crLoading ? ' is-loading' : ''}" data-sm-cross-review="${esc(t.id)}"${crLoading ? ' disabled' : ''}${(() => { const ro = window.StarHelmSync?.getRemoteOwnerInfo?.(t, C()?.ui?.snap); return ro ? ` title="将在「${esc(ro.hostName)}」执行独立复审"` : ''; })()}>${crLoading ? '<span class="btn-spin is-sm" aria-hidden="true"></span><span>复审中…</span>' : '独立复审'}</button>
        </div>
        ${crCanBatch ? `
          <div class="sm-cr-batch-bar">
            <label class="sm-cr-selall">
              <input type="checkbox" class="sm-cr-chk" data-sm-cr-select-all="${esc(t.id)}"${crAllSelected ? ' checked' : ''} />
              <span>${crSelectAllLabel}</span>
            </label>
            <button type="button" class="btn primary sm-mini-btn" data-sm-fix-selected="${esc(t.id)}"${crSelCount === 0 ? ' disabled' : ''}>${SM_ICONS.wrench}<span>${crSelCount > 0 ? `合并发给智能体修复 (${crSelCount})` : '合并发给智能体修复'}</span></button>
          </div>` : ''}
        ${findings.length ? `
          <div style="display:flex;flex-direction:column;gap:6px">
            ${findings.map((f, i) => {
              const sCls = f.severity === 'high' ? 'danger' : (f.severity === 'medium' ? 'warn' : '');
              const sLbl = f.severity === 'high' ? '高' : (f.severity === 'medium' ? '中' : '低');
              const isSent = Boolean(f?.sentAt);
              const sentTip = isSent ? `已于 ${new Date(f.sentAt).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })} 发给智能体修复` : '';
              const isSel = crCanBatch && crSelSet.has(i);
              return `
                <div class="sm-cr-card${isSel ? ' is-selected' : ''}${isSent ? ' is-sent' : ''}">
                  <div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap">
                    ${crCanBatch ? `<input type="checkbox" class="sm-cr-chk" data-sm-cr-toggle="${esc(t.id)}" data-sm-cr-idx="${i}"${isSel ? ' checked' : ''} aria-label="选择第 ${i + 1} 项复审问题" />` : ''}
                    <span class="sm-badge-pill ${sCls}">${sLbl}</span>
                    ${isSent ? `<span class="sm-badge-pill accent" title="${esc(sentTip)}">已发修复</span>` : ''}
                    <strong style="font-size:12px;color:var(--text-1)">${mdInline(f.title, t.id, { plain: true })}</strong>
                    ${f.file ? `<button type="button" class="sm-file-chip" data-open-diff="${esc(f.file)}" data-task-id="${esc(t.id)}" data-diff-line="${Number(f.line || 0)}">${esc(f.file)}${f.line ? `:${f.line}` : ''}</button>` : ''}
                    ${!isTerminal ? `<button type="button" class="btn sm-mini-btn${isSent ? ' is-resend' : ''}" style="margin-left:auto" data-sm-fix-finding="${esc(t.id)}" data-sm-finding-idx="${i}" title="${isSent ? esc(sentTip + '，点击可再次发送') : '发给智能体修复'}">${SM_ICONS.wrench}<span>${isSent ? '再次发送' : '发给智能体修复'}</span></button>` : ''}
                  </div>
                  ${f.detail ? `<div class="sm-md-compact md-prose" style="font-size:11.5px;color:var(--text-2);line-height:1.5">${mdBlock(f.detail, t.id)}</div>` : ''}
                  ${f.suggestion ? `<div class="sm-muted sm-md-compact md-prose"><strong>建议：</strong>${mdInline(f.suggestion, t.id)}</div>` : ''}
                </div>`;
            }).join('')}
          </div>` : `<div class="sm-muted">${crStatus === 'passed' ? '独立复审未发现明显缺陷或回归风险。' : '点击「独立复审」让独立视角自动扫描本次改动风险。'}</div>`}
      </div>`;

    const checklistHtml = checklist ? `
      <div style="display:flex;flex-direction:column;gap:5px;margin-top:4px">
        ${checklist.summary ? `<div class="sm-muted" style="color:var(--text-2)">${mdInline(checklist.summary, t.id, { plain: true })} <span class="sm-muted">(${esc(checklist.engine || '')})</span></div>` : ''}
        ${(checklist.items || []).map(it => {
          const stCls = it.status === 'verified' ? 'ok' : (it.status === 'partial' ? 'warn' : 'danger');
          const stTxt = it.status === 'verified' ? '已验证' : (it.status === 'partial' ? '部分覆盖' : '待核实');
          return `
            <div style="border:1px solid var(--line);border-radius:7px;padding:6px 8px;background:var(--surf-sub);display:flex;flex-direction:column;gap:4px">
              <div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap">
                <span class="sm-badge-pill ${stCls}">${stTxt}</span>
                <span style="font-size:12px;color:var(--text-1)">${mdInline(it.requirement, t.id, { plain: true })}</span>
              </div>
              ${it.evidence ? `<div class="sm-muted sm-md-compact md-prose">${mdBlock(it.evidence, t.id)}</div>` : ''}
              ${(it.files || []).length ? `<div style="display:flex;gap:5px;flex-wrap:wrap">${it.files.map(fp => `<button type="button" class="sm-file-chip" data-open-diff="${esc(fp)}" data-task-id="${esc(t.id)}">${esc(fp)}</button>`).join('')}</div>` : ''}
            </div>`;
        }).join('')}
      </div>` : '';

    const filesTsMs = S.filesRefreshedAt[t.id] || (files.length > 0 ? parseWbTimeMs(t.updatedAt) : 0);
    const filesTsHtml = fmtWbRefreshBadge(filesTsMs);
    const gitLiveHtml = (t.st === 'running' && hasWorkspace)
      ? `<span class="sm-wb-live-pill"><i class="s-dot run pulse"></i>实时同步</span>`
      : '';
    const gitSpinIco = SM_ICONS.refresh.replace('class="sm-ico"', 'class="sm-ico is-spin"');
    const diffAndRollbackHtml = `
      <div class="sm-wb-sec">
        <div class="sm-sec-hd">
          <div style="display:flex;align-items:center;gap:7px;flex-wrap:wrap;min-width:0">
            <span class="sm-sec-title">${SM_ICONS.diff}<span>验收对照 · 行级 Diff · 安全回滚</span></span>
            ${gitLiveHtml}
            ${filesTsHtml}
          </div>
          <div style="display:flex;gap:6px;flex-wrap:wrap">
            ${hasWorkspace ? `<button type="button" class="btn sm-mini-btn" data-sm-files-refresh="${esc(t.id)}"${filesLoading ? ' disabled' : ''}>${filesLoading ? `${gitSpinIco}<span>扫描中…</span>` : `${SM_ICONS.refresh}<span>刷新改动</span>`}</button>` : ''}
            <button type="button" class="btn sm-mini-btn${clLoading ? ' is-loading' : ''}" data-sm-gen-checklist="${esc(t.id)}"${clLoading ? ' disabled' : ''}>${clLoading ? '<span class="btn-spin is-sm" aria-hidden="true"></span><span>生成中…</span>' : '生成验收对照清单'}</button>
            ${(!isTerminal && (files.length > 0 || t.baseline)) ? `<button type="button" class="btn sm-mini-btn" style="color:var(--warn);border-color:rgba(var(--warn-rgb,229,170,66),.4)" data-sm-open-rollback="${esc(t.id)}">${SM_ICONS.undo}<span>安全回滚智能体改动</span></button>` : ''}
          </div>
        </div>
        ${filesLoading ? `<div class="sm-wb-load-bar" aria-label="正在扫描本地 Git 改动"></div>` : ''}
        ${files.length >= 10 ? `<input type="search" id="smWbFileFilter" class="native-input" style="height:26px;font-size:11.5px;max-width:300px" placeholder="筛选改动文件（共 ${files.length} 个）…" />` : ''}
        ${files.length ? `
          <div class="sm-wb-files-wrap" data-sm-wb-files-list="${esc(t.id)}">
            ${files.map(f => {
              const addRaw = String(f.add || '').trim();
              const delRaw = String(f.del || '').trim();
              const isNew = /^\+?new$/i.test(addRaw);
              const addHtml = isNew
                ? `<span class="sm-file-new">NEW</span>`
                : (addRaw && addRaw !== '+0' && addRaw !== '0' ? `<span style="color:var(--ok)">${esc(addRaw)}</span>` : '');
              const delHtml = (delRaw && delRaw !== '-0' && delRaw !== '0')
                ? `<span style="color:var(--danger)">${esc(delRaw)}</span>`
                : '';
              return `<button type="button" class="sm-file-chip" data-open-diff="${esc(f.name)}" data-task-id="${esc(t.id)}" title="点击查看行级 Diff${isTerminal ? '（只读）' : '并批注打回'}"><span>${esc(f.name)}</span>${addHtml}${delHtml}<span class="sm-file-arrow" aria-hidden="true">↗</span></button>`;
            }).join('')}
          </div>` : (filesLoading ? `
          <div class="sm-wb-skel-row">
            <span class="sm-wb-skel" style="width:240px"></span>
            <span class="sm-wb-skel" style="width:190px"></span>
            <span class="sm-wb-skel" style="width:210px"></span>
          </div>
          <div class="sm-muted">正在扫描本地 Git 仓库、提交记录与改动文件…</div>` : `<div class="sm-muted">当前尚未检测到代码文件改动</div>`)}
        ${checklistHtml}
      </div>`;

    const pipeShortLbl = { running: '运行中', success: '通过 ✓', fail: '失败 ✕', canceled: '已取消' }[devOps?.pipelineStatus] || devOps?.pipelineStatus;
    const bodyHtml = `${canGit ? crossReviewHtml + diffAndRollbackHtml : ''}${devopsHtml}`;
    return {
      canGit,
      canDevops,
      hasYunxiaoCfg,
      hasWorkspace,
      showDevops,
      files,
      devOps,
      findings,
      crStatus,
      crBadge,
      devopsLoading,
      filesLoading,
      pipeShortLbl,
      bodyHtml,
    };
  }

  // Plan A: Zero permanent vertical footprint — expose a crisp trigger button for .review-dock-acts / .session-bar,
  // opening the spacious centered #reviewWorkbenchModal on demand (consistent with 「成果速览」)!
  function renderReviewWorkbenchTrigger(t) {
    const m = buildReviewWorkbenchModel(t);
    if (!m) return '';
    const pendingFindingsCnt = m.findings.filter(f => !f?.sentAt).length;
    let toneCls = '';
    if (m.showDevops && m.devOps?.pipelineStatus === 'fail') toneCls = ' is-danger';
    else if (pendingFindingsCnt > 0 || (m.crStatus === 'issues' && m.findings.length === 0)) toneCls = ' is-warn';
    else if (m.crStatus === 'passed') toneCls = ' is-ok';
    const metaParts = [];
    if (m.canGit && m.files.length) metaParts.push(`${m.files.length}`);
    if (pendingFindingsCnt > 0) metaParts.push(`${pendingFindingsCnt} 风险`);
    else if (m.findings.length > 0) metaParts.push('已发修复');
    else if (m.crStatus === 'passed') metaParts.push('复审 ✓');
    else if (m.showDevops && m.devOps?.pipelineStatus === 'fail') metaParts.push('流水线 ✕');
    const suffix = metaParts.length ? ` · ${metaParts.join(' · ')}` : '';
    const wbTitle = m.showDevops
      ? '打开宽屏交付验收工作台（行级 Diff / 独立双视角复审 / 验收对照 / 安全回滚 / 云效流水线）'
      : '打开宽屏交付验收工作台（行级 Diff / 独立双视角复审 / 验收对照 / 安全回滚）';
    const wbIco = '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z"/><polyline points="14 2 14 8 20 8"/><path d="m9 15 2 2 4-4"/></svg>';
    return `<button type="button" class="btn sm-wb-trigger-btn${toneCls}" data-sm-open-wb="${esc(t.id)}" title="${wbTitle}">${wbIco}<span>验收工作台${esc(suffix)}</span></button>`;
  }

  function renderReviewWorkbenchModalContent(t) {
    const modal = $('#reviewWorkbenchModal');
    if (!modal || !t) return false;
    const m = buildReviewWorkbenchModel(t);
    if (!m) return false;

    const prevBody = modal.querySelector('.sm-wb-modal-body');
    const prevScroll = prevBody ? prevBody.scrollTop : 0;
    const prevFilterEl = modal.querySelector('#smWbFileFilter');
    const prevFilterVal = prevFilterEl ? prevFilterEl.value : '';
    const wasFilterFocused = Boolean(prevFilterEl && document.activeElement === prevFilterEl);

    const box = ensureModalBox(modal, '');
    const wbSig = [
      t.id, t.title, t.branchName || '', m.canGit ? '1' : '0', m.crBadge || '',
      m.files.length, m.devOps?.pipelineStatus || '', m.pipeShortLbl || '', m.bodyHtml.length, m.bodyHtml,
    ].join('|');
    if (box.dataset.smWbTask === String(t.id || '') && box.dataset.smWbSig === wbSig && modal.querySelector('.sm-wb-modal-body')) {
      return true;
    }
    box.setAttribute('role', 'document');
    box.dataset.smWbTask = String(t.id || '');
    box.dataset.smWbSig = wbSig;
    box.innerHTML = `
        <div class="modal-hd">
          <div style="display:flex;align-items:center;gap:8px;min-width:0;flex:1;flex-wrap:wrap">
            <strong class="sm-modal-title" style="font-size:14px;flex-shrink:0">${SM_ICONS.checklist}<span>交付验收工作台</span></strong>
            <span style="font-size:12px;color:var(--text-3);overflow:hidden;text-overflow:ellipsis;white-space:nowrap;max-width:340px" title="${esc(t.title)}">${esc(t.title)}</span>
            ${m.canGit ? m.crBadge : ''}
            ${m.canGit && m.files.length ? `<span class="sm-badge-pill">${SM_ICONS.edit}${m.files.length} 文件</span>` : ''}
            ${!m.showDevops && t.branchName ? `<span class="sm-badge-pill">分支：${esc(t.branchName)}</span>` : ''}
            ${m.showDevops && m.devOps?.pipelineStatus && m.devOps.pipelineStatus !== 'none' ? `<span class="sm-badge-pill ${m.devOps.pipelineStatus === 'fail' ? 'danger' : (m.devOps.pipelineStatus === 'success' ? 'ok' : 'accent')}">流水线：${esc(m.pipeShortLbl)}</span>` : ''}
          </div>
          <button type="button" class="icon-btn" data-sm-close-wb="1" title="关闭 (Esc)" aria-label="关闭">${SM_ICONS.close}</button>
        </div>
        <div class="sm-wb-modal-body">${m.bodyHtml}</div>
        <div class="modal-ft" style="justify-content:flex-end">
          <div style="display:flex;gap:7px;align-items:center;flex-shrink:0">
            ${t.st === 'review' ? `<button type="button" class="btn" data-sm-close-wb="1" data-toggle-review-drawer="${esc(t.id)}">打回返工</button>` : ''}
            ${t.st === 'review' ? `<button type="button" class="btn primary is-cta-ok" data-sm-close-wb="1" data-open-close-task="${esc(t.id)}">✓ 验收完成</button>` : ''}
            <button type="button" class="btn" data-sm-close-wb="1">关闭</button>
          </div>
        </div>`;

    C()?.syncModalGeometry?.(modal);
    const nextBody = modal.querySelector('.sm-wb-modal-body');
    if (nextBody) C()?.hydrateInlineImages?.(nextBody);
    if (nextBody && prevScroll > 0) nextBody.scrollTop = prevScroll;
    if (prevFilterVal) {
      const nextFilterEl = modal.querySelector('#smWbFileFilter');
      if (nextFilterEl) {
        nextFilterEl.value = prevFilterVal;
        nextFilterEl.dispatchEvent(new Event('input', { bubbles: true }));
        if (wasFilterFocused) nextFilterEl.focus();
      }
    }
    return true;
  }

  function openReviewWorkbenchModal(tid) {
    const t = getTaskById(tid);
    const modal = $('#reviewWorkbenchModal');
    if (!t || !modal) return;
    S.wbModalTaskId = t.id;
    if (!renderReviewWorkbenchModalContent(t)) {
      toast('当前任务暂无可验收的代码改动');
      return;
    }
    openModal(modal);

    // Smart first-open auto-load (subsequent opens render instantly from cache with 0 redundant calls!):
    // 1) Local Git scan triggers ONLY if files are empty AND never scanned yet for this task.
    // 2) Yunxiao DevOps probe triggers ONLY if Yunxiao is configured AND (no devOps yet & never scanned, OR previous probe errored).
    const m = buildReviewWorkbenchModel(t);
    if (!m) return;
    const hasDevopsErr = Boolean(m.showDevops && m.hasYunxiaoCfg && m.devOps?.error);
    const needsGitProbe = m.canGit && m.hasWorkspace && !m.filesLoading && m.files.length === 0 && !S.filesRefreshedAt[t.id];
    const needsDevopsProbe = m.showDevops && m.hasYunxiaoCfg && !m.devopsLoading && (hasDevopsErr || (!m.devOps && !S.devopsRefreshedAt[t.id]));
    if (needsGitProbe) setTimeout(() => probeWorkbenchGitFiles(t.id, { forceRefresh: false, silent: true }), 20);
    if (needsDevopsProbe) setTimeout(() => probeWorkbenchDevOps(t.id, { forceRefresh: hasDevopsErr, silent: true }), 45);
    syncWorkbenchLiveTicker();
  }

  function refreshReviewWorkbenchModal() {
    const modal = $('#reviewWorkbenchModal');
    if (!modal || !modal.classList.contains('open') || !S.wbModalTaskId) {
      stopWorkbenchLiveTicker();
      return;
    }
    const t = getTaskById(S.wbModalTaskId);
    if (!t || !renderReviewWorkbenchModalContent(t)) {
      closeModal(modal);
      S.wbModalTaskId = '';
      stopWorkbenchLiveTicker();
      return;
    }
    syncWorkbenchLiveTicker();
  }

  function renderReviewWorkbench() {
    return '';
  }

  /* ========================================================================
     #12 Inline Diff Viewer & Line-Level Review Feedback Modal
     ======================================================================== */

  function parseUnifiedDiff(diffText) {
    const lines = String(diffText || '').split(/\r?\n/);
    const rows = [];
    let oldLn = 0;
    let newLn = 0;
    let inHunk = false;
    const isMetaLine = (s) =>
      s.startsWith('+++') || s.startsWith('---') || s.startsWith('diff --git') ||
      s.startsWith('index ') || s.startsWith('new file mode ') || s.startsWith('deleted file mode ') ||
      s.startsWith('old mode ') || s.startsWith('new mode ') || s.startsWith('rename from ') ||
      s.startsWith('rename to ') || s.startsWith('copy from ') || s.startsWith('copy to ') ||
      s.startsWith('similarity index ') || s.startsWith('dissimilarity index ') ||
      s.startsWith('Binary files ') || s.startsWith('\\ No newline at end of file');
    for (let i = 0; i < lines.length; i++) {
      const line = lines[i];
      if (i === lines.length - 1 && line === '') continue;
      if (line.startsWith('@@')) {
        const m = /@@\s+-(\d+)(?:,\d+)?\s+\+(\d+)(?:,\d+)?\s+@@/.exec(line);
        if (m) {
          oldLn = Number(m[1]);
          newLn = Number(m[2]);
          inHunk = true;
        }
        rows.push({ kind: 'hunk', oldLn: '', newLn: '', text: line, commentLine: 0 });
      } else if (isMetaLine(line) || !inHunk) {
        if (line.startsWith('diff --git')) inHunk = false;
        rows.push({ kind: 'meta', oldLn: '', newLn: '', text: line, commentLine: 0 });
      } else if (line.startsWith('+')) {
        rows.push({ kind: 'add', oldLn: '', newLn, text: line, commentLine: newLn });
        newLn++;
      } else if (line.startsWith('-')) {
        rows.push({ kind: 'del', oldLn, newLn: '', text: line, commentLine: oldLn });
        oldLn++;
      } else {
        rows.push({ kind: 'ctx', oldLn: oldLn || '', newLn: newLn || '', text: line, commentLine: newLn || oldLn });
        if (oldLn) oldLn++;
        if (newLn) newLn++;
      }
    }
    return rows;
  }

  function buildInlineDiffCommentRowHTML(row) {
    return `
      <tr class="sm-diff-comment-row">
        <td colspan="3">
          <div style="display:flex;flex-direction:column;gap:6px">
            <div class="sm-muted">对 <strong style="color:var(--text-1)">${esc(S.diffFilePath)}:${row.commentLine}</strong> 添加行级批注并打回修改（Ctrl+Enter 发送）：</div>
            <textarea id="smDiffLineComment" class="native-ta" style="min-height:60px" placeholder="说明此处逻辑问题或期望改动…"></textarea>
            <div style="display:flex;gap:6px;justify-content:flex-end">
              <button type="button" class="btn sm-mini-btn" data-sm-diff-row="-1">取消</button>
              <button type="button" class="btn primary sm-mini-btn" data-sm-diff-send="${row.commentLine}">打回修改</button>
            </div>
          </div>
        </td>
      </tr>`;
  }

  function renderInlineDiffModal(preserveScroll = false) {
    const modal = $('#inlineDiffModal');
    const box = ensureModalBox(modal, 'sm-diff-modal-box');
    if (!box) return;

    const t = getTaskById(S.diffTaskId);
    const isReadOnlyTask = Boolean(t && (t.st === 'done' || t.st === 'archived' || t.st === 'cancelled'));
    const files = t?.files || [];
    const d = S.diffData;
    const diffMountKey = `${S.diffTaskId || ''}::${S.diffFilePath || ''}::${isReadOnlyTask ? 1 : 0}::${d?.diff ? d.diff.length : 0}`;

    // O(1) surgical inline comment toggle: when the same diff table is already mounted,
    // only remove/insert <tr class="sm-diff-comment-row"> instead of rebuilding 2,000 rows!
    if (preserveScroll && !S.diffLoading && !S.diffError && d?.diff && !d?.isBinary) {
      const mountedTbl = box.querySelector('table.sm-diff-tbl');
      if (mountedTbl && mountedTbl.dataset.smDiffKey === diffMountKey) {
        mountedTbl.querySelectorAll('tr.sm-diff-comment-row').forEach(el => el.remove());
        if (!isReadOnlyTask && S.diffOpenRowIdx >= 0 && Array.isArray(S.diffParsedRows) && S.diffParsedRows[S.diffOpenRowIdx]) {
          const row = S.diffParsedRows[S.diffOpenRowIdx];
          if (row.commentLine > 0) {
            const anchorTr = mountedTbl.querySelector(`tr[data-sm-diff-tr="${S.diffOpenRowIdx}"]`);
            if (anchorTr) {
              anchorTr.insertAdjacentHTML('afterend', buildInlineDiffCommentRowHTML(row));
            }
          }
        }
        return;
      }
    }

    const prevWrap = preserveScroll ? box.querySelector('.sm-diff-wrap') : null;
    const prevScrollTop = prevWrap ? prevWrap.scrollTop : 0;
    const prevScrollLeft = prevWrap ? prevWrap.scrollLeft : 0;
    const hasCurrentInFiles = files.some(f => f.name === S.diffFilePath);
    const fileIdx = files.findIndex(f => f.name === S.diffFilePath);

    let bodyHtml = '';
    if (S.diffLoading) {
      bodyHtml = `<div class="sm-empty">正在加载文件 Diff…</div>`;
    } else if (S.diffError) {
      bodyHtml = `<div class="sm-empty" style="color:var(--danger)">加载失败：${esc(S.diffError)}</div>`;
    } else if (d?.isBinary) {
      bodyHtml = `<div class="sm-empty">该文件为二进制文件，暂不支持行级文本 Diff。</div>`;
    } else if (!d?.diff) {
      bodyHtml = `<div class="sm-empty">该文件当前无差异内容。</div>`;
    } else {
      if (S.diffParsedText !== d.diff) {
        S.diffParsedText = d.diff;
        S.diffParsedRows = parseUnifiedDiff(d.diff);
      }
      const rows = S.diffParsedRows;
      const hl = C()?.createCodeHighlighter?.(S.diffFilePath) || null;
      const renderDiffCell = (r) => {
        if (r.kind === 'hunk' || r.kind === 'meta') {
          hl?.reset();
          return esc(r.text);
        }
        const rawText = String(r.text || '');
        if ((r.kind === 'add' && rawText.startsWith('+')) || (r.kind === 'del' && rawText.startsWith('-'))) {
          const sign = rawText[0];
          const body = rawText.slice(1);
          return `<span class="sm-diff-sign">${esc(sign)}</span>${hl ? hl.line(body) : esc(body)}`;
        }
        if (r.kind === 'ctx' && rawText.startsWith(' ')) {
          const body = rawText.slice(1);
          return `<span class="sm-diff-sign"> </span>${hl ? hl.line(body) : esc(body)}`;
        }
        return hl ? hl.line(rawText) : esc(rawText);
      };
      let targetMatched = false;
      bodyHtml = `
        <div class="sm-diff-wrap">
          <table class="sm-diff-tbl" data-sm-diff-key="${esc(diffMountKey)}">
            <tbody>
              ${rows.map((r, rowIdx) => {
                const clickable = !isReadOnlyTask && r.commentLine > 0;
                const isCommentOpen = clickable && S.diffOpenRowIdx === rowIdx;
                let isTarget = false;
                if (!targetMatched && S.diffTargetLine > 0 && (r.newLn === S.diffTargetLine || (r.kind === 'del' && r.oldLn === S.diffTargetLine))) {
                  isTarget = true;
                  targetMatched = true;
                }
                const rowHtml = `
                  <tr class="sm-diff-row is-${r.kind}${isTarget ? ' is-target-line' : ''}" data-sm-diff-tr="${rowIdx}"${isTarget ? ' data-sm-diff-target="1"' : ''}>
                    <td class="sm-diff-ln"${clickable ? ` data-sm-diff-row="${rowIdx}" title="点击对该行添加批注并打回智能体"` : ''}>${r.oldLn || ''}</td>
                    <td class="sm-diff-ln"${clickable ? ` data-sm-diff-row="${rowIdx}" title="点击对该行添加批注并打回智能体"` : ''}>${r.newLn || ''}</td>
                    <td>${renderDiffCell(r)}</td>
                  </tr>`;
                if (!isCommentOpen) return rowHtml;
                return rowHtml + buildInlineDiffCommentRowHTML(r);
              }).join('')}
            </tbody>
          </table>
        </div>`;
    }

    const navBtnsHtml = files.length > 1 ? `
      <div style="display:inline-flex;align-items:center;gap:3px">
        <button type="button" class="btn sm-mini-btn" data-sm-diff-nav="-1"${fileIdx <= 0 ? ' disabled' : ''} title="上一个文件 ( [ 或 Alt+← )">‹</button>
        <span class="sm-muted" style="font-size:11px;min-width:28px;text-align:center">${fileIdx >= 0 ? `${fileIdx + 1}/${files.length}` : `-/${files.length}`}</span>
        <button type="button" class="btn sm-mini-btn" data-sm-diff-nav="1"${fileIdx < 0 || fileIdx >= files.length - 1 ? ' disabled' : ''} title="下一个文件 ( ] 或 Alt+→ )">›</button>
      </div>` : '';

    box.innerHTML = `
      <div class="modal-hd">
        <div style="display:flex;align-items:center;gap:8px;flex:1;min-width:0;flex-wrap:wrap">
          <strong class="sm-modal-title" style="font-size:13px">${SM_ICONS.diff}<span>行级 Diff 审阅</span></strong>
          ${(files.length > 1 || (files.length === 1 && !hasCurrentInFiles)) ? `
            <select id="smDiffFileSel" class="native-sel" style="height:26px;font-size:11.5px;max-width:340px">
              ${!hasCurrentInFiles && S.diffFilePath ? `<option value="${esc(S.diffFilePath)}" selected>${esc(S.diffFilePath)}</option>` : ''}
              ${files.map(f => `<option value="${esc(f.name)}"${f.name === S.diffFilePath ? ' selected' : ''}>${esc(f.name)} (${esc(f.add || '+0')}/${esc(f.del || '-0')})</option>`).join('')}
            </select>` : `<code style="font-size:12px;color:var(--text-1)">${esc(S.diffFilePath)}</code>`}
          ${navBtnsHtml}
          ${d ? `${Number(d.additions || 0) > 0 ? `<span class="sm-badge-pill ok">+${Number(d.additions)}</span>` : ''}${Number(d.deletions || 0) > 0 ? `<span class="sm-badge-pill danger">-${Number(d.deletions)}</span>` : ''}` : ''}
          ${d?.isNew ? `<span class="sm-badge-pill accent">新建文件</span>` : ''}
          ${d?.truncated ? `<span class="sm-badge-pill warn">已截断大文件</span>` : ''}
        </div>
        <div style="display:flex;align-items:center;gap:6px">
          ${d?.diff && !d?.isBinary ? `<button type="button" class="btn sm-mini-btn" data-sm-diff-copy="1">复制 Diff</button>` : ''}
          <button type="button" class="icon-btn" data-sm-close-modal="inlineDiffModal" aria-label="关闭">${SM_ICONS.close}</button>
        </div>
      </div>
      <div class="modal-body" style="display:flex;flex-direction:column;gap:8px;min-height:0;overflow:hidden">${bodyHtml}</div>
      <div class="modal-ft">
        <span class="sm-muted">${isReadOnlyTask ? '该任务已完结，当前为只读 Diff 审阅模式' : '点击行号批注 · [ / ] 切文件'}</span>
        <button type="button" class="btn" data-sm-close-modal="inlineDiffModal">关闭</button>
      </div>`;

    const nextWrap = box.querySelector('.sm-diff-wrap');
    if (nextWrap) {
      if (preserveScroll) {
        nextWrap.scrollTop = prevScrollTop;
        nextWrap.scrollLeft = prevScrollLeft;
      } else if (S.diffTargetLine > 0) {
        const targetRow = nextWrap.querySelector('[data-sm-diff-target="1"]');
        if (targetRow) {
          requestAnimationFrame(() => targetRow.scrollIntoView({ block: 'center' }));
        }
      }
    }
  }

  async function openInlineDiffModal(taskId, filePath, targetLine = 0) {
    if (!taskId || !filePath) return;
    S.diffTaskId = taskId;
    S.diffFilePath = filePath;
    S.diffData = null;
    S.diffError = '';
    S.diffOpenRowIdx = -1;
    S.diffTargetLine = Number(targetLine) || 0;
    S.diffParsedText = '';
    S.diffParsedRows = [];
    S.diffLoading = true;
    const seq = ++S.diffSeq;
    renderInlineDiffModal(false);
    openModal($('#inlineDiffModal'));
    try {
      const res = await callBackend('getTaskFileDiff', { taskId, filePath });
      if (S.diffSeq !== seq) return;
      S.diffData = res;
    } catch (err) {
      if (S.diffSeq !== seq) return;
      S.diffError = errMsg(err);
    } finally {
      if (S.diffSeq === seq) {
        S.diffLoading = false;
        renderInlineDiffModal(false);
      }
    }
  }

  /* ========================================================================
     #14 Safe Agent-Only Rollback Modal
     ======================================================================== */

  function renderRollbackModal() {
    const modal = $('#rollbackModal');
    const box = ensureModalBox(modal, 'sm-rollback-modal-box');
    if (!box) return;
    if (!box.classList.contains('is-modal-positioned')) {
      box.style.width = 'min(640px, 92vw)';
      box.style.maxHeight = '84vh';
    }
    const d = S.rollbackData;
    const toRevert = d?.toRevert || [];
    const toDelete = d?.toDelete || [];
    const protectedFiles = d?.protectedUserFiles || [];
    const hasActionable = toRevert.length > 0 || toDelete.length > 0;

    let bodyHtml = '';
    if (S.rollbackLoading) {
      bodyHtml = `<div class="sm-empty">正在比对任务基线快照与当前工作区差异…</div>`;
    } else if (S.rollbackError) {
      bodyHtml = `<div class="sm-empty" style="color:var(--danger)">预演失败：${esc(S.rollbackError)}</div>`;
    } else if (d) {
      bodyHtml = `
        <div class="sm-card">
          <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap">
            ${d.baselineBranch ? `<span class="sm-badge-pill accent">基线分支：${esc(d.baselineBranch)}</span>` : ''}
            ${d.baselineCommit ? `<span class="sm-badge-pill">Commit：${esc(d.baselineCommit.slice(0, 10))}</span>` : ''}
          </div>
          <div class="sm-muted" style="color:var(--text-2)">${mdInline(d.summary || '仅回滚智能体在基线后产生的改动，绝不触碰你原有的未提交修改。', '', { plain: true })}</div>
        </div>
        <div class="sm-card">
          <div class="sm-sec-title" style="color:var(--warn)">${SM_ICONS.undo}<span>将被还原的智能体改动（${toRevert.length}）</span></div>
          ${toRevert.length ? `<div style="display:flex;flex-direction:column;gap:3px;font-family:var(--font-mono);font-size:11.5px;color:var(--text-2)">${toRevert.map(f => `<div>• ${esc(f)}</div>`).join('')}</div>` : '<div class="sm-muted">无</div>'}
        </div>
        <div class="sm-card">
          <div class="sm-sec-title" style="color:var(--danger)">${SM_ICONS.clean}<span>将被删除的新建文件（${toDelete.length}）</span></div>
          ${toDelete.length ? `<div style="display:flex;flex-direction:column;gap:3px;font-family:var(--font-mono);font-size:11.5px;color:var(--text-2)">${toDelete.map(f => `<div>• ${esc(f)}</div>`).join('')}</div>` : '<div class="sm-muted">无</div>'}
        </div>
        <div class="sm-card" style="border-color:rgba(var(--ok-rgb,79,208,139),.35);background:rgba(var(--ok-rgb,79,208,139),.06)">
          <div class="sm-sec-title" style="color:var(--ok)">${SM_ICONS.shield}<span>受保护的用户原有修改（绝不触碰 · ${protectedFiles.length}）</span></div>
          ${protectedFiles.length ? `<div style="display:flex;flex-direction:column;gap:3px;font-family:var(--font-mono);font-size:11.5px;color:var(--text-1)">${protectedFiles.map(f => `<div>✓ ${esc(f)}</div>`).join('')}</div>` : '<div class="sm-muted">当前无重叠的用户未提交修改</div>'}
        </div>`;
    }

    box.innerHTML = `
      <div class="modal-hd">
        <strong class="sm-modal-title" style="font-size:13.5px">${SM_ICONS.undo}<span>安全回滚智能体改动</span></strong>
        <button type="button" class="icon-btn" data-sm-close-modal="rollbackModal" aria-label="关闭">${SM_ICONS.close}</button>
      </div>
      <div class="modal-body" style="overflow-y:auto;display:flex;flex-direction:column;gap:9px">${bodyHtml}</div>
      <div class="modal-ft">
        <span class="sm-muted">${hasActionable ? '确认后仅撤销智能体改动，用户原有修改严格保留' : '没有可回滚的智能体改动'}</span>
        <div style="display:flex;gap:7px">
          <button type="button" class="btn" data-sm-close-modal="rollbackModal">取消</button>
          <button type="button" class="btn danger" id="smConfirmRollbackBtn" data-sm-confirm-rollback="${esc(S.rollbackTaskId)}"${S.rollbackLoading || !hasActionable ? ' disabled' : ''}>确认仅回滚智能体改动</button>
        </div>
      </div>`;
  }

  async function openRollbackModal(taskId) {
    if (!taskId) return;
    S.rollbackTaskId = taskId;
    S.rollbackData = null;
    S.rollbackError = '';
    S.rollbackLoading = true;
    const seq = ++S.rollbackSeq;
    renderRollbackModal();
    openModal($('#rollbackModal'));
    try {
      const preview = await callBackend('previewAgentRollback', { taskId });
      if (S.rollbackSeq !== seq) return;
      S.rollbackData = preview;
    } catch (err) {
      if (S.rollbackSeq !== seq) return;
      S.rollbackError = errMsg(err);
    } finally {
      if (S.rollbackSeq === seq) {
        S.rollbackLoading = false;
        renderRollbackModal();
      }
    }
  }

  /* ========================================================================
     #7 Batch Close Modal
     ======================================================================== */

  function renderBatchCloseModal() {
    const modal = $('#batchCloseModal');
    const box = ensureModalBox(modal, 'sm-bc-modal-box');
    if (!box) return;
    if (!box.classList.contains('is-modal-positioned')) {
      box.style.width = 'min(820px, 92vw)';
      box.style.maxHeight = '86vh';
    }

    const ids = S.batchCloseOrder.filter(id => Boolean(getTaskById(id)));
    const selectedIds = ids.filter(id => S.batchCloseRows[id]?.checked);

    const allTasks = getTasks();
    const pendingRelSet = new Set(allTasks.filter(x => x.release?.stage === 'pending_prod').map(x => x.id));
    const linkedPendingCountOf = (t) => {
      if (t?.release?.deployMode !== 'deploy' || !Array.isArray(t.release?.sourceTaskIds)) return 0;
      return t.release.sourceTaskIds.filter(sid => pendingRelSet.has(sid)).length;
    };

    const rowsHtml = ids.length ? ids.map(id => {
      const t = getTaskById(id);
      const r = S.batchCloseRows[id];
      const remoteOk = hasRemoteCloseSupport(t);
      const linkedPendingCnt = linkedPendingCountOf(t);
      return `
        <div class="sm-bc-row" data-sm-bc-row="${esc(id)}">
          <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap">
            <input type="checkbox" data-sm-bc-check="${esc(id)}"${r.checked ? ' checked' : ''} />
            <strong style="font-size:12.5px;color:var(--text-1);flex:1;min-width:140px">${esc(t.title)}</strong>
            <span class="sm-badge-pill">${esc(t.srcLbl || '本地')}</span>
            ${linkedPendingCnt > 0 ? `<span class="sm-badge-pill warn" title="此发版任务关联 ${linkedPendingCnt} 项待发生产清单，建议单独验收以一并勾选标记已发生产">关联 ${linkedPendingCnt} 项待发生产 · 建议单独验收</span>` : ''}
            ${getTaskFileCount(t) ? `<span class="sm-badge-pill">${SM_ICONS.edit}${getTaskFileCount(t)} 文件</span>` : ''}
            <button type="button" class="btn sm-mini-btn" data-sm-bc-ai="${esc(id)}"${r.loadingAi ? ' disabled' : ''}>${r.loadingAi ? '生成中…' : '✦ AI 生成评论'}</button>
            <label style="display:inline-flex;align-items:center;gap:4px;font-size:11.5px;color:${remoteOk ? 'var(--text-2)' : 'var(--text-3)'};cursor:${remoteOk ? 'pointer' : 'not-allowed'}">
              <input type="checkbox" data-sm-bc-sync="${esc(id)}"${remoteOk && r.syncRemote ? ' checked' : ''}${remoteOk ? '' : ' disabled'} />
              <span>同步远端</span>
            </label>
          </div>
          <div style="border:1px solid var(--line-hi);border-radius:7px;background:var(--surf-input);padding:7px 10px">
            <textarea class="native-ta" rows="4" style="display:block;width:100%;height:76px;min-height:76px;padding:0;border:none;border-radius:0;background:transparent;box-shadow:none;font-size:12px;line-height:19px;box-sizing:border-box;resize:vertical" data-sm-bc-note="${esc(id)}" placeholder="输入完结备注或点击「AI 生成评论」…">${esc(r.note || '')}</textarea>
          </div>
          ${r.error ? `<div class="sm-bc-row-err" style="font-size:11.5px;color:var(--danger);line-height:1.45;padding:4px 8px;border-radius:6px;background:rgba(var(--danger-rgb,255,156,165),0.10);border:1px solid rgba(var(--danger-rgb,255,156,165),0.28)">完结失败：${esc(r.error)}</div>` : ''}
        </div>`;
    }).join('') : `<div class="sm-empty">当前没有处于「待验收」状态的任务。</div>`;

    box.innerHTML = `
      <div class="modal-hd">
        <div style="display:flex;align-items:center;gap:8px">
          <strong style="font-size:13.5px">✓ 批量验收与完结</strong>
          <span class="sm-badge-pill accent">已选 ${selectedIds.length} / ${ids.length}</span>
        </div>
        <div style="display:flex;gap:6px;align-items:center">
          <button type="button" class="btn sm-mini-btn" data-sm-bc-toggle-all="1"${!ids.length ? ' disabled' : ''}>${selectedIds.length === ids.length && ids.length ? '取消全选' : '全选'}</button>
          <button type="button" class="btn sm-mini-btn" data-sm-bc-ai-all="1"${!selectedIds.length ? ' disabled' : ''}>✦ 批量生成评论</button>
          <button type="button" class="icon-btn" data-sm-close-modal="batchCloseModal" aria-label="关闭">${SM_ICONS.close}</button>
        </div>
      </div>
      <div class="modal-body" style="overflow-y:auto;display:flex;flex-direction:column;gap:8px">${rowsHtml}</div>
      <div class="modal-ft" style="justify-content:flex-end">
        <div style="display:flex;gap:7px">
          <button type="button" class="btn" data-sm-close-modal="batchCloseModal">取消</button>
          <button type="button" class="btn primary" id="smBcSubmitBtn" data-sm-bc-submit="1"${!selectedIds.length ? ' disabled' : ''}>批量完结所选 (${selectedIds.length})</button>
        </div>
      </div>`;
  }

  function openBatchCloseModal(presetTaskIds) {
    const presetSet = new Set(Array.isArray(presetTaskIds) ? presetTaskIds : []);
    const allTasks = getTasks();
    const pendingRelSet = new Set(allTasks.filter(x => x.release?.stage === 'pending_prod').map(x => x.id));
    const reviewTasks = allTasks.filter(t => t.st === 'review' || (presetSet.has(t.id) && t.st !== 'archived'));
    S.batchCloseRows = Object.create(null);
    S.batchCloseOrder = reviewTasks.map(t => t.id);
    for (const t of reviewTasks) {
      const hasLinkedPending = t?.release?.deployMode === 'deploy' && Array.isArray(t.release?.sourceTaskIds) && t.release.sourceTaskIds.some(sid => pendingRelSet.has(sid));
      S.batchCloseRows[t.id] = {
        checked: presetSet.size ? presetSet.has(t.id) : !hasLinkedPending,
        note: String(t.wb || t.summary || '').split(/\r?\n/).map(ln => mdPlain(ln).trim()).filter(Boolean).join('\n').slice(0, 360),
        syncRemote: hasRemoteCloseSupport(t),
        loadingAi: false,
      };
    }
    renderBatchCloseModal();
    openModal($('#batchCloseModal'));
  }

  async function generateBatchCloseNoteFor(taskId) {
    const r = S.batchCloseRows[taskId];
    if (!r || r.loadingAi) return;
    r.loadingAi = true;
    renderBatchCloseModal();
    try {
      const res = await callBackend('generateCloseComment', {
        taskId,
        draft: r.note || '',
        style: 'concise',
      });
      if (S.batchCloseRows[taskId]) {
        const text = String(res?.comment || '').trim();
        if (text) S.batchCloseRows[taskId].note = text;
      }
    } catch (err) {
      toast('生成评论失败：' + errMsg(err), 'warn');
    } finally {
      if (S.batchCloseRows[taskId]) {
        S.batchCloseRows[taskId].loadingAi = false;
        renderBatchCloseModal();
      }
    }
  }

  /* ========================================================================
     #4 + #19 Dashboard Quality & Anti-Rework Radar + Lessons
     ======================================================================== */

  function renderQualityRadarInner() {
    const d = S.radarData;
    const headerHtml = `
      <div class="sm-sec-hd">
        <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap">
          <strong class="sm-modal-title" style="font-size:13.5px">${SM_ICONS.radar}<span>质量与防返工雷达</span></strong>
          <div style="display:inline-flex;gap:4px">
            ${[7, 30, 90].map(days => `<button type="button" class="chip-toggle${S.radarDays === days ? ' active' : ''}" data-sm-radar-days="${days}">近 ${days} 天</button>`).join('')}
          </div>
        </div>
        <div style="display:flex;gap:6px;flex-wrap:wrap">
          <button type="button" class="btn sm-mini-btn" data-sm-radar-refresh="1"${S.radarLoading ? ' disabled' : ''}>${S.radarLoading ? '刷新中…' : `${SM_ICONS.refresh}<span>刷新</span>`}</button>
          <button type="button" class="btn sm-mini-btn" data-sm-open-wt-clean="1">${SM_ICONS.clean}<span>工作区大扫除</span></button>
        </div>
      </div>`;

    if (S.radarLoading && !d) {
      return `${headerHtml}<div class="sm-card"><div class="sm-empty">正在聚合交付质量、返工样本与避坑规范…</div></div>`;
    }
    if (S.radarError && !d) {
      return `${headerHtml}<div class="sm-card"><div class="sm-empty" style="color:var(--danger)">加载失败：${esc(S.radarError)}</div></div>`;
    }
    if (!d) {
      return `${headerHtml}<div class="sm-card"><div class="sm-empty">暂无质量雷达数据</div></div>`;
    }

    const fpRate = Number(d.firstPassRate || 0).toFixed(1);
    const projects = d.topReworkProjects || [];
    const maxDeliv = Math.max(1, ...projects.map(p => Number(p.delivered || 0)));
    const recentReworks = d.recentReworks || [];
    const lessons = d.lessons || [];

    const projHtml = projects.length ? projects.map(p => {
      const pct = Math.max(6, Math.round((Number(p.delivered || 0) / maxDeliv) * 100));
      const rateCls = p.firstPassRate >= 85 ? 'ok' : (p.firstPassRate >= 65 ? 'warn' : 'danger');
      return `
        <div style="display:flex;flex-direction:column;gap:4px">
          <div style="display:flex;align-items:center;justify-content:space-between;gap:6px;font-size:11.5px">
            <strong style="color:var(--text-1);overflow:hidden;text-overflow:ellipsis;white-space:nowrap">${esc(p.name)}</strong>
            <span class="sm-muted" style="display:inline-flex;align-items:center;gap:6px"><span>交付 ${p.delivered} · 返工 ${p.reworkEvents} 次</span><span class="sm-badge-pill ${rateCls}">通过率 ${Number(p.firstPassRate || 0).toFixed(0)}%</span></span>
          </div>
          <div class="sm-clarity-track"><div class="sm-clarity-fill ${rateCls === 'danger' ? 'sparse' : rateCls}" style="width:${pct}%"></div></div>
        </div>`;
    }).join('') : `<div class="sm-empty">统计周期内暂无返工项目分布</div>`;

    const samplesHtml = recentReworks.length ? recentReworks.slice(0, 6).map(r => `
      <div style="display:flex;align-items:center;justify-content:space-between;gap:8px;padding:6px 8px;border:1px solid var(--line);border-radius:7px;background:var(--surf-sub);cursor:pointer" data-sm-jump-task="${esc(r.taskId)}">
        <div style="min-width:0;flex:1">
          <div style="font-size:12px;color:var(--text-1);overflow:hidden;text-overflow:ellipsis;white-space:nowrap">${esc(r.title)}</div>
          <div class="sm-muted">${esc([r.project || r.repo, mdPlain(r.latestReason || '')].filter(Boolean).join(' · ') || '返工记录')}</div>
        </div>
        <span class="sm-badge-pill warn">返工 ${r.reworkCount} 次</span>
      </div>`).join('') : `<div class="sm-empty">周期内零返工样本，交付非常稳定</div>`;

    const addFormHtml = S.radarAddingLesson ? `
      <div style="display:flex;flex-direction:column;gap:6px;padding:8px;border:1px solid var(--accent-border);border-radius:8px;background:var(--surf-sub)">
        <div style="display:grid;grid-template-columns:1fr 1fr;gap:6px">
          <input id="smLessonTitle" class="native-input" style="height:26px;font-size:11.5px" placeholder="规范标题（必填，如：接口必验鉴权）" />
          <input id="smLessonProject" class="native-input" style="height:26px;font-size:11.5px" placeholder="适用项目/仓库（留空为全局）" />
        </div>
        <textarea id="smLessonRule" class="native-ta" style="min-height:54px;font-size:11.5px" placeholder="具体避坑规则内容（派发时将自动注入智能体上下文）…"></textarea>
        <div style="display:flex;gap:6px;justify-content:flex-end">
          <button type="button" class="btn sm-mini-btn" data-sm-lesson-cancel="1">取消</button>
          <button type="button" class="btn primary sm-mini-btn" data-sm-lesson-save="1">保存规范</button>
        </div>
      </div>` : '';

    const lessonsHtml = lessons.length ? lessons.map(l => `
      <div data-sm-lesson-row="${esc(l.id)}" style="border:1px solid var(--line);border-radius:8px;padding:7px 9px;background:var(--surf-sub);display:flex;flex-direction:column;gap:4px;opacity:${l.enabled ? '1' : '.58'}">
        <div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap">
          <label style="display:inline-flex;align-items:center;gap:5px;cursor:pointer;flex:1;min-width:120px">
            <input type="checkbox" data-sm-lesson-toggle="${esc(l.id)}"${l.enabled ? ' checked' : ''} />
            <strong style="font-size:12px;color:var(--text-1)">${mdInline(l.title, '', { plain: true })}</strong>
          </label>
          ${l.project || l.repo ? `<span class="sm-badge-pill">${esc(l.project || l.repo)}</span>` : '<span class="sm-badge-pill accent">全局</span>'}
          <button type="button" class="icon-btn" data-sm-lesson-del="${esc(l.id)}" title="删除该规范">✕</button>
        </div>
        <div class="sm-md-compact md-prose" style="font-size:11.5px;color:var(--text-2);line-height:1.45">${mdBlock(l.rule)}</div>
      </div>`).join('') : `<div class="sm-empty">尚未沉淀避坑规范，可点击「AI 复盘沉淀教训」或手动新增。</div>`;

    return `
      ${headerHtml}
      <div class="sm-kpi-grid">
        <div class="sm-kpi-card">
          <span class="sm-muted">一次交付通过率</span>
          <span class="sm-kpi-val" style="color:var(--ok)">${fpRate}%</span>
          <span class="sm-muted">一次通过 ${Number(d.firstPassCount || 0)} 项</span>
        </div>
        <div class="sm-kpi-card">
          <span class="sm-muted">累计交付数</span>
          <span class="sm-kpi-val">${Number(d.totalDelivered || 0)}</span>
          <span class="sm-muted">近 ${Number(d.days || S.radarDays)} 天</span>
        </div>
        <div class="sm-kpi-card">
          <span class="sm-muted">返工任务 / 次数</span>
          <span class="sm-kpi-val" style="color:${(d.totalReworkEvents || 0) > 0 ? 'var(--warn)' : 'var(--text-1)'}">${Number(d.totalReworkTasks || 0)} / ${Number(d.totalReworkEvents || 0)}</span>
          <span class="sm-muted">自动统计远端重开与打回</span>
        </div>
        <div class="sm-kpi-card">
          <span class="sm-muted">平均等拍板耗时</span>
          <span class="sm-kpi-val">${esc(fmtDur(d.avgCheckpointWaitSec || 0))}</span>
          <span class="sm-muted">人工卡点响应效率</span>
        </div>
      </div>
      <div class="sm-radar-cols">
        <div class="sm-card">
          <div class="sm-sec-title">${SM_ICONS.chart}<span>高返工项目分布</span></div>
          ${projHtml}
          <div class="sm-sec-title" style="margin-top:6px">${SM_ICONS.search}<span>近期返工样本</span></div>
          ${samplesHtml}
        </div>
        <div class="sm-card">
          <div class="sm-sec-hd">
            <span class="sm-sec-title">${SM_ICONS.shield}<span>质量避坑规范库（${lessons.length}）</span></span>
            <div style="display:flex;gap:5px;flex-wrap:wrap">
              <button type="button" class="btn sm-mini-btn" data-sm-lesson-analyze="1">✦ AI 复盘沉淀教训</button>
              <button type="button" class="btn sm-mini-btn" data-sm-lesson-add-toggle="1">+ 新增规范</button>
            </div>
          </div>
          ${addFormHtml}
          <div style="display:flex;flex-direction:column;gap:6px;max-height:340px;overflow-y:auto">${lessonsHtml}</div>
        </div>
      </div>`;
  }

  function renderQualityRadarSlot() {
    return `<div class="sm-radar-wrap" id="smQualityRadar">${renderQualityRadarInner()}</div>`;
  }

  async function loadQualityRadar(days, force = false) {
    const requestedDays = Number(days || S.radarDays || 30);
    const targetDays = (!force && S.radarUserPickedDays) ? S.radarDays : requestedDays;
    if (!force && (S.radarLoading || S.radarAddingLesson || (S.radarData && S.radarDays === targetDays && Date.now() - (S.radarFetchedAt || 0) < 10000))) {
      return S.radarData;
    }
    S.radarDays = targetDays;
    if (S.radarUserPickedDays) {
      try { localStorage.setItem('starhelm_pref_radar_days', String(targetDays)); } catch {}
    }
    S.radarLoading = true;
    S.radarError = '';
    const seq = ++S.radarSeq;
    const host = $('#smQualityRadar');
    if (host) host.innerHTML = renderQualityRadarInner();
    try {
      const stats = await callBackend('getQualityRadar', { days: targetDays });
      if (S.radarSeq !== seq) return null;
      S.radarData = stats;
      S.radarFetchedAt = Date.now();
    } catch (err) {
      if (S.radarSeq !== seq) return null;
      S.radarError = errMsg(err);
    } finally {
      if (S.radarSeq === seq) {
        S.radarLoading = false;
        const el = $('#smQualityRadar');
        if (el) {
          el.innerHTML = renderQualityRadarInner();
          C()?.hydrateInlineImages?.(el);
        }
      }
    }
    return S.radarData;
  }

  /* ========================================================================
     #25 Worktree Cleanup Modal
     ======================================================================== */

  function renderWorktreeCleanModal() {
    const modal = $('#worktreeCleanModal');
    const box = ensureModalBox(modal, 'sm-wt-modal-box');
    if (!box) return;
    if (!box.classList.contains('is-modal-positioned')) {
      box.style.width = 'min(720px, 92vw)';
      box.style.maxHeight = '85vh';
    }

    const list = S.wtCandidates || [];
    const safeList = list.filter(c => c.safeToClean);
    const totalSafeBytes = safeList.reduce((acc, c) => acc + Number(c.sizeBytes || 0), 0);
    const selectedSafe = safeList.filter(c => S.wtSelected.has(c.taskId));
    const selectedBytes = selectedSafe.reduce((acc, c) => acc + Number(c.sizeBytes || 0), 0);

    let bodyHtml = '';
    if (S.wtLoading) {
      bodyHtml = `<div class="sm-empty">正在扫描本地隔离 Worktree 目录与未提交改动状态…</div>`;
    } else if (S.wtError) {
      bodyHtml = `<div class="sm-empty" style="color:var(--danger)">扫描失败：${esc(S.wtError)}</div>`;
    } else if (!list.length) {
      bodyHtml = `<div class="sm-empty">当前没有超过 ${S.wtOlderDays} 天的过期 Worktree，磁盘很干净</div>`;
    } else {
      bodyHtml = `
        <div class="sm-card" style="flex-direction:row;align-items:center;justify-content:space-between;flex-wrap:wrap">
          <div style="font-size:12px;color:var(--text-1)">共发现 <strong>${list.length}</strong> 个候选，可安全清理 <strong>${safeList.length}</strong> 个，预计可释放 <strong style="color:var(--ok)">${esc(fmtBytes(totalSafeBytes))}</strong></div>
          <span class="sm-muted">已选 ${selectedSafe.length} 项（${esc(fmtBytes(selectedBytes))}）</span>
        </div>
        <div style="display:flex;flex-direction:column;gap:7px">
          ${list.map(c => {
            const safe = Boolean(c.safeToClean);
            const checked = safe && S.wtSelected.has(c.taskId);
            return `
              <label class="sm-wt-row" style="cursor:${safe ? 'pointer' : 'not-allowed'};opacity:${safe ? '1' : '.72'}">
                <input type="checkbox" data-sm-wt-check="${esc(c.taskId)}"${checked ? ' checked' : ''}${safe ? '' : ' disabled'} style="margin-top:3px" />
                <div style="flex:1;min-width:0;display:flex;flex-direction:column;gap:3px">
                  <div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap">
                    <strong style="font-size:12px;color:var(--text-1)">${esc(c.taskTitle || c.taskId)}</strong>
                    ${safe
                      ? `<span class="sm-badge-pill ok">可安全清理</span>`
                      : `<span class="sm-badge-pill warn">${SM_ICONS.lock}脏工作区保护：${esc(c.unsafeReason || '存在未提交改动')}</span>`}
                    <span class="sm-badge-pill">${esc(fmtBytes(c.sizeBytes))}</span>
                    <span class="sm-muted">${Number(c.ageDays || 0)} 天前</span>
                  </div>
                  <div class="sm-muted" style="font-family:var(--font-mono);overflow:hidden;text-overflow:ellipsis;white-space:nowrap" title="${esc(c.path)}">${esc(c.branch ? `[${c.branch}] ` : '')}${esc(c.path)}</div>
                </div>
              </label>`;
          }).join('')}
        </div>`;
    }

    box.innerHTML = `
      <div class="modal-hd">
        <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap">
          <strong class="sm-modal-title" style="font-size:13.5px">${SM_ICONS.clean}<span>工作区大扫除</span></strong>
          <select id="smWtDaysSel" class="native-sel" style="height:26px;font-size:11.5px">
            ${[[0, '全部已完成'], [3, '超过 3 天'], [7, '超过 7 天'], [14, '超过 14 天'], [30, '超过 30 天']].map(([d, l]) => `<option value="${d}"${S.wtOlderDays === d ? ' selected' : ''}>${l}</option>`).join('')}
          </select>
        </div>
        <button type="button" class="icon-btn" data-sm-close-modal="worktreeCleanModal" aria-label="关闭">${SM_ICONS.close}</button>
      </div>
      <div class="modal-body" style="overflow-y:auto;display:flex;flex-direction:column;gap:9px">${bodyHtml}</div>
      <div class="modal-ft">
        <button type="button" class="btn sm-mini-btn" data-sm-wt-select-safe="1"${!safeList.length ? ' disabled' : ''}>全选安全项</button>
        <div style="display:flex;gap:7px">
          <button type="button" class="btn" data-sm-close-modal="worktreeCleanModal">关闭</button>
          <button type="button" class="btn primary" id="smWtCleanBtn" data-sm-wt-clean="1"${S.wtLoading || !selectedSafe.length ? ' disabled' : ''}>安全清理所选 (${selectedSafe.length})</button>
        </div>
      </div>`;
  }

  async function scanWorktreeClean(days) {
    S.wtOlderDays = Number(days ?? S.wtOlderDays);
    try { localStorage.setItem('starhelm_pref_wt_days', String(S.wtOlderDays)); } catch {}
    S.wtLoading = true;
    S.wtError = '';
    const seq = ++S.wtSeq;
    renderWorktreeCleanModal();
    try {
      const items = await callBackend('scanWorktreeCleanup', { olderThanDays: S.wtOlderDays });
      if (S.wtSeq !== seq) return;
      S.wtCandidates = Array.isArray(items) ? items : [];
      S.wtSelected = new Set(S.wtCandidates.filter(c => c.safeToClean).map(c => c.taskId));
    } catch (err) {
      if (S.wtSeq !== seq) return;
      S.wtError = errMsg(err);
    } finally {
      if (S.wtSeq === seq) {
        S.wtLoading = false;
        renderWorktreeCleanModal();
      }
    }
  }

  function openWorktreeCleanModal() {
    openModal($('#worktreeCleanModal'));
    scanWorktreeClean(S.wtOlderDays);
  }

  /* ========================================================================
     #10 Automation Preset Template Library
     ======================================================================== */

  function getAllAutomationTemplates() {
    const list = Array.isArray(S.autoTemplates) ? [...S.autoTemplates] : [];
    if (list.length && !list.some(t => t.id === 'tpl_fail_diagnose')) {
      const firstBay = list[0]?.rule?.stationId || 'cloud_ai';
      const failPrompt = '有任务在 {{date}} {{time}} 执行失败。请根据下方触发事件上下文：\n' +
        '1. 定位失败原因（依赖/环境/代码/权限/接口报错）；\n' +
        '2. 给出最小可执行的修复步骤或排查命令；\n' +
        '3. 仅做诊断与建议，不直接修改生产或远端数据。';
      list.push({
        id: 'tpl_fail_diagnose',
        name: '任务失败自动排查',
        category: '事件守护',
        description: '任意任务失败时自动分析报错原因并生成排查建议。',
        triggerType: '事件 · 任务失败时',
        prompt: failPrompt,
        rule: {
          name: '任务失败自动排查',
          description: '任意任务失败时自动诊断报错原因并输出修复建议',
          enabled: true,
          skipIfRunning: true,
          trigger: { kind: 'event', eventKind: 'task_failed' },
          prompt: failPrompt,
          stationId: firstBay,
          isCodeTask: false,
          permissionMode: 'readonly',
          autoAccept: true,
          callbacks: [{ kind: 'notify', enabled: true, onStatus: 'all' }],
        },
      });
    }
    return list;
  }

  function renderAutomationTemplatesInner() {
    if (S.autoTemplatesLoading && !S.autoTemplates) {
      return `<div class="sm-auto-tpl-bar"><span class="sm-sec-title">${SM_ICONS.spark}<span>快捷预设模板</span></span><span class="sm-muted">加载中…</span></div>`;
    }
    const list = getAllAutomationTemplates();
    if (!list.length) {
      return `<div class="sm-auto-tpl-bar"><span class="sm-muted">暂无预设模板</span></div>`;
    }
    const expanded = Boolean(S.autoTplExpanded);
    if (!expanded) {
      return `
        <div class="sm-auto-tpl-bar">
          <span class="sm-sec-title" style="flex-shrink:0">${SM_ICONS.spark}<span>快捷预设</span></span>
          <div class="sm-auto-tpl-chips">
            ${list.map(tpl => `<button type="button" class="qchip" data-sm-tpl-load="${esc(tpl.id)}" title="${esc(tpl.description || tpl.name)}">${esc(tpl.name)}</button>`).join('')}
          </div>
          <button type="button" class="sb-mini-act" data-sm-tpl-toggle="1" style="margin-left:auto;flex-shrink:0">展开详情 ▾</button>
        </div>`;
    }
    return `
      <div class="sm-sec-hd" style="margin-bottom:8px">
        <span class="sm-sec-title">${SM_ICONS.spark}<span>快捷预设模板（${list.length} 个）</span></span>
        <button type="button" class="sb-mini-act" data-sm-tpl-toggle="1">收起 ▴</button>
      </div>
      <div class="sm-auto-tpl-grid">
        ${list.map(tpl => {
          const fmtCronHuman = expr => {
            const p = String(expr || '').trim().split(/\s+/);
            if (p.length !== 5) return expr;
            const [m, h, dom, mon, dow] = p;
            const hhmm = `${String(h).padStart(2, '0')}:${String(m).padStart(2, '0')}`;
            if (dom === '*' && mon === '*' && dow === '1-5') return `工作日 ${hhmm}`;
            if (dom === '*' && mon === '*' && dow === '*') return `每天 ${hhmm}`;
            const wk = { '0': '周日', '1': '周一', '2': '周二', '3': '周三', '4': '周四', '5': '周五', '6': '周六', '7': '周日' };
            if (dom === '*' && mon === '*' && wk[dow]) return `每${wk[dow]} ${hhmm}`;
            return `Cron: ${expr}`;
          };
          const trig = tpl.cronExpr ? fmtCronHuman(tpl.cronExpr) : (tpl.intervalMin ? `每 ${tpl.intervalMin} 分钟` : (tpl.triggerType || '定时'));
          const trigTip = tpl.cronExpr ? `Cron: ${tpl.cronExpr}` : trig;
          return `
            <div class="sm-auto-tpl-card">
              <div style="display:flex;align-items:center;justify-content:space-between;gap:6px">
                <strong style="font-size:12.5px;color:var(--text-1)">${esc(tpl.name)}</strong>
                <span class="sm-badge-pill accent">${esc(tpl.category || '效率')}</span>
              </div>
              <div class="sm-muted" style="font-size:11px" title="${esc(trigTip)}">${esc(trig)}</div>
              <div style="font-size:11.5px;color:var(--text-2);line-height:1.45;flex:1">${mdInline(tpl.description, '', { plain: true })}</div>
              <div style="display:flex;gap:6px;margin-top:2px">
                <button type="button" class="btn sm-mini-btn sm-tpl-enable-btn" style="flex:1;justify-content:center" data-sm-tpl-enable="${esc(tpl.id)}">${SM_ICONS.zap}<span>一键启用</span></button>
                <button type="button" class="btn sm-mini-btn" data-sm-tpl-load="${esc(tpl.id)}">载入编辑</button>
              </div>
            </div>`;
        }).join('')}
      </div>`;
  }

  function renderAutomationTemplatesSlot() {
    return `<div class="sm-card sm-auto-tpl-slot" id="smAutoTemplates">${renderAutomationTemplatesInner()}</div>`;
  }

  async function loadAutomationTemplates(force = false) {
    if (!force && (S.autoTemplates !== null || S.autoTemplatesLoading)) {
      return S.autoTemplates;
    }
    const seq = ++S.autoTemplatesSeq;
    S.autoTemplatesLoading = true;
    try {
      const list = await callBackend('listAutomationTemplates', {});
      if (S.autoTemplatesSeq !== seq) return null;
      S.autoTemplates = Array.isArray(list) ? list : [];
    } catch {
      if (S.autoTemplatesSeq !== seq) return null;
      S.autoTemplates = [];
    } finally {
      if (S.autoTemplatesSeq === seq) {
        S.autoTemplatesLoading = false;
        const slot = $('#smAutoTemplates');
        if (slot) slot.innerHTML = renderAutomationTemplatesInner();
      }
    }
    return S.autoTemplates;
  }

  /* ========================================================================
     Event Delegation & Global Bindings (init)
     ======================================================================== */

  async function openFollowUpDingTalk(taskId, draftText) {
    const core = C();
    if (!core?.openDingTalkReplyModal) return;
    closeModal($('#dispatchModal'));
    await core.openDingTalkReplyModal(
      taskId,
      draftText ? { initialDraft: draftText, lockDraft: true } : {},
    );
    if (draftText && core.ui?.dtReplyTaskId === taskId) {
      const ed = core.ui?.dtReplySourceMode ? $('#dtReplyText') : $('#dtReplyWysiwyg');
      if (ed) {
        ed.focus();
        if (ed.tagName === 'TEXTAREA') {
          try { ed.setSelectionRange(ed.value.length, ed.value.length); } catch {}
        }
      }
    }
  }

  async function handleDocumentClick(e) {
    const core = C();
    const target = e.target;

    // Close activity popover and release extract popover when clicking outside
    const actPop = $('#activityPop');
    if (actPop?.classList.contains('open') && !target.closest('#activityPop') && !target.closest('#btnActivityBell') && (performance.now() - (S.actResizedAt || 0) > 180)) {
      toggleActivityPopover(false);
    }
    if ($('#smRelExtractPopover') && !target.closest('#smRelExtractPopover') && !target.closest('[data-sm-rel-reextract], [data-sm-rel-modal-reextract], #smRelCtxReextractBtn')) {
      closeReleaseExtractPopover();
    }
    if ($('#smRelMoreMenu') && !target.closest('#smRelMoreMenu') && !target.closest('[data-sm-rel-more]')) {
      closeReleaseFloatingMenus();
    }
    if ($('#smRelExecMenu') && !target.closest('#smRelExecMenu') && !target.closest('[data-sm-rel-exec-menu]')) {
      closeReleaseFloatingMenus();
    }

    // Generic modal close
    const closeBtn = target.closest('[data-sm-close-modal]');
    if (closeBtn) {
      closeSmartModal(closeBtn.dataset.smCloseModal);
      return;
    }

    // Activity Popover actions
    if (target.closest('[data-sm-act-close-pop]')) { toggleActivityPopover(false); return; }
    const actTabBtn = target.closest('[data-sm-act-tab]');
    if (actTabBtn) {
      S.actTab = actTabBtn.dataset.smActTab;
      clearActDelAllArm();
      try { localStorage.setItem('starhelm_pref_act_tab', S.actTab); } catch {}
      renderActivityPopover();
      return;
    }

    const actExpandBtn = target.closest('[data-sm-act-expand]');
    if (actExpandBtn) {
      const k = actExpandBtn.dataset.smActExpand;
      if (k) {
        if (S.actExpanded.has(k)) S.actExpanded.delete(k);
        else S.actExpanded.add(k);
        renderActivityPopover();
      }
      return;
    }

    const actDelKeyBtn = target.closest('[data-sm-act-del-key]');
    if (actDelKeyBtn) {
      const k = actDelKeyBtn.dataset.smActDelKey;
      if (k) await executeActivityDeleteKeys([k], actDelKeyBtn);
      return;
    }

    const actDelBatchBtn = target.closest('[data-sm-act-del-batch]');
    if (actDelBatchBtn) {
      const mode = actDelBatchBtn.dataset.smActDelBatch;
      const data = collectActivityData();
      const tabKeys = getActivityDeletableKeys(data, S.actTab);
      if (!tabKeys.length) return;
      if (mode === 'all') {
        const nowMs = Date.now();
        if (!S.actDelAllArmedUntil || nowMs >= S.actDelAllArmedUntil) {
          tabKeys.forEach(k => S.actSelected.add(k));
          S.actDelAllArmedUntil = nowMs + 4000;
          if (S.actDelAllArmTimer) clearTimeout(S.actDelAllArmTimer);
          S.actDelAllArmTimer = setTimeout(() => {
            S.actDelAllArmedUntil = 0;
            S.actDelAllArmTimer = null;
            if (S.actOpen || $('#activityPop')?.classList.contains('open')) renderActivityPopover();
          }, 4100);
          renderActivityPopover();
          return;
        }
        clearActDelAllArm();
        await executeActivityDeleteKeys(tabKeys, actDelBatchBtn);
        return;
      }
      const selectedKeys = tabKeys.filter(k => S.actSelected.has(k));
      if (!selectedKeys.length) return;
      await executeActivityDeleteKeys(selectedKeys, actDelBatchBtn);
      return;
    }

    const jumpEl = target.closest('[data-sm-jump-task]');
    if (jumpEl) {
      closeReleaseFloatingMenus();
      closeReleasePipePopover();
      toggleActivityPopover(false);
      jumpToTask(jumpEl.dataset.smJumpTask);
      return;
    }

    const actCpBtn = target.closest('[data-sm-act-cp]');
    if (actCpBtn) {
      toggleActivityPopover(false);
      core?.openCheckpointModal(actCpBtn.dataset.smActCp);
      return;
    }

    const actCloseBtn = target.closest('[data-sm-act-close]');
    if (actCloseBtn) {
      const t = getTaskById(actCloseBtn.dataset.smActClose);
      if (t) { toggleActivityPopover(false); core?.openCloseTaskModal(t); }
      return;
    }

    const actDismissBatchBtn = target.closest('[data-sm-act-dismiss-batch]');
    if (actDismissBatchBtn) {
      const mode = actDismissBatchBtn.dataset.smActDismissBatch;
      const data = collectActivityData();
      const ids = mode === 'selected'
        ? data.activeSources.map(it => it.task.id).filter(id => S.actSelected.has(actKeyForSource(id)))
        : data.activeSources.map(it => it.task.id);
      if (!ids.length) return;
      await runGuarded('sm:dismissSrcBatch:' + mode, actDismissBatchBtn, async () => {
        try {
          const res = await callBackend('dismissSourceUpdates', { taskIds: ids });
          ids.forEach(id => S.actSelected.delete(actKeyForSource(id)));
          if (res?.snapshot) core.setSnapshot(res.snapshot);
          updateActivityBellBadge();
          renderActivityPopover();
          toast(`已批量忽略 ${Number(res?.dismissed || ids.length)} 条来源动态（可在「已忽略」随时恢复）`);
        } catch (err) { toast('批量忽略失败：' + errMsg(err), 'warn'); }
      }, '忽略中…');
      return;
    }

    const actDismissBtn = target.closest('[data-sm-act-dismiss]');
    if (actDismissBtn) {
      const tid = actDismissBtn.dataset.smActDismiss;
      await runGuarded('sm:dismissSrc:' + tid, actDismissBtn, async () => {
        try {
          S.actSelected.delete(actKeyForSource(tid));
          core.setSnapshot(await callBackend('dismissSourceUpdate', { taskId: tid }));
          updateActivityBellBadge();
          toast('已忽略该条来源动态（可在「已忽略」随时恢复）');
        } catch (err) { toast('操作失败：' + errMsg(err), 'warn'); }
      });
      return;
    }

    const actRestoreBtn = target.closest('[data-sm-act-restore]');
    if (actRestoreBtn) {
      const tid = actRestoreBtn.dataset.smActRestore;
      const eid = actRestoreBtn.dataset.smEventId || '';
      await runGuarded('sm:restoreSrc:' + tid + ':' + eid, actRestoreBtn, async () => {
        try {
          core.setSnapshot(await callBackend('restoreSourceNotice', { taskId: tid, eventId: eid }));
          updateActivityBellBadge();
          toast('已恢复该条来源动态提醒');
        } catch (err) { toast('恢复失败：' + errMsg(err), 'warn'); }
      });
      return;
    }

    if (target.closest('[data-sm-act-auto]')) {
      toggleActivityPopover(false);
      core?.activatePanel('automations');
      return;
    }

    if (S.splitRoleTonePopIdx >= 0 && !target.closest('.sm-split-tone-wrap, .sm-split-tone-bar')) {
      S.splitRoleTonePopIdx = -1;
      $$('.sm-split-tone-bar').forEach(el => el.remove());
      $$('.sm-split-tone-trigger.open').forEach(el => el.classList.remove('open'));
    }

    // Enhanced Command Palette clicks
    const cmdTabBtn = target.closest('[data-sm-cmd-tab]');
    if (cmdTabBtn) {
      S.cmdTab = cmdTabBtn.dataset.smCmdTab;
      S.cmdActiveIdx = 0;
      renderEnhancedCmdList();
      if (S.cmdTab === 'fulltext' && S.cmdQuery.trim() && !S.cmdHits.length && !S.cmdLoading) {
        scheduleGlobalSearch();
      }
      $('#cmdInput')?.focus();
      return;
    }
    const cmdItemBtn = target.closest('[data-sm-cmd-idx]');
    if (cmdItemBtn) {
      const idx = Number(cmdItemBtn.dataset.smCmdIdx);
      const item = S.cmdItems[idx];
      closeSmartModal('cmdModal');
      if (item?.run) item.run();
      return;
    }

    // Quick Capture buttons
    if (target.closest('[data-sm-open-qc]')) { openQuickCapture(); return; }
    if (target.closest('[data-sm-qc-pick]')) { $('#smQcFilePicker')?.click(); return; }
    const rmQcAtt = target.closest('[data-sm-qc-rm-att]');
    if (rmQcAtt) {
      const idx = Number(rmQcAtt.dataset.smQcRmAtt);
      if (Array.isArray(S.qcAttachments) && idx >= 0 && idx < S.qcAttachments.length) {
        S.qcAttachments.splice(idx, 1);
        renderQuickCaptureImageSlot();
      }
      return;
    }
    const qcParseBtn = target.closest('[data-sm-qc-parse]');
    if (qcParseBtn) { await runQuickCaptureParse(qcParseBtn); return; }
    const qcSubmitBtn = target.closest('[data-sm-qc-submit]');
    if (qcSubmitBtn) { await submitQuickCapture(qcSubmitBtn); return; }

    // Swimlane actions & card jump
    if (target.closest('[data-sm-swim-reset]')) {
      S.swimSource = 'all';
      S.swimSearch = '';
      clearTimeout(S._swimSearchTimer);
      S._swimSearchTimer = 0;
      try { localStorage.setItem('starhelm_pref_swim_src', 'all'); } catch {}
      const sInp = $('#smSwimSearch');
      if (sInp) sInp.value = '';
      renderSwimlanePanel();
      return;
    }
    const swimSrcBtn = target.closest('[data-sm-swim-src]');
    if (swimSrcBtn) {
      S.swimSource = swimSrcBtn.dataset.smSwimSrc;
      try { localStorage.setItem('starhelm_pref_swim_src', S.swimSource); } catch {}
      renderSwimlanePanel();
      return;
    }
    const swimCard = target.closest('[data-sm-swim-card]');
    if (swimCard) { jumpToTask(swimCard.dataset.smSwimCard); return; }

    // Open Batch Close / Worktree Clean / Task Split / Rollback / Inline Diff
    if (target.closest('[data-sm-open-batch-close], [data-open-batch-close]')) { toggleActivityPopover(false); openBatchCloseModal(); return; }
    if (target.closest('[data-sm-open-wt-clean]')) { openWorktreeCleanModal(); return; }

    const openSplitBtn = target.closest('[data-sm-open-split]');
    if (openSplitBtn) { openTaskSplitModal(openSplitBtn.dataset.smOpenSplit); return; }

    const openRollbackBtn = target.closest('[data-sm-open-rollback]');
    if (openRollbackBtn) { openRollbackModal(openRollbackBtn.dataset.smOpenRollback); return; }

    const openDiffBtn = target.closest('[data-open-diff]');
    if (openDiffBtn) {
      const filePath = openDiffBtn.dataset.diffFile || openDiffBtn.dataset.openDiff;
      const tid = openDiffBtn.dataset.taskId || (openDiffBtn.dataset.diffFile ? openDiffBtn.dataset.openDiff : core?.ui?.selectedId);
      const targetLine = Number(openDiffBtn.dataset.diffLine || 0);
      openInlineDiffModal(tid, filePath, targetLine);
      return;
    }

    // Inbox smart strip actions
    const inboxPfBtn = target.closest('[data-sm-inbox-preflight]');
    if (inboxPfBtn) {
      const tid = inboxPfBtn.dataset.smInboxPreflight;
      const t = getTaskById(tid);
      S.inboxPfLoading[tid] = true;
      core?.renderFocus();
      try {
        setBoundedCache(S.inboxPfByTask, tid, await callBackend('analyzeTaskPreflight', { taskId: tid, repoPath: t?.repoPath || '' }), 30);
      } catch (err) {
        toast('需求体检失败：' + errMsg(err), 'warn');
      } finally {
        delete S.inboxPfLoading[tid];
        core?.renderFocus();
      }
      return;
    }

    const inboxPfClose = target.closest('[data-sm-inbox-pf-close]');
    if (inboxPfClose) {
      delete S.inboxPfByTask[inboxPfClose.dataset.smInboxPfClose];
      core?.renderFocus();
      return;
    }

    const toggleDepBtn = target.closest('[data-sm-toggle-dep]');
    if (toggleDepBtn) {
      const tid = toggleDepBtn.dataset.smToggleDep;
      S.depPickerTaskId = S.depPickerTaskId === tid ? '' : tid;
      core?.renderFocus();
      return;
    }

    const saveDepBtn = target.closest('[data-sm-save-dep]');
    if (saveDepBtn) {
      const tid = saveDepBtn.dataset.smSaveDep;
      const dependsOnId = ($('#smInboxDepSel')?.value || '').trim();
      const autoDispatch = Boolean($('#smInboxDepAuto')?.checked);
      await runGuarded('sm:setDep:' + tid, saveDepBtn, async () => {
        try {
          applyLeanRes(await callBackend('setTaskDependency', { taskId: tid, dependsOnId, autoDispatch, lean: true }));
          S.depPickerTaskId = '';
          toast(dependsOnId ? '已设置前置任务依赖' : '已清除前置依赖');
        } catch (err) { toast('设置依赖失败：' + errMsg(err), 'warn'); }
      });
      return;
    }

    const clearDepBtn = target.closest('[data-sm-clear-dep]');
    if (clearDepBtn) {
      const tid = clearDepBtn.dataset.smClearDep;
      await runGuarded('sm:clearDep:' + tid, clearDepBtn, async () => {
        try {
          applyLeanRes(await callBackend('setTaskDependency', { taskId: tid, dependsOnId: '', autoDispatch: false, lean: true }));
          toast('已清除前置依赖');
        } catch (err) { toast('清除失败：' + errMsg(err), 'warn'); }
      });
      return;
    }

    // DingTalk follow-up draft button (from Preflight or Inbox)
    const followUpBtn = target.closest('[data-sm-followup-dt]');
    if (followUpBtn) {
      const tid = followUpBtn.dataset.smFollowupDt;
      const src = followUpBtn.dataset.smFollowupSrc;
      const rep = src === 'inbox' ? S.inboxPfByTask[tid] : S.pfCache[`${tid}|${S.pfRepoPath}`];
      openFollowUpDingTalk(tid, rep?.followUpDraft || '');
      return;
    }

    // Dispatch Preflight quick action buttons
    const applyRepoBtn = target.closest('[data-sm-pf-apply-repo]');
    if (applyRepoBtn) {
      const repoVal = applyRepoBtn.dataset.smPfApplyRepo;
      const sel = $('#pfRepo');
      if (sel && [...sel.options].some(o => o.value === repoVal)) {
        sel.value = repoVal;
        sel.dispatchEvent(new Event('change', { bubbles: true }));
        toast('已切换到推荐仓库');
      } else {
        toast(`推荐仓库：${repoVal}（请先在设置中登记该路径）`, 'warn');
      }
      return;
    }

    if (target.closest('[data-sm-pf-action-wt]')) {
      S.pfState.useWorktree = true;
      const cb = $('#smPfUseWorktree');
      if (cb) cb.checked = true;
      const rep = S.pfCache[`${S.pfTaskId}|${S.pfRepoPath}`];
      if ($('#pfSmartSlot')) $('#pfSmartSlot').innerHTML = renderPreflightSlotHTML(S.pfTaskId, rep, false);
      toast('已勾选独立 Worktree 隔离');
      return;
    }

    const pfActionDep = target.closest('[data-sm-pf-action-dep]');
    if (pfActionDep) {
      S.pfState.dependsOnTaskId = pfActionDep.dataset.smPfActionDep;
      S.pfState.autoDispatchOnDep = true;
      const rep = S.pfCache[`${S.pfTaskId}|${S.pfRepoPath}`];
      if ($('#pfSmartSlot')) $('#pfSmartSlot').innerHTML = renderPreflightSlotHTML(S.pfTaskId, rep, false);
      toast('已设为后置依赖并开启自动接力');
      return;
    }

    // Task Split Modal buttons & Collaboration Traceability buttons
    const splitSyncYxBtn = target.closest('[data-sm-split-sync-yx]');
    if (splitSyncYxBtn) {
      const tid = splitSyncYxBtn.dataset.smSplitSyncYx;
      if (tid) {
        S.splitRefreshing[tid] = true;
        const stopLoading = beginBtnLoad(splitSyncYxBtn, '同步中…');
        try {
          const res = await callBackend('syncSplitChildrenFromYunxiao', { taskId: tid });
          delete S.splitRefreshing[tid];
          if (res?.snapshot) core.setSnapshot(res.snapshot);
          core?.refreshTaskReqModal?.(true);
          if (core?.ui?.activePanel === 'split' && tid === S.splitTaskId) {
            if (Number(res?.totalCount || 0) > 0) {
              S.splitWbOrigTab = 'children';
              if ((window.innerWidth || 1440) <= 1040) S.splitWbCompactOrigOpen = true;
              else S.splitWbShowOriginal = true;
            }
            renderSplitWorkbenchPanel($('#mainStage'));
          }
          if ($('#taskSplitModal')?.classList.contains('open') && tid === S.splitTaskId) {
            renderTaskSplitModal();
          }
          const added = Number(res?.addedCount || 0);
          const updated = Number(res?.updatedCount || 0);
          if (added > 0 && updated > 0) {
            toast(`已同步关联 ${added} 条新子单，并刷新 ${updated} 条已有子单`);
          } else if (added > 0) {
            toast(`已从云效同步关联 ${added} 条已有子单`);
          } else if (updated > 0) {
            toast(`云效子单均已关联，已刷新 ${updated} 条最新状态`);
          } else {
            toast('云效该需求下暂无 SUB 子单');
          }
        } catch (err) {
          toast('同步云效子单失败：' + errMsg(err), 'warn');
        } finally {
          delete S.splitRefreshing[tid];
          stopLoading();
          core?.refreshTaskReqModal?.(true);
        }
      }
      return;
    }
    const splitRefreshBtn = target.closest('[data-sm-split-refresh]');
    if (splitRefreshBtn) {
      const tid = splitRefreshBtn.dataset.smSplitRefresh;
      if (tid) {
        S.splitRefreshing[tid] = true;
        const stopLoading = beginBtnLoad(splitRefreshBtn, '刷新中…');
        try {
          const res = await callBackend('refreshSplitChildren', { taskId: tid });
          delete S.splitRefreshing[tid];
          if (res?.snapshot) core.setSnapshot(res.snapshot);
          core?.refreshTaskReqModal?.(true);
          if (core?.ui?.activePanel === 'split' && tid === S.splitTaskId) {
            renderSplitWorkbenchPanel($('#mainStage'), { panes: 'mid' });
          }
          const added = Number(res?.addedCount || 0);
          const cnt = Number(res?.updatedCount || 0);
          if (added > 0) {
            toast(`已同步新增 ${added} 条云效子单${cnt > 0 ? `，并刷新 ${cnt} 条状态` : ''}`);
          } else {
            toast(cnt > 0 ? `已刷新 ${cnt} 条云效子单状态` : '云效子单状态已是最新');
          }
        } catch (err) {
          toast('刷新子单状态失败：' + errMsg(err), 'warn');
        } finally {
          delete S.splitRefreshing[tid];
          stopLoading();
          document.querySelectorAll(`[data-sm-split-refresh="${CSS.escape(tid)}"]`).forEach(btn => {
            if (!btn.disabled && !btn.classList.contains('is-loading')) return;
            btn.disabled = false;
            btn.classList.remove('is-loading');
            btn.querySelectorAll('.btn-spin').forEach(el => el.remove());
            const sp = btn.querySelector('span');
            if (sp) sp.textContent = '刷新';
            else btn.textContent = '刷新';
          });
          core?.refreshTaskReqModal?.(true);
        }
      }
      return;
    }
    const splitRetryBtn = target.closest('[data-sm-split-retry]');
    if (splitRetryBtn) {
      const childId = splitRetryBtn.dataset.smSplitRetry;
      const parentId = splitRetryBtn.dataset.smSplitParent;
      if (childId && parentId) {
        await runGuarded('sm:retrySplit:' + childId, splitRetryBtn, async () => {
          try {
            const res = await callBackend('retrySplitChildYunxiao', { taskId: parentId, childId });
            if (res?.snapshot) core.setSnapshot(res.snapshot);
            core?.refreshTaskReqModal?.(true);
            if (core?.ui?.activePanel === 'split' && parentId === S.splitTaskId) {
              renderSplitWorkbenchPanel($('#mainStage'), { panes: 'mid' });
            }
            toast(`已重试建单成功${res?.child?.yunxiaoSerial ? `（${res.child.yunxiaoSerial}）` : ''}`);
          } catch (err) {
            toast('重试云效建单失败：' + errMsg(err), 'warn');
          }
        }, '重试中…');
      }
      return;
    }
    const splitHandoffToggle = target.closest('[data-sm-split-handoff-toggle]');
    if (splitHandoffToggle) {
      document.querySelectorAll('.toast').forEach(el => el.remove());
      if (S.splitHandoffOpen) {
        closeSplitHandoffModal();
      } else {
        S.splitHandoffOpen = true;
        S.splitHandoffCloseAfter = Boolean(target.closest('#taskSplitModal'));
        S.splitHandoffSearch = '';
        initSplitHandoffCommentDefaults(S.splitProposal, S.splitItems);
        // Pre-select the single recommended colleague if AI proposed 1 non-self item.
        if (S.splitItems.length === 1 && S.splitItems[0].ownerScope === 'other' && (S.splitItems[0].assigneeId || S.splitItems[0].assigneeName)) {
          S.splitHandoffAssigneeId = String(S.splitItems[0].assigneeId || '');
          S.splitHandoffAssigneeName = String(S.splitItems[0].assigneeName || '');
        } else {
          S.splitHandoffAssigneeId = '';
          S.splitHandoffAssigneeName = '';
        }
        renderSplitHandoffModal();
        document.querySelectorAll('[data-sm-split-handoff-toggle]').forEach(el => el.classList.add('active'));
        setTimeout(() => {
          const focusEl = (S.splitHandoffAssigneeId || S.splitHandoffAssigneeName)
            ? (S.splitHandoffSourceMode ? $('#splitHandoffNoteSrc') : $('#splitHandoffWysiwyg'))
            : document.querySelector('#splitHandoffModal input');
          focusEl?.focus();
        }, 20);
      }
      return;
    }
    if (target.closest('[data-sm-split-handoff-close]')) {
      closeSplitHandoffModal();
      return;
    }
    const splitHandoffSrcBtn = target.closest('[data-sm-split-handoff-src]');
    if (splitHandoffSrcBtn) {
      const k = splitHandoffSrcBtn.dataset.smSplitHandoffSrc;
      const prevKeys = Array.isArray(S.splitHandoffSourceKeys) ? [...S.splitHandoffSourceKeys] : [];
      const prevNote = getSplitHandoffLiveMarkdown();
      const prevComposed = composeSplitHandoffComment(S.splitProposal, S.splitItems, prevKeys);
      const hadManualEdit = prevNote.trim() !== prevComposed.trim() && prevNote.trim().length > 0;
      const curSet = new Set(prevKeys);
      if (curSet.has(k)) curSet.delete(k);
      else curSet.add(k);
      S.splitHandoffSourceKeys = [...curSet];
      S.splitHandoffNote = composeSplitHandoffComment(S.splitProposal, S.splitItems, S.splitHandoffSourceKeys);
      renderSplitHandoffModal();
      if (hadManualEdit) {
        toast('已按勾选模块重新生成评论', {
          undoLabel: '撤销',
          onUndo: () => {
            S.splitHandoffSourceKeys = prevKeys;
            S.splitHandoffNote = prevNote;
            if (S.splitHandoffOpen) renderSplitHandoffModal();
          },
        });
      }
      return;
    }
    if (target.closest('[data-sm-split-handoff-fill-all]')) {
      const prevKeys = Array.isArray(S.splitHandoffSourceKeys) ? [...S.splitHandoffSourceKeys] : [];
      const prevNote = getSplitHandoffLiveMarkdown();
      const prevComposed = composeSplitHandoffComment(S.splitProposal, S.splitItems, prevKeys);
      const hadManualEdit = prevNote.trim() !== prevComposed.trim() && prevNote.trim().length > 0;
      const allKeys = getSplitHandoffCommentSources(S.splitProposal, S.splitItems).map(s => s.key);
      S.splitHandoffSourceKeys = allKeys;
      S.splitHandoffNote = composeSplitHandoffComment(S.splitProposal, S.splitItems, allKeys);
      renderSplitHandoffModal();
      if (hadManualEdit) {
        toast('已全选模块并重新生成评论', {
          undoLabel: '撤销',
          onUndo: () => {
            S.splitHandoffSourceKeys = prevKeys;
            S.splitHandoffNote = prevNote;
            if (S.splitHandoffOpen) renderSplitHandoffModal();
          },
        });
      }
      setTimeout(() => {
        (S.splitHandoffSourceMode ? $('#splitHandoffNoteSrc') : $('#splitHandoffWysiwyg'))?.focus();
      }, 20);
      return;
    }
    if (target.closest('[data-sm-split-handoff-clear]')) {
      const prevKeys = Array.isArray(S.splitHandoffSourceKeys) ? [...S.splitHandoffSourceKeys] : [];
      const prevNote = getSplitHandoffLiveMarkdown();
      S.splitHandoffSourceKeys = [];
      S.splitHandoffNote = '';
      renderSplitHandoffModal();
      if (prevNote.trim()) {
        toast('已清空转派评论', {
          undoLabel: '撤销',
          onUndo: () => {
            S.splitHandoffSourceKeys = prevKeys;
            S.splitHandoffNote = prevNote;
            if (S.splitHandoffOpen) renderSplitHandoffModal();
          },
        });
      }
      setTimeout(() => {
        (S.splitHandoffSourceMode ? $('#splitHandoffNoteSrc') : $('#splitHandoffWysiwyg'))?.focus();
      }, 20);
      return;
    }
    const splitHandoffPick = target.closest('[data-sm-split-handoff-pick]');
    if (splitHandoffPick) {
      S.splitHandoffAssigneeId = String(splitHandoffPick.dataset.smHandoffId || '');
      S.splitHandoffAssigneeName = String(splitHandoffPick.dataset.smHandoffName || '');
      const listEl = $('#smSplitHandoffList');
      if (listEl) {
        const prevScroll = listEl.scrollTop;
        listEl.innerHTML = renderSplitHandoffListInnerHtml();
        if (prevScroll > 0) listEl.scrollTop = prevScroll;
      }
      const lbl = S.splitHandoffAssigneeName || S.splitHandoffAssigneeId;
      const pickedBar = $('#smSplitHandoffPickedBar');
      if (pickedBar) {
        pickedBar.innerHTML = lbl ? `转派目标：<strong>${esc(lbl)}</strong>` : '<span class="sm-muted">请在左侧选择转派成员</span>';
      }
      const confirmBtn = $('#smSplitHandoffConfirmBtn');
      if (confirmBtn) {
        const hasNote = Boolean(getSplitHandoffLiveMarkdown().trim());
        confirmBtn.disabled = !lbl;
        confirmBtn.textContent = lbl ? (hasNote ? `转派并评论给 ${lbl}` : `转派给 ${lbl}`) : '请选择成员';
      }
      return;
    }
    const splitHandoffDirect = target.closest('[data-sm-split-handoff-direct]');
    if (splitHandoffDirect) {
      // Open the native centered, draggable & resizable handoff modal pre-selected to the recommended colleague.
      S.splitHandoffAssigneeId = String(splitHandoffDirect.dataset.smHandoffId || '');
      S.splitHandoffAssigneeName = String(splitHandoffDirect.dataset.smHandoffName || '');
      S.splitHandoffSearch = '';
      S.splitHandoffCloseAfter = Boolean(target.closest('#taskSplitModal'));
      initSplitHandoffCommentDefaults(S.splitProposal, S.splitItems);
      S.splitHandoffOpen = true;
      renderSplitHandoffModal();
      setTimeout(() => {
        const focusEl = S.splitHandoffSourceMode ? $('#splitHandoffNoteSrc') : $('#splitHandoffWysiwyg');
        focusEl?.focus();
      }, 25);
      return;
    }
    const splitHandoffExec = target.closest('[data-sm-split-handoff-confirm]');
    if (splitHandoffExec) {
      const tid = S.splitTaskId;
      const assigneeId = String(S.splitHandoffAssigneeId || '');
      const assigneeName = String(S.splitHandoffAssigneeName || '');
      const note = getSplitHandoffLiveMarkdown().trim();
      const closeAfter = splitHandoffExec.dataset.smCloseAfter === '1';
      if (!tid || (!assigneeId && !assigneeName)) {
        toast('请先选择要转派的负责人', 'warn');
        return;
      }
      await runGuarded('sm:splitHandoff:' + tid, splitHandoffExec, async () => {
        try {
          const res = await callBackend('handoffTaskWithoutSplit', { taskId: tid, assigneeId, assigneeName, note });
          closeSplitHandoffModal();
          S.splitHandoffSourceKeys = [];
          S.splitHandoffNote = '';
          if (S.splitDraftSyncTimers[tid]) {
            clearTimeout(S.splitDraftSyncTimers[tid]);
            delete S.splitDraftSyncTimers[tid];
          }
          delete S.splitDrafts[tid];
          if (res?.snapshot) core.setSnapshot(res.snapshot);
          core?.refreshTaskReqModal?.(true);
          if (closeAfter) closeTaskSplitModal();
          if (core?.ui?.activePanel === 'split' && tid === S.splitTaskId) {
            S.splitItems = [];
            S.splitProposal = null;
            S.splitHistory = [];
            S.splitExtraPrompt = '';
            advanceToNextSplitTask(tid);
          } else if (core?.ui?.activePanel === 'split') {
            renderSplitWorkbenchPanel($('#mainStage'));
          }
          if (res?.warning) {
            toast(res.warning, 'warn');
          } else {
            toast(note
              ? `已标记「不拆」、转派给 ${assigneeName || assigneeId} 并同步发布云效评论`
              : `已标记「不拆」并转派给 ${assigneeName || assigneeId}`);
          }
        } catch (err) {
          toast('不拆并转派失败：' + errMsg(err), 'warn');
        }
      }, '转派中…');
      return;
    }
    const splitReviewedBtn = target.closest('[data-sm-split-reviewed]');
    if (splitReviewedBtn) {
      const tid = splitReviewedBtn.dataset.smSplitReviewed;
      const reviewed = splitReviewedBtn.dataset.smReviewed === '1';
      const note = splitReviewedBtn.dataset.smReviewedNote || '';
      const closeAfter = splitReviewedBtn.dataset.smCloseAfter === '1';
      if (tid) {
        await runGuarded('sm:splitRev:' + tid, splitReviewedBtn, async () => {
          try {
            const res = await callBackend('setTaskSplitReviewed', { taskId: tid, reviewed, note });
            if (reviewed) {
              if (S.splitDraftSyncTimers[tid]) {
                clearTimeout(S.splitDraftSyncTimers[tid]);
                delete S.splitDraftSyncTimers[tid];
              }
              delete S.splitDrafts[tid];
            }
            if (res?.snapshot) core.setSnapshot(res.snapshot);
            core?.refreshTaskReqModal?.(true);
            if (closeAfter) closeTaskSplitModal();
            if (core?.ui?.activePanel === 'split' && reviewed && tid === S.splitTaskId) {
              S.splitItems = [];
              S.splitProposal = null;
              S.splitHistory = [];
              S.splitExtraPrompt = '';
              advanceToNextSplitTask(tid);
            } else if (core?.ui?.activePanel === 'split') {
              renderSplitWorkbenchPanel($('#mainStage'));
            }
            toast(reviewed ? '已标记「不拆」（直接使用原需求单，可随时撤销）' : '已撤销「不拆」标记，恢复为未拆分');
          } catch (err) {
            toast('更新拆单标记失败：' + errMsg(err), 'warn');
          }
        });
      }
      return;
    }
    const splitRemoveBtn = target.closest('[data-sm-split-remove]');
    if (splitRemoveBtn) {
      const childId = splitRemoveBtn.dataset.smSplitRemove;
      const parentId = splitRemoveBtn.dataset.smSplitParent;
      if (childId && parentId) {
        await runGuarded('sm:rmSplit:' + childId, splitRemoveBtn, async () => {
          try {
            const res = await callBackend('removeSplitChild', { taskId: parentId, childId });
            if (res?.snapshot) core.setSnapshot(res.snapshot);
            core?.refreshTaskReqModal?.(true);
            if (core?.ui?.activePanel === 'split' && parentId === S.splitTaskId) {
              renderSplitWorkbenchPanel($('#mainStage'), { panes: 'mid' });
            }
            toast('已移除该条拆分子单记录');
          } catch (err) {
            toast('移除失败：' + errMsg(err), 'warn');
          }
        });
      }
      return;
    }
    // Split Workbench navigation & queue controls
    if (target.closest('[data-sm-swb-stop]')) {
      const cancelBtn = target.closest('[data-sm-swb-cancel]');
      if (cancelBtn) {
        const cid = cancelBtn.dataset.smSwbCancel;
        if (cid) {
          if (!S._splitCancelling) S._splitCancelling = Object.create(null);
          if (S._splitCancelling[cid]) return;
          S._splitCancelling[cid] = true;
          cancelBtn.disabled = true;
          cancelBtn.textContent = '停止中…';
          callBackend('cancelSplitJob', { taskId: cid }).then(r => {
            if (r?.job && r.job.taskId === cid) {
              setBoundedCache(S.splitFullJobsById, cid, r.job, 40);
              if (S.splitTaskId === cid) hydrateSplitStateFromFullJob(r.job);
            }
            if (Array.isArray(r?.jobs)) onSplitJobsEvent({ taskId: cid, jobs: r.jobs });
            toast('已停止本轮拆单');
          }).catch(err => toast('停止失败：' + errMsg(err), 'warn')).finally(() => {
            if (S._splitCancelling) delete S._splitCancelling[cid];
            if (C()?.ui?.activePanel === 'split') renderSplitWorkbenchPanel($('#mainStage'), { panes: 'left-right' });
          });
        }
        return;
      }
      const retryBtn = target.closest('[data-sm-swb-retry]');
      if (retryBtn) {
        const rid = retryBtn.dataset.smSwbRetry;
        if (rid) {
          if (!S._splitRetrying) S._splitRetrying = Object.create(null);
          if (S._splitRetrying[rid]) return;
          S._splitRetrying[rid] = true;
          retryBtn.disabled = true;
          callBackend('retrySplitJob', { taskId: rid }).then(r => {
            if (Array.isArray(r?.jobs)) onSplitJobsEvent({ taskId: rid, jobs: r.jobs });
            toast('已重新发起后台拆单');
          }).catch(err => toast('重试失败：' + errMsg(err), 'warn')).finally(() => {
            if (S._splitRetrying) delete S._splitRetrying[rid];
            if (retryBtn.isConnected) retryBtn.disabled = false;
          });
        }
        return;
      }
      const postponeStopBtn = target.closest('[data-sm-swb-postpone]');
      if (postponeStopBtn) {
        const tid = postponeStopBtn.dataset.smSwbPostpone;
        if (tid && typeof C()?.postponeOverdueTasks === 'function') {
          void C().postponeOverdueTasks([tid], {
            onAfterUpdate: () => {
              if (C()?.ui?.activePanel === 'split') {
                renderSplitWorkbenchPanel($('#mainStage'), { panes: 'left' });
                if (tid === S.splitTaskId) renderSplitWorkbenchPanel($('#mainStage'), { panes: 'mid' });
              }
            },
          });
        }
        return;
      }
      const dismissBtn = target.closest('[data-sm-swb-dismiss]');
      if (dismissBtn) {
        const did = dismissBtn.dataset.smSwbDismiss;
        if (did) {
          delete S.splitFullJobsById[did];
          if (did === S.splitTaskId) S.splitError = '';
          callBackend('dismissSplitJob', { taskId: did }).then(r => {
            onSplitJobsEvent({ taskId: did, jobs: Array.isArray(r?.jobs) ? r.jobs : [] });
            if (did === S.splitTaskId) renderTaskSplitModal();
          }).catch(() => {});
        }
        return;
      }
      return;
    }
    const swbCancelInline = target.closest('[data-sm-swb-cancel]');
    if (swbCancelInline) {
      const cid = swbCancelInline.dataset.smSwbCancel;
      if (cid) {
        if (!S._splitCancelling) S._splitCancelling = Object.create(null);
        if (S._splitCancelling[cid]) return;
        S._splitCancelling[cid] = true;
        swbCancelInline.disabled = true;
        swbCancelInline.textContent = '停止中…';
        callBackend('cancelSplitJob', { taskId: cid }).then(r => {
          if (r?.job && r.job.taskId === cid) {
            setBoundedCache(S.splitFullJobsById, cid, r.job, 40);
            if (S.splitTaskId === cid) hydrateSplitStateFromFullJob(r.job);
          }
          if (Array.isArray(r?.jobs)) onSplitJobsEvent({ taskId: cid, jobs: r.jobs });
          toast('已停止本轮拆单');
        }).catch(err => toast('停止失败：' + errMsg(err), 'warn')).finally(() => {
          if (S._splitCancelling) delete S._splitCancelling[cid];
          if (C()?.ui?.activePanel === 'split') renderSplitWorkbenchPanel($('#mainStage'), { panes: 'left-right' });
        });
      }
      return;
    }
    const swbRetryInline = target.closest('[data-sm-swb-retry]');
    if (swbRetryInline) {
      const rid = swbRetryInline.dataset.smSwbRetry;
      if (rid) {
        if (!S._splitRetrying) S._splitRetrying = Object.create(null);
        if (S._splitRetrying[rid]) return;
        S._splitRetrying[rid] = true;
        swbRetryInline.disabled = true;
        callBackend('retrySplitJob', { taskId: rid }).then(r => {
          if (Array.isArray(r?.jobs)) onSplitJobsEvent({ taskId: rid, jobs: r.jobs });
          toast('已重新发起后台拆单');
        }).catch(err => toast('重试失败：' + errMsg(err), 'warn')).finally(() => {
          if (S._splitRetrying) delete S._splitRetrying[rid];
          if (swbRetryInline.isConnected) swbRetryInline.disabled = false;
        });
      }
      return;
    }
    const swbDismissInline = target.closest('[data-sm-swb-dismiss]');
    if (swbDismissInline) {
      const did = swbDismissInline.dataset.smSwbDismiss;
      if (did) {
        delete S.splitFullJobsById[did];
        if (did === S.splitTaskId) S.splitError = '';
        callBackend('dismissSplitJob', { taskId: did }).then(r => {
          onSplitJobsEvent({ taskId: did, jobs: Array.isArray(r?.jobs) ? r.jobs : [] });
          if (did === S.splitTaskId) renderTaskSplitModal();
        }).catch(() => {});
      }
      return;
    }
    const swbToggleGrpBtn = target.closest('[data-sm-swb-toggle-grp]')
      || (!target.closest('.sb-group-acts') && target.closest('.sm-swb-group > .sb-group-hd'));
    if (swbToggleGrpBtn) {
      const gKey = swbToggleGrpBtn.dataset.smSwbToggleGrp
        || swbToggleGrpBtn.closest('.sm-swb-group')?.dataset?.smSwbGroup
        || '';
      if (gKey) {
        const wasStuck = Boolean(swbToggleGrpBtn.closest('.sb-group-hd')?.classList?.contains('is-stuck'));
        if (S.splitWbCollapsedGroups.has(gKey)) S.splitWbCollapsedGroups.delete(gKey);
        else S.splitWbCollapsedGroups.add(gKey);
        try { localStorage.setItem('starhelm_pref_swb_collapsed', JSON.stringify([...S.splitWbCollapsedGroups])); } catch {}
        renderSplitWorkbenchPanel($('#mainStage'), { panes: 'left' });
        if (wasStuck) {
          const nextHd = document.querySelector(`.sm-swb-left-list .sm-swb-group[data-sm-swb-group="${CSS.escape(gKey)}"] > .sb-group-hd`);
          if (nextHd) nextHd.scrollIntoView({ block: 'nearest' });
        }
        syncSwbStickyHeaders(document.querySelector('.sm-swb-left-list'));
      }
      return;
    }
    const swbPostponeBtn = target.closest('[data-sm-swb-postpone]');
    if (swbPostponeBtn) {
      const tid = swbPostponeBtn.dataset.smSwbPostpone;
      if (tid && typeof C()?.postponeOverdueTasks === 'function') {
        void C().postponeOverdueTasks([tid], {
          onAfterUpdate: () => {
            if (C()?.ui?.activePanel === 'split') {
              renderSplitWorkbenchPanel($('#mainStage'), { panes: 'left' });
              if (tid === S.splitTaskId) renderSplitWorkbenchPanel($('#mainStage'), { panes: 'mid' });
            }
          },
        });
      }
      return;
    }
    const swbPostponeGrpBtn = target.closest('[data-sm-swb-postpone-grp]');
    if (swbPostponeGrpBtn) {
      const gKey = swbPostponeGrpBtn.dataset.smSwbPostponeGrp;
      const info = S._swbGroupOverdueMap?.[gKey];
      if (info?.ids?.length && typeof C()?.postponeOverdueTasks === 'function') {
        void C().postponeOverdueTasks(info.ids, {
          scopeLabel: info.title,
          onAfterUpdate: () => {
            if (C()?.ui?.activePanel === 'split') {
              renderSplitWorkbenchPanel($('#mainStage'), { panes: 'left' });
              if (info.ids.includes(S.splitTaskId)) renderSplitWorkbenchPanel($('#mainStage'), { panes: 'mid' });
            }
          },
        });
      }
      return;
    }
    const swbGrpSelBtn = target.closest('[data-sm-swb-grp-sel]');
    if (swbGrpSelBtn) {
      const gKey = swbGrpSelBtn.dataset.smSwbGrpSel;
      const ids = (S._swbGroupCheckIds && S._swbGroupCheckIds[gKey]) || [];
      if (ids.length) {
        const allOn = ids.every(id => S.splitWbSelected.has(id));
        for (const id of ids) {
          if (allOn) S.splitWbSelected.delete(id);
          else S.splitWbSelected.add(id);
        }
        renderSplitWorkbenchPanel($('#mainStage'), { panes: 'left' });
      }
      return;
    }
    const swbTabBtn = target.closest('[data-sm-swb-tab]');
    if (swbTabBtn) {
      S.splitWbTab = swbTabBtn.dataset.smSwbTab || 'unsplit';
      renderSplitWorkbenchPanel($('#mainStage'), { panes: 'left' });
      return;
    }
    const swbOrigTabBtn = target.closest('[data-sm-swb-orig-tab]');
    if (swbOrigTabBtn) {
      S.splitWbOrigTab = swbOrigTabBtn.dataset.smSwbOrigTab || 'desc';
      renderSplitWorkbenchPanel($('#mainStage'), { panes: 'mid' });
      return;
    }
    if (target.closest('[data-sm-swb-compact-orig]')) {
      S.splitWbCompactOrigOpen = !S.splitWbCompactOrigOpen;
      const rootEl = $('#mainStage .sm-swb-root');
      if (rootEl) rootEl.classList.toggle('is-compact-orig-open', S.splitWbCompactOrigOpen);
      const btn = $('#mainStage [data-sm-swb-compact-orig]');
      if (btn) btn.classList.toggle('active', S.splitWbCompactOrigOpen);
      return;
    }
    if (target.closest('[data-sm-swb-toggle-orig]')) {
      if (S.splitWbCompactOrigOpen && window.innerWidth <= 1040) {
        S.splitWbCompactOrigOpen = false;
        const rootEl = $('#mainStage .sm-swb-root');
        if (rootEl) rootEl.classList.remove('is-compact-orig-open');
        const btn = $('#mainStage [data-sm-swb-compact-orig]');
        if (btn) btn.classList.remove('active');
        return;
      }
      S.splitWbShowOriginal = !S.splitWbShowOriginal;
      try { localStorage.setItem('starhelm_pref_split_show_orig', S.splitWbShowOriginal ? '1' : '0'); } catch {}
      renderSplitWorkbenchPanel($('#mainStage'), { panes: 'all' });
      return;
    }
    if (target.closest('[data-sm-swb-clear-sel]')) {
      S.splitWbSelected.clear();
      renderSplitWorkbenchPanel($('#mainStage'), { panes: 'left' });
      return;
    }
    const swbBatchBtn = target.closest('[data-sm-swb-batch-start]');
    if (swbBatchBtn) {
      await runBatchSplitLaunch(swbBatchBtn);
      return;
    }
    const swbMergeBtn = target.closest('[data-sm-swb-merge-start]');
    if (swbMergeBtn) {
      const visibleSel = Array.isArray(S._swbVisibleSelectedIds) ? S._swbVisibleSelectedIds : [...S.splitWbSelected];
      const selIds = visibleSel.filter(id => S.splitWbSelected.has(id) && Boolean(getTaskById(id)));
      if (selIds.length < 2) {
        toast('请至少勾选 2 条当前列表中的关联需求进行合并拆单', 'warn');
        return;
      }
      // Prefer a Yunxiao task as primary so created Yunxiao subtasks link cleanly to it.
      const primaryId = selIds.find(id => getTaskById(id)?.source === 'yunxiao') || selIds[0];
      const secondaryIds = selIds.filter(id => id !== primaryId);
      S.splitWbSelected.clear();
      selectSplitWorkbenchTask(primaryId, { skipJobFetch: true });
      S.splitMergedTaskIds = secondaryIds;
      saveSplitDraftForCurrentTask(false);
      renderSplitWorkbenchPanel($('#mainStage'), { panes: 'left-right' });
      toast(`已合并 ${selIds.length} 条需求，补充要求后点「开始 AI 拆单」即可统一拆解`);
      setTimeout(() => $('#smSplitExtraPrompt')?.focus(), 30);
      return;
    }
    const unmergeBtn = target.closest('[data-sm-split-unmerge]');
    if (unmergeBtn) {
      const rmId = unmergeBtn.dataset.smSplitUnmerge;
      if (rmId && Array.isArray(S.splitMergedTaskIds)) {
        S.splitMergedTaskIds = S.splitMergedTaskIds.filter(id => id !== rmId);
        if (S.splitProposal?.mergedTasks) {
          S.splitProposal.mergedTasks = S.splitProposal.mergedTasks.filter(m => m.id !== rmId);
        }
        saveSplitDraftForCurrentTask(false);
        if (S.splitTaskId && S.splitJobsById[S.splitTaskId]?.status === 'ready') {
          callBackend('updateSplitJobDraft', {
            taskId: S.splitTaskId,
            patch: { mergedTaskIds: [...S.splitMergedTaskIds], hasMergedTaskIds: true },
          }).catch(() => {});
        }
        renderTaskSplitModal();
      }
      return;
    }
    const addMergeBtn = target.closest('[data-sm-split-add-merge]');
    if (addMergeBtn) {
      const addId = addMergeBtn.dataset.smSplitAddMerge;
      if (addId && addId !== S.splitTaskId) {
        const cur = Array.isArray(S.splitMergedTaskIds) ? S.splitMergedTaskIds : [];
        if (!cur.includes(addId)) {
          S.splitMergedTaskIds = [...cur, addId];
          saveSplitDraftForCurrentTask(false);
          if (S.splitTaskId && S.splitJobsById[S.splitTaskId]?.status === 'ready') {
            callBackend('updateSplitJobDraft', {
              taskId: S.splitTaskId,
              patch: { mergedTaskIds: [...S.splitMergedTaskIds], hasMergedTaskIds: true },
            }).catch(() => {});
          }
          toast('已加入合并拆单，可点击「开始 AI 拆单」或「追问调整」统一拆分');
          renderTaskSplitModal();
        }
      }
      return;
    }
    if (target.closest('[data-sm-swb-clear-done]')) {
      callBackend('clearFinishedSplitJobs', {}).then(r => {
        onSplitJobsEvent({ taskId: '', jobs: Array.isArray(r?.jobs) ? r.jobs : [] });
        toast(`已清理 ${Number(r?.removed || 0)} 条已完成记录`);
      }).catch(() => {});
      return;
    }
    if (target.closest('[data-sm-swb-stop], [data-quick-due-btn], [data-quick-prio-btn], [data-pin-task], [data-postpone-task]')) {
      return;
    }
    const swbSelectRow = target.closest('[data-sm-swb-select]');
    if (swbSelectRow) {
      const tid = swbSelectRow.dataset.smSwbSelect;
      if (tid) selectSplitWorkbenchTask(tid);
      return;
    }

    const clearDefBtn = target.closest('[data-sm-split-clear-def]');
    if (clearDefBtn) {
      const roleKey = clearDefBtn.dataset.smSplitClearDef;
      if (roleKey) {
        try {
          const res = await callBackend('clearSplitRoleAssignee', { role: roleKey });
          if (res?.snapshot) core.setSnapshot(res.snapshot);
          if (S.splitProposal?.savedRoleAssignees) {
            delete S.splitProposal.savedRoleAssignees[roleKey];
          }
          renderTaskSplitModal();
          toast('已清除该角色的默认负责人记忆');
        } catch (err) {
          toast('清除失败：' + errMsg(err), 'warn');
        }
      }
      return;
    }
    const lockRoleBtn = target.closest('[data-sm-split-lock-role]');
    if (lockRoleBtn) {
      const rKey = lockRoleBtn.dataset.smSplitLockRole;
      if (rKey) {
        const idx = (S.splitLockedRoles || []).indexOf(rKey);
        if (idx >= 0) S.splitLockedRoles.splice(idx, 1);
        else S.splitLockedRoles.push(rKey);
        saveSplitDraftForCurrentTask();
        renderTaskSplitModal();
      }
      return;
    }
    if (target.closest('[data-sm-split-lock-clear]')) {
      S.splitLockedRoles = [];
      saveSplitDraftForCurrentTask();
      renderTaskSplitModal();
      return;
    }
    if (target.closest('[data-sm-split-manage-roles]')) {
      S.splitRolesManageOpen = !S.splitRolesManageOpen;
      S.splitRoleTonePopIdx = -1;
      if (S.splitRolesManageOpen) {
        S.splitRulesOpen = false;
        closeSplitMembersModal();
        S.splitHandoffOpen = false;
        S.splitRolesDraft = getSplitRoleOptions().map(r => ({
          id: r.value,
          label: r.label,
          ownerScope: r.owner,
          tone: r.tone,
        }));
      }
      renderTaskSplitModal();
      return;
    }
    if (target.closest('[data-sm-split-roles-close]')) {
      S.splitRolesManageOpen = false;
      S.splitRoleTonePopIdx = -1;
      renderTaskSplitModal();
      return;
    }
    const swatchTrigger = target.closest('[data-sm-split-role-swatch]');
    if (swatchTrigger) {
      const rIdx = Number(swatchTrigger.dataset.smSplitRoleSwatch);
      S.splitRoleTonePopIdx = S.splitRoleTonePopIdx === rIdx ? -1 : rIdx;
      renderTaskSplitModal();
      return;
    }
    if (target.closest('[data-sm-split-roles-add]')) {
      S.splitRolesDraft = Array.isArray(S.splitRolesDraft) ? S.splitRolesDraft : [];
      if (S.splitRolesDraft.length >= 24) {
        toast('最多支持 24 个拆单端', 'warn');
        return;
      }
      const nextTone = SPLIT_ROLE_TONES[S.splitRolesDraft.length % SPLIT_ROLE_TONES.length];
      S.splitRolesDraft.push({ id: '', label: '', ownerScope: 'other', tone: nextTone });
      S.splitRoleTonePopIdx = -1;
      renderTaskSplitModal();
      const listEl = $('.sm-split-roles-mgr-list');
      if (listEl) listEl.scrollTop = listEl.scrollHeight;
      const inps = $$('[data-sm-split-role-draft-lbl]');
      if (inps.length) inps[inps.length - 1].focus();
      return;
    }
    const toneBtn = target.closest('[data-sm-split-role-tone]');
    if (toneBtn) {
      const [idxStr, tn] = String(toneBtn.dataset.smSplitRoleTone || '').split(':');
      const rIdx = Number(idxStr);
      if (S.splitRolesDraft?.[rIdx] && SPLIT_ROLE_TONES.includes(tn)) {
        S.splitRolesDraft[rIdx].tone = tn;
        S.splitRoleTonePopIdx = -1;
        renderTaskSplitModal();
      }
      return;
    }
    const moveRoleBtn = target.closest('[data-sm-split-role-move]');
    if (moveRoleBtn) {
      const [dir, idxStr] = String(moveRoleBtn.dataset.smSplitRoleMove || '').split(':');
      const rIdx = Number(idxStr);
      const list = S.splitRolesDraft || [];
      const to = dir === 'up' ? rIdx - 1 : rIdx + 1;
      if (rIdx >= 0 && to >= 0 && to < list.length) {
        const tmp = list[rIdx];
        list[rIdx] = list[to];
        list[to] = tmp;
        S.splitRoleTonePopIdx = -1;
        renderTaskSplitModal();
      }
      return;
    }
    const delRoleBtn = target.closest('[data-sm-split-role-del]');
    if (delRoleBtn) {
      const rIdx = Number(delRoleBtn.dataset.smSplitRoleDel);
      if (Array.isArray(S.splitRolesDraft) && S.splitRolesDraft.length > 1 && rIdx >= 0 && rIdx < S.splitRolesDraft.length) {
        S.splitRolesDraft.splice(rIdx, 1);
        S.splitRoleTonePopIdx = -1;
        renderTaskSplitModal();
      }
      return;
    }
    const resetRolesBtn = target.closest('[data-sm-split-roles-reset]');
    if (resetRolesBtn) {
      const curSig = JSON.stringify((S.splitRolesDraft || []).map(r => [r.id, r.label, r.ownerScope, r.tone]));
      const defSig = JSON.stringify(DEFAULT_SPLIT_ROLE_OPTIONS.map(r => [r.value, r.label, r.owner, r.tone]));
      if (curSig !== defSig) {
        const confirmed = window.StarHelmCore?.openConfirmDialog
          ? await window.StarHelmCore.openConfirmDialog({
            title: '恢复默认拆单端',
            message: '恢复为内置 6 个默认拆单端？当前自定义的拆单端配置将被替换。',
            confirmText: '确认恢复',
            cancelText: '取消',
          })
          : false;
        if (!confirmed) return;
      }
      S.splitRolesDraft = DEFAULT_SPLIT_ROLE_OPTIONS.map(r => ({
        id: r.value,
        label: r.label,
        ownerScope: r.owner,
        tone: r.tone,
      }));
      S.splitRoleTonePopIdx = -1;
      renderTaskSplitModal();
      return;
    }
    const saveRolesBtn = target.closest('[data-sm-split-roles-save]');
    if (saveRolesBtn) {
      const cleaned = (S.splitRolesDraft || [])
        .map(r => ({
          id: String(r.id || '').trim(),
          label: String(r.label || '').trim(),
          ownerScope: r.ownerScope === 'self' ? 'self' : 'other',
          tone: String(r.tone || 'other').trim(),
        }))
        .filter(r => r.label);
      if (!cleaned.length) {
        toast('请至少保留一个有效拆单端', 'warn');
        return;
      }
      await runGuarded('sm:saveSplitRoles', saveRolesBtn, async () => {
        try {
          const res = await callBackend('saveSplitRoles', { roles: cleaned });
          const savedList = Array.isArray(res?.splitRoles) ? res.splitRoles : cleaned;
          const validIds = new Set(savedList.map(r => String(r.id || '').toLowerCase()));
          if (S.splitProposal) {
            S.splitProposal.splitRoles = savedList;
            if (Array.isArray(res?.snapshot?.settings?.splitMemberProfiles)) {
              S.splitProposal.splitMemberProfiles = res.snapshot.settings.splitMemberProfiles;
            }
          }
          S.splitLockedRoles = (S.splitLockedRoles || []).filter(id => validIds.has(String(id).toLowerCase()));
          Object.values(S.splitDrafts || {}).forEach(d => {
            if (d && Array.isArray(d.lockedRoles)) {
              d.lockedRoles = d.lockedRoles.filter(id => validIds.has(String(id).toLowerCase()));
            }
          });
          S.splitRolesManageOpen = false;
          S.splitRoleTonePopIdx = -1;
          saveSplitDraftForCurrentTask();
          if (res?.snapshot?.settings) {
            S.splitMetaSnapSig = JSON.stringify({
              r: res.snapshot.settings.splitRoles || null,
              m: res.snapshot.settings.splitMemberProfiles || [],
            });
          }
          if (res?.snapshot) core.setSnapshot(res.snapshot);
          toast('已保存拆单端配置');
          renderTaskSplitModal();
        } catch (err) {
          toast('保存拆单端失败：' + errMsg(err), 'warn');
        }
      }, '保存中…');
      return;
    }
    if (target.closest('[data-sm-split-pick-file]')) {
      $('#smSplitFilePicker')?.click();
      return;
    }
    const rmFileBtn = target.closest('[data-sm-split-rm-file]');
    if (rmFileBtn) {
      const fIdx = Number(rmFileBtn.dataset.smSplitRmFile);
      if (fIdx >= 0 && fIdx < (S.splitFiles || []).length) {
        const [removed] = S.splitFiles.splice(fIdx, 1);
        if (removed?.storedPath) {
          S.splitRemovedFilePaths = S.splitRemovedFilePaths || [];
          S.splitRemovedFilePaths.push(removed.storedPath);
        }
        saveSplitDraftForCurrentTask();
        renderTaskSplitModal();
      }
      return;
    }
    if (target.closest('[data-sm-split-toggle-chips]')) {
      S.splitRefineChipsOpen = !S.splitRefineChipsOpen;
      renderTaskSplitModal();
      return;
    }
    if (target.closest('[data-sm-split-toggle-adv]')) {
      S.splitAdvConfigOpen = !S.splitAdvConfigOpen;
      renderTaskSplitModal();
      return;
    }
    if (target.closest('[data-sm-split-toggle-cfg]')) {
      S.splitConfigExpanded = !S.splitConfigExpanded;
      renderTaskSplitModal();
      return;
    }
    if (target.closest('[data-sm-split-toggle-rules]')) {
      S.splitRulesOpen = !S.splitRulesOpen;
      if (S.splitRulesOpen) {
        S.splitRolesManageOpen = false;
        S.splitRoleTonePopIdx = -1;
        closeSplitMembersModal();
        S.splitHandoffOpen = false;
      }
      renderTaskSplitModal();
      return;
    }
    if (target.closest('[data-sm-split-toggle-members]')) {
      document.querySelectorAll('.toast').forEach(el => el.remove());
      S.splitMembersOpen = !S.splitMembersOpen;
      if (S.splitMembersOpen) {
        S.splitRolesManageOpen = false;
        S.splitRoleTonePopIdx = -1;
        S.splitRulesOpen = false;
        S.splitHandoffOpen = false;
        S.splitMembersSearch = '';
        S.splitMembersRoleFilter = 'all';
        S.splitMembersIncompleteIdx = -1;
        S.splitMembersDraft = getSplitMemberProfiles().map(p => ({
          id: String(p.id || ''),
          name: String(p.name || ''),
          roles: Array.isArray(p.roles) ? [...p.roles] : [],
          responsibility: String(p.responsibility || ''),
        }));
        renderSplitMembersModal();
        setTimeout(() => $('#splitMembersModal [data-sm-split-member-search]')?.focus(), 20);
      } else {
        closeSplitMembersModal();
      }
      renderTaskSplitModal();
      return;
    }
    if (target.closest('[data-sm-split-members-close]')) {
      closeSplitMembersModal();
      renderTaskSplitModal();
      return;
    }
    if (target.closest('[data-sm-split-members-bind-all]')) {
      const members = Array.isArray(S.splitProposal?.members) ? S.splitProposal.members : [];
      const yxByName = new Map();
      members.forEach(m => {
        const nm = String(m?.name || '').trim().toLowerCase();
        if (nm && m.id && !yxByName.has(nm)) yxByName.set(nm, m);
      });
      let boundNow = 0;
      (S.splitMembersDraft || []).forEach(d => {
        if (!String(d?.id || '').trim() && d?.name) {
          const hit = yxByName.get(String(d.name).trim().toLowerCase());
          if (hit?.id) {
            d.id = hit.id;
            boundNow++;
          }
        }
      });
      renderSplitMembersModal();
      if (boundNow > 0) toast(`已关联 ${boundNow} 位成员的云效账号，请点击「保存分工」生效`);
      return;
    }
    const quickMemBtn = target.closest('[data-sm-split-member-quick]');
    if (quickMemBtn) {
      S.splitMembersDraft = Array.isArray(S.splitMembersDraft) ? S.splitMembersDraft : [];
      if (S.splitMembersDraft.length >= 60) {
        toast('最多支持 60 条成员分工', 'warn');
        return;
      }
      const uid = String(quickMemBtn.dataset.smSplitMemberQuick || '').trim();
      const qname = String(quickMemBtn.dataset.smSplitMemberQname || uid).trim();
      if (uid || qname) {
        S.splitMembersDraft.push({ id: uid, name: qname, roles: [], responsibility: '' });
        S.splitMembersSearch = '';
        S.splitMembersRoleFilter = 'all';
        S.splitMembersIncompleteIdx = -1;
        renderSplitMembersModal({ scrollToBottom: true });
        const resps = $$('#splitMembersModal [data-sm-split-member-resp]');
        if (resps.length) resps[resps.length - 1].focus();
      }
      return;
    }
    const memFilterBtn = target.closest('[data-sm-split-member-filter]');
    if (memFilterBtn) {
      S.splitMembersRoleFilter = memFilterBtn.dataset.smSplitMemberFilter || 'all';
      renderSplitMembersModal();
      return;
    }
    const memBindBtn = target.closest('[data-sm-split-member-bind]');
    if (memBindBtn) {
      const raw = String(memBindBtn.dataset.smSplitMemberBind || '');
      const sep = raw.indexOf(':');
      if (sep > 0) {
        const mIdx = Number(raw.slice(0, sep));
        const uid = raw.slice(sep + 1).trim();
        if (S.splitMembersDraft?.[mIdx] && uid) {
          S.splitMembersDraft[mIdx].id = uid;
          renderSplitMembersModal();
        }
      }
      return;
    }
    if (target.closest('[data-sm-split-member-add]')) {
      S.splitMembersDraft = Array.isArray(S.splitMembersDraft) ? S.splitMembersDraft : [];
      if (S.splitMembersDraft.length >= 60) {
        toast('最多支持 60 条成员分工', 'warn');
        return;
      }
      const qSeed = String(S.splitMembersSearch || '').trim();
      const qLow = qSeed.toLowerCase();
      if (qLow) {
        const dupIdx = S.splitMembersDraft.findIndex(
          d => String(d?.name || '').trim().toLowerCase() === qLow || String(d?.id || '').trim().toLowerCase() === qLow,
        );
        if (dupIdx >= 0) {
          S.splitMembersSearch = '';
          S.splitMembersRoleFilter = 'all';
          renderSplitMembersModal();
          $(`#splitMembersModal [data-sm-split-member-resp="${dupIdx}"]`)?.focus();
          toast(`「${qSeed}」已在成员分工列表中`);
          return;
        }
      }
      const matchYx = qLow
        ? (S.splitProposal?.members || []).find(m => m && m.id && String(m.name || '').trim().toLowerCase() === qLow)
        : null;
      S.splitMembersDraft.push({
        id: matchYx ? matchYx.id : '',
        name: matchYx ? matchYx.name : qSeed,
        roles: [],
        responsibility: '',
      });
      S.splitMembersSearch = '';
      S.splitMembersRoleFilter = 'all';
      S.splitMembersIncompleteIdx = -1;
      renderSplitMembersModal({ scrollToBottom: true });
      const focusTarget = qSeed ? $$('#splitMembersModal [data-sm-split-member-resp]') : $$('#splitMembersModal [data-sm-split-member-name]');
      if (focusTarget.length) focusTarget[focusTarget.length - 1].focus();
      return;
    }
    const memRolesExpBtn = target.closest('[data-sm-split-member-roles-expand]');
    if (memRolesExpBtn) {
      const mIdx = Number(memRolesExpBtn.dataset.smSplitMemberRolesExpand);
      S.splitMembersRolesOpenIdx = S.splitMembersRolesOpenIdx === mIdx ? -1 : mIdx;
      renderSplitMembersModal();
      return;
    }
    const memRoleBtn = target.closest('[data-sm-split-member-role]');
    if (memRoleBtn) {
      const [idxStr, rk] = String(memRoleBtn.dataset.smSplitMemberRole || '').split(':');
      const mIdx = Number(idxStr);
      const item = S.splitMembersDraft?.[mIdx];
      if (item && rk) {
        item.roles = Array.isArray(item.roles) ? item.roles : [];
        const pos = item.roles.indexOf(rk);
        if (pos >= 0) item.roles.splice(pos, 1);
        else item.roles.push(rk);
        if (S.splitMembersIncompleteIdx === mIdx) S.splitMembersIncompleteIdx = -1;
        renderSplitMembersModal();
      }
      return;
    }
    const memDelBtn = target.closest('[data-sm-split-member-del]');
    if (memDelBtn) {
      const mIdx = Number(memDelBtn.dataset.smSplitMemberDel);
      if (Array.isArray(S.splitMembersDraft) && mIdx >= 0 && mIdx < S.splitMembersDraft.length) {
        S.splitMembersDraft.splice(mIdx, 1);
        S.splitMembersIncompleteIdx = -1;
        if (S.splitMembersRolesOpenIdx === mIdx) S.splitMembersRolesOpenIdx = -1;
        else if (S.splitMembersRolesOpenIdx > mIdx) S.splitMembersRolesOpenIdx--;
        renderSplitMembersModal();
      }
      return;
    }
    const saveMembersBtn = target.closest('[data-sm-split-members-save]');
    if (saveMembersBtn) {
      const rawDraft = Array.isArray(S.splitMembersDraft) ? S.splitMembersDraft : [];
      const noNameIdx = rawDraft.findIndex(p => {
        const hasIdentity = Boolean(String(p?.name || '').trim() || String(p?.id || '').trim());
        const hasRoles = Array.isArray(p?.roles) && p.roles.filter(Boolean).length > 0;
        const hasResp = Boolean(String(p?.responsibility || '').trim());
        return !hasIdentity && (hasRoles || hasResp);
      });
      if (noNameIdx >= 0) {
        S.splitMembersIncompleteIdx = noNameIdx;
        S.splitMembersRoleFilter = 'all';
        S.splitMembersSearch = '';
        renderSplitMembersModal();
        toast('请填写成员姓名', 'warn');
        $(`#splitMembersModal [data-sm-split-member-name="${noNameIdx}"]`)?.focus();
        return;
      }
      const badIdx = rawDraft.findIndex(p => {
        const hasIdentity = Boolean(String(p?.name || '').trim() || String(p?.id || '').trim());
        const hasRoles = Array.isArray(p?.roles) && p.roles.filter(Boolean).length > 0;
        const hasResp = Boolean(String(p?.responsibility || '').trim());
        return hasIdentity && !hasRoles && !hasResp;
      });
      if (badIdx >= 0) {
        S.splitMembersIncompleteIdx = badIdx;
        S.splitMembersRoleFilter = 'all';
        S.splitMembersSearch = '';
        renderSplitMembersModal();
        const who = String(rawDraft[badIdx]?.name || rawDraft[badIdx]?.id || '该成员').trim();
        toast(`请为「${who}」勾选负责端或填写职责说明`, 'warn');
        $(`#splitMembersModal [data-sm-split-member-resp="${badIdx}"]`)?.focus();
        return;
      }
      const cleaned = rawDraft
        .map(p => ({
          id: String(p.id || '').trim(),
          name: String(p.name || '').trim(),
          roles: Array.isArray(p.roles) ? p.roles.filter(Boolean) : [],
          responsibility: String(p.responsibility || '').trim(),
        }))
        .filter(p => (p.name || p.id) && (p.responsibility || p.roles.length > 0));
      await runGuarded('sm:saveSplitMembers', saveMembersBtn, async () => {
        try {
          const res = await callBackend('saveSplitMemberProfiles', { profiles: cleaned });
          const savedList = Array.isArray(res?.splitMemberProfiles) ? res.splitMemberProfiles : cleaned;
          if (S.splitProposal) S.splitProposal.splitMemberProfiles = savedList;
          closeSplitMembersModal();
          S.splitHandoffOpen = false;
          if (res?.snapshot?.settings) {
            S.splitMetaSnapSig = JSON.stringify({
              r: res.snapshot.settings.splitRoles || null,
              m: res.snapshot.settings.splitMemberProfiles || [],
            });
          }
          if (res?.snapshot) core.setSnapshot(res.snapshot);
          toast(savedList.length ? `已保存 ${savedList.length} 条成员分工` : '已清空成员分工');
          renderTaskSplitModal();
        } catch (err) {
          toast('保存成员分工失败：' + errMsg(err), 'warn');
        }
      }, '保存中…');
      return;
    }
    const saveRulesBtn = target.closest('[data-sm-split-save-rules]');
    if (saveRulesBtn) {
      const pKey = S.splitProjectRuleKey || S.splitProposal?.projectRuleKey || '__global__';
      await runGuarded('sm:saveSplitRules:' + pKey, saveRulesBtn, async () => {
        try {
          const res = await callBackend('saveSplitProjectRules', { projectKey: pKey, rules: S.splitProjectRulesDraft || '' });
          if (res?.snapshot) core.setSnapshot(res.snapshot);
          if (S.splitProposal) S.splitProposal.projectSplitRules = res?.rules ?? S.splitProjectRulesDraft;
          saveSplitDraftForCurrentTask();
          toast('已保存项目拆单分工规则');
          renderTaskSplitModal();
        } catch (err) {
          toast('保存规则失败：' + errMsg(err), 'warn');
        }
      }, '保存中…');
      return;
    }
    const lockItemBtn = target.closest('[data-sm-split-lock-item]');
    if (lockItemBtn) {
      const idx = Number(lockItemBtn.dataset.smSplitLockItem);
      if (S.splitItems[idx]) {
        S.splitItems[idx].locked = !S.splitItems[idx].locked;
        saveSplitDraftForCurrentTask(true);
        renderTaskSplitModal();
      }
      return;
    }
    const modeBtn = target.closest('[data-sm-split-mode]');
    if (modeBtn && S.splitTaskId) {
      const nextMode = modeBtn.dataset.smSplitMode || 'requirement';
      if (nextMode !== S.splitMode) {
        S.splitMode = nextMode;
        saveSplitDraftForCurrentTask();
        renderTaskSplitModal();
      }
      return;
    }
    if (target.closest('[data-sm-split-toggle-repos]')) {
      S.splitRepoPickerOpen = !S.splitRepoPickerOpen;
      renderTaskSplitModal();
      return;
    }
    const codeModeBtn = target.closest('[data-sm-split-code-mode]');
    if (codeModeBtn) {
      const m = codeModeBtn.dataset.smSplitCodeMode;
      if (m === 'auto') {
        S.splitCodeInspectMode = 'auto';
        S.splitRepoPaths = [];
        S.splitRepoPickerOpen = false;
        saveSplitDraftForCurrentTask();
        renderTaskSplitModal();
      }
      return;
    }
    const toggleRepoBtn = target.closest('[data-sm-split-toggle-repo]');
    if (toggleRepoBtn) {
      const p = toggleRepoBtn.dataset.smSplitToggleRepo || '';
      if (p) {
        if (S.splitCodeInspectMode !== 'repos') {
          S.splitCodeInspectMode = 'repos';
          S.splitRepoPaths = [];
        }
        const low = p.toLowerCase();
        const idx = (S.splitRepoPaths || []).findIndex(x => String(x || '').toLowerCase() === low);
        if (idx >= 0) {
          S.splitRepoPaths.splice(idx, 1);
          if (!S.splitRepoPaths.length) S.splitCodeInspectMode = '';
        } else {
          S.splitRepoPaths.push(p);
        }
        saveSplitDraftForCurrentTask();
        const gridEl = getSplitRoot()?.querySelector('.sm-split-repos-grid');
        const trigEl = getSplitRoot()?.querySelector('[data-sm-split-toggle-repos]');
        if (gridEl && trigEl) {
          const selSet = new Set((S.splitRepoPaths || []).map(x => String(x || '').toLowerCase()));
          gridEl.querySelectorAll('[data-sm-split-toggle-repo]').forEach(btn => {
            const rp = String(btn.dataset.smSplitToggleRepo || '').toLowerCase();
            btn.classList.toggle('active', selSet.has(rp));
          });
          const cnt = (S.splitRepoPaths || []).length;
          const sp = trigEl.querySelector('span');
          if (sp) sp.textContent = cnt > 0 ? `已选 ${cnt} 个仓库` : (S.splitCodeInspectMode === 'auto' ? 'AI 自动识别仓库' : '选择要核查的仓库');
          trigEl.classList.toggle('is-ready', cnt > 0 || S.splitCodeInspectMode === 'auto');
          trigEl.classList.toggle('is-required', cnt === 0 && S.splitCodeInspectMode !== 'auto');
        } else {
          renderTaskSplitModal();
        }
      }
      return;
    }
    const quickRefineBtn = target.closest('[data-sm-split-quick-refine]');
    if (quickRefineBtn) {
      const snip = String(quickRefineBtn.dataset.smSplitQuickRefine || '').trim();
      if (snip) {
        const cur = String(S.splitExtraPrompt || '').trim();
        S.splitExtraPrompt = cur ? (cur.includes(snip) ? cur : `${cur}\n${snip}`) : snip;
        const ta = $('#smSplitExtraPrompt');
        if (ta) {
          ta.value = S.splitExtraPrompt;
          autoSizeSplitTextarea(ta);
          ta.focus();
          ta.setSelectionRange(ta.value.length, ta.value.length);
        }
        saveSplitDraftForCurrentTask(false);
      }
      return;
    }
    if (target.closest('[data-sm-split-clear-repos]')) {
      S.splitRepoPaths = [];
      if (S.splitCodeInspectMode === 'repos') S.splitCodeInspectMode = '';
      saveSplitDraftForCurrentTask();
      renderTaskSplitModal();
      return;
    }
    const restoreRoundBtn = target.closest('[data-sm-split-restore-round]');
    if (restoreRoundBtn) {
      const idx = Number(restoreRoundBtn.dataset.smSplitRestoreRound);
      const curIdx = (typeof S.splitHistoryIdx === 'number' && S.splitHistoryIdx >= 0 && S.splitHistoryIdx < (S.splitHistory || []).length)
        ? S.splitHistoryIdx
        : ((S.splitHistory || []).length - 1);
      if (idx === curIdx) return;
      const snap = (S.splitHistory || [])[idx];
      if (snap) {
        const undoTaskId = S.splitTaskId;
        const prevItems = cloneSplitItemsSnapshot(S.splitItems);
        const prevProp = S.splitProposal ? { ...S.splitProposal } : null;
        const prevIdx = curIdx;
        S.splitHistoryIdx = idx;
        if (snap.proposal) {
          const curP = S.splitProposal || {};
          S.splitProposal = {
            ...curP,
            ...snap.proposal,
            members: snap.proposal.members?.length ? snap.proposal.members : curP.members,
            sprints: snap.proposal.sprints?.length ? snap.proposal.sprints : curP.sprints,
            versions: snap.proposal.versions?.length ? snap.proposal.versions : curP.versions,
            workitemTypes: snap.proposal.workitemTypes?.length ? snap.proposal.workitemTypes : curP.workitemTypes,
            yunxiaoProjects: snap.proposal.yunxiaoProjects?.length ? snap.proposal.yunxiaoProjects : curP.yunxiaoProjects,
          };
        }
        S.splitClarifySyncOpen = false;
        S.splitItems = cloneSplitItemsSnapshot(snap.items);
        saveSplitDraftForCurrentTask(true);
        renderTaskSplitModal();
        toast(`已切换查看第 ${snap.round} 轮拆单结果（保留全部轮次）`, {
          undoLabel: '恢复切换前',
          onUndo: () => {
            if (S.splitTaskId !== undoTaskId) return;
            S.splitHistoryIdx = prevIdx;
            S.splitItems = prevItems;
            if (prevProp) S.splitProposal = prevProp;
            saveSplitDraftForCurrentTask(true);
            renderTaskSplitModal();
          },
        });
      }
      return;
    }
    if (target.closest('[data-sm-split-clear-results]')) {
      const undoTaskId = S.splitTaskId;
      const undoItems = cloneSplitItemsSnapshot(S.splitItems);
      const undoHistory = (S.splitHistory || []).map(h => ({ ...h }));
      const undoHistoryIdx = S.splitHistoryIdx;
      const undoProp = S.splitProposal ? { ...S.splitProposal } : null;
      const undoMode = S.splitMode || '';
      if (S.splitDraftSyncTimers[undoTaskId]) {
        clearTimeout(S.splitDraftSyncTimers[undoTaskId]);
        delete S.splitDraftSyncTimers[undoTaskId];
      }
      S.splitItems = [];
      S.splitHistory = [];
      S.splitHistoryIdx = -1;
      S.splitClarifySyncOpen = false;
      S.splitClarifyAskPrompt = '';
      S.splitClarifyAskTargets = [];
      S.splitClarifyAskOpen = false;
      S.splitClarifyDismissedOpen = false;
      if (S.splitProposal) {
        S.splitProposal = {
          ...S.splitProposal,
          items: [],
          rationale: '',
          warnings: [],
          clarification: null,
          codeInspected: false,
          inspectedRepos: [],
        };
      }
      delete S.splitFullJobsById[undoTaskId];
      saveSplitDraftForCurrentTask(false);
      // Immediately dismiss the backend SplitJobReady entry so nav-rail & workbench "待审" badges clear right away.
      if (undoTaskId && S.splitJobsById[undoTaskId]?.status === 'ready') {
        delete S.splitJobsById[undoTaskId];
        if (Array.isArray(C()?.ui?.snap?.splitJobs)) {
          C().ui.snap.splitJobs = C().ui.snap.splitJobs.filter(j => j?.taskId !== undoTaskId);
        }
        C()?.renderNavRail?.();
        callBackend('dismissSplitJob', { taskId: undoTaskId }).then(r => {
          if (Array.isArray(r?.jobs)) applySplitJobsSummaryList(r.jobs);
          if (C()?.ui?.activePanel === 'split') renderSplitWorkbenchPanel($('#mainStage'), { panes: 'left' });
        }).catch(() => {});
      }
      syncSplitClarificationJobBadge();
      renderTaskSplitModal();
      if (C()?.ui?.activePanel === 'split') {
        renderSplitWorkbenchPanel($('#mainStage'), { panes: 'left' });
      }
      toast('已放弃当前拆解与预审结果', {
        undoLabel: '撤销',
        onUndo: () => {
          if (S.splitTaskId !== undoTaskId) return;
          S.splitItems = undoItems;
          S.splitHistory = undoHistory;
          S.splitHistoryIdx = undoHistoryIdx;
          if (undoProp) S.splitProposal = undoProp;
          saveSplitDraftForCurrentTask(false);
          const cleanUndoItems = (undoItems || []).map(({ _yxPreviewOpen, _yxPreviewTab, _yxExtraOpen, _descMode, _accMode, ...rest }) => rest);
          callBackend('updateSplitJobDraft', {
            taskId: undoTaskId,
            patch: {
              mode: undoMode,
              proposal: undoProp || undefined,
              draftItems: cleanUndoItems,
              hasDraftItems: true,
              clarification: undoProp?.clarification || null,
              hasClarification: true,
              history: undoHistory,
              hasHistory: true,
            },
          }).then(r => {
            if (r?.job?.taskId) setBoundedCache(S.splitFullJobsById, r.job.taskId, r.job, 40);
            if (Array.isArray(r?.jobs)) applySplitJobsSummaryList(r.jobs);
            syncSplitClarificationJobBadge();
            renderTaskSplitModal();
            if (C()?.ui?.activePanel === 'split') renderSplitWorkbenchPanel($('#mainStage'), { panes: 'left' });
          }).catch(() => {});
          syncSplitClarificationJobBadge();
          renderTaskSplitModal();
          if (C()?.ui?.activePanel === 'split') {
            renderSplitWorkbenchPanel($('#mainStage'), { panes: 'left' });
          }
        },
      });
      return;
    }
    if (target.closest('[data-sm-clarify-reset]') && S.splitTaskId) {
      const hasClarContent = Boolean(S.splitProposal?.clarification && ((S.splitProposal.clarification.items || []).length > 0 || (S.splitProposal.clarification.dismissedItems || []).length > 0));
      if (hasClarContent && S._splitClarifyResetArmedTaskId !== S.splitTaskId) {
        S._splitClarifyResetArmedTaskId = S.splitTaskId;
        clearTimeout(S._splitClarifyResetArmTimer);
        S._splitClarifyResetArmTimer = setTimeout(() => {
          if (S._splitClarifyResetArmedTaskId) {
            S._splitClarifyResetArmedTaskId = '';
            renderTaskSplitModal();
          }
        }, 3800);
        renderTaskSplitModal();
        return;
      }
      S._splitClarifyResetArmedTaskId = '';
      clearTimeout(S._splitClarifyResetArmTimer);
      await fetchSplitProposal(S.splitTaskId, true, S.splitMode || '', { analyzeOnly: true, freshReset: true });
      return;
    }
    if (target.closest('[data-sm-split-reset-ai]') && S.splitTaskId) {
      if (S.splitItems.length > 0 && S._splitResetArmedTaskId !== S.splitTaskId) {
        S._splitResetArmedTaskId = S.splitTaskId;
        clearTimeout(S._splitResetArmTimer);
        S._splitResetArmTimer = setTimeout(() => {
          if (S._splitResetArmedTaskId) {
            S._splitResetArmedTaskId = '';
            renderTaskSplitModal();
          }
        }, 3800);
        renderTaskSplitModal();
        return;
      }
      S._splitResetArmedTaskId = '';
      clearTimeout(S._splitResetArmTimer);
      await fetchSplitProposal(S.splitTaskId, true, S.splitMode || '', { freshReset: true });
      return;
    }
    if (target.closest('[data-sm-split-analyze-only]') && S.splitTaskId) {
      const existingClarItems = Array.isArray(S.splitProposal?.clarification?.items) ? S.splitProposal.clarification.items : [];
      const hasExtra = String(S.splitExtraPrompt || '').trim().length > 0;
      await fetchSplitProposal(S.splitTaskId, true, S.splitMode || '', {
        analyzeOnly: true,
        clarifyFollowUp: existingClarItems.length > 0 && hasExtra,
        preserveDraftItems: S.splitItems.length > 0,
      });
      return;
    }
    if (target.closest('[data-sm-clarify-toggle-dismissed]')) {
      S.splitClarifyDismissedOpen = !S.splitClarifyDismissedOpen;
      renderTaskSplitModal();
      return;
    }
    if (target.closest('[data-sm-clarify-toggle-ask]')) {
      S.splitClarifyAskOpen = !S.splitClarifyAskOpen;
      renderTaskSplitModal();
      if (S.splitClarifyAskOpen) setTimeout(() => $('#smClarifyAskInput')?.focus(), 20);
      return;
    }
    const askItemBtn = target.closest('[data-sm-clarify-ask-item]');
    if (askItemBtn) {
      const idx = Number(askItemBtn.dataset.smClarifyAskItem);
      const curTargets = Array.isArray(S.splitClarifyAskTargets) ? [...S.splitClarifyAskTargets] : [];
      const pos = curTargets.indexOf(idx);
      if (pos >= 0) curTargets.splice(pos, 1);
      else curTargets.push(idx);
      S.splitClarifyAskTargets = curTargets.sort((a, b) => a - b);
      S.splitClarifyAskOpen = true;
      renderTaskSplitModal();
      setTimeout(() => $('#smClarifyAskInput')?.focus(), 20);
      return;
    }
    const rmTargetBtn = target.closest('[data-sm-clarify-rm-target]');
    if (rmTargetBtn) {
      const idx = Number(rmTargetBtn.dataset.smClarifyRmTarget);
      S.splitClarifyAskTargets = (Array.isArray(S.splitClarifyAskTargets) ? S.splitClarifyAskTargets : []).filter(x => x !== idx);
      renderTaskSplitModal();
      return;
    }
    if (target.closest('[data-sm-clarify-followup-run]') && S.splitTaskId) {
      await runClarificationFollowUp();
      return;
    }
    if (target.closest('[data-sm-clarify-toggle-policy]')) {
      const nextPolicy = getSplitAmbiguityPolicy() === 'clarify_first' ? 'draft_with_warning' : 'clarify_first';
      try {
        const res = await callBackend('saveSplitAmbiguityPolicy', { splitAmbiguityPolicy: nextPolicy, policy: nextPolicy });
        if (res?.snapshot && C()?.setSnapshot) {
          C().setSnapshot(res.snapshot);
        } else if (C()?.ui?.snap?.settings) {
          C().ui.snap.settings.splitAmbiguityPolicy = res?.splitAmbiguityPolicy || res?.policy || nextPolicy;
        }
        renderTaskSplitModal();
        toast(nextPolicy === 'clarify_first' ? '已切换为：遇到阻塞歧义先停在澄清态' : '已切换为：默认按假设先出草稿并提醒');
      } catch (err) {
        toast('切换策略失败：' + errMsg(err), 'warn');
      }
      return;
    }
    if (target.closest('[data-sm-clarify-collapse]')) {
      S.splitClarifyCollapsed = !S.splitClarifyCollapsed;
      renderTaskSplitModal();
      return;
    }
    const ignoreClarBtn = target.closest('[data-sm-clarify-ignore]');
    if (ignoreClarBtn) {
      const idx = Number(ignoreClarBtn.dataset.smClarifyIgnore);
      const clar = S.splitProposal?.clarification;
      const items = clar?.items;
      if (Array.isArray(items) && items[idx]) {
        items[idx].ignored = !items[idx].ignored;
        if (items[idx].ignored) {
          S.splitClarifyAskTargets = (Array.isArray(S.splitClarifyAskTargets) ? S.splitClarifyAskTargets : []).filter(x => x !== idx);
          if (Array.isArray(S.splitClarifySyncSelectedIds)) {
            S.splitClarifySyncSelectedIds = S.splitClarifySyncSelectedIds.filter(id => id !== items[idx].id);
          }
        }
        syncSplitClarificationJobBadge();
        saveSplitDraftForCurrentTask(true);
        renderTaskSplitModal();
      }
      return;
    }
    const adoptClarBtn = target.closest('[data-sm-clarify-adopt]');
    if (adoptClarBtn) {
      const idx = Number(adoptClarBtn.dataset.smClarifyAdopt);
      const items = S.splitProposal?.clarification?.items;
      if (Array.isArray(items) && items[idx]) {
        const defVal = String(items[idx].defaultAssumption || '').trim();
        if (defVal) {
          items[idx].answer = defVal;
          items[idx].resolved = true;
          items[idx].ignored = false;
          syncSplitClarificationJobBadge();
          saveSplitDraftForCurrentTask(true);
          renderTaskSplitModal();
        }
      }
      return;
    }
    if (target.closest('[data-sm-clarify-copy]')) {
      const tCur = getTaskById(S.splitTaskId);
      const clar = S.splitProposal?.clarification;
      if (clar) {
        let txt = '';
        if (S.splitClarifySyncOpen && String(S.splitClarifySyncDraft || '').trim()) {
          txt = String(S.splitClarifySyncDraft).trim();
        } else {
          const activeItems = (Array.isArray(clar?.items) ? clar.items : []).filter(it => it && !it.ignored);
          const allDone = activeItems.length > 0 && activeItems.every(it => it?.resolved || String(it?.answer || '').trim());
          const mode = (S.splitClarifySyncMode === 'confirm' || allDone) ? 'confirm' : 'ask';
          const selIds = mode === 'ask' ? (Array.isArray(S.splitClarifySyncSelectedIds) ? S.splitClarifySyncSelectedIds : defaultClarifySyncSelectedIds(clar)) : null;
          txt = String(buildSplitClarificationMessage(tCur, clar, mode, selIds) || '').trim();
        }
        if (!txt) {
          toast('当前没有可复制的澄清条目', 'warn');
          return;
        }
        try {
          if (C()?.copyTextSafe) {
            await C().copyTextSafe(txt);
          } else if (navigator.clipboard?.writeText) {
            await navigator.clipboard.writeText(txt);
          } else {
            await callBackend('copyText', { text: txt });
          }
          toast('已复制需求澄清清单，可直接粘贴到钉钉或云效');
        } catch {
          try {
            await callBackend('copyText', { text: txt });
            toast('已复制需求澄清清单，可直接粘贴到钉钉或云效');
          } catch {
            toast('复制失败，请手动选中复制', 'warn');
          }
        }
      }
      return;
    }
    const openSyncBtn = target.closest('[data-sm-clarify-open-sync]');
    if (openSyncBtn && S.splitTaskId) {
      const tgt = openSyncBtn.dataset.smClarifyOpenSync === 'dingtalk' ? 'dingtalk' : 'yunxiao';
      if (S.splitClarifySyncOpen && S.splitClarifySyncTarget === tgt) {
        S.splitClarifySyncOpen = false;
      } else {
        const tCur = getTaskById(S.splitTaskId);
        const clar = S.splitProposal?.clarification;
        const activeItems = (Array.isArray(clar?.items) ? clar.items : []).filter(it => it && !it.ignored);
        const allDone = activeItems.length > 0 && activeItems.every(it => it?.resolved || String(it?.answer || '').trim());
        S.splitClarifySyncOpen = true;
        S.splitClarifySyncTarget = tgt;
        S.splitClarifySyncMode = allDone ? 'confirm' : 'ask';
        S.splitClarifySyncSelectedIds = defaultClarifySyncSelectedIds(clar);
        S.splitClarifySyncDraft = buildSplitClarificationMessage(tCur, clar, S.splitClarifySyncMode, S.splitClarifySyncMode === 'ask' ? S.splitClarifySyncSelectedIds : null);
      }
      renderTaskSplitModal();
      return;
    }
    const syncPickBtn = target.closest('[data-sm-clarify-sync-pick]');
    if (syncPickBtn) {
      const pid = String(syncPickBtn.dataset.smClarifySyncPick || '');
      const clar = S.splitProposal?.clarification;
      if (pid && clar) {
        const cur = Array.isArray(S.splitClarifySyncSelectedIds) ? [...S.splitClarifySyncSelectedIds] : defaultClarifySyncSelectedIds(clar);
        const pos = cur.indexOf(pid);
        if (pos >= 0) cur.splice(pos, 1);
        else cur.push(pid);
        S.splitClarifySyncSelectedIds = cur;
        const tCur = getTaskById(S.splitTaskId);
        S.splitClarifySyncDraft = buildSplitClarificationMessage(tCur, clar, 'ask', cur);
        renderTaskSplitModal();
      }
      return;
    }
    const syncModeBtn = target.closest('[data-sm-clarify-sync-mode]');
    if (syncModeBtn) {
      const mode = syncModeBtn.dataset.smClarifySyncMode === 'confirm' ? 'confirm' : 'ask';
      S.splitClarifySyncMode = mode;
      const tCur = getTaskById(S.splitTaskId);
      const clar = S.splitProposal?.clarification;
      if (mode === 'ask' && !Array.isArray(S.splitClarifySyncSelectedIds)) {
        S.splitClarifySyncSelectedIds = defaultClarifySyncSelectedIds(clar);
      }
      S.splitClarifySyncDraft = buildSplitClarificationMessage(tCur, clar, mode, mode === 'ask' ? S.splitClarifySyncSelectedIds : null);
      renderTaskSplitModal();
      return;
    }
    const mentionBtn = target.closest('[data-sm-clarify-mention]');
    if (mentionBtn) {
      const name = String(mentionBtn.dataset.smClarifyMention || '').trim();
      if (name) {
        const tag = `@${name} `;
        if (!String(S.splitClarifySyncDraft || '').includes(`@${name}`)) {
          S.splitClarifySyncDraft = tag + String(S.splitClarifySyncDraft || '');
          renderTaskSplitModal();
        }
      }
      return;
    }
    if (target.closest('[data-sm-clarify-close-sync]')) {
      S.splitClarifySyncOpen = false;
      renderTaskSplitModal();
      return;
    }
    const clarifySyncBtn = target.closest('[data-sm-clarify-send-sync]');
    if (clarifySyncBtn && S.splitTaskId) {
      if (S.splitClarifySyncSending) return;
      const content = String(S.splitClarifySyncDraft || '').trim();
      if (!content) {
        toast('请输入要同步的澄清内容', 'warn');
        return;
      }
      const items = (Array.isArray(S.splitProposal?.clarification?.items) ? S.splitProposal.clarification.items : []).filter(it => it && !it.ignored);
      const itemIds = S.splitClarifySyncMode === 'ask' && Array.isArray(S.splitClarifySyncSelectedIds)
        ? S.splitClarifySyncSelectedIds.filter(Boolean)
        : items.map(it => it?.id).filter(Boolean);
      if (S.splitClarifySyncMode === 'ask' && Array.isArray(S.splitClarifySyncSelectedIds) && itemIds.length === 0) {
        toast('请至少勾选 1 条要外发的待澄清项', 'warn');
        return;
      }
      S.splitClarifySyncSending = true;
      clarifySyncBtn.disabled = true;
      renderTaskSplitModal();
      try {
        const res = await callBackend('syncSplitClarification', {
          taskId: S.splitTaskId,
          target: S.splitClarifySyncTarget || 'yunxiao',
          mode: S.splitClarifySyncMode || 'ask',
          content,
          itemIds,
        });
        if (res?.snapshot && C()?.setSnapshot) C().setSnapshot(res.snapshot);
        const nextClar = res?.clarification || res?.job?.proposal?.clarification || null;
        if (nextClar && S.splitProposal) {
          S.splitProposal = { ...S.splitProposal, clarification: nextClar };
        }
        if (res?.job?.taskId) {
          setBoundedCache(S.splitFullJobsById, res.job.taskId, res.job, 40);
        }
        S.splitClarifySyncOpen = false;
        saveSplitDraftForCurrentTask(false);
        if (C()?.ui?.activePanel === 'split') {
          renderSplitWorkbenchPanel($('#mainStage'), { panes: 'mid' });
        }
        toast(S.splitClarifySyncTarget === 'dingtalk' ? '已发送需求澄清到钉钉' : '已发布需求澄清评论到云效');
      } catch (err) {
        toast('同步失败：' + errMsg(err), 'warn');
      } finally {
        S.splitClarifySyncSending = false;
        renderTaskSplitModal();
      }
      return;
    }
    if (target.closest('[data-sm-clarify-proceed-default]') && S.splitTaskId) {
      const items = Array.isArray(S.splitProposal?.clarification?.items) ? S.splitProposal.clarification.items : [];
      await fetchSplitProposal(S.splitTaskId, true, S.splitMode || '', {
        ignoreAmbiguityBlock: true,
        clarifications: items,
      });
      return;
    }
    if (target.closest('[data-sm-clarify-resplit]') && S.splitTaskId) {
      const items = Array.isArray(S.splitProposal?.clarification?.items) ? S.splitProposal.clarification.items : [];
      await fetchSplitProposal(S.splitTaskId, true, S.splitMode || '', {
        ignoreAmbiguityBlock: true,
        clarifications: items,
      });
      return;
    }
    const regenBtn = target.closest('[data-sm-split-regen]');
    if (regenBtn && S.splitTaskId) {
      await fetchSplitProposal(S.splitTaskId, regenBtn.dataset.smSplitRegen === 'ai', S.splitMode || '');
      return;
    }
    if (target.closest('[data-sm-split-add]')) {
      const canYX = Boolean(S.splitProposal?.canCreateYunxiao);
      const isReq = (S.splitMode || S.splitProposal?.mode) === 'requirement';
      const defType = resolveSplitTypeForCat(S.splitProposal, 'Task');
      const roleOpts = getSplitRoleOptions();
      const defRole = roleOpts.find(r => r.owner === 'self') || roleOpts[0] || DEFAULT_SPLIT_ROLE_OPTIONS[2];
      const curTask = getTaskById(S.splitTaskId);
      const autoAtts = curTask?.source !== 'yunxiao' && Array.isArray(S.splitProposal?.autoRefFiles)
        ? S.splitProposal.autoRefFiles.map(f => ({ ...f }))
        : [];
      const defSprintId = S.splitDefaultSprintId || S.splitProposal?.defaultSprintId || '';
      const defSprintObj = (Array.isArray(S.splitProposal?.sprints) ? S.splitProposal.sprints : []).find(s => s.id === defSprintId);
      const newIdx = S.splitItems.length;
      S.splitItems.push({
        title: '',
        description: '',
        acceptance: '',
        rationale: '',
        assigneeReason: '',
        dependsOnIndex: -1,
        role: defRole.value,
        roleLabel: defRole.label,
        ownerScope: defRole.owner,
        assigneeId: defRole.owner === 'self' ? (S.splitProposal?.currentUserId || '') : '',
        assigneeName: defRole.owner === 'self' ? (S.splitProposal?.currentUserName || '') : '',
        createYunxiao: Boolean(isReq && canYX),
        createLocalTask: defRole.owner === 'self' || !Boolean(isReq && canYX),
        workitemCategory: 'Task',
        workitemTypeId: defType.id,
        workitemTypeName: defType.name,
        sprintId: defSprintId,
        sprintName: defSprintObj?.name || '',
        attachments: autoAtts,
        yunxiaoProjectId: S.splitYunxiaoProjectId || S.splitProposal?.yunxiaoProjectId || '',
      });
      saveSplitDraftForCurrentTask(true);
      renderTaskSplitModal({ scrollToBottom: true, focusIdx: newIdx });
      return;
    }
    const moveSplitBtn = target.closest('[data-sm-split-move]');
    if (moveSplitBtn) {
      const idx = Number(moveSplitBtn.dataset.smSplitIdx);
      const dir = moveSplitBtn.dataset.smSplitMove;
      const targetIdx = dir === 'up' ? idx - 1 : idx + 1;
      if (idx >= 0 && idx < S.splitItems.length && targetIdx >= 0 && targetIdx < S.splitItems.length) {
        const tmp = S.splitItems[idx];
        S.splitItems[idx] = S.splitItems[targetIdx];
        S.splitItems[targetIdx] = tmp;
        S.splitItems.forEach(it => {
          if (it.dependsOnIndex === idx) it.dependsOnIndex = targetIdx;
          else if (it.dependsOnIndex === targetIdx) it.dependsOnIndex = idx;
        });
        saveSplitDraftForCurrentTask(true);
        renderTaskSplitModal();
      }
      return;
    }
    const yxExtraBtn = target.closest('[data-sm-split-yx-extra]');
    if (yxExtraBtn) {
      const idx = Number(yxExtraBtn.dataset.smSplitYxExtra);
      if (S.splitItems[idx]) {
        S.splitItems[idx]._yxExtraOpen = !S.splitItems[idx]._yxExtraOpen;
        renderTaskSplitModal();
      }
      return;
    }
    const rmMemberBtn = target.closest('[data-sm-split-rm-member]');
    if (rmMemberBtn) {
      const idx = Number(rmMemberBtn.dataset.smSplitIdx);
      const key = rmMemberBtn.dataset.smSplitRmMember;
      const mid = rmMemberBtn.dataset.smMemberId;
      const it = S.splitItems[idx];
      if (it && mid && (key === 'participantIds' || key === 'trackerIds')) {
        it[key] = (Array.isArray(it[key]) ? it[key] : []).filter(x => x !== mid);
        saveSplitDraftForCurrentTask(true);
        renderTaskSplitModal();
      }
      return;
    }
    const mdModeBtn = target.closest('[data-sm-split-md-mode]');
    if (mdModeBtn) {
      const idx = Number(mdModeBtn.dataset.smSplitIdx);
      const field = mdModeBtn.dataset.smSplitMdField === 'acceptance' ? 'acceptance' : 'description';
      const nextMode = mdModeBtn.dataset.smSplitMdMode === 'edit' ? 'edit' : 'preview';
      const it = S.splitItems?.[idx];
      if (it) {
        it[field === 'acceptance' ? '_accMode' : '_descMode'] = nextMode;
        renderTaskSplitModal();
        if (nextMode === 'edit') {
          const ta = getSplitRoot()?.querySelector(`textarea[data-sm-split-field="${field}"][data-sm-split-idx="${idx}"]`);
          if (ta) { autoSizeSplitTextarea(ta); ta.focus(); }
        }
      }
      return;
    }
    const emptyMdPrev = target.closest('.sm-split-md-preview.is-empty[data-sm-split-md-dbl]');
    if (emptyMdPrev) {
      const idx = Number(emptyMdPrev.dataset.smSplitIdx);
      const field = emptyMdPrev.dataset.smSplitMdDbl === 'acceptance' ? 'acceptance' : 'description';
      const it = S.splitItems?.[idx];
      if (it) {
        it[field === 'acceptance' ? '_accMode' : '_descMode'] = 'edit';
        renderTaskSplitModal();
        const ta = getSplitRoot()?.querySelector(`textarea[data-sm-split-field="${field}"][data-sm-split-idx="${idx}"]`);
        if (ta) { autoSizeSplitTextarea(ta); ta.focus(); }
      }
      return;
    }
    const yxToggleBtn = target.closest('[data-sm-split-yx-toggle]');
    if (yxToggleBtn) {
      const idx = Number(yxToggleBtn.dataset.smSplitYxToggle);
      if (S.splitItems[idx]) {
        S.splitItems[idx]._yxPreviewOpen = !S.splitItems[idx]._yxPreviewOpen;
        if (!S.splitItems[idx]._yxPreviewTab) S.splitItems[idx]._yxPreviewTab = 'preview';
        renderTaskSplitModal();
      }
      return;
    }
    const yxTabBtn = target.closest('[data-sm-split-yx-tab]');
    if (yxTabBtn) {
      const idx = Number(yxTabBtn.dataset.smSplitIdx);
      const tab = yxTabBtn.dataset.smSplitYxTab === 'edit' ? 'edit' : 'preview';
      if (S.splitItems[idx]) {
        S.splitItems[idx]._yxPreviewOpen = true;
        S.splitItems[idx]._yxPreviewTab = tab;
        renderTaskSplitModal();
        if (tab === 'edit') {
          const ta = getSplitRoot()?.querySelector(`textarea[data-sm-split-field="yunxiaoDescription"][data-sm-split-idx="${idx}"]`);
          if (ta) { autoSizeSplitTextarea(ta); ta.focus(); }
        }
      }
      return;
    }
    const yxResetBtn = target.closest('[data-sm-split-yx-reset]');
    if (yxResetBtn) {
      const idx = Number(yxResetBtn.dataset.smSplitYxReset);
      if (S.splitItems[idx]) {
        S.splitItems[idx].yunxiaoDescription = '';
        saveSplitDraftForCurrentTask(true);
        renderTaskSplitModal();
        toast('已恢复随具体内容与验收要点自动生成');
      }
      return;
    }
    const yxPickAttBtn = target.closest('[data-sm-split-yx-pick-att]');
    if (yxPickAttBtn) {
      S.splitItemFileTargetIdx = Number(yxPickAttBtn.dataset.smSplitYxPickAtt);
      $('#smSplitItemFilePicker')?.click();
      return;
    }
    const yxRmAttBtn = target.closest('[data-sm-split-yx-rm-att]');
    if (yxRmAttBtn) {
      const [iStr, aStr] = String(yxRmAttBtn.dataset.smSplitYxRmAtt || '').split(':');
      const idx = Number(iStr);
      const aIdx = Number(aStr);
      if (Array.isArray(S.splitItems?.[idx]?.attachments) && aIdx >= 0 && aIdx < S.splitItems[idx].attachments.length) {
        S.splitItems[idx].attachments.splice(aIdx, 1);
        saveSplitDraftForCurrentTask(true);
        renderTaskSplitModal();
      }
      return;
    }
    const yxAddOrigBtn = target.closest('[data-sm-split-yx-add-orig]');
    if (yxAddOrigBtn) {
      const idx = Number(yxAddOrigBtn.dataset.smSplitYxAddOrig);
      const it = S.splitItems?.[idx];
      const p = String(yxAddOrigBtn.dataset.smAttPath || '').trim();
      const name = String(yxAddOrigBtn.dataset.smAttName || '').trim() || p.replace(/\\/g, '/').split('/').pop() || '附件';
      if (it && p) {
        if (!Array.isArray(it.attachments)) it.attachments = [];
        if (it.attachments.length >= 12) {
          toast('单条云效工单最多附加 12 个图片/文件', 'warn');
          return;
        }
        if (!it.attachments.some(a => String(a?.storedPath || '').trim().toLowerCase() === p.toLowerCase())) {
          it.attachments.push({
            name,
            storedPath: p,
            isImage: yxAddOrigBtn.dataset.smAttImg === '1',
            source: yxAddOrigBtn.dataset.smAttSrc || '',
          });
          saveSplitDraftForCurrentTask(true);
          renderTaskSplitModal();
        }
      }
      return;
    }
    const yxAddAllOrigBtn = target.closest('[data-sm-split-yx-add-all-orig]');
    if (yxAddAllOrigBtn) {
      const idx = Number(yxAddAllOrigBtn.dataset.smSplitYxAddAllOrig);
      const it = S.splitItems?.[idx];
      if (it) {
        if (!Array.isArray(it.attachments)) it.attachments = [];
        const seen = new Set(it.attachments.map(a => String(a?.storedPath || '').trim().toLowerCase()).filter(Boolean));
        let added = 0;
        for (const f of collectSplitOrigAttachments(getTaskById(S.splitTaskId))) {
          if (it.attachments.length >= 12) break;
          if (!f.storedPath || seen.has(f.storedPath.toLowerCase())) continue;
          seen.add(f.storedPath.toLowerCase());
          it.attachments.push({ id: f.id, name: f.name, storedPath: f.storedPath, isImage: f.isImage, source: f.source, previewUrl: f.previewUrl });
          added++;
        }
        if (added > 0) {
          saveSplitDraftForCurrentTask(true);
          renderTaskSplitModal();
          toast(`已带入 ${added} 个原需求附件`);
        }
      }
      return;
    }
    const dupSplitBtn = target.closest('[data-sm-split-dup]');
    if (dupSplitBtn) {
      const idx = Number(dupSplitBtn.dataset.smSplitDup);
      const src = S.splitItems?.[idx];
      if (src) {
        const clone = JSON.parse(JSON.stringify(src));
        clone.locked = false;
        clone.title = String(clone.title || '').trim() ? `${clone.title}（副本）` : '';
        S.splitItems.splice(idx + 1, 0, clone);
        S.splitItems.forEach(it => {
          if (it.dependsOnIndex > idx) it.dependsOnIndex++;
        });
        saveSplitDraftForCurrentTask(true);
        renderTaskSplitModal();
        toast(`已复制子任务 #${idx + 1}`);
      }
      return;
    }
    const delSplitBtn = target.closest('[data-sm-split-del]');
    if (delSplitBtn) {
      const undoTaskId = S.splitTaskId;
      const idx = Number(delSplitBtn.dataset.smSplitDel);
      const prevItems = JSON.parse(JSON.stringify(S.splitItems || []));
      const prevProp = S.splitProposal ? { ...S.splitProposal } : null;
      const removed = S.splitItems[idx];
      S.splitItems.splice(idx, 1);
      S.splitItems.forEach(it => {
        if (it.dependsOnIndex === idx) it.dependsOnIndex = -1;
        else if (it.dependsOnIndex > idx) it.dependsOnIndex--;
      });
      if (S.splitItems.length === 0 && S.splitProposal && !S.splitProposal.clarification?.draftHeld) {
        S.splitProposal = { ...S.splitProposal, items: [], clarification: null };
      }
      syncSplitClarificationJobBadge();
      saveSplitDraftForCurrentTask(true);
      renderTaskSplitModal();
      if (removed) {
        toast(`已删除子任务 #${idx + 1}`, {
          undoLabel: '撤销',
          onUndo: () => {
            if (S.splitTaskId !== undoTaskId) return;
            S.splitItems = prevItems;
            if (prevProp) S.splitProposal = prevProp;
            saveSplitDraftForCurrentTask(false);
            const cleanPrev = (prevItems || []).map(({ _yxPreviewOpen, _yxPreviewTab, _yxExtraOpen, _descMode, _accMode, ...rest }) => rest);
            callBackend('updateSplitJobDraft', {
              taskId: undoTaskId,
              patch: {
                mode: S.splitMode || '',
                proposal: prevProp || undefined,
                draftItems: cleanPrev,
                hasDraftItems: true,
                clarification: prevProp?.clarification || null,
                hasClarification: true,
                history: S.splitHistory || [],
                hasHistory: true,
              },
            }).then(r => {
              if (r?.job?.taskId) setBoundedCache(S.splitFullJobsById, r.job.taskId, r.job, 40);
              if (Array.isArray(r?.jobs)) applySplitJobsSummaryList(r.jobs);
              syncSplitClarificationJobBadge();
              renderTaskSplitModal();
            }).catch(() => {});
            syncSplitClarificationJobBadge();
            renderTaskSplitModal();
          },
        });
      }
      return;
    }
    const applySplitBtn = target.closest('[data-sm-split-apply]');
    if (applySplitBtn && S.splitTaskId) {
      const applyingTaskId = S.splitTaskId;
      const idxMap = new Map();
      const validItems = [];
      const fallbackProjId = S.splitYunxiaoProjectId || S.splitProposal?.yunxiaoProjectId || '';
      S.splitItems.forEach((it, origIdx) => {
        const title = (it.title || '').trim();
        if (title) {
          idxMap.set(origIdx, validItems.length);
          const wt = resolveSplitTypeForCat(S.splitProposal, it.workitemCategory || 'Task', it.workitemTypeId);
          const { _yxPreviewOpen, _yxPreviewTab, _yxExtraOpen, _descMode, _accMode, ...cleanItem } = it;
          validItems.push({
            ...cleanItem,
            title,
            yunxiaoDescription: String(it.yunxiaoDescription || '').trim(),
            workitemTypeId: it.workitemTypeId || wt.id,
            workitemTypeName: it.workitemTypeName || wt.name,
            sprintId: it.sprintId || '',
            sprintName: it.sprintName || '',
            versionIds: Array.isArray(it.versionIds) ? it.versionIds.filter(Boolean) : [],
            participantIds: Array.isArray(it.participantIds) ? it.participantIds.filter(Boolean) : [],
            trackerIds: Array.isArray(it.trackerIds) ? it.trackerIds.filter(Boolean) : [],
            verifierId: it.verifierId || '',
            attachments: Array.isArray(it.attachments)
              ? it.attachments
                  .filter(a => a && String(a.storedPath || '').trim())
                  .map(a => ({
                    id: String(a.id || ''),
                    name: String(a.name || ''),
                    storedPath: String(a.storedPath || '').trim(),
                    isImage: Boolean(a.isImage),
                    source: String(a.source || ''),
                  }))
              : [],
            yunxiaoProjectId: it.yunxiaoProjectId || fallbackProjId,
          });
        }
      });
      if (!validItems.length) { toast('请至少填写一个子任务标题', 'warn'); return; }
      validItems.forEach((it, newIdx) => {
        const origDep = Number(it.dependsOnIndex);
        if (origDep >= 0 && idxMap.has(origDep) && idxMap.get(origDep) !== newIdx) {
          it.dependsOnIndex = idxMap.get(origDep);
        } else {
          it.dependsOnIndex = -1;
        }
      });
      const applyingMergedIds = Array.isArray(S.splitMergedTaskIds) ? S.splitMergedTaskIds.filter(id => id && id !== applyingTaskId) : [];
      await runGuarded('sm:applySplit:' + applyingTaskId, applySplitBtn, async () => {
        try {
          const res = await callBackend('applySplitJob', { taskId: applyingTaskId, items: validItems, mergedTaskIds: applyingMergedIds });
          if ('jobs' in (res || {})) {
            applySplitJobsSummaryList(res.jobs);
          }
          delete S.splitDrafts[applyingTaskId];
          const stillOnApplyingTask = S.splitTaskId === applyingTaskId;
          if (stillOnApplyingTask) {
            S.splitItems = [];
            S.splitMergedTaskIds = [];
            closeModal($('#taskSplitModal'));
            closeModal($('#dispatchModal'));
          }
          ensureSplitTickTimer();
          C()?.renderAll?.(true);
          toast(`已提交后台建单（${validItems.length} 条${applyingMergedIds.length ? `，并自动归档 ${applyingMergedIds.length} 条合并任务` : ''}），可继续处理下一条`);
          if (C()?.ui?.activePanel === 'split') {
            if (stillOnApplyingTask) advanceToNextSplitTask(applyingTaskId);
            else renderSplitWorkbenchPanel($('#mainStage'), { panes: 'left' });
          }
        } catch (err) { toast('提交建单失败：' + errMsg(err), 'warn'); }
      }, '提交中…');
      return;
    }

    // Checkpoint Advisor actions
    const cpAdvBtn = target.closest('[data-sm-cp-advise]');
    if (cpAdvBtn) {
      await loadCheckpointAdvice(cpAdvBtn.dataset.smCpAdvise, true);
      return;
    }
    const cpFastBtn = target.closest('[data-sm-cp-fast]');
    if (cpFastBtn) {
      const tid = cpFastBtn.dataset.smCpFast;
      const tCur = getTaskById(tid);
      const opt = resolveCanonicalCheckpointOption(tCur?.activeCheckpoint?.options, cpFastBtn.dataset.smCpOpt);
      await runGuarded('sm:cpFast:' + tid, cpFastBtn, async () => {
        try {
          const res = await callBackend('replyCheckpoint', { taskId: tid, options: [opt], answer: '', lean: true });
          if (core?.ui) {
            core.ui.cpModalTaskId = '';
            delete core.ui.cpSelectedByTask?.[tid];
            delete core.ui.cpStagedByTask?.[tid];
            delete core.ui.drafts?.['cpmodal:' + tid];
          }
          if (core?.closeModalLayer) core.closeModalLayer($('#checkpointModal'));
          else closeModal($('#checkpointModal'));
          if (res) applyLeanRes(res);
          const shortOpt = opt.length > 34 ? opt.slice(0, 34) + '…' : opt;
          toast(`已按推荐方案「${shortOpt}」快速放行`);
        } catch (err) { toast('放行失败：' + errMsg(err), 'warn'); }
      }, '放行中…');
      return;
    }

    // Review Workbench modal open/close & actions
    const openWbBtn = target.closest('[data-sm-open-wb], [data-sm-wb-toggle]');
    if (openWbBtn) {
      const tid = openWbBtn.dataset.smOpenWb || openWbBtn.dataset.smWbToggle;
      if (tid) openReviewWorkbenchModal(tid);
      return;
    }
    if (target.closest('[data-sm-close-wb]')) {
      closeSmartModal('reviewWorkbenchModal');
      return;
    }

    const filesRefreshBtn = target.closest('[data-sm-files-refresh]');
    if (filesRefreshBtn) {
      await probeWorkbenchGitFiles(filesRefreshBtn.dataset.smFilesRefresh, { forceRefresh: true, silent: false });
      return;
    }

    const devopsRefreshBtn = target.closest('[data-sm-devops-refresh]');
    if (devopsRefreshBtn) {
      await probeWorkbenchDevOps(devopsRefreshBtn.dataset.smDevopsRefresh, { forceRefresh: true, silent: false });
      return;
    }

    const devopsFixBtn = target.closest('[data-sm-devops-fix]');
    if (devopsFixBtn) {
      const tid = devopsFixBtn.dataset.smDevopsFix;
      const t = getTaskById(tid);
      const log = (t?.devOps?.failureLogTail || '').split(/\r?\n/).slice(-30).join('\n').trim();
      const fixMsg = `云效流水线构建失败，请根据以下报错日志定位并修复：\n${log || '请检查最近一次流水线构建报错'}`;
      const useRework = Boolean(t && (t.st === 'review' || t.st === 'shelved' || t.st === 'failed') && !(t.detachable && t.sessionId));
      await runGuarded('sm:fixPipe:' + tid, devopsFixBtn, async () => {
        try {
          const res = useRework
            ? await callBackend('reviewRework', { taskId: tid, feedback: fixMsg, stationId: '', lean: true })
            : await callBackend('sendSteer', { taskId: tid, text: fixMsg, lean: true });
          if (res) applyLeanRes(res);
          closeSmartModal('reviewWorkbenchModal');
          toast('已将流水线报错发给智能体修复');
        } catch (err) { toast('发送失败：' + errMsg(err), 'warn'); }
      }, '发送中…');
      return;
    }

    const crossRevBtn = target.closest('[data-sm-cross-review]');
    if (crossRevBtn) {
      const tid = crossRevBtn.dataset.smCrossReview;
      S.crossReviewLoading[tid] = true;
      if (core?.ui?.selectedId === tid) core?.renderFocus();
      refreshReviewWorkbenchModal();
      try {
        const crTask = getTaskById(tid);
        const crRemoteOwner = window.StarHelmSync?.getRemoteOwnerInfo?.(crTask, core?.ui?.snap);
        const crPayload = { taskId: tid, useAi: true };
        if (crRemoteOwner?.hostId) crPayload.targetHostId = crRemoteOwner.hostId;
        const res = await callBackend('runCrossReview', crPayload);
        delete S.crossReviewSelected[tid];
        if (res?.snapshot) core?.setSnapshot(res.snapshot);
        const cnt = (res?.findings || []).length;
        toast(cnt ? `独立复审完成，发现 ${cnt} 项待关注问题` : '独立复审通过，未发现明显风险 ✓');
      } catch (err) {
        toast('独立复审失败：' + errMsg(err), 'warn');
      } finally {
        delete S.crossReviewLoading[tid];
        if (core?.ui?.selectedId === tid) core?.renderFocus();
        refreshReviewWorkbenchModal();
      }
      return;
    }

    const formatFindingsFixMsg = list => {
      if (list.length === 1) {
        const f = list[0];
        const loc = f.file ? `${f.file}${f.line ? ':' + f.line : ''}` : '';
        return `请修复独立复审发现的问题：\n【${f.title}】${loc ? ` (${loc})` : ''}\n${f.detail || ''}${f.suggestion ? `\n建议：${f.suggestion}` : ''}`;
      }
      const sevText = s => (s === 'high' ? '高' : (s === 'medium' ? '中' : '低'));
      const blocks = list.map((f, n) => {
        const loc = f.file ? `${f.file}${f.line ? ':' + f.line : ''}` : '';
        const lines = [`${n + 1}. [${sevText(f.severity)}] ${f.title}${loc ? ` (${loc})` : ''}`];
        if (f.detail) lines.push(`  详情：${f.detail}`);
        if (f.suggestion) lines.push(`  建议：${f.suggestion}`);
        return lines.join('\n');
      });
      return `请一并修复以下 ${list.length} 项独立复审发现的问题，全部处理完成后统一验证并汇报结果：\n\n${blocks.join('\n\n')}`;
    };

    const fixSelectedBtn = target.closest('[data-sm-fix-selected]');
    if (fixSelectedBtn) {
      const tid = fixSelectedBtn.dataset.smFixSelected;
      const t = getTaskById(tid);
      const allFindings = t?.reviewFindings || [];
      const selSet = S.crossReviewSelected[tid];
      const indices = selSet instanceof Set
        ? [...selSet].filter(i => Number.isInteger(i) && i >= 0 && i < allFindings.length).sort((a, b) => a - b)
        : [];
      if (!indices.length) {
        toast('请先勾选需要发送给智能体修复的复审项', 'warn');
        return;
      }
      const picked = indices.map(i => allFindings[i]).filter(Boolean);
      const msg = formatFindingsFixMsg(picked);
      const useRework = Boolean(t && (t.st === 'review' || t.st === 'shelved' || t.st === 'failed') && !(t.detachable && t.sessionId));
      await runGuarded(`sm:fixSelected:${tid}`, fixSelectedBtn, async () => {
        try {
          const res = useRework
            ? await callBackend('reviewRework', { taskId: tid, feedback: msg, stationId: '', lean: true })
            : await callBackend('sendSteer', { taskId: tid, text: msg, lean: true });
          if (res) applyLeanRes(res);
          const sentRes = await callBackend('markReviewFindingsSent', {
            taskId: tid,
            findingIds: picked.map(x => x.id).filter(Boolean),
            indices,
            lean: true,
          }).catch(() => null);
          if (sentRes) applyLeanRes(sentRes);
          delete S.crossReviewSelected[tid];
          closeSmartModal('reviewWorkbenchModal');
          toast(`已将 ${picked.length} 项复审问题合并发给智能体修复`);
        } catch (err) { toast('发送失败：' + errMsg(err), 'warn'); }
      }, '发送中…');
      return;
    }

    const fixFindingBtn = target.closest('[data-sm-fix-finding]');
    if (fixFindingBtn) {
      const tid = fixFindingBtn.dataset.smFixFinding;
      const idx = Number(fixFindingBtn.dataset.smFindingIdx);
      const t = getTaskById(tid);
      const f = (t?.reviewFindings || [])[idx];
      if (!f) return;
      const msg = formatFindingsFixMsg([f]);
      const useRework = Boolean(t && (t.st === 'review' || t.st === 'shelved' || t.st === 'failed') && !(t.detachable && t.sessionId));
      await runGuarded(`sm:fixFinding:${tid}:${idx}`, fixFindingBtn, async () => {
        try {
          const res = useRework
            ? await callBackend('reviewRework', { taskId: tid, feedback: msg, stationId: '', lean: true })
            : await callBackend('sendSteer', { taskId: tid, text: msg, lean: true });
          if (res) applyLeanRes(res);
          const sentRes = await callBackend('markReviewFindingsSent', {
            taskId: tid,
            findingIds: f.id ? [f.id] : [],
            indices: [idx],
            lean: true,
          }).catch(() => null);
          if (sentRes) applyLeanRes(sentRes);
          if (S.crossReviewSelected[tid] instanceof Set) {
            S.crossReviewSelected[tid].delete(idx);
            if (S.crossReviewSelected[tid].size === 0) delete S.crossReviewSelected[tid];
          }
          closeSmartModal('reviewWorkbenchModal');
          toast('已将该复审项发给智能体修复');
        } catch (err) { toast('发送失败：' + errMsg(err), 'warn'); }
      }, '发送中…');
      return;
    }

    const genClBtn = target.closest('[data-sm-gen-checklist]');
    if (genClBtn) {
      const tid = genClBtn.dataset.smGenChecklist;
      S.checklistLoading[tid] = true;
      if (core?.ui?.selectedId === tid) core?.renderFocus();
      refreshReviewWorkbenchModal();
      try {
        setBoundedCache(S.checklistByTask, tid, await callBackend('generateReviewChecklist', { taskId: tid, useAi: true }), 30);
        toast('已生成需求验收对照清单');
      } catch (err) {
        toast('生成验收清单失败：' + errMsg(err), 'warn');
      } finally {
        delete S.checklistLoading[tid];
        if (core?.ui?.selectedId === tid) core?.renderFocus();
        refreshReviewWorkbenchModal();
      }
      return;
    }

    // Inline Diff Modal actions
    const diffNavBtn = target.closest('[data-sm-diff-nav]');
    if (diffNavBtn) {
      const delta = Number(diffNavBtn.dataset.smDiffNav || 0);
      const t = getTaskById(S.diffTaskId);
      const files = t?.files || [];
      const curIdx = files.findIndex(f => f.name === S.diffFilePath);
      const nextIdx = curIdx + delta;
      if (nextIdx >= 0 && nextIdx < files.length) {
        openInlineDiffModal(S.diffTaskId, files[nextIdx].name, 0);
      }
      return;
    }

    const diffCopyBtn = target.closest('[data-sm-diff-copy]');
    if (diffCopyBtn) {
      const diffTxt = S.diffData?.diff || '';
      if (diffTxt) {
        const done = () => {
          diffCopyBtn.textContent = '已复制 ✓';
          setTimeout(() => { if (diffCopyBtn.isConnected) diffCopyBtn.textContent = '复制 Diff'; }, 1200);
        };
        callBackend('copyText', { text: diffTxt })
          .then(done)
          .catch(() => navigator.clipboard?.writeText(diffTxt).then(done).catch(() => toast('复制失败', 'warn')));
      }
      return;
    }

    const diffRowEl = target.closest('[data-sm-diff-row]');
    if (diffRowEl) {
      const rIdx = Number(diffRowEl.dataset.smDiffRow);
      S.diffOpenRowIdx = (rIdx < 0 || S.diffOpenRowIdx === rIdx) ? -1 : rIdx;
      renderInlineDiffModal(true);
      if (S.diffOpenRowIdx >= 0) {
        setTimeout(() => {
          const ta = $('#smDiffLineComment');
          if (ta) { ta.scrollIntoView({ block: 'nearest' }); ta.focus(); }
        }, 20);
      }
      return;
    }

    const diffSendBtn = target.closest('[data-sm-diff-send]');
    if (diffSendBtn) {
      const line = Number(diffSendBtn.dataset.smDiffSend);
      const comment = ($('#smDiffLineComment')?.value || '').trim();
      if (!comment) { toast('请先输入批注意见', 'warn'); return; }
      await runGuarded('sm:lineReview', diffSendBtn, async () => {
        try {
          const snap = await callBackend('sendLineReviewFeedback', {
            taskId: S.diffTaskId,
            filePath: S.diffFilePath,
            line,
            comment,
          });
          if (snap) core.setSnapshot(snap);
          S.diffOpenRowIdx = -1;
          closeModal($('#inlineDiffModal'));
          toast(`已将 ${S.diffFilePath}:${line} 的批注打回给智能体修改`);
        } catch (err) { toast('打回失败：' + errMsg(err), 'warn'); }
      }, '打回中…');
      return;
    }

    // Rollback Confirm
    const confirmRbBtn = target.closest('[data-sm-confirm-rollback]');
    if (confirmRbBtn) {
      const tid = confirmRbBtn.dataset.smConfirmRollback;
      await runGuarded('sm:rollback:' + tid, confirmRbBtn, async () => {
        try {
          const res = await callBackend('rollbackAgentChanges', { taskId: tid });
          delete S.checklistByTask[tid];
          delete S.workbenchAutoProbed[tid];
          if (res?.snapshot) core.setSnapshot(res.snapshot);
          closeModal($('#rollbackModal'));
          toast(res?.result?.summary || '已安全回滚智能体改动');
        } catch (err) { toast('回滚失败：' + errMsg(err), 'warn'); }
      }, '回滚中…');
      return;
    }

    // Batch Close actions
    if (target.closest('[data-sm-bc-toggle-all]')) {
      const allChecked = S.batchCloseOrder.length > 0 && S.batchCloseOrder.every(id => S.batchCloseRows[id]?.checked);
      S.batchCloseOrder.forEach(id => { if (S.batchCloseRows[id]) S.batchCloseRows[id].checked = !allChecked; });
      renderBatchCloseModal();
      return;
    }
    const bcAiBtn = target.closest('[data-sm-bc-ai]');
    if (bcAiBtn) {
      await generateBatchCloseNoteFor(bcAiBtn.dataset.smBcAi);
      return;
    }
    if (target.closest('[data-sm-bc-ai-all]')) {
      const sel = S.batchCloseOrder.filter(id => S.batchCloseRows[id]?.checked);
      await Promise.all(sel.map(id => generateBatchCloseNoteFor(id)));
      return;
    }
    const bcSubmitBtn = target.closest('[data-sm-bc-submit]');
    if (bcSubmitBtn) {
      const items = S.batchCloseOrder
        .filter(id => S.batchCloseRows[id]?.checked)
        .map(id => ({
          taskId: id,
          note: S.batchCloseRows[id].note || '',
          syncRemote: Boolean(S.batchCloseRows[id].syncRemote),
          action: 'close',
        }));
      if (!items.length) return;
      await runGuarded('sm:batchClose', bcSubmitBtn, async () => {
        try {
          const res = await callBackend('batchCloseTasks', { items });
          const ok = Number(res?.result?.succeeded || 0);
          const fail = Number(res?.result?.failed || 0);
          const results = Array.isArray(res?.result?.results) ? res.result.results : [];
          if (res?.snapshot) {
            const doneIds = items.map(x => x.taskId).filter(id => res.snapshot.tasks?.some(t => t.id === id && (t.st === 'done' || t.st === 'archived')));
            if (ok > 0 && doneIds.length > 0 && typeof core.handleTasksCompleted === 'function') {
              core.handleTasksCompleted(doneIds, res.snapshot, { label: '批量完结' });
            } else {
              core.setSnapshot(res.snapshot);
            }
          }
          if (fail > 0) {
            const failedMap = new Map();
            for (const r of results) {
              if (r && !r.ok && r.taskId) failedMap.set(r.taskId, String(r.error || '完结失败'));
            }
            const failedIds = failedMap.size
              ? items.map(x => x.taskId).filter(id => failedMap.has(id))
              : items.map(x => x.taskId).filter(id => {
                  const t = getTaskById(id);
                  return t && t.st !== 'done' && t.st !== 'archived';
                });
            S.batchCloseOrder = failedIds;
            const nextRows = Object.create(null);
            for (const id of failedIds) {
              const prev = S.batchCloseRows[id] || { checked: true, note: '', syncRemote: hasRemoteCloseSupport(getTaskById(id)), loadingAi: false };
              nextRows[id] = {
                ...prev,
                checked: true,
                error: failedMap.get(id) || '完结失败，请检查后重试',
              };
            }
            S.batchCloseRows = nextRows;
            renderBatchCloseModal();
            const firstReason = failedIds.length ? (failedMap.get(failedIds[0]) || '') : '';
            const reasonText = firstReason ? `：${firstReason}` : '';
            toast(ok > 0 ? `成功 ${ok} 项，失败 ${fail} 项（已保留失败项可重试）${reasonText}` : `批量完结失败 ${fail} 项${reasonText}`, 'warn');
            return;
          }
          closeModal($('#batchCloseModal'));
          toast(`已成功批量完结 ${ok} 项任务`);
        } catch (err) { toast('批量完结失败：' + errMsg(err), 'warn'); }
      }, '完结中…');
      return;
    }

    // Quality Radar & Lessons actions
    const radarDayBtn = target.closest('[data-sm-radar-days]');
    if (radarDayBtn) {
      S.radarUserPickedDays = true;
      await loadQualityRadar(Number(radarDayBtn.dataset.smRadarDays), true);
      return;
    }
    if (target.closest('[data-sm-radar-refresh]')) { await loadQualityRadar(S.radarDays, true); return; }
    if (target.closest('[data-sm-lesson-add-toggle]')) {
      S.radarAddingLesson = !S.radarAddingLesson;
      const host = $('#smQualityRadar');
      if (host) host.innerHTML = renderQualityRadarInner();
      return;
    }
    if (target.closest('[data-sm-lesson-cancel]')) {
      S.radarAddingLesson = false;
      const host = $('#smQualityRadar');
      if (host) host.innerHTML = renderQualityRadarInner();
      return;
    }
    const saveLessonBtn = target.closest('[data-sm-lesson-save]');
    if (saveLessonBtn) {
      const title = ($('#smLessonTitle')?.value || '').trim();
      const project = ($('#smLessonProject')?.value || '').trim();
      const rule = ($('#smLessonRule')?.value || '').trim();
      if (!title || !rule) { toast('请填写规范标题与规则内容', 'warn'); return; }
      await runGuarded('sm:saveLesson', saveLessonBtn, async () => {
        try {
          await callBackend('saveQualityLesson', { id: '', project, repo: '', title, rule, enabled: true });
          S.radarAddingLesson = false;
          toast('已保存质量避坑规范');
          await loadQualityRadar(S.radarDays, true);
        } catch (err) { toast('保存失败：' + errMsg(err), 'warn'); }
      }, '保存中…');
      return;
    }
    const analyzeLessonBtn = target.closest('[data-sm-lesson-analyze]');
    if (analyzeLessonBtn) {
      await runGuarded('sm:analyzeLessons', analyzeLessonBtn, async () => {
        try {
          const res = await callBackend('analyzeReworkLessons', { useAi: true });
          const cnt = (res?.lessons || []).length;
          toast(cnt ? `已复盘提炼 ${cnt} 条避坑教训（${res?.engine || 'AI'}）` : '暂无新的可提炼返工教训');
          await loadQualityRadar(S.radarDays, true);
        } catch (err) { toast('复盘失败：' + errMsg(err), 'warn'); }
      }, '复盘中…');
      return;
    }
    const delLessonBtn = target.closest('[data-sm-lesson-del]');
    if (delLessonBtn) {
      const id = delLessonBtn.dataset.smLessonDel;
      await runGuarded('sm:delLesson:' + id, delLessonBtn, async () => {
        try {
          const next = await callBackend('deleteQualityLesson', { id });
          if (S.radarData) S.radarData.lessons = Array.isArray(next) ? next : [];
          const host = $('#smQualityRadar');
          if (host) host.innerHTML = renderQualityRadarInner();
          toast('已删除避坑规范');
        } catch (err) { toast('删除失败：' + errMsg(err), 'warn'); }
      });
      return;
    }

    // Worktree Cleanup Modal actions
    if (target.closest('[data-sm-wt-select-safe]')) {
      S.wtSelected = new Set((S.wtCandidates || []).filter(c => c.safeToClean).map(c => c.taskId));
      renderWorktreeCleanModal();
      return;
    }
    const wtCleanBtn = target.closest('[data-sm-wt-clean]');
    if (wtCleanBtn) {
      const taskIds = (S.wtCandidates || []).filter(c => c.safeToClean && S.wtSelected.has(c.taskId)).map(c => c.taskId);
      if (!taskIds.length) return;
      await runGuarded('sm:wtClean', wtCleanBtn, async () => {
        try {
          const res = await callBackend('cleanWorktreeCandidates', { taskIds });
          if (res?.snapshot) core.setSnapshot(res.snapshot);
          const freed = fmtBytes(res?.result?.freedBytes || 0);
          toast(res?.result?.summary || `已安全清理 ${taskIds.length} 个工作区，释放 ${freed}`);
          await scanWorktreeClean(S.wtOlderDays);
        } catch (err) { toast('清理失败：' + errMsg(err), 'warn'); }
      }, '清理中…');
      return;
    }

    // Automation Templates actions
    if (target.closest('[data-sm-tpl-toggle]')) {
      const isEmptyStarter = !(core?.ui?.automations?.length) && !core?.ui?.autoDraft?.id && !String(core?.ui?.autoDraft?.name || '').trim() && !String(core?.ui?.autoDraft?.prompt || '').trim();
      const curExp = S.autoTplExpanded === undefined ? isEmptyStarter : Boolean(S.autoTplExpanded);
      S.autoTplExpanded = !curExp;
      const slot = $('#smAutoTemplates');
      if (slot) slot.innerHTML = renderAutomationTemplatesInner();
      return;
    }
    const tplEnableBtn = target.closest('[data-sm-tpl-enable]');
    if (tplEnableBtn) {
      const tpl = getAllAutomationTemplates().find(x => x.id === tplEnableBtn.dataset.smTplEnable);
      if (!tpl?.rule) return;
      const rule = JSON.parse(JSON.stringify(tpl.rule));
      rule.id = '';
      rule.enabled = true;
      await runGuarded('sm:tplEnable:' + tpl.id, tplEnableBtn, async () => {
        try {
          const saved = await callBackend('saveAutomation', rule);
          if (core?.ui && saved?.id) {
            core.ui.autoSelectedId = saved.id;
            core.ui.autoDraft = JSON.parse(JSON.stringify(saved));
            core.resetAutoAIState?.(false);
          }
          S.autoTplExpanded = false;
          await core?.loadAutomationsData(true);
          toast(`已一键启用自动化「${tpl.name}」`);
        } catch (err) { toast('启用失败：' + errMsg(err), 'warn'); }
      }, '启用中…');
      return;
    }

    const tplLoadBtn = target.closest('[data-sm-tpl-load]');
    if (tplLoadBtn) {
      const tpl = getAllAutomationTemplates().find(x => x.id === tplLoadBtn.dataset.smTplLoad);
      if (!tpl?.rule || !core) return;
      const draft = JSON.parse(JSON.stringify(tpl.rule));
      draft.id = '';
      core.ui.autoSelectedId = '';
      core.ui.autoDraft = draft;
      core.ui.autoTab = 'editor';
      core.resetAutoAIState?.(true);
      S.autoTplExpanded = false;
      core.renderAutomationsPanel($('#mainStage'));
      toast(`已载入模板「${tpl.name}」，可按需调整后保存`);
      return;
    }

    // Onboarding 3-step wizard actions
    const obRoleBtn = target.closest('[data-ob-role]');
    if (obRoleBtn) {
      S.obRole = obRoleBtn.dataset.obRole || 'ops';
      renderOnboardingModal();
      return;
    }
    const obStepEl = target.closest('[data-ob-step]');
    if (obStepEl) {
      captureOnboardingInputs();
      S.obStep = Number(obStepEl.dataset.obStep) || 1;
      renderOnboardingModal();
      return;
    }
    if (target.id === 'obPrevBtn') {
      captureOnboardingInputs();
      S.obStep = Math.max(1, S.obStep - 1);
      renderOnboardingModal();
      return;
    }
    if (target.id === 'obNextBtn') {
      captureOnboardingInputs();
      S.obStep = Math.min(3, S.obStep + 1);
      renderOnboardingModal();
      return;
    }
    if (target.id === 'obSkipBtn') {
      await finishOnboardingWizard(true);
      return;
    }
    if (target.id === 'obFinishBtn') {
      captureOnboardingInputs();
      await finishOnboardingWizard(false);
      return;
    }
    if (target.id === 'obTestCloudBtn') {
      captureOnboardingInputs();
      S.obCloudTesting = true;
      S.obCloudTestRes = null;
      renderOnboardingModal();
      try {
        const res = await callBackend('testCloudAI', {
          protocol: S.obCloudProto || 'openai',
          baseUrl: S.obCloudBase || '',
          apiKey: S.obCloudKey || '',
          model: S.obCloudModel || '',
        });
        S.obCloudTestRes = res || { ok: false, error: '无返回结果' };
        toast(S.obCloudTestRes.ok ? `云端 AI 连通成功（${S.obCloudTestRes.latencyMs || 0}ms）` : ('连接失败：' + (S.obCloudTestRes.error || '未知错误')));
      } catch (err) {
        S.obCloudTestRes = { ok: false, error: errMsg(err) };
      } finally {
        S.obCloudTesting = false;
        renderOnboardingModal();
      }
      return;
    }
    if (target.id === 'obImportPresetBtn') {
      const inp = $('#obImportPresetFile');
      if (inp) {
        inp.value = '';
        inp.onchange = async () => {
          const f = inp.files?.[0];
          if (!f) return;
          try {
            const text = await f.text();
            const res = await callBackend('importTeamPreset', { json: text, completeOnboarding: false });
            if (res?.snapshot) core?.setSnapshot(res.snapshot);
            const p = res?.preset || {};
            if (p.defaultRole) S.obRole = p.defaultRole;
            S.obImportedFeatures = p.features || null;
            if (p.cloudAiProtocol) S.obCloudProto = p.cloudAiProtocol;
            if (p.cloudAiBaseUrl) S.obCloudBase = p.cloudAiBaseUrl;
            if (p.cloudAiModel) S.obCloudModel = p.cloudAiModel;
            if (p.includeSharedApiKey && p.sharedCloudAiApiKey) S.obCloudKey = p.sharedCloudAiApiKey;
            toast(`已载入团队模板「${p.presetName || f.name}」，可直接核对后进入`);
            renderOnboardingModal();
          } catch (err) {
            toast('导入团队模板失败：' + errMsg(err), 'warn');
          }
        };
        inp.click();
      }
      return;
    }
    if (target.id === 'obInstallDwsBtn') {
      captureOnboardingInputs();
      if (core?.ui?.dwsInstalling) return;
      core.ui.dwsInstalling = true;
      renderOnboardingModal();
      toast('正在自动下载安装 dws（优先官方镜像），请稍候...');
      try {
        const r = await callBackend('installDWS');
        core.ui.dwsInstalling = false;
        if (r?.snapshot) core?.setSnapshot(r.snapshot);
        toast(`dws ${r?.install?.version || ''} 安装成功`);
        renderOnboardingModal();
      } catch (err) {
        core.ui.dwsInstalling = false;
        toast('安装 dws 失败：' + errMsg(err), 'warn');
        renderOnboardingModal();
      }
      return;
    }
    if (target.id === 'obLoginDwsBtn') {
      captureOnboardingInputs();
      if (core?.ui?.dwsLoggingIn) return;
      core.ui.dwsLoggingIn = true;
      core.ui.dwsLoginURL = '';
      core.ui.dwsLoginOpenErr = '';
      renderOnboardingModal();
      try {
        await callBackend('startDWSLogin');
        toast('正在拉起浏览器打开钉钉扫码授权页...');
      } catch (err) {
        core.ui.dwsLoggingIn = false;
        core.ui.dwsLoginURL = '';
        core.ui.dwsLoginOpenErr = '';
        toast(errMsg(err), 'warn');
        renderOnboardingModal();
      }
      return;
    }
    if (target.id === 'obDidaOAuthBtn') {
      captureOnboardingInputs();
      if (core?.ui?.didaOAuthInFlight) return;
      core.ui.didaOAuthInFlight = true;
      core.ui.didaOAuthURL = '';
      core.ui.didaOAuthOpenErr = '';
      renderOnboardingModal();
      toast('正在向滴答清单请求授权链接...');
      try {
        const snap = await callBackend('startDidaOAuth');
        core.ui.didaOAuthInFlight = false;
        core.ui.didaOAuthURL = '';
        core.ui.didaOAuthOpenErr = '';
        if (snap) core?.setSnapshot(snap);
        toast('滴答清单授权成功，已完成同步！');
        renderOnboardingModal();
      } catch (err) {
        core.ui.didaOAuthInFlight = false;
        core.ui.didaOAuthURL = '';
        core.ui.didaOAuthOpenErr = '';
        const msg = errMsg(err);
        toast(msg.includes('已取消') ? msg : '滴答授权未完成：' + msg, 'warn');
        renderOnboardingModal();
      }
      return;
    }
    if (target.id === 'obOpenYxPatBtn') {
      const patUrl = 'https://account-devops.aliyun.com/settings/personalAccessToken';
      callBackend('openUrl', { url: patUrl })
        .then(() => {
          toast('已打开云效令牌页面，新建并复制 pt-... 令牌后粘贴到下方输入框即可');
          setTimeout(() => $('#obYxTokenInput')?.focus(), 120);
        })
        .catch(() => {
          toast('未能自动打开浏览器，请手动访问：' + patUrl, 'warn');
        });
      return;
    }
    if (target.id === 'obSaveYxTokenBtn') {
      captureOnboardingInputs();
      const tok = String($('#obYxTokenInput')?.value || '').trim();
      if (!tok) {
        toast('请先粘贴云效个人访问令牌（通常以 pt- 开头）', 'warn');
        $('#obYxTokenInput')?.focus();
        return;
      }
      await runGuarded('ob:saveYxTok', target, async () => {
        try {
          const curCfg = JSON.parse(JSON.stringify(core?.ui?.snap?.settings || {}));
          curCfg.yunxiaoEndpoint = 'https://openapi-rdc.aliyuncs.com/ai/mcp';
          curCfg.yunxiaoToken = tok;
          const snap = await callBackend('saveSettings', curCfg);
          if (snap) core?.setSnapshot(snap);
          const res = await callBackend('testSourceConnection', { sourceId: 'yunxiao' });
          const freshSnap = await callBackend('snapshot');
          if (freshSnap) core?.setSnapshot(freshSnap);
          toast(res?.ready ? '云效直连验证成功！' : ('云效未就绪：' + (res?.reason || '请检查令牌权限或有效性')), res?.ready ? undefined : 'warn');
          renderOnboardingModal();
        } catch (err) {
          toast('保存云效令牌失败：' + errMsg(err), 'warn');
        }
      }, '验证中…');
      return;
    }
    if (target.id === 'obAddRepoBtn') {
      captureOnboardingInputs();
      await runGuarded('ob:addRepo', target, async () => {
        try {
          const snap = await callBackend('addRepo');
          if (snap) core?.setSnapshot(snap);
          renderOnboardingModal();
        } catch (err) {
          const msg = errMsg(err);
          if (!msg.includes('取消')) toast('添加目录失败：' + msg, 'warn');
        }
      }, '选择目录中…');
      return;
    }
    const obOpenSet = target.closest('[data-ob-open-settings]');
    if (obOpenSet) {
      captureOnboardingInputs();
      S.obReturnOnSettingsClose = true;
      closeModal($('#onboardingModal'));
      core?.openSettingsModal?.(obOpenSet.dataset.obOpenSettings, obOpenSet.dataset.obOpenFocus || '');
      return;
    }

    if (await handleReleaseCenterClick(target)) return;
  }

  function handleDocumentInput(e) {
    const t = e.target;
    if (t.id === 'smWbFileFilter') {
      if (e.isComposing || S.imeComposing) return;
      const q = String(t.value || '').trim().toLowerCase();
      const wrap = t.parentElement?.querySelector('.sm-wb-files-wrap');
      if (wrap) {
        wrap.querySelectorAll('.sm-file-chip').forEach(btn => {
          const fp = String(btn.dataset.openDiff || btn.textContent || '').toLowerCase();
          btn.style.display = (!q || fp.includes(q)) ? '' : 'none';
        });
      }
      return;
    }
    if (t.matches('[data-sm-swim-search]')) {
      if (e.isComposing || S.imeComposing) return;
      S.swimSearch = t.value;
      clearTimeout(S._swimSearchTimer);
      S._swimSearchTimer = setTimeout(() => {
        S._swimSearchTimer = 0;
        if ($('#smSwimBoard')) renderSwimlanePanel();
      }, 140);
      return;
    }
    if (t.matches('[data-sm-rel-search]')) {
      if (e.isComposing || S.imeComposing) return;
      S.relSearch = t.value;
      clearTimeout(S._relSearchTimer);
      S._relSearchTimer = setTimeout(() => {
        S._relSearchTimer = 0;
        rerenderReleaseCenterIfOpen();
      }, 140);
      return;
    }
    if (t.matches('[data-sm-split-repo-search]')) {
      if (e.isComposing || S.imeComposing) return;
      S.splitRepoSearch = t.value;
      rerenderSplitRepoGrid();
      return;
    }
    if (t.matches('[data-sm-split-model]')) {
      S.splitModel = t.value.trim();
      saveSplitAiPrefs();
      saveSplitDraftForCurrentTask();
      return;
    }
    if (t.matches('[data-sm-split-rules-input]')) {
      S.splitProjectRulesDraft = t.value;
      saveSplitDraftForCurrentTask();
      return;
    }
    if (t.matches('[data-sm-split-role-draft-lbl]')) {
      const rIdx = Number(t.dataset.smSplitRoleDraftLbl);
      if (S.splitRolesDraft?.[rIdx]) {
        S.splitRolesDraft[rIdx].label = t.value;
      }
      return;
    }
    if (t.matches('[data-sm-split-handoff-search]')) {
      if (e.isComposing || S.imeComposing) return;
      S.splitHandoffSearch = t.value;
      const listEl = $('#smSplitHandoffList');
      if (listEl) listEl.innerHTML = renderSplitHandoffListInnerHtml();
      return;
    }
    if (t.matches('[data-sm-split-handoff-note]')) {
      onSplitHandoffMdChanged(t.value);
      return;
    }
    if (t.matches('[data-sm-split-member-search]')) {
      if (e.isComposing || S.imeComposing) return;
      S.splitMembersSearch = t.value;
      const bodyEl = $('#smSplitMembersBody');
      if (bodyEl) {
        bodyEl.innerHTML = renderSplitMembersBodyInnerHtml(
          Array.isArray(S.splitProposal?.members) ? S.splitProposal.members : [],
          getSplitRoleOptions(),
        );
        autoSizeAllSplitTextareas(bodyEl);
      }
      return;
    }
    if (t.matches('[data-sm-split-member-name]')) {
      const mIdx = Number(t.dataset.smSplitMemberName);
      t.style.width = `${calcSplitMemberNameWidth(t.value)}px`;
      if (S.splitMembersDraft?.[mIdx]) {
        // Clear any previously bound Yunxiao userId when the user manually retypes the name to prevent wrong-person binding.
        if (S.splitMembersDraft[mIdx].name !== t.value) {
          S.splitMembersDraft[mIdx].id = '';
        }
        S.splitMembersDraft[mIdx].name = t.value;
        if (S.splitMembersIncompleteIdx === mIdx && t.value.trim()) {
          S.splitMembersIncompleteIdx = -1;
          t.closest('.sm-split-member-card')?.classList.remove('is-incomplete');
        }
        const badgeEl = t.closest('.sm-split-member-name-wrap')?.querySelector('.sm-split-mem-badge');
        if (badgeEl && !S.splitMembersDraft[mIdx].id) {
          const nmLow = t.value.trim().toLowerCase();
          const matchYx = nmLow
            ? (S.splitProposal?.members || []).find(m => m && m.id && String(m.name || '').trim().toLowerCase() === nmLow)
            : null;
          badgeEl.outerHTML = matchYx
            ? `<button type="button" class="sm-split-mem-badge is-bind-act" data-sm-split-member-bind="${mIdx}:${esc(matchYx.id)}" title="关联到云效成员 ${esc(matchYx.name)}">关联云效</button>`
            : `<span class="sm-split-mem-badge is-unbound" title="纯文本成员，未绑定云效账号">未关联</span>`;
        }
      }
      return;
    }
    if (t.matches('[data-sm-split-member-resp]')) {
      const mIdx = Number(t.dataset.smSplitMemberResp);
      autoSizeSplitTextarea(t);
      if (S.splitMembersDraft?.[mIdx]) {
        S.splitMembersDraft[mIdx].responsibility = t.value;
        if (S.splitMembersIncompleteIdx === mIdx && t.value.trim()) {
          S.splitMembersIncompleteIdx = -1;
          t.closest('.sm-split-member-card')?.classList.remove('is-incomplete');
        }
      }
      return;
    }
    if (t.matches('[data-sm-swb-search]')) {
      if (e.isComposing || S.imeComposing) return;
      S.splitWbSearch = t.value;
      clearTimeout(S._swbSearchTimer);
      S._swbSearchTimer = setTimeout(() => {
        S._swbSearchTimer = 0;
        renderSplitWorkbenchPanel($('#mainStage'), { panes: 'left-list' });
      }, 140);
      return;
    }
    if (t.matches('[data-sm-clarify-ans]')) {
      const idx = Number(t.dataset.smClarifyAns);
      const clar = S.splitProposal?.clarification;
      const items = clar?.items;
      if (Array.isArray(items) && items[idx]) {
        items[idx].answer = t.value;
        items[idx].resolved = String(t.value || '').trim().length > 0;
        const row = t.closest('[data-sm-clarify-row]');
        if (row) {
          row.classList.toggle('is-resolved', items[idx].resolved);
          const chk = row.querySelector('[data-sm-clarify-toggle]');
          if (chk) chk.checked = items[idx].resolved;
        }
        const card = t.closest('[data-sm-clarify-card]');
        if (card) {
          let uBlk = 0; let uAdv = 0; let resCnt = 0; let ignCnt = 0;
          items.forEach(it => {
            if (it?.ignored) {
              ignCnt++;
              return;
            }
            if (it?.resolved || String(it?.answer || '').trim()) resCnt++;
            else if (String(it?.severity || '').toLowerCase() === 'blocking') uBlk++;
            else uAdv++;
          });
          const activeTot = Math.max(0, items.length - ignCnt);
          const allOk = items.length > 0 && (resCnt + ignCnt) === items.length;
          const nextTone = allOk ? 'is-clear' : (uBlk > 0 || clar.draftHeld ? 'is-blocking' : 'is-advisory');
          card.classList.remove('is-clear', 'is-blocking', 'is-advisory');
          card.classList.add(nextTone);
          const pillEl = card.querySelector('[data-sm-clarify-pill]');
          if (pillEl) {
            pillEl.className = `sm-clarify-pill ${nextTone}`;
            pillEl.textContent = allOk
              ? (activeTot === 0 ? '✓ 已全部忽略' : '✓ 已全部确认')
              : (uBlk > 0 ? `需先澄清 · ${uBlk} 项阻塞` : `局部待补 · ${uAdv} 项建议`);
          }
          const metaEl = card.querySelector('[data-sm-clarify-meta]');
          if (metaEl) {
            const syncTail = metaEl.textContent.includes('· 已同步') ? metaEl.textContent.slice(metaEl.textContent.indexOf(' · 已同步')) : '';
            const roundTail = Number(clar.reviewRound || 0) > 1 ? ` · 第 ${Number(clar.reviewRound)} 轮` : '';
            const ignTail = ignCnt > 0 ? ` · 已忽略 ${ignCnt}` : '';
            metaEl.textContent = `${activeTot > 0 ? `已确认 ${resCnt}/${activeTot}` : '预审完成'}${ignTail}${roundTail}${syncTail}`;
          }
          const actsR = card.querySelector('.sm-clarify-actions-r');
          if (actsR) {
            const curJob = getSplitJobForTask(S.splitTaskId);
            const busyAttr = Boolean(S.splitLoading || (curJob && isSplitJobActiveStatus(curJob.status))) ? ' disabled' : '';
            actsR.innerHTML = `${clar.draftHeld ? `<button type="button" class="btn ${resCnt === 0 ? 'primary ' : ''}sm-mini-btn" data-sm-clarify-proceed-default="1"${busyAttr}>${activeTot === 0 ? '开始 AI 拆单' : '按默认假设继续出草稿'}</button>` : ''}${(!clar.draftHeld || resCnt > 0) ? `<button type="button" class="btn primary sm-mini-btn" data-sm-clarify-resplit="1"${busyAttr}>${SM_ICONS.spark}<span>${clar.draftHeld ? `带确认结论出草稿 (${resCnt})` : '带确认结论重拆'}</span></button>` : ''}`;
          }
        }
        syncSplitClarificationJobBadge();
        saveSplitDraftForCurrentTask(true);
      }
      return;
    }
    if (t.matches('[data-sm-clarify-ask-input]')) {
      S.splitClarifyAskPrompt = t.value;
      autoSizeSplitTextarea(t);
      return;
    }
    if (t.matches('[data-sm-clarify-sync-draft]')) {
      S.splitClarifySyncDraft = t.value;
      return;
    }
    if (t.matches('[data-sm-split-extra-prompt]')) {
      S.splitExtraPrompt = t.value;
      autoSizeSplitTextarea(t);
      saveSplitDraftForCurrentTask();
      return;
    }
    if (t.matches('[data-sm-split-field]')) {
      const idx = Number(t.dataset.smSplitIdx);
      const field = t.dataset.smSplitField;
      if (S.splitItems[idx]) {
        if (field === 'yunxiaoDescription') {
          const task = getTaskById(S.splitTaskId);
          const defMd = buildDefaultYunxiaoSubtaskDesc(task, S.splitItems[idx]);
          S.splitItems[idx].yunxiaoDescription = t.value.trim() === defMd.trim() ? '' : t.value;
          autoSizeSplitTextarea(t);
          syncSplitYunxiaoPreviewDom(idx);
          saveSplitDraftForCurrentTask(true);
          return;
        }
        S.splitItems[idx][field] = field === 'dependsOnIndex' ? Number(t.value) : t.value;
        saveSplitDraftForCurrentTask(true);
        if (field === 'title') {
          syncSplitModalFooter();
          syncSplitDepOptionLabels();
          syncSplitYunxiaoPreviewDom(idx);
        } else if (field === 'description' || field === 'acceptance') {
          autoSizeSplitTextarea(t);
          syncSplitYunxiaoPreviewDom(idx);
        }
      }
      return;
    }
    if (t.matches('[data-sm-bc-note]')) {
      const id = t.dataset.smBcNote;
      if (S.batchCloseRows[id]) S.batchCloseRows[id].note = t.value;
      return;
    }
  }

  async function handleDocumentChange(e) {
    const t = e.target;
    const core = C();

    if (t.matches('[data-sm-cr-toggle]')) {
      const tid = t.dataset.smCrToggle;
      const idx = Number(t.dataset.smCrIdx);
      if (tid && Number.isInteger(idx) && idx >= 0) {
        const set = S.crossReviewSelected[tid] instanceof Set ? S.crossReviewSelected[tid] : new Set();
        if (t.checked) set.add(idx);
        else set.delete(idx);
        if (set.size > 0) S.crossReviewSelected[tid] = set;
        else delete S.crossReviewSelected[tid];
        refreshReviewWorkbenchModal();
      }
      return;
    }
    if (t.matches('[data-sm-cr-select-all]')) {
      const tid = t.dataset.smCrSelectAll;
      const task = getTaskById(tid);
      const list = task?.reviewFindings || [];
      if (tid && list.length > 0) {
        if (t.checked) {
          const set = new Set();
          const hasPending = list.some(f => !f?.sentAt);
          for (let i = 0; i < list.length; i++) {
            if (!hasPending || !list[i]?.sentAt) set.add(i);
          }
          if (set.size > 0) S.crossReviewSelected[tid] = set;
        } else {
          delete S.crossReviewSelected[tid];
        }
        refreshReviewWorkbenchModal();
      }
      return;
    }

    if (t.matches('[data-sm-clarify-toggle]')) {
      const idx = Number(t.dataset.smClarifyToggle);
      const items = S.splitProposal?.clarification?.items;
      if (Array.isArray(items) && items[idx]) {
        items[idx].resolved = Boolean(t.checked);
        if (items[idx].resolved) {
          if (!String(items[idx].answer || '').trim() && String(items[idx].defaultAssumption || '').trim()) {
            items[idx].answer = String(items[idx].defaultAssumption).trim();
          }
        } else {
          items[idx].answer = '';
        }
        syncSplitClarificationJobBadge();
        saveSplitDraftForCurrentTask(true);
        renderTaskSplitModal();
      }
      return;
    }
    // Release Center controls
    if (t.matches('[data-sm-rel-batch]')) {
      S.relBatch = t.value || 'all';
      rerenderReleaseCenterIfOpen();
      return;
    }
    if (t.matches('[data-sm-rel-check]')) {
      const tid = t.dataset.smRelCheck;
      if (tid) {
        if (t.checked) S.relSelected.add(tid);
        else S.relSelected.delete(tid);
        rerenderReleaseCenterIfOpen();
      }
      return;
    }
    if (t.matches('[data-sm-rel-repo-check]')) {
      const ids = String(t.dataset.smRelRepoCheck || '').split(',').map(x => x.trim()).filter(Boolean);
      for (const id of ids) {
        if (t.checked) S.relSelected.add(id);
        else S.relSelected.delete(id);
      }
      rerenderReleaseCenterIfOpen();
      return;
    }
    if (t.matches('[data-sm-rel-select-all]')) {
      const ids = String(t.dataset.smRelSelectAll || '').split(',').map(x => x.trim()).filter(Boolean);
      for (const id of ids) {
        if (t.checked) S.relSelected.add(id);
        else S.relSelected.delete(id);
      }
      rerenderReleaseCenterIfOpen();
      return;
    }
    if (t.id === 'smRelMdFilePicker') {
      const files = [...(t.files || [])];
      t.value = '';
      if (files.length) await handleReleaseManifestFiles(files);
      return;
    }
    if (t.matches('[data-sm-rel-vcheck-id]')) {
      const tid = t.dataset.smRelVcheckTask || '';
      const cid = t.dataset.smRelVcheckId || '';
      if (tid && cid) {
        try {
          const res = await callBackend('updateReleaseStep', { taskId: tid, checkId: cid, checked: Boolean(t.checked), lean: true });
          applyLeanRes(res, { preserveHydrated: true });
          refreshReleasePipePopoverIfOpen();
        } catch (err) {
          t.checked = !t.checked;
          toast('更新验收项失败：' + errMsg(err));
        }
      }
      return;
    }
    if (t.id === 'smRelEpForceCb') {
      S.relForceAi = Boolean(t.checked);
      try { localStorage.setItem('starhelm_pref_rel_force_ai', S.relForceAi ? '1' : '0'); } catch {}
      return;
    }
    if (t.matches('[data-sm-rel-target-host]')) {
      S.relTargetHostId = String(t.value || '').trim();
      return;
    }
    if (t.matches('[data-sm-rel-collab-toggle]')) {
      const k = t.dataset.smRelCollabToggle;
      if (k === 'colleagueOnly') {
        S.relCollabColleagueOnly = Boolean(t.checked);
        rerenderReleaseCenterIfOpen();
      } else if (k === 'includeAllRepos') {
        if (S.relCollabLoading) {
          t.checked = Boolean(S.relCollabIncludeAllRepos);
          return;
        }
        S.relCollabIncludeAllRepos = Boolean(t.checked);
        runReleaseCollabScan(null);
      }
      return;
    }

    // Dispatch modal repo changed -> sync Worktree availability immediately & re-run preflight conflict/repo check
    if (t.id === 'pfRepo' && $('#dispatchModal')?.classList.contains('open') && S.pfTaskId) {
      const selOpt = t.selectedIndex >= 0 ? t.options[t.selectedIndex] : null;
      const isGitRepo = Boolean(normalizePreflightRepo(t.value)) && selOpt?.dataset?.git === '1';
      const wtCb = $('#smPfUseWorktree');
      if (wtCb) {
        wtCb.disabled = !isGitRepo;
        if (!isGitRepo) { wtCb.checked = false; S.pfState.useWorktree = false; }
        const lbl = wtCb.closest('label');
        if (lbl) {
          lbl.style.cursor = isGitRepo ? 'pointer' : 'not-allowed';
          lbl.style.opacity = isGitRepo ? '1' : '0.48';
        }
      }
      loadPreflightReport(S.pfTaskId, t.value);
      return;
    }

    if (t.id === 'smPfDepSel') { S.pfState.dependsOnTaskId = t.value || ''; return; }
    if (t.id === 'smPfDepAuto') { S.pfState.autoDispatchOnDep = Boolean(t.checked); return; }
    if (t.id === 'smPfUseWorktree') { S.pfState.useWorktree = Boolean(t.checked); return; }
    if (t.id === 'smPfAutoCrossReview') { S.pfState.autoCrossReview = Boolean(t.checked); return; }
    if (t.matches('[data-sm-pf-ref]')) {
      S.pfState.referenceTaskIds = $$('[data-sm-pf-ref]').filter(cb => cb.checked).map(cb => cb.dataset.smPfRef);
      return;
    }

    if (t.id === 'smSplitItemFilePicker') {
      const files = [...(t.files || [])];
      t.value = '';
      const targetIdx = typeof S.splitItemFileTargetIdx === 'number' ? S.splitItemFileTargetIdx : -1;
      if (files.length && targetIdx >= 0 && S.splitItems?.[targetIdx]) {
        await addSplitItemFiles(targetIdx, files);
      }
      return;
    }

    // Split Workbench left pane & Yunxiao project controls
    if (t.matches('[data-sm-swb-proj]')) {
      S.splitWbProject = t.value || 'all';
      renderSplitWorkbenchPanel($('#mainStage'), { panes: 'left' });
      return;
    }
    if (t.matches('[data-sm-swb-check]')) {
      const tid = t.dataset.smSwbCheck;
      if (tid) {
        if (t.checked) S.splitWbSelected.add(tid);
        else S.splitWbSelected.delete(tid);
        renderSplitWorkbenchPanel($('#mainStage'), { panes: 'left' });
      }
      return;
    }
    if (t.matches('[data-sm-swb-select-all]')) {
      const { unsplit } = classifySplitWorkbenchTasks();
      const q = String(S.splitWbSearch || '').trim().toLowerCase();
      const projFilter = S.splitWbProject || 'all';
      for (const tk of unsplit) {
        if (projFilter !== 'all' && (tk.sourceProject || '') !== projFilter) continue;
        if (q && !`${tk.title || ''} ${tk.sourceLabel || ''} ${tk.sourceProject || ''} ${tk.sourceCreator || ''}`.toLowerCase().includes(q)) continue;
        const j = getSplitJobForTask(tk.id);
        if (j && isSplitJobActiveStatus(j.status)) continue;
        if (t.checked) S.splitWbSelected.add(tk.id);
        else S.splitWbSelected.delete(tk.id);
      }
      renderSplitWorkbenchPanel($('#mainStage'), { panes: 'left' });
      return;
    }
    if (t.matches('[data-sm-swb-batch-inspect]')) {
      S.splitWbBatchInspectCode = Boolean(t.checked);
      return;
    }
    if (t.matches('[data-sm-swb-batch-yx-proj]')) {
      S.splitWbBatchYxProjectId = t.value || '';
      return;
    }
    if (t.matches('[data-sm-split-yx-project]')) {
      const nextProj = t.value || '';
      S.splitYunxiaoProjectId = nextProj;
      saveSplitDraftForCurrentTask(false);
      if (S.splitTaskId) {
        prepareSplitContext(S.splitTaskId, S.splitMode || 'requirement', nextProj);
      }
      return;
    }

    if (t.matches('[data-sm-split-station]')) {
      const nextSt = t.value || '';
      S.splitStation = nextSt;
      if (!isSplitHostStation(nextSt)) {
        S.splitSubAgent = '';
      } else {
        const subs = getSplitSubAgentsForStation(nextSt);
        if (S.splitSubAgent && !subs.some(a => a.id.toLowerCase() === S.splitSubAgent.toLowerCase())) {
          S.splitSubAgent = '';
        }
      }
      const nextModels = getSplitModelsForStation(nextSt, S.splitSubAgent);
      if (S.splitModel && nextModels.length && !nextModels.some(m => m.toLowerCase() === S.splitModel.toLowerCase())) {
        S.splitModel = '';
      }
      saveSplitAiPrefs();
      saveSplitDraftForCurrentTask();
      renderTaskSplitModal();
      return;
    }
    if (t.matches('[data-sm-split-sub-agent]')) {
      S.splitSubAgent = t.value || '';
      const nextModels = getSplitModelsForStation(S.splitStation, S.splitSubAgent);
      if (S.splitModel && nextModels.length && !nextModels.some(m => m.toLowerCase() === S.splitModel.toLowerCase())) {
        S.splitModel = '';
      }
      saveSplitAiPrefs();
      saveSplitDraftForCurrentTask();
      renderTaskSplitModal();
      return;
    }
    if (t.matches('[data-sm-split-effort]')) {
      S.splitEffort = t.value || '';
      saveSplitAiPrefs();
      saveSplitDraftForCurrentTask();
      return;
    }
    if (t.matches('[data-sm-split-inspect-code]')) {
      S.splitInspectCode = Boolean(t.checked);
      if (!S.splitInspectCode) S.splitRepoPickerOpen = false;
      saveSplitDraftForCurrentTask();
      renderTaskSplitModal();
      return;
    }
    if (t.matches('[data-sm-split-role-draft-own]')) {
      const rIdx = Number(t.dataset.smSplitRoleDraftOwn);
      if (S.splitRolesDraft?.[rIdx]) {
        S.splitRolesDraft[rIdx].ownerScope = t.value === 'self' ? 'self' : 'other';
      }
      return;
    }
    if (t.matches('[data-sm-split-field="dependsOnIndex"]')) {
      const idx = Number(t.dataset.smSplitIdx);
      if (S.splitItems[idx]) {
        S.splitItems[idx].dependsOnIndex = Number(t.value);
        saveSplitDraftForCurrentTask(true);
        renderTaskSplitModal();
      }
      return;
    }
    if (t.matches('[data-sm-split-field="role"]')) {
      const idx = Number(t.dataset.smSplitIdx);
      const it = S.splitItems[idx];
      if (it) {
        const rm = splitRoleMeta(t.value);
        it.role = rm.value;
        it.roleLabel = rm.label;
        it.ownerScope = rm.owner;
        it.assigneeReason = '';
        const saved = S.splitProposal?.savedRoleAssignees?.[rm.value];
        if (rm.owner === 'self' && S.splitProposal?.currentUserId) {
          it.assigneeId = S.splitProposal.currentUserId;
          it.assigneeName = S.splitProposal.currentUserName || '';
        } else if (saved && saved.id) {
          it.assigneeId = saved.id;
          it.assigneeName = saved.name || saved.id;
        } else {
          // Clear stale self/previous assignee when switching to a colleague role with no saved default!
          it.assigneeId = '';
          it.assigneeName = '';
        }
        if (it.createYunxiao && S.splitProposal?.canCreateYunxiao) {
          it.createLocalTask = rm.owner === 'self';
        }
        saveSplitDraftForCurrentTask(true);
        renderTaskSplitModal();
      }
      return;
    }
    if (t.matches('[data-sm-split-field="assigneeId"]')) {
      const idx = Number(t.dataset.smSplitIdx);
      const it = S.splitItems[idx];
      if (it) {
        const uid = String(t.value || '');
        const rm = splitRoleMeta(it.role);
        const mem = (S.splitProposal?.members || []).find(m => m.id === uid);
        it.assigneeId = uid;
        it.assigneeName = mem ? mem.name : (uid ? (t.options?.[t.selectedIndex]?.textContent || uid) : '');
        it.assigneeReason = '';
        if (uid && S.splitProposal?.currentUserId) {
          it.ownerScope = uid === S.splitProposal.currentUserId ? 'self' : 'other';
        } else {
          it.ownerScope = rm.owner;
        }
        if (it.createYunxiao && S.splitProposal?.canCreateYunxiao) {
          it.createLocalTask = it.ownerScope === 'self';
        }
        saveSplitDraftForCurrentTask(true);
        renderTaskSplitModal();
      }
      return;
    }
    if (t.matches('[data-sm-split-field="workitemCategory"]')) {
      const idx = Number(t.dataset.smSplitIdx);
      const it = S.splitItems[idx];
      if (it) {
        const cat = t.value === 'Req' ? 'Req' : (t.value === 'Bug' ? 'Bug' : 'Task');
        const wt = resolveSplitTypeForCat(S.splitProposal, cat);
        it.workitemCategory = cat;
        it.workitemTypeId = wt.id;
        it.workitemTypeName = wt.name;
        saveSplitDraftForCurrentTask(true);
        renderTaskSplitModal();
      }
      return;
    }
    if (t.matches('[data-sm-split-field="workitemTypeId"]')) {
      const idx = Number(t.dataset.smSplitIdx);
      const it = S.splitItems[idx];
      if (it) {
        const wtId = String(t.value || '');
        const wtObj = (S.splitProposal?.workitemTypes || []).find(w => w.id === wtId);
        it.workitemTypeId = wtId;
        it.workitemTypeName = wtObj?.name || t.options?.[t.selectedIndex]?.textContent || '';
        saveSplitDraftForCurrentTask(true);
        renderTaskSplitModal();
      }
      return;
    }
    if (t.matches('[data-sm-split-field="sprintId"]')) {
      const idx = Number(t.dataset.smSplitIdx);
      const it = S.splitItems[idx];
      if (it) {
        const spId = String(t.value || '');
        const spObj = (S.splitProposal?.sprints || []).find(s => s.id === spId);
        it.sprintId = spId;
        it.sprintName = spObj?.name || '';
        saveSplitDraftForCurrentTask(true);
        renderTaskSplitModal();
      }
      return;
    }
    if (t.matches('[data-sm-split-yx-sprint-all]')) {
      const spId = String(t.value || '');
      const spObj = (S.splitProposal?.sprints || []).find(s => s.id === spId);
      S.splitDefaultSprintId = spId;
      for (const it of S.splitItems || []) {
        it.sprintId = spId;
        it.sprintName = spObj?.name || '';
      }
      saveSplitDraftForCurrentTask(true);
      renderTaskSplitModal();
      return;
    }
    if (t.matches('[data-sm-split-field="versionId"]')) {
      const idx = Number(t.dataset.smSplitIdx);
      const it = S.splitItems[idx];
      if (it) {
        const vid = String(t.value || '').trim();
        it.versionIds = vid ? [vid] : [];
        saveSplitDraftForCurrentTask(true);
        renderTaskSplitModal();
      }
      return;
    }
    if (t.matches('[data-sm-split-field="verifierId"]')) {
      const idx = Number(t.dataset.smSplitIdx);
      const it = S.splitItems[idx];
      if (it) {
        it.verifierId = String(t.value || '').trim();
        saveSplitDraftForCurrentTask(true);
        renderTaskSplitModal();
      }
      return;
    }
    if (t.matches('[data-sm-split-add-member]')) {
      const idx = Number(t.dataset.smSplitIdx);
      const key = t.dataset.smSplitAddMember;
      const mid = String(t.value || '').trim();
      const it = S.splitItems[idx];
      if (it && mid && (key === 'participantIds' || key === 'trackerIds')) {
        const arr = Array.isArray(it[key]) ? [...it[key]] : [];
        if (!arr.includes(mid)) arr.push(mid);
        it[key] = arr;
        saveSplitDraftForCurrentTask(true);
        renderTaskSplitModal();
      }
      return;
    }
    if (t.matches('[data-sm-split-toggle]')) {
      const idx = Number(t.dataset.smSplitIdx);
      const key = t.dataset.smSplitToggle;
      const it = S.splitItems[idx];
      if (it && (key === 'createYunxiao' || key === 'createLocalTask')) {
        it[key] = Boolean(t.checked);
        // Never allow both toggles off simultaneously (prevents dead orphan split records)
        if (!it.createYunxiao && !it.createLocalTask) {
          if (key === 'createYunxiao') {
            it.createLocalTask = true;
          } else if (S.splitProposal?.canCreateYunxiao) {
            it.createYunxiao = true;
          } else {
            it.createLocalTask = true;
          }
        }
        saveSplitDraftForCurrentTask(true);
        renderTaskSplitModal();
      }
      return;
    }

    if (t.id === 'smDiffFileSel') {
      openInlineDiffModal(S.diffTaskId, t.value);
      return;
    }

    if (t.matches('[data-sm-act-check]')) {
      const key = t.dataset.smActCheck;
      clearActDelAllArm();
      if (t.checked) S.actSelected.add(key); else S.actSelected.delete(key);
      renderActivityPopover();
      return;
    }
    if (t.matches('[data-sm-act-select-all]')) {
      const data = collectActivityData();
      const tabKeys = getActivityDeletableKeys(data, S.actTab);
      clearActDelAllArm();
      if (t.checked) tabKeys.forEach(k => S.actSelected.add(k));
      else tabKeys.forEach(k => S.actSelected.delete(k));
      renderActivityPopover();
      return;
    }

    if (t.matches('[data-sm-bc-check]')) {
      const id = t.dataset.smBcCheck;
      if (S.batchCloseRows[id]) S.batchCloseRows[id].checked = Boolean(t.checked);
      renderBatchCloseModal();
      return;
    }
    if (t.matches('[data-sm-bc-sync]')) {
      const id = t.dataset.smBcSync;
      if (S.batchCloseRows[id]) S.batchCloseRows[id].syncRemote = Boolean(t.checked);
      return;
    }

    if (t.id === 'smWtDaysSel') {
      await scanWorktreeClean(Number(t.value));
      return;
    }
    if (t.matches('[data-sm-wt-check]')) {
      const id = t.dataset.smWtCheck;
      if (t.checked) S.wtSelected.add(id); else S.wtSelected.delete(id);
      renderWorktreeCleanModal();
      return;
    }

    if (t.matches('[data-sm-lesson-toggle]')) {
      const id = t.dataset.smLessonToggle;
      await runGuarded('sm:toggleLesson:' + id, t, async () => {
        const ls = (S.radarData?.lessons || []).find(l => l.id === id);
        if (!ls) return;
        const prev = ls.enabled;
        const nextEnabled = Boolean(t.checked);
        ls.enabled = nextEnabled;
        const applyRowState = (enabled) => {
          const chk = t.isConnected ? t : document.querySelector(`[data-sm-lesson-toggle="${CSS.escape(id)}"]`);
          if (chk) chk.checked = Boolean(enabled);
          const row = chk?.closest?.('[data-sm-lesson-row]')
            || document.querySelector(`[data-sm-lesson-row="${CSS.escape(id)}"]`)
            || chk?.closest?.('label')?.parentElement?.parentElement;
          if (row) row.style.opacity = enabled ? '1' : '.58';
        };
        applyRowState(nextEnabled);
        try {
          await callBackend('saveQualityLesson', {
            id: ls.id,
            project: ls.project || '',
            repo: ls.repo || '',
            title: ls.title,
            rule: ls.rule,
            enabled: ls.enabled,
            evidenceCount: Number(ls.evidenceCount || 0),
            sourceTaskIds: Array.isArray(ls.sourceTaskIds) ? ls.sourceTaskIds : [],
          });
          toast(ls.enabled ? '已启用该避坑规范' : '已停用该避坑规范');
        } catch (err) {
          ls.enabled = prev;
          applyRowState(prev);
          toast('更新状态失败：' + errMsg(err), 'warn');
        }
      });
      return;
    }
  }

  function handleWindowKeydownCapture(e) {
    if (_smImeComposing || e.isComposing || e.keyCode === 229 || (e.key === 'Enter' && (performance.now() - _smLastCompEndAt) < 60)) return;
    const core = C();
    const topModal = core?.getTopOpenModal ? core.getTopOpenModal() : null;

    if ((e.ctrlKey || e.metaKey) && e.key === 'Enter' && e.target?.id === 'smClarifyAskInput' && S.splitTaskId && !S.splitLoading) {
      e.preventDefault();
      e.stopImmediatePropagation();
      runClarificationFollowUp();
      return;
    }

    if ((e.ctrlKey || e.metaKey) && e.key === 'Enter' && e.target?.id === 'smSplitExtraPrompt' && S.splitTaskId && !S.splitLoading) {
      e.preventDefault();
      e.stopImmediatePropagation();
      fetchSplitProposal(S.splitTaskId, true, S.splitMode || '');
      return;
    }

    // Enhanced Command Palette navigation
    const cmdModal = $('#cmdModal');
    if (cmdModal?.classList.contains('open') && (!topModal || topModal === cmdModal) && $('#cmdList')?.dataset?.smartEnhanced === '1') {
      if (e.key === 'ArrowDown') {
        e.preventDefault();
        e.stopImmediatePropagation();
        if (S.cmdItems.length) {
          S.cmdActiveIdx = (S.cmdActiveIdx + 1) % S.cmdItems.length;
          renderEnhancedCmdList();
        }
        return;
      }
      if (e.key === 'ArrowUp') {
        e.preventDefault();
        e.stopImmediatePropagation();
        if (S.cmdItems.length) {
          S.cmdActiveIdx = (S.cmdActiveIdx - 1 + S.cmdItems.length) % S.cmdItems.length;
          renderEnhancedCmdList();
        }
        return;
      }
      if (e.key === 'Enter') {
        if (e.target?.closest?.('[data-sm-cmd-tab]')) return;
        e.preventDefault();
        e.stopImmediatePropagation();
        const item = S.cmdItems[S.cmdActiveIdx];
        if (!item) return;
        closeSmartModal('cmdModal');
        item.run?.();
        return;
      }
      if (e.key === 'Tab') {
        e.preventDefault();
        e.stopImmediatePropagation();
        const order = ['all', 'cmd', 'task', 'fulltext'];
        const curIdx = order.indexOf(S.cmdTab);
        S.cmdTab = order[(curIdx + (e.shiftKey ? order.length - 1 : 1)) % order.length];
        S.cmdActiveIdx = 0;
        renderEnhancedCmdList();
        return;
      }
      if (e.key === 'Escape') {
        e.preventDefault();
        e.stopImmediatePropagation();
        closeSmartModal('cmdModal');
        return;
      }
    }

    // Quick Capture submit shortcut (Ctrl+Enter or Enter inside single-line text input)
    const qcModal = $('#quickCaptureModal');
    if (qcModal?.classList.contains('open') && (!topModal || topModal === qcModal)) {
      if ((e.ctrlKey || e.metaKey) && e.key === 'Enter') {
        e.preventDefault();
        if (S.qcParsing || $('#smQcSubmitBtn')?.disabled) return;
        submitQuickCapture($('#smQcSubmitBtn'));
        return;
      }
      if (e.key === 'Enter' && e.target?.tagName === 'INPUT'
        && !['checkbox', 'radio', 'file', 'button', 'submit'].includes(String(e.target.type || '').toLowerCase())) {
        e.preventDefault();
        if (S.qcParsing || $('#smQcSubmitBtn')?.disabled) return;
        submitQuickCapture($('#smQcSubmitBtn'));
        return;
      }
    }

    const inField = Boolean(e.target && (e.target.tagName === 'TEXTAREA' || e.target.tagName === 'INPUT' || e.target.tagName === 'SELECT'));
    // Inline diff comment Ctrl+Enter submit & keyboard file switching ([ / ] or Alt+Arrow)
    const diffModal = $('#inlineDiffModal');
    if (diffModal?.classList.contains('open') && (!topModal || topModal === diffModal)) {
      if ((e.ctrlKey || e.metaKey) && e.key === 'Enter' && e.target?.id === 'smDiffLineComment') {
        e.preventDefault();
        $('[data-sm-diff-send]')?.click();
        return;
      }
      if (!inField && (e.key === '[' || (e.altKey && e.key === 'ArrowLeft'))) {
        e.preventDefault();
        $('#inlineDiffModal [data-sm-diff-nav="-1"]:not(:disabled)')?.click();
        return;
      }
      if (!inField && (e.key === ']' || (e.altKey && e.key === 'ArrowRight'))) {
        e.preventDefault();
        $('#inlineDiffModal [data-sm-diff-nav="1"]:not(:disabled)')?.click();
        return;
      }
    }

    if ((e.ctrlKey || e.metaKey) && e.key === 'Enter' && e.target?.matches?.('[data-sm-clarify-sync-draft]')) {
      e.preventDefault();
      document.querySelector('[data-sm-clarify-send-sync]:not(:disabled)')?.click();
      return;
    }
    if ((e.ctrlKey || e.metaKey) && e.key === 'Enter') {
      const relModal = e.target?.closest?.('#smRelManifestModal.open, #smRelMarkModal.open, #smRelBatchVerModal.open, #smRelArchiveModal.open, #smRelRollbackModal.open, #smRelPromoteModal.open');
      if (relModal && (!topModal || topModal === relModal) && !document.querySelector('#smRelExtractPopover, #smRelMoreMenu, #smRelExecMenu, .sm-rel-pipe-pop')) {
        e.preventDefault();
        relModal.querySelector('.modal-ft .btn.primary:not(:disabled), .modal-ft .btn.danger:not(:disabled)')?.click();
        return;
      }
    }
    if (!inField && e.key === '/' && C()?.ui?.activePanel === 'releases' && !C()?.getTopOpenModal?.()) {
      const searchInp = document.querySelector('[data-sm-rel-search]');
      if (searchInp) {
        e.preventDefault();
        searchInp.focus();
        searchInp.select?.();
        return;
      }
    }
    if (e.target?.matches?.('[data-sm-split-handoff-search]')) {
      const listEl = $('#smSplitHandoffList');
      const btns = listEl ? [...listEl.querySelectorAll('[data-sm-split-handoff-pick]')] : [];
      if (btns.length && (e.key === 'ArrowDown' || e.key === 'ArrowUp')) {
        e.preventDefault();
        const curIdx = btns.findIndex(b => b.classList.contains('is-selected'));
        const nextIdx = e.key === 'ArrowDown'
          ? (curIdx + 1) % btns.length
          : (curIdx <= 0 ? btns.length - 1 : curIdx - 1);
        btns[nextIdx]?.click();
        btns[nextIdx]?.scrollIntoView({ block: 'nearest' });
        return;
      }
      if (e.key === 'Enter' && !S.imeComposing) {
        e.preventDefault();
        const actBtn = btns.find(b => b.classList.contains('is-selected')) || btns[0];
        if (actBtn && !actBtn.classList.contains('is-selected')) actBtn.click();
        const editorEl = S.splitHandoffSourceMode ? $('#splitHandoffNoteSrc') : $('#splitHandoffWysiwyg');
        editorEl?.focus();
        return;
      }
    }
    if (e.key === 'Enter' && (e.ctrlKey || e.metaKey) && (e.target?.matches?.('[data-sm-split-handoff-note]') || e.target?.closest?.('#splitHandoffWysiwyg'))) {
      e.preventDefault();
      $('#smSplitHandoffConfirmBtn:not(:disabled)')?.click();
      return;
    }
    // Escape closes child textarea edit mode -> popovers -> topmost smart modal in clean priority order
    if (e.key === 'Escape') {
      if (e.target?.matches?.('textarea[data-sm-split-field="description"], textarea[data-sm-split-field="acceptance"], textarea[data-sm-split-field="yunxiaoDescription"]')) {
        const idx = Number(e.target.dataset.smSplitIdx);
        const rawField = e.target.dataset.smSplitField;
        const it = S.splitItems?.[idx];
        if (it) {
          e.preventDefault();
          e.stopImmediatePropagation();
          if (rawField === 'yunxiaoDescription') it._yxPreviewTab = 'render';
          else it[rawField === 'acceptance' ? '_accMode' : '_descMode'] = 'preview';
          renderTaskSplitModal();
          return;
        }
      }
      if (S.splitHandoffOpen && $('#splitHandoffModal')?.classList.contains('open')) {
        e.preventDefault();
        e.stopImmediatePropagation();
        closeSplitHandoffModal();
        return;
      }
      if ($('#splitMembersModal')?.classList.contains('open')) {
        e.preventDefault();
        e.stopImmediatePropagation();
        closeSmartModal('splitMembersModal');
        return;
      }
      if (S.splitClarifySyncOpen) {
        e.preventDefault();
        e.stopImmediatePropagation();
        S.splitClarifySyncOpen = false;
        renderTaskSplitModal();
        return;
      }
      if (S.splitWbCompactOrigOpen) {
        e.preventDefault();
        e.stopImmediatePropagation();
        S.splitWbCompactOrigOpen = false;
        renderSplitWorkbenchPanel($('#mainStage'), { panes: 'all' });
        return;
      }
      if (document.querySelector('#smRelMoreMenu, #smRelExecMenu, .sm-rel-pipe-pop')) {
        e.preventDefault();
        e.stopImmediatePropagation();
        closeReleaseFloatingMenus();
        closeReleasePipePopover();
        return;
      }
      // Let higher-layer popovers/menus (global right-click menu, date picker, slash menu, overflow menu) handle Esc first!
      if ($('#globalCtxMenu')?.classList.contains('open')
        || $('#taskCtxMenu')?.classList.contains('open')
        || $('#dtPickerPop')?.classList.contains('open')
        || $('#inlineEditPop')?.classList.contains('open')
        || $('#shSelectPop')?.classList.contains('open')
        || $('#shComboPop')?.classList.contains('open')
        || $('#shQuickPop')?.classList.contains('open')
        || $('#selActPop')?.classList.contains('open')
        || document.querySelector('.term-slash-menu.open, .sb-more-menu.open')) {
        return;
      }
      if ($('#smRelExtractPopover')) {
        e.preventDefault();
        e.stopImmediatePropagation();
        closeReleaseExtractPopover();
        return;
      }
      if (S.actOpen || $('#activityPop')?.classList.contains('open')) {
        e.preventDefault();
        e.stopImmediatePropagation();
        toggleActivityPopover(false);
        return;
      }
      if (S.splitHandoffOpen && $('#splitHandoffModal')?.classList.contains('open')) {
        e.preventDefault();
        e.stopImmediatePropagation();
        closeSplitHandoffModal();
        return;
      }
      if (S.splitRepoPickerOpen || S.splitRulesOpen || S.splitRolesManageOpen) {
        e.preventDefault();
        e.stopImmediatePropagation();
        S.splitRepoPickerOpen = false;
        S.splitRulesOpen = false;
        S.splitRolesManageOpen = false;
        renderTaskSplitModal();
        return;
      }
      const smartModals = ['splitHandoffModal', 'splitMembersModal', 'inlineDiffModal', 'rollbackModal', 'taskSplitModal', 'batchCloseModal', 'worktreeCleanModal', 'quickCaptureModal', 'reviewWorkbenchModal', 'onboardingModal', 'smRelManifestModal', 'smRelContextModal', 'smRelAnalysisModal', 'smRelMarkModal', 'smRelBatchVerModal', 'smRelArchiveModal', 'smRelPromoteModal', 'smRelRollbackModal'];
      if (core?.getTopOpenModal) {
        const top = core.getTopOpenModal();
        if (top && smartModals.includes(top.id)) {
          e.preventDefault();
          e.stopImmediatePropagation();
          if (top.id === 'onboardingModal') {
            if (S.obCanClose === true) closeSmartModal('onboardingModal');
            return;
          }
          closeSmartModal(top.id);
          return;
        }
      } else {
        for (const mid of smartModals) {
          const m = $('#' + mid);
          if (m?.classList.contains('open')) {
            e.preventDefault();
            e.stopImmediatePropagation();
            if (mid === 'onboardingModal') {
              if (S.obCanClose === true) closeSmartModal('onboardingModal');
              return;
            }
            closeSmartModal(mid);
            return;
          }
        }
      }
    }
  }

  function isTextEditableTarget(el) {
    if (!el || el.nodeType !== 1) return false;
    if (el.isContentEditable) return true;
    if (el.tagName === 'TEXTAREA') return !el.readOnly && !el.disabled;
    if (el.tagName === 'INPUT') {
      const tp = String(el.type || 'text').toLowerCase();
      return !el.readOnly && !el.disabled && !['file', 'checkbox', 'radio', 'button', 'submit', 'reset', 'range', 'color', 'hidden', 'image'].includes(tp);
    }
    return false;
  }

  function shouldPreferNativeTextPaste(e, files) {
    const plain = String(e.clipboardData?.getData('text/plain') || '');
    if (!plain.trim()) return false;
    if (!isTextEditableTarget(e.target) && !isTextEditableTarget(document.activeElement)) return false;
    return true;
  }

  async function handleDocumentPaste(e) {
    const topModal = C()?.getTopOpenModal ? C().getTopOpenModal() : null;
    const qcOpen = $('#quickCaptureModal')?.classList.contains('open') && (!topModal || topModal.id === 'quickCaptureModal');
    const splitModalOpen = $('#taskSplitModal')?.classList.contains('open') && (!topModal || topModal.id === 'taskSplitModal');
    const splitPanelOpen = !topModal && C()?.ui?.activePanel === 'split' && Boolean(S.splitTaskId);
    if (!qcOpen && !splitModalOpen && !splitPanelOpen) return;
    // Never hijack paste inside search inputs, title inputs, or unrelated modals/drawers.
    const ae = document.activeElement;
    if (ae?.matches?.('.sm-swb-search, .sm-split-repo-search, .sm-split-handoff-search, .sm-split-handoff-note, .sm-split-title-inp')) {
      return;
    }
    const items = [...(e.clipboardData?.items || [])];
    const files = items.filter(it => it.kind === 'file').map(it => it.getAsFile()).filter(Boolean);
    if (!files.length) return;
    if (shouldPreferNativeTextPaste(e, files)) return;
    e.preventDefault();
    if (qcOpen) {
      await addQuickCaptureFiles(files);
    } else if (splitModalOpen || splitPanelOpen) {
      const activeRow = ae?.closest?.('[data-sm-split-row]');
      const rowIdx = activeRow ? Number(activeRow.dataset.smSplitRow) : -1;
      if (rowIdx >= 0) {
        await addSplitItemFiles(rowIdx, files);
      } else {
        await addSplitFiles(files);
      }
    }
  }

  /* ========================================================================
     3-Step First-Run Onboarding Wizard (Role Profile + Sources + Cloud AI)
     ======================================================================== */

  function captureOnboardingInputs() {
    if ($('#obCloudProto')) S.obCloudProto = $('#obCloudProto').value || 'openai';
    if ($('#obCloudBase')) S.obCloudBase = $('#obCloudBase').value.trim();
    if ($('#obCloudKey')) S.obCloudKey = $('#obCloudKey').value.trim();
    if ($('#obCloudModel')) S.obCloudModel = $('#obCloudModel').value.trim();
    if ($('#obApplyTplCb')) S.obApplyTemplates = Boolean($('#obApplyTplCb').checked);
    if ($('#obDtSelfAliases')) S.obDtSelfAliases = $('#obDtSelfAliases').value.trim();
    if ($('#obDtWatchGroups')) S.obDtWatchGroups = $('#obDtWatchGroups').value.trim();
    if ($('#obAutostartCb')) S.obAutostart = Boolean($('#obAutostartCb').checked);
  }

  function refreshOnboardingIfOpen() {
    if ($('#onboardingModal')?.classList.contains('open')) {
      captureOnboardingInputs();
      renderOnboardingModal();
    }
  }

  function onSettingsModalClosed() {
    if (!S.obReturnOnSettingsClose) return;
    S.obReturnOnSettingsClose = false;
    setTimeout(() => {
      renderOnboardingModal();
      openModal($('#onboardingModal'));
    }, 60);
  }

  function openOnboardingWizard(allowClose = true) {
    const core = C();
    const cfg = core?.ui?.snap?.settings || {};
    S.obStep = 1;
    // On a brand-new first run (allowClose === false), default highlight to zero-setup 'ops' so Skip never traps a non-dev user!
    S.obRole = allowClose
      ? (cfg.roleProfile && cfg.roleProfile !== 'custom' ? cfg.roleProfile : (core?.getRoleProfile?.() || 'dev'))
      : 'ops';
    S.obImportedFeatures = null;
    const hasCustomTpls = Array.isArray(cfg.promptTemplates) && cfg.promptTemplates.length > 0;
    S.obApplyTemplates = !allowClose || !hasCustomTpls;
    S.obDtSelfAliases = (cfg.dingTalkSelfAliases || []).join(', ');
    S.obDtWatchGroups = (cfg.dingTalkWatchGroups || []).join(', ');
    S.obAutostart = Boolean(cfg.autostartEnabled);
    S.obCloudProto = cfg.cloudAiProtocol || 'openai';
    S.obCloudBase = cfg.cloudAiBaseUrl || cfg.polishBaseUrl || '';
    S.obCloudKey = '';
    S.obCloudModel = cfg.cloudAiModel || cfg.polishModel || '';
    S.obCloudTestRes = null;
    S.obCloudTesting = false;
    S.obSaving = false;
    S.obCanClose = Boolean(allowClose);
    renderOnboardingModal();
    openModal($('#onboardingModal'));
  }

  async function finishOnboardingWizard(skipped) {
    if (S.obSaving) return;
    S.obSaving = true;
    renderOnboardingModal();
    const core = C();
    try {
      const role = S.obRole || 'ops';
      const payload = {
        roleProfile: role,
        applyPromptTemplates: !skipped && Boolean(S.obApplyTemplates),
        completeOnboarding: true,
      };
      if (S.obImportedFeatures) {
        payload.features = S.obImportedFeatures;
      }
      if (!skipped) {
        if (S.obCloudProto) payload.cloudAiProtocol = S.obCloudProto;
        if (S.obCloudBase) payload.cloudAiBaseUrl = S.obCloudBase;
        if (S.obCloudKey) payload.cloudAiApiKey = S.obCloudKey;
        if (S.obCloudModel) payload.cloudAiModel = S.obCloudModel;
        const aliases = String(S.obDtSelfAliases || '').split(/[,，]/).map(s => s.trim()).filter(Boolean);
        if (aliases.length) payload.dingTalkSelfAliases = aliases;
        const groups = String(S.obDtWatchGroups || '').split(/[,，]/).map(s => s.trim()).filter(Boolean);
        if (groups.length) payload.dingTalkWatchGroups = groups;
        if (typeof S.obAutostart === 'boolean') payload.autostartEnabled = S.obAutostart;
      }
      const snap = await callBackend('applyRoleProfile', payload);
      if (snap) core?.setSnapshot(snap);
      closeModal($('#onboardingModal'));
      toast(skipped ? '已跳过引导；如钉钉或来源有未就绪项，底部状态栏会标出并支持点击直达设置' : '配置已生效，欢迎使用星舵！随时可在「设置 → 模式与协作」调整');
    } catch (err) {
      toast('保存引导配置失败：' + errMsg(err), 'warn');
    } finally {
      S.obSaving = false;
      if ($('#onboardingModal')?.classList.contains('open')) renderOnboardingModal();
    }
  }

  function renderOnboardingModal() {
    const modal = $('#onboardingModal');
    const box = ensureModalBox(modal, 'onboard-box');
    if (!box) return;
    const core = C();
    const cfg = core?.ui?.snap?.settings || {};
    const srcs = core?.ui?.snap?.sources || [];
    const stations = core?.ui?.snap?.stations || [];
    const roles = core?.ROLE_META || [];
    const featMap = core?.DEFAULT_FEATURES_BY_ROLE?.[S.obRole] || {};
    const findSrc = id => srcs.find(s => s.id === id) || { ready: false };
    const dtReady = findSrc('dingtalk_t3').ready;
    const didaReady = findSrc('dida365').ready;
    const yxReady = findSrc('yunxiao').ready;
    const cliReadyCnt = stations.filter(s => s.id !== 'cloud_ai' && !s.isCustom && s.ready).length;

    const dwsSt = core?.ui?.snap?.dwsStatus || {};
    const dwsInstalled = Boolean(dwsSt.path);
    const dwsReady = Boolean(dwsSt.ready);
    const dwsUserName = String(dwsSt.userName || '').trim();
    const dwsInstalling = Boolean(core?.ui?.dwsInstalling);
    const dwsLoggingIn = Boolean(core?.ui?.dwsLoggingIn);
    const dwsLoginURL = String(core?.ui?.dwsLoginURL || '');
    const dwsLoginOpenErr = String(core?.ui?.dwsLoginOpenErr || '');
    const didaInFlight = Boolean(core?.ui?.didaOAuthInFlight);
    const didaOAuthURL = String(core?.ui?.didaOAuthURL || '');
    const didaOAuthOpenErr = String(core?.ui?.didaOAuthOpenErr || '');
    const repos = cfg.repos || [];
    const hasCloudConfigured = Boolean((S.obCloudBase || cfg.cloudAiBaseUrl) && (S.obCloudKey || cfg.hasCloudAiApiKey));
    const hasAnyAI = cliReadyCnt > 0 || hasCloudConfigured;
    const isPortable = Boolean(core?.ui?.appInfo?.portable);

    const steps = [
      { n: 1, title: '选择你的岗位模式' },
      { n: 2, title: '接入消息与待办' },
      { n: 3, title: 'AI 助手与工作区' },
    ];

    let bodyHtml = '';
    if (S.obStep === 1) {
      bodyHtml = `
        <div style="display:flex;align-items:center;justify-content:flex-end;gap:8px;flex-wrap:wrap">
          <div>
            <button type="button" class="btn" id="obImportPresetBtn" style="height:28px;font-size:12px">导入团队配置 (.json)</button>
            <input type="file" id="obImportPresetFile" accept=".json,application/json" style="display:none" />
          </div>
        </div>
        <div class="role-grid">
          ${roles.map(r => `
            <button type="button" class="role-card ${S.obRole === r.id ? 'active' : ''}" data-ob-role="${esc(r.id)}">
              <div class="role-card-hd">
                <span class="role-card-title">${esc(r.title)}</span>
                <span class="role-card-badge">${S.obRole === r.id ? '已选择 ✓' : esc(r.badge)}</span>
              </div>
              <div class="role-card-desc">${esc(r.desc)}</div>
            </button>`).join('')}
        </div>
        <label style="display:inline-flex;align-items:center;gap:6px;font-size:12px;color:var(--text-2);cursor:pointer">
          <input type="checkbox" id="obApplyTplCb" ${S.obApplyTemplates ? 'checked' : ''} />
          <span>${S.obApplyTemplates ? '同时装载该岗位的常用 AI 快捷指令模板（推荐）' : '同时补齐该岗位的常用 AI 快捷指令模板（保留已有自定义模板）'}</span>
        </label>`;
    } else if (S.obStep === 2) {
      const dtStatusBadge = dwsReady
        ? `<span style="color:var(--ok)">已登录${dwsSt.corpName ? ' · ' + esc(dwsSt.corpName) : ''}${dwsUserName ? ' · ' + esc(dwsUserName) : ''}</span>`
        : (dwsInstalled ? '<span style="color:var(--warn)">待扫码授权</span>' : '未安装 dws');
      bodyHtml = `
        <div class="ob-sub-box">
          <div style="display:flex;align-items:center;justify-content:space-between;gap:10px;flex-wrap:wrap">
            <div class="ob-src-info">
              <strong>钉钉消息自动建待办 · ${dtStatusBadge}</strong>
              <span>自动识别群聊 @我 与私聊任务，支持一键 AI 润色后直接回复钉钉。</span>
            </div>
            <div class="ob-src-acts">
              ${!dwsInstalled ? `<button type="button" class="btn primary" id="obInstallDwsBtn" ${dwsInstalling ? 'disabled' : ''}>${dwsInstalling ? '正在安装 dws...' : '一键安装 dws'}</button>` : ''}
              ${dwsInstalled && !dwsReady ? `<button type="button" class="btn primary" id="obLoginDwsBtn" ${dwsLoggingIn ? 'disabled' : ''}>${dwsLoggingIn ? '等待浏览器扫码...' : '浏览器扫码登录'}</button>` : ''}
              <button type="button" class="btn" data-ob-open-settings="dingtalk">高级设置</button>
            </div>
          </div>
          ${dwsLoggingIn ? `
            <div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap;padding-top:2px">
              ${dwsLoginURL ? `<button type="button" class="btn" id="btnDwsReopenAuth" style="height:24px;font-size:11px">重新打开浏览器</button><button type="button" class="btn" id="btnDwsCopyAuth" style="height:24px;font-size:11px">复制授权链接</button>` : ''}
              <button type="button" class="btn" id="btnDwsCancelAuth" style="height:24px;font-size:11px">取消</button>
              <span style="font-size:11px;color:${dwsLoginOpenErr ? 'var(--warn)' : 'var(--text-3)'}">${dwsLoginOpenErr ? esc(dwsLoginOpenErr) : (dwsLoginURL ? '浏览器未弹出时可复制链接手动打开扫码' : '正在获取钉钉授权链接...')}</span>
            </div>` : ''}
          <div class="s-grid-2" style="padding-top:4px;border-top:1px solid var(--line)">
            <div class="s-field">
              <label><span>本人称呼别名（重要 · 防自回复误建待办）</span></label>
              <input class="native-input" id="obDtSelfAliases" style="height:28px" value="${esc(S.obDtSelfAliases || '')}" placeholder="${dwsUserName ? `已自动识别「${esc(dwsUserName)}」，可补花名如：老王, 小王` : '例如：张三, 小张（逗号分隔）'}" />
              ${dwsUserName ? '' : `<span style="font-size:10.5px;color:var(--text-3)">扫码后会自动读取钉钉姓名，也可提前填写常用称呼</span>`}
            </div>
            <div class="s-field">
              <label><span>重点关注群（可选 · 不 @我 也会关注）</span></label>
              <input class="native-input" id="obDtWatchGroups" style="height:28px" value="${esc(S.obDtWatchGroups || '')}" placeholder="例如：研发沟通群, 线上告警群" />
            </div>
          </div>
        </div>
        ${featMap.dida365 ? `
        <div class="ob-sub-box">
          <div style="display:flex;align-items:center;justify-content:space-between;gap:10px;flex-wrap:wrap">
            <div class="ob-src-info">
              <strong>滴答清单双向同步 · ${didaReady ? '<span style="color:var(--ok)">已就绪</span>' : '未连接'}</strong>
              <span>同步清单任务与截止时间，在星舵里修改时间或完结会双向回写滴答。</span>
            </div>
            <div class="ob-src-acts">
              ${!didaReady ? `<button type="button" class="btn primary" id="obDidaOAuthBtn" ${didaInFlight ? 'disabled' : ''}>${didaInFlight ? (didaOAuthURL ? '等待浏览器授权...' : '正在获取链接...') : '浏览器一键授权'}</button>` : ''}
              <button type="button" class="btn" data-ob-open-settings="dida">${didaReady ? '查看配置' : '高级设置'}</button>
            </div>
          </div>
          ${didaInFlight ? `
            <div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap;padding-top:2px">
              ${didaOAuthURL ? `<button type="button" class="btn" id="btnDidaReopenAuth" style="height:24px;font-size:11px">重新打开浏览器</button><button type="button" class="btn" id="btnDidaCopyAuth" style="height:24px;font-size:11px">复制授权链接</button>` : ''}
              <button type="button" class="btn" id="btnDidaCancelAuth" style="height:24px;font-size:11px">取消</button>
              <span style="font-size:11px;color:${didaOAuthOpenErr ? 'var(--warn)' : 'var(--text-3)'}">${didaOAuthOpenErr ? esc(didaOAuthOpenErr) : (didaOAuthURL ? '浏览器未弹出时可复制链接手动打开授权' : '正在连接滴答清单授权服务...')}</span>
            </div>` : ''}
        </div>` : ''}
        ${featMap.yunxiaoSource ? `
        <div class="ob-sub-box">
          <div style="display:flex;align-items:center;justify-content:space-between;gap:10px;flex-wrap:wrap">
            <div class="ob-src-info">
              <strong>云效需求 / 缺陷同步 · ${yxReady ? '<span style="color:var(--ok)">已就绪</span>' : '未连接'}</strong>
              <span>打开浏览器复制云效个人访问令牌即可直连（无需本地插件），验收后可一键流转状态并评论。</span>
            </div>
            <div class="ob-src-acts">
              ${!yxReady ? `<button type="button" class="btn primary" id="obOpenYxPatBtn">打开浏览器获取令牌 ↗</button>` : ''}
              <button type="button" class="btn" data-ob-open-settings="yunxiao">${yxReady ? '查看配置' : '高级设置'}</button>
            </div>
          </div>
          ${!yxReady ? `
            <div style="display:flex;align-items:center;gap:6px;padding-top:4px;border-top:1px solid var(--line)">
              <input class="native-input" id="obYxTokenInput" type="password" style="flex:1;height:28px;font-family:var(--font-mono);font-size:11.5px" placeholder="粘贴云效个人访问令牌（pt-...，勾选组织管理只读 + 项目协作读写）" />
              <button type="button" class="btn primary" id="obSaveYxTokenBtn" style="height:28px;font-size:11.5px;flex-shrink:0">验证并保存</button>
            </div>` : ''}
        </div>` : ''}`;
    } else {
      const testRes = S.obCloudTestRes;
      bodyHtml = `
        ${S.obRole === 'dev' ? `
          <div class="ob-sub-box">
            <div style="display:flex;align-items:center;justify-content:space-between;gap:10px;flex-wrap:wrap">
              <div class="ob-src-info">
                <strong>本地研发工位（Orca / Claude / Codex / AGY 等）</strong>
                <span>当前已探测到 ${cliReadyCnt} 个可用本地工位；下方也可配置免环境的云端 AI 助手备用。</span>
              </div>
              <button type="button" class="btn" data-ob-open-settings="stations">管理工位</button>
            </div>
            <div style="padding-top:6px;border-top:1px solid var(--line);display:flex;flex-direction:column;gap:5px">
              <div style="display:flex;align-items:center;justify-content:space-between;gap:8px;flex-wrap:wrap">
                <span style="font-size:12px;font-weight:600;color:var(--text-1)">本地代码仓库</span>
                <button type="button" class="btn" id="obAddRepoBtn" style="height:25px;font-size:11.5px">+ 添加项目目录</button>
              </div>
              ${repos.length
                ? `<div class="ob-repo-chips">${repos.slice(0, 6).map(r => `<span class="ob-repo-chip" title="${esc(r.path)}">${esc(r.name || r.path)}</span>`).join('')}${repos.length > 6 ? `<span class="sm-muted">等共 ${repos.length} 个</span>` : ''}</div>`
                : `<span class="sm-muted">尚未添加本机代码目录；添加后派发研发任务会自动定位工作区并启用行级 Diff 与发版中心。</span>`}
            </div>
          </div>` : `
          <div class="sm-muted">填写一个大模型 API 接口（如公司统一中转地址、DeepSeek、OpenAI 或 Anthropic），无需安装任何开发软件就能直接让 AI 帮你写文档、理需求、拆待办与起草回复。</div>`}
        ${!hasAnyAI ? `<div style="font-size:11.5px;color:var(--warn);padding:7px 10px;border-radius:7px;border:1px solid rgba(var(--warn-rgb),0.36);background:rgba(var(--warn-rgb),0.08)">当前未检测到可用的本机 CLI 工位，建议配置下方云端 AI 接口，否则钉钉消息智能建待办和 AI 助手将无法运行。</div>` : ''}
        <div class="ob-sub-box">
          <div class="ob-src-info" style="margin-bottom:4px">
            <strong>云端 AI 助手（可选 · 免本地环境）</strong>
          </div>
          <div class="s-grid-2">
            <div class="s-field">
              <label><span>接口协议</span></label>
              <select class="native-sel" id="obCloudProto">
                <option value="openai" ${S.obCloudProto !== 'anthropic' ? 'selected' : ''}>OpenAI 兼容</option>
                <option value="anthropic" ${S.obCloudProto === 'anthropic' ? 'selected' : ''}>Anthropic 兼容</option>
              </select>
            </div>
            <div class="s-field">
              <label><span>模型名称</span></label>
              <input class="native-input" id="obCloudModel" value="${esc(S.obCloudModel)}" placeholder="如 gpt-4o-mini / deepseek-chat" />
            </div>
          </div>
          <div class="s-grid-2">
            <div class="s-field">
              <label><span>API Base URL</span></label>
              <input class="native-input" id="obCloudBase" value="${esc(S.obCloudBase)}" placeholder="如 https://api.openai.com/v1" />
            </div>
            <div class="s-field">
              <label><span>API Key</span></label>
              <input class="native-input" id="obCloudKey" type="password" value="${esc(S.obCloudKey)}" placeholder="${cfg.hasCloudAiApiKey ? '已保存密钥（留空保持不变）' : '输入 API Key（可留空稍后填）'}" />
            </div>
          </div>
          <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap;padding-top:2px">
            <button type="button" class="btn" id="obTestCloudBtn" ${S.obCloudTesting ? 'disabled' : ''}>${S.obCloudTesting ? '测试中…' : '测试连通性'}</button>
            ${testRes ? `<span style="font-size:11.5px;color:${testRes.ok ? 'var(--ok)' : 'var(--danger)'}">${testRes.ok ? `✓ 连通成功（${esc(testRes.model || '')} · ${testRes.latencyMs || 0}ms）` : `✕ ${esc(testRes.error || '连接失败')}`}</span>` : ''}
          </div>
        </div>
        ${!isPortable ? `
          <div style="display:flex;align-items:center;justify-content:space-between;padding:8px 11px;border-radius:8px;border:1px solid var(--line);background:var(--surf-sub)">
            <label style="display:inline-flex;align-items:center;gap:7px;font-size:12px;color:var(--text-1);cursor:pointer">
              <input type="checkbox" id="obAutostartCb" ${S.obAutostart ? 'checked' : ''} />
              <span>开机自动静默启动（后台持续收消息与同步待办）</span>
            </label>
          </div>` : ''}`;
    }

    box.innerHTML = `
      <div class="modal-hd">
        <div>
          <h3>欢迎使用星舵 StarHelm</h3>
        </div>
        ${S.obCanClose ? `<button type="button" class="icon-btn" data-sm-close-modal="onboardingModal" aria-label="关闭">${SM_ICONS.close}</button>` : ''}
      </div>
      <div class="onboard-steps">
        ${steps.map(st => `
          <div class="onboard-step ${S.obStep === st.n ? 'active' : (S.obStep > st.n ? 'done' : '')}" data-ob-step="${st.n}" style="cursor:pointer">
            <span class="ob-num">${S.obStep > st.n ? '✓' : st.n}</span>
            <span>${esc(st.title)}</span>
          </div>`).join('')}
      </div>
      <div class="onboard-body">${bodyHtml}</div>
      <div class="modal-ft">
        <button type="button" class="btn" id="obSkipBtn" ${S.obSaving ? 'disabled' : ''}>先跳过，稍后在设置里配置</button>
        <div style="display:flex;gap:7px">
          ${S.obStep > 1 ? `<button type="button" class="btn" id="obPrevBtn" ${S.obSaving ? 'disabled' : ''}>上一步</button>` : ''}
          ${S.obStep < 3
            ? `<button type="button" class="btn primary" id="obNextBtn">下一步 →</button>`
            : `<button type="button" class="btn primary" id="obFinishBtn" ${S.obSaving ? 'disabled' : ''} style="display:inline-flex;align-items:center;gap:5px">${S.obSaving ? '正在保存…' : `<span>完成并进入星舵</span>${SM_ICONS.check}`}</button>`}
        </div>
      </div>`;
  }

  let swbStickyRaf = 0;
  let swbStickyTargetEl = null;

  function syncSwbStickyHeaders(listEl) {
    if (!listEl) return;
    swbStickyTargetEl = listEl;
    if (swbStickyRaf) return;
    swbStickyRaf = requestAnimationFrame(() => {
      swbStickyRaf = 0;
      const el = swbStickyTargetEl;
      swbStickyTargetEl = null;
      if (!el || !el.isConnected) return;
      const sTop = el.scrollTop;
      const sRect = el.getBoundingClientRect();
      const headers = el.querySelectorAll('.sb-group-hd');
      const nextStuck = new Array(headers.length);
      for (let i = 0; i < headers.length; i++) {
        const hd = headers[i];
        if (sTop <= 0 || !hd.classList.contains('is-open')) {
          nextStuck[i] = false;
          continue;
        }
        const grp = hd.parentElement;
        const hdRect = hd.getBoundingClientRect();
        const grpRect = grp ? grp.getBoundingClientRect() : hdRect;
        nextStuck[i] = hdRect.top <= sRect.top + 1.5 && grpRect.top < sRect.top - 1 && grpRect.bottom > sRect.top + hdRect.height + 2;
      }
      for (let i = 0; i < headers.length; i++) {
        headers[i].classList.toggle('is-stuck', nextStuck[i]);
      }
    });
  }

  function init() {
    if (S.initialized) return;
    S.initialized = true;

    const core = C();
    const bindBackdrop = (id, fn) => {
      const el = $('#' + id);
      if (!el) return;
      if (core?.bindSafeBackdropDismiss) core.bindSafeBackdropDismiss(el, fn);
      else el.addEventListener('click', ev => { if (ev.target === el) fn(); });
    };

    ['cmdModal', 'quickCaptureModal', 'reviewWorkbenchModal', 'inlineDiffModal', 'rollbackModal', 'taskSplitModal', 'splitMembersModal', 'splitHandoffModal', 'batchCloseModal', 'worktreeCleanModal'].forEach(id => {
      bindBackdrop(id, () => closeSmartModal(id));
    });
    bindBackdrop('onboardingModal', () => { if (S.obCanClose === true) closeSmartModal('onboardingModal'); });

    $('#btnActivityBell')?.addEventListener('click', ev => {
      ev.stopPropagation();
      toggleActivityPopover();
    });
    $('#btnQuickCapture')?.addEventListener('click', () => openQuickCapture());

    document.addEventListener('click', handleDocumentClick);
    document.addEventListener('dblclick', e => {
      const prevEl = e.target?.closest?.('.sm-split-md-preview[data-sm-split-md-dbl]');
      if (!prevEl) return;
      const idx = Number(prevEl.dataset.smSplitIdx);
      const field = prevEl.dataset.smSplitMdDbl === 'acceptance' ? 'acceptance' : 'description';
      const it = S.splitItems?.[idx];
      if (!it) return;
      it[field === 'acceptance' ? '_accMode' : '_descMode'] = 'edit';
      renderTaskSplitModal();
      const ta = getSplitRoot()?.querySelector(`textarea[data-sm-split-field="${field}"][data-sm-split-idx="${idx}"]`);
      if (ta) { autoSizeSplitTextarea(ta); ta.focus(); }
    });
    document.addEventListener('focusout', e => {
      if (!S.splitPendingRemoteRefresh) return;
      setTimeout(() => {
        if (!S.splitPendingRemoteRefresh) return;
        if (!isEditingSplitRightPane()) {
          S.splitPendingRemoteRefresh = false;
          const deferred = S.splitDeferredJobByTask?.[S.splitTaskId];
          if (deferred && deferred.taskId === S.splitTaskId) {
            delete S.splitDeferredJobByTask[S.splitTaskId];
            hydrateSplitStateFromFullJob(deferred);
          }
          const splitVisible = C()?.ui?.activePanel === 'split' || $('#taskSplitModal')?.classList.contains('open');
          if (splitVisible) renderTaskSplitModal();
        }
      }, 60);
    }, true);
    document.addEventListener('compositionstart', () => {
      S.imeComposing = true;
      _smImeComposing = true;
    }, true);
    document.addEventListener('compositionend', e => {
      S.imeComposing = false;
      _smImeComposing = false;
      _smLastCompEndAt = performance.now();
      if (e.target) handleDocumentInput({ target: e.target, isComposing: false });
    }, true);
    document.addEventListener('compositioncancel', () => {
      S.imeComposing = false;
      _smImeComposing = false;
    }, true);
    window.addEventListener('blur', () => {
      S.imeComposing = false;
      _smImeComposing = false;
    });
    document.addEventListener('input', handleDocumentInput);
    document.addEventListener('change', handleDocumentChange);
    document.addEventListener('paste', handleDocumentPaste);
    document.addEventListener('scroll', e => {
      if (e.target && e.target.classList && e.target.classList.contains('sm-swb-left-list')) {
        syncSwbStickyHeaders(e.target);
      }
    }, { passive: true, capture: true });
    window.addEventListener('keydown', handleWindowKeydownCapture, true);

    // Swimlane HTML5 Drag & Drop delegation
    document.addEventListener('dragstart', e => {
      const card = e.target?.closest?.('[data-sm-swim-card]');
      if (!card) return;
      S.swimDragId = card.dataset.smSwimCard || '';
      card.classList.add('is-dragging');
      if (e.dataTransfer) {
        e.dataTransfer.effectAllowed = 'move';
        e.dataTransfer.setData('text/plain', S.swimDragId);
      }
    });
    document.addEventListener('dragend', () => {
      S.swimDragId = '';
      $$('.sm-swim-card.is-dragging').forEach(el => el.classList.remove('is-dragging'));
      $$('.sm-swim-col.is-drop-over').forEach(el => el.classList.remove('is-drop-over'));
      if (S.swimDeferredRender) { S.swimDeferredRender = false; if ($('#smSwimBoard')) renderSwimlanePanel(); }
    });
    document.addEventListener('dragover', e => {
      const splitDz = e.target?.closest?.('[data-sm-split-dropzone]');
      if (splitDz && e.dataTransfer?.types?.includes('Files')) {
        e.preventDefault();
        e.dataTransfer.dropEffect = 'copy';
        splitDz.classList.add('is-drop-over');
        return;
      }
      const col = e.target?.closest?.('[data-sm-swim-drop]');
      if (!col || !S.swimDragId) return;
      e.preventDefault();
      if (e.dataTransfer) e.dataTransfer.dropEffect = 'move';
      $$('.sm-swim-col.is-drop-over').forEach(el => { if (el !== col) el.classList.remove('is-drop-over'); });
      col.classList.add('is-drop-over');
    });
    document.addEventListener('dragleave', e => {
      const splitDz = e.target?.closest?.('[data-sm-split-dropzone]');
      if (splitDz && !splitDz.contains(e.relatedTarget)) splitDz.classList.remove('is-drop-over');
      const col = e.target?.closest?.('[data-sm-swim-drop]');
      if (col && !col.contains(e.relatedTarget)) col.classList.remove('is-drop-over');
    });
    document.addEventListener('drop', e => {
      const splitDz = e.target?.closest?.('[data-sm-split-dropzone]');
      if (splitDz && e.dataTransfer?.files?.length) {
        e.preventDefault();
        splitDz.classList.remove('is-drop-over');
        const dropped = [...e.dataTransfer.files];
        if (C()?.claimFileDropOnce && !C().claimFileDropOnce(dropped.map(f => f.name))) return;
        addSplitFiles(dropped);
        return;
      }
      const col = e.target?.closest?.('[data-sm-swim-drop]');
      if (!col) return;
      e.preventDefault();
      col.classList.remove('is-drop-over');
      const tid = S.swimDragId || e.dataTransfer?.getData('text/plain') || '';
      S.swimDragId = '';
      if (tid) handleSwimlaneDrop(tid, col.dataset.smSwimDrop);
      if (S.swimDeferredRender) { S.swimDeferredRender = false; if ($('#smSwimBoard')) renderSwimlanePanel(); }
    });

    updateActivityBellBadge();
  }

  // =========================================================================
  // 14. Production Release Center (发版中心 · 测试验收与生产发布解耦闭环)
  // =========================================================================
  function relBuildFallbackView() {
    const tasks = getTasks();
    const pending = [];
    const released = [];
    let blockedCount = 0;
    const pendingById = new Map();
    for (const t of tasks) {
      if (!t.release || !t.release.stage) continue;
      const item = {
        taskId: t.id,
        title: t.title,
        taskStatus: t.st,
        source: t.source,
        sourceLabel: t.srcLbl,
        sourceUrl: t.sourceUrl,
        subtasks: t.subtasks || [],
        release: t.release,
        overlaps: [],
        staleCommits: 0,
        hasWorktree: Boolean(t.useWorktree || t.orcaWorktreeId),
        summary: t.summary || '',
      };
      if (t.release.stage === 'pending_prod') {
        pending.push(item);
        pendingById.set(t.id, item);
        if (t.release.blocked) blockedCount++;
      } else if (t.release.stage === 'released_prod') {
        released.push(item);
      }
    }
    const pipelines = [];
    for (const t of tasks) {
      const dm = String(t.release?.deployMode || '').trim().toLowerCase();
      if (dm !== 'verify' && dm !== 'deploy' && dm !== 'rollback') continue;
      if (t.st === 'cancelled' || t.st === 'archived') continue;
      const srcIds = Array.isArray(t.release?.sourceTaskIds) ? t.release.sourceTaskIds : [];
      let pendingSrc = 0;
      let verifiedSrc = 0;
      for (const sid of srcIds) {
        const p = pendingById.get(sid);
        if (p) {
          pendingSrc++;
          if (p.release?.verifiedByUser) verifiedSrc++;
        }
      }
      const isActive = ['inbox', 'queued', 'running', 'needs_me', 'paused', 'review'].includes(t.st);
      if (pendingSrc === 0 && !isActive) continue;
      let vStatus = String(t.release?.verifyStatus || '').trim();
      if (dm === 'verify') {
        if (t.release?.deployTaskId || vStatus === 'promoted') vStatus = 'promoted';
        else if (vStatus !== 'passed' && vStatus !== 'issues') vStatus = (t.st === 'review' || t.st === 'done') ? 'review' : 'running';
      } else {
        vStatus = t.st === 'failed' ? 'failed' : (t.st === 'done' ? 'done' : (t.st === 'review' ? 'review' : 'running'));
      }
      const fullSum = String(t.release?.verifiedSummary || t.summary || '').trim();
      const steps = Array.isArray(t.release?.pipelineSteps) ? t.release.pipelineSteps : [];
      const eta = relComputeClientETA(steps);
      pipelines.push({
        taskId: t.id,
        title: t.title,
        deployMode: dm,
        taskStatus: t.st,
        phase: t.phase || '',
        batch: t.release?.batch || '',
        verifyRound: dm === 'verify' ? Math.max(1, Number(t.release?.verifyRound || 1)) : Number(t.release?.verifyRound || 0),
        verifyStatus: vStatus,
        verifyTaskId: t.release?.verifyTaskId || '',
        deployTaskId: t.release?.deployTaskId || '',
        rollbackTaskId: t.release?.rollbackTaskId || '',
        rollbackOfTaskId: t.release?.rollbackOfTaskId || '',
        sourceTaskIds: srcIds,
        totalSourceCount: srcIds.length,
        pendingSourceCount: pendingSrc,
        verifiedSourceCount: verifiedSrc,
        pipelineSteps: steps,
        verifyChecklist: Array.isArray(t.release?.verifyChecklist) ? t.release.verifyChecklist : [],
        rollbackPlan: Array.isArray(t.release?.rollbackPlan) ? t.release.rollbackPlan : [],
        completedSteps: eta.completed,
        totalSteps: eta.total,
        estTotalSec: eta.estTotalSec,
        estRemainingSec: eta.estRemainingSec,
        overdueStepId: eta.overdueStep?.id || '',
        waitingGateStepId: eta.waitingGateStep?.id || '',
        gateHighRisk: Boolean(t.release?.gateHighRisk),
        summary: mdPlain(fullSum.split(/\r?\n/).find(l => l.trim()) || '').slice(0, 140),
        fullSummary: fullSum,
        updatedAt: t.release?.updatedAt || t.updatedAt || '',
      });
    }
    const pipePrio = p => {
      if ((p.deployMode === 'deploy' || p.deployMode === 'rollback') && p.taskStatus !== 'done') return 3;
      if (p.deployMode === 'verify' && p.verifyStatus !== 'promoted' && p.verifyStatus !== 'issues') return 2;
      if (p.deployMode === 'deploy' || p.deployMode === 'rollback') return 1;
      return 0;
    };
    pipelines.sort((a, b) => (pipePrio(b) - pipePrio(a)) || String(b.updatedAt || '').localeCompare(String(a.updatedAt || '')));
    return { pending, released, pipelines: pipelines.slice(0, 8), pendingCount: pending.length, blockedCount, overlapCount: 0, staleCount: 0 };
  }

  function relCurrentData() {
    return S.relData || relBuildFallbackView();
  }

  function relComputeSnapSig(snap) {
    const tasks = snap?.tasks || [];
    const parts = [];
    for (const t of tasks) {
      if (!t.release || (!t.release.stage && !t.release.deployMode)) continue;
      const r = t.release;
      const stepSig = (r.pipelineSteps || []).map(st => `${st.id}:${st.status}:${st.actualSec || 0}`).join(',');
      const chkDone = (r.verifyChecklist || []).filter(c => c.checked).length;
      parts.push(`${t.id}:${t.st}:${t.title}:${r.stage || ''}:${r.deployMode || ''}:${r.verifyStatus || ''}:${r.verifyRound || 0}:${r.deployTaskId || ''}:${r.rollbackTaskId || ''}:${r.blocked ? 1 : 0}:${r.verifiedByUser ? 1 : 0}:${r.batch || ''}:${r.updatedAt || ''}:${(r.repos || []).length}:${(r.configs || []).length}:${stepSig}:${chkDone}`);
    }
    return parts.join('|');
  }

  function onSnapshotUpdated(snap) {
    pruneTaskKeyedMaps(snap);
    if (snap && 'splitJobs' in snap) {
      applySplitJobsSummaryList(snap.splitJobs);
    }
    if (snap?.settings) {
      const cfgSig = JSON.stringify({
        r: snap.settings.splitRoles || null,
        m: snap.settings.splitMemberProfiles || [],
      });
      if (S.splitMetaSnapSig && S.splitMetaSnapSig !== cfgSig) {
        if (S.splitProposal) {
          if (Array.isArray(snap.settings.splitRoles) && snap.settings.splitRoles.length) {
            S.splitProposal.splitRoles = snap.settings.splitRoles;
          }
          S.splitProposal.splitMemberProfiles = Array.isArray(snap.settings.splitMemberProfiles)
            ? snap.settings.splitMemberProfiles
            : [];
        }
        const validIds = new Set(getSplitRoleOptions().map(r => r.value));
        S.splitLockedRoles = (S.splitLockedRoles || []).filter(id => validIds.has(String(id).toLowerCase()));
        Object.values(S.splitDrafts || {}).forEach(d => {
          if (d && Array.isArray(d.lockedRoles)) {
            d.lockedRoles = d.lockedRoles.filter(id => validIds.has(String(id).toLowerCase()));
          }
        });
        const editingSplit = isEditingSplitRightPane();
        const splitVisible = C()?.ui?.activePanel === 'split' || $('#taskSplitModal')?.classList.contains('open');
        if (splitVisible && !editingSplit) {
          S.splitPendingRemoteRefresh = false;
          renderTaskSplitModal();
        } else if (splitVisible && editingSplit) {
          S.splitPendingRemoteRefresh = true;
        }
      }
      S.splitMetaSnapSig = cfgSig;
    }
    const nextSig = relComputeSnapSig(snap);
    if (nextSig === S.relSnapSig) return;
    S.relSnapSig = nextSig;
    if (S.relRefreshingGit) {
      S.relSnapshotDirtyDuringGit = true;
      return;
    }
    const core = C();
    const hadRelData = Boolean(S.relData);
    if (!hadRelData) S.relRenderSig = '';
    if (core?.ui?.activePanel === 'releases') {
      S.relDirty = false;
      clearTimeout(S.relReloadTimer);
      S.relReloadTimer = setTimeout(() => {
        S.relReloadTimer = 0;
        if (!S.relRefreshingGit) {
          loadReleaseCenter(false);
        }
      }, 220);
    } else if (hadRelData) {
      // Avoid background listReleaseCenter RPC storms when not on the Releases tab;
      // refresh immediately when the user switches to Releases.
      S.relDirty = true;
      S.relRenderSig = '';
    } else {
      S.relData = null;
      S.relRenderSig = '';
    }
  }

  function rerenderReleaseCenterIfOpen(force = false) {
    const core = C();
    if (core?.ui?.activePanel !== 'releases') return;
    if (force) S.relRenderSig = '';
    const stage = $('#mainStage');
    if (stage) renderReleaseCenterPanel(stage);
  }

  async function loadReleaseCenter(refreshGit = false) {
    clearTimeout(S.relReloadTimer);
    S.relReloadTimer = 0;
    const isGit = Boolean(refreshGit);
    const seq = isGit ? ++S.relGitSeq : ++S.relSeq;
    const startedGitSeq = S.relGitSeq;
    S.relInFlight++;
    S.relLoading = true;
    if (isGit) {
      S.relGitInFlight++;
      S.relRefreshingGit = true;
      rerenderReleaseCenterIfOpen(false);
    }
    try {
      const data = await callBackend('listReleaseCenter', { refreshGit: isGit });
      if (isGit) {
        if (seq !== S.relGitSeq) return data;
        S.relSeq++;
      } else {
        if (seq !== S.relSeq || startedGitSeq !== S.relGitSeq) return data;
      }
      S.relData = data || relBuildFallbackView();
      const pool = S.relTab === 'released'
        ? (S.relData.released || [])
        : (S.relData.pending || []).filter(it => !it.release?.blocked);
      const validIds = new Set(pool.map(it => it.taskId));
      for (const id of [...S.relSelected]) {
        if (!validIds.has(id)) S.relSelected.delete(id);
      }
      return S.relData;
    } catch (err) {
      const isCurrent = isGit ? (seq === S.relGitSeq) : (seq === S.relSeq && startedGitSeq === S.relGitSeq);
      if (isCurrent && !S.relData) S.relData = relBuildFallbackView();
      if (isGit) toast('刷新 Git 实况失败：' + errMsg(err));
      return S.relData;
    } finally {
      S.relInFlight = Math.max(0, S.relInFlight - 1);
      if (isGit) {
        S.relGitInFlight = Math.max(0, S.relGitInFlight - 1);
        S.relRefreshingGit = S.relGitInFlight > 0;
      }
      S.relLoading = S.relInFlight > 0;
      const shouldRender = isGit ? (seq === S.relGitSeq) : (seq === S.relSeq && startedGitSeq === S.relGitSeq);
      if (shouldRender || (!S.relLoading && !S.relRefreshingGit)) {
        rerenderReleaseCenterIfOpen(false);
      }
      if (isGit && !S.relRefreshingGit && S.relSnapshotDirtyDuringGit) {
        S.relSnapshotDirtyDuringGit = false;
        clearTimeout(S.relReloadTimer);
        S.relReloadTimer = setTimeout(() => {
          S.relReloadTimer = 0;
          if (!S.relRefreshingGit) {
            loadReleaseCenter(false);
          }
        }, C()?.ui?.activePanel === 'releases' ? 220 : 450);
      }
    }
  }

  function relFormatTime(iso) {
    if (!iso) return '';
    try {
      const d = new Date(iso);
      if (Number.isNaN(d.getTime())) return String(iso).slice(0, 16);
      const pad = n => String(n).padStart(2, '0');
      return `${d.getMonth() + 1}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
    } catch { return ''; }
  }

  function relHasInfraChanges(it) {
    const rel = it?.release || {};
    return (rel.configs || []).length > 0 || (rel.migrations || []).length > 0 || (rel.customChanges || []).length > 0;
  }

  function relIsUnverified(it) {
    const rel = it?.release || {};
    return !rel.verifiedByUser && Array.isArray(rel.extractWarnings) && rel.extractWarnings.length > 0;
  }

  function relShortFileName(fp) {
    const s = String(fp || '').replace(/\\/g, '/').trim();
    if (!s) return '';
    const idx = s.lastIndexOf('/');
    return idx >= 0 ? s.slice(idx + 1) : s;
  }

  function relFilterBase(items) {
    const q = String(S.relSearch || '').trim().toLowerCase();
    const batch = S.relBatch || 'all';
    return (items || []).filter(it => {
      if (batch !== 'all' && String(it.release?.batch || '') !== batch) return false;
      if (!q) return true;
      const rel = it.release || {};
      const hay = [
        it.title, it.sourceLabel, it.externalId, it.summary, rel.batch, rel.notes,
        ...(it.origins || []).map(o => `${o.sourceLabel || ''} ${o.externalId || ''} ${o.title || ''}`),
        ...(rel.repos || []).map(r => `${r.name || ''} ${r.branch || ''} ${r.commit || ''} ${r.mrUrl || ''}`),
        ...(rel.configs || []),
        ...(rel.migrations || []),
        ...(rel.customChanges || []).map(c => `${c.category || ''} ${c.detail || ''}`),
        ...(rel.dependencies || []),
        ...(rel.verifyPoints || []),
      ].join(' ').toLowerCase();
      return hay.includes(q);
    });
  }

  function relFilterItems(items, applyRiskFilter = true) {
    const base = relFilterBase(items);
    const f = applyRiskFilter ? (S.relFilter || 'all') : 'all';
    if (f === 'all') return base;
    return base.filter(it => {
      if (f === 'blocked') return Boolean(it.release?.blocked);
      if (f === 'unverified') return relIsUnverified(it);
      if (f === 'infra') return relHasInfraChanges(it);
      if (f === 'overlap') return (it.overlaps || []).length > 0;
      return true;
    });
  }

  function relIsOpaqueId(id) {
    const s = String(id || '').trim();
    return !s || /^(?:tsk_|loc_|rel_|batch_|dep_)/i.test(s) || /^[0-9a-f]{20,}$/i.test(s);
  }

  function relRenderInlineMd(raw) {
    let s = String(raw || '').replace(/\u0000/g, '').trim();
    if (!s) return '';
    // Strip leading block-level Markdown markers (headings / bullets)
    s = s.replace(/^\s*#{1,6}\s+/, '').replace(/^\s*[-*•]\s+/, '');
    // Clean stray table pipes from legacy extracted lines
    if (s.startsWith('|')) {
      s = s.split('|').map(x => x.trim()).filter(Boolean).join(' · ');
    }
    const codeTokens = [];
    const tokens = [];
    const stashCode = html => {
      const idx = codeTokens.length;
      codeTokens.push(html);
      return `\u0000C${idx}\u0000`;
    };
    const stash = html => {
      const idx = tokens.length;
      tokens.push(html);
      return `\u0000T${idx}\u0000`;
    };
    // 0. Inline code `...` FIRST (isolated so links/file:/// inside backticks are NEVER mutated!)
    s = s.replace(/`([^`]+)`/g, (_, code) => stashCode(`<code>${esc(code)}</code>`));
    // 1. Markdown images ![alt](url) -> compact text marker
    s = s.replace(/!\[([^\]]*)\]\([^)]+\)/g, (_, alt) => (alt && alt.trim()) ? `[图片: ${alt.trim()}]` : '[图片]');
    // 2. Markdown links [label](url): local file:/// -> code pill, http(s) -> external link (supports balanced parens)
    s = s.replace(/\[([^\]]+)\]\(([^()\s]*(?:\([^()\s]*\)[^()\s]*)*)\)/g, (_, lbl, url) => {
      const u = String(url || '').trim();
      if (/^https?:\/\//i.test(u)) {
        return stash(`<a href="#" class="sm-rel-link" data-sm-rel-url="${esc(u)}">${esc(lbl)} ↗</a>`);
      }
      if (/^\s*\u0000C\d+\u0000\s*$/.test(lbl)) {
        return lbl.trim();
      }
      return stash(`<code>${esc(lbl)}</code>`);
    });
    // Strip any bare file:/// paths outside code spans
    s = s.replace(/file:\/\/\/[^\s)\]"'<>]+/g, '');
    // 3. Bold **...** / word-boundary-safe __...__ & Strikethrough ~~...~~
    s = s.replace(/\*\*([^*]+)\*\*/g, (_, b) => stash(`<strong>${esc(b)}</strong>`));
    s = s.replace(/(^|[^A-Za-z0-9_])__([^_\s](?:[^_]*?[^_\s])?)__(?![A-Za-z0-9_])/g, (_, pre, b) => `${pre}${stash(`<strong>${esc(b)}</strong>`)}`);
    s = s.replace(/~~([^~]+)~~/g, (_, d) => stash(`<del>${esc(d)}</del>`));
    s = s.replace(/\*\*/g, '');
    let out = esc(s);
    // Iteratively resolve nested formatting tokens, then restore isolated code tokens last
    let guard = 0;
    while (/\u0000T\d+\u0000/.test(out) && guard++ < 8) {
      out = out.replace(/\u0000T(\d+)\u0000/g, (_, i) => tokens[Number(i)] || '');
    }
    out = out.replace(/\u0000C(\d+)\u0000/g, (_, i) => codeTokens[Number(i)] || '');
    return out;
  }

  function relRenderItemCard(it, isReleased, opts = {}) {
    const rel = it.release || {};
    const repos = rel.repos || [];
    const configs = rel.configs || [];
    const migrations = rel.migrations || [];
    const customChanges = rel.customChanges || [];
    const deps = rel.dependencies || [];
    const verifies = rel.verifyPoints || [];
    const origins = Array.isArray(it.origins) ? it.origins : [];
    const overlaps = it.overlaps || [];
    const blocked = Boolean(rel.blocked);
    const checked = !blocked && S.relSelected.has(it.taskId);
    const newerOverlaps = overlaps.filter(o => o.newerThanSelf);
    const isExpanded = S.relExpanded.has(it.taskId);
    const focusRepoKey = String(opts?.focusRepoKey || '').trim().toLowerCase();

    // Inline ticket / sub-task badge right beside title (Suggestion 3: eliminate redundant duplicate title row)
    const icoExt = '<svg width="10" height="10" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.1" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M18 13v6a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h6"/><polyline points="15 3 21 3 21 9"/><line x1="10" y1="14" x2="21" y2="3"/></svg>';
    const icoTicket = '<svg width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M9 11l3 3L22 4"/><path d="M21 12v7a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h11"/></svg>';
    const icoChev = '<svg class="sm-rel-chev" width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polyline points="9 18 15 12 9 6"/></svg>';
    const isInternalOrigin = o => ['拆分任务', '手动登记发布项', '本地任务'].includes(String(o.sourceLabel || '').trim());
    const primaryOrigins = origins.filter(o => !isInternalOrigin(o) && (safeHttpUrl(o.sourceUrl) || !relIsOpaqueId(o.externalId) || o.sourceLabel));

    let inlineTicketHTML = '';
    if (origins.length > 1) {
      inlineTicketHTML = `<button type="button" class="sm-rel-ticket-pill" data-sm-rel-context="${esc(it.taskId)}" title="查看合并的 ${origins.length} 项原始待办">${origins.length} 子单</button>`;
    } else if (primaryOrigins.length === 1) {
      const o = primaryOrigins[0];
      const cleanExt = relIsOpaqueId(o.externalId) ? '' : String(o.externalId || '').trim();
      const shortLbl = cleanExt || (o.sourceLabel && !isInternalOrigin(o) ? o.sourceLabel : '');
      if (shortLbl) {
        if (safeHttpUrl(o.sourceUrl)) {
          inlineTicketHTML = `<button type="button" class="sm-rel-ticket-pill is-link" data-sm-rel-url="${esc(o.sourceUrl)}" title="打开原工单：${esc(o.title || shortLbl)}"><span>${esc(shortLbl)}</span>${icoExt}</button>`;
        } else {
          inlineTicketHTML = `<button type="button" class="sm-rel-ticket-pill" data-sm-rel-context="${esc(it.taskId)}" title="${esc(o.title || shortLbl)}"><span>${esc(shortLbl)}</span></button>`;
        }
      }
    }

    // Compact status badges (keep overlap in Row 2 factor strip to avoid duplication)
    const blockedReasonText = String(rel.blockedReason || '').trim() || '该任务正在返工/重开中';
    const statusPills = [];
    if (!isReleased && blocked) {
      statusPills.push(`<button type="button" class="sm-rel-pill is-danger is-clickable" data-sm-rel-toggle-expand="${esc(it.taskId)}" title="${esc(blockedReasonText)}">阻塞</button>`);
    }
    if (!isReleased && rel.refining) {
      statusPills.push(`<span class="sm-rel-pill is-accent" title="AI 正在后台精炼核对发布清单…">AI 提炼中</span>`);
    } else if (!isReleased && !rel.verifiedByUser && Array.isArray(rel.extractWarnings) && rel.extractWarnings.length > 0) {
      statusPills.push(`<button type="button" class="sm-rel-pill is-verify-quiet is-clickable" data-sm-rel-context="${esc(it.taskId)}" title="${esc(rel.extractWarnings.map(mdPlain).join('\n'))}"><i class="sm-rel-vdot" aria-hidden="true"></i><span>待核对</span></button>`);
    } else if (!isReleased && rel.verifiedByUser && !rel.manualEntry) {
      statusPills.push(`<span class="sm-rel-pill is-ok" title="已人工确认清单无误">已核对</span>`);
    }
    if (!isReleased && it.staleCommits > 0) {
      statusPills.push(`<span class="sm-rel-pill is-warn" title="记入待发布后，该分支又产生了新提交">+${it.staleCommits} 新提交</span>`);
    }
    if (rel.batch) {
      statusPills.push(`<span class="sm-rel-pill is-accent">${esc(rel.batch)}</span>`);
    }
    if (rel.collaborative || rel.contributor) {
      statusPills.push(`<span class="sm-rel-pill is-collab" title="多人协同纳入的发布项">${esc(rel.contributor ? `协同 · ${rel.contributor}` : '协同')}</span>`);
    }
    if (isReleased && rel.directProd) {
      statusPills.push(`<span class="sm-rel-pill is-ok">直发生产</span>`);
    }
    if (rel.manualEntry && !rel.collaborative && !rel.contributor) {
      statusPills.push(`<span class="sm-rel-pill is-muted">手工</span>`);
    }

    const taskRef = getTaskById(it.taskId);
    const hostTaskObj = taskRef
      ? { ...taskRef, ownerHostId: taskRef.ownerHostId || it.ownerHostId, ownerHostName: taskRef.ownerHostName || it.ownerHostName }
      : it;
    const remoteHostBadgeHtml = window.StarHelmSync?.renderRemoteHostBadge?.(hostTaskObj, C()?.ui?.snap) || '';
    const remoteHostLbl = hostTaskObj?.ownerHostId
      ? (window.StarHelmSync?.resolveCustomHostName?.(hostTaskObj.ownerHostId, C()?.ui?.snap, hostTaskObj.ownerHostName) || hostTaskObj.ownerHostName || '')
      : (hostTaskObj?.ownerHostName || '');

    // Repo chips (concise engineering coordinates; deduplicate siblings in group-by-repo view)
    const icoRemote = '<svg width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="2" y="3" width="20" height="14" rx="2"/><line x1="8" y1="21" x2="16" y2="21"/><line x1="12" y1="17" x2="12" y2="21"/></svg>';
    const renderRepoChip = r => {
      const staleTag = r.aheadCommits > 0 ? `<span class="sm-rel-inline-warn">+${r.aheadCommits}</span>` : '';
      const behindTag = r.behindOrigin > 0 ? `<span class="sm-rel-inline-warn">落后 ${r.behindOrigin}</span>` : '';
      const isRemoteUnmapped = Boolean(r.remoteUnmapped || it.remoteUnmapped);
      const remoteUnmappedTip = remoteHostLbl
        ? `该仓库位于远端主机「${remoteHostLbl}」，本机未映射目录（非代码漂移）`
        : '该仓库位于其他主机，本机未映射目录（非代码漂移）';
      const driftTag = isRemoteUnmapped
        ? `<span class="sm-rel-inline-remote" title="${esc(remoteUnmappedTip)}" aria-label="${esc(remoteUnmappedTip)}">${icoRemote}</span>`
        : (r.driftWarning ? `<span class="sm-rel-inline-warn" title="${esc(r.driftWarning)}">漂移</span>` : '');
      const mrLabel = r.mrId ? `MR #${r.mrId}` : 'MR';
      const mrLink = safeHttpUrl(r.mrUrl) ? `<a href="javascript:void(0)" class="sm-rel-link" data-sm-rel-url="${esc(r.mrUrl)}">${esc(mrLabel)} ↗</a>` : '';
      return `<span class="sm-rel-repo-chip"><strong>${esc(r.name || '仓库')}</strong>${r.branch ? `<code>${esc(r.branch)}</code>` : ''}${r.commit ? `<span class="sm-rel-sha">${esc(r.commit)}</span>` : ''}${staleTag}${behindTag}${driftTag}${mrLink}</span>`;
    };
    let displayRepos = repos;
    let siblingRepos = [];
    if (focusRepoKey && repos.length > 1) {
      const matched = repos.filter(r => String(r.name || '未命名工程').trim().toLowerCase() === focusRepoKey);
      const others = repos.filter(r => String(r.name || '未命名工程').trim().toLowerCase() !== focusRepoKey);
      if (matched.length > 0 && others.length > 0) {
        displayRepos = matched;
        siblingRepos = others;
      }
    }
    const siblingChipHTML = siblingRepos.length > 0
      ? (() => {
          const sibTip = `联动工程（点击展开查看全部）：\n` + siblingRepos.map(r => {
            const parts = [r.name || '仓库'];
            if (r.branch) parts.push(`(${r.branch})`);
            if (r.commit) parts.push(r.commit);
            return parts.join(' ');
          }).join('\n');
          return `<button type="button" class="sm-rel-sibling-chip" data-sm-rel-toggle-expand="${esc(it.taskId)}" title="${esc(sibTip)}">+${siblingRepos.length} 联动工程</button>`;
        })()
      : '';
    const repoRows = displayRepos.map(renderRepoChip).join('') + siblingChipHTML;

    // Production risk micro-tags (SQL / 配置 / 扩展变更 / 重叠) + calm borderless inline metadata (顺序 / 验证 / 备注)
    const factorPills = [];
    if (migrations.length) {
      factorPills.push(`<button type="button" class="sm-rel-factor is-sql" data-sm-rel-toggle-expand="${esc(it.taskId)}" title="SQL / 数据迁移（点击展开）">SQL ×${migrations.length}</button>`);
    }
    if (configs.length) {
      factorPills.push(`<button type="button" class="sm-rel-factor is-cfg" data-sm-rel-toggle-expand="${esc(it.taskId)}" title="配置中心 / 环境变量变更（点击展开）">配置 ×${configs.length}</button>`);
    }
    if (customChanges.length) {
      const catCounts = new Map();
      for (const cc of customChanges) {
        const cat = String(cc.category || '扩展').trim() || '扩展';
        catCounts.set(cat, (catCounts.get(cat) || 0) + 1);
      }
      for (const [cat, cnt] of catCounts.entries()) {
        factorPills.push(`<button type="button" class="sm-rel-factor is-custom" data-sm-rel-toggle-expand="${esc(it.taskId)}" title="${esc(cat)} 变更（点击展开）">${esc(cat)} ×${cnt}</button>`);
      }
    }
    if (!isReleased && overlaps.length) {
      const tip = overlaps.map(o => {
        const names = [
          ...(o.sharedConfigs || []).map(c => '配置:' + mdPlain(c)),
          ...(o.sharedFiles || []).map(relShortFileName),
        ].slice(0, 3).join(', ');
        return `${o.otherTaskTitle || o.otherTaskId}${o.newerThanSelf ? '（较新）' : ''}：${names}`;
      }).join('\n');
      factorPills.push(`<button type="button" class="sm-rel-factor ${newerOverlaps.length ? 'is-danger' : 'is-warn'}" data-sm-rel-toggle-expand="${esc(it.taskId)}" title="${esc(tip)}">重叠 ×${overlaps.length}</button>`);
    }

    const auxItems = [];
    if (deps.length) {
      auxItems.push(`<button type="button" class="sm-rel-aux-item" data-sm-rel-toggle-expand="${esc(it.taskId)}" title="发布顺序与依赖（点击展开）">顺序 ×${deps.length}</button>`);
    }
    if (verifies.length) {
      auxItems.push(`<button type="button" class="sm-rel-aux-item" data-sm-rel-toggle-expand="${esc(it.taskId)}" title="线上验证要点（点击展开）">验证 ×${verifies.length}</button>`);
    }
    if (rel.notes) {
      auxItems.push(`<button type="button" class="sm-rel-aux-item" data-sm-rel-toggle-expand="${esc(it.taskId)}" title="包含发布备注（点击展开）">备注</button>`);
    }

    const hasDetails = Boolean(
      (!isReleased && blocked)
      || siblingRepos.length > 0
      || configs.length || migrations.length || customChanges.length || deps.length || verifies.length
      || rel.notes || (!isReleased && overlaps.length) || it.summary || origins.length > 1
    );

    // Build expanded detail drawer ONLY when expanded (fast DOM & ultra-clean default view!)
    let detailsHTML = '';
    if (isExpanded && hasDetails) {
      const specRows = [];
      if (it.summary && String(it.summary).trim() !== String(it.title || '').trim()) {
        specRows.push(`<div class="sm-rel-spec-row"><span class="sm-rel-spec-k">摘要</span><span class="sm-rel-spec-v"><span class="sm-rel-spec-item">${relRenderInlineMd(it.summary)}</span></span></div>`);
      }
      if (siblingRepos.length > 0) {
        specRows.push(`<div class="sm-rel-spec-row"><span class="sm-rel-spec-k">全部工程</span><span class="sm-rel-spec-v sm-rel-spec-repos">${repos.map(renderRepoChip).join('')}</span></div>`);
      }
      if (origins.length > 1) {
        const chips = origins.slice(0, 6).map(o => {
          const cleanExt = relIsOpaqueId(o.externalId) ? '' : String(o.externalId || '').trim();
          const lbl = cleanExt && o.title && !o.title.includes(cleanExt) ? `${cleanExt} · ${o.title}` : (o.title || cleanExt || '原待办');
          if (safeHttpUrl(o.sourceUrl)) {
            return `<button type="button" class="sm-rel-origin-chip is-link" data-sm-rel-url="${esc(o.sourceUrl)}">${icoTicket}<span>${esc(lbl)}</span>${icoExt}</button>`;
          }
          return `<span class="sm-rel-origin-chip">${icoTicket}<span>${esc(lbl)}</span></span>`;
        }).join('');
        const extra = origins.length > 6 ? `<button type="button" class="sm-rel-origin-more" data-sm-rel-context="${esc(it.taskId)}">+${origins.length - 6} 项</button>` : '';
        specRows.push(`<div class="sm-rel-spec-row"><span class="sm-rel-spec-k">关联子单</span><span class="sm-rel-spec-v">${chips}${extra}</span></div>`);
      }
      if (migrations.length) {
        specRows.push(`<div class="sm-rel-spec-row"><span class="sm-rel-spec-k is-sql">SQL</span><span class="sm-rel-spec-v">${migrations.map(m => `<span class="sm-rel-spec-chip">${relRenderInlineMd(m)}</span>`).join('')}</span></div>`);
      }
      if (configs.length) {
        specRows.push(`<div class="sm-rel-spec-row"><span class="sm-rel-spec-k">配置</span><span class="sm-rel-spec-v">${configs.map(c => `<span class="sm-rel-spec-chip">${relRenderInlineMd(c)}</span>`).join('')}</span></div>`);
      }
      if (customChanges.length) {
        const byCat = new Map();
        for (const cc of customChanges) {
          const cat = String(cc.category || '扩展变更').trim() || '扩展变更';
          if (!byCat.has(cat)) byCat.set(cat, []);
          byCat.get(cat).push(String(cc.detail || '').trim());
        }
        for (const [cat, dets] of byCat.entries()) {
          specRows.push(`<div class="sm-rel-spec-row"><span class="sm-rel-spec-k is-custom">${esc(cat)}</span><span class="sm-rel-spec-v">${dets.map(d => `<span class="sm-rel-spec-chip">${relRenderInlineMd(d)}</span>`).join('')}</span></div>`);
        }
      }
      if (deps.length) {
        specRows.push(`<div class="sm-rel-spec-row"><span class="sm-rel-spec-k">顺序</span><span class="sm-rel-spec-v">${deps.map(d => `<span class="sm-rel-spec-item">${relRenderInlineMd(d)}</span>`).join('')}</span></div>`);
      }
      if (verifies.length) {
        specRows.push(`<div class="sm-rel-spec-row"><span class="sm-rel-spec-k">验证</span><span class="sm-rel-spec-v">${verifies.map(v => `<span class="sm-rel-spec-item">${relRenderInlineMd(v)}</span>`).join('')}</span></div>`);
      }
      if (rel.notes) {
        specRows.push(`<div class="sm-rel-spec-row"><span class="sm-rel-spec-k">备注</span><span class="sm-rel-spec-v"><span class="sm-rel-spec-item">${relRenderInlineMd(rel.notes)}</span></span></div>`);
      }
      let overlapHTML = '';
      if (overlaps.length && !isReleased) {
        const sortedOv = [...overlaps].sort((a, b) => Number(Boolean(b.newerThanSelf)) - Number(Boolean(a.newerThanSelf)));
        const renderOvLine = o => {
          const cfgs = (o.sharedConfigs || []).map(c => `<code title="${esc(mdPlain(c))}">配置:${esc(mdPlain(c))}</code>`);
          const files = (o.sharedFiles || []).map(f => `<code title="${esc(f)}">${esc(relShortFileName(f))}</code>`);
          const joined = [...cfgs, ...files].slice(0, 5).join(' ');
          const rest = (cfgs.length + files.length) > 5 ? ` <span class="sm-muted">+${cfgs.length + files.length - 5}</span>` : '';
          return `<div class="sm-rel-ov-row"><span class="sm-rel-ov-who">与「<strong>${esc(o.otherTaskTitle || o.otherTaskId)}</strong>」${o.newerThanSelf ? '<em>较新提交</em>' : '共享改动'}</span><span class="sm-rel-ov-files">${joined}${rest}</span></div>`;
        };
        overlapHTML = `<div class="sm-rel-overlap-box">${sortedOv.slice(0, 6).map(renderOvLine).join('')}${sortedOv.length > 6 ? `<div class="sm-muted">…其余 ${sortedOv.length - 6} 项请点击「AI 分析」汇总查看</div>` : ''}</div>`;
      }
      const blockedHTML = (!isReleased && blocked)
        ? `<div class="sm-rel-blocked-row">
             <span class="sm-rel-blocked-msg">阻塞原因：${esc(blockedReasonText)}</span>
             <button type="button" class="sm-rel-text-btn is-danger" data-sm-rel-unblock="${esc(it.taskId)}">解除阻塞</button>
           </div>`
        : '';
      detailsHTML = `
        <div class="sm-rel-card-details">
          ${blockedHTML}
          ${specRows.length ? `<div class="sm-rel-specs">${specRows.join('')}</div>` : ''}
          ${overlapHTML}
          <div class="sm-rel-detail-ft">
            <button type="button" class="sm-rel-text-btn" data-sm-rel-context="${esc(it.taskId)}">完整上下文</button>
            <button type="button" class="sm-rel-text-btn" data-sm-jump-task="${esc(it.taskId)}">跳转原任务</button>
            <button type="button" class="sm-rel-text-btn" data-sm-rel-edit="${esc(it.taskId)}">编辑清单</button>
            ${!rel.manualEntry ? `<button type="button" class="sm-rel-text-btn" data-sm-rel-reextract="${esc(it.taskId)}">AI 重新提炼</button>` : ''}
            <button type="button" class="sm-rel-text-btn is-right" data-sm-rel-toggle-expand="${esc(it.taskId)}">收起</button>
          </div>
        </div>`;
    }

    const timeStr = isReleased ? relFormatTime(rel.releasedAt || rel.updatedAt) : relFormatTime(rel.stagedAt || rel.updatedAt);
    const icoCheck = '<svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polyline points="20 6 9 17 4 12"/></svg>';
    const icoRevert = '<svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M3 7v6h6"/><path d="M21 17a9 9 0 0 0-9-9 9 9 0 0 0-6 2.3L3 13"/></svg>';
    const icoMore = '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.1" stroke-linecap="round" aria-hidden="true"><circle cx="5" cy="12" r="1.4" fill="currentColor" stroke="none"/><circle cx="12" cy="12" r="1.4" fill="currentColor" stroke="none"/><circle cx="19" cy="12" r="1.4" fill="currentColor" stroke="none"/></svg>';

    return `
      <div class="sm-rel-card${blocked ? ' is-blocked' : ''}${checked ? ' is-selected' : ''}${isExpanded ? ' is-expanded' : ''}" data-sm-rel-card="${esc(it.taskId)}">
        <div class="sm-rel-card-grid">
          <div class="sm-rel-card-gutter">
            <input type="checkbox" class="sm-rel-cb" data-sm-rel-check="${esc(it.taskId)}" ${checked ? 'checked' : ''} ${!isReleased && blocked ? `disabled title="${esc(blockedReasonText)}"` : ''} />
            ${hasDetails
              ? `<button type="button" class="sm-rel-exp-btn${isExpanded ? ' is-open' : ''}" data-sm-rel-toggle-expand="${esc(it.taskId)}" title="${isExpanded ? '收起详情' : '展开详情'}" aria-label="${isExpanded ? '收起详情' : '展开详情'}">${icoChev}</button>`
              : `<span class="sm-rel-exp-slot" aria-hidden="true"></span>`}
          </div>
          <div class="sm-rel-card-main">
            <div class="sm-rel-card-top">
              <div class="sm-rel-card-title-row">
                <button type="button" class="sm-rel-title-btn" ${hasDetails ? `data-sm-rel-toggle-expand="${esc(it.taskId)}"` : `data-sm-rel-context="${esc(it.taskId)}"`} title="${esc(it.title)}">${esc(it.title)}</button>
                ${inlineTicketHTML}
                ${remoteHostBadgeHtml}
              </div>
              <div class="sm-rel-card-right">
                ${statusPills.length ? `<div class="sm-rel-card-badges">${statusPills.join('')}</div>` : ''}
                ${timeStr ? `<span class="sm-rel-time">${esc(timeStr)}</span>` : ''}
                <div class="sm-rel-card-acts">
                  ${!isReleased
                    ? `<button type="button" class="sm-rel-row-btn is-ok" data-sm-rel-mark-one="${esc(it.taskId)}" title="${blocked ? esc(blockedReasonText) : '标记已发生产'}" ${blocked ? 'disabled' : ''}>${icoCheck}<span>已发</span></button>`
                    : `<button type="button" class="sm-rel-row-btn" data-sm-rel-revert="${esc(it.taskId)}" title="撤回至待发布">${icoRevert}<span>撤回</span></button>`}
                  <button type="button" class="sm-rel-icon-btn sm-rel-more-btn" data-sm-rel-more="${esc(it.taskId)}" data-sm-rel-more-released="${isReleased ? '1' : '0'}" title="更多操作" aria-label="更多操作">${icoMore}</button>
                </div>
              </div>
            </div>
            ${(repoRows || factorPills.length || auxItems.length) ? `
              <div class="sm-rel-card-meta">
                ${repoRows ? `<div class="sm-rel-repos">${repoRows}</div>` : ''}
                ${factorPills.length ? `<div class="sm-rel-factors">${factorPills.join('')}</div>` : ''}
                ${auxItems.length ? `<div class="sm-rel-aux-meta">${auxItems.join('<span class="sm-rel-aux-sep" aria-hidden="true">·</span>')}</div>` : ''}
              </div>` : ''}
            ${detailsHTML}
          </div>
        </div>
      </div>`;
  }

  function relCollectGroups(items, mode) {
    const groups = new Map();
    const pushTo = (key, title, subTag, item, staleAdd = 0, branchAdd = '') => {
      if (!groups.has(key)) {
        groups.set(key, {
          key, title, subTag, items: [], seen: new Set(), branches: new Set(),
          stale: 0, cfgItems: 0, sqlItems: 0, blockedCnt: 0, overlapCnt: 0,
        });
      }
      const g = groups.get(key);
      if (!g.seen.has(item.taskId)) {
        g.seen.add(item.taskId);
        g.items.push(item);
        const rel = item.release || {};
        if ((rel.configs || []).length) g.cfgItems++;
        if ((rel.migrations || []).length) g.sqlItems++;
        if (rel.blocked) g.blockedCnt++;
        if ((item.overlaps || []).length) g.overlapCnt++;
      }
      if (branchAdd) g.branches.add(branchAdd);
      if (staleAdd > 0) g.stale += staleAdd;
    };

    for (const it of items) {
      const rel = it.release || {};
      const rs = rel.repos || [];
      if (mode === 'repo') {
        if (rs.length) {
          for (const r of rs) {
            const rn = r.name || '未命名工程';
            pushTo('r:' + rn.toLowerCase(), rn, '', it, r.aheadCommits || 0, r.branch || '');
          }
        } else {
          pushTo('r:__infra', '独立配置 / 基础设施', '', it);
        }
      } else if (mode === 'version') {
        const ver = String(rel.batch || '').trim();
        if (ver) {
          pushTo('v:' + ver.toLowerCase(), ver, '', it, it.staleCommits || 0);
        } else {
          pushTo('v:__none', '未分配版本', '', it, it.staleCommits || 0);
        }
      } else if (mode === 'branch') {
        if (rs.length) {
          for (const r of rs) {
            const rn = r.name || '未命名工程';
            const br = r.branch || '未指定分支';
            pushTo(`b:${rn.toLowerCase()}@${br.toLowerCase()}`, br, rn, it, r.aheadCommits || 0);
          }
        } else {
          pushTo('b:__none', '无代码分支（配置 / 脚本 / 中间件）', '', it);
        }
      } else if (mode === 'category') {
        let matched = false;
        if (rs.length) { pushTo('c:code', '代码工程', '', it); matched = true; }
        if ((rel.configs || []).length) { pushTo('c:config', '配置中心 / 环境变量', '', it); matched = true; }
        if ((rel.migrations || []).length) { pushTo('c:sql', 'SQL / 数据迁移', '', it); matched = true; }
        for (const cc of (rel.customChanges || [])) {
          const cat = String(cc.category || '其他变更').trim() || '其他变更';
          pushTo('c:custom:' + cat.toLowerCase(), cat, '扩展变更', it);
          matched = true;
        }
        if (!matched) pushTo('c:other', '通用发布项', '', it);
      }
    }
    const list = [...groups.values()];
    if (mode === 'version') {
      list.sort((a, b) => {
        if (a.key === 'v:__none') return 1;
        if (b.key === 'v:__none') return -1;
        return b.title.localeCompare(a.title, undefined, { numeric: true, sensitivity: 'base' });
      });
    }
    return list;
  }

  function relFindVersionArchive(ver) {
    const low = String(ver || '').trim().toLowerCase();
    if (!low) return null;
    const archives = relCurrentData().versionArchives || [];
    return archives.find(a => String(a.version || '').trim().toLowerCase() === low) || null;
  }

  function relRenderVersionArchiveCardHTML(arch) {
    if (!arch) return '';
    const renderMd = C()?.renderMarkdown;
    const bodyHtml = renderMd ? renderMd(arch.conclusion || '', '') : `<pre>${esc(arch.conclusion || '')}</pre>`;
    const reposTxt = (arch.repos || []).length ? `${arch.repos.length} 工程（${arch.repos.slice(0, 4).join('、')}${arch.repos.length > 4 ? '…' : ''}）` : '';
    const metaParts = [
      arch.releasedAt ? `归档于 ${relFormatTime(arch.releasedAt)}` : '',
      arch.taskCount ? `${arch.taskCount} 项发布` : '',
      reposTxt,
    ].filter(Boolean);
    return `
      <div class="sm-rel-archive-card">
        <div class="sm-rel-archive-hd">
          <div class="sm-rel-archive-hd-l">
            <span class="sm-rel-pill is-ok">发布结论归档</span>
            ${metaParts.length ? `<span class="sm-rel-archive-meta">${esc(metaParts.join(' · '))}</span>` : ''}
          </div>
          <div class="sm-rel-archive-acts">
            <button type="button" class="sm-rel-text-btn" data-sm-rel-copy-archive="${esc(arch.version)}">复制结论</button>
            <button type="button" class="sm-rel-text-btn" data-sm-rel-edit-archive="${esc(arch.version)}">编辑</button>
          </div>
        </div>
        <div class="sm-rel-archive-body md-prose">${bodyHtml}</div>
      </div>`;
  }

  function relRenderGroupedSections(items, isReleased, mode) {
    const icoRepo = '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M21 8a2 2 0 0 0-1-1.73l-7-4a2 2 0 0 0-2 0l-7 4A2 2 0 0 0 3 8v8a2 2 0 0 0 1 1.73l7 4a2 2 0 0 0 2 0l7-4A2 2 0 0 0 21 16Z"/><path d="m3.3 7 8.7 5 8.7-5"/><path d="M12 22V12"/></svg>';
    const icoVer = '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M20.59 13.41 13.42 20.58a2 2 0 0 1-2.83 0L2 12V2h10l8.59 8.59a2 2 0 0 1 0 2.82Z"/><line x1="7" y1="7" x2="7.01" y2="7"/></svg>';
    const icoBranch = '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><line x1="6" y1="3" x2="6" y2="15"/><circle cx="18" cy="6" r="3"/><circle cx="6" cy="18" r="3"/><path d="M18 9a9 9 0 0 1-9 9"/></svg>';
    const icoLayer = '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polygon points="12 2 2 7 12 12 22 7 12 2"/><polyline points="2 17 12 22 22 17"/><polyline points="2 12 12 17 22 12"/></svg>';
    const icoChev = '<svg class="sm-rel-chev" width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polyline points="9 18 15 12 9 6"/></svg>';

    const groups = relCollectGroups(items, mode);
    const ico = mode === 'version' ? icoVer : mode === 'branch' ? icoBranch : mode === 'category' ? icoLayer : icoRepo;
    return groups.map(g => {
      const selectableIds = isReleased
        ? g.items.map(x => x.taskId)
        : g.items.filter(x => !x.release?.blocked).map(x => x.taskId);
      const allChecked = selectableIds.length > 0 && selectableIds.every(id => S.relSelected.has(id));
      const collapsed = S.relCollapsedGroups.has(g.key);
      const isRealVersion = mode === 'version' && g.key !== 'v:__none';
      const arch = isRealVersion ? relFindVersionArchive(g.title) : null;
      const rollups = [];
      if (!isReleased && g.blockedCnt > 0) rollups.push(`<span class="sm-rel-pill is-danger">${g.blockedCnt} 阻塞</span>`);
      if (g.sqlItems > 0) rollups.push(`<span class="sm-rel-factor is-sql">SQL ${g.sqlItems}</span>`);
      if (g.cfgItems > 0) rollups.push(`<span class="sm-rel-factor is-cfg">配置 ${g.cfgItems}</span>`);
      if (!isReleased && g.overlapCnt > 0) rollups.push(`<span class="sm-rel-pill is-warn">${g.overlapCnt} 重叠</span>`);
      if (!isReleased && g.stale > 0) rollups.push(`<span class="sm-rel-pill is-warn">+${g.stale} 新提交</span>`);
      if (mode === 'version') {
        const groupTaskIds = g.items.map(x => x.taskId).join(',');
        rollups.push(`<button type="button" class="sm-rel-text-btn" data-sm-rel-ver-ids="${esc(groupTaskIds)}" data-sm-rel-ver-cur="${esc(isRealVersion ? g.title : '')}">${isRealVersion ? '批量改版' : '归入版本'}</button>`);
        if (isRealVersion) {
          rollups.push(`<button type="button" class="sm-rel-text-btn" data-sm-rel-edit-archive="${esc(g.title)}">${arch ? '编辑结论' : '+ 归档结论'}</button>`);
        }
      }
      return `
        <section class="sm-rel-section${collapsed ? ' is-collapsed' : ''}" data-sm-rel-group="${esc(g.key)}">
          <div class="sm-rel-section-hd">
            <div class="sm-rel-section-l">
              ${selectableIds.length ? `<input type="checkbox" class="sm-rel-cb" data-sm-rel-repo-check="${esc(selectableIds.join(','))}" ${allChecked ? 'checked' : ''} title="全选本组" />` : ''}
              <button type="button" class="sm-rel-group-toggle${collapsed ? '' : ' is-open'}" data-sm-rel-toggle-group="${esc(g.key)}" title="${collapsed ? '展开分组' : '收起分组'}">
                ${icoChev}
                <span class="sm-rel-section-name">${ico}<span>${esc(g.title)}</span></span>
                ${g.subTag ? `<span class="sm-rel-section-sub">${esc(g.subTag)}</span>` : ''}
                <span class="sm-rel-section-cnt">${g.items.length}</span>
              </button>
              ${mode === 'repo' ? [...g.branches].slice(0, 3).map(b => `<code class="sm-rel-branch-code">${esc(b)}</code>`).join('') : ''}
            </div>
            ${rollups.length ? `<div class="sm-rel-section-rollups">${rollups.join('')}</div>` : ''}
          </div>
          ${!collapsed && arch ? relRenderVersionArchiveCardHTML(arch) : ''}
          ${collapsed ? '' : `<div class="sm-rel-card-list">${g.items.map(it => relRenderItemCard(it, isReleased, mode === 'repo' && g.key !== 'r:__infra' ? { focusRepoKey: g.key.slice(2) } : {})).join('')}</div>`}
        </section>`;
    }).join('');
  }

  function renderReleaseCenterPanel(stage) {
    if (!stage) return;
    if (S.relDirty && !S.relRefreshingGit) {
      S.relDirty = false;
      void loadReleaseCenter(false);
    }
    const data = relCurrentData();
    const pendingAll = data.pending || [];
    const releasedAll = data.released || [];
    const archivesAll = data.versionArchives || [];
    const isPendingTab = S.relTab !== 'released';

    // Distinct batches for filter select + auto-reset stale batch filter
    const batchSet = new Set();
    [...pendingAll, ...releasedAll].forEach(it => {
      const b = String(it.release?.batch || '').trim();
      if (b) batchSet.add(b);
    });
    archivesAll.forEach(a => {
      const v = String(a.version || '').trim();
      if (v) batchSet.add(v);
    });
    if (S.relBatch !== 'all' && !batchSet.has(S.relBatch)) {
      S.relBatch = 'all';
    }
    const batches = [...batchSet].sort((a, b) => b.localeCompare(a, undefined, { numeric: true, sensitivity: 'base' }));

    // Anti-thrash render signature
    const selKey = [...S.relSelected].sort().join(',');
    const expKey = [...S.relExpanded].sort().join(',');
    const colKey = [...S.relCollapsedGroups].sort().join(',');
    const archKey = archivesAll.map(a => `${a.version}:${a.updatedAt || ''}:${(a.conclusion || '').length}:${a.taskCount}`).join(',');
    const pipelinesAll = Array.isArray(data.pipelines) ? data.pipelines : [];
    const pipeKey = pipelinesAll.map(p => `${p.taskId}:${p.deployMode}:${p.taskStatus}:${p.verifyStatus}:${p.verifyRound}:${p.deployTaskId}:${p.rollbackTaskId || ''}:${p.pendingSourceCount}:${p.verifiedSourceCount}:${p.completedSteps || 0}/${p.totalSteps || 0}:${p.waitingGateStepId || ''}:${(p.pipelineSteps || []).map(st => st.status).join('.')}:${p.updatedAt || ''}`).join(',');
    const itemSig = arr => arr.map(it => `${it.taskId}:${it.title}:${it.release?.updatedAt || ''}:${it.release?.blocked ? 1 : 0}:${it.release?.blockedReason || ''}:${it.release?.refining ? 1 : 0}:${it.release?.verifiedByUser ? 1 : 0}:${(it.release?.extractWarnings || []).length}:${it.release?.batch || ''}:${it.release?.contributor || ''}:${it.staleCommits || 0}:${(it.overlaps || []).length}:${(it.origins || []).length}:${(it.release?.customChanges || []).length}:${(it.release?.repos || []).map(r => `${r.name}@${r.branch}@${r.commit || ''}@${r.aheadCommits || 0}@${r.driftWarning || ''}`).join(';')}`).join(',');
    const collabSig = `${S.relCollabOpen ? 1 : 0}:${S.relCollabLoading ? 1 : 0}:${S.relCollabColleagueOnly ? 1 : 0}:${S.relCollabIncludeAllRepos ? 1 : 0}:${S.relCollabDismissed.size}:${S.relCollabData?.scannedAt || ''}:${(S.relCollabData?.candidates || []).map(c => c.id).join(',')}`;
    const renderSig = [
      S.relTab, S.relView, S.relSearch, S.relBatch, S.relFilter, S.relRefreshingGit ? 1 : 0, selKey, expKey, colKey, archKey, pipeKey, collabSig,
      itemSig(pendingAll), itemSig(releasedAll),
    ].join('||');
    if (stage.querySelector('.sm-rel-panel') && renderSig === S.relRenderSig) {
      return;
    }
    S.relRenderSig = renderSig;

    const prevBodyEl = stage.querySelector('.sm-rel-body');
    const prevScrollTop = prevBodyEl ? prevBodyEl.scrollTop : 0;
    const prevSearchEl = document.activeElement?.matches?.('[data-sm-rel-search]') ? document.activeElement : null;
    const prevSelStart = prevSearchEl ? prevSearchEl.selectionStart : null;
    const prevSelEnd = prevSearchEl ? prevSearchEl.selectionEnd : null;

    const basePending = relFilterBase(pendingAll);
    const blockedCnt = basePending.filter(it => Boolean(it.release?.blocked)).length;
    const unverifiedCnt = basePending.filter(relIsUnverified).length;
    const infraCnt = basePending.filter(relHasInfraChanges).length;
    const overlapCnt = basePending.filter(it => (it.overlaps || []).length > 0).length;

    // Auto-reset active risk filter if its bucket becomes empty
    if (isPendingTab && S.relFilter !== 'all') {
      const fCnt = { blocked: blockedCnt, unverified: unverifiedCnt, infra: infraCnt, overlap: overlapCnt }[S.relFilter] || 0;
      if (fCnt === 0) S.relFilter = 'all';
    }

    const visiblePending = relFilterItems(pendingAll, isPendingTab);
    const visibleReleased = relFilterItems(releasedAll, false);
    const readyPending = visiblePending.filter(it => !it.release?.blocked);
    const activeList = isPendingTab ? visiblePending : visibleReleased;
    const selectablePool = isPendingTab ? readyPending : visibleReleased;
    const selectedActive = selectablePool.filter(it => S.relSelected.has(it.taskId));
    const isSelective = selectedActive.length > 0;
    const allVisibleSelected = selectablePool.length > 0 && selectedActive.length === selectablePool.length;
    const someVisibleSelected = selectedActive.length > 0 && selectedActive.length < selectablePool.length;
    const selectableIdsAttr = selectablePool.map(it => it.taskId).join(',');
    const targetCount = isSelective ? selectedActive.length : selectablePool.length;

    const icoRefresh = `<svg class="${S.relRefreshingGit ? 'sm-rel-spin' : ''}" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M21 12a9 9 0 1 1-2.64-6.36"/><polyline points="21 3 21 9 15 9"/></svg>`;
    const icoPlus = '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" aria-hidden="true"><path d="M12 5v14M5 12h14"/></svg>';
    const icoTag = '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M20.59 13.41 13.42 20.58a2 2 0 0 1-2.83 0L2 12V2h10l8.59 8.59a2 2 0 0 1 0 2.82Z"/><line x1="7" y1="7" x2="7.01" y2="7"/></svg>';
    const icoSpark = '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m12 3-1.9 5.8a2 2 0 0 1-1.3 1.3L3 12l5.8 1.9a2 2 0 0 1 1.3 1.3L12 21l1.9-5.8a2 2 0 0 1 1.3-1.3L21 12l-5.8-1.9a2 2 0 0 1-1.3-1.3Z"/></svg>';
    const icoDoc = '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z"/><polyline points="14 2 14 8 20 8"/><line x1="8" y1="13" x2="16" y2="13"/><line x1="8" y1="17" x2="13" y2="17"/></svg>';
    const icoSend = '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M22 2 11 13"/><polygon points="22 2 15 22 11 13 2 9 22 2"/></svg>';
    const icoEmptySend = '<svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M22 2 11 13"/><polygon points="22 2 15 22 11 13 2 9 22 2"/></svg>';
    const icoEmptyBox = '<svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M21 8a2 2 0 0 0-1-1.73l-7-4a2 2 0 0 0-2 0l-7 4A2 2 0 0 0 3 8v8a2 2 0 0 0 1 1.73l7 4a2 2 0 0 0 2 0l7-4A2 2 0 0 0 21 16Z"/><path d="m3.3 7 8.7 5 8.7-5"/><path d="M12 22V12"/></svg>';

    const totalInTab = isPendingTab ? pendingAll.length : releasedAll.length;
    const activeGroups = S.relView !== 'list' ? relCollectGroups(activeList, S.relView) : [];
    const allGroupsCollapsed = activeGroups.length > 0 && activeGroups.every(g => S.relCollapsedGroups.has(g.key));

    let archiveStripHTML = '';
    if (!isPendingTab && archivesAll.length > 0 && S.relView !== 'version') {
      const visibleArchives = S.relBatch !== 'all'
        ? archivesAll.filter(a => String(a.version || '') === S.relBatch)
        : archivesAll;
      if (visibleArchives.length === 1 && S.relBatch !== 'all') {
        archiveStripHTML = relRenderVersionArchiveCardHTML(visibleArchives[0]);
      } else if (visibleArchives.length > 0) {
        archiveStripHTML = `
          <div class="sm-rel-archive-strip">
            <span class="sm-rel-archive-strip-lbl">版本发布归档</span>
            <div class="sm-rel-archive-chips">
              ${visibleArchives.slice(0, 8).map(a => `<button type="button" class="sm-rel-archive-chip" data-sm-rel-edit-archive="${esc(a.version)}" title="${esc(a.conclusion || '')}"><strong>${esc(a.version)}</strong><span>${a.taskCount || 0} 项 · ${esc(relFormatTime(a.releasedAt))}</span></button>`).join('')}
            </div>
          </div>`;
      }
    }

    let bodyHTML = '';
    if (activeList.length === 0) {
      bodyHTML = isPendingTab
        ? `<div class="sm-rel-empty">
            <div class="sm-rel-empty-ico">${icoEmptySend}</div>
            <div class="sm-rel-empty-title">${totalInTab ? '当前筛选下没有匹配的待发项' : '暂无待发生产项'}</div>
            <div class="sm-rel-empty-sub">${totalInTab ? '请调整版本、风险筛选或搜索条件后重试。' : '已完成验收的任务可一键加入待发清单，也可以手动登记或扫描同事分支协同变更。'}</div>
            ${totalInTab && (S.relFilter !== 'all' || S.relSearch || S.relBatch !== 'all')
              ? `<button type="button" class="btn" data-sm-rel-reset-filters="1" style="margin-top:6px">显示全部待发</button>`
              : (!totalInTab ? `<div class="sm-rel-empty-acts"><button type="button" class="btn primary sm-rel-btn-ico" data-sm-rel-manual="1">${icoPlus}<span>手动登记待发项</span></button><button type="button" class="btn sm-rel-btn-ico" data-sm-rel-collab-scan="1" ${S.relCollabLoading ? 'disabled' : ''}><span>${S.relCollabLoading ? '扫描中…' : '协同扫描'}</span></button></div>` : '')}
          </div>`
        : `<div class="sm-rel-empty">
            <div class="sm-rel-empty-ico">${icoEmptyBox}</div>
            <div class="sm-rel-empty-title">${totalInTab ? '无匹配的发布记录' : '暂无已发布记录'}</div>
            <div class="sm-rel-empty-sub">${totalInTab ? '请调整筛选条件查看历史版本。' : '在「待发布」中将变更标记为已发后，这里会自动沉淀发版记录与归档结论。'}</div>
          </div>`;
    } else if (S.relView === 'list') {
      bodyHTML = `<div class="sm-rel-card-list">${activeList.map(it => relRenderItemCard(it, !isPendingTab)).join('')}</div>`;
    } else {
      bodyHTML = relRenderGroupedSections(activeList, !isPendingTab, S.relView);
    }

    const filterPills = [];
    if (isPendingTab && basePending.length > 0) {
      filterPills.push(`<button type="button" class="sm-rel-fpill${S.relFilter === 'all' ? ' active' : ''}" data-sm-rel-filter="all">全部 <span>${basePending.length}</span></button>`);
      if (blockedCnt > 0) filterPills.push(`<button type="button" class="sm-rel-fpill is-danger${S.relFilter === 'blocked' ? ' active' : ''}" data-sm-rel-filter="blocked"><i class="sm-rel-fdot" aria-hidden="true"></i>阻塞 <span>${blockedCnt}</span></button>`);
      if (unverifiedCnt > 0) filterPills.push(`<button type="button" class="sm-rel-fpill is-warn${S.relFilter === 'unverified' ? ' active' : ''}" data-sm-rel-filter="unverified"><i class="sm-rel-fdot" aria-hidden="true"></i>待核对 <span>${unverifiedCnt}</span></button>`);
      if (infraCnt > 0) filterPills.push(`<button type="button" class="sm-rel-fpill is-accent${S.relFilter === 'infra' ? ' active' : ''}" data-sm-rel-filter="infra"><i class="sm-rel-fdot" aria-hidden="true"></i>含配置/SQL <span>${infraCnt}</span></button>`);
      if (overlapCnt > 0) filterPills.push(`<button type="button" class="sm-rel-fpill is-warn${S.relFilter === 'overlap' ? ' active' : ''}" data-sm-rel-filter="overlap"><i class="sm-rel-fdot" aria-hidden="true"></i>有重叠 <span>${overlapCnt}</span></button>`);
    }

    const icoCollab = '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2"/><circle cx="9" cy="7" r="4"/><path d="M22 21v-2a4 4 0 0 0-3-3.87"/><path d="M16 3.13a4 4 0 0 1 0 7.75"/></svg>';
    const collabVisibleCands = relVisibleCollabCandidates();
    const collabPanelHTML = (isPendingTab && (S.relCollabOpen || S.relCollabLoading)) ? relRenderCollabPanelHTML(collabVisibleCands) : '';

    const tabsHTML = `
      <button type="button" class="sm-rel-tab${isPendingTab ? ' active' : ''}" data-sm-rel-tab="pending">待发布 <span class="sm-rel-tab-cnt">${pendingAll.length}</span></button>
      <button type="button" class="sm-rel-tab${!isPendingTab ? ' active' : ''}" data-sm-rel-tab="released">已发布 <span class="sm-rel-tab-cnt">${releasedAll.length}</span></button>`;

    const headerTailHTML = `
      ${batches.length ? `
        <select class="native-sel sm-rel-batch-sel" data-sm-rel-batch="1">
          <option value="all" ${S.relBatch === 'all' ? 'selected' : ''}>全部版本</option>
          ${batches.map(b => `<option value="${esc(b)}" ${S.relBatch === b ? 'selected' : ''}>${esc(b)}</option>`).join('')}
        </select>` : ''}
      <button type="button" class="sm-rel-icon-btn is-lg" data-sm-rel-refresh="1" title="${S.relRefreshingGit ? '正在刷新 Git 实况…' : '刷新 Git 实况'}" aria-label="刷新 Git 实况" ${S.relRefreshingGit ? 'disabled' : ''}>${icoRefresh}</button>
      ${isPendingTab && totalInTab > 0 ? `<button type="button" class="btn sm-rel-btn-ico sm-rel-collab-btn${collabVisibleCands.length ? ' has-hits' : ''}${S.relCollabOpen ? ' is-open' : ''}" data-sm-rel-collab-scan="1" title="自动识别同事在 Git 分支或云效中已完成但不在清单里的协同变更" ${S.relCollabLoading ? 'disabled' : ''}>${icoCollab}<span>${S.relCollabLoading ? '扫描中…' : '协同扫描'}</span>${collabVisibleCands.length ? `<span class="sm-rel-collab-cnt">${collabVisibleCands.length}</span>` : ''}</button>` : ''}
      ${isPendingTab && totalInTab > 0 ? `<button type="button" class="btn sm-rel-btn-ico sm-rel-add-btn" data-sm-rel-manual="1">${icoPlus}<span>手动登记</span></button>` : ''}`;

    const batchStateCls = isSelective ? 'is-batch-active' : 'is-batch-idle';
    const actionBarHTML = totalInTab === 0 ? '' : `
      <div class="sm-rel-bar-l">
        <div class="sm-rel-bar-grp">
          ${selectablePool.length > 0 ? `
            <label class="sm-rel-sel-all" title="${allVisibleSelected ? '取消全选当前列表' : '全选当前列表可勾选项'}">
              <input type="checkbox" class="sm-rel-cb" data-sm-rel-select-all="${esc(selectableIdsAttr)}" ${allVisibleSelected ? 'checked' : ''} />
              <span>全选</span>
            </label>` : ''}
          <div class="sm-rel-view-seg" role="group" aria-label="视图维度">
            <button type="button" class="sm-rel-seg-btn${S.relView === 'repo' ? ' active' : ''}" data-sm-rel-view="repo">按工程</button>
            <button type="button" class="sm-rel-seg-btn${S.relView === 'version' ? ' active' : ''}" data-sm-rel-view="version">按版本</button>
            <button type="button" class="sm-rel-seg-btn${S.relView === 'list' ? ' active' : ''}" data-sm-rel-view="list">按任务</button>
            <button type="button" class="sm-rel-seg-btn${S.relView === 'branch' ? ' active' : ''}" data-sm-rel-view="branch">按分支</button>
            <button type="button" class="sm-rel-seg-btn${S.relView === 'category' ? ' active' : ''}" data-sm-rel-view="category">按变更</button>
          </div>
          ${activeGroups.length > 1 ? `<button type="button" class="sm-rel-text-btn sm-rel-collapse-all-btn" data-sm-rel-toggle-all-groups="${allGroupsCollapsed ? 'expand' : 'collapse'}">${allGroupsCollapsed ? '展开分组' : '收起分组'}</button>` : ''}
        </div>
        ${filterPills.length ? `<span class="sm-rel-bar-sep" aria-hidden="true"></span><div class="sm-rel-filter-pills">${filterPills.join('')}</div>` : ''}
        ${isSelective ? `
          <span class="sm-rel-bar-sep" aria-hidden="true"></span>
          <div class="sm-rel-scope">
            <span class="sm-rel-scope-badge">已选 ${selectedActive.length}/${selectablePool.length} 项</span>
            <button type="button" class="sm-rel-text-btn" data-sm-rel-clear-sel="1">取消勾选</button>
          </div>` : ''}
      </div>
      ${isPendingTab && readyPending.length > 0 ? `
        <div class="sm-rel-bar-r">
          <span class="sm-rel-bar-sep is-right-sep" aria-hidden="true"></span>
          <div class="sm-rel-action-btns ${batchStateCls}">
            <button type="button" class="btn sm-rel-btn-ico is-batch-scoped" data-sm-rel-batch-ver="1" title="批量设置或修改版本号">${icoTag}<span>改版本${isSelective ? ` (${selectedActive.length})` : ''}</span></button>
            <button type="button" class="btn sm-rel-btn-ico is-ai-soft" data-sm-rel-analyze="ai" title="调用 AI 归并分析风险、覆盖与执行顺序">${icoSpark}<span>AI 分析</span></button>
            <button type="button" class="btn sm-rel-btn-ico" data-sm-rel-analyze="fast" title="本地快速生成技术发版单与群通告">${icoDoc}<span>发版单</span></button>
            <button type="button" class="btn sm-rel-btn-ico is-batch-scoped" data-sm-rel-exec-menu="1" title="派发发版核对或执行生产发布任务">${icoSend}<span>执行 ▾</span></button>
            <button type="button" class="btn sm-rel-mark-btn${isSelective ? ' primary is-cta-ok' : ' is-idle'}" data-sm-rel-mark-scope="1" title="${isSelective ? `标记已勾选的 ${targetCount} 项已发生产` : '勾选待发项后批量标记，或直接点击标记当前全部就绪项'}"><span>标记已发</span>${isSelective ? `<span class="sm-rel-btn-cnt">${targetCount}</span>` : ''}</button>
          </div>
        </div>` : (!isPendingTab && activeList.length > 0 ? `
        <div class="sm-rel-bar-r">
          <span class="sm-rel-bar-sep is-right-sep" aria-hidden="true"></span>
          <div class="sm-rel-action-btns ${batchStateCls}">
            <button type="button" class="btn sm-rel-btn-ico is-batch-scoped" data-sm-rel-batch-ver="1" title="批量设置或修改已发项的版本号">${icoTag}<span>改版本${isSelective ? ` (${selectedActive.length})` : ''}</span></button>
            <button type="button" class="btn sm-rel-btn-ico" data-sm-rel-edit-archive="${esc(S.relBatch !== 'all' ? S.relBatch : (batches[0] || ''))}" title="记录或编辑版本发布结论归档">${icoDoc}<span>归档结论</span></button>
          </div>
        </div>` : '')}`;

    // Preserve the live search <input> DOM node across re-renders so Chinese IME composition is never aborted!
    const existingPanel = stage.querySelector('.sm-rel-panel');
    const existingSearch = existingPanel?.querySelector('[data-sm-rel-search]');
    const existingTabs = existingPanel?.querySelector('.sm-rel-tabs');
    const existingTail = existingPanel?.querySelector('.sm-rel-header-r-tail');
    const existingActionBar = existingPanel?.querySelector('.sm-rel-action-bar');
    const existingBody = existingPanel?.querySelector('.sm-rel-body');

    const pipelineStripHTML = isPendingTab ? relRenderPipelineStripHTML(pipelinesAll) : '';

    if (existingPanel && existingSearch && existingTabs && existingTail && existingActionBar && existingBody) {
      existingTabs.innerHTML = tabsHTML;
      existingTail.innerHTML = headerTailHTML;
      existingActionBar.className = `sm-rel-action-bar${isSelective ? ' is-selective' : ''}`;
      existingActionBar.style.display = actionBarHTML ? '' : 'none';
      existingActionBar.innerHTML = actionBarHTML;
      existingBody.innerHTML = `${pipelineStripHTML}${collabPanelHTML}${archiveStripHTML}${bodyHTML}`;
      if (document.activeElement !== existingSearch && !S.imeComposing && existingSearch.value !== S.relSearch) {
        existingSearch.value = S.relSearch;
      }
      if (prevScrollTop > 0) existingBody.scrollTop = prevScrollTop;
    } else {
      stage.innerHTML = `
        <div class="sm-rel-panel">
          <header class="sm-rel-header">
            <div class="sm-rel-header-l">
              <h1 class="sm-rel-title">生产发布中心</h1>
              <div class="sm-rel-tabs" role="tablist">${tabsHTML}</div>
            </div>
            <div class="sm-rel-header-r">
              <input type="search" class="native-input sm-rel-search" data-sm-rel-search="1" value="${esc(S.relSearch)}" placeholder="搜任务、工单、工程、变更…" />
              <div class="sm-rel-header-r-tail" style="display:contents">${headerTailHTML}</div>
            </div>
          </header>

          <div class="sm-rel-action-bar${isSelective ? ' is-selective' : ''}"${actionBarHTML ? '' : ' style="display:none"'}>${actionBarHTML}</div>

          <div class="sm-rel-body">${pipelineStripHTML}${collabPanelHTML}${archiveStripHTML}${bodyHTML}</div>
        </div>`;
      if (prevScrollTop > 0) {
        const nextBody = stage.querySelector('.sm-rel-body');
        if (nextBody) nextBody.scrollTop = prevScrollTop;
      }
      if (prevSearchEl) {
        const nextSearch = stage.querySelector('[data-sm-rel-search]');
        if (nextSearch) {
          nextSearch.focus();
          try {
            if (prevSelStart !== null && prevSelEnd !== null) nextSearch.setSelectionRange(prevSelStart, prevSelEnd);
          } catch {}
        }
      }
    }
    const selAllCb = stage.querySelector('[data-sm-rel-select-all]');
    if (selAllCb) selAllCb.indeterminate = someVisibleSelected;
    stage.querySelectorAll('[data-sm-rel-repo-check]').forEach(cb => {
      const ids = String(cb.dataset.smRelRepoCheck || '').split(',').map(x => x.trim()).filter(Boolean);
      const hit = ids.filter(id => S.relSelected.has(id)).length;
      cb.indeterminate = hit > 0 && hit < ids.length;
    });
    if ($('#smRelExtractPopover') && !S.relExtractAnchorBtn?.closest?.('.modal-layer')) {
      const nextAnchor = S.relExtractTargetId
        ? stage.querySelector(`[data-sm-rel-reextract="${CSS.escape(S.relExtractTargetId)}"]`)
        : null;
      if (nextAnchor) {
        S.relExtractAnchorBtn = nextAnchor;
      } else {
        closeReleaseExtractPopover();
      }
    }
  }

  function relCustomRowHTML(cat = '', detail = '') {
    return `<div class="sm-rel-custom-row">
      <input type="text" class="native-input sm-rel-custom-cat" value="${esc(cat)}" placeholder="类型（如 Kafka / ES）" />
      <input type="text" class="native-input sm-rel-custom-det" value="${esc(detail)}" placeholder="具体变更内容（Topic、索引名、开关、命令等）" />
      <button type="button" class="sm-rel-icon-btn is-danger" data-sm-rel-rm-custom="1" title="移除" aria-label="移除"><svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.1" stroke-linecap="round"><path d="M18 6 6 18M6 6l12 12"/></svg></button>
    </div>`;
  }

  function ensureReleaseModals() {
    if (!$('#smRelManifestModal')) {
      const m = document.createElement('div');
      m.className = 'modal-layer';
      m.id = 'smRelManifestModal';
      m.setAttribute('role', 'dialog');
      m.setAttribute('aria-modal', 'true');
      m.setAttribute('aria-labelledby', 'smRelManTitle');
      m.innerHTML = `
        <div class="modal-box sm-rel-modal-box" data-drop-scope="relmanifest">
          <div class="modal-hd">
            <div>
              <h3 id="smRelManTitle">编辑生产发布清单</h3>
            </div>
            <button type="button" class="icon-btn" data-sm-close-modal="smRelManifestModal" aria-label="关闭">${SM_ICONS.close}</button>
          </div>
          <div class="modal-body sm-rel-modal-body">
            <details class="sm-rel-paste-box" id="smRelPasteBox">
              <summary class="sm-rel-paste-sum">✦ 拖入 .md 文件或粘贴说明自动填充</summary>
              <div class="sm-rel-paste-body">
                <textarea id="smRelPasteInput" class="native-ta" style="min-height:66px" placeholder="拖入 .md 文件，或粘贴发版说明、MR 链接、配置 / SQL 变更…"></textarea>
                <div class="sm-rel-paste-acts">
                  <div class="sm-rel-paste-acts-l">
                    <button type="button" class="btn sm-btn-xs" id="smRelPastePickBtn" data-sm-rel-pick-md="1">选择 .md 文件</button>
                    <input type="file" id="smRelMdFilePicker" accept=".md,.markdown,.txt,.log,.yml,.yaml,.json,text/markdown,text/plain" style="display:none" />
                    <span class="sm-rel-paste-file" id="smRelPasteFileName"></span>
                    <span class="sm-muted" id="smRelPasteEngineHint"></span>
                  </div>
                  <button type="button" class="btn sm-btn-xs" id="smRelPasteParseBtn" data-sm-rel-parse-collab="1">✦ AI 解析填充</button>
                </div>
              </div>
            </details>
            <div class="sm-rel-form-grid">
              <div class="s-field" style="grid-column:1 / -1">
                <label for="smRelManName"><span>待发项标题 <span style="color:var(--danger)" aria-hidden="true">*</span></span></label>
                <input id="smRelManName" type="text" class="native-input" placeholder="例如：Apollo 生产新增订单超时开关 / Kafka Topic 扩容" oninput="this.classList.remove('is-invalid')" />
              </div>
              <div class="s-field">
                <label for="smRelManStage">发布阶段</label>
                <select id="smRelManStage" class="native-sel">
                  <option value="pending_prod" data-tone="accent">待发生产</option>
                  <option value="released_prod" data-tone="ok">已发生产</option>
                </select>
              </div>
              <div class="s-field">
                <label for="smRelManBatch">发版批次 / 版本号</label>
                <input id="smRelManBatch" type="text" class="native-input" placeholder="例如：2026-12-05 或 v1.8.0" />
              </div>
              <div class="s-field" style="grid-column:1 / -1">
                <label for="smRelManContributor">协同开发 / 提交人</label>
                <input id="smRelManContributor" type="text" class="native-input" placeholder="例如：张三（留空表示本人任务）" />
              </div>
              <div class="s-field" style="grid-column:1 / -1">
                <label for="smRelManRepos">关联代码工程</label>
                <textarea id="smRelManRepos" class="native-ta sm-rel-ta" placeholder="web-app | main | a1b2c3d4 | https://..."></textarea>
              </div>
              <div class="s-field">
                <label for="smRelManConfigs">配置中心 / 环境变量（每行一条）</label>
                <textarea id="smRelManConfigs" class="native-ta sm-rel-ta" placeholder="Apollo application: order.timeout=30s"></textarea>
              </div>
              <div class="s-field">
                <label for="smRelManMigs">SQL / 数据迁移（每行一条）</label>
                <textarea id="smRelManMigs" class="native-ta sm-rel-ta" placeholder="db/20261205_add_idx.sql（发版前执行）"></textarea>
              </div>
              <div class="s-field" style="grid-column:1 / -1">
                <div class="sm-rel-custom-hd">
                  <label>扩展变更项</label>
                  <div class="sm-rel-custom-presets">
                    ${['Kafka', 'Elasticsearch', 'Redis', 'K8s/网关', '定时任务', '自定义'].map(p => `<button type="button" class="sm-rel-preset-chip" data-sm-rel-add-custom="${esc(p === '自定义' ? '' : p)}">+ ${esc(p)}</button>`).join('')}
                  </div>
                </div>
                <div id="smRelCustomList" class="sm-rel-custom-list"></div>
              </div>
              <div class="s-field">
                <label for="smRelManDeps">服务依赖与发布顺序（每行一条）</label>
                <textarea id="smRelManDeps" class="native-ta sm-rel-ta" placeholder="先发 user-service，再发 api-gateway"></textarea>
              </div>
              <div class="s-field">
                <label for="smRelManVerify">线上回归 / 验证要点（每行一条）</label>
                <textarea id="smRelManVerify" class="native-ta sm-rel-ta" placeholder="验证下单超时自动取消及退款回调"></textarea>
              </div>
              <div class="s-field" style="grid-column:1 / -1">
                <label for="smRelManNotes">发布备注</label>
                <textarea id="smRelManNotes" class="native-ta" style="min-height:54px" placeholder="灰度策略、回滚预案或特殊说明…"></textarea>
              </div>
            </div>
          </div>
          <div class="modal-ft" style="justify-content:space-between">
            <div>
              <button type="button" class="btn" id="smRelManReextractBtn" data-sm-rel-modal-reextract="1" style="display:none">AI 重新提炼 ▾</button>
            </div>
            <div style="display:flex;gap:8px">
              <button type="button" class="btn" data-sm-close-modal="smRelManifestModal">取消</button>
              <button type="button" class="btn primary" id="smRelManSaveBtn" data-sm-rel-save-manifest="1">保存清单</button>
            </div>
          </div>
        </div>`;
      document.body.appendChild(m);
      C()?.bindSafeBackdropDismiss?.(m, () => closeSmartModal(m));
    }

    if (!$('#smRelContextModal')) {
      const m = document.createElement('div');
      m.className = 'modal-layer';
      m.id = 'smRelContextModal';
      m.setAttribute('role', 'dialog');
      m.setAttribute('aria-modal', 'true');
      m.setAttribute('aria-labelledby', 'smRelCtxTitle');
      m.innerHTML = `
        <div class="modal-box sm-rel-analysis-box sm-rel-context-box">
          <div class="modal-hd">
            <div>
              <h3 id="smRelCtxTitle">原始待办与交付上下文</h3>
            </div>
            <button type="button" class="icon-btn" data-sm-close-modal="smRelContextModal" aria-label="关闭">${SM_ICONS.close}</button>
          </div>
          <div class="modal-body sm-rel-modal-body" id="smRelCtxBody"></div>
          <div class="modal-ft sm-rel-ana-ft">
            <div style="display:flex;gap:8px;flex-wrap:wrap">
              <button type="button" class="btn" id="smRelCtxJumpBtn">跳转到原任务</button>
              <button type="button" class="btn" id="smRelCtxReextractBtn">AI 重新提炼 ▾</button>
            </div>
            <div style="display:flex;gap:8px">
              <button type="button" class="btn" id="smRelCtxEditBtn">编辑清单</button>
              <button type="button" class="btn primary is-cta-ok" id="smRelCtxConfirmBtn" style="display:none">确认清单无误</button>
              <button type="button" class="btn" data-sm-close-modal="smRelContextModal">关闭</button>
            </div>
          </div>
        </div>`;
      document.body.appendChild(m);
      C()?.bindSafeBackdropDismiss?.(m, () => closeSmartModal(m));
    }

    if (!$('#smRelAnalysisModal')) {
      const m = document.createElement('div');
      m.className = 'modal-layer';
      m.id = 'smRelAnalysisModal';
      m.setAttribute('role', 'dialog');
      m.setAttribute('aria-modal', 'true');
      m.setAttribute('aria-labelledby', 'smRelAnaTitle');
      m.innerHTML = `
        <div class="modal-box sm-rel-analysis-box">
          <div class="modal-hd">
            <div>
              <h3 id="smRelAnaTitle">统一发版分析</h3>
              <p id="smRelAnaSub"></p>
            </div>
            <button type="button" class="icon-btn" data-sm-close-modal="smRelAnalysisModal" aria-label="关闭">${SM_ICONS.close}</button>
          </div>
          <div class="modal-body sm-rel-modal-body" id="smRelAnaBody"></div>
          <div class="modal-ft sm-rel-ana-ft">
            <div style="display:flex;gap:8px;flex-wrap:wrap">
              <button type="button" class="btn" data-sm-rel-copy-ana="tech">复制技术发版单</button>
              <button type="button" class="btn" data-sm-rel-copy-ana="ann">复制群发通告</button>
            </div>
            <div style="display:flex;gap:8px;flex-wrap:wrap;align-items:center">
              <div id="smRelAnaHostWrap" style="display:none"></div>
              <button type="button" class="btn" data-sm-rel-ana-dispatch="verify">派发核对</button>
              <button type="button" class="btn" data-sm-rel-ana-dispatch="deploy">派发发布</button>
              <button type="button" class="btn primary is-cta-ok" data-sm-rel-ana-mark="1">标记已发生产</button>
            </div>
          </div>
        </div>`;
      document.body.appendChild(m);
      C()?.bindSafeBackdropDismiss?.(m, () => closeSmartModal(m));
    }

    if (!$('#smRelMarkModal')) {
      const m = document.createElement('div');
      m.className = 'modal-layer';
      m.id = 'smRelMarkModal';
      m.setAttribute('role', 'dialog');
      m.setAttribute('aria-modal', 'true');
      m.setAttribute('aria-labelledby', 'smRelMarkTitle');
      m.innerHTML = `
        <div class="modal-box sm-rel-mark-box">
          <div class="modal-hd">
            <div>
              <h3 id="smRelMarkTitle">标记已发布到生产</h3>
            </div>
            <button type="button" class="icon-btn" data-sm-close-modal="smRelMarkModal" aria-label="关闭">${SM_ICONS.close}</button>
          </div>
          <div class="modal-body" style="display:flex;flex-direction:column;gap:12px">
            <div id="smRelMarkPreview" class="sm-rel-mark-preview"></div>
            <div class="s-field">
              <label for="smRelMarkBatch">归档目标版本 / 批次</label>
              <div id="smRelMarkVerChips" class="sm-rel-ver-chips"></div>
              <input id="smRelMarkBatch" type="text" class="native-input" placeholder="例如：v1.3.0 或 2026-12-09" />
            </div>
            <div class="s-field">
              <div style="display:flex;align-items:center;justify-content:space-between;gap:8px">
                <label for="smRelMarkNotes">发布结论（支持 Markdown）</label>
                <button type="button" class="sm-rel-text-btn" data-sm-rel-auto-conclusion="mark">自动汇总本次发布项</button>
              </div>
              <textarea id="smRelMarkNotes" class="native-ta" style="min-height:92px" placeholder="例如：v1.3.0 生产全量发布完成，Apollo 配置已热更新生效，核心接口与页面回归通过。"></textarea>
            </div>
            <label class="sm-rel-arch-chk">
              <input type="checkbox" id="smRelMarkArchiveCb" checked />
              <span>同步将发布结论统一归档到上述版本记录中</span>
            </label>
          </div>
          <div class="modal-ft" style="justify-content:flex-end">
            <button type="button" class="btn" data-sm-close-modal="smRelMarkModal">取消</button>
            <button type="button" class="btn primary is-cta-ok" id="smRelMarkConfirmBtn" data-sm-rel-confirm-mark="1">确认标记已发并归档</button>
          </div>
        </div>`;
      document.body.appendChild(m);
      C()?.bindSafeBackdropDismiss?.(m, () => closeSmartModal(m));
    }

    if (!$('#smRelBatchVerModal')) {
      const m = document.createElement('div');
      m.className = 'modal-layer';
      m.id = 'smRelBatchVerModal';
      m.setAttribute('role', 'dialog');
      m.setAttribute('aria-modal', 'true');
      m.setAttribute('aria-labelledby', 'smRelBatchVerTitle');
      m.innerHTML = `
        <div class="modal-box sm-rel-mark-box">
          <div class="modal-hd">
            <div>
              <h3 id="smRelBatchVerTitle">批量修改版本</h3>
            </div>
            <button type="button" class="icon-btn" data-sm-close-modal="smRelBatchVerModal" aria-label="关闭">${SM_ICONS.close}</button>
          </div>
          <div class="modal-body" style="display:flex;flex-direction:column;gap:12px">
            <div id="smRelBatchVerPreview" class="sm-rel-mark-preview"></div>
            <div class="s-field">
              <label for="smRelBatchVerInput">目标版本号</label>
              <div id="smRelBatchVerChips" class="sm-rel-ver-chips"></div>
              <input id="smRelBatchVerInput" type="text" class="native-input" placeholder="输入版本号，如 v1.3.0 / v1.4.0（或点下方清空）" />
            </div>
          </div>
          <div class="modal-ft" style="justify-content:space-between">
            <button type="button" class="btn" id="smRelBatchVerClearBtn" data-sm-rel-clear-ver="1">清空版本</button>
            <div style="display:flex;gap:8px">
              <button type="button" class="btn" data-sm-close-modal="smRelBatchVerModal">取消</button>
              <button type="button" class="btn primary" id="smRelBatchVerConfirmBtn" data-sm-rel-confirm-batch-ver="1">确认修改</button>
            </div>
          </div>
        </div>`;
      document.body.appendChild(m);
      C()?.bindSafeBackdropDismiss?.(m, () => closeSmartModal(m));
    }

    if (!$('#smRelPromoteModal')) {
      const m = document.createElement('div');
      m.className = 'modal-layer';
      m.id = 'smRelPromoteModal';
      m.setAttribute('role', 'dialog');
      m.setAttribute('aria-modal', 'true');
      m.setAttribute('aria-labelledby', 'smRelPromoteTitle');
      m.innerHTML = `
        <div class="modal-box sm-rel-promote-box">
          <div class="modal-hd">
            <div class="sm-rel-promote-hd">
              <h3 id="smRelPromoteTitle">同步核对结果并推进发布</h3>
              <span class="sm-rel-pill is-accent" id="smRelPromoteMeta"></span>
            </div>
            <button type="button" class="icon-btn" data-sm-close-modal="smRelPromoteModal" aria-label="关闭">${SM_ICONS.close}</button>
          </div>
          <div class="modal-body" style="display:flex;flex-direction:column;gap:10px">
            <div id="smRelPromoteDrift" class="sm-rel-drift-box" style="display:none"></div>
            <div class="s-field">
              <label for="smRelPromoteConclusion">核对结论</label>
              <textarea id="smRelPromoteConclusion" class="native-ta" style="min-height:96px" placeholder="确认最终仓库/分支/Commit、配置与 SQL 变更结论…"></textarea>
            </div>
            <div class="sm-rel-promote-opts">
              <label class="sm-rel-opt-chk"><input type="checkbox" id="smRelPromoteRefreshGit" checked /><span>同步关联仓库最新 Git 分支与 Commit 快照</span></label>
              <label class="sm-rel-opt-chk"><input type="checkbox" id="smRelPromoteMarkVer" checked /><span>将勾选待发项标为「已核对」</span></label>
              <label class="sm-rel-opt-chk"><input type="checkbox" id="smRelPromoteGateHighRisk" /><span>SQL / 核心配置执行前暂停人工放行</span></label>
            </div>
            <div class="s-field">
              <label id="smRelPromoteItemsLbl">关联待发清单</label>
              <div id="smRelPromoteItems" class="sm-rel-promote-items"></div>
            </div>
          </div>
          <div class="modal-ft" style="justify-content:space-between">
            <button type="button" class="btn" id="smRelPromoteReverifyBtn" data-sm-rel-promote-reverify="1">再核一轮</button>
            <div style="display:flex;gap:8px">
              <button type="button" class="btn" data-sm-close-modal="smRelPromoteModal">取消</button>
              <button type="button" class="btn" id="smRelPromoteSyncBtn" data-sm-rel-promote-sync="1">仅同步核对无误</button>
              <button type="button" class="btn primary is-cta-ok" id="smRelPromoteDeployBtn" data-sm-rel-promote-deploy="1">同步并派发生产发布</button>
            </div>
          </div>
        </div>`;
      document.body.appendChild(m);
      C()?.bindSafeBackdropDismiss?.(m, () => closeSmartModal(m));
    }

    if (!$('#smRelRollbackModal')) {
      const m = document.createElement('div');
      m.className = 'modal-layer';
      m.id = 'smRelRollbackModal';
      m.setAttribute('role', 'dialog');
      m.setAttribute('aria-modal', 'true');
      m.setAttribute('aria-labelledby', 'smRelRollbackTitle');
      m.innerHTML = `
        <div class="modal-box sm-rel-promote-box">
          <div class="modal-hd">
            <div class="sm-rel-promote-hd">
              <h3 id="smRelRollbackTitle">生成生产回滚任务（逆序）</h3>
              <span class="sm-rel-pill is-danger" id="smRelRollbackMeta"></span>
            </div>
            <button type="button" class="icon-btn" data-sm-close-modal="smRelRollbackModal" aria-label="关闭">${SM_ICONS.close}</button>
          </div>
          <div class="modal-body" style="display:flex;flex-direction:column;gap:10px">
            <div id="smRelRollbackNotice" class="sm-rel-drift-box is-warn" style="display:none"></div>
            <div class="s-field">
              <label for="smRelRollbackReason">回滚原因</label>
              <input id="smRelRollbackReason" type="text" class="native-input" placeholder="例如：核心接口 500 飙升 / 回归验证不通过" />
            </div>
            <div class="s-field">
              <label>逆序回滚快照（勾选需要回滚的服务）</label>
              <div id="smRelRollbackList" class="sm-rel-promote-items"></div>
            </div>
            <div class="sm-rel-promote-opts">
              <label class="sm-rel-opt-chk"><input type="checkbox" id="smRelRollbackIncludeCfg" checked /> 包含配置中心 / SQL 变更核查</label>
              <label class="sm-rel-opt-chk"><input type="checkbox" id="smRelRollbackGate" checked /> 回滚前先人工确认基线与影响范围（推荐）</label>
            </div>
          </div>
          <div class="modal-ft" style="justify-content:flex-end;gap:8px">
            <button type="button" class="btn" data-sm-close-modal="smRelRollbackModal">取消</button>
            <button type="button" class="btn danger" id="smRelRollbackConfirmBtn" data-sm-rel-confirm-rollback="1">生成并派发回滚任务</button>
          </div>
        </div>`;
      document.body.appendChild(m);
      C()?.bindSafeBackdropDismiss?.(m, () => closeSmartModal(m));
    }

    if (!$('#smRelArchiveModal')) {
      const m = document.createElement('div');
      m.className = 'modal-layer';
      m.id = 'smRelArchiveModal';
      m.setAttribute('role', 'dialog');
      m.setAttribute('aria-modal', 'true');
      m.setAttribute('aria-labelledby', 'smRelArchTitle');
      m.innerHTML = `
        <div class="modal-box sm-rel-analysis-box sm-rel-context-box">
          <div class="modal-hd">
            <div>
              <h3 id="smRelArchTitle">版本发布结论归档</h3>
            </div>
            <button type="button" class="icon-btn" data-sm-close-modal="smRelArchiveModal" aria-label="关闭">${SM_ICONS.close}</button>
          </div>
          <div class="modal-body" style="display:flex;flex-direction:column;gap:12px">
            <div class="s-field">
              <label for="smRelArchVersion">版本号</label>
              <div id="smRelArchVerChips" class="sm-rel-ver-chips"></div>
              <input id="smRelArchVersion" type="text" class="native-input" placeholder="例如：v1.3.0" />
            </div>
            <div class="s-field">
              <div style="display:flex;align-items:center;justify-content:space-between;gap:8px">
                <label for="smRelArchConclusion">统一发布结论（Markdown）</label>
                <button type="button" class="sm-rel-text-btn" data-sm-rel-auto-conclusion="archive">自动汇总该版本发布项</button>
              </div>
              <textarea id="smRelArchConclusion" class="native-ta" style="min-height:160px;font-family:var(--font-mono);font-size:12px;line-height:1.55" placeholder="记录本次版本上线结果、配置/SQL 变更执行情况、线上回归结论与遗留注意事项…"></textarea>
            </div>
            <div id="smRelArchTasksWrap" class="sm-rel-mark-preview" style="display:none"></div>
          </div>
          <div class="modal-ft" style="justify-content:space-between">
            <div style="display:flex;gap:8px">
              <button type="button" class="btn danger" id="smRelArchDeleteBtn" data-sm-rel-delete-archive="1" style="display:none">删除归档</button>
              <button type="button" class="btn" id="smRelArchCopyBtn" data-sm-rel-copy-arch-modal="1">复制结论</button>
            </div>
            <div style="display:flex;gap:8px">
              <button type="button" class="btn" data-sm-close-modal="smRelArchiveModal">取消</button>
              <button type="button" class="btn primary" id="smRelArchSaveBtn" data-sm-rel-save-archive="1">保存归档</button>
            </div>
          </div>
        </div>`;
      document.body.appendChild(m);
      C()?.bindSafeBackdropDismiss?.(m, () => closeSmartModal(m));
    }
  }

  function openReleaseContextModal(taskId) {
    ensureReleaseModals();
    const data = relCurrentData();
    const allItems = [...(data.pending || []), ...(data.released || [])];
    const item = allItems.find(x => x.taskId === taskId);
    if (!item) return;
    S.relCtxTaskId = taskId;
    const renderMd = C()?.renderMarkdown;
    $('#smRelCtxTitle').textContent = item.title || '原始待办与交付上下文';
    const reBtn = $('#smRelCtxReextractBtn');
    if (reBtn) reBtn.style.display = item.release?.manualEntry ? 'none' : '';
    const confirmBtn = $('#smRelCtxConfirmBtn');
    if (confirmBtn) confirmBtn.style.display = (!item.release?.verifiedByUser && item.release?.stage === 'pending_prod') ? '' : 'none';
    const extractWarns = Array.isArray(item.release?.extractWarnings) ? item.release.extractWarnings : [];
    const warnsHTML = (!item.release?.verifiedByUser && extractWarns.length) ? `
      <div class="sm-rel-ana-warns is-soft">
        <div class="sm-rel-ana-sec-hd">提炼自检提醒</div>
        ${extractWarns.map(w => `<div class="sm-rel-ana-warn-item">• ${mdInline(w, item.taskId, { plain: true })}</div>`).join('')}
      </div>` : '';
    const origins = Array.isArray(item.origins) ? item.origins : [];
    const originsHTML = origins.length ? `
      <div class="sm-rel-ana-sec">
        <div class="sm-rel-ana-sec-hd">关联原始待办（${origins.length} 项）</div>
        <div class="sm-rel-ctx-origins">
          ${origins.map(o => {
            const extBadge = (!relIsOpaqueId(o.externalId) && !(o.sourceLabel || '').includes(o.externalId)) ? `<span class="sm-rel-pill is-accent">${esc(o.externalId)}</span>` : '';
            return `
            <div class="sm-rel-ctx-origin-row">
              <span class="sm-rel-ctx-origin-dot${o.done ? ' is-done' : ''}"></span>
              ${o.sourceLabel ? `<span class="sm-rel-pill is-muted">${esc(o.sourceLabel)}</span>` : ''}
              ${extBadge}
              <span class="sm-rel-ctx-origin-title">${esc(o.title)}</span>
              ${safeHttpUrl(o.sourceUrl) ? `<a href="javascript:void(0)" class="sm-rel-link" data-sm-rel-url="${esc(o.sourceUrl)}">打开原工单 ↗</a>` : ''}
            </div>`;
          }).join('')}
        </div>
      </div>` : '';

    const descHTML = item.description ? `
      <div class="sm-rel-ana-sec">
        <div class="sm-rel-ana-sec-hd">原始需求背景</div>
        <div class="sm-rel-ctx-md md-prose">${renderMd ? renderMd(item.description, item.taskId) : esc(item.description)}</div>
      </div>` : '';

    const sumText = item.fullSummary || item.summary || '';
    const sumHTML = sumText ? `
      <div class="sm-rel-ana-sec">
        <div class="sm-rel-ana-sec-hd">完整交付与验收总结</div>
        <div class="sm-rel-ctx-md md-prose">${renderMd ? renderMd(sumText, item.taskId) : esc(sumText)}</div>
      </div>` : '';

    const ctxBody = $('#smRelCtxBody');
    ctxBody.innerHTML = (warnsHTML + originsHTML + descHTML + sumHTML) || `<div class="sm-rel-empty"><div class="sm-rel-empty-title">暂无更多上下文记录</div></div>`;
    C()?.hydrateInlineImages?.(ctxBody);
    openModal($('#smRelContextModal'));
  }

  function openReleaseManifestModal(taskId = '') {
    ensureReleaseModals();
    S.relEditTaskId = taskId || '';
    const data = relCurrentData();
    const allItems = [...(data.pending || []), ...(data.released || [])];
    const item = taskId ? allItems.find(x => x.taskId === taskId) : null;
    const rel = item?.release || {};

    $('#smRelManTitle').textContent = item ? '编辑生产发布清单' : '登记待发生产项';
    $('#smRelManName').value = item ? item.title : '';
    $('#smRelManName').readOnly = Boolean(item && !rel.manualEntry);
    $('#smRelManStage').value = rel.stage === 'released_prod' ? 'released_prod' : 'pending_prod';
    $('#smRelManBatch').value = rel.batch || '';
    const contribEl = $('#smRelManContributor');
    if (contribEl) contribEl.value = rel.contributor || '';
    const pasteBox = $('#smRelPasteBox');
    if (pasteBox) {
      pasteBox.style.display = item ? 'none' : '';
      pasteBox.open = false;
      const pIn = $('#smRelPasteInput');
      if (pIn) pIn.value = '';
      const fNameEl = $('#smRelPasteFileName');
      if (fNameEl) fNameEl.textContent = '';
      const hintEl = $('#smRelPasteEngineHint');
      if (hintEl) {
        const avail = relAvailableAIEngines();
        if (!avail.some(e => e.key === S.relAiEngine)) S.relAiEngine = 'auto';
        const eng = avail.find(e => e.key === S.relAiEngine) || avail[0];
        hintEl.textContent = `引擎：${eng?.shortLabel || '自动 AI'}${S.relForceAi ? ' · 强制 AI' : ''}`;
      }
    }
    $('#smRelManRepos').value = (rel.repos || []).map(r => {
      const cols = [r.name || '', r.branch || '', r.commit || '', r.mrUrl || ''];
      while (cols.length > 2 && !cols[cols.length - 1]) cols.pop();
      return cols.join(' | ');
    }).join('\n');
    $('#smRelManConfigs').value = (rel.configs || []).join('\n');
    $('#smRelManMigs').value = (rel.migrations || []).join('\n');
    $('#smRelManDeps').value = (rel.dependencies || []).join('\n');
    $('#smRelManVerify').value = (rel.verifyPoints || []).join('\n');
    $('#smRelManNotes').value = rel.notes || '';
    const cList = $('#smRelCustomList');
    if (cList) {
      const items = Array.isArray(rel.customChanges) ? rel.customChanges : [];
      cList.innerHTML = items.map(c => relCustomRowHTML(c.category, c.detail)).join('');
    }
    const reBtn = $('#smRelManReextractBtn');
    if (reBtn) reBtn.style.display = (item && !rel.manualEntry) ? '' : 'none';
    openModal($('#smRelManifestModal'));
  }

  function isSupportedReleaseDocName(name, mime = '') {
    const lower = String(name || '').trim().toLowerCase();
    if (/\.(md|markdown|txt|log|yml|yaml|json)$/.test(lower)) return true;
    const m = String(mime || '').trim().toLowerCase();
    return m.startsWith('text/') || m === 'application/json';
  }

  function pickReleaseDocFile(items, getName, getMime) {
    const arr = Array.from(items || []);
    const mdFirst = arr.find(it => /\.(md|markdown)$/i.test(String(getName(it) || '').trim()));
    if (mdFirst) return mdFirst;
    return arr.find(it => isSupportedReleaseDocName(getName(it), getMime ? getMime(it) : '')) || null;
  }

  function applyParsedReleaseDraft(res, fallbackFileName = '') {
    if (!$('#smRelManifestModal')?.classList.contains('open') || S.relEditTaskId) return false;
    const pasteBox = $('#smRelPasteBox');
    if (pasteBox) pasteBox.open = true;
    if (res?.sourceText && $('#smRelPasteInput')) $('#smRelPasteInput').value = res.sourceText;
    const shownName = String(res?.fileName || fallbackFileName || '').trim();
    const fNameEl = $('#smRelPasteFileName');
    if (fNameEl && shownName) fNameEl.textContent = shownName;
    if (res?.title && !$('#smRelManName')?.readOnly) $('#smRelManName').value = res.title;
    if (res?.contributor && $('#smRelManContributor')) $('#smRelManContributor').value = res.contributor;
    if (res?.batch) $('#smRelManBatch').value = res.batch;
    if (Array.isArray(res?.repos) && res.repos.length) {
      $('#smRelManRepos').value = res.repos.map(r => {
        const cols = [r.name || '', r.branch || '', r.commit || '', r.mrUrl || ''];
        while (cols.length > 2 && !cols[cols.length - 1]) cols.pop();
        return cols.join(' | ');
      }).join('\n');
    }
    if (Array.isArray(res?.configs) && res.configs.length) $('#smRelManConfigs').value = res.configs.join('\n');
    if (Array.isArray(res?.migrations) && res.migrations.length) $('#smRelManMigs').value = res.migrations.join('\n');
    if (Array.isArray(res?.dependencies) && res.dependencies.length) $('#smRelManDeps').value = res.dependencies.join('\n');
    if (Array.isArray(res?.verifyPoints) && res.verifyPoints.length) $('#smRelManVerify').value = res.verifyPoints.join('\n');
    if (res?.notes) $('#smRelManNotes').value = res.notes;
    if (Array.isArray(res?.customChanges) && res.customChanges.length) {
      const cList = $('#smRelCustomList');
      if (cList) cList.innerHTML = res.customChanges.map(c => relCustomRowHTML(c.category, c.detail)).join('');
    }
    return true;
  }

  async function runReleaseCollabParse(payload, triggerBtn = null, opts = {}) {
    const avail = relAvailableAIEngines();
    if (!avail.some(e => e.key === S.relAiEngine)) S.relAiEngine = 'auto';
    const engineKey = S.relAiEngine || 'auto';
    const forceAi = typeof opts.forceAi === 'boolean' ? opts.forceAi : Boolean(S.relForceAi);
    const btn = triggerBtn || $('#smRelPasteParseBtn');
    await runGuarded('relParseCollab', btn, async () => {
      try {
        const res = await callBackend('parseReleaseCollabText', {
          ...payload,
          aiEngine: engineKey,
          forceAi,
          strictEngine: engineKey !== 'auto',
        });
        if (!applyParsedReleaseDraft(res, payload?.fileName || '')) return;
        const srcTag = res?.fileName ? `「${res.fileName}」` : '';
        toast(`已识别${srcTag}内容并填充表单（${res?.engine || 'AI'}）`);
      } catch (err) {
        toast('解析失败：' + errMsg(err));
      }
    }, '解析中…');
  }

  async function handleReleaseManifestFiles(fileList) {
    if (!$('#smRelManifestModal')?.classList.contains('open') || S.relEditTaskId) return;
    const picked = pickReleaseDocFile(fileList, f => f?.name, f => f?.type);
    if (!picked) {
      toast('仅支持拖入 .md / .txt 等文本文件识别内容');
      return;
    }
    if (picked.size > 512 * 1024) {
      toast('文件超过 512KB，请精简后重试');
      return;
    }
    let text = '';
    try {
      text = await picked.text();
    } catch (err) {
      toast('读取文件失败：' + errMsg(err));
      return;
    }
    if (!String(text || '').trim()) {
      toast(`文件「${picked.name}」内容为空`);
      return;
    }
    const pasteBox = $('#smRelPasteBox');
    if (pasteBox) pasteBox.open = true;
    const pIn = $('#smRelPasteInput');
    if (pIn) pIn.value = text;
    const fNameEl = $('#smRelPasteFileName');
    if (fNameEl) fNameEl.textContent = picked.name || '';
    await runReleaseCollabParse({ text, fileName: picked.name || '' }, null, { forceAi: false });
  }

  async function handleReleaseManifestFilePaths(paths) {
    if (!$('#smRelManifestModal')?.classList.contains('open') || S.relEditTaskId) return;
    const pickedPath = pickReleaseDocFile(paths, p => String(p || '').split(/[\\/]/).pop());
    if (!pickedPath) {
      toast('仅支持拖入 .md / .txt 等文本文件识别内容');
      return;
    }
    const fileName = String(pickedPath).split(/[\\/]/).pop() || '';
    const pasteBox = $('#smRelPasteBox');
    if (pasteBox) pasteBox.open = true;
    const fNameEl = $('#smRelPasteFileName');
    if (fNameEl && fileName) fNameEl.textContent = fileName;
    await runReleaseCollabParse({ filePath: pickedPath, fileName }, null, { forceAi: false });
  }

  function relAllKnownVersions() {
    const data = relCurrentData();
    const set = new Set();
    [...(data.pending || []), ...(data.released || [])].forEach(it => {
      const b = String(it.release?.batch || '').trim();
      if (b) set.add(b);
    });
    (data.versionArchives || []).forEach(a => {
      const v = String(a.version || '').trim();
      if (v) set.add(v);
    });
    const list = [...set].sort((a, b) => b.localeCompare(a, undefined, { numeric: true, sensitivity: 'base' }));
    const today = new Date().toISOString().slice(0, 10);
    if (!set.has(today)) list.push(today);
    return list.slice(0, 10);
  }

  function relRenderVersionQuickChips(targetInputId) {
    const vers = relAllKnownVersions();
    return vers.map(v => `<button type="button" class="sm-rel-ver-chip" data-sm-rel-fill-ver="${esc(targetInputId)}|${esc(v)}">${esc(v)}</button>`).join('');
  }

  function relBuildAutoConclusion(items, versionLabel) {
    const list = Array.isArray(items) ? items : [];
    const repos = new Set();
    let cfgCnt = 0;
    let sqlCnt = 0;
    list.forEach(it => {
      const rel = it?.release || {};
      (rel.repos || []).forEach(r => { if (r.name) repos.add(r.name); });
      cfgCnt += (rel.configs || []).length;
      sqlCnt += (rel.migrations || []).length;
    });
    const lines = [];
    const verHead = versionLabel ? `**${versionLabel}** ` : '';
    const repoPart = repos.size ? `涉及工程：${[...repos].join('、')}` : '独立变更';
    const extraParts = [];
    if (cfgCnt > 0) extraParts.push(`配置变更 ${cfgCnt} 项`);
    if (sqlCnt > 0) extraParts.push(`SQL 迁移 ${sqlCnt} 项`);
    lines.push(`${verHead}生产发布完成（共 ${list.length} 项，${repoPart}${extraParts.length ? '，' + extraParts.join('、') : ''}），线上核心功能回归通过。`);
    if (list.length) {
      lines.push('');
      lines.push('发布清单：');
      list.slice(0, 30).forEach((it, idx) => {
        const ext = (it.origins || []).map(o => !relIsOpaqueId(o.externalId) ? o.externalId : '').find(Boolean);
        lines.push(`${idx + 1}. ${ext ? `[${ext}] ` : ''}${it.title || it.taskId}`);
      });
      if (list.length > 30) lines.push(`- …另有 ${list.length - 30} 项`);
    }
    return lines.join('\n');
  }

  function openReleaseMarkModal(ids) {
    ensureReleaseModals();
    const data = relCurrentData();
    const pendingMap = new Map((data.pending || []).map(it => [it.taskId, it]));
    const targetIds = (ids && ids.length)
      ? ids
      : relFilterItems(data.pending || []).filter(it => !it.release?.blocked).map(it => it.taskId);
    if (!targetIds.length) {
      toast('当前没有可标记已发生产的待发布项');
      return;
    }
    S.relMarkIds = targetIds;
    const titles = targetIds.map(id => pendingMap.get(id)?.title || id);
    const today = new Date().toISOString().slice(0, 10);
    $('#smRelMarkTitle').textContent = `标记 ${targetIds.length} 项已发布到生产`;
    $('#smRelMarkPreview').innerHTML = titles.slice(0, 12).map((t, i) => `<div>${i + 1}. ${esc(t)}</div>`).join('')
      + (titles.length > 12 ? `<div class="sm-muted">…另有 ${titles.length - 12} 项</div>` : '');
    const chipHost = $('#smRelMarkVerChips');
    if (chipHost) chipHost.innerHTML = relRenderVersionQuickChips('smRelMarkBatch');
    const existingBatch = targetIds.map(id => pendingMap.get(id)?.release?.batch).find(Boolean) || today;
    $('#smRelMarkBatch').value = existingBatch;
    $('#smRelMarkNotes').value = '';
    const archCb = $('#smRelMarkArchiveCb');
    if (archCb) archCb.checked = true;
    openModal($('#smRelMarkModal'));
  }

  function openReleaseBatchVersionModal(ids, defaultVer = '') {
    ensureReleaseModals();
    const data = relCurrentData();
    const isPendingTab = S.relTab !== 'released';
    const allItems = [...(data.pending || []), ...(data.released || [])];
    const itemMap = new Map(allItems.map(it => [it.taskId, it]));
    let targetIds = Array.isArray(ids) ? ids.filter(Boolean) : [];
    if (!targetIds.length) {
      const pool = isPendingTab
        ? relFilterItems(data.pending || [], true).filter(it => !it.release?.blocked)
        : relFilterItems(data.released || [], false);
      const selected = pool.filter(it => S.relSelected.has(it.taskId)).map(it => it.taskId);
      targetIds = selected.length ? selected : pool.map(it => it.taskId);
    }
    if (!targetIds.length) {
      toast('当前没有可修改版本的发布项');
      return;
    }
    S.relBatchVerIds = targetIds;
    $('#smRelBatchVerTitle').textContent = `批量修改版本（${targetIds.length} 项）`;
    const titles = targetIds.map(id => itemMap.get(id)?.title || id);
    $('#smRelBatchVerPreview').innerHTML = titles.slice(0, 10).map((t, i) => `<div>${i + 1}. ${esc(t)}</div>`).join('')
      + (titles.length > 10 ? `<div class="sm-muted">…另有 ${titles.length - 10} 项</div>` : '');
    const chipHost = $('#smRelBatchVerChips');
    if (chipHost) chipHost.innerHTML = relRenderVersionQuickChips('smRelBatchVerInput');
    const curVer = defaultVer || targetIds.map(id => itemMap.get(id)?.release?.batch).find(Boolean) || '';
    const inp = $('#smRelBatchVerInput');
    if (inp) {
      inp.value = curVer;
      setTimeout(() => { inp.focus(); inp.select(); }, 30);
    }
    openModal($('#smRelBatchVerModal'));
  }

  function openReleaseArchiveModal(version = '') {
    ensureReleaseModals();
    const ver = String(version || '').trim();
    const arch = ver ? relFindVersionArchive(ver) : null;
    S.relArchiveEditingVer = arch ? arch.version : '';
    $('#smRelArchTitle').textContent = arch ? `版本发布结论归档 · ${arch.version}` : '新建版本发布结论归档';
    const chipHost = $('#smRelArchVerChips');
    if (chipHost) chipHost.innerHTML = relRenderVersionQuickChips('smRelArchVersion');
    const verInp = $('#smRelArchVersion');
    if (verInp) {
      verInp.value = arch ? arch.version : ver;
      verInp.readOnly = Boolean(arch);
    }
    const ta = $('#smRelArchConclusion');
    if (ta) ta.value = arch ? (arch.conclusion || '') : '';
    const delBtn = $('#smRelArchDeleteBtn');
    if (delBtn) delBtn.style.display = arch ? '' : 'none';
    const wrap = $('#smRelArchTasksWrap');
    if (wrap) {
      const titles = arch?.taskTitles || [];
      if (titles.length) {
        wrap.style.display = '';
        wrap.innerHTML = `<div style="font-weight:600;margin-bottom:4px;color:var(--text-2)">已归档发布项（${titles.length} 项）</div>`
          + titles.slice(0, 15).map((t, i) => `<div>${i + 1}. ${esc(t)}</div>`).join('')
          + (titles.length > 15 ? `<div class="sm-muted">…另有 ${titles.length - 15} 项</div>` : '');
      } else {
        wrap.style.display = 'none';
        wrap.innerHTML = '';
      }
    }
    openModal($('#smRelArchiveModal'));
    setTimeout(() => { (ver ? ta : verInp)?.focus(); }, 30);
  }

  function renderReleaseAnalysisModalContent() {
    const ana = S.relAnalysis;
    const body = $('#smRelAnaBody');
    if (!body) return;
    if (!ana) {
      body.innerHTML = `<div class="sm-rel-loading">正在扫描各仓库最新 Git 状态、检测跨任务覆盖并合成最终发版方案…</div>`;
      return;
    }
    const tab = S.relAnalysisTab === 'ann' ? 'ann' : 'tech';
    const isAI = !ana.fallback && Boolean(ana.engine) && ana.engine !== 'deterministic' && ana.engine !== '本地确定性归并引擎';
    $('#smRelAnaTitle').textContent = `${isAI ? 'AI 统一发版分析' : '规则统一发版分析'} · ${ana.scopeLabel || `${ana.selectedTaskIds?.length || 0} 项`}`;
    $('#smRelAnaSub').textContent = `${isAI ? `引擎：${ana.engine}` : '本地确定性归并'} · ${relFormatTime(ana.generatedAt)}`;
    const fallbackErrHTML = ana.fallback && ana.errorDetail
      ? `<div class="sm-rel-drift-box is-warn" style="margin-bottom:8px">⚠ AI 研判已降级为本地确定性归并：${esc(ana.errorDetail)}</div>`
      : '';

    const warnHTML = (ana.warnings || []).length ? `
      <div class="sm-rel-ana-warns">
        <div class="sm-rel-ana-sec-hd">重点风险与冲突提醒</div>
        ${ana.warnings.map(w => `<div class="sm-rel-ana-warn-item">• ${mdInline(w, '', { plain: true })}</div>`).join('')}
      </div>` : '';

    const cfgHTML = (ana.configDecisions || []).length ? `
      <div class="sm-rel-ana-sec">
        <div class="sm-rel-ana-sec-hd">最终生效配置清单</div>
        <div class="sm-rel-ana-list">${ana.configDecisions.map(c => `<div class="sm-rel-ana-chip">${relRenderInlineMd(c)}</div>`).join('')}</div>
      </div>` : '';

    const repoPlans = ana.repoPlans || [];
    const repoHTML = repoPlans.length ? `
      <div class="sm-rel-ana-sec">
        <div class="sm-rel-ana-sec-hd">仓库发布现状（${repoPlans.length} 个工程）</div>
        <div class="sm-rel-ana-repo-grid">
          ${repoPlans.map(r => `
            <div class="sm-rel-ana-repo-card">
              <div class="sm-rel-ana-repo-hd">
                <strong>${esc(r.repo || '工程')}</strong>
                ${r.branch ? `<code>${esc(r.branch)}</code>` : ''}
                ${r.latestCommit ? `<span class="sm-rel-sha">${esc(r.latestCommit)}</span>` : ''}
              </div>
              <div class="sm-rel-ana-repo-meta">
                <span>涉及 ${(r.taskTitles || []).length} 个任务</span>
                ${r.staleCommits > 0 ? `<span class="sm-rel-inline-warn">+${r.staleCommits} 后续提交</span>` : ''}
                ${(r.customChanges || []).length ? `<span>· ${r.customChanges.length} 项扩展变更</span>` : ''}
              </div>
              ${(r.couplingRisks || []).length ? `<div class="sm-rel-ana-repo-note">${mdInline(r.couplingRisks.join('；'), '', { plain: true })}</div>` : ''}
            </div>`).join('')}
        </div>
      </div>` : '';

    const migs = ana.migrationOrder || [];
    const migHTML = migs.length ? `
      <div class="sm-rel-ana-sec">
        <div class="sm-rel-ana-sec-hd">建议执行顺序（SQL / 脚本 / 中间件）</div>
        <ol class="sm-rel-ana-ol">${migs.map(m => `<li>${relRenderInlineMd(String(m || '').replace(/^\s*\d+\s*[.、)）]\s*/, ''))}</li>`).join('')}</ol>
      </div>` : '';

    const verHTML = (ana.verifyChecklist || []).length ? `
      <div class="sm-rel-ana-sec">
        <div class="sm-rel-ana-sec-hd">线上回归检查单</div>
        <ul class="sm-rel-ana-ul">${ana.verifyChecklist.map(v => `<li>${relRenderInlineMd(v)}</li>`).join('')}</ul>
      </div>` : '';

    const activeMd = tab === 'ann' ? (ana.announcementMarkdown || '') : (ana.techMarkdown || '');
    const renderMd = C()?.renderMarkdown;
    body.innerHTML = `
      ${fallbackErrHTML}
      ${ana.summary ? `<div class="sm-rel-ana-summary">${mdInline(ana.summary, '', { plain: true })}</div>` : ''}
      ${warnHTML}
      ${repoHTML}
      ${cfgHTML}
      ${migHTML}
      ${verHTML}
      <div class="sm-rel-ana-sec">
        <div class="sm-rel-ana-md-bar">
          <div class="sm-rel-tabs">
            <button type="button" class="sm-rel-tab${tab === 'tech' ? ' active' : ''}" data-sm-rel-ana-tab="tech">技术发版单</button>
            <button type="button" class="sm-rel-tab${tab === 'ann' ? ' active' : ''}" data-sm-rel-ana-tab="ann">群发通告</button>
          </div>
          <button type="button" class="btn sm-mini-btn" data-sm-rel-ana-download="1" title="导出当前 Markdown 文件">导出 .md</button>
        </div>
        <div class="sm-rel-ana-md md-prose">${renderMd ? renderMd(activeMd) : esc(activeMd)}</div>
      </div>`;
    C()?.hydrateInlineImages?.(body);
    const anaHostWrap = $('#smRelAnaHostWrap');
    if (anaHostWrap) {
      const hostHtml = renderRelHostPickerHTML('smRelAnaHostSel', true);
      if (hostHtml) {
        anaHostWrap.style.display = 'inline-flex';
        anaHostWrap.innerHTML = hostHtml;
      } else {
        anaHostWrap.style.display = 'none';
        anaHostWrap.innerHTML = '';
      }
    }
  }

  function relCurrentScopeTaskIds() {
    const data = relCurrentData();
    const visibleReadyIds = relFilterItems(data.pending || []).filter(it => !it.release?.blocked).map(it => it.taskId);
    const chosen = visibleReadyIds.filter(id => S.relSelected.has(id));
    if (chosen.length) return chosen;
    const hasFilter = (S.relBatch && S.relBatch !== 'all') || (S.relFilter && S.relFilter !== 'all') || Boolean(String(S.relSearch || '').trim());
    if (hasFilter) {
      return visibleReadyIds.length ? visibleReadyIds : null; // null signals empty filtered scope (never silently widen to all batches!)
    }
    return [];
  }

  async function runReleaseAnalysis(useAI, btn) {
    const scopeIds = relCurrentScopeTaskIds();
    if (scopeIds === null) {
      toast('当前筛选条件下没有就绪待发布项，请调整筛选或解除阻塞后重试', 'warn');
      return;
    }
    ensureReleaseModals();
    S.relAnalysis = null;
    S.relAnalysisTab = 'tech';
    openModal($('#smRelAnalysisModal'));
    renderReleaseAnalysisModalContent();
    await runGuarded('relAnalyze', btn, async () => {
      try {
        const res = await callBackend('analyzeReleasePlan', {
          taskIds: scopeIds,
          useAI: Boolean(useAI),
        });
        S.relAnalysis = res;
        renderReleaseAnalysisModalContent();
      } catch (err) {
        const body = $('#smRelAnaBody');
        if (body) body.innerHTML = `<div class="sm-rel-ana-warns">分析失败：${esc(errMsg(err))}</div>`;
      }
    }, useAI ? 'AI 分析中…' : '生成中…');
  }

  function relFindLatestVerifyForScope(scopeIds) {
    const data = relCurrentData();
    const pipes = Array.isArray(data.pipelines) ? data.pipelines : [];
    const scopeSet = new Set(Array.isArray(scopeIds) ? scopeIds : []);
    const candidates = pipes.filter(p => p.deployMode === 'verify' && p.verifyStatus !== 'promoted');
    const score = p => {
      let s = 0;
      if (p.verifyStatus === 'passed') s += 300;
      else if (p.verifyStatus === 'review') s += 200;
      else if (p.verifyStatus === 'issues') s += 100;
      if (scopeSet.size > 0 && Array.isArray(p.sourceTaskIds)) {
        const hit = p.sourceTaskIds.filter(id => scopeSet.has(id)).length;
        if (hit === 0) return -1;
        s += Math.min(80, hit);
      }
      return s;
    };
    let best = null;
    let bestScore = -1;
    for (const p of candidates) {
      const sc = score(p);
      if (sc > bestScore) {
        bestScore = sc;
        best = p;
      }
    }
    return best;
  }

  function relRenderPipeStepper(activeStep, roundNum, hasVerify = true) {
    const steps = [
      { idx: 1, label: roundNum > 1 ? `核对 #${roundNum}` : (hasVerify ? '核对' : '未前置核对'), skipped: !hasVerify && activeStep > 1 },
      { idx: 2, label: '同步清单' },
      { idx: 3, label: '发布生产' },
      { idx: 4, label: '标记已发' },
    ];
    return `<div class="sm-rel-pipe-steps">${steps.map((st, i) => {
      const cls = st.skipped ? 'is-skipped' : (st.idx < activeStep ? 'is-done' : (st.idx === activeStep ? 'is-active' : ''));
      return `${i > 0 ? '<span class="sm-rel-pipe-arrow">›</span>' : ''}<span class="sm-rel-pipe-step ${cls}"><i class="sm-rel-pipe-dot"></i>${esc(st.label)}</span>`;
    }).join('')}</div>`;
  }

  function relFormatDuration(sec) {
    const s = Math.max(0, Math.round(Number(sec || 0)));
    if (s < 60) return `${s}秒`;
    const m = Math.floor(s / 60);
    const r = s % 60;
    if (m < 60) return r > 0 ? `${m}分${r}秒` : `${m}分`;
    const h = Math.floor(m / 60);
    const rm = m % 60;
    return rm > 0 ? `${h}小时${rm}分` : `${h}小时`;
  }

  function relComputeClientETA(steps, taskStatus = '') {
    const list = Array.isArray(steps) ? steps : [];
    const nowMs = Date.now();
    const isLiveRunning = !taskStatus || taskStatus === 'running';
    let completed = 0;
    let estTotalSec = 0;
    let estRemainingSec = 0;
    let overdueStep = null;
    let waitingGateStep = null;
    let failedStep = null;
    let anyHistory = false;

    for (const st of list) {
      const est = Number(st.estDurationSec || 90);
      estTotalSec += est;
      if (st.estFromHistory) anyHistory = true;
      if (st.status === 'done' || st.status === 'skipped') {
        completed++;
      } else if (st.status === 'waiting_gate') {
        if (!waitingGateStep) waitingGateStep = st;
        estRemainingSec += est;
      } else if (st.status === 'failed') {
        if (!failedStep) failedStep = st;
        estRemainingSec += est;
      } else if (st.status === 'running') {
        let rem = est;
        if (isLiveRunning && st.startedAt) {
          const startedMs = Date.parse(st.startedAt);
          if (Number.isFinite(startedMs)) {
            const elapsed = Math.max(0, Math.floor((nowMs - startedMs) / 1000));
            rem = Math.max(15, est - elapsed);
            const thresh = Math.max(90, Math.round(est * 1.5));
            if (elapsed > thresh && !overdueStep) overdueStep = { ...st, elapsedSec: elapsed };
          }
        }
        estRemainingSec += rem;
      } else {
        estRemainingSec += est;
      }
    }
    return {
      completed,
      total: list.length,
      estTotalSec,
      estRemainingSec,
      overdueStep,
      waitingGateStep,
      failedStep,
      anyHistory,
    };
  }

  function ensureRelEtaTicker() {
    if (S.relEtaTimer) return;
    S.relEtaTimer = setInterval(() => {
      if (document.hidden || document.documentElement.dataset.winHidden === 'true') return;
      const etaEls = document.querySelectorAll('[data-sm-rel-eta-task]');
      const stepEls = document.querySelectorAll('[data-sm-rel-step-timer]');
      if (!etaEls.length && !stepEls.length) {
        clearInterval(S.relEtaTimer);
        S.relEtaTimer = 0;
        return;
      }
      const nowMs = Date.now();
      etaEls.forEach(el => {
        const tid = el.dataset.smRelEtaTask;
        const t = getTaskById(tid);
        const steps = t?.release?.pipelineSteps;
        if (!Array.isArray(steps) || !steps.length) return;
        const st = t?.st || '';
        const eta = relComputeClientETA(steps, st);
        if (st === 'done' || eta.completed >= eta.total) {
          el.textContent = st === 'review' ? '已执行完 · 待验收' : '已完成';
          el.classList.remove('is-warn');
        } else if (eta.waitingGateStep) {
          el.textContent = `⏸ 待放行`;
          el.classList.add('is-warn');
        } else if (st === 'failed' || eta.failedStep) {
          el.textContent = '执行异常';
          el.classList.add('is-warn');
        } else if (st === 'review') {
          el.textContent = '待验收';
          el.classList.remove('is-warn');
        } else if (st === 'running' && eta.overdueStep) {
          el.textContent = `⚠ 耗时偏长 ${relFormatDuration(eta.overdueStep.elapsedSec)}`;
          el.classList.add('is-warn');
        } else {
          el.textContent = `约 ${relFormatDuration(eta.estRemainingSec)}`;
          el.classList.remove('is-warn');
        }
      });
      stepEls.forEach(el => {
        const tid = el.dataset.smRelStepTask || '';
        const t = tid ? getTaskById(tid) : null;
        if (t && t.st !== 'running') return;
        const startedMs = Date.parse(el.dataset.smRelStepTimer || '');
        const est = Number(el.dataset.smRelStepEst || 90);
        if (!Number.isFinite(startedMs)) return;
        const elapsed = Math.max(0, Math.floor((nowMs - startedMs) / 1000));
        const over = elapsed > Math.max(90, Math.round(est * 1.5));
        el.textContent = over ? `耗时偏长 ${relFormatDuration(elapsed)}` : `${relFormatDuration(elapsed)} / ~${relFormatDuration(est)}`;
        el.classList.toggle('is-warn', over);
      });
    }, 1000);
  }

  function relRenderStepsVisualHTML(taskId, steps, compact = false, taskStatus = '') {
    const list = Array.isArray(steps) ? steps : [];
    if (!list.length) return '';
    ensureRelEtaTicker();
    const nowMs = Date.now();
    const isLiveRunning = !taskStatus || taskStatus === 'running';
    const statusIcon = st => {
      if (st.status === 'done') return '✓';
      if (st.status === 'running') return '●';
      if (st.status === 'waiting_gate') return '⏸';
      if (st.status === 'failed') return '✕';
      if (st.status === 'skipped') return '↷';
      return '○';
    };
    return `<div class="sm-rel-step-grid${compact ? ' is-compact' : ''}">
      ${list.map(st => {
        const est = Number(st.estDurationSec || 90);
        let timeHtml = '';
        if (st.status === 'done' && st.actualSec > 0) {
          timeHtml = `<span class="sm-rel-step-time">${esc(relFormatDuration(st.actualSec))}</span>`;
        } else if (st.status === 'running' && isLiveRunning && st.startedAt) {
          const startedMs = Date.parse(st.startedAt);
          const elapsed = Number.isFinite(startedMs) ? Math.max(0, Math.floor((nowMs - startedMs) / 1000)) : 0;
          const over = elapsed > Math.max(90, Math.round(est * 1.5));
          timeHtml = `<span class="sm-rel-step-time${over ? ' is-warn' : ''}" data-sm-rel-step-task="${esc(taskId)}" data-sm-rel-step-timer="${esc(st.startedAt)}" data-sm-rel-step-est="${est}">${over ? `耗时偏长 ${esc(relFormatDuration(elapsed))}` : `${esc(relFormatDuration(elapsed))} / ~${esc(relFormatDuration(est))}`}</span>`;
        } else if (st.status === 'pending' || st.status === 'waiting_gate' || st.status === 'running') {
          timeHtml = `<span class="sm-rel-step-time">~${esc(relFormatDuration(est))}</span>`;
        }
        let inlineAct = '';
        if (st.status === 'waiting_gate') {
          inlineAct = `<button type="button" class="btn sm-btn-xs primary is-cta-ok" data-sm-rel-approve-gate="${esc(taskId)}|${esc(st.id)}">放行</button>`;
        } else if (st.status === 'failed') {
          inlineAct = `<button type="button" class="btn sm-btn-xs primary" data-sm-rel-resume-deploy="${esc(taskId)}|${esc(st.id)}">从此步续发</button>`;
        } else if (!compact && st.status !== 'done' && st.status !== 'skipped') {
          inlineAct = `<button type="button" class="sm-rel-step-done-btn" data-sm-rel-step-done="${esc(taskId)}|${esc(st.id)}" title="手动标记该步骤已完成">✓</button>`;
        }
        return `
          <div class="sm-rel-step-card is-${esc(st.status || 'pending')}" data-sm-rel-step-id="${esc(st.id)}" title="${esc(st.message || st.detail || st.title)}">
            <span class="sm-rel-step-ico">${statusIcon(st)}</span>
            <div class="sm-rel-step-main">
              <div class="sm-rel-step-title">${esc(st.title)}${st.commit ? `<code>${esc(st.commit)}</code>` : ''}</div>
              ${timeHtml || st.message ? `<div class="sm-rel-step-sub">${timeHtml}${st.message ? `<span class="sm-rel-step-msg">${esc(st.message)}</span>` : ''}</div>` : ''}
            </div>
            ${inlineAct}
          </div>`;
      }).join('')}
    </div>`;
  }

  function relRenderCompactProgressTriggerHTML(taskId, steps, taskStatus) {
    const list = Array.isArray(steps) ? steps : [];
    if (!list.length) return '';
    ensureRelEtaTicker();
    const eta = relComputeClientETA(list, taskStatus);
    const pct = eta.total > 0 ? Math.min(100, Math.round((eta.completed / eta.total) * 100)) : 0;
    const activeStep = eta.waitingGateStep || eta.failedStep || list.find(s => s.status === 'running') || list.find(s => s.status === 'pending') || null;
    const isAllDone = taskStatus === 'done' || eta.completed >= eta.total;
    const isReview = taskStatus === 'review';
    const isFailed = taskStatus === 'failed' || Boolean(eta.failedStep);
    const toneCls = isFailed ? ' is-danger' : ((eta.waitingGateStep || (taskStatus === 'running' && eta.overdueStep)) ? ' is-warn' : (isAllDone ? ' is-ok' : ''));
    let etaText = `约 ${relFormatDuration(eta.estRemainingSec)}`;
    if (taskStatus === 'done') etaText = '已完成';
    else if (eta.waitingGateStep) etaText = '⏸ 待放行';
    else if (isFailed) etaText = '执行异常';
    else if (isAllDone) etaText = isReview ? '已执行完 · 待验收' : '已完成';
    else if (isReview) etaText = '待验收';
    else if (taskStatus === 'running' && eta.overdueStep) etaText = `⚠ 耗时偏长 ${relFormatDuration(eta.overdueStep.elapsedSec)}`;
    const tip = eta.anyHistory ? '点击展开步骤进度（基于历史中位数估算）' : '点击展开步骤进度（基于默认基线估算，随发布自动校准）';
    return `
      <button type="button" class="sm-rel-prog-pill${toneCls}" data-sm-rel-pipe-pop="steps|${esc(taskId)}" title="${esc(tip)}">
        <span class="sm-rel-prog-track"><i class="sm-rel-prog-fill" style="width:${pct}%"></i></span>
        <span class="sm-rel-prog-cnt">${eta.completed}/${eta.total} 步</span>
        ${activeStep && !isAllDone && !isReview ? `<span class="sm-rel-prog-cur">${esc(activeStep.title)}</span>` : ''}
        <span class="sm-rel-prog-eta" data-sm-rel-eta-task="${esc(taskId)}">${esc(etaText)}</span>
        <span class="sm-rel-prog-caret">▾</span>
      </button>`;
  }

  function relRenderCompactVcheckTriggerHTML(taskId, checks) {
    const list = Array.isArray(checks) ? checks : [];
    if (!list.length) return '';
    const doneCnt = list.filter(c => c.checked).length;
    const failCnt = list.filter(c => c.status === 'failed').length;
    const allDone = doneCnt >= list.length;
    const cls = failCnt > 0 ? ' is-danger' : (allDone ? ' is-ok' : '');
    const lbl = failCnt > 0 ? `回归 ${doneCnt}/${list.length} · ${failCnt} 异常` : `回归 ${doneCnt}/${list.length}${allDone ? ' ✓' : ''}`;
    return `
      <button type="button" class="sm-rel-vcheck-pill${cls}" data-sm-rel-pipe-pop="checks|${esc(taskId)}" title="点击展开线上回归验收清单">
        <span>${esc(lbl)}</span><span class="sm-rel-prog-caret">▾</span>
      </button>`;
  }

  function closeReleasePipePopover() {
    const pop = $('#smRelPipePopover');
    if (pop) pop.remove();
    S.relPipePopTaskId = '';
    if (S.relPipePopCleanup) {
      try { S.relPipePopCleanup(); } catch {}
      S.relPipePopCleanup = null;
    }
  }

  function buildReleasePipePopoverInnerHTML(t, tab) {
    const steps = Array.isArray(t?.release?.pipelineSteps) ? t.release.pipelineSteps : [];
    const checks = Array.isArray(t?.release?.verifyChecklist) ? t.release.verifyChecklist : [];
    const eta = relComputeClientETA(steps, t?.st || '');
    const doneChecks = checks.filter(c => c.checked).length;
    const failChecks = checks.filter(c => c.status === 'failed').length;
    const autoChecks = checks.filter(c => c.category !== 'manual_write');
    const autoDone = autoChecks.filter(c => c.checked).length;
    const autoLeft = autoChecks.length - autoDone;
    const manualCnt = checks.length - autoChecks.length;
    const activeTab = (tab === 'checks' && checks.length > 0) ? 'checks' : (steps.length > 0 ? 'steps' : 'checks');
    S.relPipePopTab = activeTab;

    const tabsHTML = `
      <div class="sm-rel-pop-tabs">
        ${steps.length ? `<button type="button" class="sm-rel-pop-tab${activeTab === 'steps' ? ' active' : ''}" data-sm-rel-pop-tab="steps">发布步骤 <span>${eta.completed}/${eta.total}</span></button>` : ''}
        ${checks.length ? `<button type="button" class="sm-rel-pop-tab${activeTab === 'checks' ? ' active' : ''}" data-sm-rel-pop-tab="checks">回归清单 <span>${doneChecks}/${checks.length}${failChecks ? ` · ${failChecks} 异常` : ''}</span></button>` : ''}
      </div>`;

    let bodyHTML = '';
    if (activeTab === 'checks') {
      const fMode = (S.relVcheckFilter === 'failed' && failChecks === 0) ? 'all' : (S.relVcheckFilter || 'all');
      S.relVcheckFilter = fMode;
      const filtered = checks.filter(c => {
        if (fMode === 'pending') return !c.checked;
        if (fMode === 'failed') return c.status === 'failed';
        return true;
      });
      const canAutoRun = autoLeft > 0;
      const barHTML = `
        <div class="sm-rel-vcheck-bar">
          <div class="sm-rel-vcheck-bar-l">
            <button type="button" class="sm-rel-vchk-fbtn${fMode === 'all' ? ' active' : ''}" data-sm-rel-vcheck-filter="all">全部 ${checks.length}</button>
            <button type="button" class="sm-rel-vchk-fbtn${fMode === 'pending' ? ' active' : ''}" data-sm-rel-vcheck-filter="pending">未测 ${checks.length - doneChecks}</button>
            ${failChecks > 0 ? `<button type="button" class="sm-rel-vchk-fbtn is-danger${fMode === 'failed' ? ' active' : ''}" data-sm-rel-vcheck-filter="failed">异常 ${failChecks}</button>` : ''}
            ${manualCnt > 0 ? `<span class="sm-rel-vchk-stat">只读 ${autoDone}/${autoChecks.length} · 人工 ${manualCnt}</span>` : ''}
          </div>
          <button type="button" class="btn sm-btn-xs primary" data-sm-rel-auto-regress="${esc(t.id)}" ${canAutoRun ? '' : 'disabled'} title="${canAutoRun ? '仅在生产执行只读验证并自动打勾，跳过写操作项' : '可自动验证的只读项已全部通过'}">${canAutoRun ? `⚡ 自动回归 (${autoLeft})` : '只读项已全过'}</button>
        </div>`;
      const itemsHTML = filtered.length
        ? filtered.map(c => {
            const isFailed = c.status === 'failed';
            const isManual = c.category === 'manual_write' || c.status === 'skipped_manual';
            const badge = isFailed
              ? '<span class="sm-rel-vchk-tag is-danger">异常</span>'
              : (c.checked
                  ? '<span class="sm-rel-vchk-tag is-ok">已过</span>'
                  : (isManual
                      ? '<span class="sm-rel-vchk-tag is-warn" title="涉及生产写入/删除/上传，需人工使用测试账号确认">需人工</span>'
                      : '<span class="sm-rel-vchk-tag is-auto">只读</span>'));
            return `
              <label class="sm-rel-vcheck-item${c.checked ? ' is-done' : ''}${isFailed ? ' is-failed' : ''}">
                <input type="checkbox" data-sm-rel-vcheck-task="${esc(t.id)}" data-sm-rel-vcheck-id="${esc(c.id)}" ${c.checked ? 'checked' : ''} />
                <div class="sm-rel-vcheck-main">
                  <div class="sm-rel-vcheck-row">
                    <span class="sm-rel-vcheck-txt">${esc(c.text)}</span>
                    ${badge}
                  </div>
                  ${c.evidence ? `<div class="sm-rel-vcheck-ev${isFailed ? ' is-danger' : ''}">${esc(c.evidence)}</div>` : ''}
                </div>
              </label>`;
          }).join('')
        : '<div class="sm-muted" style="padding:14px 4px;text-align:center">当前筛选下无回归条目</div>';
      bodyHTML = `${barHTML}<div class="sm-rel-vcheck-list is-pop">${itemsHTML}</div>`;
    } else {
      bodyHTML = relRenderStepsVisualHTML(t.id, steps, false, t?.st || '');
    }

    return `
      <div class="sm-rel-pop-hd">
        ${tabsHTML}
        <button type="button" class="sm-rel-icon-btn" data-sm-rel-close-pipe-pop="1" title="关闭" aria-label="关闭">${SM_ICONS.close}</button>
      </div>
      <div class="sm-rel-pop-body">${bodyHTML}</div>`;
  }

  function refreshReleasePipePopoverIfOpen() {
    const pop = $('#smRelPipePopover');
    if (!pop || !S.relPipePopTaskId) return;
    const t = getTasks().find(x => x.id === S.relPipePopTaskId);
    if (!t) { closeReleasePipePopover(); return; }
    const bodyEl = pop.querySelector('.sm-rel-pop-body');
    const prevScroll = bodyEl ? bodyEl.scrollTop : 0;
    pop.innerHTML = buildReleasePipePopoverInnerHTML(t, S.relPipePopTab || 'steps');
    const nextBody = pop.querySelector('.sm-rel-pop-body');
    if (nextBody && prevScroll > 0) nextBody.scrollTop = prevScroll;
  }

  function openReleasePipePopover(taskId, tab, anchorBtn) {
    const prevSame = $('#smRelPipePopover') && S.relPipePopTaskId === taskId && S.relPipePopTab === tab;
    closeReleasePipePopover();
    closeReleaseFloatingMenus();
    if (prevSame || !anchorBtn) return;
    const t = getTasks().find(x => x.id === taskId);
    if (!t) return;

    S.relPipePopTaskId = taskId;
    S.relPipePopTab = tab || 'steps';
    S.relVcheckFilter = 'all';
    const pop = document.createElement('div');
    pop.id = 'smRelPipePopover';
    pop.className = 'sm-rel-pipe-pop';
    pop.innerHTML = buildReleasePipePopoverInnerHTML(t, S.relPipePopTab);
    document.body.appendChild(pop);

    const rect = anchorBtn.getBoundingClientRect();
    const pw = Math.min(580, window.innerWidth - 24);
    pop.style.width = `${pw}px`;
    const left = Math.min(window.innerWidth - pw - 12, Math.max(12, rect.left));
    let top = rect.bottom + 6;
    const estH = Math.min(460, window.innerHeight * 0.65);
    if (top + estH > window.innerHeight - 12 && rect.top - estH - 6 >= 12) {
      top = rect.top - estH - 6;
    }
    pop.style.left = `${Math.round(left)}px`;
    pop.style.top = `${Math.round(top)}px`;

    const onDown = ev => {
      if (pop.contains(ev.target) || anchorBtn.contains(ev.target)) return;
      if (ev.target?.closest?.('[data-sm-rel-pipe-pop]')) return;
      closeReleasePipePopover();
    };
    const onKey = ev => {
      if (ev.isComposing || ev.keyCode === 229) return;
      if (ev.key === 'Escape') {
        ev.preventDefault();
        ev.stopPropagation();
        closeReleasePipePopover();
      }
    };
    const onResize = () => closeReleasePipePopover();
    let disposed = false;
    const attachTimer = setTimeout(() => {
      if (disposed) return;
      document.addEventListener('mousedown', onDown, true);
      document.addEventListener('keydown', onKey, true);
      window.addEventListener('resize', onResize, { passive: true });
    }, 0);
    S.relPipePopCleanup = () => {
      disposed = true;
      clearTimeout(attachTimer);
      document.removeEventListener('mousedown', onDown, true);
      document.removeEventListener('keydown', onKey, true);
      window.removeEventListener('resize', onResize);
    };
  }

  function relRenderPipelineStripHTML(pipelines) {
    const list = Array.isArray(pipelines) ? pipelines : [];
    if (!list.length) return '';
    const pickedIdx = Number.isInteger(S.relPipeActiveIdx) && S.relPipeActiveIdx >= 0 && S.relPipeActiveIdx < list.length
      ? S.relPipeActiveIdx
      : -1;
    const primary = (pickedIdx >= 0 ? list[pickedIdx] : null)
      || list.find(p => (p.deployMode === 'deploy' || p.deployMode === 'rollback') && p.taskStatus !== 'done')
      || list.find(p => p.deployMode === 'verify' && p.verifyStatus !== 'promoted')
      || list[0];
    if (!primary) return '';
    const activePipeIdx = Math.max(0, list.indexOf(primary));

    const isVerify = primary.deployMode === 'verify';
    const isRollback = primary.deployMode === 'rollback';
    const round = Math.max(1, Number(primary.verifyRound || 1));
    const steps = Array.isArray(primary.pipelineSteps) ? primary.pipelineSteps : [];
    const checks = Array.isArray(primary.verifyChecklist) ? primary.verifyChecklist : [];
    const eta = relComputeClientETA(steps, primary.taskStatus);

    let activeStep = 1;
    let badgeTone = 'is-accent';
    let badgeText = '核对中';
    if (isVerify) {
      if (primary.verifyStatus === 'promoted') { activeStep = 3; badgeTone = 'is-ok'; badgeText = '已推进发布'; }
      else if (primary.verifyStatus === 'passed') { activeStep = 2; badgeTone = 'is-ok'; badgeText = '核对通过'; }
      else if (primary.verifyStatus === 'issues') { activeStep = 1; badgeTone = 'is-warn'; badgeText = '待修复再核'; }
      else if (primary.verifyStatus === 'review') { activeStep = 2; badgeTone = 'is-warn'; badgeText = '核对待确认'; }
      else { activeStep = 1; badgeTone = 'is-accent'; badgeText = primary.taskStatus === 'inbox' ? '待派发核对' : '核对中'; }
    } else if (isRollback) {
      activeStep = 3;
      badgeTone = primary.taskStatus === 'done' ? 'is-ok' : 'is-danger';
      badgeText = primary.taskStatus === 'done' ? '回滚完成' : '生产回滚中';
    } else {
      activeStep = primary.taskStatus === 'done' ? 4 : 3;
      badgeTone = primary.taskStatus === 'failed' || eta.failedStep ? 'is-danger' : (primary.taskStatus === 'review' ? 'is-warn' : (primary.taskStatus === 'done' ? 'is-ok' : 'is-accent'));
      badgeText = primary.taskStatus === 'failed' || eta.failedStep ? '发布异常' : (primary.taskStatus === 'review' ? '发布待验收' : (primary.taskStatus === 'done' ? '发布已完成' : (primary.taskStatus === 'inbox' ? '待派发发布' : '发布执行中')));
    }

    const acts = [];
    if (isVerify) {
      if (primary.deployTaskId) {
        acts.push(`<button type="button" class="btn sm-btn-xs primary" data-sm-jump-task="${esc(primary.deployTaskId)}">查看发布任务</button>`);
      } else if (primary.verifyStatus === 'review' || primary.verifyStatus === 'passed' || primary.verifyStatus === 'issues') {
        acts.push(`<button type="button" class="btn sm-btn-xs" data-sm-jump-task="${esc(primary.taskId)}">查看核对</button>`);
        acts.push(`<button type="button" class="btn sm-btn-xs" data-sm-rel-reverify="${esc(primary.taskId)}">再核一轮</button>`);
        acts.push(`<button type="button" class="btn sm-btn-xs primary is-cta-ok" data-sm-rel-open-promote="${esc(primary.taskId)}">${primary.verifyStatus === 'passed' ? '按核对结果发布' : '核对无误 · 推进发布'}</button>`);
      } else {
        acts.push(`<button type="button" class="btn sm-btn-xs primary" data-sm-jump-task="${esc(primary.taskId)}">查看核对任务</button>`);
      }
    } else {
      if (eta.waitingGateStep) {
        acts.push(`<button type="button" class="btn sm-btn-xs primary is-cta-ok" data-sm-rel-approve-gate="${esc(primary.taskId)}|${esc(eta.waitingGateStep.id)}">放行卡点</button>`);
      }
      if (!isRollback && (primary.taskStatus === 'failed' || eta.failedStep)) {
        acts.push(`<button type="button" class="btn sm-btn-xs primary" data-sm-rel-resume-deploy="${esc(primary.taskId)}|${esc(eta.failedStep?.id || '')}">断点续发</button>`);
      }
      if (!isRollback && (primary.rollbackPlan?.length || primary.totalSourceCount > 0)) {
        acts.push(`<button type="button" class="sm-rel-text-btn is-danger" data-sm-rel-open-rollback="${esc(primary.taskId)}">回滚预案</button>`);
      }
      if (primary.verifyTaskId) {
        acts.push(`<button type="button" class="sm-rel-text-btn" data-sm-jump-task="${esc(primary.verifyTaskId)}">核对 #${Math.max(1, Number(primary.verifyRound || 1))}</button>`);
      }
      acts.push(`<button type="button" class="btn sm-btn-xs primary" data-sm-jump-task="${esc(primary.taskId)}">${isRollback ? '查看回滚' : '查看发布任务'}</button>`);
    }

    const scopeTxt = `${primary.pendingSourceCount || primary.totalSourceCount || 0} 项${primary.batch ? ` · ${primary.batch}` : ''}`;
    const progPill = !isVerify ? relRenderCompactProgressTriggerHTML(primary.taskId, steps, primary.taskStatus) : '';
    const vchkPill = (!isVerify && !isRollback) ? relRenderCompactVcheckTriggerHTML(primary.taskId, checks) : '';
    const pipeSwitcherHtml = list.length > 1
      ? `<button type="button" class="sm-rel-pill is-muted" data-sm-rel-pipe-next="${(activePipeIdx + 1) % list.length}" title="切换查看其他并发发版/核对流水线">流水线 ${activePipeIdx + 1}/${list.length} ▾</button>`
      : '';
    return `
      <div class="sm-rel-pipe-strip" data-sm-rel-pipe-task="${esc(primary.taskId)}">
        <div class="sm-rel-pipe-row">
          <div class="sm-rel-pipe-l">
            ${pipeSwitcherHtml}
            ${relRenderPipeStepper(activeStep, round, isVerify || Boolean(primary.verifyTaskId))}
            <span class="sm-rel-pill ${badgeTone}">${esc(badgeText)}</span>
            ${window.StarHelmSync?.renderRemoteHostBadge?.(getTaskById(primary.taskId) || primary, C()?.ui?.snap, { compact: true }) || ''}
            <span class="sm-rel-pipe-meta">${esc(scopeTxt)}</span>
          </div>
          <div class="sm-rel-pipe-r">${progPill}${vchkPill}${acts.join('')}</div>
        </div>
        ${isVerify && primary.summary ? `<div class="sm-rel-pipe-snip" title="${esc(primary.summary)}">${esc(primary.summary)}</div>` : ''}
      </div>`;
  }

  function renderReleasePipelineTaskBar(t) {
    const dm = String(t?.release?.deployMode || '').trim().toLowerCase();
    if (dm !== 'verify' && dm !== 'deploy' && dm !== 'rollback' && dm !== 'regression') return '';
    const allTasks = getTasks();
    const srcIds = Array.isArray(t.release?.sourceTaskIds) ? t.release.sourceTaskIds : [];
    const pendingCnt = srcIds.filter(id => allTasks.some(x => x.id === id && x.release?.stage === 'pending_prod')).length;
    const round = Math.max(1, Number(t.release?.verifyRound || 1));
    const isVerify = dm === 'verify';
    const isRollback = dm === 'rollback';
    const isRegression = dm === 'regression';
    const deployId = String(t.release?.deployTaskId || '').trim();
    const verifyId = String(t.release?.verifyTaskId || '').trim();
    const rollbackId = String(t.release?.rollbackTaskId || '').trim();
    const steps = Array.isArray(t.release?.pipelineSteps) ? t.release.pipelineSteps : [];
    const checks = Array.isArray(t.release?.verifyChecklist) ? t.release.verifyChecklist : [];
    const eta = relComputeClientETA(steps, t.st);

    let activeStep = 1;
    if (isVerify) {
      if (deployId || t.release?.verifyStatus === 'promoted') activeStep = 3;
      else if (t.release?.verifyStatus === 'passed' || t.st === 'review' || t.st === 'done') activeStep = 2;
      else activeStep = 1;
    } else {
      activeStep = (t.st === 'done' && pendingCnt === 0) ? 4 : 3;
    }

    const acts = [];
    if (isRegression) {
      if (deployId) {
        acts.push(`<button type="button" class="btn sm-btn-xs primary" data-sm-jump-task="${esc(deployId)}">返回原发布单</button>`);
      }
    } else if (isVerify) {
      if (deployId) {
        acts.push(`<button type="button" class="btn sm-btn-xs primary" data-sm-jump-task="${esc(deployId)}">前往生产发布任务 →</button>`);
      } else if (t.st === 'review' || t.st === 'done') {
        acts.push(`<button type="button" class="btn sm-btn-xs" data-sm-rel-reverify="${esc(t.id)}">再核一轮</button>`);
        acts.push(`<button type="button" class="btn sm-btn-xs primary is-cta-ok" data-sm-rel-open-promote="${esc(t.id)}">核对无误 · 推进发布</button>`);
      }
    } else {
      if (eta.waitingGateStep) {
        acts.push(`<button type="button" class="btn sm-btn-xs primary is-cta-ok" data-sm-rel-approve-gate="${esc(t.id)}|${esc(eta.waitingGateStep.id)}">放行卡点</button>`);
      }
      if (!isRollback && (t.st === 'failed' || eta.failedStep || (t.st === 'review' && eta.completed > 0 && eta.completed < eta.total))) {
        acts.push(`<button type="button" class="btn sm-btn-xs primary" data-sm-rel-resume-deploy="${esc(t.id)}|${esc(eta.failedStep?.id || '')}">断点续发</button>`);
      }
      if (!isRollback && rollbackId) {
        acts.push(`<button type="button" class="sm-rel-text-btn is-danger" data-sm-jump-task="${esc(rollbackId)}">查看回滚</button>`);
      } else if (!isRollback) {
        acts.push(`<button type="button" class="sm-rel-text-btn is-danger" data-sm-rel-open-rollback="${esc(t.id)}">回滚预案</button>`);
      }
      if (verifyId) {
        acts.push(`<button type="button" class="sm-rel-text-btn" data-sm-jump-task="${esc(verifyId)}">核对 #${round}</button>`);
      }
      if (!isRollback && t.st === 'review' && pendingCnt > 0) {
        acts.push(`<button type="button" class="btn sm-btn-xs primary is-cta-ok" data-open-close-task="${esc(t.id)}">验收并标记已发 (${pendingCnt})</button>`);
      }
    }
    acts.push(`<button type="button" class="sm-rel-text-btn" data-sm-rel-open-panel="1">发版中心</button>`);

    const progPill = (!isVerify && !isRegression) ? relRenderCompactProgressTriggerHTML(t.id, steps, t.st) : '';
    const vchkPill = (!isVerify && !isRollback) ? relRenderCompactVcheckTriggerHTML(t.id, checks) : '';
    const pipeSig = relTaskPipeStructuralSig(t, pendingCnt);
    return `
      <div class="sm-rel-pipe-task-bar is-compact-row" data-sm-rel-task-pipe="${esc(t.id)}" data-pipe-sig="${esc(pipeSig)}">
        <div class="sm-rel-pipe-l">
          ${isRollback ? '<span class="sm-rel-pill is-danger">生产回滚</span>' : (isRegression ? '<span class="sm-rel-pill is-accent">线上只读回归</span>' : relRenderPipeStepper(activeStep, round, isVerify || Boolean(verifyId)))}
          ${window.StarHelmSync?.renderRemoteHostBadge?.(t, C()?.ui?.snap, { compact: true }) || ''}
          <span class="sm-rel-pipe-meta">${pendingCnt}/${srcIds.length} 项${t.release?.batch ? ` · ${esc(t.release.batch)}` : ''}</span>
          ${progPill}
          ${vchkPill}
        </div>
        <div class="sm-rel-pipe-r">${acts.join('')}</div>
      </div>`;
  }

  function relTaskPipeStructuralSig(t, pendingCnt) {
    const r = t?.release || {};
    const stepSig = (r.pipelineSteps || []).map(st => `${st.id}:${st.status}:${st.actualSec || 0}:${st.gateApproved ? 1 : 0}:${st.message || ''}`).join(',');
    const chkSig = (r.verifyChecklist || []).map(c => `${c.id}:${c.checked ? 1 : 0}:${c.status || ''}:${c.category || ''}:${c.evidence || ''}`).join(',');
    const rh = window.StarHelmSync?.getRemoteHostBadgeInfo?.(t, C()?.ui?.snap);
    const rhSig = rh ? `${rh.kind}:${rh.hostId}:${rh.hostName}:${rh.online ? 1 : 0}:${rh.reachable ? 1 : 0}` : '';
    return `${t.st || ''}|${r.deployMode || ''}|${r.verifyRound || 0}|${r.verifyStatus || ''}|${r.deployTaskId || ''}|${r.rollbackTaskId || ''}|${pendingCnt}|${stepSig}|${chkSig}|${rhSig}`;
  }

  function patchReleasePipelineTaskBarInPlace(t) {
    if (!t?.id || !t?.release?.deployMode) return;
    if (S.relPipePopTaskId === t.id) refreshReleasePipePopoverIfOpen();
    const existing = document.querySelector(`[data-sm-rel-task-pipe="${CSS.escape(t.id)}"]`);
    if (!existing) return;
    const allTasks = getTasks();
    const srcIds = Array.isArray(t.release?.sourceTaskIds) ? t.release.sourceTaskIds : [];
    const pendingCnt = srcIds.filter(id => allTasks.some(x => x.id === id && x.release?.stage === 'pending_prod')).length;
    const nextSig = relTaskPipeStructuralSig(t, pendingCnt);
    if (existing.dataset.pipeSig === nextSig) return;
    const html = renderReleasePipelineTaskBar(t);
    if (!html) return;
    const wrap = document.createElement('div');
    wrap.innerHTML = html.trim();
    const next = wrap.firstElementChild;
    if (next) {
      existing.dataset.pipeSig = nextSig;
      existing.innerHTML = next.innerHTML;
    }
  }

  function openReleasePromoteModal(verifyTaskId) {
    ensureReleaseModals();
    const vid = String(verifyTaskId || '').trim();
    const vt = getTasks().find(x => x.id === vid);
    if (!vt || vt.release?.deployMode !== 'verify') {
      toast('未找到对应的发版核对任务');
      return;
    }
    S.relPromoteVerifyTaskId = vid;
    const round = Math.max(1, Number(vt.release?.verifyRound || 1));
    const srcIds = Array.isArray(vt.release?.sourceTaskIds) ? vt.release.sourceTaskIds : [];
    const allTasks = getTasks();
    const linkedPending = srcIds
      .map(id => allTasks.find(x => x.id === id))
      .filter(x => x && x.release?.stage === 'pending_prod' && !x.release?.blocked);

    const hasHighRisk = linkedPending.some(it => (it.release?.migrations?.length || 0) > 0 || (it.release?.configs?.length || 0) > 0);
    const metaEl = $('#smRelPromoteMeta');
    if (metaEl) metaEl.textContent = `第 ${round} 轮 · ${linkedPending.length} 项待发${vt.release?.batch ? ` · ${vt.release.batch}` : ''}`;
    const ta = $('#smRelPromoteConclusion');
    if (ta) {
      const initSummary = String(vt.release?.verifiedSummary || vt.summary || '').trim();
      ta.value = initSummary;
      delete ta.dataset.smRelEdited;
      if (!initSummary && vt.st === 'done' && typeof C()?.ensureTaskDetailHydrated === 'function') {
        const markEdited = () => { ta.dataset.smRelEdited = '1'; };
        ta.addEventListener('input', markEdited, { once: true });
        Promise.resolve(C().ensureTaskDetailHydrated(vid))
          .then(hydrated => {
            ta.removeEventListener('input', markEdited);
            if (S.relPromoteVerifyTaskId !== vid || !$('#smRelPromoteModal')?.classList.contains('open')) return;
            const liveTa = $('#smRelPromoteConclusion');
            if (!liveTa || liveTa.dataset.smRelEdited === '1' || liveTa.value.trim() !== '') return;
            const curVt = hydrated || getTaskById(vid);
            const nextSummary = String(curVt?.release?.verifiedSummary || curVt?.summary || '').trim();
            if (nextSummary) liveTa.value = nextSummary;
          })
          .catch(() => {
            ta.removeEventListener('input', markEdited);
          });
      }
    }
    const rg = $('#smRelPromoteRefreshGit');
    if (rg) rg.checked = true;
    const mv = $('#smRelPromoteMarkVer');
    if (mv) mv.checked = true;
    const gh = $('#smRelPromoteGateHighRisk');
    if (gh) gh.checked = hasHighRisk;
    const lbl = $('#smRelPromoteItemsLbl');
    if (lbl) lbl.textContent = `本次同步与发布的关联待发项（${linkedPending.length} 项）`;
    const listEl = $('#smRelPromoteItems');
    if (listEl) {
      listEl.innerHTML = linkedPending.length
        ? linkedPending.map((it, idx) => `
            <label class="sm-rel-promote-item">
              <input type="checkbox" data-sm-rel-promote-id="${esc(it.id)}" checked />
              <span class="sm-rel-promote-idx">${idx + 1}.</span>
              <span class="sm-rel-promote-name" title="${esc(it.title)}">${esc(it.title)}</span>
              ${it.release?.verifiedByUser ? '<span class="sm-rel-pill is-ok">已核对</span>' : '<span class="sm-rel-pill is-warn">待核对</span>'}
            </label>`).join('')
        : '<div class="sm-muted">关联的待发项均已发布或暂无可推进项</div>';
    }
    const driftEl = $('#smRelPromoteDrift');
    if (driftEl) {
      driftEl.style.display = 'block';
      driftEl.className = 'sm-rel-drift-box is-loading';
      driftEl.textContent = '正在检查远端分支漂移…';
      callBackend('checkReleaseDrift', { verifyTaskId: vid, taskIds: linkedPending.map(x => x.id), fetchRemote: true })
        .then(dr => {
          if (S.relPromoteVerifyTaskId !== vid || !$('#smRelPromoteModal')?.classList.contains('open')) return;
          const skippedRepos = Array.isArray(dr?.skippedRepos) ? dr.skippedRepos.filter(Boolean) : [];
          const hasDrift = Boolean(dr?.hasDrift && Array.isArray(dr.items) && dr.items.length > 0);
          if (hasDrift) {
            driftEl.className = 'sm-rel-drift-box is-warn';
            const skippedNoteHtml = skippedRepos.length > 0
              ? `<div class="sm-rel-drift-row">⚠ 另有 ${skippedRepos.length} 个远端仓库未在本机映射，未完成本地漂移校验：${skippedRepos.slice(0, 5).map(r => `<code>${esc(r)}</code>`).join('、')}${skippedRepos.length > 5 ? ` 等 ${skippedRepos.length} 个` : ''}</div>`
              : '';
            driftEl.innerHTML = `
              <div class="sm-rel-drift-hd">⚠ 检测到核对后分支有新增提交（建议确认或再核一轮）</div>
              ${dr.items.map(it => `
                <div class="sm-rel-drift-row">
                  <strong>${esc(it.repo)}</strong> <code>${esc(it.branch || '')}</code>
                  <span>${esc(it.warning || '')}</span>
                  ${(it.newCommits || []).slice(0, 3).map(c => `<div class="sm-rel-drift-c">${esc(c)}</div>`).join('')}
                </div>`).join('')}
              ${skippedNoteHtml}`;
          } else if (skippedRepos.length > 0) {
            driftEl.className = 'sm-rel-drift-box is-warn';
            const checkedHint = (typeof dr?.checkedCount === 'number' && dr.checkedCount > 0)
              ? `（已本地核对 ${dr.checkedCount} 个仓库无漂移）`
              : '';
            const skippedList = skippedRepos.slice(0, 5).map(r => `<code>${esc(r)}</code>`).join('、')
              + (skippedRepos.length > 5 ? ` 等 ${skippedRepos.length} 个` : '');
            driftEl.innerHTML = `
              <div class="sm-rel-drift-hd">⚠ 有 ${skippedRepos.length} 个远端仓库未在本机映射，未完成本地漂移校验${checkedHint}</div>
              <div class="sm-rel-drift-row">${skippedList}</div>`;
          } else if (typeof dr?.checkedCount === 'number' && dr.checkedCount === 0) {
            driftEl.className = 'sm-rel-drift-box is-warn';
            driftEl.textContent = '⚠ 本机未找到对应仓库，无法执行本地防漂移核对（请核对仓库映射或在对应主机确认提交）';
          } else {
            driftEl.className = 'sm-rel-drift-box is-ok';
            driftEl.textContent = '✓ 发前防漂移检查通过：目标分支相对核对快照无新增提交';
          }
        })
        .catch(() => {
          if (driftEl) driftEl.style.display = 'none';
        });
    }
    openModal($('#smRelPromoteModal'));
  }

  function openReleaseRollbackModal(deployTaskId) {
    ensureReleaseModals();
    const did = String(deployTaskId || '').trim();
    const dt = getTasks().find(x => x.id === did);
    if (!dt || !dt.release) {
      toast('未找到对应的生产发布任务');
      return;
    }
    S.relRollbackDeployTaskId = did;
    const plan = Array.isArray(dt.release.rollbackPlan) ? dt.release.rollbackPlan : [];
    const metaEl = $('#smRelRollbackMeta');
    if (metaEl) metaEl.textContent = `${plan.length} 项回滚条目${dt.release.batch ? ` · ${dt.release.batch}` : ''}`;
    const reasonEl = $('#smRelRollbackReason');
    if (reasonEl) reasonEl.value = '';
    const incCfgEl = $('#smRelRollbackIncludeCfg');
    if (incCfgEl) incCfgEl.checked = true;
    const gateEl = $('#smRelRollbackGate');
    if (gateEl) gateEl.checked = true;

    const svcEntries = plan.filter(e => e.kind === 'service');
    const unknownSvcs = svcEntries.filter(e => !e.prevImage && !e.prevPipelineRun && !e.prevCommit);
    const noticeEl = $('#smRelRollbackNotice');
    if (noticeEl) {
      if (unknownSvcs.length > 0) {
        noticeEl.style.display = '';
        noticeEl.innerHTML = `<div class="sm-rel-drift-hd">⚠ ${unknownSvcs.length}/${svcEntries.length} 个服务暂无发前基线快照</div><div>回滚任务将在首个卡点由智能体现场核对 K8s 镜像与云效历史版本，经你人工确认后再执行回退。</div>`;
      } else {
        noticeEl.style.display = 'none';
      }
    }

    const listEl = $('#smRelRollbackList');
    if (listEl) {
      listEl.innerHTML = plan.length
        ? plan.map((e, idx) => {
            const hasLive = Boolean(e.prevImage || e.prevPipelineRun || e.prevConfigVer || e.baselineSource === 'live_snapshot');
            const hasHist = !hasLive && Boolean(e.prevCommit);
            const srcBadge = hasLive
              ? '<span class="sm-rel-vchk-tag is-ok">实机基线</span>'
              : (hasHist
                  ? '<span class="sm-rel-vchk-tag is-auto">历史提交</span>'
                  : '<span class="sm-rel-vchk-tag is-warn">现场核验</span>');
            const refParts = [];
            if (e.prevImage) refParts.push(`镜像 <code>${esc(e.prevImage)}</code>`);
            if (e.prevPipelineRun) refParts.push(`流水线 <code>${esc(e.prevPipelineRun)}</code>`);
            if (e.prevConfigVer) refParts.push(`配置 <code>${esc(e.prevConfigVer)}</code>`);
            if (e.prevCommit) refParts.push(`<code>${esc(e.prevCommit)}</code> ← <code>${esc(e.newCommit || '')}</code>`);
            else if (!refParts.length && e.newCommit) refParts.push(`需查 <code>${esc(e.newCommit)}</code> 上一版`);
            return `
              <label class="sm-rel-promote-item">
                ${e.kind === 'service' ? `<input type="checkbox" data-sm-rel-rb-repo="${esc(e.name)}" checked />` : '<span class="sm-rel-promote-idx">•</span>'}
                <span class="sm-rel-promote-idx">${idx + 1}.</span>
                <span class="sm-rel-promote-name">
                  <strong>${esc(e.name)}</strong> ${srcBadge}
                  ${refParts.length ? `<div class="sm-rel-rb-ref">${refParts.join(' · ')}</div>` : ''}
                </span>
              </label>`;
          }).join('')
        : '<div class="sm-muted">将根据本次发布关联的工程和配置生成逆序回滚任务</div>';
    }
    openModal($('#smRelRollbackModal'));
  }

  async function submitReleaseVerifySync(actionMode, btn, explicitVerifyId = '') {
    const vid = String(explicitVerifyId || S.relPromoteVerifyTaskId || '').trim();
    if (!vid) return;
    const isModal = !explicitVerifyId && $('#smRelPromoteModal')?.classList.contains('open');
    const conclusion = isModal ? String($('#smRelPromoteConclusion')?.value || '').trim() : '';
    const refreshGitSnapshots = isModal ? Boolean($('#smRelPromoteRefreshGit')?.checked) : true;
    const markSourcesVerified = isModal ? Boolean($('#smRelPromoteMarkVer')?.checked) : true;
    const gateHighRisk = isModal ? Boolean($('#smRelPromoteGateHighRisk')?.checked) : false;
    const sourceTaskIds = isModal
      ? [...document.querySelectorAll('#smRelPromoteItems [data-sm-rel-promote-id]:checked')].map(el => el.dataset.smRelPromoteId).filter(Boolean)
      : [];
    if (isModal && actionMode !== 'reverify' && sourceTaskIds.length === 0) {
      toast('请至少勾选 1 个关联待发项');
      return;
    }
    const payload = {
      verifyTaskId: vid,
      outcome: actionMode === 'reverify' ? 'issues' : 'passed',
      conclusion,
      sourceTaskIds,
      refreshGitSnapshots,
      markSourcesVerified,
      gateHighRisk,
      createDeployTask: actionMode === 'deploy',
      createReverifyTask: actionMode === 'reverify',
      useAi: false,
    };
    const loadingText = actionMode === 'deploy' ? '同步并生成发布任务…' : (actionMode === 'reverify' ? '生成复核任务…' : '同步中…');
    await runGuarded('relSyncVerify:' + actionMode, btn, async () => {
      try {
        const res = await callBackend('syncReleaseVerifyResult', payload);
        if (res?.snapshot) C()?.setSnapshot?.(res.snapshot);
        if (isModal) closeModal($('#smRelPromoteModal'));
        await loadReleaseCenter(false);
        const r = res?.result || {};
        if (actionMode === 'deploy' && r.nextTask?.id) {
          toast(`已同步 ${r.syncedCount || 0} 项核对结果并生成「生产发布任务」`);
          C()?.activatePanel?.('tasks');
          C()?.openDispatchModal?.([r.nextTask.id], '');
        } else if (actionMode === 'reverify' && r.nextTask?.id) {
          toast(`已生成第 ${r.nextTask.release?.verifyRound || 2} 轮「发版前核对任务」`);
          C()?.activatePanel?.('tasks');
          C()?.openDispatchModal?.([r.nextTask.id], '');
        } else {
          toast(`已同步 ${r.syncedCount || 0} 项清单为「已核对」${r.refreshedRepoCount ? `（刷新 ${r.refreshedRepoCount} 处最新提交）` : ''}`);
        }
      } catch (err) {
        toast('同步失败：' + errMsg(err));
      }
    }, loadingText);
  }

  function renderRelHostPickerHTML(selectId, compact = false) {
    const hosts = window.StarHelmSync?.getDispatchTargetHosts?.(C()?.ui?.snap) || [];
    if (hosts.length < 2) return '';
    const policy = window.StarHelmSync?.getExecPolicyInfo?.(C()?.ui?.snap?.syncStatus);
    const policyMode = policy?.mode || 'auto';
    const activeLower = String(policy?.activeHostId || '').trim().toLowerCase();
    const orderLower = Array.isArray(policy?.order) ? policy.order.map(id => String(id || '').trim().toLowerCase()) : [];
    const saved = String(S.relTargetHostId || '').trim();
    const validSaved = saved && hosts.some(h => !h.isSelf && h.hostId === saved && h.reachable) ? saved : '';
    if (saved && !validSaved) S.relTargetHostId = '';
    return `
      <div class="sm-rel-host-row${compact ? ' is-compact' : ''}">
        <label class="sm-rel-host-lbl" for="${esc(selectId)}">执行主机</label>
        <select id="${esc(selectId)}" class="sm-rel-host-sel" data-sm-rel-target-host="1">
          ${hosts.map(h => {
            const val = h.isSelf ? '' : h.hostId;
            const isSel = h.isSelf ? !validSaved : (validSaved === h.hostId);
            const hidLower = String(h.hostId || '').trim().toLowerCase();
            const rank = orderLower.indexOf(hidLower) + 1;
            const isAct = Boolean(activeLower && hidLower === activeLower);
            let tag = '';
            if (policyMode === 'ordered') {
              if (rank === 1 && isAct) tag = ' · #1 ★ 优先';
              else if (rank === 1) tag = ' · #1';
              else if (isAct) tag = ` · ${rank > 0 ? `#${rank} ` : ''}接管`;
              else if (rank > 0) tag = ` · #${rank}`;
            } else if (policyMode === 'round_robin' && rank > 0) {
              tag = ` · #${rank}`;
            } else if (policyMode === 'least_busy' && isAct) {
              tag = ' · 最闲';
            }
            const lbl = (h.isSelf ? `本机 (${h.hostName})` : `${h.hostName} (${h.loadText})`) + tag;
            return `<option value="${esc(val)}"${isSel ? ' selected' : ''}${!h.reachable ? ' disabled' : ''}>${esc(lbl)}</option>`;
          }).join('')}
        </select>
      </div>`;
  }

  async function dispatchReleaseTask(mode, taskIds, btn, fromVerifyTaskId = '', planOverride = null, targetHostId = '') {
    const scopeIds = Array.isArray(taskIds) ? taskIds : relCurrentScopeTaskIds();
    if (scopeIds === null) {
      toast('当前筛选条件下没有就绪待发布项，请调整筛选或解除阻塞后重试', 'warn');
      return;
    }
    const cleanHostId = String(targetHostId || S.relTargetHostId || '').trim();
    await runGuarded('relDispatch:' + mode, btn, async () => {
      try {
        const payload = {
          taskIds: scopeIds,
          mode: mode === 'deploy' ? 'deploy' : 'verify',
          batch: (S.relBatch && S.relBatch !== 'all') ? S.relBatch : '',
          useAi: false,
        };
        if (cleanHostId) payload.targetHostId = cleanHostId;
        if (fromVerifyTaskId) payload.fromVerifyTaskId = fromVerifyTaskId;
        if (planOverride && Array.isArray(planOverride.selectedTaskIds) && planOverride.selectedTaskIds.length && planOverride.techMarkdown) {
          payload.planOverride = planOverride;
        }
        const res = await callBackend('createReleaseDeployTask', payload);
        if (res?.snapshot) C()?.setSnapshot?.(res.snapshot);
        closeModal($('#smRelAnalysisModal'));
        const created = res?.task;
        const roundTag = (mode === 'verify' && created?.release?.verifyRound > 1) ? `（第 ${created.release.verifyRound} 轮）` : '';
        toast(mode === 'deploy'
          ? (fromVerifyTaskId ? '已同步核对结果并生成「生产发布任务」，请选择工位派发' : '已生成「生产发布执行任务」，请选择工位派发')
          : `已生成「发版前核对任务${roundTag}」，请选择工位派发`);
        if (created?.id) {
          C()?.activatePanel?.('tasks');
          C()?.openDispatchModal?.([created.id], '', '', '', cleanHostId);
        }
      } catch (err) {
        toast('生成发版任务失败：' + errMsg(err));
      }
    }, '生成任务中…');
  }

  /* --- Release Center: Multi-Engine Force-AI Picker & 3-Layer Collab Discovery --- */

  function relAvailableAIEngines() {
    const snap = C()?.ui?.snap || {};
    const cfg = snap.settings || {};
    const stations = Array.isArray(snap.stations) ? snap.stations : [];
    const opts = [];
    const isLocalEndpoint = u => /^https?:\/\/(localhost|127\.0\.0\.1|\[::1\]|::1|0\.0\.0\.0)(:\d+)?(\/|$)/i.test(String(u || '').trim());
    if (String(cfg.cloudAiBaseUrl || '').trim() && (cfg.hasCloudAiApiKey || cfg.cloudAiApiKey || isLocalEndpoint(cfg.cloudAiBaseUrl))) {
      const m = String(cfg.cloudAiModel || '云端模型').trim();
      opts.push({ key: 'cloud_ai', label: `云端 AI 助手`, shortLabel: `云端 AI`, sub: m, ready: true });
    }
    if (String(cfg.polishBaseUrl || '').trim() && (cfg.hasPolishApiKey || cfg.polishApiKey || isLocalEndpoint(cfg.polishBaseUrl))) {
      const m = String(cfg.polishModel || 'gpt-4o-mini').trim();
      opts.push({ key: 'api', label: `自定义 API`, shortLabel: `自定义 API`, sub: m, ready: true });
    }
    for (const ca of (cfg.customAgents || [])) {
      if (!ca?.enabled || !String(ca.baseUrl || '').trim() || !String(ca.model || '').trim()) continue;
      if (!ca.hasApiKey && !ca.apiKey && !isLocalEndpoint(ca.baseUrl)) continue;
      const lbl = String(ca.name || ca.model).trim();
      opts.push({ key: 'custom:' + ca.id, label: lbl, shortLabel: lbl, sub: ca.model, ready: true });
    }
    const cliNames = {
      claude: 'Claude Code',
      codex: 'Codex',
      cursor: 'Cursor',
      deepseek_harness: 'DeepSeek Harness',
      agy: 'Antigravity',
    };
    for (const st of stations) {
      if (!st?.id || !cliNames[st.id] || !st.ready) continue;
      opts.push({ key: st.id, label: cliNames[st.id], shortLabel: cliNames[st.id], sub: st.ver || '本地 CLI 已就绪', ready: true });
    }
    const anyReady = opts.length > 0;
    return [
      { key: 'auto', label: '自动选择（按顺位尝试全部可用 AI）', shortLabel: '自动 AI', sub: anyReady ? `已检测到 ${opts.length} 个可用引擎` : '当前无可用 AI 引擎', ready: anyReady },
      ...opts,
    ];
  }

  let relPopDismissListeners = null;
  function closeReleaseExtractPopover() {
    const pop = $('#smRelExtractPopover');
    if (pop) pop.remove();
    S.relExtractTargetId = '';
    S.relExtractAnchorBtn = null;
    if (relPopDismissListeners) {
      window.removeEventListener('resize', relPopDismissListeners.onResize);
      document.removeEventListener('scroll', relPopDismissListeners.onScroll, true);
      relPopDismissListeners = null;
    }
  }

  function openReleaseExtractPopover(taskId, anchorBtn) {
    if (!taskId || !anchorBtn) return;
    if ($('#smRelExtractPopover') && S.relExtractTargetId === taskId) {
      closeReleaseExtractPopover();
      return;
    }
    closeReleaseExtractPopover();
    S.relExtractTargetId = taskId;
    S.relExtractAnchorBtn = anchorBtn;
    const engines = relAvailableAIEngines();
    if (!engines.some(e => e.key === S.relAiEngine)) S.relAiEngine = 'auto';

    const pop = document.createElement('div');
    pop.id = 'smRelExtractPopover';
    pop.className = 'sm-rel-extract-pop';
    pop.innerHTML = `
      <div class="sm-rel-ep-hd">
        <span>选择 AI 提炼引擎</span>
        <button type="button" class="sm-rel-icon-btn" data-sm-rel-ep-close="1" title="关闭" aria-label="关闭">${SM_ICONS.close}</button>
      </div>
      <div class="sm-rel-ep-list">
        ${engines.map(e => `
          <button type="button" class="sm-rel-ep-item${S.relAiEngine === e.key ? ' is-active' : ''}${!e.ready ? ' is-disabled' : ''}" data-sm-rel-ep-engine="${esc(e.key)}" ${!e.ready && e.key !== 'auto' ? 'disabled' : ''}>
            <span class="sm-rel-ep-dot-slot"><span class="sm-rel-ep-dot${e.ready ? ' is-ok' : ''}"></span></span>
            <span class="sm-rel-ep-main">
              <strong>${esc(e.label)}</strong>
              ${e.sub ? `<small>${esc(e.sub)}</small>` : ''}
            </span>
            <span class="sm-rel-ep-chk">${S.relAiEngine === e.key ? '✓' : ''}</span>
          </button>`).join('')}
      </div>
      <label class="sm-rel-ep-force">
        <input type="checkbox" id="smRelEpForceCb" ${S.relForceAi ? 'checked' : ''} />
        <span><strong>强制使用 AI</strong><small>失败直接报错提示，不静默降级为本地规则</small></span>
      </label>
      <div class="sm-rel-ep-ft">
        <button type="button" class="btn primary sm-rel-ep-run-btn" data-sm-rel-ep-run="${esc(taskId)}">立即提炼</button>
      </div>`;
    document.body.appendChild(pop);

    // Smart positioning: left-align in left half or modal footers; open upward inside modals or near bottom
    const rect = anchorBtn.getBoundingClientRect();
    const inModalFt = Boolean(anchorBtn.closest('.modal-ft'));
    const pw = pop.offsetWidth || 304;
    const ph = pop.offsetHeight || 260;
    const alignLeft = inModalFt || rect.left < window.innerWidth / 2;
    let left = alignLeft
      ? Math.min(window.innerWidth - pw - 12, Math.max(12, rect.left))
      : Math.min(window.innerWidth - pw - 12, Math.max(12, rect.right - pw));
    let top = (inModalFt && rect.top - ph - 8 >= 12) ? (rect.top - ph - 8) : (rect.bottom + 6);
    if (top + ph > window.innerHeight - 12) top = Math.max(12, rect.top - ph - 6);
    pop.style.left = `${Math.round(left)}px`;
    pop.style.top = `${Math.round(top)}px`;

    const onResize = () => closeReleaseExtractPopover();
    const onScroll = ev => {
      if (ev.target && (ev.target === pop || pop.contains(ev.target))) return;
      closeReleaseExtractPopover();
    };
    window.addEventListener('resize', onResize, { passive: true });
    document.addEventListener('scroll', onScroll, true);
    relPopDismissListeners = { onResize, onScroll };
  }

  let relFloatDismissListeners = null;
  function closeReleaseFloatingMenus() {
    $('#smRelMoreMenu')?.remove();
    $('#smRelExecMenu')?.remove();
    if (relFloatDismissListeners) {
      window.removeEventListener('resize', relFloatDismissListeners.onResize);
      document.removeEventListener('scroll', relFloatDismissListeners.onScroll, true);
      relFloatDismissListeners = null;
    }
  }

  function positionRelFloatingMenu(pop, anchorBtn) {
    const rect = anchorBtn.getBoundingClientRect();
    const pw = pop.offsetWidth || 184;
    const ph = pop.offsetHeight || 200;
    const left = Math.min(window.innerWidth - pw - 10, Math.max(10, rect.right - pw));
    let top = rect.bottom + 5;
    if (top + ph > window.innerHeight - 10) top = Math.max(10, rect.top - ph - 5);
    pop.style.left = `${Math.round(left)}px`;
    pop.style.top = `${Math.round(top)}px`;
    const onResize = () => closeReleaseFloatingMenus();
    const onScroll = ev => {
      if (ev.target && (ev.target === pop || pop.contains(ev.target))) return;
      closeReleaseFloatingMenus();
    };
    window.addEventListener('resize', onResize, { passive: true });
    document.addEventListener('scroll', onScroll, true);
    relFloatDismissListeners = { onResize, onScroll };
  }

  function openReleaseCardMoreMenu(taskId, isReleased, anchorBtn) {
    const prevSame = $('#smRelMoreMenu')?.dataset.taskId === taskId;
    closeReleaseFloatingMenus();
    if (prevSame || !anchorBtn) return;
    const data = relCurrentData();
    const it = [...(data.pending || []), ...(data.released || [])].find(x => x.taskId === taskId);
    if (!it) return;
    const rel = it.release || {};
    const blocked = Boolean(rel.blocked);
    const expanded = S.relExpanded.has(taskId);
    const pop = document.createElement('div');
    pop.id = 'smRelMoreMenu';
    pop.className = 'sm-rel-float-menu';
    pop.dataset.taskId = taskId;
    pop.innerHTML = `
      <button type="button" class="sm-rel-menu-item" data-sm-rel-toggle-expand="${esc(taskId)}">${expanded ? '收起变更详情' : '展开变更详情'}</button>
      <button type="button" class="sm-rel-menu-item" data-sm-rel-context="${esc(taskId)}">查看原始上下文</button>
      <button type="button" class="sm-rel-menu-item" data-sm-jump-task="${esc(taskId)}">跳转到原任务</button>
      <div class="sm-rel-menu-sep"></div>
      <button type="button" class="sm-rel-menu-item" data-sm-rel-edit="${esc(taskId)}">编辑发布清单</button>
      ${!rel.manualEntry ? `<button type="button" class="sm-rel-menu-item" data-sm-rel-reextract="${esc(taskId)}">AI 重新提炼…</button>` : ''}
      ${!isReleased && !rel.verifiedByUser && !blocked ? `<button type="button" class="sm-rel-menu-item is-ok" data-sm-rel-confirm-one="${esc(taskId)}">确认清单无误</button>` : ''}
      ${!isReleased && blocked ? `<button type="button" class="sm-rel-menu-item is-warn" data-sm-rel-unblock="${esc(taskId)}">解除阻塞</button>` : ''}
      <div class="sm-rel-menu-sep"></div>
      ${!isReleased
        ? `<button type="button" class="sm-rel-menu-item is-ok" data-sm-rel-mark-one="${esc(taskId)}" ${blocked ? 'disabled' : ''}>标记已发生产</button>
           <button type="button" class="sm-rel-menu-item is-danger" data-sm-rel-unstage="${esc(taskId)}">移出待发布</button>`
        : `<button type="button" class="sm-rel-menu-item" data-sm-rel-revert="${esc(taskId)}">撤回至待发布</button>`}
    `;
    document.body.appendChild(pop);
    positionRelFloatingMenu(pop, anchorBtn);
  }

  function openReleaseExecMenu(anchorBtn) {
    const wasOpen = Boolean($('#smRelExecMenu'));
    closeReleaseFloatingMenus();
    if (wasOpen || !anchorBtn) return;
    const scopeIds = relCurrentScopeTaskIds();
    const matchedVerify = relFindLatestVerifyForScope(scopeIds);
    const prevRound = matchedVerify ? Math.max(1, Number(matchedVerify.verifyRound || 1)) : 0;
    const pop = document.createElement('div');
    pop.id = 'smRelExecMenu';
    pop.className = 'sm-rel-float-menu is-wide';
    pop.innerHTML = `
      ${renderRelHostPickerHTML('smRelExecHostSel', false)}
      <button type="button" class="sm-rel-menu-item is-rich" data-sm-rel-dispatch="verify" ${matchedVerify ? `data-sm-rel-from-verify="${esc(matchedVerify.taskId)}"` : ''}>
        <strong>${matchedVerify ? `① 再核一轮（第 ${prevRound + 1} 轮）` : '① 派发发版核对'}</strong>
        <span>${matchedVerify ? `带入第 ${prevRound} 轮结论复核修复项与最新分支` : '核验分支、配置、SQL 与冲突，不改生产'}</span>
      </button>
      <button type="button" class="sm-rel-menu-item is-rich" data-sm-rel-dispatch="deploy" ${matchedVerify ? `data-sm-rel-from-verify="${esc(matchedVerify.taskId)}"` : ''}>
        <strong>② 派发生产发布</strong>
        <span>${matchedVerify ? `自动继承第 ${prevRound} 轮核对结论并同步最新提交` : '按归并顺序执行发布并输出回归检查'}</span>
      </button>
    `;
    document.body.appendChild(pop);
    positionRelFloatingMenu(pop, anchorBtn);
  }

  function relVisibleCollabCandidates() {
    const all = Array.isArray(S.relCollabData?.candidates) ? S.relCollabData.candidates : [];
    return all.filter(c => {
      if (S.relCollabDismissed.has(c.id)) return false;
      if (S.relCollabColleagueOnly && !c.isColleague) return false;
      return true;
    });
  }

  function relSaveDismissedCollab() {
    try {
      localStorage.setItem('starhelm_rel_collab_dismissed', JSON.stringify([...S.relCollabDismissed].slice(-120)));
    } catch {}
  }

  function relRenderCollabPanelHTML(visibleCands) {
    const d = S.relCollabData;
    const rawAll = Array.isArray(d?.candidates) ? d.candidates : [];
    const allCount = rawAll.filter(c => !S.relCollabDismissed.has(c.id)).length;
    const currentDismissedCount = rawAll.filter(c => S.relCollabDismissed.has(c.id)).length;
    const sourcesTxt = (d?.scannedSources || []).join(' + ') || 'Git + 云效';
    const metaTxt = d
      ? `已扫描 ${d.scannedRepos || 0} 个仓库（${sourcesTxt}）`
      : '正在自动识别各分支未登记提交与云效协同变更…';
    return `
      <section class="sm-rel-collab-panel" id="smRelCollabPanel">
        <div class="sm-rel-collab-hd">
          <div class="sm-rel-collab-hd-l">
            ${S.relCollabLoading ? '<span class="sm-rel-scan-dot"></span>' : ''}
            <strong>多人协同变更雷达</strong>
            <span class="sm-rel-collab-meta">${esc(metaTxt)}</span>
          </div>
          <div class="sm-rel-collab-hd-r">
            <label class="sm-rel-collab-chk"><input type="checkbox" data-sm-rel-collab-toggle="colleagueOnly" ${S.relCollabColleagueOnly ? 'checked' : ''} /><span>仅同事</span></label>
            <label class="sm-rel-collab-chk"><input type="checkbox" data-sm-rel-collab-toggle="includeAllRepos" ${S.relCollabIncludeAllRepos ? 'checked' : ''} ${S.relCollabLoading ? 'disabled' : ''} /><span>扫描全部配置仓库</span></label>
            ${currentDismissedCount > 0 ? `<button type="button" class="sm-rel-text-btn" data-sm-rel-collab-reset-dismiss="1">恢复已忽略 (${currentDismissedCount})</button>` : ''}
            <span class="sm-rel-collab-sep" aria-hidden="true"></span>
            <button type="button" class="btn sm-btn-xs" data-sm-rel-collab-rescan="1" ${S.relCollabLoading ? 'disabled' : ''}>${S.relCollabLoading ? '扫描中…' : '重新扫描'}</button>
            <button type="button" class="sm-rel-icon-btn" data-sm-rel-collab-close="1" title="收起" aria-label="收起">${SM_ICONS.close}</button>
          </div>
        </div>
        ${(d?.warnings || []).length ? `<div class="sm-rel-collab-warns">${d.warnings.map(w => `<div>• ${esc(w)}</div>`).join('')}</div>` : ''}
        ${S.relCollabLoading && !d ? `<div class="sm-rel-collab-empty">正在自动比对本地/远端分支提交与云效协同记录，无需手工配置分支名…</div>` : visibleCands.length === 0 ? `
          <div class="sm-rel-collab-empty">
            ${allCount > 0 && S.relCollabColleagueOnly
              ? `未发现同事未登记改动（另有 ${allCount} 项本人未登记提交，取消勾选「仅同事」可查看）`
              : '暂未发现遗漏在清单外的协同提交或已验收工单。如同事只改了配置/SQL，可在「手动登记」里直接粘贴消息 AI 解析。'}
          </div>` : `
          <div class="sm-rel-collab-list">
            ${visibleCands.map(c => {
              const srcCls = c.source === 'git' ? 'is-accent' : c.source === 'yunxiao_mr' ? 'is-ok' : 'is-warn';
              const shaStr = (c.commits || []).slice(0, 3).join(', ');
              const extraHints = [];
              if ((c.migrations || []).length) extraHints.push(`SQL ${c.migrations.length}`);
              if ((c.configs || []).length) extraHints.push(`配置 ${c.configs.length}`);
              if ((c.customChanges || []).length) extraHints.push(`扩展 ${c.customChanges.length}`);
              if ((c.files || []).length) extraHints.push(`${c.files.length} 文件`);
              const cleanExt = relIsOpaqueId(c.externalId) ? '' : String(c.externalId || '').trim();
              const linkUrl = safeHttpUrl(c.sourceUrl || c.mrUrl);
              return `
                <div class="sm-rel-collab-card" data-sm-rel-collab-id="${esc(c.id)}">
                  <div class="sm-rel-collab-card-main">
                    <div class="sm-rel-collab-card-top">
                      <span class="sm-rel-pill ${srcCls}">${esc(c.sourceLabel || '协同')}</span>
                      ${c.contributor ? `<span class="sm-rel-pill is-collab">协同 · ${esc(c.contributor)}</span>` : ''}
                      ${cleanExt ? `<span class="sm-rel-pill is-muted">${esc(cleanExt)}</span>` : ''}
                      <strong class="sm-rel-collab-title">${esc(c.title)}</strong>
                      ${linkUrl ? `<a href="javascript:void(0)" class="sm-rel-link" data-sm-rel-url="${esc(linkUrl)}">查看 ↗</a>` : ''}
                    </div>
                    <div class="sm-rel-collab-sub">
                      ${c.repoName ? `<span class="sm-rel-repo-chip"><strong>${esc(c.repoName)}</strong>${c.branch ? `<code>${esc(c.branch)}</code>` : ''}${shaStr ? `<span class="sm-rel-sha">${esc(shaStr)}</span>` : ''}</span>` : ''}
                      ${extraHints.length ? `<span class="sm-rel-collab-hints">${esc(extraHints.join(' · '))}</span>` : ''}
                      ${c.reason ? `<span class="sm-rel-collab-reason">${esc(c.reason)}</span>` : ''}
                    </div>
                  </div>
                  <div class="sm-rel-collab-card-acts">
                    <button type="button" class="btn primary sm-btn-xs" data-sm-rel-collab-adopt="${esc(c.id)}">纳入清单</button>
                    <button type="button" class="btn sm-btn-xs" data-sm-rel-collab-dismiss="${esc(c.id)}">忽略</button>
                  </div>
                </div>`;
            }).join('')}
          </div>`}
      </section>`;
  }

  async function runReleaseCollabScan(btn) {
    await runGuarded('relCollabScan', btn, async () => {
      S.relTab = 'pending';
      S.relCollabOpen = true;
      S.relCollabLoading = true;
      rerenderReleaseCenterIfOpen();
      try {
        const res = await callBackend('scanReleaseCollab', {
          includeAllRepos: Boolean(S.relCollabIncludeAllRepos),
          fetchRemote: true,
        });
        S.relCollabData = res;
        const hits = relVisibleCollabCandidates().length;
        toast(hits > 0 ? `协同扫描完成：发现 ${hits} 项未纳入清单的变更` : '协同扫描完成：当前分支与云效无遗漏协同项');
      } catch (err) {
        toast('协同扫描失败：' + errMsg(err));
      } finally {
        S.relCollabLoading = false;
        rerenderReleaseCenterIfOpen();
      }
    });
  }

  async function handleReleaseCenterClick(target) {
    if (target.closest('[data-sm-rel-ep-close]')) {
      closeReleaseExtractPopover();
      return true;
    }
    const epEngineBtn = target.closest('[data-sm-rel-ep-engine]');
    if (epEngineBtn) {
      if (epEngineBtn.disabled || (epEngineBtn.classList.contains('is-disabled') && epEngineBtn.dataset.smRelEpEngine !== 'auto')) return true;
      S.relAiEngine = epEngineBtn.dataset.smRelEpEngine || 'auto';
      try { localStorage.setItem('starhelm_pref_rel_ai_engine', S.relAiEngine); } catch {}
      const pop = $('#smRelExtractPopover');
      if (pop) {
        pop.querySelectorAll('[data-sm-rel-ep-engine]').forEach(el => {
          const active = el.dataset.smRelEpEngine === S.relAiEngine;
          el.classList.toggle('is-active', active);
          const chk = el.querySelector('.sm-rel-ep-chk');
          if (chk) chk.textContent = active ? '✓' : '';
        });
      }
      return true;
    }
    const epRunBtn = target.closest('[data-sm-rel-ep-run]');
    if (epRunBtn) {
      const tid = epRunBtn.dataset.smRelEpRun;
      const forceCb = $('#smRelEpForceCb');
      if (forceCb) {
        S.relForceAi = Boolean(forceCb.checked);
        try { localStorage.setItem('starhelm_pref_rel_force_ai', S.relForceAi ? '1' : '0'); } catch {}
      }
      const engineKey = S.relAiEngine || 'auto';
      const forceAi = Boolean(S.relForceAi);
      const engObj = relAvailableAIEngines().find(e => e.key === engineKey);
      const engLabel = engObj?.shortLabel || (engineKey === 'auto' ? '自动 AI' : engineKey);
      const triggerBtn = (S.relExtractAnchorBtn && S.relExtractAnchorBtn.isConnected)
        ? S.relExtractAnchorBtn
        : (document.querySelector(`[data-sm-rel-reextract="${CSS.escape(tid)}"]`) || $('#smRelCtxReextractBtn') || $('#smRelManReextractBtn'));
      closeReleaseExtractPopover();
      if (tid) {
        await runGuarded('relReextract:' + tid, triggerBtn, async () => {
          try {
            toast(`正在调用 ${engLabel} 提炼发布清单…`);
            const res = await callBackend('saveReleaseManifest', {
              taskId: tid,
              autoExtract: true,
              aiEngine: engineKey,
              forceAi,
              strictEngine: engineKey !== 'auto',
              lean: true,
            });
            applyLeanRes(res, { preserveHydrated: true });
            await loadReleaseCenter(false);
            if ($('#smRelManifestModal')?.classList.contains('open') && S.relEditTaskId === tid) openReleaseManifestModal(tid);
            if ($('#smRelContextModal')?.classList.contains('open') && S.relCtxTaskId === tid) openReleaseContextModal(tid);
            const src = String(res?.task?.release?.extractSource || '');
            if (src.startsWith('ai:')) {
              toast(`已由 ${src.slice(3)} 重新提炼清单完成`);
            } else {
              toast('AI 不可用，已回退本地规则提炼（详见提炼自检提醒）');
            }
          } catch (err) {
            toast('提炼失败：' + errMsg(err));
          }
        });
      }
      return true;
    }
    const collabScanBtn = target.closest('[data-sm-rel-collab-scan]');
    if (collabScanBtn) {
      if (S.relTab === 'pending' && S.relCollabOpen && S.relCollabData && !S.relCollabLoading) {
        S.relCollabOpen = false;
        rerenderReleaseCenterIfOpen();
      } else {
        await runReleaseCollabScan(collabScanBtn);
      }
      return true;
    }
    const collabRescanBtn = target.closest('[data-sm-rel-collab-rescan]');
    if (collabRescanBtn) {
      await runReleaseCollabScan(collabRescanBtn);
      return true;
    }
    if (target.closest('[data-sm-rel-collab-close]')) {
      S.relCollabOpen = false;
      rerenderReleaseCenterIfOpen();
      return true;
    }
    if (target.closest('[data-sm-rel-collab-reset-dismiss]')) {
      S.relCollabDismissed.clear();
      relSaveDismissedCollab();
      rerenderReleaseCenterIfOpen();
      toast('已恢复全部忽略的协同候选项');
      return true;
    }
    const collabAdoptBtn = target.closest('[data-sm-rel-collab-adopt]');
    if (collabAdoptBtn) {
      const cid = collabAdoptBtn.dataset.smRelCollabAdopt;
      const cand = (S.relCollabData?.candidates || []).find(x => x.id === cid);
      if (cand) {
        await runGuarded('relCollabAdopt:' + cid, collabAdoptBtn, async () => {
          try {
            const batchVal = S.relBatch && S.relBatch !== 'all' ? S.relBatch : '';
            const res = await callBackend('adoptReleaseCollab', { candidate: cand, batch: batchVal });
            if (res?.snapshot) C()?.setSnapshot?.(res.snapshot);
            if (S.relCollabData?.candidates) {
              S.relCollabData.candidates = S.relCollabData.candidates.filter(x => x.id !== cid);
            }
            await loadReleaseCenter(false);
            toast(`已纳入协同发布项：${cand.title}`);
          } catch (err) {
            toast('纳入失败：' + errMsg(err));
          }
        }, '纳入中…');
      }
      return true;
    }
    const collabDismissBtn = target.closest('[data-sm-rel-collab-dismiss]');
    if (collabDismissBtn) {
      const cid = collabDismissBtn.dataset.smRelCollabDismiss;
      if (cid) {
        S.relCollabDismissed.add(cid);
        relSaveDismissedCollab();
        rerenderReleaseCenterIfOpen();
      }
      return true;
    }
    if (target.closest('[data-sm-rel-pick-md]')) {
      $('#smRelMdFilePicker')?.click();
      return true;
    }
    const parseCollabBtn = target.closest('[data-sm-rel-parse-collab]');
    if (parseCollabBtn) {
      const text = String($('#smRelPasteInput')?.value || '').trim();
      if (!text) {
        toast('请先拖入 .md 文件或粘贴发版说明内容');
        return true;
      }
      const fileName = String($('#smRelPasteFileName')?.textContent || '').trim();
      await runReleaseCollabParse({ text, fileName }, parseCollabBtn);
      return true;
    }

    const tabBtn = target.closest('[data-sm-rel-tab]');
    if (tabBtn) {
      closeReleaseFloatingMenus();
      const nextTab = tabBtn.dataset.smRelTab || 'pending';
      if (S.relTab !== nextTab) {
        S.relSelected.clear();
      }
      S.relTab = nextTab;
      try { localStorage.setItem('starhelm_pref_rel_tab', S.relTab); } catch {}
      rerenderReleaseCenterIfOpen();
      return true;
    }
    const viewBtn = target.closest('[data-sm-rel-view]');
    if (viewBtn) {
      closeReleaseFloatingMenus();
      S.relView = viewBtn.dataset.smRelView || 'repo';
      try { localStorage.setItem('starhelm_pref_rel_view', S.relView); } catch {}
      rerenderReleaseCenterIfOpen();
      return true;
    }
    const filterBtn = target.closest('[data-sm-rel-filter]');
    if (filterBtn) {
      const f = filterBtn.dataset.smRelFilter || 'all';
      S.relFilter = (S.relFilter === f && f !== 'all') ? 'all' : f;
      rerenderReleaseCenterIfOpen();
      return true;
    }
    if (target.closest('[data-sm-rel-reset-filters]')) {
      S.relFilter = 'all';
      S.relSearch = '';
      S.relBatch = 'all';
      rerenderReleaseCenterIfOpen();
      return true;
    }
    const toggleGrpBtn = target.closest('[data-sm-rel-toggle-group]');
    if (toggleGrpBtn) {
      const gk = toggleGrpBtn.dataset.smRelToggleGroup || '';
      if (gk) {
        if (S.relCollapsedGroups.has(gk)) S.relCollapsedGroups.delete(gk);
        else S.relCollapsedGroups.add(gk);
        rerenderReleaseCenterIfOpen();
      }
      return true;
    }
    const toggleAllGrpBtn = target.closest('[data-sm-rel-toggle-all-groups]');
    if (toggleAllGrpBtn) {
      const modeAct = toggleAllGrpBtn.dataset.smRelToggleAllGroups;
      if (modeAct === 'expand') {
        S.relCollapsedGroups.clear();
      } else {
        const data = relCurrentData();
        const list = relFilterItems(S.relTab === 'released' ? (data.released || []) : (data.pending || []), S.relTab !== 'released');
        relCollectGroups(list, S.relView).forEach(g => S.relCollapsedGroups.add(g.key));
      }
      rerenderReleaseCenterIfOpen();
      return true;
    }
    const toggleExpBtn = target.closest('[data-sm-rel-toggle-expand]');
    if (toggleExpBtn) {
      closeReleaseFloatingMenus();
      const tid = toggleExpBtn.dataset.smRelToggleExpand || '';
      if (tid) {
        if (S.relExpanded.has(tid)) S.relExpanded.delete(tid);
        else S.relExpanded.add(tid);
        rerenderReleaseCenterIfOpen();
      }
      return true;
    }
    const moreBtn = target.closest('[data-sm-rel-more]');
    if (moreBtn) {
      openReleaseCardMoreMenu(moreBtn.dataset.smRelMore || '', moreBtn.dataset.smRelMoreReleased === '1', moreBtn);
      return true;
    }
    const execMenuBtn = target.closest('[data-sm-rel-exec-menu]');
    if (execMenuBtn) {
      openReleaseExecMenu(execMenuBtn);
      return true;
    }
    const unblockBtn = target.closest('[data-sm-rel-unblock]');
    if (unblockBtn) {
      const tid = unblockBtn.dataset.smRelUnblock || '';
      closeReleaseFloatingMenus();
      if (tid) {
        await runGuarded('relUnblock:' + tid, unblockBtn, async () => {
          try {
            const res = await callBackend('unblockTaskRelease', { taskId: tid });
            if (res?.snapshot) C()?.setSnapshot?.(res.snapshot);
            await loadReleaseCenter(false);
            toast('已解除该任务的发布阻塞状态');
          } catch (err) {
            toast('解除阻塞失败：' + errMsg(err));
          }
        });
      }
      return true;
    }
    const confirmOneBtn = target.closest('[data-sm-rel-confirm-one]');
    if (confirmOneBtn) {
      const tid = confirmOneBtn.dataset.smRelConfirmOne || '';
      closeReleaseFloatingMenus();
      if (tid) {
        await runGuarded('relConfirm:' + tid, confirmOneBtn, async () => {
          try {
            const res = await callBackend('saveReleaseManifest', { taskId: tid, confirmOnly: true, lean: true });
            applyLeanRes(res, { preserveHydrated: true });
            await loadReleaseCenter(false);
            toast('已标记该发布清单核对无误');
          } catch (err) {
            toast('确认失败：' + errMsg(err));
          }
        });
      }
      return true;
    }
    if (target.closest('[data-sm-rel-clear-sel]')) {
      S.relSelected.clear();
      rerenderReleaseCenterIfOpen();
      return true;
    }
    const refreshBtn = target.closest('[data-sm-rel-refresh]');
    if (refreshBtn) {
      await loadReleaseCenter(true);
      toast('已刷新本地各工程 Git 实况与重叠检测');
      return true;
    }
    if (target.closest('[data-sm-rel-manual]')) {
      closeReleaseFloatingMenus();
      openReleaseManifestModal('');
      return true;
    }
    // Handle external URL clicks BEFORE [data-sm-rel-context] so links inside summary lines open cleanly!
    const urlBtn = target.closest('[data-sm-rel-url]');
    if (urlBtn) {
      const u = safeHttpUrl(urlBtn.dataset.smRelUrl);
      if (u) callBackend('openExternalURL', { url: u }).catch(err => toast('打开链接失败：' + errMsg(err)));
      return true;
    }
    const ctxBtn = target.closest('[data-sm-rel-context]');
    if (ctxBtn) {
      closeReleaseFloatingMenus();
      openReleaseContextModal(ctxBtn.dataset.smRelContext);
      return true;
    }
    if (target.closest('#smRelCtxJumpBtn') && S.relCtxTaskId) {
      closeModal($('#smRelContextModal'));
      jumpToTask(S.relCtxTaskId);
      return true;
    }
    if (target.closest('#smRelCtxEditBtn') && S.relCtxTaskId) {
      closeModal($('#smRelContextModal'));
      openReleaseManifestModal(S.relCtxTaskId);
      return true;
    }
    const ctxConfirmBtn = target.closest('#smRelCtxConfirmBtn');
    if (ctxConfirmBtn && S.relCtxTaskId) {
      const tid = S.relCtxTaskId;
      await runGuarded('relConfirm:' + tid, ctxConfirmBtn, async () => {
        try {
          const res = await callBackend('saveReleaseManifest', { taskId: tid, confirmOnly: true, lean: true });
          applyLeanRes(res, { preserveHydrated: true });
          await loadReleaseCenter(false);
          closeModal($('#smRelContextModal'));
          toast('已标记该发布清单核对无误');
        } catch (err) {
          toast('确认失败：' + errMsg(err));
        }
      });
      return true;
    }
    const reextractBtn = target.closest('[data-sm-rel-reextract], [data-sm-rel-modal-reextract], #smRelCtxReextractBtn');
    if (reextractBtn) {
      const tid = reextractBtn.dataset.smRelReextract || (reextractBtn.id === 'smRelCtxReextractBtn' ? S.relCtxTaskId : S.relEditTaskId);
      const fromMenu = Boolean(reextractBtn.closest('#smRelMoreMenu'));
      const anchor = fromMenu
        ? (document.querySelector(`[data-sm-rel-more="${CSS.escape(tid)}"]`) || reextractBtn)
        : reextractBtn;
      closeReleaseFloatingMenus();
      if (tid) {
        openReleaseExtractPopover(tid, anchor);
      }
      return true;
    }
    const addCustomBtn = target.closest('[data-sm-rel-add-custom]');
    if (addCustomBtn) {
      const list = $('#smRelCustomList');
      if (list) {
        list.insertAdjacentHTML('beforeend', relCustomRowHTML(addCustomBtn.dataset.smRelAddCustom || '', ''));
        const rows = list.querySelectorAll('.sm-rel-custom-row');
        const last = rows[rows.length - 1];
        const focusEl = addCustomBtn.dataset.smRelAddCustom ? last?.querySelector('.sm-rel-custom-det') : last?.querySelector('.sm-rel-custom-cat');
        focusEl?.focus();
      }
      return true;
    }
    const rmCustomBtn = target.closest('[data-sm-rel-rm-custom]');
    if (rmCustomBtn) {
      rmCustomBtn.closest('.sm-rel-custom-row')?.remove();
      return true;
    }
    const editBtn = target.closest('[data-sm-rel-edit]');
    if (editBtn) {
      closeReleaseFloatingMenus();
      openReleaseManifestModal(editBtn.dataset.smRelEdit);
      return true;
    }
    const saveBtn = target.closest('[data-sm-rel-save-manifest]');
    if (saveBtn) {
      const parseLines = id => String($(id)?.value || '').split(/\r?\n/).map(s => s.trim()).filter(Boolean);
      const repos = parseLines('#smRelManRepos').map(line => {
        const parts = line.split('|').map(s => s.trim());
        return {
          name: parts[0] || '',
          branch: parts[1] || '',
          commit: parts[2] || '',
          mrUrl: parts[3] || '',
        };
      }).filter(r => r.name || r.branch);
      const customChanges = [...document.querySelectorAll('#smRelCustomList .sm-rel-custom-row')].map(row => ({
        category: String(row.querySelector('.sm-rel-custom-cat')?.value || '').trim() || '其他变更',
        detail: String(row.querySelector('.sm-rel-custom-det')?.value || '').trim(),
      })).filter(c => c.detail);
      const contributor = String($('#smRelManContributor')?.value || '').trim();
      const payload = {
        taskId: S.relEditTaskId || '',
        title: String($('#smRelManName')?.value || '').trim(),
        stage: $('#smRelManStage')?.value || 'pending_prod',
        batch: String($('#smRelManBatch')?.value || '').trim(),
        contributor,
        collaborative: Boolean(contributor),
        repos,
        configs: parseLines('#smRelManConfigs'),
        migrations: parseLines('#smRelManMigs'),
        customChanges,
        dependencies: parseLines('#smRelManDeps'),
        verifyPoints: parseLines('#smRelManVerify'),
        notes: String($('#smRelManNotes')?.value || '').trim(),
      };
      if ((!payload.taskId || !$('#smRelManName')?.readOnly) && !payload.title) {
        const nameInp = $('#smRelManName');
        if (nameInp) {
          nameInp.classList.add('is-invalid');
          nameInp.focus();
        }
        toast('请填写待发项标题', 'warn');
        return true;
      }
      await runGuarded('relSaveMan', saveBtn, async () => {
        try {
          if (payload.taskId) payload.lean = true;
          const res = await callBackend('saveReleaseManifest', payload);
          applyLeanRes(res, { preserveHydrated: true });
          closeModal($('#smRelManifestModal'));
          await loadReleaseCenter(false);
          toast(payload.taskId ? '发布清单已更新' : '已手工登记待发生产项');
        } catch (err) {
          toast('保存发布清单失败：' + errMsg(err));
        }
      }, '保存中…');
      return true;
    }
    const anaBtn = target.closest('[data-sm-rel-analyze]');
    if (anaBtn) {
      await runReleaseAnalysis(anaBtn.dataset.smRelAnalyze === 'ai', anaBtn);
      return true;
    }
    const anaTabBtn = target.closest('[data-sm-rel-ana-tab]');
    if (anaTabBtn) {
      S.relAnalysisTab = anaTabBtn.dataset.smRelAnaTab === 'ann' ? 'ann' : 'tech';
      renderReleaseAnalysisModalContent();
      return true;
    }
    const copyAnaBtn = target.closest('[data-sm-rel-copy-ana]');
    if (copyAnaBtn && S.relAnalysis) {
      const kind = copyAnaBtn.dataset.smRelCopyAna;
      const text = kind === 'ann' ? (S.relAnalysis.announcementMarkdown || '') : (S.relAnalysis.techMarkdown || '');
      callBackend('copyText', { text }).catch(() => navigator.clipboard?.writeText(text));
      toast(kind === 'ann' ? '已复制群发通告文案' : '已复制技术发版单 Markdown');
      return true;
    }
    const openPromoteBtn = target.closest('[data-sm-rel-open-promote]');
    if (openPromoteBtn) {
      closeReleaseFloatingMenus();
      closeReleasePipePopover();
      openReleasePromoteModal(openPromoteBtn.dataset.smRelOpenPromote);
      return true;
    }
    const reverifyBtn = target.closest('[data-sm-rel-reverify]');
    if (reverifyBtn) {
      closeReleaseFloatingMenus();
      closeReleasePipePopover();
      await submitReleaseVerifySync('reverify', reverifyBtn, reverifyBtn.dataset.smRelReverify);
      return true;
    }
    const promSyncBtn = target.closest('[data-sm-rel-promote-sync]');
    if (promSyncBtn) {
      await submitReleaseVerifySync('sync', promSyncBtn);
      return true;
    }
    const promDeployBtn = target.closest('[data-sm-rel-promote-deploy]');
    if (promDeployBtn) {
      await submitReleaseVerifySync('deploy', promDeployBtn);
      return true;
    }
    const promReverBtn = target.closest('[data-sm-rel-promote-reverify]');
    if (promReverBtn) {
      await submitReleaseVerifySync('reverify', promReverBtn);
      return true;
    }
    if (target.closest('[data-sm-rel-open-panel]')) {
      closeReleasePipePopover();
      C()?.activatePanel?.('releases');
      return true;
    }
    const pipePopBtn = target.closest('[data-sm-rel-pipe-pop]');
    if (pipePopBtn) {
      const [tab, tid] = String(pipePopBtn.dataset.smRelPipePop || '').split('|');
      if (tid) openReleasePipePopover(tid, tab || 'steps', pipePopBtn);
      return true;
    }
    const popTabBtn = target.closest('[data-sm-rel-pop-tab]');
    if (popTabBtn) {
      S.relPipePopTab = popTabBtn.dataset.smRelPopTab || 'steps';
      refreshReleasePipePopoverIfOpen();
      return true;
    }
    if (target.closest('[data-sm-rel-close-pipe-pop]')) {
      closeReleasePipePopover();
      return true;
    }
    const approveGateBtn = target.closest('[data-sm-rel-approve-gate]');
    if (approveGateBtn) {
      const [tid, sid] = String(approveGateBtn.dataset.smRelApproveGate || '').split('|');
      if (tid && sid) {
        await runGuarded('relGate:' + sid, approveGateBtn, async () => {
          try {
            const res = await callBackend('updateReleaseStep', { taskId: tid, stepId: sid, approveGate: true, notifyAgent: true, lean: true });
            applyLeanRes(res, { preserveHydrated: true });
            refreshReleasePipePopoverIfOpen();
            await loadReleaseCenter(false);
            toast('已放行高危卡点并通知智能体继续执行');
          } catch (err) {
            toast('放行失败：' + errMsg(err));
          }
        }, '放行中…');
      }
      return true;
    }
    const stepDoneBtn = target.closest('[data-sm-rel-step-done]');
    if (stepDoneBtn) {
      const [tid, sid] = String(stepDoneBtn.dataset.smRelStepDone || '').split('|');
      if (tid && sid) {
        await runGuarded('relStepDone:' + sid, stepDoneBtn, async () => {
          try {
            const res = await callBackend('updateReleaseStep', { taskId: tid, stepId: sid, status: 'done', lean: true });
            applyLeanRes(res, { preserveHydrated: true });
            refreshReleasePipePopoverIfOpen();
            await loadReleaseCenter(false);
          } catch (err) {
            toast('更新步骤失败：' + errMsg(err));
          }
        });
      }
      return true;
    }
    const resumeBtn = target.closest('[data-sm-rel-resume-deploy]');
    if (resumeBtn) {
      closeReleasePipePopover();
      const [did, fromStepId] = String(resumeBtn.dataset.smRelResumeDeploy || '').split('|');
      if (did) {
        await runGuarded('relResume:' + did, resumeBtn, async () => {
          try {
            const res = await callBackend('resumeReleaseDeploy', { deployTaskId: did, fromStepId: fromStepId || '' });
            if (res?.snapshot) C()?.setSnapshot?.(res.snapshot);
            const created = res?.task;
            toast('已生成断点续发任务（自动跳过已完成步骤），请选择工位派发');
            if (created?.id) {
              C()?.activatePanel?.('tasks');
              C()?.openDispatchModal?.([created.id], '');
            }
          } catch (err) {
            toast('断点续发失败：' + errMsg(err));
          }
        }, '生成续发任务…');
      }
      return true;
    }
    const vchkFilterBtn = target.closest('[data-sm-rel-vcheck-filter]');
    if (vchkFilterBtn) {
      S.relVcheckFilter = vchkFilterBtn.dataset.smRelVcheckFilter || 'all';
      refreshReleasePipePopoverIfOpen();
      return true;
    }
    const autoRegBtn = target.closest('[data-sm-rel-auto-regress]');
    if (autoRegBtn) {
      const did = autoRegBtn.dataset.smRelAutoRegress;
      if (did) {
        await runGuarded('relAutoReg:' + did, autoRegBtn, async () => {
          try {
            const res = await callBackend('runReleaseAutoRegression', { deployTaskId: did, sendToLive: true });
            if (res?.snapshot) C()?.setSnapshot?.(res.snapshot);
            const info = res?.result || {};
            closeReleasePipePopover();
            toast(info.message || '已启动只读自动回归验证');
            if (info.mode === 'created' && res?.task?.id) {
              C()?.activatePanel?.('tasks');
              C()?.openDispatchModal?.([res.task.id], '');
            }
          } catch (err) {
            toast('启动自动回归失败：' + errMsg(err));
          }
        }, '启动中…');
      }
      return true;
    }
    const openRbBtn = target.closest('[data-sm-rel-open-rollback]');
    if (openRbBtn) {
      closeReleaseFloatingMenus();
      closeReleasePipePopover();
      openReleaseRollbackModal(openRbBtn.dataset.smRelOpenRollback);
      return true;
    }
    const confirmRbBtn = target.closest('[data-sm-rel-confirm-rollback]');
    if (confirmRbBtn && S.relRollbackDeployTaskId) {
      const did = S.relRollbackDeployTaskId;
      const reason = String($('#smRelRollbackReason')?.value || '').trim();
      const allRepoBoxes = [...document.querySelectorAll('#smRelRollbackList [data-sm-rel-rb-repo]')];
      const includeRepos = allRepoBoxes.filter(el => el.checked).map(el => el.dataset.smRelRbRepo).filter(Boolean);
      const includeConfig = Boolean($('#smRelRollbackIncludeCfg')?.checked ?? true);
      if (allRepoBoxes.length > 0 && includeRepos.length === 0 && !includeConfig) {
        toast('请至少勾选 1 个待回滚服务，或勾选包含配置/SQL 变更核查', 'warn');
        return true;
      }
      const gateBeforeRollback = Boolean($('#smRelRollbackGate')?.checked ?? true);
      await runGuarded('relRollback:' + did, confirmRbBtn, async () => {
        try {
          const res = await callBackend('createReleaseRollback', {
            deployTaskId: did,
            reason,
            includeRepos,
            hasRepoFilter: allRepoBoxes.length > 0,
            includeConfig,
            gateBeforeRollback,
          });
          if (res?.snapshot) C()?.setSnapshot?.(res.snapshot);
          closeModal($('#smRelRollbackModal'));
          const created = res?.task;
          toast(gateBeforeRollback ? '已生成带基线确认卡点的逆序回滚任务，请选择工位派发' : '已生成逆序回滚任务，请选择工位派发');
          if (created?.id) {
            C()?.activatePanel?.('tasks');
            C()?.openDispatchModal?.([created.id], '');
          }
        } catch (err) {
          toast('生成回滚任务失败：' + errMsg(err));
        }
      }, '生成回滚任务…');
      return true;
    }
    const dispBtn = target.closest('[data-sm-rel-dispatch]');
    if (dispBtn) {
      const pickedHostId = $('#smRelExecHostSel')?.value ?? S.relTargetHostId ?? '';
      closeReleaseFloatingMenus();
      await dispatchReleaseTask(dispBtn.dataset.smRelDispatch, null, dispBtn, dispBtn.dataset.smRelFromVerify || '', null, pickedHostId);
      return true;
    }
    const pipeNextBtn = target.closest('[data-sm-rel-pipe-next]');
    if (pipeNextBtn) {
      S.relPipeActiveIdx = Number(pipeNextBtn.dataset.smRelPipeNext) || 0;
      rerenderReleaseCenterIfOpen(false);
      return true;
    }
    if (target.closest('[data-sm-rel-ana-download]') && S.relAnalysis) {
      const isAnn = S.relAnalysisTab === 'ann';
      const md = isAnn ? (S.relAnalysis.announcementMarkdown || '') : (S.relAnalysis.techMarkdown || '');
      if (md) {
        const blob = new Blob([md], { type: 'text/markdown;charset=utf-8' });
        const url = URL.createObjectURL(blob);
        const a = document.createElement('a');
        a.href = url;
        a.download = `${isAnn ? 'release-announcement' : 'release-plan'}-${new Date().toISOString().slice(0, 10)}.md`;
        document.body.appendChild(a);
        a.click();
        a.remove();
        setTimeout(() => URL.revokeObjectURL(url), 1000);
        toast('已导出 Markdown 文件');
      }
      return true;
    }
    const anaDispBtn = target.closest('[data-sm-rel-ana-dispatch]');
    if (anaDispBtn) {
      const ids = S.relAnalysis?.selectedTaskIds || null;
      const mv = relFindLatestVerifyForScope(ids || relCurrentScopeTaskIds() || []);
      const pickedHostId = $('#smRelAnaHostSel')?.value ?? S.relTargetHostId ?? '';
      await dispatchReleaseTask(anaDispBtn.dataset.smRelAnaDispatch, ids, anaDispBtn, mv?.taskId || '', S.relAnalysis || null, pickedHostId);
      return true;
    }
    if (target.closest('[data-sm-rel-ana-mark]')) {
      closeModal($('#smRelAnalysisModal'));
      openReleaseMarkModal(S.relAnalysis?.selectedTaskIds || []);
      return true;
    }
    if (target.closest('[data-sm-rel-mark-scope]')) {
      closeReleaseFloatingMenus();
      const ids = relCurrentScopeTaskIds();
      if (ids === null) {
        toast('当前筛选条件下没有就绪待发布项', 'warn');
        return true;
      }
      openReleaseMarkModal(ids);
      return true;
    }
    const markOneBtn = target.closest('[data-sm-rel-mark-one]');
    if (markOneBtn) {
      closeReleaseFloatingMenus();
      openReleaseMarkModal([markOneBtn.dataset.smRelMarkOne]);
      return true;
    }
    const fillVerBtn = target.closest('[data-sm-rel-fill-ver]');
    if (fillVerBtn) {
      const [inpId, verVal] = String(fillVerBtn.dataset.smRelFillVer || '').split('|');
      const inp = inpId ? document.getElementById(inpId) : null;
      if (inp && !inp.readOnly) {
        inp.value = verVal || '';
        inp.focus();
      }
      return true;
    }
    if (target.closest('[data-sm-rel-batch-ver]')) {
      closeReleaseFloatingMenus();
      openReleaseBatchVersionModal(null, '');
      return true;
    }
    const verGroupBtn = target.closest('[data-sm-rel-ver-ids]');
    if (verGroupBtn) {
      const ids = String(verGroupBtn.dataset.smRelVerIds || '').split(',').map(s => s.trim()).filter(Boolean);
      openReleaseBatchVersionModal(ids, verGroupBtn.dataset.smRelVerCur || '');
      return true;
    }
    if (target.closest('[data-sm-rel-clear-ver]')) {
      const ids = S.relBatchVerIds || [];
      if (!ids.length) return true;
      await runGuarded('relBatchVerClear', $('#smRelBatchVerClearBtn'), async () => {
        try {
          const res = await callBackend('batchUpdateReleaseBatch', { taskIds: ids, batch: '' });
          if (res?.snapshot) C()?.setSnapshot?.(res.snapshot);
          S.relSelected.clear();
          closeModal($('#smRelBatchVerModal'));
          await loadReleaseCenter(false);
          toast(`已清空 ${res?.count || 0} 项的版本标签`);
        } catch (err) {
          toast('清空版本失败：' + errMsg(err));
        }
      });
      return true;
    }
    if (target.closest('[data-sm-rel-confirm-batch-ver]')) {
      const ids = S.relBatchVerIds || [];
      const batch = String($('#smRelBatchVerInput')?.value || '').trim();
      if (!ids.length) return true;
      await runGuarded('relBatchVerSave', $('#smRelBatchVerConfirmBtn'), async () => {
        try {
          const res = await callBackend('batchUpdateReleaseBatch', { taskIds: ids, batch });
          if (res?.snapshot) C()?.setSnapshot?.(res.snapshot);
          S.relSelected.clear();
          closeModal($('#smRelBatchVerModal'));
          await loadReleaseCenter(false);
          toast(batch ? `已将 ${res?.count || 0} 项更新为版本 ${batch}` : `已清空 ${res?.count || 0} 项的版本标签`);
        } catch (err) {
          toast('修改版本失败：' + errMsg(err));
        }
      });
      return true;
    }
    const autoConcBtn = target.closest('[data-sm-rel-auto-conclusion]');
    if (autoConcBtn) {
      const kind = autoConcBtn.dataset.smRelAutoConclusion;
      const data = relCurrentData();
      const allMap = new Map([...(data.pending || []), ...(data.released || [])].map(it => [it.taskId, it]));
      if (kind === 'mark') {
        const items = (S.relMarkIds || []).map(id => allMap.get(id)).filter(Boolean);
        const ver = String($('#smRelMarkBatch')?.value || '').trim();
        const ta = $('#smRelMarkNotes');
        if (ta) { ta.value = relBuildAutoConclusion(items, ver); ta.focus(); }
      } else if (kind === 'archive') {
        const ver = String($('#smRelArchVersion')?.value || '').trim();
        const items = [...(data.released || []), ...(data.pending || [])].filter(it => !ver || String(it.release?.batch || '').trim().toLowerCase() === ver.toLowerCase());
        const ta = $('#smRelArchConclusion');
        if (ta) { ta.value = relBuildAutoConclusion(items, ver); ta.focus(); }
      }
      return true;
    }
    const editArchBtn = target.closest('[data-sm-rel-edit-archive]');
    if (editArchBtn) {
      closeReleaseFloatingMenus();
      openReleaseArchiveModal(editArchBtn.dataset.smRelEditArchive || '');
      return true;
    }
    const copyArchBtn = target.closest('[data-sm-rel-copy-archive]');
    if (copyArchBtn) {
      const ver = copyArchBtn.dataset.smRelCopyArchive || '';
      const arch = relFindVersionArchive(ver);
      if (arch?.conclusion) {
        const txt = `## ${arch.version} 发布结论\n\n${arch.conclusion}`;
        callBackend('copyText', { text: txt }).catch(() => navigator.clipboard?.writeText(txt));
        toast(`已复制 ${arch.version} 发布结论`);
      }
      return true;
    }
    if (target.closest('[data-sm-rel-copy-arch-modal]')) {
      const ver = String($('#smRelArchVersion')?.value || '').trim();
      const conc = String($('#smRelArchConclusion')?.value || '').trim();
      if (conc) {
        const txt = ver ? `## ${ver} 发布结论\n\n${conc}` : conc;
        callBackend('copyText', { text: txt }).catch(() => navigator.clipboard?.writeText(txt));
        toast('已复制发布结论');
      }
      return true;
    }
    if (target.closest('[data-sm-rel-save-archive]')) {
      const ver = String($('#smRelArchVersion')?.value || '').trim();
      const conc = String($('#smRelArchConclusion')?.value || '').trim();
      if (!ver) { toast('请填写版本号'); $('#smRelArchVersion')?.focus(); return true; }
      if (!conc) { toast('请填写发布结论'); $('#smRelArchConclusion')?.focus(); return true; }
      await runGuarded('relArchSave', $('#smRelArchSaveBtn'), async () => {
        try {
          const res = await callBackend('saveReleaseVersionArchive', { version: ver, conclusion: conc });
          if (res?.snapshot) C()?.setSnapshot?.(res.snapshot);
          closeModal($('#smRelArchiveModal'));
          await loadReleaseCenter(false);
          toast(`已归档 ${ver} 发布结论`);
        } catch (err) {
          toast('保存归档失败：' + errMsg(err));
        }
      });
      return true;
    }
    if (target.closest('[data-sm-rel-delete-archive]')) {
      const ver = S.relArchiveEditingVer || String($('#smRelArchVersion')?.value || '').trim();
      if (!ver) return true;
      await runGuarded('relArchDel', $('#smRelArchDeleteBtn'), async () => {
        try {
          const res = await callBackend('deleteReleaseVersionArchive', { version: ver });
          if (res?.snapshot) C()?.setSnapshot?.(res.snapshot);
          closeModal($('#smRelArchiveModal'));
          await loadReleaseCenter(false);
          toast(`已删除 ${ver} 的归档结论`);
        } catch (err) {
          toast('删除归档失败：' + errMsg(err));
        }
      });
      return true;
    }
    const confirmMarkBtn = target.closest('[data-sm-rel-confirm-mark]');
    if (confirmMarkBtn) {
      await runGuarded('relMarkConfirm', confirmMarkBtn, async () => {
        try {
          const batchVal = String($('#smRelMarkBatch')?.value || '').trim();
          const notesVal = String($('#smRelMarkNotes')?.value || '').trim();
          const archiveToVersion = Boolean($('#smRelMarkArchiveCb')?.checked);
          const res = await callBackend('markTasksReleased', {
            taskIds: S.relMarkIds || [],
            batch: batchVal,
            notes: notesVal,
            archiveToVersion,
            archiveConclusion: archiveToVersion ? notesVal : '',
            revert: false,
          });
          if (res?.snapshot) C()?.setSnapshot?.(res.snapshot);
          S.relSelected.clear();
          closeModal($('#smRelMarkModal'));
          await loadReleaseCenter(false);
          toast(archiveToVersion && batchVal
            ? `已标记 ${res?.count || 0} 项发布到生产，并归档结论到 ${batchVal}`
            : `已标记 ${res?.count || 0} 项发布到生产`);
        } catch (err) {
          toast('标记发布失败：' + errMsg(err));
        }
      }, '标记中…');
      return true;
    }
    const revertBtn = target.closest('[data-sm-rel-revert]');
    if (revertBtn) {
      closeReleaseFloatingMenus();
      const tid = revertBtn.dataset.smRelRevert;
      await runGuarded('relRevert:' + tid, revertBtn, async () => {
        try {
          const res = await callBackend('markTasksReleased', { taskIds: [tid], revert: true });
          if (res?.snapshot) C()?.setSnapshot?.(res.snapshot);
          await loadReleaseCenter(false);
          toast('已撤回至「待发生产」清单');
        } catch (err) {
          toast('撤回失败：' + errMsg(err));
        }
      });
      return true;
    }
    const unstageBtn = target.closest('[data-sm-rel-unstage]');
    if (unstageBtn) {
      closeReleaseFloatingMenus();
      const tid = unstageBtn.dataset.smRelUnstage;
      await runGuarded('relUnstage:' + tid, unstageBtn, async () => {
        try {
          const res = await callBackend('stageTaskRelease', { taskId: tid, stage: '', lean: true });
          applyLeanRes(res);
          S.relSelected.delete(tid);
          await loadReleaseCenter(false);
          toast('已从待发布清单移出');
        } catch (err) {
          toast('移出失败：' + errMsg(err));
        }
      });
      return true;
    }
    return false;
  }

  window.StarHelmSmart = {
    init,
    updateActivityBellBadge,
    toggleActivityPopover,
    renderActivityPopover,
    openEnhancedCommandPalette,
    openQuickCapture,
    addQuickCaptureFiles,
    addQuickCaptureFilePaths,
    renderSwimlanePanel,
    renderReleaseCenterPanel,
    renderReleasePipelineTaskBar,
    patchReleasePipelineTaskBarInPlace,
    loadReleaseCenter,
    closeReleaseExtractPopover,
    handleReleaseManifestFiles,
    handleReleaseManifestFilePaths,
    onSnapshotUpdated,
    renderInboxSmartStrip,
    renderPreflightSmartSlot,
    loadPreflightReport,
    collectPreflightExtras,
    openTaskSplitModal,
    closeTaskSplitModal,
    onSplitHandoffMdChanged,
    toggleSplitHandoffSourceMode,
    isSplitHandoffSourceMode,
    addSplitFilePaths,
    renderSplitChildrenSection,
    renderSplitWorkbenchPanel,
    preloadSplit,
    onSplitPanelActivate,
    onSplitJobsEvent,
    getSplitJobList,
    getSplitJobForTask,
    renderCheckpointAdvisorSlot,
    loadCheckpointAdvice,
    renderReviewWorkbench,
    renderReviewWorkbenchTrigger,
    openReviewWorkbenchModal,
    refreshReviewWorkbenchModal,
    openInlineDiffModal,
    openRollbackModal,
    openBatchCloseModal,
    renderQualityRadarSlot,
    loadQualityRadar,
    openWorktreeCleanModal,
    openOnboardingWizard,
    refreshOnboardingIfOpen,
    onSettingsModalClosed,
    renderAutomationTemplatesSlot,
    loadAutomationTemplates,
  };

  if (window.StarHelmCore) init();
})();
