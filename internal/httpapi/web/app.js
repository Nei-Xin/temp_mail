(function () {
  'use strict';

  const STORAGE_KEYS = {
    theme: 'tm_theme',
    local: 'tm_current_local',
    history: 'tm_history',
    readIds: 'tm_read_ids',
    notify: 'tm_notify',
    draft: 'tm_compose_draft',
  };

  const state = {
    domain: 'tmp.local',
    ttlSeconds: 1800,
    currentLocal: '',
    currentAddress: '',
    messages: [],
    selectedId: '',
    selectedDetail: null,
    activeView: 'html',
    htmlDarkMode: false,
    htmlModeOverridden: false,
    allowExternalImages: false,
    rawLoadedForId: '',
    filterQuery: '',
    recipients: [],
    composeFormat: 'text',
    replyContext: { inReplyTo: '', references: '' },
    eventSource: null,
    sseLive: false,
    pollTimer: null,
    pollFailures: 0,
    loadingMessages: false,
    toastTimer: null,
    notifyEnabled: false,
    readIds: new Set(),
    newArrivalIds: new Set(),
  };

  const $ = (id) => document.getElementById(id);

  async function requestJSON(url, options = {}) {
    const response = await fetch(url, options);
    let payload = null;
    try {
      payload = await response.json();
    } catch (_) {
      payload = null;
    }
    if (!response.ok) {
      throw new Error(payload && payload.error ? payload.error : '请求失败（HTTP ' + response.status + '）');
    }
    return payload;
  }

  function showToast(message, type = 'default') {
    const el = $('toast');
    if (!el) return;
    if (state.toastTimer) {
      clearTimeout(state.toastTimer);
      state.toastTimer = null;
    }
    el.textContent = message;
    el.className = 'toast show' + (type === 'error' ? ' is-error' : type === 'success' ? ' is-success' : '');
    state.toastTimer = setTimeout(() => {
      el.classList.remove('show');
      state.toastTimer = null;
    }, 2400);
  }

  async function copyText(value) {
    try {
      await navigator.clipboard.writeText(value);
      return;
    } catch (_) {
      const area = document.createElement('textarea');
      area.value = value;
      area.setAttribute('readonly', '');
      area.style.position = 'fixed';
      area.style.opacity = '0';
      document.body.appendChild(area);
      area.select();
      const ok = document.execCommand('copy');
      area.remove();
      if (!ok) throw new Error('copy failed');
    }
  }

  function formatTTL(seconds) {
    if (seconds < 60) return seconds + ' 秒';
    if (seconds % 3600 === 0) return (seconds / 3600) + ' 小时';
    return Math.ceil(seconds / 60) + ' 分钟';
  }

  function formatRemaining(expiresAt) {
    const sec = Math.max(0, Math.ceil((new Date(expiresAt) - new Date()) / 1000));
    if (sec === 0) return '即将销毁';
    if (sec < 60) return sec + 's';
    const min = Math.floor(sec / 60);
    const rem = sec % 60;
    if (min < 60) return rem > 0 ? min + 'm ' + String(rem).padStart(2, '0') + 's' : min + 'm';
    return Math.ceil(min / 60) + 'h';
  }

  function remainingRatio(createdAt, expiresAt) {
    const start = new Date(createdAt).getTime();
    const end = new Date(expiresAt).getTime();
    const now = Date.now();
    if (!Number.isFinite(start) || !Number.isFinite(end) || end <= start) return 0;
    return Math.max(0, Math.min(100, ((end - now) / (end - start)) * 100));
  }

  function formatClockTime(iso) {
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return '';
    return d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
  }

  function senderDisplayName(from) {
    if (!from) return '未知发件人';
    const match = from.match(/^"?([^"<]+)"?\s*<[^>]+>$/);
    if (match && match[1].trim()) return match[1].trim();
    return from.replace(/[<>]/g, '').trim();
  }

  function senderInitial(name) {
    const ch = Array.from(name.trim())[0];
    return ch ? ch.toUpperCase() : '?';
  }

  function avatarClass(seed) {
    let hash = 0;
    for (let i = 0; i < seed.length; i++) {
      hash = (hash * 31 + seed.charCodeAt(i)) >>> 0;
    }
    return 'avatar-' + (hash % 8);
  }

  function extractEmailAddress(fromHeader) {
    const angle = fromHeader.match(/<([^>]+)>/);
    if (angle && angle[1]) return angle[1].trim();
    const plain = fromHeader.match(/[a-zA-Z0-9.!#$%&'*+/=?^_`{|}~-]+@[a-zA-Z0-9.-]+/);
    return plain ? plain[0] : '';
  }

  // Theme management
  function isDarkTheme() {
    return document.documentElement.dataset.theme === 'dark';
  }

  function syncThemeIcons() {
    const isDark = isDarkTheme();
    $('theme-icon-sun').hidden = !isDark;
    $('theme-icon-moon').hidden = isDark;
  }

  function toggleTheme() {
    const next = isDarkTheme() ? 'light' : 'dark';
    document.documentElement.dataset.theme = next;
    try { localStorage.setItem(STORAGE_KEYS.theme, next); } catch (_) {}
    syncThemeIcons();
    state.htmlModeOverridden = false;
    state.htmlDarkMode = next === 'dark';
    if (state.selectedDetail && state.selectedDetail.html) {
      applyIframeContent();
    }
  }

  // Read IDs & History persistence
  function loadPersistedSets() {
    try {
      const ids = JSON.parse(localStorage.getItem(STORAGE_KEYS.readIds) || '[]');
      if (Array.isArray(ids)) state.readIds = new Set(ids.slice(-200));
    } catch (_) {}
    try {
      state.notifyEnabled = localStorage.getItem(STORAGE_KEYS.notify) === '1' && typeof Notification !== 'undefined' && Notification.permission === 'granted';
    } catch (_) {
      state.notifyEnabled = false;
    }
    syncNotifyButton();
  }

  function markRead(id) {
    if (!id || state.readIds.has(id)) return;
    state.readIds.add(id);
    const arr = Array.from(state.readIds).slice(-200);
    state.readIds = new Set(arr);
    try { localStorage.setItem(STORAGE_KEYS.readIds, JSON.stringify(arr)); } catch (_) {}
  }

  function getHistory() {
    try {
      const list = JSON.parse(localStorage.getItem(STORAGE_KEYS.history) || '[]');
      return Array.isArray(list) ? list : [];
    } catch (_) {
      return [];
    }
  }

  function saveHistory(local) {
    if (!local) return;
    const next = [local, ...getHistory().filter((item) => item !== local)].slice(0, 10);
    try {
      localStorage.setItem(STORAGE_KEYS.history, JSON.stringify(next));
      localStorage.setItem(STORAGE_KEYS.local, local);
    } catch (_) {}
    renderHistoryMenu();
  }

  function removeFromHistory(local) {
    const next = getHistory().filter((item) => item !== local);
    try { localStorage.setItem(STORAGE_KEYS.history, JSON.stringify(next)); } catch (_) {}
    renderHistoryMenu();
  }

  function renderHistoryMenu() {
    const container = $('history-list');
    const items = getHistory();
    container.innerHTML = '';
    if (items.length === 0) {
      const empty = document.createElement('div');
      empty.style.padding = '10px 8px';
      empty.style.fontSize = '12px';
      empty.style.color = 'var(--text-muted)';
      empty.textContent = '暂无历史邮箱';
      container.appendChild(empty);
      return;
    }
    for (const local of items) {
      const row = document.createElement('div');
      row.className = 'history-item' + (local === state.currentLocal ? ' is-active' : '');

      const selectBtn = document.createElement('button');
      selectBtn.type = 'button';
      selectBtn.className = 'history-select';
      selectBtn.textContent = local + '@' + state.domain;
      selectBtn.addEventListener('click', () => {
        $('history-menu').hidden = true;
        $('history-toggle-btn').setAttribute('aria-expanded', 'false');
        activateAddress(local, false);
      });

      const delBtn = document.createElement('button');
      delBtn.type = 'button';
      delBtn.className = 'btn btn-icon btn-sm btn-danger-ghost';
      delBtn.title = '从记录移除';
      delBtn.innerHTML = '<svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M18 6 6 18"/><path d="m6 6 12 12"/></svg>';
      delBtn.addEventListener('click', (e) => {
        e.stopPropagation();
        removeFromHistory(local);
      });

      row.appendChild(selectBtn);
      row.appendChild(delBtn);
      container.appendChild(row);
    }
  }

  // Status & Notifications
  function setConnectionStatus(mode, label) {
    const pill = $('sse-status');
    pill.className = 'status-pill ' + mode;
    const text = pill.querySelector('.status-label-text');
    if (text) text.textContent = label;
  }

  function syncNotifyButton() {
    const btn = $('notify-btn');
    if (!btn) return;
    btn.classList.toggle('is-enabled', state.notifyEnabled);
    btn.setAttribute('aria-pressed', String(state.notifyEnabled));
    btn.title = state.notifyEnabled ? '桌面通知已开启（点击关闭）' : '开启桌面新邮件通知';
  }

  async function toggleNotifications() {
    if (typeof Notification === 'undefined') {
      showToast('当前浏览器不支持桌面通知', 'error');
      return;
    }
    if (state.notifyEnabled) {
      state.notifyEnabled = false;
      try { localStorage.setItem(STORAGE_KEYS.notify, '0'); } catch (_) {}
      syncNotifyButton();
      showToast('已关闭桌面通知');
      return;
    }
    if (Notification.permission === 'denied') {
      showToast('浏览器通知权限已被禁止，请在地址栏权限设置中放行', 'error');
      return;
    }
    const perm = Notification.permission === 'granted' ? 'granted' : await Notification.requestPermission();
    if (perm === 'granted') {
      state.notifyEnabled = true;
      try { localStorage.setItem(STORAGE_KEYS.notify, '1'); } catch (_) {}
      syncNotifyButton();
      showToast('桌面通知已开启', 'success');
    } else {
      showToast('未授予通知权限', 'error');
    }
  }

  function maybeNotifyBrowser(msg) {
    if (!state.notifyEnabled || !document.hidden || typeof Notification === 'undefined' || Notification.permission !== 'granted') return;
    try {
      const title = msg.subject ? '新邮件：' + msg.subject : '收到新邮件';
      const body = senderDisplayName(msg.from) + (msg.verificationCode ? ' · 验证码 ' + msg.verificationCode : '');
      const n = new Notification(title, { body });
      n.onclick = () => {
        window.focus();
        selectMessage(msg.id);
        n.close();
      };
    } catch (_) {}
  }

  // Inline Address Input Sizing & Dirty State
  function syncLocalInputUI() {
    const input = $('local-input');
    const applyBtn = $('apply-addr-btn');
    if (!input) return;
    const val = input.value;
    const ch = val.length > 0 ? Math.min(26, val.length) : 6;
    input.style.width = ch + 'ch';

    if (applyBtn) {
      const trimmed = val.trim();
      const dirty = Boolean(state.currentLocal) && trimmed !== state.currentLocal;
      applyBtn.hidden = !dirty;
      if (dirty) {
        applyBtn.textContent = trimmed === '' ? '随机 ↵' : '应用 ↵';
      }
    }
  }

  // Address lifecycle
  function applyAddress(payload) {
    state.currentLocal = payload.local;
    state.currentAddress = payload.address;
    if (payload.domain) state.domain = payload.domain;
    if (payload.ttlSeconds) state.ttlSeconds = payload.ttlSeconds;

    $('local-input').value = payload.local;
    $('domain-suffix').textContent = '@' + state.domain;
    $('compose-from').value = payload.address;
    $('ttl-badge').textContent = formatTTL(state.ttlSeconds) + '自动销毁';

    const emptyAddr = $('empty-addr-text');
    if (emptyAddr) emptyAddr.textContent = payload.address;

    syncLocalInputUI();

    const url = new URL(window.location.href);
    url.searchParams.set('mailbox', payload.local);
    window.history.replaceState({}, '', url.toString());

    saveHistory(payload.local);
  }

  async function activateAddress(desiredLocal, announce = true) {
    const btn = $('apply-addr-btn');
    const prev = btn ? btn.textContent : '';
    if (btn) {
      btn.disabled = true;
      btn.textContent = '切换中…';
    }

    try {
      const payload = await requestJSON('/api/address?local=' + encodeURIComponent(desiredLocal || ''), { method: 'POST' });
      const changed = payload.local !== state.currentLocal;
      applyAddress(payload);
      if (changed) {
        clearReaderSelection();
        state.messages = [];
        renderMessageList();
      }
      await loadMessages();
      connectEvents(payload.local);
      startPolling();
      if (announce) showToast('已切换到 ' + payload.address, 'success');
    } catch (e) {
      showToast(e.message || '创建邮箱失败', 'error');
    } finally {
      if (btn) {
        btn.disabled = false;
        btn.textContent = prev;
        syncLocalInputUI();
      }
    }
  }

  async function copyActiveAddress() {
    if (!state.currentAddress) return;
    try {
      await copyText(state.currentAddress);
      const btn = $('copy-addr-btn');
      const label = $('copy-addr-label');
      btn.classList.add('btn-copy-success');
      label.textContent = '已复制';
      showToast('已复制邮箱地址', 'success');
      setTimeout(() => {
        btn.classList.remove('btn-copy-success');
        label.textContent = '复制';
      }, 1500);
    } catch (_) {
      showToast('复制失败，请手动选中复制', 'error');
    }
  }

  // Real-time SSE + Polling Fallback
  function connectEvents(local) {
    if (state.eventSource) {
      state.eventSource.close();
      state.eventSource = null;
    }
    state.sseLive = false;
    if (typeof EventSource === 'undefined' || !local) {
      setConnectionStatus('is-polling', '自动轮询');
      return;
    }

    setConnectionStatus('is-polling', '连接中…');
    const es = new EventSource('/api/events/' + encodeURIComponent(local));
    state.eventSource = es;

    es.onopen = () => {
      state.sseLive = true;
      state.pollFailures = 0;
      setConnectionStatus('is-live', '实时连接');
    };

    es.addEventListener('message', (event) => {
      try {
        const ev = JSON.parse(event.data);
        if (!ev || !ev.message) return;
        const idx = state.messages.findIndex((m) => m.id === ev.message.id);
        if (idx >= 0) {
          state.messages[idx] = ev.message;
        } else {
          state.messages.unshift(ev.message);
          state.newArrivalIds.add(ev.message.id);
          setTimeout(() => state.newArrivalIds.delete(ev.message.id), 600);
          maybeNotifyBrowser(ev.message);
        }
        renderMessageList();
      } catch (_) {}
    });

    es.addEventListener('delete', (event) => {
      try {
        const ev = JSON.parse(event.data);
        if (!ev || !ev.id) return;
        state.messages = state.messages.filter((m) => m.id !== ev.id);
        if (state.selectedId === ev.id) clearReaderSelection();
        renderMessageList();
      } catch (_) {}
    });

    es.addEventListener('clear', () => {
      state.messages = [];
      clearReaderSelection();
      renderMessageList();
    });

    es.onerror = () => {
      state.sseLive = false;
      setConnectionStatus('is-polling', '轮询同步');
    };
  }

  function startPolling() {
    if (state.pollTimer) clearTimeout(state.pollTimer);
    const baseDelay = state.sseLive ? 25000 : 4000;
    const delay = Math.min(baseDelay * Math.pow(2, state.pollFailures), 60000);
    state.pollTimer = setTimeout(async function poll() {
      if (!document.hidden && state.currentLocal) {
        await loadMessages();
      }
      startPolling();
    }, delay);
  }

  async function loadMessages() {
    if (!state.currentLocal || state.loadingMessages) return;
    state.loadingMessages = true;
    try {
      const msgs = await requestJSON('/api/messages/' + encodeURIComponent(state.currentLocal));
      state.messages = Array.isArray(msgs) ? msgs : [];
      state.pollFailures = 0;
      if (state.selectedId && !state.messages.some((m) => m.id === state.selectedId)) {
        clearReaderSelection();
      }
      renderMessageList();
    } catch (e) {
      state.pollFailures = Math.min(state.pollFailures + 1, 4);
      if (!state.sseLive) setConnectionStatus('is-error', '重试中');
    } finally {
      state.loadingMessages = false;
    }
  }

  // Inbox List Rendering
  function filteredMessages() {
    const q = state.filterQuery.trim().toLowerCase();
    if (!q) return state.messages;
    return state.messages.filter((m) => {
      return (m.from || '').toLowerCase().includes(q) ||
        (m.subject || '').toLowerCase().includes(q) ||
        (m.snippet || '').toLowerCase().includes(q) ||
        (m.verificationCode || '').toLowerCase().includes(q) ||
        (m.forwardedFrom || '').toLowerCase().includes(q);
    });
  }

  function renderMessageList() {
    const container = $('message-list');
    $('inbox-count').textContent = String(state.messages.length);
    const list = filteredMessages();
    container.innerHTML = '';

    if (list.length === 0) {
      const empty = document.createElement('div');
      empty.className = 'empty-panel';
      empty.innerHTML = state.filterQuery
        ? '<div class="empty-icon-box"><svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9"><circle cx="11" cy="11" r="8"/><path d="m21 21-4.3-4.3"/></svg></div><h3>没有匹配的邮件</h3><p>换个关键词或清空筛选条件试试。</p>'
        : '<div class="empty-icon-box"><svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9"><path d="M22 12h-6l-2 3h-4l-2-3H2"/><path d="M5.45 5.11 2 12v6a2 2 0 0 0 2 2h16a2 2 0 0 0 2-2v-6l-3.45-6.89A2 2 0 0 0 16.76 4H7.24a2 2 0 0 0-1.79 1.11z"/></svg></div><h3>收件箱为空</h3><p>发往当前地址的邮件会自动到达。</p>';
      container.appendChild(empty);
      return;
    }

    for (const m of list) {
      const isRead = state.readIds.has(m.id);
      const isSelected = state.selectedId === m.id;
      const isNew = state.newArrivalIds.has(m.id);
      const card = document.createElement('div');
      card.className = 'message-card' + (isRead ? ' is-read' : '') + (isSelected ? ' is-selected' : '') + (isNew ? ' is-new' : '');
      card.setAttribute('role', 'button');
      card.tabIndex = 0;
      card.dataset.msgId = m.id;

      card.addEventListener('click', () => selectMessage(m.id));
      card.addEventListener('keydown', (e) => {
        if (e.key === 'Enter' || e.key === ' ') {
          e.preventDefault();
          selectMessage(m.id);
        }
      });

      const displayName = senderDisplayName(m.from);
      const top = document.createElement('div');
      top.className = 'message-card-top';

      const avatar = document.createElement('span');
      avatar.className = 'sender-avatar ' + avatarClass(displayName);
      avatar.textContent = senderInitial(displayName);

      const senderMain = document.createElement('div');
      senderMain.className = 'sender-main';

      const nameWrap = document.createElement('div');
      nameWrap.className = 'sender-name-wrap';
      if (!isRead) {
        const dot = document.createElement('span');
        dot.className = 'unread-dot';
        dot.title = '未读';
        nameWrap.appendChild(dot);
      }
      const nameEl = document.createElement('span');
      nameEl.className = 'sender-name';
      nameEl.textContent = displayName;
      nameWrap.appendChild(nameEl);

      const timeEl = document.createElement('span');
      timeEl.className = 'message-time';
      timeEl.textContent = formatClockTime(m.createdAt);
      if (m.createdAt) timeEl.title = new Date(m.createdAt).toLocaleString();

      senderMain.appendChild(nameWrap);
      senderMain.appendChild(timeEl);
      top.appendChild(avatar);
      top.appendChild(senderMain);

      const subj = document.createElement('div');
      subj.className = 'message-subject';
      subj.textContent = m.subject || '(无主题)';

      const snip = document.createElement('div');
      snip.className = 'message-snippet';
      snip.textContent = m.snippet || '暂无正文摘要';

      const footer = document.createElement('div');
      footer.className = 'message-card-footer';

      const badges = document.createElement('div');
      badges.className = 'card-badges';

      if (m.verificationCode) {
        const codeBtn = document.createElement('button');
        codeBtn.type = 'button';
        codeBtn.className = 'list-code-btn';
        codeBtn.title = '一键复制验证码';
        const defaultLabel = m.verificationCode + ' · 复制';
        codeBtn.textContent = defaultLabel;
        codeBtn.addEventListener('click', async (e) => {
          e.stopPropagation();
          try {
            await copyText(m.verificationCode);
            codeBtn.classList.add('is-copied');
            codeBtn.textContent = '✓ 已复制';
            showToast('已复制验证码：' + m.verificationCode, 'success');
            setTimeout(() => {
              codeBtn.classList.remove('is-copied');
              codeBtn.textContent = defaultLabel;
            }, 1300);
          } catch (_) {
            showToast('复制失败', 'error');
          }
        });
        badges.appendChild(codeBtn);
      }

      if (m.forwardedFrom) {
        const fwd = document.createElement('span');
        fwd.className = 'mini-pill is-forwarded';
        fwd.textContent = '转发自 ' + m.forwardedFrom;
        fwd.title = '转发自 ' + m.forwardedFrom;
        badges.appendChild(fwd);
      }

      if (m.attachmentCount > 0) {
        const att = document.createElement('span');
        att.className = 'mini-pill';
        att.textContent = m.attachmentCount + ' 附件';
        badges.appendChild(att);
      }

      const rightMeta = document.createElement('div');
      rightMeta.className = 'card-right-meta';

      const remSec = Math.max(0, Math.ceil((new Date(m.expiresAt) - new Date()) / 1000));
      const exp = document.createElement('span');
      exp.className = 'expiry-text' + (remSec <= 60 ? ' is-urgent' : '');
      exp.dataset.expiresAt = m.expiresAt;
      exp.textContent = formatRemaining(m.expiresAt);

      const delBtn = document.createElement('button');
      delBtn.type = 'button';
      delBtn.className = 'btn btn-icon btn-sm btn-danger-ghost card-delete-btn';
      delBtn.title = '删除此邮件';
      delBtn.setAttribute('aria-label', '删除此邮件');
      delBtn.innerHTML = '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M3 6h18"/><path d="M19 6v14c0 1-1 2-2 2H7c-1 0-2-1-2-2V6"/><path d="M8 6V4c0-1 1-2 2-2h4c1 0 2 1 2 2v2"/></svg>';
      delBtn.addEventListener('click', (e) => {
        e.stopPropagation();
        deleteMessage(m.id);
      });

      rightMeta.appendChild(exp);
      rightMeta.appendChild(delBtn);

      footer.appendChild(badges);
      footer.appendChild(rightMeta);

      const bar = document.createElement('div');
      bar.className = 'expiry-bar';
      const fill = document.createElement('div');
      fill.className = 'expiry-bar-fill' + (remSec <= 60 ? ' is-urgent' : '');
      fill.dataset.createdAt = m.createdAt;
      fill.dataset.expiresAt = m.expiresAt;
      fill.style.width = remainingRatio(m.createdAt, m.expiresAt) + '%';
      bar.appendChild(fill);

      card.appendChild(top);
      card.appendChild(subj);
      card.appendChild(snip);
      card.appendChild(footer);
      card.appendChild(bar);
      container.appendChild(card);
    }
  }

  function updateCountdowns() {
    let hasExpired = false;
    const now = Date.now();
    document.querySelectorAll('.expiry-text[data-expires-at]').forEach((el) => {
      const expiresAt = el.dataset.expiresAt;
      const diffMs = new Date(expiresAt).getTime() - now;
      if (diffMs <= -1000) hasExpired = true;
      const sec = Math.max(0, Math.ceil(diffMs / 1000));
      el.textContent = formatRemaining(expiresAt);
      el.classList.toggle('is-urgent', sec <= 60);
    });
    document.querySelectorAll('.expiry-bar-fill[data-expires-at]').forEach((el) => {
      const expiresAt = el.dataset.expiresAt;
      const createdAt = el.dataset.createdAt;
      const sec = Math.max(0, Math.ceil((new Date(expiresAt) - now) / 1000));
      el.style.width = remainingRatio(createdAt, expiresAt) + '%';
      el.classList.toggle('is-urgent', sec <= 60);
    });
    if (hasExpired && state.currentLocal && !state.loadingMessages) {
      loadMessages();
    }
  }

  // Reader Pane
  function clearReaderSelection() {
    state.selectedId = '';
    state.selectedDetail = null;
    state.rawLoadedForId = '';
    $('workspace').classList.remove('has-selection');
    $('reader-shell').hidden = true;
    $('reader-empty').hidden = false;
  }

  async function selectMessage(id) {
    if (!id || !state.currentLocal) return;
    state.selectedId = id;
    markRead(id);
    renderMessageList();

    $('workspace').classList.add('has-selection');
    $('reader-empty').hidden = true;
    $('reader-shell').hidden = false;
    $('reader-subject').textContent = '加载中…';

    try {
      const detail = await requestJSON('/api/messages/' + encodeURIComponent(state.currentLocal) + '/' + encodeURIComponent(id) + '?format=detail');
      if (state.selectedId !== id) return;
      state.selectedDetail = detail;
      state.allowExternalImages = false;
      state.rawLoadedForId = '';
      if (!state.htmlModeOverridden) {
        state.htmlDarkMode = isDarkTheme();
      }
      renderReader(detail);
    } catch (e) {
      showToast(e.message || '加载邮件失败', 'error');
      clearReaderSelection();
    }
  }

  function renderReader(detail) {
    const fromRaw = detail.from || '(未知发件人)';
    const displayName = senderDisplayName(fromRaw);

    $('reader-subject').textContent = detail.subject || '(无主题)';
    $('reader-from').textContent = fromRaw;
    $('reader-to').textContent = detail.to || detail.address || '';
    $('reader-time').textContent = detail.createdAt ? new Date(detail.createdAt).toLocaleString() : '';

    const avatarEl = $('reader-avatar');
    if (avatarEl) {
      avatarEl.className = 'sender-avatar is-lg ' + avatarClass(displayName);
      avatarEl.textContent = senderInitial(displayName);
    }

    const fwdWrap = $('reader-forwarded-wrap');
    const hasFwd = Boolean(detail.forwardedFrom);
    if (fwdWrap) fwdWrap.hidden = !hasFwd;
    $('reader-forwarded').textContent = detail.forwardedFrom || '';

    const spotlightRow = $('reader-spotlight-row');
    const codeChip = $('reader-code-chip');
    if (detail.verificationCode) {
      $('reader-code').textContent = detail.verificationCode;
      $('reader-code-hint').textContent = '点击复制';
      codeChip.classList.remove('is-copied');
      codeChip.hidden = false;
      if (spotlightRow) spotlightRow.hidden = false;
    } else {
      codeChip.hidden = true;
      if (spotlightRow) spotlightRow.hidden = true;
    }

    $('reader-open-tab').href = detail.viewUrl || ('/view/' + encodeURIComponent(state.currentLocal) + '/' + encodeURIComponent(detail.id));
    $('reader-download-eml').href = (detail.rawUrl || ('/api/messages/' + encodeURIComponent(state.currentLocal) + '/' + encodeURIComponent(detail.id) + '?format=raw')) + '&download=1';

    // Attachments
    const attBox = $('reader-attachments');
    const attList = $('reader-attachment-list');
    attList.innerHTML = '';
    if (Array.isArray(detail.attachments) && detail.attachments.length > 0) {
      for (const att of detail.attachments) {
        const a = document.createElement('a');
        a.className = 'attachment-item';
        a.href = att.url;
        a.setAttribute('download', att.filename || 'attachment');
        a.innerHTML = '<span class="attachment-icon" aria-hidden="true"><svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="m21.44 11.05-9.19 9.19a6 6 0 0 1-8.49-8.49l8.57-8.57A4 4 0 1 1 18 8.84l-8.59 8.57a2 2 0 0 1-2.83-2.83l8.49-8.48"/></svg></span>';

        const info = document.createElement('span');
        info.className = 'attachment-info';
        const strong = document.createElement('strong');
        strong.textContent = att.filename;
        const small = document.createElement('small');
        const kind = (att.contentType || '').startsWith('image/') ? '图片' : '附件';
        small.textContent = kind + ' · ' + att.sizeText;
        info.appendChild(strong);
        info.appendChild(small);

        const dl = document.createElement('span');
        dl.className = 'attachment-download';
        dl.textContent = '↓';

        a.appendChild(info);
        a.appendChild(dl);
        attList.appendChild(a);
      }
      attBox.hidden = false;
    } else {
      attBox.hidden = true;
    }

    // External image bar
    const extBar = $('reader-ext-bar');
    extBar.hidden = !detail.hasExternalImages;
    if (detail.hasExternalImages) {
      syncExternalImageBanner();
    }

    // Tabs
    const tabsEl = $('reader-tabs');
    tabsEl.innerHTML = '';
    const available = [];
    if (detail.html) available.push({ id: 'html', label: 'HTML 正文' });
    if (detail.textContent) available.push({ id: 'text', label: '纯文本' });
    available.push({ id: 'raw', label: '原始邮件' });

    const initialView = available[0].id;
    state.activeView = initialView;

    available.forEach((tab) => {
      const btn = document.createElement('button');
      btn.type = 'button';
      btn.id = 'tab-' + tab.id;
      btn.className = 'view-tab';
      btn.setAttribute('role', 'tab');
      btn.setAttribute('aria-controls', 'view-' + tab.id);
      btn.dataset.view = tab.id;
      btn.textContent = tab.label;
      btn.addEventListener('click', () => switchReaderView(tab.id));
      tabsEl.appendChild(btn);
    });

    $('view-html').hidden = !detail.html;
    $('view-text').hidden = !detail.textContent;
    $('plain-content').textContent = detail.textContent || '';
    $('raw-content').textContent = '切换到此标签后加载原始邮件…';

    applyIframeContent();
    switchReaderView(initialView);
  }

  function applyIframeContent() {
    const detail = state.selectedDetail;
    const frame = $('html-frame');
    if (!detail || !detail.html || !frame) return;

    let srcdoc = detail.html;
    if (state.allowExternalImages) {
      srcdoc = state.htmlDarkMode
        ? (detail.htmlExternalDark || detail.htmlDark || detail.html)
        : (detail.htmlExternal || detail.html);
    } else {
      srcdoc = state.htmlDarkMode ? (detail.htmlDark || detail.html) : detail.html;
    }
    frame.setAttribute('sandbox', '');
    frame.srcdoc = srcdoc;
    $('reader-html-mode').textContent = state.htmlDarkMode ? '原色信纸' : '暗色护眼';
  }

  function syncExternalImageBanner() {
    $('reader-ext-text').textContent = state.allowExternalImages
      ? '当前正在显示外部图片（仍运行在隔离沙箱内）'
      : '已拦截外部图片，以保护发件追踪隐私';
    $('reader-ext-toggle').textContent = state.allowExternalImages ? '重新拦截' : '加载外部图片';
  }

  async function switchReaderView(viewName) {
    state.activeView = viewName;
    const detail = state.selectedDetail;
    const tabs = Array.from(document.querySelectorAll('#reader-tabs .view-tab'));
    tabs.forEach((tab) => {
      const active = tab.dataset.view === viewName;
      tab.classList.toggle('active', active);
      tab.setAttribute('aria-selected', String(active));
      tab.tabIndex = active ? 0 : -1;
    });

    ['html', 'text', 'raw'].forEach((name) => {
      const panel = $('view-' + name);
      if (!panel) return;
      const active = name === viewName;
      panel.classList.toggle('active', active);
      panel.setAttribute('aria-hidden', String(!active));
    });

    $('reader-html-mode').hidden = !(viewName === 'html' && detail && detail.html);

    if (viewName === 'raw' && detail && state.rawLoadedForId !== detail.id) {
      const target = $('raw-content');
      target.textContent = '正在加载原始邮件…';
      try {
        const res = await fetch(detail.rawUrl);
        if (!res.ok) throw new Error('HTTP ' + res.status);
        target.textContent = await res.text();
        state.rawLoadedForId = detail.id;
      } catch (e) {
        target.textContent = '原始邮件加载失败：' + e.message;
      }
    }
  }

  async function deleteMessage(id) {
    if (!state.currentLocal || !id) return;
    try {
      await requestJSON('/api/messages/' + encodeURIComponent(state.currentLocal) + '/' + encodeURIComponent(id), { method: 'DELETE' });
      state.messages = state.messages.filter((m) => m.id !== id);
      if (state.selectedId === id) clearReaderSelection();
      renderMessageList();
      showToast('已删除邮件');
    } catch (e) {
      showToast(e.message || '删除失败', 'error');
    }
  }

  async function clearInbox() {
    if (!state.currentLocal) return;
    if (state.messages.length === 0) {
      showToast('收件箱已经是空的');
      return;
    }
    try {
      await requestJSON('/api/messages/' + encodeURIComponent(state.currentLocal), { method: 'DELETE' });
      state.messages = [];
      clearReaderSelection();
      renderMessageList();
      showToast('收件箱已清空');
    } catch (e) {
      showToast(e.message || '清空失败', 'error');
    }
  }

  // Compose & Recipient Chips
  function renderRecipientChips() {
    const box = $('recipient-chips-box');
    const input = $('compose-to-input');
    box.querySelectorAll('.recipient-chip').forEach((el) => el.remove());

    state.recipients.forEach((addr, idx) => {
      const chip = document.createElement('span');
      chip.className = 'recipient-chip';
      const label = document.createElement('span');
      label.textContent = addr;

      const rm = document.createElement('button');
      rm.type = 'button';
      rm.setAttribute('aria-label', '移除 ' + addr);
      rm.innerHTML = '<svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2"><path d="M18 6 6 18"/><path d="m6 6 12 12"/></svg>';
      rm.addEventListener('click', () => {
        state.recipients.splice(idx, 1);
        renderRecipientChips();
        saveComposeDraft();
      });

      chip.appendChild(label);
      chip.appendChild(rm);
      box.insertBefore(chip, input);
    });
    input.placeholder = state.recipients.length ? '继续添加…' : 'name@example.com';
  }

  function commitRecipientInput() {
    const input = $('compose-to-input');
    const raw = input.value.trim();
    if (!raw) return;
    const parts = raw.split(/[;,\s]+/).map((s) => s.trim()).filter(Boolean);
    for (const part of parts) {
      if (state.recipients.length >= 10) {
        showToast('单次最多添加 10 个收件人', 'error');
        break;
      }
      if (!state.recipients.includes(part)) {
        state.recipients.push(part);
      }
    }
    input.value = '';
    renderRecipientChips();
    saveComposeDraft();
  }

  function setComposeFormat(fmt) {
    state.composeFormat = fmt === 'html' ? 'html' : 'text';
    $('mode-text-btn').classList.toggle('is-active', state.composeFormat === 'text');
    $('mode-html-btn').classList.toggle('is-active', state.composeFormat === 'html');
    $('compose-body').classList.toggle('is-mono', state.composeFormat === 'html');
    $('compose-body').placeholder = state.composeFormat === 'html'
      ? '<p>输入 HTML 邮件正文…</p>'
      : '输入邮件正文内容…';
    saveComposeDraft();
  }

  function saveComposeDraft() {
    try {
      sessionStorage.setItem(STORAGE_KEYS.draft, JSON.stringify({
        recipients: state.recipients,
        subject: $('compose-subject').value,
        body: $('compose-body').value,
        format: state.composeFormat,
      }));
    } catch (_) {}
  }

  function restoreComposeDraft() {
    try {
      const raw = sessionStorage.getItem(STORAGE_KEYS.draft);
      if (!raw) return;
      const d = JSON.parse(raw);
      if (Array.isArray(d.recipients)) state.recipients = d.recipients.slice(0, 10);
      if (typeof d.subject === 'string') $('compose-subject').value = d.subject;
      if (typeof d.body === 'string') $('compose-body').value = d.body;
      setComposeFormat(d.format || 'text');
      renderRecipientChips();
    } catch (_) {}
  }

  function openCompose(opts = {}) {
    if (!state.currentLocal) {
      showToast('正在初始化发件邮箱，请稍候', 'error');
      return;
    }
    $('compose-from').value = state.currentAddress;

    if (opts.to || opts.subject || opts.body !== undefined) {
      state.recipients = opts.to ? [opts.to] : [];
      $('compose-to-input').value = '';
      $('compose-subject').value = opts.subject || '';
      $('compose-body').value = opts.body || '';
      state.replyContext = {
        inReplyTo: opts.inReplyTo || '',
        references: opts.references || '',
      };
      setComposeFormat('text');
      renderRecipientChips();
    } else {
      state.replyContext = { inReplyTo: '', references: '' };
      restoreComposeDraft();
    }

    $('compose-overlay').hidden = false;
    setTimeout(() => {
      if (state.recipients.length === 0) $('compose-to-input').focus();
      else if (!$('compose-subject').value) $('compose-subject').focus();
      else $('compose-body').focus();
    }, 20);
  }

  function closeCompose() {
    $('compose-overlay').hidden = true;
  }

  async function sendCompose(event) {
    event.preventDefault();
    commitRecipientInput();
    if (!state.currentLocal) {
      showToast('请先初始化邮箱', 'error');
      return;
    }
    const subject = $('compose-subject').value.trim();
    const content = $('compose-body').value.trim();
    if (state.recipients.length === 0 || !subject || !content) {
      showToast('请填写收件人、主题和正文', 'error');
      return;
    }

    const btn = $('compose-send-btn');
    const prev = btn.textContent;
    btn.disabled = true;
    btn.textContent = '发送中…';

    try {
      const bodyPayload = {
        from: state.currentLocal,
        to: state.recipients,
        subject,
        inReplyTo: state.replyContext.inReplyTo,
        references: state.replyContext.references,
        body: state.composeFormat === 'text' ? content : '',
        html: state.composeFormat === 'html' ? content : '',
      };
      const res = await requestJSON('/api/send', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(bodyPayload),
      });
      if (!res || !res.success) throw new Error('邮件发送失败');

      showToast('邮件已发送', 'success');
      state.recipients = [];
      state.replyContext = { inReplyTo: '', references: '' };
      $('compose-to-input').value = '';
      $('compose-subject').value = '';
      $('compose-body').value = '';
      renderRecipientChips();
      try { sessionStorage.removeItem(STORAGE_KEYS.draft); } catch (_) {}
      closeCompose();
    } catch (e) {
      showToast(e.message || '邮件发送失败', 'error');
    } finally {
      btn.disabled = false;
      btn.textContent = prev;
    }
  }

  // QR Modal
  function openQRModal() {
    if (!state.currentAddress) return;
    $('qr-address').textContent = state.currentAddress;
    try {
      window.renderQRCodeCanvas($('qr-canvas'), state.currentAddress, 176);
    } catch (_) {
      showToast('二维码生成失败', 'error');
      return;
    }
    $('qr-overlay').hidden = false;
  }

  function closeQRModal() {
    $('qr-overlay').hidden = true;
  }

  // Tab keyboard navigation in reader
  function handleReaderTabKey(event) {
    if (!['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(event.key)) return;
    const tabs = Array.from(document.querySelectorAll('#reader-tabs .view-tab'));
    if (tabs.length === 0) return;
    event.preventDefault();
    const current = tabs.indexOf(document.activeElement);
    let next = current < 0 ? 0 : current;
    if (event.key === 'Home') next = 0;
    else if (event.key === 'End') next = tabs.length - 1;
    else if (event.key === 'ArrowLeft') next = (next - 1 + tabs.length) % tabs.length;
    else if (event.key === 'ArrowRight') next = (next + 1) % tabs.length;
    switchReaderView(tabs[next].dataset.view);
    tabs[next].focus();
  }

  // Global keyboard shortcuts when not typing
  function moveSelection(delta) {
    const list = filteredMessages();
    if (list.length === 0) return;
    const currentIdx = list.findIndex((m) => m.id === state.selectedId);
    let nextIdx = currentIdx < 0 ? (delta > 0 ? 0 : list.length - 1) : (currentIdx + delta);
    nextIdx = Math.max(0, Math.min(list.length - 1, nextIdx));
    if (list[nextIdx] && list[nextIdx].id !== state.selectedId) {
      selectMessage(list[nextIdx].id);
    }
  }

  function handleGlobalKeydown(e) {
    if (e.key === 'Escape') {
      if (!$('compose-overlay').hidden) closeCompose();
      if (!$('qr-overlay').hidden) closeQRModal();
      const menu = $('history-menu');
      if (menu && !menu.hidden) {
        menu.hidden = true;
        $('history-toggle-btn').setAttribute('aria-expanded', 'false');
      }
      return;
    }

    if (e.metaKey || e.ctrlKey || e.altKey) return;
    const active = document.activeElement;
    const tag = active ? active.tagName : '';
    if (tag === 'INPUT' || tag === 'TEXTAREA' || (active && active.isContentEditable)) return;
    if (!$('compose-overlay').hidden || !$('qr-overlay').hidden) return;

    if (e.key === 'j' || e.key === 'ArrowDown') {
      e.preventDefault();
      moveSelection(1);
    } else if (e.key === 'k' || e.key === 'ArrowUp') {
      e.preventDefault();
      moveSelection(-1);
    } else if (e.key === 'c') {
      e.preventDefault();
      copyActiveAddress();
    } else if (e.key === 'r') {
      e.preventDefault();
      loadMessages();
      showToast('已刷新收件箱');
    } else if (e.key === 'n') {
      e.preventDefault();
      openCompose();
    }
  }

  function bindEvents() {
    $('theme-toggle').addEventListener('click', toggleTheme);
    $('notify-btn').addEventListener('click', toggleNotifications);

    const addrGroup = $('address-input-group');
    if (addrGroup) {
      addrGroup.addEventListener('click', (e) => {
        if (e.target !== $('apply-addr-btn')) {
          $('local-input').focus();
        }
      });
    }

    $('local-input').addEventListener('input', syncLocalInputUI);
    $('apply-addr-btn').addEventListener('click', () => {
      activateAddress($('local-input').value.trim(), true);
    });
    $('local-input').addEventListener('keydown', (e) => {
      if (e.key === 'Enter') {
        e.preventDefault();
        activateAddress($('local-input').value.trim(), true);
      } else if (e.key === 'Escape') {
        $('local-input').value = state.currentLocal;
        syncLocalInputUI();
        $('local-input').blur();
      }
    });
    $('random-addr-btn').addEventListener('click', () => activateAddress('', true));
    $('copy-addr-btn').addEventListener('click', copyActiveAddress);

    const emptyCopyBtn = $('empty-addr-copy-btn');
    if (emptyCopyBtn) {
      emptyCopyBtn.addEventListener('click', copyActiveAddress);
    }

    // History dropdown
    $('history-toggle-btn').addEventListener('click', (e) => {
      e.stopPropagation();
      const menu = $('history-menu');
      const nextHidden = !menu.hidden;
      menu.hidden = nextHidden;
      $('history-toggle-btn').setAttribute('aria-expanded', String(!nextHidden));
      if (!nextHidden) renderHistoryMenu();
    });
    document.addEventListener('click', (e) => {
      const menu = $('history-menu');
      if (!menu.hidden && !e.target.closest('.history-dropdown')) {
        menu.hidden = true;
        $('history-toggle-btn').setAttribute('aria-expanded', 'false');
      }
    });

    // Search filter
    $('search-input').addEventListener('input', (e) => {
      state.filterQuery = e.target.value;
      $('search-clear').hidden = !state.filterQuery;
      renderMessageList();
    });
    $('search-clear').addEventListener('click', () => {
      state.filterQuery = '';
      $('search-input').value = '';
      $('search-clear').hidden = true;
      renderMessageList();
    });

    $('refresh-btn').addEventListener('click', () => loadMessages());
    $('clear-btn').addEventListener('click', clearInbox);
    $('mobile-back-btn').addEventListener('click', clearReaderSelection);

    // Reader controls
    $('reader-tabs').addEventListener('keydown', handleReaderTabKey);
    $('reader-code-chip').addEventListener('click', async () => {
      const code = $('reader-code').textContent.trim();
      if (!code) return;
      try {
        await copyText(code);
        const chip = $('reader-code-chip');
        const hint = $('reader-code-hint');
        chip.classList.add('is-copied');
        hint.textContent = '✓ 已复制';
        showToast('已复制验证码：' + code, 'success');
        setTimeout(() => {
          chip.classList.remove('is-copied');
          hint.textContent = '点击复制';
        }, 1400);
      } catch (_) {
        showToast('复制失败', 'error');
      }
    });
    $('reader-copy-from-btn').addEventListener('click', async () => {
      const val = $('reader-from').textContent.trim();
      if (!val) return;
      try {
        await copyText(val);
        showToast('已复制发件人', 'success');
      } catch (_) {
        showToast('复制失败', 'error');
      }
    });
    $('reader-delete-btn').addEventListener('click', () => deleteMessage(state.selectedId));
    $('reader-html-mode').addEventListener('click', () => {
      state.htmlDarkMode = !state.htmlDarkMode;
      state.htmlModeOverridden = true;
      applyIframeContent();
    });
    $('reader-ext-toggle').addEventListener('click', () => {
      state.allowExternalImages = !state.allowExternalImages;
      syncExternalImageBanner();
      applyIframeContent();
    });
    $('reader-reply-btn').addEventListener('click', () => {
      const d = state.selectedDetail;
      if (!d) return;
      const to = extractEmailAddress(d.replyTo || d.from || '');
      const subj = d.subject || '';
      const replySubj = /^re:/i.test(subj) ? subj : ('Re: ' + (subj || '(无主题)'));
      openCompose({
        to,
        subject: replySubj,
        body: '',
        inReplyTo: d.messageId || '',
        references: d.messageId || '',
      });
    });

    $('self-test-btn').addEventListener('click', () => {
      openCompose({
        to: state.currentAddress,
        subject: '本地收发连通性测试',
        body: '您好，这是一封自测邮件。\n您的验证码是 482901，请在 5 分钟内使用。',
      });
    });

    // Compose drawer
    $('open-compose-btn').addEventListener('click', () => openCompose());
    $('compose-close-btn').addEventListener('click', closeCompose);
    $('compose-cancel-btn').addEventListener('click', closeCompose);
    $('compose-overlay').addEventListener('click', (e) => {
      if (e.target === $('compose-overlay')) closeCompose();
    });
    $('compose-form').addEventListener('submit', sendCompose);
    $('compose-clear-btn').addEventListener('click', () => {
      state.recipients = [];
      $('compose-to-input').value = '';
      $('compose-subject').value = '';
      $('compose-body').value = '';
      renderRecipientChips();
      try { sessionStorage.removeItem(STORAGE_KEYS.draft); } catch (_) {}
      showToast('已清空草稿');
    });
    $('mode-text-btn').addEventListener('click', () => setComposeFormat('text'));
    $('mode-html-btn').addEventListener('click', () => setComposeFormat('html'));
    $('compose-subject').addEventListener('input', saveComposeDraft);
    $('compose-body').addEventListener('input', saveComposeDraft);

    $('recipient-chips-box').addEventListener('click', () => $('compose-to-input').focus());
    $('compose-to-input').addEventListener('keydown', (e) => {
      if (e.key === 'Enter' || e.key === ',' || e.key === ';') {
        e.preventDefault();
        commitRecipientInput();
      } else if (e.key === 'Backspace' && !$('compose-to-input').value && state.recipients.length > 0) {
        state.recipients.pop();
        renderRecipientChips();
        saveComposeDraft();
      }
    });
    $('compose-to-input').addEventListener('blur', commitRecipientInput);

    // QR modal
    $('qr-btn').addEventListener('click', openQRModal);
    $('qr-close-btn').addEventListener('click', closeQRModal);
    $('qr-overlay').addEventListener('click', (e) => {
      if (e.target === $('qr-overlay')) closeQRModal();
    });
    $('qr-copy-btn').addEventListener('click', async () => {
      if (!state.currentAddress) return;
      try {
        await copyText(state.currentAddress);
        showToast('已复制邮箱地址', 'success');
      } catch (_) {}
    });

    document.addEventListener('keydown', handleGlobalKeydown);

    document.addEventListener('visibilitychange', () => {
      if (!document.hidden && state.currentLocal) {
        loadMessages();
        if (!state.eventSource || state.eventSource.readyState === 2) {
          connectEvents(state.currentLocal);
        }
        startPolling();
      }
    });
  }

  async function bootstrap() {
    state.htmlDarkMode = isDarkTheme();
    syncThemeIcons();
    loadPersistedSets();
    bindEvents();

    try {
      const cfg = await requestJSON('/api/config');
      if (cfg && cfg.domain) state.domain = cfg.domain;
      if (cfg && cfg.ttlSeconds) state.ttlSeconds = cfg.ttlSeconds;
      $('domain-suffix').textContent = '@' + state.domain;
      $('ttl-badge').textContent = formatTTL(state.ttlSeconds) + '自动销毁';
    } catch (_) {}

    const params = new URLSearchParams(window.location.search);
    let initialLocal = (params.get('mailbox') || '').trim();
    if (!initialLocal) {
      try { initialLocal = (localStorage.getItem(STORAGE_KEYS.local) || '').trim(); } catch (_) {}
    }

    await activateAddress(initialLocal, false);
    setInterval(updateCountdowns, 1000);
  }

  document.addEventListener('DOMContentLoaded', bootstrap);
})();
