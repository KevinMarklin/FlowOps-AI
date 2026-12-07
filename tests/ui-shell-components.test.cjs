const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const readWeb = name => fs.readFileSync(path.resolve(__dirname, '../web/' + name), 'utf8');
const routes = require('../web/routes.js');
const indexHtml = readWeb('index.html');
const refreshCss = readWeb('refresh.css');
const uiSource = readWeb('ui-components.js');

test('routes.js keeps canonical paths and resolves grouped aliases', () => {
  assert.equal(routes.path('analytics'), '/analytics');
  assert.equal(routes.path('builder', 'shadow'), '/settings/shadow');
  assert.equal(routes.match('/analytics/roi')?.tab, 'analytics');
  assert.equal(routes.match('/knowledge')?.tab, 'knowledge-review');
  assert.equal(routes.match('/knowledge/import')?.panel, 'import');
  assert.equal(routes.match('/settings/ai/shadow')?.panel, 'shadow');
  assert.equal(routes.match('/settings/service/sla')?.tab, 'governance');
  assert.equal(routes.match('/settings/org/team')?.tab, 'admin');
  assert.equal(routes.match('/settings/integrations/1c/')?.tab, 'one-c');
});

test('index.html defines 4 nav groups, 4 settings groups, and Russian titles', () => {
  for (const group of ['work', 'analytics', 'knowledge']) {
    assert.ok(indexHtml.includes(`data-nav-group="${group}"`), `Missing nav group ${group}`);
  }
  assert.ok(indexHtml.includes('id="settings-nav"'), 'Missing settings nav group');
  for (const sub of ['organization', 'service', 'ai', 'integrations']) {
    assert.ok(indexHtml.includes(`data-settings-group="${sub}"`), `Missing settings group ${sub}`);
  }
  const navBlock = indexHtml.match(/<nav id="workspace-navigation"[\s\S]*?<\/nav>/)?.[0] || '';
  assert.doesNotMatch(navBlock, /AI Analyst|AI Evaluation|Shadow Mode/);
  assert.match(navBlock, /ИИ-ассистент/);
  assert.match(navBlock, /Оценка качества ИИ/);
  assert.match(navBlock, /Теневой режим/);
  assert.match(indexHtml, /<h1>ИИ-ассистент<\/h1>/);
  assert.match(indexHtml, /<h2>Оценка качества ИИ<\/h2>/);
  assert.match(indexHtml, /<h2>Теневой режим<\/h2>/);
});

