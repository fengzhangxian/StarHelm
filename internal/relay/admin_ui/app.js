'use strict';

(function () {
  const ADMIN_BASE = window.__ADMIN_BASE__ || (function () {
    let p = window.location.pathname.replace(/\/index\.html$/, '').replace(/\/+$/, '');
    if (!p.endsWith('/admin')) p = (p === '/' ? '' : p) + '/admin';
    return p;
  })();

  const NAV_ITEMS = [
    { id: 'overview', label: '运行总览', subtitle: '盲信箱空间、在线隧道与系统健康概览', perm: ['overview:read'], icon: 'grid' },
    { id: 'spaces', label: '同步空间', subtitle: '零知识加密空间配额、在线成员、租约与冻结管理', perm: ['spaces:read'], badgeKey: 'spaces', icon: 'layers' },
    { id: 'hosts', label: '在线电脑', subtitle: 'Connect 隧道在线桌面主机、路由与并发流监控', perm: ['hosts:read'], badgeKey: 'hosts', icon: 'monitor' },
    { id: 'invites', label: '邀请与准入', subtitle: '新空间注册策略与一次性邀请码签发吊销', perm: ['invites:read'], icon: 'ticket' },
    { id: 'push', label: '推送通道', subtitle: 'APNs / FCM / Expo / Webhook 离线推送状态与投递计数', perm: ['push:read'], icon: 'bell' },
    { id: 'audit', label: '审计与事件', subtitle: '管理操作审计日志与运行时安全异常事件', perm: ['audit:read'], icon: 'shield' },
    { id: 'rbac', label: '用户与权限', subtitle: '控制台账号、内置角色与自定义 RBAC 权限矩阵', perm: ['users:read', 'roles:read'], icon: 'users' },
    { id: 'system', label: '系统状态', subtitle: 'Go 运行时内存、协程与中继安全限额参数', perm: ['system:read'], icon: 'cpu' }
  ];

  const ICONS = {
    grid: '<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8"><rect x="3" y="3" width="7" height="7" rx="1.5"/><rect x="14" y="3" width="7" height="7" rx="1.5"/><rect x="14" y="14" width="7" height="7" rx="1.5"/><rect x="3" y="14" width="7" height="7" rx="1.5"/></svg>',
    layers: '<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8"><polygon points="12 2 2 7 12 12 22 7 12 2"/><polyline points="2 17 12 22 22 17"/><polyline points="2 12 12 17 22 12"/></svg>',
    monitor: '<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8"><rect x="2" y="3" width="20" height="14" rx="2"/><line x1="8" y1="21" x2="16" y2="21"/><line x1="12" y1="17" x2="12" y2="21"/></svg>',
    ticket: '<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8"><path d="M2 9a3 3 0 0 1 0 6v2a2 2 0 0 0 2 2h16a2 2 0 0 0 2-2v-2a3 3 0 0 1 0-6V7a2 2 0 0 0-2-2H4a2 2 0 0 0-2 2Z"/><path d="M13 5v2"/><path d="M13 17v2"/><path d="M13 11v2"/></svg>',
    bell: '<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8"><path d="M6 8a6 6 0 0 1 12 0c0 7 3 9 3 9H3s3-2 3-9"/><path d="M10.3 21a1.94 1.94 0 0 0 3.4 0"/></svg>',
    shield: '<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8"><path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z"/></svg>',
    users: '<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8"><path d="M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2"/><circle cx="9" cy="7" r="4"/><path d="M22 21v-2a4 4 0 0 0-3-3.87"/><path d="M16 3.13a4 4 0 0 1 0 7.75"/></svg>',
    cpu: '<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8"><rect x="4" y="4" width="16" height="16" rx="2"/><rect x="9" y="9" width="6" height="6"/><line x1="9" y1="1" x2="9" y2="4"/><line x1="15" y1="1" x2="15" y2="4"/><line x1="9" y1="20" x2="9" y2="23"/><line x1="15" y1="20" x2="15" y2="23"/><line x1="20" y1="9" x2="23" y2="9"/><line x1="20" y1="14" x2="23" y2="14"/><line x1="1" y1="9" x2="4" y2="9"/><line x1="1" y1="14" x2="4" y2="14"/></svg>'
  };

  const state = {
    user: null,
    activeSection: 'overview',
    counts: { spaces: null, hosts: null },
    autoRefreshTimer: null,
    modalLocked: false,

    // Cached view states
    overview: null,
    spaces: [],
    spaceQuery: '',
    spaceFilter: 'all',
    hosts: [],
    registrationMode: 'invite_only',
    syncEnabled: true,
    invites: [],
    inviteFilter: 'all',
    pushStatus: null,
    auditSubTab: 'audit',
    auditEntries: [],
    auditTotal: 0,
    auditQuery: '',
    auditResultFilter: '',
    runtimeEvents: [],
    eventSeverityFilter: '',
    eventQuery: '',
    rbacSubTab: 'users',
    users: [],
    roles: [],
    permissionDefs: [],
    systemInfo: null
  };

  // DOM helpers
  const $ = (id) => document.getElementById(id);

  function esc(v) {
    return String(v == null ? '' : v)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  }

  function hasPerm(perm) {
    if (!state.user || !Array.isArray(state.user.permissions)) return false;
    return state.user.permissions.includes(perm);
  }

  function hasAnyPerm(perms) {
    return Array.isArray(perms) && perms.some(hasPerm);
  }

  function fmtBytes(n) {
    const v = Number(n || 0);
    if (v <= 0) return '0 B';
    const units = ['B', 'KB', 'MB', 'GB', 'TB'];
    const i = Math.min(Math.floor(Math.log(v) / Math.log(1024)), units.length - 1);
    const val = v / Math.pow(1024, i);
    return (i === 0 ? val.toFixed(0) : val.toFixed(val >= 100 ? 0 : val >= 10 ? 1 : 2)) + ' ' + units[i];
  }

  function fmtDuration(sec) {
    let s = Math.max(0, Math.floor(Number(sec || 0)));
    const d = Math.floor(s / 86400); s %= 86400;
    const h = Math.floor(s / 3600); s %= 3600;
    const m = Math.floor(s / 60); s %= 60;
    const parts = [];
    if (d > 0) parts.push(d + '天');
    if (h > 0 || d > 0) parts.push(h + '时');
    if (m > 0 || h > 0 || d > 0) parts.push(m + '分');
    parts.push(s + '秒');
    return parts.slice(0, 3).join(' ');
  }

  function fmtTime(iso) {
    if (!iso) return '—';
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return String(iso);
    const pad = (x) => String(x).padStart(2, '0');
    return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
  }

  function shortID(id, head = 8, tail = 4) {
    const s = String(id || '');
    if (s.length <= head + tail + 3) return s;
    return s.slice(0, head) + '…' + s.slice(-tail);
  }

  function toast(msg, kind = 'info') {
    const stack = $('toastStack');
    if (!stack) return;
    const el = document.createElement('div');
    el.className = 'toast toast-' + kind;
    el.textContent = msg;
    stack.appendChild(el);
    setTimeout(() => {
      el.style.opacity = '0';
      el.style.transition = 'opacity 0.2s ease';
      setTimeout(() => el.remove(), 220);
    }, 3200);
  }

  async function copyText(text, label = '已复制到剪贴板') {
    try {
      if (navigator.clipboard && navigator.clipboard.writeText) {
        await navigator.clipboard.writeText(text);
      } else {
        const ta = document.createElement('textarea');
        ta.value = text;
        ta.style.position = 'fixed';
        ta.style.opacity = '0';
        document.body.appendChild(ta);
        ta.select();
        document.execCommand('copy');
        ta.remove();
      }
      toast(label, 'ok');
    } catch (_) {
      toast('复制失败，请手动选中复制', 'warn');
    }
  }

  // API Client (cookie-based session auth, subpath safe)
  async function api(path, options = {}) {
    const opts = {
      method: options.method || 'GET',
      credentials: 'same-origin',
      headers: Object.assign({}, options.headers || {})
    };
    if (options.body !== undefined) {
      opts.headers['Content-Type'] = 'application/json';
      opts.body = JSON.stringify(options.body);
    }
    const resp = await fetch(ADMIN_BASE + '/api/' + path, opts);
    let data = null;
    const ct = resp.headers.get('Content-Type') || '';
    if (ct.includes('application/json')) {
      try { data = await resp.json(); } catch (_) {}
    }
    if (!resp.ok) {
      if (resp.status === 401 && path !== 'auth/login' && path !== 'auth/me' && path !== 'auth/change-password') {
        handleSessionExpired();
      }
      if (resp.status === 403 && data && data.code === 'password_change_required') {
        if (state.user) state.user.mustChangePassword = true;
        openChangePasswordModal(true);
      }
      const err = new Error((data && data.error) || ('HTTP ' + resp.status));
      err.status = resp.status;
      err.code = data && data.code;
      err.data = data;
      throw err;
    }
    return data;
  }

  function handleSessionExpired() {
    stopAutoRefresh();
    closeDrawer();
    closeModal(true);
    state.user = null;
    showLogin('会话已失效或已被管理员吊销，请重新登录。');
  }

  // Theme management
  function updateThemeButton() {
    const cur = document.documentElement.getAttribute('data-theme') || 'dark';
    const btn = $('themeToggleBtn');
    if (btn) btn.textContent = cur === 'dark' ? '浅色' : '深色';
  }

  function toggleTheme() {
    const cur = document.documentElement.getAttribute('data-theme') || 'dark';
    const next = cur === 'dark' ? 'light' : 'dark';
    document.documentElement.setAttribute('data-theme', next);
    try { localStorage.setItem('starhelm_admin_theme', next); } catch (_) {}
    updateThemeButton();
  }

  // Modal & Drawer helpers
  function openModal({ title, bodyHTML, footerHTML, large = false, locked = false, onOpen }) {
    state.modalLocked = Boolean(locked);
    const dlg = $('modalDialog');
    dlg.className = 'modal-dialog' + (large ? ' modal-lg' : '');
    $('modalTitle').textContent = title || '';
    $('modalBody').innerHTML = bodyHTML || '';
    $('modalFooter').innerHTML = footerHTML || '';
    $('modalCloseBtn').classList.toggle('hidden', state.modalLocked);
    $('modalOverlay').classList.remove('hidden');
    if (typeof onOpen === 'function') onOpen($('modalBody'), $('modalFooter'));
  }

  function closeModal(force = false) {
    if (state.modalLocked && !force) return;
    state.modalLocked = false;
    $('modalOverlay').classList.add('hidden');
    $('modalBody').innerHTML = '';
    $('modalFooter').innerHTML = '';
  }

  function openDrawer(title, subtitle, bodyHTML) {
    $('drawerTitle').textContent = title || '';
    $('drawerSubtitle').textContent = subtitle || '';
    $('drawerBody').innerHTML = bodyHTML || '';
    $('drawerOverlay').classList.remove('hidden');
  }

  function closeDrawer() {
    $('drawerOverlay').classList.add('hidden');
    $('drawerBody').innerHTML = '';
  }

  // Screen switching
  function showLogin(errMsg = '') {
    $('bootScreen').classList.add('hidden');
    $('appShell').classList.add('hidden');
    $('loginView').classList.remove('hidden');
    const errEl = $('loginError');
    if (errMsg) {
      errEl.textContent = errMsg;
      errEl.classList.remove('hidden');
    } else {
      errEl.classList.add('hidden');
    }
    const pw = $('loginPassword');
    if (pw) pw.value = '';
    setTimeout(() => {
      const u = $('loginUsername');
      if (u && !u.value) u.focus();
      else if (pw) pw.focus();
    }, 30);
  }

  function showApp() {
    $('bootScreen').classList.add('hidden');
    $('loginView').classList.add('hidden');
    $('appShell').classList.remove('hidden');
    renderUserChrome();
    renderSidebar();
  }

  function renderUserChrome() {
    if (!state.user) return;
    const disp = state.user.displayName || state.user.username || 'admin';
    $('userAvatar').textContent = disp.slice(0, 1).toUpperCase();
    $('userDisplayName').textContent = disp;
    $('userRoleBadge').textContent = state.user.roleName || state.user.roleId || '';
    $('dropdownUserLine').textContent = `${disp} (@${state.user.username})`;
    $('dropdownRoleLine').textContent = `${state.user.roleName || ''} · ${state.user.roleId || ''}`;
  }

  function getVisibleNavItems() {
    return NAV_ITEMS.filter((it) => hasAnyPerm(it.perm));
  }

  function renderSidebar() {
    const nav = $('sidebarNav');
    const items = getVisibleNavItems();
    if (items.length > 0 && !items.some((i) => i.id === state.activeSection)) {
      state.activeSection = items[0].id;
    }
    nav.innerHTML = items.map((it) => {
      const active = it.id === state.activeSection ? ' active' : '';
      let badgeHTML = '';
      if (it.badgeKey && state.counts[it.badgeKey] !== null) {
        badgeHTML = `<span class="nav-badge">${esc(state.counts[it.badgeKey])}</span>`;
      }
      return `<button type="button" class="nav-item${active}" data-nav="${esc(it.id)}" title="${esc(it.label)}">
        ${ICONS[it.icon] || ''}
        <span class="nav-label">${esc(it.label)}</span>
        ${badgeHTML}
      </button>`;
    }).join('');

    const cur = items.find((i) => i.id === state.activeSection);
    if (cur) {
      $('sectionTitle').textContent = cur.label;
      $('sectionSubtitle').textContent = cur.subtitle;
    }
  }

  function closeMobileSidebar() {
    $('appShell').classList.remove('sidebar-open');
    $('sidebarBackdrop').classList.add('hidden');
  }

  function switchSection(sectionId) {
    state.activeSection = sectionId;
    closeMobileSidebar();
    renderSidebar();
    loadActiveSection();
  }

  function startAutoRefresh() {
    stopAutoRefresh();
    state.autoRefreshTimer = setInterval(() => {
      if (state.user && !state.user.mustChangePassword) {
        loadActiveSection({ silent: true });
      }
    }, 15000);
  }

  function stopAutoRefresh() {
    if (state.autoRefreshTimer) {
      clearInterval(state.autoRefreshTimer);
      state.autoRefreshTimer = null;
    }
  }

  async function refreshBadgeCounts() {
    try {
      if (hasPerm('overview:read')) {
        const ov = await api('overview');
        state.overview = ov;
        state.counts.spaces = ov.totalSpaces;
        state.counts.hosts = ov.connectHostsOnline;
        state.syncEnabled = Boolean(ov.syncEnabled);
        state.registrationMode = ov.registrationMode || 'invite_only';
        renderSidebar();
      }
    } catch (_) {}
  }

  async function loadActiveSection(opts = {}) {
    if (!state.user || state.user.mustChangePassword) return;
    const container = $('viewContainer');
    if (!opts.silent) {
      container.innerHTML = '<div class="card"><div class="empty-state">加载中...</div></div>';
    }
    try {
      switch (state.activeSection) {
        case 'overview':
          await loadOverview();
          break;
        case 'spaces':
          await loadSpaces();
          break;
        case 'hosts':
          await loadHosts();
          break;
        case 'invites':
          await loadInvites();
          break;
        case 'push':
          await loadPush();
          break;
        case 'audit':
          await loadAuditSection();
          break;
        case 'rbac':
          await loadRBACSection();
          break;
        case 'system':
          await loadSystem();
          break;
      }
    } catch (err) {
      if (err && err.status === 401) return;
      container.innerHTML = `<div class="alert alert-danger">加载失败：${esc(err.message || err)}</div>`;
    }
  }

  // ==================== 1. Overview ====================
  async function loadOverview() {
    const ov = await api('overview');
    state.overview = ov;
    state.counts.spaces = ov.totalSpaces;
    state.counts.hosts = ov.connectHostsOnline;
    state.syncEnabled = Boolean(ov.syncEnabled);
    state.registrationMode = ov.registrationMode || 'invite_only';
    renderSidebar();
    renderOverview();
  }

  function modeLabel(mode) {
    if (mode === 'invite_only') return { text: '仅邀请码 (invite_only)', cls: 'badge-accent' };
    if (mode === 'open') return { text: '开放注册 (open)', cls: 'badge-ok' };
    if (mode === 'closed') return { text: '关闭注册 (closed)', cls: 'badge-danger' };
    return { text: String(mode || 'unknown'), cls: 'badge-neutral' };
  }

  function renderOverview() {
    const ov = state.overview;
    if (!ov) return;
    const pct = ov.totalQuotaBytes > 0 ? Math.min(100, Math.round((ov.totalUsedBytes / ov.totalQuotaBytes) * 100)) : 0;
    const barCls = pct >= 90 ? 'danger' : pct >= 75 ? 'warn' : 'ok';
    const ml = modeLabel(ov.registrationMode);
    const push = ov.pushSummary || { channels: [], totalSent: 0, totalFailed: 0 };

    const pushPills = (push.channels || []).map((ch) => {
      const dot = ch.configured ? 'dot-ok' : 'dot-muted';
      return `<span class="badge ${ch.configured ? 'badge-ok' : 'badge-neutral'}">
        <span class="status-dot ${dot}"></span>
        ${esc(ch.channel.toUpperCase())} ${ch.configured ? '就绪' : '未配置'}
      </span>`;
    }).join('');

    let recentAuditHTML = '';
    if (hasPerm('audit:read')) {
      const rows = (ov.recentAudit || []).map((a) => `<tr>
        <td class="mono muted">${esc(fmtTime(a.timestamp))}</td>
        <td><strong>${esc(a.actor || '—')}</strong> <span class="muted mono">${esc(a.actorRole || '')}</span></td>
        <td class="mono">${esc(a.action)}</td>
        <td class="mono muted">${esc(shortID(a.target || '—', 14, 6))}</td>
        <td>${renderResultBadge(a.result)}</td>
      </tr>`).join('');
      recentAuditHTML = `<div class="card">
        <div class="card-header">
          <div>
            <h3 class="card-title">最近管理操作审计</h3>
            <p class="card-subtitle">累计审计记录 ${esc(ov.auditCount || 0)} 条</p>
          </div>
          <button type="button" class="btn btn-secondary btn-sm" data-goto="audit">查看全部</button>
        </div>
        ${rows ? `<div class="table-wrap"><table class="table">
          <thead><tr><th>时间</th><th>操作者</th><th>动作</th><th>目标</th><th>结果</th></tr></thead>
          <tbody>${rows}</tbody>
        </table></div>` : '<div class="empty-state">暂无审计操作记录</div>'}
      </div>`;
    }

    $('viewContainer').innerHTML = `
      <div class="kpi-grid-3">
        <div class="kpi-card">
          <div class="kpi-label">同步空间总数</div>
          <div class="kpi-value">${esc(ov.totalSpaces)}</div>
          <div class="kpi-sub">${ov.syncEnabled ? '盲信箱持久化已启用' : '纯内存无状态模式'}</div>
        </div>
        <div class="kpi-card">
          <div class="kpi-label">在线同步终端 (WS)</div>
          <div class="kpi-value">${esc((ov.onlineDesktop || 0) + (ov.onlineMobile || 0))}</div>
          <div class="kpi-sub">桌面 ${esc(ov.onlineDesktop || 0)} · 移动 ${esc(ov.onlineMobile || 0)}</div>
        </div>
        <div class="kpi-card">
          <div class="kpi-label">在线 Connect 电脑</div>
          <div class="kpi-value">${esc(ov.connectHostsOnline || 0)}</div>
          <div class="kpi-sub">活跃反向隧道会话</div>
        </div>
        <div class="kpi-card">
          <div class="kpi-label">空间存储占用</div>
          <div class="kpi-value">${esc(fmtBytes(ov.totalUsedBytes))}</div>
          <div class="progress"><div class="progress-fill ${barCls}" style="width:${pct}%"></div></div>
          <div class="kpi-sub">总配额 ${esc(fmtBytes(ov.totalQuotaBytes))} (${pct}%)</div>
        </div>
        <div class="kpi-card">
          <div class="kpi-label">24h 请求 / 限流 / 异常</div>
          <div class="kpi-value">${esc(ov.requests24h || 0)}</div>
          <div class="kpi-sub">限流 <span class="mono">${esc(ov.rateLimits24h || 0)}</span> · 异常 <span class="mono">${esc(ov.errors24h || 0)}</span></div>
        </div>
        <div class="kpi-card">
          <div class="kpi-label">服务运行时长</div>
          <div class="kpi-value" style="font-size:19px">${esc(fmtDuration(ov.uptimeSec))}</div>
          <div class="kpi-sub mono">${esc(fmtTime(ov.serverTimeMs))}</div>
        </div>
      </div>

      <div class="grid-2">
        <div class="card">
          <div class="card-header">
            <div>
              <h3 class="card-title">空间准入策略</h3>
              <p class="card-subtitle">控制新用户是否可初始化加密同步空间</p>
            </div>
            ${hasPerm('invites:read') ? '<button type="button" class="btn btn-secondary btn-sm" data-goto="invites">管理准入</button>' : ''}
          </div>
          <div class="toolbar">
            <span class="badge ${ml.cls}">${esc(ml.text)}</span>
            <span class="muted">盲信箱存储：${ov.syncEnabled ? '已启用' : '未启用'}</span>
          </div>
        </div>

        <div class="card">
          <div class="card-header">
            <div>
              <h3 class="card-title">离线推送通道就绪度</h3>
              <p class="card-subtitle">累计成功 ${esc(push.totalSent || 0)} · 失败 ${esc(push.totalFailed || 0)}</p>
            </div>
            ${hasPerm('push:read') ? '<button type="button" class="btn btn-secondary btn-sm" data-goto="push">推送详情</button>' : ''}
          </div>
          <div class="toolbar-group">${pushPills || '<span class="muted">无通道数据</span>'}</div>
        </div>
      </div>

      ${recentAuditHTML}
    `;
  }

  // ==================== 2. Sync Spaces ====================
  async function loadSpaces() {
    const res = await api('spaces');
    state.spaces = res.spaces || [];
    state.counts.spaces = state.spaces.length;
    renderSidebar();
    renderSpaces();
  }

  function renderSpaces() {
    const canWrite = hasPerm('spaces:write');
    const canDelete = hasPerm('spaces:delete');
    const q = state.spaceQuery.trim().toLowerCase();
    const filtered = state.spaces.filter((sp) => {
      if (q && !sp.spaceId.toLowerCase().includes(q) && !(sp.remark || '').toLowerCase().includes(q)) return false;
      if (state.spaceFilter === 'frozen' && !sp.frozen) return false;
      if (state.spaceFilter === 'online' && ((sp.onlineDesktop || 0) + (sp.onlineMobile || 0)) === 0) return false;
      if (state.spaceFilter === 'high') {
        const pct = sp.quotaBytes > 0 ? (sp.usedBytes / sp.quotaBytes) * 100 : 0;
        if (pct < 80) return false;
      }
      return true;
    });

    const rows = filtered.map((sp) => {
      const pct = sp.quotaBytes > 0 ? Math.min(100, Math.round((sp.usedBytes / sp.quotaBytes) * 100)) : 0;
      const barCls = pct >= 90 ? 'danger' : pct >= 75 ? 'warn' : 'ok';
      const obj = sp.objects || {};
      const onlineTotal = (sp.onlineDesktop || 0) + (sp.onlineMobile || 0);
      return `<tr class="clickable" data-space-detail="${esc(sp.spaceId)}">
        <td>
          <div class="toolbar-group" style="gap:6px">
            <span class="mono" style="font-weight:600">${esc(shortID(sp.spaceId, 10, 6))}</span>
            <button type="button" class="btn btn-ghost btn-xs" data-copy="${esc(sp.spaceId)}" data-stop="1">复制</button>
          </div>
          <div class="muted" style="font-size:12px">${esc(sp.remark || '未设置备注')}</div>
        </td>
        <td class="num">
          <div>Epoch <span class="mono">${esc(sp.epoch)}</span> · 成员 ${esc(sp.memberCount)}</div>
          <div style="font-size:12px" class="${onlineTotal > 0 ? '' : 'muted'}">
            <span class="status-dot ${onlineTotal > 0 ? 'dot-ok' : 'dot-muted'}"></span>
            在线 桌面 ${esc(sp.onlineDesktop)} / 移动 ${esc(sp.onlineMobile)}
          </div>
        </td>
        <td style="min-width:170px">
          <div class="num" style="font-size:12.5px">${esc(fmtBytes(sp.usedBytes))} / ${esc(fmtBytes(sp.quotaBytes))} (${pct}%)</div>
          <div class="progress" style="margin-top:5px"><div class="progress-fill ${barCls}" style="width:${pct}%"></div></div>
        </td>
        <td class="mono muted" style="font-size:12px">
          ops:${esc(obj.ops || 0)} snap:${esc(obj.snapshots || 0)} blob:${esc(obj.blobs || 0)} lease:${esc(obj.leases || 0)}
        </td>
        <td class="mono num">${esc(sp.requests24h || 0)}</td>
        <td>
          ${sp.frozen ? '<span class="badge badge-danger">已冻结</span>' : '<span class="badge badge-ok">正常</span>'}
        </td>
        <td class="mono muted" style="font-size:12px">${esc(fmtTime(sp.lastActiveAt))}</td>
        <td data-stop="1">
          <div class="action-row">
            <button type="button" class="btn btn-secondary btn-xs" data-space-detail="${esc(sp.spaceId)}">详情</button>
            ${canWrite ? `<button type="button" class="btn btn-secondary btn-xs" data-space-edit="${esc(sp.spaceId)}">编辑</button>` : ''}
            ${canWrite ? `<button type="button" class="btn ${sp.frozen ? 'btn-secondary' : 'btn-warn-ghost'} btn-xs" data-space-freeze="${esc(sp.spaceId)}" data-frozen="${sp.frozen ? '1' : '0'}">${sp.frozen ? '解冻' : '冻结'}</button>` : ''}
            ${canDelete ? `<button type="button" class="btn btn-danger-ghost btn-xs" data-space-delete="${esc(sp.spaceId)}">删除</button>` : ''}
          </div>
        </td>
      </tr>`;
    }).join('');

    $('viewContainer').innerHTML = `
      <div class="card">
        <div class="toolbar" style="margin-bottom:14px">
          <div class="toolbar-group">
            <input id="spaceSearchInput" type="search" class="input input-sm" style="width:260px" placeholder="搜索 Space ID 或备注..." value="${esc(state.spaceQuery)}" />
            <div class="chip-group">
              ${renderChip('spaceFilter', 'all', '全部 (' + state.spaces.length + ')', state.spaceFilter)}
              ${renderChip('spaceFilter', 'online', '在线', state.spaceFilter)}
              ${renderChip('spaceFilter', 'high', '高占用 ≥80%', state.spaceFilter)}
              ${renderChip('spaceFilter', 'frozen', '已冻结', state.spaceFilter)}
            </div>
          </div>
          <span class="muted" style="font-size:12px">点击任意行打开零知识元数据详情抽屉</span>
        </div>

        ${rows ? `<div class="table-wrap"><table class="table">
          <thead><tr>
            <th>空间 / 备注</th><th>Epoch 与在线</th><th>容量配额</th><th>对象分布</th><th>24h 请求</th><th>状态</th><th>最近活跃</th><th>操作</th>
          </tr></thead>
          <tbody>${rows}</tbody>
        </table></div>` : '<div class="empty-state">当前条件下暂无同步空间</div>'}
      </div>
    `;

    const inp = $('spaceSearchInput');
    if (inp) {
      inp.addEventListener('input', (e) => {
        state.spaceQuery = e.target.value;
        renderSpaces();
      });
    }
  }

  async function openSpaceDetailDrawer(spaceID) {
    openDrawer('同步空间详情', spaceID, '<div class="empty-state">加载空间元数据...</div>');
    try {
      const d = await api('spaces/' + encodeURIComponent(spaceID) + '/detail');
      renderSpaceDetailDrawer(d);
    } catch (err) {
      $('drawerBody').innerHTML = `<div class="alert alert-danger">加载空间详情失败：${esc(err.message)}</div>`;
    }
  }

  function renderSpaceDetailDrawer(d) {
    const canWrite = hasPerm('spaces:write');
    const br = d.objectBreakdown || d.objects || {};
    const totalObj = Math.max(1, br.total || 0);
    const barRow = (label, count, cls = '') => {
      const pct = Math.round(((count || 0) / totalObj) * 100);
      return `<div class="bar-row">
        <span class="secondary">${esc(label)}</span>
        <div class="progress"><div class="progress-fill ${cls}" style="width:${pct}%"></div></div>
        <span class="mono num" style="text-align:right">${esc(count || 0)}</span>
      </div>`;
    };

    const memberRows = (d.members || []).map((m) => `<tr>
      <td>
        <span class="status-dot ${m.online ? 'dot-ok' : 'dot-muted'}"></span>
        ${m.online ? '<span class="badge badge-ok">在线</span>' : '<span class="badge badge-neutral">离线</span>'}
      </td>
      <td class="mono">${esc(m.hostId)}</td>
      <td><span class="badge ${m.role === 'desktop_admin' ? 'badge-accent' : 'badge-info'}">${esc(m.role)}</span></td>
      <td class="mono muted" style="font-size:12px">${esc(fmtTime(m.addedAt))}</td>
    </tr>`).join('');

    const leaseRows = (d.activeLeases || []).map((l) => `<tr>
      <td class="mono" style="font-size:12px">${esc(l.key)}</td>
      <td class="mono num">${esc(fmtBytes(l.sizeBytes))}</td>
      <td class="mono num">${esc(l.remainingSec)}s</td>
      <td class="mono muted" style="font-size:12px">${esc(fmtTime(l.expiresAtMs))}</td>
    </tr>`).join('');

    const sampleRows = (d.objectsSample || []).map((o) => `<tr>
      <td class="mono" style="font-size:12px;word-break:break-all">${esc(o.key)}</td>
      <td class="mono num">${esc(fmtBytes(o.size))}</td>
      <td class="mono muted" style="font-size:12px">${esc(fmtTime(o.modTime))}</td>
    </tr>`).join('');

    openDrawer(
      d.remark ? `空间详情 · ${d.remark}` : '同步空间详情',
      d.spaceId,
      `
        <div class="alert alert-info">零知识边界：此处仅展示路径、大小、租约到期与在线成员等元数据，服务端永不解密密文内容。</div>

        <div class="kv-grid">
          <div class="kv-item"><div class="kv-key">协议版本 / Epoch</div><div class="kv-val mono">v${esc(d.protocolVersion || '1.0')} · Epoch ${esc(d.epoch)}</div></div>
          <div class="kv-item"><div class="kv-key">状态</div><div class="kv-val">${d.frozen ? '<span class="badge badge-danger">已冻结</span>' : '<span class="badge badge-ok">正常读写</span>'}</div></div>
          <div class="kv-item"><div class="kv-key">容量占用</div><div class="kv-val mono">${esc(fmtBytes(d.usedBytes))} / ${esc(fmtBytes(d.quotaBytes))}</div></div>
          <div class="kv-item"><div class="kv-key">Account ID</div><div class="kv-val mono">${esc(d.accountId || '—')}</div></div>
          <div class="kv-item"><div class="kv-key">注册邀请码</div><div class="kv-val mono">${esc(d.inviteToken || '—')}</div></div>
          <div class="kv-item"><div class="kv-key">创建时间 / 最近活跃</div><div class="kv-val mono" style="font-size:12px">${esc(fmtTime(d.createdAt))}<br/>${esc(fmtTime(d.lastActiveAt))}</div></div>
        </div>

        <div class="card">
          <div class="card-header">
            <h4 class="card-title">群组成员与实时在线状态 (${esc((d.members || []).length)})</h4>
          </div>
          ${memberRows ? `<div class="table-wrap"><table class="table">
            <thead><tr><th>状态</th><th>Host ID</th><th>角色</th><th>加入时间</th></tr></thead>
            <tbody>${memberRows}</tbody>
          </table></div>` : '<div class="empty-state">无成员信息</div>'}
        </div>

        <div class="card">
          <div class="card-header">
            <div>
              <h4 class="card-title">活跃租约 (${esc((d.activeLeases || []).length)})</h4>
              <p class="card-subtitle">短期分布式锁租约对象</p>
            </div>
            ${canWrite ? `<button type="button" id="sweepLeasesBtn" class="btn btn-secondary btn-sm">清理过期租约</button>` : ''}
          </div>
          ${leaseRows ? `<div class="table-wrap"><table class="table">
            <thead><tr><th>租约路径</th><th>大小</th><th>剩余</th><th>到期时间</th></tr></thead>
            <tbody>${leaseRows}</tbody>
          </table></div>` : '<div class="empty-state" style="padding:18px">当前无活跃租约</div>'}
        </div>

        <div class="card">
          <div class="card-header">
            <h4 class="card-title">对象分类统计 (总计 ${esc(br.total || 0)})</h4>
          </div>
          <div class="bar-list">
            ${barRow('操作日志 ops', br.ops, 'ok')}
            ${barRow('快照 snapshots', br.snapshots, '')}
            ${barRow('大对象 blobs', br.blobs, 'warn')}
            ${barRow('租约 leases', br.leases, '')}
            ${barRow('其他 other', br.other, '')}
          </div>
        </div>

        <div class="card">
          <div class="card-header">
            <h4 class="card-title">对象样本 Top 50 (按体积降序)</h4>
          </div>
          ${sampleRows ? `<div class="table-wrap"><table class="table">
            <thead><tr><th>对象路径</th><th>体积</th><th>修改时间</th></tr></thead>
            <tbody>${sampleRows}</tbody>
          </table></div>` : '<div class="empty-state" style="padding:18px">暂无对象</div>'}
        </div>
      `
    );

    const sweepBtn = $('sweepLeasesBtn');
    if (sweepBtn) {
      sweepBtn.addEventListener('click', async () => {
        sweepBtn.disabled = true;
        try {
          const r = await api('spaces/' + encodeURIComponent(d.spaceId) + '/sweep-leases', { method: 'POST' });
          toast(`已清理 ${r.removed || 0} 个过期租约`, 'ok');
          openSpaceDetailDrawer(d.spaceId);
          loadSpaces();
        } catch (err) {
          toast('清理失败：' + err.message, 'danger');
          sweepBtn.disabled = false;
        }
      });
    }
  }

  function openEditSpaceModal(spaceID) {
    const sp = state.spaces.find((x) => x.spaceId === spaceID);
    if (!sp) return;
    const quotaMB = Math.max(1, Math.round((sp.quotaBytes || 0) / (1024 * 1024)));
    openModal({
      title: '编辑同步空间配置',
      bodyHTML: `
        <div class="field">
          <label>Space ID</label>
          <input class="input mono" value="${esc(sp.spaceId)}" disabled />
        </div>
        <div class="field">
          <label for="editSpaceRemark">备注名称</label>
          <input id="editSpaceRemark" class="input" value="${esc(sp.remark || '')}" placeholder="例如：主工作站 / 团队空间" />
        </div>
        <div class="field">
          <label for="editSpaceQuotaMB">存储配额 (MB)</label>
          <input id="editSpaceQuotaMB" type="number" min="1" max="1048576" class="input mono" value="${esc(quotaMB)}" />
          <div class="field-hint">当前已用：${esc(fmtBytes(sp.usedBytes))}</div>
        </div>
      `,
      footerHTML: `
        <button type="button" class="btn btn-secondary" data-modal-cancel>取消</button>
        <button type="button" id="saveSpaceBtn" class="btn btn-primary">保存修改</button>
      `,
      onOpen: () => {
        $('saveSpaceBtn').addEventListener('click', async () => {
          const remark = $('editSpaceRemark').value.trim();
          const mb = parseInt($('editSpaceQuotaMB').value, 10);
          if (!Number.isFinite(mb) || mb <= 0) {
            toast('请输入有效的正整数配额 (MB)', 'warn');
            return;
          }
          try {
            await api('spaces/' + encodeURIComponent(sp.spaceId), {
              method: 'PATCH',
              body: { remark, quotaBytes: mb * 1024 * 1024 }
            });
            closeModal();
            toast('空间配置已更新', 'ok');
            loadSpaces();
          } catch (err) {
            toast('更新失败：' + err.message, 'danger');
          }
        });
      }
    });
  }

  function openFreezeSpaceModal(spaceID, currentlyFrozen) {
    const actionText = currentlyFrozen ? '解冻' : '冻结';
    openModal({
      title: `${actionText}同步空间`,
      bodyHTML: `
        <p style="margin:0">确定要<strong>${actionText}</strong>空间 <span class="copy-code">${esc(spaceID)}</span> 吗？</p>
        <p class="muted" style="margin:0;font-size:13px">${currentlyFrozen ? '解冻后，空间成员将立即恢复正常写入权限。' : '冻结后，客户端仍可只读拉取数据，但所有新写入请求将返回 403 space_frozen。'}</p>
      `,
      footerHTML: `
        <button type="button" class="btn btn-secondary" data-modal-cancel>取消</button>
        <button type="button" id="confirmFreezeBtn" class="btn ${currentlyFrozen ? 'btn-primary' : 'btn-danger'}">确认${actionText}</button>
      `,
      onOpen: () => {
        $('confirmFreezeBtn').addEventListener('click', async () => {
          try {
            const ep = currentlyFrozen ? 'unfreeze' : 'freeze';
            await api(`spaces/${encodeURIComponent(spaceID)}/${ep}`, { method: 'POST' });
            closeModal();
            toast(`空间已${actionText}`, 'ok');
            loadSpaces();
          } catch (err) {
            toast(`${actionText}失败：` + err.message, 'danger');
          }
        });
      }
    });
  }

  function openDeleteSpaceModal(spaceID) {
    openModal({
      title: '永久删除同步空间',
      bodyHTML: `
        <div class="alert alert-danger">此操作不可撤销！将立即断开该空间所有 WebSocket 连接并从磁盘永久清空全部加密对象与元数据。</div>
        <div class="field">
          <label for="deleteSpaceConfirmInput">请输入完整 Space ID <span class="mono">${esc(spaceID)}</span> 以确认删除</label>
          <input id="deleteSpaceConfirmInput" class="input mono" placeholder="${esc(spaceID)}" autocomplete="off" />
        </div>
      `,
      footerHTML: `
        <button type="button" class="btn btn-secondary" data-modal-cancel>取消</button>
        <button type="button" id="confirmDeleteSpaceBtn" class="btn btn-danger" disabled>永久删除空间</button>
      `,
      onOpen: () => {
        const inp = $('deleteSpaceConfirmInput');
        const btn = $('confirmDeleteSpaceBtn');
        inp.addEventListener('input', () => {
          btn.disabled = inp.value.trim() !== spaceID;
        });
        btn.addEventListener('click', async () => {
          btn.disabled = true;
          try {
            await api('spaces/' + encodeURIComponent(spaceID), { method: 'DELETE' });
            closeModal();
            toast('同步空间已永久删除', 'ok');
            loadSpaces();
          } catch (err) {
            toast('删除失败：' + err.message, 'danger');
            btn.disabled = false;
          }
        });
      }
    });
  }

  // ==================== 3. Online Connect Hosts ====================
  async function loadHosts() {
    const res = await api('hosts');
    state.hosts = res.hosts || [];
    state.counts.hosts = state.hosts.length;
    renderSidebar();
    renderHosts();
  }

  function renderHosts() {
    const canDisconnect = hasPerm('hosts:disconnect');
    const rows = state.hosts.map((h) => {
      const routePills = (h.routes || []).map((rt) => {
        const kind = (rt.kind || 'relay').toUpperCase();
        const cls = kind === 'LAN' ? 'badge-ok' : kind === 'TAILSCALE' ? 'badge-info' : 'badge-accent';
        return `<span class="badge ${cls}" title="${esc(rt.baseUrl || '')}">${esc(kind)}</span>`;
      }).join(' ');
      const maxS = Math.max(1, h.maxStreams || 32);
      const actS = h.activeStreams || 0;
      const pct = Math.min(100, Math.round((actS / maxS) * 100));
      const barCls = pct >= 85 ? 'danger' : pct >= 60 ? 'warn' : 'ok';

      return `<tr>
        <td>
          <div style="font-weight:600">${esc(h.hostName || '未命名主机')}</div>
          <div class="toolbar-group" style="gap:6px;margin-top:2px">
            <span class="mono muted" style="font-size:12px">${esc(h.hostId)}</span>
            <button type="button" class="btn btn-ghost btn-xs" data-copy="${esc(h.hostId)}">复制</button>
          </div>
        </td>
        <td>
          ${h.stateSynced ? '<span class="badge badge-ok">已同步</span>' : '<span class="badge badge-warn">同步中</span>'}
        </td>
        <td><div class="toolbar-group" style="gap:5px">${routePills || '<span class="muted">—</span>'}</div></td>
        <td class="num">
          <div>${esc(h.pairedDevicesCount || 0)} 台设备</div>
          ${h.pairingActive ? '<span class="badge badge-accent" style="margin-top:3px">配对窗口开启</span>' : ''}
        </td>
        <td style="min-width:130px">
          <div class="mono num" style="font-size:12px">${esc(actS)} / ${esc(maxS)}</div>
          <div class="progress" style="margin-top:4px"><div class="progress-fill ${barCls}" style="width:${pct}%"></div></div>
        </td>
        <td class="mono num">${esc(fmtDuration(h.uptimeSec))}</td>
        <td>
          ${canDisconnect ? `<button type="button" class="btn btn-danger-ghost btn-xs" data-host-disconnect="${esc(h.hostId)}" data-host-name="${esc(h.hostName || h.hostId)}">强制断开</button>` : '<span class="muted">只读</span>'}
        </td>
      </tr>`;
    }).join('');

    $('viewContainer').innerHTML = `
      <div class="card">
        <div class="card-header">
          <div>
            <h3 class="card-title">在线 Connect 隧道主机 (${esc(state.hosts.length)})</h3>
            <p class="card-subtitle">实时展示已通过 Ed25519 挑战认证并建立 yamux 多路复用通道的桌面主机</p>
          </div>
        </div>
        ${rows ? `<div class="table-wrap"><table class="table">
          <thead><tr>
            <th>主机名 / Host ID</th><th>状态</th><th>可用路由</th><th>配对设备</th><th>隧道并发流</th><th>在线时长</th><th>操作</th>
          </tr></thead>
          <tbody>${rows}</tbody>
        </table></div>` : '<div class="empty-state">当前没有在线的桌面 Connect 主机</div>'}
      </div>
    `;
  }

  function openDisconnectHostModal(hostID, hostName) {
    openModal({
      title: '强制断开在线主机',
      bodyHTML: `
        <p style="margin:0">确认要强制关闭主机 <strong>${esc(hostName)}</strong> (<span class="mono">${esc(hostID)}</span>) 的 yamux 隧道会话吗？</p>
        <p class="muted" style="margin:0;font-size:13px">断开后该主机当前穿透请求会立即中断；桌面端若在线将自动尝试重新连接。</p>
      `,
      footerHTML: `
        <button type="button" class="btn btn-secondary" data-modal-cancel>取消</button>
        <button type="button" id="confirmDisconnectHostBtn" class="btn btn-danger">确认断开</button>
      `,
      onOpen: () => {
        $('confirmDisconnectHostBtn').addEventListener('click', async () => {
          try {
            await api('hosts/' + encodeURIComponent(hostID) + '/disconnect', { method: 'POST' });
            closeModal();
            toast('已强制断开主机连接', 'ok');
            loadHosts();
          } catch (err) {
            toast('断开失败：' + err.message, 'danger');
          }
        });
      }
    });
  }

  // ==================== 4. Invites & Registration ====================
  async function loadInvites() {
    const ov = state.overview || (hasPerm('overview:read') ? await api('overview') : null);
    if (ov) {
      state.syncEnabled = Boolean(ov.syncEnabled);
      state.registrationMode = ov.registrationMode || 'invite_only';
    }
    if (!state.syncEnabled) {
      renderInvites();
      return;
    }
    const [cfg, invRes] = await Promise.all([
      api('config'),
      api('invites')
    ]);
    state.registrationMode = cfg.registrationMode || 'invite_only';
    state.invites = invRes.invites || [];
    renderInvites();
  }

  function inviteStatusBadge(inv) {
    const st = inv.status || 'unknown';
    if (st === 'active') return '<span class="badge badge-ok">可用</span>';
    if (st === 'used') return '<span class="badge badge-info">已使用</span>';
    if (st === 'expired') return '<span class="badge badge-warn">已过期</span>';
    if (st === 'revoked') return '<span class="badge badge-danger">已吊销</span>';
    return `<span class="badge badge-neutral">${esc(inv.status)}</span>`;
  }

  function renderInvites() {
    if (!state.syncEnabled) {
      $('viewContainer').innerHTML = `<div class="card"><div class="empty-state">当前中继未配置 <span class="mono">RELAY_SYNC_DATA_DIR</span>，盲信箱与邀请码功能处于关闭状态。</div></div>`;
      return;
    }
    const canWrite = hasPerm('invites:write');
    const canConfig = hasAnyPerm(['invites:write', 'system:write']);
    const modes = [
      { id: 'invite_only', title: '仅邀请码 (invite_only)', desc: '新空间初始化必须提供有效的一次性邀请码，推荐用于私有或受控部署。' },
      { id: 'open', title: '开放注册 (open)', desc: '任何客户端均可直接创建加密空间（使用默认配额，也可附带邀请码覆盖配额）。' },
      { id: 'closed', title: '关闭注册 (closed)', desc: '拒绝一切新空间初始化，现有已创建空间仍可正常同步读写。' }
    ];

    const filtered = state.invites.filter((inv) => state.inviteFilter === 'all' || inv.status === state.inviteFilter);
    const rows = filtered.map((inv) => `<tr>
      <td>
        <div class="toolbar-group" style="gap:6px">
          <span class="mono" style="font-size:12.5px">${esc(inv.token)}</span>
          <button type="button" class="btn btn-ghost btn-xs" data-copy="${esc(inv.token)}">复制</button>
        </div>
      </td>
      <td>${esc(inv.note || '—')}</td>
      <td class="mono num">${inv.quotaBytes > 0 ? esc(fmtBytes(inv.quotaBytes)) : '默认配额'}</td>
      <td>${inviteStatusBadge(inv)}</td>
      <td class="mono muted" style="font-size:12px">${inv.expiresAt ? esc(fmtTime(inv.expiresAt)) : '永久有效'}</td>
      <td class="mono muted" style="font-size:12px">${inv.usedBySpaceId ? esc(shortID(inv.usedBySpaceId, 10, 4)) : '—'}</td>
      <td>
        ${canWrite && inv.status === 'active' ? `<button type="button" class="btn btn-danger-ghost btn-xs" data-invite-revoke="${esc(inv.token)}">吊销</button>` : '<span class="muted">—</span>'}
      </td>
    </tr>`).join('');

    $('viewContainer').innerHTML = `
      <div class="card">
        <div class="card-header">
          <div>
            <h3 class="card-title">空间注册准入模式</h3>
            <p class="card-subtitle">修改后立即持久化并实时生效</p>
          </div>
        </div>
        <div class="grid-3">
          ${modes.map((m) => `<button type="button" class="mode-card ${state.registrationMode === m.id ? 'active' : ''}" data-reg-mode="${esc(m.id)}" ${canConfig ? '' : 'disabled'}>
            <div class="mode-card-title">
              <span>${esc(m.title)}</span>
              ${state.registrationMode === m.id ? '<span class="badge badge-accent">当前</span>' : ''}
            </div>
            <div class="mode-card-desc">${esc(m.desc)}</div>
          </button>`).join('')}
        </div>
      </div>

      ${canWrite ? `<div class="card">
        <div class="card-header">
          <div>
            <h3 class="card-title">签发一次性邀请码</h3>
            <p class="card-subtitle">支持自定义有效期（含永久有效）与空间配额上限</p>
          </div>
        </div>
        <form id="createInviteForm" class="toolbar" style="align-items:flex-end">
          <div class="field" style="flex:1;min-width:180px">
            <label for="invNote">备注（可选）</label>
            <input id="invNote" class="input input-sm" placeholder="例如：张三-研发电脑" />
          </div>
          <div class="field" style="width:165px">
            <label for="invExpiry">有效期</label>
            <select id="invExpiry" class="select select-sm">
              <option value="24">24 小时</option>
              <option value="72" selected>72 小时 (3天)</option>
              <option value="168">7 天</option>
              <option value="720">30 天</option>
              <option value="never">永久有效</option>
            </select>
          </div>
          <div class="field" style="width:155px">
            <label for="invQuotaMB">自定义配额 MB (0=默认)</label>
            <input id="invQuotaMB" type="number" min="0" value="0" class="input input-sm mono" />
          </div>
          <button type="submit" class="btn btn-primary btn-sm" style="height:34px">生成邀请码</button>
        </form>
      </div>` : ''}

      <div class="card">
        <div class="toolbar" style="margin-bottom:14px">
          <div class="chip-group">
            ${renderChip('inviteFilter', 'all', '全部 (' + state.invites.length + ')', state.inviteFilter)}
            ${renderChip('inviteFilter', 'active', '可用', state.inviteFilter)}
            ${renderChip('inviteFilter', 'used', '已使用', state.inviteFilter)}
            ${renderChip('inviteFilter', 'expired', '已过期', state.inviteFilter)}
            ${renderChip('inviteFilter', 'revoked', '已吊销', state.inviteFilter)}
          </div>
        </div>
        ${rows ? `<div class="table-wrap"><table class="table">
          <thead><tr>
            <th>邀请码 Token</th><th>备注</th><th>配额</th><th>状态</th><th>有效期至</th><th>绑定空间</th><th>操作</th>
          </tr></thead>
          <tbody>${rows}</tbody>
        </table></div>` : '<div class="empty-state">暂无邀请码记录</div>'}
      </div>
    `;

    const form = $('createInviteForm');
    if (form) {
      form.addEventListener('submit', async (e) => {
        e.preventDefault();
        const note = $('invNote').value.trim();
        const expVal = $('invExpiry').value;
        const quotaMB = parseInt($('invQuotaMB').value, 10) || 0;
        const body = { note, quotaBytes: quotaMB > 0 ? quotaMB * 1024 * 1024 : 0 };
        if (expVal === 'never') body.noExpiry = true;
        else body.expiresInHours = parseInt(expVal, 10) || 72;
        try {
          const inv = await api('invites', { method: 'POST', body });
          toast('邀请码已创建', 'ok');
          copyText(inv.token, '新邀请码已自动复制到剪贴板');
          loadInvites();
        } catch (err) {
          toast('创建邀请码失败：' + err.message, 'danger');
        }
      });
    }
  }

  function openRevokeInviteModal(token) {
    openModal({
      title: '吊销邀请码',
      bodyHTML: `<p style="margin:0">确定要立即吊销邀请码 <span class="copy-code">${esc(token)}</span> 吗？吊销后将无法用于注册新空间。</p>`,
      footerHTML: `
        <button type="button" class="btn btn-secondary" data-modal-cancel>取消</button>
        <button type="button" id="confirmRevokeInvBtn" class="btn btn-danger">确认吊销</button>
      `,
      onOpen: () => {
        $('confirmRevokeInvBtn').addEventListener('click', async () => {
          try {
            await api('invites/' + encodeURIComponent(token), { method: 'DELETE' });
            closeModal();
            toast('邀请码已吊销', 'ok');
            loadInvites();
          } catch (err) {
            toast('吊销失败：' + err.message, 'danger');
          }
        });
      }
    });
  }

  // ==================== 5. Push Hub ====================
  async function loadPush() {
    state.pushStatus = await api('push/status');
    renderPush();
  }

  function renderPush() {
    const ps = state.pushStatus || { channels: [], configuredCount: 0, totalSent: 0, totalFailed: 0 };
    const cards = (ps.channels || []).map((ch) => {
      const detailEntries = Object.entries(ch.details || {});
      const detailsHTML = detailEntries.length
        ? detailEntries.map(([k, v]) => `<div class="kv-item"><div class="kv-key">${esc(k)}</div><div class="kv-val mono" style="font-size:12.5px">${esc(v)}</div></div>`).join('')
        : '<div class="muted" style="font-size:12.5px">未配置服务端凭据（请通过启动环境变量接入）</div>';

      return `<div class="card" style="display:flex;flex-direction:column;gap:12px">
        <div class="card-header" style="margin-bottom:0">
          <div>
            <h3 class="card-title">${esc(ch.label || ch.channel)}</h3>
            <p class="card-subtitle mono">${esc(ch.channel)}</p>
          </div>
          ${ch.configured ? '<span class="badge badge-ok">已就绪</span>' : '<span class="badge badge-neutral">未配置</span>'}
        </div>

        <div class="grid-2" style="gap:10px">
          <div class="kv-item"><div class="kv-key">投递成功</div><div class="kv-val mono num" style="color:var(--ok)">${esc(ch.sent || 0)}</div></div>
          <div class="kv-item"><div class="kv-key">投递失败</div><div class="kv-val mono num" style="color:${ch.failed > 0 ? 'var(--danger)' : 'inherit'}">${esc(ch.failed || 0)}</div></div>
        </div>

        <div style="display:flex;flex-direction:column;gap:8px">${detailsHTML}</div>

        <div class="muted mono" style="font-size:11.5px">最近成功：${esc(fmtTime(ch.lastSentAt))}</div>
        ${ch.lastError ? `<div class="alert alert-danger" style="font-size:12px"><strong>最近错误 (${esc(fmtTime(ch.lastErrorAt))})：</strong><br/>${esc(ch.lastError)}</div>` : ''}
      </div>`;
    }).join('');

    $('viewContainer').innerHTML = `
      <div class="kpi-grid">
        <div class="kpi-card"><div class="kpi-label">已就绪通道</div><div class="kpi-value">${esc(ps.configuredCount || 0)} / ${esc((ps.channels || []).length)}</div></div>
        <div class="kpi-card"><div class="kpi-label">累计投递成功</div><div class="kpi-value" style="color:var(--ok)">${esc(ps.totalSent || 0)}</div></div>
        <div class="kpi-card"><div class="kpi-label">累计投递失败</div><div class="kpi-value" style="color:${ps.totalFailed > 0 ? 'var(--danger)' : 'inherit'}">${esc(ps.totalFailed || 0)}</div></div>
      </div>
      <div class="grid-2">${cards}</div>
    `;
  }

  // ==================== 6. Audit & Runtime Events ====================
  async function loadAuditSection() {
    if (state.auditSubTab === 'audit') {
      const qs = new URLSearchParams({ limit: '150' });
      if (state.auditResultFilter) qs.set('result', state.auditResultFilter);
      if (state.auditQuery.trim()) qs.set('q', state.auditQuery.trim());
      const res = await api('audit?' + qs.toString());
      state.auditEntries = res.entries || [];
      state.auditTotal = res.total || 0;
    } else {
      const qs = new URLSearchParams({ limit: '150' });
      if (state.eventSeverityFilter) qs.set('severity', state.eventSeverityFilter);
      if (state.eventQuery.trim()) qs.set('q', state.eventQuery.trim());
      const res = await api('events?' + qs.toString());
      state.runtimeEvents = res.events || [];
    }
    renderAuditSection();
  }

  function renderResultBadge(result) {
    if (result === 'ok') return '<span class="badge badge-ok">成功</span>';
    if (result === 'denied') return '<span class="badge badge-warn">拒绝</span>';
    return `<span class="badge badge-danger">${esc(result || 'error')}</span>`;
  }

  function renderSeverityBadge(sev) {
    if (sev === 'error') return '<span class="badge badge-danger">ERROR</span>';
    if (sev === 'warn') return '<span class="badge badge-warn">WARN</span>';
    return `<span class="badge badge-info">${esc((sev || 'info').toUpperCase())}</span>`;
  }

  function renderAuditSection() {
    const isAudit = state.auditSubTab === 'audit';
    let bodyHTML = '';
    if (isAudit) {
      const rows = state.auditEntries.map((a) => `<tr>
        <td class="mono muted" style="font-size:12px;white-space:nowrap">${esc(fmtTime(a.timestamp))}</td>
        <td><strong>${esc(a.actor || '—')}</strong><div class="mono muted" style="font-size:11px">${esc(a.actorRole || '')}</div></td>
        <td class="mono">${esc(a.action)}</td>
        <td class="mono" style="font-size:12px">${esc(a.target || '—')}</td>
        <td class="mono muted" style="font-size:12px">${esc(a.ip || '—')}</td>
        <td>${renderResultBadge(a.result)}</td>
        <td class="secondary" style="font-size:12.5px">${esc(a.detail || '—')}</td>
      </tr>`).join('');

      bodyHTML = `
        <div class="toolbar" style="margin-bottom:14px">
          <div class="toolbar-group">
            <input id="auditSearchInput" type="search" class="input input-sm" style="width:240px" placeholder="检索操作者 / 动作 / 目标 / IP..." value="${esc(state.auditQuery)}" />
            <select id="auditResultSel" class="select select-sm" style="width:130px">
              <option value="">全部结果</option>
              <option value="ok" ${state.auditResultFilter === 'ok' ? 'selected' : ''}>成功 (ok)</option>
              <option value="denied" ${state.auditResultFilter === 'denied' ? 'selected' : ''}>拒绝 (denied)</option>
              <option value="error" ${state.auditResultFilter === 'error' ? 'selected' : ''}>错误 (error)</option>
            </select>
            <button type="button" id="auditFilterGo" class="btn btn-secondary btn-sm">筛选</button>
          </div>
          <span class="muted" style="font-size:12px">总保留上限 2000 条 · 当前总计 ${esc(state.auditTotal)} 条</span>
        </div>
        ${rows ? `<div class="table-wrap"><table class="table">
          <thead><tr><th>时间</th><th>操作者</th><th>动作</th><th>目标</th><th>IP</th><th>结果</th><th>详情</th></tr></thead>
          <tbody>${rows}</tbody>
        </table></div>` : '<div class="empty-state">暂无匹配的操作审计记录</div>'}
      `;
    } else {
      const rows = state.runtimeEvents.map((e) => `<tr>
        <td class="mono muted" style="font-size:12px;white-space:nowrap">${esc(fmtTime(e.timestamp))}</td>
        <td>${renderSeverityBadge(e.severity)}</td>
        <td><span class="badge badge-neutral mono">${esc(e.category)}</span></td>
        <td class="mono" style="font-size:12px">${esc(e.code || '—')}</td>
        <td class="mono muted" style="font-size:12px">${esc(e.source || '—')}</td>
        <td style="font-size:13px">${esc(e.message)}</td>
      </tr>`).join('');

      bodyHTML = `
        <div class="toolbar" style="margin-bottom:14px">
          <div class="toolbar-group">
            <input id="eventSearchInput" type="search" class="input input-sm" style="width:240px" placeholder="检索分类 / 错误码 / 来源 / 描述..." value="${esc(state.eventQuery)}" />
            <select id="eventSevSel" class="select select-sm" style="width:130px">
              <option value="">全部级别</option>
              <option value="error" ${state.eventSeverityFilter === 'error' ? 'selected' : ''}>ERROR</option>
              <option value="warn" ${state.eventSeverityFilter === 'warn' ? 'selected' : ''}>WARN</option>
              <option value="info" ${state.eventSeverityFilter === 'info' ? 'selected' : ''}>INFO</option>
            </select>
            <button type="button" id="eventFilterGo" class="btn btn-secondary btn-sm">筛选</button>
          </div>
          <span class="muted" style="font-size:12px">内存环形缓冲（最近 500 条）</span>
        </div>
        ${rows ? `<div class="table-wrap"><table class="table">
          <thead><tr><th>时间</th><th>级别</th><th>分类</th><th>事件码</th><th>来源</th><th>详情</th></tr></thead>
          <tbody>${rows}</tbody>
        </table></div>` : '<div class="empty-state">暂无运行时安全或异常事件</div>'}
      `;
    }

    $('viewContainer').innerHTML = `
      <div class="card">
        <div class="toolbar" style="margin-bottom:16px">
          <div class="segmented">
            <button type="button" class="seg-btn ${isAudit ? 'active' : ''}" data-audit-tab="audit">管理操作审计</button>
            <button type="button" class="seg-btn ${!isAudit ? 'active' : ''}" data-audit-tab="events">运行异常与安全事件</button>
          </div>
        </div>
        ${bodyHTML}
      </div>
    `;

    if (isAudit) {
      const go = () => {
        state.auditQuery = $('auditSearchInput').value;
        state.auditResultFilter = $('auditResultSel').value;
        loadAuditSection();
      };
      $('auditFilterGo').addEventListener('click', go);
      $('auditResultSel').addEventListener('change', go);
      $('auditSearchInput').addEventListener('keydown', (e) => { if (e.key === 'Enter') go(); });
    } else {
      const go = () => {
        state.eventQuery = $('eventSearchInput').value;
        state.eventSeverityFilter = $('eventSevSel').value;
        loadAuditSection();
      };
      $('eventFilterGo').addEventListener('click', go);
      $('eventSevSel').addEventListener('change', go);
      $('eventSearchInput').addEventListener('keydown', (e) => { if (e.key === 'Enter') go(); });
    }
  }

  // ==================== 7. Users & RBAC Roles ====================
  async function loadRBACSection() {
    if (!hasPerm('users:read') && hasPerm('roles:read')) state.rbacSubTab = 'roles';
    if (!hasPerm('roles:read') && hasPerm('users:read')) state.rbacSubTab = 'users';

    const promises = [];
    if (hasPerm('users:read')) promises.push(api('users').then((r) => { state.users = r.users || []; }));
    if (hasAnyPerm(['roles:read', 'users:read'])) {
      promises.push(api('roles').then((r) => {
        state.roles = r.roles || [];
        state.permissionDefs = r.permissions || [];
      }));
    }
    await Promise.all(promises);
    renderRBACSection();
  }

  function renderRBACSection() {
    const canUsersRead = hasPerm('users:read');
    const canUsersWrite = hasPerm('users:write');
    const canRolesRead = hasPerm('roles:read');
    const canRolesWrite = hasPerm('roles:write');
    const isUsers = state.rbacSubTab === 'users';

    let bodyHTML = '';
    if (isUsers && canUsersRead) {
      const rows = state.users.map((u) => {
        const isSelf = state.user && u.id === state.user.id;
        return `<tr>
          <td>
            <div style="font-weight:600">${esc(u.username)} ${isSelf ? '<span class="badge badge-accent">当前账号</span>' : ''}</div>
            <div class="muted" style="font-size:12px">${esc(u.displayName || '—')}</div>
          </td>
          <td><span class="badge ${u.roleId === 'super_admin' ? 'badge-accent' : 'badge-neutral'}">${esc(u.roleName || u.roleId)}</span></td>
          <td>
            ${u.enabled ? '<span class="badge badge-ok">已启用</span>' : '<span class="badge badge-danger">已禁用</span>'}
            ${u.mustChangePassword ? '<span class="badge badge-warn" style="margin-left:4px">需改密</span>' : ''}
          </td>
          <td class="mono num">${esc(u.activeSessions || 0)}</td>
          <td class="mono muted" style="font-size:12px">${esc(fmtTime(u.lastLoginAt))}</td>
          <td>
            ${canUsersWrite ? `<div class="action-row">
              <button type="button" class="btn btn-secondary btn-xs" data-user-edit="${esc(u.id)}">编辑</button>
              <button type="button" class="btn btn-secondary btn-xs" data-user-toggle="${esc(u.id)}" data-enabled="${u.enabled ? '1' : '0'}" ${isSelf ? 'disabled title="当前登录账号不可自禁用"' : ''}>${u.enabled ? '禁用' : '启用'}</button>
              <button type="button" class="btn btn-warn-ghost btn-xs" data-user-reset="${esc(u.id)}">重置密码</button>
              <button type="button" class="btn btn-danger-ghost btn-xs" data-user-delete="${esc(u.id)}" ${isSelf ? 'disabled title="当前登录账号不可自删除"' : ''}>删除</button>
            </div>` : '<span class="muted">只读</span>'}
          </td>
        </tr>`;
      }).join('');

      bodyHTML = `
        <div class="toolbar" style="margin-bottom:14px">
          <span class="muted" style="font-size:12.5px">禁用、删除或变更角色会立即吊销该账号所有活跃会话。</span>
          ${canUsersWrite ? '<button type="button" id="addUserBtn" class="btn btn-primary btn-sm">+ 新增用户</button>' : ''}
        </div>
        ${rows ? `<div class="table-wrap"><table class="table">
          <thead><tr><th>账号 / 昵称</th><th>角色</th><th>状态</th><th>活跃会话</th><th>最近登录</th><th>操作</th></tr></thead>
          <tbody>${rows}</tbody>
        </table></div>` : '<div class="empty-state">暂无用户</div>'}
      `;
    } else if (canRolesRead) {
      const cards = state.roles.map((r) => `
        <div class="card" style="display:flex;flex-direction:column;gap:10px">
          <div class="card-header" style="margin-bottom:0">
            <div>
              <h4 class="card-title">${esc(r.name)} ${r.builtin ? '<span class="badge badge-neutral">系统内置</span>' : '<span class="badge badge-accent">自定义</span>'}</h4>
              <p class="card-subtitle mono">${esc(r.id)} · ${esc(r.userCount || 0)} 名用户</p>
            </div>
            ${canRolesWrite && !r.builtin ? `<div class="action-row">
              <button type="button" class="btn btn-secondary btn-xs" data-role-edit="${esc(r.id)}">编辑权限</button>
              <button type="button" class="btn btn-danger-ghost btn-xs" data-role-delete="${esc(r.id)}">删除</button>
            </div>` : ''}
          </div>
          <div class="secondary" style="font-size:12.5px">${esc(r.description || '无描述')}</div>
          <div class="toolbar-group" style="gap:5px">
            ${(r.permissions || []).map((p) => `<span class="badge badge-neutral mono" style="font-size:11px">${esc(p)}</span>`).join('') || '<span class="muted">无权限</span>'}
          </div>
        </div>
      `).join('');

      bodyHTML = `
        <div class="toolbar" style="margin-bottom:14px">
          <span class="muted" style="font-size:12.5px">系统内置角色（super_admin / operator / viewer）受保护不可删除或修改，可按需创建细粒度自定义角色。</span>
          ${canRolesWrite ? '<button type="button" id="addRoleBtn" class="btn btn-primary btn-sm">+ 新增自定义角色</button>' : ''}
        </div>
        <div class="grid-2">${cards}</div>
      `;
    }

    $('viewContainer').innerHTML = `
      <div class="card">
        <div class="toolbar" style="margin-bottom:16px">
          <div class="segmented">
            ${canUsersRead ? `<button type="button" class="seg-btn ${isUsers ? 'active' : ''}" data-rbac-tab="users">用户管理 (${esc(state.users.length)})</button>` : ''}
            ${canRolesRead ? `<button type="button" class="seg-btn ${!isUsers ? 'active' : ''}" data-rbac-tab="roles">角色与权限 (${esc(state.roles.length)})</button>` : ''}
          </div>
        </div>
        ${bodyHTML}
      </div>
    `;

    const addUserBtn = $('addUserBtn');
    if (addUserBtn) addUserBtn.addEventListener('click', openCreateUserModal);
    const addRoleBtn = $('addRoleBtn');
    if (addRoleBtn) addRoleBtn.addEventListener('click', () => openRoleEditorModal(null));
  }

  function openCreateUserModal() {
    const roleOptions = state.roles.map((r) => `<option value="${esc(r.id)}">${esc(r.name)} (${esc(r.id)})</option>`).join('');
    openModal({
      title: '新增控制台用户',
      bodyHTML: `
        <div class="field">
          <label for="newUserUsername">用户名</label>
          <input id="newUserUsername" class="input" placeholder="2-64 位字母数字及 . _ -" />
        </div>
        <div class="field">
          <label for="newUserDisplay">显示名称</label>
          <input id="newUserDisplay" class="input" placeholder="例如：运维值班账号" />
        </div>
        <div class="field">
          <label for="newUserRole">分配角色</label>
          <select id="newUserRole" class="select">${roleOptions}</select>
        </div>
        <div class="field">
          <label for="newUserPassword">初始密码（至少 8 位）</label>
          <input id="newUserPassword" type="password" class="input" placeholder="至少 8 个字符" autocomplete="new-password" />
        </div>
        <label style="display:flex;align-items:center;gap:8px;font-size:13px;cursor:pointer">
          <input id="newUserMustChange" type="checkbox" checked />
          <span>要求该用户首次登录时强制修改密码</span>
        </label>
      `,
      footerHTML: `
        <button type="button" class="btn btn-secondary" data-modal-cancel>取消</button>
        <button type="button" id="submitCreateUserBtn" class="btn btn-primary">创建用户</button>
      `,
      onOpen: () => {
        $('submitCreateUserBtn').addEventListener('click', async () => {
          const username = $('newUserUsername').value.trim();
          const displayName = $('newUserDisplay').value.trim();
          const roleId = $('newUserRole').value;
          const password = $('newUserPassword').value;
          const mustChangePassword = $('newUserMustChange').checked;
          if (!username || password.length < 8) {
            toast('请填写用户名及至少 8 位初始密码', 'warn');
            return;
          }
          try {
            await api('users', { method: 'POST', body: { username, displayName, roleId, password, mustChangePassword } });
            closeModal();
            toast('用户已创建', 'ok');
            loadRBACSection();
          } catch (err) {
            toast('创建失败：' + err.message, 'danger');
          }
        });
      }
    });
  }

  function openEditUserModal(userID) {
    const u = state.users.find((x) => x.id === userID);
    if (!u) return;
    const roleOptions = state.roles.map((r) => `<option value="${esc(r.id)}" ${r.id === u.roleId ? 'selected' : ''}>${esc(r.name)} (${esc(r.id)})</option>`).join('');
    openModal({
      title: '编辑用户 · ' + u.username,
      bodyHTML: `
        <div class="field">
          <label for="editUserDisplay">显示名称</label>
          <input id="editUserDisplay" class="input" value="${esc(u.displayName || '')}" />
        </div>
        <div class="field">
          <label for="editUserRole">角色</label>
          <select id="editUserRole" class="select">${roleOptions}</select>
          <div class="field-hint">变更角色后，该用户的现有会话将被立即吊销以使新权限生效。</div>
        </div>
      `,
      footerHTML: `
        <button type="button" class="btn btn-secondary" data-modal-cancel>取消</button>
        <button type="button" id="submitEditUserBtn" class="btn btn-primary">保存</button>
      `,
      onOpen: () => {
        $('submitEditUserBtn').addEventListener('click', async () => {
          const displayName = $('editUserDisplay').value.trim();
          const roleId = $('editUserRole').value;
          try {
            await api('users/' + encodeURIComponent(u.id), { method: 'PATCH', body: { displayName, roleId } });
            closeModal();
            toast('用户信息已更新', 'ok');
            loadRBACSection();
          } catch (err) {
            toast('更新失败：' + err.message, 'danger');
          }
        });
      }
    });
  }

  function openResetPasswordModal(userID) {
    const u = state.users.find((x) => x.id === userID);
    if (!u) return;
    openModal({
      title: '重置用户密码 · ' + u.username,
      bodyHTML: `
        <p style="margin:0">重置密码后，该用户所有已登录会话将立即失效，并强制在下次登录时修改密码。</p>
        <div class="field">
          <label for="resetPwCustom">自定义临时密码（留空则自动生成 16 位强随机密码）</label>
          <input id="resetPwCustom" type="text" class="input mono" placeholder="留空自动生成" autocomplete="off" />
        </div>
      `,
      footerHTML: `
        <button type="button" class="btn btn-secondary" data-modal-cancel>取消</button>
        <button type="button" id="confirmResetPwBtn" class="btn btn-primary">确认重置</button>
      `,
      onOpen: () => {
        $('confirmResetPwBtn').addEventListener('click', async () => {
          const password = $('resetPwCustom').value.trim();
          try {
            const res = await api(`users/${encodeURIComponent(u.id)}/reset-password`, {
              method: 'POST',
              body: password ? { password } : {}
            });
            openModal({
              title: '临时密码已生成（仅展示一次）',
              bodyHTML: `
                <div class="alert alert-ok">账号 <strong>${esc(u.username)}</strong> 密码已重置，所有旧会话已注销。</div>
                <div class="field">
                  <label>一次性临时密码</label>
                  <div class="toolbar-group">
                    <input class="input mono" value="${esc(res.temporaryPassword)}" readonly style="flex:1" />
                    <button type="button" id="copyTempPwBtn" class="btn btn-primary btn-sm">复制密码</button>
                  </div>
                </div>
              `,
              footerHTML: '<button type="button" class="btn btn-secondary" data-modal-cancel>我已妥善保存</button>',
              onOpen: () => {
                $('copyTempPwBtn').addEventListener('click', () => copyText(res.temporaryPassword, '临时密码已复制'));
              }
            });
            loadRBACSection();
          } catch (err) {
            toast('重置失败：' + err.message, 'danger');
          }
        });
      }
    });
  }

  function openDeleteUserModal(userID) {
    const u = state.users.find((x) => x.id === userID);
    if (!u) return;
    openModal({
      title: '删除用户',
      bodyHTML: `<p style="margin:0">确定要永久删除账号 <strong>${esc(u.username)}</strong> 吗？其所有活跃会话将立即失效。</p>`,
      footerHTML: `
        <button type="button" class="btn btn-secondary" data-modal-cancel>取消</button>
        <button type="button" id="confirmDelUserBtn" class="btn btn-danger">确认删除</button>
      `,
      onOpen: () => {
        $('confirmDelUserBtn').addEventListener('click', async () => {
          try {
            await api('users/' + encodeURIComponent(u.id), { method: 'DELETE' });
            closeModal();
            toast('用户已删除', 'ok');
            loadRBACSection();
          } catch (err) {
            toast('删除失败：' + err.message, 'danger');
          }
        });
      }
    });
  }

  function openRoleEditorModal(roleObj) {
    const isEdit = Boolean(roleObj);
    const selectedSet = new Set(roleObj ? (roleObj.permissions || []) : ['overview:read']);
    const groups = {};
    for (const d of state.permissionDefs) {
      if (!groups[d.group]) groups[d.group] = [];
      groups[d.group].push(d);
    }
    const matrixHTML = Object.entries(groups).map(([grpName, defs]) => `
      <div class="perm-group">
        <div class="perm-group-title">${esc(grpName)}</div>
        <div class="perm-items">
          ${defs.map((d) => `<label class="perm-check">
            <input type="checkbox" name="rolePerm" value="${esc(d.key)}" ${selectedSet.has(d.key) ? 'checked' : ''} />
            <span>${esc(d.label)}<span class="perm-key">${esc(d.key)}</span></span>
          </label>`).join('')}
        </div>
      </div>
    `).join('');

    openModal({
      title: isEdit ? `编辑自定义角色 · ${roleObj.name}` : '新增自定义角色',
      large: true,
      bodyHTML: `
        <div class="grid-2">
          <div class="field">
            <label for="roleIdInput">角色标识 ID</label>
            <input id="roleIdInput" class="input mono" value="${esc(roleObj ? roleObj.id : '')}" placeholder="例如 support_ops（留空自动生成）" ${isEdit ? 'disabled' : ''} />
          </div>
          <div class="field">
            <label for="roleNameInput">角色名称</label>
            <input id="roleNameInput" class="input" value="${esc(roleObj ? roleObj.name : '')}" placeholder="例如：空间值班支持" />
          </div>
        </div>
        <div class="field">
          <label for="roleDescInput">角色描述</label>
          <input id="roleDescInput" class="input" value="${esc(roleObj ? (roleObj.description || '') : '')}" placeholder="简述该角色的适用场景与权限边界" />
        </div>
        <div class="field">
          <label>权限矩阵</label>
          <div class="perm-groups">${matrixHTML}</div>
        </div>
      `,
      footerHTML: `
        <button type="button" class="btn btn-secondary" data-modal-cancel>取消</button>
        <button type="button" id="saveRoleBtn" class="btn btn-primary">${isEdit ? '保存权限' : '创建角色'}</button>
      `,
      onOpen: (bodyEl) => {
        $('saveRoleBtn').addEventListener('click', async () => {
          const id = $('roleIdInput').value.trim();
          const name = $('roleNameInput').value.trim();
          const description = $('roleDescInput').value.trim();
          const permissions = Array.from(bodyEl.querySelectorAll('input[name="rolePerm"]:checked')).map((el) => el.value);
          if (!name) {
            toast('请填写角色名称', 'warn');
            return;
          }
          try {
            if (isEdit) {
              await api('roles/' + encodeURIComponent(roleObj.id), { method: 'PATCH', body: { name, description, permissions } });
              toast('角色权限已更新', 'ok');
            } else {
              await api('roles', { method: 'POST', body: { id, name, description, permissions } });
              toast('自定义角色已创建', 'ok');
            }
            closeModal();
            loadRBACSection();
          } catch (err) {
            toast('保存失败：' + err.message, 'danger');
          }
        });
      }
    });
  }

  function openDeleteRoleModal(roleID) {
    const r = state.roles.find((x) => x.id === roleID);
    if (!r) return;
    openModal({
      title: '删除自定义角色',
      bodyHTML: `<p style="margin:0">确定要删除自定义角色 <strong>${esc(r.name)}</strong> (<span class="mono">${esc(r.id)}</span>) 吗？若仍有用户绑定该角色，删除将被拒绝。</p>`,
      footerHTML: `
        <button type="button" class="btn btn-secondary" data-modal-cancel>取消</button>
        <button type="button" id="confirmDelRoleBtn" class="btn btn-danger">确认删除</button>
      `,
      onOpen: () => {
        $('confirmDelRoleBtn').addEventListener('click', async () => {
          try {
            await api('roles/' + encodeURIComponent(r.id), { method: 'DELETE' });
            closeModal();
            toast('角色已删除', 'ok');
            loadRBACSection();
          } catch (err) {
            toast('删除失败：' + err.message, 'danger');
          }
        });
      }
    });
  }

  // ==================== 8. System Health & Config ====================
  async function loadSystem() {
    state.systemInfo = await api('system');
    renderSystem();
  }

  function renderSystem() {
    const sys = state.systemInfo;
    if (!sys) return;
    const lim = sys.limits || {};
    $('viewContainer').innerHTML = `
      <div class="kpi-grid">
        <div class="kpi-card">
          <div class="kpi-label">Go 运行时版本</div>
          <div class="kpi-value" style="font-size:19px">${esc(sys.goVersion)}</div>
          <div class="kpi-sub mono">${esc(sys.goos)}/${esc(sys.goarch)} · ${esc(sys.numCPU)} CPU</div>
        </div>
        <div class="kpi-card">
          <div class="kpi-label">活跃 Goroutines</div>
          <div class="kpi-value">${esc(sys.goroutines)}</div>
          <div class="kpi-sub">GC 周期 ${esc(sys.gcCycles)}</div>
        </div>
        <div class="kpi-card">
          <div class="kpi-label">堆内存 Heap Alloc / Sys</div>
          <div class="kpi-value" style="font-size:19px">${esc((sys.heapAllocMB || 0).toFixed(1))} MB</div>
          <div class="kpi-sub mono">HeapSys ${esc((sys.heapSysMB || 0).toFixed(1))} MB · Sys ${esc((sys.sysMemMB || 0).toFixed(1))} MB</div>
        </div>
        <div class="kpi-card">
          <div class="kpi-label">运行时长</div>
          <div class="kpi-value" style="font-size:19px">${esc(fmtDuration(sys.uptimeSec))}</div>
          <div class="kpi-sub mono">启动于 ${esc(fmtTime(sys.startedAt))}</div>
        </div>
      </div>

      <div class="card">
        <div class="card-header"><h3 class="card-title">服务运行模式</h3></div>
        <div class="kv-grid-3">
          <div class="kv-item"><div class="kv-key">盲信箱存储模式</div><div class="kv-val">${sys.syncEnabled ? '<span class="badge badge-ok">持久化磁盘存储</span>' : '<span class="badge badge-neutral">纯内存无状态模式</span>'}</div></div>
          <div class="kv-item"><div class="kv-key">控制台监听模式</div><div class="kv-val mono">${esc(sys.adminListenerMode)}</div></div>
          <div class="kv-item"><div class="kv-key">认证与会话模式</div><div class="kv-val"><span class="badge badge-accent">账号密码 · HttpOnly Cookie</span></div></div>
          <div class="kv-item"><div class="kv-key">对外 PublicBaseURL</div><div class="kv-val mono">${esc(sys.publicBaseURL || '自动根据请求推导')}</div></div>
          <div class="kv-item"><div class="kv-key">懒加载磁盘扫描次数</div><div class="kv-val mono">${esc(sys.diskScanCount || 0)}</div></div>
          <div class="kv-item"><div class="kv-key">服务端时间 (本地格式化)</div><div class="kv-val mono">${esc(fmtTime(sys.serverTimeMs))}</div></div>
        </div>
      </div>

      <div class="card">
        <div class="card-header"><h3 class="card-title">安全限流与配额参数参考</h3></div>
        <div class="kv-grid-3">
          <div class="kv-item"><div class="kv-key">单主机最大并发隧道流</div><div class="kv-val mono">${esc(lim.maxConcurrentStreamsPerHost)} streams</div></div>
          <div class="kv-item"><div class="kv-key">登录防暴破限流 (每IP/分)</div><div class="kv-val mono">${esc(lim.adminAuthFailLimitPerMin)} 次失败</div></div>
          <div class="kv-item"><div class="kv-key">空间初始化限流 (每IP/分)</div><div class="kv-val mono">${esc(lim.syncInitRateLimitPerMin)} 次</div></div>
          <div class="kv-item"><div class="kv-key">配对 / 路由查询限流 (每IP/分)</div><div class="kv-val mono">${esc(lim.pairRateLimitPerMin)} / ${esc(lim.routesRateLimitPerMin)} 次</div></div>
          <div class="kv-item"><div class="kv-key">默认同步空间配额</div><div class="kv-val mono">${esc(fmtBytes(lim.defaultSyncQuotaBytes))}</div></div>
          <div class="kv-item"><div class="kv-key">单同步对象体积上限</div><div class="kv-val mono">${esc(fmtBytes(lim.maxSyncObjectBytes))}</div></div>
          <div class="kv-item"><div class="kv-key">隧道 HTTP / 管理台 JSON 上限</div><div class="kv-val mono">${esc(fmtBytes(lim.maxHTTPBodyBytes))} / ${esc(fmtBytes(lim.maxAdminJSONBodyBytes))}</div></div>
          <div class="kv-item"><div class="kv-key">租约豁免上限 (数量 / 总大小 / TTL)</div><div class="kv-val mono">${esc(lim.maxActiveLeasesPerSpace)} 个 / ${esc(fmtBytes(lim.maxExemptLeaseTotalBytes))} / ${esc(lim.maxLeaseTTLSec)}s</div></div>
          <div class="kv-item"><div class="kv-key">防重放时钟偏差窗口</div><div class="kv-val mono">±${esc(Math.round((lim.maxClockSkewMs || 0) / 1000))}s</div></div>
        </div>
      </div>
    `;
  }

  // ==================== Change Password Modal ====================
  function openChangePasswordModal(forced = false) {
    openModal({
      title: forced ? '首次登录必须修改初始密码' : '修改当前账号密码',
      locked: forced,
      bodyHTML: `
        ${forced ? '<div class="alert alert-warn">为保障中继安全，当前账号在完成改密前无法访问控制台业务数据。</div>' : ''}
        <div class="field">
          <label for="cpCurrent">当前密码</label>
          <input id="cpCurrent" type="password" class="input" autocomplete="current-password" />
        </div>
        <div class="field">
          <label for="cpNew">新密码（至少 8 位）</label>
          <input id="cpNew" type="password" class="input" autocomplete="new-password" />
        </div>
        <div class="field">
          <label for="cpConfirm">确认新密码</label>
          <input id="cpConfirm" type="password" class="input" autocomplete="new-password" />
        </div>
        <div id="cpError" class="alert alert-danger hidden"></div>
      `,
      footerHTML: `
        ${forced ? '<button type="button" id="cpLogoutBtn" class="btn btn-ghost">退出登录</button>' : '<button type="button" class="btn btn-secondary" data-modal-cancel>取消</button>'}
        <button type="button" id="cpSubmitBtn" class="btn btn-primary">确认修改密码</button>
      `,
      onOpen: () => {
        const logoutBtn = $('cpLogoutBtn');
        if (logoutBtn) logoutBtn.addEventListener('click', doLogout);

        $('cpSubmitBtn').addEventListener('click', async () => {
          const cur = $('cpCurrent').value;
          const nw = $('cpNew').value;
          const cf = $('cpConfirm').value;
          const errEl = $('cpError');
          errEl.classList.add('hidden');
          if (!cur || nw.length < 8) {
            errEl.textContent = '请输入当前密码，且新密码不少于 8 个字符。';
            errEl.classList.remove('hidden');
            return;
          }
          if (nw !== cf) {
            errEl.textContent = '两次输入的新密码不一致。';
            errEl.classList.remove('hidden');
            return;
          }
          try {
            const res = await api('auth/change-password', {
              method: 'POST',
              body: { currentPassword: cur, newPassword: nw }
            });
            state.user = res.user || state.user;
            if (state.user) state.user.mustChangePassword = false;
            closeModal(true);
            toast(`密码已更新（已注销其他 ${res.revokedSessions || 0} 个会话）`, 'ok');
            renderUserChrome();
            renderSidebar();
            loadActiveSection();
          } catch (err) {
            errEl.textContent = err.message || '修改密码失败';
            errEl.classList.remove('hidden');
          }
        });
      }
    });
  }

  function renderChip(kind, value, label, activeValue) {
    return `<button type="button" class="chip ${activeValue === value ? 'active' : ''}" data-chip-kind="${esc(kind)}" data-chip-val="${esc(value)}">${esc(label)}</button>`;
  }

  async function doLogout() {
    stopAutoRefresh();
    try { await api('auth/logout', { method: 'POST' }); } catch (_) {}
    state.user = null;
    closeDrawer();
    closeModal(true);
    showLogin();
  }

  // ==================== Global Event Wiring ====================
  function bindEvents() {
    // Login form
    $('loginForm').addEventListener('submit', async (e) => {
      e.preventDefault();
      const username = $('loginUsername').value.trim();
      const password = $('loginPassword').value;
      const errEl = $('loginError');
      const btn = $('loginSubmitBtn');
      errEl.classList.add('hidden');
      btn.disabled = true;
      btn.textContent = '登录中...';
      try {
        const res = await api('auth/login', { method: 'POST', body: { username, password } });
        state.user = res.user;
        showApp();
        if (state.user && state.user.mustChangePassword) {
          openChangePasswordModal(true);
        } else {
          await refreshBadgeCounts();
          await loadActiveSection();
        }
      } catch (err) {
        errEl.textContent = err.message || '登录失败';
        errEl.classList.remove('hidden');
      } finally {
        btn.disabled = false;
        btn.textContent = '登录控制台';
      }
    });

    $('toggleLoginPw').addEventListener('click', () => {
      const inp = $('loginPassword');
      const show = inp.type === 'password';
      inp.type = show ? 'text' : 'password';
      $('toggleLoginPw').textContent = show ? '隐藏' : '显示';
    });

    // Sidebar toggle
    $('sidebarToggleBtn').addEventListener('click', () => {
      const shell = $('appShell');
      if (window.innerWidth <= 900) {
        const opening = !shell.classList.contains('sidebar-open');
        shell.classList.toggle('sidebar-open', opening);
        $('sidebarBackdrop').classList.toggle('hidden', !opening);
      } else {
        shell.classList.toggle('sidebar-collapsed');
      }
    });
    $('sidebarBackdrop').addEventListener('click', closeMobileSidebar);

    // Sidebar nav clicks
    $('sidebarNav').addEventListener('click', (e) => {
      const btn = e.target.closest('[data-nav]');
      if (!btn) return;
      switchSection(btn.getAttribute('data-nav'));
    });

    // Header actions
    $('refreshBtn').addEventListener('click', () => loadActiveSection());
    $('themeToggleBtn').addEventListener('click', toggleTheme);
    $('autoRefreshToggle').addEventListener('change', (e) => {
      if (e.target.checked) startAutoRefresh();
      else stopAutoRefresh();
    });

    // User dropdown
    $('userMenuBtn').addEventListener('click', (e) => {
      e.stopPropagation();
      const dd = $('userDropdown');
      const open = dd.classList.toggle('hidden') === false;
      $('userMenuBtn').setAttribute('aria-expanded', open ? 'true' : 'false');
    });
    document.addEventListener('click', (e) => {
      if (!$('userMenuWrap').contains(e.target)) {
        $('userDropdown').classList.add('hidden');
        $('userMenuBtn').setAttribute('aria-expanded', 'false');
      }
    });
    $('openChangePwBtn').addEventListener('click', () => {
      $('userDropdown').classList.add('hidden');
      openChangePasswordModal(false);
    });
    $('logoutBtn').addEventListener('click', doLogout);

    // Drawer & Modal close
    $('drawerCloseBtn').addEventListener('click', closeDrawer);
    $('drawerOverlay').addEventListener('click', (e) => {
      if (e.target === $('drawerOverlay')) closeDrawer();
    });
    $('modalCloseBtn').addEventListener('click', () => closeModal(false));
    $('modalOverlay').addEventListener('click', (e) => {
      if (e.target === $('modalOverlay')) closeModal(false);
      if (e.target.closest('[data-modal-cancel]')) closeModal(false);
    });
    document.addEventListener('keydown', (e) => {
      if (e.key === 'Escape') {
        if (!$('modalOverlay').classList.contains('hidden')) closeModal(false);
        else if (!$('drawerOverlay').classList.contains('hidden')) closeDrawer();
      }
    });

    // Delegated clicks inside main view container
    $('viewContainer').addEventListener('click', async (e) => {
      const copyBtn = e.target.closest('[data-copy]');
      if (copyBtn) {
        e.stopPropagation();
        copyText(copyBtn.getAttribute('data-copy'));
        return;
      }

      const gotoBtn = e.target.closest('[data-goto]');
      if (gotoBtn) {
        switchSection(gotoBtn.getAttribute('data-goto'));
        return;
      }

      const chip = e.target.closest('[data-chip-kind]');
      if (chip) {
        const kind = chip.getAttribute('data-chip-kind');
        const val = chip.getAttribute('data-chip-val');
        state[kind] = val;
        if (kind === 'spaceFilter') renderSpaces();
        if (kind === 'inviteFilter') renderInvites();
        return;
      }

      const spEdit = e.target.closest('[data-space-edit]');
      if (spEdit) { e.stopPropagation(); openEditSpaceModal(spEdit.getAttribute('data-space-edit')); return; }

      const spFreeze = e.target.closest('[data-space-freeze]');
      if (spFreeze) {
        e.stopPropagation();
        openFreezeSpaceModal(spFreeze.getAttribute('data-space-freeze'), spFreeze.getAttribute('data-frozen') === '1');
        return;
      }

      const spDel = e.target.closest('[data-space-delete]');
      if (spDel) { e.stopPropagation(); openDeleteSpaceModal(spDel.getAttribute('data-space-delete')); return; }

      const spDetailBtn = e.target.closest('button[data-space-detail]');
      if (spDetailBtn) {
        e.stopPropagation();
        openSpaceDetailDrawer(spDetailBtn.getAttribute('data-space-detail'));
        return;
      }

      const spDetail = e.target.closest('[data-space-detail]');
      if (spDetail && !e.target.closest('[data-stop="1"]')) {
        openSpaceDetailDrawer(spDetail.getAttribute('data-space-detail'));
        return;
      }

      const hostDisc = e.target.closest('[data-host-disconnect]');
      if (hostDisc) {
        openDisconnectHostModal(hostDisc.getAttribute('data-host-disconnect'), hostDisc.getAttribute('data-host-name'));
        return;
      }

      const regCard = e.target.closest('[data-reg-mode]');
      if (regCard && !regCard.disabled) {
        const mode = regCard.getAttribute('data-reg-mode');
        if (mode !== state.registrationMode) {
          try {
            await api('config', { method: 'PATCH', body: { registrationMode: mode } });
            state.registrationMode = mode;
            toast('注册准入模式已更新为 ' + mode, 'ok');
            renderInvites();
          } catch (err) {
            toast('更新失败：' + err.message, 'danger');
          }
        }
        return;
      }

      const invRevoke = e.target.closest('[data-invite-revoke]');
      if (invRevoke) { openRevokeInviteModal(invRevoke.getAttribute('data-invite-revoke')); return; }

      const auditTab = e.target.closest('[data-audit-tab]');
      if (auditTab) {
        state.auditSubTab = auditTab.getAttribute('data-audit-tab');
        loadAuditSection();
        return;
      }

      const rbacTab = e.target.closest('[data-rbac-tab]');
      if (rbacTab) {
        state.rbacSubTab = rbacTab.getAttribute('data-rbac-tab');
        renderRBACSection();
        return;
      }

      const uEdit = e.target.closest('[data-user-edit]');
      if (uEdit) { openEditUserModal(uEdit.getAttribute('data-user-edit')); return; }

      const uToggle = e.target.closest('[data-user-toggle]');
      if (uToggle) {
        const id = uToggle.getAttribute('data-user-toggle');
        const nextEnabled = uToggle.getAttribute('data-enabled') !== '1';
        try {
          await api('users/' + encodeURIComponent(id), { method: 'PATCH', body: { enabled: nextEnabled } });
          toast(nextEnabled ? '账号已启用' : '账号已禁用并注销其会话', 'ok');
          loadRBACSection();
        } catch (err) {
          toast('操作失败：' + err.message, 'danger');
        }
        return;
      }

      const uReset = e.target.closest('[data-user-reset]');
      if (uReset) { openResetPasswordModal(uReset.getAttribute('data-user-reset')); return; }

      const uDel = e.target.closest('[data-user-delete]');
      if (uDel) { openDeleteUserModal(uDel.getAttribute('data-user-delete')); return; }

      const rEdit = e.target.closest('[data-role-edit]');
      if (rEdit) {
        const roleObj = state.roles.find((r) => r.id === rEdit.getAttribute('data-role-edit'));
        if (roleObj) openRoleEditorModal(roleObj);
        return;
      }

      const rDel = e.target.closest('[data-role-delete]');
      if (rDel) { openDeleteRoleModal(rDel.getAttribute('data-role-delete')); return; }
    });
  }

  // ==================== Boot ====================
  async function boot() {
    updateThemeButton();
    bindEvents();
    try {
      const me = await api('auth/me');
      state.user = me;
      showApp();
      if (me.mustChangePassword) {
        openChangePasswordModal(true);
      } else {
        await refreshBadgeCounts();
        await loadActiveSection();
      }
    } catch (_) {
      showLogin();
    }
  }

  boot();
})();
