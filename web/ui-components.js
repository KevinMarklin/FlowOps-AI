/* Shared progressive-disclosure primitives: info popovers, page tabs, drawers, and sticky TOC. */
(() => {
  'use strict';

  const clamp = (value, min, max) => Math.min(Math.max(value, min), Math.max(min, max));

  function positionPopover(popover, trigger) {
    if (!popover || !trigger || typeof trigger.getBoundingClientRect !== 'function') return;
    const rect = trigger.getBoundingClientRect();
    const box = popover.getBoundingClientRect();
    const vw = window.innerWidth || 1024;
    const vh = window.innerHeight || 768;
    if (vw <= 600) {
      popover.style.top = '';
      popover.style.left = '';
      return;
    }
    const width = box.width || 300;
    const height = box.height || 120;
    const left = clamp(rect.left, 12, vw - width - 12);
    const fitsBelow = rect.bottom + 8 + height <= vh - 12;
    const top = fitsBelow ? rect.bottom + 8 : clamp(rect.top - height - 8, 12, vh - height - 12);
    popover.style.left = `${Math.round(left)}px`;
    popover.style.top = `${Math.round(top)}px`;
  }

  function handlePopoverToggle(event) {
    const popover = event?.target;
    if (!popover?.classList?.contains('info-popover')) return;
    const isOpen = event.newState === 'open' || Boolean(popover.matches?.(':popover-open'));
    const trigger = popover.id ? document.querySelector(`[popovertarget="${popover.id}"]`) : null;
    if (trigger) trigger.setAttribute('aria-expanded', String(isOpen));
    if (isOpen && trigger) positionPopover(popover, trigger);
  }

  function findTabPanels(container, tabs) {
    const scope = container.closest?.('[data-ui-tabs-scope]') || container.parentElement || document;
    const targets = new Set(tabs.map(t => t.dataset?.tabTarget).filter(Boolean));
    const panels = [];
    for (const target of targets) {
      const panel = scope.querySelector?.(`[data-tab-panel="${target}"]`) || document.getElementById?.(target);
      if (panel) panels.push({ target, panel });
    }
    return panels;
  }

  function activateTab(container, nextTab, { focus = false, updateUrl = true } = {}) {
    if (!container || !nextTab) return;
    const tabs = [...(container.querySelectorAll?.('[data-tab-target]') || [])].filter(t => !t.hidden);
    const target = nextTab.dataset?.tabTarget;
    for (const tab of tabs) {
      const selected = tab === nextTab;
      tab.setAttribute('aria-selected', String(selected));
      tab.tabIndex = selected ? 0 : -1;
      tab.classList.toggle('active', selected);
    }
    for (const { target: panelTarget, panel } of findTabPanels(container, tabs)) {
      panel.hidden = panelTarget !== target;
    }
    const param = container.dataset?.tabParam;
    if (param && updateUrl && typeof URL === 'function' && window.history?.replaceState && window.location) {
      const url = new URL(window.location.href);
      url.searchParams.set(param, target);
      window.history.replaceState({}, '', url.pathname + url.search + url.hash);
    }
    if (focus) nextTab.focus?.();
    if (typeof CustomEvent === 'function' && typeof container.dispatchEvent === 'function') {
      container.dispatchEvent(new CustomEvent('ui:tab-change', { bubbles: true, detail: { target, tab: nextTab } }));
    }
  }

  function initTabs(root = document) {
    const groups = [...(root.querySelectorAll?.('[data-ui-tabs]') || [])];
    for (const container of groups) {
      if (container.dataset?.uiTabsReady === 'true') continue;
      if (container.dataset) container.dataset.uiTabsReady = 'true';
      const tabs = [...(container.querySelectorAll?.('[data-tab-target]') || [])];
      if (!tabs.length) continue;

      const param = container.dataset?.tabParam;
      const fromUrl = param && typeof URLSearchParams === 'function' && window.location
        ? new URLSearchParams(window.location.search).get(param)
        : '';
      const initial = (fromUrl && tabs.find(t => t.dataset?.tabTarget === fromUrl && !t.hidden))
        || tabs.find(t => t.getAttribute('aria-selected') === 'true' && !t.hidden)
        || tabs.find(t => !t.hidden);
      if (initial) activateTab(container, initial, { focus: false, updateUrl: false });

      container.addEventListener('click', event => {
        const tab = event.target?.closest?.('[data-tab-target]');
        if (tab && container.contains?.(tab) && !tab.disabled && !tab.hidden) {
          activateTab(container, tab);
        }
      });

      container.addEventListener('keydown', event => {
        const current = event.target?.closest?.('[data-tab-target]');
        if (!current) return;
        const visible = [...(container.querySelectorAll?.('[data-tab-target]') || [])].filter(t => !t.hidden && !t.disabled);
        const index = visible.indexOf(current);
        if (index < 0) return;
        let nextIndex = -1;
        if (event.key === 'ArrowRight') nextIndex = (index + 1) % visible.length;
        else if (event.key === 'ArrowLeft') nextIndex = (index - 1 + visible.length) % visible.length;
        else if (event.key === 'Home') nextIndex = 0;
        else if (event.key === 'End') nextIndex = visible.length - 1;
        if (nextIndex >= 0) {
          event.preventDefault?.();
          activateTab(container, visible[nextIndex], { focus: true });
        }
      });
    }
  }

  function openDrawer(id) {
    const dialog = typeof id === 'string' ? document.getElementById(id) : id;
    if (!dialog) return null;
    if (!dialog.open) dialog.showModal?.();
    return dialog;
  }

  function closeDrawer(id) {
    const dialog = typeof id === 'string' ? document.getElementById(id) : id;
    if (!dialog) return null;
    if (dialog.open) dialog.close?.();
    return dialog;
  }

  function initStickyToc(root = document) {
    const tocs = [...(root.querySelectorAll?.('.sticky-toc') || [])];
    for (const toc of tocs) {
      if (toc.dataset?.uiTocReady === 'true') continue;
      if (toc.dataset) toc.dataset.uiTocReady = 'true';
      const links = [...(toc.querySelectorAll?.('a[href^="#"]') || [])];
      if (!links.length) continue;
      const setCurrent = activeLink => {
        for (const link of links) {
          if (link === activeLink) link.setAttribute('aria-current', 'location');
          else link.removeAttribute('aria-current');
        }
      };
      toc.addEventListener('click', event => {
        const link = event.target?.closest?.('a[href^="#"]');
        if (link) setCurrent(link);
      });
      if (typeof IntersectionObserver === 'function') {
        const map = new Map();
        for (const link of links) {
          const targetId = link.getAttribute('href').slice(1);
          const target = targetId && document.getElementById(targetId);
          if (target) map.set(target, link);
        }
        if (map.size) {
          const observer = new IntersectionObserver(entries => {
            const visible = entries.find(e => e.isIntersecting);
            if (visible && map.has(visible.target)) setCurrent(map.get(visible.target));
          }, { rootMargin: '-20% 0px -65% 0px' });
          for (const target of map.keys()) observer.observe(target);
        }
      }
    }
  }

  function init() {
    document.addEventListener('toggle', handlePopoverToggle, true);
    document.addEventListener('click', event => {
      const opener = event.target?.closest?.('[data-drawer-open]');
      if (opener) {
        openDrawer(opener.dataset.drawerOpen);
        return;
      }
      const closer = event.target?.closest?.('[data-drawer-close]');
      if (closer) {
        const targetId = closer.dataset.drawerClose;
        closeDrawer(targetId || closer.closest('dialog.ui-drawer'));
        return;
      }
      const target = event.target;
      if (target?.matches?.('dialog.ui-drawer') && typeof target.getBoundingClientRect === 'function') {
        const box = target.getBoundingClientRect();
        if (event.clientX < box.left || event.clientX > box.right || event.clientY < box.top || event.clientY > box.bottom) {
          target.close?.();
        }
      }
    });
    initTabs(document);
    initStickyToc(document);
  }

  window.FlowOpsUI = { init, initTabs, initStickyToc, openDrawer, closeDrawer, positionPopover };
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', init);
  else init();
})();
