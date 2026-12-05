const test = require('node:test');
const assert = require('node:assert/strict');
const { readFileSync, statSync } = require('node:fs');
const { resolve } = require('node:path');
const { runInNewContext } = require('node:vm');
const { webcrypto } = require('node:crypto');

const appSource = readFileSync(resolve(__dirname, '../web/app.js'), 'utf8');
const htmlSource = readFileSync(resolve(__dirname, '../web/index.html'), 'utf8');
const governanceSource = readFileSync(resolve(__dirname, '../web/governance.js'), 'utf8');
const ticketFieldsSource = readFileSync(resolve(__dirname, '../web/ticket-fields.js'), 'utf8');
const structureSource = readFileSync(resolve(__dirname, '../web/structure.js'), 'utf8');
const widgetSource = readFileSync(resolve(__dirname, '../web/widget.js'), 'utf8');
const dashboardsSource = readFileSync(resolve(__dirname, '../web/dashboards.js'), 'utf8');

function extractAppFn(name) {
  const start = appSource.search(new RegExp(`^  (?:async )?function ${name}\\(`, 'm'));
  assert.ok(start >= 0, `Missing function ${name} in web/app.js`);
  const rest = appSource.slice(start);
  const end = rest.slice(1).search(/\n  (?:async )?function /);
  return end < 0 ? rest : rest.slice(0, end + 1);
}

test('escapeHTML escapes &, <, >, double and single quotes', () => {
  const ctx = {};
  runInNewContext(`${extractAppFn('escapeHTML')}\nthis.escapeHTML = escapeHTML;`, ctx);
  const payload = `" onclick="alert('xss')" & <img src=x onerror=alert(1)>`;
  const escaped = ctx.escapeHTML(payload);
  assert.equal(escaped, '&quot; onclick=&quot;alert(&#39;xss&#39;)&quot; &amp; &lt;img src=x onerror=alert(1)&gt;');
  assert.ok(!escaped.includes('"'));
  assert.ok(!escaped.includes("'"));
  assert.ok(!escaped.includes('<'));
  assert.ok(!escaped.includes('>'));
});

test('ticketCard escapes closureReasonLabels option values and labels and disables selects on closed tickets', () => {
  const ctx = {
    state: { departmentCodes: ['IT'], ticketRowsOpen: new Set(), user: { role: 'operator' } },
    departments: { IT: 'ИТ' },
    priorities: { high: 'Высокий', medium: 'Средний', low: 'Низкий' },
    closureReasonLabels: {
      unspecified: 'Причина не указана',
      'bad"value': '<script>alert(1)</script> & "quote"'
    },
    ticketRowSummary: () => 'summary',
    departmentTag: () => 'dept',
    priorityTag: () => 'prio',
    channelTag: () => 'chan',
    statusClass: () => 'cls',
    statusLabel: () => 'Закрыт',
    regulationMarkup: () => '',
    originalRequestText: t => t,
    intakeContextMarkup: () => '',
    Date
  };
  runInNewContext(`${extractAppFn('escapeHTML')}\n${extractAppFn('ticketCard')}\nthis.ticketCard = ticketCard;`, ctx);
  const html = ctx.ticketCard({
    id: 7,
    status: 'closed',
    department: 'IT',
    priority: 'high',
    channel: 'web',
    raw_text: 'Test',
    created_at: '2026-11-28T10:00:00Z'
  }, 'detail');
  assert.ok(html.includes('value="bad&quot;value"'));
  assert.ok(html.includes('&lt;script&gt;alert(1)&lt;/script&gt; &amp; &quot;quote&quot;'));
  assert.ok(!html.includes('<script>alert(1)</script>'));
  assert.match(html, /<select data-field="department"[^>]*disabled>/);
  assert.match(html, /<select data-field="priority"[^>]*disabled>/);
});

