(function () {
  'use strict';

  let rawLoaded = false;
  let darkMode = document.documentElement.dataset.theme === 'dark';
  let modeOverridden = false;
  let allowExternal = false;
  let toastTimer = null;

  function loadVariants() {
    const el = document.getElementById('html-variants');
    if (!el) return {};
    try {
      return JSON.parse(el.textContent || '{}') || {};
    } catch (_) {
      return {};
    }
  }

  const variants = loadVariants();

  function syncThemeIcons() {
    const isDark = document.documentElement.dataset.theme === 'dark';
    const sun = document.getElementById('theme-icon-sun');
    const moon = document.getElementById('theme-icon-moon');
    if (sun) sun.hidden = !isDark;
    if (moon) moon.hidden = isDark;
  }

  function showToast(message) {
    const toast = document.getElementById('toast');
    if (!toast) return;
    if (toastTimer) {
      clearTimeout(toastTimer);
      toastTimer = null;
    }
    toast.textContent = message;
    toast.classList.add('show');
    toastTimer = setTimeout(function () {
      toast.classList.remove('show');
      toastTimer = null;
    }, 2000);
  }

  async function copyElement(id) {
    const el = document.getElementById(id);
    if (!el) return;
    const value = el.textContent.trim();
    try {
      await navigator.clipboard.writeText(value);
      showToast('已复制：' + value);
    } catch (_) {
      const area = document.createElement('textarea');
      area.value = value;
      area.setAttribute('readonly', '');
      area.style.position = 'fixed';
      area.style.opacity = '0';
      document.body.appendChild(area);
      area.select();
      document.execCommand('copy');
      area.remove();
      showToast('已复制：' + value);
    }
  }

  async function switchView(name) {
    document.querySelectorAll('.view-tab').forEach(function (tab) {
      const active = tab.dataset.view === name;
      tab.classList.toggle('active', active);
      tab.setAttribute('aria-selected', String(active));
      tab.tabIndex = active ? 0 : -1;
    });
    document.querySelectorAll('.message-view').forEach(function (view) {
      const active = view.id === 'view-' + name;
      view.classList.toggle('active', active);
      view.setAttribute('aria-hidden', String(!active));
    });
    const modeBtn = document.getElementById('toggle-html-mode');
    if (modeBtn) modeBtn.hidden = name !== 'html';

    if (name === 'raw' && !rawLoaded) {
      const target = document.getElementById('raw-content');
      if (!target) return;
      target.textContent = '正在加载原始邮件…';
      try {
        const res = await fetch(target.dataset.url);
        if (!res.ok) throw new Error('HTTP ' + res.status);
        target.textContent = await res.text();
        rawLoaded = true;
      } catch (err) {
        target.textContent = '原始邮件加载失败：' + err.message;
      }
    }
  }

  function applyIframeVariant() {
    const frame = document.getElementById('html-frame');
    if (!frame) return;
    let html = variants.light || '';
    if (allowExternal) {
      html = darkMode
        ? (variants.externalDark || variants.dark || variants.light || '')
        : (variants.external || variants.light || '');
    } else {
      html = darkMode ? (variants.dark || variants.light || '') : (variants.light || '');
    }
    if (html) {
      frame.setAttribute('sandbox', '');
      frame.srcdoc = html;
    }
    const modeBtn = document.getElementById('toggle-html-mode');
    if (modeBtn) modeBtn.textContent = darkMode ? '原色信纸' : '暗色护眼';
  }

  document.addEventListener('DOMContentLoaded', function () {
    darkMode = document.documentElement.dataset.theme === 'dark';
    syncThemeIcons();
    if (darkMode && variants.dark) {
      applyIframeVariant();
    }

    const themeBtn = document.getElementById('theme-toggle');
    if (themeBtn) {
      themeBtn.addEventListener('click', function () {
        const next = document.documentElement.dataset.theme === 'dark' ? 'light' : 'dark';
        document.documentElement.dataset.theme = next;
        try { localStorage.setItem('tm_theme', next); } catch (_) {}
        syncThemeIcons();
        modeOverridden = false;
        darkMode = next === 'dark';
        applyIframeVariant();
      });
    }

    document.querySelectorAll('[data-copy-target]').forEach(function (btn) {
      btn.addEventListener('click', function () {
        copyElement(btn.dataset.copyTarget);
      });
    });

    document.querySelectorAll('.view-tab').forEach(function (tab) {
      tab.addEventListener('click', function () {
        switchView(tab.dataset.view);
      });
    });

    const tabsContainer = document.querySelector('.view-tabs');
    if (tabsContainer) {
      tabsContainer.addEventListener('keydown', function (event) {
        if (!['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(event.key)) return;
        event.preventDefault();
        const tabs = Array.from(document.querySelectorAll('.view-tab'));
        const current = tabs.indexOf(document.activeElement);
        let next = current < 0 ? 0 : current;
        if (event.key === 'Home') next = 0;
        else if (event.key === 'End') next = tabs.length - 1;
        else if (event.key === 'ArrowLeft') next = (next - 1 + tabs.length) % tabs.length;
        else if (event.key === 'ArrowRight') next = (next + 1) % tabs.length;
        switchView(tabs[next].dataset.view);
        tabs[next].focus();
      });
    }

    const modeBtn = document.getElementById('toggle-html-mode');
    if (modeBtn) {
      modeBtn.addEventListener('click', function () {
        darkMode = !darkMode;
        modeOverridden = true;
        applyIframeVariant();
      });
    }

    const extBtn = document.getElementById('toggle-external-images');
    if (extBtn) {
      extBtn.addEventListener('click', function () {
        allowExternal = !allowExternal;
        extBtn.textContent = allowExternal ? '重新拦截' : '加载外部图片';
        applyIframeVariant();
      });
    }

    const activeTab = document.querySelector('.view-tab.active');
    if (activeTab && activeTab.dataset.view === 'raw') {
      switchView('raw');
    }
  });
})();
