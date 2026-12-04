(function () {
  'use strict';

  const $ = (id) => document.getElementById(id);
  let rawLoaded = false, darkMode = document.documentElement.dataset.theme === 'dark', allowExternal = false, toastTimer = null;
  let variants = {};
  try { variants = JSON.parse($('html-variants')?.textContent || '{}') || {}; } catch (_) {}

  const syncTheme = () => {
    const dark = document.documentElement.dataset.theme === 'dark';
    if ($('theme-icon-sun')) $('theme-icon-sun').hidden = !dark;
    if ($('theme-icon-moon')) $('theme-icon-moon').hidden = dark;
  };
  const showToast = (msg) => {
    const t = $('toast');
    if (!t) return;
    clearTimeout(toastTimer);
    t.textContent = msg;
    t.classList.add('show');
    toastTimer = setTimeout(() => t.classList.remove('show'), 2000);
  };
  async function copyEl(id) {
    const v = $(id)?.textContent.trim();
    if (!v) return;
    try { await navigator.clipboard.writeText(v); } catch (_) {
      const ta = document.createElement('textarea');
      ta.value = v; ta.setAttribute('readonly', ''); ta.style.cssText = 'position:fixed;opacity:0';
      document.body.append(ta); ta.select(); document.execCommand('copy'); ta.remove();
    }
    showToast('已复制：' + v);
  }
  async function switchView(name) {
    document.querySelectorAll('.view-tab').forEach((t) => {
      const on = t.dataset.view === name;
      t.classList.toggle('active', on); t.setAttribute('aria-selected', String(on)); t.tabIndex = on ? 0 : -1;
    });
    document.querySelectorAll('.message-view').forEach((v) => {
      const on = v.id === 'view-' + name;
      v.classList.toggle('active', on); v.setAttribute('aria-hidden', String(!on));
    });
    if ($('toggle-html-mode')) $('toggle-html-mode').hidden = name !== 'html';
    if (name === 'raw' && !rawLoaded) {
      const target = $('raw-content');
      if (!target) return;
      target.textContent = '正在加载原始邮件…';
      try {
        const res = await fetch(target.dataset.url);
        if (!res.ok) throw new Error('HTTP ' + res.status);
        target.textContent = await res.text();
        rawLoaded = true;
      } catch (e) { target.textContent = '原始邮件加载失败：' + e.message; }
    }
  }
  function applyIframe() {
    const f = $('html-frame');
    if (!f) return;
    const html = allowExternal
      ? (darkMode ? (variants.externalDark || variants.dark || variants.light) : (variants.external || variants.light))
      : (darkMode ? (variants.dark || variants.light) : variants.light);
    if (html) { f.setAttribute('sandbox', ''); f.srcdoc = html; }
    if ($('toggle-html-mode')) $('toggle-html-mode').textContent = darkMode ? '原色信纸' : '暗色护眼';
  }

  document.addEventListener('DOMContentLoaded', () => {
    darkMode = document.documentElement.dataset.theme === 'dark';
    syncTheme();
    if (darkMode && variants.dark) applyIframe();
    $('theme-toggle')?.addEventListener('click', () => {
      const next = document.documentElement.dataset.theme === 'dark' ? 'light' : 'dark';
      document.documentElement.dataset.theme = next;
      try { localStorage.setItem('tm_theme', next); } catch (_) {}
      syncTheme(); darkMode = next === 'dark'; applyIframe();
    });
    document.querySelectorAll('[data-copy-target]').forEach((b) => b.addEventListener('click', () => copyEl(b.dataset.copyTarget)));
    document.querySelectorAll('.view-tab').forEach((t) => t.addEventListener('click', () => switchView(t.dataset.view)));
    document.querySelector('.view-tabs')?.addEventListener('keydown', (e) => {
      if (!['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(e.key)) return;
      e.preventDefault();
      const tabs = [...document.querySelectorAll('.view-tab')];
      let i = Math.max(0, tabs.indexOf(document.activeElement));
      i = e.key === 'Home' ? 0 : e.key === 'End' ? tabs.length - 1 : (i + (e.key === 'ArrowRight' ? 1 : tabs.length - 1)) % tabs.length;
      switchView(tabs[i].dataset.view); tabs[i].focus();
    });
    $('toggle-html-mode')?.addEventListener('click', () => { darkMode = !darkMode; applyIframe(); });
    $('toggle-external-images')?.addEventListener('click', () => {
      allowExternal = !allowExternal;
      $('toggle-external-images').textContent = allowExternal ? '重新拦截' : '加载外部图片';
      applyIframe();
    });
    if (document.querySelector('.view-tab.active')?.dataset.view === 'raw') switchView('raw');
  });
})();
