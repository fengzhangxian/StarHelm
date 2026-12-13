// StarHelm Optional Plugin Module: Yunxiao Code Review Workspace
// Cleanly decoupled from core app.js — registers into PANEL_REGISTRY (group: 'plugin')
// and renders its own master-detail workspace + Settings pane.
(() => {
  'use strict';

  const C = () => window.StarHelmCore;
  const esc = s => (C()?.esc ? C().esc(s) : String(s ?? '').replace(/[&<>"']/g, m => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[m])));

  const DIFF_INITIAL_LINES = 900;

  const S = {
    loaded: false,
    loading: false,
    syncing: false,
    submitting: false,
    items: [],
    stats: null,
    selectedId: '',
    filter: 'all', // all | pending | active | issues | passed
    search: '',
    searchComposing: false,
    detailTab: 'review', // review | diff | history
    commentFormatOverride: {}, // id -> inline_and_summary | global_only
    triggerOpen: false,
    triggerInput: '',
    rerunOpen: false,
    rerunHint: '',
    menuOpenId: '',
    editingFindingId: '',
    draftSaveTimers: {},
    dirtyDrafts: {}, // id -> { summary, findings }
    diffCache: {},   // cacheKey -> diffPreview string
    diffLoadingKey: '',
    diffExpanded: {}, // id -> true when showing > DIFF_INITIAL_LINES
    pendingDiffJump: null, // { filePath, line }
    eventDebounceTimer: null,
  };

  const STATUS_META = {
    queued:           { label: '排队中',   tone: 'muted',  spin: false },
    reviewing:        { label: '评审中',   tone: 'accent', spin: true  },
    awaiting_confirm: { label: '待确认',   tone: 'warn',   spin: false },
    draft_saved:      { label: '云效草稿', tone: 'warn',   spin: false },
    passed:           { label: '已通过',   tone: 'ok',     spin: false },
    commented:        { label: '已提意见', tone: 'info',   spin: false },
    rejected:         { label: '未通过',   tone: 'err',    spin: false },
    manual_taken:     { label: '已人工审', tone: 'muted',  spin: false },
    skipped:          { label: '已忽略',   tone: 'muted',  spin: false },
    closed:           { label: '已关闭',   tone: 'muted',  spin: false },
    failed:           { label: '评审失败', tone: 'err',    spin: false },
  };

  const WRITEBACK_MODES = [
    { id: 'local_only', title: '仅本地报告（推荐试跑）', desc: '只生成评审结果与可编辑草稿，由你确认后一键回写云效' },
    { id: 'draft',      title: '云效草稿模式',           desc: '有问题自动写入云效草稿评论（仅自己可见），确认后正式发布' },
    { id: 'semi_auto',  title: '半自动通过',             desc: '低风险且无问题自动 PASS；发现问题或命中高风险护栏时待你确认' },
    { id: 'full_auto',  title: '全自动回写',             desc: '无问题自动 PASS；发现问题自动按下方策略发评论或打回' },
  ];

  function isPanelActive() {
    return C()?.ui?.activePanel === 'codereview';
  }

  function diffCacheKey(item) {
    if (!item?.id) return '';
    return `${item.id}:${item.reviewRound || 0}:${item.reviewedPatchSetId || ''}:${item.headCommitSha || ''}`;
  }

  function getCachedDiff(item) {
    if (!item) return null;
    if (item.diffPreview && String(item.diffPreview).trim()) return item.diffPreview;
    const key = diffCacheKey(item);
    return Object.prototype.hasOwnProperty.call(S.diffCache, key) ? S.diffCache[key] : null;
  }

  function relTime(iso) {
    if (!iso) return '';
    const t = Date.parse(iso);
    if (!Number.isFinite(t)) return '';
    const diff = Math.max(0, Math.floor((Date.now() - t) / 1000));
    if (diff < 60) return '刚刚';
    if (diff < 3600) return `${Math.floor(diff / 60)} 分钟前`;
    if (diff < 86400) return `${Math.floor(diff / 3600)} 小时前`;
    return `${Math.floor(diff / 86400)} 天前`;
  }

  function fmtDur(ms) {
    const n = Number(ms || 0);
    if (n <= 0) return '';
    if (n < 1000) return `${n}ms`;
    const s = n / 1000;
    return s < 60 ? `${s.toFixed(1)}s` : `${Math.floor(s / 60)}m${Math.round(s % 60)}s`;
  }

  function mergeItemsPreservingDrafts(incoming) {
    const list = Array.isArray(incoming) ? incoming : [];
    return list.map(it => {
      const dirty = S.dirtyDrafts[it.id];
      if (!dirty) return it;
      return {
        ...it,
        summary: dirty.summary,
        findings: dirty.findings,
      };
    });
  }

  function getSelectedItem() {
    if (!S.items.length) return null;
    if (S.selectedId) {
      const hit = S.items.find(x => x.id === S.selectedId);
      if (hit) return hit;
    }
    return filteredItems()[0] || S.items[0] || null;
  }

  function filteredItems() {
    const q = String(S.search || '').trim().toLowerCase();
    return S.items.filter(it => {
      if (S.filter === 'pending' && !['awaiting_confirm', 'draft_saved', 'failed'].includes(it.status)) return false;
      if (S.filter === 'active' && !['queued', 'reviewing'].includes(it.status)) return false;
      if (S.filter === 'issues' && !(it.verdict === 'issues' || ['commented', 'rejected'].includes(it.status))) return false;
      if (S.filter === 'passed' && it.status !== 'passed') return false;
      if (q) {
        const hay = `${it.repoName || ''} #${it.localId || ''} ${it.title || ''} ${it.authorName || ''} ${it.sourceBranch || ''} ${it.targetBranch || ''} ${it.linkedWorkitemSerial || ''}`.toLowerCase();
        if (!hay.includes(q)) return false;
      }
      return true;
    });
  }

  async function ensureDiffLoaded(item) {
    if (!item?.id) return;
    const key = diffCacheKey(item);
    if (getCachedDiff(item) !== null) return;
    if (S.diffLoadingKey === key) return;
    S.diffLoadingKey = key;
    updateDetailDOM();
    try {
      const res = await C()?.callBackend?.('getCodeReview', { id: item.id });
      const full = res?.item;
      const text = typeof full?.diffPreview === 'string' ? full.diffPreview : '';
      S.diffCache[key] = text;
    } catch (_) {
      S.diffCache[key] = '';
    } finally {
      if (S.diffLoadingKey === key) S.diffLoadingKey = '';
      if (isPanelActive() && S.detailTab === 'diff' && S.selectedId === item.id) {
        updateDetailDOM();
        flushPendingDiffJump();
      }
    }
  }

  function flushPendingDiffJump() {
    const req = S.pendingDiffJump;
    if (!req || S.detailTab !== 'diff') return;
    const box = document.querySelector('.cr-diff-box');
    if (!box) return;
    S.pendingDiffJump = null;

    const normFile = String(req.filePath || '').replace(/\\/g, '/').toLowerCase();
    const targetLine = Number(req.line || 0);
    let targetEl = null;

    if (normFile) {
      const headers = [...box.querySelectorAll('.cr-diff-file-hd')];
      const matchedHd = headers.find(hd => {
        const p = String(hd.dataset.crDiffFile || '').replace(/\\/g, '/').toLowerCase();
        return p === normFile || p.endsWith('/' + normFile) || normFile.endsWith('/' + p);
      });
      if (matchedHd) {
        targetEl = matchedHd;
        if (targetLine > 0) {
          let cur = matchedHd.nextElementSibling;
          while (cur && !cur.classList.contains('cr-diff-file-hd')) {
            if (Number(cur.dataset.crDiffLine || 0) === targetLine) {
              targetEl = cur;
              break;
            }
            cur = cur.nextElementSibling;
          }
        }
      }
    }
    if (targetEl) {
      targetEl.scrollIntoView({ behavior: 'smooth', block: 'center' });
      if (targetEl.classList.contains('cr-diff-line')) {
        targetEl.classList.add('is-jump-hi');
        setTimeout(() => targetEl.classList.remove('is-jump-hi'), 2400);
      }
    }
  }

  async function loadReviews(force = false) {
    const core = C();
    if (!core?.callBackend) return;
    if (S.loading && !force) return;
    S.loading = true;
    try {
      const res = await core.callBackend('listCodeReviews', {});
      S.items = mergeItemsPreservingDrafts(res?.items);
      S.stats = res?.stats || S.stats;
      S.loaded = true;
      if (!S.selectedId && S.items.length) {
        S.selectedId = S.items[0].id;
      } else if (S.selectedId && !S.items.some(x => x.id === S.selectedId)) {
        S.selectedId = S.items[0]?.id || '';
      }
    } catch (err) {
      if (force) core.toast?.('加载代码评审失败：' + (err?.message || err), 'warn');
    } finally {
      S.loading = false;
      rerenderIfActive(false);
    }
  }

  async function syncReviews() {
    const core = C();
    if (!core?.callBackend || S.syncing) return;
    S.syncing = true;
    rerenderIfActive(true);
    try {
      const res = await core.callBackend('syncCodeReviews', {});
      S.items = mergeItemsPreservingDrafts(res?.items || S.items);
      S.stats = res?.stats || S.stats;
      S.loaded = true;
      if (!S.selectedId && S.items.length) S.selectedId = S.items[0].id;
      core.toast?.('已完成云效待评审 MR 同步');
    } catch (err) {
      core.toast?.('同步 MR 失败：' + (err?.message || err), 'warn');
    } finally {
      S.syncing = false;
      rerenderIfActive(true);
    }
  }

  async function triggerManualMR() {
    const core = C();
    const raw = String(S.triggerInput || '').trim();
    if (!raw) {
      core?.toast?.('请输入云效 MR 链接或「仓库名 #编号」（如 bffoona #245）', 'warn');
      return;
    }
    try {
      const res = await core.callBackend('triggerCodeReview', { input: raw });
      if (Array.isArray(res?.items)) S.items = mergeItemsPreservingDrafts(res.items);
      if (res?.stats) S.stats = res.stats;
      if (res?.item?.id) S.selectedId = res.item.id;
      S.triggerOpen = false;
      S.triggerInput = '';
      S.detailTab = 'review';
      core.toast?.(`已加入评审队列：${res?.item?.displayTitle || raw}`);
      rerenderIfActive(true);
    } catch (err) {
      core?.toast?.('发起评审失败：' + (err?.message || err), 'warn');
    }
  }

  function scheduleDraftSave(item) {
    if (!item?.id) return;
    const id = item.id;
    S.dirtyDrafts[id] = { summary: item.summary || '', findings: item.findings || [] };
    clearTimeout(S.draftSaveTimers[id]);
    S.draftSaveTimers[id] = setTimeout(async () => {
      await flushDraftSave(id);
    }, 500);
  }

  async function flushDraftSave(id) {
    clearTimeout(S.draftSaveTimers[id]);
    delete S.draftSaveTimers[id];
    const dirty = S.dirtyDrafts[id];
    if (!dirty) return;
    try {
      await C()?.callBackend?.('saveCodeReviewDraft', {
        id,
        summary: dirty.summary,
        findings: dirty.findings,
      });
    } catch (_) {
    } finally {
      if (S.dirtyDrafts[id] === dirty) {
        delete S.dirtyDrafts[id];
      }
    }
  }

  async function submitReview(item, opinion, asDraft = false) {
    const core = C();
    if (!item?.id || S.submitting) return;
    clearTimeout(S.draftSaveTimers[item.id]);
    delete S.draftSaveTimers[item.id];
    delete S.dirtyDrafts[item.id];
    S.submitting = true;
    updateDetailDOM();
    const cfgFmt = core?.ui?.snap?.settings?.codeReview?.commentFormat || 'inline_and_summary';
    const fmt = S.commentFormatOverride[item.id] || cfgFmt;
    try {
      const res = await core.callBackend('submitCodeReview', {
        id: item.id,
        opinion,
        summary: item.summary || '',
        findings: item.findings || [],
        commentFormat: fmt,
        asDraft: Boolean(asDraft),
      });
      if (Array.isArray(res?.items)) S.items = mergeItemsPreservingDrafts(res.items);
      if (res?.stats) S.stats = res.stats;
      const msg = asDraft
        ? '已保存草稿评论到云效'
        : (opinion === 'PASS' ? '已提交云效评审通过（PASS）' : (opinion === 'NOT_PASS' ? '已提交云效不通过（NOT_PASS）' : '已发布评审意见到云效'));
      core.toast?.(msg);
    } catch (err) {
      core.toast?.('回写云效失败：' + (err?.message || err), 'warn');
    } finally {
      S.submitting = false;
      rerenderIfActive(true);
    }
  }

  function renderDiffViewerHTML(item, diffText) {
    const key = diffCacheKey(item);
    if (diffText === null) {
      if (S.diffLoadingKey === key) {
        return '<div class="cr-empty-sub">正在加载完整 Diff…</div>';
      }
      return '<div class="cr-empty-sub">正在准备 Diff…</div>';
    }
    if (!String(diffText).trim()) {
      return '<div class="cr-empty-sub">暂无 Diff 预览内容</div>';
    }
    const allLines = String(diffText).split('\n');
    const expanded = Boolean(S.diffExpanded[item.id]);
    const cap = expanded ? allLines.length : Math.min(allLines.length, DIFF_INITIAL_LINES);
    const out = [];
    for (let i = 0; i < cap; i++) {
      const ln = allLines[i];
      if (ln.startsWith('=== FILE:')) {
        const rawLabel = ln.replace(/^=== FILE:\s*/, '').replace(/\s*===$/, '');
        const cleanFile = rawLabel.replace(/\s*\(\+\d+\s*\/\s*-\d+\)\s*$/, '').trim();
        out.push(`<div class="cr-diff-file-hd" data-cr-diff-file="${esc(cleanFile)}">${esc(rawLabel)}</div>`);
        continue;
      }
      if (ln.startsWith('@@')) {
        out.push(`<div class="cr-diff-line is-hunk">${esc(ln)}</div>`);
        continue;
      }
      const m = /^L(\d+):\s?(.*)$/.exec(ln);
      if (m) {
        const lineNo = m[1];
        const code = m[2];
        const cls = code.startsWith('+') ? ' is-add' : (code.startsWith('-') ? ' is-del' : '');
        out.push(`<div class="cr-diff-line${cls}" data-cr-diff-line="${lineNo}"><span class="cr-diff-ln">${lineNo}</span><span class="cr-diff-code">${esc(code)}</span></div>`);
      } else if (/^\s+-/.test(ln) || ln.startsWith('-')) {
        const trimmed = ln.replace(/^\s{1,7}(?=-)/, '');
        out.push(`<div class="cr-diff-line is-del"><span class="cr-diff-ln"></span><span class="cr-diff-code">${esc(trimmed)}</span></div>`);
      } else if (ln.startsWith('+')) {
        out.push(`<div class="cr-diff-line is-add"><span class="cr-diff-ln"></span><span class="cr-diff-code">${esc(ln)}</span></div>`);
      } else {
        out.push(`<div class="cr-diff-line"><span class="cr-diff-ln"></span><span class="cr-diff-code">${esc(ln)}</span></div>`);
      }
    }
    if (allLines.length > cap) {
      out.push(`<div class="cr-diff-more"><button type="button" class="btn" data-cr-expand-diff="${esc(item.id)}">展开剩余 ${allLines.length - cap} 行 Diff</button></div>`);
    }
    return `<div class="cr-diff-box">${out.join('')}</div>`;
  }

  function renderDetailHTML(item) {
    const core = C();
    if (!item) {
      return `
        <div class="cr-empty-stage">
          <div class="cr-empty-ico" aria-hidden="true">
            <svg width="28" height="28" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><circle cx="18" cy="18" r="3"/><circle cx="6" cy="6" r="3"/><path d="M13 6h3a2 2 0 0 1 2 2v7"/><line x1="6" y1="9" x2="6" y2="21"/></svg>
          </div>
          <div class="cr-empty-title">${S.items.length ? '选择一条 MR 查看评审详情' : '暂无代码评审记录'}</div>
          <div class="cr-empty-actions">
            <button type="button" class="btn primary" data-cr-open-trigger="1">+ 手动评审 MR</button>
            <button type="button" class="btn" data-cr-sync="1">${S.syncing ? '同步中…' : '同步指派给我的 MR'}</button>
          </div>
        </div>`;
    }

    const sm = STATUS_META[item.status] || { label: item.status || '未知', tone: 'muted' };
    const cfgCR = core?.ui?.snap?.settings?.codeReview || {};
    const curFmt = S.commentFormatOverride[item.id] || cfgCR.commentFormat || 'inline_and_summary';
    const findings = Array.isArray(item.findings) ? item.findings : [];
    const includedCnt = findings.filter(f => f.included !== false).length;
    const blockerCnt = findings.filter(f => f.included !== false && f.severity === 'blocker').length;
    const isWorking = item.status === 'queued' || item.status === 'reviewing';
    const canSubmit = !isWorking && item.status !== 'closed' && item.status !== 'passed';
    const shortSha = item.headCommitSha ? String(item.headCommitSha).slice(0, 7) : '';

    const primaryActionHtml = (() => {
      if (isWorking) {
        return `<span class="cr-pill is-accent"><span class="cr-spin-dot"></span>${item.status === 'reviewing' ? 'AI 正在只读分析改动…' : '等待空闲评审槽位…'}</span>`;
      }
      if (!canSubmit) {
        return `<button type="button" class="btn" data-cr-toggle-rerun="1">重新评审</button>`;
      }
      const hasIssues = includedCnt > 0;
      const preferNotPass = cfgCR.issueAction === 'not_pass' && blockerCnt > 0;
      if (item.status === 'draft_saved') {
        return `
          <button type="button" class="btn primary" data-cr-submit="${preferNotPass ? 'NOT_PASS' : (hasIssues ? 'COMMENT_ONLY' : 'PASS')}"${S.submitting ? ' disabled' : ''}>${S.submitting ? '提交中…' : (hasIssues ? '正式发布草稿' : '确认通过 (PASS)')}</button>
          <button type="button" class="btn" data-cr-submit="PASS"${S.submitting ? ' disabled' : ''}>直接通过</button>
          <button type="button" class="btn" data-cr-toggle-rerun="1">重评</button>`;
      }
      if (!hasIssues) {
        return `
          <button type="button" class="btn primary" data-cr-submit="PASS"${S.submitting ? ' disabled' : ''}>${S.submitting ? '提交中…' : '通过 (PASS)'}</button>
          <button type="button" class="btn" data-cr-submit="COMMENT_ONLY"${S.submitting ? ' disabled' : ''}>仅发评论</button>
          <button type="button" class="btn" data-cr-toggle-rerun="1">重评</button>`;
      }
      return `
        <button type="button" class="btn primary" data-cr-submit="${preferNotPass ? 'NOT_PASS' : 'COMMENT_ONLY'}"${S.submitting ? ' disabled' : ''}>${S.submitting ? '提交中…' : (preferNotPass ? `不通过 (${includedCnt})` : `发布意见 (${includedCnt})`)}</button>
        <button type="button" class="btn" data-cr-submit="PASS"${S.submitting ? ' disabled' : ''}>直接通过</button>
        <button type="button" class="btn" data-cr-toggle-rerun="1">重评</button>`;
    })();

    const moreMenuHtml = S.menuOpenId === item.id ? `
      <div class="cr-more-menu" role="menu">
        ${canSubmit ? `<button type="button" data-cr-submit-draft="1">存为云效草稿</button>` : ''}
        ${canSubmit ? `<button type="button" data-cr-submit="NOT_PASS">提交不通过 (NOT_PASS)</button>` : ''}
        <button type="button" data-cr-dismiss="${esc(item.id)}">忽略此 MR</button>
        <button type="button" class="is-danger" data-cr-delete="${esc(item.id)}">删除本地记录</button>
      </div>` : '';

    const rerunBarHtml = S.rerunOpen ? `
      <div class="cr-rerun-bar">
        <input type="text" class="native-input" id="crRerunInput" value="${esc(S.rerunHint)}" placeholder="补充本次重评关注点（可选，如：重点核对空指针和事务边界）" />
        <button type="button" class="btn primary" data-cr-confirm-rerun="${esc(item.id)}">开始重评</button>
        <button type="button" class="btn" data-cr-toggle-rerun="1">取消</button>
      </div>` : '';

    const riskStripHtml = item.highRisk && Array.isArray(item.riskFlags) && item.riskFlags.length ? `
      <div class="cr-risk-strip">
        <span class="cr-risk-ico">⚠</span>
        <div class="cr-risk-chips">
          ${item.riskFlags.map(rf => `<span class="cr-risk-chip">${esc(rf)}</span>`).join('')}
        </div>
      </div>` : '';

    const errorStripHtml = item.status === 'failed' && item.errorMsg ? `
      <div class="cr-err-strip">
        <span>⚠ ${esc(item.errorMsg)}</span>
        <button type="button" class="btn sm-mini-btn" data-cr-confirm-rerun="${esc(item.id)}">立即重试</button>
      </div>` : '';

    let tabBodyHtml = '';
    if (S.detailTab === 'diff') {
      const files = Array.isArray(item.files) ? item.files : [];
      const diffText = getCachedDiff(item);
      tabBodyHtml = `
        ${files.length ? `<div class="cr-files-pills">
          ${files.map(f => `<button type="button" class="cr-file-pill" data-cr-jump-file="${esc(f.path)}" title="跳转到 ${esc(f.path)}"><span class="cr-file-name">${esc(f.path)}</span><span class="cr-stat-add">+${f.added || 0}</span><span class="cr-stat-del">-${f.deletedLines || 0}</span></button>`).join('')}
        </div>` : ''}
        ${renderDiffViewerHTML(item, diffText)}`;
    } else if (S.detailTab === 'history') {
      const hist = Array.isArray(item.history) ? [...item.history].reverse() : [];
      tabBodyHtml = hist.length
        ? `<div class="cr-hist-list">
            ${hist.map(h => `
              <div class="cr-hist-card">
                <div class="cr-hist-hd">
                  <strong>第 ${h.round} 轮</strong>
                  ${h.commitSha ? `<span class="cr-mono-chip">${esc(String(h.commitSha).slice(0, 7))}</span>` : ''}
                  <span class="cr-pill ${h.verdict === 'pass' ? 'is-ok' : 'is-warn'}">${h.verdict === 'pass' ? '通过' : `${(h.findings || []).length} 处问题`}</span>
                  ${h.submittedAs ? `<span class="cr-pill is-muted">${esc(h.submittedAs)}</span>` : ''}
                  <span class="cr-muted" style="margin-left:auto">${esc(relTime(h.reviewedAt))}</span>
                </div>
                <div class="cr-hist-sum">${esc(h.summary || '')}</div>
              </div>`).join('')}
          </div>`
        : '<div class="cr-empty-sub">当前为第 1 轮评审，尚无历史轮次</div>';
    } else {
      const findingsHtml = findings.length
        ? `<div class="cr-findings-list">
            ${findings.map((f, fIdx) => {
              const inc = f.included !== false;
              const isBlocker = f.severity === 'blocker';
              const isEdit = S.editingFindingId === f.id;
              const locTxt = f.filePath ? `${f.filePath}${f.line > 0 ? ':' + f.line : ''}` : '全局';
              return `
              <div class="cr-finding-card${inc ? '' : ' is-excluded'}${isBlocker ? ' is-blocker' : ''}">
                <div class="cr-finding-hd">
                  <label class="cr-chk-wrap" title="勾选后将随评审一起提交到云效">
                    <input type="checkbox" data-cr-toggle-finding="${fIdx}"${inc ? ' checked' : ''}${isWorking ? ' disabled' : ''} />
                  </label>
                  <span class="cr-sev-pill ${isBlocker ? 'is-blocker' : 'is-sug'}">${isBlocker ? '需修改' : '建议'}</span>
                  ${f.filePath
                    ? `<code class="cr-loc-chip" title="点击定位到变更 Diff" data-cr-jump-finding="${fIdx}">${esc(locTxt)}</code><button type="button" class="cr-copy-mini" title="复制位置" data-cr-copy-loc="${esc(locTxt)}">复制</button>`
                    : `<code class="cr-loc-chip">${esc(locTxt)}</code>`}
                  ${curFmt === 'inline_and_summary'
                    ? (f.inlineValid
                      ? '<span class="cr-anchor-tag is-inline">行内评论</span>'
                      : '<span class="cr-anchor-tag is-global" title="行号不在变更 hunk 内，提交时将自动合并进全局总结">合并至全局</span>')
                    : ''}
                  ${f.published ? '<span class="cr-anchor-tag is-ok">已发</span>' : (f.isDraft ? '<span class="cr-anchor-tag is-draft">草稿</span>' : '')}
                  <div class="cr-finding-acts">
                    <button type="button" class="cr-link-btn" data-cr-edit-finding="${esc(f.id)}">${isEdit ? '完成' : '编辑'}</button>
                    <button type="button" class="cr-link-btn" data-cr-ignore-rule="${fIdx}" title="把这类问题记入当前仓库忽略规则，后续评审不再报">忽略此类</button>
                  </div>
                </div>
                ${isEdit ? `
                  <div class="cr-finding-edit">
                    <input type="text" class="native-input" data-cr-f-field="title" data-cr-f-idx="${fIdx}" value="${esc(f.title || '')}" placeholder="问题标题" />
                    <textarea class="native-ta" rows="2" data-cr-f-field="detail" data-cr-f-idx="${fIdx}" placeholder="问题描述">${esc(f.detail || '')}</textarea>
                    <input type="text" class="native-input" data-cr-f-field="suggestion" data-cr-f-idx="${fIdx}" value="${esc(f.suggestion || '')}" placeholder="改法建议（可选）" />
                  </div>` : `
                  <div class="cr-finding-body">
                    <div class="cr-finding-title">${esc(f.title || '')}</div>
                    ${f.detail && f.detail !== f.title ? `<div class="cr-finding-detail">${esc(f.detail)}</div>` : ''}
                    ${f.suggestion ? `<div class="cr-finding-sug"><strong>改法：</strong>${esc(f.suggestion)}</div>` : ''}
                  </div>`}
              </div>`;
            }).join('')}
          </div>`
        : (!isWorking && item.verdict === 'pass'
          ? `<div class="cr-pass-card"><span class="cr-pass-ico">✓</span><div><strong>未发现需要修改的实质问题</strong>${item.highRisk ? '<span class="cr-muted" style="margin-left:8px">命中高风险护栏，请人工确认后通过</span>' : ''}</div></div>`
          : (isWorking ? '' : '<div class="cr-empty-sub">暂无具体问题条目</div>'));

      tabBodyHtml = `
        <div class="cr-summary-card">
          <div class="cr-summary-hd">
            <span class="cr-section-lbl">云效评审意见（可修改）</span>
            <div class="cr-fmt-seg" role="tablist">
              <button type="button" class="${curFmt === 'inline_and_summary' ? 'active' : ''}" data-cr-fmt="inline_and_summary">行内 + 总结</button>
              <button type="button" class="${curFmt === 'global_only' ? 'active' : ''}" data-cr-fmt="global_only">仅全局评论</button>
            </div>
          </div>
          <textarea class="native-ta cr-summary-ta" id="crSummaryTa" rows="3" data-cr-summary="${esc(item.id)}" placeholder="${isWorking ? '正在生成自然评审意见…' : '编辑将提交到云效的评审意见'}"${isWorking ? ' disabled' : ''}>${esc(item.summary || '')}</textarea>
          ${item.writebackNote ? `<div class="cr-wb-note">${esc(item.writebackNote)}</div>` : ''}
        </div>
        <div class="cr-findings-sec">
          <div class="cr-findings-sec-hd">
            <span class="cr-section-lbl">问题明细${findings.length ? ` (${includedCnt}/${findings.length})` : ''}</span>
          </div>
          ${findingsHtml}
        </div>`;
    }

    return `
      <div class="cr-detail-wrap">
        <div class="cr-detail-hd">
          <div class="cr-detail-meta-row">
            <span class="cr-repo-chip">${esc(item.repoName || item.repoId)}</span>
            <span class="cr-mono-chip">#${esc(item.localId)}</span>
            <span class="cr-pill is-${sm.tone}">${sm.spin ? '<span class="cr-spin-dot"></span>' : ''}${esc(sm.label)}</span>
            ${item.sourceBranch || item.targetBranch ? `<span class="cr-branch-chip" title="${esc((item.sourceBranch || '?') + ' → ' + (item.targetBranch || '?'))}">${esc(item.sourceBranch || '?')} → ${esc(item.targetBranch || '?')}</span>` : ''}
            ${shortSha ? `<span class="cr-mono-chip" title="PatchSet 版本">${item.patchSetCount ? `v${item.patchSetCount} · ` : ''}${esc(shortSha)}</span>` : ''}
            ${item.linkedWorkitemSerial ? `<span class="cr-mono-chip">${esc(item.linkedWorkitemSerial)}</span>` : ''}
            ${item.url ? `<button type="button" class="cr-ext-link" data-cr-open-url="${esc(item.url)}">云效打开 ↗</button>` : ''}
          </div>
          <h3 class="cr-detail-title">${esc(item.title || item.displayTitle)}</h3>
          <div class="cr-detail-sub-row">
            <span>提交人：<strong>${esc(item.authorName || '未知')}</strong></span>
            <span>${item.changedFiles || 0} 个文件 · <em class="cr-stat-add">+${item.addedLines || 0}</em> <em class="cr-stat-del">-${item.deletedLines || 0}</em></span>
            ${item.engine ? `<span>${esc(item.engine)}${item.inspectedLocalRepo ? ` · 已查本地 ${esc(item.inspectedLocalRepo)}` : ''}${item.durationMs ? ` · ${fmtDur(item.durationMs)}` : ''}</span>` : ''}
            ${item.lastReviewedAt ? `<span>更新于 ${esc(relTime(item.lastReviewedAt))}</span>` : ''}
          </div>
          <div class="cr-action-bar">
            <div class="cr-action-left">${primaryActionHtml}</div>
            <div class="cr-action-right">
              <div class="cr-more-wrap">
                <button type="button" class="icon-btn" data-cr-more="${esc(item.id)}" title="更多操作">···</button>
                ${moreMenuHtml}
              </div>
            </div>
          </div>
          ${rerunBarHtml}
          ${riskStripHtml}
          ${errorStripHtml}
        </div>
        <div class="cr-detail-tabs">
          <button type="button" class="${S.detailTab === 'review' ? 'active' : ''}" data-cr-tab="review">评审意见${findings.length ? ` (${findings.length})` : ''}</button>
          <button type="button" class="${S.detailTab === 'diff' ? 'active' : ''}" data-cr-tab="diff">变更 Diff${item.changedFiles ? ` (${item.changedFiles})` : ''}</button>
          <button type="button" class="${S.detailTab === 'history' ? 'active' : ''}" data-cr-tab="history">历史轮次${(item.history || []).length ? ` (${item.history.length})` : ''}</button>
        </div>
        <div class="cr-detail-body">${tabBodyHtml}</div>
      </div>`;
  }

  function renderListCardsHTML(list, sel) {
    if (!list.length) {
      return `<div class="cr-list-empty">${S.loading ? '正在加载评审记录…' : '当前筛选下没有 MR'}</div>`;
    }
    return list.map(it => {
      const sm = STATUS_META[it.status] || { label: it.status, tone: 'muted' };
      const active = sel && sel.id === it.id;
      const fCnt = (it.findings || []).length;
      return `
      <div class="cr-card${active ? ' active' : ''}" data-cr-select="${esc(it.id)}" role="button" tabindex="0">
        <div class="cr-card-top">
          <span class="cr-repo-chip">${esc(it.repoName || it.repoId)}</span>
          <span class="cr-mono-chip">#${esc(it.localId)}</span>
          <span class="cr-pill is-${sm.tone}" style="margin-left:auto">${sm.spin ? '<span class="cr-spin-dot"></span>' : ''}${esc(sm.label)}</span>
        </div>
        <div class="cr-card-title">${esc(it.title || it.displayTitle)}</div>
        <div class="cr-card-meta">
          <span>${esc(it.authorName || '')}</span>
          ${it.targetBranch ? `<span>→ ${esc(it.targetBranch)}</span>` : ''}
          ${fCnt > 0 ? `<span class="cr-card-issues">${fCnt} 问题</span>` : ''}
          <span style="margin-left:auto">${esc(relTime(it.updatedAt || it.mrUpdatedAt))}</span>
        </div>
      </div>`;
    }).join('');
  }

  function computeCounts() {
    return {
      all: S.items.length,
      pending: S.items.filter(x => ['awaiting_confirm', 'draft_saved', 'failed'].includes(x.status)).length,
      active: S.items.filter(x => ['queued', 'reviewing'].includes(x.status)).length,
      issues: S.items.filter(x => x.verdict === 'issues' || ['commented', 'rejected'].includes(x.status)).length,
      passed: S.items.filter(x => x.status === 'passed').length,
    };
  }

  function renderFilterRowHTML(counts) {
    return [
      ['all', '全部'],
      ['pending', '待确认'],
      ['active', '进行中'],
      ['issues', '有问题'],
      ['passed', '已通过'],
    ].map(([k, lbl]) => `<button type="button" class="cr-filter-chip${S.filter === k ? ' active' : ''}" data-cr-filter="${k}">${lbl}${counts[k] > 0 ? ` <span>${counts[k]}</span>` : ''}</button>`).join('');
  }

  function updateListDOM() {
    const stage = document.getElementById('mainStage');
    if (!stage || !stage.querySelector('.cr-shell')) {
      rerenderIfActive(true);
      return;
    }
    const list = filteredItems();
    const sel = getSelectedItem();
    if (sel && sel.id !== S.selectedId) S.selectedId = sel.id;
    const filterRow = stage.querySelector('.cr-filter-row');
    if (filterRow) filterRow.innerHTML = renderFilterRowHTML(computeCounts());
    const listScroll = stage.querySelector('.cr-list-scroll');
    if (listScroll) listScroll.innerHTML = renderListCardsHTML(list, sel);
  }

  function updateDetailDOM() {
    const stage = document.getElementById('mainStage');
    if (!stage || !stage.querySelector('.cr-shell')) {
      rerenderIfActive(true);
      return;
    }
    const sel = getSelectedItem();
    const detailCol = stage.querySelector('.cr-detail-col');
    if (detailCol) {
      const prevBody = detailCol.querySelector('.cr-detail-body');
      const prevScroll = prevBody ? prevBody.scrollTop : 0;
      detailCol.innerHTML = renderDetailHTML(sel);
      const nextBody = detailCol.querySelector('.cr-detail-body');
      if (nextBody && prevScroll > 0) nextBody.scrollTop = prevScroll;
    }
    // Sync active card highlight without disturbing list scroll position
    stage.querySelectorAll('.cr-card').forEach(el => {
      el.classList.toggle('active', Boolean(sel && el.dataset.crSelect === sel.id));
    });
    if (sel && S.detailTab === 'diff' && getCachedDiff(sel) === null) {
      ensureDiffLoaded(sel);
    }
  }

  function isEditingInsidePanel(stage) {
    const ae = document.activeElement;
    if (!ae || !stage || !stage.contains(ae)) return false;
    const tag = (ae.tagName || '').toUpperCase();
    return tag === 'INPUT' || tag === 'TEXTAREA';
  }

  function renderPanel(stage, snapArg, forceFull = false) {
    if (!stage) return;
    const core = C();
    const snap = snapArg || core?.ui?.snap;
    const stats = S.stats || snap?.codeReviewStats || {};
    const cfgCR = snap?.settings?.codeReview || {};
    const maxConc = stats.maxConcurrency || cfgCR.maxConcurrency || 2;
    const runCnt = Number(stats.runningCount || 0);
    const qCnt = Number(stats.queuedCount || 0);

    // Protect active typing / Chinese IME composition from background snapshot re-renders!
    if (!forceFull && stage.querySelector('.cr-shell') && isEditingInsidePanel(stage)) {
      const concEl = stage.querySelector('.cr-conc-pill');
      if (concEl) {
        concEl.classList.toggle('is-active', runCnt > 0);
        concEl.innerHTML = `${runCnt > 0 ? '<span class="cr-spin-dot"></span>' : ''}并发 ${runCnt}/${maxConc}${qCnt > 0 ? ` · 排队 ${qCnt}` : ''}`;
      }
      return;
    }

    const prevListScroll = stage.querySelector('.cr-list-scroll')?.scrollTop || 0;
    const prevDetailScroll = stage.querySelector('.cr-detail-body')?.scrollTop || 0;
    const list = filteredItems();
    const sel = getSelectedItem();
    if (sel && sel.id !== S.selectedId) S.selectedId = sel.id;
    const counts = computeCounts();

    const localRepos = (snap?.settings?.repos || []).slice(0, 6);
    const triggerDrawerHtml = S.triggerOpen ? `
      <div class="cr-trigger-bar">
        <div class="cr-trigger-row">
          <input type="text" class="native-input" id="crTriggerInput" value="${esc(S.triggerInput)}" placeholder="粘贴云效 MR 链接，或输入 仓库名 #编号（如 bffoona #245）" />
          <button type="button" class="btn primary" data-cr-submit-trigger="1">开始评审</button>
          <button type="button" class="btn" data-cr-open-trigger="0">取消</button>
        </div>
        ${localRepos.length ? `
          <div class="cr-trigger-repos">
            ${localRepos.map(r => `<button type="button" class="cr-repo-quick" data-cr-quick-repo="${esc(r.name)}">${esc(r.name)} #</button>`).join('')}
          </div>` : ''}
      </div>` : '';

    stage.innerHTML = `
      <div class="cr-shell">
        <header class="cr-topbar">
          <div class="cr-topbar-l">
            <h2 class="cr-title">代码评审</h2>
            <span class="cr-conc-pill${runCnt > 0 ? ' is-active' : ''}" title="独立代码评审并发池（可在评审设置中调整）">
              ${runCnt > 0 ? '<span class="cr-spin-dot"></span>' : ''}并发 ${runCnt}/${maxConc}${qCnt > 0 ? ` · 排队 ${qCnt}` : ''}
            </span>
            ${stats.rateLimited ? `<span class="cr-pill is-warn">云效限流退避中</span>` : (stats.lastPollAt ? `<span class="cr-sync-ts">同步于 ${esc(relTime(stats.lastPollAt))}</span>` : '')}
          </div>
          <div class="cr-topbar-r">
            <button type="button" class="btn primary" data-cr-open-trigger="1">+ 手动评审</button>
            <button type="button" class="btn" data-cr-sync="1"${S.syncing ? ' disabled' : ''}>${S.syncing ? '同步中…' : '同步 MR'}</button>
            <button type="button" class="icon-btn" data-cr-open-settings="1" title="代码评审设置">
              <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 1 1-4 0v-.09A1.65 1.65 0 0 0 9 19.4a1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 1 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 1 1 0-4h.09A1.65 1.65 0 0 0 4.6 9a1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33H9a1.65 1.65 0 0 0 1-1.51V3a2 2 0 1 1 4 0v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82V9c.26.6.85 1 1.51 1H21a2 2 0 1 1 0 4h-.09c-.66 0-1.25.4-1.51 1z"/></svg>
            </button>
          </div>
        </header>
        ${triggerDrawerHtml}
        <div class="cr-workspace">
          <aside class="cr-list-col">
            <div class="cr-list-ctrl">
              <input type="text" class="native-input cr-search-inp" id="crSearchInput" value="${esc(S.search)}" placeholder="搜索仓库 / #编号 / 标题 / 提交人" />
              <div class="cr-filter-row">${renderFilterRowHTML(counts)}</div>
            </div>
            <div class="cr-list-scroll">${renderListCardsHTML(list, sel)}</div>
          </aside>
          <section class="cr-detail-col">${renderDetailHTML(sel)}</section>
        </div>
      </div>`;

    const nextList = stage.querySelector('.cr-list-scroll');
    if (nextList && prevListScroll > 0) nextList.scrollTop = prevListScroll;
    const nextDetail = stage.querySelector('.cr-detail-body');
    if (nextDetail && prevDetailScroll > 0) nextDetail.scrollTop = prevDetailScroll;

    if (S.triggerOpen) {
      const inp = stage.querySelector('#crTriggerInput');
      if (inp) { inp.focus(); inp.setSelectionRange(inp.value.length, inp.value.length); }
    }
    if (sel && S.detailTab === 'diff' && getCachedDiff(sel) === null) {
      ensureDiffLoaded(sel);
    }
  }

  function rerenderIfActive(forceFull = true) {
    if (!isPanelActive()) return;
    const stage = document.getElementById('mainStage');
    if (stage) renderPanel(stage, null, forceFull);
  }

  // --- Settings Tab Renderer & Field Capture (invoked by app.js Settings Modal) ---

  function ensureDraftCR(cfg) {
    if (!cfg.codeReview || typeof cfg.codeReview !== 'object') {
      cfg.codeReview = {
        autoPollEnabled: true,
        pollIntervalSec: 120,
        maxConcurrency: 2,
        station: '',
        subAgent: '',
        model: '',
        effort: '',
        writebackMode: 'local_only',
        issueAction: 'comment_only',
        commentFormat: 'inline_and_summary',
        passCommentTemplate: '',
        skipSelfAuthored: true,
        skipDraftOrWip: true,
        onlyAfterEnabled: true,
        lookbackHours: 24,
        protectedBranches: ['main', 'master', 'release/prod', 'prod', 'production'],
        maxAutoPassLines: 400,
        maxAutoPassFiles: 15,
        sensitivePathKeywords: ['migration', '.sql', 'auth', 'security', 'payment', 'billing', 'apollo', 'prod', 'secret', 'permission'],
        includeRepos: [],
        excludeRepos: [],
        globalRules: '',
        repoRules: {},
      };
    }
    return cfg.codeReview;
  }

  function collectSuggestedModels(readyStations, stationId, subAgentId) {
    const out = [];
    const seen = new Set();
    const push = m => {
      const v = String(m || '').trim();
      if (!v || seen.has(v)) return;
      seen.add(v);
      out.push(v);
    };
    const st = readyStations.find(s => String(s.id) === String(stationId || ''));
    if (st) {
      const subs = Array.isArray(st.subAgents) ? st.subAgents : [];
      const sub = subs.find(a => String(a.id) === String(subAgentId || '')) || subs.find(a => a.default);
      if (sub && Array.isArray(sub.availableModels)) sub.availableModels.forEach(push);
      if (Array.isArray(st.availableModels)) st.availableModels.forEach(push);
    } else {
      readyStations.forEach(s => {
        (s.availableModels || []).forEach(push);
      });
    }
    return out.slice(0, 24);
  }

  function renderSettingsTab(cfg, stations) {
    const cr = ensureDraftCR(cfg);
    const readyStations = (stations || []).filter(s => s.ready);
    const curSt = readyStations.find(s => String(s.id) === String(cr.station || ''));
    const subAgents = (curSt && Array.isArray(curSt.subAgents)) ? curSt.subAgents : [];
    const suggestedModels = collectSuggestedModels(readyStations, cr.station, cr.subAgent);
    const repoRuleEntries = Object.entries(cr.repoRules || {}).filter(([, v]) => String(v || '').trim());
    const pollOpts = [
      [60, '每 1 分钟'],
      [120, '每 2 分钟（推荐）'],
      [300, '每 5 分钟'],
      [600, '每 10 分钟'],
      [0, '仅手动同步'],
    ];

    return `
      <div class="s-pane-hd">
        <div>
          <h4>云效代码评审（可选插件）</h4>
        </div>
        <span class="s-nav-badge is-ok">并发上限 ${Number(cr.maxConcurrency || 2)}</span>
      </div>

      <div class="s-card">
        <div class="s-grid-2">
          <div class="s-field">
            <label class="cr-sw-row" style="justify-content:flex-start;gap:7px;padding-top:20px;cursor:pointer">
              <input type="checkbox" id="setCrAutoPoll"${cr.autoPollEnabled !== false ? ' checked' : ''} />
              <span>自动轮询指派给我的云效 MR</span>
            </label>
          </div>
          <div class="s-field">
            <label><span>轮询频率</span></label>
            <select class="native-sel" id="setCrPollSec">
              ${pollOpts.map(([v, l]) => `<option value="${v}"${Number(cr.pollIntervalSec ?? 120) === v ? ' selected' : ''}>${l}</option>`).join('')}
            </select>
          </div>
        </div>
        <div class="s-grid-2">
          <div class="s-field">
            <label><span>独立评审并发数（1~8，不占用开发工位槽位）</span></label>
            <input type="number" class="native-input" id="setCrMaxConc" min="1" max="8" value="${Number(cr.maxConcurrency || 2)}" />
          </div>
          <div class="s-field">
            <label><span>评审评论形式</span></label>
            <select class="native-sel" id="setCrCommentFmt">
              <option value="inline_and_summary"${(cr.commentFormat || 'inline_and_summary') === 'inline_and_summary' ? ' selected' : ''}>行内评论（精确到行）+ 全局总结</option>
              <option value="global_only"${cr.commentFormat === 'global_only' ? ' selected' : ''}>仅发一条全局评审意见</option>
            </select>
          </div>
        </div>
      </div>

      <div class="s-card" style="margin-top:12px">
        <div class="s-field">
          <label><span>自动回写尺度</span></label>
          <div class="cr-mode-grid">
            ${WRITEBACK_MODES.map(m => `
              <button type="button" class="cr-mode-card${(cr.writebackMode || 'local_only') === m.id ? ' active' : ''}" data-cr-set-wb="${m.id}">
                <strong>${esc(m.title)}</strong>
                <span>${esc(m.desc)}</span>
              </button>`).join('')}
          </div>
        </div>
        <div class="s-grid-2" style="margin-top:8px">
          <div class="s-field">
            <label><span>发现问题时的动作</span></label>
            <select class="native-sel" id="setCrIssueAct">
              <option value="comment_only"${(cr.issueAction || 'comment_only') === 'comment_only' ? ' selected' : ''}>仅发评论（不阻塞合并）</option>
              <option value="not_pass"${cr.issueAction === 'not_pass' ? ' selected' : ''}>提交不通过（NOT_PASS）</option>
            </select>
          </div>
          <div class="s-field">
            <label><span>通过口吻参考（可选）</span></label>
            <input type="text" class="native-input" id="setCrPassTpl" value="${esc(cr.passCommentTemplate || '')}" placeholder="例：改动清晰，边界和逻辑没问题，已通过。" />
          </div>
        </div>
      </div>

      <div class="s-card" style="margin-top:12px">
        <div class="${subAgents.length ? 's-grid-2' : 's-grid-3'}">
          <div class="s-field">
            <label><span>评审工位</span></label>
            <select class="native-sel" id="setCrStation">
              <option value=""${!cr.station ? ' selected' : ''}>自动选择就绪工位</option>
              ${readyStations.map(st => `<option value="${esc(st.id)}"${String(cr.station || '') === String(st.id) ? ' selected' : ''}>${esc(st.name || st.id)}</option>`).join('')}
            </select>
          </div>
          <div class="s-field">
            <label><span>模型（留空跟工位默认）</span></label>
            <input type="text" class="native-input" id="setCrModel" list="crModelDatalist" value="${esc(cr.model || '')}" placeholder="留空跟随默认，或下拉选择 / 手填" />
            <datalist id="crModelDatalist">
              ${suggestedModels.map(m => `<option value="${esc(m)}"></option>`).join('')}
            </datalist>
          </div>
          ${subAgents.length ? `</div><div class="s-grid-2" style="margin-top:10px">
          <div class="s-field">
            <label><span>宿主子体</span></label>
            <select class="native-sel" id="setCrSubAgent">
              <option value=""${!cr.subAgent ? ' selected' : ''}>跟随默认</option>
              ${subAgents.map(a => `<option value="${esc(a.id)}"${String(cr.subAgent || '') === String(a.id) ? ' selected' : ''}>${esc(a.name || a.id)}</option>`).join('')}
            </select>
          </div>` : ''}
          <div class="s-field">
            <label><span>思考深度</span></label>
            <select class="native-sel" id="setCrEffort">
              <option value=""${!cr.effort ? ' selected' : ''}>默认</option>
              <option value="low"${cr.effort === 'low' ? ' selected' : ''}>低</option>
              <option value="medium"${cr.effort === 'medium' ? ' selected' : ''}>中</option>
              <option value="high"${cr.effort === 'high' ? ' selected' : ''}>高</option>
            </select>
          </div>
        </div>
      </div>

      <div class="s-card" style="margin-top:12px">
        <div class="cr-guard-checks">
          <label class="cr-sw-row"><input type="checkbox" id="setCrSkipSelf"${cr.skipSelfAuthored !== false ? ' checked' : ''} /><span>跳过自己提的 MR</span></label>
          <label class="cr-sw-row"><input type="checkbox" id="setCrSkipWip"${cr.skipDraftOrWip !== false ? ' checked' : ''} /><span>跳过 WIP / Draft 标题</span></label>
          <label class="cr-sw-row"><input type="checkbox" id="setCrOnlyAfter"${cr.onlyAfterEnabled !== false ? ' checked' : ''} /><span>仅接启用后新更新的 MR（防扫陈年旧单）</span></label>
        </div>
        <div class="s-grid-2" style="margin-top:8px">
          <div class="s-field">
            <label><span>高风险保护分支（逗号分隔，半自动不直接 PASS）</span></label>
            <input type="text" class="native-input" id="setCrProtBranches" value="${esc((cr.protectedBranches || []).join(', '))}" />
          </div>
          <div class="s-field">
            <label><span>高风险敏感路径关键词（逗号分隔）</span></label>
            <input type="text" class="native-input" id="setCrSensPaths" value="${esc((cr.sensitivePathKeywords || []).join(', '))}" />
          </div>
        </div>
        <div class="s-grid-2">
          <div class="s-field">
            <label><span>自动 PASS 最大变更行数</span></label>
            <input type="number" class="native-input" id="setCrMaxLines" min="20" max="10000" value="${Number(cr.maxAutoPassLines || 400)}" />
          </div>
          <div class="s-field">
            <label><span>自动 PASS 最大变更文件数</span></label>
            <input type="number" class="native-input" id="setCrMaxFiles" min="1" max="500" value="${Number(cr.maxAutoPassFiles || 15)}" />
          </div>
        </div>
        <div class="s-grid-2">
          <div class="s-field">
            <label><span>仅评审仓库（留空=全部，逗号分隔）</span></label>
            <input type="text" class="native-input" id="setCrIncRepos" value="${esc((cr.includeRepos || []).join(', '))}" placeholder="例：bffoona, community" />
          </div>
          <div class="s-field">
            <label><span>排除仓库（逗号分隔）</span></label>
            <input type="text" class="native-input" id="setCrExcRepos" value="${esc((cr.excludeRepos || []).join(', '))}" placeholder="例：legacy-demo" />
          </div>
        </div>
        <div class="s-field">
          <label><span>全局评审偏好与忽略规则</span></label>
          <textarea class="native-ta" id="setCrGlobalRules" rows="3" placeholder="例：\n- 新增 MySQL 查询必须核对索引命中情况\n- 忽略 Lombok 注解顺序和纯格式化差异">${esc(cr.globalRules || '')}</textarea>
        </div>
        ${repoRuleEntries.length ? `
          <div class="s-field" style="margin-top:8px">
            <label><span>已沉淀的仓库专项规则（${repoRuleEntries.length} 个仓库）</span></label>
            <div class="cr-repo-rules-list">
              ${repoRuleEntries.map(([repo, txt]) => `
                <div class="cr-repo-rule-item">
                  <span class="cr-repo-chip">${esc(repo)}</span>
                  <div class="cr-repo-rule-body">${esc(txt)}</div>
                  <button type="button" class="cr-link-btn" data-cr-del-repo-rule="${esc(repo)}" title="清空该仓库专项规则">移除</button>
                </div>`).join('')}
            </div>
          </div>` : ''}
      </div>`;
  }

  function captureSettingsTab(cfg) {
    if (!document.getElementById('setCrMaxConc') && !document.getElementById('setCrPollSec')) return;
    const cr = ensureDraftCR(cfg);
    const val = id => document.getElementById(id)?.value;
    const chk = id => document.getElementById(id)?.checked;
    const splitCSV = s => String(s || '').split(/[,，]/).map(x => x.trim()).filter(Boolean);

    if (document.getElementById('setCrAutoPoll')) cr.autoPollEnabled = Boolean(chk('setCrAutoPoll'));
    if (document.getElementById('setCrPollSec')) cr.pollIntervalSec = Number(val('setCrPollSec'));
    if (document.getElementById('setCrMaxConc')) cr.maxConcurrency = Math.max(1, Math.min(8, Number(val('setCrMaxConc')) || 2));
    if (document.getElementById('setCrCommentFmt')) cr.commentFormat = val('setCrCommentFmt') || 'inline_and_summary';
    if (document.getElementById('setCrIssueAct')) cr.issueAction = val('setCrIssueAct') || 'comment_only';
    if (document.getElementById('setCrPassTpl')) cr.passCommentTemplate = String(val('setCrPassTpl') || '').trim();
    if (document.getElementById('setCrStation')) cr.station = String(val('setCrStation') || '').trim();
    if (document.getElementById('setCrSubAgent')) cr.subAgent = String(val('setCrSubAgent') || '').trim();
    if (document.getElementById('setCrModel')) cr.model = String(val('setCrModel') || '').trim();
    if (document.getElementById('setCrEffort')) cr.effort = String(val('setCrEffort') || '').trim();
    if (document.getElementById('setCrSkipSelf')) cr.skipSelfAuthored = Boolean(chk('setCrSkipSelf'));
    if (document.getElementById('setCrSkipWip')) cr.skipDraftOrWip = Boolean(chk('setCrSkipWip'));
    if (document.getElementById('setCrOnlyAfter')) cr.onlyAfterEnabled = Boolean(chk('setCrOnlyAfter'));
    if (document.getElementById('setCrProtBranches')) cr.protectedBranches = splitCSV(val('setCrProtBranches'));
    if (document.getElementById('setCrSensPaths')) cr.sensitivePathKeywords = splitCSV(val('setCrSensPaths'));
    if (document.getElementById('setCrMaxLines')) cr.maxAutoPassLines = Math.max(20, Number(val('setCrMaxLines')) || 400);
    if (document.getElementById('setCrMaxFiles')) cr.maxAutoPassFiles = Math.max(1, Number(val('setCrMaxFiles')) || 15);
    if (document.getElementById('setCrIncRepos')) cr.includeRepos = splitCSV(val('setCrIncRepos'));
    if (document.getElementById('setCrExcRepos')) cr.excludeRepos = splitCSV(val('setCrExcRepos'));
    if (document.getElementById('setCrGlobalRules')) cr.globalRules = String(val('setCrGlobalRules') || '').trim();
  }

  // --- Event Delegation ---

  function bindEvents() {
    document.addEventListener('click', async e => {
      const t = e.target;
      if (!t || !t.closest) return;

      // Settings writeback mode card selection
      const wbBtn = t.closest('[data-cr-set-wb]');
      if (wbBtn && C()?.ui?.settingsDraft) {
        captureSettingsTab(C().ui.settingsDraft);
        const cr = ensureDraftCR(C().ui.settingsDraft);
        cr.writebackMode = wbBtn.dataset.crSetWb;
        window.dispatchEvent(new CustomEvent('starhelm:rerender-settings'));
        return;
      }

      // Remove a learned per-repo rule in Settings
      const delRuleBtn = t.closest('[data-cr-del-repo-rule]');
      if (delRuleBtn && C()?.ui?.settingsDraft) {
        captureSettingsTab(C().ui.settingsDraft);
        const cr = ensureDraftCR(C().ui.settingsDraft);
        if (cr.repoRules) delete cr.repoRules[delRuleBtn.dataset.crDelRepoRule];
        window.dispatchEvent(new CustomEvent('starhelm:rerender-settings'));
        return;
      }

      if (!isPanelActive()) return;

      // Close overflow menu on outside click
      if (S.menuOpenId && !t.closest('.cr-more-wrap')) {
        S.menuOpenId = '';
        updateDetailDOM();
      }

      const selCard = t.closest('[data-cr-select]');
      if (selCard) {
        S.selectedId = selCard.dataset.crSelect;
        S.rerunOpen = false;
        S.menuOpenId = '';
        S.editingFindingId = '';
        updateDetailDOM();
        return;
      }
      const flt = t.closest('[data-cr-filter]');
      if (flt) {
        S.filter = flt.dataset.crFilter || 'all';
        updateListDOM();
        updateDetailDOM();
        return;
      }
      const tab = t.closest('[data-cr-tab]');
      if (tab) {
        S.detailTab = tab.dataset.crTab || 'review';
        updateDetailDOM();
        return;
      }
      const jumpFinding = t.closest('[data-cr-jump-finding]');
      if (jumpFinding) {
        const cur = getSelectedItem();
        const f = cur?.findings?.[Number(jumpFinding.dataset.crJumpFinding)];
        if (cur && f?.filePath) {
          S.pendingDiffJump = { filePath: f.filePath, line: f.line || 0 };
          S.diffExpanded[cur.id] = true;
          S.detailTab = 'diff';
          updateDetailDOM();
          if (getCachedDiff(cur) !== null) flushPendingDiffJump();
        }
        return;
      }
      const jumpFile = t.closest('[data-cr-jump-file]');
      if (jumpFile) {
        const cur = getSelectedItem();
        if (cur) {
          S.pendingDiffJump = { filePath: jumpFile.dataset.crJumpFile, line: 0 };
          S.diffExpanded[cur.id] = true;
          updateDetailDOM();
          if (getCachedDiff(cur) !== null) flushPendingDiffJump();
        }
        return;
      }
      const expandDiff = t.closest('[data-cr-expand-diff]');
      if (expandDiff) {
        S.diffExpanded[expandDiff.dataset.crExpandDiff] = true;
        updateDetailDOM();
        return;
      }
      if (t.closest('[data-cr-sync]')) {
        await syncReviews();
        return;
      }
      const trigBtn = t.closest('[data-cr-open-trigger]');
      if (trigBtn) {
        S.triggerOpen = trigBtn.dataset.crOpenTrigger === '1' ? !S.triggerOpen : false;
        rerenderIfActive(true);
        return;
      }
      const quickRepo = t.closest('[data-cr-quick-repo]');
      if (quickRepo) {
        S.triggerInput = `${quickRepo.dataset.crQuickRepo} #`;
        const inp = document.getElementById('crTriggerInput');
        if (inp) {
          inp.value = S.triggerInput;
          inp.focus();
          inp.setSelectionRange(inp.value.length, inp.value.length);
        } else {
          rerenderIfActive(true);
        }
        return;
      }
      if (t.closest('[data-cr-submit-trigger]')) {
        await triggerManualMR();
        return;
      }
      if (t.closest('[data-cr-open-settings]')) {
        const core = C();
        if (core?.ui) core.ui.settingsTab = 'codereview';
        core?.openSettingsModal?.('codereview');
        return;
      }
      const openUrl = t.closest('[data-cr-open-url]');
      if (openUrl) {
        const url = openUrl.dataset.crOpenUrl;
        if (url) C()?.callBackend?.('openExternalUrl', { url }).catch(() => window.open(url, '_blank'));
        return;
      }
      const fmtBtn = t.closest('[data-cr-fmt]');
      if (fmtBtn) {
        const cur = getSelectedItem();
        if (cur) {
          S.commentFormatOverride[cur.id] = fmtBtn.dataset.crFmt;
          updateDetailDOM();
        }
        return;
      }
      const moreBtn = t.closest('[data-cr-more]');
      if (moreBtn) {
        const id = moreBtn.dataset.crMore;
        S.menuOpenId = S.menuOpenId === id ? '' : id;
        updateDetailDOM();
        return;
      }
      if (t.closest('[data-cr-toggle-rerun]')) {
        S.rerunOpen = !S.rerunOpen;
        S.rerunHint = '';
        updateDetailDOM();
        if (S.rerunOpen) document.getElementById('crRerunInput')?.focus();
        return;
      }
      const confirmRerun = t.closest('[data-cr-confirm-rerun]');
      if (confirmRerun) {
        const id = confirmRerun.dataset.crConfirmRerun;
        const hint = document.getElementById('crRerunInput')?.value || S.rerunHint || '';
        S.rerunOpen = false;
        S.rerunHint = '';
        try {
          const res = await C().callBackend('rerunCodeReview', { id, extraInstruction: hint.trim() });
          if (Array.isArray(res?.items)) S.items = mergeItemsPreservingDrafts(res.items);
          if (res?.stats) S.stats = res.stats;
          C()?.toast?.('已重新加入评审队列');
          rerenderIfActive(true);
        } catch (err) {
          C()?.toast?.('重评失败：' + (err?.message || err), 'warn');
        }
        return;
      }
      const submitBtn = t.closest('[data-cr-submit]');
      if (submitBtn) {
        S.menuOpenId = '';
        const cur = getSelectedItem();
        if (cur) await submitReview(cur, submitBtn.dataset.crSubmit, false);
        return;
      }
      if (t.closest('[data-cr-submit-draft]')) {
        S.menuOpenId = '';
        const cur = getSelectedItem();
        if (cur) await submitReview(cur, 'COMMENT_ONLY', true);
        return;
      }
      const dismissBtn = t.closest('[data-cr-dismiss]');
      if (dismissBtn) {
        S.menuOpenId = '';
        try {
          const res = await C().callBackend('dismissCodeReview', { id: dismissBtn.dataset.crDismiss });
          if (Array.isArray(res?.items)) S.items = mergeItemsPreservingDrafts(res.items);
          if (res?.stats) S.stats = res.stats;
          C()?.toast?.('已忽略该 MR');
          rerenderIfActive(true);
        } catch (err) { C()?.toast?.('操作失败：' + (err?.message || err), 'warn'); }
        return;
      }
      const delBtn = t.closest('[data-cr-delete]');
      if (delBtn) {
        S.menuOpenId = '';
        try {
          const res = await C().callBackend('deleteCodeReview', { id: delBtn.dataset.crDelete });
          if (Array.isArray(res?.items)) S.items = mergeItemsPreservingDrafts(res.items);
          if (res?.stats) S.stats = res.stats;
          C()?.toast?.('已删除评审记录');
          rerenderIfActive(true);
        } catch (err) { C()?.toast?.('删除失败：' + (err?.message || err), 'warn'); }
        return;
      }
      const editF = t.closest('[data-cr-edit-finding]');
      if (editF) {
        const fid = editF.dataset.crEditFinding;
        S.editingFindingId = S.editingFindingId === fid ? '' : fid;
        updateDetailDOM();
        return;
      }
      const ignBtn = t.closest('[data-cr-ignore-rule]');
      if (ignBtn) {
        const cur = getSelectedItem();
        const f = cur?.findings?.[Number(ignBtn.dataset.crIgnoreRule)];
        if (cur && f) {
          const rule = `忽略此类提示：${f.title || f.detail}`;
          try {
            const res = await C().callBackend('addCodeReviewRule', { repoKey: cur.repoName || '', ruleLine: rule });
            if (res?.snapshot) C()?.setSnapshot?.(res.snapshot);
            f.included = false;
            scheduleDraftSave(cur);
            C()?.toast?.(`已加入 ${cur.repoName || '全局'} 忽略规则`);
            updateDetailDOM();
          } catch (err) { C()?.toast?.('添加规则失败：' + (err?.message || err), 'warn'); }
        }
        return;
      }
      const copyLoc = t.closest('[data-cr-copy-loc]');
      if (copyLoc) {
        C()?.copyTextSafe?.(copyLoc.dataset.crCopyLoc);
        C()?.toast?.(`已复制 ${copyLoc.dataset.crCopyLoc}`);
      }
    });

    document.addEventListener('compositionstart', e => {
      if (e.target?.id === 'crSearchInput') S.searchComposing = true;
    });
    document.addEventListener('compositionend', e => {
      if (e.target?.id === 'crSearchInput') {
        S.searchComposing = false;
        S.search = e.target.value;
        updateListDOM();
      }
    });

    document.addEventListener('input', e => {
      const t = e.target;
      if (!t || !isPanelActive()) return;
      if (t.id === 'crSearchInput') {
        S.search = t.value;
        if (!S.searchComposing) {
          updateListDOM();
        }
        return;
      }
      if (t.id === 'crTriggerInput') {
        S.triggerInput = t.value;
        return;
      }
      if (t.id === 'crRerunInput') {
        S.rerunHint = t.value;
        return;
      }
      if (t.matches('[data-cr-summary]')) {
        const cur = getSelectedItem();
        if (cur && cur.id === t.dataset.crSummary) {
          cur.summary = t.value;
          scheduleDraftSave(cur);
        }
        return;
      }
      if (t.matches('[data-cr-f-field]')) {
        const cur = getSelectedItem();
        const idx = Number(t.dataset.crFIdx);
        const field = t.dataset.crFField;
        if (cur?.findings?.[idx]) {
          cur.findings[idx][field] = t.value;
          scheduleDraftSave(cur);
        }
      }
    });

    document.addEventListener('change', e => {
      const t = e.target;
      if (!t) return;
      if ((t.id === 'setCrStation' || t.id === 'setCrSubAgent') && C()?.ui?.settingsDraft) {
        captureSettingsTab(C().ui.settingsDraft);
        if (t.id === 'setCrStation') C().ui.settingsDraft.codeReview.subAgent = '';
        window.dispatchEvent(new CustomEvent('starhelm:rerender-settings'));
        return;
      }
      if (t.matches('[data-cr-toggle-finding]') && isPanelActive()) {
        const cur = getSelectedItem();
        const idx = Number(t.dataset.crToggleFinding);
        if (cur?.findings?.[idx]) {
          cur.findings[idx].included = Boolean(t.checked);
          scheduleDraftSave(cur);
          updateDetailDOM();
        }
      }
    });

    document.addEventListener('keydown', e => {
      if (!isPanelActive()) return;
      const t = e.target;
      if (e.key === 'Enter' && t?.id === 'crTriggerInput') {
        e.preventDefault();
        triggerManualMR();
        return;
      }
      if (e.key === 'Enter' && t?.id === 'crRerunInput') {
        e.preventDefault();
        const cur = getSelectedItem();
        if (cur) document.querySelector(`[data-cr-confirm-rerun="${CSS.escape(cur.id)}"]`)?.click();
        return;
      }
      if ((e.key === 'Enter' || e.key === ' ') && t?.classList?.contains('cr-card')) {
        e.preventDefault();
        S.selectedId = t.dataset.crSelect || S.selectedId;
        S.rerunOpen = false;
        S.menuOpenId = '';
        S.editingFindingId = '';
        updateDetailDOM();
        return;
      }
      if ((e.key === 'ArrowDown' || e.key === 'ArrowUp') && t?.classList?.contains('cr-card')) {
        e.preventDefault();
        const list = filteredItems();
        const idx = list.findIndex(x => x.id === t.dataset.crSelect);
        const nextIdx = e.key === 'ArrowDown' ? Math.min(list.length - 1, idx + 1) : Math.max(0, idx - 1);
        if (list[nextIdx] && nextIdx !== idx) {
          S.selectedId = list[nextIdx].id;
          updateDetailDOM();
          document.querySelector(`.cr-card[data-cr-select="${CSS.escape(S.selectedId)}"]`)?.focus();
        }
        return;
      }
      if (e.key === 'Escape') {
        if (S.triggerOpen) { S.triggerOpen = false; rerenderIfActive(true); return; }
        if (S.rerunOpen) { S.rerunOpen = false; updateDetailDOM(); return; }
        if (S.menuOpenId) { S.menuOpenId = ''; updateDetailDOM(); return; }
        if (S.editingFindingId) { S.editingFindingId = ''; updateDetailDOM(); }
      }
    });
  }

  let initialized = false;
  window.StarHelmCodeReview = {
    init() {
      if (initialized) return;
      initialized = true;
      bindEvents();
    },
    onActivate() {
      loadReviews(!S.loaded);
    },
    onBackendEvent() {
      if (!isPanelActive() && !S.loaded) return;
      clearTimeout(S.eventDebounceTimer);
      S.eventDebounceTimer = setTimeout(() => {
        S.eventDebounceTimer = null;
        loadReviews(false);
      }, 150);
    },
    renderPanel(stage, snap) {
      renderPanel(stage, snap, false);
    },
    renderSettingsTab,
    captureSettingsTab,
  };
  if (window.StarHelmCore) {
    window.StarHelmCodeReview.init();
  }
})();