test('governance.js conditions() escapes custom field labels and attribute keys', () => {
  const nodes = new Map();
  const node = key => {
    if (!nodes.has(key)) nodes.set(key, { value: '', textContent: '', innerHTML: '', hidden: false, disabled: false, addEventListener() {}, replaceChildren() {}, querySelectorAll: () => [] });
    return nodes.get(key);
  };
  const ctx = {
    window: { FlowOpsSupport: { identity: () => 'admin', generation: () => 1, can: () => true, request: async () => ({}) } },
    document: { readyState: 'loading', querySelector: node, querySelectorAll: () => [], addEventListener() {} },
    structuredClone
  };
  const injected = governanceSource.replace(
    /\}\)\(\);\s*$/,
    `form = { fields: [{ id: 'f"1', label: '<img src=x onerror=alert(1)>' }], forms: [] }; window.__gov = { conditions };\n})();`
  );
  runInNewContext(injected, ctx);
  const out = ctx.window.__gov.conditions({ 'field.f"1': '"><svg/onload=alert(1)>' });
  assert.ok(!out.includes('<img src=x'));
  assert.ok(!out.includes('<svg/onload'));
  assert.ok(out.includes('&lt;img src=x onerror=alert(1)&gt;'));
  assert.ok(out.includes('data-prop="match-field.f&quot;1"'));
});

