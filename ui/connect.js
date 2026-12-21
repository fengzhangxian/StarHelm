// StarHelm Desktop Settings Module: Mobile Connect (StarHelm Connect)
// Cleanly decoupled from core app.js — renders Settings -> 移动连接 tab with QR pairing,
// live LAN/Tailscale/Relay status pills, 6-digit confirmation gate, and device revocation.
(() => {
  'use strict';

  const C = () => window.StarHelmCore;
  const esc = s => (C()?.esc ? C().esc(s) : String(s ?? '').replace(/[&<>"']/g, m => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[m])));

  const S = {
    status: null,
    pairing: null,
    loadingPair: false,
    sendingTestNotify: false,
    countdownTimer: null,
    statusReqSeq: 0,
    eventDebounceTimer: null,
    approvingIds: new Set(),
    revokingIds: new Set(),
  };

  const DEFAULT_CONNECT = {
    enabled: false,
    hostName: '',
    relayUrl: 'https://www.fengzx.net/starhelm-relay',
    preferredPort: 19876,
    allowLan: true,
    allowTailscale: true,
    allowRelay: true,
    requireConfirmCode: false,
    privacyPushMode: false,
    webhookPushUrl: '',
    fcmServiceAccountPath: '',
  };

  function getConnectView(cfg) {
    const raw = (cfg && cfg.connect && typeof cfg.connect === 'object') ? cfg.connect : {};
    return {
      ...DEFAULT_CONNECT,
      ...raw,
      relayUrl: String(raw.relayUrl || DEFAULT_CONNECT.relayUrl).trim().replace(/\/+$/, ''),
      preferredPort: Number(raw.preferredPort) || DEFAULT_CONNECT.preferredPort,
    };
  }

  function ensureDraftConnect(cfg) {
    if (!cfg.connect || typeof cfg.connect !== 'object') {
      cfg.connect = { ...DEFAULT_CONNECT };
    }
    return cfg.connect;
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

  function fmtRemaining(iso) {
    if (!iso) return '';
    const rem = Math.max(0, Math.floor((Date.parse(iso) - Date.now()) / 1000));
    if (rem <= 0) return '已过期';
    const m = Math.floor(rem / 60);
    const s = rem % 60;
    return `${m}:${String(s).padStart(2, '0')}`;
  }

  async function refreshStatus(opts = {}) {
    const seq = ++S.statusReqSeq;
    const silent = typeof opts === 'boolean' ? opts : Boolean(opts?.silent);
    try {
      const res = await C()?.callBackend?.('getConnectStatus', {});
      if (seq !== S.statusReqSeq) return false;
      if (res?.status) S.status = res.status;
      return true;
    } catch (err) {
      if (seq === S.statusReqSeq && !silent) {
        C()?.toast?.('刷新移动连接状态失败：' + (err?.message || err), 'warn');
      }
      return false;
    }
  }

  async function startPairing() {
    const core = C();
    if (!core?.callBackend || S.loadingPair) return;
    S.loadingPair = true;
    window.dispatchEvent(new CustomEvent('starhelm:rerender-settings'));
    try {
      const res = await core.callBackend('startConnectPairing', {});
      S.pairing = res?.pairing || null;
      if (res?.status) {
        S.statusReqSeq++;
        S.status = res.status;
      }
      startCountdown();
    } catch (err) {
      core.toast?.('生成配对二维码失败：' + (err?.message || err), 'warn');
    } finally {
      S.loadingPair = false;
      window.dispatchEvent(new CustomEvent('starhelm:rerender-settings'));
    }
  }

  function startCountdown() {
    if (S.countdownTimer) {
      clearInterval(S.countdownTimer);
      S.countdownTimer = null;
    }
    if (!S.pairing?.expiresAt) return;
    S.countdownTimer = setInterval(() => {
      const el = document.getElementById('connPairCountdown');
      if (!el || !S.pairing?.expiresAt) {
        clearInterval(S.countdownTimer);
        S.countdownTimer = null;
        return;
      }
      const txt = fmtRemaining(S.pairing.expiresAt);
      if (txt === '已过期') {
        el.textContent = '二维码已过期，请刷新';
        clearInterval(S.countdownTimer);
        S.countdownTimer = null;
        return;
      }
      if (document.hidden || document.documentElement.dataset.winHidden === 'true') return;
      el.textContent = `有效期 ${txt}`;
    }, 1000);
  }

  function renderSettingsTab(cfg, snap) {
    const cc = getConnectView(cfg);
    const st = S.status || snap?.connectStatus || { enabled: false, pairedDevices: [] };
    const isEnabled = Boolean(cc.enabled);
    const isLiveEnabled = Boolean(st.enabled);
    const devices = Array.isArray(st.pairedDevices) ? st.pairedDevices : [];
    const pending = st.pendingApproval || null;
    const pairingValid = S.pairing && S.pairing.expiresAt && Date.parse(S.pairing.expiresAt) > Date.now();
    if (isLiveEnabled && pairingValid) {
      setTimeout(() => startCountdown(), 0);
    }

    const routePill = (label, ok, detail) => `
      <span class="conn-route-pill ${ok ? 'is-ok' : 'is-muted'}" title="${esc(detail || label)}">
        <i class="s-dot ${ok ? 'ok' : 'muted'}"></i>
        <span>${esc(label)}</span>
        ${detail ? `<code>${esc(detail)}</code>` : ''}
      </span>`;

    return `
      <div class="s-pane-hd">
        <div>
          <h4>移动连接（StarHelm Connect）</h4>
        </div>
        <span class="s-nav-badge ${isLiveEnabled ? 'is-ok' : ''}">
          <i class="s-dot ${isLiveEnabled ? 'ok' : 'muted'}"></i>
          ${isLiveEnabled ? (st.onlineDevices > 0 ? `${st.onlineDevices} 台在线` : '已就绪') : '未开启'}
        </span>
      </div>

      <div class="s-card">
        <div class="conn-master-row">
          <div class="conn-master-l">
            <input type="checkbox" id="setConnEnabled"${isEnabled ? ' checked' : ''} style="display:none" />
            <button type="button" class="sw ${isEnabled ? 'on' : ''}" id="btnConnToggleEnabled" data-conn-toggle-enabled="1" role="switch" aria-checked="${isEnabled ? 'true' : 'false'}" aria-label="开启 StarHelm 移动连接"></button>
            <div class="conn-master-txt">
              <strong>开启 StarHelm 移动连接</strong>
              <span>关闭时零监听端口</span>
            </div>
          </div>
          ${st.hostId ? `<span class="cr-mono-chip" title="本机自证身份 ID">ID: ${esc(st.hostId)}</span>` : ''}
        </div>

        ${isLiveEnabled ? `
          <div class="conn-routes-row">
            ${routePill('局域网', st.lanReachable, st.lanUrl || '未检测到')}
            ${routePill('Tailscale', st.tailscaleReachable, st.tailscaleUrl || '未检测到')}
            ${routePill('托管中继', st.relayConnected, st.relayConnected ? '已连通' : (st.relayError || '连接中'))}
          </div>` : ''}
      </div>

      ${pending ? `
        <div class="s-card conn-confirm-card" style="margin-top:12px">
          <div class="conn-confirm-hd">
            <div>
              <strong>新手机请求配对：${esc(pending.deviceName)}</strong>
              <span class="cr-mono-chip" style="margin-left:6px">${esc(pending.platform)}</span>
            </div>
            <div class="conn-code6">${esc(pending.confirmCode6)}</div>
          </div>
          <div class="conn-confirm-acts">
            <button type="button" class="btn primary" data-conn-approve="${esc(pending.id)}" data-conn-ok="1"${S.approvingIds.has(pending.id) ? ' disabled' : ''}>确认码一致，允许配对</button>
            <button type="button" class="btn" data-conn-approve="${esc(pending.id)}" data-conn-ok="0"${S.approvingIds.has(pending.id) ? ' disabled' : ''}>拒绝</button>
          </div>
        </div>` : ''}

      <div class="s-card" style="margin-top:12px">
        <div class="conn-sec-hd">
          <span class="cr-section-lbl">手机扫码配对</span>
          <button type="button" class="btn primary" data-conn-gen-qr="1"${(!isLiveEnabled || S.loadingPair) ? ' disabled' : ''}>
            ${S.loadingPair ? '生成中…' : (pairingValid ? '刷新二维码' : '生成配对二维码')}
          </button>
        </div>
        ${!isLiveEnabled ? `
          <div class="conn-hint-muted">开启移动连接并保存后可生成二维码</div>
        ` : (pairingValid ? `
          <div class="conn-qr-stage">
            <div class="conn-qr-frame">
              <img src="${esc(S.pairing.qrDataUrl)}" alt="StarHelm 配对二维码" width="280" height="280" class="conn-qr-img" />
            </div>
            <div class="conn-qr-meta">
              <div class="conn-qr-status" id="connPairCountdown">有效期 ${esc(fmtRemaining(S.pairing.expiresAt))}</div>
              <div class="conn-qr-note">仅一次有效</div>
              <div class="conn-qr-btns">
                <button type="button" class="btn" data-conn-copy-uri="1">复制配对链接</button>
              </div>
            </div>
          </div>
        ` : '')}
      </div>

      <div class="s-card" style="margin-top:12px">
        <div class="conn-sec-hd">
          <span class="cr-section-lbl">已授权设备 (${devices.length}/5)</span>
          <button type="button" class="btn" data-conn-test-notify="1"${(!isLiveEnabled || !devices.length || S.sendingTestNotify) ? ' disabled' : ''}>
            ${S.sendingTestNotify ? '发送中…' : '发送测试通知'}
          </button>
        </div>
        ${devices.length ? `
          <div class="conn-dev-list">
            ${devices.map(d => `
              <div class="conn-dev-item">
                <span class="s-dot ${d.online ? 'ok' : 'muted'}"></span>
                <div class="conn-dev-info">
                  <div class="conn-dev-name">
                    <strong>${esc(d.name || 'StarHelm 手机')}</strong>
                    <span class="cr-mono-chip">${esc(d.platform || 'mobile')}</span>
                    ${d.online ? '<span class="cr-pill is-ok">在线</span>' : ''}
                    ${d.pushToken ? `<span class="cr-mono-chip" title="已注册离线推送通道">${esc(String(d.pushChannel || 'push').toUpperCase())}</span>` : ''}
                  </div>
                  <div class="conn-dev-sub">
                    <span>指纹 ${esc(String(d.fingerprint || '').slice(0, 12))}</span>
                    ${d.lastSeenAt ? `<span>最近活跃 ${esc(relTime(d.lastSeenAt))}</span>` : ''}
                  </div>
                </div>
                <button type="button" class="btn" data-conn-revoke="${esc(d.id)}"${S.revokingIds.has(d.id) ? ' disabled' : ''}>吊销</button>
              </div>`).join('')}
          </div>` : `<div class="conn-hint-muted">暂无已配对手机</div>`}
      </div>

      <div class="s-card" style="margin-top:12px">
        <div class="conn-sec-hd">
          <span class="cr-section-lbl">网络与安全选项</span>
        </div>
        <div class="s-grid-2">
          <div class="s-field">
            <label><span>本机显示名称</span></label>
            <input type="text" class="native-input" id="setConnHostName" value="${esc(cc.hostName || '')}" placeholder="${esc(st.hostName ? `默认：${st.hostName}` : '例：公司台式机 / MacBook Pro')}" />
          </div>
          <div class="s-field">
            <label><span>首选局域网端口</span></label>
            <input type="number" class="native-input" id="setConnPort" min="1024" max="65535" value="${Number(cc.preferredPort || 19876)}" />
          </div>
        </div>
        <div class="s-grid-2">
          <div class="s-field">
            <label><span>托管中继地址</span></label>
            <input type="text" class="native-input" id="setConnRelayUrl" value="${esc(cc.relayUrl || 'https://www.fengzx.net/starhelm-relay')}" placeholder="https://www.fengzx.net/starhelm-relay" />
          </div>
          <div class="s-field">
            <label><span>兜底推送 Webhook</span></label>
            <input type="text" class="native-input" id="setConnWebhook" value="${esc(cc.webhookPushUrl || '')}" placeholder="留空则仅走 APNs / FCM" />
          </div>
        </div>
        <div class="s-field" style="margin-top:8px">
          <label><span>FCM 服务账号 JSON 路径</span></label>
          <input type="text" class="native-input" id="setConnFcmSa" value="${esc(cc.fcmServiceAccountPath || '')}" placeholder="留空自动读取 StarHelm/fcm-service-account.json" />
        </div>
        <div class="conn-checks-grid">
          <label class="cr-sw-row"><input type="checkbox" id="setConnAllowLan"${cc.allowLan !== false ? ' checked' : ''} /><span>允许局域网直连</span></label>
          <label class="cr-sw-row"><input type="checkbox" id="setConnAllowTs"${cc.allowTailscale !== false ? ' checked' : ''} /><span>允许 Tailscale 直连</span></label>
          <label class="cr-sw-row"><input type="checkbox" id="setConnAllowRelay"${cc.allowRelay !== false ? ' checked' : ''} /><span>启用托管中继兜底</span></label>
          <label class="cr-sw-row"><input type="checkbox" id="setConnConfirm6"${cc.requireConfirmCode ? ' checked' : ''} /><span>新设备配对需 6 位确认码</span></label>
          <label class="cr-sw-row"><input type="checkbox" id="setConnPrivacyPush"${cc.privacyPushMode === true ? ' checked' : ''} /><span>推送隐藏任务详情</span></label>
        </div>
      </div>`;
  }

  function captureSettingsTab(cfg) {
    if (!document.getElementById('setConnEnabled')) return;
    const cc = ensureDraftConnect(cfg);
    const val = id => document.getElementById(id)?.value;
    const chk = id => document.getElementById(id)?.checked;

    cc.enabled = Boolean(chk('setConnEnabled'));
    if (document.getElementById('setConnHostName')) cc.hostName = String(val('setConnHostName') || '').trim();
    if (document.getElementById('setConnPort')) cc.preferredPort = Math.max(1024, Math.min(65535, Number(val('setConnPort')) || 19876));
    if (document.getElementById('setConnRelayUrl')) cc.relayUrl = String(val('setConnRelayUrl') || '').trim().replace(/\/+$/, '');
    if (document.getElementById('setConnWebhook')) cc.webhookPushUrl = String(val('setConnWebhook') || '').trim();
    if (document.getElementById('setConnFcmSa')) cc.fcmServiceAccountPath = String(val('setConnFcmSa') || '').trim();
    if (document.getElementById('setConnAllowLan')) cc.allowLan = Boolean(chk('setConnAllowLan'));
    if (document.getElementById('setConnAllowTs')) cc.allowTailscale = Boolean(chk('setConnAllowTs'));
    if (document.getElementById('setConnAllowRelay')) cc.allowRelay = Boolean(chk('setConnAllowRelay'));
    if (document.getElementById('setConnConfirm6')) cc.requireConfirmCode = Boolean(chk('setConnConfirm6'));
    if (document.getElementById('setConnPrivacyPush')) cc.privacyPushMode = Boolean(chk('setConnPrivacyPush'));
  }

  function bindEvents() {
    document.addEventListener('click', async e => {
      const t = e.target;
      if (!t || !t.closest) return;

      if (t.closest('[data-conn-toggle-enabled]')) {
        const chk = document.getElementById('setConnEnabled');
        const btn = document.getElementById('btnConnToggleEnabled');
        if (chk) {
          chk.checked = !chk.checked;
          if (btn) {
            btn.classList.toggle('on', chk.checked);
            btn.setAttribute('aria-checked', chk.checked ? 'true' : 'false');
          }
          chk.dispatchEvent(new Event('change', { bubbles: true }));
        }
        return;
      }
      if (t.closest('[data-conn-gen-qr]')) {
        await startPairing();
        return;
      }
      if (t.closest('[data-conn-test-notify]')) {
        if (S.sendingTestNotify) return;
        S.sendingTestNotify = true;
        window.dispatchEvent(new CustomEvent('starhelm:rerender-settings'));
        try {
          const res = await C()?.callBackend?.('testConnectNotification', {});
          C()?.toast?.(res?.message || (res?.ok ? '已发送测试通知' : '当前无可达推送通道'), res?.ok ? '' : 'warn');
        } catch (err) {
          C()?.toast?.('发送测试通知失败：' + (err?.message || err), 'warn');
        } finally {
          S.sendingTestNotify = false;
          window.dispatchEvent(new CustomEvent('starhelm:rerender-settings'));
        }
        return;
      }
      if (t.closest('[data-conn-copy-uri]') && S.pairing?.pairUri) {
        C()?.copyTextSafe?.(S.pairing.pairUri);
        C()?.toast?.('已复制一次性配对链接');
        return;
      }
      const approveBtn = t.closest('[data-conn-approve]');
      if (approveBtn) {
        const id = approveBtn.dataset.connApprove;
        if (!id || S.approvingIds.has(id)) return;
        const ok = approveBtn.dataset.connOk === '1';
        const setApproveBtnsDisabled = disabled => {
          let matched = false;
          document.querySelectorAll('[data-conn-approve]').forEach(btn => {
            if (btn.dataset.connApprove === id) {
              btn.disabled = disabled;
              matched = true;
            }
          });
          if (!matched) approveBtn.disabled = disabled;
        };
        S.approvingIds.add(id);
        setApproveBtnsDisabled(true);
        let shouldRerender = false;
        try {
          const res = await C()?.callBackend?.('approveConnectPair', { approvalId: id, approve: ok });
          if (res?.status) {
            S.statusReqSeq++;
            S.status = res.status;
          }
          C()?.toast?.(ok ? '已允许该手机配对' : '已拒绝配对请求');
          shouldRerender = true;
        } catch (err) {
          C()?.toast?.('操作失败：' + (err?.message || err), 'warn');
        } finally {
          S.approvingIds.delete(id);
          setApproveBtnsDisabled(false);
          if (shouldRerender) {
            window.dispatchEvent(new CustomEvent('starhelm:rerender-settings'));
          }
        }
        return;
      }
      const revBtn = t.closest('[data-conn-revoke]');
      if (revBtn) {
        const id = revBtn.dataset.connRevoke;
        if (!id || S.revokingIds.has(id)) return;
        S.revokingIds.add(id);
        revBtn.disabled = true;
        let shouldRerender = false;
        try {
          const res = await C()?.callBackend?.('revokeConnectDevice', { deviceId: id });
          if (res?.status) {
            S.statusReqSeq++;
            S.status = res.status;
          }
          C()?.toast?.('已吊销设备授权并断开连接');
          shouldRerender = true;
        } catch (err) {
          C()?.toast?.('吊销失败：' + (err?.message || err), 'warn');
        } finally {
          S.revokingIds.delete(id);
          if (revBtn.isConnected) revBtn.disabled = false;
          else if (!shouldRerender) {
            document.querySelectorAll('[data-conn-revoke]').forEach(btn => {
              if (btn.dataset.connRevoke === id) btn.disabled = false;
            });
          }
          if (shouldRerender) {
            window.dispatchEvent(new CustomEvent('starhelm:rerender-settings'));
          }
        }
      }
    });
  }

  function isEditingInSettingsPane() {
    const ae = document.activeElement;
    if (!ae || !(ae instanceof HTMLElement)) return false;
    if (!ae.closest('#settingsPane')) return false;
    const tag = ae.tagName;
    return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || ae.isContentEditable;
  }

  let initialized = false;
  window.StarHelmConnect = {
    init() {
      if (initialized) return;
      initialized = true;
      bindEvents();
    },
    onBackendEvent() {
      clearTimeout(S.eventDebounceTimer);
      S.eventDebounceTimer = setTimeout(() => {
        S.eventDebounceTimer = null;
        refreshStatus({ silent: true }).then(updated => {
          if (!updated) return;
          if (document.getElementById('settingsModal')?.classList.contains('open') && C()?.ui?.settingsTab === 'connect') {
            if (isEditingInSettingsPane()) return;
            window.dispatchEvent(new CustomEvent('starhelm:rerender-settings'));
          }
        });
      }, 120);
    },
    renderSettingsTab,
    captureSettingsTab,
    refreshStatus,
  };
  if (window.StarHelmCore) {
    window.StarHelmConnect.init();
  }
})();