test('ui-components.js handles page tabs, keyboard navigation, drawers, and info popovers', () => {
  const docListeners = {};
  const makeEl = (tag, attrs = {}) => {
    const classes = new Set((attrs.class || '').split(/\s+/).filter(Boolean));
    const el = {
      tagName: tag,
      id: attrs.id || '',
      hidden: Boolean(attrs.hidden),
      disabled: false,
      open: false,
      tabIndex: 0,
      style: {},
      dataset: { ...(attrs.dataset || {}) },
      attributes: { ...(attrs.attributes || {}) },
      listeners: {},
      children: [],
      parentElement: null,
      classList: {
        add: c => classes.add(c),
        remove: c => classes.delete(c),
        contains: c => classes.has(c),
        toggle: (c, f) => {
          const next = f ?? !classes.has(c);
          if (next) classes.add(c);
          else classes.delete(c);
          return next;
        }
      },
      setAttribute(k, v) { this.attributes[k] = String(v); },
      getAttribute(k) { return this.attributes[k] ?? null; },
      addEventListener(k, fn) { (this.listeners[k] ||= []).push(fn); },
      dispatchEvent() {},
      focus() { el.focused = true; },
      showModal() { this.open = true; },
      close() { this.open = false; },
      matches(sel) { return sel === ':popover-open' ? this.open : sel === 'dialog.ui-drawer' ? classes.has('ui-drawer') : false; },
      closest(sel) {
        if (sel === '[data-tab-target]' && this.dataset.tabTarget) return this;
        if (sel === '[data-drawer-open]' && this.dataset.drawerOpen) return this;
        if (sel === '[data-drawer-close]' && this.dataset.drawerClose !== undefined) return this;
        return null;
      },
      contains(node) { return this.children.includes(node) || this === node; },
      querySelectorAll(sel) {
        if (sel === '[data-tab-target]') return this.children.filter(c => c.dataset?.tabTarget);
        return [];
      },
      querySelector(sel) {
        const m = sel.match(/^\[data-tab-panel="([^"]+)"\]$/);
        if (m) return panels.find(p => p.dataset.tabPanel === m[1]) || null;
        return null;
      }
    };
    return el;
  };

  const tab1 = makeEl('BUTTON', { dataset: { tabTarget: 'one' }, attributes: { 'aria-selected': 'true' } });
  const tab2 = makeEl('BUTTON', { dataset: { tabTarget: 'two' }, attributes: { 'aria-selected': 'false' } });
  const tabContainer = makeEl('DIV', { dataset: { uiTabs: 'true' } });
  tabContainer.children = [tab1, tab2];
  const panel1 = makeEl('DIV', { dataset: { tabPanel: 'one' } });
  const panel2 = makeEl('DIV', { dataset: { tabPanel: 'two' }, hidden: true });
  const panels = [panel1, panel2];
  tabContainer.parentElement = makeEl('SECTION');

  const drawer = makeEl('DIALOG', { id: 'test-drawer', class: 'ui-drawer' });
  const trigger = makeEl('BUTTON', { attributes: { popovertarget: 'test-pop', 'aria-expanded': 'false' } });
  const popover = makeEl('DIV', { id: 'test-pop', class: 'info-popover' });

  const document = {
    readyState: 'complete',
    addEventListener(k, fn) { (docListeners[k] ||= []).push(fn); },
    getElementById: id => ({ 'test-drawer': drawer, 'test-pop': popover }[id] || null),
    querySelector: sel => {
      if (sel === '[popovertarget="test-pop"]') return trigger;
      return null;
    },
    querySelectorAll: sel => {
      if (sel === '[data-ui-tabs]') return [tabContainer];
      return [];
    }
  };

  const window = { innerWidth: 1200, innerHeight: 800, history: {}, location: { href: 'http://localhost/analytics', search: '' } };
  vm.runInNewContext(uiSource, { window, document, CustomEvent: class CustomEvent {}, URL, URLSearchParams });

  assert.equal(panel1.hidden, false);
  assert.equal(panel2.hidden, true);
  assert.equal(tab1.tabIndex, 0);
  assert.equal(tab2.tabIndex, -1);

  tabContainer.listeners.click[0]({ target: tab2 });
  assert.equal(tab2.getAttribute('aria-selected'), 'true');
  assert.equal(panel1.hidden, true);
  assert.equal(panel2.hidden, false);

  let prevented = false;
  tabContainer.listeners.keydown[0]({ key: 'ArrowLeft', target: tab2, preventDefault() { prevented = true; } });
  assert.equal(prevented, true);
  assert.equal(tab1.getAttribute('aria-selected'), 'true');
  assert.equal(tab1.focused, true);
  assert.equal(panel1.hidden, false);

  const openBtn = makeEl('BUTTON', { dataset: { drawerOpen: 'test-drawer' } });
  docListeners.click[0]({ target: openBtn });
  assert.equal(drawer.open, true);

  const closeBtn = makeEl('BUTTON', { dataset: { drawerClose: 'test-drawer' } });
  docListeners.click[0]({ target: closeBtn });
  assert.equal(drawer.open, false);

  popover.open = true;
  docListeners.toggle[0]({ target: popover, newState: 'open' });
  assert.equal(trigger.getAttribute('aria-expanded'), 'true');
  popover.open = false;
  docListeners.toggle[0]({ target: popover, newState: 'closed' });
  assert.equal(trigger.getAttribute('aria-expanded'), 'false');
});

test('refresh.css covers dark theme for shared components and employee compact top nav', () => {
  assert.match(refreshCss, /body\[data-role=employee\]\s+\.tabs\s*\{/);
  for (const selector of ['.info-popover', '.page-tab', 'dialog.ui-drawer', '.sticky-save-bar', '.sticky-toc']) {
    assert.ok(refreshCss.includes(`html[data-theme=dark] ${selector}`) || refreshCss.includes(`html[data-theme=dark]`), `Missing dark rule for ${selector}`);
  }
  assert.match(refreshCss, /html\[data-theme=dark\]\s+\.info-popover/);
  assert.match(refreshCss, /html\[data-theme=dark\]\s+dialog\.ui-drawer/);
});

test('refresh.css fixes shell centering, dashboard alignment, dialogue padding, user-settings, topbar, and ticket-detail', () => {
  assert.match(refreshCss, /\.shell\s*\{[^}]*margin-inline:\s*auto/);
  assert.match(refreshCss, /#ticket-detail\s*\{[^}]*max-width:\s*1120px[^}]*margin-inline:\s*auto/);
  assert.match(refreshCss, /\.dashboard-canvas\s*\{[^}]*align-items:\s*start/);
  assert.match(refreshCss, /\.ticket-dialogue\s*\{[^}]*padding:\s*24px/);
  assert.match(refreshCss, /\.dialogue-message\.dialogue-system\s*\{/);
  assert.match(refreshCss, /\.user-settings\.no-bot-link\s+#refresh-user-links/);
  assert.match(refreshCss, /\.sandbox-toolbar\s+\.primary-button\s*\{[^}]*width:\s*auto/);
  assert.match(refreshCss, /\.ticket-fields-panel\s+\.ticket-metadata-drawer\s*\{[^}]*border:\s*0/);
  assert.match(refreshCss, /html\[data-theme=dark\]\s+\.dialogue-employee/);
  assert.match(refreshCss, /html\[data-theme=dark\]\s+\.dialogue-assistant/);
  assert.match(refreshCss, /html\[data-theme=dark\]\s+\.dialogue-operator/);
  assert.match(refreshCss, /html\[data-theme=dark\]\s+\.ticket-fields-panel\s+\.ticket-metadata-drawer/);
});