test('ticket-fields.js cleanup unwraps reply-input-wrap and removes duplicate attachments across repeated ticket opens', async () => {
  function makeEl(tag, className = '') {
    const el = {
      tagName: tag.toUpperCase(),
      className,
      children: [],
      parentNode: null,
      dataset: {},
      hidden: false,
      disabled: false,
      value: '',
      textContent: '',
      listeners: {},
      get isConnected() {
        let cur = this;
        while (cur) {
          if (cur._isRoot) return true;
          cur = cur.parentNode;
        }
        return false;
      },
      set innerHTML(val) { this._html = val; },
      get innerHTML() { return this._html || ''; },
      addEventListener(type, fn) { (this.listeners[type] ||= []).push(fn); },
      append(...items) {
        for (const item of items) {
          if (!item) continue;
          if (item.parentNode) item.remove();
          item.parentNode = this;
          this.children.push(item);
        }
      },
      insertBefore(item, ref) {
        if (item.parentNode) item.remove();
        item.parentNode = this;
        const idx = ref ? this.children.indexOf(ref) : -1;
        if (idx >= 0) this.children.splice(idx, 0, item);
        else this.children.push(item);
      },
      before(item) {
        if (!this.parentNode) return;
        this.parentNode.insertBefore(item, this);
      },
      remove() {
        if (!this.parentNode) return;
        const idx = this.parentNode.children.indexOf(this);
        if (idx >= 0) this.parentNode.children.splice(idx, 1);
        this.parentNode = null;
      },
      closest(sel) {
        let cur = this;
        while (cur) {
          if (matches(cur, sel)) return cur;
          cur = cur.parentNode;
        }
        return null;
      },
      querySelector(sel) { return this.querySelectorAll(sel)[0] || null; },
      querySelectorAll(sel) {
        const res = [];
        const walk = node => {
          for (const child of node.children) {
            if (matches(child, sel)) res.push(child);
            walk(child);
          }
        };
        walk(this);
        return res;
      }
    };
    return el;
  }

  function matches(el, selector) {
    return selector.split(',').map(s => s.trim()).some(sel => {
      if (sel.startsWith('.')) return (el.className || '').split(/\s+/).includes(sel.slice(1));
      if (sel.startsWith('[')) {
        const attr = sel.slice(1, -1);
        if (attr.includes('=')) {
          const [k, raw] = attr.split('=');
          const v = raw.replace(/^["']|["']$/g, '');
          if (k === 'type') return el.type === v;
          return el.dataset?.[k.replace(/^data-/, '')] === v;
        }
        return Boolean(el._attrs?.[attr]);
      }
      return el.tagName === sel.toUpperCase();
    });
  }

  function createElement(tag) {
    const el = makeEl(tag);
    // Hydrate children needed when ticket-fields sets innerHTML on root/widget
    Object.defineProperty(el, 'innerHTML', {
      get() { return el._html || ''; },
      set(html) {
        el._html = html;
        el.children = [];
        if (html.includes('data-fields-status')) {
          const st = makeEl('p'); st._attrs = { 'data-fields-status': true };
          const asset = makeEl('div'); asset._attrs = { 'data-asset-summary': true };
          const meta = makeEl('div'); meta._attrs = { 'data-meta-container': true };
          const form = makeEl('form'); form._attrs = { 'data-fields': true };
          el.append(st, asset, meta, form);
        } else if (html.includes('attachment-clip')) {
          const clip = makeEl('button', 'attachment-clip secondary-button');
          const upload = makeEl('input'); upload._attrs = { 'data-upload': true };
          const files = makeEl('ul'); files._attrs = { 'data-files': true };
          const status = makeEl('p'); status._attrs = { 'data-status': true };
          el.append(clip, upload, files, status);
        }
      }
    });
    return el;
  }

  const rootDoc = makeEl('div'); rootDoc._isRoot = true;
  const detailContainer = makeEl('div');
  const employeeDialogue = makeEl('section');
  const dialogueForm = makeEl('form'); dialogueForm._attrs = { 'data-dialogue-form': true };
  const textarea = makeEl('textarea');
  const submitBtn = makeEl('button'); submitBtn.type = 'submit';
  dialogueForm.append(textarea, submitBtn);
  employeeDialogue.append(dialogueForm);
  detailContainer.append(employeeDialogue);
  rootDoc.append(detailContainer);

  const ctx = {
    window: {
      FlowOpsSupport: {
        identity: () => 'emp-1',
        generation: () => 1,
        role: () => 'employee',
        request: async path => {
          if (path.endsWith('/attachments')) return [];
          if (path.endsWith('/fields')) return { revision: 1, values: {}, metadata: {} };
          if (path.endsWith('/directory')) return { members: [], units: [] };
          return { fields: [] };
        }
      }
    },
    document: { createElement, querySelectorAll: s => rootDoc.querySelectorAll(s) }
  };
  runInNewContext(ticketFieldsSource, ctx);

  // Open ticket #1
  await ctx.window.FlowOpsTicketFields.attach(detailContainer, { id: 1, status: 'new' });
  assert.equal(dialogueForm.querySelectorAll('.reply-input-wrap').length, 1);
  assert.equal(dialogueForm.querySelectorAll('.ticket-attachments').length, 1);
  assert.equal(dialogueForm.querySelectorAll('.attachment-clip').length, 1);
  assert.equal(dialogueForm.querySelector('.ticket-attachments').dataset.ticketId, '1');

  // Leave ticket #1 via cleanup() — singleton employeeDialogue must return to pristine state
  ctx.window.FlowOpsTicketFields.cleanup(employeeDialogue);
  assert.equal(dialogueForm.querySelectorAll('.reply-input-wrap').length, 0);
  assert.equal(dialogueForm.querySelectorAll('.ticket-attachments').length, 0);
  assert.equal(dialogueForm.querySelectorAll('.attachment-clip').length, 0);
  assert.equal(dialogueForm.querySelector('textarea'), textarea);
  assert.equal(textarea.parentNode, dialogueForm);

  // Open ticket #2 twice without leaving — still only 1 wrap, 1 clip, bound to ticket #2
  await ctx.window.FlowOpsTicketFields.attach(detailContainer, { id: 2, status: 'new' });
  await ctx.window.FlowOpsTicketFields.attach(detailContainer, { id: 2, status: 'new' });
  assert.equal(dialogueForm.querySelectorAll('.reply-input-wrap').length, 1);
  assert.equal(dialogueForm.querySelectorAll('.ticket-attachments').length, 1);
  assert.equal(dialogueForm.querySelectorAll('.attachment-clip').length, 1);
  assert.equal(dialogueForm.querySelector('.ticket-attachments').dataset.ticketId, '2');
});

test('admin defaults to operator queue and canTab enforces backend RBAC permissions', () => {
  const start = appSource.indexOf('  const roleTabs = {');
  const end = appSource.indexOf('\n  function clearWorkspaceData()', start);
  assert.ok(start >= 0 && end > start);
  const ctx = { state: { user: { role: 'admin', permissions: null } } };
  runInNewContext(appSource.slice(start, end) + '\nthis.roleTabs = roleTabs; this.canTab = canTab;', ctx);

  assert.equal(ctx.roleTabs.admin[0], 'operator');
  assert.ok(!ctx.roleTabs.admin.includes('knowledge'));
  assert.equal(ctx.canTab('optimization'), true);
  assert.equal(ctx.canTab('platform'), true);

  // Restricted custom admin role with only roles_manage + knowledge_manage
  ctx.state.user.permissions = ['roles_manage', 'knowledge_manage'];
  assert.equal(ctx.canTab('governance'), true);
  assert.equal(ctx.canTab('knowledge-review'), true);
  assert.equal(ctx.canTab('builder', 'import'), true);
  assert.equal(ctx.canTab('builder', 'connections'), false);
  assert.equal(ctx.canTab('optimization'), false);
  assert.equal(ctx.canTab('platform'), false);
  assert.equal(ctx.canTab('admin'), false);
});

test('structure.js guards 403 on /api/v1/members and protects dirty unit form', async () => {
  const nodes = new Map();
  const makeNode = id => {
    const n = {
      id, value: '', textContent: '', innerHTML: '', hidden: false, disabled: false,
      children: [], listeners: {},
      elements: {
        name: { value: '', focus() {} },
        kind: { value: '' },
        routing_code: { value: '', readOnly: false },
        parent_id: { value: '', innerHTML: '' },
        active: { checked: true }
      },
      addEventListener(ev, fn) { (this.listeners[ev] ||= []).push(fn); },
      reset() {},
      replaceChildren() { this.children = []; },
      scrollIntoView() {},
      querySelector() { return { disabled: false }; }
    };
    return n;
  };
  const get = s => { if (!nodes.has(s)) nodes.set(s, makeNode(s)); return nodes.get(s); };
  let membersCalled = false;
  const ctx = {
    window: {
      FlowOpsSupport: {
        identity: () => 'u1',
        generation: () => 1,
        can: perm => perm !== 'members_manage',
        request: async path => {
          if (path === '/api/v1/members') { membersCalled = true; throw new Error('403'); }
          return [{ id: 'unit-1', name: 'IT', kind: 'Отдел', active: true }];
        }
      }
    },
    document: { querySelector: get, createElement: makeNode }
  };
  runInNewContext(structureSource, ctx);
  await ctx.window.FlowOpsStructure.refresh();
  assert.equal(membersCalled, false);
  assert.match(get('#structure-status').textContent, /Подразделений: 1/);

  // Mark form open + dirty -> refresh must not overwrite
  get('#unit-form').hidden = false;
  get('#unit-form').listeners.input[0]();
  await ctx.window.FlowOpsStructure.refresh();
  assert.match(get('#structure-status').textContent, /несохранённые/);
});

test('widget.js shows fallback greeting on HTTP error and waits for DOMContentLoaded in <head>', async () => {
  const elements = [];
  let domReadyCallback = null;
  function element(tag) {
    const classes = new Set();
    const node = {
      tag, children: [], handlers: {}, attributes: {}, value: '', disabled: false,
      style: { setProperty() {} },
      classList: { contains: k => classes.has(k), toggle(k, f) { const v = f ?? !classes.has(k); v ? classes.add(k) : classes.delete(k); return v; } },
      setAttribute(k, v) { this.attributes[k] = v; },
      append(...c) { this.children.push(...c); },
      appendChild(c) { this.children.push(c); },
      addEventListener(n, fn) { this.handlers[n] = fn; },
      focus() {},
      attachShadow() { return element('shadow'); }
    };
    elements.push(node);
    return node;
  }

  const doc = {
    currentScript: { src: 'https://support.example.org/widget.js', getAttribute: n => (n === 'data-token' ? 'k' : '') },
    body: null,
    documentElement: element('html'),
    createElement: element,
    addEventListener(name, fn) { if (name === 'DOMContentLoaded') domReadyCallback = fn; }
  };
  const ctx = {
    document: doc,
    window: { location: { href: 'https://site.example.org/' } },
    URL,
    crypto: webcrypto,
    fetch: async () => ({ ok: false, status: 500, json: async () => ({ error: 'fail' }) })
  };
  runInNewContext(widgetSource, ctx);
  assert.equal(typeof domReadyCallback, 'function');
  assert.equal(elements.filter(e => e.className === 'launcher').length, 0);

  doc.body = element('body');
  domReadyCallback();
  await new Promise(resolve => setImmediate(resolve));
  await new Promise(resolve => setImmediate(resolve));
  const bubbles = elements.filter(e => String(e.className || '').startsWith('bubble'));
  assert.equal(bubbles.length, 1);
  assert.match(bubbles[0].textContent, /Здравствуйте! Чем мы можем помочь\?/);
});

test('dashboards overview template showcases flagship business KPIs', () => {
  const nodes = new Map();
  const node = id => {
    if (!nodes.has(id)) nodes.set(id, { value: '', textContent: '', innerHTML: '', disabled: false, checked: false, hidden: false, reset() {}, replaceChildren() {}, addEventListener() {}, querySelectorAll: () => [] });
    return nodes.get(id);
  };
  const ctx = {
    window: { FlowOpsSupport: { identity: () => 'u1', generation: () => 1, role: () => 'admin', request: async () => [] }, FlowOpsAnalytics: { params: () => ({}), names: {} } },
    document: { readyState: 'loading', querySelector: node, querySelectorAll: () => [], addEventListener() {} },
    structuredClone, crypto: webcrypto, AbortController, URLSearchParams, setTimeout, clearTimeout
  };
  const injected = dashboardsSource.replace(/\}\)\(\);\s*$/, 'window.__tpl = template;\n})();');
  runInNewContext(injected, ctx);
  const overview = ctx.window.__tpl('overview');
  const kpiMetrics = Array.from(overview.config.widgets.filter(w => w.type === 'kpi').map(w => w.metric));
  assert.deepEqual(kpiMetrics, [
    'deflection',
    'total',
    'released_hours',
    'sla_compliance',
    'first_response_median',
    'satisfaction'
  ]);
});

