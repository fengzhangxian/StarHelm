'use strict';

(function () {
  const ADMIN_BASE = window.__ADMIN_BASE__ || (function () {
    let p = window.location.pathname.replace(/\/index\.html$/, '').replace(/\/+$/, '');
    if (!p.endsWith('/admin')) p = (p === '/' ? '' : p) + '/admin';
    return p;
  })();

  // ==================== Navigation & Localization Maps ====================
  const NAV_GROUPS = [
    {
      label: '实时监控',
      items: [
        { id: 'overview', label: '运行总览', subtitle: '零知识盲信箱、在线隧道与系统健康概览', perm: ['overview:read'], icon: 'grid' },
        { id: 'spaces', label: '同步空间', subtitle: '加密空间容量配额、在线终端、活跃租约与冻结治理', perm: ['spaces:read'], badgeKey: 'spaces', icon: 'layers' },
        { id: 'hosts', label: '在线电脑', subtitle: 'Connect 反向隧道桌面主机、可用路由与并发流监控', perm: ['hosts:read'], badgeKey: 'hosts', icon: 'monitor' }
      ]
    },
    {
      label: '准入与通知',
      items: [
        { id: 'invites', label: '邀请与准入', subtitle: '新空间注册准入策略与一次性邀请码签发吊销', perm: ['invites:read'], icon: 'ticket' },
        { id: 'push', label: '推送通道', subtitle: 'APNs / FCM / Expo / Webhook 离线推送状态与投递统计', perm: ['push:read'], icon: 'bell' }
      ]
    },
    {
      label: '治理与系统',
      items: [
        { id: 'audit', label: '审计与事件', subtitle: '控制台管理操作审计记录与运行时安全异常事件', perm: ['audit:read'], icon: 'shield' },
        { id: 'rbac', label: '用户与权限', subtitle: '控制台管理员账号、内置角色与细粒度 RBAC 权限矩阵', perm: ['users:read', 'roles:read'], icon: 'users' },
        { id: 'system', label: '系统状态', subtitle: 'Go 运行时资源、服务运行模式与安全限流配额参数', perm: ['system:read'], icon: 'cpu' }
      ]
    }
  ];

  const ALL_NAV_ITEMS = NAV_GROUPS.reduce((acc, g) => acc.concat(g.items), []);

  const ROLE_LABELS = {
    super_admin: '超级管理员',
    operator: '运维管理员',
    viewer: '只读审计员'
  };

  const REG_MODE_LABELS = {
    invite_only: '仅邀请码',
    open: '开放注册',
    closed: '关闭注册'
  };

  const LISTENER_LABELS = {
    mounted_on_main: '同端口挂载 (/admin)',
    dedicated_listener: '独立管理端口',
    dedicated_admin_addr: '独立管理端口'
  };

  const MEMBER_ROLE_LABELS = {
    desktop_admin: '桌面主控',
    mobile_client: '移动终端'
  };

  const ROUTE_KIND_LABELS = {
    lan: '局域网直连',
    tailscale: 'Tailscale',
    relay: '中继转发'
  };

  const ACTION_LABELS = {
    'auth.login': { label: '管理员登录', cat: 'auth', catLabel: '认证安全', tone: 'badge-accent' },
    'auth.logout': { label: '退出登录', cat: 'auth', catLabel: '认证安全', tone: 'badge-neutral' },
    'auth.change_password': { label: '修改个人密码', cat: 'auth', catLabel: '认证安全', tone: 'badge-info' },
    'rbac.denied': { label: '权限校验拦截', cat: 'auth', catLabel: '认证安全', tone: 'badge-danger' },
    'space.update': { label: '更新空间配置', cat: 'spaces', catLabel: '同步空间', tone: 'badge-info' },
    'space.freeze': { label: '冻结空间', cat: 'spaces', catLabel: '同步空间', tone: 'badge-warn' },
    'space.unfreeze': { label: '解冻空间', cat: 'spaces', catLabel: '同步空间', tone: 'badge-ok' },
    'space.delete': { label: '删除空间', cat: 'spaces', catLabel: '同步空间', tone: 'badge-danger' },
    'space.sweep_leases': { label: '清理过期租约', cat: 'spaces', catLabel: '同步空间', tone: 'badge-neutral' },
    'host.disconnect': { label: '断开主机隧道', cat: 'hosts', catLabel: '在线电脑', tone: 'badge-warn' },
    'invite.create': { label: '签发邀请码', cat: 'invites', catLabel: '邀请准入', tone: 'badge-ok' },
    'invite.revoke': { label: '吊销邀请码', cat: 'invites', catLabel: '邀请准入', tone: 'badge-danger' },
    'config.registration_mode': { label: '变更准入策略', cat: 'system', catLabel: '系统配置', tone: 'badge-warn' },
    'config.update': { label: '变更准入策略', cat: 'system', catLabel: '系统配置', tone: 'badge-warn' },
    'user.create': { label: '新建用户', cat: 'rbac', catLabel: '用户权限', tone: 'badge-ok' },
    'user.update': { label: '编辑用户', cat: 'rbac', catLabel: '用户权限', tone: 'badge-info' },
    'user.delete': { label: '删除用户', cat: 'rbac', catLabel: '用户权限', tone: 'badge-danger' },
    'user.reset_password': { label: '重置用户密码', cat: 'rbac', catLabel: '用户权限', tone: 'badge-warn' },
    'role.create': { label: '新建角色', cat: 'rbac', catLabel: '用户权限', tone: 'badge-ok' },
    'role.update': { label: '编辑角色', cat: 'rbac', catLabel: '用户权限', tone: 'badge-info' },
    'role.delete': { label: '删除角色', cat: 'rbac', catLabel: '用户权限', tone: 'badge-danger' }
  };

  const AUDIT_CATEGORIES = [
    { id: '', label: '全部模块' },
    { id: 'auth', label: '认证安全' },
    { id: 'spaces', label: '同步空间' },
    { id: 'hosts', label: '在线电脑' },
    { id: 'invites', label: '邀请准入' },
    { id: 'rbac', label: '用户权限' },
    { id: 'system', label: '系统配置' }
  ];

  const EVENT_CAT_LABELS = {
    auth: '认证安全',
    rate_limit: '频控限流',
    sync: '盲信箱同步',
    tunnel: 'Connect 隧道',
    host: '主机隧道',
    replay: '防重放校验',
    push: '离线推送',
    system: '系统运行'
  };

  const INVITE_STATUS_LABELS = {
    active: '可用',
    used: '已使用',
    expired: '已过期',
    revoked: '已吊销',
    disabled: '已禁用',
    exhausted: '已用完',
    pending: '待生效',
    unknown: '未知状态'
  };

  const EVENT_SOURCE_LABELS = {
    push: '离线推送',
    bark: 'Bark 推送',
    webhook: 'Webhook 推送',
    ntfy: 'Ntfy 推送',
    system: '系统内部',
    relay: '中继服务',
    admin: '管理后台',
    builtin: '内置服务',
    unknown: '未知来源'
  };

  function formatEventSource(src) {
    const raw = String(src || '').trim();
    if (!raw) return '系统内部';
    return EVENT_SOURCE_LABELS[raw.toLowerCase()] || raw;
  }

  function humanizeAdminError(err) {
    const raw = String(err?.message || err || '').trim();
    if (!raw) return '操作失败，请稍后重试';
    if (/failed to fetch|networkerror|load failed|network request failed/i.test(raw)) {
      return '网络连接中断，请检查服务状态';
    }
    if (/aborterror|aborted/i.test(raw)) {
      return '请求已取消';
    }
    if (/timeout|timed out|deadline exceeded/i.test(raw)) {
      return '请求超时，请稍后重试';
    }
    if (/^HTTP 502\b/i.test(raw)) return '网关暂不可用 (502)，请稍后重试';
    if (/^HTTP 503\b/i.test(raw)) return '服务暂时不可用 (503)，请稍后重试';
    if (/^HTTP 504\b/i.test(raw)) return '服务响应超时 (504)，请稍后重试';
    if (/^HTTP 429\b/i.test(raw)) return '请求过于频繁，请稍后再试';
    if (/^HTTP 403\b/i.test(raw)) return '无权限执行当前操作';
    return raw;
  }

  const PERM_LABELS = {
    'overview:read': '查看运行总览',
    'spaces:read': '查看同步空间',
    'spaces:write': '编辑空间与租约',
    'spaces:delete': '永久删除空间',
    'hosts:read': '查看在线电脑',
    'hosts:disconnect': '强制断开主机',
    'invites:read': '查看邀请与策略',
    'invites:write': '签发/吊销邀请码',
    'push:read': '查看推送通道',
    'audit:read': '查看审计与事件',
    'users:read': '查看用户列表',
    'users:write': '管理用户账号',
    'roles:read': '查看角色权限',
    'roles:write': '管理自定义角色',
    'system:read': '查看系统状态',
    'system:write': '修改系统配置'
  };

  const PERM_GROUPS = [
    { name: '总览与监控', keys: ['overview:read'] },
    { name: '同步空间', keys: ['spaces:read', 'spaces:write', 'spaces:delete'] },
    { name: '在线电脑', keys: ['hosts:read', 'hosts:disconnect'] },
    { name: '邀请与准入', keys: ['invites:read', 'invites:write'] },
    { name: '推送与审计', keys: ['push:read', 'audit:read'] },
    { name: '用户与权限', keys: ['users:read', 'users:write', 'roles:read', 'roles:write'] },
    { name: '系统配置', keys: ['system:read', 'system:write'] }
  ];

  const PUSH_CHANNEL_META = {
    apns: {
      title: 'Apple APNs',
      subtitle: 'iOS / iPadOS 原生离线推送通道',
      icon: 'apple',
      envVars: [
        { key: 'APNS_KEY_PATH', desc: 'Apple .p8 私钥文件路径' },
        { key: 'APNS_KEY_ID', desc: 'Apple 开发者 Key ID' },
        { key: 'APNS_TEAM_ID', desc: 'Apple Team ID' },
        { key: 'APNS_BUNDLE_ID', desc: 'iOS 应用 Bundle ID' },
        { key: 'APNS_SANDBOX', desc: '可选，true 启用沙盒环境' }
      ]
    },
    fcm: {
      title: 'Google FCM v1',
      subtitle: 'Android Firebase HTTP v1 推送通道',
      icon: 'android',
      envVars: [
        { key: 'FCM_SERVICE_ACCOUNT_PATH', desc: 'Firebase 服务账号 JSON 文件路径' },
        { key: 'FCM_SERVICE_ACCOUNT_JSON', desc: '或直接注入服务账号 JSON 内容' },
        { key: 'FCM_SERVER_URL', desc: '可选，自定义 FCM v1 投递地址' },
        { key: 'FCM_BEARER', desc: '可选，静态 Bearer Token 鉴权' }
      ]
    },
    expo: {
      title: 'Expo Push',
      subtitle: '跨端 Expo Push 托管转发服务',
      icon: 'send',
      envVars: []
    },
    webhook: {
      title: 'Webhook 通知',
      subtitle: '支持 Bark / 钉钉 / ntfy 等自定义回调',
      icon: 'webhook',
      envVars: []
    }
  };

  const PUSH_DETAIL_LABELS = {
    bundleId: 'Bundle ID',
    teamId: 'Team ID',
    keyId: 'Key ID',
    env: '运行环境',
    authMode: '鉴权方式',
    projectId: 'Firebase 项目',
    endpoint: '投递端点',
    mode: '投递模式'
  };

  const PUSH_DETAIL_VAL_LABELS = {
    sandbox: '沙盒环境 (Sandbox)',
    production: '生产环境 (Production)',
    service_account: '服务账号 JSON',
    static_bearer: '静态令牌 (Bearer)'
  };

  // ==================== Crisp Inline SVG Icons (all with explicit width/height) ====================
  const ICONS = {
    grid: '<svg width="17" height="17" class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="3" width="7" height="7" rx="1.5"/><rect x="14" y="3" width="7" height="7" rx="1.5"/><rect x="14" y="14" width="7" height="7" rx="1.5"/><rect x="3" y="14" width="7" height="7" rx="1.5"/></svg>',
    layers: '<svg width="17" height="17" class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><polygon points="12 2 2 7 12 12 22 7 12 2"/><polyline points="2 17 12 22 22 17"/><polyline points="2 12 12 17 22 12"/></svg>',
    monitor: '<svg width="17" height="17" class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="2" y="3" width="20" height="14" rx="2"/><line x1="8" y1="21" x2="16" y2="21"/><line x1="12" y1="17" x2="12" y2="21"/></svg>',
    ticket: '<svg width="17" height="17" class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M2 9a3 3 0 0 1 0 6v2a2 2 0 0 0 2 2h16a2 2 0 0 0 2-2v-2a3 3 0 0 1 0-6V7a2 2 0 0 0-2-2H4a2 2 0 0 0-2 2Z"/><path d="M13 5v2"/><path d="M13 17v2"/><path d="M13 11v2"/></svg>',
    bell: '<svg width="17" height="17" class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M6 8a6 6 0 0 1 12 0c0 7 3 9 3 9H3s3-2 3-9"/><path d="M10.3 21a1.94 1.94 0 0 0 3.4 0"/></svg>',
    shield: '<svg width="17" height="17" class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z"/></svg>',
    users: '<svg width="17" height="17" class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2"/><circle cx="9" cy="7" r="4"/><path d="M22 21v-2a4 4 0 0 0-3-3.87"/><path d="M16 3.13a4 4 0 0 1 0 7.75"/></svg>',
    cpu: '<svg width="17" height="17" class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="4" y="4" width="16" height="16" rx="2"/><rect x="9" y="9" width="6" height="6"/><line x1="9" y1="1" x2="9" y2="4"/><line x1="15" y1="1" x2="15" y2="4"/><line x1="9" y1="20" x2="9" y2="23"/><line x1="15" y1="20" x2="15" y2="23"/><line x1="20" y1="9" x2="23" y2="9"/><line x1="20" y1="14" x2="23" y2="14"/><line x1="1" y1="9" x2="4" y2="9"/><line x1="1" y1="14" x2="4" y2="14"/></svg>',
    sun: '<svg width="14" height="14" class="btn-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="4"/><path d="M12 2v2"/><path d="M12 20v2"/><path d="m4.93 4.93 1.41 1.41"/><path d="m17.66 17.66 1.41 1.41"/><path d="M2 12h2"/><path d="M20 12h2"/><path d="m6.34 17.66-1.41 1.41"/><path d="m19.07 4.93-1.41 1.41"/></svg>',
    moon: '<svg width="14" height="14" class="btn-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M21 12.79A9 9 0 1 1 11.21 3 7 7 0 0 0 21 12.79z"/></svg>',
    eye: '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><path d="M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7-10-7-10-7Z"/><circle cx="12" cy="12" r="3"/></svg>',
    eyeOff: '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><path d="M17.94 17.94A10.07 10.07 0 0 1 12 20c-7 0-11-8-11-8a18.45 18.45 0 0 1 5.06-5.94"/><path d="M9.9 4.24A9.12 9.12 0 0 1 12 4c7 0 11 8 11 8a18.5 18.5 0 0 1-2.16 3.19"/><line x1="1" y1="1" x2="23" y2="23"/></svg>',
    copy: '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="9" y="9" width="13" height="13" rx="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/></svg>',
    search: '<svg width="15" height="15" class="search-box-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="11" cy="11" r="8"/><line x1="21" y1="21" x2="16.65" y2="16.65"/></svg>',
    close: '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round"><line x1="18" y1="6" x2="6" y2="18"/><line x1="6" y1="6" x2="18" y2="18"/></svg>',
    check: '<svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="3" stroke-linecap="round" stroke-linejoin="round"><polyline points="20 6 9 17 4 12"/></svg>',
    database: '<svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><ellipse cx="12" cy="5" rx="9" ry="3"/><path d="M21 12c0 1.66-4 3-9 3s-9-1.34-9-3"/><path d="M3 5v14c0 1.66 4 3 9 3s9-1.34 9-3V5"/></svg>',
    activity: '<svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><polyline points="22 12 18 12 15 21 9 3 6 12 2 12"/></svg>',
    clock: '<svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="10"/><polyline points="12 6 12 12 16 14"/></svg>',
    wifi: '<svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><path d="M5 12.55a11 11 0 0 1 14.08 0"/><path d="M1.42 9a16 16 0 0 1 21.16 0"/><path d="M8.53 16.11a6 6 0 0 1 6.95 0"/><line x1="12" y1="20" x2="12.01" y2="20"/></svg>',
    download: '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4"/><polyline points="7 10 12 15 17 10"/><line x1="12" y1="15" x2="12" y2="3"/></svg>',
    apple: '<svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M12 20.94c1.5 0 2.75 1.06 4 1.06 3 0 6-8 6-12.22A4.91 4.91 0 0 0 17 5c-2.22 0-4 1.44-5 2-1-.56-2.78-2-5-2a4.9 4.9 0 0 0-5 4.78C2 14 5 22 8 22c1.25 0 2.5-1.06 4-1.06Z"/><path d="M10 2c1 .5 2 2 2 5"/></svg>',
    android: '<svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="5" y="10" width="14" height="9" rx="2"/><path d="M8 10V8a4 4 0 0 1 8 0v2"/><line x1="8" y1="4" x2="9.5" y2="6.5"/><line x1="16" y1="4" x2="14.5" y2="6.5"/></svg>',
    send: '<svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><line x1="22" y1="2" x2="11" y2="13"/><polygon points="22 2 15 22 11 13 2 9 22 2"/></svg>',
    webhook: '<svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M18 16.98h-5.99c-1.1 0-1.95.94-2.48 1.9A4 4 0 0 1 2 17c.01-.7.2-1.4.57-2"/><path d="m6 17 3.13-5.78c.53-.97.1-2.18-.5-3.1a4 4 0 1 1 6.89-4.06"/><path d="m12 6 3.13 5.73C15.66 12.7 16.9 13 18 13a4 4 0 0 1 0 8"/></svg>',
    memory: '<svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><rect x="2" y="6" width="20" height="12" rx="2"/><path d="M6 12h4"/><path d="M14 12h4"/><path d="M6 18v2"/><path d="M10 18v2"/><path d="M14 18v2"/><path d="M18 18v2"/></svg>'
  };

  // ==================== Application State ====================
  const AUDIT_PAGE_STEP = 150;
  const AUDIT_MAX_LIMIT = 500;
  const EVENT_PAGE_STEP = 150;
  const EVENT_MAX_LIMIT = 500;
  const DEFAULT_FALLBACK_QUOTA_BYTES = 500 * 1024 * 1024;

  let auditSearchTimer = null;
  let eventSearchTimer = null;

  function clearAuditSearchDebounce() {
    if (auditSearchTimer) {
      clearTimeout(auditSearchTimer);
      auditSearchTimer = null;
    }
  }

  function clearEventSearchDebounce() {
    if (eventSearchTimer) {
      clearTimeout(eventSearchTimer);
      eventSearchTimer = null;
    }
  }

  const state = {
    user: null,
    activeSection: 'overview',
    counts: { spaces: null, hosts: null },
    autoRefreshTimer: null,
    modalLocked: false,
    lastLatencyMs: null,
    lastUpdatedAt: null,
    activeDrawerSpaceId: null,
    activeDrawerSpace: null,

    overview: null,
    spaces: [],
    spaceQuery: '',
    spaceFilter: 'all',
    spaceSort: 'active',

    hosts: [],
    hostQuery: '',
    hostRouteFilter: 'all',

    registrationMode: 'invite_only',
    syncEnabled: true,
    syncConfig: null,
    invites: [],
    inviteFilter: 'all',
    inviteQuery: '',
    inviteQuotaPreset: '0',
    lastCreatedInvite: null,

    pushStatus: null,

    auditSubTab: 'audit',
    auditEntries: [],
    auditTotal: 0,
    auditLimit: AUDIT_PAGE_STEP,
    auditQuery: '',
    auditCategoryFilter: '',
    auditResultFilter: '',
    runtimeEvents: [],
    eventTotal: null,
    eventLimit: EVENT_PAGE_STEP,
    eventSeverityFilter: '',
    eventQuery: '',

    rbacSubTab: 'users',
    users: [],
    userQuery: '',
    userFilter: 'all',
    roles: [],
    permissionDefs: [],

    systemInfo: null
  };

  // ==================== Utility Helpers ====================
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
    return Boolean(state.user && Array.isArray(state.user.permissions) && state.user.permissions.includes(perm));
  }

  function hasAnyPerm(perms) {
    return Array.isArray(perms) && perms.some(hasPerm);
  }

  function roleLabel(roleId, fallbackName) {
    if (fallbackName && fallbackName !== roleId) return fallbackName;
    return ROLE_LABELS[roleId] || fallbackName || roleId || '—';
  }

  function regModeMeta(mode) {
    if (mode === 'invite_only') return { label: REG_MODE_LABELS.invite_only, cls: 'badge-accent' };
    if (mode === 'open') return { label: REG_MODE_LABELS.open, cls: 'badge-ok' };
    if (mode === 'closed') return { label: REG_MODE_LABELS.closed, cls: 'badge-danger' };
    return { label: String(mode || '未知'), cls: 'badge-neutral' };
  }

  function listenerLabel(mode) {
    return LISTENER_LABELS[mode] || mode || '—';
  }

  function actionMeta(action) {
    if (ACTION_LABELS[action]) return ACTION_LABELS[action];
    const prefix = String(action || '').split('.')[0];
    const catMap = { auth: '认证安全', space: '同步空间', host: '在线电脑', invite: '邀请准入', user: '用户权限', role: '用户权限', config: '系统配置' };
    return {
      label: action || '未知操作',
      cat: prefix === 'space' ? 'spaces' : prefix === 'host' ? 'hosts' : prefix === 'invite' ? 'invites' : (prefix === 'user' || prefix === 'role') ? 'rbac' : prefix === 'config' ? 'system' : 'auth',
      catLabel: catMap[prefix] || '系统操作',
      tone: 'badge-neutral'
    };
  }

  function permLabel(key) {
    if (PERM_LABELS[key]) return PERM_LABELS[key];
    const found = (state.permissionDefs || []).find((d) => d.key === key);
    return found ? found.label : key;
  }

  function relayBaseURL() {
    if (state.systemInfo && state.systemInfo.publicBaseURL) {
      return state.systemInfo.publicBaseURL.replace(/\/+$/, '');
    }
    const basePrefix = ADMIN_BASE.replace(/\/admin$/, '');
    return window.location.origin + basePrefix;
  }

  function fmtBytes(n) {
    const v = Number(n || 0);
    if (v <= 0) return '0 B';
    const units = ['B', 'KB', 'MB', 'GB', 'TB'];
    const i = Math.min(Math.floor(Math.log(v) / Math.log(1024)), units.length - 1);
    const val = v / Math.pow(1024, i);
    return (i === 0 ? val.toFixed(0) : val.toFixed(val >= 100 ? 0 : val >= 10 ? 1 : 2)) + ' ' + units[i];
  }

  function getDefaultSpaceQuotaBytes() {
    const candidates = [
      state.overview && state.overview.defaultSyncQuotaBytes,
      state.overview && state.overview.defaultQuotaBytes,
      state.overview && state.overview.limits && state.overview.limits.defaultSyncQuotaBytes,
      state.syncConfig && state.syncConfig.defaultSyncQuotaBytes,
      state.syncConfig && state.syncConfig.defaultQuotaBytes,
      state.systemInfo && state.systemInfo.limits && state.systemInfo.limits.defaultSyncQuotaBytes
    ];
    for (const v of candidates) {
      const n = Number(v);
      if (Number.isFinite(n) && n > 0) return n;
    }
    return DEFAULT_FALLBACK_QUOTA_BYTES;
  }

  function fmtQuotaLabel(bytes) {
    const v = Number(bytes || 0);
    if (!Number.isFinite(v) || v <= 0) return '500 MB';
    const units = ['B', 'KB', 'MB', 'GB', 'TB'];
    const i = Math.min(Math.floor(Math.log(v) / Math.log(1024)), units.length - 1);
    const val = v / Math.pow(1024, i);
    const raw = i === 0 ? val.toFixed(0) : val.toFixed(val >= 100 ? 0 : val >= 10 ? 1 : 2);
    return raw.replace(/\.0+$/, '').replace(/(\.\d*[1-9])0+$/, '$1') + ' ' + units[i];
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
    if (parts.length < 3) parts.push(s + '秒');
    return parts.slice(0, 3).join(' ');
  }

  function fmtTime(iso, withSeconds = true) {
    if (!iso) return '—';
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return String(iso);
    const pad = (x) => String(x).padStart(2, '0');
    const base = `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
    return withSeconds ? `${base}:${pad(d.getSeconds())}` : base;
  }

  function fmtClock(dateObj) {
    const d = dateObj || new Date();
    const pad = (x) => String(x).padStart(2, '0');
    return `${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
  }

  function shortID(id, head = 8, tail = 4) {
    const s = String(id || '');
    if (s.length <= head + tail + 3) return s;
    return s.slice(0, head) + '…' + s.slice(-tail);
  }

  function renderCopyBtn(text, title = '复制') {
    return `<button type="button" class="copy-inline-btn" data-copy="${esc(text)}" data-stop="1" title="${esc(title)}" aria-label="${esc(title)}">${ICONS.copy}</button>`;
  }

  function renderSearchBox(id, placeholder, value) {
    const hasVal = Boolean(value && String(value).length > 0);
    return `<div class="search-box">
      ${ICONS.search}
      <input id="${esc(id)}" type="search" class="input input-sm" placeholder="${esc(placeholder)}" value="${esc(value || '')}" autocomplete="off" />
      <button type="button" class="search-clear-btn${hasVal ? '' : ' hidden'}" data-clear-input="${esc(id)}" title="清空搜索" aria-label="清空搜索">${ICONS.close}</button>
    </div>`;
  }

  function renderChip(kind, value, label, activeValue, count) {
    const cntHTML = count !== undefined && count !== null ? `<span class="chip-count">${esc(count)}</span>` : '';
    return `<button type="button" class="chip ${activeValue === value ? 'active' : ''}" data-chip-kind="${esc(kind)}" data-chip-val="${esc(value)}">
      <span>${esc(label)}</span>${cntHTML}
    </button>`;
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

  async function copyText(text, label = '已复制到剪贴板', failLabel = '复制失败，请手动选中复制') {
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
      return true;
    } catch (_) {
      toast(failLabel, 'warn');
      return false;
    }
  }

  function downloadJSON(filename, payload) {
    try {
      const blob = new Blob([JSON.stringify(payload, null, 2)], { type: 'application/json;charset=utf-8' });
      const url = URL.createObjectURL(blob);
      const a = document.createElement('a');
      a.href = url;
      a.download = filename;
      document.body.appendChild(a);
      a.click();
      a.remove();
      setTimeout(() => URL.revokeObjectURL(url), 1000);
      toast(`已导出 ${filename}`, 'ok');
    } catch (_) {
      toast('导出失败', 'danger');
    }
  }

  // ==================== API Client ====================
  function updateLatencyUI(ms) {
    state.lastLatencyMs = ms;
    const pill = $('apiLatencyPill');
    if (pill) {
      pill.textContent = ms + 'ms';
      pill.classList.remove('hidden');
    }
  }

  function updateLastUpdatedUI() {
    state.lastUpdatedAt = new Date();
    const el = $('lastUpdatedBadge');
    if (el) {
      el.textContent = '更新于 ' + fmtClock(state.lastUpdatedAt);
      el.classList.remove('hidden');
    }
  }

  function setRefreshLoading(loading) {
    const btn = $('refreshBtn');
    if (btn) btn.classList.toggle('is-loading', Boolean(loading));
  }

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
    const t0 = performance.now();
    let resp;
    try {
      resp = await fetch(ADMIN_BASE + '/api/' + path, opts);
    } catch (netErr) {
      throw new Error(humanizeAdminError(netErr));
    }
    const ms = Math.max(1, Math.round(performance.now() - t0));
    updateLatencyUI(ms);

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
      const err = new Error(humanizeAdminError((data && data.error) || ('HTTP ' + resp.status)));
      err.status = resp.status;
      err.code = data && data.code;
      err.data = data;
      throw err;
    }
    return data;
  }

  function resetSessionState() {
    stopAutoRefresh();
    clearAuditSearchDebounce();
    clearEventSearchDebounce();
    const autoToggle = $('autoRefreshToggle');
    if (autoToggle) autoToggle.checked = false;
    state.loadSeq = (state.loadSeq || 0) + 1;
    state.user = null;
    state.lastCreatedInvite = null;
    state.overview = null;
    state.counts = { spaces: null, hosts: null };
    state.spaces = [];
    state.hosts = [];
    state.syncConfig = null;
    state.invites = [];
    state.pushStatus = null;
    state.auditEntries = [];
    state.auditTotal = 0;
    state.auditLimit = AUDIT_PAGE_STEP;
    state.runtimeEvents = [];
    state.eventTotal = null;
    state.eventLimit = EVENT_PAGE_STEP;
    state.users = [];
    state.roles = [];
    state.permissionDefs = [];
    state.systemInfo = null;
    state.activeDrawerSpaceId = null;
    state.activeDrawerSpace = null;
    const vc = $('viewContainer');
    if (vc) vc.innerHTML = '';
    closeDrawer();
    closeModal(true);
  }

  function handleSessionExpired() {
    resetSessionState();
    showLogin('会话已失效或已被管理员吊销，请重新登录。');
  }

  // ==================== Theme Management ====================
  function updateThemeButtons() {
    const cur = document.documentElement.getAttribute('data-theme') || 'dark';
    const isDark = cur === 'dark';
    const html = (isDark ? ICONS.sun : ICONS.moon) + `<span>${isDark ? '浅色' : '深色'}</span>`;
    ['themeToggleBtn', 'loginThemeToggleBtn'].forEach((id) => {
      const btn = $(id);
      if (btn) btn.innerHTML = html;
    });
  }

  function toggleTheme() {
    const cur = document.documentElement.getAttribute('data-theme') || 'dark';
    const next = cur === 'dark' ? 'light' : 'dark';
    document.documentElement.setAttribute('data-theme', next);
    try { localStorage.setItem('starhelm_admin_theme', next); } catch (_) {}
    updateThemeButtons();
  }

  // ==================== Modal & Drawer Helpers ====================
  function openModal({ title, bodyHTML, footerHTML, large = false, locked = false, onOpen }) {
    const overlay = $('modalOverlay');
    if (overlay.classList.contains('hidden')) {
      state.modalPrevFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    }
    if (state.modalAbortController) {
      try { state.modalAbortController.abort(); } catch (_) {}
    }
    state.modalAbortController = new AbortController();
    state.modalLocked = Boolean(locked);
    const dlg = $('modalDialog');
    dlg.className = 'modal-dialog' + (large ? ' modal-lg' : '');
    $('modalTitle').textContent = title || '';
    $('modalBody').innerHTML = bodyHTML || '';
    $('modalFooter').innerHTML = footerHTML || '';
    $('modalCloseBtn').classList.toggle('hidden', state.modalLocked);
    overlay.classList.remove('hidden');
    if (typeof onOpen === 'function') onOpen($('modalBody'), $('modalFooter'), state.modalAbortController.signal);
    if (!dlg.contains(document.activeElement)) {
      const firstFocusable = dlg.querySelector('input:not([disabled]):not([type="hidden"]), textarea:not([disabled]), select:not([disabled]), button:not([disabled]):not(.hidden)');
      if (firstFocusable && typeof firstFocusable.focus === 'function') {
        try { firstFocusable.focus({ preventScroll: true }); } catch (_) {}
      }
    }
  }

  function closeModal(force = false) {
    if (state.modalLocked && !force) return;
    if (state.modalAbortController) {
      try { state.modalAbortController.abort(); } catch (_) {}
      state.modalAbortController = null;
    }
    state.modalLocked = false;
    $('modalOverlay').classList.add('hidden');
    $('modalBody').innerHTML = '';
    $('modalFooter').innerHTML = '';
    const prev = state.modalPrevFocus;
    state.modalPrevFocus = null;
    if (prev && prev.isConnected && typeof prev.focus === 'function') {
      try { prev.focus({ preventScroll: true }); } catch (_) {}
    }
  }

  function bindModalEnterSubmit(bodyEl, submitBtn, signal) {
    if (!bodyEl || !submitBtn) return;
    bodyEl.addEventListener('keydown', (e) => {
      if (e.key !== 'Enter' || e.isComposing || e.keyCode === 229) return;
      if (e.shiftKey || e.ctrlKey || e.altKey || e.metaKey) return;
      const target = e.target;
      if (!target || !(target instanceof HTMLElement)) return;
      const tag = target.tagName;
      if (tag !== 'INPUT') return;
      const type = String(target.type || 'text').toLowerCase();
      if (type === 'checkbox' || type === 'radio' || type === 'button' || type === 'submit') return;
      e.preventDefault();
      if (!submitBtn.disabled) submitBtn.click();
    }, signal ? { signal } : undefined);
  }

  function openDrawer(title, subtitleHTML, bodyHTML, opts = {}) {
    const overlay = $('drawerOverlay');
    const wasHidden = overlay.classList.contains('hidden');
    if (wasHidden) {
      state.drawerPrevFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    }
    const bodyEl = $('drawerBody');
    const prevScrollTop = opts.preserveScroll && !wasHidden ? bodyEl.scrollTop : 0;
    $('drawerTitle').textContent = title || '';
    $('drawerSubtitle').innerHTML = subtitleHTML || '';
    const actionsEl = $('drawerActions');
    if (actionsEl) actionsEl.innerHTML = opts.actionsHTML || '';
    bodyEl.innerHTML = bodyHTML || '';
    overlay.classList.remove('hidden');
    if (opts.preserveScroll && !wasHidden) {
      bodyEl.scrollTop = prevScrollTop;
    } else {
      bodyEl.scrollTop = 0;
      const closeBtn = $('drawerCloseBtn');
      if (closeBtn && !overlay.contains(document.activeElement)) {
        try { closeBtn.focus({ preventScroll: true }); } catch (_) {}
      }
    }
  }

  function closeDrawer() {
    state.drawerSeq = (state.drawerSeq || 0) + 1;
    state.activeDrawerSpaceId = null;
    state.activeDrawerSpace = null;
    $('drawerOverlay').classList.add('hidden');
    $('drawerBody').innerHTML = '';
    const actionsEl = $('drawerActions');
    if (actionsEl) actionsEl.innerHTML = '';
    const prev = state.drawerPrevFocus;
    state.drawerPrevFocus = null;
    if (prev && prev.isConnected && typeof prev.focus === 'function') {
      try { prev.focus({ preventScroll: true }); } catch (_) {}
    }
  }

  // ==================== Screen & Shell Chrome ====================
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
    const rLabel = roleLabel(state.user.roleId, state.user.roleName);
    $('userAvatar').textContent = disp.slice(0, 1).toUpperCase();
    $('userDisplayName').textContent = disp;
    $('userRoleBadge').textContent = rLabel;
    $('dropdownUserLine').textContent = `${disp} (@${state.user.username})`;
    $('dropdownRoleLine').textContent = rLabel;
  }

  function getVisibleNavItems() {
    return ALL_NAV_ITEMS.filter((it) => hasAnyPerm(it.perm));
  }

  function renderSidebar() {
    const nav = $('sidebarNav');
    const visible = getVisibleNavItems();
    if (visible.length > 0 && !visible.some((i) => i.id === state.activeSection)) {
      state.activeSection = visible[0].id;
    }

    nav.innerHTML = NAV_GROUPS.map((grp) => {
      const grpItems = grp.items.filter((it) => hasAnyPerm(it.perm));
      if (!grpItems.length) return '';
      const btns = grpItems.map((it) => {
        const active = it.id === state.activeSection ? ' active' : '';
        let badgeHTML = '';
        if (it.badgeKey && state.counts[it.badgeKey] !== null && state.counts[it.badgeKey] !== undefined) {
          badgeHTML = `<span class="nav-badge">${esc(state.counts[it.badgeKey])}</span>`;
        }
        return `<button type="button" class="nav-item${active}" data-nav="${esc(it.id)}" title="${esc(it.label)}">
          ${ICONS[it.icon] || ''}
          <span class="nav-label">${esc(it.label)}</span>
          ${badgeHTML}
        </button>`;
      }).join('');
      return `<div class="nav-group">
        <div class="nav-group-label">${esc(grp.label)}</div>
        ${btns}
      </div>`;
    }).join('');

    const cur = visible.find((i) => i.id === state.activeSection);
    if (cur) {
      $('sectionTitle').textContent = cur.label;
      $('sectionSubtitle').textContent = cur.subtitle;
    }
  }

  function closeMobileSidebar() {
    $('appShell').classList.remove('sidebar-open');
    $('sidebarBackdrop').classList.add('hidden');
  }

  function switchSection(sectionId, opts = {}) {
    const visible = getVisibleNavItems();
    if (!visible.some((i) => i.id === sectionId)) return;
    clearAuditSearchDebounce();
    clearEventSearchDebounce();
    if (sectionId === 'audit') {
      if (opts.subTab) state.auditSubTab = opts.subTab;
      if (opts.eventSeverity !== undefined) {
        state.eventSeverityFilter = opts.eventSeverity;
        state.eventLimit = EVENT_PAGE_STEP;
      }
      if (opts.eventQuery !== undefined) {
        state.eventQuery = opts.eventQuery;
        state.eventLimit = EVENT_PAGE_STEP;
      }
    }
    state.activeSection = sectionId;
    closeMobileSidebar();
    renderSidebar();
    loadActiveSection();
  }

  function isEditingInViewContainer() {
    const container = $('viewContainer');
    if (!container) return false;
    const ae = document.activeElement;
    if (ae && container.contains(ae)) {
      const tag = ae.tagName;
      if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || ae.isContentEditable) return true;
    }
    const invNote = $('invNote');
    if (invNote && typeof invNote.value === 'string' && invNote.value.trim().length > 0) return true;
    return false;
  }

  function startAutoRefresh() {
    stopAutoRefresh();
    state.autoRefreshTimer = setInterval(() => {
      if (document.hidden) return;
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
    if (!state.user || state.user.mustChangePassword) return;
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

  function renderSkeleton(section) {
    if (section === 'overview') {
      return `
        <div class="kpi-grid-3">
          <div class="skeleton skeleton-kpi"></div><div class="skeleton skeleton-kpi"></div><div class="skeleton skeleton-kpi"></div>
          <div class="skeleton skeleton-kpi"></div><div class="skeleton skeleton-kpi"></div><div class="skeleton skeleton-kpi"></div>
        </div>
        <div class="grid-2">
          <div class="skeleton" style="height:150px"></div><div class="skeleton" style="height:150px"></div>
        </div>
        <div class="skeleton skeleton-card"></div>
      `;
    }
    if (section === 'system') {
      return `
        <div class="kpi-grid-4">
          <div class="skeleton skeleton-kpi"></div><div class="skeleton skeleton-kpi"></div><div class="skeleton skeleton-kpi"></div><div class="skeleton skeleton-kpi"></div>
        </div>
        <div class="grid-2"><div class="skeleton skeleton-card"></div><div class="skeleton skeleton-card"></div></div>
      `;
    }
    return `
      <div class="summary-strip">
        <div class="skeleton" style="height:72px"></div><div class="skeleton" style="height:72px"></div>
        <div class="skeleton" style="height:72px"></div><div class="skeleton" style="height:72px"></div>
      </div>
      <div class="skeleton skeleton-card" style="height:320px"></div>
    `;
  }

  async function loadActiveSection(opts = {}) {
    if (!state.user || state.user.mustChangePassword) return;
    const reqSeq = (state.loadSeq = (state.loadSeq || 0) + 1);
    const silent = Boolean(opts.silent);
    const container = $('viewContainer');
    setRefreshLoading(true);
    if (!silent) {
      container.innerHTML = renderSkeleton(state.activeSection);
    }
    try {
      switch (state.activeSection) {
        case 'overview': await loadOverview(reqSeq, opts); break;
        case 'spaces': await loadSpaces(reqSeq, opts); break;
        case 'hosts': await loadHosts(reqSeq, opts); break;
        case 'invites': await loadInvites(reqSeq, opts); break;
        case 'push': await loadPush(reqSeq, opts); break;
        case 'audit': await loadAuditSection(reqSeq, opts); break;
        case 'rbac': await loadRBACSection(reqSeq, opts); break;
        case 'system': await loadSystem(reqSeq, opts); break;
      }
      if (reqSeq !== state.loadSeq) return;
      updateLastUpdatedUI();
    } catch (err) {
      if (reqSeq !== state.loadSeq) return;
      if (err && err.status === 401) return;
      if (!silent) {
        container.innerHTML = `<div class="alert alert-danger">加载视图数据失败：${esc(err.message || err)}</div>`;
      } else if (opts.tableOnly) {
        toast('加载列表数据失败：' + (err.message || err), 'danger');
        if (state.activeSection === 'audit') {
          if (state.auditSubTab === 'audit' && $('auditListMount')) renderAuditListOnly();
          else if (state.auditSubTab === 'events' && $('eventsListMount')) renderEventsListOnly();
        }
      }
    } finally {
      if (reqSeq === state.loadSeq) {
        setRefreshLoading(false);
      }
    }
  }

  // ==================== 1. Overview ====================
  async function loadOverview(reqSeq, opts = {}) {
    const ov = await api('overview');
    if (reqSeq != null && reqSeq !== state.loadSeq) return;
    state.overview = ov;
    state.counts.spaces = ov.totalSpaces;
    state.counts.hosts = ov.connectHostsOnline;
    state.syncEnabled = Boolean(ov.syncEnabled);
    state.registrationMode = ov.registrationMode || 'invite_only';
    renderSidebar();
    if (opts.silent && !opts.forceRender && isEditingInViewContainer()) return;
    renderOverview();
  }

  function renderOverview() {
    const ov = state.overview;
    if (!ov) return;
    const pct = ov.totalQuotaBytes > 0 ? Math.min(100, Math.round((ov.totalUsedBytes / ov.totalQuotaBytes) * 100)) : 0;
    const barCls = pct >= 90 ? 'danger' : pct >= 75 ? 'warn' : 'ok';
    const ml = regModeMeta(ov.registrationMode);
    const push = ov.pushSummary || { channels: [], totalSent: 0, totalFailed: 0 };
    const onlineWS = (ov.onlineDesktop || 0) + (ov.onlineMobile || 0);
    const hostsOnline = ov.connectHostsOnline || 0;
    const startedAtMs = ov.serverTimeMs && ov.uptimeSec != null ? (ov.serverTimeMs - ov.uptimeSec * 1000) : null;
    const rURL = relayBaseURL();

    const pushPills = (push.channels || []).map((ch) => {
      const meta = PUSH_CHANNEL_META[ch.channel] || { title: ch.label || ch.channel };
      const dot = ch.configured ? 'dot-ok' : 'dot-muted';
      return `<span class="badge ${ch.configured ? 'badge-ok' : 'badge-neutral'}">
        <span class="status-dot ${dot}"></span>
        ${esc(meta.title)} · ${ch.configured ? '就绪' : '未配置'}
      </span>`;
    }).join('');

    const rlCount = ov.rateLimits24h || 0;
    const errCount = ov.errors24h || 0;
    const reqBreakdown = ov.requestBreakdown24h;
    const reqBreakdownHTML = reqBreakdown ? `
          <div class="kpi-sub mono" style="display:block;font-size:11.5px;margin-top:-2px;white-space:nowrap;overflow:hidden;text-overflow:ellipsis" title="24h 请求分类：列表(GET /objects)=${esc(reqBreakdown.syncList || 0)}，锁(leases/*)=${esc(reqBreakdown.syncLease || 0)}，对象(同步读写删与初始化)=${esc(reqBreakdown.syncObject || 0)}，隧道(Connect 代理与路由)=${esc(reqBreakdown.connectProxy || 0)}">列表 ${esc(reqBreakdown.syncList || 0)} · 锁 ${esc(reqBreakdown.syncLease || 0)} · 对象 ${esc(reqBreakdown.syncObject || 0)} · 隧道 ${esc(reqBreakdown.connectProxy || 0)}</div>` : '';

    let recentAuditHTML = '';
    if (hasPerm('audit:read')) {
      const entries = ov.recentAudit || [];
      const rows = entries.map((a, idx) => {
        const am = actionMeta(a.action);
        return `<tr class="clickable" data-inspect-overview-audit="${idx}">
          <td class="mono muted" style="font-size:12px;white-space:nowrap">${esc(fmtTime(a.timestamp))}</td>
          <td>
            <span style="font-weight:600">${esc(a.actor || '—')}</span>
            ${a.actorRole ? `<span class="badge badge-neutral" style="margin-left:6px">${esc(roleLabel(a.actorRole))}</span>` : ''}
          </td>
          <td><span class="badge ${am.tone}">${esc(am.label)}</span></td>
          <td class="mono secondary" style="font-size:12px">${esc(shortID(a.target || '—', 14, 6))}</td>
          <td>${renderResultBadge(a.result)}</td>
          <td style="text-align:right">
            <button type="button" class="btn btn-ghost btn-xs" data-inspect-overview-audit="${idx}">详情</button>
          </td>
        </tr>`;
      }).join('');

      recentAuditHTML = `<div class="card">
        <div class="card-header">
          <div>
            <h3 class="card-title">最近管理操作审计</h3>
            <p class="card-subtitle">累计审计记录 ${esc(ov.auditCount || 0)} 条 · 点击任意记录查看详细上下文</p>
          </div>
          <button type="button" class="btn btn-secondary btn-sm" data-goto="audit">查看全部 →</button>
        </div>
        ${rows ? `<div class="table-wrap"><table class="table">
          <thead><tr><th>操作时间</th><th>操作人</th><th>管理动作</th><th>目标对象</th><th>结果</th><th style="text-align:right">详情</th></tr></thead>
          <tbody>${rows}</tbody>
        </table></div>` : `<div class="empty-state" style="padding:28px 16px">
          <div class="empty-desc">暂无管理操作审计记录</div>
        </div>`}
      </div>`;
    }

    const canSpaces = hasPerm('spaces:read');
    const canHosts = hasPerm('hosts:read');
    const canAudit = hasPerm('audit:read');
    const canSystem = hasPerm('system:read');

    $('viewContainer').innerHTML = `
      <div class="kpi-grid-3">
        <div class="kpi-card${canSpaces ? ' is-clickable' : ''}" ${canSpaces ? 'data-goto="spaces"' : ''}>
          <div class="kpi-head">
            <div class="kpi-head-left">
              <span class="kpi-icon-tile">${ICONS.layers}</span>
              <span class="kpi-label">同步空间总数</span>
            </div>
            ${canSpaces ? '<span class="kpi-arrow">→</span>' : ''}
          </div>
          <div class="kpi-value-row">
            <span class="kpi-value">${esc(ov.totalSpaces || 0)}</span>
            <span class="kpi-unit">个空间</span>
          </div>
          <div class="kpi-sub">
            <span class="status-dot ${ov.syncEnabled ? 'dot-ok' : 'dot-muted'}"></span>
            <span>${ov.syncEnabled ? '盲信箱持久化已启用' : '纯内存无状态模式'}</span>
          </div>
        </div>

        <div class="kpi-card${canSpaces ? ' is-clickable' : ''}" ${canSpaces ? 'data-goto="spaces"' : ''}>
          <div class="kpi-head">
            <div class="kpi-head-left">
              <span class="kpi-icon-tile tone-ok">${ICONS.wifi}</span>
              <span class="kpi-label">在线同步终端 (WS)</span>
            </div>
            ${canSpaces ? '<span class="kpi-arrow">→</span>' : ''}
          </div>
          <div class="kpi-value-row">
            ${onlineWS > 0 ? '<span class="status-dot dot-ok dot-pulse" style="align-self:center"></span>' : ''}
            <span class="kpi-value">${esc(onlineWS)}</span>
            <span class="kpi-unit">台在线</span>
          </div>
          <div class="kpi-sub">桌面 ${esc(ov.onlineDesktop || 0)} 台 · 移动 ${esc(ov.onlineMobile || 0)} 台</div>
        </div>

        <div class="kpi-card${canHosts ? ' is-clickable' : ''}" ${canHosts ? 'data-goto="hosts"' : ''}>
          <div class="kpi-head">
            <div class="kpi-head-left">
              <span class="kpi-icon-tile tone-info">${ICONS.monitor}</span>
              <span class="kpi-label">在线 Connect 电脑</span>
            </div>
            ${canHosts ? '<span class="kpi-arrow">→</span>' : ''}
          </div>
          <div class="kpi-value-row">
            ${hostsOnline > 0 ? '<span class="status-dot dot-ok dot-pulse" style="align-self:center"></span>' : ''}
            <span class="kpi-value">${esc(hostsOnline)}</span>
            <span class="kpi-unit">台主机</span>
          </div>
          <div class="kpi-sub">活跃反向隧道多路复用会话</div>
        </div>

        <div class="kpi-card${canSpaces ? ' is-clickable' : ''}" ${canSpaces ? 'data-goto="spaces"' : ''}>
          <div class="kpi-head">
            <div class="kpi-head-left">
              <span class="kpi-icon-tile ${barCls === 'danger' ? 'tone-danger' : barCls === 'warn' ? 'tone-warn' : ''}">${ICONS.database}</span>
              <span class="kpi-label">空间存储占用</span>
            </div>
            <span class="badge ${barCls === 'danger' ? 'badge-danger' : barCls === 'warn' ? 'badge-warn' : 'badge-neutral'} mono">${pct}%</span>
          </div>
          <div class="kpi-value-row">
            <span class="kpi-value">${esc(fmtBytes(ov.totalUsedBytes))}</span>
          </div>
          <div class="progress"><div class="progress-fill ${barCls}" style="width:${pct}%"></div></div>
          <div class="kpi-sub">总配额 ${esc(fmtBytes(ov.totalQuotaBytes))}</div>
        </div>

        <div class="kpi-card${canAudit ? ' is-clickable' : ''}" ${canAudit ? 'data-goto="audit"' : ''}>
          <div class="kpi-head">
            <div class="kpi-head-left">
              <span class="kpi-icon-tile ${errCount > 0 ? 'tone-danger' : rlCount > 0 ? 'tone-warn' : 'tone-ok'}">${ICONS.activity}</span>
              <span class="kpi-label">24h 请求与健康</span>
            </div>
            ${canAudit ? '<span class="kpi-arrow">→</span>' : ''}
          </div>
          <div class="kpi-value-row">
            <span class="kpi-value">${esc(ov.requests24h || 0)}</span>
            <span class="kpi-unit">次请求</span>
          </div>
          <div class="kpi-sub">
            <button type="button" class="badge badge-btn ${rlCount > 0 ? 'badge-warn' : 'badge-neutral'}" data-goto-events="1" data-event-severity="warn" data-event-query="rate_limit" data-stop="1" title="查看运行时限流与安全事件">限流 ${esc(rlCount)}</button>
            <button type="button" class="badge badge-btn ${errCount > 0 ? 'badge-danger' : 'badge-neutral'}" data-goto-events="1" data-event-severity="error" data-event-query="" data-stop="1" title="查看运行时异常事件">异常 ${esc(errCount)}</button>
          </div>${reqBreakdownHTML}
        </div>

        <div class="kpi-card${canSystem ? ' is-clickable' : ''}" ${canSystem ? 'data-goto="system"' : ''}>
          <div class="kpi-head">
            <div class="kpi-head-left">
              <span class="kpi-icon-tile tone-neutral">${ICONS.clock}</span>
              <span class="kpi-label">服务运行时长</span>
            </div>
            ${canSystem ? '<span class="kpi-arrow">→</span>' : ''}
          </div>
          <div class="kpi-value-row">
            <span class="kpi-value kpi-value-md">${esc(fmtDuration(ov.uptimeSec))}</span>
          </div>
          <div class="kpi-sub mono">${startedAtMs ? '启动于 ' + esc(fmtTime(startedAtMs, false)) : '运行时长实时统计'}</div>
        </div>
      </div>

      <div class="grid-2">
        <div class="card">
          <div class="card-header" style="margin-bottom:10px">
            <div>
              <h3 class="card-title">空间准入与快速入口</h3>
              <p class="card-subtitle">控制新用户初始化零知识加密同步空间的准入策略</p>
            </div>
            <span class="badge ${ml.cls}">${esc(ml.label)}</span>
          </div>
          <div class="url-well">
            <span class="url-well-text" title="${esc(rURL)}">${esc(rURL)}</span>
            <button type="button" class="btn btn-secondary btn-xs" data-copy="${esc(rURL)}">${ICONS.copy}<span>复制地址</span></button>
          </div>
          <div class="toolbar-group" style="margin-top:14px">
            ${hasPerm('invites:write') ? '<button type="button" class="btn btn-primary btn-sm" data-goto="invites">签发邀请码</button>' : ''}
            ${hasPerm('invites:read') ? '<button type="button" class="btn btn-secondary btn-sm" data-goto="invites">调整策略</button>' : ''}
          </div>
        </div>

        <div class="card">
          <div class="card-header" style="margin-bottom:12px">
            <div>
              <h3 class="card-title">离线推送通道就绪度</h3>
              <p class="card-subtitle">累计投递成功 <strong class="mono">${esc(push.totalSent || 0)}</strong> · 失败 <strong class="mono" style="color:${(push.totalFailed || 0) > 0 ? 'var(--danger)' : 'inherit'}">${esc(push.totalFailed || 0)}</strong></p>
            </div>
            ${hasPerm('push:read') ? '<button type="button" class="btn btn-secondary btn-sm" data-goto="push">推送详情 →</button>' : ''}
          </div>
          <div class="toolbar-group" style="gap:8px">${pushPills || '<span class="muted">暂无推送通道信息</span>'}</div>
        </div>
      </div>

      ${recentAuditHTML}
    `;
  }

  // ==================== 2. Sync Spaces ====================
  async function loadSpaces(reqSeq, opts = {}) {
    const res = await api('spaces');
    if (reqSeq != null && reqSeq !== state.loadSeq) return;
    state.spaces = res.spaces || [];
    state.counts.spaces = state.spaces.length;
    renderSidebar();
    if (opts.silent && !opts.forceRender && isEditingInViewContainer()) {
      if ($('spacesListMount')) renderSpacesListOnly();
      return;
    }
    renderSpaces();
  }

  function getSpaceCounts() {
    let onlineSpaces = 0, onlineTerminals = 0, highCount = 0, frozenCount = 0, totalUsed = 0, totalQuota = 0;
    for (const sp of state.spaces) {
      const term = (sp.onlineDesktop || 0) + (sp.onlineMobile || 0);
      if (term > 0) onlineSpaces++;
      onlineTerminals += term;
      if (sp.frozen) frozenCount++;
      const pct = sp.quotaBytes > 0 ? (sp.usedBytes / sp.quotaBytes) * 100 : 0;
      if (pct >= 80) highCount++;
      totalUsed += (sp.usedBytes || 0);
      totalQuota += (sp.quotaBytes || 0);
    }
    return { total: state.spaces.length, onlineSpaces, onlineTerminals, highCount, frozenCount, totalUsed, totalQuota };
  }

  function renderSpacesListOnly() {
    const mount = $('spacesListMount');
    if (!mount) return;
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

    filtered.sort((a, b) => {
      if (state.spaceSort === 'used') return (b.usedBytes || 0) - (a.usedBytes || 0);
      if (state.spaceSort === 'members') return (b.memberCount || 0) - (a.memberCount || 0);
      if (state.spaceSort === 'reqs') return (b.requests24h || 0) - (a.requests24h || 0);
      return new Date(b.lastActiveAt || 0).getTime() - new Date(a.lastActiveAt || 0).getTime();
    });

    if (state.spaces.length === 0) {
      mount.innerHTML = `<div class="empty-state">
        <div class="empty-icon">${ICONS.layers}</div>
        <div class="empty-title">暂无同步空间</div>
        <div class="empty-desc">客户端使用邀请码完成首次加密空间初始化后，这里会自动展示空间配额、在线终端与对象元数据。</div>
        <div class="empty-actions">
          ${hasPerm('invites:read') ? '<button type="button" class="btn btn-primary btn-sm" data-goto="invites">前往签发邀请码</button>' : ''}
        </div>
      </div>`;
      return;
    }

    if (filtered.length === 0) {
      mount.innerHTML = `<div class="empty-state">
        <div class="empty-title">没有匹配条件的同步空间</div>
        <div class="empty-desc">尝试调整搜索关键词或切换状态筛选标签。</div>
        <div class="empty-actions">
          <button type="button" class="btn btn-secondary btn-sm" id="resetSpaceFilterBtn">清空筛选条件</button>
        </div>
      </div>`;
      const rb = $('resetSpaceFilterBtn');
      if (rb) rb.addEventListener('click', () => { state.spaceQuery = ''; state.spaceFilter = 'all'; renderSpaces(); });
      return;
    }

    const rows = filtered.map((sp) => {
      const pct = sp.quotaBytes > 0 ? Math.min(100, Math.round((sp.usedBytes / sp.quotaBytes) * 100)) : 0;
      const barCls = pct >= 90 ? 'danger' : pct >= 75 ? 'warn' : 'ok';
      const obj = sp.objects || {};
      const onlineTotal = (sp.onlineDesktop || 0) + (sp.onlineMobile || 0);
      return `<tr class="clickable" data-space-detail="${esc(sp.spaceId)}">
        <td>
          <div class="toolbar-group" style="gap:5px">
            <span class="mono" style="font-weight:600" title="${esc(sp.spaceId)}">${esc(shortID(sp.spaceId, 10, 6))}</span>
            ${renderCopyBtn(sp.spaceId, '复制完整 Space ID')}
          </div>
          <div class="muted" style="font-size:12px;margin-top:2px">${esc(sp.remark || '未设置备注')}</div>
        </td>
        <td class="num">
          <div style="font-size:12.5px">Epoch <span class="mono">${esc(sp.epoch)}</span> · 成员 ${esc(sp.memberCount)}</div>
          <div style="font-size:12px;margin-top:3px;display:flex;align-items:center;gap:6px" class="${onlineTotal > 0 ? '' : 'muted'}">
            <span class="status-dot ${onlineTotal > 0 ? 'dot-ok dot-pulse' : 'dot-muted'}"></span>
            <span>在线 桌面 ${esc(sp.onlineDesktop || 0)} / 移动 ${esc(sp.onlineMobile || 0)}</span>
          </div>
        </td>
        <td style="min-width:176px">
          <div style="display:flex;justify-content:space-between;font-size:12px;margin-bottom:5px" class="num">
            <span>${esc(fmtBytes(sp.usedBytes))} / ${esc(fmtBytes(sp.quotaBytes))}</span>
            <span class="mono muted">${pct}%</span>
          </div>
          <div class="progress"><div class="progress-fill ${barCls}" style="width:${pct}%"></div></div>
        </td>
        <td class="mono muted" style="font-size:12px;white-space:nowrap">
          ops:${esc(obj.ops || 0)} · snap:${esc(obj.snapshots || 0)} · blob:${esc(obj.blobs || 0)}
        </td>
        <td class="mono num">${esc(sp.requests24h || 0)}</td>
        <td>
          ${sp.frozen ? '<span class="badge badge-danger">已冻结</span>' : '<span class="badge badge-ok">正常</span>'}
        </td>
        <td class="mono muted" style="font-size:12px;white-space:nowrap">${esc(fmtTime(sp.lastActiveAt))}</td>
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

    mount.innerHTML = `<div class="table-wrap"><table class="table">
      <thead><tr>
        <th>空间 / 备注</th><th>Epoch 与在线</th><th>容量配额</th><th>对象分布</th><th>24h 请求</th><th>状态</th><th>最近活跃</th><th>操作</th>
      </tr></thead>
      <tbody>${rows}</tbody>
    </table></div>`;
  }

  function renderSpaces() {
    const c = getSpaceCounts();
    const issueCount = c.highCount + c.frozenCount;

    $('viewContainer').innerHTML = `
      <div class="summary-strip">
        <div class="stat-mini">
          <div><div class="stat-mini-label">同步空间总数</div><div class="stat-mini-val">${esc(c.total)}</div></div>
          <span class="kpi-icon-tile">${ICONS.layers}</span>
        </div>
        <div class="stat-mini">
          <div><div class="stat-mini-label">在线同步终端</div><div class="stat-mini-val" style="color:${c.onlineTerminals > 0 ? 'var(--ok)' : 'inherit'}">${esc(c.onlineTerminals)}</div></div>
          <span class="kpi-icon-tile tone-ok">${ICONS.wifi}</span>
        </div>
        <div class="stat-mini">
          <div><div class="stat-mini-label">空间总占用</div><div class="stat-mini-val">${esc(fmtBytes(c.totalUsed))}</div></div>
          <span class="kpi-icon-tile tone-info">${ICONS.database}</span>
        </div>
        <div class="stat-mini">
          <div><div class="stat-mini-label">高占用或已冻结</div><div class="stat-mini-val" style="color:${issueCount > 0 ? 'var(--warn)' : 'inherit'}">${esc(issueCount)}</div></div>
          <span class="kpi-icon-tile ${issueCount > 0 ? 'tone-warn' : 'tone-neutral'}">${ICONS.shield}</span>
        </div>
      </div>

      <div class="card">
        <div class="toolbar" style="margin-bottom:16px">
          <div class="toolbar-group">
            ${renderSearchBox('spaceSearchInput', '搜索 Space ID 或备注...', state.spaceQuery)}
            <div class="chip-group">
              ${renderChip('spaceFilter', 'all', '全部', state.spaceFilter, c.total)}
              ${renderChip('spaceFilter', 'online', '在线', state.spaceFilter, c.onlineSpaces)}
              ${renderChip('spaceFilter', 'high', '高占用 ≥80%', state.spaceFilter, c.highCount)}
              ${renderChip('spaceFilter', 'frozen', '已冻结', state.spaceFilter, c.frozenCount)}
            </div>
          </div>
          <div class="toolbar-group">
            <select id="spaceSortSel" class="select select-sm" style="width:152px" aria-label="排序方式">
              <option value="active" ${state.spaceSort === 'active' ? 'selected' : ''}>按最近活跃排序</option>
              <option value="used" ${state.spaceSort === 'used' ? 'selected' : ''}>按存储占用排序</option>
              <option value="members" ${state.spaceSort === 'members' ? 'selected' : ''}>按成员数量排序</option>
              <option value="reqs" ${state.spaceSort === 'reqs' ? 'selected' : ''}>按 24h 请求排序</option>
            </select>
          </div>
        </div>
        <div id="spacesListMount"></div>
      </div>
    `;

    renderSpacesListOnly();

    const inp = $('spaceSearchInput');
    if (inp) {
      inp.addEventListener('input', (e) => {
        state.spaceQuery = e.target.value;
        syncClearBtn(inp);
        renderSpacesListOnly();
      });
    }
    const sortSel = $('spaceSortSel');
    if (sortSel) {
      sortSel.addEventListener('change', (e) => {
        state.spaceSort = e.target.value;
        renderSpacesListOnly();
      });
    }
  }

  async function openSpaceDetailDrawer(spaceID, opts = {}) {
    const inPlace = Boolean(opts.inPlace) &&
      state.activeDrawerSpaceId === spaceID &&
      !$('drawerOverlay').classList.contains('hidden');
    const reqSeq = (state.drawerSeq = (state.drawerSeq || 0) + 1);
    state.activeDrawerSpaceId = spaceID;
    if (!inPlace) {
      openDrawer('同步空间详情', `<span>${esc(spaceID)}</span>${renderCopyBtn(spaceID, '复制 Space ID')}`, '<div class="empty-state">加载空间元数据...</div>');
    }
    try {
      const d = await api('spaces/' + encodeURIComponent(spaceID) + '/detail');
      if (reqSeq !== state.drawerSeq) return;
      state.activeDrawerSpace = d;
      renderSpaceDetailDrawer(d, { preserveScroll: inPlace });
    } catch (err) {
      if (reqSeq !== state.drawerSeq) return;
      if (inPlace) {
        toast('刷新空间详情失败：' + err.message, 'danger');
      } else {
        $('drawerBody').innerHTML = `<div class="alert alert-danger">加载空间详情失败：${esc(err.message)}</div>`;
      }
    }
  }

  function renderSpaceDetailDrawer(d, opts = {}) {
    const canWrite = hasPerm('spaces:write');
    const canDelete = hasPerm('spaces:delete');
    const drawerActionsHTML = [
      canWrite ? `<button type="button" class="btn btn-secondary btn-xs" data-drawer-space-edit="${esc(d.spaceId)}">编辑</button>` : '',
      canWrite ? `<button type="button" class="btn ${d.frozen ? 'btn-secondary' : 'btn-warn-ghost'} btn-xs" data-drawer-space-freeze="${esc(d.spaceId)}" data-frozen="${d.frozen ? '1' : '0'}">${d.frozen ? '解冻' : '冻结'}</button>` : '',
      canDelete ? `<button type="button" class="btn btn-danger-ghost btn-xs" data-drawer-space-delete="${esc(d.spaceId)}">删除</button>` : ''
    ].filter(Boolean).join('');
    const br = d.objectBreakdown || d.objects || {};
    const totalObj = br.total || ((br.ops || 0) + (br.snapshots || 0) + (br.blobs || 0) + (br.leases || 0) + (br.other || 0));
    const segments = [
      { key: 'ops', label: '操作日志', count: br.ops || 0, cls: 'seg-ops', color: '#10B981' },
      { key: 'snapshots', label: '状态快照', count: br.snapshots || 0, cls: 'seg-snapshots', color: '#3B82F6' },
      { key: 'blobs', label: '大对象 Blob', count: br.blobs || 0, cls: 'seg-blobs', color: '#F59E0B' },
      { key: 'leases', label: '活跃租约', count: br.leases || 0, cls: 'seg-leases', color: '#38BDF8' },
      { key: 'other', label: '其他对象', count: br.other || 0, cls: 'seg-other', color: '#64748B' }
    ];
    const stackedSegs = totalObj > 0
      ? segments.filter((s) => s.count > 0).map((s) => {
          const pct = Math.max(2, (s.count / totalObj) * 100);
          return `<div class="stacked-seg ${s.cls}" style="width:${pct.toFixed(1)}%" title="${esc(s.label)}: ${esc(s.count)}"></div>`;
        }).join('')
      : '';

    const legendHTML = segments.map((s) => `<div class="legend-item">
      <span class="legend-left"><span class="legend-swatch" style="background:${s.color}"></span><span>${esc(s.label)}</span></span>
      <strong class="mono num">${esc(s.count)}</strong>
    </div>`).join('');

    const pct = d.quotaBytes > 0 ? Math.min(100, Math.round((d.usedBytes / d.quotaBytes) * 100)) : 0;
    const barCls = pct >= 90 ? 'danger' : pct >= 75 ? 'warn' : 'ok';

    const memberRows = (d.members || []).map((m) => `<tr>
      <td>
        <span class="badge ${m.online ? 'badge-ok' : 'badge-neutral'}">
          <span class="status-dot ${m.online ? 'dot-ok dot-pulse' : 'dot-muted'}"></span>
          ${m.online ? '在线' : '离线'}
        </span>
      </td>
      <td class="mono" style="font-size:12px">
        <div class="toolbar-group" style="gap:4px">
          <span>${esc(shortID(m.hostId, 10, 6))}</span>
          ${renderCopyBtn(m.hostId, '复制 Host ID')}
        </div>
      </td>
      <td><span class="badge ${m.role === 'desktop_admin' ? 'badge-accent' : 'badge-info'}">${esc(MEMBER_ROLE_LABELS[m.role] || m.role)}</span></td>
      <td class="mono muted" style="font-size:12px">${esc(fmtTime(m.addedAt))}</td>
    </tr>`).join('');

    const leaseRows = (d.activeLeases || []).map((l) => `<tr>
      <td class="mono" style="font-size:12px;word-break:break-all">${esc(l.key)}</td>
      <td class="mono num">${esc(fmtBytes(l.sizeBytes))}</td>
      <td class="mono num">${esc(l.remainingSec)}s</td>
      <td class="mono muted" style="font-size:12px;white-space:nowrap">${esc(fmtTime(l.expiresAtMs))}</td>
    </tr>`).join('');

    const sampleRows = (d.objectsSample || []).map((o) => `<tr>
      <td class="mono" style="font-size:12px;word-break:break-all">${esc(o.key)}</td>
      <td class="mono num" style="white-space:nowrap">${esc(fmtBytes(o.size))}</td>
      <td class="mono muted" style="font-size:12px;white-space:nowrap">${esc(fmtTime(o.modTime))}</td>
    </tr>`).join('');

    openDrawer(
      d.remark ? `空间详情 · ${d.remark}` : '同步空间详情',
      `<span>${esc(d.spaceId)}</span>${renderCopyBtn(d.spaceId, '复制完整 Space ID')}`,
      `
        <div class="alert alert-accent">
          <span class="alert-icon">${ICONS.shield}</span>
          <span>零知识边界：此处仅展示路径、大小、租约到期与在线成员等元数据，服务端永不接触用户密文内容。</span>
        </div>

        <div class="drawer-section">
          <div class="drawer-section-head">
            <h4 class="drawer-section-title">基础元数据</h4>
            <div class="toolbar-group" style="gap:6px">
              <span class="badge badge-neutral mono">协议 v${esc(d.protocolVersion || '1.0')}</span>
              <span class="badge badge-accent mono">Epoch ${esc(d.epoch)}</span>
              ${d.frozen ? '<span class="badge badge-danger">已冻结</span>' : '<span class="badge badge-ok">正常读写</span>'}
            </div>
          </div>
          <div class="kv-list">
            <div class="kv-row">
              <span class="kv-row-key">容量配额占用</span>
              <span class="kv-row-val mono">${esc(fmtBytes(d.usedBytes))} / ${esc(fmtBytes(d.quotaBytes))} (${pct}%)</span>
            </div>
            <div class="kv-row" style="padding-top:4px">
              <div class="progress"><div class="progress-fill ${barCls}" style="width:${pct}%"></div></div>
            </div>
            <div class="kv-row">
              <span class="kv-row-key">Account ID</span>
              <span class="kv-row-val mono">${esc(d.accountId || '—')}${d.accountId ? renderCopyBtn(d.accountId, '复制 Account ID') : ''}</span>
            </div>
            <div class="kv-row">
              <span class="kv-row-key">注册邀请码</span>
              <span class="kv-row-val mono">${esc(d.inviteToken || '—')}${d.inviteToken ? renderCopyBtn(d.inviteToken, '复制邀请码') : ''}</span>
            </div>
            <div class="kv-row">
              <span class="kv-row-key">创建时间</span>
              <span class="kv-row-val mono muted">${esc(fmtTime(d.createdAt))}</span>
            </div>
            <div class="kv-row">
              <span class="kv-row-key">最近活跃</span>
              <span class="kv-row-val mono muted">${esc(fmtTime(d.lastActiveAt))}</span>
            </div>
          </div>
        </div>

        <div class="drawer-section">
          <div class="drawer-section-head">
            <h4 class="drawer-section-title">群组成员与在线状态 (${esc((d.members || []).length)})</h4>
          </div>
          ${memberRows ? `<div class="table-wrap"><table class="table">
            <thead><tr><th>状态</th><th>Host ID</th><th>设备角色</th><th>加入时间</th></tr></thead>
            <tbody>${memberRows}</tbody>
          </table></div>` : '<div class="muted" style="font-size:13px">暂无成员信息</div>'}
        </div>

        <div class="drawer-section">
          <div class="drawer-section-head">
            <div>
              <h4 class="drawer-section-title">活跃租约 (${esc((d.activeLeases || []).length)})</h4>
              <div class="muted" style="font-size:12px;margin-top:2px">短期分布式锁租约对象，豁免于主配额</div>
            </div>
            ${canWrite ? '<button type="button" id="sweepLeasesBtn" class="btn btn-secondary btn-sm">清理过期租约</button>' : ''}
          </div>
          ${leaseRows ? `<div class="table-wrap"><table class="table">
            <thead><tr><th>租约路径</th><th>大小</th><th>剩余</th><th>到期时间</th></tr></thead>
            <tbody>${leaseRows}</tbody>
          </table></div>` : '<div class="muted" style="font-size:13px">当前无活跃租约</div>'}
        </div>

        <div class="drawer-section">
          <div class="drawer-section-head">
            <h4 class="drawer-section-title">对象分类分布</h4>
            <span class="badge badge-neutral mono">总计 ${esc(totalObj)} 个对象</span>
          </div>
          <div class="stacked-bar">${stackedSegs}</div>
          <div class="stacked-legend">${legendHTML}</div>
        </div>

        <div class="drawer-section">
          <div class="drawer-section-head">
            <h4 class="drawer-section-title">对象样本 Top 50 (按体积降序)</h4>
          </div>
          ${sampleRows ? `<div class="table-wrap"><table class="table">
            <thead><tr><th>对象路径</th><th>体积</th><th>修改时间</th></tr></thead>
            <tbody>${sampleRows}</tbody>
          </table></div>` : '<div class="muted" style="font-size:13px">当前空间暂无对象</div>'}
        </div>
      `,
      { actionsHTML: drawerActionsHTML, preserveScroll: Boolean(opts.preserveScroll) }
    );

    const sweepBtn = $('sweepLeasesBtn');
    if (sweepBtn) {
      sweepBtn.addEventListener('click', async () => {
        sweepBtn.disabled = true;
        try {
          const r = await api('spaces/' + encodeURIComponent(d.spaceId) + '/sweep-leases', { method: 'POST' });
          toast(`已清理 ${r.removed || 0} 个过期租约`, 'ok');
          await openSpaceDetailDrawer(d.spaceId, { inPlace: true });
          loadActiveSection({ silent: true, forceRender: true });
        } catch (err) {
          toast('清理失败：' + err.message, 'danger');
          sweepBtn.disabled = false;
        }
      });
    }
  }

  function openEditSpaceModal(spaceID, fallbackSpace = null) {
    const sp = state.spaces.find((x) => x.spaceId === spaceID) || fallbackSpace;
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
          <input id="editSpaceRemark" class="input" value="${esc(sp.remark || '')}" placeholder="例如：研发主工作站 / 团队空间" />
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
      onOpen: (bodyEl, _footerEl, signal) => {
        const btn = $('saveSpaceBtn');
        bindModalEnterSubmit(bodyEl, btn, signal);
        btn.addEventListener('click', async () => {
          if (btn.disabled) return;
          const remark = $('editSpaceRemark').value.trim();
          const mb = parseInt($('editSpaceQuotaMB').value, 10);
          if (!Number.isFinite(mb) || mb <= 0) {
            toast('请输入有效的正整数配额 (MB)', 'warn');
            return;
          }
          btn.disabled = true;
          try {
            await api('spaces/' + encodeURIComponent(sp.spaceId), {
              method: 'PATCH',
              body: { remark, quotaBytes: mb * 1024 * 1024 }
            });
            closeModal();
            toast('空间配置已更新', 'ok');
            if (state.activeDrawerSpaceId === sp.spaceId && !$('drawerOverlay').classList.contains('hidden')) {
              openSpaceDetailDrawer(sp.spaceId, { inPlace: true });
            }
            loadActiveSection({ silent: true, forceRender: true });
          } catch (err) {
            toast('更新失败：' + err.message, 'danger');
          } finally {
            btn.disabled = false;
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
        const btn = $('confirmFreezeBtn');
        btn.addEventListener('click', async () => {
          if (btn.disabled) return;
          btn.disabled = true;
          try {
            const ep = currentlyFrozen ? 'unfreeze' : 'freeze';
            await api(`spaces/${encodeURIComponent(spaceID)}/${ep}`, { method: 'POST' });
            closeModal();
            toast(`空间已${actionText}`, 'ok');
            if (state.activeDrawerSpaceId === spaceID && !$('drawerOverlay').classList.contains('hidden')) {
              openSpaceDetailDrawer(spaceID, { inPlace: true });
            }
            loadActiveSection({ silent: true, forceRender: true });
          } catch (err) {
            toast(`${actionText}失败：` + err.message, 'danger');
          } finally {
            btn.disabled = false;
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
      onOpen: (bodyEl, _footerEl, signal) => {
        const inp = $('deleteSpaceConfirmInput');
        const btn = $('confirmDeleteSpaceBtn');
        bindModalEnterSubmit(bodyEl, btn, signal);
        inp.addEventListener('input', () => {
          btn.disabled = inp.value.trim() !== spaceID;
        });
        btn.addEventListener('click', async () => {
          if (btn.disabled) return;
          btn.disabled = true;
          try {
            await api('spaces/' + encodeURIComponent(spaceID), { method: 'DELETE' });
            closeModal();
            if (state.activeDrawerSpaceId === spaceID && !$('drawerOverlay').classList.contains('hidden')) {
              closeDrawer();
            }
            toast('同步空间已永久删除', 'ok');
            loadActiveSection({ silent: true, forceRender: true });
          } catch (err) {
            toast('删除失败：' + err.message, 'danger');
          } finally {
            btn.disabled = inp.value.trim() !== spaceID;
          }
        });
      }
    });
  }

  // ==================== 3. Online Connect Hosts ====================
  async function loadHosts(reqSeq, opts = {}) {
    const res = await api('hosts');
    if (reqSeq != null && reqSeq !== state.loadSeq) return;
    state.hosts = res.hosts || [];
    state.counts.hosts = state.hosts.length;
    renderSidebar();
    if (opts.silent && !opts.forceRender && isEditingInViewContainer()) return;
    renderHosts();
  }

  function hostHasRoute(h, kind) {
    return (h.routes || []).some((r) => String(r.kind || 'relay').toLowerCase() === kind);
  }

  function renderHostsListOnly() {
    const mount = $('hostsListMount');
    if (!mount) return;
    const canDisconnect = hasPerm('hosts:disconnect');
    const q = state.hostQuery.trim().toLowerCase();

    const filtered = state.hosts.filter((h) => {
      if (q && !(h.hostName || '').toLowerCase().includes(q) && !String(h.hostId || '').toLowerCase().includes(q)) return false;
      if (state.hostRouteFilter !== 'all' && !hostHasRoute(h, state.hostRouteFilter)) return false;
      return true;
    });

    if (state.hosts.length === 0) {
      const rURL = relayBaseURL();
      mount.innerHTML = `<div class="empty-state">
        <div class="empty-icon">${ICONS.monitor}</div>
        <div class="empty-title">当前没有在线的桌面 Connect 主机</div>
        <div class="empty-desc">在桌面端 StarHelm 设置中填入下方中继地址并开启远程连接，主机通过 Ed25519 挑战认证后将自动上线。</div>
        <div class="url-well" style="width:min(460px,100%);margin-top:6px">
          <span class="url-well-text">${esc(rURL)}</span>
          <button type="button" class="btn btn-secondary btn-xs" data-copy="${esc(rURL)}">${ICONS.copy}<span>复制中继地址</span></button>
        </div>
      </div>`;
      return;
    }

    if (filtered.length === 0) {
      mount.innerHTML = `<div class="empty-state">
        <div class="empty-title">没有匹配条件的在线主机</div>
        <div class="empty-actions">
          <button type="button" class="btn btn-secondary btn-sm" id="resetHostFilterBtn">清空筛选条件</button>
        </div>
      </div>`;
      const rb = $('resetHostFilterBtn');
      if (rb) rb.addEventListener('click', () => { state.hostQuery = ''; state.hostRouteFilter = 'all'; renderHosts(); });
      return;
    }

    const rows = filtered.map((h) => {
      const routePills = (h.routes || []).map((rt) => {
        const k = String(rt.kind || 'relay').toLowerCase();
        const label = ROUTE_KIND_LABELS[k] || k.toUpperCase();
        const cls = k === 'lan' ? 'badge-ok' : k === 'tailscale' ? 'badge-info' : 'badge-accent';
        return `<span class="badge ${cls}" title="${esc(rt.baseUrl || '')}">${esc(label)}</span>`;
      }).join(' ');
      const maxS = Math.max(1, h.maxStreams || 32);
      const actS = h.activeStreams || 0;
      const pct = Math.min(100, Math.round((actS / maxS) * 100));
      const barCls = pct >= 85 ? 'danger' : pct >= 60 ? 'warn' : 'ok';

      return `<tr>
        <td>
          <div style="font-weight:600">${esc(h.hostName || '未命名主机')}</div>
          <div class="toolbar-group" style="gap:5px;margin-top:2px">
            <span class="mono muted" style="font-size:12px" title="${esc(h.hostId)}">${esc(shortID(h.hostId, 10, 6))}</span>
            ${renderCopyBtn(h.hostId, '复制完整 Host ID')}
          </div>
        </td>
        <td>
          ${h.stateSynced
            ? '<span class="badge badge-ok"><span class="status-dot dot-ok dot-pulse"></span>已同步</span>'
            : '<span class="badge badge-warn">同步中</span>'}
        </td>
        <td><div class="toolbar-group" style="gap:5px">${routePills || '<span class="muted">—</span>'}</div></td>
        <td class="num">
          <div>${esc(h.pairedDevicesCount || 0)} 台手机</div>
          ${h.pairingActive ? '<span class="badge badge-accent" style="margin-top:4px">配对窗口开启</span>' : '<span class="muted" style="font-size:11.5px">配对关闭</span>'}
        </td>
        <td style="min-width:140px">
          <div style="display:flex;justify-content:space-between;font-size:12px;margin-bottom:4px" class="mono num">
            <span>${esc(actS)} / ${esc(maxS)}</span>
            <span class="muted">${pct}%</span>
          </div>
          <div class="progress"><div class="progress-fill ${barCls}" style="width:${pct}%"></div></div>
        </td>
        <td class="mono num" style="white-space:nowrap">${esc(fmtDuration(h.uptimeSec))}</td>
        <td>
          ${canDisconnect ? `<button type="button" class="btn btn-danger-ghost btn-xs" data-host-disconnect="${esc(h.hostId)}" data-host-name="${esc(h.hostName || h.hostId)}">强制断开</button>` : '<span class="muted">只读</span>'}
        </td>
      </tr>`;
    }).join('');

    mount.innerHTML = `<div class="table-wrap"><table class="table">
      <thead><tr>
        <th>主机名 / Host ID</th><th>隧道状态</th><th>可用路由</th><th>配对与窗口</th><th>并发流负载</th><th>在线时长</th><th>操作</th>
      </tr></thead>
      <tbody>${rows}</tbody>
    </table></div>`;
  }

  function renderHosts() {
    let totalPaired = 0, totalStreams = 0, totalCap = 0;
    let lanCnt = 0, tsCnt = 0, relayCnt = 0;
    for (const h of state.hosts) {
      totalPaired += (h.pairedDevicesCount || 0);
      totalStreams += (h.activeStreams || 0);
      totalCap += (h.maxStreams || 32);
      if (hostHasRoute(h, 'lan')) lanCnt++;
      if (hostHasRoute(h, 'tailscale')) tsCnt++;
      if (hostHasRoute(h, 'relay')) relayCnt++;
    }

    $('viewContainer').innerHTML = `
      <div class="summary-strip summary-strip-3">
        <div class="stat-mini">
          <div><div class="stat-mini-label">在线桌面主机</div><div class="stat-mini-val" style="color:${state.hosts.length > 0 ? 'var(--ok)' : 'inherit'}">${esc(state.hosts.length)}</div></div>
          <span class="kpi-icon-tile tone-ok">${ICONS.monitor}</span>
        </div>
        <div class="stat-mini">
          <div><div class="stat-mini-label">已配对手机总数</div><div class="stat-mini-val">${esc(totalPaired)}</div></div>
          <span class="kpi-icon-tile tone-info">${ICONS.users}</span>
        </div>
        <div class="stat-mini">
          <div><div class="stat-mini-label">并发隧道流占用</div><div class="stat-mini-val mono">${esc(totalStreams)} <span class="muted" style="font-size:13px;font-weight:500">/ ${esc(totalCap || 32)}</span></div></div>
          <span class="kpi-icon-tile">${ICONS.activity}</span>
        </div>
      </div>

      <div class="card">
        <div class="toolbar" style="margin-bottom:16px">
          <div class="toolbar-group">
            ${renderSearchBox('hostSearchInput', '搜索主机名或 Host ID...', state.hostQuery)}
            <div class="chip-group">
              ${renderChip('hostRouteFilter', 'all', '全部', state.hostRouteFilter, state.hosts.length)}
              ${renderChip('hostRouteFilter', 'lan', '局域网直连', state.hostRouteFilter, lanCnt)}
              ${renderChip('hostRouteFilter', 'tailscale', 'Tailscale', state.hostRouteFilter, tsCnt)}
              ${renderChip('hostRouteFilter', 'relay', '中继', state.hostRouteFilter, relayCnt)}
            </div>
          </div>
          <span class="muted" style="font-size:12px">基于 Ed25519 认证与 yamux 多路复用</span>
        </div>
        <div id="hostsListMount"></div>
      </div>
    `;

    renderHostsListOnly();

    const inp = $('hostSearchInput');
    if (inp) {
      inp.addEventListener('input', (e) => {
        state.hostQuery = e.target.value;
        syncClearBtn(inp);
        renderHostsListOnly();
      });
    }
  }

  function openDisconnectHostModal(hostID, hostName) {
    openModal({
      title: '强制断开在线主机',
      bodyHTML: `
        <p style="margin:0">确认要强制关闭主机 <strong>${esc(hostName)}</strong> (<span class="mono">${esc(hostID)}</span>) 的反向隧道会话吗？</p>
        <p class="muted" style="margin:0;font-size:13px">断开后该主机当前穿透请求将立即中断；桌面端若保持在线会自动重新建立连接。</p>
      `,
      footerHTML: `
        <button type="button" class="btn btn-secondary" data-modal-cancel>取消</button>
        <button type="button" id="confirmDisconnectHostBtn" class="btn btn-danger">确认断开</button>
      `,
      onOpen: () => {
        const btn = $('confirmDisconnectHostBtn');
        btn.addEventListener('click', async () => {
          if (btn.disabled) return;
          btn.disabled = true;
          try {
            await api('hosts/' + encodeURIComponent(hostID) + '/disconnect', { method: 'POST' });
            closeModal();
            toast('已强制断开主机连接', 'ok');
            loadActiveSection({ silent: true, forceRender: true });
          } catch (err) {
            toast('断开失败：' + err.message, 'danger');
          } finally {
            btn.disabled = false;
          }
        });
      }
    });
  }

  // ==================== 4. Invites & Registration ====================
  async function loadInvites(reqSeq, opts = {}) {
    const ov = state.overview || (hasPerm('overview:read') ? await api('overview') : null);
    if (reqSeq != null && reqSeq !== state.loadSeq) return;
    if (ov) {
      state.syncEnabled = Boolean(ov.syncEnabled);
      state.registrationMode = ov.registrationMode || 'invite_only';
    }
    if (!state.syncEnabled) {
      if (opts.silent && !opts.forceRender && isEditingInViewContainer()) return;
      renderInvites();
      return;
    }
    let cfg, invRes;
    try {
      const sysTask = (!state.systemInfo && hasPerm('system:read'))
        ? api('system').then((sys) => { state.systemInfo = sys; }).catch(() => null)
        : Promise.resolve(null);
      [cfg, invRes] = await Promise.all([api('config'), api('invites'), sysTask]);
    } catch (err) {
      if (reqSeq != null && reqSeq !== state.loadSeq) return;
      if (err && err.code === 'sync_disabled') {
        state.syncEnabled = false;
        if (opts.silent && !opts.forceRender && isEditingInViewContainer()) return;
        renderInvites();
        return;
      }
      throw err;
    }
    if (reqSeq != null && reqSeq !== state.loadSeq) return;
    state.syncConfig = cfg || null;
    state.registrationMode = cfg.registrationMode || 'invite_only';
    state.invites = invRes.invites || [];
    if (opts.silent && !opts.forceRender && isEditingInViewContainer()) {
      if ($('invitesListMount')) renderInvitesListOnly();
      return;
    }
    renderInvites();
  }

  function inviteStatusBadge(inv) {
    const st = String(inv.status || 'unknown').trim().toLowerCase();
    if (st === 'active') return '<span class="badge badge-ok">可用</span>';
    if (st === 'used') return '<span class="badge badge-info">已使用</span>';
    if (st === 'expired') return '<span class="badge badge-warn">已过期</span>';
    if (st === 'revoked') return '<span class="badge badge-danger">已吊销</span>';
    return `<span class="badge badge-neutral">${INVITE_STATUS_LABELS[st] ? esc(INVITE_STATUS_LABELS[st]) : (esc(inv.status) || '未知状态')}</span>`;
  }

  function renderInvitesListOnly() {
    const mount = $('invitesListMount');
    if (!mount) return;
    const canWrite = hasPerm('invites:write');
    const q = state.inviteQuery.trim().toLowerCase();

    const filtered = state.invites.filter((inv) => {
      if (state.inviteFilter !== 'all' && inv.status !== state.inviteFilter) return false;
      if (q) {
        const hay = `${inv.token || ''} ${inv.note || ''} ${inv.usedBySpaceId || ''}`.toLowerCase();
        if (!hay.includes(q)) return false;
      }
      return true;
    });

    if (filtered.length === 0) {
      mount.innerHTML = `<div class="empty-state" style="padding:32px 16px">
        <div class="empty-title">${state.invites.length === 0 ? '暂无已签发的邀请码' : '当前筛选条件下无匹配邀请码'}</div>
        <div class="empty-desc">${state.invites.length === 0 ? '在上方表单填写备注与有效期即可签发一次性邀请码。' : '尝试清空搜索词或切换状态标签。'}</div>
      </div>`;
      return;
    }

    const rows = filtered.map((inv) => `<tr>
      <td>
        <div class="toolbar-group" style="gap:5px">
          <span class="mono" style="font-size:12.5px;font-weight:500">${esc(inv.token)}</span>
          ${renderCopyBtn(inv.token, '复制邀请码')}
        </div>
      </td>
      <td>${esc(inv.note || '—')}</td>
      <td class="mono num">${inv.quotaBytes > 0 ? esc(fmtBytes(inv.quotaBytes)) : '<span class="muted">默认配额</span>'}</td>
      <td>${inviteStatusBadge(inv)}</td>
      <td class="mono muted" style="font-size:12px;white-space:nowrap">${inv.expiresAt ? esc(fmtTime(inv.expiresAt)) : '永久有效'}</td>
      <td class="mono muted" style="font-size:12px">${inv.usedBySpaceId ? esc(shortID(inv.usedBySpaceId, 10, 4)) : '—'}</td>
      <td>
        ${canWrite && inv.status === 'active'
          ? `<button type="button" class="btn btn-danger-ghost btn-xs" data-invite-revoke="${esc(inv.token)}">吊销</button>`
          : '<span class="muted">—</span>'}
      </td>
    </tr>`).join('');

    mount.innerHTML = `<div class="table-wrap"><table class="table">
      <thead><tr>
        <th>邀请码 Token</th><th>备注</th><th>空间配额</th><th>状态</th><th>有效期至</th><th>绑定空间</th><th>操作</th>
      </tr></thead>
      <tbody>${rows}</tbody>
    </table></div>`;
  }

  function renderInvites() {
    if (!state.syncEnabled) {
      $('viewContainer').innerHTML = `<div class="card"><div class="empty-state">
        <div class="empty-icon">${ICONS.ticket}</div>
        <div class="empty-title">盲信箱存储未启用</div>
        <div class="empty-desc">当前中继未配置 <span class="copy-code">RELAY_SYNC_DATA_DIR</span>，盲信箱同步与邀请码准入功能处于关闭状态。</div>
      </div></div>`;
      return;
    }

    const canWrite = hasPerm('invites:write');
    const canConfig = hasAnyPerm(['invites:write', 'system:write']);
    const modes = [
      { id: 'invite_only', title: '仅邀请码', tag: '推荐', desc: '新空间初始化必须提供有效的一次性邀请码，适合私有部署与受控团队。' },
      { id: 'open', title: '开放注册', tag: '公开', desc: '任何客户端均可直接初始化新加密空间，默认应用全局配额，也可附带邀请码覆盖。' },
      { id: 'closed', title: '关闭注册', tag: '锁定', desc: '拒绝所有新空间初始化请求；已创建的现有空间不受影响，仍可正常读写。' }
    ];

    const counts = { all: state.invites.length, active: 0, used: 0, expired: 0, revoked: 0 };
    for (const inv of state.invites) {
      if (counts[inv.status] !== undefined) counts[inv.status]++;
    }

    const issuedBannerHTML = state.lastCreatedInvite ? `
      <div class="invite-issued-banner">
        <div class="invite-issued-left">
          <div class="invite-issued-title">${ICONS.check}<span>新邀请码签发成功</span></div>
          <div class="invite-issued-token">${esc(state.lastCreatedInvite.token)}</div>
        </div>
        <div class="toolbar-group">
          <button type="button" class="btn btn-primary btn-sm" data-copy="${esc(state.lastCreatedInvite.token)}">${ICONS.copy}<span>复制邀请码</span></button>
          <button type="button" class="btn btn-ghost btn-sm" id="dismissIssuedBanner">收起</button>
        </div>
      </div>` : '';

    $('viewContainer').innerHTML = `
      <div class="card">
        <div class="card-header">
          <div>
            <h3 class="card-title">空间注册准入模式</h3>
            <p class="card-subtitle">切换策略后立即持久化并实时生效；切换到开放或关闭模式前将弹出二次确认</p>
          </div>
          <span class="badge ${regModeMeta(state.registrationMode).cls}">当前：${esc(regModeMeta(state.registrationMode).label)}</span>
        </div>
        <div class="grid-3">
          ${modes.map((m) => {
            const active = state.registrationMode === m.id;
            return `<button type="button" class="mode-card ${active ? 'active' : ''}" data-reg-mode="${esc(m.id)}" ${canConfig ? '' : 'disabled'}>
              <div class="mode-card-top">
                <div class="mode-card-title-wrap">
                  <span class="mode-radio">${active ? ICONS.check : ''}</span>
                  <span class="mode-card-title">${esc(m.title)}</span>
                </div>
                <span class="badge ${active ? 'badge-accent' : 'badge-neutral'}">${active ? '已启用' : esc(m.tag)}</span>
              </div>
              <div class="mode-card-desc">${esc(m.desc)}</div>
            </button>`;
          }).join('')}
        </div>
      </div>

      ${canWrite ? `<div class="card">
        <div class="card-header">
          <div>
            <h3 class="card-title">签发一次性邀请码</h3>
            <p class="card-subtitle">支持自定义有效期与空间配额上限，签发后立即可复制分发</p>
          </div>
        </div>
        <form id="createInviteForm" style="display:flex;flex-direction:column;gap:14px">
          <div class="invite-form-grid">
            <div class="field col-span-5">
              <label for="invNote">备注（可选）</label>
              <input id="invNote" class="input input-sm" placeholder="例如：张三-研发工作站" />
            </div>
            <div class="field col-span-3">
              <label for="invExpiry">有效期</label>
              <select id="invExpiry" class="select select-sm">
                <option value="24">24 小时</option>
                <option value="72" selected>72 小时 (3天)</option>
                <option value="168">7 天</option>
                <option value="720">30 天</option>
                <option value="never">永久有效</option>
              </select>
            </div>
            <div class="field col-span-4">
              <label for="invQuotaMB">自定义配额 (MB，0 表示默认)</label>
              <input id="invQuotaMB" type="number" min="0" value="${esc(state.inviteQuotaPreset === 'custom' ? '512' : state.inviteQuotaPreset)}" class="input input-sm mono" />
            </div>
          </div>

          <div class="preset-row">
            <div class="preset-chips">
              <span class="preset-label">快捷配额：</span>
              <button type="button" class="chip ${state.inviteQuotaPreset === '0' ? 'active' : ''}" data-quota-preset="0">默认 ${esc(fmtQuotaLabel(getDefaultSpaceQuotaBytes()))}</button>
              <button type="button" class="chip ${state.inviteQuotaPreset === '1024' ? 'active' : ''}" data-quota-preset="1024">1 GB</button>
              <button type="button" class="chip ${state.inviteQuotaPreset === '2048' ? 'active' : ''}" data-quota-preset="2048">2 GB</button>
              <button type="button" class="chip ${state.inviteQuotaPreset === 'custom' ? 'active' : ''}" data-quota-preset="custom">自定义</button>
            </div>
            <button type="submit" id="createInviteSubmitBtn" class="btn btn-primary btn-sm">生成邀请码</button>
          </div>
        </form>
        ${issuedBannerHTML}
      </div>` : ''}

      <div class="card">
        <div class="card-header">
          <div>
            <h3 class="card-title">已签发邀请码</h3>
            <p class="card-subtitle">按签发时间倒序排列 · 支持搜索 Token、备注或已绑定空间</p>
          </div>
          <span class="badge badge-neutral mono">共 ${esc(counts.all)} 条</span>
        </div>
        <div class="toolbar" style="margin-bottom:14px">
          <div class="toolbar-group">
            ${renderSearchBox('inviteSearchInput', '搜索邀请码、备注或空间 ID...', state.inviteQuery)}
            <div class="chip-group">
              ${renderChip('inviteFilter', 'all', '全部', state.inviteFilter, counts.all)}
              ${renderChip('inviteFilter', 'active', '可用', state.inviteFilter, counts.active)}
              ${renderChip('inviteFilter', 'used', '已使用', state.inviteFilter, counts.used)}
              ${renderChip('inviteFilter', 'expired', '已过期', state.inviteFilter, counts.expired)}
              ${renderChip('inviteFilter', 'revoked', '已吊销', state.inviteFilter, counts.revoked)}
            </div>
          </div>
        </div>
        <div id="invitesListMount"></div>
      </div>
    `;

    renderInvitesListOnly();

    const searchInp = $('inviteSearchInput');
    if (searchInp) {
      searchInp.addEventListener('input', (e) => {
        state.inviteQuery = e.target.value;
        syncClearBtn(searchInp);
        renderInvitesListOnly();
      });
    }

    const quotaInp = $('invQuotaMB');
    if (quotaInp) {
      quotaInp.addEventListener('input', () => {
        const v = String(quotaInp.value || '').trim();
        state.inviteQuotaPreset = (v === '0' || v === '1024' || v === '2048') ? v : 'custom';
        document.querySelectorAll('[data-quota-preset]').forEach((el) => {
          el.classList.toggle('active', el.getAttribute('data-quota-preset') === state.inviteQuotaPreset);
        });
      });
    }

    const dismissBtn = $('dismissIssuedBanner');
    if (dismissBtn) {
      dismissBtn.addEventListener('click', () => {
        state.lastCreatedInvite = null;
        renderInvites();
      });
    }

    const form = $('createInviteForm');
    if (form) {
      form.addEventListener('submit', async (e) => {
        e.preventDefault();
        const btn = $('createInviteSubmitBtn');
        if (btn.disabled) return;
        const note = $('invNote').value.trim();
        const expVal = $('invExpiry').value;
        const quotaMB = parseInt($('invQuotaMB').value, 10) || 0;
        const body = { note, quotaBytes: quotaMB > 0 ? quotaMB * 1024 * 1024 : 0 };
        if (expVal === 'never') body.noExpiry = true;
        else body.expiresInHours = parseInt(expVal, 10) || 72;
        btn.disabled = true;
        try {
          const inv = await api('invites', { method: 'POST', body });
          state.lastCreatedInvite = inv;
          await copyText(inv.token, '邀请码已签发并复制到剪贴板', '邀请码已签发，但复制失败，请手动复制');
          await loadActiveSection({ silent: true, forceRender: true });
        } catch (err) {
          toast('创建邀请码失败：' + err.message, 'danger');
        } finally {
          btn.disabled = false;
        }
      });
    }
  }

  function confirmRegModeChange(nextMode) {
    if (state.savingRegMode || nextMode === state.registrationMode) return;
    const applyMode = async () => {
      if (state.savingRegMode) return;
      state.savingRegMode = true;
      try {
        await api('config', { method: 'PATCH', body: { registrationMode: nextMode } });
        state.registrationMode = nextMode;
        toast(`空间准入策略已切换为「${REG_MODE_LABELS[nextMode] || nextMode}」`, 'ok');
        renderInvites();
      } catch (err) {
        toast('更新策略失败：' + humanizeAdminError(err), 'danger');
      } finally {
        state.savingRegMode = false;
      }
    };

    if (nextMode === 'invite_only') {
      applyMode();
      return;
    }

    const isOpen = nextMode === 'open';
    openModal({
      title: isOpen ? '确认切换为「开放注册」模式？' : '确认切换为「关闭注册」模式？',
      bodyHTML: `
        <div class="alert ${isOpen ? 'alert-warn' : 'alert-danger'}">
          ${isOpen
            ? '切换为开放注册后，任何能够访问此中继地址的客户端都无需邀请码即可创建新加密空间并占用磁盘配额。'
            : '切换为关闭注册后，所有新空间初始化请求（即使持有有效邀请码）都将被拒绝；现有空间仍可正常同步。'}
        </div>
        <p class="muted" style="margin:0;font-size:13px">该变更会立即持久化并写入管理操作审计日志。</p>
      `,
      footerHTML: `
        <button type="button" class="btn btn-secondary" data-modal-cancel>取消</button>
        <button type="button" id="confirmRegModeBtn" class="btn ${isOpen ? 'btn-primary' : 'btn-danger'}">确认切换</button>
      `,
      onOpen: () => {
        const btn = $('confirmRegModeBtn');
        btn.addEventListener('click', async () => {
          if (btn.disabled) return;
          btn.disabled = true;
          try {
            closeModal();
            await applyMode();
          } finally {
            btn.disabled = false;
          }
        });
      }
    });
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
        const btn = $('confirmRevokeInvBtn');
        btn.addEventListener('click', async () => {
          if (btn.disabled) return;
          btn.disabled = true;
          try {
            await api('invites/' + encodeURIComponent(token), { method: 'DELETE' });
            closeModal();
            toast('邀请码已吊销', 'ok');
            loadActiveSection({ silent: true, forceRender: true });
          } catch (err) {
            toast('吊销失败：' + err.message, 'danger');
          } finally {
            btn.disabled = false;
          }
        });
      }
    });
  }

  // ==================== 5. Push Hub ====================
  async function loadPush(reqSeq, opts = {}) {
    const ps = await api('push/status');
    if (reqSeq != null && reqSeq !== state.loadSeq) return;
    state.pushStatus = ps;
    if (opts.silent && !opts.forceRender && isEditingInViewContainer()) return;
    renderPush();
  }

  function renderPush() {
    const ps = state.pushStatus || { channels: [], configuredCount: 0, totalSent: 0, totalFailed: 0 };
    const totalAll = (ps.totalSent || 0) + (ps.totalFailed || 0);
    const overallRate = totalAll > 0 ? ((ps.totalSent / totalAll) * 100).toFixed(1) + '%' : '—';

    const cards = (ps.channels || []).map((ch) => {
      const meta = PUSH_CHANNEL_META[ch.channel] || { title: ch.label || ch.channel, subtitle: '离线通知推送通道', icon: 'bell', envVars: [] };
      const sent = ch.sent || 0;
      const failed = ch.failed || 0;
      const chTotal = sent + failed;
      const rate = chTotal > 0 ? ((sent / chTotal) * 100).toFixed(1) + '%' : '—';
      const sentColor = (ch.configured && sent > 0) ? 'var(--ok)' : 'var(--text-muted)';
      const failedColor = failed > 0 ? 'var(--danger)' : 'var(--text-muted)';

      const detailEntries = Object.entries(ch.details || {});
      const kvRows = detailEntries.length
        ? `<div class="kv-list" style="margin-top:6px">${detailEntries.map(([k, v]) => {
            const kLabel = PUSH_DETAIL_LABELS[k] || k;
            const vDisplay = PUSH_DETAIL_VAL_LABELS[v] || v;
            const isURL = /^https?:\/\//i.test(String(v));
            return `<div class="kv-row">
              <span class="kv-row-key">${esc(kLabel)}</span>
              <span class="kv-row-val ${isURL || k.endsWith('Id') ? 'mono' : ''}" style="font-size:12.5px">
                <span class="truncate" style="max-width:280px" title="${esc(v)}">${esc(vDisplay)}</span>
                ${isURL ? renderCopyBtn(v, '复制端点地址') : ''}
              </span>
            </div>`;
          }).join('')}</div>`
        : `<div class="muted" style="font-size:12.5px;padding:12px 0 4px">尚未配置此通道的服务端凭据</div>`;

      const envHintHTML = (!ch.configured && meta.envVars && meta.envVars.length > 0)
        ? `<details class="env-details">
            <summary>配置环境变量说明</summary>
            <div class="env-code-list">
              ${meta.envVars.map((ev) => `<div class="env-code-row"><code>${esc(ev.key)}</code><span>${esc(ev.desc)}</span></div>`).join('')}
            </div>
          </details>`
        : '';

      return `<div class="card push-card">
        <div class="push-card-head">
          <div class="push-card-title-group">
            <span class="kpi-icon-tile ${ch.configured ? 'tone-ok' : 'tone-neutral'}">${ICONS[meta.icon] || ICONS.bell}</span>
            <div style="min-width:0">
              <h3 class="card-title">${esc(meta.title)}</h3>
              <p class="card-subtitle">${esc(meta.subtitle)}</p>
            </div>
          </div>
          ${ch.configured
            ? '<span class="badge badge-ok"><span class="status-dot dot-ok"></span>已就绪</span>'
            : '<span class="badge badge-neutral">未配置</span>'}
        </div>

        <div class="push-stats-strip">
          <div class="push-stat">
            <span class="push-stat-label">投递成功</span>
            <span class="push-stat-val mono" style="color:${sentColor}">${esc(sent)}</span>
          </div>
          <div class="push-stat">
            <span class="push-stat-label">投递失败</span>
            <span class="push-stat-val mono" style="color:${failedColor}">${esc(failed)}</span>
          </div>
          <div class="push-stat">
            <span class="push-stat-label">成功率</span>
            <span class="push-stat-val mono" style="color:${chTotal > 0 ? 'var(--text)' : 'var(--text-muted)'}">${esc(rate)}</span>
          </div>
        </div>

        ${kvRows}
        ${envHintHTML}

        <div class="push-card-foot">
          <span>最近成功投递</span>
          <span class="mono">${esc(fmtTime(ch.lastSentAt))}</span>
        </div>
        ${ch.lastError ? `<div class="alert alert-danger" style="margin-top:10px;font-size:12px"><div><strong>最近异常 (${esc(fmtTime(ch.lastErrorAt))})：</strong><br/>${esc(ch.lastError)}</div></div>` : ''}
      </div>`;
    }).join('');

    $('viewContainer').innerHTML = `
      <div class="kpi-grid-3">
        <div class="kpi-card">
          <div class="kpi-head">
            <div class="kpi-head-left">
              <span class="kpi-icon-tile">${ICONS.bell}</span>
              <span class="kpi-label">已就绪推送通道</span>
            </div>
          </div>
          <div class="kpi-value-row">
            <span class="kpi-value">${esc(ps.configuredCount || 0)}</span>
            <span class="kpi-unit">/ ${esc((ps.channels || []).length)} 个通道</span>
          </div>
        </div>
        <div class="kpi-card">
          <div class="kpi-head">
            <div class="kpi-head-left">
              <span class="kpi-icon-tile ${(ps.totalSent || 0) > 0 ? 'tone-ok' : 'tone-neutral'}">${ICONS.send}</span>
              <span class="kpi-label">累计投递成功</span>
            </div>
            <span class="badge badge-neutral mono">成功率 ${esc(overallRate)}</span>
          </div>
          <div class="kpi-value-row">
            <span class="kpi-value" style="color:${(ps.totalSent || 0) > 0 ? 'var(--ok)' : 'var(--text)'}">${esc(ps.totalSent || 0)}</span>
            <span class="kpi-unit">次</span>
          </div>
        </div>
        <div class="kpi-card">
          <div class="kpi-head">
            <div class="kpi-head-left">
              <span class="kpi-icon-tile ${(ps.totalFailed || 0) > 0 ? 'tone-danger' : 'tone-neutral'}">${ICONS.shield}</span>
              <span class="kpi-label">累计投递失败</span>
            </div>
          </div>
          <div class="kpi-value-row">
            <span class="kpi-value" style="color:${(ps.totalFailed || 0) > 0 ? 'var(--danger)' : 'var(--text)'}">${esc(ps.totalFailed || 0)}</span>
            <span class="kpi-unit">次</span>
          </div>
        </div>
      </div>

      <div class="grid-2">${cards}</div>
    `;
  }

  // ==================== 6. Audit & Runtime Events ====================
  async function loadAuditSection(reqSeq, opts = {}) {
    const aLimit = Math.min(AUDIT_MAX_LIMIT, Math.max(1, state.auditLimit || AUDIT_PAGE_STEP));
    const aqs = new URLSearchParams({ limit: String(aLimit) });
    if (state.auditResultFilter) aqs.set('result', state.auditResultFilter);
    if (state.auditQuery.trim()) aqs.set('q', state.auditQuery.trim());

    const eLimit = Math.min(EVENT_MAX_LIMIT, Math.max(1, state.eventLimit || EVENT_PAGE_STEP));
    const eqs = new URLSearchParams({ limit: String(eLimit) });
    if (state.eventSeverityFilter) eqs.set('severity', state.eventSeverityFilter);
    if (state.eventQuery.trim()) eqs.set('q', state.eventQuery.trim());

    const [auditRes, eventsRes] = await Promise.all([
      api('audit?' + aqs.toString()),
      api('events?' + eqs.toString())
    ]);
    if (reqSeq != null && reqSeq !== state.loadSeq) return;
    state.auditEntries = auditRes.entries || [];
    state.auditTotal = auditRes.total || 0;
    state.runtimeEvents = eventsRes.events || [];
    state.eventTotal = typeof eventsRes.total === 'number' ? eventsRes.total : null;
    if (opts.tableOnly || (opts.silent && !opts.forceRender && isEditingInViewContainer())) {
      if (state.auditSubTab === 'audit' && $('auditListMount')) {
        renderAuditListOnly();
        return;
      }
      if (state.auditSubTab === 'events' && $('eventsListMount')) {
        renderEventsListOnly();
        return;
      }
      if (!opts.forceRender && isEditingInViewContainer()) return;
    }
    renderAuditSection();
  }

  function renderResultBadge(result) {
    if (result === 'ok') return '<span class="badge badge-ok">成功</span>';
    if (result === 'denied') return '<span class="badge badge-warn">拒绝</span>';
    return `<span class="badge badge-danger">${esc(result === 'error' ? '失败' : (result || '失败'))}</span>`;
  }

  function renderSeverityBadge(sev) {
    if (sev === 'error') return '<span class="badge badge-danger">ERROR</span>';
    if (sev === 'warn') return '<span class="badge badge-warn">WARN</span>';
    return `<span class="badge badge-info">${esc((sev || 'info').toUpperCase())}</span>`;
  }

  function getFilteredAuditEntries() {
    if (!state.auditCategoryFilter) return state.auditEntries;
    return state.auditEntries.filter((a) => actionMeta(a.action).cat === state.auditCategoryFilter);
  }

  function syncAuditTabBadges() {
    const auditBadge = document.querySelector('[data-audit-tab="audit"] .seg-count');
    if (auditBadge) auditBadge.textContent = String(state.auditTotal);
    const eventsBadge = document.querySelector('[data-audit-tab="events"] .seg-count');
    if (eventsBadge) eventsBadge.textContent = String(state.runtimeEvents.length);
  }

  function renderAuditListOnly() {
    syncAuditTabBadges();
    const mount = $('auditListMount');
    if (!mount) return;
    const list = getFilteredAuditEntries();
    const sumEl = $('auditCountSummary');
    if (sumEl) sumEl.textContent = `展示 ${list.length} / 总计 ${state.auditTotal} 条`;

    const rows = list.map((a, idx) => {
      const am = actionMeta(a.action);
      return `<tr class="clickable" data-inspect-audit="${idx}">
        <td class="mono muted" style="font-size:12px;white-space:nowrap">${esc(fmtTime(a.timestamp))}</td>
        <td>
          <div style="font-weight:600">${esc(a.actor || '—')}</div>
          <div class="muted" style="font-size:11.5px">${esc(roleLabel(a.actorRole))}</div>
        </td>
        <td>
          <span class="badge ${am.tone}">${esc(am.label)}</span>
          <span class="muted" style="font-size:11.5px;margin-left:5px">${esc(am.catLabel)}</span>
        </td>
        <td class="mono" style="font-size:12px" title="${esc(a.target || '')}">${esc(shortID(a.target || '—', 16, 6))}</td>
        <td class="mono muted" style="font-size:12px">${esc(a.ip || '—')}</td>
        <td>${renderResultBadge(a.result)}</td>
        <td class="secondary" style="font-size:12.5px;max-width:260px"><div class="truncate" title="${esc(a.detail || '')}">${esc(a.detail || '—')}</div></td>
      </tr>`;
    }).join('');

    const loadedCount = state.auditEntries.length;
    const hasMore = loadedCount < state.auditTotal && loadedCount >= state.auditLimit;
    let footerHTML = '';
    if (hasMore && state.auditLimit < AUDIT_MAX_LIMIT) {
      footerHTML = `<div class="load-more-bar">
        <button type="button" class="btn btn-secondary btn-sm" data-load-more="audit">加载更多（已加载 ${esc(loadedCount)} / ${esc(state.auditTotal)} 条）</button>
      </div>`;
    } else if (hasMore && state.auditLimit >= AUDIT_MAX_LIMIT) {
      footerHTML = `<div class="load-more-bar"><span class="muted" style="font-size:12px">已达单次查询上限 ${esc(AUDIT_MAX_LIMIT)} 条，请通过搜索或筛选条件缩小范围</span></div>`;
    }

    mount.innerHTML = rows
      ? `<div class="table-wrap"><table class="table">
          <thead><tr><th>时间</th><th>操作人</th><th>管理动作</th><th>目标对象</th><th>来源 IP</th><th>结果</th><th>详情摘要</th></tr></thead>
          <tbody>${rows}</tbody>
        </table></div>${footerHTML}`
      : `<div class="empty-state" style="padding:36px 16px">
          <div class="empty-title">暂无匹配的操作审计记录</div>
          <div class="empty-desc">尝试清空搜索条件或放宽筛选范围。</div>
        </div>`;
  }

  function renderEventsListOnly() {
    syncAuditTabBadges();
    const mount = $('eventsListMount');
    if (!mount) return;
    const count = state.runtimeEvents.length;
    const sumEl = $('eventCountSummary');
    if (sumEl) {
      sumEl.textContent = state.eventTotal !== null
        ? `展示 ${count} / 总计 ${state.eventTotal} 条`
        : `已加载 ${count} 条 · 内存环形缓冲（最近 ${EVENT_MAX_LIMIT} 条）`;
    }

    const rows = state.runtimeEvents.map((e, idx) => `<tr class="clickable" data-inspect-event="${idx}">
      <td class="mono muted" style="font-size:12px;white-space:nowrap">${esc(fmtTime(e.timestamp))}</td>
      <td>${renderSeverityBadge(e.severity)}</td>
      <td><span class="badge badge-neutral">${esc(EVENT_CAT_LABELS[e.category] || e.category || '系统')}</span></td>
      <td class="mono" style="font-size:12px">${esc(e.code || '—')}</td>
      <td class="mono muted" style="font-size:12px">${esc(formatEventSource(e.source))}</td>
      <td style="font-size:13px">${esc(e.message)}</td>
    </tr>`).join('');

    const hasMore = state.eventTotal !== null
      ? (count < state.eventTotal && count >= state.eventLimit)
      : (count >= state.eventLimit);
    let footerHTML = '';
    if (hasMore && state.eventLimit < EVENT_MAX_LIMIT) {
      footerHTML = `<div class="load-more-bar">
        <button type="button" class="btn btn-secondary btn-sm" data-load-more="events">加载更多（已加载 ${esc(count)} 条）</button>
      </div>`;
    } else if (hasMore && state.eventLimit >= EVENT_MAX_LIMIT) {
      footerHTML = `<div class="load-more-bar"><span class="muted" style="font-size:12px">已达单次查询上限 ${esc(EVENT_MAX_LIMIT)} 条，请通过搜索或级别筛选缩小范围</span></div>`;
    }

    mount.innerHTML = rows
      ? `<div class="table-wrap"><table class="table">
          <thead><tr><th>时间</th><th>级别</th><th>分类</th><th>事件码</th><th>来源</th><th>事件描述</th></tr></thead>
          <tbody>${rows}</tbody>
        </table></div>${footerHTML}`
      : `<div class="empty-state" style="padding:36px 16px">
          <div class="empty-title">暂无运行时安全或异常事件</div>
          <div class="empty-desc">服务运行平稳，当前未记录告警或异常日志。</div>
        </div>`;
  }

  function renderAuditSection() {
    const isAudit = state.auditSubTab === 'audit';
    let bodyHTML = '';

    if (isAudit) {
      bodyHTML = `
        <div class="toolbar" style="margin-bottom:14px">
          <div class="toolbar-group">
            ${renderSearchBox('auditSearchInput', '检索操作人 / 动作 / 目标 / IP...', state.auditQuery)}
            <select id="auditCatSel" class="select select-sm" style="width:136px" aria-label="按模块筛选">
              ${AUDIT_CATEGORIES.map((c) => `<option value="${esc(c.id)}" ${state.auditCategoryFilter === c.id ? 'selected' : ''}>${esc(c.label)}</option>`).join('')}
            </select>
            <select id="auditResultSel" class="select select-sm" style="width:124px" aria-label="按结果筛选">
              <option value="">全部结果</option>
              <option value="ok" ${state.auditResultFilter === 'ok' ? 'selected' : ''}>成功</option>
              <option value="denied" ${state.auditResultFilter === 'denied' ? 'selected' : ''}>拒绝</option>
              <option value="error" ${state.auditResultFilter === 'error' ? 'selected' : ''}>失败</option>
            </select>
            <button type="button" id="auditFilterGo" class="btn btn-secondary btn-sm">查询</button>
            <button type="button" id="auditFilterReset" class="btn btn-ghost btn-sm">重置</button>
          </div>
          <div class="toolbar-group">
            <span id="auditCountSummary" class="muted" style="font-size:12px"></span>
            <button type="button" id="exportAuditBtn" class="btn btn-secondary btn-sm">${ICONS.download}<span>导出 JSON</span></button>
          </div>
        </div>
        <div id="auditListMount"></div>
      `;
    } else {
      bodyHTML = `
        <div class="toolbar" style="margin-bottom:14px">
          <div class="toolbar-group">
            ${renderSearchBox('eventSearchInput', '检索分类 / 事件码 / 来源 / 描述...', state.eventQuery)}
            <select id="eventSevSel" class="select select-sm" style="width:128px" aria-label="按级别筛选">
              <option value="">全部级别</option>
              <option value="error" ${state.eventSeverityFilter === 'error' ? 'selected' : ''}>ERROR</option>
              <option value="warn" ${state.eventSeverityFilter === 'warn' ? 'selected' : ''}>WARN</option>
              <option value="info" ${state.eventSeverityFilter === 'info' ? 'selected' : ''}>INFO</option>
            </select>
            <button type="button" id="eventFilterGo" class="btn btn-secondary btn-sm">查询</button>
            <button type="button" id="eventFilterReset" class="btn btn-ghost btn-sm">重置</button>
          </div>
          <div class="toolbar-group">
            <span id="eventCountSummary" class="muted" style="font-size:12px"></span>
            <button type="button" id="exportEventsBtn" class="btn btn-secondary btn-sm">${ICONS.download}<span>导出 JSON</span></button>
          </div>
        </div>
        <div id="eventsListMount"></div>
      `;
    }

    $('viewContainer').innerHTML = `
      <div class="card">
        <div class="toolbar" style="margin-bottom:18px">
          <div class="segmented">
            <button type="button" class="seg-btn ${isAudit ? 'active' : ''}" data-audit-tab="audit">
              <span>管理操作审计</span>
              <span class="seg-count">${esc(state.auditTotal)}</span>
            </button>
            <button type="button" class="seg-btn ${!isAudit ? 'active' : ''}" data-audit-tab="events">
              <span>运行异常与安全事件</span>
              <span class="seg-count">${esc(state.runtimeEvents.length)}</span>
            </button>
          </div>
          <span class="muted" style="font-size:12px">点击任意行可检视完整结构化日志</span>
        </div>
        ${bodyHTML}
      </div>
    `;

    if (isAudit) {
      renderAuditListOnly();
      const go = () => {
        clearAuditSearchDebounce();
        state.auditQuery = $('auditSearchInput').value;
        state.auditResultFilter = $('auditResultSel').value;
        state.auditLimit = AUDIT_PAGE_STEP;
        loadActiveSection({ silent: true, tableOnly: true });
      };
      $('auditFilterGo').addEventListener('click', go);
      $('auditResultSel').addEventListener('change', go);
      $('auditCatSel').addEventListener('change', (e) => {
        state.auditCategoryFilter = e.target.value;
        renderAuditListOnly();
      });
      $('auditSearchInput').addEventListener('input', (e) => {
        state.auditQuery = e.target.value;
        syncClearBtn(e.target);
        clearAuditSearchDebounce();
        auditSearchTimer = setTimeout(() => {
          auditSearchTimer = null;
          if (state.activeSection === 'audit' && state.auditSubTab === 'audit') {
            state.auditLimit = AUDIT_PAGE_STEP;
            loadActiveSection({ silent: true, tableOnly: true });
          }
        }, 280);
      });
      $('auditSearchInput').addEventListener('keydown', (e) => {
        if (e.key === 'Enter' && !e.isComposing && e.keyCode !== 229) {
          e.preventDefault();
          go();
        }
      });
      $('auditFilterReset').addEventListener('click', () => {
        clearAuditSearchDebounce();
        state.auditQuery = '';
        state.auditCategoryFilter = '';
        state.auditResultFilter = '';
        state.auditLimit = AUDIT_PAGE_STEP;
        loadActiveSection({ silent: true, forceRender: true });
      });
      $('exportAuditBtn').addEventListener('click', () => {
        downloadJSON(`starhelm-audit-${Date.now()}.json`, getFilteredAuditEntries());
      });
    } else {
      renderEventsListOnly();
      const go = () => {
        clearEventSearchDebounce();
        state.eventQuery = $('eventSearchInput').value;
        state.eventSeverityFilter = $('eventSevSel').value;
        state.eventLimit = EVENT_PAGE_STEP;
        loadActiveSection({ silent: true, tableOnly: true });
      };
      $('eventFilterGo').addEventListener('click', go);
      $('eventSevSel').addEventListener('change', go);
      $('eventSearchInput').addEventListener('input', (e) => {
        state.eventQuery = e.target.value;
        syncClearBtn(e.target);
        clearEventSearchDebounce();
        eventSearchTimer = setTimeout(() => {
          eventSearchTimer = null;
          if (state.activeSection === 'audit' && state.auditSubTab === 'events') {
            state.eventLimit = EVENT_PAGE_STEP;
            loadActiveSection({ silent: true, tableOnly: true });
          }
        }, 280);
      });
      $('eventSearchInput').addEventListener('keydown', (e) => {
        if (e.key === 'Enter' && !e.isComposing && e.keyCode !== 229) {
          e.preventDefault();
          go();
        }
      });
      $('eventFilterReset').addEventListener('click', () => {
        clearEventSearchDebounce();
        state.eventQuery = '';
        state.eventSeverityFilter = '';
        state.eventLimit = EVENT_PAGE_STEP;
        loadActiveSection({ silent: true, forceRender: true });
      });
      $('exportEventsBtn').addEventListener('click', () => {
        downloadJSON(`starhelm-events-${Date.now()}.json`, state.runtimeEvents);
      });
    }
  }

  function openAuditInspectModal(entry) {
    if (!entry) return;
    const am = actionMeta(entry.action);
    const jsonStr = JSON.stringify(entry, null, 2);
    openModal({
      title: `审计详情 · ${am.label}`,
      bodyHTML: `
        <div class="kv-list">
          <div class="kv-row"><span class="kv-row-key">操作时间</span><span class="kv-row-val mono">${esc(fmtTime(entry.timestamp))}</span></div>
          <div class="kv-row"><span class="kv-row-key">操作人</span><span class="kv-row-val"><strong>${esc(entry.actor || '—')}</strong> <span class="badge badge-neutral">${esc(roleLabel(entry.actorRole))}</span></span></div>
          <div class="kv-row"><span class="kv-row-key">管理动作</span><span class="kv-row-val"><span class="badge ${am.tone}">${esc(am.label)}</span> <span class="mono muted" style="font-size:12px">${esc(entry.action)}</span></span></div>
          <div class="kv-row"><span class="kv-row-key">目标对象</span><span class="kv-row-val mono">${esc(entry.target || '—')}${entry.target ? renderCopyBtn(entry.target, '复制目标') : ''}</span></div>
          <div class="kv-row"><span class="kv-row-key">来源 IP</span><span class="kv-row-val mono">${esc(entry.ip || '—')}</span></div>
          <div class="kv-row"><span class="kv-row-key">执行结果</span><span class="kv-row-val">${renderResultBadge(entry.result)}</span></div>
          <div class="kv-row"><span class="kv-row-key">详情说明</span><span class="kv-row-val">${esc(entry.detail || '—')}</span></div>
        </div>
        <div class="field">
          <label>原始 JSON 载荷</label>
          <pre class="json-pre">${esc(jsonStr)}</pre>
        </div>
      `,
      footerHTML: `
        <button type="button" class="btn btn-secondary" id="copyInspectJsonBtn">${ICONS.copy}<span>复制 JSON</span></button>
        <button type="button" class="btn btn-primary" data-modal-cancel>关闭</button>
      `,
      onOpen: () => {
        $('copyInspectJsonBtn').addEventListener('click', () => copyText(jsonStr, '已复制审计 JSON'));
      }
    });
  }

  function openEventInspectModal(ev) {
    if (!ev) return;
    const jsonStr = JSON.stringify(ev, null, 2);
    openModal({
      title: `运行事件详情 · ${ev.code || ev.category || 'EVENT'}`,
      bodyHTML: `
        <div class="kv-list">
          <div class="kv-row"><span class="kv-row-key">发生时间</span><span class="kv-row-val mono">${esc(fmtTime(ev.timestamp))}</span></div>
          <div class="kv-row"><span class="kv-row-key">严重级别</span><span class="kv-row-val">${renderSeverityBadge(ev.severity)}</span></div>
          <div class="kv-row"><span class="kv-row-key">事件分类</span><span class="kv-row-val"><span class="badge badge-neutral">${esc(EVENT_CAT_LABELS[ev.category] || ev.category || '系统')}</span></span></div>
          <div class="kv-row"><span class="kv-row-key">事件码</span><span class="kv-row-val mono">${esc(ev.code || '—')}</span></div>
          <div class="kv-row"><span class="kv-row-key">来源</span><span class="kv-row-val mono">${esc(formatEventSource(ev.source))}</span></div>
          <div class="kv-row"><span class="kv-row-key">描述信息</span><span class="kv-row-val">${esc(ev.message || '—')}</span></div>
        </div>
        <div class="field">
          <label>原始 JSON 载荷</label>
          <pre class="json-pre">${esc(jsonStr)}</pre>
        </div>
      `,
      footerHTML: `
        <button type="button" class="btn btn-secondary" id="copyEventJsonBtn">${ICONS.copy}<span>复制 JSON</span></button>
        <button type="button" class="btn btn-primary" data-modal-cancel>关闭</button>
      `,
      onOpen: () => {
        $('copyEventJsonBtn').addEventListener('click', () => copyText(jsonStr, '已复制事件 JSON'));
      }
    });
  }

  // ==================== 7. Users & RBAC Roles ====================
  async function loadRBACSection(reqSeq, opts = {}) {
    if (!hasPerm('users:read') && hasPerm('roles:read')) state.rbacSubTab = 'roles';
    if (!hasPerm('roles:read') && hasPerm('users:read')) state.rbacSubTab = 'users';

    const promises = [];
    let nextUsers = null;
    let nextRoles = null;
    let nextPerms = null;
    if (hasPerm('users:read')) promises.push(api('users').then((r) => { nextUsers = r.users || []; }));
    if (hasAnyPerm(['roles:read', 'users:read'])) {
      promises.push(api('roles').then((r) => {
        nextRoles = r.roles || [];
        nextPerms = r.permissions || [];
      }));
    }
    await Promise.all(promises);
    if (reqSeq != null && reqSeq !== state.loadSeq) return;
    if (nextUsers !== null) state.users = nextUsers;
    if (nextRoles !== null) state.roles = nextRoles;
    if (nextPerms !== null) state.permissionDefs = nextPerms;
    if (opts.silent && !opts.forceRender && isEditingInViewContainer()) {
      if (state.rbacSubTab === 'users' && $('usersListMount')) renderUsersListOnly();
      return;
    }
    renderRBACSection();
  }

  function renderUsersListOnly() {
    const mount = $('usersListMount');
    if (!mount) return;
    const canUsersWrite = hasPerm('users:write');
    const q = state.userQuery.trim().toLowerCase();

    const filtered = state.users.filter((u) => {
      if (state.userFilter === 'enabled' && !u.enabled) return false;
      if (state.userFilter === 'disabled' && u.enabled) return false;
      if (state.userFilter === 'must_change' && !u.mustChangePassword) return false;
      if (q) {
        const hay = `${u.username || ''} ${u.displayName || ''} ${roleLabel(u.roleId, u.roleName)}`.toLowerCase();
        if (!hay.includes(q)) return false;
      }
      return true;
    });

    if (filtered.length === 0) {
      mount.innerHTML = `<div class="empty-state" style="padding:32px 16px"><div class="empty-title">暂无匹配的控制台用户</div></div>`;
      return;
    }

    const rows = filtered.map((u) => {
      const isSelf = state.user && u.id === state.user.id;
      const initial = (u.displayName || u.username || 'U').slice(0, 1).toUpperCase();
      return `<tr>
        <td>
          <div class="user-cell">
            <span class="user-avatar-sm">${esc(initial)}</span>
            <div>
              <div style="font-weight:600;display:flex;align-items:center;gap:6px">
                <span>${esc(u.username)}</span>
                ${isSelf ? '<span class="badge badge-accent">当前账号</span>' : ''}
              </div>
              <div class="muted" style="font-size:12px">${esc(u.displayName || '未设置显示名')}</div>
            </div>
          </div>
        </td>
        <td><span class="badge ${u.roleId === 'super_admin' ? 'badge-accent' : 'badge-neutral'}">${esc(roleLabel(u.roleId, u.roleName))}</span></td>
        <td>
          <div class="toolbar-group" style="gap:5px">
            ${u.enabled ? '<span class="badge badge-ok">已启用</span>' : '<span class="badge badge-danger">已禁用</span>'}
            ${u.mustChangePassword ? '<span class="badge badge-warn">需改密</span>' : ''}
          </div>
        </td>
        <td class="mono num">${esc(u.activeSessions || 0)}</td>
        <td class="mono muted" style="font-size:12px;white-space:nowrap">${esc(fmtTime(u.lastLoginAt))}</td>
        <td>
          ${canUsersWrite ? `<div class="action-row">
            <button type="button" class="btn btn-secondary btn-xs" data-user-edit="${esc(u.id)}">编辑</button>
            <button type="button" class="btn btn-secondary btn-xs" data-user-toggle="${esc(u.id)}" data-enabled="${u.enabled ? '1' : '0'}" ${isSelf ? 'disabled title="当前登录账号不可禁用自身"' : ''}>${u.enabled ? '禁用' : '启用'}</button>
            <button type="button" class="btn btn-warn-ghost btn-xs" data-user-reset="${esc(u.id)}">重置密码</button>
            <button type="button" class="btn btn-danger-ghost btn-xs" data-user-delete="${esc(u.id)}" ${isSelf ? 'disabled title="当前登录账号不可删除自身"' : ''}>删除</button>
          </div>` : '<span class="muted">只读</span>'}
        </td>
      </tr>`;
    }).join('');

    mount.innerHTML = `<div class="table-wrap"><table class="table">
      <thead><tr><th>账号 / 显示名</th><th>分配角色</th><th>账号状态</th><th>活跃会话</th><th>最近登录</th><th>操作</th></tr></thead>
      <tbody>${rows}</tbody>
    </table></div>`;
  }

  function renderRBACSection() {
    const canUsersRead = hasPerm('users:read');
    const canUsersWrite = hasPerm('users:write');
    const canRolesRead = hasPerm('roles:read');
    const canRolesWrite = hasPerm('roles:write');
    const isUsers = state.rbacSubTab === 'users';

    let bodyHTML = '';
    if (isUsers && canUsersRead) {
      let enabledCnt = 0, disabledCnt = 0, mustChangeCnt = 0;
      for (const u of state.users) {
        if (u.enabled) enabledCnt++; else disabledCnt++;
        if (u.mustChangePassword) mustChangeCnt++;
      }

      bodyHTML = `
        <div class="alert alert-accent" style="margin-bottom:16px">
          <span class="alert-icon">${ICONS.shield}</span>
          <span>安全策略：禁用、删除账号或变更所属角色会<strong>立即吊销该账号的所有活跃会话</strong>，强制重新鉴权。</span>
        </div>
        <div class="toolbar" style="margin-bottom:14px">
          <div class="toolbar-group">
            ${renderSearchBox('userSearchInput', '搜索用户名、显示名或角色...', state.userQuery)}
            <div class="chip-group">
              ${renderChip('userFilter', 'all', '全部', state.userFilter, state.users.length)}
              ${renderChip('userFilter', 'enabled', '已启用', state.userFilter, enabledCnt)}
              ${renderChip('userFilter', 'disabled', '已禁用', state.userFilter, disabledCnt)}
              ${renderChip('userFilter', 'must_change', '需改密', state.userFilter, mustChangeCnt)}
            </div>
          </div>
          ${canUsersWrite ? '<button type="button" id="addUserBtn" class="btn btn-primary btn-sm">+ 新增用户</button>' : ''}
        </div>
        <div id="usersListMount"></div>
      `;
    } else if (canRolesRead) {
      const cards = state.roles.map((r) => {
        const permBadges = (r.permissions || []).map((p) =>
          `<span class="badge badge-neutral badge-tag" title="${esc(p)}">${esc(permLabel(p))}</span>`
        ).join('');
        return `<div class="role-card">
          <div class="role-card-head">
            <div>
              <div style="display:flex;align-items:center;gap:7px;flex-wrap:wrap">
                <h4 class="card-title">${esc(roleLabel(r.id, r.name))}</h4>
                ${r.builtin ? '<span class="badge badge-neutral">系统内置</span>' : '<span class="badge badge-accent">自定义</span>'}
              </div>
              <div class="muted" style="font-size:12px;margin-top:3px">已绑定 <strong>${esc(r.userCount || 0)}</strong> 名用户 · 共 ${esc((r.permissions || []).length)} 项权限</div>
            </div>
            ${canRolesWrite && !r.builtin ? `<div class="action-row">
              <button type="button" class="btn btn-secondary btn-xs" data-role-edit="${esc(r.id)}">编辑</button>
              <button type="button" class="btn btn-danger-ghost btn-xs" data-role-delete="${esc(r.id)}">删除</button>
            </div>` : ''}
          </div>
          <div class="secondary" style="font-size:12.5px;line-height:1.5">${esc(r.description || '未填写角色描述')}</div>
          <div class="role-perm-wrap">
            ${permBadges || '<span class="muted" style="font-size:12px">未授予任何权限</span>'}
          </div>
        </div>`;
      }).join('');

      bodyHTML = `
        <div class="alert alert-accent" style="margin-bottom:16px">
          <span class="alert-icon">${ICONS.shield}</span>
          <span>系统内置角色（超级管理员 / 运维管理员 / 只读审计员）受保护不可修改或删除；可按需创建细粒度自定义角色。</span>
        </div>
        <div class="toolbar" style="margin-bottom:14px">
          <span class="muted" style="font-size:12.5px">共 ${esc(state.roles.length)} 个角色</span>
          ${canRolesWrite ? '<button type="button" id="addRoleBtn" class="btn btn-primary btn-sm">+ 新增自定义角色</button>' : ''}
        </div>
        <div class="roles-grid">${cards}</div>
      `;
    }

    $('viewContainer').innerHTML = `
      <div class="card">
        <div class="toolbar" style="margin-bottom:18px">
          <div class="segmented">
            ${canUsersRead ? `<button type="button" class="seg-btn ${isUsers ? 'active' : ''}" data-rbac-tab="users"><span>用户管理</span><span class="seg-count">${esc(state.users.length)}</span></button>` : ''}
            ${canRolesRead ? `<button type="button" class="seg-btn ${!isUsers ? 'active' : ''}" data-rbac-tab="roles"><span>角色与权限</span><span class="seg-count">${esc(state.roles.length)}</span></button>` : ''}
          </div>
        </div>
        ${bodyHTML}
      </div>
    `;

    if (isUsers && canUsersRead) {
      renderUsersListOnly();
      const inp = $('userSearchInput');
      if (inp) {
        inp.addEventListener('input', (e) => {
          state.userQuery = e.target.value;
          syncClearBtn(inp);
          renderUsersListOnly();
        });
      }
    }

    const addUserBtn = $('addUserBtn');
    if (addUserBtn) addUserBtn.addEventListener('click', openCreateUserModal);
    const addRoleBtn = $('addRoleBtn');
    if (addRoleBtn) addRoleBtn.addEventListener('click', () => openRoleEditorModal(null));
  }

  function openCreateUserModal() {
    const roleOptions = state.roles.map((r) => `<option value="${esc(r.id)}">${esc(roleLabel(r.id, r.name))}</option>`).join('');
    openModal({
      title: '新增控制台用户',
      bodyHTML: `
        <div class="field">
          <label for="newUserUsername">用户名</label>
          <input id="newUserUsername" class="input" placeholder="2-64 位字母、数字及 . _ -" />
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
        <label class="check-label">
          <input id="newUserMustChange" type="checkbox" class="check-input" checked />
          <span>要求该用户首次登录时强制修改密码</span>
        </label>
      `,
      footerHTML: `
        <button type="button" class="btn btn-secondary" data-modal-cancel>取消</button>
        <button type="button" id="submitCreateUserBtn" class="btn btn-primary">创建用户</button>
      `,
      onOpen: (bodyEl, _footerEl, signal) => {
        const btn = $('submitCreateUserBtn');
        bindModalEnterSubmit(bodyEl, btn, signal);
        btn.addEventListener('click', async () => {
          if (btn.disabled) return;
          const username = $('newUserUsername').value.trim();
          const displayName = $('newUserDisplay').value.trim();
          const roleId = $('newUserRole').value;
          const password = $('newUserPassword').value;
          const mustChangePassword = $('newUserMustChange').checked;
          if (!username || password.length < 8) {
            toast('请填写用户名及至少 8 位初始密码', 'warn');
            return;
          }
          btn.disabled = true;
          try {
            await api('users', { method: 'POST', body: { username, displayName, roleId, password, mustChangePassword } });
            closeModal();
            toast('用户已创建', 'ok');
            loadActiveSection({ silent: true, forceRender: true });
          } catch (err) {
            toast('创建失败：' + err.message, 'danger');
          } finally {
            btn.disabled = false;
          }
        });
      }
    });
  }

  function openEditUserModal(userID) {
    const u = state.users.find((x) => x.id === userID);
    if (!u) return;
    const roleOptions = state.roles.map((r) => `<option value="${esc(r.id)}" ${r.id === u.roleId ? 'selected' : ''}>${esc(roleLabel(r.id, r.name))}</option>`).join('');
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
        <button type="button" id="submitEditUserBtn" class="btn btn-primary">保存修改</button>
      `,
      onOpen: (bodyEl, _footerEl, signal) => {
        const btn = $('submitEditUserBtn');
        bindModalEnterSubmit(bodyEl, btn, signal);
        btn.addEventListener('click', async () => {
          if (btn.disabled) return;
          const displayName = $('editUserDisplay').value.trim();
          const roleId = $('editUserRole').value;
          btn.disabled = true;
          try {
            await api('users/' + encodeURIComponent(u.id), { method: 'PATCH', body: { displayName, roleId } });
            closeModal();
            toast('用户信息已更新', 'ok');
            loadActiveSection({ silent: true, forceRender: true });
          } catch (err) {
            toast('更新失败：' + err.message, 'danger');
          } finally {
            btn.disabled = false;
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
      onOpen: (bodyEl, _footerEl, signal) => {
        const btn = $('confirmResetPwBtn');
        bindModalEnterSubmit(bodyEl, btn, signal);
        btn.addEventListener('click', async () => {
          if (btn.disabled) return;
          const password = $('resetPwCustom').value.trim();
          btn.disabled = true;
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
                    <button type="button" id="copyTempPwBtn" class="btn btn-primary btn-sm">${ICONS.copy}<span>复制密码</span></button>
                  </div>
                </div>
              `,
              footerHTML: '<button type="button" class="btn btn-secondary" data-modal-cancel>我已妥善保存</button>',
              onOpen: () => {
                $('copyTempPwBtn').addEventListener('click', () => copyText(res.temporaryPassword, '临时密码已复制'));
              }
            });
            loadActiveSection({ silent: true, forceRender: true });
          } catch (err) {
            toast('重置失败：' + err.message, 'danger');
          } finally {
            btn.disabled = false;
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
        const btn = $('confirmDelUserBtn');
        btn.addEventListener('click', async () => {
          if (btn.disabled) return;
          btn.disabled = true;
          try {
            await api('users/' + encodeURIComponent(u.id), { method: 'DELETE' });
            closeModal();
            toast('用户已删除', 'ok');
            loadActiveSection({ silent: true, forceRender: true });
          } catch (err) {
            toast('删除失败：' + err.message, 'danger');
          } finally {
            btn.disabled = false;
          }
        });
      }
    });
  }

  function openRoleEditorModal(roleObj) {
    const isEdit = Boolean(roleObj);
    const selectedSet = new Set(roleObj ? (roleObj.permissions || []) : ['overview:read']);
    const validKeySet = new Set((state.permissionDefs || []).map((d) => d.key));
    const defMap = {};
    for (const d of (state.permissionDefs || [])) defMap[d.key] = d;

    const matrixHTML = PERM_GROUPS.map((grp, gIdx) => {
      const keys = grp.keys.filter((k) => validKeySet.size === 0 || validKeySet.has(k));
      if (!keys.length) return '';
      return `<div class="perm-group" data-perm-group="${gIdx}">
        <div class="perm-group-head">
          <span class="perm-group-title">${esc(grp.name)}</span>
          <button type="button" class="btn btn-ghost btn-xs" data-toggle-group="${gIdx}">全选</button>
        </div>
        <div class="perm-items">
          ${keys.map((k) => {
            const label = permLabel(k);
            const desc = defMap[k] && defMap[k].label !== label ? defMap[k].label : k;
            return `<label class="check-label">
              <input type="checkbox" class="check-input" name="rolePerm" value="${esc(k)}" ${selectedSet.has(k) ? 'checked' : ''} />
              <span>
                <span style="font-weight:500">${esc(label)}</span>
                <span class="perm-key">${esc(desc)}</span>
              </span>
            </label>`;
          }).join('')}
        </div>
      </div>`;
    }).join('');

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
          <div class="toolbar">
            <label>权限矩阵</label>
            <span id="rolePermCounter" class="badge badge-accent mono">已选 ${selectedSet.size} 项权限</span>
          </div>
          <div class="perm-groups">${matrixHTML}</div>
        </div>
      `,
      footerHTML: `
        <button type="button" class="btn btn-secondary" data-modal-cancel>取消</button>
        <button type="button" id="saveRoleBtn" class="btn btn-primary">${isEdit ? '保存权限' : '创建角色'}</button>
      `,
      onOpen: (bodyEl, _footerEl, signal) => {
        const root = document.createElement('div');
        root.className = 'role-editor-root';
        while (bodyEl.firstChild) root.appendChild(bodyEl.firstChild);
        bodyEl.appendChild(root);

        const updateCounter = () => {
          const all = root.querySelectorAll('input[name="rolePerm"]');
          const checked = root.querySelectorAll('input[name="rolePerm"]:checked');
          const cEl = $('rolePermCounter');
          if (cEl) cEl.textContent = `已选 ${checked.length} / ${all.length} 项权限`;
          root.querySelectorAll('[data-perm-group]').forEach((grpEl) => {
            const gInputs = grpEl.querySelectorAll('input[name="rolePerm"]');
            const gChecked = grpEl.querySelectorAll('input[name="rolePerm"]:checked');
            const toggleBtn = grpEl.querySelector('[data-toggle-group]');
            if (toggleBtn) toggleBtn.textContent = gChecked.length === gInputs.length ? '取消全选' : '全选';
          });
        };
        updateCounter();

        root.addEventListener('change', (e) => {
          if (e.target.name === 'rolePerm') updateCounter();
        }, { signal });
        root.addEventListener('click', (e) => {
          const btn = e.target.closest('[data-toggle-group]');
          if (!btn) return;
          const grpEl = root.querySelector(`[data-perm-group="${btn.getAttribute('data-toggle-group')}"]`);
          if (!grpEl) return;
          const inputs = Array.from(grpEl.querySelectorAll('input[name="rolePerm"]'));
          const allChecked = inputs.every((i) => i.checked);
          inputs.forEach((i) => { i.checked = !allChecked; });
          updateCounter();
        }, { signal });

        const saveBtn = $('saveRoleBtn');
        saveBtn.addEventListener('click', async () => {
          if (saveBtn.disabled) return;
          const id = $('roleIdInput').value.trim();
          const name = $('roleNameInput').value.trim();
          const description = $('roleDescInput').value.trim();
          const permissions = Array.from(root.querySelectorAll('input[name="rolePerm"]:checked')).map((el) => el.value);
          if (!name) {
            toast('请填写角色名称', 'warn');
            return;
          }
          saveBtn.disabled = true;
          try {
            if (isEdit) {
              await api('roles/' + encodeURIComponent(roleObj.id), { method: 'PATCH', body: { name, description, permissions } });
              toast('角色权限已更新', 'ok');
            } else {
              await api('roles', { method: 'POST', body: { id, name, description, permissions } });
              toast('自定义角色已创建', 'ok');
            }
            closeModal();
            loadActiveSection({ silent: true, forceRender: true });
          } catch (err) {
            toast('保存失败：' + err.message, 'danger');
          } finally {
            saveBtn.disabled = false;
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
        const btn = $('confirmDelRoleBtn');
        btn.addEventListener('click', async () => {
          if (btn.disabled) return;
          btn.disabled = true;
          try {
            await api('roles/' + encodeURIComponent(r.id), { method: 'DELETE' });
            closeModal();
            toast('角色已删除', 'ok');
            loadActiveSection({ silent: true, forceRender: true });
          } catch (err) {
            toast('删除失败：' + err.message, 'danger');
          } finally {
            btn.disabled = false;
          }
        });
      }
    });
  }

  // ==================== 8. System Health & Config ====================
  async function loadSystem(reqSeq, opts = {}) {
    const info = await api('system');
    if (reqSeq != null && reqSeq !== state.loadSeq) return;
    state.systemInfo = info;
    if (opts.silent && !opts.forceRender && isEditingInViewContainer()) return;
    renderSystem();
  }

  function buildSystemDiagnosticSummary(sys) {
    const lim = sys.limits || {};
    return [
      `=== StarHelm Relay 系统诊断摘要 ===`,
      `Go 运行时: ${sys.goVersion} (${sys.goos}/${sys.goarch}, ${sys.numCPU} 逻辑核心)`,
      `活跃协程 / GC: ${sys.goroutines} Goroutines / ${sys.gcCycles} 次 GC`,
      `内存占用: HeapAlloc ${(sys.heapAllocMB || 0).toFixed(1)} MB / HeapSys ${(sys.heapSysMB || 0).toFixed(1)} MB / Sys ${(sys.sysMemMB || 0).toFixed(1)} MB`,
      `运行时长: ${fmtDuration(sys.uptimeSec)} (启动于 ${fmtTime(sys.startedAt)})`,
      `存储模式: ${sys.syncEnabled ? '持久化磁盘存储' : '纯内存无状态模式'} (磁盘扫描 ${sys.diskScanCount || 0} 次)`,
      `控制台监听: ${listenerLabel(sys.adminListenerMode)}`,
      `PublicBaseURL: ${sys.publicBaseURL || '自动推导'}`,
      `限流与配额: 单主机并发流 ${lim.maxConcurrentStreamsPerHost}, 默认空间配额 ${fmtBytes(lim.defaultSyncQuotaBytes)}, 单对象上限 ${fmtBytes(lim.maxSyncObjectBytes)}`
    ].join('\n');
  }

  function renderSystem() {
    const sys = state.systemInfo;
    if (!sys) return;
    const lim = sys.limits || {};
    const heapAlloc = Number(sys.heapAllocMB || 0);
    const heapSys = Math.max(0.1, Number(sys.heapSysMB || 0));
    const heapPct = Math.min(100, Math.round((heapAlloc / heapSys) * 100));
    const heapBarCls = heapPct >= 88 ? 'danger' : heapPct >= 70 ? 'warn' : 'ok';

    $('viewContainer').innerHTML = `
      <div class="kpi-grid-4">
        <div class="kpi-card">
          <div class="kpi-head">
            <div class="kpi-head-left">
              <span class="kpi-icon-tile">${ICONS.cpu}</span>
              <span class="kpi-label">Go 运行时</span>
            </div>
          </div>
          <div class="kpi-value-row"><span class="kpi-value kpi-value-md mono">${esc(sys.goVersion)}</span></div>
          <div class="kpi-sub mono">${esc(sys.goos)}/${esc(sys.goarch)} · ${esc(sys.numCPU)} 逻辑核心</div>
        </div>

        <div class="kpi-card">
          <div class="kpi-head">
            <div class="kpi-head-left">
              <span class="kpi-icon-tile tone-info">${ICONS.activity}</span>
              <span class="kpi-label">活跃 Goroutines</span>
            </div>
          </div>
          <div class="kpi-value-row">
            <span class="kpi-value">${esc(sys.goroutines)}</span>
            <span class="kpi-unit">协程</span>
          </div>
          <div class="kpi-sub">累计 GC 周期 <span class="mono">${esc(sys.gcCycles)}</span> 次</div>
        </div>

        <div class="kpi-card">
          <div class="kpi-head">
            <div class="kpi-head-left">
              <span class="kpi-icon-tile ${heapBarCls === 'danger' ? 'tone-danger' : heapBarCls === 'warn' ? 'tone-warn' : 'tone-ok'}">${ICONS.memory}</span>
              <span class="kpi-label">堆内存占用</span>
            </div>
            <span class="badge badge-neutral mono">${heapPct}%</span>
          </div>
          <div class="kpi-value-row">
            <span class="kpi-value kpi-value-md">${esc(heapAlloc.toFixed(1))}</span>
            <span class="kpi-unit">MB</span>
          </div>
          <div class="progress"><div class="progress-fill ${heapBarCls}" style="width:${heapPct}%"></div></div>
          <div class="kpi-sub mono">HeapSys ${esc(heapSys.toFixed(1))} MB · Sys ${esc((sys.sysMemMB || 0).toFixed(1))} MB</div>
        </div>

        <div class="kpi-card">
          <div class="kpi-head">
            <div class="kpi-head-left">
              <span class="kpi-icon-tile tone-neutral">${ICONS.clock}</span>
              <span class="kpi-label">服务运行时长</span>
            </div>
          </div>
          <div class="kpi-value-row"><span class="kpi-value kpi-value-md">${esc(fmtDuration(sys.uptimeSec))}</span></div>
          <div class="kpi-sub mono">启动于 ${esc(fmtTime(sys.startedAt, false))}</div>
        </div>
      </div>

      <div class="grid-2">
        <div class="card">
          <div class="card-header">
            <div>
              <h3 class="card-title">服务运行模式与诊断</h3>
              <p class="card-subtitle">当前中继实例的持久化架构、监听入口与会话方式</p>
            </div>
            <button type="button" id="copyDiagBtn" class="btn btn-secondary btn-sm">${ICONS.copy}<span>复制诊断摘要</span></button>
          </div>
          <div class="kv-list">
            <div class="kv-row">
              <span class="kv-row-key">盲信箱存储模式</span>
              <span class="kv-row-val">${sys.syncEnabled ? '<span class="badge badge-ok">持久化磁盘存储</span>' : '<span class="badge badge-neutral">纯内存无状态模式</span>'}</span>
            </div>
            <div class="kv-row">
              <span class="kv-row-key">控制台监听模式</span>
              <span class="kv-row-val"><span class="badge badge-neutral">${esc(listenerLabel(sys.adminListenerMode))}</span></span>
            </div>
            <div class="kv-row">
              <span class="kv-row-key">认证与会话方式</span>
              <span class="kv-row-val"><span class="badge badge-accent">账号密码 · HttpOnly Cookie</span></span>
            </div>
            <div class="kv-row">
              <span class="kv-row-key">对外地址 PublicBaseURL</span>
              <span class="kv-row-val mono" style="font-size:12.5px">
                <span>${esc(sys.publicBaseURL || '自动根据请求推导')}</span>
                ${sys.publicBaseURL ? renderCopyBtn(sys.publicBaseURL, '复制对外地址') : ''}
              </span>
            </div>
            <div class="kv-row">
              <span class="kv-row-key">懒加载磁盘扫描次数</span>
              <span class="kv-row-val mono">${esc(sys.diskScanCount || 0)} 次</span>
            </div>
            <div class="kv-row">
              <span class="kv-row-key">服务端时间</span>
              <span class="kv-row-val mono">${esc(fmtTime(sys.serverTimeMs))}</span>
            </div>
          </div>
        </div>

        <div class="card">
          <div class="card-header">
            <div>
              <h3 class="card-title">安全限流与配额参数</h3>
              <p class="card-subtitle">内置防滥用阈值与盲信箱存储保护边界</p>
            </div>
          </div>

          <div class="kv-section-title">并发与防暴破限流</div>
          <div class="kv-list">
            <div class="kv-row">
              <span class="kv-row-key">单主机最大并发隧道流</span>
              <span class="kv-row-val mono">${esc(lim.maxConcurrentStreamsPerHost)} streams</span>
            </div>
            <div class="kv-row">
              <span class="kv-row-key">控制台登录防暴破（每 IP / 分钟）</span>
              <span class="kv-row-val mono">${esc(lim.adminAuthFailLimitPerMin)} 次失败</span>
            </div>
            <div class="kv-row">
              <span class="kv-row-key">空间初始化限流（每 IP / 分钟）</span>
              <span class="kv-row-val mono">${esc(lim.syncInitRateLimitPerMin)} 次</span>
            </div>
            <div class="kv-row">
              <span class="kv-row-key">配对 / 路由查询限流（每 IP / 分钟）</span>
              <span class="kv-row-val mono">${esc(lim.pairRateLimitPerMin)} / ${esc(lim.routesRateLimitPerMin)} 次</span>
            </div>
          </div>

          <div class="kv-section-title">存储与请求体配额</div>
          <div class="kv-list">
            <div class="kv-row">
              <span class="kv-row-key">默认同步空间配额</span>
              <span class="kv-row-val mono">${esc(fmtBytes(lim.defaultSyncQuotaBytes))}</span>
            </div>
            <div class="kv-row">
              <span class="kv-row-key">单同步对象体积上限</span>
              <span class="kv-row-val mono">${esc(fmtBytes(lim.maxSyncObjectBytes))}</span>
            </div>
            <div class="kv-row">
              <span class="kv-row-key">隧道 HTTP / 管理台 JSON 上限</span>
              <span class="kv-row-val mono">${esc(fmtBytes(lim.maxHTTPBodyBytes))} / ${esc(fmtBytes(lim.maxAdminJSONBodyBytes))}</span>
            </div>
          </div>

          <div class="kv-section-title">租约与防重放窗口</div>
          <div class="kv-list">
            <div class="kv-row">
              <span class="kv-row-key">租约豁免上限（数量 / 总大小 / TTL）</span>
              <span class="kv-row-val mono">${esc(lim.maxActiveLeasesPerSpace)} 个 · ${esc(fmtBytes(lim.maxExemptLeaseTotalBytes))} · ${esc(lim.maxLeaseTTLSec)}s</span>
            </div>
            <div class="kv-row">
              <span class="kv-row-key">防重放时钟偏差窗口</span>
              <span class="kv-row-val mono">±${esc(Math.round((lim.maxClockSkewMs || 0) / 1000))} 秒</span>
            </div>
          </div>
        </div>
      </div>
    `;

    $('copyDiagBtn').addEventListener('click', () => {
      copyText(buildSystemDiagnosticSummary(sys), '系统诊断摘要已复制');
    });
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
      onOpen: (bodyEl, _footerEl, signal) => {
        const logoutBtn = $('cpLogoutBtn');
        if (logoutBtn) logoutBtn.addEventListener('click', doLogout);

        const cpBtn = $('cpSubmitBtn');
        bindModalEnterSubmit(bodyEl, cpBtn, signal);
        cpBtn.addEventListener('click', async () => {
          if (cpBtn.disabled) return;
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
          cpBtn.disabled = true;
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
          } finally {
            cpBtn.disabled = false;
          }
        });
      }
    });
  }

  function syncClearBtn(inputEl) {
    if (!inputEl || !inputEl.id) return;
    const btn = document.querySelector(`[data-clear-input="${CSS.escape(inputEl.id)}"]`);
    if (btn) btn.classList.toggle('hidden', !inputEl.value);
  }

  async function doLogout() {
    stopAutoRefresh();
    try { await api('auth/logout', { method: 'POST' }); } catch (_) {}
    resetSessionState();
    showLogin();
  }

  // ==================== Global Event Wiring ====================
  function bindEvents() {
    // Login form
    $('loginForm').addEventListener('submit', async (e) => {
      e.preventDefault();
      const btn = $('loginSubmitBtn');
      if (btn.disabled) return;
      const username = $('loginUsername').value.trim();
      const password = $('loginPassword').value;
      const errEl = $('loginError');
      errEl.classList.add('hidden');
      btn.disabled = true;
      btn.textContent = '正在验证身份...';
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
        btn.textContent = '登录管理后台';
      }
    });

    $('toggleLoginPw').addEventListener('click', () => {
      const inp = $('loginPassword');
      const show = inp.type === 'password';
      inp.type = show ? 'text' : 'password';
      const btn = $('toggleLoginPw');
      btn.innerHTML = show ? ICONS.eyeOff : ICONS.eye;
      btn.title = show ? '隐藏密码' : '显示密码';
      btn.setAttribute('aria-label', btn.title);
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
    $('refreshBtn').addEventListener('click', () => {
      loadActiveSection();
      if (state.activeSection !== 'overview') refreshBadgeCounts();
    });
    $('themeToggleBtn').addEventListener('click', toggleTheme);
    $('loginThemeToggleBtn').addEventListener('click', toggleTheme);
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
      const dEdit = e.target.closest('[data-drawer-space-edit]');
      if (dEdit) {
        e.stopPropagation();
        const sid = dEdit.getAttribute('data-drawer-space-edit');
        const fallback = state.activeDrawerSpace && state.activeDrawerSpace.spaceId === sid ? state.activeDrawerSpace : null;
        openEditSpaceModal(sid, fallback);
        return;
      }
      const dFreeze = e.target.closest('[data-drawer-space-freeze]');
      if (dFreeze) {
        e.stopPropagation();
        openFreezeSpaceModal(dFreeze.getAttribute('data-drawer-space-freeze'), dFreeze.getAttribute('data-frozen') === '1');
        return;
      }
      const dDel = e.target.closest('[data-drawer-space-delete]');
      if (dDel) {
        e.stopPropagation();
        openDeleteSpaceModal(dDel.getAttribute('data-drawer-space-delete'));
        return;
      }
      const copyBtn = e.target.closest('[data-copy]');
      if (copyBtn) {
        e.stopPropagation();
        copyText(copyBtn.getAttribute('data-copy'));
      }
    });
    $('modalCloseBtn').addEventListener('click', () => closeModal(false));
    $('modalOverlay').addEventListener('click', (e) => {
      if (e.target === $('modalOverlay')) closeModal(false);
      if (e.target.closest('[data-modal-cancel]')) closeModal(false);
      const copyBtn = e.target.closest('[data-copy]');
      if (copyBtn) {
        e.stopPropagation();
        copyText(copyBtn.getAttribute('data-copy'));
      }
    });
    document.addEventListener('keydown', (e) => {
      if (e.isComposing || e.keyCode === 229) return;
      if (e.key === 'Escape') {
        const userDd = $('userDropdown');
        if (userDd && !userDd.classList.contains('hidden')) {
          userDd.classList.add('hidden');
          $('userMenuBtn')?.setAttribute('aria-expanded', 'false');
          $('userMenuBtn')?.focus();
          return;
        }
        if (!$('modalOverlay').classList.contains('hidden')) closeModal(false);
        else if (!$('drawerOverlay').classList.contains('hidden')) closeDrawer();
      }
    });

    // Delegated clicks inside main view container
    $('viewContainer').addEventListener('click', async (e) => {
      const clearBtn = e.target.closest('[data-clear-input]');
      if (clearBtn) {
        const targetId = clearBtn.getAttribute('data-clear-input');
        const inp = $(targetId);
        if (inp) {
          inp.value = '';
          inp.focus();
          inp.dispatchEvent(new Event('input', { bubbles: true }));
          if (targetId === 'auditSearchInput') {
            clearAuditSearchDebounce();
            state.auditQuery = '';
            state.auditLimit = AUDIT_PAGE_STEP;
            loadActiveSection({ silent: true, tableOnly: true });
          }
          if (targetId === 'eventSearchInput') {
            clearEventSearchDebounce();
            state.eventQuery = '';
            state.eventLimit = EVENT_PAGE_STEP;
            loadActiveSection({ silent: true, tableOnly: true });
          }
        }
        return;
      }

      const loadMoreBtn = e.target.closest('[data-load-more]');
      if (loadMoreBtn && !loadMoreBtn.disabled) {
        const kind = loadMoreBtn.getAttribute('data-load-more');
        loadMoreBtn.disabled = true;
        loadMoreBtn.textContent = '加载中...';
        if (kind === 'audit') {
          state.auditLimit = Math.min(AUDIT_MAX_LIMIT, (state.auditLimit || AUDIT_PAGE_STEP) + AUDIT_PAGE_STEP);
        } else if (kind === 'events') {
          state.eventLimit = Math.min(EVENT_MAX_LIMIT, (state.eventLimit || EVENT_PAGE_STEP) + EVENT_PAGE_STEP);
        }
        loadActiveSection({ silent: true, tableOnly: true });
        return;
      }

      const copyBtn = e.target.closest('[data-copy]');
      if (copyBtn) {
        e.stopPropagation();
        copyText(copyBtn.getAttribute('data-copy'));
        return;
      }

      const gotoEvents = e.target.closest('[data-goto-events]');
      if (gotoEvents) {
        e.stopPropagation();
        const opts = { subTab: 'events' };
        if (gotoEvents.hasAttribute('data-event-severity')) {
          opts.eventSeverity = gotoEvents.getAttribute('data-event-severity') || '';
        }
        if (gotoEvents.hasAttribute('data-event-query')) {
          opts.eventQuery = gotoEvents.getAttribute('data-event-query') || '';
        }
        switchSection('audit', opts);
        return;
      }

      const gotoBtn = e.target.closest('[data-goto]');
      if (gotoBtn && !e.target.closest('[data-stop="1"]')) {
        switchSection(gotoBtn.getAttribute('data-goto'));
        return;
      }

      const ovAuditIdx = e.target.closest('[data-inspect-overview-audit]');
      if (ovAuditIdx) {
        const idx = parseInt(ovAuditIdx.getAttribute('data-inspect-overview-audit'), 10);
        const list = (state.overview && state.overview.recentAudit) || [];
        if (list[idx]) openAuditInspectModal(list[idx]);
        return;
      }

      const auditIdx = e.target.closest('[data-inspect-audit]');
      if (auditIdx) {
        const idx = parseInt(auditIdx.getAttribute('data-inspect-audit'), 10);
        const list = getFilteredAuditEntries();
        if (list[idx]) openAuditInspectModal(list[idx]);
        return;
      }

      const evIdx = e.target.closest('[data-inspect-event]');
      if (evIdx) {
        const idx = parseInt(evIdx.getAttribute('data-inspect-event'), 10);
        if (state.runtimeEvents[idx]) openEventInspectModal(state.runtimeEvents[idx]);
        return;
      }

      const presetBtn = e.target.closest('[data-quota-preset]');
      if (presetBtn) {
        const val = presetBtn.getAttribute('data-quota-preset');
        state.inviteQuotaPreset = val;
        const inp = $('invQuotaMB');
        if (inp) {
          if (val === 'custom') {
            if (!inp.value || inp.value === '0') inp.value = '512';
            inp.focus();
            inp.select();
          } else {
            inp.value = val;
          }
        }
        document.querySelectorAll('[data-quota-preset]').forEach((el) => {
          el.classList.toggle('active', el.getAttribute('data-quota-preset') === val);
        });
        return;
      }

      const chip = e.target.closest('[data-chip-kind]');
      if (chip) {
        const kind = chip.getAttribute('data-chip-kind');
        const val = chip.getAttribute('data-chip-val');
        state[kind] = val;
        if (kind === 'spaceFilter') renderSpaces();
        if (kind === 'hostRouteFilter') renderHosts();
        if (kind === 'inviteFilter') renderInvites();
        if (kind === 'userFilter') renderRBACSection();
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
        confirmRegModeChange(regCard.getAttribute('data-reg-mode'));
        return;
      }

      const invRevoke = e.target.closest('[data-invite-revoke]');
      if (invRevoke) { openRevokeInviteModal(invRevoke.getAttribute('data-invite-revoke')); return; }

      const auditTab = e.target.closest('[data-audit-tab]');
      if (auditTab) {
        state.auditSubTab = auditTab.getAttribute('data-audit-tab');
        renderAuditSection();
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
      if (uToggle && !uToggle.disabled) {
        const id = uToggle.getAttribute('data-user-toggle');
        const nextEnabled = uToggle.getAttribute('data-enabled') !== '1';
        uToggle.disabled = true;
        try {
          await api('users/' + encodeURIComponent(id), { method: 'PATCH', body: { enabled: nextEnabled } });
          toast(nextEnabled ? '账号已启用' : '账号已禁用并注销其活跃会话', 'ok');
          loadActiveSection({ silent: true, forceRender: true });
        } catch (err) {
          toast('操作失败：' + err.message, 'danger');
        } finally {
          uToggle.disabled = false;
        }
        return;
      }

      const uReset = e.target.closest('[data-user-reset]');
      if (uReset) { openResetPasswordModal(uReset.getAttribute('data-user-reset')); return; }

      const uDel = e.target.closest('[data-user-delete]');
      if (uDel && !uDel.disabled) { openDeleteUserModal(uDel.getAttribute('data-user-delete')); return; }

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
    updateThemeButtons();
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
