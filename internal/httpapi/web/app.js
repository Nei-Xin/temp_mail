(function () {
  'use strict';

  const K = { theme: 'tm_theme', local: 'tm_current_local', history: 'tm_history', read: 'tm_read_ids', notify: 'tm_notify', draft: 'tm_compose_draft' };
  const S = {
    domain: 'tmp.local', ttlSeconds: 1800, currentLocal: '', currentAddress: '', messages: [], selectedId: '', selectedDetail: null,
    activeView: 'html', htmlDarkMode: false, htmlModeOverridden: false, allowExternalImages: false, rawLoadedForId: '',
    filterQuery: '', recipients: [], composeFormat: 'text', replyContext: { inReplyTo: '', references: '' },
    eventSource: null, sseLive: false, pollTimer: null, pollFailures: 0, loadingMessages: false, toastTimer: null,
    notifyEnabled: false, readIds: new Set(), newIds: new Set(),
  };

  const $ = (id) => document.getElementById(id), on = (id, ev, fn) => $(id)?.addEventListener(ev, fn);
  const ls = (k, v) => { try { return v === undefined ? localStorage.getItem(k) : localStorage.setItem(k, v); } catch (_) { return null; } };
  const isDark = () => document.documentElement.dataset.theme === 'dark';
  const syncTheme = () => { $('theme-icon-sun').hidden = !isDark(); $('theme-icon-moon').hidden = isDark(); };
  const ic = (name, size) => {
    const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg'), use = document.createElementNS('http://www.w3.org/2000/svg', 'use');
    svg.setAttribute('width', size); svg.setAttribute('height', size); svg.setAttribute('aria-hidden', 'true');
    use.setAttribute('href', '#i-' + name); svg.appendChild(use); return svg;
  };
  const h = (tag, props = {}, ...kids) => {
    const el = document.createElement(tag);
    for (const [k, v] of Object.entries(props)) {
      if (v == null || v === false) continue;
      if (k === 'text') el.textContent = v; else if (k === 'class') el.className = v;
      else if (k.startsWith('on')) el.addEventListener(k.slice(2).toLowerCase(), v);
      else if (k === 'data') Object.assign(el.dataset, v); else el.setAttribute(k, v === true ? '' : v);
    }
    for (const k of kids) if (k != null && k !== false) el.append(k);
    return el;
  };

  async function requestJSON(url, opts = {}) {
    const res = await fetch(url, opts);
    let data = null; try { data = await res.json(); } catch (_) {}
    if (!res.ok) throw new Error(data?.error || '请求失败（HTTP ' + res.status + '）');
    return data;
  }
  function showToast(msg, type = 'default') {
    const el = $('toast'); if (!el) return;
    clearTimeout(S.toastTimer); el.textContent = msg;
    el.className = 'toast show' + (type === 'error' ? ' is-error' : type === 'success' ? ' is-success' : '');
    S.toastTimer = setTimeout(() => el.classList.remove('show'), 2400);
  }
  async function copyText(val) {
    try { await navigator.clipboard.writeText(val); return; } catch (_) {}
    const ta = h('textarea', { readonly: true, style: 'position:fixed;opacity:0' });
    ta.value = val; document.body.append(ta); ta.select(); const ok = document.execCommand('copy'); ta.remove();
    if (!ok) throw new Error('copy failed');
  }
  async function copyFlash(val, okMsg, btn, lbl, okText, defText, cls = 'is-copied') {
    if (!val) return;
    try {
      await copyText(val); showToast(okMsg, 'success');
      if (btn) { btn.classList.add(cls); if (lbl) lbl.textContent = okText; setTimeout(() => { btn.classList.remove(cls); if (lbl) lbl.textContent = defText; }, 1400); }
    } catch (_) { showToast('复制失败', 'error'); }
  }

  const formatTTL = (s) => s < 60 ? s + ' 秒' : (s % 3600 === 0 ? (s / 3600) + ' 小时' : Math.ceil(s / 60) + ' 分钟');
  const formatRem = (exp) => {
    const sec = Math.max(0, Math.ceil((new Date(exp) - Date.now()) / 1000)), m = Math.floor(sec / 60), r = sec % 60;
    return !sec ? '即将销毁' : sec < 60 ? sec + 's' : m < 60 ? (r ? m + 'm ' + String(r).padStart(2, '0') + 's' : m + 'm') : Math.ceil(m / 60) + 'h';
  };
  const remRatio = (c, e) => { const s = +new Date(c), end = +new Date(e); return (!Number.isFinite(s) || !Number.isFinite(end) || end <= s) ? 0 : Math.max(0, Math.min(100, ((end - Date.now()) / (end - s)) * 100)); };
  const senderName = (from) => (from || '').match(/^"?([^"<]+)"?\s*<[^>]+>$/)?.[1].trim() || (from || '未知发件人').replace(/[<>]/g, '').trim();
  const senderInit = (n) => (Array.from(n.trim())[0] || '?').toUpperCase();
  const avatarCls = (seed) => 'avatar-' + ([...seed].reduce((a, c) => ((a * 31 + c.charCodeAt(0)) >>> 0), 0) % 8);
  const getHistory = () => { try { const l = JSON.parse(ls(K.history) || '[]'); return Array.isArray(l) ? l : []; } catch (_) { return []; } };
  const setStatus = (mode, label) => { $('sse-status').className = 'status-pill ' + mode; $('sse-status').querySelector('.status-label-text').textContent = label; };

  function renderHistory() {
    const items = getHistory(), close = () => { $('history-menu').hidden = true; $('history-toggle-btn').setAttribute('aria-expanded', 'false'); };
    $('history-list').replaceChildren(...(items.length ? items.map((local) => h('div', { class: 'history-item' + (local === S.currentLocal ? ' is-active' : '') },
      h('button', { type: 'button', class: 'history-select', text: local + '@' + S.domain, onClick: () => { close(); activateAddress(local, false); } }),
      h('button', { type: 'button', class: 'btn btn-icon btn-sm btn-danger-ghost', title: '从记录移除', onClick: (e) => { e.stopPropagation(); ls(K.history, JSON.stringify(getHistory().filter((x) => x !== local))); renderHistory(); } }, ic('x', 12))
    )) : [h('div', { style: 'padding:10px 8px;font-size:12px;color:var(--text-muted)', text: '暂无历史邮箱' })]));
  }
  function syncNotifyBtn() {
    const b = $('notify-btn'); if (!b) return;
    b.classList.toggle('is-enabled', S.notifyEnabled); b.setAttribute('aria-pressed', String(S.notifyEnabled));
    b.title = S.notifyEnabled ? '桌面通知已开启（点击关闭）' : '开启桌面新邮件通知';
  }
  function syncLocalInput() {
    const inp = $('local-input'), btn = $('apply-addr-btn'), trimmed = inp.value.trim(), dirty = Boolean(S.currentLocal) && trimmed !== S.currentLocal;
    inp.style.width = (inp.value.length > 0 ? Math.min(26, inp.value.length) : 6) + 'ch';
    btn.hidden = !dirty; if (dirty) btn.textContent = trimmed ? '应用 ↵' : '随机 ↵';
  }

  async function activateAddress(local, announce = true) {
    const btn = $('apply-addr-btn'), prev = btn.textContent; btn.disabled = true; btn.textContent = '切换中…';
    try {
      const p = await requestJSON('/api/address?local=' + encodeURIComponent(local || ''), { method: 'POST' }), changed = p.local !== S.currentLocal;
      S.currentLocal = p.local; S.currentAddress = p.address; if (p.domain) S.domain = p.domain; if (p.ttlSeconds) S.ttlSeconds = p.ttlSeconds;
      $('local-input').value = p.local; $('domain-suffix').textContent = '@' + S.domain; $('compose-from').value = p.address;
      $('ttl-badge').textContent = formatTTL(S.ttlSeconds) + '自动销毁'; $('empty-addr-text').textContent = p.address; syncLocalInput();
      const u = new URL(location.href); u.searchParams.set('mailbox', p.local); history.replaceState({}, '', u);
      ls(K.history, JSON.stringify([p.local, ...getHistory().filter((x) => x !== p.local)].slice(0, 10))); ls(K.local, p.local); renderHistory();
      if (changed) { clearReader(); S.messages = []; renderList(); }
      await loadMessages(); connectEvents(p.local); startPolling();
      if (announce) showToast('已切换到 ' + p.address, 'success');
    } catch (e) { showToast(e.message || '创建邮箱失败', 'error'); }
    finally { btn.disabled = false; btn.textContent = prev; syncLocalInput(); }
  }

  function connectEvents(local) {
    if (S.eventSource) { S.eventSource.close(); S.eventSource = null; }
    S.sseLive = false;
    if (typeof EventSource === 'undefined' || !local) return setStatus('is-polling', '自动轮询');
    setStatus('is-polling', '连接中…');
    const es = S.eventSource = new EventSource('/api/events/' + encodeURIComponent(local));
    es.onopen = () => { S.sseLive = true; S.pollFailures = 0; setStatus('is-live', '实时连接'); };
    es.addEventListener('message', (e) => {
      try {
        const ev = JSON.parse(e.data); if (!ev?.message) return;
        const i = S.messages.findIndex((m) => m.id === ev.message.id);
        if (i >= 0) S.messages[i] = ev.message;
        else {
          S.messages.unshift(ev.message); S.newIds.add(ev.message.id); setTimeout(() => S.newIds.delete(ev.message.id), 600);
          if (S.notifyEnabled && document.hidden && typeof Notification !== 'undefined' && Notification.permission === 'granted') try {
            const n = new Notification(ev.message.subject ? '新邮件：' + ev.message.subject : '收到新邮件', { body: senderName(ev.message.from) + (ev.message.verificationCode ? ' · 验证码 ' + ev.message.verificationCode : '') });
            n.onclick = () => { window.focus(); selectMessage(ev.message.id); n.close(); };
          } catch (_) {}
        }
        renderList();
      } catch (_) {}
    });
    es.addEventListener('delete', (e) => { try { const id = JSON.parse(e.data)?.id; if (id) { S.messages = S.messages.filter((m) => m.id !== id); if (S.selectedId === id) clearReader(); renderList(); } } catch (_) {} });
    es.addEventListener('clear', () => { S.messages = []; clearReader(); renderList(); });
    es.onerror = () => { S.sseLive = false; setStatus('is-polling', '轮询同步'); };
  }
  function startPolling() {
    clearTimeout(S.pollTimer);
    S.pollTimer = setTimeout(async function poll() {
      if (!document.hidden && S.currentLocal) await loadMessages();
      startPolling();
    }, Math.min((S.sseLive ? 25000 : 4000) * Math.pow(2, S.pollFailures), 60000));
  }
  async function loadMessages() {
    if (!S.currentLocal || S.loadingMessages) return;
    S.loadingMessages = true;
    try {
      const msgs = await requestJSON('/api/messages/' + encodeURIComponent(S.currentLocal));
      S.messages = Array.isArray(msgs) ? msgs : []; S.pollFailures = 0;
      if (S.selectedId && !S.messages.some((m) => m.id === S.selectedId)) clearReader();
      renderList();
    } catch (_) { S.pollFailures = Math.min(S.pollFailures + 1, 4); if (!S.sseLive) setStatus('is-error', '重试中'); }
    finally { S.loadingMessages = false; }
  }

  const filtered = () => {
    const q = S.filterQuery.trim().toLowerCase();
    return !q ? S.messages : S.messages.filter((m) => [m.from, m.subject, m.snippet, m.verificationCode, m.forwardedFrom].some((v) => (v || '').toLowerCase().includes(q)));
  };

  function renderList() {
    $('inbox-count').textContent = String(S.messages.length);
    const list = filtered();
    if (!list.length) {
      $('message-list').replaceChildren(h('div', { class: 'empty-panel' }, h('div', { class: 'empty-icon-box' }, ic(S.filterQuery ? 'search' : 'inbox', 18)), h('h3', { text: S.filterQuery ? '没有匹配的邮件' : '收件箱为空' }), h('p', { text: S.filterQuery ? '换个关键词或清空筛选条件试试。' : '发往当前地址的邮件会自动到达。' })));
      return;
    }
    $('message-list').replaceChildren(...list.map((m) => {
      const isRead = S.readIds.has(m.id), name = senderName(m.from), urgent = (new Date(m.expiresAt) - Date.now()) <= 60000;
      const codeBtn = m.verificationCode && h('button', { type: 'button', class: 'list-code-btn', title: '一键复制验证码', text: m.verificationCode + ' · 复制', onClick: (e) => { e.stopPropagation(); copyFlash(m.verificationCode, '已复制验证码：' + m.verificationCode, e.currentTarget, e.currentTarget, '✓ 已复制', m.verificationCode + ' · 复制'); } });
      return h('div', {
        class: 'message-card' + (isRead ? ' is-read' : '') + (S.selectedId === m.id ? ' is-selected' : '') + (S.newIds.has(m.id) ? ' is-new' : ''),
        role: 'button', tabindex: '0', data: { msgId: m.id }, onClick: () => selectMessage(m.id),
        onKeydown: (e) => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); selectMessage(m.id); } },
      },
        h('div', { class: 'message-card-top' }, h('span', { class: 'sender-avatar ' + avatarCls(name), text: senderInit(name) }), h('div', { class: 'sender-main' },
          h('div', { class: 'sender-name-wrap' }, !isRead && h('span', { class: 'unread-dot', title: '未读' }), h('span', { class: 'sender-name', text: name })),
          h('span', { class: 'message-time', title: m.createdAt ? new Date(m.createdAt).toLocaleString() : '', text: m.createdAt ? new Date(m.createdAt).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) : '' })
        )),
        h('div', { class: 'message-subject', text: m.subject || '(无主题)' }),
        h('div', { class: 'message-snippet', text: m.snippet || '暂无正文摘要' }),
        h('div', { class: 'message-card-footer' },
          h('div', { class: 'card-badges' }, codeBtn, m.forwardedFrom && h('span', { class: 'mini-pill is-forwarded', title: '转发自 ' + m.forwardedFrom, text: '转发自 ' + m.forwardedFrom }), m.attachmentCount > 0 && h('span', { class: 'mini-pill', text: m.attachmentCount + ' 附件' })),
          h('div', { class: 'card-right-meta' }, h('span', { class: 'expiry-text' + (urgent ? ' is-urgent' : ''), data: { expiresAt: m.expiresAt }, text: formatRem(m.expiresAt) }),
            h('button', { type: 'button', class: 'btn btn-icon btn-sm btn-danger-ghost card-delete-btn', title: '删除此邮件', 'aria-label': '删除此邮件', onClick: (e) => { e.stopPropagation(); deleteMsg(m.id); } }, ic('trash', 13)))
        ),
        h('div', { class: 'expiry-bar' }, h('div', { class: 'expiry-bar-fill' + (urgent ? ' is-urgent' : ''), data: { createdAt: m.createdAt, expiresAt: m.expiresAt }, style: 'width:' + remRatio(m.createdAt, m.expiresAt) + '%' }))
      );
    }));
  }

  function clearReader() { S.selectedId = ''; S.selectedDetail = null; S.rawLoadedForId = ''; $('workspace').classList.remove('has-selection'); $('reader-shell').hidden = true; $('reader-empty').hidden = false; }
  function applyIframe() {
    const d = S.selectedDetail, f = $('html-frame'); if (!d?.html || !f) return;
    f.setAttribute('sandbox', '');
    f.srcdoc = S.allowExternalImages ? (S.htmlDarkMode ? (d.htmlExternalDark || d.htmlDark || d.html) : (d.htmlExternal || d.html)) : (S.htmlDarkMode ? (d.htmlDark || d.html) : d.html);
    $('reader-html-mode').textContent = S.htmlDarkMode ? '原色信纸' : '暗色护眼';
  }
  function syncExtBanner() {
    $('reader-ext-text').textContent = S.allowExternalImages ? '当前正在显示外部图片（仍运行在隔离沙箱内）' : '已拦截外部图片，以保护发件追踪隐私';
    $('reader-ext-toggle').textContent = S.allowExternalImages ? '重新拦截' : '加载外部图片';
  }
  async function selectMessage(id) {
    if (!id || !S.currentLocal) return;
    S.selectedId = id;
    if (!S.readIds.has(id)) { const arr = [...S.readIds, id].slice(-200); S.readIds = new Set(arr); ls(K.read, JSON.stringify(arr)); }
    renderList(); $('workspace').classList.add('has-selection'); $('reader-empty').hidden = true; $('reader-shell').hidden = false; $('reader-subject').textContent = '加载中…';
    try {
      const d = await requestJSON('/api/messages/' + encodeURIComponent(S.currentLocal) + '/' + encodeURIComponent(id) + '?format=detail');
      if (S.selectedId !== id) return;
      S.selectedDetail = d; S.allowExternalImages = false; S.rawLoadedForId = ''; if (!S.htmlModeOverridden) S.htmlDarkMode = isDark();
      const from = d.from || '(未知发件人)', name = senderName(from), atts = Array.isArray(d.attachments) ? d.attachments : [];
      $('reader-subject').textContent = d.subject || '(无主题)'; $('reader-from').textContent = from; $('reader-to').textContent = d.to || d.address || '';
      $('reader-time').textContent = d.createdAt ? new Date(d.createdAt).toLocaleString() : '';
      $('reader-avatar').className = 'sender-avatar is-lg ' + avatarCls(name); $('reader-avatar').textContent = senderInit(name);
      $('reader-forwarded-wrap').hidden = !d.forwardedFrom; $('reader-forwarded').textContent = d.forwardedFrom || '';
      $('reader-code').textContent = d.verificationCode || ''; $('reader-code-hint').textContent = '点击复制';
      $('reader-code-chip').classList.remove('is-copied'); $('reader-code-chip').hidden = $('reader-spotlight-row').hidden = !d.verificationCode;
      $('reader-open-tab').href = d.viewUrl || ('/view/' + encodeURIComponent(S.currentLocal) + '/' + encodeURIComponent(d.id));
      $('reader-download-eml').href = (d.rawUrl || ('/api/messages/' + encodeURIComponent(S.currentLocal) + '/' + encodeURIComponent(d.id) + '?format=raw')) + '&download=1';
      $('reader-attachments').hidden = !atts.length;
      $('reader-attachment-list').replaceChildren(...atts.map((a) => h('a', { class: 'attachment-item', href: a.url, download: a.filename || 'attachment' },
        h('span', { class: 'attachment-icon' }, ic('clip', 14)),
        h('span', { class: 'attachment-info' }, h('strong', { text: a.filename }), h('small', { text: ((a.contentType || '').startsWith('image/') ? '图片' : '附件') + ' · ' + a.sizeText })),
        h('span', { class: 'attachment-download', text: '↓' }))));
      $('reader-ext-bar').hidden = !d.hasExternalImages; if (d.hasExternalImages) syncExtBanner();
      const tabs = [...(d.html ? [['html', 'HTML 正文']] : []), ...(d.textContent ? [['text', '纯文本']] : []), ['raw', '原始邮件']];
      $('reader-tabs').replaceChildren(...tabs.map(([tid, label]) => h('button', { type: 'button', id: 'tab-' + tid, class: 'view-tab', role: 'tab', 'aria-controls': 'view-' + tid, data: { view: tid }, text: label, onClick: () => switchView(tid) })));
      $('view-html').hidden = !d.html; $('view-text').hidden = !d.textContent; $('plain-content').textContent = d.textContent || ''; $('raw-content').textContent = '切换到此标签后加载原始邮件…';
      applyIframe(); switchView(tabs[0][0]);
    } catch (e) { showToast(e.message || '加载邮件失败', 'error'); clearReader(); }
  }
  async function switchView(name) {
    S.activeView = name;
    document.querySelectorAll('#reader-tabs .view-tab').forEach((t) => { const onT = t.dataset.view === name; t.classList.toggle('active', onT); t.setAttribute('aria-selected', String(onT)); t.tabIndex = onT ? 0 : -1; });
    for (const v of ['html', 'text', 'raw']) { const p = $('view-' + v); if (p) { p.classList.toggle('active', v === name); p.setAttribute('aria-hidden', String(v !== name)); } }
    $('reader-html-mode').hidden = !(name === 'html' && S.selectedDetail?.html);
    if (name === 'raw' && S.selectedDetail && S.rawLoadedForId !== S.selectedDetail.id) {
      $('raw-content').textContent = '正在加载原始邮件…';
      try { const res = await fetch(S.selectedDetail.rawUrl); if (!res.ok) throw new Error('HTTP ' + res.status); $('raw-content').textContent = await res.text(); S.rawLoadedForId = S.selectedDetail.id; }
      catch (e) { $('raw-content').textContent = '原始邮件加载失败：' + e.message; }
    }
  }
  async function deleteMsg(id) {
    if (!S.currentLocal || !id) return;
    try { await requestJSON('/api/messages/' + encodeURIComponent(S.currentLocal) + '/' + encodeURIComponent(id), { method: 'DELETE' }); S.messages = S.messages.filter((m) => m.id !== id); if (S.selectedId === id) clearReader(); renderList(); showToast('已删除邮件'); }
    catch (e) { showToast(e.message || '删除失败', 'error'); }
  }

  function renderChips() {
    const box = $('recipient-chips-box'), inp = $('compose-to-input');
    box.querySelectorAll('.recipient-chip').forEach((el) => el.remove());
    S.recipients.forEach((addr, idx) => box.insertBefore(h('span', { class: 'recipient-chip' }, h('span', { text: addr }), h('button', { type: 'button', 'aria-label': '移除 ' + addr, onClick: () => { S.recipients.splice(idx, 1); renderChips(); saveDraft(); } }, ic('x', 12))), inp));
    inp.placeholder = S.recipients.length ? '继续添加…' : 'name@example.com';
  }
  function commitChips() {
    const inp = $('compose-to-input'), raw = inp.value.trim(); if (!raw) return;
    for (const p of raw.split(/[;,\s]+/).map((s) => s.trim()).filter(Boolean)) { if (S.recipients.length >= 10) { showToast('单次最多添加 10 个收件人', 'error'); break; } if (!S.recipients.includes(p)) S.recipients.push(p); }
    inp.value = ''; renderChips(); saveDraft();
  }
  function setFmt(fmt) {
    S.composeFormat = fmt === 'html' ? 'html' : 'text';
    $('mode-text-btn').classList.toggle('is-active', S.composeFormat === 'text'); $('mode-html-btn').classList.toggle('is-active', S.composeFormat === 'html');
    $('compose-body').classList.toggle('is-mono', S.composeFormat === 'html'); $('compose-body').placeholder = S.composeFormat === 'html' ? '<p>输入 HTML 邮件正文…</p>' : '输入邮件正文内容…'; saveDraft();
  }
  const saveDraft = () => { try { sessionStorage.setItem(K.draft, JSON.stringify({ recipients: S.recipients, subject: $('compose-subject').value, body: $('compose-body').value, format: S.composeFormat })); } catch (_) {} };
  const resetDraft = () => { S.recipients = []; S.replyContext = { inReplyTo: '', references: '' }; $('compose-to-input').value = $('compose-subject').value = $('compose-body').value = ''; renderChips(); try { sessionStorage.removeItem(K.draft); } catch (_) {} };
  function openCompose(opts = {}) {
    if (!S.currentLocal) return showToast('正在初始化发件邮箱，请稍候', 'error');
    $('compose-from').value = S.currentAddress;
    if (opts.to || opts.subject || opts.body !== undefined) {
      S.recipients = opts.to ? [opts.to] : []; $('compose-to-input').value = ''; $('compose-subject').value = opts.subject || ''; $('compose-body').value = opts.body || '';
      S.replyContext = { inReplyTo: opts.inReplyTo || '', references: opts.references || '' }; setFmt('text'); renderChips();
    } else {
      S.replyContext = { inReplyTo: '', references: '' };
      try { const d = JSON.parse(sessionStorage.getItem(K.draft) || 'null'); if (d) { if (Array.isArray(d.recipients)) S.recipients = d.recipients.slice(0, 10); if (typeof d.subject === 'string') $('compose-subject').value = d.subject; if (typeof d.body === 'string') $('compose-body').value = d.body; setFmt(d.format || 'text'); renderChips(); } } catch (_) {}
    }
    $('compose-overlay').hidden = false;
    setTimeout(() => (!S.recipients.length ? $('compose-to-input') : !$('compose-subject').value ? $('compose-subject') : $('compose-body')).focus(), 20);
  }

  function bindEvents() {
    on('theme-toggle', 'click', () => { const next = isDark() ? 'light' : 'dark'; document.documentElement.dataset.theme = next; ls(K.theme, next); syncTheme(); S.htmlModeOverridden = false; S.htmlDarkMode = next === 'dark'; if (S.selectedDetail?.html) applyIframe(); });
    on('notify-btn', 'click', async () => {
      if (typeof Notification === 'undefined') return showToast('当前浏览器不支持桌面通知', 'error');
      if (S.notifyEnabled) { S.notifyEnabled = false; ls(K.notify, '0'); syncNotifyBtn(); return showToast('已关闭桌面通知'); }
      if (Notification.permission === 'denied') return showToast('浏览器通知权限已被禁止，请在地址栏权限设置中放行', 'error');
      const perm = Notification.permission === 'granted' ? 'granted' : await Notification.requestPermission();
      if (perm === 'granted') { S.notifyEnabled = true; ls(K.notify, '1'); syncNotifyBtn(); showToast('桌面通知已开启', 'success'); } else showToast('未授予通知权限', 'error');
    });
    on('address-input-group', 'click', (e) => e.target !== $('apply-addr-btn') && $('local-input').focus());
    on('local-input', 'input', syncLocalInput);
    on('local-input', 'keydown', (e) => { if (e.key === 'Enter') { e.preventDefault(); activateAddress($('local-input').value.trim(), true); } else if (e.key === 'Escape') { $('local-input').value = S.currentLocal; syncLocalInput(); $('local-input').blur(); } });
    on('apply-addr-btn', 'click', () => activateAddress($('local-input').value.trim(), true));
    on('random-addr-btn', 'click', () => activateAddress('', true));
    on('copy-addr-btn', 'click', () => copyFlash(S.currentAddress, '已复制邮箱地址', $('copy-addr-btn'), $('copy-addr-label'), '已复制', '复制', 'btn-copy-success'));
    on('empty-addr-copy-btn', 'click', () => copyFlash(S.currentAddress, '已复制邮箱地址'));
    on('history-toggle-btn', 'click', (e) => { e.stopPropagation(); const m = $('history-menu'), hide = !m.hidden; m.hidden = hide; $('history-toggle-btn').setAttribute('aria-expanded', String(!hide)); if (!hide) renderHistory(); });
    document.addEventListener('click', (e) => { if (!$('history-menu').hidden && !e.target.closest('.history-dropdown')) { $('history-menu').hidden = true; $('history-toggle-btn').setAttribute('aria-expanded', 'false'); } });
    on('search-input', 'input', (e) => { S.filterQuery = e.target.value; $('search-clear').hidden = !S.filterQuery; renderList(); });
    on('search-clear', 'click', () => { S.filterQuery = $('search-input').value = ''; $('search-clear').hidden = true; renderList(); });
    on('refresh-btn', 'click', loadMessages);
    on('clear-btn', 'click', async () => {
      if (!S.currentLocal) return; if (!S.messages.length) return showToast('收件箱已经是空的');
      try { await requestJSON('/api/messages/' + encodeURIComponent(S.currentLocal), { method: 'DELETE' }); S.messages = []; clearReader(); renderList(); showToast('收件箱已清空'); } catch (e) { showToast(e.message || '清空失败', 'error'); }
    });
    on('mobile-back-btn', 'click', clearReader);
    on('reader-tabs', 'keydown', (e) => {
      if (!['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(e.key)) return;
      const tabs = [...document.querySelectorAll('#reader-tabs .view-tab')]; if (!tabs.length) return; e.preventDefault();
      let i = Math.max(0, tabs.indexOf(document.activeElement));
      i = e.key === 'Home' ? 0 : e.key === 'End' ? tabs.length - 1 : (i + (e.key === 'ArrowRight' ? 1 : tabs.length - 1)) % tabs.length;
      switchView(tabs[i].dataset.view); tabs[i].focus();
    });
    on('reader-code-chip', 'click', () => { const code = $('reader-code').textContent.trim(); copyFlash(code, '已复制验证码：' + code, $('reader-code-chip'), $('reader-code-hint'), '✓ 已复制', '点击复制'); });
    on('reader-copy-from-btn', 'click', () => copyFlash($('reader-from').textContent.trim(), '已复制发件人'));
    on('reader-delete-btn', 'click', () => deleteMsg(S.selectedId));
    on('reader-html-mode', 'click', () => { S.htmlDarkMode = !S.htmlDarkMode; S.htmlModeOverridden = true; applyIframe(); });
    on('reader-ext-toggle', 'click', () => { S.allowExternalImages = !S.allowExternalImages; syncExtBanner(); applyIframe(); });
    on('reader-reply-btn', 'click', () => {
      const d = S.selectedDetail; if (!d) return;
      const raw = d.replyTo || d.from || '', addr = (raw.match(/<([^>]+)>/)?.[1] || raw.match(/[a-zA-Z0-9.!#$%&'*+/=?^_`{|}~-]+@[a-zA-Z0-9.-]+/)?.[0] || '').trim(), subj = d.subject || '';
      openCompose({ to: addr, subject: /^re:/i.test(subj) ? subj : 'Re: ' + (subj || '(无主题)'), body: '', inReplyTo: d.messageId || '', references: d.messageId || '' });
    });
    on('self-test-btn', 'click', () => openCompose({ to: S.currentAddress, subject: '本地收发连通性测试', body: '您好，这是一封自测邮件。\n您的验证码是 482901，请在 5 分钟内使用。' }));
    on('open-compose-btn', 'click', () => openCompose());
    on('compose-close-btn', 'click', () => { $('compose-overlay').hidden = true; }); on('compose-cancel-btn', 'click', () => { $('compose-overlay').hidden = true; });
    on('compose-overlay', 'click', (e) => { if (e.target === $('compose-overlay')) $('compose-overlay').hidden = true; });
    on('compose-form', 'submit', async (e) => {
      e.preventDefault(); commitChips();
      const subject = $('compose-subject').value.trim(), content = $('compose-body').value.trim();
      if (!S.recipients.length || !subject || !content) return showToast('请填写收件人、主题和正文', 'error');
      const btn = $('compose-send-btn'), prev = btn.textContent; btn.disabled = true; btn.textContent = '发送中…';
      try {
        const res = await requestJSON('/api/send', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ from: S.currentLocal, to: S.recipients, subject, ...S.replyContext, body: S.composeFormat === 'text' ? content : '', html: S.composeFormat === 'html' ? content : '' }) });
        if (!res?.success) throw new Error('邮件发送失败');
        showToast('邮件已发送', 'success'); resetDraft(); $('compose-overlay').hidden = true;
      } catch (err) { showToast(err.message || '邮件发送失败', 'error'); } finally { btn.disabled = false; btn.textContent = prev; }
    });
    on('compose-clear-btn', 'click', () => { resetDraft(); showToast('已清空草稿'); });
    on('mode-text-btn', 'click', () => setFmt('text')); on('mode-html-btn', 'click', () => setFmt('html'));
    on('compose-subject', 'input', saveDraft); on('compose-body', 'input', saveDraft);
    on('recipient-chips-box', 'click', () => $('compose-to-input').focus());
    on('compose-to-input', 'keydown', (e) => {
      if (e.key === 'Enter' || e.key === ',' || e.key === ';') { e.preventDefault(); commitChips(); }
      else if (e.key === 'Backspace' && !$('compose-to-input').value && S.recipients.length) { S.recipients.pop(); renderChips(); saveDraft(); }
    });
    on('compose-to-input', 'blur', commitChips);
    on('qr-btn', 'click', () => { if (!S.currentAddress) return; $('qr-address').textContent = S.currentAddress; try { window.renderQRCodeCanvas($('qr-canvas'), S.currentAddress, 176); $('qr-overlay').hidden = false; } catch (_) { showToast('二维码生成失败', 'error'); } });
    on('qr-close-btn', 'click', () => { $('qr-overlay').hidden = true; }); on('qr-overlay', 'click', (e) => { if (e.target === $('qr-overlay')) $('qr-overlay').hidden = true; });
    on('qr-copy-btn', 'click', () => copyFlash(S.currentAddress, '已复制邮箱地址'));
    document.addEventListener('keydown', (e) => {
      if (e.key === 'Escape') { $('compose-overlay').hidden = $('qr-overlay').hidden = $('history-menu').hidden = true; $('history-toggle-btn').setAttribute('aria-expanded', 'false'); return; }
      const a = document.activeElement;
      if (e.metaKey || e.ctrlKey || e.altKey || !a || a.tagName === 'INPUT' || a.tagName === 'TEXTAREA' || a.isContentEditable || !$('compose-overlay').hidden || !$('qr-overlay').hidden) return;
      if (e.key === 'j' || e.key === 'ArrowDown' || e.key === 'k' || e.key === 'ArrowUp') {
        const list = filtered(); if (!list.length) return; e.preventDefault();
        const d = (e.key === 'j' || e.key === 'ArrowDown') ? 1 : -1, cur = list.findIndex((m) => m.id === S.selectedId);
        const next = Math.max(0, Math.min(list.length - 1, cur < 0 ? (d > 0 ? 0 : list.length - 1) : cur + d));
        if (list[next]?.id !== S.selectedId) selectMessage(list[next].id);
      } else if (e.key === 'c') { e.preventDefault(); copyFlash(S.currentAddress, '已复制邮箱地址', $('copy-addr-btn'), $('copy-addr-label'), '已复制', '复制', 'btn-copy-success'); }
      else if (e.key === 'r') { e.preventDefault(); loadMessages(); showToast('已刷新收件箱'); }
      else if (e.key === 'n') { e.preventDefault(); openCompose(); }
    });
    document.addEventListener('visibilitychange', () => { if (!document.hidden && S.currentLocal) { loadMessages(); if (!S.eventSource || S.eventSource.readyState === 2) connectEvents(S.currentLocal); startPolling(); } });
  }

  document.addEventListener('DOMContentLoaded', async () => {
    S.htmlDarkMode = isDark(); syncTheme();
    try { const ids = JSON.parse(ls(K.read) || '[]'); if (Array.isArray(ids)) S.readIds = new Set(ids.slice(-200)); } catch (_) {}
    S.notifyEnabled = ls(K.notify) === '1' && typeof Notification !== 'undefined' && Notification.permission === 'granted';
    syncNotifyBtn(); bindEvents();
    try { const cfg = await requestJSON('/api/config'); if (cfg?.domain) S.domain = cfg.domain; if (cfg?.ttlSeconds) S.ttlSeconds = cfg.ttlSeconds; $('domain-suffix').textContent = '@' + S.domain; $('ttl-badge').textContent = formatTTL(S.ttlSeconds) + '自动销毁'; } catch (_) {}
    await activateAddress((new URLSearchParams(location.search).get('mailbox') || ls(K.local) || '').trim(), false);
    setInterval(() => {
      let expired = false; const now = Date.now();
      document.querySelectorAll('.expiry-text[data-expires-at]').forEach((el) => { const d = new Date(el.dataset.expiresAt) - now; if (d <= -1000) expired = true; el.textContent = formatRem(el.dataset.expiresAt); el.classList.toggle('is-urgent', d <= 60000); });
      document.querySelectorAll('.expiry-bar-fill[data-expires-at]').forEach((el) => { el.style.width = remRatio(el.dataset.createdAt, el.dataset.expiresAt) + '%'; el.classList.toggle('is-urgent', new Date(el.dataset.expiresAt) - now <= 60000); });
      if (expired && S.currentLocal && !S.loadingMessages) loadMessages();
    }, 1000);
  });
})();