test('HTML shell, CSP hygiene, analytics polling removal, branding and logo size checks', () => {
  // Sign-in /documentation link restored
  const authLinks = htmlSource.match(/<nav class="auth-doc-links"[^>]*>(.*?)<\/nav>/s)?.[1] || '';
  assert.match(authLinks, /href="\/license"/);
  assert.doesNotMatch(authLinks, /href="\/documentation"/);
  // Dashboard builder collapsed in <details>
  assert.match(htmlSource, /<details class="panel builder-block dashboard-settings"><summary>Настроить дашборды<\/summary>/);
  // Department filter in analytics is a <select>
  assert.match(htmlSource, /<select name="department" id="analytics-department">/);
  // Default widget color aligned to #0b5367
  assert.match(htmlSource, /id="widget-color" type="color" value="#0b5367"/);
  // Dead #knowledge section removed
  assert.ok(!htmlSource.includes('<section id="knowledge"'));
  // Zero inline HTML event handlers
  assert.ok(!/<[^>]+on(?:click|change|submit|input|load|error)=/i.test(htmlSource));
  // 5-second analytics polling removed
  assert.ok(!appSource.includes("if ($('#analytics')?.classList.contains('active')) loadAnalytics()"));
  // Honest KB governed-writes toast
  assert.ok(appSource.includes('Ответ отправлен, создан черновик регламента (ожидает согласования)'));
  // Emoji removed from API channel label
  assert.ok(!appSource.includes('🔌 API'));
  // Logo optimized under 25 KiB
  const logoBytes = statSync(resolve(__dirname, '../web/assets/flowops-mark.png')).size;
  assert.ok(logoBytes < 25 * 1024, `Expected logo < 25 KiB, got ${logoBytes} bytes`);
});
